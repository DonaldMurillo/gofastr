package live_test

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/protocol"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

// query returns every row of q, each as its values joined by a space.
func query(t *testing.T, d *sql.DB, q string, args ...any) []string {
	t.Helper()
	rows, err := d.Query(q, args...)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for rows.Next() {
		vals := make([]any, len(cols))
		for i := range vals {
			vals[i] = new(any)
		}
		if err := rows.Scan(vals...); err != nil {
			t.Fatal(err)
		}
		words := make([]string, len(vals))
		for i, v := range vals {
			words[i] = fmt.Sprint(*v.(*any))
		}
		out = append(out, strings.Join(words, " "))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// databaseOf describes every table of the world: its columns, foreign keys, unique
// keys, and its rows without the timestamps a re-derive stamps anew.
func databaseOf(t *testing.T, d *sql.DB) string {
	t.Helper()
	var b strings.Builder
	for _, table := range query(t, d, `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' AND name NOT LIKE 'gofastr_%' ORDER BY name`) {
		fmt.Fprintf(&b, "table %s\n", table)
		var cols []string
		for _, c := range query(t, d, `SELECT name FROM pragma_table_info(?) ORDER BY name`, table) {
			if c != "created_at" && c != "updated_at" {
				cols = append(cols, `"`+c+`"`)
			}
		}
		for _, q := range []string{
			`SELECT 'column', name, type, "notnull", dflt_value, pk FROM pragma_table_info(?) ORDER BY name`,
			`SELECT 'key', "from", "table", "to" FROM pragma_foreign_key_list(?) ORDER BY "from"`,
			`SELECT 'unique', group_concat(c.name) FROM pragma_index_list(?) i, pragma_index_info(i.name) c WHERE i."unique" GROUP BY i.name ORDER BY 2`,
		} {
			for _, line := range query(t, d, q, table) {
				fmt.Fprintln(&b, " ", line)
			}
		}
		for _, line := range query(t, d, `SELECT 'row', `+strings.Join(cols, ", ")+` FROM "`+table+`" ORDER BY `+strings.Join(cols, ", ")) {
			fmt.Fprintln(&b, " ", line)
		}
	}
	return b.String()
}

func updateEntity(t *testing.T, tools *protocol.Tools, e *world.Entity) {
	t.Helper()
	approve(t, tools, "update-"+e.Name, "update_entity", e.Name)
	mustOK(t, "update_entity", tools.UpdateEntity(t.Context(), protocol.UpdateEntityArgs{Entity: e, PlanID: "update-" + e.Name}))
}

func deleteEntity(t *testing.T, tools *protocol.Tools, name string) {
	t.Helper()
	approve(t, tools, "delete-"+name, "delete_entity", name)
	mustOK(t, "delete_entity", tools.DeleteEntity(t.Context(), protocol.DeleteEntityArgs{Name: name, PlanID: "delete-" + name}))
}

func createdOver(tools *protocol.Tools, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	tools.Live().ServeHTTP(w, r)
	return w
}

var (
	authorsEntity = world.Entity{Name: "authors", Fields: []world.Field{{Name: "name", Type: "string"}}}
	authorKey     = []world.Relation{{Name: "author", Type: "belongs_to", Entity: "authors", ForeignKey: "author_id"}}
	noteFields    = []world.Field{{Name: "title", Type: "string"}, {Name: "count", Type: "string"}, {Name: "author_id", Type: "uuid"}}
)

func note(change func(*world.Entity)) *world.Entity {
	e := &world.Entity{Name: "notes", Fields: slices.Clone(noteFields), Relations: slices.Clone(authorKey)}
	change(e)
	return e
}

// Every world edit used to leave the preview's database short of the
// world until a restart, unless it dropped a column or relaxed one: the
// tables an edit leaves are now the ones a reload derives, and an undo
// takes them back to the ones before it.
func TestEditLeavesTheReloadedDatabase(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start *world.Entity // the notes entity before the edit, authors beside it
		edit  func(*testing.T, *protocol.Tools)
	}{{
		name:  "parent deleted",
		start: note(func(e *world.Entity) {}),
		edit:  func(t *testing.T, tools *protocol.Tools) { deleteEntity(t, tools, "authors") },
	}, {
		name:  "relation removed",
		start: note(func(e *world.Entity) {}),
		edit: func(t *testing.T, tools *protocol.Tools) {
			updateEntity(t, tools, note(func(e *world.Entity) { e.Relations = nil }))
		},
	}, {
		name:  "relation added",
		start: note(func(e *world.Entity) { e.Relations = nil }),
		edit:  func(t *testing.T, tools *protocol.Tools) { updateEntity(t, tools, note(func(e *world.Entity) {})) },
	}, {
		name:  "table renamed",
		start: note(func(e *world.Entity) {}),
		edit: func(t *testing.T, tools *protocol.Tools) {
			updateEntity(t, tools, note(func(e *world.Entity) { e.Table = "articles" }))
		},
	}, {
		name:  "parent table renamed",
		start: note(func(e *world.Entity) {}),
		edit: func(t *testing.T, tools *protocol.Tools) {
			writers := authorsEntity
			writers.Table = "writers"
			updateEntity(t, tools, &writers)
		},
	}, {
		name:  "relation removed from a schema-qualified table",
		start: note(func(e *world.Entity) { e.Table = "main.notes" }),
		edit: func(t *testing.T, tools *protocol.Tools) {
			updateEntity(t, tools, note(func(e *world.Entity) { e.Table, e.Relations = "main.notes", nil }))
		},
	}, {
		name:  "table joined to another entity's",
		start: note(func(e *world.Entity) { e.Relations = nil }),
		edit: func(t *testing.T, tools *protocol.Tools) {
			updateEntity(t, tools, note(func(e *world.Entity) { e.Relations = nil; joinAuthors(e) }))
		},
	}, {
		name:  "field retyped",
		start: note(func(e *world.Entity) {}),
		edit: func(t *testing.T, tools *protocol.Tools) {
			updateEntity(t, tools, note(func(e *world.Entity) { e.Fields[1].Type = "int" }))
		},
	}, {
		name:  "field renamed by case",
		start: note(func(e *world.Entity) {}),
		edit: func(t *testing.T, tools *protocol.Tools) {
			updateEntity(t, tools, note(func(e *world.Entity) { e.Fields[0].Name = "Title" }))
		},
	}, {
		name:  "default changed",
		start: note(func(e *world.Entity) { e.Fields[1].Default = "1" }),
		edit: func(t *testing.T, tools *protocol.Tools) {
			updateEntity(t, tools, note(func(e *world.Entity) { e.Fields[1].Default = "2" }))
		},
	}, {
		name:  "unique index removed",
		start: note(func(e *world.Entity) { e.Indices = []world.Index{{Columns: []string{"title", "count"}, Unique: true}} }),
		edit:  func(t *testing.T, tools *protocol.Tools) { updateEntity(t, tools, note(func(e *world.Entity) {})) },
	}, {
		name: "unique column and pivot table dropped",
		start: note(func(e *world.Entity) {
			e.Fields[1].Unique = true
			e.Relations = []world.Relation{{Name: "authors", Type: "many_to_many", Entity: "authors", Through: "note_authors", LocalKey: "note_id", ForeignKeyTarget: "author_id"}}
		}),
		edit: func(t *testing.T, tools *protocol.Tools) {
			updateEntity(t, tools, note(func(e *world.Entity) { e.Fields, e.Relations = slices.Delete(e.Fields, 1, 2), nil }))
		},
	}, {
		name:  "soft delete switched off",
		start: note(func(e *world.Entity) { e.SoftDelete = true }),
		edit:  func(t *testing.T, tools *protocol.Tools) { updateEntity(t, tools, note(func(e *world.Entity) {})) },
	}} {
		t.Run(tc.name, func(t *testing.T) { checkEditedDatabase(t, tc.start, tc.edit) })
	}
}

func checkEditedDatabase(t *testing.T, notes *world.Entity, edit func(*testing.T, *protocol.Tools)) {
	t.Helper()
	tools, d := oneConnLive(t)
	for _, e := range []*world.Entity{&authorsEntity, notes} {
		mustOK(t, "add_entity "+e.Name, tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: e}))
	}
	mustOK(t, "add_seed", tools.AddSeed(t.Context(), protocol.AddSeedArgs{Seed: &world.Seed{
		Entity: "notes", Rows: []map[string]any{{"id": "n1", "title": "one", "count": "10"}},
	}}))
	start := databaseOf(t, d)

	edit(t, tools)
	edited := databaseOf(t, d)
	checkConnRestored(t, d)
	if err := tools.Live().Reload(); err != nil {
		t.Fatal(err)
	}
	if reloaded := databaseOf(t, d); edited != reloaded {
		t.Errorf("the edit left\n%s\na reload derives\n%s", edited, reloaded)
	}
	if !strings.Contains(edited, "row") || !strings.Contains(edited, "one") {
		t.Errorf("the seeded note is gone:\n%s", edited)
	}
	mustOK(t, "undo", tools.Undo(t.Context(), protocol.UndoArgs{}))
	if undone := databaseOf(t, d); undone != start {
		t.Errorf("undo left\n%s\nbefore the edit it was\n%s", undone, start)
	}
}

