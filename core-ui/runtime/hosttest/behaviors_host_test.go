package hosttest

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/DonaldMurillo/gofastr/battery/sitesearch"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/experimental/webmcp"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// The requirement-cycle panic fires where the behaviours block is
// first built — inside the host's manifestOnce on the first
// /__gofastr/manifest.js request (or first render that inlines it),
// NOT at process startup, because the registry is only complete once
// every package's init has run and BehaviorsJSON is the first reader
// of the whole graph. What that means operationally, pinned here
// through a real host: wrapped in the framework's recovery middleware
// (the wiring framework.App puts in front of every route), the panic
// surfaces as a 500 and the log line carries the cycle path, so the
// operator can name the culprit from the request alone.
type cycleScreen struct{}

func (cycleScreen) Render() render.HTML {
	return render.HTML(`<p id="mark">screen</p>`)
}

func TestCyclePanicSurfacesAs500ThroughARealHost(t *testing.T) {
	registry.IsolateForTest(t)
	// aa -> bb -> cc -> aa: the same cycle TestBehaviorsJSONRequirements
	// refuses at BehaviorsJSON time.
	registry.RegisterBehavior("aa", `(function(){})();`, registry.Markers("[data-aa]"), registry.Requires("bb"))
	registry.RegisterBehavior("bb", `(function(){})();`, registry.Markers("[data-bb]"), registry.Requires("cc"))
	registry.RegisterBehavior("cc", `(function(){})();`, registry.Markers("[data-cc]"), registry.Requires("aa"))

	a := app.NewApp("CycleHost")
	a.Register("/", &cycleScreen{}, nil)
	ds := uihost.New(a)

	var logbuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logbuf, nil))
	h := middleware.RecoveryFn(func() *slog.Logger { return logger })(ds)

	// Every request refuses, not only the first: the manifest is
	// memoized, and a memo that counted the panicking build as done
	// served an empty manifest.js (and pages linking it with no hash)
	// from the second request on, with nothing in the log.
	for i, path := range []string{"/__gofastr/manifest.js", "/__gofastr/manifest.js", "/"} {
		logbuf.Reset()
		req := httptest.NewRequest("GET", path, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)

		if w.Code != http.StatusInternalServerError {
			t.Fatalf("request %d (%s): status = %d, want 500: the cycle panic must surface through the recovery chain on every request; body %q", i, path, w.Code, w.Body.String())
		}
		if body := w.Body.String(); !strings.Contains(body, "Internal Server Error") {
			t.Fatalf("request %d: body = %q, want the recovery screen", i, body)
		}
		if !strings.Contains(logbuf.String(), "aa -> bb -> cc -> aa") {
			t.Fatalf("request %d: the recovery log line does not carry the cycle path; log: %s", i, logbuf.String())
		}
	}
}

// A framework app validates the behaviour graph at boot (ValidateBoot,
// which App.Start calls before the listener binds), so a cycle refuses
// to serve at all rather than answering its first visitor with a 500.
func TestCycleRefusedAtValidateBoot(t *testing.T) {
	registry.IsolateForTest(t)
	registry.RegisterBehavior("aa", `(function(){})();`, registry.Markers("[data-aa]"), registry.Requires("bb"))
	registry.RegisterBehavior("bb", `(function(){})();`, registry.Markers("[data-bb]"), registry.Requires("aa"))
	a := app.NewApp("CycleBoot")
	a.Register("/", &cycleScreen{}, nil)
	ds := uihost.New(a)
	defer func() {
		r := recover()
		if r == nil || !strings.Contains(fmt.Sprint(r), "aa -> bb -> aa") {
			t.Fatalf("ValidateBoot recovered %v, want the cycle refusal naming aa -> bb -> aa", r)
		}
	}()
	ds.ValidateBoot()
}

// boundaryBrowserCtx opens this test's window in the test binary's shared WebMCP Chrome.
func boundaryBrowserCtx(t *testing.T) context.Context {
	t.Helper()
	execPath := chromedptest.BrowserPath(t)
	return chromedptest.Context(t,
		chromedptest.Timeout(120*time.Second),
		chromedptest.AllocatorOptions(
			chromedp.ExecPath(execPath),
			// WebMCP is a flagged experimental feature; this exposes navigator.modelContext on Chromium 146+ (same flag as.
			chromedp.Flag("enable-blink-features", "WebMCP"),
		))
}

// Generic mechanism: hand-rolled fixture

// boundaryRoutes: /a and /b carry one document script; /c carries none.
const boundaryRoutes = `<script type="application/json" id="gofastr-routes">[` +
	`{"path":"/a","docScripts":["/cap.js"]},` +
	`{"path":"/b","docScripts":["/cap.js"]},` +
	`{"path":"/c"}` +
	`]</script>`

// capJS is the fake document capability: a global that only exists in
// documents whose page scope emitted the script.
const capJS = `window.__fuiCap = (window.__fuiCap || 0) + 1;`

type boundarySite struct {
	srv *httptest.Server

	mu       sync.Mutex
	partials map[string]int // path → X-Gofastr-Navigate requests
}

func (s *boundarySite) partialCount(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.partials[path]
}

func (s *boundarySite) record(r *http.Request) {
	if r.Header.Get("X-Gofastr-Navigate") == "1" {
		s.mu.Lock()
		s.partials[r.URL.Path]++
		s.mu.Unlock()
	}
}

func (s *boundarySite) page(docScript bool, inner string) string {
	cap := ""
	if docScript {
		cap = `<script src="/cap.js" data-cui-doc></script>`
	}
	return `<!doctype html><html><head><title>t</title>` + boundaryRoutes + `</head><body>` +
		`<main role="main" tabindex="-1">` + inner + `</main>` + cap +
		`<script src="/__gofastr/runtime.js"></script></body></html>`
}

func newBoundarySite(t *testing.T) *boundarySite {
	t.Helper()
	js, err := runtime.RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	s := &boundarySite{partials: map[string]int{}}

	screen := func(id, label string, links string) string {
		return `<h1 id="` + id + `">` + label + `</h1>` + links
	}
	const navAB = `<a id="to-b" href="/b">to b</a><a id="to-c" href="/c">to c</a>`
	const navC = `<a id="to-a" href="/a">to a</a>`

	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(r.URL.Path[len("/__gofastr/runtime/"):], ".js")
		src, ok := runtime.Module(name)
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, src)
	})
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(js))
	})
	mux.HandleFunc("/cap.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(capJS))
	})
	partial := func(w http.ResponseWriter, title, body string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		w.Header().Set("X-Gofastr-Title", title)
		fmt.Fprint(w, body)
	}
	mux.HandleFunc("/a", func(w http.ResponseWriter, r *http.Request) {
		s.record(r)
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			partial(w, "A", screen("screen-a", "A", navAB))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, s.page(true, screen("screen-a", "A", navAB)))
	})
	mux.HandleFunc("/b", func(w http.ResponseWriter, r *http.Request) {
		s.record(r)
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			partial(w, "B", screen("screen-b", "B", navAB))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, s.page(true, screen("screen-b", "B", navAB)))
	})
	mux.HandleFunc("/c", func(w http.ResponseWriter, r *http.Request) {
		s.record(r)
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, s.page(false, screen("screen-c", "C", navC)))
	})

	s.srv = httptest.NewServer(mux)
	t.Cleanup(s.srv.Close)
	return s
}

// sameDocTag marks the live JS context; surviving the navigation means
// the document was reused (partial), undefined means a real load.
const sameDocTag = `window.__sameDoc = true`

func evalBool(ctx context.Context, expr string) (bool, error) {
	var ok bool
	err := chromedp.Do(ctx, chromedptest.EvalInto(expr, &ok))
	return ok, err
}

// waitFor polls an evaluable boolean expression until true.
func waitFor(t *testing.T, ctx context.Context, expr string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		ok, err := evalBool(ctx, expr)
		if err != nil {
			t.Fatalf("evaluate %s: %v", expr, err)
		}
		if ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s", expr)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func waitForURL(t *testing.T, ctx context.Context, suffix string) {
	t.Helper()
	waitFor(t, ctx, `location.pathname === "`+suffix+`"`, 10*time.Second)
}

// Same docScripts set on both sides: the click stays a partial swap —
// same document, partial request on the wire, capability preserved.
func TestSameScopeNavigationStaysPartial(t *testing.T) {
	site := newBoundarySite(t)
	ctx := boundaryBrowserCtx(t)

	chromedptest.MustDof(t, ctx, "navigate /a", chromedp.Navigate(site.srv.URL+"/a"), chromedp.WaitVisible(chromedp.CSS("#screen-a")))
	waitFor(t, ctx, `typeof window.__fuiCap === 'number'`, 10*time.Second)

	chromedptest.MustDof(t, ctx, "click to /b", chromedp.Evaluate[chromedp.Void](sameDocTag+`; true`), chromedp.Click(chromedp.CSS("#to-b")))
	waitForURL(t, ctx, "/b")
	waitFor(t, ctx, `!!document.getElementById('screen-b')`, 10*time.Second)

	sameDoc, err := evalBool(ctx, `window.__sameDoc === true`)
	if err != nil {
		t.Fatal(err)
	}
	if !sameDoc {
		t.Error("same-scope navigation loaded a new document; the swap must stay partial")
	}
	if n := site.partialCount("/b"); n != 1 {
		t.Errorf("/b served %d partial requests, want 1", n)
	}
	if ok, _ := evalBool(ctx, `!!document.querySelector('script[data-cui-doc]')`); !ok {
		t.Error("document script vanished across a same-scope navigation")
	}
}

