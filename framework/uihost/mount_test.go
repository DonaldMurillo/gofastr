package uihost

import (
	"context"
	"encoding/json"
	stdhtml "html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/compute"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	_ "github.com/DonaldMurillo/gofastr/framework/ui"
)

// Shared test components & helpers referenced across uihost tests.

type testHeaderComp struct{}

func (t *testHeaderComp) Render() render.HTML {
	return html.Header(html.HeaderConfig{}, render.Text("Test Site"))
}

type testFooterComp struct{}

func (t *testFooterComp) Render() render.HTML {
	return html.Footer(html.FooterConfig{}, render.Text("© 2025"))
}

type testHomeComp struct{}

func (t *testHomeComp) Render() render.HTML {
	return html.Div(html.DivConfig{},
		html.Heading(html.HeadingConfig{Level: 1}, render.Text("Home Page")),
		html.Paragraph(html.TextConfig{}, render.Text("Welcome!")),
	)
}

type testClickButton struct{ Label string }

func (b *testClickButton) Render() render.HTML {
	return html.Button(html.ButtonConfig{Label: b.Label, ExtraAttrs: html.OnClick("do-click")})
}
func (b *testClickButton) Actions() {
	component.On("click", func(ctx *component.ComponentContext) { _ = ctx })
}

type actionTestComp struct {
	html    string
	actions func()
}

func (c *actionTestComp) Render() render.HTML { return render.Raw(c.html) }
func (c *actionTestComp) Actions()            { c.actions() }

type describedHomeComp struct{}

func (d *describedHomeComp) Render() render.HTML {
	return html.Div(html.DivConfig{}, html.Heading(html.HeadingConfig{Level: 1}, render.Text("Home")))
}
func (d *describedHomeComp) ScreenTitle(context.Context) string { return "Home" }
func (d *describedHomeComp) ScreenDescription(context.Context) string {
	return "Welcome to the test site"
}

type silentHomeComp struct{}

func (s *silentHomeComp) Render() render.HTML {
	return html.Div(html.DivConfig{}, html.Heading(html.HeadingConfig{Level: 1}, render.Text("Silent")))
}

func newTestUIHost() *UIHost {
	a := app.NewApp("Test App")
	a.SetDefaultLayout(chromeTestLayout("main", &testHeaderComp{}, nil, &testFooterComp{}))
	a.RegisterScreen(app.NewScreen("/", &testHomeComp{}).WithTitle("Home").WithDescription("Home page"), nil)
	return New(a)
}

func newTestUIHostWithCSS() *UIHost {
	ds := newTestUIHost()
	ds.customCSS = "body { background: red; }"
	return ds
}

func newTestUIHostWithMultipleRoutes() *UIHost {
	ds := newTestUIHost()
	ds.App.RegisterScreen(app.NewScreen("/about", &testHomeComp{}).WithTitle("About").WithDescription("About page"), nil)
	return ds
}

func assertContains(t *testing.T, doc, substr string)    { t.Helper(); wantHeadContains(t, doc, substr) }
func assertNotContains(t *testing.T, doc, substr string) { t.Helper(); wantHeadAbsent(t, doc, substr) }
func withoutPageMetadataMarkers(s string) string {
	return strings.ReplaceAll(s, ` data-cui-page-meta=""`, "")
}

func truncate(s string, max int) string {
	if len(s) > max {
		return s[:max] + "..."
	}
	return s
}

func sessionCookieValue(rec *httptest.ResponseRecorder) string {
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieSecureName || c.Name == sessionCookieDevName {
			return c.Value
		}
	}
	return ""
}

func manifestEntries(t *testing.T, ds *UIHost) []map[string]any {
	t.Helper()
	body := ds.buildRouteScript(context.Background())
	start, end := strings.IndexByte(body, '['), strings.LastIndexByte(body, ']')
	if start < 0 || end <= start {
		t.Fatalf("no manifest JSON array in %q", body)
	}
	var raw []map[string]any
	if err := json.Unmarshal([]byte(body[start:end+1]), &raw); err != nil {
		t.Fatalf("parse manifest: %v", err)
	}
	return raw
}

type testPresenceUser struct{ id, email string }

func (u *testPresenceUser) GetID() string    { return u.id }
func (u *testPresenceUser) GetEmail() string { return u.email }

type docRoomComp struct{ id string }

func (c *docRoomComp) SetParams(m map[string]string)           { c.id = m["id"] }
func (c *docRoomComp) PresenceTopics(context.Context) []string { return []string{"doc:" + c.id} }
func (c *docRoomComp) Render() render.HTML                     { return render.HTML("<h1>Doc " + c.id + "</h1>") }

func newDocRoomHost(t *testing.T) *UIHost {
	t.Helper()
	a := app.NewApp("rooms")
	a.Register("/", &testHomeComp{}, nil)
	a.Register("/docs/{id}", &docRoomComp{}, nil)
	return New(a)
}

var sseMetaRe = regexp.MustCompile(`<meta name="gofastr-sse" content="([^"]+)">`)

func loadRoomPage(t *testing.T, ds *UIHost, path, user string) (string, *http.Cookie) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if user != "" {
		req = req.WithContext(handler.SetUser(req.Context(), &testPresenceUser{id: user, email: user + "@test.com"}))
	}
	rec := serveReq(ds, req)
	wantStatus(t, rec, http.StatusOK)
	m := sseMetaRe.FindStringSubmatch(rec.Body.String())
	if m == nil {
		t.Fatalf("GET %s: no gofastr-sse meta", path)
	}
	if val := sessionCookieValue(rec); val != "" {
		return stdhtml.UnescapeString(m[1]), &http.Cookie{Name: sessionCookieSecureName, Value: val}
	}
	t.Fatalf("GET %s: no session cookie", path)
	return "", nil
}

type routeSink struct {
	mu      sync.Mutex
	renders []string
	actions int
}

func (s *routeSink) render(p string) {
	s.mu.Lock()
	s.renders = append(s.renders, p)
	s.mu.Unlock()
}

type wikiComp struct {
	actionTestComp
	sink *routeSink
	path string
}

func (c *wikiComp) SetParams(m map[string]string) { c.path = m["path"]; c.sink.render(c.path) }
func (c *wikiComp) Render() render.HTML           { return render.Raw("<p>wiki:" + c.path + "</p>") }
func (c *wikiComp) ComponentID() string           { return "routecanon-wiki" }

func publicOnly(byParam bool) app.Policy {
	return app.PolicyFunc(func(ctx context.Context) app.Decision {
		m, ok := app.MatchFromContext(ctx)
		if !ok {
			return app.Decision{Kind: app.DecisionBlock, Status: http.StatusForbidden}
		}
		where := m.Path()
		if byParam {
			where = "/wiki/" + m.Param("path")
		}
		if strings.HasPrefix(where, "/wiki/public/") {
			return app.Decision{Kind: app.DecisionAllow}
		}
		return app.Decision{Kind: app.DecisionBlock, Status: http.StatusForbidden}
	})
}

func naivePublicOnly() app.Policy {
	return app.PolicyFunc(func(ctx context.Context) app.Decision {
		m, ok := app.MatchFromContext(ctx)
		if !ok || !strings.HasPrefix(m.Path(), "/wiki/public") {
			return app.Decision{Kind: app.DecisionBlock, Status: http.StatusForbidden}
		}
		return app.Decision{Kind: app.DecisionAllow}
	})
}

