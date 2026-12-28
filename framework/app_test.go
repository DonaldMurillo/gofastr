package framework

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/unmounted"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/lifecycle"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

var (
	nopHTTP = http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	okHTTP  = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
)

func titleCfg() EntityConfig {
	return EntityConfig{Fields: []schema.Field{{Name: "title", Type: schema.String}}}
}
func titleCfgNoTS() EntityConfig { return titleCfg().WithTimestamps(false) }
func publicTitleCfg() EntityConfig {
	return EntityConfig{Fields: titleCfg().Fields, Exposure: &ExposureConfig{Public: true}}.WithTimestamps(false)
}

// bannerTestDB opens the in-memory DB the banner tests attach: the
// banner uses the same CRUD predicate as route registration, and that
// predicate requires a DB before any entity URL is real.
func bannerTestDB(t *testing.T) *sql.DB { t.Helper(); return sqltest.OpenMemory(t) }

func bannerPostsApp(t *testing.T, opts ...AppOption) *App {
	t.Helper()
	app := bareApp(append([]AppOption{WithDB(bannerTestDB(t))}, opts...)...)
	app.Entity("posts", titleCfgNoTS())
	return app
}

func renderBanner(app *App, addr, network string, openapi, mcp bool, setupURL string) string {
	var out bytes.Buffer
	app.startupOutput = &out
	app.printStartupBanner(addr, network, "test", openapi, mcp, setupURL)
	return out.String()
}

func defaultBanner(app *App) string {
	return renderBanner(app, "127.0.0.1:8080", "tcp", false, false, "")
}

// The banner must advertise only URLs the router actually registered:
// an entity with Exposure.CRUD=false (or an app with no DB) has no
// CRUD routes, and printing its URL hands a first-run user a 404.
func TestBannerSkipsDisabledCRUDEntities(t *testing.T) {
	app := bannerPostsApp(t)
	app.Entity("secrets", EntityConfig{Fields: titleCfg().Fields, Exposure: &ExposureConfig{CRUD: new(false)}}.WithTimestamps(false))
	got := defaultBanner(app)
	checkContains(t, got, "/posts")
	checkNotContains(t, got, "/secrets")
	checkContains(t, got, "1 more entity registered without CRUD routes")
}

func TestBannerNoDBPrintsNoEntityURLs(t *testing.T) {
	app := bareApp()
	app.Entity("posts", titleCfgNoTS())
	checkNotContains(t, defaultBanner(app), "/posts")
}

// The startup banner must not advertise a route an anonymous curl cannot
// reach without saying so: a non-Public entity and a non-public API surface
// answer 401, and a fresh `gofastr init` user's first action is to curl the
// banner's URLs.
func TestBannerMarksAuthGatedRoutes(t *testing.T) {
	app := bannerPostsApp(t)
	app.Entity("pages", publicTitleCfg())
	for line := range strings.SplitSeq(renderBanner(app, "127.0.0.1:8080", "tcp", true, true, ""), "\n") {
		switch {
		case strings.Contains(line, "/posts"), strings.Contains(line, "/openapi.json"), strings.Contains(line, "/api/docs/"), strings.Contains(line, "/api/llm.md"):
			checkContains(t, line, "requires auth")
		case strings.Contains(line, "/pages"):
			checkNotContains(t, line, "requires auth")
		}
	}
}

func TestBannerPublicOpenAPIUnmarked(t *testing.T) {
	for line := range strings.SplitSeq(renderBanner(bareApp(WithPublicOpenAPI()), "127.0.0.1:8080", "tcp", true, true, ""), "\n") {
		if strings.Contains(line, "/openapi.json") || strings.Contains(line, "/api/docs/") || strings.Contains(line, "/api/llm.md") {
			checkNotContains(t, line, "requires auth")
		}
	}
}

// TestStartupBannerVersionedEntityPathAndLabel: an entity mounted under a
// versioned route group (App.GroupEntity) must advertise its version-prefixed
// mount path and carry the "(version)" label, not the bare "/table" path a
// single-version entity gets. A user curling the banner URL for /v2/widgets
// must reach it; printing "/widgets" would advertise a 404.
func TestStartupBannerVersionedEntityPathAndLabel(t *testing.T) {
	app := bareApp(WithDB(bannerTestDB(t)))
	app.GroupEntity(app.Group("/v2"), "widgets", titleCfgNoTS())
	got := defaultBanner(app)
	checkContains(t, got, "widgets (/v2)")
	checkContains(t, got, "127.0.0.1:8080/v2/widgets")
}

// #503: with secure-by-default CRUD and no auth wired yet, every entity
// URL in the banner answers 401 and nothing says how to get past it. The
// banner names the fix once, and only until something notes that it
// signs callers in (battery/auth's Init calls NoteAuthenticator).
func TestBannerHintsWhenNoAuthIsMounted(t *testing.T) {
	const hint = "No auth is wired"
	checkEq(t, strings.Count(defaultBanner(bannerPostsApp(t)), hint), 1)
	authed := bannerPostsApp(t)
	authed.NoteAuthenticator()
	checkNotContains(t, defaultBanner(authed), hint)
	// A battery merely NAMED auth does not sign anyone in.
	named := bannerPostsApp(t)
	named.RegisterBattery(&stubPlugin{name: "auth"})
	checkContains(t, defaultBanner(named), hint)
	public := bareApp(WithDB(bannerTestDB(t)))
	public.Entity("pages", publicTitleCfg())
	checkNotContains(t, defaultBanner(public), hint)
}

// A listener with no host:port (a mobile shell's in-process listener)
// has no URL anyone can open. The banner said "Listening: http://memory"
// and advertised http://memory/posts; it now names the listener and
// prints paths.
func TestBannerOnAnInProcessListener(t *testing.T) {
	app := bannerPostsApp(t)
	got := renderBanner(app, "memory", "memory", true, false, app.urlScheme()+"://memory/setup?token=t")
	checkNotContains(t, got, "://memory")
	for _, want := range []string{"Listening: memory (not a TCP address)", " /posts", " /openapi.json", "Setup: /setup?token=t"} {
		checkContains(t, got, want)
	}
}

// A unix socket's address is its path. A path shaped like a host:port
// is still not a URL: the banner names the listener and prints paths.
func TestBannerOnAUnixSocketPath(t *testing.T) {
	got := renderBanner(bannerPostsApp(t), "127.0.0.1:8080", "unix", true, false, "")
	checkNotContains(t, got, "://127.0.0.1:8080")
	for _, want := range []string{"Listening: 127.0.0.1:8080 (not a TCP address)", " /posts"} {
		checkContains(t, got, want)
	}
}

var compressProbeBody = strings.Repeat("<p>compress me</p>", 400)

