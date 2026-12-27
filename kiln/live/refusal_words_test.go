package live_test

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/kiln/protocol"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

// An edit the rows refuse used to answer "internal error", which tells an
// agent nothing it can act on. It names the table and column to change,
// and never a row's value.
func TestRowsRefusalTellsTheAgentWhatToChange(t *testing.T) {
	uniqueName := authorsEntity
	uniqueName.Fields = []world.Field{{Name: "name", Type: "string", Unique: true}}
	for _, tc := range []struct {
		name string
		edit func(*testing.T, *protocol.Tools) protocol.Result
		want string
	}{{
		name: "unique over repeated values", want: "authors.name",
		edit: func(t *testing.T, tools *protocol.Tools) protocol.Result {
			approve(t, tools, "p1", "update_entity", "authors")
			return tools.UpdateEntity(t.Context(), protocol.UpdateEntityArgs{Entity: &uniqueName, PlanID: "p1"})
		},
	}, {
		name: "delete of an entity rows point at", want: "still point at",
		edit: func(t *testing.T, tools *protocol.Tools) protocol.Result {
			approve(t, tools, "p1", "delete_entity", "authors")
			return tools.DeleteEntity(t.Context(), protocol.DeleteEntityArgs{Name: "authors", PlanID: "p1"})
		},
	}, {
		name: "seed naming no parent", want: "does not exist",
		edit: func(t *testing.T, tools *protocol.Tools) protocol.Result {
			return tools.AddSeed(t.Context(), protocol.AddSeedArgs{Seed: &world.Seed{
				Entity: "notes", Rows: []map[string]any{{"title": "secret", "author_id": "nobody"}},
			}})
		},
	}} {
		t.Run(tc.name, func(t *testing.T) {
			tools, d := authorWithTheSameName(t)
			before := databaseOf(t, d)
			r := tc.edit(t, tools)
			if r.OK || r.Kind != "validation" || !strings.Contains(r.Error, tc.want) || r.Hint == "" {
				t.Errorf("refusal = %+v, want a validation error saying %q, with a hint", r, tc.want)
			}
			if strings.Contains(r.Error+r.Hint, "secret") {
				t.Errorf("the refusal repeats a row's value: %+v", r)
			}
			if after := databaseOf(t, d); after != before {
				t.Errorf("the refused edit left\n%s\nit was\n%s", after, before)
			}
		})
	}
}

// authorWithTheSameName holds two authors named secret and a note by one.
func authorWithTheSameName(t *testing.T) (*protocol.Tools, *sql.DB) {
	t.Helper()
	tools, d := oneConnLive(t)
	for _, e := range []*world.Entity{&authorsEntity, note(func(*world.Entity) {})} {
		mustOK(t, "add_entity "+e.Name, tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: e}))
	}
	for _, q := range []string{
		`INSERT INTO authors (id, name) VALUES ('a1', 'secret'), ('a2', 'secret')`,
		`INSERT INTO notes (id, author_id) VALUES ('n1', 'a1')`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return tools, d
}

// A seed violating UNIQUE must not be told to "send the edit without the unique".
func TestAddSeedUniqueRefusalHint(t *testing.T) {
	tools, d := oneConnLive(t)
	ent := &world.Entity{
		Name:   "tags",
		Fields: []world.Field{{Name: "slug", Type: "string", Unique: true}},
	}
	mustOK(t, "add_entity tags", tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: ent}))
	before := databaseOf(t, d)
	r := tools.AddSeed(t.Context(), protocol.AddSeedArgs{Seed: &world.Seed{
		Entity: "tags",
		Rows:   []map[string]any{{"slug": "secret"}, {"slug": "secret"}},
	}})
	if r.OK || r.Kind != "validation" || !strings.Contains(r.Error, "tags.slug") {
		t.Fatalf("refusal = %+v, want validation error naming tags.slug", r)
	}
	if strings.Contains(r.Hint, "without the unique") || !strings.Contains(r.Hint, "add_seed") {
		t.Errorf("hint = %q, want add_seed guidance without schema-edit wording", r.Hint)
	}
	if strings.Contains(r.Error+r.Hint, "secret") {
		t.Errorf("refusal leaks row value: %+v", r)
	}
	if after := databaseOf(t, d); after != before {
		t.Errorf("refused seed left\n%s\nit was\n%s", after, before)
	}
}

