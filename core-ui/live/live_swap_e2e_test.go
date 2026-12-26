package live_test

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func sayPage(f *fakeLive) string {
	return `<div id="cui-route-announce" role="status" aria-live="polite"></div>` + f.region("say", "say")
}

func feedsPage(f *fakeLive) string {
	return f.region("feeds", "feeds") + `<div id="slot"></div>` +
		`<div id="raw" data-cui-signal="bench.title" data-cui-signal-mode="html"></div>` +
		`<div id="out" data-cui-signal="bench.preview" data-cui-signal-mode="html" data-cui-computed="echo" data-cui-computed-deps="bench.title"></div>`
}

func nestPage(f *fakeLive) string {
	return f.region("nest", "nest") + `<i data-cui-live-ch="doc/1"></i>` + f.feed("doc/2", "title", "bench.other")
}

func (f *fakeLive) holdSync(i int) (release func()) {
	gate := make(chan struct{})
	f.mu.Lock()
	defer f.mu.Unlock()
	f.syncHook = func(n int) chan struct{} {
		if n == i {
			return gate
		}
		return nil
	}
	return func() { close(gate) }
}

func (f *fakeLive) addRec() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recs["44"] = &fakeRec{id: "44", v: 3, f: map[string]string{"priority": "low", "status": "open"}, changed: map[string]int{}}
	f.order = append(f.order, "44")
	f.vals["doc/1"] = &fakeVal{rev: 1, obj: map[string]any{"title": "one"}}
}

func hear(t *testing.T, c context.Context, entries ...map[string]any) {
	t.Helper()
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](`window.__heard = 0; `+echo(frame(entries...))+`.then(() => { window.__heard = 1; }); true`))
	until(t, c, `window.__heard === 1`)
}

func urgent(t *testing.T, c context.Context, f *fakeLive, id string) {
	t.Helper()
	f.set(id, "priority", "urgent", false)
	hear(t, c, entry(issues, "u"+id, []string{tag(id)}))
}

func TestLiveRegionWaitsForAnOpenConfirm(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	eval[any](t, a, `(() => {
		document.body.insertAdjacentHTML('beforeend', '<template data-cui-confirm-dialog><dialog><p data-cui-confirm-part="message"></p><button type="button" data-cui-confirm-part="cancel">No</button><button type="button" data-cui-confirm-part="accept">Yes</button></dialog></template>');
		document.getElementById('list').insertAdjacentHTML('beforeend', '<form id="ask" method="post" action="/done" data-cui-confirm="Sure?"><button id="go">Go</button></form>');
		window.__sent = window.__taken = 0;
		const L = window.__gofastr._liveW, take = L.take;
		L.take = async (d, ...rest) => { await take(d, ...rest); if (Object.keys(d.regions || {}).length) window.__taken++; };
		document.addEventListener('submit', (e) => { if (!e.defaultPrevented && document.contains(e.target)) { window.__sent++; } e.preventDefault(); });
	})()`)
	for _, answer := range []string{"cancel", "accept"} {
		eval[any](t, a, `document.getElementById('go').click()`)
		until(t, a, `!!document.querySelector('body > dialog[open]')`)
		before := eval[int](t, a, `window.__taken`)
		f.set("42", "priority", map[string]string{"cancel": "low", "accept": "urgent"}[answer], true)
		until(t, a, fmt.Sprintf(`window.__taken > %d`, before))
		if !eval[bool](t, a, `!!document.getElementById('ask')`) {
			t.Fatalf("%s: region redrawn behind dialog", answer)
		}
		eval[any](t, a, `document.querySelector('body > dialog [data-cui-confirm-part="`+answer+`"]').click()`)
		if answer == "cancel" {
			until(t, a, `!document.getElementById('ask')`)
			eval[any](t, a, `document.getElementById('list').insertAdjacentHTML('beforeend', '<form id="ask" method="post" action="/done" data-cui-confirm="Sure?"><button id="go">Go</button></form>')`)
		}
	}
	until(t, a, `window.__sent === 1`)
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 1'`)
}

func TestLiveRegionInAFormWaitsForItsAnswer(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return `<form id="book" method="post" action="/save" data-cui-spa>` + f.region("list", "list") + `<button id="go">Go</button></form>`
	})
	a := open(t, f)
	eval[any](t, a, `(() => {
		window.__results = []; window.__gofastr_transport = (u, init) => String(u).endsWith('/save') ? new Promise((r) => { window.__answer = r; }) : fetch(u, init);
		document.addEventListener('gofastr:formresult', (e) => window.__results.push(e.detail.ok));
		document.getElementById('list').insertAdjacentHTML('beforeend', '<select id="slot" name="slot"><option>nine</option></select>');
		window.__taken = 0;
		const L = window.__gofastr._liveW, take = L.take;
		L.take = async (d, ...rest) => { await take(d, ...rest); if (Object.keys(d.regions || {}).length) window.__taken++; };
		document.getElementById('go').click();
	})()`)
	until(t, a, `!!window.__answer`)
	f.set("42", "priority", "urgent", true)
	until(t, a, `window.__taken > 0`)
	if !eval[bool](t, a, `!!document.getElementById('slot')`) {
		t.Fatal("region redrawn while form being sent")
	}
	eval[any](t, a, `(() => {
		const r = new Response('', { status: 200 });
		Object.defineProperties(r, { redirected: { value: true }, url: { value: location.origin + location.pathname + '#saved' } });
		window.__answer(r);
	})()`)
	until(t, a, `location.hash === '#saved' && window.__results.join() === 'true'`)
	if !eval[bool](t, a, `!!document.getElementById('slot')`) {
		t.Error("region redrawn while navigating to answer")
	}
	until(t, a, `!document.getElementById('slot')`)
}