// Crossing the scope edge (/a → /c): a real document load. The new
// document has no capability script, and no partial request was made.
func TestScopeEdgeLoadsNewDocument(t *testing.T) {
	site := newBoundarySite(t)
	ctx := boundaryBrowserCtx(t)

	chromedptest.MustDof(t, ctx, "navigate /a", chromedp.Navigate(site.srv.URL+"/a"), chromedp.WaitVisible(chromedp.CSS("#screen-a")))
	waitFor(t, ctx, `typeof window.__fuiCap === 'number'`, 10*time.Second)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](sameDocTag+`; true`))

	chromedptest.MustDof(t, ctx, "click to /c", chromedp.Click(chromedp.CSS("#to-c")))
	waitForURL(t, ctx, "/c")
	waitFor(t, ctx, `!!document.getElementById('screen-c')`, 10*time.Second)

	if sameDoc, _ := evalBool(ctx, `window.__sameDoc === true`); sameDoc {
		t.Error("scope edge reused the document; leaving a docScripts scope must be a real navigation")
	}
	if ok, _ := evalBool(ctx, `!!document.querySelector('script[data-cui-doc]')`); ok {
		t.Error("new document still carries the origin's document script")
	}
	if typeof, _ := evalBool(ctx, `typeof window.__fuiCap !== 'undefined'`); typeof {
		t.Error("capability global survived into the out-of-scope document")
	}
	if n := site.partialCount("/c"); n != 0 {
		t.Errorf("/c was served %d partial requests, want 0 (hard navigation)", n)
	}
}

// Back/forward across the edge restores exactly the destination's capabilities: back to the scoped page re-runs its.
func TestBackForwardRestoresDocCapabilities(t *testing.T) {
	site := newBoundarySite(t)
	ctx := boundaryBrowserCtx(t)

	chromedptest.MustDof(t, ctx, "navigate + click", chromedp.Navigate(site.srv.URL+"/a"), chromedp.WaitVisible(chromedp.CSS("#screen-a")), chromedp.Click(chromedp.CSS("#to-c")))
	waitForURL(t, ctx, "/c")
	waitFor(t, ctx, `!!document.getElementById('screen-c')`, 10*time.Second)

	// Back: the scoped page's document again, capability re-installed.
	chromedptest.MustDof(t, ctx, "back", chromedp.Evaluate[chromedp.Void](`history.back(); true`))
	waitForURL(t, ctx, "/a")
	waitFor(t, ctx, `typeof window.__fuiCap === 'number'`, 10*time.Second)
	if ok, _ := evalBool(ctx, `!!document.querySelector('script[data-cui-doc]')`); !ok {
		t.Error("back to the scoped page lost its document script")
	}

	// Forward: out of scope again, no capability.
	chromedptest.MustDof(t, ctx, "forward", chromedp.Evaluate[chromedp.Void](`history.forward(); true`))
	waitForURL(t, ctx, "/c")
	waitFor(t, ctx, `!!document.getElementById('screen-c')`, 10*time.Second)
	if ok, _ := evalBool(ctx, `typeof window.__fuiCap !== 'undefined'`); ok {
		t.Error("forward to the unscoped page still carries the capability")
	}
}

// The programmatic choke point hard-loads too: navigate() across the
// edge must not pushState + swap.
func TestNavigateAPIHardLoadsAcrossScope(t *testing.T) {
	site := newBoundarySite(t)
	ctx := boundaryBrowserCtx(t)

	chromedptest.MustDof(t, ctx, "navigate /a", chromedp.Navigate(site.srv.URL+"/a"), chromedp.WaitVisible(chromedp.CSS("#screen-a")))
	waitFor(t, ctx, `!!window.__gofastr && typeof window.__gofastr.navigate === 'function'`, 10*time.Second)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](sameDocTag+`; true`))

	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/c'); true`))
	waitForURL(t, ctx, "/c")
	waitFor(t, ctx, `!!document.getElementById('screen-c')`, 10*time.Second)
	if sameDoc, _ := evalBool(ctx, `window.__sameDoc === true`); sameDoc {
		t.Error("navigate() across the scope edge reused the document")
	}
	if n := site.partialCount("/c"); n != 0 {
		t.Errorf("/c was served %d partial requests via navigate(), want 0", n)
	}
}

// WebMCP: getTools() across the boundary on a real uihost mount

// boundaryScreen is a uihost screen whose content is one link.
type boundaryScreen struct {
	linkID, href, text string
}

func (s boundaryScreen) Render() render.HTML {
	return html.Link(html.LinkConfig{ID: s.linkID, Href: s.href, Text: s.text})
}

func (boundaryScreen) SetParams(map[string]string) {}

// newWebmcpBoundarySite mounts a real uihost app with a support scope: /support and /support/deep carry the WebMCP.
func newWebmcpBoundarySite(t *testing.T) *httptest.Server {
	t.Helper()
	application := app.NewApp("webmcp boundary")
	application.RegisterScreen(app.NewScreen("/support", boundaryScreen{"to-public", "/public", "public"}), nil)
	application.RegisterScreen(app.NewScreen("/support/deep", boundaryScreen{"to-public", "/public", "public"}), nil)
	application.RegisterScreen(app.NewScreen("/public", boundaryScreen{"to-support", "/support", "support"}), nil)

	ds := uihost.New(application)
	rt := router.New()
	ds.Mount(rt)

	h := webmcp.New()
	if err := h.Register(webmcp.Tool{
		Name:        "support_ping",
		Description: "Support-scoped probe.",
		Method:      http.MethodGet,
		Path:        "/api/ping",
	}); err != nil {
		t.Fatal(err)
	}
	rt.Get("/api/ping", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true}`)
	}))
	if _, err := h.Mount(rt, ds, webmcp.WithDocumentScope(func(path string) bool {
		return strings.HasPrefix(path, "/support")
	})); err != nil {
		t.Fatalf("webmcp mount: %v", err)
	}

	srv := httptest.NewServer(rt)
	t.Cleanup(srv.Close)
	return srv
}

func toolNamesExpr() string {
	return `(document.modelContext || navigator.modelContext).getTools().then(ts => ts.map(t => t.name).sort().join(","))`
}

func waitForToolNames(t *testing.T, ctx context.Context, want string) {
	t.Helper()
	var names string
	deadline := time.Now().Add(15 * time.Second)
	for {
		chromedptest.MustDof(t, ctx, "getTools", chromedptest.EvalInto(toolNamesExpr(), &names,
			chromedp.EvalAwaitPromise))
		if names == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("getTools() = %q, want %q", names, want)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// The #372 acceptance flow on the real mount: tools registered on the support page survive NOTHING but their own scope.
func TestWebMCPToolsAcrossDocumentBoundary(t *testing.T) {
	srv := newWebmcpBoundarySite(t)
	ctx := boundaryBrowserCtx(t)

	// Page A: tools registered.
	chromedptest.MustDof(t, ctx, "navigate /support", chromedp.Navigate(srv.URL+"/support"), chromedp.WaitVisible(chromedp.CSS("#to-public")))
	waitForToolNames(t, ctx, "support_ping")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](sameDocTag+`; true`))

	// Same-scope partial navigation (/support → /support/deep by URL bar push, as an island link would): same document, tools intact.
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__boundaryNavDone = false; window.addEventListener('gofastr:navigate', () => { window.__boundaryNavDone = true; }, {once: true}); window.__gofastr.navigate('/support/deep'); true`))
	waitForURL(t, ctx, "/support/deep")
	// The URL changes before the partial replaces its links. Wait for the
	// swap before querying a node that the completed navigation will replace.
	waitFor(t, ctx, `window.__boundaryNavDone === true`, 10*time.Second)
	waitFor(t, ctx, `window.__sameDoc === true`, 10*time.Second)
	waitForToolNames(t, ctx, "support_ping")

	// Leaving the scope through an ordinary link: real navigation, the
	// public document starts with zero tools.
	chromedptest.MustDof(t, ctx, "click to /public", chromedp.Click(chromedp.CSS("#to-public")))
	waitForURL(t, ctx, "/public")
	waitFor(t, ctx, `!!document.getElementById('to-support')`, 10*time.Second)
	waitForToolNames(t, ctx, "")

	// Back: the support document again — its tools, and only its tools.
	chromedptest.MustDof(t, ctx, "back", chromedp.Evaluate[chromedp.Void](`history.back(); true`))
	waitForURL(t, ctx, "/support/deep")
	waitFor(t, ctx, `!!document.getElementById('to-public')`, 10*time.Second)
	waitForToolNames(t, ctx, "support_ping")
}

// activeElementExpr names the focused element by id, or by tag name when
// it has none.
const activeElementExpr = `document.activeElement.id || document.activeElement.tagName`

// tab presses Tab, with Shift held when reverse.
func tab(reverse bool) chromedp.Action[chromedp.Void] {
	modifiers := chromedp.ModifierNone
	if reverse {
		modifiers = chromedp.ModifierShift
	}
	return chromedp.KeyEvent(kb.Tab, chromedp.KeyModifiers(modifiers))
}

// focusAndTab focuses the element with id start, then presses Tab, with
// Shift held when reverse.
func focusAndTab(start string, reverse bool) chromedp.Action[chromedp.Void] {
	return chromedp.Steps(
		chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`document.getElementById(%q).focus()`, start)),
		tab(reverse),
	)
}

