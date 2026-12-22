# Benchmarks

GoFastr ships a tiered set of Go benchmarks. Each tier maps to a category
of claim or hot path; together they exercise the parts of the framework
the README makes claims about, against both SQLite and Postgres.

## Tiers

| Tier | What it covers                                                  | DB? |
|------|------------------------------------------------------------------|-----|
| 1    | Claims-defending end-to-end (includes vs N+1, cursor depth, batch vs N, streaming) | Both |
| 2    | Hot-path microbenchmarks (router lookup, middleware chain, JSON casing, DSL parse) | No  |
| 3    | Concurrency & background (event bus fan-out, SSE drop rate, cron tick) | No  |
| 4    | Startup & infra (AutoMigrate idempotent, schema diff, in-memory search) | Both (search is in-memory) |
| 5    | TechEmpower-style endpoints (Plaintext, JSON, SingleQuery, MultiQuery, Fortunes-like, Updates) | Both |
| 6    | Latency percentiles + concurrency (p50/p90/p99/p999 at parallelism 1/8/64) | Both |
| 7    | Stdlib baselines (`net/http` + `database/sql` paired with framework equivalents) | Both |
| 8    | Operational (cold start; sustained heap; goroutine leak check) | Cold start: SQLite. Heap and goroutines: both |
| 9    | UI runtime: streaming list at real volume, SSE EventStream end-to-end, island RPC swap, UI host page render | Both |

## Running

```bash
make bench               # everything, BENCHTIME=1s BENCH_COUNT=3
make bench-tier1         # claims-defending end-to-end
make bench-tier2         # hot-path microbenchmarks
make bench-tier3         # concurrency & background
make bench-tier4         # startup & infra
make bench-tier5         # TechEmpower-style endpoints
make bench-tier6         # latency percentiles + concurrency
make bench-tier7         # stdlib baselines
make bench-tier8         # operational (cold start, heap, goroutines)
make bench-tier9         # UI runtime (streaming, SSE, islands, page render)

make bench-techempower   # alias for tier 5
make bench-overhead      # alias for tier 7 (framework vs hand-rolled)

make bench-sqlite        # everything, BENCH_SKIP_PG=1
make bench-pg            # only the /postgres/ sub-benchmarks
make bench-smoke         # every benchmark in the affected packages, once
```

Tunable via env:

- `BENCHTIME`: `-benchtime` value (default `1s`).
- `BENCH_COUNT`: `-count` value (default `3`). Pair with `benchstat`.
- `BENCH_TIMEOUT`: `-timeout` value (default `30m`).
- `BENCH_PKGS`: which packages to scan (default `./framework/... ./core/router/... ./battery/search/...`).

Output captures land under `dist/bench/<scope>.txt` so they survive across
runs and can be compared with `benchstat dist/bench/old.txt
dist/bench/new.txt`.

## Postgres availability

Postgres benchmarks resolve a connection via the same path as the test
suite:

1. `TEST_POSTGRES_DSN` env var (`make postgres-up` starts one via
   docker-compose and prints the DSN), or
2. **skip**: Postgres sub-benchmarks are silently skipped, not failed.

`make bench-pg` stops with an error when `TEST_POSTGRES_DSN` is unset; `make bench` and
the tier targets will just skip the Postgres half.

Use `make bench-pg-evidence` for CI or release notes. It runs the
Postgres-sensitive witnesses (`StreamingVsBuffered_RealVolume`,
`SchemaDiff`, and idempotent `AutoMigrate`), writes
`dist/bench/postgres-evidence.txt`, and fails if no `/postgres/`
sub-benchmark actually ran.

## Reading the output

Standard Go benchmark line:

```
BenchmarkTier1_IncludesVsN1/sqlite3/eager-include/limit=100-14  607  1834105 ns/op  ...
                            ^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^
                            sub-benchmark path: dialect / variant / size
```

For benchmarks that report custom metrics (`b.ReportMetric`), look for
named columns like `drop_rate`, `delivered`, `dropped`, `response_bytes`.

## Tier 1: what to look for

These exist to either back up the README or expose a hole.

### 1.1 Includes vs N+1
Eager (`?include=author,comments`) must outscale naive per-row fetches.
The win factor is `≈ N * round-trip cost`; on Postgres the gap should be
1–2 orders of magnitude.

