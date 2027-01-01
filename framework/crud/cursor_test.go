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
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/pagination"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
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

func deepItems(t *testing.T, table string, seedN int, muts ...func(*entity.EntityConfig)) (*CrudHandler, *sql.DB) {
	t.Helper()
	cfg := makeEntityConfig(table, table, "user_id", []schema.Field{strField("user_id", true), strField("title")}, muts...)
	ch, db := newTestHandler(t, cfg, `CREATE TABLE `+table+` (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT)`)
	ch.Hooks = hook.NewHookRegistry()
	for i := range seedN {
		seedRows(t, db, table, []map[string]any{{"id": fmt.Sprintf("%s-%d", table, i), "user_id": "alice", "title": fmt.Sprintf("item %d", i)}})
	}
	return ch, db
}

func dpParsePage(path string, maxLimit int) (int, int) {
	return parsePaginationValues(httptest.NewRequest(http.MethodGet, path, nil).URL.Query(), maxLimit)
}

func requireNot500(t *testing.T, rr *httptest.ResponseRecorder, category, desc string) {
	t.Helper()
	if rr.Code == http.StatusInternalServerError {
		body := rr.Body.String()
		if len(body) > 120 {
			body = body[:120] + "…"
		}
		t.Fatalf("SECURITY: [%s] handler returned 500 (body: %s). Attack: %s", category, body, desc)
	}
}

func assertNotCommitted(t *testing.T, rr *httptest.ResponseRecorder, label string) {
	t.Helper()
	var resp BatchResponse
	if json.Unmarshal(rr.Body.Bytes(), &resp) == nil && resp.Committed {
		t.Errorf("SECURITY: [batch] %s committed=true", label)
	}
}

func batchEmptyPayloadRejected(t *testing.T, table, method, path, body, desc string, serve func(*CrudHandler) http.HandlerFunc) {
	t.Helper()
	t.Parallel()
	ch, _ := deepItems(t, table, 0)
	assertStatus(t, doHTTP(t, serve(ch), method, path, body, asUser("alice")), http.StatusBadRequest, "batch", desc)
}

func sqlInjectionLeavesTableIntact(t *testing.T, table, path, category, via, attack, _ string) {
	t.Helper()
	t.Parallel()
	ch, db := deepItems(t, table, 1)
	doHTTP(t, ch.List(), http.MethodGet, path, nil, asUser("alice"))
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&count); err != nil {
		t.Errorf("SECURITY: [%s] SQL injection via %s dropped table: %v. Attack: %s", category, via, err, attack)
	}
}

func nestedFilterPosts(t *testing.T, prefix string) (*CrudHandler, *sql.DB) {
	t.Helper()
	posts, users := prefix+"_posts", prefix+"_users"
	cfg := makeEntityConfig(posts, posts, "user_id", []schema.Field{strField("user_id", true), strField("title")}, func(c *entity.EntityConfig) {
		c.Relations = []entity.Relation{{Name: "author", Type: entity.RelManyToOne, Entity: users, ForeignKey: []string{"author_id"}}}
	})
	return newTestHandler(t, cfg,
		`CREATE TABLE `+posts+` (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT, author_id TEXT)`,
		`CREATE TABLE `+users+` (id TEXT PRIMARY KEY, name TEXT)`)
}

// --- Pagination attacks ---

func TestPagination_NegativePage(t *testing.T) {
	t.Parallel()
	if page, _ := dpParsePage("/items?page=-1", 0); page != 1 {
		t.Errorf("SECURITY: [pagination] page=-1 returned %d, want 1", page)
	}
}

func TestPagination_ZeroPage(t *testing.T) {
	t.Parallel()
	if page, _ := dpParsePage("/items?page=0", 0); page != 1 {
		t.Errorf("SECURITY: [pagination] page=0 returned %d, want 1", page)
	}
}

func TestPagination_HugePage(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "posts", 1)
	rr := doHTTP(t, ch.List(), http.MethodGet, "/posts?page=50", nil, asUser("alice"))
	wantStatus(t, rr, http.StatusOK)
	if resp := decodeListResponse(t, rr.Body.String()); len(resp.Data) != 0 {
		t.Errorf("SECURITY: [pagination] page=50 returned %d rows, want 0", len(resp.Data))
	}
	wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/posts?page=999999", nil, asUser("alice")), http.StatusBadRequest)
}

func TestPagination_NegativePerPage(t *testing.T) {
	t.Parallel()
	if _, perPage := dpParsePage("/items?limit=-1", 0); perPage <= 0 {
		t.Errorf("SECURITY: [pagination] limit=-1 returned %d, want >0", perPage)
	}
}

func TestPagination_ZeroPerPage(t *testing.T) {
	t.Parallel()
	if _, perPage := dpParsePage("/items?limit=0", 0); perPage <= 0 {
		t.Errorf("SECURITY: [pagination] limit=0 returned %d, want >0", perPage)
	}
}

func TestPagination_MaxListLimitEnforced(t *testing.T) {
	t.Parallel()
	if _, perPage := dpParsePage("/items?limit=1000", 10); perPage == 1000 {
		t.Errorf("SECURITY: [pagination] MaxListLimit=10 bypassed with perPage=1000")
	}
}

func TestPagination_OffsetOverflow(t *testing.T) {
	t.Parallel()
	if strconv.IntSize < 64 {
		t.Skip("TestListRefusesOverflowingPage covers the list; this product needs a 64-bit int")
	}
	page, perPage := dpParsePage("/items?page=2147483647&limit=100", 0)
	if offset := (page - 1) * perPage; offset < 0 {
		t.Errorf("SECURITY: [pagination] offset overflow: page=%d perPage=%d offset=%d", page, perPage, offset)
	}
}

func TestPagination_NonNumericPage(t *testing.T) {
	t.Parallel()
	if page, _ := dpParsePage("/items?page=abc", 0); page != 1 {
		t.Errorf("SECURITY: [pagination] page=abc returned %d, want 1", page)
	}
}

func TestPagination_NonNumericPerPage(t *testing.T) {
	t.Parallel()
	if _, perPage := dpParsePage("/items?limit=xyz", 0); perPage <= 0 {
		t.Errorf("SECURITY: [pagination] limit=xyz returned %d, want >0", perPage)
	}
}

func TestPagination_TotalPagesRounding(t *testing.T) {
	ch, _ := deepItems(t, "round_items", 3)
	rr := doHTTP(t, ch.List(), http.MethodGet, "/round_items?limit=2", nil, asUser("alice"))
	wantStatus(t, rr, http.StatusOK)
	if resp := decodeListResponse(t, rr.Body.String()); resp.TotalPages != 2 {
		t.Errorf("SECURITY: [pagination] total=3 perPage=2 -> totalPages=%d, want 2", resp.TotalPages)
	}
}

// --- Cursor attacks ---

func TestCursor_MalformedBase64(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "cursor_items", 0)
	requireNot500(t, doHTTP(t, ch.List(), http.MethodGet, "/cursor_items?cursor=this-is-not-base64!!!", nil, asUser("alice")), "cursor", "malformed base64 cursor")
}

func TestCursor_TamperedSignature(t *testing.T) {
	t.Parallel()
	valid := pagination.EncodeCursor("id", "some-id")
	tampered := valid[:len(valid)-2] + "XX"
	if _, _, err := pagination.DecodeCursor(tampered); err == nil {
		if _, err2 := decodeCursorAny(tampered, []string{"id"}); err2 == nil {
			t.Errorf("SECURITY: [cursor] tampered cursor %q accepted by decodeCursorAny", tampered)
		}
	}
}

