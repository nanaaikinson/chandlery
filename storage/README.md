# storage

`Disk` — the driver-agnostic filesystem contract, mirroring the operations
Laravel exposes on `Storage::disk('name')`: `Put`/`PutString`/`Get`,
`Exists`/`Missing`, `Delete`, `Copy`/`Move`, `Size`/`LastModified`/
`ContentType`, `Url`/`TemporaryUrl`/`PresignedPutUrl`, and directory
operations (`MakeDirectory`/`DeleteDirectory`,
`Files`/`AllFiles`/`Directories`/`AllDirectories`).

Every backend gets held to the same suite:
`TestConformance(t, factory)` exercises the full `Disk` contract against
whatever `factory` builds, so a bug in one backend's directory listing or
not-found handling can't hide behind the other backend's different
implementation.

Backend-specific pieces live in their own subpackage:

- [`storage/local`](local) — the local filesystem, sandboxed to a root
  directory via `os.Root` (Go 1.24+): a caller-supplied path can never read
  or write outside that root, symlinks included — stronger than a
  hand-rolled `filepath.Clean`-and-check. `New(root, opts...)` creates the
  root if it doesn't exist; `TemporaryUrl`/`PresignedPutUrl` mint an
  HMAC-signed URL (there's no native signed-URL mechanism for a plain
  filesystem) that `VerifySignedURL` checks back — this package only builds
  and verifies that URL, it doesn't serve one; wiring an actual download/
  upload endpoint that calls `VerifySignedURL` is up to the caller.
- [`storage/s3`](s3) — any S3-compatible object store (real AWS S3, MinIO,
  ...) via the [MinIO Go SDK](https://github.com/minio/minio-go), which
  speaks the S3 API rather than being MinIO-specific. `New(bucket, opts...)`
  connects using `S3_ENDPOINT`/`S3_ACCESS_KEY_ID`/`S3_SECRET_ACCESS_KEY`
  (via `Endpoint()`/`AccessKeyID()`/`SecretAccessKey()`), defaulting to
  MinIO's own out-of-the-box dev credentials so a local container works
  with zero configuration. A service that loads its own configuration
  builds an `s3.Config` and calls `NewDisk(cfg, bucket, opts...)` instead,
  which has no defaults: an empty endpoint or credential is an error rather
  than a quiet fallback to a dev server; a `Config` never prints its secret
  key, through slog, fmt or JSON. Call `EnsureBucket` once at startup
  if the bucket might not exist yet. `TemporaryUrl`/`PresignedPutUrl` are real
  SigV4-signed URLs (no local crypto scheme needed, unlike `storage/local`).
  Directory operations are all derived from S3's flat key namespace — a
  "directory" is either a zero-byte marker object at `path+"/"`
  (`MakeDirectory`) or inferred from every object's own key
  (`Files`/`Directories` via a `SCAN`-style delimited listing,
  `AllFiles`/`AllDirectories` via a recursive one).

A future backend (GCS, Azure Blob, ...) would get the same treatment: its
own `storage/gcs` subpackage, `storage`'s `Disk` contract and conformance
suite reused as-is.

## Uploads the store constrains, multipart uploads and lifecycle rules

Three optional capabilities sit beside `Disk`, as interfaces in this
package with no backend import: `storage/s3` implements all of them,
`storage/local` none (it has no native equivalent). Check with a type
assertion on the `Disk` you hold, or depend on `*s3.Disk` directly.

- `ConstrainedUploader` — `PresignedPut(ctx, path, ttl, PutConstraints{...})`
  returns a `SignedRequest` (method, URL and the exact headers to send)
  bound to a `ContentType` and `ContentLength`: SigV4 signs both headers,
  so the store itself refuses a body of another length or another type —
  unlike `PresignedPutUrl`, which constrains neither, leaving a client free
  to upload anything of any size to the key until the URL expires.
  `PresignedGet(ctx, path, ttl, DownloadOptions{...})` signs a download whose
  response carries the given `Content-Type` and `Content-Disposition`
  (S3's `response-content-*` overrides), whatever the object was stored
  with — `attachment` keeps a browser from rendering user content.
- `MultipartUploader` — resumable uploads of large files, still never
  through your server: `CreateMultipartUpload`, then a `PresignedUploadPart`
  per numbered part (each optionally bound to its size) that the client
  sends in parallel and retries alone; `ListUploadedParts` tells a client
  that restarted which parts already arrived; `CompleteMultipartUpload`
  joins them, `AbortMultipartUpload` discards them. Unfinished uploads keep
  their parts (and their cost) until aborted or expired by a lifecycle
  rule. A missing or finished upload is `storage.ErrUploadNotFound`.
- `LifecycleManager` — `SetLifecycleRules` adds bucket rules the store
  applies on its own schedule: expire objects under a prefix after N days,
  abort multipart uploads unfinished after N days. A rule replaces the one
  with the same ID and keeps the bucket's others; prefixes are relative to
  the Disk's own prefix. The read-modify-write isn't atomic, so set rules
  from one place.

## `ErrFileNotFound`

Both backends translate their own not-found response (`fs.ErrNotExist` for
local, S3's `NoSuchKey` for s3) into `storage.ErrFileNotFound`, so callers
write one `errors.Is` check regardless of which `Disk` they're holding.

## Reaching a backend's own client

Neither backend currently exposes an underlying-client escape hatch the way
`cache/redis.Store.Client()` does — nothing in this package has needed one
yet. If that changes, it'll follow the same pattern: a method on the
concrete `*local.Disk`/`*s3.Disk` type, not part of the `Disk` interface,
reachable by keeping the concrete type or a type assertion off a `Disk`
value.
