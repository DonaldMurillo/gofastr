package framework

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/dsl"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/internal/sqlcount"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	sqlite3 "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

// Thin shims keeping the original package-private testdb helper names.
var Dialects = testdb.Dialects

func openTestDB(t *testing.T, dialect Dialect) *sql.DB { return testdb.Open(t, dialect) }
func forEachDialect(t *testing.T, fn func(t *testing.T, db *sql.DB, dialect Dialect)) {
	testdb.ForEachDialect(t, fn)
}
func newSchemaName(t *testing.T) string    { return testdb.NewSchemaName(t) }
func resolvePostgresOnce() (string, error) { return testdb.ResolvePostgresOnce() }
func waitPGReady(db *sql.DB) error         { return testdb.WaitPGReady(db) }
func redactDSN(dsn string) string          { return testdb.RedactDSN(dsn) }

// --- Standalone assertion & error helpers (single-purpose, zero mode flags) ---

func must(t testing.TB, err error, msg ...any) {
	t.Helper()
	if err != nil {
		if len(msg) > 0 {
			t.Fatalf("%s: %v", fmt.Sprint(msg...), err)
		}
		t.Fatal(err)
	}
}

func mustf(t testing.TB, err error, format string, args ...any) {
	t.Helper()
	if err != nil {
		t.Fatalf(format+": %v", append(args, err)...)
	}
}

func wantNoErr(t testing.TB, err error, msg ...any) {
	t.Helper()
	if err != nil {
		if len(msg) > 0 {
			t.Errorf("%s: %v", fmt.Sprint(msg...), err)
			return
		}
		t.Error(err)
	}
}

func wantNoErrf(t testing.TB, err error, format string, args ...any) {
	t.Helper()
	if err != nil {
		t.Errorf(format+": %v", append(args, err)...)
	}
}

func wantErr(t testing.TB, err error, msg ...any) {
	t.Helper()
	if err == nil {
		if len(msg) > 0 {
			t.Fatal(msg...)
		}
		t.Fatal("expected error, got nil")
	}
}

func wantErrf(t testing.TB, err error, format string, args ...any) {
	t.Helper()
	if err == nil {
		t.Fatalf(format, args...)
	}
}

func err2[T any](_ T, err error) error         { return err }
func err3[A, B any](_ A, _ B, err error) error { return err }

func checkErr(t testing.TB, err error, msg ...any) {
	t.Helper()
	if err == nil {
		if len(msg) > 0 {
			t.Error(msg...)
			return
		}
		t.Error("expected error, got nil")
	}
}

func checkErrf(t testing.TB, err error, format string, args ...any) {
	t.Helper()
	if err == nil {
		t.Errorf(format, args...)
	}
}

func wantErrIs(t testing.TB, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("got err %v, want %v", err, target)
	}
}

func checkErrIs(t testing.TB, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Errorf("got err %v, want %v", err, target)
	}
}

func wantErrContains(t testing.TB, err error, sub string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error containing %q, got nil", sub)
	}
	if !strings.Contains(err.Error(), sub) {
		t.Fatalf("error %q does not contain %q", err.Error(), sub)
	}
}

func checkErrContains(t testing.TB, err error, sub string) {
	t.Helper()
	if err == nil {
		t.Errorf("expected error containing %q, got nil", sub)
		return
	}
	if !strings.Contains(err.Error(), sub) {
		t.Errorf("error %q does not contain %q", err.Error(), sub)
	}
}

func wantTrue(t testing.TB, ok bool, msg ...any) {
	t.Helper()
	if !ok {
		if len(msg) > 0 {
			t.Fatal(msg...)
		}
		t.Fatal("expected condition to be true")
	}
}

func wantFalse(t testing.TB, cond bool, msg ...any) {
	t.Helper()
	if cond {
		if len(msg) > 0 {
			t.Fatal(msg...)
		}
		t.Fatal("expected condition to be false")
	}
}

func wantTruef(t testing.TB, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

func wantFalsef(t testing.TB, cond bool, format string, args ...any) {
	t.Helper()
	if cond {
		t.Fatalf(format, args...)
	}
}

func checkTrue(t testing.TB, ok bool, msg ...any) {
	t.Helper()
	if !ok {
		if len(msg) > 0 {
			t.Error(msg...)
			return
		}
		t.Error("expected condition to be true")
	}
}

func checkFalse(t testing.TB, cond bool, msg ...any) {
	t.Helper()
	if cond {
		if len(msg) > 0 {
			t.Error(msg...)
			return
		}
		t.Error("expected condition to be false")
	}
}

func checkTruef(t testing.TB, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Errorf(format, args...)
	}
}

func checkFalsef(t testing.TB, cond bool, format string, args ...any) {
	t.Helper()
	if cond {
		t.Errorf(format, args...)
	}
}

func wantEq[T comparable](t testing.TB, got, want T, label ...string) {
	t.Helper()
	if got != want {
		if len(label) > 0 {
			t.Fatalf("%s: got %v, want %v", label[0], got, want)
		}
		t.Fatalf("got %v, want %v", got, want)
	}
}

func checkEq[T comparable](t testing.TB, got, want T, label ...string) {
	t.Helper()
	if got != want {
		if len(label) > 0 {
			t.Errorf("%s: got %v, want %v", label[0], got, want)
			return
		}
		t.Errorf("got %v, want %v", got, want)
	}
}

func wantAnyEq(t testing.TB, got, want any) {
	t.Helper()
	if got != want {
		t.Fatalf("got %v (%T), want %v (%T)", got, got, want, want)
	}
}

func checkAnyEq(t testing.TB, got, want any) {
	t.Helper()
	if got != want {
		t.Errorf("got %v (%T), want %v (%T)", got, got, want, want)
	}
}

func wantMapKey[K comparable, V any](t testing.TB, m map[K]V, k K) {
	t.Helper()
	if _, ok := m[k]; !ok {
		t.Fatalf("missing key %v in %v", k, m)
	}
}

func wantNoMapKey[K comparable, V any](t testing.TB, m map[K]V, k K) {
	t.Helper()
	if _, ok := m[k]; ok {
		t.Fatalf("unexpected key %v in %v", k, m)
	}
}

func checkMapKey[K comparable, V any](t testing.TB, m map[K]V, k K) {
	t.Helper()
	if _, ok := m[k]; !ok {
		t.Errorf("missing key %v in %v", k, m)
	}
}

func checkNoMapKey[K comparable, V any](t testing.TB, m map[K]V, k K) {
	t.Helper()
	if _, ok := m[k]; ok {
		t.Errorf("unexpected key %v in %v", k, m)
	}
}

func wantNeq[T comparable](t testing.TB, got, notWant T, label ...string) {
	t.Helper()
	if got == notWant {
		if len(label) > 0 {
			t.Fatalf("%s: unexpectedly equal to %v", label[0], notWant)
		}
		t.Fatalf("unexpectedly equal to %v", notWant)
	}
}

func wantContains(t testing.TB, got, sub string, label ...string) {
	t.Helper()
	if !strings.Contains(got, sub) {
		if len(label) > 0 {
			t.Fatalf("%s: %q does not contain %q", label[0], got, sub)
		}
		t.Fatalf("%q does not contain %q", got, sub)
	}
}

func wantNotContains(t testing.TB, got, sub string, label ...string) {
	t.Helper()
	if strings.Contains(got, sub) {
		if len(label) > 0 {
			t.Fatalf("%s: %q unexpectedly contains %q", label[0], got, sub)
		}
		t.Fatalf("%q unexpectedly contains %q", got, sub)
	}
}

func checkContains(t testing.TB, got, sub string, label ...string) {
	t.Helper()
	if !strings.Contains(got, sub) {
		if len(label) > 0 {
			t.Errorf("%s: %q does not contain %q", label[0], got, sub)
			return
		}
		t.Errorf("%q does not contain %q", got, sub)
	}
}

func checkNotContains(t testing.TB, got, sub string, label ...string) {
	t.Helper()
	if strings.Contains(got, sub) {
		if len(label) > 0 {
			t.Errorf("%s: %q unexpectedly contains %q", label[0], got, sub)
			return
		}
		t.Errorf("%q unexpectedly contains %q", got, sub)
	}
}

func wantStatus(t testing.TB, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d; body = %s", rec.Code, want, rec.Body.String())
	}
}