func getGzipProbe(t *testing.T, app *App) *http.Response {
	t.Helper()
	app.Router().Get("/probe", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, compressProbeBody)
	}))
	srv := httptest.NewServer(app.Router())
	t.Cleanup(srv.Close)
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/probe", nil)
	req.Header.Set("Accept-Encoding", "gzip") // manual header disables transparent decompression
	resp, err := http.DefaultTransport.RoundTrip(req)
	mustf(t, err, "GET /probe")
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func TestDefaultChainLeavesIdentity(t *testing.T) {
	resp := getGzipProbe(t, NewApp())
	wantEq(t, resp.Header.Get("Content-Encoding"), "")
	b, _ := io.ReadAll(resp.Body)
	wantEq(t, string(b), compressProbeBody)
}

func TestCompressionGzipsResponses(t *testing.T) {
	wantEq(t, getGzipProbe(t, NewApp(WithConfig(AppConfig{Compression: true}))).Header.Get("Content-Encoding"), "gzip")
}

// TestMCPAppConfigReflectsRunningServerTimeouts pins the second half of
// effectiveServerTimeoutsMs: once App.Start has built the http.Server, the
// app_config introspection tool must report the deadlines the LIVE server
// actually uses, defaults plus HTTPServerTimeouts overrides and
// DisableRequestTimeout zeroing, not the pre-start default constants the
// pre-Start path falls back to. An operator asking "why did my handler get
// cut?" via MCP gets the resolved values, not guesses.
func TestMCPAppConfigReflectsRunningServerTimeouts(t *testing.T) {
	app := NewApp(
		WithMCPIntrospection(),
		WithConfig(AppConfig{RequestTimeout: 5 * time.Second}),
		WithHTTPServerTimeouts(HTTPServerTimeoutsConfig{ReadHeaderTimeout: new(4 * time.Second), ReadTimeout: new(7 * time.Second), WriteTimeout: new(8 * time.Second), IdleTimeout: new(9 * time.Second)}),
	)
	startOnRandomPort(t, app)
	res, err := app.MCP.CallTool(context.Background(), "app_config", map[string]any{})
	mustf(t, err, "CallTool app_config")
	m, ok := res.(map[string]any)
	wantTruef(t, ok, "app_config result = %T, want map[string]any", res)
	to, ok := m["http_server_timeouts_ms"].(map[string]int64)
	wantTruef(t, ok, "http_server_timeouts_ms = %T, want map[string]int64", m["http_server_timeouts_ms"])
	for k, w := range map[string]int64{"read_header_ms": 4000, "read_ms": 7000, "write_ms": 8000, "idle_ms": 9000} {
		checkEq(t, to[k], w, k)
	}
}

// syncWriter is a goroutine-safe bytes.Buffer adapter used by the
// logger contract tests to capture slog output without races.
type syncWriter struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}
func (s *syncWriter) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.buf.String() }

func newSyncJSONLogger(level slog.Level) (*slog.Logger, *syncWriter) {
	sw := &syncWriter{}
	return slog.New(slog.NewJSONHandler(sw, &slog.HandlerOptions{Level: level})), sw
}

func getRouter(t *testing.T, h http.Handler, path string) *http.Response {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	resp, err := http.Get(srv.URL + path)
	mustf(t, err, "GET %s", path)
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func probeRouter(t *testing.T, app *App, path string, h http.Handler) *http.Response {
	t.Helper()
	app.Router().Get(path, h)
	return getRouter(t, app.Router(), path)
}

// TestAppLoggerDefaultsToNonNil pins that Logger() never returns nil so
// callers can use it without a nil guard.
func TestAppLoggerDefaultsToNonNil(t *testing.T) {
	wantFalse(t, NewApp().Logger() == nil, "App.Logger() returned nil before SetLogger was called")
}

// TestLoggerIsAppLocal pins that App.Logger does not read
// slog.Default(). The whole architectural point of an App-local logger
// is to escape the process-global; falling back to slog.Default would
// mean an unrelated slog.SetDefault call elsewhere (another library, a
// test) could redirect this App's framework logs.
//
// This test temporarily swaps slog.Default for a buffer-backed logger;
// the App must NOT route its default access logging through it.
func TestLoggerIsAppLocal(t *testing.T) {
	prev := slog.Default()
	defer slog.SetDefault(prev)
	logger, sw := newSyncJSONLogger(slog.LevelInfo)
	slog.SetDefault(logger)
	probeRouter(t, NewApp(), "/probe", okHTTP)
	wantNotContains(t, sw.String(), `"path":"/probe"`)
}

// TestSetLoggerAffectsMiddleware pins the App-local logger contract:
// middleware constructed with LoggingFn(app.Logger) picks up the
// latest SetLogger value per request, no chain rewiring needed.
//
// The framework's DefaultMiddleware no longer includes LoggingFn (so
// battery/log can own access logging without duplication), so this
// test wires the middleware explicitly to exercise the contract.
func TestSetLoggerAffectsMiddleware(t *testing.T) {
	app := NewApp()
	logger, sw := newSyncJSONLogger(slog.LevelInfo)
	app.SetLogger(logger)
	app.Use(router.Middleware(middleware.LoggingFn(app.Logger)))
	probeRouter(t, app, "/probe", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }))
	line := strings.TrimSpace(sw.String())
	wantFalse(t, line == "", "no log entry captured — middleware did not use App.Logger()")
	entry := unmarshalJSON[map[string]any](t, []byte(line))
	checkAnyEq(t, entry["msg"], "request")
	checkAnyEq(t, entry["method"], "GET")
	checkAnyEq(t, entry["path"], "/probe")
	checkFalse(t, entry["status"] == nil, "status missing from structured log entry")
}

// TestSetLoggerNilPanics pins that nil isn't a silent no-op; callers
// intending to silence output must pass a discard logger explicitly.
func TestSetLoggerNilPanics(t *testing.T) { mustPanic(t, func() { NewApp().SetLogger(nil) }) }

// TestWithLoggerNilPanics is the option-path counterpart, keeps the
// "logger is always non-nil" contract from drifting if WithLogger is
// later refactored to lazy-eval the option.
func TestWithLoggerNilPanics(t *testing.T) { mustPanic(t, func() { _ = NewApp(WithLogger(nil)) }) }

// TestDefaultRecoveryUsesAppLogger pins that panics caught by the
// framework's default Recovery middleware route through App.Logger
// (so battery/log's swap reaches them), not slog.Default which would
// leak panic logs to stderr regardless of SetLogger.
func TestDefaultRecoveryUsesAppLogger(t *testing.T) {
	app := NewApp()
	logger, sw := newSyncJSONLogger(slog.LevelDebug)
	app.SetLogger(logger)
	probeRouter(t, app, "/boom", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("kaboom") }))
	wantContains(t, sw.String(), "panic recovered")
	wantContains(t, sw.String(), "kaboom")
}

