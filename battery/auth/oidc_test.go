package auth

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// ─── shared OIDC test fixture ───────────────────────────────────────────────

func b64u(b []byte) string   { return base64.RawURLEncoding.EncodeToString(b) }
func ctxBg() context.Context { return context.Background() }

func mustJSONMarshal(t *testing.T, v any) []byte { t.Helper(); return oauthVal(json.Marshal(v))(t) }
func mustRSAKey(t *testing.T, bits int) *rsa.PrivateKey {
	t.Helper()
	return oauthVal(rsa.GenerateKey(rand.Reader, bits))(t)
}
func mustECKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	return oauthVal(ecdsa.GenerateKey(elliptic.P256(), rand.Reader))(t)
}

func rsaJWKMap(kid string, key *rsa.PublicKey) map[string]any {
	return map[string]any{
		"kty": "RSA", "use": "sig", "alg": "RS256", "kid": kid,
		"n": b64u(key.N.Bytes()), "e": b64u(big.NewInt(int64(key.E)).Bytes()),
	}
}

func ecJWKMap(kid string, key *ecdsa.PublicKey) map[string]any {
	return map[string]any{
		"kty": "EC", "use": "sig", "alg": "ES256", "kid": kid, "crv": "P-256",
		"x": b64u(key.X.FillBytes(make([]byte, 32))), "y": b64u(key.Y.FillBytes(make([]byte, 32))),
	}
}

func signRS256(t *testing.T, key *rsa.PrivateKey, signingInput []byte) []byte {
	t.Helper()
	h := sha256.Sum256(signingInput)
	return oauthVal(rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, h[:]))(t)
}

func signES256Raw(t *testing.T, key *ecdsa.PrivateKey, signingInput []byte) []byte {
	t.Helper()
	h := sha256.Sum256(signingInput)
	r, s, err := ecdsa.Sign(rand.Reader, key, h[:])
	oauthOK(t, err)
	out := make([]byte, 64)
	r.FillBytes(out[:32])
	s.FillBytes(out[32:])
	return out
}

func signES256DER(t *testing.T, key *ecdsa.PrivateKey, signingInput []byte) []byte {
	t.Helper()
	h := sha256.Sum256(signingInput)
	return oauthVal(ecdsa.SignASN1(rand.Reader, key, h[:]))(t)
}

func standardIDClaims(issuer, clientID string) map[string]any {
	return map[string]any{
		"iss": issuer, "sub": "user-123", "aud": clientID,
		"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
		"email": "alice@example.com", "name": "Alice Example", "picture": "https://example.com/alice.png",
	}
}

type fakeIdP struct {
	server            *httptest.Server
	issuer            string
	clientID          string
	clientSecret      string
	rsaKey            *rsa.PrivateKey
	rsaKID            string
	ecKey             *ecdsa.PrivateKey
	ecKID             string
	jwksFn            func(hit int) []map[string]any
	jwksHit           atomic.Int32
	header            map[string]any
	claims            map[string]any
	signAlg           string
	sign              func(signingInput []byte) []byte
	idMissing         bool
	idToken           string
	transform         func(idToken string) string
	userinfo          map[string]any
	userinfoSub       string
	omitUserinfoSub   bool
	omitUserinfoEp    bool
	discoveryIssuer   string
	endpointsOverride map[string]string
	authMethods       []string
	tokenMu           sync.Mutex
	tokenForm         url.Values
	tokenBasic        [2]string
	tokenHasHdr       bool
}

func newFakeIdP(t *testing.T) *fakeIdP {
	t.Helper()
	f := &fakeIdP{
		clientID: "test-client", clientSecret: "test-secret",
		rsaKey: mustRSAKey(t, 2048), rsaKID: "rsa-1",
		ecKey: mustECKey(t), ecKID: "ec-1", signAlg: "RS256",
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) { f.serveDiscovery(t, w) })
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) { f.serveJWKS(t, w) })
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) { f.serveToken(t, w, r) })
	mux.HandleFunc("/userinfo", func(w http.ResponseWriter, _ *http.Request) { f.serveUserinfo(t, w) })
	f.server = httptest.NewServer(mux)
	f.issuer = f.server.URL
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeIdP) serveDiscovery(t *testing.T, w http.ResponseWriter) {
	iss := f.discoveryIssuer
	if iss == "" {
		iss = f.issuer
	}
	doc := map[string]any{
		"issuer": iss, "authorization_endpoint": f.issuer + "/authorize",
		"token_endpoint": f.issuer + "/token", "jwks_uri": f.issuer + "/jwks",
	}
	if !f.omitUserinfoEp {
		doc["userinfo_endpoint"] = f.issuer + "/userinfo"
	}
	for k, v := range f.endpointsOverride {
		doc[k] = v
	}
	if f.authMethods != nil {
		doc["token_endpoint_auth_methods_supported"] = f.authMethods
	}
	writeJSON(t, w, doc)
}

