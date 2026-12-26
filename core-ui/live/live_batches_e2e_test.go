package live_test

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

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
	t.Parallel()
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

// An unanswered join fails a whole sync with 500. A confirmed refusal
// must still empty its region, value or standalone field while the
// unanswered items keep their old content and retry on their own.
func TestLiveUnansweredJoinLetsOtherItemsClear(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return f.region("waiting", "count-x") + f.region("gone", "card-43") +
			f.feed("doc/1", "title", "s.one") + f.feed("doc/2", "title", "s.two") +
			f.feed("doc/3", "title", "s.three") + f.field("42", "priority")
	})
	for _, addr := range []string{"doc/1", "doc/2", "doc/3"} {
		f.vals[addr] = &fakeVal{rev: 1, obj: map[string]any{"title": "old"}}
	}
	a := open(t, f)
	settled(t, f)
	until(t, a, `!!document.querySelector('#gone .card') && window.__gofastr.getSignal('s.one') === 'old' && `+texts("42", "priority")+` === 'high'`)
	f.mu.Lock()
	first := len(f.syncs)
	delete(f.recs, "42")
	f.deny = func(_, addr string) bool { return addr == "card/43" || addr == "doc/1" }
	f.vals["doc/2"] = &fakeVal{rev: 2, obj: map[string]any{"title": "new"}}
	f.status = func(req syncReq) int {
		if slices.ContainsFunc(req.Regions, func(r syncRegion) bool { return r.D == "count-x" }) || slices.Contains(req.Values, "doc/3") {
			return http.StatusInternalServerError
		}
		return 0
	}
	f.live("", map[string]any{"r": 1})
	f.mu.Unlock()
	until(t, a, `!document.querySelector('#gone .card, .fld') && window.__gofastr.getSignal('s.one') === null && window.__gofastr.getSignal('s.two') === 'new'`)
	if req := f.syncAt(first); len(req.Regions) != 2 || len(req.Values) != 3 || recCount(req) != 1 {
		t.Fatalf("first sync = %+v, want both regions, all three values and the standalone record together", req)
	}
	if !eval[bool](t, a, `window.__gofastr.liveStatus.syncFailing && document.querySelector('#waiting[data-cui-live-stale] .count')?.textContent === '2' && window.__gofastr.getSignal('s.three') === 'old'`) {
		t.Fatal("the unanswered region and value should still be stale with their original content")
	}
	f.mu.Lock()
	f.status = nil
	f.vals["doc/3"] = &fakeVal{rev: 2, obj: map[string]any{"title": "back"}}
	f.mu.Unlock()
	until(t, a, `!window.__gofastr.liveStatus.stale && document.querySelector('#waiting .count').textContent === '1' && window.__gofastr.getSignal('s.three') === 'back'`)
}

