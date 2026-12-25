package auth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework"
)

// fakeApple is the OIDC fake set up the way Apple answers: email_verified as
// the string "true", and client_secret signed as an ES256 JWT by the team key.
type fakeApple struct {
	*fakeIdP
	key *ecdsa.PrivateKey
	pem []byte
}

func newFakeApple(t *testing.T) *fakeApple {
	t.Helper()
	f := newFakeIdP(t)
	f.clientID, f.omitUserinfoEp = "com.example.web", true
	key := mustECKey(t)
	der := oauthVal(x509.MarshalPKCS8PrivateKey(key))(t)
	return &fakeApple{fakeIdP: f, key: key, pem: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})}
}

func (f *fakeApple) provider(t *testing.T) *AppleProvider {
	t.Helper()
	return oauthVal(NewAppleProvider(AppleConfig{
		ClientID: f.clientID, TeamID: "TEAM123456", KeyID: "KEY1234567",
		PrivateKey: f.pem, RedirectURL: "https://app.example.com/auth/oauth/apple/callback",
		Issuer: f.issuer, HTTPClient: newOIDCTestHTTPClient(t),
	}))(t)
}

func (f *fakeApple) appleClaims(email string) map[string]any {
	c := standardIDClaims(f.issuer, f.clientID)
	delete(c, "name")
	delete(c, "picture")
	c["sub"], c["email"], c["email_verified"] = "001234.abcdef.0987", email, "true"
	return c
}

func (f *fakeApple) checkClientSecret(t *testing.T) {
	t.Helper()
	f.tokenMu.Lock()
	form := f.tokenForm
	f.tokenMu.Unlock()
	if form.Get("client_id") != f.clientID {
		t.Fatalf("client_id = %q", form.Get("client_id"))
	}
	parts := strings.Split(form.Get("client_secret"), ".")
	if len(parts) != 3 {
		t.Fatalf("client_secret is not a JWT: %q", form.Get("client_secret"))
	}
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if len(sig) != 64 || !ecdsa.Verify(&f.key.PublicKey, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Fatal("client_secret not signed by team key")
	}
	var header map[string]string
	var claims map[string]any
	hb, _ := base64.RawURLEncoding.DecodeString(parts[0])
	cb, _ := base64.RawURLEncoding.DecodeString(parts[1])
	_ = json.Unmarshal(hb, &header)
	_ = json.Unmarshal(cb, &claims)
	if header["alg"] != "ES256" || header["kid"] != "KEY1234567" || claims["iss"] != "TEAM123456" || claims["sub"] != f.clientID || claims["aud"] != f.issuer {
		t.Fatalf("header=%v claims=%v", header, claims)
	}
	iat, _ := claims["iat"].(float64)
	exp, _ := claims["exp"].(float64)
	if exp <= iat || exp-iat > (6*30*24*time.Hour).Seconds() {
		t.Fatalf("iat=%v exp=%v", iat, exp)
	}
}

func startAppleFormPost(t *testing.T, h http.Handler, issuer string, extra url.Values) (state string, stateCookie *http.Cookie, target string) {
	t.Helper()
	start := serveReq(h, http.MethodGet, "/auth/oauth/apple", nil)
	loc, _ := url.Parse(start.Header().Get("Location"))
	state, stateCookie = loc.Query().Get("state"), findCookie(start, oauthStateCookie)
	if state == "" || stateCookie == nil || loc.Query().Get("response_mode") != "form_post" {
		t.Fatalf("start: %d %q", start.Code, start.Header().Get("Location"))
	}
	form := url.Values{"code": {"the-code"}, "state": {state}}
	for k, vs := range extra {
		form[k] = vs
	}
	hop := serveForm(h, "/auth/oauth/apple/callback", form, withReqHeader("Sec-Fetch-Site", "cross-site"), withOrigin(issuer))
	wantCode(t, hop, http.StatusOK)
	if findCookie(hop, "session_id") != nil {
		t.Fatal("POST itself must sign in nobody")
	}
	var ok bool
	if target, ok = strings.CutPrefix(hop.Header().Get("Refresh"), "0;url="); !ok || !strings.HasPrefix(target, "/auth/oauth/apple/callback?") {
		t.Fatalf("hop Refresh: %q", hop.Header().Get("Refresh"))
	}
	return state, stateCookie, target
}

func postAppleCrossSite(h http.Handler, issuer, path string) *httptest.ResponseRecorder {
	return serveForm(h, path, url.Values{"code": {"c"}, "state": {"s"}}, withOrigin(issuer), withReqHeader("Sec-Fetch-Site", "cross-site"))
}

