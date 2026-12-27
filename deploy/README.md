# Deploying fetch-engine with Docker Compose

This folder runs fetch-engine and a self-hosted Jina Reader as one Compose project on one
linux/amd64 Docker host. Both images are built locally: nothing is pulled from a registry
except the base images. Nothing here assumes a host name or path; how the images reach the
host (build there, or `docker save` / `docker load`) is your choice.

| File | Content |
|---|---|
| `compose.yaml` | The `fetch-engine` and `reader` services on the bridge network `fetch` |
| `.env.example` | Every variable `compose.yaml` reads; copy to `.env` (git-ignored) |
| `profiles.example.yaml` | A starting profile file; copy to `profiles.yaml` |

Prerequisites: `git`, Docker with BuildKit and the Compose plugin, network access to GitHub
and the Reader asset hosts for the Reader build. Run the Compose commands below in this
folder (`deploy/`) and the build commands from the repo root.

## First-time setup

1. Config files (in `deploy/`):

   ```sh
   cp .env.example .env                       # then set FETCH_ENGINE_REVISION, token, addresses
   cp profiles.example.yaml profiles.yaml     # then add your profiles
   ```

   Set `FETCH_ENGINE_REVISION` to `git rev-parse HEAD` and `FETCH_ENGINE_VERSION` to the
   version you build (no leading `v`).

2. Secrets file and blob directory. The engine runs as uid/gid 65532, so both must belong to
   it; the secrets file is readable by it only:

   ```sh
   mkdir -p secrets blobs
   touch secrets/fetch-engine.env             # key=value lines; keys referenced as secret://<key>
   sudo chown 65532:65532 blobs secrets/fetch-engine.env
   sudo chmod 0400 secrets/fetch-engine.env
   ```

   Edit the secrets file before the `chown`/`chmod` (or with `sudo`). An empty file is fine
   when no profile uses `secret://`.

3. Build the Reader image (from the repo root). It checks out upstream Reader at the pinned
   commit into `.cache/jina-reader`, runs the npm steps in a `node` container and tags the
   result `fetching-engine-jina-reader:<7-char commit>`:

   ```sh
   scripts/build-reader-image.sh
   ```

   Variables: `READER_REPO`, `READER_REF` (a full 40-character SHA; branch names are refused),
   `READER_WORKDIR`, `READER_NODE_IMAGE`. The script stops at the first failing step (exit 1)
   and names it; every run starts from a clean checkout, so just rerun.

4. Verify the Reader image with the contract test (from the repo root). Required before an
   image becomes the Compose default or a `READER_IMAGE` override:

   ```sh
   docker run --rm -d --init --name fe-reader-test -p 127.0.0.1:3010:8081 fetching-engine-jina-reader:a9c8d46
   FETCH_ENGINE_READER_URL=http://localhost:3010 go test -run TestContract -v ./internal/executor/reader/
   docker stop fe-reader-test
   ```

5. Build the engine image, either from the repo root:

   ```sh
   VERSION=$(git describe --tags --always | sed 's/^v//')
   docker build --platform linux/amd64 \
     --build-arg VERSION="$VERSION" --build-arg REVISION="$(git rev-parse HEAD)" \
     -t fetch-engine:"$VERSION" .
   ```

   or in `deploy/` with `docker compose build`, which tags `fetch-engine:$FETCH_ENGINE_VERSION`
   with `VERSION` and `REVISION` from `.env`. The Compose file runs
   `fetch-engine:$FETCH_ENGINE_VERSION`, so the tag must match `.env`.

6. Start (in `deploy/`):

   ```sh
   docker compose up -d
   docker compose ps                          # fetch-engine turns healthy within ~35s
   docker compose logs fetch-engine           # a "listening" line with version and revision
   ```

## Upgrade

1. `git pull` (or check out the release), then set `FETCH_ENGINE_VERSION` and
   `FETCH_ENGINE_REVISION` in `.env`.
2. Build the new engine image (`docker compose build` or the `docker build` command above).
3. `docker compose up -d`: Compose recreates the engine; the old one drains first.
4. Compare `.env.example`, `profiles.example.yaml` and `compose.yaml` with your copies for new
   settings. Profile and secrets changes always need `docker compose restart fetch-engine`:
   both files are read once at startup.

Changing the Reader commit means: build with `READER_REF=<sha>`, verify with the contract
test, then point `READER_IMAGE` in `.env` at the new tag. Only use an image the contract test
passed on; a registry image is named as `image@sha256:...`.

## Ports and security

