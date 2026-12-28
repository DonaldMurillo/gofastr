package crud

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

// Test-only unexported wrappers moved out of production files.

func (ch *CrudHandler) entityFields() []string {
	fields := ch.Entity.GetFields()
	names := make([]string, 0, len(fields))
	for _, f := range fields {
		names = append(names, f.Name)
	}
	return names
}

func (ch *CrudHandler) convertMapKeys(m map[string]any) map[string]any {
	s := ch.snapshot()
	out := make(map[string]any, len(m))
	for k, v := range m {
		if wk, ok := s.wireKeyOf[k]; ok {
			out[wk] = v
		} else {
			out[ch.convertKeyRaw(k)] = v
		}
	}
	return out
}

func scanRows(rows *sql.Rows, cols []string, keyFunc func(string) string) ([]map[string]any, error) {
	return scanRowsForEntity(rows, cols, keyFunc, nil)
}

func scanRowsWithKeys(rows *sql.Rows, cols, keys []string) ([]map[string]any, error) {
	return scanRowsWithKeysForEntity(rows, cols, keys, nil)
}

func scanRow(row *sql.Row, cols []string, keyFunc func(string) string) (map[string]any, error) {
	return scanRowWithBoolColumns(row, cols, keyFunc, nil)
}

func scanRowsPooled(rows *sql.Rows, cols []string, keyFunc func(string) string) (*[]map[string]any, error) {
	return scanRowsPooledForEntity(rows, cols, keyFunc, nil)
}

func scanRowsPooledWithKeys(rows *sql.Rows, cols, keys []string) (*[]map[string]any, error) {
	return scanRowsPooledWithKeysForEntity(rows, cols, keys, nil)
}

func scanRowsPooledForEntity(rows *sql.Rows, cols []string, keyFunc func(string) string, fields []schema.Field) (*[]map[string]any, error) {
	return scanRowsPooledWithKeysForEntity(rows, cols, convertedKeys(cols, keyFunc), fields)
}

func (r *streamSeatRegistry) liveSeats() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, q := range r.order {
		n += len(q)
	}
	return n
}

func (ch *CrudHandler) ensureFieldCache() *fieldCacheData { return ch.snapshot() }

func decodeJSONBody(r *http.Request, v any) error {
	data, err := readBodyBytes(r)
	if err != nil {
		return err
	}
	return handler.UnmarshalStrict(data, v)
}

func scanRowsOne(rows interface{ Scan(...any) error }, cols []string, keyFunc func(string) string, boolColumns ...[]bool) (map[string]any, error) {
	var boolCols []bool
	if len(boolColumns) > 0 {
		boolCols = boolColumns[0]
	}
	return scanRowWithBoolColumns(rows, cols, keyFunc, boolCols)
}

// --- Composable TestKit ---

func openTestDB(t testing.TB, ddls ...string) *sql.DB {
	t.Helper()
	db := sqltest.OpenMemory(t)
	for _, stmt := range ddls {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("exec DDL %q: %v", stmt[:min(60, len(stmt))], err)
		}
	}
	return db
}

func mustExec(t testing.TB, db DBExecutor, q string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(), q, args...); err != nil {
		t.Fatalf("exec %q: %v", q[:min(60, len(q))], err)
	}
}

func rowCount(t testing.TB, db *sql.DB, table string, where ...string) int {
	t.Helper()
	q := "SELECT COUNT(*) FROM " + table
	if len(where) > 0 && where[0] != "" {
		q += " WHERE " + where[0]
	}
	var n int
	if err := db.QueryRow(q).Scan(&n); err != nil {
		t.Fatalf("rowCount(%s): %v", table, err)
	}
	return n
}

