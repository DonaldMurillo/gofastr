package mcpserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/mcp"
)

func TestMCPPostContentTypeParity(t *testing.T) {
	s, _, _ := newTestServer(t)
	h, bearer := newAuthedHandler(t, s)
	harness := httptest.NewServer(h)
	defer harness.Close()
	core := httptest.NewServer(mcp.NewServer())
	defer core.Close()
	body := `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	for _, ct := range []string{
		"", "application/json", "Application/JSON; charset=utf-8", "application/vnd.api+json",
		"text/calendar+json", "text/plain", "application/jsonp", "application/x-www-form-urlencoded",
		"application/json; charset=\"unclosed",
	} {
		want := !handler.IsJSONContentType(ct)
		for name, do := range map[string]func() (*http.Response, error){
			"harness": func() (*http.Response, error) {
				return harness.Client().Do(authedReq(t, http.MethodPost, harness.URL+"/mcp", bearer, ct, body))
			},
			"core/mcp": func() (*http.Response, error) {
				req, _ := http.NewRequest(http.MethodPost, core.URL, strings.NewReader(body))
				if ct != "" {
					req.Header.Set("Content-Type", ct)
				}
				req.Header.Set("Accept", "application/json, text/event-stream")
				return core.Client().Do(req)
			},
		} {
			resp, err := do()
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if got := resp.StatusCode == http.StatusUnsupportedMediaType; got != want {
				t.Errorf("%s, Content-Type %q: refused %v (status %d), handler.IsJSONContentType says refused %v", name, ct, got, resp.StatusCode, want)
			}
		}
	}
}
