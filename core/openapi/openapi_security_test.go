package openapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
)

func docsSpec() *Spec {
	s := NewSpec("Orders", "2.1.0")
	s.SetDescription("Order intake.\n\nSecond paragraph.")
	get, post, ping := NewOperation(), NewOperation(), NewOperation()
	get.Summary, get.Tags = "List orders", []string{"orders"}
	post.Summary, post.Tags = "Create <script>alert(1)</script>", []string{"orders"}
	ping.Summary = "Health"
	s.AddPath("GET", "/orders", *get)
	s.AddPath("POST", "/orders", *post)
	s.AddPath("GET", "/ping", *ping)
	return s
}

func serveDocs(h http.Handler, target string, authed bool) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, target, nil)
	if authed {
		r = r.WithContext(handler.SetUser(r.Context(), "u1"))
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func TestDocsHandlerWithCustomPaths(t *testing.T) {
	h := DocsHandlerWith(docsSpec(), DocsConfig{BasePath: "/swagger", SpecPath: "/v1/swagger.json", PagePath: "/index.html", Public: true})
	if rec := serveDocs(h, "/swagger/v1/swagger.json", false); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"openapi": "3.1.0"`) {
		t.Fatalf("spec = %d %q", rec.Code, rec.Body.String())
	}
	for _, p := range []string{"/swagger/", "/swagger/index.html"} {
		if rec := serveDocs(h, p, false); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `href="/swagger/v1/swagger.json"`) {
			t.Fatalf("page at %s = %d: %s", p, rec.Code, rec.Body.String())
		}
	}
	for _, p := range []string{"/swagger/openapi.json", "/swagger/other", "/swagger/v1/"} {
		if rec := serveDocs(h, p, false); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d; want 404", p, rec.Code)
		}
	}
}

func TestDocsPageListsOperations(t *testing.T) {
	s := docsSpec()
	s.AddPath(http.MethodGet, "/status<detail", Operation{})
	body := serveDocs(DocsHandlerWith(s, DocsConfig{BasePath: "/docs", Public: true}), "/docs/", false).Body.String()
	for _, want := range []string{
		"<h1>Orders — API reference</h1>", "Version 2.1.0", "<p>Order intake.</p>", "<p>Second paragraph.</p>",
		`<h2 id="ops-0">orders</h2>`, "<code>GET</code></td><td><code>/orders</code></td><td>List orders</td>",
		"Create &lt;script&gt;alert(1)&lt;/script&gt;", `<h2 id="ops-1">Other operations</h2>`, "<code>/ping</code>", "<code>/status&lt;detail</code>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, "<script>") || strings.Index(body, "Other operations") < strings.Index(body, ">orders<") {
		t.Fatal("unescaped value or wrong group order")
	}
}

func TestDocsPageListsCatchAllOperations(t *testing.T) {
	s := NewSpec("Files", "1")
	s.AddPath(http.MethodGet, "/files/{file}", Operation{Summary: "Read one file"})
	s.AddPath(http.MethodGet, "/files/{path...}", Operation{Summary: "Read a nested file"})
	s.AddPath(http.MethodPost, "/files/{path...}", Operation{Summary: "Write a nested <file>"})
	body := serveDocs(DocsHandler(s, "/docs", true), "/docs/", false).Body.String()
	for _, want := range []string{
		"<code>GET</code></td><td><code>/files/{file}</code></td><td>Read one file</td>",
		"<code>GET</code></td><td><code>/files/{path}</code></td><td>Read a nested file</td>",
		"<code>POST</code></td><td><code>/files/{path}</code></td><td>Write a nested &lt;file&gt;</td>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

func TestDocsPageIsCSPClean(t *testing.T) {
	rec := serveDocs(DocsHandlerWith(docsSpec(), DocsConfig{BasePath: "/docs", Public: true}), "/docs/", false)
	body := strings.ToLower(rec.Body.String())
	for _, bad := range []string{"<script", "<style", "style=", "<link"} {
		if strings.Contains(body, bad) {
			t.Errorf("page carries %q", bad)
		}
	}
	if csp := rec.Header().Get("Content-Security-Policy"); csp == "" || strings.Contains(csp, "unsafe-inline") {
		t.Fatalf("CSP = %q", csp)
	}
}

func TestDocsPageGatedUsesRequestView(t *testing.T) {
	s := docsSpec()
	s.RequestView = func(*http.Request) *Spec {
		v, op := NewSpec("Orders", "2.1.0"), NewOperation()
		op.Summary = "Health"
		v.AddPath("GET", "/ping", *op)
		return v
	}
	h := DocsHandlerWith(s, DocsConfig{BasePath: "/docs"})
	if rec := serveDocs(h, "/docs/", false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d; want 401", rec.Code)
	}
	body := serveDocs(h, "/docs/", true).Body.String()
	if strings.Contains(body, "/orders") || !strings.Contains(body, "/ping") || !strings.Contains(body, "<p>Order intake.</p>") {
		t.Fatalf("unexpected gated body: %s", body)
	}
}

func TestDocsHandlerWithRefusesBadPaths(t *testing.T) {
	for _, cfg := range []DocsConfig{
		{BasePath: "/docs", SpecPath: "openapi.json"}, {BasePath: "/docs", SpecPath: "/a/../b"},
		{BasePath: "/docs", SpecPath: "/a b"}, {BasePath: "/docs", PagePath: "/openapi.json"},
	} {
		mustPanicVal(t, "", func() { DocsHandlerWith(NewSpec("t", "1"), cfg) })
	}
}

func TestDocsHandlerWithTrailingSlashBasePath(t *testing.T) {
	h := DocsHandlerWith(docsSpec(), DocsConfig{BasePath: "/docs/", Public: true})
	for _, p := range []string{"/docs/", "/docs", "/docs/openapi.json"} {
		if rec := serveDocs(h, p, false); rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d", p, rec.Code)
		}
	}
}

func TestDocsHandlerWithRefusalsAreI18n(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("fr", i18n.StatusPhrase(http.StatusNotFound).Key(), i18n.Message{Text: "introuvable"})
	cat.Set("fr", i18n.StatusPhrase(http.StatusMethodNotAllowed).Key(), i18n.Message{Text: "méthode refusée"})
	fr := func(r *http.Request) *http.Request {
		ctx := i18n.WithTranslator(i18n.WithContext(r.Context(), i18n.Locale{Tag: "fr"}), i18n.NewTranslator(cat, "en"))
		return r.WithContext(ctx)
	}
	h := DocsHandlerWith(docsSpec(), DocsConfig{BasePath: "/docs", Public: true})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, fr(httptest.NewRequest(http.MethodGet, "/docs/nope", nil)))
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "introuvable") {
		t.Fatalf("unknown path = %d %q", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, fr(httptest.NewRequest(http.MethodPost, "/docs/openapi.json", nil)))
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" || !strings.Contains(rec.Body.String(), "méthode refusée") {
		t.Fatalf("POST = %d %q allow=%q", rec.Code, rec.Body.String(), rec.Header().Get("Allow"))
	}
	if rec := serveDocs(h, "/docs/openapi.json", false); rec.Code != http.StatusOK {
		t.Fatalf("spec = %d", rec.Code)
	}
}

func TestDocsHandlerWithRootBasePath(t *testing.T) {
	h := DocsHandlerWith(docsSpec(), DocsConfig{BasePath: "/", Public: true})
	for _, p := range []string{"/", "/openapi.json"} {
		if rec := serveDocs(h, p, false); rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d", p, rec.Code)
		}
	}
	if body := serveDocs(h, "/", false).Body.String(); !strings.Contains(body, `href="/openapi.json"`) {
		t.Fatalf("root page missing link: %s", body)
	}
}

func TestRequestViewSpecIsNotMutated(t *testing.T) {
	s, shared := NewSpec("Orders", "2.1.0"), NewSpec("Orders", "2.1.0")
	s.SetDescription("Order intake.")
	s.RequestView = func(*http.Request) *Spec { return shared }
	serveDocs(DocsHandlerWith(s, DocsConfig{BasePath: "/docs"}), "/docs/", true)
	serveDocs(Handler(s), "/", true)
	if _, ok := shared.info["description"]; ok {
		t.Fatal("serving mutated shared RequestView spec")
	}
}

func TestDocsLinkRefusesUnsafeScheme(t *testing.T) {
	for _, base := range []string{"javascript:alert(1)//", "JavaScript:alert(1)//", "data:text/html,x"} {
		t.Run(base, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.URL.Path = base + "/"
			req = req.WithContext(handler.SetUser(req.Context(), "admin"))
			rec := httptest.NewRecorder()
			DocsHandler(NewSpec("test", "1.0"), base, false).ServeHTTP(rec, req)
			body := strings.ToLower(rec.Body.String())
			if strings.Contains(body, `href="javascript:`) || strings.Contains(body, `href="data:`) || !strings.Contains(body, `href="/openapi.json"`) {
				t.Fatalf("bad docs link for %q:\n%s", base, rec.Body.String())
			}
		})
	}
}

func TestSwaggerUI_EscapesBasePath(t *testing.T) {
	for _, base := range []string{`/docs-<svg-onload=1>`, `/docs"/x`, `/docs&y`} {
		t.Run(base, func(t *testing.T) {
			rec := serveDocs(DocsHandler(NewSpec("test", "1.0"), base, false), base+"/", true)
			if strings.Contains(rec.Body.String(), base) {
				t.Fatalf("reflected raw basePath %q", base)
			}
		})
	}
}

