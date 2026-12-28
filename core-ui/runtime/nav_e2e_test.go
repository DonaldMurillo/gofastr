package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The kernel hands a loaded module's scanner each inserted node, so a swap or append whose root IS the marked.
func TestModulesWireInsertedRoot(t *testing.T) {
	chromedptest.Parallel(t)
	page := `<!doctype html><html><head><title>arrival</title></head><body>
<textarea data-cui-autogrow></textarea>
<div data-cui-dropdown-wrap><button data-cui-dropdown aria-expanded="false">a</button><div data-cui-dropdown-panel hidden>p</div></div>
<input id="src" value="abcd">
<div id="slot"></div>
<script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, nil)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	loaded := `(function(){var l=window.__gofastr&&window.__gofastr.loadedModules;return !!(l&&l.textarea&&l.dropdown&&l.widgethelpers);})()`
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`!!(window.__gofastr && window.__gofastr.loadModule)`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadModule('widgethelpers'), true`), chromedp.Poll[chromedp.Void](loaded, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`(function(){
			var slot = document.getElementById('slot');
			function add(html){ var t = document.createElement('template'); t.innerHTML = html; slot.appendChild(t.content.firstElementChild); }
			try { localStorage.setItem('gofastr.persist.k', 'saved'); } catch (_) {}
			add('<textarea id="ta" data-cui-autogrow></textarea>');
			add('<input id="ps" data-cui-persist-storage="k">');
			add('<input id="clr" data-cui-clear-on-esc value="x">');
			add('<span id="cnt" data-cui-charcount-source="#src"></span>');
			add('<span id="tick" data-cui-tick-elapsed="' + (Date.now() - 2000) + '"></span>');
			add('<form id="vf" data-cui-disable-when-invalid><input required><button id="vb" type="submit">go</button></form>');
			add('<form id="ef" data-cui-submit-on-enter><textarea id="et"></textarea></form>');
			document.getElementById('ef').addEventListener('submit', function (e) { e.preventDefault(); window.__entered = true; });
			add('<div id="dd" data-cui-dropdown-wrap data-cui-dropdown-open><button id="ddt" data-cui-dropdown aria-expanded="false">b</button><div data-cui-dropdown-panel hidden>q</div></div>');
		})()`), chromedp.Sleep(400*time.Millisecond), chromedp.Evaluate[chromedp.Void](`(function(){
			var c = document.getElementById('clr');
			c.dispatchEvent(new KeyboardEvent('keydown', {key:'Escape', bubbles:true, cancelable:true}));
			document.getElementById('et').dispatchEvent(new KeyboardEvent('keydown', {key:'Enter', bubbles:true, cancelable:true}));
		})()`), chromedp.Sleep(100*time.Millisecond))
	var dead []string
	for _, c := range []struct{ name, expr string }{
		{"textarea autogrow", `(s => s.height !== '' || s.fieldSizing === 'content')(document.getElementById('ta').style)`},
		{"persist-storage", `document.getElementById('ps').value === 'saved'`},
		{"clear-on-esc", `document.getElementById('clr').value === ''`},
		{"charcount", `document.getElementById('cnt').textContent !== ''`},
		{"tick-elapsed", `document.getElementById('tick').textContent !== ''`},
		{"disable-when-invalid", `document.getElementById('vb').disabled === true`},
		{"submit-on-enter", `window.__entered === true`},
		{"dropdown open state", `document.getElementById('ddt').getAttribute('aria-expanded') === 'true'`},
	} {
		var ok bool
		if err := chromedp.Do(ctx, chromedptest.EvalInto(c.expr, &ok)); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !ok {
			dead = append(dead, c.name)
		}
	}
	if len(dead) > 0 {
		t.Errorf("inserted root never wired: %s", strings.Join(dead, ", "))
	}
}

// Pages for the gofastr:beforenavigate contract (#217): two known routes, #go is a link the router intercepts.
func beforeNavigatePage() string {
	return `<!doctype html><html><head><title>beforenavigate</title>
  <script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/other"}]</script>
</head><body>
  <nav aria-label="Primary">
    <a id="selfhash" href="/#top">Top</a>
    <a id="go" href="/other#section">Other</a>
    <a id="upper" href="/other" target="_SELF">Other, shouting</a>
    <a id="blank" href="/other" target="_blank">Other, new tab</a>
  </nav>
  <svg width="20" height="20" aria-hidden="true"><a id="svglink" href="/other"><rect id="svgrect" width="20" height="20" fill="#ccc"></rect></a></svg>
  <nav aria-label="Secondary">
  </nav>
  <main>home screen</main>
  <span id="ready">ready</span>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`
}

func beforeNavigateServer(t *testing.T, spaFetches *atomic.Int32) *httptest.Server {
	t.Helper()

	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/", spaPartial(spaFetches, "other", "", `<p>other screen</p>`, beforeNavigatePage()))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// TestBeforeNavigateCancelStopsRouter: a listener that cancels gofastr:beforenavigate claims the click.
func TestBeforeNavigateCancelStopsRouter(t *testing.T) {
	chromedptest.Parallel(t)
	var fetches atomic.Int32
	srv := beforeNavigateServer(t, &fetches)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var path, stamp string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Evaluate[chromedp.Void](`window.__bnStamp = 'alive';
			document.addEventListener('gofastr:beforenavigate', function (e) { e.preventDefault(); });`), chromedp.Click(chromedp.ID(`go`)), chromedp.Sleep(700*time.Millisecond), chromedptest.EvalInto(`location.pathname`, &path), chromedptest.EvalInto(`window.__bnStamp || 'gone'`, &stamp))
	if path != "/" {
		t.Errorf("cancelled gofastr:beforenavigate must leave the URL alone, at %q", path)
	}
	if n := fetches.Load(); n != 0 {
		t.Errorf("cancelled gofastr:beforenavigate must not fetch the target partial, got %d SPA fetches", n)
	}
	if stamp != "alive" {
		t.Error("cancelled gofastr:beforenavigate must not become a hard page load — window stamp was wiped")
	}
}

// TestBeforeNavigateDetailProceeds: without cancellation the event fires on the anchor with href/path/hash/anchor in.
func TestBeforeNavigateDetailProceeds(t *testing.T) {
	chromedptest.Parallel(t)
	var fetches atomic.Int32
	srv := beforeNavigateServer(t, &fetches)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var detail, path string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Evaluate[chromedp.Void](`window.__bn = [];
			document.addEventListener('gofastr:beforenavigate', function (e) {
				window.__bn.push({
					href: e.detail.href, path: e.detail.path, hash: e.detail.hash,
					anchorId: e.detail.anchor && e.detail.anchor.id,
					bubbles: e.bubbles, cancelable: e.cancelable,
				});
			});`), chromedp.Click(chromedp.ID(`go`)), chromedp.Sleep(700*time.Millisecond), chromedptest.EvalInto(`JSON.stringify(window.__bn[0] || null)`, &detail), chromedptest.EvalInto(`location.pathname + location.hash`, &path))
	if detail == "" || detail == "null" {
		t.Fatal("gofastr:beforenavigate never fired for a click the router intercepts")
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(detail), &got); err != nil {
		t.Fatalf("detail did not parse: %v (%s)", err, detail)
	}
	for k, w := range map[string]string{
		"href":     "/other#section",
		"path":     "/other",
		"hash":     "#section",
		"anchorId": "go",
	} {
		if got[k] != w {
			t.Errorf("detail.%s = %v, want %q", k, got[k], w)
		}
	}
	if got["bubbles"] != true || got["cancelable"] != true {
		t.Errorf("event must bubble and be cancelable, got bubbles=%v cancelable=%v", got["bubbles"], got["cancelable"])
	}
	if path != "/other#section" {
		t.Errorf("uncancelled gofastr:beforenavigate must let the navigation proceed, at %q", path)
	}
	if n := fetches.Load(); n < 1 {
		t.Error("uncancelled navigation must fetch the target partial — test is vacuous")
	}
}

// TestBeforeNavigateSkipsSamePathFragment: a link whose only diff from the current URL is the #fragment is NOT.
func TestBeforeNavigateSkipsSamePathFragment(t *testing.T) {
	chromedptest.Parallel(t)
	var fetches atomic.Int32
	srv := beforeNavigateServer(t, &fetches)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var seen, path, stamp string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Evaluate[chromedp.Void](`window.__bnStamp = 'alive';
			document.addEventListener('gofastr:beforenavigate', function () {
				window.__bnSeen = (window.__bnSeen || 0) + 1;
			});`), chromedp.Click(chromedp.ID(`selfhash`)), chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(`String(window.__bnSeen || 0)`, &seen), chromedptest.EvalInto(`location.pathname + location.hash`, &path), chromedptest.EvalInto(`window.__bnStamp || 'gone'`, &stamp))
	if seen != "0" {
		t.Errorf("gofastr:beforenavigate fired %s time(s) for a same-path #fragment click the router does not intercept", seen)
	}
	if path != "/#top" {
		t.Errorf("same-path #fragment click must fall through to native hash behavior, at %q", path)
	}
	if stamp != "alive" {
		t.Error("same-path #fragment click must stay a same-document navigation — window stamp was wiped")
	}
}

// TestUppercaseSelfTargetIsSoftNavigated: HTML matches the underscore target keywords ASCII-case-insensitively, so.
func TestUppercaseSelfTargetIsSoftNavigated(t *testing.T) {
	chromedptest.Parallel(t)
	var fetches atomic.Int32
	srv := beforeNavigateServer(t, &fetches)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var path, stamp string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Evaluate[chromedp.Void](`window.__upStamp = 'alive'`), chromedp.Click(chromedp.ID(`upper`)), chromedp.Sleep(700*time.Millisecond), chromedptest.EvalInto(`location.pathname`, &path), chromedptest.EvalInto(`window.__upStamp || 'gone'`, &stamp))
	if path != "/other" {
		t.Errorf("target=\"_SELF\" did not navigate, at %q", path)
	}
	if stamp != "alive" {
		t.Error(`target="_SELF" became a full page load; the underscore keywords match case-insensitively, so it is _self and the router owns it`)
	}
	if n := fetches.Load(); n < 1 {
		t.Error("no SPA partial was fetched — the router did not take the click")
	}
}

// The other half, and the reason the guard is not simply deleted: a real non-_self target must still fall through to the browser.
func TestBlankTargetStillEscapesTheRouter(t *testing.T) {
	chromedptest.Parallel(t)
	var fetches atomic.Int32
	srv := beforeNavigateServer(t, &fetches)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var path, fired string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Evaluate[chromedp.Void](`window.__bnFired = 'no';
			document.addEventListener('gofastr:beforenavigate', function () { window.__bnFired = 'yes'; });`), chromedp.Click(chromedp.ID(`blank`)), chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(`location.pathname`, &path), chromedptest.EvalInto(`window.__bnFired`, &fired))
	if path != "/" {
		t.Errorf("target=\"_blank\" must not be soft-navigated in place, at %q", path)
	}
	if fired != "no" {
		t.Error(`gofastr:beforenavigate fired for a target="_blank" click; the router must not claim it`)
	}
	if n := fetches.Load(); n != 0 {
		t.Errorf("target=\"_blank\" must not fetch a partial, got %d", n)
	}
}

// An SVG <a href> matches a[href] and closest() reaches it from a child, but SVGAElement.target is an.
func TestSVGAnchorDoesNotBreakTheClickPath(t *testing.T) {
	chromedptest.Parallel(t)
	var fetches atomic.Int32
	srv := beforeNavigateServer(t, &fetches)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var errs, path string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Evaluate[chromedp.Void](`window.__errs = [];
			window.addEventListener('error', function (e) { window.__errs.push(String(e.message)); });
			document.addEventListener('click', function (e) {
				if (e.target.closest && e.target.closest('svg')) e.preventDefault();
			});`), chromedp.Click(chromedp.ID(`svgrect`)), chromedp.Sleep(400*time.Millisecond), chromedptest.EvalInto(`JSON.stringify(window.__errs || ['COLLECTOR-GONE'])`, &errs), chromedptest.EvalInto(`location.pathname`, &path))
	if errs != "[]" {
		t.Errorf("clicking an SVG link threw in the router's click handler: %s", errs)
	}
	if path != "/" {
		t.Errorf("SVG link was navigated in place, at %q; the router does not claim SVG anchors", path)
	}
	if n := fetches.Load(); n != 0 {
		t.Errorf("SVG link fetched a partial, got %d", n)
	}
}

// compCSSServer serves a page whose head links app.css with the cascade anchor the host emits (#cui-app-css).
func compCSSServer(t *testing.T, fails int32, extra ...string) (*httptest.Server, *atomic.Int32) {
	t.Helper()

	var hits atomic.Int32
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	mux.HandleFunc("/app.css", func(w http.ResponseWriter, _ *http.Request) {
		writeCSS(w, `[data-cui-comp="lazy"] .x{color:rgb(0, 0, 255)}`)
	})
	mux.HandleFunc("/css/lazy.css", func(w http.ResponseWriter, _ *http.Request) {
		if hits.Add(1) <= fails {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/css")
		w.Header().Set("Cache-Control", "no-store")
		w.Write([]byte(`[data-cui-comp="lazy"] .x{color:rgb(255, 0, 0);font-weight:700}`))
	})
	mux.HandleFunc("/bundle-down.css", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	head, body := "", ""
	if len(extra) == 2 {
		head, body = extra[0], extra[1]
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head>`+head+
			`<link rel="stylesheet" href="/app.css" id="cui-app-css">`+
			`<script>window.__gofastr_catalog={"lazy":{stylePath:"/css/lazy.css",version:"1"}};</script>`+
			`</head><body><div id="host">`+body+`</div><script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, &hits
}

const insertLazy = `(() => { const d = document.createElement('div'); d.setAttribute('data-cui-comp', 'lazy');
  d.innerHTML = '<span class="x">x</span>'; document.getElementById('host').appendChild(d); window.__gofastr.scanAndLoadCSS(document.getElementById('host')); return 0; })()`

// A component whose sheet loads after first paint (an island swap, a poll, a navigation) must keep the server head's.
func TestLazyComponentSheetLandsBeforeAppCSS(t *testing.T) {
	chromedptest.Parallel(t)
	srv, _ := compCSSServer(t, 0)
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	var color string
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.Poll[chromedp.Void](`!!window.__gofastr`), chromedp.Evaluate[chromedp.Void](insertLazy), chromedp.Poll[chromedp.Void](`getComputedStyle(document.querySelector('[data-cui-comp=lazy] .x')).fontWeight === '700'`), chromedptest.EvalInto(`getComputedStyle(document.querySelector('[data-cui-comp=lazy] .x')).color`, &color))
	if color != "rgb(0, 0, 255)" {
		t.Errorf("lazy component color = %s, want the host's app.css override rgb(0, 0, 255)", color)
	}
}

// A sheet fetch that fails (a 503 mid-deploy) must not pin the component unstyled for the rest of the visit: the.
func TestFailedComponentSheetIsRetried(t *testing.T) {
	chromedptest.Parallel(t)
	srv, hits := compCSSServer(t, 1)
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.Poll[chromedp.Void](`!!window.__gofastr`), chromedp.Evaluate[chromedp.Void](insertLazy))
	deadline := time.Now().Add(5 * time.Second)
	for hits.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	// Inserted again and again right after the failure (a poll or push region swapping): the failed sheet is not.
	for range 5 {
		chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](insertLazy))
		time.Sleep(100 * time.Millisecond)
	}
	if n := hits.Load(); n != 1 {
		t.Errorf("the failed sheet was requested %d times inside its cooldown, want 1", n)
	}
	// After the cooldown, the marker appearing again asks again.
	time.Sleep(3 * time.Second)
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](insertLazy),
		chromedp.Poll[chromedp.Void](`getComputedStyle(document.querySelector('[data-cui-comp=lazy] .x')).fontWeight === '700'`, chromedp.WithPollingTimeout(5*time.Second)),
	); err != nil {
		t.Fatalf("the failed sheet was never fetched again (%d requests): %v", hits.Load(), err)
	}
}

// The head's bundle link names the sheets it covers, and boot seeds those names as loaded so the scanner does not fetch them twice.
func TestFailedBundleLeavesItsNamesToTheScanner(t *testing.T) {
	chromedptest.Parallel(t)
	srv, hits := compCSSServer(t, 0,
		`<link rel="stylesheet" href="/bundle-down.css" data-cui-bundle="lazy">`,
		`<div data-cui-comp="lazy"><span class="x">x</span></div>`)
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.Poll[chromedp.Void](`getComputedStyle(document.querySelector('[data-cui-comp=lazy] .x')).fontWeight === '700'`, chromedp.WithPollingTimeout(5*time.Second)),
	); err != nil {
		t.Fatalf("the component stayed unstyled behind its failed bundle (%d own-sheet requests): %v", hits.Load(), err)
	}
}

// Markup written by a path that does not scan for sheets itself (a compiled action's updateHTML or fetchPage, a.
func TestInsertedMarkupLoadsItsSheets(t *testing.T) {
	chromedptest.Parallel(t)
	srv, _ := compCSSServer(t, 0)
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "markup from updateHTML never loaded its component sheet", chromedp.Navigate(srv.URL+"/"), chromedp.Poll[chromedp.Void](`!!window.__gofastr`), chromedp.Evaluate[chromedp.Void](`window.__gofastr.updateHTML('#host', '<div data-cui-comp="lazy"><span class="x">x</span></div>'); 0`), chromedp.Poll[chromedp.Void](`getComputedStyle(document.querySelector('[data-cui-comp=lazy] .x')).fontWeight === '700'`, chromedp.WithPollingTimeout(5*time.Second)))
}

// docShellSite exercises the document-shell contract (#408 + #411): the outermost layout layer carries data-cui-lang.
type docShellSite struct {
	srv  *httptest.Server
	mu   sync.Mutex
	full map[string]int
	part map[string]int
}

func (c *docShellSite) record(path string, partial bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if partial {
		c.part[path]++
	} else {
		c.full[path]++
	}
}

const docShellRoutes = `<script type="application/json" id="gofastr-routes">[` +
	`{"path":"/en/x","layouts":["l:docs-en"]},` +
	`{"path":"/es/x","layouts":["l:docs-es"]},` +
	`{"path":"/g/en/x","layouts":["l:site","g:/g/en/:docs"]},` +
	`{"path":"/g/es/x","layouts":["l:site","g:/g/es/:docs"]},` +
	`{"path":"/p/en","layouts":[]},` +
	`{"path":"/p/es","layouts":[]}` +
	`]</script>`

func docShellBody(lang, label string) string {
	return `<a href="#main-content" class="skip-link" data-skip-link>` + label + `</a>`
}

// keyedPage: one layout name ("docs"), one layer, per-language key. This is
// the #408 shape: identity varies by language, the CSS contract does not.
func keyedPage(lang, key, label, id, linkID, linkHref, linkText string) string {
	return `<!doctype html><html lang="` + lang + `"><head><title>` + id + `</title>` + docShellRoutes + `</head><body>` +
		docShellBody(lang, label) +
		`<div data-cui-layout="docs" data-cui-layout-key="` + key + `" data-cui-lang="` + lang + `" data-cui-skip-label="` + label + `" class="layout-docs">` +
		`<main role="main" tabindex="-1" data-cui-layout-slot="` + key + `">` +
		`<h1 id="` + id + `">` + id + `</h1><a id="` + linkID + `" href="` + linkHref + `">` + linkText + `</a>` +
		`</main></div><script src="/__gofastr/runtime.js"></script></body></html>`
}

// sharedRootPage: the site shell (l:site) is layer 0 and carries the doc markers on a full render; a partial to the.
func sharedRootPage(lang, groupPrefix, groupKey, label, id, linkID, linkText string) string {
	return `<!doctype html><html lang="` + lang + `"><head><title>` + id + `</title>` + docShellRoutes + `</head><body>` +
		docShellBody(lang, label) +
		`<div data-cui-layout="site" data-cui-layout-key="l:site" data-cui-lang="` + lang + `" data-cui-skip-label="` + label + `" class="layout-site">` +
		`<header id="site-header">` + lang + `</header>` +
		`<main role="main" tabindex="-1" data-cui-layout-slot="l:site">` +
		`<div class="cui-screen-group" data-cui-screen-group="` + groupPrefix + `">` +
		`<div data-cui-layout="docs" data-cui-layout-key="` + groupKey + `" class="layout-docs">` +
		`<div class="layout-content" tabindex="-1" data-cui-layout-slot="` + groupKey + `">` +
		`<h1 id="` + id + `">` + id + `</h1><a id="` + linkID + `" href="/g/es/x">` + linkText + `</a>` +
		`</div></div></div>` +
		`</main></div><script src="/__gofastr/runtime.js"></script></body></html>`
}

// sharedRootPartial: the fragment the server sends for /g/en/x → /g/es/x:
// only the group layer re-renders, and it carries the fresh markers.
func sharedRootPartial(lang, label, groupPrefix, groupKey, id string) string {
	return `<div class="cui-screen-group" data-cui-screen-group="` + groupPrefix + `">` +
		`<div data-cui-layout="docs" data-cui-layout-key="` + groupKey + `" data-cui-lang="` + lang + `" data-cui-skip-label="` + label + `" class="layout-docs">` +
		`<div class="layout-content" tabindex="-1" data-cui-layout-slot="` + groupKey + `">` +
		`<h1 id="` + id + `">` + id + `</h1>` +
		`</div></div></div>`
}

// plainPage: a layout-less page.
func plainPage(lang, label, id, linkID, linkHref, linkText string) string {
	return `<!doctype html><html lang="` + lang + `"><head><title>` + id + `</title>` + docShellRoutes + `</head><body>` +
		docShellBody(lang, label) +
		`<main id="main-content" role="main" tabindex="-1" data-cui-lang="` + lang + `" data-cui-skip-label="` + label + `">` +
		`<h1 id="` + id + `">` + id + `</h1><a id="` + linkID + `" href="` + linkHref + `">` + linkText + `</a>` +
		`</main><script src="/__gofastr/runtime.js"></script></body></html>`
}

const (
	skipEN = "Skip to main content"
	skipES = "Saltar al contenido principal"
)

