package uihost

//gofastr:test-reads /framework/docs/content/runtime-contract.md

import (
	"context"
	stdhtml "html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/uihost/internal/sessiontoken"
)

// Shared fixtures & helpers for partial navigation, subtree swaps, and parts.

type projectParamScreen struct{ slug string }

func (s *projectParamScreen) SetParams(m map[string]string) { s.slug = m["project"] }
func (s *projectParamScreen) Render() render.HTML           { return render.Text("P[" + s.slug + "]") }

type partsPage struct{ html string }

func (p *partsPage) Render() render.HTML { return render.Text(p.html) }

type partsFill struct{ label string }

func (f *partsFill) Render() render.HTML { return render.Text("[" + f.label + "]") }

func newPartsHost() *UIHost {
	application := app.NewApp("Parts App")
	aside := app.NewOutlet("aside", app.OutletOptions{
		Deferred: true,
		Loading:  &app.Loading{Show: app.LoadingComponent(render.Text("LOADING"))},
	})
	shell := app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{aside}},
		func(_ context.Context, l *app.LayoutTree) render.HTML {
			return render.Join(l.Primary(), l.Place(aside))
		})
	application.SetDefaultLayout(shell)
	application.RegisterScreen(app.NewScreen("/", &partsPage{html: "HOME"}).Fill(aside, &partsFill{label: "ASIDE"}), nil)
	application.RegisterScreen(app.NewScreen("/other", &partsPage{html: "OTHER"}).Fill(aside, &partsFill{label: "ASIDE-OTHER"}), nil)
	return New(application)
}

func partsServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(newPartsHost())
	t.Cleanup(srv.Close)
	return srv
}

func partsClient(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Jar: jar}
}