### 1.2 Cursor pagination at depth
`offset/page=180` should degrade vs `offset/page=1` as table size grows.
`cursor/page=180` should be **flat**: same cost as page 1. If cursor
degrades, the keyset query lost its index or the cursor field is wrong.

### 1.3 Batch vs N
50-item batch should beat 50 individual POSTs by both per-tx overhead and
per-request middleware overhead. The gap is widest on Postgres where the
network round-trips dominate.

### 1.4 Streaming vs buffered
**Known caveat:** the benchmark's entity keeps the default `?limit=` cap
of 100, so it streams 100 rows with `?stream=true`. That measures the
per-row encode/write overhead, not the bounded memory of a long list. An
entity with `Pagination.MaxListLimit: 1000` streams `?limit=1000` without
the parameter. `StreamingListRealVolume` in tier 9 measures 1k to 10k rows.

## Tier 2: what to look for

- **Router lookup**: should be near-flat across N=1..1000 routes
  (tree match, not linear scan). Compare against `http.ServeMux`.
- **Middleware chain**: measure the cost of `Recovery → RequestID →
  Logging → SecurityHeaders → Timeout`. The Logging middleware writes
  stdout; benchmarks that don't redirect it will see I/O overhead.
- **JSON casing**: every response row has its keys converted
  (`convertMapKeys`), and a write converts the request body's keys too. 4 allocations per 10-key
  row is the 2026-10-18 baseline.
- **DSL parse**: agents may invoke this per prompt. Should stay well
  under 100µs for a complex query.

## Tier 3: what to look for

- **Event bus fan-out**: synchronous is dominated by handler slice
  copy + handler calls; per-emit allocations should scale linearly with
  N (the snapshot copy).
- **SSE backpressure**: a bounded subscriber buffer paired with a slow
  consumer should drop the oldest surplus in default mode; the
  `drop_rate` metric records this. `?slow=block` is the opt-in
  stronger-delivery mode and intentionally trades emitter latency for
  delivery.
- **Cron tick**: scanning N jobs at minute boundaries. ~175µs for N=1000
  baseline; budget for in-process schedulers running many jobs.

## Tier 4: what to look for

- **AutoMigrate re-run**: the "safe to run on every boot" claim. Should
  stay under ~10ms even at 50 entities. Postgres is much slower than
  SQLite because the live-schema read (one bulk
  `information_schema.columns` query feeding both existence and
  column-add detection) is a network round-trip.
- **Schema diff**: same shape, but pays for the full information_schema
  lookup. Acceptable as a one-shot CLI command, not as a hot path.
- **In-memory search**: confirms O(corpus) scan. 10k docs ≈ 3ms per
  query is fine for tests/demos; production needs a real backend.

## Tier 5: TechEmpower-style endpoints

The six canonical comparable workloads. Numbers here can be cross-
referenced with the published TechEmpower Framework Benchmarks
(techempower.com/benchmarks) to see roughly where GoFastr sits next to
Gin/Echo/Fiber/Actix/etc.

| Bench               | Workload                                            |
|---------------------|-----------------------------------------------------|
| `Plaintext`         | Return `Hello, World!`. Pure routing + write cost. |
| `Plaintext_WithDefaults` | Same, through default middleware chain.       |
| `JSON`              | Encode `{"message":"Hello, World!"}`.              |
| `SingleQuery`       | `GET /worlds/{id}`, one row by PK.                 |
| `MultiQuery`        | Same, N times per request (1/5/10/20).             |
| `FortunesLike`      | List a small full table, the closest API analogue. |
| `Updates`           | GET-modify-PUT N rows (1/5/10/20).                 |

Throughput in req/s = `1e9 / ns_per_op`. Compare with caution: the
TechEmpower harness uses real network listeners + multiple client
connections, while these run through `httptest`'s in-memory `ResponseRecorder`,
which is faster than the wire. The relative shape (Plaintext > JSON >
SingleQuery > MultiQuery > Updates) holds; absolute numbers don't
translate one-to-one.

## Tier 6: latency percentiles + concurrency

`BenchmarkT6_*` benchmarks record per-operation latencies and emit
`p50_ns`, `p90_ns`, `p99_ns`, `p999_ns`, and `max_ns` via
`b.ReportMetric`. Mean ns/op hides the tail; the percentiles surface it.

Parallelism is exercised via `b.RunParallel` + `b.SetParallelism(N)`,
where N is the multiplier over `GOMAXPROCS`. So `parallelism=8` on an
8-core machine gives 64 worker goroutines.

