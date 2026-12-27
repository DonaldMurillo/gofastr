package setup

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
)

func crossSiteGet(h http.Handler, target string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	req.Header.Set("Sec-Fetch-Dest", "document")
	h.ServeHTTP(w, req)
	return w
}

func extractTokenFromURL(t *testing.T, setupURL string) string {
	t.Helper()
	u, err := url.Parse(setupURL)
	if err != nil {
		t.Fatalf("parse setup URL: %v", err)
	}
	tok := u.Query().Get("token")
	if tok == "" {
		t.Fatal("setup URL has no token")
	}
	return tok
}

func tokenStillGood(t *testing.T, h http.Handler, link, after string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, link, nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("after %s: status=%d, want 303", after, rec.Code)
	}
}

func getWithCookie(h http.Handler, target string, c *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.AddCookie(c)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestToken_RequiredByDefault(t *testing.T) {
	done := false
	h := buildTestRunner(t, false, &done).Handler(func() {}, nil, nil)
	if w := doGet(h, "/setup"); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without cookie, got %d", w.Code)
	}
}

func TestToken_ValidTokenSetsCookie(t *testing.T) {
	done := false
	r := buildTestRunner(t, false, &done)
	h := r.Handler(func() {}, nil, nil)
	tok := r.token
	w := doGet(h, "/setup?token="+tok)
	if got := w.Result().Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/setup" {
		t.Fatalf("status=%d location=%q, want 303 /setup", w.Code, w.Header().Get("Location"))
	}
	c := setupCookieFrom(w)
	if c == nil || c.Value == "" {
		t.Fatal("expected non-empty setup cookie")
	}
	if c.Value == tok {
		t.Error("SECURITY: setup cookie carries URL token verbatim")
	}
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
		t.Errorf("cookie HttpOnly=%v SameSite=%v, want true and Strict", c.HttpOnly, c.SameSite)
	}
}

func TestToken_WrongTokenReturns403(t *testing.T) {
	done := false
	r := buildTestRunner(t, false, &done)
	h := r.Handler(func() {}, nil, nil)
	last := "0"
	if strings.HasSuffix(r.token, last) {
		last = "1"
	}
	for _, tc := range []struct{ name, token string }{
		{"short token", "deadbeef"},
		{"one digit changed", r.token[:len(r.token)-1] + last},
	} {
		w := doGet(h, "/setup?token="+tc.token)
		if got := w.Result().Header.Get("Cache-Control"); got != "no-store" {
			t.Errorf("Cache-Control = %q, want no-store", got)
		}
		if w.Code != http.StatusForbidden {
			t.Fatalf("%s: expected 403, got %d", tc.name, w.Code)
		}
	}
}

func TestToken_CookieGrantsAccess(t *testing.T) {
	done := false
	r := buildTestRunner(t, false, &done)
	h := r.Handler(func() {}, nil, nil)
	c := exchangeCookie(t, h, r.token)
	if w := getWithCookie(h, "/setup", c); w.Code != http.StatusOK {
		t.Fatalf("expected 200 with cookie, got %d", w.Code)
	}
}

func TestToken_DisableTokenSkipsAuth(t *testing.T) {
	done := false
	h := buildTestRunner(t, true, &done).Handler(func() {}, nil, nil)
	if w := doGet(h, "/setup"); w.Code != http.StatusOK {
		t.Fatalf("expected 200 with DisableToken, got %d", w.Code)
	}
}

func TestToken_DisableTokenNoTokenInURL(t *testing.T) {
	done := false
	r := buildTestRunner(t, true, &done)
	_ = r.Handler(func() {}, nil, nil)
	if u := r.SetupURL("http", "localhost:8080"); strings.Contains(u, "token=") {
		t.Fatalf("DisableToken must not include token in URL, got %s", u)
	}
}

func TestToken_URLIncludesToken(t *testing.T) {
	done := false
	r := buildTestRunner(t, false, &done)
	_ = r.Handler(func() {}, nil, nil)
	if u := r.SetupURL("http", "localhost:8080"); !strings.Contains(u, "token="+r.token) {
		t.Fatalf("expected token in URL, got %s", u)
	}
}

