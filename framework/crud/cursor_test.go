package crud

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/pagination"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

func cursorPageOK(t *testing.T, ch *CrudHandler, path, user string) pagination.CursorPage {
	t.Helper()
	rec := doHTTP(t, ch.List(), http.MethodGet, path, nil, asUser(user))
	wantStatus(t, rec, http.StatusOK)
	return decodeJSON[pagination.CursorPage](t, rec)
}

func cursorPageWithToken(t *testing.T, ch *CrudHandler, path, user string) pagination.CursorPage {
	t.Helper()
	page := cursorPageOK(t, ch, path, user)
	if page.Cursor == "" {
		t.Fatalf("GET %s returned empty cursor", path)
	}
	return page
}

func wantCursorErr(t *testing.T, ch *CrudHandler, path, user string, wantCode int, wantSubstr string) {
	t.Helper()
	rec := doHTTP(t, ch.List(), http.MethodGet, path, nil, asUser(user))
	if rec.Code != wantCode || !strings.Contains(rec.Body.String(), wantSubstr) {
		t.Errorf("GET %s = %d %.200s, want %d containing %q", path, rec.Code, rec.Body.String(), wantCode, wantSubstr)
	}
}

func wantSingleRowID(t *testing.T, page pagination.CursorPage, want string) {
	t.Helper()
	if len(page.Data) != 1 || page.Data[0]["id"] != want {
		t.Fatalf("page rows = %v, want single id %q", page.Data, want)
	}
}

func collectCursorRows(t *testing.T, ch *CrudHandler, pathPrefix, user string, maxPages int, onPage func(pagination.CursorPage)) []map[string]any {
	t.Helper()
	var rows []map[string]any
	for cursor := ""; maxPages > 0; maxPages-- {
		page := cursorPageOK(t, ch, pathPrefix+url.QueryEscape(cursor), user)
		if onPage != nil {
			onPage(page)
		}
		rows = append(rows, page.Data...)
		if !page.HasMore || page.Cursor == "" {
			return rows
		}
		cursor = page.Cursor
	}
	t.Fatalf("cursor paging for %s did not terminate", pathPrefix)
	return nil
}

func anchorDialects(t *testing.T, fn func(t *testing.T, ch *CrudHandler, db *sql.DB, ph func(int) string)) {
	cfg := makeEntityConfig("anotes", "anotes", "user_id", []schema.Field{
		strField("user_id", true), {Name: "body", Type: schema.Text, Required: true},
	}, func(c *entity.EntityConfig) { c.Pagination = &entity.PaginationConfig{CursorField: "body"} })
	for _, d := range []struct {
		name string
		open func(*testing.T) *sql.DB
		ph   func(int) string
	}{
		{"sqlite", func(t *testing.T) *sql.DB { return openTestDB(t) }, func(int) string { return "?" }},
		{"postgres", pgtest.DB, func(n int) string { return "$" + string(rune('0'+n)) }},
	} {
		t.Run(d.name, func(t *testing.T) {
			db := d.open(t)
			mustExec(t, db, `CREATE TABLE anotes (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, body TEXT NOT NULL)`)
			ent := entity.Define(cfg.Name, cfg)
			ent.SetDB(db)
			installSecurityOwnerExtractor(t)
			fn(t, NewCrudHandler(ent, db).WithJSONCase(CaseSnake), db, d.ph)
		})
	}
}

func anchorSeedRows(t *testing.T, db *sql.DB, ph func(int) string, rows ...[3]string) {
	t.Helper()
	q := "INSERT INTO anotes (id, user_id, body) VALUES (" + ph(1) + ", " + ph(2) + ", " + ph(3) + ")"
	for _, r := range rows {
		mustExec(t, db, q, r[0], r[1], r[2])
	}
}

func seqCursor(c *entity.EntityConfig) { c.Pagination = &entity.PaginationConfig{CursorField: "seq"} }

func cursorItems(t *testing.T, fields []schema.Field, pg *entity.PaginationConfig, ddl string) (*CrudHandler, *sql.DB) {
	t.Helper()
	return newTestHandler(t, entity.EntityConfig{
		Name: "items", Table: "items", Fields: fields, Pagination: pg,
	}.WithTimestamps(false), ddl)
}

