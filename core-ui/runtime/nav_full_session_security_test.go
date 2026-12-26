package runtime

import (
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func TestFullNavSessionClearsCache(t *testing.T) {
	chromedptest.Parallel(t)
	for name, marker := range map[string]string{"plain": "", "envelope": `<div data-cui-outlet="side"></div>`} {
		for _, changed := range []bool{false, true} {
			suffix, session := "same", "old-id"
			if changed {
				suffix, session = "changed", "rotated%2Bidentity"
			}
			t.Run(name+"/"+suffix, func(t *testing.T) { fullNavSessionClearsCache(t, marker, session, changed) })
		}
	}
}

// fullNavSessionClearsCache crosses a full navigation that brings the
// session id session, an outlet page when marker is set, and checks Back
// refetches the old page only when the session changed.
func fullNavSessionClearsCache(t *testing.T, marker, session string, changed bool) {
	routes := `[{"path":"/"},{"path":"/a"},{"path":"/bridge","layouts":["l:site"]},{"path":"/b"}]`
	oldStream := "/__gofastr/sse?session=old-id&locale=en"
	newStream := "/__gofastr/sse?locale=fr&session=" + session
	site := newNavGapSite(t, routes, map[string]navGapPage{
		"/":       {stream: oldStream, inner: okPage(`<a id="to-a" href="/a">A</a>` + marker)},
		"/a":      {stream: oldStream, inner: okPage(`<a id="to-bridge" href="/bridge">Bridge</a>` + marker)},
		"/bridge": {shell: true, stream: oldStream, inner: okPage(`<a id="to-b" href="/b">B</a>`)},
		"/b":      {stream: newStream, inner: okPage(`<p id="new-page">New identity</p>`)},
	})
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(site.srv.URL+"/"),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.navigate`),
	)
	if marker != "" {
		chromedptest.MustDo(t, ctx,
			chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadModule('envelope')`),
			chromedp.Poll[chromedp.Void](`!!window.__gofastr.loadedModules.envelope`),
		)
	}
	var stream string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('to-a').click()`),
		chromedp.WaitVisible(chromedp.ID(`to-bridge`)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('to-bridge').click()`),
		chromedp.WaitVisible(chromedp.ID(`to-b`)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('to-b').click()`),
		chromedp.WaitVisible(chromedp.ID(`new-page`)),
		chromedptest.EvalInto(`document.querySelector('meta[name="gofastr-sse"]').content`, &stream),
		chromedp.Evaluate[chromedp.Void](`history.go(-2)`),
		chromedp.WaitVisible(chromedp.ID(`to-bridge`)),
		chromedp.Poll[chromedp.Void](`location.pathname === '/a'`, chromedp.WithPollingTimeout(5*time.Second)),
	)
	if stream != newStream {
		t.Errorf("stream metadata = %q, want %q", stream, newStream)
	}
	want := 1
	if changed {
		want = 2
	}
	if got := site.count("/a"); got != want {
		t.Errorf("Back fetched the old page %d times, want %d for session changed=%v", got, want, changed)
	}
}