| Port | Published on | Serves | Auth |
|---|---|---|---|
| 8080 | `API_PUBLISH_ADDR` (default `127.0.0.1`) | The fetch API | Optional bearer token (`FETCH_ENGINE_TOKEN`) |
| 9464 | `OPS_PUBLISH_ADDR` (default `0.0.0.0`) | `/metrics`, `/healthz` | None |
| Reader 8081 | Not published | Reader, reached by the engine as `http://reader:8081` | None |

- The API is on localhost by default. Callers on other machines need `API_PUBLISH_ADDR` set to
  a private address; never publish it on a public interface.
- The ops port is published on every interface by default so a Prometheus on another machine
  can scrape it. It has **no auth**: set `OPS_PUBLISH_ADDR` to the host's private address, or
  firewall port 9464, so only Prometheus reaches it. It serves no secrets, hosts, URLs or
  request IDs.
- Reader has no host port. For the contract test, run the image on its own (step 4) or with a
  temporary `ports` override.

## Pool sizing

`engine.pools.reader.capacity` in `profiles.yaml` is 2 × the Reader service's `cpus` limit in
`compose.yaml`. With `cpus: "2"` the example uses `capacity: 4`. Changing one means
changing the other; Reader's memory limit (`4g`) bounds its Chrome tabs.

## Shutdown

`docker compose stop` (or `down`) sends SIGTERM. The engine stops accepting requests,
`/healthz` turns 503, in-flight requests get up to `FETCH_ENGINE_DRAIN_TIMEOUT` (30s) to
finish, then the Scheduler closes. `stop_grace_period: 45s` leaves room for both before
Docker sends SIGKILL.

## Logs

Both services log through the `json-file` driver, rotated at 10 MB × 5 files per container
(at most 50 MB each). The engine logs JSON lines on stderr:

```sh
docker compose logs -f fetch-engine
docker compose logs reader
```

`FETCH_ENGINE_LOG_LEVEL` in `.env` sets the level (`debug`, `info`, `warn`, `error`).

## Errors

| Error | Meaning | What to do |
|---|---|---|
| Compose: `set FETCH_ENGINE_VERSION ...` | `.env` incomplete | Fill `.env` from `.env.example` |
| Compose: pull access denied for `fetching-engine-jina-reader` | The Reader image isn't on this host | Run `scripts/build-reader-image.sh` here, or `docker load` it |
| `build-reader-image.sh` exits 1 | Clone, checkout, npm or Docker build failed | Read the failing step's output; rerun (each run starts from a clean checkout) |
| Compose: image `fetch-engine:<version>` not found | Not built or not loaded on this host | `docker compose build`, or `docker load` the saved image |
| Engine exits 1 at start, `invalid configuration` or startup error | Missing file, wrong owner, bad profile, missing secret | Read the log line, fix, `docker compose up -d` |
| Container `unhealthy` | `/healthz` not 200 for 3 checks: hung process or ops listener off | Check logs; `healthcheck` needs the ops listener on |
| Fetches fail with `backend_unavailable` | Reader down or still starting | `docker compose logs reader` |

## Prometheus

Prometheus is not part of this project. Point an existing one at the ops port:

```yaml
scrape_configs:
  - job_name: fetch-engine
    scrape_interval: 15s
    static_configs:
      - targets: ["<engine host>:9464"]
```

Reference queries:

| Question | PromQL |
|---|---|
| Failure ratio (caller-visible, excluding cancels and shutdown) | `sum(rate(fetch_engine_fetch_results_total{state="failed",reason!~"canceled\|shutting_down"}[5m])) / sum(rate(fetch_engine_fetch_results_total[5m]))` |
| Refused at the door, by reason | `sum by (result) (rate(fetch_engine_admissions_total{result!="accepted"}[5m]))` |
| Queue saturation | `sum(fetch_engine_queue_tasks) / fetch_engine_queue_capacity_tasks` |
| p95 queue wait | `histogram_quantile(0.95, sum by (le) (rate(fetch_engine_queue_wait_seconds_bucket{attempt="first"}[5m])))` |
| Reader pool saturation | `fetch_engine_pool_used_units{pool="reader"} / fetch_engine_pool_capacity_units{pool="reader"}` |
| Retry rate by reason | `sum by (profile, reason) (rate(fetch_engine_retries_total[5m]))` |
| Reader down | `rate(fetch_engine_attempts_total{outcome="backend_unavailable"}[5m]) > 0` |
| Targets throttling us | `sum by (backend, code) (rate(fetch_engine_attempts_total{code=~"429\|503"}[5m]))` |
