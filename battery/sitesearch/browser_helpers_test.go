//go:build chromium

package sitesearch

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// searchServer serves searchSite(t, n)'s router through wrap until the
// test ends.
func searchServer(t *testing.T, n int, wrap func(site http.Handler) http.Handler) *httptest.Server {
	t.Helper()
	app, _ := searchSite(t, n)
	server := httptest.NewServer(wrap(app.Router()))
	t.Cleanup(server.Close)
	return server
}
