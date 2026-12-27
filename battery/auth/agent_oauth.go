package auth

import (
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/netguard"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
)

// AgentClient registers a public client for exact HTTPS callbacks, device authorization, or both.
type AgentClient struct {
	Name         string
	RedirectURIs []string
	Device       bool
	Scopes       []string
}

// AgentPlugin delegates a user's scoped access to a single HTTPS resource.
// Register TokensPlugin on the same manager. Key is a dedicated, shared encryption key.
type AgentPlugin struct {
	DB        *sql.DB
	Key       []byte
	Resource  string
	LoginPath string
	Clients   map[string]AgentClient
	MaxTTL    time.Duration
	Render    func(http.ResponseWriter, *http.Request, AgentPage)
	RateLimit RateLimiterConfig

	tokens                     *TokensPlugin
	sealer                     *aeadSealer
	limit                      *RateLimiter
	issuer, host, base, prefix string
	sqlite, inMemory           bool
}

const (
	deviceGrant   = "urn:ietf:params:oauth:grant-type:device_code"
	agentLifetime = 600
	pollSeconds   = 5
)

var (
	agentClientID = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,80}$`)
	agentVerifier = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)
)

func (p *AgentPlugin) Name() string { return "agent-oauth" }

func (p *AgentPlugin) Init(m *AuthManager) error {
	tp, err := PluginAs[*TokensPlugin](m, "api-tokens")
	if err != nil || tp == nil || tp.tokens == nil || m.UserStore() == nil {
		return fmt.Errorf("auth: agent OAuth needs TokensPlugin and UserStore")
	}
	if p.DB == nil || len(p.Key) < 32 || p.Render == nil || len(p.Clients) == 0 {
		return fmt.Errorf("auth: agent OAuth needs DB, at least 32 key bytes, Render and registered clients")
	}
	if err := p.configureEndpoints(m); err != nil {
		return err
	}
	p.prefix = "ag" + sha256hex(p.Resource)[:13] + "_"
	if tp.prefix == p.prefix {
		return fmt.Errorf("auth: reserved agent token prefix")
	}
	for id, c := range p.Clients {
		if err := validateAgentClient(id, c); err != nil {
			return err
		}
	}
	p.tokens = tp
	p.sealer, err = newAEADSealer(p.Key)
	if err != nil {
		return err
	}
	p.limit = newScopedRateLimiter(agentLimitConfig(p.RateLimit), "agent-oauth")
	return p.initGrants()
}

func agentLimitConfig(cfg RateLimiterConfig) RateLimiterConfig {
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = 60
	}
	if cfg.Window <= 0 {
		cfg.Window = time.Minute
	}
	if cfg.BlockDuration <= 0 {
		cfg.BlockDuration = time.Minute
	}
	return cfg
}

func (p *AgentPlugin) configureEndpoints(m *AuthManager) error {
	if p.MaxTTL == 0 {
		p.MaxTTL = time.Hour
	}
	if p.MaxTTL < time.Second || p.MaxTTL > 24*time.Hour || p.MaxTTL%time.Second != 0 {
		return fmt.Errorf("auth: agent MaxTTL must be whole seconds from 1s to 24h")
	}
	u, err := url.Parse(p.Resource)
	if err != nil || !strings.HasPrefix(p.Resource, "https://") || validateOIDCEndpoint(p.Resource, false) != nil || u.Hostname() == "" ||
		strings.ContainsAny(p.Resource, "?#\\") || u.Path == "/" || path.Clean(u.Path) != u.Path || u.EscapedPath() != u.Path {
		return fmt.Errorf("auth: agent Resource must be an HTTPS URL with a clean path")
	}
	if p.LoginPath != "" && (!handler.IsSafeRelativePath(p.LoginPath) || strings.ContainsAny(p.LoginPath, "?#")) {
		return fmt.Errorf("auth: agent LoginPath must be a same-origin path without query or fragment")
	}
	p.issuer = "https://" + u.Host
	p.host = u.Host
	p.base = m.Config().BasePath + "/agent"
	return nil
}

func validateAgentClient(id string, c AgentClient) error {
	if !agentClientID.MatchString(id) || strings.TrimSpace(c.Name) == "" || (!c.Device && len(c.RedirectURIs) == 0) || len(c.Scopes) == 0 {
		return fmt.Errorf("auth: invalid agent client %q", id)
	}
	if err := validateTokenSpec(TokenSpec{Name: "Agent " + c.Name + " (" + id + ")", OwnerKind: OwnerKindUser, OwnerID: "user", Scopes: c.Scopes}); err != nil {
		return err
	}
	for _, scope := range c.Scopes {
		if strings.Contains(scope, "*") || strings.HasPrefix(scope, "role:") {
			return fmt.Errorf("auth: agent scopes must be explicit resource permissions")
		}
	}
	for _, uri := range c.RedirectURIs {
		u, err := url.Parse(uri)
		if err != nil || u.Hostname() == "" || validateOIDCEndpoint(uri, false) != nil || strings.ContainsAny(uri, "?#\\") {
			return fmt.Errorf("auth: agent %q needs exact HTTPS callback URLs without query or fragment", id)
		}
	}
	return nil
}

// CheckDeployShape checks the grant database even when it differs from the app database.
func (p *AgentPlugin) CheckDeployShape(s framework.DeployShape) []framework.DeployFinding {
	if !p.sqlite {
		return nil
	}
	return sqliteOAuthFindings(s, p.inMemory, "agent grants")
}

func (p *AgentPlugin) rateLimiters() []*RateLimiter { return []*RateLimiter{p.limit} }

func (p *AgentPlugin) RegisterRoutes(r *router.Router, base string) {
	r = r.Group(base+"/agent", browserAccountOnly, p.guard)
	r.Get("/authorize", http.HandlerFunc(p.authorize))
	r.Post("/decision", http.HandlerFunc(p.decide))
	r.Get("/activate", http.HandlerFunc(p.activate))
	r.Post("/activate", http.HandlerFunc(p.activate))
	r.Post("/device", http.HandlerFunc(p.device))
	r.Post("/token", http.HandlerFunc(p.exchange))
}

func (p *AgentPlugin) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setCredentialPageHeaders(w)
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Add("Content-Security-Policy", "frame-ancestors 'none'")
		if !netguard.HostAllowed(r.Host, []string{p.host}) || len(r.Header.Values("Authorization")) != 0 {
			agentError(w, r, "invalid_request")
			return
		}
		if ok, _ := p.limit.AllowContext(r.Context(), p.limit.clientIP(r)); !ok {
			agentError(w, r, "slow_down")
			return
		}
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if !p.prepareRequest(w, r) {
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (p *AgentPlugin) prepareRequest(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 16384)
		if r.URL.RawQuery != "" || bareContentType(r) != "application/x-www-form-urlencoded" || r.ParseForm() != nil || !uniqueParams(r.PostForm) {
			agentError(w, r, "invalid_request")
			return false
		}
	}
	if p.LoginPath != "" && r.Method == http.MethodGet && GetCurrentUser(r.Context()) == nil {
		nextPath := r.URL.RequestURI()
		if len(nextPath) > 8192 || !handler.IsSafeRelativePath(nextPath) {
			agentError(w, r, "invalid_request")
			return false
		}
		handler.NoteSessionRefusal(r.Context())
		http.Redirect(w, r, p.LoginPath+"?next="+url.QueryEscape(nextPath), http.StatusSeeOther)
		return false
	}
	return true
}

func uniqueParams(q url.Values) bool {
	for _, v := range q {
		if len(v) != 1 {
			return false
		}
	}
	return true
}

func agentError(w http.ResponseWriter, r *http.Request, code string) {
	status := http.StatusBadRequest
	if code == "server_error" {
		status = http.StatusInternalServerError
	}
	agentJSON(w, r, status, map[string]any{"error": code})
}

func agentJSON(w http.ResponseWriter, r *http.Request, status int, v map[string]any) {
	w.Header().Set("Pragma", "no-cache")
	writeAuthJSON(w, r, status, v)
}

func agentCode() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func (p *AgentPlugin) checkRequest(q url.Values, device bool) string {
	if q.Has("client_secret") || q.Has("client_assertion") {
		return "invalid_client"
	}
	c, ok := p.Clients[q.Get("client_id")]
	if !ok || device && !c.Device {
		return "unauthorized_client"
	}
	if q.Get("resource") != p.Resource && !(device && !q.Has("resource")) {
		return "invalid_target"
	}
	scopes := strings.Split(q.Get("scope"), " ")
	for i, sc := range scopes {
		if !slices.Contains(c.Scopes, sc) || slices.Contains(scopes[:i], sc) {
			return "invalid_scope"
		}
	}
	if device {
		return ""
	}
	return c.checkAuthorization(q)
}

func (c AgentClient) checkAuthorization(q url.Values) string {
	if !slices.Contains(c.RedirectURIs, q.Get("redirect_uri")) {
		return "invalid_request"
	}
	if q.Get("response_type") != "code" {
		return "unsupported_response_type"
	}
	challenge, err := base64.RawURLEncoding.Strict().DecodeString(q.Get("code_challenge"))
	if err != nil || len(challenge) != 32 || len(q.Get("code_challenge")) != 43 || q.Get("code_challenge_method") != "S256" {
		return "invalid_request"
	}
	return ""
}

// Discovery returns the RFC 8414 and 9728 app options after manager.Init(nil).
func (p *AgentPlugin) Discovery() []framework.AppOption {
	var scopes []string
	var device bool
	var code bool
	for _, c := range p.Clients {
		scopes = append(scopes, c.Scopes...)
		device = device || c.Device
		code = code || len(c.RedirectURIs) > 0
	}
	slices.Sort(scopes)
	scopes = slices.Compact(scopes)
	base := p.issuer + p.base
	cfg := framework.OAuthAuthorizationServerConfig{
		Issuer: p.issuer, TokenEndpoint: base + "/token", ResponseTypesSupported: []string{},
		TokenEndpointAuthMethodsSupported: []string{"none"}, ScopesSupported: scopes,
	}
	if code {
		cfg.AuthorizationEndpoint = base + "/authorize"
		cfg.ResponseTypesSupported = []string{"code"}
		cfg.CodeChallengeMethodsSupported = []string{"S256"}
		cfg.GrantTypesSupported = []string{"authorization_code"}
	}
	if device {
		cfg.DeviceAuthorizationEndpoint = base + "/device"
		cfg.GrantTypesSupported = append(cfg.GrantTypesSupported, deviceGrant)
	}
	return []framework.AppOption{framework.WithOAuthAuthorizationServer(cfg), framework.WithOAuthProtectedResource(framework.OAuthProtectedResourceConfig{
		Resource: p.Resource, AuthorizationServers: []string{p.issuer}, ScopesSupported: scopes,
	})}
}
