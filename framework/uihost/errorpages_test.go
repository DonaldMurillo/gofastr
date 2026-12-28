package uihost

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"maps"
	"math"
	randv2 "math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"unsafe"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	fembed "github.com/DonaldMurillo/gofastr/framework/embed"
	_ "github.com/DonaldMurillo/gofastr/framework/ui"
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

var (
	inlineBundleRe = regexp.MustCompile(`(?s)<style data-cui-bundle="([^"]*)">(.*?)</style>`)
	inlineAppRe    = regexp.MustCompile(`(?s)<style id="cui-app-css">(.*?)</style>`)
	inlineSchemeRe = regexp.MustCompile(`(?s)<head>` + regexp.QuoteMeta(colorSchemeMeta) + `<script>(.*?)</script>`)
	subsetBundleRe = regexp.MustCompile(`(?s)<style data-cui-bundle="([^"]*)" data-cui-bundle-href="([^"]*)">(.*?)</style>`)
	benchClassRe   = regexp.MustCompile(`\.(fui-[a-z0-9_-]+)`)
)

func cspHash(body string) string {
	sum := sha256.Sum256([]byte(body))
	return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}

func cspTestDirective(csp, name string) string {
	for _, d := range strings.Split(csp, ";") {
		if f := strings.Fields(d); len(f) > 0 && f[0] == name {
			return " " + strings.Join(f[1:], " ") + " "
		}
	}
	return ""
}

func mustMatch(t *testing.T, re *regexp.Regexp, s, label string) []string {
	t.Helper()
	m := re.FindStringSubmatch(s)
	mustCond(t, m != nil, "missing "+label)
	return m
}

func servePage(t *testing.T, ds *UIHost, path string) *httptest.ResponseRecorder {
	t.Helper()
	w := get(ds, path)
	wantStatus(t, w, http.StatusOK)
	return w
}

func kitRules(t *testing.T, served string) string {
	t.Helper()
	_, rules, _ := strings.Cut(strings.TrimSpace(served), "@layer gofastr-kit")
	rules = strings.TrimSpace(strings.TrimSuffix(strings.TrimLeft(rules, " {"), "}"))
	mustCond(t, rules != "", "no kit rules in "+served)
	return rules
}

func unusedClasses(n int) []string {
	out := make([]string, n)
	for i := range n {
		sum := sha256.Sum256([]byte(strconv.Itoa(i)))
		out[i] = "fui-unused-" + hex.EncodeToString(sum[:8])
	}
	return out
}

func heavySubsetStyle(t *testing.T, used ...string) *registry.Style {
	t.Helper()
	name := uniqueName("fp-sub")
	return registry.RegisterStyle(name, func(th style.Theme) string {
		sh := style.NewComponentSheet(name, th)
		for _, c := range used {
			sh = sh.Rule("."+c).Set("color", "rgb(1, 2, 3)").End()
		}
		for i := range 2500 {
			sum := sha256.Sum256([]byte(strconv.Itoa(i)))
			h := hex.EncodeToString(sum[:8])
			sh = sh.Rule(".fui-unused-"+h).Set("color", "#"+h[:6]).End()
		}
		return sh.MustBuild()
	})
}

type classPage struct {
	style   *registry.Style
	classes []string
	also    []*registry.Style
}

func (p *classPage) Render() render.HTML {
	var b strings.Builder
	for _, c := range p.classes {
		b.WriteString(`<p class="` + c + `">x</p>`)
	}
	out := p.style.Render(htmlComp(`<section>` + b.String() + `</section>`))
	for _, s := range p.also {
		out += s.Render(&innerSpan{body: "also"})
	}
	return out
}

func newClassPageHost(s *registry.Style, classes ...string) *UIHost {
	a := app.NewApp("Test App")
	a.SetDefaultLayout(chromeTestLayout("main", &testHeaderComp{}, nil, &testFooterComp{}))
	a.RegisterScreen(app.NewScreen("/", &classPage{style: s, classes: classes}).WithTitle("Home"), nil)
	return New(a)
}

func checkPaintCounts(t *testing.T, ds *UIHost, full, sub int) {
	t.Helper()
	c := ds.firstPaint.blocks()
	c.mu.Lock()
	defer c.mu.Unlock()
	mustCond(t, len(c.full.entries) == full && len(c.subsets.entries) == sub,
		fmt.Sprintf("cached %d/%d, want %d/%d", len(c.full.entries), len(c.subsets.entries), full, sub))
}

func onlyCachedBundle(t *testing.T, index *paintIndex) (subsetKey, bundleBlock) {
	t.Helper()
	mustCond(t, len(index.entries) == 1, fmt.Sprintf("cached %d entries, want 1", len(index.entries)))
	for k, v := range index.entries {
		return k, v.block
	}
	panic("unreachable")
}

func checkRegisteredName(t *testing.T, name string) {
	t.Helper()
	entry, ok := registry.Lookup(name)
	wantCond(t, ok && unsafe.StringData(name) == unsafe.StringData(entry.Name), name+" does not use registry storage")
}

func paintTestKey(n int) subsetKey {
	return subsetKey{bundleKey: bundleKey{names: strconv.Itoa(n), version: "v"}}
}

func paintBlk(k subsetKey, body string) bundleBlock {
	return bundleBlock{key: k.bundleKey, inlineBlock: inlineBlock{body: body}}
}

func admitBlock(c *paintStore, k subsetKey, b bundleBlock) {
	for range 2 {
		c.get(k, func() bundleBlock { return b })
	}
}

