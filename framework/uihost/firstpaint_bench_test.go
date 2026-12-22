package uihost

import (
	"fmt"
	"math"
	"math/rand/v2"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	_ "github.com/DonaldMurillo/gofastr/framework/ui"
)

type paintPage struct {
	names  []string
	markup string
}

var benchClassRe = regexp.MustCompile(`\.(fui-[a-z0-9_-]+)`)

// kitPages returns n pages that each render a different set of 12 to 40 kit
// components and use about a third of the classes those components style.
func kitPages(ds *UIHost, n int) []paintPage {
	theme, th := ds.activeThemeHash()
	all := registry.All()
	slices.SortFunc(all, func(a, b *registry.Entry) int { return strings.Compare(a.Name, b.Name) })
	r := rand.New(rand.NewPCG(1, 2))
	pages := make([]paintPage, n)
	for i := range pages {
		var markup strings.Builder
		picked := r.Perm(len(all))[:min(len(all), 12+r.IntN(29))]
		slices.Sort(picked)
		for _, at := range picked {
			pages[i].names = append(pages[i].names, all[at].Name)
			for _, m := range benchClassRe.FindAllStringSubmatch(all[at].ServedCSSForHash(theme, th), -1) {
				if r.IntN(3) == 0 {
					fmt.Fprintf(&markup, `<i class="%s"></i>`, m[1])
				}
			}
		}
		pages[i].markup = markup.String()
	}
	return pages
}

func liveHeapMiB() float64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return float64(m.HeapAlloc) / (1 << 20)
}

func newPaintBenchHost(b *testing.B, cfg FirstPaintCacheConfig) *UIHost {
	b.Helper()
	ds := sweepPageExportHost()
	WithFirstPaintCache(cfg)(ds)
	if _, ok := ds.appCSSBlock(); !ok {
		b.Fatal("no app.css block")
	}
	ds.behaviorClassTokens()
	return ds
}

// BenchmarkFirstPaintCold prepares the head CSS of a page whose component
// set the host has not seen.
func BenchmarkFirstPaintCold(b *testing.B) {
	ds := newPaintBenchHost(b, FirstPaintCacheConfig{Mode: FirstPaintCacheOff})
	pages := kitPages(ds, 256)
	i := 0
	for b.Loop() {
		p := &pages[i%len(pages)]
		ds.planFirstPaint(p.names, p.markup)
		i++
	}
}

// BenchmarkFirstPaintWarm repeats pages by a skewed draw, so a few are popular
// and most are rare, and reports what the cache then keeps on the heap beside
// what it counts against its byte budget.
func BenchmarkFirstPaintWarm(b *testing.B) {
	for _, n := range []int{32, 256} {
		for _, tc := range []struct {
			name string
			cfg  FirstPaintCacheConfig
		}{
			{"default", FirstPaintCacheConfig{}},
			{"max=4MiB", FirstPaintCacheConfig{MaxBytes: 4 << 20}},
			{"max=none", FirstPaintCacheConfig{MaxBytes: math.MaxInt64}},
		} {
			b.Run(fmt.Sprintf("pages=%d/%s", n, tc.name), func(b *testing.B) {
				benchWarmPages(b, tc.cfg, n)
			})
		}
	}
}

func benchWarmPages(b *testing.B, cfg FirstPaintCacheConfig, n int) {
	ds := newPaintBenchHost(b, cfg)
	pages := kitPages(ds, n)
	z := rand.NewZipf(rand.New(rand.NewPCG(3, 4)), 1.2, 4, uint64(n-1))
	draw := func() {
		p := &pages[z.Uint64()]
		ds.planFirstPaint(p.names, p.markup)
	}
	for range 4 * n {
		draw()
	}
	for b.Loop() {
		draw()
	}
	store := ds.firstPaint.blocks()
	counted, held := float64(store.bytes)/(1<<20), liveHeapMiB()
	entries := len(store.full.entries) + len(store.subsets.entries)
	store.full, store.subsets = paintIndex{}, paintIndex{}
	b.ReportMetric(held-liveHeapMiB(), "heap-MiB")
	b.ReportMetric(counted, "counted-MiB")
	b.ReportMetric(float64(entries), "entries")
	runtime.KeepAlive(pages)
}
