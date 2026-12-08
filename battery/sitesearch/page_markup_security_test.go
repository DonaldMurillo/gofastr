//go:build chromium

package sitesearch

import (
	"net/http"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func TestPageUsesKernelMarkup(t *testing.T) {
	for _, markup := range []string{"", "2", "future-9"} {
		name := markup
		if name == "" {
			name = "older kernel"
		}
		t.Run(name, func(t *testing.T) { usesKernelMarkup(t, markup) })
	}
}

func usesKernelMarkup(t *testing.T, markup string) {
	received := make(chan string, 1)
	server := searchServer(t, 3, func(site http.Handler) http.Handler { return reportMarkup(received, site) })
	ctx := chromedptest.Context(t)
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(server.URL+"/search"),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.['sitesearch-page']`),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr._markup = `+jsString(markup)+`;`),
		typeQuery("valid"),
	)
	select {
	case got := <-received:
		if got != markup {
			t.Fatalf("markup header = %q, live kernel supports %q", got, markup)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("typing never fetched search results")
	}
}

// reportMarkup sends the first navigate request's X-Gofastr-Markup on
// received and serves every request from site.
func reportMarkup(received chan<- string, site http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Gofastr-Navigate") != "" {
			select {
			case received <- r.Header.Get("X-Gofastr-Markup"):
			default:
			}
		}
		site.ServeHTTP(w, r)
	})
}
