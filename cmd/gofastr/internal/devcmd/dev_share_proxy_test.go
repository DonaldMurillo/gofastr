package devcmd

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/devpreview"
)

const testPreviewHost = "example-preview.trycloudflare.com"

func testPreview(t *testing.T, routes string, app http.Handler) *previewGateway {
	t.Helper()
	t.Setenv(devpreview.OriginKeyEnv, "test-origin")
	origin := httptest.NewServer(devpreview.Origin(app, nil))
	t.Cleanup(origin.Close)
	ready := &atomic.Bool{}
	ready.Store(true)
	g := newPreviewGateway(strings.TrimPrefix(origin.URL, "http://"), routes, ready, "test-origin", "test-pair", "test-session")
	g.public.Store(&previewPublic{host: testPreviewHost, expires: time.Now().Add(time.Hour)})
	t.Cleanup(g.transport.CloseIdleConnections)
	return g
}

func previewRequest(method, path string) *http.Request {
	r := httptest.NewRequest(method, path, nil)
	r.Host = testPreviewHost
	r.Header.Set("X-Forwarded-Proto", "https")
	return r
}

func previewResponse(g *previewGateway, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	g.ServeHTTP(w, r)
	return w
}

func pairPreview(t *testing.T, g *previewGateway) *http.Cookie {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, previewPairPath, strings.NewReader(url.Values{"code": {"test-pair"}}.Encode()))
	r.Host = testPreviewHost
	r.Header.Set("X-Forwarded-Proto", "https")
	r.Header.Set("Origin", "https://"+testPreviewHost)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := previewResponse(g, r)
	cookies := w.Result().Cookies()
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" || len(cookies) != 1 {
		t.Fatalf("pair response: status %d, headers %v", w.Code, w.Header())
	}
	c := cookies[0]
	if c.Name != previewCookie || !c.Secure || !c.HttpOnly || c.Path != "/" ||
		c.Domain != "" || c.SameSite != http.SameSiteStrictMode || !c.Expires.After(time.Now()) {
		t.Fatal("pairing cookie is missing host, path or expiry restrictions")
	}
	return c
}

func previewAuthApp(t *testing.T) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkPreviewAppHeaders(t, r)
		if r.URL.Path == "/private" {
			if c, err := r.Cookie("app-auth"); err != nil || c.Value != "app-session" {
				http.Error(w, "app login required", http.StatusUnauthorized)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "app-auth", Value: "renewed", Secure: true, HttpOnly: true})
			http.Redirect(w, r, "/assets/logo.png", http.StatusSeeOther)
			return
		}
		_, _ = fmt.Fprint(w, r.URL.Path)
	})
}

func checkPreviewAppHeaders(t *testing.T, r *http.Request) {
	t.Helper()
	if r.Host != testPreviewHost || r.TLS == nil || r.RemoteAddr != "192.0.2.1:0" {
		t.Errorf("origin saw wrong authority, transport or address: %s %s", r.Host, r.RemoteAddr)
	}
	if _, err := r.Cookie(previewCookie); err == nil || r.Header.Get(devpreview.OriginKeyHeader) != "" {
		t.Error("preview credential reached app")
	}
	for _, header := range []string{"X-Forwarded-For", "X-Forwarded-Proto", "X-Forwarded-Host", "Forwarded", "Cf-Connecting-Ip", "X-Original-Url", "X-Original-Proto", "X-Original-Host", "X-Client-Ip"} {
		if r.Header.Get(header) != "" {
			t.Errorf("untrusted header reached app: %s", header)
		}
	}
}

func TestPreviewGatewayPairingAndAppAuth(t *testing.T) {
	g := testPreview(t, "/private,/assets/*", previewAuthApp(t))
	c := pairPreview(t, g)
	r := previewRequest(http.MethodGet, "/private")
	r.AddCookie(c)
	if w := previewResponse(g, r); w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "app login") {
		t.Fatalf("pairing bypassed app auth: %d %s", w.Code, w.Body.String())
	}
	r = previewRequest(http.MethodPost, "/private")
	r.AddCookie(c)
	r.AddCookie(&http.Cookie{Name: "app-auth", Value: "app-session"})
	r.Header.Set("Origin", "https://"+testPreviewHost)
	r.Header.Set("X-Forwarded-For", "127.0.0.1")
	r.Header.Set("X-Forwarded-Host", "localhost")
	r.Header.Set("Forwarded", "for=127.0.0.1;proto=http")
	r.Header.Set("Cf-Connecting-Ip", "127.0.0.1")
	r.Header.Set("X-Original-Url", "/mcp")
	r.Header.Set("X-Original-Proto", "http")
	r.Header.Set("X-Original-Host", "localhost")
	r.Header.Set("X-Client-IP", "127.0.0.1")
	w := previewResponse(g, r)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/assets/logo.png" ||
		len(w.Result().Cookies()) != 1 || w.Result().Cookies()[0].Name != "app-auth" ||
		w.Header().Get(devpreview.OriginReadyHeader) != "" || w.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("app response changed: %d %v", w.Code, w.Header())
	}
	g.ready.Store(false)
	r = previewRequest(http.MethodGet, "/assets/logo.png")
	r.AddCookie(c)
	if w := previewResponse(g, r); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("preview didn't pause for rebuild: %d", w.Code)
	}
	g.ready.Store(true)
	if w := previewResponse(g, r); w.Code != http.StatusOK || w.Body.String() != "/assets/logo.png" {
		t.Fatalf("preview didn't resume after rebuild: %d %s", w.Code, w.Body.String())
	}
}

