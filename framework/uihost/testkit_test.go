package uihost

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/internal/layouttest"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// Test-only unexported wrappers moved out of production files.

func (ds *UIHost) componentCSSTags(page string, bundle bool, always ...string) string {
	return ds.componentCSSTagsWithTemplate(page, "", bundle, always...)
}

func pageSheetNames(page string, always ...string) (names, held []string) {
	return pageSheetNamesWithTemplate(page, "", always...)
}

func droppableClasses(css string) []string {
	if plan := compileCSSPrunePlan(css); plan != nil {
		return plan.droppable
	}
	return nil
}

func pruneCSS(css string, has func(string) bool) (string, bool) {
	plan := compileCSSPrunePlan(css)
	if plan == nil {
		return "", false
	}
	present := make([]byte, len(plan.droppable))
	for i, cls := range plan.droppable {
		if has(cls) {
			present[i] = '1'
		} else {
			present[i] = '0'
		}
	}
	return plan.prune(present), true
}

func runtimeModulePreloadLinks(pageHTML string, skip ...string) string {
	return runtimeModulePreloadLinksExtra(pageHTML, "", skip...)
}

func widgetSSRHTML(r *http.Request) (string, []string) {
	return widgetSSRHTMLCtx(r.Context(), ssrOpenWidgets(r))
}

func (ds *UIHost) injectChrome(ctx context.Context, page, pagePath, sessionID, presenceTopic string) string {
	return ds.injectChromeModeFor(ctx, page, pagePath, sessionID, presenceTopic, true, nil)
}

// Layout shell builders (consolidated from layout_shell_test.go).

var (
	bareLayout    = layouttest.Bare
	sidebarLayout = layouttest.Sidebar
)

func headerLayout(name string, header component.Component) *app.Layout {
	return app.NewLayout(name, app.LayoutSpec{}, func(ctx context.Context, l *app.LayoutTree) render.HTML {
		inner, _ := component.SafeRenderCtx(ctx, header)
		return render.Join(html.Header(html.HeaderConfig{Banner: true}, inner), l.Primary())
	})
}

func chromeTestLayout(name string, header, sidebar, footer component.Component) *app.Layout {
	return app.NewLayout(name, app.LayoutSpec{}, func(ctx context.Context, l *app.LayoutTree) render.HTML {
		var out, body []render.HTML
		if header != nil {
			inner, _ := component.SafeRenderCtx(ctx, header)
			out = append(out, html.Header(html.HeaderConfig{Banner: true}, inner))
		}
		if sidebar != nil {
			inner, _ := component.SafeRenderCtx(ctx, sidebar)
			body = append(body, html.Nav(html.NavConfig{Label: "Sidebar"}, inner))
		}
		body = append(body, l.Primary())
		out = append(out, html.Div(html.DivConfig{Class: "layout-body"}, body...))
		if footer != nil {
			inner, _ := component.SafeRenderCtx(ctx, footer)
			out = append(out, html.Footer(html.FooterConfig{ContentInfo: true}, inner))
		}
		return render.Join(out...)
	})
}

func footerLayout(name string, footers ...component.Component) *app.Layout {
	return app.NewLayout(name, app.LayoutSpec{}, func(ctx context.Context, l *app.LayoutTree) render.HTML {
		parts := []render.HTML{l.Primary()}
		for _, f := range footers {
			inner, _ := component.SafeRenderCtx(ctx, f)
			parts = append(parts, html.Footer(html.FooterConfig{ContentInfo: true}, inner))
		}
		return render.Join(parts...)
	})
}

// Composable reusable test components (minimal interface footprints).

type htmlComp string

func (c htmlComp) Render() render.HTML { return render.HTML(c) }

type fnComp func(context.Context) render.HTML

func (f fnComp) Render() render.HTML                       { return f(context.Background()) }
func (f fnComp) RenderCtx(ctx context.Context) render.HTML { return f(ctx) }

type tkTitled struct {
	htmlComp
	title string
}

func (c tkTitled) ScreenTitle(context.Context) string { return c.title }

type tkDesc struct {
	htmlComp
	desc string
}

func (c tkDesc) ScreenDescription(context.Context) string { return c.desc }

type tkTitledDesc struct {
	htmlComp
	title, desc string
}

