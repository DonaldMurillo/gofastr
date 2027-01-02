package crud

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/pagination"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/teststorage"
)

type covNote struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Body  string `json:"body,omitempty"`
}

func covItems(t *testing.T, cfg func(*entity.EntityConfig), n int) (*CrudHandler, *sql.DB) {
	t.Helper()
	db := openTestDB(t, `CREATE TABLE items (id TEXT PRIMARY KEY, seq INTEGER, name TEXT)`)
	base := entity.EntityConfig{
		Name: "items", Table: "items", Fields: []schema.Field{intField("seq", true), strField("name")},
	}.WithTimestamps(false)
	if cfg != nil {
		cfg(&base)
	}
	ent := entity.Define("items", base)
	ent.SetDB(db)
	rows := make([]map[string]any, n)
	for i := range n {
		rows[i] = map[string]any{"id": string(rune('a' + i)), "seq": i, "name": "n"}
	}
	seedRows(t, db, "items", rows)
	return NewCrudHandler(ent, db).WithJSONCase(CaseSnake), db
}

func covItemsPaged(t *testing.T, pg entity.PaginationConfig, n int) *CrudHandler {
	t.Helper()
	ch, _ := covItems(t, func(c *entity.EntityConfig) { c.Pagination = &pg }, n)
	return ch
}

func covFaultNotes(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	db := covSetupFaultDB(t, `CREATE TABLE notes (id TEXT PRIMARY KEY, title TEXT)`)
	seedRows(t, db, "notes", []map[string]any{{"id": "n1", "title": "a"}, {"id": "n2", "title": "b"}})
	ent := entity.Define("notes", entity.EntityConfig{Name: "notes", Table: "notes", Fields: []schema.Field{strField("title")}}.WithTimestamps(false))
	ent.SetDB(db)
	return NewCrudHandler(ent, db).WithJSONCase(CaseSnake), db
}

func covFaultSoftNotes(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	db := covSetupFaultDB(t, `CREATE TABLE snotes (id TEXT PRIMARY KEY, title TEXT, deleted_at TEXT)`)
	seedRows(t, db, "snotes", []map[string]any{{"id": "n1", "title": "a"}})
	ent := entity.Define("snotes", scopedEntity("snotes", "", false, true, strField("title")))
	ent.SetDB(db)
	return NewCrudHandler(ent, db).WithJSONCase(CaseSnake), db
}

func covNotesHandler(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	return newTestHandler(t, entity.EntityConfig{
		Name: "notes", Table: "notes", Fields: []schema.Field{strField("title", true), strField("body")},
	}.WithTimestamps(false), `CREATE TABLE notes (id TEXT PRIMARY KEY, title TEXT, body TEXT)`)
}

func covSimpleEntity(t *testing.T) (*entity.Entity, *sql.DB, *router.Router) {
	t.Helper()
	db := openTestDB(t, `CREATE TABLE widgets (id TEXT PRIMARY KEY, name TEXT)`)
	ent := entity.Define("widgets", entity.EntityConfig{Name: "widgets", Table: "widgets", Fields: []schema.Field{strField("name")}}.WithTimestamps(false))
	ent.SetDB(db)
	return ent, db, router.New()
}

func covUploadHandler(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	ch, db := newTestHandler(t, entity.EntityConfig{
		Name: "media", Table: "media", Fields: []schema.Field{strField("caption"), {Name: "photo", Type: schema.Image}, intField("count")},
	}.WithTimestamps(false), `CREATE TABLE media (id TEXT PRIMARY KEY, caption TEXT, photo TEXT, count INTEGER)`)
	ch.Storage = teststorage.New(t, t.TempDir())
	return ch, db
}

func pngBytes() []byte {
	return append([]byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}, bytes.Repeat([]byte{0}, 32)...)
}

func covOwnerNotesHandler(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	installOwnerExtractor(t)
	return newTestHandler(t, scopedEntity("onotes", "user_id", false, true, strField("title")),
		`CREATE TABLE onotes (id TEXT PRIMARY KEY, user_id TEXT, title TEXT, deleted_at TEXT)`)
}

func covRelWorld(t *testing.T) (*CrudHandler, *sql.DB, stubRegistry) {
	t.Helper()
	return covRelWorldOver(t, setupDB)
}

