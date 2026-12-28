package stream

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"strconv"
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

type closedSSEWriter struct{ header http.Header }

func (w *closedSSEWriter) Header() http.Header       { return w.header }
func (w *closedSSEWriter) WriteHeader(int)           {}
func (w *closedSSEWriter) Write([]byte) (int, error) { return 0, http.ErrHandlerTimeout }
func (w *closedSSEWriter) Flush()                    {}

type syncRecorder struct {
	mu  sync.Mutex
	rr  *httptest.ResponseRecorder
	buf strings.Builder
}

func (s *syncRecorder) Header() http.Header { return s.rr.Header() }
func (s *syncRecorder) WriteHeader(c int)   { s.rr.WriteHeader(c) }
func (s *syncRecorder) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.buf.Write(p)
	return len(p), nil
}
func (s *syncRecorder) Flush() {}
func (s *syncRecorder) snapshot() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

type gatedSSEWriter struct {
	h       http.Header
	mu      sync.Mutex
	buf     bytes.Buffer
	gate    chan struct{}
	entered chan struct{}
	once    sync.Once
}

func (g *gatedSSEWriter) Header() http.Header { return g.h }
func (g *gatedSSEWriter) WriteHeader(int)     {}
func (g *gatedSSEWriter) Flush()              {}
func (g *gatedSSEWriter) Write(p []byte) (int, error) {
	g.once.Do(func() { close(g.entered) })
	<-g.gate
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.buf.Write(p)
}
func (g *gatedSSEWriter) body() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.buf.String()
}

func waitForSubscribers(t *testing.T, b *SSEBroker, want int) {
	t.Helper()
	for range 200 {
		if b.SubscriberCount() >= want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d subscribers (have %d)", want, b.SubscriberCount())
}

func waitUntil(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("condition never held within timeout")
}

func blockedFor(sub *subscriber, d time.Duration) bool {
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		if len(sub.ch) < cap(sub.ch) {
			return false
		}
		time.Sleep(5 * time.Millisecond)
	}
	return true
}

func TestBrokerReleasesSubscriberOnOpeningFlushFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := NewSSEBroker(SSEBrokerConfig{HeartbeatInterval: -1})
		defer b.Close()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		rec := &chunkResponse{ResponseRecorder: httptest.NewRecorder(), flushErr: io.ErrClosedPipe}
		go b.Subscribe(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil))
		synctest.Wait()
		if n := b.SubscriberCount(); n != 0 {
			t.Fatalf("%d subscriptions remained after opening flush failed", n)
		}
	})
}

func TestSSEBrokerDefaultBuffer(t *testing.T) {
	if b := NewSSEBroker(SSEBrokerConfig{Topic: "test"}); b.defaultBuf != 64 {
		t.Errorf("defaultBuf = %d, want 64", b.defaultBuf)
	}
}

func TestSSEBrokerCustomBuffer(t *testing.T) {
	if b := NewSSEBroker(SSEBrokerConfig{Topic: "test", DefaultBuf: 128, MaxBuf: 512}); b.defaultBuf != 128 {
		t.Errorf("defaultBuf = %d, want 128", b.defaultBuf)
	}
}

func TestSSEBrokerPublishDeliversToSubscriber(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		broker := NewSSEBroker(SSEBrokerConfig{Topic: "test", DefaultBuf: 16})
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			broker.Subscribe(httptest.NewRecorder(), httptest.NewRequest("GET", "/events", nil).WithContext(ctx))
		}()
		synctest.Wait()
		broker.Publish("message", "hello")
		synctest.Wait()
		if broker.SubscriberCount() != 1 {
			t.Errorf("SubscriberCount = %d, want 1", broker.SubscriberCount())
		}
		cancel()
		<-done
	})
}

func TestSSEBrokerBufferParamFromQuery(t *testing.T) {
	for name, set := range map[string]func(*http.Request){
		"query":  func(r *http.Request) { r.URL.RawQuery = "buffer=256&subscriber_id=sub" },
		"header": func(r *http.Request) { r.URL.RawQuery = "subscriber_id=sub"; r.Header.Set("X-SSE-Buffer", "256") },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				broker := NewSSEBroker(SSEBrokerConfig{Topic: "test"})
				ctx, cancel := context.WithCancel(context.Background())
				r := httptest.NewRequest("GET", "/events", nil).WithContext(ctx)
				set(r)
				done := make(chan struct{})
				go func() { broker.Subscribe(httptest.NewRecorder(), r); close(done) }()
				synctest.Wait()
				broker.mu.RLock()
				sub := broker.subscribers["sub"]
				broker.mu.RUnlock()
				if sub == nil || cap(sub.ch) != 256 {
					t.Fatalf("sub=%v, want cap 256", sub)
				}
				cancel()
				<-done
			})
		})
	}
}

func TestSSEBrokerPublishToMultipleSubscribers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		broker := NewSSEBroker(SSEBrokerConfig{Topic: "test", DefaultBuf: 32})
		ctx, cancel := context.WithCancel(context.Background())
		for range 3 {
			go broker.Subscribe(httptest.NewRecorder(), httptest.NewRequest("GET", "/events", nil).WithContext(ctx))
		}
		synctest.Wait()
		if count := broker.SubscriberCount(); count != 3 {
			t.Errorf("SubscriberCount = %d, want 3", count)
		}
		broker.Publish("update", "payload")
		synctest.Wait()
		cancel()
	})
}

func TestSSEBrokerDropOnFullBuffer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		broker := NewSSEBroker(SSEBrokerConfig{Topic: "test", DefaultBuf: 2})
		ctx, cancel := context.WithCancel(context.Background())
		go broker.Subscribe(httptest.NewRecorder(), httptest.NewRequest("GET", "/events?buffer=2", nil).WithContext(ctx))
		synctest.Wait()
		for range 10 {
			broker.Publish("burst", strings.Repeat("x", 100))
		}
		cancel()
	})
}

func TestSSEBrokerBackpressureDropsOldestAndKeepsLatest(t *testing.T) {
	broker := NewSSEBroker(SSEBrokerConfig{Topic: "test", DefaultBuf: 3})
	sub := &subscriber{ch: make(chan sseEvent, 3), done: make(chan struct{})}
	broker.mu.Lock()
	broker.subscribers["slow"] = sub
	broker.mu.Unlock()
	for i := range 10 {
		broker.Publish("burst", "payload", fmt.Sprintf("%d", i))
	}
	var got []string
	for len(sub.ch) > 0 {
		got = append(got, (<-sub.ch).ID)
	}
	if want := []string{"7", "8", "9"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("retained %v, want %v", got, want)
	}
}

