package island

import (
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/liveseam"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time      { return c.t }
func (c *fakeClock) add(d time.Duration) { c.t = c.t.Add(d) }

func newClockedMailbox(c *fakeClock) *mailbox {
	return newMailbox(c.now, 100*time.Millisecond, 400*time.Millisecond, &atomic.Int64{})
}

func newJoinedMailbox(addrs ...string) *mailbox {
	mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
	mb.Join(joined(addrs...))
	return mb
}

func eventsOf(frames []eventFrame) []string {
	out := make([]string, len(frames))
	for i, f := range frames {
		out[i] = f.event + " " + f.data
	}
	return out
}

func drained(mb *mailbox) string { return strings.Join(eventsOf(mb.drain()), "|") }

func assertDrain(t *testing.T, mb *mailbox, want string) {
	t.Helper()
	if got := drained(mb); got != want {
		t.Fatalf("drain = %q, want %q", got, want)
	}
}

func assertDrainHas(t *testing.T, mb *mailbox, wantSub, forbidSub, wantSuffix string) {
	t.Helper()
	got := drained(mb)
	if wantSub != "" && !strings.Contains(got, wantSub) {
		t.Fatalf("drain = %q, want substring %q", got, wantSub)
	}
	if forbidSub != "" && strings.Contains(got, forbidSub) {
		t.Fatalf("drain = %q, must not contain %q", got, forbidSub)
	}
	if wantSuffix != "" && !strings.HasSuffix(got, wantSuffix) {
		t.Fatalf("drain = %q, want suffix %q", got, wantSuffix)
	}
}

func bump(mb *mailbox, addr string, gen uint64, commit string, tags ...string) {
	mb.Bump(liveseam.Bump{Addr: addr, Gen: gen, Commit: commit, Tags: tags})
}

func secretPatch(mb liveseam.Mailbox, commit string) {
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: commit, Prev: "1", Rev: "2", Patch: []byte(`{"secret":1}`)})
}

func joined(addrs ...string) map[string]uint64 {
	out := map[string]uint64{}
	for i, a := range addrs {
		out[a] = uint64(i + 1)
	}
	return out
}

func runCheck(mb *mailbox, ok bool) *liveCheck {
	c := mb.startCheck()
	mb.checked(ok)
	return c
}

func TestMailboxIslandKeepsLatestPerID(t *testing.T) {
	mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
	mb.island("a", "1")
	mb.island("b", "1")
	mb.island("a", "2")
	assertDrain(t, mb, "island "+islandJSON("a", "2")+"|island "+islandJSON("b", "1"))
	assertDrain(t, mb, "")
}

func TestMailboxBumpsMergePerAddress(t *testing.T) {
	mb := newJoinedMailbox("a", "b")
	bump(mb, "a", 1, "c1", "t1")
	bump(mb, "a", 1, "c2", "t2", "t1")
	mb.Bump(liveseam.Bump{Addr: "b", Gen: 2, Commit: "c3"})
	assertDrain(t, mb, `live {"b":[{"k":"a","x":["c1","c2"],"r":["t1","t2"]},{"k":"b","x":"c3"}]}`)
}

func TestMailboxDropsStaleGenerations(t *testing.T) {
	mb := newJoinedMailbox("a")
	bump(mb, "a", 2, "c1", "t")
	bump(mb, "z", 1, "c1", "t")
	assertDrain(t, mb, "")
	bump(mb, "a", 1, "c2", "t")
	mb.Join(map[string]uint64{"a": 3})
	assertDrain(t, mb, "")
	bump(mb, "a", 3, "c3", "t")
	assertDrainHas(t, mb, `"c3"`, "", "")
}