func TestCancelledComboboxLinkStaysPut(t *testing.T) {
	for _, rows := range []string{"ssr", "island", "search"} {
		for _, signal := range []bool{false, true} {
			for _, absolute := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/signal=%t/absolute=%t", rows, signal, absolute), func(t *testing.T) {
					cancelledComboboxLinkStaysPut(t, rows, signal, absolute)
				})
			}
		}
	}
}

func cancelledComboboxLinkStaysPut(t *testing.T, rows string, signal, absolute bool) {
	server := comboboxLinkSite(t, rows, "", "")
	ctx := comboboxLinkPage(t, server, rows, "")
	recordComboboxHistory(t, ctx)
	destination := "/cedar?view=branch#needles"
	if absolute {
		destination = server.URL + destination
	}
	const option = `#links-listbox a[href="/birch?view=tree#leaves"]`
	var label string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(fmt.Sprintf(`
		const option = document.querySelector('%s');
		option.setAttribute('href', %q);
		option.setAttribute('data-cui-push-state', %q);
		if (%t) option.setAttribute('data-cui-signal-inc', 'cancel-count');
		option.addEventListener('click', event => {
			window.cancelledClickObserved = event.isTrusted && event.button === 0;
			event.preventDefault();
		});
		option.getAttribute('data-value');
	`, option, destination, destination, signal), &label))
	var state struct {
		Path         string
		Pushes       int
		Replaces     int
		Navigations  int
		Programmatic int
		Observed     bool
		Picked       bool
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Click(`#links-listbox a[href="`+destination+`"] span`),
		chromedptest.EvalInto(fmt.Sprintf(`({
			Path: location.pathname + location.search + location.hash,
			Pushes: historyPushes, Replaces: historyReplaces, Navigations: navEvents,
			Programmatic: programmaticPicks, Observed: cancelledClickObserved,
			Picked: pickedInput.value === %q && pickedList.hidden
		})`, label), &state),
	)
	if state.Path != "/" || state.Pushes != 0 || state.Replaces != 0 || state.Navigations != 0 || state.Programmatic != 0 || !state.Observed || !state.Picked {
		t.Errorf("cancelled click was not preserved: %+v", state)
	}
}

func TestCancelledEnterKeepsCombobox(t *testing.T) {
	for _, rows := range []string{"ssr", "island", "search"} {
		for _, listener := range []string{"document-before-boot", "input"} {
			t.Run(rows+"/"+listener, func(t *testing.T) {
				cancelledEnterKeepsCombobox(t, rows, listener)
			})
		}
	}
}

func cancelledEnterKeepsCombobox(t *testing.T, rows, listener string) {
	server := comboboxLinkSite(t, rows, "", "")
	const cancel = `event => {
		if (event.key === 'Enter' && event.target.id === 'links' && window.cancelComboboxEnter !== false) {
			window.cancelledEnterTrusted = event.isTrusted; event.preventDefault();
		}
	}`
	var beforeBoot []string
	if listener == "document-before-boot" {
		beforeBoot = []string{`document.addEventListener('keydown', ` + cancel + `);`}
	}
	ctx := comboboxLinkPage(t, server, rows, "", beforeBoot...)
	recordComboboxHistory(t, ctx)
	enter := chromedptest.PressEnter()
	if listener == "input" {
		chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`pickedInput.addEventListener('keydown', `+cancel+`);`))
	}
	chromedptest.MustDo(t, ctx,
		chromedp.KeyEvent(kb.Home),
		chromedp.Evaluate[chromedp.Void](`window.enterInputValue = pickedInput.value; window.enterActiveOption = pickedInput.getAttribute('aria-activedescendant')`),
		chromedp.Poll[chromedp.Void](`!!enterActiveOption && !!document.getElementById(enterActiveOption).getAttribute('href')`),
		enter,
	)
	var state struct {
		Path                                        string
		Pushes, Replaces, Navigations, Programmatic int
		Trusted, Unchanged                          bool
	}
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`({
		Path: location.pathname + location.search + location.hash,
		Pushes: historyPushes, Replaces: historyReplaces, Navigations: navEvents,
		Programmatic: programmaticPicks, Trusted: cancelledEnterTrusted,
		Unchanged: pickedInput.value === enterInputValue && !pickedList.hidden &&
			pickedInput.getAttribute('aria-activedescendant') === enterActiveOption
	})`, &state))
	if state.Path != "/" || state.Pushes != 0 || state.Replaces != 0 || state.Navigations != 0 || state.Programmatic != 0 || !state.Trusted || !state.Unchanged {
		t.Fatalf("cancelled Enter changed the combobox or navigated: %+v", state)
	}
	chromedptest.MustDof(t, ctx, "uncancelled Enter did not navigate once", chromedp.Evaluate[chromedp.Void](`window.cancelComboboxEnter = false`), enter, chromedp.Poll[chromedp.Void](`programmaticPicks === 1 && historyPushes === 1 && navEvents === 1`))
}

func recordComboboxHistory(t *testing.T, ctx context.Context) {
	t.Helper()
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`
		window.historyPushes = 0; window.historyReplaces = 0; window.historyPops = 0; window.navEvents = 0;
		window.programmaticPicks = 0;
		const originalNavigate = __gofastr.navigate;
		__gofastr.navigate = function(...args) { window.programmaticPicks++; return originalNavigate.apply(this, args); };
		const originalPush = history.pushState.bind(history);
		const originalReplace = history.replaceState.bind(history);
		history.pushState = function(...args) { window.historyPushes++; return originalPush(...args); };
		history.replaceState = function(...args) { window.historyReplaces++; return originalReplace(...args); };
		addEventListener('popstate', () => window.historyPops++);
		addEventListener('gofastr:navigate', () => window.navEvents++);
		window.pickedInput = document.getElementById('links');
		window.pickedList = document.getElementById('links-listbox');
	`))
}

func TestComboboxPickWritesHistoryOnce(t *testing.T) {
	for _, rows := range []string{"ssr", "island", "search"} {
		for _, method := range []string{"click", "keyboard"} {
			t.Run(rows+"/"+method, func(t *testing.T) {
				comboboxPickWritesHistoryOnce(t, rows, method)
			})
		}
	}
}

func comboboxPickWritesHistoryOnce(t *testing.T, rows, method string) {
	server := comboboxLinkSite(t, rows, "", "")
	ctx := comboboxLinkPage(t, server, rows, "")
	recordComboboxHistory(t, ctx)
	const option = `#links-listbox a[href="/birch?view=tree#leaves"]`
	var label string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.querySelector('`+option+`').getAttribute('data-value')`, &label))
	if method == "click" {
		chromedptest.MustDo(t, ctx, chromedp.Click(option+` span`))
	} else {
		pickComboboxOptionByKeyboard(t, ctx, option)
	}
	checkComboboxPick(t, ctx, method, label)
	var destination string
	chromedptest.MustDo(t, ctx,
		chromedp.NavigateBack(),
		chromedp.Poll[chromedp.Void](`window.historyPops === 1`),
		chromedptest.EvalInto(`location.pathname + location.search + location.hash`, &destination),
	)
	if destination != "/" {
		t.Errorf("one Back landed on %q, want /", destination)
	}
}

// pickComboboxOptionByKeyboard opens the combobox, arrows down to option
// and presses Enter on it.
func pickComboboxOptionByKeyboard(t *testing.T, ctx context.Context, option string) {
	t.Helper()
	chromedptest.MustDo(t, ctx, chromedp.Click(`#links`))
	var active bool
	for attempts := 0; attempts < 6; attempts++ {
		chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.getElementById('links').getAttribute('aria-activedescendant') === document.querySelector('`+option+`').id`, &active))
		if active {
			break
		}
		chromedptest.MustDo(t, ctx, chromedp.KeyEvent(kb.ArrowDown))
	}
	if !active {
		t.Fatal("keyboard did not reach the destination option")
	}
	chromedptest.MustDo(t, ctx, chromedptest.PressEnter())
}

// checkComboboxPick checks that the pick of label by method navigated once, through the programmatic navigator only.
func checkComboboxPick(t *testing.T, ctx context.Context, method, label string) {
	t.Helper()
	var pushes int
	var programmatic int
	var picked bool
	chromedptest.MustDo(t, ctx,
		chromedp.Poll[chromedp.Void](`window.navEvents > 0 && location.pathname + location.search + location.hash === '/birch?view=tree#leaves' && !!document.getElementById('leaves')`),
		chromedptest.EvalInto(`window.historyPushes`, &pushes),
		chromedptest.EvalInto(`window.programmaticPicks`, &programmatic),
		chromedptest.EvalInto(fmt.Sprintf(`window.pickedInput.value === %q && window.pickedList.hidden && window.pickedInput.getAttribute('aria-expanded') === 'false'`, label), &picked),
	)
	if pushes != 1 {
		t.Errorf("one pick wrote %d history entries, want 1", pushes)
	}
	wantProgrammatic := 0
	if method == "keyboard" {
		wantProgrammatic = 1
	}
	if programmatic != wantProgrammatic {
		t.Errorf("pick invoked the programmatic navigator %d times, want %d", programmatic, wantProgrammatic)
	}
	if !picked {
		t.Error("pick did not fill the input and close the list")
	}
}

func TestClaimedComboboxLinkStaysClaimed(t *testing.T) {
	server := comboboxLinkSite(t, "ssr", "", "")
	ctx := comboboxLinkPage(t, server, "ssr", "")
	recordComboboxHistory(t, ctx)
	var preserved bool
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.beforeNavigations = 0; document.addEventListener('gofastr:beforenavigate', event => { window.beforeNavigations++; event.preventDefault(); })`), chromedp.Click(`#links-listbox a span`), chromedptest.EvalInto(`historyPushes === 0 && programmaticPicks === 0 && beforeNavigations === 1 && location.pathname === '/' && pickedInput.value === 'Birch' && pickedList.hidden`, &preserved))
	if !preserved {
		t.Fatal("combobox retried a navigation claimed by beforenavigate")
	}
}

