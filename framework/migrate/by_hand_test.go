package migrate_test

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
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
