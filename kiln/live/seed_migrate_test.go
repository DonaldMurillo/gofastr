package live_test

import (
	"database/sql"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/kiln/db"
	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/live"
	"github.com/DonaldMurillo/gofastr/kiln/protocol"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

func libraryWorld(t *testing.T, tools *protocol.Tools) {
	t.Helper()
	for _, e := range []*world.Entity{
		{Name: "authors", Fields: []world.Field{{Name: "name", Type: "string"}, {Name: "handle", Type: "string", Required: true, Unique: true}}},
		{Name: "books", Fields: []world.Field{{Name: "title", Type: "string"}, {Name: "isbn", Type: "string", Required: true, Unique: true}, {Name: "author_id", Type: "uuid"}},
			Relations: []world.Relation{{Name: "author", Type: "belongs_to", Entity: "authors", ForeignKey: "author_id"}}},
	} {
		mustOK(t, "add_entity "+e.Name, tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: e}))
	}
	for _, s := range []*world.Seed{
		{Entity: "authors", Rows: []map[string]any{{"id": "a1", "name": "ada", "handle": "@ada"}}},
		{Entity: "books", Rows: []map[string]any{{"id": "b1", "title": "notes", "isbn": "1", "author_id": "a1"}}},
	} {
		mustOK(t, "add_seed "+s.Entity, tools.AddSeed(t.Context(), protocol.AddSeedArgs{Seed: s}))
	}
}

func linkedWorld(t *testing.T, tools *protocol.Tools) {
	t.Helper()
	for _, e := range []*world.Entity{
		{Name: "authors", Fields: []world.Field{{Name: "name", Type: "string"}}},
		{Name: "books", Fields: []world.Field{{Name: "title", Type: "string"}, {Name: "author_id", Type: "uuid"}},
			Relations: []world.Relation{{Name: "author", Type: "belongs_to", Entity: "authors", ForeignKey: "author_id"}}},
	} {
		mustOK(t, "add_entity "+e.Name, tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: e}))
	}
	for _, s := range []*world.Seed{
		{Entity: "authors", Rows: []map[string]any{{"id": "a1", "name": "ada"}}},
		{Entity: "books", Rows: []map[string]any{{"title": "notes", "author_id": "a1"}}},
	} {
		mustOK(t, "add_seed "+s.Entity, tools.AddSeed(t.Context(), protocol.AddSeedArgs{Seed: s}))
	}
}

func seedFixture(t *testing.T) (*protocol.Tools, *sql.DB) {
	t.Helper()
	l, d := newTestLive(t, journal.NewMemory())
	tools := protocol.New(l)
	mustOK(t, "add_entity", tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: &world.Entity{
		Name:   "posts",
		Fields: []world.Field{{Name: "title", Type: "string", Unique: true}, {Name: "body", Type: "string"}},
	}}))
	if _, err := d.Exec(`INSERT INTO posts (id, title) VALUES ('crud-1', 'kept')`); err != nil {
		t.Fatalf("crud row: %v", err)
	}
	return tools, d
}

// --- Auto-migration & field drops ---

func TestLiveAutoMigratesOnEntityAdd(t *testing.T) {
	tools, _ := oneConnLive(t)
	applyEdit(t, tools.Live(), "1", journal.OpAddEntity, journal.AddEntityPayload{Entity: &world.Entity{
		Name: "posts", Fields: []world.Field{{Name: "title", Type: "string", Required: true}},
	}})
	rec := httptest.NewRecorder()
	tools.Live().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/posts", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %q", rec.Code, rec.Body.String())
	}
}

func TestLiveAddsFieldColumn(t *testing.T) {
	tools, d := oneConnLive(t)
	applyEdit(t, tools.Live(), "1", journal.OpAddEntity, journal.AddEntityPayload{Entity: &world.Entity{
		Name: "posts", Fields: []world.Field{{Name: "title", Type: "string", Required: true}},
	}})
	applyEdit(t, tools.Live(), "2", journal.OpAddField, journal.AddFieldPayload{Entity: "posts", Field: world.Field{Name: "body", Type: "text"}})
	if cols := columnsOf(t, d, "posts"); !slices.Contains(cols, "body") {
		t.Errorf("expected body column, got %v", cols)
	}
}

