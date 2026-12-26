package router

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/middleware"
)

func TestAllowNamesImplicitHead(t *testing.T) {
	r := New()
	r.Get("/items", noopHandler())
	r.Post("/orders", noopHandler())
	if w := fallbackServe(r, http.MethodHead, "", "/items"); w.Code != http.StatusOK {
		t.Fatalf("HEAD /items = %d", w.Code)
	}
	if w := fallbackServe(r, http.MethodPost, "", "/items"); w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("POST /items = %d Allow %q", w.Code, w.Header().Get("Allow"))
	}
	if w := fallbackServe(r, http.MethodDelete, "", "/orders"); w.Header().Get("Allow") != "POST" {
		t.Fatalf("DELETE /orders Allow %q", w.Header().Get("Allow"))
	}
	both := New()
	both.Get("/a", noopHandler())
	both.Handle(http.MethodHead, "/a", noopHandler())
	if w := fallbackServe(both, http.MethodPost, "", "/a"); w.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("explicit HEAD Allow %q", w.Header().Get("Allow"))
	}
	gated := New()
	gated.SetRouteGate(func(key string) bool { return key != "GET /items" })
	gated.Get("/items", noopHandler())
	gated.Put("/items", noopHandler())
	if w := fallbackServe(gated, http.MethodDelete, "", "/items"); w.Header().Get("Allow") != "PUT" {
		t.Fatalf("gated GET Allow %q", w.Header().Get("Allow"))
	}
}

func TestAllowListsEveryMatchingPattern(t *testing.T) {
	r := New()
	r.Get("/{id}", noopHandler())
	r.Post("/foo", noopHandler())
	if w := fallbackServe(r, http.MethodDelete, "", "/foo"); w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET, HEAD, POST" {
		t.Fatalf("DELETE /foo = %d Allow %q", w.Code, w.Header().Get("Allow"))
	}
	if w := fallbackServe(r, http.MethodDelete, "", "/bar"); w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("DELETE /bar = %d Allow %q", w.Code, w.Header().Get("Allow"))
	}
}

func TestAllowSurvivesGatedSpecificPattern(t *testing.T) {
	r := New()
	r.SetRouteGate(func(key string) bool { return key != "POST /foo" })
	r.Get("/{id}", noopHandler())
	r.Post("/foo", noopHandler())
	if w := fallbackServe(r, http.MethodDelete, "", "/foo"); w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("DELETE /foo = %d Allow %q", w.Code, w.Header().Get("Allow"))
	}
}

func TestAllowSkipsMethodShadowedByGatedRoute(t *testing.T) {
	r := New()
	r.SetRouteGate(func(key string) bool { return key != "GET /foo" })
	r.Get("/{id}", noopHandler())
	r.Get("/foo", noopHandler())
	r.Post("/foo", noopHandler())
	if w := fallbackServe(r, http.MethodDelete, "", "/foo"); w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "POST" {
		t.Fatalf("DELETE /foo = %d Allow %q", w.Code, w.Header().Get("Allow"))
	}
}

func TestGroupCORSAnswersPreflight(t *testing.T) {
	r := New()
	api := r.Group("/api", middleware.CORS(middleware.CORSConfig{AllowedOrigins: []string{"https://app.example.com"}}))
	api.Post("/items", status(http.StatusCreated))
	req := httptest.NewRequest(http.MethodOptions, "/api/items", nil)
	req.Header.Set("Origin", "https://app.example.com")
	req.Header.Set("Access-Control-Request-Method", "POST")
	req.Header.Set("Access-Control-Request-Headers", "content-type")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent || w.Header().Get("Access-Control-Allow-Origin") != "https://app.example.com" {
		t.Fatalf("preflight = %d origin=%q", w.Code, w.Header().Get("Access-Control-Allow-Origin"))
	}
}

