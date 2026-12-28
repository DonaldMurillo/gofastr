package crud

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/pagination"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

func pgCrudSetup(t *testing.T, cfg entity.EntityConfig, ddl string) (*CrudHandler, *sql.DB) {
	t.Helper()
	db := pgtest.DB(t)
	mustExec(t, db, ddl)
	ent := entity.Define(cfg.Name, cfg)
	ent.SetDB(db)
	installSecurityOwnerExtractor(t)
	return NewCrudHandler(ent, db).WithJSONCase(CaseSnake), db
}

func pgSeed(t *testing.T, db *sql.DB, table string, rows []map[string]any) {
	t.Helper()
	for _, row := range rows {
		var cols, ph []string
		var vals []any
		for col, val := range row {
			cols, ph, vals = append(cols, col), append(ph, fmt.Sprintf("$%d", len(ph)+1)), append(vals, val)
		}
		mustExec(t, db, fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", table, strings.Join(cols, ", "), strings.Join(ph, ", ")), vals...)
	}
}

func listOK(t *testing.T, ch *CrudHandler, path string) ListResponse {
	t.Helper()
	rec := doHTTP(t, ch.List(), http.MethodGet, path, nil, asUser("u1"))
	wantStatus(t, rec, http.StatusOK)
	return decodeListResponse(t, rec.Body.String())
}

func pgRowIDs(rows []map[string]any) string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = fmt.Sprint(r["id"])
	}
	return strings.Join(out, ",")
}

func pgBooksSetup(t *testing.T, name string, search ...string) (*CrudHandler, *sql.DB) {
	t.Helper()
	cfg := entity.EntityConfig{
		Name: name, Table: name, SearchFields: search,
		Fields: []schema.Field{strField("title"), intField("pages"), strField("genre")},
	}.WithTimestamps(false)
	ch, db := pgCrudSetup(t, cfg, fmt.Sprintf(`CREATE TABLE %s (id TEXT PRIMARY KEY, title TEXT, pages INT, genre TEXT)`, name))
	pgSeed(t, db, name, []map[string]any{
		{"id": "b1", "title": "Go in Action", "pages": 300, "genre": "tech"},
		{"id": "b2", "title": "Dune", "pages": 600, "genre": "scifi"},
		{"id": "b3", "title": "Untitled Draft", "pages": 100, "genre": nil},
		{"id": "b4", "title": "Go Web Dev", "pages": 450, "genre": "tech"},
	})
	return ch, db
}

func TestPG_ListFilters(t *testing.T) {
	ch, _ := pgBooksSetup(t, "pgf_books")
	for _, tc := range []struct{ q, want string }{
		{"genre=tech&sort=id", "b1,b4"},
		{"pages_gte=300&sort=id", "b1,b2,b4"},
		{"title_like=Go&sort=id", "b1,b4"},
		{"pages_lt=200", "b3"},
	} {
		if got := pgRowIDs(listOK(t, ch, "/pgf_books?"+tc.q).Data); got != tc.want {
			t.Errorf("%s -> %q, want %q", tc.q, got, tc.want)
		}
	}
}

func TestPG_SortDesc(t *testing.T) {
	ch, _ := pgBooksSetup(t, "pgs_books")
	if got := pgRowIDs(listOK(t, ch, "/pgs_books?sort=-pages").Data); got != "b2,b4,b1,b3" {
		t.Errorf("sort=-pages -> %q, want b2,b4,b1,b3", got)
	}
}

func TestPG_OffsetPageCount(t *testing.T) {
	ch, _ := pgBooksSetup(t, "pgo_books")
	resp := listOK(t, ch, "/pgo_books?sort=id&limit=2&page=2")
	if resp.Total != 4 || resp.TotalPages != 2 || resp.Page != 2 || resp.PerPage != 2 || pgRowIDs(resp.Data) != "b3,b4" {
		t.Errorf("page 2 = %+v ids=%q, want 4/2/2/2 [b3,b4]", resp, pgRowIDs(resp.Data))
	}
}

func TestPG_CursorPaging(t *testing.T) {
	ch, db := pgBooksSetup(t, "pgc_books")
	pgSeed(t, db, "pgc_books", []map[string]any{{"id": "b5", "title": "Last", "pages": 10, "genre": "tech"}})
	fetch := func(path string) pagination.CursorPage {
		rec := doHTTP(t, ch.List(), http.MethodGet, path, nil, asUser("u1"))
		wantStatus(t, rec, http.StatusOK)
		return decodeJSON[pagination.CursorPage](t, rec)
	}
	p1 := fetch("/pgc_books?cursor=&limit=2")
	if pgRowIDs(p1.Data) != "b1,b2" || !p1.HasMore || p1.Cursor == "" {
		t.Fatalf("page1 = %q hasMore=%v cursor=%q", pgRowIDs(p1.Data), p1.HasMore, p1.Cursor)
	}
	p2 := fetch("/pgc_books?cursor=" + p1.Cursor + "&limit=2")
	if pgRowIDs(p2.Data) != "b3,b4" || !p2.HasMore {
		t.Fatalf("page2 = %q hasMore=%v", pgRowIDs(p2.Data), p2.HasMore)
	}
	p3 := fetch("/pgc_books?cursor=" + p2.Cursor + "&limit=2")
	if pgRowIDs(p3.Data) != "b5" || p3.HasMore {
		t.Fatalf("page3 = %q hasMore=%v", pgRowIDs(p3.Data), p3.HasMore)
	}
}

