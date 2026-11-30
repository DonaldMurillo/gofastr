package migrate

import "testing"

func TestDialectLabel(t *testing.T) {
	for d, want := range map[Dialect]string{"": "all", DialectPostgres: "postgres", DialectSQLite: "sqlite3"} {
		if got := DialectLabel(d); got != want {
			t.Errorf("DialectLabel(%q) = %q, want %q", d, got, want)
		}
	}
}
