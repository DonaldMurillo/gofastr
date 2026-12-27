package query

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

// A malformed name must fail the statement. Dropping its bad bytes instead
// would run the statement against whichever table or column is left.
func TestMalformedNamesNeverReachAnotherTableOrColumn(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { refusesMalformedNames(t, postsDB(t)) })
	t.Run("postgres", func(t *testing.T) {
		db := pgtest.DB(t)
		if _, err := db.Exec(`CREATE TABLE posts (id TEXT, tenant_id TEXT, status TEXT, name TEXT)`); err != nil {
			t.Fatal(err)
		}
		refusesMalformedNames(t, db)
	})
}

func refusesMalformedNames(t *testing.T, db *sql.DB) {
	t.Helper()
	if st, err := db.Prepare(first(Select("id").From("posts").Order("status", "ASC").Build())); err != nil {
		t.Fatalf("a well-formed statement must prepare: %v", err)
	} else {
		st.Close()
	}
	bad := func(name string) []string {
		return []string{name[:2] + "-" + name[2:], name + " ", " " + name, name + ";", "é" + name, name + "\x00", name + "'", name + "()"}
	}
	var stmts []string
	add := func(sql string, _ []any) { stmts = append(stmts, sql) }
	for _, table := range append(bad("posts"), "") {
		add(Select("id").From(table).Build())
		add(Select("posts.id").From("posts").Join(table, "1=1").Build())
		add(Select("posts.id").From("posts").LeftJoin(table, "1=1").Build())
		add(Count(table).Build())
		add(Insert(table).Columns("id").Values("z").Build())
		add(Insert(table).Build())
		add(Update(table).Set("status", "x").Build())
		add(Delete(table).Build())
	}
	for _, col := range append(bad("status"), "") {
		add(Select(col).From("posts").Build())
		add(Select("id", col).From("posts").Build())
		add(Select("id").From("posts").Order(col, "ASC").Build())
		add(Select("id").From("posts").OrderPinNulls(col, "DESC").Build())
		add(Select("id").From("posts").Cursor(col, "a", "forward").Build())
		add(Insert("posts").Columns(col).Values("z").Build())
		add(Insert("posts").Columns("id").Values("z").Returning(col).Build())
		add(Update("posts").Set(col, "x").Build())
		add(Update("posts").Set("status", "x").Returning(col).Build())
		add(Update("posts").Matching(col))
		add(Delete("posts").Returning(col).Build())
		add(Delete("posts").Matching(col))
	}
	for _, sql := range stmts {
		// Prepare compiles the statement, so an error here is the refusal and
		// not a missing argument.
		if st, err := db.Prepare(sql); err == nil {
			st.Close()
			t.Errorf("the database accepted a malformed name: %s", sql)
		}
		if !strings.Contains(sql, refusedIdent) {
			t.Errorf("no refusal token in: %s", sql)
		}
	}
}
