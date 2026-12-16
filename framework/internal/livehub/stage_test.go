package livehub

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/framework/db"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

// sqliteTx begins a transaction on a fresh in-memory database, so
// db.InSavepoint runs real savepoints and releases their queues.
func sqliteTx(t *testing.T) *sql.Tx {
	t.Helper()
	d, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	d.SetMaxOpenConns(1)
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = tx.Rollback()
		_ = d.Close()
	})
	return tx
}

var errRollBack = errors.New("roll back")

// inSavepoint runs fn in a savepoint of ctx's transaction, released when
// release is set and rolled back otherwise.
func inSavepoint(t *testing.T, ctx context.Context, release bool, fn func(ctx context.Context)) {
	t.Helper()
	tx, _ := db.TxFromContext(ctx)
	err := db.InSavepoint(ctx, tx, func(ctx context.Context, _ *sql.Tx) error {
		fn(ctx)
		if release {
			return nil
		}
		return errRollBack
	})
	if release && err != nil || !release && !errors.Is(err, errRollBack) {
		t.Fatalf("savepoint: %v", err)
	}
}

// sentMsgs records what h publishes on the lane.
func sentMsgs(h *Hub) *[]wireMsg {
	var got []wireMsg
	h.fan.send, h.fan.nodeID = func(raw []byte, _ func(error)) {
		_, body, _ := fanout.Unwrap(raw)
		var m wireMsg
		_ = json.Unmarshal(body, &m)
		got = append(got, m)
	}, "node"
	return &got
}

// Astra 8: a released savepoint's changes merge into its parent's batch,
// so the parent holds one bounded batch however many savepoints released
// into it, nested ones included; a rolled-back one never reaches it.
func TestReleasedSavepointsMergeIntoOneBoundedBatch(t *testing.T) {
	h := newTestHub(newMemStore())
	e := uniq("ent")
	valField(h, e)
	got := sentMsgs(h)

	ctx, q := db.WithTxQueue(context.Background(), sqliteTx(t))
	inSavepoint(t, ctx, true, func(outer context.Context) {
		for i := range 1000 {
			inSavepoint(t, outer, true, func(ctx context.Context) {
				inSavepoint(t, ctx, true, func(ctx context.Context) { h.Changed(ctx, e, itoa(i), nil) })
			})
			if n := len(h.batchOn(mustQueue(t, outer)).changes); n > MaxStagedPerTx {
				t.Fatalf("after %d released savepoints the parent holds %d changes, bound is %d", i+1, n, MaxStagedPerTx)
			}
		}
		inSavepoint(t, outer, false, func(ctx context.Context) { h.Changed(ctx, uniq("gone"), "1", nil) })
	})
	if b := h.batchOn(mustQueue(t, ctx)); len(b.changes) > MaxStagedPerTx || !b.wide[e] || len(b.wide) != 1 {
		t.Fatalf("the outermost batch holds %d changes and wide %v, want %s wide", len(b.changes), b.wide, e)
	}
	q.RunAfterCommit()
	if len(*got) != 1 {
		t.Fatalf("one transaction sent %d messages, want 1", len(*got))
	}
	if c := (*got)[0].Changes; len(c) != 1 || !c[0].Wide || c[0].Entity != e {
		t.Fatalf("sent %+v, want one entity-wide change of %s", c, e)
	}
}

// Astra 8: past MaxWideEntities entity-wide changes, a transaction stops
// naming entities and resyncs every stream, here and on every replica.
func TestWideEntitiesPastTheBudgetResyncEveryStream(t *testing.T) {
	h := newTestHub(newMemStore())
	e := uniq("ent")
	valField(h, e)
	got := sentMsgs(h)
	c := newFakeConn("c1", "u1")
	h.Open(c)

	ctx, q := db.WithTxQueue(context.Background(), sqliteTx(t))
	for i := range MaxStagedPerTx {
		h.Changed(ctx, e, itoa(i), nil)
	}
	for range MaxWideEntities + 1 {
		inSavepoint(t, ctx, true, func(ctx context.Context) { h.Changed(ctx, uniq("wide"), "1", nil) })
	}
	b := h.batchOn(mustQueue(t, ctx))
	if !b.all || len(b.changes) != 0 || len(b.wide) != 0 {
		t.Fatalf("past the budget the batch kept %d changes and %d wide entities", len(b.changes), len(b.wide))
	}
	q.RunAfterCommit()
	if c.resyncCount() != 1 {
		t.Fatalf("the stream here resynced %d times, want 1", c.resyncCount())
	}
	if len(*got) != 1 || !(*got)[0].Resync || len((*got)[0].Changes) != 0 {
		t.Fatalf("the lane carried %+v, want one resync", *got)
	}

	other := newTestHub(newMemStore())
	oc := newFakeConn("c2", "u2")
	other.Open(oc)
	other.receive("node", wireMsg{Seq: 1})
	other.receive("node", (*got)[0])
	if oc.resyncCount() != 1 {
		t.Fatalf("a stream on another replica resynced %d times, want 1", oc.resyncCount())
	}
}

// A write on a savepoint's context after the savepoint released goes to
// the parent's batch, and one after the commit goes out at once.
func TestLateWritesFollowTheQueue(t *testing.T) {
	h := newTestHub(newMemStore())
	e := uniq("ent")
	valField(h, e)
	got := sentMsgs(h)

	ctx, q := db.WithTxQueue(context.Background(), sqliteTx(t))
	var sp context.Context
	inSavepoint(t, ctx, true, func(ctx context.Context) {
		h.Changed(ctx, e, "1", nil)
		sp = ctx
	})
	h.Changed(sp, e, "2", nil)
	if len(*got) != 0 {
		t.Fatalf("sent before the commit: %+v", *got)
	}
	q.RunAfterCommit()
	if len(*got) != 1 || len((*got)[0].Changes) != 2 {
		t.Fatalf("the commit sent %+v, want one message with both changes", *got)
	}
	h.Changed(sp, e, "3", nil)
	if len(*got) != 2 || (*got)[1].Changes[0].ID != "3" {
		t.Fatalf("a write after the commit sent %+v, want it at once", *got)
	}
}