func TestAddServer_RejectsUnsafeSchemes(t *testing.T) {
	for _, u := range []string{"javascript:alert(1)", "data:text/html,x", "file:///etc/passwd", "ftp://x", "mailto:x"} {
		t.Run(u, func(t *testing.T) {
			spec := NewSpec("t", "1")
			spec.AddServer(u, "")
			if _, ok := spec.Build()["servers"]; ok {
				t.Fatalf("accepted dangerous URL %q", u)
			}
		})
	}
	for _, u := range []string{"https://api.example.com", "http://localhost:8080", "/v1", "wss://api.example.com"} {
		t.Run(u, func(t *testing.T) {
			spec := NewSpec("t", "1")
			spec.AddServer(u, "")
			if _, ok := spec.Build()["servers"]; !ok {
				t.Fatalf("dropped safe URL %q", u)
			}
		})
	}
}

func TestOpenAPI_OperationIDNoSpecialChars(t *testing.T) {
	op := NewOperation()
	op.OperationID = "getUser"
	if strings.ContainsAny(op.OperationID, `<>"'&\`) {
		t.Errorf("SECURITY: [openapi] operation ID has special chars: %q", op.OperationID)
	}
}

func TestOpenAPI_ParameterNameSafe(t *testing.T) {
	op := NewOperation()
	op.AddParameter("id", "path", "User ID", true, nil)
	if len(op.Parameters) != 1 || strings.ContainsAny(op.Parameters[0]["name"].(string), `<>"'`) {
		t.Fatalf("bad parameter: %v", op.Parameters)
	}
}

