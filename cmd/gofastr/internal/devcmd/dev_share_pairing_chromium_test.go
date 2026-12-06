//go:build chromium

package devcmd

import (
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
	app := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch {
		case r.URL.Path == "/login" && r.Method == http.MethodGet:
			fmt.Fprint(w, `<form method="post"><input name="password" type="password" required><button>Sign in</button></form>`)
		case r.URL.Path == "/login" && r.Method == http.MethodPost:
			if r.FormValue("password") != "test-app-password" {
				http.Error(w, "App sign-in failed", http.StatusUnauthorized)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "app-session", Value: "test-authenticated", Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
			http.Redirect(w, r, "/private", http.StatusSeeOther)
		case r.URL.Path == "/private":
			if c, err := r.Cookie("app-session"); err != nil || c.Value != "test-authenticated" {
				http.Error(w, "App login required", http.StatusUnauthorized)
				return
			}
			fmt.Fprint(w, "<h1>Signed-in page reached</h1>")
		default:
			fmt.Fprint(w, "<h1>Local preview app reached</h1>")
		}
	})
	g := testPreview(t, "/login,/private", middleware.SecurityHeaders(middleware.SecurityHeadersConfig{})(app))
	edge := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("X-Forwarded-Proto", "https")
		g.ServeHTTP(w, r)
	}))
	defer edge.Close()
	g.public.Store(&previewPublic{host: strings.TrimPrefix(edge.URL, "https://"), expires: time.Now().Add(time.Minute)})
	browserPath := chromedptest.BrowserPath(t)
	ctx := chromedptest.Context(t, chromedptest.AllocatorOptions(
		chromedp.ExecPath(browserPath),
		chromedp.Flag("ignore-certificate-errors", true),
	))
	var summary []string
	for _, tc := range []struct {
		name, code string
		shouldOpen bool
	}{
		{"wrong PIN", "test-invalid", false}, {"correct PIN", "test-pair", true},
	} {
		if err := chromedp.Run(ctx, chromedp.Navigate(edge.URL), chromedp.WaitVisible("input[name=code]"), chromedp.SetValue("input[name=code]", tc.code)); err != nil {
			t.Fatalf("%s load: %v", tc.name, err)
		}
		response, err := chromedp.RunResponse(ctx, chromedp.Click("form button"))
		if err != nil || response == nil {
			t.Fatalf("%s submit: response available=%t error=%v", tc.name, response != nil, err)
		}
		var body string
		if err := chromedp.Run(ctx, chromedp.Text("body", &body)); err != nil {
			t.Fatal(err)
		}
		opened := strings.Contains(body, "Local preview app reached")
		t.Logf("%s: HTTP %d, app opened=%t", tc.name, int(response.Status), opened)
		if opened != tc.shouldOpen || (!tc.shouldOpen && response.Status != 401) {
			summary = append(summary, fmt.Sprintf("%s: got HTTP %d, app opened=%t", tc.name, int(response.Status), opened))
		}
	}
	if len(summary) > 0 {
		t.Fatal(strings.Join(summary, "; "))
	}

	denied, err := chromedp.RunResponse(ctx, chromedp.Navigate(edge.URL+"/private"))
	if err != nil || denied == nil || int(denied.Status) != http.StatusUnauthorized {
		t.Fatalf("pairing must not replace app authentication; response=%v error=%v", denied, err)
	}
	if err := chromedp.Run(ctx, chromedp.Navigate(edge.URL+"/login"), chromedp.WaitVisible("input[name=password]"), chromedp.SetValue("input[name=password]", "test-app-password")); err != nil {
		t.Fatal(err)
	}
	response, err := chromedp.RunResponse(ctx, chromedp.Click("form button"))
	if err != nil || response == nil {
		t.Fatalf("app sign-in submit: response available=%t error=%v", response != nil, err)
	}
	var body string
	if err := chromedp.Run(ctx, chromedp.Text("body", &body)); err != nil {
		t.Fatal(err)
	}
	opened := strings.Contains(body, "Signed-in page reached")
	t.Logf("app sign-in: HTTP %d, private page opened=%t", int(response.Status), opened)
	if int(response.Status) != http.StatusOK || !opened {
		t.Fatal("native app sign-in did not reach the authenticated page")
	}
}