func advanceSync(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

// --- Core first-paint inlining & CSP ---

func TestFirstPaintInlinesHeadCSS(t *testing.T) {
	registry.IsolateForTest(t)
	a, b := registerTestStyle(t, "fp-a"), registerTestStyle(t, "fp-b")
	ds := newTestUIHostForMany(a, b)
	body := servePage(t, ds, "/").Body.String()
	wantAbsent(t, body, "/__gofastr/comp-bundle.css", `rel="stylesheet" href="/__gofastr/app.css`, `src="/__gofastr/color-scheme.js`)
	m := mustMatch(t, inlineBundleRe, body, "inline component bundle")
	th := ds.activeTheme()
	for _, s := range []*registry.Style{a, b} {
		wantContains(t, ","+m[1]+",", ","+s.Name()+",")
		e, _ := registry.Lookup(s.Name())
		wantContains(t, m[2], kitRules(t, e.ServedCSSForHash(th, style.ThemeHash(th))))
	}
	appMatch := mustMatch(t, inlineAppRe, body, "inline app.css")
	wantApp, _ := ds.appCSSCached()
	wantEqual(t, appMatch[1], wantApp, "inline app.css")
	wantCond(t, strings.Index(body, m[0]) <= strings.Index(body, appMatch[0]), "app.css precedes component sheets")
	mustMatch(t, inlineSchemeRe, body, "color-scheme bootstrap first in head")
}

func TestFirstPaintCSPAllowsInlined(t *testing.T) {
	registry.IsolateForTest(t)
	w := servePage(t, newTestUIHostForMany(registerTestStyle(t, "fp-csp-a"), registerTestStyle(t, "fp-csp-b")), "/")
	body, csp := w.Body.String(), w.Header().Get("Content-Security-Policy")
	wantAbsent(t, csp, "unsafe-inline")
	styleSrc, scriptSrc := cspTestDirective(csp, "style-src"), cspTestDirective(csp, "script-src")
	wantContains(t, styleSrc, " 'self' ")
	wantContains(t, scriptSrc, " 'self' ")
	for _, re := range []*regexp.Regexp{inlineBundleRe, inlineAppRe} {
		m := mustMatch(t, re, body, "inline sheet")
		wantContains(t, styleSrc, " "+cspHash(m[len(m)-1])+" ")
	}
	wantContains(t, scriptSrc, " "+cspHash(mustMatch(t, inlineSchemeRe, body, "inline bootstrap")[1])+" ")
}

func TestFirstPaintOverBudgetLinks(t *testing.T) {
	registry.IsolateForTest(t)
	name := uniqueName("fp-heavy")
	heavy := registry.RegisterStyle(name, func(th style.Theme) string {
		sh, buf := style.NewComponentSheet(name, th), make([]byte, 8)
		for range 3000 {
			_, _ = rand.Read(buf)
			sh = sh.Rule(".r"+hex.EncodeToString(buf)).Set("color", "#"+hex.EncodeToString(buf[:3])).End()
		}
		return sh.MustBuild()
	})
	ds := newTestUIHostForMany(heavy, registerTestStyle(t, "fp-light"))
	servePage(t, ds, "/")
	w := servePage(t, ds, "/")
	_, blk := onlyCachedBundle(t, &ds.firstPaint.blocks().full)
	wantCond(t, blk.body == "" && blk.hash == "" && blk.prunePlan == nil && blk.fullURL == "", "link-only bundle retained CSS/plan")
	body := w.Body.String()
	mustCond(t, !inlineBundleRe.MatchString(body) && !inlineAppRe.MatchString(body), "over-budget head was inlined")
	wantContains(t, body, "/__gofastr/comp-bundle.css?names=")
	wantAbsent(t, w.Header().Get("Content-Security-Policy"), "sha256-")
}

func TestFirstPaintOptOutLinks(t *testing.T) {
	registry.IsolateForTest(t)
	ds := newTestUIHostForMany(registerTestStyle(t, "fp-off-a"), registerTestStyle(t, "fp-off-b"))
	WithNoInlineFirstPaint()(ds)
	w := servePage(t, ds, "/")
	body := w.Body.String()
	mustCond(t, !inlineBundleRe.MatchString(body) && !inlineAppRe.MatchString(body) && !inlineSchemeRe.MatchString(body), "opt-out page inlined head")
	wantContains(t, body, "/__gofastr/comp-bundle.css?names=", "/__gofastr/app.css?v=", "/__gofastr/color-scheme.js?v=")
	wantAbsent(t, w.Header().Get("Content-Security-Policy"), "sha256-")
}

func TestFirstPaintRefusedPolicyLinks(t *testing.T) {
	registry.IsolateForTest(t)
	ds := newTestUIHostForMany(registerTestStyle(t, "fp-none-a"), registerTestStyle(t, "fp-none-b"))
	h := router.New()
	h.Use(middleware.SecurityHeaders(middleware.SecurityHeadersConfig{ContentSecurityPolicy: "default-src 'self'; style-src 'none'"}))
	ds.Mount(h)
	w := get(h, "/")
	mustCond(t, !inlineBundleRe.MatchString(w.Body.String()), "inlined under style-src 'none'")
	wantHeader(t, w, "Content-Security-Policy", "default-src 'self'; style-src 'none'")
}

func TestCSPAllowInline(t *testing.T) {
	const S, J = "'sha256-S'", "'sha256-J'"
	for _, c := range []struct {
		name, in, want string
		ok             bool
	}{
		{"no policy", "", "", true},
		{"default only", "default-src 'self'; img-src 'self' data:", "default-src 'self'; img-src 'self' data:; style-src 'self' " + S + "; script-src 'self' " + J, true},
		{"own directives", "default-src 'self'; style-src 'self' https://cdn; script-src 'self'", "default-src 'self'; style-src 'self' https://cdn " + S + "; script-src 'self' " + J, true},
		{"elem directive wins", "default-src 'self'; style-src-elem 'self'; style-src 'self'; script-src-elem 'self'", "default-src 'self'; style-src-elem 'self' " + S + "; style-src 'self'; script-src-elem 'self' " + J, true},
		{"media-src left alone", "default-src 'self'; media-src 'self' https://m.example/t/", "default-src 'self'; media-src 'self' https://m.example/t/; style-src 'self' " + S + "; script-src 'self' " + J, true},
		{"unsafe-inline kept", "default-src 'self'; style-src 'self' 'unsafe-inline'", "default-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self' " + J, true},
		{"nonce disables unsafe-inline", "default-src 'self'; style-src 'self' 'unsafe-inline' 'nonce-n'", "default-src 'self'; style-src 'self' 'unsafe-inline' 'nonce-n' " + S + "; script-src 'self' " + J, true},
		{"unrestricted", "img-src 'self'", "img-src 'self'", true},
		{"case folded", "DEFAULT-SRC 'self'", "DEFAULT-SRC 'self'; style-src 'self' " + S + "; script-src 'self' " + J, true},
		{"style none", "default-src 'self'; style-src 'none'", "", false},
		{"default none", "default-src 'none'", "", false},
		{"two policies", "default-src 'self', style-src 'self'", "default-src 'self'; style-src 'self' " + S + "; script-src 'self' " + J + ", style-src 'self' " + S, true},
	} {
		got, ok := cspAllowInline(c.in, []string{S}, []string{J})
		wantCond(t, ok == c.ok && (!ok || got == c.want), fmt.Sprintf("%s: got %q %v, want %q %v", c.name, got, ok, c.want, c.ok))
	}
}

func TestInlineBlockRefusesCloser(t *testing.T) {
	for _, body := range []string{`a{content:"</style>"}`, `a{content:"</STYLE "}`, `x="</script>"`, `<!--`} {
		_, ok := newInlineBlock(body)
		wantEqual(t, ok, false, body)
	}
	_, ok := newInlineBlock(`a{color:red}`)
	wantEqual(t, ok, true, "plain sheet")
}

func TestFirstPaintReportOnlyGetsHashes(t *testing.T) {
	registry.IsolateForTest(t)
	ds := newTestUIHostForMany(registerTestStyle(t, "fp-ro-a"), registerTestStyle(t, "fp-ro-b"))
	w := get(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy-Report-Only", "default-src 'self'")
		ds.ServeHTTP(w, r)
	}), "/")
	wantHeaderContains(t, w, "Content-Security-Policy-Report-Only", cspHash(mustMatch(t, inlineBundleRe, w.Body.String(), "inline bundle")[2]))
}

func TestInlineBlockMatchesTheParsedText(t *testing.T) {
	b, ok := newInlineBlock(".a{content:\"x\\\r\ny\"}\r.b{}")
	mustCond(t, ok, "CR LF body refused")
	const want = ".a{content:\"x\\\ny\"}\n.b{}"
	wantEqual(t, b.body, want, "LF body")
	wantEqual(t, b.hash, cspHash(want), "LF hash")
	_, ok = newInlineBlock(".a{content:\"\x00\"}")
	wantEqual(t, ok, false, "NUL body")
}

func TestFirstPaintRelativeURLLinks(t *testing.T) {
	registry.IsolateForTest(t)
	name := uniqueName("fp-relurl")
	rel := registry.RegisterStyle(name, func(style.Theme) string { return "." + name + "{background:url(img/a.png)}" })
	body := servePage(t, newTestUIHostForMany(rel), "/").Body.String()
	mustCond(t, !inlineBundleRe.MatchString(body), "sheet with relative url() was inlined")
	wantCond(t, strings.Contains(body, "/__gofastr/comp/"+name+".css") || strings.Contains(body, "/__gofastr/comp-bundle.css?names="), "sheet lost link")
}

func TestCSSHasRelativeRef(t *testing.T) {
	for css, want := range map[string]bool{
		`@font-face{src:url('/fonts/a.woff2')}`: false, `.a{background:url(data:image/png;base64,AA)}`: false,
		`.a{fill:url(#g)}`: false, `.a{background:url(https://x.test/y.png)}`: false, `.a{background:url(//cdn.test/y.png)}`: false,
		`@import url("/x.css");`: false, `@import "/x.css";`: false, `.a{color:red}`: false,
		`.a{background:url(../img/a.png)}`: true, `.a{background:url("img/a.png")}`: true, `.a{background:URL( 'a.png' )}`: true,
		`.a{background:url()}`: true, `@import "x.css";`: true, `@import url(x.css);`: true, `.a{background:image-set("/a.png" 1x)}`: true,
	} {
		wantEqual(t, cssHasRelativeRef(css), want, css)
	}
}

