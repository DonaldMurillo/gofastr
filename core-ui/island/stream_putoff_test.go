package island

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/internal/liveseam"
	"github.com/DonaldMurillo/gofastr/internal/streamtest"
)

// A reset check the join budget put off sends its reset frame at once.
// Until a check of its addresses runs, a second put-off included, bumps
// keep going out naming no record, and a value patch goes with them
// without its data; the check that runs owes no second reset and has
// nothing left to release. The name is from before review round 7,
// when patches waited; TestMailboxPutOffPatchGoesAsAQuietBump covers
// the quiet bump itself.
func TestMailboxPutOffResetHoldsOnlyPatches(t *testing.T) {
	mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
	mb.Join(joined("a"))
	patch := func(commit string) {
		mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: commit, Prev: "1", Rev: "2", Patch: []byte(`{}`)})
	}
	mb.Check(nil, liveseam.ThenReset)
	if c := mb.startCheck(); c == nil || !c.tick {
		t.Fatalf("startCheck = %+v, want a budgeted check", c)
	}
	mb.checked(false)
	if got := strings.Join(eventsOf(mb.drain()), "|"); got != `live {"r":1}` {
		t.Fatalf("drain after the put-off = %s, want the reset frame at once", got)
	}
	patch("p1")
	bump(mb, "a", 1, "c1", "secret")
	got := strings.Join(eventsOf(mb.drain()), "|")
	if got != `live {"b":[{"k":"a","x":["p1","c1"]}]}` {
		t.Fatalf("drain while the check waits = %s, want one bump naming no record and no patch data", got)
	}
	mb.retryBudget()
	if c := mb.startCheck(); c == nil || !c.tick || c.then == liveseam.ThenReset {
		t.Fatalf("startCheck after the retry = %+v, want the budgeted check without a second reset", c)
	}
	patch("p2")
	bump(mb, "a", 1, "c2", "secret")
	mb.checked(false)
	got = strings.Join(eventsOf(mb.drain()), "|")
	if got != `live {"b":[{"k":"a","x":["p2","c2"]}]}|live {"stale":["a"]}` {
		t.Fatalf("drain after a second put-off = %s, want one bump naming no record and no patch data, then a stale frame", got)
	}
	mb.retryBudget()
	if mb.startCheck() == nil {
		t.Fatal("the retried check did not start")
	}
	mb.checked(true)
	if got = strings.Join(eventsOf(mb.drain()), "|"); got != `live {"fresh":1}` {
		t.Fatalf("drain after the check ran = %s, want no second reset, nothing held and a fresh frame", got)
	}
}

// budgetConn is a stream's memberships on a replica whose join budget
// has left joins for the first few checks only, as a share past its
// bound does: every later budgeted check is put off.
type budgetConn struct{ left *atomic.Int32 }

func (c budgetConn) Recheck(_ context.Context, _ []string, tick bool) bool {
	return !tick || c.left.Add(-1) >= 0
}

func (budgetConn) Close() {}

func (budgetConn) AdmittedAs(context.Context) bool { return true }

// More streams than the join budget has room for all get their reset
// frame within a bound, with no retry in sight: a put-off check does not
// freeze the page. Bumps reach every stream, and a value patch's data
// reaches only a stream whose check ran.
func TestEveryStreamGetsItsResetPastTheBudget(t *testing.T) {
	const streams, share = 40, 8
	m := NewManager()
	m.recheckEvery, m.recheckSoon = time.Hour, time.Hour
	left := &atomic.Int32{}
	left.Store(share)
	mbs := make(chan liveseam.Mailbox, streams)
	isl, _ := liveseam.IslandsOf(m)
	isl.SetLiveHooks(&liveseam.Hooks{Admit: func(_ context.Context, _ url.Values, mb liveseam.Mailbox) (liveseam.Conn, string) {
		mb.Join(map[string]uint64{"a": 1})
		mbs <- mb
		return budgetConn{left}, `{"ready":1,"denied":[],"skipped":[]}`
	}})
	server := httptest.NewServer(http.HandlerFunc(m.ServeSSE))
	t.Cleanup(server.Close)
	logs := make([]*streamtest.Tail, streams)
	for i := range logs {
		resp, cancel := openStream(t, server.URL+"?session=s"+strconv.Itoa(i))
		t.Cleanup(func() { _ = resp.Body.Close() })
		t.Cleanup(cancel)
		logs[i] = streamtest.Read(resp.Body)
	}
	every := func(frame string) func() bool {
		return func() bool {
			for _, l := range logs {
				if !l.Has(frame) {
					return false
				}
			}
			return true
		}
	}
	waitFor(t, 5*time.Second, "every ready frame", every(`"ready":1`))
	all := make([]liveseam.Mailbox, streams)
	for i := range all {
		all[i] = <-mbs
		all[i].Check(nil, liveseam.ThenReset)
	}
	waitFor(t, 2*time.Second, "every stream's reset frame", every(`{"r":1}`))
	for _, mb := range all {
		mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "p1", Prev: "1", Rev: "2", Patch: []byte(`{}`)})
		mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c1", Tags: []string{"t"}})
	}
	waitFor(t, 2*time.Second, "every stream's bump", every(`"c1"`))
	patched := 0
	for _, l := range logs {
		if l.Has(`"pv"`) {
			patched++
		}
	}
	if patched > share {
		t.Fatalf("%d streams got a value patch, want at most the %d whose check ran", patched, share)
	}
}

