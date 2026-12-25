package migrate_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

// The 63-byte fix re-keyed live columns and key columns but not foreign
// keys: Postgres reports a key's columns, referenced table and referenced
// columns by their cut names, so a converged schema with a parent table,
// a parent key column or a child key column past 63 bytes diffed as "add foreign key" plus a destructive "drop
// foreign key" on every run, and a no-pending-changes gate never passed.
func TestLongIdentifierForeignKeysConverge(t *testing.T) {
	longParent := "parent_" + strings.Repeat("p", 70)
	longFK := "parent_ref_" + strings.Repeat("r", 70)
	longParentKey := "parent_key_" + strings.Repeat("k", 70)
	cases := []struct{ name, parentTable, parentKey, fkCol string }{
		{"long parent table", longParent, "id", "p_id"},
		{"long child key column", "lfp", "id", longFK},
		{"long parent key column", "lfp", longParentKey, "p_id"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
				parent := entity.Define("lfp", entity.EntityConfig{
					Table:      tc.parentTable,
					Fields:     []schema.Field{{Name: tc.parentKey, Type: schema.String, Required: true}},
					PrimaryKey: []string{tc.parentKey},
				}.WithTimestamps(false))
				child := entity.Define("lfc", entity.EntityConfig{
					Table:      "lfc",
					Fields:     []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: tc.fkCol, Type: schema.String}},
					PrimaryKey: []string{"id"},
					Relations:  []entity.Relation{entity.BelongsTo("parent", "lfp", tc.fkCol)},
				}.WithTimestamps(false))
				reg := fkReg{parent, child}
				checkConverges(t, db, reg)
			})
		})
	}
}

// checkConverges boots reg three times and wants DiffSchema to find nothing.
func checkConverges(t *testing.T, db *sql.DB, reg fkReg) {
	t.Helper()
	for i := range 3 {
		if err := migrate.AutoMigrate(db, reg); err != nil {
			t.Fatalf("boot %d: %v", i+1, err)
		}
	}
	changes, err := migrate.DiffSchema(context.Background(), db, reg)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 0 {
		var s []string
		for _, c := range changes {
			s = append(s, c.Summary)
		}
		t.Fatalf("DiffSchema on a converged schema proposed %d change(s): %s", len(changes), strings.Join(s, "; "))
	}
}

// A generated pivot's columns were compared by their whole names with the
// ones Postgres had cut to 63 bytes, so the app booted once and then never
// again: column "...": declared TEXT, stored "".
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
			t.Errorf("foreign keys after a boot with posts keyed on code:\n%s\nwant:\n%s", got, want("code"))
		}
		changes, err := migrate.DiffSchema(context.Background(), db, tagged("id"))
		if err != nil {
			t.Fatal(err)
		}
		fkApply(t, db, changes)
		if got := keyDefs(t, db, d); got != want("id") {
			t.Errorf("foreign keys after DiffSchema keys posts on id:\n%s\nwant:\n%s", got, want("id"))
		}
	})
}
