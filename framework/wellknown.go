package framework

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
)

func (a *App) resolveWellKnownBase(r *http.Request) string {
	if base := strings.TrimRight(a.Config.BaseURL, "/"); base != "" {
		return base
	}
	scheme, _ := clientip.Scheme(r, a.trustedProxies)
	return strings.TrimRight(scheme+"://"+r.Host, "/")
}

func (a *App) wellKnownVaries() bool {
	return strings.TrimRight(a.Config.BaseURL, "/") == ""
}

func (a *App) varyWellKnown(w http.ResponseWriter) {
	if !a.wellKnownVaries() {
		return
	}
	w.Header().Add("Vary", "Host")
	w.Header().Add("Vary", "X-Forwarded-Proto")
}

func (a *App) writeWellKnownJSON(w http.ResponseWriter, r *http.Request, doc any) {
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		slog.Warn("well-known: encode document", "error", err)
		i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return
	}
	a.varyWellKnown(w)
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
	}
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Write(b)
	w.Write([]byte("\n"))
}

// APICatalogEntry is one RFC 9727 linkset anchor served at /.well-known/api-catalog.
// Root-relative paths (e.g. "/api", "/api/openapi.json") resolve against the app's
// canonical BaseURL (or request origin); absolute http/https URLs are kept as-is.
type APICatalogEntry struct {
	Anchor      string // required: API anchor path or URL (e.g. "/api" or "/api/v1")
	ServiceDesc string // optional: rel="service-desc" OpenAPI spec path or URL
	ServiceDoc  string // optional: rel="service-doc" human docs path or URL
	Status      string // optional: rel="status" health/status path or URL
	Service     string // optional: rel="service" endpoint path or URL
	DescType    string // media type for service-desc (defaults to "application/vnd.oai.openapi+json;version=3.0")
	DocType     string // media type for service-doc (defaults to "text/html")
	StatusType  string // media type for status (defaults to "application/json")
	ServiceType string // media type for service (defaults to "application/json")
}

// WithAPICatalog mounts /.well-known/api-catalog (RFC 9727) with custom API
// anchors, even when the app registers no CRUD entities. When CRUD entities
// are also registered, their default anchor is included first unless a custom
// entry already declares the same anchor. Panics if an entry has an empty
// Anchor or an unsafe URL (anything other than root-relative /... or http(s)://).
func WithAPICatalog(entries ...APICatalogEntry) AppOption {
	cloned := slices.Clone(entries)
	for _, e := range cloned {
		if strings.TrimSpace(e.Anchor) == "" {
			panic("framework.WithAPICatalog: Anchor is required")
		}
		if e.ServiceDesc == "" && e.ServiceDoc == "" && e.Status == "" && e.Service == "" {
			panic("framework.WithAPICatalog: at least one link target (ServiceDesc, ServiceDoc, Status, or Service) is required")
		}
		validateCatalogURL("Anchor", e.Anchor)
		validateCatalogURL("ServiceDesc", e.ServiceDesc)
		validateCatalogURL("ServiceDoc", e.ServiceDoc)
		validateCatalogURL("Status", e.Status)
		validateCatalogURL("Service", e.Service)
	}
	return func(a *App) {
		a.apiCatalog = append(a.apiCatalog, cloned...)
	}
}

func validateCatalogURL(field, raw string) {
	if raw == "" {
		return
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] <= ' ' || raw[i] == 0x7f {
			panic("framework.WithAPICatalog: " + field + " contains whitespace or control bytes")
		}
	}
	if strings.HasPrefix(raw, "https://") || strings.HasPrefix(raw, "http://") {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" || u.Hostname() == "" {
			panic("framework.WithAPICatalog: " + field + " must be a valid http(s) URL with a non-empty host")
		}
		return
	}
	if strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//") {
		return
	}
	panic("framework.WithAPICatalog: " + field + " must be a root-relative path or http(s) URL")
}

func resolveCatalogURL(base, raw string) string {
	if strings.HasPrefix(raw, "/") {
		return base + raw
	}
	return raw
}

func catalogLink(href, mediaType, fallbackType string) []map[string]any {
	if mediaType == "" {
		mediaType = fallbackType
	}
	return []map[string]any{{
		"href": href,
		"type": mediaType,
	}}
}