// panicConn is a Conn whose Recheck panics.
type panicConn struct{ scriptedConn }

func (*panicConn) Recheck(context.Context, []string, bool) bool { panic("join blew up") }

// A panicking recheck closes the stream without sending the work it
// held: it is neither a check that ran nor one the budget put off.
func TestRecheckPanicClosesWithoutHeldWork(t *testing.T) {
	m := NewManager()
	log, mb := serveJoined(t, m, &panicConn{})
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "held", Tags: []string{"t"}, Check: true})
	waitFor(t, 2*time.Second, "the stream to close", log.Done)
	if log.Has(`"held"`) {
		t.Fatal("the bump the panicking check held went out")
	}
}

// Two tenants whose users share an id never share an admission bucket:
// the signed-in client key names the tenant. An anonymous address keeps
// one key across tenants, so naming another tenant does not buy an
// address a second bucket.
func TestTenantsWithOneUserIDDoNotShareTheAdmissionRate(t *testing.T) {
	m := NewManager()
	isl, _ := liveseam.IslandsOf(m)
	var mu sync.Mutex
	charged := map[string]bool{}
	isl.SetLiveHooks(&liveseam.Hooks{Limit: func(client string, _ url.Values) error {
		mu.Lock()
		defer mu.Unlock()
		if charged[client] {
			return errors.New("past the rate")
		}
		charged[client] = true
		return nil
	}})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		r = r.WithContext(handler.SetTenantID(r.Context(), q.Get("tenant")))
		m.ServeSSEWithPresence(w, r, PresenceIdentity{UserID: q.Get("user")}, PresenceTopics{})
	}))
	t.Cleanup(server.Close)
	status := func(session, tnt, user string) int {
		resp, cancel := openStream(t, server.URL+"?session="+session+"&tenant="+tnt+"&user="+user)
		t.Cleanup(cancel)
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if got := status("s1", "t1", "1"); got != http.StatusOK {
		t.Fatalf("tenant t1's user 1: status %d, want 200", got)
	}
	if got := status("s2", "t2", "1"); got != http.StatusOK {
		t.Fatalf("tenant t2's user 1: status %d, want 200; it shared t1's bucket", got)
	}
	if got := status("s3", "t1", "1"); got != http.StatusTooManyRequests {
		t.Fatalf("tenant t1's user 1 again: status %d, want 429 from its own bucket", got)
	}
	r := httptest.NewRequest(http.MethodGet, "/__gofastr/sse?session=s", nil)
	anonA := m.ClientKey(r.WithContext(handler.SetTenantID(r.Context(), "t1")), PresenceIdentity{})
	anonB := m.ClientKey(r.WithContext(handler.SetTenantID(r.Context(), "t2")), PresenceIdentity{})
	if anonA != anonB {
		t.Fatalf("one address in two tenants has keys %q and %q, want one", anonA, anonB)
	}
}