func TestSSEBrokerSlowBlockWaitsForBufferSpace(t *testing.T) {
	broker := NewSSEBroker(SSEBrokerConfig{Topic: "test", DefaultBuf: 2})
	sub := &subscriber{ch: make(chan sseEvent, 2), done: make(chan struct{}), slowMode: sseSlowBlock}
	broker.mu.Lock()
	broker.subscribers["block"] = sub
	broker.mu.Unlock()
	broker.Publish("burst", "payload", "0")
	broker.Publish("burst", "payload", "1")
	published := make(chan struct{})
	go func() {
		broker.Publish("burst", "payload", "2")
		close(published)
	}()
	select {
	case <-published:
		t.Fatal("slow=block publish returned before buffer space opened")
	case <-time.After(25 * time.Millisecond):
	}
	if got := (<-sub.ch).ID; got != "0" {
		t.Fatalf("first event = %q, want 0", got)
	}
	select {
	case <-published:
	case <-time.After(time.Second):
		t.Fatal("slow=block publish did not resume")
	}
	var got []string
	for len(sub.ch) > 0 {
		got = append(got, (<-sub.ch).ID)
	}
	if want := []string{"1", "2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("retained %v, want %v", got, want)
	}
}

func TestSSEBrokerSlowBlockParsedFromRequest(t *testing.T) {
	opted := NewSSEBroker(SSEBrokerConfig{Topic: "t", AllowClientSlowMode: true})
	if got := opted.parseSlowMode(httptest.NewRequest("GET", "/events?slow=block", nil)); got != sseSlowBlock {
		t.Fatalf("query slow mode = %v, want block", got)
	}
	req := httptest.NewRequest("GET", "/events", nil)
	req.Header.Set("X-SSE-Slow", "block")
	if got := opted.parseSlowMode(req); got != sseSlowBlock {
		t.Fatalf("header slow mode = %v, want block", got)
	}
	if got := opted.parseSlowMode(httptest.NewRequest("GET", "/events", nil)); got != sseSlowDropOldest {
		t.Fatalf("default slow mode = %v, want drop-oldest", got)
	}
}

func TestSSESlowModeIgnoredWhenNotOptedIn(t *testing.T) {
	b := NewSSEBroker(SSEBrokerConfig{Topic: "t"})
	for _, target := range []string{"/events?slow=block", "/events"} {
		req := httptest.NewRequest("GET", target, nil)
		req.Header.Set("X-SSE-Slow", "block")
		if got := b.parseSlowMode(req); got != sseSlowDropOldest {
			t.Errorf("%s: got %v, want drop-oldest", target, got)
		}
	}
}

func TestSSEBrokerEventFilter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		broker := NewSSEBroker(SSEBrokerConfig{Topic: "test"})
		ctx, cancel := context.WithCancel(context.Background())
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/events?event=alert", nil).WithContext(ctx)
		go func() {
			time.Sleep(50 * time.Millisecond)
			broker.Publish("info", "should-be-filtered")
			broker.Publish("alert", "should-pass")
		}()
		done := make(chan struct{})
		go func() { broker.Subscribe(w, r); close(done) }()
		time.Sleep(100 * time.Millisecond)
		synctest.Wait()
		body := w.Body.String()
		if strings.Contains(body, "should-be-filtered") || !strings.Contains(body, "should-pass") {
			t.Fatalf("unexpected filtered body: %q", body)
		}
		cancel()
		<-done
	})
}

func TestBrokerClosesRevokedStream(t *testing.T) {
	for _, tc := range []struct {
		name      string
		heartbeat time.Duration
		publish   bool
	}{
		{"on delivery", time.Hour, true},
		{"on heartbeat", 20 * time.Millisecond, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := NewSSEBroker(SSEBrokerConfig{Topic: "t", HeartbeatInterval: tc.heartbeat})
			defer b.Close()
			var revoked atomic.Bool
			ctx := handler.WithPrincipalCheck(t.Context(), func(c context.Context) (context.Context, bool) {
				return c, !revoked.Load()
			})
			done := make(chan struct{})
			go func() {
				b.Subscribe(httptest.NewRecorder(), httptest.NewRequest("GET", "/events", nil).WithContext(ctx))
				close(done)
			}()
			waitForSubscribers(t, b, 1)
			revoked.Store(true)
			if tc.publish {
				b.Publish("note", "secret")
			}
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("stream stayed open after principal revoked")
			}
		})
	}
}

