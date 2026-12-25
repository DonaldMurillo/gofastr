package uihost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"html"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	fembed "github.com/DonaldMurillo/gofastr/framework/embed"
	"github.com/DonaldMurillo/gofastr/internal/renderdiag"
)

// Preserved cross-worker fixtures and shared error/not-found/panic helpers.

type errdocPage struct{}

func (errdocPage) Render() render.HTML         { return render.Text("HOME") }
func (errdocPage) SetParams(map[string]string) {}

type statusFillComp string

func (f statusFillComp) Render() render.HTML { return render.HTML("<span>" + string(f) + "</span>") }

type adminComp struct{}

func (adminComp) Render() render.HTML { return "<p>admin secret</p>" }
func (adminComp) ScreenSEO(context.Context) SEO {
	return SEO{Description: "Admin console", Canonical: "/nfd-admin"}
}

type barcodeComp struct{ typ string }

func (c *barcodeComp) SetParams(p map[string]string) { c.typ = p["type"] }
func (c *barcodeComp) Load(context.Context) error {
	if c.typ != "qr" {
		return app.ErrNotFound
	}
	return nil
}
func (c *barcodeComp) Render() render.HTML { return "<p>barcode " + render.HTML(c.typ) + "</p>" }
func (c *barcodeComp) ScreenSEO(context.Context) SEO {
	return SEO{Description: "Barcode page", Canonical: "/barcodes/" + c.typ}
}

type panicRenderScreen struct{ msg string }

func (s panicRenderScreen) Render() render.HTML { panic(s.msg) }

type panicLoadScreen struct{}

func (*panicLoadScreen) Load(context.Context) error { panic("test: load boom") }
func (*panicLoadScreen) Render() render.HTML        { return render.Text("loaded") }

type errorLoadScreen struct{}

func (*errorLoadScreen) Load(context.Context) error { return context.DeadlineExceeded }
func (*errorLoadScreen) Render() render.HTML        { return render.Text("loaded") }

type loadBoom struct{}

func (*loadBoom) Load(context.Context) error { panic("test: screen load boom") }
func (*loadBoom) Render() render.HTML        { return render.Text("loaded") }

type loadErr struct{}

func (*loadErr) Load(context.Context) error { return context.DeadlineExceeded }
func (*loadErr) Render() render.HTML        { return render.Text("loaded") }

type rawLogHandler struct{ buf *bytes.Buffer }

func (rawLogHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h rawLogHandler) Handle(_ context.Context, r slog.Record) error {
	h.buf.WriteString("level=" + r.Level.String() + " msg=" + r.Message + "\n")
	r.Attrs(func(a slog.Attr) bool {
		h.buf.WriteString(a.Key + "=" + a.Value.String() + "\n")
		return true
	})
	return nil
}
func (h rawLogHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h rawLogHandler) WithGroup(string) slog.Handler      { return h }

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	buf := &bytes.Buffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(rawLogHandler{buf: buf}))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}

func ssrGetNoPanic(t *testing.T, tag string, ds *UIHost, path string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	var escaped any
	func() {
		defer func() { escaped = recover() }()
		ds.ServeHTTP(rec, req)
	}()
	if escaped != nil {
		t.Errorf("SECURITY: [%s] screen-side panic %v escaped ServeHTTP for GET %s", tag, escaped, path)
	}
	return rec
}

func outlet404App() *app.App {
	a := app.NewApp("nf")
	toc := app.NewOutlet("toc", app.OutletOptions{Fallback: app.FallbackNotFound})
	aside := app.NewOutlet("aside", app.OutletOptions{Default: statusFillComp("help")})
	shell := app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{toc, aside}},
		func(_ context.Context, l *app.LayoutTree) render.HTML {
			return render.Join(l.Place(toc), l.Primary(), l.Place(aside))
		})
	a.SetDefaultLayout(shell)
	a.RegisterScreen(app.NewScreen("/present", htmlComp("<p>PRESENT</p>")).Fill(toc, statusFillComp("TOC")), nil)
	a.RegisterScreen(app.NewScreen("/missing", tkStatus{htmlComp: htmlComp("<p>gone resource</p>"), code: http.StatusGone}), nil)
	return a
}

type countingScreen struct {
	loads  *atomic.Int32
	params map[string]string
}

func (c *countingScreen) Load(context.Context) error    { c.loads.Add(1); return nil }
func (c *countingScreen) SetParams(p map[string]string) { c.params = p }
func (*countingScreen) Render() render.HTML             { return render.Text("COUNTED PAGE") }

type methodFixture struct {
	ds       *UIHost
	loads    atomic.Int32
	policies atomic.Int32
}

func newMethodFixture(t *testing.T) *methodFixture {
	t.Helper()
	f := &methodFixture{}
	a := app.NewApp("method-test")
	a.SetDefaultLayout(chromeTestLayout("main", htmlComp("Header"), nil, htmlComp("Footer")))
	policy := app.PolicyFunc(func(context.Context) app.Decision {
		f.policies.Add(1)
		return decide.Allow()
	})
	a.RegisterScreen(app.NewScreen("/counted", &countingScreen{loads: &f.loads}).WithTitle("Counted").WithPolicy(policy), nil)
	a.RegisterScreen(app.NewScreen("/users/{id}", &countingScreen{loads: &f.loads}).WithTitle("User").WithPolicy(policy), nil)
	a.RegisterScreen(app.NewScreen("/docs/", htmlComp("<p>Home Page</p>")).WithTitle("Docs"), nil)
	a.Redirect("/old", "/counted")
	a.Redirect("/users/legacy", "/counted")
	f.ds = New(a)
	return f
}

func (f *methodFixture) do(t *testing.T, method, path string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	return serveReq(f.ds, req)
}

func withFailingResolver(s *app.Screen, keyName string, err error) *app.Screen {
	key := app.NewKey[string](keyName)
	return s.Resolve(key.From(func(context.Context) (string, error) { return "", err })).
		WithPolicy(app.PolicyFunc(func(ctx context.Context) app.Decision {
			_, _ = key.Get(ctx)
			return app.Decision{Kind: app.DecisionAllow}
		}))
}

// 405 path-invisible stripping & error-document session minting.

func TestMethodPagePathStripsInvisibles(t *testing.T) {
	a := app.NewApp("error-page-405")
	a.RegisterScreen(app.NewScreen("/", htmlComp("home")).WithTitle("Home"), nil)
	a.RegisterScreen(app.NewScreen("/docs/{slug}", errdocPage{}).WithTitle("Doc"), nil)
	r := router.New()
	New(a).Mount(r)
	r.Get("/gonly/{id}", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))

	for _, tc := range []struct{ name, path string }{
		{"a screen path", "/docs/a%E2%80%AEb"},
		{"another method's route", "/gonly/a%E2%80%ACb"},
	} {
		rec := serve(r, http.MethodPost, tc.path)
		wantStatus(t, rec, http.StatusMethodNotAllowed)
		body := rec.Body.String()
		wantContains(t, body, "ab")
		wantAbsent(t, body, "\u202e", "\u202c")
	}
}

func newErrdocHost() *UIHost {
	a := app.NewApp("Errdoc App")
	a.SetDefaultLayout(bareLayout("shell"))
	a.RegisterScreen(app.NewScreen("/", &errdocPage{}), nil)
	project := app.NewKey[string]("project")
	g := app.NewScreenGroup("/boom/{project}", bareLayout("project"))
	g.Resolve(project.From(func(context.Context) (string, error) { return "", errors.New("store unavailable") }))
	g.Requires(project)
	g.Screen(app.NewScreen("/boom/{project}", &errdocPage{}), nil)
	a.Router.ScreenGroup(g)
	return New(a)
}

func errdocServer(t *testing.T) (*httptest.Server, *UIHost) {
	t.Helper()
	ds := newErrdocHost()
	srv := httptest.NewServer(ds)
	t.Cleanup(srv.Close)
	return srv, ds
}

func chromeSessionID(body string) string {
	_, rest, ok := strings.Cut(body, "session=")
	if !ok {
		return ""
	}
	if j := strings.IndexAny(rest, "\"&<"); j >= 0 {
		rest = rest[:j]
	}
	if unescaped, err := url.QueryUnescape(rest); err == nil {
		return unescaped
	}
	return rest
}