// A stream whose tenant moved after it connected closes before its next
// frame: its seat and join rate count under the old tenant's key.
func TestStreamClosesWhenItsTenantMoves(t *testing.T) {
	m := NewManager()
	var tnt atomic.Value
	tnt.Store("t1")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := handler.SetTenantID(r.Context(), "t1")
		ctx = handler.AddPrincipalCheck(ctx, func(c context.Context) (context.Context, bool) {
			return handler.SetTenantID(c, tnt.Load().(string)), true
		})
		m.ServeSSEWithPresence(w, r.WithContext(ctx), PresenceIdentity{UserID: "u1"}, PresenceTopics{})
	}))
	t.Cleanup(server.Close)
	resp, cancel := openStream(t, server.URL+"?session=s1")
	t.Cleanup(cancel)
	t.Cleanup(func() { _ = resp.Body.Close() })
	log := streamtest.Read(resp.Body)
	waitForStreams(t, m, "s1", 1)
	m.PushUpdate(IslandUpdate{IslandID: "i", HTML: "before"}, "s1")
	waitFor(t, 2*time.Second, "the first update", func() bool { return log.Has("before") })
	tnt.Store("t2")
	m.PushUpdate(IslandUpdate{IslandID: "i", HTML: "after"}, "s1")
	waitFor(t, 2*time.Second, "the stream to close", log.Done)
	if log.Has("after") {
		t.Fatal("a stream sent a frame after its tenant moved")
	}
}

// An explicit check is put off only when a join gave no answer. It holds
// the CheckEachChange work it reviewed, patch data included, until a
// check that gets an answer runs, and its retry stays outside the join
// budget.
func TestMailboxUnansweredCheckHoldsWhatItReviewed(t *testing.T) {
	mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
	mb.Join(joined("a"))
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c1", Prev: "1", Rev: "2", Patch: []byte(`{"secret":1}`), Check: true})
	c := mb.startCheck()
	if c == nil || c.tick {
		t.Fatalf("startCheck = %+v, want an explicit check", c)
	}
	mb.checked(false)
	if got := strings.Join(eventsOf(mb.drain()), "|"); got != `live {"stale":["a"]}` {
		t.Fatalf("drain after an unanswered check = %s, want the reviewed patch held and a stale frame naming a", got)
	}
	mb.retryCheck()
	if c := mb.startCheck(); c == nil || c.tick {
		t.Fatalf("startCheck after the retry = %+v, want an explicit check outside the budget", c)
	}
	mb.checked(true)
	if got := strings.Join(eventsOf(mb.drain()), "|"); !strings.Contains(got, `secret`) || !strings.HasSuffix(got, `live {"fresh":1}`) {
		t.Fatalf("drain after the answered check = %s, want the patch released, then a fresh frame", got)
	}
}

// outageConn is a stream on a replica whose join budget is spent, so a
// budgeted check runs no join, and whose first join fails, as a database
// outage does; every later explicit check's join answers.
type outageConn struct {
	mu     sync.Mutex
	joins  int // explicit checks whose joins ran
	budget int // budgeted checks, each put off without a join
}

func (c *outageConn) Recheck(_ context.Context, _ []string, tick bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if tick {
		c.budget++
		return false
	}
	c.joins++
	return c.joins > 1
}

func (*outageConn) Close() {}

func (*outageConn) AdmittedAs(context.Context) bool { return true }

func (c *outageConn) counts() (joins, budget int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.joins, c.budget
}

// A CheckEachChange bump whose check got no answer stays held, and the
// retry, with the join budget spent, still runs its join outside the
// budget and releases the bump once that join answers.
func TestUnansweredCheckRetriesOutsideASpentBudget(t *testing.T) {
	m := NewManager()
	m.recheckEvery, m.recheckSoon = time.Hour, 50*time.Millisecond
	conn := &outageConn{}
	log, mb := serveJoined(t, m, conn)
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c1", Prev: "1", Rev: "2", Patch: []byte(`{"secret":1}`), Check: true})
	waitFor(t, 2*time.Second, "the retried join", func() bool { joins, _ := conn.counts(); return joins >= 2 })
	waitFor(t, 2*time.Second, "the held patch after the join answered", func() bool { return log.Has(`"secret"`) })
	if _, budget := conn.counts(); budget != 0 {
		t.Fatalf("the retry of an explicit check went through the spent budget %d times", budget)
	}
}

