package framework

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	coremig "github.com/DonaldMurillo/gofastr/core/migrate"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/tracing"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/devstate"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

// --- Shared MCP identity, env & app builders ---

func mustVal[T any](v T, err error) func(testing.TB) T {
	return func(t testing.TB) T { t.Helper(); must(t, err); return v }
}

// mcpCallerCtx is a context carrying an authenticated admin, matching
// what the session middleware puts on a real /mcp request; the control
// tools need the admin role (TestControlToolsRequireAdmin).
func mcpCallerCtx() context.Context { return roleCtx("admin") }
func roleCtx(roles ...string) context.Context {
	return handler.SetUser(context.Background(), debugRoleUser{roles: roles})
}

type liveAdminUser struct {
	id    string
	roles []string
}

func (u liveAdminUser) GetID() string      { return u.id }
func (u liveAdminUser) GetRoles() []string { return u.roles }
func liveUserCtx(id string, roles ...string) context.Context {
	return handler.SetUser(context.Background(), liveAdminUser{id: id, roles: roles})
}
func liveAdminCtx() context.Context { return liveUserCtx("admin-1", "admin") }
func setDevEnv(t *testing.T) {
	t.Helper()
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_ENV", "development")
	t.Setenv("GOFASTR_DEV_MCP", "")
}
func setDevLoopEnv(t *testing.T) {
	t.Helper()
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_ENV", "")
}
func mcpInitApp(t testing.TB, opts ...AppOption) *App {
	t.Helper()
	app := NewApp(opts...)
	mustInit(t, app)
	return app
}
func startAppCleanup(t *testing.T, app *App) *App {
	t.Helper()
	a, cleanup := startApp(t, app)
	t.Cleanup(cleanup)
	return a
}
func newLiveMCPApp(t *testing.T) *App {
	t.Helper()
	return startAppCleanup(t, NewApp(WithConfig(AppConfig{Name: "mcp-live"}), WithMCP(), WithMCPIntrospection()))
}
func prodLiveApp(t *testing.T, cfg LiveAdminIntrospectionConfig, opts ...AppOption) *App {
	t.Helper()
	t.Setenv("GOFASTR_ENV", "production")
	return mcpInitApp(t, append(opts, WithLiveAdminIntrospection(cfg))...)
}
func controlApp(t *testing.T, opts ...AppOption) *App {
	t.Helper()
	app := NewApp(append([]AppOption{WithMCPControl()}, opts...)...)
	app.RegisterModule(&modStub{name: "reports", manifest: ModuleManifest{}, init: noopInit})
	mustInit(t, app)
	return app
}
func routinesApp(t *testing.T, dialect Dialect, routines ...migrate.Routine) (*App, *sql.DB) {
	t.Helper()
	db := openTestDB(t, dialect)
	app := mcpInitApp(t, WithDB(db), WithMCPIntrospection())
	for _, r := range routines {
		app.Routine(r)
	}
	return app, db
}
func migrateRoutines(t *testing.T, db *sql.DB, app *App) {
	t.Helper()
	mustf(t, migrate.AutoMigratePlanContext(context.Background(), db, migrate.Plan{Registry: app.Registry, Routines: app.migrationRoutines}), "migrate")
}
func postsEntityApp(t *testing.T) *App {
	t.Helper()
	db := sqltest.OpenMemory(t)
	createPostsTable(t, db)
	app := NewApp(WithDB(db))
	app.Entity("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}}})
	return app
}
func entityMCPWarningLog(t *testing.T, cfg entity.EntityConfig, opts ...AppOption) string {
	t.Helper()
	var buf bytes.Buffer
	db := sqltest.OpenMemory(t)
	createPostsTable(t, db)
	app := NewApp(append([]AppOption{WithDB(db), WithLogger(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))}, opts...)...)
	app.Entity("posts", cfg)
	_, cleanup := startApp(t, app)
	cleanup()
	return buf.String()
}

// --- Shared MCP invocation, listing & inspection helpers ---

func mcpReq(app *App, ctx context.Context, method string) mcp.Response {
	return app.MCP.HandleRequest(ctx, mcp.Request{JSONRPC: "2.0", ID: 1, Method: method})
}
func mcpFindTool(app *App, name string) *mcp.Tool {
	for _, tl := range app.MCP.ListTools() {
		if tl.Name == name {
			return &tl
		}
	}
	return nil
}
func toolNames(t *testing.T, app *App, ctx context.Context) []string {
	t.Helper()
	resp := mcpReq(app, ctx, "tools/list")
	if resp.Error != nil {
		return nil
	}
	out := unmarshalJSON[struct {
		Tools []struct{ Name string } `json:"tools"`
	}](t, mustMarshalJSON(t, resp.Result))
	names := make([]string, 0, len(out.Tools))
	for _, tl := range out.Tools {
		names = append(names, tl.Name)
	}
	return names
}
func entityToolNames(t *testing.T, app *App, ctx context.Context, prefix string) []string {
	t.Helper()
	var out []string
	for _, n := range toolNames(t, app, ctx) {
		if len(n) > len(prefix) && n[:len(prefix)] == prefix {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}
func toolListedFor(app *App, ctx context.Context, name string) bool {
	blob, _ := json.Marshal(mcpReq(app, ctx, "tools/list").Result)
	return strings.Contains(string(blob), `"`+name+`"`)
}
func callToolMap(t testing.TB, app *App, ctx context.Context, name string, args map[string]any) map[string]any {
	t.Helper()
	res, err := app.MCP.CallTool(ctx, name, args)
	mustf(t, err, "CallTool(%s)", name)
	m, ok := res.(map[string]any)
	wantTruef(t, ok, "%s result is %T, want map[string]any", name, res)
	return m
}
func callModTool(app *App, ctx context.Context, tool, name string) error {
	return err2(app.MCP.CallTool(ctx, tool, map[string]any{"name": name}))
}
func appRoutinesMap(t *testing.T, app *App) map[string]any {
	t.Helper()
	return callToolMap(t, app, context.Background(), "app_routines", map[string]any{})
}
func appRoutinesText(t *testing.T, app *App) string {
	t.Helper()
	return toolResultRoutines(t, appRoutinesMap(t, app))
}
func callReadiness(t *testing.T, app *App, ctx context.Context) map[string]any {
	t.Helper()
	return callToolMap(t, app, ctx, "app_readiness", map[string]any{})
}

// getManifest fetches /.well-known/mcp.json from a started app.
func getManifest(app *App) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/.well-known/mcp.json", nil)
	req.Host = "manifest.test"
	app.router.ServeHTTP(rec, req)
	return rec
}

// routineField returns one field of the named routine's entry.
func routineField(t *testing.T, res any, name, field string) any {
	t.Helper()
	for _, r := range res.(map[string]any)["routines"].([]map[string]any) {
		if r["name"] == name {
			return r[field]
		}
	}
	t.Fatalf("routine %q not in %#v", name, res)
	return nil
}

// toolResultRoutines pulls the "routines" array out of the app_routines
// CallTool result and stringifies it for substring assertions.
func toolResultRoutines(t *testing.T, res any) string {
	t.Helper()
	m, ok := res.(map[string]any)
	wantTruef(t, ok, "result is not map[string]any: %T", res)
	var b strings.Builder
	for _, r := range m["routines"].([]map[string]any) {
		fmt.Fprintf(&b, "%v\n", r)
	}
	wantFalsef(t, b.Len() == 0, "no routines in result: %#v", res)
	return b.String()
}

// hintString renders a tool's four behaviour hints, "-" for an unset one.
func hintString(a *mcp.Annotations) string {
	if a == nil {
		return "none"
	}
	one := func(p *bool) string {
		if p == nil {
			return "-"
		}
		return strconv.FormatBool(*p)
	}
	return "readOnly=" + one(a.ReadOnlyHint) + " destructive=" + one(a.DestructiveHint) +
		" idempotent=" + one(a.IdempotentHint) + " openWorld=" + one(a.OpenWorldHint)
}

var (
	noopHTTP    = http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	errSentinel = sentinelErr{}
)

func noopTool(context.Context, map[string]any) (any, error) { return "ok", nil }
func registerNamed(name string) func(*mcp.Server) error {
	return func(s *mcp.Server) error {
		return s.RegisterTool(name, "test tool", map[string]any{"type": "object"}, noopTool)
	}
}
func answerWith(value any, err error) func(context.Context, map[string]any) (any, error) {
	return func(context.Context, map[string]any) (any, error) { return value, err }
}

// denyAll is a Decider that refuses every check, the one an operator
// installs to lock a caller out.
func denyAll(context.Context, []string, access.Permission, access.Ref) access.Decision {
	return access.DecisionDeny
}

type sentinelErr struct{}

func (sentinelErr) Error() string { return "intentional failure" }

type failingModuleStore struct{ err error }

func (f failingModuleStore) Load(context.Context) (map[string]bool, error) {
	return map[string]bool{}, nil
}
func (f failingModuleStore) SetEnabled(context.Context, string, bool) error { return f.err }

// --- Live admin introspection helpers ---

type liveAuditLogRecord struct {
	level slog.Level
	msg   string
	attrs map[string]any
}

type liveAuditLogRecorder struct {
	mu      sync.Mutex
	records []liveAuditLogRecord
}

func (r *liveAuditLogRecorder) Enabled(context.Context, slog.Level) bool { return true }
func (r *liveAuditLogRecorder) WithAttrs([]slog.Attr) slog.Handler       { return r }
func (r *liveAuditLogRecorder) WithGroup(string) slog.Handler            { return r }
func (r *liveAuditLogRecorder) Handle(_ context.Context, rec slog.Record) error {
	attrs := map[string]any{}
	rec.Attrs(func(a slog.Attr) bool { attrs[a.Key] = a.Value.Any(); return true })
	r.mu.Lock()
	r.records = append(r.records, liveAuditLogRecord{level: rec.Level, msg: rec.Message, attrs: attrs})
	r.mu.Unlock()
	return nil
}
func (r *liveAuditLogRecorder) snapshot() []liveAuditLogRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.records)
}

type liveAuditSink struct {
	mu     sync.Mutex
	events []LiveAdminIntrospectionAuditEvent
}

func (s *liveAuditSink) record(_ context.Context, ev LiveAdminIntrospectionAuditEvent) {
	s.mu.Lock()
	s.events = append(s.events, ev)
	s.mu.Unlock()
}
func (s *liveAuditSink) reset() { s.mu.Lock(); s.events = nil; s.mu.Unlock() }
func (s *liveAuditSink) snapshot() []LiveAdminIntrospectionAuditEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.events)
}

func doLiveIntrospectHTTP(app *App, method, path string, ctx context.Context) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	if ctx != nil {
		req = req.WithContext(ctx)
	}
	rec := httptest.NewRecorder()
	app.router.ServeHTTP(rec, req)
	return rec
}
func getLive(app *App, path string, ctx context.Context) *httptest.ResponseRecorder {
	return doLiveIntrospectHTTP(app, http.MethodGet, path, ctx)
}
func wantLiveGET(t *testing.T, app *App, path string, ctx context.Context, code int) *httptest.ResponseRecorder {
	t.Helper()
	rec := getLive(app, path, ctx)
	wantStatus(t, rec, code)
	return rec
}
func callLiveSection(t *testing.T, app *App, ctx context.Context, section string) map[string]any {
	t.Helper()
	return callToolMap(t, app, ctx, LiveAdminIntrospectionToolName, map[string]any{"section": section})
}
func callLiveErr(app *App, ctx context.Context, section string) error {
	return err2(app.MCP.CallTool(ctx, LiveAdminIntrospectionToolName, map[string]any{"section": section}))
}
func assertLiveJSONErrorEnvelope(t *testing.T, label string, rec *httptest.ResponseRecorder, wantCode int) {
	t.Helper()
	env := decodeJSON[struct {
		Success bool   `json:"success"`
		Code    int    `json:"code"`
		Error   string `json:"error"`
		Reason  string `json:"reason"`
	}](t, rec)
	checkFalsef(t, env.Success || env.Code != wantCode || env.Error == "" || env.Reason == "", "%s: unexpected error envelope %+v (want code=%d)", label, env, wantCode)
}
func assertNoLeaks(t *testing.T, label, payload string, leaks []string) {
	t.Helper()
	for _, secret := range leaks {
		checkFalsef(t, strings.Contains(payload, secret), "SECURITY: %s leaked sensitive value %q in %s", label, secret, payload)
	}
}

type liveDiscoveryDoc struct {
	Surface  string `json:"surface"`
	ReadOnly bool   `json:"read_only"`
	Sections []struct{ Name, Path string }
}

type sseReadyRecorder struct {
	*httptest.ResponseRecorder
	once  sync.Once
	ready chan struct{}
}

func (r *sseReadyRecorder) Flush() { r.ResponseRecorder.Flush(); r.once.Do(func() { close(r.ready) }) }

// --- Dev MCP & contracts test helpers ---

// mcpCall drives one JSON-RPC request against the live /mcp endpoint and
// returns the decoded envelope's text content. Listed tools are flattened
// as "name\x00description" lines so one helper serves both methods.
func mcpCall(t *testing.T, app *App, body string) (text string, isError bool) {
	t.Helper()
	rec := serveReq(t, app.Router(), http.MethodPost, "http://localhost/mcp", body, withJSON(), withHeader("Accept", "application/json, text/event-stream"))
	wantStatus(t, rec, http.StatusOK)
	payload := rec.Body.String()
	if i := strings.Index(payload, "{"); i > 0 {
		payload = payload[i:]
	}
	resp := unmarshalJSON[struct {
		Result struct {
			IsError bool
			Content []struct{ Text string }
			Tools   []struct{ Name, Description string }
		}
		Error *struct{ Message string }
	}](t, []byte(payload))
	if resp.Error != nil {
		return resp.Error.Message, true
	}
	for _, tl := range resp.Result.Tools {
		text += tl.Name + "\x00" + tl.Description + "\n"
	}
	for _, c := range resp.Result.Content {
		text += c.Text
	}
	return text, resp.Result.IsError
}

// toolCall is a tools/call request body for name with JSON arguments.
func toolCall(name, args string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, name, args)
}

// writeTreeAndChdir builds a throwaway source tree and makes it the
// working directory, since that is what the dev tools analyse.
func writeTreeAndChdir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		must(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644))
	}
	prev := mustVal(os.Getwd())(t)
	must(t, os.Chdir(dir))
	t.Cleanup(func() { os.Chdir(prev) })
	return dir
}

// writeBaselineFor records every current gating finding in dir as
// accepted debt, the way `gofastr verify --baseline-write` does.
func writeBaselineFor(t *testing.T, dir string) {
	t.Helper()
	cfg := mustVal(contracts.LoadConfig(dir, ""))(t)
	pass := mustVal(contracts.NewPass(dir, cfg))(t)
	rep := mustVal(contracts.Run(pass, contracts.RunOptions{}))(t)
	b := contracts.NewBaseline(rep, time.Unix(0, 0), "test")
	wantFalse(t, b.Total() == 0, "fixture produced no gating findings to baseline")
	must(t, contracts.WriteBaseline(filepath.Join(dir, contracts.BaselineFileName), b))
}

func verifyJSON[T any](t *testing.T, app *App, args map[string]any) T {
	t.Helper()
	return unmarshalJSON[T](t, mustMarshalJSON(t, mustVal(app.toolContractsVerify(context.Background(), args))(t)))
}
func fixJSON[T any](t *testing.T, app *App, rule string) T {
	t.Helper()
	return unmarshalJSON[T](t, mustMarshalJSON(t, mustVal(app.toolContractsFix(context.Background(), map[string]any{"rule": rule}))(t)))
}
func verifyErr(app *App, args map[string]any) error {
	return err2(app.toolContractsVerify(context.Background(), args))
}
func fixErr(app *App, rule string) error {
	return err2(app.toolContractsFix(context.Background(), map[string]any{"rule": rule}))
}
func newDevRecorder(t *testing.T) *devstate.Recorder {
	t.Helper()
	record := mustVal(devstate.NewRecorder(t.TempDir(), "127.0.0.1:1"))(t)
	t.Cleanup(record.Close)
	return record
}

// devApp is an app as gofastr dev runs it, with a record, a traced database and set applied before its plugins start.
func devApp(t *testing.T, set func(*App)) *App {
	t.Helper()
	record := newDevRecorder(t)
	setDevEnv(t)
	t.Setenv("GOFASTR_DEV_MCP_EXPOSE", "")
	t.Setenv(devstate.DirEnv, record.Dir())
	db := mustVal(tracing.OpenDB("sqlite3", ":memory:"))(t)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	execSQL(t, db, `CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT, api_token TEXT); INSERT INTO notes VALUES (1, 'one', 'tok-1'), (2, 'two', 'tok-2')`)
	a := NewApp(WithDB(db))
	if set != nil {
		set(a)
	}
	mustInit(t, a)
	return a
}

