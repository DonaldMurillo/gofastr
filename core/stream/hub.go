package stream

import (
	"sync/atomic"
)

// Hub holds a set of WebSocket connections and broadcasts to them.
type Hub struct {
	conns     connSet[struct{}]
	broadcast chan wsMessage
	stop      chan struct{}
	stopped   atomic.Bool
}

// NewHub creates a new Hub.
func NewHub() *Hub {
	stop := make(chan struct{})
	return &Hub{
		conns:     newConnSet[struct{}](stop),
		broadcast: make(chan wsMessage, 64),
		stop:      stop,
	}
}

// Run is the hub's broadcast loop; run it in a goroutine until Stop.
func (h *Hub) Run() {
	for {
		select {
		case <-h.stop:
			h.conns.closeAll()
			return

		case msg := <-h.broadcast:
			h.conns.mu.RLock()
			for conn := range h.conns.conns {
				select {
				case <-conn.Closed():
					continue
				default:
				}
				select {
				case <-conn.Closed():
				case conn.sendBuffer <- msg:
				default:
				}
			}
			h.conns.mu.RUnlock()
		}
	}
}

// Register adds a connection until it closes; a no-op after Stop.
func (h *Hub) Register(conn *WebSocketConn) {
	if h.stopped.Load() {
		return
	}
	h.conns.put(conn, struct{}{}, false)
}

// Unregister removes a connection without closing it.
func (h *Hub) Unregister(conn *WebSocketConn) {
	h.conns.remove(conn)
}

// Broadcast queues a text message for every connection without blocking;
// a full queue drops it. It returns ErrInvalidUTF8, sending nothing, for
// msg that is not valid UTF-8.
func (h *Hub) Broadcast(msg []byte) error {
	m, err := textMessage(msg)
	if err != nil {
		return err
	}
	h.send(m)
	return nil
}

// BroadcastBinary is Broadcast for a binary message, with no UTF-8 check.
func (h *Hub) BroadcastBinary(msg []byte) {
	h.send(wsMessage{opcode: wsopcodeBinary, data: msg})
}

// BroadcastWait is Broadcast that blocks while the hub's queue is full.
func (h *Hub) BroadcastWait(msg []byte) error {
	m, err := textMessage(msg)
	if err != nil {
		return err
	}
	h.sendWait(m)
	return nil
}

// BroadcastBinaryWait is BroadcastWait for a binary message.
func (h *Hub) BroadcastBinaryWait(msg []byte) {
	h.sendWait(wsMessage{opcode: wsopcodeBinary, data: msg})
}

func (h *Hub) send(m wsMessage) {
	if h.stopped.Load() {
		return
	}
	select {
	case h.broadcast <- m:
	case <-h.stop:
	default:
	}
}

func (h *Hub) sendWait(m wsMessage) {
	if h.stopped.Load() {
		return
	}
	select {
	case h.broadcast <- m:
	case <-h.stop:
	}
}

// Stop stops the hub and closes all registered connections.
func (h *Hub) Stop() {
	if h.stopped.CompareAndSwap(false, true) {
		close(h.stop)
		h.conns.closeAll()
	}
}

// Count returns the number of active connections.
func (h *Hub) Count() int {
	return h.conns.count()
}