func (f *fakeIdP) serveJWKS(t *testing.T, w http.ResponseWriter) {
	hit := f.jwksHit.Add(1) - 1
	keys := f.defaultJWKS()
	if f.jwksFn != nil {
		keys = f.jwksFn(int(hit))
	}
	writeJSON(t, w, map[string]any{"keys": keys})
}

func (f *fakeIdP) serveToken(t *testing.T, w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	user, pass, hasBasic := r.BasicAuth()
	f.tokenMu.Lock()
	f.tokenForm, f.tokenHasHdr, f.tokenBasic = r.PostForm, hasBasic, [2]string{user, pass}
	f.tokenMu.Unlock()
	resp := map[string]any{
		"access_token": "test-access-token", "token_type": "Bearer", "expires_in": 3600, "refresh_token": "test-refresh",
	}
	if !f.idMissing {
		if f.idToken != "" {
			resp["id_token"] = f.idToken
		} else {
			resp["id_token"] = f.mintIDToken(t)
		}
	}
	writeJSON(t, w, resp)
}

func (f *fakeIdP) serveUserinfo(t *testing.T, w http.ResponseWriter) {
	ui := map[string]any{}
	maps.Copy(ui, f.userinfo)
	sub := f.userinfoSub
	if sub == "" && !f.omitUserinfoSub {
		sub, _ = f.idClaims()["sub"].(string)
	}
	if sub != "" {
		ui["sub"] = sub
	}
	writeJSON(t, w, ui)
}

func (f *fakeIdP) idClaims() map[string]any {
	if f.claims != nil {
		return f.claims
	}
	return standardIDClaims(f.issuer, f.clientID)
}

func (f *fakeIdP) defaultJWKS() []map[string]any {
	out := []map[string]any{rsaJWKMap(f.rsaKID, &f.rsaKey.PublicKey)}
	if f.ecKey != nil {
		out = append(out, ecJWKMap(f.ecKID, &f.ecKey.PublicKey))
	}
	return out
}

func (f *fakeIdP) defaultHeader() map[string]any {
	if f.signAlg == "ES256" {
		return map[string]any{"alg": "ES256", "kid": f.ecKID, "typ": "JWT"}
	}
	return map[string]any{"alg": "RS256", "kid": f.rsaKID, "typ": "JWT"}
}

func (f *fakeIdP) mintIDToken(t *testing.T) string {
	t.Helper()
	header := f.defaultHeader()
	maps.Copy(header, f.header)
	headerJSON, claimsJSON := mustJSONMarshal(t, header), mustJSONMarshal(t, f.idClaims())
	signingInput := []byte(b64u(headerJSON) + "." + b64u(claimsJSON))
	var sig []byte
	switch {
	case f.sign != nil:
		sig = f.sign(signingInput)
	case f.signAlg == "ES256":
		sig = signES256Raw(t, f.ecKey, signingInput)
	default:
		sig = signRS256(t, f.rsaKey, signingInput)
	}
	tok := b64u(headerJSON) + "." + b64u(claimsJSON) + "." + b64u(sig)
	if f.transform != nil {
		tok = f.transform(tok)
	}
	return tok
}

func writeJSON(t *testing.T, w http.ResponseWriter, v any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func newOIDCTestHTTPClient(t *testing.T) *http.Client {
	t.Helper()
	tr := &http.Transport{}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Timeout: 10 * time.Second, Transport: tr}
}

