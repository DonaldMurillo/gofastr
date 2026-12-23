package migrate_test

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

func circleEntity(table, key, other, col string) *entity.Entity {
	ent := relatedTo(codeEntity(table, key), entity.BelongsTo("other", other, col))
	ent.Config.Fields = append(ent.Config.Fields, schema.Field{Name: col, Type: schema.String})
	return ent
}

// pair is alphas and betas, each referencing the other, on the keys given.
func pair(a, b, bCol string) fkReg {
	return fkReg{circleEntity("alphas", a, "betas", "beta"), circleEntity("betas", b, "alphas", bCol)}
}

// In a circle one table comes before the one it references. It then added
// its foreign key onto the new key before that key was there.
func TestDiffChangesAKeyInACircle(t *testing.T) {
	const d = migrate.DialectPostgres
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

// The key change and the closing of the circle each added the new table's
// foreign key. Boot adds none to the table that was there.
func TestBootClosesACircleOntoAChangedKeyOnce(t *testing.T) {
	const d = migrate.DialectPostgres
	before, both := pair("id", "id", "alpha"), pair("code", "code", "alpha")
	for i, want := range []string{"betas FOREIGN KEY (alpha) REFERENCES alphas(code)", "alphas FOREIGN KEY (beta) REFERENCES betas(code)"} {
		t.Run(before[i].GetTable()+" was there", func(t *testing.T) {
			db := testdb.Open(t, d)
			bootPlan(t, db, "one table", relatedTo(before[i]))
			bootPlan(t, db, "both tables", both...)
			if got := keyDefs(t, db, d); got != want {
				t.Errorf("foreign keys = %q, want %q", got, want)
			}
		})
	}
}

// A project turns to generated files after boot made its tables.
func TestFirstFileOverBootsCircleAddsNoSecondKey(t *testing.T) {
	const d = migrate.DialectPostgres
	db := testdb.Open(t, d)
	both := pair("id", "id", "alpha")
	bootPlan(t, db, "boot", both...)
	want := keyDefs(t, db, d)
	made := genChain(t, db, d, migrate.Plan{Registry: both})
	if got := keyDefs(t, db, d); got != want {
		t.Errorf("foreign keys = %q, want %q", got, want)
	}
	genDown(t, db, d, made)
	if got := keyDefs(t, db, d); got != "" {
		t.Errorf("Down left %q", got)
	}
}

// One diff gave the table its key, and only the next offered the foreign key.
func TestDiffAddsAForeignKeyOntoATableThatHadNoKey(t *testing.T) {
	const d = migrate.DialectPostgres
	db := testdb.Open(t, d)
	fkExec(t, db, "CREATE TABLE posts (id TEXT, code TEXT)")
	bootPlan(t, db, "links", linkEntity("links", "post_id", false))
	reg := fkReg{linkEntity("links", "post_id", true), codeEntity("posts", "id")}
	applyDiff(t, db, reg)
	if got, want := keyDefs(t, db, d), "links FOREIGN KEY (post_id) REFERENCES posts(id)"; got != want {
		t.Errorf("foreign keys = %q, want %q", got, want)
	}
	wantConverged(t, db, reg...)
}

// A table without a primary key has no foreign keys onto it to put back.
func TestDiffClosesACircleOntoATableThatHadNoKey(t *testing.T) {
	const d = migrate.DialectPostgres
	for name, bare := range map[string]string{"alphas": "betas", "betas": "alphas"} {
		t.Run(name+" had no key", func(t *testing.T) {
			db := testdb.Open(t, d)
			fkExec(t, db, "CREATE TABLE "+name+" (id TEXT, code TEXT)")
			bootPlan(t, db, "the other", codeEntity(bare, "id"))
			both := pair("code", "code", "alpha")
			applyDiff(t, db, both)
			want := "alphas FOREIGN KEY (beta) REFERENCES betas(code)\nbetas FOREIGN KEY (alpha) REFERENCES alphas(code)"
			if got := keyDefs(t, db, d); got != want {
				t.Errorf("foreign keys = %q, want %q", got, want)
			}
			wantConverged(t, db, both...)
		})
	}
}