func TestMailboxCommitAndTagCaps(t *testing.T) {
	mb := newJoinedMailbox("a", "b")
	for i := range maxCommitsPerKey + 1 {
		bump(mb, "a", 1, "c"+strconv.Itoa(i), "t")
	}
	tags := make([]string, maxTagsPerKey+1)
	for i := range tags {
		tags[i] = "t" + strconv.Itoa(i)
	}
	bump(mb, "b", 2, "c", tags...)
	assertDrain(t, mb, `live {"b":[{"k":"a","r":["t"]},{"k":"b","x":"c"}]}`)
}

func TestMailboxOverflowResets(t *testing.T) {
	for name, fill := range map[string]func(*mailbox){
		"addresses": overflowAddresses,
		"patches":   overflowPatches,
		"bytes":     overflowBytes,
	} {
		t.Run(name, func(t *testing.T) {
			mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
			fill(mb)
			bump(mb, "a", 1, "late")
			assertDrain(t, mb, `live {"r":1}`)
			if mb.liveBytes != 0 || mb.patches != 0 || len(mb.items) != 0 {
				t.Fatalf("after reset counts %d bytes, %d patches, %d items", mb.liveBytes, mb.patches, len(mb.items))
			}
		})
	}
}

func overflowAddresses(mb *mailbox) {
	gens := map[string]uint64{}
	for i := range maxLiveAddrs + 1 {
		gens["a"+strconv.Itoa(i)] = 1
	}
	mb.Join(gens)
	for a := range gens {
		bump(mb, a, 1, "c")
	}
}

func overflowPatches(mb *mailbox) {
	mb.Join(map[string]uint64{"a": 1})
	for i := range maxLivePatches + 1 {
		mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c", Prev: strconv.Itoa(i), Rev: strconv.Itoa(i + 1), Patch: []byte(`{}`)})
	}
}

func overflowBytes(mb *mailbox) {
	mb.Join(map[string]uint64{"a": 1})
	for range 8 {
		mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c", Prev: "1", Rev: "2", Patch: []byte(`"` + strings.Repeat("x", maxLiveBytes/4) + `"`)})
	}
}

func TestMailboxPatchEntry(t *testing.T) {
	mb := newJoinedMailbox("v/1")
	mb.Bump(liveseam.Bump{Addr: "v/1", Gen: 1, Commit: "c1", Prev: "4", Rev: "5", Patch: []byte(`{"n":1}`)})
	assertDrain(t, mb, `live {"b":[{"k":"v/1","x":"c1","r":[],"pv":"4","v":"5","p":{"n":1}}]}`)
}

func TestMailboxClearGoesFirstAndDropsWork(t *testing.T) {
	mb := newJoinedMailbox("a", "b")
	bump(mb, "a", 1, "c1", "t")
	bump(mb, "b", 2, "c1", "t")
	mb.island("i", "x")
	mb.Clear([]string{"a"})
	bump(mb, "a", 1, "c2", "t")
	got := eventsOf(mb.drain())
	if len(got) != 3 || got[0] != `live {"clear":["a"]}` || !strings.HasPrefix(got[1], `live {"b":[{"k":"b"`) || strings.Contains(got[1], `"k":"a"`) {
		t.Fatalf("drain = %v, want clear then b's bump then island", got)
	}
}

func TestMailboxCheckHoldsItsAddresses(t *testing.T) {
	mb := newJoinedMailbox("a", "b")
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	bump(mb, "a", 1, "c1", "t")
	bump(mb, "b", 2, "c1", "t")
	if c := mb.startCheck(); c == nil || c.all || !c.addrs["a"] || c.tick {
		t.Fatalf("startCheck = %+v, want check of a", c)
	}
	if mb.startCheck() != nil {
		t.Fatal("second check started while one runs")
	}
	assertDrainHas(t, mb, `"k":"b"`, `"k":"a"`, "")
	mb.checked(true)
	assertDrainHas(t, mb, `"k":"a"`, "", "")
}

