# Cron / scheduled jobs

`framework.Scheduler` is a lightweight in-process cron runner for periodic maintenance, digests, and polling.

- **Cron decides *when*; `battery/queue` decides *how reliably*.** Plain `queue.Scheduler.Cron(spec)` keeps its schedule watermarks in memory even when backed by `DBQueue`. For durable retries, restart continuity, and cross-replica occurrence deduplication, use `queue.DurableScheduler.Cron(id, spec)` backed by `DBQueue`.
- **Single vs. multi-replica:** by default every replica running an in-process scheduler fires every tick. On multiple replicas, install leader election (`Scheduler.WithLeaderElection(cron.NewPostgresAdvisoryLease(db, key))`), run a single `GOFASTR_ROLE=worker` replica, or use `queue.DurableScheduler.Cron(id, spec)`.

## Quickstart

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/framework"
import "log"
import "context"
import "database/sql"
var db *sql.DB
var ctx = context.Background()
-->
```go
sched := framework.NewScheduler()
sched.OnError = func(name string, err error) {
	log.Printf("cron %s failed: %v", name, err)
}

if err := sched.Register(framework.CronJob{
	Name: "purge_old_sessions",
	Spec: "@daily",
	Run: func(ctx context.Context) error {
		_, err := db.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at < NOW()")
		return err
	},
}); err != nil {
	log.Fatal(err)
}

sched.Start(ctx)
defer sched.Stop()
```

Wire lifecycle management automatically with `app.AddCron(sched)` — `App.Start` starts the scheduler and `App.Shutdown` stops it cleanly via `StopContext` bounded by the shutdown drain deadline.

## Spec syntax and shortcuts

Standard 5-field cron (`minute hour day-of-month month day-of-week`, supporting `*`, `a-b`, `a,b,c`, `*/N`, `a-b/N`, `a/N`) plus shortcuts: `@hourly`, `@daily`, `@midnight`, `@weekly`, `@monthly`, `@yearly`, `@annually`.

## Behavior, DST, and leader election

- `Schedule.Next` follows time zone transitions even when a clock change
  takes the local date back to the previous day.
- **Minute resolution & per-job goroutines:** wakes on minute boundaries and runs each job in its own goroutine without overlap protection (guard long jobs with a mutex or DB lock if overlap is unsafe).
- **Vixie-cron DST & late ticks:** fixed-time specs (like `"30 1 * * *"`) fire once per wall-clock day across DST shifts and catch up missed minutes up to 2 hours; wildcard/step specs (`"*/15 * * * *"`) evaluate at the current minute only.
- **Postgres leader election:** `cron.NewPostgresAdvisoryLease(db, key)` combines an advisory lock with a `gofastr_cron_ticks` minute-claim row so each tick fires **at most once** across replicas without holding the lock while long jobs run. Pick a fixed `key` distinct from migration locks and keep replicas in the same timezone.
- **Deploy shape check:** `Scheduler.HasLeaderElection()` reports whether a lease is installed. When the app declares more than one replica (`GOFASTR_REPLICAS`, see [deploy](deploy.md)), the boot refuses a scheduler added with `App.AddCron` that has none.
- **Tracing & error handling:** with an OpenTelemetry `TracerProvider` installed, each run starts a `cron <name>` trace. A job's returned error is forwarded to `Scheduler.OnError` if set, otherwise logged to `slog.Default()`. Recovered panics in jobs, gates, and `LeaderElection` callbacks are scrubbed through `textsafe.Recovered` before reaching `OnError` or `slog.Default()`.

`Scheduler.Jobs()` lists the registered jobs with their next run. `Scheduler.RunJob(ctx, name)` runs one now, without asking its schedule, gate or leader election, and returns its error. The error goes to `OnError` too, as on a scheduled run. After a panic, `OnError` gets the report and the returned error names only the type of the value. Under `gofastr dev`, an agent does the same with [`dev_cron`](dev-livereload.md#dev-loop-and-agents).

## Common mistakes

- **Running `framework.Scheduler` on multiple replicas without leader election:** runs every job N times. Use `WithLeaderElection`, a single `GOFASTR_ROLE=worker`, or `queue.DurableScheduler.Cron(id, spec)`.
- **Scheduling a slow job every minute without an overlap guard:** a 2-minute job on `* * * * *` runs concurrently with itself.
- **Forgetting to set `OnError`:** errors fall back to `slog.Default()` instead of your metrics/alerting pipeline.
- **Expecting sub-minute precision or crash persistence:** `framework.Scheduler` is minute-aligned and in-memory; use `battery/queue` for durable work.