func softDeleteSeqItems(t *testing.T, muts ...func(*entity.EntityConfig)) (*CrudHandler, *sql.DB) {
	t.Helper()
	cfg := scopedEntity("items", "", false, true, intField("seq", true), strField("name"))
	for _, m := range muts {
		m(&cfg)
	}
	return newTestHandler(t, cfg, `CREATE TABLE items (id TEXT PRIMARY KEY, seq INTEGER NOT NULL, name TEXT, deleted_at TIMESTAMP)`)
}

func addBeforeListWhere(ch *CrudHandler, sqlClause string, args ...any) {
	if ch.Hooks == nil {
		ch.Hooks = hook.NewHookRegistry()
	}
	ch.Hooks.RegisterHook(hook.BeforeList, func(_ context.Context, data any) error {
		data.(*hook.ListPayload).AddWhere(sqlClause, args...)
		return nil
	})
}

func TestCursorPagesPastLongSortValue(t *testing.T) {
	anchorDialects(t, func(t *testing.T, ch *CrudHandler, db *sql.DB, ph func(int) string) {
		pad := strings.Repeat("x", 20<<10)
		anchorSeedRows(t, db, ph, [3]string{"n1", "alice", "a" + pad}, [3]string{"n2", "alice", "b" + pad}, [3]string{"n3", "alice", "c" + pad})
		rows := collectCursorRows(t, ch, "/anotes?limit=1&cursor=", "alice", 4, func(p pagination.CursorPage) {
			if len(p.Cursor) > 1024 {
				t.Errorf("cursor is %d bytes; past cap it should carry key alone", len(p.Cursor))
			}
		})
		if got := joinedIDs(rows); got != "n1,n2,n3" {
			t.Errorf("paged %s, want n1,n2,n3", got)
		}
	})
}

func TestCursorAnchorGoneRefused(t *testing.T) {
	anchorDialects(t, func(t *testing.T, ch *CrudHandler, db *sql.DB, ph func(int) string) {
		anchorSeedRows(t, db, ph, [3]string{"n1", "alice", "a"}, [3]string{"n2", "alice", "b"}, [3]string{"b1", "bob", "a5"})
		page := cursorPageWithToken(t, ch, "/anotes?limit=1&cursor=", "alice")
		mustExec(t, db, "DELETE FROM anotes WHERE id = "+ph(1), "n1")
		wantSingleRowID(t, cursorPageOK(t, ch, "/anotes?limit=1&cursor="+url.QueryEscape(page.Cursor), "alice"), "n2")
		for _, id := range []string{"n1", "b1", "zz"} {
			cur := url.QueryEscape(pagination.EncodeCursor("id", id))
			wantCursorErr(t, ch, "/anotes?limit=1&cursor="+cur, "alice", http.StatusBadRequest, "cursor_anchor_gone")
		}
	})
}

func TestCursorRefusesKeyPastCap(t *testing.T) {
	ch, db := newTestHandler(t, entity.EntityConfig{
		Name: "lnotes", Table: "lnotes",
		Fields: []schema.Field{{Name: "id", Type: schema.Text}, strField("body", true)},
	}.WithTimestamps(false), `CREATE TABLE lnotes (id TEXT PRIMARY KEY, body TEXT NOT NULL)`)
	for _, id := range []string{"a" + strings.Repeat("k", 13<<10), "b"} {
		mustExec(t, db, "INSERT INTO lnotes (id, body) VALUES (?, 'x')", id)
	}
	rec := doHTTP(t, ch.List(), http.MethodGet, "/lnotes?limit=1&cursor=", nil, asUser("u1"))
	if rec.Code == http.StatusOK {
		t.Fatalf("minted a %d-byte cursor the decoder refuses", len(decodeJSON[pagination.CursorPage](t, rec).Cursor))
	}
	if !strings.Contains(rec.Body.String(), "cursor_key_too_long") {
		t.Fatalf("got %d %.300s, want cursor_key_too_long", rec.Code, rec.Body.String())
	}
}

func releasedCursorFields(p entity.PaginationConfig, keys []string) []string {
	if len(p.CursorFields) > 0 {
		out := slices.Clone(p.CursorFields)
		for _, k := range keys {
			if !slices.Contains(out, k) {
				out = append(out, k)
			}
		}
		return out
	}
	if p.CursorField != "" {
		return []string{p.CursorField}
	}
	return keys
}