func assertNoStoreSessionHeaders(t *testing.T, label string, hdr http.Header) {
	t.Helper()
	if len(hdr.Values("Set-Cookie")) == 0 {
		t.Errorf("%s: no Set-Cookie on cookie-less request", label)
	}
	wantEqual(t, hdr.Get("Cache-Control"), "no-store", label+" Cache-Control")
	wantContains(t, strings.Join(hdr.Values("Vary"), ", "), "Cookie")
}

func assertChromeMatchesCookie(t *testing.T, label string, ds *UIHost, cookies []*http.Cookie, body string) {
	t.Helper()
	sid := chromeSessionID(body)
	if sid == "" {
		return
	}
	var token string
	for _, c := range cookies {
		if c.Name == sessionCookieDevName || c.Name == sessionCookieSecureName {
			token = c.Value
		}
	}
	if id, ok := ds.verifySessionToken(token); !ok || id != sid {
		t.Errorf("%s: chrome session %q != cookie session %q (ok=%v)", label, sid, id, ok)
	}
}

func TestErrorDocumentMintsSession(t *testing.T) {
	srv, ds := errdocServer(t)

	for _, tc := range []struct {
		name, path string
		wantStatus int
	}{
		{"not-found document", "/projects/unknown-project", http.StatusNotFound},
		{"error document", "/boom/legacy", http.StatusInternalServerError},
	} {
		res, body := doClientGet(t, http.DefaultClient, srv.URL+tc.path)
		wantEqual(t, res.StatusCode, tc.wantStatus, tc.name+" status")
		assertNoStoreSessionHeaders(t, tc.name, res.Header)
		assertChromeMatchesCookie(t, tc.name, ds, res.Cookies(), body)
	}

	rec405 := httptest.NewRecorder()
	rec405.Header().Set("Allow", "GET")
	ds.serveMethodNotAllowedPage(rec405, httptest.NewRequest(http.MethodPost, "/", nil))
	wantStatus(t, rec405, http.StatusMethodNotAllowed)
	assertNoStoreSessionHeaders(t, "405 document", rec405.Header())
	if chromeSessionID(rec405.Body.String()) == "" {
		t.Error("405 document: no session id in SSE chrome")
	}

	ds2 := newErrdocHost()
	rec := httptest.NewRecorder()
	ds2.RenderScreen(rec, httptest.NewRequest(http.MethodGet, "/gone", nil), errdocPage{}, ScreenResponse{Status: http.StatusGone})
	if len(rec.Header().Values("Set-Cookie")) == 0 {
		t.Error("RenderScreen full arm: no Set-Cookie")
	}
	wantHeader(t, rec, "Cache-Control", "no-store")
	if chromeSessionID(rec.Body.String()) == "" {
		t.Error("RenderScreen full arm: no session id in SSE chrome")
	}

	sess := ds.CreateSession()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/projects/unknown-project", nil)
	withSessionCookies(req, sess.Token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(res.Body)
	res.Body.Close()
	wantEqual(t, len(res.Header.Values("Set-Cookie")), 0, "live cookie Set-Cookie count")
	wantEqual(t, chromeSessionID(buf.String()), sess.ID, "live chrome session")
}

func TestErrorPartialArmsRunSessionRollover(t *testing.T) {
	srv, _ := errdocServer(t)
	for name, tc := range map[string]struct {
		path       string
		wantStatus int
	}{
		"not-found partial": {"/projects/unknown-project", http.StatusNotFound},
		"error partial":     {"/boom/legacy", http.StatusInternalServerError},
	} {
		res, _ := doClientGet(t, http.DefaultClient, srv.URL+tc.path, "X-Gofastr-Navigate", "1", "X-Gofastr-From", "/")
		wantEqual(t, res.StatusCode, tc.wantStatus, name+" status")
		wantEqual(t, res.Header.Get("X-Gofastr-Partial"), "true", name+" X-Gofastr-Partial")
		if len(res.Header.Values("Set-Cookie")) == 0 {
			t.Errorf("%s: no Set-Cookie", name)
		}
		if res.Header.Get("X-Gofastr-Session") == "" {
			t.Errorf("%s: missing X-Gofastr-Session", name)
		}
	}
}

// MethodNotAllowed router integration & resolvesStaticOrScreen parity.

func TestGetScreenSurvivesPostOnlyRoute(t *testing.T) {
	a := app.NewApp("survival-test")
	a.SetDefaultLayout(chromeTestLayout("main", htmlComp("Header"), nil, htmlComp("Footer")))
	a.RegisterScreen(app.NewScreen("/shipments", htmlComp("<h1>Home Page</h1>")).WithTitle("Shipments"), nil)
	r := router.New()
	r.Post("/shipments", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated) }))
	New(a).Mount(r)

	wantContains(t, getOK(t, r, "/shipments"), "Home Page")
}

