package queue

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

const legacyTimeLayout = "2006-01-02 15:04:05.999999999-07:00"

func openDBQueue(t *testing.T, workers int) (*sql.DB, *DBQueue) {
	t.Helper()
	return openDBQueueOpts(t, WithWorkers(workers))
}

func openBusyQueueDB(t *testing.T) *sql.DB { t.Helper(); return openQueueFileDB(t, "busy.db", 1, 4) }

func countJobs(t *testing.T, db *sql.DB, table string) int {
	t.Helper()
	var n int
	must(t, db.QueryRow("SELECT COUNT(*) FROM "+table).Scan(&n))
	return n
}

func jobStatus(t *testing.T, db *sql.DB, table, id string) string {
	t.Helper()
	var s string
	must(t, db.QueryRow("SELECT status FROM "+table+" WHERE id = $1", id).Scan(&s))
	return s
}

func onlyJob(t *testing.T, q *DBQueue, status string) Job {
	t.Helper()
	jobs := mustVal(q.ListJobs(context.Background(), status, 10, 0))(t)
	wantEq(t, len(jobs), 1, "ListJobs("+status+")")
	return jobs[0]
}

func jobIDs(jobs []Job) []string {
	out := make([]string, len(jobs))
	for i, j := range jobs {
		out[i] = j.ID
	}
	return out
}

func fmtID(i int) string        { return "j" + strconv.Itoa(i) }
func nilIntMap() map[string]int { return nil }
func nilIntSlice() []int        { return nil }

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}
func (b *syncBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.buf.String() }

func waitForLog(t *testing.T, buf *syncBuffer, want string) {
	t.Helper()
	waitFor(t, func() bool { return strings.Contains(buf.String(), want) }, 10*time.Second, "no "+want+" log line")
}

// --- Core DBQueue operations ---

func TestDBQueue_EnqueueDequeueRoundTrip(t *testing.T) {
	_, q := openDBQueue(t, 0)
	ctx := context.Background()
	must(t, q.Enqueue(ctx, Job{Type: "send-email", Payload: json.RawMessage(`{"to":"a@b.com"}`)}))
	job := mustVal(q.Dequeue(ctx))(t)
	wantEq(t, job.Type, "send-email")
	wantEq(t, string(job.Payload), `{"to":"a@b.com"}`)
	wantEq(t, job.Attempts, 1)
}

func TestDBQueue_EnqueueRejectsNegativeMaxAgeBeforeClockRead(t *testing.T) {
	const want = "queue: Job.MaxAge must not be negative"
	var q DBQueue
	var tx *sql.Tx
	for _, tc := range []struct {
		name    string
		enqueue func(context.Context, Job) error
	}{
		{"direct", q.Enqueue},
		{"durable_scheduler", func(ctx context.Context, job Job) error { return q.enqueueWith(ctx, tx, job) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.enqueue(t.Context(), Job{Type: "send-email", MaxAge: -time.Second})
			wantTrue(t, errors.Is(err, errNegativeMaxAge) && err.Error() == want, "got %v", err)
		})
	}
}

func TestDBQueue_DequeueEmpty(t *testing.T) {
	_, q := openDBQueue(t, 0)
	ctx := context.Background()
	must(t, q.Enqueue(ctx, Job{Type: "x"}))
	_ = mustVal(q.Dequeue(ctx))(t)
	wantErrIs(t, err2(q.Dequeue(ctx)), ErrNoJob)
}

func TestDBQueue_DequeueTypeFilter(t *testing.T) {
	_, q := openDBQueue(t, 0)
	ctx := context.Background()
	for _, typ := range []string{"alpha", "beta", "gamma"} {
		must(t, q.Enqueue(ctx, Job{Type: typ}))
	}
	wantEq(t, mustVal(q.Dequeue(ctx, "beta"))(t).Type, "beta")
}

func TestDBQueue_PriorityOrdering(t *testing.T) {
	_, q := openDBQueue(t, 0)
	ctx, now := context.Background(), time.Now().UTC()
	must(t, q.Enqueue(ctx, Job{ID: "first", Type: "x", CreatedAt: now.Add(-2 * time.Second)}))
	must(t, q.Enqueue(ctx, Job{ID: "second", Type: "x", CreatedAt: now.Add(-time.Second)}))
	must(t, q.Enqueue(ctx, Job{ID: "boost", Type: "x", Priority: 10, CreatedAt: now}))
	got := []string{mustVal(q.Dequeue(ctx))(t).ID, mustVal(q.Dequeue(ctx))(t).ID, mustVal(q.Dequeue(ctx))(t).ID}
	wantTrue(t, slices.Equal(got, []string{"boost", "first", "second"}), "got %v", got)
}

func TestDBQueue_ScheduledFutureNotEligible(t *testing.T) {
	_, q := openDBQueue(t, 0)
	ctx := context.Background()
	must(t, q.Enqueue(ctx, Job{Type: "later", ScheduledAt: time.Now().Add(10 * time.Minute)}))
	wantErrIs(t, err2(q.Dequeue(ctx)), ErrNoJob)
}

func TestDBQueue_AckRemovesRow(t *testing.T) {
	db, q := openDBQueue(t, 0)
	ctx := context.Background()
	must(t, q.Enqueue(ctx, Job{Type: "x"}))
	must(t, q.Ack(ctx, mustVal(q.Dequeue(ctx))(t)))
	wantEq(t, countJobs(t, db, "queue_jobs"), 0)
}

func TestDBQueue_NackRequeuesWhenRetriesLeft(t *testing.T) {
	_, q := openDBQueue(t, 0)
	ctx := context.Background()
	must(t, q.Enqueue(ctx, Job{Type: "x", MaxAttempts: 3}))
	job1 := mustVal(q.Dequeue(ctx))(t)
	must(t, q.Nack(ctx, job1))
	job2 := mustVal(q.Dequeue(ctx))(t)
	wantEq(t, job2.ID, job1.ID)
	wantEq(t, job2.Attempts, 2)
}

func TestDBQueue_NackMovesToFailedAtMaxAttempts(t *testing.T) {
	db, q := openDBQueue(t, 0)
	ctx := context.Background()
	must(t, q.Enqueue(ctx, Job{Type: "x", MaxAttempts: 1}))
	job := mustVal(q.Dequeue(ctx))(t)
	must(t, q.Nack(ctx, job))
	wantEq(t, jobStatus(t, db, "queue_jobs", job.ID), "failed")
	wantErrIs(t, err2(q.Dequeue(ctx)), ErrNoJob)
}

func TestDBQueue_WorkerLoopProcessesJobs(t *testing.T) {
	db, q := openDBQueue(t, 2)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var done atomic.Int32
	q.RegisterHandler("ping", func(context.Context, Job) error { done.Add(1); return nil })
	q.Start(ctx)
	for range 5 {
		must(t, q.Enqueue(ctx, Job{Type: "ping"}))
	}
	waitFor(t, func() bool { return done.Load() >= 5 }, 5*time.Second, "5 jobs")
	_ = q.Close()
	wantEq(t, done.Load(), int32(5))
	wantEq(t, countJobs(t, db, "queue_jobs"), 0)
}

func TestDBQueue_WorkerRetriesOnHandlerError(t *testing.T) {
	db, q := openDBQueue(t, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var calls atomic.Int32
	q.RegisterHandler("flaky", func(context.Context, Job) error { calls.Add(1); return errors.New("transient") })
	q.Start(ctx)
	must(t, q.Enqueue(ctx, Job{Type: "flaky", MaxAttempts: 3}))
	waitFor(t, func() bool { return calls.Load() >= 3 }, 5*time.Second, "3 attempts")
	_ = q.Close()
	wantEq(t, calls.Load(), int32(3))
	var status string
	must(t, db.QueryRow("SELECT status FROM queue_jobs LIMIT 1").Scan(&status))
	wantEq(t, status, "failed")
}

func TestDBQueue_CloseIdempotent(t *testing.T) {
	_, q := openDBQueue(t, 1)
	q.Start(context.Background())
	must(t, q.Close())
	must(t, q.Close())
}

// --- Busy retry & SQLite/PG stress ---

func holdBusyLock(t *testing.T, db *sql.DB, hold time.Duration, touchRow bool) <-chan error {
	t.Helper()
	ctx := context.Background()
	blocker := mustVal(db.Conn(ctx))(t)
	t.Cleanup(func() { _ = blocker.Close() })
	_ = mustVal(blocker.ExecContext(ctx, "BEGIN IMMEDIATE"))(t)
	if touchRow {
		_ = mustVal(blocker.ExecContext(ctx, "UPDATE queue_jobs SET updated_at = updated_at"))(t)
	}
	unlocked := make(chan error, 1)
	time.AfterFunc(hold, func() {
		_, err := blocker.ExecContext(ctx, "ROLLBACK")
		unlocked <- err
	})
	return unlocked
}

func TestNackRetriesSQLiteBusy(t *testing.T) {
	db, ctx := openBusyQueueDB(t), context.Background()
	q := mustVal(NewDBQueue(db))(t)
	must(t, q.Enqueue(ctx, Job{Type: "t", Payload: []byte("{}")}))
	claimed := mustVal(q.Dequeue(ctx))(t)
	unlocked := holdBusyLock(t, db, 50*time.Millisecond, true)
	must(t, q.Nack(ctx, claimed))
	must(t, <-unlocked)
	wantEq(t, jobStatus(t, db, "queue_jobs", claimed.ID), "pending")
}

func TestAckRetriesSQLiteBusy(t *testing.T) {
	db, ctx := openBusyQueueDB(t), context.Background()
	q := mustVal(NewDBQueue(db))(t)
	must(t, q.Enqueue(ctx, Job{Type: "t", Payload: []byte("{}")}))
	claimed := mustVal(q.Dequeue(ctx))(t)
	unlocked := holdBusyLock(t, db, 50*time.Millisecond, true)
	must(t, q.Ack(ctx, claimed))
	must(t, <-unlocked)
	wantEq(t, countJobs(t, db, "queue_jobs"), 0)
}

func TestSQLiteDequeueWaitsWhileSettleRetries(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		settle     func(*DBQueue, context.Context, Job) error
	}{
		{"ack", "done", (*DBQueue).Ack},
		{"nack", "pending", (*DBQueue).Nack},
		{"release", "pending", (*DBQueue).release},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dsn := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "gate.db")) + "?_busy_timeout=5&_journal_mode=WAL&_synchronous=NORMAL"
			db1 := mustVal(sql.Open("sqlite3", dsn))(t)
			db1.SetMaxOpenConns(4)
			t.Cleanup(func() { _ = db1.Close() })
			db2 := mustVal(sql.Open("sqlite3", dsn))(t)
			db2.SetMaxOpenConns(4)
			t.Cleanup(func() { _ = db2.Close() })

			ctx := context.Background()
			q1 := mustVal(NewDBQueue(db1, WithDoneRetention(time.Hour), WithBackoff(time.Hour, time.Hour)))(t)
			q2 := mustVal(NewDBQueue(db2, WithDoneRetention(time.Hour)))(t)
			must(t, q1.Enqueue(ctx, Job{ID: "j1", Type: "t"}))
			must(t, q1.Enqueue(ctx, Job{ID: "j2", Type: "t"}))
			j1 := mustVal(q1.Dequeue(ctx))(t)

			unlocked := holdBusyLock(t, db1, 150*time.Millisecond, false)
			settleErr := make(chan error, 1)
			go func() { settleErr <- tc.settle(q1, ctx, j1) }()
			time.Sleep(25 * time.Millisecond)

			cctx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
			_, cerr := q2.Dequeue(cctx)
			cancel()
			if !errors.Is(cerr, context.DeadlineExceeded) {
				t.Fatalf("cancelled Dequeue during %s = %v, want context.DeadlineExceeded", tc.name, cerr)
			}

			j2, err := q2.Dequeue(ctx)
			must(t, <-unlocked)
			must(t, <-settleErr)
			must(t, err)
			wantEq(t, j2.ID, "j2")
			wantEq(t, jobStatus(t, db1, "queue_jobs", "j1"), tc.want)
		})
	}
}

func TestOtherSettlesRetrySQLiteBusy(t *testing.T) {
	for _, tc := range []struct {
		arm, want string
		settle    func(*DBQueue, context.Context, Job) error
	}{
		{"retained", "done", func(q *DBQueue, ctx context.Context, j Job) error { return q.Ack(ctx, j) }},
		{"dead", "failed", func(q *DBQueue, ctx context.Context, j Job) error { return q.Nack(ctx, j) }},
		{"release", "pending", func(q *DBQueue, ctx context.Context, j Job) error { return q.release(ctx, j) }},
	} {
		t.Run(tc.arm, func(t *testing.T) {
			db, ctx := openBusyQueueDB(t), context.Background()
			q := mustVal(NewDBQueue(db, WithDoneRetention(time.Hour)))(t)
			must(t, q.Enqueue(ctx, Job{Type: "t", MaxAttempts: 1}))
			claim := mustVal(q.Dequeue(ctx))(t)
			unlocked := holdBusyLock(t, db, 75*time.Millisecond, false)
			err := tc.settle(q, ctx, claim)
			must(t, <-unlocked)
			must(t, err)
			wantEq(t, jobStatus(t, db, "queue_jobs", claim.ID), tc.want)
		})
	}
}

func runWorkerSettleBusyArm(t *testing.T, want string, maxAttempts int, fail, gate, shutdown bool) {
	const busyHold = 3 * time.Second
	db, settles := openBusyQueueDB(t), &settleFailureLog{}
	q := mustVal(NewDBQueue(db, WithWorkers(0), WithDoneRetention(time.Hour),
		WithLeaseTimeout(time.Hour), WithBackoff(time.Hour, time.Hour), WithDBLogger(slog.New(settles))))(t)
	var closed atomic.Bool
	q.SetGate(func(string) bool { return !closed.Load() })
	q.RegisterHandler("t", func(context.Context, Job) error {
		if fail {
			return errors.New("flake")
		}
		return nil
	})
	must(t, q.Enqueue(context.Background(), Job{ID: "j", Type: "t", MaxAttempts: maxAttempts}))
	blocker := mustVal(db.Conn(context.Background()))(t)
	defer blocker.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var unlockedAt atomic.Int64
	var claims atomic.Int32
	q.afterClaim = func(Job) {
		if claims.Add(1) > 1 {
			return
		}
		if _, err := blocker.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
			t.Errorf("lock: %v", err)
			return
		}
		time.AfterFunc(busyHold, func() {
			if _, err := blocker.ExecContext(context.Background(), "ROLLBACK"); err != nil {
				t.Errorf("unlock: %v", err)
			}
			unlockedAt.Store(time.Now().UnixNano())
		})
		if gate {
			closed.Store(true)
		}
		if shutdown {
			cancel()
		}
	}
	loopDone := make(chan struct{})
	go func() { defer close(loopDone); q.workerLoop(ctx, "") }()
	waitFor(t, func() bool {
		return claims.Load() > 0 && jobStatus(t, db, "queue_jobs", "j") == want
	}, busyHold+3*time.Second, "worker settle "+want)
	cancel()
	<-loopDone
	wantTrue(t, unlockedAt.Load() != 0, "settled before lock dropped")
	wantEq(t, len(settles.list()), 0, "settle failures")
}

func TestWorkerSettleOutlastsBusyLock(t *testing.T) {
	for _, arm := range []struct {
		name, want       string
		maxAttempts      int
		fail, gate, shut bool
	}{
		{"ack", "done", 3, false, false, false},
		{"nack", "pending", 3, true, false, false},
		{"dead", "failed", 1, true, false, false},
		{"gate", "pending", 3, false, true, false},
		{"shutdown", "pending", 3, false, false, true},
	} {
		t.Run(arm.name, func(t *testing.T) {
			t.Parallel()
			runWorkerSettleBusyArm(t, arm.want, arm.maxAttempts, arm.fail, arm.gate, arm.shut)
		})
	}
}

const (
	stressDeadline = 60 * time.Second
	stressLease    = 2 * time.Minute
)

func TestSQLiteFileStressDrainsClean(t *testing.T) {
	dsn := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "stress.db")) + "?_busy_timeout=5&_journal_mode=WAL&_synchronous=NORMAL"
	db := mustVal(sql.Open("sqlite3", dsn))(t)
	db.SetMaxOpenConns(16)
	t.Cleanup(func() { _ = db.Close() })
	assertStressDrainsClean(t, db)
}

func TestPGStressDrainsClean(t *testing.T) {
	db := pgtest.DB(t)
	db.SetMaxOpenConns(16)
	assertStressDrainsClean(t, db)
}

