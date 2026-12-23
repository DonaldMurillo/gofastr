package migrate_test

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

// currentSchema is the schema a bare table name lands in.
func currentSchema(t *testing.T, db *sql.DB, d migrate.Dialect) string {
	t.Helper()
	if d == migrate.DialectSQLite {
		return "main"
	}
	var name string
	if err := db.QueryRow(`SELECT current_schema()`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	return name
}

// A foreign key onto a table another program owns was read back under the
// name Postgres reports, so a target declared as schema.table, or past 63
// bytes, never matched: DiffSchema added the key and dropped it on every run,
// and a pivot refused the second boot.
func TestForeignKeyOntoAnUnmanagedTableConverges(t *testing.T) {
	long := "parent_" + strings.Repeat("p", 70)
	external := func(name, table string) *entity.Entity {
		ent := entity.Define(name, keyedOn(table, "id"))
		ent.Config.Unmanaged = true
		return ent
	}
	kid := refsTo("kids", "parents")
	tied := relatedTo(refsTo("kids"), entity.ManyToMany("linked", "parents", "links", "left_id", "right_id"))
	for name, c := range map[string]func(schema string) (string, fkReg){
		"schema named":        func(s string) (string, fkReg) { return "parents", fkReg{external("parents", s+".parents"), kid} },
		"past 63 bytes":       func(string) (string, fkReg) { return long, fkReg{external("parents", long), kid} },
		"both":                func(s string) (string, fkReg) { return long, fkReg{external("parents", s+"."+long), kid} },
		"pivot, schema named": func(s string) (string, fkReg) { return "parents", fkReg{external("parents", s+".parents"), tied} },
		"pivot, past 63":      func(string) (string, fkReg) { return long, fkReg{external("parents", long), tied} },
		"beside its managed twin": func(s string) (string, fkReg) {
			return "", fkReg{external("mirror", s+".parents"), entity.Define("parents", keyedOn("parents", "id")), kid}
		},
		"the managed one names the schema": func(s string) (string, fkReg) {
			return "", fkReg{external("mirror", "parents"), entity.Define("parents", keyedOn(s+".parents", "id")), kid}
		},
		"beside another external name": func(s string) (string, fkReg) {
			return "parents", fkReg{external("mirror", s+".parents"), external("parents", "parents"), kid}
		},
	} {
		t.Run(name, func(t *testing.T) {
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
				table, reg := c(currentSchema(t, db, d))
				if table != "" {
					fkExec(t, db, "CREATE TABLE "+table+" (id TEXT PRIMARY KEY NOT NULL)")
				}
				checkConverges(t, db, reg)
				wantKeyWarnings(t, db, "again", reg)
			})
		})
	}
}