func wikiHostWith(t *testing.T, policy app.Policy) (*UIHost, *routeSink) {
	t.Helper()
	sink := &routeSink{}
	comp := &wikiComp{sink: sink, actionTestComp: actionTestComp{actions: func() {
		component.On("read", func(*component.ComponentContext) {
			sink.mu.Lock()
			sink.actions++
			sink.mu.Unlock()
		})
	}}}
	a := app.NewApp("routecanon")
	a.RegisterScreen(app.NewScreen("/", &testHomeComp{}).WithTitle("Home"), nil)
	a.RegisterScreen(app.NewScreen("/wiki/{path...}", comp).WithTitle("Wiki").WithPolicy(policy), nil)
	return New(a, WithPublicLLMMD()), sink
}

var uncleanShapes = []struct{ name, path string }{
	{"literal dot segment", "/wiki/public/../secret"},
	{"encoded dot segment", "/wiki/public/%2e%2e/secret"},
	{"mixed dot segment", "/wiki/public/.%2E/secret"},
	{"empty segment", "/wiki/public//../secret"},
}

var requestShapes = append(slices.Clone(uncleanShapes), struct{ name, path string }{
	"backslash dot segment", `/wiki/public\..\..\secret`,
})

// Local helpers for mount_test.go.

func newBareHomeHost(opts ...Option) *UIHost {
	return newTestHost(map[string]component.Component{"/": tkTitledDesc{htmlComp: "<main/>", title: "Home", desc: "h"}}, opts...)
}

func setDevEnv(t *testing.T, dev string) {
	t.Helper()
	t.Setenv("GOFASTR_DEV", dev)
	t.Setenv("GOFASTR_ENV", "")
	t.Setenv("GOFASTR_DEV_LIVERELOAD", "")
	t.Setenv("GOFASTR_DEV_LAYOUT", "")
}

func pollUntil(t *testing.T, cond func() bool, timeout time.Duration, msg string) {
	t.Helper()
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting: %s", msg)
}

func startSSE(ds *UIHost, target, token string, user *testPresenceUser) (func(), <-chan struct{}) {
	ctx, cancel := context.WithCancel(context.Background())
	if user != nil {
		ctx = handler.SetUser(ctx, user)
	}
	req := httptest.NewRequest(http.MethodGet, target, nil).WithContext(ctx)
	req.AddCookie(&http.Cookie{Name: "__Host-gofastr-session", Value: token})
	done := make(chan struct{})
	go func() { ds.handleSSE(httptest.NewRecorder(), req); close(done) }()
	return cancel, done
}

func openStream(t *testing.T, ds *UIHost, sseURL string, cookie *http.Cookie, user string) {
	t.Helper()
	var u *testPresenceUser
	if user != "" {
		u = &testPresenceUser{id: user, email: user + "@test.com"}
	}
	cancel, done := startSSE(ds, sseURL, cookie.Value, u)
	t.Cleanup(func() { cancel(); <-done })
}

func waitNoJoin(t *testing.T, ds *UIHost, topic, why string) {
	t.Helper()
	time.Sleep(80 * time.Millisecond)
	if r := ds.Islands.PresenceRoster(topic); len(r) != 0 {
		t.Fatalf("SECURITY: %s joined %s: %v", why, topic, r)
	}
}

func registerTestBehavior(t *testing.T) {
	t.Helper()
	registry.IsolateForTest(t)
	registry.RegisterBehavior("beh", `(function(){});`, registry.Markers("[data-x]"), registry.Requires("action"))
}

func checkDictateBefore(t *testing.T, label, body, marker string) {
	t.Helper()
	tplAt, markAt := strings.Index(body, `<template data-cui-dictate-button="">`), strings.Index(body, marker)
	if tplAt < 0 || markAt < 0 || tplAt > markAt {
		t.Fatalf("%s dictate template ordering invalid (tplAt=%d %s@%d):\n%s", label, tplAt, marker, markAt, body)
	}
}

func newMatchApp() *app.App {
	a := app.NewApp("matchapp")
	a.Register("/session/{sessionId}", &paramJSONComp{}, nil)
	a.Register("/session/{sessionId}/operator", &paramJSONComp{}, nil)
	return a
}

type matchProbe struct {
	match   app.Match
	matched bool
}

func (p *matchProbe) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.match, p.matched = app.MatchFromContext(r.Context())
		next.ServeHTTP(w, r)
	})
}

func newMatchRouter() (*router.Router, *matchProbe) {
	ds := New(newMatchApp())
	probe := &matchProbe{}
	rt := router.New()
	rt.Use(ds.RouteMatchMiddleware())
	rt.Use(probe.middleware)
	ds.Mount(rt)
	return rt, probe
}

type matchPolicy struct {
	saw      bool
	param    string
	screenID string
}

func (p *matchPolicy) Decide(ctx context.Context) app.Decision {
	if m, ok := app.MatchFromContext(ctx); ok {
		p.saw, p.param, p.screenID = true, m.Param("id"), m.ScreenID()
	}
	return app.Decision{}
}

func newPolicyMatchHost() (*UIHost, *matchPolicy) {
	a := app.NewApp("policyapp")
	pol := &matchPolicy{}
	a.RegisterScreen(app.NewScreen("/thing/{id}", &paramJSONComp{}).WithPolicy(pol), nil)
	return New(a), pol
}

type sinkParamComp struct {
	sink     *routeSink
	key, val string
}

func (c *sinkParamComp) SetParams(m map[string]string) { c.val = m[c.key]; c.sink.render(c.val) }
func (c *sinkParamComp) Render() render.HTML           { return render.Text(c.val) }

func routeParamHost() (*UIHost, *routeSink) {
	sink := &routeSink{}
	a := app.NewApp("routeparam")
	a.RegisterScreen(app.NewScreen("/", &testHomeComp{}).WithTitle("Home"), nil)
	a.RegisterScreen(app.NewScreen("/docs/{slug}", &sinkParamComp{sink: sink, key: "slug"}).WithTitle("Doc"), nil)
	a.RegisterScreen(app.NewScreen("/files/{rest...}", &sinkParamComp{sink: sink, key: "rest"}).WithTitle("File"), nil)
	return New(a), sink
}

// Core UIHost rendering, errors, runtime, SSE, sessions, CSS, route graph & actions

func TestUIHostServesPages(t *testing.T) {
	wantHeadContains(t, getOK(t, newTestUIHost(), "/"), "Home Page", "Test Site", "© 2025")
}

func TestUIHost404(t *testing.T) {
	wantStatus(t, get(newTestUIHost(), "/nonexistent"), http.StatusNotFound)
}

func TestDefaultErrorPagesStyleHomeLink(t *testing.T) {
	const styled = `<a class="fui-button fui-button--primary" href="/">Back to home</a>`
	ds, bare := newTestUIHost(), New(app.NewApp("x"))
	for _, tc := range []struct {
		status int
		ct     string
		run    func(*httptest.ResponseRecorder)
	}{
		{http.StatusNotFound, "", func(w *httptest.ResponseRecorder) { ds.ServeHTTP(w, httptest.NewRequest("GET", "/no/such/route", nil)) }},
		{http.StatusInternalServerError, "", func(w *httptest.ResponseRecorder) {
			ds.serveError(w, httptest.NewRequest("GET", "/boom", nil), "/boom")
		}},
		{http.StatusMethodNotAllowed, "", func(w *httptest.ResponseRecorder) {
			w.Header().Set("Allow", "GET")
			ds.serveMethodNotAllowedPage(w, httptest.NewRequest("POST", "/", nil))
		}},
		{http.StatusNotFound, "", func(w *httptest.ResponseRecorder) {
			bare.serveNotFound(w, httptest.NewRequest("GET", "/nope", nil), "/nope")
		}},
		{http.StatusInternalServerError, "", func(w *httptest.ResponseRecorder) {
			bare.serveError(w, httptest.NewRequest("GET", "/boom", nil), "/boom")
		}},
		{http.StatusInternalServerError, "text/html; charset=utf-8", func(w *httptest.ResponseRecorder) {
			bare.serveServerError(w, httptest.NewRequest("GET", "/boom", nil), "/boom")
		}},
	} {
		w := httptest.NewRecorder()
		tc.run(w)
		wantStatus(t, w, tc.status)
		if tc.ct != "" {
			wantHeader(t, w, "Content-Type", tc.ct)
		}
		wantContains(t, w.Body.String(), styled)
	}
}