// Deleting the entity a relation names, with no row pointing at it, left
// the child's foreign key on the dropped table: every create on the
// child answered 500, "no such table: main.authors".
func TestCreatesSurviveParentDelete(t *testing.T) {
	tools, _ := oneConnLive(t)
	for _, e := range []*world.Entity{&authorsEntity, note(func(e *world.Entity) {})} {
		mustOK(t, "add_entity "+e.Name, tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: e}))
	}
	deleteEntity(t, tools, "authors")
	if w := createdOver(tools, "/api/notes", `{"title":"after"}`); w.Code != http.StatusCreated {
		t.Fatalf("create after the parent's delete = %d %s, want 201", w.Code, w.Body)
	}
}

// An entity may name a parent the next call adds. The child's table then
// takes the foreign key a reload would give it.
func TestLateParentGetsItsForeignKey(t *testing.T) {
	tools, d := oneConnLive(t)
	for _, e := range []*world.Entity{note(func(e *world.Entity) {}), &authorsEntity} {
		mustOK(t, "add_entity "+e.Name, tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: e}))
	}
	if _, err := d.Exec(`INSERT INTO notes (id, title, author_id) VALUES ('n1', 'x', 'nobody')`); err == nil {
		t.Error("a note naming no author was accepted")
	}
}

