package crud

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

// stubRegistry is a minimal entity.Registry for resolving relation targets.
type stubRegistry struct{ byName map[string]*entity.Entity }

func (s stubRegistry) All() map[string]*entity.Entity { return s.byName }
func (s stubRegistry) AllSorted() []*entity.Entity {
	out := make([]*entity.Entity, 0, len(s.byName))
	for _, e := range s.byName {
		out = append(out, e)
	}
	return out
}
func (s stubRegistry) Get(name string) (*entity.Entity, error) {
	if e, ok := s.byName[name]; ok {
		return e, nil
	}
	return nil, errNoSuchStubEntity
}

var errNoSuchStubEntity = &stubErr{}

type stubErr struct{}

func (*stubErr) Error() string { return "no such entity" }

type testRegistry struct{ mu map[string]*entity.Entity }

func newTestRegistry(t *testing.T) *testRegistry {
	return &testRegistry{mu: make(map[string]*entity.Entity)}
}
func (r *testRegistry) add(t *testing.T, e *entity.Entity) {
	r.mu[e.GetName()] = e
	r.mu[e.GetTable()] = e
}
func (r *testRegistry) addByName(e *entity.Entity)     { r.mu[e.GetName()] = e }
func (r *testRegistry) All() map[string]*entity.Entity { return maps.Clone(r.mu) }
func (r *testRegistry) AllSorted() []*entity.Entity {
	seen, out := map[*entity.Entity]bool{}, []*entity.Entity(nil)
	for _, e := range r.mu {
		if !seen[e] {
			seen[e] = true
			out = append(out, e)
		}
	}
	return out
}
func (r *testRegistry) Get(name string) (*entity.Entity, error) {
	if e, ok := r.mu[name]; ok {
		return e, nil
	}
	return nil, fmt.Errorf("entity %q not registered", name)
}

type versionedStubRegistry struct{ ents []*entity.Entity }

func (r versionedStubRegistry) All() map[string]*entity.Entity {
	out := make(map[string]*entity.Entity, len(r.ents))
	for _, e := range r.ents {
		out[e.GetName()] = e
	}
	return out
}
func (r versionedStubRegistry) AllSorted() []*entity.Entity {
	out := append([]*entity.Entity(nil), r.ents...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].GetName() != out[j].GetName() {
			return out[i].GetName() < out[j].GetName()
		}
		return out[i].Version < out[j].Version
	})
	return out
}
func (r versionedStubRegistry) Get(name string) (*entity.Entity, error) {
	var matches []*entity.Entity
	for _, e := range r.ents {
		if e.GetName() != name {
			continue
		}
		if e.Version == "" {
			return e, nil
		}
		matches = append(matches, e)
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	return nil, fmt.Errorf("ambiguous entity %q", name)
}
func (r versionedStubRegistry) GetVersioned(name, version string) (*entity.Entity, error) {
	for _, e := range r.ents {
		if e.GetName() == name && e.Version == version {
			return e, nil
		}
	}
	return nil, fmt.Errorf("entity %q version %q not found", name, version)
}

type nilTargetRegistry struct{}

func (nilTargetRegistry) Get(string) (*entity.Entity, error) { return nil, nil }
func (nilTargetRegistry) All() map[string]*entity.Entity     { return nil }
func (nilTargetRegistry) AllSorted() []*entity.Entity        { return nil }

type countingExecutor struct {
	DBExecutor
	queries atomic.Int64
}

func (c *countingExecutor) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	c.queries.Add(1)
	return c.DBExecutor.QueryContext(ctx, q, args...)
}
func (c *countingExecutor) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	c.queries.Add(1)
	return c.DBExecutor.QueryRowContext(ctx, q, args...)
}

func TestEagerScopeFiltersFailClosedNeverBindEmptyString(t *testing.T) {
	for _, tc := range []struct {
		name string
		ent  *entity.Entity
	}{
		{"empty-tenant", gateEntity(t, "items", entity.EntityConfig{Scope: &entity.ScopeConfig{MultiTenant: true}})},
		{"missing-owner", gateEntity(t, "notes", entity.EntityConfig{Scope: &entity.ScopeConfig{OwnerField: "owner_id"}})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			preds := eagerScopeFilters(context.Background(), tc.ent)
			if len(preds) != 1 {
				t.Fatalf("got %d predicates, want 1", len(preds))
			}
			if fc, fargs := filterClause(preds, 1); len(fargs) != 0 || !strings.Contains(fc, "IS NULL AND 1 = 0") {
				t.Fatalf("filterClause = (%q, %#v)", fc, fargs)
			}
			if rc, rargs := renderReadScope(preds, "sub", 1); len(rargs) != 0 || !strings.Contains(rc, "IS NULL AND 1 = 0") {
				t.Fatalf("renderReadScope = (%q, %#v)", rc, rargs)
			}
		})
	}
}

func TestEagerLoadDoesNotMatchEmptyTenantOrOwnerRows(t *testing.T) {
	conn := openTestDB(t,
		`CREATE TABLE parents (id TEXT PRIMARY KEY, name TEXT)`,
		`CREATE TABLE children (id TEXT PRIMARY KEY, parent_id TEXT, tenant_id TEXT, owner_id TEXT, title TEXT)`,
		`INSERT INTO parents (id, name) VALUES ('p1', 'Parent')`,
		`INSERT INTO children (id, parent_id, tenant_id, owner_id, title) VALUES ('c1', 'p1', '', '', 'Leaked')`)
	childEnt := entity.Define("children", entity.EntityConfig{
		Table: "children", Scope: &entity.ScopeConfig{MultiTenant: true, OwnerField: "owner_id"},
		Fields: []schema.Field{strField("id"), strField("parent_id"), strField("tenant_id"), strField("owner_id"), strField("title")},
	}.WithTimestamps(false))
	rel := entity.Relation{Name: "children", Type: entity.RelHasMany, Entity: "children", ForeignKey: []string{"parent_id"}}
	parentEnt := entity.Define("parents", entity.EntityConfig{
		Table: "parents", Fields: []schema.Field{strField("id"), strField("name")}, Relations: []entity.Relation{rel},
	}.WithTimestamps(false))
	reg := &stubRegistry{byName: map[string]*entity.Entity{"parents": parentEnt, "children": childEnt}}
	loaded, err := EagerLoad(context.Background(), conn, parentEnt, []entity.Relation{rel}, []string{"p1"}, reg)
	mustNoErr(t, err)
	if kids, _ := loaded["p1"]["children"].([]map[string]any); len(kids) != 0 {
		t.Fatalf("empty tenant/owner context matched %d rows: %#v", len(kids), kids)
	}
	sqlStr, args := scopedTargetQuery(context.Background(), childEnt, "children", "id", []string{"id = $1"}, []any{"c1"}, reg)
	var gotID string
	if err := conn.QueryRow(sqlStr, args...).Scan(&gotID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("scopedTargetQuery = (%q, %v), want ErrNoRows", gotID, err)
	}
}

