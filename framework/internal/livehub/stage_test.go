package livehub

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/internal/txqueue"
	"github.com/DonaldMurillo/gofastr/internal/liveseam"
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

func mustQueue(t *testing.T, ctx context.Context) txqueue.Queue {
	t.Helper()
	q, ok := db.CommitQueueFromContext(ctx)
	if !ok {
		t.Fatal("no commit queue on ctx")
	}
	tq, _ := txqueue.Of(q)
	return tq
}

// sentEnvs records what h publishes on the lane.
func sentEnvs(h *Hub) func() []envelope {
	var mu sync.Mutex
	var got []envelope
	h.fan.mu.Lock()
	h.fan.send, h.fan.nodeID = func(raw []byte, _ func(error)) {
		_, body, _ := fanout.Unwrap(raw)
		var env envelope
		_ = json.Unmarshal(body, &env)
		mu.Lock()
		got = append(got, env)
		mu.Unlock()
	}, "node"
	h.fan.mu.Unlock()
	return func() []envelope {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(got)
	}
}

func changesIn(envs []envelope) (specific int, wide []string, reset bool) {
	for _, env := range envs {
		for _, g := range env.By {
			specific += len(g.C)
			wide = append(wide, g.W...)
			reset = reset || g.R
		}
	}
	return
}

// One commit is one envelope with one id, and every bump it makes here
// carries that id.
func TestOneCommitIsOneEnvelope(t *testing.T) {
	h, c := projectHub(t, nil)
	sent := sentEnvs(h)
	_, mb, _ := admit(t, h, asUser("u1"), "project/1", "project/2")
	ctx, q := db.WithTxQueue(context.Background(), sqliteTx(t))
	h.Changed(ctx, "issues", "9", map[string]any{"project_id": "1"})
	if err := h.Notify(ctx, c, map[string]string{"id": "2"}); err != nil {
		t.Fatal(err)
	}
	if len(sent()) != 0 || len(mb.takeBumps()) != 0 {
		t.Fatal("something went out before the commit")
	}
	q.RunAfterCommit()
	envs := sent()
	if len(envs) != 1 || envs[0].Ver != envelopeVersion || envs[0].Commit == "" || envs[0].Seq != 1 {
		t.Fatalf("sent %+v, want one numbered envelope with a commit id", envs)
	}
	for _, b := range mb.takeBumps() {
		if b.Commit != envs[0].Commit {
			t.Fatalf("bump of %s carries commit %q, envelope %q", b.Addr, b.Commit, envs[0].Commit)
		}
	}
}

// A released savepoint's changes merge into its parent's batch, so the
// parent holds one bounded batch however many savepoints released into
// it, nested ones included; a rolled-back one never reaches it.
func TestReleasedSavepointsMergeIntoOneBoundedBatch(t *testing.T) {
	h, _ := projectHub(t, nil)
	sent := sentEnvs(h)
	ctx, q := db.WithTxQueue(context.Background(), sqliteTx(t))
	inSavepoint(t, ctx, true, func(outer context.Context) {
		for i := range 1000 {
			inSavepoint(t, outer, true, func(ctx context.Context) {
				inSavepoint(t, ctx, true, func(ctx context.Context) { h.Changed(ctx, "issues", itoa(i), nil) })
			})
			if n := h.batchOn(mustQueue(t, outer)).specific; n > MaxStagedPerTx {
				t.Fatalf("after %d released savepoints the parent holds %d changes, bound is %d", i+1, n, MaxStagedPerTx)
			}
		}
		inSavepoint(t, outer, false, func(ctx context.Context) { h.Changed(ctx, "projects", "1", nil) })
	})
	q.RunAfterCommit()
	envs := sent()
	specific, wide, reset := changesIn(envs)
	if len(envs) != 1 || specific != 0 || !slices.Equal(wide, []string{"issues"}) || reset {
		t.Fatalf("sent %d envelopes with %d changes, wide %v, reset %v; want one with issues wide", len(envs), specific, wide, reset)
	}
}

// Rolled-back savepoints use none of the bound, and one savepoint past
// it sends its entity wide.
func TestRolledBackSavepointsUseNoneOfTheBound(t *testing.T) {
	h, _ := projectHub(t, nil)
	sent := sentEnvs(h)
	ctx, q := db.WithTxQueue(context.Background(), sqliteTx(t))
	for i := range MaxStagedPerTx + 50 {
		inSavepoint(t, ctx, false, func(ctx context.Context) { h.Changed(ctx, "issues", itoa(i), nil) })
	}
	for i := range 5 {
		inSavepoint(t, ctx, true, func(ctx context.Context) { h.Changed(ctx, "issues", "kept"+itoa(i), nil) })
	}
	q.RunAfterCommit()
	if specific, wide, _ := changesIn(sent()); specific != 5 || len(wide) != 0 {
		t.Fatalf("after rolled-back writes, 5 committed ones sent %d changes and wide %v", specific, wide)
	}

	ctx, q = db.WithTxQueue(context.Background(), sqliteTx(t))
	inSavepoint(t, ctx, true, func(ctx context.Context) {
		for i := range MaxStagedPerTx + 10 {
			h.Changed(ctx, "issues", itoa(i), nil)
		}
	})
	q.RunAfterCommit()
	if specific, wide, _ := changesIn(sent()[1:]); specific != 0 || !slices.Equal(wide, []string{"issues"}) {
		t.Fatalf("a savepoint past the bound sent %d changes and wide %v, want issues wide", specific, wide)
	}
}

