package migrate_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func mustOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func mustAuto(t *testing.T, db *sql.DB, reg fkReg) {
	t.Helper()
	if err := migrate.AutoMigrate(db, reg); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
}

func mustGenPlan(t *testing.T, p migrate.Plan, prev migrate.SchemaSnapshot, d migrate.Dialect) (string, string, migrate.SchemaSnapshot) {
	t.Helper()
	up, down, next, err := migrate.GeneratePlan(p, prev, d)
	if err != nil {
		t.Fatal(err)
	}
	return up, down, next
}

func mustGenMig(t *testing.T, reg fkReg, prev migrate.SchemaSnapshot, d migrate.Dialect) (string, string, migrate.SchemaSnapshot) {
	t.Helper()
	up, down, next, err := migrate.GenerateMigration(reg, prev, d)
	if err != nil {
		t.Fatal(err)
	}
	return up, down, next
}

func execSQLStmts(t *testing.T, db *sql.DB, up string) {
	t.Helper()
	for _, stmt := range strings.Split(up, ";\n") {
		if s := strings.TrimSpace(stmt); s != "" && !strings.HasPrefix(s, "--") {
			if _, err := db.Exec(stmt); err != nil {
				t.Fatalf("apply %q: %v", stmt, err)
			}
		}
	}
}

const indexWarning = "a declared unique index is not in force"

func ixEntity(fields []schema.Field, idx ...entity.Index) *entity.Entity {
	return entity.Define("ixt", entity.EntityConfig{
		Table: "ixt", PrimaryKey: []string{"id"}, Indices: idx,
		Fields: append([]schema.Field{{Name: "id", Type: schema.String, Required: true}}, fields...),
	}.WithTimestamps(false))
}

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

func applyDiff(t *testing.T, db *sql.DB, reg fkReg) []migrate.SchemaChange {
	t.Helper()
	changes, err := migrate.DiffSchema(context.Background(), db, reg)
	mustOK(t, err)
	fkApply(t, db, changes)
	return changes
}

func revert(t *testing.T, db *sql.DB, changes []migrate.SchemaChange) {
	t.Helper()
	for _, c := range slices.Backward(changes) {
		fkExec(t, db, c.Down)
	}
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

func bootWarnings(t *testing.T, db *sql.DB, step string, ents ...*entity.Entity) []string {
	t.Helper()
	return bootLogged(t, db, step, indexWarning, ents...)
}

func wantConverged(t *testing.T, db *sql.DB, ents ...*entity.Entity) {
	t.Helper()
	if again := liveDiff(t, db, ents...); len(again) != 0 {
		t.Errorf("second diff = %v, want none", again)
	}
	if got := bootWarnings(t, db, "converged", ents...); len(got) != 0 {
		t.Errorf("boot warns: %q", got)
	}
}

func checkConverges(t *testing.T, db *sql.DB, reg fkReg) {
	t.Helper()
	for range 3 {
		mustAuto(t, db, reg)
	}
	changes, err := migrate.DiffSchema(context.Background(), db, reg)
	mustOK(t, err)
	if len(changes) != 0 {
		var s []string
		for _, c := range changes {
			s = append(s, c.Summary)
		}
		t.Fatalf("DiffSchema proposed %d change(s): %s", len(changes), strings.Join(s, "; "))
	}
}

func acceptsDuplicate(t *testing.T, db *sql.DB, table, col string) bool {
	t.Helper()
	fkExec(t, db, "INSERT INTO "+table+" (id, "+col+") VALUES ('d1', 'same')")
	_, err := db.Exec("INSERT INTO " + table + " (id, " + col + ") VALUES ('d2', 'same')")
	fkExec(t, db, "DELETE FROM "+table)
	return err == nil
}

func rejectsDuplicate(t *testing.T, db *sql.DB, col string) bool {
	t.Helper()
	return !acceptsDuplicate(t, db, "ixt", col)
}

func schemas(t *testing.T, db *sql.DB, d migrate.Dialect) (here, other string) {
	t.Helper()
	if d == migrate.DialectPostgres {
		return sqltest.Column(t, db, `SELECT current_schema()`)[0], otherSchema(t, db)
	}
	fkExec(t, db, `ATTACH DATABASE ':memory:' AS aux`)
	return "main", "aux"
}

// ---- Index replacement & diff tests ----

var changedIndexes = map[string]struct{ before, after entity.Index }{
	"made unique":   {entity.Index{Columns: []string{"code"}}, entity.Index{Columns: []string{"code"}, Unique: true}},
	"other columns": {entity.Index{Name: "ux", Columns: []string{"area", "code"}, Unique: true}, entity.Index{Name: "ux", Columns: []string{"code"}, Unique: true}},
}

func TestChangedIndexIsReplacedByDiff(t *testing.T) {
	for name, c := range changedIndexes {
		t.Run(name, func(t *testing.T) {
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
				after := areaCode(c.after)
				bootPlan(t, db, "1", areaCode(c.before))
				index := indexNames(t, db, d, "ixt")[0]
				if got := bootWarnings(t, db, "2", after); len(got) != 1 || !strings.Contains(got[0], "ixt") || !strings.Contains(got[0], index) || !strings.Contains(got[0], "DiffSchema") {
					t.Errorf("boot warnings = %q", got)
				}
				fkApply(t, db, liveDiff(t, db, after))
				if !rejectsDuplicate(t, db, "code") {
					t.Error("accepts duplicates after diff")
				}
				wantConverged(t, db, after)
			})
		})
	}
}

func TestChangedIndexIsReplacedByGenerate(t *testing.T) {
	for name, c := range changedIndexes {
		t.Run(name, func(t *testing.T) {
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
				migs := genChain(t, db, d, migrate.Plan{Registry: fkReg{areaCode(c.before)}}, migrate.Plan{Registry: fkReg{areaCode(c.after)}})
				if !rejectsDuplicate(t, db, "code") {
					t.Error("accepts duplicates after migration")
				}
				genDown(t, db, d, migs)
				if rejectsDuplicate(t, db, "code") {
					t.Error("rollback kept new index")
				}
			})
		})
	}
}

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
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
				bootPlan(t, db, "1", areaCode())
				fkExec(t, db, c.live)
				if got := bootWarnings(t, db, "2", areaCode(c.declared)); len(got) != 0 {
					t.Errorf("boot warns: %q", got)
				}
			})
		})
	}
}

func TestDiffReplacesOnlyDeclarableIndexes(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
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
			t.Fatalf("diff = %v", changes)
		}
		fkApply(t, db, changes)
		wantConverged(t, db, ent)
	})
}

func TestUnreplaceableIndexIsKept(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		c := changedIndexes["made unique"]
		bootPlan(t, db, "1", areaCode(c.before))
		fkExec(t, db, "INSERT INTO ixt (id, code) VALUES ('r1', 'same'), ('r2', 'same')")
		if _, err := migrate.ApplySchemaDiff(context.Background(), db, liveDiff(t, db, areaCode(c.after))); err == nil {
			t.Error("diff applied over duplicates")
		}
		if got := indexNames(t, db, d, "ixt"); len(got) != 1 {
			t.Errorf("indexes = %v", got)
		}
	})
}

func TestBootWarnsWhenAnIndexNameIsTaken(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		fkExec(t, db, "CREATE TABLE other (code TEXT)", "CREATE UNIQUE INDEX ux ON other (code)")
		if got := bootWarnings(t, db, "1", areaCode(changedIndexes["other columns"].after)); len(got) != 1 || !strings.Contains(got[0], "its own Name") {
			t.Errorf("boot warnings = %q", got)
		}
	})
}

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
		t.Error("fk gone")
	}
	fkExec(t, db, "DELETE FROM ixt")
	if got := sqltest.Column(t, db, `SELECT a FROM "Kid"`); len(got) != 0 {
		t.Errorf("CASCADE gone: %v", got)
	}
	if _, err := migrate.ApplySchemaDiff(context.Background(), db, liveDiff(t, db, ux("code"))); err == nil || !strings.Contains(err.Error(), "ixt") {
		t.Errorf("apply = %v, want fk refusal", err)
	}
	wantConverged(t, db, ux("code", "area"))
}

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

