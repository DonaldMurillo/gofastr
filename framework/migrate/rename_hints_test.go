package migrate_test

import (
	"context"
	"database/sql"
	"errors"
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

func uniqueW(hint map[string]string, cols map[string]bool) migrate.Plan {
	fields := []schema.Field{{Name: "id", Type: schema.String, Required: true}}
	for _, c := range slices.Sorted(maps.Keys(cols)) {
		fields = append(fields, schema.Field{Name: c, Type: schema.String, Unique: cols[c]})
	}
	return hintedFields(hint, fields)
}

func wantUnique(t *testing.T, db *sql.DB, when string, cols map[string]bool) {
	t.Helper()
	for c, unique := range cols {
		if acceptsDuplicate(t, db, "w", c) == unique {
			t.Errorf("%s: %s unique = %t, want %t", when, c, !unique, unique)
		}
	}
}

// A renamed Unique column kept its index under the old column's name. A new
// Unique column of that name then got none, because CREATE INDEX IF NOT EXISTS
// skips a name in use, and clearing Unique on the renamed column dropped
// nothing on Postgres.
func TestRenamedUniqueColumnTakesItsIndexAlong(t *testing.T) {
	hint := map[string]string{"name": "label"}
	created := []migrate.Plan{uniqueW(nil, map[string]bool{"name": true})}
	starts := map[string][]migrate.Plan{
		"unique in CREATE TABLE": created,
		"unique added later":     {uniqueW(nil, map[string]bool{"name": false}), created[0]},
	}
	for name, start := range starts {
		t.Run(name, func(t *testing.T) {
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
				renamed := map[string]bool{"label": true}
				both := map[string]bool{"label": true, "name": true}
				plans := append(slices.Clone(start), uniqueW(hint, renamed), uniqueW(hint, both))
				migs := genChain(t, db, d, plans...)
				wantUnique(t, db, "name used again", both)
				genDown(t, db, d, migs)
				genDown(t, db, d, migs)
				wantUnique(t, db, "rename rolled back", map[string]bool{"name": true})
			})
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
				cleared := map[string]bool{"label": false}
				genChain(t, db, d, append(slices.Clone(start), uniqueW(hint, map[string]bool{"label": true}), uniqueW(hint, cleared))...)
				wantUnique(t, db, "Unique cleared", cleared)
			})
		})
	}
}

// An index already holding the new name fails the migration, so the renamed
// column does not lose its own index to one on another column.
func TestRenamedUniqueIndexNameTaken(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		before := uniqueW(nil, map[string]bool{"name": true})
		genChain(t, db, d, uniqueW(nil, map[string]bool{"name": false}), before)
		fkExec(t, db, "CREATE INDEX w_label_key ON w (id)")
		up, _, _, err := migrate.GeneratePlan(uniqueW(map[string]string{"name": "label"}, map[string]bool{"label": true}), migrate.SnapshotFromPlan(before, d), d)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(up); err == nil || !strings.Contains(err.Error(), "w_label_key") {
			t.Fatalf("Up = %v, want an error naming w_label_key:\n%s", err, up)
		}
	})
}

// DiffSchema renames the index too: boot refused to start on a new Unique
// column of the old name, whose index name was still in use.
func TestLiveRenameTakesTheUniqueIndexAlong(t *testing.T) {
	hint := map[string]string{"name": "label"}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		for step, cols := range []map[string]bool{{"name": false}, {"name": true}} {
			bootPlan(t, db, []string{"plain", "unique"}[step], uniqueW(nil, cols).Registry.(fkReg)...)
		}
		changes, err := migrate.DiffSchema(context.Background(), db, uniqueW(hint, map[string]bool{"label": true}).Registry)
		if err != nil {
			t.Fatal(err)
		}
		fkApply(t, db, changes)
		both := map[string]bool{"label": true, "name": true}
		bootPlan(t, db, "with name used again", uniqueW(hint, both).Registry.(fkReg)...)
		wantUnique(t, db, "after the boot", both)
	})
}

func applyDiff(t *testing.T, db *sql.DB, reg fkReg) []migrate.SchemaChange {
	t.Helper()
	changes, err := migrate.DiffSchema(context.Background(), db, reg)
	if err != nil {
		t.Fatal(err)
	}
	fkApply(t, db, changes)
	return changes
}

func revert(t *testing.T, db *sql.DB, changes []migrate.SchemaChange) {
	t.Helper()
	for _, c := range slices.Backward(changes) {
		fkExec(t, db, c.Down)
	}
}

// indexedW is hinted with four indexes that cover the column first: two named
// by default, one of them over two columns, and two with a Name.
func indexedW(hints map[string]string, first, cols string) migrate.Plan {
	p := hinted(hints, cols)
	p.Registry.(fkReg)[0].Config.Indices = []entity.Index{
		{Columns: []string{first}, Unique: true},
		{Columns: []string{first, "code"}, Unique: true},
		{Name: "ux_named", Columns: []string{first}, Unique: true},
		{Name: "ix_named", Columns: []string{"code", first}},
	}
	return p
}

