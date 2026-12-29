package migrate_test

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	coremig "github.com/DonaldMurillo/gofastr/core/migrate"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

var (
	bothDialects = []migrate.Dialect{migrate.DialectSQLite, migrate.DialectPostgres}
	uxCode       = entity.Index{Name: "ux_code", Columns: []string{"code"}, Unique: true}
	longLink     = "post_" + strings.Repeat("reference_", 7) + "id"
	updateGolden = flag.Bool("update-keyword-golden", false, "rewrite testdata/nonkeyword_*.golden")
)

func genChain(t *testing.T, db *sql.DB, d migrate.Dialect, plans ...migrate.Plan) []coremig.Migration {
	t.Helper()
	var migs []coremig.Migration
	var prev migrate.SchemaSnapshot
	for i, p := range plans {
		up, down, next := mustGenPlan(t, p, prev, d)
		prev = next
		if up == "" {
			continue
		}
		migs = append(migs, coremig.Migration{Version: uint64(i + 1), Name: fmt.Sprintf("m%d", i+1), Up: up, Down: down})
		m := coremig.New(db, coremig.WithDialect(d))
		for _, mg := range migs {
			mustOK(t, m.Register(mg))
		}
		if err := m.Up(context.Background()); err != nil {
			t.Fatalf("step %d Up:\n%s\n: %v", i+1, up, err)
		}
	}
	return migs
}

func genDown(t *testing.T, db *sql.DB, d migrate.Dialect, migs []coremig.Migration) {
	t.Helper()
	m := coremig.New(db, coremig.WithDialect(d))
	for _, mg := range migs {
		mustOK(t, m.Register(mg))
	}
	if err := m.Down(context.Background(), 1); err != nil {
		t.Fatalf("Down:\n%s\n: %v", migs[len(migs)-1].Down, err)
	}
}

func indexNames(t *testing.T, db *sql.DB, d migrate.Dialect, table string) []string {
	t.Helper()
	q := `SELECT name FROM sqlite_master WHERE type = 'index' AND tbl_name = ? AND name NOT LIKE 'sqlite_autoindex%' ORDER BY name`
	if d == migrate.DialectPostgres {
		q = `SELECT indexname FROM pg_indexes WHERE tablename = $1 AND schemaname = current_schema() AND indexname NOT LIKE '%_pkey' ORDER BY indexname`
	}
	return sqltest.Column(t, db, q, table)
}

func fkRunStep(t *testing.T, db *sql.DB, _ migrate.Dialect, v uint64, up string) {
	t.Helper()
	if up == "" {
		t.Fatalf("step %d generated nothing", v)
	}
	if _, err := db.Exec(up); err != nil {
		t.Fatalf("step %d:\n%s\n: %v", v, up, err)
	}
}

func keyedOn(table, key string, more ...schema.Field) entity.EntityConfig {
	return entity.EntityConfig{
		Table: table, PrimaryKey: []string{key},
		Fields: append([]schema.Field{{Name: key, Type: schema.String, Required: true}}, more...),
	}.WithTimestamps(false)
}

func codeEntity(table, key string, idx ...entity.Index) *entity.Entity {
	cfg := keyedOn(table, "id", schema.Field{Name: "code", Type: schema.String, Required: true})
	cfg.PrimaryKey, cfg.Indices = []string{key}, idx
	return entity.Define(table, cfg)
}

func linkEntity(table, col string, linked bool) *entity.Entity {
	cfg := keyedOn(table, "id", schema.Field{Name: col, Type: schema.String})
	if linked {
		cfg.Relations = []entity.Relation{entity.BelongsTo("post", "posts", col)}
	}
	return entity.Define(table, cfg)
}

func relatedTo(ent *entity.Entity, relations ...entity.Relation) *entity.Entity {
	out := *ent
	out.Config.Relations = relations
	return &out
}

func onDelete(rel entity.Relation, action entity.OnDeleteAction) entity.Relation {
	rel.OnDelete = action
	return rel
}

func onTable(ent *entity.Entity, table string) *entity.Entity {
	out := *ent
	out.Config.Table = table
	return &out
}

func ownedBy(ent *entity.Entity, col string) *entity.Entity {
	out := *ent
	out.Config.Scope = &entity.ScopeConfig{OwnerField: col}
	return &out
}

func withFields(ent *entity.Entity, more ...schema.Field) *entity.Entity {
	out := *ent
	out.Config.Fields = append(append([]schema.Field(nil), ent.Config.Fields...), more...)
	return &out
}

func generated(t *testing.T, d migrate.Dialect, from, to fkReg) string {
	t.Helper()
	up, _, _ := mustGenMig(t, to, migrate.SnapshotFromRegistry(from, d), d)
	return up
}

func keyDefs(t *testing.T, db *sql.DB, d migrate.Dialect) string {
	t.Helper()
	q := `SELECT coalesce(string_agg(conrelid::regclass || ' ' || pg_get_constraintdef(oid), E'\n' ORDER BY conrelid::regclass::text, conname), '')
		FROM pg_constraint WHERE contype = 'f' AND connamespace = current_schema()::regnamespace`
	if d == migrate.DialectSQLite {
		q = `SELECT coalesce(group_concat(def, char(10)), '') FROM (
			SELECT tbl || ' FOREIGN KEY (' || group_concat(col, ', ') || ') REFERENCES ' || parent || '(' || group_concat(ref, ', ') || ')' ||
				CASE act WHEN 'NO ACTION' THEN '' ELSE ' ON DELETE ' || act END AS def
			FROM (SELECT m.name AS tbl, f.id AS id, f."from" AS col, f."table" AS parent, f."to" AS ref, f.on_delete AS act
				FROM sqlite_master m JOIN pragma_foreign_key_list(m.name) f WHERE m.type = 'table' ORDER BY m.name, f.id DESC, f.seq)
			GROUP BY tbl, id ORDER BY tbl, id DESC)`
	}
	var out string
	mustOK(t, db.QueryRow(q).Scan(&out))
	return out
}

func checkKeptKeys(t *testing.T, d migrate.Dialect, want string, steps []fkReg) {
	t.Helper()
	db := testdb.Open(t, d)
	plans := make([]migrate.Plan, len(steps))
	for i, reg := range steps {
		plans[i] = migrate.Plan{Registry: reg}
	}
	genChain(t, db, d, plans[:len(plans)-1]...)
	before := keyDefs(t, db, d)
	migs := genChain(t, db, d, plans...)
	if got := keyDefs(t, db, d); got != want {
		t.Errorf("Up fks:\n%s\nwant:\n%s", got, want)
	}
	if migs[len(migs)-1].Down == "" {
		return
	}
	genDown(t, db, d, migs)
	if got := keyDefs(t, db, d); got != before {
		t.Errorf("Down fks:\n%s\nwant:\n%s", got, before)
	}
}

type relationCase struct {
	want  string
	steps []fkReg
}

func checkRelations(t *testing.T, d migrate.Dialect, cases map[string]relationCase) {
	for name, c := range cases {
		t.Run(string(d)+" "+name, func(t *testing.T) {
			checkKeptKeys(t, d, c.want, c.steps)
			last := migrate.Plan{Registry: c.steps[len(c.steps)-1]}
			if up, _, _ := mustGenPlan(t, last, migrate.SnapshotFromPlan(last, d), d); up != "" {
				t.Errorf("repeat generated %q", up)
			}
		})
	}
}

func checkDiffed(t *testing.T, want string, steps []fkReg) {
	t.Helper()
	db := testdb.Open(t, migrate.DialectPostgres)
	mustAuto(t, db, steps[0])
	applyDiff(t, db, steps[1])
	if got := keyDefs(t, db, migrate.DialectPostgres); got != want {
		t.Errorf("diff fks:\n%s\nwant:\n%s", got, want)
	}
	noDifference(t, db, steps[1])
}

// ---- Generated relation tests ----

func TestGeneratedFileFollowsChangedRelations(t *testing.T) {
	const onPosts = "replies FOREIGN KEY (post_id) REFERENCES posts(id)"
	posts, articles := codeEntity("posts", "id"), codeEntity("articles", "id")
	bare, linked := linkEntity("replies", "post_id", false), linkEntity("replies", "post_id", true)
	post := linked.Config.Relations[0]
	renamed := linkEntity("replies", "link", true)
	renamed.Config.Renames = map[string]string{"post_id": "link"}
	slugged := entity.Define("posts", keyedOn("posts", "slug", schema.Field{Name: "code", Type: schema.String, Required: true}))
	slugged.Config.Renames = map[string]string{"id": "slug"}
	pair := entity.Define("pairs", keyedOn("pairs", "a", schema.Field{Name: "b", Type: schema.String, Required: true}))
	pair.Config.PrimaryKey = []string{"a", "b"}
	paired := func(cols ...string) *entity.Entity {
		ent := entity.Define("links", keyedOn("links", "id", schema.Field{Name: "x", Type: schema.String}, schema.Field{Name: "y", Type: schema.String}))
		return relatedTo(ent, entity.Relation{Type: entity.RelManyToOne, Name: "pair", Entity: "pairs", ForeignKey: cols})
	}
	raw := func(fks ...migrate.ForeignKey) *entity.Entity {
		return migrate.Table{Name: "notes", ForeignKeys: fks, Columns: []migrate.Column{{Name: "id", Type: schema.String, PrimaryKey: true}, {Name: "post_id", Type: schema.String}}}.ToEntity()
	}
	tags := entity.Define("tags", keyedOn("tags", "id"))
	tagged := func(p *entity.Entity) *entity.Entity {
		return relatedTo(p, entity.ManyToMany("tags", "tags", "post_tags", "post_id", "tag_id"))
	}
	cases := map[string]relationCase{
		"added":                                  {onPosts, []fkReg{{posts, bare}, {posts, linked}}},
		"removed":                                {"", []fkReg{{posts, linked}, {posts, bare}}},
		"added with its column":                  {onPosts, []fkReg{{posts, entity.Define("replies", keyedOn("replies", "id"))}, {posts, linked}}},
		"removed with its column":                {"", []fkReg{{posts, linked}, {posts, entity.Define("replies", keyedOn("replies", "id"))}}},
		"added with its parent":                  {onPosts, []fkReg{{bare}, {posts, linked}}},
		"new parent":                             {"replies FOREIGN KEY (post_id) REFERENCES articles(id)", []fkReg{{posts, articles, linked}, {posts, articles, relatedTo(bare, entity.BelongsTo("post", "articles", "post_id"))}}},
		"new action":                             {onPosts + " ON DELETE CASCADE", []fkReg{{posts, linked}, {posts, relatedTo(bare, onDelete(post, entity.OnDeleteCascade))}}},
		"added with a rename":                    {"replies FOREIGN KEY (link) REFERENCES posts(id)", []fkReg{{posts, bare}, {posts, renamed}}},
		"removed with a rename":                  {"", []fkReg{{posts, linked}, {posts, relatedTo(renamed)}}},
		"added to a raw table":                   {"notes FOREIGN KEY (post_id) REFERENCES posts(id)", []fkReg{{posts, raw()}, {posts, raw(migrate.ForeignKey{Columns: []string{"post_id"}, RefTable: "posts"})}}},
		"composite pairs swap":                   {"links FOREIGN KEY (y, x) REFERENCES pairs(a, b)", []fkReg{{pair, paired("x", "y")}, {pair, paired("y", "x")}}},
		"added with a column that has a default": {onPosts, []fkReg{{posts, entity.Define("replies", keyedOn("replies", "id"))}, {posts, relatedTo(entity.Define("replies", keyedOn("replies", "id", schema.Field{Name: "post_id", Type: schema.String, Default: "p"})), post)}}},
		"removed, then the parent goes":          {"", []fkReg{{posts, linked}, {posts, bare}, {bare}}},
		"the key a pivot references is renamed":  {"post_tags FOREIGN KEY (post_id) REFERENCES posts(slug) ON DELETE CASCADE\npost_tags FOREIGN KEY (tag_id) REFERENCES tags(id) ON DELETE CASCADE", []fkReg{{tagged(posts), tags}, {tagged(slugged), tags}}},
	}
	checkRelations(t, migrate.DialectSQLite, cases)
	cases["added as the parent's key is renamed"] = relationCase{"replies FOREIGN KEY (post_id) REFERENCES posts(slug)", []fkReg{{posts, bare}, {slugged, linked}}}
	cases["removed as the parent's key is renamed"] = relationCase{"", []fkReg{{posts, linked}, {slugged, bare}}}
	checkRelations(t, migrate.DialectPostgres, cases)
}

func TestGeneratedRelationLeavesAHandAddedKey(t *testing.T) {
	const d = migrate.DialectPostgres
	db := testdb.Open(t, d)
	posts, articles := codeEntity("posts", "id"), codeEntity("articles", "id")
	before := migrate.Plan{Registry: fkReg{posts, articles, linkEntity("replies", "post_id", true)}}
	genChain(t, db, d, before)
	fkExec(t, db, "ALTER TABLE replies ADD FOREIGN KEY (post_id) REFERENCES articles(id)")
	genChain(t, db, d, before, migrate.Plan{Registry: fkReg{posts, articles, linkEntity("replies", "post_id", false)}})
	if got := keyDefs(t, db, d); got != "replies FOREIGN KEY (post_id) REFERENCES articles(id)" {
		t.Errorf("got %q", got)
	}
}

func TestGeneratedRelationMeetsPostgresKeyChange(t *testing.T) {
	const onCode = "replies FOREIGN KEY (post_id) REFERENCES posts(code)"
	posts, coded := codeEntity("posts", "id"), codeEntity("posts", "code")
	bare, linked := linkEntity("replies", "post_id", false), linkEntity("replies", "post_id", true)
	cascade := relatedTo(bare, onDelete(linked.Config.Relations[0], entity.OnDeleteCascade))
	longBare, longLinked := linkEntity("replies", longLink, false), linkEntity("replies", longLink, true)
	external := codeEntity("posts", "id")
	external.Config.Unmanaged = true
	checkRelations(t, migrate.DialectPostgres, map[string]relationCase{
		"removed, then the key changes":   {"", []fkReg{{posts, linked}, {posts, bare}, {coded, bare}}},
		"added with the key change":       {onCode, []fkReg{{posts, bare}, {coded, linked}}},
		"added with its column and a key": {onCode, []fkReg{{posts, entity.Define("replies", keyedOn("replies", "id"))}, {coded, linked}}},
		"action and key change":           {onCode + " ON DELETE CASCADE", []fkReg{{posts, linked}, {coded, cascade}}},
		"added over 63 bytes":             {"replies FOREIGN KEY (" + longLink[:63] + ") REFERENCES posts(id)", []fkReg{{posts, longBare}, {posts, longLinked}}},
		"removed over 63 bytes":           {"", []fkReg{{posts, longLinked}, {posts, longBare}}},
		"parent turns unmanaged":          {"", []fkReg{{posts, linked}, {external, bare}}},
	})
}

func TestKeyChangeReleasesRemovedRelation(t *testing.T) {
	self := func(key string, linked bool) *entity.Entity {
		ent := withFields(codeEntity("posts", key), schema.Field{Name: "up_id", Type: schema.String})
		if linked {
			ent.Config.Relations = []entity.Relation{entity.BelongsTo("up", "posts", "up_id")}
		}
		return ent
	}
	for name, c := range map[string]struct{ child, after *entity.Entity }{
		"relation removed, table before the parent": {linkEntity("comments", "post_id", true), linkEntity("comments", "post_id", false)},
		"relation removed, table after the parent":  {linkEntity("replies", "post_id", true), linkEntity("replies", "post_id", false)},
		"column removed":        {linkEntity("replies", "post_id", true), entity.Define("replies", keyedOn("replies", "id"))},
		"name cut by Postgres":  {linkEntity("replies", longLink, true), linkEntity("replies", longLink, false)},
		"relation names itself": {},
	} {
		t.Run(name, func(t *testing.T) {
			steps := []fkReg{{codeEntity("posts", "id"), c.child}, {codeEntity("posts", "code"), c.after}}
			if c.child == nil {
				steps = []fkReg{{self("id", true)}, {self("code", false)}}
			}
			checkKeptKeys(t, migrate.DialectPostgres, "", steps)
			checkDiffed(t, "", steps)
		})
	}
}

func TestKeyChangeMeetsAKeyThatMoves(t *testing.T) {
	tags := entity.Define("tags", keyedOn("tags", "id"))
	to := func(ent *entity.Entity, parent, col string) *entity.Entity {
		return relatedTo(ent, entity.BelongsTo("to", parent, col))
	}
	posts := func(parent string) *entity.Entity {
		return to(withFields(codeEntity("posts", "id"), schema.Field{Name: "x_id", Type: schema.String}), parent, "x_id")
	}
	replies := func(key, parent string) *entity.Entity {
		return to(withFields(codeEntity("replies", key), schema.Field{Name: "post_id", Type: schema.String}), parent, "post_id")
	}
	self := func(key, col string) *entity.Entity {
		ent := withFields(codeEntity("posts", key), schema.Field{Name: col, Type: schema.String})
		if col != "up_id" {
			ent.Config.Renames = map[string]string{"up_id": col}
		}
		return ent
	}
	cases := map[string]relationCase{
		"into a circle":                       {"posts FOREIGN KEY (x_id) REFERENCES replies(code)\nreplies FOREIGN KEY (post_id) REFERENCES posts(id)", []fkReg{{tags, posts("tags"), replies("id", "posts")}, {tags, posts("replies"), replies("code", "posts")}}},
		"away from the key":                   {"replies FOREIGN KEY (post_id) REFERENCES tags(id)", []fkReg{{tags, codeEntity("posts", "id"), replies("id", "posts")}, {tags, codeEntity("posts", "code"), replies("id", "tags")}}},
		"gone, from a column with a new name": {"", []fkReg{{to(self("id", "up_id"), "posts", "up_id")}, {self("code", "parent_id")}}},
	}
	checkRelations(t, migrate.DialectPostgres, cases)
	for name, c := range cases {
		t.Run("DiffSchema "+name, func(t *testing.T) { checkDiffed(t, c.want, c.steps) })
	}
}

func TestGeneratedRelationClosesACircle(t *testing.T) {
	const back = "articles FOREIGN KEY (post_id) REFERENCES posts(id)\n"
	plain := func(more ...schema.Field) *entity.Entity {
		return entity.Define("posts", keyedOn("posts", "id", more...))
	}
	link := schema.Field{Name: "best_id", Type: schema.String}
	articles := linkEntity("articles", "post_id", true)
	closed := relatedTo(plain(link), entity.BelongsTo("best", "articles", "best_id"))
	cases := map[string]relationCase{
		"with its column":   {back + "posts FOREIGN KEY (best_id) REFERENCES articles(id)", []fkReg{{plain()}, {closed, articles}}},
		"on its old column": {back + "posts FOREIGN KEY (best_id) REFERENCES articles(id)", []fkReg{{plain(link)}, {closed, articles}}},
	}
	for _, d := range bothDialects {
		if d == migrate.DialectPostgres {
			tags, slugged := entity.Define("tags", keyedOn("tags", "id")), entity.Define("tags", keyedOn("tags", "slug"))
			slugged.Config.Renames = map[string]string{"id": "slug"}
			tagged := relatedTo(entity.Define("articles", keyedOn("articles", "id", schema.Field{Name: "post_id", Type: schema.String}, schema.Field{Name: "tag_id", Type: schema.String})),
				articles.Config.Relations[0], entity.BelongsTo("tag", "tags", "tag_id"))
			cases["as another key is renamed"] = relationCase{"articles FOREIGN KEY (post_id) REFERENCES posts(id)\narticles FOREIGN KEY (tag_id) REFERENCES tags(slug)\nposts FOREIGN KEY (best_id) REFERENCES articles(id)",
				[]fkReg{{plain(link), tags}, {closed, slugged, tagged}}}
		}
		checkRelations(t, d, cases)
		t.Run(string(d)+" with rows", func(t *testing.T) {
			db := testdb.Open(t, d)
			before, after := migrate.Plan{Registry: fkReg{plain(link)}}, migrate.Plan{Registry: fkReg{closed, articles}}
			genChain(t, db, d, before)
			fkExec(t, db, "INSERT INTO posts (id) VALUES ('p')")
			genChain(t, db, d, before, after)
			fkExec(t, db, "INSERT INTO articles (id, post_id) VALUES ('a', 'p')", "UPDATE posts SET best_id = 'a'")
			if _, err := db.Exec("UPDATE posts SET best_id = 'nobody'"); err == nil {
				t.Error("orphan accepted")
			}
		})
	}
}

