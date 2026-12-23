package migrate_test

import (
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

// pointsAt is an entity with one foreign key per target, <target>_id, or
// the target's own name where that is a keyword.
func pointsAt(name string, targets ...string) *entity.Entity {
	cfg := entity.EntityConfig{
		Fields:  []schema.Field{{Name: "note", Type: schema.String, Default: "it's a, b"}},
		Indices: []entity.Index{{Columns: []string{"note"}}},
	}
	for _, to := range targets {
		col := to + "_id"
		if to == "order" || to == "user" {
			col = to
		}
		cfg.Fields = append(cfg.Fields, schema.Field{Name: col, Type: schema.String})
		cfg.Relations = append(cfg.Relations, entity.BelongsTo(to, to, col).OnDeleteAction(entity.OnDeleteSetNull))
	}
	return entity.Define(name, cfg)
}

var cycles = map[string]fkReg{
	"two":      {pointsAt("ca", "cb"), pointsAt("cb", "ca")},
	"itself":   {pointsAt("ca", "ca")},
	"three":    {pointsAt("ca", "cb"), pointsAt("cb", "cc"), pointsAt("cc", "ca", "cc")},
	"crossed":  {pointsAt("ca", "cb", "cc"), pointsAt("cb", "ca", "cc"), pointsAt("cc", "ca", "cb")},
	"beside":   {pointsAt("ca", "cb", "cd"), pointsAt("cb", "ca"), pointsAt("cc", "ca"), pointsAt("cd")},
	"keywords": {pointsAt("order", "user"), pointsAt("user", "order")},
	"long": {
		pointsAt("a_table_with_a_name_that_leaves_no_room_for_a_column", "b_table_with_a_name_that_leaves_no_room_for_a_column", "b_table_with_a_name_that_leaves_no_room_for_a_colony"),
		pointsAt("b_table_with_a_name_that_leaves_no_room_for_a_column", "a_table_with_a_name_that_leaves_no_room_for_a_column"),
		pointsAt("b_table_with_a_name_that_leaves_no_room_for_a_colony", "a_table_with_a_name_that_leaves_no_room_for_a_column"),
	},
	"one-way": {pointsAt("ca", "cb"), pointsAt("cb")},
}

func forEachCycle(t *testing.T, fn func(t *testing.T, db *sql.DB, d migrate.Dialect, reg fkReg)) {
	for name, reg := range cycles {
		t.Run(name, func(t *testing.T) {
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) { fn(t, db, d, reg) })
		})
	}
}

