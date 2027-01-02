package crud

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"math/big"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/dsl"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/pagination"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	"github.com/DonaldMurillo/gofastr/internal/teststorage"
)

// --- Cross-worker helpers (exact signatures preserved for sibling workers) ---

func openBooleanReadDB(t *testing.T) *sql.DB { t.Helper(); return sqltest.OpenMemory(t) }

func multipartBody(t *testing.T, field, value string) (string, string) {
	t.Helper()
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	mustNoErr(t, w.WriteField(field, value))
	mustNoErr(t, w.Close())
	return body.String(), w.FormDataContentType()
}

func setupInvoiceWorld(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	db := openTestDB(t, `CREATE TABLE invoices (
		id TEXT PRIMARY KEY, user_id TEXT NOT NULL, status TEXT,
		amount INTEGER, note TEXT, internal_score TEXT, deleted_at TEXT)`)
	ent := entity.Define("invoices", entity.EntityConfig{
		Name: "invoices", Table: "invoices",
		Scope: &entity.ScopeConfig{OwnerField: "user_id", SoftDelete: true},
		Fields: []schema.Field{
			strField("user_id", true), strField("status"), intField("amount"),
			{Name: "note", Type: schema.String, NoQuery: true},
			{Name: "internal_score", Type: schema.String, Hidden: true},
		},
	}.WithTimestamps(false))
	ent.SetDB(db)
	installOwnerExtractor(t)
	ch := NewCrudHandler(ent, db).WithJSONCase(CaseSnake)
	ch.Hooks = hook.NewHookRegistry()
	return ch, db
}

func seedInvoices(t *testing.T, db *sql.DB, rows ...map[string]any) {
	t.Helper()
	seedRows(t, db, "invoices", rows)
}

func idsOf(rows []map[string]any) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i], _ = r["id"].(string)
	}
	return out
}

func pageOverflowHandler(t *testing.T) *CrudHandler {
	t.Helper()
	ch, db := newTestHandler(t, entity.EntityConfig{
		Name: "items", Table: "items", Fields: []schema.Field{intField("n")},
	}.WithTimestamps(false), `CREATE TABLE items (id TEXT PRIMARY KEY, n INTEGER)`)
	for i := 1; i <= 8; i++ {
		mustExec(t, db, `INSERT INTO items (id, n) VALUES (?, ?)`, fmt.Sprintf("i-%d", i), i)
	}
	return ch
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }

func queryValues(t *testing.T, r *http.Request) url.Values {
	t.Helper()
	q, err := url.ParseQuery(r.URL.RawQuery)
	mustNoErr(t, err)
	return q
}

func wantIDs(want ...string) func(*testing.T, []string, string) {
	return func(t *testing.T, ids []string, body string) {
		t.Helper()
		if !slices.Equal(ids, want) {
			t.Errorf("ids = %v, want %v; body=%s", ids, want, body)
		}
	}
}

// --- Shared list-test assertion & fixture helpers ---

func mustOK[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T { t.Helper(); mustNoErr(t, err); return v }
}

func mustFail[T any](_ T, err error) func(*testing.T) {
	return func(t *testing.T) { t.Helper(); mustErr(t, err) }
}

func wantEq[T comparable](t *testing.T, got, want T, label string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: got %v, want %v", label, got, want)
	}
}

