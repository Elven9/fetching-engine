# v0.2 Scope (draft)

Status: draft (2026-12-25). Items agreed from the v0.1 review (`v0.1-review.md`). Each needs a
component plan before implementation; the open questions below are not decided yet.

## 1. Reader cookie patch

**Problem.** The pinned Reader URL-decodes `x-set-cookie` values and re-encodes them on the
wire (`abc==` → `abc%3D%3D`). Cookie values outside the URL-safe set reach the target
changed, so base64 session cookies fail on the Reader route. v0.1 accepts this.

**Direction.** Patch Reader so cookies pass unchanged, and pin the patched image.

Open questions:
- Fix the `x-set-cookie` path, or the `setCookies` body field? The body field is currently
  ignored, because an absent header counts as present.
- Upstream the patch, or carry a fork?
- The contract test gets a cookie value with `=`, `/` and `+` that must arrive unchanged.

## 2. Metrics exporter

**Problem.** The Scheduler keeps metrics in memory only (`(*scheduler.Local).Metrics()`). There is
no way to read them from outside.

Open questions:
- Exporter: Prometheus `/metrics`, periodic structured log lines, or OpenTelemetry?
- A `/metrics` route conflicts with v0.1's "no health or readiness routes". Does it need its own
  listener or auth?
- Which other components export metrics: Executor attempt durations per backend and class, API
  status codes, blob store errors?

## 3. Content-type based routing

**Problem.** Routing is rule-based and happens in Admission before any fetch, because the cost
class must be known before scheduling. A JSON or CSV endpoint without an extension, and without
a profile route, goes to Reader and comes back as markdown text.

Open questions:
- How the type is learned before the cost class is needed:
  - a probe (HEAD, or a ranged GET) as an extra scheduled attempt;
  - fetch with the HTTP backend first and hand HTML to Reader (double fetch, and Reader
    re-fetches);
  - Reader's own non-HTML passthrough.
- How a re-route interacts with pacing (one token or two), retries and `Task.Next()`.
- Whether to cache learned types per host or path pattern. v0.1 has no cache; this would be the
  first runtime state outside the Scheduler.
- What callers see: a flag, or the `backend` field changing mid-request.
