package stream

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/internal/scrubtest"
	"github.com/DonaldMurillo/gofastr/internal/sseframe"
)

// Compile-time API compatibility pins for Hub and WebSocketConn.
var (
	_ func() *Hub                                                                = NewHub
	_ func(*Hub)                                                                 = (*Hub).Run
	_ func(*Hub, *WebSocketConn)                                                 = (*Hub).Register
	_ func(*Hub, *WebSocketConn)                                                 = (*Hub).Unregister
	_ func(*Hub, []byte) error                                                   = (*Hub).Broadcast
	_ func(*Hub, []byte) error                                                   = (*Hub).BroadcastWait
	_ func(*Hub, []byte)                                                         = (*Hub).BroadcastBinary
	_ func(*Hub, []byte)                                                         = (*Hub).BroadcastBinaryWait
	_ func(*Hub)                                                                 = (*Hub).Stop
	_ func(*Hub) int                                                             = (*Hub).Count
	_ func(http.ResponseWriter, *http.Request, WSConfig) (*WebSocketConn, error) = Upgrade
	_ func(*http.Request, func(*http.Request) bool) error                        = CheckUpgradeRequest
	_ func(*WebSocketConn, []byte) error                                         = (*WebSocketConn).Write
	_ func(*WebSocketConn, string) error                                         = (*WebSocketConn).WriteString
	_ func(*WebSocketConn, []byte) error                                         = (*WebSocketConn).WriteBinary
	_ func(*WebSocketConn) ([]byte, error)                                       = (*WebSocketConn).Read
	_ func(*WebSocketConn) error                                                 = (*WebSocketConn).Close
	_ func(*WebSocketConn, func())                                               = (*WebSocketConn).OnClose
	_ func(*WebSocketConn) <-chan struct{}                                       = (*WebSocketConn).Closed
	_                                                                            = WSConfig{
		ReadLimit: 0, SendBuffer: 0, WriteTimeout: 0, CheckOrigin: func(*http.Request) bool { return true },
		ReadIdleTimeout: 0, PongTimeout: 0, CloseTimeout: 0, Subprotocols: nil, OnClose: func() {},
	}
	_ = io.ReadWriteCloser(&nopConn{r: bytes.NewReader(nil), w: &bytes.Buffer{}})
)

func TestHubAndWebSocketAPIPinned(t *testing.T) {
	if NewHub() == nil {
		t.Fatal("NewHub returned nil")
	}
}

func newTestConn() *WebSocketConn {
	return &WebSocketConn{
		conn:       &nopConn{r: bytes.NewReader(nil), w: &bytes.Buffer{}},
		sendBuffer: make(chan wsMessage, 8),
		closed:     make(chan struct{}),
		config:     WSConfig{ReadLimit: 1 << 20},
	}
}

func goroutineGrowth(base, limit int) int {
	deadline := time.Now().Add(time.Second)
	for {
		if grew := runtime.NumGoroutine() - base; grew <= limit || time.Now().After(deadline) {
			return grew
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func isClosed(c *WebSocketConn) bool { return connIsClosed(c) }

func connIsClosed(c *WebSocketConn) bool {
	select {
	case <-c.Closed():
		return true
	default:
		return false
	}
}

func upgradeOnce(t *testing.T, cfg WSConfig) *WebSocketConn {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	type result struct {
		conn *WebSocketConn
		err  error
	}
	res := make(chan result, 1)
	go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := Upgrade(w, r, cfg)
		res <- result{conn, err}
	}))
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	req := "GET /ws HTTP/1.1\r\nHost: " + ln.Addr().String() +
		"\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n"
	if _, err := c.Write([]byte(req)); err != nil {
		t.Fatal(err)
	}
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 1024)
	n, _ := c.Read(buf)
	if !strings.Contains(string(buf[:n]), "101 Switching Protocols") {
		t.Fatalf("expected 101, got: %s", buf[:n])
	}
	select {
	case r := <-res:
		if r.err != nil {
			t.Fatalf("Upgrade: %v", r.err)
		}
		t.Cleanup(func() { _ = r.conn.Close() })
		return r.conn
	case <-time.After(2 * time.Second):
		t.Fatal("server never completed upgrade")
		return nil
	}
}

func TestUpgradeConnectionIDDistinct(t *testing.T) {
	ids := make(map[string]int)
	for range 4 {
		id := upgradeOnce(t, WSConfig{CheckOrigin: func(*http.Request) bool { return true }}).ConnectionID()
		if id == "" {
			t.Fatal("empty connection id")
		}
		ids[id]++
	}
	if len(ids) != 4 {
		t.Fatalf("4 upgrades produced %d distinct ids: %v", len(ids), ids)
	}
}