func TestFanoutReceiveSurvivesBlockSubscriber(t *testing.T) {
	f := fanout.NewInProcess()
	brokerA := NewSSEBroker(SSEBrokerConfig{Topic: "t", Fanout: f})
	brokerB := NewSSEBroker(SSEBrokerConfig{Topic: "t", Fanout: f})
	defer brokerA.Close()
	defer brokerB.Close()
	blockSub := &subscriber{ch: make(chan sseEvent, 1), done: make(chan struct{}), slowMode: sseSlowBlock}
	healthySub := &subscriber{ch: make(chan sseEvent, 8), done: make(chan struct{}), slowMode: sseSlowDropOldest}
	brokerB.mu.Lock()
	brokerB.subscribers["block"] = blockSub
	brokerB.subscribers["healthy"] = healthySub
	brokerB.mu.Unlock()
	blockSub.ch <- sseEvent{Name: "msg", Data: "fill"}
	brokerA.Publish("msg", "marker")
	select {
	case evt := <-healthySub.ch:
		if evt.Data != "marker" {
			t.Fatalf("got %q, want marker", evt.Data)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("fanout receive wedged behind stalled block subscriber")
	}
}

func TestBlockSubDisconnectUnblocksLocalPublish(t *testing.T) {
	b := NewSSEBroker(SSEBrokerConfig{Topic: "t"})
	blockSub := &subscriber{ch: make(chan sseEvent, 1), done: make(chan struct{}), slowMode: sseSlowBlock}
	blockSub.ch <- sseEvent{Name: "msg", Data: "fill"}
	b.mu.Lock()
	b.subscribers["block"] = blockSub
	b.mu.Unlock()
	go func() {
		time.Sleep(50 * time.Millisecond)
		b.mu.Lock()
		if cur, ok := b.subscribers["block"]; ok && cur == blockSub {
			delete(b.subscribers, "block")
			close(blockSub.done)
		}
		b.mu.Unlock()
	}()
	done := make(chan struct{})
	go func() { b.deliverLocal("msg", "after-disconnect", ""); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("deliverLocal stayed blocked after block subscriber removed")
	}
}

func TestSSEPerPrincipalSubscriberCap(t *testing.T) {
	b := NewSSEBroker(SSEBrokerConfig{
		Topic:     "t",
		Principal: func(r *http.Request) string { return r.Header.Get("X-User") },
	})
	defer b.Close()
	const streams = 64
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	codes := make(chan int, streams)
	for i := range streams {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/events?subscriber_id=s"+strconv.Itoa(i), nil).WithContext(ctx)
		req.Header.Set("X-User", "user-1")
		go func() { b.Subscribe(rec, req); codes <- rec.Code }()
	}
	waitForSubscribers(t, b, defaultSeatsPerPrincipal)
	if got := b.SubscriberCount(); got != defaultSeatsPerPrincipal {
		t.Errorf("principal holds %d seats, want %d", got, defaultSeatsPerPrincipal)
	}
	deadline := time.After(3 * time.Second)
	for refused := 0; refused < streams-defaultSeatsPerPrincipal; refused++ {
		select {
		case code := <-codes:
			if code != http.StatusTooManyRequests {
				t.Errorf("seat-refused stream answered %d, want 429", code)
			}
		case <-deadline:
			t.Fatalf("only %d/%d streams refused", refused, streams-defaultSeatsPerPrincipal)
		}
	}
	cancel()
	waitUntil(t, func() bool { return b.SubscriberCount() == 0 })
}

func TestSSEPerPrincipalCapEvictOldest(t *testing.T) {
	b := NewSSEBroker(SSEBrokerConfig{
		Topic: "t", MaxSeatsPerPrincipal: 2, SeatOverflow: SeatOverflowEvictOldest,
		Principal: func(r *http.Request) string { return r.Header.Get("X-User") },
	})
	defer b.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	open := func(id string) {
		req := httptest.NewRequest(http.MethodGet, "/events?subscriber_id="+id, nil).WithContext(ctx)
		req.Header.Set("X-User", "user-1")
		go b.Subscribe(httptest.NewRecorder(), req)
	}
	open("a")
	waitForSubscribers(t, b, 1)
	open("b")
	waitForSubscribers(t, b, 2)
	open("c")
	waitForSubscribers(t, b, 2)
	if got := b.SubscriberCount(); got != 2 {
		t.Errorf("principal holds %d seats, want 2", got)
	}
	cancel()
	waitUntil(t, func() bool { return b.SubscriberCount() == 0 })
}

func TestSubscriberIDCannotEvictOther(t *testing.T) {
	b := NewSSEBroker(SSEBrokerConfig{Topic: "t"})
	defer b.Close()
	victim := httptest.NewRequest("GET", "/events?subscriber_id=shared", nil).WithContext(t.Context())
	victim.RemoteAddr = "10.0.0.1:5000"
	go b.Subscribe(httptest.NewRecorder(), victim)
	waitForSubscribers(t, b, 1)
	attacker := httptest.NewRequest("GET", "/events?subscriber_id=shared", nil).WithContext(t.Context())
	attacker.RemoteAddr = "10.0.0.99:6000"
	go b.Subscribe(httptest.NewRecorder(), attacker)
	waitForSubscribers(t, b, 2)
	b.mu.RLock()
	_, stillThere := b.subscribers["shared"]
	b.mu.RUnlock()
	if !stillThere {
		t.Fatal("attacker subscriber_id evicted incumbent")
	}
}

func TestMaxSubscribersRejectsRatherThanEvicts(t *testing.T) {
	b := NewSSEBroker(SSEBrokerConfig{Topic: "t", MaxSubscribers: 1})
	defer b.Close()
	first := httptest.NewRequest("GET", "/events?subscriber_id=a", nil).WithContext(t.Context())
	first.RemoteAddr = "10.0.0.1:5000"
	go b.Subscribe(httptest.NewRecorder(), first)
	waitForSubscribers(t, b, 1)
	second := httptest.NewRequest("GET", "/events?subscriber_id=b", nil)
	second.RemoteAddr = "10.0.0.2:5000"
	rec := httptest.NewRecorder()
	b.Subscribe(rec, second)
	if rec.Code != 503 || b.SubscriberCount() != 1 {
		t.Errorf("code=%d count=%d, want 503 and 1", rec.Code, b.SubscriberCount())
	}
}

func TestSubscriberCapIsExact(t *testing.T) {
	b := NewSSEBroker(SSEBrokerConfig{Topic: "t", MaxSubscribers: 1, HeartbeatInterval: time.Hour})
	go b.Subscribe(newFlushRecorder(), httptest.NewRequest("GET", "/events?subscriber_id=a", nil).WithContext(t.Context()))
	waitForSubscribers(t, b, 1)
	for _, q := range []string{"/events?subscriber_id=a", "/events?subscriber_id=zzz", "/events"} {
		rec := httptest.NewRecorder()
		b.Subscribe(rec, httptest.NewRequest("GET", q, nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s at cap = %d, want 503", q, rec.Code)
		}
	}
	if got := b.SubscriberCount(); got != 1 {
		t.Errorf("subscriber count = %d, want 1", got)
	}
}

func TestHeartbeatReclaimsDeadSubscriberSeat(t *testing.T) {
	b := NewSSEBroker(SSEBrokerConfig{Topic: "t", MaxSubscribers: 1, HeartbeatInterval: 10 * time.Millisecond})
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.Subscribe(&closedSSEWriter{header: http.Header{}}, httptest.NewRequest("GET", "/events?subscriber_id=a", nil))
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("dead subscriber never retired by heartbeat")
	}
	if got := b.SubscriberCount(); got != 0 {
		t.Fatalf("subscriber count = %d, want 0", got)
	}
	go b.Subscribe(newFlushRecorder(), httptest.NewRequest("GET", "/events?subscriber_id=a", nil).WithContext(t.Context()))
	waitForSubscribers(t, b, 1)
}

func fillUntilBlocked(t *testing.T, b *SSEBroker, sub *subscriber) {
	t.Helper()
	chunk := strings.Repeat("x", 64<<10)
	for range 512 {
		b.Publish("big", chunk)
	}
	deadline := time.Now().Add(10 * time.Second)
	for !blockedFor(sub, 200*time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("stalled subscriber never blocked in write")
		}
		b.Publish("big", chunk)
	}
}

func runBlockedEvictionCase(t *testing.T, cfg SSEBrokerConfig, nextID string) {
	t.Helper()
	cfg.Topic = "t"
	cfg.HeartbeatInterval = time.Hour
	cfg.Principal = func(r *http.Request) string { return r.Header.Get("X-User") }
	b := NewSSEBroker(cfg)
	defer b.Close()
	var resident atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resident.Add(1)
		defer resident.Add(-1)
		b.Subscribe(w, r)
	}))
	defer srv.Close()
	defer srv.CloseClientConnections()
	stalled, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer stalled.Close()
	if _, err := io.WriteString(stalled, "GET /?subscriber_id=a&buffer=1 HTTP/1.1\r\nHost: x\r\nX-User: u\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	waitForSubscribers(t, b, 1)
	var sub *subscriber
	b.mu.RLock()
	for _, s := range b.subscribers {
		sub = s
	}
	b.mu.RUnlock()
	fillUntilBlocked(t, b, sub)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/?subscriber_id="+nextID, nil)
	req.Header.Set("X-User", "u")
	go func() {
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	}()
	waitUntil(t, func() bool {
		b.mu.RLock()
		defer b.mu.RUnlock()
		_, aSeated := b.subscribers[sub.regID]
		return len(b.subscribers) == 1 && (!aSeated || b.subscribers[sub.regID] != sub)
	})
	waitUntil(t, func() bool { return resident.Load() == 1 })
}

