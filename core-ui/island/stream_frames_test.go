package island

import (
	"context"
	"net/http"
	"net/http/httptest"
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

// Every frame on the stream carries an id one above the last, the first
// frame is the live hello naming the connection, and a stream that closes
// runs the close hook with the same Conn.
func TestStreamNumbersFramesAndSaysHello(t *testing.T) {
	mgr := NewManager()
	var mu sync.Mutex
	var opened, closed []liveseam.Conn
	setHooks(t, mgr, func(c liveseam.Conn) {
		mu.Lock()
		opened = append(opened, c)
		mu.Unlock()
	}, func(c liveseam.Conn) {
		mu.Lock()
		closed = append(closed, c)
		mu.Unlock()
	})
	server := httptest.NewServer(http.HandlerFunc(mgr.ServeSSE))
	defer server.Close()
	resp, cancel := openStream(t, server.URL+"?session=s1")
	defer resp.Body.Close()

	out, err := readSSE(t, resp.Body, func(s string) bool { return strings.Contains(s, `{"c":`) })
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(opened) != 1 {
		t.Fatalf("open hook ran %d times", len(opened))
	}
	conn := opened[0]
	mu.Unlock()
	if !strings.Contains(out, "id: 1\nevent: live\ndata: {\"c\":\""+conn.ID()+"\"}") {
		t.Fatalf("first frame is not the live hello with id 1:\n%s", out)
	}
	if len(conn.ID()) < 20 {
		t.Fatalf("conn id %q is too short to be unguessable", conn.ID())
	}

	conn.Stale(4)
	mgr.PushUpdate(IslandUpdate{IslandID: "a", HTML: "<p>a</p>"}, "s1")
	out, err = readSSE(t, resp.Body, func(s string) bool { return strings.Contains(s, `"island":"a"`) })
	if err != nil {
		t.Fatal(err)
	}
	ids := frameIDs.FindAllStringSubmatch(out, -1)
	for i, m := range ids {
		if n, _ := strconv.Atoi(m[1]); n != i+2 {
			t.Fatalf("frame ids %v are not consecutive after the hello:\n%s", ids, out)
		}
	}
	if !strings.Contains(out, `data: {"s":[4]}`) {
		t.Fatalf("stale frame missing:\n%s", out)
	}

	cancel()
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		n := len(closed)
		mu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("close hook never ran")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if closed[0] != conn {
		t.Fatal("close hook got a different Conn")
	}
}

// Without hooks there is no live hello, so a page that never uses live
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

func setHooks(t *testing.T, m *Manager, open, close func(liveseam.Conn)) {
	t.Helper()
	isl, ok := liveseam.IslandsOf(m)
	if !ok {
		t.Fatal("the island manager did not register with liveseam")
	}
	isl.SetConnHooks(open, close)
}

// An island push goes out at once even while a live mark waits out its
// window: it cancels the armed timer and takes the mark with it.
func TestIslandPushCutsThePacedMark(t *testing.T) {
	mgr := NewManager()
	var mu sync.Mutex
	var conn liveseam.Conn
	setHooks(t, mgr, func(c liveseam.Conn) { mu.Lock(); conn = c; mu.Unlock() }, nil)
	isl, _ := liveseam.IslandsOf(mgr)
	isl.SetStaleWindow(5*time.Second, 5*time.Second)
	server := httptest.NewServer(http.HandlerFunc(mgr.ServeSSE))
	defer server.Close()
	resp, cancel := openStream(t, server.URL+"?session=s1")
	defer cancel()
	defer resp.Body.Close()
	if _, err := readSSE(t, resp.Body, func(s string) bool { return strings.Contains(s, `{"c":`) }); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	c := conn
	mu.Unlock()
	c.Stale(1)
	if _, err := readSSE(t, resp.Body, func(s string) bool { return strings.Contains(s, `{"s":[1]}`) }); err != nil {
		t.Fatal(err)
	}
	c.Stale(2) // waits out the 5s window
	time.Sleep(50 * time.Millisecond)
	start := time.Now()
	mgr.PushUpdate(IslandUpdate{IslandID: "a", HTML: "x"}, "s1")
	out, err := readSSE(t, resp.Body, func(s string) bool { return strings.Contains(s, `"island":"a"`) })
	if err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("the island push waited %v behind the paced mark", took)
	}
	if !strings.Contains(out, `{"s":[2]}`) {
		t.Fatalf("the paced mark did not go out with the island:\n%s", out)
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
