package uihost

import (
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"unsafe"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
)

func checkPaintCounts(t *testing.T, ds *UIHost, full, sub int) {
	t.Helper()
	c := ds.firstPaint.blocks()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.full.entries) != full || len(c.subsets.entries) != sub {
		t.Fatalf("cached %d/%d, want %d/%d", len(c.full.entries), len(c.subsets.entries), full, sub)
	}
}

func TestFirstPaintCacheModes(t *testing.T) {
	registry.IsolateForTest(t)
	s := heavySubsetStyle(t, "fui-used")
	for _, tc := range []struct {
		name          string
		cfg           FirstPaintCacheConfig
		first, second int
	}{
		{"zero", FirstPaintCacheConfig{}, 0, 1},
		{"fixed", FirstPaintCacheConfig{Mode: FirstPaintCacheFixed}, 1, 1},
		{"adaptive", FirstPaintCacheConfig{Mode: FirstPaintCacheAdaptive}, 0, 1},
		{"compact", FirstPaintCacheConfig{Mode: FirstPaintCacheCompact}, 0, 1},
		{"off", FirstPaintCacheConfig{Mode: FirstPaintCacheOff}, 0, 0},
		{"too small", FirstPaintCacheConfig{MaxBytes: 1}, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := newClassPageHost(s, "fui-used")
			WithFirstPaintCache(tc.cfg)(ds)
			for _, want := range []int{tc.first, tc.second} {
				w := servePage(t, ds, "/")
				if !subsetBundleRe.MatchString(w.Body.String()) {
					t.Fatal("cache policy changed inlining")
				}
				checkPaintCounts(t, ds, want, want)
			}
		})
	}
}

func TestFirstPaintIdleExpiry(t *testing.T) {
	registry.IsolateForTest(t)
	s := heavySubsetStyle(t, "fui-used")
	ds := newClassPageHost(s, "fui-used")
	WithFirstPaintCache(FirstPaintCacheConfig{IdleTTL: time.Minute})(ds)
	synctest.Test(t, func(t *testing.T) {
		ds.planFirstPaint([]string{s.Name()}, `<i class="fui-used"></i>`)
		checkPaintCounts(t, ds, 0, 0)
		for range 2 {
			ds.planFirstPaint([]string{s.Name()}, `<i class="fui-used"></i>`)
			time.Sleep(40 * time.Second)
			synctest.Wait()
			checkPaintCounts(t, ds, 1, 1)
		}
		time.Sleep(21 * time.Second)
		synctest.Wait()
		checkPaintCounts(t, ds, 0, 0)
	})
}

func TestFirstPaintInvalidPolicy(t *testing.T) {
	for _, cfg := range []FirstPaintCacheConfig{{Mode: 255}, {MaxBytes: -1}, {IdleTTL: -1}} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("accepted invalid configuration %+v", cfg)
				}
			}()
			WithFirstPaintCache(cfg)
		}()
	}
}

func paintTestKey(n int) subsetKey {
	return subsetKey{bundleKey: bundleKey{names: strconv.Itoa(n), version: "v"}}
}

func TestFirstPaintAdaptiveWindow(t *testing.T) {
	c := paintStore{cfg: FirstPaintCacheConfig{Mode: FirstPaintCacheAdaptive}}
	load := func(i int) {
		key := paintTestKey(i)
		c.get(key, func() bundleBlock { return bundleBlock{key: key.bundleKey, ok: true} })
	}
	load(1)
	load(1)
	hot := c.full.entries[paintTestKey(1)]
	load(2)
	for range 2 * paintWindow {
		load(1)
	}
	load(2)
	if len(c.full.entries) != 1 || hot == nil || c.full.entries[paintTestKey(1)] != hot {
		t.Fatal("history retained a stale first observation or evicted a hot entry")
	}
	load(2)
	for range paintWindow / 2 {
		load(1)
	}
	if c.full.entries[paintTestKey(2)] == nil {
		t.Fatal("the first sweep after admission removed a recent entry")
	}
	for i := range 2 * paintWindow {
		load(i + 3)
	}
	if len(c.full.entries) != 0 || len(c.full.history.counts) > paintWindow {
		t.Fatal("one-time scans filled the cache or retained inactive entries")
	}
}

