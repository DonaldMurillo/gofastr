package print

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
)

type fakeRenderer struct {
	gotHTML    string
	gotPage    PageConfig
	gotBaseURL string
	pdf        []byte
	err        error
}

func (f *fakeRenderer) RenderPDF(_ context.Context, html string, page PageConfig, baseURL string) ([]byte, error) {
	f.gotHTML, f.gotPage, f.gotBaseURL = html, page, baseURL
	if f.pdf == nil {
		f.pdf = []byte("%PDF-1.4 fake")
	}
	return f.pdf, f.err
}

type gateRenderer struct {
	arrived, release chan struct{}
	mu               sync.Mutex
	cur, max         int
}

func (g *gateRenderer) RenderPDF(context.Context, string, PageConfig, string) ([]byte, error) {
	g.mu.Lock()
	g.cur++
	if g.cur > g.max {
		g.max = g.cur
	}
	g.mu.Unlock()
	g.arrived <- struct{}{}
	<-g.release
	g.mu.Lock()
	g.cur--
	g.mu.Unlock()
	return []byte("%PDF-1.4 fake"), nil
}

var metaCSP = regexp.MustCompile(`http-equiv="Content-Security-Policy" content="([^"]*)"`)

func docCSP(t *testing.T, html string) string {
	t.Helper()
	m := metaCSP.FindStringSubmatch(html)
	if m == nil {
		t.Fatalf("no CSP meta in document:\n%s", html)
	}
	return m[1]
}

func gateCode(policy AccessPolicy, ctx context.Context) int {
	code, _ := policy(httptest.NewRequest(http.MethodGet, "/print/doc", nil).WithContext(ctx))
	return code
}

func TestDefaultRequiresAuth(t *testing.T) {
	built := false
	b := New(Config{}).Document(Document{
		Name: "doc", Path: "/doc",
		Build: func(*http.Request) (component.Component, error) { built = true; return stubDoc{html: "x"}, nil },
	})
	if rec := get(t, mount(t, b), "/print/doc"); rec.Code != http.StatusUnauthorized || built {
		t.Fatalf("status=%d built=%v, want 401 and built=false", rec.Code, built)
	}
}

func TestPublicAllowsAnon(t *testing.T) {
	if rec := get(t, publicDocHandler(t, Document{Name: "doc", Path: "/doc", Build: docBuild("<p>ok</p>")}), "/print/doc"); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}

func TestOwnerMismatchForbidden(t *testing.T) {
	built := false
	b := New(Config{}).Document(Document{
		Name: "doc", Path: "/doc", Access: RequireOwner(func(*http.Request, any) bool { return false }),
		Build: func(*http.Request) (component.Component, error) { built = true; return stubDoc{html: "x"}, nil },
	})
	if rec := get(t, authed(mount(t, b)), "/print/doc"); rec.Code != http.StatusForbidden || built {
		t.Fatalf("status=%d built=%v, want 403 and built=false", rec.Code, built)
	}
}

func TestRequireOwnerAllows(t *testing.T) {
	b := New(Config{}).Document(Document{
		Name: "doc", Path: "/doc", Access: RequireOwner(func(*http.Request, any) bool { return true }), Build: docBuild("<p>ok</p>"),
	})
	if rec := get(t, authed(mount(t, b)), "/print/doc"); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}

func TestPrintGatesNarrowByScope(t *testing.T) {
	user := handler.SetUser(context.Background(), struct{ ID string }{ID: "u1"})
	var ownsCalls int
	owner := RequireOwner(func(*http.Request, any) bool { ownsCalls++; return true })
	for _, tc := range []struct {
		name string
		ctx  context.Context
		want int
	}{
		{"session", user, 0},
		{"token for customers:read", access.WithHeldScopes(user, []string{"customers:read"}), http.StatusForbidden},
		{"empty-scoped token", access.WithHeldScopes(user, nil), http.StatusForbidden},
		{"token for print:read", access.WithHeldScopes(user, []string{Scope}), 0},
		{"token for print:*", access.WithHeldScopes(user, []string{"print:*"}), 0},
	} {
		if got := gateCode(RequireAuth, tc.ctx); got != tc.want {
			t.Errorf("SECURITY: RequireAuth, %s = %d, want %d", tc.name, got, tc.want)
		}
		ownsCalls = 0
		if got := gateCode(owner, tc.ctx); got != tc.want {
			t.Errorf("SECURITY: RequireOwner, %s = %d, want %d", tc.name, got, tc.want)
		}
		if tc.want != 0 && ownsCalls != 0 {
			t.Errorf("RequireOwner, %s: owns ran without Scope", tc.name)
		}
	}
}

func TestNotConfiguredReturns501(t *testing.T) {
	if rec := get(t, publicDocHandler(t, Document{Name: "doc", Path: "/doc", Build: docBuild("x")}), "/print/doc/pdf"); rec.Code != http.StatusNotImplemented {
		t.Fatalf("status = %d, want 501", rec.Code)
	}
}

func TestRendererInvoked(t *testing.T) {
	fr := &fakeRenderer{}
	b := New(Config{DefaultAccess: Public, PDFRenderer: fr}).Document(Document{
		Name: "invoice", Path: "/invoice/{id}", Page: PageConfig{Size: Letter, Margin: MM(15)}.Ptr(), Build: docBuild("<p>x</p>"),
	})
	rec := get(t, mount(t, b), "/print/invoice/42/pdf")
	if rec.Code != http.StatusOK || rec.Body.String() != string(fr.pdf) ||
		rec.Header().Get("Content-Type") != "application/pdf" ||
		!strings.Contains(rec.Header().Get("Content-Disposition"), `filename="invoice-42.pdf"`) ||
		fr.gotPage.Size != Letter || !strings.HasPrefix(fr.gotHTML, "<!doctype html>") {
		t.Fatalf("renderer invocation mismatch: status=%d ct=%q cd=%q page=%+v", rec.Code, rec.Header().Get("Content-Type"), rec.Header().Get("Content-Disposition"), fr.gotPage)
	}
}

