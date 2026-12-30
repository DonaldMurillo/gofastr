package framework

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/uinodev1"
	"github.com/DonaldMurillo/gofastr/core/a2a"
	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/moduleproto"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/stream"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/cron"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	fdb "github.com/DonaldMurillo/gofastr/framework/db"
	fembed "github.com/DonaldMurillo/gofastr/framework/embed"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/internal/pmtestkit"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	frameworkopenapi "github.com/DonaldMurillo/gofastr/framework/openapi"
	"github.com/DonaldMurillo/gofastr/framework/routegroup"
	"github.com/DonaldMurillo/gofastr/framework/semcov"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
)

var (
	errStored     = errors.New("stored creation error")
	covNoopHTTP   = http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	covTitleField = []schema.Field{{Name: "title", Type: schema.String}}
)

func covBareApp(opts ...AppOption) *App {
	return NewApp(append([]AppOption{WithoutDefaultMiddleware()}, opts...)...)
}

func forEachBareApp(t *testing.T, fn func(t *testing.T, db *sql.DB, app *App)) {
	t.Helper()
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) { fn(t, db, covBareApp(WithDB(db))) })
}

func noopMCPTool(context.Context, map[string]any) (any, error) { return "ok", nil }

func noCRUD(eps ...entity.Endpoint) entity.EntityConfig {
	return entity.EntityConfig{Fields: covTitleField, Exposure: &entity.ExposureConfig{CRUD: new(false)}, Endpoints: eps}
}

func covPostsMCPCfg() entity.EntityConfig {
	return entity.EntityConfig{Table: "posts", Fields: covTitleField, Exposure: &entity.ExposureConfig{MCP: true}}.WithTimestamps(false)
}

func mustPanicEntity(t *testing.T, cfg entity.EntityConfig) {
	t.Helper()
	mustPanic(t, func() { covBareApp().Entity("posts", cfg) })
}

func mustPanicGroupEntity(t *testing.T, cfg entity.EntityConfig) {
	t.Helper()
	app := covBareApp()
	mustPanic(t, func() { app.GroupEntity(app.Group("/api"), "posts", cfg) })
}

func shutdownWithin(app *App, d time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	return app.Shutdown(ctx)
}

func newQuietApp(opts ...AppOption) *App {
	app := covBareApp(opts...)
	app.startupOutput = io.Discard
	app.Config.DisableSignalHandling = true
	return app
}

func startReadyAddr(t *testing.T, app *App) (string, <-chan error) {
	t.Helper()
	ready, done := make(chan string, 1), make(chan error, 1)
	app.OnReady(func(addr string) { ready <- addr })
	go func() { done <- app.Start("127.0.0.1:0") }()
	select {
	case addr := <-ready:
		return addr, done
	case err := <-done:
		t.Fatalf("Start returned before ready: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("Start never became ready")
	}
	return "", done
}

func covHarnessApp(t *testing.T) *TestApp {
	t.Helper()
	app := covBareApp()
	app.Router().Get("/ok", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Test", "yes")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"hello":"world"}`))
	}))
	return TestHarness(t, app)
}

func TestCovHarnessAssertions(t *testing.T) {
	ta := covHarnessApp(t)
	resp := ta.Get("/ok")
	resp.AssertStatus(t, http.StatusOK).AssertHeader(t, "X-Test", "yes").AssertBodyContains(t, "world").AssertJSON(t, map[string]any{"hello": "world"})
	wantEq(t, resp.Status(), http.StatusOK)
	wantContains(t, resp.Body(), "world")
	var out map[string]string
	must(t, resp.JSON(&out))
	wantEq(t, out["hello"], "world")
	resp.Close()
	ta.Close()
}

func TestCovTestResponseNoRecorder(t *testing.T) {
	tr := &TestResponse{err: errors.New("boom")}
	wantEq(t, tr.Body(), "")
	wantEq(t, tr.Status(), 0)
}

func TestCovHarnessPostMarshalError(t *testing.T) {
	wantErr(t, covHarnessApp(t).Post("/ok", make(chan int)).err, "expected stored marshal error")
}

func TestCovHarnessVerbsAndBuilder(t *testing.T) {
	app := covBareApp()
	app.Router().Put("/p", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(201) }))
	app.Router().Delete("/d", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
	app.Router().Post("/b", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { b, _ := io.ReadAll(r.Body); _, _ = w.Write(b) }))
	ta := TestHarness(t, app)
	ta.Put("/p", map[string]any{"x": 1}).AssertStatus(t, 201)
	ta.Delete("/d").AssertStatus(t, 204)
	ta.Request(http.MethodPost, "/b", nil).WithHeader("X-Custom", "1").WithBody(map[string]any{"k": "v"}).Execute().AssertStatus(t, http.StatusOK).AssertBodyContains(t, `"k":"v"`)
	ta.Request(http.MethodPost, "/b", nil).WithBody(strings.NewReader("raw-bytes")).Execute().AssertBodyContains(t, "raw-bytes")
}

func TestCovBatteryInvalidName(t *testing.T) {
	wantErr(t, NewBatteryManager().Register(&mockBattery{name: "   "}), "expected invalid-name error")
}

func TestCovGetAsErrors(t *testing.T) {
	bm := NewBatteryManager()
	_ = bm.Register(&mockBattery{name: "x"})
	wantErr(t, err2(GetAs[*mockBattery](bm, "missing")), "expected not-found error")
	wantErr(t, err2(GetAs[*depsBattery](bm, "x")), "expected type-mismatch error")
}

func TestCovInitBatteryPanics(t *testing.T) {
	bm := NewBatteryManager()
	_ = bm.Register(&panicBattery{name: "panicky"})
	wantErrContains(t, bm.InitAll(&App{}), "panicked")
}

func TestCovInitAllSkipsInitialized(t *testing.T) {
	bm, b := NewBatteryManager(), &countBattery{name: "once"}
	_ = bm.Register(b)
	must(t, bm.InitAll(&App{}))
	must(t, bm.InitAll(&App{}))
	wantEq(t, b.inits, 1)
}

func TestCovStartStopErrors(t *testing.T) {
	bm := NewBatteryManager()
	_ = bm.Register(&mockBattery{name: "s", startErr: errors.New("start boom")})
	must(t, bm.InitAll(&App{}))
	wantErr(t, bm.StartAll(context.Background()), "expected StartAll error")
	bm2 := NewBatteryManager()
	_ = bm2.Register(&mockBattery{name: "t", stopErr: errors.New("stop boom")})
	_ = bm2.InitAll(&App{})
	_ = bm2.StartAll(context.Background())
	wantErr(t, bm2.StopAll(context.Background()), "expected StopAll error")
}

type panicBattery struct{ name string }

func (p *panicBattery) Name() string    { return p.name }
func (p *panicBattery) Init(*App) error { panic("init kaboom") }

type countBattery struct {
	name  string
	inits int
}

func (c *countBattery) Name() string {
	if c.name == "" {
		return "count"
	}
	return c.name
}
func (c *countBattery) Init(*App) error { c.inits++; return nil }

func TestCovRegistryRegisterErrors(t *testing.T) {
	r := NewRegistry()
	wantErr(t, r.Register(nil), "expected nil-entity error")
	wantErr(t, r.Register(entity.Define("", entity.EntityConfig{})), "expected empty-name error")
}

func TestCovRegistrySetDBPropagates(t *testing.T) {
	r := NewRegistry()
	early := entity.Define("posts", entity.EntityConfig{Table: "posts"})
	must(t, r.Register(early))
	db, own := openMemDB(t), openMemDB(t)
	r.SetDB(db)
	wantTrue(t, early.DB == db, "SetDB did not reach already-registered entity")
	late, owned := entity.Define("comments", entity.EntityConfig{Table: "comments"}), entity.Define("tags", entity.EntityConfig{Table: "tags"})
	owned.DB = own
	must(t, r.Register(late))
	must(t, r.Register(owned))
	checkTrue(t, late.DB == db, "Register after SetDB did not inherit registry DB")
	checkTrue(t, owned.DB == own, "Register replaced entity's own DB")
}

func TestCovSetFlagStoreAfterUse(t *testing.T) {
	app := covBareApp()
	_ = app.Flags()
	mustPanic(t, func() { app.SetFlagStore(nil) })
}

func TestCovWithLogger(t *testing.T) {
	l := slog.New(slog.DiscardHandler)
	wantTrue(t, covBareApp(WithLogger(l)).Logger() == l, "WithLogger did not store logger")
}

func TestCovWithLoggerNilPanics(t *testing.T) { mustPanic(t, func() { WithLogger(nil) }) }

func TestCovFormatBytes(t *testing.T) {
	wantEq(t, formatBytes(512), "512 B")
	wantEq(t, formatBytes(1024), "1.0 KB")
	wantTruef(t, strings.HasSuffix(formatBytes(5*1024*1024), "MB"), "MB: %q", formatBytes(5*1024*1024))
}

func TestCovUseNoMiddleware(t *testing.T) {
	app := covBareApp()
	wantTrue(t, app.Use() == app, "Use() with no args should return app")
}

func TestCovOnStopFirstRunsLast(t *testing.T) {
	app := covBareApp()
	var order []string
	app.OnStop(func() error { order = append(order, "normal"); return nil })
	app.OnStopFirst(func() error { order = append(order, "first-registered-last-run"); return nil })
	must(t, app.Shutdown(context.Background()))
	wantTruef(t, slices.Equal(order, []string{"normal", "first-registered-last-run"}), "order=%v", order)
	app2, errNormal, errLate := covBareApp(), errors.New("ordinary hook failed"), errors.New("telemetry flush failed")
	app2.OnStop(func() error { return errNormal })
	app2.OnStopFirst(func() error { return errLate })
	err := app2.Shutdown(context.Background())
	wantErrIs(t, err, errNormal)
	wantErrIs(t, err, errLate)
}

func TestCovEnsureAuditTable(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		mustf(t, EnsureAuditTable(db, ""), "EnsureAuditTable default")
		wantErr(t, EnsureAuditTable(db, "bad-name; DROP TABLE x"), "expected invalid table-name error")
	})
}

func TestCovWriteAuditRowBadTable(t *testing.T) {
	wantErr(t, writeAuditRow(context.Background(), nil, "bad-name; DROP", "posts", auditOpCreate, "1", "", nil), "invalid table")
}

func TestCovWithAuditLogNoDB(t *testing.T) {
	mustPanic(t, func() { covBareApp().WithAuditLog(AuditConfig{}) })
}

func TestCovWithAuditLogBadTable(t *testing.T) {
	forEachBareApp(t, func(t *testing.T, _ *sql.DB, app *App) {
		mustPanic(t, func() { app.WithAuditLog(AuditConfig{Table: "bad-name; DROP"}) })
	})
}

func TestCovAuditDeleteMetaOnly(t *testing.T) {
	forEachBareApp(t, func(t *testing.T, db *sql.DB, app *App) {
		execSQL(t, db, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL)`)
		app.Entity("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}}}.WithTimestamps(false))
		app.WithAuditLog(AuditConfig{})
		ctx := crud.WithAuditRequest(context.Background(), &http.Request{Header: http.Header{}, RemoteAddr: "1.2.3.4:9000"})
		mustf(t, app.HookRegistry("posts").ExecuteHooks(ctx, hook.AfterDelete, "rec-123"), "AfterDelete")
		var diff sql.NullString
		mustf(t, db.QueryRow(`SELECT diff FROM audit_log WHERE op = 'delete' AND record_id = 'rec-123'`).Scan(&diff), "query")
		wantTruef(t, diff.Valid && diff.String != "", "expected meta-bearing delete diff, got %q", diff.String)
	})
}

func TestCovInTxNoDB(t *testing.T) {
	wantErr(t, covBareApp().InTx(context.Background(), func(context.Context, *sql.Tx) error { return nil }), "no-DB error")
}

func TestCovInTxBeginError(t *testing.T) {
	forEachBareApp(t, func(t *testing.T, db *sql.DB, app *App) {
		_ = db.Close()
		wantErr(t, app.InTx(context.Background(), func(context.Context, *sql.Tx) error { return nil }), "BeginTx error")
	})
}

func TestCovCrudHandlerErrors(t *testing.T) {
	wantErr(t, err2(covBareApp().CrudHandler("posts")), "no-DB error")
	forEachBareApp(t, func(t *testing.T, _ *sql.DB, app *App) {
		wantErr(t, err2(app.CrudHandler("missing")), "unknown-entity error")
		mustPanic(t, func() { app.MustCrudHandler("missing") })
	})
}

func TestCovEntityMCPWithoutCRUDPanics(t *testing.T) {
	forEachBareApp(t, func(t *testing.T, _ *sql.DB, app *App) {
		cfg := entity.EntityConfig{Fields: covTitleField, Exposure: &entity.ExposureConfig{MCP: true, CRUD: new(false)}}
		mustPanic(t, func() { app.Entity("posts", cfg) })
	})
}

func TestCovGroupEntityMCPWithoutCRUDPanics(t *testing.T) {
	forEachBareApp(t, func(t *testing.T, _ *sql.DB, app *App) {
		g, cfg := app.Group("/api"), entity.EntityConfig{Fields: covTitleField, Exposure: &entity.ExposureConfig{MCP: true, CRUD: new(false)}}
		mustPanic(t, func() { app.GroupEntity(g, "posts", cfg) })
	})
}

func TestCovEntityMCPRegisterError(t *testing.T) {
	forEachBareApp(t, func(t *testing.T, _ *sql.DB, app *App) {
		must(t, app.MCP.RegisterTool("posts_list", "x", map[string]any{"type": "object"}, noopMCPTool))
		mustPanic(t, func() { app.Entity("posts", covPostsMCPCfg()) })
	})
}

func TestCovGroupEntityMCPRegisterError(t *testing.T) {
	forEachBareApp(t, func(t *testing.T, _ *sql.DB, app *App) {
		must(t, app.MCP.RegisterTool("posts_list", "x", map[string]any{"type": "object"}, noopMCPTool))
		g := app.Group("/api")
		mustPanic(t, func() { app.GroupEntity(g, "posts", covPostsMCPCfg()) })
	})
}

func TestCovGroupEntityWithDB(t *testing.T) {
	forEachBareApp(t, func(t *testing.T, _ *sql.DB, app *App) {
		app.GroupEntity(app.Group("/api", routegroup.WithMCPNamespace("api")), "posts", covPostsMCPCfg())
		mustf(t, err2(app.Registry.Get("posts")), "entity not registered")
		wantFalse(t, len(app.MCP.ListTools()) == 0, "expected MCP CRUD tools")
	})
}

func TestCovTableAndView(t *testing.T) {
	forEachBareApp(t, func(t *testing.T, _ *sql.DB, app *App) {
		cols := []migrate.Column{{Name: "id", Type: schema.String, PrimaryKey: true}, {Name: "kind", Type: schema.String}}
		app.Table(migrate.Table{Name: "raw_events", Columns: cols})
		mustf(t, err2(app.Registry.Get("raw_events")), "table not registered")
		app.View(migrate.View{Name: "events_view", Select: "SELECT id, kind FROM raw_events", DependsOn: []string{"raw_events"}, Columns: cols})
		mustf(t, err2(app.Registry.Get("events_view")), "view entity not registered")
		app.View(migrate.View{Name: "noop_view", Select: "SELECT 1"})
		wantErr(t, err2(app.Registry.Get("noop_view")), "columnless view registered entity")
		app.Routine(migrate.Routine{Name: "noop_fn", Up: "SELECT 1"})
	})
}

func TestCovTableDuplicatePanics(t *testing.T) {
	app := covBareApp()
	tbl := migrate.Table{Name: "dup", Columns: []migrate.Column{{Name: "id", Type: schema.String, PrimaryKey: true}}}
	app.Table(tbl)
	mustPanic(t, func() { app.Table(tbl) })
}

func TestCovDBReadinessCheck(t *testing.T) {
	forEachBareApp(t, func(t *testing.T, _ *sql.DB, app *App) {
		c := dbReadinessCheck(app)
		wantEq(t, c.Name, "db")
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		mustf(t, c.Check(ctx), "db readiness ping failed")
		was := app.DB
		app.DB = openMemDB(t)
		mustf(t, was.Close(), "close the first handle")
		mustf(t, c.Check(ctx), "db readiness pinged the handle App.DB held when the check was made")
	})
}

func TestCovEntityEndpointEmptyMethod(t *testing.T) {
	mustPanicEntity(t, noCRUD(entity.Endpoint{Method: "  ", Path: "thing", Handler: covNoopHTTP}))
}

func TestCovEntityEndpointNilMCPHandler(t *testing.T) {
	mustPanicEntity(t, noCRUD(entity.Endpoint{Method: http.MethodGet, Path: "thing", MCP: true}))
}

func TestCovEntityEndpointDefaultNameDesc(t *testing.T) {
	app := covBareApp()
	app.Entity("posts", noCRUD(entity.Endpoint{Method: http.MethodPost, Path: "{id}/act", MCP: true, Handler: covNoopHTTP, MCPHandler: noopMCPTool}))
	wantFalse(t, len(app.MCP.ListTools()) == 0, "expected derived MCP tool")
}

func TestCovGroupEndpointsHappy(t *testing.T) {
	app := covBareApp()
	app.GroupEntity(app.Group("/api", routegroup.WithMCPNamespace("api")), "posts", noCRUD(entity.Endpoint{
		Method: http.MethodPost, Path: "./{id}/../publish", MCP: true, Public: true,
		Handler:    http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }),
		MCPHandler: func(context.Context, map[string]any) (any, error) { return "published", nil },
	}))
	result, err := app.MCP.CallTool(t.Context(), "api.posts_post_api_posts_-id-_publish", nil)
	must(t, err)
	wantAnyEq(t, result, "published")
	TestHarness(t, app).Request(http.MethodPost, "/api/posts/p1/publish", nil).Execute().AssertStatus(t, http.StatusOK).AssertBodyContains(t, "ok")
}

func TestGroupAbsoluteEndpointMatchesPublishedOpenAPI(t *testing.T) {
	app := covBareApp(WithPublicOpenAPI())
	group := app.Group("/v1", routegroup.WithMCPNamespace("v1"), routegroup.WithAccess(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Group-Access", "checked")
			next.ServeHTTP(w, r)
		})
	}))
	const path = "/health/posts"
	app.GroupEntity(group, "posts", noCRUD(entity.Endpoint{
		Method: http.MethodGet, Path: path, Public: true, MCP: true,
		Handler:    http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }),
		MCPHandler: func(context.Context, map[string]any) (any, error) { return "healthy", nil },
	}))
	paths, methods, _ := servedOpenAPI(t, app)
	wantFalsef(t, len(paths) != 1 || paths[0] != path || len(methods[path]) != 1 || methods[path][0] != http.MethodGet, "OpenAPI=%v", methods)
	TestHarness(t, app).Get(paths[0]).AssertStatus(t, http.StatusOK).AssertHeader(t, "X-Group-Access", "checked")
	TestHarness(t, app).Get(group.Prefix()+path).AssertStatus(t, http.StatusNotFound)
	result, err := app.MCP.CallTool(t.Context(), "v1.posts_get_health_posts", nil)
	must(t, err)
	wantAnyEq(t, result, "healthy")
}

func TestEndpointToolValidationMatchesRegistration(t *testing.T) {
	for _, tc := range []struct {
		name, tool, description string
		grouped                 bool
	}{
		{name: "plain", tool: "posts_post_posts_-id-_publish", description: "POST /rest/posts/{id}/publish"},
		{name: "group", grouped: true, tool: "v2.posts_post_api_posts_-id-_publish", description: "POST /api/posts/{id}/publish"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := covBareApp(WithAPIPrefix("/rest"))
			cfg := noCRUD(entity.Endpoint{Method: " post ", Path: ":id/publish", MCP: true, MCPHandler: noopMCPTool})
			ent := entity.Define("posts", cfg)
			mount := app.plainMount(ent)
			if tc.grouped {
				group := app.Group("/api", routegroup.WithMCPNamespace("v2"))
				ent.Version, mount = group.Prefix(), groupMount(group, ent)
				app.GroupEntity(group, "posts", cfg)
			} else {
				app.Entity("posts", cfg)
			}
			tools := app.MCP.ListTools()
			wantFalsef(t, len(tools) != 1 || tools[0].Name != tc.tool || tools[0].Description != tc.description, "tools=%v", tools)
			checkErrContains(t, app.validateEntityRegistration(ent, cfg.Endpoints, false, "", mount), fmt.Sprintf("MCP tool %q is already registered", tools[0].Name))
		})
	}
}

func TestCovGroupEndpointEmptyMethod(t *testing.T) {
	mustPanicGroupEntity(t, noCRUD(entity.Endpoint{Path: "x", Handler: covNoopHTTP}))
}

func TestCovGroupEndpointNilMCPHandler(t *testing.T) {
	mustPanicGroupEntity(t, noCRUD(entity.Endpoint{Method: http.MethodGet, Path: "x", MCP: true}))
}

func TestCovEntitySeedFSWithoutPathPanics(t *testing.T) {
	mustPanicEntity(t, entity.EntityConfig{SeedFS: fstest.MapFS{}})
}

type cov_fakeTB struct {
	testing.TB
	failed bool
}

func (*cov_fakeTB) Helper()                 {}
func (f *cov_fakeTB) Fatalf(string, ...any) { f.failed = true; runtime.Goexit() }

func cov_runFail(fn func(tb testing.TB)) bool {
	f := &cov_fakeTB{}
	done := make(chan struct{})
	go func() { defer close(done); fn(f) }()
	<-done
	return f.failed
}

func TestCovHarnessAssertionFailures(t *testing.T) {
	app := covBareApp()
	app.Router().Get("/x", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"a":1}`))
	}))
	app.Router().Get("/notjson", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`not json at all`)) }))
	ta := TestHarness(t, app)
	for _, fn := range []func(testing.TB){
		func(tb testing.TB) { ta.Get("/x").AssertStatus(tb, http.StatusTeapot) },
		func(tb testing.TB) { (&TestResponse{err: errStored}).AssertStatus(tb, 200) },
		func(tb testing.TB) { ta.Get("/x").AssertJSON(tb, map[string]any{"a": 999}) },
		func(tb testing.TB) { (&TestResponse{err: errStored}).AssertJSON(tb, nil) },
		func(tb testing.TB) { ta.Get("/x").AssertJSON(tb, make(chan int)) },
		func(tb testing.TB) { ta.Get("/notjson").AssertJSON(tb, map[string]any{}) },
		func(tb testing.TB) { ta.Get("/x").AssertHeader(tb, "X-Nope", "value") },
		func(tb testing.TB) { ta.Get("/x").AssertBodyContains(tb, "definitely-absent") },
	} {
		checkTrue(t, cov_runFail(fn), "assertion failure branch did not fire")
	}
}