func TestReplacedSingleColumnIndexIsNoStaleUnique(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		c := changedIndexes["other columns"]
		bootPlan(t, db, "1", areaCode(c.after))
		before := indexNames(t, db, d, "ixt")
		changes := liveDiff(t, db, areaCode(c.before))
		if len(changes) != 1 {
			t.Errorf("diff = %v, want 1 change", changes)
		}
		fkApply(t, db, changes)
		wantConverged(t, db, areaCode(c.before))
		revert(t, db, changes)
		if got := indexNames(t, db, d, "ixt"); !slices.Equal(got, before) {
			t.Errorf("indexes after rollback = %v, want %v", got, before)
		}
	})
}

func TestDiffKeepsAPartialUniqueIndex(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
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
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		c := changedIndexes["made unique"]
		bootPlan(t, db, "1", areaCode(c.before))
		twin := entity.Define("twin", areaCode(c.after).Config)
		if got := bootWarnings(t, db, "2", areaCode(c.after), twin); len(got) != 1 {
			t.Errorf("warnings = %q, want 1", got)
		}
	})
}

func TestGivingUpUniquenessIsDestructive(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		c := changedIndexes["made unique"]
		bootPlan(t, db, "1", areaCode(c.after))
		changes := liveDiff(t, db, areaCode(c.before))
		var refused *migrate.DestructiveChangeError
		if _, err := migrate.ApplySchemaDiff(context.Background(), db, changes); !errors.As(err, &refused) {
			t.Fatalf("apply = %v, want DestructiveChangeError", err)
		}
		fkApply(t, db, changes)
		wantConverged(t, db, areaCode(c.before))
		if _, err := migrate.ApplySchemaDiff(context.Background(), db, liveDiff(t, db, areaCode(c.after))); err != nil {
			t.Errorf("re-adding unique: %v", err)
		}
	})
}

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
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
				bootPlan(t, db, "1", ux(c.before...))
				_, err := migrate.ApplySchemaDiff(context.Background(), db, liveDiff(t, db, ux(c.after...)))
				var refused *migrate.DestructiveChangeError
				if errors.As(err, &refused) != c.refused || (err != nil && !c.refused) {
					t.Errorf("%v→%v = %v, want refused=%v", c.before, c.after, err, c.refused)
				}
			})
		})
	}
}

func TestDiffReplacesAnIndexOverADroppedColumn(t *testing.T) {
	after := ixEntity([]schema.Field{{Name: "code", Type: schema.String}, {Name: "zone", Type: schema.String}},
		entity.Index{Name: "ux", Columns: []string{"code", "zone"}, Unique: true})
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
				t.Error("new index not unique")
			}
			revert(t, db, changes)
			if repeats(t, db, "area") {
				t.Error("rollback lost unique")
			}
		})
	}
	t.Run("generated", func(t *testing.T) {
		testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
			before := areaCode(entity.Index{Name: "ux", Columns: []string{"code", "area"}, Unique: true})
			migs := genChain(t, db, d, migrate.Plan{Registry: fkReg{before}}, migrate.Plan{Registry: fkReg{after}})
			if repeats(t, db, "zone") {
				t.Error("new index not unique")
			}
			genDown(t, db, d, migs)
			if repeats(t, db, "area") {
				t.Error("rollback lost unique")
			}
		})
	})
}

func TestInvalidIndexIsReplaced(t *testing.T) {
	db := testdb.Open(t, migrate.DialectPostgres)
	after := areaCode(changedIndexes["other columns"].after)
	bootPlan(t, db, "1", areaCode())
	fkExec(t, db, "INSERT INTO ixt (id, code) VALUES ('r1', 'same'), ('r2', 'same')")
	if _, err := db.Exec("CREATE UNIQUE INDEX CONCURRENTLY ux ON ixt (code)"); err == nil {
		t.Fatal("fixture built over duplicates")
	}
	fkExec(t, db, "DELETE FROM ixt")
	if got := bootWarnings(t, db, "2", after); len(got) != 1 {
		t.Errorf("boot warnings = %q", got)
	}
	fkApply(t, db, liveDiff(t, db, after))
	if !rejectsDuplicate(t, db, "code") {
		t.Error("accepts duplicates")
	}
	wantConverged(t, db, after)
}

func TestRebuiltTableReplacesNoIndex(t *testing.T) {
	db := testdb.Open(t, migrate.DialectSQLite)
	c := changedIndexes["made unique"]
	bootPlan(t, db, "1", areaCode(c.before))
	after := ixEntity([]schema.Field{{Name: "area", Type: schema.Int}, {Name: "code", Type: schema.String}}, c.after)
	changes := liveDiff(t, db, after)
	if len(changes) != 1 {
		t.Fatalf("diff = %v, want 1 rebuild", changes)
	}
	fkApply(t, db, changes)
	if !rejectsDuplicate(t, db, "code") {
		t.Error("accepts duplicates")
	}
	wantConverged(t, db, after)
}

// ---- Unique flip & unique name fitting tests ----

func codeField(unique bool) []schema.Field {
	return []schema.Field{{Name: "code", Type: schema.String, Unique: unique}}
}

func TestGenerateConvergesUniqueFlip(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		migs := genChain(t, db, d, migrate.Plan{Registry: fkReg{ixEntity(codeField(false))}}, migrate.Plan{Registry: fkReg{ixEntity(codeField(true))}})
		if !rejectsDuplicate(t, db, "code") {
			t.Fatal("accepted duplicate")
		}
		genDown(t, db, d, migs)
		if rejectsDuplicate(t, db, "code") {
			t.Fatal("rollback kept unique")
		}
	})
}

func TestGenerateClearsAddedUnique(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		genChain(t, db, d,
			migrate.Plan{Registry: fkReg{ixEntity(codeField(false))}},
			migrate.Plan{Registry: fkReg{ixEntity(codeField(true))}},
			migrate.Plan{Registry: fkReg{ixEntity(codeField(false))}},
		)
		if rejectsDuplicate(t, db, "code") {
			t.Fatal("still rejects duplicate")
		}
	})
}

func TestGenerateUniqueAcrossRename(t *testing.T) {
	renamed := func(unique bool) *entity.Entity {
		ent := ixEntity(codeField(unique))
		ent.Config.Renames = map[string]string{"old": "code"}
		return ent
	}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		genChain(t, db, d, migrate.Plan{Registry: fkReg{ixEntity([]schema.Field{{Name: "old", Type: schema.String}})}}, migrate.Plan{Registry: fkReg{renamed(true)}})
		if !rejectsDuplicate(t, db, "code") {
			t.Fatal("accepted duplicate")
		}
	})
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		genChain(t, db, d, migrate.Plan{Registry: fkReg{ixEntity([]schema.Field{{Name: "old", Type: schema.String, Unique: true}})}}, migrate.Plan{Registry: fkReg{renamed(false)}})
		if rejectsDuplicate(t, db, "code") {
			t.Fatal("still rejects duplicate")
		}
	})
}

func TestGenerateDropsInlineUnique(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		migs := genChain(t, db, d, migrate.Plan{Registry: fkReg{ixEntity(codeField(true))}}, migrate.Plan{Registry: fkReg{ixEntity(codeField(false))}})
		if rejectsDuplicate(t, db, "code") {
			t.Fatal("still rejects duplicate")
		}
		if d == migrate.DialectPostgres {
			genDown(t, db, d, migs)
			if !rejectsDuplicate(t, db, "code") {
				t.Fatal("rollback lost unique")
			}
		}
	})
}