func assertStressDrainsClean(t *testing.T, db *sql.DB) {
	const jobs = stressJobs
	var nacked atomic.Int64
	settles := &settleFailureLog{}
	mkQ := func() *DBQueue {
		q := mustVal(NewDBQueue(db, WithWorkers(6), WithDoneRetention(time.Hour),
			WithLeaseTimeout(stressLease), WithDBLogger(slog.New(settles))))(t)
		q.RegisterHandler("ok", func(context.Context, Job) error { return nil })
		q.RegisterHandler("boom", func(context.Context, Job) error { nacked.Add(1); return errors.New("flake") })
		return q
	}
	queues := []*DBQueue{mkQ(), mkQ()}
	for _, q := range queues {
		for i := range jobs / 2 {
			typ := "ok"
			if i%2 == 0 {
				typ = "boom"
			}
			must(t, q.Enqueue(context.Background(), Job{Type: typ, Payload: []byte("{}"), MaxAttempts: 3}))
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), stressDeadline+5*time.Second)
	defer cancel()
	for _, q := range queues {
		q.Start(ctx)
		defer q.Close()
	}
	count := func(status string) int {
		var n int
		must(t, db.QueryRowContext(ctx, "SELECT COUNT(*) FROM queue_jobs WHERE status = $1", status).Scan(&n))
		return n
	}
	waitFor(t, func() bool {
		if failed := settles.list(); len(failed) > 0 {
			t.Fatalf("settle gave up (claimed=%d): %s", count("claimed"), strings.Join(failed, "; "))
		}
		var live int
		must(t, db.QueryRowContext(ctx, "SELECT COUNT(*) FROM queue_jobs WHERE status IN ('pending', 'claimed')").Scan(&live))
		return live == 0
	}, stressDeadline, "stress drain")
	wantTrue(t, nacked.Load() > 0, "flaky handler never ran")
	wantEq(t, count("done"), jobs/2)
	wantEq(t, count("failed"), jobs/2)
}

type settleFailureLog struct {
	mu     sync.Mutex
	failed []string
}

func (l *settleFailureLog) Enabled(context.Context, slog.Level) bool { return true }
func (l *settleFailureLog) WithAttrs([]slog.Attr) slog.Handler       { return l }
func (l *settleFailureLog) WithGroup(string) slog.Handler            { return l }
func (l *settleFailureLog) list() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.failed...)
}
func (l *settleFailureLog) Handle(_ context.Context, r slog.Record) error {
	match := slices.ContainsFunc([]string{
		"queue: ack failed", "queue: nack failed", "queue: handing back", "queue: dead-lettering a job with no handler failed",
	}, func(p string) bool { return strings.HasPrefix(r.Message, p) })
	if !match {
		return nil
	}
	line := r.Message
	r.Attrs(func(a slog.Attr) bool { line += fmt.Sprintf(" %s=%v", a.Key, a.Value); return true })
	l.mu.Lock()
	l.failed = append(l.failed, line)
	l.mu.Unlock()
	return nil
}

// --- Logging, panics, scrubbing ---

func TestClaimErrorsAreLogged(t *testing.T) {
	db, buf := sqltest.OpenMemory(t), &syncBuffer{}
	q := mustVal(NewDBQueue(db, WithWorkers(0), WithDBLogger(slog.New(slog.NewTextHandler(buf, nil)))))(t)
	q.RegisterHandler("t", func(context.Context, Job) error { return nil })
	_ = mustVal(db.Exec("ALTER TABLE " + q.qt() + " RENAME TO moved_away"))(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); q.workerLoop(ctx, "") }()
	waitForLog(t, buf, "queue: claiming jobs failed")
	time.Sleep(350 * time.Millisecond)
	_ = mustVal(db.Exec("ALTER TABLE moved_away RENAME TO " + q.qt()))(t)
	waitForLog(t, buf, "queue: claiming jobs recovered")
	cancel()
	<-done
	checkEq(t, strings.Count(buf.String(), "queue: claiming jobs failed"), 1)
}

func panicClockQueue(logger *slog.Logger, now func() time.Time) *DBQueue {
	return &DBQueue{handlers: map[string]Handler{"job": func(context.Context, Job) error { return nil }}, stop: make(chan struct{}), logger: logger, now: now}
}

func TestWorkerPanicIsLogged(t *testing.T) {
	file := mustVal(os.CreateTemp(t.TempDir(), "worker-log"))(t)
	defer file.Close()
	q := panicClockQueue(slog.New(slog.NewJSONHandler(file, nil)), func() time.Time { panic("claim\nforged\x1b\u202e") })
	wantTrue(t, !q.runWorker(t.Context(), "priority"), "reported clean shutdown")
	var rec map[string]any
	must(t, json.Unmarshal(mustVal(os.ReadFile(file.Name()))(t), &rec))
	panicText, _ := rec["panic"].(string)
	stack, _ := rec["stack"].(string)
	wantTrue(t, rec["lane"] == "priority" && strings.Contains(panicText, "claim") &&
		!strings.ContainsAny(panicText, "\n\x1b\u202e") && strings.Contains(stack, "runtime/debug.Stack"), "rec=%#v", rec)
}

func runWorkerRespawnSubtest(t *testing.T, shutdown string) {
	calls := make(chan time.Time, 16)
	q := panicClockQueue(slog.New(slog.NewTextHandler(io.Discard, nil)), func() time.Time {
		select {
		case calls <- time.Now():
		default:
		}
		panic("claim failed")
	})
	ctx, cancel := context.WithCancel(t.Context())
	done, exited := make(chan struct{}, 1), make(chan struct{})
	go func() { defer close(exited); q.superviseWorker(ctx, "", done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-exited:
		case <-time.After(time.Second):
			t.Error("worker did not stop")
		}
	})
	first, second := awaitTime(t, calls), awaitTime(t, calls)
	wantTrue(t, second.Sub(first) >= 75*time.Millisecond, "delay=%v", second.Sub(first))
	if shutdown == "cancel" {
		cancel()
	} else {
		close(q.stop)
	}
	select {
	case <-done:
	case <-time.After(75 * time.Millisecond):
		t.Fatal("shutdown waited for respawn delay")
	}
}

func awaitTime(t *testing.T, ch <-chan time.Time) time.Time {
	t.Helper()
	select {
	case when := <-ch:
		return when
	case <-time.After(time.Second):
		t.Fatal("worker did not start/respawn")
		return time.Time{}
	}
}

func TestWorkerRespawnBacksOff(t *testing.T) {
	for _, shutdown := range []string{"cancel", "stop"} {
		t.Run(shutdown, func(t *testing.T) { runWorkerRespawnSubtest(t, shutdown) })
	}
}

func assertScrubbedQueueJSONLogs(t *testing.T, raw string) {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(raw), "\n")
	wantTrue(t, len(lines) > 0 && lines[0] != "", "expected log line")
	for _, line := range lines {
		var rec map[string]any
		must(t, json.Unmarshal([]byte(line), &rec))
		for _, key := range []string{"job_id", "job_type", "err", "panic"} {
			if val, ok := rec[key].(string); ok {
				checkTrue(t, !strings.ContainsAny(val, "\r\n\x1b\u202e"), "%s=%q", key, val)
			}
		}
	}
}

func TestQueueLogsScrubErrorsAndMetadata(t *testing.T) {
	t.Parallel()
	const (
		dirtyID   = "job\n1\x1b[2J\u202e"
		dirtyType = "work\n1\x1b[2J\u202e"
		dirtyErr  = "boom\r\nforged\x1b[2J\u202e"
	)
	t.Run("dbqueue", func(t *testing.T) {
		buf := &syncBuffer{}
		q := mustVal(NewDBQueue(sqltest.OpenMemory(t), WithWorkers(1), WithDBLogger(slog.New(slog.NewJSONHandler(buf, nil)))))(t)
		var ran atomic.Int32
		q.RegisterHandler(dirtyType, func(context.Context, Job) error { ran.Add(1); return errors.New(dirtyErr) })
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		q.Start(ctx)
		t.Cleanup(func() { _ = q.Close() })
		must(t, q.Enqueue(ctx, Job{ID: dirtyID, Type: dirtyType, MaxAttempts: 1}))
		waitFor(t, func() bool { return ran.Load() >= 1 }, 5*time.Second, "db handler")
		_ = q.Close()
		assertScrubbedQueueJSONLogs(t, buf.String())
	})
	t.Run("memoryqueue", func(t *testing.T) {
		buf := &syncBuffer{}
		q := NewMemoryQueue(1, WithLogger(slog.New(slog.NewJSONHandler(buf, nil))))
		var ran atomic.Int32
		q.RegisterHandler(dirtyType, func(context.Context, Job) error { ran.Add(1); return errors.New(dirtyErr) })
		q.Start()
		must(t, q.Enqueue(context.Background(), Job{ID: dirtyID, Type: dirtyType, MaxAttempts: 1}))
		waitFor(t, func() bool { return ran.Load() >= 1 }, 5*time.Second, "memory handler")
		_ = q.Close()
		assertScrubbedQueueJSONLogs(t, buf.String())
	})
	t.Run("gateAllows", func(t *testing.T) {
		buf := &syncBuffer{}
		gateAllows(slog.New(slog.NewJSONHandler(buf, nil)), func(string) bool { panic("gate" + dirtyErr) }, dirtyType, dirtyID)
		assertScrubbedQueueJSONLogs(t, buf.String())
	})
}

// --- EnqueueTx, job history, done retention, list offsets ---

func TestEnqueueTxFollowsItsTransaction(t *testing.T) {
	forBackendQueues(t, nil, func(t *testing.T, db *sql.DB, q *DBQueue) {
		for _, tc := range []struct {
			end     func(*sql.Tx) error
			want    error
			pending int64
		}{
			{(*sql.Tx).Rollback, nil, 0},
			{(*sql.Tx).Commit, nil, 1},
			{(*sql.Tx).Commit, ErrDuplicateJob, 1},
		} {
			ctx := context.Background()
			tx := mustVal(db.BeginTx(ctx, nil))(t)
			enq := q.EnqueueTx(ctx, tx, Job{Type: "receipt", UniqueKey: "order-1"})
			must(t, tc.end(tx))
			wantErrIs(t, enq, tc.want)
			wantEq(t, int64(mustVal(q.Stats(ctx))(t)["pending"]), tc.pending)
		}
	})
}

func TestDBListJobsToleratesNullPayload(t *testing.T) {
	db, q := openDBQueue(t, 0)
	must(t, q.Enqueue(context.Background(), Job{ID: "j1", Type: "mail"}))
	_ = mustVal(db.Exec("UPDATE " + q.qt() + " SET payload = NULL"))(t)
	j := onlyJob(t, q, "pending")
	wantTrue(t, j.ID == "j1" && len(j.Payload) == 0, "got %+v", j)
}

func TestDBListJobsCarriesStatusUpdatedAndLastError(t *testing.T) {
	_, q := openDBQueue(t, 0)
	ctx, clock := context.Background(), time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	q.now = func() time.Time { return clock }
	must(t, q.Enqueue(ctx, Job{ID: "j1", Type: "mail", MaxAttempts: 1}))
	j := onlyJob(t, q, "pending")
	wantTrue(t, j.Status == "pending" && j.UpdatedAt.Equal(clock), "%+v", j)
	clock = clock.Add(time.Minute)
	job := mustVal(q.Dequeue(ctx))(t)
	j = onlyJob(t, q, "claimed")
	wantTrue(t, j.Status == "claimed" && j.UpdatedAt.Equal(clock), "%+v", j)
	clock = clock.Add(time.Minute)
	_ = mustVal(q.settleFailure(ctx, job, errors.New("smtp: 451\x1b[31m greylisted "+strings.Repeat("x", 2000))))(t)
	j = onlyJob(t, q, "failed")
	wantTrue(t, j.Status == "failed" && j.UpdatedAt.Equal(clock), "%+v", j)
	checkTrue(t, strings.HasPrefix(j.LastError, "smtp: 451") && !strings.ContainsRune(j.LastError, '\x1b'), "%q", j.LastError)
	checkTrue(t, len([]rune(j.LastError)) <= maxLastError, "len=%d", len([]rune(j.LastError)))
	must(t, q.Replay(ctx, "j1"))
	checkTrue(t, onlyJob(t, q, "pending").LastError != "", "replay dropped last error")
}

func TestDBDoneRetention(t *testing.T) {
	ctx := context.Background()
	_, plain := openDBQueue(t, 0)
	must(t, plain.Enqueue(ctx, Job{ID: "a", Type: "t"}))
	must(t, plain.Ack(ctx, mustVal(plain.Dequeue(ctx))(t)))
	wantEq(t, len(mustVal(plain.ListJobs(ctx, "", 10, 0))(t)), 0)

	_, q := openDBQueueOpts(t, WithWorkers(0), WithDoneRetention(time.Hour))
	clock := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	q.now = func() time.Time { return clock }
	must(t, q.Enqueue(ctx, Job{ID: "b", Type: "t"}))
	job := mustVal(q.Dequeue(ctx))(t)
	clock = clock.Add(time.Second)
	must(t, q.Ack(ctx, job))
	wantTrue(t, onlyJob(t, q, "done").UpdatedAt.Equal(clock), "done updated_at")
	checkEq(t, mustVal(q.Stats(ctx))(t)["done"], 1)
	wantErrIs(t, err2(q.Dequeue(ctx)), ErrNoJob)
	clock = clock.Add(2 * time.Hour)
	_, _ = q.Dequeue(ctx)
	wantEq(t, len(mustVal(q.ListJobs(ctx, "", 10, 0))(t)), 0)
}

