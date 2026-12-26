package router

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/middleware"
)

func noopHandler() http.Handler {
	return http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
}

func status(code int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) })
}

func fallbackServe(h http.Handler, method, host, target string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	if host != "" {
		req.Host = host
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func trackMiddleware(name string, order *[]string) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			*order = append(*order, name+"-in")
			next.ServeHTTP(w, r)
			*order = append(*order, name+"-out")
		})
	}
}

func traceMW(name string, trace *[]string) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			*trace = append(*trace, name)
			next.ServeHTTP(w, r)
		})
	}
}

func mark(name string) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Add("X-Ran", name)
			next.ServeHTTP(w, r)
		})
	}
}

func ran(w *httptest.ResponseRecorder) string {
	return strings.Join(w.Header().Values("X-Ran"), ",")
}

func serveParamEcho(t *testing.T, pattern, paramName, reqPath, want string) {
	t.Helper()
	r := New()
	r.Get(pattern, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = w.Write([]byte(Param(req, paramName)))
	}))
	w := fallbackServe(r, http.MethodGet, "", reqPath)
	if w.Code != 200 || w.Body.String() != want {
		t.Fatalf("got %d %q, want 200 %q", w.Code, w.Body.String(), want)
	}
}

func serveParam(t *testing.T, pattern, path string, read func(*http.Request) string) (got string, panicked any) {
	t.Helper()
	r := New()
	r.Get(pattern, http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		defer func() { panicked = recover() }()
		got = read(req)
	}))
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
	return got, panicked
}

func TestPathParams(t *testing.T) {
	serveParamEcho(t, "/users/{id}", "id", "/users/42", "42")
}

func TestMultiplePathParams(t *testing.T) {
	r := New()
	r.Get("/users/{id}/posts/{postId}", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = w.Write([]byte(Param(req, "id") + ":" + Param(req, "postId")))
	}))
	w := fallbackServe(r, http.MethodGet, "", "/users/7/posts/99")
	if w.Code != 200 || w.Body.String() != "7:99" {
		t.Fatalf("got %d %q", w.Code, w.Body.String())
	}
}

func TestParamsMap(t *testing.T) {
	r := New()
	r.Get("/users/{id}/posts/{postId}", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		p := Params(req)
		_, _ = w.Write([]byte(p["id"] + ":" + p["postId"]))
	}))
	w := fallbackServe(r, http.MethodGet, "", "/users/7/posts/99")
	if w.Code != 200 || w.Body.String() != "7:99" {
		t.Fatalf("got %d %q", w.Code, w.Body.String())
	}
}

func TestRouteRetriesAfterMiddlewareConstructionPanic(t *testing.T) {
	r := New()
	r.Get("/items", status(http.StatusNoContent))
	first := true
	r.Use(func(next http.Handler) http.Handler {
		if first {
			first = false
			panic("middleware setup failed")
		}
		return next
	})
	func() {
		defer func() {
			if got := recover(); got != "middleware setup failed" {
				t.Fatalf("initial panic = %v", got)
			}
		}()
		fallbackServe(r, http.MethodGet, "", "/items")
	}()
	done := make(chan int, 1)
	go func() { done <- fallbackServe(r, http.MethodGet, "", "/items").Code }()
	select {
	case code := <-done:
		if code != http.StatusNoContent {
			t.Fatalf("retry = %d, want 204", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("retry blocked after middleware setup panic")
	}
}

func TestMethodMatching(t *testing.T) {
	r := New()
	var called string
	r.Get("/users", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { called = "GET"; w.WriteHeader(200) }))
	r.Post("/users", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { called = "POST"; w.WriteHeader(200) }))
	if w := fallbackServe(r, http.MethodGet, "", "/users"); w.Code != 200 || called != "GET" {
		t.Fatalf("GET: code=%d called=%q", w.Code, called)
	}
	called = ""
	if w := fallbackServe(r, http.MethodPost, "", "/users"); w.Code != 200 || called != "POST" {
		t.Fatalf("POST: code=%d called=%q", w.Code, called)
	}
}

func TestMethodNotAllowed(t *testing.T) {
	r := New()
	r.Get("/users", status(http.StatusOK))
	if w := fallbackServe(r, http.MethodDelete, "", "/users"); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", w.Code)
	}
}

