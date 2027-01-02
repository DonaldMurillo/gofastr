package crud

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	sqlite3 "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

type insertRecorder struct {
	db      *sql.DB
	inserts []string
}

func (r *insertRecorder) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	r.note(q)
	return r.db.QueryContext(ctx, q, args...)
}
func (r *insertRecorder) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	r.note(q)
	return r.db.QueryRowContext(ctx, q, args...)
}
func (r *insertRecorder) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	r.note(q)
	return r.db.ExecContext(ctx, q, args...)
}
func (r *insertRecorder) note(q string) {
	if strings.HasPrefix(strings.TrimSpace(q), "INSERT") {
		r.inserts = append(r.inserts, q)
	}
}
func (r *insertRecorder) assertTenantOnce(t *testing.T) {
	t.Helper()
	if len(r.inserts) != 1 || strings.Count(r.inserts[0][:strings.Index(r.inserts[0], ")")], "tenant_id") != 1 {
		t.Fatalf("INSERT tenant_id mismatch: %q", r.inserts)
	}
	r.inserts = nil
}

type covFailWriter struct {
	hdr                    http.Header
	failAfter, calls, code int
}

func (w *covFailWriter) Header() http.Header {
	if w.hdr == nil {
		w.hdr = http.Header{}
	}
	return w.hdr
}
func (w *covFailWriter) WriteHeader(code int) { w.code = code }
func (w *covFailWriter) Write(b []byte) (int, error) {
	if w.calls++; w.calls > w.failAfter {
		return 0, errors.New("write failed")
	}
	return len(b), nil
}

type covStrErr struct{ s string }

func (e *covStrErr) Error() string { return e.s }

type covNoTxExecutor struct{ inner db.Executor }

func (e covNoTxExecutor) QueryContext(ctx context.Context, q string, a ...any) (*sql.Rows, error) {
	return e.inner.QueryContext(ctx, q, a...)
}
func (e covNoTxExecutor) QueryRowContext(ctx context.Context, q string, a ...any) *sql.Row {
	return e.inner.QueryRowContext(ctx, q, a...)
}
func (e covNoTxExecutor) ExecContext(ctx context.Context, q string, a ...any) (sql.Result, error) {
	return e.inner.ExecContext(ctx, q, a...)
}

type covSSEWriter struct {
	hdr  http.Header
	text syncBuffer
}

func (w *covSSEWriter) Header() http.Header         { return w.hdr }
func (w *covSSEWriter) WriteHeader(int)             {}
func (w *covSSEWriter) Flush()                      {}
func (w *covSSEWriter) Write(b []byte) (int, error) { return w.text.Write(b) }

func covErr[T any](_ T, err error) error { return err }

func covEC(name string, fields []schema.Field, rels ...entity.Relation) entity.EntityConfig {
	return entity.EntityConfig{Name: name, Table: name, Fields: fields, Relations: rels}.WithTimestamps(false)
}

func covHook(ch *CrudHandler, ht hook.HookType, fn func(context.Context, any) error) {
	if ch.Hooks == nil {
		ch.Hooks = hook.NewHookRegistry()
	}
	ch.Hooks.RegisterHook(ht, fn)
}

func covClosedNotes(t *testing.T) *CrudHandler {
	t.Helper()
	ch, dbc := covNotesHandler(t)
	dbc.Close()
	return ch
}

func covBatchDo(t *testing.T, fn http.HandlerFunc, method, body string, want int) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	fn(rec, batchReq(method, body))
	wantStatus(t, rec, want)
	return rec
}

func covBatchHandler(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	return newTestHandler(t, covEC("bn", []schema.Field{strField("title", true)}), `CREATE TABLE bn (id TEXT PRIMARY KEY, title TEXT)`)
}

func batchReq(method, body string) *http.Request {
	r := withTestUser(httptest.NewRequest(method, "/bn/_batch", strings.NewReader(body)), "u1")
	r.Header.Set("Content-Type", "application/json")
	return r
}

func covCamelHandler(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	ch, dbc := newTestHandler(t, covEC("people", []schema.Field{strField("full_name", true), intField("age")}), `CREATE TABLE people (id TEXT PRIMARY KEY, full_name TEXT, age INTEGER)`)
	return ch.WithJSONCase(CaseCamel), dbc
}

func covRelEntity() *entity.Entity {
	return entity.Define("posts", entity.EntityConfig{
		Name: "posts", Table: "posts", Scope: &entity.ScopeConfig{SoftDelete: true},
		Fields: []schema.Field{
			strField("title", true), {Name: "body", Type: schema.Text}, {Name: "views", Type: schema.Int, Default: 0},
			{Name: "rating", Type: schema.Float}, {Name: "price", Type: schema.Decimal}, boolField("published"),
			{Name: "status", Type: schema.Enum, Values: []string{"draft", "published"}}, {Name: "uid", Type: schema.UUID},
			{Name: "ts", Type: schema.Timestamp}, {Name: "d", Type: schema.Date}, {Name: "meta", Type: schema.JSON},
			{Name: "rel", Type: schema.Relation}, {Name: "img", Type: schema.Image}, {Name: "doc", Type: schema.File},
			{Name: "slug", Type: schema.String, Unique: true}, {Name: "secret", Type: schema.String, Hidden: true},
		},
		Relations: []entity.Relation{
			entity.BelongsTo("author", "users", "author_id"), entity.HasMany("comments", "comments", "post_id"),
			entity.HasOne("profile", "profiles", "post_id"), entity.ManyToMany("tags", "tags", "post_tags", "post_id", "tag_id"),
		},
		Endpoints: []entity.Endpoint{{Method: "POST", Path: "/posts/{id}/publish", Description: "Publish a post"}, {Method: "POST", Path: "/posts/{id}/archive"}},
	}.WithTimestamps(false))
}

func covTenantHandler(t *testing.T, table, col string) (*CrudHandler, *sql.DB) {
	t.Helper()
	return newTestHandler(t, scopedEntity(table, "", true, false, strField(col)), `CREATE TABLE `+table+` (id TEXT PRIMARY KEY, tenant_id TEXT, `+col+` TEXT)`)
}

func covRelWorldWithBob(t *testing.T) *CrudHandler {
	t.Helper()
	ch, db, _ := covRelWorld(t)
	seedRows(t, db, "users", []map[string]any{{"id": "u2", "name": "bob"}})
	seedRows(t, db, "posts", []map[string]any{{"id": "p3", "title": "third", "author_id": "u2"}})
	return ch
}

func covRunEventStream(t *testing.T, ch *CrudHandler, ctx context.Context, emit func(), want string) string {
	t.Helper()
	sctx, cancel := context.WithCancel(ctx)
	w, done := &covSSEWriter{hdr: http.Header{}}, make(chan struct{})
	go func() {
		ch.EventStream()(w, httptest.NewRequest("GET", "/_events", nil).WithContext(sctx))
		close(done)
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("EventStream did not return after cancel")
		}
	}()
	seatWaitUntil(t, func() bool { return strings.Contains(w.text.String(), ": subscribed") })
	emit()
	seatWaitUntil(t, func() bool { return strings.Contains(w.text.String(), want) })
	return w.text.String()
}

func covMultipartFile(t *testing.T, field, filename string, data []byte) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile(field, filename)
	mustNoErr(t, err)
	_, _ = fw.Write(data)
	mw.Close()
	return &buf, mw.FormDataContentType()
}

func oversizedBatchBody(key, item string) string {
	return `{"` + key + `":[` + strings.TrimSuffix(strings.Repeat(item+",", MaxBatchSize+1), ",") + `]}`
}

func explicitTenantRec(t *testing.T, name string, fields ...schema.Field) (*CrudHandler, *sql.DB, *insertRecorder) {
	t.Helper()
	dbc, cfg := openTestDB(t, `CREATE TABLE `+name+` (id TEXT PRIMARY KEY, tenant_id TEXT, body TEXT)`), covEC(name, fields)
	cfg.Scope = &entity.ScopeConfig{MultiTenant: true, TenantField: "tenant_id"}
	ent := entity.Define(name, cfg)
	ent.SetDB(dbc)
	rec := &insertRecorder{db: dbc}
	return NewCrudHandler(ent, rec).WithJSONCase(CaseSnake), dbc, rec
}

func TestCreate_AppliesDefaults(t *testing.T) {
	ch, _ := newTestHandler(t, covEC("df", []schema.Field{strField("title", true), {Name: "status", Type: schema.String, Default: "draft"}}), `CREATE TABLE df (id TEXT PRIMARY KEY, title TEXT, status TEXT)`)
	if got, err := ch.CreateOne(context.Background(), map[string]any{"title": "x"}); err != nil || got["status"] != "draft" {
		t.Fatalf("CreateOne = %v, %v", got, err)
	}
}

func TestInjectTenant_StampsColumn(t *testing.T) {
	ent := entity.Define("mt", scopedEntity("mt", "", true, false, strField("body")))
	ch, d1, d2 := NewCrudHandler(ent, nil).WithJSONCase(CaseSnake), map[string]any{"body": "x"}, map[string]any{"body": "y"}
	ch.InjectTenant(d1, tenant.SetTenantID(context.Background(), "T1"))
	ch.InjectTenant(d2, context.Background())
	if d1[ent.Config.TenantColumn()] != "T1" || d2[ent.Config.TenantColumn()] != nil {
		t.Errorf("InjectTenant mismatch: d1=%v d2=%v", d1, d2)
	}
}

func TestCreate_TenantMissing(t *testing.T) {
	ch, _ := covTenantHandler(t, "mt2", "body")
	wantStatus(t, doHTTP(t, ch.Create(), "POST", "/mt2", `{"body":"x"}`), http.StatusUnauthorized)
}

func TestCreate_ExplicitTenantField_NoDuplicateColumn(t *testing.T) {
	ch, dbc, rec := explicitTenantRec(t, "mt_explicit", strField("body"), strField("tenant_id"))
	created, err := ch.CreateOne(tenant.SetTenantID(context.Background(), "tenant-xyz"), map[string]any{"body": "hello"})
	var stored string
	if mustNoErr(t, err); created["body"] != "hello" || dbc.QueryRow("SELECT tenant_id FROM mt_explicit WHERE id = $1", created["id"]).Scan(&stored) != nil || stored != "tenant-xyz" {
		t.Fatalf("created=%v stored=%q", created, stored)
	}
	rec.assertTenantOnce(t)
}

func TestUpsert_ExplicitTenantField_NoDuplicateColumn(t *testing.T) {
	ch, dbc, rec := explicitTenantRec(t, "mt_explicit_upsert", strField("id"), strField("body"), strField("tenant_id"))
	ctx := tenant.SetTenantID(context.Background(), "tenant-xyz")
	for _, body := range []string{"hello", "hello-again"} {
		res, err := ch.UpsertOne(ctx, map[string]any{"id": "up-1", "body": body})
		var stored string
		if mustNoErr(t, err); res["body"] != body || dbc.QueryRow("SELECT tenant_id FROM mt_explicit_upsert WHERE id = 'up-1'").Scan(&stored) != nil || stored != "tenant-xyz" {
			t.Fatalf("upsert=%v stored=%q", res, stored)
		}
		rec.assertTenantOnce(t)
	}
}

func TestAfterHooks_RunOnAllOps(t *testing.T) {
	ch, _ := covNotesHandler(t)
	fired, all := map[hook.HookType]bool{}, []hook.HookType{hook.AfterCreate, hook.AfterUpdate, hook.AfterDelete, hook.AfterGet, hook.AfterList}
	for _, ht := range all {
		covHook(ch, ht, func(context.Context, any) error { fired[ht] = true; return nil })
	}
	created, _ := ch.CreateOne(context.Background(), map[string]any{"title": "x"})
	id := created["id"].(string)
	_, _ = ch.UpdateOne(context.Background(), id, map[string]any{"title": "y"})
	doHTTP(t, ch.Get(), "GET", "/notes/"+id, nil, asUser("u1"), withPathID(id))
	doHTTP(t, ch.List(), "GET", "/notes", nil, asUser("u1"))
	if _ = ch.DeleteOne(context.Background(), id); len(fired) != len(all) {
		t.Errorf("fired %d/%d hooks: %v", len(fired), len(all), fired)
	}
}

func TestEagerLoad_InvalidIdentifiers(t *testing.T) {
	dbc, ent := openTestDB(t, `CREATE TABLE p (id TEXT PRIMARY KEY)`), entity.Define("p", covEC("p", nil))
	for _, rel := range []entity.Relation{{Type: entity.RelHasMany, Name: "r", Entity: "bad name!", ForeignKey: []string{"x"}}, {Type: entity.RelHasMany, Name: "r", Entity: "users", ForeignKey: []string{"bad fk!"}}} {
		mustErr(t, covErr(EagerLoad(context.Background(), dbc, ent, []entity.Relation{rel}, []string{"1"})))
	}
}

func TestEagerLoad_InvalidParentTable(t *testing.T) {
	dbc := openTestDB(t, `CREATE TABLE x (id TEXT PRIMARY KEY)`)
	ent := entity.Define("bad", entity.EntityConfig{Name: "bad", Table: "bad name!"}.WithTimestamps(false))
	mustErr(t, covErr(EagerLoad(context.Background(), dbc, ent, []entity.Relation{entity.HasMany("r", "x", "x_id")}, []string{"1"})))
}