func TestLegacySnapshotReadsUniqueFromDDL(t *testing.T) {
	withNote := func(unique bool) migrate.Plan {
		return migrate.Plan{Registry: fkReg{ixEntity(append([]schema.Field{{Name: "note", Type: schema.String, Default: "a UNIQUE b"}}, codeField(unique)...))}}
	}
	uniquePlan, plainPlan := withNote(true), withNote(false)
	for _, d := range bothDialects {
		_, _, snap := mustGenPlan(t, uniquePlan, migrate.SchemaSnapshot{}, d)
		if snap.UniqueColumns == nil {
			t.Fatalf("%s: no UniqueColumns", d)
		}
		snap.UniqueColumns = nil
		if up, _, _ := mustGenPlan(t, uniquePlan, snap, d); up != "" {
			t.Fatalf("%s unchanged: %s", d, up)
		}
		if up, _, _ := mustGenPlan(t, plainPlan, snap, d); !strings.Contains(up, "ixt_code_key") && !strings.Contains(up, "__rebuild") {
			t.Fatalf("%s clear: %s", d, up)
		}
		snap.TableDDL = nil
		if up, _, _ := mustGenPlan(t, plainPlan, snap, d); up != "" {
			t.Fatalf("%s no DDL: %s", d, up)
		}
	}
}

func TestBootEnforcesUniqueOnExisting(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		mustAuto(t, db, fkReg{ixEntity(codeField(false))})
		mustAuto(t, db, fkReg{ixEntity(codeField(true))})
		if !rejectsDuplicate(t, db, "code") {
			t.Fatal("accepted duplicate")
		}
	})
}

func TestBootAddsNoSecondUniqueIndex(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		reg := fkReg{ixEntity(codeField(true))}
		mustAuto(t, db, reg)
		before := strings.Join(indexNames(t, db, d, "ixt"), ",")
		mustAuto(t, db, reg)
		if after := strings.Join(indexNames(t, db, d, "ixt"), ","); after != before {
			t.Fatalf("indexes = %q, want %q", after, before)
		}
	})
}

func TestBootIgnoresCompositeUnique(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		pair := entity.Index{Name: "ux_pair", Columns: []string{"code", "other"}, Unique: true}
		fields := func(unique bool) []schema.Field {
			return append(codeField(unique), schema.Field{Name: "other", Type: schema.String})
		}
		mustAuto(t, db, fkReg{ixEntity(fields(false), pair)})
		mustAuto(t, db, fkReg{ixEntity(fields(true), pair)})
		if !rejectsDuplicate(t, db, "code") {
			t.Fatal("composite stood in for column unique")
		}
	})
}

func TestBootSkipsUniqueRenameTarget(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		mustAuto(t, db, fkReg{ixEntity([]schema.Field{{Name: "old", Type: schema.String}})})
		renamed := ixEntity(codeField(true))
		renamed.Config.Renames = map[string]string{"old": "code"}
		mustAuto(t, db, fkReg{renamed})
	})
}

func TestBootUniqueFlipNamesTheField(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		mustAuto(t, db, fkReg{ixEntity(codeField(false))})
		fkExec(t, db, "INSERT INTO ixt (id, code) VALUES ('r1', 'same'), ('r2', 'same')")
		if err := migrate.AutoMigrate(db, fkReg{ixEntity(codeField(true))}); err == nil || !strings.Contains(err.Error(), "ixt.code") {
			t.Fatalf("err = %v, want ixt.code", err)
		}
	})
}

func pgUniqueNames(t *testing.T, db *sql.DB, table string) []string {
	t.Helper()
	return sqltest.Column(t, db, "SELECT conname FROM pg_constraint WHERE conrelid = $1::regclass AND contype = 'u' ORDER BY conname", table)
}

func TestLongUniqueKeyNamesStayDistinct(t *testing.T) {
	for _, tc := range []struct{ table, c1, c2 string }{
		{"t" + strings.Repeat("x", 57), "email", "email_alt"},
		{"t", strings.Repeat("x", 60) + "a", strings.Repeat("x", 60) + "b"},
	} {
		testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
			def := func(u bool) *entity.Entity {
				return entity.Define("accounts", entity.EntityConfig{
					Table: tc.table, Fields: []schema.Field{{Name: tc.c1, Type: schema.String, Unique: u}, {Name: tc.c2, Type: schema.String, Unique: u}},
				}.WithTimestamps(false))
			}
			bootPlan(t, db, "1", def(false))
			bootPlan(t, db, "2", def(true))
			ins := "INSERT INTO " + tc.table + " (id, " + tc.c1 + ", " + tc.c2 + ") VALUES "
			fkExec(t, db, ins+"('a', 'a@x', 'same')")
			if _, err := db.Exec(ins + "('b', 'b@x', 'same')"); err == nil {
				t.Errorf("%s took duplicate", tc.c2)
			}
			if _, err := db.Exec(ins + "('c', 'a@x', 'other')"); err == nil {
				t.Errorf("%s took duplicate", tc.c1)
			}
		})
	}
}

func TestUniqueKeyNameMatchesPostgres(t *testing.T) {
	for _, tc := range []struct{ table, c1, c2 string }{
		{"u", "email", "email_alt"},
		{"u" + strings.Repeat("y", 57), "email", "email_alt"},
		{"u", strings.Repeat("y", 60) + "a", strings.Repeat("y", 60) + "b"},
	} {
		testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
			if d != migrate.DialectPostgres {
				t.Skip("Postgres only")
			}
			bootPlan(t, db, "1", entity.Define("accounts", entity.EntityConfig{
				Table: tc.table, Fields: []schema.Field{{Name: tc.c1, Type: schema.String, Unique: true}, {Name: tc.c2, Type: schema.String, Unique: true}},
			}.WithTimestamps(false)))
			got := pgUniqueNames(t, db, tc.table)
			want := []string{entity.UniqueKeyName(tc.table, tc.c1), entity.UniqueKeyName(tc.table, tc.c2)}
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("got %v, want %v", got, want)
			}
		})
	}
}

func TestClearDropsLegacyUniqueName(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		if d != migrate.DialectPostgres {
			t.Skip("Postgres only")
		}
		table, c1, c2 := "v", strings.Repeat("z", 60)+"a", strings.Repeat("z", 60)+"b"
		def := func(u2 bool) *entity.Entity {
			return entity.Define("accounts", entity.EntityConfig{
				Table: table, Fields: []schema.Field{{Name: c1, Type: schema.String, Unique: true}, {Name: c2, Type: schema.String, Unique: u2}},
			}.WithTimestamps(false))
		}
		fkExec(t, db, "CREATE TABLE "+table+" (id TEXT PRIMARY KEY, "+c1+" TEXT UNIQUE, "+c2+" TEXT UNIQUE)")
		if got := pgUniqueNames(t, db, table); len(got) != 2 || (!strings.HasSuffix(got[0], "_key1") && !strings.HasSuffix(got[1], "_key1")) {
			t.Fatalf("got %v, want _key1", got)
		}
		up, _, _ := mustGenMig(t, fkReg{def(false)}, migrate.SnapshotFromRegistry(fkReg{def(true)}, d), d)
		fkExec(t, db, up)
		ins := "INSERT INTO " + table + " (id, " + c1 + ", " + c2 + ") VALUES "
		fkExec(t, db, ins+"('a', 'x', 'same')")
		if _, err := db.Exec(ins + "('b', 'y', 'same')"); err != nil {
			t.Errorf("%s refused duplicate: %v", c2, err)
		}
		if _, err := db.Exec(ins + "('c', 'x', 'other')"); err == nil {
			t.Errorf("%s accepted duplicate", c1)
		}
	})
}

