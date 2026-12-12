//go:build red

package framework

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// Open finding. A disabled module serves nothing under its prefix: its
// routes answer 404, and its group middleware and its own 404 and 405
// handlers must never run for a miss or an unknown method there. Today the
// route gate keys only Handle registrations, so a miss under a disabled
// module's prefix still runs that group's middleware and its own NotFound or
// MethodNotAllowed handler.
//
// Gating fallback handlers (a "NOTFOUND <prefix>" key announced to the
// register hook) fixes it, but core/router's
// TestRouteGateOnlySeesRegisteredKeysOnFallback pins the opposite: the gate
// sees registered keys only and a fallback answers whatever the gate says.
// Which way that contract goes is the owner's call.
func TestRedDisabledModuleFallbackStaysDark(t *testing.T) {
	var ran atomic.Int32
	touch := func(w http.ResponseWriter) { ran.Add(1); w.WriteHeader(http.StatusTeapot) }
	app := NewApp()
	app.RegisterModule(&modStub{
		name:     "shop",
		manifest: ModuleManifest{},
		init: func(app *App) error {
			shop := app.Router().Group("/shop", func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					ran.Add(1)
					next.ServeHTTP(w, r)
				})
			})
			shop.NotFound(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { touch(w) }))
			shop.MethodNotAllowed(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { touch(w) }))
			shop.Get("/cart", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte("cart"))
			}))
			return nil
		},
	})
	if err := app.InitPlugins(); err != nil {
		t.Fatalf("InitPlugins: %v", err)
	}
	calls := []struct{ method, path string }{{http.MethodGet, "/shop/missing"}, {http.MethodPost, "/shop/cart"}}
	serve := func(c struct{ method, path string }) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		app.router.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, nil))
		return rec
	}
	for _, c := range calls {
		if rec := serve(c); rec.Code != http.StatusTeapot {
			t.Fatalf("control: %s %s before the disable = %d, want the module's own 418", c.method, c.path, rec.Code)
		}
	}
	if err := app.Modules().Disable(context.Background(), "shop"); err != nil {
		t.Fatalf("Disable: %v", err)
	}
	before := ran.Load()
	for _, c := range append(calls, struct{ method, path string }{http.MethodGet, "/shop/cart"}) {
		if rec := serve(c); rec.Code != http.StatusNotFound {
			t.Errorf("SECURITY: %s %s under a disabled module = %d, want 404", c.method, c.path, rec.Code)
		}
	}
	if got := ran.Load() - before; got != 0 {
		t.Errorf("SECURITY: a disabled module's group middleware or its own 404 or 405 handler ran %d times for requests under its prefix", got)
	}
}