func newTestProvider(t *testing.T, f *fakeIdP, mods ...func(*OIDCConfig)) *OIDCProvider {
	t.Helper()
	cfg := OIDCConfig{
		Issuer: f.issuer, ClientID: f.clientID, ClientSecret: f.clientSecret,
		RedirectURL: "https://app.example.com/cb", ProviderName: "testoidc", HTTPClient: newOIDCTestHTTPClient(t),
	}
	for _, m := range mods {
		m(&cfg)
	}
	return oauthVal(NewOIDCProvider(cfg))(t)
}

func mustExchangeInfo(t *testing.T, p *OIDCProvider) (*OAuth2Token, *OAuth2UserInfo) {
	t.Helper()
	tok := oauthVal(p.ExchangeCode(ctxBg(), "any-code"))(t)
	return tok, oauthVal(p.FetchUserInfo(ctxBg(), tok.AccessToken))(t)
}

// ─── core OIDC flows ────────────────────────────────────────────────────────

func TestOIDC_RS256_FullFlow(t *testing.T) {
	tok, info := mustExchangeInfo(t, newTestProvider(t, newFakeIdP(t)))
	if tok.AccessToken != "test-access-token" || tok.RefreshToken != "test-refresh" || tok.Expiry.IsZero() {
		t.Fatalf("unexpected token: %+v", tok)
	}
	if info.ID != "user-123" || info.Email != "alice@example.com" || info.Name != "Alice Example" ||
		info.AvatarURL != "https://example.com/alice.png" || info.Provider != "testoidc" {
		t.Fatalf("unexpected info: %+v", info)
	}
}

func TestOIDC_ES256_Flow(t *testing.T) {
	f := newFakeIdP(t)
	f.signAlg = "ES256"
	f.jwksFn = func(int) []map[string]any { return []map[string]any{ecJWKMap(f.ecKID, &f.ecKey.PublicKey)} }
	if _, info := mustExchangeInfo(t, newTestProvider(t, f)); info.ID != "user-123" {
		t.Errorf("ID = %q", info.ID)
	}
}

func TestOIDC_ClaimsMappingOverride(t *testing.T) {
	f := newFakeIdP(t)
	f.claims = map[string]any{
		"iss": f.issuer, "sub": "u-9", "aud": f.clientID,
		"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
		"upn": "bob@corp.example", "displayname": "Bob", "thumbnail": "https://example.com/bob.png",
	}
	p := newTestProvider(t, f, func(c *OIDCConfig) {
		c.ProviderName = "kc"
		c.Claims = OIDCClaimsMapping{EmailClaim: "upn", NameClaim: "displayname", AvatarClaim: "thumbnail"}
	})
	if _, info := mustExchangeInfo(t, p); info.ID != "u-9" || info.Email != "bob@corp.example" || info.Name != "Bob" ||
		info.AvatarURL != "https://example.com/bob.png" || info.Provider != "kc" {
		t.Fatalf("unexpected mapped info: %+v", info)
	}
}

func TestOIDC_UserinfoFallback(t *testing.T) {
	f := newFakeIdP(t)
	f.claims = map[string]any{
		"iss": f.issuer, "sub": "user-123", "aud": f.clientID,
		"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "name": "Alice",
	}
	f.userinfo, f.userinfoSub = map[string]any{"email": "from-userinfo@example.com", "picture": "https://example.com/ui.png"}, "user-123"
	if _, info := mustExchangeInfo(t, newTestProvider(t, f)); info.Email != "from-userinfo@example.com" || info.AvatarURL != "https://example.com/ui.png" || info.Name != "Alice" {
		t.Fatalf("unexpected fallback info: %+v", info)
	}
}

func TestOIDC_UserinfoOnlyStaleToken(t *testing.T) {
	f := newFakeIdP(t)
	f.userinfo, f.userinfoSub = map[string]any{"email": "stale@example.com", "name": "Stale"}, "sub-from-ui"
	if info := oauthVal(newTestProvider(t, f).FetchUserInfo(ctxBg(), "a-token-not-in-cache"))(t); info.ID != "sub-from-ui" || info.Email != "stale@example.com" {
		t.Fatalf("unexpected stale info: %+v", info)
	}
}

