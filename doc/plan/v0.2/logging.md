# Logging

Status: final (2026-12-25). Main design: [v0.2-design.md](../../v0.2-design.md).

## Responsibility

Does:

- Fix what each level means, and which events are logged at which level.
- Fix the standard fields every line carries, and the field names and units.
- Add one summary line per fetch request, and per-attempt lines at `debug`.
- Fix what must never be logged.

Does not:

- Change the output: v0.1's `slog` JSON handler on stderr stays, and `-log-level` stays.
- Ship, store or rotate logs (Docker's `json-file` driver rotates, [build-deploy.md](build-deploy.md#compose-deployment)).
- Replace metrics: counts and rates come from [metrics.md](metrics.md), not from log parsing.

## Level Policy

| Level | Meaning | Operator | Examples |
|---|---|---|---|
| `error` | An engine bug or a broken dependency; a request got a wrong or no answer because of us | Act now | panic, `internal`, `reader_contract`, blob store failure, impossible states |
| `warn` | Degraded but handled; harmless once, a problem if it repeats | Watch | Reader unavailable, blob put retried, queue full, drain timeout |
| `info` | Lifecycle, one summary per request, caller and target failures | Record | listening, `fetch finished`, `fetch refused`, key paused |
| `debug` | Per-attempt and scheduling detail | Debug only | `attempt finished`, retry scheduled, lease held too long |

Rules:

- **Target failures are never above `info`.** A target 4xx/5xx, timeout, DNS failure or
  forbidden destination is the target's problem; it shows in the summary line's `reason`.
- **Caller errors are `info`.** A 400 or 403 is the caller's problem (`fetch refused`).
- **Each problem is logged once at its level, where it is detected.** The summary line is always
  `info`, even when the request failed because of an `error` logged elsewhere; `request_id`
  links them.

## Standard Fields

| Field | Type | On | Meaning |
|---|---|---|---|
| `time`, `level`, `msg` | — | every line | `slog` defaults. `msg` is a fixed event name from the catalog, never formatted with values |
| `component` | string | every line | `app`, `api`, `scheduler`, `reader`, `http`, `blob`, `ops`, `metrics` |
| `request_id` | string | every request-scoped line | The ULID from the API handler |
| `error` | string | lines about a failure | The Go error text. v0.1's mixed `err` key becomes `error` |
| `host`, `path` | string | lines about a target | See Redaction |
| `*_ms` | integer | durations | Milliseconds, e.g. `duration_ms`, `queue_wait_ms`. v0.1's `drain_timeout` string becomes `drain_timeout_ms` |

`component` is set once with `logger.With("component", …)` in `internal/app` and passed to each
component. The Scheduler and the Reader adapter stop using `slog.Default()` and take a logger
(`scheduler.New` and `reader.New` get a `*slog.Logger` parameter; nil = discard). The
Scheduler's lease debug mode checks its own logger's level.

## Redaction

Never logged, at any level:

- Query strings, fragments and userinfo of target URLs. A target is logged as `host` and
  `path` only; `path` is cut to 256 bytes.
- Request or response headers, cookies, bodies, content.
- Secret values or identity contents (identity names are allowed).
- The API bearer token.

Paths can still carry tokens on some sites; that is accepted, and such targets should put the
token in an identity header instead.

## Request Summary Line

The API handler logs `fetch finished` at `info` once per accepted `POST /v1/fetch`, after the
response is written or the client is gone. Built from `api.FetchOutcome`
([metrics.md](metrics.md#api-handler)) plus the request.

| Field | Example | Meaning |
|---|---|---|
| `request_id` | `01JH…` | |
| `host`, `path` | `mops.twse.com.tw`, `/mops/web/t05st01` | Requested URL, redacted |
| `method` | `GET` | |
| `mode` | `transient` | |
| `profile` | `mops` | `default` for the built-in defaults |
| `backend`, `cost` | `reader`, `light` | |
| `status` | `200` | HTTP status written; `499` when the client was gone, `503` for shutdown |
| `state`, `reason` | `done`, `target_error` | As in `fetch_results_total` |
| `flags` | `["target_error"]` | Omitted when empty |
| `target_class`, `target_code` | `client_error`, `404` | |
| `attempts` | `2` | |
| `queue_wait_ms` | `1012` | `FetchResult.QueueWait` |
| `duration_ms` | `2350` | Submit → final result |
| `bytes` | `18234` | `content.size`; omitted when failed |

It replaces v0.1's `client gone` and `request cancelled by drain` lines (now `status` 499 /
`reason: canceled` and `status` 503 / `reason: shutting_down`).

Volume: one line of about 400 bytes per request. The expected rate is low (personal use), so
the 50 MB rotation keeps days of logs; at a sustained 10 requests/s it would keep about
3.5 hours, and then `max-size` should be raised.

## Event Catalog

The complete list for v0.2. A new event needs a row here (while v0.2 is in progress) with its
level justified by the Level Policy.

### app / ops / metrics

| `msg` | Level | Fields |
|---|---|---|
| `invalid configuration` | error | `error` |
| `configuration loaded` | info | v0.1 fields |
| `listening` | info | `addr`, `ops_addr` (`off` when disabled), `auth`, `version`, `revision` |
| `shutting down` | info | `drain_timeout_ms` |
| `drain ended before every request finished` | warn | `error` |
| `scheduler did not finish its running attempts` | warn | `error` |
| `server stopped` | error | `error` (listener failure) |
| `stopped` | info | — |
| `metrics collection failed` | error | `error` (from `promhttp` with `ContinueOnError`) |

### api

| `msg` | Level | Fields |
|---|---|---|
| `fetch finished` | info | Request Summary Line |
| `fetch refused` | info for `invalid_request`, `mode_not_supported`, `host_forbidden`, `shutting_down`; warn for `queue_full` | `request_id`, `status`, `code`, `field` (when set), `host`/`path` (when the URL parsed), `retry_after_ms` (`queue_full`) |
| `blob put failed, retrying once` | warn | `request_id`, `error` |
| `blob put failed` | error | `request_id`, `error` |
| `blob store failed` | error | `ref`, `error` |
| `blob stream ended early` | info | `ref`, `error` |
| `drain timeout reached, cancelling in-flight requests` | warn | — |
| `in-flight requests did not return after cancellation` | error | — |
| `panic in handler` | error | `method`, `path` (API path), `panic` |
| `scheduler closed the result channel without a result`, `done result without content`, `admission returned an unexpected error`, `admission returned an unknown error code`, `scheduler submit failed` | error | `request_id`, `error` (v0.1 impossible-state lines, unchanged) |

### scheduler

| `msg` | Level | Fields |
|---|---|---|
| `attempt finished` | debug | `request_id`, `attempt`, `backend`, `cost`, `outcome` (as in `attempts_total`), `target_code`, `duration_ms`, `queue_wait_ms` |
| `attempt failed` | error for `internal`, `reader_contract`; warn for `backend_unavailable` | `request_id`, `attempt`, `backend`, `error_class`, `error` (the `Err.Message`) |
| `retry scheduled` | debug | `request_id`, `attempt` (the next one), `reason`, `delay_ms` (replaces v0.1's `scheduler: retrying attempt`) |
| `key paused` | info | `pacing_key`, `profile`, `target_code`, `pause_ms` |
| `starvation guard on` | info | `waited_ms` |
| `lease held too long` | debug | v0.1 fields (prefix `scheduler:` dropped; `component` replaces it) |

`pacing_key` may be a generated `site:<eTLD+1>` key; hosts are allowed in logs, only not in
metric labels.

### reader / http backends

| `msg` | Level | Fields |
|---|---|---|
| `reader advisory warning` | info | `request_id`, `host`, `path`, `warning` (v0.1 logged the full URL; it is redacted now) |

## Errors

Logging never fails a request. A write error on stderr is ignored, as with `slog`'s JSON handler.

## Implementation Plan

1. Logger injection: `component` loggers built in `internal/app`; `scheduler.New` and
   `reader.New` take a logger. Rename `err` → `error`, `drain_timeout` → `drain_timeout_ms`.
2. A `redact` helper (`host`, `path` from a URL, 256-byte cut) with table tests including
   userinfo, query, fragment, IDN hosts and long paths.
3. `fetch finished` and `fetch refused` in the API handler, replacing `client gone` and
   `request cancelled by drain`; handler tests capture logs with a test handler and assert one
   summary line per accepted request with the fields above.
4. Scheduler lines (`attempt finished`, `attempt failed`, `retry scheduled`, `key paused`,
   `starvation guard on`) with tests on a captured logger.
5. A test that runs a fetch with an identity cookie, header and a query string, and asserts no
   secret value, query or token appears in any log line at `debug`.

## Open Questions

None for now.