type pathEchoNotFound struct{}

func (pathEchoNotFound) Render() render.HTML { return render.HTML("<div>generic 404</div>") }
func (pathEchoNotFound) RenderNotFound(path string) render.HTML {
	return render.HTML("<div>no route: " + path + "</div>")
}

func TestNotFoundRendererReceivesPath(t *testing.T) {
	ds := newTestUIHost()
	ds.notFoundScreen = pathEchoNotFound{}
	w := get(ds, "/no/such/route")
	wantStatus(t, w, http.StatusNotFound)
	wantContains(t, w.Body.String(), "no route: /no/such/route")
}

func TestUIHostInjectsRuntimeJS(t *testing.T) {
	assertContains(t, get(newTestUIHost(), "/").Body.String(), `<script defer src="/__gofastr/runtime.js?v=`)
}

func TestUIHostServesRuntimeJS(t *testing.T) {
	w := get(newTestUIHost(), "/__gofastr/runtime.js")
	wantStatus(t, w, http.StatusOK)
	wantHeaderContains(t, w, "Content-Type", "javascript")
	wantHeadContains(t, w.Body.String(), "__gofastr", "screenCache")
}

func TestUIHostInjectsSSEMetaTag(t *testing.T) {
	wantHeadContains(t, get(newTestUIHost(), "/").Body.String(), `name="gofastr-sse"`, "/__gofastr/sse?session=")
}

func TestUIHostSSERequiresSession(t *testing.T) {
	wantStatus(t, get(newTestUIHost(), "/__gofastr/sse"), http.StatusBadRequest)
}

func TestUIHostSSEStream(t *testing.T) {
	ds := newTestUIHost()
	sess := ds.CreateSession()
	ch, cancel := ds.Islands.Subscribe(sess.ID)
	defer cancel()
	go func() {
		time.Sleep(50 * time.Millisecond)
		ds.Islands.PushUpdate(island.IslandUpdate{IslandID: "live-feed-" + sess.ID, HTML: "<p>Live update!</p>"}, sess.ID)
	}()
	select {
	case update := <-ch:
		wantEqual(t, update.IslandID, "live-feed-"+sess.ID, "IslandID")
		wantContains(t, update.HTML, "Live update!")
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SSE update")
	}
}

func TestUIHostCreatesSession(t *testing.T) {
	ds := newTestUIHost()
	sess := ds.CreateSession()
	if sess.ID == "" || sess.Created.IsZero() || sess.Token == "" {
		t.Fatalf("incomplete session: %+v", sess)
	}
	if got, ok := ds.verifySessionToken(sess.Token); !ok || got != sess.ID {
		t.Errorf("verifySessionToken = %q, %v; want %q, true", got, ok, sess.ID)
	}
	if _, ok := ds.verifySessionToken(sess.ID); ok {
		t.Error("bare session id verified as a token")
	}
}

func TestPartialNavRemintsInvalidSession(t *testing.T) {
	ds := newTestUIHost()
	w := getWithSession(ds, "/", "sess-stale.123.forged", "X-Gofastr-Navigate", "1")
	wantStatus(t, w, http.StatusOK)
	newID := w.Header().Get("X-Gofastr-Session")
	if id, ok := ds.verifySessionToken(sessionCookieValue(w)); newID == "" || !ok || id != newID {
		t.Fatalf("re-minted cookie invalid: newID=%q id=%q ok=%v", newID, id, ok)
	}
	wantHeader(t, w, "Cache-Control", "no-store")

	w404 := getWithSession(ds, "/no-such-route", "sess-dead.1.forged", "X-Gofastr-Navigate", "1")
	wantStatus(t, w404, http.StatusNotFound)
	if w404.Header().Get("X-Gofastr-Session") == "" {
		t.Error("partial 404 with stale token did not emit X-Gofastr-Session")
	}
	wantHeader(t, w404, "Cache-Control", "no-store")
	wantHeader(t, getWithSession(ds, "/", ds.CreateSession().Token, "X-Gofastr-Navigate", "1"), "X-Gofastr-Session", "")
}

func TestSessionTokenPortableAcrossHosts(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	a, b, c := newTestUIHost(), newTestUIHost(), newTestUIHost()
	a.SetSessionKey(key)
	b.SetSessionKey(key)
	sess := a.CreateSession()
	if id, ok := b.verifySessionToken(sess.Token); !ok || id != sess.ID {
		t.Fatalf("replica B rejected replica A's token (%q, %v)", id, ok)
	}
	if _, ok := c.verifySessionToken(sess.Token); ok {
		t.Fatal("host with different key accepted token")
	}
}

func TestSessionTokenRotationAcceptsPreviousKey(t *testing.T) {
	oldKey := []byte("0123456789abcdef0123456789abcdef")
	newKey := []byte("fedcba9876543210fedcba9876543210")
	a, b, c := newTestUIHost(), newTestUIHost(), newTestUIHost()
	a.SetSessionKey(oldKey)
	b.SetSessionKeys(newKey, oldKey)
	c.SetSessionKey(newKey)

	pre := a.CreateSession()
	if id, ok := b.verifySessionToken(pre.Token); !ok || id != pre.ID {
		t.Fatalf("rotated host rejected previous-key token (%q, %v)", id, ok)
	}
	if _, ok := c.verifySessionToken(pre.Token); ok {
		t.Fatal("new-key-only host accepted previous-key token")
	}
	fresh := b.CreateSession()
	if id, ok := c.verifySessionToken(fresh.Token); !ok || id != fresh.ID {
		t.Fatalf("post-rotation token did not verify (%q, %v)", id, ok)
	}
}

func TestUIHostSessionIDsUniqueAtScale(t *testing.T) {
	ds := newTestUIHost()
	seen := make(map[string]struct{}, 5000)
	for i := range 5000 {
		s := ds.CreateSession()
		if _, dup := seen[s.ID]; dup {
			t.Fatalf("session ID collision at i=%d: %q", i, s.ID)
		}
		seen[s.ID] = struct{}{}
	}
}

func TestUIHostAutoSessionCookie(t *testing.T) {
	for _, c := range get(newTestUIHost(), "/").Result().Cookies() {
		if c.Name == "__Host-gofastr-session" {
			if !strings.HasPrefix(c.Value, "sess-") {
				t.Errorf("session cookie = %q, want prefix sess-", c.Value)
			}
			return
		}
	}
	t.Fatal("missing __Host-gofastr-session cookie")
}