// joinAuthors keeps an entity in the authors' table, without CRUD of its own.
func joinAuthors(e *world.Entity) {
	e.Table, e.CRUD = "authors", new(bool)
}

var (
	tagsEntity = world.Entity{Name: "tags", Fields: []world.Field{{Name: "name", Type: "string"}}}
	noteTags   = world.Relation{Name: "tags", Type: "many_to_many", Entity: "tags", Through: "note_tags", LocalKey: "note_id", ForeignKeyTarget: "tag_id"}
)

// An edit the rows refuse used to leave what it had already added in the
// database until a reload: a many-to-many relation's join table, and the
// columns of an entity moving into another's table.
func TestRefusedEditAddsNothing(t *testing.T) {
	for name, change := range map[string]func(*world.Entity){
		"field retyped": func(e *world.Entity) { e.Fields[0].Unique, e.Fields[1].Type = true, "int" },
		"table renamed": func(e *world.Entity) { e.Fields[0].Unique, e.Table = true, "articles" },
		"table joined":  func(e *world.Entity) { e.Fields[0].Unique = true; joinAuthors(e) },
		"unique field replaced by a required one": func(e *world.Entity) { e.Fields[1] = status },
	} {
		t.Run(name, func(t *testing.T) {
			tools, d := oneConnLive(t)
			for _, e := range []*world.Entity{&authorsEntity, &tagsEntity, note(func(e *world.Entity) { e.Fields[1].Unique = true })} {
				mustOK(t, "add_entity "+e.Name, tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: e}))
			}
			if _, err := d.Exec(`INSERT INTO notes (id, title) VALUES ('n1', 'same'), ('n2', 'same')`); err != nil {
				t.Fatal(err)
			}
			before := databaseOf(t, d)
			approve(t, tools, "p1", "update_entity", "notes")
			r := tools.UpdateEntity(t.Context(), protocol.UpdateEntityArgs{PlanID: "p1", Entity: note(func(e *world.Entity) {
				change(e)
				e.Relations = append(e.Relations, noteTags)
			})})
			if r.OK || r.Kind != "validation" {
				t.Fatalf("update_entity = %+v, want the rows to refuse it", r)
			}
			if after := databaseOf(t, d); after != before {
				t.Errorf("the refused edit left\n%s\nit was\n%s", after, before)
			}
			checkConnRestored(t, d)
		})
	}
}