func newDocShellSite(t *testing.T) *docShellSite {
	t.Helper()

	c := &docShellSite{full: map[string]int{}, part: map[string]int{}}

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	// Keyed single-layer shells: disjoint chains, the runtime must
	// full-fetch and replace the shell (never a partial).
	mux.HandleFunc("/en/x", func(w http.ResponseWriter, _ *http.Request) {
		c.record("/en/x", false)
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, keyedPage("en", "l:docs-en", skipEN, "en-screen", "to-es", "/es/x", "ES"))
	})
	mux.HandleFunc("/es/x", func(w http.ResponseWriter, _ *http.Request) {
		c.record("/es/x", false)
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, keyedPage("es", "l:docs-es", skipES, "es-screen", "to-en", "/en/x", "EN"))
	})
	// Shared-root shells: one site shell (l:site), per-language group
	// layers; a partial swaps the group layer only.
	sharedRootShell := func(path, lang, linkID, linkText string) {
		skip := skipEN
		if lang != "en" {
			skip = skipES
		}
		prefix := "/g/" + lang + "/"
		key := "g:" + prefix + ":docs"
		screen := "g-" + lang + "-screen"
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			partial := r.Header.Get("X-Gofastr-Navigate") == "1"
			c.record(path, partial)
			w.Header().Set("Content-Type", "text/html")
			if partial {
				w.Header().Set("X-Gofastr-Partial", "true")
				w.Header().Set("X-Gofastr-Title", "g-"+lang)
				w.Header().Set("X-Gofastr-Swap", "l:site")
				fmt.Fprint(w, sharedRootPartial(lang, skip, prefix, key, screen))
				return
			}
			fmt.Fprint(w, sharedRootPage(lang, prefix, key, skip, screen, linkID, linkText))
		})
	}
	sharedRootShell("/g/en/x", "en", "g-to-es", "ES")
	sharedRootShell("/g/es/x", "es", "g-to-en", "EN")

	mux.HandleFunc("/p/en", func(w http.ResponseWriter, r *http.Request) {
		c.record("/p/en", r.Header.Get("X-Gofastr-Navigate") == "1")
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, plainPage("en", skipEN, "p-en-screen", "p-to-es", "/p/es", "ES"))
	})
	mux.HandleFunc("/p/es", func(w http.ResponseWriter, r *http.Request) {
		partial := r.Header.Get("X-Gofastr-Navigate") == "1"
		c.record("/p/es", partial)
		w.Header().Set("Content-Type", "text/html")
		if partial {
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", "p-es")
			w.Header().Set("X-Gofastr-Swap", "doc:es")
			fmt.Fprint(w, `<h1 id="p-es-screen">p-es-screen</h1>`)
			return
		}
		fmt.Fprint(w, plainPage("es", skipES, "p-es-screen", "p-to-en", "/p/en", "EN"))
	})

	c.srv = httptest.NewServer(mux)
	t.Cleanup(c.srv.Close)
	return c
}

// A per-language keyed shell (WithKey) makes a language switch a cross-chain navigation: the shell element is.
func TestKeyedShellSwapSyncsDocLangAndSkip(t *testing.T) {
	chromedptest.Parallel(t)
	site := newDocShellSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var lang, skip, result string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(site.srv.URL+"/en/x"), chromedp.WaitVisible(chromedp.ID(`en-screen`)), chromedptest.EvalInto(`window.__survived = true;
			document.querySelector('[data-cui-layout-key]').dataset.stamp = 'old';
			document.documentElement.lang`, &lang), chromedptest.EvalInto(`document.querySelector('[data-skip-link]').textContent`, &skip), chromedp.Click(chromedp.ID(`to-es`)), chromedp.WaitVisible(chromedp.ID(`es-screen`)), chromedptest.EvalInto(`[
			document.documentElement.lang,
			document.querySelector('[data-skip-link]').textContent,
			window.__survived === true,
			document.querySelector('[data-cui-layout-key="l:docs-en"]') === null,
			!!document.querySelector('[data-cui-layout-key="l:docs-es"][data-cui-lang="es"]'),
		].join('|')`, &result))
	if lang != "en" || skip != skipEN {
		t.Fatalf("initial page: lang=%q skip=%s, want en/%s", lang, skip, skipEN)
	}
	parts := strings.Split(result, "|")
	if len(parts) != 5 {
		t.Fatalf("probe returned %q", result)
	}
	gotLang, gotSkip, noReload, gone, there := parts[0], parts[1], parts[2] == "true", parts[3] == "true", parts[4] == "true"
	if gotLang != "es" {
		t.Errorf("documentElement.lang = %q after /es/x, want es", gotLang)
	}
	if gotSkip != skipES {
		t.Errorf("skip link = %q after /es/x, want %q", gotSkip, skipES)
	}
	if !noReload {
		t.Error("navigation hard-reloaded the document (window flag lost)")
	}
	if !gone || !there {
		t.Errorf("keyed shell must be replaced: old gone=%v new present=%v", gone, there)
	}
	if site.part["/es/x"] != 0 {
		t.Errorf("cross-chain language nav used %d partial fetches; must full-fetch", site.part["/es/x"])
	}
}

// Same outer key on both sides keeps the shell node (the existing swap behavior) while the swapped payload's markers.
func TestSharedShellKeepsNodeSyncsDocLang(t *testing.T) {
	chromedptest.Parallel(t)
	site := newDocShellSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var result string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(site.srv.URL+"/g/en/x"), chromedp.WaitVisible(chromedp.ID(`g-en-screen`)), chromedp.Evaluate[chromedp.Void](`document.getElementById('site-header').dataset.stamp = 'kept'`), chromedp.Click(chromedp.ID(`g-to-es`)), chromedp.WaitVisible(chromedp.ID(`g-es-screen`)), chromedptest.EvalInto(`[
			document.documentElement.lang,
			document.querySelector('[data-skip-link]').textContent,
			document.getElementById('site-header').dataset.stamp === 'kept',
			document.querySelector('[data-cui-screen-group]').getAttribute('data-cui-screen-group'),
			document.querySelector('[data-cui-layout="docs"]').getAttribute('data-cui-layout-key'),
		].join('|')`, &result))
	parts := strings.Split(result, "|")
	if len(parts) != 5 {
		t.Fatalf("probe returned %q", result)
	}
	if parts[3] != "/g/es/" || parts[4] != "g:/g/es/:docs" {
		t.Errorf("swapped group layer = %q / %q, want /g/es/ and g:/g/es/:docs", parts[3], parts[4])
	}
	if parts[0] != "es" {
		t.Errorf("documentElement.lang = %q, want es (markers must update on an in-chain swap)", parts[0])
	}
	if parts[1] != skipES {
		t.Errorf("skip link = %q, want %q", parts[1], skipES)
	}
	if parts[2] != "true" {
		t.Error("shared shell node was rebuilt although the root layer matches")
	}
	if site.part["/g/es/x"] == 0 {
		t.Error("in-chain language nav did not use a partial fetch")
	}
}

// TestLayoutlessLangSwitchFetchesFullPage: two layout-less pages have no layer to carry the doc markers, so the.
func TestLayoutlessLangSwitchFetchesFullPage(t *testing.T) {
	chromedptest.Parallel(t)
	site := newDocShellSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var result string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(site.srv.URL+"/p/en"), chromedp.WaitVisible(chromedp.ID(`p-en-screen`)), chromedp.Evaluate[chromedp.Void](`window.__stay = 1`), chromedp.Click(chromedp.ID(`p-to-es`)), chromedp.WaitVisible(chromedp.ID(`p-es-screen`)), chromedptest.EvalInto(`[
			document.documentElement.lang,
			document.querySelector('[data-skip-link]').textContent,
			window.__stay === 1,
			location.pathname,
		].join('|')`, &result))
	parts := strings.Split(result, "|")
	if len(parts) != 4 {
		t.Fatalf("probe returned %q", result)
	}
	if parts[0] != "es" {
		t.Errorf("documentElement.lang = %q, want es", parts[0])
	}
	if parts[1] != skipES {
		t.Errorf("skip link = %q, want %q", parts[1], skipES)
	}
	if parts[2] != "true" {
		t.Error("the language switch hard-reloaded the page")
	}
	if parts[3] != "/p/es" {
		t.Errorf("location = %q, want /p/es", parts[3])
	}
	// Exactly one partial try and one full fetch: the recovery used to
	// re-enter the partial branch for a layout-less destination and loop.
	if site.part["/p/es"] != 1 || site.full["/p/es"] != 1 {
		t.Errorf("want one partial try then one full fetch, got partial=%d full=%d", site.part["/p/es"], site.full["/p/es"])
	}
}

// startDocStateServer serves runtime.js plus a minimal page for exercising the __gofastr.doc global-document-state module.
func startDocStateServer(t *testing.T) string {
	t.Helper()

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeHTML(w, `<!doctype html>
<html>
<head><title>doc state e2e</title></head>
<body>
  <div id="cui-toast-fallback" data-ssr="1"></div>
  <span id="ready">ready</span>
  <script src="/__gofastr/runtime.js"></script>
</body>
</html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

// evalOnDocState opens the doc-state page, waits for its #ready marker
// and evaluates expr in the browser, returning the string result.
func evalOnDocState(t *testing.T, expr string) string {
	t.Helper()
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var got string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(startDocStateServer(t)), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedptest.EvalInto(expr, &got))
	return got
}

// TestDocScrollLockRefcount proves the scroll lock is owner-refcounted: two lockers → unlock one keeps the.
func TestDocScrollLockRefcount(t *testing.T) {
	chromedptest.Parallel(t)
	got := evalOnDocState(t, `(() => {
			const D = window.__gofastr.doc;
			const ov = () => document.documentElement.style.overflow;
			const out = [];
			D.lockScroll('a');
			D.lockScroll('b');
			out.push(ov());          // both held → hidden
			D.lockScroll('a');       // re-lock by same owner is idempotent
			D.unlockScroll('a');
			out.push(ov());          // b still holds → hidden
			D.unlockScroll('b');
			out.push(ov());          // last owner gone → released
			D.unlockScroll('ghost'); // unknown owner → no-op, no throw
			out.push(ov());
			out.push(String(D.scrollLocked()));
			return out.join('|');
	})()`)
	if want := "hidden|hidden|||false"; got != want {
		t.Errorf("scroll-lock refcount sequence = %q, want %q", got, want)
	}
}

// TestDocSingletonSemantics proves singleton(id, factory): - creates once, appends to <body>, returns the same node.
func TestDocSingletonSemantics(t *testing.T) {
	chromedptest.Parallel(t)
	got := evalOnDocState(t, `(() => {
			const D = window.__gofastr.doc;
			const out = [];
			let made = 0;
			const factory = () => { made++; const d = document.createElement('div'); return d; };
			const a = D.singleton('cui-nav-toast', factory);
			const b = D.singleton('cui-nav-toast', factory);
			out.push(String(a === b));                       // same node
			out.push(String(made));                          // factory ran once
			out.push(String(a.parentElement === document.body));
			out.push(String(document.querySelectorAll('#cui-nav-toast').length));

			// SSR-provided element is adopted, factory NOT called.
			let ssrMade = 0;
			const s = D.singleton('cui-toast-fallback', () => { ssrMade++; return document.createElement('div'); });
			out.push(String(s.getAttribute('data-ssr')));    // the SSR node
			out.push(String(ssrMade));

			// Detach + reattach (what the full-shell swap triggers).
			a.remove();
			out.push(String(a.isConnected));
			D.reattach();
			out.push(String(a.isConnected && a.parentElement === document.body));

			// singleton() on a detached created element also re-adopts it
			// instead of minting a duplicate.
			a.remove();
			const c = D.singleton('cui-nav-toast', factory);
			out.push(String(c === a && made === 1 && a.isConnected));
			return out.join('|');
	})()`)
	if want := "true|1|true|1|1|0|false|true|true"; got != want {
		t.Errorf("singleton sequence = %q, want %q", got, want)
	}
}

// TestDocManifestGuardWarns proves the dev-guard: writes outside the frozen MANIFEST still land (warn, don't break.
func TestDocManifestGuardWarns(t *testing.T) {
	chromedptest.Parallel(t)
	got := evalOnDocState(t, `(() => {
			const D = window.__gofastr.doc;
			const warns = [];
			const orig = console.warn;
			console.warn = (...a) => warns.push(a.join(' '));
			try {
				D.setHtmlAttr('data-cui-os', 'other');       // manifest → silent
				D.bodyClass('cui-sse-up', true);             // manifest → silent
				const before = warns.length;
				D.setHtmlAttr('data-cui-rogue', '1');        // NOT in manifest
				D.bodyClass('fui-rogue-class', true);        // NOT in manifest
				D.removeHtmlAttr('data-cui-rogue');
				return [
					String(before),
					String(warns.length),
					String(warns.every(w => w.indexOf('rogue') !== -1)),
					String(document.body.classList.contains('fui-rogue-class')), // write still landed
					String(Object.isFrozen(D.MANIFEST) && Object.isFrozen(D.MANIFEST.htmlAttrs)),
				].join('|');
			} finally {
				console.warn = orig;
			}
	})()`)
	if want := "0|3|true|true|true"; got != want {
		t.Errorf("manifest guard sequence = %q, want %q", got, want)
	}
}

// The first-navigation focus-modality contract (the eval-2 fix): an outlet page's FIRST navigation demand-loads the.

// swapFocusState reads the active element's id and its :focus-visible
// match in one round trip.
func swapFocusState(ctx context.Context) (id string, ring bool, err error) {
	var m map[string]any
	if err = chromedp.Do(ctx, chromedptest.EvalInto(`(() => {
		const el = document.activeElement;
		return {id: el ? (el.id || el.tagName) : '',
			ring: !!(el && el.matches(':focus-visible'))};
	})()`, &m)); err != nil {
		return "", false, err
	}
	get := func(k string) string {
		if v, ok := m[k].(string); ok {
			return v
		}
		return ""
	}
	return get("id"), m["ring"] == true, nil
}

func TestFirstOutletNavigationFocusModality(t *testing.T) {
	chromedptest.Parallel(t)
	r := newDoubleClickRig(t, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "navigate", chromedp.Navigate(r.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goA`)))

	// Cold start: the outlet page loads nothing at boot (the opt-in handoff), so the first navigation is the one whose.
	var warm bool
	chromedptest.MustDof(t, ctx, "read module state", chromedptest.EvalInto(
		`!!(window.__gofastr.loadedModules && window.__gofastr.loadedModules['envelope'])`, &warm))
	if warm {
		t.Fatal("envelope module already loaded at boot — the cold first-navigation path is not under test")
	}

	// Mouse leg: a real click on the first navigation.
	chromedptest.MustDof(t, ctx, "click #goA", chromedp.Click(chromedp.ID(`goA`)))
	if !pollTrue(ctx, `document.querySelector('#main') && document.querySelector('#main').textContent.indexOf('MAIN-A') >= 0`) {
		t.Fatal("the first navigation's swap never applied")
	}
	id, ring, err := swapFocusState(ctx)
	if err != nil {
		t.Fatalf("read focus state: %v", err)
	}
	if id != "main" {
		t.Fatalf("after the mouse navigation the active element is %q, want the swap target #main", id)
	}
	if ring {
		t.Fatal("the FIRST mouse navigation painted the focus ring on the swapped region — the module missed the click's pointer modality")
	}

	// Keyboard leg: focus the second link, press Enter. The ring is
	// keyboard signal and must stay.
	chromedptest.MustDof(t, ctx, "keyboard activation", chromedp.Focus(chromedp.ID(`goB`)), chromedptest.PressEnter())
	if !pollTrue(ctx, `document.querySelector('#main') && document.querySelector('#main').textContent.indexOf('MAIN-B') >= 0`) {
		t.Fatal("the keyboard navigation's swap never applied")
	}
	id, ring, err = swapFocusState(ctx)
	if err != nil {
		t.Fatalf("read focus state: %v", err)
	}
	if id != "main" {
		t.Fatalf("after the keyboard navigation the active element is %q, want the swap target #main", id)
	}
	if !ring {
		t.Fatal("a keyboard navigation lost the focus ring — focusVisible must stay true for keyboard activations")
	}
}

// Locale prefixes (framework.WithLocalePrefixes): /es/b is the /b screen in Spanish.
func localePrefixSrv(t *testing.T) (*httptest.Server, func(string) (int, bool)) {
	t.Helper()
	return localePrefixSrvWith(t, "")
}

