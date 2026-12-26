package router

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

func TestRouter_MethodNotAllowed(t *testing.T) {
	r := New()
	r.Get("/users/{id}", status(http.StatusOK))
	if rr := fallbackServe(r, http.MethodPost, "", "/users/123"); rr.Code == http.StatusOK {
		t.Error("SECURITY: [router] POST to GET-only route returned 200")
	}
}

func TestRouter_PathParamNotTampered(t *testing.T) {
	serveParamEcho(t, "/users/{id}", "id", "/users/abc123", "abc123")
}

func TestRouter_GroupIsolation(t *testing.T) {
	r := New()
	called := ""
	r.Group("/admin").Get("/secret", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { called = "admin"; w.WriteHeader(200) }))
	r.Group("/public").Get("/hello", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { called = "public"; w.WriteHeader(200) }))
	fallbackServe(r, http.MethodGet, "", "/admin/secret")
	if called != "admin" {
		t.Errorf("got %q, want admin", called)
	}
	called = ""
	fallbackServe(r, http.MethodGet, "", "/public/hello")
	if called != "public" {
		t.Errorf("got %q, want public", called)
	}
}

func TestRouter_CatchAllDoesNotLeak(t *testing.T) {
	r := New()
	r.Get("/api/{path...}", status(http.StatusOK))
	if fallbackServe(r, http.MethodGet, "", "/api/users").Code != http.StatusOK {
		t.Error("catch-all did not match /api/users")
	}
	if fallbackServe(r, http.MethodGet, "", "/other").Code == http.StatusOK {
		t.Error("SECURITY: [router] catch-all matched /other")
	}
}

func TestRouter_NotFoundCustom(t *testing.T) {
	r := New()
	r.NotFound(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("custom-404"))
	}))
	if rr := fallbackServe(r, http.MethodGet, "", "/nonexistent"); rr.Code != http.StatusNotFound || !strings.Contains(rr.Body.String(), "custom-404") {
		t.Errorf("got %d %q", rr.Code, rr.Body.String())
	}
}

func TestRouter_RoutesIntrospection(t *testing.T) {
	r := New()
	r.Get("/public", noopHandler())
	r.Get("/admin/secret", noopHandler())
	if len(r.Routes()) != 2 {
		t.Fatalf("expected 2 routes, got %d", len(r.Routes()))
	}
	filtered := r.RoutesFiltered(func(rt RegisteredRoute) bool { return rt.Pattern == "/admin/secret" })
	if len(filtered) != 1 || filtered[0].Pattern != "/public" {
		t.Errorf("SECURITY: [router] RoutesFiltered = %#v", filtered)
	}
}

func TestRouter_ConcurrentRegistration(t *testing.T) {
	r := New()
	r.Get("/ping", status(http.StatusOK))
	done := make(chan struct{})
	for range 50 {
		go func() {
			r.Use(passThrough)
			fallbackServe(r, http.MethodGet, "", "/ping")
			done <- struct{}{}
		}()
	}
	for range 50 {
		<-done
	}
}

func TestRouter_ParamStripsNewlines(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/users/x", nil)
	req.SetPathValue("id", "42\nadmin")
	if got := Param(req, "id"); got != "42" {
		t.Fatalf("Param retained newline: %q", got)
	}
}

func TestRouter_ParamStripsNUL(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/users/x", nil)
	req.SetPathValue("id", "42\x00admin")
	if got := Param(req, "id"); got != "42" {
		t.Fatalf("Param retained NUL: %q", got)
	}
}

func TestRouter_ParamsStripsNewlines(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/users/x/posts/y", nil)
	req.Pattern = "GET /users/{id}/posts/{postId}"
	req.SetPathValue("id", "42\nadmin")
	req.SetPathValue("postId", "7")
	if got := Params(req); got["id"] != "42" {
		t.Fatalf("Params retained newline: %q", got["id"])
	}
}

func TestRouter_ParamsStripsNUL(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/users/x/posts/y", nil)
	req.Pattern = "GET /users/{id}/posts/{postId}"
	req.SetPathValue("id", "42\x00admin")
	req.SetPathValue("postId", "7")
	if got := Params(req); got["id"] != "42" {
		t.Fatalf("Params retained NUL: %q", got["id"])
	}
}