func TestNavigateComparesFullDestination(t *testing.T) {
	server := comboboxLinkSite(t, "ssr", "", "")
	ctx := comboboxLinkPage(t, server, "ssr", "")
	recordComboboxHistory(t, ctx)
	chromedptest.MustDo(t, ctx, chromedp.Click(`#plain-link`), chromedp.Poll[chromedp.Void](`window.navEvents === 1 && !!document.getElementById('leaves')`))
	for _, step := range []struct {
		path     string
		force    bool
		pushes   int
		replaces int
		events   int
	}{
		{path: "/birch?view=tree#leaves", pushes: 1, events: 1},
		{path: server.URL + "/birch?view=tree#leaves", pushes: 1, events: 1},
		{path: "/birch?view=tree#other", pushes: 2, events: 2},
		{path: "/birch?view=tree", pushes: 3, events: 3},
		{path: "/birch?view=tree", pushes: 3, events: 3},
		{path: "/birch?view=branch#leaves", pushes: 4, events: 4},
		{path: "/birch?view=branch#leaves", force: true, pushes: 4, replaces: 1, events: 5},
		{path: server.URL + "/birch?view=branch#leaves", force: true, pushes: 4, replaces: 2, events: 6},
	} {
		var pushes int
		var replaces int
		var destination string
		chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`__gofastr.navigate(%q, {force: %t})`, step.path, step.force)), chromedp.Poll[chromedp.Void](fmt.Sprintf(`window.navEvents >= %d && !!document.getElementById('leaves')`, step.events)), chromedptest.EvalInto(`location.pathname + location.search + location.hash`, &destination), chromedptest.EvalInto(`window.historyPushes`, &pushes), chromedptest.EvalInto(`window.historyReplaces`, &replaces))
		if pushes != step.pushes {
			t.Errorf("navigate(%q) total pushes=%d, want %d", step.path, pushes, step.pushes)
		}
		if replaces != step.replaces {
			t.Errorf("navigate(%q, force=%t) total replaces=%d, want %d", step.path, step.force, replaces, step.replaces)
		}
		if destination != step.path && server.URL+destination != step.path {
			t.Errorf("navigate(%q) left destination %q", step.path, destination)
		}
	}
}

func comboboxLinkSite(t *testing.T, rows, surface string, negative render.HTML) *httptest.Server {
	t.Helper()
	options := []headless.ComboboxOption{
		{Label: "Birch", Href: "/birch?view=tree#leaves"},
		{Label: "Cedar", Href: "/cedar?view=tree#needles"},
	}
	props := headless.ComboboxProps{ID: "links", Name: "q", Label: "Search", Options: options}
	switch rows {
	case "island":
		props.Options = nil
		props.NoScriptAction = "/"
		props.Island = &headless.Island{Endpoint: "/options", Signal: "link-options"}
	case "search":
		props.Options = []headless.ComboboxOption{{Label: "Help", Href: "/cedar"}}
		props.Parts.Attrs = headless.PartAttrs{headless.PartComboboxListbox: {"data-search": ""}}
	}
	box := headless.Combobox(props, nil)
	content := render.Join(negative, box, negative)
	page := content
	switch surface {
	case "widget":
		page = render.Tag("section", map[string]string{"id": "link-surface", "data-cui-widget": "link-trap"}, content)
	case "intercept":
		page = render.Tag("a", map[string]string{"id": "open-surface", "href": "/inspect"}, render.Text("Inspect"))
	case "disclosure":
		page = headless.Disclosure(headless.DisclosureProps{
			ID: "link-surface", Summary: render.Text("Search"), Open: true, Trap: true, Content: content,
			Parts: headless.Parts{Attrs: headless.PartAttrs{headless.PartSummary: {"tabindex": "-1"}}},
		}, nil)
	case "panehost":
		page = headless.PaneHost(headless.PaneHostProps{
			ID: "link-surface", Primary: render.Text("Primary"), Secondary: content, SecondaryOpen: true,
		}, nil)
	}
	if surface == "" {
		page = render.Join(page, render.Tag("a", map[string]string{"id": "plain-link", "href": "/birch?view=tree#leaves"}, render.Text("Birch leaves")))
	}
	site := app.NewApp("Combobox links")
	site.RegisterScreen(app.NewScreen("/", app.NewStaticComponent(page)), nil)
	site.RegisterScreen(app.NewScreen("/birch", app.NewStaticComponent(`<h1 id="leaves">Birch leaves</h1>`)), nil)
	site.RegisterScreen(app.NewScreen("/cedar", app.NewStaticComponent(`<h1 id="needles">Cedar needles</h1>`)), nil)
	site.Register("/inspect", app.NewStaticComponent(content), nil, app.InterceptFrom("/", app.ScreenDrawer))
	host := uihost.New(site)
	routes := router.New()
	host.Mount(routes)
	mux := http.NewServeMux()
	mux.HandleFunc("/options", func(w http.ResponseWriter, request *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, headless.ComboboxRows("links-listbox", options, nil))
	})
	mux.HandleFunc("/__gofastr/search/query", func(w http.ResponseWriter, request *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"results":[{"url":"/birch?view=tree","title":"Birch","sections":[{"heading":"Leaves","id":"leaves"}]}]}`)
	})
	mux.HandleFunc("/trap.css", func(w http.ResponseWriter, request *http.Request) {
		w.Header().Set("Content-Type", "text/css")
	})
	mux.Handle("/", routes)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func comboboxLinkPage(t *testing.T, server *httptest.Server, rows, surface string, beforeBoot ...string) context.Context {
	t.Helper()
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second))
	for _, script := range beforeBoot {
		chromedptest.MustDo(t, ctx, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			_, err := chromedp.Call(ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{Source: script})
			return err
		}))
	}
	chromedptest.MustDo(t, ctx, chromedp.EmulateViewport(390, 844), chromedp.Navigate(server.URL))
	if surface == "intercept" {
		chromedptest.MustDo(t, ctx, chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.intercept`), chromedp.Click(`#open-surface`), chromedp.WaitVisible(`#links`))
	}
	chromedptest.MustDo(t, ctx, chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.['headless-combobox']`))
	if surface == "widget" {
		chromedptest.MustDo(t, ctx,
			chromedp.Evaluate[chromedp.Void](`__gofastr.loadModule('widgets').then(() => __gofastr.mountWidget({name:'link-trap', backdrop:true, stylePath:'/trap.css'}, null, document.getElementById('link-surface')))`),
			chromedp.Poll[chromedp.Void](`!!__gofastr.loadedModules.widgetfocus`),
		)
	}
	if surface == "panehost" {
		chromedptest.MustDo(t, ctx, chromedp.Poll[chromedp.Void](`!!__gofastr.loadedModules['headless-panehost']`))
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`
		window.trapInitialFocus = document.activeElement.id || document.activeElement.tagName;
		document.addEventListener('keydown', event => {
			if (event.key === 'Tab') window.trapReverse = event.shiftKey;
		}, true);
	`))
	chromedptest.MustDo(t, ctx, chromedp.Click(`#links`))
	if rows == "search" {
		chromedptest.MustDo(t, ctx, chromedp.Poll[chromedp.Void](`!!__gofastr.loadedModules.sitesearch`))
	}
	if rows != "ssr" {
		chromedptest.MustDo(t, ctx, chromedp.SendKeys(`#links`, "bir"))
	}
	chromedptest.MustDo(t, ctx, chromedp.Poll[chromedp.Void](`document.querySelector('#links-listbox a[role="option"]') && !document.getElementById('links-listbox').hidden`))
	if rows == "search" {
		chromedptest.MustDo(t, ctx, chromedp.Poll[chromedp.Void](`!!document.querySelector('#links-listbox [data-search-result]')`))
	}
	return ctx
}

func TestComboboxLinksStayOutOfTrap(t *testing.T) {
	for _, surface := range []string{"widget", "intercept", "disclosure", "panehost"} {
		for _, rows := range []string{"ssr", "island", "search"} {
			t.Run(surface+"/"+rows, func(t *testing.T) {
				server := comboboxLinkSite(t, rows, surface, "")
				ctx := comboboxLinkPage(t, server, rows, surface)
				for _, tabindex := range []string{"-1", "-7", " -12 "} {
					for _, reverse := range []bool{true, false} {
						tabPastComboboxLinks(t, ctx, tabindex, reverse)
					}
				}
			})
		}
	}
}

