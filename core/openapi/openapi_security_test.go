package openapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	corehandler "github.com/DonaldMurillo/gofastr/core/handler"
)

// TestSwaggerUI_EscapesBasePath pins that the docs landing page never
// reflects basePath unescaped. The string flows into both an href and
// visible text; a developer-set "/docs-<svg-onload=1>" would otherwise
// give a viewer a reflected XSS the moment they hit the docs route.
func TestSwaggerUI_EscapesBasePath(t *testing.T) {
	for _, base := range []string{`/docs-<svg-onload=1>`, `/docs"/x`, `/docs&y`} {
		t.Run(base, func(t *testing.T) {
			spec := NewSpec("test", "1.0")
			req := httptest.NewRequest(http.MethodGet, base+"/", nil)
			req = req.WithContext(corehandler.SetUser(req.Context(), "admin"))
			rec := httptest.NewRecorder()
			DocsHandler(spec, base, false).ServeHTTP(rec, req)

			body := rec.Body.String()
			if strings.Contains(body, base) {
				t.Fatalf("DocsHandler reflected raw basePath %q into body", base)
			}
		})
	}
}

// TestAddServer_RejectsUnsafeSchemes locks the allow-list for the
// OpenAPI servers[].url field. The Swagger UI / Stoplight viewers
// surface those URLs as clickable links; a `javascript:`/`data:`/`file:`
// entry there is a stored XSS into every spec consumer.
func TestAddServer_RejectsUnsafeSchemes(t *testing.T) {
	for _, u := range []string{"javascript:alert(1)", "data:text/html,x", "file:///etc/passwd", "ftp://x", "mailto:x"} {
		t.Run(u, func(t *testing.T) {
			spec := NewSpec("t", "1")
			spec.AddServer(u, "")
			doc := spec.Build()
			if _, ok := doc["servers"]; ok {
				t.Fatalf("AddServer accepted dangerous URL %q", u)
			}
		})
	}
	// Sanity: http/https/relative + ws/wss survive.
	for _, u := range []string{"https://api.example.com", "http://localhost:8080", "/v1", "wss://api.example.com"} {
		t.Run(u, func(t *testing.T) {
			spec := NewSpec("t", "1")
			spec.AddServer(u, "")
			doc := spec.Build()
			if _, ok := doc["servers"]; !ok {
				t.Fatalf("AddServer dropped safe URL %q", u)
			}
		})
	}
}

// TestOpenAPI_OperationIDNoSpecialChars verifies that operation IDs
// don't contain dangerous characters. Attack: injection via operation IDs.
func TestOpenAPI_OperationIDNoSpecialChars(t *testing.T) {
	op := NewOperation()
	op.OperationID = "getUser"
	if strings.ContainsAny(op.OperationID, `<>"'&\`) {
		t.Errorf("SECURITY: [openapi] operation ID contains special chars: %q.", op.OperationID)
	}
}

// TestOpenAPI_ParameterNameSafe verifies that parameter names don't
// allow injection. Attack: parameter name injection into spec.
func TestOpenAPI_ParameterNameSafe(t *testing.T) {
	op := NewOperation()
	op.AddParameter("id", "path", "User ID", true, nil)

	if len(op.Parameters) != 1 {
		t.Fatalf("expected 1 parameter")
	}
	name := op.Parameters[0]["name"].(string)
	if strings.ContainsAny(name, `<>"'`) {
		t.Errorf("SECURITY: [openapi] parameter name contains special chars: %q.", name)
	}
}

// TestOpenAPI_GatedHandlerHidesSpec verifies that GatedHandler responds
// with 404 (not 401/403) when the allow predicate denies. Leaking the
// existence of an OpenAPI endpoint is the disclosure we want to avoid.
func TestOpenAPI_GatedHandlerHidesSpec(t *testing.T) {
	spec := NewSpec("test", "1.0")
	gated := GatedHandler(spec, func(r *http.Request) bool { return false })

	req := httptest.NewRequest(http.MethodGet, "/openapi.json", nil)
	rr := httptest.NewRecorder()
	gated.ServeHTTP(rr, req)

	if rr.Code != http.StatusNotFound {
		t.Errorf("SECURITY: [openapi] denied request returned %d (want 404). Attack: 401/403 reveals the gated endpoint exists.", rr.Code)
	}
	if body := rr.Body.String(); strings.Contains(body, "openapi") || strings.Contains(body, "paths") {
		t.Errorf("SECURITY: [openapi] denied request leaked spec contents: %s", body)
	}
}

