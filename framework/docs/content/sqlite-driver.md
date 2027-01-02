# SQLite driver

GoFastr talks to SQLite through pure-Go `modernc.org/sqlite` — **zero CGO required**, so `CGO_ENABLED=0 go build` produces static binaries with no C toolchain dependency.

## Configuration

Import `github.com/DonaldMurillo/gofastr/sqlite/stdlib` for its side effect. It registers `modernc.org/sqlite` under the conventional `"sqlite3"` driver name and rewrites every DSN with production-safe defaults (`gofastr init` adds this import automatically):

```go
import (
	"database/sql"

	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

db, err := sql.Open("sqlite3", "app.db")
```

In an app built with [`gofastr build --target`](wasm.md) (experimental, not supported yet) the same import and the same DSNs open SQLite's own WebAssembly build, because `modernc.org/sqlite` does not compile there. A function or hook registered on `modernc.org/sqlite` is not available in it. `Rows.ColumnTypes` there knows a column's name and declared type (`DatabaseTypeName`), and not its `ScanType`, `Length` or `Nullable`.

The WebAssembly driver can also refuse SQL by its context. `guard.With(ctx, enter)`, from the experimental `sqlite/guard`, returns a context whose statements and transactions first call `enter`, and return its error if it gives one. In a transaction, whether `BeginTx`, `BEGIN` or `SAVEPOINT` began it, `enter` is called once, and the function it returns is called when the transaction is over. Until then, what runs with the same context on another connection does not call `enter` either. If such a transaction is still open when its connection goes back to the pool, it is rolled back. `guard.With(ctx, nil)` takes `enter` off again. [`battery/localfirst`](local-first.md) uses it to stop what one person's request left running before another person gets the browser. A native build does not call `enter`.

Common DSNs:
- `app.db` or `file:app.db` — persistent file on disk
- `file::memory:?cache=shared` — in-memory database for tests (shared cache keeps tables alive across pooled connections)

## Default parameters added by the DSN rewrite

Four parameters are injected onto every opened DSN unless you explicitly set your own value:
- **`_time_format=sqlite`** — writes `time.Time` values in SQLite's `2006-01-02 15:04:05.999999999-07:00` layout (byte-compatible with `mattn/go-sqlite3` and GoFastr's timestamp scanners)
- **`_pragma=busy_timeout(5000)`** — waits up to 5 seconds on brief write contention instead of immediately returning `SQLITE_BUSY`
- **`_pragma=foreign_keys(1)`** — enforces `FOREIGN KEY` constraints on every connection (SQLite leaves them off by default; pass `_pragma=foreign_keys(0)` if you explicitly need to opt out)
- **`_txlock=immediate`** — begins write transactions with `BEGIN IMMEDIATE` so `busy_timeout` applies up front instead of failing with `SQLITE_BUSY_SNAPSHOT` on read-then-write upgrades (read-only transactions stay deferred)

For writable, file-backed databases (skipping `:memory:`, `mode=memory`, `mode=ro`, `immutable=1`, query-only, and unnamed DSNs; automatically falling back without these defaults if SQLite reports `SQLITE_READONLY` on a read-only file, directory, or mount), four additional performance defaults are applied unless set explicitly in the DSN:
- **`_pragma=journal_mode(WAL)`** — enables Write-Ahead Logging for concurrent readers and faster commits
- **`PRAGMA synchronous=NORMAL`** — syncs at WAL checkpoints instead of every transaction commit. Applied per connection only after `PRAGMA journal_mode` confirms the connection is actually in `wal` mode, so callers selecting a rollback journal (or connections that could not enter WAL) keep SQLite's `FULL` default. An app that switches a connection out of WAL mode after opening (for example with `PRAGMA journal_mode=DELETE`) should also execute `PRAGMA synchronous=FULL` if it needs full rollback-journal durability
- **`_pragma=temp_store(MEMORY)`** — keeps temporary tables and indices in RAM
- **`_pragma=cache_size(-32000)`** — allocates a 32 MiB page cache per connection on native builds (the browser WebAssembly driver keeps its 2 MiB per-connection cap)

## Single-writer concurrency tips

SQLite allows one writer at a time (and many concurrent readers once WAL mode is enabled):
- Keep write transactions short; never make outbound HTTP calls inside a SQL transaction.
- Under heavy concurrent writes, keep `db.SetMaxOpenConns(1)` (or separate read/write pools) so Go serializes writers cleanly rather than racing on `busy_timeout`.
- When an app runs on a single SQLite connection (`db.SetMaxOpenConns(1)`), high `GOMAXPROCS` values can spend CPU bouncing goroutines across OS threads that all wait on the same pool connection. For DB-bound single-connection deployments, benchmark a smaller `GOMAXPROCS` (such as `GOMAXPROCS=2`) on the target server; for read-heavy file-backed workloads, prefer WAL mode with a separate read pool rather than throttling `GOMAXPROCS` globally.
- Mount a persistent disk volume in production (never ephemeral container storage or NFS), and use SQLite's online backup API (`.backup` or `VACUUM INTO`) instead of copying files directly.

## Moving to PostgreSQL later

Entities, migrations, hooks, query DSL, includes, and cursor pagination target the same SQL abstraction across SQLite and PostgreSQL. Switching later mostly means opening a Postgres `*sql.DB` and updating any raw dialect-specific SQL you wrote by hand.

## Common mistakes

- **Opening `"sqlite3"` without importing `_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"`:** either the driver is unregistered or you miss the automatic `_time_format=sqlite`, `busy_timeout(5000)`, `foreign_keys(1)`, and `_txlock=immediate` defaults.
- **Using `:memory:` without `?cache=shared` across multiple connections:** each pooled connection gets its own empty database, causing "no such table" errors in tests.
- **Running SQLite on an ephemeral container disk or NFS share:** ephemeral disks wipe data on redeploy, and network filesystems break SQLite file locking.
- **Copying `app.db` with `cp` while the server is running:** a raw file copy can miss `-wal`/`-shm` or capture a torn snapshot. Use `VACUUM INTO` or SQLite's `.backup` command while the server is up.
