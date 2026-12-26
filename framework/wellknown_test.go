package framework

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// expectDefaultApp404 starts the default App and proves an opt-in route
// stays absent from it: GET route must answer 404. wantPrefix is the
// failure message up to the status code.
func expectDefaultApp404(t *testing.T, route, wantPrefix string) {
	t.Helper()
	app, cleanup := startApp(t, NewApp())
	defer cleanup()
	rec := httptest.NewRecorder()
	app.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, route, nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("%s got %d", wantPrefix, rec.Code)
	}
}

// ── API catalog (RFC 9727 linkset) ─────────────────────────────────

func TestAPICatalog_RouteMountedWithAPI(t *testing.T) {
	app, cleanup := startApp(t, openapiApp(t))
	defer cleanup()

	rec := httptest.NewRecorder()
	app.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/.well-known/api-catalog", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200 (api-catalog should mount when the app has entities)", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/linkset+json") {
		t.Errorf("Content-Type %q, want application/linkset+json", ct)
	}
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	linkset, ok := doc["linkset"].([]any)
	if !ok || len(linkset) == 0 {
		t.Fatalf("missing linkset: %v", doc)
	}
	first := linkset[0].(map[string]any)
	if _, ok := first["service-desc"]; !ok {
		t.Errorf("linkset entry missing service-desc: %v", first)
	}
}

func TestAPICatalog_NotMountedWithoutAPI(t *testing.T) {
	expectDefaultApp404(t, "/.well-known/api-catalog", "want 404 without entities,")
}

func TestAPICatalog_CustomEntriesWithoutEntities(t *testing.T) {
	app, cleanup := startApp(t, NewApp(
		WithConfig(AppConfig{BaseURL: "https://example.com"}),
		WithAPICatalog(
			APICatalogEntry{
				Anchor:      "/api/custom",
				ServiceDesc: "/api/openapi.json",
				ServiceDoc:  "/api",
				Status:      "/healthz",
				Service:     "/api/custom",
			},
			APICatalogEntry{
				Anchor:      "https://status.example.com/v1",
				ServiceDesc: "https://status.example.com/openapi.json",
			},
		),
	))
	defer cleanup()

	rec := httptest.NewRecorder()
	app.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/.well-known/api-catalog", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/linkset+json") {
		t.Errorf("Content-Type %q, want application/linkset+json", ct)
	}
	var doc struct {
		Linkset []map[string]any `json:"linkset"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if len(doc.Linkset) != 2 {
		t.Fatalf("expected 2 linkset entries, got %d: %v", len(doc.Linkset), doc.Linkset)
	}
	if got := doc.Linkset[0]["anchor"]; got != "https://example.com/api/custom" {
		t.Errorf("entry[0].anchor = %v", got)
	}
	if got := doc.Linkset[1]["anchor"]; got != "https://status.example.com/v1" {
		t.Errorf("entry[1].anchor = %v", got)
	}
}

func TestAPICatalog_RejectsInvalidURLs(t *testing.T) {
	for _, tc := range []struct {
		name  string
		entry APICatalogEntry
	}{
		{"empty anchor", APICatalogEntry{ServiceDesc: "/openapi.json"}},
		{"no link targets", APICatalogEntry{Anchor: "/api"}},
		{"javascript anchor", APICatalogEntry{Anchor: "javascript:alert(1)", ServiceDesc: "/openapi.json"}},
		{"protocol-relative desc", APICatalogEntry{Anchor: "/api", ServiceDesc: "//evil.example/spec"}},
		{"whitespace in status", APICatalogEntry{Anchor: "/api", Status: "/health\nz"}},
		{"empty host https", APICatalogEntry{Anchor: "https://", ServiceDesc: "/openapi.json"}},
		{"empty host http", APICatalogEntry{Anchor: "/api", ServiceDesc: "http://"}},
		{"malformed host bracket", APICatalogEntry{Anchor: "https://[", ServiceDesc: "/openapi.json"}},
		{"port without hostname", APICatalogEntry{Anchor: "https://:8080/api", ServiceDesc: "/openapi.json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Errorf("expected panic for %s", tc.name)
				}
			}()
			WithAPICatalog(tc.entry)
		})
	}
}

func fetchCatalogLinkset(t *testing.T, app *App) []map[string]any {
	t.Helper()
	started, cleanup := startApp(t, app)
	defer cleanup()
	rec := httptest.NewRecorder()
	started.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/.well-known/api-catalog", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", rec.Code)
	}
	var doc struct {
		Linkset []map[string]any `json:"linkset"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	return doc.Linkset
}

