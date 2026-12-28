//gofastr:test-reads queue.go

package queue

import (
	"bytes"
	"container/heap"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/core/tracing"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func TestNewDBQueue_TransientDialectProbeFailsClosed(t *testing.T) {
	sqltest.AssertTransientDialectProbeFailsClosed(t, func(_ context.Context, db *sql.DB) error {
		_, err := NewDBQueue(db)
		return err
	})
}

func waitFor(t *testing.T, fn func() bool, maxWait time.Duration, msg string) {
	t.Helper()
	for deadline := time.Now().Add(maxWait); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if fn() {
			return
		}
	}
	t.Fatalf("timed out: %s", msg)
}

func forBackendDBs(t *testing.T, assert func(t *testing.T, db *sql.DB)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) { assert(t, sqltest.OpenMemory(t)) })
	t.Run("postgres", func(t *testing.T) { assert(t, pgtest.DB(t)) })
}

func forBackendQueues(t *testing.T, opts []DBQueueOption, assert func(t *testing.T, db *sql.DB, q *DBQueue)) {
	t.Helper()
	forBackendDBs(t, func(t *testing.T, db *sql.DB) { assert(t, db, mustVal(NewDBQueue(db, opts...))(t)) })
}

func assertLogLine(t *testing.T, buf *bytes.Buffer, wantLevel, wantMsg string) {
	t.Helper()
	for line := range strings.SplitSeq(buf.String(), "\n") {
		if strings.Contains(line, "level="+wantLevel) && strings.Contains(line, wantMsg) {
			return
		}
	}
	t.Fatalf("missing log line level=%s msg=%q\n%s", wantLevel, wantMsg, buf.String())
}

func openDBQueueWithLogger(t *testing.T, workers int) (*sql.DB, *DBQueue, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	db := sqltest.OpenMemory(t)
	return db, mustVal(NewDBQueue(db, WithWorkers(workers), WithDBLogger(slog.New(slog.NewTextHandler(&buf, nil)))))(t), &buf
}

func newMemoryQueueWithLogger(workers int) (*MemoryQueue, *bytes.Buffer) {
	var buf bytes.Buffer
	return NewMemoryQueue(workers, WithLogger(slog.New(slog.NewTextHandler(&buf, nil)))), &buf
}

// --- mockRedis & noScripts ---

type mockRedis struct {
	lists  map[string][]string
	hashes map[string]map[string]string
	mu     sync.Mutex
}

func newMockRedis() *mockRedis {
	return &mockRedis{lists: make(map[string][]string), hashes: make(map[string]map[string]string)}
}

func toRedisStr(v any) string {
	switch val := v.(type) {
	case string:
		return val
	case []byte:
		return string(val)
	default:
		return fmt.Sprint(v)
	}
}

func (m *mockRedis) LPush(_ context.Context, key string, values ...any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, v := range values {
		m.lists[key] = append([]string{toRedisStr(v)}, m.lists[key]...)
	}
	return nil
}

func (m *mockRedis) RPop(_ context.Context, key string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	l := m.lists[key]
	if len(l) == 0 {
		return "", ErrRedisEmpty
	}
	m.lists[key] = l[:len(l)-1]
	return l[len(l)-1], nil
}

func (m *mockRedis) RPopHSet(_ context.Context, list, hash, field string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	l := m.lists[list]
	if len(l) == 0 {
		return "", ErrRedisEmpty
	}
	val := l[len(l)-1]
	m.lists[list] = l[:len(l)-1]
	if m.hashes[hash] == nil {
		m.hashes[hash] = make(map[string]string)
	}
	m.hashes[hash][field] = val
	return val, nil
}

func (m *mockRedis) HSet(_ context.Context, key string, values ...any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.hashes[key] == nil {
		m.hashes[key] = make(map[string]string)
	}
	for i := 0; i+1 < len(values); i += 2 {
		m.hashes[key][fmt.Sprint(values[i])] = toRedisStr(values[i+1])
	}
	return nil
}

func (m *mockRedis) HGet(_ context.Context, key, field string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if v, ok := m.hashes[key][field]; ok {
		return v, nil
	}
	return "", ErrRedisEmpty
}

func (m *mockRedis) HGetAll(_ context.Context, key string) (map[string]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]string, len(m.hashes[key]))
	maps.Copy(out, m.hashes[key])
	return out, nil
}

func (m *mockRedis) HDel(_ context.Context, key string, fields ...string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, f := range fields {
		delete(m.hashes[key], f)
	}
	return nil
}

func (m *mockRedis) LLen(_ context.Context, key string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return int64(len(m.lists[key])), nil
}

func (m *mockRedis) HDelIfEqual(_ context.Context, key, field, expect string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if v, ok := m.hashes[key][field]; !ok || v != expect {
		return false, nil
	}
	delete(m.hashes[key], field)
	return true, nil
}

func (m *mockRedis) MoveIfEqual(_ context.Context, key, field, expect, list, value string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if v, ok := m.hashes[key][field]; !ok || v != expect {
		return false, nil
	}
	m.lists[list] = append([]string{value}, m.lists[list]...)
	delete(m.hashes[key], field)
	return true, nil
}

func (m *mockRedis) Eval(_ context.Context, script string, keys []string, args ...any) (any, error) {
	if script == moveScript {
		return m.evalMove(keys, args)
	}
	if script != eraseScript || len(keys) != 6 || len(args) != 2 {
		return nil, fmt.Errorf("mockRedis: unknown script call")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	uid, dry := fmt.Sprint(args[0]), fmt.Sprint(args[1]) == "1"
	names := func(raw string) bool {
		var v map[string]json.RawMessage
		return json.Unmarshal([]byte(raw), &v) == nil && string(v["user_id"]) == uid
	}
	claimNames := func(raw string) bool {
		var e map[string]any
		_ = json.Unmarshal([]byte(raw), &e)
		job, _ := e["job"].(string)
		return names(job)
	}
	n := m.eraseHash(keys[0], names, dry) + m.eraseHash(keys[1], claimNames, dry)
	for _, key := range keys[2:] {
		n += m.eraseList(key, names, dry)
	}
	return n, nil
}

func (m *mockRedis) eraseHash(key string, names func(string) bool, dry bool) (n int64) {
	for f, raw := range m.hashes[key] {
		if !names(raw) {
			continue
		}
		n++
		if !dry {
			delete(m.hashes[key], f)
		}
	}
	return n
}

func (m *mockRedis) eraseList(key string, names func(string) bool, dry bool) int64 {
	kept := slices.DeleteFunc(slices.Clone(m.lists[key]), names)
	n := len(m.lists[key]) - len(kept)
	if !dry {
		m.lists[key] = kept
	}
	return int64(n)
}

type noScripts struct{}

func (noScripts) Eval(context.Context, string, []string, ...any) (any, error) {
	panic("noScripts.Eval is never selected")
}

func (m *mockRedis) moveOne(kinds, src, dst, from, expect, to, value string) bool {
	if kinds[0] == 'h' {
		if v, held := m.hashes[src][from]; !held || v != expect {
			return false
		}
		delete(m.hashes[src], from)
	} else if j := slices.Index(m.lists[src], expect); j >= 0 {
		m.lists[src] = slices.Delete(slices.Clone(m.lists[src]), j, j+1)
	} else {
		return false
	}
	if kinds[1] == 'h' {
		if m.hashes[dst] == nil {
			m.hashes[dst] = make(map[string]string)
		}
		m.hashes[dst][to] = value
	} else {
		m.lists[dst] = append([]string{value}, m.lists[dst]...)
	}
	return true
}

func (m *mockRedis) evalMove(keys []string, args []any) (any, error) {
	if len(keys) != 2 || len(args) < 1 || (len(args)-1)%4 != 0 {
		return nil, fmt.Errorf("mockRedis: bad move script call")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	kinds := fmt.Sprint(args[0])
	var n int64
	for i := 1; i < len(args); i += 4 {
		if m.moveOne(kinds, keys[0], keys[1], fmt.Sprint(args[i]), fmt.Sprint(args[i+1]), fmt.Sprint(args[i+2]), fmt.Sprint(args[i+3])) {
			n++
		}
	}
	return n, nil
}

func (m *mockRedis) Del(_ context.Context, keys ...string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, k := range keys {
		delete(m.lists, k)
		delete(m.hashes, k)
	}
	return nil
}

// --- Core Memory & Redis queue tests ---

func TestEnqueueAndHandlerExecution(t *testing.T) {
	q := NewMemoryQueue(2)
	var executed atomic.Int32
	q.RegisterHandler("test", func(context.Context, Job) error { executed.Add(1); return nil })
	q.Start()
	must(t, q.Enqueue(context.Background(), Job{Type: "test", Payload: json.RawMessage(`{"hello":"world"}`)}))
	_ = q.Close()
	checkEq(t, executed.Load(), int32(1))
}

func TestMultipleWorkers(t *testing.T) {
	const numJobs = 100
	q := NewMemoryQueue(4)
	var executed atomic.Int32
	q.RegisterHandler("work", func(context.Context, Job) error { executed.Add(1); return nil })
	q.Start()
	for range numJobs {
		must(t, q.Enqueue(context.Background(), Job{Type: "work"}))
	}
	_ = q.Close()
	checkEq(t, executed.Load(), int32(numJobs))
}

func TestRetryOnFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := NewMemoryQueue(1)
		var attempts atomic.Int32
		q.RegisterHandler("retry-me", func(context.Context, Job) error {
			if a := attempts.Add(1); a < 3 {
				return fmt.Errorf("transient %d", a)
			}
			return nil
		})
		q.Start()
		must(t, q.Enqueue(context.Background(), Job{Type: "retry-me", MaxAttempts: 3}))
		waitFor(t, func() bool { return attempts.Load() >= 3 }, 5*time.Second, "3rd attempt")
		_ = q.Close()
		checkEq(t, attempts.Load(), int32(3))
	})
}

