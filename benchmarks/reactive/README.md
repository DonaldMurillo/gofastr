# Reactive load benchmark

This benchmark measures what live updates cost a GoFastr server when many people work on the same data at once. A small issue tracker (the SUT) runs as a child process under fixed limits. A separate load generator drives 100 headless clients against it through the real protocol: page load, the one `/__gofastr/sse` bus, and JSON actions. When a run ends, the generator compares what every client shows with the database.

The first recorded run is the `baseline` delivery path in [`results/baseline/`](results/baseline/REPORT.md). The same harness reruns against the `native` path, which uses the framework's live data (`framework/live`), so the two reports compare directly:

```powershell
go run ./benchmarks/reactive/cmd/reactive-load -label native -delivery native
```

## Run it

Windows (PowerShell), from the repository root:

```powershell
go run ./benchmarks/reactive/cmd/reactive-load -label baseline
```

Linux, from the repository root:

```bash
go run ./benchmarks/reactive/cmd/reactive-load -label baseline
```

On Windows the generator puts the SUT in a Job Object with a 1 GiB process memory limit and reads the limit back before it trusts it. On Linux it sets no hard cap, and the report says so. GOMAXPROCS and GOMEMLIMIT apply on both. Capping only the SUT on Linux needs a cgroup around the child process. That is not built yet: wrapping the whole command in `systemd-run -p MemoryMax=1G` would also cap the generator and the `go build` it runs, and the report could not verify it.

A full run takes about ten minutes. Useful flags:

| Flag | Default | Meaning |
|---|---|---|
| `-label` | `baseline` | results go to `<out>/<label>/` |
| `-delivery` | `baseline` | which delivery path the SUT uses |
| `-scenarios` | `all` | comma-separated subset, such as `writers-20,membership-churn` |
| `-warmup`, `-steady` | `3s`, `30s` | unmeasured warmup, then the measured window per scenario |
| `-gomaxprocs`, `-gomemlimit` | `2`, `128MiB` | set on the SUT and read back from it |
| `-memory-cap-mib` | `1024` | hard cap where the OS supports one, `0` for none |
| `-profile` | off | save the SUT's CPU profile over each measured window, and its allocation profile at both ends, beside the results (`<scenario>.cpu.pprof`, `.allocs0.pprof`, `.allocs1.pprof`; diff the two with `go tool pprof -base`) |
| `-live-window-min`, `-live-window-max` | framework default | the SUT's `framework.WithLiveWindow` |
| `-client-gap` | `100ms` | a what-if: the live clients' wait between syncs instead of the browser's, a duration, `adaptive` (as long as the last sync took, at most 100 ms) or `flight` (20 ms, or 100 ms when a bump arrived while the last sync was in flight). The report notes it |

### Before and after

`compare.sh` runs the comparison the PR reports: the `baseline` delivery on the framework from before the live data work (`e89d80d8e`), then `native` on this checkout, back to back, with this checkout's load generator and the same flags. The benchmark landed after `e89d80d8e`, so the script builds the "before" SUT in a temporary worktree of `e89d80d8e` with `benchmarks/reactive` taken from `04ac051d45`, the benchmark's first commit, and refuses to run if that commit changed anything outside `benchmarks/`. Run it on a quiet host, from the repository root:

```bash
WORK=D:/reactive-compare benchmarks/reactive/compare.sh
```

It writes `results/baseline-before/` and `results/native/`, each with a `sut-source.txt` naming the code its SUT was built from, and `results/COMPARE.md`, one table per scenario with both runs and the second's ratio to the first. `STEADY` (default `30s`), `SCENARIOS` (default `all`), `OUT`, `LABEL_BEFORE` and `LABEL_AFTER` override the defaults, and extra arguments go to both `reactive-load` runs. `WORK` holds the worktree, the binaries and the databases; set it, or the script uses `mktemp -d`. To compare any other runs:

```bash
go run ./benchmarks/reactive/cmd/reactive-compare -o results/COMPARE.md results/<label> results/<label>
```