func TestUIHostReuseSession(t *testing.T) {
	ds := newTestUIHost()
	cookie := get(ds, "/").Result().Cookies()[0]
	req2 := httptest.NewRequest("GET", "/", nil)
	req2.AddCookie(cookie)
	body := withoutPageMetadataMarkers(serveReq(ds, req2).Body.String())
	id, ok := ds.verifySessionToken(cookie.Value)
	if !ok {
		t.Fatalf("cookie %q does not verify", cookie.Value)
	}
	assertContains(t, body, "/__gofastr/sse?session="+id)
	assertNotContains(t, body, cookie.Value)
}

func TestUIHostSessionEndpoint(t *testing.T) {
	w := serve(newTestUIHost(), "POST", "/__gofastr/session")
	wantStatus(t, w, http.StatusOK)
	var result map[string]string
	if err := json.NewDecoder(w.Body).Decode(&result); err != nil {
		t.Fatalf("decode JSON: %v", err)
	}
	if !strings.HasPrefix(result["sessionId"], "sess-") {
		t.Errorf("sessionId = %q, want prefix sess-", result["sessionId"])
	}
}

func TestUIHostExtraScriptsInjectedBeforeBodyEnd(t *testing.T) {
	page := withoutPageMetadataMarkers(get(newBareHomeHost(WithExtraScripts("/__livereload.js", "/diag.js")), "/").Body.String())
	wantContains(t, page, `<script defer src="/__livereload.js"></script>`, `<script defer src="/diag.js"></script>`)
	rt, lr, end := strings.Index(page, `src="/__gofastr/runtime.js?v=`), strings.Index(page, `src="/__livereload.js"`), strings.LastIndex(page, "</body>")
	if !(rt > 0 && rt < lr && lr < end) {
		t.Fatalf("order invalid: runtime=%d livereload=%d body=%d", rt, lr, end)
	}
}

func TestUIHostNoExtraScriptsByDefault(t *testing.T) {
	assertNotContains(t, get(newTestUIHost(), "/").Body.String(), "/__livereload.js")
}

func TestUIHostAppCSSAlwaysEmitsRootVars(t *testing.T) {
	wantHeadContains(t, get(newBareHomeHost(), "/__gofastr/app.css").Body.String(),
		":root", "--color-primary:", "--color-text:", "--spacing-md:")
}

func TestUIHostAppCSSShipsFrameworkBuiltinCSS(t *testing.T) {
	wantHeadContains(t, get(newBareHomeHost(), "/__gofastr/app.css").Body.String(),
		".fui-visually-hidden", ".skip-link", ".skip-link:focus")
}

func TestUIHostCustomCSS(t *testing.T) {
	ds := newTestUIHostWithCSS()
	WithNoInlineFirstPaint()(ds)
	page := withoutPageMetadataMarkers(get(ds, "/").Body.String())
	wantContains(t, page, `<link rel="stylesheet" href="/__gofastr/app.css?v=`)
	wantAbsent(t, page, "body { background: red; }")

	cssRec := get(ds, "/__gofastr/app.css")
	wantStatus(t, cssRec, http.StatusOK)
	if !strings.HasPrefix(cssRec.Header().Get("Content-Type"), "text/css") {
		t.Errorf("Content-Type = %q, want text/css", cssRec.Header().Get("Content-Type"))
	}
	assertContains(t, cssRec.Body.String(), minify.ServedCSS("body { background: red; }"))
	for _, gone := range []string{"/__gofastr/theme.css", "/__gofastr/styles.css"} {
		wantStatus(t, get(ds, gone), http.StatusNotFound)
	}
}

func TestRouteGraphCarriesAlsoFrom(t *testing.T) {
	ds := newTestUIHostWithMultipleRoutes()
	ds.App.RegisterScreen(app.NewScreen("/about/new", &testHomeComp{}), nil)
	scr, _ := ds.App.Router.ScreenByPattern("/about/new")
	scr.Intercept = &app.Intercept{From: "/about", AlsoFrom: []string{"/"}, As: app.ScreenDrawer}

	assertContains(t, get(ds, "/__gofastr/manifest.js").Body.String(), `"intercept":{"from":"/about","also":["/"],"as":"drawer"}`)
	wantHeader(t, get(ds, "/about/new", "X-Gofastr-Navigate", "1", "X-Gofastr-Intercept", "1", "X-Gofastr-From", "/?tab=x"), "X-Gofastr-Overlay", "drawer")
}

func TestUIHostRouteGraph(t *testing.T) {
	ds := newTestUIHostWithMultipleRoutes()
	wantHeadAbsent(t, get(ds, "/").Body.String(), `id="gofastr-routes"`, `src="/__gofastr/routes.js"`)
	manifest := withoutPageMetadataMarkers(get(ds, "/__gofastr/manifest.js").Body.String())
	wantContains(t, manifest, `window.__gofastr_routes = [`, `"path":"/about"`)
	wantAbsent(t, manifest, `"title":`)
	wantStatus(t, get(ds, "/__gofastr/routes.js"), http.StatusNotFound)
}

func TestUIHostCompilesActions(t *testing.T) {
	js := newTestUIHost().CompileActions("btn-1", &testClickButton{Label: "Click me"})
	if js == "" {
		t.Error("expected non-empty compiled JS")
	}
	assertContains(t, js, "btn-1")
}

func TestUIHostInjectsActions(t *testing.T) {
	ds := newTestUIHost()
	ds.CompileActions("btn-1", &testClickButton{Label: "Click me"})
	wantHeadAbsent(t, get(ds, "/").Body.String(), `src="/__gofastr/actions.js"`, "btn-1")
	wantContains(t, get(ds, "/__gofastr/manifest.js").Body.String(), `"btn-1":"`)
}

func TestUIHostMountAutoCompilesScreenActions(t *testing.T) {
	a := app.NewApp("Actions App")
	a.RegisterScreen(app.NewScreen("/", &testClickButton{Label: "Click me"}), nil)
	ds := New(a)
	assertContains(t, get(ds, "/").Body.String(), `src="/__gofastr/manifest.js?v=`)
	wantHeadContains(t, getWithSession(ds, "/__gofastr/actions.js", ds.CreateSession().Token).Body.String(), `// Component: home`, `G.register(id, handlers)`)
}

func TestUIHostActionsEndpoint(t *testing.T) {
	ds := newTestUIHost()
	ds.CompileActions("btn-1", &testClickButton{Label: "Click me"})
	w := getWithSession(ds, "/__gofastr/actions.js", ds.CreateSession().Token)
	wantStatus(t, w, http.StatusOK)
	assertContains(t, w.Body.String(), "btn-1")
}

