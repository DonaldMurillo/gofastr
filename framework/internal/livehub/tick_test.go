package livehub

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/internal/liveseam"
)

// projectAddrs is n addresses of project/{id}, from project/first.
func projectAddrs(first, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("project/%d", first+i)
	}
	return out
}

// clockedHub is a hub with project/{id} admitting everyone and a clock
// the test moves.
func clockedHub(t *testing.T) (*Hub, *time.Time) {
	t.Helper()
	h := newTestHub(newMemStore())
	now := time.Unix(1000, 0)
	h.now = func() time.Time { return now }
	testChannel(h, "project/{id}", nil)
	return h, &now
}

// viewerStream is one admitted stream and the context it runs as.
type viewerStream struct {
	s   *stream
	ctx context.Context
}

func (v viewerStream) tick() bool { return v.s.Recheck(v.ctx, nil, true) }

// fullStream admits a stream joined to MaxJoin addresses as ctx.
func fullStream(t *testing.T, h *Hub, ctx context.Context) viewerStream {
	t.Helper()
	s, _, _ := admit(t, h, ctx, projectAddrs(1, MaxJoin)...)
	return viewerStream{s, ctx}
}

// The periodic recheck's budget is a share per tenant and, inside it, per
// signed-in user, with every anonymous stream of a tenant on one small
// share: a user spends at most its own share, the tenant's other users
// keep theirs, and another tenant is untouched by a spent one.
func TestTickBudgetIsFairPerTenantAndPrincipal(t *testing.T) {
	h, _ := clockedHub(t)
	u1 := asUser("u1")
	if !fullStream(t, h, u1).tick() || !fullStream(t, h, u1).tick() {
		t.Fatal("a user's first two full streams did not fit its share")
	}
	if fullStream(t, h, u1).tick() {
		t.Fatal("one user spent past its own share")
	}
	if !fullStream(t, h, asUser("")).tick() || fullStream(t, h, asUser("")).tick() {
		t.Fatal("the anonymous streams of a tenant did not share one full stream's worth")
	}
	if !fullStream(t, h, asUser("u2")).tick() {
		t.Fatal("a busy user or the anonymous streams spent another user's share")
	}
	if fullStream(t, h, asUser("u3")).tick() {
		t.Fatal("the tenant spent past its share")
	}
	if !fullStream(t, h, inTenant(asUser("u1"), "t2")).tick() {
		t.Fatal("a spent tenant spent another tenant's share")
	}
}

// A stream the budget put off goes first in the next window: the streams
// that spent the last window cannot take the next one before it retries.
func TestTickBudgetRotatesAcrossStreams(t *testing.T) {
	h, now := clockedHub(t)
	var busy []viewerStream
	for _, u := range []string{"u1", "u1", "u2", "u2"} {
		busy = append(busy, fullStream(t, h, asUser(u)))
	}
	late := fullStream(t, h, asUser("late"))
	for _, v := range busy {
		if !v.tick() {
			t.Fatal("the busy streams did not fit the tenant's share")
		}
	}
	if late.tick() {
		t.Fatal("a stream fit a spent tenant")
	}
	*now = now.Add(tickWindow)
	refused := 0
	for _, v := range busy {
		if !v.tick() {
			refused++
		}
	}
	if refused == 0 {
		t.Fatal("the busy streams took the whole next window before the stream that missed its turn")
	}
	if !late.tick() {
		t.Fatal("the stream that missed its turn did not go first in the next window")
	}
}

// Recheck, Channel.Recheck and RecheckOn never spend the tick budget: an
// explicit recheck runs past a spent budget and leaves the share whole.
func TestExplicitChecksSpendNoTickBudget(t *testing.T) {
	h, _ := clockedHub(t)
	var calls atomic.Int32
	testChannel(h, "doc/{id}", func(context.Context, map[string]string) (string, error) {
		calls.Add(1)
		return "member", nil
	})
	docs := make([]string, MaxJoin)
	for i := range docs {
		docs[i] = fmt.Sprintf("doc/%d", i)
	}
	ctx := asUser("u1")
	s, _, _ := admit(t, h, ctx, docs...)
	calls.Store(0)
	for range 4 {
		if !s.Recheck(ctx, nil, false) {
			t.Fatal("an explicit recheck was put off")
		}
	}
	if calls.Load() != 4*MaxJoin {
		t.Fatalf("explicit rechecks ran %d joins, want %d", calls.Load(), 4*MaxJoin)
	}
	if !s.Recheck(ctx, nil, true) || !s.Recheck(ctx, nil, true) {
		t.Fatal("explicit rechecks spent the user's tick share")
	}
}