func TestGroupPrefix(t *testing.T) {
	r := New()
	r.Group("/api/v1").Get("/health", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	if w := fallbackServe(r, http.MethodGet, "", "/api/v1/health"); w.Code != 200 || w.Body.String() != "ok" {
		t.Fatalf("got %d %q", w.Code, w.Body.String())
	}
}

func TestGroupInheritsMiddleware(t *testing.T) {
	r := New()
	var order []string
	r.Use(trackMiddleware("global", &order))
	r.Group("/api").Get("/test", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { order = append(order, "handler") }))
	fallbackServe(r, http.MethodGet, "", "/api/test")
	if !slices.Equal(order, []string{"global-in", "handler", "global-out"}) {
		t.Fatalf("order = %v", order)
	}
}

func TestNestedGroupsCompose(t *testing.T) {
	r := New()
	var order []string
	r.Use(trackMiddleware("root", &order))
	api := r.Group("/api", trackMiddleware("api", &order))
	api.Group("/admin", trackMiddleware("admin", &order)).Get("/dashboard", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		order = append(order, "handler")
	}))
	fallbackServe(r, http.MethodGet, "", "/api/admin/dashboard")
	if !slices.Equal(order, []string{"root-in", "api-in", "admin-in", "handler", "admin-out", "api-out", "root-out"}) {
		t.Fatalf("order = %v", order)
	}
}

func TestNotFound(t *testing.T) {
	r := New()
	r.NotFound(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("custom 404"))
	}))
	if w := fallbackServe(r, http.MethodGet, "", "/nonexistent"); w.Code != 404 || w.Body.String() != "custom 404" {
		t.Fatalf("got %d %q", w.Code, w.Body.String())
	}
}

func TestNotFoundDefault(t *testing.T) {
	if w := fallbackServe(New(), http.MethodGet, "", "/nonexistent"); w.Code != 404 {
		t.Fatalf("expected 404, got %d", w.Code)
	}
}

func TestMiddlewareExecutionOrder(t *testing.T) {
	r := New()
	var order []string
	r.Use(trackMiddleware("first", &order))
	r.Use(trackMiddleware("second", &order))
	r.Get("/test", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { order = append(order, "handler") }))
	fallbackServe(r, http.MethodGet, "", "/test")
	if !slices.Equal(order, []string{"first-in", "second-in", "handler", "second-out", "first-out"}) {
		t.Fatalf("order = %v", order)
	}
}

func TestGroupWithParams(t *testing.T) {
	r := New()
	r.Group("/api").Get("/users/{id}", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = w.Write([]byte(Param(req, "id")))
	}))
	if w := fallbackServe(r, http.MethodGet, "", "/api/users/42"); w.Code != 200 || w.Body.String() != "42" {
		t.Fatalf("got %d %q", w.Code, w.Body.String())
	}
}

func TestConvenienceMethods(t *testing.T) {
	r := New()
	var method string
	reg := func(m string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { method = m; w.WriteHeader(200) }
	}
	r.Get("/g", reg("GET"))
	r.Post("/p", reg("POST"))
	r.Put("/u", reg("PUT"))
	r.Delete("/d", reg("DELETE"))
	r.Patch("/pa", reg("PATCH"))
	for _, tt := range []struct{ path, method string }{
		{"/g", http.MethodGet}, {"/p", http.MethodPost}, {"/u", http.MethodPut}, {"/d", http.MethodDelete}, {"/pa", http.MethodPatch},
	} {
		t.Run(tt.method, func(t *testing.T) {
			method = ""
			if w := fallbackServe(r, tt.method, "", tt.path); w.Code != 200 || method != tt.method {
				t.Fatalf("code=%d method=%q", w.Code, method)
			}
		})
	}
}

func TestWildcardParam(t *testing.T) {
	serveParamEcho(t, "/files/{path...}", "path", "/files/docs/readme.md", "docs/readme.md")
}

func TestHandleFunc(t *testing.T) {
	r := New()
	r.HandleFunc("GET", "/hello", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("hello")) })
	if w := fallbackServe(r, http.MethodGet, "", "/hello"); w.Code != 200 || w.Body.String() != "hello" {
		t.Fatalf("got %d %q", w.Code, w.Body.String())
	}
}