func TestEvictionEndsBlockedHandler(t *testing.T) {
	for name, tc := range map[string]struct {
		cfg    SSEBrokerConfig
		nextID string
	}{
		"evict oldest":    {cfg: SSEBrokerConfig{MaxSeatsPerPrincipal: 1, SeatOverflow: SeatOverflowEvictOldest}, nextID: "b"},
		"replace same id": {nextID: "a"},
	} {
		t.Run(name, func(t *testing.T) { runBlockedEvictionCase(t, tc.cfg, tc.nextID) })
	}
}

func TestLateCutSkipsReturnedHandler(t *testing.T) {
	cuts := 0
	sub := &subscriber{cut: func() { cuts++ }}
	sub.interruptWrite()
	if cuts != 1 {
		t.Fatalf("live handler: %d cuts, want 1", cuts)
	}
	sub.returned = true
	sub.interruptWrite()
	if cuts != 1 {
		t.Fatalf("returned handler was cut (%d cuts)", cuts)
	}
}

func TestFilteredOutEventsDoNotEvictWantedOnes(t *testing.T) {
	b := NewSSEBroker(SSEBrokerConfig{HeartbeatInterval: -1})
	w := &gatedSSEWriter{h: http.Header{}, gate: make(chan struct{}), entered: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		b.Subscribe(w, httptest.NewRequest("GET", "/?buffer=1&event=alert", nil).WithContext(ctx))
		close(done)
	}()
	defer func() { cancel(); <-done }()
	waitForSubscribers(t, b, 1)
	b.Publish("alert", "first")
	select {
	case <-w.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("handler never wrote")
	}
	b.Publish("alert", "second")
	b.Publish("tick", "noise")
	close(w.gate)
	waitUntil(t, func() bool { return strings.Contains(w.body(), "data: second") })
	if strings.Contains(w.body(), "noise") {
		t.Fatalf("filtered-out event reached subscriber: %q", w.body())
	}
}

func TestSSESubscribeExitsOnCtxDone(t *testing.T) {
	broker := NewSSEBroker(SSEBrokerConfig{Topic: "t", DefaultBuf: 4})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		broker.Subscribe(httptest.NewRecorder(), httptest.NewRequest("GET", "/events?subscriber_id=ctx-test", nil).WithContext(ctx))
		close(done)
	}()
	waitForSubscribers(t, broker, 1)
	cancel()
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("Subscribe did not return on ctx cancel")
	}
	if got := broker.SubscriberCount(); got != 0 {
		t.Fatalf("SubscriberCount = %d, want 0", got)
	}
}

func subscribeBufCap(t *testing.T, id, query string) (int, func()) {
	t.Helper()
	broker := NewSSEBroker(SSEBrokerConfig{Topic: "t", DefaultBuf: 8, MaxBuf: 32})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan struct{})
	go func() {
		broker.Subscribe(httptest.NewRecorder(), httptest.NewRequest("GET", query, nil).WithContext(ctx))
		close(done)
	}()
	waitForSubscribers(t, broker, 1)
	broker.mu.RLock()
	sub := broker.subscribers[id]
	broker.mu.RUnlock()
	if sub == nil {
		t.Fatal("subscriber not found")
	}
	return cap(sub.ch), func() { cancel(); <-done }
}

func TestSSEBufferClampedToMax(t *testing.T) {
	t.Run("oversize clamped", func(t *testing.T) {
		bufCap, cleanup := subscribeBufCap(t, "clamp-test", "/events?buffer=99999&subscriber_id=clamp-test")
		defer cleanup()
		if bufCap > 32 {
			t.Fatalf("buffer cap = %d, want <= 32", bufCap)
		}
	})
	t.Run("in-bounds honored", func(t *testing.T) {
		bufCap, cleanup := subscribeBufCap(t, "in-bounds", "/events?buffer=16&subscriber_id=in-bounds")
		defer cleanup()
		if bufCap != 16 {
			t.Fatalf("buffer cap = %d, want 16", bufCap)
		}
	})
}

func TestSSESubscriberIDLengthCap(t *testing.T) {
	broker := NewSSEBroker(SSEBrokerConfig{Topic: "t"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		broker.Subscribe(httptest.NewRecorder(), httptest.NewRequest("GET", "/events?subscriber_id="+strings.Repeat("x", 1024), nil).WithContext(ctx))
		close(done)
	}()
	time.Sleep(50 * time.Millisecond)
	broker.mu.RLock()
	for k := range broker.subscribers {
		if len(k) > maxSubscriberID {
			broker.mu.RUnlock()
			t.Fatalf("subscriber id length = %d > %d", len(k), maxSubscriberID)
		}
	}
	broker.mu.RUnlock()
	cancel()
	<-done
}

func TestSSESubscriberIDCollision(t *testing.T) {
	broker := NewSSEBroker(SSEBrokerConfig{Topic: "t"})
	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	done1 := make(chan struct{})
	go func() {
		broker.Subscribe(httptest.NewRecorder(), httptest.NewRequest("GET", "/events?subscriber_id=dup", nil).WithContext(ctx1))
		close(done1)
	}()
	waitForSubscribers(t, broker, 1)
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	done2 := make(chan struct{})
	go func() {
		broker.Subscribe(httptest.NewRecorder(), httptest.NewRequest("GET", "/events?subscriber_id=dup", nil).WithContext(ctx2))
		close(done2)
	}()
	waitForSubscribers(t, broker, 2)
	select {
	case <-done1:
		t.Fatal("incumbent evicted without Principal")
	case <-time.After(50 * time.Millisecond):
	}
	cancel1()
	cancel2()
	<-done1
	<-done2
	if got := broker.SubscriberCount(); got != 0 {
		t.Fatalf("subscribers leaked: %d", got)
	}
}

func TestSSEEvictionScopedByPrincipal(t *testing.T) {
	broker := NewSSEBroker(SSEBrokerConfig{
		Topic:     "t",
		Principal: func(r *http.Request) string { return r.Header.Get("X-User") },
	})
	start := func(user string) (chan struct{}, context.CancelFunc) {
		ctx, cancel := context.WithCancel(context.Background())
		r := httptest.NewRequest("GET", "/events?subscriber_id=dup", nil).WithContext(ctx)
		r.Header.Set("X-User", user)
		done := make(chan struct{})
		go func() { broker.Subscribe(httptest.NewRecorder(), r); close(done) }()
		return done, cancel
	}
	alice1, cancelA1 := start("alice")
	defer cancelA1()
	waitForSubscribers(t, broker, 1)
	bob, cancelB := start("bob")
	defer cancelB()
	waitForSubscribers(t, broker, 2)
	select {
	case <-alice1:
		t.Fatal("bob evicted alice")
	case <-time.After(50 * time.Millisecond):
	}
	alice2, cancelA2 := start("alice")
	defer cancelA2()
	select {
	case <-alice1:
	case <-time.After(time.Second):
		t.Fatal("alice reconnect did not replace her entry")
	}
	waitUntil(t, func() bool { return broker.SubscriberCount() == 2 })
	cancelA2()
	cancelB()
	<-alice2
	<-bob
}

func TestSSEPublishConcurrentSafe(t *testing.T) {
	broker := NewSSEBroker(SSEBrokerConfig{Topic: "t", DefaultBuf: 4})
	const n = 8
	cancels := make([]context.CancelFunc, n)
	dones := make([]chan struct{}, n)
	for i := range n {
		ctx, cancel := context.WithCancel(context.Background())
		cancels[i] = cancel
		done := make(chan struct{})
		dones[i] = done
		go func() {
			broker.Subscribe(httptest.NewRecorder(), httptest.NewRequest("GET", "/events", nil).WithContext(ctx))
			close(done)
		}()
	}
	waitForSubscribers(t, broker, n)
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for range 200 {
				broker.Publish("burst", "x")
			}
		})
	}
	finished := make(chan struct{})
	go func() { wg.Wait(); close(finished) }()
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("publishers blocked under concurrent fan-out")
	}
	for _, c := range cancels {
		c()
	}
	for _, d := range dones {
		<-d
	}
}

