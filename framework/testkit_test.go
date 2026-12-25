package framework

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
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