func TestEagerLoadScrubsSoftDeleteAndHidden(t *testing.T) {
	conn := openTestDB(t,
		`CREATE TABLE users (id TEXT PRIMARY KEY, name TEXT, password_hash TEXT, deleted_at TEXT)`,
		`CREATE TABLE posts (id TEXT PRIMARY KEY, author_id TEXT)`,
		`CREATE TABLE comments (id TEXT PRIMARY KEY, post_id TEXT, body TEXT, secret TEXT, deleted_at TEXT)`)
	seedRows(t, conn, "users", []map[string]any{
		{"id": "u1", "name": "alice", "password_hash": "HASHSECRET", "deleted_at": nil},
		{"id": "u2", "name": "ghost", "password_hash": "HASH2", "deleted_at": "2026-01-01"},
	})
	seedRows(t, conn, "posts", []map[string]any{{"id": "p1", "author_id": "u1"}, {"id": "p2", "author_id": "u2"}})
	seedRows(t, conn, "comments", []map[string]any{
		{"id": "c1", "post_id": "p1", "body": "live", "secret": "SHH", "deleted_at": nil},
		{"id": "c2", "post_id": "p1", "body": "trashed", "secret": "SHH2", "deleted_at": "2026-01-01"},
	})
	usersEnt := entity.Define("users", entity.EntityConfig{Name: "users", Table: "users", Scope: &entity.ScopeConfig{SoftDelete: true},
		Fields: []schema.Field{strField("name"), {Name: "password_hash", Type: schema.String, Hidden: true}}})
	commentsEnt := entity.Define("comments", entity.EntityConfig{Name: "comments", Table: "comments", Scope: &entity.ScopeConfig{SoftDelete: true},
		Fields: []schema.Field{strField("body"), {Name: "secret", Type: schema.String, Hidden: true}}})
	postsEnt := entity.Define("posts", entity.EntityConfig{Name: "posts", Table: "posts", Fields: []schema.Field{strField("author_id")}})
	reg := stubRegistry{byName: map[string]*entity.Entity{"users": usersEnt, "comments": commentsEnt, "posts": postsEnt}}
	rels := []entity.Relation{entity.HasMany("comments", "comments", "post_id"), entity.BelongsTo("author", "users", "author_id")}
	got, err := EagerLoad(context.Background(), conn, postsEnt, rels, []string{"p1", "p2"}, reg)
	mustNoErr(t, err)
	comments, _ := got["p1"]["comments"].([]map[string]any)
	if len(comments) != 1 || comments[0]["body"] != "live" || comments[0]["secret"] != nil {
		t.Fatalf("comments = %v", comments)
	}
	if author, _ := got["p1"]["author"].(map[string]any); author == nil || author["password_hash"] != nil {
		t.Fatalf("p1 author = %v", author)
	}
	if _, present := got["p2"]["author"]; present {
		t.Errorf("soft-deleted u2 resurfaced as p2 author")
	}
}

func versionedComments(t *testing.T) (*sql.DB, *entity.Entity, versionedStubRegistry) {
	t.Helper()
	conn := openTestDB(t, `CREATE TABLE comments (id TEXT PRIMARY KEY, post_id TEXT, body TEXT, legacy_secret TEXT)`)
	seedRows(t, conn, "comments", []map[string]any{{"id": "c1", "post_id": "p1", "body": "hello", "legacy_secret": "do-not-expose"}})
	v1 := entity.Define("comments", entity.EntityConfig{Fields: []schema.Field{strField("post_id"), strField("body"), {Name: "legacy_secret", Type: schema.String, Hidden: true}}}.WithTimestamps(false))
	v1.Version = "/api/v1"
	v2 := entity.Define("comments", entity.EntityConfig{Fields: []schema.Field{strField("post_id"), strField("body"), strField("legacy_secret")}}.WithTimestamps(false))
	v2.Version = "/api/v2"
	posts := entity.Define("posts", entity.EntityConfig{}.WithTimestamps(false))
	posts.Version = "/api/v1"
	return conn, posts, versionedStubRegistry{ents: []*entity.Entity{v1, v2}}
}

func TestEagerLoadScrubsByRequestVersion(t *testing.T) {
	conn, posts, reg := versionedComments(t)
	got, err := EagerLoad(context.Background(), conn, posts, []entity.Relation{entity.HasMany("comments", "comments", "post_id")}, []string{"p1"}, reg)
	mustNoErr(t, err)
	if comments, _ := got["p1"]["comments"].([]map[string]any); len(comments) != 1 || comments[0]["legacy_secret"] != nil {
		t.Fatalf("v1 comments = %v", comments)
	}
}

func TestEagerLoadFailsOnUnresolvedTarget(t *testing.T) {
	conn, _, reg := versionedComments(t)
	posts := entity.Define("posts", entity.EntityConfig{}.WithTimestamps(false))
	_, err := EagerLoad(context.Background(), conn, posts, []entity.Relation{entity.HasMany("comments", "comments", "post_id")}, []string{"p1"}, reg)
	mustErr(t, err)
}

func TestEagerLoadFailsOnNilTarget(t *testing.T) {
	conn, _, _ := versionedComments(t)
	posts := entity.Define("posts", entity.EntityConfig{}.WithTimestamps(false))
	_, err := EagerLoad(context.Background(), conn, posts, []entity.Relation{entity.HasMany("comments", "comments", "post_id")}, []string{"p1"}, nilTargetRegistry{})
	mustErr(t, err)
}

func TestEagerLoadDropsUndeclaredColumns(t *testing.T) {
	conn := openTestDB(t,
		`CREATE TABLE people (id TEXT PRIMARY KEY, name TEXT, ssn TEXT, folder_id TEXT)`,
		`CREATE TABLE notes (id TEXT PRIMARY KEY, person_id TEXT)`,
		`CREATE TABLE note_people (note_id TEXT, person_id TEXT)`)
	seedRows(t, conn, "people", []map[string]any{{"id": "u1", "name": "alice", "ssn": "SSN-123", "folder_id": "n1"}})
	seedRows(t, conn, "notes", []map[string]any{{"id": "n1", "person_id": "u1"}})
	seedRows(t, conn, "note_people", []map[string]any{{"note_id": "n1", "person_id": "u1"}})
	people := entity.Define("people", entity.EntityConfig{Fields: []schema.Field{strField("name")}}.WithTimestamps(false))
	notes := entity.Define("notes", entity.EntityConfig{Fields: []schema.Field{strField("person_id")}}.WithTimestamps(false))
	linked := entity.ManyToMany("linked", "people", "note_people", "note_id", "person_id")
	linked.ForeignKey = []string{"person_id"}
	rels := []entity.Relation{entity.BelongsTo("person", "people", "person_id"), entity.HasMany("filed", "people", "folder_id"), linked}
	got, err := EagerLoad(context.Background(), conn, notes, rels, []string{"n1"}, versionedStubRegistry{ents: []*entity.Entity{people, notes}})
	mustNoErr(t, err)
	var rows []map[string]any
	if m, ok := got["n1"]["person"].(map[string]any); ok {
		rows = append(rows, m)
	}
	for _, name := range []string{"filed", "linked"} {
		ms, _ := got["n1"][name].([]map[string]any)
		rows = append(rows, ms...)
	}
	if len(rows) != 3 {
		t.Fatalf("loaded %d rows, want 3: %v", len(rows), got["n1"])
	}
	for _, row := range rows {
		if row["name"] != "alice" || row["id"] != "u1" || row["ssn"] != nil || row["folder_id"] != nil {
			t.Errorf("bad eager row: %v", row)
		}
	}
}

func budgetHandler(t *testing.T, rows int) *CrudHandler {
	t.Helper()
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		makeEntityConfig("bg_nodes", "bg_nodes", "", []schema.Field{strField("parent"), strField("label")}, func(c *entity.EntityConfig) {
			c.Relations = []entity.Relation{entity.BelongsTo("up", "bg_nodes", "parent"), entity.HasMany("down", "bg_nodes", "parent")}
		}),
	}, `CREATE TABLE bg_nodes (id TEXT PRIMARY KEY, parent TEXT, label TEXT)`)
	seed := []map[string]any{{"id": "root", "parent": "root", "label": "root"}}
	for i := range rows {
		seed = append(seed, map[string]any{"id": fmt.Sprintf("n%03d", i), "parent": "root", "label": "leaf"})
	}
	seedRows(t, conn, "bg_nodes", seed)
	return hs["bg_nodes"]
}

