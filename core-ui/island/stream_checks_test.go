package island

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/liveseam"
)

// checkRun is one Recheck a scriptedConn ran.
type checkRun struct {
	addrs []string
	tick  bool
	at    time.Time
}

// scriptedConn is a Conn whose Recheck takes delay, puts off the first
// putOff ticks as a spent join budget would, and records every run.
type scriptedConn struct {
	delay  time.Duration
	putOff atomic.Int32
	mu     sync.Mutex
	runs   []checkRun
}

func (c *scriptedConn) Recheck(_ context.Context, addrs []string, tick bool) bool {
	time.Sleep(c.delay)
	c.mu.Lock()
	c.runs = append(c.runs, checkRun{addrs, tick, time.Now()})
	c.mu.Unlock()
	return !tick || c.putOff.Add(-1) < 0
}

func (c *scriptedConn) Close() {}

func (c *scriptedConn) AdmittedAs(context.Context) bool { return true }

// fullRuns lists the runs that checked every address.
func (c *scriptedConn) fullRuns() []checkRun {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []checkRun
	for _, r := range c.runs {
		if r.addrs == nil {
			out = append(out, r)
		}
	}
	return out
}

// serveJoined opens a stream on m whose admission joins a at generation
// 1 and b at 2 on conn, and returns what it sends and its mailbox once
// the ready frame arrived.
func serveJoined(t *testing.T, m *Manager, conn liveseam.Conn) (*sseLog, liveseam.Mailbox) {
	t.Helper()
	isl, _ := liveseam.IslandsOf(m)
	mbs := make(chan liveseam.Mailbox, 1)
	isl.SetLiveHooks(&liveseam.Hooks{Admit: func(_ context.Context, _ url.Values, mb liveseam.Mailbox) (liveseam.Conn, string) {
		mb.Join(map[string]uint64{"a": 1, "b": 2})
		mbs <- mb
		return conn, `{"ready":1,"denied":[],"skipped":[]}`
	}})
	server := httptest.NewServer(http.HandlerFunc(m.ServeSSE))
	t.Cleanup(server.Close)
	resp, cancel := openStream(t, server.URL+"?session=s1")
	t.Cleanup(func() { _ = resp.Body.Close() })
	t.Cleanup(cancel)
	log := collectSSE(resp.Body)
	waitFor(t, 2*time.Second, "the ready frame", func() bool { return log.has(`"ready":1`) })
	return log, <-mbs
}

// sseLog is what a stream sent so far.
type sseLog struct {
	mu    sync.Mutex
	b     strings.Builder
	ended bool
}

func collectSSE(body io.Reader) *sseLog {
	l := &sseLog{}
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := body.Read(buf)
			l.mu.Lock()
			l.b.Write(buf[:n])
			l.ended = err != nil
			l.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return l
}

func (l *sseLog) has(s string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Contains(l.b.String(), s)
}

// produce bumps addr at gen every interval until stop closes, each bump
// held for a check as CheckEachChange holds it.
func produce(mb liveseam.Mailbox, addr string, gen uint64, every time.Duration, stop <-chan struct{}) {
	for i := 0; ; i++ {
		select {
		case <-stop:
			return
		case <-time.After(every):
		}
		mb.Bump(liveseam.Bump{Addr: addr, Gen: gen, Commit: "c" + strconv.Itoa(i), Tags: []string{"t"}, Check: true})
	}
}

// busy starts produce on b every 20ms for the rest of the test.
func busy(t *testing.T, mb liveseam.Mailbox) {
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	go produce(mb, "b", 2, 20*time.Millisecond, stop)
}