What to look for:

- **p99 ÷ p50 ratio**: under load, anything above 3× means significant
  tail growth. SQLite write-heavy workloads will hit this immediately
  because writes serialise.
- **List concurrency slope**: the benchmark opens one connection for both
  databases, so read-only lists stay flat on Postgres too. Raise
  `SetMaxOpenConns` in `framework/bench_helpers_test.go` to see Postgres
  scale.
- **Mixed RW**: each worker sends one write per ten requests, so a run
  that stops mid-cycle is slightly off 9:1.

## Tier 7: stdlib baselines (the overhead tax)

Hand-rolled `net/http` + `database/sql` implementations of plaintext,
JSON, single-query, and filtered list endpoints, paired with the same
endpoints expressed through the framework. The delta is what the
declare-once style actually costs.

What to look for (2026-10-18, SQLite, darwin/arm64):

- **Plaintext and JSON** go through the router and not much else. Both
  run within 10% of `http.ServeMux` (Plaintext 445 ns against 410 ns,
  JSON 542 ns against 494 ns, 10 allocs on each side). A bigger gap
  points at router work on the request path.
- **SingleQuery** exposes the entity and CRUD machinery: filter
  parsing, case conversion, projection, the access check. It runs about
  30% above the hand-rolled handler (7.6 µs against 5.8 µs).
- **FilteredList** is the widest path. The hand-rolled baseline runs
  the same COUNT query, selects the same eight columns and writes the
  same `data`/`total`/`page`/`perPage`/`totalPages` envelope as the
  generated list, so the pair compares equal work. The framework side
  allocates less (2,381 allocs against 3,027) and runs about 4% slower
  (167 µs against 161 µs).

### Benchmarks measure the production posture

The fixtures build requests the way a deployed app sees them:

- `benchRequest` (in `bench_helpers_test.go`) creates a request whose
  context switches off the two wrappers a test binary arms for every
  response: the retired-markup scan (`internal/retired.ProductionContext`)
  and the render diagnostics (`internal/renderdiag.ProductionContext`).
  Production never runs either, so a benchmark that keeps them on times
  dev instrumentation.
- `benchAuthed` does the same and stamps a user into the context with
  `handler.SetUser`, the shape production auth middleware produces.
  Generated CRUD requires a session by default, so without it the
  `setupBlogDomain` entities answer 401 before the handler body runs.
- `benchMountCrud` mounts CRUD routes through `App.CrudHandler`, which
  wires the registry, JSON casing, hooks and events. A bare
  `NewCrudHandler` has no registry, so `?include=` answers 400.

The `*_NetHTTP` baselines keep `httptest.NewRequest`: they never pass
through either wrapper.

### Every benchmark runs once in CI

`go test` never runs benchmarks, so one that breaks fails nobody's
build. `make bench-smoke` (`scripts/bench-smoke.sh`) runs every
benchmark in the affected packages once (`-benchtime=1x`,
`BENCH_SKIP_PG=1`), and CI runs it after the test step. It proves each
benchmark still runs; it measures nothing.

## Tier 9: UI runtime streams, islands, and full SSR

The framework does more than JSON CRUD: it also has an SSR-with-hydration
runtime, SSE/island plumbing, and a UI host. These benchmarks measure
those paths.

| Bench | Workload |
|-------|----------|
| `StreamingListRealVolume` | Calls `serveStreamingList` directly with 1k / 5k / 10k row limits, which bypasses the default `?limit=` cap of 100. The honest streaming-throughput measurement. |
| `StreamingVsBuffered_RealVolume` | Buffered (50 paginated requests × 100 rows = 5000) vs streaming (one request × 5000). Apples-to-apples comparison at real volume. |
| `SSEEventStream` | Subscribes to `/posts/_events` via the real handler, fires 500 events, reports `events_delivered`, `events_dropped`, `delivery_ratio`, `bytes_received`. |
| `IslandRPC` | One island RPC swap end-to-end: GET against an island endpoint that renders ~10 row fragments. Measures the canonical "click → fetch → swap" pattern. |
| `IslandRPC_Concurrency` | Same handler from 1, 8 and 64 concurrent workers, with p50/p90/p99 reporting. |
| `UIHostPageRender` | Full SSR through `uihost.Mount`: layout + screen + runtime injection. Two screens (simple + 50-item list). |