func TestMultipleRoutesOnGroup(t *testing.T) {
	r := New()
	api := r.Group("/api")
	var buf strings.Builder
	api.Get("/users", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { buf.WriteString("users") }))
	api.Get("/posts", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { buf.WriteString("posts") }))
	for _, tt := range []struct{ path, want string }{{"/api/users", "users"}, {"/api/posts", "posts"}} {
		t.Run(tt.path, func(t *testing.T) {
			buf.Reset()
			if w := fallbackServe(r, http.MethodGet, "", tt.path); w.Code != 200 || buf.String() != tt.want {
				t.Fatalf("code=%d got=%q want=%q", w.Code, buf.String(), tt.want)
			}
		})
	}
}

func TestGroupMiddlewareIsolation(t *testing.T) {
	r := New()
	var order []string
	r.Use(trackMiddleware("root", &order))
	r.Group("/api", trackMiddleware("api", &order)).Get("/test", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { order = append(order, "api-handler") }))
	r.Group("/web", trackMiddleware("web", &order)).Get("/test", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { order = append(order, "web-handler") }))
	fallbackServe(r, http.MethodGet, "", "/api/test")
	if !slices.Equal(order, []string{"root-in", "api-in", "api-handler", "api-out", "root-out"}) {
		t.Fatalf("api order = %v", order)
	}
	order = order[:0]
	fallbackServe(r, http.MethodGet, "", "/web/test")
	if !slices.Equal(order, []string{"root-in", "web-in", "web-handler", "web-out", "root-out"}) {
		t.Fatalf("web order = %v", order)
	}
}

func TestLateMiddlewareWrapsExistingRoutes(t *testing.T) {
	r := New()
	r.Get("/ping", status(http.StatusOK))
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("X-Late", "yes")
			next.ServeHTTP(w, req)
		})
	})
	if w := fallbackServe(r, http.MethodGet, "", "/ping"); w.Header().Get("X-Late") != "yes" {
		t.Fatalf("X-Late = %q", w.Header().Get("X-Late"))
	}
}

func TestGroupSeesLateParentMiddleware(t *testing.T) {
	r := New()
	r.Group("/api").Get("/x", status(http.StatusOK))
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("X-Parent-Late", "yes")
			next.ServeHTTP(w, req)
		})
	})
	if w := fallbackServe(r, http.MethodGet, "", "/api/x"); w.Header().Get("X-Parent-Late") != "yes" {
		t.Fatalf("X-Parent-Late = %q", w.Header().Get("X-Parent-Late"))
	}
}

func TestRouterUseRaceWithRequests(t *testing.T) {
	r := New()
	r.Get("/probe", status(http.StatusOK))
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 200 {
			r.Use(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) { next.ServeHTTP(w, req) })
			})
		}
	}()
	for range 200 {
		fallbackServe(r, http.MethodGet, "", "/probe")
	}
	<-done
}

func TestGroupLateBindsParentNotFound(t *testing.T) {
	r := New()
	api := r.Group("/api")
	r.NotFound(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Parent-NotFound", "yes")
		w.WriteHeader(http.StatusOK)
	}))
	if w := fallbackServe(api, http.MethodGet, "", "/api/missing"); w.Header().Get("X-Parent-NotFound") != "yes" {
		t.Fatalf("X-Parent-NotFound = %q", w.Header().Get("X-Parent-NotFound"))
	}
}

func TestNotFoundSeesLateMiddleware(t *testing.T) {
	r := New()
	r.NotFound(status(http.StatusOK))
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("X-NotFound-Late", "yes")
			next.ServeHTTP(w, req)
		})
	})
	if w := fallbackServe(r, http.MethodGet, "", "/nope"); w.Header().Get("X-NotFound-Late") != "yes" {
		t.Fatalf("X-NotFound-Late = %q", w.Header().Get("X-NotFound-Late"))
	}
}

func TestRouteConflictPanicIsActionable(t *testing.T) {
	r := New()
	r.Get("/posts", noopHandler())
	defer func() {
		msg, _ := recover().(string)
		if !strings.Contains(msg, "route conflict") || !strings.Contains(msg, "/posts") || !strings.Contains(msg, "prefix") {
			t.Fatalf("unexpected panic: %q", msg)
		}
	}()
	r.Get("/posts", noopHandler())
}

func TestUncleanPatternPanicIsNotAConflict(t *testing.T) {
	defer func() {
		msg := fmt.Sprint(recover())
		if strings.Contains(msg, "route conflict") || !strings.Contains(msg, "invalid route") {
			t.Fatalf("panic = %q", msg)
		}
	}()
	New().Group("/api/").GetFunc("/x", func(http.ResponseWriter, *http.Request) {})
}