func TestDefault405RunsSharedGroupChain(t *testing.T) {
	r := New()
	r.Use(mark("root"))
	v1 := r.Group("/api", mark("api")).Group("/v1", mark("v1"))
	v1.Get("/items", noopHandler())
	v1.Post("/items", noopHandler())
	w := fallbackServe(r, http.MethodDelete, "", "/api/v1/items")
	if w.Code != http.StatusMethodNotAllowed || ran(w) != "root,api,v1" || w.Header().Get("Allow") != "GET, HEAD, POST" {
		t.Fatalf("got %d ran=%q Allow=%q", w.Code, ran(w), w.Header().Get("Allow"))
	}
}

func TestDefault405SiblingGroupsShareOnlyTheirParent(t *testing.T) {
	r := New()
	r.Use(mark("root"))
	api := r.Group("/api", mark("api"))
	api.Group("", mark("a")).Get("/items", noopHandler())
	api.Group("", mark("b")).Post("/items", noopHandler())
	if w := fallbackServe(r, http.MethodDelete, "", "/api/items"); w.Code != http.StatusMethodNotAllowed || ran(w) != "root,api" {
		t.Fatalf("got %d ran=%q", w.Code, ran(w))
	}
}

func TestCustomRoot405RunsGroupChain(t *testing.T) {
	r := New()
	r.Use(mark("root"))
	r.MethodNotAllowed(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusMethodNotAllowed)
		_, _ = w.Write([]byte("custom"))
	}))
	r.Group("/api", mark("api")).Post("/items", noopHandler())
	r.Get("/plain", noopHandler())
	if w := fallbackServe(r, http.MethodGet, "", "/api/items"); w.Code != http.StatusMethodNotAllowed || w.Body.String() != "custom" || ran(w) != "root,api" {
		t.Fatalf("api: %d %q ran=%q", w.Code, w.Body.String(), ran(w))
	}
	if w := fallbackServe(r, http.MethodPost, "", "/plain"); w.Body.String() != "custom" || ran(w) != "root" {
		t.Fatalf("root: %q ran=%q", w.Body.String(), ran(w))
	}
}

func TestGroup405HandlerRunsChainOnce(t *testing.T) {
	r := New()
	api := r.Group("/api", mark("api"))
	api.MethodNotAllowed(status(http.StatusMethodNotAllowed))
	api.Post("/items", noopHandler())
	if w := fallbackServe(r, http.MethodGet, "", "/api/items"); w.Code != http.StatusMethodNotAllowed || ran(w) != "api" {
		t.Fatalf("got %d ran=%q", w.Code, ran(w))
	}
}

func TestSibling405HandlerRunsSharedOwnerChain(t *testing.T) {
	r := New()
	r.Use(mark("root"))
	r.Group("/api", mark("api")).Post("/items", noopHandler())
	r.Group("/api/items", mark("items")).MethodNotAllowed(status(http.StatusMethodNotAllowed))
	if w := fallbackServe(r, http.MethodOptions, "", "/api/items"); w.Code != http.StatusMethodNotAllowed || ran(w) != "root,api,items" {
		t.Fatalf("got %d ran=%q", w.Code, ran(w))
	}
}

func TestGroupNotFoundAnswersMissesUnderItsPrefix(t *testing.T) {
	r := New()
	r.NotFound(status(404))
	api := r.Group("/api")
	api.GetFunc("/x", func(http.ResponseWriter, *http.Request) {})
	api.NotFound(status(418))
	api.Group("/v2").NotFound(status(419))
	r.Group("/orgs/{org}").NotFound(status(420))
	for target, want := range map[string]int{
		"/api": 418, "/api/missing": 418, "/api/v2/missing": 419, "/api/v2": 419,
		"/apix": 404, "/elsewhere": 404, "/orgs/acme/nope": 420, "/orgs//nope": 404,
	} {
		if got := fallbackServe(r, http.MethodGet, "", target).Code; got != want {
			t.Errorf("GET %s = %d, want %d", target, got, want)
		}
	}
}