func TestTablesOfACircleComeBeforeItsRebuild(t *testing.T) {
	text := func(name string) schema.Field { return schema.Field{Name: name, Type: schema.String} }
	posts := entity.Define("posts", keyedOn("posts", "id", text("best_id")))
	writers := relatedTo(entity.Define("writers", keyedOn("writers", "id", text("team_id"))), onDelete(entity.BelongsTo("team", "zteams", "team_id"), entity.OnDeleteCascade))
	teams := relatedTo(entity.Define("zteams", keyedOn("zteams", "id", text("lead_id"))), entity.BelongsTo("lead", "writers", "lead_id"))
	for _, d := range bothDialects {
		for _, name := range []string{"articles", "replies"} {
			t.Run(string(d)+" "+name, func(t *testing.T) {
				db, closed := testdb.Open(t, d), relatedTo(posts, entity.BelongsTo("best", name, "best_id"))
				added := relatedTo(entity.Define(name, keyedOn(name, "id", text("post_id"), text("author_id"))),
					onDelete(entity.BelongsTo("post", "posts", "post_id"), entity.OnDeleteCascade), entity.BelongsTo("author", "writers", "author_id"))
				before, after := migrate.Plan{Registry: fkReg{posts}}, migrate.Plan{Registry: fkReg{closed, added, writers, teams}}
				genChain(t, db, d, before)
				fkExec(t, db, "INSERT INTO posts (id) VALUES ('p')")
				genChain(t, db, d, before, after)
				fkExec(t, db, "INSERT INTO "+name+" (id, post_id) VALUES ('a', 'p')", "UPDATE posts SET best_id = 'a'")
			})
		}
	}
}

func TestKeyRenamedAsACircleCloses(t *testing.T) {
	for _, d := range bothDialects {
		for _, name := range []string{"articles", "replies"} {
			t.Run(string(d)+" "+name, func(t *testing.T) {
				renamed := relatedTo(entity.Define("posts", keyedOn("posts", "slug", schema.Field{Name: "best_id", Type: schema.String})), entity.BelongsTo("best", name, "best_id"))
				renamed.Config.Renames = map[string]string{"id": "slug"}
				before := migrate.Plan{Registry: fkReg{entity.Define("posts", keyedOn("posts", "id")), linkEntity(name, "post_id", false)}}
				db := testdb.Open(t, d)
				genChain(t, db, d, before)
				fkExec(t, db, "INSERT INTO posts (id) VALUES ('p')", "INSERT INTO "+name+" (id, post_id) VALUES ('a', 'p')")
				genChain(t, db, d, before, migrate.Plan{Registry: fkReg{renamed, linkEntity(name, "post_id", true)}})
				fkExec(t, db, "UPDATE posts SET best_id = 'a' WHERE slug = 'p'")
			})
		}
	}
}

func TestSameRelationGeneratesNothing(t *testing.T) {
	posts, linked := codeEntity("posts", "id"), linkEntity("replies", "post_id", true)
	spelled := relatedTo(linked, onDelete(linked.Config.Relations[0], entity.OnDeleteNoAction))
	for _, d := range bothDialects {
		snap := migrate.SnapshotFromRegistry(fkReg{posts, linked}, d)
		for _, prev := range []migrate.SchemaSnapshot{migrate.SnapshotFromRegistry(fkReg{posts, spelled}, d), {Tables: snap.Tables, Indices: snap.Indices}} {
			if up, _, _ := mustGenMig(t, fkReg{posts, linked}, prev, d); up != "" {
				t.Errorf("%s: up = %q", d, up)
			}
		}
	}
}

func TestGeneratedRelationRebuildsWithRows(t *testing.T) {
	const d = migrate.DialectSQLite
	posts, bare, linked := codeEntity("posts", "id"), linkEntity("replies", "post_id", false), linkEntity("replies", "post_id", true)
	db := testdb.Open(t, d)
	up1, _, snap := mustGenMig(t, fkReg{posts, bare}, migrate.SchemaSnapshot{}, d)
	fkExec(t, db, up1, "INSERT INTO posts (id, code) VALUES ('p', 'c')", "INSERT INTO replies (id, post_id) VALUES ('r', 'p')")
	up2, down, _ := mustGenMig(t, fkReg{posts, linked}, snap, d)
	if down != "" {
		t.Fatalf("down = %q", down)
	}
	fkExec(t, db, up2)
	if _, err := db.Exec("DELETE FROM posts"); err == nil {
		t.Error("parent deleted with child")
	}
	db = testdb.Open(t, d)
	plain := linkEntity("replies", "note", false)
	defaulted := withFields(plain, schema.Field{Name: "post_id", Type: schema.String, Default: "p"})
	before, after := migrate.Plan{Registry: fkReg{posts, plain}}, migrate.Plan{Registry: fkReg{posts, relatedTo(defaulted, linked.Config.Relations...)}}
	genChain(t, db, d, before)
	fkExec(t, db, "INSERT INTO posts (id, code) VALUES ('p', 'c')", "INSERT INTO replies (id) VALUES ('r')")
	genChain(t, db, d, before, after)
	if _, err := db.Exec("DELETE FROM posts"); err == nil {
		t.Error("parent deleted with defaulted child")
	}
	self := func(n schema.FieldType, l bool) *entity.Entity {
		return withFields(linkEntity("posts", "up_id", l), schema.Field{Name: "n", Type: n})
	}
	owned := func(rels ...entity.Relation) *entity.Entity {
		return relatedTo(linkEntity("posts", "reply_id", false), rels...)
	}
	for name, steps := range map[string][2]fkReg{
		"other table":     {{self(schema.Int, false), linked}, {self(schema.Int, true), linked}},
		"own rows":        {{self(schema.Int, false)}, {self(schema.Int, true)}},
		"own rows retype": {{self(schema.String, true)}, {self(schema.Int, true)}},
		"both ways":       {{owned(), bare}, {owned(entity.BelongsTo("reply", "replies", "reply_id")), linked}},
	} {
		if up, _, _, err := migrate.GenerateMigration(steps[1], migrate.SnapshotFromRegistry(steps[0], d), d); err == nil || !strings.Contains(err.Error(), "cannot generate this SQLite table rebuild") {
			t.Errorf("%s: err=%v up=%q", name, err, up)
		}
	}
}

func TestGeneratedRelationOntoAnotherSchema(t *testing.T) {
	const d = migrate.DialectPostgres
	db := testdb.Open(t, d)
	var home string
	mustOK(t, db.QueryRow("SELECT current_schema()").Scan(&home))
	other := home[:min(len(home), 59)] + "_b"
	fkExec(t, db, "CREATE SCHEMA "+other)
	t.Cleanup(func() { fkExec(t, db, "DROP TABLE IF EXISTS replies", "DROP SCHEMA "+other+" CASCADE") })
	posts, archive, bare, linked := codeEntity("posts", "id"), codeEntity("z_archive", "id"), linkEntity("replies", "post_id", false), linkEntity("replies", "post_id", true)
	archive.Config.Table = other + ".posts"
	moved := relatedTo(bare, entity.BelongsTo("post", "z_archive", "post_id"))
	var plans []migrate.Plan
	for _, child := range []*entity.Entity{linked, moved, bare, moved, linked} {
		plans = append(plans, migrate.Plan{Registry: fkReg{posts, archive, child}})
		migs := genChain(t, db, d, plans...)
		want := ""
		if len(child.Config.Relations) > 0 {
			want = "replies FOREIGN KEY (post_id) REFERENCES " + map[string]string{"posts": "posts", "z_archive": other + ".posts"}[child.Config.Relations[0].Entity] + "(id)"
		}
		if got := keyDefs(t, db, d); got != want {
			t.Errorf("fks = %q, want %q", got, want)
		}
		if len(plans) == 3 {
			genDown(t, db, d, migs)
			if got := keyDefs(t, db, d); got != "replies FOREIGN KEY (post_id) REFERENCES "+other+".posts(id)" {
				t.Errorf("down fks = %q", got)
			}
			genChain(t, db, d, plans...)
		}
	}
}

func TestRecordedOwnerKeyIsLeftToRepair(t *testing.T) {
	const d = migrate.DialectSQLite
	posts, linked := codeEntity("posts", "id"), linkEntity("replies", "post_id", true)
	likes := relatedTo(linkEntity("likes", "reply_id", false), entity.BelongsTo("reply", "replies", "reply_id"))
	owned := ownedBy(linked, "post_id")
	if up, _, _ := mustGenMig(t, fkReg{posts, owned, likes}, migrate.SnapshotFromRegistry(fkReg{posts, linked, likes}, d), d); strings.Contains(up, "CREATE TABLE") {
		t.Errorf("unexpected rebuild:\n%s", up)
	}
}

func TestRepointedPivotRefused(t *testing.T) {
	tags, labels := entity.Define("tags", keyedOn("tags", "id")), entity.Define("labels", keyedOn("labels", "id"))
	tagged := func(target string) fkReg {
		return fkReg{tags, labels, relatedTo(codeEntity("posts", "id"), entity.ManyToMany("tags", target, "post_tags", "post_id", "tag_id"))}
	}
	for _, d := range bothDialects {
		if up, _, _, err := migrate.GenerateMigration(tagged("labels"), migrate.SnapshotFromRegistry(tagged("tags"), d), d); err == nil || !strings.Contains(err.Error(), `pivot table "post_tags"`) {
			t.Errorf("%s: up=%q err=%v", d, up, err)
		}
	}
}

// ---- Generated relation edge cases ----

func TestSpellingOfAParentIsNoRelationChange(t *testing.T) {
	posts, linked := codeEntity("posts", "id"), linkEntity("replies", "post_id", true)
	external := *posts
	external.Config.Unmanaged = true
	tags := entity.Define("tags", keyedOn("tags", "id"))
	reg := func(prefix string) fkReg {
		tagged := relatedTo(codeEntity("notes", "id"), entity.ManyToMany("tags", "tags", "note_tags", "note_id", "tag_id"))
		return fkReg{onTable(posts, prefix+"posts"), linked, onTable(tags, prefix+"tags"), tagged}
	}
	for d, s := range map[migrate.Dialect]string{migrate.DialectSQLite: "main.", migrate.DialectPostgres: "public."} {
		for name, up := range map[string]string{"qualified": generated(t, d, reg(""), reg(s)), "bare": generated(t, d, reg(s), reg("")), "unmanaged": generated(t, d, fkReg{&external, linked}, fkReg{onTable(&external, s+"posts"), linked})} {
			if up != "" {
				t.Errorf("%s %s:\n%s", d, name, up)
			}
		}
	}
	const d = migrate.DialectSQLite
	db := testdb.Open(t, d)
	db.SetMaxOpenConns(1)
	fkExec(t, db, "ATTACH ':memory:' AS aux")
	likes := relatedTo(linkEntity("likes", "reply_id", false), entity.BelongsTo("reply", "replies", "reply_id"))
	auxLinked := relatedTo(entity.Define("old_replies", linkEntity("aux.replies", "post_id", false).Config), entity.BelongsTo("post", "archive", "post_id"))
	attached := fkReg{onTable(codeEntity("archive", "id"), "aux.posts"), posts, linked, likes, auxLinked}
	if up := generated(t, d, attached, attached); up != "" {
		t.Errorf("attached:\n%s", up)
	}
	mustAuto(t, db, attached)
	noDifference(t, db, attached)
}

func TestGeneratedRelationIsReadAsDeclared(t *testing.T) {
	const onPosts = "replies FOREIGN KEY (post_id) REFERENCES posts(id)"
	posts, none := codeEntity("posts", "id"), entity.Define("replies", keyedOn("replies", "id"))
	cased := relatedTo(linkEntity("replies", "post_id", false), entity.BelongsTo("post", "posts", "Post_ID"))
	pair := entity.Define("pairs", keyedOn("pairs", "a", schema.Field{Name: "b", Type: schema.String, Required: true}))
	pair.Config.PrimaryKey = []string{"a", "b"}
	links := entity.Define("links", keyedOn("links", "id", schema.Field{Name: "x", Type: schema.String}, schema.Field{Name: "y", Type: schema.String}))
	onPair := func(name string, cols ...string) entity.Relation {
		return entity.Relation{Type: entity.RelManyToOne, Name: name, Entity: "pairs", ForeignKey: cols}
	}
	two := withFields(linkEntity("replies", "post_id", true), schema.Field{Name: "next_id", Type: schema.String})
	straight, crossed := onPair("p", "x", "y"), onPair("q", "y", "x")
	cases := map[string]relationCase{
		"column in another case":           {onPosts, []fkReg{{posts, none}, {posts, cased}}},
		"one of two onto one table":        {onPosts, []fkReg{{posts, relatedTo(two, two.Config.Relations[0], entity.BelongsTo("next", "posts", "next_id"))}, {posts, two}}},
		"one of two on the same columns":   {"links FOREIGN KEY (x, y) REFERENCES pairs(a, b)", []fkReg{{pair, relatedTo(links, straight, crossed)}, {pair, relatedTo(links, straight)}}},
		"a second one on the same columns": {"links FOREIGN KEY (x, y) REFERENCES pairs(a, b)\nlinks FOREIGN KEY (y, x) REFERENCES pairs(a, b)", []fkReg{{pair, relatedTo(links, straight)}, {pair, relatedTo(links, straight, crossed)}}},
	}
	for _, d := range bothDialects {
		checkRelations(t, d, cases)
	}
	const d = migrate.DialectSQLite
	raw := func(cols ...migrate.Column) *entity.Entity {
		var fks []migrate.ForeignKey
		if len(cols) > 0 {
			fks = []migrate.ForeignKey{{Columns: []string{"post_id"}, RefTable: "posts"}}
		}
		return migrate.Table{Name: "notes", ForeignKeys: fks, Columns: append([]migrate.Column{{Name: "id", Type: schema.String, PrimaryKey: true}}, cols...)}.ToEntity()
	}
	for sqlType, rebuilt := range map[string]bool{"TEXT default 'p'": true, "TEXT CHECK (post_id <> 'default')": false} {
		db := testdb.Open(t, d)
		before, after := migrate.Plan{Registry: fkReg{posts, raw()}}, migrate.Plan{Registry: fkReg{posts, raw(migrate.Column{Name: "post_id", RawType: sqlType})}}
		genChain(t, db, d, before)
		fkExec(t, db, "INSERT INTO posts (id, code) VALUES ('p', 'c')", "INSERT INTO notes (id) VALUES ('n')")
		migs := genChain(t, db, d, before, after)
		if got := keyDefs(t, db, d); got != "notes FOREIGN KEY (post_id) REFERENCES posts(id)" {
			t.Errorf("%s: fks = %q", sqlType, got)
		}
		if strings.Contains(migs[1].Up, "CREATE TABLE") != rebuilt {
			t.Errorf("%s: rebuilt=%v", sqlType, !rebuilt)
		}
	}
}

func TestGeneratedRelationTakesThePlaceOfAKey(t *testing.T) {
	const d = migrate.DialectPostgres
	posts, bare, linked := codeEntity("posts", "id"), linkEntity("replies", "post_id", false), linkEntity("replies", "post_id", true)
	cascade := relatedTo(linked, onDelete(linked.Config.Relations[0], entity.OnDeleteCascade))
	articles := linkEntity("articles", "post_id", true)
	best := withFields(posts, schema.Field{Name: "best_id", Type: schema.String})
	closed := relatedTo(best, entity.BelongsTo("best", "articles", "best_id"))
	for name, c := range map[string]struct {
		want                  string
		booted, before, after fkReg
	}{
		"boot made it":         {"replies FOREIGN KEY (post_id) REFERENCES posts(id) ON DELETE CASCADE", fkReg{posts, cascade}, fkReg{posts, bare}, fkReg{posts, cascade}},
		"it was left behind":   {"replies FOREIGN KEY (post_id) REFERENCES posts(id) ON DELETE CASCADE", fkReg{posts, linked}, fkReg{posts, bare}, fkReg{posts, cascade}},
		"boot closed a circle": {"articles FOREIGN KEY (post_id) REFERENCES posts(id)\nposts FOREIGN KEY (best_id) REFERENCES articles(id)", fkReg{closed, articles}, fkReg{best, articles}, fkReg{closed, articles}},
	} {
		db := testdb.Open(t, d)
		mustAuto(t, db, c.booted)
		fkExec(t, db, generated(t, d, c.before, c.after))
		if got := keyDefs(t, db, d); got != c.want {
			t.Errorf("%s:\n%s\nwant:\n%s", name, got, c.want)
		}
	}
}

func TestOldSnapshotLeavesKeysAlone(t *testing.T) {
	linked, other := linkEntity("replies", "post_id", true), entity.Define("tags", keyedOn("tags", "id"))
	posts, coded := codeEntity("posts", "id"), codeEntity("posts", "code")
	for _, d := range bothDialects {
		prev := migrate.SnapshotFromRegistry(fkReg{posts, other, linked}, d)
		prev.PrimaryKeys = nil
		for _, same := range []*entity.Entity{posts, coded} {
			if up, _, _ := mustGenMig(t, fkReg{same, other, linked}, prev, d); up != "" {
				t.Errorf("%s %v: %q", d, same.KeyColumns(), up)
			}
		}
		if up, _, _ := mustGenMig(t, fkReg{coded, other, relatedTo(linked, entity.BelongsTo("post", "tags", "post_id"))}, prev, d); !strings.Contains(up, "REFERENCES tags(id)") {
			t.Errorf("%s another parent: %q", d, up)
		}
	}
}

func TestRebuildThatLosesNoRowIsGenerated(t *testing.T) {
	const d = migrate.DialectSQLite
	tags := entity.Define("tags", keyedOn("tags", "id"))
	up := linkEntity("posts", "post_id", true)
	tagged := func(rels ...entity.Relation) *entity.Entity {
		return relatedTo(linkEntity("posts", "tag_id", false), rels...)
	}
	kids := relatedTo(linkEntity("kids", "post_id", false), onDelete(up.Config.Relations[0], entity.OnDeleteCascade))
	for name, c := range map[string]struct {
		seed          string
		before, after fkReg
	}{
		"its own cascade":    {"INSERT INTO posts (id, post_id) VALUES ('a', 'a'), ('b', 'a')", fkReg{relatedTo(up, onDelete(up.Config.Relations[0], entity.OnDeleteCascade))}, fkReg{relatedTo(up)}},
		"its own set null":   {"INSERT INTO posts (id, post_id) VALUES ('a', 'a'), ('b', 'a')", fkReg{relatedTo(up, onDelete(up.Config.Relations[0], entity.OnDeleteSetNull))}, fkReg{relatedTo(up)}},
		"a new table's":      {"INSERT INTO posts (id) VALUES ('a'), ('b')", fkReg{tags, tagged()}, fkReg{tags, tagged(entity.BelongsTo("tag", "tags", "tag_id")), kids}},
		"a new join table's": {"INSERT INTO posts (id) VALUES ('a'), ('b')", fkReg{tags, tagged()}, fkReg{tags, tagged(entity.BelongsTo("tag", "tags", "tag_id"), entity.ManyToMany("tags", "tags", "post_tags", "post_id", "other_tag_id"))}},
	} {
		t.Run(name, func(t *testing.T) {
			db := testdb.Open(t, d)
			genChain(t, db, d, migrate.Plan{Registry: c.before})
			fkExec(t, db, c.seed)
			genChain(t, db, d, migrate.Plan{Registry: c.before}, migrate.Plan{Registry: c.after})
			var rows string
			if err := db.QueryRow("SELECT group_concat(id) FROM (SELECT id FROM posts ORDER BY id)").Scan(&rows); err != nil || rows != "a,b" {
				t.Errorf("rows = %q, %v", rows, err)
			}
			if (name == "its own cascade" || name == "its own set null") && countRows(t, db, "SELECT count(*) FROM posts WHERE post_id = 'a'") != 2 {
				t.Error("post_id lost")
			}
		})
	}
}