func wantIndexes(t *testing.T, db *sql.DB, d migrate.Dialect, when, want string) {
	t.Helper()
	if got := strings.Join(indexNames(t, db, d, "w"), " "); got != want {
		t.Errorf("%s: indexes of w = %s, want %s", when, got, want)
	}
}

const (
	nameIndexes  = "idx_w_name idx_w_name_code ix_named ux_named"
	labelIndexes = "idx_w_label idx_w_label_code ix_named ux_named"
)

// reusedName declares label with its indexes and a new column name with a
// unique index of its own.
func reusedName(hint map[string]string) migrate.Plan {
	p := indexedW(hint, "label", "code label name")
	ent := p.Registry.(fkReg)[0]
	ent.Config.Indices = append(ent.Config.Indices, entity.Index{Columns: []string{"name"}, Unique: true})
	return p
}

// A live rename left idx_w_name on label, so the unique index of a new column
// name was skipped, and name took duplicates.
func TestLiveRenameTakesDefaultIndexesAlong(t *testing.T) {
	hint := map[string]string{"name": "label"}
	in := func(table string, p migrate.Plan) fkReg {
		reg := p.Registry.(fkReg)
		reg[0].Config.Table = table
		return reg
	}
	check := func(t *testing.T, db *sql.DB, d migrate.Dialect, table string) {
		bootPlan(t, db, "before", in(table, indexedW(nil, "name", "name code"))...)
		renamed := in(table, indexedW(hint, "label", "label code"))
		changes := applyDiff(t, db, renamed)
		wantIndexes(t, db, d, "after the rename", labelIndexes)
		kwDiffEmpty(t, db, renamed)
		revert(t, db, changes)
		wantIndexes(t, db, d, "after the Down", nameIndexes)
		fkApply(t, db, changes)
		bootPlan(t, db, "with name used again", in(table, reusedName(hint))...)
		wantUnique(t, db, "after the boot", map[string]bool{"label": true, "name": true})
	}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) { check(t, db, d, "w") })
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		here, _ := schemas(t, db, d)
		check(t, db, d, here+".w")
	})
}

// A declared Name stays, also when it is the name a default index had before
// the rename.
func TestLiveRenameKeepsANamedIndex(t *testing.T) {
	withNamed := func(hint map[string]string, col string) migrate.Plan {
		p := hinted(hint, col)
		p.Registry.(fkReg)[0].Config.Indices = []entity.Index{{Columns: []string{col}}, {Name: "idx_w_name", Columns: []string{"id", col}}}
		return p
	}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		before := withNamed(nil, "name").Registry.(fkReg)
		before[0].Config.Indices = before[0].Config.Indices[1:]
		bootPlan(t, db, "before", before...)
		applyDiff(t, db, withNamed(map[string]string{"name": "label"}, "label").Registry.(fkReg))
		wantIndexes(t, db, d, "after the rename", "idx_w_name")
	})
}

func TestGeneratedRenameTakesDefaultIndexesAlong(t *testing.T) {
	hint := map[string]string{"name": "label"}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		migs := genChain(t, db, d, indexedW(nil, "name", "name code"), indexedW(hint, "label", "label code"))
		wantIndexes(t, db, d, "after the rename", labelIndexes)
		genDown(t, db, d, migs)
		wantIndexes(t, db, d, "after the Down", nameIndexes)
	})
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		migs := genChain(t, db, d, indexedW(nil, "name", "name code"), indexedW(hint, "label", "label code"), reusedName(hint))
		wantUnique(t, db, "name used again", map[string]bool{"label": true, "name": true})
		genDown(t, db, d, migs)
		wantIndexes(t, db, d, "name given back", labelIndexes)
	})
}

// Two renames where one column takes the name the other gives up: the index
// name passes on too, whatever the order the indexes are listed in.
func TestRenamesHandAnIndexNameOn(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		before, after := hinted(nil, "a m"), hinted(map[string]string{"a": "z", "m": "a"}, "a z")
		before.Registry.(fkReg)[0].Config.Indices = []entity.Index{{Columns: []string{"a"}, Unique: true}, {Columns: []string{"m"}}}
		after.Registry.(fkReg)[0].Config.Indices = []entity.Index{{Columns: []string{"a"}}, {Columns: []string{"z"}, Unique: true}}
		want := func(when string) {
			wantIndexes(t, db, d, when, "idx_w_a idx_w_z")
			wantUnique(t, db, when, map[string]bool{"a": false, "z": true})
		}
		bootPlan(t, db, "before", before.Registry.(fkReg)...)
		applyDiff(t, db, after.Registry.(fkReg))
		want("live renames")
		fkExec(t, db, "DROP TABLE w")
		genChain(t, db, d, before, after)
		want("generated renames")
	})
}