func TestLiveStartsWithoutEntitiesIsHealthy(t *testing.T) {
	tools, _ := oneConnLive(t)
	rec := httptest.NewRecorder()
	tools.Live().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("expected 404 with no entities, got %d body=%q", rec.Code, rec.Body.String())
	}
}

func TestDeleteRequiredFieldFreesCreates(t *testing.T) {
	tools, d := oneConnLive(t)
	mustOK(t, "add_entity", tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: &world.Entity{
		Name: "posts", Fields: []world.Field{{Name: "title", Type: "string", Required: true}, {Name: "body", Type: "string", Required: true}},
	}}))
	mustOK(t, "add_seed", tools.AddSeed(t.Context(), protocol.AddSeedArgs{Seed: &world.Seed{
		Entity: "posts", Rows: []map[string]any{{"id": "p1", "title": "a", "body": "b"}},
	}}))
	approve(t, tools, "p1", "delete_field", "posts.body")
	mustOK(t, "delete_field", tools.DeleteField(t.Context(), protocol.DeleteFieldArgs{Entity: "posts", Field: "body", PlanID: "p1"}))
	if slices.Contains(columnsOf(t, d, "posts"), "body") {
		t.Error("deleted field column remained")
	}
	if _, err := d.Exec(`INSERT INTO posts (id, title) VALUES ('p2', 't')`); err != nil {
		t.Fatalf("create after delete_field: %v", err)
	}
	if n := count(t, d, `SELECT count(*) FROM posts WHERE id = 'p1' AND title = 'a'`); n != 1 {
		t.Error("pre-delete row lost")
	}
	checkConnRestored(t, d)
}

func TestDeleteUniqueFieldRebuildsTable(t *testing.T) {
	for _, tc := range []struct {
		name, entity, field, create, kept, keyed, keyedWhat, orphan string
	}{
		{
			"parent", "authors", "handle",
			`INSERT INTO authors (id, name) VALUES ('a2', 'bo')`,
			`SELECT count(*) FROM authors WHERE id = 'a1' AND name = 'ada'`,
			`SELECT count(*) FROM pragma_foreign_key_list('books') WHERE "table" = 'authors'`, "foreign keys to authors",
			`INSERT INTO books (id, title, isbn, author_id) VALUES ('b2', 'x', '2', 'nobody')`,
		},
		{
			"child", "books", "isbn",
			`INSERT INTO books (id, title, author_id) VALUES ('b2', 'x', 'a1')`,
			`SELECT count(*) FROM books WHERE id = 'b1' AND author_id = 'a1'`,
			`SELECT count(*) FROM sqlite_master WHERE type = 'index' AND tbl_name = 'books' AND sql LIKE '%author_id%'`, "indexes on author_id",
			`INSERT INTO books (id, title, author_id) VALUES ('b3', 'y', 'nobody')`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tools, d := oneConnLive(t)
			libraryWorld(t, tools)
			approve(t, tools, "p1", "delete_field", tc.entity+"."+tc.field)
			mustOK(t, "delete_field", tools.DeleteField(t.Context(), protocol.DeleteFieldArgs{Entity: tc.entity, Field: tc.field, PlanID: "p1"}))
			if slices.Contains(columnsOf(t, d, tc.entity), tc.field) {
				t.Error("deleted column remained")
			}
			if _, err := d.Exec(tc.create); err != nil {
				t.Fatalf("create: %v", err)
			}
			if count(t, d, tc.kept) != 1 || count(t, d, tc.keyed) != 1 {
				t.Errorf("kept or %s check failed", tc.keyedWhat)
			}
			if _, err := d.Exec(tc.orphan); err == nil {
				t.Error("orphan insert accepted")
			}
			checkConnRestored(t, d)
		})
	}
}