func TestCovTestHarnessInitError(t *testing.T) {
	app := covBareApp()
	app.RegisterPlugin(&stubPlugin{name: "cov-fail-plugin", initFn: func(*App) error { return errStored }})
	checkTrue(t, cov_runFail(func(tb testing.TB) { TestHarness(tb, app) }), "TestHarness should fail on plugin Init error")
}

func TestCovWithBodyMarshalError(t *testing.T) {
	app := covBareApp()
	app.Router().Post("/echo", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	resp := TestHarness(t, app).Request(http.MethodPost, "/echo", nil).WithBody(make(chan int)).Execute()
	wantErr(t, resp.err, "WithBody marshal error swallowed")
	wantTrue(t, cov_runFail(func(tb testing.TB) { resp.AssertStatus(tb, http.StatusOK) }), "AssertStatus passed despite marshal error")
}

func TestCovDoRequestHeaders(t *testing.T) {
	app := covBareApp()
	app.Router().Get("/h", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(r.Header.Get("X-Cov"))) }))
	wantEq(t, TestHarness(t, app).doRequest(http.MethodGet, "/h", nil, map[string]string{"X-Cov": "seen"}).Body(), "seen")
}

func TestCovToolPlugins(t *testing.T) {
	app := NewApp(WithMCPIntrospection())
	app.RegisterPlugin(&stubPlugin{name: "cov-plugin"})
	mustInit(t, app)
	res, err := app.MCP.CallTool(context.Background(), "app_plugins", map[string]any{})
	mustf(t, err, "CallTool")
	wantTrue(t, slices.Contains(res.(map[string]any)["plugins"].([]string), "cov-plugin"), "cov-plugin missing")
}

func TestCovToolBatteries(t *testing.T) {
	app := NewApp(WithMCPIntrospection())
	app.RegisterBattery(&mockBattery{name: "cov-batt"})
	mustInit(t, app)
	res, err := app.MCP.CallTool(context.Background(), "app_batteries", map[string]any{})
	mustf(t, err, "CallTool")
	batts := res.(map[string]any)["batteries"].([]map[string]any)
	wantFalsef(t, len(batts) != 1 || batts[0]["name"] != "cov-batt", "batteries: %v", batts)
	wantAnyEq(t, batts[0]["initialized"], true)
}

func TestCovWithMCPServer(t *testing.T) {
	srv := mcp.NewServer()
	wantTrue(t, covBareApp(WithMCPServer(srv)).MCP == srv, "WithMCPServer did not install server")
}

func TestCovEntityDuplicatePanics(t *testing.T) {
	app := covBareApp()
	app.Entity("dup", noCRUD())
	mustPanic(t, func() { app.Entity("dup", noCRUD()) })
}

func TestCovGroupEntityDuplicatePanics(t *testing.T) {
	app := covBareApp()
	g := app.Group("/api")
	app.GroupEntity(g, "dupg", noCRUD())
	mustPanic(t, func() { app.GroupEntity(g, "dupg", noCRUD()) })
}

func TestCovViewDuplicatePanics(t *testing.T) {
	forEachBareApp(t, func(t *testing.T, _ *sql.DB, app *App) {
		app.Entity("things", entity.EntityConfig{Table: "things", Fields: []schema.Field{{Name: "id", Type: schema.String}}}.WithTimestamps(false))
		v := migrate.View{Name: "things", Select: "SELECT id FROM things", Columns: []migrate.Column{{Name: "id", Type: schema.String, PrimaryKey: true}}}
		mustPanic(t, func() { app.View(v) })
	})
}

func dupToolEndpointsConfig(tool string) entity.EntityConfig {
	return noCRUD(
		entity.Endpoint{Method: http.MethodPost, Path: "a", Name: tool, MCP: true, Handler: covNoopHTTP, MCPHandler: noopMCPTool},
		entity.Endpoint{Method: http.MethodPost, Path: "b", Name: tool, MCP: true, Handler: covNoopHTTP, MCPHandler: noopMCPTool},
	)
}

func TestCovEntityEndpointDuplicateToolPanics(t *testing.T) {
	mustPanicEntity(t, dupToolEndpointsConfig("dup_tool"))
}

func TestCovGroupEndpointDuplicateToolPanics(t *testing.T) {
	app := covBareApp()
	g, cfg := app.Group("/api", routegroup.WithMCPNamespace("ns")), dupToolEndpointsConfig("dup")
	mustPanic(t, func() { app.GroupEntity(g, "posts", cfg) })
}

func TestCovRegisterBatteryAfterInitPanics(t *testing.T) {
	app := covBareApp()
	mustInit(t, app)
	mustPanic(t, func() { app.RegisterBattery(&mockBattery{name: "late"}) })
}

func TestCovInitPluginsBatteryError(t *testing.T) {
	app := covBareApp()
	app.RegisterBattery(&mockBattery{name: "failer", initErr: errStored})
	wantErr(t, app.InitPlugins(), "InitPlugins should fail")
	wantFalse(t, app.initialized.Load(), "latch should roll back")
}

func TestCovIntrospectionRegisterError(t *testing.T) {
	app := NewApp(WithMCPIntrospection())
	must(t, app.MCP.RegisterTool("app_routes", "x", map[string]any{"type": "object"}, noopMCPTool))
	wantErr(t, app.InitPlugins(), "duplicate introspection tool")
}

func TestCovStartInitPluginsError(t *testing.T) {
	app := covBareApp()
	app.RegisterPlugin(&stubPlugin{name: "cov-fail-plugin", initFn: func(*App) error { return errStored }})
	wantErr(t, app.Start("127.0.0.1:0"), "Start should fail on plugin Init")
}

func TestCovStartListenError(t *testing.T) {
	wantErr(t, covBareApp().Start("256.256.256.256:99999"), "Start should fail on invalid address")
}

func TestCovToolBatteriesNilEntry(t *testing.T) {
	app := NewApp(WithMCPIntrospection())
	app.RegisterBattery(&mockBattery{name: "real"})
	mustInit(t, app)
	app.Batteries.sorted = append(app.Batteries.sorted, "ghost")
	app.Batteries.entries["ghost"] = nil
	wantAnyEq(t, app.batteriesSnapshot()["count"], 1)
}

func TestCovUnmarshalHookPayloadErrors(t *testing.T) {
	var dst struct {
		Field string `json:"field"`
	}
	wantErr(t, unmarshalHookPayload(map[string]any{"x": func() {}}, &dst), "map marshal")
	wantErr(t, unmarshalHookPayload(func() {}, &dst), "non-map marshal")
	wantErr(t, unmarshalHookPayload(123, &dst), "non-map decode")
}

func TestCovMarshalMergeUnmarshalError(t *testing.T) {
	wantErr(t, marshalMergeIntoMap(123, map[string]any{}), "non-object unmarshal")
}

func TestCovOnBeforeUpdateError(t *testing.T) {
	app := covBareApp()
	OnBeforeUpdate(app, "e", func(context.Context, *covTyped) error { return errStored })
	wantErr(t, app.HookRegistry("e").ExecuteHooks(context.Background(), hook.BeforeUpdate, map[string]any{"count": 1}), "callback error")
}

func covStartAndStop(t *testing.T, app *App) func() {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- app.Start("127.0.0.1:0") }()
	for deadline := time.Now().Add(5 * time.Second); !time.Now().After(deadline); time.Sleep(10 * time.Millisecond) {
		app.serverMu.Lock()
		srv := app.server
		app.serverMu.Unlock()
		if srv != nil {
			return func() { _ = shutdownWithin(app, 3*time.Second); <-done }
		}
		if err, early := tryRecv(done); early {
			t.Fatalf("Start returned early: %v", err)
		}
	}
	t.Fatal("timed out waiting for server")
	return nil
}

func TestCovFullStartWithDBAndDebug(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := NewApp(WithDB(db), WithConfig(AppConfig{Name: "cov-start", DebugEndpoints: true}))
		app.Entity("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}}}.WithTimestamps(false))
		var startHookRan bool
		app.OnStart(func(context.Context) error { startHookRan = true; return nil })
		defer covStartAndStop(t, app)()
		wantTrue(t, startHookRan, "OnStart did not run")
		wantNeq(t, TestHarness(t, app).Get("/openapi.json").Status(), http.StatusNotFound)
	})
}

func TestCovStartAbortsOnStartHookError(t *testing.T) {
	forEachBareApp(t, func(t *testing.T, _ *sql.DB, app *App) {
		app.OnStart(func(context.Context) error { return errStored })
		wantErr(t, app.Start("127.0.0.1:0"), "OnStart error")
	})
}

func TestCovStartAutoMigrateError(t *testing.T) {
	forEachBareApp(t, func(t *testing.T, db *sql.DB, app *App) {
		app.Entity("posts", entity.EntityConfig{Table: "posts", Fields: covTitleField}.WithTimestamps(false))
		_ = db.Close()
		wantErr(t, app.Start("127.0.0.1:0"), "AutoMigrate on closed DB")
	})
}

func TestCovStartRunSeedsError(t *testing.T) {
	forEachBareApp(t, func(t *testing.T, _ *sql.DB, app *App) {
		app.Entity("posts", entity.EntityConfig{Table: "posts", Fields: covTitleField, Seed: func(context.Context, *sql.DB) error { return errStored }}.WithTimestamps(false))
		wantErr(t, app.Start("127.0.0.1:0"), "Seed error")
	})
}

func TestCovStartBatteryStartError(t *testing.T) {
	app := covBareApp()
	app.RegisterBattery(&mockBattery{name: "bad-start", startErr: errStored})
	wantErr(t, app.Start("127.0.0.1:0"), "battery OnStart error")
}

func TestCovShutdownBatteryStopError(t *testing.T) {
	app := covBareApp()
	app.RegisterBattery(&mockBattery{name: "bad-stop", stopErr: errStored})
	mustInit(t, app)
	must(t, app.Batteries.StartAll(context.Background()))
	wantErr(t, app.Shutdown(context.Background()), "battery stop error")
}

func TestCovShutdownDrainerError(t *testing.T) {
	app := covBareApp()
	app.OnStop(func() error { return errStored })
	wantErr(t, app.Shutdown(context.Background()), "OnStop drainer error")
}

func TestCovEventsLazyCreate(t *testing.T) {
	a := &App{}
	wantFalse(t, a.Events() == nil || a.Events() == nil, "Events() nil")
}

func TestCovHookRegistryLazyCreate(t *testing.T) {
	a := &App{}
	hr := a.HookRegistry("x")
	wantFalse(t, hr == nil, "HookRegistry nil")
	hr.RegisterHook(hook.BeforeCreate, func(context.Context, any) error { return nil })
	wantTrue(t, a.HookRegistry("x") == hr, "HookRegistry returned different instance")
}

type covTyped struct {
	Count int `json:"count,omitempty"`
}

func TestCovTypedHooksUnmarshalError(t *testing.T) {
	app, called := covBareApp(), false
	cb := func(context.Context, *covTyped) error { called = true; return nil }
	OnBeforeCreate(app, "e", cb)
	OnAfterCreate(app, "e", cb)
	OnBeforeUpdate(app, "e", cb)
	OnAfterUpdate(app, "e", cb)
	hr, bad := app.HookRegistry("e"), map[string]any{"count": "not-an-int"}
	for _, ht := range []hook.HookType{hook.BeforeCreate, hook.AfterCreate, hook.BeforeUpdate, hook.AfterUpdate} {
		wantErrf(t, hr.ExecuteHooks(context.Background(), ht, bad), "unmarshal %v", ht)
	}
	wantFalse(t, called, "callback ran despite decode failure")
}

