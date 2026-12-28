package dev_test

import (
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"html"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	uihtml "github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/dev"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/DonaldMurillo/gofastr/internal/devmode"
)

func req(t testing.TB, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

func chk(t testing.TB, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Errorf(format, args...)
	}
}

func waitCh(t *testing.T, ch <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(15 * time.Second):
		t.Fatal(msg)
	}
}

func serveGet(r *router.Router, path string, ctx context.Context) *httptest.ResponseRecorder {
	r0 := httptest.NewRequest(http.MethodGet, path, nil)
	if ctx != nil {
		r0 = r0.WithContext(ctx)
	}
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, r0)
	return rr
}

// --- Live reload registration & SSE unit tests ---

func TestEnabledMatrix(t *testing.T) {
	keys := []string{"GOFASTR_DEV", "GOFASTR_ENV", "GOFASTR_DEV_LIVERELOAD"}
	for _, tc := range []struct {
		name   string
		env    map[string]string
		wantOn bool
	}{
		{"default off", nil, false},
		{"dev set, prod env => off", map[string]string{"GOFASTR_DEV": "1", "GOFASTR_ENV": "production"}, false},
		{"dev set, prod (uppercase) => off", map[string]string{"GOFASTR_DEV": "1", "GOFASTR_ENV": "PRODUCTION"}, false},
		{"dev set, prod abbrev => off", map[string]string{"GOFASTR_DEV": "1", "GOFASTR_ENV": "prod"}, false},
		{"dev set, live alias => off", map[string]string{"GOFASTR_DEV": "1", "GOFASTR_ENV": "live"}, false},
		{"dev set, staging alias => off", map[string]string{"GOFASTR_DEV": "1", "GOFASTR_ENV": "staging"}, false},
		{"dev set, non-prod => on", map[string]string{"GOFASTR_DEV": "1"}, true},
		{"dev=true => on", map[string]string{"GOFASTR_DEV": "true"}, true},
		{"dev=0 => off", map[string]string{"GOFASTR_DEV": "0"}, false},
		{"dev=false => off (must use ParseBool semantics)", map[string]string{"GOFASTR_DEV": "false"}, false},
		{"dev=no => off (must use ParseBool semantics)", map[string]string{"GOFASTR_DEV": "no"}, false},
		{"dev set, opt-out via _LIVERELOAD=0 => off", map[string]string{"GOFASTR_DEV": "1", "GOFASTR_DEV_LIVERELOAD": "0"}, false},
		{"dev set, _LIVERELOAD=1 explicit => on", map[string]string{"GOFASTR_DEV": "1", "GOFASTR_DEV_LIVERELOAD": "1"}, true},
		{"no dev, _LIVERELOAD=1 alone => off", map[string]string{"GOFASTR_DEV_LIVERELOAD": "1"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, k := range keys {
				t.Setenv(k, tc.env[k])
			}
			req(t, dev.LiveReloadEnabled() == tc.wantOn, "got %v want %v", dev.LiveReloadEnabled(), tc.wantOn)
		})
	}
}

func TestRegisterServesScript(t *testing.T) {
	r := router.New()
	dev.RegisterLiveReload(r)
	rr := serveGet(r, dev.LiveReloadScriptURL, nil)
	req(t, rr.Code == http.StatusOK, "status=%d", rr.Code)
	chk(t, rr.Result().Header.Get("Cache-Control") == "no-store", "cc=%q", rr.Result().Header.Get("Cache-Control"))
	req(t, strings.Contains(rr.Result().Header.Get("Content-Type"), "javascript"), "ct=%q", rr.Result().Header.Get("Content-Type"))
	body := rr.Body.String()
	req(t, strings.Contains(body, "EventSource") && strings.Contains(body, "location.reload"), "script missing tokens")
}

func TestResponsesNameTheirBuild(t *testing.T) {
	r := router.New()
	dev.RegisterLiveReload(r)
	r.Get("/", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Header().Add("Server-Timing", "db;dur=3") }))
	page := func() string { return strings.Join(serveGet(r, "/", nil).Header().Values("Server-Timing"), ", ") }
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, id, _ := strings.Cut(serveGet(r, dev.LiveReloadStreamURL, ctx).Body.String(), "event: ready\ndata: ")
	id, _, _ = strings.Cut(id, "\n")
	chk(t, id != "" && page() == `gofastr-build;desc="`+id+`", db;dur=3`, "Server-Timing=%q id=%q", page(), id)
	dev.WithdrawLiveReload(r)
	chk(t, page() == "db;dur=3", "after withdraw=%q", page())
}

func TestSwapHasItsOwnOptOut(t *testing.T) {
	for env, want := range map[string]string{"": "true", "0": "false", "false": "false", "1": "true", "nope": "true"} {
		t.Setenv("GOFASTR_DEV_SWAP", env)
		r := router.New()
		dev.RegisterLiveReload(r)
		chk(t, strings.Contains(serveGet(r, dev.LiveReloadScriptURL, nil).Body.String(), "liveReload("+want+");"), "env=%q want %s", env, want)
	}
}

func TestRegisterSSEReadyEvent(t *testing.T) {
	r := router.New()
	dev.RegisterLiveReload(r)
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	rr := serveGet(r, dev.LiveReloadStreamURL, ctx)
	req(t, strings.Contains(rr.Header().Get("Content-Type"), "text/event-stream") && strings.Contains(rr.Body.String(), "event: ready"), "ct=%q body=%q", rr.Header().Get("Content-Type"), rr.Body)
}

func TestRegisterIsIdempotent(t *testing.T) {
	r := router.New()
	dev.RegisterLiveReload(r)
	dev.RegisterLiveReload(r)
	rr := serveGet(r, dev.LiveReloadScriptURL, nil)
	req(t, rr.Code == http.StatusOK, "status=%d", rr.Code)
	_, _ = io.Copy(io.Discard, rr.Body)
}