func TestMailboxCheckOwesItsFrame(t *testing.T) {
	for then, want := range map[liveseam.Then]string{liveseam.ThenRecheck: `live {"recheck":1}`, liveseam.ThenReset: `live {"r":1}`} {
		mb := newJoinedMailbox("a")
		mb.Check(nil, then)
		if c := mb.startCheck(); c == nil || !c.all {
			t.Fatalf("startCheck = %+v, want all", c)
		}
		assertDrain(t, mb, "")
		mb.checked(true)
		assertDrain(t, mb, want)
	}
}

func TestMailboxDeferredResetWaitsForTheTimer(t *testing.T) {
	mb := newJoinedMailbox("a")
	mb.Check(nil, liveseam.ThenReset)
	if c := runCheck(mb, false); c == nil || !c.tick {
		t.Fatalf("startCheck = %+v, want budgeted check", c)
	}
	assertDrain(t, mb, `live {"r":1}`)
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c1", Prev: "1", Rev: "2", Patch: []byte(`{}`)})
	assertDrain(t, mb, `live {"b":[{"k":"a","x":"c1","r":[],"q":1}]}`)
	if mb.startCheck() != nil {
		t.Fatal("deferred check started before timer")
	}
	mb.tickCheck()
	if c := runCheck(mb, true); c == nil || !c.all || !c.tick {
		t.Fatalf("startCheck after timer = %+v, want budgeted check", c)
	}
	assertDrain(t, mb, "")
}

func TestMailboxIslandsGoAtOnceBumpsArePaced(t *testing.T) {
	clock := &fakeClock{t: time.Unix(100, 0)}
	mb := newClockedMailbox(clock)
	mb.Join(joined("a"))
	bump(mb, "a", 1, "c1")
	if d := mb.delay(); d != 0 {
		t.Fatalf("first bump waits %v", d)
	}
	mb.drain()
	bump(mb, "a", 1, "c2")
	if d := mb.delay(); d != 100*time.Millisecond {
		t.Fatalf("second bump waits %v, want 100ms", d)
	}
	mb.island("i", "x")
	if d := mb.delay(); d != 0 {
		t.Fatalf("island waits %v, want 0", d)
	}
	if got := eventsOf(mb.drain()); len(got) != 2 || !strings.Contains(got[0], `"c2"`) {
		t.Fatalf("drain = %v, want bump and island", got)
	}
}

func TestMailboxIslandByteBudget(t *testing.T) {
	var dropped atomic.Int64
	mb := newMailbox(time.Now, 100*time.Millisecond, 400*time.Millisecond, &dropped)
	mb.island("a", strings.Repeat("x", maxPendingBytes-1))
	mb.island("b", "x")
	if dropped.Load() != 1 || len(mb.drain()) != 1 {
		t.Fatalf("dropped=%d, want 1 drop and 1 frame", dropped.Load())
	}
}

func assertDelay(t *testing.T, mb *mailbox, want time.Duration, label string) {
	t.Helper()
	if got := mb.delay(); got != want {
		t.Fatalf("%s: delay=%v, want %v", label, got, want)
	}
}

func TestPacerAdaptiveWindow(t *testing.T) {
	clock := &fakeClock{t: time.Unix(100, 0)}
	mb := newClockedMailbox(clock)
	gens := map[string]uint64{}
	for n := range 40 {
		gens["a"+strconv.Itoa(n)] = 1
	}
	mb.Join(gens)
	bump(mb, "a1", 1, "c")
	assertDelay(t, mb, 0, "first bump")
	mb.drain()
	bump(mb, "a1", 1, "c")
	assertDelay(t, mb, 100*time.Millisecond, "after one flush")
	var last time.Duration
	for range 10 {
		for n := range 40 {
			bump(mb, "a"+strconv.Itoa(n), 1, "c")
		}
		clock.add(mb.delay())
		mb.drain()
		last = mb.pace.window
	}
	if last != 400*time.Millisecond {
		t.Fatalf("burst window = %v, want 400ms", last)
	}
	clock.add(300 * time.Millisecond)
	bump(mb, "a1", 1, "c")
	assertDelay(t, mb, 100*time.Millisecond, "mid-window")
	mb.drain()
	clock.add(time.Second)
	bump(mb, "a1", 1, "c")
	assertDelay(t, mb, 0, "after quiet")
	mb.drain()
	if mb.pace.window != 100*time.Millisecond {
		t.Fatalf("window after quiet = %v, want 100ms", mb.pace.window)
	}
}

