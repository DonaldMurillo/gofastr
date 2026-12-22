package queue

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
)

// replayHookRedis runs a hook before a list write, on a client with no
// scripts. Its writes honour a cancelled context, as a real client's do.
type replayHookRedis struct {
	*mockRedis
	noScripts
	before func(op string) error
}

func (f *replayHookRedis) run(ctx context.Context, op string) error {
	if f.before != nil {
		if err := f.before(op); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (f *replayHookRedis) LPush(ctx context.Context, key string, values ...any) error {
	if err := f.run(ctx, "LPush "+key); err != nil {
		return err
	}
	return f.mockRedis.LPush(ctx, key, values...)
}

func (f *replayHookRedis) LRem(ctx context.Context, key string, count int64, value any) (int64, error) {
	if err := f.run(ctx, "LRem "+key); err != nil {
		return 0, err
	}
	return f.mockRedis.LRem(ctx, key, count, value)
}

// once runs fault in place of the first write named at.
func (f *replayHookRedis) once(at string, fault func() error) {
	f.before = func(op string) error {
		if op != at {
			return nil
		}
		f.before = nil
		return fault()
	}
}

// dieAt fails the write named at and every write after it.
func (f *replayHookRedis) dieAt(at string) {
	dead := false
	f.before = func(op string) error {
		dead = dead || op == at
		if dead {
			return errors.New("the process is gone")
		}
		return nil
	}
}

func plainReplayQueue(t *testing.T) (*replayHookRedis, *RedisQueue, string) {
	t.Helper()
	r := &replayHookRedis{mockRedis: newMockRedis()}
	q := NewRedisQueue(r, "test")
	t.Cleanup(func() { _ = q.Close() })
	return r, q, driveToFailure(t, q)
}

func wantFailedJobs(t *testing.T, q *RedisQueue, want ...string) {
	t.Helper()
	jobs, err := q.ListJobs(t.Context(), "failed", 10, 0)
	if err != nil || !slices.Equal(jobIDs(jobs), want) {
		t.Fatalf("failed jobs = %v, %v; want %v", jobIDs(jobs), err, want)
	}
}

func wantReplayRecords(t *testing.T, r *replayHookRedis, step string, want int) {
	t.Helper()
	if n := len(r.lists["test:replaying"]); n != want {
		t.Fatalf("%s: %d replay records, want %d", step, n, want)
	}
}

func mustReplay(t *testing.T, q *RedisQueue, id string) {
	t.Helper()
	if ok, err := q.ReplayJob(t.Context(), id); !ok || err != nil {
		t.Fatalf("replay = %v, %v; want true", ok, err)
	}
}

// wantReplayFails replays id and wants an error or a panic, never a success.
func wantReplayFails(t *testing.T, q *RedisQueue, id string) {
	t.Helper()
	defer func() { _ = recover() }()
	if ok, err := q.ReplayJob(t.Context(), id); ok || err == nil {
		t.Errorf("failed replay = %v, %v; want false and an error", ok, err)
	}
}

// reclaimAfter runs Reclaim with the clock d ahead.
func reclaimAfter(t *testing.T, q *RedisQueue, d time.Duration) {
	t.Helper()
	q.now = func() time.Time { return time.Now().Add(d) }
	defer func() { q.now = time.Now }()
	if _, err := q.Reclaim(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// replayWrites are the writes of a replay that queues its job, in order.
var replayWrites = []string{"LPush test:replaying", "LRem test:dead", "LPush test", "LRem test:replaying"}

// A second replay runs whole at every write of the first, so each order of
// the two is tried. One of them queues the job.
func TestRedisReplayWithoutScriptsQueuesOnce(t *testing.T) {
	for _, at := range replayWrites {
		t.Run(at, func(t *testing.T) {
			r, q, id := plainReplayQueue(t)
			var second bool
			r.once(at, func() (err error) {
				second, err = q.ReplayJob(t.Context(), id)
				return err
			})
			first, err := q.ReplayJob(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			if first == second {
				t.Errorf("both replays reported %v, want one true", first)
			}
			wantFailedJobs(t, q)
			wantReplayRecords(t, r, "after both", 0)
			assertSingleReplay(t, q, id)
		})
	}
}

// A replay whose write fails, panics or finds its request cancelled leaves
// the job on the failed list, once, and a retry queues it once: a later
// Reclaim brings nothing back.
func TestRedisReplayWithoutScriptsKeepsAFailedReplay(t *testing.T) {
	for _, at := range replayWrites[:3] {
		for name, fault := range map[string]func() error{
			"error": func() error { return errors.New("redis down") },
			"panic": func() error { panic("client died") },
		} {
			t.Run(at+" "+name, func(t *testing.T) {
				r, q, id := plainReplayQueue(t)
				r.once(at, fault)
				wantReplayFails(t, q, id)
				wantFailedJobs(t, q, id)
				mustReplay(t, q, id)
				assertSingleReplay(t, q, id)
				reclaimAfter(t, q, time.Minute)
				wantFailedJobs(t, q)
			})
		}
	}
}

func TestRedisReplayWithoutScriptsSurvivesACancelledRequest(t *testing.T) {
	for _, at := range replayWrites[1:3] {
		t.Run(at, func(t *testing.T) {
			r, q, id := plainReplayQueue(t)
			ctx, cancel := context.WithCancel(t.Context())
			r.once(at, func() error { cancel(); return nil })
			if ok, err := q.ReplayJob(ctx, id); ok || !errors.Is(err, context.Canceled) {
				t.Fatalf("cancelled replay = %v, %v; want false, context.Canceled", ok, err)
			}
			wantFailedJobs(t, q, id)
			mustReplay(t, q, id)
			assertSingleReplay(t, q, id)
			reclaimAfter(t, q, time.Minute)
			wantFailedJobs(t, q)
		})
	}
}

// A replay that stalls past the visibility timeout has its job put back on
// the failed list by Reclaim. When it goes on it takes that copy off again.
func TestRedisStalledReplayTakesBackTheReclaimedCopy(t *testing.T) {
	for name, pushErr := range map[string]error{"push succeeds": nil, "push fails": errors.New("redis down")} {
		t.Run(name, func(t *testing.T) {
			r, q, id := plainReplayQueue(t)
			r.once("LPush test", func() error {
				reclaimAfter(t, q, time.Minute)
				wantFailedJobs(t, q, id)
				return pushErr
			})
			if ok, err := q.ReplayJob(t.Context(), id); ok != (pushErr == nil) || !errors.Is(err, pushErr) {
				t.Fatalf("stalled replay = %v, %v", ok, err)
			}
			if pushErr != nil {
				wantFailedJobs(t, q, id)
				return
			}
			wantFailedJobs(t, q)
			assertSingleReplay(t, q, id)
		})
	}
}

// A process that dies after taking the job off the failed list has it put
// back there by Reclaim, once the visibility timeout has passed. One that
// dies before taking it leaves a record Reclaim drops.
func TestRedisReclaimPutsBackAnInterruptedReplay(t *testing.T) {
	for _, at := range replayWrites[1:3] {
		t.Run(at, func(t *testing.T) {
			r, q, id := plainReplayQueue(t)
			r.dieAt(at)
			wantReplayFails(t, q, id)
			r.before = nil
			wantReplayRecords(t, r, "after the crash", 1)
			reclaimAfter(t, q, 0)
			wantReplayRecords(t, r, "while the replay may still run", 1)
			reclaimAfter(t, q, time.Minute)
			wantReplayRecords(t, r, "after the timeout", 0)
			wantFailedJobs(t, q, id)
			if job, err := q.Dequeue(t.Context()); !errors.Is(err, ErrNoJob) {
				t.Errorf("Dequeue = %q, %v; want the job on the failed list only", job.ID, err)
			}
		})
	}
}

// Two jobs can carry one ID. The other one on the failed list is no reason
// to drop the record of an interrupted replay: that lost the job.
func TestRedisReclaimKeepsBothJobsOfOneID(t *testing.T) {
	r := &replayHookRedis{mockRedis: newMockRedis()}
	q := NewRedisQueue(r, "test")
	t.Cleanup(func() { _ = q.Close() })
	for _, payload := range []string{`"one"`, `"two"`} {
		if err := q.Enqueue(t.Context(), Job{ID: "x", Type: "t", MaxAttempts: 1, Payload: json.RawMessage(payload)}); err != nil {
			t.Fatal(err)
		}
		job, err := q.Dequeue(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if err := q.Nack(t.Context(), job); err != nil {
			t.Fatal(err)
		}
	}
	r.dieAt("LPush test")
	wantReplayFails(t, q, "x")
	r.before = nil
	reclaimAfter(t, q, time.Minute)
	jobs, err := q.ListJobs(t.Context(), "failed", 10, 0)
	if err != nil || len(jobs) != 2 || string(jobs[0].Payload) == string(jobs[1].Payload) {
		t.Fatalf("failed jobs = %+v, %v; want both payloads", jobs, err)
	}
}

// A second Reclaim runs whole at every write of the first: the job comes
// back once.
func TestRedisConcurrentReclaimsRestoreOnce(t *testing.T) {
	for _, at := range []string{"LPush test:replaying", "LRem test:replaying", "LPush test:dead"} {
		t.Run(at, func(t *testing.T) {
			r, q, id := plainReplayQueue(t)
			r.dieAt("LPush test")
			wantReplayFails(t, q, id)
			r.once(at, func() error { reclaimAfter(t, q, time.Minute); return nil })
			reclaimAfter(t, q, time.Minute)
			wantFailedJobs(t, q, id)
			wantReplayRecords(t, r, "after both", 0)
		})
	}
}

// A Reclaim that read the record before another restored the job, and a
// replay queued it, leaves the failed list alone.
func TestRedisLateReclaimLeavesAReplayedJobAlone(t *testing.T) {
	for _, at := range []string{"LPush test:replaying", "LRem test:replaying"} {
		t.Run(at, func(t *testing.T) {
			r, q, id := plainReplayQueue(t)
			r.dieAt("LPush test")
			wantReplayFails(t, q, id)
			r.once(at, func() error {
				reclaimAfter(t, q, time.Minute)
				mustReplay(t, q, id)
				return nil
			})
			reclaimAfter(t, q, time.Minute)
			wantFailedJobs(t, q)
			assertSingleReplay(t, q, id)
		})
	}
}

// An erasure reaches the job an interrupted replay holds in its record.
func TestEraseReachesAnInterruptedReplay(t *testing.T) {
	r := newMockRedis()
	plain := NewRedisQueue(plainRedis{r}, "test")
	t.Cleanup(func() { _ = plain.Close() })
	if _, err := plain.recordReplay(t.Context(), string(mustJSON(t, secretJob("a", "u1"))), "u1"); err != nil {
		t.Fatal(err)
	}
	q := NewRedisQueue(r, "test")
	t.Cleanup(func() { _ = q.Close() })
	if n, err := q.eraseUser(t.Context(), "u1", false); n != 1 || err != nil {
		t.Fatalf("erase = %d, %v; want 1", n, err)
	}
	if got := redisHolds(r, "u1-secret"); len(got) != 0 {
		t.Fatalf("the job survives in %v", got)
	}
}

func livePlainQueue(t *testing.T) (*liveRedis, *RedisQueue) {
	t.Helper()
	c := dialLiveRedis(t)
	name := "plain-replay-" + randomID()
	q := NewRedisQueue(plainRedis{c}, name)
	t.Cleanup(func() {
		_ = q.Close()
		_ = c.Del(context.Background(), name, name+":processing", name+":dead", name+":delayed", name+":popped", name+":replaying")
	})
	return c, q
}

// The count a real server's LREM returns names one winner.
func TestLiveRedisReplayWithoutScriptsQueuesOnce(t *testing.T) {
	_, q := livePlainQueue(t)
	for range 50 {
		id := driveToFailure(t, q)
		assertConcurrentReplayOnce(t, t.Context(), q, id)
		assertSingleReplay(t, q, id)
	}
}

// Three processes reclaim one interrupted replay at the same time.
func TestLiveRedisConcurrentReclaimsRestoreOnce(t *testing.T) {
	c, q := livePlainQueue(t)
	for range 100 {
		id := driveToFailure(t, q)
		raw, job, _, err := q.findDead(t.Context(), func(j Job) bool { return j.ID == id })
		if err != nil {
			t.Fatal(err)
		}
		q.now = func() time.Time { return time.Now().Add(-time.Minute) }
		if _, err := q.recordReplay(t.Context(), raw, job.UserID); err != nil {
			t.Fatal(err)
		}
		q.now = time.Now
		if err := c.Del(t.Context(), q.deadLetterQueue); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for range 3 {
			wg.Go(func() {
				if _, err := q.Reclaim(context.Background()); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		wantFailedJobs(t, q, id)
		if err := c.Del(t.Context(), q.deadLetterQueue); err != nil {
			t.Fatal(err)
		}
	}
}

// The erase script reads the user of a replay record, not of its job text.
func TestLiveRedisEraseReachesAnInterruptedReplay(t *testing.T) {
	c, plain := livePlainQueue(t)
	for _, user := range []string{"u1", "u2"} {
		if _, err := plain.recordReplay(t.Context(), string(mustJSON(t, secretJob("a", user))), user); err != nil {
			t.Fatal(err)
		}
	}
	q := NewRedisQueue(c, plain.queueName)
	t.Cleanup(func() { _ = q.Close() })
	if n, err := q.eraseUser(t.Context(), "u1", false); n != 1 || err != nil {
		t.Fatalf("erase = %d, %v; want 1", n, err)
	}
	if left, err := c.LRange(t.Context(), q.replayingQueue, 0, -1); len(left) != 1 || err != nil {
		t.Fatalf("records left = %v, %v; want u2's", left, err)
	}
}