func wantTrue(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

func wantErrSub(t *testing.T, err error, subs ...string) {
	t.Helper()
	mustErr(t, err)
	for _, s := range subs {
		wantTrue(t, strings.Contains(err.Error(), s), "err %q missing %q", err, s)
	}
}

func wantRecErr(t *testing.T, rec *httptest.ResponseRecorder, code int, sub string) {
	t.Helper()
	wantTrue(t, rec.Code == code && strings.Contains(rec.Body.String(), sub),
		"status=%d body=%.200s, want %d containing %q", rec.Code, rec.Body.String(), code, sub)
}

func queryOne[T any](t *testing.T, db *sql.DB, q string, args ...any) T {
	t.Helper()
	var v T
	mustNoErr(t, db.QueryRow(q, args...).Scan(&v))
	return v
}

func wantListAllIDs(t *testing.T, ch *CrudHandler, ctx context.Context, opts ListOptions, want ...string) {
	t.Helper()
	rows := mustOK(ch.ListAll(ctx, opts))(t)
	wantTrue(t, slices.Equal(idsOf(rows), want), "ListAll = %v, want %v", idsOf(rows), want)
}

func wantCountAll(t *testing.T, ch *CrudHandler, ctx context.Context, opts ListOptions, want int) {
	t.Helper()
	wantEq(t, mustOK(ch.CountAll(ctx, opts))(t), want, "CountAll")
}

func wantListAllAndCountErr(t *testing.T, ch *CrudHandler, ctx context.Context, opts ListOptions, label string) {
	t.Helper()
	mustFail(ch.ListAll(ctx, opts))(t)
	mustFail(ch.CountAll(ctx, opts))(t)
	_ = label
}

func forDialects(t *testing.T, sqliteDDL, pgDDL string, fn func(*testing.T, *sql.DB)) {
	for _, d := range []struct {
		name, ddl string
		open      func(*testing.T) *sql.DB
	}{
		{"sqlite", sqliteDDL, func(t *testing.T) *sql.DB { return openTestDB(t) }},
		{"postgres", pgDDL, pgtest.DB},
	} {
		t.Run(d.name, func(t *testing.T) {
			db := d.open(t)
			mustExec(t, db, d.ddl)
			fn(t, db)
		})
	}
}

func orderLinesHandler(t *testing.T, colDDL string, colField schema.Field, val string) (*CrudHandler, *entity.Entity, *sql.DB) {
	t.Helper()
	db := openTestDB(t, `CREATE TABLE orders (id TEXT PRIMARY KEY)`, `CREATE TABLE lines (id TEXT PRIMARY KEY, order_id TEXT, `+colDDL+`)`)
	mustExec(t, db, `INSERT INTO orders VALUES ('o1')`)
	mustExec(t, db, `INSERT INTO lines (id, order_id, `+colField.Name+`) VALUES ('l1', 'o1', ?)`, val)
	lines := entity.Define("lines", entity.EntityConfig{Fields: []schema.Field{strField("order_id"), colField}}.WithTimestamps(false))
	lines.SetDB(db)
	orders := entity.Define("orders", entity.EntityConfig{Relations: []entity.Relation{entity.HasMany("lines", "lines", "order_id")}}.WithTimestamps(false))
	orders.SetDB(db)
	ch := NewCrudHandler(orders, db)
	ch.Registry = stubRegistry{byName: map[string]*entity.Entity{"orders": orders, "lines": lines}}
	return ch, lines, db
}

// --- AutoTimestamp precision ---

func TestAutoTimestampCarriesSubSecond(t *testing.T) {
	v, ok := generateFieldValue(schema.AutoTimestamp).(string)
	wantTrue(t, ok && v != "" && strings.Contains(v, "."), "AutoTimestamp = %v, want sub-second string", v)
	mustOK(time.Parse(time.RFC3339Nano, v))(t)
}

func TestAutoTimestampLexicographicOrder(t *testing.T) {
	base := time.Date(2026, 7, 31, 15, 0, 7, 0, time.UTC)
	const layout = "2006-01-02T15:04:05.000000Z07:00"
	wantTrue(t, base.Add(500000*time.Microsecond).Format(layout) < base.Add(500100*time.Microsecond).Format(layout), "fixed-width layout broke order")
	for range 200 {
		v := generateFieldValue(schema.AutoTimestamp).(string)
		dot := strings.Index(v, ".")
		wantTrue(t, dot != -1 && len(v)-dot-1 == 7, "AutoTimestamp %q must have 6 fractional digits + Z", v)
	}
}

func TestCreatedatRoundTripsSubSecond(t *testing.T) {
	db := openTestDB(t, `CREATE TABLE ts_rows (id TEXT PRIMARY KEY, created_at TEXT)`)
	v := generateFieldValue(schema.AutoTimestamp).(string)
	mustExec(t, db, "INSERT INTO ts_rows (id, created_at) VALUES ($1, $2)", "r1", v)
	got := queryOne[string](t, db, "SELECT created_at FROM ts_rows WHERE id = $1", "r1")
	wantTrue(t, got == v && strings.Contains(got, "."), "created_at = %q, want %q", got, v)
}

// --- Bool bind & boolean read normalization ---

func nestedBoolBindArgs(t *testing.T, q url.Values) []any {
	t.Helper()
	users := entity.Define("users", entity.EntityConfig{Fields: []schema.Field{strField("id"), boolField("active"), strField("name")}})
	posts := entity.Define("posts", entity.EntityConfig{
		Fields:    []schema.Field{strField("id"), strField("author_id")},
		Relations: []entity.Relation{entity.BelongsTo("author", "users", "author_id")},
	})
	nfs := mustOK(parseNestedFiltersValues(q, posts, stubRegistry{byName: map[string]*entity.Entity{"posts": posts, "users": users}}))(t)
	wantEq(t, len(nfs), 1, "nested filter count")
	_, args := buildExistsSubquery("posts", []string{"id"}, nfs[0])
	return args
}

func TestNestedBoolFilterBindsBool(t *testing.T) {
	wantTrue(t, slices.Equal(nestedBoolBindArgs(t, url.Values{"author.active": {"true"}}), []any{true}), "want [true]")
}

func TestNestedBoolInFilterBindsBools(t *testing.T) {
	wantTrue(t, slices.Equal(nestedBoolBindArgs(t, url.Values{"author.active_in": {"true,false"}}), []any{true, false}), "want [true false]")
}

func TestNestedNonBoolFilterStaysString(t *testing.T) {
	wantTrue(t, slices.Equal(nestedBoolBindArgs(t, url.Values{"author.name": {"true"}}), []any{"true"}), "want [\"true\"]")
}

func TestScopedIncludeBoolFilterBindsBool(t *testing.T) {
	fs := mustOK(parseScopedFilters("published=true", []schema.Field{strField("id"), boolField("published")}, "posts"))(t)
	wantTrue(t, len(fs) == 1 && fs[0].BindValue() == true, "filters = %+v", fs)
	_, args := renderFilterClause(fs, "posts", 1)
	wantTrue(t, slices.Equal(args, []any{true}), "args = %#v", args)
}

func TestScopedIncludeBoolInFilterBindsBools(t *testing.T) {
	fs := mustOK(parseScopedFilters("published_in=true|false", []schema.Field{strField("id"), boolField("published")}, "posts"))(t)
	_, args := renderFilterClause(fs, "posts", 1)
	wantTrue(t, slices.Equal(args, []any{true, false}), "args = %#v", args)
}

func flagsBoolHandler(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	db := openBooleanReadDB(t)
	mustExec(t, db, `CREATE TABLE flags (id TEXT, active INTEGER); INSERT INTO flags VALUES ('f1', 1)`)
	return NewCrudHandler(entity.Define("flags", entity.EntityConfig{Fields: []schema.Field{boolField("active")}}.WithTimestamps(false)), db), db
}

func TestListAllNormalizesBooleanSchemaForModernc(t *testing.T) {
	ch, _ := flagsBoolHandler(t)
	wantTrue(t, mustOK(ch.ListAll(context.Background(), ListOptions{}))(t)[0]["active"] == true, "want true bool")
}

func TestEagerLoadNormalizesBooleanSchemaForModernc(t *testing.T) {
	db := openBooleanReadDB(t)
	mustExec(t, db, `CREATE TABLE children (id TEXT, parent_id TEXT, active INTEGER); INSERT INTO children VALUES ('c1', 'p1', 1)`)
	parent := entity.Define("parents", entity.EntityConfig{}.WithTimestamps(false))
	child := entity.Define("children", entity.EntityConfig{Fields: []schema.Field{{Name: "parent_id", Type: schema.UUID}, boolField("active")}}.WithTimestamps(false))
	reg := stubRegistry{byName: map[string]*entity.Entity{"parents": parent, "children": child}}
	loaded := mustOK(EagerLoad(context.Background(), db, parent, []entity.Relation{entity.HasMany("children", "children", "parent_id")}, []string{"p1"}, reg))(t)
	children, _ := loaded["p1"]["children"].([]map[string]any)
	wantTrue(t, len(children) == 1 && children[0]["active"] == true, "children = %#v", loaded["p1"]["children"])
}

func TestScanOneNormalizesBooleanForModernc(t *testing.T) {
	ch, db := flagsBoolHandler(t)
	got := mustOK(ch.scanOne(db.QueryRow(`SELECT id, active FROM flags WHERE id = 'f1'`), []string{"id", "active"}))(t)
	wantTrue(t, got["active"] == true, "active = %#v (%T), want true", got["active"], got["active"])
}

// --- Bracket filter & WireName filter parity ---

func bracketTargetFields() []schema.Field {
	return []schema.Field{intField("id"), strField("stage"), strField("stage_in"), boolField("opt_in"), {Name: "secret", Type: schema.String, Hidden: true}}
}

func bracketRelWorld() (*entity.Entity, versionedReg) {
	return mkRelEntity("posts", "", "users"), versionedReg{m: map[string]*entity.Entity{"users|": mkEntity("users", "", bracketTargetFields())}}
}

func TestScopedFilterBracketForm(t *testing.T) {
	fields := bracketTargetFields()
	for _, tc := range []struct {
		raw, field string
		op         filter.FilterOp
	}{
		{"stage_in[eq]=x", "stage_in", filter.OpEq}, {"stage[in]=a|b", "stage", filter.OpIn}, {"stage[ne]=x", "stage", filter.OpNe},
		{"stage[like]=x", "stage", filter.OpLike}, {"id[gt]=1", "id", filter.OpGt}, {"id[gte]=1", "id", filter.OpGte},
		{"id[lt]=1", "id", filter.OpLt}, {"id[lte]=1", "id", filter.OpLte}, {"opt_in=true", "opt_in", filter.OpEq}, {"stage_in_like=x", "stage_in", filter.OpLike},
	} {
		got := mustOK(parseScopedFilters(tc.raw, fields, "members"))(t)
		wantTrue(t, len(got) > 0 && got[0].Field == tc.field && got[0].Op == tc.op, "%s: %+v", tc.raw, got)
	}
	_, err := parseScopedFilters("stage_in=x", fields, "members")
	wantErrSub(t, err, `"stage_in[eq]"`, `"stage[in]"`)
	_, err = parseScopedFilters("stage[within]=x", fields, "members")
	wantErrSub(t, err, "within")
	c, _ := filterClause(mustOK(parseScopedFilters("stage[in]=a|b,stage[in]=c", fields, "members"))(t), 1)
	wantEq(t, strings.Count(c, " IN ("), 1, "repeated IN")
	c, _ = filterClause(mustOK(parseScopedFilters("status_in=a|b,status[in]=c", []schema.Field{strField("status")}, "members"))(t), 1)
	wantEq(t, strings.Count(c, " IN ("), 2, "two ANDed IN lists")
}

func TestScopedClauseDedupKeepsTermBoundaries(t *testing.T) {
	two := []schema.Field{strField("status")}
	a, _ := parseScopedFilters("status_in=x|y,status[in]=y", two, "r")
	b, _ := parseScopedFilters("status_in=x,status[in]=y|y", two, "r")
	wantTrue(t, scopedClauseKey(a) != scopedClauseKey(b), "different scoped clauses deduplicated")
}

func assertHiddenAbsentParity(t *testing.T, label string, hErr, aErr error) {
	t.Helper()
	wantTrue(t, hErr != nil && aErr != nil, "%s: hidden=%v absent=%v", label, hErr, aErr)
	wantEq(t, strings.ReplaceAll(hErr.Error(), "secret", "F"), strings.ReplaceAll(aErr.Error(), "nosuch", "F"), label)
}

func TestBracketHiddenParityOneHopDown(t *testing.T) {
	fields := bracketTargetFields()
	posts, reg := bracketRelWorld()
	for _, op := range []string{"eq", "like", "in", "foo"} {
		_, hErr := parseScopedFilters("secret["+op+"]=x", fields, "members")
		_, aErr := parseScopedFilters("nosuch["+op+"]=x", fields, "members")
		assertHiddenAbsentParity(t, "scoped["+op+"]", hErr, aErr)
		_, hErr = parseNestedFiltersValues(url.Values{"author.secret[" + op + "]": {"x"}}, posts, reg)
		_, aErr = parseNestedFiltersValues(url.Values{"author.nosuch[" + op + "]": {"x"}}, posts, reg)
		assertHiddenAbsentParity(t, "nested["+op+"]", hErr, aErr)
	}
}

func TestNestedFilterBracketForm(t *testing.T) {
	posts, reg := bracketRelWorld()
	for _, tc := range []struct {
		key, val, field string
		op              filter.FilterOp
	}{
		{"author.stage_in[eq]", "1", "stage_in", filter.OpEq}, {"author.stage[in]", "1", "stage", filter.OpIn},
		{"author.id[gte]", "1", "id", filter.OpGte}, {"author.stage[like]", "1", "stage", filter.OpLike}, {"author.opt_in", "true", "opt_in", filter.OpEq},
	} {
		got := mustOK(parseNestedFiltersValues(url.Values{tc.key: {tc.val}}, posts, reg))(t)
		wantTrue(t, len(got) == 1 && got[0].Field == tc.field && got[0].Op == tc.op, "?%s: %+v", tc.key, got)
	}
	_, err := parseNestedFiltersValues(url.Values{"author.stage_in": {"x"}}, posts, reg)
	wantErrSub(t, err, `"stage_in[eq]"`, `"stage[in]"`)
	_, err = parseNestedFiltersValues(url.Values{"author.stage[within]": {"x"}}, posts, reg)
	wantErrSub(t, err, "within")
}

func TestLLMMDDocumentsBracketKeys(t *testing.T) {
	md := EntityLLMMD(mkEntity("stages", "", []schema.Field{strField("stage"), strField("stage_in")}))
	for _, want := range []string{"`?<field>[op]=value`", "`?stage_in=` reads two ways and answers 400: send `?stage_in[eq]=`", "`?stage[in]=`"} {
		wantTrue(t, strings.Contains(md, want), "llm.md missing %q", want)
	}
	plain := EntityLLMMD(mkEntity("plain", "", []schema.Field{strField("status")}))
	wantTrue(t, !strings.Contains(plain, "reads two ways") && strings.Contains(plain, "`id_in=a,b,c`"), "plain llm.md:\n%s", plain)
}

func TestMCPListToolSpellsCollidingKeys(t *testing.T) {
	ch, _ := newTestHandler(t, makeEntityConfig("mcp_stages", "mcp_stages", "user_id",
		[]schema.Field{strField("user_id", true), strField("stage"), strField("stage_in")}),
		`CREATE TABLE mcp_stages (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, stage TEXT, stage_in TEXT)`)
	props, _ := listToolSchema(ch.Entity, nil)["properties"].(map[string]any)
	for _, k := range []string{"stage", "stage[in]", "stage_in[eq]", "stage_ne", "stage_in_ne", "stage_in_in", "user_id", "user_id_in"} {
		_, ok := props[k]
		wantTrue(t, ok, "list tool schema missing %q", k)
	}
	_, ambig := props["stage_in"]
	wantTrue(t, !ambig, "schema offers ambiguous bare key stage_in")
	var gotQuery url.Values
	rec := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[],"total":0}`))
	})
	_, _ = ch.listTool(rec)(context.Background(), map[string]any{"stage_in[eq]": "noon", "stage[in]": []any{"a", "b"}, "user_id_in": []any{"u"}})
	wantTrue(t, gotQuery.Get("stage_in[eq]") == "noon" && len(gotQuery["stage[in]"]) == 2 && gotQuery.Get("user_id_in") == "u" && !gotQuery.Has("stage_in"), "forwarded %v", gotQuery)
}

func assertNestedRepeatRefused(t *testing.T, posts *entity.Entity, reg versionedReg, key, v1, v2 string) {
	t.Helper()
	_, err := parseNestedFiltersValues(url.Values{key: {v1, v2}}, posts, reg)
	wantErrSub(t, err, strconv.Quote(key), "2 times")
	var ie *i18n.Error
	wantTrue(t, errors.As(err, &ie) && ie.Reason.Key() == "filter.repeated_filter", "?%s: %v", key, err)
}

func TestNestedFilterRepeatedScalarKeyRefused(t *testing.T) {
	posts, reg := bracketRelWorld()
	for _, tc := range [][3]string{
		{"author.id_lt", "100", "5"}, {"author.id[lt]", "100", "5"}, {"author.stage", "100", "5"},
		{"author.stage[eq]", "100", "5"}, {"author.stage_in[eq]", "100", "5"}, {"author.opt_in", "true", "false"},
	} {
		assertNestedRepeatRefused(t, posts, reg, tc[0], tc[1], tc[2])
	}
	for _, nf := range mustOK(parseNestedFiltersValues(url.Values{"author.stage[in]": {"a", "b,c"}, "author.id_gt": {"1"}}, posts, reg))(t) {
		if nf.Op == filter.OpIn {
			wantEq(t, len(nf.Values), 3, "repeated IN values")
		}
	}
}

func TestScopedClauseDedupIgnoresAliasSpelling(t *testing.T) {
	fields := []schema.Field{{Name: "content", Type: schema.String, WireName: "body"}}
	wantEq(t, scopedClauseKey(mustOK(parseScopedFilters("content=x", fields, "r"))(t)),
		scopedClauseKey(mustOK(parseScopedFilters("body=x", fields, "r"))(t)), "alias dedup key")
}

func TestNestedFilter_AcceptsWireNameAndEmitsColumn(t *testing.T) {
	users := mkEntity("users", "", []schema.Field{
		intField("id"), {Name: "body_text", Type: schema.String, WireName: "content"},
		{Name: "secret", Type: schema.String, Hidden: true, WireName: "leaky"},
	})
	reg := versionedReg{m: map[string]*entity.Entity{"users|": users}}
	posts := mkRelEntity("posts", "", "users")
	got := mustOK(parseNestedFiltersValues(url.Values{"author.content": {"hi"}}, posts, reg))(t)
	wantTrue(t, len(got) == 1 && got[0].Field == "body_text", "got %+v", got)
	mustOK(parseNestedFiltersValues(url.Values{"author.body_text": {"hi"}}, posts, reg))(t)
	for _, k := range []string{"author.secret", "author.leaky"} {
		mustFail(parseNestedFiltersValues(url.Values{k + "_like": {"x"}}, posts, reg))(t)
	}
}

func TestScopedFilter_AcceptsWireNameAndEmitsColumn(t *testing.T) {
	fields := []schema.Field{
		{Name: "body_text", Type: schema.String, WireName: "content"},
		{Name: "secret", Type: schema.String, Hidden: true, WireName: "leaky"},
	}
	got := mustOK(parseScopedFilters("content=hi", fields, "comments"))(t)
	wantTrue(t, len(got) == 1 && got[0].Field == "body_text", "got %+v", got)
	mustOK(parseScopedFilters("body_text=hi", fields, "comments"))(t)
	for _, k := range []string{"secret=x", "leaky=x"} {
		mustFail(parseScopedFilters(k, fields, "comments"))(t)
	}
}

// --- Decimal reads, SQLite precision, and exact sum ---

func TestDecimalReadsAsString(t *testing.T) {
	db := openBooleanReadDB(t)
	mustExec(t, db, `CREATE TABLE accounts (id TEXT, mrr DECIMAL(19,4)); INSERT INTO accounts VALUES ('a1','12.50'),('a2','0')`)
	ch := NewCrudHandler(entity.Define("accounts", entity.EntityConfig{Fields: []schema.Field{{Name: "mrr", Type: schema.Decimal}}}.WithTimestamps(false)), db)
	rows := mustOK(ch.ListAll(context.Background(), ListOptions{Sorts: []filter.ParsedSort{{Field: "id"}}}))(t)
	for i, want := range []string{"12.5", "0"} {
		wantTrue(t, rows[i]["mrr"] == want, "row %d mrr = %#v (%T), want %q", i, rows[i]["mrr"], rows[i]["mrr"], want)
	}
	wantTrue(t, mustOK(ch.GetOne(context.Background(), "a1", nil))(t)["mrr"] == "12.5", "get mrr want 12.5")
}

func TestIncludedDecimalReadsAsString(t *testing.T) {
	ch, _, _ := orderLinesHandler(t, "amount DECIMAL(19,4)", schema.Field{Name: "amount", Type: schema.Decimal}, "7.25")
	included, _ := mustOK(ch.GetOne(context.Background(), "o1", []string{"lines"}))(t)["lines"].([]map[string]any)
	wantTrue(t, len(included) == 1 && included[0]["amount"] == "7.25", "included = %#v", included)
}

func TestGroupCountDecimalIsString(t *testing.T) {
	db := openBooleanReadDB(t)
	mustExec(t, db, `CREATE TABLE prices (id TEXT PRIMARY KEY, amount DECIMAL(19,4)); INSERT INTO prices VALUES ('a','9.99'),('b','9.99')`)
	ent := entity.Define("prices", entity.EntityConfig{Fields: []schema.Field{{Name: "amount", Type: schema.Decimal}}}.WithTimestamps(false))
	ent.SetDB(db)
	groups := mustOK(NewCrudHandler(ent, db).GroupCountAll(context.Background(), "amount", ListOptions{}, 0))(t)
	wantTrue(t, len(groups) == 1 && groups[0].Value == "9.99" && groups[0].Count == 2, "groups = %#v", groups)
}

func sameDecimal(got, want any) bool {
	g, ok1 := new(big.Rat).SetString(fmt.Sprint(got))
	w, ok2 := new(big.Rat).SetString(fmt.Sprint(want))
	return ok1 && ok2 && g.Cmp(w) == 0
}

func assertDecimalRefused(t *testing.T, ch *CrudHandler, v string) {
	t.Helper()
	_, err := ch.CreateOne(t.Context(), map[string]any{"amount": v})
	var ve *ValidationError
	wantTrue(t, errors.As(err, &ve) && len(ve.fields["amount"]) > 0 && ve.fields["amount"][0].Reason == schema.ReasonDecimalSignificantDigits, "sqlite %s: %v", v, err)
}

func assertDecimalRoundTrip(t *testing.T, ch *CrudHandler, body map[string]any) {
	t.Helper()
	row := mustOK(ch.CreateOne(t.Context(), maps.Clone(body)))(t)
	got := mustOK(ch.GetOne(t.Context(), fmt.Sprint(row["id"]), nil))(t)
	for k, v := range body {
		wantTrue(t, sameDecimal(got[k], v), "%s %v read back %#v", k, v, got[k])
	}
}

func TestDecimalSQLiteRefusesDigitsItWouldDrop(t *testing.T) {
	eachDialect(t, func(t *testing.T, db *sql.DB) {
		mustExec(t, db, `CREATE TABLE dledger (id TEXT PRIMARY KEY, amount DECIMAL(19,4), memo TEXT)`)
		ent := entity.Define("dledger", entity.EntityConfig{
			Name: "dledger", Table: "dledger",
			Fields: []schema.Field{{Name: "amount", Type: schema.Decimal}, {Name: "memo", Type: schema.Decimal, RawType: "TEXT"}},
		}.WithTimestamps(false))
		ent.SetDB(db)
		ch := NewCrudHandler(ent, db).WithJSONCase(CaseSnake)
		pg := strings.HasSuffix(t.Name(), "postgres")
		for _, v := range []string{"999999999999999.1234", "90071992547409.1234", "1234567890123.456"} {
			if pg {
				assertDecimalRoundTrip(t, ch, map[string]any{"amount": v})
			} else {
				assertDecimalRefused(t, ch, v)
			}
		}
		for _, body := range []map[string]any{{"amount": "12345678901.2345"}, {"amount": "123456789012345"}, {"amount": "0.0001"}, {"memo": "999999999999999.1234"}} {
			assertDecimalRoundTrip(t, ch, body)
		}
		row := mustOK(ch.CreateOne(t.Context(), map[string]any{"amount": "1"}))(t)
		_, err := ch.UpdateOne(t.Context(), fmt.Sprint(row["id"]), map[string]any{"amount": "999999999999999.1234"})
		wantEq(t, err == nil, pg, "update 19 significant digits")
	})
}

func runDecimalSumCase(t *testing.T, name string, values []any, want string) {
	t.Helper()
	db := openBooleanReadDB(t)
	mustExec(t, db, `CREATE TABLE totals (id TEXT, kind TEXT, amount DECIMAL(19,4))`)
	for i, v := range values {
		mustExec(t, db, `INSERT INTO totals VALUES (?, 'included', ?)`, fmt.Sprint(i), v)
	}
	mustExec(t, db, `INSERT INTO totals VALUES ('excluded', 'excluded', 900)`)
	ent := entity.Define("totals", entity.EntityConfig{Fields: []schema.Field{strField("kind"), {Name: "amount", Type: schema.Decimal}}}.WithTimestamps(false))
	total := mustOK(NewCrudHandler(ent, db).SumAll(context.Background(), "amount", ListOptions{Where: &filter.Predicate{Field: "kind", Op: filter.OpEq, Value: "included"}}))(t)
	wantEq(t, total, want, "SumAll")
	if name == "round once" {
		r, ok := new(big.Rat).SetString(total)
		wantTrue(t, ok && r.FloatString(2) == "2.68", "money total %q", total)
	}
}

func TestSQLiteDecimalSumIsExact(t *testing.T) {
	for _, tc := range []struct {
		name   string
		values []any
		want   string
	}{
		{"mixed tenths", []any{"0.1", "0.2"}, "0.3"},
		{"money tie", []any{"0.1", "0.235"}, "0.335"},
		{"tenths", []any{"0.1", "0.1", "0.1", "0.1", "0.1", "0.1", "0.1", "0.1", "0.1", "0.1", "0.1", "0.1", "0.1", "0.1", "0.1"}, "1.5"},
		{"round once", []any{"1.3375", "1.3375", nil}, "2.675"},
		{"cancellation", []any{"999999999999999", "0.1", "-999999999999999"}, "0.1"},
		{"nulls", []any{nil, nil}, "0"}, {"empty", nil, "0"},
	} {
		t.Run(tc.name, func(t *testing.T) { runDecimalSumCase(t, tc.name, tc.values, tc.want) })
	}
}

// --- Field round-trip, timestamp go.Time & zoneless writes ---

func roundTripFields() entity.EntityConfig {
	return makeEntityConfig("things", "things", "", []schema.Field{
		{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement},
		intField("amount"), {Name: "occurred_at", Type: schema.Timestamp},
		{Name: "day", Type: schema.Date}, {Name: "meta", Type: schema.JSON}, strField("line_2"),
	}, func(c *entity.EntityConfig) { c.Exposure = &entity.ExposureConfig{Public: true} })
}

func roundTripHandler(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	return newTestHandler(t, roundTripFields(), `CREATE TABLE things (id INTEGER PRIMARY KEY AUTOINCREMENT, amount INTEGER, occurred_at TIMESTAMP, day DATE, meta TEXT, line_2 TEXT)`)
}

func roundTrip(t *testing.T) *CrudHandler { t.Helper(); ch, _ := roundTripHandler(t); return ch }

func rtCreate(t *testing.T, ch *CrudHandler, body string) *httptest.ResponseRecorder {
	t.Helper()
	return doHTTP(t, ch.Create(), http.MethodPost, "/things", body, asUser("u1"))
}

func rtList(t *testing.T, ch *CrudHandler, query string) []map[string]any {
	t.Helper()
	w := doHTTP(t, ch.List(), http.MethodGet, "/things?"+query, nil, asUser("u1"))
	wantStatus(t, w, http.StatusOK)
	return decodeListResponse(t, w.Body.String()).Data
}

func rtGet(t *testing.T, ch *CrudHandler, id string) map[string]any {
	t.Helper()
	w := doHTTP(t, ch.Get(), http.MethodGet, "/things/"+id, nil, asUser("u1"), withPathID(id))
	wantStatus(t, w, http.StatusOK)
	return decodeSingleResponse(t, w.Body.Bytes())
}

func rtUpdate(t *testing.T, ch *CrudHandler, id, body string) *httptest.ResponseRecorder {
	t.Helper()
	return doHTTP(t, ch.Update(), http.MethodPatch, "/things/"+id, body, asUser("u1"), withPathID(id))
}

const pgThingsDDL = `CREATE TABLE things (id SERIAL PRIMARY KEY, amount BIGINT, occurred_at TIMESTAMPTZ, day DATE, meta JSONB, line_2 TEXT)`

func TestPGFieldRoundTrips(t *testing.T) {
	setup := func(t *testing.T) (*CrudHandler, *sql.DB) { return pgCrudSetup(t, roundTripFields(), pgThingsDDL) }
	t.Run("int", func(t *testing.T) { ch, db := setup(t); checkIntFraction(t, ch, db) })
	t.Run("timestamp", func(t *testing.T) { ch, _ := setup(t); checkTimestampFilter(t, ch) })
	t.Run("date", func(t *testing.T) { ch, _ := setup(t); checkDateRoundTrip(t, ch) })
	t.Run("typed date", func(t *testing.T) { ch, _ := setup(t); checkTypedDateResave(t, ch) })
	t.Run("json huge number", func(t *testing.T) { ch, _ := setup(t); checkJSONHugeNumber(t, ch) })
	t.Run("typed timestamp", func(t *testing.T) { ch, _ := setup(t); checkTypedTimestamp(t, ch) })
	t.Run("date column", func(t *testing.T) { ch, _ := setup(t); checkDateColumn(t, ch) })
	t.Run("json", func(t *testing.T) { ch, db := setup(t); checkJSONString(t, ch, db) })
}

func TestIntRefusesInexactFraction(t *testing.T) {
	ch, db := roundTripHandler(t)
	checkIntFraction(t, ch, db)
}

func checkIntFraction(t *testing.T, ch *CrudHandler, db *sql.DB) {
	wantStatus(t, rtCreate(t, ch, `{"amount":1.0000000000000001}`), http.StatusBadRequest)
	wantStatus(t, rtCreate(t, ch, `{"amount":"1.0000000000000001"}`), http.StatusBadRequest)
	for lit, want := range map[string]int64{"1.0": 1, "1e3": 1000, "-2.50e1": -25, "0.0e5": 0} {
		wantStatus(t, rtCreate(t, ch, `{"amount":`+lit+`}`), http.StatusCreated)
		wantEq(t, queryOne[int64](t, db, `SELECT amount FROM things ORDER BY id DESC LIMIT 1`), want, lit)
	}
}

func TestIntegerText(t *testing.T) {
	for s, want := range map[string]bool{
		"1": true, "1.0": true, "1e3": true, "1.5e1": true, "-0.0": true, "0e-999999999999999999999": true, "100e-2": true,
		"1.0000000000000001": false, "1.5": false, "1e-1": false, "12e-1": false, "1e-99999999999999999999": false,
	} {
		wantEq(t, integerText(s), want, s)
	}
}

func TestTimestampFilterMatchesStored(t *testing.T) { checkTimestampFilter(t, roundTrip(t)) }

func checkTimestampFilter(t *testing.T, ch *CrudHandler) {
	wantStatus(t, rtCreate(t, ch, `{"occurred_at":"2026-10-27T10:00:00Z"}`), http.StatusCreated)
	for q, want := range map[string]int{
		"occurred_at=2026-10-27T10:00:00Z": 1, "occurred_at=" + url.QueryEscape("2026-10-27T12:00:00+02:00"): 1,
		"occurred_at=2026-10-27T10:00:00.000Z": 1, "occurred_at=2026-10-27T10:00": 1,
		"occurred_at=" + url.QueryEscape("2026-10-27 10:00:00"): 1, "occurred_at_gte=2026-10-27T10:00:00Z": 1,
		"occurred_at_lt=2026-10-27T10:00:00Z": 0, "occurred_at_gt=" + url.QueryEscape("2026-10-27T11:00:00+02:00"): 1,
		"occurred_at_gte=2026-10-27": 1, "occurred_at_lt=2026-10-27": 0, "occurred_at_lt=2026-10-28": 1,
	} {
		wantEq(t, len(rtList(t, ch, q)), want, q)
	}
}

type typedCount struct {
	name string
	cond entity.Condition
	want int
}

func checkTypedCounts(t *testing.T, ch *CrudHandler, cases []typedCount) {
	t.Helper()
	for _, c := range cases {
		wantEq(t, mustOK(NewTypedQuery[struct {
			ID int `json:"id"`
		}](ch).Where(c.cond).Count(context.Background()))(t), c.want, c.name)
	}
}

func TestDateColumnComparesByDay(t *testing.T) { checkDateColumn(t, roundTrip(t)) }

func checkDateColumn(t *testing.T, ch *CrudHandler) {
	wantStatus(t, rtCreate(t, ch, `{"day":"2025-03-04"}`), http.StatusCreated)
	day := entity.NewDateColumn("day")
	midnight := time.Date(2025, 3, 4, 0, 0, 0, 0, time.UTC)
	ahead := time.FixedZone("", 2*3600)
	checkTypedCounts(t, ch, []typedCount{
		{"eq", day.Eq(midnight), 1}, {"eq ptr", day.Eq(&midnight), 1}, {"eq afternoon", day.Eq(midnight.Add(15 * time.Hour)), 1},
		{"eq +02", day.Eq(time.Date(2025, 3, 4, 0, 0, 0, 0, ahead)), 1}, {"eq text", day.Eq("2025-03-04"), 1},
		{"eq RFC3339", day.Eq("2025-03-04T00:00:00Z"), 1}, {"next day", day.Eq(midnight.AddDate(0, 0, 1)), 0},
		{"gt", day.Gt(midnight), 0}, {"gte", day.Gte(midnight), 1}, {"lt", day.Lt(midnight), 0}, {"lte", day.Lte(midnight), 1},
		{"between", entity.And(day.Gt(midnight.AddDate(0, 0, -1)), day.Lt(midnight.AddDate(0, 0, 1))), 1},
	})
}

func TestTypedTimestampMatchesStored(t *testing.T) { checkTypedTimestamp(t, roundTrip(t)) }

func checkTypedTimestamp(t *testing.T, ch *CrudHandler) {
	wantStatus(t, rtCreate(t, ch, `{"occurred_at":"2026-10-27T10:00:00Z"}`), http.StatusCreated)
	col := entity.NewTimestampColumn("occurred_at")
	at := time.Date(2026, 10, 27, 12, 0, 0, 0, time.FixedZone("", 2*3600))
	checkTypedCounts(t, ch, []typedCount{
		{"eq Z", col.Eq("2026-10-27T10:00:00Z"), 1}, {"eq +02", col.Eq("2026-10-27T12:00:00+02:00"), 1},
		{"eq time", col.Eq(at), 1}, {"eq *time", col.Eq(&at), 1}, {"gte Z", col.Gte("2026-10-27T10:00:00Z"), 1},
		{"lte time", col.Lte(at), 1}, {"lt Z", col.Lt("2026-10-27T10:00:00Z"), 0},
		{"gt +02", col.Gt("2026-10-27T11:00:00+02:00"), 1}, {"gt time", col.Gt(at), 0},
	})
}

func TestDateReadsBackAsDate(t *testing.T) { checkDateRoundTrip(t, roundTrip(t)) }

func checkDateRoundTrip(t *testing.T, ch *CrudHandler) {
	w := rtCreate(t, ch, `{"day":"2026-10-27"}`)
	wantStatus(t, w, http.StatusCreated)
	wantEq(t, decodeSingleResponse(t, w.Body.Bytes())["day"], any("2026-10-27"), "create day")
	row := rtGet(t, ch, "1")
	wantEq(t, row["day"], any("2026-10-27"), "get day")
	for _, q := range []string{"day=2026-10-27", "cursor=&limit=5"} {
		rows := rtList(t, ch, q)
		wantTrue(t, len(rows) == 1 && rows[0]["day"] == "2026-10-27", "?%s = %v", q, rows)
	}
	back, _ := json.Marshal(map[string]any{"day": row["day"]})
	wantStatus(t, rtUpdate(t, ch, "1", string(back)), http.StatusOK)
}

func TestTypedDateReadsIntoTimeAndString(t *testing.T) {
	ch := roundTrip(t)
	wantStatus(t, rtCreate(t, ch, `{"day":"2026-10-27"}`), http.StatusCreated)
	got := mustOK(NewTypedQuery[struct {
		Day time.Time `json:"day"`
	}](ch).First(context.Background()))(t)
	wantTrue(t, got.Day.Equal(time.Date(2026, 10, 27, 0, 0, 0, 0, time.UTC)), "time.Time = %v", got.Day)
	ptr := mustOK(NewTypedQuery[struct {
		Day *time.Time `json:"day"`
	}](ch).First(context.Background()))(t)
	wantTrue(t, ptr.Day != nil && ptr.Day.Format(time.DateOnly) == "2026-10-27", "*time.Time = %v", ptr)
	s := mustOK(NewTypedQuery[struct {
		Day string `json:"day"`
	}](ch).First(context.Background()))(t)
	wantEq(t, s.Day, "2026-10-27", "string day")
}

func TestJSONHugeNumberResaves(t *testing.T) { checkJSONHugeNumber(t, roundTrip(t)) }

func checkJSONHugeNumber(t *testing.T, ch *CrudHandler) {
	wantStatus(t, rtCreate(t, ch, `{"meta":"{\"a\":[1e400]}"}`), http.StatusCreated)
	rawMeta := func() string {
		w := doHTTP(t, ch.Get(), http.MethodGet, "/things/1", nil, asUser("u1"), withPathID("1"))
		wantStatus(t, w, http.StatusOK)
		return string(decodeJSON[struct {
			Data struct {
				Meta json.RawMessage `json:"meta"`
			} `json:"data"`
		}](t, w).Data.Meta)
	}
	read := rawMeta()
	wantStatus(t, rtUpdate(t, ch, "1", `{"meta":`+read+`}`), http.StatusOK)
	wantEq(t, rawMeta(), read, "meta after resave")
	wantStatus(t, rtUpdate(t, ch, "1", `{"amount":1e400}`), http.StatusBadRequest)
	wantStatus(t, rtUpdate(t, ch, "1", `{"line_2":1e400}`), http.StatusBadRequest)
}

func TestTypedDateResavesFromTime(t *testing.T) { checkTypedDateResave(t, roundTrip(t)) }

func checkTypedDateResave(t *testing.T, ch *CrudHandler) {
	ctx := context.Background()
	wantStatus(t, rtCreate(t, ch, `{"day":"2026-10-27"}`), http.StatusCreated)
	got := mustOK(NewTypedQuery[struct {
		Day time.Time `json:"day"`
	}](ch).First(ctx))(t)
	mustOK(ch.UpdateOne(ctx, "1", mustOK(MarshalEntity(got))(t)))(t)
	wantEq(t, rtGet(t, ch, "1")["day"], any("2026-10-27"), "resaved day")
	east := time.Date(2026, 10, 28, 0, 0, 0, 0, time.FixedZone("", 5*3600))
	mustOK(ch.UpdateOne(ctx, "1", map[string]any{"day": east}))(t)
	wantEq(t, rtGet(t, ch, "1")["day"], any("2026-10-28"), "+05:00 day")
	mustFail(ch.UpdateOne(ctx, "1", map[string]any{"day": "2026-10-27T10:00:00Z"}))(t)
	mustFail(ch.UpdateOne(ctx, "1", map[string]any{"day": east.Add(time.Nanosecond)}))(t)
	wantStatus(t, rtUpdate(t, ch, "1", `{"day":"2026-10-27T00:00:00Z"}`), http.StatusBadRequest)
}

func TestJSONStringRoundTrips(t *testing.T) {
	ch, db := roundTripHandler(t)
	checkJSONString(t, ch, db)
	mustExec(t, db, `UPDATE things SET meta = 'plain words' WHERE id = 1`)
	wantEq(t, rtGet(t, ch, "1")["meta"], any("plain words"), "legacy meta")
}

func checkJSONString(t *testing.T, ch *CrudHandler, db *sql.DB) {
	wantStatus(t, rtCreate(t, ch, `{"meta":"\"123\""}`), http.StatusCreated)
	row := rtGet(t, ch, "1")
	wantEq(t, row["meta"], any(`"123"`), "meta get")
	back, _ := json.Marshal(map[string]any{"meta": row["meta"]})
	wantStatus(t, rtUpdate(t, ch, "1", string(back)), http.StatusOK)
	wantEq(t, queryOne[string](t, db, `SELECT meta FROM things WHERE id = 1`), `"123"`, "stored meta")
	wantStatus(t, rtUpdate(t, ch, "1", `{"meta":{"a":"x","n":[1,"y"]}}`), http.StatusOK)
	obj, ok := rtGet(t, ch, "1")["meta"].(map[string]any)
	wantTrue(t, ok && obj["a"] == "x", "object meta = %#v", obj)
}

func checkTypedDigitColumnCase(t *testing.T, jc JSONCase) {
	t.Helper()
	ch, db := roundTripHandler(t)
	ch = ch.WithJSONCase(jc)
	type input struct {
		Line2 string `json:"line2"`
	}
	mustOK(ch.CreateOne(context.Background(), mustOK(MarshalEntity(input{Line2: "Suite 4"}))(t)))(t)
	wantEq(t, queryOne[sql.NullString](t, db, `SELECT line_2 FROM things WHERE id = 1`).String, "Suite 4", string(jc))
	patch := mustOK(MarshalEntity(input{Line2: "Suite 5"}))(t)
	mustOK(ch.UpdateOne(context.Background(), "1", patch))(t)
	mustOK(ch.BatchCreateMany(context.Background(), []map[string]any{patch}))(t)
	wantEq(t, rowCount(t, db, "things", "line_2 = 'Suite 5'"), 2, string(jc))
}

func TestTypedCreateKeepsDigitColumn(t *testing.T) {
	for _, jc := range []JSONCase{CaseSnake, CaseCamel} {
		checkTypedDigitColumnCase(t, jc)
	}
}

func TestInProcessFoldCollisionRefused(t *testing.T) {
	ch, db := roundTripHandler(t)
	mustFail(ch.CreateOne(context.Background(), map[string]any{"line_2": "a", "line2": "b"}))(t)
	wantEq(t, rowCount(t, db, "things"), 0, "rows")
}

func TestIncludedAndGroupedDateIsDate(t *testing.T) {
	ch, lines, db := orderLinesHandler(t, "due DATE", schema.Field{Name: "due", Type: schema.Date}, "2026-10-27")
	included, _ := mustOK(ch.GetOne(context.Background(), "o1", []string{"lines"}))(t)["lines"].([]map[string]any)
	wantTrue(t, len(included) == 1 && included[0]["due"] == "2026-10-27", "included = %#v", included)
	groups := mustOK(NewCrudHandler(lines, db).GroupCountAll(context.Background(), "due", ListOptions{}, 0))(t)
	wantTrue(t, len(groups) == 1 && groups[0].Value == "2026-10-27", "groups = %#v", groups)
}

func goTimeHandler(t *testing.T) *CrudHandler {
	t.Helper()
	db := openTestDB(t, `CREATE TABLE gotime (id TEXT PRIMARY KEY, name TEXT, sent_at TEXT)`)
	ent := entity.Define("gotime", entity.EntityConfig{
		Name: "gotime", Table: "gotime", Fields: []schema.Field{strField("name", true), {Name: "sent_at", Type: schema.Timestamp}},
	}.WithTimestamps(false))
	ent.SetDB(db)
	return NewCrudHandler(ent, db)
}

func TestInProcessWritesTakeAGoTime(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 3, 1, 23, 30, 0, 123456789, time.FixedZone("CST", -6*3600))
	for name, value := range map[string]any{"value": at, "pointer": &at} {
		ch := goTimeHandler(t)
		row := mustOK(ch.CreateOne(ctx, map[string]any{"name": "a", "sent_at": value}))(t)
		wantEq(t, row["sentAt"], any("2026-03-02T05:30:00.123456Z"), name)
		later := at.Add(time.Hour)
		row = mustOK(ch.UpdateOne(ctx, fmt.Sprint(row["id"]), map[string]any{"sent_at": later}))(t)
		wantEq(t, row["sentAt"], any(schema.FormatTimestamp(later)), name+" update")
	}
}

func TestInProcessWritesTakeANilGoTime(t *testing.T) {
	row := mustOK(goTimeHandler(t).CreateOne(context.Background(), map[string]any{"name": "a", "sent_at": (*time.Time)(nil)}))(t)
	wantEq(t, row["sentAt"], any(nil), "nil *time.Time")
}

func TestHooksSeeAndMaySetAGoTime(t *testing.T) {
	ch := goTimeHandler(t)
	ch.Hooks = hook.NewHookRegistry()
	at := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	var seen any
	ch.Hooks.RegisterHook(hook.BeforeCreate, func(_ context.Context, data any) error {
		body := data.(map[string]any)
		seen, body["sent_at"] = body["sent_at"], at.Add(time.Minute)
		return nil
	})
	row := mustOK(ch.CreateOne(context.Background(), map[string]any{"name": "a", "sent_at": at}))(t)
	wantEq(t, seen, any(schema.FormatTimestamp(at)), "hook saw")
	wantEq(t, row["sentAt"], any(schema.FormatTimestamp(at.Add(time.Minute))), "stored")
}

func TestAGoTimeOutsideTheStoredYearsIsRefused(t *testing.T) {
	for _, at := range []time.Time{{}, time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(0, 6, 1, 0, 0, 0, 0, time.UTC)} {
		_, err := goTimeHandler(t).CreateOne(context.Background(), map[string]any{"name": "a", "sent_at": at})
		wantEq(t, err != nil, at.Year() < 1 || at.Year() > 9999, at.String())
	}
}

func TestValidationErrorNamesItsFields(t *testing.T) {
	_, err := goTimeHandler(t).CreateOne(context.Background(), map[string]any{"sent_at": "soon"})
	wantTrue(t, err != nil && strings.HasSuffix(err.Error(), "validation failed: name is required; sent_at must be a valid RFC 3339 timestamp"), "got %q", err)
	wantEq(t, NewValidationError(nil).Error(), "validation failed", "empty validation error")
}

func TestZonelessTimestampWrites(t *testing.T) { checkZonelessTimestamp(t, roundTrip(t)) }

func TestPGZonelessTimestampWrites(t *testing.T) {
	ch, _ := pgCrudSetup(t, roundTripFields(), pgThingsDDL)
	checkZonelessTimestamp(t, ch)
}

func checkZonelessTimestamp(t *testing.T, ch *CrudHandler) {
	t.Helper()
	instant := func(id string) time.Time {
		return mustOK(time.Parse(time.RFC3339, fmt.Sprint(rtGet(t, ch, id)["occurred_at"])))(t)
	}
	var id string
	for _, tc := range [][2]string{
		{"2026-10-27T10:00", "2026-10-27T10:00:00Z"},
		{"2026-10-27T10:00:30", "2026-10-27T10:00:30Z"},
		{"2026-10-27T10:00:30.25", "2026-10-27T10:00:30.25Z"},
	} {
		w := rtCreate(t, ch, `{"occurred_at":"`+tc[0]+`"}`)
		wantStatus(t, w, http.StatusCreated)
		id = fmt.Sprint(decodeSingleResponse(t, w.Body.Bytes())["id"])
		want, _ := time.Parse(time.RFC3339, tc[1])
		wantTrue(t, instant(id).Equal(want), "create %s stored %s", tc[0], instant(id))
	}
	wantStatus(t, rtUpdate(t, ch, id, `{"occurred_at":"2026-10-28T08:15"}`), http.StatusOK)
	wantTrue(t, instant(id).Equal(time.Date(2026, 10, 28, 8, 15, 0, 0, time.UTC)), "update stored %s", instant(id))
	for _, bad := range []string{"2026-10-27", "2026-10-27T10", "2026-10-27 10:00"} {
		wantStatus(t, rtCreate(t, ch, `{"occurred_at":"`+bad+`"}`), http.StatusBadRequest)
	}
}

// --- JSON column range & JSON filter ---

func refusalText(err error) string {
	var ve *ValidationError
	if !errors.As(err, &ve) {
		return fmt.Sprintf("500 %v", err)
	}
	for field, reasons := range ve.Fields() {
		return "400 " + field + " " + reasons[0].Code()
	}
	return "400"
}

func writeJSONDoc(t *testing.T, ch *CrudHandler, routes http.Handler, kept, meta string) map[string]string {
	t.Helper()
	send := func(method, target, ct, body string) string {
		rec := doRouter(t, routes, method, target, body, withHeader("Content-Type", ct))
		return strconv.Itoa(rec.Code) + " " + rec.Body.String()
	}
	srv := mcp.NewServer()
	mustNoErr(t, RegisterEntityMCPTools(srv, ch, routes))
	text := strconv.Quote(meta)
	form, formType := multipartBody(t, "meta", meta)
	ctx := context.Background()
	_, cErr := ch.CreateOne(ctx, map[string]any{"meta": json.RawMessage(meta)})
	_, uErr := ch.UpdateOne(ctx, kept, map[string]any{"meta": meta})
	_, upErr := ch.UpsertOne(ctx, map[string]any{"id": kept, "meta": meta})
	_, tErr := srv.CallTool(ctx, "json_docs_create", map[string]any{"meta": meta})
	return map[string]string{
		"create": send("POST", "/json_docs", "application/json", `{"meta":`+text+`}`),
		"form":   send("POST", "/json_docs", formType, form),
		"patch":  send("PATCH", "/json_docs/"+kept, "application/json", `{"meta":`+text+`}`),
		"batch":  send("POST", "/json_docs/_batch", "application/json", `{"items":[{"meta":`+text+`}]}`),
		"child":  send("POST", "/json_docs", "application/json", `{"parts":[{"meta":`+text+`}]}`),
		"Create": refusalText(cErr), "Update": refusalText(uErr), "Upsert": refusalText(upErr), "MCP": fmt.Sprint(tErr),
	}
}

func assertJSONDocRefused(t *testing.T, ch *CrudHandler, routes http.Handler, meta, reason string) {
	t.Helper()
	for entry, ans := range writeJSONDoc(t, ch, routes, "kept", meta) {
		wantTrue(t, strings.Contains(ans, "400") && strings.Contains(ans, reason) && strings.Contains(ans, "meta"),
			"%s of %s answered %s, want 400 meta %s", entry, meta, ans, reason)
	}
}

func TestJSONFieldRefusesWhatJSONBCannotStore(t *testing.T) {
	forDialects(t, `CREATE TABLE json_docs (id TEXT PRIMARY KEY, parent_id TEXT, meta TEXT)`,
		`CREATE TABLE json_docs (id TEXT PRIMARY KEY, parent_id TEXT, meta JSONB)`, func(t *testing.T, db *sql.DB) {
			mustExec(t, db, `INSERT INTO json_docs (id, meta) VALUES ('kept', '{"ok":1}')`)
			docs := entity.Define("json_docs", entity.EntityConfig{
				Fields:    []schema.Field{strField("parent_id"), {Name: "meta", Type: schema.JSON}},
				Relations: []entity.Relation{entity.HasMany("parts", "json_docs", "parent_id").WithCascadeWrite(true)},
				Exposure:  &entity.ExposureConfig{Public: true, MCP: true},
			}.WithTimestamps(false))
			ch, routes := cascadeHandler(db, CaseSnake, docs), router.New()
			RegisterCrudRoutes(routes, ch, "/json_docs")
			for meta, reason := range map[string]string{
				`{"a":1e200000}`: "json_number_range", `1e200000`: "json_number_range",
				`[0.5,1e-16384]`: "json_number_range", `"\ud800"`: "invalid_text", `{"\udc00x":true}`: "invalid_text",
			} {
				assertJSONDocRefused(t, ch, routes, meta, reason)
			}
			code, _ := doJSON(t, routes.ServeHTTP, "POST", "/json_docs", `{"meta":{"a":1e200000}}`)
			wantEq(t, code, http.StatusBadRequest, "direct bad json")
			code, _ = doJSON(t, routes.ServeHTTP, "POST", "/json_docs", `{"meta":"{\"n\":1e131071,\"s\":\"\\ud83d\\ude00\"}"}`)
			wantEq(t, code, http.StatusCreated, "valid json")
			var rows int
			var meta string
			mustNoErr(t, db.QueryRow(`SELECT (SELECT COUNT(*) FROM json_docs), meta FROM json_docs WHERE id = 'kept'`).Scan(&rows, &meta))
			wantTrue(t, rows == 2 && strings.ReplaceAll(meta, " ", "") == `{"ok":1}`, "after refusals: %d rows, meta %s", rows, meta)
		})
}

func TestJSONFilterRefusedOnBothDialects(t *testing.T) {
	cfg := entity.EntityConfig{Name: "jf_plans", Table: "jf_plans", Fields: []schema.Field{strField("name", true), {Name: "features", Type: schema.JSON}}}.WithTimestamps(false)
	forDialects(t, `CREATE TABLE jf_plans (id TEXT PRIMARY KEY, name TEXT, features TEXT)`,
		`CREATE TABLE jf_plans (id TEXT PRIMARY KEY, name TEXT, features JSONB)`, func(t *testing.T, db *sql.DB) {
			mustExec(t, db, `INSERT INTO jf_plans VALUES ('p1', 'pro', '{"seats":5}')`)
			ent := entity.Define(cfg.Name, cfg)
			ent.SetDB(db)
			installSecurityOwnerExtractor(t)
			ch := NewCrudHandler(ent, db).WithJSONCase(CaseSnake)
			for _, q := range []string{
				"features=" + url.QueryEscape(`{"seats":5.0}`), "features=" + url.QueryEscape(`{"seats":5}`),
				"features_ne=" + url.QueryEscape(`{"seats":5}`), "features_in=5",
				"where=" + url.QueryEscape(`{"field":"features","value":{"seats":5}}`),
			} {
				wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/jf_plans?"+q, nil, asUser("u1")), http.StatusBadRequest)
			}
		})
}

// --- ListOptions.Deleted ---

func setupSoftDeleteNotes(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	installOwnerExtractor(t)
	return newTestHandler(t, scopedEntity("notes", "user_id", false, true, strField("title")),
		`CREATE TABLE notes (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT, deleted_at TEXT)`)
}

func TestDeletedListsOnlyTrashedRows(t *testing.T) {
	ch, db := setupSoftDeleteNotes(t)
	mustExec(t, db, `INSERT INTO notes VALUES ('n-live','alice','live note',NULL),('n-dead','alice','dead note','2026-01-01T00:00:00Z')`)
	wantListAllIDs(t, ch, ctxWithUser("alice"), ListOptions{Deleted: true}, "n-dead")
	wantCountAll(t, ch, ctxWithUser("alice"), ListOptions{Deleted: true}, 1)
	wantListAllIDs(t, ch, ctxWithUser("alice"), ListOptions{}, "n-live")
}

func TestDeletedKeepsOwnerScope(t *testing.T) {
	ch, db := setupSoftDeleteNotes(t)
	mustExec(t, db, `INSERT INTO notes VALUES ('a-dead','alice','alice dead','2026-01-01T00:00:00Z'),('b-dead','bob','bob dead','2026-01-01T00:00:00Z')`)
	wantListAllIDs(t, ch, ctxWithUser("alice"), ListOptions{Deleted: true}, "a-dead")
	wantCountAll(t, ch, ctxWithUser("alice"), ListOptions{Deleted: true}, 1)
}

func TestDeletedKeepsTenantScope(t *testing.T) {
	installOwnerExtractor(t)
	ch, db := newTestHandler(t, scopedEntity("notes", "user_id", true, true, strField("title")),
		`CREATE TABLE notes (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT, deleted_at TEXT, tenant_id TEXT)`)
	mustNoErr(t, ch.Entity.Validate())
	mustExec(t, db, `INSERT INTO notes VALUES ('a-dead','alice','tenant a dead','2026-01-01T00:00:00Z','t-a'),('tb-dead','alice','tenant b dead','2026-01-01T00:00:00Z','t-b')`)
	wantListAllIDs(t, ch, tenant.SetTenantID(ctxWithUser("alice"), "t-a"), ListOptions{Deleted: true}, "a-dead")
}

func TestDeletedKeepsWhere(t *testing.T) {
	ch, db := setupSoftDeleteNotes(t)
	mustExec(t, db, `INSERT INTO notes VALUES ('d1','alice','urgent dead','2026-01-01T00:00:00Z'),('d2','alice','quiet dead','2026-01-01T00:00:00Z')`)
	wantListAllIDs(t, ch, ctxWithUser("alice"), ListOptions{Deleted: true, Where: &filter.Predicate{Field: "title", Op: filter.OpEq, Value: "urgent dead"}}, "d1")
}

func TestDeletedWithoutSoftDeleteRefused(t *testing.T) {
	installOwnerExtractor(t)
	ch, db := setupOwnerScopedHandler(t)
	seedRow(t, db, "log-a1", "alice", "a live row")
	_, err := ch.ListAll(ctxWithUser("alice"), ListOptions{Deleted: true})
	wantTrue(t, errors.Is(err, ErrNoSoftDelete), "ListAll = %v", err)
	_, err = ch.CountAll(ctxWithUser("alice"), ListOptions{Deleted: true})
	wantTrue(t, errors.Is(err, ErrNoSoftDelete), "CountAll = %v", err)
}

// --- List filter regression & WireName list output ---

func TestListFilterNarrowsRowsAndTotalTogether(t *testing.T) {
	ch, db := newTestHandler(t, makeEntityConfig("notes", "notes", "", []schema.Field{strField("kind"), strField("title")},
		func(c *entity.EntityConfig) { c.Exposure = &entity.ExposureConfig{CRUD: new(true), Public: true} }),
		`CREATE TABLE notes (id TEXT PRIMARY KEY, kind TEXT, title TEXT)`)
	mustExec(t, db, `INSERT INTO notes VALUES ('n1','keep','first'),('n2','drop','second'),('n3','drop','third')`)
	rr := doHTTP(t, ch.List(), http.MethodGet, "/notes?kind=keep", nil)
	wantStatus(t, rr, http.StatusOK)
	env := decodeListResponse(t, rr.Body.String())
	wantTrue(t, len(env.Data) == 1 && env.Total == 1, "rows=%d total=%d", len(env.Data), env.Total)
}

func assertCardWireRow(t *testing.T, ch *CrudHandler, target string) {
	t.Helper()
	_, body := listBody(t, ch, target)
	got := decodeBodyJSON[struct{ Data []map[string]any }](t, body)
	wantEq(t, len(got.Data), 1, target)
	row := got.Data[0]
	wantEq(t, row["pan"], any("4111-SECRET"), target+" pan")
	_, isObj := row["details"].(map[string]any)
	wantTrue(t, isObj, "%s details not object: %s", target, body)
	for _, raw := range []string{"card_number", "cardNumber", "meta"} {
		_, leaked := row[raw]
		wantTrue(t, !leaked, "%s leaked raw column %s", target, raw)
	}
}

func checkWireNameListCase(t *testing.T, ent *entity.Entity, db *sql.DB, jc JSONCase) {
	t.Helper()
	ch := NewCrudHandler(ent, db).WithJSONCase(jc)
	assertCardWireRow(t, ch, "/cards")
	assertCardWireRow(t, ch, "/cards?fields=meta,card_number")
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterList, func(_ context.Context, data any) error {
		for _, r := range data.(*hook.ListPayload).Results {
			delete(r, "pan")
		}
		return nil
	})
	wantTrue(t, !strings.Contains(doHTTP(t, ch.List(), http.MethodGet, "/cards", nil).Body.String(), "4111-SECRET"), "AfterList left value")
}

func TestListServesWireNames(t *testing.T) {
	db := openTestDB(t, `CREATE TABLE cards (id TEXT PRIMARY KEY, card_number TEXT, meta TEXT); INSERT INTO cards VALUES ('c1','4111-SECRET','{"k":1}')`)
	ent := entity.Define("cards", entity.EntityConfig{
		Fields:   []schema.Field{strField("id"), {Name: "card_number", Type: schema.String, WireName: "pan"}, {Name: "meta", Type: schema.JSON, WireName: "details"}},
		Exposure: &entity.ExposureConfig{Public: true},
	}.WithTimestamps(false))
	for _, jc := range []JSONCase{CaseSnake, CaseCamel} {
		t.Run(string(jc), func(t *testing.T) { checkWireNameListCase(t, ent, db, jc) })
	}
}

// --- ListOptions Where, Fields, and Filters ---

func invoicePred(t *testing.T, text string) *filter.Predicate {
	t.Helper()
	return mustOK(dsl.ParsePredicate(text, []schema.Field{
		strField("status"), intField("amount"), strField("user_id"),
		{Name: "note", Type: schema.String, NoQuery: true}, {Name: "internal_score", Type: schema.String, Hidden: true},
	}))(t)
}

func TestListAllWhereORCannotWidenOwnerScope(t *testing.T) {
	ch, db := setupInvoiceWorld(t)
	mustExec(t, db, `INSERT INTO invoices (id,user_id,status,amount) VALUES ('a1','alice','open',100),('b1','bob','open',200)`)
	opts := ListOptions{Where: invoicePred(t, `status = "open" or amount >= 0`)}
	wantListAllIDs(t, ch, ctxWithUser("alice"), opts, "a1")
	wantCountAll(t, ch, ctxWithUser("alice"), opts, 1)
}

func TestListAllWhereFiltersRows(t *testing.T) {
	ch, db := setupInvoiceWorld(t)
	mustExec(t, db, `INSERT INTO invoices (id,user_id,status,amount) VALUES ('a1','alice','open',500),('a2','alice','paid',50)`)
	wantListAllIDs(t, ch, ctxWithUser("alice"), ListOptions{Where: invoicePred(t, `status = "open" and amount >= 100`)}, "a1")
}

func TestListAllWhereContainsMatchesLiteral(t *testing.T) {
	ch, db := setupInvoiceWorld(t)
	mustExec(t, db, `INSERT INTO invoices (id,user_id,status) VALUES ('lit','alice','rate 50%'),('wild','alice','rate 501'),('mid','alice','a 50% b')`)
	opts := ListOptions{Where: invoicePred(t, `status contains "50%"`)}
	got := idsOf(mustOK(ch.ListAll(ctxWithUser("alice"), opts))(t))
	wantTrue(t, len(got) == 2 && !slices.Contains(got, "wild"), "contains 50%% matched %v", got)
	wantCountAll(t, ch, ctxWithUser("alice"), opts, 2)
}

func TestListAllWhereValidatedInPlace(t *testing.T) {
	ch, _ := setupInvoiceWorld(t)
	ctx := ctxWithUser("alice")
	for name, p := range map[string]*filter.Predicate{
		"unknown":     {Field: "nope", Op: filter.OpEq, Value: "x"},
		"hidden":      {Field: "internal_score", Op: filter.OpEq, Value: "x"},
		"noquery":     {Field: "note", Op: filter.OpEq, Value: "x"},
		"metachars":   {Field: "id; DROP TABLE invoices; --", Op: filter.OpEq, Value: "1"},
		"bad op/type": {Field: "amount", Op: filter.OpLike, Value: "5"},
	} {
		wantListAllAndCountErr(t, ch, ctx, ListOptions{Where: p}, name)
	}
}

func TestListAllWhereNilIsNoop(t *testing.T) {
	ch, db := setupInvoiceWorld(t)
	mustExec(t, db, `INSERT INTO invoices (id,user_id,status) VALUES ('a1','alice','open')`)
	wantListAllIDs(t, ch, ctxWithUser("alice"), ListOptions{}, "a1")
}

func TestListAllFieldsProjectsColumns(t *testing.T) {
	ch, db := setupInvoiceWorld(t)
	mustExec(t, db, `INSERT INTO invoices (id,user_id,status,amount,note) VALUES ('a1','alice','open',5,'n')`)
	rows := mustOK(ch.ListAll(ctxWithUser("alice"), ListOptions{Fields: []string{"status"}}))(t)
	wantTrue(t, len(rows) == 1 && rows[0]["status"] == "open" && rows[0]["id"] == "a1" && rows[0]["user_id"] == "alice", "row = %v", rows)
	for _, absent := range []string{"amount", "note"} {
		_, ok := rows[0][absent]
		wantTrue(t, !ok, "unasked column %q returned", absent)
	}
}

func TestListAllFieldsRefuses(t *testing.T) {
	ch, _ := setupInvoiceWorld(t)
	for name, fields := range map[string][]string{"unknown": {"nope"}, "hidden": {"internal_score"}} {
		wantListAllAndCountErr(t, ch, ctxWithUser("alice"), ListOptions{Fields: fields}, name)
	}
}

func TestListAllFieldsStillRunsAfterList(t *testing.T) {
	ch, db := setupInvoiceWorld(t)
	mustExec(t, db, `INSERT INTO invoices (id,user_id,status) VALUES ('a1','alice','open')`)
	ch.Hooks.RegisterHook(hook.AfterList, func(_ context.Context, data any) error {
		if lp, ok := data.(*hook.ListPayload); ok {
			for _, r := range lp.Results {
				r["status"] = "MASKED"
			}
		}
		return nil
	})
	rows := mustOK(ch.ListAll(WithReadHooks(ctxWithUser("alice")), ListOptions{Fields: []string{"status"}}))(t)
	wantTrue(t, len(rows) == 1 && rows[0]["status"] == "MASKED", "rows = %v", rows)
}

func TestListAllWhereWithFilters(t *testing.T) {
	ch, db := setupInvoiceWorld(t)
	mustExec(t, db, `INSERT INTO invoices (id,user_id,status,amount) VALUES
		('a1','alice','open',500),('a2','alice','open',5),('a3','alice','paid',500),('b1','bob','open',500)`)
	opts := ListOptions{
		Filters: []filter.ParsedFilter{{Field: "status", Op: filter.OpEq, Value: "open"}},
		Where:   invoicePred(t, `amount >= 100 or amount = 1`),
	}
	wantListAllIDs(t, ch, ctxWithUser("alice"), opts, "a1")
	wantCountAll(t, ch, ctxWithUser("alice"), opts, 1)
}

func TestListAllFieldsReadsNoQueryColumn(t *testing.T) {
	ch, db := setupInvoiceWorld(t)
	mustExec(t, db, `INSERT INTO invoices (id,user_id,status,note) VALUES ('a1','alice','open','n')`)
	rows := mustOK(ch.ListAll(ctxWithUser("alice"), ListOptions{Fields: []string{"note"}}))(t)
	wantTrue(t, len(rows) == 1 && rows[0]["note"] == "n", "NoQuery row = %v", rows)
}

func TestListAllRefusesLikeOnIntFilter(t *testing.T) {
	ch, db := setupInvoiceWorld(t)
	mustExec(t, db, `INSERT INTO invoices (id,user_id,status,amount) VALUES ('a1','alice','open',500)`)
	wantListAllAndCountErr(t, ch, ctxWithUser("alice"), ListOptions{Filters: []filter.ParsedFilter{{Field: "amount", Op: filter.OpLike, Value: "5"}}}, "like on Int")
	wantListAllIDs(t, ch, ctxWithUser("alice"), ListOptions{Filters: []filter.ParsedFilter{{Field: "amount", Op: filter.OpGte, Value: "100"}}}, "a1")
}

func TestListAllFilterResolvesWireName(t *testing.T) {
	ch, db := newTestHandler(t, entity.EntityConfig{
		Name: "items", Table: "items", Fields: []schema.Field{{Name: "amount", WireName: "total", Type: schema.Int}},
	}.WithTimestamps(false), `CREATE TABLE items (id TEXT PRIMARY KEY, amount INTEGER)`)
	mustExec(t, db, `INSERT INTO items VALUES ('a1', 500), ('a2', 50)`)
	ch.Hooks = hook.NewHookRegistry()
	opts := ListOptions{Filters: []filter.ParsedFilter{{Field: "total", Op: filter.OpGte, Value: "100"}}}
	wantListAllIDs(t, ch, context.Background(), opts, "a1")
	wantCountAll(t, ch, context.Background(), opts, 1)
	wantEq(t, opts.Filters[0].Field, "total", "caller filter preserved")
}

// --- Offset page, page overflow, & projection required keys ---

func assertOffsetEnvelope(t *testing.T, ch *CrudHandler, query string, wantPage int, wantFirst string) {
	t.Helper()
	for _, mode := range []string{"", "&stream=true"} {
		rec := doHTTP(t, ch.List(), http.MethodGet, "/docs?sort=id&"+query+mode, nil, asUser("u1"))
		wantStatus(t, rec, http.StatusOK)
		resp := decodeListResponse(t, rec.Body.String())
		wantTrue(t, len(resp.Data) > 0 && resp.Data[0]["id"] == wantFirst, "?%s%s first=%v want %s", query, mode, resp.Data, wantFirst)
		wantEq(t, resp.Page, wantPage, query+mode)
	}
}

func TestListEnvelopePageFollowsOffset(t *testing.T) {
	ch, db := newTestHandler(t, entity.EntityConfig{
		Name: "docs", Table: "docs", Fields: []schema.Field{strField("title")},
	}.WithTimestamps(false), `CREATE TABLE docs (id TEXT PRIMARY KEY, title TEXT)`)
	for i := range 7 {
		mustExec(t, db, `INSERT INTO docs VALUES (?, 't')`, fmt.Sprintf("d%d", i))
	}
	for _, tc := range []struct {
		query, wantFirst string
		wantPage         int
	}{
		{"offset=4&limit=2", "d4", 3}, {"offset=5&limit=2", "d5", 3},
		{"page=2&offset=0&limit=2", "d0", 1}, {"offset=0&limit=2", "d0", 1},
		{"page=3&limit=2", "d4", 3}, {"offset=-1&page=2&limit=2", "d2", 2},
	} {
		assertOffsetEnvelope(t, ch, tc.query, tc.wantPage, tc.wantFirst)
	}
}

const hugePageWrapPositive int64 = 4611686018427387906

func TestListRefusesOverflowingPage(t *testing.T) {
	ch := pageOverflowHandler(t)
	queries := []string{
		fmt.Sprintf("page=%d&limit=4", hugePageWrapPositive), "page=9223372036854775807&limit=20",
		"page=99999999999999999999999&limit=20", "offset=99999999999999999999999&limit=20",
	}
	for _, stream := range []string{"", "&stream=true"} {
		for _, q := range queries {
			wantRecErr(t, doHTTP(t, ch.List(), http.MethodGet, "/items?sort=n&"+q+stream, nil, asUser("u1")), http.StatusBadRequest, "offset_too_large")
		}
	}
	req := buildTestRequest(t, http.MethodGet, "/items?offset=99999999999999999999999", nil, asUser("u1"))
	rec := httptest.NewRecorder()
	ch.ServeStreamingList(req.Context(), rec, req, ch.visibleFields(), nil, nil, nil, 1, 20, nil)
	wantRecErr(t, rec, http.StatusBadRequest, "offset_too_large")
	for _, q := range []string{"page=2&limit=4", "page=5000&limit=20", "offset=4&limit=4"} {
		wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/items?sort=n&"+q, nil, asUser("u1")), http.StatusOK)
	}
}

func TestExplicitOffsetBeyondCapRejected(t *testing.T) {
	ch, db := setupCamelDocsHandler(t)
	mustExec(t, db, `INSERT INTO reddocs (id, body_text) VALUES ('r1', 'x'), ('r2', 'y')`)
	wantTrue(t, doHTTP(t, ch.List(), http.MethodGet, "/api/reddocs?offset=9223372036854775807&limit=1", nil, asUser("alice")).Code != http.StatusOK, "huge offset accepted")
}

func TestCursorListIgnoresOffsetBounds(t *testing.T) {
	ch := pageOverflowHandler(t)
	check := func(t *testing.T, query, wantID string) pagination.CursorPage {
		t.Helper()
		rec := doHTTP(t, ch.List(), http.MethodGet, "/items?"+query, nil, asUser("u1"))
		wantStatus(t, rec, http.StatusOK)
		page := decodeJSON[pagination.CursorPage](t, rec)
		wantTrue(t, len(page.Data) == 1 && page.Data[0]["id"] == wantID && page.HasMore && page.Cursor != "", "?%s = %+v", query, page)
		return page
	}
	t.Run("deep page", func(t *testing.T) { check(t, "cursor=&limit=1&page=99999999999999999999999", "i-1") })
	t.Run("deep offset", func(t *testing.T) {
		first := check(t, "cursor=&limit=1", "i-1")
		check(t, "cursor="+url.QueryEscape(first.Cursor)+"&limit=1&offset=99999999999999999999999&stream=true", "i-2")
	})
}

func TestStreamingListZeroLimitNoPanic(t *testing.T) {
	ch := pageOverflowHandler(t)
	defer func() { wantTrue(t, recover() == nil, "ServeStreamingList panicked on limit=0") }()
	req := buildTestRequest(t, http.MethodGet, "/items?stream=true", nil, asUser("u1"))
	ch.ServeStreamingList(context.Background(), httptest.NewRecorder(), req, ch.visibleFields(), nil, nil, nil, 1, 0, nil)
}

func projectionItemsHandler(t *testing.T) *CrudHandler {
	t.Helper()
	ch, db := newTestHandler(t, makeEntityConfig("items", "items", "", []schema.Field{strField("title"), strField("status", true)}),
		`CREATE TABLE items (id TEXT PRIMARY KEY, title TEXT, status TEXT NOT NULL)`)
	mustExec(t, db, `INSERT INTO items VALUES ('i1', 't', 'open')`)
	return ch
}

func TestProjectionKeepsRequiredKeys(t *testing.T) {
	rr := doHTTP(t, projectionItemsHandler(t).List(), http.MethodGet, "/items?fields=title", nil, asUser("alice"))
	wantStatus(t, rr, http.StatusOK)
	page := decodeListResponse(t, rr.Body.String())
	wantEq(t, len(page.Data), 1, "rows")
	wantTrue(t, slices.Equal(slices.Sorted(maps.Keys(page.Data[0])), []string{"id", "status", "title"}) && page.Data[0]["status"] == "open", "row=%v", page.Data[0])
}

func TestGetProjectionKeepsRequiredKeys(t *testing.T) {
	rr := doHTTP(t, projectionItemsHandler(t).Get(), http.MethodGet, "/items/i1?fields=title", nil, asUser("alice"), withPathID("i1"))
	wantStatus(t, rr, http.StatusOK)
	wantTrue(t, slices.Equal(slices.Sorted(maps.Keys(decodeSingleResponse(t, rr.Body.Bytes()))), []string{"id", "status", "title"}), "get keys")
}

func TestProjectionRequiredKeysSkipHidden(t *testing.T) {
	ch, _ := newTestHandler(t, makeEntityConfig("items", "items", "", []schema.Field{
		strField("title"), {Name: "hash", Type: schema.String, Required: true, Hidden: true},
	}), `CREATE TABLE items (id TEXT PRIMARY KEY, title TEXT, hash TEXT NOT NULL)`)
	cols := mustOK(ch.projectFromRequestQ(httptest.NewRequest(http.MethodGet, "/items?fields=title", nil).URL.Query()))(t)
	wantTrue(t, !slices.Contains(cols, "hash"), "projection resurrected hidden column: %v", cols)
}

// --- Read query AST guard, read query controls, & reserved names ---

var softDeleteRequestCallers = map[string]bool{
	"pivotLinked": true, "selectPreImage": true, "GetOne": true,
	"scopedSelect": true, "CountAll": true, "UpsertOne": true, "buildSelect": true, "Count": true,
}

var forbiddenPkgQueryFuncs = map[string][]string{
	"net/url": {"ParseQuery"},
	"github.com/DonaldMurillo/gofastr/framework/filter":     {"ParseFilters", "ParseSort"},
	"github.com/DonaldMurillo/gofastr/framework/pagination": {"ParsePagination", "ParseCursorPagination"},
	"github.com/DonaldMurillo/gofastr/framework/softdelete": {"WithTrashed"},
}

func fileImportAliases(file *ast.File) map[string]string {
	imports := make(map[string]string, len(file.Imports))
	for _, imp := range file.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		parts := strings.Split(path, "/")
		alias := parts[len(parts)-1]
		if imp.Name != nil {
			alias = imp.Name.Name
		}
		imports[alias] = path
	}
	return imports
}

func queryReadCallViolation(call *ast.CallExpr, fnName string) (token.Pos, string) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return token.NoPos, ""
	}
	if sel.Sel.Name == "Query" && len(call.Args) == 0 {
		return sel.Pos(), "Query()"
	}
	if (sel.Sel.Name == "ApplySoftDeleteFilter" || sel.Sel.Name == "ApplySoftDeleteFilterCount") && !softDeleteRequestCallers[fnName] {
		return sel.Pos(), sel.Sel.Name + " in " + fnName + " (thread the parsed values into applySoftDeleteFilterQ, or add a write-path caller to softDeleteRequestCallers)"
	}
	return token.NoPos, ""
}

func queryReadSelectorViolation(sel *ast.SelectorExpr, imports map[string]string) string {
	if slices.Contains([]string{"RawQuery", "FormValue", "PostFormValue", "Form", "PostForm", "ParseForm"}, sel.Sel.Name) {
		return sel.Sel.Name
	}
	if pkg, ok := sel.X.(*ast.Ident); ok && slices.Contains(forbiddenPkgQueryFuncs[imports[pkg.Name]], sel.Sel.Name) {
		return sel.Sel.Name
	}
	return ""
}

func inspectQueryReadFunc(fn *ast.FuncDecl, imports map[string]string, report func(token.Pos, string)) {
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok {
			if pos, what := queryReadCallViolation(call, fn.Name.Name); what != "" {
				report(pos, what)
			}
			return true
		}
		if sel, ok := node.(*ast.SelectorExpr); ok {
			if what := queryReadSelectorViolation(sel, imports); what != "" {
				report(sel.Pos(), what)
			}
		}
		return true
	})
}

func queryReadViolations(fset *token.FileSet, file *ast.File) []string {
	imports := fileImportAliases(file)
	var out []string
	report := func(pos token.Pos, what string) {
		out = append(out, fmt.Sprintf("%s: query read %s must live in query_read.go", fset.Position(pos), what))
	}
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
			inspectQueryReadFunc(fn, imports, report)
		}
	}
	return out
}

func TestReadQueryGuard(t *testing.T) {
	for _, entry := range mustOK(os.ReadDir("."))(t) {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || name == "query_read.go" {
			continue
		}
		fset := token.NewFileSet()
		for _, msg := range queryReadViolations(fset, mustOK(parser.ParseFile(fset, name, nil, 0))(t)) {
			t.Error(msg)
		}
	}
}

func TestReadQueryGuardMatcher(t *testing.T) {
	const src = `package crud
import (
	"net/url"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	pg "github.com/DonaldMurillo/gofastr/framework/pagination"
)
func viaAlias(r *http.Request) { u := r.URL; _ = u.Query() }
func viaRaw(r *http.Request) { u := r.URL; _, _ = url.ParseQuery(u.RawQuery) }
func viaForm(r *http.Request) { _ = r.ParseForm(); _ = r.Form }
func viaFilter(r *http.Request) { _, _ = filter.ParseFilters(r, nil) }
func viaPagination(r *http.Request) { _, _, _ = pg.ParseCursorPagination(r) }
func serveSomething(ch *CrudHandler, r *http.Request) { ch.ApplySoftDeleteFilter(nil, r) }
func selectPreImage(ch *CrudHandler, r *http.Request) { ch.ApplySoftDeleteFilter(nil, r) }
func threaded(ch *CrudHandler, q url.Values) { _ = q.Get("page"); ch.applySoftDeleteFilterQ(nil, q, nil) }
`
	fset := token.NewFileSet()
	got := strings.Join(queryReadViolations(fset, mustOK(parser.ParseFile(fset, "fixture.go", src, 0))(t)), "\n")
	for _, want := range []string{":7:", ":8:", ":9:", ":10:", ":11:", ":12:"} {
		wantTrue(t, strings.Contains(got, "fixture.go"+want), "no violation on %s:\n%s", want, got)
	}
	for _, quiet := range []string{":13:", ":14:"} {
		wantTrue(t, !strings.Contains(got, "fixture.go"+quiet), "violation on quiet %s:\n%s", quiet, got)
	}
}

func TestReadQueryControlClassification(t *testing.T) {
	wantTrue(t, slices.IsSorted(singleValueQueryKeys[:]), "singleValueQueryKeys unsorted")
	classified := append(append([]string(nil), singleValueQueryKeys[:]...), "sort")
	slices.Sort(classified)
	wantTrue(t, slices.Equal(classified, filter.ListControlParams()), "policy %v != reserved %v", classified, filter.ListControlParams())
}

func TestReadQueryRepeatedOrder(t *testing.T) {
	ch, _ := covItems(t, nil, 0)
	for _, raw := range []string{"where=&where=&include=&include=&fields=name&fields=name", "fields=name&fields=name&include=&include=&where=&where="} {
		_, err := ch.readQuery(httptest.NewRequest("GET", "/items?"+raw, nil))
		wantErrSub(t, err, `"fields"`)
	}
}

type reservedNameRow struct {
	key, control, bug string
	want              func(t *testing.T, ids []string, body string)
}

var reservedNameRows = []reservedNameRow{
	{key: "cursor", control: "cursor=&limit=2", want: wantIDs("a", "b")},
	{key: "direction", control: "cursor=&direction=forward&limit=1", want: wantIDs("a")},
	{key: "fields", control: "fields=title&sort=id", want: func(t *testing.T, ids []string, body string) {
		t.Helper()
		wantIDs("a", "b", "c")(t, ids, body)
		wantTrue(t, !strings.Contains(body, `"page":"page-`), "unrequested col projected: %s", body)
	}},
	{key: "include", control: "include=&sort=id", want: wantIDs("a", "b", "c")},
	{key: "limit", control: "limit=1&sort=id", want: wantIDs("a")},
	{key: "offset", control: "offset=1&limit=1&sort=id", want: wantIDs("b")},
	{key: "page", control: "page=2&limit=1&sort=id", want: wantIDs("b")},
	{key: "per_page", control: "per_page=1&sort=id", want: wantIDs("a")},
	{key: "q", control: "q=orchard", want: wantIDs("b")},
	{key: "sort", control: "sort=-id", want: wantIDs("c", "b", "a")},
	{key: "stream", control: "stream=true&sort=id", want: wantIDs("a", "b", "c")},
	{key: "trashed", control: "trashed=false&sort=id", want: wantIDs("a", "b", "c")},
	{key: "where", control: `where={"field":"title","op":"eq","value":"meadow"}`, want: wantIDs("c")},
}

