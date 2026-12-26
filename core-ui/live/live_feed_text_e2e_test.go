package live_test

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// feedsPage is the region "feeds", empty until doc/1 holds a value,
// beside an html binding of bench.title and of the computed
// bench.preview, which reads it.
func feedsPage(f *fakeLive) string {
	return f.region("feeds", "feeds") + `<div id="slot"></div>` +
		`<div id="raw" data-cui-signal="bench.title" data-cui-signal-mode="html"></div>` +
		`<div id="out" data-cui-signal="bench.preview" data-cui-signal-mode="html" data-cui-computed="echo" data-cui-computed-deps="bench.title"></div>`
}

// A feed template that reaches the page after it loaded marks its slot
// as fed: brought by a live region's swap, before the live-value module
// has loaded (held here), or by another swap the live-value module's
// scan reads. A trusted client write of markup then lands as text in an
// html binding of the slot and in a computed that reads it.
func TestLiveFeedBroughtBySwapIsText(t *testing.T) {
	t.Parallel()
	for name, viaRegion := range map[string]bool{"region swap": true, "other swap": false} {
		t.Run(name, func(t *testing.T) { feedBySwapIsText(t, viaRegion) })
	}
}

func feedBySwapIsText(t *testing.T, viaRegion bool) {
	f := newFake(t, feedsPage)
	// The other swap feeds from doc/2, so the region stays empty and its
	// swap scans nothing.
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
		t.Fatalf("a fed value reached an html binding as markup: raw=%q out=%q",
			eval[string](t, c, `document.getElementById('raw').innerHTML`), eval[string](t, c, `document.getElementById('out').innerHTML`))
	}
}
