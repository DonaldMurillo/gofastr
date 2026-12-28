package crud

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/owner"
)

func grantRequest(r *http.Request, uid, perm string) *http.Request {
	r = withTestUser(r, uid)
	policy := access.NewRolePolicy()
	policy.Grant("editor", access.Permission(perm))
	return r.WithContext(access.WithRoles(access.WithPolicy(r.Context(), policy), []string{"editor"}))
}

func rp(field, op, val string) entity.RowPredicate {
	return entity.RowPredicate{Field: field, Op: op, Value: val}
}

func rpIn(field, op string, vals ...string) entity.RowPredicate {
	return entity.RowPredicate{Field: field, Op: op, Values: vals}
}

func rsMemHandler(name string, fields []schema.Field, preds ...entity.RowPredicate) *CrudHandler {
	cfg := entity.EntityConfig{
		Name: name, Table: name, Fields: fields,
		Exposure: &entity.ExposureConfig{Public: true, ReadScope: &entity.ReadScopeConfig{Filter: preds}},
	}.WithTimestamps(false)
	return &CrudHandler{Entity: entity.Define(name, cfg), JSONCase: CaseCamel}
}

// --- Property & Fuzz Parity Tests ---

type propRow struct {
	id                                                      string
	status, rankScore, weight, isPrivate, priceTotal, dueAt any
}

var (
	propSnakeCols = [7]string{"id", "status", "rank_score", "weight", "is_private", "price_total", "due_at"}
	propCamelCols = [7]string{"id", "status", "rankScore", "weight", "isPrivate", "priceTotal", "dueAt"}
	placeholderRe = regexp.MustCompile(`\$(\d+)`)
	propFields    = []schema.Field{
		strField("status"), intField("rank_score"),
		{Name: "weight", Type: schema.Float}, boolField("is_private"),
		{Name: "price_total", Type: schema.Decimal}, {Name: "due_at", Type: schema.Timestamp},
	}
	propPools = map[string][]string{
		"status":      {"published", "draft", "archived", "", "other"},
		"rank_score":  {"0", "5", "1000000", "-1000000", "9007199254740991", "+5", "05"},
		"weight":      {"0.5", "1.5", "-2.25", "42.0", "9.9"},
		"is_private":  {"true", "false", "1", "0", "t", "f"},
		"due_at":      {"2026-10-28T09:00:00Z", "2026-11-15T14:30:00Z", "2026-10-28T11:00:00+02:00"},
		"price_total": {"0", "1.5", "1.50", "10.25", "2.00", "7.75"},
	}
)

func (r propRow) toMap(jCase JSONCase) map[string]any {
	cols := propSnakeCols
	if jCase == CaseCamel {
		cols = propCamelCols
	}
	vals := [7]any{r.id, r.status, r.rankScore, r.weight, r.isPrivate, r.priceTotal, r.dueAt}
	m := make(map[string]any, 7)
	for i, k := range cols {
		m[k] = vals[i]
	}
	return m
}

func propReadScopeRows() []propRow {
	t1 := schema.FormatTimestamp(time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC))
	t2 := schema.FormatTimestamp(time.Date(2026, 11, 15, 14, 30, 0, 0, time.UTC))
	return []propRow{
		{"r1", "published", int64(0), 0.5, false, 0.0, t1}, {"r2", "draft", int64(1000000), 1.5, true, 1.5, t2},
		{"r3", "archived", int64(-1000000), -2.25, false, 10.25, t1}, {"r4", "", int64(9007199254740991), 42.0, true, 2.0, t2},
		{"r5", nil, int64(1000000), 1.5, true, 1.5, t1}, {"r6", "published", nil, 1.5, false, 1.5, t1},
		{"r7", "published", int64(5), nil, true, 1.5, t1}, {"r8", "published", int64(5), 1.5, nil, 1.5, t1},
		{"r9", "published", int64(5), 1.5, true, nil, t1}, {"r10", "published", int64(5), 1.5, true, 1.5, nil},
		{"r11", nil, nil, nil, nil, nil, nil},
	}
}

func setupPropReadScopeDB(t *testing.T) (*sql.DB, []propRow) {
	t.Helper()
	db := openTestDB(t, `CREATE TABLE items (id TEXT PRIMARY KEY, status TEXT, rank_score INTEGER, weight REAL, is_private INTEGER, price_total REAL, due_at TEXT)`)
	rows := propReadScopeRows()
	for _, r := range rows {
		mustExec(t, db, `INSERT INTO items VALUES (?, ?, ?, ?, ?, ?, ?)`, r.id, r.status, r.rankScore, r.weight, r.isPrivate, r.priceTotal, r.dueAt)
	}
	return db, rows
}

func genPredicates(rng *rand.Rand) []entity.RowPredicate {
	fields := []string{"status", "rank_score", "weight", "is_private", "price_total", "due_at"}
	ops := []string{"", "eq", "neq", "in", "not_in"}
	n, inUsed := 1+rng.IntN(3), map[string]bool{}
	preds := make([]entity.RowPredicate, 0, n)
	for len(preds) < n {
		f, op := fields[rng.IntN(len(fields))], ops[rng.IntN(len(ops))]
		if op == "in" && inUsed[f] {
			continue
		}
		if op == "in" {
			inUsed[f] = true
		}
		pool := propPools[f]
		if op == "in" || op == "not_in" {
			vals := make([]string, 1+rng.IntN(3))
			for i := range vals {
				vals[i] = pool[rng.IntN(len(pool))]
			}
			preds = append(preds, rpIn(f, op, vals...))
		} else {
			preds = append(preds, rp(f, op, pool[rng.IntN(len(pool))]))
		}
	}
	return preds
}

func newReadScopePropHandler(db *sql.DB, preds ...entity.RowPredicate) *CrudHandler {
	ent := entity.Define("items", entity.EntityConfig{
		Fields: propFields, Exposure: &entity.ExposureConfig{Public: true, ReadScope: &entity.ReadScopeConfig{Filter: preds}},
	}.WithTimestamps(false))
	ent.SetDB(db)
	return NewCrudHandler(ent, db)
}