func TestLiveFeedBroughtBySwapIsText(t *testing.T) {
	t.Parallel()
	for name, viaRegion := range map[string]bool{"region swap": true, "other swap": false} {
		t.Run(name, func(t *testing.T) { feedBySwapIsText(t, viaRegion) })
	}
}

func feedBySwapIsText(t *testing.T, viaRegion bool) {
	f := newFake(t, feedsPage)
	addr := "doc/2"
	if viaRegion {
		addr = "doc/1"
		gate := make(chan struct{})
		f.moduleHook = func(name string) chan struct{} {
			if name == "live-value" {
				return gate
			}
			return nil
		}
	}
	c := open(t, f)
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](`(window.__gofastr._reducers ||= {}).echo = (v) => v['bench.title'] == null ? '' : String(v['bench.title']); true`))
	f.mu.Lock()
	f.vals[addr] = &fakeVal{rev: 1, obj: map[string]any{"title": "one"}}
	feed := f.feed(addr, "title", "bench.title")
	f.mu.Unlock()
	if viaRegion {
		f.bump(issues)
		until(t, c, `!!document.querySelector('#feeds template[data-cui-live-feed]')`)
	} else {
		chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](`document.getElementById('slot').insertAdjacentHTML('beforeend', `+js(feed)+`); true`))
		until(t, c, `window.__gofastr.getSignal('bench.title') === 'one'`)
	}
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](`window.__gofastr.setSignal('bench.title', '<img id="evil" src="y">'); true`))
	until(t, c, `document.getElementById('out').textContent !== '' || document.getElementById('out').childElementCount > 0`)
	if eval[bool](t, c, `!!document.getElementById('evil')`) {
		t.Fatalf("fed value reached html binding as markup: raw=%q out=%q",
			eval[string](t, c, `document.getElementById('raw').innerHTML`), eval[string](t, c, `document.getElementById('out').innerHTML`))
	}
}

func TestLiveQuietValueBumpRereadsWithoutCounting(t *testing.T) {
	t.Parallel()
	f, c := openValues(t)
	n := f.syncCount()
	f.mu.Lock()
	f.vals["doc/1"] = &fakeVal{rev: 2, obj: map[string]any{"title": "two"}}
	f.live("doc/1", map[string]any{"b": []any{map[string]any{"k": "doc/1", "x": "p2", "r": []string{}, "q": 1}}})
	f.mu.Unlock()
	until(t, c, `window.__gofastr.getSignal('bench.title') === 'two'`)
	if f.syncCount() == n {
		t.Fatal("quiet bump applied without read")
	}
	if got := eval[int](t, c, `window.__gofastr.getSignal('bench.n') || 0`); got != 0 {
		t.Fatalf("quiet bump moved bump counter to %d, want 0", got)
	}
	f.bump("doc/1")
	until(t, c, `window.__gofastr.getSignal('bench.n') === 1`)
}

func TestLiveSwapSpeaksWhatChanged(t *testing.T) {
	t.Parallel()
	f := newFake(t, sayPage)
	c := open(t, f)
	settled(t, f)
	const spoken = `document.getElementById('cui-route-announce').textContent`
	if got := eval[string](t, c, spoken); got != "" {
		t.Fatalf("page speaks before change: %q", got)
	}
	f.set("42", "priority", "urgent", true)
	until(t, c, spoken+` === '1 urgent'`)
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](spoken+` = ''`))
	n := f.syncCount()
	f.set("43", "status", "done", true)
	waitFor(t, "the sync", func() bool { return f.syncCount() > n })
	settled(t, f)
	time.Sleep(150 * time.Millisecond)
	if got := eval[string](t, c, spoken); got != "" {
		t.Fatalf("swap without news spoke %q", got)
	}
}

func TestLiveHeldRegionSaysSo(t *testing.T) {
	t.Parallel()
	f := newFake(t, sayPage)
	c := open(t, f)
	settled(t, f)
	chromedptest.MustDo(t, c, chromedp.Click(chromedp.ID(`note`)))
	if !eval[bool](t, c, `document.getElementById('held').hidden`) {
		t.Fatal("region says it waits with nothing waiting")
	}
	f.set("42", "priority", "urgent", true)
	until(t, c, `!document.getElementById('held').hidden && document.getElementById('held').textContent === '1 urgent waits.'`)
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](`document.activeElement.blur()`))
	until(t, c, `document.getElementById('sum').textContent === 'urgent: 1' && document.getElementById('held').hidden`)
}

