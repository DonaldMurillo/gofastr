package migrate_test

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

const indexWarning = "a declared unique index is not in force"

func areaCode(idx ...entity.Index) *entity.Entity {
	return ixEntity([]schema.Field{{Name: "area", Type: schema.String}, {Name: "code", Type: schema.String}}, idx...)
}

func liveDiff(t *testing.T, db *sql.DB, ents ...*entity.Entity) []migrate.SchemaChange {
	t.Helper()
	changes, err := migrate.DiffSchema(context.Background(), db, fkReg(ents))
	if err != nil {
		t.Fatalf("diff: %v", err)
	}
	return changes
}

// bootWarnings boots ents and returns the unique-index warnings it logged.
func bootWarnings(t *testing.T, db *sql.DB, step string, ents ...*entity.Entity) []string {
	t.Helper()
	return bootLogged(t, db, step, indexWarning, ents...)
}

func bootLogged(t *testing.T, db *sql.DB, step, message string, ents ...*entity.Entity) []string {
	t.Helper()
	logs := migrate.CaptureSlog(t)
	bootPlan(t, db, step, ents...)
	var out []string
	for line := range strings.Lines(logs.String()) {
		if strings.Contains(line, message) {
			out = append(out, line)
		}
	}
	return out
}

// changedIndexes are pairs of declarations that share one index name, of
// which only the second refuses a repeated code.
var changedIndexes = map[string]struct{ before, after entity.Index }{
	"made unique":   {entity.Index{Columns: []string{"code"}}, entity.Index{Columns: []string{"code"}, Unique: true}},
	"other columns": {entity.Index{Name: "ux", Columns: []string{"area", "code"}, Unique: true}, entity.Index{Name: "ux", Columns: []string{"code"}, Unique: true}},
}

// CREATE INDEX IF NOT EXISTS skips a name the table already uses, so an index
// made unique under its old name never became unique: boot returned nil, the
// live diff saw no change, and the table took duplicates.
func TestChangedIndexIsReplacedByDiff(t *testing.T) {
	for name, c := range changedIndexes {
		t.Run(name, func(t *testing.T) {
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
				after := areaCode(c.after)
				bootPlan(t, db, "1", areaCode(c.before))
				index := indexNames(t, db, d, "ixt")[0]
				got := bootWarnings(t, db, "2", after)
				if len(got) != 1 || !strings.Contains(got[0], "ixt") || !strings.Contains(got[0], index) || !strings.Contains(got[0], "DiffSchema") {
					t.Errorf("boot warnings = %q, want one naming ixt, %s and DiffSchema", got, index)
				}
				fkApply(t, db, liveDiff(t, db, after))
				if !rejectsDuplicate(t, db, "code") {
					t.Error("the table takes duplicates after the diff")
				}
				wantConverged(t, db, after)
			})
		})
	}
}

func wantConverged(t *testing.T, db *sql.DB, ents ...*entity.Entity) {
	t.Helper()
	if again := liveDiff(t, db, ents...); len(again) != 0 {
		t.Errorf("a second diff = %v, want none", again)
	}
	if got := bootWarnings(t, db, "converged", ents...); len(got) != 0 {
		t.Errorf("boot over a converged table warns: %q", got)
	}
}

// A generated file compares the recorded index, so it replaced one already.
func TestChangedIndexIsReplacedByGenerate(t *testing.T) {
	for name, c := range changedIndexes {
		t.Run(name, func(t *testing.T) {
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
				migs := genChain(t, db, d, migrate.Plan{Registry: fkReg{areaCode(c.before)}}, migrate.Plan{Registry: fkReg{areaCode(c.after)}})
				if !rejectsDuplicate(t, db, "code") {
					t.Error("the table takes duplicates after the migration")
				}
				genDown(t, db, d, migs)
				if rejectsDuplicate(t, db, "code") {
					t.Error("the rollback kept the new index")
				}
			})
		})
	}
}