func TestGroupMethodNotAllowedAnswersUnderItsPrefix(t *testing.T) {
	r := New()
	api := r.Group("/api")
	api.GetFunc("/x", func(http.ResponseWriter, *http.Request) {})
	api.MethodNotAllowed(status(499))
	r.GetFunc("/y", func(http.ResponseWriter, *http.Request) {})
	if rec := fallbackServe(r, http.MethodPost, "", "/api/x"); rec.Code != 499 || !strings.Contains(rec.Header().Get("Allow"), "GET") {
		t.Errorf("POST /api/x = %d Allow %q", rec.Code, rec.Header().Get("Allow"))
	}
	if got := fallbackServe(r, http.MethodPost, "", "/y").Code; got != http.StatusMethodNotAllowed {
		t.Errorf("POST /y = %d", got)
	}
}

func TestGroupFallbackHonorsExactEndMarker(t *testing.T) {
	r := New()
	r.Group("/exact/{id}/{rest...}").NotFound(status(http.StatusGone))
	exact := r.Group("/exact/{id}/{$}")
	exact.Get("", status(http.StatusOK))
	exact.NotFound(status(http.StatusTeapot))
	exact.MethodNotAllowed(status(http.StatusUnprocessableEntity))
	for _, tt := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/exact/7/", http.StatusOK},
		{http.MethodPost, "/exact/7/", http.StatusUnprocessableEntity},
		{http.MethodGet, "/exact/7/topic", http.StatusGone},
		{http.MethodGet, "/exact/7/%2F", http.StatusOK},
		{http.MethodPost, "/exact/7/%2F", http.StatusUnprocessableEntity},
		{http.MethodGet, "/exact/7/%2F/", http.StatusGone},
		{http.MethodGet, "/exact/7", http.StatusTemporaryRedirect},
	} {
		if got := fallbackServe(r, tt.method, "", tt.path).Code; got != tt.want {
			t.Errorf("%s %s = %d, want %d", tt.method, tt.path, got, tt.want)
		}
	}
	r = New()
	r.Group("/exact/{id}/{rest...}").NotFound(status(http.StatusGone))
	r.Group("/exact/{id}/{$}").NotFound(status(http.StatusTeapot))
	if got := fallbackServe(r, http.MethodGet, "", "/exact/7/").Code; got != http.StatusTeapot {
		t.Errorf("exact-end fallback = %d", got)
	}
	if got := fallbackServe(r, http.MethodGet, "", "/exact/7").Code; got != http.StatusNotFound {
		t.Errorf("without slash = %d", got)
	}
}

func TestGroupFallbackStaysInsideTheServedRouter(t *testing.T) {
	r := New()
	a, b := r.Group("/a"), r.Group("/b")
	b.NotFound(status(418))
	if fallbackServe(a, http.MethodGet, "", "/b/missing").Code == 418 {
		t.Fatal("serving /a ran sibling /b's NotFound")
	}
}

func TestHostGroupNotFound(t *testing.T) {
	r := New()
	h := r.Group("api.example.com")
	h.GetFunc("/x", func(http.ResponseWriter, *http.Request) {})
	h.NotFound(status(418))
	if fallbackServe(r, http.MethodGet, "api.example.com:8443", "/missing").Code != 418 {
		t.Error("host group miss did not run")
	}
	if fallbackServe(r, http.MethodGet, "other.example.com", "/missing").Code == 418 {
		t.Error("other host ran host group NotFound")
	}
}

func TestGroupWrapNotFoundDelegatesToInherited(t *testing.T) {
	r := New()
	r.NotFound(status(418))
	r.Group("/api").WrapNotFound(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("X-Wrapped", "1")
			next.ServeHTTP(w, req)
		})
	})
	if rec := fallbackServe(r, http.MethodGet, "", "/api/missing"); rec.Code != 418 || rec.Header().Get("X-Wrapped") != "1" {
		t.Errorf("got %d wrapped=%q", rec.Code, rec.Header().Get("X-Wrapped"))
	}
}

