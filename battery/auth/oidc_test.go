package auth

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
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
	mux.HandleFunc("/.well-known/jwks.json", func(w http.ResponseWriter, _ *http.Request) { f.serveJWKS(t, w) })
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

// ─── sessions a hosted identity service owns ─────────────────────────────────

const hostedOrigin = "https://app.example.com"

func clerkIdP(t *testing.T) (*fakeIdP, JWTSessionConfig) {
	f, now := newFakeIdP(t), time.Now().Unix()
	f.claims = map[string]any{
		"iss": f.issuer, "sub": "user_1", "sid": "sess_1", "azp": hostedOrigin, "v": 2, "sts": "active",
		"iat": now, "nbf": now - 5, "exp": now + 60, "email": "alice@example.com", "email_verified": true,
		"o": map[string]any{"id": "org_1", "rol": "admin", "slg": "acme"},
	}
	f.header = map[string]any{"cat": clerkSessionCategory}
	return f, ClerkSessions(f.issuer, hostedOrigin+"/")
}

func workOSIdP(t *testing.T) (*fakeIdP, JWTSessionConfig) {
	f, now := newFakeIdP(t), time.Now().Unix()
	f.signAlg = "ES256"
	f.claims = map[string]any{
		"iss": f.issuer, "sub": "user_1", "sid": "sess_1", "client_id": "client_1",
		"iat": now, "exp": now + 300, "email": "alice@example.com", "email_verified": true,
		"org_id": "org_1", "role": "admin", "roles": []string{"admin"},
	}
	cfg := WorkOSSessions("client_1")
	cfg.Issuer, cfg.JWKSURL = f.issuer, f.issuer+"/jwks"
	return f, cfg
}

func jwtSessions(t *testing.T, cfg JWTSessionConfig) *JWTSessions {
	t.Helper()
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = newOIDCTestHTTPClient(t)
	}
	return oauthVal(NewJWTSessions(cfg))(t)
}

// hostedVisit sends a request through the provider and the guards an app would set, inside an outer identity that
// must never leak through.
func hostedVisit(p ExternalSessionProvider, role string, opts ...reqOption) (int, context.Context) {
	bound := ctxBg()
	h := ExternalSessionMiddleware(p.Session, WithSessionLogger(nil))(RequireSession()(RequireRole(role)(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			bound = r.Context()
			w.WriteHeader(http.StatusNoContent)
		}))))
	outer := withCtx(func(ctx context.Context) context.Context {
		return handler.SetUser(ctx, &BasicUser{ID: "outer", Roles: []string{role}})
	})
	return serveReq(h, "GET", "/", nil, append([]reqOption{outer}, opts...)...).Code, bound
}

// opaqueProvider stands for a service with no signed token, which an app adapts itself.
type opaqueProvider map[string]*ExternalUser

func (p opaqueProvider) Session(r *http.Request) (ExternalSession, error) {
	user, ok := p[extractBearerToken(r)]
	if !ok {
		return ExternalSession{}, nil
	}
	return ExternalSession{ID: user.SessionID, Resolve: func(context.Context) (User, error) { return user, nil }}, nil
}

func TestExternalSessionProvidersAreInterchangeable(t *testing.T) {
	clerk, clerkCfg := clerkIdP(t)
	legacy, legacyCfg := clerkIdP(t)
	maps.DeleteFunc(legacy.claims, func(k string, _ any) bool { return k == "v" || k == "o" || k == "sts" })
	maps.Copy(legacy.claims, map[string]any{"org_id": "org_1", "org_role": "org:admin"})
	workOS, workOSCfg := workOSIdP(t)
	for _, tc := range []struct {
		name     string
		provider ExternalSessionProvider
		token    string
	}{
		{"clerk", jwtSessions(t, clerkCfg), clerk.mintIDToken(t)},
		{"clerk", jwtSessions(t, legacyCfg), legacy.mintIDToken(t)},
		{"workos", jwtSessions(t, workOSCfg), workOS.mintIDToken(t)},
		{"own", opaqueProvider{"opaque": {
			Provider: "own", Subject: "user_1", SessionID: "sess_1", Email: "alice@example.com",
			EmailVerified: true, OrganizationID: "org_1", Roles: []string{"org:admin"},
		}}, "opaque"},
	} {
		t.Run(tc.name, func(t *testing.T) { checkHostedAlice(t, tc.name, tc.provider, tc.token) })
	}
}

func checkHostedAlice(t *testing.T, service string, p ExternalSessionProvider, token string) {
	t.Helper()
	for role, want := range map[string]int{"org:admin": http.StatusNoContent, "admin": http.StatusForbidden, "org:member": http.StatusForbidden} {
		if code, _ := hostedVisit(p, role, withBearer(token)); code != want {
			t.Errorf("role %q answered %d, want %d", role, code, want)
		}
	}
	if code, _ := hostedVisit(p, "org:admin"); code != http.StatusUnauthorized {
		t.Errorf("no token answered %d", code)
	}
	_, ctx := hostedVisit(p, "org:admin", withBearer(token))
	user, ok := GetCurrentUser(ctx).(*ExternalUser)
	if !ok {
		t.Fatalf("user is %T", GetCurrentUser(ctx))
	}
	got := fmt.Sprint(user.Provider, user.GetID(), user.GetEmail(), user.EmailVerified, user.SessionID, user.OrganizationID, user.GetRoles())
	if want := fmt.Sprint(service, "user_1", "alice@example.com", true, "sess_1", "org_1", []string{"org:admin"}); got != want {
		t.Errorf("mapped %s, want %s", got, want)
	}
	if subject, ok := owner.Get(ctx); !ok || subject != "user_1" {
		t.Errorf("owner = %q, %v", subject, ok)
	}
}

