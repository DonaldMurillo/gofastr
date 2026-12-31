package uihost

import (
	"container/list"
	"net/http"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

const maxSharedBytes = 64 << 20

type sharedEntry struct {
	key     string
	tags    []string
	expires time.Time

	// why is set on an entry that only records that the page is rendered per visitor.
	why string

	body            string
	flate           []byte
	crc             uint32
	etag            string
	header          http.Header
	styles, scripts []string
}

// tagOverhead is about what the slot in tags and the two map entries in byTag cost for one tag.
const tagOverhead = 256

func (e *sharedEntry) size() int64 {
	n := len(e.body) + len(e.flate) + len(e.key) + 1024
	for _, list := range [][]string{e.styles, e.scripts} {
		for _, s := range list {
			n += len(s)
		}
	}
	for _, t := range e.tags {
		n += len(t) + tagOverhead
	}
	return int64(n)
}

type sharedRender struct {
	key  string
	seen map[string]bool
	all  bool
}

func (r *sharedRender) hit(tags []string) bool {
	return r.all || slices.ContainsFunc(tags, func(t string) bool { return r.seen[t] })
}

type sharedStore struct {
	flights singleflight.Group

	mu      sync.Mutex
	entries map[string]*list.Element
	lru     list.List
	byTag   map[string]map[*list.Element]struct{}
	bytes   int64
	renders map[*sharedRender]struct{}
}

func (s *sharedStore) get(key string, now time.Time) *sharedEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	el, ok := s.entries[key]
	if !ok {
		return nil
	}
	e := el.Value.(*sharedEntry)
	if !now.Before(e.expires) {
		s.removeLocked(el)
		return nil
	}
	s.lru.MoveToFront(el)
	return e
}

// build runs render once for everyone who asks for key while it runs, and keeps what it returns. It
// reports overtaken, and keeps nothing, when a bust during the render named one of the entry's tags.
func (s *sharedStore) build(key string, render func() *sharedEntry) (e *sharedEntry, overtaken bool) {
	type result struct {
		e         *sharedEntry
		overtaken bool
	}
	// Ended only once Do has let go of the call: a bust in between must still forget it.
	var r *sharedRender
	defer func() { s.end(r) }()
	v, _, _ := s.flights.Do(key, func() (any, error) {
		r = s.begin(key)
		var res result
		res.e = render()
		res.overtaken = !s.keep(r, res.e)
		return res, nil
	})
	res := v.(result)
	return res.e, res.overtaken
}

func (s *sharedStore) begin(key string) *sharedRender {
	r := &sharedRender{key: key, seen: map[string]bool{}}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.renders == nil {
		s.renders = map[*sharedRender]struct{}{}
	}
	s.renders[r] = struct{}{}
	return r
}

func (s *sharedStore) end(r *sharedRender) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.renders, r)
}

// keep stores e and reports true, or false when a bust since r began named one of e's tags.
func (s *sharedStore) keep(r *sharedRender, e *sharedEntry) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e == nil {
		return true
	}
	if r.hit(e.tags) {
		return false
	}
	s.putLocked(e)
	return true
}

func (s *sharedStore) putLocked(e *sharedEntry) {
	if e.size() > maxSharedBytes/4 {
		return
	}
	if s.entries == nil {
		s.entries, s.byTag = map[string]*list.Element{}, map[string]map[*list.Element]struct{}{}
	}
	if old, ok := s.entries[e.key]; ok {
		s.removeLocked(old)
	}
	el := s.lru.PushFront(e)
	s.entries[e.key] = el
	s.bytes += e.size()
	for _, t := range e.tags {
		if s.byTag[t] == nil {
			s.byTag[t] = map[*list.Element]struct{}{}
		}
		s.byTag[t][el] = struct{}{}
	}
	for s.bytes > maxSharedBytes {
		s.removeLocked(s.lru.Back())
	}
}

func (s *sharedStore) removeLocked(el *list.Element) {
	e := s.lru.Remove(el).(*sharedEntry)
	delete(s.entries, e.key)
	s.bytes -= e.size()
	for _, t := range e.tags {
		if delete(s.byTag[t], el); len(s.byTag[t]) == 0 {
			delete(s.byTag, t)
		}
	}
}

// bust drops every entry with one of tags, or every entry, and marks the renders that are running.
func (s *sharedStore) bust(tags []string, all bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if all {
		for s.lru.Len() > 0 {
			s.removeLocked(s.lru.Back())
		}
	}
	for _, t := range tags {
		for el := range s.byTag[t] {
			s.removeLocked(el)
		}
	}
	for r := range s.renders {
		r.all = r.all || all
		for _, t := range tags {
			r.seen[t] = true
		}
		// A visitor who arrives from now on starts a render of its own.
		s.flights.Forget(r.key)
	}
}