func TestUpdateEntityRelaxesColumns(t *testing.T) {
	tools, d := oneConnLive(t)
	mustOK(t, "add_entity", tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: &world.Entity{
		Name: "posts", Fields: []world.Field{{Name: "title", Type: "string", Required: true}, {Name: "body", Type: "string", Required: true}},
	}}))
	mustOK(t, "add_seed", tools.AddSeed(t.Context(), protocol.AddSeedArgs{Seed: &world.Seed{
		Entity: "posts", Rows: []map[string]any{{"id": "p1", "title": "a", "body": "b"}},
	}}))
	updateEntity(t, tools, &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}})
	if slices.Contains(columnsOf(t, d, "posts"), "body") {
		t.Error("removed field remained")
	}
	if _, err := d.Exec(`INSERT INTO posts (id) VALUES ('p2')`); err != nil {
		t.Fatalf("create without optional title: %v", err)
	}
	if count(t, d, `SELECT count(*) FROM posts WHERE id = 'p1' AND title = 'a'`) != 1 {
		t.Error("pre-update row lost")
	}
	checkConnRestored(t, d)
}

func TestRebuildRefusalKeepsTable(t *testing.T) {
	tools, d := oneConnLive(t)
	libraryWorld(t, tools)
	if _, err := d.Exec(`INSERT INTO books (id, title, isbn, author_id) VALUES ('crud1', 'kept', '9', 'a1')`); err != nil {
		t.Fatal(err)
	}
	mustOK(t, "add_field", tools.AddField(t.Context(), protocol.AddFieldArgs{Entity: "books", Field: world.Field{Name: "code", Type: "string", Required: true}}))
	approve(t, tools, "p1", "delete_field", "books.isbn")
	if r := tools.DeleteField(t.Context(), protocol.DeleteFieldArgs{Entity: "books", Field: "isbn", PlanID: "p1"}); r.OK {
		t.Fatalf("delete_field succeeded: %+v", r)
	}
	if !slices.Contains(columnsOf(t, d, "books"), "isbn") ||
		count(t, d, `SELECT count(*) FROM books WHERE id IN ('b1', 'crud1')`) != 2 ||
		count(t, d, `SELECT count(*) FROM sqlite_master WHERE type = 'index' AND tbl_name = 'books' AND sql LIKE '%author_id%'`) != 1 {
		t.Error("refused rebuild mutated table or indexes")
	}
	if _, err := d.Exec(`INSERT INTO books (id, title, isbn) VALUES ('b4', 'z', '9')`); err == nil {
		t.Error("isbn lost uniqueness")
	}
	checkConnRestored(t, d)
}

func TestRefusedDropKeepsEveryColumn(t *testing.T) {
	tools, d := oneConnLive(t)
	mustOK(t, "add_entity", tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: &world.Entity{
		Name: "posts", Fields: []world.Field{
			{Name: "title", Type: "string"},
			{Name: "body", Type: "string", Required: true},
			{Name: "tag", Type: "string", Required: true, Unique: true},
		},
	}}))
	if _, err := d.Exec(`INSERT INTO posts (id, title, body, tag) VALUES ('crud1', 'kept', 'b', 't')`); err != nil {
		t.Fatal(err)
	}
	mustOK(t, "add_field", tools.AddField(t.Context(), protocol.AddFieldArgs{Entity: "posts", Field: world.Field{Name: "code", Type: "string", Required: true}}))
	approve(t, tools, "p1", "update_entity", "posts")
	if r := tools.UpdateEntity(t.Context(), protocol.UpdateEntityArgs{PlanID: "p1", Entity: &world.Entity{
		Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}, {Name: "code", Type: "string", Required: true}},
	}}); r.OK {
		t.Fatalf("update_entity succeeded: %+v", r)
	}
	cols := columnsOf(t, d, "posts")
	if !slices.Contains(cols, "body") || !slices.Contains(cols, "tag") || count(t, d, `SELECT count(*) FROM posts WHERE id = 'crud1' AND body = 'b'`) != 1 {
		t.Errorf("refused update dropped columns/data: cols=%v", cols)
	}
	checkConnRestored(t, d)
}