func TestUpgradeConnectionIDFromConfig(t *testing.T) {
	conn := upgradeOnce(t, WSConfig{CheckOrigin: func(*http.Request) bool { return true }, ConnectionID: "sess-abc-gen1"})
	if got := conn.ConnectionID(); got != "sess-abc-gen1" {
		t.Fatalf("ConnectionID = %q, want sess-abc-gen1", got)
	}
}

func TestWSCloseHookRedPanicScrubbed(t *testing.T) {
	sink := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, sink)
	conn := upgradeOnce(t, WSConfig{CloseTimeout: 100 * time.Millisecond})
	conn.OnClose(func() { panic("boom \x1b]0;pwned \u202e and \u009bCSI") })
	_ = conn.Close()
	var got string
	waitUntil(t, func() bool { got = sink.Get("panic"); return got != "" })
	for _, bad := range []string{"\x1b", "\u202e", "\u009b"} {
		if strings.Contains(got, bad) {
			t.Errorf("unscrubbed %q in panic attr %q", bad, got)
		}
	}
	if !strings.Contains(got, "boom") || !strings.Contains(got, "pwned") {
		t.Errorf("visible panic text lost: %q", got)
	}
}

func checkConnSetWatchers(t *testing.T, register, unregister func(*WebSocketConn), count func() int, stop func()) {
	t.Helper()
	defer stop()
	const n = 200
	conns := make([]*WebSocketConn, n)
	for i := range conns {
		conns[i] = newChannelConn(4)
	}
	runtime.GC()
	base := runtime.NumGoroutine()
	for _, conn := range conns {
		register(conn)
	}
	if got := count(); got != n {
		t.Fatalf("Count = %d, want %d", got, n)
	}
	for _, conn := range conns {
		unregister(conn)
	}
	if got := count(); got != 0 {
		t.Fatalf("Count = %d, want 0", got)
	}
	if grew := goroutineGrowth(base, 20); grew > 20 {
		t.Fatalf("left %d goroutines behind", grew)
	}
}

func TestConnSetUnregisterEndsEachWatcher(t *testing.T) {
	for name, site := range map[string]func() (func(*WebSocketConn), func(*WebSocketConn), func() int, func()){
		"Hub": func() (func(*WebSocketConn), func(*WebSocketConn), func() int, func()) {
			h := NewHub()
			go h.Run()
			return h.Register, h.Unregister, h.Count, h.Stop
		},
		"StateChannel": func() (func(*WebSocketConn), func(*WebSocketConn), func() int, func()) {
			c := NewStateChannel[string, bannerState, bannerEvent](newBannerSource())
			go c.Run()
			return func(conn *WebSocketConn) { c.Connect("admin", conn) }, c.Unregister, c.Count, c.Stop
		},
	} {
		t.Run(name, func(t *testing.T) {
			register, unregister, count, stop := site()
			checkConnSetWatchers(t, register, unregister, count, stop)
		})
	}
}

func TestHubRegisterAndBroadcast(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := NewHub()
		go hub.Run()
		defer hub.Stop()
		conn1, conn2 := newTestConn(), newTestConn()
		go conn1.writePump()
		go conn2.writePump()
		hub.Register(conn1)
		hub.Register(conn2)
		synctest.Wait()
		if got := hub.Count(); got != 2 {
			t.Fatalf("Count = %d, want 2", got)
		}
		hub.BroadcastWait([]byte("hello"))
		synctest.Wait()
		conn1.Close()
		conn2.Close()
	})
}

func TestHubUnregister(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := NewHub()
		go hub.Run()
		defer hub.Stop()
		conn := newTestConn()
		go conn.writePump()
		hub.Register(conn)
		synctest.Wait()
		if hub.Count() != 1 {
			t.Fatalf("Count = %d, want 1", hub.Count())
		}
		hub.Unregister(conn)
		synctest.Wait()
		if hub.Count() != 0 {
			t.Fatalf("Count = %d, want 0", hub.Count())
		}
		conn.Close()
	})
}

func TestHubStopClosesConnections(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := NewHub()
		go hub.Run()
		conn := newTestConn()
		go conn.writePump()
		hub.Register(conn)
		synctest.Wait()
		hub.Stop()
		synctest.Wait()
		if !connIsClosed(conn) {
			t.Fatal("expected connection closed after hub stop")
		}
		time.Sleep(2 * time.Second)
	})
}

func TestHubAutoUnregisterOnClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := NewHub()
		go hub.Run()
		defer hub.Stop()
		conn := newTestConn()
		go conn.writePump()
		hub.Register(conn)
		synctest.Wait()
		conn.Close()
		synctest.Wait()
		if hub.Count() != 0 {
			t.Fatalf("Count = %d, want 0", hub.Count())
		}
	})
}