func covRelWorldOver(t *testing.T, open func(*testing.T, ...string) *sql.DB) (*CrudHandler, *sql.DB, stubRegistry) {
	t.Helper()
	db := open(t, `CREATE TABLE users (id TEXT PRIMARY KEY, name TEXT, password_hash TEXT)`, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT, author_id TEXT)`, `CREATE TABLE comments (id TEXT PRIMARY KEY, post_id TEXT, body TEXT)`, `CREATE TABLE tags (id TEXT PRIMARY KEY, label TEXT)`, `CREATE TABLE post_tags (post_id TEXT, tag_id TEXT)`, `CREATE TABLE profiles (id TEXT PRIMARY KEY, post_id TEXT, bio TEXT)`)
	seedRows(t, db, "users", []map[string]any{{"id": "u1", "name": "alice", "password_hash": "SECRET"}})
	seedRows(t, db, "posts", []map[string]any{{"id": "p1", "title": "first", "author_id": "u1"}, {"id": "p2", "title": "second", "author_id": "u1"}})
	seedRows(t, db, "comments", []map[string]any{{"id": "c1", "post_id": "p1", "body": "nice"}, {"id": "c2", "post_id": "p1", "body": "ok"}})
	seedRows(t, db, "tags", []map[string]any{{"id": "t1", "label": "go"}, {"id": "t2", "label": "db"}})
	seedRows(t, db, "post_tags", []map[string]any{{"post_id": "p1", "tag_id": "t1"}, {"post_id": "p1", "tag_id": "t2"}})
	seedRows(t, db, "profiles", []map[string]any{{"id": "pr1", "post_id": "p1", "bio": "the bio"}})
	def := func(name string, fields []schema.Field, rels ...entity.Relation) *entity.Entity {
		return entity.Define(name, entity.EntityConfig{Name: name, Table: name, Fields: fields, Relations: rels}.WithTimestamps(false))
	}
	posts := def("posts", []schema.Field{strField("title"), strField("author_id")},
		entity.BelongsTo("author", "users", "author_id"), entity.HasMany("comments", "comments", "post_id"),
		entity.HasOne("profile", "profiles", "post_id"), entity.ManyToMany("tags", "tags", "post_tags", "post_id", "tag_id"))
	posts.SetDB(db)
	reg := stubRegistry{byName: map[string]*entity.Entity{
		"users":    def("users", []schema.Field{strField("name"), {Name: "password_hash", Type: schema.String, Hidden: true}}),
		"comments": def("comments", []schema.Field{strField("post_id"), strField("body")}),
		"tags":     def("tags", []schema.Field{strField("label")}),
		"profiles": def("profiles", []schema.Field{strField("post_id"), strField("bio")}),
		"posts":    posts,
	}}
	ch := NewCrudHandler(posts, db).WithJSONCase(CaseSnake)
	ch.Registry = reg
	return ch, db, reg
}

func covFaultRelWorld(t *testing.T) (*CrudHandler, *sql.DB, stubRegistry) {
	t.Helper()
	return covRelWorldOver(t, covSetupFaultDB)
}

func guardTarget(table string) *entity.Entity {
	return entity.Define(table, entity.EntityConfig{Table: table, Fields: []schema.Field{strField("id")}})
}

func newResult(ids ...string) map[string]map[string]any {
	r := map[string]map[string]any{}
	for _, id := range ids {
		r[id] = map[string]any{}
	}
	return r
}

func scopedIncludeCount(t *testing.T, include, relKey string) int {
	t.Helper()
	ch, _, _ := covRelWorld(t)
	rec := doHTTP(t, ch.List(), http.MethodGet, "/posts?include="+include, nil, asUser("u1"))
	wantStatus(t, rec, http.StatusOK)
	for _, row := range decodeListResponse(t, rec.Body.String()).Data {
		if row["id"] == "p1" {
			rel, _ := row[relKey].([]any)
			return len(rel)
		}
	}
	return 0
}

type covSSEFailWriter struct {
	hdr              http.Header
	calls, failAfter int
}

func (w *covSSEFailWriter) Header() http.Header {
	if w.hdr == nil {
		w.hdr = http.Header{}
	}
	return w.hdr
}
func (w *covSSEFailWriter) WriteHeader(int) {}
func (w *covSSEFailWriter) Flush()          {}
func (w *covSSEFailWriter) Write(b []byte) (int, error) {
	if w.calls++; w.calls > w.failAfter {
		return 0, errors.New("client disconnected")
	}
	return len(b), nil
}

func TestCursorFields_Defaults(t *testing.T) {
	ch, _ := covItems(t, nil, 0)
	if got := ch.cursorFields(); len(got) != 1 || got[0] != "id" {
		t.Errorf("default cursorFields = %v", got)
	}
}

func TestCursorFields_SingleAndComposite(t *testing.T) {
	for _, pg := range []entity.PaginationConfig{{CursorField: "seq"}, {CursorFields: []string{"seq"}}, {CursorFields: []string{"seq", "id"}}} {
		if got := covItemsPaged(t, pg, 0).cursorFields(); len(got) != 2 || got[0] != "seq" || got[1] != "id" {
			t.Errorf("cursorFields(%+v) = %v", pg, got)
		}
	}
}

func TestCursorList_FirstPageAndNext(t *testing.T) {
	ch := covItemsPaged(t, entity.PaginationConfig{CursorField: "seq"}, 5)
	rec := doHTTP(t, ch.List(), "GET", "/items?cursor=&limit=2", nil, asUser("u1"))
	wantStatus(t, rec, http.StatusOK)
	if page := decodeJSON[pagination.CursorPage](t, rec); len(page.Data) != 2 || !page.HasMore || page.Cursor == "" {
		t.Fatalf("first page = %+v", page)
	} else {
		wantStatus(t, doHTTP(t, ch.List(), "GET", "/items?cursor="+page.Cursor+"&limit=2", nil, asUser("u1")), http.StatusOK)
	}
}

func TestCursorList_Composite(t *testing.T) {
	ch := covItemsPaged(t, entity.PaginationConfig{CursorFields: []string{"seq", "id"}}, 5)
	rec := doHTTP(t, ch.List(), "GET", "/items?cursor=&limit=2", nil, asUser("u1"))
	wantStatus(t, rec, http.StatusOK)
	if page := decodeJSON[pagination.CursorPage](t, rec); page.Cursor == "" {
		t.Fatal("composite cursor empty")
	} else {
		wantStatus(t, doHTTP(t, ch.List(), "GET", "/items?cursor="+page.Cursor+"&limit=2", nil, asUser("u1")), http.StatusOK)
	}
}

func TestCursorList_InvalidCursor(t *testing.T) {
	ch := covItemsPaged(t, entity.PaginationConfig{CursorField: "seq"}, 3)
	wantStatus(t, doHTTP(t, ch.List(), "GET", "/items?cursor=not-a-valid-cursor", nil, asUser("u1")), http.StatusBadRequest)
}

func TestCursorList_BackwardDirection(t *testing.T) {
	ch := covItemsPaged(t, entity.PaginationConfig{CursorField: "seq"}, 5)
	page := decodeJSON[pagination.CursorPage](t, doHTTP(t, ch.List(), "GET", "/items?cursor=&limit=2", nil, asUser("u1")))
	wantStatus(t, doHTTP(t, ch.List(), "GET", "/items?cursor="+page.Cursor+"&direction=backward&limit=2", nil, asUser("u1")), http.StatusOK)
}

func TestStreamingList_Explicit(t *testing.T) {
	ch := covItemsPaged(t, entity.PaginationConfig{MaxListLimit: 500}, 4)
	rec := doHTTP(t, ch.List(), "GET", "/items?stream=true&limit=10", nil, asUser("u1"))
	wantStatus(t, rec, http.StatusOK)
	if env := decodeListResponse(t, rec.Body.String()); env.Total != 4 || len(env.Data) != 4 {
		t.Errorf("stream env = %+v", env)
	}
}

func TestStreamingList_Empty(t *testing.T) {
	ch, _ := covItems(t, nil, 0)
	rec := doHTTP(t, ch.List(), "GET", "/items?stream=true", nil, asUser("u1"))
	wantStatus(t, rec, http.StatusOK)
	if env := decodeListResponse(t, rec.Body.String()); env.Total != 0 {
		t.Errorf("empty stream total = %d", env.Total)
	}
}

func TestDecodeCursorAny_ShapeMismatch(t *testing.T) {
	_, err := decodeCursorAny("garbage", []string{"id"})
	mustErr(t, err)
}

func TestCursorPageRefusesNullKeyset(t *testing.T) {
	same := func(s string) string { return s }
	rows := []map[string]any{{"id": "a", "seq": 1}, {"id": "b", "seq": nil}, {"id": "c", "seq": 3}}
	for _, fields := range [][]string{{"seq"}, {"seq", "id"}} {
		if _, err := buildCursorPage(rows, fields, fields[len(fields)-1:], same, nil, nil, 2); err == nil {
			t.Errorf("fields %v minted cursor on NULL", fields)
		}
	}
	if page, err := buildCursorPage(rows[:1:1], []string{"seq"}, []string{"seq"}, same, nil, nil, 2); err != nil || page.HasMore {
		t.Fatalf("short last page = %+v, %v", page, err)
	}
}

func TestCursorPastFieldCapCarriesKey(t *testing.T) {
	same, fields, row := func(s string) string { return s }, make([]string, 65), map[string]any{"id": "r1"}
	for i := range 64 {
		fields[i] = fmt.Sprintf("f%02d", i)
		row[fields[i]] = 1
	}
	fields[64] = "id"
	page, err := buildCursorPage([]map[string]any{row, row}, fields, []string{"id"}, same, nil, nil, 1)
	mustNoErr(t, err)
	if name, val, err := pagination.DecodeCursor(page.Cursor); err != nil || name != "id" || val != "r1" {
		t.Fatalf("cursor = %q=%q (%v), want id=r1", name, val, err)
	}
}

func covMissingTargetWorld(t *testing.T) (*CrudHandler, stubRegistry) {
	t.Helper()
	db := openTestDB(t, `CREATE TABLE eposts (id TEXT PRIMARY KEY, title TEXT, author_id TEXT)`)
	seedRows(t, db, "eposts", []map[string]any{{"id": "p1", "title": "t", "author_id": "u1"}})
	posts := entity.Define("eposts", entity.EntityConfig{
		Name: "eposts", Table: "eposts", Fields: []schema.Field{strField("title"), strField("author_id")},
		Relations: []entity.Relation{entity.BelongsTo("author", "ghost_users", "author_id"), entity.HasMany("comments", "ghost_comments", "post_id"), entity.ManyToMany("tags", "ghost_tags", "ghost_pivot", "post_id", "tag_id")},
	}.WithTimestamps(false))
	posts.SetDB(db)
	byName := map[string]*entity.Entity{"eposts": posts}
	for _, g := range []string{"ghost_users", "ghost_comments", "ghost_tags"} {
		e := entity.Define(g, entity.EntityConfig{Name: g, Table: g, Fields: []schema.Field{strField("post_id")}}.WithTimestamps(false))
		e.SetDB(db)
		byName[g] = e
	}
	reg := stubRegistry{byName: byName}
	ch := NewCrudHandler(posts, db).WithJSONCase(CaseSnake)
	ch.Registry = reg
	return ch, reg
}

func TestInclude_LoaderDBError_HasMany(t *testing.T) {
	ch, _ := covMissingTargetWorld(t)
	wantStatus(t, doHTTP(t, ch.List(), "GET", "/eposts?include=comments", nil, asUser("u1")), http.StatusInternalServerError)
}

func TestInclude_LoaderDBError_BelongsTo(t *testing.T) {
	ch, _ := covMissingTargetWorld(t)
	wantStatus(t, doHTTP(t, ch.List(), "GET", "/eposts?include=author", nil, asUser("u1")), http.StatusInternalServerError)
}

func TestInclude_LoaderDBError_ManyToMany(t *testing.T) {
	ch, _ := covMissingTargetWorld(t)
	wantStatus(t, doHTTP(t, ch.List(), "GET", "/eposts?include=tags", nil, asUser("u1")), http.StatusInternalServerError)
}

func TestEagerLoad_LoaderDBErrors(t *testing.T) {
	ch, reg := covMissingTargetWorld(t)
	m2m := entity.ManyToMany("tags", "ghost_tags", "ghost_pivot", "post_id", "tag_id")
	m2m.ForeignKey = []string{"tag_id"}
	for _, rel := range []entity.Relation{entity.HasMany("comments", "ghost_comments", "post_id"), entity.BelongsTo("author", "ghost_users", "author_id"), m2m} {
		if _, err := EagerLoad(context.Background(), ch.DB, ch.Entity, []entity.Relation{rel}, []string{"p1"}, reg); err == nil {
			t.Errorf("EagerLoad %s against missing table should error", rel.Name)
		}
	}
}

func TestEagerLoad_ManyToManyInvalidIdentifiers(t *testing.T) {
	db := openTestDB(t, `CREATE TABLE p (id TEXT PRIMARY KEY)`)
	ent := entity.Define("p", entity.EntityConfig{Name: "p", Table: "p"}.WithTimestamps(false))
	for _, tc := range []struct {
		name, want string
		rel        entity.Relation
	}{
		{"through table", `eager load t: invalid through table "bad table!": query: unsafe SQL identifier "bad table!"`, entity.ManyToMany("t", "x", "bad table!", "lk", "fkt")},
		{"local key", `eager load t: invalid local key "bad key!": query: unsafe SQL identifier "bad key!"`, entity.ManyToMany("t", "x", "pivot", "bad key!", "fkt")},
		{"FK target", `eager load t: invalid FK target "bad!": query: unsafe SQL identifier "bad!"`, entity.ManyToMany("t", "x", "pivot", "lk", "bad!")},
	} {
		if _, err := EagerLoad(context.Background(), db, ent, []entity.Relation{tc.rel}, []string{"1"}); err == nil || err.Error() != tc.want {
			t.Errorf("%s: got %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestEagerLoad_InvalidTargetKey(t *testing.T) {
	db := openTestDB(t, `CREATE TABLE x (id TEXT PRIMARY KEY, p_id TEXT)`)
	ent := entity.Define("p", entity.EntityConfig{Name: "p", Table: "p"}.WithTimestamps(false))
	target := entity.Define("x", entity.EntityConfig{Name: "x", Table: "x"}.WithTimestamps(false))
	target.Config.PrimaryKey = []string{"bad pk!"}
	pivot := entity.Define("pivot", entity.EntityConfig{Name: "pivot", Table: "app.pivot"}.WithTimestamps(false))
	reg := stubRegistry{byName: map[string]*entity.Entity{"x": target, "pivot": pivot}}
	const want = `eager load t: invalid key column: invalid column "bad pk!": query: unsafe SQL identifier "bad pk!"`
	for _, rel := range []entity.Relation{
		entity.HasOne("t", "x", "p_id"), entity.HasMany("t", "x", "p_id"),
		entity.BelongsTo("t", "x", "x_id"), entity.ManyToMany("t", "x", "pivot", "p_id", "x_id"),
	} {
		if _, err := EagerLoad(context.Background(), db, ent, []entity.Relation{rel}, []string{"1"}, reg); err == nil || err.Error() != want {
			t.Errorf("%v: got %v, want %q", rel.Type, err, want)
		}
	}
}

func TestRunToolRequest_NoContent(t *testing.T) {
	ent, db, r := covSimpleEntity(t)
	wch := NewCrudHandler(ent, db).WithJSONCase(CaseSnake)
	RegisterCrudRoutes(r, wch, "/widgets")
	row, err := wch.CreateOne(context.Background(), map[string]any{"name": "x"})
	mustNoErr(t, err)
	if out, err := runToolRequest(ctxWithUser("u1"), r, http.MethodDelete, "/widgets/"+row["id"].(string), nil); err != nil || out != nil {
		t.Fatalf("204 delete tool = %v, %v", out, err)
	}
}

func TestDecodeJSONBody_TooLarge(t *testing.T) {
	req := httptest.NewRequest("POST", "/notes", strings.NewReader(`{"title":"`+strings.Repeat("x", int(MaxJSONBodyBytes)+50)+`"}`))
	limitJSONBody(httptest.NewRecorder(), req)
	var dst map[string]any
	mustErr(t, decodeJSONBody(req, &dst))
}

func TestStream_EncodeErrorAborts(t *testing.T) {
	ch, _ := covItems(t, nil, 5)
	w := &covFailWriter{failAfter: 1}
	ch.List()(w, buildTestRequest(t, "GET", "/items?stream=true", nil, asUser("u1")))
	if w.calls < 2 {
		t.Fatalf("calls = %d, want >= 2", w.calls)
	}
}

func runOwnerEventStream(t *testing.T, w http.ResponseWriter, body func(ch *CrudHandler, cancel context.CancelFunc)) {
	t.Helper()
	ch, _ := covOwnerNotesHandler(t)
	ch.Events = event.NewEventBus()
	ctx, cancel := context.WithCancel(ctxWithUser("alice"))
	defer cancel()
	done := make(chan struct{})
	go func() {
		ch.EventStream()(w, httptest.NewRequest("GET", "/onotes/_events", nil).WithContext(ctx))
		close(done)
	}()
	time.Sleep(50 * time.Millisecond)
	body(ch, cancel)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("EventStream did not return")
	}
}

func TestEventStream_WriteErrorReturns(t *testing.T) {
	runOwnerEventStream(t, &covSSEFailWriter{failAfter: 0}, func(ch *CrudHandler, _ context.CancelFunc) {
		ch.EmitEvent(ctxWithUser("alice"), event.EntityCreated, map[string]any{"id": "n1", "user_id": "alice"})
	})
}

func TestEventStream_MarshalErrorContinues(t *testing.T) {
	runOwnerEventStream(t, httptest.NewRecorder(), func(ch *CrudHandler, cancel context.CancelFunc) {
		ch.EmitEvent(ctxWithUser("alice"), event.EntityCreated, map[string]any{"id": "n1", "user_id": "alice", "bad": make(chan int)})
		time.Sleep(80 * time.Millisecond)
		cancel()
	})
}

func TestEagerLoad_DBFaults(t *testing.T) {
	ch, db, reg := covFaultRelWorld(t)
	m2m := entity.ManyToMany("tags", "tags", "post_tags", "post_id", "tag_id")
	m2m.ForeignKey = []string{"tag_id"}
	for _, tc := range []struct {
		name  string
		rel   entity.Relation
		fault func(*covFaults)
	}{
		{"HasMany_NextErr", entity.HasMany("comments", "comments", "post_id"), func(c *covFaults) { c.nextErrOn = "FROM comments " }},
		{"BelongsTo_SrcQueryErr", entity.BelongsTo("author", "users", "author_id"), func(c *covFaults) { c.queryErrOn = "FROM posts " }},
		{"BelongsTo_SrcNextErr", entity.BelongsTo("author", "users", "author_id"), func(c *covFaults) { c.nextErrOn = "FROM posts " }},
		{"BelongsTo_TgtQueryErr", entity.BelongsTo("author", "users", "author_id"), func(c *covFaults) { c.queryErrOn = "FROM users " }},
		{"BelongsTo_TgtNextErr", entity.BelongsTo("author", "users", "author_id"), func(c *covFaults) { c.nextErrOn = "FROM users " }},
		{"ManyToMany_NextErr", m2m, func(c *covFaults) { c.nextErrOn = "FROM tags " }},
	} {
		covFault.reset()
		covFault.set(tc.fault)
		if _, err := EagerLoad(context.Background(), db, ch.Entity, []entity.Relation{tc.rel}, []string{"p1"}, reg); !errors.Is(err, errCovInjected) {
			t.Fatalf("%s = %v", tc.name, err)
		}
	}
}

func TestFilteredBelongsToSrcFaults(t *testing.T) {
	_, db, _ := covFaultRelWorld(t)
	node := &IncludeNode{Relation: entity.BelongsTo("author", "users", "author_id"), Target: guardTarget("users")}
	for _, fault := range []func(*covFaults){func(c *covFaults) { c.queryErrOn = "FROM posts " }, func(c *covFaults) { c.nextErrOn = "FROM posts " }} {
		covFault.reset()
		covFault.set(fault)
		if err := loadIncludeNode(context.Background(), db, "posts", []string{"id"}, node, []string{"p1"}, newResult("p1"), newIncludeBudget()); !errors.Is(err, errCovInjected) {
			t.Fatalf("filtered belongs_to fault = %v", err)
		}
	}
}

func TestFilteredEagerFaults(t *testing.T) {
	ch, _, _ := covFaultRelWorld(t)
	for _, tc := range []struct {
		inc   string
		fault func(*covFaults)
	}{
		{"comments", func(c *covFaults) { c.nextErrOn = "FROM comments " }},
		{"author", func(c *covFaults) { c.queryErrOn = "FROM users " }},
		{"author", func(c *covFaults) { c.nextErrOn = "FROM users " }},
		{"tags", func(c *covFaults) { c.queryErrOn = "__parent_id" }},
		{"tags", func(c *covFaults) { c.nextErrOn = "__parent_id" }},
		{"comments", func(c *covFaults) { c.queryErrOn = "FROM comments " }},
	} {
		covFault.reset()
		covFault.set(tc.fault)
		if _, err := ch.ListAll(context.Background(), ListOptions{Includes: []string{tc.inc}}); !errors.Is(err, errCovInjected) {
			t.Fatalf("%s = %v", tc.inc, err)
		}
	}
}

func TestList_DataQueryErr(t *testing.T) {
	ch, _ := covFaultNotes(t)
	covFault.set(func(c *covFaults) { c.queryErrOn = "title" })
	wantStatus(t, doHTTP(t, ch.List(), "GET", "/notes", nil, asUser("u1")), http.StatusInternalServerError)
}

func TestStream_DataQueryErr(t *testing.T) {
	ch, _ := covFaultNotes(t)
	covFault.set(func(c *covFaults) { c.queryErrOn = "title" })
	wantStatus(t, doHTTP(t, ch.List(), "GET", "/notes?stream=true", nil, asUser("u1")), http.StatusInternalServerError)
}

func TestSoftDelete_ExecErr(t *testing.T) {
	ch, _ := covFaultSoftNotes(t)
	covFault.set(func(c *covFaults) { c.execErrOn = "UPDATE" })
	if err := ch.doDelete(context.Background(), httptest.NewRequest("DELETE", "/", nil), "n1"); !errors.Is(err, errCovInjected) {
		t.Fatalf("soft delete exec err = %v", err)
	}
}

func TestTypedDeleteAll_SoftExecErr(t *testing.T) {
	ch, _ := covFaultSoftNotes(t)
	covFault.set(func(c *covFaults) { c.execErrOn = "UPDATE" })
	if _, err := NewTypedQuery[covNote](ch).DeleteAll(context.Background()); !errors.Is(err, errCovInjected) {
		t.Fatalf("typed DeleteAll soft exec err = %v", err)
	}
}

func TestUpsertPreflight_QueryErr(t *testing.T) {
	ch, _ := covFaultSoftNotes(t)
	covFault.set(func(c *covFaults) { c.queryErrOn = "deleted_at" })
	if err := ch.upsertPreflight(context.Background(), map[string]any{"id": "n1", "title": "x"}); !errors.Is(err, errCovInjected) {
		t.Fatalf("upsert preflight query err = %v", err)
	}
}

func TestFiltered_IdentifierGuards(t *testing.T) {
	hm := entity.Relation{Type: entity.RelHasMany, Name: "r", Entity: "ent", ForeignKey: []string{"fk"}}
	m2m := func(th, lk, fkt string) entity.Relation {
		return entity.Relation{Type: entity.RelManyToMany, Name: "r", Entity: "ent", Through: th, LocalKey: lk, ForeignKeyTarget: fkt}
	}
	with := func(r entity.Relation, ed func(*entity.Relation)) entity.Relation { ed(&r); return r }
	db := openTestDB(t, `CREATE TABLE p (id TEXT PRIMARY KEY)`)
	for _, tc := range []struct {
		name, table, pk, want string
		rel                   entity.Relation
		filters               []filter.ParsedFilter
	}{
		{name: "target table", rel: with(hm, func(r *entity.Relation) { r.Entity = "bad ent!" }), want: "target table"},
		{name: "parent table", table: "bad table!", rel: hm, want: "parent table"},
		{name: "parent PK", pk: "bad pk!", rel: hm, want: "parent PK"},
		{name: "has_many FK", rel: with(hm, func(r *entity.Relation) { r.ForeignKey = []string{"bad fk!"} }), want: "FK"},
		{name: "belongs_to FK", rel: with(hm, func(r *entity.Relation) { r.Type, r.ForeignKey = entity.RelManyToOne, []string{"bad fk!"} }), want: "FK"},
		{name: "unknown type", rel: with(hm, func(r *entity.Relation) { r.Type = entity.RelationType(99) })},
		{name: "filter field", rel: hm, filters: []filter.ParsedFilter{{Field: "bad field!", Op: filter.OpEq, Value: "x"}}, want: "filter field"},
		{name: "m2m through", rel: m2m("bad through!", "lk", "fkt"), want: "through"},
		{name: "m2m local key", rel: m2m("pivot", "bad key!", "fkt"), want: "local key"},
		{name: "m2m FK target", rel: m2m("pivot", "lk", "bad!"), want: "FK target"},
	} {
		node := &IncludeNode{Relation: tc.rel, Target: guardTarget(tc.rel.Entity), Filters: tc.filters}
		err := loadIncludeNode(context.Background(), db, cmp.Or(tc.table, "p"), []string{cmp.Or(tc.pk, "id")}, node, []string{"1"}, newResult("1"), newIncludeBudget())
		if tc.want == "" {
			mustNoErr(t, err)
		} else if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: got %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestFiltered_BelongsToNoSourceRows(t *testing.T) {
	db := openTestDB(t, `CREATE TABLE src (id TEXT PRIMARY KEY, author_id TEXT)`, `CREATE TABLE users (id TEXT PRIMARY KEY, name TEXT)`)
	node := &IncludeNode{Relation: entity.Relation{Type: entity.RelManyToOne, Name: "author", Entity: "users", ForeignKey: []string{"author_id"}}, Target: guardTarget("users")}
	mustNoErr(t, loadIncludeNode(context.Background(), db, "src", []string{"id"}, node, []string{"nope"}, newResult("nope"), newIncludeBudget()))
}

func TestFiltered_BelongsToScanNullFK(t *testing.T) {
	db := openTestDB(t, `CREATE TABLE src (id TEXT PRIMARY KEY, author_id TEXT)`, `CREATE TABLE users (id TEXT PRIMARY KEY, name TEXT)`)
	mustExec(t, db, `INSERT INTO src (id, author_id) VALUES ('s1', NULL)`)
	node := &IncludeNode{Relation: entity.Relation{Type: entity.RelManyToOne, Name: "author", Entity: "users", ForeignKey: []string{"author_id"}}, Target: guardTarget("users")}
	res := newResult("s1")
	mustNoErr(t, loadIncludeNode(context.Background(), db, "src", []string{"id"}, node, []string{"s1"}, res, newIncludeBudget()))
	if _, present := res["s1"]["author"]; present {
		t.Errorf("NULL fk left author present: %v", res["s1"]["author"])
	}
}

func TestInProcess_CreateGetUpdateDelete(t *testing.T) {
	ch, _ := covNotesHandler(t)
	ctx := context.Background()
	created, err := ch.CreateOne(ctx, map[string]any{"title": "hello", "body": "world"})
	mustNoErr(t, err)
	id := created["id"].(string)
	if got, err := ch.GetOne(ctx, id, nil); err != nil || got["title"] != "hello" {
		t.Fatalf("GetOne = %v, %v", got, err)
	}
	if upd, err := ch.UpdateOne(ctx, id, map[string]any{"title": "hi"}); err != nil || upd["title"] != "hi" {
		t.Fatalf("UpdateOne = %v, %v", upd, err)
	}
	mustNoErr(t, ch.DeleteOne(ctx, id))
	if _, err := ch.GetOne(ctx, id, nil); !errors.Is(err, errNotFound) {
		t.Errorf("GetOne after delete = %v", err)
	}
}

func TestInProcess_GetOneNotFound(t *testing.T) {
	ch, _ := covNotesHandler(t)
	if _, err := ch.GetOne(context.Background(), "nope", nil); !errors.Is(err, errNotFound) {
		t.Errorf("err = %v", err)
	}
}

func TestInProcess_ListAllAndCountAll(t *testing.T) {
	ch, _ := covNotesHandler(t)
	ctx := context.Background()
	for _, title := range []string{"a", "b", "c"} {
		_, err := ch.CreateOne(ctx, map[string]any{"title": title})
		mustNoErr(t, err)
	}
	if rows, err := ch.ListAll(ctx, ListOptions{Sorts: []filter.ParsedSort{{Field: "title"}}, Limit: 2, Offset: 1}); err != nil || len(rows) != 2 {
		t.Fatalf("ListAll = %d, %v", len(rows), err)
	}
	if n, err := ch.CountAll(ctx, ListOptions{}); err != nil || n != 3 {
		t.Errorf("CountAll = %d, %v", n, err)
	}
}

func TestInProcess_BatchCreateUpdateDelete(t *testing.T) {
	ch, _ := covNotesHandler(t)
	ctx := context.Background()
	created, err := ch.BatchCreateMany(ctx, []map[string]any{{"title": "one"}, {"title": "two"}})
	if mustNoErr(t, err); len(created) != 2 {
		t.Fatalf("created = %d", len(created))
	}
	ids := []string{created[0]["id"].(string), created[1]["id"].(string)}
	if upd, err := ch.BatchUpdateMany(ctx, ids, []map[string]any{{"title": "ONE"}, {"title": "TWO"}}); err != nil || upd[0]["title"] != "ONE" {
		t.Fatalf("BatchUpdateMany = %v, %v", upd, err)
	}
	if del, err := ch.BatchDeleteMany(ctx, ids); err != nil || len(del) != 2 {
		t.Errorf("BatchDeleteMany = %d, %v", len(del), err)
	}
}

func TestInProcess_BatchUpdateLengthMismatch(t *testing.T) {
	ch, _ := covNotesHandler(t)
	_, err := ch.BatchUpdateMany(context.Background(), []string{"a"}, []map[string]any{})
	mustErr(t, err)
}

func TestInProcess_BatchCreateRollsBackOnError(t *testing.T) {
	ch, db := covNotesHandler(t)
	if _, err := ch.BatchCreateMany(context.Background(), []map[string]any{{"title": "ok"}, {"body": "no title"}}); err == nil || rowCount(t, db, "notes") != 0 {
		t.Fatalf("rollback failed: err=%v rows=%d", err, rowCount(t, db, "notes"))
	}
}

func TestTypedQuery_FindFirstCountExists(t *testing.T) {
	ch, _ := covNotesHandler(t)
	ctx, col := context.Background(), entity.NewStringColumn("title")
	_, _ = ch.CreateOne(ctx, map[string]any{"title": "alpha", "body": "x"})
	_, _ = ch.CreateOne(ctx, map[string]any{"title": "beta", "body": "y"})
	found, err := NewTypedQuery[covNote](ch).Where(col.Eq("alpha")).Order(col.Asc()).Limit(10).Offset(0).Find(ctx)
	first, ferr := NewTypedQuery[covNote](ch).Where(col.Eq("beta")).First(ctx)
	_, missErr := NewTypedQuery[covNote](ch).Where(col.Eq("none")).First(ctx)
	n, cerr := NewTypedQuery[covNote](ch).Count(ctx)
	ex1, e1 := NewTypedQuery[covNote](ch).Where(col.Eq("alpha")).Exists(ctx)
	ex2, e2 := NewTypedQuery[covNote](ch).Where(col.Eq("none")).Exists(ctx)
	if err != nil || len(found) != 1 || found[0].Title != "alpha" || ferr != nil || first.Title != "beta" || !errors.Is(missErr, sql.ErrNoRows) || cerr != nil || n != 2 || e1 != nil || !ex1 || e2 != nil || ex2 {
		t.Fatalf("typed query mismatch: found=%+v(%v) first=%+v(%v) miss=%v n=%d(%v) ex=%v/%v(%v/%v)", found, err, first, ferr, missErr, n, cerr, ex1, ex2, e1, e2)
	}
}

func TestTypedQuery_UpdateAllAndDeleteAll(t *testing.T) {
	ch, db := covNotesHandler(t)
	ctx, col := context.Background(), entity.NewStringColumn("title")
	for _, r := range [][2]string{{"keep", "1"}, {"keep", "2"}, {"other", "3"}} {
		_, _ = ch.CreateOne(ctx, map[string]any{"title": r[0], "body": r[1]})
	}
	if n, err := NewTypedQuery[covNote](ch).Where(col.Eq("keep")).UpdateAll(ctx, map[string]any{"body": "patched", "id": "ignored"}); err != nil || n != 2 || rowCount(t, db, "notes", "id = 'ignored'") != 0 {
		t.Fatalf("UpdateAll = %d (%v)", n, err)
	}
	if del, err := NewTypedQuery[covNote](ch).Where(col.Eq("keep")).DeleteAll(ctx); err != nil || del != 2 {
		t.Errorf("DeleteAll = %d, %v", del, err)
	}
}

func TestTypedQuery_UpdateAllEmptyFields(t *testing.T) {
	ch, _ := covNotesHandler(t)
	_, err := NewTypedQuery[covNote](ch).UpdateAll(context.Background(), nil)
	mustErr(t, err)
}

func TestMarshalUnmarshalEntity(t *testing.T) {
	var n covNote
	if err := UnmarshalEntity(map[string]any{"id": "1", "title": "hi", "body": "b"}, &n); err != nil || n.Title != "hi" {
		t.Fatalf("UnmarshalEntity = %+v, %v", n, err)
	}
	if back, err := MarshalEntity(&covNote{ID: "1", Title: "hi", Body: "b"}); err != nil || back["title"] != "hi" {
		t.Fatalf("MarshalEntity = %+v, %v", back, err)
	}

	// JSON field dominance: outer field shadows embedded field of the same name.
	type baseShadow struct {
		Name string `json:"name"`
	}
	type rowShadow struct {
		baseShadow
		Name string `json:"name"`
	}
	var shadowed rowShadow
	mustNoErr(t, UnmarshalEntity(map[string]any{"name": "outer"}, &shadowed))
	if shadowed.Name != "outer" || shadowed.baseShadow.Name != "" {
		t.Fatalf("shadowed = %+v, want outer Name and empty baseShadow.Name", shadowed)
	}

	// Equal-depth tagged field dominates untagged field; equal-depth ties cancel.
	type ambA struct {
		Label string
		Same  string
	}
	type ambB struct {
		Label string `json:"Label"`
		Same  string
	}
	type rowAmb struct {
		ambA
		ambB
	}
	var amb rowAmb
	mustNoErr(t, UnmarshalEntity(map[string]any{"Label": "tagged", "Same": "dropped"}, &amb))
	if amb.ambB.Label != "tagged" || amb.ambA.Label != "" || amb.ambA.Same != "" || amb.ambB.Same != "" {
		t.Fatalf("dominance tie = %+v, want ambB.Label=tagged and Same dropped", amb)
	}

	// Explicit null values clear pre-populated pointer and slice fields.
	old := "before"
	type nullableRow struct {
		Ptr  *string  `json:"ptr"`
		Tags []string `json:"tags"`
		Keep string   `json:"keep"`
	}
	dst := nullableRow{Ptr: &old, Tags: []string{"x"}, Keep: "stay"}
	mustNoErr(t, UnmarshalEntity(map[string]any{"ptr": nil, "tags": nil, "keep": nil}, &dst))
	if dst.Ptr != nil || dst.Tags != nil || dst.Keep != "stay" {
		t.Fatalf("explicit null decode = %+v, want nil Ptr/Tags and Keep=stay", dst)
	}
}

func TestUpsertOne_InsertThenUpdate(t *testing.T) {
	ch, db := covNotesHandler(t)
	ctx := context.Background()
	if res, err := ch.UpsertOne(ctx, map[string]any{"id": "u1", "title": "first"}); err != nil || res["title"] != "first" {
		t.Fatalf("insert = %v, %v", res, err)
	}
	if res, err := ch.UpsertOne(ctx, map[string]any{"id": "u1", "title": "second"}); err != nil || res["title"] != "second" || rowCount(t, db, "notes") != 1 {
		t.Fatalf("update = %v, %v, rows=%d", res, err, rowCount(t, db, "notes"))
	}
}

func TestList_WithAllIncludes(t *testing.T) {
	ch, _, _ := covRelWorld(t)
	rec := doHTTP(t, ch.List(), "GET", "/posts?include=author,comments,profile,tags", nil, asUser("u1"))
	wantStatus(t, rec, http.StatusOK)
	var p1 map[string]any
	for _, row := range decodeListResponse(t, rec.Body.String()).Data {
		if row["id"] == "p1" {
			p1 = row
		}
	}
	author, _ := p1["author"].(map[string]any)
	_, leaked := author["password_hash"]
	prof, _ := p1["profile"].(map[string]any)
	if p1 == nil || author == nil || author["name"] != "alice" || leaked || len(p1["comments"].([]any)) != 2 || prof == nil || prof["bio"] != "the bio" || len(p1["tags"].([]any)) != 2 {
		t.Fatalf("includes mismatch: %v", p1)
	}
}

func TestGet_WithIncludesAndProjection(t *testing.T) {
	ch, _, _ := covRelWorld(t)
	rec := doHTTP(t, ch.Get(), "GET", "/posts/p1?include=comments&fields=title", nil, asUser("u1"), withPathID("p1"))
	wantStatus(t, rec, http.StatusOK)
	if got := decodeSingleResponse(t, rec.Body.Bytes()); got["title"] != "first" || got["id"] != "p1" {
		t.Errorf("got = %v", got)
	}
}

func TestList_ScopedInclude(t *testing.T) {
	if n := scopedIncludeCount(t, "comments(body=nice)", "comments"); n != 1 {
		t.Errorf("scoped include comments = %d, want 1", n)
	}
}

func TestList_BadInclude(t *testing.T) {
	ch, _, _ := covRelWorld(t)
	wantStatus(t, doHTTP(t, ch.List(), "GET", "/posts?include=ghostrel", nil, asUser("u1")), http.StatusBadRequest)
}

func TestList_BadProjection(t *testing.T) {
	ch, _, _ := covRelWorld(t)
	rec := doHTTP(t, ch.List(), "GET", "/posts?fields=nonexistent", nil, asUser("u1"))
	if wantStatus(t, rec, http.StatusBadRequest); strings.Contains(rec.Body.String(), "nonexistent") {
		t.Error("echoed field name")
	}
}

func TestEagerLoad_ManyToMany(t *testing.T) {
	ch, db, reg := covRelWorld(t)
	m2m := entity.ManyToMany("tags", "tags", "post_tags", "post_id", "tag_id")
	m2m.ForeignKey = []string{"tag_id"}
	got, err := EagerLoad(context.Background(), db, ch.Entity, []entity.Relation{m2m}, []string{"p1", "p2"}, reg)
	if mustNoErr(t, err); len(got["p1"]["tags"].([]map[string]any)) != 2 || got["p2"]["tags"] != nil {
		t.Errorf("m2m = %v", got)
	}
}

func TestEagerLoad_HasOneAndBelongsTo(t *testing.T) {
	ch, db, reg := covRelWorld(t)
	got, err := EagerLoad(context.Background(), db, ch.Entity, []entity.Relation{entity.HasOne("profile", "profiles", "post_id"), entity.BelongsTo("author", "users", "author_id")}, []string{"p1"}, reg)
	if mustNoErr(t, err); got["p1"]["profile"].(map[string]any)["bio"] != "the bio" || got["p1"]["author"].(map[string]any)["name"] != "alice" {
		t.Errorf("eager = %v", got)
	}
}

func TestEagerLoad_EmptyInputs(t *testing.T) {
	ch, db, _ := covRelWorld(t)
	if got, err := EagerLoad(context.Background(), db, ch.Entity, nil, nil); err != nil || len(got) != 0 {
		t.Errorf("empty EagerLoad = %v, %v", got, err)
	}
}

func TestBuildIncludeNodesFromNames(t *testing.T) {
	ch, _, reg := covRelWorld(t)
	if nodes, err := buildIncludeNodesFromNames(ch.Entity, reg, []string{"author", "comments"}); err != nil || len(nodes) != 2 {
		t.Fatalf("nodes = %d, %v", len(nodes), err)
	}
	if nodes, _ := buildIncludeNodesFromNames(ch.Entity, reg, nil); nodes != nil {
		t.Error("empty names should yield nil")
	}
}

func TestGetOne_WithIncludes(t *testing.T) {
	ch, _, _ := covRelWorld(t)
	if got, err := ch.GetOne(context.Background(), "p1", []string{"comments"}); err != nil || len(got["comments"].([]map[string]any)) != 2 {
		t.Fatalf("GetOne = %v, %v", got, err)
	}
}

func TestListAll_WithIncludes(t *testing.T) {
	ch, _, _ := covRelWorld(t)
	if rows, err := ch.ListAll(context.Background(), ListOptions{Includes: []string{"tags"}}); err != nil || len(rows) != 2 {
		t.Fatalf("ListAll = %d, %v", len(rows), err)
	}
}

func TestTypedQuery_FindWithInclude(t *testing.T) {
	ch, _, _ := covRelWorld(t)
	if out, err := NewTypedQuery[covNote](ch).Include("comments").Find(context.Background()); err != nil || len(out) != 2 {
		t.Fatalf("Find = %d, %v", len(out), err)
	}
}

func TestSplitHelpers(t *testing.T) {
	n1, f1 := splitSegmentFilter("comments(status=draft)")
	n2, f2 := splitSegmentFilter("author")
	n3, _ := splitSegmentFilter("rel)broken")
	if len(splitIncludeDelim("comments(a=1,b=2),author", ',')) != 2 || len(splitIncludeDelim("author.profile", '.')) != 2 || n1 != "comments" || f1 != "status=draft" || n2 != "author" || f2 != "" || n3 != "rel)broken" {
		t.Errorf("split helpers mismatch: %q/%q %q/%q %q", n1, f1, n2, f2, n3)
	}
}

func TestIncludeNoRegistryRefused(t *testing.T) {
	ch, _, _ := covRelWorld(t)
	ch.Registry = nil
	for _, inc := range []string{"comments", "author.profile"} {
		wantStatus(t, doHTTP(t, ch.List(), "GET", "/posts?include="+inc, nil, asUser("u1")), http.StatusBadRequest)
	}
}

func TestNormalizePath(t *testing.T) {
	if NormalizePath("/users///") != "/users" || NormalizePath("/") != "/" {
		t.Error("NormalizePath mismatch")
	}
}

func TestRegisterCrudRoutes_WiresEndpoints(t *testing.T) {
	ent, db, r := covSimpleEntity(t)
	RegisterCrudRoutes(r, NewCrudHandler(ent, db).WithJSONCase(CaseSnake), "/widgets/")
	if rec := doRouter(t, r, "GET", "/widgets/llm.md", nil, asUser("u1")); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "# widgets") {
		t.Fatalf("llm.md = %d", rec.Code)
	}
}

func TestPatchSparseUpdate(t *testing.T) {
	ch, db := newTestHandler(t, entity.EntityConfig{Name: "widgets", Table: "widgets", Fields: []schema.Field{strField("name", true), strField("note")}, Exposure: &entity.ExposureConfig{Public: true}}.WithTimestamps(false), `CREATE TABLE widgets (id TEXT PRIMARY KEY, name TEXT NOT NULL, note TEXT)`)
	mustExec(t, db, `INSERT INTO widgets (id, name, note) VALUES ('w1', 'Widget', 'old')`)
	ch.Hooks = hook.NewHookRegistry()
	var beforeBody map[string]any
	afterFired := false
	ch.Hooks.RegisterHook(hook.BeforeUpdate, func(_ context.Context, d any) error { beforeBody = d.(map[string]any); return nil })
	ch.Hooks.RegisterHook(hook.AfterUpdate, func(context.Context, any) error { afterFired = true; return nil })
	r := router.New()
	RegisterCrudRoutes(r, ch, "/widgets")
	rec := doRouter(t, r, http.MethodPatch, "/widgets/w1", `{"note":"new"}`)
	if wantStatus(t, rec, http.StatusOK); decodeSingleResponse(t, rec.Body.Bytes())["note"] != "new" || decodeSingleResponse(t, rec.Body.Bytes())["name"] != "Widget" || len(beforeBody) != 1 || beforeBody["note"] != "new" || !afterFired {
		t.Fatalf("PATCH body=%s before=%v after=%v", rec.Body.String(), beforeBody, afterFired)
	}
}

func TestSingleResponsesWrapped(t *testing.T) {
	ent, db, r := covSimpleEntity(t)
	mustExec(t, db, `INSERT INTO widgets (id, name) VALUES ('w1', 'Widget')`)
	RegisterCrudRoutes(r, NewCrudHandler(ent, db).WithJSONCase(CaseSnake), "/widgets")
	for _, tt := range []struct {
		method, path, body string
		status             int
	}{
		{http.MethodPost, "/widgets", `{"name":"Created"}`, http.StatusCreated},
		{http.MethodGet, "/widgets/w1", "", http.StatusOK},
		{http.MethodPut, "/widgets/w1", `{"name":"Updated"}`, http.StatusOK},
	} {
		rec := doRouter(t, r, tt.method, tt.path, tt.body, asUser("u1"))
		if wantStatus(t, rec, tt.status); decodeSingleResponse(t, rec.Body.Bytes()) == nil {
			t.Fatalf("%s unwrapped: %s", tt.method, rec.Body.String())
		}
	}
}

func TestRegisterCrudRoutes_ReadOnlyAndNoLLMMD(t *testing.T) {
	ent, db, r := covSimpleEntity(t)
	RegisterCrudRoutes(r, NewCrudHandler(ent, db).WithJSONCase(CaseSnake), "/widgets", CrudRouteOptions{ReadOnly: true, NoLLMMD: true})
	if doRouter(t, r, "POST", "/widgets", "{}").Code == http.StatusCreated || doRouter(t, r, "GET", "/widgets/llm.md", nil, asUser("u1")).Code == http.StatusOK {
		t.Error("ReadOnly/NoLLMMD bypassed")
	}
}

func TestRegisterCrudRoutesFunc(t *testing.T) {
	ent, db, r := covSimpleEntity(t)
	seedRows(t, db, "widgets", []map[string]any{{"id": "w1", "name": "seeded"}})
	if ch := RegisterCrudRoutesFunc(r, ent, db, "/widgets", CrudRouteOptions{ReadOnly: true}); ch == nil || ch.Entity != ent {
		t.Fatal("wrong handler")
	}
	if rec := doRouter(t, r, http.MethodGet, "/widgets/w1", nil, asUser("u1")); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"seeded"`) || doRouter(t, r, http.MethodPost, "/widgets", `{"name":"x"}`, asUser("u1")).Code == http.StatusCreated {
		t.Errorf("RegisterCrudRoutesFunc mismatch: %d %s", rec.Code, rec.Body.String())
	}
}