func TestClearKeepsQuotedCaseTwin(t *testing.T) {
	for _, field := range []string{"email", "EMAIL"} {
		testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
			if d != migrate.DialectPostgres {
				t.Skip("Postgres only")
			}
			def := func(u bool) *entity.Entity {
				return entity.Define("people", entity.EntityConfig{Table: "people", Fields: []schema.Field{{Name: field, Type: schema.String, Unique: u}}}.WithTimestamps(false))
			}
			fkExec(t, db, `CREATE TABLE people (id TEXT PRIMARY KEY, email TEXT UNIQUE, "Email" TEXT UNIQUE)`)
			up, _, _ := mustGenMig(t, fkReg{def(false)}, migrate.SnapshotFromRegistry(fkReg{def(true)}, d), d)
			fkExec(t, db, up)
			fkExec(t, db, `INSERT INTO people (id, email, "Email") VALUES ('a', 'same', 'x')`)
			if _, err := db.Exec(`INSERT INTO people (id, email, "Email") VALUES ('b', 'same', 'y')`); err != nil {
				t.Errorf("email refused dup: %v", err)
			}
			if _, err := db.Exec(`INSERT INTO people (id, email, "Email") VALUES ('c', 'other', 'x')`); err == nil {
				t.Error(`"Email" accepted dup`)
			}
		})
	}
}

func TestBootRefusesTakenUniqueName(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		def := func(name, table, col string, u bool) *entity.Entity {
			return entity.Define(name, entity.EntityConfig{Table: table, Fields: []schema.Field{{Name: col, Type: schema.String, Unique: u}}}.WithTimestamps(false))
		}
		bootPlan(t, db, "1", def("one", "t_a", "b", false), def("two", "t", "a_b", false))
		err := migrate.AutoMigratePlanContext(context.Background(), db, migrate.Plan{Registry: fkReg{def("one", "t_a", "b", true), def("two", "t", "a_b", true)}})
		if err != nil {
			if !strings.Contains(err.Error(), "a_b") && !strings.Contains(err.Error(), ".b ") {
				t.Errorf("err = %v", err)
			}
			return
		}
		if acceptsDuplicate(t, db, "t", "a_b") || acceptsDuplicate(t, db, "t_a", "b") {
			t.Error("accepted duplicate after taken unique name")
		}
	})
}

// ---- Index collisions, fitted renames, ordering, moves & length ----

func collideEntity(name, table, col string, idx entity.Index) *entity.Entity {
	return entity.Define(name, entity.EntityConfig{
		Table: table, PrimaryKey: []string{"id"}, Indices: []entity.Index{idx},
		Fields: []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: col, Type: schema.String}},
	}.WithTimestamps(false))
}

func clashAcross(first, second string) fkReg {
	idx := entity.Index{Name: "ux_code", Columns: []string{"code"}, Unique: true}
	return fkReg{collideEntity("ca", first, "code", idx), collideEntity("cb", second, "code", idx)}
}

func wantClash(t *testing.T, from string, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "index name") {
		t.Errorf("%s = %v, want index name refusal", from, err)
	}
}

func TestIndexNameCollisionRefused(t *testing.T) {
	for _, tc := range []struct {
		name, table, col string
		reg              fkReg
	}{
		{"declared name on two tables", "cx_b", "code", fkReg{
			collideEntity("ca", "cx_a", "code", entity.Index{Name: "ux_code", Columns: []string{"code"}, Unique: true}),
			collideEntity("cb", "cx_b", "code", entity.Index{Name: "UX_Code", Columns: []string{"code"}, Unique: true}),
		}},
		{"default name from two tables", "cx", "b_c", fkReg{
			collideEntity("ca", "cx_b", "c", entity.Index{Columns: []string{"c"}, Unique: true}),
			collideEntity("cb", "cx", "b_c", entity.Index{Columns: []string{"b_c"}, Unique: true}),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
				checkIndexCollision(t, db, d, tc.reg, tc.table, tc.col)
			})
		})
	}
}

func checkIndexCollision(t *testing.T, db *sql.DB, d migrate.Dialect, reg fkReg, table, col string) {
	t.Helper()
	err := migrate.AutoMigrate(db, reg)
	if err == nil {
		if acceptsDuplicate(t, db, table, col) {
			t.Fatal("boot succeeded and skipped unique index")
		}
		t.Fatal("boot accepted colliding index names")
	}
	wantClash(t, "boot", err)
	if _, err := migrate.DiffSchema(context.Background(), db, reg); err == nil {
		t.Fatal("DiffSchema accepted collision")
	}
	if _, _, _, err := migrate.GeneratePlan(migrate.Plan{Registry: reg}, migrate.SchemaSnapshot{}, d); err == nil {
		t.Fatal("GeneratePlan accepted collision")
	}
}

func TestIndexNameTwiceOnOneTableRefused(t *testing.T) {
	ent := entity.Define("ct", entity.EntityConfig{
		Table: "ct", PrimaryKey: []string{"id"},
		Fields:  []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "a", Type: schema.String}, {Name: "b", Type: schema.String}},
		Indices: []entity.Index{{Name: "ix", Columns: []string{"a"}}, {Name: "ix", Columns: []string{"b"}, Unique: true}},
	}.WithTimestamps(false))
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		if err := migrate.AutoMigrate(db, fkReg{ent}); err == nil || !strings.Contains(err.Error(), "two different indexes") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestIndexNamesSharedByOneTableBoot(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		idx := entity.Index{Name: "ux_code", Columns: []string{"code"}, Unique: true}
		reg := fkReg{
			collideEntity("ca", "cx_a", "code", idx),
			collideEntity("cb", "cx_a", "code", idx),
			collideEntity("cc", "cx_c", "code", entity.Index{Name: "ux_code_c", Columns: []string{"code"}, Unique: true}),
		}
		mustAuto(t, db, reg)
		if acceptsDuplicate(t, db, "cx_c", "code") {
			t.Fatal("cx_c takes duplicates")
		}
	})
}

func TestIndexNameSharedAcrossSpellingsRefused(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		here, _ := schemas(t, db, d)
		for _, reg := range []fkReg{clashAcross(here+".zza", "zzb"), clashAcross("zza", here+".zzb")} {
			_, err := migrate.DiffSchema(context.Background(), db, reg)
			wantClash(t, "DiffSchema", err)
			err = migrate.AutoMigrate(db, reg)
			wantClash(t, "boot", err)
			if err == nil && acceptsDuplicate(t, db, "zzb", "code") {
				t.Error("zzb accepts duplicates")
			}
		}
		_, _, _, err := migrate.GeneratePlan(migrate.Plan{Registry: clashAcross(defaultSchemaOf(d)+".zza", "zzb")}, migrate.SchemaSnapshot{}, d)
		wantClash(t, "GeneratePlan", err)
	})
}

func TestIndexNamesInOtherSchemasBoot(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		here, other := schemas(t, db, d)
		for _, reg := range []fkReg{clashAcross(other+".zza", "zzb"), clashAcross(here+".zzc", "zzc")} {
			bootPlan(t, db, reg[0].GetTable(), reg...)
			if _, err := migrate.DiffSchema(context.Background(), db, reg); err != nil {
				t.Errorf("DiffSchema: %v", err)
			}
			mustGenPlan(t, migrate.Plan{Registry: reg}, migrate.SchemaSnapshot{}, d)
		}
		for _, table := range []string{other + ".zza", "zzb"} {
			if acceptsDuplicate(t, db, table, "code") {
				t.Errorf("%s takes duplicates", table)
			}
		}
	})
}

func setupFittedIndex(t *testing.T, db *sql.DB, d migrate.Dialect, withKids bool) (table string, cols []string, fitted string, define func([]entity.Index) *entity.Entity, prev migrate.SchemaSnapshot) {
	t.Helper()
	table = "w" + strings.Repeat("z", 40)
	cols = []string{"code_number_one", "code_number_two"}
	define = func(idx []entity.Index) *entity.Entity {
		return entity.Define("parts", entity.EntityConfig{
			Table:   table,
			Fields:  []schema.Field{{Name: cols[0], Type: schema.String, Required: true}, {Name: cols[1], Type: schema.String, Required: true}},
			Indices: idx,
		}.WithTimestamps(false))
	}
	ent := define([]entity.Index{{Columns: cols, Unique: true}})
	raw, fitted := "idx_"+table+"_"+strings.Join(cols, "_"), entity.DefaultIndexName(table, cols)
	if fitted == raw {
		t.Fatalf("%q not past 63 bytes", raw)
	}
	bootPlan(t, db, "1", ent)
	stmts := []string{"DROP INDEX " + fitted, "CREATE UNIQUE INDEX " + raw + " ON " + table + " (" + strings.Join(cols, ", ") + ")"}
	if withKids {
		stmts = append(stmts, "CREATE TABLE kids (a TEXT, b TEXT, FOREIGN KEY (a, b) REFERENCES "+table+" ("+strings.Join(cols, ", ")+"))")
	}
	fkExec(t, db, stmts...)
	prev = migrate.SnapshotFromRegistry(fkReg{ent}, d)
	for tbl, ddls := range prev.Indices {
		for i, ddl := range ddls {
			prev.Indices[tbl][i] = strings.ReplaceAll(ddl, fitted, raw)
		}
	}
	return table, cols, fitted, define, prev
}