func checkGroupPrefix(t *testing.T, prefix string, ok bool) {
	t.Helper()
	defer func() {
		rec := recover()
		if ok && rec != nil {
			t.Errorf("Group(%q) panicked: %v", prefix, rec)
		}
		if !ok && rec == nil {
			t.Errorf("Group(%q) was accepted", prefix)
		}
	}()
	New().Group(prefix)
}

func TestGroupRefusesBarePrefix(t *testing.T) {
	for prefix, ok := range map[string]bool{
		"v1": false, "api/v1": false, "localhost:8080": false, "api.example.com:1": false,
		"api.example.com": true, "api.example.com/v": true, "localhost": true, "/v1": true, "": true,
	} {
		checkGroupPrefix(t, prefix, ok)
	}
	New().Group("/api").Group("v1")
}

func TestGroupFallbackRanksBySpecificity(t *testing.T) {
	for _, literalFirst := range []bool{true, false} {
		r := New()
		r.NotFound(status(404))
		add := []func(){
			func() { r.Group("/t/acme").NotFound(status(418)) },
			func() { r.Group("/t/{tenant}").NotFound(status(419)) },
		}
		if !literalFirst {
			add[0], add[1] = add[1], add[0]
		}
		add[0]()
		add[1]()
		if fallbackServe(r, http.MethodGet, "", "/t/acme/missing").Code != 418 {
			t.Errorf("literalFirst=%v: literal lost", literalFirst)
		}
		if fallbackServe(r, http.MethodGet, "", "/t/other/missing").Code != 419 {
			t.Errorf("literalFirst=%v: wildcard lost", literalFirst)
		}
	}
	r := New()
	r.Group("api.example.com").NotFound(status(418))
	r.Group("/a/very/long/path/prefix").NotFound(status(419))
	if fallbackServe(r, http.MethodGet, "api.example.com", "/a/very/long/path/prefix/missing").Code != 418 {
		t.Error("host group lost to longer path group")
	}
}