func mustNoErr(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func mustErr(t testing.TB, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}

func newTestHandler(t testing.TB, cfg entity.EntityConfig, ddls ...string) (*CrudHandler, *sql.DB) {
	t.Helper()
	db := openTestDB(t, ddls...)
	name := cfg.Name
	if name == "" {
		name = cfg.Table
	}
	ent := entity.Define(name, cfg)
	ent.SetDB(db)
	installSecurityOwnerExtractor(t)
	return NewCrudHandler(ent, db).WithJSONCase(CaseSnake), db
}

func newGraphHandlers(t testing.TB, cfgs []entity.EntityConfig, ddls ...string) (map[string]*CrudHandler, stubRegistry, *sql.DB) {
	t.Helper()
	db := openTestDB(t, ddls...)
	installSecurityOwnerExtractor(t)
	reg := stubRegistry{byName: make(map[string]*entity.Entity, len(cfgs))}
	handlers := make(map[string]*CrudHandler, len(cfgs))
	for _, cfg := range cfgs {
		name := cfg.Name
		if name == "" {
			name = cfg.Table
		}
		ent := entity.Define(name, cfg)
		ent.SetDB(db)
		reg.byName[name] = ent
		if cfg.Table != "" && cfg.Table != name {
			reg.byName[cfg.Table] = ent
		}
		handlers[name] = NewCrudHandler(ent, db).WithJSONCase(CaseSnake)
	}
	for _, h := range handlers {
		h.Registry = reg
	}
	return handlers, reg, db
}

type reqOpt func(*http.Request)

func asUser(id string) reqOpt {
	return func(r *http.Request) { *r = *withTestUser(r, id) }
}

func inTenant(tid string) reqOpt {
	return func(r *http.Request) { *r = *r.WithContext(tenant.SetTenantID(r.Context(), tid)) }
}

func withPathID(id string) reqOpt {
	return func(r *http.Request) { r.SetPathValue("id", id) }
}

func withPathVal(k, v string) reqOpt {
	return func(r *http.Request) { r.SetPathValue(k, v) }
}

func withHeader(k, v string) reqOpt {
	return func(r *http.Request) { r.Header.Set(k, v) }
}

func withCtx(fn func(context.Context) context.Context) reqOpt {
	return func(r *http.Request) { *r = *r.WithContext(fn(r.Context())) }
}

func withPerm(perm string) reqOpt {
	return withCtx(func(ctx context.Context) context.Context { return withPermission(ctx, perm) })
}

func withDecider(d access.Decider) reqOpt {
	return withCtx(func(ctx context.Context) context.Context { return access.WithDecider(ctx, d) })
}

func withCrossOwner() reqOpt {
	return withCtx(owner.AllowCrossOwner)
}

func withCrossTenant() reqOpt {
	return withCtx(tenant.AllowCrossTenant)
}

func buildTestRequest(t testing.TB, method, path string, body any, opts ...reqOpt) *http.Request {
	t.Helper()
	var rd io.Reader
	hasBody := false
	switch b := body.(type) {
	case nil:
	case string:
		if b != "" {
			rd, hasBody = strings.NewReader(b), true
		}
	case []byte:
		rd, hasBody = bytes.NewReader(b), true
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		rd, hasBody = bytes.NewReader(raw), true
	}
	req := httptest.NewRequest(method, path, rd)
	if hasBody {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, opt := range opts {
		opt(req)
	}
	return req
}

func doHTTP(t testing.TB, h http.HandlerFunc, method, path string, body any, opts ...reqOpt) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h(rec, buildTestRequest(t, method, path, body, opts...))
	return rec
}

func doRouter(t testing.TB, router http.Handler, method, path string, body any, opts ...reqOpt) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, buildTestRequest(t, method, path, body, opts...))
	return rec
}

func wantStatus(t testing.TB, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, want, rec.Body.String())
	}
}

func decodeJSON[T any](t testing.TB, rec *httptest.ResponseRecorder) T {
	t.Helper()
	return decodeBodyJSON[T](t, rec.Body.String())
}

func decodeBodyJSON[T any](t testing.TB, raw string) T {
	t.Helper()
	var out T
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("decode JSON: %v; body=%s", err, raw)
	}
	return out
}

// Common entity builders.

func strField(name string, req ...bool) schema.Field {
	return schema.Field{Name: name, Type: schema.String, Required: len(req) > 0 && req[0]}
}

func intField(name string, req ...bool) schema.Field {
	return schema.Field{Name: name, Type: schema.Int, Required: len(req) > 0 && req[0]}
}

