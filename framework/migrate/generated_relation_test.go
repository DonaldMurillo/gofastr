package migrate_test

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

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
		"composite pairs swap": {"links FOREIGN KEY (y, x) REFERENCES pairs(a, b)", []fkReg{{pair, paired("x", "y")},
			{pair, paired("y", "x")}}},
		"removed, then the parent goes": {"", []fkReg{{posts, linked}, {posts, bare}, {bare}}},
	}
	checkRelations(t, migrate.DialectSQLite, cases)
	cases["added as the parent's key is renamed"] = relationCase{"replies FOREIGN KEY (post_id) REFERENCES posts(slug)", []fkReg{{posts, bare}, {slugged, linked}}}
	checkRelations(t, migrate.DialectPostgres, cases)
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
	posts, archive, bare, linked := codeEntity("posts", "id"), codeEntity("archive", "id"), linkEntity("replies", "post_id", false), linkEntity("replies", "post_id", true)
	archive.Config.Table = other + ".posts"
	moved := relatedTo(bare, entity.BelongsTo("post", "archive", "post_id"))
	plans := make([]migrate.Plan, 0, 4)
	for _, child := range []*entity.Entity{linked, moved, bare} {
		plans = append(plans, migrate.Plan{Registry: fkReg{posts, archive, child}})
		migs := genChain(t, db, d, plans...)
		got, want := keyDefs(t, db, d), ""
		if len(child.Config.Relations) > 0 {
			want = "replies FOREIGN KEY (post_id) REFERENCES " + map[string]string{"posts": "posts", "archive": other + ".posts"}[child.Config.Relations[0].Entity] + "(id)"
		}
		if got != want {
			t.Errorf("foreign keys = %q, want %q", got, want)
		}
		if len(plans) == 3 {
			genDown(t, db, d, migs)
			if got := keyDefs(t, db, d); got != "replies FOREIGN KEY (post_id) REFERENCES "+other+".posts(id)" {
				t.Errorf("foreign keys after the Down = %q", got)
			}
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