func TestGroupWrapNotFoundResolvesNextPerRequest(t *testing.T) {
	r := New()
	r.Group("/app").WrapNotFound(passThrough)
	r.NotFound(status(418))
	if fallbackServe(r, http.MethodGet, "", "/app/screen").Code != 418 {
		t.Error("wrap before root NotFound failed")
	}
	r = New()
	r.NotFound(status(404))
	r.Group("/api").NotFound(status(418))
	r.Group("/api/v2").WrapNotFound(passThrough)
	if fallbackServe(r, http.MethodGet, "", "/api/v2/missing").Code != 418 {
		t.Error("sibling inherit failed")
	}
	r = New()
	r.NotFound(status(418))
	r.Group("/api").WrapNotFound(passThrough)
	r.Group("/api/v2").WrapNotFound(passThrough)
	done := make(chan int, 1)
	go func() { done <- fallbackServe(r, http.MethodGet, "", "/api/v2/missing").Code }()
	select {
	case got := <-done:
		if got != 418 {
			t.Errorf("nested lazy wrappers = %d", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("nested lazy WrapNotFound looped")
	}
}

func TestRootServesAbsolutePaths(t *testing.T) {
	root := New()
	group := root.Group("/a").Group("/b")
	if group.Root() != root || root.Root() != root {
		t.Fatal("Root mismatch")
	}
	group.Root().Get("/elsewhere", status(http.StatusNoContent))
	if fallbackServe(root, http.MethodGet, "", "/elsewhere").Code != http.StatusNoContent {
		t.Fatal("GET /elsewhere failed")
	}
}

func TestGroupFallbackMatchesEscapedSegments(t *testing.T) {
	r := New()
	r.NotFound(status(404))
	r.Group("/files/{id}/edit").NotFound(status(418))
	if fallbackServe(r, http.MethodGet, "", "/files/a%2Fb/edit/missing").Code != 418 {
		t.Error("escaped segment fallback failed")
	}
}

func TestGroupFallbackMatchesMuxCoverage(t *testing.T) {
	r := New()
	r.Get("/api/known", status(http.StatusOK))
	r.Get("/files/%2F/known", status(http.StatusOK))
	for _, prefix := range []string{"example.test/api", "/files/{name}"} {
		g := r.Group(prefix)
		g.Get("/known", status(http.StatusOK))
		g.NotFound(status(http.StatusTeapot))
		g.MethodNotAllowed(status(http.StatusUnprocessableEntity))
	}
	for _, tc := range []struct {
		name, host, path string
		covered          bool
	}{
		{"host port", "example.test:8443", "/api", true},
		{"different host case", "EXAMPLE.test", "/api", false},
		{"escaped slash in name", "", "/files/a%2Fb", true},
		{"escaped slash only", "", "/files/%2f", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want404, want405 := http.StatusNotFound, http.StatusMethodNotAllowed
			if tc.covered {
				want404, want405 = http.StatusTeapot, http.StatusUnprocessableEntity
			}
			if got := fallbackServe(r, http.MethodGet, tc.host, tc.path+"/missing").Code; got != want404 {
				t.Errorf("404 = %d want %d", got, want404)
			}
			if got := fallbackServe(r, http.MethodPost, tc.host, tc.path+"/known").Code; got != want405 {
				t.Errorf("405 = %d want %d", got, want405)
			}
		})
	}
	if fallbackServe(r, http.MethodConnect, "example.test:8443", "/api/missing").Code != http.StatusNotFound {
		t.Error("CONNECT with host port did not 404")
	}
}

func TestGroupWrapDelegationStaysInsideTheServedRouter(t *testing.T) {
	r := New()
	a, b := r.Group("/x"), r.Group("/x")
	a.Post("/item", status(200))
	a.WrapNotFound(passThrough)
	a.WrapMethodNotAllowed(passThrough)
	b.NotFound(status(418))
	b.MethodNotAllowed(status(418))
	for _, path := range []string{"/x/missing", "/x/item"} {
		if fallbackServe(a, http.MethodGet, "", path).Code == 418 {
			t.Errorf("group a ran sibling b on %s", path)
		}
		if fallbackServe(r, http.MethodGet, "", path).Code != 418 {
			t.Errorf("root did not delegate to b on %s", path)
		}
	}
}

func TestRootRedispatchResetsFallbackScope(t *testing.T) {
	r := New()
	a, b, c := r.Group("/x"), r.Group("/x"), r.Group("/c")
	a.Post("/item", status(200))
	c.Post("/y", status(200))
	a.WrapNotFound(passThrough)
	a.WrapMethodNotAllowed(passThrough)
	b.NotFound(status(418))
	b.MethodNotAllowed(status(418))
	redispatch := func(to string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Path == to {
				w.WriteHeader(499)
				return
			}
			next := req.Clone(req.Context())
			next.URL.Path = to
			r.ServeHTTP(w, next)
		})
	}
	c.NotFound(redispatch("/x/missing"))
	c.MethodNotAllowed(redispatch("/x/item"))
	for _, path := range []string{"/c/missing", "/c/y"} {
		if got := fallbackServe(c, http.MethodGet, "", path).Code; got != 418 {
			t.Errorf("%s redispatched = %d, want 418", path, got)
		}
	}
}

func TestMethodNotAllowedCustomHandler(t *testing.T) {
	r := New()
	r.Get("/items", status(http.StatusOK))
	r.MethodNotAllowed(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Custom-405", "yes")
		w.WriteHeader(http.StatusTeapot)
	}))
	if w := fallbackServe(r, http.MethodPost, "", "/items"); w.Code != http.StatusTeapot || w.Header().Get("X-Custom-405") != "yes" {
		t.Fatalf("got %d header=%q", w.Code, w.Header().Get("X-Custom-405"))
	}
}