func checkStatus(t testing.TB, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Errorf("status = %d, want %d; body = %s", rec.Code, want, rec.Body.String())
	}
}

func mustPanic(t testing.TB, fn func()) (recovered any) {
	t.Helper()
	defer func() {
		if recovered = recover(); recovered == nil {
			t.Fatal("expected panic, got none")
		}
	}()
	fn()
	return nil
}

func mustPanicContains(t testing.TB, sub string, fn func()) {
	t.Helper()
	r := mustPanic(t, fn)
	wantContains(t, fmt.Sprint(r), sub, "panic")
}

// --- HTTP, JSON, SQL, App & MCP testkit helpers ---

type reqOpt func(*http.Request)

func withHeader(k, v string) reqOpt { return func(r *http.Request) { r.Header.Set(k, v) } }
func withJSON() reqOpt              { return withHeader("Content-Type", "application/json") }
func withReqCtx(ctx context.Context) reqOpt {
	return func(r *http.Request) { *r = *r.WithContext(ctx) }
}
func withCtx(fn func(context.Context) context.Context) reqOpt {
	return func(r *http.Request) { *r = *r.WithContext(fn(r.Context())) }
}

func serveReq(t testing.TB, h http.Handler, method, path string, body any, opts ...reqOpt) *httptest.ResponseRecorder {
	t.Helper()
	var rd io.Reader
	var jsonCT bool
	switch v := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(v)
	case []byte:
		rd = bytes.NewReader(v)
	case io.Reader:
		rd = v
	default:
		b, err := json.Marshal(v)
		mustf(t, err, "marshal request body")
		rd, jsonCT = bytes.NewReader(b), true
	}
	req := httptest.NewRequest(method, path, rd)
	if jsonCT {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, opt := range opts {
		opt(req)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decodeJSON[T any](t testing.TB, rec *httptest.ResponseRecorder) T {
	t.Helper()
	return unmarshalJSON[T](t, rec.Body.Bytes())
}

func unmarshalJSON[T any](t testing.TB, data []byte) T {
	t.Helper()
	var v T
	mustf(t, json.Unmarshal(data, &v), "decode JSON (%s)", string(data))
	return v
}

func mustMarshalJSON(t testing.TB, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	mustf(t, err, "marshal JSON")
	return b
}

func newSQLApp(t testing.TB, db *sql.DB, opts ...AppOption) *App {
	t.Helper()
	return NewApp(append([]AppOption{WithDB(db)}, opts...)...)
}

func newSQLiteApp(t *testing.T, opts ...AppOption) (*App, *sql.DB) {
	t.Helper()
	db := openTestDB(t, DialectSQLite)
	return newSQLApp(t, db, opts...), db
}

func harnessAs(t *testing.T, app *App, userID string) *TestApp {
	t.Helper()
	return TestHarness(t, app).AsUser(struct{ ID string }{ID: userID})
}

func mustInit(t testing.TB, app *App) {
	t.Helper()
	mustf(t, app.InitPlugins(), "InitPlugins")
}

func mustMigrate(t testing.TB, app *App) {
	t.Helper()
	mustf(t, migrate.AutoMigratePlanContext(context.Background(), app.DB, app.MigrationPlan()), "AutoMigratePlan")
}

func mustAutoMigrate(t testing.TB, db *sql.DB, app *App) {
	t.Helper()
	mustf(t, AutoMigrate(db, app.Registry), "AutoMigrate")
}

func execSQL(t testing.TB, db *sql.DB, stmts ...string) {
	t.Helper()
	for _, stmt := range stmts {
		_, err := db.Exec(stmt)
		mustf(t, err, "exec %q", stmt)
	}
}

func queryInt(t testing.TB, db *sql.DB, q string, args ...any) int {
	t.Helper()
	var n int
	mustf(t, db.QueryRow(q, args...).Scan(&n), "queryInt %q", q)
	return n
}

func wantTableIDs(t testing.TB, db *sql.DB, table string, want ...string) {
	t.Helper()
	rows, err := db.Query("SELECT id FROM " + qident(table) + " ORDER BY id")
	mustf(t, err, "select ids from %s", table)
	defer rows.Close()
	var got []string
	for rows.Next() {
		var id string
		must(t, rows.Scan(&id))
		got = append(got, id)
	}
	must(t, rows.Err())
	if !slices.Equal(got, want) {
		t.Fatalf("%s ids = %v, want %v", table, got, want)
	}
}

func callMCP(t testing.TB, app *App, name string, args map[string]any) mcp.Response {
	t.Helper()
	return callMCPAs(t, app, handler.SetUser(context.Background(), stubUser{ID: "u1"}), name, args)
}

func callMCPAs(t testing.TB, app *App, ctx context.Context, name string, args map[string]any) mcp.Response {
	t.Helper()
	raw := mustMarshalJSON(t, map[string]any{"name": name, "arguments": args})
	return app.MCP.HandleRequest(ctx, mcp.Request{JSONRPC: "2.0", ID: 1, Method: "tools/call", Params: raw})
}

// --- Shared mock/stub types ---

type stubUser struct {
	ID    string
	Roles []string
}

func (u stubUser) UserID() string      { return u.ID }
func (u stubUser) UserRoles() []string { return u.Roles }

type stubPlugin struct {
	name     string
	initFn   func(*App) error
	reserved []string
}

func (p *stubPlugin) Name() string { return p.name }
func (p *stubPlugin) Init(a *App) error {
	if p.initFn != nil {
		return p.initFn(a)
	}
	return nil
}
func (p *stubPlugin) ReservedEmbedPrefixes() []string { return p.reserved }

type stubBattery struct {
	name     string
	initFn   func(*App) error
	startFn  func(context.Context) error
	stopFn   func(context.Context) error
	reserved []string
}

func (b *stubBattery) Name() string { return b.name }
func (b *stubBattery) Init(a *App) error {
	if b.initFn != nil {
		return b.initFn(a)
	}
	return nil
}
func (b *stubBattery) Start(ctx context.Context) error {
	if b.startFn != nil {
		return b.startFn(ctx)
	}
	return nil
}
func (b *stubBattery) Stop(ctx context.Context) error {
	if b.stopFn != nil {
		return b.stopFn(ctx)
	}
	return nil
}
func (b *stubBattery) ReservedEmbedPrefixes() []string { return b.reserved }

type stubMount struct {
	mountFn  func(*router.Router)
	patterns []string
	reserved []string
}

func (m *stubMount) Mount(r *router.Router) {
	if m.mountFn != nil {
		m.mountFn(r)
	}
}
func (m *stubMount) RoutePatterns() []string         { return m.patterns }
func (m *stubMount) ReservedEmbedPrefixes() []string { return m.reserved }

var txBoom = errors.New("boom")

func txQueryCols(t testing.TB, dbc *sql.DB, q string) []string {
	t.Helper()
	rows, err := dbc.Query(q)
	mustf(t, err, "query %q", q)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		mustf(t, rows.Scan(&s), "scan")
		out = append(out, s)
	}
	mustf(t, rows.Err(), "rows")
	return out
}

func txPostsCount(t *testing.T, dbc *sql.DB) int {
	t.Helper()
	return queryInt(t, dbc, "SELECT COUNT(*) FROM posts")
}
func txSeedPost(t *testing.T, dbc *sql.DB, id, title string) {
	t.Helper()
	migExec(t, dbc, "INSERT INTO posts(id, title, body) VALUES ($1, $2, $3)", id, title, "")
}
func txFailHook(app *App, ev hook.HookType, err error) {
	app.HookRegistry("posts").RegisterHook(ev, func(context.Context, any) error { return err })
}
func txList5(t *testing.T, ch *crud.CrudHandler) {
	t.Helper()
	must(t, err2(ch.ListAll(context.Background(), crud.ListOptions{Limit: 5})))
}
func txCreate(t *testing.T, ctx context.Context, ch *crud.CrudHandler, data map[string]any) map[string]any {
	t.Helper()
	row, err := ch.CreateOne(ctx, data)
	must(t, err)
	return row
}
func txWaitEvent(t *testing.T, ch <-chan event.Event, d time.Duration, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(d):
		t.Fatal(msg)
	}
}
func txExpectNoEvent(t *testing.T, ch <-chan event.Event, d time.Duration, msg string) {
	t.Helper()
	select {
	case ev := <-ch:
		t.Fatalf("%s: %v", msg, ev.Data)
	case <-time.After(d):
	}
}
func txForEachPosts(t *testing.T, fn func(t *testing.T, dbc *sql.DB, app *App)) {
	t.Helper()
	forEachDialect(t, func(t *testing.T, dbc *sql.DB, _ Dialect) {
		createPostsTestTable(t, dbc)
		fn(t, dbc, newPostsApp(t, dbc))
	})
}
func txForEachNotesEvent(t *testing.T, fn func(t *testing.T, dbc *sql.DB, app *App, ch *crud.CrudHandler, got chan event.Event)) {
	t.Helper()
	forEachDialect(t, func(t *testing.T, dbc *sql.DB, _ Dialect) {
		app, ch, got := txNotesEventApp(t, dbc)
		fn(t, dbc, app, ch, got)
	})
}