func TestPreviewGatewayRejectsProtectedRequests(t *testing.T) {
	g := testPreview(t, "/assets/*", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("protected request reached app: %s %s", r.Method, r.URL)
	}))
	c := pairPreview(t, g)
	for _, path := range []string{"/mcp", "/.debug/stats", "/debug/pprof", "/admin", "/credentials", "/__livereload",
		"/__gofastr/local-ca.crt", "/__gofastr/sse", "/.well-known/mcp.json", "/assets/../mcp",
		"/assets/%2e%2e/mcp", "/assets/%2Fadmin", "/assets/admin/panel", "/assets//admin", "/diagnostics"} {
		r := previewRequest(http.MethodGet, path)
		r.AddCookie(c)
		if w := previewResponse(g, r); w.Code != http.StatusNotFound {
			t.Errorf("%s: got %d, want 404", path, w.Code)
		}
	}
	r := previewRequest(http.MethodGet, "/")
	r.RemoteAddr = "127.0.0.1:10000"
	r.Header.Set(devpreview.OriginKeyHeader, "test-origin")
	r.Header.Set("Cf-Connecting-IP", "127.0.0.1")
	if w := previewResponse(g, r); w.Code != http.StatusUnauthorized {
		t.Fatalf("loopback bypassed pairing: %d", w.Code)
	}
	r.AddCookie(c)
	r.Host = "localhost"
	r.Header.Set("X-Forwarded-Host", testPreviewHost)
	if w := previewResponse(g, r); w.Code != http.StatusNotFound {
		t.Fatalf("spoofed Host accepted: %d", w.Code)
	}
	r = previewRequest(http.MethodPost, "/")
	r.AddCookie(c)
	r.Header.Set("Origin", "https://other.trycloudflare.com")
	if w := previewResponse(g, r); w.Code != http.StatusForbidden {
		t.Fatalf("cross-origin write accepted: %d", w.Code)
	}
	r = previewRequest(http.MethodGet, "/")
	r.AddCookie(c)
	r.Header.Set("Upgrade", "websocket")
	if w := previewResponse(g, r); w.Code != http.StatusForbidden {
		t.Fatalf("WebSocket accepted: %d", w.Code)
	}
}

func TestPreviewPairingRefusesCrossOrigin(t *testing.T) {
	g := testPreview(t, "", http.NotFoundHandler())
	for _, origin := range []string{"", "null", "http://" + testPreviewHost, "https://other.trycloudflare.com"} {
		r := httptest.NewRequest(http.MethodPost, previewPairPath, strings.NewReader("code=test-pair"))
		r.Host = testPreviewHost
		r.Header.Set("X-Forwarded-Proto", "https")
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if w := previewResponse(g, r); w.Code != http.StatusForbidden || w.Header().Get("Set-Cookie") != "" {
			t.Errorf("pairing accepted origin %q: %d", origin, w.Code)
		}
	}
}

func TestPreviewPairingRejectsInvalidCode(t *testing.T) {
	g := testPreview(t, "", http.NotFoundHandler())
	for _, code := range []string{"", "test-invalid"} {
		r := previewRequest(http.MethodPost, previewPairPath)
		r.Body = io.NopCloser(strings.NewReader(url.Values{"code": {code}}.Encode()))
		r.Header.Set("Origin", "https://"+testPreviewHost)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := previewResponse(g, r)
		if w.Code != http.StatusUnauthorized || w.Header().Get("Set-Cookie") != "" {
			t.Errorf("invalid pairing code was not rejected: status %d", w.Code)
		}
	}
}

