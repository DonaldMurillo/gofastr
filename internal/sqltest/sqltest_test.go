package sqltest

import (
	"slices"
	"testing"
)

func TestPositionalUsesFirstAppearance(t *testing.T) {
	db := OpenPositional(t)
	var first, second, repeated int
	if err := db.QueryRow("SELECT $2, $1, $2", 10, 20).Scan(&first, &second, &repeated); err != nil {
		t.Fatal(err)
	}
	if first != 10 || second != 20 || repeated != first {
		t.Fatalf("positional values = %d %d %d, want 10 20 10", first, second, repeated)
	}
}

func TestColumnReadsEveryRowInQueryOrder(t *testing.T) {
	db := OpenMemory(t)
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

// Each :memory: connection is its own database, so a second connection
// would see none of the first one's tables.
func TestOpenMemoryIsOneConnection(t *testing.T) {
	db := OpenMemory(t)
	if got := db.Stats().MaxOpenConnections; got != 1 {
		t.Fatalf("MaxOpenConnections = %d, want 1", got)
	}
	if _, err := db.Exec(`CREATE TABLE t (v TEXT)`); err != nil {
		t.Fatal(err)
	}
	if got := Column(t, db, `SELECT name FROM sqlite_master WHERE type = 'table'`); !slices.Equal(got, []string{"t"}) {
		t.Fatalf("tables = %v, want [t]", got)
	}
}