func TestRebuildUnderItsOwnRestrictIsRefused(t *testing.T) {
	ent := linkEntity("posts", "post_id", true)
	before := fkReg{relatedTo(ent, onDelete(ent.Config.Relations[0], entity.OnDeleteRestrict))}
	if up, _, _, err := migrate.GenerateMigration(fkReg{relatedTo(ent)}, migrate.SnapshotFromRegistry(before, migrate.DialectSQLite), migrate.DialectSQLite); err == nil || !strings.Contains(err.Error(), "foreign keys in posts") {
		t.Errorf("up=%q err=%v", up, err)
	}
}

func TestPivotOverATableWithoutKeysRefused(t *testing.T) {
	tags, posts := entity.Define("tags", keyedOn("tags", "id")), codeEntity("posts", "id")
	join := entity.Define("post_tags", entity.EntityConfig{
		Table: "post_tags", PrimaryKey: []string{"post_id", "tag_id"},
		Fields: []schema.Field{{Name: "post_id", Type: schema.String, Required: true}, {Name: "tag_id", Type: schema.String, Required: true}},
	}.WithTimestamps(false))
	tagged := relatedTo(posts, entity.ManyToMany("tags", "tags", "post_tags", "post_id", "tag_id"))
	for _, d := range bothDialects {
		if up, _, _, err := migrate.GenerateMigration(fkReg{tags, tagged}, migrate.SnapshotFromRegistry(fkReg{tags, posts, join}, d), d); err == nil || !strings.Contains(err.Error(), `pivot table "post_tags"`) {
			t.Errorf("%s: up=%q err=%v", d, up, err)
		}
	}
}

func TestFileLeavesAQuotedColumnItsKey(t *testing.T) {
	const d = migrate.DialectPostgres
	db, posts := testdb.Open(t, d), codeEntity("posts", "id")
	from, to := migrate.Plan{Registry: fkReg{posts, linkEntity("replies", "post_id", false)}}, migrate.Plan{Registry: fkReg{posts, linkEntity("replies", "post_id", true)}}
	genChain(t, db, d, from)
	fkExec(t, db, `ALTER TABLE replies ADD COLUMN "Post_ID" TEXT REFERENCES posts (id)`)
	genChain(t, db, d, from, to)
	if got, want := keyDefs(t, db, d), `replies FOREIGN KEY ("Post_ID") REFERENCES posts(id)`+"\nreplies FOREIGN KEY (post_id) REFERENCES posts(id)"; got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestGeneratedKeyChangeMeetsOtherChanges(t *testing.T) {
	self := func(key, col string) *entity.Entity {
		ent := withFields(codeEntity("posts", key), schema.Field{Name: col, Type: schema.String})
		ent.Config.Relations = []entity.Relation{entity.BelongsTo("up", "posts", col)}
		if col != "up_id" {
			ent.Config.Renames = map[string]string{"up_id": col}
		}
		return ent
	}
	posts, coded, linked := codeEntity("posts", "id"), codeEntity("posts", "code"), linkEntity("replies", "post_id", true)
	slugged := entity.Define("posts", keyedOn("posts", "slug", schema.Field{Name: "id", Type: schema.String}))
	slugged.Config.Renames = map[string]string{"code": "slug"}
	likes := relatedTo(linkEntity("likes", "reply_id", false), entity.BelongsTo("reply", "replies", "reply_id"))
	checkRelations(t, migrate.DialectPostgres, map[string]relationCase{
		"its own key under a new name": {"posts FOREIGN KEY (parent_id) REFERENCES posts(code)", []fkReg{{self("id", "up_id")}, {self("code", "parent_id")}}},
		"a table that goes":            {"", []fkReg{{posts, linked}, {coded}}},
		"a table that goes, renamed":   {"", []fkReg{{coded, linked}, {slugged}}},
		"two tables that go":           {"", []fkReg{{posts, linked, likes}, {coded}}},
	})
}

func TestGeneratedRelationSkipsWhatStays(t *testing.T) {
	posts, linked := codeEntity("posts", "id"), linkEntity("replies", "post_id", true)
	external := relatedTo(linked, linked.Config.Relations...)
	external.Config.Unmanaged = true
	renamed := ownedBy(linkEntity("replies", "owner_id", false), "owner_id")
	renamed.Config.Renames = map[string]string{"post_id": "owner_id"}
	retyped := func(ft schema.FieldType) *entity.Entity {
		return entity.Define("first", keyedOn("first", "id", schema.Field{Name: "n", Type: ft}))
	}
	last := func(l bool) *entity.Entity {
		ent := linkEntity("last", "first_id", false)
		if l {
			ent = relatedTo(ent, entity.BelongsTo("first", "first", "first_id"))
		}
		return ent
	}
	for name, c := range map[string]struct {
		d           migrate.Dialect
		from, to    fkReg
		want, avoid string
	}{
		"a table that turns unmanaged":    {migrate.DialectPostgres, fkReg{posts, linked}, fkReg{posts, external}, "", "replies"},
		"a column renamed to the owner's": {migrate.DialectSQLite, fkReg{posts, linked}, fkReg{posts, renamed}, "RENAME COLUMN", "CREATE TABLE"},
		"rebuilt before what names it":    {migrate.DialectSQLite, fkReg{retyped(schema.String), last(false)}, fkReg{retyped(schema.Int), last(true)}, "last__rebuild", "PRAGMA foreign_keys"},
	} {
		if up := generated(t, c.d, c.from, c.to); !strings.Contains(up, c.want) || strings.Contains(up, c.avoid) {
			t.Errorf("%s:\n%s", name, up)
		}
	}
}

// ---- Random relations & by-hand tests ----

type randomTable struct {
	name                 string
	exists, retyped      bool
	key                  string
	columns, from, links map[string]bool
	actions              map[string]entity.OnDeleteAction
}

func randomTables(rng *rand.Rand) []randomTable {
	out := make([]randomTable, 3+rng.Intn(3))
	names := []string{"a", "b", "c", "d", "e"}[:len(out)]
	for i := range out {
		out[i] = randomTable{name: names[i], exists: rng.Intn(5) < 2, retyped: rng.Intn(4) == 0, key: []string{"id", "id", "id", "code"}[rng.Intn(4)],
			columns: map[string]bool{}, from: map[string]bool{}, links: map[string]bool{}, actions: map[string]entity.OnDeleteAction{}}
	}
	actions := []entity.OnDeleteAction{"", entity.OnDeleteCascade, entity.OnDeleteSetNull, entity.OnDeleteRestrict}
	for _, tab := range out {
		for _, to := range out {
			if rng.Intn(5) < 2 {
				tab.links[to.name], tab.actions[to.name] = true, actions[rng.Intn(len(actions))]
				tab.columns[to.name] = rng.Intn(3) > 0
				tab.from[to.name] = tab.columns[to.name] && to.exists && rng.Intn(3) == 0
			}
		}
	}
	return out
}

func (r randomTable) entity(key string, columns, links map[string]bool, n schema.FieldType) *entity.Entity {
	cfg := keyedOn(r.name, key, schema.Field{Name: "n", Type: n})
	if key != "id" && r.exists {
		cfg.Renames = map[string]string{"id": key}
	}
	for _, to := range []string{"a", "b", "c", "d", "e"} {
		if columns[to] {
			cfg.Fields = append(cfg.Fields, schema.Field{Name: to + "_id", Type: schema.String})
		}
		if links[to] {
			cfg.Relations = append(cfg.Relations, onDelete(entity.BelongsTo("to_"+to, to, to+"_id"), r.actions[to]))
		}
	}
	return entity.Define(r.name, cfg)
}

func randomChange(rng *rand.Rand) (before, after fkReg) {
	for _, r := range randomTables(rng) {
		n := schema.String
		if r.exists {
			before = append(before, r.entity("id", r.columns, r.from, n))
			if r.retyped {
				n = schema.Int
			}
		}
		after = append(after, r.entity(r.key, r.links, r.links, n))
	}
	return before, after
}

func TestGeneratedFileOfRandomRelationsRuns(t *testing.T) {
	for d, runs := range map[migrate.Dialect]int64{migrate.DialectSQLite: 200, migrate.DialectPostgres: 20} {
		byHand := 0
		for seed := range runs {
			before, after := randomChange(rand.New(rand.NewSource(seed)))
			t.Run(fmt.Sprint(d, " ", seed), func(t *testing.T) {
				if runRandomChange(t, d, before, after) {
					byHand++
				}
			})
		}
		if d == migrate.DialectSQLite && byHand < 20 {
			t.Errorf("%d/%d needed by-hand", byHand, runs)
		}
	}
}

func runRandomChange(t *testing.T, d migrate.Dialect, before, after fkReg) bool {
	db, g := testdb.Open(t, d), newByHandRuns(t, d)
	g.up(db, before)
	for _, ent := range before {
		fkExec(t, db, "INSERT INTO "+ent.GetTable()+" (id) VALUES ('1')")
	}
	for _, ent := range before {
		for _, f := range ent.GetFields()[2:] {
			if before.All()[strings.TrimSuffix(f.Name, "_id")] != nil {
				fkExec(t, db, "UPDATE "+ent.GetTable()+" SET "+f.Name+" = '1'")
			}
		}
	}
	byHand := g.up(db, after)
	for _, ent := range before {
		if countRows(t, db, "SELECT count(*) FROM "+ent.GetTable()) != 1 {
			t.Errorf("%s lost its row", ent.GetTable())
		}
	}
	if file, err := g.next(after); err != nil || file != "" {
		t.Errorf("repeat = %q, %v", file, err)
	}
	noDifference(t, db, after)
	return len(byHand) > 0
}

type madeByHand struct {
	from, to     fkReg
	byHand, also []string
}

func changesMadeByHand(d migrate.Dialect) map[string]madeByHand {
	tags, labels := entity.Define("tags", keyedOn("tags", "id")), entity.Define("labels", keyedOn("labels", "id"))
	tagged := func(target, col string) *entity.Entity {
		return relatedTo(codeEntity("posts", "id"), entity.ManyToMany("tags", target, "post_tags", "post_id", col))
	}
	counted := entity.Define("tags", keyedOn("tags", "id"))
	counted.Config.Fields[0].Type = schema.Int
	out := map[string]madeByHand{
		"a join table of another entity": {fkReg{tags, labels, tagged("tags", "tag_id")}, fkReg{tags, labels, tagged("labels", "tag_id")}, []string{"post_tags"}, nil},
		"a join table's column":          {fkReg{tags, labels, tagged("tags", "tag_id")}, fkReg{tags, labels, tagged("tags", "label_id")}, []string{"post_tags"}, nil},
		"the type of a join table's key": {fkReg{tags, labels, tagged("tags", "tag_id")}, fkReg{counted, labels, tagged("tags", "tag_id")}, []string{"post_tags", "tags"}, nil},
	}
	if d == migrate.DialectSQLite {
		linked := linkEntity("replies", "post_id", true)
		self := func(n schema.FieldType) *entity.Entity {
			return withFields(linkEntity("posts", "up_id", true), schema.Field{Name: "n", Type: n})
		}
		out["a table others reference"] = madeByHand{fkReg{linkEntity("posts", "code", false), linked}, fkReg{relatedTo(linkEntity("posts", "code", false), entity.BelongsTo("best", "replies", "code")), linked}, []string{"posts"}, nil}
		out["a table with rows of its own"] = madeByHand{fkReg{self(schema.String)}, fkReg{self(schema.Int)}, []string{"posts"}, nil}
		out["the key others reference"] = madeByHand{fkReg{codeEntity("posts", "id", uxCode), linked}, fkReg{codeEntity("posts", "code"), linked}, []string{"posts"}, []string{"replies__rebuild"}}
	}
	return out
}

type byHandRuns struct {
	*testing.T
	migrate.MigrationFileOptions
}

func newByHandRuns(t *testing.T, d migrate.Dialect) byHandRuns {
	return byHandRuns{t, migrate.MigrationFileOptions{MigrationsDir: filepath.Join(t.TempDir(), "migrations"), Dialect: d}}
}

func (g byHandRuns) next(reg fkReg, byHand ...string) (string, error) {
	g.ByHand = byHand
	path, err := migrate.GenerateMigrationFile(migrate.Plan{Registry: reg}, "next", g.MigrationFileOptions)
	if path == "" || err != nil {
		return "", err
	}
	raw, err := os.ReadFile(path)
	return string(raw), err
}

func (g byHandRuns) names(db *sql.DB, q, table string) []string {
	g.Helper()
	var names string
	mustOK(g.T, db.QueryRow(q, table).Scan(&names))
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

func (g byHandRuns) up(db *sql.DB, reg fkReg, byHand ...string) []string {
	g.Helper()
	file, err := g.next(reg, byHand...)
	for err != nil {
		_, refused, found := strings.Cut(err.Error(), "--by-hand=")
		if !found {
			g.Fatal(err)
		}
		byHand = g.expandByHand(db, reg, strings.Split(refused, ","))
		file, err = g.next(reg, byHand...)
	}
	for _, table := range byHand {
		g.rebuild(db, reg, table)
	}
	if file == "" {
		return byHand
	}
	m := coremig.New(db, coremig.WithDialect(g.Dialect))
	mustOK(g.T, m.RegisterFromReader(strings.NewReader(file)))
	if err := m.Up(g.Context()); err != nil {
		g.Fatalf("after %v:\n%s\n%v", byHand, file, err)
	}
	return byHand
}

func (g byHandRuns) expandByHand(db *sql.DB, reg fkReg, tables []string) []string {
	for _, table := range tables {
		if len(reg.All()[table].Config.Renames) > 0 {
			tables = append(tables, g.names(db, `SELECT coalesce(group_concat(m.name), '') FROM sqlite_schema m JOIN pragma_foreign_key_list(m.name) f WHERE f."table" = $1`, table)...)
		}
	}
	slices.Sort(tables)
	return slices.Compact(tables)
}

func (g byHandRuns) snapshot() string {
	g.Helper()
	raw, err := os.ReadFile(filepath.Join(g.MigrationsDir, "schema.snapshot.json"))
	mustOK(g.T, err)
	return string(raw)
}

var createdTable = regexp.MustCompile(`CREATE TABLE (?:IF NOT EXISTS )?(\w+)`)

func (c madeByHand) check(g byHandRuns) {
	_, err := g.next(c.from)
	mustOK(g.T, err)
	before, to := g.snapshot(), append(slices.Clone(c.to), entity.Define("notes", keyedOn("notes", "id")))
	for i := range c.byHand {
		if i > 0 && g.Dialect == migrate.DialectPostgres {
			break
		}
		_, err := g.next(to, c.byHand[:i]...)
		if want := strings.Join(c.byHand[:i+1], ","); err == nil || !strings.HasSuffix(err.Error(), "run migrate generate with --by-hand="+want) || g.snapshot() != before {
			g.Fatalf("refusal = %v, want %s", err, want)
		}
	}
	file, err := g.next(to, c.byHand...)
	mustOK(g.T, err)
	var made []string
	for _, m := range createdTable.FindAllStringSubmatch(file, -1) {
		made = append(made, m[1])
	}
	if want := append([]string{"notes"}, c.also...); !slices.Equal(made, want) || strings.Contains(file, "ALTER TABLE tags") || strings.Contains(file, "DROP INDEX") {
		g.Errorf("made %v, want %v:\n%s", made, want, file)
	}
	if file, err := g.next(to); err != nil || file != "" {
		g.Errorf("next = %q, %v", file, err)
	}
}

func TestChangeMadeByHandIsTakenAsMade(t *testing.T) {
	for _, d := range bothDialects {
		for name, c := range changesMadeByHand(d) {
			t.Run(string(d)+" "+name, func(t *testing.T) { c.check(newByHandRuns(t, d)) })
		}
	}
}

func TestByHandNamesATable(t *testing.T) {
	posts, linked := codeEntity("posts", "id"), linkEntity("replies", "post_id", true)
	for d, home := range map[migrate.Dialect]string{migrate.DialectSQLite: "main.", migrate.DialectPostgres: "public."} {
		g := newByHandRuns(t, d)
		if file, err := g.next(fkReg{posts, linked}, "posts", "replies"); err != nil || file != "" {
			t.Fatalf("%s: %q, %v", d, file, err)
		}
		before := g.snapshot()
		for _, wrong := range []string{"post", ""} {
			if _, err := g.next(fkReg{posts}, wrong); err == nil || !strings.Contains(err.Error(), "--by-hand") || g.snapshot() != before {
				t.Errorf("%s wrong %q: %v", d, wrong, err)
			}
		}
		if file, err := g.next(fkReg{posts}, home+"Replies"); err != nil || file != "" || strings.Contains(g.snapshot(), "replies") {
			t.Errorf("%s drop: %q, %v", d, file, err)
		}
	}
}

func TestNewTablesOfATableMadeByHandComeFirst(t *testing.T) {
	text := func(name string) schema.Field { return schema.Field{Name: name, Type: schema.String} }
	boards, cards := entity.Define("boards", keyedOn("boards", "id", text("top_id"))), entity.Define("cards", keyedOn("cards", "id", text("area_id"), text("desk_id")))
	after := fkReg{
		relatedTo(boards, entity.BelongsTo("top", "areas", "top_id")),
		entity.Define("desks", keyedOn("desks", "id")),
		relatedTo(entity.Define("areas", keyedOn("areas", "id", text("board_id"))), onDelete(entity.BelongsTo("board", "boards", "board_id"), entity.OnDeleteCascade)),
		relatedTo(cards, onDelete(entity.BelongsTo("area", "areas", "area_id"), entity.OnDeleteCascade), entity.BelongsTo("desk", "desks", "desk_id")),
	}
	db, g := testdb.Open(t, migrate.DialectSQLite), newByHandRuns(t, migrate.DialectSQLite)
	g.up(db, fkReg{boards, cards})
	fkExec(t, db, "INSERT INTO boards (id) VALUES ('b')")
	g.up(db, after, "cards")
	fkExec(t, db, "INSERT INTO areas (id, board_id) VALUES ('a', 'b')", "UPDATE boards SET top_id = 'a'", "INSERT INTO cards (id, area_id) VALUES ('c', 'a')")
}

// ---- Relation index dedup & keyword identifier tests ----

func bothWays(table, parent, link string) *entity.Entity {
	cfg := keyedOn(table, "id", schema.Field{Name: link, Type: schema.Relation, To: parent})
	cfg.Relations = []entity.Relation{entity.BelongsTo("parent", parent, link)}
	return entity.Define(table, cfg)
}

func TestRelationDeclaredBothWaysHasOneIndex(t *testing.T) {
	posts, before, after := codeEntity("posts", "id"), bothWays("replies", "posts", "post_id"), bothWays("replies", "posts", "link")
	after.Config.Renames = map[string]string{"post_id": "link"}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		if up, _, _ := mustGenMig(t, fkReg{posts, before}, migrate.SchemaSnapshot{}, d); strings.Count(up, "CREATE INDEX") != 1 {
			t.Errorf("indexes != 1:\n%s", up)
		}
		applyDiff(t, db, fkReg{posts, before})
		changes := applyDiff(t, db, fkReg{posts, after})
		if len(changes) != 2 {
			t.Errorf("changes = %+v", changes)
		}
		wantConverged(t, db, posts, after)
		revert(t, db, changes)
		if got := indexNames(t, db, d, "replies"); !slices.Equal(got, []string{"idx_replies_post_id"}) {
			t.Errorf("down indexes = %v", got)
		}
	})
}