func queryReadScopeIDs(t *testing.T, db *sql.DB, ch *CrudHandler, qualifier string, startIdx int) []string {
	t.Helper()
	clause, args := renderReadScope(readScopeFilters(context.Background(), ch.Entity, ch.Registry), qualifier, startIdx)
	matches := placeholderRe.FindAllStringSubmatch(clause, -1)
	if len(matches) != len(args) {
		t.Fatalf("renderReadScope(%q, start=%d) emitted %d placeholders, want %d", clause, startIdx, len(matches), len(args))
	}
	for k, m := range matches {
		if n, _ := strconv.Atoi(m[1]); n != startIdx+k {
			t.Fatalf("placeholder[%d]=$%d, want $%d", k, n, startIdx+k)
		}
	}
	qb := query.Select("id").From("items")
	if clause != "" {
		qb.Where(clause, args...)
	}
	sqlText, queryArgs := qb.Build()
	if startIdx > 1 {
		queryArgs = slices.Repeat([]any{1, 1}, startIdx-1)
		sqlText = "SELECT id FROM items WHERE " + strings.TrimSuffix(strings.Repeat("? = ? AND ", startIdx-1), " AND ")
		if clause != "" {
			sqlText += " AND " + placeholderRe.ReplaceAllString(clause, "?")
			queryArgs = append(queryArgs, args...)
		}
	}
	rows, err := db.Query(sqlText, queryArgs...)
	mustNoErr(t, err)
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var id string
		mustNoErr(t, rows.Scan(&id))
		seen[id] = true
	}
	mustNoErr(t, rows.Err())
	return slices.Sorted(maps.Keys(seen))
}

func roundTripJSON(t *testing.T, m map[string]any, decCfg func(*json.Decoder)) map[string]any {
	t.Helper()
	b, err := json.Marshal(m)
	mustNoErr(t, err)
	dec := json.NewDecoder(bytes.NewReader(b))
	if decCfg != nil {
		decCfg(dec)
	}
	var out map[string]any
	mustNoErr(t, dec.Decode(&out))
	return out
}

func checkReadScopeParity(t *testing.T, db *sql.DB, rows []propRow, preds []entity.RowPredicate, jCase JSONCase, qualifier string, startIdx int) {
	t.Helper()
	ch := newReadScopePropHandler(db, preds...).WithJSONCase(jCase)
	sqlIDs := queryReadScopeIDs(t, db, ch, qualifier, startIdx)
	var got [3][]string
	for _, r := range rows {
		m := r.toMap(jCase)
		variants := [3]map[string]any{m, roundTripJSON(t, m, nil), roundTripJSON(t, m, func(d *json.Decoder) { d.UseNumber() })}
		for i, v := range variants {
			if ch.readScopeAllowsRecord(v) {
				got[i] = append(got[i], r.id)
			}
		}
	}
	for i := range got {
		slices.Sort(got[i])
		if !slices.Equal(sqlIDs, got[i]) {
			t.Fatalf("parity[%d] mismatch preds=%+v case=%v qual=%q start=%d: sql=%v got=%v", i, preds, jCase, qualifier, startIdx, sqlIDs, got[i])
		}
	}
	if slices.Contains(sqlIDs, "r11") {
		t.Fatalf("all-NULL row r11 passed non-empty ReadScope %+v", preds)
	}
}

func assertRejectsFloats(t *testing.T, db *sql.DB, field, val string, bad []float64) {
	t.Helper()
	for _, p := range []entity.RowPredicate{rp(field, "eq", val), rp(field, "neq", val), rpIn(field, "in", val), rpIn(field, "not_in", val)} {
		ch := newReadScopePropHandler(db, p)
		for _, v := range bad {
			if ch.readScopeAllowsRecord(map[string]any{field: v}) {
				t.Fatalf("float64(%v) on %s failed open under %+v", v, field, p)
			}
		}
	}
}

func checkReadScopeBadFloats(t *testing.T, db *sql.DB) {
	t.Helper()
	assertRejectsFloats(t, db, "rank_score", "9007199254740992", []float64{float64(1 << 53), -float64(1 << 53), 1.5, math.NaN(), math.Inf(1)})
	nonFinite := []float64{math.NaN(), math.Inf(1), math.Inf(-1)}
	for _, col := range [][2]string{{"weight", "1.5"}, {"is_private", "true"}, {"price_total", "1.50"}, {"status", "published"}} {
		assertRejectsFloats(t, db, col[0], col[1], nonFinite)
	}
}

func checkReadScopeBadPreds(t *testing.T, db *sql.DB) {
	t.Helper()
	rows := propReadScopeRows()
	baseCfg := entity.EntityConfig{Fields: propFields}.WithTimestamps(false)
	for _, p := range []entity.RowPredicate{
		rp("status", "like", "published"), rp("status", "gt", "a"), rpIn("status", "in"), rpIn("status", "not_in"),
		rp("rank_score", "neq", "5.0"), rp("rank_score", "neq", " 5"), rpIn("rank_score", "not_in", "5.0"), rpIn("rank_score", "in", "5", "5.0"),
		rp("is_private", "neq", "yes"), rp("is_private", "neq", "1.0"), rp("price_total", "neq", " 1.5"), rp("price_total", "neq", "3/2"),
	} {
		ent := entity.Define("items", baseCfg)
		ent.Config.Exposure = &entity.ExposureConfig{Public: true, ReadScope: &entity.ReadScopeConfig{Filter: []entity.RowPredicate{p}}}
		ent.SetDB(db)
		ch := NewCrudHandler(ent, db)
		if ids := queryReadScopeIDs(t, db, ch, "", 1); len(ids) != 0 {
			t.Fatalf("bad predicate %+v matched SQL rows %v", p, ids)
		}
		for _, r := range rows {
			if ch.readScopeAllowsRecord(r.toMap(CaseSnake)) {
				t.Fatalf("bad predicate %+v admitted row %s", p, r.id)
			}
		}
	}
}

func assertAllowsValues(t *testing.T, ch *CrudHandler, field string, vals []any, want bool) {
	t.Helper()
	for _, v := range vals {
		if got := ch.readScopeAllowsRecord(map[string]any{field: v}); got != want {
			t.Fatalf("field=%s val=%T(%v) got=%v want=%v", field, v, v, got, want)
		}
	}
}

func checkReadScopeSpecialValues(t *testing.T, db *sql.DB) {
	t.Helper()
	var nilInt *int
	negZero := math.Copysign(0, -1)
	for _, tc := range []struct {
		pred entity.RowPredicate
		rec  map[string]any
		want bool
	}{
		{rp("rank_score", "eq", "9007199254740993"), map[string]any{"rank_score": json.Number("9007199254740993")}, true},
		{rp("rank_score", "eq", "9007199254740991"), map[string]any{"rank_score": float64((1 << 53) - 1)}, true},
		{rp("weight", "eq", "0"), map[string]any{"weight": negZero}, true}, {rp("weight", "neq", "0"), map[string]any{"weight": negZero}, false},
		{rp("price_total", "eq", "5.00"), map[string]any{"price_total": int(5)}, true},
		{rp("weight", "eq", "1000000"), map[string]any{"weight": int64(1000000)}, true}, {rp("weight", "neq", "1000000"), map[string]any{"weight": int64(1000000)}, false},
		{rp("weight", "eq", "-0.0"), map[string]any{"weight": float64(0)}, true}, {rp("weight", "neq", "-0.0"), map[string]any{"weight": float64(0)}, false},
		{rp("price_total", "neq", "1.00"), map[string]any{"price_total": json.Number("1e1001")}, false},
	} {
		if got := newReadScopePropHandler(db, tc.pred).readScopeAllowsRecord(tc.rec); got != tc.want {
			t.Fatalf("pred=%+v rec=%v: got %v, want %v", tc.pred, tc.rec, got, tc.want)
		}
	}
	assertAllowsValues(t, newReadScopePropHandler(db, rp("status", "neq", "archived")), "status", []any{float32(math.NaN()), nilInt, struct{}{}}, false)
	assertAllowsValues(t, newReadScopePropHandler(db, rp("is_private", "eq", "true")), "is_private", []any{int64(1), int(1), float64(1), json.Number("1")}, true)
	assertAllowsValues(t, newReadScopePropHandler(db, rp("rank_score", "neq", "9007199254740992")), "rank_score", []any{json.Number("9007199254740992.0"), json.Number("1e16"), json.Number("5.0"), json.Number("9223372036854775808")}, false)
	camel := newReadScopePropHandler(db, rp("is_private", "eq", "false")).WithJSONCase(CaseCamel)
	if camel.readScopeAllowsRecord(map[string]any{"is_private": false, "isPrivate": true}) || camel.readScopeAllowsRecord(map[string]any{"is_private": true, "isPrivate": false}) {
		t.Fatal("conflicting raw and wire keys must fail closed")
	}
}

