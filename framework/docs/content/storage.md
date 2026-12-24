# Storage (`battery/storage`)

`battery/storage` backs file uploads (`framework.WithFileStorage`) behind one `Storage` interface (`Save`, `Get`, `Delete`, `Exists`) with local-disk, in-memory, and S3-compatible backends. `storage.Storage` is an alias of `upload.Storage` (`core/upload`), so any backend here passes wherever `upload.Storage` is asked for, `framework.WithFileStorage` included.

## Quickstart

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

<!-- gofastr:compile
import "context"
import "io"
-->
```go
type Storage interface {
	Save(ctx context.Context, key string, r io.Reader) error
	Delete(ctx context.Context, key string) error
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	Exists(ctx context.Context, key string) (bool, error)
}
```

## Backends

| Backend | Range requests (`206`) | Multi-replica | Notes |
| --- | --- | --- | --- |
| `storage.NewLocalStorage(dir, opts...)` | Yes (`RangeGetter`) | Shared volume only | Atomic temp-file rename + `os.Root` symlink containment; call `Close()` on shutdown |
| `storage.NewMemoryStorage()` | Yes (`RangeGetter`) | No | Tests only; 50 MiB per-object cap; enforces `DefaultKeyValidator` on every operation |
| `storage.NewS3Storage(bucket, region, opts...)` | No (use presigned URLs) | Yes | Inject any `S3Client` (`WithS3Client`) and optional `Presigner` (`WithPresigner`) |

<!-- gofastr:compile
stmt: _ = store
import "github.com/DonaldMurillo/gofastr/battery/storage"
-->
```go
store := storage.NewLocalStorage("./uploads",
	storage.WithPermissions(0o644),
)
```

### The local backend

`storage.LocalStorage` is `upload.LocalStorage`: `battery/storage` and `core/upload` share one implementation, so `storage.NewLocalStorage(dir, opts...)` and `upload.NewLocalStorage(dir, opts...)` build the same store.

| Option or field | Effect |
| --- | --- |
| `WithPermissions(mode)` (`storage.` or `upload.`) | Mode of saved files; the default is `0o600`. Directories are created `0o700`. |
| `WithTempDir(dir)` (`storage.` or `upload.`) | Stage each save in `dir` instead of beside the target. A `dir` outside the base stages through absolute paths, since a rename cannot cross the pinned root. |
| `BaseDir` | The directory every key resolves under. |

- `Save` refuses, with `upload.ErrInvalidKey`, a key that is not portable to Windows (a `:`, a reserved device name such as `NUL`, a component ending in a space or `.`), a control byte or a leading `\`. `Get`, `GetRange`, `Exists` and `Delete` still reach an object an earlier release stored under such a key. `upload.CheckKeySegment(s)` applies the same rule to one path segment, and every key `upload.UniqueFilename` mints passes it.
- `Delete` of a missing key returns nil. A key naming a directory is no object: `Get` and `GetRange` return `upload.ErrNotFound`, `Exists` reports false, and `Delete` returns nil and leaves the directory. `Get` and `GetRange` also return `upload.ErrNotFound` for a key under a stored file, such as `photo.jpg/x`.
- A base folder that is moved away, deleted or replaced while the app runs is picked up on the next operation: reads and writes use the folder now at that path, and `Save` creates it when there is none. A `Save` in progress when that happens stores its file in the new folder too.
- No error names the absolute storage root; errors quote the key.

Key safety guarantees across local, memory, and S3 backends:
- Strict key validation (`DefaultKeyValidator`, enforced on every `MemoryStorage` operation; `checkObjectKey` on `S3Storage`): rejects empty keys, leading `/`, `..`, control bytes, and uncleaned aliases (`a//b`, `./a`, trailing `/`) with `upload.ErrInvalidKey` (plus backslashes in `DefaultKeyValidator` and `MemoryStorage`).
- On case-insensitive/Unicode-folding filesystems (macOS APFS), `LocalStorage` refuses keys that fold onto an existing byte-different spelling so one key cannot overwrite or delete another.
- `S3Storage.Get` of a missing object wraps `upload.ErrNotFound`, so `upload.ServeHandler` answers 404 whatever error your `S3Client` returns: when `GetObject` fails, `Get` asks `HeadObject` whether the object exists. `GetObject` must return that error itself; some SDKs hand back a reader that only fails on the first read, so check there before you return it.
- For large S3 uploads/downloads or video streaming, configure `WithPresigner` to mint time-limited `PresignedPutURL` / `PresignedGetURL` links (positive expiry required).

## Checksums

`storage.SaveWithChecksum(ctx, s, key, r)` saves `r` and returns a `storage.SaveResult` with `Size` and `SHA256` (lowercase hex), computed while writing. Store the digest next to the record. `storage.VerifyChecksum(ctx, s, key, want)` reads the object back and returns an error wrapping `storage.ErrChecksumMismatch` when the digests differ:

```go
res, err := storage.SaveWithChecksum(ctx, store, key, file)
if err != nil {
	return err
}
// later
if err := storage.VerifyChecksum(ctx, store, key, res.SHA256); errors.Is(err, storage.ErrChecksumMismatch) {
	// the stored bytes changed
}
```

## Common mistakes

- **Using `LocalStorage` across multiple replicas without a shared volume:** uploads on replica A 404 from replica B; move to `S3Storage`, or mount one volume on every replica and declare `GOFASTR_DISK=shared`. A declared [deploy shape](deploy.md#deploy-shape-check-the-setup-against-the-host) refuses `LocalStorage` given to `WithFileStorage` on replicas that do not share a disk and on an ephemeral disk, and `MemoryStorage` on replicas or a host that scales to zero.
- **Constructing `NewS3Storage` without `WithS3Client`:** the constructor does not dial; the first operation fails until a client is supplied.
- **Streaming large S3 objects through Go instead of using `WithPresigner`:** `S3Storage` declines `RangeGetter`; use presigned URLs for big files.
- **Forgetting `store.Close()` on `LocalStorage`:** releases pinned `os.Root` directory handles cleanly (especially important on Windows).