func TestRouter_ParamsCatchAll(t *testing.T) {
	r := New()
	var got map[string]string
	r.Get("/files/{path...}", http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) { got = Params(req) }))
	fallbackServe(r, http.MethodGet, "", "/files/a/b/c")
	if got["path"] != "a/b/c" {
		t.Fatalf("Params = %#v", got)
	}
	if _, leaked := got["path..."]; leaked {
		t.Fatal("Params exposed literal path... key")
	}
}

func TestRouter_CustomNotFoundKeeps405(t *testing.T) {
	r := New()
	r.Get("/u/{id}", status(http.StatusOK))
	r.NotFound(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("nf"))
	}))
	if rr := fallbackServe(r, http.MethodPost, "", "/u/1"); rr.Code != http.StatusMethodNotAllowed || !strings.Contains(rr.Header().Get("Allow"), "GET") {
		t.Fatalf("405 masked: %d Allow=%q", rr.Code, rr.Header().Get("Allow"))
	}
	if rr := fallbackServe(r, http.MethodGet, "", "/nope"); rr.Code != http.StatusNotFound || !strings.Contains(rr.Body.String(), "nf") {
		t.Fatalf("404: %d %q", rr.Code, rr.Body.String())
	}
}

func redirectingPaths() []string {
	return []string{"/admin/panel", "//admin/panel/", "/admin/./panel/", "/x/../admin/panel/"}
}

func TestRedirectRunsMiddlewareChain(t *testing.T) {
	r := New()
	var ran int
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ran++
			w.Header().Set("X-Sec", "on")
			next.ServeHTTP(w, req)
		})
	})
	r.Get("/admin/panel/", noopHandler())
	for _, p := range redirectingPaths() {
		ran = 0
		if rr := fallbackServe(r, http.MethodGet, "", p); ran == 0 || rr.Header().Get("X-Sec") != "on" {
			t.Errorf("%s bypassed chain: code=%d ran=%d", p, rr.Code, ran)
		}
	}
}

func TestRedirectToGatedRouteIs404(t *testing.T) {
	r := New()
	r.SetRouteGate(func(string) bool { return false })
	r.Get("/admin/panel/", noopHandler())
	r.Post("/admin/wipe/", noopHandler())
	if fallbackServe(r, http.MethodGet, "", "/admin/panel/").Code != http.StatusNotFound {
		t.Fatal("gated canonical path not 404")
	}
	for _, p := range redirectingPaths() {
		if rr := fallbackServe(r, http.MethodGet, "", p); rr.Code != http.StatusNotFound {
			t.Errorf("gated %s = %d Location=%q", p, rr.Code, rr.Header().Get("Location"))
		}
	}
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/admin/wipe", strings.NewReader("x=1")))
	if rr.Code != http.StatusNotFound {
		t.Errorf("gated POST /admin/wipe = %d", rr.Code)
	}
}

func TestRedirectStillRedirectsWhenLive(t *testing.T) {
	r := New()
	r.Get("/admin/panel/", noopHandler())
	for _, p := range redirectingPaths() {
		if rr := fallbackServe(r, http.MethodGet, "", p); rr.Code < 300 || rr.Code >= 400 || rr.Header().Get("Location") != "/admin/panel/" {
			t.Errorf("ungated %s = %d loc=%q", p, rr.Code, rr.Header().Get("Location"))
		}
	}
}

func TestUnmatchedPathWorkIsBounded(t *testing.T) {
	r := New()
	const routes = 300
	for i := range routes {
		r.Get(fmt.Sprintf("/route%d/{id}", i), noopHandler())
	}
	miss := httptest.NewRequest(http.MethodGet, "/nope", nil)
	if got := testing.AllocsPerRun(50, func() { r.ServeHTTP(httptest.NewRecorder(), miss) }); got > routes {
		t.Errorf("SECURITY: [router] unmatched request allocated %.0f objects against %d routes", got, routes)
	}
}