func TestCursor_EmptyCursor(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "ec_items", 2)
	rr := doHTTP(t, ch.List(), http.MethodGet, "/ec_items?cursor=", nil, asUser("alice"))
	wantStatus(t, rr, http.StatusOK)
	body := decodeJSON[map[string]any](t, rr)
	if arr, ok := body["data"].([]any); !ok || len(arr) == 0 {
		t.Errorf("SECURITY: [cursor] empty cursor returned empty/missing data: %v", body)
	}
}

func TestCursor_SQLInjectionInCursor(t *testing.T) {
	t.Parallel()
	ch, db := deepItems(t, "sqli_cursor", 1)
	mal := pagination.EncodeCursor("id", "1 OR 1=1; DROP TABLE sqli_cursor;--")
	requireNot500(t, doHTTP(t, ch.List(), http.MethodGet, "/sqli_cursor?cursor="+mal, nil, asUser("alice")), "cursor", "SQL payload in cursor")
	w2RowCount(t, db, "sqli_cursor", "", 1)
}

func TestCursor_ExpiredCursor(t *testing.T) {
	t.Parallel()
	if _, _, err := pagination.DecodeCursor(pagination.EncodeCursor("id", "old-deleted-id")); err != nil {
		t.Errorf("SECURITY: [cursor] old cursor failed to decode: %v", err)
	}
}

func TestCursor_FieldsNotInEntity(t *testing.T) {
	t.Parallel()
	if decoded, err := decodeCursorAny(pagination.EncodeCursor("nonexistent_column", "value"), []string{"id"}); err == nil {
		t.Fatalf("foreign cursor field accepted: %#v", decoded)
	}
}

func TestCursor_ReverseDirectionPreservesScope(t *testing.T) {
	t.Parallel()
	ch, db := deepItems(t, "rev_cursor", 0)
	seedRows(t, db, "rev_cursor", []map[string]any{
		{"id": "rc-1", "user_id": "alice", "title": "alice visible"},
		{"id": "rc-2", "user_id": "bob", "title": "bob secret"},
	})
	rr := doHTTP(t, ch.List(), http.MethodGet, "/rev_cursor?cursor=&direction=backward", nil, asUser("alice"))
	wantStatus(t, rr, http.StatusOK)
	assertBodyNotContains(t, rr, "bob secret", "cursor", "backward cursor leaks other users' data")
}

func TestCursor_LimitEnforced(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "cl_items", 10, func(c *entity.EntityConfig) { c.Pagination = &entity.PaginationConfig{MaxListLimit: 3} })
	rr := doHTTP(t, ch.List(), http.MethodGet, "/cl_items?cursor=&limit=100", nil, asUser("alice"))
	wantStatus(t, rr, http.StatusOK)
	if data, _ := decodeJSON[map[string]any](t, rr)["data"].([]any); len(data) > 3 {
		t.Fatalf("cursor path bypassed MaxListLimit: got %d rows, want <=3", len(data))
	}
}

func TestCursor_IncludeNotInCursor(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "ic_items", 2)
	requireNot500(t, doHTTP(t, ch.List(), http.MethodGet, "/ic_items?cursor=&include=nonexistent", nil, asUser("alice")), "cursor", "unknown include crashes cursor path")
}

func TestCursor_ConcurrentCursorRequests(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "cc_items", 5)
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Add(1)
		go func(iter int) {
			defer wg.Done()
			if rr := doHTTP(t, ch.List(), http.MethodGet, "/cc_items?cursor=", nil, asUser("alice")); rr.Code != http.StatusOK {
				t.Errorf("SECURITY: [cursor] concurrent cursor %d returned %d", iter, rr.Code)
			}
		}(i)
	}
	wg.Wait()
}

// --- Batch operation attacks ---

func TestBatchCreate_EmptyArray(t *testing.T) {
	batchEmptyPayloadRejected(t, "bc_items", http.MethodPost, "/bc_items/_batch", `{"items":[]}`, "empty items array in batch create", (*CrudHandler).BatchCreate)
}

func TestBatchCreate_OversizedArray(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "bo_items", 0)
	items := make([]map[string]string, 101)
	for i := range items {
		items[i] = map[string]string{"title": fmt.Sprintf("item-%d", i)}
	}
	rr := doHTTP(t, ch.BatchCreate(), http.MethodPost, "/bo_items/_batch", map[string]any{"items": items}, asUser("alice"))
	assertStatus(t, rr, http.StatusBadRequest, "batch", "101 items exceeds MaxBatchSize=100")
}

func TestBatchCreate_MixedValidInvalid(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "mi_items", strField("title", true), strField("email"))
	rr := doHTTP(t, ch.BatchCreate(), http.MethodPost, "/mi_items/_batch", `{"items":[{"title":"valid"},{"title":""}]}`, asUser("alice"))
	assertNotCommitted(t, rr, "mixed valid/invalid batch")
	w2RowCount(t, db, "mi_items", "", 0)
}

func TestBatchCreateAllocatesUniqueIDs(t *testing.T) {
	t.Parallel()
	ch, db := deepItems(t, "dup_items", 0)
	wantStatus(t, doHTTP(t, ch.BatchCreate(), http.MethodPost, "/dup_items/_batch", `{"items":[{"title":"dup"},{"title":"dup"}]}`, asUser("alice")), http.StatusOK)
	var count, distinct int
	mustNoErr(t, db.QueryRow("SELECT COUNT(*), COUNT(DISTINCT id) FROM dup_items WHERE user_id = 'alice' AND title = 'dup'").Scan(&count, &distinct))
	if count != 2 || distinct != 2 {
		t.Fatalf("duplicate-content batch stored %d rows and %d distinct IDs, want 2/2", count, distinct)
	}
}

func TestBatchUpdate_IDMismatch(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "bu_items", 0)
	assertNotCommitted(t, doHTTP(t, ch.BatchUpdate(), http.MethodPatch, "/bu_items/_batch", `{"items":[{"title":"no id here"}]}`, asUser("alice")), "batch update without IDs")
}

func TestBatchUpdate_NonexistentIDs(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "bn_items", 0)
	rr := doHTTP(t, ch.BatchUpdate(), http.MethodPatch, "/bn_items/_batch", `{"items":[{"id":"nonexistent-xyz","title":"hacked"}]}`, asUser("alice"))
	requireNot500(t, rr, "batch", "batch update with nonexistent ID")
	assertNotCommitted(t, rr, "batch update with nonexistent ID")
}

func TestBatchDelete_EmptyIDList(t *testing.T) {
	batchEmptyPayloadRejected(t, "bd_items", http.MethodDelete, "/bd_items/_batch", `{"ids":[]}`, "empty ids array in batch delete", (*CrudHandler).BatchDelete)
}

func TestBatchDelete_NonexistentIDs(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "bdn_items", 0)
	rr := doHTTP(t, ch.BatchDelete(), http.MethodDelete, "/bdn_items/_batch", `{"ids":["ghost-1","ghost-2"]}`, asUser("alice"))
	requireNot500(t, rr, "batch", "batch delete with nonexistent IDs")
	assertNotCommitted(t, rr, "batch delete with nonexistent IDs")
}

