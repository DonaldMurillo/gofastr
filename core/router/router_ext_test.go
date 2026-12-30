package router_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/router"
)

var (
	_ router.Middleware                              = middleware.Middleware(nil)
	_ middleware.Middleware                          = router.Middleware(nil)
	_ func(*router.Router, ...middleware.Middleware) = (*router.Router).Use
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
	if m, ok = r.Match(httptest.NewRequest(http.MethodDelete, "/api/posts/4", nil)); ok || !slices.Contains(m.Allowed, http.MethodGet) {
		t.Errorf("other method = %+v, %v", m, ok)
	}
	if m, ok = r.Match(httptest.NewRequest(http.MethodGet, "/nope", nil)); ok || len(m.Allowed) != 0 {
		t.Errorf("no route = %+v, %v", m, ok)
	}
	r.Group("/api").Handle(http.MethodPost, "/posts/{id}", handler)
	r.SetRouteGate(func(pattern string) bool { return strings.HasPrefix(pattern, http.MethodPost) })
	if m, ok = r.Match(httptest.NewRequest(http.MethodGet, "/api/posts/4", nil)); ok || len(m.Allowed) != 0 {
		t.Errorf("SECURITY: [route-disclosure] gated route = %+v, %v", m, ok)
	}
}

func TestMatchFollowsThePreRouteHookAndRedirects(t *testing.T) {
	r := router.New()
	answer := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	r.Get("/posts", answer)
	r.Get("/docs/", answer)
	r.PreRoute(func(req *http.Request) (*http.Request, string) {
		switch req.URL.Path {
		case "/es/posts":
			next := req.Clone(req.Context())
			next.URL.Path = "/posts"
			return next, ""
		case "/old":
			return nil, "/posts"
		case "/broken":
			panic("hook")
		}
		return nil, ""
	})
	for path, want := range map[string]struct {
		pattern, redirect string
		status            int
	}{
		"/posts": {"/posts", "", http.StatusTeapot}, "/es/posts": {"/posts", "", http.StatusTeapot},
		"/old": {"", "/posts", http.StatusPermanentRedirect}, "/docs?q=1": {"", "/docs/?q=1", http.StatusTemporaryRedirect},
		"/broken": {"", "", http.StatusInternalServerError}, "/nope": {"", "", http.StatusNotFound},
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		m, ok := r.Match(req)
		if ok != (want.pattern != "") || m.Pattern != want.pattern || m.Redirect != want.redirect || w.Code != want.status || w.Header().Get("Location") != want.redirect {
			t.Errorf("%s: match %+v %v; served %d to %q", path, m, ok, w.Code, w.Header().Get("Location"))
		}
	}
	r.SetRouteGate(func(string) bool { return false })
	if m, _ := r.Match(httptest.NewRequest(http.MethodGet, "/docs", nil)); m.Redirect != "" {
		t.Errorf("SECURITY: [route-disclosure] gated redirect = %+v", m)
	}
}

func TestRegistrationOwnerGatesItsMiddlewareOnEveryMethodFunc(t *testing.T) {
	r := router.New()
	enabled := true
	r.SetRegistrationOwner(func() string { return "billing" }, func(name string) bool { return name != "billing" || enabled })
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("X-Billing", "on")
			next.ServeHTTP(w, req)
		})
	})
	r.SetRegistrationOwner(nil, nil)
	echo := func(w http.ResponseWriter, req *http.Request) { _, _ = w.Write([]byte(req.Method)) }
	r.PostFunc("/item", echo)
	r.PutFunc("/item", echo)
	r.DeleteFunc("/item", echo)
	r.PatchFunc("/item", echo)
	for _, wantHeader := range []string{"on", ""} {
		enabled = wantHeader != ""
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(method, "/item", nil))
			if rec.Body.String() != method || rec.Header().Get("X-Billing") != wantHeader {
				t.Errorf("%s with owner enabled=%t: body %q, X-Billing %q", method, enabled, rec.Body.String(), rec.Header().Get("X-Billing"))
			}
		}
	}
	defer func() {
		if recover() == nil {
			t.Error("SetRegistrationOwner accepted one callback without the other")
		}
	}()
	r.SetRegistrationOwner(func() string { return "x" }, nil)
}