func TestHubBroadcastNonBlocking(t *testing.T) {
	hub := NewHub()
	go hub.Run()
	defer hub.Stop()
	hub.Broadcast([]byte("msg"))
}

func TestHubRegisterAfterStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := NewHub()
		go hub.Run()
		hub.Stop()
		synctest.Wait()
		hub.Register(newTestConn())
		if hub.Count() != 0 {
			t.Fatalf("Count = %d, want 0", hub.Count())
		}
	})
}

func TestHubDoubleStop(t *testing.T) {
	hub := NewHub()
	go hub.Run()
	hub.Stop()
	hub.Stop()
}

func TestHubBroadcastAfterStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := NewHub()
		go hub.Run()
		hub.Stop()
		synctest.Wait()
		hub.Broadcast([]byte("msg"))
		hub.BroadcastWait([]byte("msg"))
	})
}

func TestHubBroadcastDropsOnFullBuffer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := NewHub()
		go hub.Run()
		defer hub.Stop()
		conn := &WebSocketConn{
			conn:       &nopConn{r: bytes.NewReader(nil), w: &bytes.Buffer{}},
			sendBuffer: make(chan wsMessage, 1), closed: make(chan struct{}),
		}
		hub.Register(conn)
		synctest.Wait()
		for range 5 {
			hub.Broadcast([]byte("msg"))
		}
		conn.Close()
	})
}

func TestHubConcurrentOperations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := NewHub()
		go hub.Run()
		var ops atomic.Int32
		done := make(chan struct{})
		for range 10 {
			go func() {
				conn := newTestConn()
				go conn.writePump()
				hub.Register(conn)
				hub.Broadcast([]byte("msg"))
				if ops.Add(1) == 10 {
					close(done)
				}
			}()
		}
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("timeout waiting for concurrent ops")
		}
		hub.Stop()
		time.Sleep(2 * time.Second)
	})
}

type blockingClose struct{ closed, release chan struct{} }

func (b *blockingClose) Read([]byte) (int, error)    { return 0, io.EOF }
func (b *blockingClose) Write(p []byte) (int, error) { return len(p), nil }
func (b *blockingClose) Close() error {
	<-b.release
	close(b.closed)
	return nil
}

func TestHubStopFastWithSlowClose(t *testing.T) {
	hub := NewHub()
	go hub.Run()
	release := make(chan struct{})
	defer close(release)
	hub.Register(&WebSocketConn{
		conn:       &blockingClose{closed: make(chan struct{}), release: release},
		sendBuffer: make(chan wsMessage, 1), closed: make(chan struct{}),
	})
	for range 99 {
		conn := newTestConn()
		go conn.writePump()
		hub.Register(conn)
	}
	waitUntil(t, func() bool { return hub.Count() >= 100 })
	stopDone := make(chan struct{})
	go func() { hub.Stop(); close(stopDone) }()
	select {
	case <-stopDone:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("hub.Stop blocked on slow conn close")
	}
}

func TestHubRegisterRaceWithStop(t *testing.T) {
	for trial := range 20 {
		hub := NewHub()
		go hub.Run()
		var wg sync.WaitGroup
		wg.Go(func() {
			conn := newTestConn()
			go conn.writePump()
			hub.Register(conn)
		})
		hub.Stop()
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(500 * time.Millisecond):
			t.Fatalf("trial %d: Register deadlocked vs Stop", trial)
		}
	}
}

func TestHubAllUnregisterOnMassClose(t *testing.T) {
	hub := NewHub()
	go hub.Run()
	defer hub.Stop()
	const N = 10
	conns := make([]*WebSocketConn, N)
	for i := range N {
		c := newTestConn()
		go c.writePump()
		hub.Register(c)
		conns[i] = c
	}
	waitUntil(t, func() bool { return hub.Count() >= N })
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
				hub.Broadcast([]byte("x"))
			}
		}
	}()
	var wg sync.WaitGroup
	for _, c := range conns {
		wg.Go(func() { c.Close() })
	}
	wg.Wait()
	close(stop)
	waitUntil(t, func() bool { return hub.Count() == 0 })
}

func TestHubUnregisterStopsCloseWatcher(t *testing.T) {
	hub := NewHub()
	go hub.Run()
	defer hub.Stop()
	conn := newTestConn()
	runtime.GC()
	base := runtime.NumGoroutine()
	for range 500 {
		hub.Register(conn)
		hub.Register(conn)
		hub.Unregister(conn)
	}
	if grew := goroutineGrowth(base, 20); grew > 20 {
		t.Fatalf("500 cycles left %d goroutines", grew)
	}
	hub.Register(conn)
	go conn.Close()
	waitUntil(t, func() bool { return hub.Count() == 0 })
}