// A check that gets no answer sends a stale frame naming the addresses
// whose work waits, again only when that set grows; the page hears fresh
// once a check gets an answer, or once every waiting address is cleared.
func TestMailboxStaleAndFreshFrames(t *testing.T) {
	mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
	mb.Join(joined("a", "b"))
	unanswered := func() string {
		mb.startCheck()
		mb.checked(false)
		return strings.Join(eventsOf(mb.drain()), "|")
	}
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	if got := unanswered(); got != `live {"stale":["a"]}` {
		t.Fatalf("drain after an unanswered check of a = %s, want a stale frame naming a", got)
	}
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	if got := unanswered(); got != "" {
		t.Fatalf("drain after a second unanswered check of a = %s, want no repeated stale frame", got)
	}
	mb.retryCheck() // the retry checks only what was put off
	if c := mb.startCheck(); c == nil || c.all || !c.covers("a") || c.covers("b") {
		t.Fatalf("the retry = %+v, want a check of a alone", c)
	}
	mb.checked(false)
	if got := strings.Join(eventsOf(mb.drain()), "|"); got != "" {
		t.Fatalf("drain after an unanswered retry of a = %s, want no repeated stale frame", got)
	}
	mb.Check([]string{"b"}, liveseam.ThenNothing)
	if got := unanswered(); got != `live {"stale":["a","b"]}` {
		t.Fatalf("drain after an unanswered check of b = %s, want a stale frame naming a and b", got)
	}
	mb.retryCheck()
	mb.startCheck()
	mb.checked(true)
	if got := strings.Join(eventsOf(mb.drain()), "|"); got != `live {"fresh":1}` {
		t.Fatalf("drain after an answered retry = %s, want fresh", got)
	}
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	unanswered()
	mb.Clear([]string{"a"})
	if got := strings.Join(eventsOf(mb.drain()), "|"); got != `live {"clear":["a"]}|live {"fresh":1}` {
		t.Fatalf("drain after the stale a is cleared = %s, want the clear, then fresh", got)
	}
}

// A tick queued behind an explicit check that gets no answer reviews the
// work that check held. When the tick is put off too, that work stays
// held: no patch data goes out before a check gets an answer.
func TestMailboxPutOffTickKeepsWhatAnUnansweredCheckHeld(t *testing.T) {
	mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
	mb.Join(joined("a"))
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c1", Prev: "1", Rev: "2", Patch: []byte(`{"secret":1}`), Check: true})
	if c := mb.startCheck(); c == nil || c.tick {
		t.Fatalf("startCheck = %+v, want an explicit check", c)
	}
	mb.tickCheck() // the periodic check comes due while the explicit one runs
	mb.checked(false)
	if c := mb.startCheck(); c == nil || !c.tick {
		t.Fatalf("startCheck = %+v, want the queued tick", c)
	}
	mb.checked(false)
	if got := strings.Join(eventsOf(mb.drain()), "|"); strings.Contains(got, "secret") || got != `live {"stale":["a"]}` {
		t.Fatalf("drain after the put-off tick = %s, want the patch held and a stale frame naming a", got)
	}
	mb.retryCheck()
	mb.startCheck()
	mb.checked(true)
	if got := strings.Join(eventsOf(mb.drain()), "|"); !strings.Contains(got, "secret") || !strings.HasSuffix(got, `live {"fresh":1}`) {
		t.Fatalf("drain after the answered retry = %s, want the patch released, then fresh", got)
	}
}

// The page hears fresh only when the check that carries the put-off work
// gets its answer. Another check that answers first, even after the retry
// timer has queued that work, leaves the page stale.
func TestMailboxFreshWaitsForTheRetry(t *testing.T) {
	mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
	mb.Join(joined("a", "b"))
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	mb.startCheck()
	mb.checked(false)
	if got := strings.Join(eventsOf(mb.drain()), "|"); got != `live {"stale":["a"]}` {
		t.Fatalf("drain after an unanswered check of a = %s, want a stale frame naming a", got)
	}
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	mb.startCheck()
	mb.checked(true)
	if got := eventsOf(mb.drain()); len(got) != 0 {
		t.Fatalf("another check of a sent %v while its retry was deferred", got)
	}
	mb.Check([]string{"b"}, liveseam.ThenNothing)
	mb.startCheck()
	mb.retryCheck() // the retry is queued behind the check of b
	mb.checked(true)
	if got := strings.Join(eventsOf(mb.drain()), "|"); got != "" {
		t.Fatalf("drain after the check of b answered = %s, want nothing while the retry waits", got)
	}
	if c := mb.startCheck(); c == nil || !c.retry {
		t.Fatalf("startCheck = %+v, want the retry", c)
	}
	mb.checked(true)
	if got := strings.Join(eventsOf(mb.drain()), "|"); got != `live {"fresh":1}` {
		t.Fatalf("drain after the answered retry = %s, want fresh", got)
	}
}

