//go:build chromium

package sitesearch

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

const (
	pageInput   = `document.querySelector('[data-search-page-input]')`
	pageStatus  = `document.querySelector('[data-search-page-status]').textContent`
	pageTitles  = `[...document.querySelectorAll('[data-search-page-list] .fui-search-results__title')].map(a => a.textContent).join('|')`
	pageModExpr = `!!window.__gofastr?.loadedModules?.['sitesearch-page']`
)

func typeQuery(q string) chromedp.Action[chromedp.Void] {
	return chromedp.Evaluate[chromedp.Void](pageInput + `.value = ` + jsString(q) + `; ` + pageInput + `.dispatchEvent(new Event('input', {bubbles: true}))`)
}

func pollExpr(expr string, timeout time.Duration) chromedp.Action[chromedp.Void] {
	if timeout == 0 {
		return chromedp.Poll[chromedp.Void](expr)
	}
	return chromedp.Poll[chromedp.Void](expr, chromedp.WithPollingTimeout(timeout))
}

func searchServer(t *testing.T, n int, wrap func(site http.Handler) http.Handler) *httptest.Server {
	t.Helper()
	app, _ := searchSite(t, n)
	h := http.Handler(app.Router())
	if wrap != nil {
		h = wrap(h)
	}
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	return server
}