func TestOIDC_JWKSRotation(t *testing.T) {
	f, oldKey := newFakeIdP(t), mustRSAKey(t, 2048)
	f.jwksFn = func(hit int) []map[string]any {
		if hit == 0 {
			return []map[string]any{rsaJWKMap("old", &oldKey.PublicKey)}
		}
		return []map[string]any{rsaJWKMap("old", &oldKey.PublicKey), rsaJWKMap(f.rsaKID, &f.rsaKey.PublicKey)}
	}
	if _, info := mustExchangeInfo(t, newTestProvider(t, f)); f.jwksHit.Load() != 2 || info.ID != "user-123" {
		t.Fatalf("hits=%d info=%+v", f.jwksHit.Load(), info)
	}
}

func TestOIDC_AudArrayWithAzp(t *testing.T) {
	f := newFakeIdP(t)
	f.claims = standardIDClaims(f.issuer, f.clientID)
	f.claims["aud"], f.claims["azp"] = []string{f.clientID, "other-audience"}, f.clientID
	if tok := oauthVal(newTestProvider(t, f).ExchangeCode(ctxBg(), "any-code"))(t); tok.AccessToken == "" {
		t.Fatal("no access token")
	}
}

func TestOIDC_AuthURLParams(t *testing.T) {
	f := newFakeIdP(t)
	got := newTestProvider(t, f).AuthURL("state-xyz")
	if !strings.HasPrefix(got, f.issuer+"/authorize") {
		t.Fatalf("AuthURL = %q", got)
	}
	for _, want := range []string{"response_type=code", "client_id=test-client", "redirect_uri=https%3A%2F%2Fapp.example.com%2Fcb", "scope=openid+email+profile", "state=state-xyz"} {
		if !strings.Contains(got, want) {
			t.Errorf("AuthURL missing %q: %s", want, got)
		}
	}
	for _, forbid := range []string{"nonce", "code_challenge"} {
		if strings.Contains(got, forbid) {
			t.Errorf("AuthURL must not send %s: %s", forbid, got)
		}
	}
}

func TestOIDC_AuthURLFallbackOnDiscoveryFailure(t *testing.T) {
	p := oauthVal(NewOIDCProvider(OIDCConfig{Issuer: "http://127.0.0.1:1", ClientID: "c", ClientSecret: "s", RedirectURL: "https://app.example.com/cb"}))(t)
	if got := p.AuthURL("st"); !strings.HasPrefix(got, "http://127.0.0.1:1/authorize") {
		t.Fatalf("AuthURL fallback = %q", got)
	}
}

func TestOIDC_NewProviderValidation(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  OIDCConfig
	}{
		{"missing issuer", OIDCConfig{ClientID: "c", ClientSecret: "s", RedirectURL: "r"}},
		{"missing client_id", OIDCConfig{Issuer: "https://a.com", ClientSecret: "s", RedirectURL: "r"}},
		{"missing secret", OIDCConfig{Issuer: "https://a.com", ClientID: "c", RedirectURL: "r"}},
		{"missing redirect", OIDCConfig{Issuer: "https://a.com", ClientID: "c", ClientSecret: "s"}},
		{"plain http remote", OIDCConfig{Issuer: "http://keycloak.example", ClientID: "c", ClientSecret: "s", RedirectURL: "r"}},
		{"ftp scheme", OIDCConfig{Issuer: "ftp://localhost", ClientID: "c", ClientSecret: "s", RedirectURL: "r"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewOIDCProvider(tc.cfg); err == nil {
				t.Fatal("expected error")
			}
		})
	}
	for _, iss := range []string{"http://localhost:8080", "http://127.0.0.1:8080"} {
		_ = oauthVal(NewOIDCProvider(OIDCConfig{Issuer: iss, ClientID: "c", ClientSecret: "s", RedirectURL: "r"}))(t)
	}
}

func TestOIDC_NoKidSingleKey(t *testing.T) {
	f := newFakeIdP(t)
	f.header = map[string]any{"alg": "RS256", "kid": "", "typ": "JWT"}
	f.jwksFn = func(int) []map[string]any { return []map[string]any{rsaJWKMap("", &f.rsaKey.PublicKey)} }
	if tok := oauthVal(newTestProvider(t, f).ExchangeCode(ctxBg(), "any-code"))(t); tok.AccessToken == "" {
		t.Fatal("no access token")
	}
}

// ─── token auth methods ─────────────────────────────────────────────────────