func TestCrossSite_RejectedOnPost(t *testing.T) {
	done := false
	h := buildTestRunner(t, true, &done).Handler(func() {}, nil, nil)
	if w := doPost(h, "/setup", "FOO=bar", map[string]string{"Sec-Fetch-Site": "cross-site"}); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", w.Code)
	}
}

func TestCrossSite_SameOriginAllowed(t *testing.T) {
	done := false
	h := buildTestRunner(t, true, &done).Handler(func() {}, nil, nil)
	if w := doPost(h, "/setup", "FOO=bar", map[string]string{"Sec-Fetch-Site": "same-origin"}); w.Code == http.StatusForbidden {
		t.Fatal("same-origin POST must not be rejected")
	}
}

func TestCrossSite_NoFetchMetadataAllowed(t *testing.T) {
	done := false
	h := buildTestRunner(t, true, &done).Handler(func() {}, nil, nil)
	if w := doPost(h, "/setup", "FOO=bar", nil); w.Code == http.StatusForbidden {
		t.Fatal("POST without Fetch Metadata must not be rejected")
	}
}

func TestCrossSite_DifferentOriginRejected(t *testing.T) {
	done := false
	h := buildTestRunner(t, true, &done).Handler(func() {}, nil, nil)
	if w := doPost(h, "/setup", "FOO=bar", map[string]string{"Origin": "http://evil.com"}); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", w.Code)
	}
}

func TestCookie_SecureFlagFromRequest(t *testing.T) {
	for _, tt := range []struct {
		name, proto string
		tls         bool
		trusted     []string
		wantSecure  bool
	}{
		{"plain_http", "", false, nil, false},
		{"direct_tls", "", true, nil, true},
		{"forwarded_https_from_trusted_proxy", "https", false, []string{"192.0.2.0/24"}, true},
		{"forwarded_http_from_trusted_proxy", "http", false, []string{"192.0.2.0/24"}, false},
		{"forwarded_https_from_untrusted_peer", "https", false, nil, false},
		{"forwarded_https_from_unlisted_peer", "https", false, []string{"10.0.0.1"}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, "/setup", nil)
			r = r.WithContext(clientip.WithTrusted(r.Context(), clientip.ParseProxies(tt.trusted)))
			if tt.tls {
				r.TLS = &tls.ConnectionState{}
			}
			if tt.proto != "" {
				r.Header.Set("X-Forwarded-Proto", tt.proto)
			}
			setSetupCookie(w, r, "secret", false)
			if cs := w.Result().Cookies(); len(cs) != 1 || cs[0].Secure != tt.wantSecure {
				t.Fatalf("cookies=%v, want 1 cookie with Secure=%v", cs, tt.wantSecure)
			}
		})
	}
}

func TestCookie_TrustAnyForwardedHTTPSOptOut(t *testing.T) {
	for _, tc := range []struct {
		name   string
		optOut bool
		protos []string
		want   bool
	}{
		{"default ignores unlisted https", false, []string{"https"}, false},
		{"opt-out rejects missing forwarded proto", true, nil, false},
		{"opt-out honors unlisted https", true, []string{"https"}, true},
		{"opt-out honors uppercase HTTPS", true, []string{"HTTPS"}, true},
		{"opt-out rejects http", true, []string{"http"}, false},
		{"opt-out rejects 5-byte non-https", true, []string{"httpx"}, false},
		{"opt-out rejects list", true, []string{"https,http"}, false},
		{"opt-out rejects disagreeing lines", true, []string{"https", "http"}, false},
		{"opt-out rejects homoglyph", true, []string{"http\u017f"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, "/setup", nil)
			for _, p := range tc.protos {
				r.Header.Add("X-Forwarded-Proto", p)
			}
			setSetupCookie(w, r, "secret", tc.optOut)
			if cs := w.Result().Cookies(); len(cs) != 1 || cs[0].Secure != tc.want {
				t.Fatalf("Secure=%v, want %v", cs, tc.want)
			}
		})
	}
	runner := New(Config{Complete: func(context.Context) (bool, error) { return false, nil }, TrustAnyForwardedHTTPS: true})
	h := runner.Handler(func() {}, nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/setup?token="+runner.token, nil)
	req.Header.Set("Sec-Fetch-Site", "none")
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if cs := rec.Result().Cookies(); len(cs) != 1 || !cs[0].Secure {
		t.Fatalf("exchange with TrustAnyForwardedHTTPS: status=%d cookies=%v, want Secure=true", rec.Code, cs)
	}
}

