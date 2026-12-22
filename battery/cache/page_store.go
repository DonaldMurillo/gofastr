package cache

import (
	"context"
	"strconv"
	"sync"
	"time"
)

// runningPages counts the GETs being answered, by cache and page key, across
// every middleware in the process, so that an eviction reaches them: a GET
// that started before a write may have read what the write replaced.
var runningPages = struct {
	sync.Mutex
	m map[string]*runningPage
}{m: map[string]*runningPage{}}

type runningPage struct {
	gets    int
	evicted bool
}

type pageStore struct {
	cache Cache
	scope string
}

func newPageStore(c Cache) pageStore {
	scope, ok := cacheFlightKey(c, "")
	if !ok {
		scope = "alone:" + strconv.FormatUint(aloneFills.Add(1), 10) + ":"
	}
	return pageStore{cache: c, scope: scope}
}

// evict marks the running GETs before it deletes, so an old page is either
// not stored or stored in time to be deleted.
func (s pageStore) evict(keys []string) {
	runningPages.Lock()
	for _, key := range keys {
		if page := runningPages.m[s.scope+key]; page != nil {
			page.evicted = true
			delete(runningPages.m, s.scope+key)
		}
	}
	runningPages.Unlock()
	for _, key := range keys {
		s.drop(key)
	}
}

func (s pageStore) drop(key string) {
	//gofastr:allow(discardmutator) the handler already answered; a failed eviction leaves the entry to its TTL, as before this eviction existed
	_ = s.cache.Delete(context.Background(), key)
}

// pageFill is one GET's claim to store its page.
type pageFill struct {
	pageStore
	key  string
	page *runningPage
}

// begin is called before the handler reads anything, and end when it is done.
func (s pageStore) begin(key string) pageFill {
	runningPages.Lock()
	defer runningPages.Unlock()
	page := runningPages.m[s.scope+key]
	if page == nil {
		page = &runningPage{}
		runningPages.m[s.scope+key] = page
	}
	page.gets++
	return pageFill{pageStore: s, key: key, page: page}
}

func (f pageFill) end() {
	runningPages.Lock()
	defer runningPages.Unlock()
	f.page.gets--
	if f.page.gets == 0 && runningPages.m[f.scope+f.key] == f.page {
		delete(runningPages.m, f.scope+f.key)
	}
}

func (f pageFill) evicted() bool {
	runningPages.Lock()
	defer runningPages.Unlock()
	return f.page.evicted
}

func (f pageFill) store(vary []string, response cachedResponse, ttl time.Duration) {
	if f.evicted() {
		return
	}
	storeResponse(f.cache, f.key, vary, response, ttl)
	if f.evicted() {
		f.drop(f.key)
	}
}