// A CheckEachChange address checked every few milliseconds does not push
// back the periodic check of every address: only that check's own end
// schedules the next one.
func TestPeriodicCheckRunsBesideABusyEachChangeAddress(t *testing.T) {
	m := NewManager()
	m.recheckEvery, m.recheckSoon = 300*time.Millisecond, 100*time.Millisecond
	conn := &scriptedConn{delay: 5 * time.Millisecond}
	_, mb := serveJoined(t, m, conn)
	busy(t, mb)
	waitFor(t, 3*time.Second, "two periodic checks of every address", func() bool { return len(conn.fullRuns()) >= 2 })
}

// A reset check the join budget put off runs again after the short wait,
// even while checks of a busy CheckEachChange address keep ending.
func TestDeferredResetRetriesBesideABusyEachChangeAddress(t *testing.T) {
	m := NewManager()
	m.recheckEvery, m.recheckSoon = time.Hour, 100*time.Millisecond
	conn := &scriptedConn{delay: 5 * time.Millisecond}
	conn.putOff.Store(1)
	log, mb := serveJoined(t, m, conn)
	mb.Check(nil, liveseam.ThenReset)
	waitFor(t, 2*time.Second, "the reset check", func() bool { return len(conn.fullRuns()) == 1 })
	busy(t, mb)
	waitFor(t, 3*time.Second, "the retry of the put-off check", func() bool { return len(conn.fullRuns()) >= 2 })
	if !log.has(`{"r":1}`) {
		t.Fatal("the put-off reset check sent no reset frame")
	}
	runs := conn.fullRuns()
	if len(runs) < 2 || !runs[0].tick {
		t.Fatalf("full checks %+v, want the put-off tick and its retry", runs)
	}
	if gap := runs[1].at.Sub(runs[0].at); gap < 80*time.Millisecond {
		t.Fatalf("the retry ran %v after the put-off check, want the short wait", gap)
	}
}

// A slow CheckEachChange join with the same record written faster than it
// runs still delivers: each check releases the bumps it reviewed, and
// bumps that came while it ran wait for the next.
func TestEachChangeBurstDeliversWhileItLasts(t *testing.T) {
	m := NewManager()
	conn := &scriptedConn{delay: 50 * time.Millisecond}
	log, mb := serveJoined(t, m, conn)
	var ended atomic.Bool
	stop := make(chan struct{})
	timer := time.AfterFunc(1500*time.Millisecond, func() { ended.Store(true); close(stop) })
	t.Cleanup(func() {
		if timer.Stop() {
			close(stop)
		}
	})
	go produce(mb, "a", 1, 10*time.Millisecond, stop)
	waitFor(t, 4*time.Second, "a delivery of a", func() bool { return log.has(`"k":"a"`) })
	if ended.Load() {
		t.Fatal("the first delivery of a came only after the writes stopped")
	}
}

// A check's success releases what it reviewed; a bump that came while it
// ran waits for the next check, and so does reviewed work an explicit
// check asked about after the review began.
func TestMailboxCheckReleasesWhatItReviewed(t *testing.T) {
	mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
	mb.Join(joined("a"))
	each := func(commit string) { mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: commit, Check: true}) }
	each("c1")
	if c := mb.startCheck(); c == nil || !c.addrs["a"] {
		t.Fatalf("startCheck = %+v, want a check of a", c)
	}
	each("c2")
	mb.checked(true)
	got := strings.Join(eventsOf(mb.drain()), "|")
	if !strings.Contains(got, `"c1"`) || strings.Contains(got, `"c2"`) {
		t.Fatalf("drain after the first check = %s, want c1 alone", got)
	}
	if c := mb.startCheck(); c == nil || !c.addrs["a"] {
		t.Fatalf("startCheck = %+v, want the check of c2", c)
	}
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	mb.checked(true)
	if got := mb.drain(); len(got) != 0 {
		t.Fatalf("drain = %v, want c2 held for the explicit check", eventsOf(got))
	}
	if mb.startCheck() == nil {
		t.Fatal("the explicit check did not start")
	}
	mb.checked(true)
	if got := strings.Join(eventsOf(mb.drain()), "|"); !strings.Contains(got, `"c2"`) {
		t.Fatalf("drain after the explicit check = %s, want c2", got)
	}
}