func TestPost405RendersStyledPage(t *testing.T) {
	a := app.NewApp("405-test")
	a.SetDefaultLayout(chromeTestLayout("main", htmlComp("Header"), nil, htmlComp("Footer")))
	a.RegisterScreen(app.NewScreen("/", htmlComp("home")).WithTitle("Home"), nil)
	r := router.New()
	r.Get("/api/things", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	New(a).Mount(r)

	w := serve(r, http.MethodPost, "/api/things")
	wantStatus(t, w, http.StatusMethodNotAllowed)
	wantHeader(t, w, "Allow", "GET, HEAD")
	wantContains(t, w.Body.String(), "<html", "405")
}

func TestResolvePredicateMatchesServeOrRender(t *testing.T) {
	staticDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(staticDir, "app.css"), []byte("body{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := app.NewApp("pin-test")
	a.SetDefaultLayout(chromeTestLayout("main", htmlComp("Header"), nil, htmlComp("Footer")))
	a.RegisterScreen(app.NewScreen("/screen", htmlComp("screen")).WithTitle("S"), nil)
	ds := New(a)
	ds.staticDir = staticDir
	ds.Mount(router.New())

	for _, tc := range []struct {
		path    string
		resolve bool
	}{
		{"/screen", true},
		{"/app.css", true},
		{"/favicon.ico", true},
		{"/nope", false},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		wantEqual(t, ds.resolvesStaticOrScreen(req), tc.resolve, "predicate "+tc.path)
		w := httptest.NewRecorder()
		ds.serveOrRender(w, req)
		wantEqual(t, w.Code != http.StatusNotFound, tc.resolve, "serveOrRender resolves "+tc.path)
	}
}

// NotFound screen ContextOnly, RenderNotFound priority, and panic fallback.

type nfCtxScreen struct{ component.ContextOnly }

func (nfCtxScreen) RenderCtx(ctx context.Context) render.HTML {
	if ctx == nil {
		return ""
	}
	return "<p>ctx-404</p>"
}

type nfBothScreen struct{ component.ContextOnly }

func (nfBothScreen) RenderCtx(context.Context) render.HTML { return "<p>ctx-body</p>" }
func (nfBothScreen) RenderNotFound(string) render.HTML     { return "<p>nf-body</p>" }

func TestNotFoundScreenRendersCtx(t *testing.T) {
	layouts := []*app.Layout{headerLayout("main", htmlComp("Header")), nil}
	cases := []struct {
		screen     component.Component
		want, deny string
	}{
		{nfCtxScreen{}, "ctx-404", "No route matched"},
		{nfBothScreen{}, "nf-body", "ctx-body"},
	}
	for _, lay := range layouts {
		for _, c := range cases {
			a := app.NewApp("nf-ctx")
			if lay != nil {
				a.SetDefaultLayout(lay)
			}
			a.RegisterScreen(app.NewScreen("/", htmlComp("home")).WithTitle("Home"), nil)
			w := get(New(a, WithNotFoundScreen(c.screen)), "/nowhere")
			wantStatus(t, w, http.StatusNotFound)
			wantContains(t, w.Body.String(), c.want)
			wantAbsent(t, w.Body.String(), c.deny)
		}
	}
	a := app.NewApp("nf-ctx")
	a.RegisterScreen(app.NewScreen("/", htmlComp("home")).WithTitle("Home"), nil)
	w := get(New(a, WithNotFoundScreen(panicRenderScreen{msg: "nf panic"})), "/nowhere")
	wantStatus(t, w, http.StatusNotFound)
	wantContains(t, w.Body.String(), "No route matched")
}

// decide.NotFound, ServeNotFound, and region-guard NotFound parity with unmatched URLs.

var notFoundNoise = regexp.MustCompile(`session=[A-Za-z0-9_-]+|sess-[A-Za-z0-9_-]+`)

func normalizeNF(body, path string) string {
	return notFoundNoise.ReplaceAllString(strings.ReplaceAll(body, path, "{path}"), "{session}")
}

var hiddenPolicyRuns atomic.Int64

func notFoundDecisionApp(t *testing.T) *UIHost {
	t.Helper()
	a := app.NewApp("nfdecide")
	aside := app.NewOutlet("aside", app.OutletOptions{Deferred: true})
	a.SetDefaultLayout(app.NewLayout("root", app.LayoutSpec{Outlets: []*app.Outlet{aside}},
		func(_ context.Context, l *app.LayoutTree) render.HTML {
			return render.Join(l.Primary(), l.Place(aside))
		}))
	hidden := app.PolicyFunc(func(context.Context) app.Decision {
		hiddenPolicyRuns.Add(1)
		return decide.NotFound()
	})
	a.RegisterScreen(app.NewScreen("/nfd-admin", adminComp{}).WithTitle("Admin").WithPolicy(hidden).Fill(aside, statusFillComp("ASIDE")), nil)
	a.RegisterScreen(app.NewScreen("/nfd-dyn/:type", &barcodeComp{}).WithTitle("Dyn").WithPolicy(hidden).Fill(aside, statusFillComp("ASIDE")), nil)
	a.Register("/origin", htmlComp("<p>origin</p>"), nil)
	return New(a, WithNotFoundScreen(htmlComp("<p>themed-404</p>")), WithDescription("Site wide"),
		WithPublicLLMMD(), WithMarkdownNegotiation())
}

type nfShape struct {
	name, method, suffix string
	header               map[string]string
	session              bool
}

var nfShapes = []nfShape{
	{name: "page"},
	{name: "partial", header: map[string]string{"X-Gofastr-Navigate": "1", "X-Gofastr-From": "/origin"}},
	{name: "problem", header: map[string]string{"Accept": "application/problem+json"}},
	{name: "markdown", header: map[string]string{"Accept": "text/markdown"}},
	{name: "llm.md", suffix: "/llm.md"},
	{name: "part", header: map[string]string{"X-Gofastr-Part": "l:root#aside"}},
	{name: "live part", header: map[string]string{"X-Gofastr-Part": "l:root#aside"}, session: true},
	{name: "prefetch", header: map[string]string{"X-Gofastr-Navigate": "1", "X-Gofastr-From": "/origin", "X-Gofastr-Prefetch": "1"}},
	{name: "live prefetch", header: map[string]string{"X-Gofastr-Navigate": "1", "X-Gofastr-From": "/origin", "X-Gofastr-Prefetch": "1"}, session: true},
}

var nfMethodShapes = []nfShape{
	{name: "post", method: http.MethodPost},
	{name: "options", method: http.MethodOptions},
}

func serveShape(h http.Handler, path string, s nfShape) *httptest.ResponseRecorder {
	method := s.method
	if method == "" {
		method = http.MethodGet
	}
	req := httptest.NewRequest(method, path+s.suffix, nil)
	for k, v := range s.header {
		req.Header.Set(k, v)
	}
	if s.session {
		for _, c := range serve(h, http.MethodPost, "/__gofastr/session").Result().Cookies() {
			req.AddCookie(c)
		}
	}
	return serveReq(h, req)
}

func assertSameNotFound(t *testing.T, shape string, got, want *httptest.ResponseRecorder, gotPath, wantPath string) {
	t.Helper()
	wantStatus(t, got, want.Code)
	for _, h := range []string{"Allow", "X-Gofastr-Part-Reset", "Vary", "Cache-Control"} {
		wantEqual(t, strings.Join(got.Header().Values(h), ","), strings.Join(want.Header().Values(h), ","), shape+" "+h)
	}
	for _, h := range []string{"Set-Cookie", "X-Gofastr-Session"} {
		wantEqual(t, got.Header().Get(h) != "", want.Header().Get(h) != "", shape+" has "+h)
	}
	wantHeader(t, got, "Content-Type", want.Header().Get("Content-Type"))
	wantEqual(t, normalizeNF(got.Body.String(), gotPath), normalizeNF(want.Body.String(), wantPath), shape+" body")
	wantAbsent(t, got.Body.String(), "admin secret", "Admin console")
}

func TestDecideNotFoundMatchesUnmatchedURL(t *testing.T) {
	ds := notFoundDecisionApp(t)
	for _, s := range nfShapes {
		before := hiddenPolicyRuns.Load()
		got := serveShape(ds, "/nfd-admin", s)
		if s.name == "live part" && hiddenPolicyRuns.Load() == before {
			t.Errorf("live part: request never reached policy")
		}
		assertSameNotFound(t, s.name, got, serveShape(ds, "/zz-nope", s), "/nfd-admin", "/zz-nope")
		assertSameNotFound(t, "dynamic "+s.name, serveShape(ds, "/nfd-dyn/qr", s), serveShape(ds, "/zz-dyn/qr", s), "/nfd-dyn/qr", "/zz-dyn/qr")
	}
}

func TestDecideNotFoundHiddenFromLLMIndex(t *testing.T) {
	ds := notFoundDecisionApp(t)
	idx := serveShape(ds, "/llm-pages.md", nfShape{})
	wantStatus(t, idx, http.StatusOK)
	wantContains(t, idx.Body.String(), "/origin")
	wantAbsent(t, idx.Body.String(), "nfd-admin", "nfd-dyn")
	assertSameNotFound(t, "pattern llm.md",
		serveShape(ds, "/nfd-dyn/:type/llm.md", nfShape{}),
		serveShape(ds, "/zz-dyn/:type/llm.md", nfShape{}),
		"/nfd-dyn", "/zz-dyn")
}

func TestServeNotFoundMatchesUnmatchedURL(t *testing.T) {
	a := app.NewApp("nfserve")
	a.SetDefaultLayout(bareLayout("root"))
	a.Register("/nfd-admin", adminComp{}, nil)
	a.Register("/origin", htmlComp("<p>origin</p>"), nil)
	ds := New(a, WithNotFoundScreen(htmlComp("<p>themed-404</p>")), WithDescription("Site wide"),
		WithPublicLLMMD(), WithMarkdownNegotiation())
	rt := router.New()
	rt.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/nfd-admin") {
				ds.ServeNotFound(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	ds.Mount(rt)
	for _, s := range append(append([]nfShape{}, nfShapes...), nfMethodShapes...) {
		assertSameNotFound(t, s.name, serveShape(rt, "/nfd-admin", s), serveShape(rt, "/zz-nope", s), "/nfd-admin", "/zz-nope")
	}
}

func TestRegionGuardNotFoundIsWholePage(t *testing.T) {
	a := app.NewApp("nfguard")
	toc := app.NewOutlet("toc", app.OutletOptions{Policy: app.PolicyFunc(func(context.Context) app.Decision { return decide.NotFound() })})
	a.SetDefaultLayout(app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{toc}},
		func(_ context.Context, l *app.LayoutTree) render.HTML { return render.Join(l.Place(toc), l.Primary()) }))
	a.RegisterScreen(app.NewScreen("/nfd-admin", adminComp{}).Fill(toc, statusFillComp("TOC")), nil)
	a.Register("/origin", htmlComp("<p>origin</p>"), nil)
	ds := New(a, WithNotFoundScreen(htmlComp("<p>themed-404</p>")))
	for _, path := range []string{"/nfd-admin", "/zz-nope"} {
		for _, s := range nfShapes[:2] {
			rec := serveShape(ds, path, s)
			wantStatus(t, rec, http.StatusNotFound)
			body := rec.Body.String()
			wantContains(t, body, "themed-404")
			if s.name == "page" {
				wantContains(t, body, `data-cui-layout="shell"`)
			}
			wantAbsent(t, body, "admin secret", "TOC")
		}
	}
}

type nfPurgeComp struct{ ran *int }

func (*nfPurgeComp) Render() render.HTML { return "<p>secret</p>" }
func (c *nfPurgeComp) Actions() {
	component.On("purge", func(*component.ComponentContext) { *c.ran++ })
}

func TestDecideNotFoundRefusesActions(t *testing.T) {
	ran := 0
	hidden := app.PolicyFunc(func(context.Context) app.Decision { return decide.NotFound() })
	a := app.NewApp("nfaction")
	a.RegisterScreen(app.NewScreen("/", htmlComp("home")).WithTitle("Home"), nil)
	a.RegisterScreen(app.NewScreen("/secret", &nfPurgeComp{ran: &ran}).WithTitle("Secret").WithPolicy(hidden), nil)
	ds := New(a)
	ds.AutoCompileActions()
	cookies := serve(ds, http.MethodPost, "/__gofastr/session").Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("session mint set no cookie")
	}
	for _, body := range []string{
		`{"action":"purge","params":{},"componentId":"secret"}`,
		`{"action":"purge","params":{},"componentId":"secret","page":"/secret"}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/__gofastr/action", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		wantStatus(t, serveReq(ds, req), http.StatusNotFound)
		wantEqual(t, ran, 0, "action handler runs")
	}
}

func TestRegionGuardNotFoundOnErrorPage(t *testing.T) {
	a := app.NewApp("nfguarderr")
	toc := app.NewOutlet("toc", app.OutletOptions{Policy: app.PolicyFunc(func(context.Context) app.Decision { return decide.NotFound() })})
	a.SetDefaultLayout(app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{toc}},
		func(_ context.Context, l *app.LayoutTree) render.HTML { return render.Join(l.Place(toc), l.Primary()) }))
	a.RegisterScreen(withFailingResolver(app.NewScreen("/boom", adminComp{}), "nfguarderr-row", errors.New("db down")), nil)
	rec := get(New(a), "/boom")
	wantStatus(t, rec, http.StatusInternalServerError)
	wantContains(t, rec.Body.String(), `data-cui-layout="shell"`)
}

func TestStaticRenderSkipsDecideNotFound(t *testing.T) {
	_, err := notFoundDecisionApp(t).RenderStaticPage(context.Background(), "/nfd-admin")
	if blocked, ok := errors.AsType[*PolicyBlockedError](err); !ok || blocked.Decision != "not found" {
		t.Fatalf("RenderStaticPage err = %v, want *PolicyBlockedError not found", err)
	}
}

func TestPagePolicyNotFoundIsABlock(t *testing.T) {
	d, ok, err := notFoundDecisionApp(t).App.PagePolicy(context.Background(), "/nfd-admin")
	if !ok || err == nil {
		t.Fatalf("ok=%v err=%v, want matched page and not-found error", ok, err)
	}
	if d.Kind != app.DecisionBlock || d.Status != http.StatusNotFound || !d.NotFound {
		t.Errorf("Decision = %+v, want 404 Block with NotFound", d)
	}
}

func TestNotFoundFlagNeeds404(t *testing.T) {
	a := app.NewApp("nf403")
	a.SetDefaultLayout(bareLayout("root"))
	odd := app.PolicyFunc(func(context.Context) app.Decision {
		return app.Decision{Kind: app.DecisionBlock, Status: http.StatusForbidden, NotFound: true}
	})
	a.RegisterScreen(app.NewScreen("/odd", adminComp{}).WithPolicy(odd), nil)
	rec := get(New(a, WithNotFoundScreen(htmlComp("<p>themed-404</p>"))), "/odd")
	wantStatus(t, rec, http.StatusForbidden)
	wantAbsent(t, rec.Body.String(), "themed-404")
}

// NotFound effective titles across layout, layoutless, context, and outlet-404 paths.

type notFoundTitleContextKey struct{}

type nfPathTitle struct {
	value      string
	panicTitle bool
}

func (nfPathTitle) Render() render.HTML { return "unavailable" }
func (n nfPathTitle) NotFoundTitle(ctx context.Context, path string) string {
	if n.panicTitle {
		panic("title failed")
	}
	if path == "" {
		return "Missing outlet"
	}
	if n.value == "by-path" {
		return ctx.Value(notFoundTitleContextKey{}).(string) + path
	}
	return n.value
}

type nfBothTitles struct{ tkTitled }

func (nfBothTitles) NotFoundTitle(context.Context, string) string { return "" }

func checkNotFoundTitlePair(t *testing.T, host *UIHost, path, from, want string, wrap func(*http.Request) *http.Request) {
	t.Helper()
	newReq := func() *http.Request {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		if wrap != nil {
			r = wrap(r)
		}
		return r
	}
	full := serveReq(host, newReq())
	wantStatus(t, full, http.StatusNotFound)
	wantContains(t, full.Body.String(), "<title>"+html.EscapeString(want)+"</title>")

	preq := newReq()
	preq.Header.Set("X-Gofastr-Navigate", "1")
	preq.Header.Set("X-Gofastr-From", from)
	part := serveReq(host, preq)
	wantStatus(t, part, http.StatusNotFound)
	wantNavTitle(t, part, want)
}

func TestNotFoundEffectiveTitles(t *testing.T) {
	staticTitle := tkTitled{htmlComp: htmlComp("unavailable"), title: "Static unavailable"}
	for _, tc := range []struct {
		name string
		comp component.Component
		want string
	}{
		{"default", nil, "Page not found"},
		{"path", nfPathTitle{value: "Task unavailable"}, "Task unavailable"},
		{"escaped", nfPathTitle{value: `Notes <private> & unavailable`}, `Notes <private> & unavailable`},
		{"empty", nfPathTitle{}, "Page not found"},
		{"static", staticTitle, "Static unavailable"},
		{"empty-path-fallback", nfBothTitles{staticTitle}, "Static unavailable"},
		{"panic", nfPathTitle{panicTitle: true}, "Page not found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := app.NewApp("Title test")
			a.SetDefaultLayout(bareLayout("root"))
			a.RegisterScreen(app.NewScreen("/origin", htmlComp("<p>origin</p>")).WithTitle("Origin secret"), nil)
			a.RegisterScreen(withFailingResolver(
				app.NewScreen("/denied", htmlComp("<p>never render</p>")).WithTitle("Private denied route"),
				"not-found-title", app.ErrNotFound), nil)
			var opts []Option
			if tc.comp != nil {
				opts = append(opts, WithNotFoundScreen(tc.comp))
			}
			host := New(a, opts...)
			for _, path := range []string{"/missing", "/denied"} {
				checkNotFoundTitlePair(t, host, path, "/origin", tc.want+" — Title test", nil)
			}
		})
	}
}

func TestNotFoundTitleWithoutLayout(t *testing.T) {
	staticTitle := tkTitled{htmlComp: htmlComp("unavailable"), title: "Static unavailable"}
	for _, tc := range []struct {
		name string
		comp component.Component
		want string
	}{
		{"path", nfPathTitle{value: "by-path"}, "Bare /missing — Title test"},
		{"escaped", nfPathTitle{value: `Notes <private> & unavailable`}, `Notes <private> & unavailable — Title test`},
		{"static", staticTitle, "Static unavailable — Title test"},
		{"empty", nfPathTitle{}, "Not found: Title test"},
		{"panic", nfPathTitle{panicTitle: true}, "Not found: Title test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := New(app.NewApp("Title test"), WithNotFoundScreen(tc.comp))
			req := httptest.NewRequest(http.MethodGet, "/missing", nil)
			req = req.WithContext(context.WithValue(req.Context(), notFoundTitleContextKey{}, "Bare "))
			res := serveReq(host, req)
			wantStatus(t, res, http.StatusNotFound)
			wantContains(t, res.Body.String(), "<title>"+html.EscapeString(tc.want)+"</title>")
		})
	}
}

func TestNotFoundTitleUsesRequestContextAndPath(t *testing.T) {
	a := app.NewApp("Title test")
	a.SetDefaultLayout(bareLayout("root"))
	a.RegisterScreen(app.NewScreen("/origin", htmlComp("<p>origin</p>")), nil)
	host := New(a, WithNotFoundScreen(nfPathTitle{value: "by-path"}))
	for _, path := range []string{"/first", "/second"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req = req.WithContext(context.WithValue(req.Context(), notFoundTitleContextKey{}, "Current "))
			req.Header.Set("X-Gofastr-Navigate", "1")
			req.Header.Set("X-Gofastr-From", "/origin")
			res := serveReq(host, req)
			wantStatus(t, res, http.StatusNotFound)
			wantNavTitle(t, res, "Current "+path+" — Title test")
		})
	}
}

func TestNotFoundTitleOutletKeepsEmptyPath(t *testing.T) {
	host := New(outlet404App(), WithNotFoundScreen(nfPathTitle{value: "not an outlet"}))
	checkNotFoundTitlePair(t, host, "/missing", "/present", "Missing outlet — nf", nil)
}

func TestNotFoundTitlePreservesUnmatchedPathWithMissingOutlet(t *testing.T) {
	host := New(outlet404App(), WithNotFoundScreen(nfPathTitle{value: "by-path"}))
	checkNotFoundTitlePair(t, host, "/unmatched", "/present", "Unmatched /unmatched — nf", func(r *http.Request) *http.Request {
		return r.WithContext(context.WithValue(r.Context(), notFoundTitleContextKey{}, "Unmatched "))
	})
}

// NotFound, error, 405, and RenderScreen outcomes strip matched-route meta.

var routeMetaRe = regexp.MustCompile(`<(?:link|meta)[^>]*data-cui-page-meta[^>]*>`)

func routeMeta(body string) []string {
	var out []string
	for _, tag := range routeMetaRe.FindAllString(html.UnescapeString(body), -1) {
		if strings.Contains(tag, `name="description"`) && strings.Contains(tag, "Site wide") {
			continue
		}
		out = append(out, tag)
	}
	return out
}

func serveLocaleGet(ds *UIHost, set i18n.PathLocales, method, path string, hdrs ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	req = req.WithContext(i18n.WithPathLocale(req.Context(), set, "en"))
	for i := 0; i+1 < len(hdrs); i += 2 {
		req.Header.Set(hdrs[i], hdrs[i+1])
	}
	return serveReq(ds, req)
}

func assertNoRouteMetaBothModes(t *testing.T, ds *UIHost, set i18n.PathLocales, path string, wantStatus int, check func(*testing.T, string)) {
	t.Helper()
	variants := [][]string{nil, {"X-Gofastr-Navigate", "1", "X-Gofastr-From", "/origin"}}
	for _, hdrs := range variants {
		rec := serveLocaleGet(ds, set, http.MethodGet, path, hdrs...)
		if rec.Code != wantStatus {
			t.Fatalf("%s: status %d, want %d", path, rec.Code, wantStatus)
		}
		body := rec.Body.String()
		if got := routeMeta(body); len(got) != 0 {
			t.Errorf("%s: carries route meta %q", path, got)
		}
		if check != nil {
			check(t, body)
		}
	}
}

func TestNotFoundOutcomeCarriesNoRouteMeta(t *testing.T) {
	a := app.NewApp("nfmeta")
	a.SetDefaultLayout(bareLayout("root"))
	a.Register("/barcodes/:type", &barcodeComp{}, nil)
	a.RegisterScreen(withFailingResolver(app.NewScreen("/rows/:type", &barcodeComp{}).WithDescription("Row page"),
		"nfmeta-row", app.ErrNotFound), nil)
	a.Register("/origin", htmlComp("<p>origin</p>"), nil)
	ds := New(a, WithSitemap(SitemapConfig{BaseURL: "https://example.com"}),
		WithNotFoundScreen(htmlComp("<p>themed-404</p>")), WithDescription("Site wide"))
	set := i18n.PathLocales{Default: "en", Prefixed: []string{"es", "fr"}}
	ds.SetPathLocales(set)

	found := serveLocaleGet(ds, set, http.MethodGet, "/barcodes/qr")
	wantStatus(t, found, http.StatusOK)
	wantContains(t, found.Body.String(), `hreflang="es"`)

	for _, path := range []string{"/barcodes/nope", "/rows/qr", "/zz-nope"} {
		assertNoRouteMetaBothModes(t, ds, set, path, http.StatusNotFound, func(t *testing.T, body string) {
			wantContains(t, body, "themed-404", "Site wide")
			wantAbsent(t, body, "hreflang")
		})
	}
}

func TestNotFoundOutletCarriesNoRouteMeta(t *testing.T) {
	a := outlet404App()
	a.RegisterScreen(app.NewScreen("/missing-seo", tkSEO{
		htmlComp: htmlComp("<p>outlet route</p>"),
		seo:      SEO{Description: "Outlet route", Canonical: "/missing-seo"},
	}).WithDescription("Outlet route"), nil)
	a.Register("/origin", htmlComp("<p>origin</p>"), nil)
	ds := New(a, WithSitemap(SitemapConfig{BaseURL: "https://example.com"}), WithDescription("Site wide"))
	set := i18n.PathLocales{Default: "en", Prefixed: []string{"es"}}
	ds.SetPathLocales(set)
	wantContains(t, serveLocaleGet(ds, set, http.MethodGet, "/present").Body.String(), `hreflang="es"`)
	for _, path := range []string{"/missing", "/missing-seo"} {
		assertNoRouteMetaBothModes(t, ds, set, path, http.StatusNotFound, nil)
	}
}

func TestStaticNotFoundPageCarriesNoRouteMeta(t *testing.T) {
	a := app.NewApp("nfstatic")
	a.SetDefaultLayout(bareLayout("root"))
	a.RegisterScreen(app.NewScreen("/", htmlComp("<p>home</p>")).WithDescription("Home page"), nil)
	ds := New(a, WithSitemap(SitemapConfig{BaseURL: "https://example.com"}), WithNotFoundScreen(htmlComp("<p>themed-404</p>")))
	ds.SetPathLocales(i18n.PathLocales{Default: "en", Prefixed: []string{"es"}})
	page, ok := ds.RenderStaticNotFoundPage(context.Background(), "/")
	if !ok {
		t.Fatal("RenderStaticNotFoundPage returned ok=false")
	}
	wantContains(t, page, "themed-404")
	wantEqual(t, len(routeMeta(page)), 0, "404.html route meta count")
}

type panicSEOComp struct{ barcodeComp }

func (*panicSEOComp) Render() render.HTML { panic("render failed") }

func TestErrorPageCarriesNoRouteMeta(t *testing.T) {
	a := app.NewApp("errmeta")
	a.SetDefaultLayout(bareLayout("root"))
	a.RegisterScreen(withFailingResolver(app.NewScreen("/boom/:type", &barcodeComp{}).WithDescription("Boom page"),
		"errmeta-row", errors.New("db down")), nil)
	a.Register("/origin", htmlComp("<p>origin</p>"), nil)
	a.Register("/panics/:type", &panicSEOComp{}, nil)
	ds := New(a, WithSitemap(SitemapConfig{BaseURL: "https://example.com"}), WithDescription("Site wide"))
	set := i18n.PathLocales{Default: "en", Prefixed: []string{"es"}}
	ds.SetPathLocales(set)
	for _, path := range []string{"/boom/qr", "/panics/qr"} {
		assertNoRouteMetaBothModes(t, ds, set, path, http.StatusInternalServerError, nil)
	}
	rec := serveLocaleGet(ds, set, http.MethodPut, "/boom/qr")
	wantStatus(t, rec, http.StatusMethodNotAllowed)
	wantEqual(t, len(routeMeta(rec.Body.String())), 0, "405 route meta count")
}

func TestRenderScreenErrorCarriesNoRouteMeta(t *testing.T) {
	a := app.NewApp("rsmeta")
	a.SetDefaultLayout(bareLayout("root"))
	a.Register("/barcodes/:type", &barcodeComp{}, nil)
	ds := New(a, WithSitemap(SitemapConfig{BaseURL: "https://example.com"}), WithDescription("Site wide"))
	set := i18n.PathLocales{Default: "en", Prefixed: []string{"es"}}
	ds.SetPathLocales(set)
	renderWith := func(status int, hdrs ...string) string {
		req := httptest.NewRequest(http.MethodGet, "/barcodes/hidden", nil)
		req = req.WithContext(i18n.WithPathLocale(req.Context(), set, "en"))
		for i := 0; i+1 < len(hdrs); i += 2 {
			req.Header.Set(hdrs[i], hdrs[i+1])
		}
		rec := httptest.NewRecorder()
		ds.RenderScreen(rec, req, htmlComp("<p>themed-404</p>"), ScreenResponse{Status: status})
		wantStatus(t, rec, status)
		return rec.Body.String()
	}
	wantContains(t, renderWith(http.StatusOK), `hreflang="es"`)
	for _, status := range []int{http.StatusNotFound, http.StatusGone} {
		for _, hdrs := range [][]string{nil, {"X-Gofastr-Navigate", "1", "X-Gofastr-From", "/barcodes/qr"}} {
			wantEqual(t, len(routeMeta(renderWith(status, hdrs...))), 0, "route meta count")
		}
	}
}

type selfNotFoundComp struct{ tkStatus }

func (selfNotFoundComp) ScreenSEO(context.Context) SEO {
	return SEO{Description: "Own 404", Robots: "noindex"}
}

func TestScreenOwn404KeepsItsHead(t *testing.T) {
	a := app.NewApp("own404")
	a.Register("/own", selfNotFoundComp{tkStatus{htmlComp: htmlComp("<p>my own 404</p>"), code: http.StatusNotFound}}, nil)
	rec := get(New(a), "/own")
	wantStatus(t, rec, http.StatusNotFound)
	wantContains(t, rec.Body.String(), `content="Own 404"`, `content="noindex"`)
}

// Outlet 404 precedence & pathless default body.

type nfCustomScreen struct{}

func (nfCustomScreen) Render() render.HTML               { return "<p>custom-404</p>" }
func (nfCustomScreen) RenderNotFound(string) render.HTML { return "<p>custom-404</p>" }

func TestOutlet404BeatsComponentStatus(t *testing.T) {
	ds := New(outlet404App(), WithNotFoundScreen(&nfCustomScreen{}))
	w := get(ds, "/missing")
	wantStatus(t, w, http.StatusNotFound)
	wantContains(t, w.Body.String(), "custom-404", "help")
	wantAbsent(t, w.Body.String(), "gone resource")
	wantContains(t, getOK(t, ds, "/present"), "PRESENT", "TOC")
}

func TestOutlet404DefaultBodyIsPathless(t *testing.T) {
	w := get(New(outlet404App()), "/missing")
	wantStatus(t, w, http.StatusNotFound)
	wantContains(t, w.Body.String(), "This page does not exist.")
	wantAbsent(t, w.Body.String(), "No route matched")
}

// Screen HTTP method gating (405 / 204 / safe GET+HEAD / route precedence / infra bypass).

func assertScreen405(t *testing.T, method, path string) {
	t.Helper()
	f := newMethodFixture(t)
	w := f.do(t, method, path, nil)
	wantStatus(t, w, http.StatusMethodNotAllowed)
	wantHeader(t, w, "Allow", "GET, HEAD")
	wantEqual(t, len(w.Header().Values("Set-Cookie")), 0, method+" "+path+" Set-Cookie")
	wantHeader(t, w, "Cache-Control", "no-store")
	wantEqual(t, f.loads.Load(), int32(0), method+" "+path+" loads")
	wantEqual(t, f.policies.Load(), int32(0), method+" "+path+" policies")
	body := w.Body.String()
	wantContains(t, body, "<html", "405")
	wantAbsent(t, body, "COUNTED PAGE", "Home Page")
	wantEqual(t, chromeSessionID(body), "", method+" "+path+" chrome session")
}

func TestScreenRefusesUnsafeMethods(t *testing.T) {
	for _, path := range []string{"/counted", "/users/42", "/docs/"} {
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
			assertScreen405(t, method, path)
		}
	}
}

func TestScreenUnsafeMethodHeaderShapes(t *testing.T) {
	for _, hdr := range []map[string]string{
		{"X-Gofastr-Navigate": "1", "X-Gofastr-From": "/"},
		{"X-Gofastr-Part": "main"},
	} {
		f := newMethodFixture(t)
		wantStatus(t, f.do(t, http.MethodPost, "/counted", hdr), http.StatusMethodNotAllowed)
		wantEqual(t, f.loads.Load(), int32(0), "loads")
		wantEqual(t, f.policies.Load(), int32(0), "policies")
	}
}

func TestScreenUnsafeMethodKeepsLiveSession(t *testing.T) {
	f := newMethodFixture(t)
	sess := f.ds.CreateSession()
	req := withSessionCookies(httptest.NewRequest(http.MethodPost, "/counted", nil), sess.Token)
	w := serveReq(f.ds, req)
	wantStatus(t, w, http.StatusMethodNotAllowed)
	wantEqual(t, len(w.Header().Values("Set-Cookie")), 0, "Set-Cookie")
	wantEqual(t, chromeSessionID(w.Body.String()), sess.ID, "chrome session")
}

func TestScreenUnsafeMethodProblemJSON(t *testing.T) {
	w := newMethodFixture(t).do(t, http.MethodPost, "/counted", map[string]string{"Accept": "application/problem+json"})
	wantStatus(t, w, http.StatusMethodNotAllowed)
	wantHeader(t, w, "Content-Type", "application/problem+json")
	wantContains(t, w.Body.String(), `"status":405`)
	wantHeader(t, w, "Allow", "GET, HEAD")
}

func TestScreenOptionsAnswers204(t *testing.T) {
	for _, path := range []string{"/counted", "/users/7"} {
		f := newMethodFixture(t)
		w := f.do(t, http.MethodOptions, path, nil)
		wantStatus(t, w, http.StatusNoContent)
		wantHeader(t, w, "Allow", "GET, HEAD")
		wantEqual(t, w.Body.Len(), 0, "OPTIONS body len")
		wantEqual(t, len(w.Header().Values("Set-Cookie")), 0, "OPTIONS Set-Cookie")
		wantEqual(t, f.loads.Load(), int32(0), "OPTIONS loads")
		wantEqual(t, f.policies.Load(), int32(0), "OPTIONS policies")
	}
}

func TestScreenSafeMethodsUnchanged(t *testing.T) {
	f := newMethodFixture(t)
	w := f.do(t, http.MethodGet, "/counted", nil)
	wantStatus(t, w, http.StatusOK)
	wantContains(t, w.Body.String(), "COUNTED PAGE")
	if len(w.Header().Values("Set-Cookie")) == 0 {
		t.Error("GET: no session minted")
	}
	wantEqual(t, f.loads.Load(), int32(1), "GET loads")
	if f.policies.Load() == 0 {
		t.Error("GET: policy did not run")
	}

	wantStatus(t, f.do(t, http.MethodHead, "/users/9", nil), http.StatusOK)
	wantEqual(t, f.loads.Load(), int32(2), "HEAD loads")

	nav := f.do(t, http.MethodGet, "/counted", map[string]string{"X-Gofastr-Navigate": "1"})
	wantStatus(t, nav, http.StatusOK)
	wantContains(t, nav.Body.String(), "COUNTED PAGE")
	wantAbsent(t, nav.Body.String(), "<!DOCTYPE")
}

func TestUnsafeMethodOffScreenKeeps404(t *testing.T) {
	f := newMethodFixture(t)
	for _, method := range []string{http.MethodPost, http.MethodOptions, http.MethodDelete} {
		w := f.do(t, method, "/nope", nil)
		wantStatus(t, w, http.StatusNotFound)
		wantHeader(t, w, "Allow", "")
	}
}

func TestUnsafeMethodRedirectsUnchanged(t *testing.T) {
	f := newMethodFixture(t)
	for _, p := range []string{"/old", "/users/legacy"} {
		w := f.do(t, http.MethodPost, p, nil)
		wantStatus(t, w, http.StatusPermanentRedirect)
		wantHeader(t, w, "Location", "/counted")
	}
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		w := f.do(t, method, "/docs", nil)
		wantStatus(t, w, http.StatusMovedPermanently)
		wantHeader(t, w, "Location", "/docs/")
	}
}

func TestRegisteredRouteOnScreenPathWins(t *testing.T) {
	f := newMethodFixture(t)
	r := router.New()
	r.Post("/counted", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated) }))
	r.Post("/users/{id}", f.ds.PageHandler("/users/{id}"))
	f.ds.Mount(r)

	wantStatus(t, serve(r, http.MethodPost, "/counted"), http.StatusCreated)
	wantContains(t, getOK(t, r, "/counted"), "COUNTED PAGE")

	w := serve(r, http.MethodPut, "/counted")
	wantStatus(t, w, http.StatusMethodNotAllowed)
	wantContains(t, w.Header().Get("Allow"), "GET", "HEAD", "POST")
	wantEqual(t, len(w.Header().Values("Set-Cookie")), 0, "PUT Set-Cookie")

	opt := serve(r, http.MethodOptions, "/counted")
	wantStatus(t, opt, http.StatusNoContent)
	wantHeaderContains(t, opt, "Allow", "POST")

	loadsBefore := f.loads.Load()
	ph := serve(r, http.MethodPost, "/users/5")
	wantStatus(t, ph, http.StatusOK)
	wantContains(t, ph.Body.String(), "COUNTED PAGE")
	wantEqual(t, f.loads.Load(), loadsBefore+1, "PageHandler loads")
}

func TestInfrastructureRoutesBypassScreenGate(t *testing.T) {
	staticDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(staticDir, "app.css"), []byte("body{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newMethodFixture(t)
	f.ds.staticDir = staticDir

	wantEqual(t, getOK(t, f.ds, "/app.css"), "body{}", "GET /app.css")
	if w := f.do(t, http.MethodPost, "/app.css", nil); w.Header().Get("Allow") == "GET, HEAD" && w.Code == http.StatusMethodNotAllowed {
		t.Error("POST /app.css took screen 405")
	}
	sse := f.do(t, http.MethodPost, "/__gofastr/sse", nil)
	wantStatus(t, sse, http.StatusMethodNotAllowed)
	if allow := sse.Header().Get("Allow"); strings.Contains(allow, "HEAD") && !strings.Contains(allow, "GET") {
		t.Errorf("POST /__gofastr/sse Allow = %q", allow)
	}
	for _, p := range []string{"/__gofastr/action", "/__gofastr/session"} {
		if w := f.do(t, http.MethodPost, p, nil); w.Code == http.StatusMethodNotAllowed {
			t.Errorf("POST %s got 405", p)
		}
	}
	wantEqual(t, f.loads.Load(), int32(0), "infra loads")
	wantEqual(t, f.policies.Load(), int32(0), "infra policies")
}

// Screen render/load panic 500 contract, log scrubbing, ErrorBoundary, and SSR containment.

func assertPanic500(t *testing.T, tag, path, panicText string, rec *httptest.ResponseRecorder, logs *bytes.Buffer) {
	t.Helper()
	wantStatus(t, rec, http.StatusInternalServerError)
	n := strings.Count(logs.String(), "level=ERROR") - strings.Count(logs.String(), "level=ERROR msg=component render panic: ")
	wantEqual(t, n, 1, tag+" host ERROR log count")
	wantContains(t, logs.String(), path)
	if panicText != "" {
		wantContains(t, logs.String(), panicText)
		wantAbsent(t, rec.Body.String(), panicText)
	}
}

func servePanicScreen(t *testing.T, name, path string, comp component.Component) (*httptest.ResponseRecorder, *bytes.Buffer) {
	t.Helper()
	a := app.NewApp(name)
	a.SetDefaultLayout(bareLayout("ctl"))
	a.Register(path, comp, nil)
	logs := captureLogs(t)
	return get(renderdiag.ProductionStatus(t, New(a)), path), logs
}

func TestScreenRenderPanicPageWithLayoutIs500(t *testing.T) {
	rec, logs := servePanicScreen(t, "panic500", "/boom", panicRenderScreen{msg: "test: render boom"})
	assertPanic500(t, "page+layout", "/boom", "test: render boom", rec, logs)
}

func TestScreenRenderPanicLayoutlessPageIs500(t *testing.T) {
	a := app.NewApp("panic500-bare")
	a.Register("/boom", panicRenderScreen{msg: "test: render boom"}, nil)
	logs := captureLogs(t)
	rec := get(renderdiag.ProductionStatus(t, New(a)), "/boom")
	assertPanic500(t, "layoutless", "/boom", "test: render boom", rec, logs)
}

func TestScreenRenderPanicPartialNavigationIs500(t *testing.T) {
	a := app.NewApp("panic500-partial")
	a.SetDefaultLayout(bareLayout("ctl"))
	a.Register("/boom", panicRenderScreen{msg: "test: render boom"}, nil)
	logs := captureLogs(t)
	rec := get(renderdiag.ProductionStatus(t, New(a)), "/boom", "X-Gofastr-Navigate", "1")
	assertPanic500(t, "partial", "/boom", "test: render boom", rec, logs)
}

func TestScreenRenderPanicEmbedRouteIs500(t *testing.T) {
	const origin = "https://acme.com"
	a := app.NewApp("panic500-embed")
	boom := app.NewScreen("/boom", panicRenderScreen{msg: "test: embed render boom"}).WithTitle("Boom")
	a.RegisterScreen(boom, nil)
	eh, err := fembed.New(fembed.Config{
		Surfaces:  []fembed.Surface{{Name: "boom", Screen: boom, Origins: []string{origin}}},
		BurnStore: fembed.NewMemoryBurnStore(),
	})
	if err != nil {
		t.Fatalf("embed.New: %v", err)
	}
	eh.SetKeys([]byte("nonce-key-nonce-key-nonce-key-32"), []byte("grant-key-grant-key-grant-key-32"))
	ds := New(a, WithEmbed(eh))
	grant := mintEmbedGrant(t, ds, eh, "boom", origin)
	logs := captureLogs(t)
	rec := get(renderdiag.ProductionStatus(t, ds), "/__gofastr/embed/boom/content", embedGrantHeader, grant)
	assertPanic500(t, "embed", "/boom", "test: embed render boom", rec, logs)
}

func TestScreenLoadPanicPageIs500(t *testing.T) {
	rec, logs := servePanicScreen(t, "panic500-load", "/loadboom", &panicLoadScreen{})
	assertPanic500(t, "load-panic", "/loadboom", "test: load boom", rec, logs)
}

func TestScreenLoadErrorStays404LoggedWarn(t *testing.T) {
	rec, logs := servePanicScreen(t, "panic500-loaderr", "/loaderr", &errorLoadScreen{})
	wantStatus(t, rec, http.StatusNotFound)
	wantContains(t, logs.String(), "level=WARN", "/loaderr")
	wantAbsent(t, logs.String(), "level=ERROR")
}

func TestUnknownPathStays404Silent(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/": htmlComp("home")})
	logs := captureLogs(t)
	wantStatus(t, get(renderdiag.ProductionStatus(t, ds), "/nowhere"), http.StatusNotFound)
	wantEqual(t, logs.Len(), 0, "unknown-path logs len")
}

func TestPanicProblemJSONArm(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/boom": panicRenderScreen{msg: "test: render boom"}})
	captureLogs(t)
	rec := get(renderdiag.ProductionStatus(t, ds), "/boom", "Accept", "application/problem+json")
	wantStatus(t, rec, http.StatusInternalServerError)
	wantHeader(t, rec, "Content-Type", "application/problem+json")
	wantHeaderContains(t, rec, "Vary", "Accept")
	var doc struct {
		Title  string `json:"title"`
		Status int    `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("problem JSON decode: %v", err)
	}
	wantEqual(t, doc.Status, http.StatusInternalServerError, "problem status")
	if doc.Title == "" {
		t.Error("problem title empty")
	}
	wantAbsent(t, rec.Body.String(), "/boom", "render boom")
}