func TestIncludeDepthBudget(t *testing.T) {
	ch := budgetHandler(t, 20)
	for _, tc := range []struct {
		name, include string
		h             *CrudHandler
	}{
		{"over-deep", "up.down.up.down.up", ch},
		{"cyclic", strings.TrimSuffix(strings.Repeat("up.down.", 6), "."), ch},
		{"over budget", "up.down.up.down", budgetHandler(t, 60)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantStatus(t, doHTTP(t, tc.h.List(), http.MethodGet, "/bg_nodes?include="+tc.include, nil, asUser("u1")), http.StatusBadRequest)
		})
	}
	t.Run("legitimate two-level", func(t *testing.T) {
		rec := doHTTP(t, ch.List(), http.MethodGet, "/bg_nodes?include=up.down", nil, asUser("u1"))
		wantStatus(t, rec, http.StatusOK)
		if !strings.Contains(rec.Body.String(), `"up"`) {
			t.Errorf("missing up relation: %s", rec.Body.String())
		}
	})
}

func TestIncludeSharedSubtreeNotRecopied(t *testing.T) {
	rec := doHTTP(t, budgetHandler(t, 20).List(), http.MethodGet, "/bg_nodes?include=up.down.up.down", nil, asUser("u1"))
	if rec.Code != http.StatusOK && rec.Code != http.StatusBadRequest {
		t.Fatalf("unexpected status %d (len %d)", rec.Code, rec.Body.Len())
	}
	if rec.Body.Len() > 512<<10 {
		t.Errorf("SECURITY: [dos] produced %d bytes > 512KiB", rec.Body.Len())
	}
}

func TestIncludeBudgetAccounting(t *testing.T) {
	var nilBudget *includeBudget
	mustNoErr(t, nilBudget.spend(1_000_000))
	b := &includeBudget{remaining: 3}
	mustNoErr(t, b.spend(2))
	mustNoErr(t, b.spend(1))
	if err := b.spend(1); !errors.Is(err, errIncludeBudget) {
		t.Errorf("spend past zero = %v, want errIncludeBudget", err)
	}
	if err := (&includeBudget{remaining: 3}).spend(9); !errors.Is(err, errIncludeBudget) {
		t.Errorf("oversized charge = %v, want errIncludeBudget", err)
	}
}

func TestIncludeErrorStatusSplit(t *testing.T) {
	rr := httptest.NewRecorder()
	writeIncludeError(rr, httptest.NewRequest(http.MethodGet, "/", nil), "list", errIncludeBudget)
	wantStatus(t, rr, http.StatusBadRequest)
	if !strings.Contains(rr.Body.String(), "narrow the include") {
		t.Errorf("budget 400 body = %s", rr.Body.String())
	}
	rr = httptest.NewRecorder()
	writeIncludeError(rr, httptest.NewRequest(http.MethodGet, "/", nil), "list", errors.New("some sql driver failure"))
	wantStatus(t, rr, http.StatusInternalServerError)
	if strings.Contains(rr.Body.String(), "sql driver") {
		t.Errorf("server fault leaked detail: %s", rr.Body.String())
	}
}

func TestDeepConvertMapShapes(t *testing.T) {
	ch := NewCrudHandler(entity.Define("dc", entity.EntityConfig{Name: "dc", Table: "dc", Fields: []schema.Field{strField("x")}}), nil).WithJSONCase(CaseCamel)
	shared := map[string]any{"inner_key": "v"}
	in := map[string]any{"list_field": []any{map[string]any{"nested_key": 1}, "scalar", nil}, "slice_field": []map[string]any{shared}, "shared_again": shared}
	out, n, err := ch.deepConvertMap(in, nil, map[uintptr]*convertedSubtree{}, newIncludeBudget())
	mustNoErr(t, err)
	got := out.(map[string]any)
	arr, _ := got["listField"].([]any)
	if len(arr) != 3 || arr[0].(map[string]any)["nestedKey"] == nil || arr[1] != "scalar" || arr[2] != nil {
		t.Errorf("bad listField: %v", got)
	}
	if got["sharedAgain"].(map[string]any)["innerKey"] != "v" || n < 3 {
		t.Errorf("bad memoised subtree: n=%d got=%v", n, got)
	}
}

func TestIncludeMentionCountBounded(t *testing.T) {
	ch := budgetHandler(t, 2)
	counter := &countingExecutor{DBExecutor: ch.DB}
	ch.DB = counter
	parts := make([]string, 512)
	for i := range parts {
		parts[i] = fmt.Sprintf("up(label_gt=%d)", i+1)
	}
	inc := strings.Join(parts, ",")
	for _, tc := range []struct {
		name, path string
		h          http.HandlerFunc
		opts       []reqOpt
	}{
		{"list", "/bg_nodes?include=" + inc, ch.List(), []reqOpt{asUser("u1")}},
		{"get", "/bg_nodes/root?include=" + inc, ch.Get(), []reqOpt{asUser("u1"), withPathID("root")}},
		{"cursor_list", "/bg_nodes?cursor=&include=" + inc, ch.List(), []reqOpt{asUser("u1")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := counter.queries.Load()
			rec := doHTTP(t, tc.h, http.MethodGet, tc.path, nil, tc.opts...)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("SECURITY: [dos] %d after %d queries, want 400", rec.Code, counter.queries.Load()-before)
			}
		})
	}
	wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/bg_nodes?include=up(label_gt=0),up(label_gt=1)", nil, asUser("u1")), http.StatusOK)
}

func hiddenRelationWorld(t *testing.T, conn *sql.DB) (users, notes *CrudHandler) {
	t.Helper()
	mustExec(t, conn, `CREATE TABLE zusers (id TEXT PRIMARY KEY, email TEXT)`)
	mustExec(t, conn, `CREATE TABLE znotes (id TEXT PRIMARY KEY, body TEXT, secret_owner_ref TEXT, covert_editor_id TEXT, author_id TEXT)`)
	pub := &entity.ExposureConfig{Public: true}
	userEnt := entity.Define("zusers", entity.EntityConfig{
		Fields: []schema.Field{strField("id"), strField("email")}, Relations: []entity.Relation{entity.HasMany("notes", "znotes", "author_id")}, Exposure: pub,
	}.WithTimestamps(false))
	noteEnt := entity.Define("znotes", entity.EntityConfig{
		Fields: []schema.Field{
			strField("id"), strField("body"),
			{Name: "secret_owner_ref", Type: schema.Relation, To: "zusers", Hidden: true},
			{Name: "covert_editor_id", Type: schema.String, Hidden: true},
			{Name: "author_id", Type: schema.Relation, To: "zusers"},
		},
		Relations: []entity.Relation{entity.BelongsTo("covert_editor", "zusers", "covert_editor_id")}, Exposure: pub,
	}.WithTimestamps(false))
	users, notes = cascadeHandler(conn, CaseSnake, userEnt, noteEnt), cascadeHandler(conn, CaseSnake, noteEnt, userEnt)
	pgSeed(t, conn, "zusers", []map[string]any{{"id": "u-owner", "email": "owner-secret@x"}, {"id": "u-author", "email": "author@x"}})
	pgSeed(t, conn, "znotes", []map[string]any{{"id": "n1", "body": "b", "secret_owner_ref": "u-owner", "covert_editor_id": "u-owner", "author_id": "u-author"}})
	return users, notes
}

func normUnknownResp(code int, body, name string) string {
	return http.StatusText(code) + " " + strings.ReplaceAll(body, name, "NAME")
}

func TestHiddenRelationIsNotIncludable(t *testing.T) {
	eachDialect(t, func(t *testing.T, conn *sql.DB) {
		users, notes := hiddenRelationWorld(t, conn)
		checkHiddenRelSurfaces(t, users, notes)
		checkHiddenRelHintsAndVisible(t, notes)
	})
}