func TestSnapshotWithARepeatedIndexGeneratesNothing(t *testing.T) {
	reg := fkReg{codeEntity("posts", "id"), bothWays("replies", "posts", "post_id"), bothWays("likes", "replies", "reply_id")}
	for _, d := range bothDialects {
		fresh, old := migrate.SnapshotFromRegistry(reg, d), migrate.SnapshotFromRegistry(reg, d)
		for table, ddls := range old.Indices {
			old.Indices[table] = append(ddls, ddls...)
		}
		if up, _, _ := mustGenMig(t, reg, old, d); up != "" {
			t.Errorf("%s: %q", d, up)
		}
		want, _, _ := mustGenMig(t, reg[:2], fresh, d)
		if up, _, _ := mustGenMig(t, reg[:2], old, d); up != want {
			t.Errorf("%s: got %q want %q", d, up, want)
		}
	}
}

var kwFields = []string{"order", "group", "limit", "user", "end", "desc", "to", "offset", "do"}

func kwTable(name, table string, key []string, fields ...schema.Field) *entity.Entity {
	return entity.Define(name, entity.EntityConfig{Table: table, Fields: fields, PrimaryKey: key}.WithTimestamps(false))
}

func kwReg(stage int) fkReg {
	parent := kwTable("kwuser", "user", []string{"group"}, schema.Field{Name: "group", Type: schema.String, Required: true}, schema.Field{Name: "end", Type: schema.String})
	fields := []schema.Field{{Name: "id", Type: schema.String, Required: true}}
	for _, n := range kwFields {
		f := schema.Field{Name: n, Type: schema.String, Unique: n == "limit" || (n == "do" && stage >= 2)}
		if n == "offset" && stage >= 3 {
			f.Type = schema.Int
		}
		fields = append(fields, f)
	}
	idx := []entity.Index{{Columns: []string{"order"}}, {Columns: []string{"group", "user"}, Unique: true}}
	if stage >= 2 {
		fields = append(fields, schema.Field{Name: "extra", Type: schema.String}, schema.Field{Name: "fetch", Type: schema.String, Unique: true})
		idx = append(idx, entity.Index{Columns: []string{"end"}}, entity.Index{Columns: []string{"desc"}, Unique: true})
	}
	ent := entity.Define("kw", entity.EntityConfig{
		Table: "kw", Fields: fields, PrimaryKey: []string{"id"}, Indices: idx,
		Relations: []entity.Relation{entity.BelongsTo("owner", "kwuser", "to")},
	}.WithTimestamps(false))
	return fkReg{parent, ent}
}

func kwInsert(t *testing.T, db *sql.DB, id, desc string) {
	t.Helper()
	cols, vals := []string{`"id"`}, []string{"'" + id + "'"}
	for _, n := range kwFields {
		cols = append(cols, `"`+n+`"`)
		v := "'" + id + "_" + n + "'"
		switch n {
		case "to":
			v = "'g1'"
		case "offset":
			v = "'7'"
		case "desc":
			v = "'" + desc + "'"
		}
		vals = append(vals, v)
	}
	fkExec(t, db, "INSERT INTO kw ("+strings.Join(cols, ", ")+") VALUES ("+strings.Join(vals, ", ")+")")
}

func kwDiffEmpty(t *testing.T, db *sql.DB, reg fkReg) { t.Helper(); noDifference(t, db, reg) }

func TestKeywordNamesBootAndConverge(t *testing.T) {
	testdb.ForEachDialect(t, checkKeywordNamesBoot)
}

func checkKeywordNamesBoot(t *testing.T, db *sql.DB, _ migrate.Dialect) {
	mustAuto(t, db, kwReg(1))
	fkExec(t, db, `INSERT INTO "user" ("group", "end") VALUES ('g1', 'e')`)
	kwInsert(t, db, "r1", "same")
	kwDiffEmpty(t, db, kwReg(1))
	mustAuto(t, db, kwReg(2))
	mustAuto(t, db, kwReg(2))
	kwDiffEmpty(t, db, kwReg(2))
	for _, bad := range []string{
		`INSERT INTO kw ("id", "desc", "to") VALUES ('r2', 'same', 'g1')`,
		`INSERT INTO kw ("id", "limit") VALUES ('r3', 'r1_limit')`,
		`INSERT INTO kw ("id", "do") VALUES ('r3', 'r1_do')`,
		`INSERT INTO kw ("id", "to") VALUES ('r4', 'nope')`,
	} {
		if _, err := db.Exec(bad); err == nil {
			t.Fatalf("accepted invalid: %s", bad)
		}
	}
	fkExec(t, db, `INSERT INTO kw ("id", "fetch") VALUES ('f1', 'f')`)
	if _, err := db.Exec(`INSERT INTO kw ("id", "fetch") VALUES ('f2', 'f')`); err == nil {
		t.Fatal("fetch accepted dup")
	}
	fkExec(t, db, `DELETE FROM kw WHERE "id" = 'f1'`)
	applyDiff(t, db, kwReg(3))
	var off int
	var order string
	if err := db.QueryRow(`SELECT "offset", "order" FROM kw WHERE "id" = 'r1'`).Scan(&off, &order); err != nil || off != 7 || order != "r1_order" {
		t.Fatalf("got (%d, %q, %v)", off, order, err)
	}
	kwDiffEmpty(t, db, kwReg(3))
	mustAuto(t, db, kwReg(3))
	if _, err := db.Exec(`INSERT INTO kw ("id", "desc", "to") VALUES ('r5', 'same', 'g1')`); err == nil {
		t.Fatal("desc unique lost after retype")
	}
}

func registerSQLDir(t *testing.T, m *coremig.Migrator, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	mustOK(t, err)
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		f, err := os.Open(filepath.Join(dir, e.Name()))
		mustOK(t, err)
		err = m.RegisterFromReader(f)
		_ = f.Close()
		mustOK(t, err)
	}
}

func TestKeywordNamesGenerate(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		dir := t.TempDir()
		opts := migrate.MigrationFileOptions{MigrationsDir: dir, Dialect: d}
		for i, stage := range []int{1, 2, 3} {
			path, err := migrate.GenerateMigrationFile(migrate.Plan{Registry: kwReg(stage)}, "step", opts)
			if err != nil || path == "" {
				t.Fatalf("stage %d: %q %v", stage, path, err)
			}
			m := coremig.New(db, coremig.WithDialect(d))
			registerSQLDir(t, m, dir)
			mustOK(t, m.Up(context.Background()))
			if i == 0 {
				fkExec(t, db, `INSERT INTO "user" ("group") VALUES ('g1')`)
				kwInsert(t, db, "r1", "same")
			}
		}
		if off := countRows(t, db, `SELECT "offset" FROM kw WHERE "id" = 'r1'`); off != 7 {
			t.Fatalf("offset = %d", off)
		}
		kwDiffEmpty(t, db, kwReg(3))
		if again, err := migrate.GenerateMigrationFile(migrate.Plan{Registry: kwReg(3)}, "again", opts); err != nil || again != "" {
			t.Fatalf("repeat = %q, %v", again, err)
		}
	})
}

func kwAlterPlan(stage int) migrate.Plan {
	fields := []schema.Field{{Name: "id", Type: schema.String, Required: true}}
	switch stage {
	case 1:
		fields = append(fields, schema.Field{Name: "from", Type: schema.String}, schema.Field{Name: "end", Type: schema.String, Default: "x"}, schema.Field{Name: "desc", Type: schema.String}, schema.Field{Name: "all", Type: schema.String})
	case 2:
		fields = append(fields, schema.Field{Name: "to", Type: schema.String}, schema.Field{Name: "end", Type: schema.String, Required: true, Default: "y"}, schema.Field{Name: "desc", Type: schema.String, Unique: true})
	case 3:
		fields = append(fields, schema.Field{Name: "to", Type: schema.String}, schema.Field{Name: "end", Type: schema.String, Default: "y"}, schema.Field{Name: "desc", Type: schema.String})
	}
	e := kwTable("kwa", "select", []string{"id"}, fields...)
	e.Config.Indices = []entity.Index{{Columns: []string{"end"}}, {Name: "where", Columns: []string{"id", "end"}}}
	if stage >= 2 {
		e.Config.Renames = map[string]string{"from": "to"}
	}
	return migrate.Plan{Registry: fkReg{e}}
}

func unquoteSnap(snap migrate.SchemaSnapshot) migrate.SchemaSnapshot {
	old := snap
	old.Indices, old.TableDDL, old.UniqueColumns = map[string][]string{}, map[string]string{}, nil
	for table, ddls := range snap.Indices {
		for _, ddl := range ddls {
			old.Indices[table] = append(old.Indices[table], strings.ReplaceAll(ddl, `"`, ""))
		}
	}
	for table, ddl := range snap.TableDDL {
		old.TableDDL[table] = strings.ReplaceAll(ddl, `"`, "")
	}
	return old
}

func TestKeywordColumnsAlterThroughGenerate(t *testing.T) {
	testdb.ForEachDialect(t, checkKeywordColumnsAlter)
}

func checkKeywordColumnsAlter(t *testing.T, db *sql.DB, d migrate.Dialect) {
	genChain(t, db, d, kwAlterPlan(1))
	fkExec(t, db, `INSERT INTO "select" ("id", "from", "end", "desc") VALUES ('r1', 'f', 'e', 'd')`)
	_, _, snap1 := mustGenPlan(t, kwAlterPlan(1), migrate.SchemaSnapshot{}, d)
	up2, _, snap2 := mustGenPlan(t, kwAlterPlan(2), snap1, d)
	fkRunStep(t, db, d, 2, up2)
	noUniques := snap2
	noUniques.UniqueColumns = nil
	if up, _, _ := mustGenPlan(t, kwAlterPlan(2), noUniques, d); up != "" {
		t.Fatalf("noUniques diffed: %q", up)
	}
	var to, end string
	if err := db.QueryRow(`SELECT "to", "end" FROM "select" WHERE "id" = 'r1'`).Scan(&to, &end); err != nil || to != "f" || end != "e" {
		t.Fatalf("got (%q, %q, %v)", to, end, err)
	}
	if _, err := db.Exec(`INSERT INTO "select" ("id", "desc") VALUES ('r2', 'd')`); err == nil {
		t.Fatal("desc took dup")
	}
	if _, err := db.Exec(`INSERT INTO "select" ("id", "end") VALUES ('r3', NULL)`); err == nil {
		t.Fatal("end took NULL")
	}
	fkExec(t, db, `INSERT INTO "select" ("id") VALUES ('r4')`)
	if err := db.QueryRow(`SELECT "end" FROM "select" WHERE "id" = 'r4'`).Scan(&end); err != nil || end != "y" {
		t.Fatalf("end default = %q (%v)", end, err)
	}
	up3, _, snap3 := mustGenPlan(t, kwAlterPlan(3), snap2, d)
	fkRunStep(t, db, d, 3, up3)
	fkExec(t, db, `INSERT INTO "select" ("id", "desc", "end") VALUES ('r5', 'd', NULL)`)
	if up, _, _ := mustGenPlan(t, kwAlterPlan(3), snap3, d); up != "" {
		t.Fatalf("repeat diffed: %q", up)
	}
	if up, _, _ := mustGenPlan(t, kwAlterPlan(3), unquoteSnap(snap3), d); up != "" {
		t.Fatalf("bare snapshot diffed: %q", up)
	}
}

func TestKeywordPivotAndKeyChange(t *testing.T) {
	reg := func(key string) fkReg {
		parent := kwTable("kwp", "user", []string{key}, schema.Field{Name: "group", Type: schema.String, Required: true}, schema.Field{Name: "only", Type: schema.String, Required: true})
		other := entity.Define("kwo", entity.EntityConfig{
			Table: "table", PrimaryKey: []string{"id"}, Fields: []schema.Field{{Name: "id", Type: schema.String, Required: true}},
			Relations: []entity.Relation{entity.ManyToMany("users", "kwp", "order", "do", "to")},
		}.WithTimestamps(false))
		return fkReg{parent, other}
	}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		mustAuto(t, db, reg("group"))
		mustAuto(t, db, reg("group"))
		kwDiffEmpty(t, db, reg("group"))
		fkExec(t, db, `INSERT INTO "user" ("group", "only") VALUES ('g', 'o')`, `INSERT INTO "table" ("id") VALUES ('t')`, `INSERT INTO "order" ("do", "to") VALUES ('t', 'g')`)
		if _, err := db.Exec(`INSERT INTO "order" ("do", "to") VALUES ('t', 'nope')`); err == nil {
			t.Fatal("pivot fk broken")
		}
		fkExec(t, db, `DELETE FROM "order"`)
		if d == migrate.DialectSQLite {
			_, _ = migrate.DiffSchema(context.Background(), db, reg("only"))
			return
		}
		applyDiff(t, db, reg("only"))
		if _, err := db.Exec(`INSERT INTO "user" ("group", "only") VALUES ('g2', 'o')`); err == nil {
			t.Fatal("only not PK")
		}
	})
}

func TestKeywordParentRebuildRefused(t *testing.T) {
	parent := func(tp schema.FieldType) *entity.Entity {
		return kwTable("kwp", "user", []string{"id"}, schema.Field{Name: "id", Type: schema.String, Required: true}, schema.Field{Name: "n", Type: tp})
	}
	for _, action := range []entity.OnDeleteAction{"", entity.OnDeleteCascade} {
		child := entity.Define("kwc", entity.EntityConfig{
			Table: "kwc", PrimaryKey: []string{"id"},
			Fields:    []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "to", Type: schema.String}},
			Relations: []entity.Relation{onDelete(entity.BelongsTo("owner", "kwp", "to"), action)},
		}.WithTimestamps(false))
		_, _, snap := mustGenPlan(t, migrate.Plan{Registry: fkReg{parent(schema.Int), child}}, migrate.SchemaSnapshot{}, migrate.DialectSQLite)
		snap.UniqueColumns = nil
		if _, _, _, err := migrate.GeneratePlan(migrate.Plan{Registry: fkReg{parent(schema.String), child}}, snap, migrate.DialectSQLite); err == nil || !strings.Contains(err.Error(), "kwc") {
			t.Fatalf("action=%q err=%v", action, err)
		}
	}
}

func TestKeywordParentRebuildRefusedAfterRelationRemoved(t *testing.T) {
	parent := func(tp schema.FieldType) *entity.Entity {
		return kwTable("kwp", "user", []string{"id"}, schema.Field{Name: "id", Type: schema.String, Required: true}, schema.Field{Name: "n", Type: tp})
	}
	child := func(rels ...entity.Relation) *entity.Entity {
		return entity.Define("kwc", entity.EntityConfig{
			Table: "kwc", PrimaryKey: []string{"id"}, Relations: rels,
			Fields: []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "to", Type: schema.String}},
		}.WithTimestamps(false))
	}
	rel := onDelete(entity.BelongsTo("owner", "kwp", "to"), entity.OnDeleteCascade)
	_, _, snap := mustGenPlan(t, migrate.Plan{Registry: fkReg{parent(schema.Int), child(rel)}}, migrate.SchemaSnapshot{}, migrate.DialectSQLite)
	if _, _, _, err := migrate.GeneratePlan(migrate.Plan{Registry: fkReg{parent(schema.String), child()}}, snap, migrate.DialectSQLite); err == nil || !strings.Contains(err.Error(), "CASCADE") || !strings.Contains(err.Error(), "kwc") {
		t.Fatalf("err=%v", err)
	}
}

func TestKeywordDroppedTablesOrdered(t *testing.T) {
	parent := kwTable("kwp", "user", []string{"id"}, schema.Field{Name: "id", Type: schema.String, Required: true})
	child := entity.Define("kwc", entity.EntityConfig{
		Table: "zz_child", PrimaryKey: []string{"id"},
		Fields:    []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "to", Type: schema.String}},
		Relations: []entity.Relation{entity.BelongsTo("owner", "kwp", "to")},
	}.WithTimestamps(false))
	keep := kwTable("keep", "keep", []string{"id"}, schema.Field{Name: "id", Type: schema.String, Required: true})
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		genChain(t, db, d, migrate.Plan{Registry: fkReg{parent, child, keep}}, migrate.Plan{Registry: fkReg{keep}})
		q := `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?`
		if d == migrate.DialectPostgres {
			q = `SELECT count(*) FROM pg_tables WHERE schemaname = current_schema() AND tablename = $1`
		}
		for _, table := range []string{"user", "zz_child"} {
			var n int
			if err := db.QueryRow(q, table).Scan(&n); err != nil || n != 0 {
				t.Fatalf("%s remained (%d, %v)", table, n, err)
			}
		}
	})
}

func TestKeywordTableKeyChangeAtBoot(t *testing.T) {
	reg := func(key string) fkReg {
		return fkReg{kwTable("kws", "select", []string{key}, schema.Field{Name: "id", Type: schema.String, Required: true}, schema.Field{Name: "group", Type: schema.String, Required: true})}
	}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		mustAuto(t, db, reg("id"))
		mustAuto(t, db, reg("group"))
		fkExec(t, db, `INSERT INTO "select" ("id", "group") VALUES ('a', 'g')`)
		if _, err := db.Exec(`INSERT INTO "select" ("id", "group") VALUES ('b', 'g')`); err == nil {
			t.Fatal("group not PK")
		}
		kwDiffEmpty(t, db, reg("group"))
	})
}

// ---- Non-keyword golden test ----

func goldenPlan() migrate.Plan {
	minLen := 120.0
	author := entity.Define("author", entity.EntityConfig{
		Table: "authors", PrimaryKey: []string{"id"},
		Fields:    []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "email", Type: schema.String, Required: true, Unique: true, Max: &minLen}, {Name: "status", Type: schema.Enum, Default: "active"}, {Name: "score", Type: schema.Int, Default: 0}},
		Indices:   []entity.Index{{Columns: []string{"status", "score"}}, {Name: "ux_authors_lower_email", Expression: "lower(email)", Unique: true}},
		Relations: []entity.Relation{entity.ManyToMany("tags", "tag", "author_tags", "author_id", "tag_id")},
	}.WithTimestamps(true))
	tag := entity.Define("tag", keyedOn("tags", "id", schema.Field{Name: "label", Type: schema.String}))
	post := entity.Define("post", entity.EntityConfig{
		Table: "posts", PrimaryKey: []string{"id"}, Scope: &entity.ScopeConfig{SoftDelete: true},
		Fields:    []schema.Field{{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement}, {Name: "author_id", Type: schema.String, Required: true}, {Name: "title", Type: schema.String, Required: true}, {Name: "body", Type: schema.Text}, {Name: "meta", Type: schema.JSON}},
		Relations: []entity.Relation{onDelete(entity.BelongsTo("author", "author", "author_id"), entity.OnDeleteCascade)},
	}.WithTimestamps(true))
	line := entity.Define("line", entity.EntityConfig{
		Table: "lines", PrimaryKey: []string{"post_id", "seq"},
		Fields: []schema.Field{{Name: "post_id", Type: schema.Int, Required: true}, {Name: "seq", Type: schema.Int, Required: true}, {Name: "text", Type: schema.String}, {Name: "legacy", Type: schema.String}},
	}.WithTimestamps(false))
	return migrate.Plan{Registry: fkReg{author, tag, post, line}}
}