// askMCP posts one request to the app's /mcp, with key unless it is empty.
func askMCP(t *testing.T, a *App, key, method string, params any, result any) *mcp.RPCError {
	t.Helper()
	body := mustMarshalJSON(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	opts := []reqOpt{withJSON(), withHeader("Accept", "application/json, text/event-stream")}
	if key != "" {
		opts = append(opts, withHeader(devstate.KeyHeader, key))
	}
	w := serveReq(t, a.MCP, http.MethodPost, "http://localhost:8080/mcp", body, opts...)
	var answer struct {
		Result json.RawMessage
		Error  *mcp.RPCError
	}
	mustf(t, json.Unmarshal(w.Body.Bytes(), &answer), "%d %s", w.Code, w.Body)
	if answer.Error == nil {
		must(t, json.Unmarshal(answer.Result, result))
	}
	return answer.Error
}

type devAnswer struct {
	Content []struct{ Text string }
	IsError bool
}

// text is every block of the answer but the first.
func (d devAnswer) text() string {
	var out []string
	for _, c := range d.Content[1:] {
		out = append(out, c.Text)
	}
	return strings.Join(out, "\n")
}

func callDev(t *testing.T, a *App, tool string, args map[string]any, facts any) devAnswer {
	t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	var out devAnswer
	if err := askMCP(t, a, a.devInspect.key, "tools/call", map[string]any{"name": tool, "arguments": args}, &out); err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	if facts != nil {
		wantFalsef(t, out.IsError, "%s: %s", tool, out.Content[0].Text)
		mustf(t, json.Unmarshal([]byte(out.Content[0].Text), facts), "%s: %q", tool, out.Content[0].Text)
	}
	return out
}
func callDevText(t *testing.T, a *App, tool string, args map[string]any) string {
	t.Helper()
	return callDev(t, a, tool, args, nil).Content[0].Text
}
func checkDevErr(t *testing.T, a *App, tool string, args map[string]any) {
	t.Helper()
	checkTruef(t, callDev(t, a, tool, args, nil).IsError, "%s(%v) succeeded", tool, args)
}
func listDev(t *testing.T, a *App, key string) []string {
	t.Helper()
	var page struct{ Tools []struct{ Name string } }
	if err := askMCP(t, a, key, "tools/list", map[string]any{}, &page); err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(page.Tools))
	for _, tool := range page.Tools {
		names = append(names, tool.Name)
	}
	return names
}
func containsAll(have, want []string) bool {
	return !slices.ContainsFunc(want, func(w string) bool { return !slices.Contains(have, w) })
}

type fakePeople struct{}

func (fakePeople) DevUsers(_ context.Context, limit int) ([]DevUser, int, error) {
	return []DevUser{{ID: "1", Email: "ada@example.com", Roles: []string{"admin"}}}, limit, nil
}
func (fakePeople) DevCreateUser(_ context.Context, email, _ string, roles []string) (DevUser, error) {
	return DevUser{ID: "2", Email: email, Roles: roles}, nil
}
func (fakePeople) DevSession(context.Context, string) (*http.Cookie, error) {
	return &http.Cookie{Name: "s", Value: "v"}, nil
}