func TestParamRejectsEncodedSlash(t *testing.T) {
	r := New()
	var one, rest string
	r.Get("/f/{name}", http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) { one = Param(req, "name") }))
	r.Get("/g/{rest...}", http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) { rest = Param(req, "rest") }))
	fallbackServe(r, http.MethodGet, "", "/f/%2e%2e%2f%2e%2e%2fetc%2fpasswd")
	if strings.Contains(one, "/") {
		t.Errorf("single-segment Param kept slash: %q", one)
	}
	fallbackServe(r, http.MethodGet, "", "/g/a/%2e%2e/%2e%2e/etc/passwd")
	if strings.Contains(rest, "..") {
		t.Errorf("catch-all Param kept dot-segment: %q", rest)
	}
	rest = ""
	fallbackServe(r, http.MethodGet, "", "/g/a/b/c")
	if rest != "a/b/c" {
		t.Errorf("catch-all got %q want a/b/c", rest)
	}
}

func TestParamsKeepsDeclaredKeys(t *testing.T) {
	r := New()
	var got map[string]string
	r.Get("/users/{id}", http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) { got = Params(req) }))
	for _, u := range []string{"/users/%0Aadmin", "/users/%00", "/users/%2fadmin"} {
		got = nil
		fallbackServe(r, http.MethodGet, "", u)
		if _, ok := got["id"]; !ok {
			t.Errorf("Params(%s) omitted declared key: %#v", u, got)
		}
	}
}

func TestSanitizeTruncatesAtFirstBadByte(t *testing.T) {
	for _, c := range []struct {
		in       string
		catchAll bool
		want     string
	}{
		{"ok", false, "ok"}, {"a/evil", false, "a"}, {"a/../../etc/passwd", false, "a"},
		{"../etc/passwd", true, ""}, {"a/../../etc/passwd", true, "a/"}, {"a\nb", true, "a"},
		{"a\rb", false, "a"}, {"a\x00b", false, "a"}, {"...", true, "..."}, {"a..b", false, "a..b"},
		{"docs/a/b/c", true, "docs/a/b/c"}, {"docs/a/", true, "docs/a/"}, {"/etc/passwd", true, ""}, {"a//b", true, "a/"},
	} {
		if got := SanitizePathParam(c.in, c.catchAll); got != c.want {
			t.Errorf("SanitizePathParam(%q, %v) = %q, want %q", c.in, c.catchAll, got, c.want)
		}
	}
}

func TestSanitizeCutsBackslashAndDotSegment(t *testing.T) {
	for _, c := range []struct {
		in       string
		catchAll bool
		want     string
	}{
		{"..\\admin", false, ""}, {"..\\admin", true, ""}, {"docs\\..\\admin", false, "docs"},
		{".", false, ""}, {"a/./b", true, "a/"}, {".env", false, ".env"}, {"a.b", false, "a.b"}, {"v1..2", false, "v1..2"},
	} {
		if got := SanitizePathParam(c.in, c.catchAll); got != c.want {
			t.Errorf("SanitizePathParam(%q, %v) = %q, want %q", c.in, c.catchAll, got, c.want)
		}
	}
}

func TestRouterEmptySegmentShapes(t *testing.T) {
	r := New()
	var itemCalls, allCalls int
	var got map[string]string
	r.Get("/users/{id}", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { itemCalls++ }))
	r.Get("/files/{rest...}", http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) { allCalls++; got = Params(req) }))
	for _, u := range []string{"/users/", "/users"} {
		if w := fallbackServe(r, http.MethodGet, "", u); w.Code != http.StatusNotFound || itemCalls != 0 {
			t.Errorf("GET %s -> %d calls=%d", u, w.Code, itemCalls)
		}
	}
	got = nil
	if w := fallbackServe(r, http.MethodGet, "", "/files/"); w.Code != http.StatusOK || allCalls != 1 {
		t.Fatalf("GET /files/ -> %d calls=%d", w.Code, allCalls)
	}
	if v, ok := got["rest"]; !ok || v != "" {
		t.Errorf("catch-all params = %#v", got)
	}
}

func TestRouterUnregisteredMethodGets405(t *testing.T) {
	r := New()
	var getCalls int
	r.Get("/thing/{id}", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { getCalls++ }))
	r.Put("/thing/{id}", noopHandler())
	fallbackServe(r, http.MethodHead, "", "/thing/1")
	if getCalls != 1 {
		t.Errorf("HEAD calls = %d", getCalls)
	}
	for _, m := range []string{http.MethodPost, http.MethodPatch, http.MethodOptions, "PROPFIND"} {
		getCalls = 0
		w := fallbackServe(r, m, "", "/thing/1")
		if w.Code != http.StatusMethodNotAllowed || getCalls != 0 || w.Header().Get("Allow") != "GET, HEAD, PUT" {
			t.Errorf("%s -> %d calls=%d Allow=%q", m, w.Code, getCalls, w.Header().Get("Allow"))
		}
	}
}