func TestSSEHeartbeatEmits(t *testing.T) {
	broker := NewSSEBroker(SSEBrokerConfig{Topic: "t", HeartbeatInterval: 50 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec := &syncRecorder{rr: httptest.NewRecorder()}
	done := make(chan struct{})
	go func() {
		broker.Subscribe(rec, httptest.NewRequest("GET", "/events", nil).WithContext(ctx))
		close(done)
	}()
	waitUntil(t, func() bool {
		b := rec.snapshot()
		return strings.Contains(b, ":\n\n") || strings.Contains(b, ": heartbeat")
	})
	cancel()
	<-done
}

func TestSSEGeneratedIDUnguessable(t *testing.T) {
	seen := make(map[string]struct{}, 100)
	for range 100 {
		id := generateSubscriberID()
		if len(id) < 16 {
			t.Fatalf("generated id %q len %d < 16", id, len(id))
		}
		for _, c := range id {
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
				t.Fatalf("non-hex char %q in %q", c, id)
			}
		}
		if _, dup := seen[id]; dup {
			t.Fatalf("duplicate id %q", id)
		}
		seen[id] = struct{}{}
	}
}

// bannerState is the snapshot payload of the test source: the Field
// Assist phone banner.
type bannerState struct {
	Banner string `json:"banner"`
}

// bannerEvent is the event payload: an action plus a field only the
// admin role may see.
type bannerEvent struct {
	Action string `json:"action"`
	Secret string `json:"secret,omitempty"`
}

// bannerSource is a SnapshotSource over one banner. SnapshotFor
// returns the state and its version from one read under the mutex, and
// counts calls so tests can pin the one-immutable-read contract.
type bannerSource struct {
	mu         sync.Mutex
	state      bannerState
	seq        uint64
	snapCalls  int
	filterHits map[string]int
	filterGate <-chan struct{}
	hideFrom   string // role whose events come back ok=false
}

func newBannerSource() *bannerSource {
	return &bannerSource{filterHits: map[string]int{}}
}

func (s *bannerSource) SnapshotFor(role string) (bannerState, uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snapCalls++
	return s.state, s.seq // one read: payload and sequence together
}

func (s *bannerSource) FilterEvent(role string, ev bannerEvent) (any, bool) {
	if s.filterGate != nil {
		<-s.filterGate
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.filterHits[role]++
	if role == s.hideFrom {
		return nil, false
	}
	if role == "guest" && ev.Secret != "" {
		// Role filtering: strip the admin-only field before it can be
		// serialized.
		return bannerEvent{Action: ev.Action}, true
	}
	return ev, true
}

func (s *bannerSource) set(banner string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state = bannerState{Banner: banner}
	s.seq++
}

// newChannelConn returns a test connection whose send buffer is NOT
// drained (no writePump), so tests can assert the exact wire bytes the
// channel queued, in order.
func newChannelConn(buf int) *WebSocketConn {
	return &WebSocketConn{
		conn:       &nopConn{r: bytes.NewReader(nil), w: &bytes.Buffer{}},
		sendBuffer: make(chan wsMessage, buf),
		closed:     make(chan struct{}),
		config:     WSConfig{ReadLimit: 1 << 20},
	}
}

// recvRaw reads the next queued wire message.
func recvRaw(t *testing.T, conn *WebSocketConn) []byte {
	t.Helper()
	select {
	case msg := <-conn.sendBuffer:
		if msg.opcode != wsopcodeText {
			t.Fatalf("state channel queued opcode 0x%X, want text 0x1", msg.opcode)
		}
		return msg.data
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for a wire message")
		return nil
	}
}

// recvEnvelope reads and decodes the next wire message.
func recvEnvelope(t *testing.T, conn *WebSocketConn) SequencedEnvelope[json.RawMessage] {
	t.Helper()
	var env SequencedEnvelope[json.RawMessage]
	if err := json.Unmarshal(recvRaw(t, conn), &env); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	return env
}

func startChannel(t *testing.T, src *bannerSource) *StateChannel[string, bannerState, bannerEvent] {
	t.Helper()
	c := NewStateChannel[string, bannerState, bannerEvent](src)
	go c.Run()
	// Stop inside the bubble and sleep past CloseTimeout: Stop's
	// detached closers sit in the 1s peer-close wait, and the bubble
	// fails if any goroutine is still blocked when the test returns.
	t.Cleanup(func() {
		c.Stop()
		time.Sleep(2 * time.Second)
	})
	return c
}

func TestStateChannelConnectSendsSnapshot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := newBannerSource()
		src.set("HOLD STEADY")
		c := startChannel(t, src)

		conn := newChannelConn(4)
		c.Connect("admin", conn)

		env := recvEnvelope(t, conn)
		if env.Type != SnapshotEnvelopeType {
			t.Fatalf("snapshot Type = %q, want %q", env.Type, SnapshotEnvelopeType)
		}
		if env.Sequence != 1 {
			t.Fatalf("snapshot Sequence = %d, want 1 (source version)", env.Sequence)
		}
		var st bannerState
		if err := json.Unmarshal(env.Payload, &st); err != nil {
			t.Fatalf("decode payload: %v", err)
		}
		if st.Banner != "HOLD STEADY" {
			t.Fatalf("snapshot banner = %q, want HOLD STEADY", st.Banner)
		}
		if got := c.Count(); got != 1 {
			t.Fatalf("Count after connect = %d, want 1", got)
		}
	})
}