// TestDefaultMiddlewareWrapsExplicitRoutes pins the bug fixed in
// "fix(framework,router): apply default middleware in NewApp;...":
// router.Router wraps handlers at registration time, so default
// middleware must be committed in NewApp BEFORE any user route is
// added. If applyDefaultMiddleware ever drifts back into Start, this
// test catches it: routes registered between NewApp and Start get the
// chain applied.
func TestDefaultMiddlewareWrapsExplicitRoutes(t *testing.T) {
	resp := probeRouter(t, NewApp(), "/probe", okHTTP)
	checkEq(t, resp.Header.Get("X-Content-Type-Options"), "nosniff")
	checkEq(t, resp.Header.Get("X-Frame-Options"), "DENY")
	checkFalse(t, resp.Header.Get("X-Request-Id") == "", "expected X-Request-Id header on a default-middleware route")
}

// TestDefaultMiddlewareWrapsNotFoundHandler pins the second half of the
// router fix: NotFound handlers must run through the same middleware as
// matched routes. UI page rendering goes through NotFound (uihost mounts
// a catch-all), so a regression here means UI pages would silently lose
// security headers and request IDs.
func TestDefaultMiddlewareWrapsNotFoundHandler(t *testing.T) {
	app := NewApp()
	app.Router().NotFound(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("catch-all"))
	}))
	resp := getRouter(t, app.Router(), "/nothing-registered-here")
	checkEq(t, resp.StatusCode, http.StatusOK)
	checkEq(t, resp.Header.Get("X-Frame-Options"), "DENY")
	checkFalse(t, resp.Header.Get("X-Request-Id") == "", "X-Request-Id should attach to NotFound responses too")
}

// TestWithoutDefaultMiddlewareSuppressesChain ensures the opt-out
// AppOption actually skips the default chain.
func TestWithoutDefaultMiddlewareSuppressesChain(t *testing.T) {
	resp := probeRouter(t, bareApp(), "/bare", okHTTP)
	checkEq(t, resp.Header.Get("X-Frame-Options"), "")
	checkEq(t, resp.Header.Get("X-Request-Id"), "")
}

// TestUseDoesNotDisableDefaults pins that App.Use is additive, calling
// Use does not silently strip the default middleware chain (which was
// the old behavior and a real footgun).
func TestUseDoesNotDisableDefaults(t *testing.T) {
	app := NewApp()
	app.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Header().Set("X-User-Mw", "yes"); next.ServeHTTP(w, r) })
	})
	resp := probeRouter(t, app, "/probe", okHTTP)
	checkEq(t, resp.Header.Get("X-User-Mw"), "yes")
	checkEq(t, resp.Header.Get("X-Frame-Options"), "DENY")
	checkFalse(t, resp.Header.Get("X-Request-Id") == "", "default RequestID stripped by App.Use")
}

// TestRequestTimeoutOverride pins that AppConfig.RequestTimeout is
// honored by the default middleware chain.
func TestRequestTimeoutOverride(t *testing.T) {
	app := NewApp(WithConfig(AppConfig{RequestTimeout: 50 * time.Millisecond}))
	start := time.Now()
	resp := probeRouter(t, app, "/slow", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	wantFalsef(t, time.Since(start) > 500*time.Millisecond, "request took %v, expected ~50ms timeout", time.Since(start))
	checkEq(t, resp.StatusCode, http.StatusGatewayTimeout)
}

// TestMountRegistersImmediately pins the lifecycle fix that lets tests
// hit Mountable routes via httptest.NewServer(app.Router()) without calling
// Start. Mount is fluent and the route is reachable instantly.
func TestMountRegistersImmediately(t *testing.T) {
	app := NewApp()
	mounted := false
	app.Mount(&stubMount{mountFn: func(r *router.Router) {
		mounted = true
		r.Get("/mounted-probe", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		}))
	}})
	wantTrue(t, mounted, "Mountable.Mount should be called from App.Mount, not deferred")
	checkEq(t, getRouter(t, app.Router(), "/mounted-probe").StatusCode, http.StatusOK)
}

// Shutdown before Start (the "build & exit early" CLI path) succeeds, is
// idempotent, and makes a later Start return without running start hooks.
func TestShutdownIsSafeBeforeStart(t *testing.T) {
	app := bareApp()
	app.Config.DisableSignalHandling = true
	started := false
	app.OnStart(func(context.Context) error { started = true; return nil })
	for i := range 2 {
		mustf(t, app.Shutdown(context.Background()), "Shutdown #%d before Start", i+1)
	}
	mustf(t, waitDone(t, runAsync(func() error { return app.Start("127.0.0.1:0") }), 10*time.Second, "Start after Shutdown"), "Start after Shutdown")
	wantFalse(t, started, "start hook ran after Shutdown")
}

// TestSecurityHeadersConfigHonored pins that an app can configure the
// security-header set (e.g. a looser CSP for style-src 'unsafe-inline')
// through the default middleware chain instead of shadowing it with a
// hand-rolled middleware (issue #71). DefaultMiddleware hardcodes the
// zero config today, so this is the reproduction.
func TestSecurityHeadersConfigHonored(t *testing.T) {
	const csp = "default-src 'self'; style-src 'unsafe-inline'"
	resp := probeRouter(t, NewApp(WithSecurityHeaders(middleware.SecurityHeadersConfig{ContentSecurityPolicy: csp, FrameOptions: "SAMEORIGIN"})), "/probe", okHTTP)
	checkEq(t, resp.Header.Get("Content-Security-Policy"), csp)
	checkEq(t, resp.Header.Get("X-Frame-Options"), "SAMEORIGIN")
	checkFalse(t, resp.Header.Get("Referrer-Policy") == "", "Referrer-Policy missing — partial SecurityHeadersConfig override dropped an unset default header")
}

func checkOpenAPIDocsStatus(t *testing.T, want int, opts ...AppOption) {
	t.Helper()
	app := NewApp(append([]AppOption{WithDB(sqliteFileDB(t))}, opts...)...)
	app.Entity("posts", titleCfg())
	addr, _ := startOnRandomPort(t, app)
	for _, path := range []string{"/openapi.json", "/api/docs/", "/api/docs/openapi.json"} {
		checkEq(t, getCode(t, addr, path), want, path)
	}
}

// WithPublicOpenAPI opens the raw spec, the docs landing page that
// exists to browse that spec must follow it. A public spec with a 401
// browse page is a contract split down the middle of one feature.
func TestPublicOpenAPIOpensDocsPage(t *testing.T) {
	checkOpenAPIDocsStatus(t, http.StatusOK, WithPublicOpenAPI())
}

// Without the public opt-in, the docs page and both spec paths stay
// auth-gated for anonymous callers.
func TestDocsPageGatedByDefault(t *testing.T) { checkOpenAPIDocsStatus(t, http.StatusUnauthorized) }

// The startup banner must not advertise "Swagger UI", the handler
// serves a static API-docs landing page, not Swagger.
func TestBannerSaysAPIDocsNotSwagger(t *testing.T) {
	banner := renderBanner(bareApp(), "127.0.0.1:8080", "tcp", true, true, "")
	wantNotContains(t, banner, "Swagger")
	wantContains(t, banner, "API docs")
}