func buildCatalogEntry(base string, e APICatalogEntry) map[string]any {
	item := map[string]any{
		"anchor": resolveCatalogURL(base, e.Anchor),
	}
	if e.ServiceDesc != "" {
		item["service-desc"] = catalogLink(resolveCatalogURL(base, e.ServiceDesc), e.DescType, "application/vnd.oai.openapi+json;version=3.0")
	}
	if e.ServiceDoc != "" {
		item["service-doc"] = catalogLink(resolveCatalogURL(base, e.ServiceDoc), e.DocType, "text/html")
	}
	if e.Status != "" {
		item["status"] = catalogLink(resolveCatalogURL(base, e.Status), e.StatusType, "application/json")
	}
	if e.Service != "" {
		item["service"] = catalogLink(resolveCatalogURL(base, e.Service), e.ServiceType, "application/json")
	}
	return item
}

func (a *App) handleAPICatalog(w http.ResponseWriter, r *http.Request) {
	base := a.resolveWellKnownBase(r)
	var linkset []map[string]any
	defaultAnchor := base + "/"
	customOverridesDefault := false
	for _, e := range a.apiCatalog {
		if resolveCatalogURL(base, e.Anchor) == defaultAnchor {
			customOverridesDefault = true
			break
		}
	}
	if len(a.Registry.All()) > 0 && !customOverridesDefault {
		prefix := a.apiPrefix() // "" or "/api"
		linkset = append(linkset, map[string]any{
			"anchor":       defaultAnchor,
			"service-desc": catalogLink(base+"/openapi.json", "", "application/vnd.oai.openapi+json;version=3.0"),
			"service-doc":  catalogLink(base+"/api/docs/", "", "text/html"),
			"service":      catalogLink(base+prefix+"/", "", "application/json"),
		})
	}
	for _, e := range a.apiCatalog {
		linkset = append(linkset, buildCatalogEntry(base, e))
	}
	w.Header().Set("Content-Type", "application/linkset+json")
	a.writeWellKnownJSON(w, r, map[string]any{
		"linkset": linkset,
	})
}