func TestLLMMDHandler_AuthGate(t *testing.T) {
	ent, _, _ := covSimpleEntity(t)
	h := LLMMDHandler(ent)
	wantStatus(t, doRouter(t, h, "GET", "/widgets/llm.md", nil), http.StatusUnauthorized)
	if rec := doRouter(t, h, "GET", "/widgets/llm.md", nil, asUser("u1")); rec.Code != http.StatusOK || rec.Header().Get("Content-Length") == "" {
		t.Errorf("llm.md = %d len=%q", rec.Code, rec.Header().Get("Content-Length"))
	}
}

func TestRegistryLLMMDHandler_AuthGate(t *testing.T) {
	h := RegistryLLMMDHandler(stubRegistry{byName: map[string]*entity.Entity{"posts": covRelEntity()}}, "App", nil, "")
	wantStatus(t, doRouter(t, h, "GET", "/llm.md", nil), http.StatusUnauthorized)
	wantStatus(t, doRouter(t, h, "GET", "/llm.md", nil, asUser("u1")), http.StatusOK)
}

func TestRegisterEntityMCPTools_NilGuards(t *testing.T) {
	srv := mcp.NewServer()
	ent, db, r := covSimpleEntity(t)
	ch := NewCrudHandler(ent, db)
	mustErr(t, RegisterEntityMCPTools(nil, ch, r))
	mustErr(t, RegisterEntityMCPTools(srv, nil, r))
	mustErr(t, RegisterEntityMCPTools(srv, ch, nil))
}