func TestApple_AuthURLAsksForFormPost(t *testing.T) {
	f := newFakeApple(t)
	q := oauthVal(url.Parse(f.provider(t).AuthURLWithChallenge("st", "ch")))(t).Query()
	if q.Get("response_mode") != "form_post" || q.Get("scope") != "openid email" ||
		q.Get("client_id") != f.clientID || q.Get("state") != "st" || q.Get("code_challenge") != "ch" {
		t.Fatalf("auth URL query: %v", q)
	}
}

func TestApple_ExchangeSignsClientSecretAndReadsStringVerified(t *testing.T) {
	f := newFakeApple(t)
	f.claims = f.appleClaims("kim@privaterelay.appleid.com")
	p := f.provider(t)
	tok := oauthVal(p.ExchangeCodeWithVerifier(ctxBg(), "the-code", "the-verifier"))(t)
	f.checkClientSecret(t)
	if info := oauthVal(p.FetchUserInfo(ctxBg(), tok.AccessToken))(t); info.Provider != "apple" || info.ID != "001234.abcdef.0987" || info.Email != "kim@privaterelay.appleid.com" || !info.EmailVerified {
		t.Fatalf("info: %+v", info)
	}
}

func TestApple_ConfigRefusals(t *testing.T) {
	f := newFakeApple(t)
	encodePEM := func(der []byte) []byte { return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}) }
	rsaDER, _ := x509.MarshalPKCS8PrivateKey(mustRSAKey(t, 2048))
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	p384DER, _ := x509.MarshalPKCS8PrivateKey(p384)
	good := AppleConfig{ClientID: "c", TeamID: "t", KeyID: "k", PrivateKey: f.pem, RedirectURL: "https://x/cb"}
	for name, mut := range map[string]func(*AppleConfig){
		"no client":   func(c *AppleConfig) { c.ClientID = "" },
		"no team":     func(c *AppleConfig) { c.TeamID = "" },
		"no key id":   func(c *AppleConfig) { c.KeyID = "" },
		"no redirect": func(c *AppleConfig) { c.RedirectURL = "" },
		"not pem":     func(c *AppleConfig) { c.PrivateKey = []byte("hello") },
		"rsa key":     func(c *AppleConfig) { c.PrivateKey = encodePEM(rsaDER) },
		"p-384 key":   func(c *AppleConfig) { c.PrivateKey = encodePEM(p384DER) },
	} {
		c := good
		mut(&c)
		if _, err := NewAppleProvider(c); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	_ = oauthVal(NewAppleProvider(good))(t)
	junk := good
	junk.PrivateKey = encodePEM([]byte("not pkcs8"))
	if _, err := NewAppleProvider(junk); err == nil || !strings.Contains(err.Error(), "PKCS #8") {
		t.Fatalf("non-PKCS8 PEM: %v", err)
	}
}

func TestApple_FormPostCallbackSignsIn(t *testing.T) {
	f := newFakeApple(t)
	f.claims = f.appleClaims("lee@example.com")
	mgr, users := newOAuth2Manager(t, f.provider(t))
	r := mountOAuth2Routes(mgr)
	state, stateCookie, target := startAppleFormPost(t, r, f.issuer, url.Values{"user": {`{"name":{}}`}})
	tu, _ := url.Parse(target)
	if tu.Query().Get("code") != "the-code" || tu.Query().Get("state") != state || tu.Query().Has("user") {
		t.Fatalf("hop target query: %v", tu.Query())
	}
	done := httptest.NewRecorder()
	r.ServeHTTP(done, oauthCallbackReq(target, stateCookie.Value))
	if done.Code != http.StatusFound && done.Code != http.StatusSeeOther {
		t.Fatalf("GET callback: %d %s", done.Code, done.Body)
	}
	mustCookie(t, done, "session_id")
	f.checkClientSecret(t)
	if _, _, err := users.FindByEmail(ctxBg(), "lee@example.com"); err != nil {
		t.Fatalf("account: %v", err)
	}
}

func TestApple_FormPostHopDoesNotBindAnotherBrowser(t *testing.T) {
	f := newFakeApple(t)
	f.claims = f.appleClaims("mo@example.com")
	mgr, _ := newOAuth2Manager(t, f.provider(t))
	r := mountOAuth2Routes(mgr)
	_, _, target := startAppleFormPost(t, r, f.issuer, nil)
	if w := serveReq(r, http.MethodGet, target, nil, withReqHeader("Sec-Fetch-Site", "same-origin")); w.Code != http.StatusBadRequest || findCookie(w, "session_id") != nil {
		t.Fatalf("callback without state cookie: %d", w.Code)
	}
}

