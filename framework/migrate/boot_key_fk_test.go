package migrate_test

import (
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

// enforcingDB is a new SQLite database whose one connection enforces foreign
// keys.
func enforcingDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+t.TempDir()+"/x.db?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	return db
}

func bootEnforcing(t *testing.T, db *sql.DB, reg fkReg) {
	t.Helper()
	if err := migrate.AutoMigrate(db, reg); err != nil {
		t.Fatal(err)
	}
	stillEnforces(t, db)
}

func stillEnforces(t *testing.T, db *sql.DB) {
	t.Helper()
	var enforced, legacy bool
	if err := db.QueryRow(`SELECT f.foreign_keys, l.legacy_alter_table FROM pragma_foreign_keys f, pragma_legacy_alter_table l`).Scan(&enforced, &legacy); err != nil {
		t.Fatal(err)
	}
	if !enforced || legacy {
		t.Errorf("the connection went back with foreign_keys = %v, legacy_alter_table = %v", enforced, legacy)
	}
}

// refusesNobody fails unless every foreign key of reg takes the key of a row
// that is there and refuses one that is nobody's.
func refusesNobody(t *testing.T, db *sql.DB, reg fkReg) {
	t.Helper()
	key := map[string]string{}
	for _, e := range reg {
		key[e.GetTable()] = "1"
		cols, vals := "id", "'1'"
		if e.KeyColumns()[0] == "code" {
			cols, vals, key[e.GetTable()] = "id, code", "'1', 'c'", "c"
		}
		fkExec(t, db, "INSERT INTO "+query.MustIdent(e.GetTable())+" ("+cols+") VALUES ("+vals+")")
	}
	for _, e := range reg {
		for _, rel := range e.Config.Relations {
			set := fmt.Sprintf("UPDATE %s SET %s = ", e.GetTable(), rel.ForeignKey[0])
			fkExec(t, db, set+"'"+key[rel.Entity]+"'")
			if _, err := db.Exec(set + "'nobody'"); err == nil {
				t.Errorf("%s.%s took a key that %s does not have", e.GetTable(), rel.ForeignKey[0], rel.Entity)
			}
		}
	}
}

// SQLite rebuilds a table to change its key. With foreign keys on, that
// failed at every start when the table referenced itself, or one that the
// same boot had yet to create.
func TestBootChangesTheKeyOfATableInACircle(t *testing.T) {
	for name, c := range map[string]struct{ before, after fkReg }{
		"itself":                {fkReg{rekeyed("id", pointsAt("ca", "ca"))}, fkReg{rekeyed("code", pointsAt("ca", "ca"))}},
		"itself, then a circle": {fkReg{rekeyed("id", pointsAt("ca", "ca"))}, fkReg{rekeyed("code", pointsAt("ca", "cb")), pointsAt("cb", "ca")}},
		"itself and a circle":   {fkReg{rekeyed("id", pointsAt("ca", "ca"))}, fkReg{rekeyed("code", pointsAt("ca", "ca", "cb")), pointsAt("cb", "ca")}},
		"a table that is new":   {fkReg{rekeyed("id", pointsAt("cz"))}, fkReg{rekeyed("code", pointsAt("cz", "cb")), pointsAt("cb", "cz")}},
		"tables that are there": {fkReg{rekeyed("id", pointsAt("ca")), rekeyed("id", pointsAt("cb"))}, fkReg{rekeyed("code", pointsAt("ca", "cb")), rekeyed("code", pointsAt("cb", "ca"))}},
		"nothing":               {fkReg{rekeyed("id", pointsAt("ca"))}, fkReg{rekeyed("code", pointsAt("ca"))}},
	} {
		t.Run(name, func(t *testing.T) {
			db := enforcingDB(t)
			bootEnforcing(t, db, c.before)
			bootEnforcing(t, db, c.after)
			made := foreignKeys(t, db, migrate.DialectSQLite, c.after)
			bootEnforcing(t, db, c.after)
			if again := foreignKeys(t, db, migrate.DialectSQLite, c.after); !slices.Equal(made, again) {
				t.Errorf("the next boot changed the tables from\n%v\nto\n%v", made, again)
			}
			refusesNobody(t, db, c.after)
			left := slices.DeleteFunc(mustDiff(t, db, c.after), func(c migrate.SchemaChange) bool {
				return c.Summary == "ca: drop column ca_id" // boot drops no column
			})
			if len(left) > 0 {
				t.Errorf("a difference is left: %+v", left)
			}
		})
	}
}