func checkHiddenRelSurfaces(t *testing.T, users, notes *CrudHandler) {
	t.Helper()
	getNote := func(target string) (int, string) {
		rec := doHTTP(t, notes.Get(), http.MethodGet, target, nil, withPathID("n1"))
		return rec.Code, rec.Body.String()
	}
	c, b := listBody(t, notes, "/znotes?include=nosuchrel")
	wantList := normUnknownResp(c, b, "nosuchrel")
	c, b = getNote("/znotes/n1?include=nosuchrel")
	wantGet := normUnknownResp(c, b, "nosuchrel")
	c, b = listBody(t, notes, "/znotes?include=nosuchrel(email=owner-secret@x)")
	wantScoped := normUnknownResp(c, b, "nosuchrel")
	c, b = listBody(t, notes, "/znotes?nosuchrel.email=owner-secret@x")
	wantNested := normUnknownResp(c, b, "nosuchrel")
	if c != http.StatusBadRequest {
		t.Fatalf("premise: unknown nested-filter answered %d: %s", c, b)
	}
	for _, rel := range []string{"secret_owner_ref", "covert_editor"} {
		for _, tc := range []struct{ target, want string }{
			{"/znotes?include=" + rel, wantList}, {"/znotes?include=" + rel + "&cursor=", wantList},
			{"/znotes?include=" + rel + "(email=owner-secret@x)", wantScoped}, {"/znotes?" + rel + ".email=owner-secret@x", wantNested},
		} {
			code, body := listBody(t, notes, tc.target)
			if got := normUnknownResp(code, body, rel); got != tc.want {
				t.Errorf("GET %s = %s, want %s", tc.target, got, tc.want)
			}
		}
		if code, body := getNote("/znotes/n1?include=" + rel); normUnknownResp(code, body, rel) != wantGet {
			t.Errorf("GET /znotes/n1?include=%s mismatch", rel)
		}
		if code, body := listBody(t, users, "/zusers?include=notes."+rel); code != http.StatusBadRequest || strings.Contains(body, "owner-secret") {
			t.Errorf("GET /zusers?include=notes.%s = %d %s", rel, code, body)
		}
		checkHiddenRelInProcess(t, notes, rel)
	}
}

func checkHiddenRelInProcess(t *testing.T, notes *CrudHandler, rel string) {
	t.Helper()
	ctx := context.Background()
	_, err := notes.GetOne(ctx, "n1", []string{rel})
	mustErr(t, err)
	_, err = notes.ListAll(ctx, ListOptions{Includes: []string{rel}})
	mustErr(t, err)
	type note struct {
		ID string `json:"id"`
	}
	_, err = NewTypedQuery[note](notes).Include(rel).Find(ctx)
	mustErr(t, err)
}

func checkHiddenRelHintsAndVisible(t *testing.T, notes *CrudHandler) {
	t.Helper()
	for _, guess := range []string{"zusers", "zuser", "secret_owner", "covert_editor_id"} {
		if _, body := listBody(t, notes, "/znotes?include="+guess); strings.Contains(body, "secret_owner_ref") || strings.Contains(body, `covert_editor\"`) || strings.Contains(body, `"covert_editor"`) {
			t.Errorf("?include=%s hinted at hidden relation: %s", guess, body)
		}
	}
	code, body := listBody(t, notes, "/znotes?include=author_id")
	if code != http.StatusOK || !strings.Contains(body, "author@x") || strings.Contains(body, "owner-secret") || strings.Contains(body, "u-owner") {
		t.Fatalf("?include=author_id = %d %s", code, body)
	}
}

func TestLLMMDNamesNoHiddenRelation(t *testing.T) {
	_, notes := hiddenRelationWorld(t, openTestDB(t))
	doc := EntityLLMMD(notes.Entity)
	if !strings.Contains(doc, "`author_id`") || strings.Contains(doc, "secret_owner_ref") || strings.Contains(doc, "covert_editor") {
		t.Fatalf("unexpected llm.md:\n%s", doc)
	}
}

const maskedFKStored = "ACCT-STORED"

func lastFour(v any) any {
	s, ok := v.(string)
	if !ok {
		return v
	}
	return "****" + s[max(len(s)-4, 0):]
}

type maskedFKFixture struct {
	r        *router.Router
	accounts *CrudHandler
	payments *CrudHandler
}

func (f *maskedFKFixture) serve(t *testing.T, method, target, body string) (int, string) {
	rec := doRouter(t, f.r, method, target, body)
	return rec.Code, rec.Body.String()
}

func maskedFKHookRegistry() *hook.HookRegistry {
	hooks := hook.NewHookRegistry()
	maskRow := func(row map[string]any) {
		for _, k := range []string{"account_id", "payer_ref"} {
			if v, ok := row[k]; ok && v != nil {
				row[k] = lastFour(v)
			}
		}
	}
	hooks.RegisterHook(hook.AfterGet, func(_ context.Context, d any) error { maskRow(d.(*hook.GetPayload).Result); return nil })
	hooks.RegisterHook(hook.AfterList, func(_ context.Context, d any) error {
		for _, row := range d.(*hook.ListPayload).Results {
			maskRow(row)
		}
		return nil
	})
	return hooks
}

func maskedFKWorld(t *testing.T, mode string) *maskedFKFixture {
	t.Helper()
	conn := openTestDB(t,
		`CREATE TABLE accounts (id TEXT PRIMARY KEY, label TEXT)`,
		`CREATE TABLE ledgers (id TEXT PRIMARY KEY, label TEXT)`,
		`CREATE TABLE payments (id TEXT PRIMARY KEY, account_id TEXT, payer_ref TEXT, ledger_id TEXT, memo TEXT)`)
	pub := &entity.ExposureConfig{Public: true}
	accountID := strField("account_id")
	payerRef := schema.Field{Name: "payer_ref", Type: schema.Relation, To: "accounts"}
	hooks := hook.NewHookRegistry()
	if mode == "mask" {
		mask := func(_ context.Context, v any) any { return lastFour(v) }
		accountID.Mask, payerRef.Mask = mask, mask
	} else {
		accountID.NoQuery, payerRef.NoQuery = true, true
		hooks = maskedFKHookRegistry()
	}
	accounts := entity.Define("accounts", entity.EntityConfig{Fields: []schema.Field{strField("id"), strField("label")}, Relations: []entity.Relation{entity.HasMany("payments", "payments", "account_id")}, Exposure: pub}.WithTimestamps(false))
	ledgers := entity.Define("ledgers", entity.EntityConfig{Fields: []schema.Field{strField("id"), strField("label")}, Exposure: pub}.WithTimestamps(false))
	payments := entity.Define("payments", entity.EntityConfig{
		Fields:    []schema.Field{strField("id"), accountID, payerRef, {Name: "ledger_id", Type: schema.Relation, To: "ledgers"}, strField("memo")},
		Relations: []entity.Relation{entity.BelongsTo("account", "accounts", "account_id").WithCascadeWrite(true)}, Exposure: pub,
	}.WithTimestamps(false))
	reg := stubRegistry{byName: map[string]*entity.Entity{"accounts": accounts, "ledgers": ledgers, "payments": payments}}
	f := &maskedFKFixture{r: router.New()}
	mount := func(e *entity.Entity) *CrudHandler {
		e.SetDB(conn)
		ch := NewCrudHandler(e, conn).WithJSONCase(CaseSnake)
		ch.Registry = reg
		ch.ChildHooks = func(name string) *hook.HookRegistry {
			if name == "payments" {
				return hooks
			}
			return nil
		}
		RegisterCrudRoutes(f.r, ch, "/"+e.GetName())
		return ch
	}
	f.accounts, _, f.payments = mount(accounts), mount(ledgers), mount(payments)
	f.payments.Hooks = hooks
	seedRows(t, conn, "accounts", []map[string]any{{"id": "ACCT-STORED-0001", "label": "first"}, {"id": "ACCT-STORED-0002", "label": "second"}})
	seedRows(t, conn, "ledgers", []map[string]any{{"id": "LEDGER-1", "label": "ledger"}})
	seedRows(t, conn, "payments", []map[string]any{
		{"id": "p1", "account_id": "ACCT-STORED-0001", "payer_ref": "ACCT-STORED-0001", "ledger_id": "LEDGER-1", "memo": "one"},
		{"id": "p2", "account_id": "ACCT-STORED-0002", "payer_ref": "ACCT-STORED-0002", "ledger_id": "LEDGER-1", "memo": "two"},
	})
	return f
}

