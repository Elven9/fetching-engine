# Component: Blob Store

Status: final (2026-12-25). Parent: [v0.1-design.md](../../v0.1-design.md).

## Responsibility

Store, retrieve and delete immutable content. It does nothing else.

- **No policy.** The store doesn't decide whether to write, which version number to use, when
  content changed, or when to delete. Callers make those decisions. In v0.1 the only caller
  is the API handler, which writes each `stored` result once under its request ID (api-server.md).
- **Refs are the store's own business.** The store generates every ref, and only the store can
  interpret it, mapping it to a location in its backend. Outside the store, a ref is an opaque
  string. Each implementation chooses its own format.
- **The medium is swappable** (local disk now; hot / cold tiers or object storage later). The
  medium itself is out of scope.

## Interface

```go
package blob

type PutRequest struct {
    Key         string            // resource key, chosen by the caller
    Version     int               // version number, chosen by the caller (>= 1)
    Data        io.Reader
    ContentType string
    SHA256      string            // hex digest the caller computed; the store verifies it
    ExpiresAt   time.Time         // a hint only; zero = keep. A store may map it to a lifecycle rule
    Labels      map[string]string // free-form metadata: source URL, fetched at, target status, ...
}

type Meta struct {
    Key         string
    Version     int
    ContentType string
    Size        int64     // set by the store
    SHA256      string
    CreatedAt   time.Time // set by the store
    ExpiresAt   time.Time
    Labels      map[string]string
}

type Store interface {
    // Put writes one immutable object for (Key, Version) and returns its ref.
    Put(ctx context.Context, req PutRequest) (ref string, err error)

    // Get opens the object behind a ref. The caller must close the reader.
    Get(ctx context.Context, ref string) (io.ReadCloser, Meta, error)

    // Metadata returns only the metadata of the object behind a ref, without opening the content.
    Metadata(ctx context.Context, ref string) (Meta, error)

    // Delete removes the object behind a ref. Deleting a missing object is not an error.
    Delete(ctx context.Context, ref string) error
}
```

## Ref Properties

The format belongs to each implementation. Every implementation must guarantee these:

| Property | Meaning |
|---|---|
| Opaque | Callers store and pass refs on, and never parse or build them |
| One version | A ref resolves to exactly one `(Key, Version)` object |
| Immutable | A ref always returns the same bytes until it is deleted |
| URL-safe | Usable as a URL path segment without escaping |
| Store-scoped | Only valid for the store that issued it. Switching implementations does not carry old refs over |

## Behavior

- **No overwrite.** A `Put` for an existing `(Key, Version)` fails with `ErrExists`. This is the
  safety net if two writers race for the same version.
- **Reuse after delete is allowed.** Once an object is deleted, a `Put` for the same
  `(Key, Version)` succeeds, and it may produce the same ref as before. The store keeps no record
  of deletes. Callers that must not hand out a ref twice for different content have to avoid
  reusing `(Key, Version)` themselves (the API handler uses a unique request ID per fetch). That is a
  versioning policy, decided outside the store.
- **Atomic.** After a `Put` returns an error (including a cancelled `ctx`, a failed read from
  `Data`, or a hash mismatch), nothing is visible.
- **Integrity.** The store hashes `Data` while it streams it in, and rejects the write with
  `ErrChecksum` if the result differs from `SHA256`.
- **Expiry is a hint.** `ExpiresAt` is stored in `Meta`. Stores without a lifecycle feature
  ignore it, and deleting expired objects stays the caller's job.
- **Streaming.** `Put` reads to EOF and `Get` returns a stream. Neither buffers the whole
  object.
- **Concurrency.** Every method is safe for concurrent use.
- **Not exposed directly.** Clients read through the API server (`GET /v1/blobs/{ref}`).

## Errors

| Error | Meaning | Caller behavior |
|---|---|---|
| `ErrExists` | `(Key, Version)` is already stored | A key-reuse bug or a race. API: 409 `already_stored` |
| `ErrNotFound` | No object for this ref (never existed, or deleted). Returned by `Get`, `Metadata` | API: 404 `blob_not_found` |
| `ErrInvalidRef` | Not a ref this store issued | API: 404 `blob_not_found` |
| `ErrChecksum` | The data didn't match `SHA256` | The request fails with `storage_error` |
| `ErrTooLarge` | The medium refused the size | The request fails with `storage_error` |
| anything else | I/O or medium failure | Retry once, then fail the request with `storage_error` |

Check them with `errors.Is`.

## Future Extension: Tiers

A hot / cold store may add an optional capability interface, e.g. `Evict(ctx, ref)` to drop the
hot copy and keep the cold one. Callers detect it with a type assertion. It is not part of
v0.1.

## v0.1 Implementation: Local Filesystem

- Content and a `.meta.json` sidecar live under a root directory. `Metadata` reads only the sidecar. The path and ref format are
  internal to the implementation.
- Put: write a temporary file while hashing, fsync, then do a no-overwrite commit (`link`, then
  `unlink` of the temp file). Write the sidecar the same way. An object without its sidecar
  counts as missing.
- Startup: delete temporary files older than one hour.

## Decisions

- Access is by ref only. No by-key lookup (`Stat(key, version)`) in v0.1. `Metadata(ref)` covers
  metadata-only reads.

## Implementation Plan

1. The filesystem store, with a shared conformance test suite that any later store must also pass
   (Ref Properties, Behavior, Errors).

## Open Questions

None for now.
