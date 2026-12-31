package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
)

const (
	agentOrigin   = "https://app.example"
	agentCallback = "https://client.example/cb"
	testVerifier  = "0123456789abcdefghijklmnopqrstuvwxyzABCDE-._~"
)

type agentRig struct {
	p             *AgentPlugin
	h             http.Handler
	session, csrf *http.Cookie
	uid           string
}

func newAgentRig(t *testing.T) *agentRig {
	t.Helper()
	db, tokens, _ := newTokenTestDB(t)
	users := newMemoryUserStore()
	u, err := users.CreateUser(t.Context(), "user@example.com", "test", []string{"user"})
	if err != nil {
		t.Fatal(err)
	}
	m := New(AuthConfig{DevMode: true, UserStore: users})
	p := &AgentPlugin{
		DB: db, Key: []byte(strings.Repeat("k", 32)), Resource: agentOrigin + "/mcp",
		Clients: map[string]AgentClient{"agent": {Name: "Test Client", Scopes: []string{"posts:read", "posts:write"}, Device: true, RedirectURIs: []string{agentCallback}}},
		Render:  func(w http.ResponseWriter, r *http.Request, d AgentPage) { _ = json.NewEncoder(w).Encode(d) },
	}
	m.Use(NewTokensPlugin(tokens)).Use(p)
	if err = m.Init(nil); err != nil {
		t.Fatal(err)
	}
	s, _, err := m.MintSession(t.Context(), u.GetID(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	r := router.New()
	m.RegisterRoutes(r)
	r.Post("/mcp", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if HasScope(r.Context(), "posts:write") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Write([]byte(GetCurrentUser(r.Context()).GetID()))
	}))
	h := CSRF(WithCSRFSecret(p.Key), p.CSRFOption())(SessionMiddleware(m)(p.Protect("posts:read")(r)))
	return &agentRig{p: p, h: h, session: &http.Cookie{Name: m.Config().SessionCookie, Value: s.Token}, uid: u.GetID()}
}

