package crud

import (
	"context"
	"database/sql"
	"encoding/json"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

type propRow struct {
	id         string
	status     any
	rankScore  any
	isPrivate  any
	priceTotal any
}

func (r propRow) asMap(camel bool) map[string]any {
	if camel {
		return map[string]any{
			"id":         r.id,
			"status":     r.status,
			"rankScore":  r.rankScore,
			"isPrivate":  r.isPrivate,
			"priceTotal": r.priceTotal,
		}
	}
	return map[string]any{
		"id":          r.id,
		"status":      r.status,
		"rank_score":  r.rankScore,
		"is_private":  r.isPrivate,
		"price_total": r.priceTotal,
	}
}

func propReadScopeRows() []propRow {
	return []propRow{
		{"r1", "published", int64(0), false, 0.0},
		{"r2", "draft", int64(5), true, 1.5},
		{"r3", "archived", int64(-3), false, 10.25},
		{"r4", "", int64(42), true, 2.0},
		{"r5", nil, int64(5), true, 1.5},
		{"r6", "published", nil, false, 1.5},
		{"r7", "published", int64(5), nil, 1.5},
		{"r8", "published", int64(5), true, nil},
		{"r9", nil, nil, nil, nil},
	}
}

func setupPropReadScopeDB(t *testing.T) (*sql.DB, []propRow) {
	t.Helper()
	db := sqltest.OpenMemory(t)
	ddl := `CREATE TABLE items (id TEXT PRIMARY KEY, status TEXT, rank_score INTEGER, is_private INTEGER, price_total REAL)`
	if _, err := db.Exec(ddl); err != nil {
		t.Fatal(err)
	}
	rows := propReadScopeRows()
	for _, r := range rows {
		if _, err := db.Exec(
			`INSERT INTO items (id, status, rank_score, is_private, price_total) VALUES (?, ?, ?, ?, ?)`,
			r.id, r.status, r.rankScore, r.isPrivate, r.priceTotal,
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
		{Name: "is_private", Type: schema.Bool},
		{Name: "price_total", Type: schema.Decimal},
	}
}

func propFieldPool(field string) []string {
	switch field {
	case "status":
		return []string{"published", "draft", "archived", "", "other"}
	case "rank_score":
		return []string{"0", "5", "-3", "42", "99", "+5", "05"}
	case "is_private":
		return []string{"true", "false", "1", "0", "t", "f"}
	default:
		return []string{"0", "1.5", "1.50", "10.25", "2.00", "7.75"}
	}
}

func genPredicate(rng *rand.Rand) entity.RowPredicate {
	fields := []string{"status", "rank_score", "is_private", "price_total"}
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

func queryReadScopeIDs(t *testing.T, db *sql.DB, ch *CrudHandler) []string {
	t.Helper()
	qb := query.Select("id").From("items")
	preds := readScopeFilters(context.Background(), ch.Entity)
	applyReadScopeWhere(func(s string, args ...any) { qb.Where(s, args...) }, preds)
	sqlText, args := qb.Build()
	res, err := db.Query(sqlText, args...)
	if err != nil {
		t.Fatalf("query %q args=%v: %v", sqlText, args, err)
	}
	defer res.Close()
	var ids []string
	for res.Next() {
		var id string
		if err := res.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := res.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(ids)
	return ids
}

func roundTripJSONMap(t *testing.T, m map[string]any) map[string]any {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func checkReadScopeParity(t *testing.T, db *sql.DB, rows []propRow, preds []entity.RowPredicate, camel bool) {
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

	sqlIDs := queryReadScopeIDs(t, db, ch)
	var directIDs, jsonIDs []string
	for _, r := range rows {
		m := r.asMap(camel)
		if ch.readScopeAllowsRecord(m) {
			directIDs = append(directIDs, r.id)
		}
		if ch.readScopeAllowsRecord(roundTripJSONMap(t, m)) {
			jsonIDs = append(jsonIDs, r.id)
		}
	}
	if !slices.Equal(sqlIDs, directIDs) {
		t.Fatalf("SQL vs _events mismatch for preds=%+v camel=%v: sql=%v direct=%v", preds, camel, sqlIDs, directIDs)
	}
	if !slices.Equal(sqlIDs, jsonIDs) {
		t.Fatalf("SQL vs JSON-roundtrip _events mismatch for preds=%+v camel=%v: sql=%v json=%v", preds, camel, sqlIDs, jsonIDs)
	}
	if slices.Contains(sqlIDs, "r9") {
		t.Fatalf("all-NULL row r9 passed non-empty ReadScope %+v", preds)
	}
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

func TestPropertyReadScopeSQLMatchesEvents(t *testing.T) {
	db, rows := setupPropReadScopeDB(t)
	rng := rand.New(rand.NewPCG(20261219, 1))
	for i := range 300 {
		checkReadScopeParity(t, db, rows, genPredicates(rng), i%2 == 0)
	}
}

func FuzzReadScopeSQLMatchesEvents(f *testing.F) {
	f.Add(uint64(1), uint64(2), true)
	f.Add(uint64(42), uint64(99), false)
	f.Add(uint64(20261219), uint64(7), true)
	f.Fuzz(func(t *testing.T, s1, s2 uint64, camel bool) {
		db, rows := setupPropReadScopeDB(t)
		rng := rand.New(rand.NewPCG(s1, s2))
		checkReadScopeParity(t, db, rows, genPredicates(rng), camel)
	})
}