func TestAPICatalog_MixedCRUDKeepsDefaultAnchorFirst(t *testing.T) {
	app := openapiApp(t)
	WithConfig(AppConfig{BaseURL: "https://example.com"})(app)
	WithAPICatalog(APICatalogEntry{
		Anchor:      "/api/custom",
		ServiceDesc: "/api/openapi.json",
		DescType:    "application/openapi+json",
		ServiceDoc:  "/api/docs",
		DocType:     "text/markdown",
		Status:      "/healthz",
		StatusType:  "application/health+json",
		Service:     "/api/custom",
		ServiceType: "application/vnd.custom+json",
	})(app)

	linkset := fetchCatalogLinkset(t, app)
	if len(linkset) != 2 {
		t.Fatalf("expected 2 entries (default CRUD + custom), got %d: %v", len(linkset), linkset)
	}
	if linkset[0]["anchor"] != "https://example.com/" || linkset[1]["anchor"] != "https://example.com/api/custom" {
		t.Fatalf("unexpected anchors: %v, %v", linkset[0]["anchor"], linkset[1]["anchor"])
	}
	for rel, wantType := range map[string]string{
		"service-desc": "application/openapi+json",
		"service-doc":  "text/markdown",
		"status":       "application/health+json",
		"service":      "application/vnd.custom+json",
	} {
		links := linkset[1][rel].([]any)
		if got := links[0].(map[string]any)["type"]; got != wantType {
			t.Errorf("%s type = %v, want %q", rel, got, wantType)
		}
	}
}

func TestAPICatalog_CustomRootAnchorOverridesDefault(t *testing.T) {
	app := openapiApp(t)
	WithConfig(AppConfig{BaseURL: "https://example.com"})(app)
	WithAPICatalog(APICatalogEntry{
		Anchor:      "/",
		ServiceDesc: "/custom-openapi.json",
	})(app)

	linkset := fetchCatalogLinkset(t, app)
	if len(linkset) != 1 {
		t.Fatalf("expected 1 overridden root entry, got %d: %v", len(linkset), linkset)
	}
	links := linkset[0]["service-desc"].([]any)
	if got := links[0].(map[string]any)["href"]; got != "https://example.com/custom-openapi.json" {
		t.Errorf("service-desc href = %v, want https://example.com/custom-openapi.json", got)
	}
}

func TestAPICatalog_AcceptsCaseInsensitiveHTTPScheme(t *testing.T) {
	app := NewApp(
		WithConfig(AppConfig{BaseURL: "https://example.com"}),
		WithAPICatalog(APICatalogEntry{
			Anchor:      "/api",
			ServiceDesc: "HTTPS://api.example.com/openapi.json",
			ServiceDoc:  "HTTP://docs.example.com/api",
		}),
	)
	linkset := fetchCatalogLinkset(t, app)
	if len(linkset) != 1 {
		t.Fatalf("expected 1 entry, got %d: %v", len(linkset), linkset)
	}
	desc := linkset[0]["service-desc"].([]any)[0].(map[string]any)["href"]
	if desc != "HTTPS://api.example.com/openapi.json" {
		t.Errorf("service-desc href = %v", desc)
	}
}

// ── MCP server card ────────────────────────────────────────────────

func TestMCPServerCard_RouteMountedWithMCP(t *testing.T) {
	app, cleanup := startApp(t, NewApp(WithMCP()))
	defer cleanup()

	// Scanner-probed path AND spec-reserved path both serve the SEP-2127 card.
	for _, path := range []string{"/.well-known/mcp/server-card.json", "/mcp/server-card"} {
		rec := httptest.NewRecorder()
		app.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d, want 200", path, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/mcp-server-card+json") {
			t.Errorf("%s: Content-Type %q, want application/mcp-server-card+json", path, ct)
		}
		var doc map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatalf("%s: invalid JSON: %v", path, err)
		}
		if doc["$schema"] == nil || doc["name"] == nil || doc["version"] == nil || doc["description"] == nil {
			t.Errorf("%s: card missing required SEP-2127 fields: %v", path, doc)
		}
		// name is reverse-DNS (io.gofastr/<app>); remotes advertise /mcp.
		if name, _ := doc["name"].(string); !strings.Contains(name, "/") {
			t.Errorf("%s: name %q not reverse-DNS", path, name)
		}
		remotes, _ := doc["remotes"].([]any)
		if len(remotes) == 0 {
			t.Errorf("%s: missing remotes", path)
		}
	}
	// Catalog points at the spec-reserved card URL.
	rec := httptest.NewRecorder()
	app.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/.well-known/mcp/catalog.json", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("catalog status %d", rec.Code)
	}
	var cat map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &cat); err != nil {
		t.Fatalf("catalog invalid JSON: %v", err)
	}
	if cat["specVersion"] == nil {
		t.Errorf("catalog missing specVersion: %v", cat)
	}
}

