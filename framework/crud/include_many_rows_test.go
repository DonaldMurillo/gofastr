package crud

import (
	"database/sql"
	"strconv"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

// manyRows is more ids than one SQLite statement binds (32,766).
const manyRows = 33000

func seedNumbered(t *testing.T, db *sql.DB, insertSelect string, n int) {
	t.Helper()
	if _, err := db.Exec(`WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM seq WHERE i < ?) `+insertSelect, n); err != nil {
		t.Fatal(err)
	}
}

func relatedCount(row map[string]any, relation string) int {
	switch v := row[relation].(type) {
	case []map[string]any:
		return len(v)
	case map[string]any:
		if v != nil {
			return 1
		}
	}
	return 0
}

func assertRelated(t *testing.T, row map[string]any, want map[string]int) {
	t.Helper()
	for relation, n := range want {
		if got := relatedCount(row, relation); got != n {
			t.Errorf("%v has %d related %s, want %d", row["id"], got, relation, n)
		}
	}
}

// ListAll with no Limit reads every row, and the include reads for them all.
func TestListAllIncludesMoreRowsThanOneStatementBinds(t *testing.T) {
	ch, db, reg := covRelWorld(t)
	ch.Registry = reg
	seedNumbered(t, db, `INSERT INTO posts (id, title) SELECT printf('q%05d', i), 'bulk' FROM seq`, manyRows)
	seedRows(t, db, "posts", []map[string]any{{"id": "z1", "title": "last", "author_id": "u1"}})
	seedRows(t, db, "comments", []map[string]any{{"id": "c9", "post_id": "z1", "body": "late"}})
	seedRows(t, db, "post_tags", []map[string]any{{"post_id": "z1", "tag_id": "t1"}})

	rows, err := ch.ListAll(t.Context(), ListOptions{Includes: []string{"author", "comments", "profile", "tags"}})
	if err != nil {
		t.Fatalf("ListAll over %d rows with includes: %v", manyRows+3, err)
	}
	if len(rows) != manyRows+3 {
		t.Fatalf("got %d rows, want %d", len(rows), manyRows+3)
	}
	assertRelated(t, rows[0], map[string]int{"author": 1, "comments": 2, "profile": 1, "tags": 2})
	assertRelated(t, rows[2], map[string]int{"author": 0, "comments": 0, "profile": 0, "tags": 0})
	assertRelated(t, rows[len(rows)-1], map[string]int{"author": 1, "comments": 1, "profile": 0, "tags": 1})
}

// The parents' foreign keys are read, and then the rows they name.
func TestEagerLoadBindsManyParentsAndTargets(t *testing.T) {
	ch, db, reg := covRelWorld(t)
	seedNumbered(t, db, `INSERT INTO posts (id, title, author_id) SELECT 'q' || i, 'bulk', 'gone' || i FROM seq`, manyRows)
	ids := []string{"p1"}
	for i := range manyRows {
		ids = append(ids, "q"+strconv.Itoa(i+1))
	}
	ids = append(ids, "p2", "p1")

	got, err := EagerLoad(t.Context(), db, ch.Entity, ch.Entity.Config.Relations, ids, reg)
	if err != nil {
		t.Fatalf("EagerLoad of %d ids: %v", len(ids), err)
	}
	assertRelated(t, got["p1"], map[string]int{"author": 1, "comments": 2, "profile": 1, "tags": 2})
	assertRelated(t, got["p2"], map[string]int{"author": 1, "comments": 0, "profile": 0, "tags": 0})
	got["p1"]["author"].(map[string]any)["seen"] = true
	if got["p2"]["author"].(map[string]any)["seen"] != true {
		t.Error("two parents of one author were given two copies of the row")
	}
}

func TestEagerLoadBindsManyCompositeKeys(t *testing.T) {
	db := setupDB(t, `CREATE TABLE lines (id TEXT PRIMARY KEY, store TEXT, order_no TEXT)`)
	seedRows(t, db, "lines", []map[string]any{{"id": "a", "store": "s1", "order_no": "0"}, {"id": "b", "store": "s1", "order_no": "17499"}})
	lines := entity.Define("lines", entity.EntityConfig{
		Fields: []schema.Field{{Name: "store", Type: schema.String}, {Name: "order_no", Type: schema.String}},
	}.WithTimestamps(false))
	ent := entity.Define("orders", entity.EntityConfig{
		Fields:     []schema.Field{{Name: "store", Type: schema.String}, {Name: "no", Type: schema.String}},
		PrimaryKey: []string{"store", "no"},
		Relations:  []entity.Relation{{Type: entity.RelHasMany, Name: "lines", Entity: "lines", ForeignKey: []string{"store", "order_no"}}},
	}.WithTimestamps(false))
	var ids []string
	for i := range 17500 {
		ids = append(ids, entity.JoinKey([]string{"s1", strconv.Itoa(i)}))
	}

	got, err := EagerLoad(t.Context(), db, ent, ent.Config.Relations, ids, stubRegistry{byName: map[string]*entity.Entity{"orders": ent, "lines": lines}})
	if err != nil {
		t.Fatalf("EagerLoad of %d two-column keys: %v", len(ids), err)
	}
	for id, want := range map[string]int{ids[0]: 1, ids[1]: 0, ids[len(ids)-1]: 1} {
		assertRelated(t, got[id], map[string]int{"lines": want})
	}
}
