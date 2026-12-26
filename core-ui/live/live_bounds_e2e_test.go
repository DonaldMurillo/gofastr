package live_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func regions(f *fakeLive, base, n int) string {
	var b strings.Builder
	for i := range n {
		b.WriteString(f.region(fmt.Sprintf("r%d", base+i), fmt.Sprintf("count-%d", base+i)))
	}
	return b.String()
}

func longID(i int) string { return fmt.Sprintf("%0200d", i) }

func recordBytes(t *testing.T, s syncReq) int {
	t.Helper()
	b, err := json.Marshal(map[string]any{"recs": s.Recs, "fields": s.Fields})
	if err != nil {
		t.Fatal(err)
	}
	return len(b)
}

func recCount(s syncReq) int {
	n := 0
	for _, ids := range s.Recs {
		n += len(ids)
	}
	return n
}

func sideFieldPage(f *fakeLive) string {
	return f.region("sum", "sum") + `<div id="side">` + f.field("42", "priority") + `</div>`
}

const field42 = `document.querySelector('[data-cui-live-field="issues.priority"][data-cui-live-id="42"]')`

func liveFrame(js string) string {
	return `window.__gofastr._live(new MessageEvent('live', {data: JSON.stringify({b: [` + js + `]})}))`
}

func nested(n int) string { return strings.Repeat("[", n) + strings.Repeat("]", n) }

func openGatedBounds(t *testing.T, f *fakeLive) {
	t.Helper()
	gate := make(chan struct{})
	f.admitHook = func(int) chan struct{} { return gate }
	ctx := chromedptest.Context(t, chromedptest.Timeout(120*time.Second))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	until(t, ctx, `['live-region', 'live-field'].every(m => window.__gofastr?.loadedModules?.[m])`)
	close(gate)
	waitFor(t, "a sync the server read", func() bool { return f.syncCount() > 0 })
}

func TestLiveRecordBytesStayUnderTheBodyBound(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		var b strings.Builder
		b.WriteString(f.region("ra", "count-a") + f.region("rb", "count-b"))
		for i := range 1024 {
			fmt.Fprintf(&b, `<span data-cui-live-field="e%d.priority" data-cui-live-id="%s" data-cui-live-version="v3">high</span>`, i/256, fmt.Sprintf("%0150d", i))
		}
		return b.String()
	})
	openGatedBounds(t, f)
	s := f.syncAt(0)
	if len(s.Regions) != 2 {
		t.Fatalf("first sync sent %d regions, want 2", len(s.Regions))
	}
	held := 0
	for e, ids := range s.Recs {
		if len(ids) == 0 {
			t.Errorf("entity %q sent with no records", e)
		}
		held += len(ids)
	}
	if held == 0 || held >= 1024 {
		t.Errorf("first sync held %d records", held)
	}
	if n := recordBytes(t, s); n > 30<<10 {
		t.Errorf("first sync spent %d bytes on records, want <= 30 KiB", n)
	}
	f.mu.Lock()
	over := f.over
	f.mu.Unlock()
	if over != 0 {
		t.Fatalf("%d sync bodies went past 64 KiB", over)
	}
}

func TestLiveRecordsTakeUpTo30KiB(t *testing.T) {
	t.Parallel()
	for width, together := range map[int]bool{111: true, 113: false} {
		all := syncReq{Recs: map[string]map[string]string{"e": {}}, Fields: map[string][]string{"e": {"priority"}}}
		f := newFake(t, func(f *fakeLive) string {
			var b strings.Builder
			b.WriteString(f.region("ra", "count-a"))
			for i := range 256 {
				id := fmt.Sprintf("%0*d", width, i)
				all.Recs["e"][id] = "v3"
				fmt.Fprintf(&b, `<span data-cui-live-field="e.priority" data-cui-live-id="%s" data-cui-live-version="v3">high</span>`, id)
			}
			return b.String()
		})
		openGatedBounds(t, f)
		size := recordBytes(t, all)
		if (size <= 30<<10) != together || size < 30<<10-512 || size > 30<<10+512 {
			t.Fatalf("256 records of %d-byte ids are %d bytes", width, size)
		}
		if held := len(f.syncAt(0).Recs["e"]); (held == 256) != together {
			t.Errorf("sync sent %d of 256 records (%d bytes)", held, size)
		}
	}
}