func TestPanicLogScrubbed(t *testing.T) {
	rec, logs := servePanicScreen(t, "panic500-scrub", "/boom", panicRenderScreen{msg: "boom\r\nFORGED second line"})
	wantStatus(t, rec, http.StatusInternalServerError)
	wantAbsent(t, logs.String(), "\nFORGED")
	wantContains(t, logs.String(), "boom")
}

type boundaryScreen struct{}

func (boundaryScreen) Render() render.HTML           { panic("test: boundary boom") }
func (boundaryScreen) RenderError(error) render.HTML { return render.Text("boundary fallback") }

type boundaryLoadScreen struct{}

func (*boundaryLoadScreen) Load(context.Context) error    { panic("test: boundary load boom") }
func (*boundaryLoadScreen) Render() render.HTML           { return render.Text("loaded") }
func (*boundaryLoadScreen) RenderError(error) render.HTML { return render.Text("boundary fallback") }

func TestErrorBoundaryScreenKeepsFallback(t *testing.T) {
	for _, tc := range []struct {
		tag    string
		layout *app.Layout
		hdrs   []string
	}{
		{"page+layout", bareLayout("ctl"), nil},
		{"layoutless", nil, nil},
		{"partial", bareLayout("ctl"), []string{"X-Gofastr-Navigate", "1"}},
	} {
		t.Run(tc.tag, func(t *testing.T) {
			a := app.NewApp("boundary-" + tc.tag)
			if tc.layout != nil {
				a.SetDefaultLayout(tc.layout)
			}
			a.Register("/boom", boundaryScreen{}, nil)
			logs := captureLogs(t)
			rec := get(renderdiag.ProductionStatus(t, New(a)), "/boom", tc.hdrs...)
			wantStatus(t, rec, http.StatusOK)
			wantContains(t, rec.Body.String(), "boundary fallback")
			wantContains(t, logs.String(), "test: boundary boom")
		})
	}
}

