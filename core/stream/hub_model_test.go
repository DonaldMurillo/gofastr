package stream

import (
	"math/rand/v2"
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
			idx := rng.IntN(len(m.conns))
			switch {
			case r < 30:
				m.step(t, h, actRegister, idx)
			case r < 50:
				m.step(t, h, actUnregister, idx)
			case r < 68:
				m.step(t, h, actCloseConn, idx)
			case r < 90:
				m.step(t, h, actBroadcast, idx)
			default:
				m.step(t, h, actStop, idx)
			}
		}
		m.step(t, h, actStop, 0)
		time.Sleep(2 * time.Second)
	})
}

func TestModelHubConnSetLifecycle(t *testing.T) {
	for seed := uint64(1); seed <= 120; seed++ {
		runHubModelTrace(t, seed)
	}
}