func TestUIHost_PathTraversalBlocked(t *testing.T) {
	dir := t.TempDir()
	mustNilErr(t, os.WriteFile(filepath.Join(dir, "safe.txt"), []byte("ok"), 0644))
	srv := httptest.NewServer(newBareHomeHost(WithStaticDir(dir)))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/../../../etc/passwd")
	if err != nil {
		t.Skipf("request error: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == 200 && strings.Contains(string(body), "root:") {
		t.Error("path traversal should be blocked")
	}
}

func TestUIHost_ServerActionInvokesHandler(t *testing.T) {
	called := false
	ds := newActionCompHost("test-action", func(*component.ComponentContext) { called = true })
	req := httptest.NewRequest(http.MethodPost, "/__gofastr/action", strings.NewReader(`{"action":"test-action","params":{},"componentId":"test-comp"}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: "__Host-gofastr-session", Value: ds.CreateSession().Token})
	rec := serveReq(ds, req)
	wantStatus(t, rec, http.StatusOK)
	if !called {
		t.Error("expected Go handler to be invoked")
	}
	var result map[string]any
	_ = json.NewDecoder(rec.Body).Decode(&result)
	wantEqual(t, result["status"], any("ok"), "status")
}

func TestUIHost_ServerActionUnknownComponent(t *testing.T) {
	wantStatus(t, postJSON(newBareHomeHost(), "/__gofastr/action", `{"action":"test","params":{},"componentId":"no-such-comp"}`), http.StatusNotFound)
}

func TestScreenDescriberMeta(t *testing.T) {
	a := app.NewApp("Test App")
	a.Register("/", &describedHomeComp{}, nil)
	wantHeadContains(t, get(New(a), "/").Body.String(), `<meta name="description" content="Welcome to the test site">`)
}

func TestNoMetaWithoutDescriber(t *testing.T) {
	a := app.NewApp("Test App")
	a.Register("/", &silentHomeComp{}, nil)
	wantHeadAbsent(t, get(New(a), "/").Body.String(), `<meta name="description"`)
}

// Dev live-reload & layout scripts

func TestUIHostAutoInjectsLiveReloadScriptWhenDev(t *testing.T) {
	setDevEnv(t, "1")
	wantContains(t, get(newBareHomeHost(), "/").Body.String(), `<script defer src="/__livereload.js"></script>`)
}

func TestLiveReloadScriptRunsBeforeTheAppsOwn(t *testing.T) {
	setDevEnv(t, "1")
	page := get(newBareHomeHost(WithExtraScripts("/extra.js")), "/").Body.String()
	if client, own := strings.Index(page, `src="/__livereload.js"`), strings.Index(page, `src="/extra.js"`); client < 0 || own < client {
		t.Fatalf("livereload@%d /extra.js@%d; want livereload first", client, own)
	}
}

func TestUIHostOmitsLiveReloadScriptByDefault(t *testing.T) {
	setDevEnv(t, "")
	wantAbsent(t, get(newBareHomeHost(), "/").Body.String(), "/__livereload.js")
}

func TestUIHostAddsLayoutLayerWhenDev(t *testing.T) {
	setDevEnv(t, "1")
	wantContains(t, get(newBareHomeHost(), "/").Body.String(), `<script defer src="/__devlayout.js"></script>`)
	t.Setenv("GOFASTR_DEV_LAYOUT", "0")
	wantAbsent(t, get(newBareHomeHost(), "/").Body.String(), "/__devlayout.js")
}

func TestStandaloneHostServesDevScripts(t *testing.T) {
	setDevEnv(t, "1")
	ds := newBareHomeHost()
	for _, u := range []string{"/__livereload.js", "/__devlayout.js"} {
		rec := get(ds, u)
		wantStatus(t, rec, http.StatusOK)
		wantHeaderContains(t, rec, "Content-Type", "javascript")
	}
}

// Behaviors, compute workers, dictate template & hot-path caches

func TestManifestJSCarriesBehaviors(t *testing.T) {
	registerTestBehavior(t)
	wantContains(t, getOK(t, actionsHost(), "/__gofastr/manifest.js"), `window.__gofastr_behaviors={"beh":{"s":["[data-x]"],"r":["action"]}}`)
}

func TestExportPageCarriesInlineBehaviorsBlock(t *testing.T) {
	registerTestBehavior(t)
	page, err := actionsHost().RenderStaticPage(context.Background(), "/plain")
	if err != nil {
		t.Fatal(err)
	}
	wantContains(t, page, `id="gofastr-behaviors"`, `"beh"`)
}

func TestLivePageHasNoInlineBehaviorsBlock(t *testing.T) {
	registerTestBehavior(t)
	page := get(actionsHost(), "/plain").Body.String()
	wantAbsent(t, page, `id="gofastr-behaviors"`)
	wantContains(t, page, "/__gofastr/manifest.js?v=")
}

func TestPreloadLinkForBehaviorMarker(t *testing.T) {
	registerTestBehavior(t)
	a := app.NewApp("BehPreload")
	a.Register("/mark", htmlComp(`<div data-x="1">marker</div>`), nil)
	wantContains(t, get(New(a), "/mark").Body.String(), `href="/__gofastr/runtime/beh.js?v=`)
}

func TestDataBlockOncePerPageLiveAndExport(t *testing.T) {
	registry.IsolateForTest(t)
	registry.RegisterDataBlock("gofastr-test-block", func() []byte { return []byte(`{"k":1}`) })
	ds := actionsHost()
	exported, err := ds.RenderStaticPage(context.Background(), "/plain")
	if err != nil {
		t.Fatal(err)
	}
	wantEqual(t, strings.Count(get(ds, "/plain").Body.String(), `id="gofastr-test-block"`), 1, "live data block count")
	wantEqual(t, strings.Count(exported, `id="gofastr-test-block"`), 1, "export data block count")
}

func TestUIHostServesComputeAssets(t *testing.T) {
	const worker = "self.onmessage=function(){}"
	compute.RegisterWorker("uihost-worker", []byte(worker))
	asset, _ := compute.LookupWorker("uihost-worker")
	ds := newTestUIHost()

	wantContains(t, getOK(t, ds, "/"), `id="gofastr-compute-assets"`, `"uihost-worker":{"js":"`+asset.Hash()+`"}`)
	rec := get(ds, "/__gofastr/compute/uihost-worker.js?v="+asset.Hash())
	wantStatus(t, rec, http.StatusOK)
	wantHeader(t, rec, "Content-Type", "application/javascript; charset=utf-8")
	wantEqual(t, rec.Body.String(), worker, "worker body")
}

func TestDictateTemplateInPartialsPartsAndStatic(t *testing.T) {
	dictateScreen := htmlComp(`<main><textarea id="note" data-cui-dictate=""></textarea></main>`)
	dictateAside := htmlComp(`<aside><textarea id="aside-note" data-cui-dictate=""></textarea></aside>`)

	a := app.NewApp("dictate-host")
	aside := app.NewOutlet("aside", app.OutletOptions{Deferred: true, Loading: &app.Loading{Show: app.LoadingComponent(render.Text("LOADING"))}})
	a.SetDefaultLayout(app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{aside}}, func(_ context.Context, l *app.LayoutTree) render.HTML {
		return render.Join(l.Primary(), l.Place(aside))
	}))
	a.RegisterScreen(app.NewScreen("/", htmlComp("HOME")), nil)
	a.RegisterScreen(app.NewScreen("/write", dictateScreen).Fill(aside, dictateAside), nil)
	ds := New(a)

	rec := get(ds, "http://localhost/write", "X-Gofastr-Navigate", "1", "X-Gofastr-Fills", "2", "X-Gofastr-From", "/")
	wantStatus(t, rec, http.StatusOK)
	checkDictateBefore(t, "envelope", rec.Body.String(), "data-cui-page-head=")

	plainApp := app.NewApp("dictate-plain")
	plainApp.Register("/", htmlComp("HOME"), nil)
	plainApp.Register("/write", dictateScreen, nil)
	checkDictateBefore(t, "plain partial", getOK(t, New(plainApp), "http://localhost/write", "X-Gofastr-Navigate", "1", "X-Gofastr-From", "/"), "data-cui-page-head=")

	partRec := getWithSession(ds, "http://localhost/write", sessionCookieValue(rec), "X-Gofastr-Navigate", "1", "X-Gofastr-Part", "l:shell#aside")
	wantStatus(t, partRec, http.StatusOK)
	wantContains(t, partRec.Body.String(), `<template data-cui-dictate-button="">`)

	htmlOut, _, err := ds.RenderStaticPageResult(context.Background(), "/write")
	if err != nil {
		t.Fatal(err)
	}
	checkDictateBefore(t, "static", htmlOut, "</body>")
}

func TestRouteScriptMarshaledOnce(t *testing.T) {
	ds := newTestUIHostWithMultipleRoutes()
	want := ds.buildRouteScript(context.Background())
	for range 4 {
		wantEqual(t, ds.buildRouteScript(context.Background()), want, "cached route script")
	}
	wantEqual(t, ds.routeMarshalCount.Load(), int64(1), "routeMarshalCount")
}

func TestCatalogScriptMarshaledOnce(t *testing.T) {
	registry.IsolateForTest(t)
	registry.RegisterStyle("uihost-hotpath-pin", func(style.Theme) string { return ".uihost-hotpath-pin{color:red}" })
	ds := newTestUIHostWithMultipleRoutes()
	want := catalogJSONScript(ds)
	if want == "" {
		t.Fatal("precondition: empty catalog")
	}
	for range 4 {
		wantEqual(t, catalogJSONScript(ds), want, "cached catalog")
	}
	wantEqual(t, ds.catalogMarshalCount.Load(), int64(1), "catalogMarshalCount")
}

func TestHasActionsShortCircuitsEmptiness(t *testing.T) {
	ds := newTestUIHost()
	if ds.HasActions() {
		t.Fatal("HasActions should be false when no actions compiled")
	}
	wantAbsent(t, ds.injectChrome(context.Background(), `<html><head></head><body>x</body></html>`, "/", "", ""), "/__gofastr/actions.js")
}

// Presence & declared-topic security

func TestHandleSSEPresenceAuthedUserRecords(t *testing.T) {
	ds := newTestUIHost()
	sess := ds.CreateSession()
	sig := url.QueryEscape(ds.signDeclaredTopics("alice", "doc:42", time.Now().Add(time.Hour)))
	cancel, done := startSSE(ds, "/__gofastr/sse?session="+sess.ID+"&declared=doc:42&dsig="+sig+"&user=attacker", sess.Token, &testPresenceUser{id: "alice", email: "alice@test.com"})

	var roster []island.PresenceMember
	pollUntil(t, func() bool { roster = ds.Islands.PresenceRoster("doc:42"); return len(roster) >= 1 }, time.Second, "authed user in roster")
	wantEqual(t, len(roster), 1, "roster len")
	wantEqual(t, roster[0].UserID, "alice", "roster UserID")
	wantEqual(t, roster[0].DisplayName, "alice@test.com", "roster DisplayName")

	cancel()
	<-done
	pollUntil(t, func() bool { return len(ds.Islands.PresenceRoster("doc:42")) == 0 }, time.Second, "roster empty after disconnect")
}

func TestHandleSSEPresenceAnonymousNoCrash(t *testing.T) {
	ds := newTestUIHost()
	sess := ds.CreateSession()
	sig := url.QueryEscape(ds.signDeclaredTopics("", "room", time.Now().Add(time.Hour)))
	cancel, done := startSSE(ds, "/__gofastr/sse?session="+sess.ID+"&declared=room&dsig="+sig, sess.Token, nil)
	defer func() { cancel(); <-done }()
	pollUntil(t, func() bool { return len(ds.Islands.PresenceRoster("room")) >= 1 }, time.Second, "anonymous presence")
}

func TestHandleSSEPresenceNoTopicNoPresence(t *testing.T) {
	ds := newTestUIHost()
	sess := ds.CreateSession()
	cancel, done := startSSE(ds, "/__gofastr/sse?session="+sess.ID, sess.Token, nil)
	defer func() { cancel(); <-done }()
	time.Sleep(50 * time.Millisecond)
	wantEqual(t, len(ds.Islands.PresenceRoster("anything")), 0, "roster len")
}

func TestInjectChromePresenceMetaTag(t *testing.T) {
	wantContains(t, newTestUIHost().injectChrome(context.Background(), `<html><head></head><body>x</body></html>`, "/p", "sess-123", "doc:42"),
		`&presence=doc%3A42`, `/__gofastr/sse?session=sess-123`)
}

func TestInjectChromeNoPresenceMetaTag(t *testing.T) {
	wantAbsent(t, newTestUIHost().injectChrome(context.Background(), `<html><head></head><body>x</body></html>`, "/p", "sess-123", ""), "&presence=")
}

func TestDeclaredTopicJoins(t *testing.T) {
	ds := newDocRoomHost(t)
	sseURL, cookie := loadRoomPage(t, ds, "/docs/42", "alice")
	wantContains(t, sseURL, "declared=doc%3A42")
	openStream(t, ds, sseURL, cookie, "alice")
	pollUntil(t, func() bool { return len(ds.Islands.PresenceRoster("doc:42")) == 1 }, time.Second, "declared topic joins")
}

func TestForgedDeclaredRefused(t *testing.T) {
	ds := newDocRoomHost(t)
	sseURL, cookie := loadRoomPage(t, ds, "/docs/42", "alice")

	openStream(t, ds, strings.Replace(sseURL, "declared=doc%3A42", "declared=doc%3A42%2Cdoc%3A7", 1), cookie, "alice")
	waitNoJoin(t, ds, "doc:7", "widened topic")
	waitNoJoin(t, ds, "doc:42", "tampered list")

	openStream(t, ds, sseURL, cookie, "bob")
	waitNoJoin(t, ds, "doc:42", "another user's signed list")

	u, _ := url.Parse(sseURL)
	q := u.Query()
	q.Set("dsig", ds.signDeclaredTopics("alice", "doc:42", time.Now().Add(-time.Minute)))
	u.RawQuery = q.Encode()
	openStream(t, ds, u.String(), cookie, "alice")
	waitNoJoin(t, ds, "doc:42", "expired signature")
}

func TestDeclaredSurvivesRotation(t *testing.T) {
	ds := newDocRoomHost(t)
	old := []byte("old-session-key-0123456789abcdef") // not-a-secret: test key
	ds.SetSessionKey(old)
	sseURL, _ := loadRoomPage(t, ds, "/docs/42", "alice")
	ds.SetSessionKeys([]byte("new-session-key-0123456789abcdef"), old) // not-a-secret: test key
	sess := ds.CreateSession()
	u, _ := url.Parse(sseURL)
	q := u.Query()
	q.Set("session", sess.ID)
	u.RawQuery = q.Encode()
	openStream(t, ds, u.String(), &http.Cookie{Value: sess.Token}, "alice")
	pollUntil(t, func() bool { return len(ds.Islands.PresenceRoster("doc:42")) == 1 }, time.Second, "rotated key joins")
}

func TestPresenceQueryNeedsHook(t *testing.T) {
	ds := newDocRoomHost(t)
	sess := ds.CreateSession()
	openStream(t, ds, "/__gofastr/sse?session="+sess.ID+"&presence=doc:9", &http.Cookie{Value: sess.Token}, "alice")
	waitNoJoin(t, ds, "doc:9", "unhooked ?presence=")

	ds.Islands.SetAuthorizeTopic(func(_ context.Context, topic string) bool { return topic == "doc:9" })
	sess2 := ds.CreateSession()
	openStream(t, ds, "/__gofastr/sse?session="+sess2.ID+"&presence=doc:9", &http.Cookie{Value: sess2.Token}, "alice")
	pollUntil(t, func() bool { return len(ds.Islands.PresenceRoster("doc:9")) == 1 }, time.Second, "hook admits topic")
}

func TestRefusedScreenDeclaresNothing(t *testing.T) {
	a := app.NewApp("rooms-guarded")
	a.Register("/", &testHomeComp{}, nil)
	alt := app.PolicyFunc(func(context.Context) app.Decision {
		return app.Decision{Kind: app.DecisionRenderAlt, AltFactory: func() component.Component { return &testHomeComp{} }}
	})
	a.RegisterScreen(app.NewScreen("/docs/{id}", &docRoomComp{}).WithPolicy(alt), nil)
	sseURL, _ := loadRoomPage(t, New(a), "/docs/42", "mallory")
	wantAbsent(t, sseURL, "declared=")
}

type missingDocComp struct{ docRoomComp }

func (c *missingDocComp) ScreenStatusCode() int { return http.StatusNotFound }

func TestNotFoundPageDeclaresNothing(t *testing.T) {
	a := app.NewApp("rooms-missing")
	a.Register("/", &testHomeComp{}, nil)
	a.Register("/docs/{id}", &missingDocComp{}, nil)
	req := httptest.NewRequest(http.MethodGet, "/docs/42", nil)
	req = req.WithContext(handler.SetUser(req.Context(), &testPresenceUser{id: "mallory", email: "mallory@test.com"}))
	rec := serveReq(New(a), req)
	wantStatus(t, rec, http.StatusNotFound)
	m := sseMetaRe.FindStringSubmatch(rec.Body.String())
	if m == nil {
		t.Fatal("no gofastr-sse meta on 404 page")
	}
	wantAbsent(t, m[1], "declared=")
}

// Route validation, RouteMatchMiddleware, canonicalization, params, trailing slash, NoSPA & synthetic requests

func TestMountPanicsOnRequiresNameNothingDeclares(t *testing.T) {
	a := app.NewApp("requires-check")
	a.RegisterScreen(app.NewScreen("/", htmlComp("<p>ok</p>")), nil)
	project, issue := app.NewKey[string]("project"), app.NewKey[string]("issue")
	g := app.NewScreenGroup("/x", nil)
	g.Resolve(project.From(func(context.Context) (string, error) { return "p", nil }))
	g.Requires(issue)
	g.Screen(app.NewScreen("/x", htmlComp("<p>ok</p>")), nil)
	a.Router.ScreenGroup(g)
	wantEqual(t, strings.TrimSpace(mustPanic(t, func() { New(a).Mount(router.New()) })),
		`app: group "/x/" requires resolver "issue", but no resolver for that key is visible to "/x"`, "Mount panic")
}

func TestRouteMatchMiddlewarePopulatesContext(t *testing.T) {
	rt, probe := newMatchRouter()
	wantStatus(t, get(rt, "/session/abc"), http.StatusOK)
	wantEqual(t, probe.matched, true, "matched")
	wantEqual(t, probe.match.Param("sessionId"), "abc", "sessionId")
	wantEqual(t, probe.match.ScreenID(), "/session/:sessionId", "ScreenID")
}

func TestRouteMatchMiddlewarePicksSubroute(t *testing.T) {
	rt, probe := newMatchRouter()
	_ = get(rt, "/session/abc/operator")
	wantEqual(t, probe.match.ScreenID(), "/session/:sessionId/operator", "ScreenID")
	wantEqual(t, probe.match.Param("sessionId"), "abc", "sessionId")
}

func TestRouteMatchMiddlewareTrailingSlash(t *testing.T) {
	rt, probe := newMatchRouter()
	_ = get(rt, "/session/abc/")
	wantEqual(t, probe.matched, true, "matched")
	wantEqual(t, probe.match.Param("sessionId"), "abc", "sessionId")
}

func TestRouteMatchMiddlewareUnknownStill404(t *testing.T) {
	rt, probe := newMatchRouter()
	wantStatus(t, get(rt, "/nope"), http.StatusNotFound)
	wantEqual(t, probe.matched, false, "matched")
}

func deadSessionGuard(ds *UIHost, gone component.Component) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if m, ok := app.MatchFromContext(r.Context()); ok && m.Param("sessionId") == "dead" {
				ds.RenderScreen(w, r, gone, ScreenResponse{Status: http.StatusGone})
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func TestMatchGuardRendersRecoveryScreen(t *testing.T) {
	ds := New(newMatchApp())
	rt := router.New()
	rt.Use(ds.RouteMatchMiddleware())
	rt.Use(deadSessionGuard(ds, htmlComp("<p>session is gone</p>")))
	ds.Mount(rt)

	rec := get(rt, "/session/dead")
	wantStatus(t, rec, http.StatusGone)
	wantHeader(t, rec, "Cache-Control", "no-store")
	wantHeader(t, rec, "Vary", "Cookie")
	wantContains(t, rec.Body.String(), "session is gone")
	wantStatus(t, get(rt, "/session/live"), http.StatusOK)
}

func TestPolicySeesRouteMatchOnFullRender(t *testing.T) {
	ds, pol := newPolicyMatchHost()
	wantStatus(t, get(ds, "/thing/7"), http.StatusOK)
	wantEqual(t, pol.saw, true, "saw")
	wantEqual(t, pol.param, "7", "param")
	wantEqual(t, pol.screenID, "/thing/:id", "screenID")
}

func TestPolicySeesRouteMatchOnPartial(t *testing.T) {
	ds, pol := newPolicyMatchHost()
	wantStatus(t, get(ds, "/thing/9", "X-Gofastr-Navigate", "1"), http.StatusOK)
	wantEqual(t, pol.saw, true, "saw")
	wantEqual(t, pol.param, "9", "param")
}

func TestMatchGuardPathMatrix(t *testing.T) {
	ds := New(newMatchApp())
	rt := router.New()
	rt.Use(ds.RouteMatchMiddleware())
	rt.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if m, ok := app.MatchFromContext(r.Context()); ok {
				switch {
				case m.Param("sessionId") == "dead":
					ds.RenderScreen(w, r, htmlComp("<p>session is gone</p>"), ScreenResponse{Status: http.StatusGone})
					return
				case m.ScreenID() == "/session/:sessionId/operator" && m.Param("sessionId") != "boss":
					ds.RenderScreen(w, r, htmlComp("<p>session is gone</p>"), ScreenResponse{Status: http.StatusForbidden})
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	})
	ds.Mount(rt)

	for path, code := range map[string]int{
		"/session/live": http.StatusOK, "/session/boss/operator": http.StatusOK,
		"/session/dead": http.StatusGone, "/session/dead/operator": http.StatusGone,
		"/session/live/operator": http.StatusForbidden, "/session/live/operator/": http.StatusForbidden,
	} {
		wantStatus(t, get(rt, path), code)
	}
}

func TestScreenServesKeyWithSlash(t *testing.T) {
	a := app.NewApp("slashkey")
	a.Register("/orders/{id}", &paramJSONComp{}, nil)
	ds := New(a)
	probe := &matchProbe{}
	rt := router.New()
	rt.Use(ds.RouteMatchMiddleware())
	rt.Use(probe.middleware)
	ds.Mount(rt)
	for _, hdrs := range [][]string{nil, {"X-Gofastr-Navigate", "1"}} {
		wantContains(t, getOK(t, rt, "/orders/a%2Fb", hdrs...), "<p>a/b</p>")
		wantEqual(t, probe.match.Param("id"), "a/b", "match id")
	}
}

func TestLocaleLinksKeepEscapedSlash(t *testing.T) {
	links := localeLinks(i18n.PathLocales{}, "https://x.test", app.RoutePath("/orders/a%2Fb"))
	wantEqual(t, links[len(links)-1].URL, "https://x.test/orders/a%2Fb", "x-default")
}

func TestUncleanPathNeverReachesGate(t *testing.T) {
	ds, sink := wikiHostWith(t, naivePublicOnly())
	wantStatus(t, get(ds, "/wiki/public/intro"), http.StatusOK)
	wantStatus(t, get(ds, "/wiki/secret"), http.StatusForbidden)
	for _, s := range []struct {
		suffix string
		hdrs   []string
	}{{"", nil}, {"", []string{"X-Gofastr-Navigate", "1"}}, {"/llm.md", nil}} {
		for _, sh := range requestShapes {
			wantStatus(t, get(ds, sh.path+s.suffix, s.hdrs...), http.StatusNotFound)
		}
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	wantEqual(t, strings.Join(sink.renders, ","), "public/intro", "gated screen renders")
}

func TestRouteMatchJudgesTheWireSpelling(t *testing.T) {
	ds, _ := wikiHostWith(t, naivePublicOnly())
	seen := func(raw string) (path string, ok bool) {
		h := ds.RouteMatchMiddleware()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			if m, matched := app.MatchFromContext(r.Context()); matched {
				path, ok = m.Path(), true
			}
		}))
		_ = get(h, raw)
		return path, ok
	}
	if path, ok := seen("/wiki/public/intro"); !ok || path != "/wiki/public/intro" {
		t.Fatalf("control: clean page match = %q %v", path, ok)
	}
	if path, ok := seen(`/wiki/public\..\..\secret`); ok && strings.HasPrefix(path, "/wiki/public") {
		t.Fatalf("SECURITY: backslash path attached public match %q", path)
	}
}

