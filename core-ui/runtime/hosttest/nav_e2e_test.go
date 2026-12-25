package hosttest

import (
	"context"
	"fmt"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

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