var listToolControlArgs = map[string]string{"limit": "integer", "offset": "integer", "page": "integer", "per_page": "integer", "q": "string", "sort": "string"}

func TestReservedNamesTableCoversTheParser(t *testing.T) {
	keys := make([]string, len(reservedNameRows))
	for i, row := range reservedNameRows {
		keys[i] = row.key
	}
	slices.Sort(keys)
	wantTrue(t, slices.Equal(keys, filter.ListControlParams()), "rows %v != controls %v", keys, filter.ListControlParams())
}

func reservedNamesHandler(t *testing.T) (*CrudHandler, *router.Router) {
	t.Helper()
	fields, cols := []schema.Field{strField("title")}, []string{"id TEXT PRIMARY KEY", "title TEXT"}
	for _, row := range reservedNameRows {
		fields, cols = append(fields, strField(row.key)), append(cols, `"`+row.key+`" TEXT`)
	}
	db := openTestDB(t, "CREATE TABLE reserved ("+strings.Join(cols, ", ")+")")
	var seed []map[string]any
	for id, title := range map[string]string{"a": "garden", "b": "orchard", "c": "meadow"} {
		rec := map[string]any{"id": id, "title": title}
		for _, row := range reservedNameRows {
			rec[`"`+row.key+`"`] = row.key + "-" + id
		}
		seed = append(seed, rec)
	}
	seedRows(t, db, "reserved", seed)
	ent := entity.Define("reserved", entity.EntityConfig{Table: "reserved", Fields: fields, SearchFields: []string{"title"}}.WithTimestamps(false))
	ent.SetDB(db)
	ch := NewCrudHandler(ent, db).WithJSONCase(CaseSnake)
	r := router.New()
	RegisterCrudRoutes(r, ch, "/reserved")
	return ch, r
}