func TestParamUnknownNameFailsEmpty(t *testing.T) {
	r := New()
	var req *http.Request
	r.Get("/users/{id}", http.HandlerFunc(func(_ http.ResponseWriter, rq *http.Request) { req = rq }))
	fallbackServe(r, http.MethodGet, "", "/users/42")
	func() {
		defer func() {
			if recover() == nil {
				t.Error("Param(undeclared) did not panic")
			}
		}()
		_ = Param(req, "other")
	}()
	miss := httptest.NewRequest(http.MethodGet, "/nowhere", nil)
	if Params(miss) != nil || Param(miss, "id") != "" {
		t.Error("unmatched request must return nil/empty")
	}
}

func TestParamsSkipsEndAnchorToken(t *testing.T) {
	r := New()
	var got map[string]string
	r.Get("/exact/{id}/{$}", http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) { got = Params(req) }))
	if w := fallbackServe(r, http.MethodGet, "", "/exact/7/"); w.Code != http.StatusOK || len(got) != 1 || got["id"] != "7" {
		t.Fatalf("got %d params=%#v", w.Code, got)
	}
}

func TestRegisterHookCalledOnRoot(t *testing.T) {
	r := New()
	var mu sync.Mutex
	var got []string
	r.SetRegisterHook(func(m, p string) { mu.Lock(); got = append(got, m+" "+p); mu.Unlock() })
	r.Get("/users/{id}", noopHandler())
	r.Group("/api").Post("/items", noopHandler())
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(got, []string{"GET /users/{id}", "POST /api/items"}) {
		t.Fatalf("got %v", got)
	}
}

func TestRegisterHookNilIsNoop(t *testing.T) {
	r := New()
	r.SetRegisterHook(nil)
	r.Get("/ok", noopHandler())
}

func checkServeHookScope(t *testing.T, scope string) {
	r := New()
	group := r.Group("/api")
	group.Get("/known", status(http.StatusOK))
	group.Handle("", "/any", status(http.StatusAccepted))
	target := r
	if scope == "group" {
		target = group
	} else if scope == "wrapped sibling" {
		target = r.Group("/api")
	}
	target.NotFound(status(http.StatusTeapot))
	target.MethodNotAllowed(status(http.StatusUnprocessableEntity))
	if scope == "wrapped sibling" {
		target.WrapNotFound(passThrough)
		target.WrapMethodNotAllowed(passThrough)
	}
	var calls []string
	r.SetServeHook(func(m, p string) { calls = append(calls, m+" "+p) })
	for _, req := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/api/known", http.StatusOK},
		{http.MethodGet, "/api/any", http.StatusAccepted},
		{http.MethodGet, "/api/missing", http.StatusTeapot},
		{http.MethodPost, "/api/known", http.StatusUnprocessableEntity},
	} {
		if got := fallbackServe(r, req.method, "", req.path).Code; got != req.want {
			t.Errorf("%s %s = %d, want %d", req.method, req.path, got, req.want)
		}
	}
	if !slices.Equal(calls, []string{"GET /api/known", " /api/any"}) {
		t.Errorf("calls = %q", calls)
	}
}

func TestServeHookSkipsFallbacks(t *testing.T) {
	for _, scope := range []string{"root", "group", "wrapped sibling"} {
		t.Run(scope, func(t *testing.T) { checkServeHookScope(t, scope) })
	}
}