func TestPacerShrinksWhenFramesSlowDown(t *testing.T) {
	clock := &fakeClock{t: time.Unix(100, 0)}
	mb := newClockedMailbox(clock)
	mb.pace = pacer{min: 100 * time.Millisecond, max: 400 * time.Millisecond, window: 160 * time.Millisecond, last: clock.t}
	clock.add(350 * time.Millisecond)
	mb.Join(joined("a"))
	bump(mb, "a", 1, "c")
	mb.drain()
	if mb.pace.window != 100*time.Millisecond {
		t.Fatalf("slow bump window = %v, want 100ms", mb.pace.window)
	}
}

func TestSetStaleWindowBounds(t *testing.T) {
	m := NewManager()
	isl, ok := liveseam.IslandsOf(m)
	if !ok {
		t.Fatal("manager not registered with liveseam")
	}
	isl.SetStaleWindow(0, time.Second)
	if lo, hi := m.flushWindow(); lo != defaultFlushMin || hi != defaultFlushMax {
		t.Fatalf("zero min changed window to %v..%v", lo, hi)
	}
	isl.SetStaleWindow(50*time.Millisecond, 10*time.Millisecond)
	if lo, _ := m.flushWindow(); lo != defaultFlushMin {
		t.Fatal("inverted window accepted")
	}
	isl.SetStaleWindow(20*time.Millisecond, 80*time.Millisecond)
	mb, cancel, err := m.connect("s", "")
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	if mb.pace.min != 20*time.Millisecond || mb.pace.max != 80*time.Millisecond {
		t.Fatalf("new stream window %v..%v, want 20ms..80ms", mb.pace.min, mb.pace.max)
	}
}

func TestDefaultStaleWindow(t *testing.T) {
	if defaultFlushMin != 25*time.Millisecond || defaultFlushMax != 200*time.Millisecond {
		t.Fatalf("default window %v..%v, want 25ms..200ms", defaultFlushMin, defaultFlushMax)
	}
}

func TestMailboxExplicitCheckBesideAResetSpendsNoBudget(t *testing.T) {
	for name, asks := range map[string][]func(*mailbox){
		"recheck then reset": {
			func(mb *mailbox) { mb.Check(nil, liveseam.ThenRecheck) },
			func(mb *mailbox) { mb.Check(nil, liveseam.ThenReset) },
		},
		"reset then address": {
			func(mb *mailbox) { mb.Check(nil, liveseam.ThenReset) },
			func(mb *mailbox) { mb.Check([]string{"a"}, liveseam.ThenNothing) },
		},
	} {
		mb := newJoinedMailbox("a")
		for _, ask := range asks {
			ask(mb)
		}
		if c := mb.startCheck(); c == nil || c.tick || c.then != liveseam.ThenReset {
			t.Fatalf("%s: startCheck = %+v, want unbudgeted reset", name, c)
		}
	}
}

func TestMailboxCheckReleasesWhatItReviewed(t *testing.T) {
	mb := newJoinedMailbox("a")
	each := func(commit string) { mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: commit, Check: true}) }
	each("c1")
	if c := mb.startCheck(); c == nil || !c.addrs["a"] {
		t.Fatalf("startCheck = %+v, want check of a", c)
	}
	each("c2")
	mb.checked(true)
	assertDrainHas(t, mb, `"c1"`, `"c2"`, "")
	if c := mb.startCheck(); c == nil || !c.addrs["a"] {
		t.Fatalf("startCheck = %+v, want check of c2", c)
	}
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	mb.checked(true)
	assertDrain(t, mb, "")
	if runCheck(mb, true) == nil {
		t.Fatal("explicit check did not start")
	}
	assertDrainHas(t, mb, `"c2"`, "", "")
}

