package migrate_test

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

// In a circle one table comes before the one it references. It then added
// its foreign key onto the new key before that key was there.
func TestDiffChangesAKeyInACircle(t *testing.T) {
	const d = migrate.DialectPostgres
	link := func(table, key, other, col string) *entity.Entity {
		ent := relatedTo(codeEntity(table, key), entity.BelongsTo("other", other, col))
		ent.Config.Fields = append(ent.Config.Fields, schema.Field{Name: col, Type: schema.String})
		return ent
	}
	pair := func(a, b, bCol string) fkReg {
		return fkReg{link("alphas", a, "betas", "beta"), link("betas", b, "alphas", bCol)}
	}
	for name, c := range map[string]struct {
		from, to fkReg
		want     string
	}{
		"first table's key":       {pair("id", "id", "alpha"), pair("code", "id", "alpha"), "alphas FOREIGN KEY (beta) REFERENCES betas(id)\nbetas FOREIGN KEY (alpha) REFERENCES alphas(code)"},
		"second table's key":      {pair("id", "id", "alpha"), pair("id", "code", "alpha"), "alphas FOREIGN KEY (beta) REFERENCES betas(code)\nbetas FOREIGN KEY (alpha) REFERENCES alphas(id)"},
		"both keys":               {pair("id", "id", "alpha"), pair("code", "code", "alpha"), "alphas FOREIGN KEY (beta) REFERENCES betas(code)\nbetas FOREIGN KEY (alpha) REFERENCES alphas(code)"},
		"both keys, a new column": {pair("id", "id", "alpha"), pair("code", "code", "next"), "alphas FOREIGN KEY (beta) REFERENCES betas(code)\nbetas FOREIGN KEY (next) REFERENCES alphas(code)"},
	} {
		t.Run(name, func(t *testing.T) {
			db := testdb.Open(t, d)
			applyDiff(t, db, c.from)
			applyDiff(t, db, c.to)
			if got := keyDefs(t, db, d); got != c.want {
				t.Errorf("foreign keys = %q, want %q", got, c.want)
			}
			wantConverged(t, db, c.to...)
		})
	}
}
