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

func eventsOf(frames []eventFrame) []string {
	out := make([]string, len(frames))
	for i, f := range frames {
		out[i] = f.event + " " + f.data
	}
	return out
}

func TestMailboxIslandKeepsLatestPerID(t *testing.T) {
	mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
	mb.island("a", "1")
	mb.island("b", "1")
	mb.island("a", "2")
	got := eventsOf(mb.drain())
	want := []string{"island " + islandJSON("a", "2"), "island " + islandJSON("b", "1")}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("drain = %v, want %v", got, want)
	}
	if len(mb.drain()) != 0 {
		t.Fatal("a second drain returned frames")
	}
}

// bump queues a plain bump of addr at gen for commit with tags; no tags
// is an unkeyed bump.
func bump(mb *mailbox, addr string, gen uint64, commit string, tags ...string) {
	mb.Bump(liveseam.Bump{Addr: addr, Gen: gen, Commit: commit, Tags: tags})
}

func joined(addrs ...string) map[string]uint64 {
	out := map[string]uint64{}
	for i, a := range addrs {
		out[a] = uint64(i + 1)
	}
	return out
}

// Bumps of one address merge: their commit ids and record tags union,
// and an unkeyed bump leaves the tags out.
func TestMailboxBumpsMergePerAddress(t *testing.T) {
	mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
	mb.Join(joined("a", "b"))
	bump(mb, "a", 1, "c1", "t1")
	bump(mb, "a", 1, "c2", "t2", "t1")
	mb.Bump(liveseam.Bump{Addr: "b", Gen: 2, Commit: "c3"})
	got := eventsOf(mb.drain())
	want := `live {"b":[{"k":"a","x":["c1","c2"],"r":["t1","t2"]},{"k":"b","x":"c3"}]}`
	if len(got) != 1 || got[0] != want {
		t.Fatalf("drain = %v, want [%s]", got, want)
	}
}

// Work for an address the stream does not hold, or at another
// generation, is dropped; so is work queued under a generation the
// stream has since moved past (a relabel between enqueue and drain).
func TestMailboxDropsStaleGenerations(t *testing.T) {
	mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
	mb.Join(map[string]uint64{"a": 1})
	bump(mb, "a", 2, "c1", "t")
	bump(mb, "z", 1, "c1", "t")
	if got := mb.drain(); len(got) != 0 {
		t.Fatalf("drain = %v, want nothing for a wrong generation or an unjoined address", eventsOf(got))
	}
	bump(mb, "a", 1, "c2", "t")
	mb.Join(map[string]uint64{"a": 3})
	if got := mb.drain(); len(got) != 0 {
		t.Fatalf("drain = %v, want the bump queued under generation 1 dropped after the move to 3", eventsOf(got))
	}
	bump(mb, "a", 3, "c3", "t")
	if got := eventsOf(mb.drain()); len(got) != 1 || !strings.Contains(got[0], `"c3"`) {
		t.Fatalf("drain = %v, want the bump at the current generation", got)
	}
}

// Past 8 commits an address's entry names none, and past 32 record tags
// it names no record: the page re-reads everything that follows it.
func TestMailboxCommitAndTagCaps(t *testing.T) {
	mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
	mb.Join(joined("a", "b"))
	for i := range maxCommitsPerKey + 1 {
		bump(mb, "a", 1, "c"+strconv.Itoa(i), "t")
	}
	tags := make([]string, maxTagsPerKey+1)
	for i := range tags {
		tags[i] = "t" + strconv.Itoa(i)
	}
	bump(mb, "b", 2, "c", tags...)
	got := eventsOf(mb.drain())
	want := `live {"b":[{"k":"a","r":["t"]},{"k":"b","x":"c"}]}`
	if len(got) != 1 || got[0] != want {
		t.Fatalf("drain = %v, want [%s]", got, want)
	}
}

// Past 256 addresses, 64 patches or 16 KiB of live work the mailbox owes
// one reset frame instead, never a silent gap, and takes no more work
// until it drains.
func TestMailboxOverflowResets(t *testing.T) {
	cases := map[string]func(mb *mailbox){
		"addresses": overflowAddresses,
		"patches":   overflowPatches,
		"bytes":     overflowBytes,
	}
	for name, fill := range cases {
		t.Run(name, func(t *testing.T) {
			mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
			fill(mb)
			bump(mb, "a", 1, "late")
			got := eventsOf(mb.drain())
			if len(got) != 1 || got[0] != `live {"r":1}` {
				t.Fatalf("drain = %v, want one reset frame", got)
			}
			if mb.liveBytes != 0 || mb.patches != 0 || len(mb.items) != 0 {
				t.Fatalf("after the reset the mailbox still counts %d bytes, %d patches, %d items", mb.liveBytes, mb.patches, len(mb.items))
			}
		})
	}
}

// overflowAddresses bumps one address past maxLiveAddrs.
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