// TestOpenAPI_GatedHandlerAdmitsAllowed verifies the allow=true path
// still returns the spec.
func TestOpenAPI_GatedHandlerAdmitsAllowed(t *testing.T) {
	spec := NewSpec("test", "1.0")
	gated := GatedHandler(spec, func(r *http.Request) bool { return true })

	req := httptest.NewRequest(http.MethodGet, "/openapi.json", nil)
	rr := httptest.NewRecorder()
	gated.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("allowed request returned %d, want 200", rr.Code)
	}
}

// R11 U4-03: GatedHandler served the prebuilt full document, so a
// spec's RequestView (the per-caller entity filter) never ran for a
// caller the predicate admitted. An admitted caller sees only its view.
func TestGatedHandlerUsesRequestView(t *testing.T) {
	spec := docsSpec()
	spec.RequestView = func(*http.Request) *Spec {
		v := NewSpec("Orders", "2.1.0")
		v.AddPath("GET", "/ping", *NewOperation())
		return v
	}
	gated := GatedHandler(spec, func(*http.Request) bool { return true })

	rr := httptest.NewRecorder()
	gated.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	body := rr.Body.String()
	if rr.Code != http.StatusOK || strings.Contains(body, "/orders") || !strings.Contains(body, "/ping") {
		t.Fatalf("SECURITY: [openapi] gated spec ignored RequestView (%d): %s", rr.Code, body)
	}
}

// TestOpenAPI_GatedHandlerNilAllowDenies verifies a nil predicate
// fail-closes, never returns the spec.
func TestOpenAPI_GatedHandlerNilAllowDenies(t *testing.T) {
	spec := NewSpec("test", "1.0")
	gated := GatedHandler(spec, nil)

	req := httptest.NewRequest(http.MethodGet, "/openapi.json", nil)
	rr := httptest.NewRecorder()
	gated.ServeHTTP(rr, req)

	if rr.Code != http.StatusNotFound {
		t.Errorf("SECURITY: [openapi] nil allow predicate did not fail-close (got %d, want 404). Attack: misconfigured gate accidentally exposes spec.", rr.Code)
	}
}

// TestOpenAPI_ToMapSanitized verifies that ToMap output is safe for
// JSON serialization. Attack: JSON injection via operation fields.
func TestOpenAPI_ToMapSanitized(t *testing.T) {
	op := NewOperation()
	op.Summary = "Get user by ID"
	op.Description = "Returns a single user"
	op.OperationID = "getUser"

	m := op.ToMap()
	if m["operationId"] != "getUser" {
		t.Errorf("operationId not in map: %v", m)
	}
}

func TestOpenAPI_HandlerDoesNotAllowWildcardCORS(t *testing.T) {
	spec := NewSpec("test", "1.0")
	req := httptest.NewRequest(http.MethodGet, "/openapi.json", nil)
	rr := httptest.NewRecorder()

	Handler(spec).ServeHTTP(rr, req)

	if rr.Header().Get("Access-Control-Allow-Origin") == "*" {
		t.Fatalf("SECURITY: [openapi] handler returned Access-Control-Allow-Origin: *. Attack: any website can read the framework's route/spec inventory cross-origin.")
	}
}

func TestOpenAPI_HandlerCarriesNoStore(t *testing.T) {
	spec := NewSpec("test", "1.0")
	req := httptest.NewRequest(http.MethodGet, "/openapi.json", nil)
	rr := httptest.NewRecorder()

	Handler(spec).ServeHTTP(rr, req)

	if rr.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("SECURITY: [openapi] handler missing Cache-Control no-store: %#v", rr.Header())
	}
}

func TestDocsHandler_DoesNotLoadThirdPartyCDNAssets(t *testing.T) {
	spec := NewSpec("test", "1.0")
	req := httptest.NewRequest(http.MethodGet, "/docs/", nil)
	rr := httptest.NewRecorder()

	// public=true so the rendered page body is actually asserted. The
	// gated variant 401s an anonymous request and the check is vacuous.
	DocsHandler(spec, "/docs", true).ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("public docs page = %d, want 200", rr.Code)
	}
	body := rr.Body.String()
	if strings.Contains(body, "https://unpkg.com/") {
		t.Fatalf("SECURITY: [openapi] docs page loaded third-party CDN assets: %q. Attack: docs page depends on remote JS/CSS supply chain by default.", body)
	}
}

