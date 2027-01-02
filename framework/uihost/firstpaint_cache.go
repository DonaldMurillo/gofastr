package uihost

import (
	"cmp"
	"hash/maphash"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sync/singleflight"
)

// FirstPaintCacheMode controls retention of component CSS prepared for full documents.
type FirstPaintCacheMode uint8

const (
	// FirstPaintCacheAdaptive is the default. It learns recurring combinations,
	// retaining up to 256 full bundles and 256 subsets.
	FirstPaintCacheAdaptive FirstPaintCacheMode = iota
	// FirstPaintCacheFixed retains the first 256 bundles and 256 subsets.
	FirstPaintCacheFixed
	// FirstPaintCacheCompact uses adaptive admission with 64 entries of each kind.
	FirstPaintCacheCompact
	// FirstPaintCacheOff shares in-flight builds only. CSS can still be inlined.
	FirstPaintCacheOff
)

const defaultFirstPaintCacheBytes = 16 << 20

// FirstPaintCacheConfig configures the per-host bundle and subset caches.
// The zero value selects adaptive admission, a 16 MiB byte budget and no
// timed expiry.
type FirstPaintCacheConfig struct {
	Mode FirstPaintCacheMode
	// MaxBytes limits estimated retained payload bytes across both caches.
	// Zero selects 16 MiB in every mode; math.MaxInt64 leaves only the entry
	// limits. This is not a process memory limit.
	MaxBytes int64
	// IdleTTL expires unused entries even without traffic. Zero disables timed expiry.
	IdleTTL time.Duration
}

// WithFirstPaintCache configures component CSS reuse without changing inline
// eligibility. It panics on unknown modes, negative budgets or negative TTLs.
func WithFirstPaintCache(cfg FirstPaintCacheConfig) Option {
	if cfg.Mode > FirstPaintCacheOff || cfg.MaxBytes < 0 || cfg.IdleTTL < 0 {
		panic("uihost: invalid first-paint cache mode, byte budget or idle TTL")
	}
	return func(ds *UIHost) { ds.firstPaint.config = cfg }
}

func (cfg FirstPaintCacheConfig) byteBudget() int64 {
	return cmp.Or(cfg.MaxBytes, defaultFirstPaintCacheBytes)
}

type paintStore struct {
	cfg           FirstPaintCacheConfig
	flights       singleflight.Group
	mu            sync.RWMutex
	full, subsets paintIndex
	bytes         int64
	seq           uint64
	timer         *time.Timer
}

type paintIndex struct {
	entries map[subsetKey]*paintEntry
	history *paintHistory
}

type paintEntry struct {
	block bundleBlock
	used  time.Time
	seq   uint64
	tick  uint64
	size  int64
}

// paintWindow is the adaptive admission/aging window for the default 256-entry
// cache (16x capacity so Zipf tails stay warm). Compact mode scales it down
// proportionally to its 64-entry capacity.
const paintWindow = 4096

type paintHistory struct {
	seed   maphash.Seed
	recent []uint64
	counts map[uint64]int
	tick   uint64
}

func (h *paintHistory) observe(key subsetKey) {
	w := uint64(len(h.recent))
	pos := h.tick % w
	if h.tick >= w {
		old := h.recent[pos]
		h.counts[old]--
		if h.counts[old] == 0 {
			delete(h.counts, old)
		}
	}
	sum := maphash.Comparable(h.seed, key)
	h.tick++
	h.recent[pos] = sum
	h.counts[sum]++
}

func (c *paintStore) window() uint64 {
	if c.cfg.Mode == FirstPaintCacheCompact {
		return paintWindow / 4
	}
	return paintWindow
}

func (c *firstPaintCache) blocks() *paintStore {
	c.storeOnce.Do(func() { c.store = &paintStore{cfg: c.config} })
	return c.store
}

func (c *paintStore) index(key subsetKey) *paintIndex {
	if key.present == "" {
		return &c.full
	}
	return &c.subsets
}

func (c *paintStore) get(key subsetKey, build func() bundleBlock) bundleBlock {
	if cached := c.lookup(key, true); cached != nil {
		return cached.block
	}
	return c.load(key, build)
}

func (c *paintStore) load(key subsetKey, build func() bundleBlock) bundleBlock {
	// Version and the binary presence mask cannot contain '|'. Keep the
	// possibly long list of names last so the key is unambiguous.
	id := key.version + "|" + key.present + "|" + key.names
	var retry bool
	v, _, shared := c.flights.Do(id, func() (any, error) {
		// Another flight may have published between the lookup and Do.
		if prior := c.lookup(key, false); prior != nil {
			return prior.block, nil
		}
		block := build()
		if c.cfg.Mode != FirstPaintCacheOff {
			retry = c.put(key, block)
		}
		return block, nil
	})
	block := v.(bundleBlock)
	// A waiter can record the second use after put but before Do closes
	// the flight. Only the builder retries, once all waiters are known.
	if shared && retry {
		c.put(key, block)
	}
	return block
}