// tabPastComboboxLinks gives every option link tabindex, presses Tab from the input, Shift+Tab when reverse, and.
func tabPastComboboxLinks(t *testing.T, ctx context.Context, tabindex string, reverse bool) {
	t.Helper()
	var focused string
	var observedReverse bool
	chromedptest.MustDo(t, ctx,
		chromedp.Click(`#links`),
		chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`document.querySelectorAll('#links-listbox a').forEach(option => option.setAttribute('tabindex', %q))`, tabindex)),
		tab(reverse),
		chromedptest.EvalInto(`window.trapReverse`, &observedReverse),
		chromedptest.EvalInto(activeElementExpr, &focused),
	)
	if focused != "links" {
		t.Fatalf("Tab with tabindex=%q focused %q, want links", tabindex, focused)
	}
	if observedReverse != reverse {
		t.Fatalf("Tab modifier reverse=%t, want %t", observedReverse, reverse)
	}
}

func TestTrapSkipsNegativeControls(t *testing.T) {
	negative := render.HTML(`<button tabindex="-2">Skip button</button><input tabindex=" -3 " aria-label="Skip input"><select tabindex="-4" aria-label="Skip select"><option>Skip</option></select><textarea tabindex="-5" aria-label="Skip textarea"></textarea><a href="/cedar" tabindex="-6">Skip link</a><span tabindex="-7">Skip span</span>`)
	for _, surface := range []string{"widget", "intercept", "disclosure", "panehost"} {
		t.Run(surface, func(t *testing.T) {
			server := comboboxLinkSite(t, "ssr", surface, negative)
			ctx := comboboxLinkPage(t, server, "ssr", surface)
			if surface != "disclosure" {
				checkTrapInitialFocus(t, ctx)
			}
			for _, reverse := range []bool{true, false} {
				tabFromNegativeControl(t, ctx, reverse)
			}
		})
	}
}

// checkTrapInitialFocus checks that the trap first focused the input,
// its first tabbable control.
func checkTrapInitialFocus(t *testing.T, ctx context.Context) {
	t.Helper()
	var initial string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.trapInitialFocus`, &initial))
	if initial != "links" {
		t.Errorf("initial focus=%q, want first tabbable links", initial)
	}
}

// tabFromNegativeControl focuses the first negative-tabindex button, the last when not reverse, presses Tab,.
func tabFromNegativeControl(t *testing.T, ctx context.Context, reverse bool) {
	t.Helper()
	var focused string
	var observedReverse bool
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`(() => { const targets = document.querySelectorAll('button[tabindex="-2"]'); targets[%t ? 0 : targets.length - 1].focus(); })()`, reverse)),
		tab(reverse),
		chromedptest.EvalInto(`window.trapReverse`, &observedReverse),
		chromedptest.EvalInto(activeElementExpr, &focused),
	)
	if focused != "links" {
		t.Fatalf("negative-tabindex control became a trap boundary: focus=%q", focused)
	}
	if observedReverse != reverse {
		t.Fatalf("Tab modifier reverse=%t, want %t", observedReverse, reverse)
	}
}

func TestSignalComboboxLinkNavigates(t *testing.T) {
	for _, absolute := range []bool{true, false} {
		t.Run(fmt.Sprintf("absolute=%t", absolute), func(t *testing.T) {
			signalComboboxLinkNavigates(t, absolute)
		})
	}
}

func signalComboboxLinkNavigates(t *testing.T, absolute bool) {
	server := comboboxLinkSite(t, "ssr", "", "")
	ctx := comboboxLinkPage(t, server, "ssr", "")
	recordComboboxHistory(t, ctx)
	destination := "/birch?view=tree#leaves"
	if absolute {
		destination = server.URL + destination
	}
	var landed string
	var selected bool
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`
			const option = document.querySelector('#links-listbox a');
			option.setAttribute('href', %q); option.setAttribute('data-cui-push-state', %q);
			option.setAttribute('data-cui-signal-set', 'selected:yes');
		`, destination, destination)),
		chromedp.Click(`#links-listbox a span`),
		chromedptest.EvalInto(`location.pathname + location.search + location.hash`, &landed),
		chromedptest.EvalInto(`__gofastr.getSignal('selected') === 'yes' && pickedInput.value === 'Birch' && pickedList.hidden && historyPushes === 1`, &selected),
	)
	if landed != "/birch?view=tree#leaves" || !selected {
		t.Fatalf("signal-bearing pick landed on %q, committed signal/value/list/history=%t", landed, selected)
	}
	chromedptest.MustDo(t, ctx, chromedp.Poll[chromedp.Void](`navEvents === 1 && !!document.getElementById('leaves')`))
	var programmatic int
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`programmaticPicks`, &programmatic))
	want := 0
	if absolute {
		want = 1
	}
	if programmatic != want {
		t.Errorf("signal pick invoked programmatic navigation %d times, want %d", programmatic, want)
	}
}

func TestNavigateRespectsDocumentBase(t *testing.T) {
	for _, base := range []string{"/birch", "cedar", "/birch?ignored=1#old"} {
		t.Run(base, func(t *testing.T) {
			navigateRespectsDocumentBase(t, base)
		})
	}
}