func TestCovTypedHooksNonMapPayloadSkipsMerge(t *testing.T) {
	app, ran := covBareApp(), 0
	OnBeforeCreate(app, "e2", func(_ context.Context, v *covTyped) error { ran++; v.Count = 5; return nil })
	OnBeforeUpdate(app, "e2", func(_ context.Context, v *covTyped) error { ran++; v.Count = 9; return nil })
	hr := app.HookRegistry("e2")
	must(t, hr.ExecuteHooks(context.Background(), hook.BeforeCreate, nil))
	must(t, hr.ExecuteHooks(context.Background(), hook.BeforeUpdate, nil))
	wantEq(t, ran, 2)
}

type covBadMarshal struct{ differ bool }

func (covBadMarshal) MarshalJSON() ([]byte, error) { return nil, errStored }

func TestCovMergeMarshalError(t *testing.T) {
	type s struct {
		Bad covBadMarshal `json:"bad"`
	}
	wantErr(t, mergeStructIntoMap(&s{}, &s{Bad: covBadMarshal{differ: true}}, map[string]any{}), "marshal error")
}

func TestCovDefaultRedactEmpty(t *testing.T) {
	wantEq(t, len(defaultRedact(map[string]any{})), 0)
	wantTrue(t, defaultRedact(nil) == nil, "nil passthrough")
}

func TestCovAuditMetaNil(t *testing.T) {
	wantTrue(t, auditMeta(context.Background()) == nil, "no request")
	wantTrue(t, auditMeta(crud.WithAuditRequest(context.Background(), &http.Request{})) == nil, "empty request")
	m := auditMeta(crud.WithAuditRequest(context.Background(), &http.Request{Header: http.Header{"User-Agent": {"cov-agent"}}}))
	wantFalse(t, m == nil, "expected meta")
	wantAnyEq(t, m["user_agent"], "cov-agent")
}

func TestCovClientIP(t *testing.T) {
	wantEq(t, clientIP(&http.Request{RemoteAddr: ""}), "")
	wantEq(t, clientIP(&http.Request{RemoteAddr: "10.0.0.1:5050"}), "10.0.0.1")
	wantEq(t, clientIP(&http.Request{RemoteAddr: "no-port"}), "no-port")
}

func TestCovStringifyPK(t *testing.T) {
	key := func(pk string, fields ...schema.Field) auditKey {
		e := entity.Define("t", entity.EntityConfig{Fields: fields})
		e.Config.PrimaryKey = []string{pk}
		return versionKey(e)
	}
	wantEq(t, stringifyPK(nil, key("id")), "")
	wantEq(t, stringifyPK(map[string]any{"id": 7}, key("id")), "7")
	wantEq(t, stringifyPK(map[string]any{"userCode": 7}, key("user_code")), "7")
	wantEq(t, stringifyPK(map[string]any{"user_code": 7}, key("user_code")), "7")
	renamed := key("user_code", schema.Field{Name: "user_code", Type: schema.String, WireName: "code"})
	wantEq(t, stringifyPK(map[string]any{"code": 7, "id": "row-1"}, renamed), "7")
	wantEq(t, stringifyPK(map[string]any{"ID": "abc"}, key("uid")), "abc")
	wantEq(t, stringifyPK(map[string]any{"name": "x"}, key("uid")), "")
}

func TestCovBuildCreateDiffFallback(t *testing.T) {
	bad, good := map[string]any{"fn": func() {}}, map[string]any{"ok": 1}
	wantNeq(t, string(buildAuditCreateDiff(bad, good, nil)), "")
	wantEq(t, string(buildAuditCreateDiff(bad, bad, nil)), `{"new":{"fn":"[redaction failed]"}}`)
	wantEq(t, string(buildAuditCreateDiff(bad, bad, map[string]any{"x": func() {}})), `{"new":{}}`)
}

func TestCovBuildUpdateDiffFallback(t *testing.T) {
	bad, goodOld := map[string]any{"fn": func() {}}, map[string]any{"old": 1}
	out := string(buildAuditUpdateDiff(bad, bad, goodOld, map[string]any{"n": 2}, nil))
	wantFalsef(t, out == "" || out == `{"new":{}}`, "got %s", out)
	wantEq(t, string(buildAuditUpdateDiff(bad, bad, bad, bad, nil)), `{"new":{"fn":"[redaction failed]"},"old":{"fn":"[redaction failed]"}}`)
	wantEq(t, string(buildAuditUpdateDiff(bad, bad, bad, bad, map[string]any{"x": func() {}})), `{"new":{}}`)
}

func TestCovBuildDeleteDiff(t *testing.T) {
	wantTrue(t, buildAuditDeleteDiff(nil, nil, nil) == nil, "nil with nothing captured")
	bad, good := map[string]any{"fn": func() {}}, map[string]any{"id": 1}
	out := string(buildAuditDeleteDiff(bad, good, nil))
	wantFalsef(t, out == "" || out == `{"old":{}}`, "got %s", out)
	wantEq(t, string(buildAuditDeleteDiff(bad, bad, map[string]any{"x": func() {}})), `{"old":{}}`)
}

func TestCovUnmarshalHookPayloadString(t *testing.T) {
	var s string
	must(t, unmarshalHookPayload("rec_123", &s))
	wantEq(t, s, "rec_123")
}

func TestCovMergeNonStructFallsBack(t *testing.T) {
	dest := map[string]any{}
	must(t, mergeStructIntoMap(map[string]any{"a": 1}, map[string]any{"a": 2, "b": 3}, dest))
	wantFalsef(t, dest["a"] == nil || dest["b"] == nil, "dest=%v", dest)
}

func TestCovMergeSkipsHiddenFields(t *testing.T) {
	type s struct {
		Visible string `json:"visible"`
		Skipped string `json:"-"`
		hidden  string //nolint:unused
	}
	dest := map[string]any{}
	must(t, mergeStructIntoMap(&s{Visible: "a", Skipped: "x", hidden: "h"}, &s{Visible: "b", Skipped: "y", hidden: "z"}, dest))
	wantAnyEq(t, dest["visible"], "b")
	wantNoMapKey(t, dest, "skipped")
}

func TestCovJSONTagName(t *testing.T) {
	type s struct {
		Plain   string
		Skipped string `json:"-"`
		Named   string `json:"named,omitempty"`
		Bad     string `json:"bad\"name"`
	}
	tp := reflect.TypeFor[s]()
	plain, skip := jsonTagName(tp.Field(0))
	wantFalsef(t, skip || plain != "", "plain: %q %v", plain, skip)
	_, skip = jsonTagName(tp.Field(1))
	wantTrue(t, skip, "json:\"-\" skip")
	name, _ := jsonTagName(tp.Field(2))
	wantEq(t, name, "named")
	bad, _ := jsonTagName(tp.Field(3))
	wantEq(t, bad, "")
}

func TestCovMarshalMergeIntoMap(t *testing.T) {
	dest := map[string]any{}
	type s struct {
		FirstName string `json:"firstName"`
	}
	must(t, marshalMergeIntoMap(&s{FirstName: "x"}, dest))
	wantAnyEq(t, dest["first_name"], "x")
}

func TestCovMarshalMergeError(t *testing.T) {
	wantErr(t, marshalMergeIntoMap(func() {}, map[string]any{}), "marshal error")
}

func TestCovTypedListGetWrongPayload(t *testing.T) {
	app := covBareApp()
	OnBeforeList(app, "x", func(context.Context, *hook.ListPayload) error { return nil })
	OnAfterList(app, "x", func(context.Context, *hook.ListPayload) error { return nil })
	OnBeforeGet(app, "x", func(context.Context, *hook.GetPayload) error { return nil })
	OnAfterGet(app, "x", func(context.Context, *hook.GetPayload) error { return nil })
	hr := app.HookRegistry("x")
	for _, ht := range []hook.HookType{hook.BeforeList, hook.AfterList, hook.BeforeGet, hook.AfterGet} {
		wantErrf(t, hr.ExecuteHooks(context.Background(), ht, "not-the-right-type"), "drift %v", ht)
	}
	wantErr(t, hr.ExecuteHooks(context.Background(), hook.BeforeList, (*hook.ListPayload)(nil)), "nil ListPayload")
}

func TestCovTranslatorAccessor(t *testing.T) {
	wantTrue(t, (*App)(nil).Translator() == nil, "nil app")
	wantTrue(t, covBareApp().Translator() == nil, "no i18n")
	tr := i18n.NewTranslator(i18n.NewMapCatalog(), "en")
	wantTrue(t, NewApp(WithI18n(tr)).Translator() == tr, "WithI18n")
}

func TestSweepAgentsA2APushRefusesPrivateHostByDefault(t *testing.T) {
	for _, allow := range []bool{false, true} {
		t.Run(fmt.Sprintf("allow=%v", allow), func(t *testing.T) {
			env := newA2ATestEnv(t, A2AConfig{Skills: []a2a.Skill{a2aEchoSkill()}, AllowPrivatePush: allow})
			code, body := env.a2aRequest(t, "tok-alice", `{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{"message":{"messageId":"m1","role":"ROLE_USER","metadata":{"skill":"echo"},"parts":[{"text":"hi"}]}}}`)
			wantEq(t, code, http.StatusOK)
			taskID, _ := a2aTask(t, body)["id"].(string)
			wantNeq(t, taskID, "")
			payload := fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":%q,"params":{"taskId":%q,"url":"https://127.0.0.1:9/cb"}}`, a2a.MethodCreateTaskPushNotificationConfig, taskID)
			code, body = env.a2aRequest(t, "tok-alice", payload)
			wantEq(t, code, http.StatusOK)
			resp := unmarshalJSON[struct {
				Error *struct {
					Code int `json:"code"`
				} `json:"error"`
			}](t, body)
			if !allow {
				wantFalsef(t, resp.Error == nil || resp.Error.Code != a2a.CodeInvalidParams, "SECURITY: [ssrf] %s", body)
				return
			}
			wantTruef(t, resp.Error == nil, "AllowPrivatePush refused: %s", body)
		})
	}
}

func sweepAgentsCardURL(t *testing.T, app *App, hdr, val string) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/.well-known/mcp/server-card.json", nil)
	req.Host, req.RemoteAddr = "app.example.com", "10.1.2.3:4444"
	if hdr != "" {
		req.Header.Set(hdr, val)
	}
	rec := httptest.NewRecorder()
	app.router.ServeHTTP(rec, req)
	wantStatus(t, rec, http.StatusOK)
	card := decodeJSON[struct {
		Remotes []struct{ URL string }
	}](t, rec)
	wantFalse(t, len(card.Remotes) == 0, "empty remotes")
	return card.Remotes[0].URL
}

func TestSweepAgentsWellKnownIgnoresForwardedHost(t *testing.T) {
	app, cleanup := startApp(t, NewApp(WithMCP(), WithConfig(AppConfig{TrustedProxies: []string{"10.0.0.0/8"}})))
	defer cleanup()
	checkEq(t, sweepAgentsCardURL(t, app, "X-Forwarded-Host", "evil.example"), "http://app.example.com/mcp")
}

func TestSweepAgentsForwardedProtoMustBeExactScheme(t *testing.T) {
	app, cleanup := startApp(t, NewApp(WithMCP(), WithConfig(AppConfig{TrustedProxies: []string{"10.0.0.0/8"}})))
	defer cleanup()
	for _, proto := range []string{"https,http", "https://evil.example/p", "http\u017f", "ftp"} {
		checkEq(t, sweepAgentsCardURL(t, app, "X-Forwarded-Proto", proto), "http://app.example.com/mcp")
	}
	checkEq(t, sweepAgentsCardURL(t, app, "X-Forwarded-Proto", "HTTPS"), "https://app.example.com/mcp")
}

func TestSweepAgentsWellKnownDocsVaryUnlessBaseURL(t *testing.T) {
	paths := []string{"/.well-known/mcp.json", "/.well-known/mcp/catalog.json", "/.well-known/mcp/server-card.json"}
	for _, base := range []string{"", "https://app.example.com"} {
		app, cleanup := startApp(t, NewApp(WithMCP(), WithConfig(AppConfig{BaseURL: base})))
		for _, path := range paths {
			rec := serveReq(t, app.router, http.MethodGet, path, nil)
			wantStatus(t, rec, http.StatusOK)
			have, want := varyTokens(rec.Header()), base == ""
			checkFalsef(t, have["host"] != want || have["x-forwarded-proto"] != want, "base %q %s: Vary %q", base, path, rec.Header().Values("Vary"))
		}
		cleanup()
	}
}

func TestSweepAgentsWellKnownEncodeFailureIs500(t *testing.T) {
	app, cleanup := startApp(t, NewApp(WithUCP(UCPConfig{Services: []map[string]any{{"bad": func() {}}}})))
	defer cleanup()
	checkStatus(t, serveReq(t, app.router, http.MethodGet, "/.well-known/ucp", nil), http.StatusInternalServerError)
}

func TestSweepAgentsGateConstructorsRefuseEmpty(t *testing.T) {
	mustPanic(t, func() { WithMCPControlGate(nil) })
	mustPanic(t, func() { MCPRequireRole() })
}

func TestSweepAgentsRoutinesSkipOtherDialect(t *testing.T) {
	db := openTestDB(t, DialectSQLite)
	app := NewApp(WithDB(db), WithMCPIntrospection())
	mustInit(t, app)
	app.Routine(migrate.Routine{Name: "every", Up: "DROP VIEW IF EXISTS every;\nCREATE VIEW every AS SELECT 1"})
	app.Routine(migrate.Routine{Name: "pg_only", Up: "CREATE OR REPLACE FUNCTION pg_only() RETURNS int AS $$ SELECT 1 $$ LANGUAGE sql", Dialect: migrate.DialectPostgres})
	mustf(t, migrate.AutoMigratePlanContext(context.Background(), db, migrate.Plan{Registry: app.Registry, Routines: app.migrationRoutines}), "migrate")
	res, err := app.MCP.CallTool(context.Background(), "app_routines", map[string]any{})
	must(t, err)
	got := map[string]map[string]any{}
	for _, r := range res.(map[string]any)["routines"].([]map[string]any) {
		got[r["name"].(string)] = r
	}
	checkAnyEq(t, got["pg_only"]["ledger_state"], "skipped_for_dialect")
	checkAnyEq(t, got["every"]["dialect"], "all")
}

func TestSweepAgentsA2ADisableEntitySkills(t *testing.T) {
	installA2AOwnerExtractor(t)
	for _, disable := range []bool{false, true} {
		app := NewApp(WithDB(sqliteDB(t)), WithA2A(A2AConfig{Skills: []a2a.Skill{a2aEchoSkill()}, DisableEntitySkills: disable}))
		app.Entity("notes", entity.EntityConfig{Table: "notes", Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}}, Exposure: &entity.ExposureConfig{CRUD: new(true), MCP: true}}.WithTimestamps(false))
		var ids []string
		for _, sk := range app.A2ASkills() {
			ids = append(ids, sk.ID)
		}
		want := "[echo entity.notes]"
		if disable {
			want = "[echo]"
		}
		checkEq(t, fmt.Sprint(ids), want)
	}
}

func TestSweepAgentsAgentAuthSkillDefaultsToOrigin(t *testing.T) {
	app, cleanup := startApp(t, NewApp(WithOAuthAuthorizationServer(OAuthAuthorizationServerConfig{Issuer: "https://ex.test"}), WithAuthMD(AuthMDConfig{Markdown: "# auth", AgentAuth: &AgentAuthBlock{}})))
	defer cleanup()
	req := httptest.NewRequest(http.MethodGet, "/.well-known/oauth-authorization-server", nil)
	req.Host = "ex.test"
	rec := httptest.NewRecorder()
	app.router.ServeHTTP(rec, req)
	doc := decodeJSON[struct {
		AgentAuth struct {
			Skill string `json:"skill"`
		} `json:"agent_auth"`
	}](t, rec)
	checkEq(t, doc.AgentAuth.Skill, "http://ex.test/auth.md")
}

func TestSweepAgentsControlToolsUnlistedForAnonymous(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "0")
	app := NewApp(WithMCPControl())
	mustInit(t, app)
	admin := handler.SetUser(context.Background(), debugRoleUser{roles: []string{"admin"}})
	wantTrue(t, hasTool(toolNames(t, app, admin), "app_module_disable"), "admin missing app_module_disable")
	for _, n := range toolNames(t, app, context.Background()) {
		checkFalsef(t, strings.HasPrefix(n, "app_module_"), "anonymous shows %q", n)
	}
}

func TestSweepAgentsExplicitEntityCollisionFails(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_ENV", "development")
	db := newStoreDB(t)
	defer db.Close()
	app := NewApp(WithDB(db), WithMCPIntrospection())
	app.Entity("contracts", entity.EntityConfig{Fields: covTitleField, Exposure: &entity.ExposureConfig{CRUD: new(true), MCP: true}})
	wantErrContains(t, app.InitPlugins(), "already registered")
}

func TestSweepApp1WithoutAutoMigrateSeededEntityFailsStart(t *testing.T) {
	app, seeded := covBareApp(WithDB(openTestDB(t, "sqlite3")), WithoutAutoMigrate()), false
	app.Entity("gadgets", entity.EntityConfig{
		Table: "gadgets", Fields: []schema.Field{{Name: "name", Type: schema.String}},
		Seed: func(ctx context.Context, db *sql.DB) error {
			seeded = true
			return err2(db.ExecContext(ctx, "INSERT INTO gadgets (name) VALUES ('a')"))
		},
	}.WithTimestamps(false))
	err := startAndStop(t, app)
	wantTrue(t, seeded, "WithoutAutoMigrate skipped seed")
	wantErrContains(t, err, "run seeds")
}