func TestInclude_SoftDeleteAndHiddenScrub(t *testing.T) {
	hs, _, dbc := newGraphHandlers(t, []entity.EntityConfig{
		scopedEntity("scomments", "", false, true, strField("post_id"), strField("body"), schema.Field{Name: "secret", Type: schema.String, Hidden: true}),
		covEC("sposts", []schema.Field{strField("title")}, entity.HasMany("comments", "scomments", "post_id")),
	}, `CREATE TABLE sposts (id TEXT PRIMARY KEY, title TEXT)`, `CREATE TABLE scomments (id TEXT PRIMARY KEY, post_id TEXT, body TEXT, secret TEXT, deleted_at TEXT)`)
	seedRows(t, dbc, "sposts", []map[string]any{{"id": "p1", "title": "t"}})
	seedRows(t, dbc, "scomments", []map[string]any{{"id": "c1", "post_id": "p1", "body": "live", "secret": "SHH", "deleted_at": nil}, {"id": "c2", "post_id": "p1", "body": "gone", "secret": "SHH2", "deleted_at": "2026-01-01"}})
	comments, _ := decodeListResponse(t, doHTTP(t, hs["sposts"].List(), "GET", "/sposts?include=comments", nil, asUser("u1")).Body.String()).Data[0]["comments"].([]any)
	if len(comments) != 1 || comments[0].(map[string]any)["secret"] != nil {
		t.Fatalf("comments = %v", comments)
	}
}

func TestCursor_WithFiltersAndExtraWhere(t *testing.T) {
	ch, dbc := covItems(t, func(c *entity.EntityConfig) { c.Pagination = &entity.PaginationConfig{CursorField: "seq"} }, 6)
	covHook(ch, hook.BeforeList, func(_ context.Context, d any) error { d.(*hook.ListPayload).AddWhere("seq >= $1", 1); return nil })
	mustExec(t, dbc, `UPDATE items SET name = 'x' WHERE id = 'c'`)
	rec := doHTTP(t, ch.List(), "GET", "/items?cursor=&limit=2&name=n", nil, asUser("u1"))
	if wantStatus(t, rec, http.StatusOK); joinedIDs(decodeListResponse(t, rec.Body.String()).Data) != "b,d" {
		t.Errorf("ids = %s, want b,d", joinedIDs(decodeListResponse(t, rec.Body.String()).Data))
	}
}

func TestStream_WithSortAndExtraWhere(t *testing.T) {
	ch, _ := covItems(t, nil, 5)
	covHook(ch, hook.BeforeList, func(_ context.Context, d any) error { d.(*hook.ListPayload).AddWhere("seq >= $1", 2); return nil })
	rec := doHTTP(t, ch.List(), "GET", "/items?stream=true&sort=-seq", nil, asUser("u1"))
	if r := decodeListResponse(t, rec.Body.String()); rec.Code != http.StatusOK || joinedIDs(r.Data) != "e,d,c" || r.Total != 3 {
		t.Errorf("stream = %d %s", rec.Code, rec.Body.String())
	}
}

func TestList_PaginatedTotalPages(t *testing.T) {
	ch, _ := covItems(t, nil, 5)
	if resp := decodeListResponse(t, doHTTP(t, ch.List(), "GET", "/items?page=1&limit=2", nil, asUser("u1")).Body.String()); resp.Total != 5 || resp.TotalPages != 3 {
		t.Errorf("pagination = %d/%d", resp.Total, resp.TotalPages)
	}
}

func TestEventStream_FilterDropsByTenant(t *testing.T) {
	ch, _ := covTenantHandler(t, "mte", "body")
	if d := emitAndCapture(t, ch, tenant.SetTenantID(context.Background(), "A"), event.EntityCreated, map[string]any{"id": "1", "body": "a"}); d[eventKeyTenantID] != "A" {
		t.Errorf("tenant key = %v, want A", d[eventKeyTenantID])
	}
}

func TestScanRowsPooled_ScanError(t *testing.T) {
	ch, dbc := covNotesHandler(t)
	_, _ = ch.CreateOne(context.Background(), map[string]any{"title": "x"})
	rows, err := dbc.Query(`SELECT id, title FROM notes`)
	mustNoErr(t, err)
	defer rows.Close()
	mustErr(t, covErr(scanRowsPooledWithKeys(rows, []string{"id"}, []string{"id"})))
}

func TestProjection_DuplicateFields(t *testing.T) {
	ch, _ := covNotesHandler(t)
	cols, err := ch.projectFromRequestQ(queryValues(t, httptest.NewRequest("GET", "/notes?fields=title,title,,body", nil)))
	if mustNoErr(t, err); strings.Count(","+strings.Join(cols, ",")+",", ",title,") != 1 {
		t.Errorf("duplicate title not de-duped: %v", cols)
	}
}

func TestNestedInclude_HasManyUnderBelongsTo(t *testing.T) {
	hs, _, dbc := newGraphHandlers(t, []entity.EntityConfig{
		covEC("hbooks", []schema.Field{strField("author_id"), strField("book_title")}),
		covEC("husers", []schema.Field{strField("full_name")}, entity.HasMany("books", "hbooks", "author_id")),
		covEC("hposts", []schema.Field{strField("title"), strField("author_id")}, entity.BelongsTo("author", "husers", "author_id")),
	}, `CREATE TABLE husers (id TEXT PRIMARY KEY, full_name TEXT)`, `CREATE TABLE hposts (id TEXT PRIMARY KEY, title TEXT, author_id TEXT)`, `CREATE TABLE hbooks (id TEXT PRIMARY KEY, author_id TEXT, book_title TEXT)`)
	seedRows(t, dbc, "husers", []map[string]any{{"id": "u1", "full_name": "Alice A"}})
	seedRows(t, dbc, "hposts", []map[string]any{{"id": "p1", "title": "post", "author_id": "u1"}})
	seedRows(t, dbc, "hbooks", []map[string]any{{"id": "b1", "author_id": "u1", "book_title": "Book One"}, {"id": "b2", "author_id": "u1", "book_title": "Book Two"}})
	rec := doHTTP(t, hs["hposts"].WithJSONCase(CaseCamel).List(), "GET", "/hposts?include=author.books", nil, asUser("u1"))
	if b, _ := decodeListResponse(t, rec.Body.String()).Data[0]["author"].(map[string]any)["books"].([]any); rec.Code != http.StatusOK || len(b) != 2 || b[0].(map[string]any)["bookTitle"] == nil {
		t.Fatalf("books mismatch: %d %s", rec.Code, rec.Body.String())
	}
}

func TestMarshalEntity_Error(t *testing.T) {
	mustErr(t, covErr(MarshalEntity(&struct{ Ch chan int }{Ch: make(chan int)})))
}

func TestUnmarshalEntity_Error(t *testing.T) {
	var dest map[string]any
	mustErr(t, UnmarshalEntity(map[string]any{"ch": make(chan int)}, &dest))
}

func TestTypedFind_UnmarshalError(t *testing.T) {
	ch, _ := newTestHandler(t, covEC("tq", []schema.Field{strField("n")}), `CREATE TABLE tq (id TEXT PRIMARY KEY, n TEXT)`)
	_, _ = ch.CreateOne(context.Background(), map[string]any{"n": "not-an-int"})
	mustErr(t, covErr(NewTypedQuery[struct{ N int }](ch).Find(context.Background())))
}

func TestSanitizeDefault_ShortStringAndFloat(t *testing.T) {
	if sanitizeDefault("short") != "short" || sanitizeDefault(3.14) != "3.14" {
		t.Error("sanitizeDefault short/float mismatch")
	}
}

func TestIsSafeMediaURL_BareFilenameWithDot(t *testing.T) {
	if !isSafeMediaURL("photo.png") || !isSafeMediaURL("path?x=1") {
		t.Error("relative dot/query paths should be safe")
	}
}

func TestRequireTenantContext_Present(t *testing.T) {
	ch, _ := covTenantHandler(t, "mt3", "body")
	mustNoErr(t, ch.requireTenantContext(tenant.SetTenantID(context.Background(), "T1")))
}

func TestPool_OversizedDrop(t *testing.T) {
	big := make([]map[string]any, 0, maxPooledMapEntries+1)
	returnRowSlice(&big)
	r, p := borrowRowSlice(), borrowPtrSlice(maxPooledMapEntries+1)
	returnRowSlice(r)
	returnPtrSlice(p)
	g := borrowPtrSlice(0)
	if cap(*r) > maxPooledMapEntries || len(*p) != maxPooledMapEntries+1 || cap(*g) > maxPooledMapEntries {
		t.Errorf("pool oversized: row=%d ptr=%d g=%d", cap(*r), len(*p), cap(*g))
	}
	returnPtrSlice(g)
}

func TestJsonKeysFor_Mismatch(t *testing.T) {
	ch, _ := covNotesHandler(t)
	if len(ch.jsonKeysFor([]string{"id", "title"})) != 2 || len(ch.jsonKeysFor([]string{"id", "title", "other"})) != 3 {
		t.Error("jsonKeysFor subset/mismatch wrong len")
	}
}

func TestBuildExistsSubquery_UnknownRelType(t *testing.T) {
	nf := nestedFilter{Relation: entity.Relation{Type: entity.RelationType(99), Name: "r", Entity: "x"}, Field: "name", Op: filter.OpEq, Value: "v"}
	if s, _ := buildExistsSubquery("posts", []string{"id"}, nf); s != "1 = 0" {
		t.Errorf("sql = %q", s)
	}
}

func TestSplitSegmentFilter_CloseBeforeOpen(t *testing.T) {
	if _, f := splitSegmentFilter("rel)x(y"); f != "" {
		t.Errorf("filter = %q, want empty", f)
	}
}

func TestParseScopedFilters_Errors(t *testing.T) {
	for _, bad := range []string{"nofield", "tag_in=" + strings.TrimSuffix(strings.Repeat("x|", maxScopedINEntries+1), "|")} {
		mustErr(t, covErr(parseScopedFilters(bad, nil, "path")))
	}
	_, e0 := parseScopedFilters("ghost=1", []schema.Field{strField("status")}, "path")
	o1, e1 := parseScopedFilters(" , status=draft , ", nil, "path")
	o2, e2 := parseScopedFilters("tag_in=a|b|c", nil, "path")
	if e0 == nil || e1 != nil || len(o1) != 1 || o1[0].Field != "status" || e2 != nil || len(o2) != 3 {
		t.Fatalf("parseScopedFilters: e0=%v o1=%+v(%v) o2=%+v(%v)", e0, o1, e1, o2, e2)
	}
}

func TestScopedInclude_INFilter(t *testing.T) {
	ch, _, _ := covRelWorld(t)
	wantStatus(t, doHTTP(t, ch.List(), "GET", "/posts?include=comments(body_in=nice|ok)", nil, asUser("u1")), http.StatusOK)
}

func TestUpsert_NoUpdatableFields_DoNothing(t *testing.T) {
	ch, dbc := newTestHandler(t, covEC("only_id", nil), `CREATE TABLE only_id (id TEXT PRIMARY KEY)`)
	_, e1 := ch.UpsertOne(context.Background(), map[string]any{"id": "x1"})
	_, _ = ch.UpsertOne(context.Background(), map[string]any{"id": "x1"})
	if e1 != nil || rowCount(t, dbc, "only_id") != 1 {
		t.Errorf("DO NOTHING: err=%v rows=%d", e1, rowCount(t, dbc, "only_id"))
	}
}

func TestScopedInclude_ManyToManyFilter(t *testing.T) {
	if n := scopedIncludeCount(t, "tags(label=go)", "tags"); n != 1 {
		t.Errorf("scoped m2m tags = %d, want 1", n)
	}
}

func TestNestedInclude_HasOneUnderBelongsTo(t *testing.T) {
	hs, _, dbc := newGraphHandlers(t, []entity.EntityConfig{
		covEC("o2settings", []schema.Field{strField("user_id"), strField("theme")}),
		covEC("o2users", []schema.Field{strField("name")}, entity.HasOne("settings", "o2settings", "user_id")),
		covEC("o2posts", []schema.Field{strField("title"), strField("author_id")}, entity.BelongsTo("author", "o2users", "author_id")),
	}, `CREATE TABLE o2users (id TEXT PRIMARY KEY, name TEXT)`, `CREATE TABLE o2posts (id TEXT PRIMARY KEY, title TEXT, author_id TEXT)`, `CREATE TABLE o2settings (id TEXT PRIMARY KEY, user_id TEXT, theme TEXT)`)
	seedRows(t, dbc, "o2users", []map[string]any{{"id": "u1", "name": "alice"}})
	seedRows(t, dbc, "o2posts", []map[string]any{{"id": "p1", "title": "t", "author_id": "u1"}})
	seedRows(t, dbc, "o2settings", []map[string]any{{"id": "s1", "user_id": "u1", "theme": "dark"}})
	rec := doHTTP(t, hs["o2posts"].List(), "GET", "/o2posts?include=author.settings", nil, asUser("u1"))
	if wantStatus(t, rec, http.StatusOK); decodeListResponse(t, rec.Body.String()).Data[0]["author"].(map[string]any)["settings"].(map[string]any)["theme"] != "dark" {
		t.Errorf("settings mismatch: %s", rec.Body.String())
	}
}

func TestMultipart_PlainValuesAndStrayFilePart(t *testing.T) {
	ch, dbc := covUploadHandler(t)
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("caption", "hello")
	fw, _ := mw.CreateFormFile("not_a_field", "x.bin")
	_, _ = fw.Write([]byte("ignored"))
	mw.Close()
	wantStatus(t, doHTTP(t, ch.Create(), "POST", "/media", buf.Bytes(), asUser("u1"), withHeader("Content-Type", mw.FormDataContentType())), http.StatusCreated)
	var cap string
	if mustNoErr(t, dbc.QueryRow("SELECT caption FROM media LIMIT 1").Scan(&cap)); cap != "hello" {
		t.Errorf("caption = %q", cap)
	}
}

