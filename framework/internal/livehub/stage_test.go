package livehub

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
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
	// The batch itself resets, not only the lane's copy of it.
	for _, g := range h.batchOn(mustQueue(t, ctx)).groups {
		if !g.R {
			t.Fatalf("staged group %q past the envelope bound is no reset", g.T)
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

// sentBodies records the size of each envelope h publishes on the lane.
func sentBodies(h *Hub) func() []int {
	var mu sync.Mutex
	var got []int
	h.fan.mu.Lock()
	h.fan.send, h.fan.nodeID = func(raw []byte, _ func(error)) {
		_, body, _ := fanout.Unwrap(raw)
		mu.Lock()
		got = append(got, len(body))
		mu.Unlock()
	}, "node"
	h.fan.mu.Unlock()
	return func() []int {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(got)
	}
}

// A transaction that writes one row in each of many tenants stays within
// MaxEnvelope bytes on the lane and in the batch: past the bound every
// tenant's share is a reset, and when even the resets do not fit the
// commit is one reset of every tenant, which this replica and the others
// both apply.
func TestManyTenantsKeepTheEnvelopeBounded(t *testing.T) {
	manyTenantsCommit(t, 2000, false)
	manyTenantsCommit(t, 6000, true)
}

// manyTenantsCommit commits one write in each of tenants tenants and
// checks the batch, the lane, a stream and the writer's receipt.
func manyTenantsCommit(t *testing.T, tenants int, all bool) {
	t.Helper()
	h, _ := projectHub(t, nil)
	sizes := sentBodies(h)
	ctx, q := db.WithTxQueue(context.Background(), sqliteTx(t))
	viewer := inTenant(asUser("u1"), "t0007")
	_, mb, _ := admit(t, h, viewer, "project/1")
	_, rc := receiptFor(t, viewer, "project/1")
	for i := range tenants {
		h.Changed(WithReceipt(inTenant(ctx, fmt.Sprintf("t%04d", i)), rc), "issues", "1", map[string]any{"project_id": "1"})
	}
	b := h.batchOn(mustQueue(t, ctx))
	b.mu.Lock()
	raw, err := json.Marshal(envelope{Ver: envelopeVersion, Seq: math.MaxUint64, Commit: newCommitID(), By: b.groups})
	groups := slices.Clone(b.groups)
	b.mu.Unlock()
	where := fmt.Sprintf("%d tenants staged", tenants)
	if err != nil || len(raw) > MaxEnvelope {
		t.Fatalf("%s: the batch encodes to %d bytes, past %d", where, len(raw), MaxEnvelope)
	}
	checkResets(t, where, groups, tenants, all)
	q.RunAfterCommit()
	if got := sizes(); len(got) != 1 || got[0] > MaxEnvelope {
		t.Fatalf("%d tenants: the lane carried envelopes of %v bytes, want one within %d", tenants, got, MaxEnvelope)
	}
	if got := mb.resetChecks(); got != 1 {
		t.Fatalf("%d tenants: the stream in t0007 got %d reset checks, want 1", tenants, got)
	}
	if got := h.ReceiptHeader(viewer, rc); got != `{"r":1}` {
		t.Fatalf("%d tenants: the writer's receipt in t0007 is %q, want a reset", tenants, got)
	}
}

// checkResets fails t unless groups are one reset per tenant, or the one
// reset of every tenant when all is set.
func checkResets(t *testing.T, where string, groups []*group, tenants int, all bool) {
	t.Helper()
	switch {
	case all && (len(groups) != 1 || !groups[0].A):
		t.Fatalf("%s: %d groups, want one reset of every tenant", where, len(groups))
	case !all && len(groups) != tenants:
		t.Fatalf("%s: %d groups, want a reset per tenant", where, len(groups))
	}
	for _, g := range groups {
		if !g.R || len(g.C) != 0 {
			t.Fatalf("%s: group %q is no reset", where, g.T)
		}
	}
}

// The lane re-encodes an envelope its batch let past MaxEnvelope: every
// group as a reset, and when the resets do not fit either, one reset of
// every tenant.
func TestLaneRefitsAnOversizedEnvelope(t *testing.T) {
	for _, c := range []struct {
		tenants, changes int
		all              bool
	}{{50, 100, false}, {6000, 1, true}} {
		h := newTestHub(newMemStore())
		var body []byte
		h.fan.mu.Lock()
		h.fan.send, h.fan.nodeID = func(raw []byte, _ func(error)) { _, body, _ = fanout.Unwrap(raw) }, "node"
		h.fan.mu.Unlock()
		var groups []*group
		for i := range c.tenants {
			g := &group{T: fmt.Sprintf("t%04d", i)}
			for j := range c.changes {
				g.C = append(g.C, wireChange{E: "issues", I: itoa(j)})
			}
			groups = append(groups, g)
		}
		h.fan.publish("x", groups)
		var env envelope
		if err := json.Unmarshal(body, &env); err != nil || len(body) > MaxEnvelope {
			t.Fatalf("%d tenants: the lane carried %d bytes, want at most %d: %v", c.tenants, len(body), MaxEnvelope, err)
		}
		checkResets(t, fmt.Sprintf("%d tenants on the lane", c.tenants), env.By, c.tenants, c.all)
	}
}

// One reset of every tenant reaches every stream on another replica.
func TestEveryTenantResetReachesEveryReplica(t *testing.T) {
	h, _ := projectHub(t, nil)
	_, a, _ := admit(t, h, inTenant(asUser("u1"), "t1"), "project/1")
	_, b, _ := admit(t, h, inTenant(asUser("u2"), "t2"))
	h.receive("other", envelope{Ver: envelopeVersion, Seq: 1, Commit: "x", By: []*group{{R: true, A: true}}})
	if a.resetChecks() != 1 || b.resetChecks() != 1 {
		t.Fatalf("reset checks %d and %d, want 1 on every stream", a.resetChecks(), b.resetChecks())
	}
}

// A released savepoint's wide entities count toward MaxEnvelope in the
// parent's batch.
func TestReleasedWideEntitiesCountTowardTheEnvelope(t *testing.T) {
	var b batch
	g := &group{T: "t1"}
	for i := range MaxWideEntities {
		g.W = append(g.W, fmt.Sprintf("%04d%s", i, strings.Repeat("e", 1100)))
	}
	if !b.absorb([]*group{g}, nil) {
		t.Fatal("the batch refused a released savepoint")
	}
	raw, err := json.Marshal(b.groups)
	if err != nil || len(raw) > envelopeRoom {
		t.Fatalf("the batch holds %d bytes of groups, past %d", len(raw), envelopeRoom)
	}
	if len(b.groups) != 1 || !b.groups[0].R {
		t.Fatalf("groups %+v, want t1 reset", b.groups)
	}
}

// A savepoint that became the one reset of every tenant stays that once
// it releases into its parent, with its check kept as a check of every
// stream: a stream in a tenant the parent never wrote gets an explicit
// recheck, then a reset.
func TestEveryTenantResetSurvivesTheSavepointRelease(t *testing.T) {
	h, _ := projectHub(t, nil)
	acme := inTenant(asUser("u1"), "acme")
	_, mb, _ := admit(t, h, acme, "project/1")
	ctx, q := db.WithTxQueue(context.Background(), sqliteTx(t))
	h.Changed(inTenant(ctx, "other"), "issues", "1", nil)
	inSavepoint(t, ctx, true, func(ctx context.Context) {
		if err := h.RecheckUser(inTenant(ctx, "acme"), "u1"); err != nil {
			t.Fatal(err)
		}
		for i := range 6000 {
			h.Changed(inTenant(ctx, fmt.Sprintf("t%04d", i)), "issues", "1", nil)
		}
	})
	b := h.batchOn(mustQueue(t, ctx))
	if len(b.groups) != 1 || !b.groups[0].A || b.groups[0].Check == nil || !b.groups[0].Check.All {
		t.Fatalf("the parent turned the savepoint's reset of every tenant into %d groups, first %+v", len(b.groups), b.groups[0])
	}
	q.RunAfterCommit()
	if !explicitBeforeReset(mb.takeChecks()) {
		t.Fatal("a stream in a tenant the savepoint checked got no explicit check before the reset")
	}
}

// A commit whose checks of one tenant pass the envelope bound checks
// and resets that tenant only, in the batch and on the lane: the check
// list becomes a check of every stream of the tenant, and a stream in
// another tenant gets no check at all.
func TestManyChecksInOneTenantStayInIt(t *testing.T) {
	h, c := projectHub(t, nil)
	_, in, _ := admit(t, h, inTenant(asUser("u1"), "t1"), "project/1")
	_, out, _ := admit(t, h, inTenant(asUser("u2"), "t2"), "project/1")
	ctx, q := db.WithTxQueue(context.Background(), sqliteTx(t))
	for i := range 6000 {
		if err := h.RecheckAddress(inTenant(ctx, "t1"), c, map[string]string{"id": itoa(i)}); err != nil {
			t.Fatal(err)
		}
	}
	b := h.batchOn(mustQueue(t, ctx))
	checkWholeTenant(t, "the batch", b.groups)
	q.RunAfterCommit()
	if !explicitBeforeReset(in.takeChecks()) {
		t.Fatal("the checked tenant's stream got no explicit check before its reset")
	}
	if got := out.takeChecks(); len(got) != 0 {
		t.Fatalf("a stream in another tenant got checks %+v", got)
	}
	g := &group{T: "t1", Check: &wireCheck{}}
	for i := range 6000 {
		g.Check.Addrs = append(g.Check.Addrs, fmt.Sprintf("project/%d", i))
	}
	body, err := fitEnvelope(envelope{Ver: envelopeVersion, Seq: 1, Commit: "x", By: []*group{g}})
	var env envelope
	if err != nil || len(body) > MaxEnvelope || json.Unmarshal(body, &env) != nil {
		t.Fatalf("the lane carried %d bytes, want at most %d: %v", len(body), MaxEnvelope, err)
	}
	checkWholeTenant(t, "the lane", env.By)
}

// checkWholeTenant fails t unless groups are one reset of t1 with a
// check of every stream of t1.
func checkWholeTenant(t *testing.T, where string, groups []*group) {
	t.Helper()
	if len(groups) != 1 {
		t.Fatalf("%s: %d groups, want t1's", where, len(groups))
	}
	g := groups[0]
	if g.T != "t1" || !g.R || g.A || g.Check == nil || !g.Check.All {
		t.Fatalf("%s: group %q reset %v every tenant %v check %+v, want a reset of t1 checking all of it", where, g.T, g.R, g.A, g.Check)
	}
}
