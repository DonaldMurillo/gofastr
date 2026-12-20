package crud

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

type propRow struct {
	id         string
	status     any
	rankScore  any
	weight     any
	isPrivate  any
	priceTotal any
	dueAt      any
}

func (r propRow) asMap(camel bool) map[string]any {
	if camel {
		return map[string]any{
			"id":         r.id,
			"status":     r.status,
			"rankScore":  r.rankScore,
			"weight":     r.weight,
			"isPrivate":  r.isPrivate,
			"priceTotal": r.priceTotal,
			"dueAt":      r.dueAt,
		}
	}
	return map[string]any{
		"id":          r.id,
		"status":      r.status,
		"rank_score":  r.rankScore,
		"weight":      r.weight,
		"is_private":  r.isPrivate,
		"price_total": r.priceTotal,
		"due_at":      r.dueAt,
	}
}

func propReadScopeRows() []propRow {
	t1 := schema.FormatTimestamp(time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC))
	t2 := schema.FormatTimestamp(time.Date(2026, 11, 15, 14, 30, 0, 0, time.UTC))
	return []propRow{
		{"r1", "published", int64(0), 0.5, false, 0.0, t1},
		{"r2", "draft", int64(1000000), 1.5, true, 1.5, t2},
		{"r3", "archived", int64(-1000000), -2.25, false, 10.25, t1},
		{"r4", "", int64(9007199254740991), 42.0, true, 2.0, t2},
		{"r5", nil, int64(1000000), 1.5, true, 1.5, t1},
		{"r6", "published", nil, 1.5, false, 1.5, t1},
		{"r7", "published", int64(5), nil, true, 1.5, t1},
		{"r8", "published", int64(5), 1.5, nil, 1.5, t1},
		{"r9", "published", int64(5), 1.5, true, nil, t1},
		{"r10", "published", int64(5), 1.5, true, 1.5, nil},
		{"r11", nil, nil, nil, nil, nil, nil},
	}
}