// --- First-paint cache & compression ---

func TestFirstPaintNamesBelongToRegistry(t *testing.T) {
	registry.IsolateForTest(t)
	a, b := heavySubsetStyle(t, "fui-used"), registerTestStyle(t, "second")
	marker := func(n string) string { return `<div class="fui-used" data-cui-comp="` + n + `"></div>` }
	page := marker(a.Name())
	for _, tc := range []struct {
		label, page, confirm string
		count                int
	}{
		{"one", page, "", 1}, {"template", page + "<template>" + marker(b.Name()) + "</template>", "", 1},
		{"confirm", "", page, 1}, {"multiple", page, marker(b.Name()), 2},
	} {
		t.Run(tc.label, func(t *testing.T) {
			names, _ := pageSheetNamesWithTemplate(tc.page, tc.confirm)
			mustCond(t, len(names) == tc.count, fmt.Sprintf("names = %v", names))
			for _, name := range names {
				checkRegisteredName(t, name)
			}
		})
	}
	ds := newClassPageHost(a, "fui-used")
	names, _ := registry.ScanSplit(page)
	names = append(names, "missing-style", "unsafe,name")
	ds.planFirstPaint(names, page)
	checkPaintCounts(t, ds, 0, 0)
	plan, ok := ds.planFirstPaint(names, page)
	mustCond(t, ok && plan.comp != nil && plan.comp.href != "", "expected subset")
	cache := ds.firstPaint.blocks()
	for label, index := range map[string]*paintIndex{"full": &cache.full, "subset": &cache.subsets} {
		t.Run(label, func(t *testing.T) {
			key, blk := onlyCachedBundle(t, index)
			checkRegisteredName(t, key.names)
			checkRegisteredName(t, blk.key.names)
			for _, n := range blk.names {
				checkRegisteredName(t, n)
			}
		})
	}
}

func TestFirstPaintFilteredNamesShareEntry(t *testing.T) {
	registry.IsolateForTest(t)
	s := registerTestStyle(t, "filtered")
	for _, mode := range []FirstPaintCacheMode{FirstPaintCacheFixed, FirstPaintCacheAdaptive, FirstPaintCacheCompact} {
		ds := newTestUIHostFor(s)
		WithFirstPaintCache(FirstPaintCacheConfig{Mode: mode})(ds)
		first := ds.bundleBlockFor([]string{s.Name(), "unknown"})
		second := ds.bundleBlockFor([]string{s.Name()})
		third := ds.bundleBlockFor([]string{"another", s.Name()})
		checkPaintCounts(t, ds, 1, 0)
		wantCond(t, first.ok && second.key == first.key && unsafe.StringData(second.body) == unsafe.StringData(third.body), fmt.Sprintf("mode %d rebuilt style", mode))
	}
}

func serveCompressedPage(t *testing.T, ds *UIHost) (*httptest.ResponseRecorder, []byte) {
	t.Helper()
	r := router.New()
	r.Use(middleware.SecurityHeaders(middleware.SecurityHeadersConfig{}))
	r.Use(middleware.Compress())
	ds.Mount(r)
	h := renderdiag.ProductionStatus(t, r)
	get(h, "/", "Accept-Encoding", "gzip")
	w := get(h, "/", "Accept-Encoding", "gzip")
	wantStatus(t, w, http.StatusOK)
	wantHeader(t, w, "Content-Encoding", "gzip")
	raw := bytes.NewReader(w.Body.Bytes())
	zr, err := gzip.NewReader(raw)
	mustNilErr(t, err)
	defer zr.Close()
	zr.Multistream(false)
	doc, err := io.ReadAll(zr)
	mustNilErr(t, err)
	mustCond(t, raw.Len() == 0, "trailing data after gzip member")
	checkCompressedStyle(t, w, doc, ds.firstPaint.app)
	return w, doc
}

func checkCompressedStyle(t *testing.T, w *httptest.ResponseRecorder, doc []byte, block inlineBlock) {
	t.Helper()
	wantCond(t, len(block.tagFlate) > 0 && bytes.Contains(w.Body.Bytes(), block.tagFlate), "missing precompressed block")
	wantCond(t, block.tagHTML != "" && bytes.Contains(doc, []byte(block.tagHTML)) && strings.Contains(w.Header().Get("Content-Security-Policy"), cspHash(block.body)), "style or CSP hash missing")
	offset := strings.IndexByte(block.tagHTML, '>') + 1
	wantCond(t, block.body != "" && offset > 0 && unsafe.StringData(block.body) == unsafe.StringData(block.tagHTML[offset:]), "style body not backed by tag")
}

func TestFirstPaintCompressedCache(t *testing.T) {
	t.Run("whole", func(t *testing.T) {
		registry.IsolateForTest(t)
		ds := newTestUIHostFor(registerTestStyle(t, "whole"))
		w, doc := serveCompressedPage(t, ds)
		_, full := onlyCachedBundle(t, &ds.firstPaint.blocks().full)
		checkCompressedStyle(t, w, doc, full.inlineBlock)
		wantCond(t, full.prunePlan == nil, "fitting bundle kept pruning plan")
	})
	t.Run("subset", func(t *testing.T) {
		registry.IsolateForTest(t)
		ds := newClassPageHost(heavySubsetStyle(t, "fui-used"), "fui-used")
		w, doc := serveCompressedPage(t, ds)
		_, full := onlyCachedBundle(t, &ds.firstPaint.blocks().full)
		wantCond(t, full.tagHTML == "" && len(full.tagFlate) == 0 && full.tagCRC == 0 && full.prunePlan != nil, "oversized bundle kept full tag")
		_, subset := onlyCachedBundle(t, &ds.firstPaint.blocks().subsets)
		checkCompressedStyle(t, w, doc, subset.inlineBlock)
	})
}

func TestFirstPaintConcurrentAdmission(t *testing.T) {
	cache := paintStore{cfg: FirstPaintCacheConfig{Mode: FirstPaintCacheFixed}}
	for i := range maxCachedBundles - 1 {
		cache.put(subsetKey{bundleKey: bundleKey{names: strconv.Itoa(i)}}, bundleBlock{})
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 32 {
		key := subsetKey{bundleKey: bundleKey{names: strconv.Itoa(maxCachedBundles + i)}}
		wg.Go(func() { <-start; cache.put(key, bundleBlock{}) })
	}
	close(start)
	wg.Wait()
	wantEqual(t, len(cache.full.entries), maxCachedBundles, "admitted bundles")
}

func TestFirstPaintFullCacheSkipsAllocation(t *testing.T) {
	cache := paintStore{cfg: FirstPaintCacheConfig{Mode: FirstPaintCacheFixed}}
	for i := range maxCachedBundles {
		cache.put(subsetKey{bundleKey: bundleKey{names: strconv.Itoa(i)}}, bundleBlock{})
	}
	key := subsetKey{bundleKey: bundleKey{names: "single"}}
	wantEqual(t, testing.AllocsPerRun(100, func() { cache.put(key, bundleBlock{}) }), 0.0, "full cache miss allocs")
}

func TestFirstPaintConcurrentSubsets(t *testing.T) {
	registry.IsolateForTest(t)
	s := heavySubsetStyle(t, "fui-one", "fui-two")
	ds := newClassPageHost(s, "fui-one")
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			class := []string{"fui-one", "fui-two"}[i%2]
			page := `<div data-cui-comp="` + s.Name() + `" class="` + class + `"></div>`
			<-start
			names, _ := pageSheetNames(page)
			p, ok := ds.planFirstPaint(names, page)
			wantCond(t, ok && p.comp != nil && p.comp.href != "" && strings.Contains(p.comp.body, "."+class) && strings.Contains(p.comp.tagHTML, p.comp.body), "missing subset for "+class)
		})
	}
	close(start)
	wg.Wait()
	checkPaintCounts(t, ds, 1, 2)
}