func TestDBWorkerRecordsLastError(t *testing.T) {
	_, q := openDBQueue(t, 0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	q.RegisterHandler("mail", func(context.Context, Job) error { return errors.New("webhook: 502 from upstream") })
	must(t, q.Enqueue(ctx, Job{ID: "w1", Type: "mail", MaxAttempts: 1}))
	q.workers = 1
	q.Start(ctx)
	defer q.Close()
	waitFor(t, func() bool { jobs, _ := q.ListJobs(ctx, "failed", 1, 0); return len(jobs) == 1 }, 5*time.Second, "failed job")
	wantEq(t, onlyJob(t, q, "failed").LastError, "webhook: 502 from upstream")
}

func checkOffsets(t *testing.T, b Browsable, status string, newestFirst []string) {
	t.Helper()
	ctx := context.Background()
	for _, c := range []struct {
		limit, offset int
		want          []string
	}{
		{2, 0, newestFirst[0:2]}, {2, 2, newestFirst[2:4]}, {2, 4, newestFirst[4:]},
		{2, 9, nil}, {2, -3, newestFirst[0:2]}, {2, math.MaxInt, nil},
	} {
		ids := jobIDs(mustVal(b.ListJobs(ctx, status, c.limit, c.offset))(t))
		checkTrue(t, slices.Equal(ids, c.want), "ListJobs(%d,%d)=%v want %v", c.limit, c.offset, ids, c.want)
	}
}

func checkDBOffsets(t *testing.T, q *DBQueue) {
	t.Helper()
	now := time.Now().UTC()
	for i, id := range []string{"j1", "j2", "j3", "j4", "j5"} {
		must(t, q.Enqueue(context.Background(), Job{ID: id, Type: "x", CreatedAt: now.Add(time.Duration(i) * time.Second)}))
	}
	checkOffsets(t, q, "", []string{"j5", "j4", "j3", "j2", "j1"})
}

func TestDBListJobsOffset(t *testing.T) { _, q := openDBQueue(t, 0); checkDBOffsets(t, q) }
func TestPGListJobsOffset(t *testing.T) { checkDBOffsets(t, mustVal(NewDBQueue(pgtest.DB(t)))(t)) }

func TestMemoryListJobsOffset(t *testing.T) {
	q := newTestMemQueue(t, 1)
	var ids []string
	for range 5 {
		ids = append(ids, driveToFailure(t, q))
	}
	slices.Reverse(ids)
	checkOffsets(t, q, "failed", ids)
}

func TestRedisListJobsOffset(t *testing.T) {
	q, ctx := newTestRedis(t, newMockRedis(), "offsets"), context.Background()
	for _, id := range []string{"d1", "d2", "d3", "d4", "d5"} {
		must(t, q.Enqueue(ctx, Job{ID: id, Type: "x", MaxAttempts: 1}))
		must(t, q.Nack(ctx, mustVal(q.Dequeue(ctx))(t)))
	}
	checkOffsets(t, q, "failed", []string{"d5", "d4", "d3", "d2", "d1"})
}

func TestDBListJobsBreaksTimeTiesByID(t *testing.T) {
	_, q := openDBQueue(t, 0)
	now := time.Now().UTC()
	for _, id := range []string{"j2", "j4", "j1", "j3"} {
		must(t, q.Enqueue(context.Background(), Job{ID: id, Type: "x", CreatedAt: now}))
	}
	checkOffsets(t, q, "", []string{"j4", "j3", "j2", "j1"})
}

// --- Lease expiry, budgets, non-positive leases, fencing ---

func TestDBFinalAttemptLeaseExpiryDeadLetters(t *testing.T) {
	db, q, buf := openDBQueueWithLogger(t, 0)
	q.SetLeaseTimeout(time.Minute)
	now, ctx := time.Now(), context.Background()
	q.now = func() time.Time { return now }
	must(t, q.Enqueue(ctx, Job{ID: "critical", Type: "x", MaxAttempts: 1}))
	wantEq(t, mustVal(q.Dequeue(ctx))(t).Attempts, 1)
	wantErrIs(t, err2(q.Dequeue(ctx)), ErrNoJob)
	wantEq(t, jobStatus(t, db, "queue_jobs", "critical"), "claimed")
	now = now.Add(time.Minute + time.Second)
	wantErrIs(t, err2(q.Dequeue(ctx)), ErrNoJob)
	wantEq(t, jobStatus(t, db, "queue_jobs", "critical"), "failed")
	wantEq(t, onlyJob(t, q, "failed").ID, "critical")
	stats := mustVal(q.Stats(ctx))(t)
	wantTrue(t, stats["failed"] == 1 && stats["claimed"] == 0, "stats=%v", stats)
	must(t, q.Replay(ctx, "critical"))
	replayed := mustVal(q.Dequeue(ctx))(t)
	wantTrue(t, replayed.ID == "critical" && replayed.Attempts == 1, "%+v", replayed)
	must(t, q.Ack(ctx, replayed))
	assertLogLine(t, buf, "ERROR", "queue: lease expired on final attempt")
}

func TestLateAckKeepsDeadLetterRow(t *testing.T) {
	db, q, _ := openDBQueueWithLogger(t, 0)
	q.SetLeaseTimeout(time.Minute)
	now, ctx := time.Now(), context.Background()
	q.now = func() time.Time { return now }
	must(t, q.Enqueue(ctx, Job{ID: "lateacker", Type: "x", MaxAttempts: 1}))
	job := mustVal(q.Dequeue(ctx))(t)
	now = now.Add(time.Minute + time.Second)
	wantErrIs(t, err2(q.Dequeue(ctx)), ErrNoJob)
	must(t, q.Ack(ctx, job))
	wantEq(t, onlyJob(t, q, "failed").ID, "lateacker")
	wantEq(t, jobStatus(t, db, "queue_jobs", "lateacker"), "failed")
	must(t, q.Replay(ctx, "lateacker"))
	must(t, q.Ack(ctx, mustVal(q.Dequeue(ctx))(t)))
	wantEq(t, len(mustVal(q.ListJobs(ctx, "", 10, 0))(t)), 0)
}

func TestDBNonFinalLeaseExpiryStillReclaims(t *testing.T) {
	_, q, _ := openDBQueueWithLogger(t, 0)
	q.SetLeaseTimeout(time.Minute)
	now, ctx := time.Now(), context.Background()
	q.now = func() time.Time { return now }
	must(t, q.Enqueue(ctx, Job{ID: "retryable", Type: "x", MaxAttempts: 3}))
	_ = mustVal(q.Dequeue(ctx))(t)
	now = now.Add(time.Minute + time.Second)
	reclaimed := mustVal(q.Dequeue(ctx))(t)
	wantTrue(t, reclaimed.ID == "retryable" && reclaimed.Attempts == 2, "%+v", reclaimed)
}

func TestHandlerBudgetMustFitInsideLease(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts []DBQueueOption
	}{
		{"budget past the default lease", []DBQueueOption{WithDBHandlerTimeout(10 * time.Minute)}},
		{"budget equal to the lease", []DBQueueOption{WithLeaseTimeout(time.Minute), WithDBHandlerTimeout(time.Minute)}},
		{"lease set after the budget", []DBQueueOption{WithDBHandlerTimeout(2 * time.Minute), WithLeaseTimeout(time.Minute)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := err2(NewDBQueue(sqltest.OpenMemory(t), tc.opts...))
			wantTrue(t, err != nil && strings.Contains(err.Error(), "WithLeaseTimeout"), "got %v", err)
		})
	}
	for _, tc := range []struct {
		name string
		opts []DBQueueOption
	}{
		{"budget inside the lease", []DBQueueOption{WithLeaseTimeout(2 * time.Minute), WithDBHandlerTimeout(30 * time.Second)}},
		{"no budget", []DBQueueOption{WithLeaseTimeout(time.Second)}},
		{"defaults", nil},
	} {
		t.Run(tc.name, func(t *testing.T) { _ = mustVal(NewDBQueue(sqltest.OpenMemory(t), tc.opts...))(t) })
	}
	t.Run("setter keeps the lease", func(t *testing.T) {
		var logs bytes.Buffer
		q := mustVal(NewDBQueue(sqltest.OpenMemory(t), WithDBHandlerTimeout(time.Minute),
			WithDBLogger(slog.New(slog.NewTextHandler(&logs, nil)))))(t)
		q.SetLeaseTimeout(30 * time.Second)
		checkEq(t, q.leaseTimeout(), 5*time.Minute)
		checkTrue(t, strings.Contains(logs.String(), "lease"), "logs=%q", logs.String())
		q.SetLeaseTimeout(90 * time.Second)
		checkEq(t, q.leaseTimeout(), 90*time.Second)
	})
}

func checkNonPositiveLease(t *testing.T, db *sql.DB, lease time.Duration, via string, maxAttempts int) {
	opts := []DBQueueOption{WithWorkers(0)}
	if via == "option" {
		opts = append(opts, WithLeaseTimeout(lease))
	}
	q := mustVal(NewDBQueue(db, opts...))(t)
	if via == "setter" {
		q.SetLeaseTimeout(lease)
	}
	_ = mustVal(db.Exec("DELETE FROM " + q.qt()))(t)
	clock, ctx := time.Now().UTC().Truncate(time.Second), context.Background()
	q.now = func() time.Time { return clock }
	must(t, q.Enqueue(ctx, Job{ID: "j", Type: "t", MaxAttempts: maxAttempts}))
	first := mustVal(q.Dequeue(ctx, "t"))(t)
	clock = clock.Add(time.Second)
	wantErrIs(t, err2(q.Dequeue(ctx, "t")), ErrNoJob)
	must(t, q.Ack(ctx, first))
	wantEq(t, countJobs(t, db, q.qt()), 0)
}

func TestNonPositiveLeaseKeepsDefault(t *testing.T) {
	forBackendQueues(t, []DBQueueOption{WithWorkers(0)}, func(t *testing.T, db *sql.DB, _ *DBQueue) {
		for _, lease := range []time.Duration{0, -time.Minute} {
			for _, via := range []string{"option", "setter"} {
				for _, maxAttempts := range []int{1, 3} {
					t.Run(fmt.Sprintf("%s/%s/max%d", lease, via, maxAttempts), func(t *testing.T) {
						checkNonPositiveLease(t, db, lease, via, maxAttempts)
					})
				}
			}
		}
	})
}

func TestRedisNonPositiveVisibilityKeepsTimeout(t *testing.T) {
	for _, d := range []time.Duration{0, -time.Minute} {
		t.Run(d.String(), func(t *testing.T) {
			q, now := newClockRedis(t, newMockRedis(), "jobs")
			q.SetVisibilityTimeout(d)
			ctx := context.Background()
			must(t, q.Enqueue(ctx, Job{ID: "j", Type: "t"}))
			_ = mustVal(q.Dequeue(ctx))(t)
			*now = now.Add(time.Second)
			wantEq(t, mustVal(q.Reclaim(ctx))(t), 0)
		})
	}
}

func TestLeaseSweepRecordsWhyAndWhen(t *testing.T) {
	forBackendQueues(t, []DBQueueOption{WithWorkers(0), WithLeaseTimeout(time.Minute)}, func(t *testing.T, _ *sql.DB, q *DBQueue) {
		clock, ctx := time.Now().UTC().Truncate(time.Second), context.Background()
		q.now = func() time.Time { return clock }
		must(t, q.Enqueue(ctx, Job{ID: "j", Type: "t", MaxAttempts: 1}))
		_ = mustVal(q.Dequeue(ctx, "t"))(t)
		clock = clock.Add(2 * time.Minute)
		wantErrIs(t, err2(q.Dequeue(ctx, "t")), ErrNoJob)
		j := onlyJob(t, q, "failed")
		checkTrue(t, strings.Contains(j.LastError, "lease expired"), "lastError=%q", j.LastError)
		checkTrue(t, j.UpdatedAt.Equal(clock), "updatedAt=%v want %v", j.UpdatedAt, clock)
	})
}

func TestDBStaleClaimCannotSettleTheNewOne(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts []DBQueueOption
	}{{"delete", nil}, {"done-retention", []DBQueueOption{WithDoneRetention(time.Hour)}}} {
		t.Run(tc.name, func(t *testing.T) {
			_, q := openDBQueueOpts(t, append([]DBQueueOption{WithWorkers(0), WithLeaseTimeout(time.Minute)}, tc.opts...)...)
			clock, ctx := time.Now().UTC().Truncate(time.Second), context.Background()
			q.now = func() time.Time { return clock }
			must(t, q.Enqueue(ctx, Job{ID: "j", Type: "t", MaxAttempts: 5}))
			stale := mustVal(q.Dequeue(ctx, "t"))(t)
			clock = clock.Add(2 * time.Minute)
			_ = mustVal(q.Dequeue(ctx, "t"))(t)
			must(t, q.Ack(ctx, stale))
			must(t, q.Nack(ctx, stale))
			checkEq(t, onlyJob(t, q, "claimed").ID, "j")
		})
	}
}

func TestDBStaleNackLosesARaceToANewClaim(t *testing.T) {
	for name, maxAge := range map[string]time.Duration{"retry": 0, "dead": 5 * time.Minute} {
		t.Run(name, func(t *testing.T) {
			_, q := openDBQueueOpts(t, WithWorkers(0), WithLeaseTimeout(time.Minute), WithBackoff(10*time.Minute, time.Hour), WithRetryJitter(0.1))
			clock, ctx := time.Now().UTC().Truncate(time.Second), context.Background()
			q.now = func() time.Time { return clock }
			must(t, q.Enqueue(ctx, Job{ID: "j", Type: "t", MaxAttempts: 5, MaxAge: maxAge}))
			stale := mustVal(q.Dequeue(ctx, "t"))(t)
			reclaimed := false
			q.jitterRand = func() float64 {
				clock = clock.Add(2 * time.Minute)
				_ = mustVal(q.Dequeue(ctx, "t"))(t)
				reclaimed = true
				return 0.5
			}
			must(t, q.Nack(ctx, stale))
			wantTrue(t, reclaimed, "never reached backoff")
			checkEq(t, onlyJob(t, q, "claimed").ID, "j")
		})
	}
}

func TestLateNackLeavesDoneJobDone(t *testing.T) {
	for _, arm := range []struct {
		name string
		opts []DBQueueOption
		max  int
	}{
		{"no-backoff requeue", nil, 3},
		{"backoff requeue", []DBQueueOption{WithBackoff(time.Minute, time.Hour)}, 3},
		{"backoff dead-letter", []DBQueueOption{WithBackoff(time.Minute, time.Hour)}, 1},
	} {
		t.Run(arm.name, func(t *testing.T) {
			opts := append([]DBQueueOption{WithWorkers(0), WithDoneRetention(time.Hour)}, arm.opts...)
			forBackendQueues(t, opts, func(t *testing.T, db *sql.DB, q *DBQueue) {
				ctx := context.Background()
				must(t, q.Enqueue(ctx, Job{ID: "late-nack", Type: "t", MaxAttempts: arm.max}))
				job := mustVal(q.Dequeue(ctx, "t"))(t)
				must(t, q.Ack(ctx, job))
				must(t, q.Nack(ctx, job))
				wantEq(t, jobStatus(t, db, q.qt(), job.ID), "done")
			})
		})
	}
}

// --- Legacy timestamp normalization & time safety ---

func insertLegacyRow(t *testing.T, db *sql.DB, id, status, created, sched string, claimed any) {
	t.Helper()
	_ = mustVal(db.Exec(`INSERT INTO "queue_jobs"
		(id, occurrence_id, type, payload, priority, lane, attempts, max_attempts, created_at, scheduled_at, status, claimed_at)
		VALUES (?,'','work','null',0,'',1,3,?,?,?,?)`, id, created, sched, status, claimed))(t)
}

func TestNormalizeKeepsLeaseClaimedMeanwhile(t *testing.T) {
	db, q := openDBQueue(t, 0)
	ctx := context.Background()
	layout := query.ProbeSQLiteBindLayout(ctx, db)
	other := time.RFC3339Nano
	if layout == other {
		other = legacyTimeLayout
	}
	stale := time.Now().Add(-time.Hour).UTC()
	s := stale.Format(other)
	insertLegacyRow(t, db, "j1", "claimed", s, s, s)
	var read string
	must(t, db.QueryRow(`SELECT CAST(claimed_at AS TEXT) FROM "queue_jobs" WHERE id='j1'`).Scan(&read))
	fixes := mustVal(query.SQLiteTimeFixes(layout, []query.StoredTime{{Col: "claimed_at", Raw: read}, {Col: "created_at", Raw: read}}))(t)
	wantEq(t, len(fixes), 2)
	fresh := time.Now().UTC().Truncate(time.Microsecond)
	_ = mustVal(db.Exec(`UPDATE "queue_jobs" SET claimed_at=$1 WHERE id='j1'`, fresh))(t)
	must(t, q.applyTimeFixes(ctx, q.qt(), "id", "j1", fixes))
	var claimed, created any
	must(t, db.QueryRow(`SELECT claimed_at, created_at FROM "queue_jobs" WHERE id='j1'`).Scan(&claimed, &created))
	wantTrue(t, mustVal(query.ParseDBTime(claimed))(t).Equal(fresh), "claimed_at overwritten")
	var createdText string
	must(t, db.QueryRow(`SELECT CAST(created_at AS TEXT) FROM "queue_jobs" WHERE id='j1'`).Scan(&createdText))
	wantEq(t, createdText, stale.Format(layout))
}

func TestNormalizeSkipsCanonicalRows(t *testing.T) {
	db, q := openDBQueue(t, 0)
	now := time.Now().UTC()
	_ = mustVal(db.Exec(`INSERT INTO "queue_jobs"
		(id, occurrence_id, type, payload, priority, lane, attempts, max_attempts, created_at, scheduled_at, status, claimed_at)
		VALUES ('j1','','work','null',0,'',1,3,?,?,'claimed',?)`, now, now, now))(t)
	_ = mustVal(db.Exec(`CREATE TABLE writes (n INTEGER)`))(t)
	_ = mustVal(db.Exec(`CREATE TRIGGER count_writes AFTER UPDATE ON "queue_jobs" BEGIN INSERT INTO writes VALUES (1); END`))(t)
	must(t, q.normalizeLegacyTimestamps(context.Background()))
	var n int
	must(t, db.QueryRow(`SELECT COUNT(*) FROM writes`).Scan(&n))
	wantEq(t, n, 0)
}

func TestNormalizeRewritesOnlyLegacyRows(t *testing.T) {
	db, q := openDBQueue(t, 0)
	ctx := context.Background()
	layout := query.ProbeSQLiteBindLayout(ctx, db)
	other := time.RFC3339Nano
	if layout == other {
		other = legacyTimeLayout
	}
	at := time.Date(2026, 3, 4, 5, 6, 7, 123456000, time.UTC)
	legacy, canonical := at.Format(other), at.Format(layout)
	insertLegacyRow(t, db, "all", "claimed", legacy, legacy, legacy)
	insertLegacyRow(t, db, "one", "pending", canonical, legacy, nil)
	insertLegacyRow(t, db, "none", "pending", canonical, canonical, nil)
	_ = mustVal(db.Exec(`CREATE TABLE writes (id TEXT)`))(t)
	_ = mustVal(db.Exec(`CREATE TRIGGER log_writes AFTER UPDATE ON "queue_jobs" BEGIN INSERT INTO writes VALUES (new.id); END`))(t)
	must(t, q.normalizeLegacyTimestamps(ctx))
	for id, wantClaimed := range map[string]sql.NullString{"all": {String: canonical, Valid: true}, "one": {}, "none": {}} {
		var created, scheduled string
		var claimed sql.NullString
		must(t, db.QueryRow(`SELECT CAST(created_at AS TEXT), CAST(scheduled_at AS TEXT), CAST(claimed_at AS TEXT) FROM "queue_jobs" WHERE id=$1`, id).Scan(&created, &scheduled, &claimed))
		wantEq(t, created, canonical)
		wantEq(t, scheduled, canonical)
		wantEq(t, claimed, wantClaimed)
	}
	var writes int
	must(t, db.QueryRow(`SELECT COUNT(*) FROM writes WHERE id='none'`).Scan(&writes))
	wantEq(t, writes, 0)

	insertLegacyRow(t, db, "bad", "pending", "2026-13-04 05:06:07+00:00", canonical, nil)
	wantTrue(t, q.normalizeLegacyTimestamps(ctx) != nil, "an unreadable time was accepted")
}