func TestMaxAttemptsExceeded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := NewMemoryQueue(1)
		var attempts atomic.Int32
		q.RegisterHandler("always-fail", func(context.Context, Job) error { attempts.Add(1); return errors.New("fail") })
		q.Start()
		must(t, q.Enqueue(context.Background(), Job{Type: "always-fail", MaxAttempts: 3}))
		waitFor(t, func() bool { return attempts.Load() >= 3 }, 5*time.Second, "MaxAttempts")
		_ = q.Close()
		checkEq(t, attempts.Load(), int32(3))
	})
}

func TestCloseDrainsPendingJobs(t *testing.T) {
	q, gate := NewMemoryQueue(2), make(chan struct{})
	var executed atomic.Int32
	q.RegisterHandler("slow", func(context.Context, Job) error { <-gate; executed.Add(1); return nil })
	q.Start()
	for range 10 {
		_ = q.Enqueue(context.Background(), Job{Type: "slow"})
	}
	close(gate)
	_ = q.Close()
	checkEq(t, executed.Load(), int32(10))
}

func TestEnqueueAfterClose(t *testing.T) {
	q := NewMemoryQueue(1)
	q.Start()
	_ = q.Close()
	checkEq(t, q.Enqueue(context.Background(), Job{Type: "test"}), ErrQueueClosed)
}

func TestJobPriorityOrdering(t *testing.T) {
	q, ctx := newTestMemQueue(t, 1), context.Background()
	for _, j := range []Job{{ID: "low", Type: "test", Priority: 1}, {ID: "high", Type: "test", Priority: 10}, {ID: "mid", Type: "test", Priority: 5}} {
		_ = q.Enqueue(ctx, j)
	}
	got := []string{mustVal(q.Dequeue(ctx))(t).ID, mustVal(q.Dequeue(ctx))(t).ID, mustVal(q.Dequeue(ctx))(t).ID}
	checkTrue(t, slices.Equal(got, []string{"high", "mid", "low"}), "got %v", got)
}

func TestSchedulerFiresAtInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := NewMemoryQueue(1)
		var executed atomic.Int32
		q.RegisterHandler("scheduled", func(context.Context, Job) error { executed.Add(1); return nil })
		q.Start()
		sched := NewScheduler(q)
		sched.Every(20*time.Millisecond).Job("scheduled", json.RawMessage(`{}`)).Register()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var wg sync.WaitGroup
		wg.Go(func() { sched.Start(ctx) })
		waitFor(t, func() bool { return executed.Load() >= 2 }, 5*time.Second, "2 firings")
		cancel()
		wg.Wait()
		_ = q.Close()
	})
}

func TestDequeueByType(t *testing.T) {
	q, ctx := newTestMemQueue(t, 1), context.Background()
	_ = q.Enqueue(ctx, Job{ID: "a", Type: "email"})
	_ = q.Enqueue(ctx, Job{ID: "b", Type: "sms"})
	_ = q.Enqueue(ctx, Job{ID: "c", Type: "email"})
	j1 := mustVal(q.Dequeue(ctx, "email"))(t)
	checkEq(t, j1.Type, "email")
	checkEq(t, j1.ID, "a")
	checkEq(t, mustVal(q.Dequeue(ctx, "email"))(t).ID, "c")
}

func TestRedisEnqueueDefaults(t *testing.T) {
	r, ctx := newMockRedis(), context.Background()
	must(t, newTestRedis(t, r, "test").Enqueue(ctx, Job{Type: "email", Payload: json.RawMessage(`{}`)}))
	var stored Job
	must(t, json.Unmarshal([]byte(mustVal(r.RPop(ctx, "test"))(t)), &stored))
	checkTrue(t, stored.ID != "" && !stored.CreatedAt.IsZero() && stored.MaxAttempts == 3, "%+v", stored)
}

func TestRedisAckRemovesOneJob(t *testing.T) {
	r, ctx := newMockRedis(), context.Background()
	q := newTestRedis(t, r, "test")
	_ = q.Enqueue(ctx, Job{ID: "job1", Type: "test"})
	_ = q.Enqueue(ctx, Job{ID: "job2", Type: "test"})
	job1, _ := mustVal(q.Dequeue(ctx))(t), mustVal(q.Dequeue(ctx))(t)
	must(t, q.Ack(ctx, job1))
	r.mu.Lock()
	_, has1 := r.hashes["test:processing"]["job1"]
	_, has2 := r.hashes["test:processing"]["job2"]
	r.mu.Unlock()
	checkTrue(t, !has1 && has2, "has1=%v has2=%v", has1, has2)
}

func TestRedisNackRetries(t *testing.T) {
	r, ctx := newMockRedis(), context.Background()
	q := newTestRedis(t, r, "test")
	_ = q.Enqueue(ctx, Job{ID: "retry1", Type: "test", MaxAttempts: 3})
	job := mustVal(q.Dequeue(ctx))(t)
	wantEq(t, job.ID, "retry1")
	must(t, q.Nack(ctx, job))
	var retried Job
	must(t, json.Unmarshal([]byte(mustVal(r.RPop(ctx, "test"))(t)), &retried))
	checkEq(t, retried.Attempts, 1)
	checkEq(t, retried.ID, "retry1")
}

func TestRedisNackMovesToDLQ(t *testing.T) {
	r, ctx := newMockRedis(), context.Background()
	q := newTestRedis(t, r, "test")
	_ = q.Enqueue(ctx, Job{ID: "dlq1", Type: "test", MaxAttempts: 1})
	must(t, q.Nack(ctx, mustVal(q.Dequeue(ctx))(t)))
	wantEq(t, redisListLen(r, "test:dead"), 1)
	var dlqJob Job
	must(t, json.Unmarshal([]byte(r.lists["test:dead"][0]), &dlqJob))
	checkEq(t, dlqJob.ID, "dlq1")
	checkEq(t, redisListLen(r, "test"), 0)
}

func TestRedisDequeueTypeFilter(t *testing.T) {
	q, ctx := newTestRedis(t, newMockRedis(), "test"), context.Background()
	_ = q.Enqueue(ctx, Job{ID: "a", Type: "email"})
	_ = q.Enqueue(ctx, Job{ID: "b", Type: "sms"})
	_ = q.Enqueue(ctx, Job{ID: "c", Type: "email"})
	checkEq(t, mustVal(q.Dequeue(ctx, "email"))(t).ID, "a")
	checkEq(t, mustVal(q.Dequeue(ctx, "email"))(t).ID, "c")
	checkEq(t, err2(q.Dequeue(ctx, "email")), ErrNoJob)
	checkEq(t, mustVal(q.Dequeue(ctx, "sms"))(t).ID, "b")
}

func TestRedisDequeueNoFilter(t *testing.T) {
	q, ctx := newTestRedis(t, newMockRedis(), "test"), context.Background()
	_ = q.Enqueue(ctx, Job{ID: "a", Type: "email"})
	_ = q.Enqueue(ctx, Job{ID: "b", Type: "sms"})
	checkEq(t, mustVal(q.Dequeue(ctx))(t).ID, "a")
}

func TestRedisClose(t *testing.T) {
	checkTrue(t, NewRedisQueue(newMockRedis(), "test").Close() == nil, "Close failed")
}

// --- Parity, wide numbers, docs, close, negative workers ---

func TestWideQueueNumbersParity(t *testing.T) {
	if strconv.IntSize < 64 {
		t.Skip("requires 64-bit ints")
	}
	wide := mustVal(strconv.Atoi("2147483648"))(t)
	for _, legacy := range []bool{false, true} {
		name := "fresh"
		if legacy {
			name = "upgraded"
		}
		t.Run(name, func(t *testing.T) {
			forBackendDBs(t, func(t *testing.T, db *sql.DB) { runWideQueueNumbers(t, db, wide, legacy) })
		})
	}
}

func runWideQueueNumbers(t *testing.T, db *sql.DB, wide int, legacy bool) {
	q, cfg := newDurableTestQueue(t, db), DurableSchedulerConfig{OwnerID: "wide-numbers"}
	sched := mustVal(NewDurableScheduler(q, cfg))(t)
	ctx, base := context.Background(), time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	if legacy {
		must(t, q.Enqueue(ctx, Job{ID: "old", Type: "old", Priority: 17, ScheduledAt: base}))
		if q.dialect == dialectPostgres {
			for _, ddl := range []string{
				"ALTER TABLE " + q.qt() + " ALTER COLUMN priority TYPE INTEGER, ALTER COLUMN attempts TYPE INTEGER, ALTER COLUMN max_attempts TYPE INTEGER",
				"ALTER TABLE " + q.schedulerSchedulesTable() + " ALTER COLUMN priority TYPE INTEGER, ALTER COLUMN max_attempts TYPE INTEGER",
			} {
				_ = mustVal(db.Exec(ddl))(t)
			}
		}
		q = newDurableTestQueue(t, db)
		sched = mustVal(NewDurableScheduler(q, cfg))(t)
		got := mustVal(q.Dequeue(ctx, "old"))(t)
		checkTrue(t, got.ID == "old" && got.Priority == 17 && got.Attempts == 1 && got.MaxAttempts == 3, "%+v", got)
	}
	t.Run("job", func(t *testing.T) {
		job := Job{ID: "wide", Type: "direct", Priority: wide, Attempts: wide, MaxAttempts: wide + 2, ScheduledAt: base}
		must(t, q.Enqueue(ctx, job))
		got := mustVal(q.Dequeue(ctx, job.Type))(t)
		checkTrue(t, got.ID == job.ID && got.Priority == wide && got.Attempts == wide+1 && got.MaxAttempts == wide+2, "%+v", got)
	})
	t.Run("schedule", func(t *testing.T) {
		must(t, sched.Every("wide", time.Minute).Job("scheduled", nil).Priority(-wide-1).MaxAttempts(wide).RegisterAt(base))
		must(t, sched.RunOnce(ctx, base.Add(time.Minute)))
		jobs := pendingJobs(t, q)
		checkTrue(t, len(jobs) == 1 && jobs[0].Type == "scheduled" && jobs[0].Priority == -wide-1 && jobs[0].MaxAttempts == wide, "%+v", jobs)
	})
}

type browsingQueue interface {
	Queue
	Browsable
	ReplayReporter
}

