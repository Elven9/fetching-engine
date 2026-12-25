# Component: API Server

Status: final (2026-12-25). Parent: [v0.1-design.md](../../v0.1-design.md).

## Responsibility

The engine's only entry point. It translates HTTP requests into calls on Admission and the Scheduler, waits for
the result, and streams stored blobs back. It is the only caller of the Scheduler and the blob store. It holds no state of its own and makes no policy
decisions.

v0.1 is **synchronous only**: every fetch is one HTTP call that returns the result. There are no
jobs, no job IDs to poll, and no async routes.

## Storage Modes

`mode` is a **request parameter only**: it says how this result is stored. Host profiles do not
set it. The default is `transient`.

| Mode | v0.1 | Fetch | Stored | Response |
|---|---|---|---|---|
| `transient` | ✅ | always live | no | the body is inline |
| `stored` | ✅ | always live | yes, kept forever (a retention policy comes later) | a ref to the stored blob |
| `versioned` | reserved | — | — | 400 `mode_not_supported` |

Rules:

- **No cache in v0.1.** Every request fetches the target. There's no reuse and no freshness
  window. A caller that wants the latest content simply fetches again.
- **No single-flight.** Identical requests in flight at the same time each fetch on their own.
  The Scheduler's rate limit still applies to each of them.
- **Failure stores nothing.** If the fetch fails, the request fails and nothing is written.
- **Every ref identifies exactly one stored object.** There's no "latest" ref.
- **`ErrExists` from the blob store → 409 `already_stored`.** The request fails, and nothing
  else is attempted.

## Routes

| Method | Path | Purpose |
|---|---|---|
| `POST` | `/v1/fetch` | Fetch and wait for the result |
| `GET` | `/v1/blobs/{ref}` | Stream a stored blob, with its stored `Content-Type` |
| `GET` | `/v1/blobs/{ref}/meta` | The blob's metadata as JSON (`blob.Store.Metadata`) |

### Request: `POST /v1/fetch`

```json
{
  "url": "https://mops.twse.com.tw/mops/web/t05st01",
  "method": "GET",
  "headers": {"Accept": "application/json"},
  "body": "co_id=2330&year=113",
  "body_encoding": "utf8",
  "profile": "",
  "mode": "transient"
}
```

| Field | Required | Meaning |
|---|---|---|
| `url` | yes | Target URL, `http` or `https` |
| `method`, `headers`, `body`, `body_encoding` (`utf8` \| `base64`) | no | HTTP backend only. Headers or a body on a Reader-routed request is a 400. A method the profile doesn't allow is a 400 |
| `profile` | no | Use this named profile instead of matching by host. An unknown name is a 400 `invalid_request` |
| `mode` | no | `transient` (default) \| `stored` |

Handler flow:

1. Decode the request and check `mode` (400 `mode_not_supported`). Generate the request ID (a
   ULID).
2. Call `admission.Build(req)`. An error is returned as a 4xx right away (admission.md, Errors).
3. Call `scheduler.Submit(r.Context(), task)`. `ErrQueueFull` → 429, `ErrClosed` → 503. Otherwise,
   wait on the channel.
4. With the final `FetchResult`:
   - `Err{canceled}` with the client gone: write nothing.
   - `Err{canceled}` during a drain, or `Err{shutting_down}`: 503 `shutting_down`.
   - `stored` with `state: done`: call `blob.Put` with `Key: request_id`, `Version: 1`,
     `ContentType` and `SHA256` from `content`, no `ExpiresAt`, and `Labels` `url`, `final_url`,
     `backend` and `target_code`. `ErrExists` → 409 `already_stored`. Any other error is retried
     once, then gives `state: failed` with `storage_error`. On success, fill in `blob`.
   - Then write the 200 response.

### Response

**200** whenever the engine ran the fetch, **including when the target failed**. A 200 means "the
engine did its job", and the body says what happened. This is the full result definition for
v0.1. Its internal form is the Scheduler's `FetchResult` (scheduler.md), plus the blob ref the API
handler adds for `stored`.

```json
{
  "request_id": "01JF3K...",
  "state": "done",
  "flags": [],
  "backend": "http",
  "target": {"class": "ok", "code": 200},
  "final_url": "https://example.com/data.csv",
  "content": {
    "type": "text/csv; charset=utf-8",
    "size": 18234,
    "sha256": "9f2c...",
    "encoding": "utf8",
    "data": "date,open,close\n..."
  },
  "blob": null,
  "error": null
}
```

| Field | Set when | Meaning |
|---|---|---|
| `request_id` | always | Log and support correlation only. It cannot be used to look anything up |
| `state` | always | `done`: a response was obtained (and stored, for `stored`). `failed`: nothing usable, `error` says why, nothing was stored |
| `flags` | always (may be empty) | `target_error` (the target answered 4xx/5xx; the content is its error page), `session_expired`, `retries_exhausted`, `backend_unavailable` |
| `backend` | always | `reader` \| `http` |
| `target` | always | The target website's HTTP status as seen by the backend: `{"class", "code"}`. `class`: `ok` (2xx/3xx) \| `client_error` (4xx) \| `server_error` (5xx) \| `unknown` (never reached). `code`: the exact status, or `0` when unknown. Reader does not report 2xx/3xx codes, so a successful Reader fetch is `{"ok", 0}`. No response headers in v0.1 |
| `final_url` | `done` | The URL after redirects, i.e. the page actually fetched. Reader: `data.url` (sent with `base: final`). HTTP backend: the last request URL |
| `content.type` | `done` | Media type of the returned bytes, always with `charset=utf-8` for text (see Text and encoding) |
| `content.size` | `done` | Bytes, after transcoding |
| `content.sha256` | `done` | Hex digest of the bytes, after transcoding |
| `content.encoding` | `done`, `transient` | `utf8` \| `base64` |
| `content.data` | `done`, `transient` | The content itself |
| `blob` | `done`, `stored` | `{"ref", "url"}`. `url` is `/v1/blobs/{ref}` |
| `error` | `failed` | `{"class", "message"}`. Classes are in executor.md, plus `storage_error`. `canceled` and `shutting_down` never reach a 200 (see Handler flow) |