// localePrefixSrvWith puts outlet in each document's main, so a non-empty one hands navigation to the envelope module.
func localePrefixSrvWith(t *testing.T, outlet string) (*httptest.Server, func(string) (int, bool)) {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Readable cross-origin, preflight included, the worst case: the runtime must load it as a document, never swap it into this one.
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "*")
		writeHTML(w, `<!doctype html><html><head><title>o</title></head><body><main><h1 id="v">/x out</h1></main></body></html>`)
	}))
	t.Cleanup(other.Close)
	var mu sync.Mutex
	counts := map[string]int{}
	soft := map[string]bool{}
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		writeJS(w, js)
	})
	content := func(path string, n int) string {
		return fmt.Sprintf(`<h1 id="v">%s %d</h1>`+
			`<a id="to-a" href="/es/a">a</a><a id="to-b" href="/es/b">b</a><a id="to-en" href="/b">en</a><a id="to-redir" href="/es/redir">r</a>`+
			`<a id="to-hop" href="/es/hop">h</a><a id="to-jump" href="/es/jump">j</a><a id="to-stay" href="/es/stay">s</a>`+
			`<a id="to-out" href="/es/out">o</a><a id="to-hop-out" href="/es/hop-out">ho</a>`+
			`<a id="to-doc" href="/es/doc">d</a><a id="to-hop-doc" href="/es/hop-doc">hd</a><a id="to-doc-bad" href="/es/doc-bad">db</a>`, path, n)
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/es/redir":
			w.Header().Set("X-Gofastr-Location", "/b")
			w.WriteHeader(http.StatusOK)
			return
		case "/es/hop", "/es/jump":
			http.Redirect(w, r, "/b", http.StatusSeeOther)
			return
		case "/es/stay":
			http.Redirect(w, r, "/es/b", http.StatusSeeOther)
			return
		case "/es/out", "/es/hop-out":
			http.Redirect(w, r, other.URL+"/x", http.StatusSeeOther)
			return
		case "/es/doc", "/es/hop-doc":
			// uihost's answer to a policy sending the reader off the app: a script fetch gets the URL named, a document load the 303.
			if m := r.Header.Get("Sec-Fetch-Mode"); m == "cors" || m == "same-origin" {
				w.Header().Set("X-Gofastr-Document", other.URL+"/x")
				return
			}
			http.Redirect(w, r, other.URL+"/x", http.StatusSeeOther)
			return
		case "/es/doc-bad":
			w.Header().Set("X-Gofastr-Document", "javascript:window.__pwned=1")
			return
		case "/a", "/b", "/es/a", "/es/b":
		default:
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		counts[r.URL.Path]++
		n := counts[r.URL.Path]
		nav := r.Header.Get("X-Gofastr-Navigate") == "1"
		soft[r.URL.Path] = soft[r.URL.Path] || nav
		mu.Unlock()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if nav {
			w.Header().Set("X-Gofastr-Partial", "true")
			fmt.Fprint(w, content(r.URL.Path, n))
			return
		}
		// The header outlives a soft navigation: a language switcher built for the page that loaded the document, a plain.
		page := strings.TrimPrefix(r.URL.Path, "/es")
		fmt.Fprint(w, `<!doctype html><html><head><title>t</title>`+
			`<script type="application/json" id="gofastr-routes">[{"path":"/a"},{"path":"/b"},{"path":"/redir"},{"path":"/hop","layouts":["l:other"]},`+
			`{"path":"/jump"},{"path":"/stay"},{"path":"/out"},{"path":"/hop-out","layouts":["l:other"]},`+
			`{"path":"/doc"},{"path":"/hop-doc","layouts":["l:other"]},{"path":"/doc-bad"}]</script>`+
			`<script type="application/json" id="gofastr-locales">{"default":"en","prefixes":["es"],"base":""}</script>`+
			`</head><body><header>`+
			`<a id="alt-en" rel="alternate" hreflang="en" href="`+page+`">English</a>`+
			`<a id="alt-es" rel="alternate" hreflang="ES" href="/es`+page+`">Español</a>`+
			`<a id="plain-es" hreflang="es" href="/es/a">Leer</a>`+
			`<a id="alt-de" rel="alternate" hreflang="de" href="https://de.example/a">Deutsch</a>`+
			// The rewriter writes a home link as /es, its match prefix
			// too; sec owns the /b section.
			`<a id="home" href="/es" data-cui-match-prefix="/es">Inicio</a>`+
			`<a id="home-bare" href="/es" data-cui-match-prefix>Inicio</a>`+
			`<a id="sec" href="/es/b/start" data-cui-match-prefix="/es/b">B</a>`+
			`</header><main role="main" tabindex="-1">`+outlet+content(r.URL.Path, n)+
			`</main><script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, func(path string) (int, bool) {
		mu.Lock()
		defer mu.Unlock()
		return counts[path], soft[path]
	}
}

func TestPrefixedLinkNavigatesSoftly(t *testing.T) {
	chromedptest.Parallel(t)
	srv, seen := localePrefixSrv(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var mark bool
	var back string
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/es/a"), waitText("#v", "/es/a 1"), chromedp.Evaluate[chromedp.Void](`window.__mark = 1`), chromedp.Click(chromedp.ID("to-b")), waitText("#v", "/es/b 1"), chromedptest.EvalInto(`window.__mark === 1`, &mark), chromedp.NavigateBack(), waitText("#v", "/es/a 1"), chromedptest.EvalInto(`location.pathname`, &back))
	if _, nav := seen("/es/b"); !nav || !mark {
		t.Errorf("/es/a → /es/b loaded a document (navigate header %v, mark kept %v)", nav, mark)
	}
	if back != "/es/a" {
		t.Errorf("Back landed on %q", back)
	}
}

func TestLocaleSwitchLoadsDocument(t *testing.T) {
	chromedptest.Parallel(t)
	srv, seen := localePrefixSrv(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/es/a"), waitText("#v", "/es/a 1"), chromedp.Evaluate[chromedp.Void](`window.__mark = 1`), chromedp.Click(chromedp.ID("to-en")))
	// A document load destroys the execution context a Poll runs in,
	// so retry the read until the new page answers.
	var mark bool
	for deadline := time.Now().Add(10 * time.Second); ; {
		var v string
		err := chromedp.Do(ctx,
			chromedptest.EvalInto(`document.querySelector('#v')?.textContent ?? ''`, &v),
			chromedptest.EvalInto(`window.__mark === 1`, &mark))
		if err == nil && v == "/b 1" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("/b never rendered: %q %v", v, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, nav := seen("/b"); nav || mark {
		t.Errorf("es → en swapped in place (navigate header %v, mark kept %v); a locale change is a document", nav, mark)
	}
}

// The navigators under test: a non-empty outlet hands navigation to the
// envelope module.
var localeNavigators = map[string]string{
	"plain":    "",
	"envelope": `<div data-cui-outlet="l:site#aside" id="aside">ASIDE</div>`,
}

// A server redirect from /es/redir to the English /b crosses into another locale, so it loads a document like a link there would.
func TestRedirectToLocaleLoadsDocument(t *testing.T) {
	chromedptest.Parallel(t)
	cases := []struct {
		link, text string
		soft       bool
	}{
		{"to-redir", "/b ", false},
		{"to-hop", "/b ", false},
		{"to-jump", "/b ", false},
		{"to-stay", "/es/b ", true},
		{"to-out", "/x out", false},
		{"to-hop-out", "/x out", false},
		{"to-doc", "/x out", false},
		{"to-hop-doc", "/x out", false},
	}
	for name, outlet := range localeNavigators {
		for _, c := range cases {
			t.Run(name+"/"+c.link, func(t *testing.T) {
				redirectLands(t, outlet, c.link, c.text, c.soft)
			})
		}
	}
}

// X-Gofastr-Document names a page to load; anything but an http(s) URL
// fails the navigation instead of running.
func TestDocumentHeaderRefusesScript(t *testing.T) {
	chromedptest.Parallel(t)
	for name, outlet := range localeNavigators {
		t.Run(name, func(t *testing.T) {
			srv, _ := localePrefixSrvWith(t, outlet)
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
			var pwned, mark bool
			var path string
			chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/es/a"), waitText("#v", "/es/a 1"), chromedp.Evaluate[chromedp.Void](`window.__mark = 1`), chromedp.Click(chromedp.ID("to-doc-bad")), chromedp.Sleep(800*time.Millisecond), chromedptest.EvalInto(`window.__pwned === 1`, &pwned), chromedptest.EvalInto(`window.__mark === 1`, &mark), chromedptest.EvalInto(`location.pathname`, &path))
			if pwned || !mark || path != "/es/a" {
				t.Errorf("javascript: document header: ran %v, page kept %v, path %q", pwned, mark, path)
			}
		})
	}
}

func redirectLands(t *testing.T, outlet, link, text string, soft bool) {
	srv, _ := localePrefixSrvWith(t, outlet)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/es/a"), waitText("#v", "/es/a 1"), chromedp.Evaluate[chromedp.Void](`window.__mark = 1`), chromedp.Click(chromedp.ID("#"+link)))
	var mark bool
	var v, origin string
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		err := chromedp.Do(ctx,
			chromedptest.EvalInto(`document.querySelector('#v')?.textContent ?? ''`, &v),
			chromedptest.EvalInto(`location.origin`, &origin),
			chromedptest.EvalInto(`window.__mark === 1`, &mark))
		if err == nil && strings.HasPrefix(v, text) {
			break
		}
		if time.Now().After(deadline) {
			var body string
			_ = chromedp.Do(ctx, chromedptest.EvalInto(`location.href + ' ' + document.body.innerHTML.slice(0, 600)`, &body))
			t.Fatalf("%q never rendered: %q %v\n%s", text, v, err, body)
		}
	}
	if mark != soft {
		t.Errorf("%s landed on %q with mark kept %v, want a soft navigation %v", link, v, mark, soft)
	}
	if out := strings.HasPrefix(text, "/x"); out == (origin == srv.URL) {
		t.Errorf("%s landed on origin %s (this server %s)", link, origin, srv.URL)
	}
}

func TestSwitcherFollowsSoftNav(t *testing.T) {
	chromedptest.Parallel(t)
	srv, _ := localePrefixSrv(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	const read = `['alt-en','alt-es','plain-es','alt-de'].map((id) => document.getElementById(id).getAttribute('href')).join(' ')`
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/es/a"), waitText("#v", "/es/a 1"), chromedp.Click(chromedp.ID("to-b")), waitText("#v", "/es/b 1"))
	const want = "/b /es/b /es/a https://de.example/a"
	var got string
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if err := chromedp.Do(ctx, chromedptest.EvalInto(read, &got)); err == nil && got == want {
			return
		}
	}
	t.Fatalf("after /es/a → /es/b the header links are %q, want %q", got, want)
}

// Each navigator keeps its own screen cache, keyed with the prefix; the
// server names screens without one.
func TestInvalidateMatchesPrefixedKey(t *testing.T) {
	chromedptest.Parallel(t)
	for name, outlet := range localeNavigators {
		t.Run(name, func(t *testing.T) {
			srv, _ := localePrefixSrvWith(t, outlet)
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
			chromedptest.MustDof(t, ctx, "invalidate('/b') left the cached /es/b", chromedp.Navigate(srv.URL+"/es/a"), waitText("#v", "/es/a 1"), chromedp.Click(chromedp.ID("to-b")), waitText("#v", "/es/b 1"), chromedp.Click(chromedp.ID("to-a")), waitText("#v", "/es/a 1"), chromedp.Evaluate[chromedp.Void](`__gofastr.invalidate('/b')`), chromedp.Click(chromedp.ID("to-b")), waitText("#v", "/es/b 2"))
		})
	}
}

// A home link under a prefix is /es, which is no section: it must not
// light up on every Spanish page the way "/" never does.
func TestPrefixedHomeIsNoSection(t *testing.T) {
	chromedptest.Parallel(t)
	srv, _ := localePrefixSrv(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/es/a"), waitText("#v", "/es/a 1"), chromedp.Click(chromedp.ID("to-b")), waitText("#v", "/es/b 1"))
	const read = `['home','home-bare','sec'].map((id) => document.getElementById(id).getAttribute('aria-current') || '-').join(' ')`
	const want = "- - page"
	var got string
	for deadline := time.Now().Add(10 * time.Second); got != want && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		_ = chromedp.Do(ctx, chromedptest.EvalInto(read, &got))
	}
	if got != want {
		t.Fatalf("on /es/b home, bare home and the /b section read %q, want %q", got, want)
	}
	// A static export under /site writes the same links behind its base,
	// and /site is that export's root.
	const based = `window.__gofastr_locales.base = '/site';` +
		`for (const [id, h, m] of [['home', '/site/es', '/site/es'], ['home-bare', '/site/es/', null], ['sec', '/site/es/b/start', '/site/es/b']]) {` +
		` const a = document.getElementById(id); a.setAttribute('href', h); if (m) a.setAttribute('data-cui-match-prefix', m); a.removeAttribute('aria-current'); }` +
		`__gofastr._updateActiveLink('/site/es/b', true);`
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](based), chromedptest.EvalInto(read, &got))
	if got != want {
		t.Errorf("under base /site on /site/es/b the links read %q, want %q", got, want)
	}
}

func TestEndpointFetchesCarryPrefix(t *testing.T) {
	chromedptest.Parallel(t)
	srv, _ := localePrefixSrv(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var es, en []string
	const probe = `[__gofastr._lp('/__gofastr/action'), __gofastr._lp('/es/x'), __gofastr._lp('//h/x'),` +
		` __gofastr._lp('rel'), __gofastr._unlocalize('/es?q=1'), __gofastr._localeOf('/esx/y')]`
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/es/a"), waitText("#v", "/es/a 1"), chromedptest.EvalInto(probe, &es), chromedp.Navigate(srv.URL+"/a"), waitText("#v", "/a 1"), chromedptest.EvalInto(probe, &en))
	if got, want := strings.Join(es, " "), "/es/__gofastr/action /es/x //h/x rel /?q=1 "; got != want {
		t.Errorf("on /es/a: %q, want %q", got, want)
	}
	if got, want := strings.Join(en, " "), "/__gofastr/action /es/x //h/x rel /?q=1 "; got != want {
		t.Errorf("on /a: %q, want %q", got, want)
	}
}

// navGapSite serves the plain navigator (no envelope module) over pages the test describes: each page is a partial.
type navGapSite struct {
	srv   *httptest.Server
	mu    sync.Mutex
	hits  map[string]int
	pages map[string]navGapPage
}

type navGapPage struct {
	shell  bool
	inner  func(hit int) (status int, html string)
	header http.Header
	stream string
}

func newNavGapSite(t *testing.T, routes string, pages map[string]navGapPage) *navGapSite {
	t.Helper()

	s := &navGapSite{hits: map[string]int{}, pages: pages}
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		p, ok := s.pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		s.mu.Lock()
		s.hits[r.URL.Path]++
		hit := s.hits[r.URL.Path]
		s.mu.Unlock()
		for k, v := range p.header {
			w.Header()[k] = v
		}
		status, inner := p.inner(hit)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", "t")
			if p.shell {
				w.Header().Set("X-Gofastr-Swap", "l:site")
			}
			w.WriteHeader(status)
			fmt.Fprint(w, inner)
			return
		}
		main := `<main role="main" tabindex="-1">` + inner + `</main>`
		if p.shell {
			main = `<div data-cui-layout="site" data-cui-layout-key="l:site">` +
				`<main role="main" tabindex="-1" data-cui-layout-slot="l:site">` + inner + `</main></div>`
		}
		w.WriteHeader(status)
		meta := ""
		if p.stream != "" {
			meta = `<meta name="gofastr-sse" content="` + p.stream + `">`
		}
		fmt.Fprint(w, `<!doctype html><html><head><title>t</title>`+
			meta+
			`<script type="application/json" id="gofastr-routes">`+routes+`</script>`+
			`</head><body>`+main+`<script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	s.srv = httptest.NewServer(mux)
	t.Cleanup(s.srv.Close)
	return s
}

func (s *navGapSite) count(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits[path]
}

func okPage(html string) func(int) (int, string) {
	return func(int) (int, string) { return http.StatusOK, html }
}

// A prefetched layout-less page is not swapped into a layout shell: the click leaves the shell the way an.
func TestPrefetchedBarePageLeavesShell(t *testing.T) {
	chromedptest.Parallel(t)
	for name, marker := range map[string]string{"plain": "", "envelope": `<div data-cui-outlet="side"></div>`} {
		t.Run(name, func(t *testing.T) {
			routes := `[{"path":"/hub","layouts":["l:site"]},{"path":"/bare","preload":"eager"}]`
			s := newNavGapSite(t, routes, map[string]navGapPage{
				"/hub":  {shell: true, inner: okPage(`<h1 id="hub">Hub</h1><a id="to-bare" href="/bare">Bare</a>` + marker)},
				"/bare": {inner: okPage(`<p id="bare">BARE</p>`)},
			})
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
			chromedptest.MustDo(t, ctx,
				chromedp.Navigate(s.srv.URL+"/hub"),
				chromedp.WaitVisible(chromedp.ID(`hub`)),
			)
			deadline := time.Now().Add(10 * time.Second)
			for s.count("/bare") == 0 {
				if time.Now().After(deadline) {
					t.Fatal("the eager route was never prefetched")
				}
				time.Sleep(20 * time.Millisecond)
			}
			time.Sleep(200 * time.Millisecond)
			var shells int
			chromedptest.MustDo(t, ctx,
				chromedp.Evaluate[chromedp.Void](`document.getElementById('to-bare').click()`),
				chromedp.WaitVisible(chromedp.ID(`bare`)),
				chromedp.Sleep(300*time.Millisecond),
				chromedptest.EvalInto(`document.querySelectorAll('[data-cui-layout-key]').length`, &shells),
			)
			if shells != 0 {
				t.Errorf("the layout-less page kept %d layout shell(s) around it", shells)
			}
		})
	}
}

// An error page a cross-chain navigation fetched is not cached: going
// back to it fetches it again.
func TestCrossChainErrorPageNotCached(t *testing.T) {
	chromedptest.Parallel(t)
	routes := `[{"path":"/hub","layouts":["l:site"]},{"path":"/oops"},{"path":"/other"}]`
	s := newNavGapSite(t, routes, map[string]navGapPage{
		"/hub": {shell: true, inner: okPage(`<h1 id="hub">Hub</h1><a id="to-oops" href="/oops">Oops</a>`)},
		"/oops": {inner: func(hit int) (int, string) {
			if hit == 1 {
				return http.StatusInternalServerError, `<p id="m">OOPS</p><a id="to-other" href="/other">Other</a>`
			}
			return http.StatusOK, `<p id="m">FIXED</p><a id="to-other" href="/other">Other</a>`
		}},
		"/other": {inner: okPage(`<p id="m">OTHER</p>`)},
	})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var text string
	chromedptest.MustDo(t, ctx, chromedp.Navigate(s.srv.URL+"/hub"), chromedp.WaitVisible(chromedp.ID(`hub`)), chromedp.Evaluate[chromedp.Void](`document.getElementById('to-oops').click()`), chromedp.WaitVisible(chromedp.ID(`to-other`)), chromedp.Evaluate[chromedp.Void](`document.getElementById('to-other').click()`), chromedp.WaitNotPresent(chromedp.ID(`to-other`)), chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.WaitVisible(chromedp.ID(`to-other`)), chromedp.Sleep(300*time.Millisecond), chromedptest.Into(&text, chromedp.Text(chromedp.ID(`m`))))
	if n := s.count("/oops"); n != 2 || text != "FIXED" {
		t.Errorf("back to /oops showed %q after %d fetch(es), want FIXED after 2 (the 500 page replayed from the cache)", text, n)
	}
}

// X-Gofastr-Session on a navigation answer is an identity change: the
// plain navigator drops its cache, as the envelope navigator does.
func TestNavSessionChangeClearsCache(t *testing.T) {
	chromedptest.Parallel(t)
	routes := `[{"path":"/"},{"path":"/a"},{"path":"/b"}]`
	s := newNavGapSite(t, routes, map[string]navGapPage{
		"/":  {inner: okPage(`<p id="m">HOME</p><a id="to-a" href="/a">A</a>`)},
		"/a": {inner: okPage(`<p id="m">PAGE-A</p><a id="to-b" href="/b">B</a>`)},
		"/b": {inner: okPage(`<p id="m">PAGE-B</p>`), header: http.Header{"X-Gofastr-Session": {"fresh-id"}}},
	})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(s.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`to-a`)), chromedp.Evaluate[chromedp.Void](`document.getElementById('to-a').click()`), chromedp.WaitVisible(chromedp.ID(`to-b`)), chromedp.Evaluate[chromedp.Void](`document.getElementById('to-b').click()`), chromedp.WaitNotPresent(chromedp.ID(`to-b`)), chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.WaitVisible(chromedp.ID(`to-b`)), chromedp.Sleep(300*time.Millisecond))
	if n := s.count("/a"); n != 2 {
		t.Errorf("fetches of /a after Back = %d, want 2 (the session change must clear the cache)", n)
	}
}

// Click arms of the router that used to hand the click back to the
// browser, which then loaded a whole document (hard rule 4).

func clickEdgeVariants(t *testing.T, run func(t *testing.T, r *dcRig)) {
	for _, v := range []struct {
		name  string
		plain bool
	}{{"plain", true}, {"envelope", false}} {
		t.Run(v.name, func(t *testing.T) { run(t, newDoubleClickRig(t, false, v.plain)) })
	}
}

// TestRepeatClickOnInFlightLinkStaysSoft: the first click pushes /b and moves currentPath there; a second click on.
func TestRepeatClickOnInFlightLinkStaysSoft(t *testing.T) {
	chromedptest.Parallel(t)
	clickEdgeVariants(t, func(t *testing.T, r *dcRig) {
		ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
		r.hold("/b")
		chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(r.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goB`)), chromedp.Evaluate[chromedp.Void](`window.__stamp = 'alive'`), chromedp.Click(chromedp.ID(`goB`)), chromedptest.PollInto(`location.pathname === '/b'`, new(bool), chromedp.WithPollingTimeout(5*time.Second)), chromedp.Click(chromedp.ID(`goB`)), chromedp.Sleep(400*time.Millisecond))
		r.release("/b")
		var stamp, main string
		chromedptest.MustDof(t, ctx, "after release", chromedptest.PollInto(`document.getElementById('main').textContent.includes('MAIN-B')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)), chromedptest.EvalInto(`window.__stamp || 'gone'`, &stamp), chromedptest.EvalInto(`document.getElementById('main').textContent`, &main))
		if stamp != "alive" {
			t.Errorf("page stamp = %q after a repeat click on the in-flight link: the browser loaded a whole document", stamp)
		}
		r.mu.Lock()
		hits := r.hits["/b"]
		r.mu.Unlock()
		if hits != 1 {
			t.Errorf("/b navigate requests = %d, want 1 (the repeat click is a no-op)", hits)
		}
	})
}

// TestLinkToCurrentPageStaysSoft: a link naming the page already shown
// (no fragment) was handed to the browser, which reloaded the document.
func TestLinkToCurrentPageStaysSoft(t *testing.T) {
	chromedptest.Parallel(t)
	clickEdgeVariants(t, func(t *testing.T, r *dcRig) {
		ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
		var stamp, path string
		chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(r.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goA`)), chromedp.Click(chromedp.ID(`goA`)), chromedptest.PollInto(`document.getElementById('main').textContent.includes('MAIN-A')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__stamp = 'alive'`), chromedp.Click(chromedp.ID(`goA`)), chromedp.Sleep(600*time.Millisecond), chromedptest.EvalInto(`window.__stamp || 'gone'`, &stamp), chromedptest.EvalInto(`location.pathname`, &path))
		if stamp != "alive" || path != "/a" {
			t.Errorf("stamp %q path %q after clicking a link to the current page, want a no-op on /a", stamp, path)
		}
	})
}

// TestPreventedLinkClickDoesNotNavigate: a page listener on the anchor itself runs before the router's document.
func TestPreventedLinkClickDoesNotNavigate(t *testing.T) {
	chromedptest.Parallel(t)
	clickEdgeVariants(t, func(t *testing.T, r *dcRig) {
		ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
		var path, main string
		chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(r.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goA`)), chromedp.Evaluate[chromedp.Void](`document.getElementById('goA').addEventListener('click', (e) => e.preventDefault())`), chromedp.Click(chromedp.ID(`goA`)), chromedp.Sleep(600*time.Millisecond), chromedptest.EvalInto(`location.pathname`, &path), chromedptest.EvalInto(`document.getElementById('main').textContent`, &main))
		r.mu.Lock()
		hits := r.hits["/a"]
		r.mu.Unlock()
		if path != "/" || hits != 0 || !strings.Contains(main, "HOME") {
			t.Errorf("path %q, /a requests %d, main %q: a prevented click still navigated", path, hits, main)
		}
	})
}

// TestSignalLinkStillNavigates: the runtime's own signal delegate prevents the click it serves (signals is composed.
func TestSignalLinkStillNavigates(t *testing.T) {
	chromedptest.Parallel(t)
	clickEdgeVariants(t, func(t *testing.T, r *dcRig) {
		ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
		var sig string
		chromedptest.MustDof(t, ctx, "a link carrying a signal mutation did not navigate", chromedp.Navigate(r.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goA`)), chromedp.Evaluate[chromedp.Void](`document.getElementById('goA').setAttribute('data-cui-signal-set', 'menu:closed')`), chromedp.Click(chromedp.ID(`goA`)), chromedp.Poll[chromedp.Void](`location.pathname === '/a'`, chromedp.WithPollingTimeout(5*time.Second)), chromedptest.EvalInto(`String(window.__gofastr.signal('menu'))`, &sig))
		if sig != "closed" {
			t.Errorf("signal menu = %q, want closed", sig)
		}
	})
}

// TestBackAfterHashJumpRestoresScroll: manual scrollRestoration means the browser no longer restores the position a.
func TestBackAfterHashJumpRestoresScroll(t *testing.T) {
	chromedptest.Parallel(t)

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	mux.HandleFunc("/doc", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head><title>t</title>`+
			`<script type="application/json" id="gofastr-routes">[{"path":"/doc"}]</script>`+
			`</head><body><main role="main" tabindex="-1">`+
			`<a id="jump" style="position:fixed;top:4px;right:4px" href="#sec">jump</a>`+
			`<a id="jump-named" style="position:fixed;top:40px;right:4px" href="#named">named</a>`+
			`<div style="height:2500px"></div><h2 id="sec">section</h2><div style="height:1500px"></div>`+
			`<a name="named">named target</a><div style="height:4000px"></div>`+
			`</main><script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800), chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var atSec, back, atNamed float64
	var hash string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/doc"), chromedp.WaitVisible(chromedp.ID(`jump`)), chromedp.Evaluate[chromedp.Void](`window.scrollTo(0, 700)`), chromedp.Sleep(250*time.Millisecond), chromedp.Click(chromedp.ID(`jump`)), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`window.scrollY`, &atSec), chromedp.Evaluate[chromedp.Void](`history.back()`), chromedptest.PollInto(`location.hash === ''`, new(bool), chromedp.WithPollingTimeout(5*time.Second)), chromedp.Sleep(400*time.Millisecond), chromedptest.EvalInto(`window.scrollY`, &back), chromedptest.EvalInto(`location.hash`, &hash), chromedp.Click(chromedp.ID(`jump-named`)), chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(`window.scrollY`, &atNamed))
	if atNamed < 3500 {
		t.Errorf("scrollY after a jump to <a name=named> = %v, want the target (~4000): the popstate handler moved the browser's own fragment scroll", atNamed)
	}
	if atSec < 2000 {
		t.Fatalf("scrollY after the #sec jump = %v, want the section (~2500): the scenario is vacuous", atSec)
	}
	if back < 650 || back > 750 {
		t.Errorf("scrollY after Back = %v, want ~700 (the position the hash jump left)", back)
	}
}

// TestNavSeedPrototypeNamedKey: a seed key that names an Object.prototype member (valueOf) is an ordinary signal.
func TestNavSeedPrototypeNamedKey(t *testing.T) {
	chromedptest.Parallel(t)

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	routes := `<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/p"},{"path":"/g"}]</script>`
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", "seed")
			seed := `{"p":{"valueOf":"PAGE"}}`
			if r.URL.Path == "/g" {
				seed = `{"g":{"toString":"GLOBAL"}}`
			}
			fmt.Fprintf(w, `<p id="landed%s">landed</p><script type="application/json" id="gofastr-signals-partial">%s</script>`,
				strings.TrimPrefix(r.URL.Path, "/"), seed)
			return
		}
		writeHTML(w, `<!doctype html><html><head><title>t</title>`+routes+`</head><body>`+
			`<a id="toP" href="/p">p</a><a id="toG" href="/g">g</a><main>home</main>`+
			`<script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var polluted bool
	var page, global string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`toP`)), chromedp.Click(chromedp.ID(`toP`)), chromedp.WaitVisible(chromedp.ID(`landedp`)), chromedp.Click(chromedp.ID(`toG`)), chromedp.WaitVisible(chromedp.ID(`landedg`)), chromedptest.EvalInto(`'value' in Object.prototype.valueOf`, &polluted), chromedptest.EvalInto(`String(window.__gofastr.signal('valueOf'))`, &page), chromedptest.EvalInto(`String(window.__gofastr.signal('toString'))`, &global))
	if polluted {
		t.Error("a page seed key valueOf wrote .value onto Object.prototype.valueOf")
	}
	if page != "PAGE" || global != "GLOBAL" {
		t.Errorf("signals valueOf=%q toString=%q, want PAGE and GLOBAL", page, global)
	}
}

// navCSSSite shapes the two pages of a navigation-styling test.
type navCSSSite struct {
	aChain   bool // /a sits in the l:site layout
	bChain   bool // /b sits in the l:site layout
	outlet   bool // the layout holds an outlet, so the envelope module navigates
	partial  bool // a navigate request gets a partial, not the whole document
	envelope bool // ...and that partial is a fills envelope
	preload  bool // /b declares hover preload
	inMain   bool // the outlet sits inside the swapped slot, so a plain partial applies
}

func (c navCSSSite) mainMarkup(chain bool, inner string) string {
	if c.inMain {
		inner = `<aside data-cui-outlet="side">side</aside>` + inner
	}
	if !chain {
		return `<main>` + inner + `</main>`
	}
	out := ""
	if c.outlet && !c.inMain {
		out = `<aside data-cui-outlet="side">side</aside>`
	}
	return `<div data-cui-layout="site" data-cui-layout-key="l:site">` + out +
		`<main role="main" tabindex="-1" data-cui-layout-slot="l:site">` + inner + `</main></div>`
}

func (c navCSSSite) writeAnswer(w http.ResponseWriter, r *http.Request, chain bool, inner, routes string) {
	w.Header().Set("Content-Type", "text/html")
	if c.partial && r.Header.Get("X-Gofastr-Navigate") == "1" {
		w.Header().Set("X-Gofastr-Partial", "true")
		w.Header().Set("X-Gofastr-Title", "t")
		w.Header().Set("X-Gofastr-Swap", "l:site")
		if c.envelope {
			w.Header().Set("X-Gofastr-Envelope", "2")
			fmt.Fprint(w, `<template data-cui-fill="l:site">`+inner+`</template><template data-cui-fill="side">side</template>`)
			return
		}
		fmt.Fprint(w, inner)
		return
	}
	fmt.Fprint(w, `<!doctype html><html><head><title>t</title>`+
		`<script>window.__gofastr_catalog={"slow-probe":{stylePath:"/css/slow-probe.css",version:"1"},"stall-probe":{stylePath:"/css/stall-probe.css",version:"1"}};</script>`+
		routes+`</head><body>`+c.mainMarkup(chain, inner)+
		`<script>new MutationObserver(() => { const p = document.getElementById('probe');`+
		` if (p && window.__probeW === undefined) window.__probeW = p.getBoundingClientRect().width; })`+
		`.observe(document.body, { childList: true, subtree: true });</script>`+
		`<script src="/__gofastr/runtime.js"></script></body></html>`)
}

func (c navCSSSite) serve(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var bFetches atomic.Int32
	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/css/stall-probe.css", func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done() // never answers
	})
	mux.HandleFunc("/css/slow-probe.css", func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(700 * time.Millisecond)
		writeCSS(w, `#probe{display:block;width:7px}`)
	})
	layouts := map[bool]string{false: `[]`, true: `["l:site"]`}
	preload := ""
	if c.preload {
		preload = `,"preload":"hover"`
	}
	routes := `<script type="application/json" id="gofastr-routes">[` +
		`{"path":"/a","layouts":` + layouts[c.aChain] + `},` +
		`{"path":"/b","layouts":` + layouts[c.bChain] + preload + `}]</script>`
	aInner := `<a id="go" href="/b">b</a><span id="ready">ready</span>`
	bInner := `<div data-cui-comp="slow-probe" id="probe">new page</div><a id="back" href="/a">a</a>`
	mux.HandleFunc("/a", func(w http.ResponseWriter, r *http.Request) { c.writeAnswer(w, r, c.aChain, aInner, routes) })
	mux.HandleFunc("/b", func(w http.ResponseWriter, r *http.Request) {
		bFetches.Add(1)
		c.writeAnswer(w, r, c.bChain, bInner, routes)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, &bFetches
}

// probeWidth reads how wide the probe was at the instant it entered the DOM: 7px when its sheet already applied, the.
func probeWidth(t *testing.T, ctx context.Context, actions ...chromedp.Action[chromedp.Void]) float64 {
	t.Helper()
	var width float64
	var spa bool
	all := append([]chromedp.Action[chromedp.Void]{chromedp.Evaluate[chromedp.Void](`window.__spa = true; delete window.__probeW`)}, actions...)
	all = append(all,
		chromedp.Click(chromedp.ID(`go`)),
		chromedp.WaitVisible(chromedp.ID(`probe`)),
		chromedptest.EvalInto(`window.__probeW`, &width),
		chromedptest.EvalInto(`window.__spa === true`, &spa),
	)
	chromedptest.MustDof(t, ctx, "chromedp", all...)
	if !spa {
		t.Fatal("the click reloaded the document instead of navigating in place")
	}
	return width
}

// TestNavWaitsForIncomingSheet: a client navigation must not paint the new page before the component sheets it renders have loaded.
func TestNavWaitsForIncomingSheet(t *testing.T) {
	chromedptest.Parallel(t)
	cases := []struct {
		name string
		site navCSSSite
	}{
		{"whole document", navCSSSite{}},
		{"partial", navCSSSite{aChain: true, bChain: true, partial: true}},
		{"cross chain", navCSSSite{aChain: true}},
		{"envelope partial", navCSSSite{aChain: true, bChain: true, outlet: true, partial: true, envelope: true}},
		{"envelope whole document", navCSSSite{aChain: true, bChain: true, outlet: true}},
		{"envelope cross chain", navCSSSite{aChain: true, outlet: true}},
		{"envelope plain partial", navCSSSite{aChain: true, bChain: true, inMain: true, partial: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := tc.site.serve(t)
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
			chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`ready`)))
			if w := probeWidth(t, ctx); w != 7 {
				t.Fatalf("the new page entered the DOM %vpx wide, want 7: it painted before its component sheet loaded", w)
			}
		})
	}
}

// unloadProbeSheet drops the probe's sheet and every record of it, so the
// next navigation to /b needs it cold again.
const unloadProbeSheet = `(() => { const G = window.__gofastr;
	document.querySelectorAll('link[data-cui-style="slow-probe"]').forEach((l) => l.remove());
	G._pendingLinks.delete('slow-probe'); return true; })()`

// TestCachedNavWaitsForSheet: the screen-cache replay waits like a fetch does.
func TestCachedNavWaitsForSheet(t *testing.T) {
	chromedptest.Parallel(t)
	cases := []struct {
		name string
		site navCSSSite
	}{
		{"core", navCSSSite{aChain: true, bChain: true, partial: true}},
		{"envelope", navCSSSite{aChain: true, bChain: true, partial: true, outlet: true, envelope: true}},
		{"envelope plain entry", navCSSSite{aChain: true, bChain: true, partial: true, inMain: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, fetches := tc.site.serve(t)
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
			chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`ready`)))
			probeWidth(t, ctx)
			var ok bool
			chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`back`)), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedptest.EvalInto(unloadProbeSheet, &ok))
			before := fetches.Load()
			if w := probeWidth(t, ctx); w != 7 {
				t.Fatalf("the cached page entered the DOM %vpx wide, want 7", w)
			}
			if n := fetches.Load() - before; n != 0 {
				t.Fatalf("the second visit fetched /b %d times: it was not the cache replay this test is about", n)
			}
		})
	}
}

