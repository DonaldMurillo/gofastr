package island

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/liveseam"
)

func openStream(t *testing.T, url string) (*http.Response, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp, cancel
}

var frameIDs = regexp.MustCompile(`(?m)^id: (\d+)$`)

// fakeConn is a stream's memberships as a test hub holds them: it
// records each recheck and close, and a recheck blocks until the test
// lets it finish.
type fakeConn struct {
	mu       sync.Mutex
	mb       liveseam.Mailbox
	rechecks [][]string
	closed   int
	release  chan bool // nil: a recheck returns true at once
}

func (c *fakeConn) Recheck(_ context.Context, addrs []string, _ bool) bool {
	c.mu.Lock()
	c.rechecks = append(c.rechecks, addrs)
	release := c.release
	c.mu.Unlock()
	if release == nil {
		return true
	}
	return <-release
}

func (c *fakeConn) AdmittedAs(context.Context) bool { return true }

func (c *fakeConn) Close() {
	c.mu.Lock()
	c.closed++
	c.mu.Unlock()
}

func (c *fakeConn) state() (int, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.rechecks), c.closed
}

// installHooks makes every stream of m join "a" at generation 1 and
// answer a fixed ready frame; check refuses a query with bad=1.
func installHooks(t *testing.T, m *Manager, conn *fakeConn) *int {
	t.Helper()
	isl, ok := liveseam.IslandsOf(m)
	if !ok {
		t.Fatal("the island manager did not register with liveseam")
	}
	var admits int
	var mu sync.Mutex
	isl.SetLiveHooks(&liveseam.Hooks{
		Check: func(q url.Values) error {
			if q.Get("bad") != "" {
				return errors.New("bad live query")
			}
			return nil
		},
		Admit: func(_ context.Context, _ url.Values, mb liveseam.Mailbox) (liveseam.Conn, string) {
			mu.Lock()
			admits++
			mu.Unlock()
			mb.Join(map[string]uint64{"a": 1})
			conn.mu.Lock()
			conn.mb = mb
			conn.mu.Unlock()
			return conn, `{"ready":1,"denied":[],"skipped":[]}`
		},
	})
	return &admits
}

func (c *fakeConn) mailbox() liveseam.Mailbox {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mb
}

// The ready frame goes first with id 1, every later frame carries the
// next id, and the stream's end closes its memberships.
func TestStreamSendsReadyFirstAndClosesItsConn(t *testing.T) {
	mgr := NewManager()
	conn := &fakeConn{}
	installHooks(t, mgr, conn)
	server := httptest.NewServer(http.HandlerFunc(mgr.ServeSSE))
	defer server.Close()
	resp, cancel := openStream(t, server.URL+"?session=s1")
	defer resp.Body.Close()

	out, err := readSSE(t, resp.Body, func(s string) bool { return strings.Contains(s, `"ready":1`) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "id: 1\nevent: live\ndata: {\"ready\":1") {
		t.Fatalf("first frame is not the ready frame with id 1:\n%s", out)
	}
	conn.mailbox().Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c1"})
	mgr.PushUpdate(IslandUpdate{IslandID: "i", HTML: "<p>i</p>"}, "s1")
	out, err = readSSE(t, resp.Body, func(s string) bool { return strings.Contains(s, `"island":"i"`) })
	if err != nil {
		t.Fatal(err)
	}
	ids := frameIDs.FindAllStringSubmatch(out, -1)
	for i, m := range ids {
		if n, _ := strconv.Atoi(m[1]); n != i+2 {
			t.Fatalf("frame ids %v are not consecutive after the ready frame:\n%s", ids, out)
		}
	}
	if !strings.Contains(out, `data: {"b":[{"k":"a","x":"c1"}]}`) {
		t.Fatalf("bump frame missing:\n%s", out)
	}

	cancel()
	waitFor(t, 2*time.Second, "the stream to close its memberships", func() bool { _, closed := conn.state(); return closed == 1 })
}

// A malformed live query is refused with 400 before the stream takes a
// seat, and admission never runs.
func TestStreamRefusesAMalformedLiveQuery(t *testing.T) {
	mgr := NewManager()
	admits := installHooks(t, mgr, &fakeConn{})
	server := httptest.NewServer(http.HandlerFunc(mgr.ServeSSE))
	defer server.Close()
	resp, cancel := openStream(t, server.URL+"?session=s1&bad=1")
	defer cancel()
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
	if n := len(mgr.sessionMailboxes("s1")); n != 0 || *admits != 0 {
		t.Fatalf("a refused stream holds %d seats and ran admission %d times", n, *admits)
	}
}

// Without hooks there is no live frame, so a page that never uses live
// data sees the stream it always did.
func TestStreamWithoutHooksSendsNoLiveFrame(t *testing.T) {
	mgr := NewManager()
	server := httptest.NewServer(http.HandlerFunc(mgr.ServeSSE))
	defer server.Close()
	resp, cancel := openStream(t, server.URL+"?session=s1")
	defer cancel()
	defer resp.Body.Close()
	waitForStreams(t, mgr, "s1", 1)
	mgr.PushUpdate(IslandUpdate{IslandID: "a", HTML: "x"}, "s1")
	out, err := readSSE(t, resp.Body, func(s string) bool { return strings.Contains(s, "event: island") })
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "event: live") || !strings.Contains(out, "id: 1\nevent: island") {
		t.Fatalf("unexpected frames:\n%s", out)
	}
}