func boolField(name string) schema.Field {
	return schema.Field{Name: name, Type: schema.Bool}
}

func notesEntity(muts ...func(*entity.EntityConfig)) entity.EntityConfig {
	cfg := entity.EntityConfig{
		Name:   "notes",
		Table:  "notes",
		Fields: []schema.Field{strField("title", true), strField("body"), strField("status"), strField("owner_id"), strField("tenant_id")},
	}.WithTimestamps(false)
	for _, m := range muts {
		m(&cfg)
	}
	return cfg
}

func itemsEntity(muts ...func(*entity.EntityConfig)) entity.EntityConfig {
	cfg := entity.EntityConfig{
		Name:   "items",
		Table:  "items",
		Fields: []schema.Field{strField("name", true), strField("status"), intField("price"), intField("count")},
	}.WithTimestamps(false)
	for _, m := range muts {
		m(&cfg)
	}
	return cfg
}

func scopedEntity(name, ownerField string, multiTenant, softDelete bool, extra ...schema.Field) entity.EntityConfig {
	fields := append([]schema.Field(nil), extra...)
	if ownerField != "" {
		fields = append(fields, strField(ownerField))
	}
	return entity.EntityConfig{
		Name:   name,
		Table:  name,
		Fields: fields,
		Scope:  &entity.ScopeConfig{OwnerField: ownerField, MultiTenant: multiTenant, SoftDelete: softDelete},
	}.WithTimestamps(false)
}

// --- Absorbed from security_testutil_test.go ---

type RequestOpts struct {
	Method string
	Path   string
	Body   string
	UserID string
}

func setupDB(t *testing.T, ddl ...string) *sql.DB {
	t.Helper()
	return openTestDB(t, ddl...)
}

func setupSecurityTestHandler(t *testing.T, cfg entity.EntityConfig, ddl string) (*CrudHandler, *sql.DB) {
	t.Helper()
	if cfg.Name == "" {
		cfg.Name = cfg.Table
	}
	return newTestHandler(t, cfg, ddl)
}

func seedRows(t *testing.T, db *sql.DB, table string, rows []map[string]any) {
	t.Helper()
	for _, row := range rows {
		var cols []string
		var vals []any
		for col, val := range row {
			cols = append(cols, col)
			vals = append(vals, val)
		}
		ph := make([]string, len(cols))
		for i := range ph {
			ph[i] = "?"
		}
		stmt := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", table, strings.Join(cols, ", "), strings.Join(ph, ", "))
		mustExec(t, db, stmt, vals...)
	}
}

func makeRequest(t *testing.T, opts RequestOpts) *http.Request {
	t.Helper()
	var reqOpts []reqOpt
	if opts.UserID != "" {
		reqOpts = append(reqOpts, asUser(opts.UserID))
	}
	return buildTestRequest(t, opts.Method, opts.Path, opts.Body, reqOpts...)
}

func assertStatus(t *testing.T, rr *httptest.ResponseRecorder, want int, category, desc string) bool {
	t.Helper()
	if rr.Code != want {
		body := rr.Body.String()
		if len(body) > 80 {
			body = body[:80] + "…"
		}
		t.Errorf("SECURITY: [%s] request returned %d (body: %s) — want %d. Attack: %s", category, rr.Code, body, want, desc)
		return false
	}
	return true
}

func assertBodyNotContains(t *testing.T, rr *httptest.ResponseRecorder, forbidden, category, desc string) bool {
	t.Helper()
	if strings.Contains(rr.Body.String(), forbidden) {
		t.Errorf("SECURITY: [%s] response body contains forbidden string %q. Attack: %s", category, forbidden, desc)
		return false
	}
	return true
}

func assertHeader(t *testing.T, rr *httptest.ResponseRecorder, name, wantValue, category, desc string) bool {
	t.Helper()
	if got := rr.Header().Get(name); got != wantValue {
		t.Errorf("SECURITY: [%s] header %q = %q, want %q. Attack: %s", category, name, got, wantValue, desc)
		return false
	}
	return true
}