func TestPDFAppliesAccessGate(t *testing.T) {
	built := false
	fr := &fakeRenderer{}
	b := New(Config{PDFRenderer: fr}).Document(Document{
		Name: "doc", Path: "/doc",
		Build: func(*http.Request) (component.Component, error) { built = true; return stubDoc{html: "x"}, nil },
	})
	if rec := get(t, mount(t, b), "/print/doc/pdf"); rec.Code != http.StatusUnauthorized || built || fr.gotHTML != "" {
		t.Fatalf("PDF bypassed auth: status=%d built=%v", rec.Code, built)
	}
}

func TestPDFAppCSSUsesBaseURLNotHost(t *testing.T) {
	fr := &fakeRenderer{}
	b := New(Config{DefaultAccess: Public, AppCSSURL: "/__gofastr/app.css", BaseURL: "https://canonical.example", PDFRenderer: fr}).
		Document(Document{Name: "doc", Path: "/doc", Build: docBuild("x")})
	getHost(t, mount(t, b), "/print/doc/pdf", "evil.attacker.example")
	if !strings.Contains(fr.gotHTML, `href="https://canonical.example/__gofastr/app.css"`) || strings.Contains(fr.gotHTML, "evil.attacker.example") || fr.gotBaseURL != "https://canonical.example" {
		t.Fatalf("PDF app.css / baseURL wrong: base=%q html=%q", fr.gotBaseURL, fr.gotHTML)
	}
}

func TestPDFAppCSSRelativeWhenNoBaseURL(t *testing.T) {
	fr := &fakeRenderer{}
	b := New(Config{DefaultAccess: Public, AppCSSURL: "/__gofastr/app.css", PDFRenderer: fr}).
		Document(Document{Name: "doc", Path: "/doc", Build: docBuild("x")})
	getHost(t, mount(t, b), "/print/doc/pdf", "evil.attacker.example")
	if strings.Contains(fr.gotHTML, "evil.attacker.example") || !strings.Contains(fr.gotHTML, `href="/__gofastr/app.css"`) {
		t.Fatalf("PDF app.css without BaseURL wrong: %q", fr.gotHTML)
	}
}

func TestPDFCSPAllowsBaseURLStyles(t *testing.T) {
	fr := &fakeRenderer{}
	b := New(Config{DefaultAccess: Public, AppCSSURL: "/__gofastr/app.css", BaseURL: "https://app.example.com:8443", PDFRenderer: fr}).
		Document(Document{Name: "doc", Path: "/doc", Build: docBuild("x")})
	h := mount(t, b)
	getHost(t, h, "/print/doc/pdf", "evil.attacker.example")
	csp := docCSP(t, fr.gotHTML)
	if !strings.Contains(csp, render.Escape("style-src 'self' 'unsafe-inline' https://app.example.com:8443;")) ||
		strings.Count(csp, "app.example.com") != 1 || strings.Contains(csp, "evil.attacker.example") {
		t.Fatalf("PDF CSP wrong: %q", csp)
	}
	if got := docCSP(t, get(t, h, "/print/doc").Body.String()); got != render.Escape(printCSP) {
		t.Errorf("HTML CSP = %q, want printCSP", got)
	}
}

func TestPDFCSPRefusesUncleanBaseURL(t *testing.T) {
	for _, base := range []string{
		"https://app.example.com; script-src *", "https://app.example.com%3Bscript-src",
		"https://user:pw@app.example.com", "javascript:alert(1)", "ftp://app.example.com",
		"app.example.com", "https://", "https://[::1]:8080", "https://app.example.com:80x", "https://app_example.com",
	} {
		fr := &fakeRenderer{}
		b := New(Config{DefaultAccess: Public, AppCSSURL: "/__gofastr/app.css", BaseURL: base, PDFRenderer: fr}).
			Document(Document{Name: "doc", Path: "/doc", Build: docBuild("x")})
		get(t, mount(t, b), "/print/doc/pdf")
		if got := docCSP(t, fr.gotHTML); got != render.Escape(printCSP) {
			t.Errorf("BaseURL %q widened PDF CSP: %q", base, got)
		}
	}
}

func TestCSPOriginKeepsSchemeHostPort(t *testing.T) {
	for base, want := range map[string]string{
		"https://app.example.com": "https://app.example.com", "https://app.example.com/": "https://app.example.com",
		"http://127.0.0.1:8082": "http://127.0.0.1:8082", "https://App.Example.com/base?x=1#f": "https://App.Example.com",
	} {
		if got := cspOrigin(base); got != want {
			t.Errorf("cspOrigin(%q) = %q, want %q", base, got, want)
		}
	}
}