func TestFittedIndexNameDropsNothing(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		_, cols, fitted, define, prev := setupFittedIndex(t, db, d, true)
		up, _, _ := mustGenMig(t, fkReg{define([]entity.Index{{Columns: cols, Unique: true}})}, prev, d)
		if strings.Contains(strings.ToUpper(up), "DROP INDEX") {
			t.Errorf("dropped old index:\n%s", up)
		}
		execSQLStmts(t, db, up)
		q := "SELECT count(*) FROM pg_indexes WHERE indexname = $1"
		if d == migrate.DialectSQLite {
			q = "SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = ?"
		}
		var n int
		if err := db.QueryRow(q, fitted).Scan(&n); err != nil || n != 1 {
			t.Errorf("fitted index %s count=%d err=%v", fitted, n, err)
		}
	})
}

func TestRetainedIndexDroppedOnRemoval(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		table, cols, _, define, prev := setupFittedIndex(t, db, d, false)
		ent := define([]entity.Index{{Columns: cols, Unique: true}})
		up, _, next := mustGenMig(t, fkReg{ent}, prev, d)
		execSQLStmts(t, db, up)
		if up, _, next = mustGenMig(t, fkReg{ent}, next, d); up != "" {
			t.Fatalf("unchanged generated %q", up)
		}
		up, _, _ = mustGenMig(t, fkReg{define(nil)}, next, d)
		execSQLStmts(t, db, up)
		ins := "INSERT INTO " + table + " (id, " + strings.Join(cols, ", ") + ") VALUES ('%s', 'a', 'b')"
		fkExec(t, db, fmt.Sprintf(ins, "r1"))
		if _, err := db.Exec(fmt.Sprintf(ins, "r2")); err != nil {
			t.Errorf("removed index still refused duplicate: %v", err)
		}
	})
}

func TestRetargetedUniqueIndexSurvives(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		a, b := schema.Field{Name: "a", Type: schema.String}, schema.Field{Name: "b", Type: schema.String}
		migs := genChain(t, db, d,
			migrate.Plan{Registry: fkReg{ixEntity([]schema.Field{a}, entity.Index{Name: "ux", Columns: []string{"a"}, Unique: true})}},
			migrate.Plan{Registry: fkReg{ixEntity([]schema.Field{a, b}, entity.Index{Name: "ux", Columns: []string{"b"}, Unique: true})}},
		)
		if !slices.Contains(indexNames(t, db, d, "ixt"), "ux") || !rejectsDuplicate(t, db, "b") {
			t.Fatal("ux not unique on b")
		}
		genDown(t, db, d, migs)
		if !rejectsDuplicate(t, db, "a") {
			t.Fatal("rollback did not restore ux on a")
		}
	})
}

func TestAddedUniqueColumnIsUnique(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		migs := genChain(t, db, d, migrate.Plan{Registry: fkReg{ixEntity(nil)}}, migrate.Plan{Registry: fkReg{ixEntity(codeField(true))}})
		if !rejectsDuplicate(t, db, "code") {
			t.Fatal("added unique column accepted dup")
		}
		genDown(t, db, d, migs)
	})
}

func TestDropIndexedColumnAndIndex(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		a := schema.Field{Name: "a", Type: schema.String}
		migs := genChain(t, db, d,
			migrate.Plan{Registry: fkReg{ixEntity([]schema.Field{a}, entity.Index{Name: "ix_a", Columns: []string{"a"}})}},
			migrate.Plan{Registry: fkReg{ixEntity(nil)}},
		)
		if slices.Contains(indexNames(t, db, d, "ixt"), "ix_a") {
			t.Fatal("ix_a remained")
		}
		genDown(t, db, d, migs)
		if !slices.Contains(indexNames(t, db, d, "ixt"), "ix_a") {
			t.Fatal("ix_a missing after rollback")
		}
	})
}

func TestIndexNameMovesBetweenTables(t *testing.T) {
	slug := func(table string, idx ...entity.Index) *entity.Entity {
		return entity.Define(table, entity.EntityConfig{
			Table: table, PrimaryKey: []string{"id"}, Indices: idx,
			Fields: []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "slug", Type: schema.String}},
		}.WithTimestamps(false))
	}
	ux := entity.Index{Name: "ux_slug", Columns: []string{"slug"}, Unique: true}
	for name, c := range map[string]struct{ before, after fkReg }{
		"to a replacement table": {fkReg{slug("posts", ux)}, fkReg{slug("articles", ux)}},
		"to an earlier table":    {fkReg{slug("articles"), slug("posts", ux)}, fkReg{slug("articles", ux), slug("posts")}},
	} {
		t.Run(name, func(t *testing.T) {
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
				migs := genChain(t, db, d, migrate.Plan{Registry: c.before}, migrate.Plan{Registry: c.after})
				if !slices.Contains(indexNames(t, db, d, "articles"), "ux_slug") {
					t.Fatal("ux_slug missing on articles")
				}
				genDown(t, db, d, migs)
				if !slices.Contains(indexNames(t, db, d, "posts"), "ux_slug") {
					t.Fatal("ux_slug missing on posts after rollback")
				}
			})
		})
	}
}

func TestLongIndexNamesStayDistinct(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		bins := entity.Define("bins", entity.EntityConfig{
			Table: "inventory_bins",
			Fields: []schema.Field{
				{Name: "warehouse_identifier_code", Type: schema.String},
				{Name: "bin_location_identifier_a", Type: schema.String},
				{Name: "bin_location_identifier_b", Type: schema.String},
			},
			Indices: []entity.Index{
				{Columns: []string{"warehouse_identifier_code", "bin_location_identifier_a"}, Unique: true},
				{Columns: []string{"warehouse_identifier_code", "bin_location_identifier_b"}, Unique: true},
			},
		}.WithTimestamps(false))
		bootPlan(t, db, "1", bins)
		fkExec(t, db, `INSERT INTO inventory_bins (id, warehouse_identifier_code, bin_location_identifier_a, bin_location_identifier_b) VALUES ('1', 'w', 'a1', 'b')`)
		if _, err := db.Exec(`INSERT INTO inventory_bins (id, warehouse_identifier_code, bin_location_identifier_a, bin_location_identifier_b) VALUES ('2', 'w', 'a2', 'b')`); err == nil {
			t.Fatal("duplicate (warehouse, bin b) accepted")
		}
		bootPlan(t, db, "2", bins)
	})
}

// ---- Security: stale unique & unique field name collisions ----

func ownerCode(globalUnique, indexAlone bool) *entity.Entity {
	fields := []schema.Field{{Name: "owner", Type: schema.String}, {Name: "code", Type: schema.String, Unique: globalUnique}}
	if globalUnique {
		return ixEntity(fields)
	}
	if indexAlone {
		return ixEntity(fields, entity.Index{Columns: []string{"code"}, Unique: true})
	}
	return ixEntity(fields, entity.Index{Columns: []string{"owner", "code"}, Unique: true})
}

func insertsSecond(t *testing.T, db *sql.DB, second string) bool {
	t.Helper()
	fkExec(t, db, "INSERT INTO ixt (id, owner, code) VALUES ('r1', 'a', 'same')")
	_, err := db.Exec("INSERT INTO ixt (id, owner, code) VALUES ('r2', '" + second + "', 'same')")
	fkExec(t, db, "DELETE FROM ixt")
	return err == nil
}

