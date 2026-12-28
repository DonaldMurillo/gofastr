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
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/internal/txqueue"
	"github.com/DonaldMurillo/gofastr/internal/liveseam"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func sqliteTx(t *testing.T) *sql.Tx {
	t.Helper()
	d := must(sql.Open("sqlite", ":memory:"))(t)
	d.SetMaxOpenConns(1)
	tx := must(d.Begin())(t)
	t.Cleanup(func() { _ = tx.Rollback(); _ = d.Close() })
	return tx
}

var errRollBack = errors.New("roll back")

func inSavepoint(t *testing.T, ctx context.Context, release bool, fn func(context.Context)) {
	t.Helper()
	tx, _ := db.TxFromContext(ctx)
	err := db.InSavepoint(ctx, tx, func(ctx context.Context, _ *sql.Tx) error {
		fn(ctx)
		if release {
			return nil
		}
		return errRollBack
	})
	req(t, (release && err == nil) || (!release && errors.Is(err, errRollBack)), "savepoint: %v", err)
}

func mustQueue(t *testing.T, ctx context.Context) txqueue.Queue {
	t.Helper()
	q, ok := db.CommitQueueFromContext(ctx)
	req(t, ok, "no commit queue on ctx")
	tq, _ := txqueue.Of(q)
	return tq
}

func captureLane(h *Hub) func() [][]byte {
	var mu sync.Mutex
	var bodies [][]byte
	h.fan.mu.Lock()
	h.fan.send, h.fan.nodeID = func(raw []byte, _ func(error)) {
		_, body, _ := fanout.Unwrap(raw)
		mu.Lock()
		bodies = append(bodies, slices.Clone(body))
		mu.Unlock()
	}, "node"
	h.fan.mu.Unlock()
	return func() [][]byte {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(bodies)
	}
}