func goldenPlanChanged() migrate.Plan {
	reg := goldenPlan().Registry.(fkReg)
	tag := entity.Define("tag", entity.EntityConfig{
		Table: "tags", PrimaryKey: []string{"id"}, Renames: map[string]string{"label": "caption"},
		Fields:  []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "caption", Type: schema.String, Unique: true}, {Name: "weight", Type: schema.Int}, {Name: "hits", Type: schema.Int, Default: 1}},
		Indices: []entity.Index{{Columns: []string{"weight"}}},
	}.WithTimestamps(false))
	line := entity.Define("line", entity.EntityConfig{
		Table: "lines", PrimaryKey: []string{"post_id", "seq"},
		Fields: []schema.Field{{Name: "post_id", Type: schema.Int, Required: true}, {Name: "seq", Type: schema.Int, Required: true}, {Name: "text", Type: schema.Int}},
	}.WithTimestamps(false))
	out := fkReg{}
	for _, e := range reg {
		switch e.GetName() {
		case "tag":
			e = tag
		case "line":
			e = line
		}
		out = append(out, e)
	}
	return migrate.Plan{Registry: out}
}

func TestNonKeywordSchemaRendersUnchanged(t *testing.T) {
	for _, d := range bothDialects {
		up, _, snap := mustGenPlan(t, goldenPlan(), migrate.SchemaSnapshot{}, d)
		up2, down2, _ := mustGenPlan(t, goldenPlanChanged(), snap, d)
		snapJSON, _ := json.MarshalIndent(snap, "", "  ")
		got := up + "\n---\n" + string(snapJSON) + "\n---\n" + up2 + "\n---\n" + down2 + "\n"
		path := filepath.Join("testdata", "nonkeyword_"+string(d)+".golden")
		if *updateGolden {
			mustOK(t, os.MkdirAll("testdata", 0o755))
			mustOK(t, os.WriteFile(path, []byte(got), 0o644))
			continue
		}
		want, err := os.ReadFile(path)
		mustOK(t, err)
		if got != string(want) {
			t.Errorf("%s differs from %s", d, path)
		}
	}
}

// ---- Hunt r12 regressions, seed lock, snapshot save, directive & dropped down ----

func TestRetypeUnderUnchangedView(t *testing.T) {
	w50, w200 := 50.0, 200.0
	plan := func(max *float64) migrate.Plan {
		return migrate.Plan{
			Registry: fkReg{ixEntity([]schema.Field{{Name: "note", Type: schema.String, Max: max}})},
			Views: []migrate.View{
				{Name: "note_view", Select: "SELECT id, note FROM ixt", DependsOn: []string{"ixt"}},
				{Name: "note_ids", Select: "SELECT id FROM note_view", DependsOn: []string{"note_view"}},
			},
		}
	}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		migs := genChain(t, db, d, plan(&w50), plan(&w200))
		fkExec(t, db, "SELECT id FROM note_ids")
		if d != migrate.DialectPostgres {
			return
		}
		fkExec(t, db, "INSERT INTO ixt (id, note) VALUES ('r1', '"+strings.Repeat("x", 150)+"')", "DELETE FROM ixt")
		genDown(t, db, d, migs)
		fkExec(t, db, "SELECT id FROM note_ids")
		if _, err := db.Exec("INSERT INTO ixt (id, note) VALUES ('r2', '" + strings.Repeat("x", 150) + "')"); err == nil {
			t.Fatal("Down kept new width")
		}
	})
}

func TestConstraintLineIsNoColumn(t *testing.T) {
	parent := entity.Define("hp_parents", keyedOn("hp_parents", "id"))
	link := func(req bool) *entity.Entity {
		return entity.Define("hp_links", entity.EntityConfig{
			Table: "hp_links", PrimaryKey: []string{"a", "b"},
			Fields:    []schema.Field{{Name: "a", Type: schema.String, Required: true}, {Name: "b", Type: schema.String, Required: true}, {Name: "primary", Type: schema.Bool, Required: req, Default: false}, {Name: "foreign", Type: schema.String, Required: req, Unique: true}, {Name: "parent_id", Type: schema.Relation}},
			Relations: []entity.Relation{{Type: entity.RelManyToOne, Name: "parent", Entity: "hp_parents", ForeignKey: []string{"parent_id"}}},
		}.WithTimestamps(false))
	}
	for _, d := range bothDialects {
		plan := migrate.Plan{Registry: fkReg{parent, link(true)}}
		_, _, snap := mustGenPlan(t, plan, migrate.SchemaSnapshot{}, d)
		if up, _, _ := mustGenPlan(t, plan, snap, d); up != "" {
			t.Errorf("[%s] unchanged: %q", d, up)
		}
		snap.UniqueColumns = nil
		if up, _, _ := mustGenPlan(t, plan, snap, d); up != "" {
			t.Errorf("[%s] fallback: %q", d, up)
		}
		if up, _, _ := mustGenPlan(t, migrate.Plan{Registry: fkReg{parent, link(false)}}, snap, d); !strings.Contains(up, `"primary"`) || !strings.Contains(up, `"foreign"`) {
			t.Errorf("[%s] clear: %q", d, up)
		}
	}
}

func TestRemovedObjectsDropDependentsFirst(t *testing.T) {
	reg := fkReg{ixEntity([]schema.Field{{Name: "note", Type: schema.String}})}
	fn := func(name string) migrate.Routine {
		return migrate.Routine{Name: name, Dialect: migrate.DialectPostgres, Up: "CREATE OR REPLACE FUNCTION " + name + "() RETURNS trigger AS $$ BEGIN RETURN NEW; END; $$ LANGUAGE plpgsql", Down: "DROP FUNCTION IF EXISTS " + name + "()"}
	}
	trg := func(name, calls string) migrate.Routine {
		return migrate.Routine{Name: name, Dialect: migrate.DialectPostgres, Up: "CREATE OR REPLACE TRIGGER " + name + " BEFORE UPDATE ON ixt FOR EACH ROW EXECUTE FUNCTION " + calls + "()", Down: "DROP TRIGGER IF EXISTS " + name + " ON ixt"}
	}
	for _, tc := range []struct {
		name, first, probe string
		plan               migrate.Plan
	}{
		{"view whose name sorts before its source", "DROP VIEW IF EXISTS active_orders", "SELECT id FROM active_orders", migrate.Plan{Registry: reg, Views: []migrate.View{{Name: "orders_enriched", Select: "SELECT id, note FROM ixt"}, {Name: "active_orders", Select: "SELECT id FROM orders_enriched", DependsOn: []string{"orders_enriched"}}}}},
		{"view whose name sorts after its source", "DROP VIEW IF EXISTS b_report", "SELECT id FROM b_report", migrate.Plan{Registry: reg, Views: []migrate.View{{Name: "a_base", Select: "SELECT id, note FROM ixt"}, {Name: "b_report", Select: "SELECT id FROM a_base", DependsOn: []string{"a_base"}}}}},
		{"trigger named after its function", "DROP TRIGGER", "DROP TRIGGER stamp_audit_trg ON ixt", migrate.Plan{Registry: reg, Routines: []migrate.Routine{fn("stamp_audit"), trg("stamp_audit_trg", "stamp_audit")}}},
		{"trigger named before its function, plan order", "DROP TRIGGER", "DROP TRIGGER aa_stamp_trg ON ixt", migrate.Plan{Registry: reg, Routines: []migrate.Routine{fn("zz_stamp"), trg("aa_stamp_trg", "zz_stamp")}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, snap := mustGenPlan(t, tc.plan, migrate.SchemaSnapshot{}, migrate.DialectPostgres)
			if up, _, _ := mustGenPlan(t, migrate.Plan{Registry: reg}, snap, migrate.DialectPostgres); !strings.HasPrefix(up, tc.first) {
				t.Errorf("want %q first:\n%s", tc.first, up)
			}
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
				if d != migrate.DialectPostgres {
					t.Skip("Postgres only")
				}
				genDown(t, db, d, genChain(t, db, d, tc.plan, migrate.Plan{Registry: reg}))
				fkExec(t, db, tc.probe)
			})
		})
	}
}

func TestRemovalOrderWithoutRecordedOrder(t *testing.T) {
	def := func(name string) migrate.RoutineDef {
		return migrate.RoutineDef{Up: "CREATE " + name, Down: "DROP " + name}
	}
	prev := migrate.SchemaSnapshot{Views: map[string]migrate.RoutineDef{"a": def("a"), "b": def("b")}, Routines: map[string]migrate.RoutineDef{"f": def("f"), "f_trg": def("f_trg")}}
	if up, _, _ := mustGenPlan(t, migrate.Plan{}, prev, migrate.DialectPostgres); up != "DROP f_trg;\nDROP f;\nDROP a;\nDROP b;" {
		t.Errorf("got %q", up)
	}
}

func TestKeywordViewName(t *testing.T) {
	view := func(sel string) migrate.Plan {
		return migrate.Plan{Registry: fkReg{ixEntity([]schema.Field{{Name: "note", Type: schema.String}})}, Views: []migrate.View{{Name: "user", Select: sel}}}
	}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		mustOK(t, migrate.AutoMigratePlanContext(t.Context(), db, view("SELECT id FROM ixt")))
		mustOK(t, migrate.AutoMigratePlanContext(t.Context(), db, view("SELECT id FROM ixt")))
		mustOK(t, migrate.AutoMigratePlanContext(t.Context(), db, view("SELECT note FROM ixt")))
		fkExec(t, db, `SELECT note FROM "user"`, `DROP VIEW "user"`)
		migs := genChain(t, db, d, view("SELECT id FROM ixt"), view("SELECT note FROM ixt"))
		fkExec(t, db, `SELECT note FROM "user"`)
		genDown(t, db, d, migs)
		fkExec(t, db, `SELECT id FROM "user"`)
	})
}

func TestSingleColumnKeyRefusesNull(t *testing.T) {
	codes := migrate.Table{Name: "hp_codes", Columns: []migrate.Column{{Name: "code", Type: schema.String, PrimaryKey: true}, {Name: "label", Type: schema.String}}}.ToEntity()
	seq := migrate.Table{Name: "hp_seq", Columns: []migrate.Column{{Name: "n", Type: schema.Int, PrimaryKey: true, AutoGenerate: schema.AutoIncrement}, {Name: "label", Type: schema.String}}}.ToEntity()
	plain := entity.Define("hp_plain", entity.EntityConfig{Table: "hp_plain", Fields: []schema.Field{{Name: "label", Type: schema.String}}}.WithTimestamps(false))
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		mustOK(t, migrate.AutoMigrateContext(t.Context(), db, fkReg{codes, seq, plain}))
		for _, ins := range []string{"INSERT INTO hp_codes (code, label) VALUES (NULL, 'x')", "INSERT INTO hp_plain (id, label) VALUES (NULL, 'x')"} {
			if _, err := db.Exec(ins); err == nil {
				t.Errorf("accepted NULL PK: %s", ins)
			}
		}
		fkExec(t, db, "INSERT INTO hp_seq (label) VALUES ('a')", "INSERT INTO hp_seq (label) VALUES ('b')")
	})
	_, _, snap := mustGenPlan(t, migrate.Plan{Registry: fkReg{codes}}, migrate.SchemaSnapshot{}, migrate.DialectSQLite)
	old := strings.Replace(snap.TableDDL["hp_codes"], "code TEXT PRIMARY KEY NOT NULL", "code TEXT PRIMARY KEY", 1)
	if old == snap.TableDDL["hp_codes"] {
		t.Fatalf("missing NOT NULL:\n%s", old)
	}
	snap.TableDDL["hp_codes"] = old
	if up, _, _ := mustGenPlan(t, migrate.Plan{Registry: fkReg{codes}}, snap, migrate.DialectSQLite); up != "" {
		t.Errorf("older snapshot generated %q", up)
	}
}

func TestOlderSQLiteKeyTableBootsUnchanged(t *testing.T) {
	db := testdb.Open(t, migrate.DialectSQLite)
	fkExec(t, db, "CREATE TABLE hp_codes (\n\tcode TEXT PRIMARY KEY,\n\tlabel TEXT\n)", "INSERT INTO hp_codes (code, label) VALUES (NULL, 'old')")
	codes := migrate.Table{Name: "hp_codes", Columns: []migrate.Column{{Name: "code", Type: schema.String, PrimaryKey: true}, {Name: "label", Type: schema.String}, {Name: "note", Type: schema.String}}}.ToEntity()
	mustOK(t, migrate.AutoMigrateContext(t.Context(), db, fkReg{codes}))
	mustOK(t, migrate.AutoMigrateContext(t.Context(), db, fkReg{codes}))
	var stored string
	mustOK(t, db.QueryRow("SELECT sql FROM sqlite_master WHERE name = 'hp_codes'").Scan(&stored))
	if rows := countRows(t, db, "SELECT count(*) FROM hp_codes WHERE code IS NULL AND label = 'old'"); !strings.HasPrefix(stored, "CREATE TABLE hp_codes (\n\tcode TEXT PRIMARY KEY,") || !strings.Contains(stored, "note") || rows != 1 {
		t.Errorf("rows=%d sql:\n%s", rows, stored)
	}
	noDifference(t, db, fkReg{codes})
	_, _, snap := mustGenPlan(t, migrate.Plan{Registry: fkReg{codes}}, migrate.SchemaSnapshot{}, migrate.DialectSQLite)
	older := 0
	for table, recorded := range snap.TableDDL {
		snap.TableDDL[table] = strings.Replace(recorded, "code TEXT PRIMARY KEY NOT NULL", "code TEXT PRIMARY KEY", 1)
		if snap.TableDDL[table] != recorded {
			older++
		}
	}
	if up, _, _ := mustGenPlan(t, migrate.Plan{Registry: fkReg{codes}}, snap, migrate.DialectSQLite); up != "" || older != 1 {
		t.Errorf("older=%d up=%q", older, up)
	}
}

func seededEntityBuilder(name string, seed func(context.Context, *sql.DB) error) *entity.Entity {
	e := &entity.Entity{Config: entity.EntityConfig{Name: name, Table: name, PrimaryKey: []string{"x"}, Fields: []schema.Field{{Name: "x", Type: schema.String}}, Seed: seed}}
	return e
}

func pgLockDB(t *testing.T) *sql.DB { t.Helper(); db := pgtest.DB(t); db.SetMaxOpenConns(4); return db }

func TestRunSeeds_AdvisoryLockSerializesAcrossReplicas(t *testing.T) {
	db := pgLockDB(t)
	ctx := context.Background()
	fkExec(t, db, `CREATE TABLE IF NOT EXISTS seed_lock_sentinel (id INT PRIMARY KEY)`, `DELETE FROM seed_lock_sentinel`)
	_, _ = db.ExecContext(ctx, `DELETE FROM _gofastr_seeded WHERE entity_name = 'seed_lock_sentinel'`)
	var seedCalls atomic.Int64
	reg := fkReg{seededEntityBuilder("seed_lock_sentinel", func(ctx context.Context, db *sql.DB) error {
		seedCalls.Add(1)
		_, err := db.ExecContext(ctx, `INSERT INTO seed_lock_sentinel (id) VALUES (1) ON CONFLICT DO NOTHING`)
		return err
	})}
	const replicas = 2
	var wg sync.WaitGroup
	errs := make([]error, replicas)
	startGate := make(chan struct{})
	wg.Add(replicas)
	for i := range replicas {
		go func(i int) { defer wg.Done(); <-startGate; errs[i] = migrate.RunSeeds(ctx, db, reg) }(i)
	}
	close(startGate)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("replica %d: %v", i, err)
		}
	}
	if seedCalls.Load() != 1 || countRows(t, db, `SELECT COUNT(*) FROM seed_lock_sentinel`) != 1 {
		t.Fatalf("calls=%d", seedCalls.Load())
	}
	mustOK(t, migrate.RunSeeds(ctx, db, reg))
	mustOK(t, migrate.RunSeeds(ctx, db, reg))
	if seedCalls.Load() != 1 {
		t.Fatalf("re-ran: calls=%d", seedCalls.Load())
	}
}

func TestRunSeeds_NilDBIsNoOp(t *testing.T) {
	mustOK(t, migrate.RunSeeds(context.Background(), nil, fkReg{}))
}

func TestRunSeeds_LockReleasedAfterError(t *testing.T) {
	db := pgLockDB(t)
	ctx := context.Background()
	_, _ = db.ExecContext(ctx, `DELETE FROM _gofastr_seeded WHERE entity_name = 'sentinel_fail'`)
	if err := migrate.RunSeeds(ctx, db, fkReg{seededEntityBuilder("sentinel_fail", func(context.Context, *sql.DB) error { return errors.New("seed boom") })}); err == nil {
		t.Fatal("expected failure")
	}
	done := make(chan error, 1)
	go func() {
		done <- migrate.RunSeeds(ctx, db, fkReg{seededEntityBuilder("sentinel_fail", func(context.Context, *sql.DB) error { return nil })})
	}()
	select {
	case err := <-done:
		mustOK(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("advisory lock not released")
	}
}

func snapWith(table string) migrate.SchemaSnapshot {
	return migrate.SchemaSnapshot{Tables: map[string]map[string]string{table: {"id": "TEXT"}}}
}

func TestSaveSnapshotReplacesTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "schema.snapshot.json")
	mustOK(t, migrate.SaveSnapshot(path, snapWith("old")))
	if err := os.Link(path, path+".link"); err != nil {
		t.Skipf("no hard links: %v", err)
	}
	mustOK(t, migrate.SaveSnapshot(path, snapWith("new")))
	old, err := os.ReadFile(path + ".link")
	mustOK(t, err)
	if !strings.Contains(string(old), `"old"`) {
		t.Fatalf("rewrote in place:\n%s", old)
	}
	got, err := migrate.LoadSnapshot(path)
	mustOK(t, err)
	entries, err := os.ReadDir(filepath.Dir(path))
	mustOK(t, err)
	if _, ok := got.Tables["new"]; !ok || len(entries) != 2 {
		t.Fatalf("tables=%+v entries=%v", got.Tables, entries)
	}
}

func TestSaveSnapshotKeepsASymlink(t *testing.T) {
	dir := t.TempDir()
	target, link := filepath.Join(dir, "real.json"), filepath.Join(dir, "schema.snapshot.json")
	mustOK(t, migrate.SaveSnapshot(target, snapWith("old")))
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("no symlinks: %v", err)
	}
	mustOK(t, migrate.SaveSnapshot(link, snapWith("new")))
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("not symlink: %v %v", fi, err)
	}
	got, err := migrate.LoadSnapshot(target)
	mustOK(t, err)
	if _, ok := got.Tables["new"]; !ok {
		t.Fatalf("target=%+v", got.Tables)
	}
}

func TestSaveSnapshotKeepsTheFileMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits")
	}
	path := filepath.Join(t.TempDir(), "schema.snapshot.json")
	mustOK(t, migrate.SaveSnapshot(path, snapWith("a")))
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o644 {
		t.Fatalf("mode = %v (%v)", fi, err)
	}
	mustOK(t, os.Chmod(path, 0o600))
	mustOK(t, migrate.SaveSnapshot(path, snapWith("b")))
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode after save = %v (%v)", fi, err)
	}
}

func TestGeneratorGuardCoversNearMissDirectives(t *testing.T) {
	for _, line := range []string{"--+migrate Down", "-- +Migrate Down", "--  +migrate Down", "\t--+MIGRATE Down", "-- +migrated from v1"} {
		t.Run(line, func(t *testing.T) {
			ent := entity.Define("nm", keyedOn("nm", "id", schema.Field{Name: "note", Type: schema.String, Default: "a\n" + line + "\nb"}))
			path, err := migrate.GenerateMigrationFile(migrate.Plan{Registry: fkReg{ent}}, "nm", migrate.MigrationFileOptions{MigrationsDir: t.TempDir(), Dialect: migrate.DialectSQLite})
			if errors.Is(err, migrate.ErrDirectiveInSQL) {
				return
			}
			mustOK(t, err)
			f, err := os.Open(path)
			mustOK(t, err)
			defer f.Close()
			mustOK(t, coremig.New(nil, coremig.WithDialect(coremig.DialectSQLite)).RegisterFromReader(f))
			if body, _ := os.ReadFile(path); !strings.Contains(string(body), line) {
				t.Fatal("lost default line")
			}
		})
	}
}

