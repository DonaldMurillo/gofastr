package migrate_test

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

var (
	uxCode   = entity.Index{Name: "ux_code", Columns: []string{"code"}, Unique: true}
	longLink = "post_" + strings.Repeat("reference_", 7) + "id"
)

// codeEntity is a table with an id and a code, keyed on key.
func codeEntity(table, key string, idx ...entity.Index) *entity.Entity {
	cfg := keyedOn(table, "id", schema.Field{Name: "code", Type: schema.String, Required: true})
	cfg.PrimaryKey, cfg.Indices = []string{key}, idx
	return entity.Define(table, cfg)
}

// linkEntity is a table holding col, which references posts when linked.
func linkEntity(table, col string, linked bool) *entity.Entity {
	cfg := keyedOn(table, "id", schema.Field{Name: col, Type: schema.String})
	if linked {
		cfg.Relations = []entity.Relation{entity.BelongsTo("post", "posts", col)}
	}
	return entity.Define(table, cfg)
}

// keyDefs is every foreign key of the test's schema, one a line.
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
	if err := db.QueryRow(q).Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// checkKeptKeys applies steps, wants the last one to leave the foreign keys
// want, and its Down, when it has one, to bring back those it found.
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
		t.Errorf("foreign keys after the Up:\n%s\nwant:\n%s", got, want)
	}
	if migs[len(migs)-1].Down == "" {
		return
	}
	genDown(t, db, d, migs)
	if got := keyDefs(t, db, d); got != before {
		t.Errorf("foreign keys after the Down:\n%s\nwant:\n%s", got, before)
	}
}

func keyedOn(table, key string, more ...schema.Field) entity.EntityConfig {
	return entity.EntityConfig{
		Table:      table,
		Fields:     append([]schema.Field{{Name: key, Type: schema.String, Required: true}}, more...),
		PrimaryKey: []string{key},
	}.WithTimestamps(false)
}

// relatedTo is ent with relations and nothing else changed.
func relatedTo(ent *entity.Entity, relations ...entity.Relation) *entity.Entity {
	out := *ent
	out.Config.Relations = relations
	return &out
}

func onDelete(rel entity.Relation, action entity.OnDeleteAction) entity.Relation {
	rel.OnDelete = action
	return rel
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
			if up, _, _, err := migrate.GeneratePlan(last, migrate.SnapshotFromPlan(last, d), d); err != nil || up != "" {
				t.Errorf("generating the same plan again = %q, %v; want nothing", up, err)
			}
		})
	}
}

// A relation that changed on a table that already exists changed the index
// in the generated file but never the foreign key, and the snapshot counted
// it as done.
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
		return migrate.Table{Name: "notes", ForeignKeys: fks, Columns: []migrate.Column{
			{Name: "id", Type: schema.String, PrimaryKey: true}, {Name: "post_id", Type: schema.String},
		}}.ToEntity()
	}
	cases := map[string]relationCase{
		"added":                 {onPosts, []fkReg{{posts, bare}, {posts, linked}}},
		"removed":               {"", []fkReg{{posts, linked}, {posts, bare}}},
		"added with its column": {onPosts, []fkReg{{posts, entity.Define("replies", keyedOn("replies", "id"))}, {posts, linked}}},
		"removed with its column": {"", []fkReg{{posts, linked},
			{posts, entity.Define("replies", keyedOn("replies", "id"))}}},
		"added with its parent": {onPosts, []fkReg{{bare}, {posts, linked}}},
		"new parent": {"replies FOREIGN KEY (post_id) REFERENCES articles(id)", []fkReg{{posts, articles, linked},
			{posts, articles, relatedTo(bare, entity.BelongsTo("post", "articles", "post_id"))}}},
		"new action": {onPosts + " ON DELETE CASCADE", []fkReg{{posts, linked},
			{posts, relatedTo(bare, onDelete(post, entity.OnDeleteCascade))}}},
		"added with a rename":   {"replies FOREIGN KEY (link) REFERENCES posts(id)", []fkReg{{posts, bare}, {posts, renamed}}},
		"removed with a rename": {"", []fkReg{{posts, linked}, {posts, relatedTo(renamed)}}},
		"added to a raw table": {"notes FOREIGN KEY (post_id) REFERENCES posts(id)", []fkReg{{posts, raw()},
			{posts, raw(migrate.ForeignKey{Columns: []string{"post_id"}, RefTable: "posts"})}}},
		"composite pairs swap": {"links FOREIGN KEY (y, x) REFERENCES pairs(a, b)", []fkReg{{pair, paired("x", "y")},
			{pair, paired("y", "x")}}},
		"added with a column that has a default": {onPosts, []fkReg{{posts, entity.Define("replies", keyedOn("replies", "id"))},
			{posts, relatedTo(entity.Define("replies", keyedOn("replies", "id", schema.Field{Name: "post_id", Type: schema.String, Default: "p"})), post)}}},
		"removed, then the parent goes": {"", []fkReg{{posts, linked}, {posts, bare}, {bare}}},
	}
	tags := entity.Define("tags", keyedOn("tags", "id"))
	tagged := func(posts *entity.Entity) *entity.Entity {
		return relatedTo(posts, entity.ManyToMany("tags", "tags", "post_tags", "post_id", "tag_id"))
	}
	cases["the key a pivot references is renamed"] = relationCase{"post_tags FOREIGN KEY (post_id) REFERENCES posts(slug) ON DELETE CASCADE\n" +
		"post_tags FOREIGN KEY (tag_id) REFERENCES tags(id) ON DELETE CASCADE", []fkReg{{tagged(posts), tags}, {tagged(slugged), tags}}}
	checkRelations(t, migrate.DialectSQLite, cases)
	cases["added as the parent's key is renamed"] = relationCase{"replies FOREIGN KEY (post_id) REFERENCES posts(slug)", []fkReg{{posts, bare}, {slugged, linked}}}
	cases["removed as the parent's key is renamed"] = relationCase{"", []fkReg{{posts, linked}, {slugged, bare}}}
	checkRelations(t, migrate.DialectPostgres, cases)
}