func TestSweepApp1DefaultBudgetChecksIdempotencyClaim(t *testing.T) {
	app := NewApp(WithIdempotency(middleware.IdempotencyConfig{Principal: idemPrincipal, Store: shortClaimStore{}}))
	wantErrContains(t, app.checkIdempotencyInFlightTTL(), "in-flight TTL (30s)")
}

func TestSweepApp1WriteTimeoutEqualToBudgetRefused(t *testing.T) {
	for _, cfg := range []AppConfig{
		{RequestTimeout: 2 * time.Second, HTTPServerTimeouts: HTTPServerTimeoutsConfig{WriteTimeout: new(2 * time.Second)}},
		{HTTPServerTimeouts: HTTPServerTimeoutsConfig{WriteTimeout: new(defaultRequestTimeout)}},
	} {
		checkErrContains(t, NewApp(WithConfig(cfg)).checkRequestWriteTimeouts(), "HTTPServerTimeouts.WriteTimeout")
	}
}

func TestSweepApp1RaisedWriteTimeoutOutlivesBudget(t *testing.T) {
	app := NewApp(WithConfig(AppConfig{RequestTimeout: 90 * time.Second}))
	_, stop := startOnRandomPort(t, app)
	defer stop()
	app.serverMu.Lock()
	w := app.server.WriteTimeout
	app.serverMu.Unlock()
	wantTruef(t, w > 90*time.Second, "WriteTimeout = %s, want > 90s", w)
}

func TestSweepApp1DefaultIdempotencyStorePassesItsOwnCheck(t *testing.T) {
	for _, cfg := range []AppConfig{{RequestTimeout: 90 * time.Second}, {}} {
		wantNoErr(t, NewApp(WithConfig(cfg), WithIdempotency(middleware.IdempotencyConfig{Principal: idemPrincipal})).checkIdempotencyInFlightTTL())
	}
}

func TestSweepApp1LLMIndexLinksGroupMount(t *testing.T) {
	app := NewApp(WithDB(openTestDB(t, "sqlite3")), WithPublicOpenAPI())
	app.GroupEntity(app.Group("/v1"), "widgets", entity.EntityConfig{Table: "widgets", Fields: covTitleField}.WithTimestamps(false))
	defer covStartAndStop(t, app)()
	wantContains(t, TestHarness(t, app).Get("/api/llm.md").Body(), "/v1/widgets/llm.md")
}

func TestSweepApp1SignalDrainDefaultsTo15s(t *testing.T) {
	wantEq(t, NewApp(WithReadinessDrain(0)).signalShutdownTimeout(), 15*time.Second)
}

func TestSweepApp1OutboxWithoutDBNamesWithDB(t *testing.T) {
	mustPanicContains(t, "WithOutbox requires WithDB", func() { NewApp(WithOutbox()) })
}

func TestSweepApp1InitPluginsRunsRegistrarsOnce(t *testing.T) {
	calls := 0
	app := NewApp(WithMCPTools(func(*mcp.Server) error { calls++; return nil }))
	mustInit(t, app)
	mustInit(t, app)
	wantEq(t, calls, 1)
}

type sweepApp2SessionKeysHost struct {
	current  []byte
	previous [][]byte
}

func (*sweepApp2SessionKeysHost) Mount(*router.Router) {}
func (h *sweepApp2SessionKeysHost) SetSessionKeys(cur []byte, prev ...[]byte) {
	h.current, h.previous = cur, prev
}

type sweepApp2SessionKeyHost struct{ key []byte }

func (*sweepApp2SessionKeyHost) Mount(*router.Router)     {}
func (h *sweepApp2SessionKeyHost) SetSessionKey(k []byte) { h.key = k }

func TestSweepApp2MountHandsPreviousSessionKeys(t *testing.T) {
	cur, prev := strings.Repeat("c", 32), strings.Repeat("p", 32)
	h := &sweepApp2SessionKeysHost{}
	NewApp(WithSecretRotation(cur, prev)).Mount(h)
	wantTrue(t, bytes.Equal(h.current, deriveKey([]byte(cur), uihostSessionPurpose)), "current session key")
	wantTrue(t, len(h.previous) == 1 && bytes.Equal(h.previous[0], deriveKey([]byte(prev), uihostSessionPurpose)), "previous session key")
	old := &sweepApp2SessionKeyHost{}
	NewApp(WithSecret(cur)).Mount(old)
	wantTrue(t, bytes.Equal(old.key, deriveKey([]byte(cur), uihostSessionPurpose)), "SetSessionKey key")
}

func TestSweepApp2MountSkipsSecretsForHostWithoutSessions(t *testing.T) {
	NewApp(WithFanout(fanout.NewInProcess())).Mount(&stubMount{})
}

func TestSweepApp2MountHandsPreviousEmbedKeys(t *testing.T) {
	oldSecret, newSecret := strings.Repeat("o", 32), strings.Repeat("n", 32)
	before, after := newTestEmbedHost(t), newTestEmbedHost(t)
	NewApp(WithSecret(oldSecret)).Mount(&embedMountable{host: before})
	nonce, err := before.MintNonce(context.Background(), "reports", "u-1", "https://acme.com", nil)
	must(t, err)
	res, err := before.Exchange(context.Background(), nonce, "https://acme.com")
	must(t, err)
	NewApp(WithSecretRotation(newSecret, oldSecret)).Mount(&embedMountable{host: after})
	mustf(t, err2(after.VerifyGrant(context.Background(), res.Grant)), "grant after rotation")
}

func TestSweepApp2MountablesReturnsCopy(t *testing.T) {
	app := NewApp()
	app.Mount(&stubMount{})
	app.Mountables()[0] = nil
	wantFalse(t, app.Mountables()[0] == nil, "returned slice aliased App.mountables")
}

func TestSweepApp2TrustedProxiesOnContextWithoutDefaults(t *testing.T) {
	app := covBareApp(WithConfig(AppConfig{TrustedProxies: []string{"10.0.0.0/8"}}))
	var trusted bool
	app.Router().Get("/p", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		trusted = clientip.TrustedFrom(r.Context()).ContainsAddr("10.1.2.3:5000")
	}))
	serveReq(t, app.Router(), http.MethodGet, "/p", nil)
	wantTrue(t, trusted, "trusted-proxy list missing")
}

func TestSweepApp2GroupEntityOperationsCarryGroupTag(t *testing.T) {
	app := covBareApp()
	app.GroupEntity(app.Group("/api/v1", routegroup.WithOpenAPITag("v1")), "posts", entity.EntityConfig{Table: "posts", Fields: covTitleField})
	doc := frameworkopenapi.EntityOpenAPI(app.Registry, "Test", "1.0.0", nil).Build()
	tags, _ := doc["paths"].(map[string]map[string]any)["/api/v1/posts"]["get"].(map[string]any)["tags"].([]string)
	wantTruef(t, slices.Equal(tags, []string{"v1"}), "tags = %v", tags)
}

func TestSweepApp2SeededLoggerIgnoresSlogDefault(t *testing.T) {
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })
	var global bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&global, nil)))
	NewApp().Logger().Info("sweep-app2-probe")
	wantNotContains(t, global.String(), "sweep-app2-probe")
}

func TestSweepApp2WebBotAuthVerifiesWithoutDefaults(t *testing.T) {
	app := covBareApp(WithWebBotAuth(WebBotAuthConfig{Keys: []map[string]any{{"kty": "OKP"}}, Verify: &WebBotAuthVerifyConfig{Require: true}}))
	app.Router().Get("/probe", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	wantStatus(t, serveReq(t, app.Router(), http.MethodGet, "/probe", nil), http.StatusForbidden)
}

func TestSweepApp2OutboxWithoutDBPanicsByName(t *testing.T) {
	mustPanicContains(t, "WithOutbox requires WithDB", func() { NewApp(WithOutbox()) })
}

func TestSweepApp2TimeoutAnswersInLocale(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("fr", "error.gateway_timeout", i18n.Message{Text: "délai dépassé"})
	a := NewApp(WithI18n(i18n.NewTranslator(cat, "en")), WithConfig(AppConfig{RequestTimeout: 10 * time.Millisecond}))
	a.Router().Get("/slow", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	rr := serveReq(t, a.Router(), http.MethodGet, "/slow", nil, withHeader("Accept-Language", "fr"))
	wantStatus(t, rr, http.StatusGatewayTimeout)
	wantEq(t, strings.TrimSpace(rr.Body.String()), "délai dépassé")
}

func TestSweepApp2OptionsSeeDotEnv(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	const k = "GOFASTR_SWEEP_APP2_DOTENV"
	t.Setenv(k, "")
	os.Unsetenv(k)
	must(t, os.WriteFile(filepath.Join(dir, ".env"), []byte(k+"=from-file\n"), 0o600))
	var seen string
	NewApp(func(*App) { seen = os.Getenv(k) })
	wantEq(t, seen, "from-file")
}

func TestSweepApp2HeldScopeKeyIsASet(t *testing.T) {
	key := func(held ...string) string {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		return heldScopeKey(r.WithContext(access.WithHeldScopes(r.Context(), held)))
	}
	wantEq(t, key("b", "a", "a"), key("a", "b"))
	wantNeq(t, key("ab"), key("a", "b"))
	wantEq(t, heldScopeKey(httptest.NewRequest(http.MethodPost, "/", nil)), "")
}

func sweepApp3PostsApp(t *testing.T, opts ...AppOption) *App {
	t.Helper()
	app := covBareApp(append([]AppOption{WithDB(openMemDB(t))}, opts...)...)
	app.Entity("posts", entity.EntityConfig{Exposure: &entity.ExposureConfig{Public: true}, Fields: covTitleField})
	mustAutoMigrate(t, app.DB, app)
	return app
}

func TestSweepApp3EntityWithoutOutboxEmitsOnBus(t *testing.T) {
	app, got := sweepApp3PostsApp(t), make(chan event.Event, 1)
	app.Events().On(event.EntityCreated, func(_ context.Context, e event.Event) error {
		select {
		case got <- e:
		default:
		}
		return nil
	})
	ch := app.MustCrudHandler("posts")
	wantTrue(t, ch.Outbox == nil, "handler Outbox should be nil")
	mustf(t, err2(ch.CreateOne(context.Background(), map[string]any{"title": "a"})), "CreateOne")
	awaitChan(t, got, 5*time.Second, "no EntityCreated event")
}

func TestSweepApp3CrudHandlerForEntityRefusesLookalike(t *testing.T) {
	app := sweepApp3PostsApp(t)
	wantErr(t, err2(app.CrudHandlerForEntity(entity.Define("posts", entity.EntityConfig{Fields: covTitleField}))), "lookalike accepted")
	ent, err := app.Registry.Get("posts")
	must(t, err)
	mustf(t, err2(app.CrudHandlerForEntity(ent)), "registered instance refused")
}

func TestSweepApp3CrudHandlerForEntityTakesAPIPrefix(t *testing.T) {
	app := sweepApp3PostsApp(t, WithAPIPrefix("/api"))
	ent, err := app.Registry.Get("posts")
	must(t, err)
	ch, err := app.CrudHandlerForEntity(ent)
	must(t, err)
	wantEq(t, ch.BasePath, "/api")
}

func TestSweepApp3MethodlessRouteBlocksEntity(t *testing.T) {
	for _, pattern := range []string{"/posts", "/posts/{slug}"} {
		app := atomicTestApp(t)
		app.Router().HandleFunc("", pattern, covNoopHTTP)
		wantErrContains(t, app.TryEntity("posts", EntityConfig{Fields: covTitleField}), "already registered")
		checkErr(t, err2(app.Registry.Get("posts")), "refused entity stayed in registry")
	}
}

func TestSweepApp3CatchAllRouteBesideEntityRegisters(t *testing.T) {
	app := atomicTestApp(t)
	app.Router().HandleFunc("GET", "/posts/{rest...}", covNoopHTTP)
	must(t, app.TryEntity("posts", EntityConfig{Fields: covTitleField}))
}

func TestSweepApp3LookupHookRegistryNeverCreates(t *testing.T) {
	app := covBareApp()
	wantTrue(t, app.lookupHookRegistry("ghosts") == nil, "expected nil")
	wantNoMapKey(t, app.hooks, "ghosts")
	made := app.HookRegistry("posts")
	checkEq(t, made.Label(), "posts")
	wantTrue(t, app.lookupHookRegistry("posts") == made, "lookup mismatch")
}

func TestSweepApp3EntityToolNameTakenIsAtomic(t *testing.T) {
	app := atomicTestApp(t)
	must(t, app.MCP.RegisterTool("posts_list", "taken", nil, noopMCPTool))
	wantErrContains(t, app.TryEntity("posts", EntityConfig{Fields: covTitleField, Exposure: &entity.ExposureConfig{MCP: true}}), "already registered on the server")
	checkErr(t, err2(app.Registry.Get("posts")), "refused entity stayed")
	checkFalse(t, app.MCP.HasTool("posts_get"), "refused entity left tool")
}

func TestSweepApp3DuplicateEndpointToolIsAtomic(t *testing.T) {
	app := atomicTestApp(t)
	err := app.TryEntity("posts", EntityConfig{
		Fields: covTitleField,
		Endpoints: []entity.Endpoint{
			{Method: "POST", Path: "{id}/a", Name: "posts_dup", MCP: true, Handler: covNoopHTTP, MCPHandler: noopMCPTool},
			{Method: "POST", Path: "{id}/b", Name: "posts_dup", MCP: true, Handler: covNoopHTTP, MCPHandler: noopMCPTool},
		},
	})
	wantErrContains(t, err, "already claimed by this entity")
	checkErr(t, err2(app.Registry.Get("posts")), "refused entity stayed")
	checkFalse(t, app.MCP.HasTool("posts_dup"), "refused entity left tool")
}

func TestSweepApp3EndpointToolNameIgnoresAPIPrefix(t *testing.T) {
	toolFor := func(opts ...AppOption) string {
		app := covBareApp(opts...)
		app.Entity("posts", EntityConfig{Fields: covTitleField, Endpoints: []entity.Endpoint{{Method: "POST", Path: "{id}/publish", MCP: true, Handler: covNoopHTTP, MCPHandler: noopMCPTool}}})
		tools := app.MCP.ListTools()
		wantEq(t, len(tools), 1)
		return tools[0].Name
	}
	wantEq(t, toolFor(), toolFor(WithAPIPrefix("/api")))
}

func TestSweepApp3MCPAppWithoutMountWarns(t *testing.T) {
	for _, mounted := range []bool{false, true} {
		var buf bytes.Buffer
		opts := []AppOption{
			WithLogger(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))),
			WithMCPApp(mcp.AppConfig{Name: "studio", Description: "studio", InputSchema: map[string]any{"type": "object"}, Handler: noopMCPTool, ResourceURI: "ui://demo/studio.html", HTML: "<h1>studio</h1>"}),
		}
		if mounted {
			opts = append(opts, WithMCP())
		}
		app := covBareApp(opts...)
		mustInit(t, app)
		must(t, err3(app.finalizeRoutes()))
		checkEq(t, strings.Contains(buf.String(), "WithMCPApp registered but /mcp is not mounted"), !mounted)
	}
}

func TestSweepApp3WorkerBannerAdvertisesOnlyHealth(t *testing.T) {
	app := sweepApp3PostsApp(t, WithRole(RoleWorker))
	var buf bytes.Buffer
	app.startupOutput = &buf
	app.printStartupBanner("127.0.0.1:8080", "tcp", "demo", true, true, "")
	out := buf.String()
	wantContains(t, out, "worker ready")
	wantContains(t, out, "/healthz")
	for _, leak := range []string{"/posts", "OpenAPI", "/mcp", "Listening"} {
		checkNotContains(t, out, leak)
	}
}

func TestSweepApp3DebugRefusesEmbedGrantUnderCustomAuthorize(t *testing.T) {
	app := NewApp(WithDebugAuthorize(func(context.Context) bool { return true }))
	app.registerDebugEndpoints()
	user := handler.SetUser(context.Background(), "u-1")
	wantEq(t, debugStatus(app, "/.debug/stats", user), http.StatusOK)
	wantEq(t, debugStatus(app, "/.debug/stats", fembed.WithGrant(user, fembed.Grant{})), http.StatusForbidden)
}

func TestSweepApp3BannerNamesMCPEndpoint(t *testing.T) {
	app := covBareApp(WithMCP())
	must(t, app.MCP.RegisterTool("ping", "ping", nil, noopMCPTool))
	var buf bytes.Buffer
	app.startupOutput = &buf
	app.printStartupBanner("127.0.0.1:8080", "tcp", "demo", false, false, "")
	wantContains(t, buf.String(), "http://127.0.0.1:8080/mcp  (1 tools")
}

func TestSweepApp3WorkersAreWorkerScoped(t *testing.T) {
	t.Setenv("GOFASTR_ROLE", "")
	for _, tc := range []struct {
		role Role
		want int
	}{{RoleServe, 0}, {RoleWorker, 2}} {
		app := covBareApp(WithRole(tc.role))
		hooks := len(app.startHooks)
		app.AddCron(cron.NewScheduler())
		app.AddQueue(&blockedCloseQueue{release: make(chan struct{})})
		checkEq(t, len(app.startHooks)-hooks, tc.want)
	}
}