func covWidgetsMCP(t *testing.T) (*mcp.Server, *sql.DB) {
	t.Helper()
	ent, db, _ := covSimpleEntity(t)
	srv, _ := mountMCP(t, NewCrudHandler(ent, db).WithJSONCase(CaseSnake), "/widgets")
	return srv, db
}

func TestMCPTools_DispatchThroughRouter(t *testing.T) {
	srv, _ := covWidgetsMCP(t)
	ctx := handler.SetUser(context.Background(), &testUser{id: "u1"})
	id := mcpCallOK(t, srv, ctx, "widgets_create", map[string]any{"name": "gizmo"}).(map[string]any)["id"].(string)
	if mcpCallOK(t, srv, ctx, "widgets_get", map[string]any{"id": id}).(map[string]any)["name"] != "gizmo" ||
		mcpCallOK(t, srv, ctx, "widgets_list", map[string]any{"name": "gizmo", "limit": 10, "page": 1}).(map[string]any)["data"] == nil ||
		mcpCallOK(t, srv, ctx, "widgets_update", map[string]any{"id": id, "name": "gizmo2"}).(map[string]any)["name"] != "gizmo2" ||
		mcpCallOK(t, srv, ctx, "widgets_delete", map[string]any{"id": id}).(map[string]any)["deleted"] != true {
		t.Error("MCP CRUD dispatch mismatch")
	}
}