func assertTokenPostAuth(t *testing.T, f *fakeIdP) {
	t.Helper()
	f.tokenMu.Lock()
	form, hasHdr := f.tokenForm, f.tokenHasHdr
	f.tokenMu.Unlock()
	if hasHdr || form.Get("client_secret") != f.clientSecret || form.Get("client_id") != f.clientID {
		t.Fatalf("want client_secret_post; header=%v form=%v", hasHdr, form)
	}
}

func assertTokenBasicAuth(t *testing.T, f *fakeIdP) {
	t.Helper()
	f.tokenMu.Lock()
	form, hasHdr, basic := f.tokenForm, f.tokenHasHdr, f.tokenBasic
	f.tokenMu.Unlock()
	if form.Has("client_secret") {
		t.Fatalf("client_secret_basic also sent secret in body: %v", form)
	}
	id, _ := url.QueryUnescape(basic[0])
	secret, _ := url.QueryUnescape(basic[1])
	if !hasHdr || id != f.clientID || secret != f.clientSecret {
		t.Fatalf("Authorization %q:%q (decoded %q:%q), want %q:%q", basic[0], basic[1], id, secret, f.clientID, f.clientSecret)
	}
}

func TestOIDCTokenAuthMethod(t *testing.T) {
	for _, tc := range []struct {
		name     string
		methods  []string
		override string
		check    func(*testing.T, *fakeIdP)
	}{
		{"absent list posts", nil, "", assertTokenPostAuth},
		{"post listed posts", []string{"client_secret_basic", "client_secret_post"}, "", assertTokenPostAuth},
		{"basic only uses basic", []string{"client_secret_basic"}, "", assertTokenBasicAuth},
		{"override forces basic", nil, OIDCAuthClientSecretBasic, assertTokenBasicAuth},
		{"override forces post", []string{"client_secret_basic"}, OIDCAuthClientSecretPost, assertTokenPostAuth},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeIdP(t)
			f.clientID, f.clientSecret, f.authMethods = "app client", "s3:cr/et+%", tc.methods
			_ = oauthVal(newTestProvider(t, f, func(c *OIDCConfig) { c.TokenAuthMethod = tc.override }).ExchangeCode(ctxBg(), "the-code"))(t)
			tc.check(t, f)
		})
	}
}

func TestOIDCTokenAuthMethodRefusals(t *testing.T) {
	f := newFakeIdP(t)
	if _, err := NewOIDCProvider(OIDCConfig{Issuer: f.issuer, ClientID: f.clientID, ClientSecret: f.clientSecret, RedirectURL: "https://app.example.com/cb", TokenAuthMethod: "private_key_jwt"}); err == nil {
		t.Fatal("accepted TokenAuthMethod private_key_jwt")
	}
	f.authMethods = []string{"private_key_jwt"}
	if _, err := newTestProvider(t, f).ExchangeCode(ctxBg(), "the-code"); err == nil || !strings.Contains(err.Error(), "token_endpoint_auth_methods_supported") {
		t.Fatalf("ExchangeCode = %v", err)
	}
	f.tokenMu.Lock()
	defer f.tokenMu.Unlock()
	if f.tokenForm != nil {
		t.Fatal("token endpoint called with unsupported method")
	}
}

// ─── JWKS cache & claims cache bounds ───────────────────────────────────────

func newJWKSTestServer(t *testing.T, keysFn func(hit int32) []map[string]any) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]any{"keys": keysFn(hits.Add(1))})
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func TestJWKSCache_PerKidRefetchNotWedged(t *testing.T) {
	keyA, keyB := mustRSAKey(t, 2048), mustRSAKey(t, 2048)
	srv, hits := newJWKSTestServer(t, func(n int32) []map[string]any {
		keys := []map[string]any{rsaJWKMap("kid-a", &keyA.PublicKey)}
		if n >= 3 {
			keys = append(keys, rsaJWKMap("kid-b", &keyB.PublicKey))
		}
		return keys
	})
	c := &jwksCache{httpClient: srv.Client(), ttl: time.Hour}
	_ = oauthVal(c.getKey(ctxBg(), srv.URL, "kid-a"))(t)
	if _, err := c.getKey(ctxBg(), srv.URL, "bogus"); err == nil {
		t.Fatal("bogus kid resolved")
	}
	_ = oauthVal(c.getKey(ctxBg(), srv.URL, "kid-b"))(t)
	if got := hits.Load(); got != 3 {
		t.Fatalf("jwks hits = %d, want 3", got)
	}
}