func checkReadScopeRelationAndTypes(t *testing.T, db *sql.DB) {
	t.Helper()
	parent := entity.Define("parents", entity.EntityConfig{Fields: []schema.Field{{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement}}}.WithTimestamps(false))
	tag := entity.Define("tags", entity.EntityConfig{Fields: []schema.Field{strField("id")}}.WithTimestamps(false))
	newChild := func(p entity.RowPredicate) (*CrudHandler, stubRegistry) {
		ch := rsMemHandler("children", []schema.Field{strField("id"), {Name: "parent_id", Type: schema.Relation, To: "parents"}, {Name: "tag_id", Type: schema.Relation, To: "tags"}}, p)
		reg := stubRegistry{byName: map[string]*entity.Entity{"parents": parent, "tags": tag, "children": ch.Entity}}
		ch.Registry, ch.DB = reg, db
		return ch, reg
	}
	ch, reg := newChild(rp("parent_id", "neq", "01"))
	if ch.readScopeAllowsRecord(map[string]any{"parent_id": int64(1)}) || !ch.readScopeAllowsRecord(map[string]any{"parent_id": int64(2)}) {
		t.Fatal("integer Relation FK neq 01 mismatch")
	}
	if _, args := renderReadScope(readScopeFilters(context.Background(), ch.Entity, reg), "", 1); len(args) != 1 || args[0] != int64(1) {
		t.Fatalf("integer Relation FK args = %#v, want [int64(1)]", args)
	}
	for _, bp := range []entity.RowPredicate{rp("parent_id", "neq", "not-an-int"), rpIn("parent_id", "not_in", "1", "not-an-int")} {
		bch, breg := newChild(bp)
		if clause, args := renderReadScope(readScopeFilters(context.Background(), bch.Entity, breg), "", 1); !strings.Contains(clause, "1 = 0") || len(args) != 0 || bch.readScopeAllowsRecord(map[string]any{"parent_id": int64(1)}) {
			t.Fatalf("malformed int Relation %+v failed open: (%q, %v)", bp, clause, args)
		}
	}
	strCh, strReg := newChild(rp("tag_id", "eq", "alpha"))
	if clause, args := renderReadScope(readScopeFilters(context.Background(), strCh.Entity, strReg), "", 1); strings.Contains(clause, "1 = 0") || len(args) != 1 || args[0] != "alpha" || !strCh.readScopeAllowsRecord(map[string]any{"tag_id": "alpha"}) {
		t.Fatalf("string Relation failed: (%q, %#v)", clause, args)
	}
	if rsMemHandler("json_items", []schema.Field{{Name: "payload", Type: schema.JSON}}, rp("payload", "neq", "1.0")).readScopeAllowsRecord(map[string]any{"payload": float64(1)}) {
		t.Fatal("schema.JSON ReadScope on _events must fail closed")
	}
	midnight := time.Date(2026, 12, 19, 0, 0, 0, 0, time.FixedZone("JST", 9*3600))
	if !rsMemHandler("date_items", []schema.Field{{Name: "day", Type: schema.Date}}, rp("day", "eq", "2026-12-19")).readScopeAllowsRecord(map[string]any{"day": midnight}) {
		t.Fatal("schema.Date time.Time must preserve local calendar date")
	}
}

func checkReadScopeUnsafeAndTwoIn(t *testing.T, db *sql.DB) {
	t.Helper()
	entNil := entity.Define("items", entity.EntityConfig{Fields: propFields}.WithTimestamps(false))
	entNil.Config.Exposure = nil
	if got := readScopeFilters(context.Background(), entNil, nil); got != nil {
		t.Fatalf("nil Exposure yielded %v", got)
	}
	ch := newReadScopePropHandler(db, rp("status", "eq", "published"))
	for _, badRec := range []any{nil, "not-a-map", 42, map[string]any{"other": "published"}} {
		if ch.readScopeAllowsRecord(badRec) {
			t.Fatalf("readScopeAllowsRecord(%#v) = true", badRec)
		}
	}
	for _, unsafe := range []string{"status; DROP TABLE items", "1bad", "a b"} {
		preds := readScopeFilters(context.Background(), ch.Entity, nil)
		qClause, _ := renderReadScope(preds, unsafe, 1)
		preds[0].Field = unsafe
		fClause, _ := renderReadScope(preds, "", 1)
		if qClause != "(1 = 0)" || fClause != "(1 = 0)" {
			t.Fatalf("unsafe %q rendered qual=%q col=%q", unsafe, qClause, fClause)
		}
	}
	entTwo := entity.Define("items", entity.EntityConfig{Fields: propFields}.WithTimestamps(false))
	entTwo.Config.Exposure = &entity.ExposureConfig{Public: true, ReadScope: &entity.ReadScopeConfig{Filter: []entity.RowPredicate{
		rpIn("status", "in", "published", "draft"), rpIn("status", "in", "draft", "archived"),
	}}}
	entTwo.SetDB(db)
	twoIn := NewCrudHandler(entTwo, db)
	if clause, _ := renderReadScope(readScopeFilters(context.Background(), twoIn.Entity, nil), "", 1); strings.Count(clause, " IN (") != 2 {
		t.Fatalf("two IN predicates rendered %q", clause)
	}
	if ids := queryReadScopeIDs(t, db, twoIn, "", 1); !slices.Equal(ids, []string{"r2"}) {
		t.Fatalf("two IN intersection = %v, want [r2]", ids)
	}
}