// A name the entity or the table already holds, in any case, answers the
// conflict an exact repeat does. It used to answer "internal error".
func TestRepeatedNamesAnswerConflict(t *testing.T) {
	field := func(name string) world.Field { return world.Field{Name: name, Type: "string"} }
	addField := func(name string) func(*testing.T, *protocol.Tools) protocol.Result {
		return func(t *testing.T, tools *protocol.Tools) protocol.Result {
			return tools.AddField(t.Context(), protocol.AddFieldArgs{Entity: "authors", Field: field(name)})
		}
	}
	addEntity := func(e world.Entity) func(*testing.T, *protocol.Tools) protocol.Result {
		return func(t *testing.T, tools *protocol.Tools) protocol.Result {
			return tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: &e})
		}
	}
	for name, tc := range map[string]struct {
		edit func(*testing.T, *protocol.Tools) protocol.Result
		want string
	}{
		"add_field in another case":       {addField("Name"), "authors.name"},
		"add_field over the id":           {addField("ID"), "ID"},
		"add_field over a timestamp":      {addField("Created_At"), "created_at"},
		"add_entity with a repeat":        {addEntity(world.Entity{Name: "tags", Fields: []world.Field{field("a"), field("a")}}), "tags.a"},
		"add_entity in another case":      {addEntity(world.Entity{Name: "tags", Fields: []world.Field{field("a"), field("A")}}), "tags.a"},
		"add_entity name in another case": {addEntity(world.Entity{Name: "Authors", Fields: []world.Field{field("a")}}), `"authors"`},
		"add_entity on a used table":      {addEntity(world.Entity{Name: "tags", Table: "authors", Fields: []world.Field{field("a")}}), `"authors"`},
		"update_entity in another case": {func(t *testing.T, tools *protocol.Tools) protocol.Result {
			approve(t, tools, "p1", "update_entity", "authors")
			return tools.UpdateEntity(t.Context(), protocol.UpdateEntityArgs{
				Entity: &world.Entity{Name: "authors", Fields: []world.Field{field("name"), field("NAME")}}, PlanID: "p1",
			})
		}, "authors.name"},
	} {
		t.Run(name, func(t *testing.T) {
			tools, d := authorWithTheSameName(t)
			before := databaseOf(t, d)
			if r := tc.edit(t, tools); r.OK || r.Kind != "conflict" || !strings.Contains(r.Error, tc.want) || r.Hint == "" {
				t.Errorf("refusal = %+v, want a conflict naming %s, with a hint", r, tc.want)
			}
			if after := databaseOf(t, d); after != before {
				t.Errorf("the refused edit left\n%s\nit was\n%s", after, before)
			}
		})
	}
}

// A field type the runtime does not have, or a name no column can take,
// used to answer "internal error". It names the field and says what is allowed.
func TestUnusableFieldAnswersValidation(t *testing.T) {
	types := strings.Join(entity.FieldTypeNames(), ", ")
	const letters = "starts with a letter or _"
	for name, tc := range map[string]struct {
		field world.Field
		hint  string
	}{
		"unknown type":      {world.Field{Name: "a", Type: "zzz"}, types},
		"space in the name": {world.Field{Name: "a b", Type: "string"}, letters},
		"dash in the name":  {world.Field{Name: "a-b", Type: "string"}, letters},
		"dot in the name":   {world.Field{Name: "a.b", Type: "string"}, letters},
		"leading digit":     {world.Field{Name: "1a", Type: "string"}, letters},
	} {
		for tool, edit := range map[string]func(*protocol.Tools) protocol.Result{
			"add_field": func(tools *protocol.Tools) protocol.Result {
				return tools.AddField(t.Context(), protocol.AddFieldArgs{Entity: "authors", Field: tc.field})
			},
			"add_entity": func(tools *protocol.Tools) protocol.Result {
				return tools.AddEntity(t.Context(), protocol.AddEntityArgs{
					Entity: &world.Entity{Name: "tags", Fields: []world.Field{tc.field}},
				})
			},
			"update_entity": func(tools *protocol.Tools) protocol.Result {
				approve(t, tools, "p1", "update_entity", "authors")
				return tools.UpdateEntity(t.Context(), protocol.UpdateEntityArgs{
					Entity: &world.Entity{Name: "authors", Fields: []world.Field{tc.field}}, PlanID: "p1",
				})
			},
		} {
			t.Run(tool+"/"+name, func(t *testing.T) {
				tools, d := authorWithTheSameName(t)
				before := databaseOf(t, d)
				r := edit(tools)
				if r.OK || r.Kind != "validation" || !strings.Contains(r.Error, `"`+tc.field.Name+`"`) || !strings.Contains(r.Hint, tc.hint) {
					t.Errorf("refusal = %+v, want a validation error naming field %q, with the hint %q", r, tc.field.Name, tc.hint)
				}
				if after := databaseOf(t, d); after != before {
					t.Errorf("the refused edit left\n%s\nit was\n%s", after, before)
				}
			})
		}
	}
}