func TestMethodNotAllowedKeepsAllowHeader(t *testing.T) {
	r := New()
	r.Get("/things", noopHandler())
	r.MethodNotAllowed(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusMethodNotAllowed)
		_, _ = w.Write([]byte("custom"))
	}))
	if w := fallbackServe(r, http.MethodDelete, "", "/things"); w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("got %d Allow=%q", w.Code, w.Header().Get("Allow"))
	}
}

func TestMethodNotAllowedDefaultIsBare405(t *testing.T) {
	r := New()
	r.Get("/widgets", noopHandler())
	if w := fallbackServe(r, http.MethodPost, "", "/widgets"); w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("got %d Allow=%q", w.Code, w.Header().Get("Allow"))
	}
}

func TestGatedMethodsStillReturn404(t *testing.T) {
	r := New()
	r.SetRouteGate(func(key string) bool { return key != "GET /secret" })
	r.Get("/secret", noopHandler())
	r.MethodNotAllowed(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("MethodNotAllowed must not run for all-gated paths")
	}))
	if w := fallbackServe(r, http.MethodPost, "", "/secret"); w.Code != http.StatusNotFound || w.Header().Get("Allow") != "" {
		t.Fatalf("got %d Allow=%q", w.Code, w.Header().Get("Allow"))
	}
}

func TestMethodNotAllowedSeesLateMiddleware(t *testing.T) {
	r := New()
	r.Get("/late", noopHandler())
	r.MethodNotAllowed(status(http.StatusMethodNotAllowed))
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("X-405-Late", "yes")
			next.ServeHTTP(w, req)
		})
	})
	if w := fallbackServe(r, http.MethodPost, "", "/late"); w.Header().Get("X-405-Late") != "yes" {
		t.Fatalf("X-405-Late = %q", w.Header().Get("X-405-Late"))
	}
}

func TestDefaultFallbacksRunMiddleware(t *testing.T) {
	r := New()
	r.Get("/only-get", noopHandler())
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("X-Chain", "yes")
			next.ServeHTTP(w, req)
		})
	})
	if w := fallbackServe(r, http.MethodPost, "", "/only-get"); w.Code != http.StatusMethodNotAllowed || w.Header().Get("X-Chain") != "yes" {
		t.Fatalf("405: %d %q", w.Code, w.Header().Get("X-Chain"))
	}
	if w := fallbackServe(r, http.MethodGet, "", "/nope"); w.Code != http.StatusNotFound || w.Header().Get("X-Chain") != "yes" {
		t.Fatalf("404: %d %q", w.Code, w.Header().Get("X-Chain"))
	}
}

func TestNotFoundReplaceWarns(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)
	r := New()
	r.NotFound(http.NotFoundHandler())
	if buf.Len() != 0 {
		t.Fatalf("first install warned: %s", buf.String())
	}
	r.NotFound(http.NotFoundHandler())
	if !bytes.Contains(buf.Bytes(), []byte("NotFound handler replaced")) {
		t.Fatalf("second install did not warn: %s", buf.String())
	}
}

func TestWrapNotFoundDoesNotWarn(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)
	r := New()
	r.NotFound(http.NotFoundHandler())
	r.WrapNotFound(passThrough)
	if buf.Len() != 0 {
		t.Fatalf("WrapNotFound warned: %s", buf.String())
	}
}

type fallbackKind struct {
	name string
	code int
	set  func(*Router, http.Handler)
	wrap func(*Router, func(http.Handler) http.Handler)
	req  func(path string) *http.Request
}

var fallbackKinds = []fallbackKind{
	{"404", http.StatusNotFound, (*Router).NotFound, (*Router).WrapNotFound,
		func(p string) *http.Request { return httptest.NewRequest(http.MethodGet, p+"/missing", nil) }},
	{"405", http.StatusMethodNotAllowed, (*Router).MethodNotAllowed, (*Router).WrapMethodNotAllowed,
		func(p string) *http.Request { return httptest.NewRequest(http.MethodPost, p+"/only-get", nil) }},
}

