//go:build chromium

package sitesearch

import (
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func TestPageKeepsFreshSession(t *testing.T) {
	for _, withMeta := range []bool{true, false} {
		name := "without_meta"
		if withMeta {
			name = "with_meta"
		}
		t.Run(name, func(t *testing.T) { keepsFreshSession(t, withMeta) })
	}
}

// sessionSpy records the page's invalidations and the queries it
// sends and receives.
const sessionSpy = `window.invalidations = []; window.sent = []; window.received = [];
const invalidate = window.__gofastr.invalidate;
window.__gofastr.invalidate = function (path) { window.invalidations.push(path); return invalidate.call(this, path); };
const fetchPage = window.__gofastr.fetch;
window.__gofastr.fetch = async function (url, options) {
  const q = new URL(url, location.href).searchParams.get('q'); window.sent.push(q);
  const response = await fetchPage.call(this, url, options); window.received.push(q); return response;
};`

func keepsFreshSession(t *testing.T, withMeta bool) {
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	server := searchServer(t, 3, func(site http.Handler) http.Handler { return sessionRace(release, site) })
	t.Cleanup(unblock)
	ctx := chromedptest.Context(t)
	metaSetup := `document.querySelector('meta[name="gofastr-sse"]')?.remove();`
	if withMeta {
		metaSetup += `document.head.appendChild(Object.assign(document.createElement('meta'), {name: 'gofastr-sse', content: '/__gofastr/sse?session=initial&tab=initial'}));`
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(server.URL+"/search"),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.['sitesearch-page']`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](metaSetup+sessionSpy),
		typeQuery("val"),
		chromedp.Poll[chromedp.Void](`window.sent.includes('val')`),
		typeQuery("valid"),
		chromedp.Poll[chromedp.Void](pageStatus+` === '1 result for “valid”'`),
	)
	unblock()
	var token string
	var invalidations []string
	chromedptest.MustDo(t, ctx,
		chromedp.Poll[chromedp.Void](`window.received.includes('val')`),
		chromedptest.EvalInto(`document.querySelector('meta[name="gofastr-sse"]')?.content || ''`, &token),
		chromedptest.EvalInto(`window.invalidations`, &invalidations),
	)
	if withMeta && token != "/__gofastr/sse?session=fresh&tab=fresh" {
		t.Errorf("stream meta = %q, want the fresh session and viewer", token)
	}
	if len(invalidations) != 1 || invalidations[0] != "*" {
		t.Errorf("cache invalidations = %v, want one current-session invalidation", invalidations)
	}
}

// sessionRace holds the "val" search until release closes, then names
// a stale session; "valid" names a fresh one at once.
func sessionRace(release <-chan struct{}, site http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Gofastr-Navigate") != "" {
			switch r.URL.Query().Get("q") {
			case "val":
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
				w.Header().Set("X-Gofastr-Session", "stale")
				w = tabNamed{w, "stale"}
			case "valid":
				w.Header().Set("X-Gofastr-Session", "fresh")
				w = tabNamed{w, "fresh"}
			}
		}
		site.ServeHTTP(w, r)
	})
}

// tabNamed answers as another viewer than the site's own.
type tabNamed struct {
	http.ResponseWriter
	tag string
}

func (w tabNamed) WriteHeader(code int) {
	w.Header().Set("X-Gofastr-Tab", w.tag)
	w.ResponseWriter.WriteHeader(code)
}

func (w tabNamed) Write(b []byte) (int, error) {
	w.Header().Set("X-Gofastr-Tab", w.tag)
	return w.ResponseWriter.Write(b)
}