// An index a hand-written migration made stricter or narrower on purpose, and
// one the database only spells another way, is no surprise at boot.
func TestBootAcceptsHarmlessIndexDifference(t *testing.T) {
	long := strings.Repeat("n", 70)
	for name, c := range map[string]struct {
		live     string
		declared entity.Index
	}{
		"unique only in the database": {"CREATE UNIQUE INDEX ix ON ixt (code)", entity.Index{Name: "ix", Columns: []string{"code"}}},
		"partial":                     {"CREATE UNIQUE INDEX ix ON ixt (code) WHERE area IS NOT NULL", entity.Index{Name: "ix", Columns: []string{"code"}, Unique: true}},
		"expression":                  {"CREATE UNIQUE INDEX ix ON ixt (lower(code))", entity.Index{Name: "ix", Columns: []string{"code"}, Unique: true}},
		"declared expression":         {"CREATE UNIQUE INDEX ix ON ixt (lower(code))", entity.Index{Name: "ix", Expression: "LOWER( code )", Unique: true}},
		"column order":                {"CREATE UNIQUE INDEX ix ON ixt (code, area)", entity.Index{Name: "ix", Columns: []string{"area", "code"}, Unique: true}},
		"descending":                  {`CREATE UNIQUE INDEX "ix" ON ixt ("code" DESC)`, entity.Index{Name: "IX", Columns: []string{"code"}, Unique: true}},
		"cut name":                    {"CREATE UNIQUE INDEX " + long + " ON ixt (code)", entity.Index{Name: long, Columns: []string{"code"}, Unique: true}},
	} {
		t.Run(name, func(t *testing.T) {
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
				bootPlan(t, db, "1", areaCode())
				fkExec(t, db, c.live)
				if got := bootWarnings(t, db, "2", areaCode(c.declared)); len(got) != 0 {
					t.Errorf("boot warns: %q", got)
				}
			})
		})
	}
}

// A partial index is made by hand, so the diff leaves it alone; the others
// that differ it replaces.
func TestDiffReplacesOnlyDeclarableIndexes(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		bootPlan(t, db, "1", areaCode())
		fkExec(t, db,
			"CREATE UNIQUE INDEX kept ON ixt (code) WHERE area IS NOT NULL",
			"CREATE UNIQUE INDEX same ON ixt (lower(code))",
			"CREATE UNIQUE INDEX loose ON ixt (code)",
			"CREATE INDEX body ON ixt (lower(code), area)",
		)
		ent := areaCode(
			entity.Index{Name: "kept", Columns: []string{"code"}, Unique: true},
			entity.Index{Name: "same", Expression: "lower(code)", Unique: true},
			entity.Index{Name: "loose", Columns: []string{"code"}},
			entity.Index{Name: "body", Columns: []string{"code"}},
		)
		changes := liveDiff(t, db, ent)
		if len(changes) != 2 || !strings.Contains(changes[0].Summary, "loose") || !strings.Contains(changes[1].Summary, "body") {
			t.Fatalf("diff = %v, want loose and body replaced", changes)
		}
		fkApply(t, db, changes)
		wantConverged(t, db, ent)
	})
}

// Rows that repeat a value stop the replacement, and the old index stays.
func TestUnreplaceableIndexIsKept(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		c := changedIndexes["made unique"]
		bootPlan(t, db, "1", areaCode(c.before))
		fkExec(t, db, "INSERT INTO ixt (id, code) VALUES ('r1', 'same'), ('r2', 'same')")
		if _, err := migrate.ApplySchemaDiff(context.Background(), db, liveDiff(t, db, areaCode(c.after))); err == nil {
			t.Error("the diff applied over repeated values")
		}
		if got := indexNames(t, db, d, "ixt"); len(got) != 1 {
			t.Errorf("indexes = %v, want the old one", got)
		}
	})
}

// A name another table's index holds leaves the declared one uncreated.
func TestBootWarnsWhenAnIndexNameIsTaken(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		fkExec(t, db, "CREATE TABLE other (code TEXT)", "CREATE UNIQUE INDEX ux ON other (code)")
		got := bootWarnings(t, db, "1", areaCode(changedIndexes["other columns"].after))
		if len(got) != 1 || !strings.Contains(got[0], "its own Name") {
			t.Errorf("boot warnings = %q, want one saying to rename the index", got)
		}
	})
}

// Postgres refuses to drop a unique index a foreign key sits on.
func TestDiffReplacesAnIndexUnderAForeignKey(t *testing.T) {
	db := testdb.Open(t, migrate.DialectPostgres)
	ux := func(cols ...string) *entity.Entity {
		return areaCode(entity.Index{Name: "ux", Columns: cols, Unique: true})
	}
	bootPlan(t, db, "1", ux("area", "code"))
	fkExec(t, db, `CREATE TABLE "Kid" (a TEXT, c TEXT, CONSTRAINT "to ixt" FOREIGN KEY (a, c) REFERENCES ixt (area, code) ON DELETE CASCADE)`)
	fkApply(t, db, liveDiff(t, db, ux("code", "area")))
	wantConverged(t, db, ux("code", "area"))
	fkExec(t, db, "INSERT INTO ixt (id, area, code) VALUES ('r1', 'a', 'c')", `INSERT INTO "Kid" VALUES ('a', 'c')`)
	if _, err := db.Exec(`INSERT INTO "Kid" VALUES ('a', 'x')`); err == nil {
		t.Error("the foreign key is gone")
	}
	fkExec(t, db, "DELETE FROM ixt")
	if got := sqltest.Column(t, db, `SELECT a FROM "Kid"`); len(got) != 0 {
		t.Errorf("ON DELETE CASCADE is gone: %v", got)
	}

	// With no unique index left for the key, nothing changes.
	if _, err := migrate.ApplySchemaDiff(context.Background(), db, liveDiff(t, db, ux("code"))); err == nil || !strings.Contains(err.Error(), "ixt") {
		t.Errorf("apply = %v, want Postgres to refuse the foreign key", err)
	}
	wantConverged(t, db, ux("code", "area"))
}