func TestOAuthFormPostRouteOnlyForFormPostProviders(t *testing.T) {
	mgr, _ := newOAuth2Manager(t, &mockProvider{name: "github"})
	if w := serveForm(mountOAuth2Routes(mgr), "/auth/oauth/github/callback", url.Values{"code": {"c"}, "state": {"s"}}); w.Code != http.StatusBadRequest || w.Header().Get("Refresh") != "" {
		t.Fatalf("POST callback for redirect provider: %d %q", w.Code, w.Header().Get("Refresh"))
	}
}

func TestBFFPostureLetsFormPostCallbackThrough(t *testing.T) {
	f := newFakeApple(t)
	rig := newAuthRig(t, rigNoInit(), rigPlugins(NewOAuth2Plugin(OAuth2Config{Providers: map[string]OAuth2Provider{"apple": f.provider(t)}, StateSecret: "test-secret-key-state"})))
	app := framework.NewApp(WithBFFPosture(rig.mgr, BFFPostureConfig{AllowedOrigins: []string{"https://app.example.com"}}))
	oauthOK(t, rig.mgr.Init(nil))
	t.Cleanup(func() { _ = rig.mgr.OnStop(ctxBg()) })
	rig.mgr.RegisterRoutes(app.Router())
	app.Router().Post("/auth/oauth/apple/other", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	if w := postAppleCrossSite(app.Router(), f.issuer, "/auth/oauth/apple/callback"); w.Code != http.StatusOK || w.Header().Get("Refresh") == "" {
		t.Fatalf("Apple POST under BFF posture: %d %s", w.Code, w.Body)
	}
	wantCode(t, postAppleCrossSite(app.Router(), f.issuer, "/auth/oauth/apple/other"), http.StatusForbidden)
}

func TestIsFormPostCallback(t *testing.T) {
	for path, want := range map[string]bool{
		"/auth/oauth/apple/callback":     true,
		"/auth/oauth/apple/callback/x":   false,
		"/auth/oauth//callback":          false,
		"/auth/oauth/a/b/callback":       false,
		"/other/oauth/apple/callback":    false,
		"/auth/oauth/apple/link":         false,
		"/auth/oauth/apple/callbackish":  false,
		"/auth/oauth/apple/callback?x=1": false,
	} {
		if got := isFormPostCallback("/auth", path); got != want {
			t.Errorf("%q: %v", path, got)
		}
	}
}

func TestCSRFAuthRoutesLetsFormPostCallbackThrough(t *testing.T) {
	f := newFakeApple(t)
	rig := newAuthRig(t, rigNoInit(), rigCore(), rigPlugins(NewOAuth2Plugin(OAuth2Config{Providers: map[string]OAuth2Provider{"apple": f.provider(t)}, StateSecret: "test-secret-key-state"})))
	app := framework.NewApp()
	app.Use(CSRF(WithCSRFAuthRoutes(rig.mgr)))
	oauthOK(t, rig.mgr.Init(nil))
	t.Cleanup(func() { _ = rig.mgr.OnStop(ctxBg()) })
	rig.mgr.RegisterRoutes(app.Router())
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	app.Router().Post("/auth/oauth/apple/other", ok)
	app.Router().Post("/auth/logout-all", ok)
	app.Router().Delete("/auth/logout", ok)

	if w := postAppleCrossSite(app.Router(), f.issuer, "/auth/oauth/apple/callback"); w.Code != http.StatusOK || w.Header().Get("Refresh") == "" {
		t.Fatalf("Apple POST under CSRF(WithCSRFAuthRoutes): %d %s", w.Code, w.Body)
	}
	for _, path := range []string{"/auth/oauth/apple/other", "/auth/logout-all"} {
		wantCode(t, postAppleCrossSite(app.Router(), f.issuer, path), http.StatusForbidden)
	}
	victim, ck := rig.mintSession("u-victim")
	wantCode(t, serveForm(app.Router(), "/auth/logout", nil, withReqHeader("Sec-Fetch-Site", "cross-site"), withCookie(ck)), http.StatusForbidden)
	_ = oauthVal(rig.mgr.SessionStore().Get(ctxBg(), victim.Token))(t)
	wantCode(t, serveReq(app.Router(), http.MethodDelete, "/auth/logout", nil), http.StatusForbidden)
	wantCode(t, serveForm(app.Router(), "/auth/logout", nil), http.StatusSeeOther)
}
