package live_test

// Browser tests of what a page refuses to keep: a field outside every
// region after a clear, a sync answer that a clear overtook, and a
// channel value whose shape could reach a prototype or nests too deep.

import (
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// sideFieldPage is a summary region following "issues" and, outside every
// region, record 42's priority field.
func sideFieldPage(f *fakeLive) string {
	return f.region("sum", "sum") + `<div id="side">` + f.field("42", "priority") + `</div>`
}

// field42 finds record 42's priority field.
const field42 = `document.querySelector('[data-cui-live-field="issues.priority"][data-cui-live-id="42"]')`

// A clear empties the regions that follow the address, and a field that
// sits in no region follows no address, so the clear reads every held
// record again: one the viewer lost leaves the page.
func TestLiveClearRereadsFieldsOutsideRegions(t *testing.T) {
	f := newFake(t, sideFieldPage)
	a := open(t, f)
	until(t, a, `!!window.__gofastr?.loadedModules?.['live-field'] && `+field42+`?.textContent === 'high'`)
	f.mu.Lock()
	delete(f.recs, "42")
	f.mu.Unlock()
	f.clearAddr("issues")
	until(t, a, `document.querySelector('section#sum').childNodes.length === 0`)
	if err := chromedptest.Poll(a, `!`+field42, 15*time.Second); err != nil {
		t.Fatalf("a field outside every region kept showing a record after its address was cleared: %v", err)
	}
}

// A sync answer read before a clear never shows the records it carries:
// they are read again, and a record the viewer lost leaves the page.
func TestLiveSyncAnswerAfterAClearShowsNoRecord(t *testing.T) {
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
		t.Fatalf("the lost record stayed on the page: %v", err)
	}
	if saw := eval[[]string](t, a, `window.__saw`); strings.Contains(strings.Join(saw, ","), "urgent") {
		t.Fatalf("an answer read before the clear showed its record: the field read %v", saw)
	}
}

// liveFrame dispatches a live frame whose data is the JavaScript
// expression js, parsed the way a frame is, so a __proto__ key stays an
// own key.
func liveFrame(js string) string {
	return `window.__gofastr._live(new MessageEvent('live', {data: JSON.stringify({b: [` + js + `]})}))`
}

// nested is n arrays, one inside the next.
func nested(n int) string { return strings.Repeat("[", n) + strings.Repeat("]", n) }

// A channel value is refused whole, by a patch, a sync's snapshot or a
// feed the page renders, when it holds a __proto__, constructor or
// prototype key at any depth, inside arrays too, or nests past 16; a
// refused patch reads the value again. An array of objects within the
// bounds applies.
func TestLiveValuesRefuseABadShapeAtAnyDepth(t *testing.T) {
	f := newValueFake(t)
	c := chromedptest.Context(t, chromedptest.Timeout(120*time.Second))
	chromedptest.MustDo(t, c, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	until(t, c, `!!window.__gofastr?.loadedModules?.['live-value'] && window.__gofastr.getSignal('bench.title') === 'one'`)
	title := `String(window.__gofastr.getSignal('bench.title'))`

	f.setValue("doc/1", 1, 2, map[string]any{"title": "two", "items": []any{map[string]any{"n": 1}}}, map[string]any{"title": "two", "items": []any{map[string]any{"n": 1}}})
	until(t, c, title+` === 'two'`)

	// A prototype key inside an array: refused, and the value read again.
	f.mu.Lock()
	f.vals["doc/1"] = &fakeVal{rev: 3, obj: map[string]any{"title": "three"}}
	f.mu.Unlock()
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](liveFrame(`{k: 'doc/1', x: 'p3', r: [], pv: '2', v: '3', p: JSON.parse('{"title": "bad", "items": [{"__proto__": {"polluted": 1}}]}')}`)))
	until(t, c, title+` === 'three'`)

	// Arrays nested past 16: refused, and the value read again.
	f.mu.Lock()
	f.vals["doc/1"] = &fakeVal{rev: 4, obj: map[string]any{"title": "four"}}
	f.mu.Unlock()
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](liveFrame(`{k: 'doc/1', x: 'p4', r: [], pv: '3', v: '4', p: {title: 'deep', a: `+nested(20)+`}}`)))
	until(t, c, title+` === 'four'`)

	// A snapshot holding a constructor key inside an array: none of it applies.
	f.mu.Lock()
	f.vals["doc/1"] = &fakeVal{rev: 5, obj: map[string]any{"title": "bad5", "items": []any{map[string]any{"constructor": 1}}}}
	f.mu.Unlock()
	n := f.syncCount()
	f.bump("doc/1")
	waitFor(t, "the read", func() bool { return f.syncCount() > n })
	time.Sleep(500 * time.Millisecond)
	if got := eval[string](t, c, title); got != "four" {
		t.Fatalf("a snapshot with a constructor key applied: the title reads %q", got)
	}

	// A feed rendered with such a value: none of it applies.
	got := eval[string](t, c, `(() => {
		const el = document.createElement('template');
		el.setAttribute('data-cui-live-feed', '{"a":"doc/9","k":"title","s":"bench.t9","v":"1","o":{"title":"x","items":[{"prototype":{}}]}}');
		document.body.append(el);
		window.__gofastr._liveV.scan(el);
		return String(window.__gofastr.getSignal('bench.t9'));
	})()`)
	if got == "x" {
		t.Fatal("a feed whose value holds a prototype key showed it")
	}
	if got := eval[bool](t, c, `({}).polluted === undefined`); !got {
		t.Fatal("a value reached Object.prototype")
	}
}