func doClientGet(t *testing.T, client *http.Client, target string, hdrs ...string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(hdrs); i += 2 {
		req.Header.Set(hdrs[i], hdrs[i+1])
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	return res, string(body)
}

func fromParamHost() *UIHost {
	a := app.NewApp("t")
	a.SetDefaultLayout(bareLayout("shell"))
	g := app.NewScreenGroup("/projects/{project}", bareLayout("project"))
	g.Screen(app.NewScreen("/projects/{project}", &projectParamScreen{}), nil)
	g.Screen(app.NewScreen("/projects/{project}/issues/{n}", &projectParamScreen{}), nil)
	a.Router.ScreenGroup(g)
	return New(a)
}

func chainTestApp() *app.App {
	a := app.NewApp("t")
	a.SetDefaultLayout(headerLayout("site", app.NewStaticComponent("SITE_HEADER")))
	a.Register("/about", htmlComp("<p>about</p>"), nil)
	g := app.NewScreenGroup("/docs", sidebarLayout("docs", app.NewStaticComponent("DOCS_NAV")))
	g.Screen(app.NewScreen("intro", htmlComp("<p>intro</p>")), nil)
	g.Screen(app.NewScreen("guide", htmlComp("<p>guide</p>")), nil)
	a.Router.ScreenGroup(g)
	return a
}

func partialGet(t *testing.T, ds *UIHost, path, from string) *httptest.ResponseRecorder {
	t.Helper()
	hdrs := []string{"X-Gofastr-Navigate", "1"}
	if from != "" {
		hdrs = append(hdrs, "X-Gofastr-From", from)
	}
	w := get(ds, path, hdrs...)
	wantStatus(t, w, http.StatusOK)
	return w
}

func redirectHost(path, target string) *UIHost {
	a := app.NewApp("t")
	pol := app.PolicyFunc(func(context.Context) app.Decision { return decide.Redirect(target) })
	a.RegisterScreen(app.NewScreen(path, htmlComp("<p>dash</p>")).WithPolicy(pol), nil)
	return New(a)
}

func withSessionCookies(req *http.Request, token string) *http.Request {
	req.AddCookie(&http.Cookie{Name: sessionCookieSecureName, Value: token})
	req.AddCookie(&http.Cookie{Name: sessionCookieDevName, Value: token})
	return req
}

func wantNavTitle(t *testing.T, rec *httptest.ResponseRecorder, want string) {
	t.Helper()
	raw := rec.Header().Get("X-Gofastr-Title")
	got, err := url.PathUnescape(raw)
	if err != nil {
		t.Fatalf("X-Gofastr-Title %q does not decode: %v", raw, err)
	}
	wantEqual(t, got, want, "X-Gofastr-Title")
}

// Fill attribute escaping, script src escaping, and fill envelope contract docs.

var fillAttrRE = regexp.MustCompile(`<template data-cui-fill="([^"]*)">`)

func TestFillAttrHTMLEscapesParamKey(t *testing.T) {
	a := app.NewApp("t")
	top := app.NewOutlet("top")
	shell := app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{top}},
		func(_ context.Context, l *app.LayoutTree) render.HTML { return render.Join(l.Place(top), l.Primary()) })
	side := app.NewOutlet("side", app.OutletOptions{
		Deferred: true,
		Loading:  &app.Loading{Show: app.LoadingComponent(render.Text("LOADING"))},
	})
	project := app.NewLayout("project", app.LayoutSpec{Outlets: []*app.Outlet{side}},
		func(_ context.Context, l *app.LayoutTree) render.HTML { return render.Join(l.Place(side), l.Primary()) })
	a.SetDefaultLayout(shell)
	g := app.NewScreenGroup("/projects/{project}", project)
	g.Screen(app.NewScreen("/projects/{project}", &projectParamScreen{}).
		Fill(side, app.NewStaticComponent("SIDE")).
		Fill(top, app.NewStaticComponent("TOP")), nil)
	g.Screen(app.NewScreen("/projects/{project}/issues/{n}", &projectParamScreen{}).
		Fill(side, app.NewStaticComponent("ISSUE-SIDE")).
		Fill(top, app.NewStaticComponent("ISSUE-TOP")), nil)
	a.Router.ScreenGroup(g)
	ds := New(a)

	w := get(ds, "/projects/a%22%20onmouseover%3D%22x",
		"X-Gofastr-Navigate", "1",
		"X-Gofastr-From", `/projects/a" onmouseover="x/issues/1`,
		"X-Gofastr-Fills", "2",
	)
	body := w.Body.String()
	wantAbsent(t, body, `\"`)
	attrs := fillAttrRE.FindAllStringSubmatch(body, -1)
	if len(attrs) == 0 {
		t.Fatalf("premise: no fill envelope in partial:\n%s", body)
	}
	found := false
	for _, m := range attrs {
		if strings.Contains(stdhtml.UnescapeString(m[1]), `a" onmouseover="x`) {
			found = true
		}
	}
	if !found {
		t.Fatalf("no data-cui-fill attribute decodes to resolved key; got %q", attrs)
	}

	preq := httptest.NewRequest(http.MethodGet, "/projects/a%22%20onmouseover%3D%22x", nil)
	preq.Header.Set("X-Gofastr-Navigate", "1")
	preq.Header.Set("X-Gofastr-Part", `g:/projects/a" onmouseover="x/:project#side`)
	for _, c := range w.Result().Cookies() {
		preq.AddCookie(c)
	}
	part := serveReq(ds, preq).Body.String()
	wantContains(t, part, "SIDE")
	wantAbsent(t, part, `\"`)
}

func TestScriptSrcHTMLEscapesQuote(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/": htmlComp("<p>home</p>")})
	src := `/plug.js?a="b`
	if err := ds.RegisterExternalScript(src); err != nil {
		t.Fatalf("premise: RegisterExternalScript(%q) = %v", src, err)
	}
	page := get(ds, "/").Body.String()
	wantAbsent(t, page, `\"b`)
	wantContains(t, page, `<script defer src="/plug.js?a=&#34;b"></script>`)
}

func TestEnvelopeFillDocsHaveNoHash(t *testing.T) {
	path := "../docs/content/runtime-contract.md"
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_, row, found := strings.Cut(string(source), "| `X-Gofastr-Envelope: 2` |")
	row, _, _ = strings.Cut(row, "\n")
	if !found || strings.Contains(row, "hashed template") || !strings.Contains(row, "one template per kept-layer fill") {
		t.Errorf("%s: fills envelope must describe unhashed templates: %s", path, row)
	}
}

// X-Gofastr-From routing form, ASCII swap header, and control-byte escaping.

func TestFromHeaderKeepsEncodedParamLayer(t *testing.T) {
	w := partialGet(t, fromParamHost(), "/projects/my%20proj/issues/1", "/projects/my%20proj")
	wantHeader(t, w, "X-Gofastr-Swap", "g:/projects/my proj/:project")
}