// TestWithDBContextNilDBIsNoOp pins the UI-only-app contract: stamping a nil
// *sql.DB into the context would put a nil pointer under a truthy key, so
// WithDBContext returns the context UNCHANGED and DBFromContext reports "no
// DB". A screen on a no-database app must never receive a nil *sql.DB it
// would dereference.
func TestWithDBContextNilDBIsNoOp(t *testing.T) {
	ctx := context.Background()
	out := WithDBContext(ctx, nil)
	wantTrue(t, out == ctx, "WithDBContext(ctx, nil) returned a derived context; it must be a no-op")
	got, ok := DBFromContext(out)
	wantFalsef(t, ok || got != nil, "DBFromContext = %v, ok=%v after a nil stamp; want nil, false", got, ok)
}

// TestWithDBContextRoundTrips verifies the positive path: a real *sql.DB
// stamped in is retrievable downstream, the package-portable alternative to a
// global handle.
func TestWithDBContextRoundTrips(t *testing.T) {
	dbc := sqltest.OpenMemory(t)
	got, ok := DBFromContext(WithDBContext(context.Background(), dbc))
	wantFalsef(t, !ok || got != dbc, "DBFromContext = %v, ok=%v; want the stamped db, true", got, ok)
}

// TestAppDBContextMiddlewarePassThroughWithoutDB: an app built without WithDB
// returns a pass-through middleware (the bare next handler, unwrapped) so a
// request never carries a nil DB in context. This is the default-middleware
// opt-out path, apps that wire their own chain still get a safe no-op.
func TestAppDBContextMiddlewarePassThroughWithoutDB(t *testing.T) {
	app, called := NewApp(WithoutDefaultMiddleware()), false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		_, ok := DBFromContext(r.Context())
		checkFalse(t, ok, "DBFromContext returned ok on a no-DB app's request")
		w.WriteHeader(http.StatusOK)
	})
	serveReq(t, app.DBContextMiddleware()(next), http.MethodGet, "/", nil)
	wantTrue(t, called, "pass-through middleware did not invoke the handler")
}

// TestDBFromContext_RoundTrips asserts the context DB accessor returns the
// handle stamped via WithDBContext, giving screens a package-portable way
// to reach the app's *sql.DB through ctx instead of a package-level global.
func TestDBFromContext_RoundTrips(t *testing.T) {
	dbc := sqltest.OpenMemory(t)
	_, ok := DBFromContext(context.Background())
	wantFalse(t, ok, "DBFromContext on bare ctx should report not-found")
	got, ok := DBFromContext(WithDBContext(context.Background(), dbc))
	wantTrue(t, ok, "DBFromContext after WithDBContext: not found")
	wantTrue(t, got == dbc, "DBFromContext returned a different *sql.DB")
}

// TestAppInjectsDBContext asserts that an App with a DB exposes a
// middleware that stamps the handle into every request context, so a
// screen handler can pull it without a global.
func TestAppInjectsDBContext(t *testing.T) {
	dbc := sqltest.OpenMemory(t)
	app := NewApp(WithDB(dbc), WithoutDefaultMiddleware())
	var seen *sql.DB
	var sawValue bool
	app.Use(app.DBContextMiddleware())
	app.Router().Get("/probe", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { seen, sawValue = DBFromContext(r.Context()) }))
	TestHarness(t, app).Get("/probe").AssertStatus(t, 200)
	wantFalsef(t, !sawValue || seen != dbc, "handler did not see the app DB via context (ok=%v)", sawValue)
}

type txStmtBenchOp struct {
	name string
	run  func(ctx context.Context, ch *crud.CrudHandler, i int) error
}

func txStmtBenchOps(b *testing.B, ch *crud.CrudHandler) []txStmtBenchOp {
	b.Helper()
	pred, err := dsl.ParsePredicate(`status = "published" and views > 300`, ch.Entity.GetFields())
	mustf(b, err, "dsl")
	return []txStmtBenchOp{
		{"list", func(ctx context.Context, ch *crud.CrudHandler, _ int) error {
			return err2(ch.ListAll(ctx, crud.ListOptions{Limit: 20}))
		}},
		{"get", func(ctx context.Context, ch *crud.CrudHandler, i int) error {
			return err2(ch.GetOne(ctx, fmt.Sprintf("p%d", i%500), nil))
		}},
		{"update", func(ctx context.Context, ch *crud.CrudHandler, i int) error {
			return err2(ch.UpdateOne(ctx, "p42", map[string]any{"views": i}))
		}},
		{"dsl", func(ctx context.Context, ch *crud.CrudHandler, _ int) error {
			return err2(ch.ListAll(ctx, crud.ListOptions{Where: pred, Limit: 20}))
		}},
		{"include", func(ctx context.Context, ch *crud.CrudHandler, _ int) error {
			return err2(ch.ListAll(ctx, crud.ListOptions{Limit: 20, Includes: []string{"author"}}))
		}},
	}
}

func txOpenBenchDB(b *testing.B, dir string, conns int) (*sql.DB, *sqlcount.Counter) {
	b.Helper()
	dsn := ":memory:"
	if dir != "" {
		dsn = "file:" + filepath.ToSlash(filepath.Join(dir, "bench.db")) + "?_pragma=journal_mode(WAL)"
	}
	dbc, counter, err := sqlcount.Open("sqlite3", dsn)
	mustf(b, err, "open")
	dbc.SetMaxOpenConns(conns)
	dbc.SetMaxIdleConns(conns)
	b.Cleanup(func() { dbc.Close() })
	return dbc, counter
}
func txOpenMemBench(b *testing.B) (*sql.DB, *sqlcount.Counter) { return txOpenBenchDB(b, "", 1) }
func txBenchHandler(b *testing.B, app *App) *crud.CrudHandler {
	b.Helper()
	ch, err := app.CrudHandler("posts")
	mustf(b, err, "handler")
	return ch
}
func txRunBenchModes(b *testing.B, open func(*testing.B) (*sql.DB, *sqlcount.Counter), fn func(b *testing.B, ctx context.Context, ch *crud.CrudHandler, counter *sqlcount.Counter)) {
	b.Helper()
	for _, mode := range txStmtBenchModes {
		b.Run(mode.name, func(b *testing.B) {
			pool, counter := open(b)
			app := setupBlogDomain(b, pool, 1000, 0)
			mode.enable(b, app)
			fn(b, benchContexts(b).authed, txBenchHandler(b, app), counter)
		})
	}
}

// BenchmarkStmtCacheSQL replays the exact statements each CRUD operation
// sends, once compiled on every call (cold) and once prepared up front
// (warm). The gap is the most any statement cache can save per operation.
func BenchmarkStmtCacheSQL(b *testing.B) {
	pool, counter := txOpenMemBench(b)
	app := setupBlogDomain(b, pool, 1000, 0)
	app.stmtCache.cache.Close()
	ch, ctx := txBenchHandler(b, app), benchContexts(b).authed
	for _, op := range txStmtBenchOps(b, ch) {
		mustf(b, op.run(ctx, ch, 0), "%s", op.name)
		counter.Record()
		mustf(b, op.run(ctx, ch, 1), "%s", op.name)
		stmts := counter.Seen()
		b.Run(op.name+"/cold", func(b *testing.B) { txReplayAll(b, ctx, pool, nil, stmts) })
		b.Run(op.name+"/warm", func(b *testing.B) { txReplayAll(b, ctx, pool, txPrepareAll(b, ctx, pool, stmts), stmts) })
	}
}