func reservedList(t *testing.T, ch *CrudHandler, query string) ([]string, string) {
	t.Helper()
	rec := doHTTP(t, ch.List(), http.MethodGet, "/reserved?"+query, nil, asUser("alice"))
	wantStatus(t, rec, http.StatusOK)
	body := rec.Body.String()
	var resp struct{ Data []map[string]any }
	if json.Unmarshal([]byte(body), &resp) == nil {
		return idsOf(resp.Data), body
	}
	var ids []string
	for line := range strings.SplitSeq(strings.TrimSpace(body), "\n") {
		var row map[string]any
		if json.Unmarshal([]byte(line), &row) == nil {
			if id, ok := row["id"].(string); ok {
				ids = append(ids, id)
			}
		}
	}
	return ids, body
}

func TestReservedNamesKeepBothMeanings(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := reservedNamesHandler(t)
	for _, row := range reservedNameRows {
		t.Run(row.key+"/filter", func(t *testing.T) {
			ids, body := reservedList(t, ch, url.Values{filter.BracketKey(row.key, filter.OpEq): {row.key + "-b"}}.Encode())
			wantIDs("b")(t, ids, body)
		})
		t.Run(row.key+"/control", func(t *testing.T) {
			if row.bug != "" {
				t.Skip(row.bug)
			}
			ids, body := reservedList(t, ch, row.control)
			row.want(t, ids, body)
		})
	}
}