func TestLiveResetFormLetsItsRegionIn(t *testing.T) {
	t.Parallel()
	f := newFake(t, sayPage)
	c := open(t, f)
	settled(t, f)
	chromedptest.MustDo(t, c, chromedp.Click(chromedp.ID(`note`)))
	f.set("42", "priority", "urgent", true)
	until(t, c, `!document.getElementById('held').hidden`)
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](`document.getElementById('add').reset()`))
	until(t, c, `document.getElementById('sum').textContent === 'urgent: 1'`)
	f.set("43", "priority", "urgent", true)
	until(t, c, `document.getElementById('sum').textContent === 'urgent: 2' && document.activeElement.id === 'note'`)
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](`document.activeElement.value = 'x'; document.activeElement.dispatchEvent(new Event('input', {bubbles: true}))`))
	f.set("42", "priority", "low", true)
	until(t, c, `!document.getElementById('held').hidden`)
}

func TestLiveSwapKeepsTheReadersPlaceOnThePage(t *testing.T) {
	t.Parallel()
	f := newFake(t, sayPage)
	c := open(t, f)
	settled(t, f)
	const line = `[...document.querySelectorAll('p')].find((p) => p.textContent === 'Line 30')`
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](`for (const p of document.querySelectorAll('p')) p.dataset.x = 1; `+line+`.scrollIntoView(); window.__top = `+line+`.getBoundingClientRect().top; true`))
	f.set("42", "priority", "urgent", true)
	until(t, c, `document.getElementById('sum').textContent === 'urgent: 1'`)
	if off := eval[float64](t, c, line+`.getBoundingClientRect().top - window.__top`); off > 2 || off < -2 {
		t.Errorf("line moved %v px", off)
	}
}

func TestLiveSwapReadsAgainWhatABumpPassed(t *testing.T) {
	t.Parallel()
	f := newFake(t, nestPage)
	c := open(t, f)
	until(t, c, `!!window.__gofastr.loadedModules['live-value']`)
	settled(t, f)
	release := f.holdSync(f.syncCount())
	n := f.syncCount()
	f.addRec()
	f.bump("nest")
	waitFor(t, "the held sync", func() bool { return f.syncCount() > n })
	urgent(t, c, f, "42")
	urgent(t, c, f, "44")
	f.mu.Lock()
	f.vals["doc/1"] = &fakeVal{rev: 2, obj: map[string]any{"title": "two"}}
	f.mu.Unlock()
	hear(t, c, patch("doc/1", "p2", 1, 2, map[string]any{"title": "two"}))
	release()
	until(t, c, card("b42")+` === 'urgent'`)
	until(t, c, card("b44")+` === 'urgent'`)
	until(t, c, texts("44", "priority")+` === 'urgent'`)
	until(t, c, `window.__gofastr.getSignal('bench.title') === 'two'`)
	settled(t, f)
}

func TestLiveSwapHeldByAnEditReadsAgainWhatABumpPassed(t *testing.T) {
	t.Parallel()
	t.Run("few bumps", func(t *testing.T) { heldSwap(t, 0) })
	t.Run("past the bound", func(t *testing.T) { heldSwap(t, 5000) })
}

func heldSwap(t *testing.T, others int) {
	f := newFake(t, nestPage)
	c := open(t, f)
	chromedptest.MustDo(t, c, chromedp.Click(chromedp.ID(`note`)))
	settled(t, f)
	n := f.syncCount()
	f.addRec()
	f.bump("nest")
	waitFor(t, "the parent's sync", func() bool { return f.syncCount() > n })
	settled(t, f)
	urgent(t, c, f, "42")
	urgent(t, c, f, "44")
	until(t, c, card("b42")+` === 'urgent'`)
	if others > 0 {
		tags := make([]string, others)
		for i := range tags {
			tags[i] = "o" + strconv.Itoa(i)
		}
		f.bump(issues, tags...)
	}
	settled(t, f)
	if eval[bool](t, c, `!!document.getElementById('b44')`) {
		t.Fatal("region swapped under focused input")
	}
	chromedptest.MustDo(t, c, chromedp.Click(chromedp.ID(`ready`)))
	until(t, c, card("b44")+` === 'urgent'`)
	until(t, c, card("b42")+` === 'urgent'`)
	until(t, c, texts("44", "priority")+` === 'urgent'`)
}

func TestLiveSwapDoesNotBringBackWhatAClearEmptied(t *testing.T) {
	t.Parallel()
	f := newFake(t, nestPage)
	c := open(t, f)
	settled(t, f)
	release := f.holdSync(f.syncCount())
	n := f.syncCount()
	f.addRec()
	f.bump("nest")
	waitFor(t, "the held sync", func() bool { return f.syncCount() > n })
	f.clearAddr(issues)
	until(t, c, `document.getElementById('b42').childElementCount === 0`)
	release()
	until(t, c, `document.getElementById('b44')?.childElementCount === 0 && document.getElementById('b42').childElementCount === 0`)
}