func reopenLegacyQueue(t *testing.T, seed func(*sql.DB)) *DBQueue {
	t.Helper()
	db := sqltest.OpenMemory(t)
	_ = mustVal(NewDBQueue(db))(t)
	seed(db)
	return mustVal(NewDBQueue(db))(t)
}

func TestLegacyActiveLeaseNotReclaimedQueue(t *testing.T) {
	now := time.Now().UTC()
	past := now.Add(-time.Hour).Format(legacyTimeLayout)
	q := reopenLegacyQueue(t, func(db *sql.DB) { insertLegacyRow(t, db, "j1", "claimed", past, past, now.Format(legacyTimeLayout)) })
	wantErrIs(t, err2(q.Dequeue(context.Background(), "work")), ErrNoJob)
}

func TestLegacyFutureScheduledWaits(t *testing.T) {
	now := time.Now().UTC()
	q := reopenLegacyQueue(t, func(db *sql.DB) {
		insertLegacyRow(t, db, "j2", "pending", now.Add(-time.Hour).Format(legacyTimeLayout), now.Add(time.Hour).Format(legacyTimeLayout), nil)
	})
	wantErrIs(t, err2(q.Dequeue(context.Background(), "work")), ErrNoJob)
}

func TestLegacyExpiredLeaseReclaimed(t *testing.T) {
	now := time.Now().UTC()
	past := now.Add(-2 * time.Hour).Format(legacyTimeLayout)
	q := reopenLegacyQueue(t, func(db *sql.DB) {
		insertLegacyRow(t, db, "j3", "claimed", past, past, now.Add(-time.Hour).Format(legacyTimeLayout))
	})
	wantEq(t, mustVal(q.Dequeue(context.Background(), "work"))(t).ID, "j3")
}

func TestQueueTimeRejectsMalformedValues(t *testing.T) {
	for _, v := range []any{"not-a-time", []byte("still-not-a-time"), 42, nil} {
		wantTrue(t, err2(query.ParseDBTime(v)) != nil, "accepted %T", v)
	}
}

func TestQueueReadsPropagateInvalidTime(t *testing.T) {
	db, q := openDBQueue(t, 0)
	must(t, q.Enqueue(context.Background(), Job{ID: "bad-time", Type: "test"}))
	_ = mustVal(db.Exec("UPDATE " + q.qt() + " SET created_at='not-a-time' WHERE id='bad-time'"))(t)
	wantTrue(t, err2(q.ListJobs(context.Background(), "", 10, 0)) != nil, "hid malformed created_at")
}

// --- Custom/qualified/mixed-case tables ---

func TestCustomTableJobsAreErased(t *testing.T) {
	forBackendQueues(t, []DBQueueOption{WithWorkers(0), WithTable("billing_jobs")}, func(t *testing.T, db *sql.DB, q *DBQueue) {
		ctx, name := context.Background(), datexport.ScopedName("queue_jobs", "billing_jobs")
		exported := slices.ContainsFunc(datexport.All(), func(ex datexport.DataExporter) bool { return ex.Name == name && ex.Table == "billing_jobs" })
		erased := slices.ContainsFunc(datexport.AllErasers(), func(e datexport.DataEraser) bool {
			return e.Name == name && e.Table == "billing_jobs" && e.Column == "user_id"
		})
		wantTrue(t, exported && erased, "exported=%v erased=%v", exported, erased)
		must(t, q.Enqueue(ctx, Job{Type: "invoice", UserID: "u1", Payload: json.RawMessage(`{"card":"u1-secret"}`)}))
		_ = mustVal(framework.NewApp(framework.WithDB(db)).EraseUserData(ctx, "u1"))(t)
		wantEq(t, countJobs(t, db, q.qt()), 0)
	})
}

func TestSQLiteQualifiedQueueBuilds(t *testing.T) {
	db := sqltest.OpenMemory(t)
	q := mustVal(NewDBQueue(db, WithTable("main.jobs")))(t)
	_ = mustVal(NewDurableScheduler(q, DurableSchedulerConfig{}))(t)
	for _, name := range []string{
		"jobs_dequeue_idx", "jobs_lane_idx", "jobs_unique_idx",
		"jobs_scheduler_occurrences_schedule_job_idx", "jobs_scheduler_occurrences_created_at_idx",
	} {
		var n int
		must(t, db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, name).Scan(&n))
		checkEq(t, n, 1, name)
	}
}

func TestCaseKeptQueueTableRefusedPG(t *testing.T) {
	for _, older := range []string{"Jobs", "Jobs_scheduler_occurrences"} {
		t.Run(older, func(t *testing.T) {
			db := pgtest.DB(t)
			_ = mustVal(db.Exec(`CREATE TABLE "` + older + `" (id TEXT PRIMARY KEY)`))(t)
			err := err2(NewDBQueue(db, WithTable("Jobs"), WithWorkers(0)))
			want := `ALTER TABLE "` + older + `" RENAME TO "` + strings.ToLower(older) + `"`
			wantTrue(t, err != nil && strings.Contains(err.Error(), want), "got %v, want %s", err, want)
		})
	}
}

func TestMixedCaseQueueTablePG(t *testing.T) {
	db, ctx := pgtest.DB(t), context.Background()
	q := mustVal(NewDBQueue(db, WithTable("Jobs"), WithWorkers(0)))(t)
	must(t, q.Enqueue(ctx, Job{ID: "j1", Type: "t", UserID: "u1", Payload: json.RawMessage(`{"email":"u1@example.com"}`)}))
	must(t, q.Enqueue(ctx, Job{ID: "j2", Type: "t", UserID: "u2"}))
	must(t, q.Nack(ctx, mustVal(q.Dequeue(ctx, "t"))(t)))
	datexport.Register(datexport.DataExporter{Name: "mixed_jobs", Source: "queue-test", Table: "Jobs", PrimaryKey: "id", Columns: []string{"id", "user_id", "payload"}})
	datexport.RegisterEraser(datexport.DataEraser{Name: "mixed_jobs", Source: "queue-test", Table: "Jobs", Column: "user_id", Mode: datexport.EraseDelete})
	t.Cleanup(func() { datexport.Unregister("mixed_jobs"); datexport.UnregisterEraser("mixed_jobs") })
	app, dir := framework.NewApp(framework.WithDB(db)), t.TempDir()
	must(t, app.ExportData(ctx, dir))
	dump := string(mustVal(os.ReadFile(filepath.Join(dir, "mixed_jobs.ndjson")))(t))
	checkTrue(t, strings.Count(dump, "\n") == 2 && strings.Contains(dump, `"j1"`), "dump=%q", dump)
	_ = mustVal(app.EraseUserData(ctx, "u1"))(t)
	var queued int
	must(t, db.QueryRow(`SELECT COUNT(*) FROM jobs WHERE user_id = 'u1'`).Scan(&queued))
	checkEq(t, queued, 0)
	wantEq(t, mustVal(q.Dequeue(ctx, "t"))(t).ID, "j2")
}

// --- Security & concurrency (DB, Memory, Redis, PG) ---

func TestDBWorkerSurvivesHandlerPanic(t *testing.T) {
	db, q := openDBQueue(t, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var good atomic.Int32
	q.RegisterHandler("boom", func(context.Context, Job) error { m := nilIntMap(); m["x"] = 1; return nil })
	q.RegisterHandler("ok", func(context.Context, Job) error { good.Add(1); return nil })
	q.Start(ctx)
	must(t, q.Enqueue(ctx, Job{Type: "boom", MaxAttempts: 1}))
	must(t, q.Enqueue(ctx, Job{Type: "ok"}))
	waitFor(t, func() bool { return good.Load() >= 1 }, 5*time.Second, "good job")
	_ = q.Close()
	var stuck int
	_ = db.QueryRow("SELECT COUNT(*) FROM queue_jobs WHERE type='boom' AND status='claimed'").Scan(&stuck)
	wantEq(t, stuck, 0)
}

func TestMemoryWorkerSurvivesHandlerPanic(t *testing.T) {
	q := NewMemoryQueue(1)
	var good atomic.Int32
	q.RegisterHandler("boom", func(context.Context, Job) error { s := nilIntSlice(); _ = s[5]; return nil })
	q.RegisterHandler("ok", func(context.Context, Job) error { good.Add(1); return nil })
	q.Start()
	_ = q.Enqueue(context.Background(), Job{Type: "boom", MaxAttempts: 1})
	_ = q.Enqueue(context.Background(), Job{Type: "ok"})
	_ = q.Close()
	wantTrue(t, good.Load() >= 1, "memory worker died")
}

func TestHandlerPanicErrorExcludesPayload(t *testing.T) {
	var logs bytes.Buffer
	err := invokeRecovering(context.Background(), slog.New(slog.NewTextHandler(&logs, nil)),
		func(context.Context, Job) error { panic("postgres://admin:hunter2@10.0.0.1/app") }, Job{ID: "job-1", Type: "sync"})
	wantTrue(t, err != nil, "expected error")
	checkTrue(t, !strings.Contains(err.Error(), "hunter2"), "leaked payload: %q", err)
	checkTrue(t, strings.Contains(err.Error(), "(string)"), "missing type: %q", err)
	checkTrue(t, strings.Contains(logs.String(), "hunter2") && strings.Contains(logs.String(), "panic_type=string"), "logs=%s", logs.String())
}

func TestDBReclaimsStaleClaimedJob(t *testing.T) {
	db, q := openDBQueue(t, 0)
	q.SetLeaseTimeout(time.Minute)
	now, ctx := time.Now(), context.Background()
	q.now = func() time.Time { return now }
	must(t, q.Enqueue(ctx, Job{ID: "leaky", Type: "x", MaxAttempts: 5}))
	wantEq(t, mustVal(q.Dequeue(ctx))(t).ID, "leaky")
	wantErrIs(t, err2(q.Dequeue(ctx)), ErrNoJob)
	now = now.Add(time.Minute + time.Second)
	wantEq(t, mustVal(q.Dequeue(ctx))(t).ID, "leaky")
	wantEq(t, countJobs(t, db, "queue_jobs"), 1)
}

func TestDBReclaimRespectsMaxAttempts(t *testing.T) {
	_, q := openDBQueue(t, 0)
	q.SetLeaseTimeout(time.Minute)
	now, ctx := time.Now(), context.Background()
	q.now = func() time.Time { return now }
	must(t, q.Enqueue(ctx, Job{ID: "exhausted", Type: "x", MaxAttempts: 1}))
	_ = mustVal(q.Dequeue(ctx))(t)
	now = now.Add(time.Hour)
	wantErrIs(t, err2(q.Dequeue(ctx)), ErrNoJob)
}

func TestRedisDequeueKeepsSkippedOnBadJSON(t *testing.T) {
	r, ctx := newMockRedis(), context.Background()
	q := newTestRedis(t, r, "test")
	_ = q.Enqueue(ctx, Job{ID: "keepme", Type: "sms"})
	_ = r.LPush(ctx, "test", "{not valid json")
	wantTrue(t, err2(q.Dequeue(ctx, "email")) != nil, "expected error")
	wantEq(t, mustVal(q.Dequeue(ctx, "sms"))(t).ID, "keepme")
}

func TestRedisDequeueQuarantinesBadJSON(t *testing.T) {
	r, ctx := newMockRedis(), context.Background()
	q := newTestRedis(t, r, "test")
	_ = r.LPush(ctx, "test", "{garbage")
	wantTrue(t, err2(q.Dequeue(ctx)) != nil, "expected error")
	wantEq(t, redisListLen(r, "test:dead"), 1)
	wantEq(t, redisListLen(r, "test"), 0)
}

func TestMemoryDequeueKeepsSkippedUnderLoad(t *testing.T) {
	q, ctx := newTestMemQueue(t, 0), context.Background()
	const cap = 1024
	for i := range cap {
		must(t, q.Enqueue(ctx, Job{ID: fmtID(i), Type: "sms"}))
	}
	var produced atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range cap * 4 {
			if q.Enqueue(ctx, Job{ID: "p" + strconv.Itoa(i), Type: "sms"}) == nil {
				produced.Add(1)
			}
		}
	}()
	for range 50 {
		if err := err2(q.Dequeue(ctx, "email")); err != nil && !errors.Is(err, ErrNoJob) {
			t.Fatalf("filtered dequeue: %v", err)
		}
	}
	<-done
	got := 0
	for {
		if err := err2(q.Dequeue(ctx, "sms")); errors.Is(err, ErrNoJob) {
			break
		} else {
			must(t, err)
		}
		got++
	}
	wantEq(t, got, cap+int(produced.Load()))
}

func TestRedisReclaimRedeliversExpired(t *testing.T) {
	r, ctx := newMockRedis(), context.Background()
	q, now := newClockRedis(t, r, "test")
	must(t, q.Enqueue(ctx, Job{ID: "abandoned", Type: "x"}))
	wantEq(t, mustVal(q.Dequeue(ctx))(t).ID, "abandoned")
	wantEq(t, mustVal(q.Reclaim(ctx))(t), 0)
	*now = now.Add(time.Minute + time.Second)
	wantEq(t, mustVal(q.Reclaim(ctx))(t), 1)
	wantEq(t, mustVal(q.Dequeue(ctx))(t).ID, "abandoned")
}

func TestUnknownTypeJobDropIsObservable(t *testing.T) {
	t.Run("db claim filter keeps unknown types pending", func(t *testing.T) {
		db, q := openDBQueue(t, 1)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var done atomic.Int32
		q.RegisterHandler("known", func(context.Context, Job) error { done.Add(1); return nil })
		must(t, q.Enqueue(ctx, Job{ID: "typo-1", Type: "typo.send"}))
		wantErrIs(t, err2(q.dequeue(ctx, "", q.eligibleTypes())), ErrNoJob)
		q.Start(ctx)
		must(t, q.Enqueue(ctx, Job{Type: "known"}))
		waitFor(t, func() bool { return done.Load() >= 1 }, 5*time.Second, "sentinel")
		_ = q.Close()
		wantEq(t, jobStatus(t, db, "queue_jobs", "typo-1"), "pending")
	})
	t.Run("memory worker retains unknown types as failed", func(t *testing.T) {
		q, ctx := newTestMemQueue(t, 1), context.Background()
		var done atomic.Int32
		q.RegisterHandler("known", func(context.Context, Job) error { done.Add(1); return nil })
		q.Start()
		must(t, q.Enqueue(ctx, Job{ID: "ghost", Type: "email.send"}))
		must(t, q.Enqueue(ctx, Job{ID: "sentinel", Type: "known"}))
		waitFor(t, func() bool { return done.Load() >= 1 }, 5*time.Second, "sentinel")
		failed := mustVal(q.ListJobs(ctx, "failed", 100, 0))(t)
		stats := mustVal(q.Stats(ctx))(t)
		wantTrue(t, len(failed) > 0 || stats["failed"] > 0, "unknown-type job dropped")
	})
}

func drainClaimWorker(ctx context.Context, q *DBQueue, types []string, start <-chan struct{}) (claims, errs []string) {
	<-start
	for empty := 0; empty < 3; {
		if ctx.Err() != nil {
			return claims, append(errs, ctx.Err().Error())
		}
		job, err := q.dequeue(ctx, "", types)
		if err == nil {
			empty = 0
			claims = append(claims, job.ID)
		} else if errors.Is(err, ErrNoJob) {
			empty++
		} else {
			errs = append(errs, err.Error())
			time.Sleep(2 * time.Millisecond)
		}
	}
	return claims, errs
}