// --- Cache eviction, budgets & TTL policy ---

func TestFirstPaintCacheModes(t *testing.T) {
	registry.IsolateForTest(t)
	s := heavySubsetStyle(t, "fui-used")
	for _, tc := range []struct {
		name          string
		cfg           FirstPaintCacheConfig
		first, second int
	}{
		{"zero", FirstPaintCacheConfig{}, 0, 1}, {"fixed", FirstPaintCacheConfig{Mode: FirstPaintCacheFixed}, 1, 1},
		{"adaptive", FirstPaintCacheConfig{Mode: FirstPaintCacheAdaptive}, 0, 1}, {"compact", FirstPaintCacheConfig{Mode: FirstPaintCacheCompact}, 0, 1},
		{"off", FirstPaintCacheConfig{Mode: FirstPaintCacheOff}, 0, 0}, {"too small", FirstPaintCacheConfig{MaxBytes: 1}, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := newClassPageHost(s, "fui-used")
			WithFirstPaintCache(tc.cfg)(ds)
			for _, want := range []int{tc.first, tc.second} {
				mustCond(t, subsetBundleRe.MatchString(servePage(t, ds, "/").Body.String()), "cache policy changed inlining")
				checkPaintCounts(t, ds, want, want)
			}
		})
	}
}

func TestFirstPaintIdleExpiry(t *testing.T) {
	registry.IsolateForTest(t)
	s := heavySubsetStyle(t, "fui-used")
	ds := newClassPageHost(s, "fui-used")
	WithFirstPaintCache(FirstPaintCacheConfig{IdleTTL: time.Minute})(ds)
	synctest.Test(t, func(t *testing.T) {
		ds.planFirstPaint([]string{s.Name()}, `<i class="fui-used"></i>`)
		checkPaintCounts(t, ds, 0, 0)
		for range 2 {
			ds.planFirstPaint([]string{s.Name()}, `<i class="fui-used"></i>`)
			advanceSync(40 * time.Second)
			checkPaintCounts(t, ds, 1, 1)
		}
		advanceSync(21 * time.Second)
		checkPaintCounts(t, ds, 0, 0)
	})
}

func TestFirstPaintInvalidPolicy(t *testing.T) {
	for _, cfg := range []FirstPaintCacheConfig{{Mode: 255}, {MaxBytes: -1}, {IdleTTL: -1}} {
		mustPanic(t, func() { WithFirstPaintCache(cfg) })
	}
}

func TestFirstPaintAdaptiveWindow(t *testing.T) {
	c := paintStore{cfg: FirstPaintCacheConfig{Mode: FirstPaintCacheAdaptive}}
	load := func(i int) {
		k := paintTestKey(i)
		c.get(k, func() bundleBlock { return bundleBlock{key: k.bundleKey, ok: true} })
	}
	load(1)
	load(1)
	hot := c.full.entries[paintTestKey(1)]
	load(2)
	for range 2 * paintWindow {
		load(1)
	}
	load(2)
	mustCond(t, len(c.full.entries) == 1 && hot != nil && c.full.entries[paintTestKey(1)] == hot, "stale history or evicted hot entry")
	load(2)
	for range paintWindow / 2 {
		load(1)
	}
	mustCond(t, c.full.entries[paintTestKey(2)] != nil, "first sweep removed recent entry")
	for i := range 2 * paintWindow {
		load(i + 3)
	}
	mustCond(t, len(c.full.entries) == 0 && len(c.full.history.counts) <= paintWindow, "one-time scans filled cache")
}

func TestFirstPaintCacheLimits(t *testing.T) {
	for _, tc := range []struct {
		mode  FirstPaintCacheMode
		limit int
	}{{FirstPaintCacheFixed, 256}, {FirstPaintCacheAdaptive, 256}, {FirstPaintCacheCompact, 64}} {
		c := paintStore{cfg: FirstPaintCacheConfig{Mode: tc.mode}}
		for i := range tc.limit + 1 {
			k := paintTestKey(i)
			sub := k
			sub.present = "01"
			admitBlock(&c, k, bundleBlock{key: k.bundleKey})
			admitBlock(&c, sub, bundleBlock{key: k.bundleKey})
		}
		latest := paintTestKey(tc.limit)
		for _, idx := range []*paintIndex{&c.full, &c.subsets} {
			wantEqual(t, len(idx.entries), tc.limit, "retained entries")
			wantEqual(t, idx.entries[latest] != nil, tc.mode != FirstPaintCacheFixed, "replacement policy")
			latest.present = "01"
		}
	}
}

func TestFirstPaintSharedByteBudget(t *testing.T) {
	k := paintTestKey(1)
	sub := k
	sub.present = "01"
	blk := bundleBlock{key: k.bundleKey, inlineBlock: inlineBlock{body: "css", tagFlate: make([]byte, 10, 512)}}
	limit := paintBytes(sub, blk)
	mustCond(t, limit >= 512, "missing deflate buffer capacity")
	c := paintStore{cfg: FirstPaintCacheConfig{Mode: FirstPaintCacheAdaptive, MaxBytes: limit}}
	admitBlock(&c, k, blk)
	admitBlock(&c, sub, blk)
	mustCond(t, c.bytes == limit && len(c.full.entries) == 0 && len(c.subsets.entries) == 1, "budget not shared across full and subset")
	big := blk
	big.body = strings.Repeat("x", int(limit)+1)
	c.get(k, func() bundleBlock { return big })
	mustCond(t, c.bytes == limit && c.subsets.entries[sub] != nil, "oversized entry displaced smaller one")
}

func recurringPaints(c *paintStore, n int, body string) (held int64, entries int) {
	for i := range 2 * n {
		full := paintTestKey(i / 2)
		sub := full
		sub.present = "01"
		blk := paintBlk(full, body)
		c.get(full, func() bundleBlock { return blk })
		c.get(sub, func() bundleBlock { return blk })
	}
	return heldPaints(c)
}

func heldPaints(c *paintStore) (held int64, entries int) {
	for _, idx := range []*paintIndex{&c.full, &c.subsets} {
		entries += len(idx.entries)
		for key, e := range idx.entries {
			held += paintBytes(key, e.block)
		}
	}
	return held, entries
}

func TestFirstPaintDefaultByteBudget(t *testing.T) {
	const pages, limit = 64, int64(16 << 20)
	body := strings.Repeat("x", 512<<10)
	for name, opt := range map[string]Option{
		"unset": func(*UIHost) {}, "adaptive": WithFirstPaintCache(FirstPaintCacheConfig{}),
		"fixed": WithFirstPaintCache(FirstPaintCacheConfig{Mode: FirstPaintCacheFixed}), "compact": WithFirstPaintCache(FirstPaintCacheConfig{Mode: FirstPaintCacheCompact}),
	} {
		t.Run(name, func(t *testing.T) {
			ds := &UIHost{}
			opt(ds)
			c := ds.firstPaint.blocks()
			held, _ := recurringPaints(c, pages, body)
			mustCond(t, held <= limit && held >= limit-int64(2*len(body)), fmt.Sprintf("held %d, want just under %d", held, limit))
			wantEqual(t, c.bytes, held, "counted bytes")
		})
	}
	for name, budget := range map[string]int64{"raised": 8 * limit, "entry limits only": math.MaxInt64} {
		t.Run(name, func(t *testing.T) {
			ds := &UIHost{}
			WithFirstPaintCache(FirstPaintCacheConfig{MaxBytes: budget})(ds)
			_, entries := recurringPaints(ds.firstPaint.blocks(), pages, body)
			wantEqual(t, entries, 2*pages, "retained entries")
		})
	}
}