// A UNIQUE constraint owns its index, which goes with the constraint.
func TestDiffReplacesAConstraintsIndex(t *testing.T) {
	c := changedIndexes["other columns"]
	for cols, declared := range map[string]entity.Index{"area, code": c.after, "code": c.before} {
		t.Run(cols, func(t *testing.T) {
			db := testdb.Open(t, migrate.DialectPostgres)
			bootPlan(t, db, "1", areaCode())
			fkExec(t, db, "ALTER TABLE ixt ADD CONSTRAINT ux UNIQUE ("+cols+")")
			after := areaCode(declared)
			fkApply(t, db, liveDiff(t, db, after))
			wantConverged(t, db, after)
		})
	}
}

// The index of a single column is replaced in one step, not dropped as a
// rule nobody declares first, so a rollback leaves one index as before.
func TestReplacedSingleColumnIndexIsNoStaleUnique(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		c := changedIndexes["other columns"]
		bootPlan(t, db, "1", areaCode(c.after))
		before := indexNames(t, db, d, "ixt")
		changes := liveDiff(t, db, areaCode(c.before))
		if len(changes) != 1 {
			t.Errorf("diff = %v, want the replacement alone", changes)
		}
		fkApply(t, db, changes)
		wantConverged(t, db, areaCode(c.before))
		revert(t, db, changes)
		if got := indexNames(t, db, d, "ixt"); !slices.Equal(got, before) {
			t.Errorf("indexes after the rollback = %v, want %v", got, before)
		}
	})
}

// A partial index made by hand refuses less than the declared one: replacing
// it would refuse rows the table holds, or drop a rule nobody took back.
func TestDiffKeepsAPartialUniqueIndex(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		bootPlan(t, db, "1", areaCode())
		fkExec(t, db, "CREATE UNIQUE INDEX kept ON ixt (code) WHERE area IS NOT NULL")
		for _, idx := range []entity.Index{
			{Name: "kept", Columns: []string{"code"}},
			{Name: "kept", Columns: []string{"area"}},
			{Name: "kept", Columns: []string{"area"}, Unique: true},
		} {
			wantConverged(t, db, areaCode(idx))
		}
	})
}

func TestBootWarnsOncePerSharedTable(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		c := changedIndexes["made unique"]
		bootPlan(t, db, "1", areaCode(c.before))
		twin := entity.Define("twin", areaCode(c.after).Config)
		if got := bootWarnings(t, db, "2", areaCode(c.after), twin); len(got) != 1 {
			t.Errorf("warnings for one index two entities declare = %q, want one", got)
		}
	})
}

func TestGivingUpUniquenessIsDestructive(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		c := changedIndexes["made unique"]
		bootPlan(t, db, "1", areaCode(c.after))
		changes := liveDiff(t, db, areaCode(c.before))
		var refused *migrate.DestructiveChangeError
		if _, err := migrate.ApplySchemaDiff(context.Background(), db, changes); !errors.As(err, &refused) {
			t.Fatalf("applying %v = %v, want it refused as destructive", changes, err)
		}
		fkApply(t, db, changes)
		wantConverged(t, db, areaCode(c.before))
		if _, err := migrate.ApplySchemaDiff(context.Background(), db, liveDiff(t, db, areaCode(c.after))); err != nil {
			t.Errorf("making the index unique again: %v", err)
		}
	})
}

// A unique index moved to other columns lets the old ones repeat, unless each
// of its columns was in the old index.
func TestMovingAUniqueIndexIsDestructive(t *testing.T) {
	ux := func(cols ...string) *entity.Entity {
		return areaCode(entity.Index{Name: "ux", Columns: cols, Unique: true})
	}
	for name, c := range map[string]struct {
		before, after []string
		refused       bool
	}{
		"another column": {[]string{"code"}, []string{"area"}, true},
		"one more":       {[]string{"code"}, []string{"code", "area"}, true},
		"one less":       {[]string{"code", "area"}, []string{"code"}, false},
		"another order":  {[]string{"code", "area"}, []string{"area", "code"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
				bootPlan(t, db, "1", ux(c.before...))
				_, err := migrate.ApplySchemaDiff(context.Background(), db, liveDiff(t, db, ux(c.after...)))
				var refused *migrate.DestructiveChangeError
				if errors.As(err, &refused) != c.refused || (err != nil && !c.refused) {
					t.Errorf("%v to %v = %v, want refused = %v", c.before, c.after, err, c.refused)
				}
			})
		})
	}
}

