package router

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// helper to record middleware execution order
func trackMiddleware(name string, order *[]string) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			*order = append(*order, name+"-in")
			next.ServeHTTP(w, r)
			*order = append(*order, name+"-out")
		})
	}
}

// serveParamEcho registers pattern with a handler that writes the param
// named paramName, serves reqPath, and asserts a 200 whose body is want —
// the shared shape of the param round-trip tests.
func serveParamEcho(t *testing.T, pattern, paramName, reqPath, want string) {
	t.Helper()
	r := New()
	r.Get(pattern, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Write([]byte(Param(req, paramName)))
	}))

	req := httptest.NewRequest(http.MethodGet, reqPath, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if got := w.Body.String(); got != want {
		t.Fatalf("expected body '%s', got %q", want, got)
	}
}

func TestPathParams(t *testing.T) {
	serveParamEcho(t, "/users/{id}", "id", "/users/42", "42")
}

func TestMultiplePathParams(t *testing.T) {
	r := New()
	r.Get("/users/{id}/posts/{postId}", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		id := Param(req, "id")
		postId := Param(req, "postId")
		w.Write([]byte(id + ":" + postId))
	}))

	req := httptest.NewRequest(http.MethodGet, "/users/7/posts/99", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if w.Body.String() != "7:99" {
		t.Fatalf("expected body '7:99', got %q", w.Body.String())
	}
}

func TestParamsMap(t *testing.T) {
	r := New()
	r.Get("/users/{id}/posts/{postId}", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		params := Params(req)
		w.Write([]byte(params["id"] + ":" + params["postId"]))
	}))

	req := httptest.NewRequest(http.MethodGet, "/users/7/posts/99", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if w.Body.String() != "7:99" {
		t.Fatalf("expected body '7:99', got %q", w.Body.String())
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
				t.Fatalf("initial request panic = %v", got)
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

	r.Get("/users", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		called = "GET"
		w.WriteHeader(http.StatusOK)
	}))
	r.Post("/users", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		called = "POST"
		w.WriteHeader(http.StatusOK)
	}))

	// GET /users should route to GET handler
	req := httptest.NewRequest(http.MethodGet, "/users", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Fatalf("GET /users: expected 200, got %d", w.Code)
	}
	if called != "GET" {
		t.Fatalf("expected GET handler, got %q", called)
	}

	// POST /users should route to POST handler
	called = ""
	req = httptest.NewRequest(http.MethodPost, "/users", nil)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Fatalf("POST /users: expected 200, got %d", w.Code)
	}
	if called != "POST" {
		t.Fatalf("expected POST handler, got %q", called)
	}
}

func TestMethodNotAllowed(t *testing.T) {
	r := New()
	r.Get("/users", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// DELETE /users should fail: only GET is registered
	req := httptest.NewRequest(http.MethodDelete, "/users", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	// Go 1.22 ServeMux returns 405 when method doesn't match but path does
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", w.Code)
	}
}

func TestGroupPrefix(t *testing.T) {
	r := New()
	api := r.Group("/api/v1")

	api.Get("/health", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Write([]byte("ok"))
	}))

	req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if w.Body.String() != "ok" {
		t.Fatalf("expected body 'ok', got %q", w.Body.String())
	}
}

func TestGroupInheritsMiddleware(t *testing.T) {
	r := New()
	var order []string

	r.Use(trackMiddleware("global", &order))

	api := r.Group("/api")
	api.Get("/test", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		order = append(order, "handler")
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/api/test", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Fatalf("expected 200, got %d", w.Code)
	}

	expected := []string{"global-in", "handler", "global-out"}
	if len(order) != len(expected) {
		t.Fatalf("expected order %v, got %v", expected, order)
	}
	for i, v := range expected {
		if order[i] != v {
			t.Fatalf("expected order %v, got %v", expected, order)
		}
	}
}

