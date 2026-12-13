package router

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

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
						t.Fatalf("construction panic = %v", got)
					}
				}()
				k.wrap(r, func(http.Handler) http.Handler { panic("setup") })
			}()
			if !r.mu.TryLock() {
				t.Fatal("fallback construction left the router locked")
			}
			r.mu.Unlock()
			k.wrap(r, passThrough)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, k.req(""))
			if rec.Code != k.code {
				t.Fatalf("retry status = %d, want %d", rec.Code, k.code)
			}
		})
	}
}

// TestWrapFallbackParity runs WrapNotFound and WrapMethodNotAllowed
// through one table: the chain runs once on a delegated miss, and a Group
// with no handler of its own delegates to the inherited one.
func TestWrapFallbackParity(t *testing.T) {
	ok := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	for _, k := range fallbackKinds {
		t.Run(k.name+"/chain-once", func(t *testing.T) {
			r := New()
			r.Get("/only-get", ok)
			k.set(r, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(k.code) }))
			hits := 0
			r.Use(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					hits++
					next.ServeHTTP(w, req)
				})
			})
			k.wrap(r, passThrough)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, k.req(""))
			if rec.Code != k.code || hits != 1 {
				t.Fatalf("delegated miss: code %d, chain ran %d times; want %d once", rec.Code, hits, k.code)
			}
		})
		t.Run(k.name+"/group-inherits", func(t *testing.T) {
			r := New()
			k.set(r, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-Root-Fallback", "yes")
				w.WriteHeader(k.code)
			}))
			g := r.Group("/g")
			g.Get("/only-get", ok)
			k.wrap(g, passThrough)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, k.req("/g"))
			if rec.Code != k.code || rec.Header().Get("X-Root-Fallback") != "yes" {
				t.Fatalf("group miss: code %d, root fallback %q; want %d from the root handler", rec.Code, rec.Header().Get("X-Root-Fallback"), k.code)
			}
		})
	}
}