func TestRegisterSkipsWhenRoutePreExists(t *testing.T) {
	r := router.New()
	r.Get(dev.LiveReloadScriptURL, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }))
	dev.RegisterLiveReload(r)
	req(t, serveGet(r, dev.LiveReloadScriptURL, nil).Code == http.StatusTeapot, "host route clobbered")
}

type countingErrWriter struct {
	hdr                            http.Header
	status                         int
	writeCount, errCount, failFrom atomic.Int32
}

func (e *countingErrWriter) Header() http.Header {
	if e.hdr == nil {
		e.hdr = http.Header{}
	}
	return e.hdr
}
func (e *countingErrWriter) WriteHeader(code int) { e.status = code }
func (e *countingErrWriter) Write(p []byte) (int, error) {
	if t := e.failFrom.Load(); t > 0 && e.writeCount.Add(1) >= t {
		e.errCount.Add(1)
		return 0, io.ErrClosedPipe
	}
	if e.failFrom.Load() == 0 {
		e.writeCount.Add(1)
	}
	return len(p), nil
}
func (e *countingErrWriter) Flush() {}

func TestSSEBailsOnHeartbeatWriteError(t *testing.T) {
	defer dev.SetHeartbeatIntervalForTest(t, 20*time.Millisecond)()
	r := router.New()
	dev.RegisterLiveReload(r)
	rw := &countingErrWriter{}
	done := make(chan struct{})
	go func() {
		r.ServeHTTP(rw, httptest.NewRequest(http.MethodGet, dev.LiveReloadStreamURL, nil))
		close(done)
	}()
	time.Sleep(5 * time.Millisecond)
	rw.failFrom.Store(rw.writeCount.Load() + 1)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("did not return; writes=%d", rw.writeCount.Load())
	}
	req(t, rw.writeCount.Load() >= 2 && rw.errCount.Load() > 0, "writes=%d errs=%d", rw.writeCount.Load(), rw.errCount.Load())
}

func TestWithdrawReportsHostRoute(t *testing.T) {
	req(t, dev.WithdrawLiveReload(router.New()) == dev.NotRegistered, "bare router")
	ours := router.New()
	dev.RegisterLiveReload(ours)
	req(t, dev.WithdrawLiveReload(ours) == dev.Withdrawn, "installed stream")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	req(t, serveGet(ours, dev.LiveReloadStreamURL, ctx).Code == http.StatusNotFound, "withdrawn stream still up")

	host := router.New()
	host.Get(dev.LiveReloadStreamURL, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }))
	dev.RegisterLiveReload(host)
	req(t, dev.WithdrawLiveReload(host) == dev.HostOwned && serveGet(host, dev.LiveReloadStreamURL, nil).Code == http.StatusTeapot, "host stream")
}

// --- Hot-swap fixture & harness ---

var swapPanelPad atomic.Value

var swapPanel = registry.RegisterStyle("swap-panel", func(t style.Theme) string {
	pad, _ := swapPanelPad.Load().(string)
	return style.NewComponentSheet("swap-panel", t).Rule("&").Set("padding-left", pad).End().MustBuild()
})

type swapBuild struct {
	greeting, lead, card, modal, tip, poll, primary, pad, js, site, data string
	rows, routes                                                         []string
	extra, elsewhere, shut, stuck, over, late, pwa                       bool
	inModal, raw                                                         func() string
	qty, status                                                          int
	renders                                                              *atomic.Int64
	css                                                                  func(http.ResponseWriter) bool
	redirect, title, head, patience, panel, shell                        string
	header                                                               http.Header
	mount                                                                func(*router.Router)
	files                                                                map[string]string
}

func fixed(markup string) func() string { return func() string { return markup } }

func (b swapBuild) usesDefaultRegistry() bool {
	return b.pad == "11px" && b.panel == "" && !b.extra && !b.stuck && !b.shut && b.inModal == nil && b.modal == "first note"
}

var (
	defaultQuickDef      *widget.Definition
	registryModeMu       sync.Mutex
	sharedRegistryOwners = map[string]int{}
	customRegistryOwners = map[string]int{}
)

func (b swapBuild) handler(t *testing.T) http.Handler { return b.handlerWith(t, false) }

func findConflictingOwner(me string, owners ...map[string]int) string {
	for _, m := range owners {
		for other := range m {
			if other != me && !strings.HasPrefix(me, other+"/") && !strings.HasPrefix(other, me+"/") {
				return other
			}
		}
	}
	return ""
}

func claimRegistryMode(t *testing.T, custom bool) {
	t.Helper()
	me := t.Name()
	registryModeMu.Lock()
	ours, label := sharedRegistryOwners, "shared widget registry"
	conflict := findConflictingOwner(me, customRegistryOwners)
	if custom {
		ours, label = customRegistryOwners, "custom widget registry"
		conflict = findConflictingOwner(me, sharedRegistryOwners, customRegistryOwners)
	}
	if conflict == "" {
		ours[me]++
	}
	registryModeMu.Unlock()
	req(t, conflict == "", "%s entered by %s while %s is active; keep custom-widget tests serial", label, me, conflict)
	t.Cleanup(func() {
		registryModeMu.Lock()
		if ours[me] <= 1 {
			delete(ours, me)
		} else {
			ours[me]--
		}
		registryModeMu.Unlock()
	})
}

func (b swapBuild) handlerWith(t *testing.T, forceCustom bool) http.Handler {
	t.Helper()
	rt := router.New()
	dev.RegisterLiveReload(rt)
	rt.Get("/extra.js", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = fmt.Fprint(w, b.js)
	}))
	rt.Get("/site.css", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css")
		_, _ = fmt.Fprint(w, b.site)
	}))
	if !forceCustom && b.usesDefaultRegistry() {
		claimRegistryMode(t, false)
		widget.MountShared(rt, defaultQuickDef)
	} else {
		claimRegistryMode(t, true)
		widget.IsolateForTest(t)
		prevPad := swapPanelPad.Load()
		swapPanelPad.Store(b.pad)
		t.Cleanup(func() { swapPanelPad.Store(prevPad) })
		b.mountWidgets(rt)
	}
	if b.mount != nil {
		b.mount(rt)
	}
	opts := []uihost.Option{uihost.WithExtraScripts("/extra.js")}
	if b.pwa {
		opts = append(opts, uihost.WithPWA(uihost.PWAConfig{Name: "Swap"}))
	}
	uihost.New(b.app(), opts...).Mount(rt)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { b.serve(w, r, rt) })
}

