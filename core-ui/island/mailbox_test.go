package island

import (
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

// Island HTML goes at once; a live mark waits out the window after the
// first, and an island arriving while a mark waits takes the mark with it.
func TestMailboxIslandsGoAtOnceMarksArePaced(t *testing.T) {
	clock := &fakeClock{t: time.Unix(100, 0)}
	mb := newClockedMailbox(clock)
	mb.markStale([]int{1})
	if d := mb.delay(); d != 0 {
		t.Fatalf("the first mark waits %v, want immediate", d)
	}
	mb.drain()
	mb.markStale([]int{2})
	if d := mb.delay(); d != 100*time.Millisecond {
		t.Fatalf("a second mark waits %v, want the 100ms window", d)
	}
	mb.island("a", "x")
	if d := mb.delay(); d != 0 {
		t.Fatalf("island HTML waits %v behind a paced mark, want immediate", d)
	}
	if got := eventsOf(mb.drain()); len(got) != 2 || got[0] != `live {"s":[2]}` {
		t.Fatalf("drain = %v, want the mark and the island together", got)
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
// marks up to the maximum, and resets after an idle period.
func TestPacerAdaptiveWindow(t *testing.T) {
	clock := &fakeClock{t: time.Unix(100, 0)}
	mb := newClockedMailbox(clock)
	if d := mb.delay(); d != 0 {
		t.Fatalf("first mark waits %v, want immediate", d)
	}
	mb.markStale([]int{1})
	mb.drain()
	if d := mb.delay(); d != 100*time.Millisecond {
		t.Fatalf("after one flush the window is %v, want the 100ms minimum", d)
	}
	var last time.Duration
	for range 10 {
		clock.add(mb.delay())
		for n := range 40 {
			mb.markStale([]int{n})
		}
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
	mb.markStale([]int{1})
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
	mb.markStale([]int{1})
	mb.drain()
	if mb.pace.window != 100*time.Millisecond {
		t.Fatalf("a slow mark left the window at %v, want it halved to the minimum", mb.pace.window)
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
