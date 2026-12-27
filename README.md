# fetch-engine

A target-agnostic fetch management service. Callers send a URL in one synchronous HTTP call;
the engine decides whether, when, how often and as whom the fetch happens (admission, per-host
profiles, rate limits, concurrency caps, retries, static identities) and returns the result
inline or as a stored blob. Documents are fetched through a self-hosted
[Jina Reader](doc/survey/jina-reader.md); JSON / CSV and non-GET requests go through the
engine's own uTLS HTTP backend. See [doc/v0.1-design.md](doc/v0.1-design.md) for the design
and [doc/plan](doc/plan/README.md) for the component plans.

## Build and run

```sh
go build -o "$(go env GOPATH)/bin/fetch-engine" ./cmd/server
FETCH_ENGINE_READER_URL=http://localhost:3010 \
FETCH_ENGINE_BLOB_ROOT=/var/lib/fetch-engine/blobs \
fetch-engine -profile-file profiles.yaml -secrets-file /run/secrets/fetch-engine.env
```

Each flag falls back to its environment variable; a flag wins over the variable.

| Flag | Environment | Default | Meaning |
|---|---|---|---|
| `-listen` | `FETCH_ENGINE_LISTEN` | `127.0.0.1:8080` | Listen address (localhost or a private network only) |
| `-profile-file` | `FETCH_ENGINE_PROFILE_FILE` | none | Profile file (YAML, [admission.md](doc/plan/v0.1/admission.md#profile-file-yaml)); none = built-in defaults |
| `-secrets-file` | `FETCH_ENGINE_SECRETS_FILE` | none | Secrets file (`key=value` lines, [executor.md](doc/plan/v0.1/executor.md#secrets)); keep it `0600` and out of git |
| `-reader-url` | `FETCH_ENGINE_READER_URL` | required | Jina Reader base URL |
| `-blob-root` | `FETCH_ENGINE_BLOB_ROOT` | required | Root directory of the filesystem blob store |
| `-drain-timeout` | `FETCH_ENGINE_DRAIN_TIMEOUT` | `30s` | How long in-flight requests may finish on shutdown |
| `-log-level` | `FETCH_ENGINE_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error`; `debug` also logs leases held too long |
| — | `FETCH_ENGINE_TOKEN` | none | Optional static bearer token (environment only) |

Both files are read once at startup; any change needs a restart. Invalid config, a missing
secret or a missing required setting stops the server before it listens (exit 1). SIGINT /
SIGTERM drain the server gracefully. Logs are JSON on stderr.

`fetch-engine -version` prints `fetch-engine <version> (<revision>, <go version>)` and exits 0.
Release builds set the version and revision with the linker:

```sh
go build -ldflags "-X main.version=0.2.0 -X main.revision=$(git rev-parse HEAD)" ./cmd/server
```

`fetch-engine healthcheck` (used by the container healthcheck) GETs `/healthz` on the ops
listener at `FETCH_ENGINE_OPS_LISTEN` (default `127.0.0.1:9464`; an empty or wildcard host
means `127.0.0.1`) with a 2s timeout. It exits 0 on 200 and 1 otherwise, including when the
variable is `off`. It reads no other configuration.

## Deploy

The engine ships as a distroless linux/amd64 image (`Dockerfile`) and runs next to a locally
built Jina Reader image as one Docker Compose project. See [deploy/README.md](deploy/README.md)
for first-time setup, upgrades, ports, the Reader image build and the Prometheus scrape config.

## Checks

```sh
gofmt -l $(git ls-files '*.go')   # must print nothing
go vet ./...
go test -race ./...
```

## Opt-in tests

These need the network and are skipped by default.

- JA4 fingerprint of the HTTP backend against a public TLS echo service:

  ```sh
  FETCH_ENGINE_NETTEST=1 go test -v ./internal/executor/httpbackend/
  ```

- Reader contract test against a real Reader (the test Reader runs on host `ews`):

  ```sh
  ssh -N -L 3010:localhost:3010 ews   # in another terminal
  FETCH_ENGINE_READER_URL=http://localhost:3010 go test -run TestContract -v ./internal/executor/reader/
  ```