func TestFirstPaintLargeEntryMakesRoom(t *testing.T) {
	const limit = 1 << 20
	c := &paintStore{cfg: FirstPaintCacheConfig{MaxBytes: limit}}
	small := strings.Repeat("x", 100<<10)
	for i := range 8 {
		admitBlock(c, paintTestKey(i), paintBlk(paintTestKey(i), small))
	}
	_, entries := heldPaints(c)
	wantEqual(t, entries, 8, "small entries")
	large := paintTestKey(8)
	admitBlock(c, large, paintBlk(large, strings.Repeat("x", 900<<10)))
	held, entries := heldPaints(c)
	mustCond(t, held <= limit && held == c.bytes && c.full.entries[large] != nil && entries == 2,
		fmt.Sprintf("held=%d counted=%d entries=%d", held, c.bytes, entries))
}

func TestFirstPaintEvictsLeastRecentlyUsed(t *testing.T) {
	body := strings.Repeat("x", 1<<10)
	size := paintBytes(paintTestKey(0), paintBlk(paintTestKey(0), body))
	for _, tc := range []struct {
		name string
		cfg  FirstPaintCacheConfig
		fill int
	}{{"byte budget", FirstPaintCacheConfig{MaxBytes: 4*size + size/2}, 4}, {"entry limit", FirstPaintCacheConfig{Mode: FirstPaintCacheCompact}, 64}} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := &paintStore{cfg: tc.cfg}
				use := func(i int) { time.Sleep(time.Second); admitBlock(c, paintTestKey(i), paintBlk(paintTestKey(i), body)) }
				for i := range tc.fill {
					use(i)
				}
				use(0)
				use(tc.fill)
				_, entries := heldPaints(c)
				mustCond(t, entries == tc.fill && c.full.entries[paintTestKey(1)] == nil, "did not evict LRU")
				mustCond(t, c.full.entries[paintTestKey(0)] != nil && c.full.entries[paintTestKey(tc.fill)] != nil, "evicted recent entry")
			})
		})
	}
}

func TestFirstPaintRepeatedPutCountsOnce(t *testing.T) {
	c := &paintStore{cfg: FirstPaintCacheConfig{Mode: FirstPaintCacheFixed}}
	key := paintTestKey(1)
	blk := paintBlk(key, "css")
	c.put(key, blk)
	first := c.full.entries[key]
	c.put(key, blk)
	mustCond(t, c.full.entries[key] == first && c.bytes == paintBytes(key, blk), "second put replaced or double-counted")
}

func TestFirstPaintBytesCountEveryField(t *testing.T) {
	const n = 100
	text, key, word := strings.Repeat("x", n), paintTestKey(1), int64(unsafe.Sizeof(""))
	empty := paintBytes(key, bundleBlock{})
	for name, tc := range map[string]struct {
		block bundleBlock
		want  int64
	}{
		"body": {bundleBlock{inlineBlock: inlineBlock{body: text}}, n}, "tag": {bundleBlock{inlineBlock: inlineBlock{tagHTML: text}}, n},
		"deflate": {bundleBlock{inlineBlock: inlineBlock{tagFlate: make([]byte, 1, n)}}, n}, "hash": {bundleBlock{inlineBlock: inlineBlock{hash: text}}, n},
		"version": {bundleBlock{key: bundleKey{version: text}}, n}, "href": {bundleBlock{href: text}, n},
		"full URL": {bundleBlock{fullURL: text}, n}, "behavior mask": {bundleBlock{behaviorMask: make([]byte, 1, n)}, n},
		"names": {bundleBlock{names: make([]string, 1, n)}, n * word}, "droppable": {bundleBlock{droppable: make([]string, 1, n)}, n * word},
		"index": {bundleBlock{droppableIdx: map[string]int{"a": 0}}, word},
	} {
		wantCond(t, paintBytes(key, tc.block)-empty >= tc.want, name+" undercounted")
	}
}

func TestFirstPaintFixedByteBudget(t *testing.T) {
	key, other := paintTestKey(1), paintTestKey(2)
	first := paintBlk(key, "first")
	c := paintStore{cfg: FirstPaintCacheConfig{Mode: FirstPaintCacheFixed, MaxBytes: paintBytes(key, first)}}
	c.get(key, func() bundleBlock { return first })
	builds := 0
	for range 2 {
		c.get(other, func() bundleBlock { builds++; return bundleBlock{key: other.bundleKey} })
	}
	mustCond(t, builds == 2 && len(c.full.entries) == 1 && c.full.entries[key] != nil && c.bytes == c.cfg.MaxBytes, "fixed budget violation")
}

func TestFirstPaintPruningBudget(t *testing.T) {
	key := paintTestKey(1)
	blk := bundleBlock{key: key.bundleKey}
	limit := paintBytes(key, blk)
	blk.prunePlan = compileCSSPrunePlan("@media screen{.fui-used{color:red}}")
	mustCond(t, blk.prunePlan != nil && paintBytes(key, blk) > limit, "pruning rules omitted from budget")
	c := paintStore{cfg: FirstPaintCacheConfig{MaxBytes: limit}}
	admitBlock(&c, key, blk)
	mustCond(t, len(c.full.entries) == 0 && c.bytes == 0, "retained pruning plan beyond budget")
}

func TestFirstPaintPublishedDuringMiss(t *testing.T) {
	key, c := paintTestKey(1), paintStore{cfg: FirstPaintCacheConfig{Mode: FirstPaintCacheFixed}}
	mustCond(t, c.lookup(key, true) == nil, "expected cold miss")
	builds := 0
	build := func() bundleBlock { builds++; return bundleBlock{ok: true} }
	c.get(key, build)
	mustCond(t, c.load(key, build).ok && builds == 1, "delayed miss rebuilt published result")
	wantEqual(t, testing.AllocsPerRun(50, func() { c.get(key, build) }), 0.0, "cache hit allocs")
}

func TestFirstPaintFixedIdleRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, key, builds := paintStore{cfg: FirstPaintCacheConfig{Mode: FirstPaintCacheFixed, IdleTTL: time.Minute}}, paintTestKey(1), 0
		for range 3 {
			c.get(key, func() bundleBlock { builds++; return bundleBlock{} })
			advanceSync(40 * time.Second)
		}
		mustCond(t, builds == 1 && c.full.history == nil, "fixed hits should renew without history")
		advanceSync(21 * time.Second)
		mustCond(t, len(c.full.entries) == 0 && c.timer == nil, "idle entry or timer survived expiry")
	})
}

func TestFirstPaintExpiredBeforeSweep(t *testing.T) {
	key := paintTestKey(1)
	c := paintStore{cfg: FirstPaintCacheConfig{IdleTTL: time.Minute}, bytes: 17}
	c.full.entries = map[subsetKey]*paintEntry{key: {used: time.Now().Add(-2 * time.Minute), size: 17}}
	mustCond(t, c.lookup(key, true) == nil && c.bytes == 0 && len(c.full.entries) == 0, "lookup renewed stale block")
}

func TestFirstPaintCoalescesMisses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var builds atomic.Int32
		c, key, release := paintStore{cfg: FirstPaintCacheConfig{Mode: FirstPaintCacheOff}}, paintTestKey(1), make(chan struct{})
		var wg sync.WaitGroup
		for range 16 {
			wg.Go(func() {
				wantCond(t, c.get(key, func() bundleBlock { builds.Add(1); <-release; return bundleBlock{ok: true} }).ok, "lost shared build")
			})
		}
		synctest.Wait()
		close(release)
		wg.Wait()
		mustCond(t, builds.Load() == 1 && len(c.full.entries) == 0 && c.full.history == nil, "coalesce/uncached mismatch")
		c.get(key, func() bundleBlock { builds.Add(1); return bundleBlock{} })
		wantEqual(t, builds.Load(), int32(2), "builds after uncached request")
	})
}

// --- CSS pruning & subsetting ---

