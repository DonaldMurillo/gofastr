//go:build chromium

package devcmd

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// A native form submit lets Chromium choose the Origin header, unlike the
// httptest requests. The local TLS server models the Cloudflare HTTPS edge.
func TestPreviewNativeBrowserPairing(t *testing.T) {
	browserPath := chromedptest.BrowserPath(t)
	app := middleware.SecurityHeaders(middleware.SecurityHeadersConfig{})(http.HandlerFunc(browserPreviewApp))
	g := testPreview(t, "/login,/private", app)
	edge := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("X-Forwarded-Proto", "https")
		g.ServeHTTP(w, r)
	}))
	defer edge.Close()
	g.public.Store(&previewPublic{host: strings.TrimPrefix(edge.URL, "https://"), expires: time.Now().Add(time.Minute)})
	ctx := chromedptest.Context(t, chromedptest.AllocatorOptions(
		chromedp.ExecPath(browserPath),
		chromedp.Flag("ignore-certificate-errors", true),
	))

	assertBrowserPreviewForm(t, ctx, edge.URL, "code", "test-invalid", http.StatusUnauthorized, "GoFastr preview")
	assertBrowserPreviewForm(t, ctx, edge.URL, "code", "test-pair", http.StatusOK, "Local preview app reached")
	assertPreviewAppSignIn(t, ctx, edge.URL)
}

func browserPreviewApp(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	switch r.URL.Path {
	case "/login":
		browserPreviewLogin(w, r)
	case "/private":
		if c, err := r.Cookie("app-session"); err != nil || c.Value != "test-authenticated" {
			http.Error(w, "App login required", http.StatusUnauthorized)
			return
		}
		_, _ = fmt.Fprint(w, "<h1>Signed-in page reached</h1>")
	default:
		_, _ = fmt.Fprint(w, "<h1>Local preview app reached</h1>")
	}
}

func browserPreviewLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		_, _ = fmt.Fprint(w, `<form method="post"><input name="password" type="password" required><button>Sign in</button></form>`)
		return
	}
	if r.Method != http.MethodPost || r.FormValue("password") != "test-app-password" {
		http.Error(w, "App sign-in failed", http.StatusUnauthorized)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: "app-session", Value: "test-authenticated", Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	http.Redirect(w, r, "/private", http.StatusSeeOther)
}

func assertPreviewAppSignIn(t *testing.T, ctx context.Context, edgeURL string) {
	t.Helper()
	denied, err := chromedp.RunResponse(ctx, chromedp.Navigate(edgeURL+"/private"))
	if err != nil || denied == nil {
		t.Fatalf("check private route before sign-in: %v", err)
	}
	if int(denied.Status) != http.StatusUnauthorized {
		t.Fatalf("pairing must not replace app authentication: got HTTP %d", int(denied.Status))
	}
	assertBrowserPreviewForm(t, ctx, edgeURL+"/login", "password", "test-app-password", http.StatusOK, "Signed-in page reached")
}

func assertBrowserPreviewForm(t *testing.T, ctx context.Context, address, field, value string, wantStatus int, wantBody string) {
	t.Helper()
	selector := "input[name=" + field + "]"
	if err := chromedp.Run(ctx, chromedp.Navigate(address), chromedp.WaitVisible(selector), chromedp.SetValue(selector, value)); err != nil {
		t.Fatalf("load %s form: %v", field, err)
	}
	response, err := chromedp.RunResponse(ctx, chromedp.Click("form button"))
	if err != nil || response == nil {
		t.Fatalf("submit %s form, response available=%t: %v", field, response != nil, err)
	}
	var body string
	if err := chromedp.Run(ctx, chromedp.Text("body", &body)); err != nil {
		t.Fatal(err)
	}
	status := int(response.Status)
	t.Logf("%s form: HTTP %d", field, status)
	if status != wantStatus || !strings.Contains(body, wantBody) {
		t.Fatalf("%s form: got HTTP %d with body %q, want HTTP %d containing %q", field, status, body, wantStatus, wantBody)
	}
}