func TestSwapHeaderIsASCII(t *testing.T) {
	ds := fromParamHost()
	w := partialGet(t, ds, "/projects/caf%C3%A9/issues/1", "/projects/caf%C3%A9")
	wantHeader(t, w, "X-Gofastr-Swap", "g:/projects/caf%C3%A9/:project")

	wantContains(t, get(ds, "/projects/100%25").Body.String(), `data-cui-layout-key="g:/projects/100%/:project"`)
	got := partialGet(t, ds, "/projects/100%25/issues/1", "/projects/100%25").Header().Get("X-Gofastr-Swap")
	if dec, err := url.PathUnescape(got); err != nil || dec != "g:/projects/100%/:project" {
		t.Fatalf("X-Gofastr-Swap = %q decodes to %q (%v), want DOM key", got, dec, err)
	}
}

func assertLayerKeyEscaped(t *testing.T, key string) {
	t.Helper()
	encoded := escapeLayerKey(key)
	for _, value := range []byte(encoded) {
		if value < 0x20 || value >= 0x7f {
			t.Errorf("header for %q contains unsafe byte %#x: %q", key, value, encoded)
		}
	}
	if decoded, err := url.PathUnescape(encoded); err != nil || decoded != key {
		t.Errorf("header %q decodes to %q (%v), want %q", encoded, decoded, err, key)
	}
}

func TestSwapEscapesControlBytes(t *testing.T) {
	for b := byte(0); b < 0x20; b++ {
		assertLayerKeyEscaped(t, "g:/projects/a"+string(b)+"b%é/:project")
	}
	assertLayerKeyEscaped(t, "g:/projects/a\x7fb%é/:project")

	host := fromParamHost()
	for _, b := range []byte{0x01, 0x07, 0x09, 0x1f, 0x7f} {
		project := "a" + string(b) + "b"
		path := "/projects/" + url.PathEscape(project)
		res := partialGet(t, host, path+"/issues/1", path)
		wantHeader(t, res, "X-Gofastr-Swap", "g:/projects/"+url.PathEscape(project)+"/:project")
	}
}

// Intercept origin validation on Mount.

func TestMountRefusesUnknownIntercept(t *testing.T) {
	opts := []app.ScreenOption{
		app.InterceptFrom("/misspelled", app.ScreenDrawer),
		app.InterceptFrom("/known", app.ScreenDrawer, "/misspelled"),
	}
	for _, opt := range opts {
		a := app.NewApp("intercepts")
		a.Register("/known", htmlComp("known"), nil)
		a.Register("/panel", htmlComp("panel"), nil, opt)
		got := mustPanic(t, func() { New(a).Mount(router.New()) })
		wantContains(t, got, "/misspelled", "/panel")
	}
}

// Partial language parity with full page rendering.

type partialLangScreen struct{ lang func() string }

func (s partialLangScreen) Render() render.HTML { return "<p>Language test</p>" }
func (s partialLangScreen) ScreenLang() string  { return s.lang() }

type langMode struct {
	name, attr   string
	wantEnvelope bool
	hdrs         []string
}

func checkPartialLangMode(t *testing.T, host *UIHost, m langMode, wantLang, wantDir string, calls *int) {
	t.Helper()
	t.Run(m.name, func(t *testing.T) {
		before := *calls
		var rec *httptest.ResponseRecorder
		noPanic(t, func() { rec = get(host, "/language", m.hdrs...) })
		wantStatus(t, rec, http.StatusOK)
		if m.wantEnvelope {
			wantHeader(t, rec, "X-Gofastr-Envelope", "2")
		}
		wantContains(t, rec.Body.String(), m.attr+`lang="`+wantLang+`"`, m.attr+`dir="`+wantDir+`"`)
		wantEqual(t, *calls-before, 1, "ScreenLang call count")
	})
}