func TestParseMultipartBody_Direct_EmptyValue(t *testing.T) {
	ch, _ := covUploadHandler(t)
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("caption", "x")
	mw.Close()
	req := httptest.NewRequest("POST", "/media", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if body, _, err := ch.parseMultipartBody(req); err != nil || body["caption"] != "x" {
		t.Fatalf("parseMultipartBody = %v, %v", body, err)
	}
}

func TestHookErrorsPropagate(t *testing.T) {
	upd := func(ch *CrudHandler, id string) error {
		return covErr(ch.UpdateOne(context.Background(), id, map[string]any{"title": "y"}))
	}
	del := func(ch *CrudHandler, id string) error { return ch.DeleteOne(context.Background(), id) }
	for ht, run := range map[hook.HookType]func(*CrudHandler, string) error{
		hook.AfterCreate: func(ch *CrudHandler, _ string) error {
			return covErr(ch.CreateOne(context.Background(), map[string]any{"title": "y"}))
		},
		hook.BeforeUpdate: upd, hook.AfterUpdate: upd, hook.BeforeDelete: del, hook.AfterDelete: del,
	} {
		ch, _ := covNotesHandler(t)
		created, _ := ch.CreateOne(context.Background(), map[string]any{"title": "x"})
		covHook(ch, ht, func(context.Context, any) error { return errors.New("boom") })
		mustErr(t, run(ch, created["id"].(string)))
	}
}

func TestUpsert_WithHooksDefaultsAutoFields(t *testing.T) {
	ch, _ := newTestHandler(t, covEC("up", []schema.Field{strField("title", true), {Name: "status", Type: schema.String, Default: "draft"}, {Name: "code", Type: schema.UUID, AutoGenerate: schema.AutoUUID}}), `CREATE TABLE up (id TEXT PRIMARY KEY, title TEXT, status TEXT, code TEXT)`)
	before, after := false, false
	covHook(ch, hook.BeforeCreate, func(context.Context, any) error { before = true; return nil })
	covHook(ch, hook.AfterCreate, func(context.Context, any) error { after = true; return nil })
	if res, err := ch.UpsertOne(context.Background(), map[string]any{"id": "u1", "title": "t"}); err != nil || !before || !after || res["status"] != "draft" || res["code"] == nil || res["code"] == "" {
		t.Fatalf("upsert = %v (%v) before=%v after=%v", res, err, before, after)
	}
}

func TestUpsertBlankOptionalField(t *testing.T) {
	ch, _ := newTestHandler(t, covEC("upq", []schema.Field{strField("title"), intField("qty"), {Name: "due", Type: schema.Date}}), `CREATE TABLE upq (id TEXT PRIMARY KEY, title TEXT, qty INTEGER, due TEXT)`)
	ctx := context.Background()
	r1, e1 := ch.UpsertOne(ctx, map[string]any{"id": "k1", "title": "a", "qty": "", "due": ""})
	_, e2 := ch.UpsertOne(ctx, map[string]any{"id": "k1", "title": "a", "qty": 5})
	r3, e3 := ch.UpsertOne(ctx, map[string]any{"id": "k1", "title": "b", "qty": ""})
	if e1 != nil || r1["qty"] != nil || e2 != nil || e3 != nil || r3["qty"] != nil || r3["title"] != "b" {
		t.Fatalf("blank optional upsert: r1=%v(%v) e2=%v r3=%v(%v)", r1, e1, e2, r3, e3)
	}
}

func TestUpsertBlankImageKeepsFile(t *testing.T) {
	ch, _ := newTestHandler(t, covEC("upi", []schema.Field{strField("title"), {Name: "cover", Type: schema.Image}}), `CREATE TABLE upi (id TEXT PRIMARY KEY, title TEXT, cover TEXT)`)
	ctx := context.Background()
	_, e1 := ch.UpsertOne(ctx, map[string]any{"id": "k1", "title": "a", "cover": "https://cdn.example.com/a.png"})
	if res, e2 := ch.UpsertOne(ctx, map[string]any{"id": "k1", "title": "b", "cover": ""}); e1 != nil || e2 != nil || res["cover"] != "https://cdn.example.com/a.png" {
		t.Fatalf("cover = %v (%v/%v)", res, e1, e2)
	}
}

func TestUpsertBlankKeyPartRefused(t *testing.T) {
	cfg := covEC("upk", []schema.Field{strField("org"), intField("seq"), strField("title")})
	cfg.PrimaryKey = []string{"org", "seq"}
	ch, _ := newTestHandler(t, cfg, `CREATE TABLE upk (org TEXT, seq INTEGER, title TEXT, PRIMARY KEY (org, seq))`)
	var ve *ValidationError
	if _, err := ch.UpsertOne(context.Background(), map[string]any{"org": "a", "seq": "", "title": "c"}); !errors.As(err, &ve) {
		t.Errorf("err = %v, want ValidationError", err)
	}
}

func TestUpsert_BeforeCreateHookError(t *testing.T) {
	ch, _ := covNotesHandler(t)
	covHook(ch, hook.BeforeCreate, func(context.Context, any) error { return errors.New("upsert before boom") })
	var bhe *beforeHookError
	if _, err := ch.UpsertOne(context.Background(), map[string]any{"id": "x", "title": "t"}); !errors.As(err, &bhe) {
		t.Errorf("err = %v, want beforeHookError", err)
	}
}

func TestUpsert_ValidationError(t *testing.T) {
	ch, _ := covNotesHandler(t)
	var ve *ValidationError
	if _, err := ch.UpsertOne(context.Background(), map[string]any{"id": "x"}); !errors.As(err, &ve) {
		t.Errorf("err = %v, want ValidationError", err)
	}
}

func TestUpsert_MultiTenantStamps(t *testing.T) {
	ch, dbc := covTenantHandler(t, "tup", "title")
	_, err := ch.UpsertOne(tenant.SetTenantID(context.Background(), "T9"), map[string]any{"id": "x", "title": "t"})
	var tid string
	if mustNoErr(t, err); dbc.QueryRow("SELECT tenant_id FROM tup WHERE id='x'").Scan(&tid) != nil || tid != "T9" {
		t.Errorf("tenant_id = %q", tid)
	}
}

func TestCursor_WithNestedFilter(t *testing.T) {
	ch := covRelWorldWithBob(t)
	ch.Entity.Config.Pagination.CursorField = "id"
	rec := doHTTP(t, ch.List(), "GET", "/posts?cursor=&author.name=alice", nil, asUser("u1"))
	if wantStatus(t, rec, http.StatusOK); joinedIDs(decodeListResponse(t, rec.Body.String()).Data) != "p1,p2" {
		t.Errorf("ids = %s", joinedIDs(decodeListResponse(t, rec.Body.String()).Data))
	}
}

func TestStream_WithNestedFilter(t *testing.T) {
	rec := doHTTP(t, covRelWorldWithBob(t).List(), "GET", "/posts?stream=true&author.name=alice&sort=id", nil, asUser("u1"))
	if r := decodeListResponse(t, rec.Body.String()); rec.Code != http.StatusOK || joinedIDs(r.Data) != "p1,p2" || r.Total != 2 {
		t.Errorf("stream = %d %s", rec.Code, rec.Body.String())
	}
}

func TestCursor_IncludeDBError(t *testing.T) {
	ch, _ := covMissingTargetWorld(t)
	ch.Entity.Config.Pagination.CursorField = "id"
	wantStatus(t, doHTTP(t, ch.List(), "GET", "/eposts?cursor=&include=comments", nil, asUser("u1")), http.StatusInternalServerError)
}

func TestEventStream_FilterDropsNonMatching(t *testing.T) {
	ch, _ := covOwnerNotesHandler(t)
	ch.Events = event.NewEventBus()
	if body := covRunEventStream(t, ch, ctxWithUser("alice"), func() {
		ch.Events.EmitAsync(context.Background(), event.Event{Type: event.EntityCreated, Data: map[string]any{eventKeyEntity: "other", eventKeyOwnerID: "alice"}})
		ch.EmitEvent(ctxWithUser("bob"), event.EntityCreated, map[string]any{"id": "n2", "user_id": "bob"})
		ch.EmitEvent(ctxWithUser("alice"), event.EntityCreated, map[string]any{"id": "n1", "user_id": "alice"})
	}, "n1"); !strings.Contains(body, "n1") || strings.Contains(body, "n2") {
		t.Errorf("SSE body = %s", body)
	}
}

func TestBatchUpdate_EmptyAndTooBig(t *testing.T) {
	ch, _ := covBatchHandler(t)
	covBatchDo(t, ch.BatchUpdate(), http.MethodPatch, `{"items":[]}`, http.StatusBadRequest)
	covBatchDo(t, ch.BatchUpdate(), http.MethodPatch, oversizedBatchBody("items", `{"id":"x","title":"y"}`), http.StatusBadRequest)
}

func TestBatchUpdate_NonStringID(t *testing.T) {
	ch, _ := covBatchHandler(t)
	covBatchDo(t, ch.BatchUpdate(), "PATCH", `{"items":[{"id":123,"title":"y"}]}`, http.StatusBadRequest)
}

func TestBatchDelete_TooBig(t *testing.T) {
	ch, _ := covBatchHandler(t)
	covBatchDo(t, ch.BatchDelete(), "DELETE", oversizedBatchBody("ids", `"x"`), http.StatusBadRequest)
}

func TestInProcessBatch_RollbackErrors(t *testing.T) {
	ch, _ := covNotesHandler(t)
	mustErr(t, covErr(ch.BatchUpdateMany(context.Background(), []string{"ghost"}, []map[string]any{{"title": "x"}})))
	mustErr(t, covErr(ch.BatchDeleteMany(context.Background(), []string{"ghost"})))
}

func TestInProcess_TenantGuards(t *testing.T) {
	ch, _ := covTenantHandler(t, "tg", "body")
	mustErr(t, covErr(ch.CreateOne(context.Background(), map[string]any{"body": "x"})))
	mustErr(t, covErr(ch.BatchCreateMany(context.Background(), []map[string]any{{"body": "x"}})))
}

func TestHTTPCreate_MultiTenantStampsColumn(t *testing.T) {
	ch, dbc := covTenantHandler(t, "htc", "body")
	_, err := ch.CreateOne(tenant.SetTenantID(context.Background(), "T1"), map[string]any{"body": "x"})
	var tid string
	if mustNoErr(t, err); dbc.QueryRow("SELECT tenant_id FROM htc LIMIT 1").Scan(&tid) != nil || tid != "T1" {
		t.Errorf("tenant_id = %q", tid)
	}
}

func TestDoUpdate_ValidatesMediaURL(t *testing.T) {
	ch, _ := covUploadHandler(t)
	created, _ := ch.CreateOne(context.Background(), map[string]any{"caption": "c", "photo": "https://ok/a.png"})
	id := created["id"].(string)
	wantStatus(t, doHTTP(t, ch.Update(), "PUT", "/media/"+id, `{"photo":"javascript:alert(1)"}`, asUser("u1"), withPathID(id)), http.StatusBadRequest)
}

func TestLLMMD_NotesCombinations(t *testing.T) {
	ent := entity.Define("combo", covEC("combo", []schema.Field{{Name: "code", Type: schema.String, Unique: true, Default: "AUTO"}, {Name: "kind", Type: schema.Enum, Unique: true, Values: []string{"a", "b"}}}))
	if md := EntityLLMMD(ent); !strings.Contains(md, "unique, default: AUTO") || !strings.Contains(md, `unique, values: a\|b`) {
		t.Errorf("missing combined notes:\n%s", md)
	}
}

func TestMCP_RegisterToolDuplicateError(t *testing.T) {
	ent, dbc, r := covSimpleEntity(t)
	ch, srv := NewCrudHandler(ent, dbc).WithJSONCase(CaseSnake), mcp.NewServer()
	RegisterCrudRoutes(r, ch, "/widgets")
	mustNoErr(t, RegisterEntityMCPTools(srv, ch, r))
	mustErr(t, RegisterEntityMCPTools(srv, ch, r))
}

func TestTypedQuery_DeleteAllSoftDelete(t *testing.T) {
	ch, dbc := newTestHandler(t, scopedEntity("sd", "", false, true, strField("title")), `CREATE TABLE sd (id TEXT PRIMARY KEY, title TEXT, deleted_at TEXT)`)
	_, _ = ch.CreateOne(context.Background(), map[string]any{"title": "a"})
	n, err := NewTypedQuery[covNote](ch).Where(entity.NewStringColumn("title").Eq("a")).DeleteAll(context.Background())
	var del any
	if _ = dbc.QueryRow("SELECT deleted_at FROM sd LIMIT 1").Scan(&del); err != nil || n != 1 || del == nil {
		t.Fatalf("soft DeleteAll n=%d err=%v del=%v", n, err, del)
	}
}

func TestTypedQuery_FindIncludeError(t *testing.T) {
	ch, _ := covMissingTargetWorld(t)
	mustErr(t, covErr(NewTypedQuery[covNote](ch).Include("comments").Find(context.Background())))
}

func TestDecodeCursorAny_FieldNotInSet(t *testing.T) {
	ch := covItemsPaged(t, entity.PaginationConfig{CursorFields: []string{"seq", "id"}}, 4)
	if page := decodeJSON[struct{ Cursor string }](t, doHTTP(t, ch.List(), "GET", "/items?cursor=&limit=2", nil, asUser("u1"))); page.Cursor != "" {
		mustErr(t, covErr(decodeCursorAny(page.Cursor, []string{"seq", "other"})))
	}
}

func TestThreeLevelNestedInclude(t *testing.T) {
	hs, _, dbc := newGraphHandlers(t, []entity.EntityConfig{
		covEC("l3div", []schema.Field{strField("org_id"), strField("label")}),
		covEC("l3orgs", []schema.Field{strField("name")}, entity.HasMany("divisions", "l3div", "org_id")),
		covEC("l3users", []schema.Field{strField("name"), strField("org_id")}, entity.BelongsTo("org", "l3orgs", "org_id")),
		covEC("l3posts", []schema.Field{strField("title"), strField("author_id")}, entity.BelongsTo("author", "l3users", "author_id")),
	}, `CREATE TABLE l3users (id TEXT PRIMARY KEY, name TEXT, org_id TEXT)`, `CREATE TABLE l3orgs (id TEXT PRIMARY KEY, name TEXT)`, `CREATE TABLE l3div (id TEXT PRIMARY KEY, org_id TEXT, label TEXT)`, `CREATE TABLE l3posts (id TEXT PRIMARY KEY, title TEXT, author_id TEXT)`)
	seedRows(t, dbc, "l3users", []map[string]any{{"id": "u1", "name": "alice", "org_id": "o1"}})
	seedRows(t, dbc, "l3orgs", []map[string]any{{"id": "o1", "name": "Acme"}})
	seedRows(t, dbc, "l3div", []map[string]any{{"id": "d1", "org_id": "o1", "label": "Eng"}, {"id": "d2", "org_id": "o1", "label": "Sales"}})
	seedRows(t, dbc, "l3posts", []map[string]any{{"id": "p1", "title": "t", "author_id": "u1"}})
	rec := doHTTP(t, hs["l3posts"].WithJSONCase(CaseCamel).List(), "GET", "/l3posts?include=author.org.divisions", nil, asUser("u1"))
	wantStatus(t, rec, http.StatusOK)
	if divs, _ := decodeListResponse(t, rec.Body.String()).Data[0]["author"].(map[string]any)["org"].(map[string]any)["divisions"].([]any); len(divs) != 2 {
		t.Fatalf("divisions = %d, want 2", len(divs))
	}
}

func TestEagerLoad_HasManyMultipleChildren(t *testing.T) {
	dbc := openTestDB(t, `CREATE TABLE emposts (id TEXT PRIMARY KEY)`, `CREATE TABLE emcomments (id TEXT PRIMARY KEY, post_id TEXT, body TEXT)`)
	seedRows(t, dbc, "emposts", []map[string]any{{"id": "p1"}})
	seedRows(t, dbc, "emcomments", []map[string]any{{"id": "c1", "post_id": "p1", "body": "one"}, {"id": "c2", "post_id": "p1", "body": "two"}})
	if got, err := EagerLoad(context.Background(), dbc, entity.Define("emposts", covEC("emposts", nil)), []entity.Relation{entity.HasMany("comments", "emcomments", "post_id")}, []string{"p1"}); err != nil || len(got["p1"]["comments"].([]map[string]any)) != 2 {
		t.Fatalf("got = %v, %v", got, err)
	}
}

func TestEagerLoad_BelongsToNoMatch(t *testing.T) {
	dbc := openTestDB(t, `CREATE TABLE bnposts (id TEXT PRIMARY KEY, author_id TEXT)`, `CREATE TABLE bnusers (id TEXT PRIMARY KEY, name TEXT)`)
	seedRows(t, dbc, "bnposts", []map[string]any{{"id": "p1", "author_id": ""}})
	got, err := EagerLoad(context.Background(), dbc, entity.Define("bnposts", covEC("bnposts", []schema.Field{strField("author_id")})), []entity.Relation{entity.BelongsTo("author", "bnusers", "author_id")}, []string{"p1"})
	if _, ok := got["p1"]["author"]; err != nil || ok {
		t.Fatalf("unmatched belongsTo = %v, %v", got, err)
	}
}

func TestEagerLoad_SoftDeleteManyToMany(t *testing.T) {
	dbc := openTestDB(t, `CREATE TABLE smposts (id TEXT PRIMARY KEY)`, `CREATE TABLE smtags (id TEXT PRIMARY KEY, label TEXT, deleted_at TEXT)`, `CREATE TABLE smpivot (post_id TEXT, tag_id TEXT)`)
	seedRows(t, dbc, "smposts", []map[string]any{{"id": "p1"}})
	seedRows(t, dbc, "smtags", []map[string]any{{"id": "t1", "label": "live", "deleted_at": nil}, {"id": "t2", "label": "gone", "deleted_at": "2026-01-01"}})
	seedRows(t, dbc, "smpivot", []map[string]any{{"post_id": "p1", "tag_id": "t1"}, {"post_id": "p1", "tag_id": "t2"}})
	tags, posts := entity.Define("smtags", scopedEntity("smtags", "", false, true, strField("label"))), entity.Define("smposts", covEC("smposts", nil))
	m2m := entity.ManyToMany("tags", "smtags", "smpivot", "post_id", "tag_id")
	m2m.ForeignKey = []string{"tag_id"}
	if got, err := EagerLoad(context.Background(), dbc, posts, []entity.Relation{m2m}, []string{"p1"}, stubRegistry{byName: map[string]*entity.Entity{"smtags": tags, "smposts": posts}}); err != nil || len(got["p1"]["tags"].([]map[string]any)) != 1 {
		t.Fatalf("m2m soft-delete = %v, %v", got, err)
	}
}

func TestInclude_ScopedSoftDeleteManyToMany(t *testing.T) {
	hs, _, dbc := newGraphHandlers(t, []entity.EntityConfig{
		scopedEntity("imtags", "", false, true, strField("label")),
		covEC("imposts", []schema.Field{strField("title")}, entity.ManyToMany("tags", "imtags", "impivot", "post_id", "tag_id")),
	}, `CREATE TABLE imposts (id TEXT PRIMARY KEY, title TEXT)`, `CREATE TABLE imtags (id TEXT PRIMARY KEY, label TEXT, deleted_at TEXT)`, `CREATE TABLE impivot (post_id TEXT, tag_id TEXT)`)
	seedRows(t, dbc, "imposts", []map[string]any{{"id": "p1", "title": "t"}})
	seedRows(t, dbc, "imtags", []map[string]any{{"id": "t1", "label": "live", "deleted_at": nil}, {"id": "t2", "label": "gone", "deleted_at": "2026-01-01"}})
	seedRows(t, dbc, "impivot", []map[string]any{{"post_id": "p1", "tag_id": "t1"}, {"post_id": "p1", "tag_id": "t2"}})
	if tags, _ := decodeListResponse(t, doHTTP(t, hs["imposts"].List(), "GET", "/imposts?include=tags", nil, asUser("u1")).Body.String()).Data[0]["tags"].([]any); len(tags) != 1 {
		t.Fatalf("tags = %d, want 1", len(tags))
	}
}

func TestCursor_BackwardComposite(t *testing.T) {
	ch := covItemsPaged(t, entity.PaginationConfig{CursorFields: []string{"seq", "id"}}, 6)
	page := decodeJSON[struct{ Cursor string }](t, doHTTP(t, ch.List(), "GET", "/items?cursor=&limit=2", nil, asUser("u1")))
	wantStatus(t, doHTTP(t, ch.List(), "GET", "/items?cursor="+page.Cursor+"&direction=backward&limit=2", nil, asUser("u1")), http.StatusOK)
}

func TestEagerFiltered_InvalidFilterField(t *testing.T) {
	dbc := openTestDB(t, `CREATE TABLE efc (id TEXT PRIMARY KEY)`)
	node := &IncludeNode{Name: "comments", Relation: entity.HasMany("comments", "efcomments", "post_id"), Target: entity.Define("efcomments", covEC("efcomments", []schema.Field{strField("post_id")})), Filters: []filter.ParsedFilter{{Field: "bad field", Op: filter.OpEq, Value: "x"}}}
	mustErr(t, loadIncludeNode(context.Background(), dbc, "efc", []string{"id"}, node, []string{"1"}, newResult("1"), newIncludeBudget()))
}

func TestStream_WriteErrorAborts(t *testing.T) {
	ch, _ := covItems(t, nil, 5)
	w := &covFailWriter{failAfter: 0}
	ch.List()(w, buildTestRequest(t, "GET", "/items?stream=true", nil, asUser("u1")))
	if w.calls != 1 {
		t.Errorf("writes = %d, want 1", w.calls)
	}
}

func TestStream_RowWriteErrorAborts(t *testing.T) {
	ch, _ := covItems(t, nil, 5)
	w := &covFailWriter{failAfter: 2}
	ch.List()(w, buildTestRequest(t, "GET", "/items?stream=true", nil, asUser("u1")))
	if w.calls != 3 {
		t.Errorf("writes = %d, want 3", w.calls)
	}
}

func TestInclude_NotPresentRelations(t *testing.T) {
	hs, _, dbc := newGraphHandlers(t, []entity.EntityConfig{
		covEC("npusers", []schema.Field{strField("name")}), covEC("npcomments", []schema.Field{strField("post_id"), strField("body")}), covEC("npprofiles", []schema.Field{strField("post_id"), strField("bio")}),
		covEC("npposts", []schema.Field{strField("title"), strField("author_id")}, entity.BelongsTo("author", "npusers", "author_id"), entity.HasMany("comments", "npcomments", "post_id"), entity.HasOne("profile", "npprofiles", "post_id")),
	}, `CREATE TABLE npusers (id TEXT PRIMARY KEY, name TEXT)`, `CREATE TABLE npposts (id TEXT PRIMARY KEY, title TEXT, author_id TEXT)`, `CREATE TABLE npcomments (id TEXT PRIMARY KEY, post_id TEXT, body TEXT)`, `CREATE TABLE npprofiles (id TEXT PRIMARY KEY, post_id TEXT, bio TEXT)`)
	seedRows(t, dbc, "npusers", []map[string]any{{"id": "u1", "name": "alice"}})
	seedRows(t, dbc, "npposts", []map[string]any{{"id": "p1", "title": "has", "author_id": "u1"}, {"id": "p2", "title": "orphan", "author_id": "missing"}})
	seedRows(t, dbc, "npcomments", []map[string]any{{"id": "c1", "post_id": "p1", "body": "x"}})
	seedRows(t, dbc, "npprofiles", []map[string]any{{"id": "pr1", "post_id": "p1", "bio": "b"}})
	rec := doHTTP(t, hs["npposts"].List(), "GET", "/npposts?include=author,comments,profile", nil, asUser("u1"))
	wantStatus(t, rec, http.StatusOK)
	var p2 map[string]any
	for _, row := range decodeListResponse(t, rec.Body.String()).Data {
		if row["id"] == "p2" {
			p2 = row
		}
	}
	if comments, ok := p2["comments"].([]any); p2 == nil || p2["author"] != nil || !ok || len(comments) != 0 {
		t.Fatalf("orphan p2 = %v", p2)
	}
}

func TestDeepConvertMap_JSONArrayField(t *testing.T) {
	ch, _ := covCamelHandler(t)
	raw, _, err := ch.deepConvertMap(map[string]any{"full_name": "x", "tags_list": []any{map[string]any{"tag_id": 1}, "plain"}}, nil, map[uintptr]*convertedSubtree{}, newIncludeBudget())
	mustNoErr(t, err)
	if a, ok := raw.(map[string]any)["tagsList"].([]any); !ok || a[0].(map[string]any)["tagId"] != 1 {
		t.Fatalf("array convert mismatch: %+v", raw)
	}
}

func TestRawRelationValue_WrongTypes(t *testing.T) {
	hm, bt := entity.HasMany("comments", "c", "post_id"), entity.BelongsTo("author", "u", "author_id")
	if rawRelationValue(hm, "bad", true) == nil || rawRelationValue(bt, "bad", true) != nil || rawRelationValue(hm, nil, false) == nil || rawRelationValue(bt, nil, false) != nil {
		t.Error("rawRelationValue fallback mismatch")
	}
}

func TestFormatRelationValueDeep_WrongTypes(t *testing.T) {
	ch, _ := covNotesHandler(t)
	hm, bt := entity.HasMany("comments", "c", "post_id"), entity.BelongsTo("author", "u", "author_id")
	fmtDeep := func(rel entity.Relation, val any, present bool) any {
		out, err := ch.formatRelationValueDeep(rel, nil, val, present, map[uintptr]*convertedSubtree{}, newIncludeBudget())
		mustNoErr(t, err)
		return out
	}
	if fmtDeep(hm, "bad", true) == nil || fmtDeep(bt, "bad", true) != nil || fmtDeep(bt, nil, false) != nil {
		t.Error("formatRelationValueDeep fallback mismatch")
	}
}

func TestMarshalStructToRow_UnmarshalError(t *testing.T) {
	mustErr(t, covErr(MarshalEntity(42)))
}

func TestEagerLoad_BelongsToNoSourceRows(t *testing.T) {
	dbc := openTestDB(t, `CREATE TABLE bsposts (id TEXT PRIMARY KEY, author_id TEXT)`, `CREATE TABLE bsusers (id TEXT PRIMARY KEY, name TEXT)`)
	if got, err := EagerLoad(context.Background(), dbc, entity.Define("bsposts", covEC("bsposts", []schema.Field{strField("author_id")})), []entity.Relation{entity.BelongsTo("author", "bsusers", "author_id")}, []string{"ghost"}); err != nil || got["ghost"]["author"] != nil {
		t.Fatalf("got = %v, %v", got, err)
	}
}

func TestInclude_BelongsToNoSourceRows(t *testing.T) {
	hs, _, dbc := newGraphHandlers(t, []entity.EntityConfig{
		covEC("ibsusers", []schema.Field{strField("name")}),
		covEC("ibsposts", []schema.Field{strField("title"), strField("author_id")}, entity.BelongsTo("author", "ibsusers", "author_id")),
	}, `CREATE TABLE ibsposts (id TEXT PRIMARY KEY, title TEXT, author_id TEXT)`, `CREATE TABLE ibsusers (id TEXT PRIMARY KEY, name TEXT)`)
	seedRows(t, dbc, "ibsposts", []map[string]any{{"id": "p1", "title": "t", "author_id": "u1"}})
	seedRows(t, dbc, "ibsusers", []map[string]any{{"id": "u1", "name": "alice"}})
	if _, err := hs["ibsposts"].GetOne(context.Background(), "ghost", []string{"author"}); !errors.Is(err, errNotFound) {
		t.Errorf("GetOne ghost = %v", err)
	}
}

func TestUpsertPreflight_MultiTenantOnly(t *testing.T) {
	ch, dbc := covTenantHandler(t, "upt", "body")
	ctx := tenant.SetTenantID(context.Background(), "T1")
	_, e1 := ch.UpsertOne(ctx, map[string]any{"id": "r1", "body": "a"})
	_, e2 := ch.UpsertOne(ctx, map[string]any{"id": "r1", "body": "b"})
	var body string
	if e1 != nil || e2 != nil || dbc.QueryRow("SELECT body FROM upt WHERE id='r1'").Scan(&body) != nil || body != "b" {
		t.Errorf("upsert mt: e1=%v e2=%v body=%q", e1, e2, body)
	}
}

func TestUpsertPreflight_NoPKSupplied(t *testing.T) {
	ch, _ := newTestHandler(t, scopedEntity("upn", "", false, true, strField("title")), `CREATE TABLE upn (id TEXT PRIMARY KEY, title TEXT, deleted_at TEXT)`)
	if res, err := ch.UpsertOne(context.Background(), map[string]any{"title": "noid"}); err != nil || res["id"] == nil || res["id"] == "" {
		t.Fatalf("upsert = %v, %v", res, err)
	}
}

func TestUpsert_AfterCreateHookError(t *testing.T) {
	ch, _ := covNotesHandler(t)
	covHook(ch, hook.AfterCreate, func(context.Context, any) error { return errors.New("upsert after boom") })
	mustErr(t, covErr(ch.UpsertOne(context.Background(), map[string]any{"id": "x", "title": "t"})))
}

func TestMultipart_EmptyFieldValue(t *testing.T) {
	ch, _ := covUploadHandler(t)
	req := httptest.NewRequest("POST", "/media", io.NopCloser(strings.NewReader("--b\r\nContent-Disposition: form-data; name=\"caption\"\r\n\r\nhello\r\n--b--\r\n")))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=b")
	if out, _, err := ch.parseMultipartBody(req); err != nil || out["caption"] != "hello" {
		t.Fatalf("parseMultipartBody = %v, %v", out, err)
	}
}

func TestParseMultipartBody_BadBody(t *testing.T) {
	ch, _ := covUploadHandler(t)
	req := httptest.NewRequest("POST", "/media", io.NopCloser(strings.NewReader("not multipart")))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=b")
	_, _, err := ch.parseMultipartBody(req)
	mustErr(t, err)
}

func TestValidationError_Error(t *testing.T) {
	if got := (&ValidationError{fields: map[string][]schema.Violation{"name": {{Reason: schema.ReasonRequired}}}}).Error(); got != "validation failed: name is required" {
		t.Errorf("Error = %q", got)
	}
}

func TestTenantMissingError_Error(t *testing.T) {
	if !strings.Contains((&tenantMissingError{}).Error(), "tenant") {
		t.Error("tenantMissingError missing 'tenant'")
	}
}

func TestClassifyDoErr_AllBranches(t *testing.T) {
	ctx := context.Background()
	v := classifyDoErr(ctx, 0, &ValidationError{fields: map[string][]schema.Violation{"a": {{Reason: schema.ReasonRequired}}}})
	h := classifyDoErr(ctx, 0, &beforeHookError{err: errors.New("hook said no")})
	nf := classifyDoErr(ctx, 0, errNotFound)
	no := classifyDoErr(ctx, 0, errNoFieldsToUpdate)
	g := classifyDoErr(ctx, 3, errors.New("driver boom"))
	if v.Error != "validation failed" || v.Reason != "validation_failed" || v.Fields["a"][0] != "is required" || v.FieldReasons["a"][0] != "required" ||
		h.Error != "hook said no" || h.Reason != "" || nf.Error != "not found" || nf.Reason != "not_found" ||
		no.Error != "no fields to update" || g.Error != "internal server error" || g.Index != 3 {
		t.Errorf("classifyDoErr mismatch: v=%+v h=%+v nf=%+v no=%+v g=%+v", v, h, nf, no, g)
	}
}

func TestBatchCreate_HTTP(t *testing.T) {
	ch, _ := covBatchHandler(t)
	if r := decodeBatch(t, covBatchDo(t, ch.BatchCreate(), "POST", `{"items":[{"title":"a"},{"title":"b"}]}`, http.StatusOK)); !r.Committed || len(r.Results) != 2 {
		t.Errorf("batch create = %+v", r)
	}
}

func TestBatchCreate_HTTP_RollbackScrubsData(t *testing.T) {
	ch, dbc := covBatchHandler(t)
	resp := decodeBatch(t, covBatchDo(t, ch.BatchCreate(), "POST", `{"items":[{"title":"a"},{"body":"x"}]}`, http.StatusBadRequest))
	if resp.Committed || rowCount(t, dbc, "bn") != 0 {
		t.Fatalf("rollback failed: %+v rows=%d", resp, rowCount(t, dbc, "bn"))
	}
	for _, r := range resp.Results {
		if r.Data != nil {
			t.Errorf("rolled-back result carries Data: %+v", r)
		}
	}
}

func TestBatchCreate_BadContentType(t *testing.T) {
	ch, _ := covBatchHandler(t)
	wantStatus(t, doHTTP(t, ch.BatchCreate(), "POST", "/bn/_batch", `{"items":[]}`, asUser("u1"), withHeader("Content-Type", "text/plain")), http.StatusUnsupportedMediaType)
}

func TestBatchUpdate_HTTP(t *testing.T) {
	ch, _ := covBatchHandler(t)
	c1, _ := ch.CreateOne(context.Background(), map[string]any{"title": "a"})
	c2, _ := ch.CreateOne(context.Background(), map[string]any{"title": "b"})
	covBatchDo(t, ch.BatchUpdate(), "PATCH", `{"items":[{"id":"`+c1["id"].(string)+`","title":"A"},{"id":"`+c2["id"].(string)+`","title":"B"}]}`, http.StatusOK)
}

func TestBatchUpdate_MissingID(t *testing.T) {
	ch, _ := covBatchHandler(t)
	covBatchDo(t, ch.BatchUpdate(), "PATCH", `{"items":[{"title":"no id"}]}`, http.StatusBadRequest)
}

func TestBatchDelete_HTTP(t *testing.T) {
	ch, _ := covBatchHandler(t)
	c1, _ := ch.CreateOne(context.Background(), map[string]any{"title": "a"})
	covBatchDo(t, ch.BatchDelete(), "DELETE", `{"ids":["`+c1["id"].(string)+`"]}`, http.StatusOK)
}

func TestBatchDelete_MissingID(t *testing.T) {
	ch, _ := covBatchHandler(t)
	covBatchDo(t, ch.BatchDelete(), "DELETE", `{"ids":["ghost"]}`, http.StatusBadRequest)
}

func TestBatch_BadJSON(t *testing.T) {
	ch, _ := covBatchHandler(t)
	for _, fn := range []http.HandlerFunc{ch.BatchCreate(), ch.BatchUpdate(), ch.BatchDelete()} {
		covBatchDo(t, fn, "POST", `{not json`, http.StatusBadRequest)
	}
}

func TestNestedInclude_AuthorOrg(t *testing.T) {
	hs, _, dbc := newGraphHandlers(t, []entity.EntityConfig{
		covEC("orgs", []schema.Field{strField("name")}),
		covEC("nusers", []schema.Field{strField("name"), strField("org_id")}, entity.BelongsTo("org", "orgs", "org_id")),
		covEC("nposts", []schema.Field{strField("title"), strField("author_id")}, entity.BelongsTo("author", "nusers", "author_id")),
	}, `CREATE TABLE orgs (id TEXT PRIMARY KEY, name TEXT)`, `CREATE TABLE nusers (id TEXT PRIMARY KEY, name TEXT, org_id TEXT)`, `CREATE TABLE nposts (id TEXT PRIMARY KEY, title TEXT, author_id TEXT)`)
	seedRows(t, dbc, "orgs", []map[string]any{{"id": "o1", "name": "Acme"}})
	seedRows(t, dbc, "nusers", []map[string]any{{"id": "u1", "name": "alice", "org_id": "o1"}})
	seedRows(t, dbc, "nposts", []map[string]any{{"id": "p1", "title": "first", "author_id": "u1"}})
	rec := doHTTP(t, hs["nposts"].List(), "GET", "/nposts?include=author.org", nil, asUser("u1"))
	if wantStatus(t, rec, http.StatusOK); decodeListResponse(t, rec.Body.String()).Data[0]["author"].(map[string]any)["org"].(map[string]any)["name"] != "Acme" {
		t.Errorf("nested org mismatch: %s", rec.Body.String())
	}
}

func TestTypedQuery_FindDBError(t *testing.T) {
	ch, ctx := covClosedNotes(t), context.Background()
	for _, err := range []error{
		covErr(NewTypedQuery[covNote](ch).Find(ctx)), covErr(NewTypedQuery[covNote](ch).First(ctx)),
		covErr(NewTypedQuery[covNote](ch).Count(ctx)), covErr(NewTypedQuery[covNote](ch).Exists(ctx)),
		covErr(NewTypedQuery[covNote](ch).UpdateAll(ctx, map[string]any{"title": "x"})), covErr(NewTypedQuery[covNote](ch).DeleteAll(ctx)),
	} {
		mustErr(t, err)
	}
}

func TestInProcess_DBErrors(t *testing.T) {
	ch, ctx := covClosedNotes(t), context.Background()
	for _, err := range []error{covErr(ch.GetOne(ctx, "x", nil)), covErr(ch.ListAll(ctx, ListOptions{})), covErr(ch.CountAll(ctx, ListOptions{})), covErr(ch.CreateOne(ctx, map[string]any{"title": "x"}))} {
		mustErr(t, err)
	}
}

func TestList_DBError(t *testing.T) {
	wantStatus(t, doHTTP(t, covClosedNotes(t).List(), "GET", "/notes", nil, asUser("u1")), http.StatusInternalServerError)
}

func TestGet_DBError(t *testing.T) {
	wantStatus(t, doHTTP(t, covClosedNotes(t).Get(), "GET", "/notes/x", nil, asUser("u1"), withPathID("x")), http.StatusInternalServerError)
}

func TestHookErrors_MapTo400(t *testing.T) {
	ch, _ := covNotesHandler(t)
	covHook(ch, hook.BeforeCreate, func(context.Context, any) error { return errors.New("rejected by hook") })
	if rec := doHTTP(t, ch.Create(), "POST", "/notes", `{"title":"x"}`, asUser("u1")); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "rejected by hook") {
		t.Errorf("got %d %s", rec.Code, rec.Body.String())
	}
}

