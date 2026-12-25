package framework

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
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
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/tracing"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/framework/entity"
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