func TestFirstPaintCacheLimits(t *testing.T) {
	for _, tc := range []struct {
		mode  FirstPaintCacheMode
		limit int
	}{
		{FirstPaintCacheFixed, 256}, {FirstPaintCacheAdaptive, 256}, {FirstPaintCacheCompact, 64},
	} {
		c := paintStore{cfg: FirstPaintCacheConfig{Mode: tc.mode}}
		for i := range tc.limit + 1 {
			key := paintTestKey(i)
			for range 2 {
				c.get(key, func() bundleBlock { return bundleBlock{key: key.bundleKey} })
				sub := key
				sub.present = "01"
				c.get(sub, func() bundleBlock { return bundleBlock{key: key.bundleKey} })
			}
		}
		latest := paintTestKey(tc.limit)
		for _, idx := range []*paintIndex{&c.full, &c.subsets} {
			if len(idx.entries) != tc.limit {
				t.Fatalf("mode %d retained %d entries", tc.mode, len(idx.entries))
			}
			if (idx.entries[latest] != nil) != (tc.mode != FirstPaintCacheFixed) {
				t.Fatalf("mode %d replacement policy", tc.mode)
			}
			latest.present = "01"
		}
	}
}

func TestFirstPaintSharedByteBudget(t *testing.T) {
	k := paintTestKey(1)
	sub := k
	sub.present = "01"
	block := bundleBlock{key: k.bundleKey, inlineBlock: inlineBlock{body: "css", tagFlate: make([]byte, 10, 512)}}
	limit := paintBytes(sub, block)
	if limit < 512 {
		t.Fatal("missing deflate buffer capacity")
	}
	c := paintStore{cfg: FirstPaintCacheConfig{Mode: FirstPaintCacheAdaptive, MaxBytes: limit}}
	for _, key := range []subsetKey{k, sub} {
		for range 2 {
			c.get(key, func() bundleBlock { return block })
		}
	}
	if c.bytes != limit || len(c.full.entries) != 0 || len(c.subsets.entries) != 1 {
		t.Fatal("budget must be shared across full and subset entries")
	}
	big := block
	big.body = strings.Repeat("x", int(limit)+1)
	c.get(k, func() bundleBlock { return big })
	if c.bytes != limit || c.subsets.entries[sub] == nil {
		t.Fatal("oversized entry displaced a smaller one")
	}
}

// recurringPaints asks for n bundles and n subsets twice each, every one
// carrying body, and returns what the store then holds.
func recurringPaints(c *paintStore, n int, body string) (held int64, entries int) {
	for i := range 2 * n {
		full := paintTestKey(i / 2)
		sub := full
		sub.present = "01"
		block := bundleBlock{key: full.bundleKey, inlineBlock: inlineBlock{body: body}}
		c.get(full, func() bundleBlock { return block })
		c.get(sub, func() bundleBlock { return block })
	}
	return heldPaints(c)
}

func heldPaints(c *paintStore) (held int64, entries int) {
	for _, idx := range []*paintIndex{&c.full, &c.subsets} {
		entries += len(idx.entries)
		for key, e := range idx.entries {
			held += paintBytes(key, e.block)
		}
	}
	return held, entries
}

func TestFirstPaintDefaultByteBudget(t *testing.T) {
	const pages, limit = 64, int64(16 << 20)
	body := strings.Repeat("x", 512<<10)
	for name, opt := range map[string]Option{
		"unset":    func(*UIHost) {},
		"adaptive": WithFirstPaintCache(FirstPaintCacheConfig{}),
		"fixed":    WithFirstPaintCache(FirstPaintCacheConfig{Mode: FirstPaintCacheFixed}),
		"compact":  WithFirstPaintCache(FirstPaintCacheConfig{Mode: FirstPaintCacheCompact}),
	} {
		t.Run(name, func(t *testing.T) {
			ds := &UIHost{}
			opt(ds)
			c := ds.firstPaint.blocks()
			held, _ := recurringPaints(c, pages, body)
			if held > limit || held < limit-int64(2*len(body)) {
				t.Fatalf("held %d bytes, want just under %d", held, limit)
			}
			if held != c.bytes {
				t.Fatalf("counted %d bytes, hold %d", c.bytes, held)
			}
		})
	}
	for name, budget := range map[string]int64{"raised": 8 * limit, "entry limits only": math.MaxInt64} {
		t.Run(name, func(t *testing.T) {
			ds := &UIHost{}
			WithFirstPaintCache(FirstPaintCacheConfig{MaxBytes: budget})(ds)
			if _, entries := recurringPaints(ds.firstPaint.blocks(), pages, body); entries != 2*pages {
				t.Fatalf("a larger budget kept %d of %d entries", entries, 2*pages)
			}
		})
	}
}

// recurOnce asks for key twice, enough for adaptive admission.
func recurOnce(c *paintStore, key subsetKey, body string) {
	for range 2 {
		c.get(key, func() bundleBlock {
			return bundleBlock{key: key.bundleKey, inlineBlock: inlineBlock{body: body}}
		})
	}
}

