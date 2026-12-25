# Component: Executor

Status: final (2026-12-25). Parent: [v0.1-design.md](../../v0.1-design.md).

## Responsibility

Run **one attempt** of one task through a low-level backend (Reader, HTTP, future engines),
turn the response into an `AttemptResult`, and deliver it on a channel. The final,
caller-facing `FetchResult` is the Scheduler's (see scheduler.md).

- **Stateless.** No queues, counters or caches between attempts. Anything stateful it needs
  (resolved identities, HTTP connection pools) is injected as a dependency.
- **Facts only.** It reports what happened. It never retries, and it never decides whether to
  retry. That is the Scheduler's decision, so every retry goes through the rate limit as a new
  task.
- **No storage.** It never touches the blob store. The API handler writes `stored` results
  after the final result arrives.

## Request Flow (context passing)

```
API handler:  task, err := admission.Build(req)        // no ctx; err → 4xx
              results := scheduler.Submit(ctx, task)   // ctx = the HTTP request's context
              res := <-results                         // final scheduler.FetchResult
              if mode == stored: ref := blob.Put(...)  // 409 on ErrExists

Scheduler:    queue (task, ctx) → token + slot → lease
              attempt := executor.Start(ctx, task, lease)
              r := <-attempt
              retry? → queue task.Next() with the same ctx, after backoff
              else   → results <- FetchResult built from r
```

- **Admission** builds a `Task` from the request. It has no context and no side effects.
- **The Scheduler** receives the context with the task in `Submit`, and keeps them together
  while the task is queued or waiting in backoff.
- **The Executor** receives the same context in `Start`, and derives every backend call from
  it. A client disconnect cancels the queue entry, the backoff wait, or the running backend
  call, depending on where the task is.

## Interface

```go
package executor

// Task is one attempt's worth of work. Built by admission.Build, immutable.
// A retry is a new Task from Next(): same request, Attempt+1.
type Task struct {
    RequestID string       // from the API handler, the same on every attempt
    Attempt   int          // 1 for the first try
    URL       string       // normalized
    Method    string
    Header    http.Header  // HTTP backend only
    Body      []byte       // HTTP backend only
    Backend   BackendKind  // reader | http
    Cost      CostClass    // http | light | heavy (read by the Scheduler)
    PacingKey string       // read by the Scheduler
    Profile   *profile.Profile // loaded once at startup, never changed (admission.md)
}

func (t Task) Next() Task

// Lease is the slot the Scheduler granted. Release is idempotent.
type Lease interface{ Release() }

type Executor struct {
    Backends map[BackendKind]Backend
    Identity IdentityProvider
}

// Start runs one attempt in a new goroutine and returns a channel that receives exactly one
// AttemptResult.
func (x *Executor) Start(ctx context.Context, t Task, l Lease) <-chan AttemptResult

// AttemptResult is defined below.
```

### AttemptResult

The facts of **one attempt**. It is not what the caller sees: the Scheduler reads it, decides on
a retry, and builds its own `FetchResult` from the last attempt (scheduler.md).

```go
type AttemptResult struct {
    RequestID      string
    Attempt        int
    Backend        BackendKind
    Target         TargetStatus
    FinalURL       string
    Content        *Content      // nil when Err is set
    Err            *Error        // nil when the backend returned a response
    SessionExpired bool          // Target.Code is 401/403, or FinalURL matches the profile's session.login_url
    RetryAfter     time.Duration // the target's Retry-After (HTTP backend only); 0 = not given
    Duration       time.Duration
}

type TargetStatus struct {
    Class TargetClass // unknown | ok | client_error | server_error
    Code  int         // exact status; 0 when unknown (Reader 2xx/3xx)
}

type Content struct {
    Type   string // media type; text types always carry charset=utf-8
    Text   bool   // true: Data is UTF-8 text (API encoding utf8); false: binary (base64)
    Size   int64  // len(Data)
    SHA256 string // hex digest of Data
    Data   []byte // after transcoding
}

type Error struct {
    Class   Class
    Message string
}
```

`TargetStatus`, `Content` and `Error` are shared with the Scheduler's `FetchResult`. Flags
(`target_error`, `session_expired`, `retries_exhausted`, …) are not set here. The Scheduler
derives them from these facts.

### Backends