func TestPartialScreenLanguageMatchesPage(t *testing.T) {
	modes := []langMode{
		{name: "full"},
		{name: "bare", attr: "data-cui-", hdrs: []string{"X-Gofastr-Navigate", "1"}},
		{name: "envelope", attr: "data-cui-", wantEnvelope: true, hdrs: []string{
			"X-Gofastr-Navigate", "1", "X-Gofastr-From", "/", "X-Gofastr-Fills", "2",
		}},
	}
	for _, tc := range []struct {
		name, declared, lang, dir string
		panics                    bool
	}{
		{name: "trimmed", declared: " ar ", lang: "ar", dir: "rtl"},
		{name: "empty", declared: " ", lang: "en", dir: "ltr"},
		{name: "panic", lang: "en", dir: "ltr", panics: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			screen := partialLangScreen{lang: func() string {
				calls++
				if tc.panics {
					panic("test language is unavailable")
				}
				return tc.declared
			}}
			a := app.NewApp("language").WithLang("en")
			aside := app.NewOutlet("aside", app.OutletOptions{})
			a.SetDefaultLayout(app.NewLayout("lang", app.LayoutSpec{Outlets: []*app.Outlet{aside}},
				func(_ context.Context, l *app.LayoutTree) render.HTML {
					return render.Join(l.Primary(), l.Place(aside))
				}))
			a.Register("/", htmlComp("<p>home</p>"), nil)
			a.RegisterScreen(app.NewScreen("/language", screen).Fill(aside, htmlComp("aside")), nil)
			host := New(a)
			for _, m := range modes {
				checkPartialLangMode(t, host, m, tc.lang, tc.dir, &calls)
			}
		})
	}
}

// Partial redirects, ASCII encoding, unsafe URL defense, ContextOnly screens, and cache headers.

type ctxOnlyScreen struct{ component.ContextOnly }

func (*ctxOnlyScreen) RenderCtx(context.Context) render.HTML {
	return render.HTML(`<div id="ctx-only-content">ctx-only-content</div>`)
}

func TestPartialLocationIsASCII(t *testing.T) {
	a := app.NewApp("t")
	a.RegisterScreen(app.NewScreen("/new/café", htmlComp("new")), nil)
	a.Redirect("/old", "/new/café")
	a.RegisterScreen(app.NewScreen("/dash", htmlComp("dash")).WithPolicy(
		app.PolicyFunc(func(context.Context) app.Decision { return decide.Redirect("/login?next=/docs/café") }),
	), nil)
	ds := New(a)

	for path, want := range map[string]string{
		"/old":  "/new/caf%C3%A9",
		"/dash": "/login?next=/docs/caf%C3%A9",
	} {
		wantHeader(t, get(ds, path, "X-Gofastr-Navigate", "1"), "X-Gofastr-Location", want)
	}
}

func TestPartialRedirect_Returns200WithLocationHeader(t *testing.T) {
	w := get(redirectHost("/dash", "/login"), "/dash", "X-Gofastr-Navigate", "1")
	wantStatus(t, w, http.StatusOK)
	wantHeader(t, w, "X-Gofastr-Location", "/login")
	wantEqual(t, w.Body.String(), "", "partial redirect body")
}

func TestPartialRedirect_RejectsUnsafeURLs(t *testing.T) {
	cases := []struct {
		name, url, wantDoc string
		wantLoc            bool
		wantStatus         int
	}{
		{"safe relative", "/login", "", true, 200},
		{"safe relative with query", "/login?next=/x", "", true, 200},
		{"dot segment", "/drafts/../login", "", false, 303},
		{"encoded dot segment", "/drafts/.%2E/login", "", false, 303},
		{"protocol-relative", "//evil.com/x", "", false, 303},
		{"absolute https", "https://idp.example/x", "https://idp.example/x", false, 200},
		{"absolute http", "http://idp.example/x", "http://idp.example/x", false, 200},
		{"absolute without host", "https:/x", "", false, 303},
		{"javascript scheme", "javascript:alert(1)", "", false, 303},
		{"data scheme", "data:text/html,<script>", "", false, 303},
		{"backslash bypass", `/\evil.com`, "", false, 303},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := get(redirectHost("/dash", tc.url), "/dash", "X-Gofastr-Navigate", "1")
			wantStatus(t, w, tc.wantStatus)
			wantHeader(t, w, "X-Gofastr-Document", tc.wantDoc)
			hasLoc := w.Header().Get("X-Gofastr-Location") != ""
			wantEqual(t, hasLoc, tc.wantLoc, "has X-Gofastr-Location")
		})
	}
}