// TestApp_RoutinesFS_RegistersAllDialects proves App.RoutinesFS parses the
// directory once and forwards each Routine to App.Routine (i.e. they show up
// in the plan App.Start builds).
func TestApp_RoutinesFS_RegistersAllDialects(t *testing.T) {
	fsys := fstest.MapFS{
		"db/routines/any.sql":        &fstest.MapFile{Data: []byte("CREATE VIEW any_v AS SELECT 1")},
		"db/routines/pg_only.pg.sql": &fstest.MapFile{Data: []byte("CREATE OR REPLACE FUNCTION pg_fn() RETURNS int AS $$ SELECT 1 $$ LANGUAGE sql")},
	}
	app := NewApp()
	app.RoutinesFS(fsys, "db/routines")
	names := make([]string, 0, len(app.migrationRoutines))
	for _, r := range app.migrationRoutines {
		names = append(names, r.Name)
		if r.Name == "pg_only" {
			checkEq(t, r.Dialect, migrate.DialectPostgres)
		}
	}
	wantTruef(t, len(names) == 2 && slices.Contains(names, "any") && slices.Contains(names, "pg_only"), "App.RoutinesFS registered %v", names)
}

// TestApp_RoutinesFS_PanicsOnEmptyDir proves the scream-on-misconfig contract:
// a path that resolves to no .sql files aborts App construction.
func TestApp_RoutinesFS_PanicsOnEmptyDir(t *testing.T) {
	fsys := fstest.MapFS{"db/routines/README.md": &fstest.MapFile{Data: []byte("nope")}}
	mustPanicContains(t, "db/routines", func() { NewApp().RoutinesFS(fsys, "db/routines") })
}

// TestApp_RoutinesFS_EndToEndOnSQLite proves the full boot path: load from FS,
// register, and AutoMigrate against a SQLite DB actually creates the routines.
// (App.Start is too heavy here, we mirror what Start does for routines.)
func TestApp_RoutinesFS_EndToEndOnSQLite(t *testing.T) {
	db := openTestDB(t, DialectSQLite)
	fsys := fstest.MapFS{"db/routines/v.sql": &fstest.MapFile{Data: []byte("DROP VIEW IF EXISTS v;\nCREATE VIEW v AS SELECT 1 AS x")}}
	app := NewApp(WithDB(db))
	app.RoutinesFS(fsys, "db/routines")
	wantEq(t, len(app.migrationRoutines), 1)
	mustf(t, migrate.AutoMigratePlanContext(context.Background(), db, migrate.Plan{Registry: app.Registry, Routines: app.migrationRoutines}), "AutoMigratePlanContext")
	wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM sqlite_master WHERE type='view' AND name='v'"), 1)
	wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM gofastr_routines WHERE name='v'"), 1)
}

func atomicTestApp(t *testing.T) *App {
	t.Helper()
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "app.db"))
	mustf(t, err, "open db")
	t.Cleanup(func() { db.Close() })
	return NewApp(WithDB(db))
}

func tryPostsEndpoints(app *App, eps ...entity.Endpoint) error {
	return app.TryEntity("posts", EntityConfig{Fields: titleCfg().Fields, Endpoints: eps})
}

func wantEntityRejected(t *testing.T, app *App, name string, err error) {
	t.Helper()
	wantErr(t, err)
	wantErr(t, err2(app.Registry.Get(name)), "rejected entity must not remain in the registry")
}

func wantRetryOK(t *testing.T, app *App, name string) {
	t.Helper()
	mustf(t, app.TryEntity(name, titleCfg()), "corrected retry must succeed")
}

// A rejected declaration must leave no registry entry, and the corrected
// retry must succeed, otherwise an agent authoring loop that does the
// right thing (check the error, fix the config, retry) is stuck: the
// poisoned name already owns the slot.
func TestFailedEntityRetryable(t *testing.T) {
	app := atomicTestApp(t)
	wantEntityRejected(t, app, "posts", app.TryEntity("posts", EntityConfig{Exposure: &ExposureConfig{MCP: true, CRUD: new(false)}, Fields: titleCfg().Fields}))
	mustf(t, app.TryEntity("posts", EntityConfig{Exposure: &ExposureConfig{MCP: true}, Fields: titleCfg().Fields}), "corrected retry must succeed")
}

// A rejected declaration must not leave any of its custom endpoint
// handlers mounted and callable.
func TestFailedEntityMountsNoRoutes(t *testing.T) {
	app := atomicTestApp(t)
	err := tryPostsEndpoints(app,
		entity.Endpoint{Method: "POST", Path: "/danger", Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })},
		entity.Endpoint{Method: "POST", Path: "/broken", MCP: true}, // MCPHandler missing
	)
	wantEntityRejected(t, app, "posts", err)
	wantStatus(t, serveReq(t, app.router, http.MethodPost, "/posts/danger", nil), http.StatusNotFound)
}

// A custom endpoint whose route is already taken must be rejected during
// validation, not by a panic inside the commit phase, by then the
// registry entry, CRUD routes and MCP tools have all been published, and
// the corrected retry then fails on the leaked state.
func TestEndpointRouteConflictIsAtomic(t *testing.T) {
	app := atomicTestApp(t)
	app.router.Post("/conflict", nopHTTP)
	wantEntityRejected(t, app, "posts", tryPostsEndpoints(app, entity.Endpoint{Method: "POST", Path: "/conflict", Handler: nopHTTP}))
	wantRetryOK(t, app, "posts")
}

// An endpoint that overlaps an existing route without sharing its shape
// (GET /stats/x/{id} beside GET /{kind}/x/summary: both match
// /stats/x/summary) is refused in validation too (2026-10-27 S7).
func TestEndpointOverlapIsAtomic(t *testing.T) {
	app := atomicTestApp(t)
	app.Router().HandleFunc("GET", "/{kind}/x/summary", nopHTTP)
	err := tryPostsEndpoints(app, entity.Endpoint{Method: "GET", Path: "/stats/x/{id}", Handler: nopHTTP})
	wantErrContains(t, err, "/{kind}/x/summary")
	wantEntityRejected(t, app, "posts", err)
	wantRetryOK(t, app, "posts")
}

// Two endpoints on one entity claiming the same route collide with each
// other. The second Handle panics mid-commit. Catch it in validation.
func TestDuplicateEndpointPathsRejected(t *testing.T) {
	app := atomicTestApp(t)
	dup := entity.Endpoint{Method: "POST", Path: "/dup", Handler: nopHTTP}
	wantEntityRejected(t, app, "posts", tryPostsEndpoints(app, dup, dup))
}