func navigateRespectsDocumentBase(t *testing.T, base string) {
	server := comboboxLinkSite(t, "ssr", "", "")
	ctx := comboboxLinkPage(t, server, "ssr", "")
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(server.URL+"/?view=tree"),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.navigate`),
		chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`const base = document.createElement('base'); base.href = %q; document.head.prepend(base)`, base)),
	)
	recordComboboxHistory(t, ctx)
	var expected string
	var destination string
	chromedptest.MustDo(t, ctx,
		chromedptest.EvalInto(`new URL('?view=tree', document.baseURI).href`, &expected),
		chromedptest.EvalInto(`__gofastr.navigate('?view=tree'); location.href`, &destination),
	)
	if destination != expected {
		t.Fatalf("navigate with base=%q left %q, want %q", base, destination, expected)
	}
	var pushes int
	chromedptest.MustDo(t, ctx,
		chromedp.Poll[chromedp.Void](`navEvents === 1 && !!document.querySelector('#leaves,#needles')`),
		chromedptest.EvalInto(`__gofastr.navigate('?view=tree'); historyPushes`, &pushes),
	)
	if pushes != 1 {
		t.Errorf("base-relative navigation wrote %d entries, want 1", pushes)
	}
}

// nfBody is the rig's configured 404 body: a marker the tests wait for.
type nfBody struct{}

func (nfBody) Render() render.HTML {
	return render.HTML(`<h1 id="nf-body">no-fill-404</h1>`)
}

// nfRig is a real uihost app with two disjoint chains:
type nfRig struct {
	srv *httptest.Server

	mu      sync.Mutex
	partial map[string]int
	full    map[string]int
}

func (r *nfRig) partials(path string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.partial[path]
}

func (r *nfRig) fulls(path string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.full[path]
}

func (r *nfRig) record(req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if req.Header.Get("X-Gofastr-Navigate") == "1" {
		r.partial[req.URL.Path]++
	} else {
		r.full[req.URL.Path]++
	}
}

func newNotFoundOutletRig(t *testing.T) *nfRig {
	t.Helper()
	a := app.NewApp("nf-rig")

	siteAside := app.NewOutlet("aside", app.OutletOptions{Default: nfStaticFill("site-aside")})
	site := app.NewLayout("site", app.LayoutSpec{
		Outlets: []*app.Outlet{siteAside},
	}, func(ctx context.Context, l *app.LayoutTree) render.HTML {
		return render.Join(
			render.HTML(`<nav><a id="to-home" href="/home">Home</a><a id="cross-gone" href="/help/gone">Gone</a></nav>`),
			l.Place(siteAside),
			l.Primary(),
		)
	})
	helpToc := app.NewOutlet("toc", app.OutletOptions{Fallback: app.FallbackNotFound})
	helpAside := app.NewOutlet("aside", app.OutletOptions{Default: nfStaticFill("help-aside")})
	help := app.NewLayout("help", app.LayoutSpec{
		Outlets: []*app.Outlet{helpToc, helpAside},
	}, func(ctx context.Context, l *app.LayoutTree) render.HTML {
		return render.Join(
			render.HTML(`<nav><a id="to-home" href="/home">Home</a><a id="to-present" href="/help/present">Present</a><a id="to-gone" href="/help/gone">Gone</a></nav>`),
			l.Place(helpToc),
			l.Primary(),
			l.Place(helpAside),
		)
	})

	a.RegisterScreen(app.NewScreen("/home", nfStaticScreen(`<p id="screen-home">HOME</p>`)), site)
	a.RegisterScreen(app.NewScreen("/help/present", nfStaticScreen(`<p id="screen-present">PRESENT</p>`)).
		Fill(helpToc, nfStaticFill(`<span id="toc-fill">TOC</span>`)), help)
	a.RegisterScreen(app.NewScreen("/help/gone", nfStaticScreen(`<p id="screen-gone">GONE</p>`)), help)

	ds := uihost.New(a, uihost.WithNotFoundScreen(&nfBody{}))
	rt := router.New()
	ds.Mount(rt)

	r := &nfRig{partial: map[string]int{}, full: map[string]int{}}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.record(req)
		rt.ServeHTTP(w, req)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

// TestOutlet404FromOtherChainAndRepair: a navigation from ANOTHER chain to a 404-outlet route takes the.
func TestOutlet404FromOtherChainAndRepair(t *testing.T) {
	rig := newNotFoundOutletRig(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))

	var layout, url, homeBack string
	var siteShellGone bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(rig.srv.URL+"/home"), chromedp.WaitVisible(chromedp.ID(`screen-home`)), chromedp.Click(chromedp.ID(`cross-gone`)), chromedp.WaitVisible(chromedp.ID(`nf-body`)), chromedptest.EvalInto(`document.querySelector('[data-cui-layout]').getAttribute('data-cui-layout')`, &layout), chromedptest.EvalInto(`location.pathname`, &url), chromedptest.EvalInto(`!document.querySelector('[data-cui-layout-key="l:site"]')`, &siteShellGone), chromedp.Click(chromedp.ID(`to-home`)), chromedp.WaitVisible(chromedp.ID(`screen-home`)), chromedptest.EvalInto(`document.querySelector('[data-cui-layout]').getAttribute('data-cui-layout')`, &homeBack))

	if layout != "help" {
		t.Errorf("the 404 full document must install the destination chain's shell, got layout %q", layout)
	}
	if !siteShellGone {
		t.Error("the origin chain's shell must be replaced (repair), not kept around the 404 body")
	}
	if url != "/help/gone" {
		t.Errorf("url = %q, want /help/gone", url)
	}
	if rig.fulls("/help/gone") != 1 {
		t.Errorf("the cross-chain nav must have fetched the full document once, got %d", rig.fulls("/help/gone"))
	}
	if homeBack != "site" {
		t.Errorf("navigating home must swap the shell back, got layout %q", homeBack)
	}
}

// TestPartial404NotCached: a SAME-CHAIN navigation to a 404-outlet route gets the partial/envelope answer with.
func TestPartial404NotCached(t *testing.T) {
	rig := newNotFoundOutletRig(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))

	var status float64
	var urlAfterBack string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(rig.srv.URL+"/help/present"), chromedp.WaitVisible(chromedp.ID(`screen-present`)), chromedptest.EvalInto(`fetch('/help/gone', {headers: {'X-Gofastr-Navigate': '1', 'X-Gofastr-Markup': '2', 'X-Gofastr-Fills': '2', 'X-Gofastr-From': '/help/present'}}).then(r => r.status).then(s => { window.__nfStatus = s; }), 0`, &status), chromedp.Click(chromedp.ID(`to-gone`)), chromedp.WaitVisible(chromedp.ID(`nf-body`)), chromedp.Click(chromedp.ID(`to-present`)), chromedp.WaitVisible(chromedp.ID(`screen-present`)), chromedp.Sleep(200*time.Millisecond), chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.WaitVisible(chromedp.ID(`nf-body`)), chromedptest.EvalInto(`location.pathname`, &urlAfterBack), chromedp.Sleep(200*time.Millisecond))

	chromedptest.MustDof(t, ctx, "chromedp (status read)", chromedptest.EvalInto(`window.__nfStatus`, &status))
	if int(status) != 404 {
		t.Errorf("partial fetch status = %d, want 404", int(status))
	}
	if urlAfterBack != "/help/gone" {
		t.Errorf("url after Back = %q, want /help/gone", urlAfterBack)
	}
	if got := rig.partials("/help/gone"); got != 3 {
		t.Errorf("the 404 partial must be applied once and never cached — Back refetches a fresh verdict: got %d partial fetches, want 3 (status probe + click + Back)", got)
	}
}

// nfStaticFill and nfStaticScreen are the rig's tiny components.
type nfStaticFill string

func (f nfStaticFill) Render() render.HTML { return render.HTML(string(f)) }

type nfStaticScreen string

func (s nfStaticScreen) Render() render.HTML { return render.HTML(string(s)) }

// overlayListScreen is the page the overlay mounts over.
type overlayListScreen struct{}

func (overlayListScreen) Render() render.HTML {
	return render.HTML(`<p id="list-body">LIST</p><a id="to-detail" href="/products/7">Detail</a>`)
}

// overlayDetailScreen is the intercepted detail: a drawer when reached
// from the list, its own page on a direct load.
type overlayDetailScreen struct {
	id string
}

func (d *overlayDetailScreen) SetParams(m map[string]string) { d.id = m["id"] }
func (d *overlayDetailScreen) Render() render.HTML {
	return render.HTML(`<p id="detail-body">DETAIL-` + render.Text(d.id) + `</p>`)
}
func (d *overlayDetailScreen) ScreenTitle(ctx context.Context) string { return "Product 7" }

// overlayRig is a real uihost app whose shell binds route.title (a kept-layer binding) and whose /products/:id route.
type overlayRig struct {
	srv *httptest.Server

	mu   sync.Mutex
	hdrs []map[string]string
}

func (r *overlayRig) navs() []map[string]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]map[string]string, len(r.hdrs))
	copy(out, r.hdrs)
	return out
}

func newOverlayRig(t *testing.T) *overlayRig {
	t.Helper()
	a := app.NewApp("overlay-rig")
	aside := app.NewOutlet("aside", app.OutletOptions{Default: app.NewStaticComponent("ASIDE-DEFAULT")})
	shell := app.NewLayout("shell", app.LayoutSpec{
		Outlets: []*app.Outlet{aside},
	}, func(ctx context.Context, l *app.LayoutTree) render.HTML {
		return render.Join(
			render.HTML(`<span id="route-title-bind">`),
			store.Route.Title.Bind(ctx, "span", nil),
			render.HTML(`</span>`),
			l.Place(aside),
			l.Primary(),
		)
	})
	a.SetDefaultLayout(shell)
	a.RegisterScreen(app.NewScreen("/products", overlayListScreen{}).WithTitle("Products"), nil)
	a.Register("/products/{id}", &overlayDetailScreen{}, nil,
		app.InterceptFrom("/products", app.ScreenDrawer))

	ds := uihost.New(a)
	rt := router.New()
	ds.Mount(rt)

	r := &overlayRig{}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("X-Gofastr-Navigate") == "1" || req.Header.Get("X-Gofastr-Intercept") != "" {
			r.mu.Lock()
			r.hdrs = append(r.hdrs, map[string]string{
				"navigate":  req.Header.Get("X-Gofastr-Navigate"),
				"intercept": req.Header.Get("X-Gofastr-Intercept"),
				"fills":     req.Header.Get("X-Gofastr-Fills"),
				"path":      req.URL.Path,
			})
			r.mu.Unlock()
		}
		rt.ServeHTTP(w, req)
	})
	r.srv = httptest.NewServer(mux)
	t.Cleanup(r.srv.Close)
	return r
}

// TestOverlayDoesNotMoveRouteSignals: opening the intercept drawer mounts the overlay but leaves route.* alone —.
func TestOverlayDoesNotMoveRouteSignals(t *testing.T) {
	rig := newOverlayRig(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))

	var bindText, routePath string
	var overlayOpen bool
	chromedptest.MustDof(t, ctx, "run", chromedp.Navigate(rig.srv.URL+"/products"), chromedp.WaitVisible(chromedp.ID(`list-body`)), chromedp.Sleep(300*time.Millisecond), chromedp.Click(chromedp.ID(`to-detail`)), chromedp.WaitVisible(chromedp.ID(`detail-body`)), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`document.getElementById('route-title-bind')?.textContent || ''`, &bindText), chromedptest.EvalInto(`String(window.__gofastr.getSignal('route.path'))`, &routePath), chromedptest.EvalInto(`!!document.getElementById('cui-intercept')`, &overlayOpen))
	if !overlayOpen {
		t.Fatal("the intercepted navigation must mount the overlay (no dialog/overlay element)")
	}
	if want := "Products"; bindText != want {
		t.Errorf("route.title binding = %q, want the underlying page's %q — an overlay mount does not activate a route", bindText, want)
	}
	if routePath != "/products" {
		t.Errorf("route.path = %q, want /products (the page underneath)", routePath)
	}
	for _, h := range rig.navs() {
		if h["path"] == "/products/7" && h["fills"] != "" {
			t.Errorf("the overlay request sent X-Gofastr-Fills: %q — an overlay's body stays bare", h["fills"])
		}
	}
}

type constrainedPrefetchScreen struct{ body render.HTML }

func (*constrainedPrefetchScreen) SetParams(map[string]string) {}
func (s *constrainedPrefetchScreen) Render() render.HTML       { return s.body }

func TestHoverPrefetchUsesServerRouteConstraints(t *testing.T) {
	a := app.NewApp("preload-constraints")
	a.Register("/hub", app.NewStaticComponent(`
		<a id="number" href="/items/%37">Number</a>
		<a id="slug" href="/items/help?tab=about">Help</a>
	`), nil)
	a.Register("/items/{id:int}", &constrainedPrefetchScreen{body: `<h1 id="number-screen">Number</h1>`}, nil,
		app.Preload("hover"), app.InterceptFrom("/hub", app.ScreenDrawer))
	a.Register("/items/{slug}", &constrainedPrefetchScreen{body: `<h1 id="slug-screen">Help</h1>`}, nil, app.Preload("hover"))

	rt := router.New()
	uihost.New(a).Mount(rt)
	type request struct {
		uri, prefetch, intercept string
	}
	var mu sync.Mutex
	var requests []request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/items/help" || r.URL.Path == "/items/7" {
			mu.Lock()
			requests = append(requests, request{r.URL.RequestURI(), r.Header.Get("X-Gofastr-Prefetch"), r.Header.Get("X-Gofastr-Intercept")})
			mu.Unlock()
		}
		rt.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	hover := func(id string) chromedp.Action[chromedp.Void] {
		return chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			var center struct{ X, Y float64 }
			if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => {
				const r = document.getElementById('`+id+`').getBoundingClientRect();
				return { X: r.x + r.width/2, Y: r.y + r.height/2 };
			})()`, &center)); err != nil {
				return err
			}
			return chromedp.Do(ctx, chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMouseMoved, X: center.X, Y: center.Y}))
		})
	}
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/hub"), chromedp.Poll[chromedp.Void](`window.__gofastr.loadedModules?.preload && window.__gofastr.loadedModules?.intercept`), hover("number"), hover("slug"))
	// Wait for the hover response before clicking, so a correct click can consume it.
	err := chromedp.Do(ctx, chromedp.Poll[chromedp.Void](`performance.getEntriesByName(location.origin + '/items/help?tab=about').length > 0`,
		chromedp.WithPollingTimeout(2*time.Second)))
	if err != nil {
		t.Errorf("hover did not prefetch the slug route: %v", err)
	}
	chromedptest.MustDo(t, ctx, chromedp.Click("#slug"), chromedp.WaitVisible("#slug-screen"))

	var inDrawer bool
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/hub"), chromedp.Poll[chromedp.Void](`window.__gofastr.loadedModules?.preload && window.__gofastr.loadedModules?.intercept`), chromedp.Click("#number"), chromedp.WaitVisible("#number-screen"), chromedptest.EvalInto(`!!document.querySelector('[data-cui-intercept-as="drawer"] #number-screen')`, &inDrawer))
	if !inDrawer {
		t.Error("clicking /items/%37 did not open the integer route in a drawer")
	}

	mu.Lock()
	defer mu.Unlock()
	for _, req := range requests {
		t.Logf("GET %s X-Gofastr-Prefetch=%q X-Gofastr-Intercept=%q", req.uri, req.prefetch, req.intercept)
	}
	want := request{"/items/help?tab=about", "1", ""}
	drawer := request{"/items/%37", "", "1"}
	if len(requests) != 2 || requests[0] != want || requests[1] != drawer {
		t.Errorf("browser requests = %+v, want one hover prefetch %+v and one drawer request %+v", requests, want, drawer)
	}
}