func TestPG_BatchRollback(t *testing.T) {
	ch, db := pgCrudSetup(t, entity.EntityConfig{
		Name: "pgb_tasks", Table: "pgb_tasks", Fields: []schema.Field{strField("title", true)},
	}.WithTimestamps(false), `CREATE TABLE pgb_tasks (id TEXT PRIMARY KEY, title TEXT)`)
	rec := doHTTP(t, ch.BatchCreate(), http.MethodPost, "/pgb_tasks/_batch", `{"items":[{"title":"ok"},{"title":""}]}`)
	if decodeBatch(t, rec).Committed || rowCount(t, db, "pgb_tasks") != 0 {
		t.Errorf("failed batch did not roll back: body=%s rows=%d", rec.Body.String(), rowCount(t, db, "pgb_tasks"))
	}
}

func TestPG_Upsert(t *testing.T) {
	ch, db := pgCrudSetup(t, entity.EntityConfig{
		Name: "pgu_kv", Table: "pgu_kv", Fields: []schema.Field{strField("name")},
	}.WithTimestamps(false), `CREATE TABLE pgu_kv (id TEXT PRIMARY KEY, name TEXT)`)
	_, err := ch.UpsertOne(context.Background(), map[string]any{"id": "k1", "name": "first"})
	mustNoErr(t, err)
	res, err := ch.UpsertOne(context.Background(), map[string]any{"id": "k1", "name": "second"})
	mustNoErr(t, err)
	var name string
	mustNoErr(t, db.QueryRow("SELECT name FROM pgu_kv WHERE id = 'k1'").Scan(&name))
	if fmt.Sprint(res["name"]) != "second" || rowCount(t, db, "pgu_kv") != 1 || name != "second" {
		t.Errorf("upsert res=%v count=%d name=%q", res, rowCount(t, db, "pgu_kv"), name)
	}
}

func TestPG_IncludeBelongsTo(t *testing.T) {
	authorsEnt := entity.Define("pgi_authors", entity.EntityConfig{
		Name: "pgi_authors", Table: "pgi_authors", Fields: []schema.Field{strField("name")},
	}.WithTimestamps(false))
	ch, db := pgCrudSetup(t, entity.EntityConfig{
		Name: "pgi_posts", Table: "pgi_posts", Fields: []schema.Field{strField("title"), strField("author_id")},
		Relations: []entity.Relation{entity.BelongsTo("author", "pgi_authors", "author_id")},
	}.WithTimestamps(false), `CREATE TABLE pgi_authors (id TEXT PRIMARY KEY, name TEXT); CREATE TABLE pgi_posts (id TEXT PRIMARY KEY, title TEXT, author_id TEXT)`)
	authorsEnt.SetDB(db)
	ch.Registry = stubRegistry{byName: map[string]*entity.Entity{"pgi_authors": authorsEnt}}
	pgSeed(t, db, "pgi_authors", []map[string]any{{"id": "a1", "name": "ann"}})
	pgSeed(t, db, "pgi_posts", []map[string]any{{"id": "p1", "title": "hello", "author_id": "a1"}})
	resp := listOK(t, ch, "/pgi_posts?include=author")
	if len(resp.Data) != 1 {
		t.Fatalf("got %d rows, want 1", len(resp.Data))
	}
	if author, ok := resp.Data[0]["author"].(map[string]any); !ok || fmt.Sprint(author["name"]) != "ann" {
		t.Fatalf("author = %v, want name=ann", resp.Data[0]["author"])
	}
}

func TestPG_SoftDelete(t *testing.T) {
	ch, db := pgCrudSetup(t, scopedEntity("pgd_docs", "", false, true, strField("title")),
		`CREATE TABLE pgd_docs (id TEXT PRIMARY KEY, title TEXT, deleted_at TIMESTAMPTZ)`)
	pgSeed(t, db, "pgd_docs", []map[string]any{{"id": "d1", "title": "keep"}, {"id": "d2", "title": "trash"}})
	wantStatus(t, doHTTP(t, ch.Delete(), http.MethodDelete, "/pgd_docs/d2", nil, asUser("u1"), withPathID("d2")), http.StatusNoContent)
	if got := pgRowIDs(listOK(t, ch, "/pgd_docs").Data); got != "d1" {
		t.Errorf("list after soft delete = %q, want d1", got)
	}
	var stamped bool
	if mustNoErr(t, db.QueryRow("SELECT deleted_at IS NOT NULL FROM pgd_docs WHERE id = 'd2'").Scan(&stamped)); !stamped {
		t.Errorf("deleted_at not set on soft-deleted row")
	}
}