func TestCookie_HTTPExchangeFlowWithJar(t *testing.T) {
	done := false
	r := buildTestRunner(t, false, &done)
	h := r.Handler(func() {}, nil, nil)
	tok := extractTokenFromURL(t, r.SetupURL("http", "127.0.0.1:8080"))
	server := httptest.NewServer(h)
	defer server.Close()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar: %v", err)
	}
	client := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	resp, err := client.Get(server.URL + "/setup?token=" + tok)
	if err != nil {
		t.Fatalf("hop: %v", err)
	}
	resp.Body.Close()
	reload, ok := strings.CutPrefix(resp.Header.Get("Refresh"), "0;url=")
	if resp.StatusCode != http.StatusOK || !ok {
		t.Fatalf("first load: status=%d Refresh=%q", resp.StatusCode, resp.Header.Get("Refresh"))
	}
	resp, err = client.Get(server.URL + reload)
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("exchange expected 303, got %d", resp.StatusCode)
	}
	resp, err = client.Get(server.URL + "/setup")
	if err != nil {
		t.Fatalf("get /setup: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /setup after exchange expected 200, got %d", resp.StatusCode)
	}
}

func TestToken_SingleUse_SecondExchangeForbidden(t *testing.T) {
	done := false
	r := buildTestRunner(t, false, &done)
	h := r.Handler(func() {}, nil, nil)
	tok := extractTokenFromURL(t, r.SetupURL("http", "127.0.0.1:8080"))
	if w := doGet(h, "/setup?token="+tok); w.Code != http.StatusSeeOther {
		t.Fatalf("first exchange expected 303, got %d", w.Code)
	}
	if w := doGet(h, "/setup?token="+tok); w.Code != http.StatusForbidden {
		t.Fatalf("second exchange expected 403, got %d", w.Code)
	}
}

func TestToken_SingleUse_CookieSurvives(t *testing.T) {
	done := false
	r := buildTestRunner(t, false, &done)
	h := r.Handler(func() {}, nil, nil)
	tok := r.token
	c := exchangeCookie(t, h, tok)
	if r.token != "" {
		t.Fatal("token should be empty after exchange")
	}
	if w := getWithCookie(h, "/setup", c); w.Code != http.StatusOK {
		t.Fatalf("GET /setup with cookie expected 200, got %d", w.Code)
	}
	if w := doGet(h, "/setup?token="+tok); w.Code != http.StatusForbidden {
		t.Fatalf("second exchange expected 403, got %d", w.Code)
	}
}

func TestToken_SingleUse_RestartMintsFresh(t *testing.T) {
	done := false
	r := buildTestRunner(t, false, &done)
	h := r.Handler(func() {}, nil, nil)
	firstTok := r.token
	if w := doGet(h, "/setup?token="+firstTok); w.Code != http.StatusSeeOther {
		t.Fatalf("first exchange expected 303, got %d", w.Code)
	}
	r2 := buildTestRunner(t, false, &done)
	h2 := r2.Handler(func() {}, nil, nil)
	if r2.token == "" || r2.token == firstTok {
		t.Fatalf("restarted token = %q, want fresh non-empty token", r2.token)
	}
	if w := doGet(h2, "/setup?token="+r2.token); w.Code != http.StatusSeeOther {
		t.Fatalf("fresh exchange expected 303, got %d", w.Code)
	}
}

