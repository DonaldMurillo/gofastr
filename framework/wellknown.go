package framework

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
)

type wellKnownExportBaseKey struct{}

func withWellKnownExportBase(ctx context.Context, base string) context.Context {
	return context.WithValue(ctx, wellKnownExportBaseKey{}, base)
}

func (a *App) resolveWellKnownBase(r *http.Request) string {
	if r != nil {
		if base, ok := r.Context().Value(wellKnownExportBaseKey{}).(string); ok && base != "" {
			return base
		}
	}
	if base := strings.TrimRight(a.Config.BaseURL, "/"); base != "" {
		return base
	}
	scheme, _ := clientip.Scheme(r, a.trustedProxies)
	return strings.TrimRight(scheme+"://"+r.Host, "/")
}

func (a *App) wellKnownVaries() bool { return strings.TrimRight(a.Config.BaseURL, "/") == "" }

func (a *App) varyWellKnown(w http.ResponseWriter) {
	if a.wellKnownVaries() {
		w.Header().Add("Vary", "Host")
		w.Header().Add("Vary", "X-Forwarded-Proto")
	}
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
type APICatalogEntry struct {
	Anchor      string
	ServiceDesc string
	ServiceDoc  string
	Status      string
	Service     string
	DescType    string
	DocType     string
	StatusType  string
	ServiceType string
}

// WithAPICatalog mounts /.well-known/api-catalog (RFC 9727) with custom API anchors.
func WithAPICatalog(entries ...APICatalogEntry) AppOption {
	cloned := slices.Clone(entries)
	for _, e := range cloned {
		if strings.TrimSpace(e.Anchor) == "" {
			panic("framework.WithAPICatalog: Anchor is required")
		}
		if e.ServiceDesc == "" && e.ServiceDoc == "" && e.Status == "" && e.Service == "" {
			panic("framework.WithAPICatalog: at least one link target (ServiceDesc, ServiceDoc, Status, or Service) is required")
		}
		for _, f := range [][2]string{
			{"Anchor", e.Anchor}, {"ServiceDesc", e.ServiceDesc}, {"ServiceDoc", e.ServiceDoc},
			{"Status", e.Status}, {"Service", e.Service},
		} {
			validateCatalogURL(f[0], f[1])
		}
	}
	return func(a *App) { a.apiCatalog = append(a.apiCatalog, cloned...) }
}

func validateCatalogURL(field, raw string) {
	validateWellKnownURL("framework.WithAPICatalog", field, raw)
}

func validateWellKnownURL(optName, field, raw string) {
	if raw == "" {
		return
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] <= ' ' || raw[i] == 0x7f {
			panic(optName + ": " + field + " contains whitespace or control bytes")
		}
	}
	if strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//") {
		return
	}
	u, err := url.Parse(raw)
	if err == nil && (strings.EqualFold(u.Scheme, "https") || strings.EqualFold(u.Scheme, "http")) {
		if u.Host == "" || u.Hostname() == "" {
			panic(optName + ": " + field + " must be a valid http(s) URL with a non-empty host")
		}
		return
	}
	panic(optName + ": " + field + " must be a root-relative path or http(s) URL")
}

func validateWellKnownRoutePath(optName, field, raw string) {
	if raw == "" {
		return
	}
	if !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") {
		panic(optName + ": " + field + " must be a root-relative path starting with '/'")
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c <= ' ' || c == 0x7f || strings.ContainsRune("?#{}<>;,\"", rune(c)) {
			panic(optName + ": " + field + " contains disallowed characters")
		}
	}
}

func resolveCatalogURL(base, raw string) string {
	if strings.HasPrefix(raw, "/") {
		return base + raw
	}
	return raw
}

func catalogLink(href, mediaType, fallbackType string) []map[string]any {
	return []map[string]any{{"href": href, "type": cmp.Or(mediaType, fallbackType)}}
}