func (a *App) handleMCPServerCard(w http.ResponseWriter, r *http.Request) {
	a.varyWellKnown(w)
	b, err := json.MarshalIndent(a.buildMCPServerCard(r), "", "  ")
	if err != nil {
		slog.Warn("well-known: encode MCP server card", "error", err)
		i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return
	}
	w.Header().Set("Content-Type", "application/mcp-server-card+json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Write(b)
	w.Write([]byte("\n"))
}

func (a *App) handleMCPCatalog(w http.ResponseWriter, r *http.Request) {
	base := a.resolveWellKnownBase(r)
	a.writeWellKnownJSON(w, r, map[string]any{
		"specVersion": "draft",
		"entries": []map[string]any{{
			"identifier":  "urn:air:" + a.mcpCardName(),
			"displayName": a.mcpDisplayName(),
			"mediaType":   "application/mcp-server-card+json",
			"url":         base + "/mcp/server-card",
		}},
	})
}

func (a *App) buildMCPServerCard(r *http.Request) map[string]any {
	base := a.resolveWellKnownBase(r)
	_, version := a.MCP.ServerInfo()
	return map[string]any{
		"$schema":     "https://static.modelcontextprotocol.io/schemas/v1/server-card.schema.json",
		"name":        a.mcpCardName(),
		"version":     version,
		"description": a.mcpCardDescription(),
		"remotes": []map[string]any{{
			"type": "streamable-http",
			"url":  base + "/mcp",
		}},
	}
}

func (a *App) mcpCardName() string {
	app := strings.ToLower(a.Config.Name)
	if app == "" {
		app = "app"
	}
	var b strings.Builder
	for _, c := range app {
		switch {
		case (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-':
			b.WriteRune(c)
		case c == ' ' || c == '_' || c == '.':
			b.WriteRune('-')
		}
	}
	s := b.String()
	if s == "" {
		s = "app"
	}
	return "io.gofastr/" + s
}

func (a *App) mcpDisplayName() string {
	if a.Config.Name != "" {
		return a.Config.Name
	}
	return "GoFastr MCP"
}

func (a *App) mcpCardDescription() string {
	if a.Config.Name != "" {
		return a.Config.Name + " MCP server"
	}
	return "GoFastr MCP server"
}

// AgentSkillEntry is one skill in /.well-known/agent-skills/index.json.
type AgentSkillEntry struct {
	Name        string `json:"name"`
	Type        string `json:"type"` // "skill-md" (default) or "archive"
	Description string `json:"description"`
	URL         string `json:"url"`
	Digest      string `json:"digest"` // "sha256:<hex>" of the artifact at URL
}

// WithAgentSkills serves /.well-known/agent-skills/index.json listing the
// host's published Agent Skills; an empty list is a valid index.
func WithAgentSkills(skills []AgentSkillEntry) AppOption {
	skills = slices.Clone(skills)
	return func(a *App) { a.agentSkills = skills }
}

func (a *App) handleAgentSkillsIndex(w http.ResponseWriter, r *http.Request) {
	skills := make([]AgentSkillEntry, len(a.agentSkills))
	copy(skills, a.agentSkills)
	for i := range skills {
		if skills[i].Type == "" {
			skills[i].Type = "skill-md"
		}
	}
	a.writeWellKnownJSON(w, r, map[string]any{
		"$schema": "https://schemas.agentskills.io/discovery/0.2.0/schema.json",
		"skills":  skills,
	})
}

// OAuthAuthorizationServerConfig configures
// /.well-known/oauth-authorization-server (RFC 8414).
type OAuthAuthorizationServerConfig struct {
	Issuer                            string // REQUIRED: issuer identifier URL
	AuthorizationEndpoint             string
	TokenEndpoint                     string
	IntrospectionEndpoint             string
	UserinfoEndpoint                  string
	JwksURI                           string
	ScopesSupported                   []string
	ResponseTypesSupported            []string
	GrantTypesSupported               []string
	TokenEndpointAuthMethodsSupported []string
}

// WithOAuthAuthorizationServer serves /.well-known/oauth-authorization-server
// (RFC 8414), for an app that is an OAuth2 or OpenID issuer.
func WithOAuthAuthorizationServer(cfg OAuthAuthorizationServerConfig) AppOption {
	cfg.ScopesSupported = slices.Clone(cfg.ScopesSupported)
	cfg.ResponseTypesSupported = slices.Clone(cfg.ResponseTypesSupported)
	cfg.GrantTypesSupported = slices.Clone(cfg.GrantTypesSupported)
	cfg.TokenEndpointAuthMethodsSupported = slices.Clone(cfg.TokenEndpointAuthMethodsSupported)
	return func(a *App) { a.oauthAuthServer = &cfg }
}

func (a *App) handleOAuthAuthorizationServer(w http.ResponseWriter, r *http.Request) {
	cfg := a.oauthAuthServer
	if cfg == nil {
		http.NotFound(w, nil)
		return
	}
	doc := map[string]any{"issuer": cfg.Issuer}
	set := func(k string, v string) {
		if v != "" {
			doc[k] = v
		}
	}
	set("authorization_endpoint", cfg.AuthorizationEndpoint)
	set("token_endpoint", cfg.TokenEndpoint)
	set("introspection_endpoint", cfg.IntrospectionEndpoint)
	set("userinfo_endpoint", cfg.UserinfoEndpoint)
	set("jwks_uri", cfg.JwksURI)
	if len(cfg.ScopesSupported) > 0 {
		doc["scopes_supported"] = cfg.ScopesSupported
	}
	if len(cfg.ResponseTypesSupported) > 0 {
		doc["response_types_supported"] = cfg.ResponseTypesSupported
	}
	if len(cfg.GrantTypesSupported) > 0 {
		doc["grant_types_supported"] = cfg.GrantTypesSupported
	}
	if len(cfg.TokenEndpointAuthMethodsSupported) > 0 {
		doc["token_endpoint_auth_methods_supported"] = cfg.TokenEndpointAuthMethodsSupported
	}
	if ab := a.agentAuthBlock(r); ab != nil {
		doc["agent_auth"] = ab
	}
	a.writeWellKnownJSON(w, r, doc)
}

const maxOpenAIAppsChallengeBytes = 1024

// WithOpenAIAppsChallenge serves token as text/plain at /.well-known/openai-apps-challenge, the domain check of
// OpenAI's app submission. Surrounding whitespace is trimmed, an empty token mounts nothing, and a token holding
// anything but printable ASCII, or longer than 1024 bytes, panics.
func WithOpenAIAppsChallenge(token string) AppOption {
	token = strings.TrimSpace(token)
	if len(token) > maxOpenAIAppsChallengeBytes {
		panic("framework.WithOpenAIAppsChallenge: token is longer than 1024 bytes")
	}
	for i := 0; i < len(token); i++ {
		if token[i] <= ' ' || token[i] > '~' {
			panic("framework.WithOpenAIAppsChallenge: token holds a space, control byte or non-ASCII byte")
		}
	}
	return func(a *App) { a.openAIAppsChallenge = token }
}

func (a *App) handleOpenAIAppsChallenge(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write([]byte(a.openAIAppsChallenge))
}
