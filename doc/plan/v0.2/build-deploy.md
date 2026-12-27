# Build and Deploy

Status: final (2026-12-25). Main design: [v0.2-design.md](../../v0.2-design.md).

## Responsibility

Does:

- Build one static `fetch-engine` binary into a distroless linux/amd64 image, locally, with
  version and revision baked in.
- Run the Go checks in CI on every push (no image build in CI).
- Provide a Compose project (`deploy/`) that runs fetch-engine and Reader together with config,
  secrets, blob storage, log rotation and a healthcheck.
- Add a `healthcheck` subcommand to the binary, because the distroless image has no shell or
  curl.
- Build the Reader image locally from the upstream repo at a pinned commit and tag it
  `fetching-engine-jina-reader:<commit>` (Reader Image).

Does not:

- Deploy Prometheus, Grafana or log shipping.
- Build images in CI, push to a registry, or build for other architectures.
- Describe a particular deploy machine. Nothing in `deploy/` assumes a host name, path or
  network beyond Docker and Compose; how the image reaches the host (build there, or
  `docker save` / `docker load`) is the operator's choice.
- Change Reader's source. The build uses upstream as is; any image must pass the contract test
  ([executor.md](../v0.1/executor.md#reader-result-contract)) before Compose uses it.
- Change any runtime behavior other than the defaults set through image environment variables.

## Files

| Path | Content |
|---|---|
| `Dockerfile` | Multi-stage build (below) |
| `.dockerignore` | Excludes `.git`, `.cache/`, `doc/`, `deploy/`, `/server`, `*.test`, local `blobs/`, `.env`, secrets files |
| `scripts/build-reader-image.sh` | Builds the Reader image (Reader Image) |
| `deploy/compose.yaml` | Engine + Reader |
| `deploy/.env.example` | Every variable the Compose file reads, with placeholders; `.env` is git-ignored |
| `deploy/profiles.example.yaml` | A starting profile file whose `engine.pools.reader.capacity` matches the Reader CPU limit |
| `deploy/README.md` | First-time setup, upgrade, scrape config snippet |
| `.github/workflows/ci.yml` | Go checks on push |

The repo `.gitignore` adds `deploy/.env`, `deploy/blobs/`, `deploy/secrets/` and `.cache/`.

## Version Injection

`cmd/server` gets two package variables set by the linker:

```go
var (
    version  = "dev"     // -X main.version=0.2.0 (no leading v)
    revision = "unknown" // -X main.revision=<full git SHA>
)
```

They are passed to `app.Config` (`Version`, `Revision`), logged on the `listening` line
([logging.md](logging.md#event-catalog)) and exported as `fetch_engine_build_info`
([metrics.md](metrics.md#build-and-process)). `fetch-engine -version` prints
`fetch-engine <version> (<revision>, <go version>)` and exits 0.

## Dockerfile

Two stages, linux/amd64 only.

| Stage | Base | Steps |
|---|---|---|
| `build` | `golang:<go.mod go version>`, pinned by digest | Copy `go.mod`/`go.sum`, `go mod download` (BuildKit cache mount on `/go/pkg/mod`); copy source; `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w -X main.version=$VERSION -X main.revision=$REVISION" -o /out/fetch-engine ./cmd/server` (cache mount on `/root/.cache/go-build`) |
| runtime | `gcr.io/distroless/static:nonroot`, pinned by digest | Copy the binary to `/fetch-engine`; set env, ports, user, entrypoint, healthcheck |

Runtime settings:

```dockerfile
ARG VERSION=dev
ARG REVISION=unknown
LABEL org.opencontainers.image.source="https://github.com/Elven9/fetch-engine" \
      org.opencontainers.image.version="$VERSION" \
      org.opencontainers.image.revision="$REVISION"
ENV FETCH_ENGINE_LISTEN=:8080 \
    FETCH_ENGINE_OPS_LISTEN=:9464 \
    FETCH_ENGINE_BLOB_ROOT=/var/lib/fetch-engine/blobs
EXPOSE 8080 9464
USER 65532:65532
ENTRYPOINT ["/fetch-engine"]
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 CMD ["/fetch-engine", "healthcheck"]
```

- Distroless `static` ships CA certificates and tzdata, which the HTTP backend's uTLS
  verification needs. No other runtime files are needed.
- No `VOLUME` instruction: Compose declares the blob mount, and an anonymous volume would hide
  a missing mount.
- `FETCH_ENGINE_READER_URL` has no image default; the server refuses to start without it (v0.1
  behavior).
- Listening on `:8080` inside the container is still "private network only": the port is
  reachable only on the Compose network and through the localhost-published host port.

Build locally (the documented command in `deploy/README.md`):

```sh
VERSION=$(git describe --tags --always | sed 's/^v//')
docker build --platform linux/amd64 \
  --build-arg VERSION="$VERSION" --build-arg REVISION="$(git rev-parse HEAD)" \
  -t fetch-engine:"$VERSION" .
```

`docker compose build` does the same through the `build` section of the Compose file, with
`VERSION` and `REVISION` from `.env`.

## Healthcheck Subcommand

`fetch-engine healthcheck` is handled in `main` before flag parsing, so it needs no other config.

1. Read the ops listen address from `FETCH_ENGINE_OPS_LISTEN` (default
   [metrics.md](metrics.md#ops-listener)). `off` → print `ops listener disabled` to stderr,
   exit 1.
2. Replace an empty or wildcard host (``, `0.0.0.0`, `::`) with `127.0.0.1`.
3. `GET http://<host>:<port>/healthz` with a 2s timeout.
4. Exit 0 on 200, else print the status or error to stderr and exit 1.

## Compose Deployment

`deploy/compose.yaml`, one project with two services on one bridge network `fetch`.

```yaml
services:
  fetch-engine:
    image: fetch-engine:${FETCH_ENGINE_VERSION:?set FETCH_ENGINE_VERSION in .env}
    build:                            # docker compose build: local image, amd64
      context: ..
      platforms: [linux/amd64]
      args:
        VERSION: ${FETCH_ENGINE_VERSION}
        REVISION: ${FETCH_ENGINE_REVISION:-unknown}
    restart: unless-stopped
    stop_grace_period: 45s            # > FETCH_ENGINE_DRAIN_TIMEOUT (30s) + scheduler close
    depends_on: [reader]
    networks: [fetch]
    environment:
      FETCH_ENGINE_READER_URL: http://reader:8081
      FETCH_ENGINE_PROFILE_FILE: /etc/fetch-engine/profiles.yaml
      FETCH_ENGINE_SECRETS_FILE: /run/secrets/fetch-engine.env
      FETCH_ENGINE_LOG_LEVEL: ${FETCH_ENGINE_LOG_LEVEL:-info}
      FETCH_ENGINE_TOKEN: ${FETCH_ENGINE_TOKEN:-}
    volumes:
      - ./profiles.yaml:/etc/fetch-engine/profiles.yaml:ro
      - ./blobs:/var/lib/fetch-engine/blobs
    secrets:
      - source: fetch-engine-secrets
        target: fetch-engine.env
    ports:
      - "${API_PUBLISH_ADDR:-127.0.0.1}:8080:8080"   # API
      - "${OPS_PUBLISH_ADDR:-0.0.0.0}:9464:9464"     # ops: /metrics, /healthz, for a remote Prometheus
    logging:
      driver: json-file
      options: { max-size: 10m, max-file: "5" }

  reader:
    image: ${READER_IMAGE:-fetching-engine-jina-reader:a9c8d46}   # built by scripts/build-reader-image.sh
    pull_policy: missing              # local image; never pulled when present
    restart: unless-stopped
    init: true                        # reap Chrome / soffice children
    networks: [fetch]
    deploy:
      resources:
        limits: { memory: 4g, cpus: "2" }
    logging:
      driver: json-file
      options: { max-size: 10m, max-file: "5" }

secrets:
  fetch-engine-secrets:
    file: ./secrets/fetch-engine.env

networks:
  fetch: { driver: bridge }
```

Rules:

- **Ports.** The API is published on localhost by default; callers on other machines need
  `API_PUBLISH_ADDR` set to a private address. The ops port is published on every interface by
  default, so a Prometheus on another machine can scrape it. It has no auth: set
  `OPS_PUBLISH_ADDR` to the host's private address, or firewall the port, so only Prometheus
  reaches it.
- **Reader has no host port.** Only the engine reaches it, on `http://reader:8081` (HTTP/1.1;
  port 8080 is h2c). For the contract test, run it with a temporary `ports` override.
- **Reader image.** The default is `fetching-engine-jina-reader:a9c8d46`, built locally by
  `scripts/build-reader-image.sh` (Reader Image). `READER_IMAGE` in `.env` overrides it; an
  override must be an image the contract test passed on (a registry image as `image@sha256:`).
- **Pool sizing follows the Reader CPU limit.** `engine.pools.reader.capacity` = 2 × Reader
  `cpus` ([scheduler.md](../v0.1/scheduler.md#limits)). With `cpus: "2"` the example profile
  uses `capacity: 4`. Changing one means changing the other.
- **File ownership.** The engine runs as uid/gid 65532. `deploy/README.md` tells the operator
  to `chown 65532:65532` `./blobs` and `./secrets/fetch-engine.env`, and `chmod 0400` the
  secrets file. An unreadable secrets file or unwritable blob root fails startup (exit 1, v0.1
  behavior), so a wrong owner is visible at once in `docker compose logs`.
- **Shutdown.** `docker compose stop` sends SIGTERM; the engine drains (v0.1). The 45s grace
  period lets a 30s drain and the Scheduler close finish before SIGKILL.
- **Log rotation.** `json-file` with 10 MB × 5 files per container bounds disk use to 50 MB
  each.

`deploy/.env.example`:

```sh
FETCH_ENGINE_VERSION=0.2.0
FETCH_ENGINE_REVISION=           # git rev-parse HEAD, for docker compose build
API_PUBLISH_ADDR=127.0.0.1
OPS_PUBLISH_ADDR=0.0.0.0         # narrow to the private address Prometheus uses
READER_IMAGE=fetching-engine-jina-reader:a9c8d46   # override only with an image the contract test passed on
FETCH_ENGINE_TOKEN=
FETCH_ENGINE_LOG_LEVEL=info
```

## Reader Image

Upstream publishes no release tags and its `main`/`latest` tags move
([jina-reader-deploy.md](../../survey/jina-reader-deploy.md)), so the Reader image is built
locally from a pinned upstream commit, like the engine image, and tagged for this repo.

`scripts/build-reader-image.sh`, run from the repo root on the machine that will run the image
(or on another amd64 machine, then `docker save` / `docker load`).

Prerequisites: `git`, Docker with BuildKit, network access to GitHub and the asset hosts. No
Node.js on the host: the npm steps run in a container.

| Variable | Default | Meaning |
|---|---|---|
| `READER_REPO` | `https://github.com/jina-ai/reader` | Upstream repository |
| `READER_REF` | `a9c8d46c1e4f8a2f4a4fe19e0f154c115d2aa974` | Commit to build (the surveyed commit, still upstream `HEAD` on 2026-12-25). A full SHA; branch names are refused |
| `READER_WORKDIR` | `.cache/jina-reader` | Checkout location (git-ignored) |
| `READER_NODE_IMAGE` | `node:24.14.1` | Node image for the npm steps; the version upstream's `oss-image.yml` uses |

Steps (the script stops at the first failure, exit 1):

1. **Checkout.** Clone `READER_REPO` into `READER_WORKDIR` if absent, else `git fetch`.
   `git checkout --detach $READER_REF`, `git submodule update --init --recursive`, then
   `git clean -fdx` so every build starts from a clean tree. Upstream uses no Git LFS.
2. **Application build**, mirroring upstream's `oss-image.yml`, in one container:
   `docker run --rm --user $(id -u):$(id -g) -e HOME=/tmp -v <workdir>:/src -w /src $READER_NODE_IMAGE
   sh -c 'npm ci && npm run assets:download && npm run build'`. `assets:download` fetches the
   licensed assets (GeoLite DBs, Source Han Sans, a user-agent list) into `licensed/`, which
   upstream's Dockerfile copies; `npm run build` runs upstream's integrity check and `tsc`.
3. **Image build** with upstream's Dockerfile, unchanged:
   `docker build --platform linux/amd64 --label org.opencontainers.image.source=$READER_REPO
   --label org.opencontainers.image.revision=$READER_REF -t fetching-engine-jina-reader:<first 7 of READER_REF> <workdir>`.
4. **Report.** Print the tag and the image ID (`docker image inspect --format '{{.Id}}'`).

Decisions:

- **Tag = `fetching-engine-jina-reader:<7-char commit>`.** No `latest` tag: Compose names the
  exact commit, so changing Reader is a visible `.env` or Compose change.
- **Builds are not byte-reproducible.** The licensed assets come from moving URLs, so two builds
  of one commit can differ. Accepted: none of them affects the result contract, and every built
  image is verified before use.
- The tested v0.1 image (`reader:local`, `sha256:f03bdb61…`) is assumed to be built from the
  same commit; it is not relied on. The image built here is verified on its own.

### Verify a Reader image

Required before a new image becomes the Compose default or an `.env` override:

```sh
docker run --rm -d --init --name fe-reader-test -p 127.0.0.1:3010:8081 fetching-engine-jina-reader:a9c8d46
FETCH_ENGINE_READER_URL=http://localhost:3010 go test -run TestContract -v ./internal/executor/reader/
docker stop fe-reader-test
```

Changing `READER_REF` means: build, verify, then update the Compose default tag and
`.env.example` in one commit.

## CI

`.github/workflows/ci.yml`, on every push to any branch and on pull requests: `gofmt -l` prints
nothing; `go vet ./...`; `go test -race ./...` (opt-in network tests stay skipped). No image
build and no registry: images are built locally.

## Errors

| Error | Meaning | What the operator does |
|---|---|---|
| Compose: `set FETCH_ENGINE_VERSION ...` | `.env` incomplete | Fill `.env` from `.env.example` |
| Compose: pull access denied for `fetching-engine-jina-reader` | The Reader image isn't on this host | Run `scripts/build-reader-image.sh` here, or `docker load` it |
| `build-reader-image.sh` exits 1 | Clone, checkout, npm or Docker build failed | Read the failing step's output; rerun (each run starts from a clean checkout) |
| Compose: image `fetch-engine:<version>` not found | Not built or not loaded on this host | `docker compose build`, or `docker load` the saved image |
| Engine exits 1 at start, `invalid configuration` or startup error | Missing file, wrong owner, bad profile, missing secret | Read the log line, fix, `docker compose up -d` |
| Container `unhealthy` | `/healthz` not 200 for 3 checks: hung process or ops listener off | Check logs; `healthcheck` needs the ops listener on |
| Fetches fail with `backend_unavailable` | Reader down or still starting | `docker compose logs reader` |

## Implementation Plan

0. `scripts/build-reader-image.sh`; build the default ref and run the contract test against it
   (Verify a Reader image). This must pass before anything depends on the default tag.
1. Version variables, `-version` flag and the `healthcheck` subcommand in `cmd/server`, with
   tests for the address rewrite and exit codes against an `httptest` server.
2. `Dockerfile` and `.dockerignore`; verify `docker build` for both platforms and that the
   image runs as 65532 and `-version` prints the injected values.
3. `deploy/` files; verify end to end on a clean checkout: `docker compose up -d`, a fetch through
   Reader, `/metrics` reachable from another machine on 9464, container `healthy`, `docker compose stop` drains.
4. `ci.yml` with the Go checks.

## Open Questions

None for now.