func assertHeaderAbsent(t *testing.T, rr *httptest.ResponseRecorder, name, category, desc string) bool {
	t.Helper()
	if v := rr.Header().Get(name); v != "" {
		t.Errorf("SECURITY: [%s] unexpected header %q = %q. Attack: %s", category, name, v, desc)
		return false
	}
	return true
}

var securityOwnerExtractorOnce sync.Once

func installSecurityOwnerExtractor(t testing.TB) {
	t.Helper()
	securityOwnerExtractorOnce.Do(func() {
		owner.SetExtractor(func(ctx context.Context) (any, bool) {
			raw, ok := handler.GetUser(ctx)
			if !ok || raw == nil {
				return nil, false
			}
			if u, ok := raw.(*testUser); ok {
				return u.GetID(), true
			}
			return nil, false
		})
	})
}

func decodeListResponse(t *testing.T, body string) ListResponse {
	t.Helper()
	return decodeBodyJSON[ListResponse](t, body)
}

func decodeSingleResponse(t *testing.T, body []byte) map[string]any {
	t.Helper()
	return decodeBodyJSON[singleResponse](t, string(body)).Data
}

func makeEntityConfig(name, table, ownerField string, fields []schema.Field, mutators ...func(*entity.EntityConfig)) entity.EntityConfig {
	cfg := entity.EntityConfig{
		Name: name, Table: table, Fields: fields,
		Scope: &entity.ScopeConfig{OwnerField: ownerField},
	}.WithTimestamps(false)
	for _, m := range mutators {
		m(&cfg)
	}
	return cfg
}

// --- Absorbed from reader_test_fixture_test.go ---

type readerFixture struct {
	db     *sql.DB
	issues *entity.Entity
	links  *entity.Entity
	hooks  map[string]*hook.HookRegistry
	reg    stubRegistry
}

const (
	readerIssuesDDL = `CREATE TABLE issues (id TEXT PRIMARY KEY, owner TEXT, tenant_id TEXT, status TEXT, secret TEXT, deleted_at TEXT)`
	readerLinksDDL  = `CREATE TABLE issue_links (id TEXT PRIMARY KEY, blocker_id TEXT, blocked_id TEXT, owner TEXT, tenant_id TEXT, deleted_at TEXT)`
)

func readerIssuesConfig() entity.EntityConfig {
	off := false
	return entity.EntityConfig{
		Table:    "issues",
		Fields:   []schema.Field{strField("owner"), strField("status"), strField("secret")},
		Exposure: &entity.ExposureConfig{CRUD: &off, Reader: true},
		Relations: []entity.Relation{
			entity.ManyToMany("blocks", "issues", "issue_links", "blocker_id", "blocked_id"),
			entity.ManyToMany("blocked_by", "issues", "issue_links", "blocked_id", "blocker_id"),
			entity.HasMany("outgoing", "issue_links", "blocker_id"),
		},
	}.WithTimestamps(false)
}

func readerLinksConfig() entity.EntityConfig {
	off := false
	return entity.EntityConfig{
		Table:    "issue_links",
		Fields:   []schema.Field{strField("blocker_id"), strField("blocked_id"), strField("owner")},
		Exposure: &entity.ExposureConfig{CRUD: &off, Reader: true},
		Relations: []entity.Relation{
			entity.BelongsTo("blocker", "issues", "blocker_id"),
			entity.BelongsTo("blocked", "issues", "blocked_id"),
		},
	}.WithTimestamps(false)
}

func newReaderFixture(t testing.TB, issuesCfg, linksCfg entity.EntityConfig) *readerFixture {
	t.Helper()
	return newReaderFixtureOn(t, sqltest.OpenMemory(t), issuesCfg, linksCfg)
}

func newReaderFixtureOn(t testing.TB, db *sql.DB, issuesCfg, linksCfg entity.EntityConfig) *readerFixture {
	t.Helper()
	installSecurityOwnerExtractor(t)
	mustExec(t, db, readerIssuesDDL)
	mustExec(t, db, readerLinksDDL)
	f := &readerFixture{db: db, hooks: map[string]*hook.HookRegistry{"issues": hook.NewHookRegistry(), "issue_links": hook.NewHookRegistry()}}
	f.issues = entity.Define("issues", issuesCfg)
	f.links = entity.Define("issue_links", linksCfg)
	f.issues.SetDB(db)
	f.links.SetDB(db)
	f.reg = stubRegistry{byName: map[string]*entity.Entity{"issues": f.issues, "issue_links": f.links}}
	return f
}