func TestPropertyReadScopeSQLMatchesEvents(t *testing.T) {
	db, rows := setupPropReadScopeDB(t)
	checkReadScopeBadFloats(t, db)
	checkReadScopeBadPreds(t, db)
	checkReadScopeSpecialValues(t, db)
	checkReadScopeRelationAndTypes(t, db)
	checkReadScopeUnsafeAndTwoIn(t, db)
	rng := rand.New(rand.NewPCG(20261219, 1))
	cases := [2]JSONCase{CaseCamel, CaseSnake}
	for i := range 300 {
		qual, startIdx := "", 1
		if i%3 == 0 {
			qual, startIdx = "items", 3
		}
		checkReadScopeParity(t, db, rows, genPredicates(rng), cases[i%2], qual, startIdx)
	}
}

func FuzzReadScopeSQLMatchesEvents(f *testing.F) {
	f.Add(uint64(1), uint64(2), true, false)
	f.Add(uint64(42), uint64(99), false, true)
	f.Add(uint64(20261219), uint64(7), true, true)
	f.Fuzz(func(t *testing.T, s1, s2 uint64, camel, qualified bool) {
		db, rows := setupPropReadScopeDB(t)
		qual, startIdx, jCase := "", 1, CaseSnake
		if qualified {
			qual, startIdx = "items", 2
		}
		if camel {
			jCase = CaseCamel
		}
		checkReadScopeParity(t, db, rows, genPredicates(rand.New(rand.NewPCG(s1, s2))), jCase, qual, startIdx)
	})
}

func setupIntRelEntryFixture(t *testing.T, pred entity.RowPredicate) (map[string]*CrudHandler, stubRegistry, *sql.DB, entity.Relation) {
	t.Helper()
	inc := schema.Field{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement}
	rel := entity.Relation{Name: "children", Type: entity.RelHasMany, Entity: "children", ForeignKey: []string{"parent_id"}}
	hs, reg, db := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "parents", Table: "parents", Fields: []schema.Field{inc, strField("name")}, Relations: []entity.Relation{rel}, Exposure: &entity.ExposureConfig{Public: true}}.WithTimestamps(false),
		entity.EntityConfig{Name: "children", Table: "children", Fields: []schema.Field{strField("id"), {Name: "parent_id", Type: schema.Relation, To: "parents"}, strField("title")}, Exposure: &entity.ExposureConfig{Public: true, ReadScope: &entity.ReadScopeConfig{Filter: []entity.RowPredicate{pred}}}}.WithTimestamps(false),
		entity.EntityConfig{Name: "notes", Table: "notes", Fields: []schema.Field{strField("id"), {Name: "child_id", Type: schema.Relation, To: "children"}, strField("body")}, Exposure: &entity.ExposureConfig{Public: true}}.WithTimestamps(false),
	},
		`CREATE TABLE parents (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT)`,
		`CREATE TABLE children (id TEXT PRIMARY KEY, parent_id INTEGER, title TEXT)`,
		`CREATE TABLE notes (id TEXT PRIMARY KEY, child_id TEXT, body TEXT)`,
		`INSERT INTO parents (id, name) VALUES (1, 'p1'), (2, 'p2')`,
		`INSERT INTO children (id, parent_id, title) VALUES ('c1', 1, 'secret'), ('c2', 2, 'visible')`)
	for _, h := range hs {
		h.JSONCase = CaseCamel
	}
	return hs, reg, db, rel
}

func decodeListData(t *testing.T, h http.HandlerFunc, target string) []map[string]any {
	t.Helper()
	rec := doHTTP(t, h, http.MethodGet, target, nil)
	wantStatus(t, rec, http.StatusOK)
	return decodeListResponse(t, rec.Body.String()).Data
}

func assertIntRelEntry(t *testing.T, hs map[string]*CrudHandler, reg stubRegistry, db *sql.DB, rel entity.Relation, wantKids, wantP2 int) {
	t.Helper()
	total := 0
	for _, r := range decodeListData(t, hs["parents"].List(), "/parents?include=children") {
		if kids, ok := r["children"].([]any); ok {
			total += len(kids)
		}
	}
	if total != wantKids {
		t.Fatalf("?include=children = %d, want %d", total, wantKids)
	}
	loaded, err := EagerLoad(context.Background(), db, hs["parents"].Entity, []entity.Relation{rel}, []string{"1", "2"}, reg)
	mustNoErr(t, err)
	k1, _ := loaded["1"]["children"].([]map[string]any)
	k2, _ := loaded["2"]["children"].([]map[string]any)
	if len(k1) != 0 || len(k2) != wantP2 {
		t.Fatalf("EagerLoad counts = (%d, %d), want (0, %d)", len(k1), len(k2), wantP2)
	}
	if got := decodeListData(t, hs["parents"].List(), "/parents?children.title=secret"); len(got) != 0 {
		t.Fatalf("nested filter secret revealed %d rows", len(got))
	}
	wantStatus(t, doHTTP(t, hs["notes"].Create(), http.MethodPost, "/notes", `{"id":"n-c1","childId":"c1","body":"hi"}`), http.StatusNotFound)
}

func TestReadScopeIntRelationConsistentAcrossAllEntryPoints(t *testing.T) {
	t.Run("malformed predicate fails closed everywhere", func(t *testing.T) {
		hs, reg, db, rel := setupIntRelEntryFixture(t, rp("parent_id", "neq", "not-an-int"))
		if got := decodeListData(t, hs["children"].List(), "/children"); len(got) != 0 || hs["children"].readScopeAllowsRecord(map[string]any{"parent_id": int64(1)}) {
			t.Fatalf("malformed int Relation failed open: %v", got)
		}
		assertIntRelEntry(t, hs, reg, db, rel, 0, 0)
	})
	t.Run("valid neq 01 hides parent 1 and admits parent 2 everywhere", func(t *testing.T) {
		hs, reg, db, rel := setupIntRelEntryFixture(t, rp("parent_id", "neq", "01"))
		if got := decodeListData(t, hs["children"].List(), "/children"); len(got) != 1 || got[0]["id"] != "c2" {
			t.Fatalf("GET /children = %v, want only c2", got)
		}
		if hs["children"].readScopeAllowsRecord(map[string]any{"parent_id": int64(1)}) || !hs["children"].readScopeAllowsRecord(map[string]any{"parent_id": int64(2)}) {
			t.Fatal("_events disagreed with neq 01")
		}
		assertIntRelEntry(t, hs, reg, db, rel, 1, 1)
		if got := decodeListData(t, hs["parents"].List(), "/parents?children.title=visible"); len(got) != 1 {
			t.Fatalf("nested filter visible = %d, want 1", len(got))
		}
		wantStatus(t, doHTTP(t, hs["notes"].Create(), http.MethodPost, "/notes", `{"id":"n-c2","childId":"c2","body":"hi"}`), http.StatusCreated)
	})
}

// --- ReadScope Security Surface Tests ---

