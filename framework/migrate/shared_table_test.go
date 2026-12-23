package migrate_test

import (
	"database/sql"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

// The live diff listed a table once per entity on it, and the Postgres
// catalog queries then returned its key and foreign key columns once per
// listing: "change primary key (id, id) → (id)" on a database in sync.
func TestEntitiesSharingATableDiffClean(t *testing.T) {
	shared := func(name string) *entity.Entity {
		return entity.Define(name, entity.EntityConfig{
			Table:      "shr",
			Fields:     []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "up_id", Type: schema.String}},
			PrimaryKey: []string{"id"},
			Relations:  []entity.Relation{entity.BelongsTo("up", "shu", "up_id")},
		}.WithTimestamps(false))
	}
	parent := entity.Define("shu", entity.EntityConfig{
		Table:      "shu",
		Fields:     []schema.Field{{Name: "id", Type: schema.String, Required: true}},
		PrimaryKey: []string{"id"},
	}.WithTimestamps(false))
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		checkConverges(t, db, fkReg{parent, shared("active_rows"), shared("old_rows")})
	})
}

// Each entity on a table is compared with it on its own, so a column, index
// or foreign key that both gained was in the change set twice, and so was the
// drop of a column that neither declares any more. The second statement failed.
func TestEntitiesSharingATableChangeItOnce(t *testing.T) {
	sharing := func(name string, columns ...string) *entity.Entity {
		cfg := entity.EntityConfig{
			Table:      "shb",
			Fields:     []schema.Field{{Name: "id", Type: schema.String, Required: true}},
			PrimaryKey: []string{"id"},
		}.WithTimestamps(false)
		for _, column := range columns {
			cfg.Fields = append(cfg.Fields, schema.Field{Name: column, Type: schema.String})
			if column == "up_id" {
				cfg.Relations = []entity.Relation{entity.BelongsTo("up", "shu", column)}
			}
			if column == "state" {
				cfg.Indices = []entity.Index{{Columns: []string{column}, Unique: true}}
			}
		}
		return entity.Define(name, cfg)
	}
	parent := entity.Define("shu", entity.EntityConfig{
		Table:      "shu",
		Fields:     []schema.Field{{Name: "id", Type: schema.String, Required: true}},
		PrimaryKey: []string{"id"},
	}.WithTimestamps(false))
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		was := fkReg{parent, sharing("open_rows", "note"), sharing("shut_rows", "note")}
		for _, columns := range [][]string{{"note", "state"}, {"note", "state", "up_id"}, {"state", "up_id"}} {
			checkConverges(t, db, was)
			was = fkReg{parent, sharing("open_rows", columns...), sharing("shut_rows", columns...)}
			applyDiff(t, db, was)
			checkConverges(t, db, was)
		}
	})
}
