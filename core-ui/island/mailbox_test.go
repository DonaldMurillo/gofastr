package island

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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

func TestMailboxStaleIsASetUnion(t *testing.T) {
	mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
	mb.markStale([]int{7, 3})
	mb.markStale([]int{3, 0})
	got := eventsOf(mb.drain())
	if len(got) != 1 || got[0] != `live {"s":[0,3,7]}` {
		t.Fatalf("drain = %v", got)
	}
}

func TestMailboxStaleOverflowCollapsesToResync(t *testing.T) {
	mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
	for i := range maxStaleSubs + 1 {
		mb.markStale([]int{i})
	}
	got := eventsOf(mb.drain())
	if len(got) != 1 || got[0] != `live {"r":1}` {
		t.Fatalf("drain = %v, want one resync frame", got)
	}
	mb.markResync()
	mb.markStale([]int{4})
	if got := eventsOf(mb.drain()); len(got) != 1 || got[0] != `live {"r":1}` {
		t.Fatalf("a resync pending absorbs later stale numbers, got %v", got)
	}
}

func TestMailboxOrderedOverflowSendsResyncNeverASilentGap(t *testing.T) {
	var dropped atomic.Int64
	mb := newMailbox((&fakeClock{t: time.Unix(0, 0)}).now, 100*time.Millisecond, 400*time.Millisecond, &dropped)
	for i := range maxOrdered {
		mb.putOrdered("chat", fmt.Sprint(i))
	}
	frames := mb.drain()
	if len(frames) != maxOrdered || frames[0].data != "0" || frames[maxOrdered-1].data != fmt.Sprint(maxOrdered-1) {
		t.Fatalf("ordered frames lost their order or count: %v", eventsOf(frames))
	}
	for i := range maxOrdered + 1 {
		mb.putOrdered("chat", fmt.Sprint(i))
	}
	got := eventsOf(mb.drain())
	if len(got) != 1 || got[0] != `live {"r":1}` {
		t.Fatalf("overflow = %v, want the ordered frames replaced by one resync", got)
	}
	if dropped.Load() != 1 {
		t.Fatalf("DroppedUpdates = %d, want 1", dropped.Load())
	}
}

func TestMailboxEphemeralLatestPerKeyExpiresAndGoesFirst(t *testing.T) {
	clock := &fakeClock{t: time.Unix(0, 0)}
	mb := newClockedMailbox(clock)
	mb.putEphemeral("cursor:u1", "cursor", "a")
	mb.putEphemeral("cursor:u1", "cursor", "b")
	if got := eventsOf(mb.drain()); len(got) != 1 || got[0] != "cursor b" {
		t.Fatalf("drain = %v, want only the latest frame per key", got)
	}

	mb.putEphemeral("cursor:u1", "cursor", "old")
	clock.add(ephemeralTTL)
	if got := mb.drain(); len(got) != 0 {
		t.Fatalf("an ephemeral frame older than its TTL was sent: %v", eventsOf(got))
	}

	for i := range maxEphemeral + 1 {
		mb.putEphemeral(fmt.Sprint("k", i), "cursor", "x")
	}
	frames := mb.drain()
	if len(frames) != maxEphemeral {
		t.Fatalf("held %d ephemeral frames, want the bound %d", len(frames), maxEphemeral)
	}

	big := strings.Repeat("x", maxPendingBytes/2)
	mb.putEphemeral("e1", "cursor", big)
	mb.island("i", big)
	mb.island("j", strings.Repeat("y", maxPendingBytes/4))
	got := eventsOf(mb.drain())
	for _, g := range got {
		if strings.HasPrefix(g, "cursor ") {
			t.Fatalf("an ephemeral frame survived byte pressure while island HTML was kept: %d frames", len(got))
		}
	}
	if len(got) != 2 {
		t.Fatalf("drain kept %d frames, want both islands", len(got))
	}
}