// overflowPatches queues one patch past maxLivePatches on one address.
func overflowPatches(mb *mailbox) {
	mb.Join(map[string]uint64{"a": 1})
	for i := range maxLivePatches + 1 {
		mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c", Prev: strconv.Itoa(i), Rev: strconv.Itoa(i + 1), Patch: []byte(`{}`)})
	}
}

// overflowBytes queues patches that add up to twice maxLiveBytes.
func overflowBytes(mb *mailbox) {
	mb.Join(map[string]uint64{"a": 1})
	for range 8 {
		mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c", Prev: "1", Rev: "2", Patch: []byte(`"` + strings.Repeat("x", maxLiveBytes/4) + `"`)})
	}
}

// A value patch is its own entry: its commit, an empty tag list (it
// names no record), and the revisions it moves between.
func TestMailboxPatchEntry(t *testing.T) {
	mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
	mb.Join(map[string]uint64{"v/1": 1})
	mb.Bump(liveseam.Bump{Addr: "v/1", Gen: 1, Commit: "c1", Prev: "4", Rev: "5", Patch: []byte(`{"n":1}`)})
	got := eventsOf(mb.drain())
	want := `live {"b":[{"k":"v/1","x":"c1","r":[],"pv":"4","v":"5","p":{"n":1}}]}`
	if len(got) != 1 || got[0] != want {
		t.Fatalf("drain = %v, want [%s]", got, want)
	}
}

// A clear goes ahead of everything else, drops the address's queued work
// and makes the mailbox refuse later work for it.
func TestMailboxClearGoesFirstAndDropsWork(t *testing.T) {
	mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
	mb.Join(joined("a", "b"))
	bump(mb, "a", 1, "c1", "t")
	bump(mb, "b", 2, "c1", "t")
	mb.island("i", "x")
	mb.Clear([]string{"a"})
	bump(mb, "a", 1, "c2", "t")
	got := eventsOf(mb.drain())
	if len(got) != 3 || got[0] != `live {"clear":["a"]}` || !strings.HasPrefix(got[1], `live {"b":[{"k":"b"`) || strings.Contains(got[1], `"k":"a"`) {
		t.Fatalf("drain = %v, want the clear, then only b's bump, then the island", got)
	}
}

// A check holds the work of the addresses it covers until it ends, and
// the rest goes out meanwhile.
func TestMailboxCheckHoldsItsAddresses(t *testing.T) {
	mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
	mb.Join(joined("a", "b"))
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	bump(mb, "a", 1, "c1", "t")
	bump(mb, "b", 2, "c1", "t")
	c := mb.startCheck()
	if c == nil || c.all || !c.addrs["a"] || c.tick {
		t.Fatalf("startCheck = %+v, want a check of a", c)
	}
	if mb.startCheck() != nil {
		t.Fatal("a second check started while one runs")
	}
	got := eventsOf(mb.drain())
	if len(got) != 1 || strings.Contains(got[0], `"k":"a"`) {
		t.Fatalf("drain during the check = %v, want only b", got)
	}
	mb.checked(true)
	if got := eventsOf(mb.drain()); len(got) != 1 || !strings.Contains(got[0], `"k":"a"`) {
		t.Fatalf("drain after the check = %v, want a", got)
	}
}

// A check asked to end in a recheck or a reset owes that frame once it
// ends.
func TestMailboxCheckOwesItsFrame(t *testing.T) {
	for then, want := range map[liveseam.Then]string{liveseam.ThenRecheck: `live {"recheck":1}`, liveseam.ThenReset: `live {"r":1}`} {
		mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
		mb.Join(joined("a"))
		mb.Check(nil, then)
		if c := mb.startCheck(); c == nil || !c.all {
			t.Fatalf("startCheck = %+v, want a check of every address", c)
		}
		if got := mb.drain(); len(got) != 0 {
			t.Fatalf("drain before the check ended = %v", eventsOf(got))
		}
		mb.checked(true)
		if got := eventsOf(mb.drain()); len(got) != 1 || got[0] != want {
			t.Fatalf("drain = %v, want [%s]", got, want)
		}
	}
}

// A reset check spends the join budget like the periodic one; one the
// budget put off sends its reset frame at once, sends a value patch of
// its addresses as a quiet bump without the patch's data, and runs again
// when the recheck timer takes it back.
func TestMailboxDeferredResetWaitsForTheTimer(t *testing.T) {
	mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
	mb.Join(joined("a"))
	mb.Check(nil, liveseam.ThenReset)
	c := mb.startCheck()
	if c == nil || !c.tick {
		t.Fatalf("startCheck = %+v, want a budgeted check", c)
	}
	mb.checked(false)
	if got := eventsOf(mb.drain()); len(got) != 1 || got[0] != `live {"r":1}` {
		t.Fatalf("drain after a deferred reset check = %v, want the reset at once", got)
	}
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c1", Prev: "1", Rev: "2", Patch: []byte(`{}`)})
	if got := eventsOf(mb.drain()); len(got) != 1 || got[0] != `live {"b":[{"k":"a","x":"c1","r":[],"q":1}]}` {
		t.Fatalf("drain = %v, want the value patch as a quiet bump", got)
	}
	if mb.startCheck() != nil {
		t.Fatal("a deferred check started again before the timer")
	}
	mb.tickCheck()
	if c := mb.startCheck(); c == nil || !c.all || !c.tick {
		t.Fatalf("startCheck after the timer = %+v, want the budgeted check back", c)
	}
	mb.checked(true)
	if got := eventsOf(mb.drain()); len(got) != 0 {
		t.Fatalf("drain = %v, want no second reset", got)
	}
}