func TestPDFFilenameParamCounts(t *testing.T) {
	for _, c := range []struct{ name, path, get, want string }{
		{"flat", "/flat", "/print/flat/pdf", `filename="flat.pdf"`},
		{"inv", "/inv/{id}", "/print/inv/9/pdf", `filename="inv-9.pdf"`},
		{"multi", "/m/{a}/{b}", "/print/m/1/2/pdf", `filename="multi.pdf"`},
		{"-.-", "/dashes", "/print/dashes/pdf", `filename="document.pdf"`},
		{".notes-", "/n/{id}", "/print/n/.7./pdf", `filename="notes-7.pdf"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := New(Config{DefaultAccess: Public, PDFRenderer: &fakeRenderer{}}).Document(Document{Name: c.name, Path: c.path, Build: docBuild("x")})
			if cd := get(t, mount(t, b), c.get).Header().Get("Content-Disposition"); !strings.Contains(cd, c.want) {
				t.Errorf("Content-Disposition = %q, want %q", cd, c.want)
			}
		})
	}
}

func TestPDFFilenameKeepsOnlySafeBytes(t *testing.T) {
	b := New(Config{DefaultAccess: Public, PDFRenderer: &fakeRenderer{}}).
		Document(Document{Name: "inv oice", Path: "/inv/{id}", Build: docBuild("x")})
	if cd := get(t, mount(t, b), `/print/inv/a%22%3B%20x=y%0D%0AZ/pdf`).Header().Get("Content-Disposition"); cd != `inline; filename="inv-oice-a-x-y.pdf"` {
		t.Fatalf("Content-Disposition = %q", cd)
	}
}

type panickingDoc struct{}

func (panickingDoc) Render() render.HTML { panic("db secret") }

func TestRenderPanicIsClean500(t *testing.T) {
	for _, route := range []string{"/print/doc", "/print/doc/pdf"} {
		t.Run(route, func(t *testing.T) {
			fr := &fakeRenderer{}
			b := New(Config{DefaultAccess: Public, PDFRenderer: fr}).Document(Document{
				Name: "doc", Path: "/doc", Build: func(*http.Request) (component.Component, error) { return panickingDoc{}, nil },
			})
			rec := get(t, mount(t, b), route)
			if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "db secret") || fr.gotHTML != "" {
				t.Fatalf("status=%d body=%q pdfHTML=%q", rec.Code, rec.Body.String(), fr.gotHTML)
			}
		})
	}
}

func assertGateCap(t *testing.T, g *gateRenderer, wantCap int) {
	t.Helper()
	arrived := 0
	for {
		select {
		case <-g.arrived:
			arrived++
		default:
			g.mu.Lock()
			maxSeen := g.max
			g.mu.Unlock()
			if arrived != wantCap || maxSeen > wantCap {
				t.Errorf("arrived=%d maxSeen=%d, want cap %d", arrived, maxSeen, wantCap)
			}
			return
		}
	}
}

func driveRenderCap(t *testing.T, cfg Config, wantCap, n int) {
	t.Helper()
	g := &gateRenderer{arrived: make(chan struct{}, n), release: make(chan struct{})}
	cfg.DefaultAccess, cfg.PDFRenderer = Public, g
	h := authed(mount(t, New(cfg).Document(Document{Name: "doc", Path: "/doc", Build: docBuild("<p>x</p>")})))

	type result struct {
		code  int
		retry string
	}
	results := make(chan result, n)
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			rec := get(t, h, "/print/doc/pdf")
			results <- result{code: rec.Code, retry: rec.Header().Get("Retry-After")}
		})
	}
	deadline := time.After(10 * time.Second)
	for busy := 0; busy < n-wantCap; busy++ {
		select {
		case res := <-results:
			if res.code != http.StatusServiceUnavailable || res.retry == "" {
				t.Errorf("overflow request: code=%d retry=%q, want 503 + Retry-After", res.code, res.retry)
			}
		case <-deadline:
			t.Fatalf("only %d of %d overflow requests answered while %d renders held", busy, n-wantCap, wantCap)
		}
	}
	close(g.release)
	wg.Wait()
	close(results)
	for res := range results {
		if res.code != http.StatusOK {
			t.Errorf("slot holder got %d, want 200", res.code)
		}
	}
	assertGateCap(t, g, wantCap)
}

func TestPDFRenderConcurrencyBounded(t *testing.T) {
	t.Run("default cap", func(t *testing.T) { driveRenderCap(t, Config{}, defaultMaxConcurrentRenders, 8) })
	t.Run("configured cap", func(t *testing.T) { driveRenderCap(t, Config{MaxConcurrentRenders: 2}, 2, 8) })
}

func TestPDFRefusedRequestHoldsNoRenderSlot(t *testing.T) {
	arrived, release := make(chan struct{}), make(chan struct{})
	policy := func(r *http.Request) (int, i18n.Phrase) {
		if r.Header.Get("X-Who") == "stranger" {
			arrived <- struct{}{}
			<-release
			return http.StatusForbidden, i18n.Phrase{}
		}
		return 0, i18n.Phrase{}
	}
	h := mount(t, New(Config{MaxConcurrentRenders: 1, PDFRenderer: &fakeRenderer{pdf: []byte("%PDF-1.4")}}).
		Document(Document{Name: "invoice", Path: "/invoice", Access: policy, Build: docBuild("<p>x</p>")}))
	refused := make(chan int, 1)
	go func() {
		req := httptest.NewRequest(http.MethodGet, "/print/invoice/pdf", nil)
		req.Header.Set("X-Who", "stranger")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		refused <- rec.Code
	}()
	<-arrived
	owner := get(t, h, "/print/invoice/pdf")
	close(release)
	if owner.Code != http.StatusOK || <-refused != http.StatusForbidden {
		t.Errorf("owner=%d, want 200 and stranger 403", owner.Code)
	}
}

func TestPDFAccessRefusalWinsOverBusy(t *testing.T) {
	g := &gateRenderer{arrived: make(chan struct{}, 1), release: make(chan struct{})}
	h := mount(t, New(Config{MaxConcurrentRenders: 1, PDFRenderer: g}).Document(Document{Name: "invoice", Path: "/invoice", Build: docBuild("<p>x</p>")}))
	done := make(chan struct{})
	go func() { defer close(done); get(t, authed(h), "/print/invoice/pdf") }()
	<-g.arrived
	anon := get(t, h, "/print/invoice/pdf")
	close(g.release)
	<-done
	if anon.Code != http.StatusUnauthorized {
		t.Errorf("unauthenticated while busy = %d, want 401", anon.Code)
	}
}

func TestPDFAccessRunsBeforeNotConfigured(t *testing.T) {
	ownerOnly := RequireOwner(func(_ *http.Request, u any) bool { return u == "owner-1" })
	h := mount(t, New(Config{}).
		Document(Document{Name: "invoice", Path: "/invoice/{id}", Build: docBuild("secret")}).
		Document(Document{Name: "receipt", Path: "/receipt/{id}", Access: ownerOnly, Build: docBuild("secret")}).
		Document(Document{Name: "flyer", Path: "/flyer", Access: Public, Build: docBuild("public")}))
	otherUser := handler.SetUser(context.Background(), "stranger")
	wrongScope := access.WithHeldScopes(handler.SetUser(context.Background(), "owner-1"), []string{"customers:read"})
	admitted := handler.SetUser(context.Background(), "owner-1")
	for _, tc := range []struct {
		name, path string
		ctx        context.Context
		want       int
	}{
		{"anonymous on default auth", "/print/invoice/42/pdf", context.Background(), http.StatusUnauthorized},
		{"wrong-scope token on default auth", "/print/invoice/42/pdf", wrongScope, http.StatusForbidden},
		{"non-owner on RequireOwner", "/print/receipt/42/pdf", otherUser, http.StatusForbidden},
		{"admitted owner gets 501", "/print/receipt/42/pdf", admitted, http.StatusNotImplemented},
		{"public doc gets 501", "/print/flyer/pdf", context.Background(), http.StatusNotImplemented},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil).WithContext(tc.ctx))
			if rec.Code != tc.want {
				t.Fatalf("GET %s (%s) = %d, want %d", tc.path, tc.name, rec.Code, tc.want)
			}
		})
	}
}

type stubDoc struct{ html render.HTML }

func (s stubDoc) Render() render.HTML { return s.html }

func docBuild(html string) func(*http.Request) (component.Component, error) {
	return func(*http.Request) (component.Component, error) { return stubDoc{html: render.HTML(html)}, nil }
}

func mount(t *testing.T, b *Battery) http.Handler {
	t.Helper()
	r := router.New()
	if err := b.RegisterRoutes(r); err != nil {
		t.Fatalf("RegisterRoutes: %v", err)
	}
	return r
}

func authed(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(handler.SetUser(r.Context(), struct{ ID string }{ID: "u1"})))
	})
}

func get(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func getHost(t *testing.T, h http.Handler, path, host string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Host = host
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func publicDocHandler(t *testing.T, doc Document) http.Handler {
	t.Helper()
	return mount(t, New(Config{DefaultAccess: Public}).Document(doc))
}

func TestMountsHTMLRoute(t *testing.T) {
	rec := get(t, publicDocHandler(t, Document{Name: "doc", Path: "/doc", Build: docBuild("<h1>Hi</h1>")}), "/print/doc")
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") ||
		!strings.HasPrefix(body, "<!doctype html>") || !strings.Contains(body, "<h1>Hi</h1>") {
		t.Fatalf("HTML route: status=%d ct=%q body=%q", rec.Code, rec.Header().Get("Content-Type"), body)
	}
}

func TestConfiguredBaseCSSReplacesTheBuiltInOne(t *testing.T) {
	doc := Document{Name: "doc", Path: "/doc", Build: docBuild("<h1>Hi</h1>")}
	own := get(t, mount(t, New(Config{DefaultAccess: Public, PrintBaseCSS: "h1{letter-spacing:3px}"}).Document(doc)), "/print/doc").Body.String()
	builtIn := get(t, publicDocHandler(t, doc), "/print/doc").Body.String()
	if !strings.Contains(own, "h1{letter-spacing:3px}") || strings.Contains(own, printBaseCSS) || !strings.Contains(builtIn, printBaseCSS) {
		t.Fatalf("configured base CSS not used alone:\n%s", own)
	}
}

func TestMountsPDFRoute(t *testing.T) {
	b := New(Config{DefaultAccess: Public, PDFRenderer: &fakeRenderer{}}).Document(Document{Name: "doc", Path: "/doc", Build: docBuild("<p>x</p>")})
	rec := get(t, mount(t, b), "/print/doc/pdf")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/pdf" {
		t.Fatalf("PDF route: status=%d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
}

func TestParamReachesBuild(t *testing.T) {
	var gotID string
	h := publicDocHandler(t, Document{
		Name: "invoice", Path: "/invoice/{id}",
		Build: func(r *http.Request) (component.Component, error) {
			gotID = router.Param(r, "id")
			return stubDoc{html: "ok"}, nil
		},
	})
	get(t, h, "/print/invoice/42")
	if gotID != "42" {
		t.Fatalf("Build saw id = %q, want 42", gotID)
	}
}

func TestBuildErrorIsCleanStatus(t *testing.T) {
	rec := get(t, publicDocHandler(t, Document{Name: "doc", Path: "/doc", Build: func(*http.Request) (component.Component, error) { return nil, ErrNotFound }}), "/print/doc")
	if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "runtime") || strings.Contains(rec.Body.String(), "goroutine") {
		t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
	}
}

func TestBuildErrorForbidden403(t *testing.T) {
	rec := get(t, publicDocHandler(t, Document{Name: "doc", Path: "/doc", Build: func(*http.Request) (component.Component, error) { return nil, ErrForbidden }}), "/print/doc")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

func TestBuildErrorGeneric500(t *testing.T) {
	rec := get(t, publicDocHandler(t, Document{Name: "doc", Path: "/doc", Build: func(*http.Request) (component.Component, error) { return nil, errors.New("db down: secret") }}), "/print/doc")
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "secret") {
		t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
	}
}

func TestBuildPanicIsClean500(t *testing.T) {
	rec := get(t, publicDocHandler(t, Document{Name: "doc", Path: "/doc", Build: func(*http.Request) (component.Component, error) { panic("boom-secret") }}), "/print/doc")
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "boom-secret") {
		t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
	}
}

func TestRefuseAnswersADeadLink(t *testing.T) {
	fail := ErrNotFound
	refuse := func(w http.ResponseWriter, _ *http.Request, status int) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte("the app's own page"))
	}
	access := Public
	b := New(Config{Refuse: refuse, DefaultAccess: func(r *http.Request) (int, i18n.Phrase) { return access(r) }}).Document(Document{
		Name: "doc", Path: "/doc", Build: func(*http.Request) (component.Component, error) { return nil, fail },
	})
	h := mount(t, b)
	check := func(want int, own bool) {
		t.Helper()
		if rec := get(t, h, "/print/doc"); rec.Code != want || strings.Contains(rec.Body.String(), "own page") != own {
			t.Errorf("status=%d body=%q, want %d own=%v", rec.Code, rec.Body.String(), want, own)
		}
	}
	check(http.StatusNotFound, true)
	fail = ErrForbidden
	check(http.StatusForbidden, true)
	fail = errors.New("store is down")
	check(http.StatusInternalServerError, false)
	access = RequireAuth
	check(http.StatusUnauthorized, true)
}

func TestDocumentAfterInitPanics(t *testing.T) {
	b := New(Config{}).Document(Document{Name: "a", Path: "/a", Build: docBuild("x")})
	mount(t, b)
	defer func() {
		if recover() == nil {
			t.Fatalf("expected panic on Document after Init")
		}
	}()
	b.Document(Document{Name: "b", Path: "/b", Build: docBuild("y")})
}

func TestTitleEscaped(t *testing.T) {
	body := get(t, publicDocHandler(t, Document{
		Name: "doc", Path: "/doc", Build: docBuild("x"),
		TitleFunc: func(*http.Request) string { return "<script>alert(1)</script>" },
	}), "/print/doc").Body.String()
	if strings.Contains(body, "<title><script>") || !strings.Contains(body, "<title>&lt;script&gt;") {
		t.Errorf("title escaping wrong: %q", body)
	}
}

func TestInitMountsViaFramework(t *testing.T) {
	b := New(Config{DefaultAccess: Public}).Document(Document{Name: "d", Path: "/d", Build: docBuild("<p>ok</p>")})
	if b.Name() != "print" {
		t.Fatalf("Name() = %q, want print", b.Name())
	}
	app := framework.NewApp()
	if err := b.Init(app); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if rec := get(t, app.Router(), "/print/d"); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}

func TestPageConstructors(t *testing.T) {
	if p := A4Portrait(MM(10)); p.Size != A4 || p.Orientation != Portrait || p.Margin.Top != "10mm" {
		t.Errorf("A4Portrait = %+v", p)
	}
	if p := LetterPortrait(MM(8)); p.Size != Letter || p.Orientation != Portrait {
		t.Errorf("LetterPortrait = %+v", p)
	}
}

func TestDocumentOwnsPageConfig(t *testing.T) {
	page := A4Portrait(MM(12))
	b := New(Config{DefaultAccess: Public}).Document(Document{
		Name: "receipt", Path: "/receipt", Page: &page, Build: docBuild(""),
	})
	page.Size = Letter
	if w := get(t, mount(t, b), "/print/receipt"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "size: A4;") {
		t.Fatalf("status=%d body=%s", w.Code, w.Body)
	}
}

func TestDocumentTitlePanicReturnsServerError(t *testing.T) {
	b := New(Config{DefaultAccess: Public}).Document(Document{
		Name: "receipt", Path: "/receipt", Build: docBuild(""),
		TitleFunc: func(*http.Request) string { panic("title callback failed") },
	})
	w := get(t, b.serveHTML(b.docs[0]), "/print/receipt")
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "title callback failed") {
		t.Fatalf("status=%d body=%s", w.Code, w.Body)
	}
}

func TestPrintRefusesRootPrefix(t *testing.T) {
	for _, prefix := range []string{"/", "//", "print"} {
		b := New(Config{PathPrefix: prefix}).Document(Document{Name: "invoice", Path: "/invoice/{id}", Build: docBuild("<p>x</p>")})
		if err := b.RegisterRoutes(router.New()); err == nil || !strings.Contains(err.Error(), "PathPrefix") {
			t.Fatalf("PathPrefix %q: err=%v, want PathPrefix refusal", prefix, err)
		}
	}
	b := New(Config{PathPrefix: "/docs/print/"})
	if got := b.ReservedEmbedPrefixes(); len(got) != 1 || got[0] != "/docs/print" {
		t.Fatalf("ReservedEmbedPrefixes = %v, want [/docs/print]", got)
	}
}

func TestRegisterRoutesIdempotent(t *testing.T) {
	b := New(Config{DefaultAccess: Public}).Document(Document{Name: "d", Path: "/d", Build: docBuild("x")})
	h := mount(t, b)
	if err := b.RegisterRoutes(nil); err != nil {
		t.Fatalf("second RegisterRoutes: %v", err)
	}
	if rec := get(t, h, "/print/d"); rec.Code != http.StatusOK {
		t.Fatalf("route broken after second register: %d", rec.Code)
	}
}

func TestDocumentPathCollisionPanics(t *testing.T) {
	for _, tc := range []struct {
		name string
		fn   func()
	}{
		{"autoprint suffix", func() { New(Config{}).Document(Document{Name: "x", Path: autoPrintSuffix, Build: docBuild("x")}) }},
		{"duplicate path", func() {
			New(Config{}).Document(Document{Name: "a", Path: "/same", Build: docBuild("x")}).
				Document(Document{Name: "b", Path: "/same", Build: docBuild("y")})
		}},
		{"no name", func() { New(Config{}).Document(Document{Path: "/x", Build: docBuild("x")}) }},
		{"duplicate name", func() {
			New(Config{}).Document(Document{Name: "a", Path: "/one", Build: docBuild("x")}).
				Document(Document{Name: "a", Path: "/two", Build: docBuild("y")})
		}},
		{"relative path", func() { New(Config{}).Document(Document{Name: "x", Path: "x", Build: docBuild("x")}) }},
		{"no build", func() { New(Config{}).Document(Document{Name: "x", Path: "/x"}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatalf("expected panic for %s", tc.name)
				}
			}()
			tc.fn()
		})
	}
}

func TestAutoPrintWiredOnHTMLNotPDF(t *testing.T) {
	fr := &fakeRenderer{}
	b := New(Config{DefaultAccess: Public, PDFRenderer: fr}).Document(Document{Name: "doc", Path: "/doc", AutoPrint: true, Build: docBuild("x")})
	h := mount(t, b)
	if html := get(t, h, "/print/doc").Body.String(); !strings.Contains(html, `<script src="/print/__autoprint.js"></script>`) {
		t.Errorf("HTML route missing auto-print script: %q", html)
	}
	get(t, h, "/print/doc/pdf")
	if strings.Contains(fr.gotHTML, "__autoprint.js") {
		t.Errorf("PDF must not include auto-print script: %q", fr.gotHTML)
	}
}

func TestAutoPrintRouteServesScript(t *testing.T) {
	rec := get(t, publicDocHandler(t, Document{Name: "doc", Path: "/doc", Build: docBuild("x")}), "/print/__autoprint.js")
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") || !strings.Contains(rec.Body.String(), "window.print()") {
		t.Fatalf("autoprint route: status=%d ct=%q body=%q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
}

func TestPrintLinkSpeaksCtx(t *testing.T) {
	b := New(Config{DefaultAccess: Public}).Document(Document{Name: "invoice", Path: "/invoice/{id}", Build: docBuild("x")})
	mount(t, b)
	cat := i18n.NewMapCatalog()
	cat.Set("fr", printLabel.Key(), i18n.Message{Text: "Imprimer"})
	ctx := i18n.WithTranslator(i18n.WithContext(context.Background(), i18n.Locale{Tag: "fr"}), i18n.NewTranslator(cat, "en"))
	if got := string(b.PrintLink(ctx, "invoice", map[string]string{"id": "1"}, "")); !strings.Contains(got, ">Imprimer<") {
		t.Errorf("French default label missing: %q", got)
	}
}

func TestPrintLink(t *testing.T) {
	b := New(Config{DefaultAccess: Public}).Document(Document{Name: "invoice", Path: "/invoice/{id}", Build: docBuild("x")})
	mount(t, b)
	got := string(b.PrintLink(nil, "invoice", map[string]string{"id": "42"}, "Print invoice"))
	for _, want := range []string{`href="/print/invoice/42"`, `target="_blank"`, `rel="noopener"`, ">Print invoice<"} {
		if !strings.Contains(got, want) {
			t.Errorf("PrintLink missing %q: %q", want, got)
		}
	}
	if s := b.PrintLink(nil, "nope", nil, "x"); s != "" {
		t.Errorf("unknown doc = %q, want empty", s)
	}
	if s := string(b.PrintLink(nil, "invoice", map[string]string{"id": "1"}, "")); !strings.Contains(s, ">Print<") {
		t.Errorf("default label missing: %q", s)
	}
	if s := string(b.PrintLink(nil, "invoice", map[string]string{"id": "a/b"}, "x")); strings.Contains(s, "a/b") {
		t.Errorf("param not escaped: %q", s)
	}
}

var followupCompStyle = registry.RegisterStyle("print-followup-comp", func(style.Theme) string {
	return `[data-cui-comp="print-followup-comp"]{color:var(--color-primary)}`
})

type followupStyledComp struct{}

func (followupStyledComp) Render() render.HTML {
	return followupCompStyle.WrapHTML(render.HTML(`<p>styled</p>`))
}

func TestComponentCSSInlinedWhenUsed(t *testing.T) {
	h := publicDocHandler(t, Document{Name: "doc", Path: "/doc", Build: func(*http.Request) (component.Component, error) { return followupStyledComp{}, nil }})
	if body := get(t, h, "/print/doc").Body.String(); !strings.Contains(body, `[data-cui-comp="print-followup-comp"]`) {
		t.Errorf("scoped component CSS not inlined: %q", body)
	}
}

func TestNoComponentCSSWhenUnused(t *testing.T) {
	if body := get(t, publicDocHandler(t, Document{Name: "doc", Path: "/doc", Build: docBuild("<p>plain</p>")}), "/print/doc").Body.String(); strings.Contains(body, "print-followup-comp") {
		t.Errorf("unexpected component CSS for marker-free body")
	}
}

func fileApp(t *testing.T, refuse func(http.ResponseWriter, *http.Request, int)) (*Battery, *framework.App) {
	t.Helper()
	app := framework.NewApp()
	app.Router().Get("/app.css", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(":root{--from-the-app:1}")) }))
	b := New(Config{AppCSSURL: "/app.css", Refuse: refuse, DefaultAccess: RequireOwner(func(_ *http.Request, user any) bool { return user == "ruth" })})
	b.Document(Document{
		Name: "invoice", Path: "/invoice/{id}", Title: "Invoice", AutoPrint: true, Stylesheet: ".sum{color:red}",
		Build: func(r *http.Request) (component.Component, error) {
			if router.Param(r, "id") != "a 7" {
				return nil, ErrNotFound
			}
			return stubDoc{html: render.HTML("<p>Seven</p>")}, nil
		},
	})
	if err := b.Init(app); err != nil {
		t.Fatal(err)
	}
	return b, app
}

func TestFileOpensWithoutTheApp(t *testing.T) {
	b, app := fileApp(t, nil)
	ruth := handler.SetUser(context.Background(), "ruth")
	page, err := b.File(ruth, "invoice", map[string]string{"id": "a 7"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<p>Seven</p>", "--from-the-app:1", ".sum{color:red}", "@page", "<title>Invoice</title>"} {
		if !strings.Contains(page, want) {
			t.Errorf("file lacks %q", want)
		}
	}
	for _, not := range []string{"<script", "<link", "/app.css"} {
		if strings.Contains(page, not) {
			t.Errorf("file needs the app: %q", not)
		}
	}
	r, err := http.NewRequestWithContext(ruth, http.MethodGet, "/print/invoice/a%207", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	w := &pageBuf{head: http.Header{}}
	app.Router().ServeHTTP(w, r)
	if rec := w.String(); !strings.Contains(rec, `href="/app.css"`) || !strings.Contains(rec, autoPrintSuffix) {
		t.Errorf("page changed: %s", rec)
	}
}

type pageBuf = page

func TestFileAsksTheAccessPolicy(t *testing.T) {
	for name, refuse := range map[string]func(http.ResponseWriter, *http.Request, int){
		"no page of its own": nil,
		"a page of its own":  func(w http.ResponseWriter, _ *http.Request, _ int) { _, _ = w.Write([]byte("Sorry, not found")) },
		"a redirect":         func(w http.ResponseWriter, r *http.Request, _ int) { http.Redirect(w, r, "/", http.StatusSeeOther) },
	} {
		t.Run(name, func(t *testing.T) { fileRefuses(t, refuse) })
	}
}

func fileRefuses(t *testing.T, refuse func(http.ResponseWriter, *http.Request, int)) {
	b, _ := fileApp(t, refuse)
	ruth, sam := handler.SetUser(context.Background(), "ruth"), handler.SetUser(context.Background(), "sam")
	for name, c := range map[string]struct {
		ctx     context.Context
		doc, id string
		want    error
	}{
		"nobody":           {context.Background(), "invoice", "a 7", ErrForbidden},
		"somebody else":    {sam, "invoice", "a 7", ErrForbidden},
		"no such record":   {ruth, "invoice", "8", ErrNotFound},
		"no such document": {ruth, "receipt", "a 7", ErrNotFound},
	} {
		if got, err := b.File(c.ctx, c.doc, map[string]string{"id": c.id}); !errors.Is(err, c.want) || got != "" {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
}

func TestPageCSSFromConfig(t *testing.T) {
	for _, c := range []struct {
		name string
		page PageConfig
		want string
	}{
		{"a4 portrait", PageConfig{Size: A4, Orientation: Portrait, Margin: MM(12)}, "@page { size: A4; margin: 12mm 12mm 12mm 12mm; }"},
		{"a4 landscape", PageConfig{Size: A4, Orientation: Landscape, Margin: MM(10)}, "@page { size: A4 landscape; margin: 10mm 10mm 10mm 10mm; }"},
		{"letter", PageConfig{Size: Letter, Orientation: Portrait, Margin: MM(20)}, "@page { size: Letter; margin: 20mm 20mm 20mm 20mm; }"},
		{"legal landscape", PageConfig{Size: Legal, Orientation: Landscape, Margin: MM(5)}, "@page { size: Legal landscape; margin: 5mm 5mm 5mm 5mm; }"},
		{"custom", PageConfig{Size: Custom, CustomWidth: "80mm", CustomHeight: "auto", Margin: MM(2)}, "@page { size: 80mm auto; margin: 2mm 2mm 2mm 2mm; }"},
		{"asymmetric margins", PageConfig{Size: A4, Margin: Margins{Top: "1in", Right: "2cm", Bottom: "10pt", Left: "5px"}}, "@page { size: A4; margin: 1in 2cm 10pt 5px; }"},
		{"no size", PageConfig{Margin: MM(12)}, "@page { size: A4; margin: 12mm 12mm 12mm 12mm; }"},
		{"an unknown size, landscape", PageConfig{Size: "Tabloid", Orientation: Landscape, Margin: MM(12)}, "@page { size: A4 landscape; margin: 12mm 12mm 12mm 12mm; }"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := pageCSS(c.page); got != c.want {
				t.Errorf("pageCSS() = %q, want %q", got, c.want)
			}
		})
	}
}

func TestCustomLengthRejected(t *testing.T) {
	got := pageCSS(PageConfig{Size: Custom, CustomWidth: "80mm;}body{display:none}@page{", CustomHeight: "auto"})
	if strings.Contains(got, "display:none") || !strings.Contains(got, "210mm auto") {
		t.Fatalf("unexpected pageCSS: %q", got)
	}
}

func TestShellDeclaresLang(t *testing.T) {
	for _, tc := range []struct{ lang, want string }{
		{"", `<html dir="ltr" lang="en">`},
		{"he", `<html dir="rtl" lang="he">`},
		{`x"><b`, `<html dir="ltr" lang="x&quot;&gt;&lt;b">`},
	} {
		if out := renderShell(shellInput{Lang: tc.lang, Title: "t"}); !strings.Contains(out, tc.want) {
			t.Errorf("lang %q: want %s", tc.lang, tc.want)
		}
	}
}

func TestLinksAppCSSWhenSet(t *testing.T) {
	out := renderShell(shellInput{Title: "t", AppCSSHref: "/__gofastr/app.css", BaseCSS: "x", PageCSS: "y"})
	if !strings.Contains(out, `<link rel="stylesheet" href="/__gofastr/app.css">`) {
		t.Errorf("app.css link missing: %q", out)
	}
}

func TestNoAppCSSWhenUnset(t *testing.T) {
	if out := renderShell(shellInput{Title: "t", BaseCSS: "x", PageCSS: "y"}); strings.Contains(out, `<link rel="stylesheet"`) {
		t.Errorf("unexpected stylesheet link: %q", out)
	}
}

func TestNeverLinksRuntimeJS(t *testing.T) {
	if out := renderShell(shellInput{Title: "t", BaseCSS: "x", PageCSS: "y", AutoPrintSrc: "/print/__autoprint.js"}); strings.Contains(out, "runtime.js") {
		t.Errorf("print shell linked runtime.js: %q", out)
	}
}

func TestAutoPrintUsesExternalScript(t *testing.T) {
	out := renderShell(shellInput{Title: "t", BaseCSS: "x", PageCSS: "y", AutoPrintSrc: "/print/__autoprint.js"})
	if !strings.Contains(out, `<script src="/print/__autoprint.js"></script>`) || strings.Contains(out, "window.print") {
		t.Errorf("auto-print script wrong: %q", out)
	}
}

func TestEffectivePageInherits(t *testing.T) {
	got := effectivePage(&PageConfig{Margin: MM(20)}, PageConfig{Size: A4, Orientation: Portrait, Margin: MM(12)})
	if got.Size != A4 || got.Orientation != Portrait || got.Margin.Top != "20mm" {
		t.Errorf("effectivePage = %+v", got)
	}
	label := effectivePage(&PageConfig{Size: Custom, CustomWidth: "80mm", CustomHeight: "40mm"}, PageConfig{Size: A4, CustomWidth: "1mm", Margin: MM(12)})
	if label.Size != Custom || label.CustomWidth != "80mm" || label.CustomHeight != "40mm" || label.Margin.Top != "12mm" {
		t.Errorf("effectivePage of a custom size = %+v", label)
	}
}

func TestShellAssetsRedSchemeGuarded(t *testing.T) {
	for _, a := range []struct{ name, val string }{
		{"javascript", "javascript:alert(1)"},
		{"vbscript", "vbscript:x"},
		{"data", "data:text/html,x"},
		{"protocol-relative", "//evil.example/p"},
	} {
		t.Run("css/"+a.name, func(t *testing.T) {
			if out := renderShell(shellInput{Title: "t", AppCSSHref: a.val, BaseCSS: "x", PageCSS: "y"}); strings.Contains(out, `href="`+a.val+`"`) {
				t.Errorf("SECURITY: [print-shell-asset-scheme] hostile css href %q rendered", a.val)
			}
		})
		t.Run("script/"+a.name, func(t *testing.T) {
			if out := renderShell(shellInput{Title: "t", BaseCSS: "x", PageCSS: "y", AutoPrintSrc: a.val}); strings.Contains(out, `src="`+a.val+`"`) {
				t.Errorf("SECURITY: [print-shell-asset-scheme] hostile script src %q rendered", a.val)
			}
		})
	}
	out := renderShell(shellInput{Title: "t", BaseCSS: "x", PageCSS: "y", AppCSSHref: "/__gofastr/app.css", AutoPrintSrc: "/print/__autoprint.js"})
	if !strings.Contains(out, `<link rel="stylesheet" href="/__gofastr/app.css">`) || !strings.Contains(out, `<script src="/print/__autoprint.js"></script>`) {
		t.Errorf("valid shell assets dropped:\n%s", out)
	}
}

func TestSecPerUserDocNotPublic(t *testing.T) {
	b := New(Config{}).Document(Document{Name: "invoice", Path: "/invoice/{id}", Build: docBuild("secret")})
	if rec := get(t, mount(t, b), "/print/invoice/42"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous read = %d, want 401", rec.Code)
	}
}

func TestSecComponentEscapedBodySafe(t *testing.T) {
	h := publicDocHandler(t, Document{
		Name: "echo", Path: "/echo/{id}",
		Build: func(r *http.Request) (component.Component, error) {
			return stubDoc{html: render.Text(router.Param(r, "id"))}, nil
		},
	})
	if body := get(t, h, "/print/echo/%3Cscript%3Ealert(1)%3C%2Fscript%3E").Body.String(); strings.Contains(body, "<script>alert(1)</script>") {
		t.Fatalf("unescaped script reached page: %q", body)
	}
}

func TestSecRawBodyIsTrustBoundary(t *testing.T) {
	h := publicDocHandler(t, Document{Name: "raw", Path: "/raw", Build: docBuild("<b data-x>raw</b>")})
	if body := get(t, h, "/print/raw").Body.String(); !strings.Contains(body, "<b data-x>raw</b>") {
		t.Errorf("raw HTML body not passed verbatim: %q", body)
	}
}

func TestSecNoStoreOnPerUserDoc(t *testing.T) {
	rec := get(t, publicDocHandler(t, Document{Name: "doc", Path: "/doc", Build: docBuild("x")}), "/print/doc")
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", cc)
	}
}