func txPrepareAll(b *testing.B, ctx context.Context, pool *sql.DB, stmts []sqlcount.Statement) []*sql.Stmt {
	prepared := make([]*sql.Stmt, len(stmts))
	for i, st := range stmts {
		p, err := pool.PrepareContext(ctx, st.SQL)
		mustf(b, err, "prepare")
		b.Cleanup(func() { p.Close() })
		prepared[i] = p
	}
	return prepared
}

func txReplayAll(b *testing.B, ctx context.Context, pool *sql.DB, prepared []*sql.Stmt, stmts []sqlcount.Statement) {
	for b.Loop() {
		for i, st := range stmts {
			var p *sql.Stmt
			if prepared != nil {
				p = prepared[i]
			}
			txReplayStmt(b, ctx, pool, p, st)
		}
	}
	b.ReportMetric(float64(len(stmts)), "stmts/op")
}

func txReplayStmt(b *testing.B, ctx context.Context, dbc *sql.DB, p *sql.Stmt, st sqlcount.Statement) {
	if st.Exec {
		if p != nil {
			mustf(b, err2(p.ExecContext(ctx, st.Args...)), "exec %q", st.SQL)
		} else {
			mustf(b, err2(dbc.ExecContext(ctx, st.SQL, st.Args...)), "exec %q", st.SQL)
		}
		return
	}
	var rows *sql.Rows
	var err error
	if p != nil {
		rows, err = p.QueryContext(ctx, st.Args...)
	} else {
		rows, err = dbc.QueryContext(ctx, st.SQL, st.Args...)
	}
	mustf(b, err, "query %q", st.SQL)
	cols, _ := rows.Columns()
	dest := make([]any, len(cols))
	for i := range dest {
		dest[i] = new(any)
	}
	for rows.Next() {
		mustf(b, rows.Scan(dest...), "scan")
	}
	mustf(b, rows.Close(), "close")
}

// BenchmarkStmtCacheCRUD runs each CRUD operation in process, end to end.
func BenchmarkStmtCacheCRUD(b *testing.B) {
	txRunBenchModes(b, txOpenMemBench, func(b *testing.B, ctx context.Context, ch *crud.CrudHandler, counter *sqlcount.Counter) {
		for _, op := range txStmtBenchOps(b, ch) {
			b.Run(op.name, func(b *testing.B) { txBenchOp(b, ctx, ch, counter, op) })
		}
	})
}

func txBenchOp(b *testing.B, ctx context.Context, ch *crud.CrudHandler, counter *sqlcount.Counter, op txStmtBenchOp) {
	mustf(b, op.run(ctx, ch, 0), "%s", op.name)
	start, i := counter.Compiles(), 0
	for b.Loop() {
		i++
		mustf(b, op.run(ctx, ch, i), "%s", op.name)
	}
	b.ReportMetric(float64(counter.Compiles()-start)/float64(i), "compiles/op")
}

// BenchmarkStmtCacheParallel reads by key from 8 goroutines over a WAL file
// database with four connections, so statements are spread over a pool.
func BenchmarkStmtCacheParallel(b *testing.B) {
	txRunBenchModes(b, func(b *testing.B) (*sql.DB, *sqlcount.Counter) { return txOpenBenchDB(b, b.TempDir(), 4) }, func(b *testing.B, ctx context.Context, ch *crud.CrudHandler, counter *sqlcount.Counter) {
		b.SetParallelism(2)
		start := counter.Compiles()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			for i := 1; pb.Next(); i++ {
				if _, err := ch.GetOne(ctx, fmt.Sprintf("p%d", i%500), nil); err != nil {
					b.Errorf("get: %v", err)
					return
				}
			}
		})
		b.StopTimer()
		b.ReportMetric(float64(counter.Compiles()-start)/float64(b.N), "compiles/op")
	})
}

type txStmtBenchMode struct {
	name   string
	enable func(b *testing.B, app *App)
}

var txStmtBenchModes = []txStmtBenchMode{
	{"off", func(b *testing.B, app *App) {
		wantFalse(b, app.stmtCache.cache == nil, "no default statement cache on SQLite")
		app.stmtCache.cache.Close()
	}},
	{"on", func(b *testing.B, app *App) {
		wantFalse(b, app.stmtCache.cache == nil, "no default statement cache on SQLite")
	}},
}

// BenchmarkStmtCacheVaryingIn runs reads whose IN list length changes each
// call: list pages of 1 to 64 rows with their authors included, and an
// "in" filter of 1 to 256 ids, as the live sync's held-record read sends.
// The in filter's 256 texts churn a 128-statement cache.
func BenchmarkStmtCacheVaryingIn(b *testing.B) {
	ids := make([]string, 256)
	for i := range ids {
		ids[i] = fmt.Sprintf("p%d", i*3)
	}
	ops := []txStmtBenchOp{
		{"include-pages", func(ctx context.Context, ch *crud.CrudHandler, i int) error {
			return err2(ch.ListAll(ctx, crud.ListOptions{Limit: 1 + i%64, Includes: []string{"author"}}))
		}},
		{"in-filter", func(ctx context.Context, ch *crud.CrudHandler, i int) error {
			held := ids[:1+i%len(ids)]
			return err2(ch.ListAll(ctx, crud.ListOptions{Where: &filter.Predicate{Field: "id", Op: filter.OpIn, Values: held}, Limit: len(held)}))
		}},
	}
	txRunBenchModes(b, txOpenMemBench, func(b *testing.B, ctx context.Context, ch *crud.CrudHandler, counter *sqlcount.Counter) {
		for _, op := range ops {
			b.Run(op.name, func(b *testing.B) { txBenchOp(b, ctx, ch, counter, op) })
		}
	})
}

func txStmtCacheApp(t *testing.T, opts ...AppOption) (*App, *crud.CrudHandler) {
	t.Helper()
	pool := openTestDB(t, DialectSQLite)
	app := newSQLApp(t, pool, opts...)
	app.Registry.Register(Define("notes", EntityConfig{Table: "notes", Fields: []schema.Field{migReqStr("title")}}))
	mustAutoMigrate(t, pool, app)
	return app, app.MustCrudHandler("notes")
}

func TestStatementCacheIsOnByDefaultForSQLite(t *testing.T) {
	app, ch := txStmtCacheApp(t)
	c, ctx := app.StatementCache(), context.Background()
	wantFalse(t, app.stmtCache.cache == nil, "no statement cache on a SQLite App")
	row := txCreate(t, ctx, ch, map[string]any{"title": "a"})
	before := c.Stats()
	for range 3 {
		must(t, err2(ch.GetOne(ctx, row["id"].(string), nil)))
	}
	after := c.Stats()
	wantFalsef(t, after.Hits-before.Hits < 2, "CRUD reads did not reuse the statement: before %+v after %+v", before, after)
}

func TestWithStatementCacheZeroTurnsItOff(t *testing.T) {
	app, ch := txStmtCacheApp(t, WithStatementCache(0))
	wantTrue(t, app.stmtCache.cache == nil, "WithStatementCache(0) still built a cache")
	txCreate(t, context.Background(), ch, map[string]any{"title": "a"})
}

func TestWithStatementCacheSetsTheBound(t *testing.T) {
	app, ch := txStmtCacheApp(t, WithStatementCache(1))
	ctx := context.Background()
	row := txCreate(t, ctx, ch, map[string]any{"title": "a"})
	must(t, err2(ch.GetOne(ctx, row["id"].(string), nil)))
	txList5(t, ch)
	wantEq(t, app.StatementCache().Stats().Len, 1)
}

func TestStatementCacheIsOffByDefaultForPostgres(t *testing.T) {
	pool, err := sql.Open("postgres", "host=127.0.0.1 port=1 sslmode=disable connect_timeout=1")
	must(t, err)
	defer pool.Close()
	wantFalse(t, isSQLiteDriver(pool), "lib/pq read as SQLite")
	a := &App{DB: pool}
	a.attachStmtCache()
	wantTrue(t, a.stmtCache.cache == nil, "a Postgres DB got a statement cache without asking")
	b := &App{DB: pool, lc: newAppShell().lc}
	WithStatementCache(16)(b)
	b.attachStmtCache()
	wantFalse(t, b.stmtCache.cache == nil, "WithStatementCache did not turn the cache on for Postgres")
	b.stmtCache.cache.Close()
}

func TestStatementCacheClosesOnShutdown(t *testing.T) {
	app, ch := txStmtCacheApp(t)
	txList5(t, ch)
	must(t, app.Shutdown(context.Background()))
	wantEq(t, app.StatementCache().Stats().Len, 0)
}