func (b swapBuild) app() *app.App {
	th := theme.Default()
	if b.primary != "" {
		th.Colors.Primary = style.Color{Name: "primary", Value: b.primary}
	}
	application := app.NewApp("Swap").WithTheme(th)
	home := app.NewScreen("/", app.NewContextComponent(func(context.Context) render.HTML { return b.home() })).WithTitle(cmp.Or(b.title, "Home")).WithDescription("h")
	application.RegisterScreen(home, nil)
	other := app.NewScreen("/other", app.NewStaticComponent(b.other())).WithTitle("Other").WithDescription("o")
	if b.over {
		app.InterceptFrom("/", app.ScreenDrawer)(other)
	}
	if b.shell != "" {
		b.attachShell(application, home, other)
	}
	application.RegisterScreen(other, nil)
	for _, path := range b.routes {
		application.RegisterScreen(app.NewScreen(path, app.NewStaticComponent(b.other())).WithTitle("More").WithDescription("m"), nil)
	}
	return application
}

func (b swapBuild) attachShell(application *app.App, home, other *app.Screen) {
	aside := app.NewOutlet("aside")
	late := app.NewOutlet("late", app.OutletOptions{Deferred: b.late, Loading: &app.Loading{Show: app.LoadingComponent(render.Raw(`<p>loading</p>`))}})
	application.SetDefaultLayout(b.layout(aside, late))
	for path, screen := range map[string]*app.Screen{"home": home, "other": other} {
		screen.Fill(late, app.NewContextComponent(func(ctx context.Context) render.HTML {
			if app.RequestFromContext(ctx).Header.Get("X-Gofastr-Part") != "" {
				time.Sleep(600 * time.Millisecond)
			}
			return render.Raw(`<p id="late">` + b.shell + ` late ` + path + `</p>`)
		}))
	}
	home.Fill(aside, app.NewStaticComponent(render.Raw(`<p id="aside">about home</p>`)))
	other.Fill(aside, app.NewStaticComponent(render.Raw(`<p id="aside">about other</p>`)))
}

func (b swapBuild) layout(aside, late *app.Outlet) *app.Layout {
	return app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{aside, late}}, func(ctx context.Context, l *app.LayoutTree) render.HTML {
		menu := `<nav id="menu">`
		for _, path := range []string{"/", "/other"} {
			open := ""
			if store.Route.Path.Value(ctx) == path {
				open = " open"
			}
			menu += `<details` + open + `><summary>` + path + `</summary></details>`
		}
		return render.Join(render.Raw(menu+`</nav>`), l.Primary(), l.Place(aside), l.Place(late), render.Raw(`<footer id="foot">`+b.shell+`</footer>`))
	})
}

func (b swapBuild) mountWidgets(rt *router.Router) {
	quick := preset.Modal("quick").Hidden().LabelledBy("quick-title").Pages("/").Slot("body", app.NewContextComponent(func(context.Context) render.HTML { return b.quick() })).Build()
	quick.CloseOnClickOutside = !b.stuck
	widget.Mount(rt, &quick)
	if b.panel != "" {
		side := preset.FloatingPanel("side").Pages("/", "/other").Slot("body", app.NewStaticComponent(render.Raw(`<p id="side-note">`+b.panel+`</p>`))).Build()
		side.Hidden = b.shut
		widget.Mount(rt, &side)
	}
	if b.extra {
		on := "/"
		if b.elsewhere {
			on = "/other"
		}
		second := preset.Modal("second").Hidden().LabelledBy("second-title").Pages(on).Slot("body", app.NewStaticComponent(render.Raw(`<h2 id="second-title">Second</h2>`))).Build()
		widget.Mount(rt, &second)
	}
}

func (b swapBuild) serve(w http.ResponseWriter, r *http.Request, rt http.Handler) {
	if b.css != nil && strings.HasSuffix(r.URL.Path, "/app.css") && b.css(w) {
		return
	}
	body, isFile := b.files[r.URL.Path]
	switch {
	case r.URL.Path == "/":
		b.serveHome(w, r, rt)
	case isFile:
		w.Header().Set("ETag", fmt.Sprintf(`"%x"`, sha256.Sum256([]byte(body))))
		http.ServeContent(w, r, r.URL.Path, time.Time{}, strings.NewReader(body))
	case b.patience != "" && r.URL.Path == dev.LiveReloadScriptURL:
		b.serveImpatient(w, r, rt)
	default:
		rt.ServeHTTP(w, r)
	}
}

func (b swapBuild) serveHome(w http.ResponseWriter, r *http.Request, next http.Handler) {
	if b.redirect != "" {
		http.Redirect(w, r, b.redirect, http.StatusFound)
		return
	}
	if b.status != 0 {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(b.status)
		_, _ = fmt.Fprint(w, `<!doctype html><h1 id="failed">refused</h1>`)
		return
	}
	rec := httptest.NewRecorder()
	next.ServeHTTP(rec, r)
	rec.Header().Del("Content-Length")
	maps.Copy(w.Header(), rec.Header())
	maps.Copy(w.Header(), b.header)
	w.WriteHeader(rec.Code)
	_, _ = fmt.Fprint(w, strings.Replace(rec.Body.String(), "</head>", b.head+"</head>", 1))
}

func (b swapBuild) serveImpatient(w http.ResponseWriter, r *http.Request, next http.Handler) {
	rec := httptest.NewRecorder()
	next.ServeHTTP(rec, r)
	js := rec.Body.String()
	if strings.Count(js, "10000") != 1 {
		panic("livereload.js no longer waits 10000 ms for a stylesheet")
	}
	w.Header().Set("Content-Type", "text/javascript")
	_, _ = fmt.Fprint(w, strings.Replace(js, "10000", b.patience, 1))
}

