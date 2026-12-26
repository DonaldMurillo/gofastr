package queue

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestRedisReclaimDeadLettersExhausted(t *testing.T) {
	ctx := context.Background()
	r := newMockRedis()
	clock := newFakeClock()
	q := NewRedisQueue(r, "jobs")
	q.SetVisibilityTimeout(time.Minute)
	q.now = clock.Now
	t.Cleanup(func() { _ = q.Close() })

	if err := q.Enqueue(ctx, Job{ID: "final", Type: "send", MaxAttempts: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Dequeue(ctx); err != nil {
		t.Fatal(err)
	}
	clock.Advance(2 * time.Minute)
	n, err := q.Reclaim(ctx)
	if err != nil || n != 1 {
		t.Fatalf("Reclaim = %d, %v; want 1, nil", n, err)
	}
	if _, err := q.Dequeue(ctx); !errors.Is(err, ErrNoJob) {
		t.Fatalf("exhausted job was re-delivered after Reclaim: %v", err)
	}
	assertDeadLetterID(t, q, "final")
}

func TestRedisReclaimDeadLettersPastMaxAge(t *testing.T) {
	ctx := context.Background()
	r := newMockRedis()
	clock := newFakeClock()
	q := NewRedisQueue(r, "jobs")
	q.SetVisibilityTimeout(2 * time.Minute)
	q.now = clock.Now
	t.Cleanup(func() { _ = q.Close() })

	if err := q.Enqueue(ctx, Job{ID: "otp", Type: "send", MaxAttempts: 10, MaxAge: time.Minute}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Dequeue(ctx); err != nil {
		t.Fatal(err)
	}
	clock.Advance(5 * time.Minute)
	n, err := q.Reclaim(ctx)
	if err != nil || n != 1 {
		t.Fatalf("Reclaim = %d, %v; want 1, nil", n, err)
	}
	if _, err := q.Dequeue(ctx); !errors.Is(err, ErrNoJob) {
		t.Fatalf("MaxAge-expired job was re-delivered after Reclaim: %v", err)
	}
	assertDeadLetterID(t, q, "otp")
}

func assertDeadLetterID(t *testing.T, q *RedisQueue, wantID string) {
	t.Helper()
	dead, err := q.ListJobs(context.Background(), "failed", 10, 0)
	if err != nil || len(dead) != 1 || dead[0].ID != wantID {
		t.Fatalf("dead-letter jobs = %+v, %v; want [%s]", dead, err, wantID)
	}
}

type failOnceHSetRedis struct {
	RedisClient
	failed bool
}

func (f *failOnceHSetRedis) HSet(ctx context.Context, key string, values ...any) error {
	if !f.failed {
		f.failed = true
		return errors.New("hset transient failure")
	}
	return f.RedisClient.HSet(ctx, key, values...)
}

func TestRedisDequeueDeadLettersRetryPastMaxAge(t *testing.T) {
	ctx := context.Background()
	r := newMockRedis()
	clock := newFakeClock()
	q := NewRedisQueue(r, "jobs")
	q.now = clock.Now
	t.Cleanup(func() { _ = q.Close() })

	raw, err := json.Marshal(Job{
		ID: "stale-retry", Type: "send", Attempts: 1, MaxAttempts: 5,
		MaxAge: time.Minute, CreatedAt: clock.Now().Add(-5 * time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.LPush(ctx, "jobs", string(raw)); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Dequeue(ctx); !errors.Is(err, ErrNoJob) {
		t.Fatalf("Dequeue = %v, want ErrNoJob", err)
	}
	assertDeadLetterID(t, q, "stale-retry")
}

func TestRedisDequeueFailedHSetRestoresUnbumpedJob(t *testing.T) {
	ctx := context.Background()
	r := newMockRedis()
	backend := &failOnceHSetRedis{RedisClient: r}
	q := NewRedisQueue(backend, "jobs")
	t.Cleanup(func() { _ = q.Close() })

	if err := q.Enqueue(ctx, Job{ID: "j1", Type: "send", MaxAttempts: 2}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Dequeue(ctx); err == nil {
		t.Fatal("first Dequeue should fail on transient HSet error")
	}
	got, err := q.Dequeue(ctx)
	if err != nil {
		t.Fatalf("second Dequeue failed: %v", err)
	}
	if got.Attempts != 1 {
		t.Fatalf("restored job burned an attempt: Attempts = %d, want 1", got.Attempts)
	}
}

type scriptlessRacePromoteRedis struct {
	*mockRedis
	noScripts
	lpushBeforeLRem bool
	sawLRem         bool
}

func (s *scriptlessRacePromoteRedis) LRem(ctx context.Context, key string, count int64, value any) (int64, error) {
	s.sawLRem = true
	return s.mockRedis.LRem(ctx, key, count, value)
}

func (s *scriptlessRacePromoteRedis) LPush(ctx context.Context, key string, values ...any) error {
	if key == "jobs" && !s.sawLRem {
		s.lpushBeforeLRem = true
	}
	return s.mockRedis.LPush(ctx, key, values...)
}

func TestRedisPromoteDueScriptlessClaimsBeforePush(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock()
	r := &scriptlessRacePromoteRedis{mockRedis: newMockRedis()}
	q := NewRedisQueue(r, "jobs")
	q.now = clock.Now
	t.Cleanup(func() { _ = q.Close() })

	if err := q.Enqueue(ctx, Job{ID: "delayed-1", Type: "send", ScheduledAt: clock.Now().Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	clock.Advance(2 * time.Minute)
	got, err := q.Dequeue(ctx)
	if err != nil {
		t.Fatalf("Dequeue: %v", err)
	}
	if got.ID != "delayed-1" {
		t.Fatalf("got job %q, want delayed-1", got.ID)
	}
	if r.lpushBeforeLRem {
		t.Fatal("scriptless promoteDue called LPush before claiming via LRem")
	}
}

func TestPostgresSchemaQualifiedQueueNamesStayInSchema(t *testing.T) {
	schema := "tenant_alpha_workspace"
	for _, baseLen := range []int{10, 45, 63} {
		table := schema + "." + strings.Repeat("q", baseLen)
		q := &DBQueue{table: table, dialect: dialectPostgres}
		seen := map[string]bool{}
		for _, suffix := range append([]string{"_dequeue_idx", "_unique_idx"}, schedulerSuffixes...) {
			got := q.schedulerName(suffix)
			if !strings.HasPrefix(got, schema+".") {
				t.Fatalf("len=%d suffix=%s: %q lost schema prefix %q", baseLen, suffix, got, schema)
			}
			base := strings.TrimPrefix(got, schema+".")
			if len(base) > maxIdentLen {
				t.Errorf("len=%d suffix=%s: base %q exceeds %d bytes", baseLen, suffix, base, maxIdentLen)
			}
			if seen[base] {
				t.Errorf("len=%d suffix=%s: duplicate base %q", baseLen, suffix, base)
			}
			seen[base] = true
		}
		if idx := q.indexName("_dequeue_idx"); !strings.HasPrefix(idx, schema+".") || len(strings.TrimPrefix(idx, schema+".")) > maxIdentLen {
			t.Errorf("len=%d indexName = %q, want schema prefix and base <= %d", baseLen, idx, maxIdentLen)
		}
	}
}

type lostRaceTrackPopRedis struct {
	*mockRedis
	noScripts
	pushedMain bool
}

func (r *lostRaceTrackPopRedis) LRem(ctx context.Context, key string, count int64, value any) (int64, error) {
	if key == "jobs:delayed" {
		return 0, nil
	}
	return r.mockRedis.LRem(ctx, key, count, value)
}

func (r *lostRaceTrackPopRedis) LPush(ctx context.Context, key string, values ...any) error {
	if key == "jobs" {
		r.pushedMain = true
	}
	return r.mockRedis.LPush(ctx, key, values...)
}

func TestRedisPromoteDueScriptlessLostRaceCleansOwnPopRecord(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock()
	r := &lostRaceTrackPopRedis{mockRedis: newMockRedis()}
	q := NewRedisQueue(r, "jobs")
	q.now = clock.Now
	t.Cleanup(func() { _ = q.Close() })

	// Pre-existing winner's pop record must stay untouched when a losing racer clears its own.
	if err := r.HSet(ctx, "jobs:popped", "winner:promote:keep", "winner-raw"); err != nil {
		t.Fatal(err)
	}
	if err := q.Enqueue(ctx, Job{ID: "d1", Type: "send", ScheduledAt: clock.Now().Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	clock.Advance(2 * time.Minute)
	if _, err := q.Dequeue(ctx); !errors.Is(err, ErrNoJob) {
		t.Fatalf("Dequeue = %v, want ErrNoJob", err)
	}
	if r.pushedMain {
		t.Fatal("lost race pushed duplicate onto main queue")
	}
	if len(r.hashes["jobs:popped"]) != 1 || r.hashes["jobs:popped"]["winner:promote:keep"] != "winner-raw" {
		t.Fatalf("poppedQueue = %v, want only winner record kept", r.hashes["jobs:popped"])
	}
}

type crashBeforeLRemRedis struct {
	*mockRedis
	noScripts
}

func (r *crashBeforeLRemRedis) LRem(ctx context.Context, key string, count int64, value any) (int64, error) {
	if key == "jobs:delayed" {
		panic("process died before LRem")
	}
	return r.mockRedis.LRem(ctx, key, count, value)
}

func TestRedisPromoteCrashBeforeLRemReclaimDeduplicatesDelayed(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock()
	r := newMockRedis()
	q := NewRedisQueue(&crashBeforeLRemRedis{mockRedis: r}, "jobs")
	q.SetVisibilityTimeout(time.Minute)
	q.now = clock.Now
	t.Cleanup(func() { _ = q.Close() })

	if err := q.Enqueue(ctx, Job{ID: "pre-lrem", Type: "send", ScheduledAt: clock.Now().Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	clock.Advance(2 * time.Minute)
	func() {
		defer func() { _ = recover() }()
		_ = q.promoteDue(ctx)
	}()
	if len(r.lists["jobs:delayed"]) != 1 || len(r.hashes["jobs:popped"]) != 1 {
		t.Fatalf("after crash before LRem: delayed=%d popped=%d, want 1 and 1",
			len(r.lists["jobs:delayed"]), len(r.hashes["jobs:popped"]))
	}
	reclaimer := NewRedisQueue(r, "jobs")
	reclaimer.SetVisibilityTimeout(time.Minute)
	reclaimer.now = func() time.Time { return clock.Now().Add(5 * time.Minute) }
	t.Cleanup(func() { _ = reclaimer.Close() })
	n, err := reclaimer.Reclaim(ctx)
	if err != nil || n != 1 {
		t.Fatalf("Reclaim = %d, %v; want 1, nil", n, err)
	}
	if len(r.lists["jobs:delayed"]) != 0 || len(r.lists["jobs"]) != 1 || len(r.hashes["jobs:popped"]) != 0 {
		t.Fatalf("after Reclaim: delayed=%d main=%d popped=%d; want 0, 1, 0",
			len(r.lists["jobs:delayed"]), len(r.lists["jobs"]), len(r.hashes["jobs:popped"]))
	}
}

type appliedThenCanceledLRemRedis struct {
	*mockRedis
	noScripts
}

func (r *appliedThenCanceledLRemRedis) LRem(ctx context.Context, key string, count int64, value any) (int64, error) {
	if key == "jobs:delayed" {
		_, _ = r.mockRedis.LRem(ctx, key, count, value)
		return 0, context.Canceled
	}
	return r.mockRedis.LRem(ctx, key, count, value)
}

func TestRedisPromoteCanceledAfterLRemAppliedIsRecovered(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock()
	r := newMockRedis()
	q := NewRedisQueue(&appliedThenCanceledLRemRedis{mockRedis: r}, "jobs")
	q.SetVisibilityTimeout(time.Minute)
	q.now = clock.Now
	t.Cleanup(func() { _ = q.Close() })

	if err := q.Enqueue(ctx, Job{ID: "after-lrem", Type: "send", ScheduledAt: clock.Now().Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	clock.Advance(2 * time.Minute)
	if err := q.promoteDue(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("promoteDue = %v, want context.Canceled", err)
	}
	if len(r.lists["jobs:delayed"]) != 0 || len(r.hashes["jobs:popped"]) != 1 {
		t.Fatalf("after applied-then-canceled LRem: delayed=%d popped=%d, want 0 and 1",
			len(r.lists["jobs:delayed"]), len(r.hashes["jobs:popped"]))
	}
	reclaimer := NewRedisQueue(r, "jobs")
	reclaimer.SetVisibilityTimeout(time.Minute)
	reclaimer.now = func() time.Time { return clock.Now().Add(5 * time.Minute) }
	t.Cleanup(func() { _ = reclaimer.Close() })
	if n, err := reclaimer.Reclaim(ctx); err != nil || n != 1 {
		t.Fatalf("Reclaim = %d, %v; want 1, nil", n, err)
	}
	got, err := reclaimer.Dequeue(ctx)
	if err != nil || got.ID != "after-lrem" {
		t.Fatalf("recovered job = %q, %v; want after-lrem", got.ID, err)
	}
}

type cancelAfterPushPromoteRedis struct {
	*mockRedis
	noScripts
	cancel context.CancelFunc
}

func (r *cancelAfterPushPromoteRedis) LPush(ctx context.Context, key string, values ...any) error {
	err := r.mockRedis.LPush(ctx, key, values...)
	if err == nil && key == "jobs" && r.cancel != nil {
		r.cancel()
	}
	return err
}

func (r *cancelAfterPushPromoteRedis) HDel(ctx context.Context, key string, fields ...string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return r.mockRedis.HDel(ctx, key, fields...)
}

func TestRedisPromoteDueScriptlessCanceledCtxStillSettlesPopped(t *testing.T) {
	clock := newFakeClock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := &cancelAfterPushPromoteRedis{mockRedis: newMockRedis(), cancel: cancel}
	q := NewRedisQueue(r, "jobs")
	q.SetVisibilityTimeout(time.Minute)
	q.now = clock.Now
	t.Cleanup(func() { _ = q.Close() })

	if err := q.Enqueue(context.Background(), Job{ID: "d2", Type: "send", ScheduledAt: clock.Now().Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	clock.Advance(2 * time.Minute)
	if err := q.promoteDue(ctx); err != nil {
		t.Fatalf("promoteDue with ctx canceled after LPush = %v, want nil", err)
	}
	if len(r.hashes["jobs:popped"]) != 0 {
		t.Fatalf("poppedQueue retained %d entries after canceled-ctx settle, want 0", len(r.hashes["jobs:popped"]))
	}
	clock.Advance(5 * time.Minute)
	n, err := q.Reclaim(context.Background())
	if err != nil || n != 0 {
		t.Fatalf("Reclaim = %d, %v; want 0, nil (no duplicate)", n, err)
	}
}

type failOncePoppedHDelRedis struct {
	*mockRedis
	noScripts
	failed bool
}

func (r *failOncePoppedHDelRedis) HDel(ctx context.Context, key string, fields ...string) error {
	if key == "jobs:popped" && !r.failed {
		r.failed = true
		return errors.New("hdel failed")
	}
	return r.mockRedis.HDel(ctx, key, fields...)
}

func TestRedisPromoteDueScriptlessSurfacesHDelErrorAndReclaimSkipsClaimed(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock()
	r := &failOncePoppedHDelRedis{mockRedis: newMockRedis()}
	q := NewRedisQueue(r, "jobs")
	q.SetVisibilityTimeout(time.Hour)
	q.now = clock.Now
	t.Cleanup(func() { _ = q.Close() })

	if err := q.Enqueue(ctx, Job{ID: "d3", Type: "send", ScheduledAt: clock.Now().Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	clock.Advance(2 * time.Minute)
	if err := q.promoteDue(ctx); err == nil {
		t.Fatal("promoteDue silently ignored HDel failure")
	}
	// Another worker dequeues the already-pushed job before the stale promote record ages out.
	clock.Advance(30 * time.Minute)
	if _, err := q.Dequeue(ctx); err != nil {
		t.Fatalf("Dequeue promoted job: %v", err)
	}
	// Promote record is now past visibility timeout while processing entry is still live.
	clock.Advance(45 * time.Minute)
	n, err := q.Reclaim(ctx)
	if err != nil || n != 0 {
		t.Fatalf("Reclaim = %d, %v; want 0 (already in processingQueue)", n, err)
	}
	if len(r.hashes["jobs:popped"]) != 0 || len(r.lists["jobs"]) != 0 {
		t.Fatalf("stale promote record not cleaned cleanly: popped=%d main=%d",
			len(r.hashes["jobs:popped"]), len(r.lists["jobs"]))
	}
}

func TestRedisReclaimSkipsPromoteRecordAlreadyWaitingInMainQueue(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock()
	r := &failOncePoppedHDelRedis{mockRedis: newMockRedis()}
	q := NewRedisQueue(r, "jobs")
	q.SetVisibilityTimeout(time.Minute)
	q.now = clock.Now
	t.Cleanup(func() { _ = q.Close() })

	if err := q.Enqueue(ctx, Job{ID: "waiting-main", Type: "send", ScheduledAt: clock.Now().Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	clock.Advance(2 * time.Minute)
	if err := q.promoteDue(ctx); err == nil {
		t.Fatal("promoteDue silently ignored HDel failure")
	}
	// Job is now sitting in main queue (not yet dequeued), with stale :promote: record in poppedQueue.
	if len(r.lists["jobs"]) != 1 || len(r.hashes["jobs:popped"]) != 1 {
		t.Fatalf("before Reclaim: main=%d popped=%d, want 1 and 1", len(r.lists["jobs"]), len(r.hashes["jobs:popped"]))
	}
	clock.Advance(5 * time.Minute)
	n, err := q.Reclaim(ctx)
	if err != nil || n != 0 {
		t.Fatalf("Reclaim = %d, %v; want 0, nil (must not duplicate queued job)", n, err)
	}
	if len(r.lists["jobs"]) != 1 || len(r.hashes["jobs:popped"]) != 0 || len(r.lists["jobs:delayed"]) != 0 {
		t.Fatalf("after Reclaim: main=%d popped=%d delayed=%d; want 1, 0, 0",
			len(r.lists["jobs"]), len(r.hashes["jobs:popped"]), len(r.lists["jobs:delayed"]))
	}
}

func TestRedisReclaimDropQueuedPromotePreservesSecondDelayedCopy(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock()
	r := newMockRedis()
	q := NewRedisQueue(r, "jobs")
	q.SetVisibilityTimeout(time.Minute)
	q.now = clock.Now
	t.Cleanup(func() { _ = q.Close() })

	raw, err := json.Marshal(Job{ID: "dup-delayed", Type: "send", MaxAttempts: 3, ScheduledAt: clock.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	// One copy already promoted onto queueName with a stale :promote: record,
	// plus a second identical copy still scheduled in delayedQueue.
	if err := r.LPush(ctx, "jobs", string(raw)); err != nil {
		t.Fatal(err)
	}
	if err := r.LPush(ctx, "jobs:delayed", string(raw)); err != nil {
		t.Fatal(err)
	}
	staleRec := strconv.FormatInt(clock.Now().Add(-5*time.Minute).UnixNano(), 10) + ":promote:stale"
	if err := r.HSet(ctx, "jobs:popped", staleRec, string(raw)); err != nil {
		t.Fatal(err)
	}

	n, err := q.Reclaim(ctx)
	if err != nil || n != 0 {
		t.Fatalf("Reclaim = %d, %v; want 0, nil", n, err)
	}
	if len(r.hashes["jobs:popped"]) != 0 || len(r.lists["jobs"]) != 1 || len(r.lists["jobs:delayed"]) != 1 {
		t.Fatalf("after Reclaim: popped=%d main=%d delayed=%d; want 0, 1, 1",
			len(r.hashes["jobs:popped"]), len(r.lists["jobs"]), len(r.lists["jobs:delayed"]))
	}
}
