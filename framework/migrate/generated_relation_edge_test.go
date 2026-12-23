package migrate_test

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

var bothDialects = []migrate.Dialect{migrate.DialectSQLite, migrate.DialectPostgres}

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

// generated is the file that takes from to to.
func generated(t *testing.T, d migrate.Dialect, from, to fkReg) string {
	t.Helper()
	up, _, _, err := migrate.GenerateMigration(to, migrate.SnapshotFromRegistry(from, d), d)
	if err != nil {
		t.Fatalf("%s: %v", d, err)
	}
	return up
}

// A reference names a table without its schema, in SQLite's catalog always.
func TestSpellingOfAParentIsNoRelationChange(t *testing.T) {
	posts, linked := codeEntity("posts", "id"), linkEntity("replies", "post_id", true)
	external := *posts
	external.Config.Unmanaged = true
	tags := entity.Define("tags", keyedOn("tags", "id"))
	reg := func(prefix string) fkReg {
		tagged := relatedTo(codeEntity("notes", "id"), entity.ManyToMany("tags", "tags", "note_tags", "note_id", "tag_id"))
		return fkReg{onTable(posts, prefix+"posts"), linked, onTable(tags, prefix+"tags"), tagged}
	}
	for d, schema := range map[migrate.Dialect]string{migrate.DialectSQLite: "main.", migrate.DialectPostgres: "public."} {
		for name, up := range map[string]string{
			"qualified": generated(t, d, reg(""), reg(schema)),
			"bare":      generated(t, d, reg(schema), reg("")),
		} {
			if up != "" {
				t.Errorf("%s: %s generates:\n%s", d, name, up)
			}
		}
	}

	for d, table := range map[migrate.Dialect]string{migrate.DialectSQLite: "main.posts", migrate.DialectPostgres: "public.posts"} {
		if up := generated(t, d, fkReg{&external, linked}, fkReg{onTable(&external, table), linked}); up != "" {
			t.Errorf("%s: another spelling of an unmanaged parent generates:\n%s", d, up)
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
		t.Errorf("a table of one name in two databases generates:\n%s", up)
	}
	if err := migrate.AutoMigrate(db, attached); err != nil {
		t.Fatal(err)
	}
	noDifference(t, db, attached)
}

// Where a relation, or the default of its column, is spelled in another way
// than the generator's, the foreign key was left out or could not be added.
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
			t.Errorf("%s: foreign keys = %q", sqlType, got)
		}
		if up := migs[1].Up; strings.Contains(up, "CREATE TABLE") != rebuilt {
			t.Errorf("%s: rebuilt = %v, want %v:\n%s", sqlType, !rebuilt, rebuilt, up)
		}
	}
}

// A database can hold the foreign key a file adds: boot made it, or an older
// release removed the relation and left the key.
func TestGeneratedRelationTakesThePlaceOfAKey(t *testing.T) {
	const d = migrate.DialectPostgres
	posts, bare := codeEntity("posts", "id"), linkEntity("replies", "post_id", false)
	linked := linkEntity("replies", "post_id", true)
	cascade := relatedTo(linked, onDelete(linked.Config.Relations[0], entity.OnDeleteCascade))
	articles := linkEntity("articles", "post_id", true)
	best := withFields(posts, schema.Field{Name: "best_id", Type: schema.String})
	closed := relatedTo(best, entity.BelongsTo("best", "articles", "best_id"))
	for name, c := range map[string]struct {
		want                  string
		booted, before, after fkReg
	}{
		"boot made it":       {"replies FOREIGN KEY (post_id) REFERENCES posts(id) ON DELETE CASCADE", fkReg{posts, cascade}, fkReg{posts, bare}, fkReg{posts, cascade}},
		"it was left behind": {"replies FOREIGN KEY (post_id) REFERENCES posts(id) ON DELETE CASCADE", fkReg{posts, linked}, fkReg{posts, bare}, fkReg{posts, cascade}},
		"boot closed a circle": {"articles FOREIGN KEY (post_id) REFERENCES posts(id)\nposts FOREIGN KEY (best_id) REFERENCES articles(id)",
			fkReg{closed, articles}, fkReg{best, articles}, fkReg{closed, articles}},
	} {
		db := testdb.Open(t, d)
		if err := migrate.AutoMigrate(db, c.booted); err != nil {
			t.Fatal(err)
		}
		fkExec(t, db, generated(t, d, c.before, c.after))
		if got := keyDefs(t, db, d); got != c.want {
			t.Errorf("%s: foreign keys:\n%s\nwant:\n%s", name, got, c.want)
		}
	}
}

