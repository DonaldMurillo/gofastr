package stream

import (
	"math/rand/v2"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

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
	return &hubModel{
		conns:      conns,
		registered: map[int]bool{},
		closed:     map[int]bool{},
	}
}

func connIsClosed(c *WebSocketConn) bool {
	select {
	case <-c.Closed():
		return true
	default:
		return false
	}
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
			t.Fatalf("Broadcast valid UTF-8 failed: %v", err)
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
		t.Fatalf("Count() = %d, model registered = %d (stopped=%v)", got, len(m.registered), m.stopped)
	}
	h.conns.mu.RLock()
	connsNil := h.conns.conns == nil
	connCount := len(h.conns.conns)
	watchCount := len(h.conns.watched)
	hasConn := make([]bool, len(m.conns))
	hasWatch := make([]bool, len(m.conns))
	for i, c := range m.conns {
		_, hasConn[i] = h.conns.conns[c]
		_, hasWatch[i] = h.conns.watched[c]
	}
	h.conns.mu.RUnlock()

	if m.stopped && !connsNil {
		t.Fatal("after Stop, connSet.conns must be nil")
	}
	if !m.stopped && (connCount != len(m.registered) || watchCount != len(m.registered)) {
		t.Fatalf("conn/watcher mismatch: conns=%d watched=%d model=%d", connCount, watchCount, len(m.registered))
	}
	for i, c := range m.conns {
		if hasConn[i] != m.registered[i] {
			t.Fatalf("conn[%d] registered=%v, model=%v", i, hasConn[i], m.registered[i])
		}
		if !m.stopped && hasWatch[i] != m.registered[i] {
			t.Fatalf("conn[%d] watched=%v, model=%v", i, hasWatch[i], m.registered[i])
		}
		if connIsClosed(c) != m.closed[i] {
			t.Fatalf("conn[%d] closed=%v, model=%v (stopped=%v)", i, connIsClosed(c), m.closed[i], m.stopped)
		}
	}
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
			t.Fatal("Broadcast blocked when hub queue (64) was full")
		}
		go h.Run()
		defer func() {
			h.Stop()
			synctest.Wait()
			time.Sleep(2 * time.Second)
		}()
		synctest.Wait()

		slow := newChannelConn(1)
		slow.sendBuffer <- wsMessage{opcode: wsopcodeText, data: []byte("full")}
		fast := newChannelConn(16)
		h.Register(slow)
		h.Register(fast)
		synctest.Wait()

		for range 5 {
			if err := h.Broadcast([]byte("live")); err != nil {
				t.Fatalf("Broadcast failed: %v", err)
			}
		}
		synctest.Wait()
		if got := len(fast.sendBuffer); got != 5 {
			t.Fatalf("fast peer received %d messages behind full slow conn, want 5", got)
		}
		if got := string((<-slow.sendBuffer).data); got != "full" {
			t.Fatalf("slow peer queued message = %q, want original %q", got, "full")
		}
	})
}

func checkConnSetWatcherExitsWithoutStop(t *testing.T) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		stop := make(chan struct{})
		cs := newConnSet[struct{}](stop)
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
			t.Fatalf("connSet.count() = %d after removing all, want 0", cs.count())
		}
	})
}

func checkHubConcurrentBursts(t *testing.T) {
	t.Helper()
	for range 24 {
		runHubConcurrentBurst(t)
	}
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
			wg.Add(1)
			go func(idx int, conn *WebSocketConn) {
				defer wg.Done()
				h.Register(conn)
				_ = h.Broadcast([]byte("race"))
				if idx%2 == 0 {
					h.Unregister(conn)
				}
			}(i, c)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.Stop()
		}()
		wg.Wait()
		synctest.Wait()
		time.Sleep(2 * time.Second)
		assertHubStoppedClean(t, h)
	})
}

func assertHubStoppedClean(t *testing.T, h *Hub) {
	t.Helper()
	if h.Count() != 0 {
		t.Fatalf("after concurrent Stop, Count() = %d, want 0", h.Count())
	}
	h.conns.mu.RLock()
	connsNil := h.conns.conns == nil
	h.conns.mu.RUnlock()
	if !connsNil {
		t.Fatal("after concurrent Stop, connSet.conns must be nil")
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
			t.Fatalf("Stop without Run left Count()=%d closed=%v, want 0 and true", h.Count(), connIsClosed(before))
		}
		after := newChannelConn(2)
		h.Register(after)
		if h.Count() != 0 {
			t.Fatalf("Register after Stop without Run left Count() = %d, want 0", h.Count())
		}
		if err := h.Broadcast([]byte("after-stop")); err != nil {
			t.Fatalf("Broadcast after Stop returned error: %v", err)
		}
		if got := len(h.broadcast); got != 0 {
			t.Fatalf("Broadcast after Stop enqueued %d messages, want 0", got)
		}
		if got := len(after.sendBuffer); got != 0 {
			t.Fatalf("Broadcast after Stop delivered %d frames, want 0", got)
		}
	})
}

func TestModelHubConnSetLifecycle(t *testing.T) {
	checkHubStopWithoutRun(t)
	checkHubNonBlockingQueueAndSlowConn(t)
	checkConnSetWatcherExitsWithoutStop(t)
	checkHubConcurrentBursts(t)
	for seed := uint64(1); seed <= 120; seed++ {
		runHubModelTrace(t, seed)
	}
}
