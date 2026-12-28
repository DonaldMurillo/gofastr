# Statement cache

Neither database driver GoFastr ships with reuses a statement on its own:
`modernc.org/sqlite` compiles the SQL on every query, and `lib/pq` parses an
unnamed statement on every call. The statement cache keeps up to N prepared
statements per App, keyed by SQL text. The CRUD handlers the App builds run
their reads and writes, typed queries (`crud.Query[T]`), `?include=` relation
loads and cascade writes through it.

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

The cache belongs to the App, not to the `*sql.DB`. Two Apps built on one pool
each keep their own: shutting one down does not close the other's, and an App
built with `WithStatementCache(0)` runs uncached whatever the other does.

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
uncached. When the driver refuses to prepare a text, the call runs directly. If
that direct run succeeds, as a multi-statement text does on Postgres, the cache
remembers the refusal and skips the prepare from then on. A text that fails
both ways, such as a query on a table not created yet, is not remembered, and
neither is a prepare that failed because the database was busy or locked.

## Transactions

Inside a transaction, from `App.InTx` or a CRUD write, a cached statement runs
on the transaction's connection through `Tx.StmtContext`. A statement the cache
has not seen yet runs directly on the transaction and is prepared after the
transaction commits. Preparing it during the transaction would need a second
connection, and with `SetMaxOpenConns(1)` that wait never ends. The next
transaction that runs the same text gets the prepared statement. A transaction
that rolls back, or a savepoint rolled back with `InSavepoint`, prepares
nothing. A transaction queues one prepare per text and at most the cache's size
in all, savepoints included, and each gives up after two seconds, so a busy
pool never holds a request that has already committed. A transaction from
another `*sql.DB` runs the text directly.

database/sql keeps every statement bound to a transaction until the
transaction ends. A transaction binds each cached statement once and reuses it,
makes at most the cache's size of bindings, and runs further hits directly.
A call that fails through a binding drops it, so a retry in the same
transaction prepares again instead of repeating a failed prepare's error; the
dropped binding still counts toward the limit. A
`*sql.Tx` you manage yourself needs `db.WithTxQueue` on its context for that;
without one, its statements run uncached.

## Schema changes

Migrations the App runs empty its cache when they finish: the boot
auto-migrate, `WithMigrations`, and module migrations applied through
`App.NewModuleMigrationCoordinator`. Migrate functions you call yourself, such
as `framework.AutoMigrate`, `MigrateEntity` or `ApplySchemaDiff`, take a
`*sql.DB` and cannot see the App's cache. Call `app.StatementCache().Reset()`
after them.

DDL you run yourself does not empty it, and does not need to on SQLite, which
re-prepares a statement whose schema changed. On Postgres a statement prepared
before a column change fails with `cached plan must not change result type`.
The cache then drops it, and outside a transaction it prepares the text again
and runs the call once more. Postgres raises that error before it runs the
statement, so a write is never applied twice. Inside a transaction the error is
returned: Postgres has already aborted the transaction. No other error is
retried. Call `app.StatementCache().Reset()` after your own DDL to skip that
first failure.

## Postgres and PgBouncer

Prepared statements on Postgres are named and live on one server session.
PgBouncer in transaction pooling mode hands each transaction a different server
session, so a statement prepared on one is missing on the next. That is why the
cache is off for Postgres by default. Turn it on with `WithStatementCache(n)`
when the app connects to Postgres directly or through session pooling.

## Counters

```go
st := app.StatementCache().Stats()
// st.Hits, st.Misses, st.Prepares, st.Evictions, st.Len
```

`App.StatementCache` returns a `framework.StatementCache` handle with `Stats`
and `Reset`. When the App has no cache, `Stats` reports zeros and `Reset` does
nothing.

`Prepares` counts the prepares the cache asked for. database/sql also prepares a
cached statement once on each pool connection the first time it runs there.
`Evictions` counts statements dropped by the size limit, by `Reset` and by a
stale plan. With `WithMetrics`, `/metrics` serves them as
`db_stmt_cache_hits_total`, `db_stmt_cache_misses_total`,
`db_stmt_cache_prepares_total`, `db_stmt_cache_evictions_total` and the gauge
`db_stmt_cache_entries`.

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

The cache costs 2 allocations and 8 bytes per read, and 21 allocations and
about 1.5 KB per transactional update: the transaction's set of bound
statements and one `Tx.StmtContext` per statement. A transaction that runs
the same statement again reuses its bound one.

`BenchmarkStmtCacheSQL` replays the exact statements with and without a prepare
and puts one compile at roughly 13 to 20 µs on modernc SQLite. A read by key or
a write spends a large share of its time there. A list page spends most of its
time sorting and scanning, so its gain is smaller and, by the fastest runs,
within noise for the include. No Postgres numbers exist yet: this machine had
no Postgres server.

### IN lists of varying length

A relation load or a live sync read sends `IN ($1, ..., $n)` with one
placeholder per key, so each length is its own text. `BenchmarkStmtCacheVaryingIn`
measures that churn on the same database:

| Read | Off: median | On: median | compiles/op off → on |
|---|---|---|---|
| list pages of 1 to 64 rows, `include=author` | 2285 µs | 2337 µs | 3 → 0 |
| `in` filter of 1 to 256 ids (256 texts, 128 slots) | 2552 µs | 2218 µs | 1 → 1 |

The `in` filter evicts on every call and is still no slower than running
uncached. Padding the lists to powers of two, so the lengths share a few texts,
was tried and measured slower: 18% with the cache on and 37% with it off,
because the filter path costs about 20 µs per bound value, more than the
compile padding saves. GoFastr leaves IN lists at their length. On Postgres a
miss adds round trips, so this may differ there, and there are no Postgres
numbers yet.

## Common mistakes

- **Building handlers outside the App.** A handler from `crud.NewCrudHandler`
  or `framework.NewCrudHandler` has no cache. Use `app.CrudHandler(name)`.
- **Wrapping the handler's executor.** A `CrudHandler` whose `DB` is a wrapper,
  such as a slow query logger, runs uncached, because the cache only routes the
  pool itself or a `*sql.Tx`.
- **Turning it on behind PgBouncer in transaction mode.** Statements prepared on
  one server session are missing on the next. Leave it off there.
- **Expecting it to cache results.** It saves compiling the SQL, not running
  it. A slow query stays slow; add an index.