// Two Apps on one pool keep their own caches: neither closes, fills or
// turns on the other's.
func TestAppsOnOnePoolKeepTheirOwnCaches(t *testing.T) {
	first, ch := txStmtCacheApp(t)
	off := NewApp(WithDB(first.DB), WithoutDefaultMiddleware(), WithStatementCache(0))
	off.Registry.Register(Define("notes", EntityConfig{Table: "notes", Fields: []schema.Field{migReqStr("title")}}))
	must(t, NewApp(WithDB(first.DB), WithoutDefaultMiddleware()).Shutdown(context.Background()))
	txList5(t, ch)
	txList5(t, ch)
	st := first.StatementCache().Stats()
	wantFalsef(t, st.Hits == 0 || st.Len == 0, "first App's cache stopped after another App on its pool shut down: %+v", st)
	txList5(t, off.MustCrudHandler("notes"))
	wantFalse(t, first.StatementCache().Stats() != st || off.StatementCache().Stats() != (StatementCacheStats{}), "an App built with WithStatementCache(0) ran through a cache")
}

func TestAppMigrationResetsTheStatementCache(t *testing.T) {
	app, ch := txStmtCacheApp(t)
	txList5(t, ch)
	c := app.StatementCache()
	wantFalse(t, c.Stats().Len == 0, "nothing cached before the migration")
	app.Registry.Register(Define("tags", EntityConfig{Table: "tags", Fields: []schema.Field{migStr("label")}}))
	app.appCtx = context.Background()
	must(t, app.migrateAndSeed())
	wantEq(t, c.Stats().Len, 0)
}

// The test DB has one connection, so a statement first seen inside the
// transaction is prepared only after commit, and the next write reuses it.
func TestStatementCacheServesWritesInsideAppTransactions(t *testing.T) {
	app, ch := txStmtCacheApp(t)
	ctx := context.Background()
	id, c := txCreate(t, ctx, ch, map[string]any{"title": "a"})["id"].(string), app.StatementCache()
	update := func(title string) {
		must(t, app.InTx(ctx, func(ctx context.Context, _ *sql.Tx) error {
			return err2(ch.UpdateOne(ctx, id, map[string]any{"title": title}))
		}))
	}
	update("b")
	before := c.Stats()
	update("c")
	after := c.Stats()
	wantFalsef(t, after.Hits-before.Hits < 1 || after.Prepares != before.Prepares, "second update did not reuse the first one's statements: before %+v after %+v", before, after)
	got, err := ch.GetOne(ctx, id, nil)
	wantFalsef(t, err != nil || got["title"] != "c", "got %v, %v", got, err)
}

func TestMetricsCarryStatementCacheCounters(t *testing.T) {
	app, ch := txStmtCacheApp(t, WithMetrics())
	txList5(t, ch)
	txList5(t, ch)
	st := app.StatementCache().Stats()
	wantFalsef(t, st.Hits == 0, "no hits to report: %+v", st)
	rec := serveReq(t, middleware.MetricsHandler(app.Metrics()), http.MethodGet, "/metrics", nil)
	oaHasAll(t, rec.Body.String(),
		fmt.Sprintf("# TYPE db_stmt_cache_hits_total counter\ndb_stmt_cache_hits_total %d\n", st.Hits),
		fmt.Sprintf("db_stmt_cache_misses_total %d\n", st.Misses),
		fmt.Sprintf("db_stmt_cache_prepares_total %d\n", st.Prepares),
		fmt.Sprintf("db_stmt_cache_evictions_total %d\n", st.Evictions),
		fmt.Sprintf("# TYPE db_stmt_cache_entries gauge\ndb_stmt_cache_entries %d\n", st.Len),
	)
}

// TestApp_CrudHandler covers the in-process handler accessor: it returns a
// wired handler for a registered entity and errors otherwise.
func TestApp_CrudHandler(t *testing.T) {
	app := NewApp(WithDB(openTestDB(t, DialectSQLite)))
	app.Registry.Register(entity.Define("things", entity.EntityConfig{Table: "things", Fields: []schema.Field{{Name: "n", Type: schema.Int}}}.WithTimestamps(false)))
	ch, err := app.CrudHandler("things")
	wantFalsef(t, err != nil || ch == nil || ch.Registry == nil, "CrudHandler(things): %v / %+v", err, ch)
	checkErr(t, err2(app.CrudHandler("missing")), "expected error for an unregistered entity")
	checkErr(t, err2(NewApp().CrudHandler("x")), "expected error when the app has no DB")
}

func txEntityApp(t *testing.T, dbc *sql.DB, name string, fields ...schema.Field) (*App, *crud.CrudHandler) {
	t.Helper()
	app := NewApp(WithDB(dbc))
	app.Registry.Register(entity.Define(name, entity.EntityConfig{Table: name, Fields: fields}.WithTimestamps(false)))
	mustAutoMigrate(t, dbc, app)
	return app, app.MustCrudHandler(name)
}

// TestInTx_ComposesCrudOperations proves the ambient-transaction reuse: two
// CRUD writes invoked inside one App.InTx join the SAME transaction, so when
// the second fails the first is rolled back too. Before the fix each CreateOne
// opened and committed its own transaction, so the first insert would survive.
func TestInTx_ComposesCrudOperations(t *testing.T) {
	forEachDialect(t, func(t *testing.T, dbc *sql.DB, _ Dialect) {
		app, ch := txEntityApp(t, dbc, "posts", schema.Field{Name: "slug", Type: schema.String, Unique: true, Required: true})
		err := app.InTx(context.Background(), func(ctx context.Context, _ *sql.Tx) error {
			txCreate(t, ctx, ch, map[string]any{"slug": "dup"})
			return err2(ch.CreateOne(ctx, map[string]any{"slug": "dup"}))
		})
		wantErr(t, err, "expected the duplicate insert to fail the transaction")
		wantEq(t, txPostsCount(t, dbc), 0)
	})
}

// TestInTx_ComposesCommit confirms the happy path commits both writes together.
func TestInTx_ComposesCommit(t *testing.T) {
	forEachDialect(t, func(t *testing.T, dbc *sql.DB, _ Dialect) {
		app, ch := txEntityApp(t, dbc, "notes", schema.Field{Name: "body", Type: schema.Text})
		mustf(t, app.InTx(context.Background(), func(ctx context.Context, _ *sql.Tx) error {
			txCreate(t, ctx, ch, map[string]any{"body": "one"})
			return err2(ch.CreateOne(ctx, map[string]any{"body": "two"}))
		}), "InTx")
		wantEq(t, queryInt(t, dbc, "SELECT COUNT(*) FROM notes"), 2)
	})
}

func txNotesEventApp(t *testing.T, dbc *sql.DB) (*App, *crud.CrudHandler, chan event.Event) {
	t.Helper()
	app, ch := txEntityApp(t, dbc, "notes", schema.Field{Name: "body", Type: schema.Text})
	bus := event.NewEventBus()
	ch.Events = bus
	got := make(chan event.Event, 8)
	t.Cleanup(bus.Subscribe(event.EntityCreated, func(_ context.Context, ev event.Event) error { got <- ev; return nil }))
	return app, ch, got
}

// TestInTxCommitDeliversEvents pins the commit-queue path: a CreateOne
// joined to App.InTx publishes entity.created once the InTx commits.
func TestInTxCommitDeliversEvents(t *testing.T) {
	txForEachNotesEvent(t, func(t *testing.T, _ *sql.DB, app *App, ch *crud.CrudHandler, got chan event.Event) {
		mustf(t, app.InTx(context.Background(), func(ctx context.Context, _ *sql.Tx) error {
			return err2(ch.CreateOne(ctx, map[string]any{"body": "durable"}))
		}), "InTx")
		txWaitEvent(t, got, 2*time.Second, "entity.created not delivered after InTx commit")
	})
}

// TestInTxRollbackWithholdsEvents pins the drop side of the same queue: a
// CreateOne whose App.InTx rolls back publishes nothing.
func TestInTxRollbackWithholdsEvents(t *testing.T) {
	txForEachNotesEvent(t, func(t *testing.T, _ *sql.DB, app *App, ch *crud.CrudHandler, got chan event.Event) {
		wantErrIs(t, app.InTx(context.Background(), func(ctx context.Context, _ *sql.Tx) error {
			txCreate(t, ctx, ch, map[string]any{"body": "phantom"})
			return txBoom
		}), txBoom)
		txExpectNoEvent(t, got, 600*time.Millisecond, "entity.created published for a rolled-back write")
	})
}