// --- Reset FK & boot rederive ---

func TestResetDropsLinkedTables(t *testing.T) {
	tools, d := oneConnLive(t)
	if count(t, d, `PRAGMA foreign_keys`) != 1 {
		t.Fatal("foreign_keys not 1")
	}
	linkedWorld(t, tools)
	if count(t, d, `SELECT count(*) FROM books WHERE author_id = 'a1'`) != 1 {
		t.Fatal("linked book row missing")
	}
	mustOK(t, "reset_session", tools.ResetSession(t.Context(), protocol.ResetSessionArgs{}))
	if count(t, d, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name IN ('authors', 'books')`) != 0 {
		t.Fatal("reset left tables behind")
	}
	if count(t, d, `PRAGMA foreign_keys`) != 1 {
		t.Fatal("foreign_keys not restored")
	}
}

func TestResetReportsRederiveFailure(t *testing.T) {
	tools, d := oneConnLive(t)
	linkedWorld(t, tools)
	if _, err := d.Exec(`PRAGMA query_only = ON`); err != nil {
		t.Fatal(err)
	}
	if res := tools.ResetSession(t.Context(), protocol.ResetSessionArgs{}); res.OK {
		t.Fatal("reset_session answered OK on query_only DB")
	}
}

func TestBootFailsWhenRederiveFails(t *testing.T) {
	d, cleanup, err := db.EphemeralSQLite("kiln-boot-err")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	d.SetMaxOpenConns(1)
	if _, err := d.Exec(`CREATE TABLE stale (id TEXT); PRAGMA query_only = ON`); err != nil {
		t.Fatal(err)
	}
	if _, err := live.New(journal.NewMemory(), func() *framework.App { return framework.NewApp(framework.WithDB(d)) }); err == nil {
		t.Fatal("live.New booted over query_only DB")
	}
}

// --- Seeding ---

func TestSeededRowIsFetchable(t *testing.T) {
	l, d := newTestLive(t, journal.NewMemory())
	tools := protocol.New(l)
	mustOK(t, "add_entity", tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: &world.Entity{
		Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}},
	}}))
	mustOK(t, "add_seed", tools.AddSeed(t.Context(), protocol.AddSeedArgs{
		Seed: &world.Seed{Entity: "posts", Rows: []map[string]any{{"title": "hello"}}},
	}))
	var id *string
	if err := d.QueryRow(`SELECT id FROM posts`).Scan(&id); err != nil || id == nil || *id == "" {
		t.Fatalf("seeded id = %v, %v", id, err)
	}
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/posts/"+*id, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/posts/%s = %d: %s", *id, rec.Code, rec.Body)
	}
}

func TestSeedJSONFieldInserts(t *testing.T) {
	l, d := newTestLive(t, journal.NewMemory())
	tools := protocol.New(l)
	mustOK(t, "add_entity", tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: &world.Entity{
		Name: "posts", Fields: []world.Field{
			{Name: "title", Type: "string"}, {Name: "meta", Type: "json"},
			{Name: "tags", Type: "json"}, {Name: "raw", Type: "json"},
		},
	}}))
	mustOK(t, "add_seed", tools.AddSeed(t.Context(), protocol.AddSeedArgs{Seed: &world.Seed{Entity: "posts", Rows: []map[string]any{{
		"title": "hello", "meta": map[string]any{"a": float64(1)}, "tags": []any{"x", "y"}, "raw": `{"b":2}`,
	}}}}))
	var id, meta, tags, raw string
	if err := d.QueryRow(`SELECT id, meta, tags, raw FROM posts`).Scan(&id, &meta, &tags, &raw); err != nil {
		t.Fatal(err)
	}
	if meta != `{"a":1}` || tags != `["x","y"]` || raw != `{"b":2}` {
		t.Fatalf("stored meta=%s tags=%s raw=%s", meta, tags, raw)
	}
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/posts/"+id, nil))
	var got struct {
		Data struct {
			Meta map[string]any `json:"meta"`
			Tags []string       `json:"tags"`
		} `json:"data"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got.Data.Meta["a"] != float64(1) || len(got.Data.Tags) != 2 {
		t.Fatalf("GET = %d %s", rec.Code, rec.Body)
	}
}

func TestSeedUnknownColumnIsValidation(t *testing.T) {
	tools, d := seedFixture(t)
	r := tools.AddSeed(t.Context(), protocol.AddSeedArgs{Seed: &world.Seed{
		Entity: "posts", Rows: []map[string]any{{"title": "a", "summary": "x"}},
	}})
	if r.OK || r.Kind != "validation" || !strings.Contains(r.Error, `"summary"`) {
		t.Fatalf("refusal = %+v", r)
	}
	if got := query(t, d, `SELECT title FROM posts ORDER BY title`); !slices.Equal(got, []string{"kept"}) {
		t.Fatalf("posts = %v", got)
	}
}

func TestFailedSeedKeepsLiveRows(t *testing.T) {
	tools, d := seedFixture(t)
	if r := tools.AddSeed(t.Context(), protocol.AddSeedArgs{Seed: &world.Seed{
		Entity: "posts", Rows: []map[string]any{{"title": "dup"}, {"title": "dup"}},
	}}); r.OK {
		t.Fatalf("duplicate unique seed succeeded: %+v", r)
	}
	if got := query(t, d, `SELECT title FROM posts ORDER BY title`); !slices.Equal(got, []string{"kept"}) {
		t.Fatalf("posts = %v", got)
	}
}

func seedShape(l *live.Live) (rows int, cols, last, weights []string) {
	l.ReadSession(func(s *journal.Session) {
		sd := s.World.Seeds[0]
		rows = len(sd.Rows)
		cols = slices.Sorted(maps.Keys(sd.Rows[0]))
		last = slices.Sorted(maps.Keys(sd.Rows[len(sd.Rows)-1]))
		weights = slices.Sorted(maps.Keys(sd.Weights))
	})
	return
}

func runDropFieldSeedCase(t *testing.T, op string, edit func(*protocol.Tools) protocol.Result) {
	t.Helper()
	l, d := newTestLive(t, journal.NewMemory())
	tools, ctx := protocol.New(l), t.Context()
	mustOK(t, "add_entity", tools.AddEntity(ctx, protocol.AddEntityArgs{Entity: &world.Entity{
		Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}, {Name: "body", Type: "string"}},
	}}))
	mustOK(t, "add_seed", tools.AddSeed(ctx, protocol.AddSeedArgs{Seed: &world.Seed{
		Entity:  "posts",
		Rows:    []map[string]any{{"id": "s1", "title": "a", "body": "b"}, {"body": "only"}},
		Weights: map[string]map[string]int{"body": {"b": 1}, "title": {"a": 1}},
	}}))
	target := map[string]string{"delete_field": "posts.body", "update_entity": "posts"}[op]
	approve(t, tools, "p1", op, target)
	snap := tools.WorldGet(ctx, protocol.WorldGetArgs{}).Result.(*world.World)
	mustOK(t, op, edit(tools))
	if snap.Seeds[0].Rows[0]["body"] != "b" {
		t.Fatalf("snapshot mutated")
	}
	if rows, cols, last, weights := seedShape(l); rows != 2 || !slices.Equal(cols, []string{"id", "title"}) || !slices.Equal(last, []string{"id"}) || !slices.Equal(weights, []string{"title"}) {
		t.Fatalf("seed after %s: %d %v %v %v", op, rows, cols, last, weights)
	}
	if err := l.Reload(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	var all, titled int
	if err := d.QueryRow(`SELECT count(*), count(title) FROM posts`).Scan(&all, &titled); err != nil || all != 2 || titled != 1 {
		t.Fatalf("after reload: all=%d titled=%d err=%v", all, titled, err)
	}
	mustOK(t, "undo", tools.Undo(ctx, protocol.UndoArgs{}))
	if rows, cols, last, weights := seedShape(l); rows != 2 || !slices.Equal(cols, []string{"body", "id", "title"}) || !slices.Equal(last, []string{"body", "id"}) || !slices.Equal(weights, []string{"body", "title"}) {
		t.Fatalf("seed after undo: %d %v %v %v", rows, cols, last, weights)
	}
}