func TestBatchCreate_HookRollback(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "hr_items", strField("title", true))
	ch.Hooks.RegisterHook(hook.BeforeCreate, func(_ context.Context, payload any) error {
		if body, ok := payload.(map[string]any); ok {
			if title, _ := body["title"].(string); strings.Contains(title, "blocked") {
				return fmt.Errorf("title contains blocked word")
			}
		}
		return nil
	})
	rr := doHTTP(t, ch.BatchCreate(), http.MethodPost, "/hr_items/_batch", `{"items":[{"title":"safe"},{"title":"blocked content"}]}`, asUser("alice"))
	w2RowCount(t, db, "hr_items", "", 0)
	assertNotCommitted(t, rr, "hook rejection batch")
}

func TestBatchUpdate_OwnerScopeEnforced(t *testing.T) {
	t.Parallel()
	ch, db := deepItems(t, "bou_items", 0)
	seedRows(t, db, "bou_items", []map[string]any{
		{"id": "bou-alice", "user_id": "alice", "title": "alice original"},
		{"id": "bou-bob", "user_id": "bob", "title": "bob original"},
	})
	doHTTP(t, ch.BatchUpdate(), http.MethodPatch, "/bou_items/_batch",
		`{"items":[{"id":"bou-alice","title":"alice updated"},{"id":"bou-bob","title":"bob hacked"}]}`, asUser("alice"))
	if title := w2QueryStr(t, db, "SELECT title FROM bou_items WHERE id = ?", "bou-bob"); title == "bob hacked" {
		t.Errorf("SECURITY: [batch] batch update modified other user's record")
	}
}

// --- Include / relation attacks ---

func TestInclude_DeeplyNested(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "dn_items", 0)
	requireNot500(t, doHTTP(t, ch.List(), http.MethodGet, "/dn_items?include=a.b.c.d.e.f", nil, asUser("alice")), "include", "deeply nested include")
}

func TestInclude_CircularRelation(t *testing.T) {
	t.Parallel()
	cfg := makeEntityConfig("circular_items", "circular_items", "user_id", []schema.Field{strField("user_id", true), strField("title")}, func(c *entity.EntityConfig) {
		c.Relations = []entity.Relation{
			{Name: "parent", Type: entity.RelManyToOne, Entity: "circular_items", ForeignKey: []string{"parent_id"}},
			{Name: "children", Type: entity.RelHasMany, Entity: "circular_items", ForeignKey: []string{"parent_id"}},
		}
	})
	ch, _ := newTestHandler(t, cfg, `CREATE TABLE circular_items (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT, parent_id TEXT)`)
	requireNot500(t, doHTTP(t, ch.List(), http.MethodGet, "/circular_items?include=parent.children", nil, asUser("alice")), "include", "circular relation include")
}

func TestInclude_NonexistentRelation(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "nr_items", 0)
	if rr := doHTTP(t, ch.List(), http.MethodGet, "/nr_items?include=nonexistent_relation", nil, asUser("alice")); rr.Code == http.StatusOK {
		t.Errorf("SECURITY: [include] unknown relation returned 200")
	}
}

func TestInclude_SQLInjectionInRelationName(t *testing.T) {
	sqlInjectionLeavesTableIntact(t, "sqli_items", "/sqli_items?include=users%3BDROP%20TABLE%20sqli_items", "include", "include parameter", "relation name SQL payload", "include")
}

func TestInclude_SensitiveRelationNotExposed(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "sr_items", strField("title"), schema.Field{Name: "password_hash", Type: schema.String, Hidden: true})
	seedRows(t, db, "sr_items", []map[string]any{{"id": "sr-1", "user_id": "alice", "title": "visible", "password_hash": "super_secret_hash"}})
	rr := doHTTP(t, ch.List(), http.MethodGet, "/sr_items", nil, asUser("alice"))
	wantStatus(t, rr, http.StatusOK)
	assertBodyNotContains(t, rr, "super_secret_hash", "include", "hidden password_hash leaked")
}

func TestNestedFilter_SQLInjection(t *testing.T) {
	t.Parallel()
	ch, db := nestedFilterPosts(t, "nf")
	doHTTP(t, ch.List(), http.MethodGet, "/nf_posts?author.name=Robert%27%29%3BDROP%20TABLE%20nf_users%3B--", nil, asUser("alice"))
	w2RowCount(t, db, "nf_users", "", 0)
}

func TestNestedFilter_DeeplyNested(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "dnf_items", 0)
	wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/dnf_items?a.b.c.d.e=value", nil, asUser("alice")), http.StatusBadRequest)
}

func TestNestedFilter_NonexistentField(t *testing.T) {
	t.Parallel()
	ch, _ := nestedFilterPosts(t, "nff")
	usersEnt := entity.Define("nff_users", entity.EntityConfig{Table: "nff_users", Fields: []schema.Field{strField("name")}}.WithTimestamps(false))
	ch.Registry = stubRegistry{byName: map[string]*entity.Entity{"nff_users": usersEnt}}
	wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/nff_posts?author.nonexistent_field=value", nil, asUser("alice")), http.StatusBadRequest)
}

func TestInclude_LimitBypassViaInclude(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "lbv_items", 5, func(c *entity.EntityConfig) { c.Pagination = &entity.PaginationConfig{MaxListLimit: 2} })
	if rr := doHTTP(t, ch.List(), http.MethodGet, "/lbv_items?limit=100&include=nonexistent", nil, asUser("alice")); rr.Code == http.StatusOK {
		if resp := decodeListResponse(t, rr.Body.String()); len(resp.Data) > 2 {
			t.Errorf("SECURITY: [include] MaxListLimit=2 bypassed with %d rows", len(resp.Data))
		}
	}
}

func TestInclude_CountQueryExcludesRelations(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "cq_items", 3)
	rr := doHTTP(t, ch.List(), http.MethodGet, "/cq_items", nil, asUser("alice"))
	wantStatus(t, rr, http.StatusOK)
	if resp := decodeListResponse(t, rr.Body.String()); resp.Total != 3 {
		t.Errorf("SECURITY: [include] count query total=%d, want 3", resp.Total)
	}
}

// --- Streaming / list attacks ---

func TestStreaming_ContentTypeSet(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "ct_items", 2)
	rr := doHTTP(t, ch.List(), http.MethodGet, "/ct_items?stream=true", nil, asUser("alice"))
	wantStatus(t, rr, http.StatusOK)
	if ct := rr.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("SECURITY: [streaming] Content-Type=%q, want application/json", ct)
	}
}

func TestStreaming_LimitEnforced(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "sl_items", 10, func(c *entity.EntityConfig) { c.Pagination = &entity.PaginationConfig{MaxListLimit: 3} })
	rr := doHTTP(t, ch.List(), http.MethodGet, "/sl_items?stream=true&limit=1000", nil, asUser("alice"))
	wantStatus(t, rr, http.StatusOK)
	if itemCount := strings.Count(rr.Body.String(), `"title"`); itemCount > 3 {
		t.Fatalf("MaxListLimit unenforced in stream: ~%d rows, want <=3", itemCount)
	}
}

func TestStreaming_AbortedConnectionCleanup(t *testing.T) {
	t.Parallel()
	ch, db := deepItems(t, "ac_items", 5)
	ctx, cancel := context.WithCancel(context.Background())
	req := buildTestRequest(t, http.MethodGet, "/ac_items?stream=true", nil, asUser("alice")).WithContext(ctx)
	rr, done := httptest.NewRecorder(), make(chan struct{})
	go func() { defer close(done); ch.List()(rr, req) }()
	time.Sleep(10 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Errorf("SECURITY: [streaming] handler did not return after context cancel")
	}
	w2RowCount(t, db, "ac_items", "", 5)
}

