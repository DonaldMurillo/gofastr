package uihost

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/internal/renderdiag"
)

func TestFirstPaintNamesBelongToRegistry(t *testing.T) {
	registry.IsolateForTest(t)
	a := heavySubsetStyle(t, "fui-used")
	b := registerTestStyle(t, "second")
	marker := func(name string) string { return `<div class="fui-used" data-cui-comp="` + name + `"></div>` }
	page := marker(a.Name())
	for _, tc := range []struct {
		label, page, confirm string
		count                int
	}{
		{"one", page, "", 1},
		{"template", page + "<template>" + marker(b.Name()) + "</template>", "", 1},
		{"confirm", "", page, 1},
		{"multiple", page, marker(b.Name()), 2},
	} {
		t.Run(tc.label, func(t *testing.T) {
			names, _ := pageSheetNamesWithTemplate(tc.page, tc.confirm)
			if len(names) != tc.count {
				t.Fatalf("names = %v", names)
			}
			for _, name := range names {
				checkRegisteredName(t, name)
			}
		})
	}
	ds := newClassPageHost(a, "fui-used")
	// Exercise the cache boundary even when a caller supplies its own substring.
	names, _ := registry.ScanSplit(page)
	names = append(names, "missing-style", "unsafe,name")
	ds.planFirstPaint(names, page)
	checkPaintCounts(t, ds, 0, 0)
	plan, ok := ds.planFirstPaint(names, page)
	if !ok || plan.comp == nil || plan.comp.href == "" {
		t.Fatal("expected a subset")
	}
	cache := ds.firstPaint.blocks()
	for label, index := range map[string]*paintIndex{"full": &cache.full, "subset": &cache.subsets} {
		t.Run(label, func(t *testing.T) {
			key, blk := onlyCachedBundle(t, index)
			checkRegisteredName(t, key.names)
			checkRegisteredName(t, blk.key.names)
			for _, n := range blk.names {
				checkRegisteredName(t, n)
			}
		})
	}
}

func TestFirstPaintFilteredNamesShareEntry(t *testing.T) {
	registry.IsolateForTest(t)
	s := registerTestStyle(t, "filtered")
	for _, mode := range []FirstPaintCacheMode{FirstPaintCacheFixed, FirstPaintCacheAdaptive, FirstPaintCacheCompact} {
		ds := newTestUIHostFor(s)
		WithFirstPaintCache(FirstPaintCacheConfig{Mode: mode})(ds)
		first := ds.bundleBlockFor([]string{s.Name(), "unknown"})
		second := ds.bundleBlockFor([]string{s.Name()})
		third := ds.bundleBlockFor([]string{"another", s.Name()})
		checkPaintCounts(t, ds, 1, 0)
		if !first.ok || second.key != first.key || unsafe.StringData(second.body) != unsafe.StringData(third.body) {
			t.Errorf("mode %d rebuilt the same registered style", mode)
		}
	}
}

func onlyCachedBundle(t *testing.T, index *paintIndex) (subsetKey, bundleBlock) {
	t.Helper()
	if len(index.entries) != 1 {
		t.Fatalf("cached %d entries, want 1", len(index.entries))
	}
	for k, v := range index.entries {
		return k, v.block
	}
	panic("unreachable")
}

func checkRegisteredName(t *testing.T, name string) {
	t.Helper()
	entry, ok := registry.Lookup(name)
	if !ok || unsafe.StringData(name) != unsafe.StringData(entry.Name) {
		t.Errorf("%q does not use registry storage", name)
	}
}

func TestFirstPaintCompressedCache(t *testing.T) {
	t.Run("whole", func(t *testing.T) {
		registry.IsolateForTest(t)
		ds := newTestUIHostFor(registerTestStyle(t, "whole"))
		w, doc := serveCompressedPage(t, ds)
		_, full := onlyCachedBundle(t, &ds.firstPaint.blocks().full)
		checkCompressedStyle(t, w, doc, full.inlineBlock)
		if full.prunePlan != nil {
			t.Error("fitting bundle kept a pruning plan")
		}
	})
	t.Run("subset", func(t *testing.T) {
		registry.IsolateForTest(t)
		ds := newClassPageHost(heavySubsetStyle(t, "fui-used"), "fui-used")
		w, doc := serveCompressedPage(t, ds)
		_, full := onlyCachedBundle(t, &ds.firstPaint.blocks().full)
		if full.tagHTML != "" || len(full.tagFlate) != 0 || full.tagCRC != 0 || full.prunePlan == nil {
			t.Error("oversized bundle must keep only the pruning representation")
		}
		_, subset := onlyCachedBundle(t, &ds.firstPaint.blocks().subsets)
		checkCompressedStyle(t, w, doc, subset.inlineBlock)
	})
}