func TestJWKSCache_SameKidRateLimited(t *testing.T) {
	keyA := mustRSAKey(t, 2048)
	srv, hits := newJWKSTestServer(t, func(int32) []map[string]any { return []map[string]any{rsaJWKMap("kid-a", &keyA.PublicKey)} })
	c := &jwksCache{httpClient: srv.Client(), ttl: time.Hour}
	_ = oauthVal(c.getKey(ctxBg(), srv.URL, "kid-a"))(t)
	for range 5 {
		_, _ = c.getKey(ctxBg(), srv.URL, "same-bogus")
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("jwks hits = %d, want 2", got)
	}
}

func TestJWKSForcedKidsBounded(t *testing.T) {
	keyA := mustRSAKey(t, 2048)
	srv, _ := newJWKSTestServer(t, func(int32) []map[string]any { return []map[string]any{rsaJWKMap("kid-a", &keyA.PublicKey)} })
	c := &jwksCache{httpClient: srv.Client(), ttl: time.Hour}
	for i := range 2*maxForcedKids + 1 {
		_, _ = c.getKey(ctxBg(), srv.URL, fmt.Sprintf("bogus-%d", i))
	}
	if n := len(c.forcedByKid); n > maxForcedKids {
		t.Fatalf("forcedByKid holds %d kids, want <= %d", n, maxForcedKids)
	}
}

func TestOIDCClaimsCacheBounded(t *testing.T) {
	p := oauthVal(NewOIDCProvider(OIDCConfig{Issuer: "https://idp.example", ClientID: "c", ClientSecret: "s", RedirectURL: "https://app.example/cb"}))(t) // not-a-secret: fixture
	for i := range 1025 {
		p.claims.put(fmt.Sprintf("tok-%d", i), map[string]any{"sub": "u"})
	}
	if len(p.claims.m) != 1024 {
		t.Errorf("claims cache holds %d, want 1024", len(p.claims.m))
	}
	if _, ok := p.claims.get("tok-0"); ok {
		t.Error("oldest entry survived past cap")
	}
}

// ─── multi-tenant OIDC issuers ──────────────────────────────────────────────

func multiTenantIdP(t *testing.T) (f *fakeIdP, issuer, base string) {
	t.Helper()
	f = newFakeIdP(t)
	inner := f.server.Config.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = strings.TrimPrefix(r.URL.Path, "/common/v2.0")
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	f.discoveryIssuer = srv.URL + "/{tenantid}/v2.0"
	return f, srv.URL + "/common/v2.0", srv.URL
}

func tenantProvider(t *testing.T, f *fakeIdP, issuer string, tenants ...string) *OIDCProvider {
	t.Helper()
	return newTestProvider(t, f, func(c *OIDCConfig) { c.Issuer, c.ProviderName, c.Tenants = issuer, "", tenants })
}

func setTenantClaims(f *fakeIdP, iss, tid string, extra map[string]any) {
	c := standardIDClaims(iss, f.clientID)
	if tid != "" {
		c["tid"] = tid
	}
	maps.Copy(c, extra)
	f.claims = c
}

