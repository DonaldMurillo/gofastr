# File uploads

Declare `schema.File` or `schema.Image` fields on an entity (or use `core/upload` directly) to accept multipart uploads, validate MIME types and sizes by content sniffing, store files via `battery/storage`, and serve them safely.

The standalone `upload.Handler` returns a sanitized display name in `originalName`. Use `key` for storage lookups.

## Quickstart

1. Wire a storage backend (`battery/storage` — local disk for single-node, S3 for multi-replica):

```go
import (
	"github.com/DonaldMurillo/gofastr/battery/storage"
	"github.com/DonaldMurillo/gofastr/framework"
)

store := storage.NewLocalStorage("./uploads")
app := framework.NewApp(
	framework.WithDB(db),
	framework.WithFileStorage(store),
)
```

`storage.NewLocalStorage` and `core/upload`'s `upload.NewLocalStorage` build the same store, with the same options; see [Storage](storage.md#the-local-backend).

2. Add a `schema.File` or `schema.Image` field to an entity:

```go
app.Entity("posts", framework.EntityConfig{
	Fields: []schema.Field{
		{Name: "title", Type: schema.String, Required: true},
		{Name: "cover", Type: schema.Image},
		{Name: "attachment", Type: schema.File},
	},
})
```

POST or PATCH the entity with `multipart/form-data`: GoFastr validates the file, writes it under a generated random key in storage, and saves that storage key in the database column. EntityUI and `battery/admin` render the file inputs. To draw a stored file as a preview or a link they need the path your download route serves, so pass it as `entityui.Extensions.FilesURL`:

```go
screens := app.EntityUI(entityui.Extensions{FilesURL: "/files/"})
```