func TestErrorBoundaryLoadPanicIs500(t *testing.T) {
	rec, logs := servePanicScreen(t, "boundary-load", "/boom", &boundaryLoadScreen{})
	assertPanic500(t, "boundary-load", "/boom", "test: boundary load boom", rec, logs)
}

type paramPanicScreen struct{}

func (paramPanicScreen) Render() render.HTML         { panic("test: screen render boom") }
func (paramPanicScreen) SetParams(map[string]string) {}

func TestSSRRenderPanicContained(t *testing.T) {
	a := app.NewApp("red-ssr-render")
	a.Register("/", panicRenderScreen{msg: "test: panic"}, nil)
	ssrGetNoPanic(t, "ssr-rendercomponent-unnetted", New(a), "/", nil)

	aIx := app.NewApp("red-ssr-intercept")
	aIx.Register("/products", htmlComp("products"), nil)
	aIx.Register("/products/:id", paramPanicScreen{}, nil, app.InterceptFrom("/products", app.ScreenDrawer))
	ssrGetNoPanic(t, "ssr-rendercomponent-unnetted", New(aIx), "/products/7", map[string]string{
		"X-Gofastr-Navigate": "1", "X-Gofastr-Intercept": "1", "X-Gofastr-From": "/products",
	})

	dsCtl := newTestHost(map[string]component.Component{"/": panicRenderScreen{msg: "test: panic"}})
	ssrGetNoPanic(t, "ssr-rendercomponent-unnetted", dsCtl, "/", nil)
	ssrGetNoPanic(t, "ssr-rendercomponent-unnetted", dsCtl, "/", map[string]string{"X-Gofastr-Navigate": "1"})
}

