//go:build chromium

package devcmd

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// A native form submit lets Chromium choose the Origin header, unlike the
// httptest requests. The local TLS server models the Cloudflare HTTPS edge.
func TestPreviewNativeBrowserPairing(t *testing.T) {
	g := testPreview(t, "", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "<h1>Local preview app reached</h1>")
	}))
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
}