func TestStreaming_ConcurrentStreams(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "cs_items", 3)
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if rr := doHTTP(t, ch.List(), http.MethodGet, "/cs_items?stream=true", nil, asUser("alice")); rr.Code != http.StatusOK {
				t.Errorf("SECURITY: [streaming] concurrent stream returned %d", rr.Code)
			}
		})
	}
	wg.Wait()
}

func TestList_SortInjection(t *testing.T) {
	sqlInjectionLeavesTableIntact(t, "si_items", "/si_items?sort=name%3BDROP%20TABLE%20si_items", "list", "?sort=", "sort parameter SQL payload", "sort")
}

func TestList_FilterInjection(t *testing.T) {
	sqlInjectionLeavesTableIntact(t, "fi_items", "/fi_items?title=Robert%27%29%3BDROP%20TABLE%20fi_items%3B--", "list", "?title=", "filter value SQL payload", "filter")
}

func TestList_FieldsParameterSQLInjection(t *testing.T) {
	sqlInjectionLeavesTableIntact(t, "fpi_items", "/fpi_items?fields=id%2Ctitle%3BDROP%20TABLE%20fpi_items", "list", "?fields=", "fields parameter SQL payload", "fields")
}

func TestList_WhereClauseFromHook(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "hc_items", strField("title"), strField("category"))
	ch.Hooks.RegisterHook(hook.BeforeList, func(_ context.Context, payload any) error {
		if lp, ok := payload.(*hook.ListPayload); ok {
			lp.AddWhere("category = $1", "public")
		}
		return nil
	})
	seedRows(t, db, "hc_items", []map[string]any{
		{"id": "hc-1", "user_id": "alice", "title": "public doc", "category": "public"},
		{"id": "hc-2", "user_id": "alice", "title": "private doc", "category": "private"},
	})
	rr := doHTTP(t, ch.List(), http.MethodGet, "/hc_items", nil, asUser("alice"))
	wantStatus(t, rr, http.StatusOK)
	resp := decodeListResponse(t, rr.Body.String())
	if len(resp.Data) == 0 {
		t.Errorf("SECURITY: [list] hook WHERE returned 0 rows, want public row")
	}
	for _, row := range resp.Data {
		if cat, ok := row["category"]; ok && cat != "public" {
			t.Errorf("SECURITY: [list] hook WHERE leaked category=%v", cat)
		}
	}
}

func TestList_ConcurrentOwnerScope(t *testing.T) {
	t.Parallel()
	ch, db := deepItems(t, "co_items", 0)
	seedRows(t, db, "co_items", []map[string]any{
		{"id": "co-alice-1", "user_id": "alice", "title": "alice secret"},
		{"id": "co-bob-1", "user_id": "bob", "title": "bob secret"},
	})
	var wg sync.WaitGroup
	for _, pair := range [][2]string{{"alice", "bob secret"}, {"bob", "alice secret"}} {
		for range 20 {
			wg.Add(1)
			go func(uid, forbidden string) {
				defer wg.Done()
				rr := doHTTP(t, ch.List(), http.MethodGet, "/co_items", nil, asUser(uid))
				if rr.Code != http.StatusOK {
					t.Errorf("SECURITY: [list] concurrent list for %q returned %d", uid, rr.Code)
					return
				}
				assertBodyNotContains(t, rr, forbidden, "list", "concurrent list leaks other user's data")
			}(pair[0], pair[1])
		}
	}
	wg.Wait()
}

func TestList_EmptyResultValidJSON(t *testing.T) {
	t.Parallel()
	ch, _ := deepItems(t, "ej_items", 0)
	rr := doHTTP(t, ch.List(), http.MethodGet, "/ej_items", nil, asUser("alice"))
	wantStatus(t, rr, http.StatusOK)
	resp := decodeListResponse(t, rr.Body.String())
	if resp.Data == nil || resp.Total != 0 {
		t.Errorf("SECURITY: [list] empty result data=%v total=%d, want []/0", resp.Data, resp.Total)
	}
}

func edgeOwned(t *testing.T, table string, extra ...schema.Field) (*CrudHandler, *sql.DB) {
	t.Helper()
	fields := append([]schema.Field{strField("user_id", true)}, extra...)
	cols := []string{"id TEXT PRIMARY KEY", "user_id TEXT NOT NULL"}
	for _, f := range extra {
		if f.Name == "id" || f.Name == "user_id" {
			continue
		}
		colType := "TEXT"
		if f.Type == schema.Int || f.Type == schema.Bool {
			colType = "INTEGER"
		}
		if f.Unique {
			colType += " UNIQUE"
		}
		cols = append(cols, f.Name+" "+colType)
	}
	ch, db := newTestHandler(t, makeEntityConfig(table, table, "user_id", fields), "CREATE TABLE "+table+" ("+strings.Join(cols, ", ")+")")
	ch.Hooks = hook.NewHookRegistry()
	return ch, db
}

func edgeNoPanic(t *testing.T, label string, fn func()) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("SECURITY: %s caused panic: %v", label, r)
		}
	}()
	fn()
}

func probeNot500(t *testing.T, table string, fields []schema.Field, method, path, body, pathID, label string, serve func(*CrudHandler) http.HandlerFunc) {
	t.Helper()
	t.Parallel()
	ch, _ := edgeOwned(t, table, fields...)
	opts := []reqOpt{asUser("alice")}
	if pathID != "" {
		opts = append(opts, withPathID(pathID))
	}
	if rr := doHTTP(t, serve(ch), method, path, body, opts...); rr.Code == http.StatusInternalServerError {
		t.Errorf("SECURITY: %s returned 500: %s", label, rr.Body.String())
	}
}

