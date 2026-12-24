package needs

import (
	"context"
	"database/sql"
	"slices"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

func TestBothDatabasesNameTheSameTables(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, pool *sql.DB, dialect migrate.Dialect) {
		execAll(t, pool,
			`CREATE TABLE a (id TEXT PRIMARY KEY, x TEXT)`,
			`CREATE TABLE b (id TEXT PRIMARY KEY, a_id TEXT)`,
			`CREATE INDEX b_by_a ON b (a_id)`,
			`CREATE VIEW v AS SELECT id, x FROM a`)
		c := &checker{ctx: context.Background(), app: &App{db: pool}, postgres: dialect == migrate.DialectPostgres}
		for stmt, want := range map[string]struct{ columns, tables []string }{
			`SELECT a.x, b.id AS bid FROM a JOIN b ON b.a_id = a.id WHERE a.id = $1`:   {[]string{"x", "bid"}, []string{"a", "b"}},
			`SELECT id FROM a UNION ALL SELECT id FROM b WHERE $1 = '1'`:               {[]string{"id"}, []string{"a", "b"}},
			`SELECT id FROM a WHERE EXISTS (SELECT 1 FROM b WHERE b.a_id = a.id)`:      {[]string{"id"}, []string{"a", "b"}},
			`SELECT a_id FROM b WHERE a_id = $1`:                                       {[]string{"a_id"}, []string{"b"}},
			`SELECT x FROM v WHERE id = $1`:                                            {[]string{"x"}, []string{"a"}},
			`SELECT count(*) AS n FROM b WHERE id = $2 AND a_id = $1`:                  {[]string{"n"}, []string{"b"}},
			`SELECT a_id FROM b WHERE a_id = $1 OR id = $2`:                            {[]string{"a_id"}, []string{"b"}},
			"SELECT x, '$101' AS \"$102\" FROM a -- $103\n WHERE /* $104\n */ id = $1": {[]string{"x", "$102"}, []string{"a"}},
			`SELECT 1 AS one`: {[]string{"one"}, nil},
		} {
			columns, tables, err := c.opens(stmt)
			if err != nil || !slices.Equal(columns, want.columns) || !slices.Equal(tables, want.tables) {
				t.Errorf("%s\n opens %v %v %v, want %v %v", stmt, columns, tables, err, want.columns, want.tables)
			}
		}
		refuses(t, c,
			`DELETE FROM a WHERE id = $1`,
			`UPDATE a SET x = 'y' RETURNING id`,
			`WITH gone AS (DELETE FROM a RETURNING id) SELECT id FROM gone`,
			`SELECT id FROM a; DELETE FROM a`,
			`SELECT 1) AS q; DELETE FROM a; SELECT * FROM (SELECT 1`,
			`SELECT id FROM a WHERE id = $101`,
			`SELECT id FROM nowhere`)
	})
}

func TestADollarQuotedStringHoldsNoPlaceholder(t *testing.T) {
	pool := testdb.Open(t, migrate.DialectPostgres)
	c := &checker{ctx: context.Background(), app: &App{db: pool}, postgres: true}
	columns, _, err := c.opens("SELECT $$cost\n$101$$ AS a, $q$it's $102$q$ AS b WHERE $1 = '1'")
	if err != nil || !slices.Equal(columns, []string{"a", "b"}) {
		t.Errorf("opens %v, %v, want a and b", columns, err)
	}
	execAll(t, pool, `CREATE TABLE p (part$tag$ TEXT)`)
	if _, _, err := c.opens(`SELECT part$tag$ AS a FROM p WHERE '' = $1 AND '' <> '$other$'`); err != nil {
		t.Errorf("a name with dollar signs hides the placeholder: %v", err)
	}
	refuses(t, c, `SELECT $$a$$ AS a WHERE $101 = '1'`)
}

func TestSQLiteRefusesATableItCannotName(t *testing.T) {
	pool := testdb.Open(t, migrate.DialectSQLite)
	c := &checker{ctx: context.Background(), app: &App{db: pool}}
	refuses(t, c, `SELECT name FROM sqlite_schema`, `SELECT value FROM json_each('[1]')`)
}

func execAll(t *testing.T, pool *sql.DB, stmts ...string) {
	t.Helper()
	for _, stmt := range stmts {
		if _, err := pool.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
}

func refuses(t *testing.T, c *checker, stmts ...string) {
	t.Helper()
	for _, stmt := range stmts {
		if columns, tables, err := c.opens(stmt); err == nil {
			t.Errorf("%s\n is accepted with %v %v", stmt, columns, tables)
		}
	}
}