func TestOIDCMultiTenantIssuer(t *testing.T) {
	f, issuer, base := multiTenantIdP(t)
	setTenantClaims(f, base+"/t-111/v2.0", "t-111", nil)
	if _, err := tenantProvider(t, f, issuer).ExchangeCode(ctxBg(), "code"); err == nil || !strings.Contains(err.Error(), "discovery issuer") {
		t.Fatalf("without Tenants: %v", err)
	}
	_ = oauthVal(tenantProvider(t, f, issuer, "t-111").ExchangeCode(ctxBg(), "code"))(t)
	_ = oauthVal(tenantProvider(t, f, issuer, "*").ExchangeCode(ctxBg(), "code"))(t)
	if _, err := tenantProvider(t, f, issuer, "t-222").ExchangeCode(ctxBg(), "code"); err == nil || !strings.Contains(err.Error(), "not admitted") {
		t.Fatalf("unlisted tenant: %v", err)
	}
	for name, c := range map[string][2]string{
		"tid differs":      {base + "/t-111/v2.0", "t-999"},
		"no tid":           {base + "/t-111/v2.0", ""},
		"another host":     {"https://evil.example/t-111/v2.0", "t-111"},
		"slash in tid":     {base + "/t-1/x/v2.0", "t-1/x"},
		"query in tid":     {base + "/t-1?x/v2.0", "t-1?x"},
		"fragment in tid":  {base + "/t-1#x/v2.0", "t-1#x"},
		"open brace tid":   {base + "/t-1{x/v2.0", "t-1{x"},
		"close brace tid":  {base + "/t-1}x/v2.0", "t-1}x"},
		"the alias itself": {issuer, ""},
		"empty slot":       {base + "//v2.0", ""},
	} {
		setTenantClaims(f, c[0], c[1], nil)
		if _, err := tenantProvider(t, f, issuer, "*").ExchangeCode(ctxBg(), "code"); err == nil {
			t.Errorf("%s: token accepted", name)
		}
	}
}

func TestOIDCTenantTemplateMustFitTheIssuer(t *testing.T) {
	const common = "https://login.example/common/v2.0"
	for _, tc := range []struct {
		tpl, iss string
		want     bool
	}{
		{"https://login.example/{tenantid}/v2.0", common, true},
		{"https://login.example/{tenantid}/v2.0/", common, true},
		{"https://evil.example/{tenantid}/v2.0", common, false},
		{"https://login.example/{tenantid}/v1.0", common, false},
		{"https://login.example/{tenantid}/{tenantid}/v2.0", common, false},
		{"https://login.example/common/v2.0", common, false},
		{"https://login.example/org-{tenantid}/v2.0", common, false},
		{"https://login.example/{tenantid}v2.0", common, false},
		{"https://{tenantid}/v2.0", common, false},
		{"https://login.example/{tenantid}/v2.0", "https://login.example/a/b/v2.0", false},
		{"https://login.example/org-{tenantid}/v2.0", "https://login.example/org-common/v2.0", false},
		{"https://login.example/{tenantid}-x/v2.0", "https://login.example/common-x/v2.0", false},
		{"https://{tenantid}/v2.0", "https://common/v2.0", false},
		{"https://{tenantid}.example/v2.0", "https://common.example/v2.0", false},
	} {
		if got := tenantTemplateFits(tc.tpl, tc.iss); got != tc.want {
			t.Errorf("tenantTemplateFits(%q, %q) = %v, want %v", tc.tpl, tc.iss, got, tc.want)
		}
	}
}

func TestOIDCTenantsRefuseAnExactIssuer(t *testing.T) {
	f := newFakeIdP(t)
	setTenantClaims(f, f.issuer, "t-111", nil)
	if _, err := tenantProvider(t, f, f.issuer, "t-222").ExchangeCode(ctxBg(), "code"); err == nil || !strings.Contains(err.Error(), "{tenantid} template") {
		t.Fatalf("exact issuer with Tenants: %v", err)
	}
}

func TestOIDCTenantsAreCopied(t *testing.T) {
	f, issuer, base := multiTenantIdP(t)
	tenants := []string{"t-111"}
	p := tenantProvider(t, f, issuer, tenants...)
	tenants[0] = "t-222"
	setTenantClaims(f, base+"/t-222/v2.0", "t-222", nil)
	if _, err := p.ExchangeCode(ctxBg(), "code"); err == nil {
		t.Fatal("mutated caller slice admitted another tenant")
	}
}

func TestOIDCTenantKeyIssuerScope(t *testing.T) {
	f, issuer, base := multiTenantIdP(t)
	for name, c := range map[string]struct {
		keyIssuer string
		ok        bool
	}{
		"no issuer member":          {"", true},
		"template issuer":           {base + "/{tenantid}/v2.0", true},
		"this tenant":               {base + "/t-111/v2.0", true},
		"another tenant":            {base + "/t-999/v2.0", false},
		"another issuer's template": {"https://evil.example/{tenantid}/v2.0", false},
	} {
		f.jwksFn = func(int) []map[string]any {
			k := rsaJWKMap(f.rsaKID, &f.rsaKey.PublicKey)
			if c.keyIssuer != "" {
				k["issuer"] = c.keyIssuer
			}
			return []map[string]any{k}
		}
		setTenantClaims(f, base+"/t-111/v2.0", "t-111", nil)
		if _, err := tenantProvider(t, f, issuer, "*").ExchangeCode(ctxBg(), "code"); (err == nil) != c.ok {
			t.Errorf("%s: err=%v, want ok=%v", name, err, c.ok)
		}
	}
}

