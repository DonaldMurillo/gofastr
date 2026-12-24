package migrate_test

import (
	"database/sql"
	"slices"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

func slugEntity(table string, idx ...entity.Index) *entity.Entity {
	return entity.Define(table, entity.EntityConfig{
		Table:      table,
		Fields:     []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "slug", Type: schema.String}},
		PrimaryKey: []string{"id"},
		Indices:    idx,
	}.WithTimestamps(false))
}

func wantIndexOn(t *testing.T, db *sql.DB, d migrate.Dialect, table, when string) {
	t.Helper()
	if got := indexNames(t, db, d, table); !slices.Contains(got, "ux_slug") {
		t.Fatalf("%s: indexes on %s = %v, want ux_slug", when, table, got)
	}
}

// An index name belongs to one table at a time, and CREATE INDEX IF NOT
// EXISTS skips a name another table still holds. A generated file that moved
// a name created it before the old holder let go, so it ended with no index
// while the snapshot recorded one.
func TestIndexNameMovesBetweenTables(t *testing.T) {
	ux := entity.Index{Name: "ux_slug", Columns: []string{"slug"}, Unique: true}
	cases := map[string]struct{ before, after fkReg }{
		"to a replacement table": {fkReg{slugEntity("posts", ux)}, fkReg{slugEntity("articles", ux)}},
		"to an earlier table":    {fkReg{slugEntity("articles"), slugEntity("posts", ux)}, fkReg{slugEntity("articles", ux), slugEntity("posts")}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
				migs := genChain(t, db, d, migrate.Plan{Registry: c.before}, migrate.Plan{Registry: c.after})
				wantIndexOn(t, db, d, "articles", "after the move")
				genDown(t, db, d, migs)
				wantIndexOn(t, db, d, "posts", "after the rollback")
			})
		})
	}
}