`go test ./benchmarks/reactive/...` runs a smoke test only: one SUT in process per delivery path, a few clients, a few seconds. On every path it checks that a write reaches a reader of the project, never an outsider (on its own screen, or on the writer's project opened by URL), and never a user whose membership was revoked. On both live paths it also checks that a grant brings the rows back without a page read. On `native` it syncs a row region the screen dropped at the revocation, as a client that kept it would, and checks that the server answers it gone or with no row. On `native` it drives the contention mutation. A write from the version the page shows commits and reaches a reader. A write from an older version gets a 409, and the page then shows the value written first. An outsider's issue screen has no write buttons, and a hand-built post gets a 404. The timed runs never start from `go test`.

## The app

The fixture in `internal/fixture` is deterministic: 100 users, 4 teams, 8 projects, 800 issues with blocks and blocked-by links, and one 4 KiB document per project. 30 users belong to two teams, so 30% of audiences overlap. Every user has one project screen, and each writer owns one issue in it, so the steady workloads have no version conflicts by design.

| Route | What it does |
|---|---|
| `GET /p/{id}` | project screen: up to 100 issues with their open-blocker count, read through the entity read hooks that scope by team |
| `GET /d/{id}` | document screen |
| `POST /api/issues/{id}` | change one property under a version check; closing or reopening an issue updates the issues it blocks |
| `GET /api/issues?view=` | permission-aware list: blocked, by priority, open, mine; 25 rows with blocks and blocked-by |
| `GET`, `POST /api/documents/{id}` | snapshot read and revision-checked save |
| `POST /api/cursor` | caret position, pushed to the document's other readers and never stored |
| `POST /__bench/membership` | add or remove a team membership while screens are open |

SQLite runs in WAL mode with `synchronous=NORMAL` and a pool of 4 connections.

## The delivery seam

Everything between "a write committed" and "a fragment is queued for a session" sits behind the `Delivery` interface in [`internal/sut/delivery.go`](internal/sut/delivery.go). The handlers, schema, screens and wire format stay the same for every implementation. To test a new path, register it with `RegisterDelivery` and pass `-delivery <name>`.

`baseline` ([`internal/sut/baseline.go`](internal/sut/baseline.go)) uses only what the framework offers today:

- Each screen declares a per-user topic (`p:<project>:u:<user>`), because the bus has no index from session to user.
- After a write, the handler takes a sequence number, reads the changed rows back, and asks the database who may read the project. It then pushes every row to every session of every reader with `island.Manager.PushUpdate`.
- A membership change pushes a revoked or refresh state to the affected user's screens. The client reads its screen again on refresh.
- A document save pushes a notice with the new revision, and the client fetches the snapshot.

`App.ProjectEvent` refuses headless entities, so the baseline filters by permission by hand.

`native` ([`internal/sut/native.go`](internal/sut/native.go)) uses `App.Live()` instead. A screen joins the channel `project/{project}` on its SSE stream, and the channel's join asks `App.Reader` whether the viewer may read the project. The bus carries only bumps with record tags; a bump makes each open screen post one sync to `POST /__gofastr/live`, and the framework renders the regions whose tags it names again as the viewer. The project screen is split per row, the shape to use for a list whose rows change one at a time:

- The screen is a region on the project channel for the project record (`ForRecord("projects", "project")`), so an issue write never re-renders it. It renders the list with each row inside a region of its own.
- A row region follows the same channel for its issue (`ForRecord("issues", "id")`) and renders its row with its open-blocker count, about 0.3 KiB.
- Every read goes through `App.Reader`, so the entity read hooks decide what the viewer sees. Open-blocker counts come from `Reader.CountRelated` over a `blockers` many-to-many relation through `issue_links`, under the same hooks.
- The screen hands the rows it read to the row regions it renders through the context, so a screen of 100 rows reads one list and one count, not 100 of each. A row region synced on its own reads its row through the Reader, and answers empty when the viewer may no longer read it.
- The handlers are unchanged. After a write commits, the delivery calls `Changed` for every row it changed, the dependents whose open-blocker count moved included, naming `project`: a `From` column left out counts as unknown and would bump every joined project without a tag.
- A membership change calls `Recheck` for the user. That user's streams rerun their joins: a revoked screen gets a clear frame and empties at once, and a grant joins again and reads the rows back.
- Carets stay on the island push path, with the baseline's code. The live API has no ephemeral lane: it was cut from the framework on purpose.

`native-screen` ([`internal/sut/native_screen.go`](internal/sut/native_screen.go)) keeps the coarse shape to measure what per-row regions save: the project screen is one region on the project channel with no record, so every write re-renders all 100 rows, about 17 KiB, for every viewer of the project. Everything else is `native`'s.

On both live paths the load generator's clients speak the live protocol, following `core-ui/live/live.js` and `liveregion.js`. A client opens its stream with the addresses the page follows in `j`, waits for the ready frame, and posts syncs with the descriptors and tags the page rendered for the regions a bump's tags name. It keeps one sync in flight, waits 100 ms after the last one, folds bumps that land meanwhile into the next, rereads everything on `{"r":1}` or a skipped event id, empties a region on a clear frame, rejoins on a recheck frame, and backs off from 250 ms to 10 s on a 5xx or 429. A client that reconnects rereads on the new stream's ready frame and reads no page. When the screen's region answers, the row regions inside it are replaced; the sync is stateless, so the old ones simply stop being posted.

The contention workload uses the live mutation API, and that code sits apart in `internal/sut/native_contention.go` and `internal/load/records.go`. The issue screen renders status and priority with `Field` and one `Field.Option` button per value. A click posts `/__gofastr/live/m/issue-status` or `issue-priority` (a mutation is bound to its field) with the version the page shows. The mutation reads the row through `App.Reader`, so an outsider gets a 404, and answers `ErrConflict` when the version moved, which the framework sends as a 409 with that column's current value. It then claims the row with `UPDATE ... WHERE version = ?`, so of two writers that read the same version, one commits and the other gets the 409. The client follows `livewrite.js`: it writes from the version the page shows, keeps a field from moving backward, and takes the 409's value as the one the page shows. A 409 is not a violation in this workload. The report notes the conflict rate.

## Scenarios

| Name | Load |
|---|---|
| `ops` | every operation alone, 50 times, to count statements, prepares, pushes and allocations per operation |
| `idle-100` | 100 connected clients, no writes |
| `writers-20`, `writers-50` | 100 clients, 20 or 50 of them writing at 1 action/s |
| `burst-50` | 50 writers firing at the same instant once per second |
| `hot-properties` | 20 writers at 5 actions/s |
| `collab-docs` | 40 clients on 8 documents, one editor per document saving every 250 ms, every client posting its caret every 100 ms, plus 20 list writers |
| `relational-queries` | 20 writers, plus 20 clients running the list query at 2/s |
| `membership-churn` | 20 writers; 10 users lose and regain the membership behind their open screen every 2 s |
| `slow-and-reconnect` | 50 writers; 10 clients read their stream at 2 KiB/s, 10 others drop and reopen it every 5 s |
| `optimistic-contention` | `native` only, pending on `baseline` and `native-screen`, which has no optimistic mutation endpoint. 3 viewers of each project sit on its first issue's screen (`/i/{id}`) and set its status or priority at the same instant, twice a second, with the version their page shows; the other clients watch their project screens |

## What it measures

From the SUT, diffed across the measured window: CPU time, peak RSS and peak commit, allocations, GC cycles and pause quantiles, database queries, execs, prepares and transactions, pushes, push bytes and bus drops, and live syncs with the bytes they answered and the mean time the SUT spent in one. The SUT reports its own counters at `/__bench/stats`.

From the clients: mutation latency, time to visible update (write start to the fragment arriving at each reader), split on the live paths into `live_part_write` (the write until its answer), `live_part_mark` (the answer until the first bump after it: the bus and the batch window), `live_part_queue` (that bump until the sync that showed the row left: the client's gap and a sync in flight) and `live_part_sync` (that sync's round trip), document and grant latencies, wire bytes in both directions, list query latency and size, failed and conflicting mutations, and whether each client converged with the database.

The generator samples its own CPU and its schedule lag and reports them apart from the server's. If it ran short of cores or left actions late, the scenario carries a warning, because the SUT then saw less load than the scenario asks for. It also samples the whole host's CPU and reports what other processes used during each window. When that passes a quarter of the cores, the scenario carries a warning too: the SUT shared the machine, and its latencies are worse than a quiet host would give.

A scenario fails if any of these happen: a reader at full speed misses a row, a row reaches a user after the revocation, a fragment arrives twice or on the wrong screen, a mutation fails or conflicts, a list returns a row outside the caller's scope, or a client at full speed does not match the database after the drain. Slow clients that fall behind, rows missed during a reconnect, and lost cursor positions are warnings, and each one is counted in the report.

Every path coalesces. The baseline's mailbox keeps the newest frame per island, and a live sync reads the newest row, so two quick writes to one issue can reach a reader as the second version only. On every path, a write counts as delivered when its version or a newer one of the same row reaches the reader, whatever write caused the push, timed at that arrival. The report counts the writes delivered that way, never seen at their own version ("by a later version"), apart from the rest. Document revisions and cursor moves follow the same rule. A row re-sent at the same version because its open-blocker count moved counts as a dependent row. A churned user's screen also fails the scenario if any sync that started after the revoke and answered before the grant showed it rows.

## Layout

```
cmd/reactive-sut     the SUT binary
cmd/reactive-load    the load generator
cmd/reactive-compare runs side by side, as markdown
compare.sh           the before and after comparison
internal/fixture     the deterministic data set
internal/sut         app, schema, handlers, delivery seam, counting SQL driver
internal/load        clients, scenarios, accounting, convergence check, report
internal/procstat    process CPU and memory, Windows Job Object cap
internal/wire        markup and stats types both sides share
results/<label>/     env.json, one JSON per scenario, summary.json, REPORT.md
```
