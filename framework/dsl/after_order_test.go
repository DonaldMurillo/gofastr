package dsl

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

// TestDSLAfterEmitsOneOrderBy pins after()'s SQL to the shape crud's
// cursor path emits: the keyset predicate plus ONE ORDER BY on the
// cursor column. query.Cursor appended its own ORDER BY after order()'s,
// so the documented example order(id).after(…) ordered by id twice.
func TestDSLAfterEmitsOneOrderBy(t *testing.T) {
	reg := postsRegistry(t, nil)
	for _, q := range []string{
		`posts.where(status="published").order(id).after("p1024").limit(20)`,
		`posts.where(status="published").after("p1024").limit(20)`,
		`posts.order(id ASC).order(id).after("p1024")`,
	} {
		qb, err := BuildDSLQuery(reg, q)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		sqlStr, _ := qb.Build()
		if strings.Count(sqlStr, "ORDER BY") != 1 || strings.Count(sqlStr, "id ASC") != 1 || !strings.Contains(sqlStr, "id > $") {
			t.Fatalf("%s: sql = %s, want one ORDER BY id ASC and the keyset predicate", q, sqlStr)
		}
	}
}

// TestDSLAfterRefusesForeignOrder pins the refusal of an order() that
// sorts the rows by anything but the cursor column ascending. after()
// keysets on the cursor column, so order(seq).after(<id>) sorted by seq
// while cutting on id, and walking it skipped and repeated rows (the
// walk below served some rows twice and others never).
func TestDSLAfterRefusesForeignOrder(t *testing.T) {
	reg := postsRegistry(t, nil)
	for _, q := range []string{
		`posts.order(seq ASC).after("c").limit(2)`,
		`posts.order(id DESC).after("c").limit(2)`,
		`posts.order(-id).after("c").limit(2)`,
		`posts.order(id).order(seq).after("c")`,
	} {
		if _, err := BuildDSLQuery(reg, q); err == nil {
			t.Errorf("%s: accepted; after() pages on id ascending", q)
		}
	}

	// Walking after() the documented way serves every row exactly once.
	db := afterOrderDB(t)
	seen := map[string]int{}
	after := ""
	for page := 0; page < 10; page++ {
		ids := afterOrderPage(t, reg, db, after)
		for _, id := range ids {
			seen[id]++
			after = id
		}
		if len(ids) < 2 {
			break
		}
	}
	for _, id := range []string{"a", "b", "c", "d", "e", "f"} {
		if seen[id] != 1 {
			t.Errorf("row %q served %d times walking order(id).after(id); want once (seen=%v)", id, seen[id], seen)
		}
	}
}

func TestDSLDescendingOrderShorthand(t *testing.T) {
	reg := postsRegistry(t, nil)
	db := afterOrderDB(t)
	got := dslPageIDs(t, reg, db, `posts.where(status="x").order(-id).limit(2)`)
	if strings.Join(got, ",") != "f,e" {
		t.Fatalf("order(-id).limit(2) returned %v, want [f e]", got)
	}
	for _, q := range []string{"posts.order(--id)", "posts.order(-id ASC)", "posts.order(-)"} {
		if _, err := ParseDSL(q); err == nil {
			t.Errorf("accepted invalid order in %s", q)
		}
	}
}

// afterOrderDB holds posts a to f, whose seq runs opposite to their id.
func afterOrderDB(t *testing.T) *sql.DB {
	t.Helper()
	db := sqltest.OpenMemory(t)
	if _, err := db.Exec(`CREATE TABLE posts (id TEXT PRIMARY KEY, status TEXT, seq INTEGER NOT NULL, created_at TEXT, updated_at TEXT)`); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"a", "b", "c", "d", "e", "f"} {
		if _, err := db.Exec(`INSERT INTO posts (id, status, seq) VALUES (?, 'x', ?)`, id, 6-i); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

// afterOrderPage runs posts.order(id).limit(2), after the given id when
// one is set, and returns the ids the page served in order.
func afterOrderPage(t *testing.T, reg dslRegistry, db *sql.DB, after string) []string {
	t.Helper()
	q := `posts.order(id).limit(2)`
	if after != "" {
		q = `posts.order(id).after("` + after + `").limit(2)`
	}
	return dslPageIDs(t, reg, db, q)
}

func dslPageIDs(t *testing.T, reg dslRegistry, db *sql.DB, q string) []string {
	t.Helper()
	qb, err := BuildDSLQuery(reg, q)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	sqlStr, args := qb.Build()
	rows, err := db.QueryContext(context.Background(), "SELECT id FROM ("+sqlStr+")", args...)
	if err != nil {
		t.Fatalf("query %s: %v", sqlStr, err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return ids
}