func checkReleasedCursorCombo(t *testing.T, key []string, p entity.PaginationConfig) bool {
	t.Helper()
	ent := entity.Define("rel", entity.EntityConfig{
		Name: "rel", Table: "rel", PrimaryKey: key, Pagination: &p,
		Fields: []schema.Field{strField("id", true), strField("a", true), strField("b", true), strField("body", true)},
	}.WithTimestamps(false))
	ch := NewCrudHandler(ent, nil)
	old := releasedCursorFields(p, ch.keyCols())
	token := pagination.EncodeCursor(old[0], "v")
	if len(old) > 1 {
		row := map[string]any{}
		for _, f := range old {
			row[f] = "v"
		}
		token = pagination.EncodeMultiCursor(old, row)
	}
	fields, keys := ch.cursorFields(), ch.keyCols()
	if _, err := decodeCursorFor(token, fields, keys); err != nil {
		return false
	}
	if !slices.Equal(old, fields) && !sameSet(old, keys) {
		t.Errorf("key %v, %+v: released cursor on %v accepted under %v", key, p, old, fields)
	}
	return true
}

func TestReleasedCursorKeepsItsMeaning(t *testing.T) {
	configs := []entity.PaginationConfig{
		{}, {CursorField: "id"}, {CursorField: "a"}, {CursorField: "body"},
		{CursorFields: []string{"body"}}, {CursorFields: []string{"body", "id"}},
		{CursorFields: []string{"id"}}, {CursorFields: []string{"a"}},
		{CursorFields: []string{"b", "a"}}, {CursorFields: []string{"body", "a"}},
	}
	var accepted, refused int
	for _, key := range [][]string{{"id"}, {"a", "b"}} {
		for _, p := range configs {
			if checkReleasedCursorCombo(t, key, p) {
				accepted++
			} else {
				refused++
			}
		}
	}
	if accepted == 0 || refused == 0 {
		t.Fatalf("accepted %d, refused %d: must cover both outcomes", accepted, refused)
	}
}

func TestCursorFieldPagesThroughTies(t *testing.T) {
	anchorDialects(t, func(t *testing.T, ch *CrudHandler, db *sql.DB, ph func(int) string) {
		anchorSeedRows(t, db, ph, [3]string{"n1", "alice", "x"}, [3]string{"n2", "alice", "x"}, [3]string{"n3", "alice", "y"})
		if got := joinedIDs(collectCursorRows(t, ch, "/anotes?limit=1&cursor=", "alice", 5, nil)); got != "n1,n2,n3" {
			t.Errorf("paged %s, want n1,n2,n3", got)
		}
	})
}

func TestCursorSurvivesMovedAnchor(t *testing.T) {
	anchorDialects(t, func(t *testing.T, ch *CrudHandler, db *sql.DB, ph func(int) string) {
		anchorSeedRows(t, db, ph, [3]string{"n1", "alice", "a"}, [3]string{"n2", "alice", "b"}, [3]string{"n3", "alice", "c"})
		page := cursorPageWithToken(t, ch, "/anotes?limit=1&cursor=", "alice")
		mustExec(t, db, "UPDATE anotes SET body = "+ph(1)+" WHERE id = "+ph(2), "z", "n1")
		wantSingleRowID(t, cursorPageOK(t, ch, "/anotes?limit=1&cursor="+url.QueryEscape(page.Cursor), "alice"), "n2")
	})
}

func TestCursorAnchorIgnoresClientWhere(t *testing.T) {
	anchorDialects(t, func(t *testing.T, ch *CrudHandler, db *sql.DB, ph func(int) string) {
		anchorSeedRows(t, db, ph, [3]string{"n1", "alice", "a"}, [3]string{"n2", "alice", "b"}, [3]string{"n3", "alice", "c"})
		where := url.QueryEscape(`{"field":"body","op":"in","values":["b","c"]}`)
		cur := url.QueryEscape(pagination.EncodeCursor("id", "n1"))
		wantSingleRowID(t, cursorPageOK(t, ch, "/anotes?limit=1&where="+where+"&cursor="+cur, "alice"), "n2")
	})
}