func staticPage(t *testing.T, path string, perPage int, wrappers ...func(http.Handler) http.Handler) *httptest.Server {
	t.Helper()
	files := must(Build(parityCorpus()).Files())(t)
	body := ui.SearchResults(ui.SearchResultsConfig{Action: "/search", PerPage: perPage})
	mux := http.NewServeMux()
	mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html data-cui-static><meta charset=utf-8>%s
<script>window.__gofastr = {_pushURL: function (url) { history.replaceState(null, '', url); }, loadModule: function (n) {
  return new Promise(function (ok, fail) { const s = document.createElement('script'); s.src = '/' + n + '.js'; s.onload = ok; s.onerror = fail; document.head.appendChild(s); });
}};</script><script src="/sitesearch.js"></script><script src="/sitesearch-page.js"></script>`, body)
	})
	serveScriptsAndFiles(mux, map[string]string{"/sitesearch.js": clientJS, "/sitesearch-static.js": staticJS, "/sitesearch-page.js": pageJS}, files)
	var h http.Handler = mux
	for _, wrap := range wrappers {
		h = wrap(h)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

func TestPageUpdatesInPlace(t *testing.T) {
	srv, ctx := searchServer(t, 25, nil), chromedptest.Context(t)
	var search, titles string
	var kept, sameInput, histKept bool
	var firstPageRows int
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL+"/search?q=walrus"), pollExpr(pageModExpr, 10*time.Second),
		chromedp.Evaluate[chromedp.Void](`window.kept = 1; `+pageInput+`.kept = 1; window.hist = history.length`),
		typeQuery("valid"), pollExpr(pageStatus+` === '1 result for “valid”'`, 5*time.Second),
		chromedptest.EvalInto(`location.search`, &search),
		chromedptest.EvalInto(`window.kept === 1 && !document.querySelector('[data-search-page-pager]')`, &kept),
		chromedptest.EvalInto(pageInput+`.kept === 1`, &sameInput),
		chromedptest.EvalInto(`history.length === window.hist`, &histKept),
	)
	expect(t, search == "?q=valid" && kept && sameInput && histKept, "typing: %q %v %v %v", search, kept, sameInput, histKept)
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](pageInput+`.value = 'walrus'`),
		chromedp.SendKeys(chromedp.CSS(`[data-search-page-input]`), "\r"),
		pollExpr(pageStatus+` === '25 results for “walrus”' && !!document.querySelector('[data-search-page-pager] a[href*="page=2"]')`, 5*time.Second),
		chromedptest.EvalInto(`document.querySelectorAll('[data-search-page-list] > li').length`, &firstPageRows),
		chromedp.Click(chromedp.CSS(`[data-search-page-pager] a[href*="page=2"]`)),
		pollExpr(`location.search.includes('page=2') && document.querySelectorAll('[data-search-page-list] > li').length === 5`, 5*time.Second),
		chromedptest.EvalInto(`window.kept === 1`, &kept), chromedptest.EvalInto(pageTitles, &titles),
	)
	expect(t, firstPageRows == 20 && kept && strings.Contains(titles, "Walrus"), "page: %d %v %q", firstPageRows, kept, titles)
}

func TestPageDropsStaleAnswer(t *testing.T) {
	srv := searchServer(t, 0, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Gofastr-Navigate") != "" && r.URL.Query().Get("q") == "val" {
				time.Sleep(800 * time.Millisecond)
			}
			h.ServeHTTP(w, r)
		})
	})
	ctx := chromedptest.Context(t)
	var status string
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL+"/search"), pollExpr(pageModExpr, 10*time.Second),
		typeQuery("val"), chromedp.Sleep(300*time.Millisecond), typeQuery("valid"),
		pollExpr(pageStatus+` === '1 result for “valid”'`, 5*time.Second),
		chromedp.Sleep(1200*time.Millisecond), chromedptest.EvalInto(pageStatus, &status),
	)
	expect(t, status == "1 result for “valid”", "status = %q", status)
}

func TestPageRanksOnExport(t *testing.T) {
	srv, ctx := staticPage(t, "/search", 20), chromedptest.Context(t)
	var value, titles, href string
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL+"/search?q=server+errors"), pollExpr(pageTitles+` !== ''`, 5*time.Second),
		chromedptest.EvalInto(pageInput+`.value`, &value), chromedptest.EvalInto(pageTitles, &titles),
		chromedptest.EvalInto(`document.querySelector('[data-search-page-list] .fui-search-results__section').getAttribute('href')`, &href),
	)
	expect(t, value == "server errors" && strings.HasPrefix(titles, "Forms") && href == "/docs/forms#server-errors", "%q %q %q", value, titles, href)
}

func TestPageShowsMoreOnExport(t *testing.T) {
	srv, ctx := staticPage(t, "/search", 1), chromedptest.Context(t)
	var before, after int
	var status string
	var focused bool
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL+"/search?q=form"), pollExpr(`!!document.querySelector('[data-search-page-pager] button')`, 5*time.Second),
		chromedptest.EvalInto(`document.querySelectorAll('[data-search-page-list] > li').length`, &before),
		chromedptest.EvalInto(pageStatus, &status),
		chromedp.Click(chromedp.CSS(`[data-search-page-pager] button`)),
		pollExpr(`document.querySelectorAll('[data-search-page-list] > li').length > 1`, 5*time.Second),
		chromedptest.EvalInto(`document.querySelectorAll('[data-search-page-list] > li').length`, &after),
		chromedptest.EvalInto(`document.activeElement === document.querySelectorAll('[data-search-page-list] > li')[1].querySelector('a')`, &focused),
	)
	expect(t, before == 1 && after == 2 && strings.Contains(status, "results for “form”") && focused, "more: %d %d %q %v", before, after, status, focused)
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-search-page]').setAttribute('data-search-page-count', '{{n}} ({{n}}) for {{q}}, {{q}}')`),
		chromedp.Click(chromedp.CSS(`[data-search-page-pager] button`)),
		pollExpr(`document.querySelectorAll('[data-search-page-list] > li').length > 2`, 5*time.Second),
		chromedptest.EvalInto(pageStatus, &status),
	)
	expect(t, !strings.Contains(status, "{") && strings.Contains(status, ", form"), "status = %q", status)
}

func TestPageLeavingDropsPendingQuery(t *testing.T) {
	srv := searchServer(t, 1, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Gofastr-Navigate") != "" && r.URL.Query().Get("q") == "slow" {
				time.Sleep(800 * time.Millisecond)
				w.Header().Set("X-Gofastr-Location", "/search?q=walrus")
				return
			}
			h.ServeHTTP(w, r)
		})
	})
	ctx := chromedptest.Context(t)
	var addr string
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL+"/search"), pollExpr(pageModExpr, 10*time.Second), typeQuery("valid"),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/walrus/0')`),
		pollExpr(`location.pathname === '/walrus/0' && !document.querySelector('[data-search-page]')`, 5*time.Second),
		chromedp.Sleep(600*time.Millisecond), chromedptest.EvalInto(`location.pathname + location.search`, &addr),
	)
	expect(t, addr == "/walrus/0", "after debounce leave: %q", addr)
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL+"/search"), pollExpr(pageModExpr, 10*time.Second), typeQuery("slow"), chromedp.Sleep(400*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/walrus/0')`),
		chromedp.Sleep(1500*time.Millisecond), chromedptest.EvalInto(`location.pathname + location.search`, &addr),
	)
	expect(t, addr == "/walrus/0", "after in-flight leave: %q", addr)
}