func (b swapBuild) home() render.HTML {
	rows := make([]render.HTML, len(b.rows))
	for i, row := range b.rows {
		rows[i] = render.Raw(fmt.Sprintf(`<li class="row"><span>%s</span><form action="/save" title="%s"><input name="%s" aria-label="%s"></form></li>`, row, b.tip, row, row))
	}
	parts := []render.HTML{
		render.Raw(`<h1>Home</h1><p id="greeting" class="` + b.lead + `">` + html.EscapeString(b.greeting) + `</p>`),
		render.Raw(`<p><label for="note">Note</label> <input id="note" name="note"></p><p id="clock" role="timer">now</p>`),
		render.Raw(fmt.Sprintf(`<p id="qty">Quantity: %d</p>`, b.qty)),
		ui.CodeBlock(ui.CodeBlockConfig{Code: "go run .", Language: "shell"}),
		ui.AvatarGroup(ui.AvatarGroupConfig{ShowNames: true, Avatars: []ui.AvatarConfig{{Name: "Ann Lee"}, {Name: "Bo Diaz"}}}),
		render.Raw(`<script type="application/json" id="opts">{"size":"` + b.data + `"}</script><ul id="rows">` + string(render.Join(rows...)) + `</ul>`),
		interactive.OpenOnClick(ui.Button(ui.ButtonConfig{Label: "Open", ID: "open"}), "quick"),
		uihtml.Link(uihtml.LinkConfig{ID: "to-other", Href: "/other", Text: "Other"}),
	}
	if b.extra {
		parts = append(parts, interactive.OpenOnClick(ui.Button(ui.ButtonConfig{Label: "More", ID: "open-second"}), "second"))
	}
	if b.site != "" {
		parts = append(parts, render.Raw(`<link rel="stylesheet" href="/site.css">`))
	}
	if b.renders != nil {
		parts = append(parts, render.Raw(fmt.Sprintf(`<p id="renders">Render %d</p>`, b.renders.Add(1))))
	}
	if b.card != "" {
		parts = append(parts, ui.Card(ui.CardConfig{Heading: b.card}, render.Raw(`<p id="card-body">New</p>`)))
	}
	if b.poll != "" {
		parts = append(parts, render.Raw(`<div id="feed" data-cui-poll="60s" data-cui-poll-src="/feed"><span>`+b.poll+`</span></div>`))
	}
	if b.raw != nil {
		parts = append(parts, render.Raw(b.raw()))
	}
	return render.Join(parts...)
}

func (b swapBuild) other() render.HTML {
	return render.Join(
		render.Raw(`<h1>Other</h1><p id="greeting">`+html.EscapeString(b.greeting)+`</p><p><label for="note">Note</label> <input id="note"></p>`),
		swapPanel.WrapHTML(render.Raw(`<div id="panel">panel</div>`)),
	)
}

func (b swapBuild) quick() render.HTML {
	more := ""
	if b.inModal != nil {
		more = b.inModal()
	}
	return render.Join(
		render.Raw(more+`<h2 id="quick-title">Quick</h2><p id="quick-note">`+html.EscapeString(b.modal)+`</p><p><label for="quick-in">Name</label> <input id="quick-in"></p>`),
		swapPanel.WrapHTML(render.Raw(`<div id="quick-panel">panel</div>`)),
	)
}

type swapSite struct {
	t              *testing.T
	srv            *httptest.Server
	cur            atomic.Pointer[http.Handler]
	ctx            context.Context
	customRegistry bool
}

func TestMain(m *testing.M) {
	_ = os.Setenv("GOFASTR_DEV", "1")
	for _, k := range []string{"GOFASTR_ENV", "GOFASTR_DEV_LIVERELOAD", "GOFASTR_DEV_SWAP", "GOFASTR_DEV_LAYOUT", "GOFASTR_DEV_MCP"} {
		_ = os.Setenv(k, "")
	}
	swapPanelPad.Store("11px")
	q := preset.Modal("quick").Hidden().LabelledBy("quick-title").Pages("/").Slot("body", app.NewStaticComponent(firstBuild().quick())).Build()
	defaultQuickDef = &q
	widget.Mount(router.New(), defaultQuickDef)
	os.Exit(m.Run())
}

func devEnv(t *testing.T) {
	t.Helper()
	if os.Getenv("GOFASTR_DEV") == "1" && os.Getenv("GOFASTR_ENV") == "" && os.Getenv("GOFASTR_DEV_LIVERELOAD") == "" && os.Getenv("GOFASTR_DEV_SWAP") == "" {
		return
	}
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_ENV", "")
	t.Setenv("GOFASTR_DEV_LIVERELOAD", "")
}

func newBrowserServer(t *testing.T, h http.Handler) (*httptest.Server, context.Context) {
	t.Helper()
	path := chromedptest.BrowserPath(t)
	srv := httptest.NewServer(h)
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	return srv, chromedptest.Context(t, chromedptest.AllocatorOptions(chromedp.ExecPath(path)))
}

func newSwapSite(t *testing.T, b swapBuild) *swapSite {
	t.Helper()
	devEnv(t)
	s := newSwapSiteRaw(t, b)
	s.mark()
	return s
}

func newSwapSiteRaw(t *testing.T, b swapBuild) *swapSite {
	t.Helper()
	s := &swapSite{t: t, customRegistry: !b.usesDefaultRegistry()}
	s.srv, s.ctx = newBrowserServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { (*s.cur.Load()).ServeHTTP(w, r) }))
	s.serve(b.handlerWith(t, s.customRegistry))
	s.do("open the page", chromedp.Navigate(s.srv.URL+"/"), chromedp.WaitReady(chromedp.CSS("#greeting")))
	return s
}

func (s *swapSite) serve(h http.Handler) { s.cur.Store(&h); s.srv.CloseClientConnections() }

func (s *swapSite) do(what string, actions ...chromedp.Action[chromedp.Void]) {
	s.t.Helper()
	chromedptest.MustDof(s.t, s.ctx, what, actions...)
}