func assertConcurrentDequeueNoBusy(t *testing.T, db *sql.DB, q *DBQueue, isLock func(string) bool) {
	t.Helper()
	const total, workers = 200, 8
	q.RegisterHandler("work", func(context.Context, Job) error { return nil })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for i := range total {
		must(t, q.Enqueue(ctx, Job{ID: fmtID(i), Type: "work"}))
	}
	types, start := q.eligibleTypes(), make(chan struct{})
	claims, errs := make([][]string, workers), make([][]string, workers)
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() { claims[w], errs[w] = drainClaimWorker(ctx, q, types, start) })
	}
	close(start)
	wg.Wait()
	seen := make(map[string]int, total)
	for w := range workers {
		for _, id := range claims[w] {
			seen[id]++
		}
		for _, e := range errs[w] {
			t.Errorf("concurrent dequeue err (lock=%v): %q", isLock(e), e)
		}
	}
	checkEq(t, len(seen), total)
	for id, n := range seen {
		checkEq(t, n, 1, id)
	}
	var pending int
	must(t, db.QueryRow("SELECT COUNT(*) FROM queue_jobs WHERE status='pending'").Scan(&pending))
	checkEq(t, pending, 0)
}

func TestSQLiteDequeueConcurrentNoBusy(t *testing.T) {
	db := openQueueFileDB(t, "claims.db", 60000, 8)
	assertConcurrentDequeueNoBusy(t, db, mustVal(NewDBQueue(db))(t), func(msg string) bool {
		s := strings.ToLower(msg)
		return strings.Contains(s, "locked") || strings.Contains(s, "busy")
	})
}

func TestPGDequeueConcurrentNoBusy(t *testing.T) {
	db := pgtest.DB(t)
	db.SetMaxOpenConns(8)
	q := mustVal(NewDBQueue(db))(t)
	wantEq(t, q.dialect, dialectPostgres)
	assertConcurrentDequeueNoBusy(t, db, q, func(msg string) bool {
		s := strings.ToLower(msg)
		return strings.Contains(s, "lock") || strings.Contains(s, "could not serialize access")
	})
}

func TestPGLeaseStealFencesWithoutVersionBump(t *testing.T) {
	assertLeaseStealFencesAlone(t, pgtest.DB(t))
}

func TestPGLeaseSkewStillFencesOldOwner(t *testing.T) {
	db := pgtest.DB(t)
	q1, q2 := newDurableTestQueue(t, db), newDurableTestQueue(t, db)
	base, lease := time.Date(2026, 8, 30, 9, 0, 0, 0, time.UTC), 30*time.Second
	sA := mustVal(NewDurableScheduler(q1, DurableSchedulerConfig{OwnerID: "pg-skew-lagged", LeaseDuration: lease}))(t)
	sB := mustVal(NewDurableScheduler(q2, DurableSchedulerConfig{OwnerID: "pg-skew-ahead", LeaseDuration: lease}))(t)
	must(t, sA.Every("digest", time.Minute).Job("send-digest", nil).RegisterAt(base))
	paused, resume := make(chan struct{}), make(chan struct{})
	sA.beforeOccurrenceCommit = func() { close(paused); <-resume }
	firstDone := make(chan error, 1)
	go func() { firstDone <- sA.RunOnce(context.Background(), base.Add(time.Minute)) }()
	<-paused
	must(t, sB.RunOnce(context.Background(), base.Add(time.Minute+65*time.Second)))
	close(resume)
	must(t, <-firstDone)
	wantEq(t, len(pendingJobs(t, q1)), 1)
	wantEq(t, occurrenceStatuses(t, q1)["enqueued"], 1)
	var owner string
	var fence int64
	must(t, db.QueryRow("SELECT owner_id, fence FROM "+q1.schedulerLeaseTable()+" WHERE name=$1", durableSchedulerLeaseName).Scan(&owner, &fence))
	wantTrue(t, owner == "pg-skew-ahead" && fence == 2, "owner=%q fence=%d", owner, fence)
	must(t, sA.RunOnce(context.Background(), base.Add(time.Minute+5*time.Second)))
	wantEq(t, len(pendingJobs(t, q1)), 1)
	wantEq(t, occurrenceStatuses(t, q1)["enqueued"], 1)
}

func TestDBStaleNackCannotTouchReclaimant(t *testing.T) {
	for _, tc := range []struct {
		name        string
		maxAttempts int
		backoff     bool
	}{{"no-backoff requeue arm", 3, false}, {"final-attempt dead-letter arm", 2, false}, {"backoff requeue arm", 5, true}} {
		t.Run(tc.name, func(t *testing.T) {
			opts := []DBQueueOption{WithWorkers(0)}
			if tc.backoff {
				opts = append(opts, WithBackoff(time.Second, time.Minute))
			}
			db, q := openDBQueueOpts(t, opts...)
			q.SetLeaseTimeout(time.Minute)
			now, ctx := time.Now(), context.Background()
			q.now = func() time.Time { return now }
			must(t, q.Enqueue(ctx, Job{ID: "pay", Type: "x", MaxAttempts: tc.maxAttempts}))
			w1 := mustVal(q.Dequeue(ctx))(t)
			now = now.Add(2 * time.Minute)
			w2 := mustVal(q.Dequeue(ctx))(t)
			wantEq(t, w2.ID, w1.ID)
			must(t, q.Nack(ctx, w1))
			wantEq(t, jobStatus(t, db, "queue_jobs", w1.ID), "claimed")
			wantErrIs(t, err2(q.Dequeue(ctx)), ErrNoJob)
			must(t, q.Ack(ctx, w2))
			wantEq(t, countJobs(t, db, "queue_jobs"), 0)
		})
	}
}

func TestDBReleaseCannotTouchReclaimant(t *testing.T) {
	db, q := openDBQueue(t, 0)
	ctx := context.Background()
	q.RegisterHandler("gated", func(context.Context, Job) error { return nil })
	must(t, q.Enqueue(ctx, Job{ID: "j1", Type: "gated", MaxAttempts: 5}))
	w1 := mustVal(q.Dequeue(ctx, "gated"))(t)
	_ = mustVal(db.Exec("UPDATE "+q.qt()+" SET claimed_at = $1 WHERE id = $2", time.Now().UTC().Add(-time.Hour), w1.ID))(t)
	w2 := mustVal(q.Dequeue(ctx, "gated"))(t)
	wantTrue(t, w2.ID == w1.ID && w2.ClaimToken != w1.ClaimToken, "re-claim failed")
	must(t, q.release(ctx, w1))
	var status, token string
	var attempts int
	must(t, db.QueryRow("SELECT status, claim_token, attempts FROM "+q.qt()+" WHERE id = $1", w1.ID).Scan(&status, &token, &attempts))
	wantTrue(t, status == "claimed" && token == w2.ClaimToken && attempts == 2, "status=%q token=%q attempts=%d", status, token, attempts)
}

// --- Postgres sequence key ordering ---

func TestPGSequenceKeyOrderUnderWorkers(t *testing.T) {
	db := pgtest.DB(t)
	db.SetMaxOpenConns(10)
	q := mustVal(NewDBQueue(db, WithTable("seq_order_jobs"), WithWorkers(8)))(t)
	const keys, perKey = 3, 15
	var mu sync.Mutex
	order, running, overlap := map[string][]int{}, map[string]int{}, ""
	q.RegisterHandler("deliver", func(_ context.Context, job Job) error {
		mu.Lock()
		running[job.SequenceKey]++
		if running[job.SequenceKey] > 1 && overlap == "" {
			overlap = job.SequenceKey
		}
		n, _ := strconv.Atoi(strings.TrimPrefix(job.ID, job.SequenceKey+"-"))
		order[job.SequenceKey] = append(order[job.SequenceKey], n)
		mu.Unlock()
		time.Sleep(2 * time.Millisecond)
		mu.Lock()
		running[job.SequenceKey]--
		mu.Unlock()
		return nil
	})
	ctx, base := context.Background(), time.Now().UTC().Add(-time.Hour)
	for i := range perKey {
		for k := range keys {
			key := fmt.Sprintf("k%d", k)
			must(t, q.Enqueue(ctx, Job{ID: fmt.Sprintf("%s-%d", key, i), Type: "deliver", SequenceKey: key, CreatedAt: base.Add(time.Duration(i) * time.Millisecond)}))
		}
	}
	q.Start(ctx)
	t.Cleanup(func() { q.Close() })
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		total := 0
		for _, ns := range order {
			total += len(ns)
		}
		return total == keys*perKey
	}, 30*time.Second, "every job ran")
	mu.Lock()
	defer mu.Unlock()
	wantEq(t, overlap, "")
	for key, ns := range order {
		wantTrue(t, slices.IsSorted(ns) && len(ns) == perKey && ns[0] == 0 && ns[perKey-1] == perKey-1, "key %s: %v", key, ns)
	}
}

func TestPGSequenceReplayRaceOneClaim(t *testing.T) {
	db := pgtest.DB(t)
	db.SetMaxOpenConns(8)
	q := mustVal(NewDBQueue(db, WithTable("seq_race_jobs")))(t)
	ctx, base := context.Background(), time.Now().UTC().Add(-time.Hour)
	for i, id := range []string{"older", "newer"} {
		must(t, q.Enqueue(ctx, Job{ID: id, Type: "deliver", SequenceKey: "record", MaxAttempts: 3, CreatedAt: base.Add(time.Duration(i) * time.Second)}))
	}
	claimAndFail(t, q, Permanent(errors.New("410")))
	const barrier = 6802026
	_ = mustVal(db.Exec(fmt.Sprintf(`CREATE FUNCTION seq_race_pause() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN IF NEW.id = 'newer' AND NEW.status = 'claimed' THEN PERFORM pg_advisory_xact_lock(%d); END IF; RETURN NEW; END $$;
	CREATE TRIGGER seq_race_pause BEFORE UPDATE ON seq_race_jobs FOR EACH ROW EXECUTE FUNCTION seq_race_pause()`, barrier)))(t)
	blocker := mustVal(db.Conn(ctx))(t)
	defer blocker.Close()
	_ = mustVal(blocker.ExecContext(ctx, "SELECT pg_advisory_lock($1)", barrier))(t)
	var unlockOnce sync.Once
	unlock := func() {
		unlockOnce.Do(func() { _, _ = blocker.ExecContext(ctx, "SELECT pg_advisory_unlock($1)", barrier) })
	}
	defer unlock()
	paused := make(chan error, 1)
	go func() { paused <- err2(q.Dequeue(ctx)) }()
	waitFor(t, func() bool {
		var waiting bool
		must(t, db.QueryRow(`SELECT EXISTS (SELECT 1 FROM pg_locks WHERE locktype = 'advisory' AND objid = $1 AND NOT granted)`, barrier).Scan(&waiting))
		return waiting
	}, 5*time.Second, "paused claim")
	must(t, q.Replay(ctx, "older"))
	wantEq(t, mustVal(q.Dequeue(ctx))(t).ID, "older")
	unlock()
	if err := <-paused; err != nil && !errors.Is(err, ErrNoJob) {
		t.Fatalf("paused claim: %v", err)
	}
	var claimed int
	must(t, db.QueryRow(`SELECT COUNT(*) FROM seq_race_jobs WHERE sequence_key = 'record' AND status = 'claimed'`).Scan(&claimed))
	wantEq(t, claimed, 1)
	lost := stored(t, q, "newer")
	wantTrue(t, lost.Status == "pending" && lost.Attempts == 0, "lost=%+v", lost)
}

// --- Unique keys (DB, Memory, Redis) ---

func TestDBUniqueKeyRefusesLiveDuplicate(t *testing.T) {
	forBackendQueues(t, []DBQueueOption{WithWorkers(1)}, func(t *testing.T, _ *sql.DB, q *DBQueue) {
		ctx := context.Background()
		must(t, q.Enqueue(ctx, Job{Type: "digest", UniqueKey: "user-1", Priority: 1}))
		wantErrIs(t, q.Enqueue(ctx, Job{Type: "digest", UniqueKey: "user-1"}), ErrDuplicateJob)
		checkTrue(t, q.Enqueue(ctx, Job{Type: "export", UniqueKey: "user-1"}) == nil, "other type")
		for range 2 {
			checkTrue(t, q.Enqueue(ctx, Job{Type: "digest"}) == nil, "no key")
		}
		job := mustVal(q.Dequeue(ctx, "digest"))(t)
		wantEq(t, job.UniqueKey, "user-1")
		wantErrIs(t, q.Enqueue(ctx, Job{Type: "digest", UniqueKey: "user-1"}), ErrDuplicateJob)
		must(t, q.Nack(ctx, job))
		wantErrIs(t, q.Enqueue(ctx, Job{Type: "digest", UniqueKey: "user-1"}), ErrDuplicateJob)
		job = mustVal(q.Dequeue(ctx, "digest"))(t)
		wantEq(t, job.UniqueKey, "user-1")
		must(t, q.Ack(ctx, job))
		checkTrue(t, q.Enqueue(ctx, Job{Type: "digest", UniqueKey: "user-1"}) == nil, "after ack")
	})
}

func TestDBUniqueKeyFreedByDeadLetter(t *testing.T) {
	forBackendQueues(t, []DBQueueOption{WithWorkers(1)}, func(t *testing.T, _ *sql.DB, q *DBQueue) {
		ctx := context.Background()
		must(t, q.Enqueue(ctx, Job{ID: "dead", Type: "digest", UniqueKey: "k", MaxAttempts: 1}))
		must(t, q.Nack(ctx, mustVal(q.Dequeue(ctx))(t)))
		must(t, q.Enqueue(ctx, Job{ID: "next", Type: "digest", UniqueKey: "k"}))
		wantErrIs(t, q.Replay(ctx, "dead"), ErrDuplicateJob)
		wantEq(t, onlyJob(t, q, "failed").UniqueKey, "k")
	})
}

func TestDBUniqueKeyKeepsTxUsable(t *testing.T) {
	forBackendQueues(t, []DBQueueOption{WithWorkers(1)}, func(t *testing.T, db *sql.DB, q *DBQueue) {
		ctx := context.Background()
		tx := mustVal(db.BeginTx(ctx, nil))(t)
		defer tx.Rollback()
		must(t, q.enqueueWith(ctx, tx, Job{Type: "digest", UniqueKey: "k"}))
		wantErrIs(t, q.enqueueWith(ctx, tx, Job{Type: "digest", UniqueKey: "k"}), ErrDuplicateJob)
		must(t, q.enqueueWith(ctx, tx, Job{Type: "other"}))
		must(t, tx.Commit())
		checkEq(t, countJobs(t, db, q.qt()), 2)
	})
}