func (c *paintStore) lookup(key subsetKey, record bool) *paintEntry {
	if c.cfg.Mode == FirstPaintCacheOff {
		return nil
	}
	if (c.cfg.Mode == FirstPaintCacheFixed || !record) && c.cfg.IdleTTL == 0 {
		c.mu.RLock()
		e := c.index(key).entries[key]
		c.mu.RUnlock()
		return e
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	idx := c.index(key)
	if record && c.cfg.Mode != FirstPaintCacheFixed {
		c.observeLookupLocked(idx, key)
	}
	e := idx.entries[key]
	if e == nil || (idx.history == nil && c.cfg.IdleTTL == 0) {
		return e
	}
	if !c.touchEntryLocked(idx, key, e) {
		return nil
	}
	return e
}

func (c *paintStore) observeLookupLocked(idx *paintIndex, key subsetKey) {
	if idx.history == nil {
		idx.history = &paintHistory{
			seed:   maphash.MakeSeed(),
			recent: make([]uint64, c.window()),
			counts: make(map[uint64]int),
		}
	}
	idx.history.observe(key)
	if idx.history.tick%(uint64(len(idx.history.recent))/2) == 0 {
		c.trim(idx)
	}
}

func (c *paintStore) touchEntryLocked(idx *paintIndex, key subsetKey, e *paintEntry) bool {
	if c.cfg.IdleTTL > 0 {
		now := time.Now()
		if now.Sub(e.used) >= c.cfg.IdleTTL {
			c.remove(idx, key)
			return false
		}
		e.used = now
	}
	c.seq++
	e.seq = c.seq
	if idx.history != nil {
		e.tick = idx.history.tick
	}
	return true
}

func (c *paintStore) trim(idx *paintIndex) {
	w := uint64(len(idx.history.recent))
	for k, e := range idx.entries {
		if idx.history.tick-e.tick > w {
			c.remove(idx, k)
		}
	}
}

func (c *paintStore) remove(idx *paintIndex, key subsetKey) {
	c.bytes -= idx.entries[key].size
	delete(idx.entries, key)
}

// put reports whether admission was deferred for lack of a second use.
func (c *paintStore) put(key subsetKey, block bundleBlock) bool {
	size := paintBytes(key, block)
	if size > c.cfg.byteBudget() {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	idx := c.index(key)
	if h := idx.history; h != nil && h.counts[maphash.Comparable(h.seed, key)] < 2 {
		return true
	}
	if idx.entries[key] != nil || !c.makeRoom(idx, size) {
		return false
	}
	if idx.entries == nil {
		idx.entries = make(map[subsetKey]*paintEntry)
	}
	c.seq++
	e := &paintEntry{block: block, seq: c.seq, size: size}
	if c.cfg.IdleTTL > 0 {
		e.used = time.Now()
	}
	if idx.history != nil {
		e.tick = idx.history.tick
	}
	idx.entries[key] = e
	c.bytes += size
	if c.cfg.IdleTTL > 0 && c.timer == nil {
		c.timer = time.AfterFunc(c.cfg.IdleTTL, c.expire)
	}
	return false
}

func (c *paintStore) makeRoom(idx *paintIndex, size int64) bool {
	limit := maxCachedBundles
	if c.cfg.Mode == FirstPaintCacheCompact {
		limit = 64
	}
	if c.cfg.Mode == FirstPaintCacheFixed {
		return len(idx.entries) < limit && size <= c.cfg.byteBudget()-c.bytes
	}
	if len(idx.entries) >= limit {
		c.evict(idx)
	}
	for size > c.cfg.byteBudget()-c.bytes {
		c.evict(&c.full, &c.subsets)
	}
	return true
}

func (c *paintStore) evict(indexes ...*paintIndex) {
	var victim subsetKey
	var oldest *paintEntry
	for _, idx := range indexes {
		for key, e := range idx.entries {
			if oldest == nil || e.seq < oldest.seq {
				victim, oldest = key, e
			}
		}
	}
	c.remove(c.index(victim), victim)
}

func (c *paintStore) expire() {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	var next time.Time
	for _, idx := range []*paintIndex{&c.full, &c.subsets} {
		for key, e := range idx.entries {
			deadline := e.used.Add(c.cfg.IdleTTL)
			if !deadline.After(now) {
				c.remove(idx, key)
			} else if next.IsZero() || deadline.Before(next) {
				next = deadline
			}
		}
	}
	if next.IsZero() {
		c.timer = nil
		return
	}
	c.timer.Reset(time.Until(next))
}

func paintBytes(key subsetKey, b bundleBlock) int64 {
	n := int(unsafe.Sizeof(paintEntry{}) + unsafe.Sizeof(key))
	n += len(b.key.version) + len(key.names) + len(key.version) + len(key.present) + len(b.hash) + len(b.href) + len(b.fullURL)
	n += max(len(b.body), len(b.tagHTML)) + cap(b.tagFlate) + cap(b.behaviorMask)
	n += (cap(b.names) + cap(b.droppable)) * int(unsafe.Sizeof(""))
	n += len(b.droppableIdx) * int(unsafe.Sizeof("")+unsafe.Sizeof(int(0)))
	if b.prunePlan != nil {
		n += paintRuleBytes(b.prunePlan.roots)
	}
	return int64(n)
}

func paintRuleBytes(nodes []cssRuleNode) int {
	n := cap(nodes) * int(unsafe.Sizeof(cssRuleNode{}))
	for _, node := range nodes {
		n += cap(node.branches) * int(unsafe.Sizeof([]uint64{}))
		for _, bits := range node.branches {
			n += cap(bits) * 8
		}
		n += paintRuleBytes(node.children)
	}
	return n
}