func assertSingleReplay(t *testing.T, q Queue, id string) {
	t.Helper()
	job := mustVal(q.Dequeue(t.Context()))(t)
	wantEq(t, job.ID, id)
	must(t, q.Ack(t.Context(), job))
	wantErrIs(t, err2(q.Dequeue(t.Context())), ErrNoJob)
}

func assertConcurrentReplayOnce(t *testing.T, ctx context.Context, q browsingQueue, jobID string) {
	t.Helper()
	const callers = 4
	start, results, errs := make(chan struct{}), make(chan bool, callers), make(chan error, callers)
	var wg sync.WaitGroup
	for range callers {
		wg.Go(func() {
			<-start
			ok, err := q.ReplayJob(ctx, jobID)
			if err != nil {
				errs <- err
				return
			}
			results <- ok
		})
	}
	close(start)
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent ReplayJob(%q): %v", jobID, err)
	}
	replayed := 0
	for ok := range results {
		if ok {
			replayed++
		}
	}
	checkEq(t, replayed, 1)
}

func TestBrowseAndReplayParityConcurrent(t *testing.T) {
	_, db := openDBQueue(t, 0)
	for name, q := range map[string]browsingQueue{
		"memory": NewMemoryQueue(0), "redis": NewRedisQueue(newMockRedis(), "parity"),
		"redis without scripts": NewRedisQueue(plainRedis{newMockRedis()}, "parity"), "sqlite": db,
	} {
		t.Run(name, func(t *testing.T) {
			defer q.Close()
			id := driveToFailure(t, q)
			results := make(chan bool, 2)
			replay := func() {
				ok, err := q.ReplayJob(t.Context(), id)
				if err != nil {
					t.Error(err)
				}
				results <- ok
			}
			go replay()
			replay()
			wantTrue(t, <-results != <-results, "exactly one caller must replay")
			assertSingleReplay(t, q, id)
		})
	}
}

func checkBrowseState(t *testing.T, ctx context.Context, q browsingQueue, step string, depth, dead int, failed []string) {
	t.Helper()
	var buf bytes.Buffer
	MetricsCollector(q, "l")(&buf)
	wantContains(t, buf.String(), fmt.Sprintf("queue_depth{lane=\"l\"} %d\n", depth))
	wantContains(t, buf.String(), fmt.Sprintf("queue_dead_letter_jobs{lane=\"l\"} %d\n", dead))
	checkEq(t, mustVal(q.Stats(ctx))(t)["failed"], dead, step)
	checkTrue(t, slices.Equal(jobIDs(mustVal(q.ListJobs(ctx, "failed", 10, 0))(t)), failed), "%s", step)
}

func runBrowseAndReplayScenario(t *testing.T, q browsingQueue) {
	ctx := context.Background()
	for _, id := range []string{"a", "b", "c"} {
		must(t, q.Enqueue(ctx, Job{ID: id, Type: "x", MaxAttempts: 1}))
		time.Sleep(5 * time.Millisecond)
	}
	must(t, q.Enqueue(ctx, Job{ID: "later", Type: "x", MaxAttempts: 1, ScheduledAt: time.Now().Add(time.Hour)}))
	checkBrowseState(t, ctx, q, "enqueued", 4, 0, nil)
	var nacked []string
	for range 2 {
		job := mustVal(q.Dequeue(ctx))(t)
		must(t, q.Nack(ctx, job))
		nacked = append([]string{job.ID}, nacked...)
		time.Sleep(20 * time.Millisecond)
	}
	checkBrowseState(t, ctx, q, "two failed", 2, 2, nacked)
	wantTrue(t, mustVal(q.ReplayJob(ctx, nacked[1]))(t), "first replay")
	checkBrowseState(t, ctx, q, "one replayed", 3, 1, nacked[:1])
	wantTrue(t, !mustVal(q.ReplayJob(ctx, nacked[1]))(t), "second replay")
	wantTrue(t, !mustVal(q.ReplayJob(ctx, "later"))(t), "pending replay")
	assertConcurrentReplayOnce(t, ctx, q, nacked[0])
}

func TestBrowseAndReplayParity(t *testing.T) {
	t.Run("memory", func(t *testing.T) { runBrowseAndReplayScenario(t, newTestMemQueue(t, 0)) })
	t.Run("redis", func(t *testing.T) { runBrowseAndReplayScenario(t, newTestRedis(t, newMockRedis(), "parity")) })
	t.Run("db", func(t *testing.T) {
		forBackendQueues(t, nil, func(t *testing.T, _ *sql.DB, q *DBQueue) { runBrowseAndReplayScenario(t, q) })
	})
}

func TestQueueCapabilityDocsMatchBackends(t *testing.T) {
	src := mustVal(parser.ParseFile(token.NewFileSet(), "queue.go", nil, parser.ParseComments))(t)
	for _, decl := range src.Decls {
		g, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range g.Specs {
			ts, ok := spec.(*ast.TypeSpec)
			if !ok || !slices.Contains([]string{"Browsable", "Replayable", "ReplayReporter"}, ts.Name.Name) {
				continue
			}
			for _, backend := range []string{"DBQueue", "MemoryQueue", "RedisQueue"} {
				checkTrue(t, strings.Contains(g.Doc.Text(), backend), "%s omits %s", ts.Name.Name, backend)
			}
			checkTrue(t, ts.Name.Name != "Browsable" || strings.Contains(g.Doc.Text(), "MemoryQueue and RedisQueue list dead-letter jobs only"), "Browsable scope")
		}
	}
}

func closeWithTimeout(t *testing.T, q *DBQueue, limit time.Duration) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- q.Close() }()
	err, ok := awaitErr(t, done, limit)
	wantTrue(t, ok, "Close blocked")
	must(t, err)
}

func TestCloseWithoutStartReturns(t *testing.T) {
	_, q := openDBQueue(t, 1)
	closeWithTimeout(t, q, 2*time.Second)
}

func TestCloseWithoutStartIsIdempotent(t *testing.T) {
	_, q := openDBQueue(t, 1)
	closeWithTimeout(t, q, 2*time.Second)
	closeWithTimeout(t, q, 2*time.Second)
}

func TestCloseAfterStartStillJoinsWorkers(t *testing.T) {
	_, q := openDBQueue(t, 1)
	q.Start(context.Background())
	time.Sleep(50 * time.Millisecond)
	closeWithTimeout(t, q, 10*time.Second)
	select {
	case <-q.stopped:
	default:
		t.Fatal("Close returned before workers finished")
	}
}

func TestNegativeWorkersKeepsDefault(t *testing.T) {
	_, q := openDBQueueOpts(t, WithWorkers(-1))
	wantEq(t, q.workers, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	q.Start(ctx)
	must(t, q.Close())
	_, q = openDBQueueOpts(t, WithWorkers(0))
	wantEq(t, q.workers, 0)
}

// --- Export, erase parity, F9/F17/F18 ---

func TestQueueExporterRegistered(t *testing.T) {
	idx := slices.IndexFunc(datexport.All(), func(ex datexport.DataExporter) bool { return ex.Name == "queue_jobs" })
	wantTrue(t, idx >= 0, "queue_jobs not registered")
	e := datexport.All()[idx]
	checkTrue(t, e.Source == "queue" && e.Table == "queue_jobs" && e.PrimaryKey == "id" && len(e.Columns) >= 11, "%+v", e)
}

func TestQueueJobsEraseParity(t *testing.T) {
	byName := map[string]datexport.DataEraser{}
	for _, e := range datexport.AllErasers() {
		byName[e.Name] = e
	}
	for _, ex := range datexport.All() {
		if ex.Source != "queue" {
			continue
		}
		e, ok := byName[ex.Name]
		checkTrue(t, ok && e.Table == ex.Table, "exporter %q table %q -> eraser %+v", ex.Name, ex.Table, e)
	}
}

func TestDeadJobsReachableByErasure(t *testing.T) {
	db, q := openDBQueue(t, 0)
	ctx := context.Background()
	must(t, q.Enqueue(ctx, Job{Type: "email.send", UserID: "u1", Payload: json.RawMessage(`{"email":"u1@example.com"}`), MaxAttempts: 1}))
	must(t, q.Nack(ctx, mustVal(q.Dequeue(ctx))(t)))
	_ = mustVal(framework.NewApp(framework.WithDB(db)).EraseUserData(ctx, "u1"))(t)
	wantEq(t, countJobs(t, db, "queue_jobs"), 0)
}

func TestJobExportKeepsState(t *testing.T) {
	_, q := openDBQueueOpts(t, WithWorkers(0))
	must(t, q.Enqueue(context.Background(), Job{ID: "mail", Type: "mail", OccurrenceID: "tick", UserID: "alice"}))
	_ = mustVal(q.db.Exec(`UPDATE queue_jobs SET last_error = 'retry', claim_token = 'lease', updated_at = created_at WHERE id = 'mail'`))(t)
	dir := t.TempDir()
	must(t, framework.NewApp(framework.WithDB(q.db)).ExportData(context.Background(), dir))
	var row map[string]any
	must(t, json.Unmarshal(mustVal(os.ReadFile(filepath.Join(dir, "queue_jobs.ndjson")))(t), &row))
	for _, col := range []string{"occurrence_id", "updated_at", "last_error", "claim_token"} {
		checkTrue(t, row[col] != nil && row[col] != "", "export lost %s", col)
	}
}

func TestRedisBrowsable_ListJobsAndStats(t *testing.T) {
	q, ctx := newTestRedis(t, newMockRedis(), "browse"), context.Background()
	checkEq(t, len(mustVal(q.ListJobs(ctx, "failed", 10, 0))(t)), 0)
	checkEq(t, mustVal(q.Stats(ctx))(t)["failed"], 0)
	_ = q.Enqueue(ctx, Job{ID: "dead-r1", Type: "email", MaxAttempts: 1})
	must(t, q.Nack(ctx, mustVal(q.Dequeue(ctx))(t)))
	jobs := mustVal(q.ListJobs(ctx, "failed", 10, 0))(t)
	wantEq(t, len(jobs), 1)
	checkEq(t, jobs[0].ID, "dead-r1")
	checkEq(t, mustVal(q.Stats(ctx))(t)["failed"], 1)
}

func TestRedisBrowsable_ListJobsLimit(t *testing.T) {
	q, ctx := newTestRedis(t, newMockRedis(), "browse2"), context.Background()
	for i := range 5 {
		_ = q.Enqueue(ctx, Job{ID: "dead-lim-" + string(rune('a'+i)), Type: "x", MaxAttempts: 1})
		must(t, q.Nack(ctx, mustVal(q.Dequeue(ctx))(t)))
	}
	checkEq(t, len(mustVal(q.ListJobs(ctx, "failed", 3, 0))(t)), 3)
}

func TestRedisBrowsable_ListJobsAllStatus(t *testing.T) {
	q, ctx := newTestRedis(t, newMockRedis(), "browse3"), context.Background()
	_ = q.Enqueue(ctx, Job{ID: "dead-all", Type: "x", MaxAttempts: 1})
	must(t, q.Nack(ctx, mustVal(q.Dequeue(ctx))(t)))
	for _, st := range []string{"", "all"} {
		checkEq(t, len(mustVal(q.ListJobs(ctx, st, 10, 0))(t)), 1, st)
	}
	for _, st := range []string{"pending", "bogus"} {
		checkEq(t, len(mustVal(q.ListJobs(ctx, st, 10, 0))(t)), 0, st)
	}
}

type failQueue struct{}

func (*failQueue) Enqueue(context.Context, Job) error              { return ErrQueueClosed }
func (*failQueue) Dequeue(context.Context, ...string) (Job, error) { return Job{}, ErrNoJob }
func (*failQueue) Ack(context.Context, Job) error                  { return nil }
func (*failQueue) Nack(context.Context, Job) error                 { return nil }
func (*failQueue) Close() error                                    { return nil }

func TestSchedulerEnqueueErrorLogsViaSlog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var buf bytes.Buffer
		sched := NewSchedulerWithLogger(&failQueue{}, slog.New(slog.NewTextHandler(&buf, nil)))
		sched.Every(50*time.Millisecond).Job("test-job", nil).Register()
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		sched.Start(ctx)
		out := buf.String()
		wantTrue(t, strings.Contains(out, "enqueue") || strings.Contains(out, "scheduler"), "logs=%q", out)
	})
}