func serveCompressedPage(t *testing.T, ds *UIHost) (*httptest.ResponseRecorder, []byte) {
	t.Helper()
	r := router.New()
	r.Use(middleware.SecurityHeaders(middleware.SecurityHeadersConfig{}))
	r.Use(middleware.Compress())
	ds.Mount(r)
	h := renderdiag.ProductionStatus(t, r)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	h.ServeHTTP(httptest.NewRecorder(), req.Clone(req.Context()))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 || w.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("status %d, encoding %q", w.Code, w.Header().Get("Content-Encoding"))
	}
	raw := bytes.NewReader(w.Body.Bytes())
	zr, err := gzip.NewReader(raw)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	zr.Multistream(false)
	doc, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	if raw.Len() != 0 {
		t.Fatal("trailing data after gzip member")
	}
	checkCompressedStyle(t, w, doc, ds.firstPaint.app)
	return w, doc
}

func checkCompressedStyle(t *testing.T, w *httptest.ResponseRecorder, doc []byte, block inlineBlock) {
	t.Helper()
	if len(block.tagFlate) == 0 || !bytes.Contains(w.Body.Bytes(), block.tagFlate) {
		t.Error("missing precompressed block on wire")
	}
	if block.tagHTML == "" || !bytes.Contains(doc, []byte(block.tagHTML)) || !strings.Contains(w.Header().Get("Content-Security-Policy"), cspHash(block.body)) {
		t.Error("style or CSP hash missing after decompression")
	}
	offset := strings.IndexByte(block.tagHTML, '>') + 1
	if block.body == "" || offset == 0 || unsafe.StringData(block.body) != unsafe.StringData(block.tagHTML[offset:]) {
		t.Error("style body is not backed by the cached tag")
	}
}

func TestFirstPaintConcurrentAdmission(t *testing.T) {
	cache := paintStore{cfg: FirstPaintCacheConfig{Mode: FirstPaintCacheFixed}}
	for i := range maxCachedBundles - 1 {
		cache.put(subsetKey{bundleKey: bundleKey{names: strconv.Itoa(i)}}, bundleBlock{})
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 32 {
		key := bundleKey{names: strconv.Itoa(maxCachedBundles + i)}
		wg.Go(func() {
			<-start
			cache.put(subsetKey{bundleKey: key}, bundleBlock{})
		})
	}
	close(start)
	wg.Wait()
	count := len(cache.full.entries)
	if count != maxCachedBundles {
		t.Fatalf("concurrent misses admitted %d bundles, want %d", count, maxCachedBundles)
	}
}

func TestFirstPaintFullCacheSkipsAllocation(t *testing.T) {
	cache := paintStore{cfg: FirstPaintCacheConfig{Mode: FirstPaintCacheFixed}}
	for i := range maxCachedBundles {
		cache.put(subsetKey{bundleKey: bundleKey{names: strconv.Itoa(i)}}, bundleBlock{})
	}
	key := bundleKey{names: "single"}
	allocs := testing.AllocsPerRun(100, func() {
		cache.put(subsetKey{bundleKey: key}, bundleBlock{})
	})
	if allocs != 0 {
		t.Errorf("full cache allocated %.1f times per miss", allocs)
	}
}

func TestFirstPaintConcurrentSubsets(t *testing.T) {
	registry.IsolateForTest(t)
	s := heavySubsetStyle(t, "fui-one", "fui-two")
	ds := newClassPageHost(s, "fui-one")
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			class := []string{"fui-one", "fui-two"}[i%2]
			page := `<div data-cui-comp="` + s.Name() + `" class="` + class + `"></div>`
			<-start
			names, _ := pageSheetNames(page)
			p, ok := ds.planFirstPaint(names, page)
			if !ok || p.comp == nil || p.comp.href == "" || !strings.Contains(p.comp.body, "."+class) || !strings.Contains(p.comp.tagHTML, p.comp.body) {
				t.Errorf("missing subset for %s", class)
			}
		})
	}
	close(start)
	wg.Wait()
	checkPaintCounts(t, ds, 1, 2)
}
