package migrate_test

import (
	"cmp"
	"database/sql"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	coremig "github.com/DonaldMurillo/gofastr/core/migrate"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

type madeByHand struct {
	from, to fkReg
	byHand   []string // the refusal names the first
	also     []string // rebuilt by the file
}

func changesMadeByHand(d migrate.Dialect) map[string]madeByHand {
	tags, labels := entity.Define("tags", keyedOn("tags", "id")), entity.Define("labels", keyedOn("labels", "id"))
	tagged := func(target, col string) *entity.Entity {
		return relatedTo(codeEntity("posts", "id"), entity.ManyToMany("tags", target, "post_tags", "post_id", col))
	}
	out := map[string]madeByHand{
		"a join table of another entity": {fkReg{tags, labels, tagged("tags", "tag_id")}, fkReg{tags, labels, tagged("labels", "tag_id")}, []string{"post_tags"}, nil},
		"a join table's column":          {fkReg{tags, labels, tagged("tags", "tag_id")}, fkReg{tags, labels, tagged("tags", "label_id")}, []string{"post_tags"}, nil},
	}
	counted := entity.Define("tags", keyedOn("tags", "id"))
	counted.Config.Fields[0].Type = schema.Int
	out["the type of a join table's key"] = madeByHand{fkReg{tags, labels, tagged("tags", "tag_id")}, fkReg{counted, labels, tagged("tags", "tag_id")}, []string{"post_tags", "tags"}, nil}
	if d == migrate.DialectSQLite {
		linked := linkEntity("replies", "post_id", true)
		self := func(n schema.FieldType) *entity.Entity {
			ent := linkEntity("posts", "up_id", true)
			ent.Config.Fields = append(ent.Config.Fields, schema.Field{Name: "n", Type: n})
			return ent
		}
		out["a table others reference"] = madeByHand{fkReg{linkEntity("posts", "code", false), linked},
			fkReg{relatedTo(linkEntity("posts", "code", false), entity.BelongsTo("best", "replies", "code")), linked}, []string{"posts"}, nil}
		out["a table with rows of its own"] = madeByHand{fkReg{self(schema.String)}, fkReg{self(schema.Int)}, []string{"posts"}, nil}
		out["the key others reference"] = madeByHand{fkReg{codeEntity("posts", "id", uxCode), linked}, fkReg{codeEntity("posts", "code"), linked}, []string{"posts"}, []string{"replies__rebuild"}}
	}
	return out
}

// byHandRuns is a folder of migrations the generator runs over.
type byHandRuns struct {
	*testing.T
	migrate.MigrationFileOptions
}

// next is the file for reg, "" when there is none.
func (g byHandRuns) next(reg fkReg, byHand ...string) (string, error) {
	g.ByHand = byHand
	path, err := migrate.GenerateMigrationFile(migrate.Plan{Registry: reg}, "next", g.MigrationFileOptions)
	if path == "" || err != nil {
		return "", err
	}
	raw, err := os.ReadFile(path)
	return string(raw), err
}

// up migrates db to reg with the generated file, after it rebuilds byHand and
// the tables that the generator refuses as migrations.md says.
func (g byHandRuns) up(db *sql.DB, reg fkReg, byHand ...string) []string {
	g.Helper()
	file, err := g.next(reg, byHand...)
	for err != nil {
		_, refused, found := strings.Cut(err.Error(), "--by-hand=")
		if !found {
			g.Fatal(err)
		}
		byHand = strings.Split(refused, ",")
		for _, table := range byHand {
			if len(reg.All()[table].Config.Renames) > 0 {
				byHand = append(byHand, g.names(db, `SELECT coalesce(group_concat(m.name), '') FROM sqlite_schema m JOIN pragma_foreign_key_list(m.name) f WHERE f."table" = $1`, table)...)
			}
		}
		slices.Sort(byHand)
		byHand = slices.Compact(byHand)
		file, err = g.next(reg, byHand...)
	}
	for _, table := range byHand {
		g.rebuild(db, reg, table)
	}
	if file == "" {
		return byHand
	}
	m := coremig.New(db, coremig.WithDialect(g.Dialect))
	if err := m.RegisterFromReader(strings.NewReader(file)); err != nil {
		g.Fatal(err)
	}
	if err := m.Up(g.Context()); err != nil {
		g.Fatalf("after %v by hand:\n%s\n%v", byHand, file, err)
	}
	return byHand
}

// names is the list that q makes of names with group_concat.
func (g byHandRuns) names(db *sql.DB, q, table string) []string {
	g.Helper()
	var names string
	if err := db.QueryRow(q, table).Scan(&names); err != nil {
		g.Fatal(err)
	}
	return strings.FieldsFunc(names, func(r rune) bool { return r == ',' })
}

func (g byHandRuns) rebuild(db *sql.DB, reg fkReg, table string) {
	g.Helper()
	ent := reg.All()[table]
	old := g.names(db, "SELECT group_concat(name) FROM pragma_table_info($1)", table)
	for i, col := range old {
		old[i] = cmp.Or(ent.Config.Renames[col], col)
	}
	into := strings.Join(old, ", ")
	for was, col := range ent.Config.Renames {
		old[slices.Index(old, col)] = was
	}
	made := migrate.SnapshotFromRegistry(reg, g.Dialect).TableDDL[table]
	fkExec(g.T, db, "PRAGMA foreign_keys=OFF; PRAGMA legacy_alter_table=ON; BEGIN;\n"+
		strings.Replace(made, " "+table+" (", " "+table+"_new (", 1)+";\n"+
		"INSERT INTO "+table+"_new ("+into+") SELECT "+strings.Join(old, ", ")+" FROM "+table+"; DROP TABLE "+table+"; ALTER TABLE "+table+"_new RENAME TO "+table+";\n"+
		"COMMIT; PRAGMA legacy_alter_table=OFF; PRAGMA foreign_keys=ON;")
}

func (g byHandRuns) snapshot() string {
	g.Helper()
	raw, err := os.ReadFile(filepath.Join(g.MigrationsDir, "schema.snapshot.json"))
	if err != nil {
		g.Fatal(err)
	}
	return string(raw)
}

func newByHandRuns(t *testing.T, d migrate.Dialect) byHandRuns {
	return byHandRuns{t, migrate.MigrationFileOptions{MigrationsDir: filepath.Join(t.TempDir(), "migrations"), Dialect: d}}
}

// A change the generator refuses is made by hand, and every later run refused
// it again, whatever else had changed.
func TestChangeMadeByHandIsTakenAsMade(t *testing.T) {
	for _, d := range bothDialects {
		for name, c := range changesMadeByHand(d) {
			t.Run(string(d)+" "+name, func(t *testing.T) { c.check(newByHandRuns(t, d)) })
		}
	}
}

var createdTable = regexp.MustCompile(`CREATE TABLE (?:IF NOT EXISTS )?(\w+)`)

func (c madeByHand) check(g byHandRuns) {
	if _, err := g.next(c.from); err != nil {
		g.Fatal(err)
	}
	before, to := g.snapshot(), append(slices.Clone(c.to), entity.Define("notes", keyedOn("notes", "id")))
	for i := range c.byHand {
		if i > 0 && g.Dialect == migrate.DialectPostgres {
			break // it can do the rest in the file
		}
		_, err := g.next(to, c.byHand[:i]...)
		if want := strings.Join(c.byHand[:i+1], ","); err == nil || !strings.HasSuffix(err.Error(), "run migrate generate with --by-hand="+want) || g.snapshot() != before {
			g.Fatalf("the refusal = %v; want it to name %s, and the snapshot kept", err, want)
		}
	}
	file, err := g.next(to, c.byHand...)
	if err != nil {
		g.Fatal(err)
	}
	var made []string
	for _, m := range createdTable.FindAllStringSubmatch(file, -1) {
		made = append(made, m[1])
	}
	if want := append([]string{"notes"}, c.also...); !slices.Equal(made, want) || strings.Contains(file, "ALTER TABLE tags") || strings.Contains(file, "DROP INDEX") {
		g.Errorf("the file makes %v, want %v and nothing else:\n%s", made, want, file)
	}
	if file, err := g.next(to); err != nil || file != "" {
		g.Errorf("the next run = %q, %v; want nothing", file, err)
	}
}

func TestByHandNamesATable(t *testing.T) {
	posts, linked := codeEntity("posts", "id"), linkEntity("replies", "post_id", true)
	for d, home := range map[migrate.Dialect]string{migrate.DialectSQLite: "main.", migrate.DialectPostgres: "public."} {
		g := newByHandRuns(t, d)
		if file, err := g.next(fkReg{posts, linked}, "posts", "replies"); err != nil || file != "" {
			t.Fatalf("%s: tables a first migration by hand made: %q, %v; want the snapshot alone", d, file, err)
		}
		before := g.snapshot()
		for _, wrong := range []string{"post", ""} {
			if _, err := g.next(fkReg{posts}, wrong); err == nil || !strings.Contains(err.Error(), "--by-hand") || g.snapshot() != before {
				t.Errorf("%s: ByHand %q = %v; want it refused and the snapshot kept", d, wrong, err)
			}
		}
		if file, err := g.next(fkReg{posts}, home+"Replies"); err != nil || file != "" {
			t.Errorf("%s: a table dropped by hand: %q, %v; want no file", d, file, err)
		}
		if strings.Contains(g.snapshot(), "replies") {
			t.Errorf("%s: the snapshot holds the table that is gone:\n%s", d, g.snapshot())
		}
	}
}

// The table made by hand references a new one, which the file created only
// after it dropped the old copy of a table that leads to it.
func TestNewTablesOfATableMadeByHandComeFirst(t *testing.T) {
	text := func(name string) schema.Field { return schema.Field{Name: name, Type: schema.String} }
	boards, cards := entity.Define("boards", keyedOn("boards", "id", text("top_id"))), entity.Define("cards", keyedOn("cards", "id", text("area_id"), text("desk_id")))
	after := fkReg{relatedTo(boards, entity.BelongsTo("top", "areas", "top_id")), entity.Define("desks", keyedOn("desks", "id")),
		relatedTo(entity.Define("areas", keyedOn("areas", "id", text("board_id"))), onDelete(entity.BelongsTo("board", "boards", "board_id"), entity.OnDeleteCascade)),
		relatedTo(cards, onDelete(entity.BelongsTo("area", "areas", "area_id"), entity.OnDeleteCascade), entity.BelongsTo("desk", "desks", "desk_id"))}
	db, g := testdb.Open(t, migrate.DialectSQLite), newByHandRuns(t, migrate.DialectSQLite)
	g.up(db, fkReg{boards, cards})
	fkExec(t, db, "INSERT INTO boards (id) VALUES ('b')")
	g.up(db, after, "cards")
	fkExec(t, db, "INSERT INTO areas (id, board_id) VALUES ('a', 'b')", "UPDATE boards SET top_id = 'a'", "INSERT INTO cards (id, area_id) VALUES ('c', 'a')")
}