func TestBeforeListHookError_MapTo400(t *testing.T) {
	ch, _ := covNotesHandler(t)
	covHook(ch, hook.BeforeList, func(context.Context, any) error { return errors.New("list denied") })
	wantStatus(t, doHTTP(t, ch.List(), "GET", "/notes", nil, asUser("u1")), http.StatusBadRequest)
}

func TestBeforeGetHookError_MapTo400(t *testing.T) {
	ch, _ := covNotesHandler(t)
	covHook(ch, hook.BeforeGet, func(context.Context, any) error { return errors.New("get denied") })
	for _, target := range []string{"/notes/x", "/notes/x?fields=bogus"} {
		if rec := doHTTP(t, ch.Get(), "GET", target, nil, asUser("u1"), withPathID("x")); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "get denied") {
			t.Errorf("%s: got %d %s, want the hook's refusal", target, rec.Code, rec.Body.String())
		}
	}
}

func TestBodyTooLarge(t *testing.T) {
	ch, _ := covNotesHandler(t)
	wantStatus(t, doHTTP(t, ch.Create(), "POST", "/notes", `{"title":"`+strings.Repeat("x", int(MaxJSONBodyBytes)+100)+`"}`, asUser("u1")), http.StatusRequestEntityTooLarge)
}

func TestBatchCreate_BodyTooLarge(t *testing.T) {
	ch, _ := covBatchHandler(t)
	covBatchDo(t, ch.BatchCreate(), "POST", `{"items":[{"title":"`+strings.Repeat("x", int(MaxJSONBodyBytes)+100)+`"}]}`, http.StatusRequestEntityTooLarge)
}