// The app has no AuthManager: the hosted session alone scopes rows and opens tools.
func TestHostedSessionScopesRowsAndTools(t *testing.T) {
	f, cfg := clerkIdP(t)
	tokenOf := func(subject string) reqOption {
		f.claims["sub"], f.claims["sid"] = subject, "sess_"+subject
		return withBearer(f.mintIDToken(t))
	}
	alice, bob, nobody := tokenOf("user_1"), tokenOf("user_2"), withBearer("")
	db := oauthVal(sql.Open("sqlite3", filepath.Join(t.TempDir(), "hosted.db")))(t)
	t.Cleanup(func() { db.Close() })
	app := framework.NewApp(framework.WithDB(db), framework.WithoutDefaultMiddleware(), framework.WithMCP())
	app.Use(router.Middleware(ExternalSessionMiddleware(jwtSessions(t, cfg).Session)))
	app.Entity("notes", entity.EntityConfig{
		Fields:   []schema.Field{{Name: "owner_id", Type: schema.String}, {Name: "title", Type: schema.String}},
		Scope:    &entity.ScopeConfig{OwnerField: "owner_id"},
		Exposure: &entity.ExposureConfig{MCP: true},
	}.WithTimestamps(false))
	if err := framework.AutoMigrate(db, app.Registry); err != nil {
		t.Fatal(err)
	}
	if err := app.MCP.RegisterTool("whoami", "names the caller", map[string]any{"type": "object"},
		mcp.Gated(MCPRole("org:admin"), func(ctx context.Context, _ map[string]any) (any, error) {
			return GetCurrentUser(ctx).GetID(), nil
		})); err != nil {
		t.Fatal(err)
	}
	h := oauthVal(app.Prepare(ctxBg()))(t)
	call := func(tool string, who reqOption) string {
		return serveJSON(h, "POST", "/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+tool+`","arguments":{}}}`, who).Body.String()
	}
	if rec := serveJSON(h, "POST", "/notes", `{"title":"plans"}`, alice); rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), "user_1") {
		t.Fatalf("alice's note: %d %s", rec.Code, rec.Body)
	}
	if rec := serveJSON(h, "POST", "/notes", `{"title":"plans"}`, nobody); rec.Code < 400 {
		t.Errorf("a visitor wrote a note: %d", rec.Code)
	}
	for _, tc := range []struct {
		name   string
		who    reqOption
		notes  bool
		caller string
	}{{"alice", alice, true, "user_1"}, {"bob", bob, false, "user_2"}, {"nobody", nobody, false, ""}} {
		if got := serveReq(h, "GET", "/notes", nil, tc.who).Body.String(); strings.Contains(got, "plans") != tc.notes {
			t.Errorf("%s listed %s", tc.name, got)
		}
		if got := call("notes_list", tc.who); strings.Contains(got, "plans") != tc.notes {
			t.Errorf("%s listed %s over MCP", tc.name, got)
		}
		if got := call("whoami", tc.who); strings.Contains(got, "user_") != (tc.caller != "") || !strings.Contains(got, tc.caller) {
			t.Errorf("%s is %s over MCP", tc.name, got)
		}
	}
}

func TestJWTSessionRefusals(t *testing.T) {
	other := mustRSAKey(t, 2048)
	set := func(key string, value any) func(*testing.T, *fakeIdP, *JWTSessionConfig) {
		return func(_ *testing.T, f *fakeIdP, _ *JWTSessionConfig) {
			if value == nil {
				delete(f.claims, key)
				return
			}
			f.claims[key] = value
		}
	}
	at := func(d time.Duration) int64 { return time.Now().Add(d).Unix() }
	signedByOther := func(t *testing.T, f *fakeIdP, _ *JWTSessionConfig) {
		f.sign = func(in []byte) []byte { return signRS256(t, other, in) }
	}
	for _, tc := range []struct {
		name string
		mod  func(*testing.T, *fakeIdP, *JWTSessionConfig)
	}{
		{"wrong issuer", set("iss", "https://clerk.other.example")},
		{"no issuer", set("iss", nil)},
		{"other party", set("azp", "https://evil.example.com")},
		{"no party", set("azp", nil)},
		{"expired", set("exp", at(-time.Minute))},
		{"no expiry", set("exp", nil)},
		{"expiry is text", set("exp", "tomorrow")},
		{"not valid yet", set("nbf", at(time.Minute))},
		{"issued in the future", set("iat", at(time.Minute))},
		{"no subject", set("sub", nil)},
		{"no session", set("sid", nil)},
		{"pending session", set("sts", "pending")},
		{"an audience nobody configured", set("aud", "https://api.example.com")},
		{"wrong audience", func(_ *testing.T, f *fakeIdP, c *JWTSessionConfig) {
			c.Audiences, f.claims["aud"] = []string{"mine"}, []string{"theirs"}
		}},
		{"no audience", func(_ *testing.T, _ *fakeIdP, c *JWTSessionConfig) { c.Audiences = []string{"mine"} }},
		{"our audience for another party", func(_ *testing.T, f *fakeIdP, c *JWTSessionConfig) {
			c.Audiences, f.claims["aud"], f.claims["azp"] = []string{"mine"}, "mine", "https://sibling.example.com"
		}},
		{"larger than a header should be", func(_ *testing.T, f *fakeIdP, _ *JWTSessionConfig) {
			f.claims["pad"] = strings.Repeat("x", maxSessionToken)
		}},
		{"another kind of clerk token", func(_ *testing.T, f *fakeIdP, _ *JWTSessionConfig) { f.header["cat"] = "cl_B7d4PD222AAA" }},
		{"alg none", func(_ *testing.T, f *fakeIdP, _ *JWTSessionConfig) {
			f.header["alg"], f.sign = "none", func([]byte) []byte { return nil }
		}},
		{"HMAC keyed with the public key", func(_ *testing.T, f *fakeIdP, _ *JWTSessionConfig) {
			f.header["alg"] = "HS256"
			f.sign = func(in []byte) []byte {
				mac := hmac.New(sha256.New, f.rsaKey.PublicKey.N.Bytes())
				mac.Write(in)
				return mac.Sum(nil)
			}
		}},
		{"key of another type", func(_ *testing.T, f *fakeIdP, _ *JWTSessionConfig) { f.header["kid"] = f.ecKID }},
		{"unknown kid", func(_ *testing.T, f *fakeIdP, _ *JWTSessionConfig) { f.header["kid"] = "gone" }},
		{"another clerk instance", func(t *testing.T, f *fakeIdP, c *JWTSessionConfig) {
			signedByOther(t, f, c)
			f.header["kid"], f.claims["iss"] = "ins_other", "https://other.clerk.accounts.dev"
		}},
		{"another clerk instance under our names", signedByOther},
		{"changed after signing", func(t *testing.T, f *fakeIdP, _ *JWTSessionConfig) {
			f.transform = func(tok string) string {
				parts := strings.Split(tok, ".")
				f.claims["sub"] = "user_2"
				return parts[0] + "." + b64u(mustJSONMarshal(t, f.claims)) + "." + parts[2]
			}
		}},
		{"not a token", func(_ *testing.T, f *fakeIdP, _ *JWTSessionConfig) {
			f.transform = func(string) string { return "gfsk_abc" }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, cfg := clerkIdP(t)
			if code, _ := hostedVisit(jwtSessions(t, cfg), "org:admin", withBearer(f.mintIDToken(t))); code != http.StatusNoContent {
				t.Fatalf("the untouched token answered %d", code)
			}
			tc.mod(t, f, &cfg)
			if code, _ := hostedVisit(jwtSessions(t, cfg), "org:admin", withBearer(f.mintIDToken(t))); code != http.StatusUnauthorized {
				t.Errorf("answered %d, want 401", code)
			}
		})
	}
}

func TestJWTSessionAudienceAndSkew(t *testing.T) {
	f, cfg := clerkIdP(t)
	cfg.Audiences = []string{"mine"}
	f.claims["aud"], f.claims["exp"] = []string{"theirs", "mine"}, time.Now().Add(-3*time.Second).Unix()
	if code, _ := hostedVisit(jwtSessions(t, cfg), "org:admin", withBearer(f.mintIDToken(t))); code != http.StatusNoContent {
		t.Errorf("a token 3s past its expiry answered %d inside the default skew", code)
	}
	cfg.ClockSkew = time.Second
	if code, _ := hostedVisit(jwtSessions(t, cfg), "org:admin", withBearer(f.mintIDToken(t))); code != http.StatusUnauthorized {
		t.Errorf("a token 3s past its expiry answered %d with a skew of 1s", code)
	}
}

func TestJWTSessionTokenPlaces(t *testing.T) {
	f, cfg := clerkIdP(t)
	cfg.Cookies = append(cfg.Cookies, "__session_abcd1234")
	good, bad := f.mintIDToken(t), "a.b.c"
	cookie := func(name, value string) reqOption { return withCookie(&http.Cookie{Name: name, Value: value}) }
	custom := cfg
	custom.Header = "X-Identity-Token"
	for _, tc := range []struct {
		name string
		cfg  JWTSessionConfig
		want int
		opts []reqOption
	}{
		{"cookie", cfg, 204, []reqOption{cookie("__session", good)}},
		{"second cookie of the same name", cfg, 204, []reqOption{cookie("__session", bad), cookie("__session", good)}},
		{"cookie with the instance suffix", cfg, 204, []reqOption{cookie("__session_abcd1234", good)}},
		{"another cookie", cfg, 401, []reqOption{cookie("session", good)}},
		{"a refused bearer never falls back to the cookie", cfg, 401, []reqOption{withBearer(bad), cookie("__session", good)}},
		{"basic auth is no session token", cfg, 204, []reqOption{func(r *http.Request) { r.SetBasicAuth("u", "p") }, cookie("__session", good)}},
		{"bare token in a named header", custom, 204, []reqOption{func(r *http.Request) { r.Header.Set("X-Identity-Token", good) }}},
		{"authorization when another header is named", custom, 401, []reqOption{withBearer(good)}},
	} {
		if code, _ := hostedVisit(jwtSessions(t, tc.cfg), "org:admin", tc.opts...); code != tc.want {
			t.Errorf("%s: answered %d, want %d", tc.name, code, tc.want)
		}
	}
}

// clockedSessions gives the provider a clock the returned func moves forward.
func clockedSessions(t *testing.T, cfg JWTSessionConfig) (*JWTSessions, func(time.Duration)) {
	t.Helper()
	s := jwtSessions(t, cfg)
	var offset atomic.Int64
	s.keys.now = func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
	return s, func(d time.Duration) { offset.Add(int64(d)) }
}

func TestJWTSessionKeyRotation(t *testing.T) {
	next := mustRSAKey(t, 2048)
	for name, newTokenSeen := range map[string]bool{"a new token brings the new key": true, "nobody signs in after the rotation": false} {
		t.Run(name, func(t *testing.T) {
			f, cfg := clerkIdP(t)
			f.claims["exp"] = time.Now().Add(time.Hour).Unix()
			s, advance := clockedSessions(t, cfg)
			visit := func(step, token string, want int) context.Context {
				t.Helper()
				code, ctx := hostedVisit(s, "org:admin", withBearer(token))
				if code != want {
					t.Errorf("%s answered %d, want %d", step, code, want)
				}
				return ctx
			}
			before := f.mintIDToken(t)
			stream := visit("token before the rotation", before, http.StatusNoContent)
			f.rsaKey, f.rsaKID = next, "rsa-2"
			if newTokenSeen {
				advance(requestRefetchGap)
				visit("token of the new key", f.mintIDToken(t), http.StatusNoContent)
			} else {
				advance(defaultSessionJWKSTTL)
			}
			visit("token of the rotated-out key", before, http.StatusUnauthorized)
			if _, ok := handler.RecheckPrincipal(stream); ok {
				t.Error("a stream outlived the key of its token")
			}
		})
	}
}

// Any visitor can send a token, so a made-up kid must not make the app call the provider each time.
func TestJWTSessionKeyFetchesAreBounded(t *testing.T) {
	f, cfg := clerkIdP(t)
	s, advance := clockedSessions(t, cfg)
	good := f.mintIDToken(t)
	flood := func() {
		var wg sync.WaitGroup
		for i := range 40 {
			f.header["kid"] = fmt.Sprintf("made-up-%d", i)
			token := f.mintIDToken(t)
			wg.Go(func() { _, _ = hostedVisit(s, "org:admin", withBearer(token)) })
		}
		wg.Wait()
	}
	if code, _ := hostedVisit(s, "org:admin", withBearer(good)); code != http.StatusNoContent {
		t.Fatalf("good token answered %d", code)
	}
	flood()
	if n := f.jwksHit.Load(); n != 1 {
		t.Errorf("%d fetches right after the first, want 1", n)
	}
	advance(requestRefetchGap)
	flood()
	if n := f.jwksHit.Load(); n != 2 {
		t.Errorf("%d fetches after the gap, want 2", n)
	}
}

func TestJWTSessionKeyOutage(t *testing.T) {
	f, cfg := clerkIdP(t)
	f.claims["exp"] = time.Now().Add(24 * time.Hour).Unix()
	keys := f.defaultJWKS()
	var down atomic.Bool
	down.Store(true)
	f.jwksFn = func(int) []map[string]any {
		if down.Load() {
			return nil
		}
		return keys
	}
	s, advance := clockedSessions(t, cfg)
	good := f.mintIDToken(t)
	f.header["kid"] = "rsa-2"
	unknown := f.mintIDToken(t)
	check := func(step, token string, want int) {
		t.Helper()
		if code, _ := hostedVisit(s, "org:admin", withBearer(token)); code != want {
			t.Errorf("%s: answered %d, want %d", step, code, want)
		}
	}
	check("no keys yet", good, http.StatusServiceUnavailable)
	check("asked again at once", good, http.StatusServiceUnavailable)
	if n := f.jwksHit.Load(); n != 1 {
		t.Errorf("%d fetches while the provider is down, want 1", n)
	}
	down.Store(false)
	advance(jwksColdRetryBackoff)
	check("provider back", good, http.StatusNoContent)
	down.Store(true)
	advance(defaultSessionJWKSTTL)
	check("known key through a short outage", good, http.StatusNoContent)
	check("a key the outage hides", unknown, http.StatusServiceUnavailable)
	advance(jwksMaxStale + time.Second)
	check("known key through a long outage", good, http.StatusServiceUnavailable)
	down.Store(false)
	check("no fetch right after a failed one", good, http.StatusServiceUnavailable)
	advance(jwksColdRetryBackoff)
	check("provider back after a long outage", good, http.StatusNoContent)
	if _, err := (*JWTSessions)(nil).Session(httptest.NewRequest("GET", "/", nil)); err == nil {
		t.Error("a provider that was never built resolved a request")
	}
}

func TestJWTSessionOldTokensCostNoFetch(t *testing.T) {
	for claim, value := range map[string]any{"exp": 1, "iss": "https://clerk.other.example"} {
		f, cfg := clerkIdP(t)
		f.claims[claim] = value
		if code, _ := hostedVisit(jwtSessions(t, cfg), "org:admin", withBearer(f.mintIDToken(t))); code != http.StatusUnauthorized || f.jwksHit.Load() != 0 {
			t.Errorf("%s: answered %d after %d fetches", claim, code, f.jwksHit.Load())
		}
	}
}

// slowKeys holds the next key fetch until release; entered waits for that fetch to begin.
func slowKeys(t *testing.T, f *fakeIdP) (entered, release func()) {
	began, held, keys := make(chan struct{}, 8), make(chan struct{}), f.defaultJWKS()
	f.jwksFn = func(int) []map[string]any {
		began <- struct{}{}
		<-held
		return keys
	}
	release = sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)
	return func() {
		t.Helper()
		select {
		case <-began:
		case <-time.After(5 * time.Second):
			t.Fatal("no key fetch began")
		}
	}, release
}

// A slow provider must not hold up the people whose key is known.
func TestJWTSessionKnownKeyWaitsForNoRefresh(t *testing.T) {
	f, cfg := clerkIdP(t)
	f.claims["exp"] = time.Now().Add(time.Hour).Unix()
	s, advance := clockedSessions(t, cfg)
	token := withBearer(f.mintIDToken(t))
	_, _ = hostedVisit(s, "org:admin", token)
	entered, release := slowKeys(t, f)
	advance(defaultSessionJWKSTTL)
	answers := make(chan int, 2)
	visit := func() { code, _ := hostedVisit(s, "org:admin", token); answers <- code }
	go visit()
	entered()
	go visit()
	for range 2 {
		select {
		case code := <-answers:
			if code != http.StatusNoContent {
				t.Errorf("answered %d during the refresh", code)
			}
		case <-time.After(jwksRequestTimeout / 2):
			t.Fatal("waited for the refresh")
		}
	}
	release()
	if err := s.keys.awaitInFlight(ctxBg()); err != nil {
		t.Fatal(err)
	}
	if _, _, due := s.keys.heldKey(f.rsaKID); due {
		t.Error("the refresh nobody waited for was lost")
	}
}

type jwksTransport func(*http.Request) (*http.Response, error)

func (f jwksTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestJWTSessionKeyFetchStaysOnItsURL(t *testing.T) {
	f, cfg := clerkIdP(t)
	var asked []string
	cfg.HTTPClient = &http.Client{Transport: jwksTransport(func(r *http.Request) (*http.Response, error) {
		asked = append(asked, r.URL.String())
		if _, bounded := r.Context().Deadline(); !bounded {
			t.Error("the fetch has no deadline")
		}
		return &http.Response{
			StatusCode: http.StatusFound, Header: http.Header{"Location": {"https://elsewhere.example.com/jwks"}}, Body: http.NoBody, Request: r,
		}, nil
	})}
	code, _ := hostedVisit(jwtSessions(t, cfg), "org:admin", withBearer(f.mintIDToken(t)))
	if code != http.StatusServiceUnavailable || !slices.Equal(asked, []string{cfg.JWKSURL}) {
		t.Errorf("answered %d after asking %q", code, asked)
	}
}

// The fetch runs outside the request, where nothing else would catch a panic.
func TestJWTSessionKeyFetchPanicIsAnOutage(t *testing.T) {
	f, cfg := clerkIdP(t)
	var out bytes.Buffer
	var asked atomic.Int32
	cfg.Logger = slog.New(slog.NewTextHandler(&out, nil))
	cfg.HTTPClient = &http.Client{Transport: jwksTransport(func(*http.Request) (*http.Response, error) {
		asked.Add(1)
		panic("broken transport")
	})}
	s, advance := clockedSessions(t, cfg)
	for want := range int32(2) {
		_, err := s.Verify(ctxBg(), f.mintIDToken(t))
		if err == nil || errors.Is(err, ErrSessionTokenRefused) || strings.Contains(err.Error(), "broken transport") {
			t.Errorf("Verify returned %v", err)
		}
		if n := asked.Load(); n != want+1 {
			t.Errorf("%d fetches, want %d", n, want+1)
		}
		advance(jwksColdRetryBackoff)
	}
	if n := strings.Count(out.String(), "broken transport"); n != 2 {
		t.Errorf("two panics logged %d times in %s", n, out.String())
	}
}

// Known keys hide an outage from the visitors, so the operator has to hear of it before they run out.
func TestJWTSessionWarnsOfAFailedRefresh(t *testing.T) {
	f, cfg := clerkIdP(t)
	f.claims["exp"] = time.Now().Add(time.Hour).Unix()
	var out bytes.Buffer
	cfg.Logger = slog.New(slog.NewTextHandler(&out, nil))
	s, advance := clockedSessions(t, cfg)
	token := withBearer(f.mintIDToken(t))
	_, _ = hostedVisit(s, "org:admin", token)
	f.jwksFn = func(int) []map[string]any { return nil }
	advance(defaultSessionJWKSTTL)
	for range 3 {
		if code, _ := hostedVisit(s, "org:admin", token); code != http.StatusNoContent {
			t.Errorf("answered %d", code)
		}
	}
	if err := s.keys.awaitInFlight(ctxBg()); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(out.String(), "level=WARN"); n != 1 || strings.Contains(out.String(), "user_1") {
		t.Errorf("%d warnings for one failed refresh: %s", n, out.String())
	}
}

// A key can reach the end of its stale time while its refresh is still under way: nobody can tell then.
func TestJWTSessionKeyRunsOutDuringTheRefresh(t *testing.T) {
	f, cfg := clerkIdP(t)
	f.claims["exp"] = time.Now().Add(24 * time.Hour).Unix()
	s, advance := clockedSessions(t, cfg)
	token := withBearer(f.mintIDToken(t))
	_, _ = hostedVisit(s, "org:admin", token)
	entered, _ := slowKeys(t, f)
	advance(defaultSessionJWKSTTL + jwksMaxStale - time.Minute)
	answer := make(chan int, 1)
	go func() { code, _ := hostedVisit(s, "org:admin", token); answer <- code }()
	entered()
	advance(2 * time.Minute)
	if code := <-answer; code != http.StatusServiceUnavailable {
		t.Errorf("answered %d, want 503", code)
	}
}

func TestJWTSessionKeyFetchOutlivesItsVisitor(t *testing.T) {
	f, cfg := clerkIdP(t)
	s, token := jwtSessions(t, cfg), withBearer(f.mintIDToken(t))
	entered, release := slowKeys(t, f)
	ctx, hangUp := context.WithCancel(ctxBg())
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		_, _ = hostedVisit(s, "org:admin", token, func(r *http.Request) { *r = *r.WithContext(ctx) })
	}()
	entered()
	hangUp()
	release()
	<-gone
	if code, _ := hostedVisit(s, "org:admin", token); code != http.StatusNoContent || f.jwksHit.Load() != 1 {
		t.Errorf("the next visitor got %d after %d fetches, want 204 after 1", code, f.jwksHit.Load())
	}
}

func TestJWTSessionLogsWhyNotWhat(t *testing.T) {
	for _, tc := range []struct {
		name string
		mod  func(*fakeIdP)
		want []string
	}{
		{"expired", func(f *fakeIdP) { delete(f.claims, "exp") }, []string{"level=DEBUG", "exp"}},
		{"another app", func(f *fakeIdP) { f.claims["azp"] = "https://sibling.example.com" }, []string{"level=WARN", "azp"}},
		{"still choosing an organization", func(f *fakeIdP) { f.claims["sts"] = "pending" }, []string{"level=DEBUG", "sts"}},
		{"no keys", func(f *fakeIdP) { f.jwksFn = func(int) []map[string]any { return nil } }, []string{"level=WARN", "no usable"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, cfg := clerkIdP(t)
			var out bytes.Buffer
			cfg.Logger = slog.New(slog.NewTextHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug}))
			tc.mod(f)
			token := f.mintIDToken(t)
			_, _ = hostedVisit(jwtSessions(t, cfg), "org:admin", withBearer(token))
			for _, want := range tc.want {
				if !strings.Contains(out.String(), want) {
					t.Errorf("%q is not in %q", want, out.String())
				}
			}
			for _, secret := range []string{token, "sess_1", "user_1", "alice", "sibling"} {
				if strings.Contains(out.String(), secret) {
					t.Errorf("logged %q in %q", secret, out.String())
				}
			}
		})
	}
}

func TestJWTSessionIDNamesOneSignIn(t *testing.T) {
	f, cfg := clerkIdP(t)
	idOf := func(sid string) string {
		f.claims["sid"] = sid
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Authorization", "Bearer "+f.mintIDToken(t))
		return oauthVal(jwtSessions(t, cfg).Session(r))(t).ID
	}
	if a, b := idOf("sess_1"), idOf("sess_2"); a == b || a != idOf("sess_1") || !strings.Contains(a, f.issuer) {
		t.Errorf("IDs %q and %q", a, b)
	}
}

// The keys can take longer to come than the token has left.
func TestJWTSessionExpiresDuringTheKeyFetch(t *testing.T) {
	f, cfg := clerkIdP(t)
	s, advance := clockedSessions(t, cfg)
	keys := f.defaultJWKS()
	f.jwksFn = func(int) []map[string]any {
		advance(2 * time.Minute)
		return keys
	}
	if user, err := s.Verify(ctxBg(), f.mintIDToken(t)); user != nil || !errors.Is(err, ErrSessionTokenRefused) {
		t.Errorf("a token that expired during the fetch: %+v, %v", user, err)
	}
}

func TestJWTSessionVerifyTakesABareToken(t *testing.T) {
	f, cfg := clerkIdP(t)
	cfg.MapUser = func(context.Context, *ExternalUser) (User, error) { return nil, errors.New("Verify asks no hook") }
	s, good := jwtSessions(t, cfg), f.mintIDToken(t)
	if user, err := s.Verify(ctxBg(), good); err != nil || user.Subject != "user_1" || user.SessionID != "sess_1" {
		t.Errorf("good token: %+v, %v", user, err)
	}
	f.claims["azp"] = "https://evil.example.com"
	for _, token := range []string{"", "nonsense", f.mintIDToken(t)} {
		if user, err := s.Verify(ctxBg(), token); user != nil || !errors.Is(err, ErrSessionTokenRefused) {
			t.Errorf("refused token: %+v, %v", user, err)
		}
	}
	f.jwksFn = func(int) []map[string]any { return nil }
	for name, s := range map[string]*JWTSessions{"no keys": jwtSessions(t, cfg), "never built": nil} {
		if user, err := s.Verify(ctxBg(), good); user != nil || err == nil || errors.Is(err, ErrSessionTokenRefused) {
			t.Errorf("%s: %+v, %v", name, user, err)
		}
	}
}

func TestOrgRolesNeedTheirOrganization(t *testing.T) {
	for name, read := range map[string]func(map[string]any, *ExternalUser){"clerk": readClerkClaims, "workos": readWorkOSClaims} {
		user := &ExternalUser{}
		read(map[string]any{"roles": []any{"admin"}, "role": "admin", "org_role": "org:admin", "o": map[string]any{"rol": "admin"}}, user)
		if len(user.Roles) != 0 {
			t.Errorf("%s gave roles %q without an organization", name, user.Roles)
		}
	}
}

func TestJWTSessionMapUser(t *testing.T) {
	f, cfg := clerkIdP(t)
	var mapped User = &BasicUser{ID: "local-7", Roles: []string{"editor"}}
	var mapErr error
	cfg.MapUser = func(_ context.Context, u *ExternalUser) (User, error) {
		if u.Issuer != f.issuer || u.Subject != "user_1" || u.Claims["sts"] != "active" {
			t.Errorf("hook got %+v", u)
		}
		return mapped, mapErr
	}
	s, advance := clockedSessions(t, cfg)
	token := withBearer(f.mintIDToken(t))
	code, ctx := hostedVisit(s, "editor", token)
	if code != http.StatusNoContent || GetCurrentUser(ctx) != mapped {
		t.Fatalf("answered %d for %v", code, GetCurrentUser(ctx))
	}
	if _, ok := handler.RecheckPrincipal(ctx); !ok {
		t.Error("a live session lost its stream")
	}
	mapped = nil
	if _, ok := handler.RecheckPrincipal(ctx); ok {
		t.Error("a removed account kept its stream")
	}
	if code, _ := hostedVisit(s, "editor", token); code != http.StatusUnauthorized {
		t.Errorf("a user the app no longer knows answered %d", code)
	}
	mapErr = errors.New("database is down")
	if code, _ := hostedVisit(s, "editor", token); code != http.StatusServiceUnavailable {
		t.Errorf("a failing hook answered %d", code)
	}
	mapped, mapErr = &BasicUser{ID: "local-7"}, nil
	advance(2 * time.Minute)
	if _, ok := handler.RecheckPrincipal(ctx); ok {
		t.Error("an expired token kept its stream")
	}
}

func TestJWTSessionConfigFailsClosed(t *testing.T) {
	clerk := func(mod func(*JWTSessionConfig)) JWTSessionConfig {
		cfg := ClerkSessions("https://clerk.example.com", hostedOrigin)
		mod(&cfg)
		return cfg
	}
	for name, cfg := range map[string]JWTSessionConfig{
		"zero":                     {},
		"clerk without a URL":      ClerkSessions("", hostedOrigin),
		"clerk without an origin":  ClerkSessions("https://clerk.example.com"),
		"clerk with an unset env":  ClerkSessions("https://clerk.example.com", ""),
		"workos without a client":  WorkOSSessions(""),
		"no issuer":                clerk(func(c *JWTSessionConfig) { c.Issuer = "" }),
		"plain http issuer":        clerk(func(c *JWTSessionConfig) { c.Issuer = "http://clerk.example.com" }),
		"no JWKS URL":              clerk(func(c *JWTSessionConfig) { c.JWKSURL = "" }),
		"plain http JWKS URL":      clerk(func(c *JWTSessionConfig) { c.JWKSURL = "http://localhost/jwks" }),
		"no audience and no party": clerk(func(c *JWTSessionConfig) { c.AuthorizedParties = nil }),
		"blank audience":           clerk(func(c *JWTSessionConfig) { c.Audiences = []string{" "} }),
		"nowhere to read a token":  clerk(func(c *JWTSessionConfig) { c.Cookies, c.Header = nil, "" }),
		"blank cookie name":        clerk(func(c *JWTSessionConfig) { c.Cookies = []string{""} }),
		"negative skew":            clerk(func(c *JWTSessionConfig) { c.ClockSkew = -time.Second }),
	} {
		if s, err := NewJWTSessions(cfg); err == nil || s != nil {
			t.Errorf("%s: NewJWTSessions = %v, %v", name, s, err)
		}
	}
	for _, cfg := range []JWTSessionConfig{ClerkSessions("https://clerk.example.com/", hostedOrigin), WorkOSSessions("client_1")} {
		if _, err := NewJWTSessions(cfg); err != nil {
			t.Errorf("%s preset: %v", cfg.Provider, err)
		}
	}
	if got := WorkOSSessions("client_1"); got.Issuer != "https://api.workos.com/user_management/client_1" || got.JWKSURL != "https://api.workos.com/sso/jwks/client_1" {
		t.Errorf("workos preset %+v", got)
	}
	if got := ClerkSessions("https://clerk.example.com/", hostedOrigin); got.JWKSURL != "https://clerk.example.com/.well-known/jwks.json" {
		t.Errorf("clerk preset %+v", got)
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

type codeSender struct {
	email, code string
	sent        int
}

func (s *codeSender) SendSignInCode(_ context.Context, email, code string) error {
	s.email, s.code = email, code
	s.sent++
	return nil
}

// newRequiredFixture is the passkey fixture on an app whose RequiredFor names u-alice and not u-bob.
func newRequiredFixture(t *testing.T, rpID, origin string) (*passkeyFixture, *codeSender) {
	t.Helper()
	f := newPasskeyFixtureFor(t, rpID, origin)
	f.sink, f.mail, f.notices = &recordingSink{}, &stubEmailSender{}, &stubEmailSender{}
	f.mgr = New(AuthConfig{JWTSecret: "test-secret", AllowInMemoryStores: true, SessionTTL: time.Hour, SessionCookie: "session_id",
		MailAddressRateLimit: &RateLimiterConfig{MaxAttempts: 1000, Window: time.Minute, BlockDuration: time.Minute},
		UserStore:            f.mgr.UserStore(), AuditSink: f.sink})
	f.pk = NewPasskeyPlugin(PasskeyConfig{NoticeSender: f.notices, RPID: rpID, Origins: []string{origin}, OnSuccessURL: "/app", TwoFactorURL: "/step",
		RequiredFor: func(_ context.Context, userID string) (bool, error) { return userID == "u-alice", nil }})
	f.twofa = nil
	codes := &codeSender{}
	f.mgr.Use(NewCorePlugin().WithTwoFactorURL("/step"))
	f.mgr.Use(NewEmailCodePlugin(EmailCodeConfig{EmailSender: codes, TwoFactorURL: "/step"}))
	f.mgr.Use(f.pk)
	f.mgr.Use(NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "https://example.com", EmailSender: f.mail}))
	if err := f.mgr.Init(nil); err != nil {
		t.Fatalf("Init: %v", err)
	}
	pk := f.pk
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = pk.OnStop(ctx)
	})
	f.r = router.New()
	f.mgr.RegisterRoutes(f.r)
	return f, codes
}

func required(t *testing.T) *passkeyFixture {
	f, _ := newRequiredFixture(t, "example.com", "https://example.com")
	return f
}

func (f *passkeyFixture) stored(t *testing.T, token string) *Session {
	t.Helper()
	sess, err := f.mgr.SessionStore().Get(context.Background(), token)
	if err != nil {
		t.Fatalf("session %q: %v", token, err)
	}
	return sess
}

// add runs both halves of a registration as the session cookie names.
func (f *passkeyFixture) add(t *testing.T, cookie, query string) (*fakeAuthenticator, *httptest.ResponseRecorder) {
	t.Helper()
	a := newFakeAuthenticator(t, coseAlgES256)
	ch := challengeOf(t, f.do(t, "POST", "/passkey/register/options", cookie, nil))
	return a, f.do(t, "POST", "/passkey/register"+query, cookie, registerBody(a, ch))
}

// The first passkey finishes the sign-in that waited for one, and every
// later sign-in waits for it, whatever proved the mailbox.
func TestPasskeyRequiredHoldsEverySignIn(t *testing.T) {
	f := required(t)
	held := f.session(t, "u-alice")
	if !f.stored(t, held).PendingTwoFactor {
		t.Fatal("alice signed in without a passkey")
	}
	if bob := f.session(t, "u-bob"); f.stored(t, bob).PendingTwoFactor {
		t.Error("RequiredFor does not name bob, and he waits for a passkey")
	}

	a, w := f.add(t, held, "?next=/work/7")
	if w.Code != http.StatusCreated || !strings.Contains(w.Body.String(), `"redirect":"/work/7"`) {
		t.Fatalf("first passkey: %d %s", w.Code, w.Body)
	}
	full := passkeySessionCookie(w)
	if s := f.stored(t, full); s.PendingTwoFactor || !s.TwoFactorVerified || s.UserID != "u-alice" {
		t.Fatalf("after the first passkey: %+v", s)
	}
	if _, err := f.mgr.SessionStore().Get(context.Background(), held); !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("the held session outlived the sign-in it became: %v", err)
	}
	if w := f.do(t, "GET", "/passkey/list", full, nil); w.Code != http.StatusOK {
		t.Errorf("the released session cannot manage passkeys: %d", w.Code)
	}

	again := f.session(t, "u-alice")
	if !f.stored(t, again).PendingTwoFactor {
		t.Fatal("a later sign-in went without the passkey")
	}
	ch := challengeOf(t, f.do(t, "POST", "/passkey/login/options", again, nil))
	in := f.do(t, "POST", "/passkey/login?next=/work/8", again, loginBody(a, ch, "u-alice"))
	if in.Code != http.StatusOK || !strings.Contains(in.Body.String(), `"redirect":"/work/8"`) || strings.Contains(in.Body.String(), "two_factor_required") {
		t.Fatalf("passkey sign-in: %d %s", in.Code, in.Body)
	}
	if s := f.stored(t, passkeySessionCookie(in)); s.PendingTwoFactor || !s.TwoFactorVerified {
		t.Errorf("a passkey left the sign-in waiting: %+v", s)
	}
	if _, err := f.mgr.SessionStore().Get(context.Background(), again); !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("the held session outlived the passkey sign-in: %v", err)
	}
}

// The page that finishes a sign-in asks which button to show.
func TestPasskeyWaiting(t *testing.T) {
	f := required(t)
	ask := func(cookie, who string, first bool) {
		t.Helper()
		r := httptest.NewRequest("GET", "/step", nil)
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: "session_id", Value: cookie})
		}
		if got, isFirst, err := f.pk.Waiting(r); err != nil || got != who || isFirst != first {
			t.Errorf("Waiting = %q %v %v, want %q %v", got, isFirst, err, who, first)
		}
	}
	held := f.session(t, "u-alice")
	ask("", "", false)
	ask(held, "u-alice", true)
	ask(f.session(t, "u-bob"), "", false)
	_, w := f.add(t, held, "")
	ask(passkeySessionCookie(w), "", false)
	ask(f.session(t, "u-alice"), "u-alice", false)
}

// A mailbox alone adds no second passkey, however the request is shaped.
func TestPasskeyRequiredMailboxCannotAddAnother(t *testing.T) {
	f := required(t)
	early, race := f.session(t, "u-alice"), f.session(t, "u-alice")
	// Its challenge is from before the first passkey, its answer from after.
	b := newFakeAuthenticator(t, coseAlgES256)
	ch := challengeOf(t, f.do(t, "POST", "/passkey/register/options", race, nil))
	if w := f.do(t, "POST", "/passkey/register/options", early, map[string]bool{"conditional": true}); w.Code != http.StatusForbidden {
		t.Errorf("a silent create stood in for the second step: %d %s", w.Code, w.Body)
	}
	if _, w := f.add(t, early, ""); w.Code != http.StatusCreated {
		t.Fatalf("first passkey: %d %s", w.Code, w.Body)
	}
	if w := f.do(t, "POST", "/passkey/register", race, registerBody(b, ch)); w.Code != http.StatusForbidden || passkeySessionCookie(w) != "" {
		t.Errorf("a second mailbox session added a passkey: %d %s", w.Code, w.Body)
	}
	held := f.session(t, "u-alice")
	for _, call := range []struct{ method, path string }{{"POST", "/passkey/register/options"}, {"GET", "/passkey/list"}, {"POST", "/passkey/reauth/options"},
		{"POST", "/passkey/rename"}, {"POST", "/passkey/delete"}} {
		if w := f.do(t, call.method, call.path, held, map[string]string{"id": "AQID", "name": "x"}); w.Code != http.StatusForbidden {
			t.Errorf("held session, %s: %d %s", call.path, w.Code, w.Body)
		}
	}
	if creds, _ := f.pk.store.ListPasskeys(context.Background(), "u-alice"); len(creds) != 1 {
		t.Errorf("%d passkeys, want 1", len(creds))
	}
}

// Of two first passkeys added at once one is stored, whichever handler got further.
func TestPasskeyRequiredFirstIsOne(t *testing.T) {
	f := required(t)
	var wg sync.WaitGroup
	codes := make([]int, 6)
	adds := make([]func(), len(codes))
	for i := range codes {
		held := f.session(t, "u-alice")
		a := newFakeAuthenticator(t, coseAlgES256)
		ch := challengeOf(t, f.do(t, "POST", "/passkey/register/options", held, nil))
		body := registerBody(a, ch)
		adds[i] = func() { codes[i] = f.do(t, "POST", "/passkey/register", held, body).Code }
	}
	for _, add := range adds {
		wg.Go(add)
	}
	wg.Wait()
	made := 0
	for _, c := range codes {
		if c == http.StatusCreated {
			made++
		} else if c != http.StatusForbidden {
			t.Errorf("a losing first passkey answered %d", c)
		}
	}
	if creds, _ := f.pk.store.ListPasskeys(context.Background(), "u-alice"); made != 1 || len(creds) != 1 {
		t.Errorf("%d answered 201 and %d are stored, want 1 and 1", made, len(creds))
	}
}

// lateStore runs before between the handler's look at the account's passkeys and its write.
type lateStore struct {
	PasskeyStore
	before func()
}

func (s lateStore) AddPasskey(ctx context.Context, cred PasskeyCredential, most int) error {
	s.before()
	return s.PasskeyStore.AddPasskey(ctx, cred, most)
}

// The write itself refuses a second first passkey, not only the look before it.
func TestPasskeyRequiredFirstIsOneAtTheWrite(t *testing.T) {
	f := required(t)
	base := f.pk.store
	f.pk.store = lateStore{base, func() {
		if err := base.AddPasskey(context.Background(), PasskeyCredential{ID: []byte("other"), UserID: "u-alice", CreatedAt: time.Now()}, 5); err != nil {
			t.Error(err)
		}
	}}
	if _, w := f.add(t, f.session(t, "u-alice"), ""); w.Code != http.StatusForbidden || passkeySessionCookie(w) != "" {
		t.Errorf("a passkey stored after the look: %d %s", w.Code, w.Body)
	}
	if creds, _ := base.ListPasskeys(context.Background(), "u-alice"); len(creds) != 1 {
		t.Errorf("%d passkeys, want 1", len(creds))
	}
}

// A silent create begun before the account had to have a passkey does not become its second step.
func TestPasskeyRequiredSilentCreateReleasesNothing(t *testing.T) {
	f := required(t)
	named := f.pk.config.RequiredFor
	f.pk.config.RequiredFor = func(context.Context, string) (bool, error) { return false, nil }
	sess := f.session(t, "u-alice")
	a := newFakeAuthenticator(t, coseAlgES256)
	ch := challengeOf(t, f.do(t, "POST", "/passkey/register/options", sess, map[string]bool{"conditional": true}))
	f.pk.config.RequiredFor = named
	if w := f.do(t, "POST", "/passkey/register", sess, registerBody(a, ch)); w.Code != http.StatusForbidden || passkeySessionCookie(w) != "" {
		t.Errorf("a silent create released the sign-in: %d %s", w.Code, w.Body)
	}
}

func TestPasskeyRequiredKeepsTheLast(t *testing.T) {
	f := required(t)
	a, w := f.add(t, f.session(t, "u-alice"), "")
	full := passkeySessionCookie(w)
	id := func(a *fakeAuthenticator) map[string]string { return map[string]string{"id": PasskeyID(a.credID)} }
	if w := f.do(t, "POST", "/passkey/delete", full, id(a)); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"reason":"passkey_last"`) {
		t.Fatalf("removing the only passkey: %d %s", w.Code, w.Body)
	}
	if _, w := f.add(t, full, ""); w.Code != http.StatusCreated || strings.Contains(w.Body.String(), "redirect") {
		t.Fatalf("a second passkey: %d %s", w.Code, w.Body)
	}
	if w := f.do(t, "POST", "/passkey/delete", full, id(a)); w.Code != http.StatusNoContent {
		t.Errorf("removing one of two: %d %s", w.Code, w.Body)
	}
	// Another request removes a passkey between this one's look and its delete.
	third, _ := f.add(t, full, "")
	f.pk.store = &racedPasskeys{f.pk.store.(*MemoryPasskeyStore), third.credID}
	left, _ := f.pk.store.ListPasskeys(context.Background(), "u-alice")
	other := slices.IndexFunc(left, func(c PasskeyCredential) bool { return string(c.ID) != string(third.credID) })
	if w := f.do(t, "POST", "/passkey/delete", full, map[string]string{"id": PasskeyID(left[other].ID)}); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"reason":"passkey_last"`) {
		t.Errorf("removing the last of two at once: %d %s", w.Code, w.Body)
	}
	// An account RequiredFor does not name may go without.
	b := f.enrol(t, "u-bob")
	if w := f.do(t, "POST", "/passkey/delete", f.session(t, "u-bob"), id(b)); w.Code != http.StatusNoContent {
		t.Errorf("bob removing his only passkey: %d %s", w.Code, w.Body)
	}
}

// racedPasskeys loses gone to another request just before a delete.
type racedPasskeys struct {
	*MemoryPasskeyStore
	gone []byte
}

func (s *racedPasskeys) DeletePasskeyButLast(ctx context.Context, userID string, id []byte) (bool, error) {
	if _, err := s.MemoryPasskeyStore.DeletePasskeyButLast(ctx, userID, s.gone); err != nil {
		return false, err
	}
	return s.MemoryPasskeyStore.DeletePasskeyButLast(ctx, userID, id)
}

// A reset proves the mailbox, which is what the passkey is there to outlast.
func TestPasskeyRequiredSurvivesAReset(t *testing.T) {
	f := required(t)
	if _, w := f.add(t, f.session(t, "u-alice"), ""); w.Code != http.StatusCreated {
		t.Fatalf("first passkey: %d", w.Code)
	}
	if w := f.do(t, "POST", "/forgot-password", "", map[string]string{"email": "alice@example.com"}); w.Code != http.StatusOK {
		t.Fatalf("forgot-password: %d %s", w.Code, w.Body)
	}
	_, mail := f.mail.snapshot()
	if w := f.do(t, "POST", "/reset-password", "", map[string]string{"token": extractTokenFromBody(mail), "password": "brandnewpw1"}); w.Code != http.StatusOK {
		t.Fatalf("reset-password: %d %s", w.Code, w.Body)
	}
	if creds, _ := f.pk.store.ListPasskeys(context.Background(), "u-alice"); len(creds) != 1 {
		t.Errorf("%d passkeys after a reset, want 1", len(creds))
	}
	if w := f.do(t, "POST", "/passkey/register/options", f.session(t, "u-alice"), nil); w.Code != http.StatusForbidden {
		t.Errorf("a reset opened the account to a new passkey: %d", w.Code)
	}
}

// RequiredFor failing holds the sign-in back rather than letting it through.
func TestPasskeyRequiredFailsClosed(t *testing.T) {
	f := required(t)
	a, _ := f.add(t, f.session(t, "u-alice"), "")
	full, _, err := f.pk.mintPasskeySession(context.Background(), "u-alice")
	if err != nil {
		t.Fatal(err)
	}
	f.pk.config.RequiredFor = func(context.Context, string) (bool, error) { return false, errors.New("down") }
	if _, _, err := f.mgr.MintSession(context.Background(), "u-alice", time.Hour); !errors.Is(err, ErrTwoFactorEnforcement) {
		t.Errorf("a sign-in went through without the answer: %v", err)
	}
	if w := f.login(t, a, "u-alice"); w.Code != http.StatusInternalServerError || passkeySessionCookie(w) != "" {
		t.Errorf("passkey sign-in: %d", w.Code)
	}
	if w := f.do(t, "POST", "/passkey/delete", full.Token, map[string]string{"id": PasskeyID(a.credID)}); w.Code != http.StatusInternalServerError {
		t.Errorf("removing the last passkey: %d", w.Code)
	}
}

// plainSessions is a session store that cannot hold a sign-in back.
type plainSessions struct{ SessionStore }

// plainPasskeys is a passkey store that cannot keep a last one.
type plainPasskeys struct{ PasskeyStore }

func TestPasskeyRequiredInit(t *testing.T) {
	who := func(context.Context, string) (bool, error) { return true, nil }
	boot := func(cfg PasskeyConfig, store SessionStore, more ...AuthPlugin) error {
		mgr := New(AuthConfig{JWTSecret: "s", AllowInMemoryStores: true, SessionTTL: time.Hour, SessionCookie: "sid", UserStore: newMemoryUserStore(), SessionStore: store})
		cfg.NoAddedNotice, cfg.RPID, cfg.Origins = true, "example.com", []string{"https://example.com"}
		mgr.Use(NewPasskeyPlugin(cfg))
		for _, p := range more {
			mgr.Use(p)
		}
		return mgr.Init(nil)
	}
	mail := func(at string) AuthPlugin {
		return NewEmailCodePlugin(EmailCodeConfig{EmailSender: &codeSender{}, TwoFactorURL: at})
	}
	for name, c := range map[string]struct {
		err  error
		says string
	}{
		"no page of its own":      {boot(PasskeyConfig{RequiredFor: who}, nil), "PasskeyConfig.TwoFactorURL"},
		"no page for a code":      {boot(PasskeyConfig{RequiredFor: who, TwoFactorURL: "/step"}, nil, mail("")), "EmailCodeConfig.TwoFactorURL"},
		"beside a 2FA plugin":     {boot(PasskeyConfig{RequiredFor: who, TwoFactorURL: "/step"}, nil, NewTwoFAPlugin(TwoFAConfig{})), "cannot run next to"},
		"passkeys it can empty":   {boot(PasskeyConfig{RequiredFor: who, TwoFactorURL: "/step", Store: plainPasskeys{NewMemoryPasskeyStore()}}, nil), "PasskeyLastKeeper"},
		"a store that holds none": {boot(PasskeyConfig{RequiredFor: who, TwoFactorURL: "/step"}, plainSessions{NewMemorySessionStore()}), "SessionPendingMarker"},
	} {
		if c.err == nil || !strings.Contains(c.err.Error(), c.says) {
			t.Errorf("%s: Init = %v, want it to name %s", name, c.err, c.says)
		}
	}
	if err := boot(PasskeyConfig{RequiredFor: who, TwoFactorURL: "/step"}, nil, mail("/step")); err != nil {
		t.Errorf("a complete setup: %v", err)
	}
	// Passkeys nobody has to have ask nothing of the other sign-ins.
	if err := boot(PasskeyConfig{}, nil, mail("")); err != nil {
		t.Errorf("without RequiredFor: %v", err)
	}
}

// A held mailed sign-in keeps the page the reader was after, and only a path of this app.
func TestPasskeyRequiredCarriesNext(t *testing.T) {
	f, codes := newRequiredFixture(t, "example.com", "https://example.com")
	send := func(path string, in url.Values, jar []*http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "https://example.com/auth"+path, strings.NewReader(in.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		for _, c := range jar {
			req.AddCookie(c)
		}
		w := httptest.NewRecorder()
		f.r.ServeHTTP(w, req)
		return w
	}
	for next, want := range map[string]string{"/work/7?tab=a": "/step?next=%2Fwork%2F7%3Ftab%3Da", "//evil.example": "/step", "": "/step"} {
		asked := send("/email-code/send", url.Values{"email": {"alice@example.com"}}, nil)
		code := codes.code
		w := send("/email-code/verify", url.Values{"code": {code}, "next": {next}}, asked.Result().Cookies())
		if got := w.Header().Get("Location"); w.Code != http.StatusSeeOther || got != want {
			t.Errorf("next %q: %d to %q, want %q", next, w.Code, got, want)
		}
	}
	a, _ := f.add(t, f.session(t, "u-alice"), "")
	ch := challengeOf(t, f.do(t, "POST", "/passkey/login/options", "", nil))
	if w := f.do(t, "POST", "/passkey/login?next=//evil.example", "", loginBody(a, ch, "u-alice")); !strings.Contains(w.Body.String(), `"redirect":"/app"`) {
		t.Errorf("a passkey sign-in was sent to another site: %s", w.Body)
	}
}

// ─── rate-limit bypass & forgery resistance ─────────────────────────────────

type pkForgedReq struct {
	name, contentType, origin, fetchSite string
	cookie                               bool
}

var pkForgedReqs = []pkForgedReq{
	{name: "cross-site form", contentType: "application/x-www-form-urlencoded", origin: "https://evil.example", fetchSite: "cross-site"},
	{name: "cross-site text", contentType: "text/plain", origin: "https://evil.example", fetchSite: "cross-site"},
	{name: "same-site form with the session", contentType: "application/x-www-form-urlencoded", origin: "https://cdn.example.com", fetchSite: "same-site", cookie: true},
	{name: "cookieless JSON probe", contentType: "application/json"},
}

func pkSendForged(f *passkeyFixture, method, path, cookie string, s pkForgedReq) *httptest.ResponseRecorder {
	var opts []reqOption
	for k, v := range map[string]string{"Content-Type": s.contentType, "Sec-Fetch-Site": s.fetchSite, "Origin": s.origin} {
		if v != "" {
			opts = append(opts, withReqHeader(k, v))
		}
	}
	if s.cookie {
		opts = append(opts, withCookie(&http.Cookie{Name: "session_id", Value: cookie}))
	}
	return f.doRaw(method, path, strings.NewReader("id=x"), opts...)
}

func TestPasskeyRefusedPostsSpendNoBudget(t *testing.T) {
	for _, rt := range []struct {
		name, path string
		anon       bool
	}{
		{"login options", "/passkey/login/options", true}, {"login", "/passkey/login", true},
		{"register options", "/passkey/register/options", false}, {"register", "/passkey/register", false},
		{"rename", "/passkey/rename", false}, {"delete", "/passkey/delete", false},
		{"reauth options", "/passkey/reauth/options", false}, {"reauth", "/passkey/reauth", false},
	} {
		for _, shape := range pkForgedReqs {
			if rt.anon && shape.contentType == "application/json" {
				continue
			}
			t.Run(rt.name+"/"+shape.name, func(t *testing.T) {
				f := newPasskeyFixture(t)
				f.pk.limit = newScopedRateLimiter(pkTightLimit(3), "passkey")
				alice := f.session(t, "u-alice")
				ownCookie, want := alice, http.StatusUnsupportedMediaType
				if rt.anon {
					ownCookie = ""
				} else if !shape.cookie {
					want = http.StatusUnauthorized
				}
				pkAssertForgedSpendsNothing(t, f, rt.name, rt.path, alice, ownCookie, want, shape)
			})
		}
	}
}

func pkAssertForgedSpendsNothing(t *testing.T, f *passkeyFixture, name, path, alice, ownCookie string, want int, shape pkForgedReq) {
	t.Helper()
	for range 3 {
		wantCode(t, pkSendForged(f, "POST", path, alice, shape), want)
	}
	if f.post(t, path, ownCookie, map[string]string{}).Code == http.StatusTooManyRequests {
		t.Errorf("%s: visitor's own request got 429 after forged posts", name)
	}
	wantCode(t, f.post(t, "/passkey/login/options", "", map[string]string{}), http.StatusOK)
}

func TestPasskeyListRefusalSpendsNoBudget(t *testing.T) {
	f := newPasskeyFixture(t)
	f.pk.listLimit = newScopedRateLimiter(pkTightLimit(3), "passkey-list")
	for range 3 {
		wantCode(t, f.doRaw("GET", "/passkey/list", nil, withReqHeader("Sec-Fetch-Site", "cross-site"), withReqHeader("Sec-Fetch-Dest", "image")), http.StatusUnauthorized)
	}
	wantCode(t, f.do(t, "GET", "/passkey/list", f.session(t, "u-alice"), nil), http.StatusOK)
}

func TestPasskeyAutofillRefusalSpendsNothing(t *testing.T) {
	for _, shape := range pkForgedReqs[:3] {
		t.Run(shape.name, func(t *testing.T) {
			f := newPasskeyFixture(t)
			f.pk.autofillLimit = newScopedRateLimiter(pkTightLimit(3), "passkey-autofill")
			alice := f.session(t, "u-alice")
			for range 3 {
				wantCode(t, pkSendForged(f, "POST", "/passkey/login/options?autofill=1", alice, shape), http.StatusUnsupportedMediaType)
			}
			wantCode(t, f.post(t, "/passkey/login/options?autofill=1", "", nil), http.StatusOK)
		})
	}
}

// ─── step-up & reauth security ──────────────────────────────────────────────

func TestReauthLookupErrorFailsClosed(t *testing.T) {
	f := newPasskeyFixture(t)
	old := f.enrol(t, "u-alice")
	f.age(t, old)
	alice := f.session(t, "u-alice")
	fresh := f.enrolIn(t, alice, map[string]string{"proof": f.proof(t, alice, old, "u-alice")})
	var armed atomic.Bool
	var reads atomic.Int32
	base := f.pk.store.(*MemoryPasskeyStore)
	f.pk.store = &hookPasskeyStore{
		MemoryPasskeyStore: base,
		onGet: func(ctx context.Context, id []byte) (PasskeyCredential, error) {
			reads.Add(1)
			if armed.CompareAndSwap(true, false) {
				return PasskeyCredential{}, errors.New("transient: connection reset")
			}
			return base.GetPasskey(ctx, id)
		},
	}
	rch := f.optCh(t, "/passkey/reauth/options", alice, nil)
	armed.Store(true)
	if w := f.post(t, "/passkey/reauth", alice, loginBody(fresh, rch, "u-alice")); armed.Load() || w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), `"proof"`) {
		t.Fatalf("after lookup error: armed=%v code=%d body=%s", armed.Load(), w.Code, w.Body)
	}
	rch = f.optCh(t, "/passkey/reauth/options", alice, nil)
	reads.Store(0)
	if w := f.post(t, "/passkey/reauth", alice, loginBody(fresh, rch, "u-alice")); w.Code != http.StatusForbidden || reads.Load() != 1 {
		t.Fatalf("too-new passkey: %d after %d reads, want 403 after 1", w.Code, reads.Load())
	}
}

func TestSQLPasskeyKeepsPredateOrder(t *testing.T) {
	store := sqlPasskeyStore(t, sqltest.OpenMemory(t))
	second := time.Now().UTC().Truncate(time.Second).Add(-2 * time.Hour)
	sess, a := &Session{UserID: "u-alice", CreatedAt: second.Add(400 * time.Millisecond)}, newFakeAuthenticator(t, coseAlgES256)
	c := PasskeyCredential{ID: a.credID, UserID: "u-alice", PublicKey: []byte{1}, Algorithm: coseAlgES256, CreatedAt: second.Add(900 * time.Millisecond)}
	pkMust(t, store.AddPasskey(context.Background(), c, 20))
	got, err := store.GetPasskey(context.Background(), a.credID)
	pkMust(t, err)
	if (&PasskeyPlugin{config: PasskeyConfig{ReauthMinAge: time.Hour}}).reauthEligible(got, sess, time.Now()) {
		t.Fatalf("passkey made at %v after session %v read back as %v and predated it", c.CreatedAt, sess.CreatedAt, got.CreatedAt)
	}
}

func TestPasskeyBaseStaysSameOrigin(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	m := regexp.MustCompile(`const BASE = (/.*/);`).FindStringSubmatch(passkeyJS)
	if m == nil {
		t.Fatal("BASE regex not found in passkey.js")
	}
	script := `const BASE = ` + m[1] + `; for (const b of ["/", "/auth/", "/a//b"]) { if (BASE.test(b) && new URL(b + "/passkey/login", "https://app.example/").host !== "app.example") console.log("CROSS " + JSON.stringify(b)); }`
	out, err := exec.Command(node, "-e", script).CombinedOutput()
	pkMust(t, err)
	if s := strings.TrimSpace(string(out)); s != "" {
		t.Fatalf("accepted base aims ceremony at another origin: %s", s)
	}
}

func TestAnonymousRefusalNamesNoAccount(t *testing.T) {
	f := newPasskeyFixture(t)
	a, forger := f.enrol(t, "u-alice"), newFakeAuthenticator(t, coseAlgES256)
	forger.credID, forger.flags = a.credID, a.flags
	wantCode(t, f.login(t, forger, "u-alice"), http.StatusUnauthorized)
	wantCode(t, f.login(t, a, "u-bob"), http.StatusUnauthorized)
	reasons := map[string]bool{}
	for _, ev := range f.sink.findByKindAll("passkey.refused") {
		if ev.UserID != "" {
			t.Fatalf("unverified sign-in wrote refused event for %q (reason %s)", ev.UserID, ev.Meta["reason"])
		}
		reasons[ev.Meta["reason"]] = true
	}
	if !reasons["signature"] || !reasons["user_handle"] {
		t.Fatalf("refused events %v, want signature and user_handle", reasons)
	}
}

func TestOptionsFlagDecodeIsStrict(t *testing.T) {
	f := newPasskeyFixture(t)
	cookie := &http.Cookie{Name: "session_id", Value: f.session(t, "u-alice")}
	for _, raw := range []string{`{"conditional":false,"conditional":true}`, `{"Conditional":true}`} {
		if w := f.doRaw("POST", "/passkey/register/options", strings.NewReader(raw), withContentType("application/json"), withReqHeader("Sec-Fetch-Site", "same-origin"), withCookie(cookie)); !strings.Contains(w.Body.String(), `"userVerification":"required"`) {
			t.Errorf("%s asked for conditional create: %s", raw, w.Body)
		}
	}
}

func TestReauthProofIsTheSessions(t *testing.T) {
	f := newPasskeyFixture(t)
	a := f.enrol(t, "u-alice")
	f.age(t, a)
	first, second := f.session(t, "u-alice"), f.session(t, "u-alice")
	pkWantErrIs(t, f.redeem(second, f.proof(t, first, a, "u-alice")), ErrReauthRequired)
	pkMust(t, f.redeem(first, f.proof(t, first, a, "u-alice")))
}

func TestPasskeyChangesNeedStepUp(t *testing.T) {
	f := newPasskeyFixture(t)
	old := f.enrol(t, "u-alice")
	f.age(t, old)
	alice, other := f.session(t, "u-alice"), f.session(t, "u-alice")
	wantStepUp := func(w *httptest.ResponseRecorder) {
		t.Helper()
		wantErrReason(t, w, http.StatusForbidden, "passkey_reauth_required")
	}
	wantStepUp(f.post(t, "/passkey/register/options", alice, nil))
	wantStepUp(f.post(t, "/passkey/register/options", alice, map[string]bool{"conditional": true}))
	wantStepUp(f.post(t, "/passkey/register/options", alice, map[string]string{"proof": f.proof(t, other, old, "u-alice")}))
	p := f.proof(t, alice, old, "u-alice")
	wantCode(t, f.post(t, "/passkey/register/options", alice, map[string]string{"proof": p}), http.StatusOK)
	wantStepUp(f.post(t, "/passkey/register/options", alice, map[string]string{"proof": p}))
	id := b64url.EncodeToString(old.credID)
	wantStepUp(f.post(t, "/passkey/delete", alice, map[string]string{"id": id}))
	wantCode(t, f.post(t, "/passkey/delete", alice, map[string]string{"id": id, "proof": f.proof(t, alice, old, "u-alice")}), http.StatusNoContent)
	wantCode(t, f.post(t, "/passkey/register/options", alice, nil), http.StatusOK)
}

func TestPasskeyAddedNotifiesTheOwner(t *testing.T) {
	f := newPasskeyFixture(t)
	f.enrol(t, "u-alice")
	if to, body := f.notices.snapshot(); to != "alice@example.com" || !strings.Contains(body, "A new passkey") || !strings.Contains(body, "remove it") {
		t.Fatalf("added-passkey notice to %q: %q", to, body)
	}
	base := AuthConfig{AllowInMemoryStores: true}
	pkWantErrSub(t, pkBootPlugin(base, PasskeyConfig{}), "NoticeSender")
	pkWantErr(t, pkBootPlugin(AuthConfig{AllowInMemoryStores: true, RegisterEmailSender: &stubEmailSender{}}, PasskeyConfig{}), "RegisterEmailSender stood in for NoticeSender")
	pkMust(t, pkBootPlugin(base, PasskeyConfig{NoticeSender: &stubEmailSender{}}))
	pkMust(t, pkBootPlugin(base, PasskeyConfig{NoAddedNotice: true}))
	pkMust(t, pkBootPlugin(AuthConfig{AllowInMemoryStores: true, DevMode: true}, PasskeyConfig{}))
}

// ─── replay, race, & expiry across memory + SQLite ──────────────────────────

const pkRaceRacers = 12

type pkBackend struct {
	name   string
	open   func(t *testing.T) (PasskeyStore, MagicLinkTokenStore)
	ages   func(t *testing.T, f *passkeyFixture, a *fakeAuthenticator, d time.Duration)
	expire func(t *testing.T, f *passkeyFixture, token string)
}

var pkBackends = []pkBackend{
	{
		name: "memory",
		open: func(*testing.T) (PasskeyStore, MagicLinkTokenStore) {
			return NewMemoryPasskeyStore(), NewMemoryMagicLinkTokenStore()
		},
		ages: func(t *testing.T, f *passkeyFixture, a *fakeAuthenticator, d time.Duration) { f.backdate(t, a, d) },
		expire: func(_ *testing.T, f *passkeyFixture, token string) {
			ms := f.pk.challenges.(*MemoryMagicLinkTokenStore)
			ms.mu.Lock()
			defer ms.mu.Unlock()
			if e := ms.tokens[token]; e != nil {
				e.expiresAt = time.Now().Add(-time.Second)
			}
		},
	},
	{
		name: "sqlite",
		open: func(t *testing.T) (PasskeyStore, MagicLinkTokenStore) {
			t.Helper()
			db, err := sql.Open("sqlite3", "file:"+filepath.Join(t.TempDir(), "passkeys.db")+"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)")
			pkMust(t, err)
			t.Cleanup(func() { _ = db.Close() })
			challenges, err := NewSQLMagicLinkTokenStore(db)
			pkMust(t, err)
			return sqlPasskeyStore(t, db), challenges
		},
		ages: func(t *testing.T, f *passkeyFixture, a *fakeAuthenticator, d time.Duration) {
			tokMustExecSQL(t, f.pk.store.(*SQLPasskeyStore).db, `UPDATE auth_passkeys SET created_at = created_at - $1 WHERE id = $2`, int64(d/time.Second), b64url.EncodeToString(a.credID))
		},
		expire: func(t *testing.T, f *passkeyFixture, token string) {
			tokMustExecSQL(t, f.pk.challenges.(*SQLMagicLinkTokenStore).db, `UPDATE magic_link_tokens SET expires_at = 1 WHERE token = $1`, sha256hex(token))
		},
	},
}

func (b pkBackend) fixtureOn(t *testing.T) *passkeyFixture {
	t.Helper()
	f := newPasskeyFixture(t)
	f.pk.store, f.pk.challenges = b.open(t)
	f.pk.limit = newScopedRateLimiter(pkTightLimit(1000), "passkey")
	return f
}

func pkRace(fn func() bool) int {
	var ok atomic.Int32
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range pkRaceRacers {
		wg.Go(func() {
			<-start
			if fn() {
				ok.Add(1)
			}
		})
	}
	close(start)
	wg.Wait()
	return int(ok.Load())
}

func pkOldOn(t *testing.T, f *passkeyFixture, b pkBackend) *fakeAuthenticator {
	t.Helper()
	a := f.enrol(t, "u-alice")
	b.ages(t, f, a, 2*time.Hour)
	return a
}

func pkCountOf(t *testing.T, f *passkeyFixture, userID string) int {
	t.Helper()
	creds, err := f.pk.store.ListPasskeys(context.Background(), userID)
	pkMust(t, err)
	return len(creds)
}

func TestPasskeyCeremonyReplayRacesOnce(t *testing.T) {
	ceremonies := []struct {
		name  string
		start func(*testing.T, *passkeyFixture, pkBackend) (string, string, map[string]string, int)
	}{
		{"registration", func(t *testing.T, f *passkeyFixture, _ pkBackend) (string, string, map[string]string, int) {
			alice := f.session(t, "u-alice")
			return "/passkey/register", alice, registerBody(newFakeAuthenticator(t, coseAlgES256), f.optCh(t, "/passkey/register/options", alice, nil)), http.StatusCreated
		}},
		{"sign-in", func(t *testing.T, f *passkeyFixture, _ pkBackend) (string, string, map[string]string, int) {
			return "/passkey/login", "", loginBody(f.enrol(t, "u-alice"), f.optCh(t, "/passkey/login/options", "", nil), "u-alice"), http.StatusOK
		}},
		{"step-up", func(t *testing.T, f *passkeyFixture, b pkBackend) (string, string, map[string]string, int) {
			a, alice := pkOldOn(t, f, b), f.session(t, "u-alice")
			return "/passkey/reauth", alice, loginBody(a, f.optCh(t, "/passkey/reauth/options", alice, nil), "u-alice"), http.StatusOK
		}},
	}
	for _, b := range pkBackends {
		for _, c := range ceremonies {
			t.Run(b.name+"/"+c.name, func(t *testing.T) {
				f := b.fixtureOn(t)
				path, cookie, body, done := c.start(t, f, b)
				if n := pkRace(func() bool { return f.post(t, path, cookie, body).Code == done }); n != 1 {
					t.Fatalf("%s: %d racers: %d completed, want 1", c.name, pkRaceRacers, n)
				}
			})
		}
	}
}

func TestPasskeyProofSpendsOnce(t *testing.T) {
	surfaces := []struct {
		name  string
		spend func(*testing.T, *passkeyFixture, string, string, string) bool
	}{
		{"RedeemReauthProof", func(_ *testing.T, f *passkeyFixture, cookie, proof, _ string) bool {
			return f.redeem(cookie, proof) == nil
		}},
		{"register options", func(t *testing.T, f *passkeyFixture, cookie, proof, _ string) bool {
			return f.post(t, "/passkey/register/options", cookie, map[string]string{"proof": proof}).Code == http.StatusOK
		}},
		{"delete", func(t *testing.T, f *passkeyFixture, cookie, proof, id string) bool {
			return f.post(t, "/passkey/delete", cookie, map[string]string{"id": id, "proof": proof}).Code == http.StatusNoContent
		}},
	}
	for _, b := range pkBackends {
		for _, s := range surfaces {
			t.Run(b.name+"/"+s.name, func(t *testing.T) {
				f := b.fixtureOn(t)
				a, cookie := pkOldOn(t, f, b), f.session(t, "u-alice")
				proof, id := f.proof(t, cookie, a, "u-alice"), b64url.EncodeToString(a.credID)
				if n := pkRace(func() bool { return s.spend(t, f, cookie, proof, id) }); n != 1 {
					t.Fatalf("%s: %d racers: %d went through, want 1", s.name, pkRaceRacers, n)
				}
			})
		}
	}
}

func TestPasskeyTakenIDRegistersOnce(t *testing.T) {
	for _, b := range pkBackends {
		t.Run(b.name, func(t *testing.T) {
			f := b.fixtureOn(t)
			a, alice, bob := f.enrol(t, "u-alice"), f.session(t, "u-alice"), f.session(t, "u-bob")
			same := newFakeAuthenticator(t, coseAlgES256)
			same.credID = a.credID
			wantCode(t, f.post(t, "/passkey/register", bob, registerBody(same, f.optCh(t, "/passkey/register/options", bob, nil))), http.StatusConflict)

			first, second := newFakeAuthenticator(t, coseAlgES256), newFakeAuthenticator(t, coseAlgES256)
			second.credID = first.credID
			chA, chB := f.optCh(t, "/passkey/register/options", alice, nil), f.optCh(t, "/passkey/register/options", bob, nil)
			codes := pkRaceTwo(
				func() int { return f.post(t, "/passkey/register", alice, registerBody(first, chA)).Code },
				func() int { return f.post(t, "/passkey/register", bob, registerBody(second, chB)).Code },
			)
			created := 0
			for _, c := range codes {
				if c == http.StatusCreated {
					created++
				}
			}
			if created != 1 || pkCountOf(t, f, "u-alice")+pkCountOf(t, f, "u-bob") != 2 {
				t.Fatalf("concurrent duplicate credID: answers %v, total held %d", codes, pkCountOf(t, f, "u-alice")+pkCountOf(t, f, "u-bob"))
			}
		})
	}
}

func pkRaceTwo(fnA, fnB func() int) [2]int {
	var out [2]int
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() { <-start; out[0] = fnA() })
	wg.Go(func() { <-start; out[1] = fnB() })
	close(start)
	wg.Wait()
	return out
}

func TestPasskeyExpiredTokensAreRefused(t *testing.T) {
	for _, b := range pkBackends {
		t.Run(b.name, func(t *testing.T) {
			f := b.fixtureOn(t)
			a, alice := pkOldOn(t, f, b), f.session(t, "u-alice")
			pkExpiredRegRefused(t, f, b, alice, a)
			pkExpiredChalRefused(t, f, b, alice, a)
			pkExpiredProofRefused(t, f, b, alice, a)
		})
	}
}

func pkExpiredRegRefused(t *testing.T, f *passkeyFixture, b pkBackend, alice string, a *fakeAuthenticator) {
	t.Helper()
	for _, c := range []struct {
		token  func(string) string
		refuse string
	}{
		{func(ch string) string { return ch }, "expired registration challenge registered a passkey"},
		{bindingOf, "expired session binding registered a passkey"},
	} {
		ch := f.optCh(t, "/passkey/register/options", alice, map[string]string{"proof": f.proof(t, alice, a, "u-alice")})
		b.expire(t, f, c.token(ch))
		if f.post(t, "/passkey/register", alice, registerBody(newFakeAuthenticator(t, coseAlgES256), ch)).Code == http.StatusCreated {
			t.Fatal(c.refuse)
		}
	}
}

func pkExpiredChalRefused(t *testing.T, f *passkeyFixture, b pkBackend, alice string, a *fakeAuthenticator) {
	t.Helper()
	for _, c := range [][4]string{
		{"/passkey/login/options", "/passkey/login", "", "expired sign-in challenge signed in"},
		{"/passkey/reauth/options", "/passkey/reauth", alice, "expired step-up challenge earned a proof"},
	} {
		ch := f.optCh(t, c[0], c[2], nil)
		b.expire(t, f, ch)
		if w := f.post(t, c[1], c[2], loginBody(a, ch, "u-alice")); w.Code == http.StatusOK || passkeySessionCookie(w) != "" {
			t.Fatalf("%s: %d %s", c[3], w.Code, w.Body)
		}
	}
}

func pkExpiredProofRefused(t *testing.T, f *passkeyFixture, b pkBackend, alice string, a *fakeAuthenticator) {
	t.Helper()
	proof := f.proof(t, alice, a, "u-alice")
	b.expire(t, f, proof)
	pkWantErr(t, f.redeem(alice, proof), "expired proof confirmed sensitive action")
	if w := f.post(t, "/passkey/register/options", alice, map[string]string{"proof": proof}); w.Code == http.StatusOK {
		t.Fatalf("expired proof opened registration options: %d %s", w.Code, w.Body)
	}
	if w := f.post(t, "/passkey/delete", alice, map[string]string{"id": b64url.EncodeToString(a.credID), "proof": proof}); w.Code == http.StatusNoContent || pkCountOf(t, f, "u-alice") != 1 {
		t.Fatalf("expired proof removed a passkey: %d %s", w.Code, w.Body)
	}
}

// ─── reset races & session purge failures ───────────────────────────────────

func (f *passkeyFixture) pkSessionsOf(userID string) int {
	mem := f.mgr.SessionStore().(*MemorySessionStore)
	mem.mu.RLock()
	defer mem.mu.RUnlock()
	n := 0
	for _, s := range mem.sessions {
		if s.UserID == userID {
			n++
		}
	}
	return n
}

func TestPasskeyLoginOvertakenByReset(t *testing.T) {
	f := newPasskeyFixture(t)
	a, base := f.enrol(t, "u-alice"), f.pk.store.(*MemoryPasskeyStore)
	var once sync.Once
	f.pk.store = &hookPasskeyStore{
		MemoryPasskeyStore: base,
		onRecordUse: func(ctx context.Context, id []byte, old, next uint32, backedUp bool, at time.Time) (bool, error) {
			wrote, err := base.RecordPasskeyUse(ctx, id, old, next, backedUp, at)
			once.Do(func() { f.resetAlice(t) })
			return wrote, err
		},
	}
	if f.login(t, a, "u-alice").Code == http.StatusOK || f.pkSessionsOf("u-alice") != 0 {
		t.Error("SECURITY: passkey sign-in overtaken by reset succeeded or left live session")
	}
}

func TestPasskeyResetPurgesBeforeRevoke(t *testing.T) {
	f := newPasskeyFixture(t)
	a, base := f.enrol(t, "u-alice"), f.pk.store.(*MemoryPasskeyStore)
	var tok string
	var once sync.Once
	f.pk.store = &hookPasskeyStore{
		MemoryPasskeyStore: base,
		onDeleteAll: func(ctx context.Context, userID string) (int, error) {
			once.Do(func() {
				w := f.login(t, a, "u-alice")
				wantCode(t, w, http.StatusOK)
				tok = passkeySessionCookie(w)
			})
			return base.DeletePasskeysForUser(ctx, userID)
		},
	}
	f.resetAlice(t)
	if tok == "" {
		t.Fatal("setup: reset never purged passkeys")
	}
	if _, err := f.mgr.SessionStore().Get(context.Background(), tok); err == nil {
		t.Error("SECURITY: passkey session minted during reset survived it")
	}
}

type failingPurgeSessions struct{ SessionStore }

func (failingPurgeSessions) DeleteByUser(context.Context, string) (int, error) {
	return 0, errors.New("connection reset")
}

func TestResetFailsWhenRevokeFails(t *testing.T) {
	f := newPasskeyFixture(t)
	f.mgr.sessionStore = failingPurgeSessions{f.mgr.sessionStore}
	wantCode(t, f.post(t, "/reset-password", "", map[string]string{"token": f.requestResetToken(t, "alice@example.com"), "password": "brandnewpw1"}), http.StatusInternalServerError)
}

func TestPasswordChangeFailsWhenRevokeFails(t *testing.T) {
	h := newChangeHarness(t, nil)
	h.mgr.sessionStore = failingPurgeSessions{h.mgr.sessionStore}
	wantCode(t, h.change(h.sess.Token, map[string]string{"current_password": "oldpw123", "password": "brandnewpw1"}), http.StatusInternalServerError)
}

// ─── review & enrolling-session hardening ───────────────────────────────────

func TestPasskeyRegistrationIsBoundToItsSession(t *testing.T) {
	f := newPasskeyFixture(t)
	asker, other, a := f.session(t, "u-alice"), f.session(t, "u-alice"), newFakeAuthenticator(t, coseAlgES256)
	if f.post(t, "/passkey/register", other, registerBody(a, f.optCh(t, "/passkey/register/options", asker, nil))).Code == http.StatusCreated {
		t.Fatal("another session completed asking session's registration")
	}
	body := registerBody(a, f.optCh(t, "/passkey/register/options", asker, nil))
	delete(body, "binding")
	if f.post(t, "/passkey/register", asker, body).Code == http.StatusCreated {
		t.Fatal("registration without session binding accepted")
	}
	wantCode(t, f.post(t, "/passkey/register", asker, registerBody(a, f.optCh(t, "/passkey/register/options", asker, nil))), http.StatusCreated)
}

func TestStepUpAcceptsAMissingUserHandle(t *testing.T) {
	f := newPasskeyFixture(t)
	a, s := f.enrol(t, "u-alice"), f.session(t, "u-alice")
	f.age(t, a)
	step := func(handle string) *httptest.ResponseRecorder {
		body := loginBody(a, f.optCh(t, "/passkey/reauth/options", s, nil), "u-alice")
		body["userHandle"] = handle
		return f.post(t, "/passkey/reauth", s, body)
	}
	if w := step(""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "proof") {
		t.Fatalf("step-up without user handle: %d %s", w.Code, w.Body)
	}
	if step(b64url.EncodeToString([]byte("u-bob"))).Code == http.StatusOK {
		t.Fatal("step-up with another account's handle accepted")
	}
	body := loginBody(a, f.optCh(t, "/passkey/login/options", "", nil), "u-alice")
	body["userHandle"] = ""
	wantCode(t, f.post(t, "/passkey/login", "", body), http.StatusBadRequest)
}

type pkNoVerifiedStore struct{ UserStore }

func TestNoticeNeedsAVerifiedChecker(t *testing.T) {
	cfg := AuthConfig{AllowInMemoryStores: true, UserStore: pkNoVerifiedStore{newMemoryUserStore()}}
	pkWantErrSub(t, pkBootPlugin(cfg, PasskeyConfig{NoticeSender: &stubEmailSender{}}), "EmailVerifiedChecker")
	pkMust(t, pkBootPlugin(cfg, PasskeyConfig{NoAddedNotice: true}))
}

type pkScopeStore struct {
	mu     sync.Mutex
	scopes []string
	n      map[string]int
}

func (s *pkScopeStore) Allow(_ context.Context, key string, cfg RateLimiterConfig) (bool, time.Duration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.n == nil {
		s.n = map[string]int{}
	}
	s.scopes = append(s.scopes, cfg.Scope)
	s.n[cfg.Scope+"|"+key]++
	return s.n[cfg.Scope+"|"+key] <= cfg.MaxAttempts, time.Minute, nil
}

func TestPasskeyBackgroundLimitsKeepTheirOwnScope(t *testing.T) {
	store, cfg := &pkScopeStore{}, pkTightLimit(2)
	cfg.Scope, cfg.Store = "pk", store
	p := NewPasskeyPlugin(PasskeyConfig{RateLimit: &cfg})
	req := func() *http.Request { return httptest.NewRequest("GET", "https://example.com/auth/passkey/list", nil) }
	for range 3 {
		p.listLimit.guard(httptest.NewRecorder(), req())
		p.autofillLimit.guard(httptest.NewRecorder(), req())
	}
	if !p.limit.guard(httptest.NewRecorder(), req()) {
		t.Fatal("background requests spent ceremonies' budget under shared scope")
	}
	if got := slices.Compact(slices.Sorted(slices.Values(store.scopes))); !slices.Equal(got, []string{"pk", "pk-autofill", "pk-list"}) {
		t.Fatalf("scopes %v", got)
	}
}

func TestReauthOptionsLeaveTheStoresSliceAlone(t *testing.T) {
	f := newPasskeyFixture(t)
	f.enrol(t, "u-alice")
	creds, _ := f.pk.store.ListPasskeys(context.Background(), "u-alice")
	young, old := creds[0], creds[0]
	young.ID, young.CreatedAt, old.CreatedAt = []byte("young-passkey-id"), time.Now().Add(time.Hour), time.Now().Add(-48*time.Hour)
	shared := []PasskeyCredential{young, old}
	f.pk.store = &hookPasskeyStore{
		MemoryPasskeyStore: f.pk.store.(*MemoryPasskeyStore),
		onList:             func(context.Context, string) ([]PasskeyCredential, error) { return shared, nil },
	}
	w := f.post(t, "/passkey/reauth/options", f.session(t, "u-alice"), nil)
	wantCode(t, w, http.StatusOK)
	if ac := decodeJSON[pkOptionsResp](t, w).PublicKey.Allow; len(ac) != 1 || ac[0].ID != b64url.EncodeToString(old.ID) {
		t.Fatalf("allowCredentials %+v, want only old passkey", ac)
	}
	if string(shared[0].ID) != "young-passkey-id" || len(shared[1].ID) == 0 {
		t.Fatalf("store's slice was rewritten: %+v", shared)
	}
}

func TestStaleDeleteKeepsTheProof(t *testing.T) {
	f := newPasskeyFixture(t)
	a := f.enrol(t, "u-alice")
	f.age(t, a)
	s := f.session(t, "u-alice")
	proof := f.proof(t, s, a, "u-alice")
	wantCode(t, f.post(t, "/passkey/delete", s, map[string]string{"id": b64url.EncodeToString([]byte("no-such-passkey")), "proof": proof}), http.StatusNotFound)
	wantCode(t, f.post(t, "/passkey/delete", s, map[string]string{"id": b64url.EncodeToString(a.credID), "proof": proof}), http.StatusNoContent)
}

func (f *passkeyFixture) pkSetSessionCreatedAt(t *testing.T, token string, fn func(time.Time) time.Time) {
	t.Helper()
	ms := f.mgr.SessionStore().(*MemorySessionStore)
	ms.mu.Lock()
	defer ms.mu.Unlock()
	s := ms.sessions[token]
	if s == nil {
		t.Fatal("no such session")
	}
	s.CreatedAt = fn(s.CreatedAt)
}

func TestEnrollingSessionIsGated(t *testing.T) {
	f := newPasskeyFixture(t)
	s := f.session(t, "u-alice")
	a := f.enrolIn(t, s, nil)
	f.backdate(t, a, 4*time.Hour)
	f.pkSetSessionCreatedAt(t, s, func(c time.Time) time.Time { return c.Add(-5 * time.Hour) })
	wantErrReason(t, f.post(t, "/passkey/delete", s, map[string]string{"id": b64url.EncodeToString(a.credID)}), http.StatusForbidden, "passkey_signin_required")
}

func TestZeroSessionTimeIsGated(t *testing.T) {
	f := newPasskeyFixture(t)
	a := f.enrol(t, "u-alice")
	f.age(t, a)
	s := f.session(t, "u-alice")
	f.pkSetSessionCreatedAt(t, s, func(time.Time) time.Time { return time.Time{} })
	if f.post(t, "/passkey/delete", s, map[string]string{"id": b64url.EncodeToString(a.credID)}).Code == http.StatusNoContent {
		t.Fatal("session with no sign-in time removed passkey without proof")
	}
}

func TestAddedNoticeCarriesNoCallerText(t *testing.T) {
	f := newPasskeyFixture(t)
	s := f.session(t, "u-alice")
	body := registerBody(newFakeAuthenticator(t, coseAlgES256), f.optCh(t, "/passkey/register/options", s, nil))
	body["name"] = `<a href="https://evil.example/r">Restore access</a>`
	wantCode(t, f.post(t, "/passkey/register", s, body), http.StatusCreated)
	if to, got := f.notices.delivered(t, 10*time.Second); to != "alice@example.com" || strings.Contains(got, "evil.example") || strings.Contains(got, "<a") {
		t.Fatalf("notice to %q carried caller text: %q", to, got)
	}
}

func TestAddedNoticeSkipsUnverifiedAddress(t *testing.T) {
	f := newPasskeyFixture(t)
	f.users.byID["u-alice"].emailVerified = false
	f.enrol(t, "u-alice")
	if to, _ := f.notices.snapshot(); to != "" {
		t.Fatalf("notice mailed to unverified %q", to)
	}
}

func TestOIDCVerifyClaimsNamesTheDefect(t *testing.T) {
	f := &fakeIdP{issuer: "https://idp.example", clientID: "test-client", clientSecret: "test-secret"}
	p := newTestProvider(t, f)
	later := time.Now().Add(time.Hour).Unix()
	for _, c := range []struct {
		want string
		mut  func(map[string]any)
	}{
		{"", func(map[string]any) {}},
		{"", func(c map[string]any) { c["exp"], c["iat"], c["nbf"] = int(later), float64(later-3600), later-3600 }},
		{"missing aud", func(c map[string]any) { delete(c, "aud") }},
		{"missing exp", func(c map[string]any) { delete(c, "exp") }},
		{"invalid exp", func(c map[string]any) { c["exp"] = "tomorrow" }},
		{"invalid nbf", func(c map[string]any) { c["nbf"] = "now" }},
		{"invalid iat", func(c map[string]any) { c["iat"] = true }},
		{"missing sub", func(c map[string]any) { delete(c, "sub") }},
		{"missing sub", func(c map[string]any) { c["sub"] = 42 }},
	} {
		claims := baseClaims(f)
		c.mut(claims)
		if err := p.verifyClaims(claims); (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("verifyClaims = %v, want %q", err, c.want)
		}
	}
}

func TestOIDCVerifyIDTokenRefusesMalformedParts(t *testing.T) {
	f := newFakeIdP(t)
	p := newTestProvider(t, f)
	header := b64u(mustJSONMarshal(t, f.defaultHeader()))
	signed := func(payload string) string {
		return header + "." + payload + "." + b64u(signRS256(t, f.rsaKey, []byte(header+"."+payload)))
	}
	mint := func(setup func()) string {
		f.header, f.sign, f.transform, f.signAlg = nil, nil, nil, "RS256"
		setup()
		return f.mintIDToken(t)
	}
	good := mint(func() {})
	if claims, err := p.verifyIDToken(ctxBg(), good, f.issuer+"/jwks"); err != nil || claims["sub"] != "user-123" {
		t.Fatalf("baseline token: %v %v", claims, err)
	}
	_, payload, _ := strings.Cut(good, ".")
	for _, c := range []struct{ want, token string }{
		{"malformed id_token header", "!" + good},
		{"malformed id_token header", b64u([]byte("not json")) + "." + payload},
		{"malformed id_token signature", good + "!"},
		{"malformed id_token payload", signed("!bad!")},
		{"malformed id_token payload", signed(b64u([]byte("not json")))},
		{"alg/key type mismatch (ES256 token, non-EC key)", mint(func() { f.header = map[string]any{"alg": "ES256"} })},
		{"signature verification failed", mint(func() { f.signAlg, f.sign = "ES256", func([]byte) []byte { return make([]byte, 64) } })},
		{`no signing key found for kid "rotated-away"`, mint(func() { f.header = map[string]any{"kid": "rotated-away"} })},
		{`no signing key found for kid "rotated-away"`, mint(func() { f.header = map[string]any{"kid": "rotated-away"} }) + "!"},
		{"malformed id_token header", mint(func() { f.header = map[string]any{"kid": 7} })},
	} {
		if claims, err := p.verifyIDToken(ctxBg(), c.token, f.issuer+"/jwks"); err == nil || claims != nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("verifyIDToken = %v, %v; want %q", claims, err, c.want)
		}
	}
}

func TestParseJWKRefusesUnusableKeys(t *testing.T) {
	n := new(big.Int).Lsh(big.NewInt(1), 2047)
	nB64, eB64 := b64u(n.SetBit(n, 0, 1).Bytes()), b64u(big.NewInt(65537).Bytes())
	ec := ecJWKMap("ec-1", &mustECKey(t).PublicKey)
	x, y := ec["x"].(string), ec["y"].(string)
	if k, ok := parseJWK(rawJWK{Kty: "RSA", Kid: "r", N: nB64, E: eB64}); !ok || k.alg != "RS256" || k.kid != "r" || k.rsa.E != 65537 {
		t.Fatalf("RSA key: %+v %v", k, ok)
	}
	if k, ok := parseJWK(rawJWK{Kty: "EC", Use: "sig", Alg: "ES256", Crv: "P-256", X: x, Y: y}); !ok || k.alg != "ES256" || k.ec == nil {
		t.Fatalf("EC key: %+v %v", k, ok)
	}
	for name, k := range map[string]rawJWK{
		"encryption key":       {Kty: "RSA", Use: "enc", N: nB64, E: eB64},
		"RSA key for ES256":    {Kty: "RSA", Alg: "ES256", N: nB64, E: eB64},
		"RSA n not base64url":  {Kty: "RSA", N: "+/==", E: eB64},
		"RSA e not base64url":  {Kty: "RSA", N: nB64, E: "+/=="},
		"RSA exponent past 31": {Kty: "RSA", N: nB64, E: b64u(big.NewInt(1<<32 + 1).Bytes())},
		"EC key for RS256":     {Kty: "EC", Alg: "RS256", Crv: "P-256", X: x, Y: y},
		"EC P-384":             {Kty: "EC", Crv: "P-384", X: x, Y: y},
		"EC x not base64url":   {Kty: "EC", Crv: "P-256", X: "+/==", Y: y},
		"EC y not base64url":   {Kty: "EC", Crv: "P-256", X: x, Y: "+/=="},
		"symmetric key":        {Kty: "oct"},
	} {
		if got, ok := parseJWK(k); ok {
			t.Errorf("%s accepted as %+v", name, got)
		}
	}
}

func TestOrderedCacheReplacesAndEvictsOldestFirst(t *testing.T) {
	c := newOrderedCache(2)
	c.put("a", map[string]any{"v": 1})
	c.put("a", map[string]any{"v": 2})
	c.put("b", nil)
	if got, ok := c.get("a"); !ok || got["v"] != 2 || c.l.Len() != 2 {
		t.Fatalf("a = %v %v with %d entries", got, ok, c.l.Len())
	}
	c.put("c", nil)
	_, a := c.get("a")
	_, b := c.get("b")
	if _, cOK := c.get("c"); a || !b || !cOK || len(c.m) != 2 {
		t.Fatalf("after eviction a=%v b=%v c=%v size=%d", a, b, cOK, len(c.m))
	}
}