func TestScreenRejectsTruncatingControlsBeforeDispatch(t *testing.T) {
	ds, sink := routeParamHost()
	h := ds.RouteMatchMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := app.MatchFromContext(r.Context()); ok {
			t.Errorf("middleware attached match for %s", r.URL.EscapedPath())
		}
		ds.ServeHTTP(w, r)
	}))
	for _, path := range []string{"/docs/%00", "/docs/%0a", "/docs/42%00junk", "/docs/x%0Dy", "/docs/x%0d%0ay", "/files/a/b%0A"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if has, known := ds.HasScreen(path); !known || has || ds.resolvesStaticOrScreen(req) {
			t.Errorf("host reported a screen for %s", path)
		}
		wantStatus(t, get(h, path), http.StatusNotFound)
		wantStatus(t, get(h, path, "X-Gofastr-Navigate", "1"), http.StatusNotFound)
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	wantEqual(t, len(sink.renders), 0, "refused SetParams renders")
}

func TestRouteParamsDropUnroutableBytes(t *testing.T) {
	ds, sink := routeParamHost()
	last := func() string {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		if len(sink.renders) == 0 {
			return "<none>"
		}
		return sink.renders[len(sink.renders)-1]
	}
	for _, tc := range []struct{ url, want string }{
		{"/docs/hello", "hello"}, {"/docs/x%2500y", "x%00y"}, {"/docs/x%2Fy", "x/y"},
		{"/docs/hello?q=%00", "hello"}, {"/files/a%2F..%2Fb", "a/"},
	} {
		wantStatus(t, get(ds, tc.url), http.StatusOK)
		wantEqual(t, last(), tc.want, "SetParams("+tc.url+")")
	}
	for _, tc := range []struct{ path, param, want string }{
		{"/docs/..", "slug", ""}, {"/docs/..%2Fx", "slug", ""},
		{"/docs/a\x00b", "slug", "a"}, {"/docs/x\r\ny", "slug", "x"},
	} {
		m, ok := ds.App.Router.MatchFor(tc.path)
		if !ok {
			t.Errorf("MatchFor(%q) did not resolve", tc.path)
			continue
		}
		wantEqual(t, m.Param(tc.param), tc.want, "MatchFor("+tc.path+")")
	}
}