func TestMemoryQueue_DefaultTimeout30s(t *testing.T) {
	checkEq(t, newTestMemQueue(t, 1).handlerTimeout, 30*time.Second)
}

func TestMemoryQueue_WithHandlerTimeout_SlowJobCompletes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q, done := newTestMemQueue(t, 1, WithHandlerTimeout(200*time.Millisecond)), make(chan struct{})
		q.RegisterHandler("slow", func(ctx context.Context, _ Job) error {
			select {
			case <-time.After(100 * time.Millisecond):
				close(done)
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		q.Start()
		must(t, q.Enqueue(context.Background(), Job{Type: "slow", MaxAttempts: 1}))
		select {
		case <-done:
		case <-time.After(500 * time.Millisecond):
			t.Fatal("handler did not complete")
		}
	})
}

func TestMemoryQueue_WithHandlerTimeout_ShortTimeoutCancels(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q, cancelled := newTestMemQueue(t, 1, WithHandlerTimeout(10*time.Millisecond)), make(chan struct{}, 1)
		q.RegisterHandler("long", func(ctx context.Context, _ Job) error {
			select {
			case <-time.After(100 * time.Millisecond):
				return nil
			case <-ctx.Done():
				select {
				case cancelled <- struct{}{}:
				default:
				}
				return ctx.Err()
			}
		})
		q.Start()
		must(t, q.Enqueue(context.Background(), Job{Type: "long", MaxAttempts: 1}))
		select {
		case <-cancelled:
		case <-time.After(500 * time.Millisecond):
			t.Fatal("handler was not cancelled")
		}
	})
}

// --- Gate, handler timeout, hang safety, lanes ---

func TestGateReleaseSurvivesShutdown(t *testing.T) {
	forBackendQueues(t, []DBQueueOption{WithWorkers(0)}, func(t *testing.T, db *sql.DB, q *DBQueue) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var calls atomic.Int32
		q.RegisterHandler("t", func(context.Context, Job) error { t.Error("gated job ran"); return nil })
		q.SetGate(func(string) bool {
			if calls.Add(1) == 1 {
				return true
			}
			cancel()
			return false
		})
		must(t, q.Enqueue(context.Background(), Job{ID: "j", Type: "t", MaxAttempts: 1}))
		q.workerLoop(ctx, "")
		var status string
		var attempts int
		must(t, db.QueryRow("SELECT status, attempts FROM "+q.qt()+" WHERE id = 'j'").Scan(&status, &attempts))
		wantTrue(t, status == "pending" && attempts == 0, "status=%q attempts=%d", status, attempts)
	})
}

func TestMemoryQueueGateDefersJob(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newTestMemQueue(t, 1)
		q.SetGate(func(string) bool { return false })
		var ran atomic.Int32
		q.RegisterHandler("gated", func(context.Context, Job) error { ran.Add(1); return nil })
		q.Start()
		must(t, q.Enqueue(context.Background(), Job{Type: "gated", Payload: json.RawMessage(`{}`)}))
		time.Sleep(200 * time.Millisecond)
		wantEq(t, ran.Load(), int32(0))
		q.SetGate(func(string) bool { return true })
		time.Sleep(300 * time.Millisecond)
		wantEq(t, ran.Load(), int32(1))
	})
}

func TestMemQueueGateDeferNoPanicOnClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := NewMemoryQueue(1)
		q.SetGate(func(string) bool { return false })
		var ran atomic.Int32
		q.RegisterHandler("gated", func(context.Context, Job) error { ran.Add(1); return nil })
		q.Start()
		must(t, q.Enqueue(context.Background(), Job{Type: "gated", Payload: json.RawMessage(`{}`)}))
		time.Sleep(150 * time.Millisecond)
		_ = q.Close()
		time.Sleep(150 * time.Millisecond)
		wantEq(t, ran.Load(), int32(0))
	})
}

func TestDBQueueGateDefersJob(t *testing.T) {
	_, q := openDBQueue(t, 1)
	q.SetGate(func(string) bool { return false })
	var ran atomic.Int32
	q.RegisterHandler("gated", func(context.Context, Job) error { ran.Add(1); return nil })
	ctx := context.Background()
	must(t, q.Enqueue(ctx, Job{Type: "gated", Payload: json.RawMessage(`{}`)}))
	q.Start(ctx)
	t.Cleanup(func() { _ = q.Close() })
	time.Sleep(200 * time.Millisecond)
	wantEq(t, ran.Load(), int32(0))
	q.SetGate(func(string) bool { return true })
	waitFor(t, func() bool { return ran.Load() == 1 }, 2*time.Second, "deferred job ran")
}

func TestDBQueueGateNoHotLoop(t *testing.T) {
	_, q := openDBQueue(t, 1)
	q.SetGate(func(string) bool { return false })
	q.RegisterHandler("gated", func(context.Context, Job) error { return nil })
	ctx := context.Background()
	must(t, q.Enqueue(ctx, Job{Type: "gated", Payload: json.RawMessage(`{}`), MaxAttempts: 3}))
	q.Start(ctx)
	t.Cleanup(func() { _ = q.Close() })
	time.Sleep(300 * time.Millisecond)
	jobs := mustVal(q.ListJobs(ctx, "", 10, 0))(t)
	wantEq(t, len(jobs), 1)
	wantTrue(t, jobs[0].Attempts <= 1, "attempts=%d", jobs[0].Attempts)
}

func TestDBQueueGateNoClaimChurn(t *testing.T) {
	_, q := openDBQueue(t, 1)
	ctx := context.Background()
	var ran atomic.Int32
	q.RegisterHandler("gated", func(context.Context, Job) error { ran.Add(1); return nil })
	q.SetGate(func(string) bool { return false })
	sched := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	for range 3 {
		must(t, q.Enqueue(ctx, Job{Type: "gated", Payload: json.RawMessage(`{}`), ScheduledAt: sched}))
	}
	q.Start(ctx)
	t.Cleanup(func() { _ = q.Close() })
	time.Sleep(300 * time.Millisecond)
	jobs := mustVal(q.ListJobs(ctx, "", 10, 0))(t)
	wantEq(t, len(jobs), 3)
	for _, j := range jobs {
		wantTrue(t, j.Attempts == 0 && j.ScheduledAt.Equal(sched), "churn %+v", j)
	}
	q.SetGate(func(string) bool { return true })
	waitFor(t, func() bool { return ran.Load() == 3 }, 2*time.Second, "3 deferred jobs ran")
}

func TestDBQueueGateConcurrentSetGate(t *testing.T) {
	_, q := openDBQueue(t, 1)
	ctx := context.Background()
	var ran atomic.Int32
	q.RegisterHandler("flap", func(context.Context, Job) error { ran.Add(1); return nil })
	q.Start(ctx)
	t.Cleanup(func() { _ = q.Close() })
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
				q.SetGate(func(string) bool { return true })
				q.SetGate(func(string) bool { return false })
				time.Sleep(time.Millisecond)
			}
		}
	}()
	for range 10 {
		must(t, q.Enqueue(ctx, Job{Type: "flap", Payload: json.RawMessage(`{}`)}))
	}
	time.Sleep(200 * time.Millisecond)
	close(stop)
	q.SetGate(func(string) bool { return true })
	waitFor(t, func() bool { return ran.Load() == 10 }, 2*time.Second, "10 runs")
}

func TestGateDeferNoStrand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newTestMemQueue(t, 1)
		var enabled atomic.Bool
		q.SetGate(func(string) bool { return enabled.Load() })
		var gatedRan atomic.Int32
		q.RegisterHandler("gated", func(context.Context, Job) error { gatedRan.Add(1); return nil })
		q.RegisterHandler("filler", func(context.Context, Job) error { return nil })
		for range 1024 {
			must(t, q.Enqueue(context.Background(), Job{Type: "filler", Payload: json.RawMessage(`{}`)}))
		}
		q.processJob(&runningJob{job: Job{Type: "gated", Payload: json.RawMessage(`{}`)}})
		time.Sleep(3 * gateDeferDelay)
		enabled.Store(true)
		q.Start()
		waitFor(t, func() bool { return gatedRan.Load() > 0 }, 5*time.Second, "gated job ran")
	})
}