func mcpListIDs(t *testing.T, srv *mcp.Server, ctx context.Context, args map[string]any) []string {
	t.Helper()
	rows, _ := mustOK(srv.CallTool(ctx, "reserved_list", args))(t).(map[string]any)["data"].([]any)
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = r.(map[string]any)["id"].(string)
	}
	return ids
}

func queryToolArgs(t *testing.T, query string) map[string]any {
	t.Helper()
	q := mustOK(url.ParseQuery(query))(t)
	out := make(map[string]any, len(q))
	for k, vs := range q {
		if listToolControlArgs[k] == "integer" {
			out[k] = mustOK(strconv.Atoi(vs[0]))(t)
		} else {
			out[k] = vs[0]
		}
	}
	return out
}

func checkMCPReservedFilter(t *testing.T, srv *mcp.Server, ctx context.Context, props map[string]any, row reservedNameRow) {
	t.Helper()
	if ps, ok := props[row.key].(map[string]any); ok && ps["type"] == "string" && listToolControlArgs[row.key] == "" {
		t.Errorf("schema %q is bare column filter", row.key)
	}
	fk := filter.BracketKey(row.key, filter.OpEq)
	ps, ok := props[fk].(map[string]any)
	wantTrue(t, ok && ps["type"] == "string", "schema %q = %v", fk, props[fk])
	wantTrue(t, slices.Equal(mcpListIDs(t, srv, ctx, map[string]any{fk: row.key + "-c"}), []string{"c"}), "filter %s", fk)
}

