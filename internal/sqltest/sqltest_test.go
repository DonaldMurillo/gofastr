package sqltest

import (
	"database/sql"
	"slices"
	"testing"

	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func TestColumnReadsEveryRowInQueryOrder(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE t (v TEXT); INSERT INTO t VALUES ('b'), ('a'), ('c')`); err != nil {
		t.Fatal(err)
	}
	if got := Column(t, db, `SELECT v FROM t ORDER BY v DESC`); !slices.Equal(got, []string{"c", "b", "a"}) {
		t.Errorf("Column = %v, want [c b a]", got)
	}
	if got := Column(t, db, `SELECT v FROM t WHERE v = ?`, "a"); !slices.Equal(got, []string{"a"}) {
		t.Errorf("Column with an argument = %v, want [a]", got)
	}
	if got := Column(t, db, `SELECT v FROM t WHERE v = 'z'`); got != nil {
		t.Errorf("Column of no rows = %v, want nil", got)
	}
}