func setupPropReadScopeDB(t *testing.T) (*sql.DB, []propRow) {
	t.Helper()
	db := sqltest.OpenMemory(t)
	ddl := `CREATE TABLE items (id TEXT PRIMARY KEY, status TEXT, rank_score INTEGER, weight REAL, is_private INTEGER, price_total REAL, due_at TEXT)`
	if _, err := db.Exec(ddl); err != nil {
		t.Fatal(err)
	}
	rows := propReadScopeRows()
	for _, r := range rows {
		if _, err := db.Exec(
			`INSERT INTO items (id, status, rank_score, weight, is_private, price_total, due_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			r.id, r.status, r.rankScore, r.weight, r.isPrivate, r.priceTotal, r.dueAt,
		); err != nil {
			t.Fatal(err)
		}
	}
	return db, rows
}

func propReadScopeFields() []schema.Field {
	return []schema.Field{
		{Name: "status", Type: schema.String},
		{Name: "rank_score", Type: schema.Int},
		{Name: "weight", Type: schema.Float},
		{Name: "is_private", Type: schema.Bool},
		{Name: "price_total", Type: schema.Decimal},
		{Name: "due_at", Type: schema.Timestamp},
	}
}

func propFieldPool(field string) []string {
	switch field {
	case "status":
		return []string{"published", "draft", "archived", "", "other"}
	case "rank_score":
		return []string{"0", "5", "1000000", "-1000000", "9007199254740991", "+5", "05"}
	case "weight":
		return []string{"0.5", "1.5", "-2.25", "42.0", "9.9"}
	case "is_private":
		return []string{"true", "false", "1", "0", "t", "f"}
	case "due_at":
		return []string{"2026-10-28T09:00:00Z", "2026-11-15T14:30:00Z", "2026-10-28T11:00:00+02:00"}
	default:
		return []string{"0", "1.5", "1.50", "10.25", "2.00", "7.75"}
	}
}

func genPredicate(rng *rand.Rand) entity.RowPredicate {
	fields := []string{"status", "rank_score", "weight", "is_private", "price_total", "due_at"}
	ops := []string{"", "eq", "neq", "in", "not_in"}
	field := fields[rng.IntN(len(fields))]
	op := ops[rng.IntN(len(ops))]
	pool := propFieldPool(field)
	if op == "in" || op == "not_in" {
		n := 1 + rng.IntN(3)
		vals := make([]string, n)
		for i := range n {
			vals[i] = pool[rng.IntN(len(pool))]
		}
		return entity.RowPredicate{Field: field, Op: op, Values: vals}
	}
	return entity.RowPredicate{Field: field, Op: op, Value: pool[rng.IntN(len(pool))]}
}

func genPredicates(rng *rand.Rand) []entity.RowPredicate {
	n := 1 + rng.IntN(3)
	inUsed := map[string]bool{}
	preds := make([]entity.RowPredicate, 0, n)
	for len(preds) < n {
		p := genPredicate(rng)
		if p.Op == "in" && inUsed[p.Field] {
			continue
		}
		if p.Op == "in" {
			inUsed[p.Field] = true
		}
		preds = append(preds, p)
	}
	return preds
}

func queryReadScopeIDs(t *testing.T, db *sql.DB, ch *CrudHandler, qualifier string, startIdx int) []string {
	t.Helper()
	preds := readScopeFilters(context.Background(), ch.Entity, ch.Registry)
	clause, args := renderReadScope(preds, qualifier, startIdx)
	assertReadScopePlaceholders(t, clause, startIdx, len(args))
	var sqlText string
	var queryArgs []any
	if startIdx > 1 {
		prefix := make([]string, startIdx-1)
		for i := range startIdx - 1 {
			prefix[i] = "? = ?"
			queryArgs = append(queryArgs, 1, 1)
		}
		sqlText = "SELECT id FROM items WHERE " + strings.Join(prefix, " AND ")
		if clause != "" {
			sqlText += " AND " + rebindSQLite(clause, startIdx)
			queryArgs = append(queryArgs, args...)
		}
	} else {
		qb := query.Select("id").From("items")
		if clause != "" {
			qb.Where(clause, args...)
		}
		sqlText, queryArgs = qb.Build()
	}
	return collectQueryIDs(t, db, sqlText, queryArgs)
}

func rebindSQLite(clause string, startIdx int) string {
	out := clause
	for i := startIdx + 20; i >= startIdx; i-- {
		out = strings.ReplaceAll(out, "$"+itoa(i), "?")
	}
	return out
}

func assertReadScopePlaceholders(t *testing.T, clause string, startIdx, argCount int) {
	t.Helper()
	var got []int
	for i := 0; i < len(clause); i++ {
		if clause[i] != '$' {
			continue
		}
		j := i + 1
		n := 0
		for j < len(clause) && clause[j] >= '0' && clause[j] <= '9' {
			n = n*10 + int(clause[j]-'0')
			j++
		}
		if j > i+1 {
			got = append(got, n)
			i = j - 1
		}
	}
	if len(got) != argCount {
		t.Fatalf("renderReadScope(%q, start=%d) emitted %d placeholders (%v), want %d", clause, startIdx, len(got), got, argCount)
	}
	for k, n := range got {
		if n != startIdx+k {
			t.Fatalf("renderReadScope(%q, start=%d) placeholder[%d]=$%d, want $%d", clause, startIdx, k, n, startIdx+k)
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func collectQueryIDs(t *testing.T, db *sql.DB, sqlText string, args []any) []string {
	t.Helper()
	rows, err := db.Query(sqlText, args...)
	if err != nil {
		t.Fatalf("query %q args=%v: %v", sqlText, args, err)
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var id string
		if scanErr := rows.Scan(&id); scanErr != nil {
			t.Fatal(scanErr)
		}
		seen[id] = true
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		t.Fatal(rowsErr)
	}
	return slices.Sorted(maps.Keys(seen))
}

func roundTripJSONMap(t *testing.T, m map[string]any, useNumber bool) map[string]any {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	if useNumber {
		dec.UseNumber()
	}
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func checkReadScopeParity(t *testing.T, db *sql.DB, rows []propRow, preds []entity.RowPredicate, camel bool, qualifier string, startIdx int) {
	t.Helper()
	cfg := entity.EntityConfig{
		Fields: propReadScopeFields(),
		Exposure: &entity.ExposureConfig{
			Public:    true,
			ReadScope: &entity.ReadScopeConfig{Filter: preds},
		},
	}.WithTimestamps(false)
	ent := entity.Define("items", cfg)
	ent.SetDB(db)
	ch := NewCrudHandler(ent, db)
	if camel {
		ch = ch.WithJSONCase(CaseCamel)
	} else {
		ch = ch.WithJSONCase(CaseSnake)
	}

	sqlIDs := queryReadScopeIDs(t, db, ch, qualifier, startIdx)
	var directIDs, jsonFloatIDs, jsonNumIDs []string
	for _, r := range rows {
		m := r.asMap(camel)
		if ch.readScopeAllowsRecord(m) {
			directIDs = append(directIDs, r.id)
		}
		if ch.readScopeAllowsRecord(roundTripJSONMap(t, m, false)) {
			jsonFloatIDs = append(jsonFloatIDs, r.id)
		}
		if ch.readScopeAllowsRecord(roundTripJSONMap(t, m, true)) {
			jsonNumIDs = append(jsonNumIDs, r.id)
		}
	}
	slices.Sort(directIDs)
	slices.Sort(jsonFloatIDs)
	slices.Sort(jsonNumIDs)
	if !slices.Equal(sqlIDs, directIDs) || !slices.Equal(sqlIDs, jsonFloatIDs) || !slices.Equal(sqlIDs, jsonNumIDs) {
		t.Fatalf("parity mismatch preds=%+v camel=%v qual=%q start=%d: sql=%v direct=%v jsonFloat=%v jsonNum=%v",
			preds, camel, qualifier, startIdx, sqlIDs, directIDs, jsonFloatIDs, jsonNumIDs)
	}
	if slices.Contains(sqlIDs, "r11") {
		t.Fatalf("all-NULL row r11 passed non-empty ReadScope %+v", preds)
	}
}

func checkReadScopeFailClosedProperties(t *testing.T, db *sql.DB) {
	t.Helper()
	baseCfg := entity.EntityConfig{Fields: propReadScopeFields()}.WithTimestamps(false)
	entNilExp := entity.Define("items", baseCfg)
	entNilExp.Config.Exposure = nil
	if got := readScopeFilters(context.Background(), entNilExp, nil); got != nil {
		t.Fatalf("nil Exposure must yield nil filters, got %v", got)
	}
	checkReadScopeBadPreds(t, db, baseCfg)
	checkReadScopeUnsafeAndTwoIn(t, db, baseCfg)
	checkReadScopeNumericCoercions(t, db)
}

func checkReadScopeNumericCoercions(t *testing.T, db *sql.DB) {
	t.Helper()
	checkReadScopeBadFloats(t, db)
	checkReadScopeUncoerciblePredicates(t, db)
	checkReadScopeExactAndSpecialValues(t, db)
}

func checkReadScopeBadFloats(t *testing.T, db *sql.DB) {
	t.Helper()
	untrustworthyInt := []float64{float64(1 << 53), -float64(1 << 53), 1.5, math.NaN(), math.Inf(1)}
	for _, p := range readScopeOpsFor("rank_score", "9007199254740992") {
		assertReadScopeRejectsFloats(t, db, p, "rank_score", untrustworthyInt)
	}
	nonFinite := []float64{math.NaN(), math.Inf(1), math.Inf(-1)}
	cols := []struct{ field, val string }{
		{"weight", "1.5"},
		{"is_private", "true"},
		{"price_total", "1.50"},
		{"status", "published"},
	}
	for _, col := range cols {
		for _, p := range readScopeOpsFor(col.field, col.val) {
			assertReadScopeRejectsFloats(t, db, p, col.field, nonFinite)
		}
	}
}

func assertReadScopeRejectsFloats(t *testing.T, db *sql.DB, p entity.RowPredicate, field string, vals []float64) {
	t.Helper()
	ch := newReadScopePropHandler(db, p)
	for _, v := range vals {
		if ch.readScopeAllowsRecord(map[string]any{field: v}) {
			t.Fatalf("float64(%v) on %s failed open under %+v", v, field, p)
		}
	}
}

func readScopeOpsFor(field, val string) []entity.RowPredicate {
	return []entity.RowPredicate{
		{Field: field, Op: "eq", Value: val},
		{Field: field, Op: "neq", Value: val},
		{Field: field, Op: "in", Values: []string{val}},
		{Field: field, Op: "not_in", Values: []string{val}},
	}
}

func checkReadScopeUncoerciblePredicates(t *testing.T, db *sql.DB) {
	t.Helper()
	bad := []entity.RowPredicate{
		{Field: "rank_score", Op: "neq", Value: "5.0"},
		{Field: "rank_score", Op: "neq", Value: " 5"},
		{Field: "rank_score", Op: "not_in", Values: []string{"5.0"}},
		{Field: "rank_score", Op: "in", Values: []string{"5", "5.0"}},
		{Field: "is_private", Op: "neq", Value: "yes"},
		{Field: "is_private", Op: "neq", Value: "1.0"},
		{Field: "price_total", Op: "neq", Value: " 1.5"},
		{Field: "price_total", Op: "neq", Value: "3/2"},
	}
	rows := propReadScopeRows()
	for _, p := range bad {
		ch := newReadScopePropHandler(db, p)
		if ids := queryReadScopeIDs(t, db, ch, "", 1); len(ids) != 0 {
			t.Fatalf("uncoercible predicate %+v matched SQL rows %v", p, ids)
		}
		for _, r := range rows {
			if ch.readScopeAllowsRecord(r.asMap(false)) {
				t.Fatalf("uncoercible predicate %+v admitted _events row %s", p, r.id)
			}
		}
	}
}

func checkReadScopeExactAndSpecialValues(t *testing.T, db *sql.DB) {
	t.Helper()
	bigEq := newReadScopePropHandler(db, entity.RowPredicate{Field: "rank_score", Op: "eq", Value: "9007199254740993"})
	if !bigEq.readScopeAllowsRecord(map[string]any{"rank_score": json.Number("9007199254740993")}) {
		t.Fatal("json.Number exact int64 > 2^53 must match eq predicate")
	}
	maxExactEq := newReadScopePropHandler(db, entity.RowPredicate{Field: "rank_score", Op: "eq", Value: "9007199254740991"})
	if !maxExactEq.readScopeAllowsRecord(map[string]any{"rank_score": float64((1 << 53) - 1)}) {
		t.Fatal("exact float64 (2^53 - 1) must match eq predicate")
	}
	negZero := math.Copysign(0, -1)
	if !newReadScopePropHandler(db, entity.RowPredicate{Field: "weight", Op: "eq", Value: "0"}).readScopeAllowsRecord(map[string]any{"weight": negZero}) {
		t.Fatal("-0.0 must equal 0 on Float column")
	}
	if newReadScopePropHandler(db, entity.RowPredicate{Field: "weight", Op: "neq", Value: "0"}).readScopeAllowsRecord(map[string]any{"weight": negZero}) {
		t.Fatal("-0.0 must be excluded by neq 0 on Float column")
	}
	if !newReadScopePropHandler(db, entity.RowPredicate{Field: "price_total", Op: "eq", Value: "5.00"}).readScopeAllowsRecord(map[string]any{"price_total": int(5)}) {
		t.Fatal("int(5) on Decimal column must match eq 5.00")
	}
	var nilInt *int
	for _, unknown := range []any{float32(math.NaN()), nilInt, struct{}{}} {
		if newReadScopePropHandler(db, entity.RowPredicate{Field: "status", Op: "neq", Value: "archived"}).readScopeAllowsRecord(map[string]any{"status": unknown}) {
			t.Fatalf("unknown value type %T failed open under neq", unknown)
		}
	}
	bch := newReadScopePropHandler(db, entity.RowPredicate{Field: "is_private", Op: "eq", Value: "true"})
	for _, truthy := range []any{int64(1), int(1), float64(1), json.Number("1")} {
		if !bch.readScopeAllowsRecord(map[string]any{"is_private": truthy}) {
			t.Fatalf("truthy bool value %T(%v) rejected by eq true", truthy, truthy)
		}
	}
	checkReadScopeCarbonEdgeCases(t, db)
}

func checkReadScopeCarbonEdgeCases(t *testing.T, db *sql.DB) {
	t.Helper()
	if !newReadScopePropHandler(db, entity.RowPredicate{Field: "weight", Op: "eq", Value: "1000000"}).readScopeAllowsRecord(map[string]any{"weight": int64(1000000)}) {
		t.Fatal("int64(1000000) on Float column must match eq 1000000")
	}
	if newReadScopePropHandler(db, entity.RowPredicate{Field: "weight", Op: "neq", Value: "1000000"}).readScopeAllowsRecord(map[string]any{"weight": int64(1000000)}) {
		t.Fatal("int64(1000000) on Float column must be excluded by neq 1000000")
	}
	if !newReadScopePropHandler(db, entity.RowPredicate{Field: "weight", Op: "eq", Value: "-0.0"}).readScopeAllowsRecord(map[string]any{"weight": float64(0)}) {
		t.Fatal("0.0 on Float column must match eq -0.0")
	}
	if newReadScopePropHandler(db, entity.RowPredicate{Field: "weight", Op: "neq", Value: "-0.0"}).readScopeAllowsRecord(map[string]any{"weight": float64(0)}) {
		t.Fatal("0.0 on Float column must be excluded by neq -0.0")
	}
	badIntNums := []json.Number{"9007199254740992.0", "1e16", "5.0", "9223372036854775808"}
	neqInt := newReadScopePropHandler(db, entity.RowPredicate{Field: "rank_score", Op: "neq", Value: "9007199254740992"})
	for _, n := range badIntNums {
		if neqInt.readScopeAllowsRecord(map[string]any{"rank_score": n}) {
			t.Fatalf("unparseable json.Number(%q) on Int column failed open under neq", n)
		}
	}
	if newReadScopePropHandler(db, entity.RowPredicate{Field: "price_total", Op: "neq", Value: "1.00"}).readScopeAllowsRecord(map[string]any{"price_total": json.Number("1e1001")}) {
		t.Fatal("overflowing json.Number(1e1001) on Decimal column failed open under neq")
	}
	camel := newReadScopePropHandler(db, entity.RowPredicate{Field: "is_private", Op: "eq", Value: "false"}).WithJSONCase(CaseCamel)
	if camel.readScopeAllowsRecord(map[string]any{"is_private": false, "isPrivate": true}) {
		t.Fatal("conflicting raw and wire keys (raw matches) must fail closed")
	}
	if camel.readScopeAllowsRecord(map[string]any{"is_private": true, "isPrivate": false}) {
		t.Fatal("conflicting raw and wire keys (wire matches) must fail closed")
	}
	checkReadScopeAstraEdgeCases(t, db)
}

func checkReadScopeAstraEdgeCases(t *testing.T, db *sql.DB) {
	t.Helper()
	checkReadScopeRelationSQLAndEvents(t, db)
	jsonEnt := entity.Define("json_items", entity.EntityConfig{
		Fields: []schema.Field{{Name: "payload", Type: schema.JSON}},
		Exposure: &entity.ExposureConfig{
			Public:    true,
			ReadScope: &entity.ReadScopeConfig{Filter: []entity.RowPredicate{{Field: "payload", Op: "neq", Value: "1.0"}}},
		},
	}.WithTimestamps(false))
	if NewCrudHandler(jsonEnt, db).readScopeAllowsRecord(map[string]any{"payload": float64(1)}) {
		t.Fatal("schema.JSON ReadScope on _events must fail closed instead of leaking")
	}
	jst := time.FixedZone("JST", 9*3600)
	midnight := time.Date(2026, 12, 19, 0, 0, 0, 0, jst)
	dateEq := entity.Define("date_items", entity.EntityConfig{
		Fields: []schema.Field{{Name: "day", Type: schema.Date}},
		Exposure: &entity.ExposureConfig{
			Public:    true,
			ReadScope: &entity.ReadScopeConfig{Filter: []entity.RowPredicate{{Field: "day", Op: "eq", Value: "2026-12-19"}}},
		},
	}.WithTimestamps(false))
	if !NewCrudHandler(dateEq, db).readScopeAllowsRecord(map[string]any{"day": midnight}) {
		t.Fatal("schema.Date time.Time must preserve local calendar date")
	}
}

func checkReadScopeRelationSQLAndEvents(t *testing.T, db *sql.DB) {
	t.Helper()
	newChild := makeRelationReadScopeFactory(db)
	ch, reg := newChild(entity.RowPredicate{Field: "parent_id", Op: "neq", Value: "01"})
	if ch.readScopeAllowsRecord(map[string]any{"parent_id": int64(1)}) {
		t.Fatal("integer Relation FK neq 01 must withhold row 1")
	}
	if !ch.readScopeAllowsRecord(map[string]any{"parent_id": int64(2)}) {
		t.Fatal("integer Relation FK neq 01 must admit row 2")
	}
	if _, args := renderReadScope(readScopeFilters(context.Background(), ch.Entity, reg), "", 1); len(args) != 1 || args[0] != int64(1) {
		t.Fatalf("integer Relation FK SQL predicate args = %#v, want [int64(1)]", args)
	}
	checkMalformedIntRelationPreds(t, newChild)
	strCh, strReg := newChild(entity.RowPredicate{Field: "tag_id", Op: "eq", Value: "alpha"})
	if clause, args := renderReadScope(readScopeFilters(context.Background(), strCh.Entity, strReg), "", 1); strings.Contains(clause, "1 = 0") || len(args) != 1 || args[0] != "alpha" {
		t.Fatalf("string Relation SQL predicate = (%q, %#v), want eq alpha", clause, args)
	}
	if !strCh.readScopeAllowsRecord(map[string]any{"tag_id": "alpha"}) {
		t.Fatal("string Relation _events predicate eq alpha must admit alpha")
	}
}

func makeRelationReadScopeFactory(db *sql.DB) func(entity.RowPredicate) (*CrudHandler, stubRegistry) {
	inc := schema.Field{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement}
	parent := entity.Define("parents", entity.EntityConfig{
		Fields: []schema.Field{inc},
	}.WithTimestamps(false))
	tag := entity.Define("tags", entity.EntityConfig{
		Fields: []schema.Field{{Name: "id", Type: schema.String}},
	}.WithTimestamps(false))
	childFields := []schema.Field{
		{Name: "id", Type: schema.String},
		{Name: "parent_id", Type: schema.Relation, To: "parents"},
		{Name: "tag_id", Type: schema.Relation, To: "tags"},
	}
	return func(p entity.RowPredicate) (*CrudHandler, stubRegistry) {
		c := entity.Define("children", entity.EntityConfig{
			Fields: childFields,
			Exposure: &entity.ExposureConfig{
				Public:    true,
				ReadScope: &entity.ReadScopeConfig{Filter: []entity.RowPredicate{p}},
			},
		}.WithTimestamps(false))
		reg := stubRegistry{byName: map[string]*entity.Entity{"parents": parent, "tags": tag, "children": c}}
		ch := NewCrudHandler(c, db)
		ch.Registry = reg
		return ch, reg
	}
}

func checkMalformedIntRelationPreds(t *testing.T, newChild func(entity.RowPredicate) (*CrudHandler, stubRegistry)) {
	t.Helper()
	for _, badPred := range []entity.RowPredicate{
		{Field: "parent_id", Op: "neq", Value: "not-an-int"},
		{Field: "parent_id", Op: "not_in", Values: []string{"1", "not-an-int"}},
	} {
		bch, breg := newChild(badPred)
		clause, args := renderReadScope(readScopeFilters(context.Background(), bch.Entity, breg), "", 1)
		if !strings.Contains(clause, "1 = 0") || len(args) != 0 {
			t.Fatalf("malformed integer Relation SQL predicate %+v = (%q, %v), want fail-closed", badPred, clause, args)
		}
		if bch.readScopeAllowsRecord(map[string]any{"parent_id": int64(1)}) {
			t.Fatalf("malformed integer Relation _events predicate %+v failed open", badPred)
		}
	}
}

func newReadScopePropHandler(db *sql.DB, p entity.RowPredicate) *CrudHandler {
	ent := entity.Define("items", entity.EntityConfig{
		Fields: propReadScopeFields(),
		Exposure: &entity.ExposureConfig{
			Public:    true,
			ReadScope: &entity.ReadScopeConfig{Filter: []entity.RowPredicate{p}},
		},
	}.WithTimestamps(false))
	return NewCrudHandler(ent, db)
}

func checkReadScopeBadPreds(t *testing.T, db *sql.DB, baseCfg entity.EntityConfig) {
	t.Helper()
	badPreds := []entity.RowPredicate{
		{Field: "status", Op: "like", Value: "published"},
		{Field: "status", Op: "gt", Value: "a"},
		{Field: "status", Op: "in", Values: nil},
		{Field: "status", Op: "not_in", Values: nil},
	}
	for _, bp := range badPreds {
		ent := entity.Define("items", baseCfg)
		ent.Config.Exposure = &entity.ExposureConfig{
			Public:    true,
			ReadScope: &entity.ReadScopeConfig{Filter: []entity.RowPredicate{bp}},
		}
		ch := NewCrudHandler(ent, db)
		if ids := queryReadScopeIDs(t, db, ch, "", 1); len(ids) != 0 {
			t.Fatalf("invalid/unknown predicate %+v matched SQL rows %v", bp, ids)
		}
		if ch.readScopeAllowsRecord(propReadScopeRows()[0].asMap(false)) {
			t.Fatalf("invalid/unknown predicate %+v admitted _events record", bp)
		}
	}
}

func checkReadScopeUnsafeAndTwoIn(t *testing.T, db *sql.DB, baseCfg entity.EntityConfig) {
	t.Helper()
	validEnt := entity.Define("items", entity.EntityConfig{
		Fields: propReadScopeFields(),
		Exposure: &entity.ExposureConfig{
			Public:    true,
			ReadScope: &entity.ReadScopeConfig{Filter: []entity.RowPredicate{{Field: "status", Op: "eq", Value: "published"}}},
		},
	}.WithTimestamps(false))
	ch := NewCrudHandler(validEnt, db)
	for _, badRec := range []any{nil, "not-a-map", 42, map[string]any{"other": "published"}} {
		if ch.readScopeAllowsRecord(badRec) {
			t.Fatalf("readScopeAllowsRecord(%#v) = true, want false", badRec)
		}
	}
	for _, unsafe := range []string{"status; DROP TABLE items", "1bad", "a b"} {
		preds := readScopeFilters(context.Background(), validEnt, nil)
		if clause, _ := renderReadScope(preds, unsafe, 1); clause != "(1 = 0)" {
			t.Fatalf("unsafe qualifier %q rendered %q, want (1 = 0)", unsafe, clause)
		}
		preds[0].Field = unsafe
		if clause, _ := renderReadScope(preds, "", 1); clause != "(1 = 0)" {
			t.Fatalf("unsafe column %q rendered %q, want (1 = 0)", unsafe, clause)
		}
	}
	twoInEnt := entity.Define("items", baseCfg)
	twoInEnt.Config.Exposure = &entity.ExposureConfig{
		Public: true,
		ReadScope: &entity.ReadScopeConfig{Filter: []entity.RowPredicate{
			{Field: "status", Op: "in", Values: []string{"published", "draft"}},
			{Field: "status", Op: "in", Values: []string{"draft", "archived"}},
		}},
	}
	twoInCh := NewCrudHandler(twoInEnt, db)
	twoInClause, _ := renderReadScope(readScopeFilters(context.Background(), twoInEnt, nil), "", 1)
	if strings.Count(twoInClause, " IN (") != 2 {
		t.Fatalf("two IN predicates on one column rendered %q, want 2 ANDed IN lists", twoInClause)
	}
	if ids := queryReadScopeIDs(t, db, twoInCh, "", 1); !slices.Equal(ids, []string{"r2"}) {
		t.Fatalf("two IN intersection matched %v, want [r2]", ids)
	}
}

func TestPropertyReadScopeSQLMatchesEvents(t *testing.T) {
	db, rows := setupPropReadScopeDB(t)
	checkReadScopeFailClosedProperties(t, db)
	rng := rand.New(rand.NewPCG(20261219, 1))
	for i := range 300 {
		qual := ""
		startIdx := 1
		if i%3 == 0 {
			qual = "items"
			startIdx = 3
		}
		checkReadScopeParity(t, db, rows, genPredicates(rng), i%2 == 0, qual, startIdx)
	}
}

func FuzzReadScopeSQLMatchesEvents(f *testing.F) {
	f.Add(uint64(1), uint64(2), true, false)
	f.Add(uint64(42), uint64(99), false, true)
	f.Add(uint64(20261219), uint64(7), true, true)
	f.Fuzz(func(t *testing.T, s1, s2 uint64, camel, qualified bool) {
		db, rows := setupPropReadScopeDB(t)
		rng := rand.New(rand.NewPCG(s1, s2))
		qual, startIdx := "", 1
		if qualified {
			qual, startIdx = "items", 2
		}
		checkReadScopeParity(t, db, rows, genPredicates(rng), camel, qual, startIdx)
	})
}

type intRelEntryFixture struct {
	db       *sql.DB
	reg      stubRegistry
	parents  *CrudHandler
	children *CrudHandler
	notes    *CrudHandler
	rel      entity.Relation
}

func setupIntRelEntryFixture(t *testing.T, pred entity.RowPredicate) intRelEntryFixture {
	t.Helper()
	db := sqltest.OpenMemory(t)
	for _, stmt := range []string{
		`CREATE TABLE parents (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT)`,
		`CREATE TABLE children (id TEXT PRIMARY KEY, parent_id INTEGER, title TEXT)`,
		`CREATE TABLE notes (id TEXT PRIMARY KEY, child_id TEXT, body TEXT)`,
		`INSERT INTO parents (id, name) VALUES (1, 'p1'), (2, 'p2')`,
		`INSERT INTO children (id, parent_id, title) VALUES ('c1', 1, 'secret'), ('c2', 2, 'visible')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	inc := schema.Field{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement}
	rel := entity.Relation{Name: "children", Type: entity.RelHasMany, Entity: "children", ForeignKey: []string{"parent_id"}}
	parentEnt := entity.Define("parents", entity.EntityConfig{
		Fields:    []schema.Field{inc, {Name: "name", Type: schema.String}},
		Relations: []entity.Relation{rel},
		Exposure:  &entity.ExposureConfig{Public: true},
	}.WithTimestamps(false))
	childEnt := entity.Define("children", entity.EntityConfig{
		Fields: []schema.Field{
			{Name: "id", Type: schema.String},
			{Name: "parent_id", Type: schema.Relation, To: "parents"},
			{Name: "title", Type: schema.String},
		},
		Exposure: &entity.ExposureConfig{
			Public:    true,
			ReadScope: &entity.ReadScopeConfig{Filter: []entity.RowPredicate{pred}},
		},
	}.WithTimestamps(false))
	noteEnt := entity.Define("notes", entity.EntityConfig{
		Fields: []schema.Field{
			{Name: "id", Type: schema.String},
			{Name: "child_id", Type: schema.Relation, To: "children"},
			{Name: "body", Type: schema.String},
		},
		Exposure: &entity.ExposureConfig{Public: true},
	}.WithTimestamps(false))
	reg := stubRegistry{byName: map[string]*entity.Entity{"parents": parentEnt, "children": childEnt, "notes": noteEnt}}
	ph, ch, nh := NewCrudHandler(parentEnt, db), NewCrudHandler(childEnt, db), NewCrudHandler(noteEnt, db)
	ph.Registry, ch.Registry, nh.Registry = reg, reg, reg
	return intRelEntryFixture{db: db, reg: reg, parents: ph, children: ch, notes: nh, rel: rel}
}

func decodeListData(t *testing.T, h http.HandlerFunc, target string) []map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, target, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d: %s", target, rec.Code, rec.Body.String())
	}
	var env struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	return env.Data
}

