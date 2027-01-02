# Background jobs (`battery/queue`)

`battery/queue` provides durable background jobs behind one `Queue` interface across three backends: `MemoryQueue` (tests/single-process), `DBQueue` (SQLite/PostgreSQL production default with `FOR UPDATE SKIP LOCKED`), and `RedisQueue` (any `RedisClient`-shaped adapter).

## Backend comparison

| Feature | `MemoryQueue` | `DBQueue` | `RedisQueue` |
| --- | --- | --- | --- |
| Durability | In-process only | SQL table | Redis lists/hashes |
| Multi-replica safe | No | Yes (`FOR UPDATE SKIP LOCKED`) | Yes (visibility timeout + reclaim) |
| Unique jobs (`UniqueKey`) | Yes | Yes (partial unique index) | No (`ErrUniqueUnsupported`) |
| Ordered jobs (`SequenceKey`) | No (`ErrSequenceUnsupported`) | Yes | No (`ErrSequenceUnsupported`) |
| Age limit (`MaxAge`) | Yes | Yes (failed attempts and expired leases) | Yes (checked in `Nack`) |
| Handler retry errors (`Permanent`, `RetryAfter`) | Yes | Yes | No worker loop |
| Retry schedule and jitter | No (retries at once) | Yes | No |
| `Browsable` | Yes (dead-letter only) | Yes | Yes (dead-letter only) |
| `Replayable` | Yes | Yes | Yes |
| `ReplayReporter` | Yes | Yes | Yes |
| Scheduler integration | Yes | Yes | Yes |

Pick `MemoryQueue` for tests and quick prototypes, `DBQueue` for most production apps (zero extra infrastructure), and `RedisQueue` when you already run Redis and want high-throughput external dispatch.

## Quickstart (`DBQueue`)

```go
import "github.com/DonaldMurillo/gofastr/battery/queue"

q, err := queue.NewDBQueue(db, queue.WithWorkers(4))
if err != nil {
	return err
}

q.RegisterHandler("send_welcome", func(ctx context.Context, job queue.Job) error {
	var payload struct{ UserID string }
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return queue.Permanent(err) // dead-letter immediately, do not retry
	}
	return sendWelcomeEmail(ctx, payload.UserID)
})

app.AddQueue(q) // starts workers on App.Start, drains cleanly on Shutdown
```

Enqueue a job from any handler or hook:

```go
err := q.Enqueue(ctx, queue.Job{
	Type:       "send_welcome",
	Payload:    rawJSON,
	UniqueKey:   "welcome:" + userID, // deduplicate while live
	MaxAttempts: 5,
	UserID:      userID, // App.EraseUserData reaches this job
})
```