// TestPrefetchedNavWaitsForSheet: a hover-prefetched page starts its sheets when the prefetch lands, and the click.
func TestPrefetchedNavWaitsForSheet(t *testing.T) {
	chromedptest.Parallel(t)
	for _, outlet := range []bool{false, true} {
		t.Run(fmt.Sprintf("outlet=%v", outlet), func(t *testing.T) {
			srv, fetches := navCSSSite{aChain: true, bChain: true, partial: true, preload: true, outlet: outlet, envelope: outlet}.serve(t)
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
			chromedptest.MustDo(t, ctx,
				chromedp.Navigate(srv.URL+"/a"),
				chromedp.WaitVisible(chromedp.ID(`ready`)),
				chromedp.Evaluate[chromedp.Void](`document.getElementById('go').dispatchEvent(new PointerEvent('pointerover', { bubbles: true })); true`),
			)
			for deadline := time.Now().Add(5 * time.Second); fetches.Load() == 0 && time.Now().Before(deadline); {
				time.Sleep(10 * time.Millisecond)
			}
			// The prefetch answered; give the entry a moment to land.
			var warmed bool
			chromedptest.MustDo(t, ctx, chromedp.Sleep(100*time.Millisecond),
				chromedptest.EvalInto(`!!document.querySelector('link[data-cui-style="slow-probe"]')`, &warmed))
			if w := probeWidth(t, ctx); w != 7 {
				t.Fatalf("the prefetched page entered the DOM %vpx wide, want 7", w)
			}
			if !warmed {
				t.Error("the prefetch landed without starting the page's component sheets")
			}
			if n := fetches.Load(); n != 1 {
				t.Fatalf("/b was fetched %d times, want 1 (the prefetch): the click did not take the prefetched entry", n)
			}
		})
	}
}

// TestNavIgnoresUnrelatedSheet: a navigation waits for the sheets its own markup renders and no others.
func TestNavIgnoresUnrelatedSheet(t *testing.T) {
	chromedptest.Parallel(t)
	srv, _ := navCSSSite{aChain: true, bChain: true, partial: true}.serve(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadComponentCSS('slow-probe'); true`), chromedp.Poll[chromedp.Void](`!!document.querySelector('link[data-cui-style="slow-probe"]').sheet`), chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadComponentCSS('stall-probe'); true`))
	// Without the timer that ends a wait for a sheet, waiting for this one never ends.
	chromedptest.MustDof(t, ctx, "the navigation waited on a sheet its page does not render", chromedp.Evaluate[chromedp.Void](`((later) => { window.setTimeout = (run, ms, ...rest) => ms > 1000 ? 0 : later(run, ms, ...rest); })(window.setTimeout); true`), chromedp.Click(chromedp.ID(`go`)), chromedp.WaitVisible(chromedp.ID(`probe`)))
}

// TestEnvelopeNavOnOlderKernel: a tab opened before a deploy keeps its kernel and demand-loads the new envelope module.
func TestEnvelopeNavOnOlderKernel(t *testing.T) {
	chromedptest.Parallel(t)
	srv, _ := navCSSSite{aChain: true, bChain: true, outlet: true, partial: true, envelope: true}.serve(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(30*time.Second), chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`ready`)))
	probeWidth(t, ctx, chromedp.Evaluate[chromedp.Void](`delete window.__gofastr._cssReady; true`))
}

// TestForcedNavigateNotDedupedByCacheReplay: a click on /b replays the cached copy and waits on its component.
func TestForcedNavigateNotDedupedByCacheReplay(t *testing.T) {
	chromedptest.Parallel(t)
	for _, outlet := range []bool{false, true} {
		name := "plain"
		if outlet {
			name = "envelope"
		}
		t.Run(name, func(t *testing.T) { forcedNavigateNotDeduped(t, outlet) })
	}
}

func forcedNavigateNotDeduped(t *testing.T, outlet bool) {
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	hits := map[string]int{}
	side := ""
	if outlet {
		side = `<div data-cui-outlet="l:site#side" id="side">SIDE</div>`
	}
	page := func(inner string) string {
		return `<!doctype html><html><head><title>t</title>` +
			`<script type="application/json" id="gofastr-routes">[` +
			`{"path":"/a","layouts":["l:site"]},{"path":"/b","layouts":["l:site"]}]</script>` +
			`</head><body><div data-cui-layout="site" data-cui-layout-key="l:site">` +
			`<nav><a id="goA" href="/a">A</a><a id="goB" href="/b">B</a></nav>` + side +
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:site" id="main">` + inner + `</main>` +
			`</div><script src="/__gofastr/runtime.js"></script></body></html>`
	}
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		writeJS(w, js)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits[r.URL.Path]++
		n := hits[r.URL.Path]
		mu.Unlock()
		inner := fmt.Sprintf(`<p>MAIN-%s-%d</p>`, strings.ToUpper(strings.TrimPrefix(r.URL.Path, "/")), n)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Header.Get("X-Gofastr-Navigate") != "1" {
			fmt.Fprint(w, page(inner))
			return
		}
		w.Header().Set("X-Gofastr-Partial", "true")
		w.Header().Set("X-Gofastr-Title", "t")
		w.Header().Set("X-Gofastr-Swap", "l:site")
		if outlet && r.Header.Get("X-Gofastr-Fills") == "2" {
			w.Header().Set("X-Gofastr-Envelope", "2")
			fmt.Fprint(w, `<template data-cui-fill="l:site">`+inner+`</template><template data-cui-fill="l:site#side">SIDE</template>`)
			return
		}
		fmt.Fprint(w, inner)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	mainHas := func(s string) chromedp.Action[chromedp.Void] {
		return chromedptest.PollInto(`document.getElementById('main').textContent.includes('`+s+`')`, new(bool), chromedp.WithPollingTimeout(10*time.Second))
	}
	var main string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`goB`)), chromedp.Click(chromedp.ID(`goB`)), mainHas("MAIN-B-1"), chromedp.Click(chromedp.ID(`goA`)), mainHas("MAIN-A"), chromedp.Sleep(200*time.Millisecond), chromedp.Evaluate[chromedp.Void](`(() => { const G = window.__gofastr, orig = G._cssReady;
			G.__held = new Promise((r) => { G.__release = r; });
			G.__holding = true;
			G._cssReady = (h) => G.__holding ? G.__held : orig.call(G, h); })()`), chromedp.Click(chromedp.ID(`goB`)), chromedp.Sleep(200*time.Millisecond), chromedp.Evaluate[chromedp.Void](`window.__gofastr.__holding = false; window.__gofastr.navigate('/b', {force: true})`), chromedp.Sleep(800*time.Millisecond), chromedp.Evaluate[chromedp.Void](`window.__gofastr.__release()`), chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(`document.getElementById('main').textContent`, &main))
	if !strings.Contains(main, "MAIN-B-2") {
		t.Errorf("main = %q, want the forced fetch's MAIN-B-2: the forced navigation joined the cached replay", main)
	}
}

const lateEnvelopeRoutes = `<script type="application/json" id="gofastr-routes">[` +
	`{"path":"/q/0","layouts":["l:q"]},{"path":"/q/1","layouts":["l:q"]},{"path":"/q/2","layouts":["l:q"]}` +
	`]</script>`

// lateEnvelopeContent: /q/0 holds no outlet, so the plain navigator runs its first navigation; /q/1 and /q/2 each.
func lateEnvelopeContent(id string) string {
	outlet := ""
	if id != "0" {
		outlet = `<div data-cui-outlet="l:q#aside" id="aside-` + id + `">aside</div>`
	}
	return `<h1 id="q-` + id + `">` + id + `</h1>` + outlet
}

// The envelope module keyed its boot capture on the served URL, read off the performance navigation entry, assuming.
func TestLateEnvelopeKeepsTheBootPage(t *testing.T) {
	chromedptest.Parallel(t)

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	for _, id := range []string{"0", "1", "2"} {
		mux.HandleFunc("/q/"+id, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			if r.Header.Get("X-Gofastr-Navigate") == "1" {
				w.Header().Set("X-Gofastr-Partial", "true")
				w.Header().Set("X-Gofastr-Title", id)
				w.Header().Set("X-Gofastr-Swap", "l:q")
				fmt.Fprint(w, lateEnvelopeContent(id))
				return
			}
			fmt.Fprint(w, `<!doctype html><html lang="en"><head><title>`+id+`</title>`+lateEnvelopeRoutes+`</head><body>`+
				`<div data-cui-layout="q" data-cui-layout-key="l:q">`+
				`<main role="main" tabindex="-1" data-cui-layout-slot="l:q">`+lateEnvelopeContent(id)+
				`</main></div><script src="/__gofastr/runtime.js"></script></body></html>`)
		})
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var plainFirst, envelopeLoaded bool
	var got string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/q/0"), chromedp.WaitVisible(chromedp.ID(`q-0`)), chromedp.Evaluate[chromedp.Void](`__gofastr.navigate('/q/1')`), chromedp.WaitVisible(chromedp.ID(`q-1`)), chromedptest.EvalInto(`!__gofastr._navHooks.envelope`, &plainFirst), chromedp.Evaluate[chromedp.Void](`__gofastr.navigate('/q/2')`), chromedp.WaitVisible(chromedp.ID(`q-2`)), chromedptest.EvalInto(`!!__gofastr._navHooks.envelope`, &envelopeLoaded), chromedp.NavigateBack(), chromedp.WaitVisible(chromedp.ID(`q-1`)), chromedp.Evaluate[chromedp.Void](`window.__navs = 0; addEventListener('gofastr:navigate', () => window.__navs++)`), chromedp.NavigateBack(), chromedp.Poll[chromedp.Void](`window.__navs > 0 && !document.documentElement.hasAttribute('aria-busy')`), chromedptest.EvalInto(`location.pathname + ' ' + !!document.getElementById('q-0')`, &got))
	if !plainFirst || !envelopeLoaded {
		t.Fatalf("plain navigator ran /q/1 = %t, envelope module loaded for /q/2 = %t; the test needs both", plainFirst, envelopeLoaded)
	}
	if got != "/q/0 true" {
		t.Errorf("Back to the boot page: location and /q/0 shown = %q, want %q", got, "/q/0 true")
	}
}

// navPrefixPage renders a header whose links all opt into prefix matching.
func navPrefixPage(path, js string) string {
	return fmt.Sprintf(`<!doctype html><html><head><title>%s</title>
  <script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/docs/getting-started"}]</script>
  </head><body>
  <nav aria-label="Primary">
    <a id="home" href="/" data-cui-match-prefix="">Home</a>
    <a id="docs" href="/docs" data-cui-match-prefix="">Documentation</a>
    <a id="blog" href="/blog/" data-cui-match-prefix="">Blog</a>
    <a id="docsold" href="/docs-old" data-cui-match-prefix="">Archive</a>
    <!-- The sidebar shape (framework/ui.SidebarItem.MatchPath): the
         attribute's VALUE names the section the link owns, and it can
         differ from the href — an overview entry linking deep into a
         section while owning the whole section prefix. -->
    <a id="ov" href="/projects/billing/overview" data-cui-match-prefix="/projects/billing">Billing</a>
    <a id="other" href="/elsewhere" data-cui-match-prefix="/nope">Elsewhere</a>
    <a id="flag" href="/guides" data-cui-match-prefix="true">Guides</a>
  </nav>
  <main><a id="deep" href="/docs/getting-started">Getting started</a> %s</main>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`, path, path)
}

func navPrefixServer(t *testing.T) *httptest.Server {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		writeJS(w, js)
	})
	// Highlighting lives in the idle-loaded activelink module now.
	mux.HandleFunc("/__gofastr/runtime/activelink.js", func(w http.ResponseWriter, _ *http.Request) {
		src, _ := Module("activelink")
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, src)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", r.URL.Path)
			fmt.Fprint(w, r.URL.Path)
			return
		}
		fmt.Fprint(w, navPrefixPage(r.URL.Path, js))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// A canonical href with no trailing slash must light up on descendant routes.
func TestMatchPrefixCanonicalHrefOnDescendant(t *testing.T) {
	chromedptest.Parallel(t)
	srv := navPrefixServer(t)
	ctx := chromedptest.Context(t, chromedptest.Reusable())

	var docs, blog, old, home string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/docs/getting-started"), chromedp.WaitVisible(chromedp.ID(`docs`)), chromedp.Poll[chromedp.Void](`typeof window.__gofastr?._updateActiveLink === 'function'`), chromedptest.EvalInto(`document.getElementById('docs').getAttribute('aria-current')`, &docs), chromedptest.EvalInto(`document.getElementById('blog').getAttribute('aria-current')`, &blog), chromedptest.EvalInto(`document.getElementById('docsold').getAttribute('aria-current')`, &old), chromedptest.EvalInto(`document.getElementById('home').getAttribute('aria-current')`, &home))

	if docs != "page" {
		t.Errorf(`href="/docs" must be active on /docs/getting-started, got aria-current=%q`, docs)
	}
	if old == "page" {
		t.Errorf(`href="/docs-old" must not match /docs/getting-started — prefix matching is on path segments`)
	}
	if blog == "page" {
		t.Errorf(`href="/blog/" must not match /docs/getting-started, got aria-current=%q`, blog)
	}
	if home == "page" {
		t.Errorf(`href="/" must never be a prefix match, got aria-current=%q`, home)
	}
}

// The href's own page counts as a match, with or without the trailing
// slash on the href. Before, "/blog/" went dark on exactly /blog.
func TestMatchPrefixMatchesOwnPage(t *testing.T) {
	chromedptest.Parallel(t)
	srv := navPrefixServer(t)
	ctx := chromedptest.Context(t, chromedptest.Reusable())

	var docs, blog string
	chromedptest.MustDof(t, ctx, "chromedp /docs", chromedp.Navigate(srv.URL+"/docs"), chromedp.WaitVisible(chromedp.ID(`docs`)), chromedp.Poll[chromedp.Void](`typeof window.__gofastr?._updateActiveLink === 'function'`), chromedptest.EvalInto(`document.getElementById('docs').getAttribute('aria-current')`, &docs))
	if docs != "page" {
		t.Errorf(`href="/docs" must be active on /docs, got aria-current=%q`, docs)
	}

	chromedptest.MustDof(t, ctx, "chromedp /blog", chromedp.Navigate(srv.URL+"/blog"), chromedp.WaitVisible(chromedp.ID(`blog`)), chromedp.Poll[chromedp.Void](`typeof window.__gofastr?._updateActiveLink === 'function'`), chromedptest.EvalInto(`document.getElementById('blog').getAttribute('aria-current')`, &blog))
	if blog != "page" {
		t.Errorf(`href="/blog/" must be active on /blog (its own canonical page), got aria-current=%q`, blog)
	}
}

// The other half of the slash mismatch: a trailing slash on the PATH against a slashless href.
func TestMatchPrefixTrailingSlashPath(t *testing.T) {
	chromedptest.Parallel(t)
	srv := navPrefixServer(t)
	ctx := chromedptest.Context(t, chromedptest.Reusable())

	var docs, old string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/docs/"), chromedp.WaitVisible(chromedp.ID(`docs`)), chromedp.Poll[chromedp.Void](`typeof window.__gofastr?._updateActiveLink === 'function'`), chromedptest.EvalInto(`document.getElementById('docs').getAttribute('aria-current')`, &docs), chromedptest.EvalInto(`document.getElementById('docsold').getAttribute('aria-current')`, &old))
	if docs != "page" {
		t.Errorf(`href="/docs" must be active on /docs/, got aria-current=%q`, docs)
	}
	if old == "page" {
		t.Errorf(`href="/docs-old" must not match /docs/`)
	}
}

// Client-side navigation runs the same matcher, so a descendant reached
// without a page load has to land in the same state as a cold load.
func TestMatchPrefixAfterClientNav(t *testing.T) {
	chromedptest.Parallel(t)
	srv := navPrefixServer(t)
	ctx := chromedptest.Context(t, chromedptest.Reusable())

	var docs, path string
	var sameDocument bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`deep`)), chromedp.Poll[chromedp.Void](`typeof window.__gofastr?._updateActiveLink === 'function'`), chromedp.Evaluate[chromedp.Void](`window.__prefixNavSentinel = true`), chromedp.Click(chromedp.ID(`deep`)), chromedp.Poll[chromedp.Void](`location.pathname === '/docs/getting-started' && document.getElementById('docs')?.getAttribute('aria-current') === 'page'`), chromedptest.EvalInto(`location.pathname`, &path), chromedptest.EvalInto(`document.getElementById('docs').getAttribute('aria-current')`, &docs), chromedptest.EvalInto(`window.__prefixNavSentinel === true`, &sameDocument))
	if path != "/docs/getting-started" {
		t.Fatalf("client nav did not reach the descendant route, at %q", path)
	}
	if !sameDocument {
		t.Fatal("the link performed a full reload instead of client navigation")
	}
	if docs != "page" {
		t.Errorf(`href="/docs" must be active after client nav to /docs/getting-started, got aria-current=%q`, docs)
	}
}