func TestMailboxIslandByteBudget(t *testing.T) {
	var dropped atomic.Int64
	mb := newMailbox(time.Now, 100*time.Millisecond, 400*time.Millisecond, &dropped)
	mb.island("a", strings.Repeat("x", maxPendingBytes))
	mb.island("b", "x")
	if dropped.Load() != 1 {
		t.Fatalf("DroppedUpdates = %d, want the island past the byte budget counted", dropped.Load())
	}
	if n := len(mb.drain()); n != 1 {
		t.Fatalf("drained %d frames, want 1", n)
	}
}

// The window opens at once after quiet, grows during a burst up to the
// maximum, and resets after an idle period.
func TestPacerAdaptiveWindow(t *testing.T) {
	clock := &fakeClock{t: time.Unix(100, 0)}
	mb := newClockedMailbox(clock)
	if d := mb.delay(); d != 0 {
		t.Fatalf("first frame waits %v, want immediate", d)
	}
	mb.island("a", "x")
	mb.drain()
	if d := mb.delay(); d != 100*time.Millisecond {
		t.Fatalf("after one flush the window is %v, want the 100ms minimum", d)
	}
	var last time.Duration
	for range 10 {
		clock.add(mb.delay())
		mb.island("a", "x")
		mb.island("b", strings.Repeat("y", 64<<10))
		mb.drain()
		last = mb.pace.window
	}
	if last != 400*time.Millisecond {
		t.Fatalf("a sustained burst grew the window to %v, want the 400ms maximum", last)
	}
	clock.add(300 * time.Millisecond)
	if d := mb.delay(); d != 100*time.Millisecond {
		t.Fatalf("mid-window delay %v, want the rest of the 400ms window", d)
	}
	clock.add(time.Second)
	if d := mb.delay(); d != 0 {
		t.Fatalf("after quiet the delay is %v, want immediate", d)
	}
	mb.island("a", "x")
	mb.drain()
	if mb.pace.window != 100*time.Millisecond {
		t.Fatalf("after quiet the window is %v, want it reset to the minimum", mb.pace.window)
	}

	mb.flush()
	clock.add(10 * time.Millisecond)
	if d := mb.delay(); d != 0 {
		t.Fatalf("an explicit flush waits %v, want immediate", d)
	}
}

func TestPacerShrinksWhenFramesSlowDown(t *testing.T) {
	clock := &fakeClock{t: time.Unix(100, 0)}
	mb := newClockedMailbox(clock)
	mb.pace = pacer{min: 100 * time.Millisecond, max: 400 * time.Millisecond, window: 160 * time.Millisecond, last: clock.t}
	clock.add(350 * time.Millisecond)
	mb.island("a", "x")
	mb.drain()
	if mb.pace.window != 100*time.Millisecond {
		t.Fatalf("a slow frame left the window at %v, want it halved to the minimum", mb.pace.window)
	}
}

func TestSetFlushWindowBounds(t *testing.T) {
	m := NewManager()
	m.SetFlushWindow(0, time.Second)
	if lo, hi := m.flushWindow(); lo != defaultFlushMin || hi != defaultFlushMax {
		t.Fatalf("a zero minimum changed the window to %v..%v", lo, hi)
	}
	m.SetFlushWindow(50*time.Millisecond, 10*time.Millisecond)
	if lo, _ := m.flushWindow(); lo != defaultFlushMin {
		t.Fatal("an inverted window was accepted")
	}
	m.SetFlushWindow(20*time.Millisecond, 80*time.Millisecond)
	mb, cancel, err := m.connect("s", "")
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	if mb.pace.min != 20*time.Millisecond || mb.pace.max != 80*time.Millisecond {
		t.Fatalf("new stream window %v..%v, want 20ms..80ms", mb.pace.min, mb.pace.max)
	}
}

func TestPushRefusesReservedEvents(t *testing.T) {
	m := NewManager()
	for _, name := range []string{"", "island", "live"} {
		if err := m.PushOrdered("s", name, "x"); err != ErrReservedEvent {
			t.Errorf("PushOrdered(%q) = %v, want ErrReservedEvent", name, err)
		}
		if err := m.PushEphemeral("s", "k", name, "x"); err != ErrReservedEvent {
			t.Errorf("PushEphemeral(%q) = %v, want ErrReservedEvent", name, err)
		}
	}
}