// foreignKeys lists what reg's tables hold in db, each with what makes it
// another one: its catalog row on Postgres, the table's text on SQLite.
func foreignKeys(t *testing.T, db *sql.DB, d migrate.Dialect, reg fkReg) []string {
	t.Helper()
	q := `SELECT sql, '' FROM sqlite_master WHERE type = 'table' AND name = $1`
	if d == migrate.DialectPostgres {
		q = `SELECT conrelid::regclass || '.' || conname, pg_get_constraintdef(oid) || oid FROM pg_constraint
			WHERE contype = 'f' AND conrelid = to_regclass(quote_ident($1)) ORDER BY conname`
	}
	var out []string
	for _, e := range reg {
		rows, err := db.Query(q, e.GetTable())
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var name, def string
			if err := rows.Scan(&name, &def); err != nil {
				t.Fatal(err)
			}
			out = append(out, name+" "+def)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// checkForeignKeys fails unless every foreign key of reg refuses an id that
// is nobody's and takes one that is somebody's.
func checkForeignKeys(t *testing.T, db *sql.DB, d migrate.Dialect, reg fkReg) {
	t.Helper()
	for _, e := range reg {
		fkExec(t, db, fmt.Sprintf(`INSERT INTO "%s" (id) VALUES ('1')`, e.GetTable()))
	}
	for _, e := range reg {
		for _, rel := range e.Config.Relations {
			set := fmt.Sprintf(`UPDATE "%s" SET "%s" = `, e.GetTable(), rel.ForeignKey[0])
			fkExec(t, db, set+"'1'")
			if _, err := db.Exec(set + "'nobody'"); err == nil && d == migrate.DialectPostgres {
				t.Errorf("%s.%s took an id that %s does not have", e.GetTable(), rel.ForeignKey[0], rel.Entity)
			}
		}
	}
	noDifference(t, db, reg)
}

func TestAutoMigrateCreatesTablesThatPointAtEachOther(t *testing.T) {
	forEachCycle(t, func(t *testing.T, db *sql.DB, d migrate.Dialect, reg fkReg) {
		if err := migrate.AutoMigrate(db, reg); err != nil {
			t.Fatal(err)
		}
		before := foreignKeys(t, db, d, reg)
		if err := migrate.AutoMigrate(db, reg); err != nil {
			t.Fatalf("the second boot: %v", err)
		}
		if after := foreignKeys(t, db, d, reg); !slices.Equal(before, after) {
			t.Errorf("the second boot changed the foreign keys from\n%v\nto\n%v", before, after)
		}
		checkForeignKeys(t, db, d, reg)
	})
}

func rekeyed(key string, e *entity.Entity) *entity.Entity {
	e.Config.Fields = append(e.Config.Fields, schema.Field{Name: "code", Type: schema.String, Required: true})
	e.Config.PrimaryKey = []string{key}
	return e
}

const (
	longA = "a_table_with_a_name_that_leaves_no_room_for_a_column"
	longB = "b_table_with_a_name_that_leaves_no_room_for_a_column"
)

// oneKeyOntoCode fails unless table holds one foreign key, onto the code of
// another.
func oneKeyOntoCode(t *testing.T, db *sql.DB, d migrate.Dialect, table *entity.Entity) {
	t.Helper()
	if held := foreignKeys(t, db, d, fkReg{table}); len(held) != 1 || !strings.Contains(held[0], "(code)") {
		t.Errorf("%s holds %v", table.GetTable(), held)
	}
}

// The key change of the one adds the other's foreign key back, in the boot
// that also creates the other.
func TestAutoMigrateClosesACircleOntoAChangedKey(t *testing.T) {
	for _, pair := range [][2]string{{"ca", "cb"}, {longA, longB}} {
		testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
			if err := migrate.AutoMigrate(db, fkReg{rekeyed("id", pointsAt(pair[0]))}); err != nil {
				t.Fatal(err)
			}
			reg := fkReg{rekeyed("code", pointsAt(pair[0], pair[1])), pointsAt(pair[1], pair[0])}
			if err := migrate.AutoMigrate(db, reg); err != nil {
				t.Fatal(err)
			}
			oneKeyOntoCode(t, db, d, reg[1])
		})
	}
}

// Whichever of the tables comes first, a foreign key onto a key that changes
// is added once.
// Postgres numbers a name that another table of the schema has.
func TestAKeyChangeAddsNoSecondKeyToACircle(t *testing.T) {
	db := testdb.Open(t, migrate.DialectPostgres)
	taken := entity.Define("cb_ca", entity.EntityConfig{
		Fields:    []schema.Field{{Name: "id", Type: schema.String, Required: true}},
		Relations: []entity.Relation{entity.BelongsTo("p", "cp", "id")},
		Indices:   []entity.Index{{Name: "own", Columns: []string{"id"}}},
	})
	if err := migrate.AutoMigrate(db, fkReg{rekeyed("id", pointsAt("ca")), pointsAt("cp"), taken}); err != nil {
		t.Fatal(err)
	}
	reg := fkReg{rekeyed("code", pointsAt("ca", "cb")), pointsAt("cb", "ca"), pointsAt("cp"), taken}
	if err := migrate.AutoMigrate(db, reg); err != nil {
		t.Fatal(err)
	}
	if held := foreignKeys(t, db, migrate.DialectPostgres, reg[1:2]); len(held) != 1 {
		t.Errorf("cb holds %q, want one foreign key", held)
	}
}