func migStr(name string) schema.Field { return schema.Field{Name: name, Type: schema.String} }
func migReqStr(name string) schema.Field {
	return schema.Field{Name: name, Type: schema.String, Required: true}
}
func migPlain(name string, fields ...schema.Field) *entity.Entity {
	return entity.Define(name, entity.EntityConfig{Table: name, Fields: fields}.WithTimestamps(false))
}
func migExec(t testing.TB, db *sql.DB, q string, args ...any) {
	t.Helper()
	mustf(t, err2(db.Exec(q, args...)), "exec %q", q)
}
func migAuto(t testing.TB, db *sql.DB, reg *Registry) {
	t.Helper()
	mustf(t, AutoMigrate(db, reg), "AutoMigrate")
}
func migPlan(t testing.TB, db *sql.DB, plan migrate.Plan) {
	t.Helper()
	mustf(t, migrate.AutoMigratePlanContext(context.Background(), db, plan), "AutoMigratePlan")
}
func migHasTable(db *sql.DB, table string) bool {
	return err2(db.Exec("SELECT 1 FROM "+table+" LIMIT 1")) == nil
}
func migLegacyPostsTable(t *testing.T, db *sql.DB) {
	t.Helper()
	execSQL(t, db, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, legacy TEXT)`)
}
func migQueryStr(t testing.TB, db *sql.DB, q string, args ...any) string {
	t.Helper()
	var s string
	mustf(t, db.QueryRow(q, args...).Scan(&s), "queryString %q", q)
	return s
}
func migDiff(t testing.TB, db *sql.DB, reg *Registry) []SchemaChange {
	t.Helper()
	changes, err := DiffSchema(context.Background(), db, reg)
	mustf(t, err, "DiffSchema")
	return changes
}
func migDiffClean(t testing.TB, db *sql.DB, reg *Registry) {
	t.Helper()
	changes := migDiff(t, db, reg)
	wantTruef(t, len(changes) == 0, "expected clean DiffSchema, got %d change(s): %+v", len(changes), changes)
}
func migGen(t testing.TB, reg *Registry, prev migrate.SchemaSnapshot, d Dialect) (string, string, migrate.SchemaSnapshot) {
	t.Helper()
	up, down, next, err := migrate.GenerateMigration(reg, prev, d)
	mustf(t, err, "GenerateMigration")
	return up, down, next
}
func migGenPlan(t testing.TB, plan migrate.Plan, prev migrate.SchemaSnapshot, d Dialect) (string, string, migrate.SchemaSnapshot) {
	t.Helper()
	up, down, next, err := migrate.GeneratePlan(plan, prev, d)
	mustf(t, err, "GeneratePlan")
	return up, down, next
}
func migWantRefused(t testing.TB, db *sql.DB, changes []SchemaChange) {
	t.Helper()
	n, err := ApplySchemaDiff(context.Background(), db, changes)
	wantErr(t, err, "expected ApplySchemaDiff to refuse destructive change")
	_, ok := errors.AsType[*DestructiveChangeError](err)
	wantTruef(t, ok, "expected *DestructiveChangeError, got %T: %v", err, err)
	wantEq(t, n, 0, "changes applied")
}
func migWantNoTable(t *testing.T, db *sql.DB, table string) {
	t.Helper()
	cols := liveColumns(t, db, table)
	checkTruef(t, len(cols) == 0, "table %q unexpectedly exists with columns %v", table, slices.Collect(maps.Keys(cols)))
}
func migReg(name string, cfg entity.EntityConfig) *Registry {
	if cfg.Table == "" {
		cfg.Table = name
	}
	reg := NewRegistry()
	reg.Register(entity.Define(name, cfg))
	return reg
}
func migAutoEach(t *testing.T, reg *Registry, fn func(t *testing.T, db *sql.DB)) {
	t.Helper()
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) { migAuto(t, db, reg); fn(t, db) })
}
func migCoherent(t *testing.T, reg *Registry) {
	t.Helper()
	migAutoEach(t, reg, func(t *testing.T, db *sql.DB) { migDiffClean(t, db, reg) })
}
func migNotesEach(t *testing.T, fn func(*testing.T, *sql.DB)) {
	t.Helper()
	migAutoEach(t, notesRegistry(entity.EntityConfig{Fields: []schema.Field{migStr("title")}}.WithTimestamps(false)), fn)
}
func migEnrollEach(t *testing.T, fn func(*testing.T, *sql.DB)) {
	t.Helper()
	migAutoEach(t, enrollmentRegistry(t, false), fn)
}

var migDropLegacyChange = []SchemaChange{{Summary: "posts: drop column legacy", SQL: "ALTER TABLE posts DROP COLUMN legacy", Destructive: true}}

// startAndStop boots the app on an ephemeral port, waits for OnReady,
// and shuts it down, returning Start's error if it failed instead.
func startAndStop(t *testing.T, app *App) error {
	t.Helper()
	ready, done := make(chan struct{}, 1), make(chan error, 1)
	app.OnReady(func(string) { ready <- struct{}{} })
	go func() { done <- app.Start("127.0.0.1:0") }()
	select {
	case <-ready:
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("OnReady never fired")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = app.Shutdown(ctx)
	<-done
	return nil
}

func migBootGadgets(t *testing.T, opts ...AppOption) *sql.DB {
	t.Helper()
	db := openTestDB(t, "sqlite3")
	app := NewApp(append([]AppOption{WithDB(db), WithoutDefaultMiddleware()}, opts...)...)
	app.Entity("gadgets", entity.EntityConfig{Table: "gadgets", Fields: []schema.Field{migStr("name")}}.WithTimestamps(false))
	mustf(t, startAndStop(t, app), "start")
	return db
}

func TestWithoutAutoMigrateSkipsDDL(t *testing.T) {
	wantFalse(t, migHasTable(migBootGadgets(t, WithoutAutoMigrate()), "gadgets"), "WithoutAutoMigrate still created the entity table")
}
func TestAutoMigrateDefaultCreatesTables(t *testing.T) {
	wantTrue(t, migHasTable(migBootGadgets(t), "gadgets"), "default Start should auto-migrate the entity table")
}

func notesRegistry(cfg entity.EntityConfig) *Registry { return migReg("notes", cfg) }

// TestAutoMigrate_AddsMissingColumn is the tutorial walkthrough regression:
// boot with {title}, add user_id to the declaration, boot again, the column
// must exist and be writable, with no explicit diff-apply step in between.
func TestAutoMigrate_AddsMissingColumn(t *testing.T) {
	migNotesEach(t, func(t *testing.T, db *sql.DB) {
		migExec(t, db, "INSERT INTO notes(id, title) VALUES ($1, $2)", "n1", "first")
		v2 := notesRegistry(entity.EntityConfig{Fields: []schema.Field{migStr("title"), migStr("user_id")}}.WithTimestamps(false))
		migAuto(t, db, v2)
		wantMapKey(t, liveColumns(t, db, "notes"), "user_id")
		migExec(t, db, "INSERT INTO notes(id, title, user_id) VALUES ($1, $2, $3)", "n2", "second", "u1")
		migAuto(t, db, v2)
	})
}

// TestAutoMigrate_NeverDropsColumns pins the destructive gate: a field
// removed from the declaration leaves the live column (and its data) alone.
func TestAutoMigrate_NeverDropsColumns(t *testing.T) {
	migAutoEach(t, notesRegistry(entity.EntityConfig{Fields: []schema.Field{migStr("title"), migStr("legacy")}}.WithTimestamps(false)), func(t *testing.T, db *sql.DB) {
		migExec(t, db, "INSERT INTO notes(id, title, legacy) VALUES ($1, $2, $3)", "n1", "t", "keep")
		migAuto(t, db, notesRegistry(entity.EntityConfig{Fields: []schema.Field{migStr("title")}}.WithTimestamps(false)))
		wantEq(t, migQueryStr(t, db, "SELECT legacy FROM notes WHERE id = $1", "n1"), "keep")
	})
}

// TestAutoMigrate_RequiredNewColNullable: a Required field with no default is
// added NULLABLE (a NOT NULL ADD COLUMN fails on populated tables), same
// deferral as `migrate diff` / `migrate generate`.
func TestAutoMigrate_RequiredNewColNullable(t *testing.T) {
	migNotesEach(t, func(t *testing.T, db *sql.DB) {
		migExec(t, db, "INSERT INTO notes(id, title) VALUES ($1, $2)", "n1", "pre")
		migAuto(t, db, notesRegistry(entity.EntityConfig{Fields: []schema.Field{migStr("title"), migReqStr("owner")}}.WithTimestamps(false)))
		migExec(t, db, "INSERT INTO notes(id, title) VALUES ($1, $2)", "n2", "post")
	})
}

// TestAutoMigrate_IndexOnAddedColumn: a new field arriving together with an
// index on it must work in one boot, the column is added before index DDL.
func TestAutoMigrate_IndexOnAddedColumn(t *testing.T) {
	migNotesEach(t, func(t *testing.T, db *sql.DB) {
		migAuto(t, db, notesRegistry(entity.EntityConfig{Fields: []schema.Field{migStr("title"), migStr("slug")}, Indices: []entity.Index{{Name: "uq_notes_slug", Columns: []string{"slug"}, Unique: true}}}.WithTimestamps(false)))
		migExec(t, db, "INSERT INTO notes(id, title, slug) VALUES ($1, $2, $3)", "n1", "a", "s")
		wantErr(t, err2(db.Exec("INSERT INTO notes(id, title, slug) VALUES ($1, $2, $3)", "n2", "b", "s")), "unique index not enforced")
	})
}

// TestAutoMigrate_AddsManagedColumn: enabling SoftDelete on an existing
// entity adds deleted_at on the next boot, same as any declared field.
func TestAutoMigrate_AddsManagedColumn(t *testing.T) {
	migNotesEach(t, func(t *testing.T, db *sql.DB) {
		migAuto(t, db, notesRegistry(entity.EntityConfig{Scope: &entity.ScopeConfig{SoftDelete: true}, Fields: []schema.Field{migStr("title")}}.WithTimestamps(false)))
		wantMapKey(t, liveColumns(t, db, "notes"), "deleted_at")
	})
}

// TestApp_TableRegistersForMigration: App.Table puts a raw table into the
// registry so the normal migrate path creates it, no CRUD routes involved.
func TestApp_TableRegistersForMigration(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := NewApp(WithDB(db))
		app.Table(migrate.Table{Name: "events", Columns: []migrate.Column{{Name: "id", Type: schema.String, PrimaryKey: true, NotNull: true}, {Name: "kind", Type: schema.String}}})
		mustf(t, err2(app.Registry.Get("events")), "App.Table did not register the table")
		mustAutoMigrate(t, db, app)
		wantMapKey(t, liveColumns(t, db, "events"), "kind")
	})
}

// TestApp_RoutineMigratesViaPlan: App.Routine accumulates a routine that the
// boot plan (the same one App.Start builds) migrates. Postgres-only (functions).
func TestApp_RoutineMigratesViaPlan(t *testing.T) {
	db := openTestDB(t, DialectPostgres)
	app := NewApp(WithDB(db))
	app.Routine(migrate.Routine{Name: "triple_it", Up: "CREATE OR REPLACE FUNCTION triple_it(x integer) RETURNS integer AS $$ BEGIN RETURN x * 3; END; $$ LANGUAGE plpgsql", Down: "DROP FUNCTION IF EXISTS triple_it(integer)"})
	wantEq(t, len(app.migrationRoutines), 1)
	migPlan(t, db, migrate.Plan{Registry: app.Registry, Routines: app.migrationRoutines})
	wantEq(t, queryInt(t, db, "SELECT triple_it(7)"), 21)
}

// TestApp_MigrationPlanExposesRegistry: app.MigrationPlan() returns the exact
// Plan App.Start auto-migrates from, the registry plus every Routine/View
// registered, so the host-binary generate path (migrate.GenerateMigrationFile)
// diffs the same compiled schema boot applies. DB-free: it is a pure accessor.
func TestApp_MigrationPlanExposesRegistry(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware())
	app.Entity("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{migStr("id"), migStr("title")}}.WithTimestamps(false))
	app.Routine(migrate.Routine{Name: "triple_it", Up: "SELECT 1", Down: "DROP"})
	app.View(migrate.View{Name: "v", Select: "SELECT 1 AS x"})
	plan := app.MigrationPlan()
	wantFalse(t, plan.Registry == nil, "MigrationPlan: nil registry")
	wantNoErrf(t, err2(plan.Registry.Get("posts")), "registry missing posts")
	checkFalsef(t, len(plan.Routines) != 1 || plan.Routines[0].Name != "triple_it", "routines = %+v", plan.Routines)
	checkFalsef(t, len(plan.Views) != 1 || plan.Views[0].Name != "v", "views = %+v", plan.Views)
}

// TestApp_GenerateMigrationFileFromPlan walks the path a graduated app takes:
// registry compiled into the binary → MigrationPlan → a versioned migration on
// disk, through the framework re-export rather than framework/migrate directly.
func TestApp_GenerateMigrationFileFromPlan(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware())
	app.Entity("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{migStr("id"), migStr("title")}}.WithTimestamps(false))
	dir := filepath.Join(t.TempDir(), "migrations")
	path, err := GenerateMigrationFile(app.MigrationPlan(), "create posts", MigrationFileOptions{MigrationsDir: dir, Dialect: DialectSQLite})
	mustf(t, err, "GenerateMigrationFile")
	wantEq(t, path, filepath.Join(dir, "0001_create_posts.sql"))
	body, err := os.ReadFile(path)
	mustf(t, err, "read migration")
	oaHasAll(t, string(body), "CREATE TABLE", "posts")
	wantNoErrf(t, err2(os.Stat(filepath.Join(dir, "schema.snapshot.json"))), "snapshot not written")
}

// TestMixedCaseIdentifiers_MigrateThenCrud is the regression guard for the
// quoting bug: a mixed-case column/table must round-trip between the migration
// layer (DDL) and the runtime query layer (crud). If migrate quoted identifiers
// while crud doesn't, Postgres would preserve case in the schema but fold the
// runtime SQL to lowercase → "column does not exist". Both layers must use the
// same (unquoted, case-folding) convention.
func TestMixedCaseIdentifiers_MigrateThenCrud(t *testing.T) {
	ent := migPlain("Widgets", migStr("UserName"), schema.Field{Name: "Score", Type: schema.Int})
	reg := regOf(t, ent)
	migAutoEach(t, reg, func(t *testing.T, db *sql.DB) {
		ch := crud.NewCrudHandler(ent, db)
		ch.Registry = reg
		row := txCreate(t, context.Background(), ch, map[string]any{"UserName": "alice", "Score": 7})
		got, err := ch.ListAll(context.Background(), crud.ListOptions{})
		mustf(t, err, "ListAll")
		wantFalsef(t, len(got) != 1 || got[0]["UserName"] != "alice", "mixed-case failed: created %+v, listed %+v", row, got)
	})
}

// liveColumns is a small helper to read the live column set for an assertion.
func liveColumns(t *testing.T, db *sql.DB, table string) map[string]string {
	t.Helper()
	cols, err := migrate.ReadLiveColumns(context.Background(), db, table, migrate.DetectDialect(db))
	mustf(t, err, "ReadLiveColumns(%s)", table)
	return cols
}

// TestCoherence_AllFieldTypesRoundTrip migrates an entity carrying every
// schema field type and asserts DiffSchema then reports no changes. This is
// the canonical "the type map AutoMigrate emits is the type map DiffSchema
// reads back" guarantee, across both dialects.
func TestCoherence_AllFieldTypesRoundTrip(t *testing.T) {
	migCoherent(t, migReg("widget", entity.EntityConfig{
		Fields: []schema.Field{
			migStr("s"), {Name: "smax", Type: schema.String, Max: new(float64(120))}, {Name: "txt", Type: schema.Text},
			{Name: "i", Type: schema.Int}, {Name: "fl", Type: schema.Float}, {Name: "b", Type: schema.Bool},
			{Name: "dec", Type: schema.Decimal}, {Name: "en", Type: schema.Enum, Values: []string{"a", "b"}},
			{Name: "uu", Type: schema.UUID}, {Name: "ts", Type: schema.Timestamp}, {Name: "dt", Type: schema.Date},
			{Name: "js", Type: schema.JSON}, {Name: "img", Type: schema.Image}, {Name: "fil", Type: schema.File},
		},
	}.WithTimestamps(false)))
}

// TestCoherence_ManagedColumnsRoundTrip turns on every framework-managed
// column surface (timestamps, soft-delete, multi-tenant) and asserts the
// migrated table both HAS the columns and diffs clean. This is the
// regression guard for the multi-tenant gap: MultiTenant injected tenant_id
// on writes but nothing created the column, so the first INSERT blew up.
func TestCoherence_ManagedColumnsRoundTrip(t *testing.T) {
	reg := migReg("account", entity.EntityConfig{Scope: &entity.ScopeConfig{SoftDelete: true, MultiTenant: true}, Fields: []schema.Field{migReqStr("name")}})
	migAutoEach(t, reg, func(t *testing.T, db *sql.DB) {
		oaHasKeys(t, liveColumns(t, db, "account"), "id", "name", "created_at", "updated_at", "deleted_at", "tenant_id")
		migDiffClean(t, db, reg)
	})
}

// TestCoherence_UniqueAndIndexRoundTrip pins that UNIQUE columns and declared
// indices survive the round-trip without DiffSchema wanting to re-add them.
func TestCoherence_UniqueAndIndexRoundTrip(t *testing.T) {
	reg := migReg("member", entity.EntityConfig{Fields: []schema.Field{{Name: "email", Type: schema.String, Unique: true, Required: true}, {Name: "age", Type: schema.Int}}, Indices: []entity.Index{{Name: "idx_member_age", Columns: []string{"age"}}}}.WithTimestamps(false))
	migAutoEach(t, reg, func(t *testing.T, db *sql.DB) { migAuto(t, db, reg); migDiffClean(t, db, reg) })
}

// TestCoherence_RelationsRoundTrip pins that an entity graph with a
// BelongsTo relation (FK column + constraint) migrates and then diffs clean:
// the FK column is a declared field, so DiffSchema must not want to re-add or
// drop it, and the topo-sorted CREATE TABLEs leave nothing pending.
func TestCoherence_RelationsRoundTrip(t *testing.T) { migCoherent(t, usersAndPostsRegistry()) }

func requireDropColumn(t *testing.T, db *sql.DB, dialect Dialect) {
	t.Helper()
	if dialect == DialectSQLite {
		if ver := migQueryStr(t, db, "SELECT sqlite_version()"); ver < "3.35" {
			t.Skipf("SQLite %s lacks DROP COLUMN", ver)
		}
	}
}

// TestDiffSchema_DropMarkedDestructive pins that a DROP COLUMN change carries
// Destructive=true while ADD COLUMN does not.
func TestDiffSchema_DropMarkedDestructive(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		migLegacyPostsTable(t, db)
		changes := migDiff(t, db, postsReg(migReqStr("title"), schema.Field{Name: "blurb", Type: schema.Text}))
		var sawDrop, sawAdd bool
		for _, c := range changes {
			if strings.Contains(c.SQL, "DROP COLUMN") {
				sawDrop = true
				checkTruef(t, c.Destructive, "DROP not marked Destructive: %+v", c)
			} else if strings.Contains(c.SQL, "ADD COLUMN") {
				sawAdd = true
				checkFalsef(t, c.Destructive, "ADD wrongly marked Destructive: %+v", c)
			}
		}
		wantTruef(t, sawDrop && sawAdd, "expected both ADD and DROP, got %+v", changes)
	})
}

// TestApplySchemaDiff_RefusesDestructive asserts the default Apply path rejects
// a change set containing a destructive change, returns a *DestructiveChangeError,
// and runs NO DDL (not even the safe changes alongside it).
func TestApplySchemaDiff_RefusesDestructive(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		seedPostsTable(t, db)
		migWantRefused(t, db, []SchemaChange{{Summary: "posts: add column views", SQL: "ALTER TABLE posts ADD COLUMN views INTEGER"}, {Summary: "posts: drop column title", SQL: "ALTER TABLE posts DROP COLUMN title", Destructive: true}})
		checkNoMapKey(t, liveColumns(t, db, "posts"), "views")
	})
}

// TestApplySchemaDiff_AllowsDestructiveOptIn asserts the opt-in path actually
// performs the destructive change.
func TestApplySchemaDiff_AllowsDestructiveOptIn(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, dialect Dialect) {
		requireDropColumn(t, db, dialect)
		migLegacyPostsTable(t, db)
		n, err := ApplySchemaDiffWithOptions(context.Background(), db, migDropLegacyChange, ApplyOptions{AllowDestructive: true})
		mustf(t, err, "ApplySchemaDiffWithOptions(allow)")
		wantEq(t, n, 1)
		checkNoMapKey(t, liveColumns(t, db, "posts"), "legacy")
	})
}

// TestApplySchemaDiff_DestructivePreservesData: a DROP COLUMN is refused without
// opt-in (data fully intact), and when opted-in removes only that column.
// Every row and every OTHER column's data survives. Real data, both dialects.
func TestApplySchemaDiff_DestructivePreservesData(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, dialect Dialect) {
		requireDropColumn(t, db, dialect)
		migLegacyPostsTable(t, db)
		migExec(t, db, `INSERT INTO posts (id, title, legacy) VALUES ($1,$2,$3)`, "p1", "keep1", "drop1")
		migExec(t, db, `INSERT INTO posts (id, title, legacy) VALUES ($1,$2,$3)`, "p2", "keep2", "drop2")
		wantErr(t, err2(ApplySchemaDiffWithOptions(context.Background(), db, migDropLegacyChange, ApplyOptions{})), "destructive DROP must be refused")
		wantEq(t, queryInt(t, db, `SELECT COUNT(*) FROM posts WHERE legacy IS NOT NULL`), 2)
		applyDestructive(t, db, migDropLegacyChange)
		wantEq(t, queryInt(t, db, `SELECT COUNT(*) FROM posts`), 2)
		wantEq(t, migQueryStr(t, db, `SELECT title FROM posts WHERE id = 'p1'`), "keep1")
		checkNoMapKey(t, liveColumns(t, db, "posts"), "legacy")
	})
}

// TestSqlType_DialectMatrix locks in the SQL types emitted per (FieldType,
// Dialect). The Postgres-specific changes (TIMESTAMPTZ, DOUBLE PRECISION,
// JSONB) are the load-bearing ones; SQLite-side rows pin behaviour we don't
// want to drift.
func TestSqlType_DialectMatrix(t *testing.T) {
	for _, c := range []struct {
		typ                      schema.FieldType
		wantSQLite, wantPostgres string
	}{
		{schema.String, "TEXT", "TEXT"}, {schema.Text, "TEXT", "TEXT"}, {schema.Int, "INTEGER", "BIGINT"},
		{schema.Float, "REAL", "DOUBLE PRECISION"}, {schema.Bool, "BOOLEAN", "BOOLEAN"},
		{schema.Decimal, "DECIMAL(19,4)", "DECIMAL(19,4)"}, {schema.Enum, "TEXT", "TEXT"},
		{schema.UUID, "TEXT", "TEXT"}, {schema.Timestamp, "DATETIME", "TIMESTAMPTZ"},
		{schema.Date, "DATE", "DATE"}, {schema.JSON, "TEXT", "JSONB"},
		{schema.Relation, "TEXT", "TEXT"}, {schema.Image, "TEXT", "TEXT"}, {schema.File, "TEXT", "TEXT"},
	} {
		f := schema.Field{Type: c.typ}
		checkEq(t, migrate.SQLType(f, DialectSQLite), c.wantSQLite, fmt.Sprint(c.typ)+"/sqlite")
		checkEq(t, migrate.SQLType(f, DialectPostgres), c.wantPostgres, fmt.Sprint(c.typ)+"/postgres")
	}
}

// TestColumnDefaultClause_AutoUUID pins the V3 #8 fix: AutoUUID columns
// on Postgres get DEFAULT gen_random_uuid() so raw-SQL INSERTs that
// omit the id column succeed instead of crashing with a NOT NULL
// constraint violation. SQLite has no built-in UUID generator,
// the column stays app-managed there.
func TestColumnDefaultClause_AutoUUID(t *testing.T) {
	f := schema.Field{Name: "id", Type: schema.String, AutoGenerate: schema.AutoUUID}
	checkEq(t, migrate.ColumnDefaultClause(f, DialectPostgres), " DEFAULT gen_random_uuid()")
	checkEq(t, migrate.ColumnDefaultClause(f, DialectSQLite), "")
}

// TestColumnDefaultClause_LiteralDefaultsStillWork guards the regression
// path: explicit f.Default values must continue to render via SQLDefault.
// The AutoUUID branch must not shadow them.
func TestColumnDefaultClause_LiteralDefaultsStillWork(t *testing.T) {
	for i, c := range []struct {
		f       schema.Field
		dialect Dialect
		want    string
	}{
		{schema.Field{Default: "hello"}, DialectPostgres, " DEFAULT 'hello'"}, {schema.Field{Default: 42}, DialectSQLite, " DEFAULT 42"},
		{schema.Field{Default: true}, DialectPostgres, " DEFAULT TRUE"}, {schema.Field{Default: true}, DialectSQLite, " DEFAULT 1"},
		{schema.Field{AutoGenerate: schema.AutoUUID, Default: "00000000-0000-0000-0000-000000000000"}, DialectPostgres, " DEFAULT '00000000-0000-0000-0000-000000000000'"},
		{schema.Field{Type: schema.String}, DialectPostgres, ""}, {schema.Field{Type: schema.String}, DialectSQLite, ""},
		{schema.Field{Type: schema.Timestamp, AutoGenerate: schema.AutoTimestamp}, DialectPostgres, ""},
	} {
		checkEq(t, migrate.ColumnDefaultClause(c.f, c.dialect), c.want, fmt.Sprintf("case %d", i))
	}
}

// TestSqlDefault_BoolDialectIdiom pins the bool rendering: SQLite keeps the
// historic 1/0 form, Postgres emits TRUE/FALSE so pg_dump round-trips
// idiomatically.
func TestSqlDefault_BoolDialectIdiom(t *testing.T) {
	for _, c := range []struct {
		v                        bool
		wantSQLite, wantPostgres string
	}{{true, "1", "TRUE"}, {false, "0", "FALSE"}} {
		checkEq(t, migrate.SQLDefault(schema.Field{Default: c.v}, DialectSQLite), c.wantSQLite)
		checkEq(t, migrate.SQLDefault(schema.Field{Default: c.v}, DialectPostgres), c.wantPostgres)
	}
}

// TestEnsureDatabase_PostgresCreates exercises the create-DB-if-absent path
// against a real Postgres: it creates a fresh database, is idempotent on a
// second call, and the new database is connectable.
func TestEnsureDatabase_PostgresCreates(t *testing.T) {
	base, err := resolvePostgresOnce()
	if err != nil {
		t.Skipf("no postgres available: %v", err)
	}
	u, err := url.Parse(strings.Replace(base, "@localhost:", "@127.0.0.1:", 1))
	if err != nil {
		t.Skipf("base DSN is not URL form (%v)", err)
	}
	dbName := "gofastr_ensure_" + strings.ToLower(newSchemaName(t))
	quoted := `"` + dbName + `"`
	adminU, targetU := *u, *u
	adminU.Path, targetU.Path = "/postgres", "/"+dbName
	admin, err := sql.Open("postgres", adminU.String())
	mustf(t, err, "open admin")
	defer admin.Close()
	_, _ = admin.Exec("DROP DATABASE IF EXISTS " + quoted)
	defer admin.Exec("DROP DATABASE IF EXISTS " + quoted)
	created, err := coremig.EnsureDatabase("postgres", targetU.String())
	mustf(t, err, "EnsureDatabase")
	wantTrue(t, created, "expected created=true")
	created2, err := coremig.EnsureDatabase("postgres", targetU.String())
	mustf(t, err, "EnsureDatabase (2nd)")
	wantFalse(t, created2, "expected created=false")
	ndb, err := sql.Open("postgres", targetU.String())
	mustf(t, err, "open new db")
	defer ndb.Close()
	mustf(t, ndb.Ping(), "ping new db")
}

func regOf(t *testing.T, ents ...*entity.Entity) *Registry {
	t.Helper()
	reg := NewRegistry()
	for _, e := range ents {
		mustf(t, reg.Register(e), "register %s", e.GetName())
	}
	return reg
}

// A key change onto columns the same diff adds copies those columns too.
// Leaving them out of the rebuild's copy left nothing to copy, so the
// rebuild skipped its INSERT and still dropped the old table: an opted-in
// apply emptied it. The two rows repeat the defaulted key, so the change
// must fail and keep them.
func TestKeyOntoAddedColumnsKeepsRows(t *testing.T) {
	migAutoEach(t, migReg("t", entity.EntityConfig{Fields: []schema.Field{migStr("note")}}.WithTimestamps(false)), func(t *testing.T, db *sql.DB) {
		execSQL(t, db, "INSERT INTO t (id, note) VALUES ('r1', 'one')", "INSERT INTO t (id, note) VALUES ('r2', 'two')")
		changes := migDiff(t, db, migReg("t", entity.EntityConfig{Fields: []schema.Field{{Name: "a", Type: schema.String, Required: true, Default: "x"}, {Name: "b", Type: schema.String, Required: true, Default: "y"}}, PrimaryKey: []string{"a", "b"}}.WithTimestamps(false)))
		err := err2(migrate.ApplySchemaDiffWithOptions(context.Background(), db, changes, migrate.ApplyOptions{AllowDestructive: true}))
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM t"), 2)
		wantErr(t, err, "key change over repeated keys applied")
		execSQL(t, db, "DELETE FROM t WHERE id = 'r2'")
		applyDestructive(t, db, changes)
		var a, b string
		mustf(t, db.QueryRow("SELECT a, b FROM t").Scan(&a, &b), "read carried row")
		wantFalsef(t, a != "x" || b != "y", "carried key = (%q, %q), want (x, y)", a, b)
	})
}

func cascadeParent(nType schema.FieldType) *entity.Entity {
	return migPlain("p", schema.Field{Name: "n", Type: nType})
}
func cascadeChild(cascade bool) *entity.Entity {
	cfg := entity.EntityConfig{Table: "c", Fields: []schema.Field{migStr("p_id")}}.WithTimestamps(false)
	if cascade {
		cfg.Relations = []entity.Relation{entity.BelongsTo("p", "p", "p_id").OnDeleteAction(entity.OnDeleteCascade)}
	}
	return entity.Define("c", cfg)
}

// The generate guard against a cascading SQLite rebuild read only the
// desired relations. Removing the child's CASCADE relation in the same
// change as a parent retype passed it, though the old constraint is still
// on the child table when the generated file rebuilds the parent: the
// runner's DROP TABLE deleted every child row.
func TestGenerateGuardsLiveCascade(t *testing.T) {
	db := openTestDB(t, DialectSQLite)
	oldReg := regOf(t, cascadeParent(schema.Int), cascadeChild(true))
	migAuto(t, db, oldReg)
	execSQL(t, db, "INSERT INTO p (id, n) VALUES ('p1', 1)", "INSERT INTO c (id, p_id) VALUES ('c1', 'p1')")
	up, down, _, err := migrate.GeneratePlan(migrate.Plan{Registry: regOf(t, cascadeParent(schema.Text), cascadeChild(false))}, migrate.SnapshotFromRegistry(oldReg, DialectSQLite), DialectSQLite)
	if err != nil {
		wantErrContains(t, err, "foreign keys in c would")
		return
	}
	m := coremig.New(db, coremig.WithDialect(DialectSQLite))
	must(t, m.Register(coremig.Migration{Version: 1, Name: "retype", Up: up, Down: down}))
	_ = m.Up(context.Background())
	wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM c"), 1)
}

func keyedParent(key ...string) *entity.Entity {
	return entity.Define("kp", entity.EntityConfig{Table: "kp", Fields: []schema.Field{migReqStr("a"), migReqStr("b")}, PrimaryKey: key}.WithTimestamps(false))
}
func keyedChild(fk1, fk2 string) *entity.Entity {
	return entity.Define("kc", entity.EntityConfig{Table: "kc", Fields: []schema.Field{migStr("x"), migStr("y")}, Relations: []entity.Relation{entity.BelongsTo("kp", "kp", fk1, fk2)}}.WithTimestamps(false))
}

// Reordering a referenced key: Postgres refused to drop the key
// constraint while the child's foreign key depended on it, so even an
// empty table failed to boot.
func TestReorderReferencedKeyBoots(t *testing.T) {
	migAutoEach(t, regOf(t, keyedParent("a", "b"), keyedChild("x", "y")), func(t *testing.T, db *sql.DB) {
		migAuto(t, db, regOf(t, keyedParent("b", "a"), keyedChild("y", "x")))
		execSQL(t, db, "INSERT INTO kp (a, b) VALUES ('1', '2')", "INSERT INTO kc (id, x, y) VALUES ('c1', '1', '2')")
		wantErr(t, err2(db.Exec("INSERT INTO kc (id, x, y) VALUES ('c2', '2', '1')")), "child accepted invalid parent tuple")
	})
}

// The same reorder through the diff and through a generated migration,
// with rows on Postgres: both detach the child's key, swap the parent's,
// and re-add the child's under the new pairing, keeping the rows.
func TestReorderReferencedKeyMigrates(t *testing.T) {
	oldReg, newReg := regOf(t, keyedParent("a", "b"), keyedChild("x", "y")), regOf(t, keyedParent("b", "a"), keyedChild("y", "x"))
	seed := func(t *testing.T, db *sql.DB) {
		migAuto(t, db, oldReg)
		execSQL(t, db, "INSERT INTO kp (a, b) VALUES ('1', '2')", "INSERT INTO kc (id, x, y) VALUES ('c1', '1', '2')")
	}
	check := func(t *testing.T, db *sql.DB) {
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM kc"), 1)
		wantErr(t, err2(db.Exec("INSERT INTO kc (id, x, y) VALUES ('c2', '2', '1')")), "child accepted invalid parent tuple")
	}
	t.Run("diff", func(t *testing.T) {
		forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
			seed(t, db)
			applyDestructive(t, db, migDiff(t, db, newReg))
			check(t, db)
			migDiffClean(t, db, newReg)
		})
	})
	t.Run("generate", func(t *testing.T) {
		db := openTestDB(t, DialectPostgres)
		seed(t, db)
		runGenerated(t, coremig.New(db, coremig.WithDialect(DialectPostgres)), DialectPostgres, 1, migrate.Plan{Registry: newReg}, migrate.SnapshotFromRegistry(oldReg, DialectPostgres))
		check(t, db)
	})
}

// A relation removed from an existing table leaves its foreign key behind.
// The diff reports dropping it as destructive, so it needs the opt-in.
func TestDiffDropsRemovedRelationKey(t *testing.T) {
	migAutoEach(t, regOf(t, cascadeParent(schema.Int), cascadeChild(true)), func(t *testing.T, db *sql.DB) {
		reg := regOf(t, cascadeParent(schema.Int), cascadeChild(false))
		changes := migDiff(t, db, reg)
		migWantRefused(t, db, changes)
		applyDestructive(t, db, changes)
		execSQL(t, db, "INSERT INTO c (id, p_id) VALUES ('c1', 'nowhere')")
		migDiffClean(t, db, reg)
	})
}

// Reversing the columns of a composite foreign key changes what it
// accepts, and the diff never compared foreign keys of an existing table:
// the old constraint kept refusing the newly valid tuple.
func TestDiffReportsForeignKeyReorder(t *testing.T) {
	migAutoEach(t, regOf(t, keyedParent("a", "b"), keyedChild("x", "y")), func(t *testing.T, db *sql.DB) {
		execSQL(t, db, "INSERT INTO kp (a, b) VALUES ('1', '2')", "INSERT INTO kc (id, x, y) VALUES ('c1', '1', '2')")
		reg := regOf(t, keyedParent("a", "b"), keyedChild("y", "x"))
		changes := migDiff(t, db, reg)
		wantFalse(t, len(changes) == 0, "DiffSchema reported nothing after FK reorder")
		execSQL(t, db, "DELETE FROM kc")
		applyDestructive(t, db, changes)
		execSQL(t, db, "INSERT INTO kc (id, x, y) VALUES ('c2', '2', '1')")
		wantErr(t, err2(db.Exec("INSERT INTO kc (id, x, y) VALUES ('c3', '1', '2')")), "old FK pairing still accepted")
		migDiffClean(t, db, reg)
	})
}

func usersAndPostsRegistry() *Registry {
	reg := NewRegistry()
	reg.Register(migPlain("users", migReqStr("name")))
	reg.Register(entity.Define("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{migReqStr("title"), migReqStr("author_id")}, Relations: []entity.Relation{entity.BelongsTo("author", "users", "author_id")}}.WithTimestamps(false)))
	return reg
}

func isFKError(err error) bool {
	return err != nil && (strings.Contains(strings.ToLower(err.Error()), "foreign key") || strings.Contains(strings.ToLower(err.Error()), "constraint"))
}

func TestMigrate_FK_BelongsToEnforced(t *testing.T) {
	migAutoEach(t, usersAndPostsRegistry(), func(t *testing.T, db *sql.DB) {
		err := err2(db.Exec("INSERT INTO posts(id, title, author_id) VALUES ($1, $2, $3)", "p1", "orphan", "no-such-user"))
		wantErr(t, err, "expected FK violation")
		wantTruef(t, isFKError(err), "expected FK error, got %v", err)
	})
}

func TestMigrate_FK_TopologicallySorted(t *testing.T) {
	migAutoEach(t, regOf(t,
		entity.Define("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{migReqStr("title"), migStr("author_id")}, Relations: []entity.Relation{entity.BelongsTo("author", "users", "author_id")}}.WithTimestamps(false)),
		migPlain("users", migReqStr("name")),
	), func(*testing.T, *sql.DB) {})
}

func TestMigrate_FK_MissingTarget_Errors(t *testing.T) {
	reg := migReg("posts", entity.EntityConfig{Fields: []schema.Field{migReqStr("title"), migStr("author_id")}, Relations: []entity.Relation{entity.BelongsTo("author", "users_does_not_exist", "author_id")}}.WithTimestamps(false))
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		wantErrContains(t, AutoMigrate(db, reg), "users_does_not_exist")
	})
}

func TestMigrate_FK_HasManyDoesNotAddSourceFK(t *testing.T) {
	migAutoEach(t, regOf(t,
		entity.Define("users", entity.EntityConfig{Table: "users", Fields: []schema.Field{migReqStr("name")}, Relations: []entity.Relation{entity.HasMany("posts", "posts", "author_id")}}.WithTimestamps(false)),
		entity.Define("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{migReqStr("title"), migStr("author_id")}, Relations: []entity.Relation{entity.BelongsTo("author", "users", "author_id")}}.WithTimestamps(false)),
	), func(t *testing.T, db *sql.DB) {
		migExec(t, db, "INSERT INTO users(id, name) VALUES ($1, $2)", "u1", "Alice")
		err := err2(db.Exec("INSERT INTO posts(id, title, author_id) VALUES ($1, $2, $3)", "p1", "orphan", "ghost-user"))
		wantErr(t, err, "expected FK violation")
		wantTruef(t, isFKError(err), "expected FK error, got %v", err)
		migExec(t, db, "INSERT INTO posts(id, title, author_id) VALUES ($1, $2, $3)", "p2", "valid", "u1")
	})
}

func TestMigrate_FK_OnDeleteCascade(t *testing.T) {
	migAutoEach(t, regOf(t,
		migPlain("users", migReqStr("name")),
		entity.Define("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{migReqStr("title"), migReqStr("author_id")}, Relations: []entity.Relation{entity.BelongsTo("author", "users", "author_id").OnDeleteAction(entity.OnDeleteCascade)}}.WithTimestamps(false)),
	), func(t *testing.T, db *sql.DB) {
		migExec(t, db, "INSERT INTO users(id, name) VALUES ($1, $2)", "u1", "Alice")
		migExec(t, db, "INSERT INTO posts(id, title, author_id) VALUES ($1, $2, $3)", "p1", "Post 1", "u1")
		migExec(t, db, "DELETE FROM users WHERE id = $1", "u1")
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM posts WHERE id = 'p1'"), 0)
	})
}

func TestMigrate_FK_AutoIndex(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, dialect Dialect) {
		migAuto(t, db, usersAndPostsRegistry())
		q := "SELECT COUNT(*) FROM pg_indexes WHERE indexname = 'idx_posts_author_id'"
		if dialect == DialectSQLite {
			q = "SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_posts_author_id'"
		}
		checkTrue(t, queryInt(t, db, q) > 0, "expected auto-created index idx_posts_author_id")
	})
}

func manyToManyPostsTagsReg() *Registry {
	reg := NewRegistry()
	reg.Register(entity.Define("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{migReqStr("title")}, Relations: []entity.Relation{entity.ManyToMany("tags", "tags", "post_tags", "post_id", "tag_id")}}.WithTimestamps(false)))
	reg.Register(migPlain("tags", migReqStr("name")))
	return reg
}

func TestMigrate_ManyToMany_PivotTable(t *testing.T) {
	migAutoEach(t, manyToManyPostsTagsReg(), func(t *testing.T, db *sql.DB) {
		migExec(t, db, "INSERT INTO posts(id, title) VALUES ($1, $2)", "p1", "Go")
		migExec(t, db, "INSERT INTO tags(id, name) VALUES ($1, $2)", "t1", "tech")
		migExec(t, db, "INSERT INTO post_tags(post_id, tag_id) VALUES ($1, $2)", "p1", "t1")
		migExec(t, db, "DELETE FROM posts WHERE id = $1", "p1")
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM post_tags WHERE post_id = 'p1'"), 0)
	})
}

func TestMigrate_SchemaDiff_PivotSecondaryIndex(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		var foundPivotTable, foundPivotIndex bool
		for _, ch := range migDiff(t, db, manyToManyPostsTagsReg()) {
			if strings.Contains(ch.Summary, "post_tags: create pivot table") {
				foundPivotTable = true
				checkEq(t, ch.Down, "DROP TABLE IF EXISTS post_tags")
			}
			if strings.Contains(ch.Summary, "post_tags: index tag_id") {
				foundPivotIndex = true
				checkEq(t, ch.Down, "DROP INDEX IF EXISTS idx_post_tags_tag_id")
			}
		}
		checkTrue(t, foundPivotTable, "expected pivot table change")
		checkTrue(t, foundPivotIndex, "expected pivot index change")
	})
}

// TestMigrate_Snapshot_ManyToMany_PivotTable asserts that SnapshotFromPlan and GeneratePlan
// include ManyToMany pivot tables and their secondary indexes with symmetric rollback.
func TestMigrate_Snapshot_ManyToMany_PivotTable(t *testing.T) {
	reg := manyToManyPostsTagsReg()
	snap := SnapshotFromPlan(migrate.Plan{Registry: reg}, DialectSQLite)
	wantFalse(t, snap.Tables["post_tags"] == nil, "expected post_tags in SnapshotFromPlan")
	wantFalse(t, snap.TableDDL["post_tags"] == "", "expected post_tags DDL in SnapshotFromPlan")
	up, down, next := migGen(t, reg, migrate.SchemaSnapshot{}, DialectSQLite)
	oaHasAll(t, up, "CREATE TABLE IF NOT EXISTS post_tags", "CREATE INDEX IF NOT EXISTS idx_post_tags_tag_id")
	oaHasAll(t, down, "DROP TABLE IF EXISTS post_tags", "DROP INDEX IF EXISTS idx_post_tags_tag_id")
	wantFalse(t, next.Tables["post_tags"] == nil, "expected post_tags in next snapshot")
}

func postsReg(fields ...schema.Field) *Registry {
	return migReg("posts", entity.EntityConfig{Fields: fields}.WithTimestamps(false))
}

// TestGenerate_FirstMigrationCreatesTable: from an empty snapshot, the first
// generation is a full CREATE TABLE with a DROP TABLE down.
func TestGenerate_FirstMigrationCreatesTable(t *testing.T) {
	up, down, next := migGen(t, postsReg(migReqStr("title")), emptySnap(), DialectSQLite)
	wantContains(t, up, "CREATE TABLE IF NOT EXISTS posts")
	wantContains(t, down, "DROP TABLE IF EXISTS posts")
	wantMapKey(t, next.Tables, "posts")
}

// TestGenerate_IncrementalAddColumn: a second generation against the prior
// snapshot emits ONLY the new column's ALTER, with a reversible drop.
func TestGenerate_IncrementalAddColumn(t *testing.T) {
	_, _, snap1 := migGen(t, postsReg(migReqStr("title")), emptySnap(), DialectSQLite)
	up, down, _ := migGen(t, postsReg(migReqStr("title"), schema.Field{Name: "views", Type: schema.Int}), snap1, DialectSQLite)
	wantNotContains(t, up, "CREATE TABLE")
	wantContains(t, up, "ADD COLUMN views")
	wantContains(t, down, "DROP COLUMN views")
}

// TestGenerate_NoChangesEmptyUp: regenerating with no schema change yields an
// empty up (nothing to write).
func TestGenerate_NoChangesEmptyUp(t *testing.T) {
	reg := postsReg(migReqStr("title"))
	_, _, snap := migGen(t, reg, emptySnap(), DialectSQLite)
	up, _, _ := migGen(t, reg, snap, DialectSQLite)
	wantEq(t, up, "")
}

// TestGenerate_DropTable: removing an entity emits a DROP TABLE with a CREATE
// TABLE down reconstructed from the snapshot.
func TestGenerate_DropTable(t *testing.T) {
	_, _, snap1 := migGen(t, postsReg(migReqStr("title")), emptySnap(), DialectSQLite)
	up, down, _ := migGen(t, NewRegistry(), snap1, DialectSQLite)
	wantContains(t, up, "DROP TABLE IF EXISTS posts")
	oaHasAll(t, down, "CREATE TABLE IF NOT EXISTS posts", "PRIMARY KEY", "NOT NULL")
}

// TestGenerate_DropTableFallback covers a snapshot written before TableDDL
// existed: the Down falls back to a (quoted) column-list reconstruction.
func TestGenerate_DropTableFallback(t *testing.T) {
	up, down, _ := migGen(t, NewRegistry(), migrate.SchemaSnapshot{Tables: map[string]map[string]string{"legacy": {"id": "TEXT", "name": "TEXT"}}}, DialectSQLite)
	wantContains(t, up, "DROP TABLE IF EXISTS legacy")
	oaHasAll(t, down, "CREATE TABLE IF NOT EXISTS legacy", "name TEXT")
}

// TestGenerate_AppliesAndRollsBackThroughRunner is the end-to-end proof: the
// generated Up/Down round-trips through the versioned runner on a real database
// (both dialects), apply, then roll back, then re-apply.
func TestGenerate_AppliesAndRollsBackThroughRunner(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, dialect Dialect) {
		m := coremig.New(db, coremig.WithDialect(dialect))
		snap1 := runGenerated(t, m, dialect, 1, migrate.Plan{Registry: postsReg(migReqStr("title"))}, emptySnap())
		runGenerated(t, m, dialect, 2, migrate.Plan{Registry: postsReg(migReqStr("title"), schema.Field{Name: "views", Type: schema.Int})}, snap1)
		migExec(t, db, "INSERT INTO posts (id, title, views) VALUES ($1, $2, $3)", "p1", "hi", 3)
		mustf(t, m.Down(context.Background(), 1), "Down(1)")
		cols := liveColumns(t, db, "posts")
		wantNoMapKey(t, cols, "views")
		wantMapKey(t, cols, "title")
		mustf(t, m.Up(context.Background()), "re-Up")
		wantMapKey(t, liveColumns(t, db, "posts"), "views")
	})
}

// TestSnapshot_RoundTripFile covers Load/Save persistence.
func TestSnapshot_RoundTripFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "schema.snapshot.json")
	empty, err := migrate.LoadSnapshot(path)
	mustf(t, err, "Load missing")
	wantEq(t, len(empty.Tables), 0)
	mustf(t, migrate.SaveSnapshot(path, migrate.SnapshotFromRegistry(postsReg(migStr("title")), DialectSQLite)), "Save")
	loaded, err := migrate.LoadSnapshot(path)
	mustf(t, err, "Load")
	wantMapKey(t, loaded.Tables["posts"], "title")
}

func indexInfo(t *testing.T, db *sql.DB, table string, dialect Dialect) map[string][]string {
	t.Helper()
	q, parse := "SELECT name, sql FROM sqlite_master WHERE type='index' AND tbl_name=? AND name NOT LIKE 'sqlite_%' AND sql IS NOT NULL", extractIndexCols
	if dialect == DialectPostgres {
		q = `SELECT i.relname, array_to_string(ARRAY(SELECT a.attname FROM pg_attribute a WHERE a.attrelid = i.oid ORDER BY a.attnum), ',') FROM pg_class t JOIN pg_index ix ON t.oid = ix.indrelid JOIN pg_class i ON i.oid = ix.indexrelid WHERE t.relname = $1 AND NOT ix.indisprimary`
		parse = func(s string) []string { return strings.Split(s, ",") }
	}
	rows, err := db.Query(q, table)
	mustf(t, err, "index query")
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var name, val string
		mustf(t, rows.Scan(&name, &val), "scan")
		out[name] = parse(val)
	}
	mustf(t, rows.Err(), "iterate rows")
	return out
}

func extractIndexCols(ddl string) []string {
	open, close := strings.LastIndex(ddl, "("), strings.LastIndex(ddl, ")")
	if open < 0 || close <= open {
		return nil
	}
	var out []string
	for _, p := range strings.Split(ddl[open+1:close], ",") {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func TestMigrate_Indices_CreateIndex(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, dialect Dialect) {
		migAuto(t, db, migReg("posts", entity.EntityConfig{Fields: []schema.Field{migReqStr("title"), migStr("status"), migStr("author_id")}, Indices: []entity.Index{{Columns: []string{"status"}}, {Columns: []string{"author_id", "status"}, Name: "idx_posts_author_status"}}}.WithTimestamps(false)))
		ix := indexInfo(t, db, "posts", dialect)
		oaHasKeys(t, ix, "idx_posts_status", "idx_posts_author_status")
		wantEq(t, len(ix["idx_posts_author_status"]), 2)
	})
}

func TestMigrate_Indices_UniqueEnforced(t *testing.T) {
	migAutoEach(t, migReg("posts", entity.EntityConfig{Fields: []schema.Field{migReqStr("slug")}, Indices: []entity.Index{{Columns: []string{"slug"}, Unique: true}}}.WithTimestamps(false)), func(t *testing.T, db *sql.DB) {
		migExec(t, db, "INSERT INTO posts(id, slug) VALUES ($1, $2)", "p1", "hello")
		wantErr(t, err2(db.Exec("INSERT INTO posts(id, slug) VALUES ($1, $2)", "p2", "hello")), "expected unique violation")
	})
}

func TestMigrate_Indices_Idempotent(t *testing.T) {
	reg := migReg("posts", entity.EntityConfig{Fields: []schema.Field{migStr("status")}, Indices: []entity.Index{{Columns: []string{"status"}}}}.WithTimestamps(false))
	migAutoEach(t, reg, func(t *testing.T, db *sql.DB) { migAuto(t, db, reg) })
}

// TestMigrate_Indices_ExpressionUniqueEnforced pins V3 #3: a functional
// index `UNIQUE(user_id, lower(food))` deduplicates case-insensitively,
// which the column-list form can't express. Tested by inserting two
// rows whose `food` differs only in case, the second must fail.
func TestMigrate_Indices_ExpressionUniqueEnforced(t *testing.T) {
	migAutoEach(t, migReg("triggers", entity.EntityConfig{Fields: []schema.Field{migReqStr("user_id"), migReqStr("food")}, Indices: []entity.Index{{Name: "uniq_triggers_user_lowerfood", Expression: "user_id, lower(food)", Unique: true}}}.WithTimestamps(false)), func(t *testing.T, db *sql.DB) {
		migExec(t, db, `INSERT INTO triggers(id, user_id, food) VALUES ($1, $2, $3)`, "t1", "u1", "Coffee")
		wantErr(t, err2(db.Exec(`INSERT INTO triggers(id, user_id, food) VALUES ($1, $2, $3)`, "t2", "u1", "COFFEE")), "expected functional-unique violation")
		migExec(t, db, `INSERT INTO triggers(id, user_id, food) VALUES ($1, $2, $3)`, "t3", "u2", "Coffee")
	})
}

// TestMigrate_Indices_ExpressionRequiresName pins the safety contract:
// expression indices can't auto-derive a name, so omitting Name must
// panic at startup rather than silently emit broken DDL.
func TestMigrate_Indices_ExpressionRequiresName(t *testing.T) {
	reg := migReg("triggers", entity.EntityConfig{Fields: []schema.Field{migStr("user_id"), migStr("food")}, Indices: []entity.Index{{Expression: "user_id, lower(food)", Unique: true}}}.WithTimestamps(false))
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) { mustPanic(t, func() { _ = AutoMigrate(db, reg) }) })
}

// TestMigrate_Indices_ExpressionRejectsStatementTerminator guards
// against the operator-pasted-SQL-statement footgun: a stray semicolon
// or comment in the expression must fail loud, not stitch a second
// statement into the CREATE INDEX output.
func TestMigrate_Indices_ExpressionRejectsStatementTerminator(t *testing.T) {
	for _, expr := range []string{"user_id, lower(food);", "user_id, lower(food) -- danger", "user_id /* comment */, lower(food)", "user_id, lower(food) */"} {
		t.Run(expr, func(t *testing.T) {
			reg := migReg("t", entity.EntityConfig{Fields: []schema.Field{migStr("user_id"), migStr("food")}, Indices: []entity.Index{{Name: "bad", Expression: expr, Unique: true}}}.WithTimestamps(false))
			forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) { mustPanic(t, func() { _ = AutoMigrate(db, reg) }) })
		})
	}
}

// enrollment is a join table that started keyed on a generated id and
// later declares the pair it links as its key.
func enrollment(composite bool) *entity.Entity {
	cfg := entity.EntityConfig{Table: "enrollments", Fields: []schema.Field{migReqStr("student_id"), migReqStr("course_id"), migStr("grade")}}.WithTimestamps(false)
	if composite {
		cfg.PrimaryKey = []string{"student_id", "course_id"}
	}
	return entity.Define("enrollment", cfg)
}

func enrollmentRegistry(t *testing.T, composite bool) *Registry {
	t.Helper()
	return regOf(t, enrollment(composite))
}

// A key change is destructive: ApplySchemaDiff refuses it, and with
// AllowDestructive the table moves to the new key with its rows intact.
func TestKeyChangeAppliesOnOptIn(t *testing.T) {
	migEnrollEach(t, func(t *testing.T, db *sql.DB) {
		execSQL(t, db, "INSERT INTO enrollments (id, student_id, course_id) VALUES ('r1', 's1', 'c1')", "INSERT INTO enrollments (id, student_id, course_id) VALUES ('r2', 's1', 'c2')")
		reg := enrollmentRegistry(t, true)
		changes := migDiff(t, db, reg)
		wantTruef(t, slices.ContainsFunc(changes, func(c SchemaChange) bool {
			return strings.Contains(c.Summary, "change primary key (id) → (student_id, course_id)") && c.Destructive
		}), "no destructive key change in %+v", changes)
		migWantRefused(t, db, changes)
		applyDestructive(t, db, changes)
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM enrollments"), 2)
		wantErr(t, err2(db.Exec("INSERT INTO enrollments (student_id, course_id) VALUES ('s1', 'c1')")), "repeated pair accepted")
		execSQL(t, db, "INSERT INTO enrollments (student_id, course_id) VALUES ('s2', 'c1')")
		migDiffClean(t, db, reg)
	})
}

// Rows that repeat the new key fail the change, and the table keeps its
// old key and its rows.
func TestKeyChangeRefusesRepeatedKeys(t *testing.T) {
	migEnrollEach(t, func(t *testing.T, db *sql.DB) {
		execSQL(t, db, "INSERT INTO enrollments (id, student_id, course_id) VALUES ('r1', 's1', 'c1')", "INSERT INTO enrollments (id, student_id, course_id) VALUES ('r2', 's1', 'c1')")
		changes := migDiff(t, db, enrollmentRegistry(t, true))
		wantErr(t, err2(migrate.ApplySchemaDiffWithOptions(context.Background(), db, changes, migrate.ApplyOptions{AllowDestructive: true})), "repeated pairs applied")
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM enrollments"), 2)
		execSQL(t, db, "INSERT INTO enrollments (id, student_id, course_id) VALUES ('r3', 's1', 'c1')")
	})
}

// Boot moves an empty table to the declared key, keeping the old key
// column (boot never drops one) and leaving it nullable.
func TestBootChangesEmptyTableKey(t *testing.T) {
	migEnrollEach(t, func(t *testing.T, db *sql.DB) {
		migAuto(t, db, enrollmentRegistry(t, true))
		wantMapKey(t, liveColumns(t, db, "enrollments"), "id")
		execSQL(t, db, "INSERT INTO enrollments (student_id, course_id) VALUES ('s1', 'c1')")
		wantErr(t, err2(db.Exec("INSERT INTO enrollments (student_id, course_id) VALUES ('s1', 'c1')")), "repeated pair accepted")
		migAuto(t, db, enrollmentRegistry(t, true))
	})
}

// A column that leaves the key and has no default loses the NOT NULL the
// key gave it; otherwise boot leaves a table that refuses every insert.
func TestBootKeyChangeFreesOldKey(t *testing.T) {
	migAutoEach(t, regOf(t, entity.Define("enrollment", entity.EntityConfig{Table: "enrollments", Fields: append(enrollment(true).Config.Fields, migStr("code")), PrimaryKey: []string{"code"}}.WithTimestamps(false))), func(t *testing.T, db *sql.DB) {
		migAuto(t, db, enrollmentRegistry(t, true))
		execSQL(t, db, "INSERT INTO enrollments (student_id, course_id) VALUES ('s1', 'c1')")
	})
}

// Boot refuses to change the key of a table that has rows.
func TestBootRefusesPopulatedKeyChange(t *testing.T) {
	migEnrollEach(t, func(t *testing.T, db *sql.DB) {
		execSQL(t, db, "INSERT INTO enrollments (id, student_id, course_id) VALUES ('r1', 's1', 'c1')")
		wantErrContains(t, AutoMigrate(db, enrollmentRegistry(t, true)), "has rows")
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM enrollments"), 1)
	})
}

// A table with rows and no primary key fails the boot and keeps its rows:
// nothing holds the declared key unique. The fix the error names, the
// schema diff applied with AllowDestructive, adds the key.
func TestBootRefusesKeylessPopulatedTable(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db, "CREATE TABLE enrollments (student_id TEXT NOT NULL, course_id TEXT NOT NULL, grade TEXT)", "INSERT INTO enrollments (student_id, course_id) VALUES ('s1', 'c1')")
		reg := enrollmentRegistry(t, true)
		err := AutoMigrate(db, reg)
		wantErrContains(t, err, "has rows and no primary key")
		wantErrContains(t, err, "gofastr migrate generate")
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM enrollments"), 1)
		applyDestructive(t, db, migDiff(t, db, reg))
		wantErr(t, err2(db.Exec("INSERT INTO enrollments (student_id, course_id) VALUES ('s1', 'c1')")), "repeated pair accepted")
		migAuto(t, db, reg)
	})
}

// A generated migration carries the key change, from a snapshot that
// records keys. A snapshot written before keys were recorded generates no
// key change; boot is the check for those.
func TestGenerateKeyChange(t *testing.T) {
	for _, d := range []struct {
		dialect migrate.Dialect
		want    string
	}{{migrate.DialectPostgres, "ADD PRIMARY KEY (student_id, course_id)"}, {migrate.DialectSQLite, "PRIMARY KEY (student_id, course_id)"}} {
		t.Run(fmt.Sprint(d.dialect), func(t *testing.T) {
			prev := migrate.SnapshotFromRegistry(enrollmentRegistry(t, false), d.dialect)
			wantTruef(t, slices.Equal(prev.PrimaryKeys["enrollments"], []string{"id"}), "snapshot PK = %v", prev.PrimaryKeys["enrollments"])
			up, _, next := migGen(t, enrollmentRegistry(t, true), prev, d.dialect)
			wantContains(t, up, d.want)
			wantEq(t, len(next.PrimaryKeys["enrollments"]), 2)
			prev.PrimaryKeys = nil
			up, _, _ = migGen(t, enrollmentRegistry(t, true), prev, d.dialect)
			wantNotContains(t, up, "PRIMARY KEY")
		})
	}
}

// Two versions of one entity share one table, so they must declare the
// same key.
func TestVersionsShareOneKey(t *testing.T) {
	mustPanicContains(t, "same primary key", func() {
		app := NewApp(WithoutDefaultMiddleware())
		app.Entity("enrollments", entity.EntityConfig{Table: "enrollments", Fields: enrollment(false).Config.Fields}.WithTimestamps(false))
		app.Entity("enrollmentsPaired", entity.EntityConfig{Table: "enrollments", Fields: enrollment(true).Config.Fields, PrimaryKey: []string{"student_id", "course_id"}}.WithTimestamps(false))
	})
}

// Postgres folds unquoted names, so keys that differ only in case are one
// key.
func TestVersionsKeyCaseFolds(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware())
	app.Entity("items", entity.EntityConfig{Table: "items", Fields: []schema.Field{migStr("code")}, PrimaryKey: []string{"code"}}.WithTimestamps(false))
	app.Entity("itemsCased", entity.EntityConfig{Table: "items", Fields: []schema.Field{migStr("Code")}, PrimaryKey: []string{"Code"}}.WithTimestamps(false))
}

func keyed(t *testing.T, fields []schema.Field, key []string, renames map[string]string) *Registry {
	t.Helper()
	return regOf(t, entity.Define("item", entity.EntityConfig{Table: "items", Fields: fields, PrimaryKey: key, Renames: renames}.WithTimestamps(false)))
}
func applyDestructive(t *testing.T, db *sql.DB, changes []migrate.SchemaChange) {
	t.Helper()
	mustf(t, err2(migrate.ApplySchemaDiffWithOptions(context.Background(), db, changes, migrate.ApplyOptions{AllowDestructive: true})), "apply %+v", changes)
}

// The diff reads the live key under the names the renames give it: a key
// column rename alone is no key change, and a rename beside a key change
// alters the renamed column.
func TestKeyChangeFollowsRenames(t *testing.T) {
	migAutoEach(t, keyed(t, []schema.Field{migReqStr("code"), migReqStr("bin")}, []string{"code"}, nil), func(t *testing.T, db *sql.DB) {
		execSQL(t, db, "INSERT INTO items (code, bin) VALUES ('a', 'x')")
		changes := migDiff(t, db, keyed(t, []schema.Field{migReqStr("sku"), migReqStr("bin")}, []string{"sku"}, map[string]string{"code": "sku"}))
		for _, c := range changes {
			wantFalsef(t, c.Destructive, "key column rename diffed as destructive: %+v", changes)
		}
		applyDestructive(t, db, changes)
		applyDestructive(t, db, migDiff(t, db, keyed(t, []schema.Field{migReqStr("ref"), migReqStr("bin")}, []string{"ref", "bin"}, map[string]string{"sku": "ref"})))
		wantErr(t, err2(db.Exec("INSERT INTO items (ref, bin) VALUES ('a', 'x')")), "repeated (ref, bin) accepted")
		execSQL(t, db, "INSERT INTO items (ref, bin) VALUES ('a', 'y')")
	})
}

// A Postgres key change's Down restores the old key and the nullability
// the new key took away.
func TestKeyChangeDownRestoresKey(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, d Dialect) {
		if d != migrate.DialectPostgres {
			t.Skip("SQLite rebuilds the table and ships no Down")
		}
		fields := []schema.Field{migReqStr("a"), migStr("b")}
		migAuto(t, db, keyed(t, fields, []string{"a"}, nil))
		execSQL(t, db, "INSERT INTO items (a, b) VALUES ('1', 'x')")
		changes := migDiff(t, db, keyed(t, fields, []string{"b"}, nil))
		applyDestructive(t, db, changes)
		for _, c := range slices.Backward(changes) {
			wantFalsef(t, c.Down == "", "no Down for %q", c.Summary)
			execSQL(t, db, c.Down)
		}
		execSQL(t, db, "INSERT INTO items (a) VALUES ('2')")
		wantErr(t, err2(db.Exec("INSERT INTO items (a) VALUES ('1')")), "repeated a accepted after Down")
	})
}

// Moving off a key column the entity no longer declares drops the column
// and its values, so the generated migration has no Down: re-adding an
// empty id beside the new key would roll back to neither schema.
func TestKeyChangeOffDroppedColumnHasNoDown(t *testing.T) {
	for _, d := range []migrate.Dialect{migrate.DialectPostgres, migrate.DialectSQLite} {
		t.Run(fmt.Sprint(d), func(t *testing.T) {
			up, down, _ := migGen(t, enrollmentRegistry(t, true), migrate.SnapshotFromRegistry(enrollmentRegistry(t, false), d), d)
			wantContains(t, up, "PRIMARY KEY (student_id, course_id)")
			wantEq(t, down, "")
		})
	}
}

// EagerLoad names a mixed-case key the way the DDL wrote it, unquoted, so
// Postgres folds both to the same column.
func TestEagerLoadMixedCaseKey(t *testing.T) {
	skus := entity.Define("skus", entity.EntityConfig{Fields: []schema.Field{migStr("Sku"), migStr("name")}, PrimaryKey: []string{"Sku"}}.WithTimestamps(false))
	lines := entity.Define("lines", entity.EntityConfig{Fields: []schema.Field{migStr("Code"), migStr("sku_id")}, PrimaryKey: []string{"Code"}, Relations: []entity.Relation{entity.BelongsTo("sku", "skus", "sku_id")}}.WithTimestamps(false))
	reg := regOf(t, skus, lines)
	migAutoEach(t, reg, func(t *testing.T, db *sql.DB) {
		execSQL(t, db, "INSERT INTO skus (sku, name) VALUES ('k1', 'Bolt')", "INSERT INTO lines (code, sku_id) VALUES ('l1', 'k1')")
		got, err := EagerLoad(context.Background(), db, lines, lines.Config.Relations, []string{"l1"}, reg)
		mustf(t, err, "EagerLoad")
		sku, _ := got["l1"]["sku"].(map[string]any)
		var key any
		for k, v := range sku {
			if strings.EqualFold(k, "sku") {
				key = v
			}
		}
		wantFalsef(t, sku["name"] != "Bolt" || key != "k1", "belongs_to on mixed-case key = %v", got["l1"]["sku"])
	})
}

// Two entities on one table render the same key change; when only one of
// them drops the old key column, the migration still has no Down.
func TestSharedTableKeyChangeHasNoDown(t *testing.T) {
	prev := migrate.SnapshotFromRegistry(keyed(t, []schema.Field{migStr("code"), migStr("b")}, []string{"code"}, nil), migrate.DialectPostgres)
	reg := regOf(t,
		entity.Define("a_full", entity.EntityConfig{Table: "items", Fields: []schema.Field{migStr("code"), migStr("b")}, PrimaryKey: []string{"b"}}.WithTimestamps(false)),
		entity.Define("z_partial", entity.EntityConfig{Table: "items", Fields: []schema.Field{migStr("b")}, PrimaryKey: []string{"b"}}.WithTimestamps(false)),
	)
	up, down, _ := migGen(t, reg, prev, migrate.DialectPostgres)
	wantContains(t, up, "DROP COLUMN code")
	wantEq(t, down, "")
}

// A key change that keeps every old key column keeps its Down.
func TestKeyChangeKeepingColumnsHasDown(t *testing.T) {
	fields := []schema.Field{migReqStr("a"), migStr("b")}
	_, down, _ := migGen(t, keyed(t, fields, []string{"a", "b"}, nil), migrate.SnapshotFromRegistry(keyed(t, fields, []string{"a"}, nil), migrate.DialectPostgres), migrate.DialectPostgres)
	wantContains(t, down, "ADD PRIMARY KEY (a)")
}

// A key that turns composite while another entity holds a foreign key to
// it is refused before anything changes, for an existing child too.
func TestCompositeBelongsToTargetRefused(t *testing.T) {
	withChild := func(composite bool) *Registry {
		reg := enrollmentRegistry(t, composite)
		must(t, reg.Register(entity.Define("grade", entity.EntityConfig{Table: "grades", Fields: []schema.Field{migStr("enrollment_id")}, Relations: []entity.Relation{entity.BelongsTo("enrollment", "enrollment", "enrollment_id")}}.WithTimestamps(false))))
		return reg
	}
	migAutoEach(t, withChild(false), func(t *testing.T, db *sql.DB) {
		wantErrIs(t, AutoMigrate(db, withChild(true)), entity.ErrCompositeKey)
		wantErrIs(t, err2(DiffSchema(context.Background(), db, withChild(true))), entity.ErrCompositeKey)
	})
}

func autoMigrateSchoolRelation(t *testing.T, rel entity.Relation) error {
	t.Helper()
	ents := schoolEntities(nil)
	ents[0].Config.Relations[1] = rel
	return AutoMigrate(openTestDB(t, DialectSQLite), regOf(t, ents...))
}

// A many_to_many through a join entity that lacks one of the two link
// columns is refused at boot: the migrator creates no pivot for it.
func TestJoinEntityMissingLinkColumn(t *testing.T) {
	wantErrContains(t, autoMigrateSchoolRelation(t, entity.ManyToMany("courses", "course", "enrollments", "student_id", "class_id")), `declares no column "class_id"`)
}

// A Through spelled main.enrollments may be the enrollments join entity's
// table, so it is refused at boot instead of read past the join entity's
// gates (2026-10-27 D9).
func TestJoinEntityThroughSchemaSpelling(t *testing.T) {
	wantErrContains(t, autoMigrateSchoolRelation(t, entity.ManyToMany("courses", "course", "main.enrollments", "student_id", "course_id")), "spell them the same")
}

func mixedCaseRegistry() *Registry {
	reg := NewRegistry()
	reg.Register(migPlain("MixedAccount", migReqStr("AccountName")))
	reg.Register(entity.Define("MixedUser", entity.EntityConfig{Table: "MixedUser", Fields: []schema.Field{migReqStr("UserName"), migReqStr("AccountId")}, Relations: []entity.Relation{entity.BelongsTo("Account", "MixedAccount", "AccountId")}, Indices: []entity.Index{{Name: "uq_mixeduser_username", Columns: []string{"UserName"}, Unique: true}}}.WithTimestamps(false)))
	return reg
}

// TestMigrate_MixedCaseIndexAndFK verifies that AutoMigrate emits index and FK
// DDL that agrees with the (case-folded) CREATE TABLE on Postgres, and that a
// CRUD round-trip through the migrated schema works. Invisible on SQLite
// (case-insensitive identifiers); the bug only surfaces on Postgres.
func TestMigrate_MixedCaseIndexAndFK(t *testing.T) {
	migAutoEach(t, mixedCaseRegistry(), func(t *testing.T, db *sql.DB) {
		migExec(t, db, "INSERT INTO MixedAccount(id, AccountName) VALUES ($1, $2)", "a1", "acme")
		migExec(t, db, "INSERT INTO MixedUser(id, UserName, AccountId) VALUES ($1, $2, $3)", "u1", "alice", "a1")
		wantErr(t, err2(db.Exec("INSERT INTO MixedUser(id, UserName, AccountId) VALUES ($1, $2, $3)", "u2", "alice", "a1")), "expected unique-index violation")
		wantEq(t, migQueryStr(t, db, "SELECT UserName FROM MixedUser WHERE id = $1", "u1"), "alice")
	})
}

// TestMigrate_MixedCaseTableExistsBulk covers mig-2: after a mixed-case table
// is created (folded to lowercase in pg_tables on Postgres), TableExistsBulk
// must still report it as existing when queried by its original mixed-case
// name. Otherwise AutoMigrate believes the table is missing and re-attempts
// CREATE/index DDL on every boot. Keyed by the requested name so the
// AutoMigrate caller's existing[ent.GetTable()] lookup hits.
func TestMigrate_MixedCaseTableExistsBulk(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, dialect Dialect) {
		migAuto(t, db, mixedCaseRegistry())
		existing, err := migrate.TableExistsBulk(context.Background(), db, []string{"MixedAccount", "MixedUser"}, dialect)
		mustf(t, err, "TableExistsBulk")
		checkTrue(t, existing["MixedAccount"], "MixedAccount should exist")
		checkTrue(t, existing["MixedUser"], "MixedUser should exist")
	})
}

func bootTickets(t *testing.T, db *sql.DB, fields ...schema.Field) {
	t.Helper()
	app := NewApp(WithDB(db))
	app.Entity("tickets", entity.EntityConfig{Table: "tickets", Fields: fields}.WithTimestamps(false))
	covStartAndStop(t, app)()
}

// TestRepeatedStartsPreserveExistingRows closes the second of the two
// highest-value next moves the 2026-07-26 backend eval left open:
//
//	"GoFastr run two also lost the original grader-created ticket after
//	 repeated post-migration starts, while run one preserved it."
//
// A row disappearing on restart is the worst failure class in the framework
// and it had no regression net at all, nothing in framework/ or cmd/ booted
// an app twice against a populated database and checked the rows were still
// there. The nondeterminism between the eval's two runs is exactly what a test
// like this is for: it either holds every time or it does not hold.
//
// The sequence is the eval's: seed a row, restart unchanged, evolve the schema
// the way the maintenance ticket did, then restart repeatedly on the evolved
// schema. The row must survive all of it, with its data intact, a surviving
// row whose title was blanked is the same bug wearing a different hat.
//
// This passed the first time it was run, which for a data-loss guard is a
// reason for suspicion rather than confidence, so both tests here were
// mutation-checked: deleting all rows before restart #3 fails the first with
// "after post-migration restart #3: 0 rows, want 1", and deleting ten of fifty
// between boots fails the second with "40 rows, want 50". The assertions are
// live, not vacuous.
//
// Limitation, stated rather than papered over: a "restart" here is a fresh App
// over the same *sql.DB, not a new OS process reopening the file. That covers
// the auto-migration path, which is where the reported loss occurred, but it
// does not cover anything that depends on the connection itself being new.
func TestRepeatedStartsPreserveExistingRows(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		bootTickets(t, db, migReqStr("title"))
		migExec(t, db, `INSERT INTO tickets (id, title) VALUES ($1, $2)`, "t-grader", "grader-created")
		wantEq(t, queryInt(t, db, `SELECT COUNT(*) FROM tickets`), 1)
		bootTickets(t, db, migReqStr("title"))
		wantEq(t, queryInt(t, db, `SELECT COUNT(*) FROM tickets`), 1)
		for range 5 {
			bootTickets(t, db, migReqStr("title"), migStr("priority"))
			wantEq(t, queryInt(t, db, `SELECT COUNT(*) FROM tickets`), 1)
		}
		wantEq(t, migQueryStr(t, db, `SELECT title FROM tickets`), "grader-created")
	})
}

// The same guarantee for many rows: a migration that rebuilds a table can
// truncate it partway rather than wholesale, which a single-row check misses.
func TestRepeatedStartsPreserveEveryRow(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		bootTickets(t, db, migReqStr("title"))
		const seeded = 50
		for i := range seeded {
			title := fmt.Sprintf("ticket-%03d", i)
			migExec(t, db, `INSERT INTO tickets (id, title) VALUES ($1, $2)`, title, title)
		}
		wantEq(t, queryInt(t, db, `SELECT COUNT(*) FROM tickets`), seeded)
		bootTickets(t, db, migReqStr("title"), migStr("priority"))
		bootTickets(t, db, migReqStr("title"), migStr("priority"))
		got := txQueryCols(t, db, `SELECT title FROM tickets ORDER BY title`)
		wantEq(t, len(got), seeded)
		for i := range seeded {
			wantEq(t, got[i], fmt.Sprintf("ticket-%03d", i))
		}
	})
}

func emptySnap() migrate.SchemaSnapshot {
	return migrate.SchemaSnapshot{Tables: map[string]map[string]string{}}
}
func migRoutineF(body string) migrate.Routine {
	return migrate.Routine{Name: "f", Up: "CREATE OR REPLACE FUNCTION f() RETURNS int AS $$ " + body + " $$ LANGUAGE sql", Down: "DROP FUNCTION IF EXISTS f()"}
}

// TestRoutine_GenerateNew: a brand-new routine emits its Up forward and its
// Down for rollback, and lands in the snapshot.
func TestRoutine_GenerateNew(t *testing.T) {
	up, down, next := migGenPlan(t, migrate.Plan{Routines: []migrate.Routine{migRoutineF("SELECT 1")}}, emptySnap(), DialectPostgres)
	wantContains(t, up, "CREATE OR REPLACE FUNCTION f")
	wantContains(t, down, "DROP FUNCTION IF EXISTS f")
	wantFalse(t, next.Routines["f"].Up == "", "routine not recorded in next snapshot")
}

// TestRoutine_GenerateChangedRestoresPrevious: a changed routine emits the new
// body forward and the PREVIOUS body as the Down (true reversibility).
func TestRoutine_GenerateChangedRestoresPrevious(t *testing.T) {
	prev := emptySnap()
	r1 := migRoutineF("SELECT 1")
	prev.Routines = map[string]migrate.RoutineDef{"f": {Up: r1.Up, Down: r1.Down}}
	up, down, _ := migGenPlan(t, migrate.Plan{Routines: []migrate.Routine{migRoutineF("SELECT 2")}}, prev, DialectPostgres)
	wantContains(t, up, "SELECT 2")
	wantContains(t, down, "SELECT 1")
}

// TestRoutine_GenerateRemoved: removing a routine drops it forward and recreates
// it on rollback.
func TestRoutine_GenerateRemoved(t *testing.T) {
	prev := emptySnap()
	r1 := migRoutineF("SELECT 1")
	prev.Routines = map[string]migrate.RoutineDef{"f": {Up: r1.Up, Down: r1.Down}}
	up, down, _ := migGenPlan(t, migrate.Plan{}, prev, DialectPostgres)
	wantContains(t, up, "DROP FUNCTION IF EXISTS f")
	wantContains(t, down, "CREATE OR REPLACE FUNCTION f")
}

// TestRoutine_GenerateUnchanged: regenerating with no change produces nothing.
func TestRoutine_GenerateUnchanged(t *testing.T) {
	plan := migrate.Plan{Routines: []migrate.Routine{{Name: "f", Up: "CREATE VIEW v AS SELECT 1", Down: "DROP VIEW v"}}}
	_, _, snap := migGenPlan(t, plan, emptySnap(), DialectPostgres)
	up, _, _ := migGenPlan(t, plan, snap, DialectPostgres)
	wantEq(t, up, "")
}

// TestRoutine_OrderingTableThenRoutine: when a migration creates a table AND a
// routine, the Down must drop the routine BEFORE the table it depends on.
func TestRoutine_OrderingTableThenRoutine(t *testing.T) {
	plan := migrate.Plan{
		Registry: migReg("widgets", entity.EntityConfig{Fields: []schema.Field{{Name: "n", Type: schema.Int}}}.WithTimestamps(false)),
		Routines: []migrate.Routine{{Name: "widgets_view", Up: "CREATE VIEW widgets_view AS SELECT * FROM widgets", Down: "DROP VIEW widgets_view"}},
	}
	up, down, _ := migGenPlan(t, plan, emptySnap(), DialectPostgres)
	wantTrue(t, strings.Index(up, "CREATE TABLE") < strings.Index(up, "widgets_view"), "up must create table before view")
	wantTrue(t, strings.Index(down, "DROP VIEW widgets_view") < strings.Index(down, "DROP TABLE"), "down must drop view before table")
}

// TestRoutine_AutoMigratePostgres exercises a real stored function end-to-end:
// AutoMigratePlanContext creates it (idempotently) and it's callable.
func TestRoutine_AutoMigratePostgres(t *testing.T) {
	db := openTestDB(t, DialectPostgres)
	plan := migrate.Plan{Routines: []migrate.Routine{{Name: "double_it", Up: "CREATE OR REPLACE FUNCTION double_it(x integer) RETURNS integer AS $$ BEGIN RETURN x * 2; END; $$ LANGUAGE plpgsql", Down: "DROP FUNCTION IF EXISTS double_it(integer)"}}}
	migPlan(t, db, plan)
	migPlan(t, db, plan)
	wantEq(t, queryInt(t, db, "SELECT double_it(21)"), 42)
}

// TestRoutine_GeneratedAppliesAndRollsBack proves a generated routine migration
// round-trips through the runner on real Postgres: apply (function exists),
// roll back (function gone).
func TestRoutine_GeneratedAppliesAndRollsBack(t *testing.T) {
	db := openTestDB(t, DialectPostgres)
	plan := migrate.Plan{Routines: []migrate.Routine{{Name: "greet", Up: "CREATE OR REPLACE FUNCTION greet() RETURNS text AS $$ SELECT 'hi'::text $$ LANGUAGE sql", Down: "DROP FUNCTION IF EXISTS greet()"}}}
	m := coremig.New(db, coremig.WithDialect(coremig.DialectPostgres))
	runGenerated(t, m, DialectPostgres, 1, plan, emptySnap())
	wantEq(t, migQueryStr(t, db, "SELECT greet()"), "hi")
	mustf(t, m.Down(context.Background(), 1), "Down")
	wantErr(t, db.QueryRow("SELECT greet()").Scan(new(string)), "greet() should not exist after rollback")
}

// TestRunner_UpDownStatusCycle is the end-to-end happy path on both engines.
func TestRunner_UpDownStatusCycle(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, dialect Dialect) {
		ctx, m := context.Background(), coremig.New(db, coremig.WithDialect(dialect))
		m.Register(coremig.Migration{Version: 1, Name: "users", Up: "CREATE TABLE rt_users (id INTEGER PRIMARY KEY)", Down: "DROP TABLE rt_users"})
		m.Register(coremig.Migration{Version: 2, Name: "email", Up: "ALTER TABLE rt_users ADD COLUMN email TEXT", Down: "ALTER TABLE rt_users DROP COLUMN email"})
		mustf(t, m.Up(ctx), "Up")
		st, err := m.Status(ctx)
		mustf(t, err, "Status")
		wantEq(t, len(st.Applied), 2)
		wantEq(t, len(st.Pending), 0)
		for _, rec := range st.Applied {
			checkFalsef(t, rec.Checksum == "", "version %d empty checksum", rec.Version)
		}
		mustf(t, m.Down(ctx, 1), "Down(1)")
		st, _ = m.Status(ctx)
		wantFalsef(t, len(st.Applied) != 1 || st.Applied[0].Version != 1, "expected version 1 still applied, got %+v", st.Applied)
	})
}

// TestRunner_ChecksumDrift proves drift detection works on real Postgres too.
func TestRunner_ChecksumDrift(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, dialect Dialect) {
		ctx, m := context.Background(), coremig.New(db, coremig.WithDialect(dialect))
		m.Register(coremig.Migration{Version: 1, Name: "t", Up: "CREATE TABLE rt_drift (id INTEGER)", Down: "DROP TABLE rt_drift"})
		mustf(t, m.Up(ctx), "Up")
		m2 := coremig.New(db, coremig.WithDialect(dialect))
		m2.Register(coremig.Migration{Version: 1, Name: "t", Up: "CREATE TABLE rt_drift (id INTEGER, more INTEGER)", Down: "DROP TABLE rt_drift"})
		_, ok := errors.AsType[*coremig.ChecksumMismatchError](m2.Up(ctx))
		wantTrue(t, ok, "expected ChecksumMismatchError")
	})
}

// TestRunner_NoTxDirtyAndForce proves the no-transaction dirty marker and
// Force recovery work on real Postgres too.
func TestRunner_NoTxDirtyAndForce(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, dialect Dialect) {
		ctx, m := context.Background(), coremig.New(db, coremig.WithDialect(dialect))
		m.Register(coremig.Migration{Version: 1, Name: "halfway", NoTransaction: true, Up: "CREATE TABLE rt_half (id INTEGER); INSERT INTO rt_missing VALUES (1)", Down: "DROP TABLE IF EXISTS rt_half"})
		wantErr(t, m.Up(ctx), "expected no-tx migration to fail")
		wantErrIs(t, m.Up(ctx), coremig.ErrDirty)
		mustf(t, m.Force(ctx, 1, true), "Force")
		mustf(t, m.Up(ctx), "Up after Force")
	})
}

// TestAutoMigrate_Atomic asserts the whole run is one transaction: if a later
// entity's DDL fails, the earlier entities' tables are rolled back too rather
// than leaving a half-migrated schema. We force a failure by declaring an
// entity whose index references a non-existent column, which the engine
// rejects when CREATE INDEX runs.
func TestAutoMigrate_Atomic(t *testing.T) {
	reg := regOf(t, migPlain("aaa", migStr("name")), migPlain("zzz", schema.Field{Name: "bad", Type: schema.String, RawType: "TEXT))"}))
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		wantErr(t, AutoMigrate(db, reg), "expected AutoMigrate to fail")
		migWantNoTable(t, db, "aaa")
		migWantNoTable(t, db, "zzz")
	})
}

// TestAutoMigrate_Cancellable asserts AutoMigrateContext honours a cancelled
// context instead of charging ahead, important so a shutdown mid-boot doesn't
// hang on a stuck migration.
func TestAutoMigrate_Cancellable(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	wantErrIs(t, AutoMigrateContext(ctx, openTestDB(t, DialectSQLite), migReg("thing", entity.EntityConfig{Fields: []schema.Field{migStr("name")}}.WithTimestamps(false))), context.Canceled)
}

// TestAutoMigrate_AdvisoryLockExcludes proves the Postgres advisory lock
// actually serializes: while a competing session holds the migration lock,
// AutoMigrateContext blocks and (here) times out rather than running DDL
// concurrently. SQLite has no advisory lock, so this is Postgres-only.
func TestAutoMigrate_AdvisoryLockExcludes(t *testing.T) {
	db, holderDB := openTestDB(t, DialectPostgres), openTestDB(t, DialectPostgres)
	holder, err := holderDB.Conn(context.Background())
	mustf(t, err, "conn")
	defer holder.Close()
	mustf(t, err2(holder.ExecContext(context.Background(), "SELECT pg_advisory_lock($1)", coremig.AdvisoryLockKey)), "hold lock")
	defer holder.ExecContext(context.Background(), "SELECT pg_advisory_unlock($1)", coremig.AdvisoryLockKey)
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()
	start := time.Now()
	wantErr(t, AutoMigrateContext(ctx, db, migReg("locked_thing", entity.EntityConfig{Fields: []schema.Field{migStr("name")}}.WithTimestamps(false))), "AutoMigrate acquired held lock")
	wantFalsef(t, time.Since(start) < 500*time.Millisecond, "returned in %v without blocking", time.Since(start))
	migWantNoTable(t, db, "locked_thing")
}

// TestRawTable_ExactColumns: a raw Table migrates with EXACTLY its declared
// columns, no auto-injected id/created_at/updated_at.
func TestRawTable_ExactColumns(t *testing.T) {
	reg := regOf(t, migrate.Table{Name: "user_roles", Columns: []migrate.Column{{Name: "user_id", Type: schema.String, NotNull: true}, {Name: "role", Type: schema.String, NotNull: true}}, Indices: []entity.Index{{Name: "ux_user_roles", Columns: []string{"user_id", "role"}, Unique: true}}}.ToEntity())
	migAutoEach(t, reg, func(t *testing.T, db *sql.DB) {
		cols := liveColumns(t, db, "user_roles")
		wantEq(t, len(cols), 2)
		oaHasKeys(t, cols, "user_id", "role")
		oaNoKeys(t, cols, "id", "created_at", "updated_at")
		migDiffClean(t, db, reg)
	})
}

// TestRawTable_CompositeKey: two PrimaryKey columns make one composite
// key, in column order. The table refuses a repeated pair and a NULL key
// column, and accepts a pair that differs in either column.
func TestRawTable_CompositeKey(t *testing.T) {
	ent := migrate.Table{Name: "membership", Columns: []migrate.Column{{Name: "user_id", Type: schema.String, PrimaryKey: true}, {Name: "group_id", Type: schema.String, PrimaryKey: true}, {Name: "role", Type: schema.String}}}.ToEntity()
	wantTruef(t, slices.Equal(ent.KeyColumns(), []string{"user_id", "group_id"}), "KeyColumns = %v", ent.KeyColumns())
	reg := regOf(t, ent)
	migAutoEach(t, reg, func(t *testing.T, db *sql.DB) {
		execSQL(t, db, "INSERT INTO membership (user_id, group_id) VALUES ('u1', 'g1')", "INSERT INTO membership (user_id, group_id) VALUES ('u1', 'g2')", "INSERT INTO membership (user_id, group_id) VALUES ('u2', 'g1')")
		wantErr(t, err2(db.Exec("INSERT INTO membership (user_id, group_id) VALUES ('u1', 'g1')")), "repeated pair accepted")
		wantErr(t, err2(db.Exec("INSERT INTO membership (user_id, group_id) VALUES ('u3', NULL)")), "NULL key accepted")
		migDiffClean(t, db, reg)
	})
}

// TestRawTable_RawType: an explicit RawType column survives migration and diffs
// clean.
func TestRawTable_RawType(t *testing.T) {
	reg := regOf(t, migrate.Table{Name: "ledger", Columns: []migrate.Column{{Name: "id", Type: schema.String, PrimaryKey: true, NotNull: true}, {Name: "amount", RawType: "NUMERIC(12,2)", NotNull: true}}}.ToEntity())
	migAutoEach(t, reg, func(t *testing.T, db *sql.DB) {
		migExec(t, db, "INSERT INTO ledger (id, amount) VALUES ($1, $2)", "l1", "10.25")
		migDiffClean(t, db, reg)
	})
}

// TestReconcile_EntityAndRawTableWithFK is the headline: an entity and a raw
// Table in ONE registry migrate together, with a foreign key crossing from the
// raw table to the entity, topo-sorted correctly, and enforced at runtime.
func TestReconcile_EntityAndRawTableWithFK(t *testing.T) {
	audit := migrate.Table{Name: "audit_log", Columns: []migrate.Column{{Name: "id", Type: schema.String, PrimaryKey: true, NotNull: true}, {Name: "user_id", Type: schema.String, NotNull: true}, {Name: "action", Type: schema.Text}}, ForeignKeys: []migrate.ForeignKey{{Columns: []string{"user_id"}, RefTable: "users"}}}
	reg := regOf(t, entity.Define("users", entity.EntityConfig{Table: "users", Fields: []schema.Field{migReqStr("name")}}), audit.ToEntity())
	forEachDialect(t, func(t *testing.T, db *sql.DB, dialect Dialect) {
		migAuto(t, db, reg)
		migExec(t, db, "INSERT INTO users (id, name) VALUES ($1, $2)", "u1", "alice")
		migExec(t, db, "INSERT INTO audit_log (id, user_id, action) VALUES ($1, $2, $3)", "a1", "u1", "login")
		wantErr(t, err2(db.Exec("INSERT INTO audit_log (id, user_id, action) VALUES ($1, $2, $3)", "a2", "ghost", "x")), "expected FK violation")
		migDiffClean(t, db, reg)
		up, _, _ := migGen(t, reg, emptySnap(), dialect)
		oaHasAll(t, up, "users", "audit_log")
	})
}

// TestMigrateEntity_SingleTable covers the single-entity helpers (no registry,
// dialect auto-detected) on both engines.
func TestMigrateEntity_SingleTable(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, dialect Dialect) {
		ent := migPlain("solo", migStr("name"))
		mustf(t, migrate.MigrateEntity(db, ent), "MigrateEntity")
		mustf(t, migrate.MigrateEntityDialect(db, ent, dialect), "MigrateEntityDialect")
		oaHasKeys(t, liveColumns(t, db, "solo"), "id", "name")
	})
}

// TestTableExistsBulk_SQLite covers the SQLite branch of TableExistsBulk, which
// AutoMigrate itself only invokes for Postgres.
func TestTableExistsBulk_SQLite(t *testing.T) {
	db := openTestDB(t, DialectSQLite)
	execSQL(t, db, "CREATE TABLE present (id INTEGER)")
	got, err := migrate.TableExistsBulk(context.Background(), db, []string{"present", "absent"}, DialectSQLite)
	mustf(t, err, "TableExistsBulk")
	checkTrue(t, got["present"], "expected 'present'")
	checkFalse(t, got["absent"], "expected no 'absent'")
	empty, err := migrate.TableExistsBulk(context.Background(), db, nil, DialectSQLite)
	wantFalsef(t, err != nil || len(empty) != 0, "empty TableExistsBulk: %v / %v", empty, err)
}

// TestDestructiveChangeError_Message pins the refusal message.
func TestDestructiveChangeError_Message(t *testing.T) {
	oaHasAll(t, (&migrate.DestructiveChangeError{Summaries: []string{"posts: drop column a", "posts: drop column b"}}).Error(), "2 destructive", "drop column a", "drop column b")
}

// TestManagedColumns_NotDroppedAcrossConfigs exercises every branch of the
// framework-managed-column guard: a live column that the entity doesn't
// declare must NOT be dropped when it's a timestamps/soft-delete/tenant column
// the config enables, but a genuinely unknown column still drops.
func TestManagedColumns_NotDroppedAcrossConfigs(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		execSQL(t, db, `CREATE TABLE acct (id TEXT PRIMARY KEY, name TEXT NOT NULL, created_at TIMESTAMP, updated_at TIMESTAMP, deleted_at TIMESTAMP, tenant_id TEXT, junk TEXT)`)
		var drops []string
		for _, c := range migDiff(t, db, migReg("acct", entity.EntityConfig{Scope: &entity.ScopeConfig{SoftDelete: true, MultiTenant: true}, Fields: []schema.Field{migReqStr("name")}})) {
			if strings.Contains(c.SQL, "DROP COLUMN") {
				drops = append(drops, c.Summary)
			}
		}
		wantFalsef(t, len(drops) != 1 || !strings.Contains(drops[0], "junk"), "expected only 'junk' to drop, got %v", drops)
	})
}

func runGenerated(t *testing.T, m *coremig.Migrator, d Dialect, version uint64, plan migrate.Plan, prev migrate.SchemaSnapshot) migrate.SchemaSnapshot {
	t.Helper()
	up, down, next := migGenPlan(t, plan, prev, d)
	must(t, m.Register(coremig.Migration{Version: version, Name: "gen", Up: up, Down: down}))
	mustf(t, m.Up(context.Background()), "runner Up:\n%s", up)
	return next
}

func viewSource() *Registry {
	return migReg("src", entity.EntityConfig{Fields: []schema.Field{{Name: "n", Type: schema.Int}}}.WithTimestamps(false))
}

// New view a selects from new view z. The generator sorted views by name
// after ordering them by dependency, so a was created first and Postgres
// refused it.
func TestGenerateViewsInDependencyOrder(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, d Dialect) {
		plan := migrate.Plan{Registry: viewSource(), Views: []migrate.View{{Name: "a", Select: "SELECT id FROM z", DependsOn: []string{"z"}}, {Name: "z", Select: "SELECT id, n FROM src", DependsOn: []string{"src"}}}}
		runGenerated(t, coremig.New(db, coremig.WithDialect(d)), d, 1, plan, emptySnap())
		execSQL(t, db, "SELECT id FROM a")
	})
}

// Removing a table and the view over it: the generator dropped the table
// first, and Postgres refuses to drop a table a view depends on.
func TestGenerateDropsViewBeforeTable(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, d Dialect) {
		withView := migrate.Plan{Registry: viewSource(), Views: []migrate.View{{Name: "v", Select: "SELECT id, n FROM src", DependsOn: []string{"src"}}}}
		m := coremig.New(db, coremig.WithDialect(d))
		runGenerated(t, m, d, 2, migrate.Plan{}, runGenerated(t, m, d, 1, withView, emptySnap()))
		wantErr(t, err2(db.Exec("SELECT 1 FROM src")), "table src survived its removal")
	})
}

// Every boot dropped and recreated a materialized view, and Postgres
// refuses to drop one another view depends on: the second boot failed.
func TestMatViewWithDependentReboots(t *testing.T) {
	db := openTestDB(t, DialectPostgres)
	plan := migrate.Plan{Registry: viewSource(), Views: []migrate.View{{Name: "mv", Select: "SELECT id, n FROM src", DependsOn: []string{"src"}, Materialized: true}, {Name: "v", Select: "SELECT id FROM mv", DependsOn: []string{"mv"}}}}
	migPlan(t, db, plan)
	execSQL(t, db, "INSERT INTO src (n) VALUES (1)")
	migPlan(t, db, plan)
	wantEq(t, queryInt(t, db, "SELECT count(*) FROM v"), 1)
	plan.Views[0].Select = "SELECT id, n FROM src WHERE n > 0"
	migPlan(t, db, plan)
	wantContains(t, migQueryStr(t, db, "SELECT definition FROM pg_matviews WHERE matviewname = 'mv'"), "> 0")
	execSQL(t, db, "SELECT id FROM v")
}

// Generation passed every routine to the diff, so a SQLite migration
// carried a Postgres-only function that boot would have skipped.
func TestGenerateSkipsOtherDialectRoutine(t *testing.T) {
	up, down, next := migGenPlan(t, migrate.Plan{Routines: []migrate.Routine{{Name: "pg_only", Up: "CREATE OR REPLACE FUNCTION pg_only() RETURNS int AS $$ SELECT 1 $$ LANGUAGE sql", Down: "DROP FUNCTION IF EXISTS pg_only()", Dialect: DialectPostgres}}}, emptySnap(), DialectSQLite)
	wantNotContains(t, up+down, "FUNCTION")
	wantNoMapKey(t, next.Routines, "pg_only")
}

func usersWithActive() *Registry {
	return migReg("users", entity.EntityConfig{Fields: []schema.Field{migStr("name"), {Name: "active", Type: schema.Bool}}}.WithTimestamps(false))
}
func activeUsersView() migrate.View {
	return migrate.View{Name: "active_users", Select: "SELECT id, name FROM users WHERE active", DependsOn: []string{"users"}, Columns: []migrate.Column{{Name: "id", Type: schema.String, PrimaryKey: true}, {Name: "name", Type: schema.String}}}
}
func migSeedActiveUsers(t *testing.T, db *sql.DB) {
	t.Helper()
	migExec(t, db, "INSERT INTO users (id, name, active) VALUES ($1,$2,$3)", "u1", "alice", true)
	migExec(t, db, "INSERT INTO users (id, name, active) VALUES ($1,$2,$3)", "u2", "bob", false)
}
func migActiveUsersApp(db *sql.DB) *App {
	app := NewApp(WithDB(db))
	app.Registry.Register(migPlain("users", migStr("name"), schema.Field{Name: "active", Type: schema.Bool}))
	app.View(activeUsersView())
	return app
}

// TestView_MigratesIdempotentAndQueryable: a view built from an entity is
// created after its table, re-applies idempotently, and is queryable.
func TestView_MigratesIdempotentAndQueryable(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		plan := migrate.Plan{Registry: usersWithActive(), Views: []migrate.View{activeUsersView()}}
		migPlan(t, db, plan)
		migPlan(t, db, plan)
		migSeedActiveUsers(t, db)
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM active_users"), 1)
	})
}

// TestView_UnmanagedSkipsTableDDL: registering a view's entity (Unmanaged) must
// NOT create a table for it.
func TestView_UnmanagedSkipsTableDDL(t *testing.T) {
	reg := regOf(t, activeUsersView().ToEntity())
	migAutoEach(t, reg, func(t *testing.T, db *sql.DB) { migWantNoTable(t, db, "active_users"); migDiffClean(t, db, reg) })
}

// TestView_ColumnsWithoutPKPanics: a view that exposes Columns but marks no
// PrimaryKey fails loud rather than mounting a broken GET /{id} route.
func TestView_ColumnsWithoutPKPanics(t *testing.T) {
	mustPanicContains(t, "PrimaryKey", func() {
		migrate.View{Name: "v", Select: "SELECT id FROM users", Columns: []migrate.Column{{Name: "id", Type: schema.String}}}.ToEntity()
	})
}

// TestView_CompositeKey: several PrimaryKey columns on a view make its
// key, in column order.
func TestView_CompositeKey(t *testing.T) {
	ent := migrate.View{Name: "v", Select: "SELECT a, b FROM t", Columns: []migrate.Column{{Name: "a", Type: schema.String, PrimaryKey: true}, {Name: "b", Type: schema.String, PrimaryKey: true}, {Name: "c", Type: schema.String}}}.ToEntity()
	wantTruef(t, slices.Equal(ent.KeyColumns(), []string{"a", "b"}), "KeyColumns = %v", ent.KeyColumns())
}

// A view's read routes name rows by id, so App.View refuses a key column
// read case-insensitively (a Postgres UUID), as Define does for an entity.
func TestView_RawTypeKeyPanics(t *testing.T) {
	mustPanicContains(t, "more than one spelling", func() {
		NewApp(WithoutDefaultMiddleware()).View(migrate.View{Name: "v", Select: "SELECT a FROM t", Columns: []migrate.Column{{Name: "a", Type: schema.UUID, RawType: "UUID", PrimaryKey: true}}})
	})
}

// TestView_GenerateReversible: a generated view migration creates the view
// forward and drops it on rollback, round-tripping through the runner.
func TestView_GenerateReversible(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, dialect Dialect) {
		up, down, _ := migGenPlan(t, migrate.Plan{Registry: usersWithActive(), Views: []migrate.View{activeUsersView()}}, emptySnap(), dialect)
		oaHasAll(t, strings.ToUpper(up), "ACTIVE_USERS", "VIEW")
		oaHasAll(t, strings.ToUpper(down), "DROP", "ACTIVE_USERS")
		m := coremig.New(db, coremig.WithDialect(dialect))
		must(t, m.Register(coremig.Migration{Version: 1, Name: "schema", Up: up, Down: down}))
		mustf(t, m.Up(context.Background()), "Up")
		execSQL(t, db, "SELECT * FROM active_users")
		mustf(t, m.Down(context.Background(), 1), "Down")
		wantErr(t, err2(db.Exec("SELECT * FROM active_users")), "view should be gone after rollback")
	})
}

// TestView_ORMReadOnly: App.View exposes the view as a read-only ORM entity.
// List works and returns the view's rows, while write routes are not mounted.
func TestView_ORMReadOnly(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := migActiveUsersApp(db)
		migPlan(t, db, app.MigrationPlan())
		migSeedActiveUsers(t, db)
		ve, err := app.Registry.Get("active_users")
		mustf(t, err, "view entity not registered")
		checkTrue(t, ve.Config.Unmanaged, "view entity should be Unmanaged")
		rows, err := crud.NewCrudHandler(ve, db).ListAll(context.Background(), crud.ListOptions{})
		mustf(t, err, "ListAll on view")
		wantFalsef(t, len(rows) != 1 || rows[0]["name"] != "alice", "got %+v", rows)
		ta := harnessAs(t, app, "u1")
		defer ta.Close()
		ta.Get("/active_users").AssertStatus(t, http.StatusOK)
		status := ta.Post("/active_users", map[string]any{"name": "x"}).Status()
		wantFalsef(t, status == http.StatusOK || status == http.StatusCreated, "write to view got %d", status)
	})
}

func TestView_ReadRoutesRunHooks(t *testing.T) {
	db := openSQLiteMem(t)
	t.Cleanup(func() { db.Close() })
	app := migActiveUsersApp(db)
	OnBeforeList(app, "active_users", func(_ context.Context, p *hook.ListPayload) error { p.AddWhere("name = $1", "alice"); return nil })
	OnBeforeGet(app, "active_users", func(_ context.Context, p *hook.GetPayload) error { p.AddWhere("name = $1", "alice"); return nil })
	migPlan(t, db, app.MigrationPlan())
	execSQL(t, db, "INSERT INTO users (id, name, active) VALUES ('u1', 'alice', true), ('u2', 'bob', true)")
	userCtx := withReqCtx(handler.SetUser(context.Background(), map[string]string{"id": "u1"}))
	rec := serveReq(t, app.Router(), http.MethodGet, "/active_users", nil, userCtx)
	checkStatus(t, rec, http.StatusOK)
	checkContains(t, rec.Body.String(), "alice")
	checkNotContains(t, rec.Body.String(), "bob")
	checkStatus(t, serveReq(t, app.Router(), http.MethodGet, "/active_users/u1", nil, userCtx), http.StatusOK)
	checkStatus(t, serveReq(t, app.Router(), http.MethodGet, "/active_users/u2", nil, userCtx), http.StatusNotFound)
}

// TestView_LLMMDMatchesReadOnlyMount pins #358 end to end through App.View:
// the mount is read-only, so the served per-entity llm.md must not name the
// seven write/batch routes (they 404/405), and the /api/llm.md index must
// count the three routes the mount actually serves. Both docs consult the
// mount (CrudRouteOptions.ReadOnly via RegisterCrudRoutes; App.entityCrudMount
// for the index), not the entity declaration — the #266 precedent.
func TestView_LLMMDMatchesReadOnlyMount(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app, cleanup := startApp(t, migActiveUsersApp(db))
		defer cleanup()
		userCtx := withReqCtx(handler.SetUser(context.Background(), map[string]string{"id": "u1"}))
		for _, w := range []struct{ m, p string }{
			{http.MethodPost, "/active_users"}, {http.MethodPut, "/active_users/1"}, {http.MethodPatch, "/active_users/1"},
			{http.MethodDelete, "/active_users/1"}, {http.MethodPost, "/active_users/_batch"}, {http.MethodPatch, "/active_users/_batch"}, {http.MethodDelete, "/active_users/_batch"},
		} {
			var body any
			if w.m == http.MethodPost {
				body = `{"name":"x"}`
			}
			s := serveReq(t, app.router, w.m, w.p, body, userCtx).Code
			wantTruef(t, s == http.StatusNotFound || s == http.StatusMethodNotAllowed, "%s %s answered %d; want 404/405", w.m, w.p, s)
		}
		rec := serveReq(t, app.router, http.MethodGet, "/active_users/llm.md", nil, userCtx)
		wantStatus(t, rec, http.StatusOK)
		oaNoAll(t, rec.Body.String(), "### POST /active_users", "### PUT /active_users/{id}", "### PATCH /active_users/{id}", "### DELETE /active_users/{id}", "### POST /active_users/_batch", "### PATCH /active_users/_batch", "### DELETE /active_users/_batch")
		idxRec := serveReq(t, app.router, http.MethodGet, "/api/llm.md", nil, userCtx)
		wantStatus(t, idxRec, http.StatusOK)
		checkContains(t, idxRec.Body.String(), "| [active_users](/active_users/llm.md) | `/active_users` | 3 | read-only |")
		checkNotContains(t, idxRec.Body.String(), "`/active_users` | 8 ")
	})
}

// #29: a materialized view is created as MATERIALIZED (not a plain view),
// re-applies idempotently (DROP+CREATE), holds a refreshable snapshot, and
// generates a reversible DROP.
func TestMatView_MigratesQueryableReversible(t *testing.T) {
	db := openTestDB(t, DialectPostgres)
	mv := activeUsersView()
	mv.Name, mv.Materialized = "active_users_mv", true
	plan := migrate.Plan{Registry: usersWithActive(), Views: []migrate.View{mv}}
	migPlan(t, db, plan)
	wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM pg_matviews WHERE matviewname='active_users_mv'"), 1)
	migPlan(t, db, plan)
	migSeedActiveUsers(t, db)
	execSQL(t, db, "REFRESH MATERIALIZED VIEW active_users_mv")
	wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM active_users_mv"), 1)
	up, down, _ := migGenPlan(t, plan, emptySnap(), DialectPostgres)
	wantContains(t, up, "MATERIALIZED VIEW")
	wantContains(t, down, "DROP MATERIALIZED VIEW")
}

// #30: a view that DependsOn two tables is created after BOTH (topo order)
// and is queryable.
func TestView_MultiDependencyTopoOrder(t *testing.T) {
	db := openTestDB(t, DialectPostgres)
	reg := regOf(t, migPlain("users", migStr("name")), migPlain("orders", migStr("user_id"), schema.Field{Name: "total", Type: schema.Int}))
	migPlan(t, db, migrate.Plan{Registry: reg, Views: []migrate.View{{Name: "user_orders", DependsOn: []string{"users", "orders"}, Select: "SELECT u.id AS uid, u.name, o.total FROM users u JOIN orders o ON o.user_id = u.id"}}})
	execSQL(t, db, "SELECT * FROM user_orders")
}

// #30: a trigger routine (table + plpgsql function + trigger) actually fires.
func TestRoutine_TriggerFiresOnPostgres(t *testing.T) {
	db := openTestDB(t, DialectPostgres)
	migPlan(t, db, migrate.Plan{
		Registry: migReg("events", entity.EntityConfig{Fields: []schema.Field{{Name: "stamped", Type: schema.Bool}}}.WithTimestamps(false)),
		Routines: []migrate.Routine{
			{Name: "stamp_fn", Up: "CREATE OR REPLACE FUNCTION stamp() RETURNS trigger AS $$ BEGIN NEW.stamped := true; RETURN NEW; END; $$ LANGUAGE plpgsql", Down: "DROP FUNCTION IF EXISTS stamp() CASCADE"},
			{Name: "stamp_trg", Up: "CREATE OR REPLACE TRIGGER stamp_trg BEFORE INSERT ON events FOR EACH ROW EXECUTE FUNCTION stamp()", Down: "DROP TRIGGER IF EXISTS stamp_trg ON events"},
		},
	})
	migExec(t, db, "INSERT INTO events (id, stamped) VALUES ($1, false)", "e1")
	var stamped bool
	must(t, db.QueryRow("SELECT stamped FROM events WHERE id=$1", "e1").Scan(&stamped))
	wantTrue(t, stamped, "BEFORE INSERT trigger did not fire")
}

// #30: a stored procedure routine is created and CALL-able on Postgres.
func TestRoutine_ProcedureOnPostgres(t *testing.T) {
	db := openTestDB(t, DialectPostgres)
	migPlan(t, db, migrate.Plan{
		Registry: migReg("counters", entity.EntityConfig{Fields: []schema.Field{{Name: "n", Type: schema.Int}}}.WithTimestamps(false)),
		Routines: []migrate.Routine{{Name: "bump", Up: "CREATE OR REPLACE PROCEDURE bump(rid text) LANGUAGE plpgsql AS $$ BEGIN UPDATE counters SET n = n + 1 WHERE id = rid; END; $$", Down: "DROP PROCEDURE IF EXISTS bump(text)"}},
	})
	migExec(t, db, "INSERT INTO counters (id, n) VALUES ($1, $2)", "c1", 0)
	migExec(t, db, "CALL bump($1)", "c1")
	wantEq(t, queryInt(t, db, "SELECT n FROM counters WHERE id=$1", "c1"), 1)
}

// The bug this closes was not in the rendering alone, it was that a valid
// declaration could not boot. schema.validateJSON accepts a Go map, the insert
// path json.Marshals it, and only the DDL rendered Go's debug form, so
// AutoMigrate failed on Postgres (JSONB rejects `map[a:1]`) while SQLite's TEXT
// column stored the literal text and looked fine.
//
// Asserting the rendered string is necessary but not sufficient: the question
// an operator has is whether the app starts. This runs the real migration on
// both dialects.
func TestAutoMigrateAcceptsGoShapedJSONDefaults(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := NewApp(WithDB(db))
		mustf(t, app.TryEntity("jsondefaults", EntityConfig{
			Table: "jsondefaults",
			Fields: []schema.Field{
				{Name: "id", Type: schema.UUID, AutoGenerate: schema.AutoUUID}, migReqStr("name"),
				{Name: "flags", Type: schema.JSON, Default: map[string]any{"beta": true}},
				{Name: "tags", Type: schema.JSON, Default: []any{"a", "b"}},
			},
		}), "registration refused JSON defaults")
		mustAutoMigrate(t, db, app)
	})
}