func TestPageFollowsRouterHeaders(t *testing.T) {
	srv := searchServer(t, 3, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Gofastr-Navigate") != "" && r.URL.Query().Get("q") == "gone" {
				w.Header().Set("X-Gofastr-Session", "fresh")
				w.Header().Set("X-Gofastr-Location", "/search?q=walrus")
				return
			}
			h.ServeHTTP(w, r)
		})
	})
	ctx := chromedptest.Context(t)
	var meta string
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL+"/search"), pollExpr(pageModExpr, 10*time.Second),
		chromedp.Evaluate[chromedp.Void](`(document.querySelector('meta[name="gofastr-sse"]') || document.head.appendChild(Object.assign(document.createElement('meta'), {name: 'gofastr-sse'}))).setAttribute('content', '/__gofastr/sse?session=old')`),
		typeQuery("gone"), pollExpr(`location.search === '?q=walrus' && `+pageStatus+` === '3 results for “walrus”'`, 5*time.Second),
		chromedptest.EvalInto(`document.querySelector('meta[name="gofastr-sse"]').getAttribute('content')`, &meta),
	)
	expect(t, strings.Contains(meta, "session=fresh"), "stream meta = %q", meta)
}

func TestPageLeavesOtherPagesAlone(t *testing.T) {
	srv, ctx := staticPage(t, "/components/searchresults", 20), chromedptest.Context(t)
	var value, titles string
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL+"/components/searchresults?q=form"), pollExpr(`!!(window.__gofastr && window.__gofastr._sitesearch)`, 0),
		chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(pageInput+`.value`, &value), chromedptest.EvalInto(pageTitles, &titles),
	)
	expect(t, value == "" && titles == "", "module ran on another page: %q %q", value, titles)
}

func saveOptionalScreenshot(t *testing.T, ctx context.Context) {
	t.Helper()
	dir := os.Getenv("GOFASTR_SCREENSHOT_DIR")
	if dir == "" {
		return
	}
	var image []byte
	chromedptest.MustDo(t, ctx, chromedptest.Into(&image, chromedp.FullScreenshot(90)))
	file := must(os.CreateTemp(dir, "sitesearch-error-*.png"))(t)
	_, err := file.Write(image)
	closeErr := file.Close()
	noErr(t, err)
	noErr(t, closeErr)
	t.Logf("screenshot: %s", file.Name())
}

func pageUnavailable(t *testing.T, ctx context.Context, query, message string) {
	t.Helper()
	if err := chromedp.Do(ctx, pollExpr(pageStatus+` === `+jsString(message), 3*time.Second)); err != nil {
		var status string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(pageStatus, &status))
		t.Fatalf("failed query kept status %q: %v", status, err)
	}
	var cleared bool
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.querySelector('[data-search-page-list]').children.length === 0 && !document.querySelector('[data-search-page-pager]') && document.querySelector('[data-search-page]').getAttribute('data-search-page-query') === `+jsString(query)+` && `+pageInput+`.value === `+jsString(query)+` && location.search === '?q=' + encodeURIComponent(`+jsString(query)+`)`, &cleared))
	assert(t, cleared, "unavailable search retained stale state")
	saveOptionalScreenshot(t, ctx)
}

func failLiveSearch(failure string, site http.Handler) http.Handler {
	catalog := i18n.NewMapCatalog()
	catalog.Set("fr", reasonIndexUnavailable.Key(), i18n.Message{Text: "Index indisponible"})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Gofastr-Navigate") != "" && r.URL.Query().Get("q") == "valid" {
			if failure == "markup" {
				_, _ = w.Write([]byte("<main>not a search page</main>"))
			} else {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
			return
		}
		if failure == "translated" {
			r = r.WithContext(i18n.WithTranslator(i18n.WithContext(r.Context(), i18n.Locale{Tag: "fr"}), i18n.NewTranslator(catalog, "en")))
		}
		site.ServeHTTP(w, r)
	})
}

func TestPageClearsFailedLiveSearch(t *testing.T) {
	for _, failure := range []string{"status", "transport", "markup", "translated"} {
		t.Run(failure, func(t *testing.T) {
			message, server, ctx := reasonIndexUnavailable.English(), searchServer(t, 25, func(site http.Handler) http.Handler { return failLiveSearch(failure, site) }), chromedptest.Context(t)
			chromedptest.MustDo(t, ctx, chromedp.Navigate(server.URL+"/search?q=walrus"), pollExpr(pageModExpr+` && !!document.querySelector('[data-search-page-pager]')`, 0))
			if failure == "transport" {
				chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__gofastr.fetch = function () { return Promise.reject(new Error('offline')); };`))
			}
			chromedptest.MustDo(t, ctx, typeQuery("valid"))
			if failure == "translated" {
				message = "Index indisponible"
			}
			pageUnavailable(t, ctx, "valid", message)
		})
	}
}