func countIncludedChildren(rows []map[string]any) int {
	total := 0
	for _, r := range rows {
		if kids, ok := r["children"].([]any); ok {
			total += len(kids)
		}
	}
	return total
}

func assertIntRelBelongsToWrite(t *testing.T, nh *CrudHandler, childID string, wantStatus int) {
	t.Helper()
	body := `{"id":"n-` + childID + `","childId":"` + childID + `","body":"hi"}`
	req := httptest.NewRequest(http.MethodPost, "/notes", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	nh.Create()(rec, req)
	if rec.Code != wantStatus {
		t.Fatalf("POST /notes child=%s = %d (%s), want %d", childID, rec.Code, rec.Body.String(), wantStatus)
	}
}

func assertEagerChildrenCounts(t *testing.T, fx intRelEntryFixture, wantP1, wantP2 int) {
	t.Helper()
	loaded, err := EagerLoad(context.Background(), fx.db, fx.parents.Entity, []entity.Relation{fx.rel}, []string{"1", "2"}, fx.reg)
	if err != nil {
		t.Fatal(err)
	}
	if k1, _ := loaded["1"]["children"].([]map[string]any); len(k1) != wantP1 {
		t.Fatalf("EagerLoad[1] returned %d rows, want %d", len(k1), wantP1)
	}
	if k2, _ := loaded["2"]["children"].([]map[string]any); len(k2) != wantP2 {
		t.Fatalf("EagerLoad[2] returned %d rows, want %d", len(k2), wantP2)
	}
}

func checkMalformedIntRelAllEntries(t *testing.T) {
	fx := setupIntRelEntryFixture(t, entity.RowPredicate{Field: "parent_id", Op: "neq", Value: "not-an-int"})
	if got := decodeListData(t, fx.children.List(), "/children"); len(got) != 0 {
		t.Fatalf("GET /children exposed %d rows, want 0", len(got))
	}
	if fx.children.readScopeAllowsRecord(map[string]any{"parent_id": int64(1)}) {
		t.Fatal("_events admitted row under malformed int Relation predicate")
	}
	if got := countIncludedChildren(decodeListData(t, fx.parents.List(), "/parents?include=children")); got != 0 {
		t.Fatalf("?include=children exposed %d rows, want 0", got)
	}
	assertEagerChildrenCounts(t, fx, 0, 0)
	if got := decodeListData(t, fx.parents.List(), "/parents?children.title=secret"); len(got) != 0 {
		t.Fatalf("nested filter revealed %d rows, want 0", len(got))
	}
	assertIntRelBelongsToWrite(t, fx.notes, "c1", http.StatusNotFound)
}

func checkValidIntRelAllEntries(t *testing.T) {
	fx := setupIntRelEntryFixture(t, entity.RowPredicate{Field: "parent_id", Op: "neq", Value: "01"})
	if got := decodeListData(t, fx.children.List(), "/children"); len(got) != 1 || got[0]["id"] != "c2" {
		t.Fatalf("GET /children = %v, want only c2", got)
	}
	if fx.children.readScopeAllowsRecord(map[string]any{"parent_id": int64(1)}) || !fx.children.readScopeAllowsRecord(map[string]any{"parent_id": int64(2)}) {
		t.Fatal("_events disagreed with neq 01")
	}
	if got := countIncludedChildren(decodeListData(t, fx.parents.List(), "/parents?include=children")); got != 1 {
		t.Fatalf("?include=children returned %d rows, want 1", got)
	}
	assertEagerChildrenCounts(t, fx, 0, 1)
	if got := decodeListData(t, fx.parents.List(), "/parents?children.title=secret"); len(got) != 0 {
		t.Fatalf("nested filter secret revealed %d rows, want 0", len(got))
	}
	if got := decodeListData(t, fx.parents.List(), "/parents?children.title=visible"); len(got) != 1 {
		t.Fatalf("nested filter visible returned %d rows, want 1", len(got))
	}
	assertIntRelBelongsToWrite(t, fx.notes, "c1", http.StatusNotFound)
	assertIntRelBelongsToWrite(t, fx.notes, "c2", http.StatusCreated)
}

func TestReadScopeIntRelationConsistentAcrossAllEntryPoints(t *testing.T) {
	t.Run("malformed predicate fails closed everywhere", checkMalformedIntRelAllEntries)
	t.Run("valid neq 01 hides parent 1 and admits parent 2 everywhere", checkValidIntRelAllEntries)
}