func TestCursorUsesListDefault(t *testing.T) {
	ch, db := cursorItems(t, []schema.Field{strField("title")}, &entity.PaginationConfig{}, `CREATE TABLE items (id TEXT PRIMARY KEY, title TEXT)`)
	for i := range 30 {
		mustExec(t, db, "INSERT INTO items (id, title) VALUES (?, 'item')", fmt.Sprintf("%02d", i))
	}
	for _, q := range []string{"cursor=", "cursor=&limit=bad", "cursor=&limit=0"} {
		if page := cursorPageOK(t, ch, "/items?"+q, "alice"); len(page.Data) != 20 || !page.HasMore {
			t.Fatalf("%s: rows=%d hasMore=%v, want 20/true", q, len(page.Data), page.HasMore)
		}
	}
}

func TestCursorDirectionJunkRefused(t *testing.T) {
	ch, _ := covItems(t, seqCursor, 3)
	for _, d := range []string{"back", "Forward", "backwards", "forward%0d%0a", "%20forward"} {
		wantCursorErr(t, ch, "/items?cursor=&direction="+d, "u1", http.StatusBadRequest, "bad_direction")
	}
	for _, q := range []string{"?cursor=", "?cursor=&direction=", "?cursor=&direction=forward", "?cursor=&direction=backward"} {
		wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/items"+q, nil, asUser("u1")), http.StatusOK)
	}
}

func TestCursorPagingServesEveryRowOnce(t *testing.T) {
	ch, _ := newTestHandler(t, entity.EntityConfig{
		Name: "docs", Table: "docs",
		Pagination: &entity.PaginationConfig{CursorField: "title"},
		Fields:     []schema.Field{strField("title", true)},
	}.WithTimestamps(false), `CREATE TABLE docs (id TEXT PRIMARY KEY, title TEXT)`)
	titles := []string{"aa", "a\u200bb", "a\ufeffb", "mm", "zz"}
	for _, ti := range titles {
		wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/docs", map[string]any{"title": ti}, asUser("u1")), http.StatusCreated)
	}
	seen := map[string]int{}
	for _, row := range collectCursorRows(t, ch, "/docs?limit=2&cursor=", "u1", 10, nil) {
		seen[fmt.Sprint(row["title"])]++
	}
	for _, want := range titles {
		if seen[want] != 1 {
			t.Fatalf("cursor paging corrupted: title %q seen %d times (all=%v)", want, seen[want], seen)
		}
	}
}

