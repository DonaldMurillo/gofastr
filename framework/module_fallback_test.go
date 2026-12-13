package framework

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func newShopModuleApp(t *testing.T, ran *atomic.Int32) *App {
	t.Helper()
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
	return app
}

func TestDisabledModuleFallbackStaysDark(t *testing.T) {
	var ran atomic.Int32
	app := newShopModuleApp(t, &ran)
	type request struct{ method, path string }
	calls := []request{{http.MethodGet, "/shop/missing"}, {http.MethodPost, "/shop/cart"}}
	serve := func(c request) *httptest.ResponseRecorder {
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
	for _, c := range append(calls, request{http.MethodGet, "/shop/cart"}) {
		if rec := serve(c); rec.Code != http.StatusNotFound {
			t.Errorf("SECURITY: %s %s under a disabled module = %d, want 404", c.method, c.path, rec.Code)
		}
	}
	if got := ran.Load() - before; got != 0 {
		t.Errorf("SECURITY: a disabled module's group middleware or its own 404 or 405 handler ran %d times for requests under its prefix", got)
	}

	if err := app.Modules().Enable(context.Background(), "shop"); err != nil {
		t.Fatal(err)
	}
	for _, c := range calls {
		if rec := serve(c); rec.Code != http.StatusTeapot {
			t.Errorf("after enable: %v got %d", c, rec.Code)
		}
	}
}

func TestModuleMiddlewareAndWrappersFollowEnablement(t *testing.T) {
	app := NewApp()
	var hits atomic.Int32
	count := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			next.ServeHTTP(w, r)
		})
	}
	root := app.Router()
	root.Get("/public", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	app.RegisterModule(&modStub{name: "extras", init: func(app *App) error {
		root.Use(count)
		root.UseInner(count)
		root.WrapNotFound(count)
		root.WrapMethodNotAllowed(count)
		return nil
	}})
	if err := app.InitPlugins(); err != nil {
		t.Fatal(err)
	}
	check := func(want int32) {
		t.Helper()
		hits.Store(0)
		for _, c := range []struct {
			method, path string
			code         int
		}{{"GET", "/public", 200}, {"GET", "/missing", 404}, {"POST", "/public", 405}} {
			rec := httptest.NewRecorder()
			root.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, nil))
			if rec.Code != c.code {
				t.Errorf("%v got %d", c, rec.Code)
			}
		}
		if got := hits.Load(); got != want {
			t.Errorf("middleware and wrappers ran %d times, want %d", got, want)
		}
	}
	check(8)
	if err := app.Modules().Disable(context.Background(), "extras"); err != nil {
		t.Fatal(err)
	}
	check(0)
	if err := app.Modules().Enable(context.Background(), "extras"); err != nil {
		t.Fatal(err)
	}
	check(8)
}