// Island HTML goes at once; a live bump waits out the window after the
// first, and an island arriving while a bump waits takes it along.
func TestMailboxIslandsGoAtOnceBumpsArePaced(t *testing.T) {
	clock := &fakeClock{t: time.Unix(100, 0)}
	mb := newClockedMailbox(clock)
	mb.Join(joined("a"))
	bump(mb, "a", 1, "c1")
	if d := mb.delay(); d != 0 {
		t.Fatalf("the first bump waits %v, want immediate", d)
	}
	mb.drain()
	bump(mb, "a", 1, "c2")
	if d := mb.delay(); d != 100*time.Millisecond {
		t.Fatalf("a second bump waits %v, want the 100ms window", d)
	}
	mb.island("i", "x")
	if d := mb.delay(); d != 0 {
		t.Fatalf("island HTML waits %v behind a paced bump, want immediate", d)
	}
	if got := eventsOf(mb.drain()); len(got) != 2 || !strings.Contains(got[0], `"c2"`) {
		t.Fatalf("drain = %v, want the bump and the island together", got)
	}
}

func TestMailboxIslandByteBudget(t *testing.T) {
	var dropped atomic.Int64
	mb := newMailbox(time.Now, 100*time.Millisecond, 400*time.Millisecond, &dropped)
	mb.island("a", strings.Repeat("x", maxPendingBytes-1))
	mb.island("b", "x")
	if dropped.Load() != 1 {
		t.Fatalf("DroppedUpdates = %d, want the island past the byte budget counted", dropped.Load())
	}
	if n := len(mb.drain()); n != 1 {
		t.Fatalf("drained %d frames, want 1", n)
	}
}

// The live window opens at once after quiet, grows during a burst of
// bumps up to the maximum, and resets after an idle period.
func TestPacerAdaptiveWindow(t *testing.T) {
	clock := &fakeClock{t: time.Unix(100, 0)}
	mb := newClockedMailbox(clock)
	gens := map[string]uint64{}
	for n := range 40 {
		gens["a"+strconv.Itoa(n)] = 1
	}
	mb.Join(gens)
	bump(mb, "a1", 1, "c")
	if d := mb.delay(); d != 0 {
		t.Fatalf("first bump waits %v, want immediate", d)
	}
	mb.drain()
	bump(mb, "a1", 1, "c")
	if d := mb.delay(); d != 100*time.Millisecond {
		t.Fatalf("after one flush the window is %v, want the 100ms minimum", d)
	}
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
		t.Fatalf("a sustained burst grew the window to %v, want the 400ms maximum", last)
	}
	clock.add(300 * time.Millisecond)
	bump(mb, "a1", 1, "c")
	if d := mb.delay(); d != 100*time.Millisecond {
		t.Fatalf("mid-window delay %v, want the rest of the 400ms window", d)
	}
	mb.drain()
	clock.add(time.Second)
	bump(mb, "a1", 1, "c")
	if d := mb.delay(); d != 0 {
		t.Fatalf("after quiet the delay is %v, want immediate", d)
	}
	mb.drain()
	if mb.pace.window != 100*time.Millisecond {
		t.Fatalf("after quiet the window is %v, want it reset to the minimum", mb.pace.window)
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
		t.Fatalf("a slow bump left the window at %v, want it halved to the minimum", mb.pace.window)
	}
}

func TestSetStaleWindowBounds(t *testing.T) {
	m := NewManager()
	isl, ok := liveseam.IslandsOf(m)
	if !ok {
		t.Fatal("the island manager did not register with liveseam")
	}
	isl.SetStaleWindow(0, time.Second)
	if lo, hi := m.flushWindow(); lo != defaultFlushMin || hi != defaultFlushMax {
		t.Fatalf("a zero minimum changed the window to %v..%v", lo, hi)
	}
	isl.SetStaleWindow(50*time.Millisecond, 10*time.Millisecond)
	if lo, _ := m.flushWindow(); lo != defaultFlushMin {
		t.Fatal("an inverted window was accepted")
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

// The default window is the one the reactive benchmark chose
// (live/live-window-is-25-to-200ms).
func TestDefaultStaleWindow(t *testing.T) {
	if defaultFlushMin != 25*time.Millisecond || defaultFlushMax != 200*time.Millisecond {
		t.Fatalf("default window %v to %v, want 25ms to 200ms", defaultFlushMin, defaultFlushMax)
	}
}