// Only the relation's own foreign key goes: another one on its column, onto
// another table, was added by hand.
func TestGeneratedRelationLeavesAHandAddedKey(t *testing.T) {
	const d = migrate.DialectPostgres
	db := testdb.Open(t, d)
	posts, articles := codeEntity("posts", "id"), codeEntity("articles", "id")
	before := migrate.Plan{Registry: fkReg{posts, articles, linkEntity("replies", "post_id", true)}}
	genChain(t, db, d, before)
	fkExec(t, db, "ALTER TABLE replies ADD FOREIGN KEY (post_id) REFERENCES articles(id)")
	genChain(t, db, d, before, migrate.Plan{Registry: fkReg{posts, articles, linkEntity("replies", "post_id", false)}})
	if got, want := keyDefs(t, db, d), "replies FOREIGN KEY (post_id) REFERENCES articles(id)"; got != want {
		t.Errorf("foreign keys = %q, want %q", got, want)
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

// A table that stays gave up its relation in the file that changes the
// parent's key. Only the tables that still declare a relation let go of the
// old key, so Postgres refused to drop it (2BP01).
func TestKeyChangeReleasesRemovedRelation(t *testing.T) {
	self := func(key string, linked bool) *entity.Entity {
		ent := codeEntity("posts", key)
		ent.Config.Fields = append(ent.Config.Fields, schema.Field{Name: "up_id", Type: schema.String})
		if linked {
			ent.Config.Relations = []entity.Relation{entity.BelongsTo("up", "posts", "up_id")}
		}
		return ent
	}
	cases := map[string]struct{ child, after *entity.Entity }{
		"relation removed, table before the parent": {linkEntity("comments", "post_id", true), linkEntity("comments", "post_id", false)},
		"relation removed, table after the parent":  {linkEntity("replies", "post_id", true), linkEntity("replies", "post_id", false)},
		"column removed":        {linkEntity("replies", "post_id", true), entity.Define("replies", keyedOn("replies", "id"))},
		"name cut by Postgres":  {linkEntity("replies", longLink, true), linkEntity("replies", longLink, false)},
		"relation names itself": {},
	}
	for name, c := range cases {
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

// checkDiffed is checkKeptKeys of DiffSchema's changes on Postgres.
func checkDiffed(t *testing.T, want string, steps []fkReg) {
	t.Helper()
	db := testdb.Open(t, migrate.DialectPostgres)
	if err := migrate.AutoMigrate(db, steps[0]); err != nil {
		t.Fatal(err)
	}
	fkApply(t, db, mustDiff(t, db, steps[1]))
	if got := keyDefs(t, db, migrate.DialectPostgres); got != want {
		t.Errorf("foreign keys after DiffSchema:\n%s\nwant:\n%s", got, want)
	}
	noDifference(t, db, steps[1])
}

// The key change adds foreign keys under names that one about to go can still
// have, and the drop by that name took the new one.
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
		"into a circle": {"posts FOREIGN KEY (x_id) REFERENCES replies(code)\nreplies FOREIGN KEY (post_id) REFERENCES posts(id)",
			[]fkReg{{tags, posts("tags"), replies("id", "posts")}, {tags, posts("replies"), replies("code", "posts")}}},
		"away from the key":                   {"replies FOREIGN KEY (post_id) REFERENCES tags(id)", []fkReg{{tags, codeEntity("posts", "id"), replies("id", "posts")}, {tags, codeEntity("posts", "code"), replies("id", "tags")}}},
		"gone, from a column with a new name": {"", []fkReg{{to(self("id", "up_id"), "posts", "up_id")}, {self("code", "parent_id")}}},
	}
	checkRelations(t, migrate.DialectPostgres, cases)
	for name, c := range cases {
		t.Run("DiffSchema "+name, func(t *testing.T) { checkDiffed(t, c.want, c.steps) })
	}
}

// A relation that closes a circle with a table the file creates needs that
// table: Postgres adds the foreign key last, and SQLite creates the table
// before it copies rows that reference it.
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
	for _, d := range []migrate.Dialect{migrate.DialectSQLite, migrate.DialectPostgres} {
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
				t.Error("a post took the key of an article that is not there")
			}
		})
	}
}