func TestBootRefusesStaleUnique(t *testing.T) {
	for _, tc := range []struct {
		name string
		old  *entity.Entity
	}{{"field", ownerCode(true, false)}, {"index", ownerCode(false, true)}} {
		t.Run(tc.name, func(t *testing.T) {
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
				mustAuto(t, db, fkReg{tc.old})
				scoped := fkReg{ownerCode(false, false)}
				if err := migrate.AutoMigrate(db, scoped); err == nil || !strings.Contains(err.Error(), "ixt.code") {
					t.Fatalf("boot over stale unique = %v", err)
				}
				applyDiff(t, db, scoped)
				mustAuto(t, db, scoped)
				if !insertsSecond(t, db, "b") || insertsSecond(t, db, "a") {
					t.Fatal("scoped uniqueness broken")
				}
			})
		})
	}
}

func TestBootKeepsDeclaredUnique(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		both := ownerCode(true, false)
		both.Config.Indices = []entity.Index{{Columns: []string{"owner", "code"}, Unique: true}}
		mustAuto(t, db, fkReg{both})
		mustAuto(t, db, fkReg{both})
		assertNoDrift(t, db, fkReg{both})
	})
}

func TestUniqueFieldNameCollisions(t *testing.T) {
	for _, declared := range []bool{false, true} {
		other := entity.EntityConfig{Table: "qty_code", PrimaryKey: []string{"id"}, Fields: []schema.Field{{Name: "id", Type: schema.String}, {Name: "value", Type: schema.String}}}
		var first *entity.Entity
		if declared {
			other.Indices = []entity.Index{{Name: "qty_code_key", Columns: []string{"value"}}}
			first = qtyEntity(schema.Field{Name: "code", Type: schema.String, Unique: true})
		} else {
			other.Fields[1] = schema.Field{Name: "key", Type: schema.String, Unique: true}
			first = entity.Define("first", entity.EntityConfig{Table: "qty", PrimaryKey: []string{"id"}, Fields: []schema.Field{{Name: "id", Type: schema.String}, {Name: "code_key", Type: schema.String, Unique: true}}}.WithTimestamps(false))
		}
		second := entity.Define("second", other.WithTimestamps(false))
		for _, d := range bothDialects {
			if _, _, _, err := migrate.GeneratePlan(migrate.Plan{Registry: fkReg{first, second}}, migrate.SchemaSnapshot{}, d); err == nil || !strings.Contains(err.Error(), "index name") {
				t.Fatalf("declared=%t %s: %v", declared, d, err)
			}
		}
	}
}

// ---- Rename hints tests ----

func hinted(hints map[string]string, cols string) migrate.Plan {
	fields := []schema.Field{{Name: "id", Type: schema.String, Required: true}}
	for _, c := range strings.Fields(cols) {
		fields = append(fields, schema.Field{Name: c, Type: schema.String})
	}
	return hintedFields(hints, fields)
}

func hintedFields(hints map[string]string, fields []schema.Field) migrate.Plan {
	return migrate.Plan{Registry: fkReg{entity.Define("w", entity.EntityConfig{
		Table: "w", Fields: fields, PrimaryKey: []string{"id"}, Renames: hints,
	}.WithTimestamps(false))}}
}

func wantColumns(t *testing.T, db *sql.DB, d migrate.Dialect, want string) {
	t.Helper()
	live, err := migrate.ReadLiveColumns(context.Background(), db, "w", d)
	mustOK(t, err)
	if got := strings.Join(slices.Sorted(maps.Keys(live)), " "); got != want {
		t.Fatalf("cols = %s, want %s", got, want)
	}
}

func uniqueW(hint map[string]string, cols map[string]bool) migrate.Plan {
	fields := []schema.Field{{Name: "id", Type: schema.String, Required: true}}
	for _, c := range slices.Sorted(maps.Keys(cols)) {
		fields = append(fields, schema.Field{Name: c, Type: schema.String, Unique: cols[c]})
	}
	return hintedFields(hint, fields)
}

func wantUnique(t *testing.T, db *sql.DB, when string, cols map[string]bool) {
	t.Helper()
	for c, unique := range cols {
		if acceptsDuplicate(t, db, "w", c) == unique {
			t.Errorf("%s: %s unique = %t, want %t", when, c, !unique, unique)
		}
	}
}

func indexedW(hints map[string]string, first, cols string) migrate.Plan {
	p := hinted(hints, cols)
	p.Registry.(fkReg)[0].Config.Indices = []entity.Index{
		{Columns: []string{first}, Unique: true},
		{Columns: []string{first, "code"}, Unique: true},
		{Name: "ux_named", Columns: []string{first}, Unique: true},
		{Name: "ix_named", Columns: []string{"code", first}},
	}
	return p
}

func wantIndexes(t *testing.T, db *sql.DB, d migrate.Dialect, when, want string) {
	t.Helper()
	if got := strings.Join(indexNames(t, db, d, "w"), " "); got != want {
		t.Errorf("%s: indexes = %s, want %s", when, got, want)
	}
}

const (
	nameIndexes  = "idx_w_name idx_w_name_code ix_named ux_named"
	labelIndexes = "idx_w_label idx_w_label_code ix_named ux_named"
)

func reusedName(hint map[string]string) migrate.Plan {
	p := indexedW(hint, "label", "code label name")
	ent := p.Registry.(fkReg)[0]
	ent.Config.Indices = append(ent.Config.Indices, entity.Index{Columns: []string{"name"}, Unique: true})
	return p
}

func TestRenameHintOutlivesItsRename(t *testing.T) {
	hint := map[string]string{"name": "label"}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		if up, _, _ := mustGenPlan(t, hinted(map[string]string{"NAME": "name"}, "name"), migrate.SnapshotFromPlan(hinted(nil, "name"), d), d); up != "" {
			t.Fatalf("case-only hint wrote %q", up)
		}
		last := hinted(hint, "label name extra")
		genChain(t, db, d, hinted(nil, "name"), hinted(hint, "label"), hinted(hint, "label name"), last)
		wantColumns(t, db, d, "extra id label name")
		kwDiffEmpty(t, db, last.Registry.(fkReg))
	})
}

var renameRefusals = map[string]struct {
	before, after, want string
	hints               map[string]string
}{
	"old name declared again":  {"name", "label name", "still declares name", map[string]string{"name": "label"}},
	"new name already there":   {"name label", "label", "already has a column label", map[string]string{"name": "label"}},
	"swap":                     {"a b", "a b", "already has a column b", map[string]string{"a": "b", "b": "a"}},
	"chain in the wrong order": {"a b", "b c", "already has a column b", map[string]string{"a": "b", "b": "c"}},
	"two columns into one":     {"a b", "c", "already has a column c", map[string]string{"a": "c", "b": "c"}},
}

func TestImpossibleRenameRefused(t *testing.T) {
	for name, c := range renameRefusals {
		t.Run(name, func(t *testing.T) {
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
				before, after := hinted(nil, c.before), hinted(c.hints, c.after)
				genChain(t, db, d, before)
				if up, _, _, err := migrate.GeneratePlan(after, migrate.SnapshotFromPlan(before, d), d); err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("GeneratePlan = %v (up=%q), want %q", err, up, c.want)
				}
				if _, err := migrate.DiffSchema(context.Background(), db, after.Registry); err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("DiffSchema = %v, want %q", err, c.want)
				}
				bootPlan(t, db, "with rename pending", after.Registry.(fkReg)...)
			})
		})
	}
}