func TestMemGateDeferredJobIsErased(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newTestMemQueue(t, 1)
		q.SetGate(func(string) bool { return false })
		var ran atomic.Int32
		q.RegisterHandler("mail", func(context.Context, Job) error { ran.Add(1); return nil })
		q.Start()
		must(t, q.Enqueue(context.Background(), userJob("g1", "u1")))
		time.Sleep(150 * time.Millisecond)
		wantEq(t, mustVal(q.eraseUser(context.Background(), "u1", false))(t), 1)
		q.SetGate(func(string) bool { return true })
		time.Sleep(300 * time.Millisecond)
		wantEq(t, ran.Load(), int32(0))
	})
}

func TestDBQueueHandlerTimeoutCancelsCtx(t *testing.T) {
	_, q := openDBQueueOpts(t, WithWorkers(1), WithDBHandlerTimeout(80*time.Millisecond))
	deadlineHonored := make(chan bool, 1)
	q.RegisterHandler("slow", func(ctx context.Context, _ Job) error {
		select {
		case <-ctx.Done():
			deadlineHonored <- true
		case <-time.After(3 * time.Second):
			deadlineHonored <- false
		}
		return ctx.Err()
	})
	must(t, q.Enqueue(context.Background(), Job{Type: "slow", Payload: json.RawMessage(`{}`)}))
	go q.Start(t.Context())
	select {
	case ok := <-deadlineHonored:
		wantTrue(t, ok, "handler ran past timeout")
	case <-time.After(2 * time.Second):
		t.Fatal("handler never observed timeout")
	}
}

func driveHungHandlerScenario(t *testing.T, enqueue func(context.Context, Job) error, register func(string, Handler)) {
	t.Helper()
	enter, release, okRan := make(chan struct{}), make(chan struct{}), make(chan struct{}, 1)
	entered := sync.OnceFunc(func() { close(enter) })
	register("stuck", func(context.Context, Job) error { entered(); <-release; return nil })
	register("ok", func(context.Context, Job) error { okRan <- struct{}{}; return nil })
	must(t, enqueue(context.Background(), Job{Type: "stuck", Payload: json.RawMessage(`{}`)}))
	select {
	case <-enter:
	case <-time.After(3 * time.Second):
		t.Fatal("stuck handler never started")
	}
	defer close(release)
	must(t, enqueue(context.Background(), Job{Type: "ok", Payload: json.RawMessage(`{}`)}))
	select {
	case <-okRan:
	case <-time.After(3 * time.Second):
		t.Fatal("unrelated job stalled behind hung handler")
	}
}

func TestHungHandlerCannotStallQueue(t *testing.T) {
	t.Run("dbqueue", func(t *testing.T) {
		_, q := openDBQueueOpts(t, WithWorkers(1), WithDBHandlerTimeout(100*time.Millisecond))
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(func() { cancel(); _ = q.Close() })
		q.Start(ctx)
		driveHungHandlerScenario(t, q.Enqueue, q.RegisterHandler)
	})
	t.Run("memoryqueue", func(t *testing.T) {
		q := newTestMemQueue(t, 1, WithHandlerTimeout(100*time.Millisecond))
		q.Start()
		driveHungHandlerScenario(t, q.Enqueue, q.RegisterHandler)
	})
}

func testLaneIsolation(t *testing.T, enqueue func(context.Context, Job) error, register func(string, Handler), start, cleanup func()) {
	t.Helper()
	bulkStarted, releaseBulk := make(chan struct{}), make(chan struct{})
	var urgentDone atomic.Int32
	register("bulk", func(context.Context, Job) error { close(bulkStarted); <-releaseBulk; return nil })
	register("urgent", func(context.Context, Job) error { urgentDone.Add(1); return nil })
	start()
	t.Cleanup(func() { close(releaseBulk); cleanup() })
	must(t, enqueue(context.Background(), Job{Type: "bulk"}))
	<-bulkStarted
	must(t, enqueue(context.Background(), Job{Type: "urgent", Lane: "high"}))
	waitFor(t, func() bool { return urgentDone.Load() == 1 }, 5*time.Second, "urgent job processed")
}

func TestLaneWorkersBeatBulkSaturation(t *testing.T) {
	_, q := openDBQueueOpts(t, WithWorkers(1), WithDBLaneWorkers("high", 1))
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	testLaneIsolation(t, q.Enqueue, q.RegisterHandler, func() { q.Start(ctx) }, func() { _ = q.Close() })
}

func TestMemoryLaneWorkerIsolates(t *testing.T) {
	q := NewMemoryQueue(1, WithLaneWorkers("high", 1))
	testLaneIsolation(t, q.Enqueue, q.RegisterHandler, q.Start, func() { _ = q.Close() })
}

func TestDBQueueLaneWorkerOnlyOwnLane(t *testing.T) {
	_, q := openDBQueueOpts(t, WithWorkers(0), WithDBLaneWorkers("high", 1))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var ran atomic.Int32
	q.RegisterHandler("work", func(context.Context, Job) error { ran.Add(1); return nil })
	q.Start(ctx)
	must(t, q.Enqueue(ctx, Job{ID: "def", Type: "work"}))
	must(t, q.Enqueue(ctx, Job{ID: "hi", Type: "work", Lane: "high"}))
	waitFor(t, func() bool { return ran.Load() == 1 }, 5*time.Second, "high lane ran")
	waitFor(t, func() bool { st, _ := q.Stats(ctx); return st["pending"] >= 1 }, 2*time.Second, "default stayed pending")
	_ = q.Close()
	wantEq(t, ran.Load(), int32(1))
}

func TestDBQueueLaneRoundTrip(t *testing.T) {
	_, q := openDBQueue(t, 0)
	ctx := context.Background()
	must(t, q.Enqueue(ctx, Job{ID: "default", Type: "x"}))
	must(t, q.Enqueue(ctx, Job{ID: "laned", Type: "x", Lane: "bulk"}))
	jobs := mustVal(q.ListJobs(ctx, "", 10, 0))(t)
	wantEq(t, len(jobs), 2)
	byID := map[string]string{jobs[0].ID: jobs[0].Lane, jobs[1].ID: jobs[1].Lane}
	checkEq(t, byID["default"], "")
	checkEq(t, byID["laned"], "bulk")
	j1, j2 := mustVal(q.Dequeue(ctx))(t), mustVal(q.Dequeue(ctx))(t)
	wantTrue(t, j1.ID == "default" && j1.Lane == "" && j2.ID == "laned" && j2.Lane == "bulk", "j1=%+v j2=%+v", j1, j2)
}

func TestDBQueueLaneColumnMigration(t *testing.T) {
	db, ctx := sqltest.OpenMemory(t), context.Background()
	_ = mustVal(db.Exec(`CREATE TABLE queue_jobs (
		id TEXT PRIMARY KEY, type TEXT NOT NULL, payload TEXT,
		priority INTEGER NOT NULL DEFAULT 0, attempts INTEGER NOT NULL DEFAULT 0,
		max_attempts INTEGER NOT NULL DEFAULT 3, created_at DATETIME NOT NULL,
		scheduled_at DATETIME NOT NULL, status TEXT NOT NULL DEFAULT 'pending', claimed_at DATETIME)`))(t)
	q := mustVal(NewDBQueue(db, WithWorkers(0)))(t)
	must(t, q.Enqueue(ctx, Job{Type: "x", Lane: "high"}))
	wantEq(t, mustVal(q.Dequeue(ctx))(t).Lane, "high")
	var colName string
	must(t, db.QueryRow("SELECT name FROM pragma_table_info('queue_jobs') WHERE name='lane'").Scan(&colName))
}

// --- Logging, metrics, stats, no-handler, settle/shutdown, regressions ---

type loggingQueue interface {
	Queue
	RegisterHandler(string, Handler)
}

func testQueueFailureLogs(t *testing.T, newQueue func(*testing.T) (loggingQueue, *bytes.Buffer, func(context.Context))) {
	t.Helper()
	for _, tc := range []struct {
		name, wantLevel, wantMsg string
		job                      Job
		err                      error
	}{
		{"handler failure", "WARN", "queue: handler failed", Job{Type: "flaky", MaxAttempts: 5}, errors.New("boom")},
		{"exhausted dead-letter", "ERROR", "queue: job dead-lettered", Job{Type: "doomed", MaxAttempts: 1}, errors.New("fatal")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q, buf, start := newQueue(t)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var attempts atomic.Int32
			q.RegisterHandler(tc.job.Type, func(context.Context, Job) error { attempts.Add(1); return tc.err })
			t.Cleanup(func() { _ = q.Close() })
			start(ctx)
			must(t, q.Enqueue(ctx, tc.job))
			waitFor(t, func() bool { return attempts.Load() >= 1 }, 5*time.Second, "handler called")
			must(t, q.Close())
			assertLogLine(t, buf, tc.wantLevel, tc.wantMsg)
		})
	}
}

func TestDBQueueLogsHandlerFailureAndDeadLetter(t *testing.T) {
	testQueueFailureLogs(t, func(t *testing.T) (loggingQueue, *bytes.Buffer, func(context.Context)) {
		_, q, buf := openDBQueueWithLogger(t, 1)
		return q, buf, q.Start
	})
}

func TestMemoryQueueLogsHandlerFailureAndDeadLetter(t *testing.T) {
	testQueueFailureLogs(t, func(*testing.T) (loggingQueue, *bytes.Buffer, func(context.Context)) {
		q, buf := newMemoryQueueWithLogger(1)
		return q, buf, func(context.Context) { q.Start() }
	})
}