func failExportFile(failure string, failing *atomic.Bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			match := failure == "module" && r.URL.Path == "/sitesearch-static.js" ||
				failure == "manifest" && r.URL.Path == Root+"manifest.json" ||
				failure == "shard" && strings.HasPrefix(r.URL.Path, Root+"t-")
			if match && failing.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func TestPageReportsExportLoadFailure(t *testing.T) {
	for _, failure := range []string{"module", "manifest", "shard"} {
		t.Run(failure, func(t *testing.T) {
			var failing atomic.Bool
			failing.Store(true)
			server, ctx := staticPage(t, "/search", 1, failExportFile(failure, &failing)), chromedptest.Context(t)
			chromedptest.MustDo(t, ctx, chromedp.Navigate(server.URL+"/search?q=form"))
			pageUnavailable(t, ctx, "form", reasonIndexUnavailable.English())
			failing.Store(false)
			chromedptest.MustDo(t, ctx, typeQuery("form"), pollExpr(pageTitles+` !== ''`, 0))
		})
	}
}

func TestPageClearsFailedMore(t *testing.T) {
	var failing atomic.Bool
	server := staticPage(t, "/search", 1, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if failing.Load() && strings.HasPrefix(r.URL.Path, Root+"p") {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	ctx := chromedptest.Context(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(server.URL+"/search?q=form"), pollExpr(`!!document.querySelector('[data-search-page-pager] button')`, 0))
	failing.Store(true)
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`[data-search-page-pager] button`)))
	pageUnavailable(t, ctx, "form", reasonIndexUnavailable.English())
}

func TestPageDropsStaleFailure(t *testing.T) {
	server, ctx := staticPage(t, "/search", 1), chromedptest.Context(t)
	var kept bool
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(server.URL+"/search?q=form"), pollExpr(pageTitles+` !== ''`, 0),
		chromedp.Evaluate[chromedp.Void](`const find = window.__gofastr._sitesearch.staticFind;
window.__gofastr._sitesearch.staticFind = function (q, limit) {
  if (q === 'cafe') return new Promise(function (_, fail) { window.failOld = fail; });
  return find(q, limit);
};`),
		typeQuery("cafe"), pollExpr(`!!window.failOld`, 0),
		typeQuery("table"), pollExpr(pageStatus+`.includes('“table”') && `+pageTitles+` !== ''`, 0),
		chromedp.Evaluate[chromedp.Void](`window.failOld(new Error('old query failed'));`),
		chromedp.Evaluate[chromedp.Void](`new Promise(ok => requestAnimationFrame(() => ok(true)))`),
		chromedptest.EvalInto(pageStatus+`.includes('“table”') && `+pageTitles+` !== '' && location.search === '?q=table'`, &kept),
	)
	assert(t, kept, "stale failure cleared newer results")
}