func TestValidatePattern(t *testing.T) {
	for _, pattern := range []string{"/users/{id}", "/", "/files/{rest...}"} {
		if err := ValidatePattern("GET", pattern); err != nil {
			t.Errorf("ValidatePattern(GET, %q) = %v", pattern, err)
		}
	}
	for _, tc := range []struct{ method, pattern, want string }{
		{"GET", "/{wx", `router: invalid route "GET /{wx": parsing "GET /{wx": at offset 5: bad wildcard segment (must end with '}')`},
		{"GET", "", `router: invalid route "GET ":`},
		{"GE(T", "/users", `router: invalid route "GE(T /users":`},
	} {
		if err := ValidatePattern(tc.method, tc.pattern); err == nil || !strings.HasPrefix(err.Error(), tc.want) {
			t.Errorf("ValidatePattern(%q, %q) = %v, want %q", tc.method, tc.pattern, err, tc.want)
		}
	}
}

func TestCatchAllRefusesEncodedEmptySegment(t *testing.T) {
	r := New()
	var got string
	r.GetFunc("/files/{p...}", func(_ http.ResponseWriter, req *http.Request) { got = Param(req, "p") })
	for target, want := range map[string]string{
		"/files/%2Fetc/passwd": "",
		"/files/a/%2F/b":       "a/",
		"/files/a/b/":          "a/b/",
	} {
		fallbackServe(r, http.MethodGet, "", target)
		if got != want {
			t.Errorf("%s: Param = %q, want %q", target, got, want)
		}
	}
}

func TestParamPanicsOnUndeclaredName(t *testing.T) {
	_, p := serveParam(t, "/posts/{id}", "/posts/7", func(r *http.Request) string { return Param(r, "idd") })
	if msg, _ := p.(string); !strings.Contains(msg, "{idd}") || !strings.Contains(msg, "/posts/{id}") {
		t.Fatalf("panic = %v", p)
	}
}

func TestParamReadsDeclaredNames(t *testing.T) {
	for _, tc := range []struct{ pattern, path, name, want string }{
		{"/posts/{id}", "/posts/7", "id", "7"},
		{"/files/{rest...}", "/files/a/b", "rest", "a/b"},
		{"/orgs/{org}/posts/{id}", "/orgs/x/posts/7", "org", "x"},
	} {
		got, p := serveParam(t, tc.pattern, tc.path, func(r *http.Request) string { return Param(r, tc.name) })
		if p != nil || got != tc.want {
			t.Errorf("%s: got %q panic %v want %q", tc.pattern, got, p, tc.want)
		}
	}
}

func TestParamWithoutPatternReadsValue(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/posts/7", nil)
	req.SetPathValue("id", "7")
	if got := Param(req, "id"); got != "7" {
		t.Fatalf("Param = %q, want 7", got)
	}
}

func TestParamRejectsNearMissNames(t *testing.T) {
	for _, tc := range []struct{ pattern, path, name string }{
		{"/files/{rest...}", "/files/a/b", "rest..."},
		{"/posts/{$}", "/posts/", "$"},
	} {
		if _, p := serveParam(t, tc.pattern, tc.path, func(r *http.Request) string { return Param(r, tc.name) }); p == nil {
			t.Errorf("%s: Param(%q) did not panic", tc.pattern, tc.name)
		}
	}
}

func stripES(req *http.Request) (*http.Request, string) {
	if rest, ok := strings.CutPrefix(req.URL.Path, "/en/"); ok {
		return nil, "/" + rest
	}
	rest, ok := strings.CutPrefix(req.URL.Path, "/es/")
	if !ok {
		return nil, ""
	}
	r2 := req.Clone(req.Context())
	r2.URL.Path = "/" + rest
	return r2, ""
}

func TestPreRouteRewritesBeforeMatch(t *testing.T) {
	r := New()
	r.Get("/pricing", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) { _, _ = w.Write([]byte("pricing " + req.URL.Path)) }))
	r.PreRoute(stripES)
	if rec := fallbackServe(r, "GET", "", "/es/pricing"); rec.Code != 200 || rec.Body.String() != "pricing /pricing" {
		t.Fatalf("got %d %q", rec.Code, rec.Body.String())
	}
}

