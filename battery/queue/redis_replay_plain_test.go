package queue

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

// replayHookRedis runs a hook before a write, on a client with no
// scripts.
type replayHookRedis struct {
	*mockRedis
	noScripts
	before func(op, key string) error
}

func (f *replayHookRedis) run(op, key string) error {
	if f.before == nil {
		return nil
	}
	return f.before(op, key)
}

func (f *replayHookRedis) LPush(ctx context.Context, key string, values ...any) error {
	if err := f.run("LPush", key); err != nil {
		return err
	}
	return f.mockRedis.LPush(ctx, key, values...)
}

func (f *replayHookRedis) LRem(ctx context.Context, key string, count int64, value any) (int64, error) {
	if err := f.run("LRem", key); err != nil {
		return 0, err
	}
	return f.mockRedis.LRem(ctx, key, count, value)
}

func (f *replayHookRedis) HSet(ctx context.Context, key string, values ...any) error {
	if err := f.run("HSet", key); err != nil {
		return err
	}
	return f.mockRedis.HSet(ctx, key, values...)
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

// A second replay runs whole at every list command of the first, so each
// order of the two is tried. One of them queues the job.
func TestRedisReplayWithoutScriptsQueuesOnce(t *testing.T) {
	for _, at := range []string{"LRem test:dead", "LPush test"} {
		t.Run(at, func(t *testing.T) {
			r, q, id := plainReplayQueue(t)
			var second bool
			r.before = func(op, key string) error {
				if op+" "+key != at {
					return nil
				}
				r.before = nil
				var err error
				second, err = q.ReplayJob(t.Context(), id)
				return err
			}
			first, err := q.ReplayJob(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			if first == second {
				t.Errorf("both replays reported %v, want one true", first)
			}
			wantFailedJobs(t, q)
			if n := len(r.hashes["test:popped"]); n != 0 {
				t.Errorf("%d replay records left behind, want 0", n)
			}
			assertSingleReplay(t, q, id)
		})
	}
}

// A replay that cannot write its record takes nothing off the failed list:
// a crash after that would lose the job.
func TestRedisReplayWithoutScriptsNeedsItsRecord(t *testing.T) {
	r, q, id := plainReplayQueue(t)
	r.before = func(op, key string) error {
		if op == "HSet" && key == "test:popped" {
			return errors.New("redis down")
		}
		return nil
	}
	if ok, err := q.ReplayJob(t.Context(), id); ok || err == nil {
		t.Fatalf("replay with no record = %v, %v; want false and an error", ok, err)
	}
	wantFailedJobs(t, q, id)
}

// A replay that fails or panics at either list command leaves the job on the
// failed list, once.
func TestRedisReplayWithoutScriptsKeepsAFailedReplay(t *testing.T) {
	for _, at := range []string{"LRem test:dead", "LPush test"} {
		for _, panics := range []bool{false, true} {
			name := at + " error"
			if panics {
				name = at + " panic"
			}
			t.Run(name, func(t *testing.T) {
				r, q, id := plainReplayQueue(t)
				r.before = func(op, key string) error {
					if op+" "+key != at {
						return nil
					}
					r.before = nil
					if panics {
						panic("client died")
					}
					return errors.New("redis down")
				}
				func() {
					defer func() { _ = recover() }()
					if ok, err := q.ReplayJob(t.Context(), id); ok || err == nil {
						t.Errorf("failed replay = %v, %v; want false and an error", ok, err)
					}
				}()
				wantFailedJobs(t, q, id)
				if ok, err := q.ReplayJob(t.Context(), id); !ok || err != nil {
					t.Fatalf("retried replay = %v, %v; want true", ok, err)
				}
				assertSingleReplay(t, q, id)
			})
		}
	}
}

// A process that dies after taking the job off the failed list has it put
// back there by Reclaim, once the visibility timeout has passed. One that
// dies before taking it leaves a record Reclaim drops.
func TestRedisReclaimPutsBackAnInterruptedReplay(t *testing.T) {
	for _, at := range []string{"LRem test:dead", "LPush test"} {
		t.Run(at, func(t *testing.T) {
			r, q, id := plainReplayQueue(t)
			dead := false
			r.before = func(op, key string) error {
				if dead = dead || op+" "+key == at; dead {
					return errors.New("the process is gone")
				}
				return nil
			}
			if ok, err := q.ReplayJob(t.Context(), id); ok || err == nil {
				t.Fatalf("interrupted replay = %v, %v; want false and an error", ok, err)
			}
			r.before = nil
			if n := len(r.hashes["test:popped"]); n != 1 {
				t.Fatalf("%d replay records after the crash, want 1", n)
			}
			reclaimAt := func(d time.Duration) {
				q.now = func() time.Time { return time.Now().Add(d) }
				if _, err := q.Reclaim(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			reclaimAt(0)
			if n := len(r.hashes["test:popped"]); n != 1 {
				t.Fatal("Reclaim took the record of a replay that may still be running")
			}
			reclaimAt(time.Minute)
			wantFailedJobs(t, q, id)
			if n := len(r.hashes["test:popped"]); n != 0 {
				t.Errorf("%d replay records after Reclaim, want 0", n)
			}
			if job, err := q.Dequeue(t.Context()); !errors.Is(err, ErrNoJob) {
				t.Errorf("Dequeue = %q, %v; want the job on the failed list only", job.ID, err)
			}
		})
	}
}

// The count a real server's LREM returns names one winner.
func TestLiveRedisReplayWithoutScriptsQueuesOnce(t *testing.T) {
	c := dialLiveRedis(t)
	name := "plain-replay-" + randomID()
	t.Cleanup(func() {
		_ = c.Del(context.Background(), name, name+":processing", name+":dead", name+":delayed", name+":popped")
	})
	q := NewRedisQueue(plainRedis{c}, name)
	t.Cleanup(func() { _ = q.Close() })
	for range 50 {
		id := driveToFailure(t, q)
		assertConcurrentReplayOnce(t, t.Context(), q, id)
		assertSingleReplay(t, q, id)
	}
}