func TestList_ScanErr(t *testing.T) {
	ch, _ := covFaultNotes(t)
	covFault.set(func(c *covFaults) { c.nextErrOn = "title" })
	wantStatus(t, doHTTP(t, ch.List(), "GET", "/notes", nil, asUser("u1")), http.StatusInternalServerError)
}

func TestList_RejectsUnknownFilter(t *testing.T) {
	ch, _ := covFaultNotes(t)
	if rec := doHTTP(t, ch.List(), "GET", "/notes?title_zz=x", nil, asUser("u1")); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "title_zz") {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
}

func TestGet_BadInclude(t *testing.T) {
	ch, _, _ := covFaultRelWorld(t)
	wantStatus(t, doHTTP(t, ch.Get(), "GET", "/posts/p1?include=ghostrel", nil, asUser("u1"), withPathID("p1")), http.StatusBadRequest)
}

func TestGet_BadProjection(t *testing.T) {
	ch, _ := covFaultNotes(t)
	wantStatus(t, doHTTP(t, ch.Get(), "GET", "/notes/n1?fields=nope", nil, asUser("u1"), withPathID("n1")), http.StatusBadRequest)
}

func TestGet_IncludeChildQueryErr(t *testing.T) {
	ch, _, _ := covFaultRelWorld(t)
	covFault.set(func(c *covFaults) { c.queryErrOn = "FROM comments " })
	wantStatus(t, doHTTP(t, ch.Get(), "GET", "/posts/p1?include=comments", nil, asUser("u1"), withPathID("p1")), http.StatusInternalServerError)
}