func TestSecCSPInlineStyleNotScript(t *testing.T) {
	csp := get(t, publicDocHandler(t, Document{Name: "doc", Path: "/doc", Build: docBuild("x")}), "/print/doc").Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "style-src 'self' 'unsafe-inline'") || !strings.Contains(csp, "script-src 'self'") || strings.Contains(csp, "script-src 'self' 'unsafe-inline'") {
		t.Errorf("unexpected print CSP: %q", csp)
	}
}

func TestPDFBlocksInternalSubresource(t *testing.T) {
	out := renderShell(shellInput{Title: "receipt", BaseCSS: "x", PageCSS: "y"})
	if !strings.Contains(out, `http-equiv="Content-Security-Policy"`) || !strings.Contains(out, render.Escape(printCSP)) || !strings.Contains(printCSP, "default-src 'self'") {
		t.Fatalf("SECURITY: [ssrf] in-document CSP wrong:\n%s", out)
	}
	metaIdx := strings.Index(out, "Content-Security-Policy")
	for _, tag := range []string{"<link", "<script", "<img", "<body"} {
		if i := strings.Index(out, tag); i >= 0 && i < metaIdx {
			t.Errorf("SECURITY: [ssrf] %s appears before CSP meta", tag)
		}
	}
}

func TestPrintBaseCSSHasTheColumnKnob(t *testing.T) {
	if !strings.Contains(printBaseCSS, "var(--ui-print-doc-max-width, 820px)") {
		t.Fatal("printBaseCSS lost --ui-print-doc-max-width knob")
	}
}