func TestRenameOntoAFreedName(t *testing.T) {
	text := func(name string) schema.Field { return schema.Field{Name: name, Type: schema.String} }
	id, count := text("id"), schema.Field{Name: "a", Type: schema.Int}
	before := hintedFields(nil, []schema.Field{id, count, text("m")})
	count.Name = "z"
	after := hintedFields(map[string]string{"a": "z", "m": "a"}, []schema.Field{id, text("a"), count})
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		genChain(t, db, d, before)
		fkExec(t, db, "INSERT INTO w (id, a, m) VALUES ('1', 7, 'seven')")
		up, down, _ := mustGenPlan(t, after, migrate.SnapshotFromPlan(before, d), d)
		if strings.Contains(up, "TYPE") || down == "" {
			t.Fatalf("unexpected up/down:\n%s\n---\n%s", up, down)
		}
		fkRunStep(t, db, d, 2, up)
		if n := countRows(t, db, "SELECT count(*) FROM w WHERE z = 7 AND a = 'seven'"); n != 1 {
			t.Fatalf("row lost:\n%s", up)
		}
		kwDiffEmpty(t, db, after.Registry.(fkReg))
	})
}

func TestRenamedUniqueColumnTakesItsIndexAlong(t *testing.T) {
	hint := map[string]string{"name": "label"}
	created := []migrate.Plan{uniqueW(nil, map[string]bool{"name": true})}
	for name, start := range map[string][]migrate.Plan{
		"unique in CREATE TABLE": created,
		"unique added later":     {uniqueW(nil, map[string]bool{"name": false}), created[0]},
	} {
		t.Run(name, func(t *testing.T) {
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
				both := map[string]bool{"label": true, "name": true}
				migs := genChain(t, db, d, append(slices.Clone(start), uniqueW(hint, map[string]bool{"label": true}), uniqueW(hint, both))...)
				wantUnique(t, db, "reused", both)
				genDown(t, db, d, migs)
				genDown(t, db, d, migs)
				wantUnique(t, db, "rolled back", map[string]bool{"name": true})
			})
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
				cleared := map[string]bool{"label": false}
				genChain(t, db, d, append(slices.Clone(start), uniqueW(hint, map[string]bool{"label": true}), uniqueW(hint, cleared))...)
				wantUnique(t, db, "cleared", cleared)
			})
		})
	}
}

func TestRenamedUniqueIndexNameTaken(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		before := uniqueW(nil, map[string]bool{"name": true})
		genChain(t, db, d, uniqueW(nil, map[string]bool{"name": false}), before)
		fkExec(t, db, "CREATE INDEX w_label_key ON w (id)")
		up, _, _ := mustGenPlan(t, uniqueW(map[string]string{"name": "label"}, map[string]bool{"label": true}), migrate.SnapshotFromPlan(before, d), d)
		if _, err := db.Exec(up); err == nil || !strings.Contains(err.Error(), "w_label_key") {
			t.Fatalf("Up = %v, want w_label_key", err)
		}
	})
}

func TestLiveRenameTakesTheUniqueIndexAlong(t *testing.T) {
	hint := map[string]string{"name": "label"}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		bootPlan(t, db, "plain", uniqueW(nil, map[string]bool{"name": false}).Registry.(fkReg)...)
		bootPlan(t, db, "unique", uniqueW(nil, map[string]bool{"name": true}).Registry.(fkReg)...)
		applyDiff(t, db, uniqueW(hint, map[string]bool{"label": true}).Registry.(fkReg))
		both := map[string]bool{"label": true, "name": true}
		bootPlan(t, db, "reused", uniqueW(hint, both).Registry.(fkReg)...)
		wantUnique(t, db, "boot", both)
	})
}

func TestLiveRenameTakesDefaultIndexesAlong(t *testing.T) {
	hint := map[string]string{"name": "label"}
	in := func(table string, p migrate.Plan) fkReg {
		reg := p.Registry.(fkReg)
		reg[0].Config.Table = table
		return reg
	}
	check := func(t *testing.T, db *sql.DB, d migrate.Dialect, table string) {
		bootPlan(t, db, "before", in(table, indexedW(nil, "name", "name code"))...)
		renamed := in(table, indexedW(hint, "label", "label code"))
		changes := applyDiff(t, db, renamed)
		wantIndexes(t, db, d, "renamed", labelIndexes)
		kwDiffEmpty(t, db, renamed)
		revert(t, db, changes)
		wantIndexes(t, db, d, "down", nameIndexes)
		fkApply(t, db, changes)
		bootPlan(t, db, "reused", in(table, reusedName(hint))...)
		wantUnique(t, db, "boot", map[string]bool{"label": true, "name": true})
	}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) { check(t, db, d, "w") })
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		here, _ := schemas(t, db, d)
		check(t, db, d, here+".w")
	})
}

func TestLiveRenameKeepsANamedIndex(t *testing.T) {
	withNamed := func(hint map[string]string, col string) migrate.Plan {
		p := hinted(hint, col)
		p.Registry.(fkReg)[0].Config.Indices = []entity.Index{{Columns: []string{col}}, {Name: "idx_w_name", Columns: []string{"id", col}}}
		return p
	}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		before := withNamed(nil, "name").Registry.(fkReg)
		before[0].Config.Indices = before[0].Config.Indices[1:]
		bootPlan(t, db, "before", before...)
		applyDiff(t, db, withNamed(map[string]string{"name": "label"}, "label").Registry.(fkReg))
		wantIndexes(t, db, d, "renamed", "idx_w_name")
	})
}

func TestGeneratedRenameTakesDefaultIndexesAlong(t *testing.T) {
	hint := map[string]string{"name": "label"}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		migs := genChain(t, db, d, indexedW(nil, "name", "name code"), indexedW(hint, "label", "label code"))
		wantIndexes(t, db, d, "renamed", labelIndexes)
		genDown(t, db, d, migs)
		wantIndexes(t, db, d, "down", nameIndexes)
	})
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		migs := genChain(t, db, d, indexedW(nil, "name", "name code"), indexedW(hint, "label", "label code"), reusedName(hint))
		wantUnique(t, db, "reused", map[string]bool{"label": true, "name": true})
		genDown(t, db, d, migs)
		wantIndexes(t, db, d, "given back", labelIndexes)
	})
}

func TestRenamesHandAnIndexNameOn(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		before, after := hinted(nil, "a m"), hinted(map[string]string{"a": "z", "m": "a"}, "a z")
		before.Registry.(fkReg)[0].Config.Indices = []entity.Index{{Columns: []string{"a"}, Unique: true}, {Columns: []string{"m"}}}
		after.Registry.(fkReg)[0].Config.Indices = []entity.Index{{Columns: []string{"a"}}, {Columns: []string{"z"}, Unique: true}}
		want := func(when string) {
			wantIndexes(t, db, d, when, "idx_w_a idx_w_z")
			wantUnique(t, db, when, map[string]bool{"a": false, "z": true})
		}
		bootPlan(t, db, "before", before.Registry.(fkReg)...)
		applyDiff(t, db, after.Registry.(fkReg))
		want("live")
		fkExec(t, db, "DROP TABLE w")
		genChain(t, db, d, before, after)
		want("generated")
	})
}

func keyedPosts(key, col string, hint map[string]string, field bool) *entity.Entity {
	cfg := entity.EntityConfig{
		Table: "posts", PrimaryKey: []string{key}, Renames: hint,
		Fields: []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: col, Type: schema.String, Required: true, Unique: field}},
	}
	if !field {
		cfg.Indices = []entity.Index{{Columns: []string{col}, Unique: true}}
	}
	return entity.Define("posts", cfg.WithTimestamps(false))
}