func TestRouteGateAllowsWhenTrue(t *testing.T) {
	r := New()
	r.SetRouteGate(func(string) bool { return true })
	called := false
	r.Get("/allowed", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	if w := fallbackServe(r, http.MethodGet, "", "/allowed"); !called || w.Code != 200 {
		t.Fatalf("called=%v code=%d", called, w.Code)
	}
}

func assertGatedBlock(t *testing.T, blockedKey string, register func(*Router), blockedMethod, blockedPath, okMethod, okPath string, okCode int) {
	t.Helper()
	r := New()
	r.SetRouteGate(func(key string) bool { return key != blockedKey })
	register(r)
	if fallbackServe(r, blockedMethod, "", blockedPath).Code != http.StatusNotFound {
		t.Fatalf("%s %s not 404", blockedMethod, blockedPath)
	}
	if fallbackServe(r, okMethod, "", okPath).Code != okCode {
		t.Fatalf("%s %s not %d", okMethod, okPath, okCode)
	}
}

func TestRouteGateBlocksWhenFalse(t *testing.T) {
	assertGatedBlock(t, "GET /blocked", func(r *Router) {
		r.Get("/blocked", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("blocked ran") }))
		r.Get("/open", status(200))
	}, http.MethodGet, "/blocked", http.MethodGet, "/open", 200)
}

func TestRouteGateNilIsNoop(t *testing.T) {
	r := New()
	r.SetRouteGate(nil)
	called := false
	r.Get("/ok", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	fallbackServe(r, http.MethodGet, "", "/ok")
	if !called {
		t.Fatal("handler not called")
	}
}

func TestRouteGateOnlySeesRegisteredKeysOnFallback(t *testing.T) {
	r := New()
	var keys []string
	r.SetRouteGate(func(key string) bool { keys = append(keys, key); return key == "GET /api/notes" })
	r.Group("/api").Get("/notes", status(http.StatusOK))
	r.MethodNotAllowed(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Fallback", "method")
		w.WriteHeader(http.StatusMethodNotAllowed)
	}))
	r.NotFound(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Fallback", "path")
		w.WriteHeader(http.StatusNotFound)
	}))
	if m := fallbackServe(r, http.MethodPost, "", "/api/notes"); m.Code != http.StatusMethodNotAllowed || m.Header().Get("Allow") != "GET, HEAD" || m.Header().Get("X-Fallback") != "method" {
		t.Errorf("405 = %d %v", m.Code, m.Header())
	}
	if m := fallbackServe(r, http.MethodGet, "", "/missing"); m.Code != http.StatusNotFound || m.Header().Get("X-Fallback") != "path" {
		t.Errorf("404 = %d %v", m.Code, m.Header())
	}
	if !slices.Equal(keys, []string{"GET /api/notes", "GET /api/notes"}) {
		t.Errorf("keys = %q", keys)
	}
}

func TestRouteGateBlocksBeforeMiddleware(t *testing.T) {
	r := New()
	mwRan := false
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) { mwRan = true; next.ServeHTTP(w, req) })
	})
	r.SetRouteGate(func(string) bool { return false })
	r.Get("/blocked", noopHandler())
	if w := fallbackServe(r, http.MethodGet, "", "/blocked"); mwRan || w.Code != http.StatusNotFound {
		t.Fatalf("mwRan=%v code=%d", mwRan, w.Code)
	}
}

func TestGateKeyedOnMethodAndPath(t *testing.T) {
	assertGatedBlock(t, "GET /shared", func(r *Router) {
		r.Get("/shared", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("GET ran") }))
		r.Post("/shared", status(201))
	}, http.MethodGet, "/shared", http.MethodPost, "/shared", 201)
}

func TestGateNonModuleMethodNot404(t *testing.T) {
	r := New()
	r.SetRouteGate(func(key string) bool { return key != "GET /hook" })
	r.Get("/hook", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("GET ran") }))
	r.Post("/hook", status(200))
	if fallbackServe(r, http.MethodPost, "", "/hook").Code != 200 {
		t.Fatal("POST not 200")
	}
}

func TestGateAllMethodsGatedIs404(t *testing.T) {
	r := New()
	r.SetRouteGate(func(key string) bool { return key != "GET /only" })
	r.Get("/only", noopHandler())
	if w := fallbackServe(r, http.MethodPost, "", "/only"); w.Code != http.StatusNotFound || w.Header().Get("Allow") != "" {
		t.Fatalf("got %d Allow=%q", w.Code, w.Header().Get("Allow"))
	}
}

