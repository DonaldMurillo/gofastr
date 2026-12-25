package framework

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/a2a"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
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

func TestTestHandlerMountsAPICatalog(t *testing.T) {
	app := NewApp(
		WithoutDefaultMiddleware(),
		WithConfig(AppConfig{BaseURL: "https://example.com"}),
		WithAPICatalog(APICatalogEntry{
			Anchor:      "/api/custom",
			ServiceDesc: "/api/openapi.json",
			ServiceDoc:  "/api",
			Status:      "/healthz",
		}),
	)

	h := TestHandler(t, app)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/.well-known/api-catalog", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /.well-known/api-catalog = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/linkset+json") {
		t.Errorf("Content-Type = %q, want application/linkset+json", ct)
	}
	var doc struct {
		Linkset []map[string]any `json:"linkset"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("invalid linkset JSON: %v", err)
	}
	if len(doc.Linkset) != 1 || doc.Linkset[0]["anchor"] != "https://example.com/api/custom" {
		t.Fatalf("unexpected linkset: %+v", doc.Linkset)
	}
}

func TestTestHandlerMountsWellKnownHealthAndMCPRoutes(t *testing.T) {
	app := NewApp(
		WithoutDefaultMiddleware(),
		WithConfig(AppConfig{Name: "test-app", BaseURL: "https://example.com"}),
		WithMCP(),
		WithAgentSkills([]AgentSkillEntry{{
			Name:        "hello",
			Description: "Say hello",
			URL:         "https://example.com/skills/hello/SKILL.md",
		}}),
	)

	h := TestHandler(t, app)
	paths := []string{
		"/healthz",
		"/readyz",
		"/.well-known/agent-skills/index.json",
		"/.well-known/mcp/server-card.json",
		"/.well-known/mcp/catalog.json",
		"/.well-known/mcp.json",
		"/mcp/server-card",
	}
	for _, path := range paths {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d, want 200; body=%s", path, rec.Code, rec.Body.String())
		}
	}
}

func TestTestHandlerFinalizeRoutesIdempotent(t *testing.T) {
	app := NewApp(
		WithoutDefaultMiddleware(),
		WithDB(bannerTestDB(t)),
		WithPublicOpenAPI(),
		WithMCP(),
		WithAPICatalog(APICatalogEntry{
			Anchor:      "/api/custom",
			ServiceDesc: "/openapi.json",
		}),
	)
	app.Config.DebugEndpoints = true
	app.Entity("posts", entity.EntityConfig{
		Table:  "posts",
		Fields: []schema.Field{{Name: "title", Type: schema.String}},
	}.WithTimestamps(false))

	if !app.MountLLMMDAndDebugRoutes() {
		t.Fatal("MountLLMMDAndDebugRoutes = false, want true")
	}
	h := TestHandler(t, app)
	hasAPI, hasLLMMD, err := app.finalizeRoutes()
	if err != nil {
		t.Fatalf("second finalizeRoutes: %v", err)
	}
	if !hasAPI || !hasLLMMD {
		t.Fatalf("second finalizeRoutes = (hasAPI=%v, hasLLMMD=%v), want (true, true)", hasAPI, hasLLMMD)
	}
	_ = TestHandler(t, app)

	counts := map[string]int{}
	for _, r := range app.router.Routes() {
		if r.Method == http.MethodGet {
			counts[r.Pattern]++
		}
	}
	for _, p := range []string{
		"/healthz",
		"/readyz",
		"/openapi.json",
		"/api/llm.md",
		"/.well-known/api-catalog",
		"/.well-known/agent-skills/index.json",
		"/.well-known/mcp/server-card.json",
	} {
		if counts[p] != 1 {
			t.Errorf("GET %s registered %d times, want 1", p, counts[p])
		}
	}
	if got := len(app.readinessChecks()); got != 1 {
		t.Errorf("readinessChecks count = %d, want 1", got)
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/.well-known/api-catalog", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /.well-known/api-catalog = %d, want 200", rec.Code)
	}
}

func TestTestHandlerFatalsOnFinalizeRoutesErrorBeforeStartingBatteries(t *testing.T) {
	bat := &testLifecycleBattery{name: "probe"}
	app := NewApp(
		WithoutDefaultMiddleware(),
		WithA2A(A2AConfig{DisableEntitySkills: true}),
	)
	app.RegisterBattery(bat)

	tb := &fakeFatalTB{TB: t}
	func() {
		defer func() { _ = recover() }()
		TestHandler(tb, app)
	}()
	if !tb.fataled {
		t.Fatal("expected TestHandler to call Fatalf when finalizeRoutes returns an error")
	}
	if !bat.inited.Load() {
		t.Fatal("expected battery Init to run before finalizeRoutes")
	}
	if bat.started.Load() {
		t.Fatal("expected TestHandler to abort before starting batteries when finalizeRoutes fails")
	}
	if len(tb.cleanups) != 0 {
		t.Fatalf("expected no battery cleanup registered when finalizeRoutes fails, got %d", len(tb.cleanups))
	}
	if app.routesFinalized {
		t.Fatal("expected routesFinalized to remain false after a finalizeRoutes error")
	}
}

func TestFinalizeRoutesRejectsDevMCPAndA2APathCollision(t *testing.T) {
	app := NewApp(
		WithoutDefaultMiddleware(),
		WithA2A(A2AConfig{
			Path: "/mcp",
			Skills: []a2a.Skill{{
				ID:          "echo",
				Name:        "Echo",
				Description: "Echo test skill",
				Handler:     func(context.Context, a2a.TaskContext) error { return nil },
			}},
		}),
	)
	app.mcpAutoMount = true
	app.mcpMountDevImplied = true

	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_, _, _ = app.finalizeRoutes()
	}()
	if recovered == nil {
		t.Fatal("expected route conflict panic when dev-implied MCP and A2A both target /mcp")
	}
}