// A many-to-many relation's generated pivot table goes with the relation.
func TestPivotTableGoesWithItsRelation(t *testing.T) {
	tools, d := oneConnLive(t)
	tagged := note(func(e *world.Entity) { e.Relations = []world.Relation{noteTags} })
	for _, e := range []*world.Entity{&tagsEntity, tagged} {
		mustOK(t, "add_entity "+e.Name, tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: e}))
	}
	if len(columnsOf(t, d, "note_tags")) == 0 {
		t.Fatal("fixture: no pivot table")
	}
	updateEntity(t, tools, note(func(e *world.Entity) { e.Relations = nil }))
	if cols := columnsOf(t, d, "note_tags"); len(cols) != 0 {
		t.Errorf("the pivot table is still there: %v", cols)
	}
	checkConnRestored(t, d)
}

// The rows an edit moves include the ones no seed holds.
func TestRenamedTableKeepsCRUDRows(t *testing.T) {
	tools, d := oneConnLive(t)
	libraryWorld(t, tools)
	if _, err := d.Exec(`INSERT INTO authors (id, name, handle) VALUES ('crud1', 'bo', '@bo')`); err != nil {
		t.Fatal(err)
	}
	updateEntity(t, tools, &world.Entity{Name: "authors", Table: "writers", Fields: []world.Field{{Name: "name", Type: "string"}, {Name: "handle", Type: "string", Required: true, Unique: true}}})
	if n := count(t, d, `SELECT count(*) FROM writers w WHERE id = 'crud1' OR EXISTS (SELECT 1 FROM books WHERE author_id = w.id)`); n != 2 {
		t.Errorf("writers holds %d of the 2 rows authors had", n)
	}
	checkConnRestored(t, d)
}

// add_field takes a required field over rows that have no value for it, so
// the edits after it take those rows too: the column stays nullable in the
// table they rebuild, and gets its NOT NULL once every row has a value. A
// required column without such rows is NOT NULL at once.
func TestRowsWithoutARequiredValueLockNoEdit(t *testing.T) {
	for _, tc := range []lockCase{{
		name: "delete_entity of the parent", table: "notes",
		edit: func(t *testing.T, tools *protocol.Tools) { deleteEntity(t, tools, "authors") },
		took: `SELECT count(*) = 0 FROM pragma_foreign_key_list('notes')`,
	}, {
		name: "relation removed", table: "notes",
		edit: func(t *testing.T, tools *protocol.Tools) {
			updateEntity(t, tools, withStatus(func(e *world.Entity) { e.Relations = nil }))
		},
		took: `SELECT count(*) = 0 FROM pragma_foreign_key_list('notes')`,
	}, {
		name: "field retyped", table: "notes",
		edit: func(t *testing.T, tools *protocol.Tools) {
			updateEntity(t, tools, withStatus(func(e *world.Entity) { e.Fields[1].Type = "int" }))
		},
		took: `SELECT count(*) FROM notes WHERE count > 9`,
	}, {
		name: "table renamed", table: "articles",
		edit: func(t *testing.T, tools *protocol.Tools) {
			updateEntity(t, tools, withStatus(func(e *world.Entity) { e.Table = "articles" }))
		},
		took: `SELECT count(*) = 0 FROM sqlite_master WHERE name = 'notes'`,
	}, {
		name: "unique removed", table: "notes",
		edit: func(t *testing.T, tools *protocol.Tools) {
			updateEntity(t, tools, withStatus(func(e *world.Entity) { e.Fields[0].Unique = false }))
		},
		took: `SELECT count(*) = 1 FROM pragma_index_list('notes') WHERE "unique"`,
	}, {
		name: "relation removed and a second required field added", table: "notes",
		edit: func(t *testing.T, tools *protocol.Tools) {
			updateEntity(t, tools, withStatus(func(e *world.Entity) {
				e.Relations = nil
				e.Fields = append(e.Fields, world.Field{Name: "kind", Type: "string", Required: true})
			}))
		},
		took: `SELECT count(*) FROM pragma_table_info('notes') WHERE name = 'kind' AND "notnull" = 0`,
	}} {
		t.Run(tc.name, tc.check)
	}
}