type titleBoom struct{ calls int }

func (*titleBoom) Render() render.HTML { return render.Text("titled") }
func (c *titleBoom) ScreenTitle(context.Context) string {
	c.calls++
	if c.calls >= 2 {
		panic("test: screen title boom")
	}
	return "Red Title"
}

func TestSSRLoadPanicContained(t *testing.T) {
	ssrGetNoPanic(t, "ssr-loadhook-unnetted", newTestHost(map[string]component.Component{"/": &loadBoom{}}), "/", nil)
	rec := ssrGetNoPanic(t, "ssr-loadhook-unnetted", newTestHost(map[string]component.Component{"/": &loadErr{}}), "/", nil)
	wantStatus(t, rec, http.StatusNotFound)

	aT := app.NewApp("red-ssr-title")
	aT.SetDefaultLayout(bareLayout("red-ctl"))
	noPanic(t, func() { aT.Register("/", &titleBoom{}, nil) })
	ssrGetNoPanic(t, "ssr-loadhook-unnetted", New(aT), "/", nil)
}

// Component status codes, route param decoding, status range & block clamping.

func TestComponentStatusBeatsDefault200(t *testing.T) {
	a := app.NewApp("t")
	toolbar := app.NewOutlet("toolbar")
	a.SetDefaultLayout(app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{toolbar}},
		func(_ context.Context, l *app.LayoutTree) render.HTML {
			return render.Join(l.Place(toolbar), l.Primary())
		}))
	a.RegisterScreen(app.NewScreen("/", app.NewStaticComponent("HOME")).Fill(toolbar, app.NewStaticComponent("HOME-TOOLBAR")), nil)
	a.RegisterScreen(app.NewScreen("/gone", tkStatus{htmlComp: htmlComp(`<p id="gone">GONE</p>`), code: http.StatusGone}).
		Fill(toolbar, app.NewStaticComponent("GONE-TOOLBAR")), nil)
	ds := New(a)

	w := get(ds, "/gone")
	wantStatus(t, w, http.StatusGone)
	wantContains(t, w.Body.String(), "GONE")

	pw := get(ds, "/gone", "X-Gofastr-Navigate", "1", "X-Gofastr-From", "/", "X-Gofastr-Fills", "2")
	wantStatus(t, pw, http.StatusGone)
	wantHeader(t, pw, "X-Gofastr-Partial", "true")
	wantHeader(t, pw, "X-Gofastr-Envelope", "2")
	wantContains(t, pw.Body.String(), `data-cui-fill="l:shell#toolbar"`, "GONE-TOOLBAR")
}