// DROP COLUMN takes an index over the column with it on Postgres, a
// constraint's included, so the index is replaced before the column goes.
func TestDiffReplacesAnIndexOverADroppedColumn(t *testing.T) {
	fields := []schema.Field{{Name: "code", Type: schema.String}, {Name: "zone", Type: schema.String}}
	after := ixEntity(fields, entity.Index{Name: "ux", Columns: []string{"code", "zone"}, Unique: true})
	repeats := func(t *testing.T, db *sql.DB, col string) bool {
		t.Helper()
		fkExec(t, db, "DELETE FROM ixt", "INSERT INTO ixt (id, code, "+col+") VALUES ('r1', 'c', 'x')")
		_, err := db.Exec("INSERT INTO ixt (id, code, " + col + ") VALUES ('r2', 'c', 'x')")
		return err == nil
	}
	for name, ddl := range map[string]string{
		"constraint": "ALTER TABLE ixt ADD CONSTRAINT ux UNIQUE (code, area)",
		"index":      "CREATE UNIQUE INDEX ux ON ixt (code, area)",
	} {
		t.Run(name, func(t *testing.T) {
			db := testdb.Open(t, migrate.DialectPostgres)
			bootPlan(t, db, "1", areaCode())
			fkExec(t, db, ddl)
			changes := liveDiff(t, db, after)
			fkApply(t, db, changes)
			wantConverged(t, db, after)
			if repeats(t, db, "zone") {
				t.Error("the new index is not unique")
			}
			revert(t, db, changes)
			if repeats(t, db, "area") {
				t.Error("the rollback lost the unique index")
			}
		})
	}
	t.Run("generated", func(t *testing.T) {
		testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
			before := areaCode(entity.Index{Name: "ux", Columns: []string{"code", "area"}, Unique: true})
			migs := genChain(t, db, d, migrate.Plan{Registry: fkReg{before}}, migrate.Plan{Registry: fkReg{after}})
			if repeats(t, db, "zone") {
				t.Error("the new index is not unique")
			}
			genDown(t, db, d, migs)
			if repeats(t, db, "area") {
				t.Error("the rollback lost the unique index")
			}
		})
	})
}

// A CREATE INDEX CONCURRENTLY that failed leaves an index that has the name
// and refuses nothing.
func TestInvalidIndexIsReplaced(t *testing.T) {
	db := testdb.Open(t, migrate.DialectPostgres)
	after := areaCode(changedIndexes["other columns"].after)
	bootPlan(t, db, "1", areaCode())
	fkExec(t, db, "INSERT INTO ixt (id, code) VALUES ('r1', 'same'), ('r2', 'same')")
	if _, err := db.Exec("CREATE UNIQUE INDEX CONCURRENTLY ux ON ixt (code)"); err == nil {
		t.Fatal("fixture: the index was built over repeated values")
	}
	fkExec(t, db, "DELETE FROM ixt")
	if got := bootWarnings(t, db, "2", after); len(got) != 1 {
		t.Errorf("boot warnings = %q, want one", got)
	}
	fkApply(t, db, liveDiff(t, db, after))
	if !rejectsDuplicate(t, db, "code") {
		t.Error("the table takes duplicates after the diff")
	}
	wantConverged(t, db, after)
}

// The table SQLite rebuilds gets its indexes as declared, so none is
// replaced a second time, and a rollback has one of each to put back.
func TestRebuiltTableReplacesNoIndex(t *testing.T) {
	db := testdb.Open(t, migrate.DialectSQLite)
	c := changedIndexes["made unique"]
	bootPlan(t, db, "1", areaCode(c.before))
	after := ixEntity([]schema.Field{{Name: "area", Type: schema.Int}, {Name: "code", Type: schema.String}}, c.after)
	changes := liveDiff(t, db, after)
	if len(changes) != 1 {
		t.Fatalf("diff = %v, want the rebuild alone", changes)
	}
	fkApply(t, db, changes)
	if !rejectsDuplicate(t, db, "code") {
		t.Error("the rebuilt table takes duplicates")
	}
	wantConverged(t, db, after)
}
