package framework

import (
	"context"
	"sync/atomic"
	"testing"
)

// blockingQueue's Start runs until its context ends, as queue.Scheduler's does.
type blockingQueue struct {
	returned, closedFirst atomic.Bool
	panics                bool
}

func (q *blockingQueue) StartBlocks() bool { return true }

func (q *blockingQueue) Start(ctx context.Context) {
	if q.panics {
		panic("start")
	}
	<-ctx.Done()
	q.returned.Store(true)
}

func (q *blockingQueue) Close() error {
	q.closedFirst.Store(!q.returned.Load())
	return nil
}

func TestAddQueueRunsABlockingStartOnItsOwnGoroutine(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware())
	q := &blockingQueue{}
	app.AddQueue(q)
	if err := app.runStartHooks(); err != nil {
		t.Fatal(err)
	}
	if err := app.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !q.returned.Load() || q.closedFirst.Load() {
		t.Fatalf("Start returned = %v, Close ran before it = %v; want Close after Start returned", q.returned.Load(), q.closedFirst.Load())
	}
}

func TestAddQueueContainsABlockingStartPanic(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware())
	app.AddQueue(&blockingQueue{panics: true})
	if err := app.runStartHooks(); err != nil {
		t.Fatal(err)
	}
	if err := app.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
}