// An explicit check queued while a retry runs keeps just its own
// address stale. Its answer can finish the wait without another retry.
func TestMailboxFreshWaitsForQueuedExplicitCheck(t *testing.T) {
	mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
	mb.Join(joined("a", "b"))
	mb.Check(nil, liveseam.ThenNothing)
	mb.startCheck()
	mb.checked(false)
	mb.drain()
	mb.retryCheck()
	mb.startCheck()
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	secretPatch(mb, "c1")
	mb.checked(true)
	if got := eventsOf(mb.drain()); len(got) != 0 {
		t.Fatalf("retry sent %v while a still waits for an explicit check", got)
	}
	if !mb.stale["a"] || mb.stale["b"] {
		t.Fatalf("stale after the retry = %v, want only a", mb.stale)
	}
	if c := mb.startCheck(); c == nil || c.retry || c.tick {
		t.Fatalf("next check = %+v, want the explicit check", c)
	}
	mb.checked(true)
	if got := strings.Join(eventsOf(mb.drain()), "|"); !strings.Contains(got, "secret") || !strings.HasSuffix(got, `live {"fresh":1}`) {
		t.Fatalf("after the explicit answer got %s, want the patch then fresh", got)
	}
}

// A queued periodic check can spend its whole budget and run no joins.
// It cannot keep an answered address stale.
func TestMailboxFreshDoesNotWaitForPeriodicBudget(t *testing.T) {
	mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
	mb.Join(joined("a"))
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	mb.startCheck()
	mb.checked(false)
	mb.drain()
	mb.retryCheck()
	mb.startCheck()
	mb.tickCheck()
	mb.checked(true)
	if got := strings.Join(eventsOf(mb.drain()), "|"); got != `live {"fresh":1}` {
		t.Fatalf("answered retry with a periodic check queued sent %q, want fresh", got)
	}
	mb.startCheck()
	mb.checked(false)
	if got := eventsOf(mb.drain()); len(got) != 0 {
		t.Fatalf("budget-only deferral sent %v", got)
	}
}

// While an explicit check of an address waits for an answer, a later
// value patch of a channel without CheckEachChange goes out as a quiet
// bump carrying none of its data; once the retry answers, patches carry
// their data again.
func TestMailboxStaleAddressSendsNoPatchData(t *testing.T) {
	mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
	mb.Join(joined("a"))
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	mb.startCheck()
	mb.checked(false)
	mb.drain()
	secretPatch(mb, "c1")
	if got := strings.Join(eventsOf(mb.drain()), "|"); strings.Contains(got, "secret") || !strings.Contains(got, `"q":1`) {
		t.Fatalf("drain of a patch while a is stale = %s, want a quiet bump without the data", got)
	}
	mb.retryCheck()
	mb.startCheck()
	mb.checked(true)
	mb.drain()
	secretPatch(mb, "c2")
	if got := strings.Join(eventsOf(mb.drain()), "|"); !strings.Contains(got, "secret") {
		t.Fatalf("drain of a patch after the answered retry = %s, want its data", got)
	}
}

// A periodic check whose join gave no answer asks for an explicit check of
// that address while it runs. From then on the address's work waits for
// that check: a value patch is held, and when the explicit check gets no
// answer either, the address is stale and the patch stays held.
func TestMailboxUnansweredTickHoldsThroughItsExplicitCheck(t *testing.T) {
	mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
	mb.Join(joined("a"))
	mb.tickCheck()
	if c := mb.startCheck(); c == nil || !c.tick {
		t.Fatalf("startCheck = %+v, want the periodic check", c)
	}
	mb.Check([]string{"a"}, liveseam.ThenNothing) // the hub, inside Recheck
	mb.checked(true)
	secretPatch(mb, "c1")
	if c := mb.startCheck(); c == nil || c.tick || !c.covers("a") {
		t.Fatalf("startCheck = %+v, want the explicit check of a", c)
	}
	mb.checked(false)
	if got := strings.Join(eventsOf(mb.drain()), "|"); strings.Contains(got, "secret") || got != `live {"stale":["a"]}` {
		t.Fatalf("drain after the explicit check got no answer = %s, want the patch held and a stale", got)
	}
}

