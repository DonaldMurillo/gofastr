package migrate_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

// spelledViews is a view and a reader that spells its DependsOn in another
// case; n is the column the source view selects.
func spelledViews(n string, materialized bool) migrate.Plan {
	return migrate.Plan{Views: []migrate.View{
		{Name: "active_orders", Select: "SELECT count(*) AS c FROM orders_enriched", DependsOn: []string{"Orders_Enriched"}},
		{Name: "orders_enriched", Select: "SELECT 1 AS " + n, Materialized: materialized},
	}}
}

// The engines fold a view's name, so DependsOn matches without case. Boot and
// a generated file created the reader first, and Postgres has no such view yet.
func TestViewDependsOnIgnoresCase(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		genDown(t, db, d, genChain(t, db, d, spelledViews("a", false)))
		for _, p := range []migrate.Plan{spelledViews("a", true), spelledViews("a", true), spelledViews("b", false)} {
			if err := migrate.AutoMigratePlanContext(context.Background(), db, p); err != nil {
				t.Fatalf("boot: %v", err)
			}
			readsView(t, db, "active_orders")
		}
	})
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		genDown(t, db, d, genChain(t, db, d, spelledViews("a", false), spelledViews("b", false)))
		readsView(t, db, "active_orders")
	})
}