func TestPreRouteRedirectRunsChain(t *testing.T) {
	r := New()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) { w.Header().Set("X-Chain", "1"); next.ServeHTTP(w, req) })
	})
	r.Get("/pricing", noopHandler())
	r.PreRoute(stripES)
	rec := fallbackServe(r, "GET", "", "/en/pricing")
	if rec.Code != http.StatusPermanentRedirect || rec.Header().Get("Location") != "/pricing" || rec.Header().Get("X-Chain") != "1" {
		t.Fatalf("got %d loc=%q chain=%q", rec.Code, rec.Header().Get("Location"), rec.Header().Get("X-Chain"))
	}
}

func TestPreRouteNilRemoves(t *testing.T) {
	r := New()
	r.Get("/es/pricing", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("raw")) }))
	r.PreRoute(stripES)
	r.PreRoute(nil)
	if rec := fallbackServe(r, "GET", "", "/es/pricing"); rec.Body.String() != "raw" {
		t.Fatalf("got %q", rec.Body.String())
	}
}

func TestResourceGroupNamesItsRoutes(t *testing.T) {
	r := New()
	seen := map[string]string{}
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			name, ok := RouteResource(req.Context())
			if !ok {
				name = "(none)"
			}
			seen[req.URL.Path] = name
			next.ServeHTTP(w, req)
		})
	})
	api := r.Group("/api")
	v1 := api.ResourceGroup("v1")
	v1.Post("/v1/_batch", noopHandler())
	v1.Group("/v1").Get("/_events", noopHandler())
	v1.ResourceGroup("other").Get("/other", noopHandler())
	api.Get("/plain", noopHandler())
	for _, tc := range []struct{ method, path, want string }{
		{http.MethodPost, "/api/v1/_batch", "v1"},
		{http.MethodGet, "/api/v1/_events", "v1"},
		{http.MethodGet, "/api/other", "other"},
		{http.MethodGet, "/api/plain", "(none)"},
	} {
		fallbackServe(r, tc.method, "", tc.path)
		if seen[tc.path] != tc.want {
			t.Errorf("%s: got %q want %q", tc.path, seen[tc.path], tc.want)
		}
	}
}

func TestRedispatchClearsRouteResource(t *testing.T) {
	r := New()
	var seen []string
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			name, ok := RouteResource(req.Context())
			if !ok {
				name = "(none)"
			}
			seen = append(seen, req.URL.Path+"="+name)
			next.ServeHTTP(w, req)
		})
	})
	r.ResourceGroup("orders").Get("/orders", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		inner := req.Clone(req.Context())
		inner.URL.Path, inner.RequestURI = "/plain", ""
		r.ServeHTTP(w, inner)
	}))
	r.Get("/plain", noopHandler())
	fallbackServe(r, http.MethodGet, "", "/orders")
	if !slices.Equal(seen, []string{"/orders=orders", "/plain=(none)"}) {
		t.Fatalf("seen = %v", seen)
	}
}

func stampFor(t *testing.T, r *Router, method, path string) (middleware.RouteTimeout, bool) {
	t.Helper()
	var got middleware.RouteTimeout
	var ok bool
	r.Handle(method, path, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		got, ok = middleware.RouteTimeoutFromContext(req.Context())
		w.WriteHeader(http.StatusOK)
	}))
	if rec := fallbackServe(r, method, "", r.Prefix()+path); rec.Code != http.StatusOK {
		t.Fatalf("route did not serve: %d", rec.Code)
	}
	return got, ok
}

func TestNoOverridesLeavesRequestUnstamped(t *testing.T) {
	if _, ok := stampFor(t, New(), "GET", "/plain"); ok {
		t.Error("expected no stamp")
	}
}

func TestSetRouteTimeoutStampsBudgetAndPattern(t *testing.T) {
	r := New()
	r.SetRouteTimeout("GET", "/reports/{id}", 90*time.Second)
	if got, ok := stampFor(t, r, "GET", "/reports/{id}"); !ok || got.Budget != 90*time.Second || got.Pattern != "/reports/{id}" || got.Method != "GET" {
		t.Fatalf("wrong stamp: %+v ok=%v", got, ok)
	}
}

func TestGroupTimeoutAppliesToGroupRoutes(t *testing.T) {
	r := New()
	g := r.Group("/admin")
	g.SetTimeout(5 * time.Minute)
	if got, ok := stampFor(t, g, "GET", "/exports"); !ok || got.Budget != 5*time.Minute {
		t.Errorf("group timeout: %+v ok=%v", got, ok)
	}
	if _, ok := stampFor(t, r, "GET", "/outside"); ok {
		t.Error("outside route must carry no stamp")
	}
}