func TestDropFieldStripsSeedRows(t *testing.T) {
	for _, tc := range []struct {
		op   string
		edit func(*protocol.Tools) protocol.Result
	}{
		{"delete_field", func(tools *protocol.Tools) protocol.Result {
			return tools.DeleteField(t.Context(), protocol.DeleteFieldArgs{Entity: "posts", Field: "body", PlanID: "p1"})
		}},
		{"update_entity", func(tools *protocol.Tools) protocol.Result {
			return tools.UpdateEntity(t.Context(), protocol.UpdateEntityArgs{PlanID: "p1", Entity: &world.Entity{
				Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}},
			}})
		}},
	} {
		t.Run(tc.op, func(t *testing.T) { runDropFieldSeedCase(t, tc.op, tc.edit) })
	}
}

func TestSeedIDsSurviveRestart(t *testing.T) {
	d, cleanup, err := db.EphemeralSQLite("kiln-seed-replay-ids")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	factory := func() *framework.App { return framework.NewApp(framework.WithDB(d)) }
	j := journal.NewMemory()
	l, err := live.New(j, factory)
	if err != nil {
		t.Fatal(err)
	}
	tools, ctx := protocol.New(l), t.Context()
	for _, e := range []*world.Entity{
		{Name: "authors", Fields: []world.Field{{Name: "name", Type: "string"}}},
		{Name: "books", Fields: []world.Field{{Name: "title", Type: "string"}, {Name: "author_id", Type: "uuid"}},
			Relations: []world.Relation{{Name: "author", Type: "belongs_to", Entity: "authors", ForeignKey: "author_id"}}},
	} {
		mustOK(t, "add_entity "+e.Name, tools.AddEntity(ctx, protocol.AddEntityArgs{Entity: e}))
	}
	mustOK(t, "add_seed authors", tools.AddSeed(ctx, protocol.AddSeedArgs{Seed: &world.Seed{Entity: "authors", Rows: []map[string]any{{"name": "ada"}}}}))
	var authorID string
	if err := d.QueryRow(`SELECT id FROM authors WHERE name = 'ada'`).Scan(&authorID); err != nil {
		t.Fatal(err)
	}
	mustOK(t, "add_seed books", tools.AddSeed(ctx, protocol.AddSeedArgs{Seed: &world.Seed{Entity: "books", Rows: []map[string]any{{"title": "notes", "author_id": authorID}}}}))
	if _, err := live.New(j, factory); err != nil {
		t.Fatalf("restart: %v", err)
	}
	var got string
	if err := d.QueryRow(`SELECT id FROM authors WHERE name = 'ada'`).Scan(&got); err != nil || got != authorID {
		t.Fatalf("author id after restart = %q (%v), want %q", got, err, authorID)
	}
	if count(t, d, `SELECT count(*) FROM books WHERE author_id = ?`, authorID) != 1 {
		t.Fatal("book row lost after restart")
	}
}

func TestSeedWritesEntityTable(t *testing.T) {
	for _, tc := range []struct {
		name   string
		entity *world.Entity
		table  string
	}{
		{"declared table", &world.Entity{Name: "post", Table: "posts"}, "posts"},
		{"default snake table", &world.Entity{Name: "blogPosts"}, "blog_posts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, d := newTestLive(t, journal.NewMemory())
			tools := protocol.New(l)
			tc.entity.Fields = []world.Field{{Name: "title", Type: "string"}}
			mustOK(t, "add_entity", tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: tc.entity}))
			mustOK(t, "add_seed", tools.AddSeed(t.Context(), protocol.AddSeedArgs{
				Seed: &world.Seed{Entity: tc.entity.Name, Rows: []map[string]any{{"title": "hello"}}},
			}))
			if n := count(t, d, `SELECT count(*) FROM `+tc.table); n != 1 {
				t.Errorf("%s has %d rows, want 1", tc.table, n)
			}
		})
	}
}