func (f *readerFixture) handler(ent *entity.Entity) *CrudHandler { return f.handlerOn(ent, f.db) }

func (f *readerFixture) handlerOn(ent *entity.Entity, ex DBExecutor) *CrudHandler {
	ch := NewCrudHandler(ent, ex).WithJSONCase(CaseSnake)
	ch.Registry = f.reg
	ch.Hooks = f.hooks[ent.GetName()]
	ch.ChildHooks = func(name string) *hook.HookRegistry { return f.hooks[name] }
	return ch
}

func (f *readerFixture) exec(t testing.TB, stmt string) {
	t.Helper()
	mustExec(t, f.db, stmt)
}

func (f *readerFixture) seedTracker(t *testing.T) {
	t.Helper()
	f.exec(t, `INSERT INTO issues (id, owner, tenant_id, status, secret, deleted_at) VALUES
		('i1', 'alice', 't1', 'open', 's1', NULL), ('i2', 'alice', 't1', 'open', 's2', NULL),
		('i3', 'alice', 't1', 'closed', 's3', NULL), ('i4', 'bob', 't1', 'open', 's4', NULL),
		('i5', 'alice', 't1', 'open', 's5', '2026-01-01T00:00:00Z'), ('i6', 'alice', 't2', 'open', 's6', NULL),
		('i7', 'alice', 't1', 'draft', 's7', NULL), ('i8', 'alice', 't1', 'open', 's8', NULL)`)
	f.exec(t, `INSERT INTO issue_links (id, blocker_id, blocked_id, owner, tenant_id, deleted_at) VALUES
		('l12', 'i1', 'i2', 'alice', 't1', NULL), ('l13', 'i1', 'i3', 'alice', 't1', NULL),
		('l14', 'i1', 'i4', 'alice', 't1', NULL), ('l15', 'i1', 'i5', 'alice', 't1', NULL),
		('l16', 'i1', 'i6', 'alice', 't1', NULL), ('l17', 'i1', 'i7', 'alice', 't1', NULL),
		('l21', 'i2', 'i1', 'alice', 't1', NULL), ('l28', 'i2', 'i8', 'alice', 't1', '2026-01-01T00:00:00Z'),
		('l42', 'i4', 'i2', 'bob', 't1', NULL)`)
}

func scopedIssuesConfig() entity.EntityConfig {
	cfg := readerIssuesConfig()
	cfg.Scope = &entity.ScopeConfig{OwnerField: "owner", MultiTenant: true, SoftDelete: true}
	cfg.Exposure.ReadScope = &entity.ReadScopeConfig{
		Filter:       []entity.RowPredicate{{Field: "status", Op: "neq", Value: "draft"}},
		Unrestricted: "issues:all",
	}
	return cfg
}

func (f *readerFixture) hideClosed() {
	hide := func(_ context.Context, data any) error {
		switch p := data.(type) {
		case *hook.ListPayload:
			p.Where = append(p.Where, hook.WhereClause{SQL: "status <> $1", Args: []any{"closed"}})
		case *hook.GetPayload:
			p.Where = append(p.Where, hook.WhereClause{SQL: "status <> $1", Args: []any{"closed"}})
		}
		return nil
	}
	f.hooks["issues"].RegisterHook(hook.BeforeList, hide)
	f.hooks["issues"].RegisterHook(hook.BeforeGet, hide)
}

func aliceT1() context.Context { return tenant.SetTenantID(ctxWithUser("alice"), "t1") }

func withPermission(ctx context.Context, perm string) context.Context {
	p := access.NewRolePolicy()
	_ = p.Grant("member", access.Permission(perm))
	return access.WithRoles(access.WithPolicy(ctx, p), []string{"member"})
}

func joinedIDs(rows []map[string]any) string { return strings.Join(idsOf(rows), ",") }