func TestPruneCSS(t *testing.T) {
	has := func(t string) bool { return t == "fui-a" }
	for _, tc := range []struct{ in, want string }{
		{`.fui-a{x}.fui-b{y}`, `.fui-a{x}`}, {`.fui-ab{y}`, ``}, {`.fui-b,.other{y}`, `.fui-b,.other{y}`},
		{`.fui-b,.fui-c{y}`, ``}, {`.fui-a .fui-b{y}`, ``}, {`.fui-a:not(.fui-b){y}`, `.fui-a:not(.fui-b){y}`},
		{`:is(.fui-b,.fui-c){y}`, `:is(.fui-b,.fui-c){y}`}, {`[class*="fui-b"]{y}`, `[class*="fui-b"]{y}`},
		{`.fui-b\:x{y}`, `.fui-b\:x{y}`}, {`.a\.fui-b{y}`, `.a\.fui-b{y}`}, {`.other{y}`, `.other{y}`},
		{`@media (min-width:1px){.fui-b{y}}`, ``}, {`@media (min-width:1px){.fui-a{x}.fui-b{y}}`, `@media (min-width:1px){.fui-a{x}}`},
		{`@supports (display:grid){@media print{.fui-b{y}}.fui-a{x}}`, `@supports (display:grid){.fui-a{x}}`},
		{`@keyframes k{from{opacity:0}}`, `@keyframes k{from{opacity:0}}`}, {`@layer a, b;.fui-b{y}`, `@layer a, b;`},
		{`/* .fui-b { */.fui-a{x}`, `.fui-a{x}`}, {`.fui-a{content:"}"}.fui-b{y}`, `.fui-a{content:"}"}`},
		{`.fui-a{&.fui-b{y}}`, `.fui-a{&.fui-b{y}}`}, {".fui-b\n{y}\n.fui-a\n{x}", ".fui-a\n{x}"},
		{`.fui-a{background:url(/}.fui-b{);color:red}`, `.fui-a{background:url(/}.fui-b{);color:red}`},
		{`.fui-a{background:url(/*x);color:red}.fui-b{y}`, `.fui-a{background:url(/*x);color:red}`},
		{`@layer a{.fui-b{y}}@layer b{.fui-a{x}}`, `@layer a{}@layer b{.fui-a{x}}`},
	} {
		got, ok := pruneCSS(tc.in, has)
		wantCond(t, ok && got == tc.want, fmt.Sprintf("pruneCSS(%q) = %q, %v; want %q", tc.in, got, ok, tc.want))
	}
	for _, bad := range []string{`.fui-a{x`, `.fui-a{x}}`, `{x}`} {
		_, ok := pruneCSS(bad, has)
		wantEqual(t, ok, false, bad)
	}
}

func TestDroppableClassesReadsEverySelector(t *testing.T) {
	wantEqual(t, strings.Join(droppableClasses(`.fui-a,.fui-b{x}.fui-c .fui-d,.fui-e{y}.other,.fui-f{z}`), " "), "fui-a fui-b fui-c fui-d fui-e", "droppableClasses")
}

func TestCSSPrunePlanMatchesPruneCSSWithoutReparsing(t *testing.T) {
	plan := compileCSSPrunePlan(`@layer base{}@layer ui{.fui-a{color:red}.fui-a.fui-b,.fui-c{color:blue}.plain,.fui-d{color:green}@media (min-width:40rem){.fui-b{display:flex}.fui-e{display:none}}}`)
	mustCond(t, plan != nil, "compileCSSPrunePlan returned nil")
	idx, _ := buildDroppableIndex(plan.droppable, nil)
	for _, tc := range []struct {
		active []string
		want   string
	}{
		{nil, `@layer base{}@layer ui{.plain,.fui-d{color:green}}`},
		{[]string{"fui-a"}, `@layer base{}@layer ui{.fui-a{color:red}.plain,.fui-d{color:green}}`},
		{[]string{"fui-a", "fui-b"}, `@layer base{}@layer ui{.fui-a{color:red}.fui-a.fui-b,.fui-c{color:blue}.plain,.fui-d{color:green}@media (min-width:40rem){.fui-b{display:flex}}}`},
		{[]string{"fui-c"}, `@layer base{}@layer ui{.fui-a.fui-b,.fui-c{color:blue}.plain,.fui-d{color:green}}`},
		{[]string{"fui-b", "fui-e"}, `@layer base{}@layer ui{.plain,.fui-d{color:green}@media (min-width:40rem){.fui-b{display:flex}.fui-e{display:none}}}`},
	} {
		present := bytes.Repeat([]byte{'0'}, len(plan.droppable))
		for _, c := range tc.active {
			if pos, ok := idx[c]; ok {
				present[pos] = '1'
			}
		}
		wantEqual(t, plan.prune(present), tc.want, fmt.Sprintf("active=%v", tc.active))
	}
}

func TestClassTokens(t *testing.T) {
	got := classTokens(`<p class="fui-a fui-a--x"><template><i class="fui-t"></i></template><b data-k="{fui-j}">`, nil)
	for _, w := range []string{"fui-a", "fui-a--x", "fui-t", "fui-j"} {
		_, ok := got[w]
		wantCond(t, ok, "missed "+w)
	}
	wantEqual(t, len(got), 4, "classTokens count")
}

func TestFirstPaintSubsetInlinesWhatThePageUses(t *testing.T) {
	registry.IsolateForTest(t)
	s := heavySubsetStyle(t, "fui-sub-used", "fui-sub-other")
	ds := newClassPageHost(s, "fui-sub-used")
	w := servePage(t, ds, "/")
	body := w.Body.String()
	m := mustMatch(t, subsetBundleRe, body, "subset bundle")
	wantEqual(t, m[1], s.Name(), "data-cui-bundle")
	wantContains(t, m[3], ".fui-sub-used")
	wantAbsent(t, m[3], "fui-unused-", ".fui-sub-other")
	wantHeaderContains(t, w, "Content-Security-Policy", cspHash(m[3]))
	wantCond(t, inlineAppRe.MatchString(body), "app.css not inlined beside subset")
	href := html.UnescapeString(m[2])
	wantContains(t, linkedPageBody(t, newClassPageHost(s, "fui-sub-used"), "/"), `href="`+href+`"`)
	wantContains(t, getOK(t, ds, href), ".fui-sub-other", "fui-unused-")
}

func TestFirstPaintSubsetOverBudgetLinks(t *testing.T) {
	registry.IsolateForTest(t)
	s := heavySubsetStyle(t)
	ds := newClassPageHost(s, unusedClasses(2000)...)
	servePage(t, ds, "/")
	body := servePage(t, ds, "/").Body.String()
	_, blk := onlyCachedBundle(t, &ds.firstPaint.blocks().subsets)
	wantCond(t, !blk.ok && blk.tagHTML == "" && len(blk.tagFlate) == 0 && blk.body == "", "expected empty negative subset cache")
	mustCond(t, !subsetBundleRe.MatchString(body) && !inlineAppRe.MatchString(body), "over-budget subset inlined")
	wantContains(t, body, `rel="stylesheet" href="/__gofastr/comp/`+s.Name()+`.css?v=`)
}

func TestFirstPaintInvalidSubset(t *testing.T) {
	out := (&UIHost{}).buildSubsetBlock(bundleBlock{prunePlan: &cssPrunePlan{roots: []cssRuleNode{{alwaysKeep: true, raw: "</style>"}}}, fullURL: "/full.css"}, nil)
	mustCond(t, !out.ok && out.tagHTML == "" && out.href == "", "unsafe subset must leave empty entry")
}

