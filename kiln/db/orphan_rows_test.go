package db_test

import (
	"database/sql"
	"slices"
	"testing"

	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/kiln/db"
)

func belongsTo(entity, key string) framework.Relation {
	return framework.Relation{Type: framework.RelManyToOne, Name: key + "_of", Entity: entity, ForeignKey: []string{key}}
}

func notesRegistry(countType schema.FieldType, parents []string, relations ...framework.Relation) *framework.Registry {
	app := framework.NewApp()
	for _, p := range parents {
		app.Entity(p, framework.EntityConfig{Fields: []schema.Field{{Name: "name", Type: schema.String}}})
	}
	app.Entity("notes", framework.EntityConfig{
		Fields: []schema.Field{
			{Name: "count", Type: countType}, {Name: "author_id", Type: schema.String}, {Name: "editor_id", Type: schema.String},
		},
		Relations: relations,
	})
	return app.Registry
}

func strs(t *testing.T, d *sql.DB, q string) []string {
	t.Helper()
	rows, err := d.Query(q)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

type orphanEdit struct{ before, after *framework.Registry }

// An edit used to give a table its foreign key over a row that names no
// parent. A save that sent the row back unchanged was then refused.
func TestOrphanRowsWaitForTheirForeignKey(t *testing.T) {
	both, authors := []string{"authors", "people"}, belongsTo("authors", "author_id")
	editor := belongsTo("authors", "editor_id")
	fits := notesRegistry(schema.Float, both, authors, editor)
	for name, edit := range map[string]orphanEdit{
		"relations added": {notesRegistry(schema.String, both), notesRegistry(schema.String, both, authors, editor)},
		"relations added and a field retyped": {
			notesRegistry(schema.String, both), notesRegistry(schema.Int, both, authors, editor),
		},
		"parent added": {
			notesRegistry(schema.String, both[1:], authors, editor), notesRegistry(schema.String, both, authors, editor),
		},
		"relation given another target": {
			notesRegistry(schema.String, both, belongsTo("people", "author_id")), notesRegistry(schema.String, both, authors, editor),
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := edit.database(t)
			converge(t, d, edit, "editor_id")
			if _, err := d.Exec(`UPDATE notes SET count = count, author_id = author_id`); err != nil {
				t.Errorf("the row cannot be saved as it is: %v", err)
			}
			if got := strs(t, d, `SELECT id || count || author_id FROM notes`); !slices.Equal(got, []string{"n17p1"}) {
				t.Errorf("notes = %q, want the row from before the edit", got)
			}

			// Once the parent is there, the next rebuild adds the key.
			mustExec(t, d, `INSERT INTO authors (id, name) VALUES ('p1', 'ada')`)
			converge(t, d, orphanEdit{edit.after, fits}, "author_id", "editor_id")
		})
	}
}

func (e orphanEdit) database(t *testing.T) *sql.DB {
	t.Helper()
	d, cleanup, err := db.EphemeralSQLite("kiln-orphans")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	if err := db.Migrate(d, e.before); err != nil {
		t.Fatal(err)
	}
	mustExec(t, d, `INSERT INTO people (id, name) VALUES ('p1', 'ada')`)
	mustExec(t, d, `INSERT INTO notes (id, count, author_id) VALUES ('n1', '7', 'p1')`)
	return d
}

func converge(t *testing.T, d *sql.DB, e orphanEdit, keys ...string) {
	t.Helper()
	if err := db.Converge(d, e.before, e.after); err != nil {
		t.Fatal(err)
	}
	if got := strs(t, d, `SELECT "from" FROM pragma_foreign_key_list('notes') ORDER BY 1`); !slices.Equal(got, keys) {
		t.Errorf("foreign keys on %q, want %q", got, keys)
	}
	if notes := e.after.All()["notes"]; len(notes.Config.Relations) != 2 {
		t.Errorf("the edit left notes the relations %v, want both", notes.Config.Relations)
	}
}

func mustExec(t *testing.T, d *sql.DB, stmt string) {
	t.Helper()
	if _, err := d.Exec(stmt); err != nil {
		t.Fatal(err)
	}
}