// Past MaxWideEntities wide entities a tenant's share of the commit stops
// naming anything and resets: every stream of the tenant, here and on
// every replica, rechecks and then re-reads everything.
func TestWideEntitiesPastTheBudgetResetTheTenant(t *testing.T) {
	h, _ := projectHub(t, nil)
	sent := sentEnvs(h)
	_, mb, _ := admit(t, h, asUser("u1"), "project/1")
	_, other, _ := admit(t, h, inTenant(asUser("u1"), "t2"), "project/1")
	ctx, q := db.WithTxQueue(context.Background(), sqliteTx(t))
	for i := range MaxStagedPerTx {
		h.Changed(ctx, "issues", itoa(i), nil)
	}
	for range MaxWideEntities + 1 {
		inSavepoint(t, ctx, true, func(ctx context.Context) { h.Changed(ctx, uniq("wide"), "1", nil) })
	}
	b := h.batchOn(mustQueue(t, ctx))
	if b.specific != 0 || len(b.groups) != 1 || !b.groups[0].R {
		t.Fatalf("past the budget the batch kept %d changes and groups %+v", b.specific, b.groups)
	}
	q.RunAfterCommit()
	if got := mb.takeChecks(); len(got) != 1 || got[0].then != liveseam.ThenReset || got[0].addrs != nil {
		t.Fatalf("the stream here got checks %+v, want one reset check", got)
	}
	if len(other.takeChecks()) != 0 {
		t.Fatal("a reset of one tenant reached another")
	}
	envs := sent()
	if _, _, reset := changesIn(envs); len(envs) != 1 || !reset {
		t.Fatalf("the lane carried %+v, want one reset", envs)
	}

	remote := newTestHub(newMemStore())
	testChannel(remote, "project/{id}", nil)
	_, rmb, _ := admit(t, remote, asUser("u2"), "project/1")
	remote.receive("node", envs[0])
	if got := rmb.takeChecks(); len(got) != 1 || got[0].then != liveseam.ThenReset {
		t.Fatalf("a stream on another replica got checks %+v, want one reset", got)
	}
}

// Past MaxEnvelope bytes every group of the commit resets.
func TestEnvelopeBoundResetsEveryGroup(t *testing.T) {
	h, c := projectHub(t, nil)
	sent := sentEnvs(h)
	ctx, q := db.WithTxQueue(context.Background(), sqliteTx(t))
	h.Changed(inTenant(ctx, "t2"), "issues", "1", nil)
	long := strings.Repeat("x", MaxAddr-len("project/"))
	for range MaxEnvelope/MaxAddr + 1 {
		if err := h.Notify(ctx, c, map[string]string{"id": long}); err != nil {
			t.Fatal(err)
		}
	}
	q.RunAfterCommit()
	envs := sent()
	if len(envs) != 1 || len(envs[0].By) != 2 {
		t.Fatalf("sent %+v", envs)
	}
	for _, g := range envs[0].By {
		if !g.R || len(g.B) != 0 || len(g.C) != 0 {
			t.Fatalf("group %q past the envelope bound: %+v, want a reset", g.T, g)
		}
	}
}

// A write on a savepoint's context after the savepoint released goes to
// the parent's batch, and one after the commit goes out at once.
func TestLateWritesFollowTheQueue(t *testing.T) {
	h, _ := projectHub(t, nil)
	sent := sentEnvs(h)
	ctx, q := db.WithTxQueue(context.Background(), sqliteTx(t))
	var sp context.Context
	inSavepoint(t, ctx, true, func(ctx context.Context) {
		h.Changed(ctx, "issues", "1", nil)
		sp = ctx
	})
	h.Changed(sp, "issues", "2", nil)
	if len(sent()) != 0 {
		t.Fatal("sent before the commit")
	}
	q.RunAfterCommit()
	if specific, _, _ := changesIn(sent()); len(sent()) != 1 || specific != 2 {
		t.Fatalf("the commit sent %+v, want one envelope with both changes", sent())
	}
	h.Changed(sp, "issues", "3", nil)
	if envs := sent(); len(envs) != 2 || envs[1].By[0].C[0].I != "3" {
		t.Fatalf("a write after the commit sent %+v, want it at once", envs)
	}
}