func TestGetOne_IncludeChildErr(t *testing.T) {
	ch, _, _ := covFaultRelWorld(t)
	covFault.set(func(c *covFaults) { c.queryErrOn = "FROM comments " })
	if _, err := ch.GetOne(context.Background(), "p1", []string{"comments"}); !errors.Is(err, errCovInjected) {
		t.Fatalf("GetOne = %v", err)
	}
}

func TestGetOne_BadInclude(t *testing.T) {
	ch, _, _ := covFaultRelWorld(t)
	mustErr(t, covErr(ch.GetOne(context.Background(), "p1", []string{"ghostrel"})))
}

func TestListAll_ScanErr(t *testing.T) {
	ch, _ := covFaultNotes(t)
	covFault.set(func(c *covFaults) { c.nextErrOn = "title" })
	if _, err := ch.ListAll(context.Background(), ListOptions{}); !errors.Is(err, errCovInjected) {
		t.Fatalf("ListAll = %v", err)
	}
}

func TestListAll_BadInclude(t *testing.T) {
	ch, _, _ := covFaultRelWorld(t)
	mustErr(t, covErr(ch.ListAll(context.Background(), ListOptions{Includes: []string{"ghostrel"}})))
}

func TestCursor_ScanErr(t *testing.T) {
	ch, _ := covFaultNotes(t)
	covFault.set(func(c *covFaults) { c.nextErrOn = "title" })
	wantStatus(t, doHTTP(t, ch.List(), "GET", "/notes?cursor=", nil, asUser("u1")), http.StatusInternalServerError)
}

func TestStream_MidScanErr(t *testing.T) {
	ch, _ := covFaultNotes(t)
	covFault.set(func(c *covFaults) { c.nextErrOn = "title" })
	if rec := doHTTP(t, ch.List(), "GET", "/notes?stream=true", nil, asUser("u1")); !strings.Contains(rec.Body.String(), `"data":[`) {
		t.Fatalf("missing envelope: %s", rec.Body.String())
	}
}

func TestTypedFind_ScanErr(t *testing.T) {
	ch, _ := covFaultNotes(t)
	covFault.set(func(c *covFaults) { c.nextErrOn = "title" })
	if _, err := NewTypedQuery[covNote](ch).Find(context.Background()); !errors.Is(err, errCovInjected) {
		t.Fatalf("Find = %v", err)
	}
}

func TestTypedFirst_BadInclude(t *testing.T) {
	ch, _, _ := covFaultRelWorld(t)
	mustErr(t, covErr(NewTypedQuery[covNote](ch).Include("ghostrel").First(context.Background())))
}

func TestList_NestedFilterClosureRuns(t *testing.T) {
	ch, _, _ := covRelWorld(t)
	wantStatus(t, doHTTP(t, ch.List(), "GET", "/posts?author.name=alice", nil, asUser("u1")), http.StatusOK)
}

func TestParseIncludeTree_EmptySegment(t *testing.T) {
	ch, _, reg := covRelWorld(t)
	if nodes, err := parseIncludeTreeQ(queryValues(t, httptest.NewRequest("GET", "/posts?include=.", nil)), ch.Entity, reg); err != nil || len(nodes) != 0 {
		t.Fatalf("nodes = %d, %v", len(nodes), err)
	}
}

func TestParseIncludeTree_NestedTargetUnregistered(t *testing.T) {
	ch, _, _ := covRelWorld(t)
	if _, err := parseIncludeTreeQ(queryValues(t, httptest.NewRequest("GET", "/posts?include=author.profile", nil)), ch.Entity, stubRegistry{byName: map[string]*entity.Entity{"posts": ch.Entity}}); err == nil || !strings.Contains(err.Error(), "not registered") {
		t.Fatalf("err = %v", err)
	}
}

func TestParseIncludeTree_ScopedFilterParseError(t *testing.T) {
	ch, _, reg := covRelWorld(t)
	mustErr(t, covErr(parseIncludeTreeQ(queryValues(t, httptest.NewRequest("GET", "/posts?include=comments(=bad)", nil)), ch.Entity, reg)))
}

func TestApplyIncludeTree_RowWithNilID(t *testing.T) {
	ch, _, reg := covRelWorld(t)
	nodes, err := buildIncludeNodesFromNames(ch.Entity, reg, []string{"comments"})
	mustNoErr(t, err)
	rows := []map[string]any{{"id": "p1", "title": "first"}, {"id": nil, "title": "ghost"}, {"title": "missing-id"}}
	mustNoErr(t, ch.applyIncludeTree(context.Background(), rows, nodes))
	if len(rows[0]["comments"].([]map[string]any)) != 2 || rows[1]["comments"] != nil || rows[2]["comments"] != nil {
		t.Errorf("rows = %v", rows)
	}
}

func TestApplyIncludeTree_ChildWithZeroRows(t *testing.T) {
	ch, _, reg := covRelWorld(t)
	reg.byName["users"].Config.Relations = []entity.Relation{entity.HasMany("profiles", "profiles", "post_id")}
	nodes, err := buildIncludeNodesFromNames(ch.Entity, reg, []string{"author.profiles"})
	mustNoErr(t, err)
	mustNoErr(t, ch.applyIncludeTree(context.Background(), []map[string]any{{"id": "p9", "title": "orphan", "author_id": "ghost"}}, nodes))
}

func TestRecurseLoadOnRawRows_CompositeKey(t *testing.T) {
	ch, _, reg := covRelWorld(t)
	target := *reg.byName["users"]
	target.Config.PrimaryKey = []string{"id", "name"}
	child := &IncludeNode{Name: "profile", Relation: entity.HasOne("profile", "profiles", "post_id"), Target: reg.byName["profiles"]}
	if err := ch.recurseLoadOnRawRows(context.Background(), &target, []*IncludeNode{child}, []map[string]any{{"id": "u1", "name": "alice"}}, newIncludeBudget()); !errors.Is(err, entity.ErrCompositeKey) {
		t.Fatalf("err = %v, want ErrCompositeKey", err)
	}
}

func TestRecurseLoadOnRawRows_NoIDs(t *testing.T) {
	ch, dbc, reg := covRelWorld(t)
	_ = dbc.Close()
	raw, child := []map[string]any{{"name": "no-id"}}, &IncludeNode{Name: "profile", Relation: entity.HasOne("profile", "profiles", "post_id"), Target: reg.byName["profiles"]}
	if err := ch.recurseLoadOnRawRows(context.Background(), reg.byName["users"], []*IncludeNode{child}, raw, newIncludeBudget()); err != nil || raw[0]["profile"] != nil {
		t.Fatalf("err=%v row=%v", err, raw[0])
	}
}

func TestRecurseLoadOnRawRows_GrandchildBranches(t *testing.T) {
	ch, _, reg := covRelWorld(t)
	reg.byName["users"].Config.Relations = []entity.Relation{entity.HasMany("profiles", "profiles", "post_id")}
	gc := &IncludeNode{Name: "profiles", Relation: entity.HasMany("profiles", "profiles", "post_id"), Target: reg.byName["profiles"]}
	child := &IncludeNode{Name: "profiles", Relation: entity.HasMany("profiles", "profiles", "post_id"), Target: reg.byName["profiles"], Children: []*IncludeNode{gc}}
	mustNoErr(t, ch.recurseLoadOnRawRows(context.Background(), reg.byName["users"], []*IncludeNode{child}, []map[string]any{{"id": "u1", "name": "alice"}, {"id": nil, "name": "ghost"}}, newIncludeBudget()))
}

func TestRecurseLoadOnRawRows_ChildLoadError(t *testing.T) {
	ch, _, reg := covFaultRelWorld(t)
	covFault.set(func(c *covFaults) { c.queryErrOn = "FROM profiles " })
	child := &IncludeNode{Name: "profiles", Relation: entity.HasMany("profiles", "profiles", "post_id"), Target: reg.byName["profiles"]}
	if err := ch.recurseLoadOnRawRows(context.Background(), reg.byName["users"], []*IncludeNode{child}, []map[string]any{{"id": "u1", "name": "alice"}}, newIncludeBudget()); !errors.Is(err, errCovInjected) {
		t.Fatalf("err = %v", err)
	}
}

func TestApplyIncludeTree_NestedLoadError(t *testing.T) {
	ch, _, reg := covFaultRelWorld(t)
	reg.byName["users"].Config.Relations = []entity.Relation{entity.HasMany("profiles", "profiles", "post_id")}
	nodes, err := buildIncludeNodesFromNames(ch.Entity, reg, []string{"author.profiles"})
	mustNoErr(t, err)
	covFault.set(func(c *covFaults) { c.queryErrOn = "FROM profiles " })
	if err := ch.applyIncludeTree(context.Background(), []map[string]any{{"id": "p1", "title": "first", "author_id": "u1"}}, nodes); !errors.Is(err, errCovInjected) {
		t.Fatalf("err = %v", err)
	}
}

func TestRecurseLoadOnRawRows_GrandchildLoadError(t *testing.T) {
	ch, _, reg := covFaultRelWorld(t)
	gc := &IncludeNode{Name: "comments", Relation: entity.HasMany("comments", "comments", "post_id"), Target: reg.byName["comments"]}
	child := &IncludeNode{Name: "profiles", Relation: entity.HasMany("profiles", "profiles", "post_id"), Target: reg.byName["profiles"], Children: []*IncludeNode{gc}}
	covFault.set(func(c *covFaults) { c.queryErrOn = "FROM comments " })
	if err := ch.recurseLoadOnRawRows(context.Background(), reg.byName["users"], []*IncludeNode{child}, []map[string]any{{"id": "p1", "name": "alice"}}, newIncludeBudget()); !errors.Is(err, errCovInjected) {
		t.Fatalf("err = %v", err)
	}
}

func TestGatherLoadedRows_Branches(t *testing.T) {
	loaded := map[string]map[string]any{"p1": {"comments": []map[string]any{{"id": "c1"}, {"id": "c2"}}}, "p2": {"author": map[string]any{"id": "u1"}}, "p3": {}}
	if out := gatherLoadedRows(loaded, "comments"); len(out) != 2 {
		t.Fatalf("len = %d, want 2", len(out))
	}
}

func TestSSE_NonMapDataDropped(t *testing.T) {
	ch, _ := covTenantHandler(t, "tnotes", "title")
	ch.Events = event.NewEventBus()
	ctx := tenant.SetTenantID(ctxWithUser("alice"), "t-alice")
	if body := covRunEventStream(t, ch, ctx, func() {
		_ = ch.Events.Emit(ctx, event.Event{Type: event.EntityCreated, Data: "not-a-map"})
		_ = ch.Events.Emit(ctx, event.Event{Type: event.EntityCreated, Data: map[string]any{eventKeyEntity: "tnotes", eventKeyTenantID: "t-alice", "marker": "kept"}})
	}, `"marker":"kept"`); strings.Contains(body, "not-a-map") {
		t.Errorf("non-map event leaked: %s", body)
	}
}

func TestSSE_TenantMismatchDropped(t *testing.T) {
	ch, _ := covTenantHandler(t, "tnotes", "title")
	ch.Events = event.NewEventBus()
	ctx := tenant.SetTenantID(ctxWithUser("alice"), "t-alice")
	emit := func(tid string) {
		_ = ch.Events.Emit(ctx, event.Event{Type: event.EntityCreated, Data: map[string]any{eventKeyEntity: "tnotes", eventKeyTenantID: tid, "marker": tid}})
	}
	if body := covRunEventStream(t, ch, ctx, func() { emit("t-bob"); emit("t-alice") }, `"marker":"t-alice"`); strings.Contains(body, "t-bob") {
		t.Errorf("SECURITY: t-bob leaked: %s", body)
	}
}

func TestParseMultipartBody_EmptySlices(t *testing.T) {
	ch, _ := covUploadHandler(t)
	req := httptest.NewRequest("POST", "/media", strings.NewReader(""))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=x")
	req.MultipartForm = &multipart.Form{Value: map[string][]string{"caption": {}}, File: map[string][]*multipart.FileHeader{"photo": nil}}
	body, _, err := ch.parseMultipartBody(req)
	if _, hasC := body["caption"]; err != nil || hasC || body["photo"] != nil {
		t.Fatalf("body = %v, %v", body, err)
	}
}

func TestMultipartCreate_ProcessFileError(t *testing.T) {
	ch, _ := covUploadHandler(t)
	body, ct := covMultipartFile(t, "photo", "bad.png", []byte("MZ\x00\x00executable payload"))
	if doHTTP(t, ch.Create(), "POST", "/media", body.Bytes(), withHeader("Content-Type", ct)).Code == http.StatusCreated {
		t.Fatal("invalid image upload succeeded")
	}
}