func TestUIHostRedirectsMissingTrailingSlash(t *testing.T) {
	rec := get(newTestHost(map[string]component.Component{"/components/": tkTitled{htmlComp: "<main/>", title: "C"}}), "/components")
	wantStatus(t, rec, http.StatusMovedPermanently)
	wantHeader(t, rec, "Location", "/components/")
}

func TestUIHostTrailingSlashRedirectKeepsQuery(t *testing.T) {
	rec := get(newTestHost(map[string]component.Component{"/items/": tkTitled{htmlComp: "<main/>", title: "I"}}), "/items?sort=name")
	wantStatus(t, rec, http.StatusMovedPermanently)
	wantHeader(t, rec, "Location", "/items/?sort=name")
}

func TestUIHostNoRedirectWhenSlashFormAlsoMisses(t *testing.T) {
	wantStatus(t, get(newBareHomeHost(), "/nope"), http.StatusNotFound)
}

func TestNoSPARouteLeavesNoEmptyManifestEntry(t *testing.T) {
	a := app.NewApp("nospa")
	a.Register("/", &testHomeComp{}, nil)
	a.Register("/keep", &testHomeComp{}, nil)
	legacy := app.NewScreen("/legacy", &testHomeComp{})
	legacy.NoSPA = true
	a.RegisterScreen(legacy, nil)

	entries := manifestEntries(t, New(a))
	wantEqual(t, len(entries), 2, "manifest len")
	for i, e := range entries {
		if p, _ := e["path"].(string); p == "" || p == "/legacy" {
			t.Errorf("entry %d has bad path %q: %v", i, p, e)
		}
	}
}