func assertRowSortedKeys(t *testing.T, row map[string]any, want []string) {
	t.Helper()
	keys := make([]string, 0, len(row))
	for k := range row {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if !slices.Equal(keys, want) {
		t.Fatalf("row carried %v, want %v", keys, want)
	}
}

func TestCursorPageHonorsFields(t *testing.T) {
	ch, db := cursorItems(t, []schema.Field{strField("title"), strField("body"), intField("rank", true)},
		&entity.PaginationConfig{CursorFields: []string{"rank"}},
		`CREATE TABLE items (id TEXT PRIMARY KEY, title TEXT, body TEXT, rank INTEGER NOT NULL)`)
	mustExec(t, db, "INSERT INTO items (id, title, body, rank) VALUES ('i-1','c','x',3),('i-2','a','y',1),('i-3','b','z',2)")
	wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/items?cursor=&fields=no_such_col", nil, asUser("alice")), http.StatusBadRequest)
	var titles []string
	for _, row := range collectCursorRows(t, ch, "/items?limit=2&fields=title&cursor=", "alice", 4, nil) {
		assertRowSortedKeys(t, row, []string{"id", "rank", "title"})
		titles = append(titles, row["title"].(string))
	}
	if !slices.Equal(titles, []string{"a", "b", "c"}) {
		t.Fatalf("paged titles = %v, want [a b c]", titles)
	}
}

type sqlCaptureExecutor struct {
	inner   db.Executor
	queries []string
}

func (e *sqlCaptureExecutor) QueryContext(ctx context.Context, q string, a ...any) (*sql.Rows, error) {
	e.queries = append(e.queries, q)
	return e.inner.QueryContext(ctx, q, a...)
}
func (e *sqlCaptureExecutor) QueryRowContext(ctx context.Context, q string, a ...any) *sql.Row {
	return e.inner.QueryRowContext(ctx, q, a...)
}
func (e *sqlCaptureExecutor) ExecContext(ctx context.Context, q string, a ...any) (sql.Result, error) {
	return e.inner.ExecContext(ctx, q, a...)
}

func assertOrderByCounts(t *testing.T, cap *sqlCaptureExecutor, terms ...string) {
	t.Helper()
	var dataSQL string
	for _, q := range cap.queries {
		if strings.Contains(strings.ToUpper(q), "ORDER BY") {
			dataSQL = q
			break
		}
	}
	if dataSQL == "" {
		t.Fatalf("no ORDER BY query captured; saw: %v", cap.queries)
	}
	upper := strings.ToUpper(dataSQL)
	for _, term := range append([]string{"ORDER BY"}, terms...) {
		if c := strings.Count(upper, term); c != 1 {
			t.Errorf("expected %q once, got %d: %q", term, c, dataSQL)
		}
	}
}

func TestCursorSingleFieldNoDupOrderBy(t *testing.T) {
	ch, _ := covItems(t, seqCursor, 3)
	p1 := cursorPageWithToken(t, ch, "/items?cursor=&limit=2", "u1")
	cap := &sqlCaptureExecutor{inner: ch.DB}
	ch.DB = cap
	cursorPageOK(t, ch, "/items?cursor="+p1.Cursor+"&limit=2", "u1")
	assertOrderByCounts(t, cap, "SEQ ASC")
}

func TestCursorMultiFieldOrderByUntouched(t *testing.T) {
	ch, _ := covItems(t, func(c *entity.EntityConfig) { c.Pagination = &entity.PaginationConfig{CursorFields: []string{"seq"}} }, 3)
	cap := &sqlCaptureExecutor{inner: ch.DB}
	ch.DB = cap
	cursorPageOK(t, ch, "/items?cursor=&limit=2", "u1")
	assertOrderByCounts(t, cap, "SEQ ASC", "ID ASC")
}

func encodeMultiCursorPairs(kv ...string) string {
	fields := make([]map[string]string, 0, len(kv)/2)
	for i := 0; i+1 < len(kv); i += 2 {
		fields = append(fields, map[string]string{"n": kv[i], "v": kv[i+1]})
	}
	b, _ := json.Marshal(map[string]any{"f": fields})
	return base64.StdEncoding.EncodeToString(b)
}

func TestDecodeCursor_RejectsMismatchedFields(t *testing.T) {
	for name, tc := range map[string]struct {
		c string
		f []string
	}{
		"missing-second-field":          {encodeMultiCursorPairs("created_at", "x"), []string{"created_at", "id"}},
		"extra-field":                   {encodeMultiCursorPairs("created_at", "x", "rogue", "y", "id", "z"), []string{"created_at", "id"}},
		"duplicate-field":               {encodeMultiCursorPairs("created_at", "x", "created_at", "y"), []string{"created_at", "id"}},
		"case-mismatch":                 {encodeMultiCursorPairs("ID", "1"), []string{"id"}},
		"single-fallback-for-composite": {pagination.EncodeCursor("created_at", "x"), []string{"created_at", "id"}},
		"composite-for-single":          {encodeMultiCursorPairs("id", "1", "extra", "2"), []string{"id"}},
	} {
		t.Run(name, func(t *testing.T) {
			if out, err := decodeCursorAny(tc.c, tc.f); err == nil {
				t.Fatalf("decodeCursorAny accepted mismatched cursor: %+v", out)
			}
		})
	}
}

func TestDecodeCursor_AcceptsExactMatch(t *testing.T) {
	out, err := decodeCursorAny(encodeMultiCursorPairs("created_at", "2026-01-01", "id", "post-1"), []string{"created_at", "id"})
	mustNoErr(t, err)
	if out["created_at"] != "2026-01-01" || out["id"] != "post-1" {
		t.Fatalf("unexpected decoded cursor: %+v", out)
	}
}

func TestCursorSingleFieldForeignNameRejected(t *testing.T) {
	for _, c := range []string{
		pagination.EncodeCursor("evil_col", "x"), pagination.EncodeCursor("", "x"),
		pagination.EncodeCursor("ID", "x"), pagination.EncodeCursor("created_at", "x"), encodeMultiCursorPairs(),
	} {
		if out, err := decodeCursorAny(c, []string{"id"}); err == nil {
			t.Fatalf("decodeCursorAny accepted foreign single-field cursor: %v", out)
		}
	}
}

func TestCursorListClampsPerEntityLimit(t *testing.T) {
	ch, db := cursorItems(t, []schema.Field{strField("title")}, &entity.PaginationConfig{MaxListLimit: 5}, `CREATE TABLE items (id TEXT PRIMARY KEY, title TEXT)`)
	for i := range 8 {
		mustExec(t, db, "INSERT INTO items (id, title) VALUES (?, 't')", fmt.Sprintf("i-%02d", i))
	}
	first := cursorPageWithToken(t, ch, "/items?cursor=&limit=1000", "alice")
	if len(first.Data) != 5 || !first.HasMore {
		t.Fatalf("first page: len=%d hasMore=%v, want 5/true", len(first.Data), first.HasMore)
	}
	if second := cursorPageOK(t, ch, "/items?cursor="+url.QueryEscape(first.Cursor)+"&limit=1000", "alice"); len(second.Data) != 3 {
		t.Fatalf("follow-on page carried %d rows, want 3", len(second.Data))
	}
}

func TestCursorModeStillRefusesBadSort(t *testing.T) {
	ch, db := cursorItems(t, []schema.Field{
		strField("title"), {Name: "secret_key", Type: schema.String, Hidden: true}, {Name: "card", Type: schema.String, NoQuery: true},
	}, nil, `CREATE TABLE items (id TEXT PRIMARY KEY, title TEXT, secret_key TEXT, card TEXT)`)
	mustExec(t, db, "INSERT INTO items (id, title, secret_key, card) VALUES ('i-1', 'a', 's', 'c')")
	for _, q := range []string{
		"cursor=&sort=secret_key", "cursor=&sort=card", "cursor=&sort=-card",
		"cursor=&sort=nonexistent", "cursor=&sort=title%0Aadmin", "cursor=&sort=title%00x",
	} {
		if rec := doHTTP(t, ch.List(), http.MethodGet, "/items?"+q, nil, asUser("alice")); rec.Code == http.StatusOK {
			t.Errorf("?%s answered 200 in cursor mode: %s", q, rec.Body.String())
		}
	}
	wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/items?cursor=&sort=title", nil, asUser("alice")), http.StatusOK)
}

func TestCursorAnchorKeepsBeforeListScope(t *testing.T) {
	ch, _ := covItems(t, seqCursor, 5)
	addBeforeListWhere(ch, "seq >= $1", 2)
	wantCursorErr(t, ch, "/items?limit=2&cursor="+url.QueryEscape(pagination.EncodeCursor("id", "a")), "u1", http.StatusBadRequest, "cursor_anchor_gone")
}

func TestCursorAnchorSkipsSoftDeleted(t *testing.T) {
	ch, db := softDeleteSeqItems(t, seqCursor)
	mustExec(t, db, "INSERT INTO items (id, seq, name, deleted_at) VALUES ('a', 0, 'n', CURRENT_TIMESTAMP), ('b', 1, 'n', NULL), ('c', 2, 'n', NULL)")
	wantCursorErr(t, ch, "/items?limit=1&cursor="+url.QueryEscape(pagination.EncodeCursor("id", "a")), "u1", http.StatusBadRequest, "cursor_anchor_gone")
}

func TestCursorUnprojectedColumnStaysOffRows(t *testing.T) {
	ch, _ := newTestHandler(t, entity.EntityConfig{
		Name: "items", Table: "items", Fields: []schema.Field{strField("name")},
		Pagination: &entity.PaginationConfig{CursorField: "created_at"},
	}.WithTimestamps(true), `CREATE TABLE items (id TEXT PRIMARY KEY, name TEXT, created_at TIMESTAMP, updated_at TIMESTAMP)`)
	for _, id := range []string{"a", "b", "c"} {
		_, err := ch.CreateOne(context.Background(), map[string]any{"id": id, "name": "n"})
		mustNoErr(t, err)
	}
	page := cursorPageWithToken(t, ch, "/items?limit=2&fields=name&cursor=", "u1")
	if !page.HasMore {
		t.Fatal("first page missing HasMore")
	}
	for _, row := range page.Data {
		if _, ok := row["created_at"]; ok {
			t.Fatalf("?fields=name row carried cursor column: %v", row)
		}
	}
	next := cursorPageOK(t, ch, "/items?limit=2&fields=name&cursor="+url.QueryEscape(page.Cursor), "u1")
	if len(next.Data) != 1 || next.Data[0]["id"] == page.Data[0]["id"] || next.Data[0]["id"] == page.Data[1]["id"] {
		t.Fatalf("second page = %v, want third row", next.Data)
	}
}

func TestCursorAfterListSeesWhere(t *testing.T) {
	ch, _ := covItems(t, seqCursor, 3)
	addBeforeListWhere(ch, "seq >= $1", 0)
	var seen []int
	ch.Hooks.RegisterHook(hook.AfterList, func(_ context.Context, data any) error {
		seen = append(seen, len(data.(*hook.ListPayload).Where))
		return nil
	})
	for _, q := range []string{"limit=2", "limit=2&cursor="} {
		wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/items?"+q, nil, asUser("u1")), http.StatusOK)
	}
	if !slices.Equal(seen, []int{1, 1}) {
		t.Fatalf("AfterList saw Where lengths %v, want [1 1]", seen)
	}
}

func TestSingleFieldCursorRefusesComposite(t *testing.T) {
	if _, err := decodeCursorAny(pagination.EncodeMultiCursor([]string{"id", "seq"}, map[string]any{"id": "a", "seq": 1}), []string{"id"}); err == nil {
		t.Fatal("one-column cursor accepted composite token")
	}
	_, err := decodeCursorAny(pagination.EncodeCursor("id", "a"), []string{"id"})
	mustNoErr(t, err)
}

func TestReadPagesAreNoStore(t *testing.T) {
	ch, _ := covItems(t, seqCursor, 3)
	for _, q := range []string{"limit=2", "limit=2&cursor=", "stream=true"} {
		rec := doHTTP(t, ch.List(), http.MethodGet, "/items?"+q, nil, asUser("u1"))
		if got := rec.Header().Get("Cache-Control"); rec.Code != http.StatusOK || got != "no-store" {
			t.Errorf("?%s = %d, Cache-Control %q, want 200 no-store", q, rec.Code, got)
		}
	}
	req := buildTestRequest(t, http.MethodGet, "/items", nil, asUser("u1"))
	rec := httptest.NewRecorder()
	ch.ServeStreamingList(req.Context(), rec, req, []string{"id"}, nil, nil, nil, 1, 10, nil)
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("direct stream Cache-Control %q, want no-store", got)
	}
}