func (s *swapSite) js(expr string) { s.t.Helper(); s.do(expr, chromedp.Evaluate[chromedp.Void](expr)) }

func (s *swapSite) sleep(ms int) {
	s.t.Helper()
	s.do("wait", chromedp.Sleep(time.Duration(ms)*time.Millisecond))
}

func (s *swapSite) openQuick() {
	s.t.Helper()
	s.do("open the modal", chromedp.Click(chromedp.CSS("#open")), chromedp.WaitVisible(chromedp.CSS("#quick-in")))
	s.wait(`document.activeElement.id === 'quick-in'`)
}

func (s *swapSite) openOther(click bool) {
	s.t.Helper()
	if click {
		s.do("follow the link", chromedp.Click(chromedp.CSS("#to-other")), chromedp.WaitVisible(chromedp.CSS("#panel")))
	} else {
		s.do("open the other page", chromedp.Navigate(s.srv.URL+"/other"), chromedp.WaitVisible(chromedp.CSS("#panel")))
	}
}

func (s *swapSite) wait(expr string) {
	s.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		var ok bool
		err := chromedp.Do(s.ctx, chromedptest.EvalInto(`!!(`+expr+`)`, &ok))
		if ok && err == nil {
			return
		}
		if time.Now().After(deadline) {
			var state string
			_ = chromedp.Do(s.ctx, chromedptest.EvalInto(`JSON.stringify({reason: window.__gofastrLiveReload?.reason, kept: window.__kept, body: document.body.innerText.slice(0, 600)})`, &state))
			s.t.Fatalf("waiting for %s: %v\npage: %s", expr, err, state)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (s *swapSite) eval(expr string) string {
	s.t.Helper()
	var got string
	s.do(expr, chromedptest.EvalInto(`String(`+expr+`)`, &got))
	return got
}

func (s *swapSite) want(expr, want string) {
	s.t.Helper()
	if got := s.eval(expr); got != want {
		s.t.Errorf("%s = %q, want %q", expr, got, want)
	}
}

func (s *swapSite) mark() {
	s.t.Helper()
	s.wait(`window.__gofastrLiveReload?.ready`)
	s.js(`window.__kept = true`)
}

func (s *swapSite) deploy(b swapBuild) {
	s.t.Helper()
	if !b.usesDefaultRegistry() {
		s.customRegistry = true
	}
	s.serve(b.handlerWith(s.t, s.customRegistry))
}

func (s *swapSite) swapTo(b swapBuild) {
	s.t.Helper()
	was := s.eval(`window.__gofastrLiveReload.build`)
	s.deploy(b)
	s.wait(`window.__gofastrLiveReload?.ready && window.__gofastrLiveReload.build !== '` + was + `'`)
	req(s.t, s.eval(`window.__kept`) == "true", "reloaded: %s", s.eval(`window.__gofastrLiveReload.reason`))
}

func (s *swapSite) reloadTo(b swapBuild, reason string) {
	s.t.Helper()
	s.deploy(b)
	s.wait(`document.readyState === 'complete' && !window.__kept`)
	got := s.eval(`window.__gofastrLiveReload.reason`)
	chk(s.t, strings.Contains(got, reason), "reloaded because %q, want %q", got, reason)
}

func firstBuild() swapBuild {
	return swapBuild{greeting: "hello", lead: "lead", rows: []string{"ann", "bob", "cid"}, modal: "first note", tip: "one", pad: "11px", js: "window.__extra = 1;"}
}

const (
	paint      = `getComputedStyle(document.querySelector('#open')).backgroundColor`
	rootSheets = `[...document.styleSheets].filter((s) => [...s.cssRules].some((r) => r.selectorText === ':root')).length`
	panelPad   = `getComputedStyle(document.querySelector('#panel').closest('[data-cui-comp]')).paddingLeft`
	quickPad   = `getComputedStyle(document.querySelector('#quick-panel').closest('[data-cui-comp]')).paddingLeft`
	greetText  = `document.querySelector('#greeting').textContent`
)

func heldBuild(phase, output string) http.Handler {
	id := fmt.Sprintf("gofastr-dev-hold-%d", time.Now().UnixNano())
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == dev.LiveReloadStreamURL {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "event: ready\ndata: %s\n\n", id)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		w.Header().Set("X-Gofastr-Dev", phase)
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = fmt.Fprintf(w, `<!doctype html><title>x</title><main><h1>Build failed</h1><p>fix it</p><pre>%s</pre></main>`, html.EscapeString(output))
	})
}

// --- Core hot-swap tests ---

func TestHotSwapKeepsThePage(t *testing.T) {
	b := firstBuild()
	s := newSwapSite(t, b)
	s.do("type", chromedp.SendKeys(chromedp.CSS("#note"), "half a thought"), chromedp.SendKeys(chromedp.CSS(`input[name="cid"]`), "row text"))
	s.js(`window.__nodes = [...document.querySelectorAll('main *')]`)

	t.Run("nothing changed", func(t *testing.T) {
		s.swapTo(b)
		s.want(`window.__nodes.every((n) => n.isConnected) && document.querySelectorAll('main *').length === window.__nodes.length`, "true")
	})
	t.Run("text", func(t *testing.T) { b.greeting = "hello again"; s.swapTo(b); s.want(greetText, "hello again") })
	t.Run("a theme token", func(t *testing.T) {
		b.primary = "#b00020"
		s.swapTo(b)
		s.wait(paint + ` === 'rgb(176, 0, 32)'`)
		s.want(rootSheets, "1")
	})
	t.Run("a component new to the page", func(t *testing.T) {
		b.card = "Card"
		s.swapTo(b)
		s.want(`document.querySelector('#card-body').textContent`, "New")
		s.want(`getComputedStyle(document.querySelector('#card-body').closest('[data-cui-comp="ui-card"]')).borderTopStyle`, "solid")
	})
	t.Run("list rows and an attribute", func(t *testing.T) {
		b.rows, b.tip = []string{"abe", "ann", "cid", "dee"}, "two"
		s.swapTo(b)
		s.want(`[...document.querySelectorAll('#rows span')].map((e) => e.textContent).join()`, "abe,ann,cid,dee")
		s.want(`[...document.querySelectorAll('#rows form')].every((f) => f.title === 'two')`, "true")
	})
	t.Run("a dialog new to the page", func(t *testing.T) {
		b.extra = true
		s.swapTo(b)
		s.do("open", chromedp.Evaluate[chromedp.Void](`document.querySelector('#open-second').click()`), chromedp.WaitVisible(chromedp.CSS("#second-title")))
		s.js(`window.__gofastr.closeWidget('second')`)
		s.wait(`!document.querySelector('#second-title')`)
		s.do("focus row", chromedp.Focus(chromedp.CSS(`input[name="cid"]`)))
	})
	s.want(`document.querySelector('#note').value`, "half a thought")
	s.want(`document.querySelector('input[name="cid"]').value`, "row text")
	s.want(`document.activeElement.name`, "cid")
}