func TestAKeyChangeKeepsTheKeyOfALongTable(t *testing.T) {
	child := pointsAt("cb", "ca")
	child.Config.Table, child.Config.Indices = "cb_"+strings.Repeat("c", 70), nil
	reg := fkReg{rekeyed("code", pointsAt("ca")), child}
	for name, change := range map[string]func(*testing.T, *sql.DB) error{
		"boot": func(_ *testing.T, db *sql.DB) error { return migrate.AutoMigrate(db, reg) },
		"diff": func(t *testing.T, db *sql.DB) error { fkApply(t, db, mustDiff(t, db, reg)); return nil },
	} {
		t.Run(name, func(t *testing.T) {
			db := testdb.Open(t, migrate.DialectPostgres)
			if err := migrate.AutoMigrate(db, fkReg{rekeyed("id", pointsAt("ca")), child}); err != nil {
				t.Fatal(err)
			}
			if err := change(t, db); err != nil {
				t.Fatal(err)
			}
			noDifference(t, db, reg)
		})
	}
}

func TestDiffClosesACircleOntoAChangedKey(t *testing.T) {
	for _, pair := range [][2]string{{"ca", "cb"}, {"cb", "ca"}, {longA, longB}, {longB, longA}} {
		a, b := pair[0], pair[1]
		for name, before := range map[string]fkReg{
			"the relation is new": {rekeyed("id", pointsAt(a)), pointsAt(b)},
			"the relation is old": {rekeyed("id", pointsAt(a)), pointsAt(b, a)},
			"there was no key":    {pointsAt(b)},
		} {
			t.Run(a+" "+name, func(t *testing.T) {
				testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
					if len(before) == 1 {
						fkExec(t, db, "CREATE TABLE "+a+" (id TEXT, note TEXT, code TEXT)")
					}
					closeOntoCode(t, db, d, before, fkReg{rekeyed("code", pointsAt(a, b)), pointsAt(b, a)})
				})
			})
		}
	}
}

func closeOntoCode(t *testing.T, db *sql.DB, d migrate.Dialect, before, reg fkReg) {
	t.Helper()
	if err := migrate.AutoMigrate(db, before); err != nil {
		t.Fatal(err)
	}
	if d == migrate.DialectPostgres {
		fkExec(t, db, renameKeys)
	}
	fkApply(t, db, mustDiff(t, db, reg))
	oneKeyOntoCode(t, db, d, reg[1])
	noDifference(t, db, reg)
}

func noDifference(t *testing.T, db *sql.DB, reg fkReg) {
	t.Helper()
	if left := mustDiff(t, db, reg); len(left) != 0 {
		t.Errorf("a difference is left: %+v", left)
	}
}

// The key that changes is known by the name its column will have.
func TestDiffOfACircleOntoAKeyWithANewName(t *testing.T) {
	long := strings.Repeat("k", 70)
	for _, pair := range [][2]string{{"ca", "cb"}, {"cb", "ca"}} {
		for _, key := range []string{"was", long} {
			db := testdb.Open(t, migrate.DialectPostgres)
			parent := pointsAt(pair[0])
			parent.Config.Fields = append(parent.Config.Fields, schema.Field{Name: key, Type: schema.String, Required: true})
			parent.Config.PrimaryKey = []string{key}
			if err := migrate.AutoMigrate(db, fkReg{parent, pointsAt(pair[1], pair[0])}); err != nil {
				t.Fatal(err)
			}
			moved := rekeyed("code", pointsAt(pair[0], pair[1]))
			moved.Config.Fields = append(moved.Config.Fields, schema.Field{Name: strings.Replace(key, "was", "now", 1), Type: schema.String, Required: true})
			moved.Config.Renames = map[string]string{"was": "now"}
			reg := fkReg{moved, pointsAt(pair[1], pair[0])}
			changes := mustDiff(t, db, reg)
			if slices.ContainsFunc(changes, func(c migrate.SchemaChange) bool { return strings.Contains(c.Summary, "drop foreign key") }) {
				t.Errorf("drops a foreign key that a relation declares: %+v", changes)
			}
			fkApply(t, db, changes)
			oneKeyOntoCode(t, db, migrate.DialectPostgres, reg[1])
		}
	}
}