func buildCatalogEntry(base string, e APICatalogEntry) map[string]any {
	item := map[string]any{"anchor": resolveCatalogURL(base, e.Anchor)}
	for _, spec := range []struct{ key, val, mt, fallback string }{
		{"service-desc", e.ServiceDesc, e.DescType, "application/vnd.oai.openapi+json;version=3.0"},
		{"service-doc", e.ServiceDoc, e.DocType, "text/html"},
		{"status", e.Status, e.StatusType, "application/json"},
		{"service", e.Service, e.ServiceType, "application/json"},
	} {
		if spec.val != "" {
			item[spec.key] = catalogLink(resolveCatalogURL(base, spec.val), spec.mt, spec.fallback)
		}
	}
	return item
}

func (a *App) handleAPICatalog(w http.ResponseWriter, r *http.Request) {
	base := a.resolveWellKnownBase(r)
	var linkset []map[string]any
	defaultAnchor := base + "/"
	customOverridesDefault := slices.ContainsFunc(a.apiCatalog, func(e APICatalogEntry) bool {
		return resolveCatalogURL(base, e.Anchor) == defaultAnchor
	})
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
	a.writeWellKnownJSON(w, r, map[string]any{"linkset": linkset})
}

func (a *App) handleMCPServerCard(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/mcp-server-card+json; charset=utf-8")
	a.writeWellKnownJSON(w, r, a.buildMCPServerCard(r))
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
		"remotes":     []map[string]any{{"type": "streamable-http", "url": base + "/mcp"}},
	}
}

func (a *App) mcpCardName() string {
	app := cmp.Or(strings.ToLower(a.Config.Name), "app")
	var b strings.Builder
	for _, c := range app {
		switch {
		case (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-':
			b.WriteRune(c)
		case c == ' ' || c == '_' || c == '.':
			b.WriteRune('-')
		}
	}
	return "io.gofastr/" + cmp.Or(b.String(), "app")
}

func (a *App) mcpDisplayName() string     { return cmp.Or(a.Config.Name, "GoFastr MCP") }
func (a *App) mcpCardDescription() string { return cmp.Or(a.Config.Name, "GoFastr") + " MCP server" }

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
	for i, sk := range skills {
		if sk.URL != "" {
			validateWellKnownURL("framework.WithAgentSkills", "skills["+strconv.Itoa(i)+"].URL", sk.URL)
		}
	}
	return func(a *App) { a.agentSkills = skills }
}

func (a *App) handleAgentSkillsIndex(w http.ResponseWriter, r *http.Request) {
	base := a.resolveWellKnownBase(r)
	skills := make([]AgentSkillEntry, len(a.agentSkills))
	copy(skills, a.agentSkills)
	for i := range skills {
		skills[i].Type = cmp.Or(skills[i].Type, "skill-md")
		if skills[i].URL != "" {
			skills[i].URL = resolveCatalogURL(base, skills[i].URL)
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
	DeviceAuthorizationEndpoint       string
	CodeChallengeMethodsSupported     []string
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
	cfg.CodeChallengeMethodsSupported = slices.Clone(cfg.CodeChallengeMethodsSupported)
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
	put(doc, "authorization_endpoint", cfg.AuthorizationEndpoint)
	put(doc, "token_endpoint", cfg.TokenEndpoint)
	put(doc, "device_authorization_endpoint", cfg.DeviceAuthorizationEndpoint)
	put(doc, "introspection_endpoint", cfg.IntrospectionEndpoint)
	put(doc, "userinfo_endpoint", cfg.UserinfoEndpoint)
	put(doc, "jwks_uri", cfg.JwksURI)
	if cfg.ResponseTypesSupported != nil {
		doc["response_types_supported"] = cfg.ResponseTypesSupported
	}
	for _, s := range []struct {
		k string
		v []string
	}{
		{"code_challenge_methods_supported", cfg.CodeChallengeMethodsSupported},
		{"scopes_supported", cfg.ScopesSupported},
		{"grant_types_supported", cfg.GrantTypesSupported},
		{"token_endpoint_auth_methods_supported", cfg.TokenEndpointAuthMethodsSupported},
	} {
		if len(s.v) > 0 {
			doc[s.k] = s.v
		}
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