Two more benchmarks live beside the UI host and are not part of
`make bench-tier9`:

```sh
go test ./framework/uihost -run='^$' -bench=FirstPaint
```

`FirstPaintCold` prepares the inlined CSS of pages with component sets the
host has not seen. `FirstPaintWarm` repeats 32 or 256 different pages, a few
of them popular, under three byte budgets. It reports the heap the
[first-paint cache](runtime-contract.md#first-paint-css-caching) keeps
(`heap-MiB`) beside what it counts against its budget (`counted-MiB`).

### What to look for

- **Streaming avoids the round trips of buffered pagination.** For 5,000
  rows, SQLite took 13.4 ms/op with buffered pagination and 12.2 ms/op
  with streaming on 2026-10-18. The [2026-07-18 snapshot](perf-results.md#historical-snapshot-2026-07-18-v0260)
  (v0.26.0) measured 46.7 ms/op with buffered pagination and 11.5 ms/op
  with streaming on Postgres, a **4.1× speedup**.
- **SSE delivery_ratio** ≪ 1.0 under bursty emit. Default subscribers
  drop oldest events on overflow; this is documented behaviour. A
  regression means the ratio drops further at a fixed emit rate.
- **Island RPC** should stay sub-100µs for a small (~10-row) fragment.
  This is the response-time floor for "click → see new content."
- **UIHostPageRender** vs `BenchmarkT7_JSON_GoFastr` (~500ns) tells
  you what SSR + hydration shell adds over a bare framework JSON
  response. The 15–16 KB witness pages take about 140–160 µs
  (2026-10-18) for the HTML tree build and runtime script injection.

### Caveats

- `httptest.ResponseRecorder` removes wire latency and flushing
  semantics. SSE numbers are **lower bounds on encoding cost**, not
  RPS over a real network.
- Real island deployments include client-side hydration time that
  these benchmarks don't measure (Go can't time JS). Wire that in via
  Playwright if it matters.

## Resource benchmarks (separate from the Tier 1-9 Go bench suite)

Resource numbers cover binary size, peak RAM during `go build`, and idle
and under-load RAM of each running binary. They are produced by a separate
runner under `cmd/bench-resources/` rather than `go test`. They aren't
expressed as Go benchmarks because the unit of measurement is "one
fully-built and warmed binary", not "one operation".

```bash
make bench-resources             # default LOAD=200 requests per app
LOAD=500 make bench-resources    # override
```

Three bench apps under `benchmarks/apps/<name>/`:

| App       | What it uses                                                          |
|-----------|----------------------------------------------------------------------|
| `minimal` | `NewApp` + one plaintext route. No DB, no entities. Establishes the floor. |
| `crud`    | One entity, SQLite + auto-migrate + CRUD routes.                     |
| `full`    | Most framework features on, with two batteries (`search`, `storage`): three related entities with relations, audit log, cron, MCP, UI host + one screen, file storage, in-memory search backend, RolePolicy + RequirePermission, multi-tenant scope, custom endpoints, plugin, OpenAPI + its HTML docs page, lifecycle hooks. |

Plus the two cmd binaries (`gofastr`, `kiln`) for build-only comparison.
The entity-backed apps refuse invalid entity declarations at startup,
before migration or serving, so a broken setup cannot yield measurements.

Output is Markdown to stdout and `dist/bench/resources.md`:

Measured 2026-10-18 on darwin/arm64 with Go 1.27.2 (v0.90.0):

| App     | Bin size | Build peak RAM | Idle RAM | Loaded RAM |
|---------|---------:|---------------:|---------:|-----------:|
| minimal | 22.2 MB  | 357 MB         | 21.7 MB  | 24.0 MB    |
| crud    | 29.1 MB  | 831 MB         | 28.3 MB  | 30.3 MB    |
| full    | 30.2 MB  | 804 MB         | 28.6 MB  | 31.4 MB    |

The `gofastr` CLI builds to 52.2 MB and `kiln` to 31.2 MB.

### What to look for

- **Bin size delta `crud` − `minimal`** is mostly the SQLite driver,
  the pure-Go `modernc.org/sqlite` (no cgo), plus the entity, CRUD and
  migration packages.
- **Bin size delta `full` − `crud`** is what every other framework
  feature costs at once: UI host, file storage, search backend, audit,
  cron, MCP, access control, multi-tenant, OpenAPI, plugins.
  About **+1.1 MB** total. They're code paths inside the framework
  and its sibling packages, not separate binaries' worth of code.
- **Build peak RAM** is mostly compiling the SQLite driver, a large
  machine-translated Go package. CI machines need to budget ~1 GB
  headroom for the compile step.
- **Idle vs Loaded RAM** should be roughly equal after a warmup. A
  significant climb under load means GC pressure, retained slices, or
  goroutine leaks. Pair with Tier 8's `HeapAfterLoad`.

### Dev-server RAM

`gofastr dev` runs the app plus a watcher that rebuilds on change. On
`examples/meridian` the whole process tree idles at about 95 MB (the
dev process itself at 35 MB), and a rebuild after a real edit peaks at
about 256 MB with a warm build cache. A cold first build pays the full
build peak from the table above.

## Tier 8: operational

- **`ColdStart_*`**: time from `NewApp` through first request served.
  Reported as ns/op; with `benchtime=1x` that's effectively the cold-
  start latency for a single binary instance.
- **`HeapAfterLoad`**: drives 5000 list requests, then reads
  `runtime.MemStats`. Reports `heap_alloc_bytes` (live heap),
  `heap_objects`, `mallocs`, `frees`, `gc_pause_total_ms`, `gc_cycles`.
  A regression in live heap means we're retaining state across
  requests; a regression in pause time means GC pressure grew.
- **`GoroutinesAfterLoad`**: sanity check for goroutine leaks.
  `gor_delta` should always be 0 (or very small).

The Tier 8 benchmarks deliberately use `-benchtime=1x` because they're
property assertions, not iteration timings. Reading per-run values is
the point.

## Adding a benchmark

Co-locate with the code being measured: `bench_*_test.go` in the same
package. Use `forEachBenchDialect` if it needs a DB. Skip not fail when
external infrastructure is missing.

Every benchmark should:

1. Set up state outside the timed loop (`b.ResetTimer()` after).
2. Report allocations with `b.ReportAllocs()` when allocation cost is
   relevant.
3. Report custom dimensions with `b.ReportMetric(...)` when raw ns/op
   isn't the whole story (drop rates, body sizes, etc.).
4. Have stable, deterministic input so runs are comparable.

## Comparing runs

```bash
make bench BENCH_COUNT=10 BENCHTIME=1s
mv dist/bench/all.txt dist/bench/before.txt

# … make a change …

make bench BENCH_COUNT=10 BENCHTIME=1s
benchstat dist/bench/before.txt dist/bench/all.txt
```

`benchstat` (`go install golang.org/x/perf/cmd/benchstat@latest`) reports
geometric mean + p-value so noise doesn't show up as a regression.

## Reactive load benchmark

`benchmarks/reactive` measures what live updates cost a server when many
people work on the same data at once. A small issue tracker, the SUT,
runs as a child process under fixed limits. A separate load generator
drives 100 headless clients against it through the real protocol: page
loads, the one `/__gofastr/sse` bus and JSON actions. When a run ends, it
compares what every client shows with the database.

### Running it

From the repository root, on Linux or Windows:

```bash
go run ./benchmarks/reactive/cmd/reactive-load -label native -delivery native
```

Each run writes `env.json`, one JSON file per scenario, `summary.json`
and `REPORT.md` to `benchmarks/reactive/_results/<label>/`, which git
ignores. A full run takes about ten minutes; run it on a quiet machine.

On Windows the generator puts the SUT in a Job Object with a 1 GiB memory
limit and reads the limit back before it trusts it. On Linux it sets no
hard cap, and the report says so, because a cgroup around the child alone
is not built and `systemd-run -p MemoryMax=1G` would also cap the
generator. GOMAXPROCS and GOMEMLIMIT apply on both.

| Flag | Default | Meaning |
|---|---|---|
| `-label` | `baseline` | results go to `<out>/<label>/` |
| `-out` | `benchmarks/reactive/_results` | results root |
| `-delivery` | `baseline` | the SUT's delivery path: `baseline`, `native` or `native-screen` |
| `-scenarios` | `all` | comma-separated subset, such as `writers-20,membership-churn` |
| `-warmup`, `-steady` | `3s`, `30s` | unmeasured warmup, then the measured window per scenario |
| `-gomaxprocs`, `-gomemlimit` | `2`, `128MiB` | set on the SUT and read back from it |
| `-memory-cap-mib` | `1024` | hard cap where the OS supports one, `0` for none |
| `-profile` | off | save the SUT's CPU profile over each window and its allocation profile at both ends (`<scenario>.cpu.pprof`, `.allocs0.pprof`, `.allocs1.pprof`) |
| `-live-window-min`, `-live-window-max` | framework default | the SUT's `framework.WithLiveWindow` |
| `-client-gap` | `100ms` | a what-if for the live clients' wait between syncs: a duration, `adaptive` (as long as the last sync took, at most 100 ms) or `flight` (20 ms, or 100 ms when a bump arrived during the last sync). The report notes it |

`benchmarks/reactive/compare.sh` runs `baseline` on the framework from
before live data (`e89d80d8e`), then `native` on your checkout, back to
back, with your checkout's load generator and the same flags. It builds
the old SUT in a temporary worktree and refuses to run if the
benchmark's first commit changed anything outside `benchmarks/`. It
writes both runs and `COMPARE.md`, one table per scenario with the ratio
of the second run to the first. `WORK` (scratch space), `STEADY`,
`SCENARIOS`, `OUT`, `LABEL_BEFORE` and `LABEL_AFTER` override its
defaults. To compare two runs you already have:

```bash
go run ./benchmarks/reactive/cmd/reactive-compare -o _results/COMPARE.md _results/<label> _results/<label>
```

`go test ./benchmarks/reactive/...` runs a smoke test only: one SUT in
process per delivery path, a few clients, a few seconds. It checks that a
write reaches readers of the project and never an outsider or a revoked
member, that a grant brings rows back without a page read (not on
`baseline`), and, on `native`, that the contention mutation commits one writer and answers the
other 409.

### The app

The fixture is deterministic: 100 users, 4 teams, 8 projects, 800 issues
with blocker links, and one 4 KiB document per project. 30 users belong
to two teams, so 30% of audiences overlap. Each writer owns one issue on
its screen, so the steady workloads have no version conflicts. SQLite
runs in WAL mode with `synchronous=NORMAL` and 4 connections.

Every delivery path shares the handlers, schema, screens and wire format
behind the `Delivery` interface in `internal/sut/delivery.go`:

- `baseline` uses only island pushes. Each screen has a per-user topic;
  after a write the handler reads the changed rows, asks the database who
  may read the project, and pushes every row to every session of every
  reader with `island.Manager.PushUpdate`.
- `native` uses `App.Live()`. A screen joins `project/{project}`, whose
  join asks `App.Reader` whether the viewer may read the project. Each
  row is a region with `ForRecord("issues", "id")`, so a write re-renders
  about 0.3 KiB per reader. A membership change calls `Recheck`. Carets
  stay on island pushes, because live data has no ephemeral lane.
- `native-screen` renders the whole project screen as one region, so
  every write re-renders all 100 rows, about 17 KiB, for every viewer. It
  measures what per-row regions save.

The live clients follow `core-ui/live`: one sync in flight, 100 ms
between syncs, a reread on `{"r":1}` or a skipped event id, and backoff
from 250 ms to 10 s on a 5xx or 429.

### Scenarios

| Name | Load |
|---|---|
| `ops` | every operation alone, 50 times, to count statements, prepares, pushes and allocations per operation |
| `idle-100` | 100 connected clients, no writes |
| `writers-20`, `writers-50` | 100 clients, 20 or 50 of them writing at 1 action/s |
| `burst-50` | 50 writers firing at the same instant once per second |
| `hot-properties` | 20 writers at 5 actions/s |
| `collab-docs` | 40 clients on 8 documents, one editor per document saving every 250 ms, carets every 100 ms, plus 20 list writers |
| `relational-queries` | 20 writers plus 20 clients running the permission-aware list query at 2/s |
| `membership-churn` | 20 writers; 10 users lose and regain the membership behind their open screen every 2 s |
| `slow-and-reconnect` | 50 writers; 10 clients read their stream at 2 KiB/s, 10 others drop and reopen it every 5 s |
| `optimistic-contention` | `native` only: 3 viewers of each project set the same issue's status or priority at the same instant, twice a second |

### What it measures

From the SUT, over the measured window: CPU time, peak RSS and commit,
allocations, GC cycles and pauses, database queries, execs, prepares and
transactions, pushes and bus drops, and live syncs with their bytes and
mean time. From the clients: mutation latency and the time until each
reader sees a write, split on the live paths into the write, the bump,
the client's wait and the sync. A write counts as delivered when its
version or a newer one of the same row reaches the reader.

A scenario fails if a reader at full speed misses a row, a row reaches a
user after revocation, a fragment arrives twice or on the wrong screen, a
mutation fails, a list returns a row outside the caller's scope, or a
client does not match the database after the drain. A scenario also
carries a warning when the generator ran short of cores or other
processes used more than a quarter of the host's CPU, because the SUT
then saw less load, or worse latency, than a quiet machine would give.

### Results, 2026-12-18

The setup:

- **Host:** an i9-11900K with 16 threads on Windows 10. The SUT ran under GOMAXPROCS 2, GOMEMLIMIT 128 MiB and a 1 GiB job cap.
- **Before:** `baseline` on the framework at `f8e2ac393`, from before live data.
- **After:** `baseline` and `native` on the branch that added live data.
- **Repeats:** each run went twice, interleaved. Each number below is the mean of the two runs.

Every scenario in all six runs passed: no missed rows, no unauthorized rows, and every client matched the database at the end.

| Scenario | Path | SUT CPU (cores) | Peak RSS (MiB) | Visible p50 / p95 / p99 (ms) | Syncs per write |
|---|---|---:|---:|---:|---:|
| `writers-20` | before, `baseline` | 0.04 | 56 | 1.6 / 2.6 / 3.0 | 0 |
| | `native` | 0.22 | 96 | 5.9 / 62.8 / 71.6 | 13.7 |
| `writers-50` | before, `baseline` | 0.10 | 57 | 1.7 / 35.7 / 51.2 | 0 |
| | `native` | 0.42 | 97 | 28.0 / 124.4 / 129.5 | 12.9 |
| `burst-50` | before, `baseline` | 0.05 | 64 | 26.8 / 81.4 / 108.0 | 0 |
| | `native` | 0.22 | 98 | 157.7 / 208.1 / 245.0 | 4.0 |
| `membership-churn` | before, `baseline` | 0.09 | 57 | 4.5 / 76.8 / 101.2 | 0 |
| | `native` | 0.38 | 98 | 8.0 / 75.8 / 158.1 | 14.0 |
| `slow-and-reconnect` | before, `baseline` | 0.13 | 57 | 3.8 / 33.3 / 967.7 | 0 |
| | `native` | 0.50 | 96 | 28.6 / 124.7 / 173.2 | 12.8 |

`native` uses three to five times the CPU of `baseline` and adds 40 MiB of peak memory. Updates reach readers later: the batch window is 25 to 200 ms, and each reader reads its rows again as itself. In return:

- The app writes no permission filtering or fan-out code.
- Slow and reconnecting clients all converged, against 94 to 97 of 100 with `baseline`. Their p99 time to visible was 173 ms instead of about a second.
- Contended writes resolve to one winner and a 409 for the rest.

`baseline` on the new framework stayed within run-to-run noise of `baseline` on the old one.

The peak memory comes from page loads, not from writes. When a stream opens, its ready frame makes the page read everything it shows once more, which covers any write between the render and the join. With 100 row regions per page, 100 clients joining at once render about 10,000 regions in a few seconds. RSS at the end of a window was 68 to 84 MiB.

The CPU is mostly re-rendering each row for each reader. A sync renders every row region with its own query, because a region can't yet render from rows its parent already read.

## See also

- [UI capability map](ui-capability-map.md) separates composed capability from packaged convenience and measured performance.
- [Runtime contract](runtime-contract.md) defines the UI paths being measured.
- [Events and SSE](events.md) documents delivery semantics behind drop-rate metrics.

## Common mistakes

- **Not skipping Postgres when it's unavailable.** Use
  `forEachBenchDialect`, which calls `b.Skip` correctly. Don't fail.
- **Allocating inside the timed loop.** Build payloads before
  `b.ResetTimer()`.
- **Benchmarking through stdout-writing middleware.** Some default
  middleware writes a request log per call; either redirect output or
  use `WithoutDefaultMiddleware()` for hot-path measurements.
- **Trusting a single run.** Use `BENCH_COUNT=10` + `benchstat` for any
  comparison that matters.

## Improvement opportunities

The prioritized list of optimizations these benchmarks surfaced,
together with the specific bench that exposed each one, a verify
step, and the verification results, lives in [`perf-results.md`](perf-results.md).
Update it whenever a new hotspot appears or a fix lands.