// The snapshot payload and its sequence must come from ONE read of the
// source: state mutated after Connect returns cannot leak into the
// envelope, and SnapshotFor runs exactly once per connect.
func TestStateChannelSnapshotSingleRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := newBannerSource()
		src.set("HOLD STEADY")
		c := startChannel(t, src)

		conn := newChannelConn(4)
		c.Connect("admin", conn)

		// Mutate after hydration is queued; the envelope must still
		// carry the state from the read that produced sequence 1.
		src.set("CLEARED")

		env := recvEnvelope(t, conn)
		var st bannerState
		if err := json.Unmarshal(env.Payload, &st); err != nil {
			t.Fatalf("decode payload: %v", err)
		}
		if st.Banner != "HOLD STEADY" {
			t.Fatalf("snapshot banner = %q, want HOLD STEADY (the state at the read)", st.Banner)
		}
		if env.Sequence != 1 {
			t.Fatalf("snapshot Sequence = %d, want 1", env.Sequence)
		}
		if src.snapCalls != 1 {
			t.Fatalf("SnapshotFor called %d times for one connect, want 1", src.snapCalls)
		}
	})
}

func TestStateChannelEventSequencesIncrease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := newBannerSource()
		c := startChannel(t, src)

		conn := newChannelConn(8)
		c.Connect("admin", conn)
		recvEnvelope(t, conn) // snapshot

		for i, action := range []string{"show", "clear", "show"} {
			c.Publish("banner", bannerEvent{Action: action})
			env := recvEnvelope(t, conn)
			if env.Sequence != uint64(i+1) {
				t.Fatalf("event %d Sequence = %d, want %d", i, env.Sequence, i+1)
			}
			if env.Type != "banner" {
				t.Fatalf("event Type = %q, want banner", env.Type)
			}
		}
	})
}

// The Field Assist ordering guard, server side: the channel's event
// counter must reconcile to every snapshot sequence it sends, so an
// event published after a connection hydrated at the source's version
// 41 carries 42, not a fresh-from-zero counter the client would reject
// as stale.
func TestStateChannelSnapshotReconcilesSequence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := newBannerSource()
		// The application has been mutating for a while: its version
		// counter sits at 41, far ahead of the channel's own count.
		for range 41 {
			src.set("HOLD STEADY")
		}
		c := startChannel(t, src)

		conn := newChannelConn(4)
		c.Connect("admin", conn)
		if env := recvEnvelope(t, conn); env.Sequence != 41 {
			t.Fatalf("snapshot Sequence = %d, want 41", env.Sequence)
		}

		src.set("") // the clear mutation, source version 42
		c.Publish("cleared", bannerEvent{Action: "clear"})

		env := recvEnvelope(t, conn)
		if env.Sequence != 42 {
			t.Fatalf("event after snapshot-41 Sequence = %d, want 42 (reconciled)", env.Sequence)
		}
	})
}

// A reconnect's snapshot must sort above every sequence the channel
// already sent. Snapshot at version 1; the delayed Publish of that same
// mutation goes out as event 2; the client drops; the source moves to
// version 2 with its Publish still queued. The new snapshot carried 2,
// which a client holding event 2 rejected as not newer, leaving it on
// state from before the second mutation.
func TestReconnectSnapshotAboveSentEvents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := newBannerSource()
		src.set("HOLD STEADY") // version 1
		c := startChannel(t, src)

		first := newChannelConn(4)
		c.Connect("admin", first)
		if env := recvEnvelope(t, first); env.Sequence != 1 {
			t.Fatalf("first snapshot Sequence = %d, want 1", env.Sequence)
		}
		c.Publish("banner", bannerEvent{Action: "show"}) // mutation 1, delayed
		seen := recvEnvelope(t, first).Sequence
		first.Close()
		synctest.Wait()

		src.set("CLEARED") // version 2, its Publish not yet dequeued
		second := newChannelConn(4)
		c.Connect("admin", second)
		env := recvEnvelope(t, second)
		if env.Sequence <= seen {
			t.Fatalf("reconnect snapshot Sequence = %d, not above event %d the client already applied", env.Sequence, seen)
		}
		c.Publish("cleared", bannerEvent{Action: "clear"})
		if next := recvEnvelope(t, second); next.Sequence <= env.Sequence {
			t.Fatalf("event after snapshot %d carries %d", env.Sequence, next.Sequence)
		}
	})
}

func TestStateChannelWireOrderUnderConcurrency(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := newBannerSource()
		c := startChannel(t, src)

		conn := newChannelConn(64)
		c.Connect("admin", conn)
		recvEnvelope(t, conn) // snapshot

		// 40 publishes, 4 concurrent publishers: more than one
		// publisher can enqueue, few enough that the 64-slot job queue
		// can hold the whole burst, so nothing is dropped and every
		// sequence is observable.
		for range 4 {
			go func() {
				for range 10 {
					c.Publish("banner", bannerEvent{Action: "tick"})
				}
			}()
		}
		// synctest.Wait returns once every goroutine is blocked, which
		// for the loop means the job queue is fully drained.
		synctest.Wait()

		var last uint64
		for i := range 40 {
			env := recvEnvelope(t, conn)
			if env.Sequence <= last {
				t.Fatalf("event %d: sequence %d after %d", i, env.Sequence, last)
			}
			last = env.Sequence
		}
	})
}

// Excluded role fields never cross the transport: the guest payload is
// filtered before serialization, so the secret is absent from the raw
// bytes, while the admin role still receives it.
func TestStateChannelRoleFilterStripsBeforeWire(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := newBannerSource()
		c := startChannel(t, src)

		admin := newChannelConn(4)
		c.Connect("admin", admin)
		guest := newChannelConn(4)
		c.Connect("guest", guest)
		recvEnvelope(t, admin) // snapshot
		recvEnvelope(t, guest) // snapshot

		c.Publish("banner", bannerEvent{Action: "rotate", Secret: "sk-live-7f3a"})

		guestRaw := recvRaw(t, guest)
		if bytes.Contains(guestRaw, []byte("sk-live-7f3a")) {
			t.Fatalf("guest wire bytes carry the filtered secret: %s", guestRaw)
		}
		if !bytes.Contains(guestRaw, []byte(`"action":"rotate"`)) {
			t.Fatalf("guest wire bytes lost the permitted action: %s", guestRaw)
		}
		if adminRaw := recvRaw(t, admin); !bytes.Contains(adminRaw, []byte("sk-live-7f3a")) {
			t.Fatalf("admin wire bytes lost the permitted secret: %s", adminRaw)
		}
	})
}

