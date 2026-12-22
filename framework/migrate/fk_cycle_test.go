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

// pointsAt is an entity with one foreign key per target, <target>_id.
func pointsAt(name string, targets ...string) *entity.Entity {
	cfg := entity.EntityConfig{Fields: []schema.Field{{Name: "note", Type: schema.String, Default: "it's a, b"}}}
	for _, to := range targets {
		col := strings.ReplaceAll(to, ".", "_") + "_id"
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
			set := fmt.Sprintf(`UPDATE "%s" SET %s = `, e.GetTable(), rel.ForeignKey[0])
			fkExec(t, db, set+"'1'")
			if _, err := db.Exec(set + "'nobody'"); err == nil && d == migrate.DialectPostgres {
				t.Errorf("%s.%s took an id that %s does not have", e.GetTable(), rel.ForeignKey[0], rel.Entity)
			}
		}
	}
	if changes, err := migrate.DiffSchema(t.Context(), db, reg); err != nil || len(changes) != 0 {
		t.Errorf("a difference is left: %+v, %v", changes, err)
	}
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

// The key change of the one adds the other's foreign key back, in the boot
// that also creates the other.
func TestAutoMigrateClosesACircleOntoAChangedKey(t *testing.T) {
	keyed := func(key string, targets ...string) *entity.Entity {
		e := pointsAt("ca", targets...)
		e.Config.Fields = append(e.Config.Fields, schema.Field{Name: "code", Type: schema.String, Required: true})
		e.Config.PrimaryKey = []string{key}
		return e
	}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		if err := migrate.AutoMigrate(db, fkReg{keyed("id")}); err != nil {
			t.Fatal(err)
		}
		reg := fkReg{keyed("code", "cb"), pointsAt("cb", "ca")}
		if err := migrate.AutoMigrate(db, reg); err != nil {
			t.Fatal(err)
		}
		if held := foreignKeys(t, db, d, reg[1:]); len(held) != 1 || !strings.Contains(held[0], "ca(code)") {
			t.Errorf("cb holds %v", held)
		}
	})
}

// Only a key that has to wait is written apart from its table.
func TestOtherForeignKeysStayInTheirTable(t *testing.T) {
	for name, reg := range cycles {
		for _, d := range []migrate.Dialect{migrate.DialectSQLite, migrate.DialectPostgres} {
			up, _, _, err := migrate.GeneratePlan(migrate.Plan{Registry: reg}, migrate.SchemaSnapshot{}, d)
			if err != nil {
				t.Fatal(err)
			}
			waits := d == migrate.DialectPostgres && name != "itself" && name != "one-way"
			if strings.Contains(up, "ALTER TABLE") != waits {
				t.Errorf("%s on %s:\n%s", name, d, up)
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
	if changes, err := migrate.DiffSchema(t.Context(), db, reg); err != nil || len(changes) != 0 {
		t.Errorf("a difference is left: %+v, %v", changes, err)
	}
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
				changes, err := migrate.DiffSchema(t.Context(), db, reg)
				if err != nil {
					t.Fatal(err)
				}
				fkApply(t, db, changes)
				checkForeignKeys(t, db, d, reg)
			})
		}
	})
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
		genDown(t, db, d, made)
		none(t)

		dropped := genChain(t, db, d, migrate.Plan{Registry: reg}, migrate.Plan{Registry: fkReg{}})
		none(t)
		if drops := migrate.DestructiveDrops("-- +migrate Up\n" + dropped[1].Up); len(drops) != len(reg) {
			t.Errorf("the warning names %v", drops)
		}
		genDown(t, db, d, dropped)
		checkForeignKeys(t, db, d, reg)
	})
}