// keyedPosts keys posts on key, with its column col unique by a field, or by
// an index without a Name.
func keyedPosts(key, col string, hint map[string]string, field bool) *entity.Entity {
	cfg := entity.EntityConfig{
		Table:      "posts",
		Fields:     []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: col, Type: schema.String, Required: true, Unique: field}},
		PrimaryKey: []string{key},
		Renames:    hint,
	}
	if !field {
		cfg.Indices = []entity.Index{{Columns: []string{col}, Unique: true}}
	}
	return entity.Define("posts", cfg.WithTimestamps(false))
}

func repliesToPosts() *entity.Entity {
	return entity.Define("replies", entity.EntityConfig{
		Table:      "replies",
		Fields:     []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "post", Type: schema.String}},
		PrimaryKey: []string{"id"},
		Relations:  []entity.Relation{entity.BelongsTo("parent", "posts", "post")},
	}.WithTimestamps(false))
}

// Postgres hangs a foreign key on the oldest unique index over the column it
// names. Once posts was keyed on code, that was the index code had before, and
// a rename that dropped the index was refused.
func TestLiveRenameUnderAForeignKey(t *testing.T) {
	for name, field := range map[string]bool{"index without a Name": false, "Unique column": true} {
		t.Run(name, func(t *testing.T) {
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
				replies, hint := repliesToPosts(), map[string]string{"code": "slug"}
				renamed := fkReg{keyedPosts("slug", "slug", hint, field), replies}
				for _, reg := range []fkReg{{keyedPosts("id", "code", nil, field)}, {keyedPosts("code", "code", nil, field)}, {keyedPosts("code", "code", nil, field), replies}, renamed} {
					applyDiff(t, db, reg)
				}
				kwDiffEmpty(t, db, renamed)
				bootPlan(t, db, "after the rename", renamed...)
				fkExec(t, db, "INSERT INTO posts (id, slug) VALUES ('1', 'p')", "INSERT INTO replies (id, post) VALUES ('r', 'p')")
				if _, err := db.Exec("INSERT INTO replies (id, post) VALUES ('s', 'none')"); err == nil {
					t.Error("replies takes a post that does not exist")
				}
				if _, err := db.Exec("INSERT INTO posts (id, slug) VALUES ('2', 'p')"); err == nil {
					t.Error("posts takes one slug twice")
				}
			})
		})
	}
}

// An index that becomes unique in the change that renames its column is made
// anew: a rename alone would keep it as it was.
func TestLiveRenameAppliesANewUnique(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		before, after := hinted(nil, "name"), hinted(map[string]string{"name": "label"}, "label")
		before.Registry.(fkReg)[0].Config.Indices = []entity.Index{{Columns: []string{"name"}}}
		after.Registry.(fkReg)[0].Config.Indices = []entity.Index{{Columns: []string{"label"}, Unique: true}}
		bootPlan(t, db, "before", before.Registry.(fkReg)...)
		changes := applyDiff(t, db, after.Registry.(fkReg))
		wantUnique(t, db, "after the rename", map[string]bool{"label": true})
		revert(t, db, changes)
		wantUnique(t, db, "after the Down", map[string]bool{"name": false})
		wantIndexes(t, db, d, "after the Down", "idx_w_name")
	})
}

// The same change can give a unique index up, which it says.
func TestLiveRenameGivesUpAUnique(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		before, after := hinted(nil, "name"), hinted(map[string]string{"name": "label"}, "label")
		before.Registry.(fkReg)[0].Config.Indices = []entity.Index{{Columns: []string{"name"}, Unique: true}}
		after.Registry.(fkReg)[0].Config.Indices = []entity.Index{{Columns: []string{"label"}}}
		bootPlan(t, db, "before", before.Registry.(fkReg)...)
		changes, err := migrate.DiffSchema(context.Background(), db, after.Registry)
		if err != nil {
			t.Fatal(err)
		}
		var refused *migrate.DestructiveChangeError
		if _, err := migrate.ApplySchemaDiff(context.Background(), db, changes); !errors.As(err, &refused) {
			t.Fatalf("applying %v = %v, want it refused as destructive", changes, err)
		}
		wantUnique(t, db, "after the refusal", map[string]bool{"name": true})
		fkApply(t, db, changes)
		wantUnique(t, db, "after the rename", map[string]bool{"label": false})
	})
}

// Hints that hand names on and have all run do nothing, however long the
// chain: each is done only once the next one is.
func TestFinishedRenameChainStays(t *testing.T) {
	cols := strings.Fields("c1 c2 c3 c4 c5 c6 c7 c8")
	hints := map[string]string{}
	for i, c := range cols[1:] {
		hints[cols[i]] = c
	}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		reg := hinted(hints, strings.Join(cols, " ")).Registry.(fkReg)
		bootPlan(t, db, "before", hinted(nil, strings.Join(cols, " ")).Registry.(fkReg)...)
		if changes, err := migrate.DiffSchema(context.Background(), db, reg); err != nil || len(changes) != 0 {
			t.Errorf("diff = %v, %v; want none", changes, err)
		}
	})
}
