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

// Of two views with one name and different definitions, boot created one and
// left the other out.
func TestTwoViewsWithOneNameAreRefused(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		p := migrate.Plan{Views: []migrate.View{
			{Name: "open_orders", Select: "SELECT 1 AS n"},
			{Name: "Open_Orders", Select: "SELECT 2 AS n"},
		}}
		_, _, _, generated := migrate.GeneratePlan(p, migrate.SchemaSnapshot{}, d)
		for path, err := range map[string]error{"boot": migrate.AutoMigratePlanContext(context.Background(), db, p), "generate": generated} {
			if err == nil || !strings.Contains(err.Error(), `view "Open_Orders"`) {
				t.Errorf("%s = %v, want a refusal that names the view", path, err)
			}
		}
	})
}

// repeatedView declares one view twice, each time with half of its
// DependsOn; both sources sort after it.
func repeatedView() migrate.Plan {
	const read = "SELECT x.n FROM y_src x, z_src"
	return migrate.Plan{Views: []migrate.View{
		{Name: "open_orders", Select: read, DependsOn: []string{"y_src"}},
		{Name: "Open_Orders", Select: read, DependsOn: []string{"z_src"}},
		{Name: "y_src", Select: "SELECT 1 AS n"},
		{Name: "z_src", Select: "SELECT 2 AS n"},
	}}
}

func TestOneViewDeclaredTwiceIsKept(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		for range 2 {
			if err := migrate.AutoMigratePlanContext(context.Background(), db, repeatedView()); err != nil {
				t.Fatalf("boot: %v", err)
			}
			readsView(t, db, "open_orders")
		}
	})
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		migs := genChain(t, db, d, repeatedView(), repeatedView())
		readsView(t, db, "open_orders")
		if len(migs) != 1 || strings.Contains(migs[0].Up, "Open_Orders") {
			t.Errorf("want one migration that creates open_orders, got:\n%+v", migs)
		}
		// Snapshots written before the two were folded hold both spellings.
		up, _, _, err := migrate.GeneratePlan(repeatedView(), migrate.SnapshotFromPlan(repeatedView(), d), d)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(up); err != nil {
			t.Fatalf("%v in:\n%s", err, up)
		}
		readsView(t, db, "open_orders")
	})
}
