package print

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/access"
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
