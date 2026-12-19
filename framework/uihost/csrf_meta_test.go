package uihost

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/middleware"
)

var csrfMeta = regexp.MustCompile(`<meta name="csrf-token" content="([^"]+)">`)

func TestPageCarriesTheMaskedCSRFToken(t *testing.T) {
	a := app.NewApp("x")
	a.Register("/", &testHomeComp{}, nil)
	ds := New(a)

	if body := sweepServe(ds, http.MethodGet, "/").Body.String(); strings.Contains(body, `name="csrf-token"`) {
		t.Fatal("a page without CSRF middleware carries a csrf-token meta")
	}

	cfg := middleware.CSRFConfig{SecretKey: []byte("csrf-meta-test-key-0123456789abc")}
	page := middleware.CSRF(cfg)(ds)
	rec := sweepServe(page, http.MethodGet, "/")
	m := csrfMeta.FindStringSubmatch(rec.Body.String())
	if m == nil {
		t.Fatal("a page behind CSRF middleware carries no csrf-token meta")
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("CSRF middleware set no cookie")
	}
	if m[1] == cookies[0].Value {
		t.Fatal("the meta carries the raw token; it must be masked")
	}

	ok := middleware.CSRF(cfg)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", m[1])
	req.AddCookie(cookies[0])
	post := httptest.NewRecorder()
	ok.ServeHTTP(post, req)
	if post.Code != http.StatusNoContent {
		t.Fatalf("a write sending the meta's token answered %d, want 204", post.Code)
	}
}