func setupReadScopeWorld(t *testing.T, rs *entity.ReadScopeConfig) (postCh, authorCh, userCh *CrudHandler, reg stubRegistry) {
	t.Helper()
	hs, reg, db := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "users", Table: "users", Fields: []schema.Field{strField("label")}, Relations: []entity.Relation{entity.HasMany("authors", "authors", "user_id")}, Exposure: &entity.ExposureConfig{Public: true}}.WithTimestamps(false),
		entity.EntityConfig{Name: "authors", Table: "authors", Fields: []schema.Field{strField("name")}, Relations: []entity.Relation{entity.HasMany("posts", "posts", "author_id")}, Exposure: &entity.ExposureConfig{Public: true}}.WithTimestamps(false),
		entity.EntityConfig{Name: "posts", Table: "posts", Fields: []schema.Field{strField("author_id", true), strField("status", true), strField("title")}, Exposure: &entity.ExposureConfig{Public: true, ReadScope: rs}}.WithTimestamps(false),
	},
		`CREATE TABLE users (id TEXT PRIMARY KEY, label TEXT)`,
		`CREATE TABLE authors (id TEXT PRIMARY KEY, user_id TEXT, name TEXT)`,
		`CREATE TABLE posts (id TEXT PRIMARY KEY, author_id TEXT NOT NULL, status TEXT NOT NULL, title TEXT)`)
	seedRows(t, db, "users", []map[string]any{{"id": "u1", "label": "root user"}})
	seedRows(t, db, "authors", []map[string]any{{"id": "a1", "user_id": "u1", "name": "ann"}, {"id": "a2", "user_id": "u1", "name": "bob"}})
	seedRows(t, db, "posts", []map[string]any{
		{"id": "p1", "author_id": "a1", "status": "published", "title": "pub one"}, {"id": "p2", "author_id": "a1", "status": "draft", "title": "draft secret"},
		{"id": "p3", "author_id": "a2", "status": "published", "title": "pub two"}, {"id": "p4", "author_id": "a2", "status": "draft", "title": "draft hidden"},
	})
	return hs["posts"], hs["authors"], hs["users"], reg
}

func publishedScope(unrestricted string) *entity.ReadScopeConfig {
	return &entity.ReadScopeConfig{Filter: []entity.RowPredicate{rp("status", "eq", "published")}, Unrestricted: unrestricted}
}

func rsListIDs(t *testing.T, ch *CrudHandler, path string, opts ...reqOpt) ([]string, int) {
	t.Helper()
	rec := doHTTP(t, ch.List(), http.MethodGet, path, nil, opts...)
	wantStatus(t, rec, http.StatusOK)
	env := decodeListResponse(t, rec.Body.String())
	ids := make([]string, 0, len(env.Data))
	for _, row := range env.Data {
		ids = append(ids, fmt.Sprintf("%v", row["id"]))
	}
	return ids, env.Total
}

func assertReadScopeRoute(t *testing.T, ch *CrudHandler, path, surface string, extraWant ...string) {
	t.Helper()
	rec := doHTTP(t, ch.List(), http.MethodGet, path, nil)
	wantStatus(t, rec, http.StatusOK)
	body := rec.Body.String()
	if strings.Contains(body, "draft secret") || strings.Contains(body, "draft hidden") {
		t.Errorf("SECURITY: [read-scope] %s served hidden drafts: %s", surface, body)
	}
	w2ContainsAll(t, body, append([]string{"pub one"}, extraWant...)...)
}

func setupReadScopeNotes(t *testing.T, pred entity.RowPredicate) (*CrudHandler, *sql.DB) {
	t.Helper()
	cfg := makeEntityConfig("notes", "notes", "", []schema.Field{strField("status"), strField("body")}, func(c *entity.EntityConfig) {
		c.Exposure = &entity.ExposureConfig{Public: true, ReadScope: &entity.ReadScopeConfig{Filter: []entity.RowPredicate{pred}}}
	})
	return newTestHandler(t, cfg, `CREATE TABLE notes (id TEXT PRIMARY KEY, status TEXT, body TEXT)`)
}

func captureReadScopeEvents(t *testing.T, baseCtx context.Context, emit func(*CrudHandler)) string {
	t.Helper()
	ch, _ := setupReadScopeNotes(t, rp("status", "", "published"))
	ch.Events = event.NewEventBus()
	ctx, cancel := context.WithCancel(baseCtx)
	rec, done := httptest.NewRecorder(), make(chan struct{})
	go func() {
		ch.EventStream()(rec, httptest.NewRequest("GET", "/notes/_events", nil).WithContext(ctx))
		close(done)
	}()
	time.Sleep(50 * time.Millisecond)
	emit(ch)
	time.Sleep(120 * time.Millisecond)
	cancel()
	<-done
	return rec.Body.String()
}

func TestReadScope_AnonymousFilteredSignedInFull(t *testing.T) {
	postCh, _, _, _ := setupReadScopeWorld(t, publishedScope(""))
	if ids, _ := rsListIDs(t, postCh, "/posts"); len(ids) != 2 || !slices.Contains(ids, "p1") || !slices.Contains(ids, "p3") {
		t.Errorf("SECURITY: [read-scope] anonymous list = %v, want [p1 p3]", ids)
	}
	if ids, _ := rsListIDs(t, postCh, "/posts", asUser("u1")); len(ids) != 4 {
		t.Errorf("signed-in list = %v, want 4", ids)
	}
}

func TestReadScope_UnrestrictedPermission(t *testing.T) {
	postCh, _, _, _ := setupReadScopeWorld(t, publishedScope("posts:review"))
	if ids, _ := rsListIDs(t, postCh, "/posts", func(r *http.Request) { *r = *grantRequest(r, "u1", "posts:review") }); len(ids) != 4 {
		t.Errorf("caller with posts:review saw %v, want 4", ids)
	}
	if ids, _ := rsListIDs(t, postCh, "/posts", func(r *http.Request) { *r = *reqWithRolesOnly(r, "u2") }); len(ids) != 2 {
		t.Errorf("SECURITY: [read-scope] caller without posts:review saw %v, want 2", ids)
	}
}

func TestReadScope_GetFilteredRowIs404(t *testing.T) {
	postCh, _, _, _ := setupReadScopeWorld(t, publishedScope(""))
	wantStatus(t, doHTTP(t, postCh.Get(), http.MethodGet, "/posts/p2", nil, withPathID("p2")), http.StatusNotFound)
	wantStatus(t, doHTTP(t, postCh.Get(), http.MethodGet, "/posts/p2", nil, asUser("u1"), withPathID("p2")), http.StatusOK)
}