// TestForeignTxCommitDeliversEvents pins the fallback path for a caller
// that opens its own transaction and wraps it with db.WithTx: the emission
// is confirmed against the database after the tx resolves. On Postgres this
// confirm query was built with `?` placeholders and failed as a syntax
// error, so every such event was silently dropped.
func TestForeignTxCommitDeliversEvents(t *testing.T) {
	txForEachNotesEvent(t, func(t *testing.T, dbc *sql.DB, _ *App, ch *crud.CrudHandler, got chan event.Event) {
		tx, err := dbc.Begin()
		must(t, err)
		mustf(t, err2(ch.CreateOne(db.WithTx(context.Background(), tx), map[string]any{"body": "foreign"})), "CreateOne")
		must(t, tx.Commit())
		txWaitEvent(t, got, 5*time.Second, "entity.created not delivered after foreign tx commit")
	})
}

// TestForeignTxCommitDeliversUpdateEvents is the UPDATE arm of the foreign
// path, and the positive pin the rollback arm cannot be: an update is
// confirmed by matching the emitted values, so landed()'s WHERE gains a
// column and its placeholder numbering goes past $1. The rollback test
// alone cannot tell "dropped because values did not match" from "dropped
// because the query errored" — this can: an off-by-one drops the event
// and this times out.
func TestForeignTxCommitDeliversUpdateEvents(t *testing.T) {
	txForEachNotesEvent(t, func(t *testing.T, dbc *sql.DB, _ *App, ch *crud.CrudHandler, _ chan event.Event) {
		created := txCreate(t, context.Background(), ch, map[string]any{"body": "original"})
		id, _ := created["id"].(string)
		wantFalsef(t, id == "", "seed row has no string id: %v", created)
		gotUpd := make(chan event.Event, 8)
		defer ch.Events.Subscribe(event.EntityUpdated, func(_ context.Context, ev event.Event) error { gotUpd <- ev; return nil })()
		tx, err := dbc.Begin()
		must(t, err)
		mustf(t, err2(ch.UpdateOne(db.WithTx(context.Background(), tx), id, map[string]any{"body": "edited"})), "UpdateOne")
		must(t, tx.Commit())
		txWaitEvent(t, gotUpd, 5*time.Second, "entity.updated not delivered after foreign tx commit")
	})
}

// A CRUD write that joins app.InTx and fails undoes its own writes, so a
// caller that handles the error and commits keeps only what succeeded.
// The joined path used to run with no savepoint: a create refused by its
// AfterCreate hook left its row for the outer commit, and on Postgres a
// failed statement aborted the whole transaction.
func TestFailedJoinedCreateLeavesNoRow(t *testing.T) {
	forEachDialect(t, func(t *testing.T, dbc *sql.DB, _ Dialect) {
		app, ch := txEntityApp(t, dbc, "posts", schema.Field{Name: "slug", Type: schema.String, Unique: true, Required: true})
		refused := errors.New("refused")
		app.HookRegistry("posts").RegisterHook(hook.AfterCreate, func(_ context.Context, data any) error {
			if m, ok := data.(map[string]any); ok && m["slug"] == "bad" {
				return refused
			}
			return nil
		})
		mustf(t, app.InTx(context.Background(), func(ctx context.Context, _ *sql.Tx) error {
			txCreate(t, ctx, ch, map[string]any{"slug": "ok"})
			checkErrIs(t, err2(ch.CreateOne(ctx, map[string]any{"slug": "bad"})), refused)
			checkErr(t, err2(ch.CreateOne(ctx, map[string]any{"slug": "ok"})), "duplicate slug: want a unique violation")
			return err2(ch.CreateOne(ctx, map[string]any{"slug": "after"}))
		}), "InTx")
		slugs := txQueryCols(t, dbc, "SELECT slug FROM posts ORDER BY slug")
		wantTruef(t, slices.Equal(slugs, []string{"after", "ok"}), "committed slugs = %v, want [after ok]", slugs)
	})
}

func insertPost(ctx context.Context, tx *sql.Tx, id string) error {
	return err2(tx.ExecContext(ctx, "INSERT INTO posts(id, title, body) VALUES ($1, $2, $3)", id, id, ""))
}
func postIDs(t *testing.T, dbc *sql.DB) string {
	t.Helper()
	return strings.Join(txQueryCols(t, dbc, "SELECT id FROM posts ORDER BY id"), ",")
}
func txEventBody(data any) string {
	m, _ := data.(map[string]any)
	rec, _ := m["record"].(map[string]any)
	body, _ := rec["body"].(string)
	return body
}

// A nested InTx that fails rolls back its own writes and leaves the outer
// transaction's writes in place, so an outer fn that handles the error can
// still commit.
func TestNestedInTxErrorKeepsOuterWrites(t *testing.T) {
	txForEachPosts(t, func(t *testing.T, dbc *sql.DB, app *App) {
		mustf(t, app.InTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
			must(t, insertPost(ctx, tx, "p1"))
			wantErrIs(t, app.InTx(ctx, func(ctx context.Context, tx *sql.Tx) error { must(t, insertPost(ctx, tx, "p2")); return txBoom }), txBoom)
			return insertPost(ctx, tx, "p3")
		}), "outer InTx")
		wantEq(t, postIDs(t, dbc), "p1,p3")
	})
}

// A nested InTx whose release fails reports the error with its writes
// undone, so an outer fn that handles the error and commits does not keep
// them. Cancelling the nested ctx after fn's writes makes RELEASE fail.
func TestFailedReleaseUndoesWrites(t *testing.T) {
	txForEachPosts(t, func(t *testing.T, dbc *sql.DB, app *App) {
		mustf(t, app.InTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
			must(t, insertPost(ctx, tx, "p1"))
			child, cancel := context.WithCancel(ctx)
			wantErrIs(t, app.InTx(child, func(ctx context.Context, tx *sql.Tx) error { must(t, insertPost(ctx, tx, "p2")); cancel(); return nil }), context.Canceled)
			return nil
		}), "outer InTx")
		wantEq(t, postIDs(t, dbc), "p1")
	})
}

// A failed statement inside a nested InTx must not poison the outer
// transaction. On Postgres, without a savepoint, every later statement
// fails with "current transaction is aborted".
func TestNestedInTxFailedSQLRecovers(t *testing.T) {
	txForEachPosts(t, func(t *testing.T, dbc *sql.DB, app *App) {
		mustf(t, app.InTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
			must(t, insertPost(ctx, tx, "p1"))
			wantErr(t, app.InTx(ctx, func(ctx context.Context, tx *sql.Tx) error { return insertPost(ctx, tx, "p1") }), "duplicate insert succeeded")
			return insertPost(ctx, tx, "p2")
		}), "outer InTx after a failed nested statement")
		wantEq(t, postIDs(t, dbc), "p1,p2")
	})
}

// A nested InTx that succeeds is released into the outer transaction and
// commits with it, or rolls back with it.
func TestNestedInTxRollsBackWithOuter(t *testing.T) {
	txForEachPosts(t, func(t *testing.T, dbc *sql.DB, app *App) {
		err := app.InTx(context.Background(), func(ctx context.Context, _ *sql.Tx) error {
			must(t, app.InTx(ctx, func(ctx context.Context, tx *sql.Tx) error { return insertPost(ctx, tx, "p1") }))
			return txBoom
		})
		wantErrIs(t, err, txBoom)
		wantEq(t, postIDs(t, dbc), "")
	})
}

// Events staged inside a nested InTx that rolls back are dropped even
// when the outer transaction commits.
func TestNestedRollbackDropsEvents(t *testing.T) {
	txForEachNotesEvent(t, func(t *testing.T, _ *sql.DB, app *App, ch *crud.CrudHandler, got chan event.Event) {
		mustf(t, app.InTx(context.Background(), func(ctx context.Context, _ *sql.Tx) error {
			txCreate(t, ctx, ch, map[string]any{"body": "kept"})
			_ = app.InTx(ctx, func(ctx context.Context, _ *sql.Tx) error {
				txCreate(t, ctx, ch, map[string]any{"body": "phantom"})
				return txBoom
			})
			return nil
		}), "InTx")
		var bodies []string
		for deadline := time.After(800 * time.Millisecond); ; {
			select {
			case ev := <-got:
				bodies = append(bodies, txEventBody(ev.Data))
			case <-deadline:
				wantEq(t, strings.Join(bodies, ","), "kept")
				return
			}
		}
	})
}