func TestJSONKeysFor_SignatureChangeRefreshes(t *testing.T) {
	ch, _ := covNotesHandler(t)
	cols := ch.visibleFields()
	_ = ch.jsonKeysFor(cols)
	ch.Entity.Config.Fields = append(ch.Entity.Config.Fields, strField("extra"))
	if len(ch.jsonKeysFor(cols)) == 0 {
		t.Fatal("expected refreshed keys")
	}
}

func TestUpdate_BodyTooLarge(t *testing.T) {
	ch, _ := covNotesHandler(t)
	wantStatus(t, doHTTP(t, ch.Update(), "PATCH", "/notes/n1", `{"title":"`+strings.Repeat("x", int(MaxJSONBodyBytes)+100)+`"}`, asUser("u1"), withPathID("n1")), http.StatusRequestEntityTooLarge)
}

func TestValidateMediaURLs_BareFilename(t *testing.T) {
	ch, _ := covUploadHandler(t)
	mustNoErr(t, ch.validateMediaURLs(map[string]any{"photo": "barefilename"}))
}

func TestRunToolRequest_MarshalError(t *testing.T) {
	mustErr(t, covErr(runToolRequest(context.Background(), http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), http.MethodPost, "/x", map[string]any{"bad": make(chan int)})))
}

func TestRunToolRequest_UnmarshalError(t *testing.T) {
	_, err := runToolRequest(context.Background(), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("{not json"))
	}), http.MethodGet, "/x", nil)
	mustErr(t, err)
}

func TestGenerateFieldValue_AllStrategies(t *testing.T) {
	if generateFieldValue(schema.AutoUUID) == "" || generateFieldValue(schema.AutoTimestamp) == nil || generateFieldValue(schema.AutoIncrement) != 0 || generateFieldValue(schema.AutoNone) != nil {
		t.Error("generateFieldValue strategy mismatch")
	}
}

func TestEntityFields(t *testing.T) {
	ch, _ := covNotesHandler(t)
	if got := ch.entityFields(); len(got) != 3 || got[0] != "id" {
		t.Errorf("entityFields = %v", got)
	}
}

func TestFieldSnapshot_NilEntity(t *testing.T) {
	if len((&CrudHandler{PrimaryKey: []string{"id"}, JSONCase: CaseCamel}).snapshot().visible) != 0 {
		t.Error("nil entity should yield empty visible set")
	}
}

func TestCamelCase_CreateAndList(t *testing.T) {
	ch, _ := covCamelHandler(t)
	r1 := doHTTP(t, ch.Create(), "POST", "/people", `{"fullName":"Jane Doe","age":30}`, asUser("u1"))
	r2 := doHTTP(t, ch.List(), "GET", "/people?fields=fullName", nil, asUser("u1"))
	if r1.Code != http.StatusCreated || r2.Code != http.StatusOK || !strings.Contains(r1.Body.String(), `"fullName"`) || !strings.Contains(r2.Body.String(), `"fullName"`) {
		t.Errorf("camelCase mismatch: create=%d/%s list=%d/%s", r1.Code, r1.Body.String(), r2.Code, r2.Body.String())
	}
}

func TestConvertMapKeys_Camel(t *testing.T) {
	ch, _ := covCamelHandler(t)
	if ch.convertMapKeys(map[string]any{"full_name": "x"})["fullName"] != "x" || ch.unconvertMapKeys(map[string]any{"fullName": "x"})["full_name"] != "x" {
		t.Error("camel map key conversion failed")
	}
}

func TestConvertMapKeys_SnakeNoop(t *testing.T) {
	ch, _ := covNotesHandler(t)
	in := map[string]any{"full_name": "x"}
	if ch.convertMapKeys(in)["full_name"] != "x" || ch.unconvertMapKeys(in)["full_name"] != "x" {
		t.Error("snake noop mismatch")
	}
}

func TestUniqueViolation_Returns409(t *testing.T) {
	ch, _ := newTestHandler(t, covEC("uq", []schema.Field{{Name: "email", Type: schema.String, Unique: true}}), `CREATE TABLE uq (id TEXT PRIMARY KEY, email TEXT UNIQUE)`)
	wantStatus(t, doHTTP(t, ch.Create(), "POST", "/uq", `{"email":"a@b.com"}`, asUser("u1")), http.StatusCreated)
	if rec := doHTTP(t, ch.Create(), "POST", "/uq", `{"email":"a@b.com"}`, asUser("u1")); rec.Code != http.StatusConflict || strings.Contains(rec.Body.String(), "uq.") || strings.Contains(rec.Body.String(), "UNIQUE") {
		t.Errorf("409 mismatch: %d %s", rec.Code, rec.Body.String())
	}
}

func TestIsUniqueViolation(t *testing.T) {
	for _, msg := range []string{"UNIQUE constraint failed: x.y", "pq: duplicate key value violates unique constraint", "Error 1062: Duplicate entry"} {
		if !isUniqueViolation(&covStrErr{msg}) {
			t.Errorf("missed %q", msg)
		}
	}
	if isUniqueViolation(nil) || isUniqueViolation(&covStrErr{"some other error"}) {
		t.Error("false positive")
	}
}

func TestUpdate_NoFieldsToUpdate(t *testing.T) {
	ch, _ := covNotesHandler(t)
	created, _ := ch.CreateOne(context.Background(), map[string]any{"title": "x"})
	id := created["id"].(string)
	if rec := doHTTP(t, ch.Update(), "PUT", "/notes/"+id, `{"id":"`+id+`"}`, asUser("u1"), withPathID(id)); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "no fields to update") {
		t.Errorf("got %d %s", rec.Code, rec.Body.String())
	}
}

func TestCreate_ValidationError(t *testing.T) {
	ch, _ := covNotesHandler(t)
	if rec := doHTTP(t, ch.Create(), "POST", "/notes", `{"body":"no title"}`, asUser("u1")); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "validation failed") {
		t.Errorf("got %d %s", rec.Code, rec.Body.String())
	}
}

func TestCreate_MissingContentType(t *testing.T) {
	ch, _ := covNotesHandler(t)
	req, rec := buildTestRequest(t, "POST", "/notes", `{"title":"x"}`, asUser("u1")), httptest.NewRecorder()
	req.Header.Del("Content-Type")
	ch.Create()(rec, req)
	wantStatus(t, rec, http.StatusUnsupportedMediaType)
}

func TestUpdate_MissingID(t *testing.T) {
	ch, _ := covNotesHandler(t)
	wantStatus(t, doHTTP(t, ch.Update(), "PUT", "/notes/", `{"title":"x"}`, asUser("u1")), http.StatusBadRequest)
}

func TestGet_MissingID(t *testing.T) {
	ch, _ := covNotesHandler(t)
	wantStatus(t, doHTTP(t, ch.Get(), "GET", "/notes/", nil, asUser("u1")), http.StatusBadRequest)
}

func TestDelete_MissingID(t *testing.T) {
	ch, _ := covNotesHandler(t)
	wantStatus(t, doHTTP(t, ch.Delete(), "DELETE", "/notes/", nil, asUser("u1")), http.StatusBadRequest)
}

func TestDelete_NotFound(t *testing.T) {
	ch, _ := covNotesHandler(t)
	wantStatus(t, doHTTP(t, ch.Delete(), "DELETE", "/notes/nope", nil, asUser("u1"), withPathID("nope")), http.StatusNotFound)
}

func TestUpdate_NotFound(t *testing.T) {
	ch, _ := covNotesHandler(t)
	wantStatus(t, doHTTP(t, ch.Update(), "PUT", "/notes/nope", `{"title":"x"}`, asUser("u1"), withPathID("nope")), http.StatusNotFound)
}

func TestInTx_AmbientTransaction(t *testing.T) {
	ch, dbc := covNotesHandler(t)
	tx, err := dbc.Begin()
	mustNoErr(t, err)
	defer tx.Rollback()
	ran, sawTx := false, false
	err = ch.inTx(db.WithTx(context.Background(), tx), func(c context.Context, _ *CrudHandler) error { ran = true; _, sawTx = db.TxFromContext(c); return nil })
	if _, e2 := tx.Exec(`SELECT 1`); err != nil || !ran || !sawTx || e2 != nil {
		t.Fatalf("inTx err=%v ran=%v sawTx=%v exec=%v", err, ran, sawTx, e2)
	}
}

func TestInTx_NonBeginnerExecutor(t *testing.T) {
	ch, _ := covNotesHandler(t)
	ch.DB = covNoTxExecutor{ch.DB}
	ran := false
	if err := ch.inTx(context.Background(), func(context.Context, *CrudHandler) error { ran = true; return nil }); err != nil || !ran {
		t.Fatalf("err=%v ran=%v", err, ran)
	}
}

func TestRequireTenantContext(t *testing.T) {
	ch, _ := covTenantHandler(t, "mt", "body")
	mustErr(t, ch.requireTenantContext(context.Background()))
	ch2, _ := covNotesHandler(t)
	mustNoErr(t, ch2.requireTenantContext(context.Background()))
}

func TestScanRowsOne_Error(t *testing.T) {
	ch, dbc := covNotesHandler(t)
	_, _ = ch.CreateOne(context.Background(), map[string]any{"title": "x"})
	rows, err := dbc.Query(`SELECT id, title FROM notes`)
	if mustNoErr(t, err); !rows.Next() {
		t.Fatal("no rows")
	}
	defer rows.Close()
	mustErr(t, covErr(scanRowsOne(rows, []string{"id"}, func(s string) string { return s })))
}

func TestPoolRoundTrip(t *testing.T) {
	s, p := borrowRowSlice(), borrowPtrSlice(4)
	*s = append(*s, map[string]any{"a": 1})
	if returnRowSlice(s); len(*p) != 4 {
		t.Errorf("len = %d", len(*p))
	}
	returnPtrSlice(p)
	returnPtrSlice(borrowPtrSlice(2))
}

