package livehub

import (
	"context"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/internal/txqueue"
)

// pausedQueue holds OnRelease until resume closes, so a test can release
// the savepoint between a batch's Slot and its release hook.
type pausedQueue struct {
	txqueue.Queue
	ready, resume chan struct{}
}

func (p pausedQueue) OnRelease(fn func(txqueue.Queue)) bool {
	close(p.ready)
	<-p.resume
	return p.Queue.OnRelease(fn)
}

// Astra round 3, finding 2: a savepoint released after its batch took the
// slot but before the hook went on still merges that batch into the
// parent's, so both changes go out after the commit.
func TestSavepointReleasedBeforeItsHookStillMerges(t *testing.T) {
	h := newTestHub(newMemStore())
	valField(h, "e")
	got := sentMsgs(h)
	tx := sqliteTx(t)
	ctx, q := db.WithTxQueue(t.Context(), tx)
	h.Changed(ctx, "e", "1", nil)
	ready, resume, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	inSavepoint(t, ctx, true, func(sp context.Context) {
		p := pausedQueue{mustQueue(t, sp), ready, resume}
		go func() {
			defer close(done)
			h.batchOn(p).add(change{entity: "e", id: "2"})
		}()
		<-ready
	})
	close(resume)
	<-done
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	q.RunAfterCommit()
	if len(*got) != 1 || len((*got)[0].Changes) != 2 {
		t.Fatalf("sent %+v, want one message with both changes", *got)
	}
}

// The first write on a savepoint's context after it released, before the
// parent has a batch, makes the savepoint's own batch and merges it at once
// rather than hooking the parent's batch to itself.
func TestFirstWriteAfterReleaseMergesIntoTheParent(t *testing.T) {
	h := newTestHub(newMemStore())
	valField(h, "e")
	got := sentMsgs(h)
	tx := sqliteTx(t)
	ctx, q := db.WithTxQueue(t.Context(), tx)
	var sp context.Context
	inSavepoint(t, ctx, true, func(ctx context.Context) { sp = ctx })
	staged := make(chan struct{})
	go func() {
		defer close(staged)
		h.Changed(sp, "e", "1", nil)
	}()
	select {
	case <-staged:
	case <-time.After(5 * time.Second):
		t.Fatal("staging on a released savepoint's queue hung")
	}
	h.Changed(ctx, "e", "2", nil)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	q.RunAfterCommit()
	if len(*got) != 1 || len((*got)[0].Changes) != 2 {
		t.Fatalf("sent %+v, want one message with both changes", *got)
	}
}
