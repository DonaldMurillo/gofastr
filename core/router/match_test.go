package router_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/router"
)

func TestMatchNamesTheRouteWithoutServingIt(t *testing.T) {
	r := router.New()
	r.Use(func(http.Handler) http.Handler {
		return http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("Match ran the chain") })
	})
	handler := http.RedirectHandler("/x", http.StatusFound)
	r.Group("/api").Handle(http.MethodGet, "/posts/{id}", handler)

	m, ok := r.Match(httptest.NewRequest(http.MethodGet, "/api/posts/4", nil))
	if !ok || m.Method != http.MethodGet || m.Pattern != "/api/posts/{id}" || m.Handler != handler {
		t.Errorf("match = %+v, %v", m, ok)
	}
	m, ok = r.Match(httptest.NewRequest(http.MethodDelete, "/api/posts/4", nil))
	if ok || !slices.Contains(m.Allowed, http.MethodGet) {
		t.Errorf("other method = %+v, %v", m, ok)
	}
	if m, ok = r.Match(httptest.NewRequest(http.MethodGet, "/nope", nil)); ok || len(m.Allowed) != 0 {
		t.Errorf("no route = %+v, %v", m, ok)
	}
	r.SetRouteGate(func(string) bool { return false })
	if m, ok = r.Match(httptest.NewRequest(http.MethodGet, "/api/posts/4", nil)); ok {
		t.Errorf("a gated route matched: %+v", m)
	}
}