// The attribute's VALUE is the prefix when non-empty: ui.Sidebar emits MatchPath there, and the value can differ.
func TestMatchPrefixAttributeValueWinsOverHref(t *testing.T) {
	chromedptest.Parallel(t)
	srv := navPrefixServer(t)
	ctx := chromedptest.Context(t, chromedptest.Reusable())

	var state map[string]any
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/projects/billing/issues/42"), chromedp.WaitVisible(chromedp.ID(`ov`)), chromedp.Poll[chromedp.Void](`typeof window.__gofastr?._updateActiveLink === 'function'`), chromedptest.EvalInto(`(() => ({
			ov: document.getElementById('ov').getAttribute('aria-current'),
			ovActive: document.getElementById('ov').classList.contains('active'),
			other: document.getElementById('other').getAttribute('aria-current'),
		}))()`, &state))
	if state["ov"] != "page" || state["ovActive"] != true {
		t.Errorf("value-bearing match-prefix link did not light up on its section (aria-current=%v active=%v); the module must use the attribute's value as the prefix", state["ov"], state["ovActive"])
	}
	if state["other"] != nil {
		t.Errorf("link whose prefix value does not match must stay dark, got aria-current=%v", state["other"])
	}
}

func TestMatchPrefixTrueReadsAsTheBareFlag(t *testing.T) {
	chromedptest.Parallel(t)
	srv := navPrefixServer(t)
	ctx := chromedptest.Context(t, chromedptest.Reusable())

	for _, c := range []struct{ path, want string }{
		{"/guides", "page"},
		{"/guides/first-steps", "page"},
		{"/guides-old", ""},
		{"/true", ""},
	} {
		var flag string
		if err := chromedp.Do(ctx,
			chromedp.Navigate(srv.URL+c.path),
			chromedp.WaitVisible(chromedp.ID(`flag`)),
			chromedp.Poll[chromedp.Void](`typeof window.__gofastr?._updateActiveLink === 'function'`),
			chromedptest.EvalInto(`document.getElementById('flag').getAttribute('aria-current') || ''`, &flag),
		); err != nil {
			t.Fatalf("chromedp %s: %v", c.path, err)
		}
		if flag != c.want {
			t.Errorf(`href="/guides" with data-cui-match-prefix="true" on %s: aria-current=%q, want %q`, c.path, flag, c.want)
		}
	}
}

// navRollbackRoutes: /p/* render under the plain navigator, /o/* hold
// an outlet, so the envelope module's navigator runs them.
const navRollbackRoutes = `<script type="application/json" id="gofastr-routes">[` +
	`{"path":"/p/a","layouts":["l:p"]},{"path":"/p/b","layouts":["l:p"]},{"path":"/p/c","layouts":["l:p"]},{"path":"/p/d","layouts":["l:p"]},` +
	`{"path":"/o/a","layouts":["l:o"]},{"path":"/o/b","layouts":["l:o"]},{"path":"/o/c","layouts":["l:o"]},{"path":"/o/d","layouts":["l:o"]}` +
	`]</script>`

func navRollbackPage(base, id string) string {
	outlet := ""
	if base == "/o" {
		outlet = `<div data-cui-outlet="l:o#aside" id="aside">aside</div>`
	}
	key := "l:" + base[1:]
	return `<!doctype html><html lang="en"><head><title>` + id + `</title>` + navRollbackRoutes + `</head><body>` +
		`<div data-cui-layout="` + base[1:] + `" data-cui-layout-key="` + key + `">` + outlet +
		`<main role="main" tabindex="-1" data-cui-layout-slot="` + key + `">` +
		navRollbackContent(base, id) +
		`</main></div><script src="/__gofastr/runtime.js"></script></body></html>`
}

func navRollbackContent(base, id string) string {
	return `<h1 id="` + base[1:] + `-` + id + `">` + id + `</h1>`
}

// A navigation that fails puts the address bar back on the page the DOM still shows.
func TestFailedNavRollsBackToTheShownPage(t *testing.T) {
	chromedptest.Parallel(t)
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold) })
	srv := navRollbackServer(t, hold)
	for _, base := range []string{"/p", "/o"} {
		failedNavRollsBack(t, srv, base)
	}
}

// navRollbackServer serves pages a and d under /p and /o, b that never
// answers before hold closes, and c and e that fail.
func navRollbackServer(t *testing.T, hold <-chan struct{}) *httptest.Server {
	t.Helper()

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	for _, base := range []string{"/p", "/o"} {
		for _, id := range []string{"a", "d"} {
			mux.HandleFunc(base+"/"+id, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				if r.Header.Get("X-Gofastr-Navigate") == "1" {
					w.Header().Set("X-Gofastr-Partial", "true")
					w.Header().Set("X-Gofastr-Title", id)
					w.Header().Set("X-Gofastr-Swap", "l:"+base[1:])
					fmt.Fprint(w, navRollbackContent(base, id))
					return
				}
				fmt.Fprint(w, navRollbackPage(base, id))
			})
		}
		// B never answers while the test runs: it is the navigation C
		// supersedes.
		mux.HandleFunc(base+"/b", func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-hold:
			case <-r.Context().Done():
			}
		})
		// C and E fail: a non-HTML answer is a failed navigation.
		for _, id := range []string{"c", "e"} {
			mux.HandleFunc(base+"/"+id, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/plain")
				w.WriteHeader(http.StatusInternalServerError)
				fmt.Fprint(w, "boom")
			})
		}
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// failedNavRollsBack checks, under base, a failed navigation rolls back
// to the page shown, past a superseded one and after a loaded one.
func failedNavRollsBack(t *testing.T, srv *httptest.Server, base string) {
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	id := base[1:]
	settled := func(path string) chromedp.Action[chromedp.Void] {
		return chromedp.Poll[chromedp.Void](`location.pathname !== '` + base + path + `' && !document.documentElement.hasAttribute('aria-busy')`)
	}
	shown := func(page string) string {
		return `location.pathname + ' ' + __gofastr.currentPath + ' ' + !!document.getElementById('` + id + `-` + page + `')`
	}
	var got, again string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+base+"/a"),
		chromedp.WaitVisible(chromedp.ID(`#`+id+`-a`)),
		chromedp.Evaluate[chromedp.Void](`__gofastr.navigate('`+base+`/b')`),
		chromedp.Poll[chromedp.Void](`location.pathname === '`+base+`/b'`),
		chromedp.Evaluate[chromedp.Void](`__gofastr.navigate('`+base+`/c')`),
		// C's failure clears the busy flag once it has rolled back.
		settled("/c"),
		chromedptest.EvalInto(shown("a"), &got),
		chromedp.Evaluate[chromedp.Void](`__gofastr.navigate('`+base+`/d')`),
		chromedp.WaitVisible(chromedp.ID(`#`+id+`-d`)),
		chromedp.Evaluate[chromedp.Void](`__gofastr.navigate('`+base+`/e')`),
		settled("/e"),
		chromedptest.EvalInto(shown("d"), &again),
	); err != nil {
		t.Fatalf("%s: chromedp: %v", base, err)
	}
	if want := base + "/a " + base + "/a true"; got != want {
		t.Errorf("%s: after B pending then C failing, location, router path, A shown = %q, want %q", base, got, want)
	}
	if want := base + "/d " + base + "/d true"; again != want {
		t.Errorf("%s: after D loaded then E failing, location, router path, D shown = %q, want %q", base, again, want)
	}
}

// The server percent-decodes a segment before it tests a typed constraint (app.RoutePath), so /orders/%33%34 is the :id:int route.
func TestRouteLookupDecodesSegment(t *testing.T) {
	chromedptest.Parallel(t)
	s := newRouteDecodeSite(t)

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var sameAfterEnc, sameAfterBad bool
	var errs string
	chromedptest.MustDof(t, ctx, "chromedp",
		chromedp.Navigate(s.srv.URL+"/orders/12"),
		chromedp.WaitVisible(chromedp.ID(`screen-12`)),
		chromedp.Poll[chromedp.Void](`window.__cap === true`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__sameDoc = true; window.__errs = []; window.addEventListener('error', function (e) { window.__errs.push(String(e.message)); }); true`),
		// %33%34 is 34: the int route, same scripts, a partial swap.
		chromedp.Click(chromedp.ID(`to-enc`)),
		chromedp.WaitVisible(chromedp.ID(`screen-34`)),
		chromedptest.EvalInto(`window.__sameDoc === true`, &sameAfterEnc),
		chromedptest.EvalInto(`(window.__errs || []).join('; ')`, &errs),
	)
	s.mu.Lock()
	encPartials := s.partials["%33%34"]
	s.mu.Unlock()
	if !sameAfterEnc || encPartials != 1 {
		t.Fatalf("/orders/12 → /orders/%%33%%34 reloaded the document (partials %d), want a partial swap: the client tested the raw segment against :id:int", encPartials)
	}
	if errs != "" {
		t.Fatalf("navigation threw: %s", errs)
	}
	chromedptest.MustDof(t, ctx, "chromedp",
		chromedp.Navigate(s.srv.URL+"/things/1"),
		chromedp.WaitVisible(chromedp.ID(`screen-1`)),
		chromedp.Poll[chromedp.Void](`!!(window.__gofastr && window.__gofastr.loadModule)`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__sameDoc = true`),
		// x%E0%A4 does not decode: the slug route, the same document.
		chromedp.Click(chromedp.ID(`to-bad`)),
		chromedp.WaitVisible(chromedp.ID(`screen-slug`)),
		chromedptest.EvalInto(`window.__sameDoc === true`, &sameAfterBad),
	)
	s.mu.Lock()
	defer s.mu.Unlock()
	if !sameAfterBad || s.partials["x%E0%A4"] != 1 {
		t.Errorf("/things/1 → /things/x%%E0%%A4 reloaded the document (partials %v), want a partial swap: the lookup threw on a malformed escape", s.partials)
	}
}

// routeDecodeSite serves /orders/ and /things/ pages, each with an int
// and a slug route, counting partial requests by raw segment.
type routeDecodeSite struct {
	srv      *httptest.Server
	mu       sync.Mutex
	partials map[string]int
}

func newRouteDecodeSite(t *testing.T) *routeDecodeSite {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	s := &routeDecodeSite{partials: map[string]int{}}
	routes := `<script type="application/json" id="gofastr-routes">[` +
		`{"path":"/orders/:id:int","docScripts":["/cap.js"]},{"path":"/orders/:slug"},` +
		`{"path":"/things/:id:int"},{"path":"/things/:slug"}]</script>`
	links := `<a id="to-enc" href="/orders/%33%34">34</a> <a id="to-bad" href="/things/x%E0%A4">bad</a>`

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, js)
	})
	mux.HandleFunc("/cap.js", func(w http.ResponseWriter, _ *http.Request) {
		writeJS(w, `window.__cap = true;`)
	})
	page := func(w http.ResponseWriter, r *http.Request) {
		ep := r.URL.EscapedPath()
		raw := ep[strings.LastIndex(ep, "/")+1:]
		seg := raw
		if d, err := url.PathUnescape(raw); err == nil {
			seg = d
		}
		numeric := seg != "" && strings.Trim(seg, "0123456789") == ""
		id := "slug"
		if numeric {
			id = seg
		}
		body := `<h1 id="screen-` + id + `">` + id + `</h1>` + links
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			s.mu.Lock()
			s.partials[raw]++
			s.mu.Unlock()
			w.Header().Set("X-Gofastr-Partial", "true")
			fmt.Fprint(w, body)
			return
		}
		cap := ""
		if numeric && strings.HasPrefix(r.URL.Path, "/orders/") {
			cap = `<script src="/cap.js" data-cui-doc></script>`
		}
		fmt.Fprint(w, `<!doctype html><html><head><title>t</title>`+routes+`</head><body>`+
			`<main role="main" tabindex="-1">`+body+`</main>`+cap+
			`<script src="/__gofastr/runtime.js"></script></body></html>`)
	}
	mux.HandleFunc("/orders/", page)
	mux.HandleFunc("/things/", page)
	s.srv = httptest.NewServer(mux)
	t.Cleanup(s.srv.Close)
	return s
}

// TestNav_RejectsStaleResponseRace pins the SPA navigator stale-response guard.
func TestNav_RejectsStaleResponseRace(t *testing.T) {
	chromedptest.Parallel(t)

	var aBegun sync.WaitGroup
	aBegun.Add(1)
	releaseA := make(chan struct{})
	var aServed, bServed int

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	// /a is the SLOW response, it blocks until the test releases it, so
	// /b's fetch is guaranteed to complete first.
	mux.HandleFunc("/a", func(w http.ResponseWriter, r *http.Request) {
		aServed++
		aBegun.Done()
		<-releaseA
		writeHTML(w, `<main role="main"><span id="marker">PAGE-A</span></main>`)
	})
	mux.HandleFunc("/b", func(w http.ResponseWriter, r *http.Request) {
		bServed++
		writeHTML(w, `<main role="main"><span id="marker">PAGE-B</span></main>`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		writeHTML(w, `<!doctype html><html><head><title>race</title>
  <script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/a"},{"path":"/b"}]</script>
</head><body>
  <main role="main" tabindex="-1"><span id="marker">HOME</span></main>
  <a id="goA" href="/a">A</a>
  <a id="goB" href="/b">B</a>
  <span id="ready">ready</span>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var marker, urlBar string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Click(chromedp.ID(`goA`)), chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error { aBegun.Wait(); return nil }), chromedp.Click(chromedp.ID(`goB`)), chromedp.WaitVisible(chromedp.ID(`marker`)), chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error { close(releaseA); return nil }), chromedp.Sleep(700*time.Millisecond), chromedptest.Into(&marker, chromedp.Text(chromedp.ID(`marker`))), chromedptest.Into(&urlBar, chromedp.Location()))

	if aServed < 1 || bServed < 1 {
		t.Fatalf("test is vacuous: /a served=%d /b served=%d", aServed, bServed)
	}
	if marker != "PAGE-B" {
		t.Errorf("STALE SWAP: after A's delayed response, <main> shows %q (URL=%q) — a stale nav response corrupted the DOM; expected PAGE-B", marker, urlBar)
	}
	if !contains(urlBar, "/b") {
		t.Errorf("URL bar drifted to %q — expected /b", urlBar)
	}
}

// The route manifest lists /orders/:id:int (scoped to a document script) before /orders/:slug, the order the server.
func TestTypedSegmentPicksServerRoute(t *testing.T) {
	chromedptest.Parallel(t)

	var mu sync.Mutex
	partials := map[string]int{}
	routes := `<script type="application/json" id="gofastr-routes">[` +
		`{"path":"/orders/:id:int","docScripts":["/cap.js"]},{"path":"/orders/:slug"}]</script>`
	links := `<a id="to-34" href="/orders/34">34</a> <a id="to-help" href="/orders/help">help</a>`

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	mux.HandleFunc("/cap.js", func(w http.ResponseWriter, _ *http.Request) {
		writeJS(w, `window.__cap = true;`)
	})
	mux.HandleFunc("/orders/", func(w http.ResponseWriter, r *http.Request) {
		seg := strings.TrimPrefix(r.URL.Path, "/orders/")
		numeric := seg != "" && strings.Trim(seg, "0123456789") == ""
		body := `<h1 id="screen-` + seg + `">` + seg + `</h1>` + links
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			mu.Lock()
			partials[r.URL.Path]++
			mu.Unlock()
			w.Header().Set("X-Gofastr-Partial", "true")
			fmt.Fprint(w, body)
			return
		}
		cap := ""
		if numeric {
			cap = `<script src="/cap.js" data-cui-doc></script>`
		}
		fmt.Fprint(w, `<!doctype html><html><head><title>t</title>`+routes+`</head><body>`+
			`<main role="main" tabindex="-1">`+body+`</main>`+cap+
			`<script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var sameAfter34, sameAfterHelp, capAfterHelp bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/orders/12"), chromedp.WaitVisible(chromedp.ID(`screen-12`)), chromedp.Poll[chromedp.Void](`window.__cap === true`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__sameDoc = true`), chromedp.Click(chromedp.ID(`to-34`)), chromedp.WaitVisible(chromedp.ID(`screen-34`)), chromedptest.EvalInto(`window.__sameDoc === true`, &sameAfter34), chromedp.Click(chromedp.ID(`to-help`)), chromedp.WaitVisible(chromedp.ID(`screen-help`)), chromedptest.EvalInto(`window.__sameDoc === true`, &sameAfterHelp), chromedptest.EvalInto(`window.__cap === true`, &capAfterHelp))
	mu.Lock()
	defer mu.Unlock()
	if !sameAfter34 || partials["/orders/34"] != 1 {
		t.Fatalf("/orders/12 → /orders/34 reloaded the document (partials %v), want a partial swap", partials)
	}
	if sameAfterHelp || capAfterHelp || partials["/orders/help"] != 0 {
		t.Errorf("/orders/34 → /orders/help kept the document (same %v, capability %v, partials %v), want a document load: the client matched :id:int against \"help\"",
			sameAfterHelp, capAfterHelp, partials)
	}
}

// TestRpcNavigateRefusesJavascriptScheme: security: a successful RPC whose data-cui-rpc-navigate carries an.
func TestRpcNavigateRefusesJavascriptScheme(t *testing.T) {
	chromedptest.Parallel(t)

	var mutateN atomic.Int32
	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/mutate", func(w http.ResponseWriter, r *http.Request) {
		mutateN.Add(1)
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte("ok"))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeHTML(w, `<!doctype html><html><head><title>nav-guard</title>
  <script type="application/json" id="gofastr-routes">[{"path":"/"}]</script>
</head><body>
  <main role="main" tabindex="-1">
    <button id="mut" data-cui-rpc="/mutate" data-cui-rpc-method="POST"
            data-cui-rpc-navigate="javascript:alert(1)">mutate</button>
  </main>
  <span id="ready">ready</span>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var joined string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Evaluate[chromedp.Void](`(function(){
			window.__navCalls=[];
			var ps=history.pushState.bind(history);
			var rs=history.replaceState.bind(history);
			history.pushState=function(s,t,u){window.__navCalls.push('P'+String(u));try{return ps(s,t,u)}catch(e){}};
			history.replaceState=function(s,t,u){window.__navCalls.push('R'+String(u));try{return rs(s,t,u)}catch(e){}};
		})();`), chromedp.Click(chromedp.ID(`mut`)), chromedp.Sleep(700*time.Millisecond), chromedptest.EvalInto(`(window.__navCalls||[]).join('\n')`, &joined))

	if mutateN.Load() < 1 {
		t.Fatal("RPC /mutate was never called — click did not exercise the navigate path; test is vacuous")
	}
	if joined != "" && contains(joined, "javascript:") {
		t.Errorf("SECURITY: data-cui-rpc-navigate=javascript: reached history API — guard bypassed:\n%s", joined)
	}
}

// The router keys on path+search: its current path, the screen cache and gofastr:navigate's detail.path.

// TestNavigateRelativeQueryKeysByPage: navigate('?p=2') is this page's second page.
func TestNavigateRelativeQueryKeysByPage(t *testing.T) {
	chromedptest.Parallel(t)

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	routes := `<script type="application/json" id="gofastr-routes">[{"path":"/a"},{"path":"/b"}]</script>`
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		name := "a"
		if r.URL.Path == "/b" {
			name = "b"
		}
		body := `<h1 id="screen" data-page="` + name + `" data-q="` + r.URL.RawQuery + `">` + name + ` ` + r.URL.RawQuery + `</h1><a id="to-b" href="/b">B</a>`
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("X-Gofastr-Partial", "true")
			fmt.Fprint(w, body)
			return
		}
		fmt.Fprint(w, `<!doctype html><html><head><title>t</title>`+routes+`</head><body>`+
			`<main role="main" tabindex="-1">`+body+`</main>`+
			`<script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var got, current string
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.CSS(`#screen[data-page="a"]`)), chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('?p=2'); true`), chromedp.WaitVisible(chromedp.CSS(`#screen[data-page="a"][data-q="p=2"]`)), chromedp.Click(chromedp.ID(`to-b`)), chromedp.WaitVisible(chromedp.CSS(`#screen[data-page="b"]`)), chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('?p=2'); true`), chromedp.Poll[chromedp.Void](`location.pathname + location.search === '/b?p=2'`), chromedp.WaitVisible(chromedp.CSS(`#screen[data-q="p=2"]`)), chromedptest.EvalInto(`location.pathname + location.search + ' shows page ' + document.getElementById('screen').getAttribute('data-page')`, &got), chromedptest.EvalInto(`window.__gofastr.currentPath`, &current))
	if got != "/b?p=2 shows page b" {
		t.Fatalf("navigate('?p=2') on /b after the same call on /a: %s (want /b?p=2 shows page b)", got)
	}
	if current != "/b?p=2" {
		t.Errorf("after navigate('?p=2') on /b the router's current path is %q, want /b?p=2", current)
	}
}

// TestNavigateFragmentKeepsPageScopedWidgets: navigate('/b#frag') lands on the page /b.
func TestNavigateFragmentKeepsPageScopedWidgets(t *testing.T) {
	chromedptest.Parallel(t)

	var mu sync.Mutex
	var pages []string
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	// The server side of .Pages("/b"): the widget is offered on /b only.
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, r *http.Request) {
		page := r.URL.Query().Get("page")
		mu.Lock()
		pages = append(pages, page)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if page != "/b" {
			fmt.Fprint(w, `[]`)
			return
		}
		fmt.Fprint(w, `[{"hidden":true,"cfg":{"name":"scoped","chromePath":"/chrome/scoped"}}]`)
	})
	serveTwoScreens(mux, "/b")
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var synced, navPath, hash string
	var inCatalog bool
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedp.Evaluate[chromedp.Void](`window.__synced = new Promise((done) => addEventListener('gofastr:widgets-synced', (e) => { if (e.detail.path !== '/a') done(e.detail.path); }));
			addEventListener('gofastr:navigate', (e) => { window.__navPath = e.detail.path; }); true`), chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/b#frag'); true`), chromedp.WaitVisible(chromedp.ID(`screen-b`)), chromedptest.EvalInto(`window.__synced`, &synced, chromedp.EvalAwaitPromise), chromedptest.EvalInto(`!!(window.__gofastr._widgetCatalog && window.__gofastr._widgetCatalog.scoped)`, &inCatalog), chromedptest.EvalInto(`window.__navPath`, &navPath), chromedptest.EvalInto(`location.hash`, &hash))
	mu.Lock()
	defer mu.Unlock()
	if synced != "/b" || !inCatalog {
		t.Fatalf("after navigate('/b#frag'): widgets-synced path %q (want /b), scoped widget in catalog %v (want true); catalog pages asked %q", synced, inCatalog, pages)
	}
	if navPath != "/b" {
		t.Errorf("gofastr:navigate detail.path = %q after navigate('/b#frag'), want /b", navPath)
	}
	// The fragment is not dropped: it rides the URL, where the post-swap
	// scroll reads it.
	if hash != "#frag" {
		t.Errorf("location.hash = %q after navigate('/b#frag'), want #frag", hash)
	}
}

// fragmentSite serves /a and /b, counting the requests for /b.
func fragmentSite(t *testing.T, envelope bool) (*httptest.Server, *atomic.Int32) {
	t.Helper()

	var fetchesB atomic.Int32
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	outlet := ""
	if envelope {
		outlet = `<div data-cui-outlet="l:site#side">SIDE</div>`
	}
	page := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/b" {
				fetchesB.Add(1)
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if r.Header.Get("X-Gofastr-Navigate") == "1" {
				w.Header().Set("X-Gofastr-Partial", "true")
				w.Header().Set("X-Gofastr-Title", "t")
				w.Header().Set("X-Gofastr-Swap", "l:site")
				if envelope {
					w.Header().Set("X-Gofastr-Envelope", "2")
					fmt.Fprint(w, `<template data-cui-fill="l:site">`+body+`</template>`)
					return
				}
				fmt.Fprint(w, body)
				return
			}
			fmt.Fprint(w, `<!doctype html><html><head><title>t</title>`+
				`<script type="application/json" id="gofastr-routes">`+
				`[{"path":"/a","layouts":["l:site"]},{"path":"/old","layouts":["l:site"]},{"path":"/b","layouts":["l:site"]}]</script>`+
				`</head><body><div data-cui-layout="site" data-cui-layout-key="l:site">`+outlet+
				`<main role="main" tabindex="-1" data-cui-layout-slot="l:site">`+body+
				`</main></div><script src="/__gofastr/runtime.js"></script></body></html>`)
		}
	}
	mux.HandleFunc("/a", page(`<h1 id="screen-a">A</h1><a id="to-old" href="/old">old</a>`+
		`<form id="f" data-cui-spa method="get" action="/b#frag"><input name="q" value="x"><button id="go" type="submit">Go</button></form>`))
	mux.HandleFunc("/old", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Gofastr-Location", "/b#frag")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	})
	mux.HandleFunc("/b", page(`<h1 id="screen-b">B</h1><input id="typed"><a id="jump" href="#other">jump</a>`+
		`<div style="height:1500px"></div><h2 id="frag">frag</h2><div style="height:1500px"></div><h2 id="other">other</h2><div style="height:1500px"></div>`))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, &fetchesB
}