type hubAction int

const (
	actRegister hubAction = iota
	actUnregister
	actCloseConn
	actBroadcast
	actStop
)

type hubModel struct {
	conns      []*WebSocketConn
	registered map[int]bool
	closed     map[int]bool
	stopped    bool
}

func newHubModel(n int) *hubModel {
	conns := make([]*WebSocketConn, n)
	for i := range n {
		buf := 4
		if i == 0 {
			buf = 1
		}
		conns[i] = newChannelConn(buf)
	}
	return &hubModel{conns: conns, registered: map[int]bool{}, closed: map[int]bool{}}
}

func (m *hubModel) step(t *testing.T, h *Hub, act hubAction, idx int) {
	t.Helper()
	switch act {
	case actRegister:
		h.Register(m.conns[idx])
		if !m.stopped && !m.closed[idx] {
			m.registered[idx] = true
		}
	case actUnregister:
		h.Unregister(m.conns[idx])
		delete(m.registered, idx)
	case actCloseConn:
		_ = m.conns[idx].Close()
		m.closed[idx] = true
		delete(m.registered, idx)
	case actBroadcast:
		if err := h.Broadcast([]byte("msg")); err != nil {
			t.Fatalf("Broadcast failed: %v", err)
		}
	case actStop:
		h.Stop()
		if !m.stopped {
			m.stopped = true
			for id := range m.registered {
				m.closed[id] = true
			}
			clear(m.registered)
		}
		synctest.Wait()
		time.Sleep(2 * time.Second)
	}
	synctest.Wait()
	m.assertInvariants(t, h)
}

func (m *hubModel) assertInvariants(t *testing.T, h *Hub) {
	t.Helper()
	if got := h.Count(); got != len(m.registered) {
		t.Fatalf("Count() = %d, model = %d (stopped=%v)", got, len(m.registered), m.stopped)
	}
	h.conns.mu.RLock()
	connsNil, connCount, watchCount := h.conns.conns == nil, len(h.conns.conns), len(h.conns.watched)
	hasConn, hasWatch := make([]bool, len(m.conns)), make([]bool, len(m.conns))
	for i, c := range m.conns {
		_, hasConn[i] = h.conns.conns[c]
		_, hasWatch[i] = h.conns.watched[c]
	}
	h.conns.mu.RUnlock()
	if m.stopped && !connsNil {
		t.Fatal("after Stop, connSet.conns must be nil")
	}
	if !m.stopped && (connCount != len(m.registered) || watchCount != len(m.registered)) {
		t.Fatalf("conns=%d watched=%d model=%d", connCount, watchCount, len(m.registered))
	}
	for i, c := range m.conns {
		if hasConn[i] != m.registered[i] || (!m.stopped && hasWatch[i] != m.registered[i]) || connIsClosed(c) != m.closed[i] {
			t.Fatalf("conn[%d] mismatch: reg=%v/%v watch=%v closed=%v/%v", i, hasConn[i], m.registered[i], hasWatch[i], connIsClosed(c), m.closed[i])
		}
	}
}

func checkHubStopWithoutRun(t *testing.T) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		h := NewHub()
		before := newChannelConn(2)
		h.Register(before)
		h.Stop()
		synctest.Wait()
		time.Sleep(2 * time.Second)
		if h.Count() != 0 || !connIsClosed(before) {
			t.Fatalf("Stop without Run: count=%d closed=%v", h.Count(), connIsClosed(before))
		}
		after := newChannelConn(2)
		h.Register(after)
		if h.Count() != 0 || h.Broadcast([]byte("after-stop")) != nil || len(h.broadcast) != 0 || len(after.sendBuffer) != 0 {
			t.Fatal("post-stop operations were not no-ops")
		}
	})
}

func checkHubNonBlockingQueueAndSlowConn(t *testing.T) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		h := NewHub()
		done := make(chan struct{})
		go func() {
			for range 80 {
				_ = h.Broadcast([]byte("overflow"))
			}
			close(done)
		}()
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("Broadcast blocked when hub queue full")
		}
		go h.Run()
		defer func() { h.Stop(); synctest.Wait(); time.Sleep(2 * time.Second) }()
		synctest.Wait()
		slow, fast := newChannelConn(1), newChannelConn(16)
		slow.sendBuffer <- wsMessage{opcode: wsopcodeText, data: []byte("full")}
		h.Register(slow)
		h.Register(fast)
		synctest.Wait()
		for range 5 {
			if err := h.Broadcast([]byte("live")); err != nil {
				t.Fatal(err)
			}
		}
		synctest.Wait()
		if len(fast.sendBuffer) != 5 || string((<-slow.sendBuffer).data) != "full" {
			t.Fatalf("fast=%d", len(fast.sendBuffer))
		}
	})
}

