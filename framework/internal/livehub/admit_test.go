package livehub

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/liveseam"
)

// The j parameter is refused before the stream takes a seat when it
// breaks a bound or is not a JSON array of addresses.
func TestJoinQueryBounds(t *testing.T) {
	h := newTestHub(newMemStore())
	enc := func(raw string) string { return base64.RawURLEncoding.EncodeToString([]byte(raw)) }
	long := make([]string, 0, 600)
	for i := range 600 {
		long = append(long, fmt.Sprintf("project/%d", i))
	}
	for name, q := range map[string]url.Values{
		"past 4 KiB":    {JoinParam: {EncodeJoin(long)}},
		"not base64":    {JoinParam: {"!!!"}},
		"not an array":  {JoinParam: {enc(`{"a":1}`)}},
		"not strings":   {JoinParam: {enc(`[1]`)}},
		"empty address": {JoinParam: {enc(`[""]`)}},
		"long address":  {JoinParam: {EncodeJoin([]string{strings.Repeat("a", MaxAddr+1)})}},
		"j given twice": {JoinParam: {EncodeJoin([]string{"a"}), EncodeJoin([]string{"b"})}},
	} {
		if h.CheckQuery(q) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for name, q := range map[string]url.Values{
		"no j":         {},
		"padded":       {JoinParam: {EncodeJoin([]string{"project/1"}) + "="}},
		"past MaxJoin": {JoinParam: {EncodeJoin(long[:MaxJoin+10])}},
		"empty array":  {JoinParam: {EncodeJoin([]string{})}},
	} {
		if err := h.CheckQuery(q); err != nil {
			t.Errorf("%s: refused: %v", name, err)
		}
	}
}

type readyOut struct {
	Ready   int      `json:"ready"`
	Denied  []string `json:"denied"`
	Skipped []string `json:"skipped"`
}

func parseReady(t *testing.T, raw string) readyOut {
	t.Helper()
	var r readyOut
	if err := json.Unmarshal([]byte(raw), &r); err != nil || r.Ready != 1 || r.Denied == nil || r.Skipped == nil {
		t.Fatalf("ready frame %q: %v", raw, err)
	}
	return r
}

// Admission joins what the viewer may join and names the rest: denied,
// unknown, failed and panicking joins all come back denied, a repeat
// address joins once, and past MaxJoin addresses are skipped.
func TestAdmitReportsDeniedAndSkipped(t *testing.T) {
	h := newTestHub(newMemStore())
	testChannel(h, "project/{id}", func(_ context.Context, p map[string]string) (string, error) {
		switch p["id"] {
		case "2":
			return Deny, nil
		case "3":
			return "", errors.New("db down")
		case "4":
			panic("join bug")
		}
		return "member", nil
	})
	_, mb, ready := admit(t, h, asUser("u1"), "project/1", "project/2", "project/3", "project/4", "nope/1", "project/1")
	r := parseReady(t, ready)
	if want := []string{"project/2", "project/3", "project/4", "nope/1"}; !slices.Equal(r.Denied, want) || len(r.Skipped) != 0 {
		t.Fatalf("ready = %+v, want denied %v", r, want)
	}
	if len(mb.gens) != 1 || mb.gens["project/1"] == 0 {
		t.Fatalf("the mailbox accepts %v, want project/1 only", mb.gens)
	}

	var addrs []string
	for i := range MaxJoin + 3 {
		addrs = append(addrs, fmt.Sprintf("project/1%d", i))
	}
	_, mb, ready = admit(t, h, asUser("u1"), addrs...)
	r = parseReady(t, ready)
	if !slices.Equal(r.Skipped, addrs[MaxJoin:]) || len(mb.gens) != MaxJoin {
		t.Fatalf("past MaxJoin: skipped %v and joined %d, want the last 3 skipped and %d joined", r.Skipped, len(mb.gens), MaxJoin)
	}
}

// Deny is the empty audience: a join that returns it refuses.
const Deny = ""

// Joins run outside the hub's lock: a join that takes it does not
// deadlock admission.
func TestAdmitJoinsOutsideTheLock(t *testing.T) {
	h := newTestHub(newMemStore())
	testChannel(h, "project/{id}", func(context.Context, map[string]string) (string, error) {
		h.mu.Lock()
		h.mu.Unlock()
		return "member", nil
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		mb := newMailbox()
		c, _ := h.Admit(asUser("u1"), joinQuery("project/1"), mb)
		c.Close()
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("admission held the hub's lock across a join")
	}
}

// A check of the viewer or of an address that reaches a stream while its
// joins run makes it run them again, so a membership never installs on
// an answer the check made stale; past admitTries it denies them all.
func TestAdmissionRacingACheckRunsAgain(t *testing.T) {
	for name, check := range map[string]func(h *Hub, c *ChannelSpec) error{
		"user": func(h *Hub, _ *ChannelSpec) error { return h.RecheckUser(asUser("admin"), "u1") },
		"address": func(h *Hub, c *ChannelSpec) error {
			return h.RecheckAddress(asUser("admin"), c, map[string]string{"id": "1"})
		},
		"tenant": func(h *Hub, _ *ChannelSpec) error { h.checkEveryStream(liveseam.ThenReset); return nil },
	} {
		t.Run(name, func(t *testing.T) {
			for _, races := range []int{1, admitTries} {
				raceAdmission(t, check, races)
			}
		})
	}
}

// raceAdmission admits u1 to project/1 while check runs inside the first
// races joins, then checks admission ran again or denied everything.
func raceAdmission(t *testing.T, check func(h *Hub, c *ChannelSpec) error, races int) {
	h := newTestHub(newMemStore())
	var calls atomic.Int32
	var c *ChannelSpec
	c = testChannel(h, "project/{id}", func(context.Context, map[string]string) (string, error) {
		if int(calls.Add(1)) <= races {
			if err := check(h, c); err != nil {
				t.Error(err)
			}
		}
		return "member", nil
	})
	s, mb, ready := admit(t, h, asUser("u1"), "project/1")
	r := parseReady(t, ready)
	if races < admitTries {
		if int(calls.Load()) != races+1 || len(r.Denied) != 0 || s.joined["project/1"] == nil {
			t.Fatalf("one race: %d joins, ready %+v, want 2 joins and the membership", calls.Load(), r)
		}
	} else if len(r.Denied) != 1 || len(s.joined) != 0 || len(mb.gens) != 0 {
		t.Fatalf("racing every try: ready %+v, joined %d, want project/1 denied and nothing held", r, len(s.joined))
	}
	if len(mb.takeChecks()) != 0 {
		t.Fatal("a check that raced admission also reached the mailbox")
	}
}

// joinSpy is a mailbox that calls onJoin, under the hub's lock, when
// admission installs memberships.
type joinSpy struct {
	*fakeMailbox
	onJoin func()
}

func (m joinSpy) Join(gens map[string]uint64) {
	m.fakeMailbox.Join(gens)
	m.onJoin()
}

// A check that waits for the hub's lock while admission installs the
// memberships reaches the stream's mailbox: admission leaves the
// admitting index in the same locked section, so the check never marks
// a finished admission dirty and goes unread.
func TestRecheckWaitingAtTheInstallReachesTheStream(t *testing.T) {
	h, _ := projectHub(t, nil)
	waited := make(chan struct{})
	mb := joinSpy{fakeMailbox: newMailbox(), onJoin: func() {
		go func() {
			defer close(waited)
			if err := h.RecheckUser(asUser("admin"), "u1"); err != nil {
				t.Error(err)
			}
		}()
	}}
	h.installed = func() { <-waited }
	conn, ready := h.Admit(asUser("u1"), joinQuery("project/1"), mb)
	t.Cleanup(conn.Close)
	if r := parseReady(t, ready); len(r.Denied) != 0 {
		t.Fatalf("ready %+v, want project/1 joined", r)
	}
	if got := mb.takeChecks(); len(got) != 1 || got[0].then != liveseam.ThenRecheck {
		t.Fatalf("checks %+v, want the waiting recheck on the stream", got)
	}
}

// Admission waits at most admitDeadline for the joins; a join still
// running then is denied.
func TestAdmissionDeadline(t *testing.T) {
	h := newTestHub(newMemStore())
	testChannel(h, "slow/{id}", func(ctx context.Context, _ map[string]string) (string, error) {
		<-ctx.Done()
		return "member", nil
	})
	start := time.Now()
	_, mb, ready := admit(t, h, asUser("u1"), "slow/1")
	if took := time.Since(start); took > admitDeadline+time.Second {
		t.Fatalf("admission took %v", took)
	}
	if r := parseReady(t, ready); len(r.Denied) != 1 || len(mb.gens) != 0 {
		t.Fatalf("a join past the deadline: ready %+v, mailbox %v", r, mb.gens)
	}
}

// Closing a stream drops every index entry it made, across tenants and
// users, and closing twice is harmless.
func TestCloseDropsEveryIndexEntry(t *testing.T) {
	h := newTestHub(newMemStore())
	testChannel(h, "project/{id}", nil)
	var conns []liveseam.Conn
	for i, ctx := range []context.Context{asUser("u1"), asUser(""), inTenant(asUser("u1"), "t2"), inTenant(asUser("u2"), "t2")} {
		c, _ := h.Admit(ctx, joinQuery("project/1", fmt.Sprintf("project/%d", i+2)), newMailbox())
		conns = append(conns, c)
	}
	if streams, members := h.localCount(); streams != 4 || members != 8 {
		t.Fatalf("holding %d streams and %d memberships, want 4 and 8", streams, members)
	}
	for _, c := range conns {
		c.Close()
		c.Close()
	}
	if !h.emptyIndexes() {
		t.Fatalf("indexes left after every stream closed: %+v %+v %+v %+v", h.members, h.patterns, h.users, h.tenants)
	}
}

// A recheck clears what the viewer may no longer join; nothing for the
// address reaches the stream afterwards.
func TestRecheckClearsWhatIsNowDenied(t *testing.T) {
	h := newTestHub(newMemStore())
	var revoked atomic.Bool
	c := testChannel(h, "project/{id}", func(_ context.Context, p map[string]string) (string, error) {
		if p["id"] == "1" && revoked.Load() {
			return Deny, nil
		}
		return "member", nil
	})
	h.AddSource(c, "issues", map[string]string{"project_id": "id"})
	s, mb, _ := admit(t, h, asUser("u1"), "project/1", "project/2")
	revoked.Store(true)
	if !s.Recheck(asUser("u1"), nil, false) {
		t.Fatal("an asked-for recheck was put off")
	}
	if got := mb.takeClears(); !slices.Equal(got, []string{"project/1"}) {
		t.Fatalf("cleared %v, want project/1", got)
	}
	if len(mb.takeChecks()) != 0 {
		t.Fatal("a plain revoke asked the page to recheck")
	}
	h.Changed(context.Background(), "issues", "9", map[string]any{"project_id": []any{"1", "2"}})
	if got := mb.bumped(); !slices.Equal(got, []string{"project/2"}) {
		t.Fatalf("after the revoke a write bumped %v, want project/2 only", got)
	}
}

// A recheck that gives the viewer another audience is a leave: the
// address clears and the page is asked to recheck, so it joins again on
// a new stream under the new label.
func TestRelabelClearsAndAsksForARecheck(t *testing.T) {
	h := newTestHub(newMemStore())
	var label atomic.Value
	label.Store("viewer")
	testChannel(h, "project/{id}", func(context.Context, map[string]string) (string, error) {
		return label.Load().(string), nil
	})
	s, mb, _ := admit(t, h, asUser("u1"), "project/1")
	label.Store("editor")
	s.Recheck(asUser("u1"), []string{"project/1"}, false)
	if got := mb.takeClears(); !slices.Equal(got, []string{"project/1"}) {
		t.Fatalf("cleared %v, want project/1", got)
	}
	if got := mb.takeChecks(); len(got) != 1 || got[0].then != liveseam.ThenRecheck || len(got[0].addrs) != 0 {
		t.Fatalf("checks %+v, want one empty check ending in a recheck frame", got)
	}
	if len(s.joined) != 0 {
		t.Fatal("the relabeled membership stayed")
	}
}

// A recheck covers only the addresses it names, nil meaning all.
func TestRecheckCoversOnlyItsAddresses(t *testing.T) {
	h := newTestHub(newMemStore())
	var mu sync.Mutex
	var seen []string
	testChannel(h, "project/{id}", func(_ context.Context, p map[string]string) (string, error) {
		mu.Lock()
		seen = append(seen, p["id"])
		mu.Unlock()
		return "member", nil
	})
	s, _, _ := admit(t, h, asUser("u1"), "project/1", "project/2")
	mu.Lock()
	seen = nil
	mu.Unlock()
	s.Recheck(asUser("u1"), []string{"project/2"}, false)
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(seen, []string{"2"}) {
		t.Fatalf("rechecked %v, want [2]", seen)
	}
}

// The periodic recheck spends at most tickBudgetMax joins per window for
// one tenant: past it, it checks nothing and reports false, until the
// window rolls.
func TestTickRecheckStaysInsideTheBudget(t *testing.T) {
	h := newTestHub(newMemStore())
	now := time.Unix(1000, 0)
	h.now = func() time.Time { return now }
	var calls atomic.Int32
	testChannel(h, "project/{id}", func(context.Context, map[string]string) (string, error) {
		calls.Add(1)
		return "member", nil
	})
	s, _, _ := admit(t, h, asUser(""), "project/1", "project/2")
	calls.Store(0)
	h.ticks.mu.Lock()
	h.ticks.rollLocked(now)
	h.ticks.tenants.add("", tickBudgetMax-1, tickTenantsMax)
	h.ticks.mu.Unlock()
	if s.Recheck(asUser(""), nil, true) || calls.Load() != 0 {
		t.Fatalf("a tick past the budget ran %d joins", calls.Load())
	}
	if !s.Recheck(asUser(""), nil, false) || calls.Load() != 2 {
		t.Fatal("an asked-for recheck was held to the tick budget")
	}
	now = now.Add(tickWindow)
	if !s.Recheck(asUser(""), nil, true) || calls.Load() != 4 {
		t.Fatalf("after the window rolled the tick ran %d joins in all, want 4", calls.Load())
	}
}

// The periodic recheck shares no answer between streams, not even two
// of one signed-in user's: no session identity reaches the hub, and two
// sessions of one user may hold different rights. Each stream runs its
// own joins, before and after a check.
func TestTickRecheckSharesNoAnswers(t *testing.T) {
	h := newTestHub(newMemStore())
	var calls atomic.Int32
	testChannel(h, "project/{id}", func(context.Context, map[string]string) (string, error) {
		calls.Add(1)
		return "member", nil
	})
	a, _, _ := admit(t, h, asUser("u1"), "project/1")
	b, _, _ := admit(t, h, asUser("u1"), "project/1")
	x, _, _ := admit(t, h, asUser(""), "project/1")
	y, _, _ := admit(t, h, asUser(""), "project/1")
	calls.Store(0)
	a.Recheck(asUser("u1"), nil, true)
	b.Recheck(asUser("u1"), nil, true)
	if calls.Load() != 2 {
		t.Fatalf("two streams of one user ran %d joins, want 2", calls.Load())
	}
	x.Recheck(asUser(""), nil, true)
	y.Recheck(asUser(""), nil, true)
	if calls.Load() != 4 {
		t.Fatalf("two anonymous streams shared an answer: %d joins in all, want 4", calls.Load())
	}
	if err := h.RecheckUser(context.Background(), "u2"); err != nil {
		t.Fatal(err)
	}
	a.Recheck(asUser("u1"), nil, true)
	if calls.Load() != 5 {
		t.Fatalf("a tick after a check ran %d joins in all, want 5", calls.Load())
	}
}

// The tick budget's tables are bounded: the tenants and users with a
// share of their own, the streams waiting their turn, and the streams of
// one principal among them.
func TestTickBudgetTablesAreBounded(t *testing.T) {
	var b tickBudget
	now := time.Unix(1000, 0)
	for i := range tickPrincipalsMax + 10 {
		b.take(now, &stream{tenant: fmt.Sprint("t", i%(tickTenantsMax+10)), user: fmt.Sprint("u", i)}, 1)
	}
	if len(b.tenants.spent) != tickTenantsMax || len(b.principals.spent) != tickPrincipalsMax {
		t.Fatalf("%d tenants and %d users hold a share, bounds %d and %d", len(b.tenants.spent), len(b.principals.spent), tickTenantsMax, tickPrincipalsMax)
	}
	var w tickBudget
	w.take(now, &stream{user: "a"}, tickPrincipalShare)
	w.take(now, &stream{user: "b"}, tickPrincipalShare)
	for range tickWaitPerPrincipal + 1 {
		w.take(now, &stream{user: "p"}, 1)
	}
	if len(w.waiting) != tickWaitPerPrincipal {
		t.Fatalf("one user has %d streams waiting, bound %d", len(w.waiting), tickWaitPerPrincipal)
	}
	for i := range tickWaitMax + 10 {
		w.take(now, &stream{user: fmt.Sprint("w", i)}, 1)
	}
	if len(w.waiting) != tickWaitMax {
		t.Fatalf("%d streams wait, bound %d", len(w.waiting), tickWaitMax)
	}
}

// A recheck runs no join once its context ends, and the memberships it did
// not reach stay as they were: the first join ends the context, the rest
// never run, nothing is cleared, and Recheck asks for a retry.
func TestRecheckStopsOnceItsContextEnds(t *testing.T) {
	h := newTestHub(newMemStore())
	var calls atomic.Int32
	var cancel context.CancelFunc
	testChannel(h, "project/{id}", func(context.Context, map[string]string) (string, error) {
		if calls.Add(1) > MaxJoin && cancel != nil {
			cancel()
		}
		return "member", nil
	})
	ctx := asUser("u1")
	s, mb, _ := admit(t, h, ctx, projectAddrs(1, MaxJoin)...)
	rctx, stop := context.WithCancel(ctx)
	defer stop()
	cancel = stop
	if s.Recheck(rctx, nil, false) {
		t.Fatal("a recheck its deadline cut short did not ask for a retry")
	}
	if got := calls.Load() - MaxJoin; got != 1 {
		t.Fatalf("the recheck ran %d joins after its context ended, want only the one that ended it", got-1)
	}
	if got := mb.takeClears(); len(got) != 0 {
		t.Fatalf("the recheck cleared %v, which it never answered", got)
	}
	if !s.Recheck(ctx, nil, false) {
		t.Fatal("the retry was put off")
	}
	if got := mb.takeClears(); len(got) != 0 {
		t.Fatalf("the retry cleared %v, which its joins admit", got)
	}
}

// A join that fails with an error other than gone leaves the membership
// as it was and asks for a retry, so the page goes stale, not empty; a
// gone answer or a deny on the retry still clears.
func TestRecheckKeepsMembershipWhenAJoinFails(t *testing.T) {
	h := newTestHub(newMemStore())
	var answer atomic.Value
	answer.Store("member")
	c := testChannel(h, "project/{id}", func(_ context.Context, p map[string]string) (string, error) {
		switch a := answer.Load().(string); {
		case p["id"] != "1":
			return "member", nil
		case a == "down":
			return "", errors.New("database is down")
		case a == "gone":
			return "", errGone
		default:
			return a, nil
		}
	})
	h.AddSource(c, "issues", map[string]string{"project_id": "id"})
	s, mb, _ := admit(t, h, asUser("u1"), "project/1", "project/2")
	answer.Store("down")
	if s.Recheck(asUser("u1"), nil, false) {
		t.Fatal("a recheck whose join failed did not ask for a retry")
	}
	if got := mb.takeClears(); len(got) != 0 {
		t.Fatalf("a failed join cleared %v", got)
	}
	h.Changed(context.Background(), "issues", "9", map[string]any{"project_id": []any{"1", "2"}})
	if got := mb.bumped(); !slices.Equal(got, []string{"project/1", "project/2"}) {
		t.Fatalf("after a failed join a write bumped %v, want both addresses", got)
	}
	for _, deny := range []string{"gone", Deny} {
		answer.Store("member")
		s, mb, _ := admit(t, h, asUser("u1"), "project/1")
		answer.Store(deny)
		if !s.Recheck(asUser("u1"), nil, false) {
			t.Fatalf("a %q answer asked for a retry", deny)
		}
		if got := mb.takeClears(); !slices.Equal(got, []string{"project/1"}) {
			t.Fatalf("a %q answer cleared %v, want project/1", deny, got)
		}
	}
}

// A refusal clears even when the recheck's deadline ends as the join
// returns it, whether the join answers gone or Deny: a refusal is an
// answer. An audience a join returns after the deadline is not trusted:
// the membership stays as it was and the check asks for a retry.
func TestRecheckClearsARefusalAtTheDeadline(t *testing.T) {
	for _, tc := range []struct {
		name     string
		aud      string
		err      error
		answered bool
		cleared  []string
	}{
		{"gone", "", sql.ErrNoRows, true, []string{"project/1"}},
		{"deny", Deny, nil, true, []string{"project/1"}},
		{"late relabel", "editor", nil, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHub(newMemStore())
			var cancel atomic.Pointer[context.CancelFunc]
			testChannel(h, "project/{id}", func(context.Context, map[string]string) (string, error) {
				if f := cancel.Load(); f != nil {
					(*f)()
					return tc.aud, tc.err
				}
				return "member", nil
			})
			ctx := asUser("u1")
			s, mb, _ := admit(t, h, ctx, "project/1")
			rctx, stop := context.WithCancel(ctx)
			defer stop()
			cancel.Store(&stop)
			if got := s.Recheck(rctx, nil, false); got != tc.answered {
				t.Fatalf("Recheck answered = %v, want %v", got, tc.answered)
			}
			if got := mb.takeClears(); !slices.Equal(got, tc.cleared) {
				t.Fatalf("cleared %v, want %v", got, tc.cleared)
			}
			if len(mb.takeChecks()) != 0 {
				t.Fatal("a late answer asked the page to recheck")
			}
		})
	}
}

// A periodic check whose joins run and give no answer asks the stream for
// an explicit check of just those addresses, which holds their work and
// strips their data until one answers. The periodic check itself counts
// as done, so it is not retried as well. A periodic check the budget put
// off ran no join and asks for nothing.
func TestUnansweredTickAsksForAnExplicitCheck(t *testing.T) {
	h := newTestHub(newMemStore())
	var down atomic.Bool
	testChannel(h, "project/{id}", func(_ context.Context, p map[string]string) (string, error) {
		if down.Load() && p["id"] == "1" {
			return "", errors.New("database is down")
		}
		return "member", nil
	})
	s, mb, _ := admit(t, h, asUser("u1"), "project/1", "project/2")
	mb.takeChecks()
	down.Store(true)
	if !s.Recheck(asUser("u1"), nil, true) {
		t.Fatal("a periodic check that asked for an explicit check also asked for its own retry")
	}
	got := mb.takeChecks()
	if len(got) != 1 || !slices.Equal(got[0].addrs, []string{"project/1"}) || got[0].then != liveseam.ThenNothing {
		t.Fatalf("checks %+v, want one explicit check of project/1", got)
	}
	if s.Recheck(asUser("u1"), nil, false) {
		t.Fatal("an explicit check whose join failed did not ask for a retry")
	}
	if got := mb.takeChecks(); len(got) != 0 {
		t.Fatalf("an explicit check asked for %+v, want nothing more", got)
	}
}