// A periodic check put off while the retry of an unanswered explicit check
// waits in want, not in deferred, still holds the work that check held.
func TestMailboxPutOffTickHoldsAStaleAddressAfterTheRetryQueued(t *testing.T) {
	mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
	mb.Join(joined("a"))
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c1", Prev: "1", Rev: "2", Patch: []byte(`{"secret":1}`), Check: true})
	mb.startCheck()
	mb.tickCheck() // queued behind the explicit check
	mb.checked(false)
	mb.drain()
	if c := mb.startCheck(); c == nil || !c.tick {
		t.Fatalf("startCheck = %+v, want the queued periodic check", c)
	}
	mb.retryCheck() // the explicit retry moves into want while the tick runs
	mb.checked(false)
	if got := strings.Join(eventsOf(mb.drain()), "|"); strings.Contains(got, "secret") {
		t.Fatalf("drain after the put-off tick = %s, want the stale address's patch held", got)
	}
	mb.startCheck()
	mb.checked(true)
	if got := strings.Join(eventsOf(mb.drain()), "|"); !strings.Contains(got, "secret") || !strings.HasSuffix(got, `live {"fresh":1}`) {
		t.Fatalf("drain after the answered retry = %s, want the patch, then fresh", got)
	}
}

func deferBothChecks(t *testing.T, mb *mailbox, tickFirst bool) {
	t.Helper()
	for _, tick := range []bool{tickFirst, !tickFirst} {
		if tick {
			mb.tickCheck()
		} else {
			mb.Check([]string{"a"}, liveseam.ThenNothing)
		}
		if c := mb.startCheck(); c == nil || c.tick != tick {
			t.Fatalf("tick first %v: got %+v, want tick=%v", tickFirst, c, tick)
		}
		mb.checked(false)
	}
}

func TestMailboxRetryKeepsPeriodicWorkBudgeted(t *testing.T) {
	for _, tickFirst := range []bool{false, true} {
		mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
		mb.Join(joined("a", "b"))
		deferBothChecks(t, mb, tickFirst)
		if got := strings.Join(eventsOf(mb.drain()), "|"); got != `live {"stale":["a"]}` {
			t.Fatalf("tick first %v: %s, want only a stale", tickFirst, got)
		}
		mb.retryBudget()
		mb.retryCheck()
		if c := mb.startCheck(); c == nil || c.tick || !c.covers("a") || c.covers("b") {
			t.Fatalf("tick first %v: explicit retry %+v, want a alone", tickFirst, c)
		}
		mb.checked(true)
		if got := strings.Join(eventsOf(mb.drain()), "|"); got != `live {"fresh":1}` {
			t.Fatalf("got %s, want fresh without waiting for the budget", got)
		}
		if c := mb.startCheck(); c == nil || !c.tick || !c.periodic || !c.all {
			t.Fatalf("tick first %v: periodic retry %+v, want every address inside the budget", tickFirst, c)
		}
		mb.checked(true)
	}
}

func TestMailboxUnansweredCheckSendsRecheckOnce(t *testing.T) {
	mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
	mb.Join(joined("a"))
	mb.Check(nil, liveseam.ThenRecheck)
	mb.startCheck()
	secretPatch(mb, "c1")
	mb.checked(false)
	if got := strings.Join(eventsOf(mb.drain()), "|"); got != `live {"recheck":1}|live {"stale":["a"]}` {
		t.Fatalf("got %s, want the rejoin signal and stale with the patch held", got)
	}
	mb.retryCheck()
	mb.startCheck()
	mb.checked(true)
	if got := strings.Join(eventsOf(mb.drain()), "|"); strings.Contains(got, "recheck") || !strings.Contains(got, "secret") || !strings.HasSuffix(got, `live {"fresh":1}`) {
		t.Fatalf("got %s, want the held patch and fresh only", got)
	}
}