// A rejected declaration must not leave its CRUD MCP tools registered.
func TestFailedEntityRegistersNoTools(t *testing.T) {
	app := atomicTestApp(t)
	err := app.TryEntity("posts", EntityConfig{Exposure: &ExposureConfig{MCP: true}, Fields: titleCfg().Fields, Endpoints: []entity.Endpoint{{Method: "", Path: "/late-failure"}}})
	wantErr(t, err, "endpoint without method must be rejected")
	for _, tool := range app.MCP.ListTools() {
		wantFalsef(t, tool.Name == "posts_list" || tool.Name == "posts_create", "rejected entity's MCP tool %q remained registered", tool.Name)
	}
	wantErr(t, err2(app.MCP.CallTool(context.Background(), "posts_list", nil)), "rejected entity's MCP tool must not be callable")
}

// An endpoint can also collide with a CRUD route the SAME call is about to
// mount, "_batch" and "{id}" live under the entity's own mount path. The
// commit phase registers CRUD first and endpoints last, so this collision
// used to panic with the registry entry and every CRUD route already
// published, poisoning the name until restart.
func TestEndpointCollidesWithOwnCrudRoute(t *testing.T) {
	for _, tc := range []struct{ name, method, path string }{
		{"batch", "POST", "_batch"}, {"id", "PUT", "{id}"}, {"events", "GET", "_events"}, {"llm.md", "GET", "llm.md"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := atomicTestApp(t)
			err := tryPostsEndpoints(app, entity.Endpoint{Method: tc.method, Path: tc.path, Handler: nopHTTP})
			wantErrContains(t, err, "generated CRUD route")
			wantEntityRejected(t, app, "posts", err)
			wantRetryOK(t, app, "posts")
		})
	}
}

// A screen registered at a path auto-CRUD will claim must be caught before
// the commit phase, whatever the wildcard is NAMED: net/http's ServeMux
// conflicts on a pattern's shape, so a detail page at /posts/{slug}, the
// idiom the collision message itself suggests, clashes with the generated
// /posts/{id}. Catching it late left the registry entry and the first CRUD
// routes published, and the leaked routes then made the retry fail with a
// diagnostic pointing at a path the author never registered.
func TestEntityCollidesWithExistingScreenRoute(t *testing.T) {
	for _, tc := range []struct{ name, method, pattern string }{
		{"bare path", "GET", "/posts"}, {"differently named id wildcard", "GET", "/posts/{slug}"},
		{"batch", "POST", "/posts/_batch"}, {"events", "GET", "/posts/_events"}, {"llm.md", "GET", "/posts/llm.md"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := atomicTestApp(t)
			app.Router().HandleFunc(tc.method, tc.pattern, nopHTTP)
			wantEntityRejected(t, app, "posts", app.TryEntity("posts", titleCfg()))
			wantRetryOK(t, app, "articles")
		})
	}
}

// A method the CRUD mount does not claim on a path it does must NOT be
// rejected. POST /posts/{id} is free, and refusing it would be a false
// positive that blocks a legitimate route.
func TestEntityAllowsUnclaimedMethodOnClaimedPath(t *testing.T) {
	app := atomicTestApp(t)
	app.Router().HandleFunc("POST", "/posts/{id}", nopHTTP)
	mustf(t, app.TryEntity("posts", titleCfg()), "POST /posts/{id} is not claimed by the CRUD mount")
}

// ServeMux also refuses a pattern that overlaps a registered one without
// being equal to it: GET /{kind}/_events and the generated GET
// /posts/{id} both match /posts/_events and neither is more specific.
// The preflight compared shapes for equality only, so the mux panicked
// mid-commit with the registry entry and GET /posts already published,
// and the corrected retry under the same name failed (2026-10-27 S7).
func TestEntityOverlapsWildcardRoute(t *testing.T) {
	app := atomicTestApp(t)
	app.Router().HandleFunc("GET", "/{kind}/_events", nopHTTP)
	err := app.TryEntity("posts", titleCfg())
	wantErrContains(t, err, "/{kind}/_events")
	wantEntityRejected(t, app, "posts", err)
	for _, rt := range app.Router().Routes() {
		checkFalsef(t, strings.HasPrefix(rt.Pattern, "/posts"), "rejected entity left %s %s mounted", rt.Method, rt.Pattern)
	}
}

// The endpoint pre-flight compared raw pattern strings while the CRUD
// pre-flight normalized wildcard shape. ServeMux conflicts on SHAPE, so an
// endpoint at {slug} aliased the generated {id} (or an existing screen's
// wildcard) and slipped through validation, then panicked in the commit
// phase with the registry entry and CRUD routes already published.
func TestEndpointWildcardAliasIsRejected(t *testing.T) {
	t.Run("aliases the entity's own CRUD wildcard", func(t *testing.T) {
		app := atomicTestApp(t)
		wantEntityRejected(t, app, "widgets", app.TryEntity("widgets", EntityConfig{Fields: titleCfg().Fields, Endpoints: []entity.Endpoint{{Method: "GET", Path: "{slug}", Handler: nopHTTP}}}))
		wantRetryOK(t, app, "widgets")
	})
	t.Run("aliases an existing screen route", func(t *testing.T) {
		app := atomicTestApp(t)
		app.Router().HandleFunc("GET", "/widgets/{slug}", nopHTTP)
		wantEntityRejected(t, app, "widgets", app.TryEntity("widgets", EntityConfig{Exposure: &ExposureConfig{CRUD: new(false)}, Fields: titleCfg().Fields, Endpoints: []entity.Endpoint{{Method: "GET", Path: "{id}", Handler: nopHTTP}}}))
	})
}

func TestReadinessChecksHave5Seconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		app := NewApp()
		app.RegisterReadiness("stuck", func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() })
		_, readyz := app.healthHandlers()
		start := time.Now()
		checkStatus(t, serveReq(t, readyz, http.MethodGet, "/readyz", nil), http.StatusServiceUnavailable)
		checkEq(t, time.Since(start), 5*time.Second)
	})
}

// drainProgram stops an app that serves every interface. It is built and run
// because a test binary, and any app on a loopback address, drains for 0s.
const drainProgram = `package main

import (
	"context"

	"github.com/DonaldMurillo/gofastr/framework"
)

func main() {
	app := framework.NewApp()
	app.OnReady(func(string) { go func() { _ = app.Shutdown(context.Background()) }() })
	_ = app.Start("0.0.0.0:0")
}
`

func TestReadinessDrainIs5SecondsInProduction(t *testing.T) {
	dir := t.TempDir()
	src, bin := filepath.Join(dir, "main.go"), filepath.Join(dir, "app.exe")
	must(t, os.WriteFile(src, []byte(drainProgram), 0o600))
	out, err := exec.Command("go", "build", "-o", bin, src).CombinedOutput()
	mustf(t, err, "go build:\n%s", out)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin)
	cmd.Dir = dir
	cmd.Env = slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "GOFASTR_") })
	start := time.Now()
	out, err = cmd.CombinedOutput()
	took := time.Since(start)
	mustf(t, err, "the app failed:\n%s", out)
	wantContains(t, string(out), "readiness draining")
	checkFalsef(t, took < 5*time.Second || !strings.Contains(string(out), `"configured":"5s"`), "the app stopped after %v, want a 5s drain:\n%s", took, out)
}

