package live_test

import (
	"database/sql"
	"strings"
	"testing"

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