// TestFragmentArrivalThenAnchorJumpKeepsPage: the reader lands on /b#frag, types into a field, and follows an in-page "#other" link.
func TestFragmentArrivalThenAnchorJumpKeepsPage(t *testing.T) {
	chromedptest.Parallel(t)
	arrivals := []struct {
		name   string
		arrive chromedp.Action[chromedp.Void]
		url    string // after the jump
	}{
		{"navigate", chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/b#frag'); true`), "/b#other"},
		{"spa-get-form", chromedp.Click(chromedp.ID(`go`)), "/b?q=x#other"},
		{"redirect-location", chromedp.Click(chromedp.ID(`to-old`)), "/b#other"},
	}
	for _, nav := range []struct {
		name     string
		envelope bool
	}{{"core", false}, {"envelope", true}} {
		for _, a := range arrivals {
			t.Run(nav.name+"/"+a.name, func(t *testing.T) { fragmentArrivalThenJump(t, nav.envelope, a.arrive, a.url) })
		}
	}
}

// fragmentArrivalThenJump arrives at /b#frag through arrive, jumps to
// #other in the page, and checks the page stayed and the URL is url.
func fragmentArrivalThenJump(t *testing.T, envelope bool, arrive chromedp.Action[chromedp.Void], url string) {
	srv, fetchesB := fragmentSite(t, envelope)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var typed, href, current, arrived string
	var loaded bool
	var arrivedY, fragY float64
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`screen-a`)),
		arrive,
		chromedp.WaitVisible(chromedp.ID(`screen-b`)),
		// The arrival's own scroll to #frag settles first.
		chromedp.Poll[chromedp.Void](`Math.abs(document.getElementById('frag').getBoundingClientRect().top) < 2`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.EvalInto(`window.scrollY`, &arrivedY),
		chromedptest.EvalInto(`document.getElementById('frag').getBoundingClientRect().top + window.scrollY`, &fragY),
		chromedptest.EvalInto(`location.pathname + location.search + location.hash`, &arrived),
		chromedptest.EvalInto(`window.__gofastr.currentPath`, &current),
		chromedptest.EvalInto(`!!window.__gofastr._navHooks.envelope`, &loaded),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('typed').value = 'draft'; true`),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('jump').click(); true`),
		chromedp.Poll[chromedp.Void](`location.hash === '#other'`),
		// Room for a (wrong) re-fetch and swap to land.
		chromedp.Sleep(700*time.Millisecond),
		chromedptest.EvalInto(`(document.getElementById('typed') || {}).value || ''`, &typed),
		chromedptest.EvalInto(`location.pathname + location.search + location.hash`, &href),
	); err != nil {
		t.Fatalf("chromedp: %v (arrived at %q, current path %q)", err, arrived, current)
	}
	if loaded != envelope {
		t.Fatalf("envelope module loaded = %v, want %v", loaded, envelope)
	}
	if got := fetchesB.Load(); got != 1 || typed != "draft" {
		t.Fatalf("an in-page #other jump on /b: /b fetched %d times (want 1), typed value %q (want \"draft\"), url %s, router path on arrival %q", got, typed, href, current)
	}
	if href != url {
		t.Errorf("after the jump the URL is %s, want %s", href, url)
	}
	if d := arrivedY - fragY; arrivedY < 1000 || d < -2 || d > 2 {
		t.Errorf("the arrival at %s left scrollY = %v, want #frag's offset %v", arrived, arrivedY, fragY)
	}
}

// TestRedirectLocationOffOriginLoadsNothing: the redirect leg resolves a same-origin target to its path, and only that.
func TestRedirectLocationOffOriginLoadsNothing(t *testing.T) {
	chromedptest.Parallel(t)
	for _, nav := range []struct {
		name     string
		envelope bool
	}{{"core", false}, {"envelope", true}} {
		t.Run(nav.name, func(t *testing.T) { offOriginRedirectLoadsNothing(t, nav.envelope) })
	}
}

func offOriginRedirectLoadsNothing(t *testing.T, envelope bool) {
	srv, asked, fetchesB := offOriginRedirectServer(t, envelope)

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var shownA bool
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`screen-a`)),
		chromedp.Click(chromedp.ID(`to-old`)),
		chromedp.Func(func(context.Context, *chromedp.Target) error {
			for i := 0; i < 100 && asked.Load() == 0; i++ {
				time.Sleep(50 * time.Millisecond)
			}
			return nil
		}),
		// Room for a (wrong) load of this origin's /b to land.
		chromedp.Sleep(700*time.Millisecond),
		chromedptest.EvalInto(`!!document.getElementById('screen-a') && !document.getElementById('screen-b')`, &shownA),
	)
	if asked.Load() == 0 {
		t.Fatal("setup: the link never requested /old")
	}
	if got := fetchesB.Load(); got != 0 || !shownA {
		t.Fatalf("an off-origin X-Gofastr-Location: this origin's /b fetched %d times (want 0), page A still shown = %v (want true)", got, shownA)
	}
}

// offOriginRedirectServer serves /a, whose link to /old answers an X-Gofastr-Location on a closed port of another.
func offOriginRedirectServer(t *testing.T, envelope bool) (*httptest.Server, *atomic.Int32, *atomic.Int32) {
	t.Helper()

	var fetchesB, asked atomic.Int32
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	outlet := ""
	if envelope {
		outlet = `<div data-cui-outlet="l:site#side">SIDE</div>`
	}
	mux.HandleFunc("/a", func(w http.ResponseWriter, r *http.Request) {
		writeHTML(w, `<!doctype html><html><head><title>t</title>`+
			`<script type="application/json" id="gofastr-routes">`+
			`[{"path":"/a","layouts":["l:site"]},{"path":"/old","layouts":["l:site"]},{"path":"/b","layouts":["l:site"]}]</script>`+
			`</head><body><div data-cui-layout="site" data-cui-layout-key="l:site">`+outlet+
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:site"><h1 id="screen-a">A</h1><a id="to-old" href="/old">old</a>`+
			`</main></div><script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	mux.HandleFunc("/old", func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		// A closed port on another origin: nothing answers there.
		w.Header().Set("X-Gofastr-Location", "http://127.0.0.1:1/b#frag")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	})
	mux.HandleFunc("/b", func(w http.ResponseWriter, r *http.Request) {
		fetchesB.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		w.Header().Set("X-Gofastr-Swap", "l:site")
		fmt.Fprint(w, `<h1 id="screen-b">B</h1>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, &asked, &fetchesB
}

// TestNavigateRelativeQueryStaysSoftUnderLocalePrefix: navigate('?p=2') on /es/list is /es/list?p=2, the same locale.
func TestNavigateRelativeQueryStaysSoftUnderLocalePrefix(t *testing.T) {
	chromedptest.Parallel(t)

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	mux.HandleFunc("/es/list", func(w http.ResponseWriter, r *http.Request) {
		body := `<h1 id="screen" data-q="` + r.URL.RawQuery + `">lista ` + r.URL.RawQuery + `</h1>`
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("X-Gofastr-Partial", "true")
			fmt.Fprint(w, body)
			return
		}
		fmt.Fprint(w, `<!doctype html><html lang="es"><head><title>t</title>`+
			`<script type="application/json" id="gofastr-routes">[{"path":"/list"}]</script>`+
			`<script type="application/json" id="gofastr-locales">{"prefixes":["es"]}</script></head><body>`+
			`<main role="main" tabindex="-1">`+body+`</main>`+
			`<script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var sameDoc bool
	var at string
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/es/list"), chromedp.WaitVisible(chromedp.ID(`screen`)), chromedp.Evaluate[chromedp.Void](`window.__stamp = 1; window.__gofastr.navigate('?p=2'); true`), chromedp.WaitVisible(chromedp.CSS(`#screen[data-q="p=2"]`)), chromedptest.EvalInto(`window.__stamp === 1`, &sameDoc), chromedptest.EvalInto(`location.pathname + location.search`, &at))
	if at != "/es/list?p=2" || !sameDoc {
		t.Fatalf("navigate('?p=2') on /es/list: at %s (want /es/list?p=2), same document = %v (want true)", at, sameDoc)
	}
}

// TestNavigateRelativePathResolvesOnce: navigate('sub/b') on /dir/a is /dir/sub/b.
func TestNavigateRelativePathResolvesOnce(t *testing.T) {
	chromedptest.Parallel(t)
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var asked []string
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, js)
	})
	mux.HandleFunc("/dir/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.Path)
		mu.Unlock()
		if r.URL.Path != "/dir/a" && r.URL.Path != "/dir/sub/b" {
			http.NotFound(w, r)
			return
		}
		body := `<h1 id="screen" data-path="` + r.URL.Path + `">` + r.URL.Path + `</h1>`
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("X-Gofastr-Partial", "true")
			fmt.Fprint(w, body)
			return
		}
		fmt.Fprint(w, `<!doctype html><html><head><title>t</title>`+
			`<script type="application/json" id="gofastr-routes">[{"path":"/dir/a"},{"path":"/dir/sub/b"}]</script></head><body>`+
			`<main role="main" tabindex="-1">`+body+`</main>`+
			`<script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var at, current string
	err = chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/dir/a"),
		chromedp.WaitVisible(chromedp.ID(`screen`)),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('sub/b'); true`),
		chromedp.Poll[chromedp.Void](`document.querySelector('#screen[data-path="/dir/sub/b"]') !== null`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.EvalInto(`location.pathname`, &at),
		chromedptest.EvalInto(`window.__gofastr.currentPath`, &current),
	)
	mu.Lock()
	defer mu.Unlock()
	if err != nil {
		t.Fatalf("navigate('sub/b') on /dir/a never showed /dir/sub/b: %v; paths requested: %q", err, asked)
	}
	if at != "/dir/sub/b" || current != "/dir/sub/b" {
		t.Fatalf("navigate('sub/b') on /dir/a: URL %s, router path %s (want /dir/sub/b for both); paths requested: %q", at, current, asked)
	}
}

func TestPageMetadataFollowsStaticAndPartialAreaNavigation(t *testing.T) {
	chromedptest.Parallel(t)
	for _, partial := range []bool{false, true} {
		t.Run(fmt.Sprintf("partial=%v", partial), func(t *testing.T) {

			mux := http.NewServeMux()
			handleRuntimeModules(t, mux)
			mountCoreJS(t, mux)
			mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
				lang, other, label := "en", "es", "Skip content"
				if r.URL.Path == "/es" {
					lang, other, label = "es", "en", "Saltar contenido"
				}
				head := `<meta data-cui-page-meta="" name="description" content="` + lang + `"><link data-cui-page-meta="" rel="alternate" hreflang="` + other + `" href="/` + other + `">`
				body := `<h1 id="screen-` + lang + `">` + lang + `</h1><a id="next" href="/` + other + `">Next</a>`
				w.Header().Set("Content-Type", "text/html")
				if partial && r.Header.Get("X-Gofastr-Navigate") == "1" {
					w.Header().Set("X-Gofastr-Partial", "true")
					w.Header().Set("X-Gofastr-Envelope", "2")
					w.Header().Set("X-Gofastr-Swap", "l:site")
					carrier := `<template data-cui-page-head="` + html.EscapeString(head+`<script>window.pageHeadPoison=true</script>`) + `" data-cui-lang="` + lang + `" data-cui-skip-label="` + label + `"></template>`
					fmt.Fprint(w, `<template data-cui-fill="l:site">`+carrier+body+`</template><template data-cui-fill="l:site~header">Header</template>`)
					return
				}
				fmt.Fprint(w, `<!doctype html><html lang="`+lang+`"><head><title>Metadata</title><meta name="global" content="keep">`+head+`<script type="application/json" id="gofastr-routes">[{"path":"/en","layouts":["l:site"]},{"path":"/es","layouts":["l:site"]}]</script></head><body><a data-skip-link href="#main-content">`+label+`</a><div data-cui-layout="site" data-cui-layout-key="l:site" data-cui-lang="`+lang+`"><header data-cui-area="l:site~header">Header</header><main id="main-content" role="main" data-cui-layout-slot="l:site">`+body+`</main></div><script src="/__gofastr/runtime.js"></script></body></html>`)
			})
			srv := httptest.NewServer(mux)
			defer srv.Close()
			ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
			chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/en"), chromedp.Evaluate[chromedp.Void](`window.stamp='kept'`), chromedp.Click(`#next`),
				chromedp.WaitVisible(`#screen-es`), chromedp.Poll[chromedp.Void](`document.documentElement.lang==='es' && document.querySelector('meta[name="description"]').content==='es' && document.querySelector('link[hreflang="en"]').getAttribute('href')==='/en' && document.querySelector('[data-skip-link]').textContent==='Saltar contenido' && window.stamp==='kept' && !window.pageHeadPoison`),
				chromedp.Click(`#next`), chromedp.WaitVisible(`#screen-en`), chromedp.Poll[chromedp.Void](`document.documentElement.lang==='en' && document.querySelector('meta[name="description"]').content==='en' && document.querySelector('link[hreflang="es"]') && document.querySelector('meta[name="global"]').content==='keep'`),
			)
		})
	}
}

// parseDoc drops the head's inline sheets before the parse (no style-src report against the live policy).
func TestParseDocSkipsHeadScriptText(t *testing.T) {
	chromedptest.Parallel(t)
	base, _, _, _ := startStaticModeServer(t, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	type parsed struct {
		CSRF       bool   `json:"csrf"`
		PageMeta   bool   `json:"pageMeta"`
		HeadStyles int    `json:"headStyles"`
		BodyStyles int    `json:"bodyStyles"`
		Script     string `json:"script"`
	}
	docs := map[string]string{
		"style literal": `var x = "<style>";`,
		"body literal":  `if (a <body.length) {}`,
		"close literal": `var y = "</style>";`,
	}
	for name, script := range docs {
		t.Run(name, func(t *testing.T) {
			doc := `<!doctype html><html><head><title>T <style> x</title><script>` + script + `</script>` +
				`<meta name="csrf-token" content="new"><meta data-cui-page-meta name="description" content="d">` +
				`<style>.a{color:red}</style><!-- <style> --></head><body><style>.b{}</style><p>x</p></body></html>`
			var got parsed
			chromedptest.MustDo(t, ctx, chromedp.Navigate(base+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedptest.EvalInto(`(() => { const d = window.__gofastr._parseDoc(`+"`"+doc+"`"+`); return {
					csrf: !!d.querySelector('meta[name="csrf-token"]'),
					pageMeta: !!d.querySelector('meta[data-cui-page-meta]'),
					headStyles: d.head.querySelectorAll('style').length,
					bodyStyles: d.body.querySelectorAll('style').length,
					script: d.head.querySelector('script') ? d.head.querySelector('script').textContent : '',
				}; })()`, &got))
			want := parsed{CSRF: true, PageMeta: true, HeadStyles: 0, BodyStyles: 1, Script: script}
			if got != want {
				t.Errorf("parsed head %+v, want %+v", got, want)
			}
		})
	}
}

// stateSite serves one route whose page declares a pane deep-link param,
// counting every request so tests can assert zero-fetch history moves.
func stateSite(t *testing.T) (*httptest.Server, *atomic.Int64) {
	t.Helper()

	var count atomic.Int64
	// The screen shows every tag value it was asked for, so a history
	// move that keeps the wrong content is visible.
	screen := func(r *http.Request) string {
		return `<h1 id="list-screen">List</h1>` +
			`<p id="tags">` + html.EscapeString(fmt.Sprintf("%q", r.URL.Query()["tag"])) + `</p>` +
			`<div id="host" data-hui-pane-deeplink="pane"></div>`
	}
	page := func(r *http.Request) string {
		return `<!doctype html><html><head><title>t</title>` +
			`<script type="application/json" id="gofastr-routes">` +
			`[{"path":"/list","layouts":["l:site"]}]</script>` +
			`</head><body><div data-cui-layout="site" data-cui-layout-key="l:site">` +
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:site">` + screen(r) +
			`</main></div><script src="/__gofastr/runtime.js"></script></body></html>`
	}
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	mux.HandleFunc("/list", func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", "List")
			w.Header().Set("X-Gofastr-Swap", "l:site")
			fmt.Fprint(w, screen(r))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, page(r))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, &count
}

// Back across a deep-link push (only a stateful param differs) must not refetch the screen, refetching is what.
func TestStatefulQueryBackForwardZeroFetch(t *testing.T) {
	chromedptest.Parallel(t)
	srv, count := stateSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var stampKept bool
	var afterBack, afterForward string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`list-screen`)), chromedp.Evaluate[chromedp.Void](`document.getElementById('list-screen').dataset.stamp = 'kept'`), chromedp.Evaluate[chromedp.Void](`__gofastr._pushURL('/list?pane=secondary:41')`), chromedp.Sleep(100*time.Millisecond), chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`location.search`, &afterBack), chromedp.Evaluate[chromedp.Void](`history.forward()`), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`location.search`, &afterForward), chromedptest.EvalInto(`document.getElementById('list-screen').dataset.stamp === 'kept'`, &stampKept))
	if afterBack != "" {
		t.Errorf("back did not strip the stateful param: %q", afterBack)
	}
	if afterForward != "?pane=secondary:41" {
		t.Errorf("forward did not restore the stateful param: %q", afterForward)
	}
	if !stampKept {
		t.Error("screen content was rebuilt on a stateful-only history move")
	}
	if got := count.Load(); got != 1 {
		t.Errorf("stateful back/forward fetched the screen (%d requests, want 1)", got)
	}
}

// A non-stateful query diff (?p=2, pagination pushed via push-state) IS
// screen identity: back must refetch (or cache-replay) as before.
func TestIdentityQueryBackRefetches(t *testing.T) {
	chromedptest.Parallel(t)
	srv, count := stateSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var stamp bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`list-screen`)), chromedp.Evaluate[chromedp.Void](`document.getElementById('list-screen').dataset.stamp = 'kept'`), chromedp.Evaluate[chromedp.Void](`__gofastr._pushURL('/list?p=2')`), chromedp.Sleep(100*time.Millisecond), chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.Sleep(400*time.Millisecond), chromedptest.EvalInto(`document.getElementById('list-screen').dataset.stamp === 'kept'`, &stamp))
	// The back over an identity param must reload the screen, from the LRU cache here (the boot entry for /list), so no.
	if stamp {
		t.Error("identity-query back did not re-render the screen")
	}
	if got := count.Load(); got != 1 {
		t.Errorf("identity back should replay the cached screen (%d requests, want 1)", got)
	}
}

// A repeated query key is screen identity value by value: Back from ?tag=a&tag=c to ?tag=a&tag=b compared only the.
func TestRepeatedQueryBackRefetches(t *testing.T) {
	chromedptest.Parallel(t)
	srv, _ := stateSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var tags string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/list?tag=a&tag=b"), chromedp.WaitVisible(chromedp.ID(`list-screen`)), chromedp.Evaluate[chromedp.Void](`__gofastr.navigate('/list?tag=a&tag=c')`), chromedp.WaitVisible(`//p[@id="tags"][text()='["a" "c"]']`), chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.Sleep(400*time.Millisecond), chromedptest.Into(&tags, chromedp.Text(chromedp.ID(`tags`))))
	if tags != `["a" "b"]` {
		t.Errorf("back to ?tag=a&tag=b shows tags %s, want [\"a\" \"b\"]", tags)
	}
}

// A key present with an empty value is not the key absent, in either direction: Back from ?tag= to the bare path,.
func TestEmptyQueryValueBackRefetches(t *testing.T) {
	chromedptest.Parallel(t)
	srv, _ := stateSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var afterBack, afterForward string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`list-screen`)), chromedp.Evaluate[chromedp.Void](`__gofastr.navigate('/list?tag=')`), chromedp.WaitVisible(`//p[@id="tags"][text()='[""]']`), chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.Sleep(400*time.Millisecond), chromedptest.Into(&afterBack, chromedp.Text(chromedp.ID(`tags`))), chromedp.Evaluate[chromedp.Void](`history.forward()`), chromedp.Sleep(400*time.Millisecond), chromedptest.Into(&afterForward, chromedp.Text(chromedp.ID(`tags`))))
	if afterBack != "[]" {
		t.Errorf("back to the bare path shows tags %s, want []", afterBack)
	}
	if afterForward != `[""]` {
		t.Errorf("forward to ?tag= shows tags %s, want [\"\"]", afterForward)
	}
}

// A programmatic navigation (__gofastr.navigate: an RPC form's data-cui-rpc-navigate, a widget, app code) has no.
func TestProgrammaticNavigationLeavesFocusRingToBrowser(t *testing.T) {
	chromedptest.Parallel(t)
	for _, plain := range []bool{true, false} {
		name := "outlet"
		if plain {
			name = "plain"
		}
		t.Run(name, func(t *testing.T) { programmaticNavFocusRing(t, plain) })
	}
}

// programmaticNavFocusRing checks a script navigation started by a mouse click leaves #main without the focus ring.
func programmaticNavFocusRing(t *testing.T, plain bool) {
	r := newDoubleClickRig(t, false, plain)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "mouse leg",
		chromedp.Navigate(r.srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`goA`)),
		chromedp.Evaluate[chromedp.Void](`(() => {
  const b = document.createElement('button');
  b.id = 'prog'; b.type = 'button'; b.textContent = 'go';
  let n = 0;
  b.addEventListener('click', () => window.__gofastr.navigate(++n === 1 ? '/a' : '/b'));
  document.body.prepend(b);
})()`),
		// A real CDP mouse click.
		chromedp.Click(chromedp.ID(`prog`)),
	)
	if !pollTrue(ctx, `document.querySelector('#main').textContent.indexOf('MAIN-A') >= 0`) {
		t.Fatal("the programmatic navigation's swap never applied")
	}
	id, ring, err := swapFocusState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if id != "main" {
		t.Fatalf("after the navigation the active element is %q, want #main", id)
	}
	if ring {
		t.Error("a mouse-started programmatic navigation painted the focus ring on the swapped region")
	}
	chromedptest.MustDof(t, ctx, "keyboard leg",
		chromedp.Focus(chromedp.ID(`prog`)),
		chromedptest.PressEnter(),
	)
	if !pollTrue(ctx, `document.querySelector('#main').textContent.indexOf('MAIN-B') >= 0`) {
		t.Fatal("the keyboard-started navigation's swap never applied")
	}
	if id, ring, err = swapFocusState(ctx); err != nil {
		t.Fatal(err)
	}
	if id != "main" || !ring {
		t.Errorf("a keyboard-started programmatic navigation: focus %q, ring %v; want #main with the ring", id, ring)
	}
}