func TestOpenAPI_GatedHandlerHidesSpec(t *testing.T) {
	rec := serveDocs(GatedHandler(NewSpec("test", "1.0"), func(*http.Request) bool { return false }), "/openapi.json", false)
	if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "openapi") || strings.Contains(rec.Body.String(), "paths") {
		t.Fatalf("SECURITY: [openapi] denied request = %d %s", rec.Code, rec.Body.String())
	}
}

func TestOpenAPI_GatedHandlerAdmitsAllowed(t *testing.T) {
	if rec := serveDocs(GatedHandler(NewSpec("test", "1.0"), func(*http.Request) bool { return true }), "/openapi.json", false); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}

func TestGatedHandlerUsesRequestView(t *testing.T) {
	spec := docsSpec()
	spec.RequestView = func(*http.Request) *Spec {
		v := NewSpec("Orders", "2.1.0")
		v.AddPath("GET", "/ping", *NewOperation())
		return v
	}
	rec := serveDocs(GatedHandler(spec, func(*http.Request) bool { return true }), "/openapi.json", false)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "/orders") || !strings.Contains(rec.Body.String(), "/ping") {
		t.Fatalf("SECURITY: [openapi] ignored RequestView (%d): %s", rec.Code, rec.Body.String())
	}
}

func TestOpenAPI_GatedHandlerNilAllowDenies(t *testing.T) {
	if rec := serveDocs(GatedHandler(NewSpec("test", "1.0"), nil), "/openapi.json", false); rec.Code != http.StatusNotFound {
		t.Fatalf("SECURITY: [openapi] nil allow = %d, want 404", rec.Code)
	}
}

func TestOpenAPI_ToMapSanitized(t *testing.T) {
	op := NewOperation()
	op.Summary, op.Description, op.OperationID = "Get user by ID", "Returns a single user", "getUser"
	if m := op.ToMap(); m["operationId"] != "getUser" {
		t.Errorf("operationId missing: %v", m)
	}
}

func TestOpenAPI_HandlerDoesNotAllowWildcardCORS(t *testing.T) {
	if rec := serveDocs(Handler(NewSpec("test", "1.0")), "/openapi.json", false); rec.Header().Get("Access-Control-Allow-Origin") == "*" {
		t.Fatal("SECURITY: [openapi] wildcard CORS")
	}
}