func TestReadScope_CountMatchesFilteredRows(t *testing.T) {
	postCh, _, _, _ := setupReadScopeWorld(t, publishedScope(""))
	if _, total := rsListIDs(t, postCh, "/posts"); total != 2 {
		t.Errorf("SECURITY: [read-scope] anonymous total = %d, want 2", total)
	}
	if _, total := rsListIDs(t, postCh, "/posts", asUser("u1")); total != 4 {
		t.Errorf("signed-in total = %d, want 4", total)
	}
}

func TestReadScope_CursorAgreesWithBufferedList(t *testing.T) {
	postCh, _, _, _ := setupReadScopeWorld(t, publishedScope(""))
	assertReadScopeRoute(t, postCh, "/posts?cursor=&limit=10", "cursor list", "pub two")
}

func TestReadScope_StreamAgreesWithBufferedList(t *testing.T) {
	postCh, _, _, _ := setupReadScopeWorld(t, publishedScope(""))
	assertReadScopeRoute(t, postCh, "/posts?stream=true", "stream list", `"total":2`)
}

func TestReadScope_IncludeHidesScopedRows(t *testing.T) {
	_, authorCh, _, _ := setupReadScopeWorld(t, publishedScope(""))
	assertReadScopeRoute(t, authorCh, "/authors?include=posts", "?include=posts")
	rec2 := doHTTP(t, authorCh.List(), http.MethodGet, "/authors?include=posts", nil, asUser("u1"))
	if rec2.Code != http.StatusOK || !strings.Contains(rec2.Body.String(), "draft secret") {
		t.Errorf("signed-in include lost drafts: %d %s", rec2.Code, rec2.Body.String())
	}
}

func TestReadScope_NestedFilterCannotCountHiddenRows(t *testing.T) {
	_, authorCh, _, _ := setupReadScopeWorld(t, publishedScope(""))
	if _, total := rsListIDs(t, authorCh, "/authors?posts.status=draft"); total != 0 {
		t.Errorf("SECURITY: [read-scope] ?posts.status=draft counted %d authors", total)
	}
	if _, total := rsListIDs(t, authorCh, "/authors?posts.status=draft", asUser("u1")); total != 2 {
		t.Errorf("signed-in nested-filter count = %d, want 2", total)
	}
}

func TestReadScope_NilChangesNothing(t *testing.T) {
	postCh, _, _, _ := setupReadScopeWorld(t, nil)
	if ids, total := rsListIDs(t, postCh, "/posts"); len(ids) != 4 || total != 4 {
		t.Errorf("unscoped entity = %v (total=%d), want 4", ids, total)
	}
}

func TestReadScope_EagerLoadHidesScopedRows(t *testing.T) {
	_, authorCh, _, reg := setupReadScopeWorld(t, publishedScope(""))
	loaded, err := EagerLoad(context.Background(), authorCh.DB, authorCh.Entity, []entity.Relation{entity.HasMany("posts", "posts", "author_id")}, []string{"a1"}, reg)
	mustNoErr(t, err)
	if posts, ok := loaded["a1"]["posts"].([]map[string]any); !ok || len(posts) != 1 || posts[0]["status"] != "published" {
		t.Fatalf("SECURITY: [read-scope] anonymous EagerLoad = %+v", loaded["a1"]["posts"])
	}
}

func TestReadScope_NestedIncludeHidesScopedRows(t *testing.T) {
	_, _, userCh, _ := setupReadScopeWorld(t, publishedScope(""))
	assertReadScopeRoute(t, userCh, "/users?include=authors.posts", "nested include")
}

func TestReadScope_InProcessAPIScopes(t *testing.T) {
	postCh, _, _, _ := setupReadScopeWorld(t, publishedScope(""))
	if _, err := postCh.GetOne(context.Background(), "p2", nil); err == nil {
		t.Errorf("SECURITY: [read-scope] anonymous GetOne returned p2")
	}
	if rows, err := postCh.ListAll(context.Background(), ListOptions{}); err != nil || len(rows) != 2 {
		t.Errorf("anonymous ListAll = (%d, %v)", len(rows), err)
	}
	if n, err := postCh.CountAll(context.Background(), ListOptions{}); err != nil || n != 2 {
		t.Errorf("anonymous CountAll = (%d, %v)", n, err)
	}
	if _, err := postCh.GetOne(signedIn("u1"), "p2", nil); err != nil {
		t.Errorf("signed-in GetOne failed: %v", err)
	}
	if n, _ := postCh.CountAll(signedIn("u1"), ListOptions{}); n != 4 {
		t.Errorf("signed-in CountAll = %d, want 4", n)
	}
}

func TestReadScope_TypedQueryScopes(t *testing.T) {
	postCh, _, _, _ := setupReadScopeWorld(t, publishedScope(""))
	type typedPost struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	q := NewTypedQuery[typedPost](postCh)
	if out, err := q.Find(context.Background()); err != nil || len(out) != 2 {
		t.Errorf("SECURITY: [read-scope] typed Find = (%d, %v)", len(out), err)
	}
	if n, err := q.Count(context.Background()); err != nil || n != 2 {
		t.Errorf("SECURITY: [read-scope] typed Count = (%d, %v)", n, err)
	}
}

func TestReadScope_UpsertFallbackCarriesScope(t *testing.T) {
	ch, db := setupReadScopeNotes(t, rp("status", "", "published"))
	seedRows(t, db, "notes", []map[string]any{{"id": "n1", "status": "published", "body": "pub"}, {"id": "n2", "status": "draft", "body": "draft"}})
	if row, err := ch.UpsertOne(context.Background(), map[string]any{"id": "n2"}); err != nil || len(row) != 1 || row["id"] != "n2" {
		t.Errorf("SECURITY: [read-scope] anonymous upsert n2 = (%v, %v)", row, err)
	}
	if row, err := ch.UpsertOne(signedIn("u1"), map[string]any{"id": "n2"}); err != nil || row["id"] != "n2" {
		t.Errorf("signed-in upsert n2 = (%v, %v)", row, err)
	}
}

func TestReadScopeHonorsDecider(t *testing.T) {
	postCh, _, _, _ := setupReadScopeWorld(t, publishedScope("posts:review"))
	deny := func(_ context.Context, _ []string, cap access.Permission, ref access.Ref) access.Decision {
		if cap == access.Permission("posts:review") && ref.Type == "posts" {
			return access.DecisionDeny
		}
		return access.DecisionAbstain
	}
	grantDeny := func(r *http.Request) {
		*r = *grantRequest(r, "u1", "posts:review")
		*r = *r.WithContext(access.WithDecider(r.Context(), deny))
	}
	t.Run("list", func(t *testing.T) {
		if ids, total := rsListIDs(t, postCh, "/posts", grantDeny); slices.Contains(ids, "p2") || slices.Contains(ids, "p4") {
			t.Errorf("SECURITY: [read-scope-decider] list leaked draft: ids=%v total=%d", ids, total)
		}
	})
	t.Run("get", func(t *testing.T) {
		wantStatus(t, doHTTP(t, postCh.Get(), http.MethodGet, "/posts/p2", nil, grantDeny, withPathID("p2")), http.StatusNotFound)
	})
}