func checkMCPReservedControl(t *testing.T, srv *mcp.Server, ctx context.Context, props map[string]any, row reservedNameRow) {
	t.Helper()
	ps, _ := props[row.key].(map[string]any)
	wantEq(t, ps["type"], any(listToolControlArgs[row.key]), row.key+" type")
	if row.bug != "" {
		t.Skip(row.bug)
	}
	row.want(t, mcpListIDs(t, srv, ctx, queryToolArgs(t, row.control)), "")
}

func TestReservedNamesMCPListTool(t *testing.T) {
	installOwnerExtractor(t)
	ch, r := reservedNamesHandler(t)
	srv := mcp.NewServer()
	mustNoErr(t, RegisterEntityMCPTools(srv, ch, r))
	ctx := handler.SetUser(context.Background(), &testUser{id: "alice"})
	props := listToolSchema(ch.Entity, nil)["properties"].(map[string]any)
	for _, row := range reservedNameRows {
		t.Run(row.key+"/filter", func(t *testing.T) { checkMCPReservedFilter(t, srv, ctx, props, row) })
		if _, takes := listToolControlArgs[row.key]; takes {
			t.Run(row.key+"/control", func(t *testing.T) { checkMCPReservedControl(t, srv, ctx, props, row) })
		}
	}
}

