package uihost

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
)

func TestAuditPagesAnonymousDevInventory(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_ENV", "development")
	a := app.NewApp("x")
	a.Register("/unlinked", &plainComp{}, nil)
	a.Register("/p/:slug", &productPagesComp{}, nil)
	a.RegisterScreen(app.NewScreen("/private", &plainComp{}).WithPolicy(app.PolicyFunc(func(context.Context) app.Decision { return decide.Block(403) })), nil)
	ds := New(a)
	request := func(addr string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/__gofastr/audit/pages", nil)
		r.RemoteAddr = addr
		w := httptest.NewRecorder()
		ds.ServeHTTP(w, r)
		return w
	}
	w := request("127.0.0.1:5555")
	if w.Code != 200 || strings.Contains(w.Body.String(), "/private") {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, p := range []string{"/unlinked", "/p/alpha", "/p/beta"} {
		if !strings.Contains(w.Body.String(), p) {
			t.Errorf("missing %s in %s", p, w.Body.String())
		}
	}
	if request("192.0.2.2:8888").Code != 404 {
		t.Error("non-local access to dev inventory")
	}
	t.Setenv("GOFASTR_ENV", "production")
	if request("127.0.0.1:5555").Code != 404 {
		t.Error("production access to dev inventory")
	}
}

func TestSitemapAutoCanonical(t *testing.T) {
	a := app.NewApp("docs")
	a.Register("/", &plainComp{}, nil)
	a.Register("/help/{slug}", &productPagesComp{}, nil)
	a.Register("/about", &canonicalComp{}, nil)
	a.Register("/login", &plainComp{}, nil)
	host := New(a, WithSitemap(SitemapConfig{BaseURL: "https://example.com/docs/", AutoCanonical: true, ExcludePaths: []string{"/login"}}))
	for path, want := range map[string]string{"/": "https://example.com/docs/", "/help/alpha": "https://example.com/docs/help/alpha", "/about": "https://example.com/canonical-path", "/login": ""} {
		head := host.screenHeadHTML(context.Background(), path, nil)
		link := `rel="canonical"`
		if want == "" {
			if strings.Contains(head, link) {
				t.Errorf("excluded %s: %s", path, head)
			}
		} else if strings.Count(head, link) != 1 || !strings.Contains(head, `href="`+want+`"`) {
			t.Errorf("%s: %s, want %s", path, head, want)
		}
	}
}