// A commit that passes a bound and resets its tenant keeps the explicit
// checks it staged: the checked user's streams recheck outside the tick
// budget before the reset, here and on every replica.
func TestResetKeepsTheExplicitChecks(t *testing.T) {
	h, _ := projectHub(t, nil)
	sent := sentEnvs(h)
	_, mb, _ := admit(t, h, asUser("u1"), "project/1")
	ctx, q := db.WithTxQueue(context.Background(), sqliteTx(t))
	if err := h.RecheckUser(ctx, "u1"); err != nil {
		t.Fatal(err)
	}
	for i := range MaxStagedPerTx {
		h.Changed(ctx, "issues", itoa(i), nil)
	}
	for range MaxWideEntities + 1 {
		inSavepoint(t, ctx, true, func(ctx context.Context) { h.Changed(ctx, uniq("wide"), "1", nil) })
	}
	b := h.batchOn(mustQueue(t, ctx))
	if len(b.groups) != 1 || !b.groups[0].R || b.groups[0].Check == nil || len(b.groups[0].Check.Users) != 1 {
		t.Fatalf("the reset dropped the staged check: groups %+v", b.groups)
	}
	if err := h.RecheckUser(ctx, "u2"); err != nil {
		t.Fatal(err)
	}
	if c := b.groups[0].Check; c == nil || len(c.Users) != 2 {
		t.Fatalf("a check staged after the reset was dropped: %+v", c)
	}
	q.RunAfterCommit()
	if !explicitBeforeReset(mb.takeChecks()) {
		t.Fatal("the checked user's stream got no explicit check before the reset")
	}
	envs := sent()
	remote, _ := projectHub(t, nil)
	_, rmb, _ := admit(t, remote, asUser("u2"), "project/1")
	remote.receive("node", envs[0])
	if !explicitBeforeReset(rmb.takeChecks()) {
		t.Fatal("another replica dropped the explicit check of a reset commit")
	}
}

// explicitBeforeReset reports whether checks are an explicit recheck of
// every membership followed by a reset.
func explicitBeforeReset(checks []fakeCheck) bool {
	return len(checks) == 2 && checks[0].then == liveseam.ThenRecheck && checks[0].addrs == nil &&
		checks[1].then == liveseam.ThenReset
}

// A commit too big even for its resets becomes one reset of every tenant;
// a check it staged becomes an explicit check of every stream, in the
// batch and when the lane refits the envelope.
func TestEveryTenantResetKeepsItsChecks(t *testing.T) {
	var b batch
	b.add(nil, staged{tenant: "t1", check: &wireCheck{Users: []string{"u1"}}})
	for i := range 6000 {
		b.add(nil, staged{tenant: fmt.Sprintf("t%04d", i), change: &wireChange{E: "issues", I: "1"}})
	}
	if len(b.groups) != 1 || !b.groups[0].A || b.groups[0].Check == nil || !b.groups[0].Check.All {
		t.Fatalf("the reset of every tenant dropped the check: %+v", b.groups)
	}
	for _, shrink := range []func([]*group) []*group{resetGroups, resetEverything} {
		out := shrink([]*group{{T: "t1", Check: &wireCheck{Users: []string{"u1"}}}, {T: "t2"}})
		if out[0].Check == nil {
			t.Fatalf("the lane's refit dropped a check: %+v", out[0])
		}
	}
	h, _ := projectHub(t, nil)
	_, mb, _ := admit(t, h, inTenant(asUser("u9"), "t9"), "project/1")
	h.deliver("x", []*group{{R: true, A: true, Check: &wireCheck{All: true}}})
	if !explicitBeforeReset(mb.takeChecks()) {
		t.Fatal("a reset of every tenant with a check sent no explicit check")
	}
}

// A join that started before a check never answers a periodic recheck
// that runs after it: user u1 loses project/1 while one stream's tick is
// still in its join, and the other stream's next tick runs its own join
// and drops the address.
func TestTickAnswerFromBeforeACheckIsNotReused(t *testing.T) {
	h := newTestHub(newMemStore())
	var allowed, hold atomic.Bool
	allowed.Store(true)
	entered, release := make(chan struct{}), make(chan struct{})
	testChannel(h, "project/{id}", func(context.Context, map[string]string) (string, error) {
		ok := allowed.Load()
		if hold.CompareAndSwap(true, false) {
			close(entered)
			<-release
		}
		if ok {
			return "member", nil
		}
		return "", nil
	})
	u1 := asUser("u1")
	a, _, _ := admit(t, h, u1, "project/1")
	b, bmb, _ := admit(t, h, u1, "project/1")
	hold.Store(true)
	done := make(chan bool)
	go func() { done <- a.Recheck(u1, nil, true) }()
	<-entered
	allowed.Store(false)
	if err := h.RecheckUser(context.Background(), "u1"); err != nil {
		t.Fatal(err)
	}
	close(release)
	<-done
	if !b.Recheck(u1, nil, true) {
		t.Fatal("the tick was put off")
	}
	if got := bmb.takeClears(); len(got) != 1 {
		t.Fatalf("the second stream kept project/1 on an answer from before the check: clears %v", got)
	}
}

// A stream that closes while its periodic recheck is under way never
// waits in the budget's line: the stream closes right after the recheck
// listed its memberships, with its user's share spent, and the line is
// empty once the recheck returns.
func TestClosedStreamNeverWaitsForTheBudget(t *testing.T) {
	h, _ := clockedHub(t)
	u1 := asUser("u1")
	if !fullStream(t, h, u1).tick() || !fullStream(t, h, u1).tick() {
		t.Fatal("a user's first two full streams did not fit its share")
	}
	late := fullStream(t, h, u1)
	h.rechecking = func(s *stream) {
		if s == late.s {
			s.Close()
		}
	}
	if late.tick() {
		t.Fatal("a stream past its user's share was not put off")
	}
	h.ticks.mu.Lock()
	defer h.ticks.mu.Unlock()
	if w := h.ticks.waitOf(late.s); w != nil {
		t.Fatalf("a closed stream waits in the budget's line for %d joins", w.need)
	}
}
