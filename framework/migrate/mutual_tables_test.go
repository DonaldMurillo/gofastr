package migrate_test

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

// refsTo is a table holding one column per parent, <parent>_id, each a
// belongs_to on it.
func refsTo(table string, parents ...string) *entity.Entity {
	cfg := keyedOn(table, "id")
	for _, p := range parents {
		cfg.Fields = append(cfg.Fields, schema.Field{Name: p + "_id", Type: schema.Relation, To: p})
		cfg.Relations = append(cfg.Relations, entity.BelongsTo(p, p, p+"_id"))
	}
	return entity.Define(table, cfg)
}

func tagged(ent *entity.Entity, target string) *entity.Entity {
	return relatedTo(ent, append(ent.Config.Relations, entity.ManyToMany("linked", target, "links", "left_id", "right_id"))...)
}

// newTables are plans whose tables, all new, form a cycle, with the foreign
// keys each leaves behind.
var newTables = map[string]struct {
	want []string
	reg  fkReg
}{
	"each other": {[]string{"aa bb", "bb aa"}, fkReg{refsTo("aa", "bb"), refsTo("bb", "aa")}},
	"three in a ring": {[]string{"aa bb", "bb cc", "cc aa"},
		fkReg{refsTo("aa", "bb"), refsTo("bb", "cc"), refsTo("cc", "aa")}},
	"itself": {[]string{"aa aa"}, fkReg{refsTo("aa", "aa")}},
	"itself and each other": {[]string{"aa aa", "aa bb", "bb aa"},
		fkReg{refsTo("aa", "aa", "bb"), refsTo("bb", "aa")}},
	"with a pivot": {[]string{"aa bb", "bb aa", "links left aa", "links right bb"},
		fkReg{tagged(refsTo("aa", "bb"), "bb"), refsTo("bb", "aa")}},
}

// wantKeys spells "child parent" and "links side parent" as keyDefs does.
func wantKeys(keys ...string) string {
	var out []string
	for _, k := range keys {
		words := strings.Fields(k)
		line := words[0] + " FOREIGN KEY (" + words[1] + "_id) REFERENCES " + words[len(words)-1] + "(id)"
		if len(words) == 3 {
			line += " ON DELETE CASCADE"
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// Postgres refuses a foreign key onto a table that does not exist yet, so two
// new tables that relate to each other could not be created at all (42P01).
func TestGeneratedFileCreatesTablesThatRelateToEachOther(t *testing.T) {
	cases := map[string]relationCase{}
	for name, c := range newTables {
		cases[name] = relationCase{wantKeys(c.want...), []fkReg{c.reg}}
	}
	kept := refsTo("kept")
	pair := newTables["each other"]
	cases["beside a table of their own"] = relationCase{wantKeys(pair.want...), []fkReg{{kept}, append(fkReg{kept}, pair.reg...)}}
	cases["one is there already"] = relationCase{wantKeys(pair.want...), []fkReg{{refsTo("aa")}, pair.reg}}
	cases["the other is there already"] = relationCase{wantKeys(pair.want...), []fkReg{{refsTo("bb")}, pair.reg}}
	for _, d := range []migrate.Dialect{migrate.DialectSQLite, migrate.DialectPostgres} {
		checkRelations(t, d, cases)
	}
}

func TestDroppedTablesThatRelateToEachOther(t *testing.T) {
	kept := refsTo("kept")
	for name, c := range newTables {
		testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
			migs := genChain(t, db, d, migrate.Plan{Registry: append(fkReg{kept}, c.reg...)}, migrate.Plan{Registry: fkReg{kept}})
			if got := keyDefs(t, db, d); got != "" {
				t.Errorf("%s: foreign keys after the drop:\n%s", name, got)
			}
			genDown(t, db, d, migs)
			if got := keyDefs(t, db, d); got != wantKeys(c.want...) {
				t.Errorf("%s: foreign keys after the Down:\n%s\nwant:\n%s", name, got, wantKeys(c.want...))
			}
		})
	}
}

func TestBootCreatesTablesThatRelateToEachOther(t *testing.T) {
	for name, c := range newTables {
		t.Run(name, func(t *testing.T) {
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
				bootPlan(t, db, "1", c.reg...)
				if got := keyDefs(t, db, d); got != wantKeys(c.want...) {
					t.Errorf("foreign keys after boot:\n%s\nwant:\n%s", got, wantKeys(c.want...))
				}
				wantConverged(t, db, c.reg...)
			})
		})
	}
}

func TestDiffCreatesTablesThatRelateToEachOther(t *testing.T) {
	pair := newTables["each other"].reg
	for name, steps := range map[string][]fkReg{
		"both new":        {pair},
		"the first new":   {{refsTo("bb")}, pair},
		"the second new":  {{refsTo("aa")}, pair},
		"first and third": {{refsTo("bb")}, newTables["three in a ring"].reg},
	} {
		t.Run(name, func(t *testing.T) {
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
				for _, reg := range steps {
					if _, err := migrate.ApplySchemaDiffWithOptions(t.Context(), db, liveDiff(t, db, reg...), migrate.ApplyOptions{AllowDestructive: true}); err != nil {
						t.Fatalf("apply the diff: %v", err)
					}
				}
				wantConverged(t, db, steps[len(steps)-1]...)
			})
		})
	}
}