func TestCrossSiteArrivalKeepsToken(t *testing.T) {
	done := false
	r := buildTestRunner(t, false, &done)
	h := r.Handler(func() {}, nil, nil)
	link := "/setup?token=" + r.token

	w := crossSiteGet(h, link)
	if w.Code != http.StatusOK || len(w.Result().Cookies()) != 0 {
		t.Fatalf("cross-site arrival: status=%d cookies=%d, want 200 with 0 cookies", w.Code, len(w.Result().Cookies()))
	}
	if w.Header().Get("Refresh") != "0;url="+link || w.Header().Get("Referrer-Policy") != "no-referrer" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unexpected hop headers: %v", w.Header())
	}
	if !strings.Contains(w.Body.String(), `href="`+link+`"`) {
		t.Fatalf("hop page has no link:\n%s", w.Body.String())
	}

	follow := httptest.NewRequest(http.MethodGet, link, nil)
	follow.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, follow)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("reload answered %d, want 303", rec.Code)
	}
	c := setupCookieFrom(rec)
	if c == nil {
		t.Fatal("exchange set no setup cookie")
	}
	if w := getWithCookie(h, "/setup", c); w.Code != http.StatusOK {
		t.Fatalf("GET /setup with cookie answered %d, want 200", w.Code)
	}
}

func TestCrossSiteArrivalIsNoTokenOracle(t *testing.T) {
	done := false
	r := buildTestRunner(t, false, &done)
	h := r.Handler(func() {}, nil, nil)
	good := crossSiteGet(h, "/setup?token="+r.token)
	bad := crossSiteGet(h, "/setup?token="+strings.Repeat("0", len(r.token)))
	if good.Code != bad.Code {
		t.Fatalf("good=%d bad=%d: hop tells them apart", good.Code, bad.Code)
	}
}