func TestRouteOverrideBeatsGroupNearestWins(t *testing.T) {
	r := New()
	outer := r.Group("/api")
	outer.SetTimeout(time.Minute)
	inner := outer.Group("/slow")
	inner.SetTimeout(10 * time.Minute)
	if got, _ := stampFor(t, inner, "GET", "/nested"); got.Budget != 10*time.Minute {
		t.Errorf("nearest group: %v", got.Budget)
	}
	if got, _ := stampFor(t, outer, "GET", "/direct"); got.Budget != time.Minute {
		t.Errorf("outer group: %v", got.Budget)
	}
	inner.SetRouteTimeout("GET", "/pinned", time.Second)
	if got, _ := stampFor(t, inner, "GET", "/pinned"); got.Budget != time.Second {
		t.Errorf("route override: %v", got.Budget)
	}
}

func TestRouteTimeoutThroughRealChain(t *testing.T) {
	r := New()
	r.Use(middleware.Timeout(30 * time.Millisecond))
	r.SetRouteTimeout("GET", "/slow", time.Second)
	r.Handle("GET", "/slow", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(120 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	r.Handle("GET", "/fast-default", http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		select {
		case <-req.Context().Done():
		case <-time.After(time.Second):
		}
	}))
	if rec := fallbackServe(r, "GET", "", "/slow"); rec.Code != http.StatusOK {
		t.Errorf("slow = %d", rec.Code)
	}
	if rec := fallbackServe(r, "GET", "", "/fast-default"); rec.Code != http.StatusGatewayTimeout {
		t.Errorf("fast-default = %d", rec.Code)
	}
}

func TestLongestBudgetFollowsRegisteredRoutes(t *testing.T) {
	if d, exempt := New().LongestBudget(); d != 0 || exempt {
		t.Fatalf("empty = %v, %v", d, exempt)
	}
	r := New()
	r.Get("/fast", noopHandler())
	slow := r.Group("/slow")
	slow.Get("/a", noopHandler())
	slow.Post("/b", noopHandler())
	slow.SetTimeout(20 * time.Second)
	r.SetRouteTimeout(http.MethodPost, "/slow/b", NoTimeout)
	if d, exempt := r.LongestBudget(); d != 20*time.Second || !exempt {
		t.Fatalf("LongestBudget() = %v, %v", d, exempt)
	}
	r.SetRouteTimeout(http.MethodGet, "/fast", 45*time.Second)
	r.SetRouteTimeout(http.MethodGet, "/never-registered", time.Hour)
	if d, _ := r.LongestBudget(); d != 45*time.Second {
		t.Fatalf("LongestBudget() = %v", d)
	}
}

func TestLongestBudgetFollowsFallbackHandlers(t *testing.T) {
	r := New()
	slow := r.Group("/slow")
	slow.SetTimeout(5 * time.Minute)
	slow.NotFound(noopHandler())
	if d, _ := r.LongestBudget(); d != 5*time.Minute {
		t.Fatalf("got %v, want 5m", d)
	}
	r.MethodNotAllowed(noopHandler())
	r.SetTimeout(6 * time.Minute)
	if d, _ := r.LongestBudget(); d != 6*time.Minute {
		t.Fatalf("got %v, want 6m", d)
	}
}

func TestUseInnerRunsAfterUseAndGroup(t *testing.T) {
	var trace []string
	r := New()
	r.UseInner(traceMW("inner1", &trace))
	g := r.Group("/api", traceMW("group", &trace))
	g.Get("/x", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { trace = append(trace, "handler") }))
	r.Get("/y", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { trace = append(trace, "handler") }))
	r.Use(traceMW("outer", &trace))
	g.UseInner(traceMW("inner2", &trace))
	fallbackServe(r, http.MethodGet, "", "/api/x")
	if got := strings.Join(trace, ","); got != "outer,group,inner1,inner2,handler" {
		t.Fatalf("group order = %s", got)
	}
	trace = nil
	fallbackServe(r, http.MethodGet, "", "/y")
	if got := strings.Join(trace, ","); got != "outer,inner1,inner2,handler" {
		t.Fatalf("root order = %s", got)
	}
}