func TestMCPTools_AnonymousCallsRejected(t *testing.T) {
	srv, db := covWidgetsMCP(t)
	for tool, params := range map[string]map[string]any{
		"widgets_list": {}, "widgets_get": {"id": "ghost"}, "widgets_create": {"name": "gizmo"},
		"widgets_update": {"id": "ghost", "name": "gizmo2"}, "widgets_delete": {"id": "ghost"},
	} {
		if _, err := srv.CallTool(context.Background(), tool, params); err == nil || (!strings.Contains(err.Error(), "401") && !strings.Contains(err.Error(), "authentication required")) {
			t.Errorf("anon %s = %v, want 401", tool, err)
		}
	}
	if rowCount(t, db, "widgets") != 0 {
		t.Fatal("anonymous create persisted row")
	}
}

func TestMCPTools_MissingIDParam(t *testing.T) {
	srv, _ := covWidgetsMCP(t)
	for tool, args := range map[string]map[string]any{"widgets_get": {}, "widgets_update": {"name": "x"}, "widgets_delete": {"id": ""}} {
		if _, err := srv.CallTool(context.Background(), tool, args); err == nil {
			t.Errorf("%s should error", tool)
		}
	}
}

func TestMCPTools_GetNotFoundIsError(t *testing.T) {
	srv, _ := covWidgetsMCP(t)
	_, err := srv.CallTool(context.Background(), "widgets_get", map[string]any{"id": "missing"})
	mustErr(t, err)
}