func TestPG_OwnerTenantFailClosed(t *testing.T) {
	ch, db := pgCrudSetup(t, entity.EntityConfig{
		Name: "pgn_notes", Table: "pgn_notes", Fields: []schema.Field{strField("user_id", true), strField("body")},
		Scope: &entity.ScopeConfig{OwnerField: "user_id", MultiTenant: true},
	}.WithTimestamps(false), `CREATE TABLE pgn_notes (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, tenant_id TEXT NOT NULL, body TEXT)`)
	pgSeed(t, db, "pgn_notes", []map[string]any{
		{"id": "n1", "user_id": "alice", "tenant_id": "t1", "body": "a-t1"},
		{"id": "n2", "user_id": "alice", "tenant_id": "t2", "body": "a-t2"},
		{"id": "n3", "user_id": "bob", "tenant_id": "t1", "body": "b-t1"},
	})
	wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/pgn_notes", nil), http.StatusUnauthorized)
	wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/pgn_notes", nil, asUser("alice")), http.StatusUnauthorized)
	rec := doHTTP(t, ch.List(), http.MethodGet, "/pgn_notes", nil, asUser("alice"), inTenant("t1"))
	wantStatus(t, rec, http.StatusOK)
	resp := decodeListResponse(t, rec.Body.String())
	if len(resp.Data) != 1 || resp.Total != 1 || fmt.Sprint(resp.Data[0]["body"]) != "a-t1" {
		t.Fatalf("scoped list = %+v, want 1 row with body=a-t1", resp)
	}
}

func TestPG_SearchFields(t *testing.T) {
	ch, _ := pgBooksSetup(t, "pgsrch_books", "title", "genre")
	for _, tc := range []struct{ q, want string }{
		{"go", "b1,b4"}, {"TECH", "b1,b4"}, {"go%20tech", "b1,b4"}, {"python", ""},
	} {
		if got := pgRowIDs(listOK(t, ch, "/pgsrch_books?q="+tc.q+"&sort=id").Data); got != tc.want {
			t.Errorf("q=%s -> %q, want %q", tc.q, got, tc.want)
		}
	}
}

func TestAutoTimestampRoundTripsMicrosecPG(t *testing.T) {
	db := pgtest.DB(t)
	mustExec(t, db, `CREATE TABLE ts_pg (id TEXT PRIMARY KEY, created_at TIMESTAMPTZ)`)
	v := generateFieldValue(schema.AutoTimestamp).(string)
	written, err := time.Parse(time.RFC3339Nano, v)
	mustNoErr(t, err)
	mustExec(t, db, "INSERT INTO ts_pg (id, created_at) VALUES ($1, $2)", "r1", v)
	var readBack time.Time
	mustNoErr(t, db.QueryRow("SELECT created_at FROM ts_pg WHERE id = $1", "r1").Scan(&readBack))
	want, got := written.UTC().Truncate(time.Microsecond), readBack.UTC().Truncate(time.Microsecond)
	if !want.Equal(got) {
		t.Errorf("PG TIMESTAMPTZ wrote %v (%q) read %v", written, v, readBack)
	}
	if !written.UTC().Truncate(time.Second).Equal(written.UTC()) && got.UTC().Truncate(time.Second).Equal(got.UTC()) {
		t.Errorf("PG round-trip dropped sub-second precision: wrote %v read %v", written, readBack)
	}
}

func TestPG_AutoIncrementSerial(t *testing.T) {
	ch, _ := pgCrudSetup(t, entity.EntityConfig{
		Name: "counters", Table: "counters",
		Fields: []schema.Field{{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement, ReadOnly: true}, strField("label", true)},
	}.WithTimestamps(false), `CREATE TABLE counters (id SERIAL PRIMARY KEY, label TEXT)`)
	if first, second := createCounter(t, ch, "a"), createCounter(t, ch, "b"); !strings.Contains(first, `"id":1`) || !strings.Contains(second, `"id":2`) {
		t.Errorf("sequence ids: first=%s second=%s", first, second)
	}
}