// Events staged inside a nested InTx that succeeds publish once the outer
// transaction commits, not when the savepoint is released.
func TestNestedReleaseDefersEvents(t *testing.T) {
	txForEachNotesEvent(t, func(t *testing.T, _ *sql.DB, app *App, ch *crud.CrudHandler, got chan event.Event) {
		mustf(t, app.InTx(context.Background(), func(ctx context.Context, _ *sql.Tx) error {
			must(t, app.InTx(ctx, func(ctx context.Context, _ *sql.Tx) error {
				return err2(ch.CreateOne(ctx, map[string]any{"body": "inner"}))
			}))
			txExpectNoEvent(t, got, 300*time.Millisecond, "event published before the outer commit")
			return nil
		}), "InTx")
		txWaitEvent(t, got, 2*time.Second, "inner event not published after the outer commit")
	})
}

// TxReadOnly opens a read-only transaction: a write inside it fails.
func TestInTxReadOnlyRefusesWrites(t *testing.T) {
	txForEachPosts(t, func(t *testing.T, dbc *sql.DB, app *App) {
		wantErr(t, app.InTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error { return insertPost(ctx, tx, "p1") }, TxReadOnly()), "insert inside a read-only transaction succeeded")
		wantEq(t, postIDs(t, dbc), "")
	})
}

// A read-only transaction does not leave its connection read-only: the
// next transaction on the same pooled connection can write.
func TestReadOnlyTxLeavesPoolWritable(t *testing.T) {
	txForEachPosts(t, func(t *testing.T, dbc *sql.DB, app *App) {
		dbc.SetMaxOpenConns(1)
		mustf(t, app.InTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM posts").Scan(new(int))
		}, TxReadOnly()), "read-only InTx")
		mustf(t, app.InTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error { return insertPost(ctx, tx, "p1") }), "write after a read-only transaction")
	})
}

type txInterruptedReadOnlyConn struct {
	driver.Conn
	readOnly bool
}

func (c *txInterruptedReadOnlyConn) Close() error { return nil }
func (c *txInterruptedReadOnlyConn) ExecContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	switch q {
	case "PRAGMA query_only = ON":
		c.readOnly = true
		return nil, context.Canceled
	case "PRAGMA query_only = OFF":
		c.readOnly = false
	}
	return driver.RowsAffected(0), nil
}

func TestReadOnlyTxResetsPragmaOnInterruptedSetup(t *testing.T) {
	conn := &txInterruptedReadOnlyConn{}
	pool := sql.OpenDB(retentionProbeConnector(func(context.Context) (driver.Conn, error) { return conn, nil }))
	defer pool.Close()
	_, err := (&App{DB: pool}).inSQLiteReadOnlyTx(t.Context(), &sql.TxOptions{ReadOnly: true}, nil)
	wantFalsef(t, !errors.Is(err, context.Canceled) || conn.readOnly, "interrupted setup returned %v, query_only = %v", err, conn.readOnly)
}

func TestReadOnlyTxReturnsConnectionBeforeAfterCommit(t *testing.T) {
	txForEachPosts(t, func(t *testing.T, dbc *sql.DB, app *App) {
		dbc.SetMaxOpenConns(1)
		must(t, app.InTx(t.Context(), func(ctx context.Context, _ *sql.Tx) error {
			queue, ok := db.CommitQueueFromContext(ctx)
			if !ok {
				return errors.New("missing commit queue")
			}
			queue.Add(func() {
				writeCtx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
				defer cancel()
				wantNoErrf(t, err2(dbc.ExecContext(writeCtx, "INSERT INTO posts(id, title) VALUES ('p1', 'after commit')")), "write after read-only commit")
			})
			return nil
		}, TxReadOnly()))
		wantEq(t, txPostsCount(t, dbc), 1)
	})
}

// TxIsolation reaches BeginTx: Postgres reports the level it was given.
func TestInTxIsolationReachesDB(t *testing.T) {
	forEachDialect(t, func(t *testing.T, dbc *sql.DB, d Dialect) {
		createPostsTestTable(t, dbc)
		app := newPostsApp(t, dbc)
		if d != DialectPostgres {
			mustf(t, app.InTx(context.Background(), func(context.Context, *sql.Tx) error { return nil }, TxIsolation(sql.LevelReadCommitted)), "InTx")
			return
		}
		var level string
		mustf(t, app.InTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, "SHOW transaction_isolation").Scan(&level)
		}, TxIsolation(sql.LevelSerializable)), "InTx")
		wantEq(t, level, "serializable")
		ran := false
		err := app.InTx(context.Background(), func(context.Context, *sql.Tx) error { ran = true; return nil }, TxIsolation(sql.LevelSnapshot))
		wantFalsef(t, err == nil || ran, "LevelSnapshot: err = %v, ran = %v; want a refusal before fn", err, ran)
	})
}

// Options cannot change a transaction that is already open: a nested InTx
// that asks for them is refused before fn runs.
func TestNestedInTxRefusesOptions(t *testing.T) {
	txForEachPosts(t, func(t *testing.T, _ *sql.DB, app *App) {
		mustf(t, app.InTx(context.Background(), func(ctx context.Context, _ *sql.Tx) error {
			ran := false
			wantErrIs(t, app.InTx(ctx, func(context.Context, *sql.Tx) error { ran = true; return nil }, TxReadOnly()), ErrTxOptionsNested)
			wantFalse(t, ran, "fn ran despite the refused options")
			return nil
		}), "outer InTx")
	})
}

// TestInTx_PanicReleasesConn asserts InTx closes the tx on every exit path,
// including when fn panics. Without a defer guard the *sql.Tx is never
// rolled back, the pooled connection stays checked out, and repeated panics
// exhaust MaxOpenConns -> DoS. We cap the pool at one connection: if the
// panic path leaks, the follow-up InTx can never acquire a connection.
func TestInTx_PanicReleasesConn(t *testing.T) {
	txForEachPosts(t, func(t *testing.T, dbc *sql.DB, app *App) {
		dbc.SetMaxOpenConns(1)
		mustPanic(t, func() {
			_ = app.InTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
				must(t, insertPost(ctx, tx, "p1"))
				_ = *nilIntPtr()
				return nil
			})
		})
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		mustf(t, app.InTx(ctx, func(ctx context.Context, tx *sql.Tx) error { return insertPost(ctx, tx, "p2") }), "follow-up InTx failed (leaked connection?)")
		wantEq(t, txPostsCount(t, dbc), 1)
	})
}

// nilIntPtr returns a nil *int. The callback under test must panic so the
// rollback path runs; taking the nil from a call models a value that
// arrived nil rather than a local deref that reads as a defect.
func nilIntPtr() *int { return nil }