func assertTiers(t *testing.T, mb *mailbox, want ...tier) {
	t.Helper()
	items := mb.items["a"]
	if len(items) != len(want) {
		t.Fatalf("tiers len=%d, want %v", len(items), want)
	}
	for i, w := range want {
		if items[i].tier != w {
			t.Fatalf("tier[%d]=%v, want %v", i, items[i].tier, w)
		}
	}
}

func TestMailboxQueuesOneItemPerTier(t *testing.T) {
	mb := newJoinedMailbox("a")
	bump(mb, "a", 1, "c1", "t")
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c2", Tags: []string{"t"}, Check: true})
	mb.startCheck()
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c3", Tags: []string{"t"}, Check: true})
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c3", Prev: "1", Rev: "2", Patch: []byte(`{}`)})
	bump(mb, "a", 1, "c4", "u")
	assertTiers(t, mb, tierFree, tierReview, tierWait)
	mb.checked(true)
	assertTiers(t, mb, tierFree, tierWait)
	assertDrain(t, mb, `live {"b":[{"k":"a","x":["c1","c2"],"r":["t"]}]}`)
	runCheck(mb, true)
	assertDrainHas(t, mb, `"x":["c3","c4"],"r":["t","u"]`, "", "")
	if mb.liveBytes != 0 || mb.patches != 0 || len(mb.items) != 0 || len(mb.order) != 0 {
		t.Fatalf("after drain: bytes=%d patches=%d items=%d order=%v", mb.liveBytes, mb.patches, len(mb.items), mb.order)
	}
}

func TestMailboxResetKeepsARequestedRecheck(t *testing.T) {
	for name, order := range map[string][]liveseam.Then{
		"reset first":   {liveseam.ThenReset, liveseam.ThenRecheck},
		"recheck first": {liveseam.ThenRecheck, liveseam.ThenReset},
	} {
		t.Run(name, func(t *testing.T) {
			mb := newJoinedMailbox("a")
			for _, then := range order {
				mb.Check(nil, then)
			}
			if runCheck(mb, true) == nil {
				t.Fatal("no check started")
			}
			assertDrain(t, mb, `live {"r":1}|live {"recheck":1}`)
		})
	}
}

func TestMailboxPutOffResetHoldsOnlyPatches(t *testing.T) {
	mb := newJoinedMailbox("a")
	patch := func(commit string) {
		mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: commit, Prev: "1", Rev: "2", Patch: []byte(`{}`)})
	}
	mb.Check(nil, liveseam.ThenReset)
	if c := runCheck(mb, false); c == nil || !c.tick {
		t.Fatalf("startCheck = %+v, want budgeted", c)
	}
	assertDrain(t, mb, `live {"r":1}`)
	patch("p1")
	bump(mb, "a", 1, "c1", "secret")
	assertDrain(t, mb, `live {"b":[{"k":"a","x":["p1","c1"]}]}`)
	mb.retryBudget()
	if c := mb.startCheck(); c == nil || !c.tick || c.then == liveseam.ThenReset {
		t.Fatalf("retry startCheck = %+v, want budgeted without second reset", c)
	}
	patch("p2")
	bump(mb, "a", 1, "c2", "secret")
	mb.checked(false)
	assertDrain(t, mb, `live {"b":[{"k":"a","x":["p2","c2"]}]}|live {"stale":["a"]}`)
	mb.retryBudget()
	if runCheck(mb, true) == nil {
		t.Fatal("retried check did not start")
	}
	assertDrain(t, mb, `live {"fresh":1}`)
}