// A boot that has foreign keys off compares the rows that reference nothing.
func TestBootThatChangesAKeyRefusesOrphans(t *testing.T) {
	db := enforcingDB(t)
	reg := fkReg{rekeyed("id", pointsAt("own", "own")), pointsAt("ca"), pointsAt("cb", "ca")}
	if err := migrate.AutoMigrate(db, reg); err != nil {
		t.Fatal(err)
	}
	fkExec(t, db, "PRAGMA foreign_keys=off", "INSERT INTO cb (id, ca_id) VALUES ('old', 'nobody')", "PRAGMA foreign_keys=on")
	reg[0] = rekeyed("code", pointsAt("own", "own"))
	const orphan = "INSERT INTO cb (id, ca_id) VALUES ('new', 'nobody')"
	for name, up := range map[string][]string{
		"one more":                   {orphan},
		"one in place of an old one": {"DELETE FROM cb WHERE id = 'old'; INSERT INTO cb (id) VALUES ('other')", orphan},
	} {
		if err := bootWith(t, db, reg, up...); err == nil || !strings.Contains(err.Error(), "cb → ca (row 2)") {
			t.Errorf("%s: %v, want a refusal that names cb → ca (row 2)", name, err)
		}
		stillEnforces(t, db)
	}
	if d := mustDiff(t, db, reg); len(d) != 1 || !strings.Contains(d[0].Summary, "change primary key") {
		t.Errorf("the refused boots left %+v, want the key change still to come", d)
	}
	if err := bootWith(t, db, reg, "INSERT INTO ca (id) VALUES ('1')"); err != nil {
		t.Errorf("a row that references nothing: %v", err)
	}
	stillEnforces(t, db)
}

func bootWith(t *testing.T, db *sql.DB, reg fkReg, routines ...string) error {
	t.Helper()
	plan := migrate.Plan{Registry: reg}
	for i, up := range routines {
		plan.Routines = append(plan.Routines, migrate.Routine{Name: fmt.Sprint("rows", i), Up: up})
	}
	return migrate.AutoMigratePlanContext(t.Context(), db, plan)
}

// Foreign keys stay on for a boot that can change its keys with them on, so
// that what its routines do cascades and is refused as ever.
func TestBootKeepsForeignKeysOnWhereItCan(t *testing.T) {
	for name, key := range map[string]string{"no key change": "id", "a key change": "code"} {
		t.Run(name, func(t *testing.T) {
			db := enforcingDB(t)
			children := pointsAt("cb", "ca")
			children.Config.Relations[0].OnDelete = entity.OnDeleteCascade
			bootEnforcing(t, db, fkReg{rekeyed("id", pointsAt("own", "ca")), pointsAt("ca"), children})
			fkExec(t, db, "INSERT INTO ca (id) VALUES ('1')", "INSERT INTO cb (id, ca_id) VALUES ('1', '1')",
				"CREATE TABLE p (id TEXT PRIMARY KEY, other TEXT)", "CREATE TABLE c (id TEXT PRIMARY KEY, p TEXT REFERENCES p(other))")
			reg := fkReg{rekeyed(key, pointsAt("own", "ca")), pointsAt("ca"), children}
			if err := bootWith(t, db, reg, "INSERT INTO cb (id, ca_id) VALUES ('2', 'nobody')"); err == nil || !strings.Contains(err.Error(), "migrate routine rows0: ") {
				t.Errorf("a routine that adds an orphan: %v, want its own error", err)
			}
			if err := bootWith(t, db, reg, "DELETE FROM ca"); err != nil {
				t.Fatal(err)
			}
			var left int
			if err := db.QueryRow("SELECT COUNT(*) FROM cb").Scan(&left); err != nil || left != 0 {
				t.Errorf("%d children outlived their parent: %v", left, err)
			}
		})
	}
}

// Boot reads no table that somebody else keeps, which may be gone, elsewhere or
// without the key.
func TestBootChangesTheKeyUnderAnUnmanagedParent(t *testing.T) {
	parent, elsewhere := pointsAt("ca"), entity.Define("events", keyedOn("analytics.events", "id"))
	parent.Config.Unmanaged, elsewhere.Config.Unmanaged = true, true
	for name, made := range map[string]string{
		"absent": "SELECT 1", "there": "CREATE TABLE ca (id TEXT PRIMARY KEY)", "there without the key": "CREATE TABLE ca (id TEXT)",
		"a broken view": "CREATE TABLE cb (id TEXT); CREATE VIEW ca AS SELECT id FROM cb; DROP TABLE cb",
	} {
		t.Run(name, func(t *testing.T) {
			db := enforcingDB(t)
			fkExec(t, db, made)
			bootEnforcing(t, db, fkReg{rekeyed("id", pointsAt("own", "ca")), parent, elsewhere})
			reg := fkReg{rekeyed("code", pointsAt("own", "ca")), parent, elsewhere}
			bootEnforcing(t, db, reg)
			if left := mustDiff(t, db, reg); len(left) != 0 {
				t.Errorf("%+v", left)
			}
		})
	}
}

// Boot leaves a connection that enforces no foreign keys as it is.
func TestBootThatChangesAKeyTurnsNoForeignKeysOn(t *testing.T) {
	db := enforcingDB(t)
	fkExec(t, db, "PRAGMA foreign_keys=off")
	for _, key := range []string{"id", "code"} {
		if err := migrate.AutoMigrate(db, fkReg{rekeyed(key, pointsAt("ca", "ca"))}); err != nil {
			t.Fatal(err)
		}
	}
	var on bool
	if err := db.QueryRow("PRAGMA foreign_keys").Scan(&on); err != nil || on {
		t.Errorf("foreign_keys = %v, %v after boot, want off as before", on, err)
	}
}