func TestIsSafeMediaURL(t *testing.T) {
	for in, want := range map[string]bool{
		"https://cdn.example.com/a.png": true, "http://example.com/x": true, "/uploads/posts/img/a.png": true,
		"a.png": true, "folder/a.png": true, "javascript:alert(1)": false, "data:text/html,xss": false,
		"file:///etc/passwd": false, "../../etc/passwd": false, "//evil.com/x": false, "http://a%0d%0aSet-Cookie": false, "bad\x00path": false,
	} {
		if got := isSafeMediaURL(in); got != want {
			t.Errorf("isSafeMediaURL(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestEnforceJSONContentType(t *testing.T) {
	mk := func(ct string) *http.Request {
		r := httptest.NewRequest("POST", "/", strings.NewReader("{}"))
		r.Header.Del("Content-Type")
		if ct != "" {
			r.Header.Set("Content-Type", ct)
		}
		return r
	}
	for _, ok := range []string{"application/json", "application/merge-patch+json", "multipart/form-data; boundary=x"} {
		mustNoErr(t, enforceJSONContentType(mk(ok)))
	}
	mustNoErr(t, enforceJSONOnly(mk("application/merge-patch+json")))
	mustErr(t, enforceJSONOnly(mk("text/plain")))
	for _, bad := range []string{"", "text/plain", "application/x-www-form-urlencoded", "@@@invalid@@@"} {
		mustErr(t, enforceJSONContentType(mk(bad)))
	}
}

func TestCoerceFormValue(t *testing.T) {
	ent := entity.Define("t", entity.EntityConfig{Name: "t", Table: "t", Fields: []schema.Field{intField("n"), {Name: "f", Type: schema.Float}, boolField("b"), strField("s")}}.WithTimestamps(false))
	for _, tc := range []struct {
		field, raw string
		want       any
	}{
		{"n", "42", int64(42)}, {"f", "3.5", 3.5}, {"b", "yes", true}, {"b", "off", false},
		{"b", "maybe", "maybe"}, {"b", "", ""}, {"n", "abc", "abc"}, {"s", "hi", "hi"}, {"unknown", "z", "z"},
	} {
		if got := coerceFormValue(ent, tc.field, tc.raw); got != tc.want {
			t.Errorf("coerce(%s,%q) = %#v, want %#v", tc.field, tc.raw, got, tc.want)
		}
	}
}

func multipartPhotoRequest(t *testing.T, fields map[string]string) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		_ = mw.WriteField(k, v)
	}
	fw, _ := mw.CreateFormFile("photo", "pic.png")
	_, _ = fw.Write(pngBytes())
	mw.Close()
	return &buf, mw.FormDataContentType()
}

func TestMultipartCreate_SavesFile(t *testing.T) {
	ch, db := covUploadHandler(t)
	buf, ct := multipartPhotoRequest(t, map[string]string{"caption": "a pic", "count": "7"})
	rec := doHTTP(t, ch.Create(), "POST", "/media", buf.Bytes(), asUser("u1"), withHeader("Content-Type", ct))
	wantStatus(t, rec, http.StatusCreated)
	got := decodeSingleResponse(t, rec.Body.Bytes())
	photo, _ := got["photo"].(string)
	var caption string
	_ = db.QueryRow("SELECT caption FROM media WHERE id = ?", got["id"]).Scan(&caption)
	if got["caption"] != "a pic" || !strings.Contains(photo, "media") || got["count"] != float64(7) || caption != "a pic" {
		t.Fatalf("multipart create mismatch: got=%v caption=%q", got, caption)
	}
}

func TestMultipartCreate_NoStorageConfigured(t *testing.T) {
	ch, _ := covUploadHandler(t)
	ch.Storage = nil
	buf, ct := multipartPhotoRequest(t, nil)
	if doHTTP(t, ch.Create(), "POST", "/media", buf.Bytes(), asUser("u1"), withHeader("Content-Type", ct)).Code == http.StatusCreated {
		t.Error("file upload without storage succeeded")
	}
}

func TestJSONCreate_MediaURLSafety(t *testing.T) {
	for url, want := range map[string]int{"javascript:alert(1)": http.StatusBadRequest, "https://cdn.example.com/a.png": http.StatusCreated} {
		ch, _ := covUploadHandler(t)
		wantStatus(t, doHTTP(t, ch.Create(), "POST", "/media", `{"caption":"x","photo":"`+url+`"}`, asUser("u1")), want)
	}
}

func TestValidateMediaURLs_Direct(t *testing.T) {
	ch, _ := covUploadHandler(t)
	mustNoErr(t, ch.validateMediaURLs(map[string]any{"photo": 123}))
	mustNoErr(t, ch.validateMediaURLs(map[string]any{"photo": ""}))
	mustNoErr(t, ch.validateMediaURLs(map[string]any{"caption": "x"}))
	mustErr(t, ch.validateMediaURLs(map[string]any{"photo": "../etc/passwd"}))
}

func TestUpsert_RejectsAnonymousOnOwnerEntity(t *testing.T) {
	ch, _ := covOwnerNotesHandler(t)
	if _, err := ch.UpsertOne(context.Background(), map[string]any{"id": "n1", "title": "x"}); !errors.Is(err, errOwnerRequired) {
		t.Errorf("err = %v, want errOwnerRequired", err)
	}
}

func TestUpsert_StampsOwnerAndStripsBodyOwner(t *testing.T) {
	ch, db := covOwnerNotesHandler(t)
	res, err := ch.UpsertOne(ctxWithUser("alice"), map[string]any{"id": "n1", "title": "t", "user_id": "bob"})
	var uid string
	_ = db.QueryRow("SELECT user_id FROM onotes WHERE id='n1'").Scan(&uid)
	if err != nil || res["user_id"] != "alice" || uid != "alice" {
		t.Fatalf("res=%v uid=%q err=%v", res, uid, err)
	}
}

func TestUpsert_RejectsForeignRowTakeover(t *testing.T) {
	ch, db := covOwnerNotesHandler(t)
	seedRows(t, db, "onotes", []map[string]any{{"id": "n1", "user_id": "bob", "title": "bob's"}})
	_, err := ch.UpsertOne(ctxWithUser("alice"), map[string]any{"id": "n1", "title": "hijack"})
	var title string
	_ = db.QueryRow("SELECT title FROM onotes WHERE id='n1'").Scan(&title)
	if !errors.Is(err, errUpsertForeignRow) || title != "bob's" {
		t.Fatalf("err=%v title=%q", err, title)
	}
}

func TestUpsert_RejectsSoftDeletedResurrection(t *testing.T) {
	ch, db := covOwnerNotesHandler(t)
	seedRows(t, db, "onotes", []map[string]any{{"id": "n1", "user_id": "alice", "title": "gone", "deleted_at": "2026-01-01"}})
	if _, err := ch.UpsertOne(ctxWithUser("alice"), map[string]any{"id": "n1", "title": "revive"}); !errors.Is(err, errSoftDeletedResurrection) {
		t.Fatalf("err = %v, want errSoftDeletedResurrection", err)
	}
}

func TestUpsert_TenantMissing(t *testing.T) {
	ch, _ := newTestHandler(t, scopedEntity("tnotes", "", true, false, strField("title")), `CREATE TABLE tnotes (id TEXT PRIMARY KEY, tenant_id TEXT, title TEXT)`)
	var tme *tenantMissingError
	if _, err := ch.UpsertOne(context.Background(), map[string]any{"id": "n1", "title": "x"}); !errors.As(err, &tme) {
		t.Errorf("err = %v, want tenantMissingError", err)
	}
}

func TestIsAutoField(t *testing.T) {
	ent := entity.Define("x", entity.EntityConfig{Name: "x", Table: "x", Fields: []schema.Field{strField("name")}}.WithTimestamps(false))
	if !isAutoField(ent, "id") || isAutoField(ent, "name") || isAutoField(ent, "nonexistent") {
		t.Error("isAutoField mismatch")
	}
}

func emitAndCapture(t *testing.T, ch *CrudHandler, ctx context.Context, evType string, record map[string]any) map[string]any {
	t.Helper()
	bus := event.NewEventBus()
	ch.Events = bus
	got := make(chan map[string]any, 1)
	defer bus.Subscribe(evType, func(_ context.Context, ev event.Event) error { got <- ev.Data.(map[string]any); return nil })()
	ch.EmitEvent(ctx, evType, record)
	select {
	case data := <-got:
		return data
	case <-time.After(time.Second):
		t.Fatal("event not received")
		return nil
	}
}

func TestEmitEvent_StampsTenantAndOwner(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := newTestHandler(t, scopedEntity("ev", "user_id", true, false, strField("body")), `CREATE TABLE ev (id TEXT PRIMARY KEY, user_id TEXT, tenant_id TEXT, body TEXT)`)
	if data := emitAndCapture(t, ch, tenant.SetTenantID(ctxWithUser("alice"), "tenantA"), event.EntityCreated, map[string]any{"id": "1", "user_id": "alice"}); data[eventKeyTenantID] != "tenantA" || data[eventKeyOwnerID] != "alice" {
		t.Errorf("stamped = %v", data)
	}
}

func TestEmitEvent_OwnerFromRecordFallback(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := newTestHandler(t, scopedEntity("ev2", "user_id", false, false, strField("body")), `CREATE TABLE ev2 (id TEXT PRIMARY KEY, user_id TEXT, body TEXT)`)
	if data := emitAndCapture(t, ch, context.Background(), event.EntityDeleted, map[string]any{"id": "1", "user_id": "carol"}); data[eventKeyOwnerID] != "carol" {
		t.Errorf("owner fallback = %v", data)
	}
}

func TestEventStream_NoBus(t *testing.T) {
	ch, _ := covNotesHandler(t)
	wantStatus(t, doHTTP(t, ch.EventStream(), "GET", "/notes/_events", nil, asUser("u1")), http.StatusServiceUnavailable)
}

func TestEventStream_DeliversThenCancels(t *testing.T) {
	rec := httptest.NewRecorder()
	runOwnerEventStream(t, rec, func(ch *CrudHandler, cancel context.CancelFunc) {
		ch.EmitEvent(ctxWithUser("alice"), event.EntityCreated, map[string]any{"id": "n1", "user_id": "alice"})
		time.Sleep(50 * time.Millisecond)
		cancel()
	})
	if rec.Body.String() == "" {
		t.Error("empty SSE body")
	}
}