func TestSweepApp3CronDrainHonorsShutdownDeadline(t *testing.T) {
	t.Setenv("GOFASTR_ROLE", "")
	app, block, started := covBareApp(), make(chan struct{}), make(chan struct{})
	defer close(block)
	s := cron.NewScheduler()
	must(t, s.Register(cron.CronJob{Name: "stuck", Spec: "* * * * *", Run: func(context.Context) error { close(started); <-block; return nil }}))
	app.AddCron(s)
	must(t, app.runStartHooks())
	s.RunOnce(context.Background(), time.Now().Truncate(time.Minute))
	<-started
	done := make(chan error, 1)
	go func() { done <- shutdownWithin(app, 100*time.Millisecond) }()
	checkErr(t, awaitChan(t, done, 10*time.Second, "Shutdown hung on stuck cron job"), "expected timeout error")
}

func TestSweepApp3ModuleCronSkipsWhileDisabled(t *testing.T) {
	t.Setenv("GOFASTR_ROLE", "")
	app, s := covBareApp(), cron.NewScheduler()
	var ran atomic.Int32
	must(t, s.Register(cron.CronJob{Name: "tick", Spec: "* * * * *", Run: func(context.Context) error { ran.Add(1); return nil }}))
	app.RegisterModule(&modStub{name: "m1", init: func(app *App) error { app.AddCron(s); return nil }})
	mustInit(t, app)
	now := time.Now().Truncate(time.Minute)
	must(t, app.Modules().Disable(context.Background(), "m1"))
	s.RunOnce(context.Background(), now)
	s.Stop()
	wantEq(t, ran.Load(), int32(0))
	must(t, app.Modules().Enable(context.Background(), "m1"))
	s.RunOnce(context.Background(), now)
	s.Stop()
	wantEq(t, ran.Load(), int32(1))
}

func TestSweepApp3DebugEndpointsOnlyWhenEnabled(t *testing.T) {
	admin := handler.SetUser(context.Background(), debugRoleUser{roles: []string{"admin"}})
	for _, tc := range []struct {
		enabled bool
		want    int
	}{{false, http.StatusNotFound}, {true, http.StatusOK}} {
		app := covBareApp()
		app.Config.DebugEndpoints = tc.enabled
		mustInit(t, app)
		must(t, err3(app.finalizeRoutes()))
		checkStatus(t, serveReq(t, app.router, http.MethodGet, "/.debug/stats", nil, withReqCtx(admin)), tc.want)
	}
}

func TestSweepApp3A2ARunsEndBeforeStopHooks(t *testing.T) {
	started, returned := make(chan struct{}), make(chan struct{})
	hold := a2a.Skill{
		ID: "hold", Name: "Hold", Description: "Runs until cancelled.",
		Handler: func(ctx context.Context, _ a2a.TaskContext) error {
			close(started)
			<-ctx.Done()
			time.Sleep(50 * time.Millisecond)
			close(returned)
			return ctx.Err()
		},
	}
	e := newA2ATestEnv(t, A2AConfig{Skills: []a2a.Skill{hold}, DisableEntitySkills: true})
	var endedFirst atomic.Bool
	e.app.OnStop(func() error { endedFirst.Store(isClosed(returned)); return nil })
	status, _ := e.a2aRequest(t, "tok-alice", `{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{"message":{"messageId":"m1","role":"ROLE_USER","parts":[{"text":"go"}],"metadata":{"skill":"hold"}},"configuration":{"returnImmediately":true}}}`)
	wantEq(t, status, http.StatusOK)
	<-started
	_ = shutdownWithin(e.app, 5*time.Second)
	wantTrue(t, endedFirst.Load(), "OnStop ran while A2A run was active")
}

func TestSweepApp3SeedsRunWithoutAutoMigrate(t *testing.T) {
	db := openTestDB(t, "sqlite3")
	app := covBareApp(WithDB(db), WithoutAutoMigrate())
	var seeded atomic.Bool
	app.Entity("gadgets", entity.EntityConfig{Table: "gadgets", Fields: []schema.Field{{Name: "name", Type: schema.String}}, Seed: func(context.Context, *sql.DB) error { seeded.Store(true); return nil }}.WithTimestamps(false))
	mustAutoMigrate(t, db, app)
	mustf(t, startAndStop(t, app), "start")
	wantTrue(t, seeded.Load(), "WithoutAutoMigrate skipped seed")
}

func TestSweepApp3ServeClosesListenerWhenRefused(t *testing.T) {
	stopped, ln := quietServeApp(), newPipeListener()
	must(t, stopped.Shutdown(context.Background()))
	must(t, stopped.Serve(ln))
	checkTrue(t, ln.isClosed(), "Serve after Shutdown left listener open")
	app, ready, done := quietServeApp(), make(chan struct{}), make(chan error, 1)
	app.OnReady(func(string) { close(ready) })
	go func() { done <- app.Serve(newPipeListener()) }()
	<-ready
	second := newPipeListener()
	checkErrIs(t, app.Serve(second), ErrAlreadyStarted)
	checkTrue(t, second.isClosed(), "refused second Serve left listener open")
	must(t, app.Shutdown(context.Background()))
	<-done
}

func sweepAuditCreateID(t *testing.T, ta *TestApp, title string) string {
	t.Helper()
	create := ta.Post("/posts", map[string]any{"title": title})
	create.AssertStatus(t, http.StatusCreated)
	var created map[string]any
	must(t, json.Unmarshal([]byte(create.Body()), singleMap(&created)))
	return created["id"].(string)
}

func TestSweepAuditRowRollsBackWithTheWrite(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := auditApp(t, db, "alice")
		app.HookRegistry("posts").RegisterHook(hook.AfterCreate, func(context.Context, any) error { return errors.New("refused after audit") })
		TestHarness(t, app).Post("/posts", map[string]any{"title": "hello"}).AssertStatus(t, http.StatusInternalServerError)
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM posts"), 0)
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM audit_log"), 0)
	})
}

func TestSweepAuditAppendJoinsContextTransaction(t *testing.T) {
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "audit.db"))
	must(t, err)
	t.Cleanup(func() { db.Close() })
	must(t, EnsureAuditTable(db, ""))
	ctx := context.Background()
	for _, tc := range []struct {
		commit bool
		want   int
	}{{false, 0}, {true, 1}} {
		tx, err := db.BeginTx(ctx, nil)
		must(t, err)
		if err := AppendAuditEvent(fdb.WithTx(ctx, tx), db, "", "auth", "login", "u1", "u1", nil); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if tc.commit {
			must(t, tx.Commit())
		} else {
			must(t, tx.Rollback())
		}
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM audit_log"), tc.want)
	}
}

func TestSweepAuditHookRefusesDriftedPayload(t *testing.T) {
	db := openTestDB(t, DialectSQLite)
	hr := auditApp(t, db, "alice").HookRegistry("posts")
	for _, c := range []struct {
		hook hook.HookType
		data any
	}{{hook.AfterCreate, "not a row"}, {hook.AfterUpdate, 42}, {hook.AfterDelete, map[string]any{"id": "1"}}} {
		checkErrf(t, hr.ExecuteHooks(context.Background(), c.hook, c.data), "%v %T", c.hook, c.data)
	}
	wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM audit_log"), 0)
}

func TestSweepAuditRedactPanicMasksValues(t *testing.T) {
	db := openTestDB(t, DialectSQLite)
	TestHarness(t, auditAppWithRedact(t, db, func(string, map[string]any) map[string]any { panic("boom") })).Post("/posts", map[string]any{"title": "hello"}).AssertStatus(t, http.StatusCreated)
	rows := readAuditRows(t, db)
	wantEq(t, len(rows), 1)
	diff := rows[0]["diff"].(string)
	wantNotContains(t, diff, "hello")
	wantContains(t, diff, `"title":"[redaction failed]"`)
}

func TestSweepAuditUnmarshalableRedactMasksValues(t *testing.T) {
	db := openTestDB(t, DialectSQLite)
	ta := TestHarness(t, auditAppWithRedact(t, db, func(_ string, row map[string]any) map[string]any { row["poison"] = func() {}; return row }))
	ta.Put("/posts/"+sweepAuditCreateID(t, ta, "before"), map[string]any{"title": "after"}).AssertStatus(t, http.StatusOK)
	rows := readAuditRows(t, db)
	wantEq(t, len(rows), 2)
	for _, row := range rows {
		images := unmarshalJSON[map[string]map[string]any](t, []byte(row["diff"].(string)))
		checkAnyEq(t, images["new"]["title"], "[redaction failed]")
		if row["op"] == "update" {
			checkAnyEq(t, images["old"]["title"], "[redaction failed]")
		}
	}
}

func TestSweepAuditDeleteRedactPanicKeepsRecordID(t *testing.T) {
	db := openTestDB(t, DialectSQLite)
	ta := TestHarness(t, auditAppWithRedact(t, db, func(_ string, row map[string]any) map[string]any {
		if len(row) == 1 {
			panic("boom")
		}
		return row
	}))
	id := sweepAuditCreateID(t, ta, "x")
	ta.Delete("/posts/"+id).AssertStatus(t, http.StatusNoContent)
	rows := readAuditRows(t, db)
	wantEq(t, len(rows), 2)
	wantAnyEq(t, rows[1]["op"], "delete")
	wantAnyEq(t, rows[1]["record_id"], id)
}

func TestSweepAuditUpdateDiffOmitsMissingOld(t *testing.T) {
	wantNoMapKey(t, unmarshalJSON[map[string]any](t, buildAuditUpdateDiff(nil, map[string]any{"a": 1}, nil, nil, nil)), "old")
	wantTrue(t, buildAuditDeleteDiff(nil, nil, nil) == nil, "delete diff should be nil")
}

func TestSweepAuditClientIPDropsPort(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "203.0.113.7:51234"
	wantEq(t, clientIP(r), "203.0.113.7")
}

func TestSweepModulesBatteryInitFollowsDependencies(t *testing.T) {
	bm := NewBatteryManager()
	var order []string
	add := func(name string, deps ...string) {
		must(t, bm.Register(&depsBattery{name: name, onInit: func() { order = append(order, name) }}, deps...))
	}
	add("alpha", "mid")
	add("mid", "zeta")
	add("zeta")
	add("omega")
	add("beta")
	must(t, bm.InitAll(&App{}))
	wantTruef(t, slices.Equal(order, []string{"beta", "omega", "zeta", "mid", "alpha"}), "order=%v", order)
}

type stopPanicBattery struct{ mockBattery }

func (s *stopPanicBattery) OnStop(context.Context) error { s.stopped = true; panic("stop kaboom") }

func TestSweepModulesStopAllStopsEveryBattery(t *testing.T) {
	bm := NewBatteryManager()
	base, mid, top := &mockBattery{name: "base", stopErr: errors.New("base stop failed")}, &stopPanicBattery{mockBattery{name: "mid"}}, &mockBattery{name: "top", stopErr: errors.New("top stop failed")}
	must(t, bm.Register(base))
	must(t, bm.Register(mid, "base"))
	must(t, bm.Register(top, "mid"))
	must(t, bm.InitAll(&App{}))
	err := bm.StopAll(context.Background())
	wantTruef(t, base.stopped && mid.stopped && top.stopped, "stopped base=%v mid=%v top=%v", base.stopped, mid.stopped, top.stopped)
	for _, want := range []string{`battery "top" stop failed`, `battery "mid" stop panicked`, `battery "base" stop failed`} {
		checkErrContains(t, err, want)
	}
}

func TestSweepModulesPluginDuplicateNameRefused(t *testing.T) {
	pm := NewPluginManager()
	must(t, pm.Register(&countingPlugin{name: "p"}))
	wantErrContains(t, pm.Register(&countingPlugin{name: "p"}), `plugin "p" already registered`)
	wantTruef(t, slices.Equal(pm.Names(), []string{"p"}), "Names = %v", pm.Names())
}

func TestSweepModulesProcessModuleWithoutTogglerIsClosed(t *testing.T) {
	mm := NewModuleManager(nil, nil)
	mm.register("proc", ModuleManifest{})
	mm.markProcess("proc")
	must(t, mm.loadFromStore(context.Background()))
	wantFalse(t, mm.Enabled("proc"), "process module without toggler enabled")
	l := mm.List()
	wantFalsef(t, len(l) != 1 || l[0].Enabled, "List = %+v", l)
	wantErrContains(t, mm.Enable(context.Background(), "proc"), "no supervisor")
}

func TestSweepModulesRefusedToggleWritesNoAudit(t *testing.T) {
	ctx, mm := context.Background(), NewModuleManager(nil, nil)
	mm.register("base", ModuleManifest{})
	mm.register("top", ModuleManifest{DependsOn: []string{"base"}})
	must(t, mm.loadFromStore(ctx))
	var audited []string
	mm.auditToggle = func(_ context.Context, name string, on bool) {
		audited = append(audited, fmt.Sprintf("%s=%v", name, on))
	}
	wantErr(t, mm.Disable(ctx, "base"), "disabling dependency")
	wantErr(t, mm.Enable(ctx, "missing"), "enabling missing")
	wantEq(t, len(audited), 0)
	must(t, mm.Disable(ctx, "top"))
	wantTruef(t, slices.Equal(audited, []string{"top=false"}), "audited = %v", audited)
}

func sweepRegister(reg *Registry, name, version string, cfg entity.EntityConfig) error {
	ent := entity.Define(name, cfg.WithTimestamps(false))
	ent.Version = version
	return reg.Register(ent)
}

func TestSweepModulesSeedInTwoVersionsRefused(t *testing.T) {
	reg := NewRegistry()
	cfg := entity.EntityConfig{Table: "posts", Fields: covTitleField, Seed: func(context.Context, *sql.DB) error { return nil }}
	must(t, sweepRegister(reg, "posts", "/v1", cfg))
	plain := cfg
	plain.Seed = nil
	must(t, sweepRegister(reg, "posts", "/v2", plain))
	wantErrContains(t, sweepRegister(reg, "posts", "/v3", cfg), "declares a Seed in multiple versions")
}

func TestSweepModulesUnmanagedSkipsColumnCheck(t *testing.T) {
	reg := NewRegistry()
	must(t, sweepRegister(reg, "posts", "", entity.EntityConfig{Table: "posts", Fields: covTitleField}))
	must(t, sweepRegister(reg, "post_view", "", entity.EntityConfig{Table: "posts", Unmanaged: true, Fields: []schema.Field{{Name: "title", Type: schema.Int}}}))
	wantErrContains(t, sweepRegister(reg, "post_copy", "", entity.EntityConfig{Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.Int}}}), "incompatible schema")
}

func TestSweepModulesVersionsAgreeOnPrimaryKey(t *testing.T) {
	fields := []schema.Field{{Name: "store", Type: schema.String, Required: true}, {Name: "no", Type: schema.String, Required: true}}
	reg := NewRegistry()
	must(t, sweepRegister(reg, "orders", "/v1", entity.EntityConfig{Table: "orders", PrimaryKey: []string{"store", "no"}, Fields: fields}))
	wantErrContains(t, sweepRegister(reg, "orders", "/v2", entity.EntityConfig{Table: "orders", PrimaryKey: []string{"no", "store"}, Fields: fields}), "must declare the same primary key")
	must(t, sweepRegister(reg, "orders", "/v3", entity.EntityConfig{Table: "orders", PrimaryKey: []string{"store", "no"}, Fields: fields}))
}

func TestSweepModulesColumnNamesFoldCase(t *testing.T) {
	reg := NewRegistry()
	must(t, sweepRegister(reg, "posts", "/v1", entity.EntityConfig{Table: "posts", Fields: covTitleField}))
	wantErrContains(t, sweepRegister(reg, "posts", "/v2", entity.EntityConfig{Table: "posts", Fields: []schema.Field{{Name: "Title", Type: schema.Int}}}), "incompatible schema")
}

func TestSweepModulesValidateExposureRefusesMCPWithoutCRUD(t *testing.T) {
	for _, c := range []struct {
		x    *entity.ExposureConfig
		fail bool
	}{
		{nil, false},
		{&entity.ExposureConfig{MCP: true}, false},
		{&entity.ExposureConfig{MCP: true, CRUD: new(true)}, false},
		{&entity.ExposureConfig{CRUD: new(false)}, false},
		{&entity.ExposureConfig{MCP: true, CRUD: new(false)}, true},
		{&entity.ExposureConfig{CRUD: new(false), Reader: true}, false},
		{&entity.ExposureConfig{Reader: true}, true},
		{&entity.ExposureConfig{CRUD: new(true), Reader: true}, true},
	} {
		err := ValidateExposure("gadgets", EntityConfig{Exposure: c.x})
		checkEq(t, err != nil, c.fail)
		if c.fail {
			checkErrContains(t, err, `entity "gadgets"`)
		}
	}
}

func TestSweepModulesValidateDisplayReportsDefinePanic(t *testing.T) {
	wantErrContains(t, ValidateDisplay("invoices", EntityConfig{Fields: displayCheckFields(), SearchFields: []string{"nope"}, Display: &entity.DisplayConfig{}}), `SearchFields entry "nope"`)
}