func (a *agentRig) do(path string, q url.Values, session bool, bearer string) *httptest.ResponseRecorder {
	method := "GET"
	if q != nil {
		method = "POST"
	}
	req := httptest.NewRequest(method, agentOrigin+path, strings.NewReader(q.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if session {
		req.AddCookie(a.session)
		if a.csrf != nil {
			req.AddCookie(a.csrf)
			req.Header.Set("X-CSRF-Token", a.csrf.Value)
		}
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	w := httptest.NewRecorder()
	a.h.ServeHTTP(w, req)
	if session {
		for _, c := range w.Result().Cookies() {
			if strings.HasSuffix(c.Name, CSRFCookieName) {
				a.csrf = c
			}
		}
	}
	return w
}

func agentParams() url.Values {
	return url.Values{"client_id": {"agent"}, "resource": {agentOrigin + "/mcp"}, "scope": {"posts:read"}}
}

func agentAuthorizeURL() string {
	q := agentParams()
	q.Set("response_type", "code")
	q.Set("redirect_uri", agentCallback)
	q.Set("state", "client-state & return")
	q.Set("code_challenge", pkceChallenge(testVerifier))
	q.Set("code_challenge_method", "S256")
	return "/auth/agent/authorize?" + q.Encode()
}

func readAgentPage(t *testing.T, w *httptest.ResponseRecorder) AgentPage {
	t.Helper()
	var d AgentPage
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &d) != nil {
		t.Fatalf("page: %d %s", w.Code, w.Body.String())
	}
	return d
}

func agentResponse(t *testing.T, w *httptest.ResponseRecorder, want string) map[string]any {
	t.Helper()
	var m map[string]any
	if json.Unmarshal(w.Body.Bytes(), &m) != nil || want != "" && (w.Code != 400 || m["error"] != want) || want == "" && w.Code != 200 {
		t.Fatalf("want %q, got %d %s", want, w.Code, w.Body.String())
	}
	return m
}

// agentSentOn is where a decision sends the browser. A form's 303 to another
// origin is stopped by form-action 'self', which the default headers carry, so
// the answer is a page of this origin that goes there.
func agentSentOn(w *httptest.ResponseRecorder) string {
	target, ok := strings.CutPrefix(w.Header().Get("Refresh"), "0;url=")
	if !ok || w.Code != 200 || w.Header().Get("Location") != "" || w.Header().Get("Cache-Control") != "no-store" ||
		!strings.Contains(w.Body.String(), `content="0;url=`+html.EscapeString(target)+`"`) {
		return ""
	}
	return target
}

func (a *agentRig) decide(d AgentPage, decision string) *httptest.ResponseRecorder {
	return a.do(d.Action, url.Values{"decision": {decision}, "ticket": {d.Ticket}}, true, "")
}

func TestAgentOAuthCode(t *testing.T) {
	a := newAgentRig(t)
	d := readAgentPage(t, a.do(agentAuthorizeURL(), nil, true, ""))
	if d.Ticket == "" || d.Account != "user@example.com" || d.Scope != "posts:read" || d.TTL != time.Hour {
		t.Fatalf("unexpected review %+v", d)
	}
	w := a.decide(d, "allow")
	u, err := url.Parse(agentSentOn(w))
	if err != nil || !strings.HasPrefix(u.String(), agentCallback+"?") || u.Query().Get("state") != "client-state & return" || u.Query().Get("code") == "" {
		t.Fatalf("approval: %d %s %v", w.Code, w.Body.String(), w.Header())
	}
	agentResponse(t, a.decide(d, "allow"), "invalid_grant")
	q := agentParams()
	q.Set("grant_type", "authorization_code")
	q.Set("code", u.Query().Get("code"))
	q.Set("code_verifier", testVerifier)
	q.Set("redirect_uri", agentCallback)
	a.checkExchangeBindings(t, q)
	answers := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { answers <- a.do("/auth/agent/token", q, false, "") }()
	}
	first, second := <-answers, <-answers
	if first.Code != 200 {
		first, second = second, first
	}
	agentResponse(t, second, "invalid_grant")
	m := agentResponse(t, first, "")
	tok := m["access_token"].(string)
	if m["scope"] != "posts:read" || m["token_type"] != "Bearer" || !strings.Contains(first.Header().Get("Cache-Control"), "no-store") {
		t.Fatal("token response")
	}
	if got := a.do("/mcp", url.Values{}, false, tok); got.Code != 200 || got.Body.String() != a.uid {
		t.Fatalf("resource: %d %s", got.Code, got.Body.String())
	}
	list, err := a.p.tokens.tokens.List(t.Context(), OwnerKindUser, a.uid)
	if err != nil || len(list) != 1 || list[0].ExpiresAt == nil {
		t.Fatalf("tokens %v %v", list, err)
	}
	if err = a.p.tokens.tokens.Revoke(t.Context(), list[0].ID, OwnerKindUser, a.uid); err != nil {
		t.Fatal(err)
	}
	if got := a.do("/mcp", url.Values{}, false, tok); got.Code != 401 || !strings.Contains(got.Header().Get("WWW-Authenticate"), "resource_metadata") {
		t.Fatal("revocation or challenge")
	}
}

func (a *agentRig) checkExchangeBindings(t *testing.T, q url.Values) {
	t.Helper()
	for k, v := range map[string]string{"code_verifier": strings.Repeat("x", 43), "client_id": "other", "redirect_uri": agentCallback + "/other", "resource": agentOrigin + "/other"} {
		old := q.Get(k)
		q.Set(k, v)
		want := "invalid_grant"
		if k == "resource" {
			want = "invalid_target"
		}
		agentResponse(t, a.do("/auth/agent/token", q, false, ""), want)
		q.Set(k, old)
	}
}

func TestAgentOAuthConsent(t *testing.T) {
	a := newAgentRig(t)
	if got := a.do(agentAuthorizeURL(), nil, false, ""); got.Code != 401 {
		t.Fatalf("anonymous: %d", got.Code)
	}
	for _, path := range []string{agentAuthorizeURL() + "&client_id=other", strings.Replace(agentAuthorizeURL(), "S256", "plain", 1), strings.Replace(agentAuthorizeURL(), "client.example", "other.example", 1), strings.Replace(agentAuthorizeURL(), "posts", "admin", 1)} {
		w := a.do(path, nil, true, "")
		if w.Code != 400 && !(w.Code == 303 && strings.HasPrefix(w.Header().Get("Location"), agentCallback+"?error=")) {
			t.Fatalf("bad request accepted: %d", w.Code)
		}
	}
	d := readAgentPage(t, a.do(agentAuthorizeURL(), nil, true, ""))
	altered := d
	altered.Ticket += "x"
	agentResponse(t, a.decide(altered, "allow"), "invalid_request")
	cookie := a.csrf
	a.csrf = nil
	if w := a.decide(d, "allow"); w.Code != 403 {
		t.Fatalf("missing csrf: %d", w.Code)
	}
	a.csrf = cookie
	old := a.session.Value
	fresh, _, err := a.p.tokens.mgr.MintSession(t.Context(), a.uid, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	a.session.Value = fresh.Token
	agentResponse(t, a.decide(d, "allow"), "invalid_request")
	a.session.Value = old
	w := a.decide(d, "deny")
	if !strings.HasPrefix(agentSentOn(w), agentCallback+"?") || !strings.Contains(agentSentOn(w), "error=access_denied") {
		t.Fatalf("denial %d %v", w.Code, w.Header())
	}
	agentResponse(t, a.decide(d, "allow"), "invalid_grant")
	if list, err := a.p.tokens.tokens.List(t.Context(), OwnerKindUser, a.uid); err != nil || len(list) != 0 {
		t.Fatal("denial minted a token")
	}
}

func TestAgentOAuthDevice(t *testing.T) {
	for _, choice := range []string{"allow", "deny", "expire"} {
		t.Run(choice, func(t *testing.T) {
			testDeviceChoice(t, choice)
		})
	}
}

func testDeviceChoice(t *testing.T, choice string) {
	t.Helper()
	a := newAgentRig(t)
	m := agentResponse(t, a.do("/auth/agent/device", agentParams(), false, ""), "")
	q := agentParams()
	q.Set("device_code", m["device_code"].(string))
	q.Set("grant_type", deviceGrant)
	poll := func(want string) map[string]any {
		return agentResponse(t, a.do("/auth/agent/token", q, false, ""), want)
	}
	poll("authorization_pending")
	poll("slow_down")
	if _, err := a.p.DB.Exec("UPDATE auth_agent_grants SET poll_after=0"); err != nil {
		t.Fatal(err)
	}
	poll("authorization_pending")
	activate := readAgentPage(t, a.do("/auth/agent/activate", nil, true, ""))
	if choice == "expire" {
		if _, err := a.p.DB.Exec("UPDATE auth_agent_grants SET expires_at=0"); err != nil {
			t.Fatal(err)
		}
		poll("expired_token")
		return
	}
	d := readAgentPage(t, a.do(activate.Action, url.Values{"user_code": {m["user_code"].(string)}}, true, ""))
	if d.UserCode != m["user_code"] || d.Ticket == "" {
		t.Fatal("device review")
	}
	if result := readAgentPage(t, a.decide(d, choice)); result.Result != choice {
		t.Fatal(result)
	}
	if choice == "deny" {
		poll("access_denied")
		return
	}
	poll("slow_down")
	if _, err := a.p.DB.Exec("UPDATE auth_agent_grants SET poll_after=0"); err != nil {
		t.Fatal(err)
	}
	if tok := poll("")["access_token"]; tok == nil {
		t.Fatal("missing token")
	}
	poll("invalid_grant")
}

func TestAgentOAuthRequiresStepUpAtDecision(t *testing.T) {
	a := newAgentRig(t)
	d := readAgentPage(t, a.do(agentAuthorizeURL(), nil, true, ""))
	a.p.tokens.mgr.Use(&fixedTwoFAChecker{enabled: true})
	if w := a.decide(d, "allow"); w.Code != http.StatusForbidden {
		t.Fatalf("pre-enrollment session: %d", w.Code)
	}
	if list, err := a.p.tokens.tokens.List(t.Context(), OwnerKindUser, a.uid); err != nil || len(list) != 0 {
		t.Fatal("unverified session minted a token")
	}
}

func TestAgentOAuthRegistration(t *testing.T) {
	for _, scope := range []string{"role:admin", "posts:*", "*:read", "invalid", ""} {
		if err := validateAgentClient("agent", AgentClient{Name: "Client", Device: true, Scopes: []string{scope}}); err == nil {
			t.Errorf("accepted %q", scope)
		}
	}
	for _, uri := range []string{"/callback", "https://example.org/cb#anchor", "http://example.org", "https://user@example.org/cb", "https://example.org?target=other"} {
		if err := validateAgentClient("agent", AgentClient{Name: "Client", RedirectURIs: []string{uri}, Scopes: []string{"posts:read"}}); err == nil {
			t.Errorf("accepted %q", uri)
		}
	}
}

func TestAgentOAuthRejectsWrongScope(t *testing.T) {
	a := newAgentRig(t)
	tok, _, err := IssueToken(t.Context(), a.p.tokens.tokens, TokenSpec{Name: "write only", OwnerKind: OwnerKindUser, OwnerID: a.uid, TTL: time.Minute, Prefix: a.p.prefix, Scopes: []string{"posts:write"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := a.do("/mcp", url.Values{}, true, tok); got.Code != 403 || !strings.Contains(got.Header().Get("WWW-Authenticate"), "insufficient_scope") {
		t.Fatalf("resource: %d", got.Code)
	}
}

type unavailableAgentTokens struct{ APITokenStore }

func (unavailableAgentTokens) Create(context.Context, APIToken, string) error {
	return errors.New("token store unavailable")
}

func TestAgentOAuthFailedApprovalEndsPolling(t *testing.T) {
	a := newAgentRig(t)
	m := agentResponse(t, a.do("/auth/agent/device", agentParams(), false, ""), "")
	d := readAgentPage(t, a.do("/auth/agent/activate", nil, true, ""))
	form := url.Values{"user_code": {m["user_code"].(string)}}
	review := readAgentPage(t, a.do(d.Action, form, true, ""))
	a.p.tokens.tokens = unavailableAgentTokens{a.p.tokens.tokens}
	if w := a.decide(review, "allow"); w.Code != http.StatusInternalServerError {
		t.Fatalf("failed approval returned %d", w.Code)
	}
	q := agentParams()
	q.Set("device_code", m["device_code"].(string))
	q.Set("grant_type", deviceGrant)
	agentResponse(t, a.do("/auth/agent/token", q, false, ""), "invalid_grant")
}

func TestAgentOAuthSettings(t *testing.T) {
	cfg := agentLimitConfig(RateLimiterConfig{Window: time.Hour, BlockDuration: 5 * time.Minute})
	if cfg.Window != time.Hour || cfg.BlockDuration != 5*time.Minute || cfg.MaxAttempts != 60 {
		t.Fatalf("custom timings: %+v", cfg)
	}
	cfg = agentLimitConfig(RateLimiterConfig{MaxAttempts: 9})
	if cfg.MaxAttempts != 9 || cfg.Window != time.Minute || cfg.BlockDuration != time.Minute {
		t.Fatalf("custom attempts: %+v", cfg)
	}
	p := newAgentRig(t).p
	findings := p.CheckDeployShape(framework.DeployShape{ScaleToZero: true, Replicas: 2, Disk: framework.DiskEphemeral})
	if len(findings) != 2 || !findings[0].Refuse || findings[1].Refuse {
		t.Fatalf("memory SQLite grants: %+v", findings)
	}
	file := AgentPlugin{sqlite: true}
	if got := file.CheckDeployShape(framework.DeployShape{Disk: framework.DiskEphemeral}); len(got) != 1 || !got[0].Refuse {
		t.Fatalf("ephemeral SQLite grants: %+v", got)
	}
}

func TestAgentOAuthResourceBoundary(t *testing.T) {
	a := newAgentRig(t)
	tok, _, err := IssueToken(t.Context(), a.p.tokens.tokens, TokenSpec{Name: "reader", OwnerKind: OwnerKindUser, OwnerID: a.uid, TTL: time.Minute, Prefix: a.p.prefix, Scopes: []string{"posts:read"}})
	if err != nil {
		t.Fatal(err)
	}
	request := func(path, token string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, agentOrigin+path, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		return r
	}
	dispatch := func(path, original string) *http.Request {
		r := request("/api/posts", tok)
		return r.WithContext(mcp.WithRequest(r.Context(), request(path, original)))
	}
	wrongHost := request("/mcp", tok)
	wrongHost.Host = "other.example"
	repeated := request("/mcp", tok)
	repeated.Header.Add("Authorization", "Bearer "+tok)
	h := a.p.Protect("posts:read")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	for _, tc := range []struct {
		name string
		req  *http.Request
		want int
	}{
		{"resource", request("/mcp", tok), 204},
		{"host", wrongHost, 401},
		{"multiple headers", repeated, 401},
		{"dispatch", dispatch("/mcp", tok), 204},
		{"other path", dispatch("/different", tok), 401},
		{"other bearer", dispatch("/mcp", "other"), 401},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, tc.req)
		if w.Code != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, w.Code, tc.want)
		}
	}
}

func TestAgentOAuthInterruptedApproval(t *testing.T) {
	a := newAgentRig(t)
	spec := TokenSpec{Name: "approved", OwnerKind: OwnerKindUser, OwnerID: a.uid, Scopes: []string{"posts:read"}, TTL: time.Hour, Prefix: a.p.prefix}
	_, keep, err := IssueToken(t.Context(), a.p.tokens.tokens, spec)
	if err != nil {
		t.Fatal(err)
	}
	store := a.p.tokens.tokens
	a.p.tokens.tokens = &interruptedAgentStore{APITokenStore: store}
	page := readAgentPage(t, a.do(agentAuthorizeURL(), nil, true, ""))
	simulateStoppedApproval(t, a, page)
	a.p.tokens.tokens = store
	if _, err := a.p.DB.Exec("UPDATE auth_agent_grants SET expires_at=0 WHERE status='issuing'"); err != nil {
		t.Fatal(err)
	}
	if err := a.p.initGrants(); err != nil {
		t.Fatal(err)
	}
	list, err := store.List(t.Context(), OwnerKindUser, a.uid)
	if err != nil || len(list) != 2 {
		t.Fatalf("inventory after recovery: %d, %v", len(list), err)
	}
	for _, rec := range list {
		if (rec.ID == keep.ID) != (rec.RevokedAt == nil) {
			t.Fatalf("wrong revocation for %s", rec.Name)
		}
	}
}

type interruptedAgentStore struct{ APITokenStore }

func (s *interruptedAgentStore) Create(ctx context.Context, t APIToken, hash string) error {
	if err := s.APITokenStore.Create(ctx, t, hash); err != nil {
		return err
	}
	panic("simulated stop after token commit")
}

func simulateStoppedApproval(t *testing.T, a *agentRig, page AgentPage) {
	t.Helper()
	defer func() {
		if r := recover(); r != "simulated stop after token commit" {
			t.Fatalf("expected simulated process stop, got %v", r)
		}
	}()
	a.decide(page, "allow")
}

type delayedAgentStore struct {
	APITokenStore
	rec  APIToken
	hash string
}

func (s *delayedAgentStore) Create(_ context.Context, rec APIToken, hash string) error {
	s.rec, s.hash = rec, hash
	return context.DeadlineExceeded
}

func TestAgentOAuthLateCommit(t *testing.T) {
	a := newAgentRig(t)
	store := &delayedAgentStore{APITokenStore: a.p.tokens.tokens}
	a.p.tokens.tokens = store
	page := readAgentPage(t, a.do(agentAuthorizeURL(), nil, true, ""))
	if w := a.decide(page, "allow"); w.Code != http.StatusInternalServerError {
		t.Fatalf("approval status %d", w.Code)
	}
	if err := store.APITokenStore.Create(t.Context(), store.rec, store.hash); err != nil {
		t.Fatal(err)
	}
	if err := a.p.cleanupGrants(t.Context(), time.Now().Add(time.Minute).Unix()); err != nil {
		t.Fatal(err)
	}
	rec, err := store.FindByHash(t.Context(), store.hash)
	if err != nil || rec == nil || rec.RevokedAt == nil {
		t.Fatalf("late commit was not revoked: %v", err)
	}
}

func agentInitError(t *testing.T, tokens func(*SQLAPITokenStore) *TokensPlugin, edit func(*AgentPlugin)) error {
	t.Helper()
	db, store, _ := newTokenTestDB(t)
	m := New(AuthConfig{DevMode: true, UserStore: newMemoryUserStore()})
	p := &AgentPlugin{
		DB: db, Key: []byte(strings.Repeat("k", 32)), Resource: agentOrigin + "/mcp",
		Clients: map[string]AgentClient{"agent": {Name: "Test Client", Scopes: []string{"posts:read"}, Device: true}},
		Render:  func(http.ResponseWriter, *http.Request, AgentPage) {},
	}
	edit(p)
	if tokens != nil {
		m.Use(tokens(store))
	}
	return m.Use(p).Init(nil)
}

func TestAgentOAuthInitRefusesUnsafeSettings(t *testing.T) {
	plain := func(s *SQLAPITokenStore) *TokensPlugin { return NewTokensPlugin(s) }
	branded := func(s *SQLAPITokenStore) *TokensPlugin {
		return NewTokensPlugin(s).WithPrefix("ag" + sha256hex(agentOrigin + "/mcp")[:13] + "_")
	}
	if err := agentInitError(t, plain, func(*AgentPlugin) {}); err != nil {
		t.Fatalf("the baseline settings were refused: %v", err)
	}
	for _, c := range []struct {
		name   string
		tokens func(*SQLAPITokenStore) *TokensPlugin
		edit   func(*AgentPlugin)
		want   string
	}{
		{"no tokens plugin", nil, func(*AgentPlugin) {}, "needs TokensPlugin and UserStore"},
		{"token brand collides", branded, func(*AgentPlugin) {}, "reserved agent token prefix"},
		{"no database", plain, func(p *AgentPlugin) { p.DB = nil }, "needs DB"},
		{"31-byte key", plain, func(p *AgentPlugin) { p.Key = p.Key[:31] }, "at least 32 key bytes"},
		{"no render", plain, func(p *AgentPlugin) { p.Render = nil }, "Render and registered clients"},
		{"no clients", plain, func(p *AgentPlugin) { p.Clients = nil }, "Render and registered clients"},
		{"fractional ttl", plain, func(p *AgentPlugin) { p.MaxTTL = 1500 * time.Millisecond }, "whole seconds from 1s to 24h"},
		{"ttl past a day", plain, func(p *AgentPlugin) { p.MaxTTL = 25 * time.Hour }, "whole seconds from 1s to 24h"},
		{"http resource", plain, func(p *AgentPlugin) { p.Resource = "http://app.example/mcp" }, "HTTPS URL with a clean path"},
		{"root resource", plain, func(p *AgentPlugin) { p.Resource = agentOrigin + "/" }, "HTTPS URL with a clean path"},
		{"resource with query", plain, func(p *AgentPlugin) { p.Resource += "?tenant=1" }, "HTTPS URL with a clean path"},
		{"resource with dot segment", plain, func(p *AgentPlugin) { p.Resource = agentOrigin + "/a/../mcp" }, "HTTPS URL with a clean path"},
		{"login path off origin", plain, func(p *AgentPlugin) { p.LoginPath = "//evil.example/login" }, "same-origin path"},
		{"login path with query", plain, func(p *AgentPlugin) { p.LoginPath = "/login?next=/x" }, "same-origin path"},
		{"client id with a space", plain, func(p *AgentPlugin) { p.Clients = map[string]AgentClient{"bad id": p.Clients["agent"]} }, `invalid agent client "bad id"`},
	} {
		if err := agentInitError(t, c.tokens, c.edit); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: Init = %v, want %q", c.name, err, c.want)
		}
	}
}

func TestAgentOAuthDiscoveryNamesOnlyRegisteredFlows(t *testing.T) {
	p := newAgentRig(t).p
	docs := map[string]map[string]any{}
	fetch := func(addr string) {
		client := &http.Client{Timeout: 10 * time.Second}
		for _, path := range []string{"/.well-known/oauth-authorization-server", "/.well-known/oauth-protected-resource"} {
			resp, err := client.Get("http://" + addr + path)
			if err != nil {
				continue
			}
			var doc map[string]any
			_ = json.NewDecoder(resp.Body).Decode(&doc)
			resp.Body.Close()
			docs[path] = doc
		}
	}
	serve := func() {
		app := newDeployApp(p.Discovery()...)
		app.OnReady(func(addr string) { go func() { fetch(addr); _ = app.Shutdown(context.Background()) }() })
		if err := bootErr(t, app); err != nil {
			t.Fatal(err)
		}
	}
	serve()
	want := map[string]any{
		"issuer": agentOrigin, "token_endpoint": agentOrigin + "/auth/agent/token", "authorization_endpoint": agentOrigin + "/auth/agent/authorize",
		"device_authorization_endpoint": agentOrigin + "/auth/agent/device", "response_types_supported": []any{"code"},
		"code_challenge_methods_supported": []any{"S256"}, "grant_types_supported": []any{"authorization_code", deviceGrant},
		"token_endpoint_auth_methods_supported": []any{"none"}, "scopes_supported": []any{"posts:read", "posts:write"},
	}
	server, resource := docs["/.well-known/oauth-authorization-server"], docs["/.well-known/oauth-protected-resource"]
	for k, v := range want {
		if !reflect.DeepEqual(server[k], v) {
			t.Errorf("authorization server %s = %v, want %v", k, server[k], v)
		}
	}
	if resource["resource"] != agentOrigin+"/mcp" || !reflect.DeepEqual(resource["authorization_servers"], []any{agentOrigin}) || !reflect.DeepEqual(resource["scopes_supported"], want["scopes_supported"]) {
		t.Errorf("protected resource = %v", resource)
	}
	p.Clients = map[string]AgentClient{"cli": {Name: "CLI", Device: true, Scopes: []string{"posts:read"}}}
	serve()
	server = docs["/.well-known/oauth-authorization-server"]
	if _, has := server["authorization_endpoint"]; has || !reflect.DeepEqual(server["grant_types_supported"], []any{deviceGrant}) || !reflect.DeepEqual(server["response_types_supported"], []any{}) {
		t.Errorf("device-only server advertises the code flow: %v", server)
	}
}

func (a *agentRig) raw(method, target, body string, edit func(*http.Request)) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, agentOrigin+target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if edit != nil {
		edit(req)
	}
	w := httptest.NewRecorder()
	a.h.ServeHTTP(w, req)
	return w
}