func TestFirstPaintLargeEntryMakesRoom(t *testing.T) {
	const limit = 1 << 20
	c := &paintStore{cfg: FirstPaintCacheConfig{MaxBytes: limit}}
	small := strings.Repeat("x", 100<<10)
	for i := range 8 {
		recurOnce(c, paintTestKey(i), small)
	}
	if _, entries := heldPaints(c); entries != 8 {
		t.Fatalf("cached %d small entries, want 8", entries)
	}
	large := paintTestKey(8)
	recurOnce(c, large, strings.Repeat("x", 900<<10))
	held, entries := heldPaints(c)
	if held > limit || held != c.bytes {
		t.Fatalf("held %d bytes and counted %d, limit %d", held, c.bytes, limit)
	}
	if c.full.entries[large] == nil || entries != 2 {
		t.Fatalf("kept %d entries, want the large one and the newest small one", entries)
	}
}

func TestFirstPaintEvictsLeastRecentlyUsed(t *testing.T) {
	body := strings.Repeat("x", 1<<10)
	size := paintBytes(paintTestKey(0), bundleBlock{key: paintTestKey(0).bundleKey, inlineBlock: inlineBlock{body: body}})
	for _, tc := range []struct {
		name string
		cfg  FirstPaintCacheConfig
		fill int
	}{
		{"byte budget", FirstPaintCacheConfig{MaxBytes: 4*size + size/2}, 4},
		{"entry limit", FirstPaintCacheConfig{Mode: FirstPaintCacheCompact}, 64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := &paintStore{cfg: tc.cfg}
				use := func(i int) {
					time.Sleep(time.Second)
					recurOnce(c, paintTestKey(i), body)
				}
				for i := range tc.fill {
					use(i)
				}
				use(0)
				use(tc.fill)
				if _, entries := heldPaints(c); entries != tc.fill || c.full.entries[paintTestKey(1)] != nil {
					t.Fatalf("kept %d entries, want %d without the least recently used one", entries, tc.fill)
				}
				if c.full.entries[paintTestKey(0)] == nil || c.full.entries[paintTestKey(tc.fill)] == nil {
					t.Fatal("evicted a recently used entry")
				}
			})
		})
	}
}

func TestFirstPaintRepeatedPutCountsOnce(t *testing.T) {
	c := &paintStore{cfg: FirstPaintCacheConfig{Mode: FirstPaintCacheFixed}}
	key := paintTestKey(1)
	block := bundleBlock{key: key.bundleKey, inlineBlock: inlineBlock{body: "css"}}
	c.put(key, block)
	first := c.full.entries[key]
	c.put(key, block)
	if c.full.entries[key] != first || c.bytes != paintBytes(key, block) {
		t.Fatalf("a second put replaced the entry or counted it twice: %d bytes", c.bytes)
	}
}

func TestFirstPaintBytesCountEveryField(t *testing.T) {
	const n = 100
	text := strings.Repeat("x", n)
	key := paintTestKey(1)
	empty := paintBytes(key, bundleBlock{})
	word := int64(unsafe.Sizeof(""))
	for name, tc := range map[string]struct {
		block bundleBlock
		want  int64
	}{
		"body":          {bundleBlock{inlineBlock: inlineBlock{body: text}}, n},
		"tag":           {bundleBlock{inlineBlock: inlineBlock{tagHTML: text}}, n},
		"deflate":       {bundleBlock{inlineBlock: inlineBlock{tagFlate: make([]byte, 1, n)}}, n},
		"hash":          {bundleBlock{inlineBlock: inlineBlock{hash: text}}, n},
		"version":       {bundleBlock{key: bundleKey{version: text}}, n},
		"href":          {bundleBlock{href: text}, n},
		"full URL":      {bundleBlock{fullURL: text}, n},
		"behavior mask": {bundleBlock{behaviorMask: make([]byte, 1, n)}, n},
		"names":         {bundleBlock{names: make([]string, 1, n)}, n * word},
		"droppable":     {bundleBlock{droppable: make([]string, 1, n)}, n * word},
		"index":         {bundleBlock{droppableIdx: map[string]int{"a": 0}}, word},
	} {
		if got := paintBytes(key, tc.block) - empty; got < tc.want {
			t.Errorf("%s: counted %d bytes, want at least %d", name, got, tc.want)
		}
	}
}