```go
type Backend interface {
    Kind() BackendKind
    Fetch(ctx context.Context, req Request) (Response, error) // error is always *Error
}

type Request struct {
    URL      string
    Method   string
    Header   http.Header
    Body     []byte
    Identity ResolvedIdentity
    Reader   *ReaderOptions // reader backend: from the profile
    HTTP     *HTTPOptions   // http backend: timeouts, max body, redirects
}

type Response struct {
    Target      TargetStatus
    FinalURL    string
    ContentType string
    Body        []byte        // fully read, within max_body
    RetryAfter  time.Duration // http backend only
}

// IdentityProvider is built once at startup (see Secrets). Lookups never fail at runtime:
// every identity a profile names was resolved, or the server did not start.
type IdentityProvider interface {
    Identity(name string) ResolvedIdentity
}

type ResolvedIdentity struct {
    Name      string
    Cookies   []*http.Cookie
    Headers   http.Header
    UserAgent string
    Locale    string
    ProxyURL  string
}
```

**Identities are fully static in v0.1.** A `ResolvedIdentity` is exactly the profile's config with
its `secret://` references resolved. Nothing seen at runtime changes it: a `Set-Cookie` from the
target is never kept or sent on a later request. Both backends send the same identity. An
expired session shows up as `SessionExpired`, and an operator updates the secret and restarts.

### Secrets

v0.1 keeps secrets in **one plain key-value file**, read **once at startup**.

- **Path:** the `secrets_file` setting (e.g. `/run/secrets/fetch-engine.env`). Optional: with no
  file, any `secret://` reference fails the startup.
- **Format:** one `key=value` per line.
  - Split on the first `=`, so values may contain `=` (cookies often do).
  - The key is trimmed and must match `[A-Za-z0-9._/-]+`. The value is the rest of the line,
    as is: no quotes, no escapes, no variable expansion. A trailing `\r` is dropped.
  - Blank lines and lines starting with `#` are skipped.
  - A duplicate key, or a non-empty line without `=`, fails the startup.

  ```
  # fetch-engine secrets
  mops/jsessionid=ABCD1234==
  mops/token=eyJhbGciOi...
  ```
- **Reference:** `secret://<key>`, allowed in identity `cookies` and `headers` values and in
  `proxy_url`. Any other value is a literal.
- **Resolution at startup:** every identity is resolved into a `ResolvedIdentity` right after
  the profile config loads. A reference to a missing key fails the startup, naming the
  reference and never a value.
- **Rotation:** edit the file and restart the server. There is no reload in v0.1.
- **Never shown:** values never appear in logs, errors, `AttemptResult` or `FetchResult`. The
  file should be `0600` and git-ignored. Its permissions are the deployment's job.

## Attempt Steps

Inside the goroutine started by `Start`:

1. `defer`: recover a panic into `Err{internal}`, release the lease (idempotent), and send the
   result. The send always happens exactly once.
2. If `ctx` is already done, finish as `canceled` without calling a backend.
3. Look up the profile's identity (already resolved at startup; cannot fail). A profile without
   an `identity` (including the built-in defaults) gets an empty `ResolvedIdentity`.
4. Build the backend `Request` from the task and the profile.
5. Call `Backend.Fetch(ctx, req)`. The backend applies its own deadlines from the profile
   (connect, headers, body read) **inside** `ctx`. These stay even though the API has no
   request timeout, because they guard against a stalled target.
6. The backend reads the body completely, failing with `body_too_large` above `max_body`
   (raw bytes, before transcoding).
7. **Release the lease** as soon as the transfer is over, so transcoding never holds a slot.
8. Transcode text to UTF-8, using the rules in api-server.md (Text and encoding). Compute
   `Size` and `SHA256` on the result.
9. Set `Target`, `FinalURL` and `SessionExpired`.

An attempt either has a response (`Content` set, even for a 4xx/5xx from the target) or an
`Err`, never both.

## Channel Rules

- **Buffered with capacity 1, exactly one send.** The send never blocks, even if nobody is
  reading anymore (the client disconnected and the Scheduler dropped the task).
- **Always a result.** Cancellation becomes `Err{canceled}`, and a panic becomes
  `Err{internal}`. Neither ends the goroutine silently.
- **Never closed without a send.** The channel may be closed after the send.
- **Lease release is the Executor's job.** The Scheduler may call `Release` again when it
  receives the result, as a safety net. The second call is a no-op.

## Error Classes

Facts about what went wrong. The Scheduler's retry policy (`retry.on` in the profile) refers to
these names and to target codes.