// Dropping the old copy of posts deletes from the new table too, for which
// SQLite looks for every table that one references, and that those do.
func TestTablesOfACircleComeBeforeItsRebuild(t *testing.T) {
	text := func(name string) schema.Field { return schema.Field{Name: name, Type: schema.String} }
	posts := entity.Define("posts", keyedOn("posts", "id", text("best_id")))
	writers := relatedTo(entity.Define("writers", keyedOn("writers", "id", text("team_id"))),
		onDelete(entity.BelongsTo("team", "zteams", "team_id"), entity.OnDeleteCascade))
	teams := relatedTo(entity.Define("zteams", keyedOn("zteams", "id", text("lead_id"))), entity.BelongsTo("lead", "writers", "lead_id"))
	for _, d := range bothDialects {
		for _, name := range []string{"articles", "replies"} { // before and after posts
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

// The key is renamed before any row is copied into a table that references
// it, also when the renamed table is in a circle with that one.
func TestKeyRenamedAsACircleCloses(t *testing.T) {
	for _, d := range bothDialects {
		for _, name := range []string{"articles", "replies"} { // before and after posts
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

// An older snapshot records no CREATE TABLE, so its foreign keys are unknown,
// and NO ACTION is what a relation with no action has.
func TestSameRelationGeneratesNothing(t *testing.T) {
	posts, linked := codeEntity("posts", "id"), linkEntity("replies", "post_id", true)
	spelled := relatedTo(linked, onDelete(linked.Config.Relations[0], entity.OnDeleteNoAction))
	for _, d := range []migrate.Dialect{migrate.DialectSQLite, migrate.DialectPostgres} {
		for _, prev := range []migrate.SchemaSnapshot{migrate.SnapshotFromRegistry(fkReg{posts, spelled}, d), {
			Tables:  migrate.SnapshotFromRegistry(fkReg{posts, linked}, d).Tables,
			Indices: migrate.SnapshotFromRegistry(fkReg{posts, linked}, d).Indices,
		}} {
			if up, _, _, err := migrate.GenerateMigration(fkReg{posts, linked}, prev, d); err != nil || up != "" {
				t.Errorf("%s: up = %q, %v; want nothing", d, up, err)
			}
		}
	}
}

// SQLite writes a changed relation as a table rebuild. The rows survive it,
// and it is refused where the DROP fails once rows are linked, which was
// missed for the table's own rows and for a table rebuilt before it.
func TestGeneratedRelationRebuildsWithRows(t *testing.T) {
	const d = migrate.DialectSQLite
	posts, bare, linked := codeEntity("posts", "id"), linkEntity("replies", "post_id", false), linkEntity("replies", "post_id", true)
	db := testdb.Open(t, d)
	up1, _, snap, err := migrate.GenerateMigration(fkReg{posts, bare}, migrate.SchemaSnapshot{}, d)
	if err != nil {
		t.Fatal(err)
	}
	fkExec(t, db, up1, "INSERT INTO posts (id, code) VALUES ('p', 'c')", "INSERT INTO replies (id, post_id) VALUES ('r', 'p')")
	up2, down, _, err := migrate.GenerateMigration(fkReg{posts, linked}, snap, d)
	if err != nil || down != "" {
		t.Fatalf("down = %q, %v; want a rebuild with no Down", down, err)
	}
	fkExec(t, db, up2)
	if _, err := db.Exec("DELETE FROM posts"); err == nil {
		t.Error("the post went although a reply names it: the reply or its foreign key is gone")
	}

	db = testdb.Open(t, d)
	plain, defaulted := linkEntity("replies", "note", false), linkEntity("replies", "note", false)
	defaulted.Config.Fields = append(defaulted.Config.Fields, schema.Field{Name: "post_id", Type: schema.String, Default: "p"})
	before, after := migrate.Plan{Registry: fkReg{posts, plain}}, migrate.Plan{Registry: fkReg{posts, relatedTo(defaulted, linked.Config.Relations...)}}
	genChain(t, db, d, before)
	fkExec(t, db, "INSERT INTO posts (id, code) VALUES ('p', 'c')", "INSERT INTO replies (id) VALUES ('r')")
	genChain(t, db, d, before, after)
	if _, err := db.Exec("DELETE FROM posts"); err == nil {
		t.Error("the post went although the default of a new column names it")
	}

	self := func(n schema.FieldType, linked bool) *entity.Entity {
		ent := linkEntity("posts", "up_id", linked)
		ent.Config.Fields = append(ent.Config.Fields, schema.Field{Name: "n", Type: n})
		return ent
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
		up, _, _, err := migrate.GenerateMigration(steps[1], migrate.SnapshotFromRegistry(steps[0], d), d)
		if err == nil || !strings.Contains(err.Error(), "cannot generate this SQLite table rebuild") {
			t.Errorf("%s: err = %v, want a refusal of:\n%s", name, err, up)
		}
	}
}

func TestGeneratedRelationOntoAnotherSchema(t *testing.T) {
	const d = migrate.DialectPostgres
	db := testdb.Open(t, d)
	var home string
	if err := db.QueryRow("SELECT current_schema()").Scan(&home); err != nil {
		t.Fatal(err)
	}
	other := home[:min(len(home), 59)] + "_b"
	fkExec(t, db, "CREATE SCHEMA "+other)
	t.Cleanup(func() { fkExec(t, db, "DROP TABLE IF EXISTS replies", "DROP SCHEMA "+other+" CASCADE") })
	posts, archive, bare, linked := codeEntity("posts", "id"), codeEntity("z_archive", "id"), linkEntity("replies", "post_id", false), linkEntity("replies", "post_id", true)
	archive.Config.Table = other + ".posts"
	moved := relatedTo(bare, entity.BelongsTo("post", "z_archive", "post_id"))
	plans := make([]migrate.Plan, 0, 6)
	for _, child := range []*entity.Entity{linked, moved, bare, moved, linked} {
		plans = append(plans, migrate.Plan{Registry: fkReg{posts, archive, child}})
		migs := genChain(t, db, d, plans...)
		got, want := keyDefs(t, db, d), ""
		if len(child.Config.Relations) > 0 {
			want = "replies FOREIGN KEY (post_id) REFERENCES " + map[string]string{"posts": "posts", "z_archive": other + ".posts"}[child.Config.Relations[0].Entity] + "(id)"
		}
		if got != want {
			t.Errorf("foreign keys = %q, want %q", got, want)
		}
		if len(plans) == 3 {
			genDown(t, db, d, migs)
			if got := keyDefs(t, db, d); got != "replies FOREIGN KEY (post_id) REFERENCES "+other+".posts(id)" {
				t.Errorf("foreign keys after the Down = %q", got)
			}
			genChain(t, db, d, plans...)
		}
	}
}

// An older build recorded a foreign key on the owner column. Boot names it
// and migrate repair takes it out, so on SQLite it must not ask for a
// rebuild, which is refused when another table references this one.
func TestRecordedOwnerKeyIsLeftToRepair(t *testing.T) {
	const d = migrate.DialectSQLite
	posts, linked := codeEntity("posts", "id"), linkEntity("replies", "post_id", true)
	likes := relatedTo(linkEntity("likes", "reply_id", false), entity.BelongsTo("reply", "replies", "reply_id"))
	owned := relatedTo(linked, linked.Config.Relations...)
	owned.Config.Scope = &entity.ScopeConfig{OwnerField: "post_id"}
	up, _, _, err := migrate.GenerateMigration(fkReg{posts, owned, likes}, migrate.SnapshotFromRegistry(fkReg{posts, linked, likes}, d), d)
	if err != nil || strings.Contains(up, "CREATE TABLE") {
		t.Errorf("up = %q, %v; want no rebuild", up, err)
	}
}

// Boot refuses a generated pivot whose foreign keys drifted from its
// relation. The generator counted a pivot pointed at another table as done.
func TestRepointedPivotRefused(t *testing.T) {
	tags, labels := entity.Define("tags", keyedOn("tags", "id")), entity.Define("labels", keyedOn("labels", "id"))
	tagged := func(target string) fkReg {
		return fkReg{tags, labels, relatedTo(codeEntity("posts", "id"), entity.ManyToMany("tags", target, "post_tags", "post_id", "tag_id"))}
	}
	for _, d := range []migrate.Dialect{migrate.DialectSQLite, migrate.DialectPostgres} {
		up, _, _, err := migrate.GenerateMigration(tagged("labels"), migrate.SnapshotFromRegistry(tagged("tags"), d), d)
		if err == nil || !strings.Contains(err.Error(), `pivot table "post_tags"`) {
			t.Errorf("%s: up = %q, %v; want the pivot refused", d, up, err)
		}
	}
}