func TestOIDCMultiTenantIdentityCarriesTheTenant(t *testing.T) {
	f, issuer, base := multiTenantIdP(t)
	ids := map[string]string{}
	for _, tid := range []string{"t-111", "t-222"} {
		setTenantClaims(f, base+"/"+tid+"/v2.0", tid, nil)
		_, info := mustExchangeInfo(t, tenantProvider(t, f, issuer, "*"))
		ids[tid] = info.ID
	}
	if ids["t-111"] != "t-111/user-123" || ids["t-222"] != "t-222/user-123" {
		t.Fatalf("multi-tenant ids = %v", ids)
	}
	p := tenantProvider(t, f, issuer, "*")
	_ = oauthVal(p.ensureDiscovery(ctxBg()))(t)
	if _, err := p.FetchUserInfo(ctxBg(), "unknown-token"); err == nil {
		t.Fatal("multi-tenant sign-in from userinfo alone accepted")
	}
	if _, info := mustExchangeInfo(t, newTestProvider(t, newFakeIdP(t))); info.ID != "user-123" {
		t.Fatalf("exact issuer id: %+v", info)
	}
}

func TestOIDCMultiTenantEmailNeedsDomainProof(t *testing.T) {
	f, issuer, base := multiTenantIdP(t)
	for name, c := range map[string]struct {
		claims map[string]any
		want   bool
	}{
		"email_verified alone":        {map[string]any{"email_verified": true}, false},
		"xms_edov false":              {map[string]any{"email_verified": true, "xms_edov": false}, false},
		"xms_edov as a string":        {map[string]any{"email_verified": true, "xms_edov": "true"}, false},
		"xms_edov true":               {map[string]any{"email_verified": true, "xms_edov": true}, true},
		"signed email_verified false": {map[string]any{"email_verified": false, "xms_edov": true}, false},
		"userinfo flag only":          {map[string]any{"xms_edov": true}, false},
		"neither signed":              {map[string]any{}, false},
	} {
		setTenantClaims(f, base+"/t-111/v2.0", "t-111", c.claims)
		f.userinfo = map[string]any{"email_verified": true, "email": "alice@example.com"}
		if _, info := mustExchangeInfo(t, tenantProvider(t, f, issuer, "*")); info.EmailVerified != c.want {
			t.Errorf("%s: EmailVerified = %v, want %v", name, info.EmailVerified, c.want)
		}
	}
}

func TestOIDCTenantIdentityNeverEmailLinks(t *testing.T) {
	f, issuer, base := multiTenantIdP(t)
	setTenantClaims(f, base+"/t-111/v2.0", "t-111", map[string]any{"email_verified": true, "xms_edov": true})
	_, info := mustExchangeInfo(t, tenantProvider(t, f, issuer, "*"))
	if !info.EmailVerified {
		t.Fatalf("fixture: %+v, want verified", info)
	}
	store := newMemoryUserStore()
	owner := oauthVal(store.CreateUserNoPassword(ctxBg(), "alice@example.com", []string{"user"}))(t)
	oauthOK(t, store.MarkEmailVerified(ctxBg(), owner.GetID()))
	plugin, _ := newResolveManager(t, store)
	var collision *oauthEmailCollision
	if _, _, err := plugin.resolveOAuthUser(ctxBg(), store, info); !errors.As(err, &collision) || collision.userID != owner.GetID() {
		t.Fatalf("unlinked tenant identity: %v, want email collision", err)
	}
	oauthOK(t, store.LinkOAuth(ctxBg(), owner.GetID(), info.Provider, info.ID))
	if got, _, err := plugin.resolveOAuthUser(ctxBg(), store, info); err != nil || got.GetID() != owner.GetID() {
		t.Fatalf("linked tenant identity: %v %v", got, err)
	}
}