type lockCase struct {
	name  string
	edit  func(*testing.T, *protocol.Tools)
	table string
	took  string // counts one when the edit is in the table
}

var status = world.Field{Name: "status", Type: "string", Required: true}

func uniqueTitle(e *world.Entity) { e.Fields[0].Unique, e.Fields[1].Required = true, true }

func withStatus(change func(*world.Entity)) *world.Entity {
	return note(func(e *world.Entity) {
		uniqueTitle(e)
		e.Fields = append(e.Fields, status)
		change(e)
	})
}

func (tc lockCase) check(t *testing.T) {
	tools, d := oneConnLive(t)
	for _, e := range []*world.Entity{&authorsEntity, note(uniqueTitle)} {
		mustOK(t, "add_entity "+e.Name, tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: e}))
	}
	if w := createdOver(tools, "/api/notes", `{"title":"one","count":"10"}`); w.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", w.Code, w.Body)
	}
	mustOK(t, "add_field", tools.AddField(t.Context(), protocol.AddFieldArgs{Entity: "notes", Field: status}))

	tc.edit(t, tools)
	if n := count(t, d, tc.took); n != 1 {
		t.Errorf("the edit is not in the database:\n%s", databaseOf(t, d))
	}
	if n := count(t, d, `SELECT count(*) FROM `+tc.table+` WHERE title = 'one' AND status IS NULL`); n != 1 {
		t.Error("the row from before the edit is gone")
	}
	if n := count(t, d, `SELECT group_concat("notnull", '') FROM (SELECT "notnull" FROM pragma_table_info(?) WHERE name IN ('count', 'status') ORDER BY name)`, tc.table); n != 10 {
		t.Errorf("NOT NULL on count and status = %02d, want it on count alone", n)
	}
	checkConnRestored(t, d)
}

// An edit whose rows one rebuilt table refuses puts every table back: the
// renamed parent under its old name, its child pointing at it.
func TestRefusedRenameRestoresEveryTable(t *testing.T) {
	tools, d := oneConnLive(t)
	// articles sorts before authors, so its rows are already moved when
	// the unique name refuses the authors' rows.
	articles := note(func(e *world.Entity) { e.Name = "articles" })
	for _, e := range []*world.Entity{&authorsEntity, articles} {
		mustOK(t, "add_entity "+e.Name, tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: e}))
	}
	if _, err := d.Exec(`INSERT INTO authors (id, name) VALUES ('a1', 'ada'), ('a2', 'ada')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO articles (id, title, author_id) VALUES ('n1', 'one', 'a1')`); err != nil {
		t.Fatal(err)
	}
	before := databaseOf(t, d)
	approve(t, tools, "p1", "update_entity", "authors")
	writers := &world.Entity{Name: "authors", Table: "writers", Fields: []world.Field{{Name: "name", Type: "string", Unique: true}}}
	r := tools.UpdateEntity(t.Context(), protocol.UpdateEntityArgs{Entity: writers, PlanID: "p1"})
	if r.OK {
		t.Fatalf("update_entity made a repeated name unique: %+v", r)
	}
	if r.Kind != "validation" || !strings.Contains(r.Error, "writers.name") || strings.Contains(r.Error+r.Hint, "ada") {
		t.Errorf("refusal = %+v, want a validation error naming writers.name and no row value", r)
	}
	if after := databaseOf(t, d); after != before {
		t.Errorf("the refused rename left\n%s\nit was\n%s", after, before)
	}
	checkConnRestored(t, d)
}

// Two spellings of one column cannot both be in a table: a field that
// only repeats another's name in another case is refused, not journaled.
func TestFieldRepeatedInAnotherCaseIsRefused(t *testing.T) {
	tools, _ := oneConnLive(t)
	mustOK(t, "add_entity", tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: &authorsEntity}))
	if r := tools.AddField(t.Context(), protocol.AddFieldArgs{Entity: "authors", Field: world.Field{Name: "Name", Type: "string"}}); r.OK {
		t.Error("add_field took Name beside name")
	}
	if _, err := journal.Replay(tools.Live().Journal()); err != nil {
		t.Fatal(err)
	}
	if err := tools.Live().Reload(); err != nil {
		t.Errorf("the session no longer loads: %v", err)
	}
}