func TestHotSwapReachesAnOpenModal(t *testing.T) {
	b := firstBuild()
	s := newSwapSite(t, b)
	s.openQuick()
	s.do("type", chromedp.SendKeys(chromedp.CSS("#quick-in"), "Ada"))
	kept := func() {
		t.Helper()
		s.want(`document.querySelector('#quick-in').closest('dialog').matches(':modal')`, "true")
		s.want(`document.querySelector('#quick-in').value + '/' + document.activeElement.id`, "Ada/quick-in")
	}
	b.modal, b.greeting, b.pad, b.primary = "second note", "changed behind it", "44px", "#b00044"
	s.swapTo(b)
	s.want(quickPad, "44px")
	s.want(`document.querySelector('#quick-note').textContent`, "second note")
	s.want(greetText, "changed behind it")
	kept()

	s.serve(heldBuild("build-failed", "boom.go:3:1: <undefined>: x"))
	s.wait(`document.querySelector('fui-dev-failure')?.shadowRoot.querySelector('pre')?.textContent.includes('boom.go:3:1: <undefined>')`)
	kept()
	s.want(`(() => { const el = document.querySelector('fui-dev-failure'), r = el.getBoundingClientRect(); return document.elementFromPoint(r.left + r.width / 2, r.top + 8) === el; })()`, "true")
	s.js(`window.__gofastr.closeWidget('quick')`)
	s.wait(`!document.querySelector('#quick-in') && document.querySelector('fui-dev-failure')?.matches(':popover-open')`)

	s.serve(heldBuild("building", "compiling"))
	s.sleep(700)
	s.want(`document.querySelector('fui-dev-failure').shadowRoot.querySelector('pre').textContent.includes('boom.go')`, "true")

	b.modal = "third note"
	s.swapTo(b)
	s.want(`document.querySelector('fui-dev-failure')`, "null")
	s.do("open again", chromedp.Click(chromedp.CSS("#open")), chromedp.WaitVisible(chromedp.CSS("#quick-in")))
	s.want(`document.querySelector('#quick-note').textContent`, "third note")
}

func TestHotSwapAfterAClientNavigation(t *testing.T) {
	b := firstBuild()
	s := newSwapSite(t, b)
	s.openOther(true)
	s.want(`window.__kept`, "true")
	s.mark()
	s.do("type", chromedp.SendKeys(chromedp.CSS("#note"), "kept"))
	s.want(panelPad, "11px")

	b.greeting, b.primary = "swapped", "#b00020"
	s.swapTo(b)
	s.want(greetText+` + '/' + document.querySelector('#note').value`, "swapped/kept")

	s.do("back", chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.WaitVisible(chromedp.CSS("#open")))
	s.want(greetText, "swapped")
	s.wait(paint + ` === 'rgb(176, 0, 32)'`)
	s.do("forward", chromedp.Evaluate[chromedp.Void](`history.forward()`), chromedp.WaitVisible(chromedp.CSS("#panel")))
	s.mark()

	b.pad, b.primary = "33px", "#b00021"
	s.reloadTo(b, "CSS that arrived with a page change was edited")
	s.want(panelPad, "33px")
}

func TestHotSwapAfterANavigationInALayout(t *testing.T) {
	t.Parallel()
	const fills = `document.querySelector('#aside').textContent + '/' + document.querySelector('#late')?.textContent`
	const menu = `[...document.querySelectorAll('#menu details')].map((d) => d.open).join()`
	more := func(v string) func() string {
		return fixed(`<details id="more" data-hui-disclosure><summary>More</summary><b>` + v + `</b></details>`)
	}
	for name, late := range map[string]bool{"all at once": false, "a part that comes later": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := firstBuild()
			b.shell, b.late, b.raw = "first", late, more("x")
			s := newSwapSite(t, b)
			s.openOther(true)
			s.wait(fills + ` === 'about other/first late other'`)
			s.sleep(300)
			s.mark()
			b.shell = "second"
			s.swapTo(b)
			s.want(`document.querySelector('#foot').textContent + '/' + `+fills, "second/about other/second late other")
			s.want(menu, "true,false")

			s.do("go home", chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.WaitVisible(chromedp.CSS("#open")))
			s.wait(`document.querySelector('#more > summary').getAttribute('aria-expanded') === 'false' && ` + fills + ` === 'about home/second late home'`)
			s.sleep(300)
			s.mark()
			b.raw = more("y")
			s.swapTo(b)
			s.want(`document.querySelector('#more b').textContent`, "y")
		})
	}
}

func TestHotSwapReplacesAComponentsSheet(t *testing.T) {
	b := firstBuild()
	s := newSwapSite(t, b)
	s.openOther(false)
	s.mark()
	s.want(panelPad, "11px")
	b.pad, b.primary = "33px", "#b00022"
	s.swapTo(b)
	s.want(panelPad, "33px")
}