func TestDownRecreatesTableUnderRenamedParent(t *testing.T) {
	child := func(table, parent string) *entity.Entity {
		cfg := keyedOn(table, "id", schema.Field{Name: "up_id", Type: schema.String})
		cfg.Relations = []entity.Relation{entity.BelongsTo("up", parent, "up_id")}
		cfg.Indices = []entity.Index{{Name: "ix_up_" + table, Columns: []string{"up_id"}}}
		return entity.Define(table, cfg)
	}
	renamed := keyedOn("posts", "code")
	renamed.Renames = map[string]string{"id": "code"}
	before := fkReg{entity.Define("posts", keyedOn("posts", "id")), child("comments", "posts"), child("replies", "comments")}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		genDown(t, db, d, genChain(t, db, d, migrate.Plan{Registry: before}, migrate.Plan{Registry: fkReg{entity.Define("posts", renamed)}}))
		for _, table := range []string{"comments", "replies"} {
			if got := indexNames(t, db, d, table); len(got) != 1 {
				t.Errorf("%s indexes = %v", table, got)
			}
		}
		fkExec(t, db, "INSERT INTO posts (id) VALUES ('p')", "INSERT INTO comments (id, up_id) VALUES ('c', 'p')", "INSERT INTO replies (id, up_id) VALUES ('r', 'c')")
		if _, err := db.Exec("INSERT INTO comments (id, up_id) VALUES ('c2', 'nowhere')"); err == nil {
			t.Error("orphan accepted after Down")
		}
	})
}

func assertSQLiteKey(t *testing.T, db *sql.DB, schemaName, table, want string) {
	t.Helper()
	if got := sqliteKeyCols(t, db, schemaName, table); len(got) != 1 || got[0] != want {
		t.Fatalf("key = %v, want [%s]", got, want)
	}
}

func assertLegacyAlterOff(t *testing.T, db *sql.DB) {
	t.Helper()
	if n := countRows(t, db, `PRAGMA legacy_alter_table`); n != 0 {
		t.Fatalf("legacy_alter_table = %d, want 0", n)
	}
}

func TestLiveSQLiteRebuildKeepsTriggers(t *testing.T) {
	for _, schemaName := range []string{"main", "aux"} {
		t.Run(schemaName, func(t *testing.T) { checkLiveRebuildTriggers(t, schemaName) })
	}
}

func checkLiveRebuildTriggers(t *testing.T, schemaName string) {
	t.Helper()
	db := testdb.Open(t, migrate.DialectSQLite)
	if schemaName != "main" {
		fkExec(t, db, `ATTACH DATABASE ':memory:' AS `+schemaName)
	}
	table := schemaName + ".widgets"
	bootPlan(t, db, "1", widgetsIn(table, []string{"id"}, nil))
	fkExec(t, db,
		`CREATE TABLE `+schemaName+`.widget_log (id TEXT, op TEXT)`,
		`CREATE TRIGGER `+schemaName+`.widgets_ins AFTER INSERT ON widgets BEGIN INSERT INTO widget_log VALUES (NEW.id, 'ins'); END`,
		`CREATE TRIGGER `+schemaName+`.widgets_del AFTER DELETE ON Widgets BEGIN INSERT INTO widget_log VALUES (OLD.id, 'del'); END`,
		`CREATE TRIGGER `+schemaName+`.log_touch AFTER INSERT ON widget_log BEGIN SELECT 1; END`,
		`INSERT INTO `+table+` (id, title, code) VALUES ('a', 't', 'ca')`,
	)
	changes, err := migrate.DiffSchema(context.Background(), db, fkReg{widgetsIn(table, []string{"code"}, nil)})
	if err != nil {
		t.Fatal(err)
	}
	fkApply(t, db, changes)
	assertSQLiteKey(t, db, schemaName, "widgets", "code")
	for _, name := range []string{"widgets_ins", "widgets_del", "log_touch"} {
		if n := countRows(t, db, `SELECT COUNT(*) FROM `+schemaName+`.sqlite_master WHERE type = 'trigger' AND name = '`+name+`'`); n != 1 {
			t.Errorf("trigger %s: %d, want 1", name, n)
		}
	}
	if n := countRows(t, db, `SELECT COUNT(*) FROM `+schemaName+`.widget_log`); n != 1 {
		t.Fatalf("widget_log holds %d rows, want 1", n)
	}
	fkExec(t, db, `INSERT INTO `+table+` (id, title, code) VALUES ('b', 't', 'cb')`, `DELETE FROM `+table+` WHERE id = 'a'`)
	if n := countRows(t, db, `SELECT COUNT(*) FROM `+schemaName+`.widget_log WHERE (id, op) IN (VALUES ('b', 'ins'), ('a', 'del'))`); n != 2 {
		t.Fatalf("triggers fired %d/2 times", n)
	}
}

func TestLiveSQLiteRebuildKeepsRenamedTrigger(t *testing.T) {
	db := testdb.Open(t, migrate.DialectSQLite)
	bootPlan(t, db, "1", widgetsIn("widgets", []string{"id"}, nil))
	fkExec(t, db,
		`CREATE TABLE widget_log (v TEXT)`,
		`CREATE TRIGGER widgets_ins AFTER INSERT ON widgets BEGIN INSERT INTO widget_log VALUES (NEW.title); END`,
	)
	renamed := entity.Define("widgets", entity.EntityConfig{
		Table: "widgets", PrimaryKey: []string{"code"}, Renames: map[string]string{"title": "heading"},
		Fields: []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "heading", Type: schema.String}, {Name: "code", Type: schema.String}},
	}.WithTimestamps(false))
	changes, err := migrate.DiffSchema(context.Background(), db, fkReg{renamed})
	if err != nil {
		t.Fatal(err)
	}
	fkApply(t, db, changes)
	assertSQLiteKey(t, db, "main", "widgets", "code")
	fkExec(t, db, `INSERT INTO widgets (id, heading, code) VALUES ('b', 'hb', 'cb')`)
	if n := countRows(t, db, `SELECT COUNT(*) FROM widget_log WHERE v = 'hb'`); n != 1 {
		t.Fatalf("logged %d rows, want 1", n)
	}
}

func drainWidgetLog(t *testing.T, db *sql.DB) string {
	t.Helper()
	rows, err := db.Query(`SELECT v FROM widget_log ORDER BY n`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		got = append(got, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	fkExec(t, db, `DELETE FROM widget_log`)
	return strings.Join(got, ",")
}

func TestLiveSQLiteRebuildKeepsTriggerOrder(t *testing.T) {
	db := testdb.Open(t, migrate.DialectSQLite)
	bootPlan(t, db, "1", widgetsIn("widgets", []string{"id"}, nil))
	fkExec(t, db,
		`CREATE TABLE widget_log (n INTEGER PRIMARY KEY, v TEXT)`,
		`CREATE TRIGGER b_first AFTER INSERT ON widgets BEGIN INSERT INTO widget_log (v) VALUES ('b_first'); END`,
		`CREATE TRIGGER a_second AFTER INSERT ON widgets BEGIN INSERT INTO widget_log (v) VALUES ('a_second'); END`,
		`INSERT INTO widgets (id, title, code) VALUES ('a', 't', 'ca')`,
	)
	before := drainWidgetLog(t, db)
	changes, err := migrate.DiffSchema(context.Background(), db, fkReg{widgetsIn("widgets", []string{"code"}, nil)})
	if err != nil {
		t.Fatal(err)
	}
	fkApply(t, db, changes)
	fkExec(t, db, `INSERT INTO widgets (id, title, code) VALUES ('b', 't', 'cb')`)
	if after := drainWidgetLog(t, db); after != before {
		t.Fatalf("triggers fired %s after, %s before", after, before)
	}
}

func TestBootKeyRebuildWithView(t *testing.T) {
	db := testdb.Open(t, migrate.DialectSQLite)
	db.SetMaxOpenConns(1)
	bootPlan(t, db, "1", widgetsIn("widgets", []string{"id"}, nil))
	fkExec(t, db, `CREATE VIEW widget_titles AS SELECT id, title FROM widgets`)
	bootPlan(t, db, "2", widgetsIn("widgets", []string{"code"}, nil))
	fkExec(t, db, `INSERT INTO widgets (id, title, code) VALUES ('a', 't', 'ca')`)
	assertSQLiteKey(t, db, "main", "widgets", "code")
	if n := countRows(t, db, `SELECT COUNT(*) FROM widget_titles WHERE id = 'a'`); n != 1 {
		t.Fatalf("view rows = %d, want 1", n)
	}
	assertLegacyAlterOff(t, db)
}

func TestBootKeyRebuildKeepsTrigger(t *testing.T) {
	db := testdb.Open(t, migrate.DialectSQLite)
	bootPlan(t, db, "1", widgetsIn("widgets", []string{"id"}, nil))
	fkExec(t, db,
		`CREATE TABLE widget_log (v TEXT)`,
		`CREATE TRIGGER widgets_ins AFTER INSERT ON widgets BEGIN INSERT INTO widget_log VALUES (NEW.id); END`,
	)
	bootPlan(t, db, "2", widgetsIn("widgets", []string{"code"}, nil))
	assertSQLiteKey(t, db, "main", "widgets", "code")
	fkExec(t, db, `INSERT INTO widgets (id, title, code) VALUES ('b', 't', 'cb')`)
	if n := countRows(t, db, `SELECT COUNT(*) FROM widget_log WHERE v = 'b'`); n != 1 {
		t.Fatalf("logged %d rows, want 1", n)
	}
}

// ---- SQLite column drop, rebuild & bare ref tests ----

func dcParent(extra ...schema.Field) *entity.Entity {
	return entity.Define("dcp", entity.EntityConfig{
		Table: "dcp", PrimaryKey: []string{"id"},
		Fields: append([]schema.Field{{Name: "id", Type: schema.String, Required: true}}, extra...),
	}.WithTimestamps(false))
}

func dcChild(extra []schema.Field, rels []entity.Relation, idx ...entity.Index) *entity.Entity {
	return entity.Define("dcc", entity.EntityConfig{
		Table: "dcc", PrimaryKey: []string{"id"}, Relations: rels, Indices: idx,
		Fields: append([]schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "title", Type: schema.String}}, extra...),
	}.WithTimestamps(false))
}

type dcShape struct {
	name  string
	col   string
	steps []*entity.Entity
}

var dcShapes = []dcShape{
	{"plain", "views", []*entity.Entity{dcChild([]schema.Field{{Name: "views", Type: schema.Int}}, nil)}},
	{"unique", "slug", []*entity.Entity{dcChild([]schema.Field{{Name: "slug", Type: schema.String, Unique: true}}, nil)}},
	{"addedunique", "slug", []*entity.Entity{dcChild(nil, nil), dcChild([]schema.Field{{Name: "slug", Type: schema.String, Unique: true}}, nil)}},
	{"relation", "p_id", []*entity.Entity{dcChild([]schema.Field{{Name: "p_id", Type: schema.String}}, []entity.Relation{entity.BelongsTo("dcp", "dcp", "p_id")})}},
	{"indexed", "views", []*entity.Entity{dcChild([]schema.Field{{Name: "views", Type: schema.Int}}, nil, entity.Index{Columns: []string{"views"}})}},
	{"uniqueindex", "views", []*entity.Entity{dcChild([]schema.Field{{Name: "views", Type: schema.Int}}, nil, entity.Index{Columns: []string{"views"}, Unique: true})}},
}

func dcAssertDropped(t *testing.T, db *sql.DB, col string) {
	t.Helper()
	live, err := migrate.ReadLiveColumnsSQLite(context.Background(), db, "dcc")
	if err != nil {
		t.Fatal(err)
	}
	if _, still := live[col]; still {
		t.Fatalf("column %s survived: %v", col, live)
	}
	var title string
	if err := db.QueryRow("SELECT title FROM dcc WHERE id = 'c1'").Scan(&title); err != nil || title != "kept" {
		t.Fatalf("row lost: title=%q err=%v", title, err)
	}
}

func TestGeneratedSQLiteColumnDropApplies(t *testing.T) {
	for _, shape := range dcShapes {
		t.Run(shape.name, func(t *testing.T) { checkGeneratedSQLiteDrop(t, shape) })
	}
}

func checkGeneratedSQLiteDrop(t *testing.T, shape dcShape) {
	t.Helper()
	db := testdb.Open(t, migrate.DialectSQLite)
	var plans []migrate.Plan
	for _, child := range shape.steps {
		plans = append(plans, migrate.Plan{Registry: fkReg{dcParent(), child}})
	}
	genChain(t, db, migrate.DialectSQLite, plans...)
	fkExec(t, db, "INSERT INTO dcp (id) VALUES ('p1')", "INSERT INTO dcc (id, title) VALUES ('c1', 'kept')")
	var prev migrate.SchemaSnapshot
	for _, p := range plans {
		var err error
		if _, _, prev, err = migrate.GeneratePlan(p, prev, migrate.DialectSQLite); err != nil {
			t.Fatal(err)
		}
	}
	up, _, _, err := migrate.GeneratePlan(migrate.Plan{Registry: fkReg{dcParent(), dcChild(nil, nil)}}, prev, migrate.DialectSQLite)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(up); err != nil {
		t.Fatalf("drop failed: %v\n%s", err, up)
	}
	dcAssertDropped(t, db, shape.col)
	if !strings.Contains(up, "DROP COLUMN dcc."+shape.col) && !strings.Contains(up, "ALTER TABLE dcc DROP COLUMN "+shape.col) {
		t.Fatalf("Up omits dropped column %s:\n%s", shape.col, up)
	}
}

func TestLiveSQLiteColumnDropApplies(t *testing.T) {
	for _, shape := range dcShapes {
		t.Run(shape.name, func(t *testing.T) { checkLiveSQLiteDrop(t, shape) })
	}
}