func sentEnvs(h *Hub) func() []envelope {
	raw := captureLane(h)
	return func() []envelope {
		bs := raw()
		out := make([]envelope, len(bs))
		for i, b := range bs {
			_ = json.Unmarshal(b, &out[i])
		}
		return out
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

func mustFitEnvelope(t *testing.T, groups ...*group) envelope {
	t.Helper()
	body, err := fitEnvelope(envelope{Ver: envelopeVersion, Seq: 1, Commit: "x", By: groups})
	var env envelope
	req(t, err == nil && len(body) <= MaxEnvelope && json.Unmarshal(body, &env) == nil, "len=%d err=%v", len(body), err)
	return env
}

func onLane(t *testing.T, f fanout.Fanout) *Hub {
	t.Helper()
	h := newTestHub(newMemStore())
	t.Cleanup(must(h.SetFanout(f))(t))
	return h
}

// --- Staging & Savepoint tests ---

func TestOneCommitIsOneEnvelope(t *testing.T) {
	h, c := projectHub(t, nil)
	sent := sentEnvs(h)
	_, mb, _ := admit(t, h, asUser("u1"), "project/1", "project/2")
	ctx, q := db.WithTxQueue(bg, sqliteTx(t))
	h.Changed(ctx, "issues", "9", map[string]any{"project_id": "1"})
	noErr(t, h.Notify(ctx, c, map[string]string{"id": "2"}))
	req(t, len(sent()) == 0 && len(mb.takeBumps()) == 0, "sent before commit")
	q.RunAfterCommit()
	envs := sent()
	req(t, len(envs) == 1 && envs[0].Ver == envelopeVersion && envs[0].Commit != "" && envs[0].Seq == 1, "envs=%+v", envs)
	for _, b := range mb.takeBumps() {
		req(t, b.Commit == envs[0].Commit, "commit mismatch")
	}
}

func TestReleasedSavepointsMergeIntoOneBoundedBatch(t *testing.T) {
	h, _ := projectHub(t, nil)
	sent := sentEnvs(h)
	ctx, q := db.WithTxQueue(bg, sqliteTx(t))
	inSavepoint(t, ctx, true, func(outer context.Context) {
		for i := range 1000 {
			inSavepoint(t, outer, true, func(ctx context.Context) {
				inSavepoint(t, ctx, true, func(ctx context.Context) { h.Changed(ctx, "issues", itoa(i), nil) })
			})
			req(t, h.batchOn(mustQueue(t, outer)).specific <= MaxStagedPerTx, "exceeded bound")
		}
		inSavepoint(t, outer, false, func(ctx context.Context) { h.Changed(ctx, "projects", "1", nil) })
	})
	q.RunAfterCommit()
	envs := sent()
	specific, wide, reset := changesIn(envs)
	req(t, len(envs) == 1 && specific == 0 && slices.Equal(wide, []string{"issues"}) && !reset, "specific=%d wide=%v reset=%v", specific, wide, reset)
}

func TestRolledBackSavepointsUseNoneOfTheBound(t *testing.T) {
	h, _ := projectHub(t, nil)
	sent := sentEnvs(h)
	ctx, q := db.WithTxQueue(bg, sqliteTx(t))
	for i := range MaxStagedPerTx + 50 {
		inSavepoint(t, ctx, false, func(ctx context.Context) { h.Changed(ctx, "issues", itoa(i), nil) })
	}
	for i := range 5 {
		inSavepoint(t, ctx, true, func(ctx context.Context) { h.Changed(ctx, "issues", "kept"+itoa(i), nil) })
	}
	q.RunAfterCommit()
	specific, wide, _ := changesIn(sent())
	req(t, specific == 5 && len(wide) == 0, "specific=%d wide=%v", specific, wide)

	ctx, q = db.WithTxQueue(bg, sqliteTx(t))
	inSavepoint(t, ctx, true, func(ctx context.Context) {
		for i := range MaxStagedPerTx + 10 {
			h.Changed(ctx, "issues", itoa(i), nil)
		}
	})
	q.RunAfterCommit()
	specific, wide, _ = changesIn(sent()[1:])
	req(t, specific == 0 && slices.Equal(wide, []string{"issues"}), "specific=%d wide=%v", specific, wide)
}

func TestWideEntitiesPastTheBudgetResetTheTenant(t *testing.T) {
	h, _ := projectHub(t, nil)
	sent := sentEnvs(h)
	_, mb, _ := admit(t, h, asUser("u1"), "project/1")
	_, other, _ := admit(t, h, inTenant(asUser("u1"), "t2"), "project/1")
	ctx, q := db.WithTxQueue(bg, sqliteTx(t))
	for i := range MaxStagedPerTx {
		h.Changed(ctx, "issues", itoa(i), nil)
	}
	for range MaxWideEntities + 1 {
		inSavepoint(t, ctx, true, func(ctx context.Context) { h.Changed(ctx, uniq("wide"), "1", nil) })
	}
	b := h.batchOn(mustQueue(t, ctx))
	req(t, b.specific == 0 && len(b.groups) == 1 && b.groups[0].R, "batch=%+v", b.groups)
	q.RunAfterCommit()
	got := mb.takeChecks()
	req(t, len(got) == 1 && got[0].then == liveseam.ThenReset && got[0].addrs == nil && len(other.takeChecks()) == 0, "checks wrong")
	envs := sent()
	_, _, reset := changesIn(envs)
	req(t, len(envs) == 1 && reset, "envs=%+v", envs)

	remote := newTestHub(newMemStore())
	testChannel(remote, "project/{id}", nil)
	_, rmb, _ := admit(t, remote, asUser("u2"), "project/1")
	remote.receive("node", envs[0])
	req(t, rmb.resetChecks() == 1, "remote did not reset")
}

func TestEnvelopeBoundResetsEveryGroup(t *testing.T) {
	h, c := projectHub(t, nil)
	sent := sentEnvs(h)
	ctx, q := db.WithTxQueue(bg, sqliteTx(t))
	h.Changed(inTenant(ctx, "t2"), "issues", "1", nil)
	long := strings.Repeat("x", MaxAddr-len("project/"))
	for range MaxEnvelope/MaxAddr + 1 {
		noErr(t, h.Notify(ctx, c, map[string]string{"id": long}))
	}
	for _, g := range h.batchOn(mustQueue(t, ctx)).groups {
		req(t, g.R, "staged group %q not reset", g.T)
	}
	q.RunAfterCommit()
	envs := sent()
	req(t, len(envs) == 1 && len(envs[0].By) == 2, "envs=%+v", envs)
	for _, g := range envs[0].By {
		req(t, g.R && len(g.B) == 0 && len(g.C) == 0, "group %q not reset: %+v", g.T, g)
	}
}

func TestLateWritesFollowTheQueue(t *testing.T) {
	h, _ := projectHub(t, nil)
	sent := sentEnvs(h)
	ctx, q := db.WithTxQueue(bg, sqliteTx(t))
	var sp context.Context
	inSavepoint(t, ctx, true, func(ctx context.Context) { h.Changed(ctx, "issues", "1", nil); sp = ctx })
	h.Changed(sp, "issues", "2", nil)
	req(t, len(sent()) == 0, "sent before commit")
	q.RunAfterCommit()
	specific, _, _ := changesIn(sent())
	req(t, len(sent()) == 1 && specific == 2, "envs=%+v", sent())
	h.Changed(sp, "issues", "3", nil)
	envs := sent()
	req(t, len(envs) == 2 && envs[1].By[0].C[0].I == "3", "post-commit write failed")
}

func TestRollbackDropsStagedChange(t *testing.T) {
	h, _ := projectHub(t, nil)
	_, mb, _ := admit(t, h, asUser("u1"), "project/1")
	ctx, _ := db.WithTxQueue(bg, &sql.Tx{})
	h.Changed(ctx, "issues", "1", map[string]any{"project_id": "1"})
	req(t, len(mb.takeBumps()) == 0, "uncommitted bumped")
	ctx, q := db.WithTxQueue(bg, sqliteTx(t))
	inSavepoint(t, ctx, false, func(ctx context.Context) { h.Changed(ctx, "issues", "1", map[string]any{"project_id": "1"}) })
	q.RunAfterCommit()
	req(t, len(mb.takeBumps()) == 0, "rolled-back savepoint bumped")
}

func TestWriteWithNoQueueIsRefused(t *testing.T) {
	h, c := projectHub(t, nil)
	var logged bytes.Buffer
	h.env.Logger = slog.New(slog.NewTextHandler(&logged, nil))
	_, mb, _ := admit(t, h, asUser("u1"), "project/1")
	ctx := db.WithTx(bg, &sql.Tx{})
	req(t, errors.Is(h.Stage(ctx, "issues", "1", nil), ErrNoCommitQueue), "Stage accepted")
	req(t, errors.Is(h.Notify(ctx, c, map[string]string{"id": "1"}), ErrNoCommitQueue), "Notify accepted")
	h.Changed(ctx, "issues", "1", nil)
	h.Changed(ctx, "issues", "1", nil)
	req(t, len(mb.takeBumps()) == 0 && strings.Count(logged.String(), "reached no page") == 1, "log=%s", logged.String())
}

type pausedQueue struct {
	txqueue.Queue
	ready, resume chan struct{}
}

func (p pausedQueue) OnRelease(fn func(txqueue.Queue)) bool {
	close(p.ready)
	<-p.resume
	return p.Queue.OnRelease(fn)
}

func TestSavepointReleasedBeforeItsHookStillMerges(t *testing.T) {
	h, _ := projectHub(t, nil)
	sent := sentEnvs(h)
	tx := sqliteTx(t)
	ctx, q := db.WithTxQueue(t.Context(), tx)
	h.Changed(ctx, "issues", "1", nil)
	ready, resume, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	inSavepoint(t, ctx, true, func(sp context.Context) {
		p := pausedQueue{mustQueue(t, sp), ready, resume}
		go func() { defer close(done); h.batchOn(p).add(nil, staged{change: &wireChange{E: "issues", I: "2"}}) }()
		<-ready
	})
	close(resume)
	<-done
	noErr(t, tx.Commit())
	q.RunAfterCommit()
	specific, _, _ := changesIn(sent())
	req(t, len(sent()) == 1 && specific == 2, "envs=%+v", sent())
}

func TestFirstWriteAfterReleaseMergesIntoTheParent(t *testing.T) {
	h, _ := projectHub(t, nil)
	sent := sentEnvs(h)
	tx := sqliteTx(t)
	ctx, q := db.WithTxQueue(t.Context(), tx)
	var sp context.Context
	inSavepoint(t, ctx, true, func(ctx context.Context) { sp = ctx })
	staged := make(chan struct{})
	go func() { defer close(staged); h.Changed(sp, "issues", "1", nil) }()
	select {
	case <-staged:
	case <-time.After(5 * time.Second):
		t.Fatal("hung")
	}
	h.Changed(ctx, "issues", "2", nil)
	noErr(t, tx.Commit())
	q.RunAfterCommit()
	specific, _, _ := changesIn(sent())
	req(t, len(sent()) == 1 && specific == 2, "envs=%+v", sent())
}

func TestOnlyAnAppWithLiveDataPublishes(t *testing.T) {
	h := newTestHub(newMemStore())
	sent := sentEnvs(h)
	h.Changed(bg, "issues", "1", nil)
	req(t, len(sent()) == 0, "published without channels")
	testChannel(h, "project/{id}", nil)
	h.Changed(bg, "issues", "1", nil)
	req(t, len(sent()) == 1, "did not publish")
}

func checkResets(t *testing.T, where string, groups []*group, tenants int, all bool) {
	t.Helper()
	if all {
		req(t, len(groups) == 1 && groups[0].A, "%s: want all-tenant reset", where)
	} else {
		req(t, len(groups) == tenants, "%s: %d groups, want %d", where, len(groups), tenants)
	}
	for _, g := range groups {
		req(t, g.R && len(g.C) == 0, "%s: group %q not reset", where, g.T)
	}
}

func manyTenantsCommit(t *testing.T, tenants int, all bool) {
	t.Helper()
	h, _ := projectHub(t, nil)
	raw := captureLane(h)
	ctx, q := db.WithTxQueue(bg, sqliteTx(t))
	v := inTenant(asUser("u1"), "t0007")
	_, mb, _ := admit(t, h, v, "project/1")
	_, rc := receiptFor(t, v, "project/1")
	for i := range tenants {
		h.Changed(WithReceipt(inTenant(ctx, fmt.Sprintf("t%04d", i)), rc), "issues", "1", map[string]any{"project_id": "1"})
	}
	b := h.batchOn(mustQueue(t, ctx))
	b.mu.Lock()
	encoded, err := json.Marshal(envelope{Ver: envelopeVersion, Seq: math.MaxUint64, Commit: newCommitID(), By: b.groups})
	groups := slices.Clone(b.groups)
	b.mu.Unlock()
	where := fmt.Sprintf("%d tenants", tenants)
	req(t, err == nil && len(encoded) <= MaxEnvelope, "%s: %d bytes", where, len(encoded))
	checkResets(t, where, groups, tenants, all)
	q.RunAfterCommit()
	bs := raw()
	req(t, len(bs) == 1 && len(bs[0]) <= MaxEnvelope && mb.resetChecks() == 1 && h.ReceiptHeader(v, rc) == `{"r":1}`, "%s post-commit failed", where)
}

func TestManyTenantsKeepTheEnvelopeBounded(t *testing.T) {
	manyTenantsCommit(t, 2000, false)
	manyTenantsCommit(t, 6000, true)
}

func TestLaneRefitsAnOversizedEnvelope(t *testing.T) {
	for _, c := range []struct {
		tenants, changes int
		all              bool
	}{{50, 100, false}, {6000, 1, true}} {
		h := newTestHub(newMemStore())
		raw := captureLane(h)
		var groups []*group
		for i := range c.tenants {
			g := &group{T: fmt.Sprintf("t%04d", i)}
			for j := range c.changes {
				g.C = append(g.C, wireChange{E: "issues", I: itoa(j)})
			}
			groups = append(groups, g)
		}
		h.fan.publish("x", groups)
		body := raw()[0]
		var env envelope
		req(t, len(body) <= MaxEnvelope && json.Unmarshal(body, &env) == nil, "len=%d", len(body))
		checkResets(t, fmt.Sprintf("%d tenants", c.tenants), env.By, c.tenants, c.all)
	}
}

func TestEveryTenantResetReachesEveryReplica(t *testing.T) {
	h, _ := projectHub(t, nil)
	_, a, _ := admit(t, h, inTenant(asUser("u1"), "t1"), "project/1")
	_, b, _ := admit(t, h, inTenant(asUser("u2"), "t2"))
	h.receive("other", envelope{Ver: envelopeVersion, Seq: 1, Commit: "x", By: []*group{{R: true, A: true}}})
	req(t, a.resetChecks() == 1 && b.resetChecks() == 1, "resets %d/%d", a.resetChecks(), b.resetChecks())
}

func TestReleasedWideEntitiesCountTowardTheEnvelope(t *testing.T) {
	var b batch
	g := &group{T: "t1"}
	for i := range MaxWideEntities {
		g.W = append(g.W, fmt.Sprintf("%04d%s", i, strings.Repeat("e", 1100)))
	}
	req(t, b.absorb([]*group{g}, nil), "absorb refused")
	raw := must(json.Marshal(b.groups))(t)
	req(t, len(raw) <= envelopeRoom && len(b.groups) == 1 && b.groups[0].R, "len=%d groups=%+v", len(raw), b.groups)
}

func TestEveryTenantResetSurvivesTheSavepointRelease(t *testing.T) {
	h, _ := projectHub(t, nil)
	_, mb, _ := admit(t, h, inTenant(asUser("u1"), "acme"), "project/1")
	ctx, q := db.WithTxQueue(bg, sqliteTx(t))
	h.Changed(inTenant(ctx, "other"), "issues", "1", nil)
	inSavepoint(t, ctx, true, func(ctx context.Context) {
		noErr(t, h.RecheckUser(inTenant(ctx, "acme"), "u1"))
		for i := range 6000 {
			h.Changed(inTenant(ctx, fmt.Sprintf("t%04d", i)), "issues", "1", nil)
		}
	})
	b := h.batchOn(mustQueue(t, ctx))
	req(t, len(b.groups) == 1 && b.groups[0].A && b.groups[0].Check != nil && b.groups[0].Check.All, "groups=%+v", b.groups)
	q.RunAfterCommit()
	req(t, explicitBeforeReset(mb.takeChecks()), "missing explicit check")
}

func checkWholeTenant(t *testing.T, where string, groups []*group) {
	t.Helper()
	req(t, len(groups) == 1 && groups[0].T == "t1" && groups[0].R && !groups[0].A && groups[0].Check != nil && groups[0].Check.All, "%s: %+v", where, groups)
}

func TestManyChecksInOneTenantStayInIt(t *testing.T) {
	h, c := projectHub(t, nil)
	_, in, _ := admit(t, h, inTenant(asUser("u1"), "t1"), "project/1")
	_, out, _ := admit(t, h, inTenant(asUser("u2"), "t2"), "project/1")
	ctx, q := db.WithTxQueue(bg, sqliteTx(t))
	for i := range 6000 {
		noErr(t, h.RecheckAddress(inTenant(ctx, "t1"), c, map[string]string{"id": itoa(i)}))
	}
	checkWholeTenant(t, "batch", h.batchOn(mustQueue(t, ctx)).groups)
	q.RunAfterCommit()
	req(t, explicitBeforeReset(in.takeChecks()) && len(out.takeChecks()) == 0, "checks leaked or missing")
	g := &group{T: "t1", Check: &wireCheck{Addrs: projectAddrs(0, 6000)}}
	checkWholeTenant(t, "lane", mustFitEnvelope(t, g).By)
}

func checkOnlyT1Widened(t *testing.T, where string, groups []*group) {
	t.Helper()
	req(t, len(groups) == 2, "%s: %d groups", where, len(groups))
	for _, g := range groups {
		req(t, g.R && !g.A && g.Check != nil, "%s: %+v", where, g)
		switch g.T {
		case "t1":
			req(t, g.Check.All, "%s: t1 not all", where)
		case "t2":
			req(t, !g.Check.All && slices.Equal(g.Check.Users, []string{"u5", "u6"}), "%s: t2=%+v", where, g.Check)
		default:
			t.Fatalf("%s: unexpected tenant %q", where, g.T)
		}
	}
}

func TestOnlyTheOverflowingTenantsChecksWiden(t *testing.T) {
	h, c := projectHub(t, nil)
	_, named, _ := admit(t, h, inTenant(asUser("u5"), "t2"), "project/1")
	_, other, _ := admit(t, h, inTenant(asUser("u7"), "t2"), "project/1")
	ctx, q := db.WithTxQueue(bg, sqliteTx(t))
	noErr(t, h.RecheckUser(inTenant(ctx, "t2"), "u5"))
	for i := range 6000 {
		noErr(t, h.RecheckAddress(inTenant(ctx, "t1"), c, map[string]string{"id": itoa(i)}))
	}
	noErr(t, h.RecheckUser(inTenant(ctx, "t2"), "u6"))
	checkOnlyT1Widened(t, "batch", h.batchOn(mustQueue(t, ctx)).groups)
	q.RunAfterCommit()
	hasRecheck := func(cs []fakeCheck) bool {
		return slices.ContainsFunc(cs, func(c fakeCheck) bool { return c.then == liveseam.ThenRecheck })
	}
	req(t, hasRecheck(named.takeChecks()) && !hasRecheck(other.takeChecks()), "recheck targeting wrong")
	t1 := &group{T: "t1", Check: &wireCheck{Addrs: projectAddrs(0, 6000)}}
	t2 := &group{T: "t2", Check: &wireCheck{Users: []string{"u5", "u6"}}}
	checkOnlyT1Widened(t, "lane", mustFitEnvelope(t, t1, t2).By)
}

// --- Documented defaults tests ---

func TestSyncAndMutationBodiesAreUpTo64KiB(t *testing.T) {
	h, m := newTestHub(newMemStore()), uniq("mut")
	h.RegisterMutation(&MutationSpec{Name: m, Field: valField(h, uniq("ent")), Fn: func(context.Context, Change) error { return nil }})
	for _, c := range []struct {
		name  string
		serve http.HandlerFunc
		read  int
	}{
		{"sync", h.ServeSync, http.StatusOK},
		{"mutation", func(w http.ResponseWriter, r *http.Request) { h.ServeMutation(w, r, m) }, http.StatusBadRequest},
	} {
		for size, want := range map[int]int{64 << 10: c.read, 64<<10 + 1: http.StatusRequestEntityTooLarge} {
			r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{"+strings.Repeat(" ", size-2)+"}")).WithContext(asUser("u1"))
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			c.serve(w, r)
			chk(t, w.Code == want, "%s %d = %d, want %d", c.name, size, w.Code, want)
		}
	}
}

func TestEnvelopeIsUpTo64KiB(t *testing.T) {
	h := newTestHub(newMemStore())
	raw := captureLane(h)
	send := func(n int) (int, bool) {
		h.fan.publish("x", []*group{{T: "t", C: []wireChange{{E: "issues", I: strings.Repeat("x", n)}}}})
		bs := raw()
		body := bs[len(bs)-1]
		var env envelope
		req(t, json.Unmarshal(body, &env) == nil && len(env.By) == 1, "bad envelope")
		return len(body), len(env.By[0].C) == 1
	}
	one, _ := send(1)
	empty := one - 1
	sz, kept := send(64<<10 - empty)
	chk(t, sz == 64<<10 && kept, "exact 64KiB: %d kept=%v", sz, kept)
	_, kept = send(64<<10 - empty + 1)
	chk(t, !kept, "over 64KiB kept change")
}

// --- Fanout lane tests ---

func TestGapInTheLaneResetsEveryStream(t *testing.T) {
	for name, msgs := range map[string][]envelope{
		"skipped":   {{Ver: envelopeVersion, Seq: 1}, {Ver: envelopeVersion, Seq: 3}},
		"beat past": {{Ver: envelopeVersion, Seq: 1}, {Seq: 2, Beat: true}},
		"late":      {{Ver: envelopeVersion, Seq: 7}},
	} {
		t.Run(name, func(t *testing.T) {
			h, _ := projectHub(t, nil)
			_, a, _ := admit(t, h, asUser("u1"), "project/1")
			_, b, _ := admit(t, h, inTenant(asUser("u2"), "t2"))
			for _, m := range msgs {
				h.receive("other", m)
			}
			req(t, a.resetChecks() == 1 && b.resetChecks() == 1, "resets %d/%d", a.resetChecks(), b.resetChecks())
		})
	}
	h, _ := projectHub(t, nil)
	_, mb, _ := admit(t, h, asUser("u1"), "project/1")
	for _, m := range []envelope{{Ver: envelopeVersion, Seq: 1}, {Ver: envelopeVersion, Seq: 2}, {Seq: 2, Beat: true}, {Ver: 1, Seq: 3}, {Ver: envelopeVersion, Seq: 4}} {
		h.receive("other", m)
	}
	req(t, mb.resetChecks() == 0, "unbroken sequence reset")
}

func TestOtherEnvelopeVersionIsIgnored(t *testing.T) {
	h, _ := projectHub(t, nil)
	_, mb, _ := admit(t, h, asUser("u1"), "project/1")
	h.receive("other", envelope{Ver: envelopeVersion + 1, Seq: 1, Commit: "x", By: []*group{{C: []wireChange{{E: "issues", I: "1"}}}}})
	req(t, len(mb.takeBumps()) == 0 && mb.resetChecks() == 0, "other version applied")
}

func TestFanoutCarriesCommitsToOtherReplicas(t *testing.T) {
	f := fanout.NewInProcess()
	a, b := onLane(t, f), onLane(t, f)
	for _, h := range []*Hub{a, b} {
		h.AddSource(testChannel(h, "project/{id}", nil), "issues", map[string]string{"project_id": "id"})
	}
	b.Attach(island.NewManager())
	_, mb, _ := admit(t, b, asUser("u1"), "project/1")
	a.Changed(bg, "issues", "9", map[string]any{"project_id": "1"})
	waitFor(t, "remote bump", func() bool { mb.mu.Lock(); defer mb.mu.Unlock(); return len(mb.bumps) == 1 })
	got := mb.takeBumps()[0]
	req(t, got.Addr == "project/1" && got.Commit != "" && slices.Equal(got.Tags, []string{b.tag("", "issues", "9")}) && mb.resetChecks() == 0, "got=%+v", got)
}

func TestDroppedPublishIsAGapAtTheReceiver(t *testing.T) {
	f := fanout.NewInProcess()
	a, b := onLane(t, f), onLane(t, f)
	testChannel(a, "project/{id}", nil)
	testChannel(b, "project/{id}", nil)
	b.Attach(island.NewManager())
	_, mb, _ := admit(t, b, asUser("u1"), "project/1")
	a.fan.mu.Lock()
	send, dropped := a.fan.send, false
	a.fan.send = func(raw []byte, done func(error)) {
		if !dropped {
			dropped = true
			return
		}
		send(raw, done)
	}
	a.fan.mu.Unlock()
	a.Changed(bg, "issues", "1", nil)
	a.Changed(bg, "issues", "2", nil)
	waitFor(t, "gap reset", func() bool { return mb.resetChecks() == 1 })
}

func TestSilentReplicaResetsTheStreams(t *testing.T) {
	h, _ := projectHub(t, nil)
	var ahead atomic.Int64
	start := time.Now()
	h.now = func() time.Time { return start.Add(time.Duration(ahead.Load())) }
	_, mb, _ := admit(t, h, asUser("u1"), "project/1")
	h.receive("other", envelope{Seq: 0, Beat: true})
	ahead.Store(int64(silentAfter - time.Second))
	h.tick()
	req(t, mb.resetChecks() == 0, "early reset")
	ahead.Store(int64(silentAfter + time.Second))
	h.tick()
	h.tick()
	req(t, mb.resetChecks() == 1, "resets=%d", mb.resetChecks())
}

type flakyFanout struct {
	fanout.Fanout
	mu           sync.Mutex
	fails, tries int
}

func (f *flakyFanout) Subscribe(topic string, fn func([]byte)) (func(), error) {
	f.mu.Lock()
	f.tries++
	fail := f.tries <= f.fails
	f.mu.Unlock()
	if fail {
		return nil, errors.New("broker down")
	}
	return f.Fanout.Subscribe(topic, fn)
}

func (f *flakyFanout) attempts() int { f.mu.Lock(); defer f.mu.Unlock(); return f.tries }

func TestFailedSubscriptionIsRetriedAndResets(t *testing.T) {
	f := &flakyFanout{Fanout: fanout.NewInProcess(), fails: 2}
	h, now := onLane(t, f), time.Now()
	testChannel(h, "project/{id}", nil)
	h.now = func() time.Time { return now }
	h.Attach(island.NewManager())
	_, mb, _ := admit(t, h, asUser("u1"), "project/1")
	h.tick()
	req(t, f.attempts() == 1, "attempts=%d", f.attempts())
	h.now = func() time.Time { return now.Add(beatEvery) }
	h.tick()
	req(t, f.attempts() == 2, "attempts=%d", f.attempts())
	h.now = func() time.Time { return now.Add(2 * beatEvery) }
	h.tick()
	req(t, f.attempts() == 2 && mb.resetChecks() == 0, "backoff/reset wrong")
	h.now = func() time.Time { return now.Add(3 * beatEvery) }
	h.tick()
	req(t, f.attempts() == 3 && mb.resetChecks() == 1, "recovery wrong")
	h.now = func() time.Time { return now.Add(time.Hour) }
	h.tick()
	req(t, f.attempts() == 3, "resubscribed")

	h2 := onLane(t, &flakyFanout{Fanout: fanout.NewInProcess(), fails: 1})
	h2.fan.mu.Lock()
	h2.fan.retryGap = listenRetryMax
	h2.fan.mu.Unlock()
	h2.Attach(island.NewManager())
	h2.fan.mu.Lock()
	gap := h2.fan.retryGap
	h2.fan.mu.Unlock()
	req(t, gap == listenRetryMax, "gap=%v", gap)
}

func TestOneSubscriptionTryAtATime(t *testing.T) {
	var l fanoutLane
	l.f = fanout.NewInProcess()
	f1, _, err1 := l.startTry(time.Now())
	req(t, f1 != nil && err1 == nil, "first try failed: %v", err1)
	f2, _, err2 := l.startTry(time.Now())
	req(t, f2 == nil && errors.Is(err2, errNotListening), "second try: %v", err2)
}

func TestStopSendsTheLastBeat(t *testing.T) {
	f, h := fanout.NewInProcess(), newTestHub(newMemStore())
	testChannel(h, "project/{id}", nil)
	var mu sync.Mutex
	var got []envelope
	t.Cleanup(must(f.Subscribe(fanoutTopic, func(raw []byte) {
		_, body, _ := fanout.Unwrap(raw)
		var env envelope
		if json.Unmarshal(body, &env) == nil {
			mu.Lock()
			got = append(got, env)
			mu.Unlock()
		}
	}))(t))
	stop := must(h.SetFanout(f))(t)
	h.Changed(bg, "issues", "1", nil)
	stop()
	waitFor(t, "last beat", func() bool {
		mu.Lock()
		defer mu.Unlock()
		n := len(got)
		return n > 0 && got[n-1].Beat && got[n-1].Seq == 1
	})
}

func TestOriginsAreBounded(t *testing.T) {
	var l fanoutLane
	now := time.Now()
	for i := range maxOrigins + 10 {
		l.gap(fmt.Sprint("o", i), 1, false, now)
	}
	req(t, len(l.seen) == maxOrigins && len(l.heard) == maxOrigins && len(l.order) == maxOrigins, "origins=%d", len(l.seen))
	missed, _ := l.gap("o0", 5, false, now)
	req(t, missed, "forgotten origin had no gap")
}