func eachMaskedFKMode(t *testing.T, fn func(t *testing.T, f *maskedFKFixture)) {
	for _, mode := range []string{"mask", "hooks"} {
		t.Run(mode, func(t *testing.T) { fn(t, maskedFKWorld(t, mode)) })
	}
}

func TestMaskedForeignKeyRelationIsNotIncludable(t *testing.T) {
	eachMaskedFKMode(t, func(t *testing.T, f *maskedFKFixture) {
		checkMaskedFKHTTP(t, f)
		checkMaskedFKInProcess(t, f)
		checkMaskedFKVisible(t, f)
	})
}

func checkMaskedFKHTTP(t *testing.T, f *maskedFKFixture) {
	t.Helper()
	if code, body := f.serve(t, http.MethodGet, "/payments/p1", ""); code != http.StatusOK || !strings.Contains(body, `"account_id":"****0001"`) || !strings.Contains(body, `"payer_ref":"****0001"`) || strings.Contains(body, maskedFKStored) {
		t.Fatalf("control /payments/p1 = %d %s", code, body)
	}
	if code, body := f.serve(t, http.MethodGet, "/payments?account_id=ACCT-STORED-0001", ""); code != http.StatusBadRequest || !strings.Contains(body, "not_filterable") {
		t.Fatalf("control ?account_id= = %d %s", code, body)
	}
	unknown := func(target, name string) string {
		code, body := f.serve(t, http.MethodGet, strings.ReplaceAll(target, "REL", name), "")
		return http.StatusText(code) + " " + strings.ReplaceAll(body, name, "REL")
	}
	for _, target := range []string{
		"/payments/p1?include=REL", "/payments?include=REL", "/payments?cursor=&include=REL", "/payments?stream=true&include=REL",
		"/payments?include=REL(id=ACCT-STORED-0001)", "/payments?include=REL(label=first)", "/accounts?include=payments.REL",
		"/payments?REL.id=ACCT-STORED-0001", "/payments?REL.id_like=STORED-0001", "/payments?REL.id[like]=STORED-0001",
		"/payments?REL.label=first", "/accounts?payments.REL.label=first",
	} {
		want := unknown(target, "nosuchrel")
		if !strings.HasPrefix(want, "Bad Request ") {
			t.Fatalf("premise: GET %s = %s", target, want)
		}
		for _, rel := range []string{"account", "payer_ref"} {
			if got := unknown(target, rel); got != want {
				t.Errorf("SECURITY: GET %s = %s, want %s", strings.ReplaceAll(target, "REL", rel), got, want)
			}
		}
	}
}

func checkMaskedFKInProcess(t *testing.T, f *maskedFKFixture) {
	t.Helper()
	type payment struct {
		ID string `json:"id"`
	}
	for _, ctx := range []context.Context{context.Background(), crudReadHooksCtx()} {
		for _, rel := range []string{"account", "payer_ref"} {
			nested := []NestedFilter{{Relation: rel, Field: "id", Op: filter.OpEq, Value: "ACCT-STORED-0001"}}
			_, e1 := f.payments.GetOne(ctx, "p1", []string{rel})
			_, e2 := f.payments.ListAll(ctx, ListOptions{Includes: []string{rel}})
			_, e3 := f.payments.ListAll(ctx, ListOptions{NestedFilters: nested})
			_, e4 := f.payments.CountAll(ctx, ListOptions{NestedFilters: nested})
			_, e5 := NewTypedQuery[payment](f.payments).Include(rel).Find(ctx)
			for _, err := range []error{e1, e2, e3, e4, e5} {
				mustErr(t, err)
			}
		}
	}
}

func checkMaskedFKVisible(t *testing.T, f *maskedFKFixture) {
	t.Helper()
	for _, guess := range []string{"accounts", "account_id", "payer"} {
		if _, body := f.serve(t, http.MethodGet, "/payments?include="+guess, ""); strings.Contains(body, `"account"`) || strings.Contains(body, `account\"`) || strings.Contains(body, "payer_ref") {
			t.Errorf("?include=%s hinted masked relation: %s", guess, body)
		}
	}
	if code, body := f.serve(t, http.MethodGet, "/payments?include=ledger_id", ""); code != http.StatusOK || !strings.Contains(body, `"label":"ledger"`) || strings.Contains(body, maskedFKStored) {
		t.Errorf("ledger_id include = %d %s", code, body)
	}
	if code, body := f.serve(t, http.MethodGet, "/accounts/ACCT-STORED-0002?include=payments", ""); code != http.StatusOK || !strings.Contains(body, `"memo":"two"`) || !strings.Contains(body, `"account_id":"****0002"`) {
		t.Errorf("accounts payments include = %d %s", code, body)
	}
}

func checkMaskedFKCascadeRefused(t *testing.T, f *maskedFKFixture, conn *sql.DB) {
	t.Helper()
	for _, c := range []struct{ method, target, body string }{
		{http.MethodPost, "/payments", `{"id":"p9","memo":"new","account":{"id":"ACCT-NEW-0009","label":"made"}}`},
		{http.MethodPatch, "/payments/p1", `{"memo":"moved","account":{"id":"ACCT-STORED-0001","label":"renamed"}}`},
		{http.MethodPut, "/payments/p1", `{"memo":"moved","account":{"label":"renamed"}}`},
	} {
		code, body := f.serve(t, c.method, c.target, c.body)
		if code != http.StatusBadRequest || !strings.Contains(body, "cascade_relation_hidden") || strings.Contains(body, maskedFKStored) {
			t.Errorf("SECURITY: %s %s = %d %s", c.method, c.target, code, body)
		}
		if rowCount(t, conn, "accounts") != 2 || rowCount(t, conn, "payments") != 2 || queryVal[string](t, conn, `SELECT label FROM accounts WHERE id = 'ACCT-STORED-0001'`) != "first" {
			t.Errorf("refused %s mutated rows", c.method)
		}
	}
}

func TestCascadeRefusesMaskedForeignKeyRelation(t *testing.T) {
	eachMaskedFKMode(t, func(t *testing.T, f *maskedFKFixture) {
		conn := f.payments.DB.(*sql.DB)
		checkMaskedFKCascadeRefused(t, f, conn)
		if _, body := f.serve(t, http.MethodGet, "/payments/p1", ""); !strings.Contains(body, `"memo":"one"`) {
			t.Errorf("refused write changed payment: %s", body)
		}
		if code, body := f.serve(t, http.MethodPatch, "/payments/p1", `{"account_id":"ACCT-STORED-0002"}`); code != http.StatusOK || !strings.Contains(body, `"account_id":"****0002"`) || strings.Contains(body, maskedFKStored) {
			t.Errorf("PATCH account_id = %d %s", code, body)
		}
		_, err := f.payments.CreateOne(WithServerWrites(context.Background()), map[string]any{"id": "p8", "memo": "server", "account": map[string]any{"id": "ACCT-NEW-0008", "label": "server"}})
		mustNoErr(t, err)
		if rowCount(t, conn, "accounts") != 3 || rowCount(t, conn, "payments") != 3 {
			t.Errorf("server write counts mismatch")
		}
	})
}

func TestLLMMDNamesNoMaskedForeignKeyRelation(t *testing.T) {
	eachMaskedFKMode(t, func(t *testing.T, f *maskedFKFixture) {
		doc := EntityLLMMD(f.payments.Entity)
		if !strings.Contains(doc, "`accountId`") || !strings.Contains(doc, "`payerRef`") {
			t.Fatalf("llm.md lost masked fields:\n%s", doc)
		}
		_, includes, ok := strings.Cut(doc, "## Includes")
		if !ok {
			t.Fatalf("llm.md missing Includes:\n%s", doc)
		}
		includes, _, _ = strings.Cut(includes, "\n## ")
		if !strings.Contains(includes, "| `ledger_id` |") || strings.Contains(includes, "account") || strings.Contains(includes, "payer") {
			t.Errorf("bad llm.md Includes:\n%s", includes)
		}
	})
}