When `state` is `failed`, `content` and `blob` are null.

### Text and encoding

**Every text result is returned and stored as UTF-8. Only binary data is base64.**

- **Reader results** are always text: `text/markdown`, `text/html` or `text/plain`, matching
  the profile's `reader.respond_with`. Reader already outputs UTF-8.
- **HTTP backend results** are text when the target's `Content-Type` is `text/*`,
  `application/json`, `*+json`, `application/xml`, `*+xml`, `application/csv` or
  `application/javascript`. They are then transcoded to UTF-8:
  1. Determine the source charset from the `Content-Type` charset, else a BOM, else
     (HTML / XML only) a `<meta charset>` / XML declaration. If none, assume UTF-8.
  2. Transcode with `golang.org/x/text` (Big5, Shift_JIS, GBK, ISO-8859-x, …). Invalid byte
     sequences become U+FFFD.
  3. Rewrite `content.type` to `charset=utf-8`.
- **An unknown charset label**, or a type that isn't on the text list (PDF, images, zip, …),
  is binary: no transcoding, `encoding: base64`, `content.type` as the target sent it.
- **Size limit.** `max_body` applies to the raw bytes before transcoding. A body over the limit
  fails the request (`error.class: body_too_large`). Nothing is truncated or stored.
- **Both modes store the same bytes.** `stored` writes the transcoded UTF-8 text, so
  `/v1/blobs/{ref}` and a `transient` response for the same fetch are identical.

## Errors

Errors are reserved for requests the engine refused or could not finish. Target failures are
never API errors.

```json
{"error": {"code": "invalid_request", "message": "url: scheme must be http or https", "details": {"field": "url"}}}
```

| HTTP | `code` | When |
|---|---|---|
| 400 | `invalid_request` | Malformed JSON, a bad URL, an unknown profile, a method the profile doesn't allow, headers or a body on a Reader request, a body over the limit |
| 400 | `mode_not_supported` | `versioned` or an unknown mode |
| 403 | `host_forbidden` | The URL points to a private or internal address. Always forbidden in v0.1 (see admission.md) |
| 404 | `blob_not_found` | Unknown, invalid or deleted ref |
| 409 | `already_stored` | The blob store returned `ErrExists` |
| 429 | `queue_full` | The Scheduler refused it. Sent with `Retry-After` |
| 503 | `shutting_down` | The server is draining |
| 500 | `internal` | A bug |

## Behavior

- **The call is the request's lifetime.** v0.1 has no server-side timeout. The caller decides how
  long to wait, and cuts the connection when it gives up. The request's context covers
  admission, queueing, execution, retries and the blob write, and it is cancelled when the
  client disconnects:
  - Still queued: the Scheduler removes it from its per-host queue right away, so a waiting
    request that was abandoned never takes a rate-limit token or a slot.
  - In a retry backoff: the delayed entry is removed.
  - Running: the Executor aborts the backend call, and the lease is released.
  - In every case, nothing is stored and no response is written.
- **Server timeouts.** `http.Server` has no `WriteTimeout`, because a long queue wait is
  legitimate. `ReadHeaderTimeout` stays set, to protect against slow clients.
- **Graceful shutdown.**
  1. Stop accepting new requests (503).
  2. Let in-flight calls finish up to a drain timeout.
  3. Cancel the rest. Those calls get 503 `shutting_down`.
- **Authentication.** v0.1 listens on localhost or a private network only, with an optional
  static bearer token from the environment. Callers are trusted, like the Reader setup.
- **Limits.** The request body is capped at 1 MB. A larger POST payload is a 400.

## Decisions

- No health or readiness routes in v0.1.
- No request or server timeout in v0.1. Abandonment is detected through the client's
  disconnect and context cancellation.
- A response body over the limit fails the request. Nothing is truncated.
- `mode` defaults to `transient`. Storing is opt-in.
- No per-request Reader options (`output`). Reader options come only from the profile.
- Every public host is allowed. A host with no matching profile uses the built-in defaults, and
  is routed by its method and URL like any other request. Private and internal addresses are
  always forbidden (admission.md, Private Network Policy).
- Callers cannot choose the backend. Admission routes each request: non-GET requests and JSON /
  CSV targets go to the HTTP backend, everything else goes to Reader (see admission.md).
- The Executor's per-backend deadlines (connect, headers, body read) stay. They guard against
  a target that stalls, which is separate from the caller giving up.

## Implementation Plan

1. Request decoding and validation, and error rendering.
2. `POST /v1/fetch` with a fake Admission and Scheduler: every branch of the handler flow,
   including disconnect and drain.
3. The blob routes against the filesystem store.
4. Graceful shutdown.

## Open Questions

None for now.