func TestMailboxUnansweredCheckHoldsWhatItReviewed(t *testing.T) {
	mb := newJoinedMailbox("a")
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c1", Prev: "1", Rev: "2", Patch: []byte(`{"secret":1}`), Check: true})
	if c := runCheck(mb, false); c == nil || c.tick {
		t.Fatalf("startCheck = %+v, want explicit", c)
	}
	assertDrain(t, mb, `live {"stale":["a"]}`)
	mb.retryCheck()
	if c := runCheck(mb, true); c == nil || c.tick {
		t.Fatalf("retry = %+v, want explicit outside budget", c)
	}
	assertDrainHas(t, mb, "secret", "", `live {"fresh":1}`)
}

func TestMailboxStaleAndFreshFrames(t *testing.T) {
	mb := newJoinedMailbox("a", "b")
	unanswered := func(addr string) {
		mb.Check([]string{addr}, liveseam.ThenNothing)
		runCheck(mb, false)
	}
	unanswered("a")
	assertDrain(t, mb, `live {"stale":["a"]}`)
	unanswered("a")
	assertDrain(t, mb, "")
	mb.retryCheck()
	if c := runCheck(mb, false); c == nil || c.all || !c.covers("a") || c.covers("b") {
		t.Fatalf("retry = %+v, want a alone", c)
	}
	assertDrain(t, mb, "")
	unanswered("b")
	assertDrain(t, mb, `live {"stale":["a","b"]}`)
	mb.retryCheck()
	runCheck(mb, true)
	assertDrain(t, mb, `live {"fresh":1}`)
	unanswered("a")
	mb.drain()
	mb.Clear([]string{"a"})
	assertDrain(t, mb, `live {"clear":["a"]}|live {"fresh":1}`)
}

func TestMailboxPutOffTickKeepsWhatAnUnansweredCheckHeld(t *testing.T) {
	mb := newJoinedMailbox("a")
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c1", Prev: "1", Rev: "2", Patch: []byte(`{"secret":1}`), Check: true})
	if c := mb.startCheck(); c == nil || c.tick {
		t.Fatalf("startCheck = %+v, want explicit", c)
	}
	mb.tickCheck()
	mb.checked(false)
	if c := runCheck(mb, false); c == nil || !c.tick {
		t.Fatalf("startCheck = %+v, want queued tick", c)
	}
	assertDrain(t, mb, `live {"stale":["a"]}`)
	mb.retryCheck()
	runCheck(mb, true)
	assertDrainHas(t, mb, "secret", "", `live {"fresh":1}`)
}

func TestMailboxFreshWaitsForTheRetry(t *testing.T) {
	mb := newJoinedMailbox("a", "b")
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	runCheck(mb, false)
	assertDrain(t, mb, `live {"stale":["a"]}`)
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	runCheck(mb, true)
	assertDrain(t, mb, "")
	mb.Check([]string{"b"}, liveseam.ThenNothing)
	mb.startCheck()
	mb.retryCheck()
	mb.checked(true)
	assertDrain(t, mb, "")
	if c := runCheck(mb, true); c == nil || !c.retry {
		t.Fatalf("startCheck = %+v, want retry", c)
	}
	assertDrain(t, mb, `live {"fresh":1}`)
}

func TestMailboxFreshWaitsForQueuedExplicitCheck(t *testing.T) {
	mb := newJoinedMailbox("a", "b")
	mb.Check(nil, liveseam.ThenNothing)
	runCheck(mb, false)
	mb.drain()
	mb.retryCheck()
	mb.startCheck()
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	secretPatch(mb, "c1")
	mb.checked(true)
	assertDrain(t, mb, "")
	if !mb.stale["a"] || mb.stale["b"] {
		t.Fatalf("stale = %v, want only a", mb.stale)
	}
	if c := runCheck(mb, true); c == nil || c.retry || c.tick {
		t.Fatalf("next check = %+v, want explicit", c)
	}
	assertDrainHas(t, mb, "secret", "", `live {"fresh":1}`)
}