func checkLiveSQLiteDrop(t *testing.T, shape dcShape) {
	t.Helper()
	db := testdb.Open(t, migrate.DialectSQLite)
	for _, child := range shape.steps {
		if err := migrate.AutoMigrate(db, fkReg{dcParent(), child}); err != nil {
			t.Fatal(err)
		}
	}
	fkExec(t, db, "INSERT INTO dcp (id) VALUES ('p1')", "INSERT INTO dcc (id, title) VALUES ('c1', 'kept')")
	changes, err := migrate.DiffSchema(context.Background(), db, fkReg{dcParent(), dcChild(nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	named := false
	for _, c := range changes {
		named = named || strings.Contains(c.Summary, "drop column "+shape.col)
		if !c.Destructive {
			t.Fatalf("%q not destructive", c.Summary)
		}
	}
	if !named {
		t.Fatalf("no change names dropped column %s: %+v", shape.col, changes)
	}
	fkApply(t, db, changes)
	dcAssertDropped(t, db, shape.col)
	if again, err := migrate.DiffSchema(context.Background(), db, fkReg{dcParent(), dcChild(nil, nil)}); err != nil || len(again) != 0 {
		t.Fatalf("drop did not converge: %+v, %v", again, err)
	}
}

func TestLiveSQLiteUnindexedForeignKeyColumnDropApplies(t *testing.T) {
	db := testdb.Open(t, migrate.DialectSQLite)
	if err := migrate.AutoMigrate(db, fkReg{dcParent()}); err != nil {
		t.Fatal(err)
	}
	fkExec(t, db,
		"CREATE TABLE dcc (id TEXT PRIMARY KEY NOT NULL, title TEXT, p_id TEXT, FOREIGN KEY (p_id) REFERENCES dcp(id))",
		"INSERT INTO dcp (id) VALUES ('p1')", "INSERT INTO dcc (id, title, p_id) VALUES ('c1', 'kept', 'p1')")
	changes, err := migrate.DiffSchema(context.Background(), db, fkReg{dcParent(), dcChild(nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	fkApply(t, db, changes)
	dcAssertDropped(t, db, "p_id")
}

func TestGeneratedSQLiteHeldColumnDropOnReferencedTableRefused(t *testing.T) {
	child := dcChild([]schema.Field{{Name: "p_id", Type: schema.String}}, []entity.Relation{entity.BelongsTo("dcp", "dcp", "p_id")})
	_, _, snap, err := migrate.GeneratePlan(migrate.Plan{Registry: fkReg{dcParent(schema.Field{Name: "code", Type: schema.String, Unique: true}), child}}, migrate.SchemaSnapshot{}, migrate.DialectSQLite)
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, err = migrate.GeneratePlan(migrate.Plan{Registry: fkReg{dcParent(), child}}, snap, migrate.DialectSQLite)
	if err == nil || !strings.Contains(err.Error(), "dcc") || !strings.Contains(err.Error(), "foreign_keys=OFF") {
		t.Fatalf("want refusal naming dcc and foreign_keys=OFF, got %v", err)
	}
}

func TestSQLiteRebuildKeepsTrigger(t *testing.T) {
	db := testdb.Open(t, migrate.DialectSQLite)
	trig := migrate.Routine{
		Name: "qty_touch",
		Up:   "CREATE TRIGGER IF NOT EXISTS qty_touch AFTER INSERT ON qty BEGIN SELECT 1; END",
		Down: "DROP TRIGGER IF EXISTS qty_touch",
	}
	genChain(t, db, migrate.DialectSQLite,
		migrate.Plan{Registry: fkReg{qtyEntity(schema.Field{Name: "n", Type: schema.String})}, Routines: []migrate.Routine{trig}},
		migrate.Plan{Registry: fkReg{qtyEntity(schema.Field{Name: "n", Type: schema.Int})}, Routines: []migrate.Routine{trig}},
	)
	if n := countRows(t, db, `SELECT count(*) FROM sqlite_master WHERE type = 'trigger' AND name = 'qty_touch'`); n != 1 {
		t.Fatal("trigger qty_touch gone after rebuild")
	}
}

func TestSQLiteRebuildUnderView(t *testing.T) {
	db := testdb.Open(t, migrate.DialectSQLite)
	v := []migrate.View{{Name: "qty_v", Select: "SELECT id, n FROM qty"}}
	genChain(t, db, migrate.DialectSQLite,
		migrate.Plan{Registry: fkReg{qtyEntity(schema.Field{Name: "n", Type: schema.String})}, Views: v},
		migrate.Plan{Registry: fkReg{qtyEntity(schema.Field{Name: "n", Type: schema.Int})}, Views: v},
	)
	fkExec(t, db, `INSERT INTO qty (id, n) VALUES ('r', 7)`)
	if n := countRows(t, db, `SELECT n FROM qty_v WHERE id = 'r'`); n != 7 {
		t.Fatalf("view read n = %d, want 7", n)
	}
	assertLegacyAlterOff(t, db)
}

func TestSQLiteRebuildUnderCrossTrigger(t *testing.T) {
	db := testdb.Open(t, migrate.DialectSQLite)
	other := ixEntity(nil)
	trig := migrate.Routine{
		Name: "ixt_clears_qty",
		Up:   "CREATE TRIGGER IF NOT EXISTS ixt_clears_qty AFTER INSERT ON ixt BEGIN DELETE FROM qty WHERE id = NEW.id; END",
		Down: "DROP TRIGGER IF EXISTS ixt_clears_qty",
	}
	genChain(t, db, migrate.DialectSQLite,
		migrate.Plan{Registry: fkReg{other, qtyEntity(schema.Field{Name: "n", Type: schema.String})}, Routines: []migrate.Routine{trig}},
		migrate.Plan{Registry: fkReg{other, qtyEntity(schema.Field{Name: "n", Type: schema.Int})}, Routines: []migrate.Routine{trig}},
	)
	fkExec(t, db, `INSERT INTO qty (id, n) VALUES ('r', 1)`, `INSERT INTO ixt (id) VALUES ('r')`)
	if n := countRows(t, db, `SELECT count(*) FROM qty`); n != 0 {
		t.Fatal("trigger ixt_clears_qty did not fire")
	}
	assertLegacyAlterOff(t, db)
}

func TestRebuildDefersNewRequiredFields(t *testing.T) {
	for _, change := range []string{"retype", "unique", "default", "key"} {
		t.Run(change, func(t *testing.T) { checkRebuildDefersRequired(t, change) })
	}
}

func checkRebuildDefersRequired(t *testing.T, change string) {
	t.Helper()
	dialect := migrate.DialectSQLite
	db := testdb.Open(t, dialect)
	field := schema.Field{Name: "n", Type: schema.Int, Required: true, Unique: change == "unique"}
	old := qtyEntity(field)
	if err := migrate.AutoMigrate(db, fkReg{old}); err != nil {
		t.Fatal(err)
	}
	fkExec(t, db, "INSERT INTO qty (id, n) VALUES ('kept', 31)")
	next := mutatedRequiredQty(field, change)
	_, _, snap, err := migrate.GeneratePlan(migrate.Plan{Registry: fkReg{old}}, migrate.SchemaSnapshot{}, dialect)
	if err != nil {
		t.Fatal(err)
	}
	up, _, _, err := migrate.GeneratePlan(migrate.Plan{Registry: fkReg{next}}, snap, dialect)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(context.Background(), up); err != nil {
		t.Fatalf("combined required add and %s rebuild: %v", change, err)
	}
	if countRows(t, db, "SELECT count(*) FROM qty WHERE id = 'kept' AND required_code IS NULL AND required_count IS NULL AND fallback = 17") != 1 {
		t.Fatal("kept row missing or corrupted")
	}
	for _, f := range next.Config.Fields {
		if !f.Required {
			t.Fatalf("generation mutated Required on %s", f.Name)
		}
	}
	for _, col := range []struct {
		name    string
		notNull int
	}{{"n", 1}, {"required_code", 0}, {"required_count", 0}, {"fallback", 1}} {
		var got int
		if err := db.QueryRow(`SELECT "notnull" FROM pragma_table_info('qty') WHERE name = ?`, col.name).Scan(&got); err != nil || got != col.notNull {
			t.Errorf("%s NOT NULL = %d, want %d: %v", col.name, got, col.notNull, err)
		}
	}
}

func mutatedRequiredQty(field schema.Field, change string) *entity.Entity {
	field.Unique = false
	if change == "retype" {
		field.Type = schema.String
	}
	if change == "default" {
		field.Default = 29
	}
	next := qtyEntity(field)
	if change == "key" {
		next.Config.PrimaryKey = []string{"id", "n"}
	}
	next.Config.Fields = append(next.Config.Fields,
		schema.Field{Name: "required_code", Type: schema.String, Required: true},
		schema.Field{Name: "required_count", Type: schema.Int, Required: true},
		schema.Field{Name: "fallback", Type: schema.Int, Required: true, Default: 17})
	return next
}

func TestGeneratedRebuildOfReferencedTableRefused(t *testing.T) {
	testdb.ForEachDialect(t, checkGeneratedRebuildOfReferencedTableRefused)
}

func checkGeneratedRebuildOfReferencedTableRefused(t *testing.T, db *sql.DB, d migrate.Dialect) {
	if d != migrate.DialectSQLite {
		t.Skip("Postgres retypes in place; nothing is dropped")
	}
	parent := func(tp schema.FieldType) *entity.Entity {
		return entity.Define("rp", entity.EntityConfig{
			Table: "rp", PrimaryKey: []string{"id"},
			Fields: []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "n", Type: tp}},
		}.WithTimestamps(false))
	}
	child := entity.Define("rc", entity.EntityConfig{
		Table: "rc", PrimaryKey: []string{"id"},
		Fields:    []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "p_id", Type: schema.String}},
		Relations: []entity.Relation{entity.BelongsTo("rp", "rp", "p_id")},
	}.WithTimestamps(false))
	up1, _, snap, err := migrate.GeneratePlan(migrate.Plan{Registry: fkReg{parent(schema.Int), child}}, migrate.SchemaSnapshot{}, d)
	if err != nil {
		t.Fatal(err)
	}
	m := coremig.New(db, coremig.WithDialect(d))
	if err := m.Register(coremig.Migration{Version: 1, Name: "create", Up: up1}); err != nil {
		t.Fatal(err)
	}
	if err := m.Up(context.Background()); err != nil {
		t.Fatal(err)
	}
	fkExec(t, db, "INSERT INTO rp (id, n) VALUES ('p1', 5)", "INSERT INTO rc (id, p_id) VALUES ('c1', 'p1')")
	up2, _, _, err := migrate.GeneratePlan(migrate.Plan{Registry: fkReg{parent(schema.String), child}}, snap, d)
	if err != nil {
		if !strings.Contains(err.Error(), "rc") || !strings.Contains(err.Error(), "foreign_keys=OFF") {
			t.Fatalf("refusal missing rc/foreign_keys=OFF: %v", err)
		}
		return
	}
	if err := m.Register(coremig.Migration{Version: 2, Name: "retype", Up: up2}); err != nil {
		t.Fatal(err)
	}
	if err := m.Up(context.Background()); err != nil {
		t.Fatalf("generated rebuild failed while child holds row: %v", err)
	}
}

func TestSQLiteQualifiedDropOrder(t *testing.T) {
	d := migrate.DialectSQLite
	db := testdb.Open(t, d)
	child := entity.Define("zc", entity.EntityConfig{
		Table: "main.zc", PrimaryKey: []string{"id"},
		Fields:    []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "ap_id", Type: schema.String}},
		Relations: []entity.Relation{entity.BelongsTo("ap", "parents", "ap_id")},
	}.WithTimestamps(false))
	up1, down1, snap, err := migrate.GeneratePlan(migrate.Plan{Registry: fkReg{fkParents("main.ap"), child}}, migrate.SchemaSnapshot{}, d)
	if err != nil {
		t.Fatal(err)
	}
	up2, down2, _, err := migrate.GeneratePlan(migrate.Plan{Registry: fkReg{}}, snap, d)
	if err != nil {
		t.Fatal(err)
	}
	migs := []coremig.Migration{{Version: 1, Name: "m1", Up: up1, Down: down1}, {Version: 2, Name: "m2", Up: up2, Down: down2}}
	apply := func(n int) error {
		m := coremig.New(db, coremig.WithDialect(d))
		for _, mg := range migs[:n] {
			if err := m.Register(mg); err != nil {
				t.Fatal(err)
			}
		}
		return m.Up(context.Background())
	}
	if err := apply(1); err != nil {
		t.Fatalf("create: %v\n%s", err, up1)
	}
	fkExec(t, db, `INSERT INTO ap (id) VALUES ('p')`, `INSERT INTO zc (id, ap_id) VALUES ('c', 'p')`)
	if err := apply(2); err != nil {
		t.Fatalf("drop: %v\n%s", err, up2)
	}
}

// ---- Routine down & moved trigger tests ----

func postsLogged(d migrate.Dialect, renames map[string]string, cols ...string) migrate.Plan {
	fields := make([]schema.Field, len(cols))
	for i, c := range cols {
		fields[i] = schema.Field{Name: c, Type: schema.String}
	}
	posts := keyedOn("posts", "id", fields...)
	posts.Renames = renames
	reg := fkReg{entity.Define("posts", posts), entity.Define("log", keyedOn("log", "v"))}
	value, of := strings.Join(cols, " || "), strings.Join(cols, ", ")
	if d == migrate.DialectSQLite {
		return migrate.Plan{Registry: reg, Routines: []migrate.Routine{{
			Name: "post_trg",
			Up:   fmt.Sprintf("DROP TRIGGER IF EXISTS post_trg; CREATE TRIGGER post_trg AFTER UPDATE OF %s ON posts BEGIN INSERT INTO log (v) SELECT %s FROM posts; END", of, value),
			Down: "DROP TRIGGER IF EXISTS post_trg",
		}}}
	}
	return migrate.Plan{Registry: reg, Routines: []migrate.Routine{
		{Name: "a_names", Up: fmt.Sprintf("CREATE OR REPLACE FUNCTION post_names() RETURNS text LANGUAGE sql AS $$ SELECT %s FROM posts $$", value), Down: "DROP FUNCTION IF EXISTS post_names()"},
		{Name: "b_log", Up: fmt.Sprintf("CREATE OR REPLACE FUNCTION log_post() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN INSERT INTO log (v) SELECT post_names(); RETURN NULL; END $$; DROP TRIGGER IF EXISTS post_trg ON posts; CREATE TRIGGER post_trg AFTER UPDATE OF %s ON posts FOR EACH ROW EXECUTE FUNCTION log_post()", of), Down: "DROP TRIGGER IF EXISTS post_trg ON posts; DROP FUNCTION IF EXISTS log_post()"},
	}}
}

func wantLogged(t *testing.T, db *sql.DB, value string, cols []string) {
	t.Helper()
	fkExec(t, db, "DELETE FROM posts", "INSERT INTO posts (id) VALUES ('p')",
		fmt.Sprintf("UPDATE posts SET %s = '%s'", strings.Join(cols, " = '"+value+"', "), value))
	want := strings.Repeat(value, len(cols))
	if n := countRows(t, db, "SELECT count(*) FROM log WHERE v = '"+want+"'"); n != 1 {
		t.Fatalf("log rows holding %q = %d, want 1", want, n)
	}
}

func TestChangedRoutineFollowsItsColumns(t *testing.T) {
	cases := map[string]struct {
		renames       map[string]string
		before, after []string
	}{
		"renamed":           {map[string]string{"name": "label"}, []string{"name"}, []string{"label"}},
		"renamed and added": {map[string]string{"name": "label"}, []string{"name"}, []string{"label", "slug"}},
		"replaced":          {nil, []string{"name", "old"}, []string{"name", "slug"}},
		"added":             {nil, []string{"name"}, []string{"name", "slug"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
				migs := genChain(t, db, d, postsLogged(d, nil, c.before...), postsLogged(d, c.renames, c.after...))
				wantLogged(t, db, "up", c.after)
				genDown(t, db, d, migs)
				wantLogged(t, db, "down", c.before)
			})
		})
	}
}

func movedTriggerPlan(d migrate.Dialect, on string, tables ...string) migrate.Plan {
	reg := fkReg{entity.Define("log", keyedOn("log", "v"))}
	for _, name := range tables {
		reg = append(reg, entity.Define(name, keyedOn(name, "id")))
	}
	r := migrate.Routine{
		Name: "trg",
		Up:   "DROP TRIGGER IF EXISTS trg; CREATE TRIGGER trg AFTER INSERT ON " + on + " BEGIN INSERT INTO log (v) VALUES ('" + on + "'); END",
		Down: "DROP TRIGGER IF EXISTS trg",
	}
	if d == migrate.DialectPostgres {
		r.Up = "CREATE OR REPLACE FUNCTION put_log() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN INSERT INTO log (v) VALUES (TG_TABLE_NAME); RETURN NULL; END $$; CREATE TRIGGER trg AFTER INSERT ON " + on + " FOR EACH ROW EXECUTE FUNCTION put_log()"
		r.Down = "DROP TRIGGER IF EXISTS trg ON " + on + "; DROP FUNCTION IF EXISTS put_log()"
	}
	return migrate.Plan{Registry: reg, Routines: []migrate.Routine{r}}
}

func TestMovedTriggerOutlivesItsOldTable(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		logged := func(table string) {
			t.Helper()
			fkExec(t, db, "DELETE FROM log", "INSERT INTO "+table+" (id) VALUES ('1')")
			var got string
			if err := db.QueryRow("SELECT v FROM log").Scan(&got); err != nil || got != table {
				t.Errorf("trigger on %s logged %q, %v", table, got, err)
			}
		}
		migs := genChain(t, db, d, movedTriggerPlan(d, "posts", "posts", "notes"), movedTriggerPlan(d, "notes", "notes"))
		logged("notes")
		genDown(t, db, d, migs)
		logged("posts")
	})
}

// ---- View names, kinds, columns, removal & retype parity tests ----

func viewPlan(views ...migrate.View) migrate.Plan {
	return migrate.Plan{Registry: fkReg{qtyEntity(schema.Field{Name: "n", Type: schema.Int})}, Views: views}
}

func readsView(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	if _, err := db.Exec("SELECT * FROM " + name); err != nil {
		t.Fatalf("view %s: %v", name, err)
	}
}

func relkind(t *testing.T, db *sql.DB, name string) string {
	t.Helper()
	var k string
	if err := db.QueryRow(`SELECT relkind::text FROM pg_class WHERE relname = $1 AND relnamespace = current_schema()::regnamespace`, name).Scan(&k); err != nil {
		t.Fatalf("relkind %s: %v", name, err)
	}
	return k
}

func inOrder(t *testing.T, d migrate.Dialect, p migrate.Plan, prev migrate.SchemaSnapshot, first, then string) migrate.SchemaSnapshot {
	t.Helper()
	up, _, next, err := migrate.GeneratePlan(p, prev, d)
	if err != nil {
		t.Fatal(err)
	}
	if i, j := strings.Index(up, first), strings.Index(up, then); i < 0 || j < i {
		t.Errorf("want %q before %q in:\n%s", first, then, up)
	}
	return next
}

func TestViewDependsOnTheDefaultSchema(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		prefix := map[migrate.Dialect]string{migrate.DialectPostgres: "public.", migrate.DialectSQLite: "main."}[d]
		plan := func(dep, name string) migrate.Plan {
			return migrate.Plan{Views: []migrate.View{
				{Name: "a_reader", Select: "SELECT n FROM m_src", DependsOn: []string{dep}},
				{Name: "z_reader", Select: "SELECT n FROM m_src", DependsOn: []string{dep}},
				{Name: name, Select: "SELECT 1 AS n", Materialized: true},
			}}
		}
		for range 2 {
			if err := migrate.AutoMigratePlanContext(context.Background(), db, plan(prefix+"m_src", "m_src")); err != nil {
				t.Fatalf("boot: %v", err)
			}
			readsView(t, db, "a_reader")
		}
		for _, p := range []migrate.Plan{plan(prefix+"m_src", "m_src"), plan("m_src", prefix+"m_src")} {
			next := inOrder(t, d, p, migrate.SchemaSnapshot{}, "1 AS n", "VIEW a_reader AS")
			inOrder(t, d, migrate.Plan{}, next, "EXISTS z_reader", "m_src")
		}
	})
}

func TestTwoViewsWithOneNameAreRefused(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		p := migrate.Plan{Views: []migrate.View{{Name: "open_orders", Select: "SELECT 1 AS n"}, {Name: "Open_Orders", Select: "SELECT 2 AS n"}}}
		_, _, _, generated := migrate.GeneratePlan(p, migrate.SchemaSnapshot{}, d)
		for path, err := range map[string]error{"boot": migrate.AutoMigratePlanContext(context.Background(), db, p), "generate": generated} {
			if err == nil || !strings.Contains(err.Error(), `view "Open_Orders"`) {
				t.Errorf("%s = %v, want refusal naming view", path, err)
			}
		}
	})
}

func repeatedView() migrate.Plan {
	const read = "SELECT x.n FROM y_src x, z_src"
	return migrate.Plan{Views: []migrate.View{
		{Name: "open_orders", Select: read, DependsOn: []string{"y_src"}},
		{Name: "Open_Orders", Select: read, DependsOn: []string{"z_src"}},
		{Name: "y_src", Select: "SELECT 1 AS n"},
		{Name: "z_src", Select: "SELECT 2 AS n"},
	}}
}

func TestOneViewDeclaredTwiceIsKept(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		for range 2 {
			if err := migrate.AutoMigratePlanContext(context.Background(), db, repeatedView()); err != nil {
				t.Fatalf("boot: %v", err)
			}
			readsView(t, db, "open_orders")
		}
	})
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		migs := genChain(t, db, d, repeatedView(), repeatedView())
		readsView(t, db, "open_orders")
		if len(migs) != 1 || strings.Contains(migs[0].Up, "Open_Orders") {
			t.Errorf("want one migration creating open_orders, got:\n%+v", migs)
		}
		up, _, _, err := migrate.GeneratePlan(repeatedView(), migrate.SnapshotFromPlan(repeatedView(), d), d)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(up); err != nil {
			t.Fatalf("%v in:\n%s", err, up)
		}
		readsView(t, db, "open_orders")
	})
}

func TestPGChangedMatViewWithDependent(t *testing.T) {
	db := testdb.Open(t, migrate.DialectPostgres)
	dep := migrate.View{Name: "qv", Select: "SELECT id FROM qmv", DependsOn: []string{"qmv"}}
	migs := genChain(t, db, migrate.DialectPostgres,
		viewPlan(migrate.View{Name: "qmv", Select: "SELECT id, n FROM qty", DependsOn: []string{"qty"}, Materialized: true}, dep),
		viewPlan(migrate.View{Name: "qmv", Select: "SELECT id, n, n + 1 AS m FROM qty", DependsOn: []string{"qty"}, Materialized: true}, dep),
	)
	readsView(t, db, "qv")
	genDown(t, db, migrate.DialectPostgres, migs)
	readsView(t, db, "qv")
}

func checkPGViewKindTransition(t *testing.T, from, to migrate.View, wantUp, wantDown string) {
	t.Helper()
	db := testdb.Open(t, migrate.DialectPostgres)
	migs := genChain(t, db, migrate.DialectPostgres, viewPlan(from), viewPlan(to))
	if k := relkind(t, db, from.Name); k != wantUp {
		t.Fatalf("after transition relkind = %s, want %s", k, wantUp)
	}
	genDown(t, db, migrate.DialectPostgres, migs)
	if k := relkind(t, db, from.Name); k != wantDown {
		t.Fatalf("after rollback relkind = %s, want %s", k, wantDown)
	}
}

func TestPGViewKindChangeGenerated(t *testing.T) {
	plain := migrate.View{Name: "qk", Select: "SELECT id FROM qty", DependsOn: []string{"qty"}}
	mat := plain
	mat.Materialized = true
	checkPGViewKindTransition(t, plain, mat, "m", "v")
	checkPGViewKindTransition(t, mat, plain, "v", "m")
}

func TestPGViewKindChangeAtBoot(t *testing.T) {
	db := testdb.Open(t, migrate.DialectPostgres)
	plain := migrate.View{Name: "qb", Select: "SELECT id FROM qty", DependsOn: []string{"qty"}}
	mat := plain
	mat.Materialized = true
	dep := migrate.View{Name: "qbd", Select: "SELECT id FROM qb", DependsOn: []string{"qb"}}
	matDep := dep
	matDep.Materialized = true
	for i, p := range []migrate.Plan{viewPlan(plain, dep), viewPlan(mat, dep), viewPlan(plain, dep), viewPlan(mat, matDep)} {
		if err := migrate.AutoMigratePlanContext(context.Background(), db, p); err != nil {
			t.Fatalf("boot %d: %v", i+1, err)
		}
		want := "v"
		if i%2 == 1 {
			want = "m"
		}
		if k := relkind(t, db, "qb"); k != want {
			t.Fatalf("boot %d relkind = %s, want %s", i+1, k, want)
		}
		readsView(t, db, "qbd")
	}
}

func TestBootReplacesViewWhoseColumnsChanged(t *testing.T) {
	plan := func(sel string) migrate.Plan {
		return migrate.Plan{Views: []migrate.View{{Name: "rv1", Select: sel}, {Name: "rv2", Select: "SELECT id FROM rv1", DependsOn: []string{"rv1"}}}}
	}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		fkExec(t, db, "CREATE TABLE rvt (id TEXT PRIMARY KEY, a TEXT, b TEXT)", "INSERT INTO rvt VALUES ('1', 'x', 'yy')")
		for _, sel := range []string{
			"SELECT id, a, b FROM rvt",
			"SELECT id, b FROM rvt",
			"SELECT id, b AS bee FROM rvt",
			"SELECT id, length(b) AS bee FROM rvt",
			"SELECT id, length(b) AS bee, a FROM rvt",
			"SELECT id, length(b) AS bee, a FROM rvt  ",
		} {
			if err := migrate.AutoMigratePlanContext(context.Background(), db, plan(sel)); err != nil {
				t.Fatalf("boot %q: %v", sel, err)
			}
		}
		if bee := countRows(t, db, "SELECT bee FROM rv1"); bee != 2 {
			t.Fatalf("rv1.bee = %d, want 2", bee)
		}
		if n := countRows(t, db, "SELECT count(*) FROM rv2"); n != 1 {
			t.Fatalf("rv2 rows = %d, want 1", n)
		}
	})
}