func TestChangedKeyOfACircleHasNoWayBack(t *testing.T) {
	db := testdb.Open(t, migrate.DialectPostgres)
	if err := migrate.AutoMigrate(db, cycles["two"]); err != nil {
		t.Fatal(err)
	}
	reg := fkReg{pointsAt("ca", "cb"), pointsAt("cb", "ca")}
	reg[0].Config.Relations[0].OnDelete = entity.OnDeleteCascade
	if changes := mustDiff(t, db, reg); len(changes) != 1 || changes[0].Down != "" {
		t.Errorf("the changes are %+v", changes)
	}
}

// renameKeys gives every foreign key a name nobody derives.
const renameKeys = `DO $$ DECLARE c record; BEGIN
	FOR c IN SELECT conrelid::regclass AS t, conname, oid FROM pg_constraint WHERE contype = 'f' AND connamespace = current_schema()::regnamespace LOOP
		EXECUTE format('ALTER TABLE %s RENAME CONSTRAINT %I TO by_hand_%s', c.t, c.conname, c.oid);
	END LOOP;
END $$`

func mustDiff(t *testing.T, db *sql.DB, reg fkReg) []migrate.SchemaChange {
	t.Helper()
	changes, err := migrate.DiffSchema(t.Context(), db, reg)
	if err != nil {
		t.Fatal(err)
	}
	return changes
}

// A column that was renamed leaves its foreign key the old name, which is
// the one the new column's key would get.
func TestCircleKeepsTheKeyOfARenamedColumn(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		if err := migrate.AutoMigrate(db, cycles["two"]); err != nil {
			t.Fatal(err)
		}
		ca := pointsAt("ca", "cb")
		ca.Config.Fields = append(ca.Config.Fields, schema.Field{Name: "was_cb_id", Type: schema.String})
		ca.Config.Relations = append(ca.Config.Relations, entity.BelongsTo("was", "cb", "was_cb_id").OnDeleteAction(entity.OnDeleteSetNull))
		fkExec(t, db, "ALTER TABLE ca RENAME COLUMN cb_id TO was_cb_id")
		reg := fkReg{ca, pointsAt("cb", "ca")}
		fkApply(t, db, mustDiff(t, db, reg))
		checkForeignKeys(t, db, d, reg)
	})
}

// sharedName is a circle with two foreign keys in one table, one of them of
// two columns, that Postgres would call the same.
func sharedName(person *entity.Entity) fkReg {
	x := entity.Define("x", entity.EntityConfig{
		Fields: []schema.Field{{Name: "team", Type: schema.String}, {Name: "lead", Type: schema.String}, {Name: "team_lead", Type: schema.String}},
		Relations: []entity.Relation{
			entity.BelongsTo("o", "org", "team", "lead"), entity.BelongsTo("p", "person", "team_lead"),
		},
		Indices: []entity.Index{{Name: "x_by_org", Columns: []string{"team", "lead"}}},
	})
	org := pointsAt("org", "x")
	org.Config.Fields = append(org.Config.Fields,
		schema.Field{Name: "region", Type: schema.String, Required: true}, schema.Field{Name: "num", Type: schema.String, Required: true})
	org.Config.PrimaryKey = []string{"region", "num"}
	return fkReg{x, org, person}
}