func TestPrintTextUsesTheThemeBodyFont(t *testing.T) {
	if !strings.Contains(printBaseCSS, "font-family: var(--font-body,") {
		t.Fatal("printBaseCSS lost --font-body font-family")
	}
}

func TestPrintPreservesDataTableCellStyles(t *testing.T) {
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	amount := ui.DataTableRows(ui.DataTableConfig{}, []ui.Column{{Key: "amount", Header: "Amount", Align: "end"}}, []ui.Row{
		{Cells: map[string]render.HTML{"amount": render.Text("$24.00")}},
		{Cells: map[string]render.HTML{"amount": render.Text("$18.00")}},
	})
	body := string(amount) + `<table id="plain"><tbody><tr><td>Summary</td></tr></tbody></table>`
	b := New(Config{DefaultAccess: Public, AppCSSURL: "/app.css"}).Document(Document{Name: "doc", Path: "/doc", Build: docBuild(body)})
	mux := http.NewServeMux()
	mux.HandleFunc("/app.css", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css")
		_, _ = io.WriteString(w, `:root {color-scheme: light dark;} body {font-size: 20px; line-height: 2;}`)
	})
	mux.Handle("/", mount(t, b))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t)
	var got struct {
		DataAlign, PlainAlign, DataPadding, PlainPadding, Scheme, FontSize string
	}
	if err := chromedp.Do(ctx, chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Media: "print"}),
		chromedp.Navigate(srv.URL+"/print/doc"), chromedptest.EvalInto(`(() => {
			const data = getComputedStyle(document.querySelector('.fui-data-table__table tbody td'));
			const plain = getComputedStyle(document.querySelector('#plain td'));
			return {DataAlign: data.textAlign, PlainAlign: plain.textAlign,
				DataPadding: data.paddingInlineStart, PlainPadding: plain.paddingInlineStart,
				Scheme: getComputedStyle(document.documentElement).colorScheme,
				FontSize: getComputedStyle(document.body).fontSize};
		})()`, &got)); err != nil {
		t.Fatal(err)
	}
	if got.DataAlign != "end" || got.PlainAlign != "start" || got.DataPadding != "16px" || got.PlainPadding != "8px" || got.Scheme != "light" || got.FontSize != "16px" {
		t.Errorf("printed styles = %+v", got)
	}
}