func TestFirstPaintSubsetLinksAppWhenCombinedHeadExceedsBudget(t *testing.T) {
	registry.IsolateForTest(t)
	s := heavySubsetStyle(t)
	ds := newClassPageHost(s, unusedClasses(1050)...)
	w := servePage(t, ds, "/")
	body := w.Body.String()
	m, scheme := mustMatch(t, subsetBundleRe, body, "subset"), mustMatch(t, inlineSchemeRe, body, "scheme")
	mustCond(t, gzipLen(m[3])+gzipLen(scheme[1]) <= firstPaintBudget, "subset+scheme exceeds budget")
	appBlk, _ := ds.appCSSBlock()
	mustCond(t, gzipLen(scheme[1], m[3], appBlk.body) > firstPaintBudget, "fixture must cross combined budget")
	mustCond(t, !inlineAppRe.MatchString(body), "app.css must stay linked")
	wantContains(t, body, `id="cui-app-css"`, `href="/__gofastr/app.css?v=`)
	policy := w.Header().Get("Content-Security-Policy")
	wantAbsent(t, policy, appBlk.hash)
	wantContains(t, policy, cspHash(m[3]), cspHash(scheme[1]))
}

func TestFirstPaintFittingBundleShipsWhole(t *testing.T) {
	registry.IsolateForTest(t)
	name := uniqueName("fp-whole")
	s := registry.RegisterStyle(name, func(th style.Theme) string {
		return style.NewComponentSheet(name, th).Rule(".fui-whole-a").Set("color", "red").End().Rule(".fui-whole-b").Set("color", "blue").End().MustBuild()
	})
	body := servePage(t, newClassPageHost(s, "fui-whole-a"), "/").Body.String()
	m := mustMatch(t, inlineBundleRe, body, "whole inline bundle")
	mustCond(t, !subsetBundleRe.MatchString(body), "fitting bundle produced subset")
	wantContains(t, m[2], ".fui-whole-b")
}

func TestFirstPaintSubsetKeepsLateClasses(t *testing.T) {
	registry.IsolateForTest(t)
	registry.RegisterBehavior("fp-sub-beh", `el.classList.add('fui-sub-beh')`, registry.Markers("[data-fp-sub-beh]"))
	s := heavySubsetStyle(t, "fui-sub-used", "fui-sub-widget", "fui-sub-beh")
	p, ok := newClassPageHost(s, "fui-sub-used").planFirstPaint([]string{s.Name()}, `<p class="fui-sub-used" data-cui-comp="`+s.Name()+`"></p>`, `<div class="fui-sub-widget"></div>`)
	mustCond(t, ok && p.comp != nil && p.comp.href != "", "no subset planned")
	wantContains(t, p.comp.body, ".fui-sub-used", ".fui-sub-widget", ".fui-sub-beh")
}

func TestFirstPaintSubsetSeesWidgetChrome(t *testing.T) {
	registry.IsolateForTest(t)
	widget.MountBuilder(router.New(), widget.New("fp-sub-dialog").Mount(widget.Center).Hidden().DeepLink("modal", "fp-sub").Slot("body", htmlComp(`<p class="fui-sub-widget">w</p>`)))
	s := heavySubsetStyle(t, "fui-sub-used", "fui-sub-widget")
	body := servePage(t, newClassPageHost(s, "fui-sub-used"), "/?modal=fp-sub").Body.String()
	wantContains(t, body, `class="fui-sub-widget"`)
	wantContains(t, mustMatch(t, subsetBundleRe, body, "subset bundle")[3], ".fui-sub-widget")
}

// --- Sheet shortening & fallback stripping ---

func TestJoinKitLayers(t *testing.T) {
	const head = "@layer gofastr-reset,gofastr-kit,gofastr-app;@layer gofastr-kit{"
	for _, c := range []struct {
		name, want string
		sheets     []string
	}{
		{"a run of kit sheets", head + "a{b:c}d{e:f}}", []string{head + "a{b:c}}", head + "d{e:f}}"}},
		{"an owned sheet keeps its place", head + "a{b:c}}\nx{y:z}\n" + head + "d{e:f}}", []string{head + "a{b:c}}", "x{y:z}", head + "d{e:f}}"}},
		{"a sheet with a brace too many", head + "a{b:c}}\n" + head + "d{e:f}}}\n" + head + "g{h:i}}", []string{head + "a{b:c}}", head + "d{e:f}}}", head + "g{h:i}}"}},
		{"a sheet that ends in a selector", head + "a{b:c}x}\n" + head + "d{e:f}}", []string{head + "a{b:c}x}", head + "d{e:f}}"}},
		{"a brace in a string", head + `a{content:"}"}d{e:f}}`, []string{head + `a{content:"}"}}`, head + "d{e:f}}"}},
	} {
		wantEqual(t, joinKitLayers(c.sheets), c.want, c.name)
	}
}

func TestDropFallbacks(t *testing.T) {
	has := map[string]bool{"set": true, "too": true}
	for in, want := range map[string]string{
		"a{b:var(--set,4px)}": "a{b:var(--set)}", "a{b:var(--unset,4px)}": "a{b:var(--unset,4px)}",
		"a{b:var(--unset,var(--set,4px))}": "a{b:var(--unset,var(--set))}", "a{--b:var(--set,var(--b,var(--too,4px)))}": "a{--b:var(--set,var(--b,var(--too)))}",
		"a{b:var(--set,calc(1px + var(--too,2px)))c}": "a{b:var(--set,calc(1px + var(--too)))c}", `a{b:var(--set,")")c}`: "a{b:var(--set)c}",
		`a{content:"var(--set,4px)"}`: `a{content:"var(--set,4px)"}`, `.a\"b{c:"var(--set,4px)"}`: `.a\"b{c:"var(--set,4px)"}`,
		"a{b:var(--set,VAR(--b))}": "a{b:var(--set,VAR(--b))}", "a{b:var(--set,env())}": "a{b:var(--set,env())}",
		"a{b:var(--set,!)}": "a{b:var(--set,!)}", "a{b:var(--set,;)}": "a{b:var(--set,;)}",
		"a{b:url(var(--set,4px))}": "a{b:url(var(--set,4px))}", "a{b:my-var(--set,4px)}": "a{b:my-var(--set,4px)}",
		"a{b:var(--set-2,4px) var(--set)}": "a{b:var(--set-2,4px) var(--set)}", "a{b:var(--set,4px": "a{b:var(--set,4px",
	} {
		wantEqual(t, dropFallbacks(in, has), want, in)
	}
}

func TestShortenSheetsLeavesReadableCSS(t *testing.T) {
	sheets, tokens := []string{"a { b: var(--set, 4px); }", "c { d: e; }"}, map[string]bool{"set": true}
	wantEqual(t, shortenSheets(sheets, tokens, false), sheets[0]+"\n"+sheets[1], "unminified")
	wantAbsent(t, shortenSheets(sheets, tokens, true), "4px")
}

func TestMarkUnsure(t *testing.T) {
	for value, want := range map[string]bool{
		"4px": false, `"a;b",serif`: false, "cubic-bezier(0.4,0,1,1)": false, "rgb(0 0 0 / 50%)": false,
		"": true, " ": true, "initial": true, "INHERIT": true, "unset!important": true, "revert-layer": true,
		"var(--b)": true, "0 0 var(--b,1px)": true, `";" var(--b)`: true, "url(a;b) var(--b)": true,
		"red !x": true, "/**/initial": true, "1 /*;*/ var(--b)": true, `\} var(--b)`: true,
		"[a;b] var(--b)": true, "{a:b;c:d} var(--b)": true, "[a;b]": false,
		`\69nitial`: true, `\69 nitial`: true, "\\69\r\nnitial": true, `\000069nitial`: true, `v\61r(--b)`: true, `"\69nitial"`: false,
		"calc(1px + env(b))": true, "attr(b)": true, "if(b)": true, "--fn(1)": true,
	} {
		for _, css := range []string{"x{--a:" + value + "}", "x{--a : " + value + ";c:d}", "y{e:var(--a,f)}x{--a:1;--a:" + value + "}"} {
			got := map[string]bool{}
			markUnsure(css, got)
			wantEqual(t, got["a"], want, css)
		}
	}
}