func TestDeadLetterPanicPrivacy(t *testing.T) {
	handler := func(context.Context, Job) error { panic("private-marker") }
	check := func(t *testing.T, text string) {
		checkTrue(t, strings.Contains(text, "panicked (string)") && !strings.Contains(text, "private-marker"), "got %q", text)
	}
	checkBuf := func(t *testing.T, buf *bytes.Buffer) {
		assertLogLine(t, buf, "ERROR", "queue: job dead-lettered")
		for line := range strings.SplitSeq(buf.String(), "\n") {
			if strings.Contains(line, "queue: job dead-lettered") {
				check(t, line)
			}
		}
	}
	job := Job{Type: "report", MaxAttempts: 1}
	t.Run("memory", func(t *testing.T) {
		q, buf := newMemoryQueueWithLogger(1)
		q.RegisterHandler(job.Type, handler)
		q.Start()
		must(t, q.Enqueue(t.Context(), job))
		_ = q.Close()
		checkBuf(t, buf)
	})
	t.Run("database", func(t *testing.T) {
		db, q, buf := openDBQueueWithLogger(t, 1)
		q.RegisterHandler(job.Type, handler)
		q.Start(t.Context())
		defer q.Close()
		must(t, q.Enqueue(t.Context(), job))
		var lastError string
		waitFor(t, func() bool {
			return db.QueryRow("SELECT last_error FROM queue_jobs WHERE status='failed'").Scan(&lastError) == nil
		}, 5*time.Second, "dead-lettered")
		_ = q.Close()
		checkBuf(t, buf)
		check(t, lastError)
	})
}

type fakeBrowsable struct {
	stats JobStats
	err   error
}

func (*fakeBrowsable) ListJobs(context.Context, string, int, int) ([]Job, error) { return nil, nil }
func (f *fakeBrowsable) Stats(context.Context) (JobStats, error)                 { return f.stats, f.err }

func scrapeMetrics(b Browsable, lane string) string {
	var buf bytes.Buffer
	MetricsCollector(b, lane)(&buf)
	return buf.String()
}

func TestDeadLetterMetricCountsFailed(t *testing.T) {
	ctx, q := context.Background(), newDurableTestQueue(t, openDurableSchedulerDB(t))
	must(t, q.Enqueue(ctx, Job{ID: "j1", Type: "email", MaxAttempts: 1}))
	must(t, q.Nack(ctx, mustVal(q.Dequeue(ctx, "email"))(t)))
	wantContains(t, scrapeMetrics(q, "default"), `queue_dead_letter_jobs{lane="default"} 1`)
}

func TestQueueMetricsCollector(t *testing.T) {
	out := scrapeMetrics(&fakeBrowsable{stats: JobStats{"pending": 3, "failed": 1}}, "ingest")
	for _, want := range []string{
		"# HELP queue_depth Jobs waiting to be processed.", "# TYPE queue_depth gauge", `queue_depth{lane="ingest"} 3`,
		"# HELP queue_dead_letter_jobs Dead-lettered jobs the queue holds now.", "# TYPE queue_dead_letter_jobs gauge", `queue_dead_letter_jobs{lane="ingest"} 1`,
	} {
		wantContains(t, out, want)
	}
}

func TestQueueMetricsCollector_StatsError(t *testing.T) {
	checkEq(t, scrapeMetrics(&fakeBrowsable{err: errors.New("db is down")}, "ingest"), "")
}

func TestQueueMetricsCollector_MissingKeys(t *testing.T) {
	out := scrapeMetrics(&fakeBrowsable{stats: JobStats{}}, "ingest")
	wantContains(t, out, `queue_depth{lane="ingest"} 0`)
	wantContains(t, out, `queue_dead_letter_jobs{lane="ingest"} 0`)
}

func TestNoHandlerJobIsDeadLettered(t *testing.T) {
	forBackendQueues(t, []DBQueueOption{WithWorkers(0)}, func(t *testing.T, db *sql.DB, q *DBQueue) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		q.RegisterHandler("t", func(context.Context, Job) error { return nil })
		var claimed atomic.Int32
		q.afterClaim = func(Job) { claimed.Add(1); q.mu.Lock(); delete(q.handlers, "t"); q.mu.Unlock(); cancel() }
		must(t, q.Enqueue(context.Background(), Job{ID: "j", Type: "t", MaxAttempts: 5}))
		q.workerLoop(ctx, "")
		wantEq(t, claimed.Load(), int32(1))
		var status, lastError string
		must(t, db.QueryRow("SELECT status, COALESCE(last_error, '') FROM "+q.qt()+" WHERE id = 'j'").Scan(&status, &lastError))
		wantTrue(t, status == "failed" && strings.Contains(lastError, "no handler"), "status=%q err=%q", status, lastError)
		wantEq(t, onlyJob(t, q, "failed").ID, "j")
		must(t, q.Replay(context.Background(), "j"))
		wantEq(t, jobStatus(t, db, q.qt(), "j"), "pending")
	})
}

func TestStaleNoHandlerClaimLogsNothing(t *testing.T) {
	var logs bytes.Buffer
	db, q := openDBQueueOpts(t, WithWorkers(0), WithDBLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	q.RegisterHandler("t", func(context.Context, Job) error { return nil })
	q.afterClaim = func(Job) {
		q.mu.Lock()
		delete(q.handlers, "t")
		q.mu.Unlock()
		_, _ = db.Exec("UPDATE " + q.qt() + " SET claim_token = 'other' WHERE id = 'j'")
		cancel()
	}
	must(t, q.Enqueue(context.Background(), Job{ID: "j", Type: "t", MaxAttempts: 5}))
	q.workerLoop(ctx, "")
	checkTrue(t, !strings.Contains(logs.String(), "dead-lettered"), "logs=%s", logs.String())
	checkEq(t, jobStatus(t, db, q.qt(), "j"), "claimed")
}

func TestMemoryQueueOwnsPayload(t *testing.T) {
	ctx, q := context.Background(), newTestMemQueue(t, 0)
	p := json.RawMessage(`{"ok":true}`)
	must(t, q.Enqueue(ctx, Job{ID: "1", Payload: p}))
	p[2] = 'X'
	j := mustVal(q.Dequeue(ctx))(t)
	wantEq(t, string(j.Payload), `{"ok":true}`)
	j.Payload[2] = 'Y'
	must(t, q.Nack(ctx, j))
	wantEq(t, string(mustVal(q.Dequeue(ctx))(t).Payload), `{"ok":true}`)
}

func TestHeapPopReleasesPayload(t *testing.T) {
	h := &pendingHeap{}
	heap.Push(h, pendingJob{job: Job{Payload: json.RawMessage(`{}`)}})
	heap.Pop(h)
	wantTrue(t, h.items[:cap(h.items)][0].job.Payload == nil, "popped payload retained")
}

func TestAllStatusIncludesDeadJobs(t *testing.T) {
	q := newTestMemQueue(t, 0)
	q.retainDead(Job{ID: "1"})
	wantEq(t, len(mustVal(q.ListJobs(context.Background(), "all", 10, 0))(t)), 1)
}

func TestSettleSurvivesShutdown(t *testing.T) {
	for name, outcome := range map[string]error{"ack": nil, "nack": errors.New("boom")} {
		t.Run(name, func(t *testing.T) {
			db, q := openDBQueue(t, 1)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ran := make(chan struct{})
			q.RegisterHandler("work", func(context.Context, Job) error { cancel(); close(ran); return outcome })
			must(t, q.Enqueue(context.Background(), Job{Type: "work", Payload: json.RawMessage(`{}`), MaxAttempts: 3}))
			q.Start(ctx)
			select {
			case <-ran:
			case <-time.After(5 * time.Second):
				t.Fatal("handler never ran")
			}
			select {
			case <-q.stopped:
			case <-time.After(5 * time.Second):
				t.Fatal("workers never stopped")
			}
			var claimed int
			must(t, db.QueryRow("SELECT COUNT(*) FROM "+q.qt()+" WHERE status = 'claimed'").Scan(&claimed))
			wantEq(t, claimed, 0)
		})
	}
}

func TestShutdownBeforeStartRefundsClaim(t *testing.T) {
	forBackendQueues(t, []DBQueueOption{WithWorkers(0)}, func(t *testing.T, db *sql.DB, q *DBQueue) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var ran, claimed atomic.Int32
		q.RegisterHandler("t", func(ctx context.Context, _ Job) error { ran.Add(1); return ctx.Err() })
		q.afterClaim = func(Job) { claimed.Add(1); cancel() }
		must(t, q.Enqueue(context.Background(), Job{ID: "j", Type: "t", MaxAttempts: 1}))
		q.workerLoop(ctx, "")
		wantEq(t, claimed.Load(), int32(1))
		var status string
		var attempts int
		must(t, db.QueryRow("SELECT status, attempts FROM "+q.qt()+" WHERE id = 'j'").Scan(&status, &attempts))
		wantTrue(t, ran.Load() == 0 && status == "pending" && attempts == 0, "ran=%d status=%q attempts=%d", ran.Load(), status, attempts)
	})
}

func TestRetrySeesOriginalPayload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q, seen := newTestMemQueue(t, 1), make(chan string, 2)
		q.RegisterHandler("edit", func(_ context.Context, job Job) error {
			seen <- string(job.Payload)
			if job.Attempts == 0 {
				job.Payload[0] = '2'
				return context.Canceled
			}
			return nil
		})
		q.Start()
		must(t, q.Enqueue(context.Background(), Job{ID: "e", Type: "edit", Payload: []byte("1"), MaxAttempts: 2}))
		for range 2 {
			select {
			case got := <-seen:
				wantEq(t, got, "1")
			case <-time.After(time.Minute):
				t.Fatal("handler did not run")
			}
		}
	})
}

func TestReplayClearsDeadTail(t *testing.T) {
	q := newTestMemQueue(t, 0)
	q.retainDead(Job{ID: "d", Type: "x", Payload: []byte("secret")})
	must(t, q.Replay(context.Background(), "d"))
	q.deadMu.Lock()
	defer q.deadMu.Unlock()
	tail := q.dead[:cap(q.dead)]
	wantTrue(t, len(tail) == 0 || tail[0].job.Payload == nil, "dead payload retained")
}