func TestLiveReconnectSyncsWithoutTheOldBackoff(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	f.mu.Lock()
	f.status = func(syncReq) int {
		if f.nconn < 2 {
			return 503
		}
		return 0
	}
	f.mu.Unlock()
	n := f.syncCount()
	f.set("42", "priority", "urgent", true)
	waitFor(t, "six failed syncs", func() bool { return f.syncCount() >= n+6 })
	m := f.syncCount()
	f.eachConn(func(c *fakeConn) { close(c.done) })
	waitFor(t, "the new stream", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.conns["k2"] != nil
	})
	at := time.Now()
	waitFor(t, "the new stream's sync", func() bool { return f.syncCount() > m })
	if d := time.Since(at); d > 1500*time.Millisecond {
		t.Fatalf("new connection synced after %v, want at once", d)
	}
	until(t, a, texts("42", "priority")+` === 'urgent,urgent'`)
}

func TestLivePushOnlyStreamCarriesNoLiveData(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return `<div id="push" data-cui-push data-island="x"></div><div id="spot"></div>`
	})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	until(t, ctx, `!!window.__gofastr?.sseStatus?.connected`)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('push').remove()`))
	until(t, ctx, `window.__gofastr?.sseStatus?.connected === false`)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('spot').innerHTML = `+js(f.option("42", "priority", "urgent"))+`; window.__gofastr.loadModule('live-write')`))
	until(t, ctx, `!!window.__gofastr.loadedModules?.['live-write']`)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	waitFor(t, "the write", func() bool { return len(f.mutations()) == 1 })
	if m := f.mutations()[0]; len(m.Want) != 0 {
		t.Errorf("write named addresses %v", m.Want)
	}
	if n := f.syncCount(); n != 0 {
		t.Errorf("%d syncs on page following nothing", n)
	}
}

func TestLiveSyncGapAfterASlowSyncIsCapped(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	f.mu.Lock()
	n := len(f.syncs)
	f.syncHook = func(i int) chan struct{} {
		if i != n {
			return nil
		}
		g := make(chan struct{})
		time.AfterFunc(600*time.Millisecond, func() { close(g) })
		return g
	}
	f.mu.Unlock()
	f.set("42", "priority", "urgent", true)
	waitFor(t, "the slow sync", func() bool { return f.syncCount() > n })
	f.set("43", "status", "done", true)
	waitFor(t, "the next sync", func() bool { return f.syncCount() > n+1 })
	next, slow := f.times(n+1, n)
	if gap := next.Sub(slow); gap > 300*time.Millisecond || gap < 50*time.Millisecond {
		t.Fatalf("gap = %v, want ~100ms", gap)
	}
	until(t, a, texts("43", "status")+` === 'done,done'`)
}

func TestLiveClearRereadsFieldsOutsideRegions(t *testing.T) {
	t.Parallel()
	f := newFake(t, sideFieldPage)
	a := open(t, f)
	until(t, a, `!!window.__gofastr?.loadedModules?.['live-field'] && `+field42+`?.textContent === 'high'`)
	f.mu.Lock()
	delete(f.recs, "42")
	f.mu.Unlock()
	f.clearAddr("issues")
	until(t, a, `document.querySelector('section#sum').childNodes.length === 0`)
	if err := chromedptest.Poll(a, `!`+field42, 15*time.Second); err != nil {
		t.Fatalf("field outside region kept record after clear: %v", err)
	}
}

