package queue

import (
	"context"
	"encoding/json"
	"errors"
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