func TestShutdownHas15Seconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		app := NewApp()
		checkEq(t, app.signalShutdownTimeout(), 15*time.Second)
		app.Lifecycle().PrependDrainer(lifecycle.DrainFunc(func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }))
		start := time.Now()
		checkErrIs(t, app.runStopHooks(t.Context()), context.DeadlineExceeded)
		checkEq(t, time.Since(start), 15*time.Second)
	})
}

func TestRetentionIsSweptHourly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		app, db := newIdentityEraseApp(t)
		defer db.Close()
		seed := func(user string) { seedRetention(t, db, "", user, "s", user+"@x.test", time.Now().Add(-time.Hour)) }
		held := func(user string) bool { return countWhere(t, db, eraseIdentitiesTable, "user_id", user) != 0 }
		seed("at-start")
		ctx, cancel := context.WithCancel(t.Context())
		app.startRetentionSweep(ctx)
		defer func() { cancel(); <-app.retentionSweepDone }()
		time.Sleep(time.Second)
		checkFalse(t, held("at-start"), "the sweep at startup left an expired row")
		seed("later")
		time.Sleep(time.Hour - 2*time.Second)
		checkTrue(t, held("later"), "a row was swept before the hour was up")
		time.Sleep(2 * time.Second)
		checkFalse(t, held("later"), "the hourly sweep left an expired row")
	})
}

// pageSpy is the database's own driver, recording the last argument of every
// paged read of tags: its LIMIT.
type pageSpy struct {
	sqlite driver.Driver
	limits []any
}
type pageSpyConn struct {
	driver.Conn
	spy *pageSpy
}

func (s *pageSpy) Connect(context.Context) (driver.Conn, error) {
	c, err := s.sqlite.Open(":memory:")
	return pageSpyConn{c, s}, err
}
func (s *pageSpy) Driver() driver.Driver { return s.sqlite }
func (c pageSpyConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(q, "tags") && strings.Contains(q, " LIMIT $") {
		c.spy.limits = append(c.spy.limits, args[len(args)-1].Value)
	}
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, q, args)
}

