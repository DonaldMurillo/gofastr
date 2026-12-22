package migrate_test

import (
	"context"
	"database/sql"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

// hinted declares table w with an id, the text columns named in cols, and
// the rename hints.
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
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(slices.Sorted(maps.Keys(live)), " "); got != want {
		t.Fatalf("columns of w = %s, want %s", got, want)
	}
}

// A hint stays in the code after its rename has run. Once a new column took
// the old name, every later generate wrote the rename again, and that file
// failed to apply.
func TestRenameHintOutlivesItsRename(t *testing.T) {
	hint := map[string]string{"name": "label"}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		if up, _, _, err := migrate.GeneratePlan(hinted(map[string]string{"NAME": "name"}, "name"), migrate.SnapshotFromPlan(hinted(nil, "name"), d), d); up != "" || err != nil {
			t.Fatalf("a hint that changes only the case wrote %q, %v", up, err)
		}
		last := hinted(hint, "label name extra")
		genChain(t, db, d, hinted(nil, "name"), hinted(hint, "label"), hinted(hint, "label name"), last)
		wantColumns(t, db, d, "extra id label name")
		kwDiffEmpty(t, db, last.Registry.(fkReg))
	})
}

// renameRefusals are hints one change set cannot carry out. Each of them used
// to give a file that failed to apply or, for the first, one that left the new
// name column out while the snapshot recorded it.
var renameRefusals = map[string]struct {
	before, after string
	hints         map[string]string
	want          string
}{
	"old name declared again": {"name", "label name", map[string]string{"name": "label"}, "still declares name"},
	"new name already there":  {"name label", "label", map[string]string{"name": "label"}, "already has a column label"},
	"swap":                    {"a b", "a b", map[string]string{"a": "b", "b": "a"}, "already has a column b"},
	"chain in the wrong order": {"a b", "b c", map[string]string{"a": "b", "b": "c"},
		"already has a column b"},
	"two columns into one": {"a b", "c", map[string]string{"a": "c", "b": "c"}, "already has a column c"},
}

func TestImpossibleRenameRefused(t *testing.T) {
	for name, c := range renameRefusals {
		t.Run(name, func(t *testing.T) {
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
				before, after := hinted(nil, c.before), hinted(c.hints, c.after)
				genChain(t, db, d, before)
				up, _, _, err := migrate.GeneratePlan(after, migrate.SnapshotFromPlan(before, d), d)
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("GeneratePlan = %v, want an error with %q; it wrote:\n%s", err, c.want, up)
				}
				if _, err := migrate.DiffSchema(context.Background(), db, after.Registry); err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("DiffSchema = %v, want an error with %q", err, c.want)
				}
				bootPlan(t, db, "with the rename pending", after.Registry.(fkReg)...)
			})
		})
	}
}

// The rename runs first, so the next one may move onto the name it freed, and
// the column that arrives there is the one compared with the declaration.
func TestRenameOntoAFreedName(t *testing.T) {
	text := func(name string) schema.Field { return schema.Field{Name: name, Type: schema.String} }
	id, count := text("id"), schema.Field{Name: "a", Type: schema.Int}
	before := hintedFields(nil, []schema.Field{id, count, text("m")})
	count.Name = "z"
	after := hintedFields(map[string]string{"a": "z", "m": "a"}, []schema.Field{id, text("a"), count})
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		genChain(t, db, d, before)
		fkExec(t, db, "INSERT INTO w (id, a, m) VALUES ('1', 7, 'seven')")
		up, down, _, err := migrate.GeneratePlan(after, migrate.SnapshotFromPlan(before, d), d)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(up, "TYPE") || down == "" {
			t.Fatalf("two renames gave more than two renames:\n%s\ndown:\n%s", up, down)
		}
		fkRunStep(t, db, d, 2, up)
		if n := countRows(t, db, "SELECT count(*) FROM w WHERE z = 7 AND a = 'seven'"); n != 1 {
			t.Fatalf("the row did not keep its values:\n%s", up)
		}
		kwDiffEmpty(t, db, after.Registry.(fkReg))
	})
}