func TestReplayKeepsRefailedDeadRecord(t *testing.T) {
	q, ctx := newTestMemQueue(t, 0), context.Background()
	q.retainDead(Job{ID: "d", Type: "x", MaxAttempts: 1})
	refailed := false
	q.replayEnqueued = func() {
		must(t, q.Nack(ctx, mustVal(q.Dequeue(ctx))(t)))
		refailed = true
	}
	must(t, q.Replay(ctx, "d"))
	wantTrue(t, refailed, "seam never ran")
	jobs := mustVal(q.ListJobs(ctx, "failed", 10, 0))(t)
	wantTrue(t, len(jobs) == 1 && jobs[0].ID == "d" && jobs[0].Attempts == 1, "%+v", jobs)
}

func TestDBListJobsAll(t *testing.T) {
	_, q := openDBQueue(t, 0)
	must(t, q.Enqueue(context.Background(), Job{ID: "p", Type: "x", MaxAttempts: 1}))
	wantEq(t, len(mustVal(q.ListJobs(context.Background(), "all", 10, 0))(t)), 1)
}

func TestFailureWithUnstorableErrorIsSettled(t *testing.T) {
	forBackendQueues(t, []DBQueueOption{WithWorkers(1)}, func(t *testing.T, _ *sql.DB, q *DBQueue) {
		attempts := make(chan int, 10)
		q.RegisterHandler("mail", func(_ context.Context, job Job) error {
			attempts <- job.Attempts
			return errors.New("provider answered \x00\xff")
		})
		must(t, q.Enqueue(t.Context(), Job{ID: "j1", Type: "mail", MaxAttempts: 2}))
		q.Start(t.Context())
		t.Cleanup(func() { _ = q.Close() })
		for want := 1; want <= 2; want++ {
			select {
			case got := <-attempts:
				wantEq(t, got, want)
			case <-time.After(5 * time.Second):
				t.Fatalf("attempt %d never ran", want)
			}
		}
		waitFor(t, func() bool { return onlyJob(t, q, "").Status == "failed" }, 5*time.Second, "failed")
		j := onlyJob(t, q, "")
		wantTrue(t, j.LastError != "" && textsafe.Storable(j.LastError), "lastError=%q", j.LastError)
	})
}

// --- Stats, bounded pages, gauges, scheduler validation ---

type queueBrowsable interface {
	Queue
	Browsable
}

func allThreeBackends(t *testing.T, redisName string) map[string]queueBrowsable {
	t.Helper()
	return map[string]queueBrowsable{
		"memory": newTestMemQueue(t, 0),
		"redis":  newTestRedis(t, newMockRedis(), redisName),
		"db":     newDurableTestQueue(t, openDurableSchedulerDB(t)),
	}
}

func TestQueueDepthMetricOnEveryBackend(t *testing.T) {
	ctx := context.Background()
	for name, q := range allThreeBackends(t, "depth") {
		t.Run(name, func(t *testing.T) {
			for _, job := range []Job{{Type: "a"}, {Type: "a"}, {Type: "a", ScheduledAt: time.Now().Add(time.Hour)}} {
				must(t, q.Enqueue(ctx, job))
			}
			wantContains(t, scrapeMetrics(q, name), `queue_depth{lane="`+name+`"} 3`)
		})
	}
}

type bareRedis struct{ RedisClient }

type rangeLog struct {
	ranges int
	whole  bool
	widest int64
}

func (l *rangeLog) note(start, stop int64) {
	l.ranges++
	if start >= 0 && stop < 0 {
		l.whole = true
		return
	}
	l.widest = max(l.widest, stop-start+1)
}

type countingLRange struct {
	RedisClient
	rangeLog
}

func (c *countingLRange) LRange(ctx context.Context, key string, start, stop int64) ([]string, error) {
	c.note(start, stop)
	return c.RedisClient.LRange(ctx, key, start, stop)
}

type lengthRedis struct {
	*mockRedis
	rangeLog
	between func()
}

func (c *lengthRedis) LRange(ctx context.Context, key string, start, stop int64) ([]string, error) {
	c.note(start, stop)
	out, err := c.mockRedis.LRange(ctx, key, start, stop)
	if c.between != nil {
		c.between()
	}
	return out, err
}

func seedDead(t *testing.T, client RedisClient, name string, n int) {
	t.Helper()
	for i := range n {
		must(t, client.LPush(context.Background(), name+":dead", string(mustJSON(t, Job{ID: fmt.Sprintf("d%d", i), Type: "a", Attempts: 1, MaxAttempts: 1}))))
	}
}

func TestRedisQueueCountsNeedLLEN(t *testing.T) {
	ctx, dead := context.Background(), 3*maxSkipDrain
	seed := func(t *testing.T, client RedisClient) *RedisQueue {
		q := newTestRedis(t, client, "depth-llen")
		for _, job := range []Job{{Type: "a"}, {Type: "a"}, {Type: "a", ScheduledAt: time.Now().Add(time.Hour)}} {
			must(t, q.Enqueue(ctx, job))
		}
		seedDead(t, client, "depth-llen", dead)
		return q
	}
	t.Run("client with LLEN", func(t *testing.T) {
		counting := &lengthRedis{mockRedis: newMockRedis()}
		q := seed(t, counting)
		out := scrapeMetrics(q, "r")
		wantContains(t, out, `queue_depth{lane="r"} 3`)
		wantContains(t, out, fmt.Sprintf(`queue_dead_letter_jobs{lane="r"} %d`, dead))
		wantEq(t, mustVal(q.Stats(ctx))(t)["failed"], dead)
		wantEq(t, counting.ranges, 0)
	})
	t.Run("client without LLEN", func(t *testing.T) {
		counting := &countingLRange{RedisClient: bareRedis{newMockRedis()}}
		q := seed(t, counting)
		wantEq(t, scrapeMetrics(q, "r"), "")
		stats, err := q.Stats(ctx)
		wantTrue(t, errors.Is(err, errNoListLength) && stats == nil, "stats=%v err=%v", stats, err)
		wantEq(t, counting.ranges, 0)
	})
}

func TestRedisQueueRequestPathsReadBoundedPages(t *testing.T) {
	ctx, dead := context.Background(), 3*maxSkipDrain
	wantReplayed := func(ok bool, err error) error {
		if err == nil && !ok {
			return errors.New("ReplayJob returned false")
		}
		return err
	}
	paths := map[string]func(*RedisQueue) error{
		"Stats":            func(q *RedisQueue) error { _, _ = q.Stats(ctx); return nil },
		"MetricsCollector": func(q *RedisQueue) error { _ = scrapeMetrics(q, "r"); return nil },
		"ListJobs":         func(q *RedisQueue) error { return err2(q.ListJobs(ctx, "failed", 50, 50)) },
		"ReplayJob newest": func(q *RedisQueue) error { return wantReplayed(q.ReplayJob(ctx, fmt.Sprintf("d%d", dead-1))) },
		"ReplayJob oldest": func(q *RedisQueue) error { return wantReplayed(q.ReplayJob(ctx, "d0")) },
		"ReplayJob absent": func(q *RedisQueue) error { return err2(q.ReplayJob(ctx, "nobody")) },
	}
	for name, run := range paths {
		for _, llen := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/llen=%v", name, llen), func(t *testing.T) {
				var client RedisClient
				var rl *rangeLog
				if llen {
					c := &lengthRedis{mockRedis: newMockRedis()}
					client, rl = c, &c.rangeLog
				} else {
					c := &countingLRange{RedisClient: bareRedis{newMockRedis()}}
					client, rl = c, &c.rangeLog
				}
				q := newTestRedis(t, client, "bounded")
				seedDead(t, client, "bounded", dead)
				must(t, run(q))
				wantTrue(t, !rl.whole && rl.widest <= maxSkipDrain+1, "whole=%v widest=%d", rl.whole, rl.widest)
			})
		}
	}
}

func TestRedisReplayRestartsWhenTheDeadListShifts(t *testing.T) {
	ctx, dead := context.Background(), 3*maxSkipDrain
	setup := func(t *testing.T) (*lengthRedis, *RedisQueue) {
		c := &lengthRedis{mockRedis: newMockRedis()}
		q := newTestRedis(t, c, "shift")
		seedDead(t, c, "shift", dead)
		return c, q
	}
	dropHead := func(c *lengthRedis) {
		if head, _ := c.mockRedis.LRange(ctx, "shift:dead", 0, 0); len(head) == 1 {
			_, _ = c.LRem(ctx, "shift:dead", 1, head[0])
		}
	}
	t.Run("one shift", func(t *testing.T) {
		c, q := setup(t)
		target := fmt.Sprintf("d%d", dead-1-deadScanFirst)
		c.between = func() {
			if c.ranges == 1 {
				dropHead(c)
			}
		}
		wantTrue(t, mustVal(q.ReplayJob(ctx, target))(t), "not found after shift")
	})
	t.Run("never still", func(t *testing.T) {
		c, q := setup(t)
		c.between = func() { dropHead(c) }
		ok, err := q.ReplayJob(ctx, "d0")
		wantTrue(t, errors.Is(err, errDeadListMoved) && !ok, "got %v, %v", ok, err)
	})
}

func TestStatsKeysAreListableOnEveryBackend(t *testing.T) {
	ctx := context.Background()
	for name, q := range allThreeBackends(t, "listable") {
		t.Run(name, func(t *testing.T) {
			for _, job := range []Job{{ID: "dead", Type: "a", MaxAttempts: 1}, {ID: "waiting", Type: "b"}, {ID: "later", Type: "b", ScheduledAt: time.Now().Add(time.Hour)}} {
				must(t, q.Enqueue(ctx, job))
			}
			must(t, q.Nack(ctx, mustVal(q.Dequeue(ctx, "a"))(t)))
			stats := mustVal(q.Stats(ctx))(t)
			wantTrue(t, len(stats) > 0, "empty stats")
			total := 0
			for status, n := range stats {
				total += n
				checkEq(t, len(mustVal(q.ListJobs(ctx, status, 100, 0))(t)), n, status)
			}
			checkEq(t, len(mustVal(q.ListJobs(ctx, "", 100, 0))(t)), total)
		})
	}
}