// Regions that show one name and params go in a sync once, as the server
// refuses a sync listing one twice, and its answer reaches each of them;
// when they show different content the entry names no tag, so the answer
// brings the content.
func TestLiveRegionsOfOneDescriptorShareOneAnswer(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

// A region, value or record the server cannot read in time even alone
// (503) goes behind the rest of its kind, so after a full reread the
// others still settle; a lone slow region and a value go apart, so the
// value still settles.
func TestLiveSlowItemsWaitBehindTheRest(t *testing.T) {
	t.Parallel()
	counts, count0 := `[...document.querySelectorAll('.count')].map(e => e.textContent).join()`, `document.querySelector('#count0 .count').textContent`
	t1, t2 := `window.__gofastr.getSignal('s.t1')`, `window.__gofastr.getSignal('s.t2')`
	regions := func(f *fakeLive) string {
		b := ""
		for i := range 3 {
			b += f.region(fmt.Sprintf("count%d", i), fmt.Sprintf("count-%d", i))
		}
		return b
	}
	for _, c := range []struct {
		name               string
		body               func(f *fakeLive) string
		fast, slow, before string
	}{
		{"regions", regions, counts + ` === '2,3,3'`, count0, "2"},
		{"values", func(f *fakeLive) string { return f.feed("doc/1", "title", "s.t1") + f.feed("doc/2", "title", "s.t2") }, t2 + ` === 'two'`, t1, "one"},
		// A field follows no address: the feed opens the stream.
		{"records", func(f *fakeLive) string {
			return f.field("42", "priority") + f.field("43", "priority") + f.feed("doc/3", "title", "s.t3")
		}, texts("43", "priority") + ` === 'urgent'`, texts("42", "priority"), "high"},
		{"a region and a value", func(f *fakeLive) string { return f.region("count0", "count-0") + f.feed("doc/2", "title", "s.t2") }, t2 + ` === 'two'`, count0, "2"},
	} {
		t.Run(c.name, func(t *testing.T) { slowFirst(t, c.body, c.fast, c.slow, c.before) })
	}
}

// slowFirst opens body, makes its first region (count-0), value (doc/1)
// and record (42) answer 503, changes everything and resets the stream;
// fast must come true while slow still reads before.
func slowFirst(t *testing.T, body func(f *fakeLive) string, fast, slow, before string) {
	f := newFake(t, body)
	for _, addr := range []string{"doc/1", "doc/2", "doc/3"} {
		f.vals[addr] = &fakeVal{rev: 1, obj: map[string]any{"title": "one"}}
	}
	a := chromedptest.Context(t, chromedptest.Timeout(120*time.Second))
	chromedptest.MustDo(t, a, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	waitFor(t, "the first sync", func() bool { return f.syncCount() > 0 })
	settled(t, f)
	f.mu.Lock()
	f.status = func(req syncReq) int {
		if slices.ContainsFunc(req.Regions, func(r syncRegion) bool { return r.D == "count-0" }) ||
			slices.Contains(req.Values, "doc/1") || req.Recs["issues"]["42"] != "" {
			return http.StatusServiceUnavailable
		}
		return 0
	}
	f.recs["44"] = &fakeRec{id: "44", v: 1, f: map[string]string{"priority": "low", "status": "open"}, changed: map[string]int{}}
	f.order = append(f.order, "44")
	f.setLocked("42", "priority", "urgent", false)
	f.setLocked("43", "priority", "urgent", false)
	for _, addr := range []string{"doc/1", "doc/2"} {
		f.vals[addr] = &fakeVal{rev: 2, obj: map[string]any{"title": "two"}}
	}
	f.mu.Unlock()
	// A reset: the page rereads everything it shows.
	f.eachConn(func(c *fakeConn) { c.send("live", `{"r":1}`, 0) })
	until(t, a, fast)
	if got := eval[string](t, a, `String(`+slow+`)`); got != before {
		t.Fatalf("the slow one shows %q, want %q as it was", got, before)
	}
}

// A sync of one region, value and record the server refuses as too
// large (413) sends each alone. When each fits alone, all three settle;
// a region over the bound on its own stays as rendered, and the value
// and record that rode along with it still settle.
func TestLiveRefusedSyncSendsRegionValueAndRecordApart(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return f.region("a", "count-a") + f.feed("doc/1", "title", "s.t1") + f.field("42", "priority")
	})
	f.vals["doc/1"] = &fakeVal{rev: 1, obj: map[string]any{"title": "one"}}
	a := open(t, f)
	settled(t, f)
	step := func(refuse func(syncReq) bool, n uint64, prio string) {
		f.mu.Lock()
		f.refuse = refuse
		id := strconv.FormatUint(43+n, 10)
		f.recs[id] = &fakeRec{id: id, v: 1, f: map[string]string{"priority": "low", "status": "open"}, changed: map[string]int{}}
		f.order = append(f.order, id)
		f.setLocked("42", "priority", prio, false)
		f.vals["doc/1"] = &fakeVal{rev: 1 + n, obj: map[string]any{"title": prio}}
		x := f.commit()
		f.live("", map[string]any{"b": []any{entry(issues, x, nil), entry("doc/1", x, nil)}})
		f.mu.Unlock()
	}
	// Each fits alone; together they pass the bound.
	step(func(req syncReq) bool { return len(req.Regions) > 0 && (len(req.Values) > 0 || recCount(req) > 0) }, 1, "urgent")
	until(t, a, `document.querySelector('#a .count').textContent === '3'`)
	until(t, a, `window.__gofastr.getSignal('s.t1') === 'urgent' && `+texts("42", "priority")+` === 'urgent'`)
	settled(t, f)
	// The region is past the bound on its own.
	step(func(req syncReq) bool { return len(req.Regions) > 0 }, 2, "low")
	until(t, a, `window.__gofastr.getSignal('s.t1') === 'low' && `+texts("42", "priority")+` === 'low'`)
	settled(t, f)
	if got := eval[string](t, a, `document.querySelector('#a .count').textContent`); got != "3" {
		t.Fatalf("the refused region shows %q, want it as rendered", got)
	}
}

// Two regions of one name and params signed apart go in syncs of their
// own, one signature each, as the server refuses one name and params
// twice in a sync: the copy whose signature no longer verifies empties,
// and the one that verifies takes the new content, whichever comes
// first on the page.
func TestLiveStaleSignatureEmptiesOnlyItsCopy(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return f.region("a1", "count-a.stale") + f.region("a2", "count-a.ok") + f.region("b1", "count-b.ok") + f.region("b2", "count-b.stale")
	})
	a := open(t, f)
	f.remove("43")
	until(t, a, `document.querySelector('#a2 .count')?.textContent === '1' && document.querySelector('#b1 .count')?.textContent === '1'`)
	until(t, a, `document.querySelector('#a1').childElementCount + document.querySelector('#b2').childElementCount === 0`)
}