func TestRenderReadScopeOps(t *testing.T) {
	preds := []filter.ParsedFilter{
		{Field: "status", Op: filter.OpEq, Value: "published"}, {Field: "status", Op: readOpNeq, Value: "archived"},
		{Field: "status", Op: filter.OpIn, Value: "a"}, {Field: "status", Op: filter.OpIn, Value: "b"},
		{Field: "channel", Op: readOpNotIn, Value: "spam"},
	}
	sqlStr, args := renderReadScope(preds, "", 1)
	w2ContainsAll(t, sqlStr, `status = $1`, `status <> $2`, `status IN ($3, $4)`, `channel NOT IN ($5)`)
	if len(args) != 5 {
		t.Errorf("args = %v, want 5", args)
	}
	if q, _ := renderReadScope(preds[:1], "posts", 3); !strings.Contains(q, `posts.status = $3`) {
		t.Errorf("qualified render = %s", q)
	}
	if u, _ := renderReadScope([]filter.ParsedFilter{{Field: "x", Op: filter.FilterOp("weird")}}, "", 1); !strings.Contains(u, "1 = 0") {
		t.Errorf("unknown op rendered %s", u)
	}
}

func checkReadScopeOperator(t *testing.T, pred entity.RowPredicate, wantIDs []string) {
	t.Helper()
	ch, db := setupReadScopeNotes(t, pred)
	seedRows(t, db, "notes", []map[string]any{{"id": "n1", "status": "published", "body": "a"}, {"id": "n2", "status": "draft", "body": "b"}, {"id": "n3", "status": "archived", "body": "c"}})
	if got, total := rsListIDs(t, ch, "/notes?sort=id"); !slices.Equal(got, wantIDs) || total != len(wantIDs) {
		t.Errorf("anonymous list = (%v, %d), want (%v, %d)", got, total, wantIDs, len(wantIDs))
	}
	if signedIDs, _ := rsListIDs(t, ch, "/notes?sort=id", asUser("u1")); len(signedIDs) != 3 {
		t.Errorf("signed-in list = %d, want 3", len(signedIDs))
	}
}

func TestReadScope_EveryOperatorFiltersRealRows(t *testing.T) {
	for _, tc := range []struct {
		name    string
		pred    entity.RowPredicate
		wantIDs []string
	}{
		{"eq", rp("status", "eq", "published"), []string{"n1"}}, {"empty op defaults to eq", rp("status", "", "published"), []string{"n1"}},
		{"neq", rp("status", "neq", "draft"), []string{"n1", "n3"}}, {"in", rpIn("status", "in", "published", "archived"), []string{"n1", "n3"}},
		{"not_in", rpIn("status", "not_in", "draft", "archived"), []string{"n1"}},
	} {
		t.Run(tc.name, func(t *testing.T) { checkReadScopeOperator(t, tc.pred, tc.wantIDs) })
	}
}

func TestReadScope_EventsFeedHidesScopedRecords(t *testing.T) {
	body := captureReadScopeEvents(t, context.Background(), func(ch *CrudHandler) {
		ch.EmitEvent(context.Background(), event.EntityCreated, map[string]any{"id": "pub-1", "status": "published", "body": "visible"})
		ch.EmitEvent(context.Background(), event.EntityCreated, map[string]any{"id": "draft-1", "status": "draft", "body": "secret draft"})
		ch.EmitEvent(context.Background(), event.EntityDeleted, map[string]any{"id": "draft-2"})
	})
	if !strings.Contains(body, "pub-1") {
		t.Errorf("published record withheld:\n%s", body)
	}
	for _, leak := range []string{"draft-1", "secret draft", "draft-2"} {
		if strings.Contains(body, leak) {
			t.Errorf("SECURITY: [read-scope] events feed leaked %q:\n%s", leak, body)
		}
	}
}

func TestReadScope_EventsFeedIntactForUnrestrictedCaller(t *testing.T) {
	body := captureReadScopeEvents(t, signedIn("u1"), func(ch *CrudHandler) {
		ch.EmitEvent(context.Background(), event.EntityCreated, map[string]any{"id": "draft-1", "status": "draft", "body": "editor sees this"})
	})
	if !strings.Contains(body, "draft-1") {
		t.Errorf("signed-in caller lost draft event:\n%s", body)
	}
}