func TestPreviewGatewayExpiresAndRevokes(t *testing.T) {
	g := testPreview(t, "", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("expired or revoked access reached app")
	}))
	c := pairPreview(t, g)
	r := previewRequest(http.MethodGet, "/")
	r.AddCookie(c)
	g.public.Store(&previewPublic{host: testPreviewHost, expires: time.Now().Add(-time.Second)})
	if w := previewResponse(g, r); w.Code != http.StatusGone {
		t.Fatalf("expired session accepted: %d", w.Code)
	}
	g.public.Store(nil)
	if w := previewResponse(g, r); w.Code != http.StatusNotFound {
		t.Fatalf("revoked session accepted: %d", w.Code)
	}
	restarted := testPreview(t, "", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("previous run's session reached app")
	}))
	restarted.session = "new-session"
	if w := previewResponse(restarted, r); w.Code != http.StatusUnauthorized {
		t.Fatalf("previous run's session accepted: %d", w.Code)
	}
}

// previewReaches reports the status of a paired GET or HEAD for path and
// whether the request reached the app.
func previewReaches(t *testing.T, g *previewGateway, c *http.Cookie, called *atomic.Int32, method, path string) (int, bool) {
	t.Helper()
	before := called.Load()
	r := previewRequest(method, path)
	r.AddCookie(c)
	w := previewResponse(g, r)
	return w.Code, called.Load() != before
}

func countingApp(called *atomic.Int32) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called.Add(1)
		_, _ = fmt.Fprint(w, r.URL.Path)
	})
}

func TestPreviewGatewayAllowsOnlyNormalizedPaths(t *testing.T) {
	var called atomic.Int32
	g := testPreview(t, "/assets/*", countingApp(&called))
	c := pairPreview(t, g)
	if code, reached := previewReaches(t, g, c, &called, http.MethodGet, "/assets/logo.png"); code != http.StatusOK || !reached {
		t.Fatalf("/assets/logo.png: got %d (reached app %v), want 200 from the app", code, reached)
	}
	for _, path := range []string{"/assets//logo.png", "/assets/./logo.png"} {
		if code, reached := previewReaches(t, g, c, &called, http.MethodGet, path); code != http.StatusNotFound || reached {
			t.Errorf("%s: got %d (reached app %v), want 404 before the app", path, code, reached)
		}
	}
}

func TestPreviewGatewayServesRuntimeModules(t *testing.T) {
	var called atomic.Int32
	g := testPreview(t, "", countingApp(&called))
	c := pairPreview(t, g)
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		for _, path := range []string{"/__gofastr/runtime/headless-menu.js", "/__gofastr/runtime/rpc.js", "/__gofastr/runtime/site_ping.js"} {
			if code, reached := previewReaches(t, g, c, &called, method, path); code != http.StatusOK || !reached {
				t.Errorf("%s %s: got %d (reached app %v), want 200 from the app", method, path, code, reached)
			}
		}
	}
	for _, path := range []string{"/__gofastr/runtime/", "/__gofastr/runtime/.js", "/__gofastr/runtime/menu.css",
		"/__gofastr/runtime/a.b.js", "/__gofastr/runtime/x/y.js", "/__gofastr/runtime/../admin.js",
		"/__gofastr/runtime/%2e%2e.js", "/__gofastr/runtime/menu.js/", "/__gofastr/runtimeX/menu.js",
		"/__gofastr/action", "/__gofastr/session", "/__gofastr/sse"} {
		if code, reached := previewReaches(t, g, c, &called, http.MethodGet, path); code != http.StatusNotFound || reached {
			t.Errorf("%s: got %d (reached app %v), want 404 before the app", path, code, reached)
		}
	}
	r := previewRequest(http.MethodPost, "/__gofastr/runtime/headless-menu.js")
	r.AddCookie(c)
	r.Header.Set("Origin", "https://"+testPreviewHost)
	before := called.Load()
	if w := previewResponse(g, r); w.Code != http.StatusNotFound || called.Load() != before {
		t.Fatalf("POST to a runtime module: got %d, want 404 before the app", w.Code)
	}
}

func TestPreviewLoginPolicyHashesItsStyle(t *testing.T) {
	for i, page := range previewLoginPages() {
		_, rest, _ := strings.Cut(page.markup, "<style>")
		css, _, closed := strings.Cut(rest, "</style>")
		if !closed || strings.Count(page.markup, "<style") != 1 || css == "" {
			t.Fatalf("page %d: want exactly one non-empty <style> block", i)
		}
		sum := sha256.Sum256([]byte(css))
		want := "style-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "';"
		if !strings.Contains(page.policy, want) {
			t.Errorf("page %d: policy %q does not allow its <style> bytes (%s)", i, page.policy, want)
		}
	}
}