func TestStreamTrashedGateReadsRequestUser(t *testing.T) {
	ch, db := softDeleteSeqItems(t)
	mustExec(t, db, "INSERT INTO items (id, seq, name, deleted_at) VALUES ('a', 0, 'n', CURRENT_TIMESTAMP), ('b', 1, 'n', NULL)")
	req := buildTestRequest(t, http.MethodGet, "/items?trashed=true", nil, asUser("u1"))
	rec := httptest.NewRecorder()
	ch.ServeStreamingList(context.Background(), rec, req, []string{"id"}, nil, nil, nil, 1, 10, nil)
	env := decodeJSON[ListResponse](t, rec)
	if env.Total != 2 || len(env.Data) != 2 {
		t.Fatalf("trashed stream = total %d, %d rows, want 2 and 2", env.Total, len(env.Data))
	}
}

func TestCursorTakenBeforeIncludes(t *testing.T) {
	hs, _, db := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "users", Table: "users", Fields: []schema.Field{strField("name")}}.WithTimestamps(false),
		entity.EntityConfig{
			Name: "posts", Table: "posts", Fields: []schema.Field{strField("author", true)},
			Relations:  []entity.Relation{entity.BelongsTo("author", "users", "author")},
			Pagination: &entity.PaginationConfig{CursorField: "author"},
		}.WithTimestamps(false),
	}, `CREATE TABLE users (id TEXT PRIMARY KEY, name TEXT)`, `CREATE TABLE posts (id TEXT PRIMARY KEY, author TEXT NOT NULL)`)
	mustExec(t, db, "INSERT INTO users (id, name) VALUES ('u1','a'),('u2','b'),('u3','c')")
	mustExec(t, db, "INSERT INTO posts (id, author) VALUES ('p1','u1'),('p2','u2'),('p3','u3')")
	page := cursorPageWithToken(t, hs["posts"], "/posts?limit=2&include=author&cursor=", "u1")
	if _, isObject := page.Data[0]["author"].(map[string]any); !isObject {
		t.Fatalf("include did not replace author: %v", page.Data[0])
	}
	wantSingleRowID(t, cursorPageOK(t, hs["posts"], "/posts?limit=2&include=author&cursor="+url.QueryEscape(page.Cursor), "u1"), "p3")
}