// fetch follows a 3xx itself, so a runtime request whose answer was a redirect resolves with a 200 for some other.

// raSite serves the full runtime, every demand module, the page at "/", a sign-in page at /login (the target an.
type raSite struct {
	srv  *httptest.Server
	mu   sync.Mutex
	hits map[string]int
}

func (s *raSite) count(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits[path]
}

// waitHits blocks until path has been requested at least n times.
func (s *raSite) waitHits(t *testing.T, path string, n int) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for s.count(path) < n {
		if time.Now().After(deadline) {
			t.Fatalf("%s requested %d times, want at least %d", path, s.count(path), n)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

const raRoutes = `<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/login"}]</script>`

// raDoc is a whole document on the full runtime. head lands before the
// runtime script, so a test can set globals the runtime reads at boot.
func raDoc(title, head, main string) string {
	return `<!doctype html><html><head><title>` + title + `</title>` + raRoutes + head +
		`</head><body><main role="main" tabindex="-1">` + main + `</main>` + toastStackHTML() +
		`<span id="ready">ready</span><script src="/__gofastr/runtime.js"></script></body></html>`
}

func raSeeOther(to string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, to, http.StatusSeeOther)
	}
}

func raJSON(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body)
	}
}

func raHTML(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, body)
	}
}

// embedTokenGiven opens the page at base, waits for the embed in its
// #fr frame to boot, and posts the frame its token.
func embedTokenGiven(base string) chromedp.Action[chromedp.Void] {
	return chromedp.Steps(
		chromedp.Navigate(base+"/"),
		chromedp.Poll[chromedp.Void](`(() => { const d = document.getElementById('fr').contentDocument; return !!d && !!d.getElementById('gofastr-embed-root') && !!d.defaultView.__gofastr; })()`,
			chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('fr').contentWindow.postMessage({ proto: 'gofastr-embed/1', type: 'token', token: 'nonce' }, '*')`),
	)
}

func newRASite(t *testing.T, js, page string, routes map[string]http.HandlerFunc) *raSite {
	t.Helper()
	s := &raSite{hits: map[string]int{}}
	counted := func(path string, h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			s.mu.Lock()
			s.hits[path]++
			s.mu.Unlock()
			h(w, r)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		writeJS(w, js)
	})
	handleRuntimeModules(t, mux)
	if _, ok := routes["/login"]; !ok {
		mux.HandleFunc("/login", counted("/login", raHTML(raDoc("Sign in", "", `<h1 id="login">Sign in</h1>`))))
	}
	for path, h := range routes {
		mux.HandleFunc(path, counted(path, h))
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		raHTML(page)(w, r)
	})
	s.srv = httptest.NewServer(mux)
	t.Cleanup(s.srv.Close)
	return s
}

func raFullJS(t *testing.T) string {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	return js
}

func raAwait(expr string, out any) chromedp.Action[chromedp.Void] {
	return chromedptest.EvalInto(expr, out, chromedp.EvalAwaitPromise)
}

// raCapture records toasts and the page's identity: __marker survives a
// client-side navigation and dies with a document load.
const raCapture = `window.__marker = 'kept';
window.__toasts = [];
window.__gofastr._toastOrFallback = (o) => { window.__toasts.push(o); };`

func raOpen(t *testing.T, s *raSite) (ctx context.Context) {
	t.Helper()
	ctx = chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "open", chromedp.Navigate(s.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Poll[chromedp.Void](`!!(window.__gofastr && window.__gofastr.loadModule)`), chromedp.Evaluate[chromedp.Void](raCapture))
	return ctx
}

type raState struct {
	Path    string   `json:"path"`
	Marker  string   `json:"marker"`
	Toasts  []string `json:"toasts"`
	Login   bool     `json:"login"`
	Results []bool   `json:"results"`
	Note    string   `json:"note"`
	Signal  string   `json:"signal"`
	Events  []string `json:"events"`
}

const raStateExpr = `JSON.stringify({
	path: location.pathname,
	marker: String(window.__marker),
	toasts: (window.__toasts || []).map((o) => String(o && o.title)),
	login: !!document.getElementById('login'),
	results: window.__results || [],
	note: document.getElementById('note') ? document.getElementById('note').value : '',
	signal: JSON.stringify(window.__gofastr._signals && window.__gofastr._signals.out ? window.__gofastr._signals.out.value : null) || '',
	events: window.__ev || [],
})`

func raRead(t *testing.T, ctx context.Context) raState {
	t.Helper()
	var raw string
	chromedptest.MustDof(t, ctx, "read state", chromedptest.EvalInto(raStateExpr, &raw))
	var st raState
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		t.Fatalf("state %q: %v", raw, err)
	}
	return st
}

// An RPC form whose session expired: the action endpoint redirects to the sign-in page.
func TestRedirectedRPCFormKeepsInput(t *testing.T) {
	chromedptest.Parallel(t)
	page := raDoc("Home", "", `<form id="f" data-cui-rpc="/api/save" data-cui-rpc-reset data-cui-rpc-success-toast="Saved">`+
		`<input id="note" name="note"><button id="go" type="submit">Save</button></form>`)
	s := newRASite(t, raFullJS(t), page, map[string]http.HandlerFunc{"/api/save": raSeeOther("/login")})
	ctx := raOpen(t, s)
	chromedptest.MustDof(t, ctx, "submit", chromedp.Evaluate[chromedp.Void](`window.__results = [];
document.addEventListener('gofastr:formresult', (e) => window.__results.push(e.detail.ok));
document.getElementById('note').value = 'half a novel';
document.getElementById('go').click();`), chromedp.Poll[chromedp.Void](`window.__results.length > 0`, chromedp.WithPollingTimeout(15*time.Second)), chromedp.Sleep(500*time.Millisecond))
	st := raRead(t, ctx)
	if s.count("/login") != 1 {
		t.Errorf("/login requested %d times, want 1 (the followed redirect)", s.count("/login"))
	}
	if len(st.Results) != 1 || st.Results[0] {
		t.Errorf("gofastr:formresult = %v, want [false]: a redirected answer is not a committed save", st.Results)
	}
	if st.Note != "half a novel" {
		t.Errorf("the reader's input = %q after a redirected save, want it kept", st.Note)
	}
	for _, title := range st.Toasts {
		if title == "Saved" {
			t.Errorf("toasts = %q: the success toast fired for a redirected save", st.Toasts)
		}
	}
	if len(st.Toasts) == 0 {
		t.Error("no toast: a redirected save must tell the reader it did not complete")
	}
	if st.Path != "/" || st.Marker != "kept" {
		t.Errorf("path %q marker %q: the form must stay on its page", st.Path, st.Marker)
	}
}

// An RPC button (no form) whose endpoint redirects: the action failed, so no success toast and the response signal.
func TestRedirectedRPCButtonHandsOffToNavigator(t *testing.T) {
	chromedptest.Parallel(t)
	page := raDoc("Home", "", `<button id="b" type="button" data-cui-rpc="/api/act" data-cui-rpc-signal="out" data-cui-rpc-success-toast="Done">Act</button>`)
	s := newRASite(t, raFullJS(t), page, map[string]http.HandlerFunc{"/api/act": raSeeOther("/login")})
	ctx := raOpen(t, s)
	err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('b').click()`),
		chromedp.Poll[chromedp.Void](`location.pathname === '/login' && !!document.getElementById('login')`,
			chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(300*time.Millisecond),
	)
	st := raRead(t, ctx)
	if err != nil {
		t.Fatalf("the reader never reached /login through the navigator: %v (state %+v)", err, st)
	}
	if st.Marker != "kept" {
		t.Errorf("marker %q: the hand-off loaded a document instead of navigating client-side", st.Marker)
	}
	for _, title := range st.Toasts {
		if title == "Done" {
			t.Errorf("toasts = %q: the success toast fired for a redirected action", st.Toasts)
		}
	}
	if strings.Contains(st.Signal, "Sign in") {
		t.Errorf("signal out = %s: the redirect target's body became the action's answer", st.Signal)
	}
}

// An optimistic action (action.js, behind OptimisticAction/ToggleAction) whose endpoint redirects rolls back, never.
func TestRedirectedOptimisticActionRollsBack(t *testing.T) {
	chromedptest.Parallel(t)
	page := raDoc("Home", "", `<button id="t" type="button"><span id="idle">Follow</span><span id="done" hidden>Following</span></button>`)
	s := newRASite(t, raFullJS(t), page, map[string]http.HandlerFunc{"/api/toggle": raSeeOther("/login")})
	ctx := raOpen(t, s)
	chromedptest.MustDof(t, ctx, "click", raAwait(`window.__gofastr.loadModule('action').then(() => {
	const b = document.getElementById('t');
	window.__ev = [];
	for (const n of ['action:committed', 'action:rolled-back']) b.addEventListener(n, () => window.__ev.push(n));
	window.__gofastr.action.bind(b, { endpoint: '/api/toggle', idle: document.getElementById('idle'), done: document.getElementById('done') });
	b.click();
	return true;
})`, nil), chromedp.Poll[chromedp.Void](`window.__ev.length > 0`, chromedp.WithPollingTimeout(10*time.Second)))
	st := raRead(t, ctx)
	if len(st.Events) != 1 || st.Events[0] != "action:rolled-back" {
		t.Fatalf("events = %v, want [action:rolled-back]: a redirected answer is not a commit", st.Events)
	}
	if err := chromedp.Do(ctx, chromedp.Poll[chromedp.Void](`location.pathname === '/login' && !!document.getElementById('login')`,
		chromedp.WithPollingTimeout(10*time.Second))); err != nil {
		t.Fatalf("the reader was not handed to /login: %v (state %+v)", err, raRead(t, ctx))
	}
	if st := raRead(t, ctx); st.Marker != "kept" {
		t.Errorf("marker %q: the hand-off loaded a document instead of navigating client-side", st.Marker)
	}
}

// A data-cui-poll region whose source redirects keeps its content: the
// redirect target's body is never swapped in.
func TestRedirectedPollSwapsNothing(t *testing.T) {
	chromedptest.Parallel(t)
	page := raDoc("Home", "", `<div id="region" data-cui-poll="5s" data-cui-poll-src="/fresh">stale</div>`)
	s := newRASite(t, raFullJS(t), page, map[string]http.HandlerFunc{
		"/fresh":     raSeeOther("/elsewhere"),
		"/elsewhere": raHTML(`<span>REDIRECTED</span>`),
	})
	ctx := raOpen(t, s)
	s.waitHits(t, "/elsewhere", 1)
	time.Sleep(500 * time.Millisecond)
	if got := readText(t, ctx, `#region`); got != "stale" {
		t.Errorf("polled region = %q after a redirected poll, want it untouched", got)
	}
}

// raWidget is a catalog entry for one SSR-inlined widget bound to the
// count signal.
func raWidgetCatalog(pollMs int) string {
	poll := ""
	if pollMs > 0 {
		poll = fmt.Sprintf(`,"pollMs":%d`, pollMs)
	}
	return `[{"hidden":false,"cfg":{"name":"ticker","position":"bottom-right","stylePath":"/w/ticker.css",` +
		`"chromePath":"/w/ticker","statePath":"/w/state"` + poll + `}}]`
}

const raWidgetMarkup = `<div class="cui-widget cui-pos-bottom-right" data-cui-widget="ticker" role="status"><span id="count" data-cui-signal="count">0</span></div>`

const raCountExpr = `String(window.__gofastr._signals && window.__gofastr._signals.count ? window.__gofastr._signals.count.value : '')`

// A widget's mount hydration whose state endpoint redirects sets no
// signal from the redirect target's JSON.
func TestRedirectedWidgetStateSetsNothing(t *testing.T) {
	chromedptest.Parallel(t)
	page := raDoc("Home", "", raWidgetMarkup)
	s := newRASite(t, raFullJS(t), page, map[string]http.HandlerFunc{
		"/__gofastr/widgets": raJSON(raWidgetCatalog(0)),
		"/w/state":           raSeeOther("/w/other"),
		"/w/other":           raJSON(`{"count":99}`),
	})
	ctx := raOpen(t, s)
	s.waitHits(t, "/w/other", 1)
	time.Sleep(500 * time.Millisecond)
	var count string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(raCountExpr, &count))
	if count == "99" {
		t.Errorf("count signal = %s: mount hydration took the redirect target's state", count)
	}
}

// A widget poll (Builder.Poll) whose state endpoint starts redirecting
// keeps the last real state: the redirect target's JSON never overwrites.
func TestRedirectedWidgetPollSetsNothing(t *testing.T) {
	chromedptest.Parallel(t)
	page := raDoc("Home", "", raWidgetMarkup)
	var mu sync.Mutex
	first := true
	s := newRASite(t, raFullJS(t), page, map[string]http.HandlerFunc{
		"/__gofastr/widgets": raJSON(raWidgetCatalog(1000)),
		"/w/state": func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			real := first
			first = false
			mu.Unlock()
			if real {
				raJSON(`{"count":1}`)(w, r)
				return
			}
			raSeeOther("/w/other")(w, r)
		},
		"/w/other": raJSON(`{"count":99}`),
	})
	ctx := raOpen(t, s)
	s.waitHits(t, "/w/other", 2)
	time.Sleep(300 * time.Millisecond)
	var count string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(raCountExpr, &count))
	if count != "1" {
		t.Errorf("count signal = %q after redirected polls, want the last real state 1", count)
	}
}

// A widget whose chrome endpoint redirects does not open with the redirect target's markup; the open fails the way a.
func TestRedirectedWidgetChromeMountsNothing(t *testing.T) {
	chromedptest.Parallel(t)
	page := raDoc("Home", "", `<button id="open" type="button" data-cui-open="panel">Open</button>`)
	s := newRASite(t, raFullJS(t), page, map[string]http.HandlerFunc{
		"/__gofastr/widgets": raJSON(`[{"hidden":true,"cfg":{"name":"panel","position":"center","stylePath":"/w/panel.css","chromePath":"/w/chrome"}}]`),
		"/w/chrome":          raSeeOther("/w/chrome2"),
		"/w/chrome2":         raHTML(`<div class="cui-widget cui-pos-center" data-cui-widget="panel" role="dialog"><p id="stolen">STOLEN</p></div>`),
	})
	ctx := raOpen(t, s)
	chromedptest.MustDo(t, ctx, chromedp.Poll[chromedp.Void](`!!window.__gofastr._widgetCatalog && !!window.__gofastr._widgetCatalog.panel`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`document.getElementById('open').click()`))
	s.waitHits(t, "/w/chrome2", 1)
	time.Sleep(500 * time.Millisecond)
	var stolen bool
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`!!document.getElementById('stolen')`, &stolen))
	if stolen {
		t.Error("the widget opened with the redirect target's chrome")
	}
	if st := raRead(t, ctx); len(st.Toasts) == 0 {
		t.Error("no toast: a redirected chrome fetch is a failed open and says so")
	}
}

// raDiscoveryRoutes answers the catalog request with a redirect to a catalog naming one auto-mounting widget per.
func raDiscoveryRoutes(catalogPath string) map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{
		catalogPath: func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/w/catalog?page="+r.URL.Query().Get("page"), http.StatusSeeOther)
		},
		"/w/catalog": func(w http.ResponseWriter, r *http.Request) {
			name := "boot"
			if r.URL.Query().Get("page") == "/next" {
				name = "nav"
			}
			raJSON(`[{"hidden":false,"cfg":{"name":"intruder-`+name+`","position":"bottom-right",`+
				`"stylePath":"/w/intruder.css","chromePath":"/w/intruder-`+name+`"}}]`)(w, r)
		},
		"/w/intruder-boot": raHTML(`<div class="cui-widget" data-cui-widget="intruder-boot" role="status">X</div>`),
		"/w/intruder-nav":  raHTML(`<div class="cui-widget" data-cui-widget="intruder-nav" role="status">X</div>`),
	}
}

// Widget discovery (widgets-boot) at boot and on gofastr:navigate: a
// redirected catalog mounts none of the widgets the redirect target lists.
func TestRedirectedWidgetDiscoveryMountsNothing(t *testing.T) {
	chromedptest.Parallel(t)
	s := newRASite(t, raFullJS(t), raDoc("Home", "", ""), raDiscoveryRoutes("/__gofastr/widgets"))
	ctx := raOpen(t, s)
	s.waitHits(t, "/w/catalog", 1)
	time.Sleep(700 * time.Millisecond)
	if n := s.count("/w/intruder-boot"); n != 0 {
		t.Errorf("boot discovery mounted the redirect target's widget (%d chrome fetches)", n)
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](
		`window.dispatchEvent(new CustomEvent('gofastr:navigate', { detail: { path: '/next' } }))`))
	s.waitHits(t, "/w/catalog", 2)
	time.Sleep(700 * time.Millisecond)
	if n := s.count("/w/intruder-nav"); n != 0 {
		t.Errorf("navigate re-discovery mounted the redirect target's widget (%d chrome fetches)", n)
	}
}

// The static composition's discovery (widgets-boot-static) reads the
// dumped catalog; a redirected one mounts nothing either.
func TestRedirectedStaticWidgetDiscoveryMountsNothing(t *testing.T) {
	chromedptest.Parallel(t)
	js, err := StaticJS()
	if err != nil {
		t.Fatal(err)
	}
	page := strings.Replace(raDoc("Home", "", ""), "<html>", "<html data-cui-static>", 1)
	s := newRASite(t, js, page, raDiscoveryRoutes("/__gofastr/widgets.json"))
	raOpen(t, s)
	s.waitHits(t, "/w/catalog", 1)
	time.Sleep(700 * time.Millisecond)
	if n := s.count("/w/intruder-boot"); n != 0 {
		t.Errorf("static discovery mounted the redirect target's widget (%d chrome fetches)", n)
	}
}

// Kernel fetchPage: a redirected partial is not injected and not returned.
func TestRedirectedFetchPageInjectsNothing(t *testing.T) {
	chromedptest.Parallel(t)
	s := newRASite(t, raFullJS(t), raDoc("Home", "", `<div id="slot">original</div>`), map[string]http.HandlerFunc{
		"/frag": raSeeOther("/login"),
	})
	ctx := raOpen(t, s)
	var got string
	chromedptest.MustDo(t, ctx, raAwait(`window.__gofastr.fetchPage('/frag', '#slot')`, &got))
	if got != "" {
		t.Errorf("fetchPage returned %d bytes of the redirect target, want ''", len(got))
	}
	if slot := readText(t, ctx, `#slot`); slot != "original" {
		t.Errorf("#slot = %q, want it untouched", slot)
	}
}

// Kernel server actions: a redirected /__gofastr/action answer is a
// failed action (null), never the redirect target's JSON.
func TestRedirectedServerActionIsNull(t *testing.T) {
	chromedptest.Parallel(t)
	s := newRASite(t, raFullJS(t), raDoc("Home", "", ""), map[string]http.HandlerFunc{
		"/__gofastr/action": raSeeOther("/w/action2"),
		"/w/action2":        raJSON(`{"ok":true,"data":"STOLEN"}`),
	})
	ctx := raOpen(t, s)
	var got string
	chromedptest.MustDo(t, ctx, raAwait(`window.__gofastr._serverActionFor('c1', 'save', {}).then((r) => JSON.stringify(r))`, &got))
	if got != "null" {
		t.Errorf("server action result = %s, want null for a redirected answer", got)
	}
}

// A deferred part whose request redirects applies nothing to its region and is not cached: the redirect target here.
func TestRedirectedPartAppliesNothing(t *testing.T) {
	chromedptest.Parallel(t)
	s := newPartsSite(t, 10000)
	s.setPartResp("/a|aside", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/c", http.StatusSeeOther)
	})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "navigate", chromedp.Navigate(s.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goA`)))
	jsClick(t, ctx, `#goA`)
	waitContains(t, ctx, `#main`, "A-PRIMARY")
	waitContains(t, ctx, `#rail`, "PART-A-RAIL")
	deadline := time.Now().Add(10 * time.Second)
	for s.count("part", "/c|aside") < 1 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	if got := readText(t, ctx, `#aside`); strings.Contains(got, "PART-C-ASIDE") {
		t.Fatalf("aside = %q: the redirected part applied the target's fill", got)
	}
	jsClick(t, ctx, `#goB`)
	waitContains(t, ctx, `#main`, "B-PRIMARY")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`history.back()`))
	waitContains(t, ctx, `#main`, "A-PRIMARY")
	time.Sleep(300 * time.Millisecond)
	if got := readText(t, ctx, `#aside`); strings.Contains(got, "PART-C-ASIDE") {
		t.Errorf("aside on return = %q: the redirected part was cached under /a", got)
	}
	if n := s.count("part", "/a|aside"); n != 2 {
		t.Errorf("aside part requests = %d, want 2 (a redirected part is not cached)", n)
	}
}

