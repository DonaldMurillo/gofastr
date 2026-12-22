package migrate_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

// A reader that names its source view with the default schema was created
// before it, on boot and in a generated file, and dropped after it.
func TestViewDependsOnTheDefaultSchema(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		schema := map[migrate.Dialect]string{migrate.DialectPostgres: "public.", migrate.DialectSQLite: "main."}[d]
		plan := func(dep, name string) migrate.Plan {
			return migrate.Plan{Views: []migrate.View{
				{Name: "a_reader", Select: "SELECT n FROM m_src", DependsOn: []string{dep}},
				{Name: "z_reader", Select: "SELECT n FROM m_src", DependsOn: []string{dep}},
				{Name: name, Select: "SELECT 1 AS n", Materialized: true},
			}}
		}
		for range 2 {
			if err := migrate.AutoMigratePlanContext(context.Background(), db, plan(schema+"m_src", "m_src")); err != nil {
				t.Fatalf("boot: %v", err)
			}
			readsView(t, db, "a_reader")
		}
		for _, p := range []migrate.Plan{plan(schema+"m_src", "m_src"), plan("m_src", schema+"m_src")} {
			next := inOrder(t, d, p, migrate.SchemaSnapshot{}, "1 AS n", "VIEW a_reader AS")
			inOrder(t, d, migrate.Plan{}, next, "EXISTS z_reader", "m_src")
		}
	})
}

// inOrder generates p against prev and fails unless its Up holds first
// before then.
func inOrder(t *testing.T, d migrate.Dialect, p migrate.Plan, prev migrate.SchemaSnapshot, first, then string) migrate.SchemaSnapshot {
	t.Helper()
	up, _, next, err := migrate.GeneratePlan(p, prev, d)
	if err != nil {
		t.Fatal(err)
	}
	if i, j := strings.Index(up, first), strings.Index(up, then); i < 0 || j < i {
		t.Errorf("want %q before %q in:\n%s", first, then, up)
	}
	return next
}