func TestCircleKeysThatShareAName(t *testing.T) {
	boot := func(t *testing.T, db *sql.DB, _ migrate.Dialect, reg fkReg) {
		if err := migrate.AutoMigrate(db, reg); err != nil {
			t.Fatal(err)
		}
	}
	diff := func(t *testing.T, db *sql.DB, _ migrate.Dialect, reg fkReg) { fkApply(t, db, mustDiff(t, db, reg)) }
	for how, make := range map[string]func(t *testing.T, db *sql.DB, d migrate.Dialect, reg fkReg){
		"boot": boot,
		"diff": diff,
		"boot that changes a key": func(t *testing.T, db *sql.DB, d migrate.Dialect, reg fkReg) {
			if d == migrate.DialectPostgres {
				fkExec(t, db, "CREATE TABLE org (id TEXT PRIMARY KEY, note TEXT, region TEXT NOT NULL, num TEXT NOT NULL, x_id TEXT)")
			}
			boot(t, db, d, reg)
			diff(t, db, d, reg) // boot adds no foreign key to a table that was there
		},
		"generated": func(t *testing.T, db *sql.DB, d migrate.Dialect, reg fkReg) {
			genDown(t, db, d, genChain(t, db, d, migrate.Plan{Registry: reg}, migrate.Plan{Registry: fkReg{}}))
		},
	} {
		for name, reg := range map[string]fkReg{"both wait": sharedName(pointsAt("person", "x")), "one waits": sharedName(pointsAt("person"))} {
			t.Run(name+" "+how, func(t *testing.T) {
				testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
					make(t, db, d, reg)
					if held := foreignKeys(t, db, d, reg[:1]); d == migrate.DialectPostgres && len(held) != 2 {
						t.Errorf("x holds %v", held)
					}
					noDifference(t, db, reg)
				})
			})
		}
	}
}

// A database that boot made gets migrations later.
func TestGeneratedMigrationOverTablesFromBoot(t *testing.T) {
	forEachCycle(t, func(t *testing.T, db *sql.DB, d migrate.Dialect, reg fkReg) {
		if err := migrate.AutoMigrate(db, reg); err != nil {
			t.Fatal(err)
		}
		before := foreignKeys(t, db, d, reg)
		genChain(t, db, d, migrate.Plan{Registry: reg})
		if after := foreignKeys(t, db, d, reg); len(after) != len(before) {
			t.Errorf("the foreign keys were\n%v\nand are\n%v", before, after)
		}
		checkForeignKeys(t, db, d, reg)
	})
}

func TestCircleThroughAnUnmanagedTable(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		fkExec(t, db, "CREATE TABLE cb (id TEXT PRIMARY KEY, ca_id TEXT)")
		theirs := pointsAt("cb", "ca")
		theirs.Config.Unmanaged = true
		reg := fkReg{pointsAt("ca", "cb"), theirs}
		up, _, _, err := migrate.GeneratePlan(migrate.Plan{Registry: reg}, migrate.SchemaSnapshot{}, d)
		if err != nil || strings.Contains(up, "ALTER TABLE cb") {
			t.Errorf("generated for a table that is not managed: %v\n%s", err, up)
		}
		fkApply(t, db, mustDiff(t, db, reg))
		noDifference(t, db, reg)
	})
}

// The snapshot of a table whose new column waits for its NOT NULL still
// holds the foreign keys that waited for the other table.
func TestSnapshotKeepsACircleThroughANewRequiredColumn(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		more := pointsAt("ca", "cb")
		more.Config.Fields = append(more.Config.Fields, schema.Field{Name: "rank", Type: schema.Int, Required: true})
		genChain(t, db, d, migrate.Plan{Registry: cycles["two"]}, migrate.Plan{Registry: fkReg{more, pointsAt("cb", "ca")}}, migrate.Plan{Registry: fkReg{}})
	})
}

// Only a key that has to wait is written apart from its table.
func TestOtherForeignKeysStayInTheirTable(t *testing.T) {
	adds := func(sql string) int { return strings.Count(sql, "ADD CONSTRAINT") }
	// On the way back a key also waits for a table dropped with the circle.
	waiting := map[string][2]int{"two": {2, 2}, "three": {3, 3}, "crossed": {6, 6}, "beside": {2, 3}, "keywords": {2, 2}, "long": {4, 4}}
	for name, reg := range cycles {
		for _, d := range []migrate.Dialect{migrate.DialectSQLite, migrate.DialectPostgres} {
			up, _, made, err := migrate.GeneratePlan(migrate.Plan{Registry: reg}, migrate.SchemaSnapshot{}, d)
			if err != nil {
				t.Fatal(err)
			}
			_, down, _, err := migrate.GeneratePlan(migrate.Plan{Registry: fkReg{}}, made, d)
			if err != nil {
				t.Fatal(err)
			}
			want := [2]int{}
			if d == migrate.DialectPostgres {
				want = waiting[name]
			}
			if got := [2]int{adds(up), adds(down)}; got != want {
				t.Errorf("%s on %s adds %v foreign keys apart, up and down, want %v:\n%s\n%s", name, d, got, want, up, down)
			}
		}
	}
}