// --- Search & unconfigured search ---

var _ = filter.MaxSearchTerms

func setupSearchHandler(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	installOwnerExtractor(t)
	ch, db := newTestHandler(t, entity.EntityConfig{
		Name: "sarticles", Table: "sarticles",
		Fields:       []schema.Field{strField("user_id"), strField("title"), {Name: "body", Type: schema.Text}},
		Scope:        &entity.ScopeConfig{OwnerField: "user_id"},
		SearchFields: []string{"title", "body"},
	}.WithTimestamps(false), `CREATE TABLE sarticles (id TEXT PRIMARY KEY, user_id TEXT, title TEXT, body TEXT, deleted_at TEXT)`)
	mustExec(t, db, `INSERT INTO sarticles (id, user_id, title, body) VALUES
		('a1','alice','Go concurrency','Goroutines and channels'),('a2','alice','Rust safety','Ownership and borrowing'),
		('b1','bob','Go testing','Table driven tests'),('b2','bob','Python async','Asyncio coroutines')`)
	return ch, db
}

func searchBody(t *testing.T, ch *CrudHandler, path string) string {
	t.Helper()
	rec := doHTTP(t, ch.List(), http.MethodGet, path, nil, asUser("alice"))
	wantStatus(t, rec, http.StatusOK)
	return rec.Body.String()
}

func searchResp(t *testing.T, ch *CrudHandler, path string) ListResponse {
	t.Helper()
	return decodeListResponse(t, searchBody(t, ch, path))
}

func TestSearch_QRespectsOwnerScope(t *testing.T) {
	ch, _ := setupSearchHandler(t)
	body := searchBody(t, ch, "/api/sarticles?q=go")
	wantTrue(t, strings.Contains(body, "a1") && !strings.Contains(body, "b1"), "owner search = %s", body)
}

func TestSearch_QComposesWithFieldFilters(t *testing.T) {
	ch, _ := setupSearchHandler(t)
	wantEq(t, len(searchResp(t, ch, "/api/sarticles?q=go&title_like=concurrency").Data), 1, "composed")
}

func TestSearch_CountEnvelopeMatches(t *testing.T) {
	ch, _ := setupSearchHandler(t)
	lr := searchResp(t, ch, "/api/sarticles?q=go")
	wantTrue(t, lr.Total == 1 && len(lr.Data) == 1, "total=%d rows=%d", lr.Total, len(lr.Data))
}

func TestSearch_CursorHonorsQ(t *testing.T) {
	ch, _ := setupSearchHandler(t)
	body := searchBody(t, ch, "/api/sarticles?q=go&cursor=&limit=10")
	wantTrue(t, strings.Contains(body, "cursor") && !strings.Contains(body, "rust"), "cursor search = %s", body)
}

func TestSearch_StreamHonorsQ(t *testing.T) {
	ch, _ := setupSearchHandler(t)
	body := searchBody(t, ch, "/api/sarticles?q=go&stream=true&limit=10")
	wantTrue(t, strings.Contains(body, "a1") && !strings.Contains(strings.ToLower(body), "rust"), "stream search = %s", body)
}

func TestSearch_QColumnEdge(t *testing.T) {
	installOwnerExtractor(t)
	ch, db := newTestHandler(t, entity.EntityConfig{
		Name: "sedge", Table: "sedge", Fields: []schema.Field{strField("user_id"), strField("title"), strField("q")},
		Scope: &entity.ScopeConfig{OwnerField: "user_id"}, SearchFields: []string{"title"},
	}.WithTimestamps(false), `CREATE TABLE sedge (id TEXT PRIMARY KEY, user_id TEXT, title TEXT, q TEXT)`)
	mustExec(t, db, `INSERT INTO sedge VALUES ('e1','alice','quality score','metric'),('e2','alice','other','quantity')`)
	body := searchBody(t, ch, "/api/sedge?q=quality")
	wantTrue(t, strings.Contains(body, "e1") && !strings.Contains(body, "e2"), "q-edge = %s", body)
	body = searchBody(t, ch, "/api/sedge?q=quality&q%5Beq%5D=quantity")
	wantTrue(t, !strings.Contains(body, "e1") && !strings.Contains(body, "e2"), "q[eq] = %s", body)
}

func TestSearchQPreservesExplicitFilters(t *testing.T) {
	for _, tc := range []struct {
		name, filter string
		field        schema.Field
	}{
		{"integer", "q%5Beq%5D=9", intField("q")},
		{"wire alias", "query=9", schema.Field{Name: "q", WireName: "query", Type: schema.String}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch, db := newTestHandler(t, entity.EntityConfig{
				Name: "items", Table: "items", Fields: []schema.Field{tc.field, strField("title")}, SearchFields: []string{"title"},
			}.WithTimestamps(false), "CREATE TABLE items (id TEXT PRIMARY KEY, q INTEGER, title TEXT)")
			mustExec(t, db, `INSERT INTO items VALUES ('match', 5, 'orchard'), ('other', 9, 'garden')`)
			wantEq(t, searchResp(t, ch, "/items?q=orchard").Total, 1, "search total")
			wantEq(t, searchResp(t, ch, "/items?q=orchard&"+tc.filter).Total, 0, "search+filter")
		})
	}
}

func TestSearch_MultiTokenAND(t *testing.T) {
	ch, _ := setupSearchHandler(t)
	wantEq(t, len(searchResp(t, ch, "/api/sarticles?q=go%20concurrency").Data), 1, "multi-token")
}

func TestSearch_ListAllParity(t *testing.T) {
	ch, _ := setupSearchHandler(t)
	wantListAllIDs(t, ch, signedIn("alice"), ListOptions{Search: "go"}, "a1")
	wantCountAll(t, ch, signedIn("alice"), ListOptions{Search: "go"}, 1)
}

func TestSearch_ListAllNoSearchFieldsError(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := newTestHandler(t, scopedEntity("sbare", "user_id", false, false, strField("note")),
		`CREATE TABLE sbare (id TEXT PRIMARY KEY, user_id TEXT, note TEXT)`)
	mustFail(ch.ListAll(signedIn("alice"), ListOptions{Search: "hello"}))(t)
}

func TestSearch_CaseInsensitive(t *testing.T) {
	ch, _ := setupSearchHandler(t)
	for _, q := range []string{"GO", "Go", "go", "gO"} {
		wantEq(t, len(searchResp(t, ch, "/api/sarticles?q="+q).Data), 1, q)
	}
}

func TestSearch_DefinePanics(t *testing.T) {
	for _, tc := range []struct {
		name, errMsg string
		fields       []schema.Field
		search       []string
	}{
		{"unknown_field", "not a declared field", []schema.Field{strField("title")}, []string{"nonexistent"}},
		{"hidden_field", "Hidden", []schema.Field{{Name: "secret", Type: schema.String, Hidden: true}}, []string{"secret"}},
		{"non_text", "String or Text", []schema.Field{intField("count")}, []string{"count"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				msg, ok := recover().(string)
				wantTrue(t, ok && strings.Contains(msg, tc.errMsg), "panic = %q, want %q", msg, tc.errMsg)
			}()
			entity.Define("bad", entity.EntityConfig{Fields: tc.fields, SearchFields: tc.search}.WithTimestamps(false))
		})
	}
}

func TestSearch_SoftDeleteRespected(t *testing.T) {
	installOwnerExtractor(t)
	cfg := scopedEntity("ssoft", "user_id", false, true, strField("title"))
	cfg.SearchFields = []string{"title"}
	ch, db := newTestHandler(t, cfg, `CREATE TABLE ssoft (id TEXT PRIMARY KEY, user_id TEXT, title TEXT, deleted_at TEXT)`)
	mustExec(t, db, `INSERT INTO ssoft VALUES ('s1','alice','visible go',NULL),('s2','alice','deleted go','2025-01-01')`)
	lr := searchResp(t, ch, "/api/ssoft?q=go")
	wantTrue(t, len(lr.Data) == 1 && lr.Data[0]["id"] == "s1", "soft-delete search = %+v", lr.Data)
}

func TestSearch_TenantScopeHolds(t *testing.T) {
	installOwnerExtractor(t)
	cfg := scopedEntity("sten", "user_id", true, false, strField("title"), strField("tenant_id"))
	cfg.SearchFields = []string{"title"}
	ch, db := newTestHandler(t, cfg, `CREATE TABLE sten (id TEXT PRIMARY KEY, user_id TEXT, title TEXT, tenant_id TEXT)`)
	mustExec(t, db, `INSERT INTO sten VALUES ('t1','alice','go tenant a','ta'),('t2','bob','go tenant b','tb')`)
	rows := mustOK(ch.ListAll(tenant.SetTenantID(signedIn("alice"), "ta"), ListOptions{Search: "go"}))(t)
	wantTrue(t, len(rows) == 1 && rows[0]["tenant_id"] == "ta", "tenant search = %+v", rows)
}

func TestSearch_QRefusesUnstorableText(t *testing.T) {
	ch, _ := setupSearchHandler(t)
	for _, q := range []string{"a%FFb", "a%00b"} {
		wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/api/sarticles?q="+q, nil, asUser("alice")), http.StatusBadRequest)
	}
	mustFail(ch.ListAll(context.Background(), ListOptions{Search: "a\xffb"}))(t)
}

func TestSearchControlIsNotCoercedAsQColumn(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := newTestHandler(t, entity.EntityConfig{
		Name: "SearchCount", Table: "search_counts",
		Fields: []schema.Field{strField("title"), intField("q")}, SearchFields: []string{"title"},
	}.WithTimestamps(false),
		`CREATE TABLE search_counts (id TEXT PRIMARY KEY, title TEXT, q INTEGER)`,
		`INSERT INTO search_counts VALUES ('a', 'quality', 7), ('b', 'quantity', 8)`)
	wantTrue(t, strings.Contains(searchBody(t, ch, "/api/search_counts?q=quality&q%5Beq%5D=7"), `"id":"a"`), "missing row a")
}

func checkSearchColumnQ(t *testing.T, serve func(string, []schema.Field, string) *httptest.ResponseRecorder, table string, field schema.Field) {
	t.Helper()
	rec := serve(table, []schema.Field{field}, "?q=x")
	wantStatus(t, rec, http.StatusOK)
	body := rec.Body.String()
	wantTrue(t, strings.Contains(body, `"id":"1"`) && !strings.Contains(body, `"id":"2"`), "%s ?q=x = %s", table, body)
	for _, path := range []string{"?q=x&q=y", "/1?q=x&q=y"} {
		wantRecErr(t, serve(table, []schema.Field{field}, path), http.StatusBadRequest, "query_key_repeated")
	}
}

func TestSearchWithoutFieldsRefused(t *testing.T) {
	db := openTestDB(t, `CREATE TABLE plain_items (id TEXT PRIMARY KEY, title TEXT);
		CREATE TABLE hostq_items (id TEXT PRIMARY KEY, title TEXT);
		CREATE TABLE q_items (id TEXT PRIMARY KEY, q TEXT); INSERT INTO q_items VALUES ('1','x'),('2','y');
		CREATE TABLE hidq_items (id TEXT PRIMARY KEY, q TEXT);
		CREATE TABLE wireq_items (id TEXT PRIMARY KEY, tag TEXT); INSERT INTO wireq_items VALUES ('1','x'),('2','y')`)
	serve := func(table string, fields []schema.Field, query string) *httptest.ResponseRecorder {
		def := entity.Define(table, entity.EntityConfig{Name: table, Table: table, Fields: fields}.WithTimestamps(false))
		def.SetDB(db)
		r := router.New()
		RegisterCrudRoutes(r, NewCrudHandler(def, db), "/"+table)
		return doRouter(t, r, http.MethodGet, "/"+table+query, nil, asUser("alice"))
	}
	plain := []schema.Field{strField("title")}
	for _, q := range []string{"?q=zzz", "?q=zzz&cursor=", "?q=zzz&limit=5"} {
		wantRecErr(t, serve("plain_items", plain, q), http.StatusBadRequest, "search_not_configured")
	}
	for _, q := range []string{"", "?q=", "?q=%20%20"} {
		wantStatus(t, serve("plain_items", plain, q), http.StatusOK)
	}
	checkSearchColumnQ(t, serve, "q_items", strField("q"))
	checkSearchColumnQ(t, serve, "wireq_items", schema.Field{Name: "tag", WireName: "q", Type: schema.String})
	hostQ := entity.Define("hostq_items", entity.EntityConfig{Name: "hostq_items", Table: "hostq_items", Fields: plain, AllowedFilterParams: []string{"q"}}.WithTimestamps(false))
	hostQ.SetDB(db)
	hr := router.New()
	RegisterCrudRoutes(hr, NewCrudHandler(hostQ, db), "/hostq_items")
	wantStatus(t, doRouter(t, hr, http.MethodGet, "/hostq_items?q=red&q=blue", nil, asUser("alice")), http.StatusOK)
	wantRecErr(t, serve("hidq_items", []schema.Field{{Name: "q", Type: schema.String, Hidden: true}}, "?q=x"), http.StatusBadRequest, "search_not_configured")
}

// --- Sort nulls & dialect probing ---

func TestSortPinsNullsOnlyOnSQLiteNullableColumns(t *testing.T) {
	ent := entity.Define("posts", entity.EntityConfig{Fields: []schema.Field{strField("title", true), intField("views")}})
	pinned := func(db *sql.DB) map[string]bool {
		out := map[string]bool{}
		for _, s := range (&CrudHandler{Entity: ent, DB: db}).sortTerms(context.Background(), []filter.ParsedSort{{Field: "views", Desc: true}, {Field: "title"}, {Field: "created_at"}}) {
			out[s.Field] = s.PinNulls
		}
		return out
	}
	got := pinned(sqltest.OpenMemory(t))
	for field, want := range map[string]bool{"views": true, "title": false, "created_at": false, "id": false} {
		pin, ok := got[field]
		wantTrue(t, ok && pin == want, "SQLite %s pinned=%v ok=%v want=%v", field, pin, ok, want)
	}
	pg := sqltest.OpenMemory(t)
	rememberDialect(pg, true)
	for field, pin := range pinned(pg) {
		wantTrue(t, !pin, "Postgres %s pinned", field)
	}
}

type probeCountingExecutor struct {
	db        *sql.DB
	n, probes int
}

func (c *probeCountingExecutor) count(q string) {
	c.n++
	if strings.Contains(q, "version()") {
		c.probes++
	}
}
func (c *probeCountingExecutor) QueryContext(ctx context.Context, q string, a ...any) (*sql.Rows, error) {
	c.count(q)
	return c.db.QueryContext(ctx, q, a...)
}
func (c *probeCountingExecutor) QueryRowContext(ctx context.Context, q string, a ...any) *sql.Row {
	c.count(q)
	return c.db.QueryRowContext(ctx, q, a...)
}
func (c *probeCountingExecutor) ExecContext(ctx context.Context, q string, a ...any) (sql.Result, error) {
	c.count(q)
	return c.db.ExecContext(ctx, q, a...)
}