func TestMailboxFreshDoesNotWaitForPeriodicBudget(t *testing.T) {
	mb := newJoinedMailbox("a")
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	runCheck(mb, false)
	mb.drain()
	mb.retryCheck()
	mb.startCheck()
	mb.tickCheck()
	mb.checked(true)
	assertDrain(t, mb, `live {"fresh":1}`)
	runCheck(mb, false)
	assertDrain(t, mb, "")
}

func TestMailboxStaleAddressSendsNoPatchData(t *testing.T) {
	mb := newJoinedMailbox("a")
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	runCheck(mb, false)
	mb.drain()
	secretPatch(mb, "c1")
	assertDrainHas(t, mb, `"q":1`, "secret", "")
	mb.retryCheck()
	runCheck(mb, true)
	mb.drain()
	secretPatch(mb, "c2")
	assertDrainHas(t, mb, "secret", "", "")
}

func TestMailboxUnansweredTickHoldsThroughItsExplicitCheck(t *testing.T) {
	mb := newJoinedMailbox("a")
	mb.tickCheck()
	if c := mb.startCheck(); c == nil || !c.tick {
		t.Fatalf("startCheck = %+v, want periodic", c)
	}
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	mb.checked(true)
	secretPatch(mb, "c1")
	if c := runCheck(mb, false); c == nil || c.tick || !c.covers("a") {
		t.Fatalf("startCheck = %+v, want explicit of a", c)
	}
	assertDrain(t, mb, `live {"stale":["a"]}`)
}

func TestMailboxPutOffTickHoldsAStaleAddressAfterTheRetryQueued(t *testing.T) {
	mb := newJoinedMailbox("a")
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c1", Prev: "1", Rev: "2", Patch: []byte(`{"secret":1}`), Check: true})
	mb.startCheck()
	mb.tickCheck()
	mb.checked(false)
	mb.drain()
	if c := mb.startCheck(); c == nil || !c.tick {
		t.Fatalf("startCheck = %+v, want queued periodic", c)
	}
	mb.retryCheck()
	mb.checked(false)
	assertDrainHas(t, mb, "", "secret", "")
	runCheck(mb, true)
	assertDrainHas(t, mb, "secret", "", `live {"fresh":1}`)
}

func deferBothChecks(t *testing.T, mb *mailbox, tickFirst bool) {
	t.Helper()
	for _, tick := range []bool{tickFirst, !tickFirst} {
		if tick {
			mb.tickCheck()
		} else {
			mb.Check([]string{"a"}, liveseam.ThenNothing)
		}
		if c := runCheck(mb, false); c == nil || c.tick != tick {
			t.Fatalf("tickFirst=%v: got %+v, want tick=%v", tickFirst, c, tick)
		}
	}
}

func TestMailboxRetryKeepsPeriodicWorkBudgeted(t *testing.T) {
	for _, tickFirst := range []bool{false, true} {
		mb := newJoinedMailbox("a", "b")
		deferBothChecks(t, mb, tickFirst)
		assertDrain(t, mb, `live {"stale":["a"]}`)
		mb.retryBudget()
		mb.retryCheck()
		if c := runCheck(mb, true); c == nil || c.tick || !c.covers("a") || c.covers("b") {
			t.Fatalf("tickFirst=%v: explicit retry %+v, want a alone", tickFirst, c)
		}
		assertDrain(t, mb, `live {"fresh":1}`)
		if c := runCheck(mb, true); c == nil || !c.tick || !c.periodic || !c.all {
			t.Fatalf("tickFirst=%v: periodic retry %+v, want budgeted all", tickFirst, c)
		}
	}
}

func TestMailboxUnansweredCheckSendsRecheckOnce(t *testing.T) {
	mb := newJoinedMailbox("a")
	mb.Check(nil, liveseam.ThenRecheck)
	mb.startCheck()
	secretPatch(mb, "c1")
	mb.checked(false)
	assertDrain(t, mb, `live {"recheck":1}|live {"stale":["a"]}`)
	mb.retryCheck()
	runCheck(mb, true)
	assertDrainHas(t, mb, "secret", "recheck", `live {"fresh":1}`)
}