func agentWith(q url.Values, kv ...string) string {
	for i := 0; i < len(kv); i += 2 {
		if kv[i+1] == "" {
			q.Del(kv[i])
			continue
		}
		q.Set(kv[i], kv[i+1])
	}
	return q.Encode()
}

func TestAgentOAuthEndpointRefusals(t *testing.T) {
	a := newAgentRig(t)
	device, token, code := "/auth/agent/device", "/auth/agent/token", strings.Repeat("c", 43)
	ok := agentParams().Encode()
	for _, c := range []struct {
		name, target, body string
		edit               func(*http.Request)
		want               string
	}{
		{"bearer on an agent endpoint", device, ok, func(r *http.Request) { r.Header.Set("Authorization", "Bearer x") }, "invalid_request"},
		{"foreign host", device, ok, func(r *http.Request) { r.Host = "other.example" }, "invalid_request"},
		{"query on a post", device + "?client_id=agent", ok, nil, "invalid_request"},
		{"json body", device, ok, func(r *http.Request) { r.Header.Set("Content-Type", "application/json") }, "invalid_request"},
		{"repeated parameter", device, ok + "&scope=posts:write", nil, "invalid_request"},
		{"device client secret", device, agentWith(agentParams(), "client_secret", "s"), nil, "invalid_client"},
		{"device client assertion", device, agentWith(agentParams(), "client_assertion", "s"), nil, "invalid_client"},
		{"device unknown client", device, agentWith(agentParams(), "client_id", "other"), nil, "unauthorized_client"},
		{"device other resource", device, agentWith(agentParams(), "resource", agentOrigin+"/other"), nil, "invalid_target"},
		{"device repeated scope", device, agentWith(agentParams(), "scope", "posts:read posts:read"), nil, "invalid_scope"},
		{"token client secret", token, agentWith(agentParams(), "grant_type", "authorization_code", "code", code, "client_secret", "s"), nil, "invalid_client"},
		{"token grant type", token, agentWith(agentParams(), "grant_type", "password", "code", code), nil, "unsupported_grant_type"},
		{"token short code", token, agentWith(agentParams(), "grant_type", "authorization_code", "code", code[:42]), nil, "invalid_request"},
		{"token without client", token, agentWith(agentParams(), "grant_type", "authorization_code", "code", code, "client_id", ""), nil, "invalid_request"},
		{"token unknown code", token, agentWith(agentParams(), "grant_type", "authorization_code", "code", code), nil, "invalid_grant"},
	} {
		w := a.raw(http.MethodPost, c.target, c.body, c.edit)
		if agentResponse(t, w, c.want); strings.Contains(w.Body.String(), "access_token") || strings.Contains(w.Body.String(), "device_code") {
			t.Errorf("%s: the refusal carried a credential: %s", c.name, w.Body)
		}
	}
	if w := a.raw(http.MethodHead, agentAuthorizeURL(), "", nil); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("HEAD authorize = %d", w.Code)
	}
	var grants int
	if err := a.p.DB.QueryRow("SELECT count(*) FROM auth_agent_grants").Scan(&grants); err != nil || grants != 0 {
		t.Fatalf("refused requests left %d grants (%v)", grants, err)
	}
}