// FilterEvent returning ok=false sends nothing to that role: no
// envelope, not an empty one.
func TestStateChannelFilterHidesRoleEntirely(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := newBannerSource()
		src.hideFrom = "guest"
		c := startChannel(t, src)

		guest := newChannelConn(4)
		c.Connect("guest", guest)
		admin := newChannelConn(4)
		c.Connect("admin", admin)
		recvEnvelope(t, guest) // snapshot
		recvEnvelope(t, admin) // snapshot

		c.Publish("banner", bannerEvent{Action: "rotate"})

		recvEnvelope(t, admin)
		select {
		case msg := <-guest.sendBuffer:
			t.Fatalf("guest received %q despite ok=false", msg.data)
		default:
		}
	})
}

// FilterEvent runs once per distinct role, not once per connection:
// three admin connections, one publish, one filter call, three
// identical envelopes.
func TestStateChannelFiltersOncePerRole(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := newBannerSource()
		c := startChannel(t, src)

		conns := make([]*WebSocketConn, 3)
		for i := range conns {
			conns[i] = newChannelConn(4)
			c.Connect("admin", conns[i])
			recvEnvelope(t, conns[i])
		}

		c.Publish("banner", bannerEvent{Action: "rotate"})
		for _, conn := range conns {
			recvEnvelope(t, conn)
		}

		if got := src.filterHits["admin"]; got != 1 {
			t.Fatalf("FilterEvent called %d times for one role, want 1", got)
		}
	})
}

// A connection that never drains its buffer cannot block the loop or
// starve a healthy connection: events are dropped for the slow one
// only.
func TestStateChannelSlowConnDoesNotBlock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := newBannerSource()
		c := startChannel(t, src)

		slow := newChannelConn(1) // fills after one message, never drained
		healthy := newChannelConn(64)
		c.Connect("admin", slow)
		c.Connect("admin", healthy)
		recvRaw(t, slow) // snapshot fills the buffer exactly
		recvEnvelope(t, healthy)

		for range 16 {
			c.Publish("banner", bannerEvent{Action: "tick"})
		}
		synctest.Wait()

		var last uint64
		for range 16 {
			env := recvEnvelope(t, healthy)
			if env.Sequence <= last {
				t.Fatalf("healthy conn saw sequence %d after %d", env.Sequence, last)
			}
			last = env.Sequence
		}
	})
}

func TestStateChannelUnregisterDuringFilter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := make(chan struct{})
		src := newBannerSource()
		src.filterGate = gate
		c := NewStateChannel[string, bannerState, bannerEvent](src)
		c.CloseOnOverflow(true)
		go c.Run()
		defer time.Sleep(2 * time.Second) // allow detached closers to finish in fake time
		defer c.Stop()

		remaining, removed, full := newChannelConn(2), newChannelConn(2), newChannelConn(1)
		for _, conn := range []*WebSocketConn{remaining, removed, full} {
			c.Connect("admin", conn)
		}
		recvEnvelope(t, remaining)
		recvEnvelope(t, removed) // leave full's snapshot in its only slot
		c.Publish("banner", bannerEvent{Action: "show"})
		synctest.Wait() // FilterEvent is blocked after the recipient list was captured.
		c.Unregister(removed)
		c.Unregister(full)
		close(gate)
		synctest.Wait()

		if env := recvEnvelope(t, remaining); env.Type != "banner" {
			t.Errorf("remaining connection got %q, want banner", env.Type)
		}
		if got := len(removed.sendBuffer); got != 0 {
			t.Errorf("queued %d events after Unregister", got)
		}
		if isClosed(full) {
			t.Error("overflow closed a connection after Unregister")
		}
	})
}

func TestStateChannelUnregisterOnConnClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := newBannerSource()
		c := startChannel(t, src)

		conn := newChannelConn(4)
		c.Connect("admin", conn)
		recvEnvelope(t, conn)

		conn.Close()
		synctest.Wait()

		if got := c.Count(); got != 0 {
			t.Fatalf("Count after conn close = %d, want 0", got)
		}
	})
}

func TestStateChannelStopClosesConns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := newBannerSource()
		c := NewStateChannel[string, bannerState, bannerEvent](src)
		go c.Run()

		conn := newChannelConn(4)
		c.Connect("admin", conn)

		c.Stop()
		synctest.Wait()

		select {
		case <-conn.Closed():
		default:
			t.Fatal("connection not closed after channel stop")
		}
		// Stop's detached closers sit in the 1s peer-close wait; sleep
		// past it (fake time) so they exit before the bubble does.
		time.Sleep(2 * time.Second)
	})
}

// Connect after Stop must not block, and closes the connection it was
// handed: one that can never hydrate is useless.
func TestStateChannelConnectAfterStopCloses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := newBannerSource()
		c := NewStateChannel[string, bannerState, bannerEvent](src)
		go c.Run()
		c.Stop()
		synctest.Wait()

		conn := newChannelConn(4)
		c.Connect("admin", conn)

		select {
		case <-conn.Closed():
		case <-time.After(2 * time.Second):
			t.Fatal("Connect after Stop did not close the connection")
		}
		if got := c.Count(); got != 0 {
			t.Fatalf("Count after stop+connect = %d, want 0", got)
		}
		// The detached closer sits in the 1s peer-close wait; sleep
		// past it (fake time) so it exits before the bubble does.
		time.Sleep(2 * time.Second)
	})
}

// A connection whose buffer is too full to accept its hydration
// snapshot is closed (it reconnects), not left blind.
func TestStateChannelFullBufferClosesConn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := newBannerSource()
		c := startChannel(t, src)

		conn := newChannelConn(1)
		conn.sendBuffer <- wsMessage{opcode: wsopcodeText, data: []byte("occupied")}

		c.Connect("admin", conn)
		synctest.Wait()

		select {
		case <-conn.Closed():
		case <-time.After(2 * time.Second):
			t.Fatal("conn with unqueueable snapshot was not closed")
		}
	})
}

func TestStateChannelPublishAfterStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := newBannerSource()
		c := NewStateChannel[string, bannerState, bannerEvent](src)
		go c.Run()
		c.Stop()
		synctest.Wait()

		c.Publish("banner", bannerEvent{Action: "tick"}) // must not block or panic
	})
}