func TestReadScopeAllowsRecordEveryBranch(t *testing.T) {
	mk := func(preds ...entity.RowPredicate) *CrudHandler {
		return rsMemHandler("notes", []schema.Field{strField("status"), strField("user_id")}, preds...)
	}
	unknownOp := mk(rp("status", "eq", "x"))
	unknownOp.Entity.Config.Exposure.ReadScope.Filter[0].Op = "bogus"
	pub, draft, nullS := map[string]any{"id": "n1", "status": "published"}, map[string]any{"id": "n2", "status": "draft"}, map[string]any{"id": "n3", "status": nil}
	for _, tc := range []struct {
		name   string
		ch     *CrudHandler
		record any
		want   bool
	}{
		{"eq matches", mk(rp("status", "eq", "published")), pub, true}, {"eq rejects", mk(rp("status", "eq", "published")), draft, false},
		{"empty op is eq", mk(rp("status", "", "published")), pub, true}, {"neq matches", mk(rp("status", "neq", "draft")), pub, true},
		{"neq rejects", mk(rp("status", "neq", "draft")), draft, false}, {"in matches", mk(rpIn("status", "in", "published", "archived")), pub, true},
		{"in rejects", mk(rpIn("status", "in", "published")), draft, false}, {"not_in matches", mk(rpIn("status", "not_in", "draft")), pub, true},
		{"not_in rejects", mk(rpIn("status", "not_in", "draft")), draft, false},
		{"all predicates must hold", mk(rp("status", "", "published"), rp("user_id", "", "u1")), pub, false},
		{"neq withholds NULL", mk(rp("status", "neq", "draft")), nullS, false}, {"not_in withholds NULL", mk(rpIn("status", "not_in", "draft")), nullS, false},
		{"eq withholds NULL", mk(rp("status", "eq", "published")), nullS, false}, {"in withholds NULL", mk(rpIn("status", "in", "published")), nullS, false},
		{"record not a map", mk(rp("status", "", "published")), "not-a-map", false},
		{"record omits column", mk(rp("status", "", "published")), map[string]any{"id": "n3"}, false},
		{"unknown operator", unknownOp, pub, false},
		{"no read scope", &CrudHandler{Entity: entity.Define("plain", makeEntityConfig("plain", "plain", "", nil))}, pub, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.ch.readScopeAllowsRecord(tc.record); got != tc.want {
				t.Errorf("readScopeAllowsRecord = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestReadScopeAllowsRecordFindsTheWireKey(t *testing.T) {
	ch := rsMemHandler("notes", []schema.Field{strField("review_state")}, rp("review_state", "", "published"))
	if !ch.readScopeAllowsRecord(map[string]any{"id": "n1", "reviewState": "published"}) || ch.readScopeAllowsRecord(map[string]any{"id": "n2", "reviewState": "draft"}) {
		t.Error("wire key lookup failed for camelCase review_state")
	}
}

func TestInProcessNestedFilterScopesByDefault(t *testing.T) {
	postCfg := makeEntityConfig("posts", "posts", "user_id", []schema.Field{strField("user_id", true), strField("title")},
		func(c *entity.EntityConfig) {
			c.Relations = []entity.Relation{entity.HasMany("comments", "comments", "post_id")}
		})
	commentCfg := makeEntityConfig("comments", "comments", "user_id", []schema.Field{strField("user_id", true), strField("post_id", true), strField("body")})
	hs, _, db := newGraphHandlers(t, []entity.EntityConfig{postCfg, commentCfg},
		`CREATE TABLE posts (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT)`,
		`CREATE TABLE comments (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, post_id TEXT NOT NULL, body TEXT)`)
	seedRows(t, db, "posts", []map[string]any{{"id": "p1", "user_id": "alice", "title": "alice post"}})
	seedRows(t, db, "comments", []map[string]any{{"id": "c-alice", "user_id": "alice", "post_id": "p1", "body": "alice comment"}, {"id": "c-bob", "user_id": "bob", "post_id": "p1", "body": "bob secret"}})
	ch, aliceCtx := hs["posts"], ctxWithUser("alice")
	bobSpec := []NestedFilter{{Relation: "comments", Field: "body", Op: filter.OpEq, Value: "bob secret"}}
	missSpec := []NestedFilter{{Relation: "comments", Field: "body", Op: filter.OpEq, Value: "no such comment"}}
	req := buildTestRequest(t, http.MethodGet, "/posts", nil, asUser("alice"))
	for name, ctx := range map[string]context.Context{"http": withRealRequest(req.Context(), req), "inproc": aliceCtx} {
		rows, err := ch.ListAll(ctx, ListOptions{NestedFilters: bobSpec})
		mustNoErr(t, err)
		miss, err := ch.ListAll(ctx, ListOptions{NestedFilters: missSpec})
		mustNoErr(t, err)
		if len(rows) != len(miss) {
			t.Errorf("SECURITY: [oracle] %s nested filter %d vs %d", name, len(rows), len(miss))
		}
	}
	if own, err := ch.ListAll(aliceCtx, ListOptions{NestedFilters: []NestedFilter{{Relation: "comments", Field: "body", Op: filter.OpEq, Value: "alice comment"}}}); err != nil || len(own) != 1 {
		t.Errorf("alice own comment = (%d, %v)", len(own), err)
	}
	if srv, err := ch.ListAll(owner.AllowCrossOwner(aliceCtx), ListOptions{NestedFilters: bobSpec}); err != nil || len(srv) != 1 {
		t.Errorf("AllowCrossOwner = (%d, %v)", len(srv), err)
	}
}

func TestReadScopeAllowsRecordComparesTyped(t *testing.T) {
	fields := []schema.Field{boolField("private"), intField("rank"), {Name: "score", Type: schema.Float}, {Name: "due", Type: schema.Timestamp}, {Name: "price", Type: schema.Decimal}}
	due := time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		p      entity.RowPredicate
		record map[string]any
		want   bool
	}{
		{"bool neq 1 true", rp("private", "neq", "1"), map[string]any{"private": true}, false}, {"bool neq 1 false", rp("private", "neq", "1"), map[string]any{"private": false}, true},
		{"bool not_in t", rpIn("private", "not_in", "t"), map[string]any{"private": true}, false}, {"bool neq true int", rp("private", "neq", "true"), map[string]any{"private": int64(1)}, false},
		{"bool neq true float", rp("private", "neq", "true"), map[string]any{"private": float64(1)}, false}, {"bool eq t", rp("private", "eq", "t"), map[string]any{"private": true}, true},
		{"int eq +5", rp("rank", "", "+5"), map[string]any{"rank": int64(5)}, true}, {"int neq 05 float", rp("rank", "neq", "05"), map[string]any{"rank": float64(5)}, false},
		{"float in 1.0", rpIn("score", "in", "1.0"), map[string]any{"score": float64(1)}, true}, {"decimal neq Postgres", rp("price", "neq", "1.50"), map[string]any{"price": "1.5000"}, false},
		{"decimal neq float", rp("price", "neq", "1.50"), map[string]any{"price": float64(1.5)}, false}, {"decimal eq REAL 1.1", rp("price", "", "1.1"), map[string]any{"price": float64(1.1)}, true},
		{"decimal eq int", rp("price", "", "2.0000"), map[string]any{"price": int64(2)}, true}, {"decimal exponent", rp("price", "neq", "1.5e0"), map[string]any{"price": "1.5000"}, false},
		{"decimal fraction", rp("price", "", "3/2"), map[string]any{"price": "1.5000"}, false}, {"decimal neq other", rp("price", "neq", "1.50"), map[string]any{"price": "1.5001"}, true},
		{"timestamp neq time", rp("due", "neq", "2026-10-28T09:00:00Z"), map[string]any{"due": due}, false}, {"timestamp eq text", rp("due", "", "2026-10-28 09:00:00"), map[string]any{"due": "2026-10-28T11:00:00+02:00"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := rsMemHandler("notes", fields, tc.p).readScopeAllowsRecord(tc.record); got != tc.want {
				t.Errorf("SECURITY: readScopeAllowsRecord(%v) under %+v = %v, want %v", tc.record, tc.p, got, tc.want)
			}
		})
	}
}

func TestTableEmptySeesHiddenRows(t *testing.T) {
	installOwnerExtractor(t)
	cfg := scopedEntity("notes", "user_id", true, true, strField("status"))
	cfg.Exposure = &entity.ExposureConfig{ReadScope: &entity.ReadScopeConfig{Filter: []entity.RowPredicate{rp("status", "", "live")}}}
	ch, db := newTestHandler(t, cfg, `CREATE TABLE notes (id TEXT PRIMARY KEY, user_id TEXT, tenant_id TEXT, status TEXT, deleted_at TEXT)`)
	check := func(want, wantErr bool) {
		t.Helper()
		if got, err := ch.TableEmpty(context.Background()); got != want || (err != nil) != wantErr {
			t.Errorf("TableEmpty = %v, %v, want %v, error %v", got, err, want, wantErr)
		}
	}
	check(true, false)
	mustExec(t, db, `INSERT INTO notes VALUES ('n1', 'alice', 'acme', 'draft', '2026-01-01T00:00:00Z')`)
	check(false, false)
	mustExec(t, db, `DROP TABLE notes`)
	check(false, true)
}