func (c tkTitledDesc) ScreenTitle(context.Context) string       { return c.title }
func (c tkTitledDesc) ScreenDescription(context.Context) string { return c.desc }

type tkHead struct {
	htmlComp
	head string
}

func (c tkHead) HeadHTML() string { return c.head }

type tkSEO struct {
	htmlComp
	seo SEO
	fn  func(context.Context) SEO
}

func (c tkSEO) ScreenSEO(ctx context.Context) SEO {
	if c.fn != nil {
		return c.fn(ctx)
	}
	return c.seo
}

type tkStatus struct {
	htmlComp
	code int
}

func (c tkStatus) ScreenStatusCode() int { return c.code }

type tkLang struct {
	htmlComp
	lang string
}

func (c tkLang) ScreenLang() string { return c.lang }

type tkArticle struct {
	htmlComp
	meta app.ArticleMeta
}

func (c tkArticle) ScreenArticle() app.ArticleMeta { return c.meta }

// Host construction, HTTP dispatch, and assertion helpers.

func newTestApp(name string, pages map[string]component.Component) *app.App {
	a := app.NewApp(name)
	a.SetDefaultLayout(bareLayout("main"))
	for _, p := range slices.Sorted(maps.Keys(pages)) {
		a.RegisterScreen(app.NewScreen(p, pages[p]), nil)
	}
	return a
}

func newTestHost(pages map[string]component.Component, opts ...Option) *UIHost {
	return New(newTestApp("Test App", pages), opts...)
}

func serveReq(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func serveBody(h http.Handler, method, target, body string, hdrs ...string) *httptest.ResponseRecorder {
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, target, strings.NewReader(body))
	} else {
		req = httptest.NewRequest(method, target, nil)
	}
	for i := 0; i+1 < len(hdrs); i += 2 {
		req.Header.Add(hdrs[i], hdrs[i+1])
	}
	return serveReq(h, req)
}

func serve(h http.Handler, method, target string, hdrs ...string) *httptest.ResponseRecorder {
	return serveBody(h, method, target, "", hdrs...)
}

func get(h http.Handler, target string, hdrs ...string) *httptest.ResponseRecorder {
	return serve(h, http.MethodGet, target, hdrs...)
}

func getOK(t *testing.T, h http.Handler, target string, hdrs ...string) string {
	t.Helper()
	rec := get(h, target, hdrs...)
	wantStatus(t, rec, http.StatusOK)
	return rec.Body.String()
}

func wantStatus(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, want, truncate(rec.Body.String(), 400))
	}
}

func wantHeader(t *testing.T, rec *httptest.ResponseRecorder, key, want string) {
	t.Helper()
	if got := rec.Header().Get(key); got != want {
		t.Errorf("header %s = %q, want %q", key, got, want)
	}
}

func wantHeaderContains(t *testing.T, rec *httptest.ResponseRecorder, key, sub string) {
	t.Helper()
	if got := rec.Header().Get(key); !strings.Contains(got, sub) {
		t.Errorf("header %s = %q, want substring %q", key, got, sub)
	}
}

func wantContains(t *testing.T, got string, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if !strings.Contains(got, s) {
			t.Errorf("missing %q in:\n%s", s, truncate(got, 500))
		}
	}
}

func wantAbsent(t *testing.T, got string, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if strings.Contains(got, s) {
			t.Errorf("unexpected %q in:\n%s", s, truncate(got, 500))
		}
	}
}

func wantHeadContains(t *testing.T, doc string, subs ...string) {
	t.Helper()
	wantContains(t, strings.ReplaceAll(doc, ` data-cui-page-meta=""`, ""), subs...)
}

func wantHeadAbsent(t *testing.T, doc string, subs ...string) {
	t.Helper()
	wantAbsent(t, strings.ReplaceAll(doc, ` data-cui-page-meta=""`, ""), subs...)
}

func wantEqual[T comparable](t *testing.T, got, want T, label string) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %v, want %v", label, got, want)
	}
}

func mustPanic(t *testing.T, fn func()) (msg string) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("expected panic, got none")
		}
		msg = fmt.Sprint(r)
	}()
	fn()
	return ""
}

func noPanic(t *testing.T, fn func()) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("unexpected panic: %v", r)
		}
	}()
	fn()
}

func init() {
	ui.EnsureRegistered()
	ensureFullBundleRegistered()
}