func TestStaticEnvelopeLoadsDirection(t *testing.T) {
	script, err := runtime.StaticJS()
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, script)
	})
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, request *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(request.URL.Path, "/__gofastr/runtime/"), ".js")
		module, ok := runtime.Module(name)
		if !ok {
			http.NotFound(w, request)
			return
		}
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, module)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, request *http.Request) {
		language, direction := "en", "ltr"
		if request.URL.Path == "/ar" {
			language, direction = "ar", "rtl"
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><html lang="%s" dir="%s"><head><title>Direction</title>
<script type="application/json" id="gofastr-routes">[{"path":"/","layouts":["l:site"]},{"path":"/ar","layouts":["l:site"]}]</script>
<script type="application/json" id="gofastr-behaviors">{"doc-dir":{"s":["[data-cui-dir=\"rtl\"]"]}}</script>
</head><body><div data-cui-layout="site" data-cui-layout-key="l:site" data-cui-lang="%s" data-cui-dir="%s">
<aside data-cui-outlet="l:site#aside"></aside><main data-cui-layout-slot="l:site" role="main"><p id="page">%s</p><a id="arabic" href="/ar">Arabic</a><a id="english" href="/">English</a></main>
</div><script src="/__gofastr/runtime.js"></script></body></html>`, language, direction, language, direction, language)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	ctx := chromedptest.Context(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(server.URL), chromedp.WaitVisible(chromedp.ID(`arabic`)))
	var loaded bool
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`!!window.__gofastr.loadedModules?.['doc-dir']`, &loaded))
	if loaded {
		t.Fatal("LTR boot loaded direction behavior")
	}
	chromedptest.MustDof(t, ctx, "static envelope did not switch to RTL", chromedp.Click(chromedp.ID(`arabic`)), chromedp.Poll[chromedp.Void](`document.documentElement.lang === 'ar' && document.documentElement.dir === 'rtl'`, chromedp.WithPollingTimeout(4*time.Second)))
	chromedptest.MustDof(t, ctx, "cached English page did not restore LTR", chromedp.Click(chromedp.ID(`english`)), chromedp.Poll[chromedp.Void](`document.documentElement.lang === 'en' && document.documentElement.dir === 'ltr'`, chromedp.WithPollingTimeout(4*time.Second)))
}

// TestInitialFocusSkipsHidden opens each focus-taking surface with hidden controls ahead of its first real stop:.
func TestInitialFocusSkipsHidden(t *testing.T) {
	hidden := render.HTML(`<div style="visibility:hidden"><button>Hidden</button></div>` +
		`<div style="content-visibility:hidden"><button>Skipped</button></div>` +
		`<details><summary tabindex="-1">Closed</summary><button>Closed child</button></details>` +
		`<div style="visibility:hidden"><input autofocus aria-label="Hidden autofocus"></div>`)
	for _, path := range []string{"native", "fallback"} {
		var beforeBoot []string
		if path == "fallback" {
			beforeBoot = []string{`delete Element.prototype.checkVisibility;`}
		}
		for _, surface := range []string{"widget", "intercept", "panehost"} {
			t.Run(path+"/"+surface, func(t *testing.T) {
				server := comboboxLinkSite(t, "ssr", surface, hidden)
				ctx := comboboxLinkPage(t, server, "ssr", surface, beforeBoot...)
				var initial string
				chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.trapInitialFocus`, &initial))
				if initial != "links" {
					t.Errorf("initial focus=%q, want the first visible stop links", initial)
				}
			})
		}
	}
}

func TestTrapKeepsNestedTabOrder(t *testing.T) {
	nested := headless.Disclosure(headless.DisclosureProps{
		ID: "nested", Summary: render.Text("Nested controls"), Open: true,
		Parts: headless.Parts{Attrs: headless.PartAttrs{headless.PartSummary: {"tabindex": "-1"}}},
		Content: render.Join(
			render.Tag("input", map[string]string{"id": "nested-first", "aria-label": "First"}),
			render.Tag("input", map[string]string{"id": "nested-negative", "aria-label": "Programmatic", "tabindex": " -4 "}),
			render.Tag("button", map[string]string{"id": "nested-second"}, render.Text("Second")),
		),
	}, nil)
	for _, surface := range []string{"widget", "intercept", "disclosure", "panehost"} {
		for _, position := range []string{"middle", "last", "only"} {
			t.Run(surface+"/"+position, func(t *testing.T) {
				trapKeepsNestedTabOrder(t, nested, surface, position)
			})
		}
	}
}

func trapKeepsNestedTabOrder(t *testing.T, nested render.HTML, surface, position string) {
	server := comboboxLinkSite(t, "ssr", surface, "")
	ctx := comboboxLinkPage(t, server, "ssr", surface)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`
		window.trapRoot = document.getElementById('links').closest('[data-cui-widget],[data-hui-disclosure],[data-hui-pane]') || document.getElementById('cui-intercept').lastElementChild;
		if (%q === 'only') trapRoot.querySelectorAll(__gofastr._focusSel).forEach(control => control.tabIndex = -1);
		trapRoot.insertAdjacentHTML('beforeend', %q);
		if (%q === 'middle') {
			const tail = document.createElement('button'); tail.id = 'outer-last'; tail.textContent = 'Last'; trapRoot.append(tail);
		}
	`, position, nested, position)))
	previous, next := "links", "links"
	if position == "middle" {
		next = "outer-last"
	} else if position == "only" {
		previous, next = "nested-second", "nested-first"
	}
	for _, step := range []struct {
		start   string
		reverse bool
		want    string
	}{
		{start: "nested-first", want: "nested-second"},
		{start: "nested-second", reverse: true, want: "nested-first"},
		{start: "nested-negative", want: "nested-second"},
		{start: "nested-negative", reverse: true, want: "nested-first"},
		{start: "nested-first", reverse: true, want: previous},
		{start: "nested-second", want: next},
	} {
		var focused string
		chromedptest.MustDo(t, ctx,
			focusAndTab(step.start, step.reverse),
			chromedptest.EvalInto(activeElementExpr, &focused),
		)
		if focused != step.want {
			t.Errorf("Tab from %s reverse=%t focused %q, want %s", step.start, step.reverse, focused, step.want)
		}
	}
}

// TestTrapWorksWithoutCheckVisibility runs every focus trap in a page with no Element.checkVisibility (WebKit before.
func TestTrapWorksWithoutCheckVisibility(t *testing.T) {
	for _, surface := range []string{"widget", "intercept", "disclosure", "panehost"} {
		t.Run(surface, func(t *testing.T) {
			trapWorksWithoutCheckVisibility(t, surface)
		})
	}
}

func trapWorksWithoutCheckVisibility(t *testing.T, surface string) {
	server := comboboxLinkSite(t, "ssr", surface, "")
	ctx := comboboxLinkPage(t, server, "ssr", surface)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`
		delete Element.prototype.checkVisibility;
		window.trapRoot = document.getElementById('links').closest('[data-cui-widget],[data-hui-disclosure],[data-hui-pane]') || document.getElementById('cui-intercept').lastElementChild;
		trapRoot.querySelectorAll(__gofastr._focusSel).forEach(control => control.tabIndex = -1);
		const first = document.createElement('input'); first.id = 'outer-first'; trapRoot.append(first);
		const last = document.createElement('button'); last.id = 'outer-last'; last.textContent = 'Last'; last.style.cssText = 'position:fixed;bottom:0;right:0'; trapRoot.append(last);
		const hidden = document.createElement('button'); hidden.id = 'hidden-last'; hidden.hidden = true; trapRoot.append(hidden);
		const outside = document.createElement('button'); outside.id = 'outside-afterend'; trapRoot.insertAdjacentElement('afterend', outside);
	`))
	for _, reverse := range []bool{false, true} {
		start, want := "outer-last", "outer-first"
		if reverse {
			start, want = "outer-first", "outer-last"
		}
		var focused string
		chromedptest.MustDo(t, ctx,
			focusAndTab(start, reverse),
			chromedptest.EvalInto(activeElementExpr, &focused),
		)
		if focused != want {
			t.Errorf("Tab from %s reverse=%t focused %s, want %s", start, reverse, focused, want)
		}
	}
}

