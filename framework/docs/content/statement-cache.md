# Statement cache

Neither database driver GoFastr ships with reuses a statement on its own:
`modernc.org/sqlite` compiles the SQL on every query, and `lib/pq` parses an
unnamed statement on every call. The statement cache keeps up to N prepared
statements per `*sql.DB`, keyed by SQL text, and CRUD reads and writes, typed
queries (`crud.Query[T]`) and `?include=` relation loads run through it.

On SQLite it is on by default with 128 entries. On Postgres it is off until you
ask for it.

## Turning it on and off

```go
app := framework.NewApp(
    framework.WithDB(pool),
    framework.WithStatementCache(256), // 0 turns it off
)
```

| Option | SQLite pool | Postgres or other pool |
|---|---|---|
| no option | 128 statements | no cache |
| `WithStatementCache(n)`, n > 0 | n statements | n statements |
| `WithStatementCache(0)` | no cache | no cache |

`NewApp` tells SQLite from Postgres by the driver's Go package, so it runs no
query. `App.Shutdown` closes the cache. After that, calls run uncached.

## What it caches

The key is the SQL text and nothing else. A cached statement holds no
arguments, no rows and no authorization decision: every call binds its own
arguments and reads fresh rows, and the scope, owner and tenant predicates are
part of the SQL text CRUD builds, so two callers with different scopes never
share a result. Two calls with the same text and different arguments share one
compiled statement.

The cache is a least recently used list with a fixed size. When it is full the
oldest statement goes. A statement in use when it is evicted closes after its
last caller finishes, and rows already open keep reading. Text over 64 KiB runs
uncached. Text the driver refuses to prepare (a syntax error, a missing table)
is remembered and runs directly from then on.

## Transactions

Inside a transaction, from `App.InTx` or a CRUD write, a cached statement runs
on the transaction's connection through `Tx.StmtContext`. A statement the cache
has not seen yet runs directly on the transaction and is prepared after the
transaction commits. Preparing it during the transaction would need a second
connection, and with `SetMaxOpenConns(1)` that wait never ends. The next
transaction that runs the same text gets the prepared statement. A transaction
that rolls back, or a savepoint rolled back with `InSavepoint`, prepares
nothing.

## Schema changes

The App's boot auto-migrate, `AutoMigrate`, `framework.AutoMigratePlanContext`,
`MigrateEntity`, `ApplySchemaDiff`, `RepairStaleOwnerForeignKeys`,
`WithMigrations` and module migrations empty the cache when they finish.
`migrate.AutoMigratePlanContext` called directly does not; call
`db.StmtCacheFor(pool).Reset()` after it.

DDL you run yourself does not empty it, and does not need to on SQLite, which
re-prepares a statement whose schema changed. On Postgres a statement prepared
before a column change fails with `cached plan must not change result type`.
The cache then drops it, and outside a transaction it prepares the text again
and runs the call once more. Postgres raises that error before it runs the
statement, so a write is never applied twice. Inside a transaction the error is
returned: Postgres has already aborted the transaction. No other error is
retried. Call `db.StmtCacheFor(pool).Reset()` after your own DDL to skip that
first failure.

## Postgres and PgBouncer

Prepared statements on Postgres are named and live on one server session.
PgBouncer in transaction pooling mode hands each transaction a different server
session, so a statement prepared on one is missing on the next. That is why the
cache is off for Postgres by default. Turn it on with `WithStatementCache(n)`
when the app connects to Postgres directly or through session pooling.

## Counters

```go
st := db.StmtCacheFor(app.DB).Stats()
// st.Hits, st.Misses, st.Prepares, st.Evictions, st.Len
```

`Prepares` counts the prepares the cache asked for. database/sql also prepares a
cached statement once on each pool connection the first time it runs there.
`Evictions` counts statements dropped by the size limit, by `Reset` and by a
stale plan. With `WithMetrics`, `/metrics` serves them as
`db_stmt_cache_hits_total`, `db_stmt_cache_misses_total`,
`db_stmt_cache_prepares_total`, `db_stmt_cache_evictions_total` and the gauge
`db_stmt_cache_entries`.

## Your own SQL

Run hand-written SQL through the same cache with `On`, passing the pool or a
transaction:

```go
c := db.StmtCacheFor(app.DB) // nil when the App has no cache
ex := c.On(app.DB)           // a nil cache returns app.DB unchanged
rows, err := ex.QueryContext(ctx, "SELECT id, title FROM posts WHERE status = ?", "published")
```

`db.NewStmtCache(pool, n)` attaches a cache to a pool outside an App. Keep the
value it returns: a cache nothing references detaches itself when it is
garbage collected.

## Measured gain

`go test ./framework -run '^$' -bench StmtCache -benchmem -count 10`, SQLite
in memory with one connection and 1000 posts, `GOMAXPROCS=2`. Times are the
median and the fastest of ten runs on a shared Windows machine, which other
work kept busy, so the medians are noisy. compiles/op counts SQL compiles at
the driver.

| Operation (`BenchmarkStmtCacheCRUD`) | Off: median (fastest) | On: median (fastest) | Median change | compiles/op |
|---|---|---|---|---|
| `GetOne` by key | 70 µs (46) | 26 µs (22) | -62% | 1 → 0 |
| `UpdateOne` (select and update in a transaction) | 260 µs (181) | 106 µs (98) | -59% | 2 → 0 |
| `ListAll`, 20 rows | 617 µs (449) | 468 µs (407) | -24% | 1 → 0 |
| `ListAll` with a DSL predicate | 503 µs (455) | 371 µs (331) | -26% | 1 → 0 |
| `ListAll` with `include=author` | 1372 µs (685) | 1063 µs (717) | -23% | 3 → 0 |
| `GetOne`, 8 goroutines over a 4-connection WAL file (`BenchmarkStmtCacheParallel`) | 22.7 µs (20.8) | 13.8 µs (13.2) | -39% | 1 → 0 |

The cache costs 2 allocations and 8 bytes per read, and 18 allocations and
about 1.2 KB per transactional update, for the `Tx.StmtContext` wrapper.

`BenchmarkStmtCacheSQL` replays the exact statements with and without a prepare
and puts one compile at roughly 13 to 20 µs on modernc SQLite. A read by key or
a write spends a large share of its time there. A list page spends most of its
time sorting and scanning, so its gain is smaller and, by the fastest runs,
within noise for the include. No Postgres numbers exist yet: this machine had
no Postgres server.

## Common mistakes

- **Wrapping the handler's executor.** A `CrudHandler` whose `DB` is a wrapper,
  such as a slow query logger, runs uncached, because the cache only routes the
  pool itself or a `*sql.Tx`.
- **Turning it on behind PgBouncer in transaction mode.** Statements prepared on
  one server session are missing on the next. Leave it off there.
- **Expecting it to cache results.** It saves compiling the SQL, not running
  it. A slow query stays slow; add an index.
