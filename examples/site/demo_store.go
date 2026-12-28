package main

import (
	"container/list"
	"sync"
	"time"
)

type demoEntry struct {
	key      string
	val      *demoState
	lastSeen time.Time
}

type demoSessionStore struct {
	mu    sync.Mutex
	items map[string]*list.Element
	order *list.List
	max   int
	ttl   time.Duration
	clock func() time.Time
	stop  chan struct{}
}

func newDemoSessionStoreBare(max int, ttl time.Duration) *demoSessionStore {
	return &demoSessionStore{
		items: make(map[string]*list.Element), order: list.New(),
		max: max, ttl: ttl, clock: time.Now, stop: make(chan struct{}),
	}
}

func newDemoSessionStore(max int, ttl time.Duration) *demoSessionStore {
	s := newDemoSessionStoreBare(max, ttl)
	if ttl > 0 {
		go s.janitor(ttl / 2)
	}
	return s
}

func (s *demoSessionStore) touchLocked(el *list.Element) *demoState {
	e := el.Value.(*demoEntry)
	e.lastSeen = s.clock()
	s.order.MoveToFront(el)
	return e.val
}

func (s *demoSessionStore) getOrCreate(key string) *demoState {
	s.mu.Lock()
	defer s.mu.Unlock()
	if el, ok := s.items[key]; ok {
		return s.touchLocked(el)
	}
	e := &demoEntry{key: key, val: seedDemoState(), lastSeen: s.clock()}
	s.items[key] = s.order.PushFront(e)
	if s.max > 0 {
		for len(s.items) > s.max {
			el := s.order.Back()
			if el == nil {
				break
			}
			s.order.Remove(el)
			delete(s.items, el.Value.(*demoEntry).key)
		}
	}
	return e.val
}

func (s *demoSessionStore) get(key string) (*demoState, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	el, ok := s.items[key]
	if !ok {
		return nil, false
	}
	return s.touchLocked(el), true
}

func (s *demoSessionStore) clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.items = make(map[string]*list.Element)
	s.order.Init()
}

func (s *demoSessionStore) length() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.items)
}

func (s *demoSessionStore) sweepExpired() {
	if s.ttl <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cutoff := s.clock().Add(-s.ttl)
	for el := s.order.Back(); el != nil; {
		prev := el.Prev()
		e := el.Value.(*demoEntry)
		if e.lastSeen.After(cutoff) {
			break
		}
		s.order.Remove(el)
		delete(s.items, e.key)
		el = prev
	}
}

func (s *demoSessionStore) janitor(every time.Duration) {
	t := time.NewTicker(max(every, time.Second))
	defer t.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-t.C:
			s.sweepExpired()
		}
	}
}