func TestHotSwapReloadsWhatItCannotProve(t *testing.T) {
	t.Parallel()
	setText := func(id, text string) string {
		return fmt.Sprintf(`document.getElementById(%q).textContent = %q`, id, text)
	}
	for _, tc := range []struct {
		name, script, reason, check string
		edit                        func(*swapBuild)
	}{
		{"an unversioned script", "", "/extra.js changed", `window.__extra === 2`, func(b *swapBuild) { b.js = "window.__extra = 2;" }},
		{"a new route", "", "the routes, actions or runtime modules changed", `true`, func(b *swapBuild) { b.routes = []string{"/more"} }},
		{"a JSON block", "", "the data in script #opts changed", `document.querySelector('#opts').textContent.includes('large')`, func(b *swapBuild) { b.data = "large" }},
		{"text the page changed", setText("greeting", "mine"), "the page has changed the text the edit touches", greetText + ` === 'edited'`, func(b *swapBuild) { b.greeting = "edited" }},
		{"a number the page changed", setText("qty", "Quantity: 12"), "the page has changed the text the edit touches", `document.querySelector('#qty').textContent === 'Quantity: 2'`, func(b *swapBuild) { b.qty = 2 }},
		{"a number the page changed in a removed row", `document.querySelectorAll('#rows span')[1].textContent = 'row 7'`, "the page has changed what the edit removes", `document.querySelectorAll('#rows span').length === 1`, func(b *swapBuild) { b.rows = b.rows[:1] }},
		{"a stylesheet that does not load", "", "a stylesheet of the new build did not load", paint + ` === 'rgb(176, 0, 32)'`, func(b *swapBuild) {
			b.primary = "#b00020"
			var asked atomic.Bool
			b.css = func(w http.ResponseWriter) bool {
				if asked.Swap(true) {
					return false
				}
				w.WriteHeader(http.StatusInternalServerError)
				return true
			}
		}},
		{"rows the page changed", `document.querySelectorAll('#rows span')[1].textContent = 'zoe'`, "the page has changed what the edit removes", `document.querySelectorAll('#rows span').length === 1`, func(b *swapBuild) { b.rows = b.rows[:1] }},
		{"an error page", "", "", `document.querySelector('#failed') && sessionStorage.getItem('gofastr.dev.reload').includes('answers it with an error')`, func(b *swapBuild) { b.status = http.StatusInternalServerError }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := firstBuild()
			b.qty = 1
			if strings.Contains(tc.name, "row") && strings.Contains(tc.name, "number") {
				b.rows = []string{"row 1", "row 2"}
			}
			s := newSwapSite(t, b)
			if tc.script != "" {
				s.js(tc.script)
			}
			tc.edit(&b)
			if tc.name == "an error page" {
				s.serve(b.handler(t))
				s.wait(tc.check)
				return
			}
			s.reloadTo(b, tc.reason)
			s.want(tc.check, "true")
		})
	}
}

func TestHotSwapLeavesWhatThePageChangedElsewhere(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	b.poll = "10 orders"
	s := newSwapSite(t, b)
	s.js(`document.getElementById('clock').textContent = 'ticked'; document.getElementById('greeting').classList.add('is-open'); document.querySelector('#feed span').textContent = 'twelve orders'`)
	b.greeting, b.lead, b.poll = "edited", "lede", "13 orders today"
	s.swapTo(b)
	s.want(`document.querySelector('#clock').textContent`, "ticked")
	s.want(`document.querySelector('#greeting').className`, "is-open lede")
	s.want(`document.querySelector('#feed').textContent`, "13 orders today")
}

func TestHotSwapTakesANumberEveryRenderChanges(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	b.renders = new(atomic.Int64)
	s := newSwapSite(t, b)
	for _, g := range []string{"one", "two"} {
		b.greeting = g
		s.swapTo(b)
		s.want(greetText, g)
	}
	s.want(`document.querySelector('#renders').textContent`, fmt.Sprintf("Render %d", b.renders.Load()))
	s.do("leave", chromedp.Click(chromedp.CSS("#to-other")))
	s.wait(`document.querySelector('#panel') && window.__gofastrLiveReload.ready`)
	s.js(`history.back()`)
	s.wait(`document.querySelector('#renders') && window.__gofastrLiveReload.ready`)
	b.greeting = "three"
	s.swapTo(b)
	s.want(greetText, "three")
}

func TestHotSwapBesideARegionEveryRenderChanges(t *testing.T) {
	t.Parallel()
	var renders atomic.Int64
	feed := func(n int64) string {
		return fmt.Sprintf(`<div id="feed" data-cui-poll="60s" data-cui-poll-src="/feed">%s</div>`, strings.Repeat("<i>x</i>", 1+int(n%2)))
	}
	b := firstBuild()
	b.raw = func() string { return feed(renders.Add(1)) }
	s := newSwapSite(t, b)
	for _, n := range []int64{2, 3} {
		b.greeting, b.raw = fmt.Sprint("edit ", n), fixed(feed(n))
		s.swapTo(b)
		s.want(greetText, b.greeting)
	}
}

