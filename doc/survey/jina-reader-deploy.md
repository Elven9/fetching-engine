# Jina Reader: self-hosted deployment

Deployed on vbm at `/home/syno-newbie/MY_TOOL/jina-ai-deploy` (Ubuntu, x86_64, 8 CPUs, 23 GiB RAM,
Docker 29.10, Compose v5.8), verified 2026-12-07. Overview: [jina-reader.md](jina-reader.md).

Image: `ghcr.io/jina-ai/reader` (GitHub Container Registry, public), built by
`.github/workflows/oss-image.yml` for amd64 + arm64 on every push to `main`. Tags `main`, `oss` and
`latest` all follow `main` (no release tags), so the compose file pins the digest.
Deployed digest: `sha256:9d045800ffa1bc95021cd4836899bd08cb2dcf343f65e60734ff2f274bd77f3e`.

1. `docker-compose.yaml`:

   ```yaml
   services:
     reader:
       image: ghcr.io/jina-ai/reader:main@sha256:9d045800ffa1bc95021cd4836899bd08cb2dcf343f65e60734ff2f274bd77f3e
       restart: unless-stopped
       init: true                    # reap leftover Chrome / soffice child processes
       ports:
         - "127.0.0.1:3010:8081"     # 8081 = HTTP/1.1 (8080 = h2c); 3000 is taken by Grafana
       # No LLM/VLM keys → LLM features stay off. Don't set NODE_ENV (Chrome --no-sandbox).
       deploy:
         resources:
           limits: { memory: 4g, cpus: "2" }
   ```

   No `.env`, no database, no bucket: stateless by decision; caching is done in our fetching system
   (see "Blob storage" in [jina-reader.md](jina-reader.md)).

2. Pull and start (image pull ~3 min; startup ~5 s: browser launch, then servers on 8080/8081):

   ```sh
   docker compose pull && docker compose up -d
   docker compose logs -f   # expect "Browser launched" and "Alternative Server listening on port 8081"
   ```

   The only warning at start is `OpenRouter API key not found` (expected: no LLM keys).

3. Access from the laptop through SSH port forwarding:

   ```sh
   ssh -N -L 3010:127.0.0.1:3010 vbm
   curl http://localhost:3010/https://example.com
   ```

   Callers reach the container from the Docker bridge (`172.18.0.1`), a private IP, so every request
   is "internal" (all gated options unlocked). Keep the port on localhost; only the management layer
   should reach it.

## Smoke tests (2026-12-07)

| Test | Result |
|---|---|
| `GET /https://example.com` | 200, `Title:` / `URL Source:` / `Markdown Content:` text |
| `POST /` JSON `{url, respondWith: "markdown", markdown: {headingStyle: "atx"}}` + `Accept: application/json` | 200 in 1.3 s, `data.content` with `# Example Domain` |
| `POST /` `{url, html, removeSelector: ["nav"]}` | 200 in 0.3 s; `nav` removed, `/about` → `https://myservice.local/about`; `<title>` added as a `# T` heading |
| `GET /<dummy.pdf URL>` | 200 in 0.4 s; title, published time, `Number of Pages: 1`, text |

Memory after the tests: 681 MiB of the 4 GiB limit.

## Operations

- Upgrade: `docker pull ghcr.io/jina-ai/reader:main`, test, put the new digest
  (`docker inspect --format '{{index .RepoDigests 0}}' ghcr.io/jina-ai/reader:main`) in the compose file,
  `docker compose up -d`.
- Stop / start: `docker compose stop` / `docker compose start` (`unless-stopped` keeps a manual stop
  across reboots).
- Concurrency is not limited inside Reader (one tab per browser request); the management layer in front
  must cap it. Raise `memory` / `cpus` after load-testing.