func passThrough(next http.Handler) http.Handler { return next }

func TestFallbackConstructionPanicAllowsRetry(t *testing.T) {
	for _, k := range fallbackKinds {
		t.Run(k.name, func(t *testing.T) {
			r := New()
			r.Get("/only-get", http.NotFoundHandler())
			func() {
				defer func() {
					if got := recover(); got != "setup" {
						t.Fatalf("panic = %v", got)
					}
				}()
				k.wrap(r, func(http.Handler) http.Handler { panic("setup") })
			}()
			if !r.mu.TryLock() {
				t.Fatal("router stayed locked")
			}
			r.mu.Unlock()
			k.wrap(r, passThrough)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, k.req(""))
			if rec.Code != k.code {
				t.Fatalf("retry = %d, want %d", rec.Code, k.code)
			}
		})
	}
}

func TestWrapFallbackParity(t *testing.T) {
	for _, k := range fallbackKinds {
		t.Run(k.name+"/chain-once", func(t *testing.T) {
			r := New()
			r.Get("/only-get", noopHandler())
			k.set(r, status(k.code))
			hits := 0
			r.Use(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) { hits++; next.ServeHTTP(w, req) })
			})
			k.wrap(r, passThrough)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, k.req(""))
			if rec.Code != k.code || hits != 1 {
				t.Fatalf("code=%d hits=%d", rec.Code, hits)
			}
		})
		t.Run(k.name+"/group-inherits", func(t *testing.T) {
			r := New()
			k.set(r, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-Root-Fallback", "yes")
				w.WriteHeader(k.code)
			}))
			g := r.Group("/g")
			g.Get("/only-get", noopHandler())
			k.wrap(g, passThrough)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, k.req("/g"))
			if rec.Code != k.code || rec.Header().Get("X-Root-Fallback") != "yes" {
				t.Fatalf("code=%d root=%q", rec.Code, rec.Header().Get("X-Root-Fallback"))
			}
		})
	}
}

func TestWrapMethodNotAllowedDelegates(t *testing.T) {
	r := New()
	r.Get("/claimed/x", noopHandler())
	r.Get("/other", noopHandler())
	api := r.Group("/grp")
	api.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("X-Group-Chain", "yes")
			next.ServeHTTP(w, req)
		})
	})
	api.Get("/x", noopHandler())
	r.MethodNotAllowed(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Previous-405", "yes")
		w.WriteHeader(http.StatusMethodNotAllowed)
	}))
	r.WrapMethodNotAllowed(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if strings.HasPrefix(req.URL.Path, "/claimed/") || strings.HasPrefix(req.URL.Path, "/grp/") {
				w.Header().Set("X-Seen-Allow", w.Header().Get("Allow"))
				w.WriteHeader(http.StatusTeapot)
				return
			}
			next.ServeHTTP(w, req)
		})
	})
	for _, tc := range []struct {
		path      string
		code      int
		prev, grp string
	}{
		{"/claimed/x", http.StatusTeapot, "", ""},
		{"/grp/x", http.StatusTeapot, "", "yes"},
		{"/other", http.StatusMethodNotAllowed, "yes", ""},
	} {
		rec := fallbackServe(r, http.MethodPut, "", tc.path)
		if rec.Code != tc.code || rec.Header().Get("X-Previous-405") != tc.prev || rec.Header().Get("X-Group-Chain") != tc.grp {
			t.Errorf("PUT %s: %d prev=%q grp=%q", tc.path, rec.Code, rec.Header().Get("X-Previous-405"), rec.Header().Get("X-Group-Chain"))
		}
		if tc.code == http.StatusTeapot && rec.Header().Get("X-Seen-Allow") != "GET, HEAD" {
			t.Errorf("PUT %s Allow=%q", tc.path, rec.Header().Get("X-Seen-Allow"))
		}
	}
	bare := New()
	bare.Get("/x", noopHandler())
	bare.WrapMethodNotAllowed(passThrough)
	if rec := fallbackServe(bare, http.MethodPost, "", "/x"); rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
		t.Errorf("bare 405: %d Allow=%q", rec.Code, rec.Header().Get("Allow"))
	}
}