func TestDBUniqueKeyLongTableName(t *testing.T) {
	db, table, ctx := pgtest.DB(t), strings.Repeat("q", 62), context.Background()
	q := mustVal(NewDBQueue(db, WithTable(table)))(t)
	must(t, q.Enqueue(ctx, Job{Type: "digest", UniqueKey: "k"}))
	wantErrIs(t, q.Enqueue(ctx, Job{Type: "digest", UniqueKey: "k"}), ErrDuplicateJob)
	var n int
	must(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pg_indexes WHERE schemaname = current_schema() AND tablename = $1 AND indexname LIKE '%\_idx'`, table).Scan(&n))
	checkEq(t, n, 5)
}

func TestDBUniqueKeyMigratesOldTable(t *testing.T) {
	db, ctx := sqltest.OpenMemory(t), context.Background()
	_ = mustVal(db.Exec(`CREATE TABLE queue_jobs (
		id TEXT PRIMARY KEY, type TEXT NOT NULL, payload TEXT,
		priority INTEGER NOT NULL DEFAULT 0, attempts INTEGER NOT NULL DEFAULT 0,
		max_attempts INTEGER NOT NULL DEFAULT 3, created_at DATETIME NOT NULL,
		scheduled_at DATETIME NOT NULL, status TEXT NOT NULL DEFAULT 'pending')`))(t)
	q := mustVal(NewDBQueue(db))(t)
	must(t, q.Enqueue(ctx, Job{Type: "digest", UniqueKey: "k"}))
	wantErrIs(t, q.Enqueue(ctx, Job{Type: "digest", UniqueKey: "k"}), ErrDuplicateJob)
}

func TestMemoryUniqueKeyLifecycle(t *testing.T) {
	q, ctx := newTestMemQueue(t, 1), context.Background()
	must(t, q.Enqueue(ctx, Job{ID: "a", Type: "digest", UniqueKey: "k", MaxAttempts: 2}))
	wantErrIs(t, q.Enqueue(ctx, Job{Type: "digest", UniqueKey: "k"}), ErrDuplicateJob)
	wantErrIs(t, q.Enqueue(ctx, Job{ID: "a", Type: "digest", UniqueKey: "k"}), ErrDuplicateJob)
	checkTrue(t, q.Enqueue(ctx, Job{Type: "other", UniqueKey: "k"}) == nil, "other type")
	job := mustVal(q.Dequeue(ctx, "digest"))(t)
	wantErrIs(t, q.Enqueue(ctx, Job{Type: "digest", UniqueKey: "k"}), ErrDuplicateJob)
	must(t, q.Nack(ctx, job))
	wantErrIs(t, q.Enqueue(ctx, Job{Type: "digest", UniqueKey: "k"}), ErrDuplicateJob)
	must(t, q.Nack(ctx, mustVal(q.Dequeue(ctx, "digest"))(t)))
	must(t, q.Enqueue(ctx, Job{ID: "b", Type: "digest", UniqueKey: "k"}))
	wantErrIs(t, q.Replay(ctx, "a"), ErrDuplicateJob)
	job = mustVal(q.Dequeue(ctx, "digest"))(t)
	wantEq(t, job.ID, "b")
	must(t, q.Ack(ctx, job))
	checkTrue(t, q.Enqueue(ctx, Job{Type: "digest", UniqueKey: "k"}) == nil, "after ack")
}

func TestMemoryUniqueKeyFreedByWorker(t *testing.T) {
	q, ctx := newTestMemQueue(t, 1), context.Background()
	done := make(chan struct{}, 1)
	q.RegisterHandler("digest", func(context.Context, Job) error { done <- struct{}{}; return nil })
	q.Start()
	must(t, q.Enqueue(ctx, Job{Type: "digest", UniqueKey: "k"}))
	<-done
	waitFor(t, func() bool {
		err := q.Enqueue(ctx, Job{Type: "digest", UniqueKey: "k"})
		if err != nil && !errors.Is(err, ErrDuplicateJob) {
			t.Fatalf("unexpected err: %v", err)
		}
		return err == nil
	}, 2*time.Second, "unique key freed")
}

func TestRedisRefusesUniqueKey(t *testing.T) {
	q, ctx := newTestRedis(t, newMockRedis(), "jobs"), context.Background()
	wantErrIs(t, q.Enqueue(ctx, Job{Type: "digest", UniqueKey: "k"}), ErrUniqueUnsupported)
	wantErrIs(t, err2(q.Dequeue(ctx)), ErrNoJob)
}

func openDurableSchedulerDB(t *testing.T) *sql.DB {
	t.Helper()
	return openQueueFileDB(t, "scheduler.db", 5000, 8)
}

func newDurableTestQueue(t *testing.T, db *sql.DB) *DBQueue {
	t.Helper()
	return mustVal(NewDBQueue(db))(t)
}

func newDurableSched(t *testing.T, db *sql.DB, cfg DurableSchedulerConfig) (*DBQueue, *DurableScheduler) {
	t.Helper()
	q := newDurableTestQueue(t, db)
	return q, mustVal(NewDurableScheduler(q, cfg))(t)
}

func dstScheduler(t *testing.T, owner string) *DurableScheduler {
	t.Helper()
	_, s := newDurableSched(t, sqltest.OpenMemory(t), DurableSchedulerConfig{OwnerID: owner, LeaseDuration: time.Minute})
	return s
}

func newTZScheduler(t *testing.T, owner string) *DurableScheduler { return dstScheduler(t, owner) }

func pendingJobs(t *testing.T, q *DBQueue) []Job {
	t.Helper()
	return mustVal(q.ListJobs(context.Background(), "pending", 100, 0))(t)
}

func occurrenceStatuses(t *testing.T, q *DBQueue) map[string]int {
	t.Helper()
	rows := mustVal(q.db.Query("SELECT status, COUNT(*) FROM " + q.schedulerOccurrencesTable() + " GROUP BY status"))(t)
	defer rows.Close()
	got := map[string]int{}
	for rows.Next() {
		var status string
		var count int
		must(t, rows.Scan(&status, &count))
		got[status] = count
	}
	must(t, rows.Err())
	return got
}

func drainPending(t *testing.T, q *DBQueue) {
	t.Helper()
	for {
		job, err := q.Dequeue(context.Background(), "job")
		if err != nil {
			return
		}
		must(t, q.Ack(context.Background(), job))
	}
}

func scanForColumn(t *testing.T, db *sql.DB, table, column string) bool {
	t.Helper()
	rows := mustVal(db.Query("PRAGMA table_info(" + table + ")"))(t)
	defer rows.Close()
	for rows.Next() {
		var cid, notNull, pk int
		var name, typ string
		var dflt any
		must(t, rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk))
		if name == column {
			return true
		}
	}
	must(t, rows.Err())
	return false
}

func utc(year, month, day, hour, min int) time.Time {
	return time.Date(year, time.Month(month), day, hour, min, 0, 0, time.UTC)
}

func insertOccurrenceRow(t *testing.T, db *sql.DB, q *DBQueue, id, schedID, status, skipReason, owner, jobID string, tick, created time.Time) {
	t.Helper()
	must(t, err2(db.Exec(fmt.Sprintf(`INSERT INTO %s
		(occurrence_id, schedule_id, scheduled_tick, status, skip_reason, claim_owner, claim_fence, created_at, enqueued_job_id)
		VALUES ($1,$2,$3,$4,$5,$6,1,$7,$8)`, q.schedulerOccurrencesTable()),
		id, schedID, tick, status, skipReason, owner, created, jobID)))
}

func assertOccurrenceCount(t *testing.T, db *sql.DB, q *DBQueue, id string, want int) {
	t.Helper()
	var count int
	must(t, db.QueryRow("SELECT COUNT(*) FROM "+q.schedulerOccurrencesTable()+" WHERE occurrence_id=$1", id).Scan(&count))
	wantEq(t, count, want, "occurrence "+id)
}

func TestPG_TinyIntervalSkipsNotWedges(t *testing.T) {
	db := pgtest.DB(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "tiny", LeaseDuration: time.Minute})
	base := utc(2026, 7, 18, 12, 0)
	must(t, s.Every("a-tiny", time.Second).Job("tiny", nil).RegisterAt(base.Add(-time.Second)))
	must(t, s.Every("digest", time.Minute).Job("digest", nil).RegisterAt(base))
	must(t, err2(db.Exec("UPDATE "+q.schedulerSchedulesTable()+" SET interval_ns=1 WHERE id=$1", "a-tiny")))
	must(t, s.RunOnce(context.Background(), base.Add(time.Minute+time.Microsecond)))
	var digest int
	must(t, db.QueryRow("SELECT COUNT(*) FROM "+q.qt()+" WHERE type=$1", "digest").Scan(&digest))
	wantEq(t, digest, 1)
}

func TestDurableIntervalFloor(t *testing.T) {
	s := dstScheduler(t, "floor")
	for _, d := range []time.Duration{time.Nanosecond, time.Microsecond, time.Millisecond - 1} {
		checkTrue(t, s.Every("tiny", d).Job("tiny", nil).Register() != nil, "Every(%s) registered", d)
	}
	must(t, s.Every("ok", time.Millisecond).Job("ok", nil).Register())
}

func TestDurableSchedulerHardeningDefaults(t *testing.T) {
	_, s := newDurableSched(t, sqltest.OpenMemory(t), DurableSchedulerConfig{})
	wantEq(t, s.occurrenceRetention, 30*24*time.Hour)
	wantEq(t, s.maxCatchUpOccurrences, 1000)
}

func TestCronFallBackFiresOnce(t *testing.T) {
	s := dstScheduler(t, "fallback")
	loc := mustVal(time.LoadLocation("America/New_York"))(t)
	must(t, s.Cron("night", "30 1 * * *").Job("job", nil).RegisterAt(time.Date(2026, 10, 31, 12, 0, 0, 0, loc)))
	must(t, s.RunOnce(context.Background(), utc(2026, 11, 1, 5, 30)))
	wantEq(t, len(pendingJobs(t, s.queue)), 1)
	drainPending(t, s.queue)
	must(t, s.RunOnce(context.Background(), utc(2026, 11, 1, 6, 30)))
	wantEq(t, len(pendingJobs(t, s.queue)), 0)
}

func assertNYCronFiresOnce(t *testing.T, s *DurableScheduler, name string, regAt, runAt time.Time) {
	t.Helper()
	loc := mustVal(time.LoadLocation("America/New_York"))(t)
	must(t, s.Cron(name, "0 2 * * *").Job("job", nil).RegisterAt(regAt.In(loc)))
	must(t, s.RunOnce(context.Background(), runAt.In(loc)))
	wantEq(t, len(pendingJobs(t, s.queue)), 1)
}

func TestCronSpringForwardFiresAtTransition(t *testing.T) {
	loc := mustVal(time.LoadLocation("America/New_York"))(t)
	assertNYCronFiresOnce(t, dstScheduler(t, "springfwd"), "early",
		time.Date(2026, 3, 7, 12, 0, 0, 0, loc), time.Date(2026, 3, 8, 8, 0, 0, 0, loc))
}

func wantFallBackSteps(t *testing.T, zone, spec string, base time.Time, want []int, steps ...time.Time) {
	t.Helper()
	s := dstScheduler(t, "fallback-steps")
	loc := mustVal(time.LoadLocation(zone))(t)
	must(t, s.Cron("night", spec).Job("job", nil).RegisterAt(base.In(loc)))
	counts := make([]int, 0, len(steps))
	for _, at := range steps {
		must(t, s.RunOnce(context.Background(), at))
		counts = append(counts, len(pendingJobs(t, s.queue)))
		drainPending(t, s.queue)
	}
	wantTrue(t, slices.Equal(counts, want), "counts=%v want=%v", counts, want)
}

func TestCronFallBackStepwiseScenarios(t *testing.T) {
	for _, sc := range []struct {
		name, zone, spec string
		base             time.Time
		want             []int
		steps            []time.Time
	}{
		{"two firing minutes in the repeated hour", "America/New_York", "0,30 1 * * *", utc(2026, 10, 31, 16, 0),
			[]int{1, 1, 0, 0, 1}, []time.Time{utc(2026, 11, 1, 5, 0), utc(2026, 11, 1, 5, 30), utc(2026, 11, 1, 6, 0), utc(2026, 11, 1, 6, 30), utc(2026, 11, 2, 6, 0)}},
		{"half-hour shift (Lord Howe)", "Australia/Lord_Howe", "0,30,45 1,2 * * *", utc(2026, 4, 4, 14, 10),
			[]int{1, 1, 0, 0, 1}, []time.Time{utc(2026, 4, 4, 14, 30), utc(2026, 4, 4, 14, 45), utc(2026, 4, 4, 15, 0), utc(2026, 4, 4, 15, 15), utc(2026, 4, 4, 15, 30)}},
	} {
		t.Run(sc.name, func(t *testing.T) { wantFallBackSteps(t, sc.zone, sc.spec, sc.base, sc.want, sc.steps...) })
	}
}

func TestCronFallBackTwoMinutesCatchUp(t *testing.T) {
	s := dstScheduler(t, "fallback-catchup")
	loc := mustVal(time.LoadLocation("America/New_York"))(t)
	must(t, s.Cron("night", "0,30 1 * * *").Job("job", nil).RegisterAt(time.Date(2026, 10, 31, 12, 0, 0, 0, loc)))
	must(t, s.RunOnce(context.Background(), utc(2026, 11, 1, 8, 0)))
	got := occurrenceStatuses(t, s.queue)
	wantTrue(t, got["enqueued"] == 1 && got["skipped"] == 1 && len(got) == 2, "occurrences=%v", got)
}

func TestCronSpringForwardHalfHourShift(t *testing.T) {
	wantFallBackSteps(t, "Australia/Lord_Howe", "15 2 * * *", utc(2026, 10, 3, 0, 0), []int{1, 0},
		utc(2026, 10, 3, 15, 30), utc(2026, 10, 3, 16, 0))
}

func TestDurableSchedulerEraserOrder(t *testing.T) {
	q, _ := newDurableSched(t, openDurableSchedulerDB(t), DurableSchedulerConfig{})
	pos := map[string]int{}
	for i, e := range datexport.AllErasers() {
		pos[e.Name] = i + 1
	}
	jobs := pos[datexport.ScopedName("queue_jobs", q.table)]
	schedules := pos[datexport.ScopedName("queue_scheduler_schedules", q.schedulerName("_scheduler_schedules"))]
	sweep := pos[datexport.ScopedName(schedulerJobSweepEraser, q.table)]
	wantTrue(t, jobs > 0 && schedules > 0 && sweep > schedules, "jobs=%d schedules=%d sweep=%d", jobs, schedules, sweep)
}

func waitPGLockWaiters(t *testing.T, db *sql.DB, n int) {
	t.Helper()
	for range 400 {
		var c int
		must(t, db.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE wait_event_type='Lock' AND datname=current_database()`).Scan(&c))
		if c >= n {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("never saw %d lock waiters", n)
}

func TestDurableSchedulerEraseRacingATick(t *testing.T) {
	ctx, db := context.Background(), pgtest.DB(t)
	db.SetMaxOpenConns(8)
	q := mustVal(NewDBQueue(db, WithWorkers(0)))(t)
	s := mustVal(NewDurableScheduler(q, DurableSchedulerConfig{}))(t)
	base := time.Now().UTC().Truncate(time.Minute).Add(-10 * time.Minute)
	must(t, s.Every("digest-u1", time.Minute).Job("digest", json.RawMessage(`{"email":"u1@example.com"}`)).UserID("u1").RegisterAt(base))
	now := base.Add(time.Minute)
	blocker := mustVal(db.BeginTx(ctx, nil))(t)
	defer blocker.Rollback()
	must(t, err2(blocker.Exec(`INSERT INTO queue_jobs (id, type, created_at, scheduled_at) VALUES ($1,'x',now(),now())`, stableOccurrenceID("digest-u1", now))))
	schedDone, eraseDone := make(chan error, 1), make(chan error, 1)
	go func() { schedDone <- s.RunOnce(ctx, now) }()
	waitPGLockWaiters(t, db, 1)
	go func() { _, err := framework.NewApp(framework.WithDB(db)).EraseUserData(ctx, "u1"); eraseDone <- err }()
	waitPGLockWaiters(t, db, 2)
	must(t, blocker.Rollback())
	must(t, <-schedDone)
	must(t, <-eraseDone)
	wantEq(t, countJobs(t, db, q.qt()), 0)
}

func TestFixedZoneFirstRunIsNotSkipped(t *testing.T) {
	s := newTZScheduler(t, "fixed")
	base := time.Date(2026, 1, 1, 3, 0, 0, 0, time.FixedZone("UTC-05", -5*3600))
	must(t, s.Cron("daily-fixed", "0 2 * * *").Job("job", nil).RegisterAt(base))
	for _, tick := range []time.Time{utc(2026, 1, 2, 2, 0), utc(2026, 1, 2, 7, 0)} {
		must(t, s.RunOnce(context.Background(), tick))
	}
	wantEq(t, len(pendingJobs(t, s.queue)), 1)
}

func TestDurableSchedulerWatermarkCASUsesVersionNotTimestamps(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "replica-a", LeaseDuration: time.Minute})
	base := time.Date(2026, 7, 18, 12, 0, 0, 123456789, time.UTC)
	must(t, s.Every("digest", time.Minute).Job("digest", nil).RegisterAt(base))
	s.beforeOccurrenceCommit = func() {
		_, err := db.Exec("UPDATE "+q.schedulerSchedulesTable()+" SET updated_at=$1 WHERE id=$2", base.Truncate(time.Second), "digest")
		checkEq(t, err, nil)
	}
	must(t, s.RunOnce(context.Background(), base.Add(time.Minute)))
	wantEq(t, len(pendingJobs(t, q)), 1)
	var version int64
	must(t, db.QueryRow("SELECT version FROM "+q.schedulerSchedulesTable()+" WHERE id=$1", "digest").Scan(&version))
	wantEq(t, version, int64(1))
}

func TestDurableSchedulerHookPanicLogsAndCommits(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "hook-panic", LeaseDuration: time.Minute})
	base := utc(2026, 7, 18, 12, 0)
	must(t, s.Every("digest", time.Minute).Job("send-digest", nil).RegisterAt(base))
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	s.beforeOccurrenceCommit = func() { panic("hook boom") }
	must(t, s.RunOnce(context.Background(), base.Add(time.Minute)))
	wantEq(t, len(pendingJobs(t, q)), 1)
	wantEq(t, occurrenceStatuses(t, q)["enqueued"], 1)
	wantContains(t, buf.String(), "hook boom")
}

func TestDurableSchedulerMigratesExistingSchedulesTableVersion(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q := newDurableTestQueue(t, db)
	must(t, err2(db.Exec(fmt.Sprintf(`CREATE TABLE %s (id TEXT PRIMARY KEY, job_type TEXT NOT NULL, payload TEXT NOT NULL, interval_ns BIGINT NOT NULL DEFAULT 0, cron_spec TEXT NOT NULL DEFAULT '', next_run DATETIME NOT NULL, updated_at DATETIME NOT NULL)`, q.schedulerSchedulesTable()))))
	_ = mustVal(NewDurableScheduler(q, DurableSchedulerConfig{}))(t)
	wantTrue(t, scanForColumn(t, db, q.schedulerSchedulesTable(), "version"), "missing version column")
}