func TestExportReads1000RowsAPage(t *testing.T) {
	spy := &pageSpy{sqlite: openSQLiteMem(t).Driver()}
	db := sql.OpenDB(spy)
	db.SetMaxOpenConns(1)
	defer db.Close()
	app := newExportTestAppOn(t, db)
	execSQL(t, db, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 1001)
		INSERT INTO tags (id, name, created_at, updated_at)
		SELECT 'g'||i, 'go', '2024-02-01T00:00:00.000000Z', '2024-02-01T00:00:00.000000Z' FROM n`)
	for _, opts := range [][]ExportOption{nil, {WithExportPageSize(0)}} {
		spy.limits = nil
		must(t, app.ExportData(t.Context(), t.TempDir(), opts...))
		checkTruef(t, slices.Equal(spy.limits, []any{int64(1000), int64(1000)}), "1,001 rows read with limits %v", spy.limits)
	}
}

func decodeDataMap(t *testing.T, resp *TestResponse) map[string]any {
	t.Helper()
	var got struct {
		Data map[string]any `json:"data"`
	}
	must(t, resp.JSON(&got))
	return got.Data
}

// AppConfig.JSONCase is the app-wide wire casing (entity-declarations.md,
// "Column naming"). wireCrudHandler assigned the field after
// crud.NewCrudHandler had already built its wire-key snapshot under the
// default camel case, and the snapshot never looked at JSONCase again, so
// a snake_case app answered camelCase on every App.Entity and App.View
// route.
func TestAppJSONCaseSnakeReachesEntityRoutes(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := NewApp(WithConfig(AppConfig{JSONCase: CaseSnake}), WithDB(db))
		app.Entity("widgets", EntityConfig{Table: "widgets", Fields: []schema.Field{{Name: "display_name", Type: schema.String, Required: true}}})
		mustAutoMigrate(t, db, app)
		created := harnessAs(t, app, "u1").Post("/widgets", map[string]any{"display_name": "w"})
		created.AssertStatus(t, http.StatusCreated)
		data := decodeDataMap(t, created)
		checkMapKey(t, data, "display_name")
		checkMapKey(t, data, "created_at")
		checkNoMapKey(t, data, "displayName")
	})
}

// AppConfig.JSONCase = snake_case is the documented switch for a
// snake_case wire format (entity-declarations.md, auth.md). App wired it
// by assigning CrudHandler.JSONCase after NewCrudHandler had already
// keyed its field cache in camelCase, so every auto-CRUD route kept
// answering `authorName`; and the OpenAPI document assumed camelCase
// outright. A client built from either contract read nothing back.
//
// The property: under snake_case, the keys a route answers with are the
// keys the spec's component and request bodies name, on both dialects.
func TestSnakeCaseAppAnswersAndDocumentsSnakeKeys(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := NewApp(WithConfig(AppConfig{JSONCase: crud.CaseSnake}), WithDB(db), WithPublicOpenAPI())
		app.Entity("jc_orders", EntityConfig{Table: "jc_orders", Fields: []schema.Field{{Name: "author_name", Type: schema.String, Required: true}, {Name: "unit_count", Type: schema.Int}}, Exposure: &ExposureConfig{Public: true}})
		app, cleanup := startApp(t, app)
		defer cleanup()
		ta := harnessAs(t, app, "u1")
		defer ta.Close()
		created := ta.Post("/jc_orders", map[string]any{"author_name": "Ada", "unit_count": 3})
		created.AssertStatus(t, http.StatusCreated)
		data := decodeDataMap(t, created)
		for _, k := range []string{"author_name", "unit_count", "created_at"} {
			checkMapKey(t, data, k)
		}
		for _, k := range []string{"authorName", "unitCount", "createdAt"} {
			checkNoMapKey(t, data, k)
		}
		doc := decodeJSON[map[string]any](t, serveReq(t, app.router, http.MethodGet, "/openapi.json", nil))
		comp := doc["components"].(map[string]any)["schemas"].(map[string]any)["jc_orders"].(map[string]any)
		specKeys := slices.Sorted(maps.Keys(comp["properties"].(map[string]any)))
		wireKeys := slices.Sorted(maps.Keys(data))
		checkTruef(t, slices.Equal(specKeys, wireKeys), "spec component names %v, the route answers %v", specKeys, wireKeys)
		checkTruef(t, schemaAccepts(t, doc, comp, data), "spec component refuses the row the route returned: %v", data)
		reqSchema := doc["paths"].(map[string]any)["/jc_orders"].(map[string]any)["post"].(map[string]any)["requestBody"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
		req, _ := reqSchema["required"].([]any)
		checkTruef(t, slices.Contains(req, any("author_name")), "create body requires %v, want author_name", req)
		list := ta.Get("/jc_orders")
		list.AssertStatus(t, http.StatusOK)
		checkContains(t, list.Body(), `"author_name":"Ada"`)
		checkNotContains(t, list.Body(), "authorName")
	})
}

// NewApp gives WithDB's database to the entity registry, so an entity
// registered without a DB of its own uses the app's.
func TestNewAppGivesTheRegistryItsDB(t *testing.T) {
	db := sqliteFileDB(t)
	wantEq(t, bareApp(WithDB(db)).Registry.db, db)
	wantTrue(t, bareApp().Registry.db == nil, "Registry.db without WithDB should be nil")
}

// bootScreen satisfies strict mode's per-screen checks.
type bootScreen struct{}

func (bootScreen) Render() render.HTML                      { return render.HTML("<main>ok</main>") }
func (bootScreen) ScreenTitle(context.Context) string       { return "Boot" }
func (bootScreen) ScreenDescription(context.Context) string { return "A boot test screen." }

func strictHost(layoutName, navHTML string) *uihost.UIHost {
	site := coreapp.NewApp("demo")
	site.Register("/", &bootScreen{}, nil)
	site.SetDefaultLayout(sidebarLayout(layoutName, coreapp.NewStaticComponent(render.HTML(navHTML))))
	return uihost.New(site,
		uihost.WithStrict(), uihost.WithDescription("A demo app."), uihost.WithFavicon("/static/favicon.svg"),
		uihost.WithSitemap(uihost.SitemapConfig{BaseURL: "https://example.com"}), uihost.WithRobots(uihost.RobotsConfig{}),
	)
}

// A chrome link to a route the app registers AFTER the host's Mount (a
// battery's Init) must not fail strict boot: the route exists and serves
// by the time the app takes traffic, which is the moment the check runs.
func TestStrictLinksAcceptRoutesRegisteredAfterMount(t *testing.T) {
	fwApp := bareApp().Mount(strictHost("app", `<nav><a href="/admin">Back office</a></nav>`))
	fwApp.RegisterBattery(&stubPlugin{
		name: "back-office",
		initFn: func(a *App) error {
			a.Router().GetFunc("/admin", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, "back office")
			})
			return nil
		},
	})
	addr, done := startForTest(t, fwApp)
	defer stopForTest(t, fwApp, done)
	code, body := getStatus(t, addr, "/admin")
	wantEq(t, code, http.StatusOK)
	wantContains(t, body, "back office")
}

// The other edge of the same coin: moving the link check later must not
// disable it. A chrome link to a path NOTHING serves (no screen, no
// route, no battery) must still refuse the boot, at the App.Start level
// where the check now lives. OnReady fires only if the check was
// skipped entirely (a regression would otherwise hang this test on a
// serving app), and shuts the app down so the failure is an assertion,
// not a timeout.
func TestStrictLinksRefuseBootOnGenuinelyMissingRoute(t *testing.T) {
	fwApp := bareApp().Mount(strictHost("marketing", `<nav><a href="/gone">Gone</a></nav>`))
	fwApp.OnReady(func(string) { _ = shutdownWithTimeout(fwApp, 3*time.Second) })
	mustPanicContains(t, `"/gone"`, func() { _ = fwApp.Start("127.0.0.1:0") })
}

func badTenantCfg() EntityConfig {
	return EntityConfig{Scope: &entity.ScopeConfig{MultiTenant: true, TenantField: "bad field; DROP TABLE"}, Pagination: &entity.PaginationConfig{}, Fields: titleCfg().Fields}
}

// TestTryEntity_ReturnsErrorOnBadConfig confirms TryEntity converts a
// misconfiguration into an error rather than crashing the process, the
// property an agent-driven authoring loop needs. An invalid TenantField makes
// the underlying Define panic; TryEntity must recover it.
func TestTryEntity_ReturnsErrorOnBadConfig(t *testing.T) {
	wantErrContains(t, NewApp().TryEntity("posts", badTenantCfg()), "posts")
}

// TestTryEntity_OKOnGoodConfig confirms the happy path returns nil and
// registers the entity.
func TestTryEntity_OKOnGoodConfig(t *testing.T) {
	app := NewApp()
	mustf(t, app.TryEntity("posts", titleCfg()), "TryEntity good config")
	wantNoErrf(t, err2(app.Registry.Get("posts")), "entity not registered")
}

// TestEntity_StillPanicsOnBadConfig confirms the convenience Entity wrapper
// preserves its fail-fast panic contract.
func TestEntity_StillPanicsOnBadConfig(t *testing.T) {
	mustPanic(t, func() { NewApp().Entity("posts", badTenantCfg()) })
}

func TestNewUIHostAppMountsHost(t *testing.T) {
	mounted := false
	app := NewUIHostApp(&stubMount{mountFn: func(*router.Router) { mounted = true }}, WithConfig(AppConfig{Name: "t"}))
	wantFalse(t, app == nil, "NewUIHostApp returned nil")
	wantTrue(t, mounted, "NewUIHostApp should Mount the host")
	checkEq(t, app.Config.Name, "t")
}

// A copy registered by its unmounted.gen.go shows on the App and through
// app_unmounted.
func TestAppUnmountedListsRegisteredCopies(t *testing.T) {
	cp := unmounted.Copy{Source: "github.com/DonaldMurillo/gofastr/battery/fixture-unmounted", Version: "v0.91.0", Path: "example.com/app/unmounted/battery/fixture-unmounted"}
	unmounted.Register(cp)
	app := NewApp(WithMCPIntrospection())
	mustInit(t, app)
	wantTruef(t, slices.Contains(app.Unmounted(), cp), "App.Unmounted() = %+v, missing %+v", app.Unmounted(), cp)
	res, err := app.MCP.CallTool(context.Background(), "app_unmounted", map[string]any{})
	mustf(t, err, "CallTool")
	m, _ := res.(map[string]any)
	copies, _ := m["unmounted"].([]unmounted.Copy)
	wantTruef(t, slices.Contains(copies, cp) && m["count"] == len(copies), "app_unmounted = %#v", res)
}

func warnBuffer() (*bytes.Buffer, *slog.Logger) {
	var buf bytes.Buffer
	return &buf, slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))
}

func withConfigLog(opts ...AppOption) (*App, string) {
	buf, logger := warnBuffer()
	return NewApp(append([]AppOption{WithLogger(logger)}, opts...)...), buf.String()
}

func TestWithConfigWarnsNamingDiscardedFields(t *testing.T) {
	_, log := withConfigLog(WithPublicOpenAPI(), WithAPIPrefix("/api"), WithConfig(AppConfig{Name: "app"}))
	checkContains(t, log, "PublicOpenAPI")
	checkContains(t, log, "APIPrefix")
}

func TestWithConfigFirstStaysSilent(t *testing.T) {
	_, log := withConfigLog(WithConfig(AppConfig{Name: "app"}), WithPublicOpenAPI())
	checkNotContains(t, log, "WithConfig")
}

// The JSONCase default NewApp seeds before options run is not "an earlier
// option"; every plain WithConfig call replaces it and must not warn.
func TestWithConfigAloneStaysSilent(t *testing.T) {
	_, log := withConfigLog(WithConfig(AppConfig{Name: "app"}))
	checkNotContains(t, log, "WithConfig")
}

// A later option that re-sets the field means nothing was ultimately lost;
// the warning is filtered against the FINAL config, not the mid-apply state.
func TestWithConfigSilentWhenLaterOptionRestoresField(t *testing.T) {
	app, log := withConfigLog(WithAPIPrefix("/api"), WithConfig(AppConfig{Name: "app"}), WithAPIPrefix("/api"))
	checkNotContains(t, log, "APIPrefix")
	checkEq(t, app.Config.APIPrefix, "/api")
}

// WithConfig replaces the whole AppConfig. An earlier granular option's field
// does NOT survive a later WithConfig: fields WithConfig leaves at the zero
// value become the zero value, not "keep whatever a prior option set".
func TestWithConfigReplacesWholeStruct(t *testing.T) {
	app := NewApp(WithAPIPrefix("/api"), WithPublicOpenAPI(), WithConfig(AppConfig{Name: "x"}))
	wantEq(t, app.Config.Name, "x")
	wantEq(t, app.Config.APIPrefix, "")
	wantFalse(t, app.Config.PublicOpenAPI, "WithConfig must replace the struct, not merge")
}

// Option-order: a granular setter placed AFTER WithConfig overrides the field
// it sets. This is the replacement-contract corollary, later options win.
func TestWithConfigGranularSetterAfterWins(t *testing.T) {
	app := NewApp(WithConfig(AppConfig{Name: "x"}), WithAPIPrefix("/api"), WithPublicOpenAPI())
	wantEq(t, app.Config.Name, "x")
	wantEq(t, app.Config.APIPrefix, "/api")
	wantTrue(t, app.Config.PublicOpenAPI, "a granular setter after WithConfig must win")
}

// WithConfig carrying every field lands every field verbatim (no per-field
// allow-list to forget when AppConfig grows). A future field that WithConfig
// silently dropped would fail here.
func TestWithConfigCopiesEveryField(t *testing.T) {
	cfg := AppConfig{
		Name: "every", JSONCase: CaseSnake, DebugEndpoints: true, NoLLMMD: true,
		PublicOpenAPI: true, APIPrefix: "/api", BaseURL: "https://base.example",
		TrustedProxies: []string{"10.0.0.0/8"}, RequestTimeout: 7,
		DisableRequestTimeout: true, ShutdownTimeout: 9, DisableSignalHandling: true,
	}
	wantTrue(t, reflect.DeepEqual(NewApp(WithConfig(cfg)).Config, cfg), "WithConfig did not copy AppConfig verbatim")
}

// A server wrapper stands in front of the setup wizard, which Start
// serves in the router's place and router middleware never sees.
func TestWrapServerCoversSetupWizard(t *testing.T) {
	clearSetupEnv(t)
	app := bareApp(WithSetup(&mockSetupRunnerSwappable{incomplete: true}))
	app.WrapServer(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Pass") == "" {
				http.Error(w, "gated", http.StatusTeapot)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	addr, _ := startOnRandomPort(t, app)
	wantEq(t, getCode(t, addr, "/setup"), http.StatusTeapot)
	code, _ := doGetWithHeaders(t, "http://"+addr+"/setup", map[string]string{"X-Pass": "1"})
	wantEq(t, code, http.StatusOK)
}

// The first wrapper registered is the outermost.
func TestWrapServerOrder(t *testing.T) {
	t.Setenv("GOFASTR_ROLE", "")
	app := bareApp()
	var order []string
	mark := func(name string) func(http.Handler) http.Handler {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { order = append(order, name); next.ServeHTTP(w, r) })
		}
	}
	app.WrapServer(mark("outer")).WrapServer(mark("inner"))
	addr, _ := startOnRandomPort(t, app)
	getCode(t, addr, "/healthz")
	wantTruef(t, slices.Equal(order, []string{"outer", "inner"}), "wrapper order = %v; want [outer inner]", order)
}

// A wrapper added once the server exists could never run, so it panics
// instead of being accepted and ignored.
func TestWrapServerAfterStartPanics(t *testing.T) {
	t.Setenv("GOFASTR_ROLE", "")
	app := bareApp()
	startOnRandomPort(t, app)
	mustPanic(t, func() { app.WrapServer(func(h http.Handler) http.Handler { return h }) })
}

// Shutdown clears the server; a wrapper added then could still never
// run, so it panics too.
func TestWrapServerAfterShutdownPanics(t *testing.T) {
	t.Setenv("GOFASTR_ROLE", "")
	app := bareApp()
	_, stop := startOnRandomPort(t, app)
	stop()
	mustPanic(t, func() { app.WrapServer(func(h http.Handler) http.Handler { return h }) })
}

func TestAppWithStrictInput(t *testing.T) {
	titled := func(table string) EntityConfig {
		return EntityConfig{
			Table:    table,
			Fields:   []schema.Field{{Name: "title", Type: schema.String, Required: true}},
			Exposure: &ExposureConfig{Public: true},
		}
	}
	t.Run("App-wide WithStrictInput", func(t *testing.T) {
		app, db := newSQLiteApp(t, WithStrictInput())
		app.Entity("posts", titled("posts"))
		app.GroupEntity(app.Group("/v2"), "notes", titled("notes"))
		mustAutoMigrate(t, db, app)
		for _, path := range []string{"/posts", "/v2/notes"} {
			wantStatus(t, serveReq(t, app.Router(), http.MethodPost, path, `{"title":"ok","titel":"typo"}`, withJSON()), http.StatusBadRequest)
			wantStatus(t, serveReq(t, app.Router(), http.MethodGet, path+"?page=0", nil), http.StatusBadRequest)
			wantStatus(t, serveReq(t, app.Router(), http.MethodPost, path, `{"title":"ok"}`, withJSON()), http.StatusCreated)
		}
	})
	t.Run("Per-entity StrictInput leaves sibling lenient", func(t *testing.T) {
		decl := unmarshalJSON[entity.EntityDeclaration](t, []byte(`{
			"name": "strict_items",
			"strict_input": true,
			"fields": [{"name": "title", "type": "string", "required": true}],
			"exposure": {"public": true}
		}`))
		strictCfg, err := decl.Config()
		must(t, err)
		app, db := newSQLiteApp(t)
		app.Entity("strict_items", strictCfg)
		app.Entity("lenient_items", titled("lenient_items"))
		mustAutoMigrate(t, db, app)
		wantStatus(t, serveReq(t, app.Router(), http.MethodPost, "/strict_items", `{"title":"ok","extra":"bad"}`, withJSON()), http.StatusBadRequest)
		wantStatus(t, serveReq(t, app.Router(), http.MethodPost, "/lenient_items", `{"title":"ok","extra":"ignored"}`, withJSON()), http.StatusCreated)
	})
}
