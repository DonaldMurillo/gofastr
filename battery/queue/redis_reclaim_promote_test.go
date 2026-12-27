package queue

import (
	"context"
	"errors"
	"testing"
	"time"
)

// resumingPromoter lets a stalled promoter resume once, right before Reclaim
// moves the promote record.
type resumingPromoter struct {
	*mockRedis
	noScripts
	resume func()
}

func (r *resumingPromoter) MoveIfEqual(ctx context.Context, key, field, expect, list, value string) (bool, error) {
	r.wake()
	return r.mockRedis.MoveIfEqual(ctx, key, field, expect, list, value)
}

func (r *resumingPromoter) wake() {
	if resume := r.resume; resume != nil {
		r.resume = nil
		resume()
	}
}

// resumingAfterScan resumes it earlier, once Reclaim has read the record.
type resumingAfterScan struct{ *resumingPromoter }

func (r resumingAfterScan) LRange(ctx context.Context, key string, start, stop int64) ([]string, error) {
	if key == "jobs" {
		r.wake()
	}
	return r.resumingPromoter.LRange(ctx, key, start, stop)
}

const stalledRec, stalledJob = "1:promote:stalled", `{"id":"d1","type":"send"}`

func reclaimWithStalledPromoter(t *testing.T, r *mockRedis, client RedisClient) {
	t.Helper()
	ctx := context.Background()
	if err := r.HSet(ctx, "jobs:popped", stalledRec, stalledJob); err != nil {
		t.Fatal(err)
	}
	q := NewRedisQueue(client, "jobs")
	q.SetVisibilityTimeout(time.Minute)
	t.Cleanup(func() { _ = q.Close() })
	if _, err := q.Reclaim(ctx); err != nil {
		t.Fatalf("Reclaim: %v", err)
	}
	if len(r.lists["jobs"])+len(r.lists["jobs:delayed"])+len(r.hashes["jobs:popped"]) == 0 {
		t.Fatal("Reclaim and the promoter left no copy of the job")
	}
}

func TestRedisReclaimKeepsAJobItsPromoterClaimsLate(t *testing.T) {
	ctx := context.Background()
	r := newMockRedis()
	if err := r.LPush(ctx, "jobs:delayed", stalledJob); err != nil {
		t.Fatal(err)
	}
	client := &resumingPromoter{mockRedis: r}
	client.resume = func() {
		if n, _ := r.LRem(ctx, "jobs:delayed", 1, stalledJob); n == 1 {
			_ = r.LPush(ctx, "jobs", stalledJob)
		}
		_ = r.HDel(ctx, "jobs:popped", stalledRec)
	}
	reclaimWithStalledPromoter(t, r, client)
}

func TestRedisReclaimKeepsAJobItsPromoterPutBack(t *testing.T) {
	ctx := context.Background()
	r := newMockRedis()
	promoter := NewRedisQueue(&resumingPromoter{mockRedis: r}, "jobs")
	t.Cleanup(func() { _ = promoter.Close() })
	client := resumingAfterScan{&resumingPromoter{mockRedis: r}}
	client.resume = func() {
		_ = promoter.rollbackDelayedPromote(ctx, stalledRec, stalledJob, errors.New("push failed"))
	}
	reclaimWithStalledPromoter(t, r, client)
}