func TestMailboxExplicitRetryPreservesResetGate(t *testing.T) {
	mb := newJoinedMailbox("a", "b")
	mb.Check(nil, liveseam.ThenReset)
	runCheck(mb, false)
	mb.drain()
	mb.Check([]string{"b"}, liveseam.ThenNothing)
	runCheck(mb, false)
	mb.drain()
	mb.retryCheck()
	if c := mb.startCheck(); c == nil || c.tick || c.covers("a") || !c.covers("b") {
		t.Fatalf("retry %+v, want explicit of b", c)
	}
	secretPatch(mb, "before")
	mb.checked(true)
	secretPatch(mb, "after")
	assertDrainHas(t, mb, `"q":1`, "secret", "")
	mb.retryBudget()
	if c := runCheck(mb, true); c == nil || !c.tick || !c.gated || !c.all {
		t.Fatalf("retry %+v, want budgeted reset retry", c)
	}
	secretPatch(mb, "released")
	assertDrainHas(t, mb, "secret", `"r":1`, "")
}

func assertRetryDelay(t *testing.T, mb *mailbox, want time.Duration) {
	t.Helper()
	if _, retry := mb.checked(false); retry == nil || retry.retryDelay(liveRecheckSoon) != want {
		t.Fatalf("retry %+v, want delay %v", retry, want)
	}
}

func TestMailboxEscalatedCheckBacksOff(t *testing.T) {
	mb := newJoinedMailbox("a", "b")
	mb.tickCheck()
	mb.startCheck()
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	mb.checked(true)
	for _, seconds := range []time.Duration{5, 10, 20, 40, 60, 60} {
		if c := mb.startCheck(); c == nil || c.tick || !c.covers("a") || c.covers("b") {
			t.Fatalf("escalated check %+v, want a alone", c)
		}
		assertRetryDelay(t, mb, seconds*time.Second)
		mb.tickCheck()
		mb.startCheck()
		assertRetryDelay(t, mb, liveRecheckSoon)
		mb.retryBudget()
		runCheck(mb, true)
		mb.retryCheck()
	}
	runCheck(mb, true)
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	mb.startCheck()
	assertRetryDelay(t, mb, liveRecheckSoon)
}

func TestMailboxPutOffPatchGoesAsAQuietBump(t *testing.T) {
	mb := newJoinedMailbox("a", "b")
	mb.Check(nil, liveseam.ThenReset)
	runCheck(mb, false)
	assertDrain(t, mb, `live {"r":1}`)
	secretPatch(mb, "p1")
	assertDrain(t, mb, `live {"b":[{"k":"a","x":"p1","r":[],"q":1}]}`)
	secretPatch(mb, "p2")
	bump(mb, "a", 1, "c2", "secret")
	assertDrain(t, mb, `live {"b":[{"k":"a","x":["p2","c2"]}]}`)
	mb.retryBudget()
	secretPatch(mb, "p3")
	if mb.startCheck() == nil {
		t.Fatal("retried check did not start")
	}
	secretPatch(mb, "p4")
	mb.checked(false)
	assertDrain(t, mb, `live {"b":[{"k":"a","x":["p3","p4"],"r":[],"q":1}]}|live {"stale":["a","b"]}`)
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	secretPatch(mb, "p5")
	assertDrain(t, mb, "")
	runCheck(mb, true)
	secretPatch(mb, "p6")
	assertDrain(t, mb, `live {"b":[{"k":"a","x":"p6","r":[],"q":1},{"k":"a","x":"p5","r":[],"pv":"1","v":"2","p":{"secret":1}}]}`)
	mb.retryBudget()
	runCheck(mb, true)
	secretPatch(mb, "p7")
	assertDrainHas(t, mb, `"p":{"secret":1}`, `"q"`, "")
}
