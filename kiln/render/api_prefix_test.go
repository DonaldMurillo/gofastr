package render

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/kiln/world"
)

func TestPWADenyListNamesTheMountedAPIPrefix(t *testing.T) {
	app := newWorldApp(t)
	w := world.New()
	w.App.APIPrefix = "v1//api"
	w.App.PWA = world.PWAConfig{Enabled: true, Display: "standalone", StartURL: "/", Scope: "/"}
	w.Pages["/p"] = &world.Page{Path: "/p", Title: "P", Type: "page", Tree: world.Node{Kind: "div"}}
	w.Entities["posts"] = &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}}
	if err := Apply(app, w); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	get := func(path string) (int, string) {
		res := httptest.NewRecorder()
		app.Router().ServeHTTP(res, httptest.NewRequest(http.MethodGet, path, nil))
		return res.Code, res.Body.String()
	}
	if code, _ := get("/v1/api/posts"); code == http.StatusNotFound {
		t.Fatalf("entity API not mounted at /v1/api/posts: %d", code)
	}
	code, sw := get("/service-worker.js")
	if code != http.StatusOK {
		t.Fatalf("service worker: %d", code)
	}
	if !strings.Contains(sw, `"/v1/api"`) || strings.Contains(sw, "/v1//api") {
		t.Errorf("service worker deny list does not name the mounted /v1/api: %.400s", sw)
	}
}
