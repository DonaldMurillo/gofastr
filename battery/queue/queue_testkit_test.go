package queue

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func mustf(t testing.TB, err error, format string, args ...any) {
	t.Helper()
	if err != nil {
		t.Fatalf(format+": %v", append(args, err)...)
	}
}

func mustVal[T any](v T, err error) func(testing.TB) T {
	return func(t testing.TB) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func err2[T any](_ T, err error) error { return err }

func wantEq[T comparable](t testing.TB, got, want T, label ...string) {
	t.Helper()
	if got != want {
		if len(label) > 0 {
			t.Fatalf("%s = %v, want %v", label[0], got, want)
		}
		t.Fatalf("got %v, want %v", got, want)
	}
}

func checkEq[T comparable](t testing.TB, got, want T, label ...string) {
	t.Helper()
	if got != want {
		if len(label) > 0 {
			t.Errorf("%s = %v, want %v", label[0], got, want)
		} else {
			t.Errorf("got %v, want %v", got, want)
		}
	}
}

func wantErrIs(t testing.TB, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("err = %v, want %v", err, target)
	}
}

func wantTrue(t testing.TB, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

func checkTrue(t testing.TB, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Errorf(format, args...)
	}
}

func wantContains(t testing.TB, s, sub string) {
	t.Helper()
	if !strings.Contains(s, sub) {
		t.Fatalf("got %q, want substring %q", s, sub)
	}
}

func openMemQueueDB(t *testing.T) *sql.DB {
	t.Helper()
	return sqltest.OpenMemory(t)
}

func openQueueFileDB(t *testing.T, file string, busyTimeoutMS, maxConns int) *sql.DB {
	t.Helper()
	dsn := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), file)) +
		fmt.Sprintf("?_busy_timeout=%d&_journal_mode=WAL", busyTimeoutMS)
	db := mustVal(sql.Open("sqlite3", dsn))(t)
	db.SetMaxOpenConns(maxConns)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func newTestMemQueue(t *testing.T, workers int, opts ...MemoryQueueOption) *MemoryQueue {
	t.Helper()
	q := NewMemoryQueue(workers, opts...)
	t.Cleanup(func() { _ = q.Close() })
	return q
}

func userJob(id, user string) Job {
	return Job{ID: id, Type: "mail", UserID: user, Payload: json.RawMessage(`{"to":"` + user + `-secret"}`)}
}

func memHolds(q *MemoryQueue, s string) []string {
	var out []string
	q.pmu.Lock()
	for _, pj := range q.pending.items {
		if strings.Contains(string(pj.job.Payload), s) {
			out = append(out, "pending")
		}
	}
	q.pmu.Unlock()
	q.inflightMu.Lock()
	for _, j := range q.inflight {
		if strings.Contains(string(j.Payload), s) {
			out = append(out, "inflight")
		}
	}
	q.inflightMu.Unlock()
	q.deadMu.Lock()
	for _, d := range q.dead {
		if strings.Contains(string(d.job.Payload), s) {
			out = append(out, "dead")
		}
	}
	q.deadMu.Unlock()
	return out
}

type pauseCtx struct {
	context.Context
	arrived, release chan struct{}
	once             sync.Once
}

func (c *pauseCtx) Done() <-chan struct{} {
	c.once.Do(func() { close(c.arrived); <-c.release })
	return nil
}

func driveToFailure(t *testing.T, q Queue) string {
	t.Helper()
	ctx := context.Background()
	mustf(t, q.Enqueue(ctx, Job{Type: "x", Payload: json.RawMessage(`{}`), MaxAttempts: 1}), "enqueue")
	job := mustVal(q.Dequeue(ctx))(t)
	mustf(t, q.Nack(ctx, job), "nack")
	return job.ID
}

func awaitErr(t *testing.T, ch <-chan error, d time.Duration) (error, bool) {
	t.Helper()
	select {
	case err := <-ch:
		return err, true
	case <-time.After(d):
		return nil, false
	}
}