func mockJSONRouter(got *url.Values, called *bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if called != nil {
			*called = true
		}
		*got = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[],"total":0}`))
	}
}

// --- Create operation attacks ---

func TestCreate_NullByteInField(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "posts", strField("title", true), strField("body"))
	rr := doHTTP(t, ch.Create(), http.MethodPost, "/posts", "{\"title\":\"hello\\x00world\",\"body\":\"safe content\"}", asUser("alice"))
	if rr.Code != http.StatusCreated && rr.Code != http.StatusBadRequest {
		t.Errorf("SECURITY: [create] null-byte caused status %d, want 201 or 400", rr.Code)
	}
}

func TestCreate_UnderscorePrefixFields(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "items", strField("name"))
	rr := doHTTP(t, ch.Create(), http.MethodPost, "/items", `{"name":"test","_internal_flag":"true","_role":"admin"}`, asUser("alice"))
	wantStatus(t, rr, http.StatusCreated)
	for k := range decodeJSON[map[string]any](t, rr) {
		if strings.HasPrefix(k, "_internal") || strings.HasPrefix(k, "_role") {
			t.Errorf("SECURITY: [create] underscore-prefixed field %q leaked into response", k)
		}
	}
}

func TestCreate_ReadOnlyFieldIgnored(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "accounts", schema.Field{Name: "role", Type: schema.String, ReadOnly: true}, schema.Field{Name: "credit_limit", Type: schema.String, ReadOnly: true})
	if rr := doHTTP(t, ch.Create(), http.MethodPost, "/accounts", `{"role":"admin","credit_limit":"999999"}`, asUser("alice")); rr.Code == http.StatusCreated {
		var role sql.NullString
		mustNoErr(t, db.QueryRow("SELECT role FROM accounts LIMIT 1").Scan(&role))
		if role.Valid && role.String == "admin" {
			t.Errorf("SECURITY: [create] read-only field 'role' persisted as 'admin'")
		}
	}
}

func TestCreate_AutoGenerateNotOverridden(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "tokens",
		schema.Field{Name: "id", Type: schema.String, AutoGenerate: schema.AutoUUID},
		schema.Field{Name: "created_at", Type: schema.String, AutoGenerate: schema.AutoTimestamp},
		strField("token"))
	rr := doHTTP(t, ch.Create(), http.MethodPost, "/tokens", `{"id":"i-predict-this","created_at":"1900-01-01T00:00:00Z","token":"mytoken"}`, asUser("alice"))
	if rr.Code == http.StatusCreated {
		var resp map[string]any
		if json.Unmarshal(rr.Body.Bytes(), &resp) == nil {
			if id, _ := resp["id"].(string); id == "i-predict-this" {
				t.Errorf("SECURITY: [create] auto-generated id overridden by client")
			}
			if created, _ := resp["created_at"].(string); strings.HasPrefix(created, "1900") {
				t.Errorf("SECURITY: [create] auto-generated created_at overridden by client")
			}
		}
	}
}

func TestCreate_EmptyJSONBody(t *testing.T) {
	probeNot500(t, "notes", []schema.Field{strField("title", true)}, http.MethodPost, "/notes", `{}`, "", "[create] empty JSON body", (*CrudHandler).Create)
}

func TestCreate_InvalidJSONBody(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "notes", strField("title"))
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/notes", `{invalid json!!!`, asUser("alice")), http.StatusBadRequest)
}

func TestCreate_FieldValueTooLong(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "docs", strField("content"))
	body, err := json.Marshal(map[string]string{"content": strings.Repeat("A", 1<<20)})
	mustNoErr(t, err)
	var rr *httptest.ResponseRecorder
	edgeNoPanic(t, "[create] 1 MB field", func() { rr = doHTTP(t, ch.Create(), http.MethodPost, "/docs", body, asUser("alice")) })
	if rr != nil && rr.Code == http.StatusInternalServerError {
		t.Errorf("SECURITY: [create] 1 MB field returned 500")
	}
}

func TestCreate_NegativeIntForUnsignedField(t *testing.T) {
	t.Parallel()
	minZero := 0.0
	ch, db := edgeOwned(t, "counters", schema.Field{Name: "score", Type: schema.Int, Min: &minZero})
	if rr := doHTTP(t, ch.Create(), http.MethodPost, "/counters", `{"score":-42}`, asUser("alice")); rr.Code == http.StatusCreated {
		var score int
		mustNoErr(t, db.QueryRow("SELECT score FROM counters LIMIT 1").Scan(&score))
		if score < 0 {
			t.Errorf("SECURITY: [create] negative value %d persisted for Min=0 field", score)
		}
	}
}

func TestCreate_ArrayInsteadOfString(t *testing.T) {
	probeNot500(t, "tags", []schema.Field{strField("label")}, http.MethodPost, "/tags", `{"label":["malicious","array"]}`, "", "[create] array for string", (*CrudHandler).Create)
}

func TestCreate_DuplicateUniqueField(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "users", schema.Field{Name: "email", Type: schema.String, Unique: true})
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/users", `{"email":"alice@example.com"}`, asUser("alice")), http.StatusCreated)
	if rr2 := doHTTP(t, ch.Create(), http.MethodPost, "/users", `{"email":"alice@example.com"}`, asUser("alice")); rr2.Code == http.StatusInternalServerError {
		t.Errorf("SECURITY: [create] duplicate unique field returned 500: %s", rr2.Body.String())
	}
}

// --- Update operation attacks ---

func TestUpdate_PartialUpdatePreservesFields(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "profiles", strField("name"), strField("bio"))
	seedRows(t, db, "profiles", []map[string]any{{"id": "p1", "user_id": "alice", "name": "Alice", "bio": "original bio"}})
	if rr := doHTTP(t, ch.Update(), http.MethodPut, "/profiles/p1", `{"name":"New Name"}`, asUser("alice"), withPathID("p1")); rr.Code == http.StatusOK || rr.Code == http.StatusCreated {
		if bio := w2QueryStr(t, db, "SELECT bio FROM profiles WHERE id = ?", "p1"); bio != "original bio" {
			t.Errorf("SECURITY: [update] partial update erased bio: got %q", bio)
		}
	}
}

func TestUpdate_IDInBodyIgnored(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "records", strField("data"))
	seedRows(t, db, "records", []map[string]any{{"id": "rec-1", "user_id": "alice", "data": "original"}})
	doHTTP(t, ch.Update(), http.MethodPut, "/records/rec-1", `{"id":"rec-hijacked","data":"modified"}`, asUser("alice"), withPathID("rec-1"))
	w2RowCount(t, db, "records", "id = 'rec-1'", 1)
	w2RowCount(t, db, "records", "id = 'rec-hijacked'", 0)
}

func TestUpdate_ReadOnlyFieldChangeRejected(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "plans", schema.Field{Name: "tier", Type: schema.String, ReadOnly: true}, strField("max_storage"))
	seedRows(t, db, "plans", []map[string]any{{"id": "plan-1", "user_id": "alice", "tier": "free", "max_storage": "100"}})
	if rr := doHTTP(t, ch.Update(), http.MethodPut, "/plans/plan-1", `{"tier":"enterprise","max_storage":"unlimited"}`, asUser("alice"), withPathID("plan-1")); rr.Code == http.StatusOK || rr.Code == http.StatusCreated {
		if tier := w2QueryStr(t, db, "SELECT tier FROM plans WHERE id = ?", "plan-1"); tier == "enterprise" {
			t.Errorf("SECURITY: [update] read-only field 'tier' escalated to 'enterprise'")
		}
	}
}

func TestUpdate_EmptyBody(t *testing.T) {
	probeNot500(t, "notes", []schema.Field{strField("title")}, http.MethodPut, "/notes/any", `{}`, "any", "[update] empty body", (*CrudHandler).Update)
}

func TestUpdate_NonexistentID(t *testing.T) {
	probeNot500(t, "notes", []schema.Field{strField("title")}, http.MethodPut, "/notes/nonexistent-id-99999", `{"title":"hacked"}`, "nonexistent-id-99999", "[update] nonexistent ID", (*CrudHandler).Update)
}

func TestUpdate_MalformedJSON(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "notes", strField("title"))
	wantStatus(t, doHTTP(t, ch.Update(), http.MethodPut, "/notes/any", `{broken json!!}`, asUser("alice"), withPathID("any")), http.StatusBadRequest)
}

func TestUpdate_OwnerIDTamper(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "docs", strField("content"))
	seedRows(t, db, "docs", []map[string]any{{"id": "doc-1", "user_id": "alice", "content": "alice content"}})
	doHTTP(t, ch.Update(), http.MethodPut, "/docs/doc-1", `{"user_id":"bob","content":"stolen"}`, asUser("alice"), withPathID("doc-1"))
	if ownerID := w2QueryStr(t, db, "SELECT user_id FROM docs WHERE id = ?", "doc-1"); ownerID != "alice" {
		t.Errorf("SECURITY: [update] owner_id tampered to %q", ownerID)
	}
}

func TestUpdate_TenantIDTamper(t *testing.T) {
	t.Parallel()
	cfg := scopedEntity("tdata", "user_id", true, false, strField("tenant_id"), strField("name"))
	cfg.Fields = []schema.Field{strField("tenant_id"), strField("user_id", true), strField("name")}
	ch, db := newTestHandler(t, cfg, `CREATE TABLE tdata (id TEXT PRIMARY KEY, tenant_id TEXT, user_id TEXT NOT NULL, name TEXT)`)
	seedRows(t, db, "tdata", []map[string]any{{"id": "td-1", "tenant_id": "tenant-A", "user_id": "alice", "name": "secret data"}})
	doHTTP(t, ch.Update(), http.MethodPut, "/tdata/td-1", `{"tenant_id":"tenant-B","name":"leaked"}`, asUser("alice"), inTenant("tenant-A"), withPathID("td-1"))
	if tid := w2QueryStr(t, db, "SELECT tenant_id FROM tdata WHERE id = ?", "td-1"); tid != "tenant-A" {
		t.Errorf("SECURITY: [update] tenant_id tampered to %q", tid)
	}
}

func TestUpdate_DeletedRecord(t *testing.T) {
	t.Parallel()
	cfg := scopedEntity("sitems", "user_id", false, true, strField("title"))
	cfg.Fields = []schema.Field{strField("user_id", true), strField("title")}
	ch, db := newTestHandler(t, cfg, `CREATE TABLE sitems (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT, deleted_at TEXT)`)
	seedRows(t, db, "sitems", []map[string]any{{"id": "deleted-id", "user_id": "alice", "title": "original", "deleted_at": "2024-01-01T00:00:00Z"}})
	rr := doHTTP(t, ch.Update(), http.MethodPut, "/sitems/deleted-id", `{"title":"resurrected"}`, asUser("alice"), withPathID("deleted-id"))
	if rr.Code == http.StatusOK || rr.Code == http.StatusCreated {
		t.Errorf("SECURITY: [update] soft-deleted record was updated")
	}
	if title := w2QueryStr(t, db, "SELECT title FROM sitems WHERE id = ?", "deleted-id"); title != "original" {
		t.Errorf("SECURITY: [update] soft-deleted title mutated to %q", title)
	}
}

func TestUpdate_ConcurrentUpdates(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "counters", strField("value"))
	rr := doHTTP(t, ch.Create(), http.MethodPost, "/counters", `{"value":"initial"}`, asUser("alice"))
	wantStatus(t, rr, http.StatusCreated)
	id, _ := decodeSingleResponse(t, rr.Body.Bytes())["id"].(string)
	var wg sync.WaitGroup
	codes := [2]int{}
	for i, val := range []string{"update-A", "update-B"} {
		wg.Add(1)
		go func(idx int, v string) {
			defer wg.Done()
			codes[idx] = doHTTP(t, ch.Update(), http.MethodPut, "/counters/"+id, `{"value":"`+v+`"}`, asUser("alice"), withPathID(id)).Code
		}(i, val)
	}
	wg.Wait()
	if codes[0] == http.StatusInternalServerError || codes[1] == http.StatusInternalServerError {
		t.Errorf("SECURITY: [update] concurrent updates caused 500: %v", codes)
	}
}

// --- Delete operation attacks ---

func TestDelete_NonexistentID(t *testing.T) {
	probeNot500(t, "notes", []schema.Field{strField("title")}, http.MethodDelete, "/notes/nonexistent-99999", "", "nonexistent-99999", "[delete] nonexistent ID", (*CrudHandler).Delete)
}

func TestDelete_AlreadyDeleted(t *testing.T) {
	t.Parallel()
	cfg := scopedEntity("sdocs", "user_id", false, true, strField("title"))
	cfg.Fields = []schema.Field{strField("user_id", true), strField("title")}
	ch, _ := newTestHandler(t, cfg, `CREATE TABLE sdocs (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT, deleted_at TEXT)`)
	if rr := doHTTP(t, ch.Delete(), http.MethodDelete, "/sdocs/already-deleted", nil, asUser("alice"), withPathID("already-deleted")); rr.Code == http.StatusInternalServerError {
		t.Errorf("SECURITY: [delete] double-delete returned 500: %s", rr.Body.String())
	}
}

func TestDelete_EmptyID(t *testing.T) {
	probeNot500(t, "notes", []schema.Field{strField("title")}, http.MethodDelete, "/notes/", "", "", "[delete] empty ID", (*CrudHandler).Delete)
}

func TestDelete_SpecialCharsInID(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "files", strField("name"))
	for _, id := range []string{"1-or-1-eq-1", "1-drop-table", "..-etc-passwd", "script-alert-1", "日本語テスト"} {
		t.Run(id, func(t *testing.T) {
			var rr *httptest.ResponseRecorder
			edgeNoPanic(t, "[delete] special char ID "+id, func() {
				rr = doHTTP(t, ch.Delete(), http.MethodDelete, "/files/"+id, nil, asUser("alice"), withPathID(id))
			})
			if rr != nil && rr.Code == http.StatusInternalServerError {
				t.Errorf("SECURITY: [delete] special char ID %q returned 500", id)
			}
		})
	}
}

func TestDelete_OwnerScopeOnDelete(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "tasks", strField("title"))
	seedRows(t, db, "tasks", []map[string]any{{"id": "bob-task-1", "user_id": "bob", "title": "bob's task"}})
	wantStatus(t, doHTTP(t, ch.Delete(), http.MethodDelete, "/tasks/bob-task-1", nil, asUser("alice"), withPathID("bob-task-1")), http.StatusNotFound)
	w2RowCount(t, db, "tasks", "id = 'bob-task-1'", 1)
}

// --- MCP tool attacks ---

func TestMCP_ToolInputValidation(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "mcp_items", strField("name", true))
	_, err := ch.createTool(http.NewServeMux())(context.Background(), map[string]any{})
	mustErr(t, err)
}

func TestMCP_ToolSQLInjection(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "mcp_data", strField("name"))
	seedRows(t, db, "mcp_data", []map[string]any{{"id": "md-1", "user_id": "alice", "name": "normal data"}})
	_, _ = ch.listTool(http.NewServeMux())(context.Background(), map[string]any{
		"name": "normal data'; DROP TABLE mcp_data;--", "name_like": "'; DELETE FROM mcp_data;--",
	})
	w2RowCount(t, db, "mcp_data", "", 1)
}

func TestMCP_ToolExposesOnlyVisibleFields(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "secrets", strField("name"), schema.Field{Name: "api_key", Type: schema.String, Hidden: true})
	_ = ch.getTool(http.NewServeMux())
	props, ok := writeToolSchema(ch.Entity, nil)["properties"].(map[string]any)
	if !ok {
		t.Fatal("write schema has no properties")
	}
	if _, hasHidden := props["api_key"]; hasHidden {
		t.Errorf("SECURITY: [mcp] hidden field 'api_key' exposed in MCP write schema")
	}
}

func TestMCP_ToolRespectsOwnerScope(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "owned", strField("data"))
	_, err := ch.listTool(http.NewServeMux())(context.Background(), map[string]any{})
	mustErr(t, err)
}

func TestMCP_ToolRespectsTenantScope(t *testing.T) {
	t.Parallel()
	cfg := scopedEntity("titems", "user_id", true, false, strField("tenant_id"), strField("name"))
	cfg.Fields = []schema.Field{strField("tenant_id"), strField("user_id", true), strField("name")}
	ch, _ := newTestHandler(t, cfg, `CREATE TABLE titems (id TEXT PRIMARY KEY, tenant_id TEXT, user_id TEXT NOT NULL, name TEXT)`)
	_, err := ch.listTool(http.NewServeMux())(context.Background(), map[string]any{})
	mustErr(t, err)
}

func TestMCP_ToolCountDoesntLeak(t *testing.T) {
	t.Parallel()
	cfg := scopedEntity("tenant_records", "user_id", true, false, strField("tenant_id"), strField("val"))
	cfg.Fields = []schema.Field{strField("tenant_id"), strField("user_id", true), strField("val")}
	ch, db := newTestHandler(t, cfg, `CREATE TABLE tenant_records (id TEXT PRIMARY KEY, tenant_id TEXT, user_id TEXT NOT NULL, val TEXT)`)
	seedRows(t, db, "tenant_records", []map[string]any{
		{"id": "one", "tenant_id": "tenant-A", "user_id": "alice", "val": "first"},
		{"id": "two", "tenant_id": "tenant-A", "user_id": "alice", "val": "second"},
		{"id": "other-owner", "tenant_id": "tenant-A", "user_id": "bob", "val": "private"},
		{"id": "other-tenant", "tenant_id": "tenant-B", "user_id": "alice", "val": "private"},
	})
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+ch.mcpBase(), ch.List())
	res, err := ch.listTool(mux)(tenant.SetTenantID(ctxWithUser("alice"), "tenant-A"), map[string]any{"page": 1, "limit": 1})
	mustNoErr(t, err)
	if resp, ok := res.(map[string]any); !ok || fmt.Sprint(resp["total"]) != "2" {
		t.Fatalf("scoped MCP total = %#v, want 2", res)
	}
}

func TestMCP_ToolCreateValidatesFields(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "mcp_validated", strField("email", true), strField("name"))
	_, err := ch.createTool(http.NewServeMux())(context.Background(), map[string]any{"name": "test"})
	mustErr(t, err)
}

func TestMCP_ToolUpdateValidatesFields(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "mcp_upd", intField("score"))
	_, err := ch.updateTool(http.NewServeMux())(context.Background(), map[string]any{"id": "test-id", "score": "not-a-number"})
	mustErr(t, err)
}

func TestMCP_ToolDeleteValidatesID(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "mcp_del", strField("name"))
	mux := http.NewServeMux()
	for name, params := range map[string]map[string]any{"empty_id": {"id": ""}, "missing_id": {}, "null_id": {"id": nil}} {
		t.Run(name, func(t *testing.T) {
			_, err := ch.deleteTool(mux)(context.Background(), params)
			mustErr(t, err)
		})
	}
}

func TestMCP_ToolListPaginationEnforced(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "mcp_pages", strField("val"))
	props, ok := listToolSchema(ch.Entity, nil)["properties"].(map[string]any)
	if !ok {
		t.Fatal("list schema missing properties")
	}
	limitField, ok := props["limit"].(map[string]any)
	if !ok {
		t.Fatal("list schema missing limit field")
	}
	maxVal, ok := limitField["maximum"]
	if !ok {
		t.Errorf("SECURITY: [mcp] list schema 'limit' has no maximum")
	} else if f, ok := maxVal.(float64); ok && f > 1000 {
		t.Errorf("SECURITY: [mcp] list schema 'limit' maximum %v too high", f)
	}
}

func TestMCP_ListToolOmitsHiddenFieldFilters(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "mcp_secrets", strField("name"), schema.Field{Name: "password_hash", Type: schema.String, Hidden: true})
	var called bool
	var gotQuery url.Values
	tool := ch.listTool(mockJSONRouter(&gotQuery, &called))
	for _, k := range []string{"password_hash", "password_hash_like"} {
		called = false
		if _, err := tool(context.Background(), map[string]any{"name": "visible", k: "$2a$10$abc"}); err == nil || called {
			t.Errorf("SECURITY: [mcp] _list tool leaked hidden filter %q (err=%v called=%v q=%v)", k, err, called, gotQuery)
		}
	}
	_, err := tool(context.Background(), map[string]any{"name": "visible"})
	mustNoErr(t, err)
	if !gotQuery.Has("name") {
		t.Errorf("visible filter 'name' was dropped")
	}
}

func TestMCPListToolArrayFilterValues(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "mcp_arrays", strField("status"))
	var gotQuery url.Values
	_, _ = ch.listTool(mockJSONRouter(&gotQuery, nil))(context.Background(), map[string]any{"status_in": []any{"draft", "archived"}})
	if got := gotQuery["status_in"]; len(got) != 2 || got[0] != "draft" || got[1] != "archived" {
		t.Errorf("SECURITY: [mcp] _list tool forwarded array status_in as %q", got)
	}
}

// --- JSON case/field mapping attacks ---

func TestJSONCase_SnakeToCamel(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "jitems", strField("item_name"))
	seedRows(t, db, "jitems", []map[string]any{{"id": "j-1", "user_id": "alice", "item_name": "test item"}})
	if rr := doHTTP(t, ch.Get(), http.MethodGet, "/jitems/j-1", nil, asUser("alice"), withPathID("j-1")); rr.Code == http.StatusOK && !strings.Contains(rr.Body.String(), "item_name") {
		t.Errorf("SECURITY: [jsoncase] snake_case key 'item_name' missing: %s", rr.Body.String())
	}
}

func TestJSONCase_CaseMismatchFilter(t *testing.T) {
	probeNot500(t, "cfitems", []schema.Field{strField("status")}, http.MethodGet, "/cfitems?Status=active", "", "", "[jsoncase] case-mismatch filter", (*CrudHandler).List)
}

func TestJSONCase_CaseMismatchSort(t *testing.T) {
	probeNot500(t, "csitems", []schema.Field{strField("priority")}, http.MethodGet, "/csitems?sort=Priority", "", "", "[jsoncase] case-mismatch sort", (*CrudHandler).List)
}

func TestJSONCase_FieldInjectionViaCase(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "hiditems", strField("name"), schema.Field{Name: "secret_key", Type: schema.String, Hidden: true})
	for _, qs := range []string{"?fields=secretKey", "?fields=SecretKey", "?fields=SECRET_KEY", "?fields=secret_key"} {
		rr := doHTTP(t, ch.List(), http.MethodGet, "/hiditems"+qs, nil, asUser("alice"))
		assertBodyNotContains(t, rr, "secret_key", "jsoncase", "hidden field exposed via "+qs)
	}
}

func TestJSONCase_UnicodeFieldNames(t *testing.T) {
	t.Parallel()
	ch, _ := edgeOwned(t, "uitems", strField("name"))
	for _, qs := range []string{"?sort=\u540d\u524d", "?\u540d\u524d=test", "?fields=\u540d\u524d"} {
		var rr *httptest.ResponseRecorder
		edgeNoPanic(t, "[jsoncase] unicode "+qs, func() { rr = doHTTP(t, ch.List(), http.MethodGet, "/uitems"+qs, nil, asUser("alice")) })
		if rr != nil && rr.Code == http.StatusInternalServerError {
			t.Errorf("SECURITY: [jsoncase] unicode field name %q caused 500", qs)
		}
	}
}

// --- Hook / ops attacks ---

func TestHook_BeforeCreateModifiesData(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "hitems", strField("name", true), strField("name_hash"))
	ch.Hooks.RegisterHook(hook.BeforeCreate, func(_ context.Context, payload any) error {
		if m, ok := payload.(map[string]any); ok {
			if name, ok := m["name"].(string); ok {
				m["name_hash"] = "hash-" + name
			}
		}
		return nil
	})
	if rr := doHTTP(t, ch.Create(), http.MethodPost, "/hitems", `{"name":"test"}`, asUser("alice")); rr.Code == http.StatusCreated {
		if hash := w2QueryStr(t, db, "SELECT name_hash FROM hitems LIMIT 1"); hash != "hash-test" {
			t.Errorf("SECURITY: [hook] BeforeCreate name_hash = %q, want hash-test", hash)
		}
	}
}

func TestHook_BeforeCreateRejectsInvalid(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "hblocks", strField("name", true))
	ch.Hooks.RegisterHook(hook.BeforeCreate, func(_ context.Context, payload any) error {
		if m, ok := payload.(map[string]any); ok {
			if name, _ := m["name"].(string); strings.Contains(name, "banned") {
				return fmt.Errorf("name contains banned word")
			}
		}
		return nil
	})
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/hblocks", `{"name":"this is banned"}`, asUser("alice")), http.StatusBadRequest)
	w2RowCount(t, db, "hblocks", "", 0)
}

func TestHook_AfterCreateDoesntModifyResponse(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "hredact", strField("email"))
	ch.Hooks.RegisterHook(hook.AfterCreate, func(_ context.Context, payload any) error {
		if m, ok := payload.(map[string]any); ok {
			delete(m, "email")
		}
		return nil
	})
	if rr := doHTTP(t, ch.Create(), http.MethodPost, "/hredact", `{"email":"secret@example.com"}`, asUser("alice")); rr.Code == http.StatusCreated {
		assertBodyNotContains(t, rr, "secret@example.com", "hook", "AfterCreate did not redact sensitive field")
	}
	if email := w2QueryStr(t, db, "SELECT email FROM hredact LIMIT 1"); email != "secret@example.com" {
		t.Errorf("SECURITY: [hook] AfterCreate mutated DB email to %q", email)
	}
}

func TestHook_BeforeDeleteBlocksAction(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "hprotected", strField("title"), boolField("is_system"))
	ch.Hooks.RegisterHook(hook.BeforeDelete, func(_ context.Context, payload any) error {
		if id, _ := payload.(string); id == "system-record" {
			return fmt.Errorf("cannot delete system record")
		}
		return nil
	})
	seedRows(t, db, "hprotected", []map[string]any{{"id": "system-record", "user_id": "alice", "title": "system", "is_system": 1}})
	wantStatus(t, doHTTP(t, ch.Delete(), http.MethodDelete, "/hprotected/system-record", nil, asUser("alice"), withPathID("system-record")), http.StatusBadRequest)
	w2RowCount(t, db, "hprotected", "id = 'system-record'", 1)
}

func TestHook_PanicInBeforeHook(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "hpanic", strField("name", true))
	ch.Hooks.RegisterHook(hook.BeforeCreate, func(context.Context, any) error { panic("deliberate test panic") })
	var rr *httptest.ResponseRecorder
	edgeNoPanic(t, "[hook] BeforeCreate panic", func() { rr = doHTTP(t, ch.Create(), http.MethodPost, "/hpanic", `{"name":"trigger"}`, asUser("alice")) })
	wantStatus(t, rr, http.StatusInternalServerError)
	w2RowCount(t, db, "hpanic", "", 0)
	lower := strings.ToLower(rr.Body.String())
	for _, f := range []string{"goroutine", "runtime.", "created by", "stack trace"} {
		if strings.Contains(lower, f) {
			t.Errorf("SECURITY: [hook] panic leaked stack trace fragment %q", f)
		}
	}
}

func TestHook_ContextCancellation(t *testing.T) {
	t.Parallel()
	ch, db := edgeOwned(t, "hcancel", strField("name"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	edgeNoPanic(t, "[hook] cancelled context", func() {
		doHTTP(t, ch.Create(), http.MethodPost, "/hcancel", `{"name":"test"}`, asUser("alice"), withCtx(func(context.Context) context.Context { return ctx }))
	})
	w2RowCount(t, db, "hcancel", "", 0)
}

func TestOps_ConvertKeyHandlesSpecialChars(t *testing.T) {
	t.Parallel()
	ch, _ := newTestHandler(t, makeEntityConfig("dummy", "dummy", "", nil), `CREATE TABLE dummy (id TEXT PRIMARY KEY)`)
	for _, col := range []string{"id", "user_id", "_internal", "field-with-hyphens", "field.with.dots", "\u65e5\u672c\u8a9e", "", "UPPERCASE", "CamelCase"} {
		edgeNoPanic(t, "[ops] convertKey "+col, func() { _ = ch.convertKey(col) })
	}
}

func TestOps_ScanRowsNullValues(t *testing.T) {
	t.Parallel()
	cfg := makeEntityConfig("nulltest", "nulltest", "user_id", []schema.Field{strField("user_id"), strField("name"), intField("score"), boolField("active")})
	ch, _ := newTestHandler(t, cfg, `CREATE TABLE nulltest (id TEXT PRIMARY KEY, user_id TEXT, name TEXT, score INTEGER, active INTEGER)`)
	var rr *httptest.ResponseRecorder
	edgeNoPanic(t, "[ops] scanning NULL values", func() { rr = doHTTP(t, ch.List(), http.MethodGet, "/nulltest", nil) })
	if rr != nil && rr.Code == http.StatusInternalServerError {
		t.Errorf("SECURITY: [ops] scanning NULL values returned 500: %s", rr.Body.String())
	}
}

func TestOps_ConvertValueTypes(t *testing.T) {
	t.Parallel()
	for name, input := range map[string]any{
		"nil": nil, "string": "hello", "int": 42, "int64": int64(42), "float64": 3.14,
		"bool": true, "[]byte": []byte("binary data"), "time": time.Now(), "map": map[string]any{"key": "value"}, "slice": []any{1, 2, 3},
	} {
		t.Run(name, func(t *testing.T) { edgeNoPanic(t, "[ops] convertValue "+name, func() { _ = convertValue(input) }) })
	}
}

func TestOps_WriteCRUDErrorDoesntLeakInternal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		err       error
		forbidden []string
	}{
		{"raw_sql_error", fmt.Errorf("pq: relation \"users\" does not exist"), []string{"pq:", "relation", "does not exist"}},
		{"table_name_leak", fmt.Errorf("insert: table \"internal_accounts\" permission denied"), []string{"internal_accounts", "permission denied"}},
		{"connection_string_leak", fmt.Errorf("dial tcp 10.0.0.1:5432: connect: connection refused"), []string{"10.0.0.1", "5432", "connection refused"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			writeCRUDError(rr, httptest.NewRequest(http.MethodGet, "/", nil), tc.err)
			wantStatus(t, rr, http.StatusInternalServerError)
			for _, f := range tc.forbidden {
				assertBodyNotContains(t, rr, f, "ops", "writeCRUDError leaked internal detail")
			}
		})
	}
}
