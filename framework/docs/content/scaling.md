# Horizontal scaling

A single GoFastr replica works out of the box with zero external services because defaults live in process memory. The moment you run **two or more replicas**, any in-memory default must move to a shared store (Postgres/Redis/S3) or run on one designated worker process.

## Process-local defaults → replica-safe fixes

| Subsystem | Single-node default | Replica-safe replacement |
| --- | --- | --- |
| Auth sessions | `MemorySessionStore` | `auth.NewEntitySessionStore(db, "sessions")` |
| 2FA enrollment | `MemoryTwoFAStore` | `auth.NewEntityTwoFAStore(db, "auth_twofa", ...)` |
| Magic-link / reset / verify tokens | In-memory token store | `auth.NewSQLMagicLinkTokenStore(db)` |
| Rate limits | In-process `RateLimiter` | `auth.NewSQLRateLimitStore(db, "auth_rate_limits")` in each `RateLimiterConfig.Store` |
| OAuth2 sign-in state | Random key per process; `EntityUserStore` supplies SQL replay records | Share `OAuth2Config.StateSecret` and the replay database across replicas. Use PostgreSQL with `EntityUserStore` or set `OAuth2Config.StateStore` to a shared durable store. |
| Cron scheduler | Ticks on every replica | `GOFASTR_ROLE=worker`, `WithLeaderElection`, or `queue.DurableScheduler` ([Cron](cron.md)) |
| Job queue | `MemoryQueue` | `queue.DBQueue` (`FOR UPDATE SKIP LOCKED`) |
| Job schedules | `queue.Scheduler` | `queue.NewDurableScheduler` |
| SSE / island push / presence | In-process `EventBus` | `framework.WithFanout(fanout.NewPostgres(dsn, db))` or `core/fanout.NewRedis`, OR poll with `data-cui-poll` |
| WebRTC rooms | In-process rooms | `framework.WithFanout(...)` |
| [Shared pages](shared-pages.md#more-than-one-server) | Each server drops its own copies on its own writes | `framework.WithFanout(...)` |
| Cache | `MemoryCache` | `cache.NewRedisCache(client)` (or accept per-replica cache for derived data) |
| File uploads | `storage.NewLocalStorage` | `storage.NewS3Storage(...)`, or one volume on every replica with `GOFASTR_DISK=shared` |
| Runtime RBAC grants | In-memory `RolePolicy` | `framework.WithGrantStore(store)` + `framework.WithFanout(...)` |
| Module toggles | In-memory store without `WithDB` | `WithDB` + `WithFanout` |
| Idempotency keys | `NewMemoryIdempotencyStore` | `middleware.NewSQLIdempotencyStore(db, middleware.WithSQLIdempotencyInFlightTTL(45*time.Second))` ([Idempotency](idempotency.md)) |
| Feature flags changed at runtime | `featureflag.MemoryStore` | `featureflag.NewSQLStore` through `app.SetFlagStore` |
| A2A tasks | `a2a.MemoryStore` when the app has no database | `WithDB`, which `WithA2A` then uses |
| Embed nonces | `embed.NewMemoryBurnStore` | `embed.NewSQLBurnStore` |
| Webhook subscribers, deliveries and inbound envelopes | `webhook.NewMemoryStore`, `webhook.NewMemoryInboundStore` | `webhook.NewSQLStore`, `webhook.NewSQLInboundStore` |
| Semantic index | In-memory or on-disk flat store | `semantic.NewPgVector` |
| MCP list cursors | Random key per process | An app secret (`GOFASTR_SECRET`), which signs them |

Set `GOFASTR_REPLICAS` (or `framework.WithDeployShape`) to the number of replicas, and the boot checks every row above that the app can see: it refuses the setups that break across replicas and warns about the ones that only work worse ([deploy shape](deploy.md#deploy-shape-check-the-setup-against-the-host) lists each).

### Not checked at boot

The boot check cannot see these, because the app does not hold them or nothing replica-safe exists yet. Check them by hand:

- `auth.CSRF()` with no `auth.WithCSRFSecret`: each process picks a random key, so a form rendered by one replica gets 403 on another. Pass the same key to every replica.
- `core/middleware.RateLimit`: its token buckets are per process, so the limit is N times looser. Use `framework/ratelimit` with a `Store` where the limit matters.
- The per-caller caps on SSE, MCP and A2A streams are per replica.
- `auth` sends password-reset and notice emails from an in-process queue. A graceful stop sends what is queued until the shutdown deadline, then cancels the rest; a hard kill loses it all.
- For OAuth, verify every replica uses the same signing key and durable replay store. Boot rejects missing keys, the memory fallback and SQLite on replicas, but cannot compare the settings of separate processes.
- Entity events sent with `EmitAsync` (and the webhook deliveries they queue) are lost if the process dies mid-send. Use `WithOutbox` for events that must arrive.
- With `WithFanout`, a `bus.Subscribe` handler runs on every replica. Check `event.IsRemote(ctx)` in a handler that must run once.
- `stream.StateChannel` and MCP `Notify*` reach only the connections on the replica that sent them.
- `semantic.Watcher` run on every replica scans the same files on each.
- A `uihost` theme variant from `RegisterThemeVariant` is known only to the replica that registered it, so its `app.css` key is not found on another. Register the same variants on every replica at boot.
- A `framework/ratelimit` limiter used only as middleware, and a flag store that `app.Flags()` builds first inside a handler, are not held by the app at boot.
- A component the app does not hold (wired by hand in `OnStart` or mounted with `RegisterRoutes`, such as a `MemoryQueue` or a `webhook.Manager`) is checked only after `app.AddDeployShapeChecker(c)`.

In production (`DevMode: false`), `battery/auth` refuses to boot with in-memory session/2FA/token stores unless you explicitly acknowledge a single-node deploy with `AuthConfig.AllowInMemoryStores: true`.

Already replica-safe out of the box: migrations (advisory lock), startup seeds (separate advisory lock + `_gofastr_seeded` ledger — keep Postgres `MaxOpenConns > 1`), `queue.DBQueue`, `webhook.LeasedStore`, and stateless CRUD/API traffic.

## Process roles (`GOFASTR_ROLE`)

Run the exact same binary in dedicated roles:

```bash
GOFASTR_ROLE=serve  ./myapp   # full HTTP router; no cron, queue workers, or outbox relay
GOFASTR_ROLE=worker ./myapp   # cron, queue workers, outbox relay; /healthz + /readyz only
GOFASTR_ROLE=agent  ./myapp   # /mcp + /a2a + /healthz + /readyz only
./myapp                       # all (default)
```

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/framework"
var app = framework.NewApp()
-->
```go
app.Start(":8080") // role from GOFASTR_ROLE or framework.WithRole(...)
```

**Recommended starter topology:** 2+ `GOFASTR_ROLE=serve` web replicas + 1 `GOFASTR_ROLE=worker` process sharing Postgres, with `GOFASTR_SECRET` set identically across all replicas so signed uihost session tokens verify on every node without sticky sessions (`WithFanout` fails boot if `GOFASTR_SECRET` / `WithSecret` is unset).

## SSE across replicas

1. **Prefer polling (`data-cui-poll`)** for passive freshness (dashboards, badges) — any replica answers `GET` with zero fanout needed (see [Reactivity](reactivity.md)).
2. **Attach `framework.WithFanout`** (`fanout.NewPostgres` using Postgres `LISTEN/NOTIFY`, or `core/fanout.NewRedis`) when you genuinely need live push across replicas (presence, collaborative views, `_events`). Gate derived emits with `event.IsRemote(ctx)` so replicas don't echo loops.

## Common mistakes

- **Leaving `AllowInMemoryStores: true` on after scaling to 2 replicas:** users randomly log out across requests. Remove it before scaling out.
- **Forgetting `GOFASTR_SECRET` across replicas:** ephemeral boot secrets invalidate uihost sessions on other replicas.
- **Running `framework.Scheduler` on every replica without leader election or a worker role:** executes every cron job N times.
- **Using SSE push without `WithFanout` across replicas:** half your live updates silently miss browsers connected to peer nodes.
- **Keeping `LocalStorage` uploads on local container disks:** uploads on replica A return `404` on replica B.