func TestNestedGroupsCompose(t *testing.T) {
	r := New()
	var order []string

	r.Use(trackMiddleware("root", &order))

	api := r.Group("/api", trackMiddleware("api", &order))
	admin := api.Group("/admin", trackMiddleware("admin", &order))

	admin.Get("/dashboard", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		order = append(order, "handler")
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/api/admin/dashboard", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Fatalf("expected 200, got %d", w.Code)
	}

	expected := []string{"root-in", "api-in", "admin-in", "handler", "admin-out", "api-out", "root-out"}
	if len(order) != len(expected) {
		t.Fatalf("expected order %v, got %v", expected, order)
	}
	for i, v := range expected {
		if order[i] != v {
			t.Fatalf("expected order %v, got %v", expected, order)
		}
	}
}

func TestNotFound(t *testing.T) {
	r := New()
	r.NotFound(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte("custom 404"))
	}))

	req := httptest.NewRequest(http.MethodGet, "/nonexistent", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != 404 {
		t.Fatalf("expected 404, got %d", w.Code)
	}
	if w.Body.String() != "custom 404" {
		t.Fatalf("expected body 'custom 404', got %q", w.Body.String())
	}
}

func TestNotFoundDefault(t *testing.T) {
	r := New()

	req := httptest.NewRequest(http.MethodGet, "/nonexistent", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != 404 {
		t.Fatalf("expected 404, got %d", w.Code)
	}
}

func TestMiddlewareExecutionOrder(t *testing.T) {
	r := New()
	var order []string

	r.Use(trackMiddleware("first", &order))
	r.Use(trackMiddleware("second", &order))

	r.Get("/test", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		order = append(order, "handler")
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Fatalf("expected 200, got %d", w.Code)
	}

	// first is outermost, second is next, handler is innermost
	expected := []string{"first-in", "second-in", "handler", "second-out", "first-out"}
	if len(order) != len(expected) {
		t.Fatalf("expected order %v, got %v", expected, order)
	}
	for i, v := range expected {
		if order[i] != v {
			t.Fatalf("expected order %v, got %v", expected, order)
		}
	}
}

func TestGroupWithParams(t *testing.T) {
	r := New()
	api := r.Group("/api")

	api.Get("/users/{id}", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		id := Param(req, "id")
		w.Write([]byte(id))
	}))

	req := httptest.NewRequest(http.MethodGet, "/api/users/42", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if w.Body.String() != "42" {
		t.Fatalf("expected body '42', got %q", w.Body.String())
	}
}

func TestConvenienceMethods(t *testing.T) {
	r := New()
	var method string

	register := func(m string) http.HandlerFunc {
		return func(w http.ResponseWriter, req *http.Request) {
			method = m
			w.WriteHeader(http.StatusOK)
		}
	}

	r.Get("/g", register("GET"))
	r.Post("/p", register("POST"))
	r.Put("/u", register("PUT"))
	r.Delete("/d", register("DELETE"))
	r.Patch("/pa", register("PATCH"))

	tests := []struct {
		path   string
		method string
		want   string
	}{
		{"/g", http.MethodGet, "GET"},
		{"/p", http.MethodPost, "POST"},
		{"/u", http.MethodPut, "PUT"},
		{"/d", http.MethodDelete, "DELETE"},
		{"/pa", http.MethodPatch, "PATCH"},
	}

	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			method = ""
			req := httptest.NewRequest(tt.method, tt.path, nil)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			if w.Code != 200 {
				t.Fatalf("expected 200, got %d", w.Code)
			}
			if method != tt.want {
				t.Fatalf("expected method %q, got %q", tt.want, method)
			}
		})
	}
}

func TestWildcardParam(t *testing.T) {
	serveParamEcho(t, "/files/{path...}", "path", "/files/docs/readme.md", "docs/readme.md")
}

