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
	"time"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/middleware"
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