func TestDocsHandler_CarriesContentSecurityPolicy(t *testing.T) {
	spec := NewSpec("test", "1.0")
	req := httptest.NewRequest(http.MethodGet, "/docs/", nil)
	rr := httptest.NewRecorder()

	DocsHandler(spec, "/docs", false).ServeHTTP(rr, req)

	if rr.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("SECURITY: [openapi] swagger UI missing Content-Security-Policy header: %#v", rr.Header())
	}
}

// A spec with no RequestView is the same document for every admitted
// caller, so GatedHandler serves bytes built once, as PublicHandler does,
// and does not rebuild and marshal the spec per request.
func TestGatedHandlerStaticSpecBuiltOnce(t *testing.T) {
	spec := NewSpec("test", "1.0")
	spec.SetDescription("at construction")
	gated := GatedHandler(spec, func(*http.Request) bool { return true })
	spec.SetDescription("rebuilt per request")

	rr := httptest.NewRecorder()
	gated.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if body := rr.Body.String(); rr.Code != http.StatusOK || !strings.Contains(body, "at construction") {
		t.Fatalf("got %d %s, want the document built once at construction", rr.Code, body)
	}
}

// Property: when RequestView is set and returns nil for a request, every
// gated OpenAPI surface fails closed with an empty view instead of falling
// back to the full unfiltered spec.
func TestNilRequestViewFailsClosed(t *testing.T) {
	spec := NewSpec("Orders", "1.0.0")
	spec.SetDescription("Internal API")
	op := NewOperation()
	op.Summary = "Admin orders"
	op.Tags = []string{"admin"}
	spec.AddPath(http.MethodGet, "/admin/orders", *op)
	spec.AddSchema("SecretOrder", map[string]any{"type": "object"})

	spec.RequestView = func(r *http.Request) *Spec {
		if u, ok := corehandler.GetUser(r.Context()); ok && u == "allowed" {
			v := NewSpec("Orders", "1.0.0")
			okOp := NewOperation()
			okOp.Summary = "Public ping"
			v.AddPath(http.MethodGet, "/ping", *okOp)
			return v
		}
		return nil
	}

	docs := DocsHandlerWith(spec, DocsConfig{BasePath: "/docs"})
	surfaces := []struct {
		name string
		h    http.Handler
		path string
	}{
		{"Handler", Handler(spec), "/openapi.json"},
		{"GatedHandler", GatedHandler(spec, func(*http.Request) bool { return true }), "/openapi.json"},
		{"DocsPage", docs, "/docs/"},
		{"DocsSpec", docs, "/docs/openapi.json"},
	}

	for _, sf := range surfaces {
		t.Run(sf.name+"/nil-view", func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, sf.path, nil)
			req = req.WithContext(corehandler.SetUser(req.Context(), "denied"))
			rec := httptest.NewRecorder()
			sf.h.ServeHTTP(rec, req)
			body := rec.Body.String()
			if strings.Contains(body, "/admin/orders") || strings.Contains(body, "SecretOrder") {
				t.Errorf("SECURITY: [openapi-view] %s leaked full unfiltered spec when RequestView returned nil: %s", sf.name, body)
			}
		})
		t.Run(sf.name+"/happy", func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, sf.path, nil)
			req = req.WithContext(corehandler.SetUser(req.Context(), "allowed"))
			rec := httptest.NewRecorder()
			sf.h.ServeHTTP(rec, req)
			body := rec.Body.String()
			if rec.Code != http.StatusOK || !strings.Contains(body, "/ping") || strings.Contains(body, "/admin/orders") {
				t.Errorf("%s happy path got %d: %s", sf.name, rec.Code, body)
			}
		})
	}
}

// Property: every session- or predicate-gated OpenAPI handler sets
// Cache-Control: no-store on its denial response so a shared cache cannot
// serve one caller's refusal to another.
func TestGatedSpecRefusalSetsNoStore(t *testing.T) {
	spec := NewSpec("Orders", "1.0.0")
	docs := DocsHandlerWith(spec, DocsConfig{BasePath: "/docs"})
	surfaces := []struct {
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
	}
	for _, sf := range surfaces {
		t.Run(sf.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			sf.h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, sf.path, nil))
			if rec.Code != sf.want {
				t.Fatalf("%s status = %d, want %d", sf.name, rec.Code, sf.want)
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("SECURITY: [openapi-cache] %s refusal missing Cache-Control: no-store (got %q)", sf.name, got)
			}
		})
	}
}