func TestAgentOAuthBrowserRefusals(t *testing.T) {
	a := newAgentRig(t)
	agentResponse(t, a.do(strings.Replace(agentAuthorizeURL(), "client-state", "caf%C3%A9", 1), nil, true, ""), "invalid_request")
	w := a.do(strings.Replace(agentAuthorizeURL(), "response_type=code", "response_type=token", 1), nil, true, "")
	if want := agentCallbackURL(agentCallback, "client-state & return", "error", "unsupported_response_type"); w.Code != http.StatusSeeOther || w.Header().Get("Location") != want {
		t.Fatalf("implicit flow: %d to %q, want a 303 to %q", w.Code, w.Header().Get("Location"), want)
	}
	activate := readAgentPage(t, a.do("/auth/agent/activate", nil, true, ""))
	agentResponse(t, a.do(activate.Action, url.Values{"user_code": {"ABC-DEF"}}, true, ""), "invalid_request")
	agentResponse(t, a.do(activate.Action, url.Values{"user_code": {"ABCD-EFGH"}}, true, ""), "invalid_grant")

	a.p.LoginPath = "/login"
	w = a.do(agentAuthorizeURL(), nil, false, "")
	if want := "/login?next=" + url.QueryEscape(agentAuthorizeURL()); w.Code != http.StatusSeeOther || w.Header().Get("Location") != want {
		t.Fatalf("anonymous authorize: %d to %q, want a 303 to %q", w.Code, w.Header().Get("Location"), want)
	}
	agentResponse(t, a.do(agentAuthorizeURL()+"&pad="+strings.Repeat("p", 8192), nil, false, ""), "invalid_request")

	a.p.limit = newScopedRateLimiter(agentLimitConfig(RateLimiterConfig{MaxAttempts: 1}), "agent-oauth-refusals")
	agentResponse(t, a.do("/auth/agent/device", agentParams(), false, ""), "")
	agentResponse(t, a.do("/auth/agent/device", agentParams(), false, ""), "slow_down")
}