// A snapshot from before keys were recorded generates no key change, so the
// foreign keys onto that key stay as they are too.
func TestOldSnapshotLeavesKeysAlone(t *testing.T) {
	linked, other := linkEntity("replies", "post_id", true), entity.Define("tags", keyedOn("tags", "id"))
	posts, coded := codeEntity("posts", "id"), codeEntity("posts", "code")
	for _, d := range bothDialects {
		prev := migrate.SnapshotFromRegistry(fkReg{posts, other, linked}, d)
		prev.PrimaryKeys = nil
		for _, same := range []*entity.Entity{posts, coded} {
			if up, _, _, err := migrate.GenerateMigration(fkReg{same, other, linked}, prev, d); err != nil || up != "" {
				t.Errorf("%s: keyed on %v: %q, %v; want nothing", d, same.KeyColumns(), up, err)
			}
		}
		up, _, _, err := migrate.GenerateMigration(fkReg{coded, other, relatedTo(linked, entity.BelongsTo("post", "tags", "post_id"))}, prev, d)
		if err != nil || !strings.Contains(up, "REFERENCES tags(id)") {
			t.Errorf("%s: another parent: %q, %v", d, up, err)
		}
	}
}

// A rebuild was refused for a foreign key that no row can hold when the old
// table goes: its own, which the copy lacks, and one of a table the same file
// creates.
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
				t.Errorf("rows after the rebuild = %q, %v", rows, err)
			}
			if name == "its own cascade" || name == "its own set null" {
				var kept int
				if err := db.QueryRow("SELECT count(*) FROM posts WHERE post_id = 'a'").Scan(&kept); err != nil || kept != 2 {
					t.Errorf("%d rows kept their post_id, %v", kept, err)
				}
			}
		})
	}
}

// SQLite checks RESTRICT at once, for the rows of the table that goes too.
func TestRebuildUnderItsOwnRestrictIsRefused(t *testing.T) {
	ent := linkEntity("posts", "post_id", true)
	before := fkReg{relatedTo(ent, onDelete(ent.Config.Relations[0], entity.OnDeleteRestrict))}
	up, _, _, err := migrate.GenerateMigration(fkReg{relatedTo(ent)}, migrate.SnapshotFromRegistry(before, migrate.DialectSQLite), migrate.DialectSQLite)
	if err == nil || !strings.Contains(err.Error(), "foreign keys in posts") {
		t.Errorf("up = %q, %v; want a refusal that names posts", up, err)
	}
}

// The pivot takes over a join table that never had foreign keys, which boot
// refuses too.
func TestPivotOverATableWithoutKeysRefused(t *testing.T) {
	tags, posts := entity.Define("tags", keyedOn("tags", "id")), codeEntity("posts", "id")
	join := entity.Define("post_tags", entity.EntityConfig{Table: "post_tags", PrimaryKey: []string{"post_id", "tag_id"}, Fields: []schema.Field{
		{Name: "post_id", Type: schema.String, Required: true}, {Name: "tag_id", Type: schema.String, Required: true},
	}}.WithTimestamps(false))
	tagged := relatedTo(posts, entity.ManyToMany("tags", "tags", "post_tags", "post_id", "tag_id"))
	for _, d := range bothDialects {
		up, _, _, err := migrate.GenerateMigration(fkReg{tags, tagged}, migrate.SnapshotFromRegistry(fkReg{tags, posts, join}, d), d)
		if err == nil || !strings.Contains(err.Error(), `pivot table "post_tags"`) {
			t.Errorf("%s: up = %q, %v; want the pivot refused", d, up, err)
		}
	}
}

// A quoted mixed-case column is not the entity's, though it folds to its name.
func TestFileLeavesAQuotedColumnItsKey(t *testing.T) {
	const d = migrate.DialectPostgres
	db, posts := testdb.Open(t, d), codeEntity("posts", "id")
	from := migrate.Plan{Registry: fkReg{posts, linkEntity("replies", "post_id", false)}}
	to := migrate.Plan{Registry: fkReg{posts, linkEntity("replies", "post_id", true)}}
	genChain(t, db, d, from)
	fkExec(t, db, `ALTER TABLE replies ADD COLUMN "Post_ID" TEXT REFERENCES posts (id)`)
	genChain(t, db, d, from, to)
	const both = `replies FOREIGN KEY ("Post_ID") REFERENCES posts(id)` + "\nreplies FOREIGN KEY (post_id) REFERENCES posts(id)"
	if got := keyDefs(t, db, d); got != both {
		t.Errorf("foreign keys:\n%s\nwant:\n%s", got, both)
	}
}

// What a key change of the parent meets in the same file: the table's own
// foreign key under a new column name, and one of a table that goes.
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

// What stays out of the comparison, or has to be in it, beside the plain cases.
func TestGeneratedRelationSkipsWhatStays(t *testing.T) {
	posts, linked := codeEntity("posts", "id"), linkEntity("replies", "post_id", true)
	external := relatedTo(linked, linked.Config.Relations...)
	external.Config.Unmanaged = true
	renamed := ownedBy(linkEntity("replies", "owner_id", false), "owner_id")
	renamed.Config.Renames = map[string]string{"post_id": "owner_id"}
	retyped := func(ft schema.FieldType) *entity.Entity {
		return entity.Define("first", keyedOn("first", "id", schema.Field{Name: "n", Type: ft}))
	}
	last := func(linked bool) *entity.Entity {
		ent := linkEntity("last", "first_id", false)
		if linked {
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
		up := generated(t, c.d, c.from, c.to)
		if !strings.Contains(up, c.want) || strings.Contains(up, c.avoid) {
			t.Errorf("%s: want %q and no %q in:\n%s", name, c.want, c.avoid, up)
		}
	}
}
