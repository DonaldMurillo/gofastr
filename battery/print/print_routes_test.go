package print

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
)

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