func TestAgentOAuthFailsClosedWithoutItsDatabase(t *testing.T) {
	a := newAgentRig(t)
	review := readAgentPage(t, a.do(agentAuthorizeURL(), nil, true, ""))
	activate := readAgentPage(t, a.do("/auth/agent/activate", nil, true, ""))
	if err := a.p.DB.Close(); err != nil {
		t.Fatal(err)
	}
	exchange := agentParams()
	exchange.Set("grant_type", "authorization_code")
	exchange.Set("code", strings.Repeat("c", 43))
	for name, w := range map[string]*httptest.ResponseRecorder{
		"authorize": a.do(agentAuthorizeURL(), nil, true, ""),
		"device":    a.do("/auth/agent/device", agentParams(), false, ""),
		"activate":  a.do(activate.Action, url.Values{"user_code": {"ABCD-EFGH"}}, true, ""),
		"decision":  a.decide(review, "allow"),
		"token":     a.do("/auth/agent/token", exchange, false, ""),
	} {
		if w.Code != http.StatusInternalServerError || strings.TrimSpace(w.Body.String()) != `{"error":"server_error"}` {
			t.Errorf("%s with the grant database gone: %d %s", name, w.Code, w.Body)
		}
	}
}

func (a *agentRig) pendingCodeExchange(t *testing.T) (AgentPage, url.Values) {
	t.Helper()
	page := readAgentPage(t, a.do(agentAuthorizeURL(), nil, true, ""))
	data, ok := a.p.sealer.open(page.Ticket)
	var ticket agentTicket
	if !ok || json.Unmarshal([]byte(data), &ticket) != nil {
		t.Fatal("the review ticket did not open")
	}
	q := agentParams()
	for k, v := range map[string]string{"grant_type": "authorization_code", "code": ticket.Code, "code_verifier": testVerifier, "redirect_uri": agentCallback} {
		q.Set(k, v)
	}
	return page, q
}