`queue.Job` fields you set: `Type`, `Payload`, `Priority`, `Lane`, `MaxAttempts`, `ScheduledAt`, `UniqueKey`, `MaxAge`, `SequenceKey`, and `UserID`. The queue sets the rest: `ID`, `Attempts`, `CreatedAt`, `ClaimToken` (the claim `Dequeue` made; a fenced backend ignores an Ack or Nack of a stale claim), `OccurrenceID` (the durable scheduler's per-tick ID), and the browse fields `Status`, `UpdatedAt`, `LastError`.

## Lanes and leases (`DBQueue`)

`Priority` only orders pending jobs when a worker frees up. It cannot preempt a running handler, so a bulk backfill can take every worker. Reserve workers for a lane:

```go
q, err := queue.NewDBQueue(db,
	queue.WithWorkers(4),              // shared pool, claims any lane
	queue.WithDBLaneWorkers("high", 2), // claims only Job.Lane == "high"
)
```

`queue.WithLaneWorkers` does the same for `MemoryQueue`. `RedisQueue` has no worker loop: run one instance per lane with its own `queueName`.

Jobs live in the `queue_jobs` table (`queue.WithTable` renames it). `Dequeue` sets `status='claimed'` and stamps `claimed_at`. A claimed row whose `claimed_at` is older than the lease (default 5 minutes, `queue.WithLeaseTimeout`, or `DBQueue.SetLeaseTimeout` after construction) can be claimed again while it has attempts left. On the final attempt an expired lease is moved to `failed` instead, so `ReplayJob` can rescue it. The lease must be longer than `queue.WithDBHandlerTimeout`: `NewDBQueue` refuses a shorter one, and `SetLeaseTimeout` logs and keeps the old lease.

On SQLite, new claims wait while a settle (`Ack`, `Nack`, or release) on the same database in the same process is in flight or retrying on `SQLITE_BUSY`, so heavy claiming cannot starve finished jobs past the 10-second settle timeout and cause them to run a second time. This coordination applies within one process only; separate processes sharing a SQLite database file still contend for its write lock.

## Retries, permanent errors, and dead-letter replay

- Return a normal error to retry, up to `Job.MaxAttempts` (3 when zero), then the job moves to the dead-letter `failed` state. A `DBQueue` retries at once by default. Add a delay with `queue.WithBackoff(base, max)` (`base*2^(attempts-1)`, capped at `max`) or `queue.WithRetrySchedule(steps...)` (one or the other), and spread it with `queue.WithRetryJitter(fraction)`.
- A panic records its Go type in the job error. The separate panic diagnostic includes the panic value and stack. Keep sensitive data out of panic values and returned errors.
- Wrap non-retryable failures (bad payload, deleted target) in `queue.Permanent(err)` (matching `queue.ErrPermanent`) to dead-letter immediately.
- Return `queue.RetryAfter(delay, err)` to respect upstream rate-limit `Retry-After` headers.
- Set `MaxAge` to stop retrying old jobs: a failed job whose next attempt would fall past `CreatedAt + MaxAge` goes to dead-letter. It does not stop a first attempt, so a job that waited longer than `MaxAge` still runs once; check `job.CreatedAt` in the handler to skip it.
  The database queue checks expired leases and claims retries using the same
  cutoff. A lease that expires during a dequeue waits for the next age check.
- Set `SequenceKey` (on `DBQueue`) to serialize jobs sharing a key (for example per-customer billing updates) while other keys run in parallel.
- Replay dead-letter jobs via `Replayable` / `ReplayReporter` (`ReplayJob(ctx, jobID)`), which `battery/admin` exposes on its Jobs page. Concurrent `ReplayJob` calls for the same dead-letter job re-enqueue it at most once and report `true` to one caller, on `MemoryQueue`, `DBQueue` and `RedisQueue`; a `RedisQueue` whose client lacks [`ScriptRunner`](#optional-scriptrunner) can, after a fault, list a queued job again or run it twice. Replaying a job whose `UniqueKey` is already held by a live job returns `queue.ErrDuplicateJob`.

## Inspecting jobs (`Browsable`)

All three backends implement `queue.Browsable` (call the methods directly on a concrete `*DBQueue`, or assert when holding a `queue.Queue` interface):

```go
var qIface queue.Queue = q
if b, ok := qIface.(queue.Browsable); ok {
	jobs, _ := b.ListJobs(ctx, "failed", 50, 0)
	stats, _ := b.Stats(ctx)
	fmt.Println("failed:", stats["failed"])
}
```

## Scheduler

`queue.NewScheduler(q)` enqueues recurring jobs on intervals (`Every`) or standard 5-field cron specs (`Cron(spec)`). Both return a `queue.ScheduleBuilder`; chain `Job(type, payload)`, then `Lane`, `Priority`, `MaxAttempts` or `UserID`, and finish with `Register()` (first run after now) or `RegisterAt(base)`. `queue.NewInMemoryScheduler(queues...)` is the same constructor under a clearer name, and `queue.NewSchedulerWithLogger(q, logger)` sets the logger. Each `ScheduledJob` reports its next fire time in `NextRun`.

```go
s := queue.NewScheduler(q)
if err := s.Cron("0 3 * * *").Job("nightly_report", nil).Lane("bulk").Register(); err != nil {
	return err
}
```

Hand the scheduler to the app, which runs it until `Shutdown`:

<!-- gofastr:compile
import "database/sql"
import "github.com/DonaldMurillo/gofastr/battery/queue"
import "github.com/DonaldMurillo/gofastr/framework"
var db *sql.DB
var app = framework.NewApp(framework.WithDB(db))
var q, _ = queue.NewDBQueue(db)
var s = queue.NewScheduler(q)
-->
```go
app.AddQueue(q) // the workers
app.AddQueue(s) // the schedule
```

`AddQueue` runs `Start` on its own goroutine when the value has a `StartBlocks() bool` method that returns true, as `queue.Scheduler` does. A `DurableScheduler` is started from a hook, because its `Start` returns an error:

<!-- gofastr:compile
import "context"
import "github.com/DonaldMurillo/gofastr/battery/queue"
import "github.com/DonaldMurillo/gofastr/framework"
var app *framework.App
var durable *queue.DurableScheduler
-->
```go
app.OnStart(func(ctx context.Context) error {
	go func() { _ = durable.Start(ctx) }()
	return nil
})
```

The scheduler reuses GoFastr's cron parser (`cron.Parse`) with vixie-cron DST semantics. For restart continuity and cross-replica occurrence deduplication, use `queue.NewDurableScheduler(q, cfg)`: its `Every(id, interval)` and `Cron(id, spec)` return a `queue.DurableScheduleBuilder` with the same chain, and each fired job carries a stable `OccurrenceID` (see [Cron](cron.md)).

The in-memory scheduler copies the payload at registration and again for each queue on each run, so changing the caller's buffer or a dispatched job's payload changes no other job.

## Redis backend and optional interfaces

`queue.NewRedisQueue(client, queueName)` accepts a queue name string and any client implementing `queue.RedisClient` (no hardcoded Redis driver dependency). Adapters **must** translate their driver's empty-list sentinel (such as `redis.Nil`) to `queue.ErrRedisEmpty` so worker loops distinguish an empty queue from a backend outage.

`RedisQueue` keeps a visibility timeout per in-flight job (30 seconds; `SetVisibilityTimeout` changes it). Call `RedisQueue.Reclaim(ctx)` on a ticker to re-deliver jobs whose worker died before Ack or Nack. Ack and Nack check `Job.ClaimToken` against the current claim, so a worker that outlived its timeout cannot delete or re-enqueue the newer claimant's job; `StaleClaimCount()` reports how many such late completions were refused.

`MemoryQueue` times out each handler after 30 seconds. Pass `queue.WithHandlerTimeout(d)` to `NewMemoryQueue` for longer jobs (`queue.WithDBHandlerTimeout` is the `DBQueue` option):

```go
q := queue.NewMemoryQueue(4, queue.WithHandlerTimeout(5*time.Minute))
```

### Optional: `ListLengther`

Implement `LLen(ctx, key)` on your Redis adapter so `Browsable.Stats` can report the dead-letter count, and `/metrics` the waiting jobs, in `O(1)`. Without it `Stats` returns an error and `/metrics` leaves both numbers out.

### Optional: `ScriptRunner`

Implement `queue.PopRecorder.RPopHSet` to record a pop atomically,
`queue.CompareAndDeleter.HDelIfEqual` / `queue.CompareAndMover.MoveIfEqual` for
atomic claim release/requeue, and `queue.ScriptRunner.Eval` to support atomic
moves during recovery, atomic dead-letter replay, and user-data erasure
(`App.EraseUserData` fails on `RedisQueue` without `ScriptRunner`). Use
hash-tagged queue keys like `{myapp}:jobs` on Redis Cluster.

`Eval` passes the script to the driver. Where `rdb` is a go-redis client, it
is one line:

```go
func (c client) Eval(ctx context.Context, script string, keys []string, args ...any) (any, error) {
	return c.rdb.Eval(ctx, script, keys, args...).Result()
}
```

A dead-letter replay is one atomic move with `ScriptRunner`. Without it,
`ReplayJob` writes a record to the list `<queue>:replaying`, takes the job off
the dead-letter list, then queues it. The caller whose `LRem` removed the entry
is the only one that queues the job, so your adapter must return `LRem`'s
count. When a process dies between those steps, `Reclaim` puts the job back on
the dead-letter list after the visibility timeout. It does the same when the
driver resends an `LRem` whose reply was lost, as go-redis does by default:
`ReplayJob` returned `false` then. If you empty the dead-letter list by hand,
delete `<queue>:replaying` too, or `Reclaim` lists those jobs again.

Those steps are separate commands, so two limits remain without scripts:

- The dead-letter list can show a job that was already queued, or show one job
  twice: after a process died, a replay was cancelled, a Redis command failed,
  the driver resent a push, or a replay or a `Reclaim` stalled for longer than
  the visibility timeout. Check a job before you replay it.
- A replay that stalls that long just before it queues the job can queue it
  after another replay already did, so the job runs twice. So can a driver that
  resends the `LPush`.

An adapter with `ScriptRunner` has neither limit, once `<queue>:replaying`
holds no records from an adapter without it. Without one, a longer
`SetVisibilityTimeout` leaves more room for a stall.

A driver that resends an `Eval` whose reply was lost, as go-redis does by
default, runs the script a second time and it finds nothing left to move:
`ReplayJob` then returns `false` for a job it did queue, once.

## Enqueue with a write

`DBQueue.EnqueueTx` inserts the job in your transaction, so the job exists exactly
when the change it is about does. The queue must use the same database as the app.

```go
err := app.InTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
    if _, err := orders.UpdateOne(ctx, id, map[string]any{"status": "paid"}); err != nil {
        return err
    }
    return q.EnqueueTx(ctx, tx, queue.Job{Type: "receipt", Payload: payload})
})
```

## Sentinel errors

```go
queue.ErrQueueClosed         // Enqueue or Dequeue on a closed MemoryQueue
queue.ErrDuplicateJob        // Live job already holds UniqueKey
queue.ErrUniqueUnsupported   // UniqueKey on RedisQueue
queue.ErrSequenceUnsupported // SequenceKey on MemoryQueue or RedisQueue
queue.ErrPermanent           // Dead-letter immediately, no retry
queue.ErrRedisEmpty          // Empty Redis list (adapters map driver nil here)
```

A declared [deploy shape](deploy.md#deploy-shape-check-the-setup-against-the-host) judges the queues the app holds: a `queue.Scheduler` given to `AddQueue` is refused on more than 1 replica (use `NewDurableScheduler`) and warned on a host that scales to zero; a `MemoryQueue` is refused on a host that scales to zero and warned on more than 1 replica. A `MemoryQueue` started by hand in `OnStart` is checked after `app.AddDeployShapeChecker(q)`; the admin battery asks its queues itself.

## Common mistakes

- **Using `MemoryQueue` in a multi-replica deployment:** jobs vanish on restart and cannot be shared across replicas. Switch to `DBQueue`.
- **Retrying malformed payloads forever:** wrap unmarshal or domain-invalid errors with `queue.Permanent(err)` so they go straight to dead-letter.
- **Forgetting to map `redis.Nil` to `queue.ErrRedisEmpty` in a custom Redis adapter:** the worker loop will treat every empty poll as a transport error.
- **Relying on `UniqueKey` to deduplicate a schedule across replicas:** it refuses a second job only while the first is live, so a replica that ticks after the first job finished queues it again. Use `queue.NewDurableScheduler`, which queues each occurrence once.
- **Holding open database transactions across `q.Enqueue` with a separate connection:** pass the transaction to `q.EnqueueTx` instead, or enqueue after commit. On SQLite the separate connection waits for the write lock your transaction holds.