func TestPartialDeclarativeRedirectRejectsDotSegments(t *testing.T) {
	a := app.NewApp("redirects")
	a.RedirectPattern("/out/{rest...}", "/drafts/{rest...}")
	ds := New(a)

	wantHeader(t, get(ds, "/out/q3", "X-Gofastr-Navigate", "1"), "X-Gofastr-Location", "/drafts/q3")
	page := get(ds, "/out/q3")
	wantStatus(t, page, http.StatusPermanentRedirect)
	wantHeader(t, page, "Location", "/drafts/q3")

	for _, path := range []string{"/out/../reports", "/out/%2E%2E/reports", "/out/%2e/reports", "/out/a/.."} {
		pw := get(ds, path, "X-Gofastr-Navigate", "1")
		wantStatus(t, pw, http.StatusNotFound)
		wantHeader(t, pw, "X-Gofastr-Location", "")
		fw := get(ds, path)
		wantStatus(t, fw, http.StatusNotFound)
		wantHeader(t, fw, "Location", "")
	}
}

func TestContextOnly_ScreenRendersViaUIHost(t *testing.T) {
	a := app.NewApp("t")
	a.RegisterScreen(app.NewScreen("/", &ctxOnlyScreen{}).WithTitle("Home"), nil)
	wantContains(t, get(New(a), "/").Body.String(), "ctx-only-content")
}

func TestFullPageRedirect_StaysAs303(t *testing.T) {
	w := get(redirectHost("/dash", "/login"), "/dash")
	wantStatus(t, w, http.StatusSeeOther)
	wantHeader(t, w, "Location", "/login")
}

func TestFullPageFetchExternalRedirect(t *testing.T) {
	for _, c := range []struct {
		name, url, fetch, wantDoc string
		wantStatus                int
	}{
		{"fetch, external", "https://idp.example/x", "same-origin", "https://idp.example/x", 200},
		{"cors fetch, external", "https://idp.example/x", "cors", "https://idp.example/x", 200},
		{"fetch, non-ASCII", "https://idp.example/café?q=ñ", "same-origin", "https://idp.example/caf%C3%A9?q=%C3%B1", 200},
		{"document load, external", "https://idp.example/x", "navigate", "", 303},
		{"no fetch metadata, external", "https://idp.example/x", "", "", 303},
		{"fetch, relative", "/login", "same-origin", "", 303},
		{"fetch, javascript", "javascript:alert(1)", "same-origin", "", 303},
	} {
		t.Run(c.name, func(t *testing.T) {
			var hdrs []string
			if c.fetch != "" {
				hdrs = []string{"Sec-Fetch-Mode", c.fetch}
			}
			w := get(redirectHost("/dash", c.url), "/dash", hdrs...)
			wantStatus(t, w, c.wantStatus)
			wantHeader(t, w, "X-Gofastr-Document", c.wantDoc)
			if c.wantDoc != "" {
				wantHeader(t, w, "Cache-Control", "no-store")
			}
		})
	}
}

func TestPartialEarlyExitsCarryNoStore(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/act": htmlComp("act")})
	w := get(ds, "/act", "X-Gofastr-Navigate", "1", "X-Gofastr-Prefetch", "1")
	wantStatus(t, w, http.StatusNoContent)
	wantHeaderContains(t, w, "Cache-Control", "no-store")

	for _, tc := range []struct {
		target string
		status int
	}{
		{"//evil.example/login", http.StatusSeeOther},
		{"https://evil.example/login", http.StatusOK},
	} {
		rds := redirectHost("/dash", tc.target)
		req := httptest.NewRequest(http.MethodGet, "/dash", nil)
		req.Header.Set("X-Gofastr-Navigate", "1")
		withSessionCookies(req, rds.CreateSession().Token)
		rw := serveReq(rds, req)
		wantStatus(t, rw, tc.status)
		wantHeaderContains(t, rw, "Cache-Control", "no-store")
	}
}

// Untitled screens & RenderAlt title parity on partial navigation.

func TestPartialNavUntitledScreenTitledByAppName(t *testing.T) {
	refuse := app.PolicyFunc(func(context.Context) app.Decision {
		return decide.RenderAlt(func() component.Component { return htmlComp("sign-in") })
	})
	a := app.NewApp("Acme")
	a.Register("/", htmlComp("home"), nil)
	a.RegisterScreen(app.NewScreen("/settings", htmlComp("settings")).WithTitle("Settings"), nil)
	a.Register("/plain", htmlComp("plain"), nil)
	a.Register("/guarded", htmlComp("guarded"), nil, func(s *app.Screen) { s.WithTitle("Guarded").WithPolicy(refuse) })
	ds := New(a)

	for _, tc := range []struct{ path, want string }{
		{"/plain", "Acme"},
		{"/guarded", "Acme"},
		{"/settings", "Settings — Acme"},
	} {
		wantContains(t, get(ds, tc.path).Body.String(), "<title>"+tc.want+"</title>")
		nav := get(ds, tc.path, "X-Gofastr-Navigate", "1", "X-Gofastr-From", "/settings")
		wantNavTitle(t, nav, tc.want)
	}
}

