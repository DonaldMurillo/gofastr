package framework

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

type testLifecycleBattery struct {
	inited  atomic.Bool
	started atomic.Bool
	stopped atomic.Bool
}

func (b *testLifecycleBattery) Name() string { return "test-lifecycle" }

func (b *testLifecycleBattery) Init(app *App) error {
	b.inited.Store(true)
	app.Router().Get("/__test/battery", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !b.started.Load() {
			http.Error(w, "not started", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ready"))
	}))
	return nil
}

func (b *testLifecycleBattery) OnStart(context.Context) error {
	b.started.Store(true)
	return nil
}

func (b *testLifecycleBattery) OnStop(context.Context) error {
	b.stopped.Store(true)
	return nil
}

func TestTestHandlerRunsBatteryLifecycleAndCleanup(t *testing.T) {
	bat := &testLifecycleBattery{}
	t.Run("subtest", func(t *testing.T) {
		app := NewApp(WithoutDefaultMiddleware())
		app.RegisterBattery(bat)

		h := TestHandler(t, app)
		if !bat.inited.Load() || !bat.started.Load() {
			t.Fatalf("expected battery to be initialized and started, got inited=%v started=%v", bat.inited.Load(), bat.started.Load())
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/__test/battery", nil))
		if rec.Code != http.StatusOK || rec.Body.String() != "ready" {
			t.Fatalf("status=%d body=%q, want 200 ready", rec.Code, rec.Body.String())
		}
	})
	if !bat.stopped.Load() {
		t.Fatal("expected TestHandler t.Cleanup to invoke battery OnStop")
	}
}

func TestTestAppHandlerAccessor(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware())
	app.Router().Get("/ping", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("pong"))
	}))
	ta := TestHarness(t, app)
	rec := httptest.NewRecorder()
	ta.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ping", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "pong" {
		t.Fatalf("status=%d body=%q, want 200 pong", rec.Code, rec.Body.String())
	}
}