func TestWrappedDBHandlerProbesDialectOnce(t *testing.T) {
	db := openTestDB(t, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, views INTEGER, price TEXT, seen_at TEXT, doc TEXT)`)
	ent := entity.Define("posts", entity.EntityConfig{Table: "posts", Unmanaged: true, Fields: []schema.Field{
		strField("title", true), intField("views"), {Name: "price", Type: schema.Decimal},
		{Name: "seen_at", Type: schema.Timestamp}, {Name: "doc", Type: schema.File},
	}}.WithTimestamps(false))
	exec := &probeCountingExecutor{db: db}
	ch := NewCrudHandler(ent, exec)
	ch.Storage = teststorage.New(t, t.TempDir())
	wantTrue(t, ch.dialectHandle() == nil, "wrapped handler has *sql.DB")
	ctx := context.Background()
	sorted := ListOptions{Sorts: []filter.ParsedSort{{Field: "views", Desc: true}, {Field: "price"}}}
	mustOK(ch.ListAll(ctx, sorted))(t)
	mustOK(ch.ListAll(ctx, ListOptions{Filters: []filter.ParsedFilter{{Field: "seen_at", Op: filter.OpGt, Value: "2026-01-01T00:00:00Z"}}}))(t)
	mustOK(ch.GroupCountAll(ctx, "views", ListOptions{}, 0))(t)
	mustOK(ch.SumAll(ctx, "price", ListOptions{}))(t)
	mustOK(NewTypedQuery[map[string]any](ch).Order(entity.NewIntColumn("views").Desc()).Find(ctx))(t)
	row := mustOK(ch.CreateOne(ctx, map[string]any{"id": "a", "title": "t", "price": "1.50"}))(t)
	id, _ := row["id"].(string)
	mustFail(ch.CreateOne(ctx, map[string]any{"id": "b", "title": "t", "price": "123456789012345.1234"}))(t)
	mustOK(ch.UpdateOne(ctx, id, map[string]any{"title": "u"}))(t)
	mustOK(NewTypedQuery[map[string]any](ch).UpdateAll(ctx, map[string]any{"doc": nil}))(t)
	mustNoErr(t, ch.DeleteOne(ctx, id))
	wantEq(t, exec.probes, 1, "dialect probes")
	before := exec.n
	mustOK(ch.ListAll(ctx, sorted))(t)
	sortedN := exec.n - before
	mustOK(ch.ListAll(ctx, ListOptions{}))(t)
	wantEq(t, sortedN, exec.n-before-sortedN, "sorted vs unsorted stmts")
}

func TestLiteralHandlerOnWrappedDBRefusesDialectCheck(t *testing.T) {
	exec := &probeCountingExecutor{db: sqltest.OpenMemory(t)}
	built := NewCrudHandler(entity.Define("posts", entity.EntityConfig{Fields: []schema.Field{strField("title")}}), exec)
	wantTrue(t, !built.forEntity(built.Entity).onPostgres(context.Background()) && !built.onPostgres(context.Background()) && exec.probes == 1, "probes=%d", exec.probes)
	defer func() {
		wantTrue(t, recover() != nil && exec.probes == 1, "literal handler panic / probes=%d", exec.probes)
	}()
	(&CrudHandler{DB: exec}).onPostgres(context.Background())
}

func dialectCallsInFile(t *testing.T, f string) []string {
	t.Helper()
	var out []string
	for i, line := range strings.Split(string(mustOK(os.ReadFile(f))(t)), "\n") {
		if !strings.HasPrefix(line, "func ") && (strings.Contains(line, "isPostgres(") || strings.Contains(line, "probeDialect(")) {
			out = append(out, fmt.Sprintf("%s:%d", f, i+1))
		}
	}
	return out
}

func TestHandlerLearnsDialectOnlyThroughOnPostgres(t *testing.T) {
	var calls []string
	for _, f := range mustOK(filepath.Glob("*.go"))(t) {
		if !strings.HasSuffix(f, "_test.go") {
			calls = append(calls, dialectCallsInFile(t, f)...)
		}
	}
	wantEq(t, len(calls), 3, fmt.Sprintf("calls %v", calls))
	for _, c := range calls {
		wantTrue(t, strings.HasPrefix(c, "key.go:"), "%s outside onPostgres", c)
	}
}

// --- Strict filter wiring & offset skipping ---

func allowedFilterHandler(t *testing.T, allowed []string) (*CrudHandler, *sql.DB) {
	t.Helper()
	ch, db := newTestHandler(t, entity.EntityConfig{
		Name: "notes", Table: "notes", Fields: []schema.Field{strField("owner", true), strField("body")},
		AllowedFilterParams: allowed,
	}.WithTimestamps(false), `CREATE TABLE notes (id TEXT PRIMARY KEY, owner TEXT NOT NULL, body TEXT)`)
	ch.Hooks = hook.NewHookRegistry()
	return ch, db
}

func TestList_AllowedFilterParamReachesHook(t *testing.T) {
	ch, _ := allowedFilterHandler(t, []string{"region"})
	saw := ""
	ch.Hooks.RegisterHook(hook.BeforeList, func(_ context.Context, data any) error {
		saw = data.(*hook.ListPayload).Request.URL.Query().Get("region")
		return nil
	})
	wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/notes?region=eu", nil, asUser("u1")), http.StatusOK)
	wantEq(t, saw, "eu", "BeforeList region")
}

func TestList_UndeclaredCustomParamStillRejected(t *testing.T) {
	ch, _ := allowedFilterHandler(t, nil)
	wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/notes?region=eu", nil, asUser("u1")), http.StatusBadRequest)
}

func TestParsePagination_PerPageAlias(t *testing.T) {
	_, pp := parsePaginationValues(queryValues(t, httptest.NewRequest(http.MethodGet, "/notes?per_page=7", nil)), 0)
	wantEq(t, pp, 7, "per_page")
	_, pp = parsePaginationValues(queryValues(t, httptest.NewRequest(http.MethodGet, "/notes?limit=5&per_page=7", nil)), 0)
	wantEq(t, pp, 5, "limit wins")
}

func TestList_PerPageDoesNotReject(t *testing.T) {
	ch, _ := allowedFilterHandler(t, nil)
	wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/notes?per_page=10", nil, asUser("u1")), http.StatusOK)
}

func TestExplicitOffset(t *testing.T) {
	for _, c := range []struct {
		query   string
		want    int
		present bool
	}{
		{"", 0, false}, {"?offset=0", 0, true}, {"?offset=25", 25, true}, {"?offset=-3", 0, false}, {"?offset=abc", 0, false},
	} {
		got, ok := explicitOffsetValues(queryValues(t, httptest.NewRequest(http.MethodGet, "/notes"+c.query, nil)))
		wantTrue(t, got == c.want && ok == c.present, "explicitOffset(%q)=(%d,%v)", c.query, got, ok)
	}
}

func assertOffsetSkippedToN3(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	wantStatus(t, rec, http.StatusOK)
	body := rec.Body.String()
	wantTrue(t, !strings.Contains(body, `"n1"`) && !strings.Contains(body, `"n2"`) && strings.Contains(body, `"n3"`), "body=%s", body)
}

func TestList_OffsetSkipsRows(t *testing.T) {
	ch, db := allowedFilterHandler(t, nil)
	mustExec(t, db, `INSERT INTO notes VALUES ('n1','u1','a'),('n2','u1','b'),('n3','u1','c')`)
	assertOffsetSkippedToN3(t, doHTTP(t, ch.List(), http.MethodGet, "/notes?sort=id&offset=2", nil, asUser("u1")))
}

type flushLog struct {
	header  http.Header
	body    strings.Builder
	writes  int
	failAt  int
	flushed []int
}

func (w *flushLog) Header() http.Header { return w.header }
func (w *flushLog) WriteHeader(int)     {}
func (w *flushLog) Flush()              { w.flushed = append(w.flushed, strings.Count(w.body.String(), `"seq":`)) }
func (w *flushLog) Write(p []byte) (int, error) {
	if w.writes++; w.writes == w.failAt {
		return 0, errors.New("client gone")
	}
	return w.body.Write(p)
}

func streamItems(t *testing.T, w http.ResponseWriter, n, pad int) {
	t.Helper()
	ch, db := covItems(t, func(c *entity.EntityConfig) { c.Pagination = &entity.PaginationConfig{MaxListLimit: 500} }, 0)
	rows := make([]map[string]any, n)
	for i := range rows {
		rows[i] = map[string]any{"id": strconv.Itoa(1000 + i), "seq": i % 10, "name": strings.Repeat("x", pad)}
	}
	seedRows(t, db, "items", rows)
	ch.List()(w, buildTestRequest(t, http.MethodGet, "/items?stream=true&sort=id&limit=500", nil, asUser("u1")))
}

func wantCutOff(t *testing.T, w *flushLog) {
	t.Helper()
	if w.writes != w.failAt || strings.Contains(w.body.String(), `"total"`) {
		t.Errorf("%d writes after one failed at %d: %.80s", w.writes, w.failAt, w.body.String())
	}
}

func TestStreamFlushSchedule(t *testing.T) {
	const kib16 = 16 << 10
	rowBytes := len(`,{"id":"1000","name":"","seq":1}` + "\n")
	for _, tc := range []struct {
		name    string
		rows    int
		pad     int
		failAt  int
		flushed []int
		whole   bool
	}{
		{"one row", 1, 0, 0, []int{1}, true},
		{"64 rows after the first", 65, 0, 0, []int{1, 65}, true},
		{"one short of the next 64", 128, 0, 0, []int{1, 65}, true},
		{"the next 64", 129, 0, 0, []int{1, 65, 129}, true},
		{"a row that reaches 16 KiB", 3, kib16 - rowBytes, 0, []int{1, 2, 3}, true},
		{"a row one byte under 16 KiB", 3, kib16 - rowBytes - 1, 0, []int{1, 3}, true},
		{"rows that reach 16 KiB together", 7, 6000, 0, []int{1, 4, 7}, true},
		{"rows just over the 32 KiB buffer", 4, 33_000, 0, []int{1, 2, 3, 4}, true},
		{"rows far over the 32 KiB buffer", 4, 100_000, 0, []int{1, 2, 3, 4}, true},
		{"a write inside a row fails", 4, 100_000, 3, []int{1}, false},
		{"first write fails", 130, 0, 1, nil, false},
		{"second write fails", 130, 0, 2, []int{1}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := &flushLog{header: http.Header{}, failAt: tc.failAt}
			streamItems(t, w, tc.rows, tc.pad)
			if !slices.Equal(w.flushed, tc.flushed) {
				t.Errorf("rows sent at each flush = %v, want %v", w.flushed, tc.flushed)
			}
			if !tc.whole {
				wantCutOff(t, w)
				return
			}
			if env := decodeListResponse(t, w.body.String()); env.Total != tc.rows || len(env.Data) != tc.rows {
				t.Errorf("total %d with %d rows, want %d", env.Total, len(env.Data), tc.rows)
			}
		})
	}
}

func TestServeStreamingList_OffsetSkipsRows(t *testing.T) {
	ch, db := allowedFilterHandler(t, nil)
	mustExec(t, db, `INSERT INTO notes VALUES ('n1','u1','a'),('n2','u1','b'),('n3','u1','c')`)
	req := buildTestRequest(t, http.MethodGet, "/notes?sort=id&stream=true&offset=2", nil, asUser("u1"))
	rec := httptest.NewRecorder()
	ch.ServeStreamingList(req.Context(), rec, req, []string{"id", "owner", "body"}, nil, nil, []filter.ParsedSort{{Field: "id"}}, 1, 20, nil)
	assertOffsetSkippedToN3(t, rec)
}

// --- Update / UpdateAll column naming & timestamp stamping ---

func TestUpdateAllNamesColumnsLikeUpdateOne(t *testing.T) {
	ch, db := newTestHandler(t, entity.EntityConfig{
		Name: "addrs", Table: "addrs", Fields: []schema.Field{strField("line_2")},
	}.WithTimestamps(true), `CREATE TABLE addrs (id TEXT PRIMARY KEY, line_2 TEXT, created_at TEXT, updated_at TEXT)`)
	ctx := context.Background()
	mustOK(ch.CreateOne(ctx, map[string]any{"line_2": "old"}))(t)
	mustExec(t, db, `UPDATE addrs SET updated_at = 'before'`)
	body := mustOK(MarshalEntity(&struct {
		Line2 string `json:"line2"`
	}{Line2: "new"}))(t)
	wantEq(t, mustOK(NewTypedQuery[covNote](ch).UpdateAll(ctx, body))(t), 1, "UpdateAll")
	wantEq(t, queryOne[string](t, db, `SELECT line_2 FROM addrs`), "new", "line_2")
	_, kept := body["line2"]
	wantTrue(t, kept && len(body) == 1, "caller map rewritten: %v", body)
	mustExec(t, db, `UPDATE addrs SET updated_at = 'before'`)
	_, err := NewTypedQuery[covNote](ch).UpdateAll(ctx, map[string]any{"no_such_field": "x"})
	wantTrue(t, errors.Is(err, errNoFieldsToUpdate), "no-op UpdateAll=%v", err)
	wantEq(t, queryOne[string](t, db, `SELECT updated_at FROM addrs`), "before", "refused stamp")
}

func TestUpdateAllKeepsSuppliedUpdatedAt(t *testing.T) {
	ch, db := newTestHandler(t, entity.EntityConfig{
		Name: "stamped", Table: "stamped", Fields: []schema.Field{strField("title")},
	}.WithTimestamps(true), `CREATE TABLE stamped (id TEXT PRIMARY KEY, title TEXT, created_at TEXT, updated_at TEXT)`)
	ctx := context.Background()
	mustOK(ch.CreateOne(ctx, map[string]any{"title": "a"}))(t)
	wantEq(t, mustOK(NewTypedQuery[covNote](ch).UpdateAll(ctx, map[string]any{"updated_at": "2001-02-03T04:05:06Z"}))(t), 1, "UpdateAll")
	wantEq(t, queryOne[string](t, db, `SELECT updated_at FROM stamped`), "2001-02-03T04:05:06.000000Z", "updated_at")
}

func stampedPostsHandler(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	ch, db := newTestHandler(t, entity.EntityConfig{
		Name: "posts", Table: "posts", Fields: []schema.Field{strField("id"), strField("title")},
	}, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT, created_at TEXT, updated_at TEXT)`)
	mustExec(t, db, `INSERT INTO posts VALUES ('p1','orig','2020-01-01T00:00:00Z','2020-01-01T00:00:00Z')`)
	return ch, db
}

func assertUpdatedAtRestamped(t *testing.T, db *sql.DB) {
	t.Helper()
	got := queryOne[string](t, db, "SELECT updated_at FROM posts WHERE id = $1", "p1")
	wantTrue(t, got != "" && got != "2020-01-01T00:00:00Z", "updated_at not restamped: %q", got)
}

func TestUpdateRestampsUpdatedAt(t *testing.T) {
	ch, db := stampedPostsHandler(t)
	req := httptest.NewRequest("PATCH", "/posts/p1", nil)
	mustNoErr(t, ch.inTx(req.Context(), func(ctx context.Context, ch *CrudHandler) error {
		_, err := ch.doUpdate(ctx, req, "p1", map[string]any{"title": "changed"})
		return err
	}))
	assertUpdatedAtRestamped(t, db)
}

func TestUpdateAllRestampsUpdatedAt(t *testing.T) {
	ch, db := stampedPostsHandler(t)
	n := mustOK(NewTypedQuery[struct {
		ID string `json:"id"`
	}](ch).Where(entity.NewStringColumn("title").Eq("orig")).UpdateAll(context.Background(), map[string]any{"title": "changed"}))(t)
	wantEq(t, n, 1, "UpdateAll")
	assertUpdatedAtRestamped(t, db)
}