// TestStateChannelOverflowClosesWhenAsked: with CloseOnOverflow the
// connection that cannot take an event is closed instead of losing it,
// so it reconnects and re-hydrates; the healthy one is untouched.
func TestStateChannelOverflowClosesWhenAsked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := newBannerSource()
		c := startChannel(t, src)
		c.CloseOnOverflow(true)

		slow := newChannelConn(1) // fills after one message, never drained
		healthy := newChannelConn(64)
		c.Connect("admin", slow)
		c.Connect("admin", healthy)
		recvRaw(t, slow) // snapshot fills the buffer exactly
		recvEnvelope(t, healthy)

		c.Publish("banner", bannerEvent{Action: "tick"}) // queued: buffer has one slot
		c.Publish("banner", bannerEvent{Action: "tick"}) // overflow
		synctest.Wait()

		select {
		case <-slow.Closed():
		default:
			t.Fatal("overflowed connection was left open with an event dropped for it")
		}
		select {
		case <-healthy.Closed():
			t.Fatal("healthy connection was closed")
		default:
		}
		for range 2 {
			recvEnvelope(t, healthy)
		}
	})
}

// TestCloseWithStatusWritesCodeAndReason: the close frame carries the
// code and a reason bounded to 123 bytes with control bytes stripped.
func TestCloseWithStatusWritesCodeAndReason(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		out := &bytes.Buffer{}
		conn := &WebSocketConn{
			conn:       &nopConn{r: bytes.NewReader(nil), w: out},
			sendBuffer: make(chan wsMessage, 1),
			closed:     make(chan struct{}),
			peerClosed: make(chan struct{}),
			config:     WSConfig{ReadLimit: 1 << 20},
		}
		long := strings.Repeat("r", 200)
		if err := conn.CloseWithStatus(4409, "room\x00 full\x7f"+long); err != nil {
			t.Fatalf("CloseWithStatus: %v", err)
		}
		reason := "room full" + long
		reason = reason[:123]
		want := append([]byte{0x88, byte(2 + len(reason)), 0x11, 0x39}, reason...)
		if !bytes.Equal(out.Bytes(), want) {
			t.Fatalf("close frame = %x, want %x", out.Bytes(), want)
		}
	})
}

// blockedConn's Write blocks until release is closed: a peer whose TCP
// send buffer is full, so the writePump sits inside the kernel write
// holding c.mu for up to WriteTimeout.
type blockedConn struct {
	release chan struct{}
	mu      sync.Mutex
	writes  int
}

func (b *blockedConn) Read(p []byte) (int, error) { <-b.release; return 0, io.EOF }
func (b *blockedConn) Write(p []byte) (int, error) {
	b.mu.Lock()
	b.writes++
	b.mu.Unlock()
	<-b.release
	return len(p), nil
}
func (b *blockedConn) Close() error { return nil }

// TestStateChannelOverflowClosesOncePerConn: with CloseOnOverflow, a
// stalled socket costs one closing goroutine however many events pile
// up behind it. c.closed was once closed only after Close acquired the
// write lock the stalled writePump holds for up to WriteTimeout, so the
// Closed() guard alone let every further event spawn another blocked
// Close; the closing flag holds however Close orders its work.
func TestStateChannelOverflowClosesOncePerConn(t *testing.T) {
	bc := &blockedConn{release: make(chan struct{})}
	conn := &WebSocketConn{
		conn:       bc,
		sendBuffer: make(chan wsMessage, 1),
		closed:     make(chan struct{}),
		peerClosed: make(chan struct{}),
		readMsgs:   make(chan []byte, 8),
		readDone:   make(chan struct{}),
		config:     WSConfig{ReadLimit: 1 << 20, WriteTimeout: 10 * time.Second, CloseTimeout: time.Second},
	}
	go conn.writePump()
	src := newBannerSource()
	c := NewStateChannel[string, bannerState, bannerEvent](src)
	c.CloseOnOverflow(true)
	go c.Run()
	t.Cleanup(func() { close(bc.release); c.Stop() })

	c.Connect("admin", conn)
	deadline := time.Now().Add(5 * time.Second)
	for {
		bc.mu.Lock()
		stalled := bc.writes > 0
		bc.mu.Unlock()
		if stalled {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the write never stalled")
		}
		time.Sleep(time.Millisecond)
	}

	before := runtime.NumGoroutine()
	const events = 500
	for range events {
		c.Publish("banner", bannerEvent{Action: "tick"})
		time.Sleep(50 * time.Microsecond)
	}
	time.Sleep(200 * time.Millisecond)
	if peak := runtime.NumGoroutine(); peak-before > 4 {
		t.Fatalf("%d undeliverable events on one stalled socket grew goroutines by %d, want one closer", events, peak-before)
	}
}

// TestCloseWithStatusRefusesReservedCodes: a code RFC 6455 reserves or
// that is out of range never reaches the wire; the frame carries 1002
// and the caller learns it asked for something illegal.
func TestCloseWithStatusRefusesReservedCodes(t *testing.T) {
	for _, code := range []uint16{0, 999, 1004, 1005, 1006, 1015, 5000} {
		synctest.Test(t, func(t *testing.T) {
			out := &bytes.Buffer{}
			conn := &WebSocketConn{
				conn:       &nopConn{r: bytes.NewReader(nil), w: out},
				sendBuffer: make(chan wsMessage, 1),
				closed:     make(chan struct{}),
				peerClosed: make(chan struct{}),
				config:     WSConfig{ReadLimit: 1 << 20},
			}
			err := conn.CloseWithStatus(code, "x")
			if err == nil {
				t.Fatalf("code %d: want an error", code)
			}
			if got := out.Bytes(); len(got) < 4 || got[2] != 0x03 || got[3] != 0xEA {
				t.Fatalf("code %d: frame %x, want close code 1002", code, got)
			}
		})
	}
}

// Property: Unregister stops the close watcher Connect started, and a
// connection connected again (a role change) keeps one watcher. The
// watcher used to wait for the connection to close and nothing else,
// so each Connect of a live connection left one more goroutine behind.
func TestStateChannelUnregisterStopsCloseWatcher(t *testing.T) {
	src := newBannerSource()
	c := NewStateChannel[string, bannerState, bannerEvent](src)
	go c.Run()
	defer c.Stop()
	conn := newChannelConn(4)

	runtime.GC()
	base := runtime.NumGoroutine()
	for range 200 {
		c.Connect("admin", conn)
		recvEnvelope(t, conn)
		c.Connect("viewer", conn) // role change: no second watcher
		recvEnvelope(t, conn)
		c.Unregister(conn)
	}
	if grew := goroutineGrowth(base, 20); grew > 20 {
		t.Fatalf("200 connect/unregister cycles on one live conn left %d goroutines behind", grew)
	}
}