func TestTrapKeepsProgrammaticFocus(t *testing.T) {
	for _, surface := range []string{"widget", "intercept", "disclosure", "panehost"} {
		t.Run(surface, func(t *testing.T) {
			trapKeepsProgrammaticFocus(t, surface)
		})
	}
}

func trapKeepsProgrammaticFocus(t *testing.T, surface string) {
	server := comboboxLinkSite(t, "ssr", surface, `<button tabindex="-1" autofocus>Programmatic focus</button>`)
	ctx := comboboxLinkPage(t, server, "ssr", surface)
	if surface == "widget" {
		var initial string
		chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`trapInitialFocus`, &initial))
		if initial != "BUTTON" {
			t.Errorf("autofocus target was not selected on open: %q", initial)
		}
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`
		window.trapRoot = document.getElementById('links').closest('[data-cui-widget],[data-hui-disclosure],[data-hui-pane]') || document.getElementById('cui-intercept').lastElementChild;
		window.trapTarget = trapRoot.querySelector('[autofocus]');
		window.trapFirst = document.createElement('input'); trapFirst.id = 'trap-first';
		window.trapLast = document.createElement('input'); trapLast.id = 'trap-last';
		trapRoot.prepend(trapFirst); trapRoot.append(trapLast);
		for (const position of ['beforebegin', 'afterend']) {
			const outside = document.createElement('button'); outside.id = 'outside-' + position;
			trapRoot.insertAdjacentElement(position, outside);
		}
	`))
	for _, tabindex := range []string{"-1", "-7", " -12 "} {
		for _, position := range []string{"before", "middle", "after"} {
			for _, reverse := range []bool{true, false} {
				tabFromProgrammaticTarget(t, ctx, tabindex, position, reverse)
			}
		}
	}
	for _, reverse := range []bool{true, false} {
		var retained bool
		chromedptest.MustDo(t, ctx,
			chromedp.Evaluate[chromedp.Void](`trapRoot.querySelectorAll(__gofastr._focusSel).forEach(control => control.tabIndex = -1); trapTarget.focus()`),
			tab(reverse),
			chromedptest.EvalInto(`document.activeElement === trapTarget`, &retained),
		)
		if !retained {
			t.Errorf("empty trap lost focus, reverse=%t", reverse)
		}
	}
}

// tabFromProgrammaticTarget gives the trap's programmatic focus target tabindex, moves it to position among the.
func tabFromProgrammaticTarget(t *testing.T, ctx context.Context, tabindex, position string, reverse bool) {
	t.Helper()
	var focused string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`
			trapTarget.setAttribute('tabindex', %q);
			if (%q === 'before') trapFirst.before(trapTarget);
			else if (%q === 'after') trapLast.after(trapTarget);
			else trapFirst.after(trapTarget);
			trapTarget.focus();
		`, tabindex, position, position)),
		tab(reverse),
		chromedptest.EvalInto(activeElementExpr, &focused),
	)
	want := "trap-first"
	if reverse && position != "middle" {
		want = "trap-last"
	} else if !reverse && position == "middle" {
		want = "links"
	}
	if focused != want {
		t.Errorf("tabindex=%q position=%s reverse=%t focused %q, want %s", tabindex, position, reverse, focused, want)
	}
}

func TestTrapSkipsUnfocusable(t *testing.T) {
	nested := headless.Disclosure(headless.DisclosureProps{
		ID: "nested", Summary: render.Text("Nested controls"), Open: true,
		Parts: headless.Parts{Attrs: headless.PartAttrs{headless.PartSummary: {"tabindex": "-1"}}},
		Content: render.Join(
			render.Tag("input", map[string]string{"id": "nested-first", "aria-label": "Nested first"}),
			render.Tag("button", map[string]string{"id": "nested-last"}, render.Text("Nested last")),
		),
	}, nil)
	for _, surface := range []string{"widget", "intercept", "disclosure", "panehost"} {
		t.Run(surface, func(t *testing.T) {
			trapSkipsUnfocusable(t, nested, surface)
		})
	}
}

func trapSkipsUnfocusable(t *testing.T, nested render.HTML, surface string) {
	server := comboboxLinkSite(t, "ssr", surface, "")
	ctx := comboboxLinkPage(t, server, "ssr", surface)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`
		window.trapRoot = document.getElementById('links').closest('[data-cui-widget],[data-hui-disclosure],[data-hui-pane]') || document.getElementById('cui-intercept').lastElementChild;
		trapRoot.querySelectorAll(__gofastr._focusSel).forEach(control => control.tabIndex = -1);
		const first = document.createElement('input'); first.id = 'outer-first'; trapRoot.append(first);
		const last = document.createElement('button'); last.id = 'outer-last'; last.textContent = 'Last'; trapRoot.append(last);
		for (const position of ['beforebegin', 'afterend']) {
			const outside = document.createElement('button'); outside.id = 'outside-' + position;
			trapRoot.insertAdjacentElement(position, outside);
		}
		document.addEventListener('keydown', event => {
			if (event.key === 'Tab') window.trapTabTrusted = event.isTrusted;
		}, true);
	`))
	// The native pass uses Element.checkVisibility; the fallback
	// pass deletes it, as WebKit before Safari 17.4 has none.
	for _, path := range []string{"native", "fallback"} {
		if path == "fallback" {
			chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`delete Element.prototype.checkVisibility`))
		}
		for _, mode := range []string{"closed", "closed-summary", "closed-second-summary", "visibility-hidden", "content-visibility-hidden", "inert", "hidden", "display-none", "closed-css-visible", "visible", "disabled-fieldset", "disabled-tabindex"} {
			// ::details-content arrived after checkVisibility in every
			// engine, so no browser on the fallback path can show it.
			if path == "fallback" && mode == "closed-css-visible" {
				continue
			}
			for _, position := range []string{"first", "last"} {
				t.Run(path+"/"+mode+"/"+position, func(t *testing.T) {
					trapSkipsUnfocusableMode(t, ctx, nested, mode, position)
				})
			}
		}
	}
}

// trapSkipsUnfocusableMode puts nested at position in the trap, makes its panel unfocusable as mode says, and checks.
func trapSkipsUnfocusableMode(t *testing.T, ctx context.Context, nested render.HTML, mode, position string) {
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`{
		document.getElementById('nested')?.remove(); document.getElementById('nested-style')?.remove();
		trapRoot.insertAdjacentHTML(%q === 'first' ? 'afterbegin' : 'beforeend', %q);
		const nested = document.getElementById('nested'), panel = nested.querySelector('summary').nextElementSibling;
		const mode = %q;
		if (mode.startsWith('closed')) nested.open = false;
		if (mode === 'closed-summary') { const summary = nested.querySelector('summary'); summary.removeAttribute('tabindex'); summary.id = 'nested-summary'; }
		// Only a closed details' first summary is drawn; a later one keeps its box.
		if (mode === 'closed-second-summary') { const second = document.createElement('summary'); second.tabIndex = 0; second.textContent = 'Second'; nested.querySelector('summary').after(second); }
		if (mode === 'visibility-hidden') panel.style.visibility = 'hidden';
		if (mode === 'content-visibility-hidden') panel.style.contentVisibility = 'hidden';
		if (mode === 'inert') panel.inert = true;
		if (mode === 'hidden') panel.hidden = true;
		if (mode === 'display-none') panel.style.display = 'none';
		if (mode === 'closed-css-visible') {
			const style = document.createElement('style'); style.id = 'nested-style';
			style.textContent = '#nested::details-content { content-visibility:visible !important; }'; document.head.append(style);
		}
		if (mode === 'disabled-fieldset') {
			const fieldset = document.createElement('fieldset'); fieldset.disabled = true;
			fieldset.append(...panel.children); panel.append(fieldset);
		}
		if (mode === 'disabled-tabindex') panel.querySelectorAll('input,button').forEach(control => { control.disabled = true; control.tabIndex = 0; });
	}`, position, nested, mode)))
	first, last := "outer-first", "outer-last"
	if mode == "visible" || mode == "closed-css-visible" {
		if position == "first" {
			first = "nested-first"
		} else {
			last = "nested-last"
		}
	}
	if mode == "closed-summary" {
		if position == "first" {
			first = "nested-summary"
		} else {
			last = "nested-summary"
		}
	}
	for _, reverse := range []bool{true, false} {
		start, want := last, first
		if reverse {
			start, want = first, last
		}
		var state struct {
			Focused string
			Trusted bool
		}
		chromedptest.MustDo(t, ctx,
			focusAndTab(start, reverse),
			chromedptest.EvalInto(`({Focused: document.activeElement.id || document.activeElement.tagName, Trusted: trapTabTrusted})`, &state),
		)
		if state.Focused != want || !state.Trusted {
			t.Errorf("Tab from %s reverse=%t: %+v, want trusted focus on %s", start, reverse, state, want)
		}
	}
}
