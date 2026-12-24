package framework

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/renderdiag"
)

type testLifecycleBattery struct {
	name     string
	startErr error
	inited   atomic.Bool
	started  atomic.Bool
	stopped  atomic.Bool
}

func (b *testLifecycleBattery) Name() string {
	if b.name != "" {
		return b.name
	}
	return "test-lifecycle"
}

func (b *testLifecycleBattery) Init(app *App) error {
	b.inited.Store(true)
	if b.name != "" {
		return nil
	}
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
	if b.startErr != nil {
		return b.startErr
	}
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

type fakeFatalTB struct {
	testing.TB
	cleanups []func()
	fataled  bool
}

func (f *fakeFatalTB) Helper()                  {}
func (f *fakeFatalTB) Context() context.Context { return context.Background() }
func (f *fakeFatalTB) Cleanup(fn func())        { f.cleanups = append(f.cleanups, fn) }
func (f *fakeFatalTB) Fatalf(string, ...any) {
	f.fataled = true
	panic("fake-fatal")
}

func TestTestHandlerCleansUpStartedBatteriesOnStartFailure(t *testing.T) {
	first := &testLifecycleBattery{name: "first"}
	second := &testLifecycleBattery{name: "second", startErr: errors.New("boom")}
	app := NewApp(WithoutDefaultMiddleware())
	app.RegisterBattery(first)
	app.RegisterBattery(second, "first")

	tb := &fakeFatalTB{TB: t}
	func() {
		defer func() { _ = recover() }()
		TestHandler(tb, app)
	}()
	if !tb.fataled {
		t.Fatal("expected TestHandler to call Fatalf when second battery fails OnStart")
	}
	if !first.started.Load() {
		t.Fatal("expected first battery to have started before second failed")
	}
	for i := len(tb.cleanups) - 1; i >= 0; i-- {
		tb.cleanups[i]()
	}
	if !first.stopped.Load() {
		t.Fatal("expected cleanup registered before StartAll to stop already-started first battery")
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

func TestTestHandlerAttachesRenderGuard(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware())
	app.Router().Get("/check-guard", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		renderdiag.Report(r.Context(), "screen", nil, "boom")
		renderdiag.ReportRetired(r.Context(), "retired")
		w.WriteHeader(http.StatusOK)
	}))
	tb := &fakeErrorTB{TB: t}
	h := TestHandler(tb, app)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/check-guard", nil))
	if tb.errors != 2 {
		t.Fatalf("expected TestHandler render guards to report 2 errors (panic + retired), got %d", tb.errors)
	}
}

type fakeErrorTB struct {
	testing.TB
	errors int
}

func (f *fakeErrorTB) Helper()                  {}
func (f *fakeErrorTB) Context() context.Context { return context.Background() }
func (f *fakeErrorTB) Cleanup(fn func())        { f.TB.Cleanup(fn) }
func (f *fakeErrorTB) Errorf(string, ...any)    { f.errors++ }