func TestHandleFunc(t *testing.T) {
	r := New()
	r.HandleFunc("GET", "/hello", func(w http.ResponseWriter, req *http.Request) {
		w.Write([]byte("hello"))
	})

	req := httptest.NewRequest(http.MethodGet, "/hello", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if w.Body.String() != "hello" {
		t.Fatalf("expected body 'hello', got %q", w.Body.String())
	}
}

func TestMultipleRoutesOnGroup(t *testing.T) {
	r := New()
	api := r.Group("/api")

	var buf strings.Builder
	api.Get("/users", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		buf.WriteString("users")
	}))
	api.Get("/posts", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		buf.WriteString("posts")
	}))

	tests := []struct {
		path string
		want string
	}{
		{"/api/users", "users"},
		{"/api/posts", "posts"},
	}

	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			buf.Reset()
			req := httptest.NewRequest(http.MethodGet, tt.path, nil)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			if w.Code != 200 {
				t.Fatalf("expected 200, got %d", w.Code)
			}
			if buf.String() != tt.want {
				t.Fatalf("expected %q, got %q", tt.want, buf.String())
			}
		})
	}
}

func TestGroupMiddlewareIsolation(t *testing.T) {
	r := New()
	var order []string

	r.Use(trackMiddleware("root", &order))

	api := r.Group("/api", trackMiddleware("api", &order))
	web := r.Group("/web", trackMiddleware("web", &order))

	api.Get("/test", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		order = append(order, "api-handler")
	}))
	web.Get("/test", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		order = append(order, "web-handler")
	}))

	// Hit /api/test: should get root + api middleware
	req := httptest.NewRequest(http.MethodGet, "/api/test", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	expected := []string{"root-in", "api-in", "api-handler", "api-out", "root-out"}
	if len(order) != len(expected) {
		t.Fatalf("expected order %v, got %v", expected, order)
	}
	for i, v := range expected {
		if order[i] != v {
			t.Fatalf("expected order %v, got %v", expected, order)
		}
	}

	// Hit /web/test: should get root + web middleware
	order = order[:0]
	req = httptest.NewRequest(http.MethodGet, "/web/test", nil)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)

	expected = []string{"root-in", "web-in", "web-handler", "web-out", "root-out"}
	if len(order) != len(expected) {
		t.Fatalf("expected order %v, got %v", expected, order)
	}
	for i, v := range expected {
		if order[i] != v {
			t.Fatalf("expected order %v, got %v", expected, order)
		}
	}
}

// Middleware added AFTER Handle still wraps the registered route. This is
// the contract that lets framework plugins contribute middleware from their
// Init (which runs after the host has already called Mount/Handle).
func TestLateMiddlewareWrapsExistingRoutes(t *testing.T) {
	r := New()
	r.Get("/ping", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("X-Late", "yes")
			next.ServeHTTP(w, req)
		})
	})

	req := httptest.NewRequest(http.MethodGet, "/ping", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if got := w.Header().Get("X-Late"); got != "yes" {
		t.Fatalf("late middleware did not wrap pre-existing route; X-Late = %q", got)
	}
}

// Group inherits parent middleware via late-binding: middleware appended to
// the parent after Group still applies to routes registered on the child.
func TestGroupSeesLateParentMiddleware(t *testing.T) {
	r := New()
	api := r.Group("/api")
	api.Get("/x", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("X-Parent-Late", "yes")
			next.ServeHTTP(w, req)
		})
	})

	req := httptest.NewRequest(http.MethodGet, "/api/x", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if got := w.Header().Get("X-Parent-Late"); got != "yes" {
		t.Fatalf("group did not inherit late parent middleware; X-Parent-Late = %q", got)
	}
}

// TestRouterUseRaceWithRequests pins that concurrent Use + ServeHTTP
// is data-race-safe. Under -race, an unsynchronized append/read on
// r.middlewares panics. The framework documents app.Use as callable
// at any time (e.g. from a plugin's OnStart after the server is
// already serving), so the chain mutation must be safe vs requests.
func TestRouterUseRaceWithRequests(t *testing.T) {
	r := New()
	r.Get("/probe", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 200 {
			r.Use(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					next.ServeHTTP(w, req)
				})
			})
		}
	}()

	for range 200 {
		req := httptest.NewRequest(http.MethodGet, "/probe", nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
	}
	<-done
}