func TestWrapNotFound_DelegatesToPreviousHandler(t *testing.T) {
	r := New()
	r.NotFound(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Previous-NotFound", "yes")
		w.WriteHeader(http.StatusNotFound)
	}))
	r.WrapNotFound(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if strings.HasPrefix(req.URL.Path, "/claimed/") {
				w.WriteHeader(http.StatusTeapot)
				return
			}
			next.ServeHTTP(w, req)
		})
	})
	if rec := fallbackServe(r, http.MethodGet, "", "/claimed/x"); rec.Code != http.StatusTeapot || rec.Header().Get("X-Previous-NotFound") != "" {
		t.Fatalf("claimed: %d prev=%q", rec.Code, rec.Header().Get("X-Previous-NotFound"))
	}
	if rec := fallbackServe(r, http.MethodGet, "", "/other"); rec.Code != http.StatusNotFound || rec.Header().Get("X-Previous-NotFound") != "yes" {
		t.Fatalf("delegated: %d prev=%q", rec.Code, rec.Header().Get("X-Previous-NotFound"))
	}
}

func TestWrapNotFound_NoPreviousHandlerUsesPlain404(t *testing.T) {
	r := New()
	r.Get("/real", status(http.StatusOK))
	r.WrapNotFound(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Path == "/claimed" {
				w.WriteHeader(http.StatusTeapot)
				return
			}
			next.ServeHTTP(w, req)
		})
	})
	if fallbackServe(r, http.MethodGet, "", "/claimed").Code != http.StatusTeapot {
		t.Fatal("claimed failed")
	}
	if rec := fallbackServe(r, http.MethodGet, "", "/nothing"); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "404") {
		t.Fatalf("unclaimed: %d %q", rec.Code, rec.Body.String())
	}
}

func TestWrapNotFound_MiddlewareRunsOnce(t *testing.T) {
	r := New()
	r.NotFound(status(http.StatusNotFound))
	var hits int
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			hits++
			w.Header().Add("X-Chain-Run", "1")
			next.ServeHTTP(w, req)
		})
	})
	r.WrapNotFound(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Path == "/claimed" {
				w.WriteHeader(http.StatusTeapot)
				return
			}
			next.ServeHTTP(w, req)
		})
	})
	if rec := fallbackServe(r, http.MethodGet, "", "/delegated"); rec.Code != http.StatusNotFound || hits != 1 || len(rec.Header().Values("X-Chain-Run")) != 1 {
		t.Fatalf("delegated: %d hits=%d", rec.Code, hits)
	}
	hits = 0
	if rec := fallbackServe(r, http.MethodGet, "", "/claimed"); rec.Code != http.StatusTeapot || hits != 1 {
		t.Fatalf("claimed: %d hits=%d", rec.Code, hits)
	}
}

func TestWrapNotFound_Leaves405AndMatchedRoutesAlone(t *testing.T) {
	r := New()
	r.Get("/thing", status(http.StatusOK))
	r.NotFound(status(http.StatusNotFound))
	r.WrapNotFound(func(http.Handler) http.Handler { return status(http.StatusTeapot) })
	if fallbackServe(r, http.MethodGet, "", "/thing").Code != http.StatusOK {
		t.Fatal("matched route failed")
	}
	if fallbackServe(r, http.MethodPost, "", "/thing").Code != http.StatusMethodNotAllowed {
		t.Fatal("405 did not bypass WrapNotFound")
	}
}
