package live_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// recCount is the held records of a sync, across entities.
func recCount(s syncReq) int {
	n := 0
	for _, ids := range s.Recs {
		n += len(ids)
	}
	return n
}

// A sync past the server's deadline (503) is sent again with half as
// many regions and values, and, with one of each, with records in half
// the bytes, so a page whose full reread takes longer than the deadline
// still finishes, in smaller batches.
func TestLiveSlowSyncFinishesInSmallerBatches(t *testing.T) {
	f := newFake(t, func(f *fakeLive) string {
		b := ""
		for i := range 6 {
			b += f.region(fmt.Sprintf("count%d", i), fmt.Sprintf("count-%d", i))
		}
		return b + f.feed("doc/1", "title", "s.t1") + f.feed("doc/2", "title", "s.t2") + f.field("42", "priority") + f.field("43", "status")
	})
	for _, addr := range []string{"doc/1", "doc/2"} {
		f.vals[addr] = &fakeVal{rev: 1, obj: map[string]any{"title": "one"}}
	}
	a := open(t, f)
	settled(t, f)
	f.mu.Lock()
	// The fake's deadline: more than 2 regions, 1 value or 1 record take
	// too long.
	f.status = func(req syncReq) int {
		if len(req.Regions) > 2 || len(req.Values) > 1 || recCount(req) > 1 {
			return http.StatusServiceUnavailable
		}
		return 0
	}
	n := len(f.syncs)
	f.recs["44"] = &fakeRec{id: "44", v: 1, f: map[string]string{"priority": "low", "status": "open"}, changed: map[string]int{}}
	f.order = append(f.order, "44")
	f.setLocked("42", "priority", "urgent", false)
	f.setLocked("43", "status", "done", false)
	for _, addr := range []string{"doc/1", "doc/2"} {
		f.vals[addr] = &fakeVal{rev: 2, obj: map[string]any{"title": "two"}}
	}
	x := f.commit()
	f.live("", map[string]any{"b": []any{entry(issues, x, nil), entry("doc/1", x, nil), entry("doc/2", x, nil)}})
	f.mu.Unlock()
	until(t, a, `[...document.querySelectorAll('.count')].map(e => e.textContent).join() === '3,3,3,3,3,3'`)
	until(t, a, texts("42", "priority")+` === 'urgent' && `+texts("43", "status")+` === 'done'`)
	until(t, a, `window.__gofastr.getSignal('s.t1') === 'two' && window.__gofastr.getSignal('s.t2') === 'two'`)
	var got [][3]int
	for i := n; i < n+4; i++ {
		s := f.syncAt(i)
		got = append(got, [3]int{len(s.Regions), len(s.Values), recCount(s)})
	}
	// 503, then half the regions, then one region and value, then records
	// in half the bytes, which the server answers.
	if want := [][3]int{{6, 2, 2}, {3, 2, 2}, {1, 1, 2}, {1, 1, 1}}; !slices.Equal(got, want) {
		t.Fatalf("regions, values and records per sync = %v, want %v", got, want)
	}
	if m := settled(t, f); m-n > 16 {
		t.Fatalf("%d syncs to read 6 regions, 2 values and 2 records", m-n)
	}
}

// Regions that show one name and params go in a sync once, as the server
// refuses a sync listing one twice, and its answer reaches each of them;
// when they show different content the entry names no tag, so the answer
// brings the content.
func TestLiveRegionsOfOneDescriptorShareOneAnswer(t *testing.T) {
	f := newFake(t, func(f *fakeLive) string {
		return f.region("a1", "count-a") + `<section id="a2" data-cui-live="count-a" data-cui-live-ch="issues" data-cui-live-tag="old"><span class="count">9</span></section>` + f.region("b", "count-b")
	})
	a := open(t, f)
	until(t, a, `document.querySelector('#a2 .count').textContent === '2'`)
	if s := f.syncAt(0); len(s.Regions) != 2 || s.Regions[0].D != "count-a" || s.Regions[0].Tag != "" {
		t.Fatalf("first sync regions = %+v, want count-a once with no tag, then count-b", s.Regions)
	}
	f.remove("43")
	until(t, a, `[...document.querySelectorAll('.count')].map(e => e.textContent).join() === '1,1,1'`)
	for i := range settled(t, f) {
		var ds []string
		for _, r := range f.syncAt(i).Regions {
			ds = append(ds, r.D)
		}
		if slices.Sort(ds); len(slices.Compact(slices.Clone(ds))) != len(ds) {
			t.Fatalf("sync %d listed a region twice: %v", i, ds)
		}
	}
}

// A client navigation that brings a region on an address the page did
// not follow reads it once, through the new stream's ready, not also at
// once beside it. A new region on a followed address is read at once,
// and again by the ready's full reread.
func TestLiveNavigationReadsANewAddressOnce(t *testing.T) {
	f := newFake(t, func(f *fakeLive) string { return f.region("list", "list") })
	a := open(t, f)
	settled(t, f)
	f.mu.Lock()
	next := f.region("c43", "card-43") + f.region("cnt", "count-x")
	f.mu.Unlock()
	n := f.syncCount()
	// What a client navigation does: the new page's content replaces the old.
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.querySelector('main').innerHTML = `+js(next)))
	waitFor(t, "the new stream", func() bool { return slices.Contains(f.joinedBy(1), "card/43") })
	m := settled(t, f)
	reads := func(d string) int {
		k := 0
		for i := n; i < m; i++ {
			for _, r := range f.syncAt(i).Regions {
				if r.D == d {
					k++
				}
			}
		}
		return k
	}
	if k := reads("card-43"); k != 1 {
		t.Fatalf("the region on the new address was read %d times, want once", k)
	}
	if k := reads("count-x"); k != 2 {
		t.Fatalf("the region on a followed address was read %d times, want 2", k)
	}
}