func TestDurableSchedulerRetentionPrunesOnlySafeOldOccurrences(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "replica-a", LeaseDuration: time.Minute, OccurrenceRetention: 24 * time.Hour})
	ctx, now := context.Background(), utc(2026, 7, 18, 12, 0)
	must(t, q.Enqueue(ctx, Job{ID: "done-job", Type: "test"}))
	claimed := mustVal(q.Dequeue(ctx))(t)
	wantEq(t, claimed.ID, "done-job")
	must(t, q.Ack(ctx, claimed))
	must(t, q.Enqueue(ctx, Job{ID: "live-job", Type: "test"}))
	old, recent := now.Add(-48*time.Hour), now.Add(-time.Hour)
	insertOccurrenceRow(t, db, q, "old-skipped", "digest", "skipped", "", "replica-a", "", old, old)
	insertOccurrenceRow(t, db, q, "old-live", "digest", "enqueued", "", "replica-a", "live-job", old.Add(time.Minute), old)
	insertOccurrenceRow(t, db, q, "old-done", "digest", "enqueued", "", "replica-a", "done-job", old.Add(2*time.Minute), old)
	insertOccurrenceRow(t, db, q, "recent-skipped", "digest", "skipped", "", "replica-a", "", recent, recent)
	must(t, s.RunOnce(ctx, now))
	got := sqltest.Column(t, db, "SELECT occurrence_id FROM "+q.schedulerOccurrencesTable()+" ORDER BY occurrence_id")
	wantTrue(t, slices.Equal(got, []string{"old-live", "recent-skipped"}), "retained=%v", got)
}