func seededOwnerPostsComments(t *testing.T) *CrudHandler {
	t.Helper()
	hs, _, conn := postsCommentsWorld(t, []entity.Relation{entity.HasMany("comments", "comments", "post_id")}, nil)
	seedRows(t, conn, "posts", []map[string]any{{"id": "p1", "user_id": "alice", "title": "alice post"}})
	seedRows(t, conn, "comments", []map[string]any{
		{"id": "c-alice", "user_id": "alice", "post_id": "p1", "body": "alice comment"},
		{"id": "c-bob", "user_id": "bob", "post_id": "p1", "body": "bob secret"},
	})
	return hs["posts"]
}

func TestInclude_RelatedTableOwnerScope(t *testing.T) {
	rec := doHTTP(t, seededOwnerPostsComments(t).List(), http.MethodGet, "/posts?include=comments", nil, asUser("alice"))
	wantStatus(t, rec, http.StatusOK)
	if body := rec.Body.String(); strings.Contains(body, "bob secret") || !strings.Contains(body, "alice comment") {
		t.Errorf("SECURITY: [idor] unexpected owner-scoped include: %s", body)
	}
}

func TestInclude_ScopedFilterCannotBypassOwnerScope(t *testing.T) {
	rec := doHTTP(t, seededOwnerPostsComments(t).List(), http.MethodGet, "/posts?include=comments(user_id=bob)", nil, asUser("alice"))
	wantStatus(t, rec, http.StatusOK)
	if strings.Contains(rec.Body.String(), "bob secret") {
		t.Errorf("SECURITY: [idor] scoped filter bypassed owner scope: %s", rec.Body.String())
	}
}

func TestInclude_RelatedHiddenFieldNotLeaked(t *testing.T) {
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		makeEntityConfig("rf_posts", "rf_posts", "user_id", []schema.Field{strField("user_id", true), strField("author_id"), strField("title")},
			func(c *entity.EntityConfig) {
				c.Relations = []entity.Relation{{Name: "author", Type: entity.RelManyToOne, Entity: "rf_users", ForeignKey: []string{"author_id"}}}
			}),
		makeEntityConfig("rf_users", "rf_users", "", []schema.Field{strField("name"), {Name: "password_hash", Type: schema.String, Hidden: true}}),
	}, `CREATE TABLE rf_posts (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, author_id TEXT, title TEXT)`,
		`CREATE TABLE rf_users (id TEXT PRIMARY KEY, name TEXT, password_hash TEXT)`)
	seedRows(t, conn, "rf_users", []map[string]any{{"id": "u1", "name": "alice", "password_hash": "super_secret_hash"}})
	seedRows(t, conn, "rf_posts", []map[string]any{{"id": "p1", "user_id": "alice", "author_id": "u1", "title": "alice post"}})
	rec := doHTTP(t, hs["rf_posts"].List(), http.MethodGet, "/rf_posts?include=author", nil, asUser("alice"))
	wantStatus(t, rec, http.StatusOK)
	if body := rec.Body.String(); strings.Contains(body, "super_secret_hash") || !strings.Contains(body, "alice post") || !strings.Contains(body, `"author"`) {
		t.Errorf("SECURITY: [disclosure] body=%s", body)
	}
}

func TestIncludeUnregisteredTargetFails(t *testing.T) {
	ch, conn := newTestHandler(t, makeEntityConfig("ur_posts", "ur_posts", "user_id",
		[]schema.Field{strField("user_id", true), strField("author_id"), strField("title")},
		func(c *entity.EntityConfig) {
			c.Relations = []entity.Relation{{Name: "author", Type: entity.RelManyToOne, Entity: "ur_users", ForeignKey: []string{"author_id"}}}
		}), `CREATE TABLE ur_posts (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, author_id TEXT, title TEXT)`,
		`CREATE TABLE ur_users (id TEXT PRIMARY KEY, name TEXT, password_hash TEXT)`)
	reg := newTestRegistry(t)
	reg.add(t, ch.Entity)
	ch.Registry = reg
	seedRows(t, conn, "ur_users", []map[string]any{{"id": "u-bob", "name": "bob", "password_hash": "bob_secret_hash"}})
	seedRows(t, conn, "ur_posts", []map[string]any{{"id": "p1", "user_id": "alice", "author_id": "u-bob", "title": "alice post"}})
	for _, s := range []struct {
		name, path string
		h          http.HandlerFunc
		opts       []reqOpt
	}{
		{"list", "/ur_posts?include=author", ch.List(), []reqOpt{asUser("alice")}},
		{"list+cursor", "/ur_posts?include=author&cursor=", ch.List(), []reqOpt{asUser("alice")}},
		{"get", "/ur_posts/p1?include=author", ch.Get(), []reqOpt{asUser("alice"), withPathID("p1")}},
	} {
		t.Run(s.name, func(t *testing.T) {
			rec := doHTTP(t, s.h, http.MethodGet, s.path, nil, s.opts...)
			if rec.Code == http.StatusOK || strings.Contains(rec.Body.String(), "bob_secret_hash") {
				t.Errorf("SECURITY: %s served unregistered target: %d %s", s.name, rec.Code, rec.Body.String())
			}
		})
	}
	_, err := ch.GetOne(withTestUserCtx("alice"), "p1", []string{"author"})
	mustErr(t, err)
	_, err = ch.ListAll(withTestUserCtx("alice"), ListOptions{Includes: []string{"author"}})
	mustErr(t, err)
}

func TestIncludeResolvesByNameNotTable(t *testing.T) {
	ch, conn := newTestHandler(t, makeEntityConfig("nt_posts", "nt_posts", "user_id",
		[]schema.Field{strField("user_id", true), strField("author_id"), strField("title")},
		func(c *entity.EntityConfig) {
			c.Relations = []entity.Relation{{Name: "author", Type: entity.RelManyToOne, Entity: "nt_users", ForeignKey: []string{"author_id"}}}
		}), `CREATE TABLE nt_posts (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, author_id TEXT, title TEXT)`,
		`CREATE TABLE nt_user_rows (id TEXT PRIMARY KEY, name TEXT, password_hash TEXT)`)
	userEnt := entity.Define("nt_users", makeEntityConfig("nt_users", "nt_user_rows", "", []schema.Field{strField("name"), {Name: "password_hash", Type: schema.String, Hidden: true}}))
	userEnt.SetDB(conn)
	reg := newTestRegistry(t)
	reg.addByName(ch.Entity)
	reg.addByName(userEnt)
	ch.Registry = reg
	seedRows(t, conn, "nt_user_rows", []map[string]any{{"id": "u1", "name": "alice", "password_hash": "name_table_secret"}})
	seedRows(t, conn, "nt_posts", []map[string]any{{"id": "p1", "user_id": "alice", "author_id": "u1", "title": "alice post"}})
	rec := doHTTP(t, ch.List(), http.MethodGet, "/nt_posts?include=author", nil, asUser("alice"))
	wantStatus(t, rec, http.StatusOK)
	if body := rec.Body.String(); strings.Contains(body, "name_table_secret") || !strings.Contains(body, `"alice"`) {
		t.Errorf("unexpected Name!=Table include: %s", body)
	}
}