func TestPlainTokensNeedCSSThatReadsOneWay(t *testing.T) {
	registry.IsolateForTest(t)
	th := style.DefaultTheme()
	for css, want := range map[string]bool{
		"x{y:z}": true, `.a\[b\]{c:url(d;e) "(" '\'' /*(*/}`: true, `x{y:"a\` + "\n" + `b"}`: true, "x{y:url( 'a b' )}": true,
		"x{y:rgb(0 0 0}": false, "x{y:Inter)}": false, "x}": false, "x{y:calc(]}": false, "x{y:([)]}": false, "x{": false,
		`x{y:"a}`: false, "x{y:'a\nb'}": false, `x{y:z\;a:b}`: false, `x{y:z\`: false, "x{}/*": false,
		"x{y:url(a b)}": false, "x{y:url(a(b)}": false, `x{y:url(a"b)}`: false, "x{y:url(a": false,
	} {
		wantEqual(t, plainTokens(th, css)["spacing-md"], want, css)
	}
	registry.RegisterStyle("fp-short-open", func(style.Theme) string { return ".o{a:calc(1px;b:c}" }, registry.WithUnlayeredCSS())
	wantEqual(t, len(plainTokens(th, "x{y:z}")), 0, "tokens with unclosed bracket")
}

func TestMarkUnsureReadsEscapedNames(t *testing.T) {
	for _, name := range []string{`--spacing\-md`, `\--spacing-md`, `--\73pacing-md`, `--\73 pacing-md`, "--spacing-md/**/"} {
		got := map[string]bool{}
		markUnsure(`.w-1\/2,.a\:b{c:"\\"}x{`+name+`:initial}`, got)
		wantEqual(t, got["spacing-md"], true, name)
	}
	for in, css := range map[string]string{
		"an @property rule": `@property --spacing-md{syntax:"*";inherits:false}`, "@keyframes": "@keyframes k{0%{a:b}to{--spacing-md:9px}}",
		"a quoted name": `@keyframes "{\"{" /*{*/ {to{--spacing-md:9px}}`, "a name in '": `@keyframes '{"{' {to{--spacing-md:9px}}`,
		"prefixed @KEYFRAMES": "@-webkit-KEYFRAMES k {to{--spacing-md/**/ :9px}}",
	} {
		got := map[string]bool{}
		markUnsure("x{--spacing-sm:1px}"+css+"y{--spacing-lg:1px;a:var(--spacing-xl)}", got)
		wantCond(t, maps.Equal(got, map[string]bool{"spacing-md": true}), in)
	}
}

func TestInlineSheetsKeepTheFallbacksTheyNeed(t *testing.T) {
	if !minify.Enabled() {
		t.Skip("inline block shortened only when CSS is minified")
	}
	registry.IsolateForTest(t)
	kit := registry.RegisterStyle("fp-short-kit", func(style.Theme) string {
		return `.k { a: var(--spacing-md, 1px); b: var(--spacing-xl, 2px); c: var(--color-info, red); d: var(--color-accent, blue); e: var(--spacing-lg, 3px); f: var(--ui-mine, 4px); g: var(--color-surface, tan); h: var(--spacing-sm, 5px); i: var(--spacing-xs, 6px); }`
	})
	owned := registry.RegisterStyle("fp-short-owned", func(style.Theme) string { return `.o { --spacing-lg: initial; }` }, registry.WithUnlayeredCSS())
	registry.RegisterStyle("fp-short-later", func(style.Theme) string { return `.l { --spacing-xs: initial; }` }, registry.WithUnlayeredCSS())
	ds := newTestUIHostForMany(kit, owned)
	th := style.DefaultTheme()
	th.Colors.Info, th.Colors.Accent.Value, th.DarkColors = style.Color{}, "var(--brand)", map[string]string{"surface": "var(--brand-dark)"}
	ds.App.Theme = &th
	ds.customCSS += "\n.x { --spacing-xl: initial; } .y { --spacing-sm: var(--mine); }"
	wantContains(t, mustMatch(t, inlineBundleRe, servePage(t, ds, "/").Body.String(), "inline bundle")[2],
		".k{a:var(--spacing-md);b:var(--spacing-xl,2px);c:var(--color-info,red);d:var(--color-accent,blue);e:var(--spacing-lg,3px);f:var(--ui-mine,4px);g:var(--color-surface,tan);h:var(--spacing-sm,5px);i:var(--spacing-xs,6px)}")
	wantContains(t, kit.Entry().ServedCSSFor(th), "a:var(--spacing-md,1px)")
}

// --- First-paint benchmarks ---

type paintPage struct {
	names  []string
	markup string
}

func kitPages(ds *UIHost, n int) []paintPage {
	th, h := ds.activeThemeHash()
	all := registry.All()
	slices.SortFunc(all, func(a, b *registry.Entry) int { return strings.Compare(a.Name, b.Name) })
	r, pages := randv2.New(randv2.NewPCG(1, 2)), make([]paintPage, n)
	for i := range pages {
		var markup strings.Builder
		picked := r.Perm(len(all))[:min(len(all), 12+r.IntN(29))]
		slices.Sort(picked)
		for _, at := range picked {
			pages[i].names = append(pages[i].names, all[at].Name)
			for _, m := range benchClassRe.FindAllStringSubmatch(all[at].ServedCSSForHash(th, h), -1) {
				if r.IntN(3) == 0 {
					fmt.Fprintf(&markup, `<i class="%s"></i>`, m[1])
				}
			}
		}
		pages[i].markup = markup.String()
	}
	return pages
}

func liveHeapMiB() float64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return float64(m.HeapAlloc) / (1 << 20)
}

func newPaintBenchHost(b *testing.B, cfg FirstPaintCacheConfig) *UIHost {
	b.Helper()
	ds := sweepPageExportHost()
	WithFirstPaintCache(cfg)(ds)
	if _, ok := ds.appCSSBlock(); !ok {
		b.Fatal("no app.css block")
	}
	ds.behaviorClassTokens()
	return ds
}

func BenchmarkFirstPaintCold(b *testing.B) {
	ds := newPaintBenchHost(b, FirstPaintCacheConfig{Mode: FirstPaintCacheOff})
	pages, i := kitPages(ds, 256), 0
	for b.Loop() {
		p := &pages[i%len(pages)]
		ds.planFirstPaint(p.names, p.markup)
		i++
	}
}

func BenchmarkFirstPaintWarm(b *testing.B) {
	for _, n := range []int{32, 256} {
		for _, tc := range []struct {
			name string
			cfg  FirstPaintCacheConfig
		}{{"default", FirstPaintCacheConfig{}}, {"max=4MiB", FirstPaintCacheConfig{MaxBytes: 4 << 20}}, {"max=none", FirstPaintCacheConfig{MaxBytes: math.MaxInt64}}} {
			b.Run(fmt.Sprintf("pages=%d/%s", n, tc.name), func(b *testing.B) { benchWarmPages(b, tc.cfg, n) })
		}
	}
}

func benchWarmPages(b *testing.B, cfg FirstPaintCacheConfig, n int) {
	ds := newPaintBenchHost(b, cfg)
	pages, z := kitPages(ds, n), randv2.NewZipf(randv2.New(randv2.NewPCG(3, 4)), 1.2, 4, uint64(n-1))
	draw := func() { p := &pages[z.Uint64()]; ds.planFirstPaint(p.names, p.markup) }
	for range 4 * n {
		draw()
	}
	for b.Loop() {
		draw()
	}
	store := ds.firstPaint.blocks()
	counted, held, entries := float64(store.bytes)/(1<<20), liveHeapMiB(), len(store.full.entries)+len(store.subsets.entries)
	store.full, store.subsets = paintIndex{}, paintIndex{}
	b.ReportMetric(held-liveHeapMiB(), "heap-MiB")
	b.ReportMetric(counted, "counted-MiB")
	b.ReportMetric(float64(entries), "entries")
	runtime.KeepAlive(pages)
}