type paramEchoScreen struct{ name string }

func (p *paramEchoScreen) SetParams(m map[string]string) { p.name = m["name"] }
func (p *paramEchoScreen) Render() render.HTML {
	return render.HTML(`<p id="param">` + render.Text(p.name) + `</p>`)
}

func TestRouteStateDecodedAndConstrained(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/items/{name}": &paramEchoScreen{}})
	extract := func(path string) string {
		body := getOK(t, ds, path)
		_, rest, ok := strings.Cut(body, `<p id="param">`)
		if !ok {
			t.Fatalf("GET %s: param marker missing", path)
		}
		got, _, _ := strings.Cut(rest, "</p>")
		return got
	}
	wantEqual(t, extract("/items/caf%C3%A9"), "café", "single decode")
	wantEqual(t, extract("/items/a%252Fb"), "a%2Fb", "no double decode")
}

func TestPageStatusIgnoresOutOfRangeScreenCode(t *testing.T) {
	for _, code := range []int{42, 1000, -1} {
		wantEqual(t, pageStatus(app.RenderResult{Component: tkStatus{htmlComp: htmlComp("<p>x</p>"), code: code}}, 0), 0, "ignored code")
	}
	wantEqual(t, pageStatus(app.RenderResult{Component: tkStatus{htmlComp: htmlComp("<p>x</p>"), code: http.StatusTeapot}}, 0), http.StatusTeapot, "valid 418")
}

func TestNegotiatedMarkdownBlockStatusClamped(t *testing.T) {
	for _, status := range []int{0, http.StatusOK} {
		a := app.NewApp("dyn")
		a.Register("/", htmlComp("home"), nil)
		block := app.PolicyFunc(func(context.Context) app.Decision {
			return app.Decision{Kind: app.DecisionBlock, Status: status}
		})
		a.RegisterScreen(app.NewScreen("/secret", htmlComp("<p>internal instructions</p>")).WithPolicy(block), nil)
		ds := New(a, WithPublicLLMMD(), WithMarkdownNegotiation())

		md := get(ds, "/secret", "Accept", "text/markdown")
		wantStatus(t, md, http.StatusInternalServerError)
		wantStatus(t, get(ds, "/secret"), md.Code)
	}
}