func checkKernelMarkup(t *testing.T, markup string) {
	t.Helper()
	received := make(chan string, 1)
	server := searchServer(t, 3, func(site http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Gofastr-Navigate") != "" {
				select {
				case received <- r.Header.Get("X-Gofastr-Markup"):
				default:
				}
			}
			site.ServeHTTP(w, r)
		})
	})
	ctx := chromedptest.Context(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(server.URL+"/search"), pollExpr(pageModExpr, 0),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr._markup = `+jsString(markup)+`;`), typeQuery("valid"))
	select {
	case got := <-received:
		assert(t, got == markup, "markup = %q, want %q", got, markup)
	case <-time.After(5 * time.Second):
		t.Fatal("typing never fetched search results")
	}
}

func TestPageUsesKernelMarkup(t *testing.T) {
	for _, markup := range []string{"", "2", "future-9"} {
		name := markup
		if name == "" {
			name = "older kernel"
		}
		t.Run(name, func(t *testing.T) { checkKernelMarkup(t, markup) })
	}
}

func policyRedirect(mode string, site http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Gofastr-Navigate") != "" && r.URL.Path == "/search" {
			target := "/docs/forms?source=" + mode
			switch mode {
			case "location":
				w.Header().Set("X-Gofastr-Location", target)
			case "redirect":
				http.Redirect(w, r, target, http.StatusSeeOther)
			case "document":
				w.Header().Set("X-Gofastr-Document", "http://"+r.Host+target)
			}
			return
		}
		site.ServeHTTP(w, r)
	})
}

func TestPageFollowsPolicyRedirects(t *testing.T) {
	for _, mode := range []string{"location", "redirect", "document"} {
		t.Run(mode, func(t *testing.T) {
			server, ctx := searchServer(t, 1, func(site http.Handler) http.Handler { return policyRedirect(mode, site) }), chromedptest.Context(t, chromedptest.Timeout(10*time.Second))
			var sameDocument bool
			var query string
			chromedptest.MustDo(t, ctx,
				chromedp.Navigate(server.URL+"/search"), pollExpr(pageModExpr, 0),
				chromedp.Evaluate[chromedp.Void](`window.searchDocument = true`), typeQuery("valid"),
				chromedp.WaitVisible(`//h1[normalize-space()='Forms']`),
				pollExpr(`location.pathname === '/docs/forms' && !document.querySelector('[data-search-page]')`, 4*time.Second),
				chromedptest.EvalInto(`window.searchDocument === true`, &sameDocument), chromedptest.EvalInto(`location.search`, &query),
			)
			assert(t, sameDocument == (mode != "document") && query == "?source="+mode, "sameDocument=%v query=%q", sameDocument, query)
		})
	}
}

const sessionSpy = `window.invalidations = []; window.sent = []; window.received = [];
const invalidate = window.__gofastr.invalidate;
window.__gofastr.invalidate = function (path) { window.invalidations.push(path); return invalidate.call(this, path); };
const fetchPage = window.__gofastr.fetch;
window.__gofastr.fetch = async function (url, options) {
  const q = new URL(url, location.href).searchParams.get('q'); window.sent.push(q);
  const response = await fetchPage.call(this, url, options); window.received.push(q); return response;
};`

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
		chromedp.Navigate(server.URL+"/search"), pollExpr(pageModExpr, 10*time.Second),
		chromedp.Evaluate[chromedp.Void](metaSetup+sessionSpy),
		typeQuery("val"), pollExpr(`window.sent.includes('val')`, 0),
		typeQuery("valid"), pollExpr(pageStatus+` === '1 result for “valid”'`, 0),
	)
	unblock()
	var token string
	var invalidations []string
	chromedptest.MustDo(t, ctx, pollExpr(`window.received.includes('val')`, 0),
		chromedptest.EvalInto(`document.querySelector('meta[name="gofastr-sse"]')?.content || ''`, &token),
		chromedptest.EvalInto(`window.invalidations`, &invalidations),
	)
	expect(t, !withMeta || token == "/__gofastr/sse?session=fresh&tab=fresh", "stream meta = %q", token)
	expect(t, len(invalidations) == 1 && invalidations[0] == "*", "invalidations = %v", invalidations)
}

func TestPageKeepsFreshSession(t *testing.T) {
	for _, withMeta := range []bool{true, false} {
		t.Run(map[bool]string{true: "with_meta", false: "without_meta"}[withMeta], func(t *testing.T) { keepsFreshSession(t, withMeta) })
	}
}
