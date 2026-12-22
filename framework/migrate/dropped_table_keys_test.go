package migrate_test

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

// A table the file drops still held its foreign keys while the kept tables
// changed, so Postgres refused to drop the key, column or index they
// referenced (2BP01).
func TestDroppedTableLetsGoOfItsParents(t *testing.T) {
	const d = migrate.DialectPostgres
	code := schema.Field{Name: "code", Type: schema.String, Required: true}
	ux := entity.Index{Name: "ux_code", Columns: []string{"code"}, Unique: true}
	table := func(name, key string, idx ...entity.Index) *entity.Entity {
		cfg := keyedOn(name, "id", code)
		cfg.PrimaryKey, cfg.Indices = []string{key}, idx
		return entity.Define(name, cfg)
	}
	comments := keyedOn("comments", "id", schema.Field{Name: "post_id", Type: schema.String})
	comments.Relations = []entity.Relation{entity.BelongsTo("post", "posts", "post_id")}
	child := entity.Define("comments", comments)
	cases := map[string][]fkReg{
		"parent's key changes": {{table("posts", "id"), child}, {table("posts", "code")}},
		"index name moves from a dropped parent": {
			{table("posts", "id", ux)},
			{table("posts", "code", ux), child},
			{table("articles", "id", ux)},
		},
		"index name moves from a kept parent": {
			{table("posts", "id", ux)},
			{table("posts", "code", ux), child},
			{table("posts", "code"), table("articles", "id", ux)},
		},
	}
	for name, steps := range cases {
		t.Run(name, func(t *testing.T) {
			db := testdb.Open(t, d)
			plans := make([]migrate.Plan, len(steps))
			for i, reg := range steps {
				plans[i] = migrate.Plan{Registry: reg}
			}
			migs := genChain(t, db, d, plans...)
			genDown(t, db, d, migs)
			fkExec(t, db, "INSERT INTO posts (id, code) VALUES ('p', 'p')",
				"INSERT INTO comments (id, post_id) VALUES ('c', 'p')")
			if _, err := db.Exec("INSERT INTO comments (id, post_id) VALUES ('c2', 'nowhere')"); err == nil {
				t.Error("comments accepted a post_id naming no post after the Down")
			}
		})
	}
}