func TestDeadLetterMetricIsAGauge(t *testing.T) {
	ctx, q := context.Background(), newTestMemQueue(t, 0)
	must(t, q.Enqueue(ctx, Job{ID: "j1", Type: "a", MaxAttempts: 1}))
	must(t, q.Nack(ctx, mustVal(q.Dequeue(ctx))(t)))
	out := scrapeMetrics(q, "mem")
	wantContains(t, out, "# TYPE queue_dead_letter_jobs gauge")
	wantContains(t, out, `queue_dead_letter_jobs{lane="mem"} 1`)
	wantTrue(t, !strings.Contains(out, "_total"), "contains _total: %s", out)
	must(t, q.Replay(ctx, "j1"))
	wantContains(t, scrapeMetrics(q, "mem"), `queue_dead_letter_jobs{lane="mem"} 0`)
}

func TestListJobsCarriesUserIDOnEveryBackend(t *testing.T) {
	ctx := context.Background()
	for name, q := range allThreeBackends(t, "list-user") {
		t.Run(name, func(t *testing.T) {
			must(t, q.Enqueue(ctx, Job{ID: "j1", Type: "a", UserID: "u1", MaxAttempts: 1}))
			must(t, q.Nack(ctx, mustVal(q.Dequeue(ctx))(t)))
			jobs := mustVal(q.ListJobs(ctx, "failed", 10, 0))(t)
			wantTrue(t, len(jobs) == 1 && jobs[0].UserID == "u1", "%+v", jobs)
		})
	}
}

func TestRegisterRefusesAScheduleWithNoJobType(t *testing.T) {
	mem := NewScheduler(newTestMemQueue(t, 0))
	durable := mustVal(NewDurableScheduler(newDurableTestQueue(t, openDurableSchedulerDB(t)), DurableSchedulerConfig{}))(t)
	for name, reg := range map[string]func() error{
		"memory every":  func() error { return mem.Every(time.Minute).Register() },
		"memory cron":   func() error { return mem.Cron("* * * * *").Job("", nil).Register() },
		"durable every": func() error { return durable.Every("a", time.Minute).Register() },
		"durable cron":  func() error { return durable.Cron("b", "* * * * *").Job("", nil).Register() },
	} {
		checkTrue(t, reg() != nil, "%s", name)
	}
	checkEq(t, len(mem.schedules), 0)
}

// --- OpenTelemetry tracing ---

func recordJobSpans(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	prev, rec := otel.GetTracerProvider(), tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	t.Cleanup(func() { otel.SetTracerProvider(prev) })
	return rec
}

func endedSpan(rec *tracetest.SpanRecorder, name string) sdktrace.ReadOnlySpan {
	for _, s := range rec.Ended() {
		if s.Name() == name {
			return s
		}
	}
	return nil
}

func spanAttr(s sdktrace.ReadOnlySpan, key string) string {
	for _, kv := range s.Attributes() {
		if string(kv.Key) == key {
			return kv.Value.Emit()
		}
	}
	return ""
}

func openTracingQueue(t *testing.T, ctx context.Context, backend, jobType string, handler Handler) (Queue, func()) {
	t.Helper()
	if backend == "MemoryQueue" {
		mem := NewMemoryQueue(1)
		mem.RegisterHandler(jobType, handler)
		return mem, mem.Start
	}
	_, db := openDBQueue(t, 1)
	db.RegisterHandler(jobType, handler)
	return db, func() { db.Start(ctx) }
}

type jobSpanError struct{}

func (*jobSpanError) Error() string { return "private job payload" }

func TestJobSpanErrorTypeSeesThroughWrapping(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"single", fmt.Errorf("job: %w", &jobSpanError{})},
		{"nested", fmt.Errorf("outer: %w", fmt.Errorf("inner: %w", &jobSpanError{}))},
		{"multiple", fmt.Errorf("job: %w; %w", &jobSpanError{}, errors.New("other"))},
	} {
		for _, backend := range []string{"MemoryQueue", "DBQueue"} {
			t.Run(tc.name+"/"+backend, func(t *testing.T) {
				rec := recordJobSpans(t)
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				done := make(chan struct{})
				q, start := openTracingQueue(t, ctx, backend, "wrapped", func(context.Context, Job) error { close(done); return tc.err })
				t.Cleanup(func() { _ = q.Close() })
				must(t, q.Enqueue(ctx, Job{Type: "wrapped", MaxAttempts: 1}))
				start()
				select {
				case <-done:
				case <-ctx.Done():
					t.Fatal("job never ran")
				}
				_ = q.Close()
				s := endedSpan(rec, "process wrapped")
				wantTrue(t, s != nil, "no span")
				checkEq(t, spanAttr(s, "error.type"), "*queue.jobSpanError")
				checkTrue(t, s.Status().Code == codes.Error && s.Status().Description == "" && len(s.Events()) == 0, "%+v", s.Status())
			})
		}
	}
}

func TestMemoryJobSpans(t *testing.T) {
	rec, q := recordJobSpans(t), NewMemoryQueue(1)
	var inHandler trace.SpanContext
	q.RegisterHandler("ok", func(ctx context.Context, _ Job) error { inHandler = trace.SpanContextFromContext(ctx); return nil })
	q.RegisterHandler("fail", func(context.Context, Job) error { return errors.New("card 4242 declined") })
	q.RegisterHandler("boom", func(context.Context, Job) error { panic("boom") })
	q.Start()
	for _, typ := range []string{"ok", "fail", "boom"} {
		must(t, q.Enqueue(context.Background(), Job{ID: "job-" + typ, Type: typ, Lane: "mail", MaxAttempts: 1}))
	}
	_ = q.Close()
	ok := endedSpan(rec, "process ok")
	wantTrue(t, ok != nil, "no ok span")
	checkTrue(t, ok.SpanKind() == trace.SpanKindConsumer && !ok.Parent().IsValid(), "kind/parent")
	checkEq(t, inHandler.SpanID(), ok.SpanContext().SpanID())
	checkEq(t, spanAttr(ok, "messaging.message.id"), "job-ok")
	checkEq(t, spanAttr(ok, "gofastr.queue.lane"), "mail")
	checkTrue(t, ok.Status().Code != codes.Error, "ok marked error")
	fail := endedSpan(rec, "process fail")
	wantTrue(t, fail != nil && fail.Status().Code == codes.Error && spanAttr(fail, "error.type") == "*errors.errorString", "fail=%+v", fail)
	checkTrue(t, fail.Status().Description == "" && len(fail.Events()) == 0, "error leaked to span")
	boom := endedSpan(rec, "process boom")
	wantTrue(t, boom != nil && boom.Status().Code == codes.Error && spanAttr(boom, "error.type") == tracing.ErrorTypePanic, "boom=%+v", boom)
}

func TestDBJobSpans(t *testing.T) {
	rec := recordJobSpans(t)
	_, q := openDBQueue(t, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ctx, boot := otel.Tracer("test").Start(ctx, "boot")
	defer boot.End()
	done := make(chan struct{})
	q.RegisterHandler("send", func(context.Context, Job) error { close(done); return nil })
	q.Start(ctx)
	must(t, q.Enqueue(ctx, Job{Type: "send"}))
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("job never ran")
	}
	_ = q.Close()
	s := endedSpan(rec, "process send")
	wantTrue(t, s != nil && !s.Parent().IsValid(), "span=%+v", s)
}

func TestJobSpanLinksToProducer(t *testing.T) {
	for _, backend := range []string{"MemoryQueue", "DBQueue"} {
		t.Run(backend, func(t *testing.T) {
			rec := recordJobSpans(t)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			done := make(chan struct{})
			q, start := openTracingQueue(t, ctx, backend, "linked", func(context.Context, Job) error { close(done); return nil })
			t.Cleanup(func() { _ = q.Close() })
			prodCtx, prodSpan := otel.Tracer("test").Start(ctx, "http.producer")
			wantSC := prodSpan.SpanContext()
			must(t, q.Enqueue(prodCtx, Job{Type: "linked", MaxAttempts: 1}))
			prodSpan.End()
			start()
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatal("linked job never ran")
			}
			_ = q.Close()
			s := endedSpan(rec, "process linked")
			wantTrue(t, s != nil && !s.Parent().IsValid(), "span=%+v", s)
			checkEq(t, spanAttr(s, "gofastr.queue.producer_trace_id"), wantSC.TraceID().String())
			linked := slices.ContainsFunc(s.Links(), func(l sdktrace.Link) bool {
				return l.SpanContext.TraceID() == wantSC.TraceID() && l.SpanContext.SpanID() == wantSC.SpanID()
			})
			checkTrue(t, linked, "missing producer link")
		})
	}
}

func TestDBQueueListJobsPreservesValidTraceParent(t *testing.T) {
	_ = recordJobSpans(t)
	_, db := openDBQueue(t, 1)
	t.Cleanup(func() { _ = db.Close() })
	prodCtx, prodSpan := otel.Tracer("test").Start(context.Background(), "http.request")
	must(t, db.Enqueue(prodCtx, Job{Type: "valid_tp", MaxAttempts: 1}))
	prodSpan.End()
	must(t, db.Enqueue(context.Background(), Job{Type: "bad_tp", TraceParent: "not-a-traceparent", MaxAttempts: 1}))
	must(t, db.Enqueue(context.Background(), Job{Type: "future_tp", TraceParent: "fe-0123456789abcdef0123456789abcdef-0123456789abcdef-01-" + strings.Repeat("a", 4096), MaxAttempts: 1}))
	seen := map[string]string{}
	for _, j := range mustVal(db.ListJobs(context.Background(), "all", 10, 0))(t) {
		seen[j.Type] = j.TraceParent
	}
	wantTrue(t, seen["valid_tp"] != "", "dropped valid TraceParent")
	wantEq(t, seen["bad_tp"], "")
	wantEq(t, seen["future_tp"], "00-0123456789abcdef0123456789abcdef-0123456789abcdef-01")
}