func TestSweepModulesAuditTrailCapsLimit(t *testing.T) {
	db := memDB(t)
	app := entityUIAuditApp(t, db, "notes", false)
	t0 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	for i := range 205 {
		putAuditRow(t, db, fmt.Sprintf("aud_%d", i), "notes", "update", "x", t0.Add(time.Duration(i)*time.Second))
	}
	got, err := entityUIHost{a: app}.Audit().Trail(context.Background(), "notes", "x", 1000)
	must(t, err)
	wantEq(t, len(got), 200)
}

func TestSweepModulesStartSkipsFreshUnenqueuedJob(t *testing.T) {
	db, ctx := memDB(t), context.Background()
	s, err := newSQLBulkStore(ctx, db)
	must(t, err)
	must(t, err2(s.Create(ctx, bulkStoreJob("fresh", "k1", 1), []string{"a"})))
	app, runner := entityUIAuditApp(t, db, "notes", false), &recordingJobs{}
	app.EntityUI(entityui.Extensions{Jobs: runner})
	must(t, app.runStartHooks())
	wantEq(t, len(runner.got), 0)
}

func TestSweepModulesTypedHookIntegersStayInt64(t *testing.T) {
	type rec struct {
		Meta map[string]any `json:"meta"`
	}
	dest := map[string]any{}
	must(t, mergeStructIntoMap(&rec{}, &rec{Meta: map[string]any{"n": 3}}, dest))
	wantAnyEq(t, dest["meta"].(map[string]any)["n"], int64(3))
	dest = map[string]any{}
	must(t, mergeStructIntoMap(&rec{}, &rec{Meta: map[string]any{"n": uint64(18446744073709551615)}}, dest))
	wantAnyEq(t, dest["meta"].(map[string]any)["n"], json.Number("18446744073709551615"))
}

func TestSweepModulesHookAliasKeepsOwnKeys(t *testing.T) {
	got := hookDecodeKeys(map[string]any{"is_admin": true, "isAdmin": false})
	wantAnyEq(t, got["is_admin"], true)
	wantAnyEq(t, got["isAdmin"], false)
}

type panickingRegistry struct{}

func (panickingRegistry) All() map[string]*entity.Entity     { return nil }
func (panickingRegistry) AllSorted() []*entity.Entity        { return nil }
func (panickingRegistry) Get(string) (*entity.Entity, error) { panic("registry exploded") }