func TestPG_JSONBFieldRoundTrips(t *testing.T) {
	ch, _ := pgCrudSetup(t, entity.EntityConfig{
		Name: "pgj_policies", Table: "pgj_policies", Fields: []schema.Field{strField("name", true), {Name: "features", Type: schema.JSON}},
	}.WithTimestamps(false), `CREATE TABLE pgj_policies (id TEXT PRIMARY KEY, name TEXT, features JSONB)`)
	rec := doHTTP(t, ch.Create(), http.MethodPost, "/pgj_policies", `{"name":"pro","features":{"seats":5,"beta":true}}`, asUser("u1"))
	wantStatus(t, rec, http.StatusCreated)
	data := decodeSingleResponse(t, rec.Body.Bytes())
	if obj, ok := data["features"].(map[string]any); !ok || obj["beta"] != true || obj["seats"] != float64(5) {
		t.Fatalf("features = %T (%v), want {seats:5, beta:true}", data["features"], data["features"])
	}
}

func TestPG_ForeignKeyViolation409(t *testing.T) {
	ch, db := pgCrudSetup(t, entity.EntityConfig{
		Name: "pgfk_children", Table: "pgfk_children", Fields: []schema.Field{strField("parent_id")},
	}.WithTimestamps(false), `CREATE TABLE pgfk_parents (id TEXT PRIMARY KEY); CREATE TABLE pgfk_children (id TEXT PRIMARY KEY, parent_id TEXT NOT NULL REFERENCES pgfk_parents(id))`)
	parentEnt := entity.Define("pgfk_parents", entity.EntityConfig{Name: "pgfk_parents", Table: "pgfk_parents"}.WithTimestamps(false))
	parentEnt.SetDB(db)
	parents := NewCrudHandler(parentEnt, db).WithJSONCase(CaseSnake)
	rec := doHTTP(t, ch.Create(), http.MethodPost, "/pgfk_children", `{"parent_id":"missing"}`, asUser("u1"))
	if rec.Code != http.StatusConflict || strings.Contains(rec.Body.String(), "pgfk_") {
		t.Fatalf("dangling FK create = %d %s", rec.Code, rec.Body.String())
	}
	pgSeed(t, db, "pgfk_parents", []map[string]any{{"id": "p1"}})
	pgSeed(t, db, "pgfk_children", []map[string]any{{"id": "c1", "parent_id": "p1"}})
	wantStatus(t, doHTTP(t, parents.Delete(), http.MethodDelete, "/pgfk_parents/p1", nil, asUser("u1"), withPathID("p1")), http.StatusConflict)
}

func TestPGReaderHidesScopedRowsAndCounts(t *testing.T) {
	f := newReaderFixtureOn(t, pgtest.DB(t), scopedIssuesConfig(), softDeletedLinks())
	f.seedTracker(t)
	f.hideClosed()
	r := f.handler(f.issues).Reader(aliceT1())
	rows, err := r.List(ListOptions{Sorts: []filter.ParsedSort{{Field: "id"}}})
	mustNoErr(t, err)
	if got := joinedIDs(rows); got != "i1,i2,i8" {
		t.Errorf("List = %s, want i1,i2,i8", got)
	}
	if n, err := r.Count(ListOptions{}); err != nil || n != 3 {
		t.Errorf("Count = %d, %v", n, err)
	}
	for _, id := range []string{"i3", "i4", "i5", "i6", "i7"} {
		if _, err := r.Get(id); !IsNotFound(err) {
			t.Errorf("Get(%s) = %v, want not found", id, err)
		}
	}
	if ok, err := r.Exists(ListOptions{Filters: []filter.ParsedFilter{{Field: "id", Op: filter.OpEq, Value: "i4"}}}); err != nil || ok {
		t.Errorf("Exists(i4) = %v, %v", ok, err)
	}
	got, err := r.CountRelated("blocks", []string{"i1", "i2", "i4"}, ListOptions{})
	wantCounts(t, "blocks", got, err, map[string]int{"i1": 1, "i2": 1, "i4": 0})
	got, err = r.CountRelated("outgoing", []string{"i1", "i2"}, ListOptions{})
	wantCounts(t, "outgoing", got, err, map[string]int{"i1": 6, "i2": 1})
	got, err = f.handler(f.links).Reader(aliceT1()).CountRelated("blocked", []string{"l12", "l14"}, ListOptions{})
	wantCounts(t, "blocked", got, err, map[string]int{"l12": 1, "l14": 0})
	got, err = r.CountRelated("blocked_by", []string{"i2", "i8"}, ListOptions{})
	wantCounts(t, "blocked_by", got, err, map[string]int{"i2": 1, "i8": 0})
	if _, err := f.handler(f.issues).Reader(ctxWithUser("alice")).CountRelated("blocks", nil, ListOptions{}); !errors.Is(err, ErrForbidden) {
		t.Errorf("CountRelated with no tenant: %v, want ErrForbidden", err)
	}
}

func TestPGCountRelatedSurvivesAwkwardTableNames(t *testing.T) {
	countOverAwkwardTables(t, pgtest.DB)
}