func TestNestedLikeIsLiteralSubstring(t *testing.T) {
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		makeEntityConfig("nl_posts", "nl_posts", "user_id", []schema.Field{strField("user_id", true), strField("author_id"), strField("title")},
			func(c *entity.EntityConfig) {
				c.Relations = []entity.Relation{{Name: "author", Type: entity.RelManyToOne, Entity: "nl_users", ForeignKey: []string{"author_id"}}}
			}),
		makeEntityConfig("nl_users", "nl_users", "", []schema.Field{strField("name")}),
	}, `CREATE TABLE nl_posts (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, author_id TEXT, title TEXT)`,
		`CREATE TABLE nl_users (id TEXT PRIMARY KEY, name TEXT)`)
	seedRows(t, conn, "nl_users", []map[string]any{{"id": "u1", "name": "100% cotton"}, {"id": "u2", "name": "alice"}})
	seedRows(t, conn, "nl_posts", []map[string]any{
		{"id": "p1", "user_id": "alice", "author_id": "u1", "title": "literal-match"},
		{"id": "p2", "user_id": "alice", "author_id": "u2", "title": "wildcard-match"},
	})
	rec := doHTTP(t, hs["nl_posts"].List(), http.MethodGet, "/nl_posts?author.name_like=100%25", nil, asUser("alice"))
	wantStatus(t, rec, http.StatusOK)
	if body := rec.Body.String(); !strings.Contains(body, "literal-match") || strings.Contains(body, "wildcard-match") {
		t.Errorf("literal nested _like = %s", body)
	}
	rec = doHTTP(t, hs["nl_posts"].List(), http.MethodGet, "/nl_posts?author.name_like=%25", nil, asUser("alice"))
	if strings.Contains(rec.Body.String(), "wildcard-match") {
		t.Errorf("bare %% matched wildcard-match: %s", rec.Body.String())
	}
}

func tenantPostsCommentsHandler(t *testing.T, postScope *entity.ScopeConfig) *CrudHandler {
	t.Helper()
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		makeEntityConfig("posts", "posts", "", []schema.Field{strField("title")}, func(c *entity.EntityConfig) {
			c.Scope = postScope
			c.Relations = []entity.Relation{entity.HasMany("comments", "comments", "post_id")}
		}),
		scopedEntity("comments", "", true, false, strField("post_id", true), strField("body")),
	}, `CREATE TABLE posts (id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL, title TEXT)`,
		`CREATE TABLE comments (id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL, post_id TEXT NOT NULL, body TEXT)`)
	seedRows(t, conn, "posts", []map[string]any{{"id": "p1", "tenant_id": "tenant-A", "title": "a post"}})
	seedRows(t, conn, "comments", []map[string]any{
		{"id": "c-a", "tenant_id": "tenant-A", "post_id": "p1", "body": "tenant A comment"},
		{"id": "c-b", "tenant_id": "tenant-B", "post_id": "p1", "body": "tenant B secret"},
	})
	return hs["posts"]
}

func TestInclude_RelatedTableTenantScope(t *testing.T) {
	ch := tenantPostsCommentsHandler(t, &entity.ScopeConfig{MultiTenant: true})
	rec := doHTTP(t, ch.List(), http.MethodGet, "/posts?include=comments", nil, asUser("u1"), inTenant("tenant-A"))
	wantStatus(t, rec, http.StatusOK)
	if body := rec.Body.String(); strings.Contains(body, "tenant B secret") || !strings.Contains(body, "tenant A comment") {
		t.Errorf("SECURITY: [idor] tenant include = %s", body)
	}
}

func TestInclude_EmptyTenantFailsClosed(t *testing.T) {
	ch := tenantPostsCommentsHandler(t, &entity.ScopeConfig{})
	rec := doHTTP(t, ch.List(), http.MethodGet, "/posts?include=comments", nil, asUser("u1"))
	wantStatus(t, rec, http.StatusOK)
	if body := rec.Body.String(); strings.Contains(body, "tenant A comment") || strings.Contains(body, "tenant B secret") {
		t.Errorf("SECURITY: [idor] empty tenant leaked comments: %s", body)
	}
}

func softDeletedLinks() entity.EntityConfig {
	cfg := readerLinksConfig()
	cfg.Scope = &entity.ScopeConfig{SoftDelete: true}
	return cfg
}