func TestLiveSyncAnswerAfterAClearShowsNoRecord(t *testing.T) {
	t.Parallel()
	f := newFake(t, sideFieldPage)
	a := open(t, f)
	until(t, a, `!!window.__gofastr?.loadedModules?.['live-field'] && `+field42+`?.textContent === 'high'`)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`window.__saw = []; new MutationObserver(() => { const e = `+field42+`; if (e) window.__saw.push(e.textContent); }).observe(document.body, {subtree: true, childList: true, characterData: true});`))
	gate := make(chan struct{})
	f.mu.Lock()
	held := len(f.syncs)
	f.bodyHook = func(i int) chan struct{} {
		if i == held {
			return gate
		}
		return nil
	}
	f.mu.Unlock()
	f.set("42", "priority", "urgent", true)
	waitFor(t, "the held read", func() bool { return f.syncCount() > held })
	f.mu.Lock()
	delete(f.recs, "42")
	f.mu.Unlock()
	f.clearAddr("issues")
	until(t, a, `document.querySelector('section#sum').childNodes.length === 0`)
	close(gate)
	if err := chromedptest.Poll(a, `!`+field42, 15*time.Second); err != nil {
		t.Fatalf("lost record stayed on page: %v", err)
	}
	if saw := eval[[]string](t, a, `window.__saw`); strings.Contains(strings.Join(saw, ","), "urgent") {
		t.Fatalf("answer read before clear showed record: %v", saw)
	}
}

func TestLiveValuesRefuseABadShapeAtAnyDepth(t *testing.T) {
	t.Parallel()
	f, c := openValues(t)
	title := `String(window.__gofastr.getSignal('bench.title'))`
	f.setValue("doc/1", 1, 2, map[string]any{"title": "two", "items": []any{map[string]any{"n": 1}}}, map[string]any{"title": "two", "items": []any{map[string]any{"n": 1}}})
	until(t, c, title+` === 'two'`)
	f.mu.Lock()
	f.vals["doc/1"] = &fakeVal{rev: 3, obj: map[string]any{"title": "three"}}
	f.mu.Unlock()
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](liveFrame(`{k: 'doc/1', x: 'p3', r: [], pv: '2', v: '3', p: JSON.parse('{"title": "bad", "items": [{"__proto__": {"polluted": 1}}]}')}`)))
	until(t, c, title+` === 'three'`)
	f.mu.Lock()
	f.vals["doc/1"] = &fakeVal{rev: 4, obj: map[string]any{"title": "four"}}
	f.mu.Unlock()
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](liveFrame(`{k: 'doc/1', x: 'p4', r: [], pv: '3', v: '4', p: {title: 'deep', a: `+nested(20)+`}}`)))
	until(t, c, title+` === 'four'`)
	f.mu.Lock()
	f.vals["doc/1"] = &fakeVal{rev: 5, obj: map[string]any{"title": "bad5", "items": []any{map[string]any{"constructor": 1}}}}
	f.mu.Unlock()
	n := f.syncCount()
	f.bump("doc/1")
	waitFor(t, "the read", func() bool { return f.syncCount() > n })
	time.Sleep(500 * time.Millisecond)
	if got := eval[string](t, c, title); got != "four" {
		t.Fatalf("snapshot with constructor key applied: %q", got)
	}
	got := eval[string](t, c, `(() => {
		const el = document.createElement('template');
		el.setAttribute('data-cui-live-feed', '{"a":"doc/9","k":"title","s":"bench.t9","v":"1","o":{"title":"x","items":[{"prototype":{}}]}}');
		document.body.append(el);
		window.__gofastr._liveV.scan(el);
		return String(window.__gofastr.getSignal('bench.t9'));
	})()`)
	if got == "x" {
		t.Fatal("feed with prototype key applied")
	}
	if !eval[bool](t, c, `({}).polluted === undefined`) {
		t.Fatal("value reached Object.prototype")
	}
}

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
	if want := [][3]int{{6, 2, 2}, {3, 2, 2}, {1, 1, 2}, {1, 1, 1}}; !slices.Equal(got, want) {
		t.Fatalf("per sync = %v, want %v", got, want)
	}
	if m := settled(t, f); m-n > 16 {
		t.Fatalf("%d syncs to read 6 regions, 2 values, 2 records", m-n)
	}
}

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
		t.Fatalf("first sync = %+v", req)
	}
	if !eval[bool](t, a, `window.__gofastr.liveStatus.syncFailing && document.querySelector('#waiting[data-cui-live-stale] .count')?.textContent === '2' && window.__gofastr.getSignal('s.three') === 'old'`) {
		t.Fatal("unanswered items should stay stale with original content")
	}
	f.mu.Lock()
	f.status = nil
	f.vals["doc/3"] = &fakeVal{rev: 2, obj: map[string]any{"title": "back"}}
	f.mu.Unlock()
	until(t, a, `!window.__gofastr.liveStatus.stale && document.querySelector('#waiting .count').textContent === '1' && window.__gofastr.getSignal('s.three') === 'back'`)
}