func fakeEmptyListHandler(fn func(*http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if fn != nil {
			fn(r)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[],"total":0}`))
	}
}

func wantWireDenialContains(t *testing.T, err error, sub string) {
	t.Helper()
	wantDenied(t, err)
	we := moduleproto.AsError(err)
	wantFalsef(t, we == nil || !strings.Contains(we.Message, sub), "denial = %v, want %q", err, sub)
}

func TestSweepPMHostRegistryPanicDenies(t *testing.T) {
	var hit atomic.Bool
	b := NewBroker(fakeSuccessRouter(&hit), panickingRegistry{}, nil, "")
	_, err := callReverse(t, b.entityQueryHandler(ModuleGrantView{Name: "m", Grants: []access.Permission{"notes:read"}}), moduleproto.EntityQueryParams{Entity: "notes"})
	wantDenied(t, err)
	wantNotHit(t, &hit)
}

func TestSweepPMHostUnconfiguredSurfacesDeny(t *testing.T) {
	b, view := NewBroker(nil, nil, nil, ""), ModuleGrantView{Name: "m", Grants: []access.Permission{"search:query", "orders:emit"}}
	wantWireDenialContains(t, err2(callReverse(t, b.searchHandler(view), moduleproto.SearchQueryParams{Query: "x"})), "no search surface")
	wantWireDenialContains(t, err2(callReverse(t, b.eventHandler(view), moduleproto.EventEmitParams{Topic: "orders"})), "no event bus")
	must(t, err2(callReverse(t, NewBroker(nil, nil, event.NewEventBus(), "").eventHandler(view), moduleproto.EventEmitParams{Topic: "orders"})))
}

func TestSweepPMHostToolDelegationCarriesNoAuthority(t *testing.T) {
	var sawCookie, sawAuth string
	var sawRoles []string
	var hit atomic.Bool
	rtr := fakeEmptyListHandler(func(r *http.Request) {
		hit.Store(true)
		sawCookie, sawAuth, sawRoles = r.Header.Get("Cookie"), r.Header.Get("Authorization"), access.GetRoles(r.Context())
	})
	b := NewBroker(rtr, brokerRegistry(brokerEntity("notes", "notes", nil)), nil, "")
	orig := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	orig.Header.Set("Cookie", "sid=alice")
	orig.Header.Set("Authorization", "Bearer agent-token")
	ctx := access.WithPolicy(access.WithRoles(mcp.WithRequest(context.Background(), orig), []string{"super"}), access.NewRolePolicy())
	handle, release := b.MintDelegation(requestFromToolCtx(withDelegationModule(ctx, "m")), 1)
	defer release()
	wantNeq(t, handle, "")
	b.mu.Lock()
	creds := b.handles[handle].credentials
	b.mu.Unlock()
	wantEq(t, len(creds), 0)
	h := b.entityQueryHandler(ModuleGrantView{Name: "m", Grants: []access.Permission{"notes:read"}})
	wantOK(t, err2(callReverse(t, h, moduleproto.EntityQueryParams{Entity: "notes", Caller: moduleproto.CallerRef{Delegation: handle}})))
	wantTrue(t, hit.Load(), "reverse call never reached router")
	wantEq(t, sawCookie, "")
	wantEq(t, sawAuth, "")
	wantFalse(t, slices.Contains(sawRoles, "super"), "carried agent roles")
}

func TestSweepPMHostProxyNeverForwardsCredentials(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/items", nil)
	for k, v := range map[string]string{
		"Accept": "application/json", "Cookie": "sid=alice", "Authorization": "Bearer secret",
		"X-API-Key": "key", fembed.GrantHeader: "grant", "X-Forwarded-For": "10.0.0.1", "Proxy-Authorization": "Basic x",
	} {
		r.Header.Set(k, v)
	}
	params, err := buildHTTPRequestParams(r, "demo", "list", "req-1", "", time.Second)
	must(t, err)
	wantEq(t, params.Headers["Accept"], "application/json")
	for k := range params.Headers {
		checkMapKey(t, moduleProxyAllowedHeaders, k)
	}
	for _, k := range []string{"Cookie", "Authorization", "X-Api-Key", "X-API-Key", fembed.GrantHeader, "X-Forwarded-For", "Proxy-Authorization"} {
		checkNoMapKey(t, params.Headers, k)
	}
}

func TestSweepPMHostProbeChildEnvOmitsHostEnv(t *testing.T) {
	t.Setenv("GOFASTR_SWEEP_HOST_SECRET", "do-not-leak")
	env := buildProbeChildEnv(probeSetup{ProbeIDEnv: "2", HostUID: "0", HostPID: "1", Env: []string{"GOFASTR_PROBE_CANARY_NAME=X"}})
	joined := strings.Join(env, "\n")
	wantNotContains(t, joined, "GOFASTR_SWEEP_HOST_SECRET")
	wantNotContains(t, joined, "do-not-leak")
	for _, want := range []string{probeEnvName + "=2", "GOFASTR_PROBE_CANARY_NAME=X"} {
		checkTruef(t, slices.Contains(env, want), "lacks %q", want)
	}
	allow := DefaultChildEnvAllowlist()
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		checkTruef(t, strings.HasPrefix(name, "GOFASTR_PROBE_") || name == probeEnvName || slices.Contains(allow, name), "unexpected env %q", name)
	}
}

func TestSweepPMHostNonGrantableViewDenies(t *testing.T) {
	view := ModuleGrantView{Name: "m", Grants: []access.Permission{"notes:read", "search:query", "orders:emit", "*:read"}}
	var hit atomic.Bool
	b := NewBroker(fakeSuccessRouter(&hit), brokerRegistry(brokerEntity("notes", "notes", nil)), event.NewEventBus(), "", WithBrokerSearchEndpoint(fakeEmptyListHandler(func(*http.Request) { hit.Store(true) })))
	t.Run("entity", func(t *testing.T) {
		wantWireDenialContains(t, err2(callReverse(t, b.entityQueryHandler(view), moduleproto.EntityQueryParams{Entity: "notes"})), "non-grantable")
	})
	t.Run("search", func(t *testing.T) {
		wantWireDenialContains(t, err2(callReverse(t, b.searchHandler(view), moduleproto.SearchQueryParams{Query: "x"})), "non-grantable")
	})
	t.Run("event", func(t *testing.T) {
		wantWireDenialContains(t, err2(callReverse(t, b.eventHandler(view), moduleproto.EventEmitParams{Topic: "orders"})), "non-grantable")
	})
	wantNotHit(t, &hit)
}

func TestSweepPMHostQueryFilterSanitizedOnDispatch(t *testing.T) {
	var rawQuery string
	b := NewBroker(fakeEmptyListHandler(func(r *http.Request) { rawQuery = r.URL.RawQuery }), brokerRegistry(brokerEntity("notes", "notes", nil)), nil, "")
	h := b.entityQueryHandler(ModuleGrantView{Name: "m", Grants: []access.Permission{"notes:read"}})
	wantOK(t, err2(callReverse(t, h, moduleproto.EntityQueryParams{Entity: "notes", Filter: []byte(`{"subject":"hi","include":"author","trashed":true,"user_id[ne]":"x"}`)})))
	wantEq(t, rawQuery, "subject=hi&user_id%5Bne%5D=x")
}

func TestSweepPMHostLeaseFailingServesNothing(t *testing.T) {
	sup, sl, _, child, cleanup := toolTestSlot(t, []ToolDigest{demoToolDigest("search", "Search", "desc", nil)})
	defer cleanup()
	var reached atomic.Bool
	for _, method := range []string{moduleproto.MethodToolCall, moduleproto.MethodHTTP} {
		must(t, child.Handle(method, func(context.Context, json.RawMessage) (any, error) { reached.Store(true); return nil, nil }))
	}
	sl.mu.Lock()
	sl.leaseFailing = true
	sl.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	wantErrIs(t, err2(sup.dispatchToolCall(ctx, "demo", "search", map[string]any{"q": "x"})), ErrModuleToolNotReady)
	rec := serveReq(t, sup.ProxyHandler("demo", "list"), http.MethodGet, "/demo", nil)
	wantStatus(t, rec, http.StatusServiceUnavailable)
	wantNeq(t, rec.Header().Get("Retry-After"), "")
	wantFalse(t, reached.Load(), "call reached child while lease failing")
}

func TestSweepPMHostConformsNeedsEveryPass(t *testing.T) {
	for _, st := range []ProbeStatus{ProbeStatusUnreachable, ProbeStatusUnknown, ProbeStatusFail} {
		results := make([]ProbeResult, 0, len(allProbes))
		for _, p := range allProbes {
			results = append(results, ProbeResult{ID: p, Status: ProbeStatusPass})
		}
		results[3].Status = st
		checkFalsef(t, (ConformanceReport{Backend: "x", Available: true, Results: results}).Conforms(), "%s probe conformed", st)
	}
}

func TestSweepPMHostUIActionRefResolvesOwnRoutesOnly(t *testing.T) {
	sl := &moduleSlot{desc: ProcessModuleDescriptor{Routes: []RouteDeclaration{{ID: "refresh", Path: "/demo/refresh"}}}}
	renderRef := func(ref string) (string, error) {
		tree, err := uinodev1.Validate([]byte(`{"component":"button","props":{"label":"Go"},"action_ref":"`+ref+`"}`), uinodev1.DefaultLimits())
		must(t, err)
		html, err := sl.uiRenderer(context.Background()).Render(tree)
		return string(html), err
	}
	html, err := renderRef("refresh")
	must(t, err)
	wantContains(t, html, "/demo/refresh")
	wantErr(t, err2(renderRef("logout")), "undeclared ref")
}

func TestSweepPMHostSnapshotStashesOnlyCredentials(t *testing.T) {
	b, r := NewBroker(nil, nil, nil, ""), httptest.NewRequest(http.MethodGet, "/x", nil)
	r.Header.Add("Cookie", "sid=alice")
	r.Header.Set("X-Internal-Debug", "1")
	r.Header.Set("X-Forwarded-For", "10.0.0.1")
	handle, release := b.MintDelegation(r, 1)
	defer release()
	b.mu.Lock()
	creds := b.handles[handle].credentials
	b.mu.Unlock()
	wantEq(t, len(creds), 1)
	wantEq(t, creds.Get("Cookie"), "sid=alice")
}

type sweepPMRunPanicRunner struct{}
type sweepPMRunPanicBroker struct{ NopBroker }
type sweepPMRunPanicRegistrar struct{}
type sweepPMRunPanicStore struct{ *SQLProcessModuleStore }
type sweepPMRunPanicWrapBackend struct{ fakeBackend }
type sweepPMRunRefusingRunner struct{}

func (sweepPMRunPanicRunner) Start(context.Context, ChildSpec) (RunningChild, error) {
	panic("runner boom")
}
func (sweepPMRunPanicBroker) InstallHandlers(*moduleproto.Peer, ModuleGrantView) {
	panic("broker boom")
}
func (sweepPMRunPanicRegistrar) RegisterTools(string, []moduleproto.Tool) error {
	panic("registrar boom")
}
func (sweepPMRunPanicRegistrar) UnregisterTools(string) error { return nil }
func (sweepPMRunPanicStore) GetDesired(context.Context, string) (DesiredState, error) {
	panic("store boom")
}
func (sweepPMRunPanicStore) RecordHeartbeat(context.Context, string, string, uint64, string) error {
	panic("heartbeat boom")
}
func (*sweepPMRunPanicWrapBackend) Wrap(*exec.Cmd, SandboxOpts) error { panic("wrap boom") }
func (sweepPMRunRefusingRunner) Start(context.Context, ChildSpec) (RunningChild, error) {
	return nil, errors.New("no spawn in this test")
}

func TestSweepPMRunPanicsBecomeErrors(t *testing.T) {
	sup, err := NewProcessModuleSupervisor(SupervisorConfig{
		Store: sweepPMRunPanicStore{newTestStore(t)}, Runner: sweepPMRunPanicRunner{},
		Broker: sweepPMRunPanicBroker{}, ToolRegistrar: sweepPMRunPanicRegistrar{}, Logf: safeLogf(t),
	})
	must(t, err)
	sl := &moduleSlot{name: "demo", sup: sup, runner: sup.runner}
	child, err := sl.startChildSafely(context.Background(), ChildSpec{})
	checkTrue(t, child == nil, "expected nil child")
	checkErrContains(t, err, "runner Start panic")
	checkErrContains(t, sl.installHandlersSafely(nil, ModuleGrantView{}), "broker InstallHandlers panic")
	checkErrContains(t, sl.registerToolsSafely("demo", nil), "tools RegisterTools panic")
	checkErrContains(t, err2(sl.getDesiredSafely(context.Background())), "store GetDesired panic")
	sl.recordHeartbeatSafely(context.Background(), 1, StateReady)
}

func TestSweepPMRunNeverReadLeaseIsExpired(t *testing.T) {
	sup := newBareTestSupervisor(t, sweepPMRunPanicStore{newTestStore(t)}, &TrustedProcessRunner{})
	wantErrIs(t, err2((&moduleSlot{name: "demo", sup: sup}).refreshDesired()), errLeaseExpired)
}

func TestSweepPMRunBackoffBounded(t *testing.T) {
	sup := newBareTestSupervisor(t, newTestStore(t), &TrustedProcessRunner{})
	sup.cfg.BackoffMin, sup.cfg.BackoffMax = 10*time.Millisecond, 80*time.Millisecond
	sl := &moduleSlot{name: "demo", sup: sup}
	for n, base := range []time.Duration{10, 20, 40, 80, 80, 80, 80} {
		base *= time.Millisecond
		sl.restarts = make([]time.Time, n)
		for range 20 {
			d := sl.nextBackoff()
			wantFalsef(t, d < base || d > base+base/2, "%d crashes: %s", n, d)
		}
	}
	sl.restarts = make([]time.Time, 70)
	d := sl.nextBackoff()
	wantFalsef(t, d < 80*time.Millisecond || d > 120*time.Millisecond, "overflow %s", d)
}

func writeMarkerScript(t *testing.T) (artifact, marker string) {
	t.Helper()
	dir := t.TempDir()
	marker, artifact = filepath.Join(dir, "ran"), filepath.Join(dir, "child.sh")
	must(t, os.WriteFile(artifact, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o700))
	return artifact, marker
}

func TestSweepPMRunWrapFailureNeverExecs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script")
	}
	for _, tc := range []struct {
		name    string
		backend SandboxBackend
	}{
		{"error", &fakeBackend{name: "fake", available: true, declared: allProbes, wrapErr: errors.New("no confinement")}},
		{"panic", &sweepPMRunPanicWrapBackend{fakeBackend{name: "fake", available: true, declared: allProbes}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			artifact, marker := writeMarkerScript(t)
			sha, err := sha256OfFile(artifact)
			must(t, err)
			name := "sweepwrap" + tc.name
			rc, err := newFakeConformingSandbox(tc.backend).Start(context.Background(), ChildSpec{
				Descriptor: ProcessModuleDescriptor{Name: name, Version: "1", ArtifactPath: artifact, ArtifactSHA256: sha, TrustTier: TrustUntrusted},
				InstanceID: "sweep-wrap-" + tc.name,
			})
			if rc != nil {
				_ = rc.Kill()
				_ = rc.Wait()
			}
			wantErrContains(t, err, "wrap")
			wantErr(t, err2(os.Stat(marker)), "child ran despite failed Wrap")
			matches, _ := filepath.Glob(filepath.Join(os.TempDir(), "gofastr-module-"+name+"-sweep-wrap-") + "*")
			wantEq(t, len(matches), 0)
		})
	}
}

func TestSweepPMRunDigestMismatchNeverExecs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script")
	}
	for _, tc := range []struct {
		name   string
		runner Runner
	}{
		{"trusted", &TrustedProcessRunner{}},
		{"sandbox", newFakeConformingSandbox(&fakeBackend{name: "fake", available: true, declared: allProbes})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			artifact, marker := writeMarkerScript(t)
			rc, err := tc.runner.Start(context.Background(), ChildSpec{
				Descriptor: ProcessModuleDescriptor{Name: "sweepsha", Version: "1", ArtifactPath: artifact, ArtifactSHA256: strings.Repeat("ab", 32)},
				InstanceID: "sweep-sha-" + tc.name, ScratchDir: t.TempDir(),
			})
			if rc != nil {
				_ = rc.Wait()
			}
			_, ok := errors.AsType[*ExecutableSHAMismatchError](err)
			wantTruef(t, ok, "got %v", err)
			wantErr(t, err2(os.Stat(marker)), "mismatched artifact ran")
		})
	}
}

func TestSweepPMRunChildEnvIsAllowlistOnly(t *testing.T) {
	t.Setenv("GOFASTR_SWEEP_HOST_SECRET", "hunter2")
	env := buildChildEnv(DefaultChildEnvAllowlist(), []string{"EXPLICIT=1"}, []string{"PATH"})
	for _, kv := range env {
		wantFalsef(t, strings.HasPrefix(kv, "GOFASTR_SWEEP_HOST_SECRET="), "leaked: %v", env)
	}
	wantTrue(t, slices.Contains(env, "EXPLICIT=1"), "EXPLICIT=1 missing")
}

func TestSweepPMRunExecFailClosesArtifact(t *testing.T) {
	if !fdExecSupported {
		t.Skip("exec by path")
	}
	path, sha := pmtestkit.ChildArtifact(t)
	prep, err := prepareChildForSpawn(ChildSpec{Descriptor: ProcessModuleDescriptor{Name: "execfail", Version: "1", ArtifactPath: path, ArtifactSHA256: sha}, InstanceID: "exec-fail-instance", ScratchDir: t.TempDir()}, DefaultChildEnvAllowlist())
	must(t, err)
	prep.Cmd.Dir = filepath.Join(t.TempDir(), "missing")
	rc, err := startPreparedChild(context.Background(), prep, nil)
	if rc != nil {
		_ = rc.Kill()
		_ = rc.Wait()
	}
	wantErrContains(t, err, "exec")
	wantErrIs(t, prep.Artifact.Close(), os.ErrClosed)
}

func slotSnapshot(sl *moduleSlot) (uint64, ProcessState) {
	sl.mu.RLock()
	defer sl.mu.RUnlock()
	return sl.spawnSeq, sl.state
}

func TestSweepPMRunFailedWaitsForGenerationBump(t *testing.T) {
	ctx, sup, d := context.Background(), newBareTestSupervisor(t, newTestStore(t), sweepPMRunRefusingRunner{}), validDescriptor()
	must(t, err2(sup.Register(ctx, d, ApprovedGrants{"articles:read"})))
	must(t, sup.store.SetEnabled(ctx, d.Name, true))
	sl := sup.Slot(d.Name)
	sl.mu.Lock()
	sl.desiredGen, sl.state = 1, StateFailed
	seq := sl.spawnSeq
	sl.mu.Unlock()
	for range 3 {
		sl.reconcile()
	}
	got, state := slotSnapshot(sl)
	wantEq(t, got, seq)
	wantEq(t, state, StateFailed)
	must(t, err2(sup.store.BumpGeneration(ctx, d.Name)))
	sl.reconcile()
	got, _ = slotSnapshot(sl)
	wantNeq(t, got, seq)
}

func TestSweepPMRunToolSurfaceMissingOrDuplicate(t *testing.T) {
	search, fetch := demoToolDigest("search", "Search", "desc", nil), demoToolDigest("fetch", "Fetch", "desc", nil)
	for name, listed := range map[string][]moduleproto.Tool{
		"missing":   {{ID: "search", Name: "Search", Description: "desc"}},
		"duplicate": {{ID: "search", Name: "Search", Description: "desc"}, {ID: "search", Name: "Search", Description: "desc"}, {ID: "fetch", Name: "Fetch", Description: "desc"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, sl, host, child, cleanup := toolTestSlot(t, []ToolDigest{search, fetch})
			defer cleanup()
			must(t, child.Handle(moduleproto.MethodToolList, func(context.Context, json.RawMessage) (any, error) {
				return moduleproto.ToolListResult{Tools: listed}, nil
			}))
			err := sl.verifyToolSurface(context.Background(), host)
			mm, ok := errors.AsType[*moduleproto.HandshakeMismatchError](err)
			wantTruef(t, ok && mm.Field == "module.tool.list", "got %T %v", err, err)
		})
	}
}

func TestSweepPMRunUpgradeDrainFailsClosedOnStoreError(t *testing.T) {
	ctx, sup, d := context.Background(), newBareTestSupervisor(t, sweepPMRunPanicStore{newTestStore(t)}, sweepPMRunRefusingRunner{}), validDescriptor()
	must(t, err2(sup.Register(ctx, d, ApprovedGrants{"articles:read"})))
	sup.leaseMu.Lock()
	sup.lease[d.Name] = sup.now()
	sup.leaseMu.Unlock()
	sl := sup.Slot(d.Name)
	seq, _ := slotSnapshot(sl)
	sl.finishDrain(StateDrainingUpgrade, 2)
	got, state := slotSnapshot(sl)
	wantEq(t, got, seq)
	wantEq(t, state, StateInstalledDisabled)
}

func regOwnerPosts(app *App) {
	app.Registry.Register(entity.Define("posts", entity.EntityConfig{Table: "posts", Scope: &entity.ScopeConfig{OwnerField: "owner_id"}, Fields: []schema.Field{{Name: "owner_id", Type: schema.String}}}.WithTimestamps(false)))
}

func TestSweepPrivacyEraseFoldsTableSpellings(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		identityExec(t, db, `CREATE TABLE notes (id TEXT PRIMARY KEY, owner_id TEXT, body TEXT, extra TEXT)`, `INSERT INTO notes (id, owner_id, body, extra) VALUES ('n1', 'u1', 'b', 'e'), ('n2', 'u2', 'b', 'e')`)
		app := NewApp(WithDB(db))
		for _, e := range []struct{ name, table, field string }{{"notes", "notes", "body"}, {"note_extras", "Notes", "extra"}} {
			app.Registry.Register(entity.Define(e.name, entity.EntityConfig{Table: e.table, Scope: &entity.ScopeConfig{OwnerField: "owner_id"}, Fields: []schema.Field{{Name: "owner_id", Type: schema.String}, {Name: e.field, Type: schema.String}}}.WithTimestamps(false)))
		}
		rep, err := app.EraseUserData(context.Background(), "u1")
		must(t, err)
		checkEq(t, rep.TotalErased(), 1)
		checkEq(t, identityCount(t, db, `SELECT COUNT(*) FROM notes`), 1)
	})
}

func TestSweepPrivacyGraphAndSourcesAgreeOnTables(t *testing.T) {
	app := newPivotApp(t, openTestDB(t, DialectSQLite))
	app.Registry.Register(entity.Define("post_notes", entity.EntityConfig{Table: "Posts", Fields: []schema.Field{{Name: "note", Type: schema.String}}}.WithTimestamps(false)))
	g, err := app.buildDataGraph()
	must(t, err)
	srcs, err := app.collectSources(context.Background())
	must(t, err)
	var fromSources []string
	for _, s := range srcs {
		if s.source == "entity" || s.source == "pivot" {
			fromSources = append(fromSources, asciicase.Lower(s.table))
		}
	}
	slices.Sort(fromSources)
	wantTruef(t, slices.Equal(fromSources, g.sorted), "sources=%v graph=%v", fromSources, g.sorted)
}

func TestSweepPrivacyImportRefusesRenamedTable(t *testing.T) {
	datexport.Reset(t)
	app, db := newExportTestApp(t)
	seedExportRows(t, db)
	dir := t.TempDir()
	must(t, app.ExportData(context.Background(), dir))
	m, found := readManifest(t, dir), false
	for i := range m.Entities {
		if m.Entities[i].Name == "tags" {
			m.Entities[i].Table, found = "documents", true
		}
	}
	wantTrue(t, found, "no tags source")
	writeManifest(t, dir, m)
	execSQL(t, db, `DELETE FROM tags`)
	wantErrContains(t, app.ImportData(context.Background(), dir), `archive table "documents"`)
}

func TestSweepPrivacyEraseSkipsUnmanagedChild(t *testing.T) {
	db := openTestDB(t, DialectSQLite)
	app := NewApp(WithDB(db))
	regOwnerPosts(app)
	mustAutoMigrate(t, db, app)
	app.Registry.Register(entity.Define("post_views", entity.EntityConfig{Table: "post_views", Unmanaged: true, Fields: []schema.Field{{Name: "post_id", Type: schema.String}}, Relations: []entity.Relation{entity.BelongsTo("post", "posts", "post_id")}}.WithTimestamps(false)))
	identityExec(t, db, `CREATE TABLE post_views (id TEXT PRIMARY KEY, post_id TEXT)`, `INSERT INTO posts (id, owner_id) VALUES ('p1', 'u1')`, `INSERT INTO post_views (id, post_id) VALUES ('v1', 'p1')`)
	must(t, err2(app.EraseUserData(context.Background(), "u1")))
	checkEq(t, identityCount(t, db, `SELECT COUNT(*) FROM posts`), 0)
	checkEq(t, identityCount(t, db, `SELECT COUNT(*) FROM post_views`), 1)
}

func TestSweepPrivacyEraseRefusesMisshapenForeignKey(t *testing.T) {
	db := openTestDB(t, DialectSQLite)
	app := NewApp(WithDB(db))
	regOwnerPosts(app)
	app.Registry.Register(entity.Define("comments", entity.EntityConfig{
		Table:     "comments",
		Fields:    []schema.Field{{Name: "post_id", Type: schema.String}, {Name: "post_rev", Type: schema.String}},
		Relations: []entity.Relation{{Name: "post", Type: entity.RelManyToOne, Entity: "posts", ForeignKey: []string{"post_id", "post_rev"}}},
	}.WithTimestamps(false)))
	identityExec(t, db, `CREATE TABLE posts (id TEXT PRIMARY KEY, owner_id TEXT)`, `CREATE TABLE comments (id TEXT PRIMARY KEY, post_id TEXT, post_rev TEXT)`, `INSERT INTO posts (id, owner_id) VALUES ('p1', 'u1')`)
	wantErrContains(t, err2(app.EraseUserData(context.Background(), "u1")), "does not match")
	checkEq(t, identityCount(t, db, `SELECT COUNT(*) FROM posts`), 1)
}

func TestSweepPrivacyEveryStoreEraserRuns(t *testing.T) {
	app, _ := storeEraseApp(t)
	ran := false
	for _, name := range []string{"a_down", "b_down"} {
		_, _ = datexport.RegisterStoreEraser(datexport.StoreEraser{Name: name, Source: "test", Erase: func(context.Context, string, bool) (int, error) { return 0, errors.New("unreachable") }})
	}
	_, _ = datexport.RegisterStoreEraser(datexport.StoreEraser{Name: "c_up", Source: "test", Erase: func(context.Context, string, bool) (int, error) { ran = true; return 1, nil }})
	rep, err := app.EraseUserData(context.Background(), "u1")
	wantErrContains(t, err, "a_down")
	wantErrContains(t, err, "b_down")
	wantTrue(t, ran, "c_up did not run")
	checkTrue(t, slices.ContainsFunc(rep.Stores, func(r EraseTableResult) bool { return r.Name == "c_up" }), "c_up missing from report")
}

func TestSweepPrivacyEraseRefusesAuditTableWithoutActor(t *testing.T) {
	app, _ := storeEraseApp(t)
	identityExec(t, app.DB, `CREATE TABLE audit_log (id TEXT PRIMARY KEY, entity TEXT, diff TEXT)`)
	wantErrContains(t, err2(app.EraseUserData(context.Background(), "u1")), `no column "actor_id"`)
	checkEq(t, identityCount(t, app.DB, `SELECT COUNT(*) FROM notes WHERE owner_id = 'u1'`), 1)
}

func TestSweepPrivacyEraseScrubsDigestedAuditRecord(t *testing.T) {
	app, _ := storeEraseApp(t)
	must(t, EnsureAuditTable(app.DB, ""))
	identityExec(t, app.DB, `INSERT INTO audit_log (id, entity, op, record_id, actor_id, created_at, diff) VALUES ('adm1', 'notes', 'update', '`+auditKeyDigest("n1")+`', 'admin', '2024-01-01T00:00:00Z', '{"new":{"body":"secret"}}')`)
	must(t, err2(app.EraseUserData(context.Background(), "u1")))
	checkEq(t, queryString(t, app.DB, `SELECT diff FROM audit_log WHERE id = 'adm1'`), erasedAuditDiff)
}

func TestSweepPrivacyArchiveValuesDecodeExactly(t *testing.T) {
	rows, err := decodeNDJSON([]byte(`{"n":18446744073709551617}` + "\n"))
	must(t, err)
	checkAnyEq(t, rows[0]["n"], "18446744073709551617")
	for _, bad := range []string{`{"a":[1]}`, `{"a":{"$bytes":"AA==","x":1}}`} {
		checkErrf(t, err2(decodeNDJSON([]byte(bad+"\n"))), "accepted %s", bad)
	}
}

func TestSweepPrivacyImportReordersArchiveListing(t *testing.T) {
	db, dir, ctx := openTestDB(t, DialectSQLite), t.TempDir(), context.Background()
	app := newPivotApp(t, db)
	identityExec(t, db, `INSERT INTO posts (id, owner_id, title) VALUES ('p1', 'u1', 't')`, `INSERT INTO tags (id, name) VALUES ('g1', 'go')`, `INSERT INTO post_tags (post_id, tag_id) VALUES ('p1', 'g1')`)
	must(t, app.ExportData(ctx, dir))
	m := readManifest(t, dir)
	slices.Reverse(m.Entities)
	i := slices.IndexFunc(m.Entities, func(e manifestEntry) bool { return e.Name == "post_tags" })
	j := slices.IndexFunc(m.Entities, func(e manifestEntry) bool { return e.Name == "posts" })
	wantFalsef(t, i < 0 || j < i, "reversed listing %+v", m.Entities)
	writeManifest(t, dir, m)
	identityExec(t, db, `DELETE FROM post_tags`, `DELETE FROM posts`, `DELETE FROM tags`)
	must(t, app.ImportData(ctx, dir))
	checkEq(t, identityCount(t, db, `SELECT COUNT(*) FROM post_tags`), 1)
}

type goneStore struct{ *recordingDeleteStore }

func (goneStore) Delete(context.Context, string) error {
	return fmt.Errorf("delete: %w", os.ErrNotExist)
}

func TestSweepPrivacyEraseToleratesGoneObject(t *testing.T) {
	datexport.Reset(t)
	db := openSQLiteMem(t)
	app := NewApp(WithDB(db), WithFileStorage(goneStore{&recordingDeleteStore{present: map[string]bool{}}}))
	eraseProfilesEntity(t, app)
	identityExec(t, db, `INSERT INTO profiles (id, avatar, avatar_variants, owner_id, created_at, updated_at) VALUES ('p1', 'uploads/a.png', '[]', 'u1', '2024-01-01T00:00:00Z', '2024-01-01T00:00:00Z')`)
	must(t, err2(app.EraseUserData(context.Background(), "u1")))
}

func TestSweepPrivacyHeldRefThroughKeyRefused(t *testing.T) {
	_, _, err := holdLaterRefs([]map[string]any{{"id": "a", "b_id": "b"}}, []string{"id"}, []fkEdge{{cols: []string{"id"}, label: "a.b"}})
	wantErrContains(t, err, "key column")
}

func TestSweepServeInProcessListenerIsLocalOnly(t *testing.T) {
	app := covBareApp()
	wantFalse(t, app.servesLocalOnly(), "bare App local-only")
	app.serverMu.Lock()
	app.boundInProcess = inProcessNetwork("memory")
	app.serverMu.Unlock()
	wantTrue(t, app.servesLocalOnly(), "in-process listener not local-only")
}

func TestSweepServeJSONGetStaysOutOfTheStreamSet(t *testing.T) {
	set, cancelled := &openStreams{}, false
	w := &streamWriter{ResponseWriter: httptest.NewRecorder(), life: &longLived{cancel: func() { cancelled = true }, set: set}}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	set.endAll(t.Context())
	wantFalse(t, cancelled, "drain ended JSON GET")
}

func setupSemcovDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	semcov.Reset()
	t.Cleanup(semcov.Reset)
	t.Setenv("GOFASTR_SEMANTIC_COVERAGE_DIR", dir)
	return dir
}

func assertCoveredRoute(t *testing.T, dir, method, pattern string) {
	t.Helper()
	m, err := semcov.Read(dir)
	mustf(t, err, "read manifest")
	wantTruef(t, m.CoveredRoute(method, pattern), "manifest lacks %s %s: %v", method, pattern, m.Routes)
}

func TestSweepServeServingCoverageFlushesPerRoute(t *testing.T) {
	dir := setupSemcovDir(t)
	t.Setenv(semanticCoverageEnv, "1")
	app := NewApp(WithConfig(AppConfig{Name: "serving-flush"}))
	app.Router().Get("/parts/{id}", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	app.enableSemanticCoverageFromEnv()
	wantStatus(t, serveReq(t, app.Router(), http.MethodGet, "/parts/1", nil), http.StatusOK)
	assertCoveredRoute(t, dir, "GET", "/parts/{id}")
}

func TestServingCoverageFlushesPerScreen(t *testing.T) {
	dir := setupSemcovDir(t)
	t.Cleanup(func() { uihost.SetObserver(nil); semcov.SetScreenObserver(nil) })
	t.Setenv(semanticCoverageEnv, "1")
	site := uiapp.NewApp("serving-flush")
	site.RegisterScreen(uiapp.NewScreen("/reports/:id", covScreen{}), nil)
	app := NewUIHostApp(uihost.New(site), WithConfig(AppConfig{Name: "serving-flush"}))
	app.enableSemanticCoverageFromEnv()
	serveReq(t, app.Router(), http.MethodGet, "/reports/7", nil)
	assertCoveredRoute(t, dir, "GET", "/reports/:id")
}

func TestSweepServeReexportsDelegate(t *testing.T) {
	checkTrue(t, IsNotFound(fmt.Errorf("get: %w", sql.ErrNoRows)), "wrapped ErrNoRows")
	checkFalse(t, IsNotFound(errors.New("other")), "other error")
	c := NewStringColumn("title").Eq("x")
	checkFalse(t, reflect.DeepEqual(Not(c), c), "Not unchanged")
}

func TestSweepServeReexportedKeysContextsAndLabels(t *testing.T) {
	key, ok := RowKey(map[string]any{"tenant": "t1", "id": 7}, []string{"tenant", "id"}, nil)
	checkTruef(t, ok && key == JoinKey([]string{"t1", "7"}) && key == entity.JoinKey([]string{"t1", "7"}), "row key = %q %v", key, ok)
	dialect, ok := ParseDialect(" PostgreSQL ")
	checkTruef(t, ok && dialect == migrate.DialectPostgres, "ParseDialect = %v %v", dialect, ok)
	drops := DestructiveDrops("-- +migrate Up\nDROP TABLE posts;\n-- +migrate Down\nDROP TABLE kept;\n")
	checkTruef(t, len(drops) == 1 && strings.Contains(drops[0], "posts"), "drops = %v", drops)
	type phase string
	checkTrue(t, reflect.DeepEqual(NewEnumColumn[phase]("stage").Eq("open"), entity.NewEnumColumn[phase]("stage").Eq("open")), "enum column differs from entity's")
	ctx := WithStateOverride(t.Context(), "  legal hold ")
	checkEq(t, crud.StateOverrideReason(ctx), "legal hold")
	checkEq(t, TransitionFromContext(ctx), "")
	checkTrue(t, WithUploadedKeys(ctx) == ctx && WithUploadedKeys(ctx, "media/a.png") != ctx, "uploaded keys wrap only when a key is given")

	checkEq(t, autoGenName(schema.AutoGenerate(99)), "AutoGenerate(99)")
	checkEq(t, relTypeLabel(entity.RelationType(99)), "RelationType(99)")
	checkEq(t, indexDedupName(entity.Index{}, "posts"), "")
	checkEq(t, describeColumnSchema(schema.Field{Name: "id", Type: schema.UUID, AutoGenerate: schema.AutoUUID}, true), "TEXT PRIMARY KEY auto=uuid")
}

func TestSweepServeStreamStartedDuringDrainEnds(t *testing.T) {
	set, cancelled := &openStreams{}, false
	set.endAll(t.Context())
	w := &streamWriter{ResponseWriter: httptest.NewRecorder(), life: &longLived{cancel: func() { cancelled = true }, set: set}}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	wantTrue(t, cancelled, "event stream started during drain not ended")
}

func TestSweepServeStreamWriterCopiesFlushesAndNamesItsConn(t *testing.T) {
	life := func() *longLived { return &longLived{cancel: func() {}, set: &openStreams{}} }
	rf := &readFromRecorder{ResponseRecorder: httptest.NewRecorder()}
	n, err := (&streamWriter{ResponseWriter: rf, life: life()}).ReadFrom(strings.NewReader("body"))
	wantFalsef(t, err != nil || n != 4 || !rf.used || rf.Body.String() != "body", "ReadFrom through a ReaderFrom: %d %v used=%v", n, err, rf.used)
	rec := httptest.NewRecorder()
	w := &streamWriter{ResponseWriter: rec, life: life()}
	n, err = w.ReadFrom(strings.NewReader("plain"))
	wantFalsef(t, err != nil || n != 5 || rec.Body.String() != "plain", "ReadFrom by copy: %d %v %q", n, err, rec.Body)
	w.Flush()
	wantTrue(t, rec.Flushed, "Flush did not reach the writer underneath")
	near, far := net.Pipe()
	defer far.Close()
	released := 0
	sc := &streamConn{Conn: near, release: func() { released++ }}
	wantTrue(t, sc.NetConn() == near, "NetConn hides the connection")
	must(t, sc.Close())
	_ = sc.Close()
	wantEq(t, released, 1)
}

func TestSweepAppSmallContractsHold(t *testing.T) {
	app := NewApp()
	err := app.callShutdownHook("flush cache", func() error { panic("boom") })
	wantFalsef(t, err == nil || err.Error() != "panic in flush cache", "a panicking shutdown hook: %v", err)
	wantErrIs(t, app.callShutdownHook("close", func() error { return errFlushFailed }), errFlushFailed)
	wantFalsef(t, app.WrapServer(nil) != app || len(app.serverWrappers) != 0, "a nil wrapper was kept: %d", len(app.serverWrappers))
	_, err = NewApp(WithDB(sqliteDB(t))).CrudHandlerForEntity(nil)
	wantFalsef(t, err == nil || !strings.Contains(err.Error(), "entity is nil"), "nil entity: %v", err)
	checkFalse(t, app.AuthenticatorNoted(), "a fresh app noted an authenticator")
	t.Setenv("APP_ENV", "staging")
	wantTruef(t, slices.Equal(DefaultDotEnvPaths(), []string{".env.local", ".env.staging", ".env"}), "dotenv paths = %v", DefaultDotEnvPaths())

	custom := event.Event{Type: "billing.settled", Data: 7}
	got, ok := app.ProjectEvent(t.Context(), custom)
	wantFalsef(t, !ok || got.Type != custom.Type || got.Data != 7, "a non-entity event was changed: %+v %v", got, ok)
	_, ok = app.ProjectEvent(t.Context(), event.Event{Type: event.EntityCreated, Data: map[string]any{"id": "1"}})
	wantFalse(t, ok, "an entity event naming no entity was delivered")
}

func TestSweepServeTLSKeepsLastGoodPair(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	testCert(t, 1, certFile, keyFile)
	r := &certReloader{certFile: certFile, keyFile: keyFile, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	must(t, r.reload())
	serial := func() int64 {
		c, err := r.get(&tls.ClientHelloInfo{})
		must(t, err)
		wantFalse(t, c == nil, "no cert")
		leaf, err := x509.ParseCertificate(c.Certificate[0])
		must(t, err)
		return leaf.SerialNumber.Int64()
	}
	touch := func(path string, body []byte, at time.Time) {
		must(t, os.WriteFile(path, body, 0o600))
		must(t, os.Chtimes(path, at, at))
	}
	touch(certFile, []byte("-----BEGIN CERTIFICATE-----\ncut short"), time.Now().Add(2*time.Second))
	wantEq(t, serial(), int64(1))
	newCert, newKey := filepath.Join(dir, "new-cert.pem"), filepath.Join(dir, "new-key.pem")
	testCert(t, 2, newCert, newKey)
	later := time.Now().Add(4 * time.Second)
	for from, to := range map[string]string{newCert: certFile, newKey: keyFile} {
		b, err := os.ReadFile(from)
		must(t, err)
		touch(to, b, later)
	}
	wantEq(t, serial(), int64(2))
}

func TestSweepServeTLSFilesSourceSetsFloor(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	testCert(t, 1, certFile, keyFile)
	cfg, err := NewApp(WithTLS(TLSConfig{CertFile: certFile, KeyFile: keyFile})).serverTLSConfig()
	must(t, err)
	wantEq(t, cfg.MinVersion, uint16(tls.VersionTLS12))
}

func TestSweepServeWithSecretDropsEarlierRotation(t *testing.T) {
	t.Setenv("GOFASTR_SECRET", "")
	t.Setenv("GOFASTR_SECRET_PREVIOUS", "")
	app := NewApp(WithSecretRotation("current-secret-0123456789abcdefghij", "previous-secret-0123456789abcdefghi"), WithSecret("replaced-secret-0123456789abcdefghi"))
	wantEq(t, len(app.previousSecrets), 0)
	wantEq(t, string(app.secret), "replaced-secret-0123456789abcdefghi")
}

func TestSweepServeExportReceiptNeedsARun(t *testing.T) {
	dir := t.TempDir()
	must(t, writeExportReceipt(dir, "", 3))
	wantTrue(t, os.IsNotExist(err2(os.Stat(filepath.Join(dir, ExportReceiptFile)))), "receipt without run id")
	must(t, writeExportReceipt(dir, "run-1", 3))
	must(t, err2(os.Stat(filepath.Join(dir, ExportReceiptFile))))
}

func TestSweepServeHarnessInitializesPlugins(t *testing.T) {
	t.Setenv("GOFASTR_NO_SEMANTIC_COVERAGE", "1")
	app, p := covBareApp(), &readinessPlugin{}
	app.RegisterPlugin(p)
	TestHarness(t, app)
	wantTrue(t, p.called, "plugin uninitialized")
}

func TestSweepServeEntityForPatternPrefersTheLastSegment(t *testing.T) {
	app := NewApp(WithConfig(AppConfig{Name: "entity-nested"}))
	app.Entity("authors", EntityConfig{Fields: covTitleField})
	app.Entity("books", EntityConfig{Fields: covTitleField})
	wantEq(t, app.entityForPattern("/api/authors/{id}/books"), "books")
}

func TestSweepServeSemanticCoverageFlushesAtTestEnd(t *testing.T) {
	dir := setupSemcovDir(t)
	t.Setenv(semanticCoverageOptOut, "")
	t.Run("recording", func(t *testing.T) {
		app := NewApp(WithConfig(AppConfig{Name: "semcov-cleanup"}))
		app.Router().Get("/gadgets/{id}", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
		RecordSemanticCoverage(t, app)
		wantStatus(t, serveReq(t, app.Router(), http.MethodGet, "/gadgets/7", nil), http.StatusOK)
	})
	assertCoveredRoute(t, dir, "GET", "/gadgets/{id}")
}

func TestSweepServeStreamEndForcesStuckClose(t *testing.T) {
	server, client := net.Pipe()
	defer client.Close()
	release := make(chan struct{})
	defer close(release)
	set := &openStreams{}
	l := &longLived{cancel: func() { <-release }, set: set}
	_, ok := l.join()
	wantTrue(t, ok, "join refused")
	wantTrue(t, l.attach(server), "attach refused")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	set.endAll(ctx)
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	wantErrIs(t, err2(client.Read(make([]byte, 1))), io.EOF)
}

func TestSweepServeTxDialectProbeFailureIsNotCached(t *testing.T) {
	closed := openSQLiteMem(t)
	_ = closed.Close()
	app := NewApp()
	app.DB = closed
	wantErr(t, err2(app.txDialect()), "closed DB probe succeeded")
	app.DB = openSQLiteMem(t)
	d, err := app.txDialect()
	must(t, err)
	wantEq(t, d, migrate.DialectSQLite)
}

type sweepSwapSetup struct{ swap chan func() }

func (*sweepSwapSetup) Incomplete(context.Context) (bool, error)     { return true, nil }
func (*sweepSwapSetup) CanRunHeadless(context.Context) (bool, error) { return false, nil }
func (*sweepSwapSetup) RunSteps(context.Context) error               { return nil }
func (*sweepSwapSetup) SetupURL(string, string) string               { return "" }
func (s *sweepSwapSetup) Handler(swap func(), _, _ http.HandlerFunc) http.Handler {
	s.swap <- swap
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })
}

func TestSweepServeSetupSwapServesAppDuringDeferredHooks(t *testing.T) {
	t.Setenv("GOFASTR_SETUP", "")
	runner := &sweepSwapSetup{swap: make(chan func(), 1)}
	app := newQuietApp(WithSetup(runner))
	app.Router().Get("/real", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	entered, release := make(chan struct{}), make(chan struct{})
	app.OnStart(func(context.Context) error { close(entered); <-release; return nil })
	addr, done := startReadyAddr(t, app)
	swapped := make(chan struct{})
	go func() { (<-runner.swap)(); close(swapped) }()
	<-entered
	resp, err := http.Get("http://" + addr + "/real")
	if err != nil {
		close(release)
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	close(release)
	<-swapped
	mustf(t, shutdownWithin(app, 5*time.Second), "Shutdown")
	<-done
	wantEq(t, resp.StatusCode, http.StatusOK)
}

func TestSweepServeShutdownClosesWebSocketWith1001(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	defer ln.Close()
	opened := make(chan *stream.WebSocketConn, 1)
	go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, err := stream.Upgrade(w, r, stream.WSConfig{CheckOrigin: func(*http.Request) bool { return true }, CloseTimeout: 50 * time.Millisecond}); err == nil {
			opened <- c
		}
	}))
	conn, br := wsHandshake(t, ln.Addr().String(), "/ws")
	l := &longLived{cancel: func() {}, set: &openStreams{}}
	l.setWS(<-opened)
	l.end()
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var hdr [4]byte
	_, err = io.ReadFull(br, hdr[:])
	wantFalsef(t, err != nil || hdr[0]&0x0f != 0x8, "no close frame: % x %v", hdr, err)
	wantEq(t, uint16(hdr[2])<<8|uint16(hdr[3]), uint16(1001))
}

func TestSweepServeCanceledWithoutStopFailsRun(t *testing.T) {
	app := covBareApp()
	app.startupOutput = io.Discard
	app.OnStart(func(context.Context) error { return context.Canceled })
	err := app.Run(context.Background(), ServicesHost())
	wantErrIs(t, err, context.Canceled)
	wantErrContains(t, err, "start hooks")
}

func TestSweepServeStartReportsBindFailure(t *testing.T) {
	t.Setenv("GOFASTR_ISOLATION", "off")
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	defer taken.Close()
	app, done := newQuietApp(), make(chan error, 1)
	go func() { done <- app.Start(taken.Addr().String()) }()
	select {
	case err := <-done:
		wantErrContains(t, err, "listen and serve")
	case <-time.After(10 * time.Second):
		_ = shutdownWithin(app, 2*time.Second)
		t.Fatal("Start served on address already in use")
	}
}

func TestSweepServeWrapServerDuringWrapPanics(t *testing.T) {
	app := newQuietApp()
	var late any
	app.WrapServer(func(h http.Handler) http.Handler {
		func() {
			defer func() { late = recover() }()
			app.WrapServer(func(h http.Handler) http.Handler { return h })
		}()
		return h
	})
	_, stop := startOnRandomPort(t, app)
	stop()
	wantFalse(t, late == nil, "WrapServer during wrap did not panic")
}

func TestSweepServeShutdownClosesHandlerPastDeadline(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	app := newQuietApp()
	app.Router().Get("/stuck", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusOK)
		http.NewResponseController(w).Flush()
		<-release
	}))
	addr, done := startReadyAddr(t, app)
	conn, err := net.Dial("tcp", addr)
	must(t, err)
	defer conn.Close()
	must(t, err2(conn.Write([]byte("GET /stuck HTTP/1.1\r\nHost: test\r\n\r\n"))))
	br := bufio.NewReader(conn)
	line, err := br.ReadString('\n')
	must(t, err)
	wantContains(t, line, "200")
	wantErrContains(t, shutdownWithin(app, 300*time.Millisecond), "draining http server")
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	mustf(t, err2(io.Copy(io.Discard, br)), "connection still open after Shutdown")
	<-done
}

func TestSweepServeNoReadyHookAfterShutdown(t *testing.T) {
	app, stopped := newQuietApp(), make(chan error, 1)
	app.OnReady(func(string) {
		go func() { stopped <- shutdownWithin(app, 5*time.Second) }()
		for !app.stopRequestedNow() {
			runtime.Gosched()
		}
	})
	var second bool
	app.OnReady(func(string) { second = true })
	must(t, app.Start("127.0.0.1:0"))
	must(t, <-stopped)
	wantFalse(t, second, "OnReady ran after Shutdown began")
}