func TestFirstPaintFixedByteBudget(t *testing.T) {
	key := paintTestKey(1)
	first := bundleBlock{key: key.bundleKey, inlineBlock: inlineBlock{body: "first"}}
	c := paintStore{cfg: FirstPaintCacheConfig{Mode: FirstPaintCacheFixed, MaxBytes: paintBytes(key, first)}}
	c.get(key, func() bundleBlock { return first })
	other := paintTestKey(2)
	var builds int
	for range 2 {
		c.get(other, func() bundleBlock { builds++; return bundleBlock{key: other.bundleKey} })
	}
	if builds != 2 || len(c.full.entries) != 1 || c.full.entries[key] == nil || c.bytes != c.cfg.MaxBytes {
		t.Fatal("fixed admission must preserve the first block and rebuild misses beyond the byte budget")
	}
}

func TestFirstPaintPruningBudget(t *testing.T) {
	key := paintTestKey(1)
	block := bundleBlock{key: key.bundleKey}
	limit := paintBytes(key, block)
	block.prunePlan = compileCSSPrunePlan("@media screen{.fui-used{color:red}}")
	if block.prunePlan == nil || paintBytes(key, block) <= limit {
		t.Fatal("pruning rules were omitted from the byte budget")
	}
	c := paintStore{cfg: FirstPaintCacheConfig{MaxBytes: limit}}
	for range 2 {
		c.get(key, func() bundleBlock { return block })
	}
	if len(c.full.entries) != 0 || c.bytes != 0 {
		t.Fatal("retained a pruning plan beyond the budget")
	}
}

func TestFirstPaintPublishedDuringMiss(t *testing.T) {
	key := paintTestKey(1)
	c := paintStore{cfg: FirstPaintCacheConfig{Mode: FirstPaintCacheFixed}}
	if c.lookup(key, true) != nil {
		t.Fatal("expected a cold miss")
	}
	builds := 0
	build := func() bundleBlock {
		builds++
		return bundleBlock{ok: true}
	}
	c.get(key, build)
	if !c.load(key, build).ok || builds != 1 {
		t.Fatal("a delayed miss rebuilt an already published result")
	}
	if allocs := testing.AllocsPerRun(50, func() { c.get(key, build) }); allocs != 0 {
		t.Fatalf("a cache hit allocated %.1f times", allocs)
	}
}

func TestFirstPaintFixedIdleRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := paintStore{cfg: FirstPaintCacheConfig{Mode: FirstPaintCacheFixed, IdleTTL: time.Minute}}
		key := paintTestKey(1)
		builds := 0
		for range 3 {
			c.get(key, func() bundleBlock { builds++; return bundleBlock{} })
			time.Sleep(40 * time.Second)
			synctest.Wait()
		}
		if builds != 1 || c.full.history != nil {
			t.Fatal("fixed hits should renew the deadline without recording adaptive history")
		}
		time.Sleep(21 * time.Second)
		synctest.Wait()
		if len(c.full.entries) != 0 || c.timer != nil {
			t.Fatal("the last idle entry or its timer survived expiry")
		}
	})
}

func TestFirstPaintExpiredBeforeSweep(t *testing.T) {
	// A lookup can run after the deadline but before the timer callback.
	key := paintTestKey(1)
	c := paintStore{cfg: FirstPaintCacheConfig{IdleTTL: time.Minute}, bytes: 17}
	c.full.entries = map[subsetKey]*paintEntry{key: {used: time.Now().Add(-2 * time.Minute), size: 17}}
	if c.lookup(key, true) != nil || c.bytes != 0 || len(c.full.entries) != 0 {
		t.Fatal("a late timer allowed a lookup to renew a stale block")
	}
}

func TestFirstPaintCoalescesMisses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var builds atomic.Int32
		c := paintStore{cfg: FirstPaintCacheConfig{Mode: FirstPaintCacheOff}}
		key := paintTestKey(1)
		release := make(chan struct{})
		var wg sync.WaitGroup
		for range 16 {
			wg.Go(func() {
				b := c.get(key, func() bundleBlock { builds.Add(1); <-release; return bundleBlock{ok: true} })
				if !b.ok {
					t.Error("lost shared build")
				}
			})
		}
		synctest.Wait()
		close(release)
		wg.Wait()
		if builds.Load() != 1 || len(c.full.entries) != 0 || c.full.history != nil {
			t.Fatalf("%d builds and %d cached entries", builds.Load(), len(c.full.entries))
		}
		c.get(key, func() bundleBlock { builds.Add(1); return bundleBlock{} })
		if builds.Load() != 2 {
			t.Fatal("uncached result outlived the concurrent requests")
		}
	})
}