func TestCircleInAnotherSchema(t *testing.T) {
	db := testdb.Open(t, migrate.DialectPostgres)
	side := pgtest.SideSchema(t, db, "_side")
	reg := fkReg{pointsAt("ca", "cb"), pointsAt("cb", "ca")}
	for _, e := range reg {
		e.Config.Table = side + "." + e.Config.Name
	}
	made := genChain(t, db, migrate.DialectPostgres, migrate.Plan{Registry: reg}, migrate.Plan{Registry: fkReg{}})
	genDown(t, db, migrate.DialectPostgres, made)
	noDifference(t, db, reg)
}

// One of the tables can be there already, without the relation that closes
// the circle.
func TestDiffClosesACircleOntoTablesThatAreThere(t *testing.T) {
	forEachCycle(t, func(t *testing.T, db *sql.DB, d migrate.Dialect, reg fkReg) {
		cascade := map[migrate.Dialect]string{migrate.DialectPostgres: " CASCADE"}[d]
		for _, there := range reg {
			t.Run(there.GetName(), func(t *testing.T) {
				for _, e := range reg {
					fkExec(t, db, fmt.Sprintf(`DROP TABLE IF EXISTS "%s"%s`, e.GetTable(), cascade))
				}
				if err := migrate.AutoMigrate(db, fkReg{pointsAt(there.GetName())}); err != nil {
					t.Fatal(err)
				}
				changes := mustDiff(t, db, reg)
				fkApply(t, db, changes)
				checkForeignKeys(t, db, d, reg)
				if d == migrate.DialectPostgres {
					undo(t, db, changes, reg)
				}
			})
		}
	})
}

// undo runs what takes changes back, last first, and fails if a foreign key
// of reg is left.
func undo(t *testing.T, db *sql.DB, changes []migrate.SchemaChange, reg fkReg) {
	t.Helper()
	for _, c := range slices.Backward(changes) {
		if c.Down != "" {
			fkExec(t, db, c.Down)
		}
	}
	if left := foreignKeys(t, db, migrate.DialectPostgres, reg); len(left) != 0 {
		t.Errorf("left: %v", left)
	}
}

func TestGeneratedMigrationOfTablesThatPointAtEachOther(t *testing.T) {
	forEachCycle(t, func(t *testing.T, db *sql.DB, d migrate.Dialect, reg fkReg) {
		none := func(t *testing.T) {
			t.Helper()
			if left := foreignKeys(t, db, d, reg); len(left) != 0 {
				t.Errorf("left: %v", left)
			}
		}
		made := genChain(t, db, d, migrate.Plan{Registry: reg})
		checkForeignKeys(t, db, d, reg)
		indexes := func() (names []string) {
			for _, e := range reg {
				names = append(names, indexNames(t, db, d, e.GetTable())...)
			}
			return names
		}
		indexed := indexes()
		genDown(t, db, d, made)
		none(t)

		dropped := genChain(t, db, d, migrate.Plan{Registry: reg}, migrate.Plan{Registry: fkReg{}})
		none(t)
		if drops := migrate.DestructiveDrops("-- +migrate Up\n" + dropped[1].Up); len(drops) != len(reg) {
			t.Errorf("the warning names %v", drops)
		}
		genDown(t, db, d, dropped)
		checkForeignKeys(t, db, d, reg)
		if held := indexes(); !slices.Equal(held, indexed) {
			t.Errorf("the indexes were %v and are %v", indexed, held)
		}
	})
}