func TestDurableSchedulerCreatesScheduleJobIndex(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q, _ := newDurableSched(t, db, DurableSchedulerConfig{})
	var sqlText string
	must(t, db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='index' AND name=$1`, q.table+"_scheduler_occurrences_schedule_job_idx").Scan(&sqlText))
}

func TestDurableSchedulerBoundsCatchUp(t *testing.T) {
	const limit = 8
	base, now := utc(2020, 1, 1, 0, 0), utc(2020, 1, 1, 0, 0).Add(6*365*24*time.Hour)
	for _, tc := range []struct {
		name  string
		build func(*DurableScheduler) *DurableScheduleBuilder
	}{
		{"interval", func(s *DurableScheduler) *DurableScheduleBuilder { return s.Every("bounded", time.Millisecond) }},
		{"cron", func(s *DurableScheduler) *DurableScheduleBuilder { return s.Cron("bounded", "* * * * *") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := sqltest.OpenMemory(t)
			q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "bounded", LeaseDuration: time.Minute, MaxCatchUpOccurrences: limit})
			must(t, tc.build(s).Job("bounded", nil).RegisterAt(base))
			must(t, s.RunOnce(context.Background(), now))
			var occ int
			must(t, db.QueryRow("SELECT COUNT(*) FROM "+q.schedulerOccurrencesTable()).Scan(&occ))
			wantEq(t, occ, limit)
			var raw any
			must(t, db.QueryRow("SELECT MAX(scheduled_tick) FROM "+q.schedulerOccurrencesTable()).Scan(&raw))
			newest := mustVal(query.ParseDBTime(raw))(t)
			wantTrue(t, now.Sub(newest) <= time.Minute, "newest=%v", newest)
		})
	}
}

func TestOccurrenceRetentionDisableAndCadence(t *testing.T) {
	db := sqltest.OpenMemory(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "retention", OccurrenceRetention: 24 * time.Hour})
	ctx, now := context.Background(), utc(2026, 7, 18, 12, 0)
	must(t, s.sweepOccurrences(ctx, now))
	insertOccurrenceRow(t, db, q, "after-sweep", "bounded", "skipped", "missed", "retention", "", now.Add(-48*time.Hour), now.Add(-48*time.Hour))
	must(t, s.sweepOccurrences(ctx, now.Add(time.Minute)))
	assertOccurrenceCount(t, db, q, "after-sweep", 1)
	must(t, s.sweepOccurrences(ctx, now.Add(time.Hour)))
	assertOccurrenceCount(t, db, q, "after-sweep", 0)
	disabled := mustVal(NewDurableScheduler(q, DurableSchedulerConfig{OwnerID: "disabled", OccurrenceRetention: -1}))(t)
	insertOccurrenceRow(t, db, q, "disabled", "bounded", "skipped", "missed", "retention", "", now.Add(-48*time.Hour), now.Add(-48*time.Hour))
	must(t, disabled.sweepOccurrences(ctx, now.Add(24*time.Hour)))
	assertOccurrenceCount(t, db, q, "disabled", 1)
}

func TestPG_SchedulerLongTableName(t *testing.T) {
	for _, n := range []int{45, 63} {
		t.Run(fmt.Sprintf("len%d", n), func(t *testing.T) {
			db := pgtest.DB(t)
			q := mustVal(NewDBQueue(db, WithTable(strings.Repeat("q", n))))(t)
			s := mustVal(NewDurableScheduler(q, DurableSchedulerConfig{OwnerID: "long", LeaseDuration: time.Minute}))(t)
			base := utc(2026, 7, 18, 12, 0)
			must(t, s.Every("digest", time.Minute).Job("digest", nil).RegisterAt(base))
			must(t, s.RunOnce(context.Background(), base.Add(time.Minute+time.Microsecond)))
			wantEq(t, len(pendingJobs(t, q)), 1)
			var tables, indexes int
			must(t, db.QueryRow(`SELECT COUNT(*) FROM pg_tables WHERE schemaname = current_schema() AND tablename LIKE 'qqq%'`).Scan(&tables))
			wantEq(t, tables, 4)
			must(t, db.QueryRow(`SELECT COUNT(*) FROM pg_indexes WHERE schemaname = current_schema() AND tablename = $1`, q.schedulerName("_scheduler_occurrences")).Scan(&indexes))
			wantEq(t, indexes, 4)
		})
	}
}

func TestSchedulerNamesOnPostgres(t *testing.T) {
	names := func(n int) (string, []string) {
		q := &DBQueue{table: strings.Repeat("q", n), dialect: dialectPostgres}
		out := make([]string, len(schedulerSuffixes))
		for i, s := range schedulerSuffixes {
			out[i] = q.schedulerName(s)
		}
		return q.table, out
	}
	table, got := names(30)
	for i, s := range schedulerSuffixes {
		checkEq(t, got[i], pgCut(table+s), s)
	}
	table, got = names(45)
	for i, s := range schedulerSuffixes[:3] {
		checkEq(t, got[i], pgCut(table+s), s)
	}
	for i, s := range schedulerSuffixes[3:] {
		checkTrue(t, got[3+i] != pgCut(table+s), "index %s collided", s)
	}
	for n := 1; n <= 80; n++ {
		table, got := names(n)
		seen := map[string]bool{pgCut(table): true}
		for i, name := range got {
			checkTrue(t, len(name) <= maxIdentLen && !seen[name], "len=%d %s=%q", n, schedulerSuffixes[i], name)
			seen[name] = true
		}
	}
	q := &DBQueue{table: strings.Repeat("q", 63), dialect: dialectSQLite}
	checkEq(t, q.schedulerName("_scheduler_leases"), q.table+"_scheduler_leases")
}

func TestDurableSchedulerSkipsTickWhilePriorOccurrenceIsActive(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "replica-a", LeaseDuration: 5 * time.Minute})
	ctx, base := context.Background(), utc(2026, 7, 18, 12, 0)
	must(t, s.Every("digest", time.Minute).Job("digest", nil).RegisterAt(base))
	must(t, s.RunOnce(ctx, base.Add(time.Minute)))
	first := pendingJobs(t, q)
	wantEq(t, len(first), 1)
	must(t, s.RunOnce(ctx, base.Add(2*time.Minute)))
	wantEq(t, len(pendingJobs(t, q)), 1)
	var reason string
	must(t, db.QueryRow("SELECT skip_reason FROM "+q.schedulerOccurrencesTable()+" WHERE schedule_id=$1 AND status='skipped'", "digest").Scan(&reason))
	wantEq(t, reason, "overlap")
	claimed := mustVal(q.Dequeue(ctx))(t)
	wantEq(t, claimed.OccurrenceID, first[0].OccurrenceID)
	must(t, q.Ack(ctx, claimed))
	must(t, s.RunOnce(ctx, base.Add(3*time.Minute)))
	wantEq(t, len(pendingJobs(t, q)), 1)
}

func TestPG_CommitNeedsTheSameFenceAndAnUnexpiredLease(t *testing.T) {
	assertCommitRechecksLease(t, pgtest.DB)
}

func TestPG_DurableSchedulerVersionCASIgnoresTimestampRoundTrip(t *testing.T) {
	db := pgtest.DB(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "postgres-a", LeaseDuration: time.Minute})
	base := time.Date(2026, 7, 18, 12, 0, 0, 123456789, time.UTC)
	must(t, s.Every("digest", time.Minute).Job("digest", nil).RegisterAt(base))
	s.beforeOccurrenceCommit = func() {
		_, err := db.Exec("UPDATE "+q.schedulerSchedulesTable()+" SET updated_at=$1 WHERE id=$2", base.Truncate(time.Second), "digest")
		checkEq(t, err, nil)
	}
	must(t, s.RunOnce(context.Background(), base.Add(time.Minute+time.Microsecond)))
	wantEq(t, len(pendingJobs(t, q)), 1)
}

func TestPG_CronNonUTCTick(t *testing.T) {
	db := pgtest.DB(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "postgres-tz", LeaseDuration: time.Minute})
	loc := mustVal(time.LoadLocation("America/New_York"))(t)
	must(t, s.Cron("daily-local", "0 2 * * *").Job("job", nil).RegisterAt(time.Date(2026, 1, 15, 1, 0, 0, 0, loc)))
	must(t, s.RunOnce(context.Background(), time.Date(2026, 1, 15, 2, 0, 0, 0, loc).Add(time.Microsecond)))
	wantEq(t, len(pendingJobs(t, q)), 1)
}

func TestReplayedJobStillBlocksOverlap(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "replica-a", LeaseDuration: 5 * time.Minute, OccurrenceRetention: time.Hour})
	ctx, base := context.Background(), utc(2026, 7, 18, 12, 0)
	must(t, s.Every("digest", time.Minute).Job("digest", nil).MaxAttempts(1).RegisterAt(base))
	must(t, s.RunOnce(ctx, base.Add(time.Minute)))
	job := mustVal(q.Dequeue(ctx, "digest"))(t)
	must(t, q.Nack(ctx, job))
	later := base.Add(3 * time.Hour)
	must(t, s.sweepOccurrences(ctx, later))
	must(t, q.Replay(ctx, job.ID))
	must(t, s.RunOnce(ctx, later))
	wantEq(t, len(pendingJobs(t, q)), 1)
}

func TestDurableSchedulerReregisterFencesStaleDefinition(t *testing.T) {
	db := sqltest.OpenMemory(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "sqlite-owner", LeaseDuration: time.Minute})
	base := utc(2026, 7, 18, 12, 0)
	must(t, s.Every("digest", time.Minute).Job("old-definition", nil).RegisterAt(base))
	s.beforeOccurrenceCommit = func() {
		s.beforeOccurrenceCommit = nil
		must(t, s.Every("digest", time.Minute).Job("new-definition", nil).RegisterAt(base))
	}
	due := base.Add(time.Minute)
	must(t, s.RunOnce(context.Background(), due))
	wantEq(t, len(pendingJobs(t, q)), 0)
	must(t, s.RunOnce(context.Background(), due))
	jobs := pendingJobs(t, q)
	wantTrue(t, len(jobs) == 1 && jobs[0].Type == "new-definition", "jobs=%+v", jobs)
}

func TestLeaseSkewStillFencesOldOwner(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q1, sA := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "skew-lagged", LeaseDuration: 30 * time.Second})
	_, sB := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "skew-ahead", LeaseDuration: 30 * time.Second})
	base := utc(2026, 8, 30, 9, 0)
	must(t, sA.Every("digest", time.Minute).Job("send-digest", nil).RegisterAt(base))
	paused, resume, firstDone := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	sA.beforeOccurrenceCommit = func() { close(paused); <-resume }
	go func() { firstDone <- sA.RunOnce(context.Background(), base.Add(time.Minute)) }()
	<-paused
	must(t, sB.RunOnce(context.Background(), base.Add(time.Minute+65*time.Second)))
	close(resume)
	must(t, <-firstDone)
	wantEq(t, len(pendingJobs(t, q1)), 1)
	wantEq(t, occurrenceStatuses(t, q1)["enqueued"], 1)
	var owner string
	var fence int64
	must(t, db.QueryRow("SELECT owner_id, fence FROM "+q1.schedulerLeaseTable()+" WHERE name=$1", durableSchedulerLeaseName).Scan(&owner, &fence))
	wantTrue(t, owner == "skew-ahead" && fence == 2, "lease=%s/%d", owner, fence)
	must(t, sA.RunOnce(context.Background(), base.Add(time.Minute+5*time.Second)))
	wantEq(t, len(pendingJobs(t, q1)), 1)
	wantEq(t, occurrenceStatuses(t, q1)["enqueued"], 1)
}

func TestLeaseStealFencesWithoutVersionBump(t *testing.T) {
	assertLeaseStealFencesAlone(t, openDurableSchedulerDB(t))
}

func TestCommitNeedsTheSameFenceAndAnUnexpiredLease(t *testing.T) {
	assertCommitRechecksLease(t, openDurableSchedulerDB)
}

func assertCommitRechecksLease(t *testing.T, open func(*testing.T) *sql.DB) {
	t.Helper()
	base := utc(2026, 8, 30, 9, 0)
	for name, change := range map[string]string{"fence": "SET fence=fence+1", "expired": "SET expires_at=$1"} {
		t.Run(name, func(t *testing.T) {
			q, s := newDurableSched(t, open(t), DurableSchedulerConfig{OwnerID: "recheck", LeaseDuration: 30 * time.Second})
			must(t, s.Every("digest", time.Minute).Job("send-digest", nil).RegisterAt(base))
			moved := false
			s.beforeOccurrenceCommit = func() {
				var args []any
				if name == "expired" {
					args = append(args, base)
				}
				must(t, err2(q.db.Exec("UPDATE "+q.schedulerLeaseTable()+" "+change, args...)))
				moved = true
			}
			must(t, s.RunOnce(context.Background(), base.Add(time.Minute)))
			wantTrue(t, moved, "seam never ran")
			checkEq(t, len(pendingJobs(t, q)), 0)
			checkEq(t, len(occurrenceStatuses(t, q)), 0)
		})
	}
}

func assertLeaseStealFencesAlone(t *testing.T, db *sql.DB) {
	t.Helper()
	q1, sA := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "steal-a", LeaseDuration: 30 * time.Second})
	_, sB := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "steal-b", LeaseDuration: 30 * time.Second})
	base := utc(2026, 8, 30, 9, 0)
	must(t, sA.Every("digest", time.Minute).Job("send-digest", nil).RegisterAt(base))
	stolen := false
	sA.beforeOccurrenceCommit = func() {
		_, owned, err := sB.acquireLease(context.Background(), base.Add(time.Minute+65*time.Second))
		wantTrue(t, err == nil && owned, "takeover=%v err=%v", owned, err)
		stolen = true
	}
	must(t, sA.RunOnce(context.Background(), base.Add(time.Minute)))
	wantTrue(t, stolen, "seam never ran")
	wantEq(t, len(pendingJobs(t, q1)), 0)
	wantEq(t, len(occurrenceStatuses(t, q1)), 0)
}

func seedHealthyAndPoisonSchedules(t *testing.T, db *sql.DB, q *DBQueue, s *DurableScheduler, now time.Time) {
	t.Helper()
	base := now.Add(-2 * time.Hour)
	must(t, s.Every("healthy", time.Hour).Job("healthy.job", nil).RegisterAt(base))
	must(t, s.Every("poison", time.Hour).Job("poison.job", nil).RegisterAt(base))
	must(t, err2(db.Exec(fmt.Sprintf("UPDATE %s SET next_run = '0000-00-00 00:00:00' WHERE id = 'poison'", q.schedulerSchedulesTable()))))
}

func TestCorruptRowDoesNotStopSchedules(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{})
	now := time.Now().UTC().Truncate(time.Second)
	seedHealthyAndPoisonSchedules(t, db, q, s, now)
	must(t, s.RunOnce(context.Background(), now))
	var fired int
	must(t, db.QueryRow(fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE type = 'healthy.job'", q.qt())).Scan(&fired))
	wantEq(t, fired, 1)
}

func TestStartSurvivesPoisonRowAndKeepsFiring(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{LeaseDuration: 300 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	seedHealthyAndPoisonSchedules(t, db, q, s, time.Now().UTC().Truncate(time.Second))
	startErr := make(chan error, 1)
	go func() { startErr <- s.Start(ctx) }()
	waitFor(t, func() bool {
		select {
		case err := <-startErr:
			t.Fatalf("Start exited: %v", err)
		default:
		}
		var n int
		must(t, db.QueryRow(fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE type = 'healthy.job'", q.qt())).Scan(&n))
		return n >= 1
	}, 5*time.Second, "healthy schedule fired")
	select {
	case err := <-startErr:
		t.Fatalf("Start exited after heartbeat: %v", err)
	case <-time.After(time.Second):
	}
	cancel()
}

func seedSkippedSpinDB(t *testing.T, db *sql.DB, owner string, base time.Time) (*DBQueue, *DurableScheduler) {
	t.Helper()
	q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: owner, LeaseDuration: 30 * time.Second})
	must(t, s.Every("broken", time.Second).Job("broken", nil).RegisterAt(base.Add(-time.Second)))
	must(t, s.Every("healthy", time.Minute).Job("healthy", nil).RegisterAt(base))
	must(t, err2(db.Exec("UPDATE "+q.schedulerSchedulesTable()+" SET interval_ns=1 WHERE id=$1", "broken")))
	return q, s
}

func TestSkippedScheduleDoesNotSpinStart(t *testing.T) {
	forBackendDBs(t, func(t *testing.T, db *sql.DB) {
		ctx, base := context.Background(), utc(2026, 7, 18, 12, 0)
		_, s := seedSkippedSpinDB(t, db, "spin", base)
		now, heartbeat := base.Add(30*time.Second), 10*time.Second
		must(t, s.RunOnce(ctx, now))
		checkEq(t, mustVal(s.nextWakeDelay(ctx, now, heartbeat))(t), heartbeat)
		checkEq(t, mustVal(s.nextWakeDelay(ctx, base.Add(55*time.Second), heartbeat))(t), 5*time.Second)
	})
}

func TestSkippedScheduleStartLoopWaitsHeartbeat(t *testing.T) {
	forBackendDBs(t, func(t *testing.T, db *sql.DB) {
		base := utc(2026, 7, 18, 12, 0)
		q, s := seedSkippedSpinDB(t, db, "spin-loop", base)
		q.now = func() time.Time { return base.Add(30 * time.Second) }
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		first, done := make(chan time.Duration, 1), make(chan error, 1)
		s.passDone = func(_ time.Time, delay time.Duration) {
			select {
			case first <- delay:
			default:
			}
			cancel()
		}
		go func() { done <- s.Start(ctx) }()
		delay := <-first
		must(t, <-done)
		checkEq(t, delay, 10*time.Second)
	})
}

func TestDurableSchedulerSQLiteVersionAndRetention(t *testing.T) {
	db := sqltest.OpenMemory(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "sqlite-owner", LeaseDuration: time.Minute, OccurrenceRetention: 24 * time.Hour})
	now := time.Date(2026, 7, 18, 12, 0, 0, 123456789, time.UTC)
	must(t, s.Every("digest", time.Minute).Job("digest", map[string]any{"tenant": "one"}).RegisterAt(now))
	s.beforeOccurrenceCommit = func() {
		_, err := db.Exec("UPDATE "+q.schedulerSchedulesTable()+" SET updated_at=$1 WHERE id=$2", now.Truncate(time.Second), "digest")
		checkEq(t, err, nil)
	}
	must(t, s.RunOnce(context.Background(), now.Add(time.Minute)))
	var version, jobs int
	must(t, db.QueryRow("SELECT version FROM "+q.schedulerSchedulesTable()+" WHERE id=$1", "digest").Scan(&version))
	wantEq(t, version, 1)
	must(t, db.QueryRow("SELECT COUNT(*) FROM "+q.qt()).Scan(&jobs))
	wantEq(t, jobs, 1)
	old := now.Add(-48 * time.Hour)
	insertOccurrenceRow(t, db, q, "old-skipped", "digest", "skipped", "catch-up-cap", "sqlite-owner", "", old, old)
	must(t, s.RunOnce(context.Background(), now.Add(time.Minute+defaultRetentionSweepPeriod)))
	assertOccurrenceCount(t, db, q, "old-skipped", 0)
}

func TestScheduleRejectsBadPayload(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload any
	}{
		{"unsupported", make(chan string)},
		{"raw", json.RawMessage(`{"broken":`)},
		{"bytes", []byte(`{"broken":`)},
		{"string", `{"broken":`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openDurableSchedulerDB(t)
			q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "bad-payload"})
			wantTrue(t, s.Every("bad-payload", time.Minute).Job("email", tc.payload).RegisterAt(utc(2026, 7, 28, 12, 0)) != nil, "accepted invalid payload")
			var count int
			must(t, db.QueryRow("SELECT COUNT(*) FROM "+q.schedulerSchedulesTable()).Scan(&count))
			wantEq(t, count, 0)
		})
	}
}

func TestScheduleStoresNilAsNull(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "nil-payload"})
	must(t, s.Every("nil-payload", time.Minute).Job("email", nil).RegisterAt(utc(2026, 7, 28, 12, 0)))
	var payload string
	must(t, db.QueryRow("SELECT payload FROM "+q.schedulerSchedulesTable()+" WHERE id=$1", "nil-payload").Scan(&payload))
	wantEq(t, payload, "null")
}

func TestDurableSchedulerReplicasEnqueueOneOccurrence(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q1, s1 := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "replica-a", LeaseDuration: time.Minute})
	_, s2 := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "replica-b", LeaseDuration: time.Minute})
	base := utc(2026, 7, 18, 12, 0)
	must(t, s1.Every("digest", time.Minute).Job("send-digest", nil).RegisterAt(base))
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, s := range []*DurableScheduler{s1, s2} {
		wg.Go(func() { errs <- s.RunOnce(context.Background(), base.Add(time.Minute)) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		checkEq(t, err, nil)
	}
	jobs := pendingJobs(t, q1)
	wantTrue(t, len(jobs) == 1 && jobs[0].OccurrenceID != "", "jobs=%+v", jobs)
	wantEq(t, occurrenceStatuses(t, q1)["enqueued"], 1)
}

func TestDurableSchedulerFencesPausedClaimantAfterLeaseHandoff(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q1, s1 := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "replica-a", LeaseDuration: 30 * time.Second})
	_, s2 := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "replica-b", LeaseDuration: 30 * time.Second})
	base := utc(2026, 7, 18, 12, 0)
	must(t, s1.Every("retention", time.Minute).Job("retain", nil).RegisterAt(base))
	paused, resume, firstDone := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	s1.beforeOccurrenceCommit = func() { close(paused); <-resume }
	go func() { firstDone <- s1.RunOnce(context.Background(), base.Add(time.Minute)) }()
	<-paused
	must(t, s2.RunOnce(context.Background(), base.Add(91*time.Second)))
	close(resume)
	must(t, <-firstDone)
	wantEq(t, len(pendingJobs(t, q1)), 1)
	wantEq(t, occurrenceStatuses(t, q1)["enqueued"], 1)
}

func TestDurableSchedulerRestartResumesPersistedWatermark(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q, first := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "before-restart", LeaseDuration: 10 * time.Second})
	ctx, base := context.Background(), utc(2026, 7, 18, 12, 0)
	must(t, first.Every("backup", time.Minute).Job("backup", nil).RegisterAt(base))
	must(t, first.RunOnce(ctx, base.Add(time.Minute)))
	firstJobs := pendingJobs(t, q)
	wantEq(t, len(firstJobs), 1)
	claimed := mustVal(q.Dequeue(ctx))(t)
	wantEq(t, claimed.OccurrenceID, firstJobs[0].OccurrenceID)
	must(t, q.Ack(ctx, claimed))
	restarted := mustVal(NewDurableScheduler(q, DurableSchedulerConfig{OwnerID: "after-restart", LeaseDuration: 10 * time.Second}))(t)
	must(t, restarted.Every("backup", time.Minute).Job("backup", nil).RegisterAt(base))
	must(t, restarted.RunOnce(ctx, base.Add(2*time.Minute)))
	jobs := pendingJobs(t, q)
	wantTrue(t, len(jobs) == 1 && jobs[0].OccurrenceID != firstJobs[0].OccurrenceID, "jobs=%+v", jobs)
}

func TestDurableSchedulerRecordsMissedTicksInsteadOfBursting(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "replica-a", LeaseDuration: time.Minute})
	base := utc(2026, 7, 18, 12, 0)
	must(t, s.Every("digest", time.Minute).Job("digest", nil).RegisterAt(base))
	must(t, s.RunOnce(context.Background(), base.Add(3*time.Minute)))
	wantEq(t, len(pendingJobs(t, q)), 1)
	st := occurrenceStatuses(t, q)
	wantTrue(t, st["skipped"] == 2 && st["enqueued"] == 1, "statuses=%v", st)
}

func TestDurableSchedulerMigratesExistingSchedulesTableTZ(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q := newDurableTestQueue(t, db)
	must(t, err2(db.Exec(`CREATE TABLE `+q.schedulerSchedulesTable()+` (id TEXT PRIMARY KEY, job_type TEXT NOT NULL, payload TEXT NOT NULL, interval_ns BIGINT NOT NULL DEFAULT 0, cron_spec TEXT NOT NULL DEFAULT '', next_run DATETIME NOT NULL, updated_at DATETIME NOT NULL)`)))
	_ = mustVal(NewDurableScheduler(q, DurableSchedulerConfig{}))(t)
	wantTrue(t, scanForColumn(t, db, q.schedulerSchedulesTable(), "tz"), "missing tz column")
	_ = mustVal(NewDurableScheduler(q, DurableSchedulerConfig{}))(t)
}

func TestDurableSchedulerFreshSchemaHasTZColumn(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q, _ := newDurableSched(t, db, DurableSchedulerConfig{})
	var found bool
	if err := db.QueryRow("SELECT COUNT(*) FROM pragma_table_info(?) WHERE name='tz'", strings.Trim(q.schedulerSchedulesTable(), `"`)).Scan(&found); err != nil && !errors.Is(err, sql.ErrNoRows) {
		found = scanForColumn(t, db, q.schedulerSchedulesTable(), "tz")
	}
	wantTrue(t, found, "fresh schema missing tz column")
}

func TestDurableSchedulerPersistsTZOnRegistration(t *testing.T) {
	db := sqltest.OpenMemory(t)
	q, first := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "first", LeaseDuration: time.Minute})
	loc := mustVal(time.LoadLocation("America/New_York"))(t)
	must(t, first.Cron("daily-local", "0 2 * * *").Job("digest", nil).RegisterAt(time.Date(2026, 1, 15, 1, 0, 0, 0, loc)))
	var tz string
	must(t, db.QueryRow("SELECT tz FROM "+q.schedulerSchedulesTable()+" WHERE id=$1", "daily-local").Scan(&tz))
	wantEq(t, tz, "America/New_York")
}

func TestDurableSchedulerPoisonedScheduleDoesNotKillOthers(t *testing.T) {
	db := openDurableSchedulerDB(t)
	q, s := newDurableSched(t, db, DurableSchedulerConfig{OwnerID: "isolated", LeaseDuration: time.Minute})
	base := utc(2026, 7, 18, 12, 0)
	must(t, s.Every("healthy", time.Minute).Job("healthy", nil).RegisterAt(base))
	must(t, err2(db.Exec("INSERT INTO "+q.schedulerSchedulesTable()+" (id, job_type, payload, interval_ns, cron_spec, tz, lane, priority, max_attempts, next_run, updated_at, version) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)",
		"poison", "poison-job", "null", 0, "not a cron", "", "", 0, 0, base.Add(time.Minute), base, 0)))
	must(t, s.RunOnce(context.Background(), base.Add(time.Minute)))
	jobs := pendingJobs(t, q)
	wantTrue(t, len(jobs) == 1 && jobs[0].Type == "healthy", "jobs=%+v", jobs)
}

func TestDurableSchedulerTZNameHelper(t *testing.T) {
	ny := mustVal(time.LoadLocation("America/New_York"))(t)
	wantEq(t, tzName(time.UTC), "")
	wantEq(t, tzName(nil), "")
	wantEq(t, tzName(time.FixedZone("UTC-05", -5*3600)), "")
	wantEq(t, tzName(ny), "America/New_York")
}

func TestDurableSchedulerLocationHelper(t *testing.T) {
	ny := mustVal(time.LoadLocation("America/New_York"))(t)
	wantEq(t, (&durableSchedule{}).location(), time.UTC)
	wantEq(t, (&durableSchedule{tz: "not-a-real-zone"}).location(), time.UTC)
	wantEq(t, (&durableSchedule{tz: "America/New_York"}).location().String(), ny.String())
}

func TestBoundedDueTicksCadenceChangeRecovery(t *testing.T) {
	base := utc(2026, 1, 15, 0, 0)
	sch := durableSchedule{id: "switch", cronSpec: "0 2 * * *", nextRun: base.Add(time.Minute)}
	ticks, nextRun, err := boundedDueTicks(sch, base.Add(time.Minute), 100)
	must(t, err)
	wantNext := utc(2026, 1, 15, 2, 0)
	wantTrue(t, len(ticks) == 0 && nextRun.Equal(wantNext), "ticks=%v next=%v", ticks, nextRun)
	ticks, _, err = boundedDueTicks(sch, wantNext, 100)
	must(t, err)
	wantTrue(t, len(ticks) == 1 && ticks[0].Equal(wantNext), "ticks=%v", ticks)
	ticks, _, err = boundedDueTicks(sch, utc(2026, 1, 15, 5, 0), 100)
	must(t, err)
	wantTrue(t, len(ticks) == 1 && ticks[0].Equal(wantNext), "late ticks=%v", ticks)
}

func TestBoundedDueTicksCronMatchesInScheduleLocation(t *testing.T) {
	_ = mustVal(time.LoadLocation("America/New_York"))(t)
	nextRun := utc(2026, 1, 15, 7, 0)
	sch := durableSchedule{id: "daily-local", cronSpec: "0 2 * * *", tz: "America/New_York", nextRun: nextRun}
	ticks, _, err := boundedDueTicks(sch, nextRun, 100)
	must(t, err)
	wantTrue(t, len(ticks) == 1 && ticks[0].Equal(nextRun), "ny ticks=%v", ticks)
	utcSch := sch
	utcSch.tz, utcSch.nextRun = "", utc(2026, 1, 15, 2, 0)
	ticks, _, err = boundedDueTicks(utcSch, utcSch.nextRun, 100)
	must(t, err)
	wantTrue(t, len(ticks) == 1 && ticks[0].Equal(utcSch.nextRun), "utc ticks=%v", ticks)
}

func TestCronNonUTCTick(t *testing.T) {
	loc := mustVal(time.LoadLocation("America/New_York"))(t)
	assertNYCronFiresOnce(t, newTZScheduler(t, "tz"), "daily-local",
		time.Date(2026, 1, 15, 1, 0, 0, 0, loc), time.Date(2026, 1, 15, 2, 0, 0, 0, loc))
}

func TestCadenceChangeKeepsFiring(t *testing.T) {
	s := newTZScheduler(t, "cadence")
	base := utc(2026, 1, 15, 0, 0)
	must(t, s.Every("switch", time.Minute).Job("job", nil).RegisterAt(base))
	must(t, s.Cron("switch", "0 2 * * *").Job("job", nil).RegisterAt(base))
	must(t, s.RunOnce(context.Background(), base.Add(time.Minute)))
	wantEq(t, len(pendingJobs(t, s.queue)), 0)
	must(t, s.RunOnce(context.Background(), utc(2026, 1, 15, 2, 0)))
	wantEq(t, len(pendingJobs(t, s.queue)), 1)
}

func TestRegisterKeepsUTCCron(t *testing.T) {
	s := newTZScheduler(t, "wall-clock")
	must(t, s.Cron("nightly", "0 2 * * *").Job("job", nil).Register())
	var tz string
	must(t, s.queue.db.QueryRow("SELECT tz FROM "+s.queue.schedulerSchedulesTable()+" WHERE id='nightly'").Scan(&tz))
	wantEq(t, tz, "")
	wantEq(t, tzName(time.Local), "")
}

func TestTZNamePersistsOnlyLoadableZones(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("no tzdata")
	}
	for loc, want := range map[*time.Location]string{time.UTC: "", time.Local: "", time.FixedZone("UTC-05", -5*3600): "", ny: "America/New_York"} {
		checkEq(t, tzName(loc), want)
	}
}