func TestEntityLLMMD_CoversAllBranches(t *testing.T) {
	md := EntityLLMMD(covRelEntity())
	for _, want := range []string{"# posts", "## Fields", "**required**", "auto", "unique", "default:", `values: draft\|published`, "## Includes", "scoped eager-load", "## Endpoints", "Custom Endpoints", "Publish a post", "/posts/{id}/archive"} {
		if !strings.Contains(md, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(md, "secret") {
		t.Error("leaked Hidden field")
	}
}

func TestEntityLLMMD_MultiTenantNote(t *testing.T) {
	if !strings.Contains(EntityLLMMD(entity.Define("acct", scopedEntity("acct", "", true, false, strField("name")))), "Multi-tenancy") {
		t.Error("missing multi-tenancy note")
	}
}

func TestRegistryLLMMD_ListsEntities(t *testing.T) {
	md := RegistryLLMMD(stubRegistry{byName: map[string]*entity.Entity{"posts": covRelEntity(), "acct": entity.Define("acct", scopedEntity("acct", "", true, true, strField("n")))}}, "MyApp", nil, "")
	for _, want := range []string{"MyApp: API Reference", "posts", "acct", "soft-delete", "multi-tenant", "Quick Reference"} {
		if !strings.Contains(md, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestRegistryLLMMD_EmptyAndDefaultTitle(t *testing.T) {
	if md := RegistryLLMMD(stubRegistry{byName: map[string]*entity.Entity{}}, "", nil, ""); !strings.HasPrefix(md, "# API: API Reference\n") || !strings.Contains(md, "No entities registered.") {
		t.Errorf("empty registry md = %s", md)
	}
}

func TestSanitizeDefault_Variants(t *testing.T) {
	if !strings.HasSuffix(sanitizeDefault(strings.Repeat("x", 60)), "…") || sanitizeDefault(42) != "42" || sanitizeDefault(true) != "true" || !strings.Contains(sanitizeDefault([]int{1}), "[]int") {
		t.Error("sanitizeDefault variants mismatch")
	}
}

func TestRelationTypeLabel_AllTypes(t *testing.T) {
	for rt, want := range map[entity.RelationType]string{entity.RelHasOne: "has-one", entity.RelHasMany: "has-many", entity.RelManyToOne: "belongs-to", entity.RelManyToMany: "many-to-many", entity.RelationType(99): "unknown"} {
		if got := relationTypeLabel(rt); got != want {
			t.Errorf("relationTypeLabel(%v) = %q, want %q", rt, got, want)
		}
	}
}

func TestMcpFieldSchema_AllTypes(t *testing.T) {
	for f, want := range map[schema.FieldType]string{schema.Int: "integer", schema.Float: "number", schema.Decimal: "string", schema.Bool: "boolean", schema.String: "string"} {
		if got := mcpFieldSchema(schema.Field{Type: f}); got["type"] != want {
			t.Errorf("%v = %v, want %v", f, got["type"], want)
		}
	}
	if mcpFieldSchema(schema.Field{Type: schema.Enum, Values: []string{"a"}})["type"] != "string" || len(mcpFieldSchema(schema.Field{Type: schema.JSON})) != 0 {
		t.Error("enum/json mcpFieldSchema mismatch")
	}
}

func TestMcpSchemas_Shapes(t *testing.T) {
	ent := covRelEntity()
	props, us := listToolSchema(ent, nil)["properties"].(map[string]any), updateToolSchema(ent, nil, []string{"id"})
	req, _ := us["required"].([]string)
	if idToolSchema(ent, nil, []string{"id"})["type"] != "object" || props["secret"] != nil || props["title"] == nil || us["properties"].(map[string]any)["id"] == nil || len(req) != 1 || req[0] != "id" {
		t.Errorf("mcp schema shapes mismatch")
	}
}

func TestOpToSQL_AllOps(t *testing.T) {
	for op, want := range map[filter.FilterOp]string{filter.OpEq: "=", filter.OpGt: ">", filter.OpGte: ">=", filter.OpLt: "<", filter.OpLte: "<=", filter.OpLike: "LIKE", filter.OpIn: "=", filter.FilterOp("bogus"): "="} {
		if got := opToSQL(op); got != want {
			t.Errorf("opToSQL(%v) = %q, want %q", op, got, want)
		}
	}
}

func TestBuildExistsSubquery_AllRelTypes(t *testing.T) {
	mk := func(rt entity.RelationType, fld string) nestedFilter {
		return nestedFilter{Relation: entity.Relation{Type: rt, Name: "r", Entity: "users", ForeignKey: []string{"author_id"}, Through: "post_tags", LocalKey: "post_id", ForeignKeyTarget: "tag_id"}, Field: fld, Op: filter.OpEq, Value: "x"}
	}
	for _, rt := range []entity.RelationType{entity.RelManyToOne, entity.RelHasOne, entity.RelHasMany, entity.RelManyToMany} {
		if s, args := buildExistsSubquery("posts", []string{"id"}, mk(rt, "name")); !strings.HasPrefix(s, "EXISTS") || len(args) != 1 {
			t.Errorf("rel %v = %q %v", rt, s, args)
		}
	}
	if s, _ := buildExistsSubquery("posts", []string{"id"}, mk(entity.RelManyToOne, "name OR 1=1")); s != "1 = 0" {
		t.Errorf("unsafe field = %q", s)
	}
}

func covNestedUsersReg() stubRegistry {
	return stubRegistry{byName: map[string]*entity.Entity{"users": entity.Define("users", covEC("users", []schema.Field{strField("name"), {Name: "password_hash", Type: schema.String, Hidden: true}}))}}
}

func TestParseNestedFilters_Paths(t *testing.T) {
	ent, reg := covRelEntity(), covNestedUsersReg()
	for _, q := range []string{"/?author.team.name=x", "/?nope.name=x", "/?author.name%20OR%201=1=x", "/?author.unknownfield=x"} {
		mustErr(t, covErr(parseNestedFiltersValues(queryValues(t, httptest.NewRequest("GET", q, nil)), ent, reg)))
	}
	g1, e1 := parseNestedFiltersValues(queryValues(t, httptest.NewRequest("GET", "/?author.name_in=a,b,c", nil)), ent, reg)
	g2, e2 := parseNestedFiltersValues(queryValues(t, httptest.NewRequest("GET", "/?author.name_like=al%25", nil)), ent, reg)
	if e1 != nil || len(g1) != 1 || g1[0].Op != filter.OpIn || len(g1[0].Values) != 3 || e2 != nil || len(g2) != 1 || g2[0].Op != filter.OpLike {
		t.Fatalf("_in/%s _like/%s: %+v(%v) %+v(%v)", "a,b,c", "al%", g1, e1, g2, e2)
	}
}

func TestParseNestedFilters_HiddenTargetFieldRejected(t *testing.T) {
	ent, reg := covRelEntity(), covNestedUsersReg()
	_, hiddenErr := parseNestedFiltersValues(queryValues(t, httptest.NewRequest("GET", "/?author.password_hash_like=%242a%2410%24", nil)), ent, reg)
	_, absentErr := parseNestedFiltersValues(queryValues(t, httptest.NewRequest("GET", "/?author.nonexistent_like=x", nil)), ent, reg)
	mustErr(t, hiddenErr)
	if mustErr(t, absentErr); strings.ReplaceAll(hiddenErr.Error(), "password_hash", "F") != strings.ReplaceAll(absentErr.Error(), "nonexistent", "F") {
		t.Errorf("oracle: hidden=%v absent=%v", hiddenErr, absentErr)
	}
}

func TestResolveNestedFilters_HiddenTargetFieldRejected(t *testing.T) {
	ent, reg := covRelEntity(), covNestedUsersReg()
	_, e1 := resolveNestedFilters(ent, reg, []NestedFilter{{Relation: "author", Field: "password_hash", Op: filter.OpLike, Value: "x"}})
	_, e2 := resolveNestedFilters(ent, reg, []NestedFilter{{Relation: "author", Field: "name", Op: filter.OpEq, Value: "alice"}})
	mustErr(t, e1)
	mustNoErr(t, e2)
}

func TestAuditCtx_RoundTrip(t *testing.T) {
	r, bg := httptest.NewRequest("GET", "/", nil), context.Background()
	if AuditRequestFromContext(bg) != nil || AuditPreImageFromContext(bg) != nil || AuditRequestFromContext(WithAuditRequest(bg, r)) != r || WithAuditRequest(bg, nil) == nil || AuditPreImageFromContext(WithAuditPreImage(bg, map[string]any{"a": 1}))["a"] != 1 || WithAuditPreImage(bg, nil) == nil {
		t.Error("AuditCtx round-trip failed")
	}
}

func TestBeforeHookError_Unwrap(t *testing.T) {
	bhe := &beforeHookError{err: errNotFound}
	if bhe.Unwrap() != errNotFound || bhe.Error() != errNotFound.Error() {
		t.Error("beforeHookError mismatch")
	}
}

func TestJoinNonEmpty(t *testing.T) {
	if joinNonEmpty([]string{"a", "", "b", ""}, ",") != "a,b" || joinNonEmpty(nil, ",") != "" {
		t.Error("joinNonEmpty mismatch")
	}
}

func TestIsNotFound(t *testing.T) {
	if !IsNotFound(errNotFound) || IsNotFound(nil) {
		t.Error("IsNotFound mismatch")
	}
}

// cov_faultdriver wraps the pure-Go sqlite3 driver with a SQL-substring-targeted fault
// injector so tests can deterministically exercise the DB-error-propagation
// branches (Query / rows.Err / Exec / Commit failures) that a healthy
// in-memory database never triggers. Faults are matched on the query text so a
// single handler call's *other* queries run normally, only the targeted
// statement fails.

var errCovInjected = errors.New("cov: injected db fault")

type covFaults struct {
	mu         sync.Mutex
	queryErrOn string // QueryContext returns an error when the SQL contains this
	nextErrOn  string // the matched query's rows.Next returns an error (→ rows.Err)
	execErrOn  string // ExecContext returns an error when the SQL contains this
	commitErr  bool   // tx.Commit returns an error
}

func (f *covFaults) snapshot() covFaults {
	f.mu.Lock()
	defer f.mu.Unlock()
	return covFaults{queryErrOn: f.queryErrOn, nextErrOn: f.nextErrOn, execErrOn: f.execErrOn, commitErr: f.commitErr}
}

func (f *covFaults) set(fn func(*covFaults)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *covFaults) reset() {
	f.set(func(c *covFaults) {
		c.queryErrOn, c.nextErrOn, c.execErrOn, c.commitErr = "", "", "", false
	})
}

var covFault = &covFaults{}

type covDriver struct{ inner driver.Driver }

func (d covDriver) Open(dsn string) (driver.Conn, error) {
	c, err := d.inner.Open(dsn)
	if err != nil {
		return nil, err
	}
	return &covConn{inner: c}, nil
}

type covConn struct{ inner driver.Conn }

func (c *covConn) Prepare(q string) (driver.Stmt, error) { return c.inner.Prepare(q) }
func (c *covConn) Close() error                          { return c.inner.Close() }

func (c *covConn) Begin() (driver.Tx, error) {
	tx, err := c.inner.Begin()
	if err != nil {
		return nil, err
	}
	return &covTx{inner: tx}, nil
}

func (c *covConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	bt, ok := c.inner.(driver.ConnBeginTx)
	if !ok {
		return c.Begin()
	}
	tx, err := bt.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &covTx{inner: tx}, nil
}

func (c *covConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	st := covFault.snapshot()
	if st.queryErrOn != "" && strings.Contains(query, st.queryErrOn) {
		return nil, errCovInjected
	}
	qc, ok := c.inner.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	rows, err := qc.QueryContext(ctx, query, args)
	if err != nil {
		return nil, err
	}
	failNext := st.nextErrOn != "" && strings.Contains(query, st.nextErrOn)
	return &covRows{inner: rows, failNext: failNext}, nil
}

func (c *covConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	st := covFault.snapshot()
	if st.execErrOn != "" && strings.Contains(query, st.execErrOn) {
		return nil, errCovInjected
	}
	ec, ok := c.inner.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	return ec.ExecContext(ctx, query, args)
}

type covTx struct{ inner driver.Tx }

func (t *covTx) Commit() error {
	if covFault.snapshot().commitErr {
		return errCovInjected
	}
	return t.inner.Commit()
}
func (t *covTx) Rollback() error { return t.inner.Rollback() }

type covRows struct {
	inner    driver.Rows
	failNext bool
}

func (r *covRows) Columns() []string { return r.inner.Columns() }
func (r *covRows) Close() error      { return r.inner.Close() }
func (r *covRows) Next(dest []driver.Value) error {
	if r.failNext {
		return errCovInjected
	}
	return r.inner.Next(dest)
}

func init() {
	sql.Register("covfault_sqlite", covDriver{inner: &sqlite3.SQLiteDriver{}})
}

// covSetupFaultDB opens a fault-injectable in-memory DB and runs DDL.
func covSetupFaultDB(t *testing.T, ddl ...string) *sql.DB {
	t.Helper()
	db, err := sql.Open("covfault_sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open covfault: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close(); covFault.reset() })
	for _, stmt := range ddl {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("ddl %q: %v", stmt, err)
		}
	}
	return db
}

// Sanity: the driver proxies normally when no fault is set.
func TestCovFaultDriverPassthrough(t *testing.T) {
	covFault.reset()
	db := covSetupFaultDB(t, `CREATE TABLE t (id TEXT PRIMARY KEY, n TEXT)`)
	if _, err := db.Exec(`INSERT INTO t (id, n) VALUES ('1','a')`); err != nil {
		t.Fatalf("insert: %v", err)
	}
	var n string
	if err := db.QueryRow(`SELECT n FROM t WHERE id='1'`).Scan(&n); err != nil || n != "a" {
		t.Fatalf("read: %v n=%q", err, n)
	}
	// Targeted query fault.
	covFault.set(func(c *covFaults) { c.queryErrOn = "SELECT n FROM t" })
	if err := db.QueryRow(`SELECT n FROM t WHERE id='1'`).Scan(&n); !errors.Is(err, errCovInjected) {
		t.Fatalf("expected injected query error, got %v", err)
	}
	covFault.reset()
	// Commit fault.
	covFault.set(func(c *covFaults) { c.commitErr = true })
	tx, _ := db.Begin()
	if err := tx.Commit(); !errors.Is(err, errCovInjected) {
		t.Fatalf("expected injected commit error, got %v", err)
	}
}

func TestUnmarshalEntityFastPathTypes(t *testing.T) {
	type richRow struct {
		I64   int64    `json:"i64"`
		U64   uint64   `json:"u64"`
		F64   float64  `json:"f64"`
		Tags  []string `json:"tags"`
		Label *string  `json:"label"`
	}
	initLabel := "stale"
	dst := richRow{Label: &initLabel}
	// Fast path (float64, case-insensitive ASCII key, []any string slice, nil pointer reset).
	fastRow := map[string]any{"I64": int32(42), "u64": uint(7), "f64": float64(2.5), "tags": []any{"a", "b"}, "label": nil}
	if err := UnmarshalEntity(fastRow, &dst); err != nil {
		t.Fatalf("fast UnmarshalEntity: %v", err)
	}
	if dst.I64 != 42 || dst.U64 != 7 || dst.F64 != 2.5 || len(dst.Tags) != 2 || dst.Label != nil {
		t.Fatalf("unexpected fast-decoded struct: %+v", dst)
	}
	// float32(0.1) falls back to encoding/json so float64 receives exact 0.1.
	var f32Dst richRow
	if err := UnmarshalEntity(map[string]any{"f64": float32(0.1), "tags": []string{"ok"}}, &f32Dst); err != nil || f32Dst.F64 != 0.1 {
		t.Fatalf("float32 parity: err=%v dst=%+v", err, f32Dst)
	}
	// Parity checks: colliding userId/user_id, invalid UTF-8 replacement, and duplicate snake+camel map keys.
	type collide struct {
		Camel string `json:"userId"`
		Snake string `json:"user_id"`
		Bad   string `json:"bad"`
	}
	var c collide
	if err := UnmarshalEntity(map[string]any{"user_id": "u1", "bad": "a\xffb"}, &c); err != nil {
		t.Fatalf("collide UnmarshalEntity: %v", err)
	}
	if c.Camel != "u1" || c.Snake != "" || c.Bad != "a\uFFFDb" {
		t.Fatalf("parity mismatch: got %+v, want Camel=u1 Snake=\"\" Bad=a\\uFFFDb", c)
	}
	var dupDst struct {
		UserID string `json:"userId"`
	}
	if err := UnmarshalEntity(map[string]any{"user_id": "a", "userId": "b"}, &dupDst); err != nil {
		t.Fatalf("dup-key UnmarshalEntity: %v", err)
	}
	for _, n := range []any{int(1), int8(2), int16(3), uint64(4), uint(5), float64(6), "bad", float64(1.5), float64(-1), uint64(1 << 63), json.Number("12"), json.Number("-3")} {
		_, _ = toExactInt64(n)
		_, _ = toExactUint64(n)
		_, _ = toFloat64(n)
	}
	_ = assignStringSlice(reflect.ValueOf(&dst.Tags).Elem(), 123)
}

var _ = context.Background