func checkConnSetWatcherExitsWithoutStop(t *testing.T) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		cs := newConnSet[struct{}](make(chan struct{}))
		rng := rand.New(rand.NewPCG(20261219, 9))
		conns := make([]*WebSocketConn, 6)
		for i := range conns {
			conns[i] = newChannelConn(2)
		}
		for range 40 {
			c := conns[rng.IntN(len(conns))]
			if rng.IntN(2) == 0 {
				cs.put(c, struct{}{}, false)
			} else {
				cs.remove(c)
			}
		}
		for _, c := range conns {
			cs.remove(c)
		}
		synctest.Wait()
		if cs.count() != 0 {
			t.Fatalf("count=%d, want 0", cs.count())
		}
	})
}

func runHubConcurrentBurst(t *testing.T) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		h := NewHub()
		go h.Run()
		conns := make([]*WebSocketConn, 6)
		for i := range conns {
			conns[i] = newChannelConn(1)
		}
		var wg sync.WaitGroup
		for i, c := range conns {
			wg.Go(func() {
				h.Register(c)
				_ = h.Broadcast([]byte("race"))
				if i%2 == 0 {
					h.Unregister(c)
				}
			})
		}
		wg.Go(h.Stop)
		wg.Wait()
		synctest.Wait()
		time.Sleep(2 * time.Second)
		h.conns.mu.RLock()
		connsNil := h.conns.conns == nil
		h.conns.mu.RUnlock()
		if h.Count() != 0 || !connsNil {
			t.Fatalf("dirty stop: count=%d connsNil=%v", h.Count(), connsNil)
		}
	})
}

func runHubModelTrace(t *testing.T, seed uint64) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
		h := NewHub()
		go h.Run()
		m := newHubModel(5)
		for range 25 {
			r := rng.IntN(100)
			switch {
			case r < 30:
				m.step(t, h, actRegister, rng.IntN(len(m.conns)))
			case r < 50:
				m.step(t, h, actUnregister, rng.IntN(len(m.conns)))
			case r < 68:
				m.step(t, h, actCloseConn, rng.IntN(len(m.conns)))
			case r < 90:
				m.step(t, h, actBroadcast, 0)
			default:
				m.step(t, h, actStop, 0)
			}
		}
		m.step(t, h, actStop, 0)
	})
}

func TestModelHubConnSetLifecycle(t *testing.T) {
	checkHubStopWithoutRun(t)
	checkHubNonBlockingQueueAndSlowConn(t)
	checkConnSetWatcherExitsWithoutStop(t)
	for range 24 {
		runHubConcurrentBurst(t)
	}
	for seed := uint64(1); seed <= 120; seed++ {
		runHubModelTrace(t, seed)
	}
}

type gatedSource struct {
	*bannerSource
	gate chan struct{}
}

func (g *gatedSource) SnapshotFor(role string) (bannerState, uint64) {
	if role == "gated" {
		<-g.gate
	}
	return g.bannerSource.SnapshotFor(role)
}

func wedgeChannel(t *testing.T, closeOnOverflow bool, n int) (*StateChannel[string, bannerState, bannerEvent], *WebSocketConn, *WebSocketConn, func()) {
	src := &gatedSource{bannerSource: newBannerSource(), gate: make(chan struct{})}
	c := NewStateChannel[string, bannerState, bannerEvent](src)
	c.CloseOnOverflow(closeOnOverflow)
	go c.Run()
	t.Cleanup(func() { c.Stop(); time.Sleep(2 * time.Second) })
	healthy := newChannelConn(2 * losslessQueueDepth)
	c.Connect("admin", healthy)
	recvEnvelope(t, healthy)
	gated := newChannelConn(2 * losslessQueueDepth)
	go c.Connect("gated", gated)
	synctest.Wait()
	for range n {
		c.Publish("banner", bannerEvent{Action: "tick"})
	}
	return c, healthy, gated, func() { close(src.gate); synctest.Wait() }
}

func TestQueueOverflowClosesListeners(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, healthy, gated, release := wedgeChannel(t, true, losslessQueueDepth+10)
		release()
		if !connIsClosed(healthy) || !connIsClosed(gated) {
			t.Fatalf("healthy closed=%v gated closed=%v, want both", connIsClosed(healthy), connIsClosed(gated))
		}
	})
}