// A rolled-back transaction or savepoint sends nothing.
func TestRollbackDropsStagedChange(t *testing.T) {
	h, _ := projectHub(t, nil)
	_, mb, _ := admit(t, h, asUser("u1"), "project/1")
	ctx, _ := db.WithTxQueue(context.Background(), &sql.Tx{})
	h.Changed(ctx, "issues", "1", map[string]any{"project_id": "1"})
	if len(mb.takeBumps()) != 0 {
		t.Fatal("a write whose transaction never committed bumped")
	}
	ctx, q := db.WithTxQueue(context.Background(), sqliteTx(t))
	inSavepoint(t, ctx, false, func(ctx context.Context) { h.Changed(ctx, "issues", "1", map[string]any{"project_id": "1"}) })
	q.RunAfterCommit()
	if len(mb.takeBumps()) != 0 {
		t.Fatal("a write in a rolled-back savepoint bumped")
	}
}

// A write in a transaction with no commit queue cannot wait for the
// commit: Stage refuses it, and the CRUD path logs it once.
func TestWriteWithNoQueueIsRefused(t *testing.T) {
	h, c := projectHub(t, nil)
	var logged bytes.Buffer
	h.env.Logger = slog.New(slog.NewTextHandler(&logged, nil))
	_, mb, _ := admit(t, h, asUser("u1"), "project/1")
	ctx := db.WithTx(context.Background(), &sql.Tx{})
	if err := h.Stage(ctx, "issues", "1", nil); !errors.Is(err, ErrNoCommitQueue) {
		t.Fatalf("Stage answered %v, want ErrNoCommitQueue", err)
	}
	if err := h.Notify(ctx, c, map[string]string{"id": "1"}); !errors.Is(err, ErrNoCommitQueue) {
		t.Fatalf("Notify answered %v, want ErrNoCommitQueue", err)
	}
	h.Changed(ctx, "issues", "1", nil)
	h.Changed(ctx, "issues", "1", nil)
	if len(mb.takeBumps()) != 0 {
		t.Fatal("a write with no queue bumped before its commit")
	}
	if n := strings.Count(logged.String(), "reached no page"); n != 1 {
		t.Fatalf("logged the refusal %d times, want once:\n%s", n, logged.String())
	}
}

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

// A savepoint released after its batch took the slot but before the hook
// went on still merges that batch into the parent's.
func TestSavepointReleasedBeforeItsHookStillMerges(t *testing.T) {
	h, _ := projectHub(t, nil)
	sent := sentEnvs(h)
	tx := sqliteTx(t)
	ctx, q := db.WithTxQueue(t.Context(), tx)
	h.Changed(ctx, "issues", "1", nil)
	ready, resume, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	inSavepoint(t, ctx, true, func(sp context.Context) {
		p := pausedQueue{mustQueue(t, sp), ready, resume}
		go func() {
			defer close(done)
			h.batchOn(p).add(nil, staged{change: &wireChange{E: "issues", I: "2"}})
		}()
		<-ready
	})
	close(resume)
	<-done
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	q.RunAfterCommit()
	if specific, _, _ := changesIn(sent()); len(sent()) != 1 || specific != 2 {
		t.Fatalf("sent %+v, want one envelope with both changes", sent())
	}
}

// The first write on a savepoint's context after it released, before the
// parent has a batch, merges into the parent at once.
func TestFirstWriteAfterReleaseMergesIntoTheParent(t *testing.T) {
	h, _ := projectHub(t, nil)
	sent := sentEnvs(h)
	tx := sqliteTx(t)
	ctx, q := db.WithTxQueue(t.Context(), tx)
	var sp context.Context
	inSavepoint(t, ctx, true, func(ctx context.Context) { sp = ctx })
	staged := make(chan struct{})
	go func() {
		defer close(staged)
		h.Changed(sp, "issues", "1", nil)
	}()
	select {
	case <-staged:
	case <-time.After(5 * time.Second):
		t.Fatal("staging on a released savepoint's queue hung")
	}
	h.Changed(ctx, "issues", "2", nil)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	q.RunAfterCommit()
	if specific, _, _ := changesIn(sent()); len(sent()) != 1 || specific != 2 {
		t.Fatalf("sent %+v, want one envelope with both changes", sent())
	}
}

// An App that declares no live data publishes nothing, even with a lane.
func TestOnlyAnAppWithLiveDataPublishes(t *testing.T) {
	h := newTestHub(newMemStore())
	sent := sentEnvs(h)
	h.Changed(context.Background(), "issues", "1", nil)
	if len(sent()) != 0 {
		t.Fatal("an App with no live data published a write")
	}
	testChannel(h, "project/{id}", nil)
	h.Changed(context.Background(), "issues", "1", nil)
	if len(sent()) != 1 {
		t.Fatal("an App with a channel did not publish a write")
	}
}