func TestMCPServerCard_NotMountedWithoutMCP(t *testing.T) {
	expectDefaultApp404(t, "/.well-known/mcp/server-card.json", "want 404 without WithMCP,")
}

// ── Agent skills index ─────────────────────────────────────────────

func TestAgentSkillsIndex_EmptyByDefault(t *testing.T) {
	app, cleanup := startApp(t, NewApp())
	defer cleanup()

	rec := httptest.NewRecorder()
	app.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/.well-known/agent-skills/index.json", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200 (empty index still satisfies discovery)", rec.Code)
	}
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if doc["$schema"] == nil {
		t.Error("missing $schema")
	}
	skills, ok := doc["skills"].([]any)
	if !ok {
		t.Fatalf("skills is %T, want []", doc["skills"])
	}
	if len(skills) != 0 {
		t.Errorf("expected empty skills by default, got %v", skills)
	}
}

func TestAgentSkillsIndex_WithSkills(t *testing.T) {
	app, cleanup := startApp(t, NewApp(WithAgentSkills([]AgentSkillEntry{{
		Name: "code-review", Description: "Review code.", URL: "/.well-known/agent-skills/code-review/SKILL.md", Digest: "sha256:abc",
	}})))
	defer cleanup()

	rec := httptest.NewRecorder()
	app.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/.well-known/agent-skills/index.json", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	var doc map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &doc)
	skills, _ := doc["skills"].([]any)
	if len(skills) != 1 {
		t.Fatalf("expected 1 skill, got %v", skills)
	}
	entry := skills[0].(map[string]any)
	if entry["type"] != "skill-md" {
		t.Errorf("type defaulted to %v, want skill-md", entry["type"])
	}
}

// ── OAuth Authorization Server (RFC 8414) ──────────────────────────

func TestOAuthAuthorizationServer(t *testing.T) {
	app, cleanup := startApp(t, NewApp(WithOAuthAuthorizationServer(OAuthAuthorizationServerConfig{
		Issuer:                      "https://auth.example",
		AuthorizationEndpoint:       "https://auth.example/authorize",
		TokenEndpoint:               "https://auth.example/token",
		DeviceAuthorizationEndpoint: "https://auth.example/device", CodeChallengeMethodsSupported: []string{"S256"},
		ScopesSupported: []string{"openid", "read"},
	})))
	defer cleanup()

	rec := httptest.NewRecorder()
	app.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/.well-known/oauth-authorization-server", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if doc["issuer"] != "https://auth.example" {
		t.Errorf("issuer = %v", doc["issuer"])
	}
	if got, ok := doc["code_challenge_methods_supported"].([]any); !ok || len(got) != 1 || got[0] != "S256" || doc["device_authorization_endpoint"] != "https://auth.example/device" {
		t.Fatalf("agent metadata: %v", doc)
	}
	if doc["token_endpoint"] != "https://auth.example/token" {
		t.Errorf("token_endpoint = %v", doc["token_endpoint"])
	}
}

func TestOAuthAuthorizationServer_NotMountedByDefault(t *testing.T) {
	expectDefaultApp404(t, "/.well-known/oauth-authorization-server", "want 404 by default,")
}

func TestAgentSkillsOptionOwnsEntries(t *testing.T) {
	skills := []AgentSkillEntry{{Name: "initial"}}
	app := NewApp(WithAgentSkills(skills))
	skills[0].Name = "later"
	rec := httptest.NewRecorder()
	app.handleAgentSkillsIndex(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	var doc struct{ Skills []AgentSkillEntry }
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Skills) != 1 || doc.Skills[0].Name != "initial" {
		t.Fatalf("agent skills = %#v, want registered entry", doc.Skills)
	}
}

func TestOAuthAuthorizationServerOptionOwnsCapabilities(t *testing.T) {
	scopes := []string{"profile"}
	app := NewApp(WithOAuthAuthorizationServer(OAuthAuthorizationServerConfig{
		Issuer: "https://issuer.example", ScopesSupported: scopes,
	}))
	scopes[0] = "changed"
	if got := app.oauthAuthServer.ScopesSupported[0]; got != "profile" {
		t.Fatalf("configured scope = %q after caller changed its slice", got)
	}
}

func TestOAuthAuthorizationServerDeviceOnly(t *testing.T) {
	app, cleanup := startApp(t, NewApp(WithOAuthAuthorizationServer(OAuthAuthorizationServerConfig{
		Issuer: "https://auth.example", DeviceAuthorizationEndpoint: "https://auth.example/device",
		ResponseTypesSupported: []string{},
	})))
	defer cleanup()
	rec := httptest.NewRecorder()
	app.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/.well-known/oauth-authorization-server", nil))
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil || string(doc["response_types_supported"]) != "[]" {
		t.Fatalf("device-only metadata: %s", rec.Body.String())
	}
}
