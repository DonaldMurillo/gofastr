package stream

import "sync"

// connSet is the registration Hub and StateChannel share: each connection
// with a value, a close watcher that ends with its registration, and a
// closeAll that refuses later registrations.
type connSet[V any] struct {
	mu      sync.RWMutex
	conns   map[*WebSocketConn]V
	watched map[*WebSocketConn]chan struct{}
	stop    <-chan struct{}
}

func newConnSet[V any](stop <-chan struct{}) connSet[V] {
	return connSet[V]{
		conns:   make(map[*WebSocketConn]V),
		watched: make(map[*WebSocketConn]chan struct{}),
		stop:    stop,
	}
}

// put registers conn with v, or sets v when replace is true and conn is
// already registered; it reports false after closeAll.
func (s *connSet[V]) put(conn *WebSocketConn, v V, replace bool) bool {
	s.mu.Lock()
	if s.conns == nil {
		s.mu.Unlock()
		return false
	}
	if _, ok := s.conns[conn]; ok && !replace {
		s.mu.Unlock()
		return true
	}
	s.conns[conn] = v
	var watch chan struct{}
	if _, ok := s.watched[conn]; !ok {
		watch = make(chan struct{})
		s.watched[conn] = watch
	}
	s.mu.Unlock()
	if watch != nil {
		go func() {
			select {
			case <-conn.Closed():
				s.remove(conn)
			case <-watch:
			case <-s.stop:
			}
		}()
	}
	return true
}

// remove drops conn and ends its close watcher without closing conn.
func (s *connSet[V]) remove(conn *WebSocketConn) {
	s.mu.Lock()
	delete(s.conns, conn)
	if watch, ok := s.watched[conn]; ok {
		close(watch)
		delete(s.watched, conn)
	}
	s.mu.Unlock()
}

// closeAll closes every registered connection and refuses later puts.
func (s *connSet[V]) closeAll() {
	s.mu.Lock()
	conns := make([]*WebSocketConn, 0, len(s.conns))
	for conn := range s.conns {
		conns = append(conns, conn)
	}
	s.conns = nil
	s.mu.Unlock()
	for _, conn := range conns {
		go conn.Close()
	}
}

func (s *connSet[V]) count() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.conns)
}