func TestGate405ExcludesGatedMethods(t *testing.T) {
	r := New()
	r.SetRouteGate(func(key string) bool { return key != "GET /hook" })
	r.Get("/hook", noopHandler())
	r.Post("/hook", noopHandler())
	w := fallbackServe(r, http.MethodDelete, "", "/hook")
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("code = %d, want 405", w.Code)
	}
	if allow := w.Header().Get("Allow"); allow != "POST" {
		t.Fatalf("Allow = %q, want POST", allow)
	}
}

func TestRouteGateConcurrentSafe(t *testing.T) {
	r := New()
	r.SetRouteGate(func(string) bool { return true })
	r.Get("/hot", status(200))
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 200 {
			r.SetRouteGate(func(string) bool { return true })
		}
	}()
	for range 200 {
		fallbackServe(r, http.MethodGet, "", "/hot")
	}
	<-done
}

func TestRouteGateAddsNoAlloc(t *testing.T) {
	serveAllocs := func(gated bool) float64 {
		r := New()
		if gated {
			r.SetRouteGate(func(string) bool { return true })
		}
		r.Get("/ping", noopHandler())
		req := httptest.NewRequest(http.MethodGet, "/ping", nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return testing.AllocsPerRun(100, func() { r.ServeHTTP(w, req) })
	}
	if plain, gated := serveAllocs(false), serveAllocs(true); gated != plain {
		t.Fatalf("gated=%v plain=%v", gated, plain)
	}
}

func TestPanickingRouteGateFailsClosed(t *testing.T) {
	for _, method := range []string{http.MethodPost, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			defer func() {
				if rec := recover(); rec != nil {
					t.Fatalf("panic escaped: %v", rec)
				}
			}()
			r := New()
			called := false
			r.Post("/guarded", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
			r.SetRouteGate(func(string) bool { panic("gate boom") })
			if w := fallbackServe(r, method, "", "/guarded"); called || w.Code != http.StatusNotFound || w.Header().Get("Allow") != "" {
				t.Fatalf("called=%v code=%d Allow=%q", called, w.Code, w.Header().Get("Allow"))
			}
		})
	}
}

func TestPanickingPreRouteFailsClosed(t *testing.T) {
	defer func() {
		if rec := recover(); rec != nil {
			t.Fatalf("panic escaped: %v", rec)
		}
	}()
	r := New()
	called := false
	r.Get("/guarded", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	r.PreRoute(func(*http.Request) (*http.Request, string) { panic("pre-route boom") })
	req := httptest.NewRequest(http.MethodGet, "/guarded", nil)
	catalog := i18n.NewMapCatalog()
	catalog.Set("fr", i18n.StatusPhrase(http.StatusInternalServerError).Key(), i18n.Message{Text: "erreur interne"})
	ctx := i18n.WithTranslator(i18n.WithContext(req.Context(), i18n.Locale{Tag: "fr"}), i18n.NewTranslator(catalog, "en"))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req.WithContext(ctx))
	if called || w.Code != http.StatusInternalServerError || w.Body.String() != "erreur interne\n" {
		t.Fatalf("called=%v code=%d body=%q", called, w.Code, w.Body.String())
	}
}

type hookPanicCase struct {
	name, method, allow, message string
	status                       int
	served                       bool
	install                      func(*Router)
}

func runHookPanicCase(t *testing.T, tc hookPanicCase, panicValue string) {
	defer func() {
		if rec := recover(); rec != nil {
			t.Fatalf("panic escaped: %v", rec)
		}
	}()
	var output bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	r := New()
	served, chained := false, false
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) { chained = true; next.ServeHTTP(w, req) })
	})
	r.Post("/guarded", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { served = true; w.WriteHeader(http.StatusTeapot) }))
	tc.install(r)
	w := fallbackServe(r, tc.method, "", "/guarded")
	if w.Code != tc.status || w.Header().Get("Allow") != tc.allow || served != tc.served {
		t.Fatalf("got %d allow=%q served=%v", w.Code, w.Header().Get("Allow"), served)
	}
	if tc.name == "pre-route hook" && chained {
		t.Fatal("pre-route panic reached chain")
	}
	if bytes.Count(output.Bytes(), []byte{'\n'}) != 1 {
		t.Fatalf("want 1 slog record, got %q", output.String())
	}
	var record map[string]any
	if err := json.Unmarshal(output.Bytes(), &record); err != nil {
		t.Fatal(err)
	}
	if record["level"] != "ERROR" || record["msg"] != tc.message || record["panic"] != textsafe.Recovered(panicValue) {
		t.Fatalf("unexpected log: %v", record)
	}
	if stack, ok := record["stack"].(string); !ok || !strings.Contains(stack, "TestRouterHookPanicParity") {
		t.Fatalf("stack = %v", record["stack"])
	}
}