func TestLosslessQueueHoldsBurst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, healthy, gated, release := wedgeChannel(t, true, losslessQueueDepth-1)
		release()
		if connIsClosed(healthy) || connIsClosed(gated) || len(healthy.sendBuffer) != losslessQueueDepth-1 {
			t.Fatalf("closed=%v/%v queued=%d", connIsClosed(healthy), connIsClosed(gated), len(healthy.sendBuffer))
		}
	})
}

func TestLossyQueueStillDrops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, healthy, gated, release := wedgeChannel(t, false, lossyQueueDepth+10)
		release()
		if connIsClosed(healthy) || connIsClosed(gated) || len(healthy.sendBuffer) != lossyQueueDepth {
			t.Fatalf("closed=%v/%v queued=%d", connIsClosed(healthy), connIsClosed(gated), len(healthy.sendBuffer))
		}
	})
}

type scRedEvent struct {
	Action string `json:"action"`
}

type scRedSource struct {
	panicFilter string
	panicSnap   bool
}

func (s *scRedSource) SnapshotFor(string) (string, uint64) {
	if s.panicSnap {
		panic("scRedSource: SnapshotFor boom")
	}
	return "steady", 1
}

func (s *scRedSource) FilterEvent(_ string, ev scRedEvent) (any, bool) {
	if s.panicFilter != "" && ev.Action == s.panicFilter {
		panic("scRedSource: FilterEvent boom")
	}
	return ev, true
}

func scRedGuarded(t *testing.T, seam string, call func()) (panicked any) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			panicked = r
			t.Errorf("%s panicked on callback (%v)", seam, r)
		}
	}()
	call()
	return nil
}

func TestStateChannelRedPanicNet(t *testing.T) {
	t.Run("FilterEvent panic does not escape runEvent", func(t *testing.T) {
		c := NewStateChannel[string, string, scRedEvent](&scRedSource{panicFilter: "boom"})
		conn := newChannelConn(4)
		c.conns.put(conn, "admin", true)
		t.Cleanup(func() { go conn.Close() })
		scRedGuarded(t, "runEvent", func() {
			c.runEvent(stateJob[string, string, scRedEvent]{typ: "boom", event: scRedEvent{Action: "boom"}})
		})
	})
	t.Run("SnapshotFor panic does not escape runSnapshot", func(t *testing.T) {
		c := NewStateChannel[string, string, scRedEvent](&scRedSource{panicSnap: true})
		conn := newChannelConn(4)
		t.Cleanup(func() { go conn.Close() })
		scRedGuarded(t, "runSnapshot", func() {
			c.runSnapshot(stateJob[string, string, scRedEvent]{kind: stateJobSnapshot, conn: conn, role: "admin", done: make(chan struct{})})
		})
	})
	t.Run("channel still serves after a callback panic", func(t *testing.T) {
		c := NewStateChannel[string, string, scRedEvent](&scRedSource{panicFilter: "boom"})
		conn := newChannelConn(4)
		c.conns.put(conn, "admin", true)
		go c.Run()
		t.Cleanup(c.Stop)
		if scRedGuarded(t, "runEvent", func() {
			c.runEvent(stateJob[string, string, scRedEvent]{typ: "boom", event: scRedEvent{Action: "boom"}})
		}) == nil {
			c.Publish("healthy", scRedEvent{Action: "healthy"})
			select {
			case msg := <-conn.sendBuffer:
				var env SequencedEnvelope[json.RawMessage]
				if err := json.Unmarshal(msg.data, &env); err != nil || env.Type != "healthy" {
					t.Fatalf("decode=%v type=%q", err, env.Type)
				}
			case <-time.After(2 * time.Second):
				t.Error("channel stopped serving after recovered panic")
			}
		}
	})
}

var sweepHostileFrames = []struct{ id, name, data string }{
	{"", "", ""},
	{"7", "tick", "hello"},
	{"1\r\nevent: forged", "ok\ndata: pwned", "a\r\nb\n\nevent: forged\x00c"},
	{"\x00", "x\x00y", "\n\n"},
	{"\r", "name", "line1\nline2\r\nline3"},
}