// TestGroupLateBindsParentNotFound pins that a subrouter served
// directly as an http.Handler picks up the parent's NotFound handler
// even if NotFound was registered AFTER Group was called. The previous
// snapshot semantics in Group meant a stale nil notFound would silently
// 404 through ServeMux's built-in.
func TestGroupLateBindsParentNotFound(t *testing.T) {
	r := New()
	api := r.Group("/api")

	// Register NotFound on parent AFTER Group was constructed.
	r.NotFound(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Parent-NotFound", "yes")
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/api/missing", nil)
	w := httptest.NewRecorder()
	api.ServeHTTP(w, req)

	if got := w.Header().Get("X-Parent-NotFound"); got != "yes" {
		t.Fatalf("subrouter did not resolve parent's late-registered NotFound; X-Parent-NotFound = %q", got)
	}
}

// NotFound handler picks up middleware added after NotFound was called.
func TestNotFoundSeesLateMiddleware(t *testing.T) {
	r := New()
	r.NotFound(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("X-NotFound-Late", "yes")
			next.ServeHTTP(w, req)
		})
	})

	req := httptest.NewRequest(http.MethodGet, "/nope", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if got := w.Header().Get("X-NotFound-Late"); got != "yes" {
		t.Fatalf("late middleware did not wrap NotFound; X-NotFound-Late = %q", got)
	}
}

// TestRouteConflictPanicIsActionable verifies that registering two handlers at
// the same pattern panics with a clear, framework-agnostic message (the
// colliding pattern + the usual fix) rather than ServeMux's terse internal
// panic. This is the "an entity CRUD route and a page both want /posts" case.
func TestRouteConflictPanicIsActionable(t *testing.T) {
	r := New()
	r.Get("/posts", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))

	defer func() {
		rec := recover()
		if rec == nil {
			t.Fatal("expected a panic on duplicate pattern registration, got none")
		}
		msg, _ := rec.(string)
		if !strings.Contains(msg, "route conflict") {
			t.Errorf("panic message should say 'route conflict'; got: %v", rec)
		}
		if !strings.Contains(msg, "/posts") {
			t.Errorf("panic message should name the colliding pattern /posts; got: %v", rec)
		}
		if !strings.Contains(msg, "prefix") {
			t.Errorf("panic message should hint at the path-prefix fix; got: %v", rec)
		}
	}()

	// Second registration at the same pattern → conflict.
	r.Get("/posts", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
}

// TestUncleanPatternPanicIsNotAConflict pins that a pattern the mux
// refuses on its own (an unclean path from a Group prefix ending in "/")
// is reported as an invalid route, not as a conflict with a second
// registration that does not exist.
func TestUncleanPatternPanicIsNotAConflict(t *testing.T) {
	defer func() {
		msg := fmt.Sprint(recover())
		if strings.Contains(msg, "route conflict") || !strings.Contains(msg, "invalid route") {
			t.Fatalf("panic = %q, want an invalid-route message, not a conflict", msg)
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
		err := ValidatePattern(tc.method, tc.pattern)
		if err == nil || !strings.HasPrefix(err.Error(), tc.want) {
			t.Errorf("ValidatePattern(%q, %q) = %v, want %q", tc.method, tc.pattern, err, tc.want)
		}
	}
}

// TestCatchAllRefusesEncodedEmptySegment pins Param's empty-segment rule
// end to end: %2F in a catch-all can't hand a handler an absolute path.
func TestCatchAllRefusesEncodedEmptySegment(t *testing.T) {
	r := New()
	var got string
	r.GetFunc("/files/{p...}", func(_ http.ResponseWriter, req *http.Request) { got = Param(req, "p") })
	for target, want := range map[string]string{
		"/files/%2Fetc/passwd": "",
		"/files/a/%2F/b":       "a/",
		"/files/a/b/":          "a/b/",
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if got != want {
			t.Errorf("%s: Param = %q, want %q", target, got, want)
		}
	}
}