| Class | Meaning | Typical source |
|---|---|---|
| `backend_unavailable` | The backend itself failed: Reader unreachable, Reader 5xx, `ServiceNodeResourceDrainError` | Reader adapter |
| `target_unreachable` | The target couldn't be reached or gave nothing: DNS, connection refused, TLS error, Reader 400 / 422 (other than timeout or size) | Both |
| `target_timeout` | A deadline passed while talking to the target (ours, or Reader's 422 timeout) | Both |
| `target_forbidden` | A private or internal destination (HTTP dialer check, or Reader 451) | Both |
| `body_too_large` | The response exceeded `max_body` (HTTP), or Reader's 422 `file too large` | Both |
| `reader_contract` | Reader answered in a shape we don't recognize | Reader adapter |
| `canceled` | The context was cancelled | Executor |
| `internal` | A panic or a bug | Executor |

A 4xx/5xx from the target is **not** an error. It is a response with `Target.Class` set. The
Scheduler turns that into a `done` result flagged `target_error`. The Scheduler adds `shutting_down` (scheduler.md), and the API handler adds `storage_error`.

## Backend: Reader Adapter

Request mapping:

- `POST /` with a JSON body and `Accept: application/json`.
- Always sent: `x-no-cache: true` and `base: final`.
- From the identity: cookies in the `x-set-cookie` header (`name=value` joined by `, `, `%` escaped
  as `%25`), and `customHeader`, `userAgent`, `locale`, `proxyUrl`. The `setCookies` body field
  is ignored by the pinned image (an absent header still counts as present), verified
  2026-12-25. Reader re-encodes cookie values on the wire (`=` → `%3D`), so values outside the
  URL-safe set reach the target changed.
- From the profile's `reader` block: `engine`, `respondTiming`, `respondWith`, selectors,
  the `markdown` style, `timeout`. There are no per-request options.

### Reader result contract

Verified on 2026-12-25 against the test Reader on host `ews`. That image is `reader:local`
(`sha256:f03bdb61…`), a local build, not the digest pinned in
[jina-reader-deploy.md](../../survey/jina-reader-deploy.md). The production image must be one the
contract test passes on. Background:
[jina-reader.md § Target HTTP status code](../../survey/jina-reader.md#target-http-status-code).

**Envelope.** A JSON body `{code, status, data}` on 200, and `{code, status, name, message}`
otherwise. A body that isn't JSON, or a 200 without a `data` object, is `reader_contract`.

**`data.warning`** is a list of messages joined with `\n`. A missing key and `""` both mean
no warning. The adapter splits it into lines:

- A line matching `^Target URL returned error (\d{3})` gives the target status. Reader emits it
  for any status below 200 or from 400 up.
- Every other line is advisory and doesn't change the result: "not yet fully loaded", hidden
  iframe, hidden shadow DOM, CAPTCHA, cached snapshot. The adapter logs these lines. They are not
  returned to the caller in v0.1.

| Reader response | Result |
|---|---|
| 200, no target-status line | `Target{ok, 0}`, `FinalURL = data.url`, `Body` = `data.content` (markdown), `data.html` or `data.text`, following `respond_with` (may be empty, e.g. a target 204) |
| 200, a target-status line with code `n` | `Target{client_error \| server_error, n}`, body kept (it may be Chrome's "HTTP ERROR" page) |
| non-200 with `{name, message}` | mapped by `name`, then by `message` (below) |
| connection error or timeout to Reader | `backend_unavailable` (`target_timeout` if our deadline expired first) |

| `code` / `name` | `message` | Class |
|---|---|---|
| 400 `ParamValidationError` | e.g. `Domain '…' could not be resolved` | `target_unreachable` |
| 422 `AssertionFailureError` | contains `TimeoutError` (browser: `Navigation timeout of N ms exceeded`) or `Timeout was reached` (curl) | `target_timeout` |
| 422 `AssertionFailureError` | contains `file too large` | `body_too_large` |
| 422 `AssertionFailureError` | anything else (`Unexpected empty file`, `net::ERR_…`, …) | `target_unreachable` |
| 451 `SecurityCompromiseError` | `Request to localhost or non-public IP` | `target_forbidden` |
| `ServiceNodeResourceDrainError`, any 5xx | | `backend_unavailable` |
| anything else | | `reader_contract` |

- Every 422 is `AssertionFailureError`, so only the message tells the cases apart. Messages are
  not a stable API; that's why the image is pinned and the contract test is required.
- **Deadline.** Reader can overrun its `timeout` by about 3s: `timeout: 3` failed after 6.0s,
  `timeout: 10` after 13.0s. The adapter always sends the profile's `reader.timeout` (built-in
  default 30s), and its own deadline is that value + 15s. A target timeout is therefore reported
  by Reader as `target_timeout`, not by us as `backend_unavailable`.
- `assertStatusCode` is not used. `Retry-After` is never available.
- **Contract test.** A test suite runs against a real Reader with the image to be deployed. It
  must pass before the pinned digest changes. It covers every row above:
  - OK;
  - 404 and 500;
  - a redirect with `base: final` (`data.url` is the final URL);
  - a target 204 (empty content plus an advisory warning);
  - an unresolvable domain;
  - a browser and a curl target timeout;
  - an empty file;
  - a private IP and loopback.

## Backend: HTTP

**TLS is uTLS everywhere.** Every TLS connection the HTTP backend makes to a target or a proxy
uses [uTLS](https://github.com/refraction-networking/utls) instead of `crypto/tls`, with a
browser ClientHello. Reason: Go's default TLS fingerprint is blocked by some sites, and one client
for every target is simpler than choosing per host.

- **ClientHello.** `engine.tls.hello` (admission.md, Profile File): `chrome` (default,
  `utls.HelloChrome_Auto`) | `firefox` (`HelloFirefox_Auto`). It is engine-wide, with no
  per-profile override. The uTLS version is pinned in `go.mod`, because `_Auto` follows the
  library version.
- **ALPN.** It offers `h2` and `http/1.1`, as the browser does. The negotiated protocol picks the
  transport: `golang.org/x/net/http2` for `h2`, and HTTP/1.1 otherwise. Connections are pooled per
  (host, port, proxy). `net/http` can't do this alone: it only detects `h2` on a `*crypto/tls.Conn`.
- **Out of scope.** HTTP/2 frame fingerprints (SETTINGS, priority, header order) stay Go's.
- **User agent.** The ClientHello says "Chrome", so identities should send a Chrome UA. The
  built-in defaults set one (admission.md). A mismatch isn't checked; it's the operator's
  config.
- **Certificates.** They are verified against the system roots, with SNI set to the URL host.
  The roots are injectable so tests can use a local CA.
- **Proxy.** `proxy_url` (`http`, `https` or `socks5`) is dialed by the backend itself. It never
  goes through `Transport.Proxy`, because `net/http` would do its own `crypto/tls` handshake
  inside a CONNECT tunnel. The backend sends `CONNECT <checked IP>:<port>` (or the SOCKS
  equivalent), then runs uTLS over the tunnel, with SNI set to the hostname.
- **Private network check.** The backend resolves the host itself and refuses with
  `target_forbidden` if any resolved IP is forbidden by admission.md's Private Network Policy.
  It then connects to a checked IP, directly or through the proxy. This happens on every new
  connection and every redirect hop, so DNS rebinding can't get around it.
- **Dialing.** The raw TCP dial function and the resolver are injected through the constructor,
  so tests can route every host to a local fake origin.
- Deadlines, all derived from `ctx`:
  - dial: 10s;
  - TLS handshake: 10s;
  - response headers: from the profile;
  - whole body: from the profile, enforced as a read deadline so a target that stalls mid-body
    can't hang.
- **Body in memory.** The body is read completely into memory, up to `max_body` (32 MB by
  default). This keeps the lease accounting exact. The worst case is about 1 GB with 32 HTTP
  slots, plus the transcoded copy. Accepted for v0.1.
- Redirects:
  - followed up to `follow_redirects`;
  - a 301/302/303 after a POST becomes a GET without the body, as Go does by default;
  - a 307/308 keeps the method;
  - `FinalURL` is the last URL.
- Cookies: the identity's static cookies are sent on every request, including each redirect hop.
  There is no cookie jar: a `Set-Cookie` from the target is ignored. Known limit: a site that
  sets a cookie on a redirect and requires it on the next hop will fail.
- `RetryAfter` is parsed from the `Retry-After` header, in either seconds or date form.
- `Target` always has an exact `Code`.

**Reader adapter connection.** The adapter reaches Reader over the internal network with plain
`net/http`. No fingerprint matters on that hop. Reader's own fetches use its Chrome.

## Adding a Backend

A new low-level engine (e.g. another renderer) needs:

1. A `Backend` implementation and a new `BackendKind`.
2. A routing rule and a cost class in Admission.
3. A pool in the Scheduler config.

The Executor itself does not change.

## Implementation Plan

1. The Executor shell (`Start`, the channel rules, panic recovery, lease release), tested with a
   fake backend.
2. Secrets file parsing and identity resolution.
3. The HTTP backend's uTLS dialer and protocol switch, against a local TLS origin (local CA)
   serving `h2` and HTTP/1.1, directly and through local HTTP and SOCKS5 proxies.
4. The rest of the HTTP backend, against a local fake origin through the injected dialer:
   deadlines, redirects, the private network check (including a rebinding resolver),
   `max_body` and transcoding.
5. An opt-in network test comparing the JA4 fingerprint from a public TLS echo service with the
   configured browser's.
6. The Reader adapter, unit-tested on recorded responses, plus the contract test against the
   pinned image. The test Reader on host `ews` (`ssh ews`) is available for it.

## Open Questions

None for now.