func TestAgentOAuthExchangeNeedsAnIntactReadyGrant(t *testing.T) {
	a := newAgentRig(t)
	page, q := a.pendingCodeExchange(t)
	exchange := func(want string) map[string]any {
		t.Helper()
		return agentResponse(t, a.do("/auth/agent/token", q, false, ""), want)
	}
	exchange("invalid_grant")
	if agentSentOn(a.decide(page, "allow")) == "" {
		t.Fatal("approval failed")
	}
	var delivery string
	if err := a.p.DB.QueryRow("SELECT delivery FROM auth_agent_grants").Scan(&delivery); err != nil {
		t.Fatal(err)
	}
	for _, c := range [][3]string{{"delivery", "not-sealed", delivery}, {"status", "superseded", "ready"}} {
		a.exec(t, "UPDATE auth_agent_grants SET "+c[0]+"=$1", c[1])
		exchange("invalid_grant")
		a.exec(t, "UPDATE auth_agent_grants SET "+c[0]+"=$1", c[2])
	}
	a.userTokens(t, 1)
	if exchange("")["access_token"] == nil {
		t.Fatal("the restored grant did not deliver its token")
	}

	page, q = a.pendingCodeExchange(t)
	if agentSentOn(a.decide(page, "allow")) == "" {
		t.Fatal("second approval failed")
	}
	for _, rec := range a.userTokens(t, 2) {
		if err := a.p.tokens.tokens.Revoke(t.Context(), rec.ID, OwnerKindUser, a.uid); err != nil {
			t.Fatal(err)
		}
	}
	exchange("invalid_grant")
}