func TestSweepSSEEncodersAgree(t *testing.T) {
	for _, c := range sweepHostileFrames {
		want := Encode(Event{Type: Custom, Name: c.name, ID: c.id, Data: c.data})
		rec := httptest.NewRecorder()
		if err := (handler.SSE{Event: c.name, Data: c.data, ID: c.id}).WriteBody(rec); err != nil {
			t.Fatal(err)
		}
		if rec.Body.String() != want {
			t.Errorf("handler.SSE mismatch for %+v", c)
		}
		rec = httptest.NewRecorder()
		w := NewSSEWriter(rec)
		w.SetID(c.id)
		if sseframe.Field(c.name) == "" {
			want = Encode(Event{Type: Message, ID: c.id, Data: c.data})
			if err := w.WriteData(c.data); err != nil {
				t.Fatal(err)
			}
		} else if err := w.WriteEvent(c.name, c.data); err != nil {
			t.Fatal(err)
		}
		if rec.Body.String() != want {
			t.Errorf("SSEWriter mismatch for %+v", c)
		}
	}
}

func TestSweepBlockModeSendIsBounded(t *testing.T) {
	b := NewSSEBroker(SSEBrokerConfig{AllowClientSlowMode: true, BlockTimeout: 30 * time.Millisecond})
	stuck := &subscriber{ch: make(chan sseEvent, 1), done: make(chan struct{}), slowMode: sseSlowBlock}
	stuck.ch <- sseEvent{Name: "full"}
	b.mu.Lock()
	b.subscribers["stuck"] = stuck
	b.mu.Unlock()
	returned := make(chan struct{})
	go func() { b.Publish("e", "d"); close(returned) }()
	select {
	case <-returned:
	case <-time.After(2 * time.Second):
		t.Fatal("Publish blocked past BlockTimeout")
	}
}

type sweepSeat struct{ done chan struct{} }

func (s *sweepSeat) SeatDone() chan struct{} { return s.done }

func TestSweepAdmitSeatPolicies(t *testing.T) {
	if got := SeatCap(0); got != 16 {
		t.Fatalf("SeatCap(0) = %d, want 16", got)
	}
	newSeat := func(string) *sweepSeat { return &sweepSeat{done: make(chan struct{})} }
	order := map[string][]*sweepSeat{}
	first, _ := AdmitSeat(order, "p", 2, SeatOverflowRefuse, newSeat)
	AdmitSeat(order, "p", 2, SeatOverflowRefuse, newSeat)
	if _, ok := AdmitSeat(order, "p", 2, SeatOverflowRefuse, newSeat); ok {
		t.Fatal("Refuse admitted past cap")
	}
	if _, ok := AdmitSeat(order, "q", 2, SeatOverflowRefuse, newSeat); !ok {
		t.Fatal("other principal refused")
	}
	third, ok := AdmitSeat(order, "p", 2, SeatOverflowEvictOldest, newSeat)
	if !ok || len(order["p"]) != 2 || order["p"][1] != third {
		t.Fatalf("EvictOldest order: %v", order["p"])
	}
	select {
	case <-first.done:
	default:
		t.Fatal("evicted done not closed")
	}
	for _, s := range order["p"] {
		if s == first {
			t.Fatal("evicted still in FIFO")
		}
	}
	SpliceSeat(order, "q", order["q"][0])
	if _, present := order["q"]; present {
		t.Fatal("SpliceSeat left empty FIFO")
	}
	unlimited := map[string][]*sweepSeat{}
	for range 40 {
		if _, ok := AdmitSeat(unlimited, "p", -1, SeatOverflowRefuse, newSeat); !ok {
			t.Fatal("negative cap refused")
		}
	}
}