It must be a same-origin path that starts and ends with `/`. The screens link to `FilesURL` plus the stored key (`/files/uploads/job_files/file/photo.png`), so mount the route at `/files/{key...}` ([Security rules](#security-rules-enforced-by-default) shows one that checks the caller). With no `FilesURL`, a stored key is not linked.

The key is `uploads/<entity>/<field>/<name>`, where `<name>` is `upload.UniqueFilename` of the client's filename: a name local storage cannot hold is reshaped (`report.` is stored as `report_<time>_<random>`, `con.tar.gz` as `con_.tar_<time>_<random>.gz`). The entity and field names come from your declaration, so `Validate` refuses, at registration, a file or image field whose entity or field name is a Windows device name such as `aux` or `con`, or ends in a dot or space (`upload.CheckKeySegment`).

## Security rules enforced by default

- **Content sniffing, not filenames:** uploaded bytes are inspected (`http.DetectContentType` / magic bytes) against allowed MIME types. A `.png` containing HTML or script is rejected. An allowed type matches by its base media type, without parameters or case, through `upload.MIMEAllowed` (`upload.MediaType` gives the base), in `core/upload` and in `framework/file`'s `AllowTypes` alike. `AllowTypes` rejects disallowed types before `StripMetadata` parses or decodes the image, and the filename fallback for `application/octet-stream` bytes never assigns active markup types (`image/svg+xml`, `application/xml`).
- **SVG restriction:** `schema.Image` rejects `image/svg+xml` by default because inline SVG can execute JavaScript.
- **Size caps:** per-file (default 32 MiB) and total multipart body caps (default 64 MiB) apply before buffering into storage.
- **Safe serving:** `upload.ServeHandler(store)` sets `X-Content-Type-Options: nosniff`, forces `Content-Type: application/octet-stream` and `Content-Disposition: attachment` for scriptable types (`html`, `htm`, `shtml`, `xht`, `mhtml`, `svg`, `svgz`, `xml`, `xsl`, `xslt`, and SVG-sniffed bodies), archives (`zip`, `gzip`, `rar`), WebAssembly/PostScript, and executable binaries or extensions (PE/ELF/Mach-O, `.exe`, `.js`, `.sh`, `.php`, `.bat`, etc., including legacy trailing-dot/space keys), supports `Range`, and refuses path traversal or directory keys.
- **Access control on downloads:** `framework.WithFileStorage` assigns the storage backend; it does **not** mount a download route or inherit entity access checks. `upload.ServeHandler` streams objects directly by key without looking up an entity row. Mount your download route explicitly, and for private files wrap it with an object-level authorization check (verifying the signed-in caller can read the owning entity/row before delegating to `upload.ServeHandler`):

```go
serve := upload.ServeHandler(store)
app.Router().Get("/files/{key...}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	if !callerCanReadFile(r.Context(), r.PathValue("key")) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	serve(w, r)
}))
```

- **Cleanup:** deleting a record (or erasing a user via `App.EraseUserData`) removes associated stored objects. A soft delete keeps them, so the record can be restored, until the row is purged. A row that the database deletes through a foreign key (`OnDelete: entity.OnDeleteCascade`) leaves its objects in storage, because GoFastr does not see that delete. Delete those rows through their own CRUD handler first, for example in a `BeforeDelete` hook on the parent.

## Storage keys on JSON and in-process writes

Multipart requests upload new bytes and mint a fresh storage key. JSON requests (`application/json`) and in-process Go writes (`CreateOne` / `UpdateOne`) cannot carry raw file streams — instead they accept an existing storage key string (or `""` to clear an optional field):

- Valid key syntax alone (`DefaultKeyValidator`: no leading `/`, no `..`, no control bytes) does **not** authorize attaching an arbitrary existing storage key over HTTP. Media provenance does not track per-caller key ownership: JSON `POST`/`PUT`/`PATCH` requests cannot attach arbitrary local storage keys (callers can only keep a key already stored on that record or clear it), and in-process Go writes attaching newly uploaded keys must pass `crud.WithUploadedKeys(ctx, keys...)` so provenance permits them.
- Replacing a file or clearing the field schedules deletion of the previous object after the database transaction commits.

## Multipart, direct, presigned S3, and resumable chunked uploads

For small-to-medium uploads (avatars, invoices, attachments), multipart through GoFastr keeps validation and DB writes atomic. Attach `Upload: &ui.FileUploadTransfer{Mode: "form"}` on `ui.FileUpload` or `ui.FileDropzone` (or `headless.TransferDrop` on custom markup) to opt into the demand-loaded `headless-upload-transfer` XHR transport with byte-level `<progress>`, cancel/abort, and retry while keeping plain multipart submission as the zero-JS fallback.

For larger uploads or decoupled storage flows, `core/upload` provides three server handlers that pair directly with `FileUploadTransfer.Mode`:

- **Direct async (`Mode: "direct"`):** POSTs each file as `multipart/form-data` to `upload.Handler(cfg)` and writes returned storage `key` values into hidden form inputs so the enclosing form submits without re-uploading bytes (using `formdata` events non-destructively).
- **Direct-to-S3 presigned PUT (`Mode: "presigned"`):** POSTs validated file metadata (`{filename, size, contentType}`) with `Content-Type: application/json` to `upload.PresignHandler(upload.PresignConfig{...})` (e.g. backed by `storage.S3Storage.PresignedPutURL` via `storage.WithPresigner`), receives `{url, key, method, headers}`, uploads bytes directly to object storage with XHR progress/cancel/retry, and stores `key` in hidden form inputs. Note that `PresignHandler`'s size and `AllowedTypes` checks validate declared metadata pre-flight (failing closed if `AllowedTypes` is set and `contentType` is empty), and signing `Content-Length` / `Content-Type` headers in your `Presign` callback constrains only the request metadata sent by the client—not the bytes stored in the object. Applications that accept untrusted presigned uploads **must** inspect the stored object's actual bytes (for example with `upload.ValidateMIME` or a scanner) before attaching the key to a record or serving it to users.
- **Resumable chunked uploads (`Mode: "chunked"`):** Prefer `up := upload.NewChunkedUploader(upload.ChunkedConfig{...})` and call `up.Close()` on server shutdown so staged temporary files are removed cleanly (`upload.ChunkedHandler(cfg)` is a convenience wrapper that discards the closer handle). The protocol uses `POST <base>` (init session, `Content-Type: application/json`), `HEAD`/`GET <base>/<id>` (confirmed `Upload-Offset` for resume), `PATCH <base>/<id>` (offset-verified chunk append), `POST <base>/<id>/complete` (content-sniffed MIME check via `upload.ValidateMIME`, `Storage.Save`, and staging cleanup — preserving staged bytes on premature `/complete` or transient storage failures), and `DELETE <base>/<id>` (abort and staging cleanup). The browser client supports pause/resume, cancel, `404` session recovery, and per-chunk retry from the last confirmed server offset. **Session affinity:** `ChunkedUploader` keeps active session state and temporary staging files in-process — switching final storage to S3 or a shared volume alone does not share in-progress sessions across replicas. Multi-replica deployments must route every request for a session to the same uploader process (sticky affinity), and a process restart drops in-progress sessions (clients recover by re-initializing on `404`).
- **Attaching async-uploaded keys to entities:** Generated CRUD entity handlers enforce media provenance and only permit keys uploaded within that same HTTP request — submitting an async-uploaded hidden key directly to a generated entity endpoint is rejected. Never trust a client-submitted storage key directly: submit the form to a custom authorized handler that verifies the caller owns or minted the uploaded key (for example via a signed upload token or server-side ownership record), then passes the verified key into an in-process write via `crud.WithUploadedKeys(ctx, key)`.

## Common mistakes

- **Using `schema.File` / `schema.Image` without calling `framework.WithFileStorage`:** upload routes have nowhere to persist bytes and reject uploads.
- **Storing uploads in `LocalStorage` across multiple replicas:** a file uploaded to replica A returns 404 from replica B. Switch to `S3Storage` or a shared volume before scaling out. A declared [deploy shape](deploy.md#deploy-shape-check-the-setup-against-the-host) refuses this at boot unless the disk is declared shared (`GOFASTR_DISK=shared`).
- **Accepting arbitrary `Content-Type` headers from the client:** always rely on GoFastr's byte-level sniffing rather than trusting `multipart.FileHeader.Header`.
- **Serving user-uploaded HTML or SVG inline on your app's origin:** causes stored XSS. Keep `nosniff` and `Content-Disposition: attachment` (or serve from a separate sandboxed origin).