func (a *agentRig) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := a.p.DB.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func (a *agentRig) userTokens(t *testing.T, want int) []APIToken {
	t.Helper()
	list, err := a.p.tokens.tokens.List(t.Context(), OwnerKindUser, a.uid)
	if err != nil || len(list) != want {
		t.Fatalf("tokens %v %v, want %d", list, err, want)
	}
	return list
}

type scriptedAgentTokens struct {
	APITokenStore
	find func() (*APIToken, error)
}

func (s scriptedAgentTokens) FindByHash(context.Context, string) (*APIToken, error) { return s.find() }

func TestAgentOAuthCleanupKeepsTheJournalUntilTheTokenIsSettled(t *testing.T) {
	a := newAgentRig(t)
	store := a.p.tokens.tokens
	tok, rec, err := IssueToken(t.Context(), store, TokenSpec{Name: "revoked", OwnerKind: OwnerKindUser, OwnerID: a.uid, Scopes: []string{"posts:read"}, TTL: time.Hour, Prefix: a.p.prefix})
	if err != nil || store.Revoke(t.Context(), rec.ID, OwnerKindUser, a.uid) != nil {
		t.Fatal("could not prepare a revoked token")
	}
	now := time.Now().Unix()
	for _, c := range []struct {
		name, journal string
		find          func() (*APIToken, error)
		wantErr       string
		wantRows      int
	}{
		{"nothing journaled", "", nil, "<nil>", 0},
		{"token already revoked", sha256hex(tok), nil, "<nil>", 0},
		{"store errors", sha256hex(tok), func() (*APIToken, error) { return nil, errors.New("store down") }, "store down", 1},
		{"store panics", sha256hex(tok), func() (*APIToken, error) { panic("store bug") }, "token store failed during grant cleanup", 1},
	} {
		readAgentPage(t, a.do(agentAuthorizeURL(), nil, true, ""))
		a.exec(t, "UPDATE auth_agent_grants SET status='issuing', expires_at=0, delivery=$1, token_expires_at=$2", c.journal, now+3600)
		a.p.tokens.tokens = store
		if c.find != nil {
			a.p.tokens.tokens = scriptedAgentTokens{store, c.find}
		}
		err := a.p.cleanupGrants(t.Context(), now)
		var rows int
		if scanErr := a.p.DB.QueryRow("SELECT count(*) FROM auth_agent_grants WHERE status='aborted'").Scan(&rows); scanErr != nil {
			t.Fatal(scanErr)
		}
		if !strings.Contains(fmt.Sprint(err), c.wantErr) || rows != c.wantRows {
			t.Errorf("%s: cleanup = %v with %d journal rows, want %q and %d", c.name, err, rows, c.wantErr, c.wantRows)
		}
		a.exec(t, "DELETE FROM auth_agent_grants")
	}
}
