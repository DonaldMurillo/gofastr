# Cache (`battery/cache`)

Use `core/cache` for an in-memory or Redis cache and shared loads on
concurrent misses (`GetOrSet`). It has no dependency on the framework, UI
or batteries. `battery/cache` adds HTTP response caching and lifecycle
management to the same backends.

## Quickstart

Import `github.com/DonaldMurillo/gofastr/core/cache` and close the memory
cache when the host shuts down. Create the cache once and share it across
requests.

<!-- gofastr:compile
import "context"
import "time"
import "github.com/DonaldMurillo/gofastr/core/cache"
stmt: _ = err
-->
```go
c := cache.NewMemoryCache(cache.WithTTL(5*time.Minute), cache.WithMaxEntries(10_000))
defer c.Close()

var name string
err := cache.GetOrSet(context.Background(), c, "product:42", 0, &name,
    func(ctx context.Context) (any, error) {
        return "Notebook", nil // Replace with a database lookup.
    })
```

### Add framework lifecycle management

Existing `battery/cache` imports keep working. To adopt a framework app,
pass the standalone cache to its lifecycle adapter during setup. Keep
`defer c.Close()` in the function that owns the cache for the app's lifetime.
Startup can fail before the battery's shutdown hook runs. On normal shutdown
the battery closes the cache, and calling `MemoryCache.Close` again is safe.

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/framework"
import "github.com/DonaldMurillo/gofastr/core/cache"
var c = cache.NewMemoryCache(cache.WithMaxEntries(100))
var app = framework.NewApp()
-->
```go
import (
    cachebattery "github.com/DonaldMurillo/gofastr/battery/cache"
)

app.RegisterBattery(cachebattery.NewBattery(c))
```

## The `Cache` interface

<!-- gofastr:compile
import "context"
import "time"
-->
```go
type Cache interface {
	Get(ctx context.Context, key string, dest any) error
	Set(ctx context.Context, key string, value any, ttl time.Duration) error
	Delete(ctx context.Context, key string) error
	Exists(ctx context.Context, key string) (bool, error)
	Clear(ctx context.Context) error
}
```

- Values encode as JSON; numbers ≥ 2^53 preserve exact precision as `json.Number` when decoded into untyped interfaces.
- `ttl == 0` uses the cache default; a negative `ttl` expires and deletes the key immediately on both `MemoryCache` and `RedisCache`.

## Backends

- **`MemoryCache`:** goroutine-safe in-process LRU cache. Always set `WithTTL` and/or `WithMaxEntries` (building one with neither logs a WARN because unbounded keys leak memory) and keep `defer c.Close()` in the host.
  When inserting a new key at the `WithMaxEntries` cap, it first removes expired entries. If the cache is still full, it evicts the least recently used live entry.
  A bounded cache keeps TTL entries in a min-heap, so it can check for expired entries without scanning the cache.
- **`RedisCache`:** wraps any 5-method `cache.RedisClient` (`Get`, `Set`, `Del`, `Exists`, `FlushDB`). Map driver miss errors to `redis: nil` or `cache.ErrCacheMiss` (other errors surface as backend failures). Implement optional `cache.KeyScanner` (`Keys(ctx, pattern)`) when calling `Clear` on a prefixed Redis cache so `Clear` never flushes unrelated keys.

## Stampede protection (`GetOrSet`)

```go
var u User
err := cache.GetOrSet(ctx, c, "user:42", time.Minute, &u, func(ctx context.Context) (any, error) {
	return db.FindUser(ctx, 42)
})
```

Collapses concurrent cache misses on the same key into a single loader call. Errors propagate without being cached, individual waiters respect their own context deadlines, and the shared loader cancels only when all waiters leave.

## HTTP caching middleware

Use `battery/cache` for middleware. Wrap only public responses. An identity
in a custom context value alone does not trigger the credential checks
below. For automatic eviction, send writes to the same URL through this
middleware too.

```go
r.Use(cachebattery.CacheMiddleware(c, 30*time.Second))
// Or with a custom max response size (default 8 MiB):
r.Use(cachebattery.CacheMiddlewareWithLimit(c, 30*time.Second, 2<<20))
```

Conservative shared-cache rules:
- Caches `GET` responses only (bypassing `Range`, `X-Gofastr-Navigate`, SSE/WebSocket upgrades, and responses > `maxBodyBytes`).
- Sends requests with `If-Match`, `If-None-Match`, `If-Modified-Since`, or `If-Unmodified-Since` to the origin for evaluation.
- **Credential bypass:** requests with `Authorization`, `Cookie`, `X-API-Key`, or `X-Gofastr-Embed`, and responses with `Set-Cookie`, `304`, or `Cache-Control: no-store`/`no-cache` bypass caching.
- Honors `s-maxage`/`max-age` caps, `Vary` headers (including `WithI18n` and `WithLocalePrefixes`), and evicts a URL's cached `GET` on unsafe requests (`POST`/`PUT`/`PATCH`/`DELETE`), also when the handler panics. A `GET` still running at that moment is not stored, since it may have read the old state; with a cache several processes share, this covers only the `GET`s of the process that ran the unsafe request.
- Sets `X-Cache: HIT`, `MISS`, or `BYPASS`, and `Age` on a hit: the seconds since the origin made the response, so a browser counts `max-age` from then.

`MemoryCache` keeps entries per process: a `Delete` on one replica leaves the old value on the others until it expires. A declared [deploy shape](deploy.md#deploy-shape-check-the-setup-against-the-host) of more than 1 replica warns when the app holds one, through `cachebattery.NewBattery` or `app.AddDeployShapeChecker`.

For a field listed in `Vary`, the cache distinguishes a missing header
from an explicitly empty one. For example, an empty `Accept-Encoding`
requests an uncompressed response. Existing cached variants may miss
once after this change.

## Common mistakes

- **Forgetting `Close()` on `MemoryCache`:** leaks the cleanup goroutine. Keep `defer c.Close()` in the host even when registering `cachebattery.NewBattery(c)`.
- **Caching untrusted keys without `WithMaxEntries`:** enables unbounded memory growth (OOM/DoS).
- **Expecting `CacheMiddleware` to cache logged-in pages:** authenticated requests (`Cookie`, `Authorization`, `X-API-Key`, `X-Gofastr-Embed`) always bypass the shared cache by design.
- **Hand-rolling check-then-load under concurrency:** use `cache.GetOrSet` to prevent thundering herds.