// A recheck runs off the writer: island frames keep flowing while it
// blocks, the bump it holds waits, and the bump goes out once it ends.
func TestStreamRecheckRunsOffTheWriter(t *testing.T) {
	mgr := NewManager()
	conn := &fakeConn{release: make(chan bool)}
	installHooks(t, mgr, conn)
	server := httptest.NewServer(http.HandlerFunc(mgr.ServeSSE))
	defer server.Close()
	resp, cancel := openStream(t, server.URL+"?session=s1")
	defer cancel()
	defer resp.Body.Close()
	if _, err := readSSE(t, resp.Body, func(s string) bool { return strings.Contains(s, `"ready":1`) }); err != nil {
		t.Fatal(err)
	}
	mb := conn.mailbox()
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c1", Check: true})
	waitFor(t, 2*time.Second, "the recheck to start", func() bool { n, _ := conn.state(); return n == 1 })

	mgr.PushUpdate(IslandUpdate{IslandID: "i", HTML: "x"}, "s1")
	out, err := readSSE(t, resp.Body, func(s string) bool { return strings.Contains(s, `"island":"i"`) })
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, `"c1"`) {
		t.Fatalf("the held bump went out before its recheck ended:\n%s", out)
	}
	conn.release <- true
	if _, err := readSSE(t, resp.Body, func(s string) bool { return strings.Contains(s, `"c1"`) }); err != nil {
		t.Fatalf("the held bump never went out after the recheck: %v", err)
	}
	conn.mu.Lock()
	got := conn.rechecks[0]
	conn.mu.Unlock()
	if len(got) != 1 || got[0] != "a" {
		t.Fatalf("recheck ran for %v, want [a]", got)
	}
}

func waitForStreams(t *testing.T, m *Manager, session string, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for len(m.sessionMailboxes(session)) != n {
		if time.Now().After(deadline) {
			t.Fatalf("session %s has %d streams, want %d", session, len(m.sessionMailboxes(session)), n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A slow reader never makes an island show older HTML than the newest
// push: the mailbox keeps the latest per island instead of dropping it.
func TestSlowStreamKeepsTheNewestIsland(t *testing.T) {
	m := NewManager()
	ch, cancel := m.Subscribe("s")
	defer cancel()
	for i := range 500 {
		m.PushUpdate(IslandUpdate{IslandID: "counter", HTML: strconv.Itoa(i)}, "s")
	}
	var last string
	deadline := time.After(2 * time.Second)
	for last != "499" {
		select {
		case u := <-ch:
			last = u.HTML
		case <-deadline:
			t.Fatalf("the newest island HTML never arrived; last %q", last)
		}
	}
	if m.DroppedUpdates() != 0 {
		t.Fatalf("DroppedUpdates = %d for updates to one island", m.DroppedUpdates())
	}
}

// An island push goes out at once even while a live bump waits out its
// window: it cancels the armed timer and takes the bump with it.
func TestIslandPushCutsThePacedBump(t *testing.T) {
	mgr := NewManager()
	conn := &fakeConn{}
	installHooks(t, mgr, conn)
	isl, _ := liveseam.IslandsOf(mgr)
	isl.SetStaleWindow(5*time.Second, 5*time.Second)
	server := httptest.NewServer(http.HandlerFunc(mgr.ServeSSE))
	defer server.Close()
	resp, cancel := openStream(t, server.URL+"?session=s1")
	defer cancel()
	defer resp.Body.Close()
	if _, err := readSSE(t, resp.Body, func(s string) bool { return strings.Contains(s, `"ready":1`) }); err != nil {
		t.Fatal(err)
	}
	mb := conn.mailbox()
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c1"})
	if _, err := readSSE(t, resp.Body, func(s string) bool { return strings.Contains(s, `"c1"`) }); err != nil {
		t.Fatal(err)
	}
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c2"}) // waits out the 5s window
	time.Sleep(50 * time.Millisecond)
	start := time.Now()
	mgr.PushUpdate(IslandUpdate{IslandID: "i", HTML: "x"}, "s1")
	out, err := readSSE(t, resp.Body, func(s string) bool { return strings.Contains(s, `"island":"i"`) })
	if err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("the island push waited %v behind the paced bump", took)
	}
	if !strings.Contains(out, `"c2"`) {
		t.Fatalf("the paced bump did not go out with the island:\n%s", out)
	}
}

// The channel adapter behind Subscribe stops its goroutine on cancel.
func TestSubscribeCancelLeaksNoGoroutine(t *testing.T) {
	m := NewManager()
	before := runtime.NumGoroutine()
	for range 50 {
		_, cancel := m.Subscribe("s")
		m.PushUpdate(IslandUpdate{IslandID: "a", HTML: "x"}, "s")
		cancel()
	}
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > before+2 {
		if time.Now().After(deadline) {
			t.Fatalf("goroutines grew from %d to %d after every subscription was cancelled", before, runtime.NumGoroutine())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// recheckConn is a Conn whose Recheck runs fn.
type recheckConn struct {
	fakeConn
	fn func(ctx context.Context) bool
}

func (c *recheckConn) Recheck(ctx context.Context, _ []string, _ bool) bool { return c.fn(ctx) }

// A check runs on a context the request's end does not cancel but a
// bound does, and a panicking check loses the stream instead of the
// process.
func TestRecheckIsBoundedAndRecovered(t *testing.T) {
	req, cancel := context.WithCancel(context.Background())
	cancel()
	bounded := &recheckConn{fn: func(ctx context.Context) bool {
		d, ok := ctx.Deadline()
		return ok && ctx.Err() == nil && time.Until(d) <= liveRecheckBound
	}}
	if runRecheck(req, bounded, nil, false) != checkDone {
		t.Fatal("the check ran without a live, bounded context")
	}
	panicky := &recheckConn{fn: func(context.Context) bool { panic("boom") }}
	if runRecheck(context.Background(), panicky, nil, false) != checkFailed {
		t.Fatal("a panicking check kept the stream")
	}
}