func TestHotSwapSeesDataThatChangedAfterANavigation(t *testing.T) {
	t.Parallel()
	var page atomic.Pointer[func() string]
	show := func(f func() string) { page.Store(&f) }
	who := func(n, more string) string {
		return `<p id="who" data-user-id="` + n + `">x</p>` + strings.ReplaceAll(more, "%", n)
	}
	b := firstBuild()
	show(fixed(who("ann", "")))
	b.raw = func() string { return (*page.Load())() }
	s := newSwapSite(t, b)
	s.openOther(false)
	s.mark()
	show(afterTheLoad(who("ann", ""), who("yan", "")))
	s.do("go home", chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/')`), chromedp.WaitVisible(chromedp.CSS("#open")))
	s.sleep(300)
	s.mark()
	show(fixed(who("yan", `<a id="act" href="/delete/%">Delete</a>`)))
	s.reloadTo(b, "two renders of the last build differ in p#who")
	s.wait(`document.querySelector('#act')`)
	s.want(`document.querySelector('#who').dataset.userId`, "yan")
}

func TestHotSwapSurvivesABuildThatGoesAway(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	b.site = "#greeting { padding-left: 3px }"
	s := newSwapSite(t, b)
	was := s.eval(paint)
	gone := make(chan struct{})
	b.primary, b.greeting, b.site = "#b00020", "never shown", "#greeting { padding-left: 5px }"
	b.css = func(http.ResponseWriter) bool {
		h := heldBuild("building", "")
		s.cur.Store(&h)
		close(gone)
		panic(http.ErrAbortHandler)
	}
	s.serve(b.handler(t))
	waitCh(t, gone, "the page never asked for the new app.css")
	s.sleep(500)
	s.want(paint, was)
	s.want(greetText+` + '/' + document.querySelectorAll('#cui-app-css').length`, "hello/1")

	b.css, b.primary, b.greeting = nil, "#b00021", "shown"
	s.swapTo(b)
	s.wait(paint + ` === 'rgb(176, 0, 33)'`)
	s.want(greetText, "shown")
	s.want(`getComputedStyle(document.querySelector('#greeting')).paddingLeft`, "5px")
	s.want(rootSheets, "1")
}

func (s *swapSite) cutOff(next, hold http.Handler, path string, nth int64) http.Handler {
	var asked atomic.Int64
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path || asked.Add(1) != nth {
			next.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		next.ServeHTTP(rec, r)
		body := rec.Body.Bytes()
		maps.Copy(w.Header(), rec.Header())
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(rec.Code)
		_, _ = w.Write(body[:len(body)/2])
		w.(http.Flusher).Flush()
		s.cur.Store(&hold)
		panic(http.ErrAbortHandler)
	})
}

func TestHotSwapWaitsAfterAnAnswerThatWasCutOff(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		path string
		nth  int64
		edit func(*swapBuild)
	}{
		"the page":              {"/", 1, func(*swapBuild) {}},
		"the widgets":           {"/__gofastr/widgets", 1, func(*swapBuild) {}},
		"the manifest":          {"/__gofastr/manifest.js", 1, func(b *swapBuild) { b.routes = []string{"/more"} }},
		"a script that changed": {"/extra.js", 2, func(b *swapBuild) { b.js = "window.__extra = 2;" }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := firstBuild()
			b.raw = fixed(`<input id="memo" name="memo">`)
			s := newSwapSite(t, b)
			s.do("type", chromedp.SetValue(chromedp.CSS("#memo"), "typed"))
			asked, held := make(chan struct{}), heldBuild("building", "")
			var once sync.Once
			hold := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != dev.LiveReloadStreamURL {
					once.Do(func() { close(asked) })
				}
				held.ServeHTTP(w, r)
			})
			next := b
			next.greeting = "never shown"
			tc.edit(&next)
			s.serve(s.cutOff(next.handler(t), hold, tc.path, tc.nth))
			waitCh(t, asked, tc.path+" was not cut off")
			b.greeting = "shown"
			s.swapTo(b)
			s.want(greetText+` + '/' + document.querySelector('#memo').value`, "shown/typed")
		})
	}
}

func TestHotSwapKeepsANumberTheAppsScriptSet(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	b.qty, b.js = 1, `document.querySelector('#qty').textContent = 'Quantity: 12';`
	s := newSwapSite(t, b)
	s.wait(`document.querySelector('#qty').textContent === 'Quantity: 12'`)
	b.qty = 2
	s.reloadTo(b, "the page has changed the text the edit touches")
}

func TestHotSwapOptOutReloads(t *testing.T) {
	t.Setenv("GOFASTR_DEV_SWAP", "0")
	t.Setenv("GOFASTR_DEV", "1")
	b := firstBuild()
	s := newSwapSiteRaw(t, b)
	s.wait(`window.__gofastrLiveReload?.build`)
	s.js(`window.__kept = true`)
	b.greeting = "edited"
	s.serve(b.handler(t))
	s.wait(`!window.__kept && ` + greetText + ` === 'edited' && window.__gofastrLiveReload`)
	s.want(`window.__gofastrLiveReload.reason`, "the app restarted")
}

func TestReloadsOncePerBuild(t *testing.T) {
	t.Setenv("GOFASTR_DEV_SWAP", "0")
	b := firstBuild()
	pages, stream := b.handler(t), b.handler(t)
	var loads atomic.Int32
	srv, ctx := newBrowserServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == dev.LiveReloadStreamURL {
			stream.ServeHTTP(w, r)
			return
		}
		if r.URL.Path == "/" {
			loads.Add(1)
		}
		pages.ServeHTTP(w, r)
	}))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.Sleep(1500*time.Millisecond))
	chk(t, loads.Load() == 2, "loads=%d want 2", loads.Load())
}

func TestFollowReconnectsAtOnce(t *testing.T) {
	var mu sync.Mutex
	opens := map[string]int{}
	srv, ctx := newBrowserServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			_, _ = fmt.Fprint(w, `<!doctype html><script src="/follow.js"></script>`)
		case "/follow.js":
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = fmt.Fprint(w, devmode.FollowJS+`window.seen = 0; window.downs = 0; follow('/up', (es) => es.addEventListener('ready', () => window.seen++), { down: () => window.downs++ }); follow('/refused', () => {});`)
		default:
			mu.Lock()
			opens[r.URL.Path]++
			mu.Unlock()
			if r.URL.Path != "/up" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "event: ready\ndata: 1\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}
	}))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.Poll[chromedp.Void](`window.seen === 1`))
	for n := 2; n <= 3; n++ {
		start := time.Now()
		srv.CloseClientConnections()
		chromedptest.MustDo(t, ctx, chromedp.Poll[chromedp.Void](fmt.Sprintf(`window.seen === %d && window.downs === %d`, n, n-1)))
		chk(t, time.Since(start) <= 1500*time.Millisecond, "reconnect %d took %v", n-1, time.Since(start))
	}
	chromedptest.MustDo(t, ctx, chromedp.Sleep(2200*time.Millisecond))
	mu.Lock()
	defer mu.Unlock()
	chk(t, opens["/refused"] == 1, "refused asked %d times", opens["/refused"])
}
