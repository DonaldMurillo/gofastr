package migrate_test

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

// The new foreign key of a parent whose key changes named column b while the
// child's own b was still to be renamed to c and its linked d to b. It was
// added at once, onto the old b, and went along to c, with no error.
func TestKeyChangeAwaitsRenameChain(t *testing.T) {
	const d = migrate.DialectPostgres
	chain := map[string]string{"b": "c", "d": "b"}
	child := func(plain, link string, renames map[string]string) *entity.Entity {
		ent := linkEntity("replies", link, true)
		ent.Config.Fields = append(ent.Config.Fields, schema.Field{Name: plain, Type: schema.String})
		ent.Config.Renames = renames
		return ent
	}
	self := func(key, plain, link string, renames map[string]string) *entity.Entity {
		ent := relatedTo(codeEntity("posts", key), entity.BelongsTo("up", "posts", link))
		ent.Config.Fields = append(ent.Config.Fields, schema.Field{Name: plain, Type: schema.String}, schema.Field{Name: link, Type: schema.String})
		ent.Config.Renames = renames
		return ent
	}
	cases := map[string]relationCase{
		"child": {"replies FOREIGN KEY (b) REFERENCES posts(code)", []fkReg{
			{codeEntity("posts", "id"), child("b", "d", nil)}, {codeEntity("posts", "code"), child("c", "b", chain)}}},
		"own rows": {"posts FOREIGN KEY (b) REFERENCES posts(code)", []fkReg{
			{self("id", "b", "d", nil)}, {self("code", "c", "b", chain)}}},
	}
	checkRelations(t, d, cases)
	for name, c := range cases {
		t.Run("diff "+name, func(t *testing.T) {
			db := testdb.Open(t, d)
			for _, reg := range c.steps {
				applyDiff(t, db, reg)
			}
			if got := keyDefs(t, db, d); got != c.want {
				t.Errorf("foreign keys = %q, want %q", got, c.want)
			}
			wantConverged(t, db, c.steps[1]...)
		})
	}
}
