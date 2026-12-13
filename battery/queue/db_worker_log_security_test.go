package queue

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func panicClockQueue(logger *slog.Logger, now func() time.Time) *DBQueue {
	return &DBQueue{
		handlers: map[string]Handler{"job": func(context.Context, Job) error { return nil }},
		stop:     make(chan struct{}), logger: logger, now: now,
	}
}

func TestWorkerPanicIsLogged(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "worker-log")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	queue := panicClockQueue(slog.New(slog.NewJSONHandler(file, nil)), func() time.Time {
		panic("claim\nforged\x1b\u202e")
	})
	if queue.runWorker(t.Context(), "priority") {
		t.Fatal("panicking worker reported a clean shutdown")
	}
	data, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatalf("missing worker diagnostic: %q (%v)", data, err)
	}
	panicText, _ := record["panic"].(string)
	stack, _ := record["stack"].(string)
	if record["lane"] != "priority" || !strings.Contains(panicText, "claim") ||
		strings.ContainsAny(panicText, "\n\x1b\u202e") || !strings.Contains(stack, "runtime/debug.Stack") {
		t.Fatalf("incomplete or unsafe worker diagnostic: %#v", record)
	}
}

func TestWorkerRespawnBacksOff(t *testing.T) {
	for _, shutdown := range []string{"cancel", "stop"} {
		t.Run(shutdown, func(t *testing.T) {
			calls := make(chan time.Time, 16)
			queue := panicClockQueue(slog.New(slog.NewTextHandler(io.Discard, nil)), func() time.Time {
				select {
				case calls <- time.Now():
				default:
				}
				panic("claim failed")
			})
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{}, 1)
			exited := make(chan struct{})
			go func() {
				defer close(exited)
				queue.superviseWorker(ctx, "", done)
			}()
			t.Cleanup(func() {
				cancel()
				select {
				case <-exited:
				case <-time.After(time.Second):
					t.Error("worker did not stop")
				}
			})
			nextCall := func() time.Time {
				t.Helper()
				select {
				case when := <-calls:
					return when
				case <-time.After(time.Second):
					t.Fatal("worker did not start or respawn")
					return time.Time{}
				}
			}
			first := nextCall()
			second := nextCall()
			if delay := second.Sub(first); delay < 75*time.Millisecond {
				t.Fatalf("worker respawned without backoff: %v", delay)
			}
			if shutdown == "cancel" {
				cancel()
			} else {
				close(queue.stop)
			}
			select {
			case <-done:
			case <-time.After(75 * time.Millisecond):
				t.Fatal("shutdown waited for the respawn delay")
			}
		})
	}
}

// TestQueueLogsScrubErrorsAndMetadata pins that DBQueue, MemoryQueue, and
// gateAllows scrub job_id, job_type, and err before writing to slog.
func TestQueueLogsScrubErrorsAndMetadata(t *testing.T) {
	t.Parallel()
	const (
		dirtyID   = "job\n1\x1b[2J\u202e"
		dirtyType = "work\n1\x1b[2J\u202e"
		dirtyErr  = "boom\r\nforged\x1b[2J\u202e"
	)
	t.Run("dbqueue", func(t *testing.T) {
		buf := &syncBuffer{}
		q, err := NewDBQueue(sqltest.OpenMemory(t), WithWorkers(1), WithDBLogger(slog.New(slog.NewJSONHandler(buf, nil))))
		if err != nil {
			t.Fatal(err)
		}
		var ran atomic.Int32
		q.RegisterHandler(dirtyType, func(context.Context, Job) error { ran.Add(1); return errors.New(dirtyErr) })
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		q.Start(ctx)
		t.Cleanup(func() { _ = q.Close() })
		if err := q.Enqueue(ctx, Job{ID: dirtyID, Type: dirtyType, MaxAttempts: 1}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, func() bool { return ran.Load() >= 1 }, 5*time.Second, "db handler did not run")
		_ = q.Close()
		assertScrubbedQueueJSONLogs(t, buf.String())
	})
	t.Run("memoryqueue", func(t *testing.T) {
		buf := &syncBuffer{}
		q := NewMemoryQueue(1, WithLogger(slog.New(slog.NewJSONHandler(buf, nil))))
		var ran atomic.Int32
		q.RegisterHandler(dirtyType, func(context.Context, Job) error { ran.Add(1); return errors.New(dirtyErr) })
		q.Start()
		if err := q.Enqueue(context.Background(), Job{ID: dirtyID, Type: dirtyType, MaxAttempts: 1}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, func() bool { return ran.Load() >= 1 }, 5*time.Second, "memory handler did not run")
		_ = q.Close()
		assertScrubbedQueueJSONLogs(t, buf.String())
	})
	t.Run("gateAllows", func(t *testing.T) {
		buf := &syncBuffer{}
		gateAllows(slog.New(slog.NewJSONHandler(buf, nil)), func(string) bool { panic("gate" + dirtyErr) }, dirtyType, dirtyID)
		assertScrubbedQueueJSONLogs(t, buf.String())
	})
}

func assertScrubbedQueueJSONLogs(t *testing.T, raw string) {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(raw), "\n")
	if len(lines) == 0 || lines[0] == "" {
		t.Fatal("expected at least one log line")
	}
	for i, line := range lines {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line %d invalid JSON: %v\n%s", i, err, line)
		}
		for _, key := range []string{"job_id", "job_type", "err", "panic"} {
			if val, ok := rec[key].(string); ok && strings.ContainsAny(val, "\r\n\x1b\u202e") {
				t.Errorf("log record %d attr %q carried raw control/bidi bytes: %q", i, key, val)
			}
		}
	}
}