func TestPartialUntitledScreenSendsAppName(t *testing.T) {
	a := app.NewApp("Luna Help")
	a.Register("/plain", htmlComp("untitled body"), nil)
	host := New(a)

	wantContains(t, get(host, "/plain").Body.String(), "<title>Luna Help</title>")
	rec := get(host, "/plain", "X-Gofastr-Navigate", "1")
	wantHeader(t, rec, "X-Gofastr-Partial", "true")
	wantNavTitle(t, rec, "Luna Help")
}

// Parallel layout parts: markup skew, session minting, and 409 resets.

func TestPartsRefuseStaleMarkup(t *testing.T) {
	for _, tc := range []struct {
		markup, mode string
		stale        bool
	}{
		{"1", "cors", true},
		{"future", "same-origin", true},
		{"", "no-cors", true},
		{runtime.MarkupVersion, "cors", false},
		{"", "", false},
	} {
		t.Run(tc.markup+"/"+tc.mode, func(t *testing.T) {
			host := newPartsHost()
			req := httptest.NewRequest(http.MethodGet, "/other", nil)
			withSessionCookies(req, host.CreateSession().Token)
			req.Header.Set("X-Gofastr-Navigate", "1")
			req.Header.Set("X-Gofastr-Part", "l:shell#aside")
			req.Header.Set("X-Gofastr-Markup", tc.markup)
			req.Header.Set("Sec-Fetch-Mode", tc.mode)
			res := serveReq(host, req)
			if tc.stale {
				wantStatus(t, res, http.StatusConflict)
				wantHeader(t, res, "X-Gofastr-Part-Reset", partResetAny)
				wantEqual(t, res.Body.Len(), 0, "stale part body length")
				return
			}
			wantStatus(t, res, http.StatusOK)
			wantContains(t, res.Body.String(), "ASIDE-OTHER")
		})
	}
}

func TestParallelPartsMintOneSession(t *testing.T) {
	srv := partsServer(t)
	client := partsClient(t)

	page, _ := doClientGet(t, client, srv.URL+"/other",
		"X-Gofastr-Navigate", "1", "X-Gofastr-Fills", "2", "X-Gofastr-From", "/", "X-Gofastr-Defer", "1")
	if page.Header.Get("Set-Cookie") == "" {
		t.Fatal("page request must mint the session")
	}

	part, body := doClientGet(t, client, srv.URL+"/other",
		"X-Gofastr-Navigate", "1", "X-Gofastr-Part", "l:shell#aside")
	wantEqual(t, part.Header.Get("Set-Cookie"), "", "part Set-Cookie")
	wantEqual(t, part.Header.Get("X-Gofastr-Session"), "", "part X-Gofastr-Session")
	wantContains(t, body, "[ASIDE-OTHER]")

	dead, _ := doClientGet(t, &http.Client{}, srv.URL+"/other",
		"X-Gofastr-Navigate", "1", "X-Gofastr-Part", "l:shell#aside")
	wantEqual(t, dead.Header.Get("Set-Cookie"), "", "dead-session part Set-Cookie")
	wantEqual(t, dead.Header.Get("X-Gofastr-Part-Reset"), "session", "dead-session X-Gofastr-Part-Reset")
}

func TestPartResetReloadsOnceHTTP(t *testing.T) {
	srv := partsServer(t)
	client := partsClient(t)
	doClientGet(t, client, srv.URL+"/")

	for name, tc := range map[string]struct {
		path, addr, wantReason string
		client                 *http.Client
	}{
		"unknown route":        {"/nope", "l:shell#aside", "1", client},
		"forged address":       {"/", "l:shell#nope", "1", client},
		"non-deferred address": {"/", "l:shell#toolbar", "1", client},
		"dead session":         {"/", "l:shell#aside", "session", &http.Client{}},
	} {
		t.Run(name, func(t *testing.T) {
			res, body := doClientGet(t, tc.client, srv.URL+tc.path,
				"X-Gofastr-Navigate", "1", "X-Gofastr-Part", tc.addr)
			wantEqual(t, res.StatusCode, http.StatusConflict, "status")
			wantEqual(t, res.Header.Get("X-Gofastr-Part-Reset"), tc.wantReason, "X-Gofastr-Part-Reset")
			wantEqual(t, res.Header.Get("Cache-Control"), "no-store", "Cache-Control")
			wantAbsent(t, body, "data-cui-fill")
		})
	}
}

