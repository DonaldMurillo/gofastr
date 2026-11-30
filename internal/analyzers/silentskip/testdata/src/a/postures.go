package a

import (
	"context"
	"time"
)

func (q *queue) noteOutage() {}

// A select in the block is a wait.
func (q *queue) selectWait(ctx context.Context) {
	for {
		if _, err := q.dequeue(ctx); err != nil { // want `err is waited out and retried`
			select {
			case <-q.stop:
				return
			case <-ctx.Done():
				return
			}
			continue
		}
	}
}

// An else branch decides the error's other side: quiet.
func (q *queue) withElse(ctx context.Context) {
	for {
		if _, err := q.dequeue(ctx); err != nil {
			time.Sleep(time.Millisecond)
			continue
		} else {
			q.run(nil)
		}
	}
}

// A note-named helper leaves a trace: quiet.
func (q *queue) noted(ctx context.Context) {
	for {
		if _, err := q.dequeue(ctx); err != nil {
			q.noteOutage()
			time.Sleep(time.Millisecond)
			continue
		}
	}
}

// A condition that is not the bare err != nil looked at the error: quiet.
func (q *queue) lookedAt(ctx context.Context) {
	for {
		if _, err := q.dequeue(ctx); err != nil && !q.failing {
			time.Sleep(time.Millisecond)
			continue
		}
	}
}

// The success side waiting is no skipped error: quiet.
func (q *queue) successWaits(ctx context.Context) {
	for {
		if _, err := q.dequeue(ctx); err == nil {
			time.Sleep(time.Millisecond)
			continue
		}
	}
}

// A loop inside a function literal is checked once, as its own loop.
func (q *queue) literalLoop(ctx context.Context) func() {
	return func() {
		for {
			if _, err := q.dequeue(ctx); err != nil { // want `err is waited out and retried`
				time.Sleep(time.Millisecond)
				continue
			}
		}
	}
}

// A block that waits but ends without continue is not a retry: quiet.
func (q *queue) waitsThenReturns(ctx context.Context) {
	for {
		if _, err := q.dequeue(ctx); err != nil {
			time.Sleep(time.Millisecond)
			return
		}
	}
}