func TestSweepEvictOldestSeatsTheNewStream(t *testing.T) {
	b := NewSSEBroker(SSEBrokerConfig{
		MaxSeatsPerPrincipal: 1, SeatOverflow: SeatOverflowEvictOldest,
		Principal: func(*http.Request) string { return "user-1" },
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	open := func(id string) chan struct{} {
		done := make(chan struct{})
		go func() {
			b.Subscribe(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/events?subscriber_id="+id, nil).WithContext(ctx))
			close(done)
		}()
		return done
	}
	firstDone := open("a")
	waitForSubscribers(t, b, 1)
	open("b")
	select {
	case <-firstDone:
	case <-time.After(2 * time.Second):
		t.Fatal("EvictOldest did not end oldest")
	}
	waitUntil(t, func() bool {
		b.mu.RLock()
		defer b.mu.RUnlock()
		_, seated := b.subscribers["b"]
		return seated && len(b.subscribers) == 1
	})
}

func TestSweepOwnFanoutEchoIsDropped(t *testing.T) {
	b := NewSSEBroker(SSEBrokerConfig{Topic: "echo", Fanout: fanout.NewInProcess()})
	defer b.Close()
	sub := &subscriber{ch: make(chan sseEvent, 8), done: make(chan struct{})}
	b.mu.Lock()
	b.subscribers["x"] = sub
	b.mu.Unlock()
	b.Publish("e", "once")
	time.Sleep(200 * time.Millisecond)
	if got := len(sub.ch); got != 1 {
		t.Fatalf("got %d deliveries, want 1", got)
	}
}

func TestSweepUpgradeSettlesDefaults(t *testing.T) {
	cfg := upgradeOnce(t, WSConfig{}).config
	want := WSConfig{
		ReadLimit: 1 << 20, SendBuffer: 32, WriteTimeout: 10 * time.Second,
		ReadIdleTimeout: 60 * time.Second, PongTimeout: 10 * time.Second,
		CloseTimeout: time.Second, MaxControlFramesPerSecond: 32,
	}
	got := WSConfig{
		ReadLimit: cfg.ReadLimit, SendBuffer: cfg.SendBuffer, WriteTimeout: cfg.WriteTimeout,
		ReadIdleTimeout: cfg.ReadIdleTimeout, PongTimeout: cfg.PongTimeout,
		CloseTimeout: cfg.CloseTimeout, MaxControlFramesPerSecond: cfg.MaxControlFramesPerSecond,
	}
	if !reflect.DeepEqual(got, want) || !cfg.requireMask {
		t.Fatalf("got %+v (requireMask %v), want %+v", got, cfg.requireMask, want)
	}
}

func TestSweepOversizeControlFrameFailsWith1002(t *testing.T) {
	var frame bytes.Buffer
	frame.WriteByte(0x80 | wsopcodePing)
	frame.WriteByte(126)
	frame.Write([]byte{0x00, 0x7E})
	frame.Write(make([]byte, 126))
	conn := &WebSocketConn{
		conn:       &nopConn{r: bytes.NewReader(frame.Bytes()), w: io.Discard},
		sendBuffer: make(chan wsMessage, 8), closed: make(chan struct{}),
		config: WSConfig{ReadLimit: 1 << 20},
	}
	if _, err := conn.readFrame(); err == nil {
		t.Fatal("126-byte Ping read without error")
	}
	if own := conn.ownClosePayload.Load(); own == nil || !bytes.Equal(*own, []byte{0x03, 0xEA}) {
		t.Fatalf("close payload %v, want 1002", own)
	}
}

func TestSweepPushOnlyConnSurvivesAStall(t *testing.T) {
	conn, cli := newReadPumpConn(t, WSConfig{
		ReadLimit: 1 << 20, ReadIdleTimeout: 40 * time.Millisecond, PongTimeout: 40 * time.Millisecond,
		WriteTimeout: time.Second, CloseTimeout: 100 * time.Millisecond, requireMask: true,
	})
	defer cli.Close()
	sendDataFrames(t, cli, 12)
	var answered int32
	stop := make(chan struct{})
	defer close(stop)
	go pongAnsweringPeer(cli, &answered, stop)
	time.Sleep(500 * time.Millisecond)
	if connIsClosed(conn) {
		t.Fatal("push-only conn with live peer closed after buffer filled")
	}
	conn.Close()
}

func TestSweepHubNeverWaitsOnAFullConnection(t *testing.T) {
	stopped := NewHub()
	for range 200 {
		if err := stopped.Broadcast([]byte("x")); err != nil {
			t.Fatal(err)
		}
	}
	hub := NewHub()
	go hub.Run()
	defer hub.Stop()
	full := newTestConn()
	full.sendBuffer = make(chan wsMessage, 1)
	hub.Register(full)
	for range 3 {
		_ = hub.BroadcastWait([]byte("x"))
	}
	time.Sleep(100 * time.Millisecond)
	fresh := newTestConn()
	hub.Register(fresh)
	deadline := time.After(2 * time.Second)
	for {
		_ = hub.Broadcast([]byte("y"))
		select {
		case <-fresh.sendBuffer:
			return
		case <-deadline:
			t.Fatal("full conn held hub broadcast loop")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestWriteEventEmptyNameKeepsEventLine(t *testing.T) {
	for _, name := range []string{"", "\r", "\nevent: forged"} {
		rec := httptest.NewRecorder()
		if err := NewSSEWriter(rec).WriteEvent(name, "x"); err != nil || rec.Body.String() != "event: \ndata: x\n\n" {
			t.Errorf("WriteEvent(%q) = %q %v", name, rec.Body.String(), err)
		}
		if got := Encode(Event{Type: Custom, Name: name, Data: "x"}); got != "data: x\n\n" {
			t.Errorf("Encode(%q) = %q", name, got)
		}
		rec = httptest.NewRecorder()
		if err := (handler.SSE{Event: name, Data: "x"}).WriteBody(rec); err != nil || rec.Body.String() != "data: x\n\n" {
			t.Errorf("handler.SSE(%q) = %q %v", name, rec.Body.String(), err)
		}
	}
}