// Prefetch session expiry header.

type slowLoadComp struct{ htmlComp }

func (*slowLoadComp) Load(context.Context) error {
	time.Sleep(1500 * time.Millisecond)
	return nil
}

func TestPrefetchCarriesSessionExpiry(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/plain": htmlComp("plain")})
	token, _, err := sessiontoken.Mint(ds.sessionKey, time.Now().Add(-sessionMaxAge+time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	send := func(hdrs ...string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/plain", nil)
		for i := 0; i+1 < len(hdrs); i += 2 {
			req.Header.Set(hdrs[i], hdrs[i+1])
		}
		req.AddCookie(&http.Cookie{Name: sessionCookieSecureName, Value: token})
		return serveReq(ds, req)
	}
	rec := send("X-Gofastr-Navigate", "1", "X-Gofastr-Prefetch", "1")
	wantStatus(t, rec, http.StatusOK)
	left, err := strconv.Atoi(rec.Header().Get("X-Gofastr-Session-Expires-In"))
	if err != nil || left < 50 || left > 60 {
		t.Fatalf("X-Gofastr-Session-Expires-In = %q, want 50..60", rec.Header().Get("X-Gofastr-Session-Expires-In"))
	}
	wantHeader(t, send("X-Gofastr-Navigate", "1"), "X-Gofastr-Session-Expires-In", "")
}

func TestPrefetchExpiryCountsAfterRender(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/slow": &slowLoadComp{htmlComp("slow")}})
	token, _, err := sessiontoken.Mint(ds.sessionKey, time.Now().Add(-sessionMaxAge+61*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/slow", nil)
	req.Header.Set("X-Gofastr-Navigate", "1")
	req.Header.Set("X-Gofastr-Prefetch", "1")
	req.AddCookie(&http.Cookie{Name: sessionCookieSecureName, Value: token})
	rec := serveReq(ds, req)
	left, err := strconv.Atoi(rec.Header().Get("X-Gofastr-Session-Expires-In"))
	if rec.Code != http.StatusOK || err != nil || left > 59 {
		t.Fatalf("status %d, X-Gofastr-Session-Expires-In = %q; want 200 and <=59",
			rec.Code, rec.Header().Get("X-Gofastr-Session-Expires-In"))
	}
}

// Subtree partial delta rendering & runtime module preload hints.

func TestSubtreePartialRendersOnlyDelta(t *testing.T) {
	w := partialGet(t, New(chainTestApp()), "/docs/intro", "/about")
	wantHeader(t, w, "X-Gofastr-Swap", "l:site")
	body := w.Body.String()
	wantAbsent(t, body, "SITE_HEADER", "<main")
	wantContains(t, body, "DOCS_NAV", `data-cui-layout-slot="g:/docs/:docs"`)
}

func TestSubtreePartialSiblingIsBare(t *testing.T) {
	w := partialGet(t, New(chainTestApp()), "/docs/guide", "/docs/intro")
	wantHeader(t, w, "X-Gofastr-Swap", "g:/docs/:docs")
	wantAbsent(t, w.Body.String(), "DOCS_NAV", "data-cui-layout-key")
}

func TestSubtreePartialWithoutFromIsLegacy(t *testing.T) {
	w := partialGet(t, New(chainTestApp()), "/docs/intro", "")
	wantHeader(t, w, "X-Gofastr-Swap", "")
	wantAbsent(t, w.Body.String(), "DOCS_NAV")
}

func TestSubtreePartialForgedFromDegrades(t *testing.T) {
	ds := New(chainTestApp())
	for _, from := range []string{"/nope", "://bad", "/about/../../etc"} {
		wantHeader(t, partialGet(t, ds, "/docs/intro", from), "X-Gofastr-Swap", "")
	}
}

func TestModuleHintIsClassicPreload(t *testing.T) {
	links := runtimeModulePreloadLinks(`<div data-cui-widget="w1"></div>`)
	if links == "" {
		t.Fatal("expected a preload hint for the widgets module")
	}
	wantAbsent(t, links, "modulepreload")
	wantContains(t, links, `rel="preload" as="script"`)
}
