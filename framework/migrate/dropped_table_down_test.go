package migrate_test

import (
	"database/sql"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

func keyedOn(table, key string, more ...schema.Field) entity.EntityConfig {
	return entity.EntityConfig{
		Table:      table,
		Fields:     append([]schema.Field{{Name: key, Type: schema.String, Required: true}}, more...),
		PrimaryKey: []string{key},
	}.WithTimestamps(false)
}

// A dropped table's recorded CREATE TABLE names its parents' columns as they
// were before the migration. The Down ran it first, while a parent's key
// still had its new name, and Postgres refused the foreign key.
func TestDownRecreatesTableUnderRenamedParent(t *testing.T) {
	child := func(table, parent string) *entity.Entity {
		cfg := keyedOn(table, "id", schema.Field{Name: "up_id", Type: schema.String})
		cfg.Relations = []entity.Relation{entity.BelongsTo("up", parent, "up_id")}
		cfg.Indices = []entity.Index{{Name: "ix_up_" + table, Columns: []string{"up_id"}}}
		return entity.Define(table, cfg)
	}
	renamed := keyedOn("posts", "code")
	renamed.Renames = map[string]string{"id": "code"}
	before := fkReg{entity.Define("posts", keyedOn("posts", "id")), child("comments", "posts"), child("replies", "comments")}
	after := fkReg{entity.Define("posts", renamed)}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		migs := genChain(t, db, d, migrate.Plan{Registry: before}, migrate.Plan{Registry: after})
		genDown(t, db, d, migs)
		for _, table := range []string{"comments", "replies"} {
			if got := indexNames(t, db, d, table); len(got) != 1 {
				t.Errorf("indexes on %s after the Down = %v, want ix_up_%s", table, got, table)
			}
		}
		fkExec(t, db,
			"INSERT INTO posts (id) VALUES ('p')",
			"INSERT INTO comments (id, up_id) VALUES ('c', 'p')",
			"INSERT INTO replies (id, up_id) VALUES ('r', 'c')")
		if _, err := db.Exec("INSERT INTO comments (id, up_id) VALUES ('c2', 'nowhere')"); err == nil {
			t.Error("comments accepted an up_id naming no post after the Down")
		}
	})
}