// panickyConn is a Conn whose identity check panics, as an app's user
// type might.
type panickyConn struct{ scriptedConn }

func (c *panickyConn) AdmittedAs(context.Context) bool { panic("GetID blew up") }

// A panicking identity check is a no, recovered on the stream's own
// goroutine rather than left to the HTTP server, and the stream closes
// before its frame goes out.
func TestIdentityCheckPanicClosesTheStream(t *testing.T) {
	if admittedAs(&panickyConn{}, context.Background()) {
		t.Fatal("a panicking identity check admitted the stream")
	}
	m := NewManager()
	log, mb := serveJoined(t, m, &panickyConn{})
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c1"})
	waitFor(t, 2*time.Second, "the stream to close", func() bool {
		log.mu.Lock()
		defer log.mu.Unlock()
		return log.ended
	})
	if log.has(`"c1"`) {
		t.Fatal("the bump went out although the identity check failed")
	}
}

// An address queues at most one item per tier, free then reviewed then
// waiting; a check's end merges what it reviewed into the free item, and
// draining everything leaves no bytes or patches counted.
func TestMailboxQueuesOneItemPerTier(t *testing.T) {
	mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
	mb.Join(joined("a"))
	tiers := func() []tier {
		var out []tier
		for _, it := range mb.items["a"] {
			out = append(out, it.tier)
		}
		return out
	}
	bump(mb, "a", 1, "c1", "t")
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c2", Tags: []string{"t"}, Check: true})
	mb.startCheck()
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c3", Tags: []string{"t"}, Check: true})
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c3", Prev: "1", Rev: "2", Patch: []byte(`{}`)})
	bump(mb, "a", 1, "c4", "u")
	if got := tiers(); len(got) != 3 || got[0] != tierFree || got[1] != tierReview || got[2] != tierWait {
		t.Fatalf("tiers %v, want free, review, wait", got)
	}
	mb.checked(true)
	if got := tiers(); len(got) != 2 || got[0] != tierFree || got[1] != tierWait {
		t.Fatalf("tiers after the check %v, want free, wait", got)
	}
	first := strings.Join(eventsOf(mb.drain()), "|")
	mb.startCheck()
	mb.checked(true)
	second := strings.Join(eventsOf(mb.drain()), "|")
	if first != `live {"b":[{"k":"a","x":["c1","c2"],"r":["t"]}]}` || !strings.Contains(second, `"x":["c3","c4"],"r":["t","u"]`) || !strings.Contains(second, `"pv":"1"`) {
		t.Fatalf("drains\n%s\n%s\nwant c1 and c2, then c3, c4 and the patch", first, second)
	}
	if mb.liveBytes != 0 || mb.patches != 0 || len(mb.items) != 0 || len(mb.order) != 0 {
		t.Fatalf("after draining the mailbox counts %d bytes, %d patches, %d addresses, order %v", mb.liveBytes, mb.patches, len(mb.items), mb.order)
	}
}

// A reset and a recheck asked before one check starts both owe their
// frame once it ends, in either order.
func TestMailboxResetKeepsARequestedRecheck(t *testing.T) {
	asks := map[string][]liveseam.Then{
		"reset first":   {liveseam.ThenReset, liveseam.ThenRecheck},
		"recheck first": {liveseam.ThenRecheck, liveseam.ThenReset},
	}
	for name, order := range asks {
		t.Run(name, func(t *testing.T) {
			mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
			mb.Join(joined("a"))
			for _, then := range order {
				mb.Check(nil, then)
			}
			if mb.startCheck() == nil {
				t.Fatal("no check started")
			}
			mb.checked(true)
			got := strings.Join(eventsOf(mb.drain()), "|")
			if got != `live {"r":1}|live {"recheck":1}` {
				t.Fatalf("drain = %s, want the reset and the recheck", got)
			}
		})
	}
}