func TestLiveRegionsOfOneDescriptorShareOneAnswer(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return f.region("a1", "count-a") + `<section id="a2" data-cui-live="count-a" data-cui-live-ch="issues" data-cui-live-tag="old"><span class="count">9</span></section>` + f.region("b", "count-b")
	})
	a := open(t, f)
	until(t, a, `document.querySelector('#a2 .count').textContent === '2'`)
	if s := f.syncAt(0); len(s.Regions) != 2 || s.Regions[0].D != "count-a" || s.Regions[0].Tag != "" {
		t.Fatalf("first sync regions = %+v", s.Regions)
	}
	f.remove("43")
	until(t, a, `[...document.querySelectorAll('.count')].map(e => e.textContent).join() === '1,1,1'`)
	for i := range settled(t, f) {
		var ds []string
		for _, r := range f.syncAt(i).Regions {
			ds = append(ds, r.D)
		}
		if slices.Sort(ds); len(slices.Compact(slices.Clone(ds))) != len(ds) {
			t.Fatalf("sync %d listed region twice: %v", i, ds)
		}
	}
}

func TestLiveNavigationReadsANewAddressOnce(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string { return f.region("list", "list") })
	a := open(t, f)
	settled(t, f)
	f.mu.Lock()
	next := f.region("c43", "card-43") + f.region("cnt", "count-x")
	f.mu.Unlock()
	n := f.syncCount()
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
		t.Fatalf("new address read %d times, want 1", k)
	}
	if k := reads("count-x"); k != 2 {
		t.Fatalf("followed address read %d times, want 2", k)
	}
}

func TestLiveSlowItemsWaitBehindTheRest(t *testing.T) {
	t.Parallel()
	counts, count0 := `[...document.querySelectorAll('.count')].map(e => e.textContent).join()`, `document.querySelector('#count0 .count').textContent`
	t1, t2 := `window.__gofastr.getSignal('s.t1')`, `window.__gofastr.getSignal('s.t2')`
	three := func(f *fakeLive) string {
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
		{"regions", three, counts + ` === '2,3,3'`, count0, "2"},
		{"values", func(f *fakeLive) string { return f.feed("doc/1", "title", "s.t1") + f.feed("doc/2", "title", "s.t2") }, t2 + ` === 'two'`, t1, "one"},
		{"records", func(f *fakeLive) string {
			return f.field("42", "priority") + f.field("43", "priority") + f.feed("doc/3", "title", "s.t3")
		}, texts("43", "priority") + ` === 'urgent'`, texts("42", "priority"), "high"},
		{"a region and a value", func(f *fakeLive) string { return f.region("count0", "count-0") + f.feed("doc/2", "title", "s.t2") }, t2 + ` === 'two'`, count0, "2"},
	} {
		t.Run(c.name, func(t *testing.T) { slowFirst(t, c.body, c.fast, c.slow, c.before) })
	}
}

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
	f.eachConn(func(c *fakeConn) { c.send("live", `{"r":1}`, 0) })
	until(t, a, fast)
	if got := eval[string](t, a, `String(`+slow+`)`); got != before {
		t.Fatalf("slow item shows %q, want %q", got, before)
	}
}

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
	step(func(req syncReq) bool { return len(req.Regions) > 0 && (len(req.Values) > 0 || recCount(req) > 0) }, 1, "urgent")
	until(t, a, `document.querySelector('#a .count').textContent === '3'`)
	until(t, a, `window.__gofastr.getSignal('s.t1') === 'urgent' && `+texts("42", "priority")+` === 'urgent'`)
	settled(t, f)
	step(func(req syncReq) bool { return len(req.Regions) > 0 }, 2, "low")
	until(t, a, `window.__gofastr.getSignal('s.t1') === 'low' && `+texts("42", "priority")+` === 'low'`)
	settled(t, f)
	if got := eval[string](t, a, `document.querySelector('#a .count').textContent`); got != "3" {
		t.Fatalf("refused region shows %q, want 3", got)
	}
}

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
