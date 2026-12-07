//go:build chromium

package sitesearch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/chromedp/chromedp"
)

// mustDo runs actions on ctx and stops the test on the first error.
func mustDo(t *testing.T, ctx context.Context, actions ...chromedp.Action[chromedp.Void]) {
	t.Helper()
	if err := chromedp.Do(ctx, actions...); err != nil {
		t.Fatal(err)
	}
}

// searchServer serves searchSite(t, n)'s router through wrap until the
// test ends.
func searchServer(t *testing.T, n int, wrap func(site http.Handler) http.Handler) *httptest.Server {
	t.Helper()
	app, _ := searchSite(t, n)
	server := httptest.NewServer(wrap(app.Router()))
	t.Cleanup(server.Close)
	return server
}