func TestLiveRenameUnderAForeignKey(t *testing.T) {
	replies := entity.Define("replies", entity.EntityConfig{
		Table: "replies", PrimaryKey: []string{"id"},
		Fields:    []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "post", Type: schema.String}},
		Relations: []entity.Relation{entity.BelongsTo("parent", "posts", "post")},
	}.WithTimestamps(false))
	for name, field := range map[string]bool{"index without a Name": false, "Unique column": true} {
		t.Run(name, func(t *testing.T) {
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
				renamed := fkReg{keyedPosts("slug", "slug", map[string]string{"code": "slug"}, field), replies}
				for _, reg := range []fkReg{{keyedPosts("id", "code", nil, field)}, {keyedPosts("code", "code", nil, field)}, {keyedPosts("code", "code", nil, field), replies}, renamed} {
					applyDiff(t, db, reg)
				}
				kwDiffEmpty(t, db, renamed)
				bootPlan(t, db, "after", renamed...)
				fkExec(t, db, "INSERT INTO posts (id, slug) VALUES ('1', 'p')", "INSERT INTO replies (id, post) VALUES ('r', 'p')")
				if _, err := db.Exec("INSERT INTO replies (id, post) VALUES ('s', 'none')"); err == nil {
					t.Error("orphan reply accepted")
				}
				if _, err := db.Exec("INSERT INTO posts (id, slug) VALUES ('2', 'p')"); err == nil {
					t.Error("duplicate slug accepted")
				}
			})
		})
	}
}

func TestLiveRenameAppliesANewUnique(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		before, after := hinted(nil, "name"), hinted(map[string]string{"name": "label"}, "label")
		before.Registry.(fkReg)[0].Config.Indices = []entity.Index{{Columns: []string{"name"}}}
		after.Registry.(fkReg)[0].Config.Indices = []entity.Index{{Columns: []string{"label"}, Unique: true}}
		bootPlan(t, db, "before", before.Registry.(fkReg)...)
		changes := applyDiff(t, db, after.Registry.(fkReg))
		wantUnique(t, db, "renamed", map[string]bool{"label": true})
		revert(t, db, changes)
		wantUnique(t, db, "down", map[string]bool{"name": false})
		wantIndexes(t, db, d, "down", "idx_w_name")
	})
}

func TestLiveRenameGivesUpAUnique(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		before, after := hinted(nil, "name"), hinted(map[string]string{"name": "label"}, "label")
		before.Registry.(fkReg)[0].Config.Indices = []entity.Index{{Columns: []string{"name"}, Unique: true}}
		after.Registry.(fkReg)[0].Config.Indices = []entity.Index{{Columns: []string{"label"}}}
		bootPlan(t, db, "before", before.Registry.(fkReg)...)
		changes := liveDiff(t, db, after.Registry.(fkReg)...)
		var refused *migrate.DestructiveChangeError
		if _, err := migrate.ApplySchemaDiff(context.Background(), db, changes); !errors.As(err, &refused) {
			t.Fatalf("apply = %v, want destructive", err)
		}
		wantUnique(t, db, "refused", map[string]bool{"name": true})
		fkApply(t, db, changes)
		wantUnique(t, db, "renamed", map[string]bool{"label": false})
	})
}

func TestFinishedRenameChainStays(t *testing.T) {
	cols := strings.Fields("c1 c2 c3 c4 c5 c6 c7 c8")
	hints := map[string]string{}
	for i, c := range cols[1:] {
		hints[cols[i]] = c
	}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		bootPlan(t, db, "before", hinted(nil, strings.Join(cols, " ")).Registry.(fkReg)...)
		assertNoDrift(t, db, hinted(hints, strings.Join(cols, " ")).Registry.(fkReg))
	})
}

// ---- Long identifier convergence tests ----

var (
	longCol   = "note_" + strings.Repeat("x", 70)
	longKey   = "key_" + strings.Repeat("k", 70)
	longTable = "tbl_" + strings.Repeat("t", 70)
)

func longEntity(table string, extra bool) *entity.Entity {
	fields := []schema.Field{{Name: longKey, Type: schema.String, Required: true}, {Name: longCol, Type: schema.String, Unique: true}}
	if extra {
		fields = append(fields, schema.Field{Name: "added", Type: schema.String})
	}
	return entity.Define("lng", entity.EntityConfig{Table: table, Fields: fields, PrimaryKey: []string{longKey}}.WithTimestamps(false))
}

func TestLongColumnMadeUniqueAtBoot(t *testing.T) {
	ent := func(u bool) *entity.Entity {
		return entity.Define("lnu", entity.EntityConfig{
			Table: "lnu", PrimaryKey: []string{"id"},
			Fields: []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: longCol, Type: schema.String, Unique: u}},
		}.WithTimestamps(false))
	}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		mustAuto(t, db, fkReg{ent(false)})
		fkExec(t, db, "INSERT INTO lnu (id, "+longCol+") VALUES ('a', 'v')")
		mustAuto(t, db, fkReg{ent(true)})
		mustAuto(t, db, fkReg{ent(true)})
		if _, err := db.Exec("INSERT INTO lnu (id, " + longCol + ") VALUES ('b', 'v')"); err == nil {
			t.Fatal("long unique column took duplicate")
		}
	})
}

func TestLongIdentifiersConverge(t *testing.T) {
	for _, table := range []string{"lng", longTable} {
		testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
			mustAuto(t, db, fkReg{longEntity(table, false)})
			fkExec(t, db, "INSERT INTO "+table+" ("+longKey+", "+longCol+") VALUES ('k1', 'kept')")
			mustAuto(t, db, fkReg{longEntity(table, true)})
			fkExec(t, db, "INSERT INTO "+table+" ("+longKey+", "+longCol+", added) VALUES ('k2', 'new', 'a')")
			if _, err := db.Exec("INSERT INTO " + table + " (" + longKey + ", " + longCol + ") VALUES ('k3', 'kept')"); err == nil {
				t.Fatal("long unique took duplicate")
			}
			var got string
			if err := db.QueryRow("SELECT " + longCol + " FROM " + table + " WHERE " + longKey + " = 'k1'").Scan(&got); err != nil || got != "kept" {
				t.Fatalf("row lost: %q %v", got, err)
			}
			assertNoDrift(t, db, fkReg{longEntity(table, true)})
			mustAuto(t, db, fkReg{longEntity(table, true)})
		})
	}
}

func TestLongIdentifierForeignKeysConverge(t *testing.T) {
	for _, tc := range []struct{ name, parentTable, parentKey, fkCol string }{
		{"long parent table", "parent_" + strings.Repeat("p", 70), "id", "p_id"},
		{"long child key column", "lfp", "id", "parent_ref_" + strings.Repeat("r", 70)},
		{"long parent key column", "lfp", "parent_key_" + strings.Repeat("k", 70), "p_id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
				parent := entity.Define("lfp", entity.EntityConfig{Table: tc.parentTable, PrimaryKey: []string{tc.parentKey}, Fields: []schema.Field{{Name: tc.parentKey, Type: schema.String, Required: true}}}.WithTimestamps(false))
				child := entity.Define("lfc", entity.EntityConfig{
					Table: "lfc", PrimaryKey: []string{"id"},
					Fields:    []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: tc.fkCol, Type: schema.String}},
					Relations: []entity.Relation{entity.BelongsTo("parent", "lfp", tc.fkCol)},
				}.WithTimestamps(false))
				checkConverges(t, db, fkReg{parent, child})
			})
		})
	}
}

func TestLongPivotColumnsConverge(t *testing.T) {
	tags := entity.Define("tags", keyedOn("tags", "id"))
	longTag := "tag_" + strings.Repeat("reference_", 7) + "id"
	tagged := func(key string) fkReg {
		return fkReg{tags, relatedTo(codeEntity("posts", key), entity.ManyToMany("tags", "tags", "post_tags", longLink, longTag))}
	}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		checkConverges(t, db, tagged("id"))
		if d != migrate.DialectPostgres {
			return
		}
		want := func(key string) string {
			return "post_tags FOREIGN KEY (" + longLink[:63] + ") REFERENCES posts(" + key + ") ON DELETE CASCADE\n" +
				"post_tags FOREIGN KEY (" + longTag[:63] + ") REFERENCES tags(id) ON DELETE CASCADE"
		}
		checkConverges(t, db, tagged("code"))
		if got := keyDefs(t, db, d); got != want("code") {
			t.Errorf("boot fks:\n%s\nwant:\n%s", got, want("code"))
		}
		applyDiff(t, db, tagged("id"))
		if got := keyDefs(t, db, d); got != want("id") {
			t.Errorf("diff fks:\n%s\nwant:\n%s", got, want("id"))
		}
	})
}