func TestBootKeepsViewReadOutsideThePlan(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		if d != migrate.DialectPostgres {
			t.Skip("SQLite drops and creates every boot")
		}
		fkExec(t, db, "CREATE TABLE rvt (id TEXT PRIMARY KEY, a TEXT, b TEXT)")
		if err := migrate.AutoMigratePlanContext(context.Background(), db, migrate.Plan{Views: []migrate.View{{Name: "rv1", Select: "SELECT id, a FROM rvt"}}}); err != nil {
			t.Fatal(err)
		}
		fkExec(t, db, "CREATE VIEW hand AS SELECT a FROM rv1")
		if err := migrate.AutoMigratePlanContext(context.Background(), db, migrate.Plan{Views: []migrate.View{{Name: "rv1", Select: "SELECT id, b FROM rvt"}}}); err == nil || !strings.Contains(err.Error(), "cannot") {
			t.Fatalf("boot = %v, want Postgres refusal", err)
		}
		if n := countRows(t, db, "SELECT count(*) FROM hand"); n != 0 {
			t.Fatalf("hand rows = %d", n)
		}
	})
}

func removalViewPlans() (migrate.Plan, migrate.Plan) {
	old := migrate.Plan{Views: []migrate.View{
		{Name: "source_view", Select: "SELECT 17 AS n"},
		{Name: "consumer_view", Select: "SELECT n FROM source_view", DependsOn: []string{"source_view"}},
		{Name: "outer_view", Select: "SELECT n FROM consumer_view", DependsOn: []string{"consumer_view"}},
	}}
	next := migrate.Plan{Views: []migrate.View{
		{Name: "consumer_view", Select: "SELECT 23 AS n"},
		{Name: "outer_view", Select: "SELECT n FROM consumer_view", DependsOn: []string{"consumer_view"}},
	}}
	return old, next
}

func TestViewRemovalDropsDependentsFirst(t *testing.T) {
	old, next := removalViewPlans()
	for _, dialect := range []migrate.Dialect{migrate.DialectPostgres, migrate.DialectSQLite} {
		_, _, snapshot, err := migrate.GeneratePlan(old, migrate.SchemaSnapshot{}, dialect)
		if err != nil {
			t.Fatal(err)
		}
		up, down, _, err := migrate.GeneratePlan(next, snapshot, dialect)
		if err != nil {
			t.Fatal(err)
		}
		for _, dep := range []string{"consumer_view", "outer_view"} {
			if dd, ds := strings.Index(up, "DROP VIEW IF EXISTS "+dep), strings.Index(up, "DROP VIEW IF EXISTS source_view"); dd < 0 || ds < 0 || dd > ds {
				t.Errorf("%s drops source before %s:\n%s", dialect, dep, up)
			}
			if rd, rs := strings.Index(down, "VIEW "+dep+" AS"), strings.Index(down, "VIEW source_view AS"); rd < 0 || rs < 0 || rd < rs {
				t.Errorf("%s restores %s before source:\n%s", dialect, dep, down)
			}
		}
	}
}

func TestPGViewRemovalRollback(t *testing.T) {
	db := testdb.Open(t, migrate.DialectPostgres)
	old, next := removalViewPlans()
	genDown(t, db, migrate.DialectPostgres, genChain(t, db, migrate.DialectPostgres, old, next))
	readsView(t, db, "outer_view")
}

func TestChangedViewDropsBeforeColumn(t *testing.T) {
	plan := func(view string, fields ...schema.Field) migrate.Plan {
		ent := entity.Define("qty", entity.EntityConfig{
			Table: "qty", PrimaryKey: []string{"id"},
			Fields: append([]schema.Field{{Name: "id", Type: schema.String, Required: true}}, fields...),
		}.WithTimestamps(false))
		return migrate.Plan{Registry: fkReg{ent}, Views: []migrate.View{
			{Name: "qv", Select: view, DependsOn: []string{"qty"}},
			{Name: "qvv", Select: "SELECT id FROM qv", DependsOn: []string{"qv"}},
		}}
	}
	n, m, k := schema.Field{Name: "n", Type: schema.Int}, schema.Field{Name: "m", Type: schema.Int}, schema.Field{Name: "k", Type: schema.Int}
	for _, d := range []migrate.Dialect{migrate.DialectPostgres, migrate.DialectSQLite} {
		t.Run(string(d), func(t *testing.T) {
			db := testdb.Open(t, d)
			migs := genChain(t, db, d, plan("SELECT id, n, m FROM qty", n, m), plan("SELECT id, n, k FROM qty", n, k))
			readsView(t, db, "qv")
			readsView(t, db, "qvv")
			genDown(t, db, d, migs)
			readsView(t, db, "qv")
			readsView(t, db, "qvv")
		})
	}
}

func spelledViews(n string, materialized bool) migrate.Plan {
	return migrate.Plan{Views: []migrate.View{
		{Name: "active_orders", Select: "SELECT count(*) AS c FROM orders_enriched", DependsOn: []string{"Orders_Enriched"}},
		{Name: "orders_enriched", Select: "SELECT 1 AS " + n, Materialized: materialized},
	}}
}

func TestViewDependsOnIgnoresCase(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		genDown(t, db, d, genChain(t, db, d, spelledViews("a", false)))
		for _, p := range []migrate.Plan{spelledViews("a", true), spelledViews("a", true), spelledViews("b", false)} {
			if err := migrate.AutoMigratePlanContext(context.Background(), db, p); err != nil {
				t.Fatalf("boot: %v", err)
			}
			readsView(t, db, "active_orders")
		}
	})
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		genDown(t, db, d, genChain(t, db, d, spelledViews("a", false), spelledViews("b", false)))
		readsView(t, db, "active_orders")
	})
}

func TestRetypeKeepsDependentViewsParity(t *testing.T) {
	views := []migrate.View{
		{Name: "qty_v", Select: "SELECT id, n FROM qty", DependsOn: []string{"qty"}},
		{Name: "qty_vv", Select: "SELECT id, n FROM qty_v", DependsOn: []string{"qty_v"}},
	}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		genChain(t, db, d,
			migrate.Plan{Registry: fkReg{qtyEntity(schema.Field{Name: "n", Type: schema.String})}, Views: views},
			migrate.Plan{Registry: fkReg{qtyEntity(schema.Field{Name: "n", Type: schema.Int})}, Views: views},
		)
		fkExec(t, db, `INSERT INTO qty (id, n) VALUES ('r', 7)`)
		for _, v := range []string{"qty_v", "qty_vv"} {
			if n := countRows(t, db, `SELECT n FROM `+v+` WHERE id = 'r'`); n != 7 {
				t.Fatalf("%s n = %d, want 7", v, n)
			}
		}
	})
}

// A SQLite rebuild drops the table, and with foreign keys on that DROP runs a
// child's ON DELETE action. The snapshot cannot say a child holds no rows:
// boot creates tables it never records, and an Unmanaged entity is never
// recorded at all.
func TestRebuildKeepsUnrecordedChildRows(t *testing.T) {
	for _, c := range []childRowsCase{
		{name: "made at boot, cascade", rows: true, act: entity.OnDeleteCascade},
		{name: "made at boot, set null", rows: true, act: entity.OnDeleteSetNull},
		{name: "made at boot, empty", act: entity.OnDeleteCascade},
		{name: "made at boot, empty, keyword name", act: entity.OnDeleteCascade, child: "order"},
		{name: "made by hand, no entity", act: entity.OnDeleteCascade, undeclared: true},
		{name: "unmanaged, cascade", rows: true, act: entity.OnDeleteCascade, unmanaged: "CASCADE"},
		{name: "unmanaged, set null", rows: true, act: entity.OnDeleteSetNull, unmanaged: "SET NULL"},
		{name: "unmanaged, cascade only in its table", rows: true, unmanaged: "CASCADE"},
	} {
		t.Run(c.name, func(t *testing.T) {
			db, up1, up, err := c.generate(t)
			if c.unmanaged != "" && c.act != "" {
				if err == nil || !strings.Contains(err.Error(), "comments would delete or unlink their rows") {
					t.Fatalf("generate = %v, want a refusal that names comments; file:\n%s", err, up)
				}
				return
			}
			if err != nil {
				t.Fatalf("generate: %v", err)
			}
			c.checkRun(t, db, runGenerated(t, db, migrate.DialectSQLite, up1, up))
		})
	}
}

// The framework makes the pivot an Unmanaged entity declares, so an empty
// one that boot made is no hand-made table and does not stop the rebuild.
func TestRebuildPastUnmanagedEntitysPivot(t *testing.T) {
	const d = migrate.DialectSQLite
	posts := func(n schema.FieldType) *entity.Entity {
		return entity.Define("posts", childRowsConfig("posts", schema.Field{Name: "n", Type: n}))
	}
	cfg := childRowsConfig("labels")
	cfg.Unmanaged = true
	cfg.Relations = []entity.Relation{entity.ManyToMany("posts", "posts", "label_posts", "label_id", "post_id")}
	labels := entity.Define("labels", cfg)
	db := testdb.Open(t, d)
	up1, _, snap, err := migrate.GenerateMigration(fkReg{posts(schema.String)}, migrate.SchemaSnapshot{}, d)
	if err == nil {
		err = runGenerated(t, db, d, up1)
	}
	if err != nil {
		t.Fatal(err)
	}
	fkExec(t, db, "CREATE TABLE labels (id TEXT PRIMARY KEY NOT NULL)", "INSERT INTO posts (id, n) VALUES ('p1','1')")
	if err := migrate.AutoMigrate(db, fkReg{posts(schema.String), labels}); err != nil {
		t.Fatal(err)
	}
	up, _, _, err := migrate.GenerateMigration(fkReg{posts(schema.Int), labels}, snap, d)
	if err != nil {
		t.Fatal(err)
	}
	if ran := runGenerated(t, db, d, up1, up); ran != nil {
		t.Errorf("an empty pivot the framework made stopped the rebuild: %v", ran)
	}
}

type childRowsCase struct {
	name       string
	child      string // the child's table, comments when empty
	undeclared bool   // a second child, notes, that no entity declares, holds a row
	unmanaged  string // its ON DELETE action as SQL, for a table made by hand
	rows       bool
	act        entity.OnDeleteAction
}

func (c childRowsCase) table() string {
	if c.child != "" {
		return c.child
	}
	return "comments"
}

// generate makes posts from a generated file and comments outside any file,
// then generates the file that retypes posts.n.
func (c childRowsCase) generate(t *testing.T) (db *sql.DB, up1, up string, err error) {
	const d = migrate.DialectSQLite
	posts := func(n schema.FieldType) *entity.Entity {
		return entity.Define("posts", childRowsConfig("posts", schema.Field{Name: "n", Type: n}))
	}
	cfg := childRowsConfig(c.table(), schema.Field{Name: "post_id", Type: schema.String})
	cfg.Unmanaged = c.unmanaged != ""
	cfg.Relations = []entity.Relation{onDelete(entity.BelongsTo("post", "posts", "post_id"), c.act)}
	comments := entity.Define(c.table(), cfg)

	db = testdb.Open(t, d)
	up1, _, snap, err := migrate.GenerateMigration(fkReg{posts(schema.String)}, migrate.SchemaSnapshot{}, d)
	if err == nil {
		err = runGenerated(t, db, d, up1)
	}
	if err == nil && !cfg.Unmanaged {
		err = migrate.AutoMigrate(db, fkReg{posts(schema.String), comments})
	}
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Unmanaged {
		fkExec(t, db, "CREATE TABLE comments (id TEXT PRIMARY KEY, post_id TEXT REFERENCES posts(id) ON DELETE "+c.unmanaged+")")
	}
	fkExec(t, db, "INSERT INTO posts (id, n) VALUES ('p1','1')")
	if c.undeclared {
		fkExec(t, db, "CREATE TABLE notes (id TEXT PRIMARY KEY, post_id TEXT REFERENCES posts(id) ON DELETE CASCADE)",
			"INSERT INTO notes (id, post_id) VALUES ('n1','p1')")
	}
	if c.rows {
		fkExec(t, db, "INSERT INTO comments (id, post_id) VALUES ('c1','p1'),('c2','p1')")
	}
	up, _, _, err = migrate.GenerateMigration(fkReg{posts(schema.Int), comments}, snap, d)
	return db, up1, up, err
}

// handMade is the table with rows that no file made, if the case has one.
func (c childRowsCase) handMade() string {
	switch {
	case c.undeclared:
		return "notes"
	case c.unmanaged != "":
		return "comments"
	}
	return ""
}

// checkRun fails unless the file stopped and changed nothing over a child
// with rows, or retyped posts.n over an empty one.
func (c childRowsCase) checkRun(t *testing.T, db *sql.DB, ran error) {
	t.Helper()
	var linked int
	var typ string
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM "`+c.table()+`" WHERE post_id = 'p1'), (SELECT type FROM pragma_table_info('posts') WHERE name = 'n')`).Scan(&linked, &typ); err != nil {
		t.Fatal(err)
	}
	if hand := c.handMade(); hand != "" {
		if ran == nil || !strings.Contains(ran.Error(), "a table the migrations did not make") || typ != "TEXT" || countRows(t, db, "SELECT count(*) FROM "+hand) == 0 {
			t.Errorf("run = %v, posts.n is %s; want the file to stop over %s and change nothing", ran, typ, hand)
		}
		return
	}
	if !c.rows {
		if ran != nil || typ != "INTEGER" {
			t.Fatalf("empty child: run = %v, posts.n is %s", ran, typ)
		}
		return
	}
	if ran == nil || !strings.Contains(ran.Error(), "comments already holds rows") {
		t.Errorf("run = %v, want the file to stop and name comments", ran)
	}
	if linked != 2 || typ != "TEXT" {
		t.Errorf("%d comments still linked, posts.n is %s; want 2 and TEXT, nothing applied", linked, typ)
	}
}

func runGenerated(t *testing.T, db *sql.DB, d migrate.Dialect, ups ...string) error {
	t.Helper()
	m := coremig.New(db, coremig.WithDialect(d))
	for i, up := range ups {
		if err := m.Register(coremig.Migration{Version: uint64(i + 1), Name: "m", Up: up}); err != nil {
			t.Fatal(err)
		}
	}
	return m.Up(context.Background())
}

func childRowsConfig(table string, more ...schema.Field) entity.EntityConfig {
	return entity.EntityConfig{Table: table, PrimaryKey: []string{"id"},
		Fields: append([]schema.Field{{Name: "id", Type: schema.String, Required: true}}, more...)}.WithTimestamps(false)
}

// ApplySchemaDiff rebuilds a SQLite table for a type change. The rebuild
// drops every index of the old table, and it has no file to add one back to.
func TestLiveRebuildKeepsHandMadeIndex(t *testing.T) {
	// In the named schema, main holds a table and an index of the same names
	// over another column, which the lookup must not read instead.
	for table, master := range map[string]string{"posts": "sqlite_master", "aux.posts": "aux.sqlite_master"} {
		t.Run(table, func(t *testing.T) { rebuildKeepsHandIndexes(t, table, master) })
	}
}

func rebuildKeepsHandIndexes(t *testing.T, table, master string) {
	db := testdb.Open(t, migrate.DialectSQLite)
	if table != "posts" {
		fkExec(t, db, "ATTACH DATABASE ':memory:' AS aux",
			"CREATE TABLE posts (id TEXT PRIMARY KEY NOT NULL, gone TEXT)", "CREATE INDEX hand_email ON posts(gone)")
	}
	fkExec(t, db, "CREATE TABLE "+table+" (id TEXT PRIMARY KEY NOT NULL, n TEXT, email TEXT, gone TEXT)",
		"CREATE UNIQUE INDEX "+strings.Replace(table, "posts", "hand_email", 1)+" ON posts(email)",
		"CREATE INDEX "+strings.Replace(table, "posts", "hand_lower", 1)+" ON posts(lower(email))",
		"CREATE INDEX "+strings.Replace(table, "posts", "hand_gone", 1)+" ON posts(gone)",
		"CREATE INDEX "+strings.Replace(table, "posts", "hand_gone_lower", 1)+" ON posts(lower(gone))",
		"CREATE INDEX "+strings.Replace(table, "posts", "hand_gone_where", 1)+" ON posts(email) WHERE gone IS NOT NULL",
		"CREATE INDEX "+strings.Replace(table, "posts", "hand_gone_where_line", 1)+" ON posts(email)\nWHERE(gone IS NOT NULL)",
		"INSERT INTO "+table+" (id, n, email) VALUES ('1','1','a')")
	reg := fkReg{entity.Define("posts", childRowsConfig(table,
		schema.Field{Name: "n", Type: schema.Int}, schema.Field{Name: "email", Type: schema.String}))}
	changes, err := migrate.DiffSchema(t.Context(), db, reg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrate.ApplySchemaDiffWithOptions(t.Context(), db, changes, migrate.ApplyOptions{AllowDestructive: true}); err != nil {
		t.Fatal(err)
	}
	var left string
	if err := db.QueryRow("SELECT coalesce(group_concat(name), '') FROM (SELECT name FROM " + master + " WHERE type = 'index' AND name LIKE 'hand_%' ORDER BY name)").Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != "hand_email,hand_lower" {
		t.Errorf("hand-made indexes after the rebuild = %q, want hand_email,hand_lower (the others read the dropped column)", left)
	}
	if _, err := db.Exec("INSERT INTO " + table + " (id, n, email) VALUES ('2', 2, 'a')"); err == nil {
		t.Error("a second row took an email the hand-made unique index covers")
	}
}

// The unique index of a column that was Unique keeps the column's old name
// when one step renames the column and stops declaring it Unique.
func TestLiveRebuildDropsTheUniqueIndexOfARenamedColumn(t *testing.T) {
	for _, unique := range []bool{false, true} {
		db := testdb.Open(t, migrate.DialectSQLite)
		fkExec(t, db, "CREATE TABLE posts (id TEXT PRIMARY KEY NOT NULL, title TEXT)",
			"CREATE UNIQUE INDEX "+entity.UniqueKeyName("posts", "title")+" ON posts(title)",
			"CREATE UNIQUE INDEX hand_title ON posts(title, id)")
		cfg := childRowsConfig("posts", schema.Field{Name: "head", Type: schema.Int, Unique: unique})
		cfg.Renames = map[string]string{"title": "head"}
		changes, err := migrate.DiffSchema(t.Context(), db, fkReg{entity.Define("posts", cfg)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := migrate.ApplySchemaDiffWithOptions(t.Context(), db, changes, migrate.ApplyOptions{AllowDestructive: true}); err != nil {
			t.Fatal(err)
		}
		var left string
		if err := db.QueryRow("SELECT coalesce(group_concat(name), '') FROM (SELECT name FROM sqlite_master WHERE type = 'index' AND sql IS NOT NULL AND tbl_name = 'posts' ORDER BY name)").Scan(&left); err != nil {
			t.Fatal(err)
		}
		_, err = db.Exec("INSERT INTO posts (id, head) VALUES ('1', 7), ('2', 7)")
		if left != "hand_title" || (err != nil) != unique {
			t.Errorf("unique %v: indexes made by CREATE INDEX = %q, want hand_title alone; two rows with one head: %v", unique, left, err)
		}
	}
}