func TestAllRoutesNoSPAYieldsNoManifest(t *testing.T) {
	a := app.NewApp("nospa")
	only := app.NewScreen("/legacy", &testHomeComp{})
	only.NoSPA = true
	a.RegisterScreen(only, nil)
	wantAbsent(t, New(a).buildRouteScript(context.Background()), `"path":""`)
}

type echoRequest struct{ component.ContextOnly }

func (echoRequest) SetParams(map[string]string) {}
func (echoRequest) RenderCtx(ctx context.Context) render.HTML {
	r := app.RequestFromContext(ctx)
	return render.HTML("<p>path=" + render.Escape(r.URL.Path) + " query=" + render.Escape(r.URL.RawQuery) + "</p>")
}

func TestStaticRequestKeepsParamBytes(t *testing.T) {
	a := app.NewApp("t")
	a.Register("/items/:id", echoRequest{}, nil)
	page, _, err := New(a).RenderStaticPageResult(context.Background(), "/items/a?b")
	if err != nil {
		t.Fatal(err)
	}
	wantContains(t, page, "path=/items/a?b query=<")
}

func TestSitemapRequestKeepsParamBytes(t *testing.T) {
	a := app.NewApp("t")
	a.RegisterScreen(app.NewScreen("/items/:id", echoRequest{}).WithPolicy(app.PolicyFunc(func(ctx context.Context) app.Decision {
		if r := app.RequestFromContext(ctx); r == nil || r.URL.Path != "/items/a#b" {
			return app.Decision{Kind: app.DecisionBlock, Status: http.StatusNotFound}
		}
		return app.Decision{Kind: app.DecisionAllow}
	})), nil)
	if !New(a, WithSitemap(SitemapConfig{BaseURL: "https://x.test"})).sitemapPublic(context.Background(), "/items/a#b") {
		t.Error("sitemap judged /items/a#b under another path")
	}
}