func TestRouterHookPanicParity(t *testing.T) {
	const panicValue = "callback\n\x1b[31m\u202e boom"
	cases := []hookPanicCase{
		{name: "route gate on route path", method: http.MethodPost, status: http.StatusNotFound,
			message: "router: route gate panicked; refused", install: func(r *Router) { r.SetRouteGate(func(string) bool { panic(panicValue) }) }},
		{name: "route gate on 405 path", method: http.MethodDelete, status: http.StatusMethodNotAllowed, allow: http.MethodPut,
			message: "router: route gate panicked; refused", install: func(r *Router) {
				r.Put("/guarded", noopHandler())
				r.SetRouteGate(func(key string) bool {
					if key == "POST /guarded" {
						panic(panicValue)
					}
					return true
				})
			}},
		{name: "serve hook", method: http.MethodPost, status: http.StatusTeapot, served: true,
			message: "router: serve hook panicked; ignored", install: func(r *Router) { r.SetServeHook(func(string, string) { panic(panicValue) }) }},
		{name: "pre-route hook", method: http.MethodPost, status: http.StatusInternalServerError,
			message: "router: pre-route hook panicked; request failed", install: func(r *Router) { r.PreRoute(func(*http.Request) (*http.Request, string) { panic(panicValue) }) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { runHookPanicCase(t, tc, panicValue) })
	}
}

func TestPanickingServeHookStillServes(t *testing.T) {
	r := New()
	var ran string
	r.SetServeHook(func(m, p string) { ran = m + " " + p; panic("hook boom") })
	r.Get("/ok", status(http.StatusTeapot))
	if rec := fallbackServe(r, http.MethodGet, "", "/ok"); rec.Code != http.StatusTeapot || ran != "GET /ok" {
		t.Fatalf("got %d ran=%q", rec.Code, ran)
	}
}

func TestConnectRedirectToGatedRouteIs404(t *testing.T) {
	for _, tc := range []struct{ name, method, key string }{
		{"get", http.MethodGet, "GET /admin/panel/"},
		{"methodless", "", " /admin/panel/"},
		{"connect", http.MethodConnect, "CONNECT /admin/panel/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := New()
			r.SetRouteGate(func(p string) bool { return p != tc.key })
			r.Handle(tc.method, "/admin/panel/", noopHandler())
			for _, m := range []string{http.MethodConnect, http.MethodGet} {
				if rr := fallbackServe(r, m, "", "/admin/panel"); rr.Code == http.StatusTemporaryRedirect || rr.Code == http.StatusPermanentRedirect || rr.Code == http.StatusMovedPermanently {
					t.Errorf("gated %s redirected %d", m, rr.Code)
				}
			}
		})
	}
	r := New()
	r.SetRouteGate(func(string) bool { return true })
	r.Handle("", "/admin/panel/", noopHandler())
	if fallbackServe(r, http.MethodConnect, "", "/admin/panel").Code != http.StatusTemporaryRedirect {
		t.Fatal("live CONNECT did not 307")
	}
}

func TestConnectRedirectGateSeesOnlyRouteKeys(t *testing.T) {
	for _, method := range []string{"", http.MethodConnect} {
		t.Run("method="+method, func(t *testing.T) {
			r := New()
			const pattern = "/admin/{section}/"
			want := method + " " + pattern
			var keys []string
			r.SetRouteGate(func(key string) bool { keys = append(keys, key); return key == want })
			r.Handle(method, pattern, status(http.StatusOK))
			rec := fallbackServe(r, http.MethodConnect, "", "/admin/team%20space")
			if rec.Code != http.StatusTemporaryRedirect || rec.Header().Get("Location") != "/admin/team%20space/" || !slices.Equal(keys, []string{want}) {
				t.Errorf("code=%d loc=%q keys=%q", rec.Code, rec.Header().Get("Location"), keys)
			}
		})
	}
}
