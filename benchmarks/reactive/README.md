# Reactive load benchmark

This benchmark measures what live updates cost a GoFastr server when many people work on the same data at once. A small issue tracker (the SUT) runs as a child process under fixed limits. A separate load generator drives 100 headless clients against it through the real protocol: page load, the one `/__gofastr/sse` bus, and JSON actions. When a run ends, the generator compares what every client shows with the database.

The first recorded run is the `baseline` delivery path in [`results/baseline/`](results/baseline/REPORT.md). The same harness reruns unchanged against a new delivery path, so the two reports compare directly.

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

`go test ./benchmarks/reactive/...` runs a smoke test only: one SUT in process, three clients, about a second. It checks that a write reaches a reader of the project, never an outsider, and never a user whose membership was revoked. The timed runs never start from `go test`.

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
| `optimistic-contention` | recorded as pending: it needs optimistic client updates, which the baseline does not have |

## What it measures

From the SUT, diffed across the measured window: CPU time, peak RSS and peak commit, allocations, GC cycles and pause quantiles, database queries, execs, prepares and transactions, pushes, push bytes and bus drops. The SUT reports its own counters at `/__bench/stats`.

From the clients: mutation latency, time to visible update (write start to the fragment arriving at each reader), document and grant latencies, wire bytes in both directions, list query latency and size, failed and conflicting mutations, and whether each client converged with the database.

The generator samples its own CPU and its schedule lag and reports them apart from the server's. If it ran short of cores or left actions late, the scenario carries a warning, because the SUT then saw less load than the scenario asks for. It also samples the whole host's CPU and reports what other processes used during each window. When that passes a quarter of the cores, the scenario carries a warning too: the SUT shared the machine, and its latencies are worse than a quiet host would give.

A scenario fails if any of these happen: a reader at full speed misses a row, a row reaches a user after the revocation, a fragment arrives twice or on the wrong screen, a mutation fails or conflicts, a list returns a row outside the caller's scope, or a client at full speed does not match the database after the drain. Slow clients that fall behind, rows missed during a reconnect, and lost cursor positions are warnings, and each one is counted in the report.

## Layout

```
cmd/reactive-sut     the SUT binary
cmd/reactive-load    the load generator
internal/fixture     the deterministic data set
internal/sut         app, schema, handlers, delivery seam, counting SQL driver
internal/load        clients, scenarios, accounting, convergence check, report
internal/procstat    process CPU and memory, Windows Job Object cap
internal/wire        markup and stats types both sides share
results/<label>/     env.json, one JSON per scenario, summary.json, REPORT.md
```