func TestMailboxExplicitRetryPreservesResetGate(t *testing.T) {
	mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
	mb.Join(joined("a", "b"))
	mb.Check(nil, liveseam.ThenReset)
	mb.startCheck()
	mb.checked(false)
	mb.drain()
	mb.Check([]string{"b"}, liveseam.ThenNothing)
	mb.startCheck()
	mb.checked(false)
	mb.drain()
	mb.retryCheck()
	if c := mb.startCheck(); c == nil || c.tick || c.covers("a") || !c.covers("b") {
		t.Fatalf("retry %+v, want an explicit check of b", c)
	}
	secretPatch(mb, "before")
	mb.checked(true)
	secretPatch(mb, "after")
	if got := strings.Join(eventsOf(mb.drain()), "|"); strings.Contains(got, "secret") || !strings.Contains(got, `"q":1`) {
		t.Fatalf("got %s, want quiet bumps until the reset check runs", got)
	}
	mb.retryBudget()
	if c := mb.startCheck(); c == nil || !c.tick || !c.gated || !c.all {
		t.Fatalf("retry %+v, want a budgeted reset retry", c)
	}
	mb.checked(true)
	secretPatch(mb, "released")
	if got := strings.Join(eventsOf(mb.drain()), "|"); !strings.Contains(got, "secret") || strings.Contains(got, `"r":1`) {
		t.Fatalf("got %s, want the patch without another reset", got)
	}
}

func TestMailboxEscalatedCheckBacksOff(t *testing.T) {
	mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
	mb.Join(joined("a", "b"))
	mb.tickCheck()
	mb.startCheck()
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	mb.checked(true)
	for _, seconds := range []time.Duration{5, 10, 20, 40, 60, 60} {
		if c := mb.startCheck(); c == nil || c.tick || !c.covers("a") || c.covers("b") {
			t.Fatalf("escalated check %+v, want a alone", c)
		}
		if _, retry := mb.checked(false); retry == nil || retry.retryDelay(liveRecheckSoon) != seconds*time.Second {
			t.Fatalf("retry %+v, want a delay of %v", retry, seconds*time.Second)
		}
		mb.tickCheck()
		mb.startCheck()
		if _, retry := mb.checked(false); retry == nil || retry.retryDelay(liveRecheckSoon) != liveRecheckSoon {
			t.Fatalf("budget retry %+v, want the original short delay", retry)
		}
		mb.retryBudget()
		mb.startCheck()
		mb.checked(true)
		mb.retryCheck()
	}
	mb.startCheck()
	mb.checked(true)
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	mb.startCheck()
	if _, retry := mb.checked(false); retry == nil || retry.retryDelay(liveRecheckSoon) != liveRecheckSoon {
		t.Fatalf("new retry %+v, want the short delay after recovery", retry)
	}
}

func TestStreamNewFailureCanOnlyAdvanceRetry(t *testing.T) {
	for _, tc := range []struct {
		name, addr                string
		failures                  int
		elapsed, earliest, latest time.Duration
	}{
		{"new address shortens a long wait", "b", 4, time.Second, 5500 * time.Millisecond, 6500 * time.Millisecond},
		{"same address keeps its backoff", "a", 4, time.Second, 54 * time.Second, 66 * time.Second},
		{"new address cannot postpone an earlier retry", "b", 1, 8 * time.Second, 9 * time.Second, 11 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				got := sharedRetryDelay(t, tc.addr, tc.failures, tc.elapsed)
				if got < tc.earliest || got > tc.latest {
					t.Fatalf("retry after %v, want %v to %v including jitter", got, tc.earliest, tc.latest)
				}
			})
		})
	}
}

// sharedRetryDelay measures from the start of a's wait, including the
// simulated time that passes before the second failure.
func sharedRetryDelay(t *testing.T, addr string, failures int, elapsed time.Duration) time.Duration {
	t.Helper()
	mb := newMailbox(time.Now, 0, 0, &atomic.Int64{})
	mb.Join(joined("a", "b"))
	s := &sseStream{m: &Manager{recheckSoon: liveRecheckSoon}, mb: mb}
	retry := time.NewTimer(time.Hour)
	defer retry.Stop()
	fail := func() {
		t.Helper()
		if c := mb.startCheck(); c == nil || c.tick {
			t.Fatalf("check %+v, want an explicit check", c)
		}
		s.checkEnded(checkPutOff, nil, retry, nil)
	}
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	for range failures {
		fail()
		<-retry.C
		s.retryDue()
	}
	start := time.Now()
	fail()
	time.Sleep(elapsed)
	mb.Check([]string{addr}, liveseam.ThenNothing)
	fail()
	delay := (<-retry.C).Sub(start)
	s.retryDue()
	if c := mb.startCheck(); c == nil || c.tick || !c.covers("a") || !c.covers(addr) {
		t.Fatalf("retry %+v, want both failures covered outside the periodic budget", c)
	}
	return delay
}