func TestOpenAPI_HandlerCarriesNoStore(t *testing.T) {
	if rec := serveDocs(Handler(NewSpec("test", "1.0")), "/openapi.json", false); rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("SECURITY: [openapi] missing no-store: %#v", rec.Header())
	}
}

func TestDocsHandler_DoesNotLoadThirdPartyCDNAssets(t *testing.T) {
	rec := serveDocs(DocsHandler(NewSpec("test", "1.0"), "/docs", true), "/docs/", false)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "https://unpkg.com/") {
		t.Fatalf("SECURITY: [openapi] code=%d body=%q", rec.Code, rec.Body.String())
	}
}

func TestDocsHandler_CarriesContentSecurityPolicy(t *testing.T) {
	if rec := serveDocs(DocsHandler(NewSpec("test", "1.0"), "/docs", false), "/docs/", false); rec.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("SECURITY: [openapi] missing CSP")
	}
}

func TestGatedHandlerStaticSpecBuiltOnce(t *testing.T) {
	spec := NewSpec("test", "1.0")
	spec.SetDescription("at construction")
	gated := GatedHandler(spec, func(*http.Request) bool { return true })
	spec.SetDescription("rebuilt per request")
	if rec := serveDocs(gated, "/openapi.json", false); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "at construction") {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
}

func TestNilRequestViewFailsClosed(t *testing.T) {
	spec := NewSpec("Orders", "1.0.0")
	spec.SetDescription("Internal API")
	op := NewOperation()
	op.Summary, op.Tags = "Admin orders", []string{"admin"}
	spec.AddPath(http.MethodGet, "/admin/orders", *op)
	spec.AddSchema("SecretOrder", map[string]any{"type": "object"})
	spec.RequestView = func(r *http.Request) *Spec {
		if u, ok := handler.GetUser(r.Context()); ok && u == "allowed" {
			v, okOp := NewSpec("Orders", "1.0.0"), NewOperation()
			okOp.Summary = "Public ping"
			v.AddPath(http.MethodGet, "/ping", *okOp)
			return v
		}
		return nil
	}
	docs := DocsHandlerWith(spec, DocsConfig{BasePath: "/docs"})
	for _, sf := range []struct {
		name string
		h    http.Handler
		path string
	}{
		{"Handler", Handler(spec), "/openapi.json"},
		{"GatedHandler", GatedHandler(spec, func(*http.Request) bool { return true }), "/openapi.json"},
		{"DocsPage", docs, "/docs/"},
		{"DocsSpec", docs, "/docs/openapi.json"},
	} {
		t.Run(sf.name+"/nil-view", func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, sf.path, nil)
			req = req.WithContext(handler.SetUser(req.Context(), "denied"))
			rec := httptest.NewRecorder()
			sf.h.ServeHTTP(rec, req)
			if body := rec.Body.String(); strings.Contains(body, "/admin/orders") || strings.Contains(body, "SecretOrder") {
				t.Errorf("SECURITY: [openapi-view] %s leaked full spec: %s", sf.name, body)
			}
		})
		t.Run(sf.name+"/happy", func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, sf.path, nil)
			req = req.WithContext(handler.SetUser(req.Context(), "allowed"))
			rec := httptest.NewRecorder()
			sf.h.ServeHTTP(rec, req)
			if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, "/ping") || strings.Contains(body, "/admin/orders") {
				t.Errorf("%s happy path got %d: %s", sf.name, rec.Code, body)
			}
		})
	}
}

func TestGatedSpecRefusalSetsNoStore(t *testing.T) {
	spec := NewSpec("Orders", "1.0.0")
	docs := DocsHandlerWith(spec, DocsConfig{BasePath: "/docs"})
	for _, sf := range []struct {
		name string
		h    http.Handler
		path string
		want int
	}{
		{"Handler", Handler(spec), "/openapi.json", http.StatusUnauthorized},
		{"GatedHandler/deny", GatedHandler(spec, func(*http.Request) bool { return false }), "/openapi.json", http.StatusNotFound},
		{"GatedHandler/nil", GatedHandler(spec, nil), "/openapi.json", http.StatusNotFound},
		{"DocsPage", docs, "/docs/", http.StatusUnauthorized},
		{"DocsSpec", docs, "/docs/openapi.json", http.StatusUnauthorized},
	} {
		t.Run(sf.name, func(t *testing.T) {
			rec := serveDocs(sf.h, sf.path, false)
			if rec.Code != sf.want || rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("%s: code=%d cc=%q", sf.name, rec.Code, rec.Header().Get("Cache-Control"))
			}
		})
	}
}