func TestSweepRouterUseAfterFirstRequestRecomposes(t *testing.T) {
	r := New()
	r.Group("/api").Get("/x", noopHandler())
	fallbackServe(r, http.MethodGet, "", "/api/x")
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) { w.Header().Set("X-Late", "1"); next.ServeHTTP(w, req) })
	})
	if rec := fallbackServe(r, http.MethodGet, "", "/api/x"); rec.Header().Get("X-Late") != "1" {
		t.Fatal("late middleware did not wrap route after first request")
	}
}

func TestSweepRouterHooksSetOnGroupGovernTree(t *testing.T) {
	r := New()
	g := r.Group("/api")
	var registered []string
	g.SetRegisterHook(func(m, p string) { registered = append(registered, m+" "+p) })
	g.SetRouteGate(func(key string) bool { return key != "GET /gated" })
	r.Get("/gated", noopHandler())
	if !slices.Equal(registered, []string{"GET /gated"}) {
		t.Fatalf("registered = %v", registered)
	}
	if rec := fallbackServe(r, http.MethodGet, "", "/gated"); rec.Code != http.StatusNotFound {
		t.Fatalf("gated = %d", rec.Code)
	}
	var served string
	g.SetServeHook(func(m, p string) { served = m + " " + p })
	g.PreRoute(func(req *http.Request) (*http.Request, string) {
		if req.URL.Path != "/alias" {
			return nil, ""
		}
		next := req.Clone(req.Context())
		next.URL.Path = "/users/7"
		return next, ""
	})
	r.Get("/users/{id}", noopHandler())
	if rec := fallbackServe(r, http.MethodGet, "", "/alias"); rec.Code != http.StatusOK || served != "GET /users/{id}" {
		t.Fatalf("got %d served=%q", rec.Code, served)
	}
}

func TestSweepRouterServeHookOrder(t *testing.T) {
	r := New()
	var order []string
	r.SetServeHook(func(m, p string) { order = append(order, "hook:"+m+" "+p) })
	r.SetRouteGate(func(key string) bool { order = append(order, "gate"); return key != "GET /off" })
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) { order = append(order, "chain"); next.ServeHTTP(w, req) })
	})
	r.Get("/users/{id}", noopHandler())
	r.Get("/off", noopHandler())
	fallbackServe(r, http.MethodGet, "", "/users/42")
	fallbackServe(r, http.MethodGet, "", "/off")
	if got := strings.Join(order, ","); got != "gate,hook:GET /users/{id},chain,gate" {
		t.Fatalf("order = %q", got)
	}
}

func TestSweepRouterParamSingleSegmentStopsAtSlash(t *testing.T) {
	r := New()
	var got string
	r.Get("/f/{name}", http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) { got = Param(req, "name") }))
	fallbackServe(r, http.MethodGet, "", "/f/a%2Fb")
	if got != "a" {
		t.Fatalf("Param = %q, want a", got)
	}
}

func benchRouterVariant(b *testing.B, name string, n int, reg func(*Router), target string) {
	b.Run(fmt.Sprintf("%s-N=%d", name, n), func(b *testing.B) {
		r := New()
		reg(r)
		req := httptest.NewRequest(http.MethodGet, target, nil)
		b.ResetTimer()
		for range b.N {
			r.ServeHTTP(httptest.NewRecorder(), req)
		}
	})
}

func BenchmarkRouter_Lookup(b *testing.B) {
	noop := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }
	for _, n := range []int{1, 10, 100, 1000} {
		benchRouterVariant(b, "gofastr-static", n, func(r *Router) {
			for i := range n {
				r.GetFunc(fmt.Sprintf("/route-%d", i), noop)
			}
		}, fmt.Sprintf("/route-%d", n-1))
		benchRouterVariant(b, "gofastr-param", n, func(r *Router) {
			for i := range n {
				r.GetFunc(fmt.Sprintf("/users/{id}/route-%d", i), noop)
			}
		}, fmt.Sprintf("/users/42/route-%d", n-1))
		b.Run(fmt.Sprintf("servemux-static-N=%d", n), func(b *testing.B) {
			mux := http.NewServeMux()
			for i := range n {
				mux.HandleFunc(fmt.Sprintf("/route-%d", i), noop)
			}
			req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/route-%d", n-1), nil)
			b.ResetTimer()
			for range b.N {
				mux.ServeHTTP(httptest.NewRecorder(), req)
			}
		})
	}
}