// createPostsTestTable creates a portable posts table for tx tests. TEXT and
// PRIMARY KEY are dialect-agnostic; no DATETIME columns so this DDL works
// on both engines without translation.
func createPostsTestTable(t *testing.T, dbc *sql.DB) {
	t.Helper()
	execSQL(t, dbc, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, body TEXT DEFAULT '')`)
}

func newPostsApp(t *testing.T, dbc *sql.DB) *App {
	t.Helper()
	app := NewApp(WithDB(dbc), WithoutDefaultMiddleware())
	app.Entity("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{migReqStr("title"), {Name: "body", Type: schema.Text}}}.WithTimestamps(false))
	return app
}

func TestTx_AfterCreateError_RollsBackInsert(t *testing.T) {
	txForEachPosts(t, func(t *testing.T, dbc *sql.DB, app *App) {
		txFailHook(app, hook.AfterCreate, txBoom)
		harnessAs(t, app, "u1").Post("/posts", map[string]any{"title": "Should Be Rolled Back"}).AssertStatus(t, http.StatusInternalServerError)
		wantEq(t, txPostsCount(t, dbc), 0)
	})
}

func TestTx_AfterUpdateError_RollsBackUpdate(t *testing.T) {
	txForEachPosts(t, func(t *testing.T, dbc *sql.DB, app *App) {
		txSeedPost(t, dbc, "p1", "Original")
		txFailHook(app, hook.AfterUpdate, txBoom)
		harnessAs(t, app, "u1").Put("/posts/p1", map[string]any{"title": "Changed"}).AssertStatus(t, http.StatusInternalServerError)
		wantEq(t, migQueryStr(t, dbc, "SELECT title FROM posts WHERE id = $1", "p1"), "Original")
	})
}

func TestTx_AfterDeleteError_RollsBackDelete(t *testing.T) {
	txForEachPosts(t, func(t *testing.T, dbc *sql.DB, app *App) {
		txSeedPost(t, dbc, "p1", "Keep Me")
		txFailHook(app, hook.AfterDelete, txBoom)
		harnessAs(t, app, "u1").Delete("/posts/p1").AssertStatus(t, http.StatusInternalServerError)
		wantEq(t, txPostsCount(t, dbc), 1)
	})
}

func TestTx_FromContext_HookSeesPendingWrite(t *testing.T) {
	txForEachPosts(t, func(t *testing.T, _ *sql.DB, app *App) {
		var sawTx bool
		var pendingTitle string
		app.HookRegistry("posts").RegisterHook(hook.AfterCreate, func(ctx context.Context, _ any) error {
			tx, ok := TxFromContext(ctx)
			if !ok {
				return errors.New("no tx in context")
			}
			sawTx = true
			return tx.QueryRowContext(ctx, "SELECT title FROM posts WHERE title = $1", "tx-visible").Scan(&pendingTitle)
		})
		harnessAs(t, app, "u1").Post("/posts", map[string]any{"title": "tx-visible"}).AssertStatus(t, http.StatusCreated)
		wantTrue(t, sawTx, "expected hook to find *sql.Tx in context")
		wantEq(t, pendingTitle, "tx-visible")
	})
}

func TestTx_BeforeCreateRejection_NoInsert(t *testing.T) {
	txForEachPosts(t, func(t *testing.T, dbc *sql.DB, app *App) {
		txFailHook(app, hook.BeforeCreate, errors.New("policy says no"))
		harnessAs(t, app, "u1").Post("/posts", map[string]any{"title": "blocked"}).AssertStatus(t, http.StatusBadRequest).AssertBodyContains(t, "policy says no")
		wantEq(t, txPostsCount(t, dbc), 0)
	})
}

func TestApp_InTx_Commits(t *testing.T) {
	txForEachPosts(t, func(t *testing.T, dbc *sql.DB, app *App) {
		mustf(t, app.InTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error { return insertPost(ctx, tx, "p1") }), "InTx")
		wantEq(t, txPostsCount(t, dbc), 1)
	})
}

func TestApp_InTx_RollsBackOnError(t *testing.T) {
	txForEachPosts(t, func(t *testing.T, dbc *sql.DB, app *App) {
		err := app.InTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
			must(t, insertPost(ctx, tx, "p1"))
			return errors.New("changed my mind")
		})
		wantErrContains(t, err, "changed my mind")
		wantEq(t, txPostsCount(t, dbc), 0)
	})
}

func TestApp_InTx_TxInContext(t *testing.T) {
	txForEachPosts(t, func(t *testing.T, _ *sql.DB, app *App) {
		var sawTx bool
		mustf(t, app.InTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
			if ctxTx, ok := TxFromContext(ctx); !ok || ctxTx != tx {
				return errors.New("missing or mismatched tx in ctx")
			}
			sawTx = true
			return nil
		}), "InTx")
		wantTrue(t, sawTx, "expected fn to find tx in ctx")
	})
}

func TestApp_InTx_JoinsAmbientTx(t *testing.T) {
	txForEachPosts(t, func(t *testing.T, sqlDB *sql.DB, app *App) {
		outer, err := sqlDB.BeginTx(context.Background(), nil)
		mustf(t, err, "begin outer")
		defer outer.Rollback()
		var inner *sql.Tx
		mustf(t, app.InTx(db.WithTx(context.Background(), outer), func(ctx context.Context, tx *sql.Tx) error { inner = tx; return insertPost(ctx, tx, "p1") }), "InTx")
		wantTrue(t, inner == outer, "InTx opened a new tx instead of reusing the ambient one")
		var n int
		mustf(t, outer.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM posts").Scan(&n), "count via ambient tx")
		wantEq(t, n, 1)
		mustf(t, outer.Commit(), "commit outer")
		wantEq(t, txPostsCount(t, sqlDB), 1)
	})
}

func TestTx_FromContext_NoTxReturnsFalse(t *testing.T) {
	_, ok := TxFromContext(context.Background())
	wantFalse(t, ok, "expected no tx in fresh context")
}

func TestEnsureAuditTable_TransientDialectProbeFailsClosed(t *testing.T) {
	sqltest.AssertTransientDialectProbeFailsClosed(t, func(_ context.Context, db *sql.DB) error {
		return EnsureAuditTable(db, "audit_log")
	})
}

func TestNewSQLBulkStore_TransientDialectProbeFailsClosed(t *testing.T) {
	sqltest.AssertTransientDialectProbeFailsClosed(t, func(ctx context.Context, db *sql.DB) error {
		_, err := newSQLBulkStore(ctx, db)
		return err
	})
}

var errCovCommit = errors.New("cov: injected commit fault")

type covTxDriver struct{ inner driver.Driver }

func (d covTxDriver) Open(dsn string) (driver.Conn, error) {
	c, err := d.inner.Open(dsn)
	if err != nil {
		return nil, err
	}
	return covTxConn{inner: c}, nil
}

type covTxConn struct{ inner driver.Conn }

func (c covTxConn) Prepare(q string) (driver.Stmt, error) { return c.inner.Prepare(q) }
func (c covTxConn) Close() error                          { return c.inner.Close() }
func (c covTxConn) Begin() (driver.Tx, error) {
	tx, err := c.inner.Begin()
	if err != nil {
		return nil, err
	}
	return covCommitTx{inner: tx}, nil
}
func (c covTxConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	bt, ok := c.inner.(driver.ConnBeginTx)
	if !ok {
		return c.Begin()
	}
	tx, err := bt.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return covCommitTx{inner: tx}, nil
}

type covCommitTx struct{ inner driver.Tx }

func (t covCommitTx) Commit() error   { return errCovCommit }
func (t covCommitTx) Rollback() error { return t.inner.Rollback() }

func init() {
	sql.Register("covfault_fw_commit", covTxDriver{inner: &sqlite3.SQLiteDriver{}})
}

func TestCovInTxCommitError(t *testing.T) {
	db, err := sql.Open("covfault_fw_commit", ":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	app := NewApp(WithDB(db), WithoutDefaultMiddleware())
	if err := app.InTx(context.Background(), func(context.Context, *sql.Tx) error { return nil }); !errors.Is(err, errCovCommit) {
		t.Fatalf("expected injected commit error, got %v", err)
	}
}

func TestTestAppPostSendsItsLength(t *testing.T) {
	app := NewApp()
	var length int64
	var body []byte
	app.Router().Post("/echo", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		length = r.ContentLength
		body, _ = io.ReadAll(r.Body)
	}))
	TestHarness(t, app).Post("/echo", map[string]string{"a": "b"}).AssertStatus(t, http.StatusOK)
	if string(body) != `{"a":"b"}` || length != int64(len(body)) {
		t.Fatalf("body %q with ContentLength %d", body, length)
	}
}

type beginCounter struct {
	*sql.DB
	begins int
}

func (c *beginCounter) BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error) {
	c.begins++
	return c.DB.BeginTx(ctx, opts)
}

func TestAppCreateKeepsTheTransaction(t *testing.T) {
	app, sqlDB := newSQLiteApp(t)
	execSQL(t, sqlDB, `CREATE TABLE notes (id TEXT PRIMARY KEY, title TEXT NOT NULL, created_at TEXT, updated_at TEXT)`)
	app.Entity("notes", EntityConfig{
		Table:    "notes",
		Fields:   []schema.Field{{Name: "title", Type: schema.String, Required: true}},
		Exposure: &ExposureConfig{Public: true},
	})
	ch, err := app.CrudHandler("notes")
	must(t, err)
	db := &beginCounter{DB: sqlDB}
	ch.DB = db
	txCreate(t, t.Context(), ch, map[string]any{"title": "one"})
	wantEq(t, db.begins, 1, "transactions begun by a create on an app with no live data")
}