func wantCounts(t *testing.T, what string, got map[string]int, err error, want map[string]int) {
	t.Helper()
	mustNoErr(t, err)
	if !maps.Equal(got, want) {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

func TestCountRelatedCountsOnlyReadableRows(t *testing.T) {
	f := newReaderFixture(t, scopedIssuesConfig(), softDeletedLinks())
	f.seedTracker(t)
	f.hideClosed()
	r := f.handler(f.issues).Reader(aliceT1())
	got, err := r.CountRelated("blocks", []string{"i1", "i2", "i4", "nope", ""}, ListOptions{})
	wantCounts(t, "blocks", got, err, map[string]int{"i1": 1, "i2": 1, "i4": 0, "nope": 0, "": 0})
	got, err = r.CountRelated("blocked_by", []string{"i1", "i2", "i8"}, ListOptions{})
	wantCounts(t, "blocked_by", got, err, map[string]int{"i1": 1, "i2": 1, "i8": 0})
	got, err = r.CountRelated("blocks", []string{"i1", "i8"}, ListOptions{})
	wantCounts(t, "blocks i1/i8", got, err, map[string]int{"i1": 1, "i8": 0})
	got, err = r.CountRelated("blocks", []string{"i1"}, ListOptions{Filters: []filter.ParsedFilter{{Field: "status", Op: filter.OpEq, Value: "open"}}})
	wantCounts(t, "blocks open", got, err, map[string]int{"i1": 1})
	got, err = r.CountRelated("blocks", []string{"i1"}, ListOptions{Filters: []filter.ParsedFilter{{Field: "status", Op: filter.OpEq, Value: "draft"}}})
	wantCounts(t, "blocks draft", got, err, map[string]int{"i1": 0})
	got, err = r.CountRelated("outgoing", []string{"i1", "i2", "i4"}, ListOptions{})
	wantCounts(t, "outgoing", got, err, map[string]int{"i1": 6, "i2": 1, "i4": 0})
	got, err = f.handler(f.links).Reader(aliceT1()).CountRelated("blocked", []string{"l12", "l13", "l14", "l15", "l16", "l17", "l28"}, ListOptions{})
	wantCounts(t, "blocked", got, err, map[string]int{"l12": 1, "l13": 0, "l14": 0, "l15": 0, "l16": 0, "l17": 0, "l28": 0})
}

func TestCountRelatedRunsTargetAndPivotHooks(t *testing.T) {
	f := newReaderFixture(t, readerIssuesConfig(), readerLinksConfig())
	f.seedTracker(t)
	f.hooks["issue_links"].RegisterHook(hook.BeforeList, func(_ context.Context, d any) error {
		d.(*hook.ListPayload).AddWhere("blocked_id <> $1", "i2")
		return nil
	})
	f.hooks["issues"].RegisterHook(hook.BeforeGet, func(_ context.Context, d any) error {
		d.(*hook.GetPayload).AddWhere("id <> $1", "i3")
		return nil
	})
	r := f.handler(f.issues).Reader(ctxWithUser("alice"))
	got, err := r.CountRelated("outgoing", []string{"i1"}, ListOptions{})
	wantCounts(t, "outgoing", got, err, map[string]int{"i1": 5})
	got, err = r.CountRelated("blocks", []string{"i1"}, ListOptions{})
	wantCounts(t, "blocks", got, err, map[string]int{"i1": 5})
	got, err = f.handler(f.links).Reader(ctxWithUser("alice")).CountRelated("blocked", []string{"l13", "l14"}, ListOptions{})
	wantCounts(t, "blocked", got, err, map[string]int{"l13": 0, "l14": 1})
}

func TestCountRelatedRefusesBadOptions(t *testing.T) {
	cfg := readerIssuesConfig()
	cfg.Relations = append(cfg.Relations, entity.Relation{Type: entity.RelHasMany, Name: "secret_links", Entity: "issue_links", ForeignKey: []string{"blocked_id"}, Hidden: true})
	f := newReaderFixture(t, cfg, readerLinksConfig())
	r := f.handler(f.issues).Reader(ctxWithUser("alice"))
	for name, opts := range map[string]ListOptions{
		"limit": {Limit: 1}, "offset": {Offset: 1}, "sorts": {Sorts: []filter.ParsedSort{{Field: "id"}}},
		"fields": {Fields: []string{"id"}}, "include": {Includes: []string{"blocks"}},
		"nested":  {NestedFilters: []NestedFilter{{Relation: "blocks", Field: "id", Value: "x"}}},
		"deleted": {Deleted: true}, "hidden": {Filters: []filter.ParsedFilter{{Field: "nope", Op: filter.OpEq, Value: "x"}}},
	} {
		if _, err := r.CountRelated("blocks", []string{"i1"}, opts); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for _, rel := range []string{"nope", "secret_links"} {
		if _, err := r.CountRelated(rel, []string{"i1"}, ListOptions{}); err == nil {
			t.Errorf("relation %s: accepted", rel)
		}
	}
}

func TestCountRelatedRunsOneQueryPerChunk(t *testing.T) {
	f := newReaderFixture(t, scopedIssuesConfig(), softDeletedLinks())
	f.seedTracker(t)
	f.hideClosed()
	exec := &countingExecutor{DBExecutor: f.db}
	r := f.handlerOn(f.issues, exec).Reader(aliceT1())
	_, err := r.CountRelated("blocks", []string{"i1"}, ListOptions{})
	mustNoErr(t, err)
	exec.queries.Store(0)
	got, err := r.CountRelated("blocks", []string{"i1", "i2", "i8"}, ListOptions{})
	wantCounts(t, "blocks", got, err, map[string]int{"i1": 1, "i2": 1, "i8": 0})
	if exec.queries.Load() != 1 {
		t.Errorf("three-id page ran %d queries, want 1", exec.queries.Load())
	}
	ids := make([]string, 2*relationBatchSize+10)
	for i := range ids {
		ids[i] = fmt.Sprintf("x%d", i)
	}
	ids[0], ids[len(ids)-1] = "i1", "i2"
	exec.queries.Store(0)
	got, err = r.CountRelated("blocks", ids, ListOptions{})
	mustNoErr(t, err)
	if got["i1"] != 1 || got["i2"] != 1 || len(got) != len(ids) || exec.queries.Load() != 3 {
		t.Errorf("chunked: i1=%d i2=%d len=%d queries=%d", got["i1"], got["i2"], len(got), exec.queries.Load())
	}
}

func TestReaderReadsThroughTheTransaction(t *testing.T) {
	f := newReaderFixture(t, scopedIssuesConfig(), softDeletedLinks())
	f.seedTracker(t)
	tx := beginTestTx(t, f.db)
	defer func() { _ = tx.Rollback() }()
	_, err := tx.Exec(`INSERT INTO issues (id, owner, tenant_id, status) VALUES ('i9', 'alice', 't1', 'open')`)
	mustNoErr(t, err)
	_, err = tx.Exec(`INSERT INTO issue_links (id, blocker_id, blocked_id, owner, tenant_id) VALUES ('l19', 'i1', 'i9', 'alice', 't1')`)
	mustNoErr(t, err)
	r := f.handler(f.issues).Reader(db.WithTx(aliceT1(), tx))
	_, err = r.Get("i9")
	mustNoErr(t, err)
	got, err := r.CountRelated("blocks", []string{"i1"}, ListOptions{})
	wantCounts(t, "blocks in tx", got, err, map[string]int{"i1": 3})
	mustNoErr(t, tx.Rollback())
	if _, err := f.handler(f.issues).Reader(aliceT1()).Get("i9"); !IsNotFound(err) {
		t.Errorf("Get after rollback = %v, want not found", err)
	}
}

func TestCountRelatedRefusalWrapsForbidden(t *testing.T) {
	f := newReaderFixture(t, readerIssuesConfig(), readerLinksConfig())
	if _, err := f.handler(f.issues).Reader(context.Background()).CountRelated("blocks", nil, ListOptions{}); !errors.Is(err, ErrForbidden) {
		t.Errorf("anonymous CountRelated = %v, want ErrForbidden", err)
	}
}

func selfIssuesConfig() entity.EntityConfig {
	cfg := scopedIssuesConfig()
	cfg.Fields = append(cfg.Fields, strField("parent_id"))
	cfg.Relations = append(cfg.Relations, entity.BelongsTo("parent", "issues", "parent_id"), entity.ManyToMany("twins", "issues", "issues", "id", "parent_id"))
	return cfg
}

func TestCountRelatedReachesTheOuterRowOnASelfRelation(t *testing.T) {
	f := newReaderFixture(t, selfIssuesConfig(), readerLinksConfig())
	f.exec(t, `ALTER TABLE issues ADD COLUMN parent_id TEXT`)
	f.seedTracker(t)
	f.hideClosed()
	f.exec(t, `UPDATE issues SET parent_id = CASE id WHEN 'i1' THEN 'i2' WHEN 'i2' THEN 'i3' WHEN 'i8' THEN 'i4' END`)
	r := f.handler(f.issues).Reader(aliceT1())
	got, err := r.CountRelated("parent", []string{"i1", "i2", "i8"}, ListOptions{})
	wantCounts(t, "parent", got, err, map[string]int{"i1": 1, "i2": 0, "i8": 0})
	if _, err := r.CountRelated("twins", []string{"i1"}, ListOptions{}); err == nil || !strings.Contains(err.Error(), "its own target table") {
		t.Errorf("twins through issues = %v", err)
	}
}

func countOverAwkwardTables(t *testing.T, open func(*testing.T) *sql.DB) {
	t.Run("keyword parent table", func(t *testing.T) {
		cfg := readerLinksConfig()
		cfg.Table = "order"
		f := newReaderFixtureOn(t, open(t), readerIssuesConfig(), cfg)
		f.seedTracker(t)
		f.exec(t, `ALTER TABLE issue_links RENAME TO "order"`)
		got, err := f.handler(f.links).Reader(aliceT1()).CountRelated("blocked", []string{"l12"}, ListOptions{})
		wantCounts(t, "blocked from order", got, err, map[string]int{"l12": 1})
	})
	for _, table := range []string{"gofastr_rel_parent", "issues_ref", "gofastr_ref", "GOFASTR_REF2", strings.Repeat("t", 63)} {
		t.Run("self relation on "+table, func(t *testing.T) {
			cfg := selfIssuesConfig()
			cfg.Table = table
			f := newReaderFixtureOn(t, open(t), cfg, readerLinksConfig())
			f.exec(t, `ALTER TABLE issues ADD COLUMN parent_id TEXT`)
			f.seedTracker(t)
			f.exec(t, `UPDATE issues SET parent_id = 'i2' WHERE id = 'i1'`)
			f.exec(t, `ALTER TABLE issues RENAME TO `+table)
			got, err := f.handler(f.issues).Reader(aliceT1()).CountRelated("parent", []string{"i1"}, ListOptions{})
			wantCounts(t, "parent", got, err, map[string]int{"i1": 1})
		})
	}
	t.Run("join table in another case", func(t *testing.T) {
		cfg := selfIssuesConfig()
		cfg.Relations[len(cfg.Relations)-1].Through = "ISSUES"
		f := newReaderFixtureOn(t, open(t), cfg, readerLinksConfig())
		f.exec(t, `ALTER TABLE issues ADD COLUMN parent_id TEXT`)
		f.seedTracker(t)
		if _, err := f.handler(f.issues).Reader(aliceT1()).CountRelated("twins", []string{"i1"}, ListOptions{}); err == nil || !strings.Contains(err.Error(), "its own target table") {
			t.Errorf("twins through ISSUES = %v", err)
		}
	})
}

func TestCountRelatedSurvivesAwkwardTableNames(t *testing.T) {
	countOverAwkwardTables(t, func(t *testing.T) *sql.DB { return sqltest.OpenMemory(t) })
}