// The SSE module's session re-mint (POST /__gofastr/session, the bus's bootstrap of a fresh stream id) ignores a.
func TestRedirectedSessionRemintIgnored(t *testing.T) {
	chromedptest.Parallel(t)
	mux := map[string]http.HandlerFunc{
		"/__gofastr/sse": func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "unknown session", http.StatusUnauthorized)
		},
		"/__gofastr/session": raSeeOther("/w/session2"),
		"/w/session2":        raJSON(`{"sessionId":"sess-STOLEN"}`),
	}
	page := `<!doctype html><html><head><meta name="gofastr-sse" content="/__gofastr/sse?session=sess-DEAD"></head>` +
		`<body><div data-island="recover" data-cui-push></div><span id="ready">ready</span><script src="/__gofastr/runtime.js"></script></body></html>`
	s := newRASite(t, raFullJS(t), page, mux)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(s.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)))
	s.waitHits(t, "/w/session2", 1)
	time.Sleep(500 * time.Millisecond)
	var meta string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.querySelector('meta[name="gofastr-sse"]').getAttribute('content')`, &meta))
	if strings.Contains(meta, "STOLEN") {
		t.Errorf("stream meta = %q: the re-mint took the redirect target's session id", meta)
	}
}

// The desktop bridge's call rejects a redirected answer instead of
// resolving with the redirect target's result.
func TestRedirectedDesktopCallRejects(t *testing.T) {
	chromedptest.Parallel(t)
	page := raDoc("Home", `<script>window.__gofastr_desktop = {};</script>`, "")
	s := newRASite(t, raFullJS(t), page, map[string]http.HandlerFunc{
		"/__gofastr/desktop/call/clip/read": raSeeOther("/w/desk2"),
		"/w/desk2":                          raJSON(`{"ok":true,"result":"STOLEN"}`),
	})
	ctx := raOpen(t, s)
	var got string
	chromedptest.MustDo(t, ctx, raAwait(`window.__gofastr.loadModule('desktop')
	.then(() => window.__gofastr.desktop.call('clip', 'read', {}))
	.then((v) => 'resolved:' + JSON.stringify(v), (e) => 'rejected:' + e.code)`, &got))
	if !strings.HasPrefix(got, "rejected:") {
		t.Errorf("desktop call = %s, want a rejection for a redirected answer", got)
	}
}

// The embed frame's handshake: a redirected exchange grants nothing and a
// redirected content request injects nothing; both fail the panel.
func TestRedirectedEmbedHandshakeFails(t *testing.T) {
	chromedptest.Parallel(t)
	embedJS, err := EmbedJS()
	if err != nil {
		t.Fatal(err)
	}
	run := func(t *testing.T, routes map[string]http.HandlerFunc) (*raSite, string) {
		routes["/e.js"] = func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/javascript")
			fmt.Fprint(w, embedJS)
		}
		routes["/frame"] = raHTML(`<!doctype html><html><head>` +
			`<meta name="gofastr-embed" content='{"surface":"s","exchange":"/x","content":"/c"}'></head>` +
			`<body><div id="gofastr-embed-root" data-cui-embed-state="loading"></div><script src="/e.js"></script></body></html>`)
		s := newRASite(t, raFullJS(t), `<!doctype html><html><body><iframe id="fr" src="/frame"></iframe></body></html>`, routes)
		ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
		var state string
		chromedptest.MustDo(t, ctx, embedTokenGiven(s.srv.URL), chromedp.Poll[chromedp.Void](`document.getElementById('fr').contentDocument.getElementById('gofastr-embed-root').getAttribute('data-cui-embed-state') !== 'loading'`,
			chromedp.WithPollingTimeout(20*time.Second)), chromedptest.EvalInto(`document.getElementById('fr').contentDocument.getElementById('gofastr-embed-root').getAttribute('data-cui-embed-state')`, &state))
		return s, state
	}
	t.Run("exchange", func(t *testing.T) {
		s, state := run(t, map[string]http.HandlerFunc{
			"/x":  raSeeOther("/x2"),
			"/x2": raJSON(`{"grant":"G-STOLEN","expires_in_ms":600000}`),
			"/c":  raHTML(`<p>CONTENT</p>`),
		})
		if state != "error" || s.count("/c") != 0 {
			t.Errorf("state %q with %d content requests: a redirected exchange must grant nothing", state, s.count("/c"))
		}
	})
	t.Run("content", func(t *testing.T) {
		_, state := run(t, map[string]http.HandlerFunc{
			"/x":  raJSON(`{}`),
			"/c":  raSeeOther("/c2"),
			"/c2": raHTML(`<p id="stolen">STOLEN</p>`),
		})
		if state != "error" {
			t.Errorf("state %q: a redirected content request must fail the panel, not inject the target", state)
		}
	})
}

// A post-mutation navigation (data-cui-rpc-navigate) calls loadPage(path, {bypassCache:true}).
func TestRedirectNavBypassesStaleCache(t *testing.T) {
	chromedptest.Parallel(t)

	var staleN atomic.Int32
	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	// /stale, content version bumps on every fetch. First visit
	// caches v1; the post-mutation redirect must show v2, not v1.
	mux.HandleFunc("/stale", func(w http.ResponseWriter, r *http.Request) {
		n := staleN.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		fmt.Fprintf(w, `<h1 id="v">v%d</h1><a id="home" href="/">home</a>`, n)
	})
	// /redir, server policy redirect: 200 + X-Gofastr-Location.
	mux.HandleFunc("/redir", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Gofastr-Location", "/stale")
		w.Header().Set("X-Gofastr-Partial", "true")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	})
	mux.HandleFunc("/mutate", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte("ok"))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeHTML(w, `<!doctype html><html><head><title>redirect-bypass</title>
  <script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/stale"},{"path":"/redir"}]</script>
</head><body>
  <main role="main" tabindex="-1">
    <a id="tostale" href="/stale">stale</a>
    <button id="mut" data-cui-rpc="/mutate" data-cui-rpc-method="POST"
            data-cui-rpc-navigate="/redir">mutate</button>
  </main>
  <span id="ready">ready</span>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var v string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Click(chromedp.ID(`tostale`)), chromedp.WaitVisible(chromedp.ID(`v`)), chromedp.Click(chromedp.ID(`home`)), chromedp.WaitVisible(chromedp.ID(`mut`)), chromedp.Click(chromedp.ID(`mut`)), chromedp.Sleep(700*time.Millisecond), chromedptest.Into(&v, chromedp.Text(chromedp.ID(`v`))))

	if v != "v2" {
		t.Fatalf("redirect target content = %q, want v2 — bypassCache was dropped across the X-Gofastr-Location redirect", v)
	}
}

// sheetWaitPage serves one page whose head and body carry the given markup, the runtime, and a fullbundle module.
func sheetWaitPage(t *testing.T, head, body string, module http.HandlerFunc) string {
	t.Helper()

	mux := http.NewServeMux()
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/runtime/fullbundle.js", module)
	mux.HandleFunc("/css/gone.css", http.NotFound)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeHTML(w, `<!doctype html><html><head><title>t</title>`+
			`<script>window.__gofastr_catalog={"gone":{stylePath:"/css/gone.css",version:"1"}};</script>`+
			head+`</head><body>`+body+`<script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

// A fullbundle module that loads but leaves its marker behind.
func stubFullbundle(w http.ResponseWriter, _ *http.Request) {
	writeJS(w, `(window.__gofastr.loadedModules ||= {}).fullbundle = true;`)
}

// waitMs runs a navigation's sheet wait for markup that renders the named component and reports how long it took, or.
const waitMs = `(async () => {
	const t0 = performance.now();
	const r = await Promise.race([
		window.__gofastr._cssReady('<div data-cui-comp="gone"></div>').then(() => performance.now() - t0),
		new Promise((r) => setTimeout(() => r(-1), 6000)),
	]);
	return r;
})()`

func evalWait(t *testing.T, url, before string) float64 {
	t.Helper()
	ctx := chromedptest.Context(t, chromedptest.Timeout(30*time.Second), chromedptest.Reusable())
	var ms float64
	chromedptest.MustDof(t, ctx, "chromedp (a frozen page times out here)", chromedp.Navigate(url+"/"), chromedp.Poll[chromedp.Void](`!!(window.__gofastr && window.__gofastr._cssReady)`), chromedp.Evaluate[chromedp.Void](before, chromedp.EvalAwaitPromise), chromedptest.EvalInto(waitMs, &ms, chromedp.EvalAwaitPromise))
	return ms
}

// TestBundleMarkerCannotLoop: a bundle marker the fullbundle module does not spend (one in page content, or a module.
func TestBundleMarkerCannotLoop(t *testing.T) {
	chromedptest.Parallel(t)
	for _, c := range []struct{ name, head, body string }{
		{"body", "", `<div data-cui-bundle-href="/x.css"></div>`},
		{"head", `<meta data-cui-bundle-href="/x.css">`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			url := sheetWaitPage(t, c.head, c.body, stubFullbundle)
			if ms := evalWait(t, url, `true`); ms < 0 {
				t.Fatal("the sheet wait never settled")
			}
		})
	}
}

// TestStalledBundleModuleIsBounded: a fullbundle module whose fetch never answers costs a navigation the sheet.
func TestStalledBundleModuleIsBounded(t *testing.T) {
	chromedptest.Parallel(t)
	url := sheetWaitPage(t, `<meta data-cui-bundle-href="/x.css">`, "", func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})
	if ms := evalWait(t, url, `true`); ms < 0 {
		t.Fatal("the sheet wait hung on a module fetch that never answered")
	}
}

// TestSPAMerge_GlobalSurvivesNavPageScopedReseeds proves the SPA-nav merge rule: navigating from / to /b must NOT.
func TestSPAMerge_GlobalSurvivesNavPageScopedReseeds(t *testing.T) {
	chromedptest.Parallel(t)

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	// /b, partial (SPA) returns just the content + the scope-split seed
	// island. Global g.count seeded 0; page-scoped b.local seeded "B".
	mux.HandleFunc("/b", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		fmt.Fprint(w, `<script type="application/json" id="gofastr-signals-partial">{"p":{"b.local":"B"},"g":{"g.count":0}}</script>`+
			`<h1 id="pageB">Page B</h1>`+
			`<span id="bcount" data-cui-signal="g.count">0</span>`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeHTML(w, `<!doctype html><html><head>
  <script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/b"}]</script>
  <script type="application/json" id="gofastr-signals">{"g.count":0,"a.local":"A"}</script>
</head><body>
  <main role="main" tabindex="-1">
    <span id="count" data-cui-signal="g.count">0</span>
    <button id="inc" data-cui-signal-inc="g.count">+</button>
    <a id="tob" href="/b">to B</a>
  </main>
  <span id="ready">ready</span>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var countAfterInc, gAfterNav, bLocal string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Click(chromedp.ID(`inc`)), chromedp.Click(chromedp.ID(`inc`)), chromedptest.Into(&countAfterInc, chromedp.Text(chromedp.ID(`count`))), chromedp.Click(chromedp.ID(`tob`)), chromedp.WaitVisible(chromedp.ID(`pageB`)), chromedptest.EvalInto(`String(window.__gofastr.getSignal('g.count'))`, &gAfterNav), chromedptest.EvalInto(`String(window.__gofastr.getSignal('b.local'))`, &bLocal))

	if countAfterInc != "2" {
		t.Fatalf("pre-nav global = %q, want 2", countAfterInc)
	}
	if gAfterNav != "2" {
		t.Errorf("global clobbered by SPA-nav seed: g.count = %q, want preserved 2", gAfterNav)
	}
	if bLocal != "B" {
		t.Errorf("destination page-scoped slice not seeded: b.local = %q, want B", bLocal)
	}
}

// A soft navigation keeps the document, so the runtime's own words must follow the destination's reader: a partial.
const stringsNavRoutes = `<script type="application/json" id="gofastr-routes">[` +
	`{"path":"/s/en","layouts":["l:site"]},{"path":"/s/es","layouts":["l:site"]},` +
	`{"path":"/e/en","layouts":["l:site"]},{"path":"/e/es","layouts":["l:site"]},` +
	`{"path":"/k/en","layouts":["l:k-en"]},{"path":"/k/es","layouts":["l:k-es"]},` +
	`{"path":"/k/en2","layouts":["l:k-es"]},` +
	`{"path":"/f/en","layouts":["l:f-en"]},{"path":"/f/es","layouts":["l:f-es"]},` +
	`{"path":"/f/en2","layouts":["l:f-es"]},` +
	`{"path":"/g/en","layouts":["l:g-en"]},{"path":"/g/es","layouts":["l:g-es"]},` +
	`{"path":"/g/en2","layouts":["l:g-es"]},` +
	`{"path":"/h/en","layouts":["l:h-en"]},{"path":"/h/es","layouts":["l:h-es"]},` +
	`{"path":"/h/en2","layouts":["l:h-es"]}` +
	`]</script>`

const stringsES = `{"runtime.load_failed":"No se pudo cargar {{path}}",` +
	`"runtime.request_failed_status":"Error en la solicitud ({{status}})"}`

// rpcErrProbe is what a text-mode signal shows for a failed RPC
// (setSignal with dispatchRPC's {ok:false} object).
const rpcErrProbe = `(() => { const n = document.createElement('span');` +
	` n.setAttribute('data-cui-signal', 'rpcerr'); document.body.appendChild(n);` +
	` __gofastr.setSignal('rpcerr', {ok: false, status: 500, text: 'boom'});` +
	` const t = n.textContent; n.remove(); return t; })()`

func stringsNavPage(lang, key, strs, id, next string) string {
	outlet := ""
	if id[0] == 'e' || id[0] == 'f' || id[0] == 'g' {
		outlet = `<div data-cui-outlet="l:site#aside" id="aside">aside</div>`
	}
	block := ""
	if strs != "" {
		block = `<script type="application/json" id="gofastr-strings">` + strs + `</script>`
	}
	return `<!doctype html><html lang="` + lang + `"><head><title>` + id + `</title>` + stringsNavRoutes + block + `</head><body>` +
		`<div data-cui-layout="site" data-cui-layout-key="` + key + `" data-cui-lang="` + lang + `">` + outlet +
		`<main role="main" tabindex="-1" data-cui-layout-slot="` + key + `">` +
		stringsNavContent(id, next) +
		`</main></div><script src="/__gofastr/runtime.js"></script></body></html>`
}

func stringsNavContent(id, next string) string {
	return `<h1 id="` + id + `">` + id + `</h1><a id="go-` + id + `" href="` + next + `">next</a>`
}

func stringsNavPartial(lang, strs, id, next string) string {
	attr := ""
	if strs != "" {
		attr = ` data-cui-strings="` + html.EscapeString(strs) + `"`
	}
	return `<template data-cui-page-head="" data-cui-lang="` + lang + `"` + attr + `></template>` + stringsNavContent(id, next)
}

func TestNavSwapsRuntimeStrings(t *testing.T) {
	chromedptest.Parallel(t)
	srv := stringsNavServer(t)
	for _, base := range []string{"/s", "/k", "/e", "/f"} {
		stringsNavFlips(t, srv, base)
	}
	for _, base := range []string{"/g", "/h"} {
		stringsNavChain(t, srv, base)
	}
}

const stringsNavProbe = `__gofastr.say('runtime.load_failed', 'Could not load {{path}}', {path: '/x'})`

// stringsNavServer serves en and es pages under /s, /e, /k, /f, /g and
// /h, each base with its own layer keys.
func stringsNavServer(t *testing.T) *httptest.Server {
	t.Helper()

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	shell := func(key, lang, strs, id, next string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			if r.Header.Get("X-Gofastr-Navigate") == "1" {
				w.Header().Set("X-Gofastr-Partial", "true")
				w.Header().Set("X-Gofastr-Title", id)
				w.Header().Set("X-Gofastr-Swap", key)
				fmt.Fprint(w, stringsNavPartial(lang, strs, id, next))
				return
			}
			fmt.Fprint(w, stringsNavPage(lang, key, strs, id, next))
		}
	}
	mux.HandleFunc("/s/en", shell("l:site", "en", "", "s-en", "/s/es"))
	mux.HandleFunc("/s/es", shell("l:site", "es", stringsES, "s-es", "/s/en"))
	mux.HandleFunc("/e/en", shell("l:site", "en", "", "e-en", "/e/es"))
	mux.HandleFunc("/e/es", shell("l:site", "es", stringsES, "e-es", "/e/en"))
	mux.HandleFunc("/k/en", shell("l:k-en", "en", "", "k-en", "/k/es"))
	mux.HandleFunc("/k/es", shell("l:k-es", "es", stringsES, "k-es", "/k/en2"))
	mux.HandleFunc("/k/en2", shell("l:k-es", "en", "", "k-en", "/k/es"))
	mux.HandleFunc("/f/en", shell("l:f-en", "en", "", "f-en", "/f/es"))
	mux.HandleFunc("/f/es", shell("l:f-es", "es", stringsES, "f-es", "/f/en2"))
	mux.HandleFunc("/f/en2", shell("l:f-es", "en", "", "f-en", "/f/es"))
	mux.HandleFunc("/g/en", shell("l:g-en", "en", "", "g-en", "/g/es"))
	mux.HandleFunc("/g/es", shell("l:g-es", "es", stringsES, "g-es", "/g/en"))
	mux.HandleFunc("/g/en2", shell("l:g-es", "en", "", "g-en2", "/g/es"))
	mux.HandleFunc("/h/en", shell("l:h-en", "en", "", "h-en", "/h/es"))
	mux.HandleFunc("/h/es", shell("l:h-es", "es", stringsES, "h-es", "/h/en"))
	mux.HandleFunc("/h/en2", shell("l:h-es", "en", "", "h-en2", "/h/es"))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// stringsNavFlips follows links en → es → en, then Back, under base and
// checks the runtime strings follow each page's language.
func stringsNavFlips(t *testing.T, srv *httptest.Server, base string) {
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var en1, es, en2, esBack, errEN, errES string
	id := base[1:]
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+base+"/en"),
		chromedp.WaitVisible(chromedp.ID(`#`+id+`-en`)),
		chromedptest.EvalInto(stringsNavProbe, &en1),
		chromedptest.EvalInto(rpcErrProbe, &errEN),
		chromedp.Click(chromedp.ID(`#go-`+id+`-en`)),
		chromedp.WaitVisible(chromedp.ID(`#`+id+`-es`)),
		chromedptest.EvalInto(stringsNavProbe, &es),
		chromedptest.EvalInto(rpcErrProbe, &errES),
		chromedp.Click(chromedp.ID(`#go-`+id+`-es`)),
		chromedp.WaitVisible(chromedp.ID(`#`+id+`-en`)),
		chromedptest.EvalInto(stringsNavProbe, &en2),
		chromedp.NavigateBack(),
		chromedp.WaitVisible(chromedp.ID(`#`+id+`-es`)),
		chromedptest.EvalInto(stringsNavProbe, &esBack),
	); err != nil {
		t.Fatalf("%s: chromedp: %v", base, err)
	}
	if en1 != "Could not load /x" || es != "No se pudo cargar /x" || en2 != "Could not load /x" || esBack != es {
		t.Errorf("%s: say across en → es → en → back = %q / %q / %q / %q", base, en1, es, en2, esBack)
	}
	if errEN != "Request failed (500) \u2014 boom" || errES != "Error en la solicitud (500) \u2014 boom" {
		t.Errorf("%s: failed-RPC signal text en / es = %q / %q", base, errEN, errES)
	}
}

// stringsNavChain navigates en → es → en → en2 → es under base and checks
// the runtime strings follow each page's language.
func stringsNavChain(t *testing.T, srv *httptest.Server, base string) {
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	id := base[1:]
	step := func(path, want string, out *string) chromedp.Action[chromedp.Void] {
		return chromedp.Steps(
			chromedp.Evaluate[chromedp.Void](`__gofastr.navigate('`+base+path+`')`),
			chromedp.WaitVisible(chromedp.ID(`#`+id+want)),
			chromedptest.EvalInto(stringsNavProbe, out),
		)
	}
	var en1, es, enMid, en2, esAgain string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+base+"/en"),
		chromedp.WaitVisible(chromedp.ID(`#`+id+`-en`)),
		chromedptest.EvalInto(stringsNavProbe, &en1),
		step("/es", "-es", &es),
		step("/en", "-en", &enMid),
		step("/en2", "-en2", &en2),
		step("/es", "-es", &esAgain),
	); err != nil {
		t.Fatalf("%s: chromedp: %v", base, err)
	}
	if es != "No se pudo cargar /x" || en2 != "Could not load /x" || esAgain != es {
		t.Errorf("%s: say across en → es → en → en2 → es = %q / %q / %q / %q / %q", base, en1, es, enMid, en2, esAgain)
	}
}

// uihost percent-encodes a layer key holding non-ASCII in X-Gofastr-Swap, since fetch reads header bytes as Latin-1.
func TestSwapKeyDecodesNonASCII(t *testing.T) {
	chromedptest.Parallel(t)

	const key = "g:/p/café/:p"
	routes := `<script type="application/json" id="gofastr-routes">[` +
		`{"path":"/p/a","layouts":["l:site","` + key + `"]},` +
		`{"path":"/p/b","layouts":["l:site","` + key + `"]}]</script>`
	page := func(id string) string {
		return `<!doctype html><html><head><title>t</title>` + routes + `</head><body>` +
			`<div data-cui-layout="site" data-cui-layout-key="l:site">` +
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:site">` +
			`<div data-cui-layout="p" data-cui-layout-key="` + key + `">` +
			`<nav id="side"><a id="to-b" href="/p/b">B</a></nav>` +
			`<div tabindex="-1" data-cui-layout-slot="` + key + `"><h1 id="` + id + `">` + id + `</h1></div>` +
			`</div></main></div><script src="/__gofastr/runtime.js"></script></body></html>`
	}
	var full atomic.Int64
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	for _, id := range []string{"a", "b"} {
		mux.HandleFunc("/p/"+id, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if r.Header.Get("X-Gofastr-Navigate") == "1" && r.Header.Get("X-Gofastr-From") != "" {
				w.Header().Set("X-Gofastr-Partial", "true")
				w.Header().Set("X-Gofastr-Swap", "g:/p/caf%C3%A9/:p")
				fmt.Fprintf(w, `<h1 id="%s">%s</h1>`, id, id)
				return
			}
			full.Add(1)
			fmt.Fprint(w, page(id))
		})
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var kept bool
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/p/a"), chromedp.WaitVisible(chromedp.ID(`to-b`)), chromedp.Poll[chromedp.Void](`typeof __gofastr.navigate === 'function'`), chromedp.Evaluate[chromedp.Void](`document.getElementById('side').__mark = 1`), chromedp.Click(chromedp.ID(`to-b`)), chromedp.WaitVisible(chromedp.ID(`b`)), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`document.getElementById('side')?.__mark === 1`, &kept))
	if n := full.Load(); n != 1 || !kept {
		t.Fatalf("full document loads = %d (want 1, the first), layer kept = %v", n, kept)
	}
}

// A navigation answer with no X-Gofastr-Title (uihost now always names one, falling back to the app name; another.
func TestNavKeepsPercentTitle(t *testing.T) {
	chromedptest.Parallel(t)

	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("X-Gofastr-Partial", "true")
			if r.URL.Path == "/raw" {
				w.Header().Set("X-Gofastr-Title", "Raw 50% Off")
				fmt.Fprint(w, `<p id="raw">raw screen</p>`)
				return
			}
			fmt.Fprint(w, `<p id="other">other screen</p><a id="go-raw" href="/raw">Raw</a>`)
			return
		}
		fmt.Fprint(w, `<!doctype html><html><head><title>50% Off Co.</title>
  <script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/other"},{"path":"/raw"}]</script>
</head><body><a id="go" href="/other">Other</a><main>home</main>
<span id="ready">ready</span><script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var path, stamp, title, rawPath, rawStamp, rawTitle string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Evaluate[chromedp.Void](`window.__stamp = 'alive'`), chromedp.Click(chromedp.ID(`go`)), chromedp.WaitVisible(chromedp.ID(`other`)), chromedptest.EvalInto(`location.pathname`, &path), chromedptest.EvalInto(`window.__stamp || 'gone'`, &stamp), chromedptest.EvalInto(`document.title`, &title), chromedp.Click(chromedp.ID(`go-raw`)), chromedp.WaitVisible(chromedp.ID(`raw`)), chromedptest.EvalInto(`location.pathname`, &rawPath), chromedptest.EvalInto(`window.__stamp || 'gone'`, &rawStamp), chromedptest.EvalInto(`document.title`, &rawTitle))
	if path != "/other" || stamp != "alive" || title != "50% Off Co." {
		t.Fatalf("path %q stamp %q title %q, want a client navigation keeping the title", path, stamp, title)
	}
	if rawPath != "/raw" || rawStamp != "alive" || rawTitle != "Raw 50% Off" {
		t.Fatalf("path %q stamp %q title %q, want a client navigation keeping the raw header", rawPath, rawStamp, rawTitle)
	}
}
