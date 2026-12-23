package migrate_test

import (
	"database/sql"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

// bothWays declares its link to parent as a Relation field and as a belongs_to.
func bothWays(table, parent, link string) *entity.Entity {
	cfg := keyedOn(table, "id", schema.Field{Name: link, Type: schema.Relation, To: parent})
	cfg.Relations = []entity.Relation{entity.BelongsTo("parent", parent, link)}
	return entity.Define(table, cfg)
}

// A column that is a Relation field and has a belongs_to of its own counts as
// two relations, and each one brought the same automatic index: a generated
// file created it twice, and on SQLite the diff that renames the column
// failed with "index idx_replies_link already exists".
func TestRelationDeclaredBothWaysHasOneIndex(t *testing.T) {
	posts, before, after := codeEntity("posts", "id"), bothWays("replies", "posts", "post_id"), bothWays("replies", "posts", "link")
	after.Config.Renames = map[string]string{"post_id": "link"}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		up, _, _, err := migrate.GenerateMigration(fkReg{posts, before}, migrate.SchemaSnapshot{}, d)
		if n := strings.Count(up, "CREATE INDEX"); err != nil || n != 1 {
			t.Errorf("the file creates %d indexes, %v; want 1:\n%s", n, err, up)
		}
		applyDiff(t, db, fkReg{posts, before})
		changes := applyDiff(t, db, fkReg{posts, after})
		if len(changes) != 2 {
			t.Errorf("changes = %+v, want the column and its index renamed once", changes)
		}
		wantConverged(t, db, posts, after)
		revert(t, db, changes)
		if got := indexNames(t, db, d, "replies"); !slices.Equal(got, []string{"idx_replies_post_id"}) {
			t.Errorf("indexes after the Down = %v", got)
		}
	})
}

// An older release recorded the index twice.
func TestSnapshotWithARepeatedIndexGeneratesNothing(t *testing.T) {
	reg := fkReg{codeEntity("posts", "id"), bothWays("replies", "posts", "post_id"), bothWays("likes", "replies", "reply_id")}
	for _, d := range []migrate.Dialect{migrate.DialectSQLite, migrate.DialectPostgres} {
		fresh, old := migrate.SnapshotFromRegistry(reg, d), migrate.SnapshotFromRegistry(reg, d)
		for table, ddls := range old.Indices {
			old.Indices[table] = append(ddls, ddls...)
		}
		if up, _, _, err := migrate.GenerateMigration(reg, old, d); err != nil || up != "" {
			t.Errorf("%s: up = %q, %v; want nothing", d, up, err)
		}
		want, _, _, _ := migrate.GenerateMigration(reg[:2], fresh, d)
		if up, _, _, err := migrate.GenerateMigration(reg[:2], old, d); err != nil || up != want {
			t.Errorf("%s: dropping likes = %q, %v; want %q", d, up, err, want)
		}
	}
}