func TestCrossSiteArrivalRefusesForeignTarget(t *testing.T) {
	done := false
	r := buildTestRunner(t, false, &done)
	h := r.Handler(func() {}, nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/setup?token="+r.token, nil)
	req.URL.Path = "//evil.example/setup"
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if got := w.Header().Get("Refresh"); got != "" {
		t.Fatalf("Refresh = %q for scheme-relative path", got)
	}
}

func TestCrossSiteArrivalRefusesEncodedForeignTarget(t *testing.T) {
	for _, path := range []string{"/%5C%5Cevil.example/x", "/%5Cevil.example", "/%2F%2Fevil.example/x"} {
		done := false
		r := buildTestRunner(t, false, &done)
		h := r.Handler(func() {}, nil, nil)
		w := crossSiteGet(h, path+"?token="+r.token)
		if got := w.Header().Get("Refresh"); got != "" || strings.Contains(w.Body.String(), "evil.example") {
			t.Errorf("%s: Refresh=%q body=%q", path, got, w.Body.String())
		}
	}
}

func TestSetupPagesRefuseFraming(t *testing.T) {
	done := false
	r := buildTestRunner(t, false, &done)
	h := r.Handler(func() {}, nil, nil)
	link := "/setup?token=" + r.token

	framed := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, link, nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	req.Header.Set("Sec-Fetch-Dest", "iframe")
	h.ServeHTTP(framed, req)
	if got := framed.Header().Get("Refresh"); got != "" {
		t.Errorf("framed arrival got hop Refresh=%q", got)
	}

	hop := crossSiteGet(h, link)
	if hop.Header().Get("Refresh") == "" || hop.Header().Get("X-Frame-Options") != "DENY" ||
		!strings.Contains(hop.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Fatalf("unexpected hop headers: %v", hop.Header())
	}
}

func TestCrossSiteSubresourceDoesNotSpendToken(t *testing.T) {
	for _, dest := range []string{"iframe", "image", "empty"} {
		done := false
		r := buildTestRunner(t, false, &done)
		h := r.Handler(func() {}, nil, nil)
		link := "/setup?token=" + r.token
		req := httptest.NewRequest(http.MethodGet, link, nil)
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		req.Header.Set("Sec-Fetch-Dest", dest)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden || len(w.Result().Cookies()) != 0 || w.Header().Get("Refresh") != "" {
			t.Errorf("dest %s: status=%d cookies=%d Refresh=%q", dest, w.Code, len(w.Result().Cookies()), w.Header().Get("Refresh"))
		}
		tokenStillGood(t, h, link, "cross-site "+dest)
	}
	done := false
	r := buildTestRunner(t, false, &done)
	h := r.Handler(func() {}, nil, nil)
	if w := crossSiteGet(h, "/%5C%5Cevil.example/x?token="+r.token); w.Code != http.StatusForbidden {
		t.Errorf("unsafe path: status=%d, want 403", w.Code)
	}
	tokenStillGood(t, h, "/setup?token="+r.token, "unsafe path")
}

func TestHopUnderLocalePrefixReloadsSamePath(t *testing.T) {
	done := false
	r := buildTestRunner(t, false, &done)
	h := r.Handler(func() {}, nil, nil)
	link := "/es/setup?token=" + r.token
	w := crossSiteGet(h, link)
	if got := w.Header().Get("Refresh"); w.Code != http.StatusOK || got != "0;url="+link {
		t.Fatalf("got %d Refresh=%q, want 200 reloading %s", w.Code, got, link)
	}
	if !strings.Contains(w.Body.String(), `href="`+link+`"`) || strings.Contains(w.Body.String(), "/es/es/") {
		t.Fatalf("hop page does not link same path:\n%s", w.Body.String())
	}
}

func TestNoFetchMetadataClickHops(t *testing.T) {
	done := false
	r := buildTestRunner(t, false, &done)
	h := r.Handler(func() {}, nil, nil)
	link := "/setup?token=" + r.token

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, link, nil))
	if w.Code != http.StatusOK || len(w.Result().Cookies()) != 0 {
		t.Fatalf("no-FM click = %d with %d cookies, want 200 hop", w.Code, len(w.Result().Cookies()))
	}
	reload := link + "&" + handler.SameSiteHopParam + "=1"
	if got := w.Header().Get("Refresh"); got != "0;url="+reload {
		t.Fatalf("hop Refresh = %q, want 0;url=%s", got, reload)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, reload, nil))
	if w.Code != http.StatusSeeOther || len(w.Result().Cookies()) == 0 || strings.Contains(w.Header().Get("Location"), "token=") {
		t.Fatalf("hop reload = %d cookies=%d loc=%q", w.Code, len(w.Result().Cookies()), w.Header().Get("Location"))
	}
}

func TestSetupRedSameSiteOriginRefused(t *testing.T) {
	var ran bool
	var gotEmail, gotPassword string
	r := New(Config{
		Complete: func(context.Context) (bool, error) { return false, nil },
		Steps: []Step{{
			Name: "Create Admin",
			Fields: []Field{
				{Name: "ADMIN_EMAIL", Label: i18n.Define("setup_test.admin_email", "Admin email")},
				{Name: "ADMIN_PASSWORD", Label: i18n.Define("setup_test.admin_password", "Admin password"), Secret: true},
			},
			Run: func(_ context.Context, values map[string]string) error {
				ran, gotEmail, gotPassword = true, values["ADMIN_EMAIL"], values["ADMIN_PASSWORD"]
				return nil
			},
		}},
	})
	h := r.Handler(func() {}, nil, nil)
	cookie := exchangeCookie(t, h, r.token)

	form := url.Values{"ADMIN_EMAIL": {"attacker@evil.example"}, "ADMIN_PASSWORD": {"Str0ngPass!x"}}
	req := httptest.NewRequest(http.MethodPost, "/setup", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Host = "app.example.com"
	req.Header.Set("Sec-Fetch-Site", "same-site")
	req.Header.Set("Origin", "https://evil.example.com")
	req.AddCookie(cookie)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden || ran {
		t.Errorf("SECURITY: [setup-samesite-csrf] returned %d ran=%v (email %q pw %q), want 403 and ran=false", w.Code, ran, gotEmail, gotPassword)
	}
}
