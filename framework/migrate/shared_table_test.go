package migrate_test

import (
	"context"
	"database/sql"
	"reflect"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

// Each entity on a table was compared with the table by its own relations, so
// the ones the other declared were written again, or dropped, every time.
func TestEntitiesOnOneTableShareItsRelations(t *testing.T) {
	const onPosts = "replies FOREIGN KEY (post_id) REFERENCES posts(id)"
	posts, linked := codeEntity("posts", "id"), linkEntity("replies", "post_id", true)
	bare := func(name string) *entity.Entity {
		return entity.Define(name, linkEntity("replies", "post_id", false).Config)
	}
	for name, c := range map[string]struct {
		want  string
		other *entity.Entity
	}{
		"the second's":     {onPosts, bare("a_feed")},
		"the first's":      {onPosts, bare("z_feed")},
		"another action":   {onPosts + " ON DELETE CASCADE", relatedTo(bare("a_feed"), onDelete(entity.BelongsTo("post", "posts", "POST_ID"), entity.OnDeleteCascade))},
		"an owner's":       {"", ownedBy(bare("a_feed"), "Post_ID")},
		"another spelling": {onPosts, onTable(bare("z_feed"), "REPLIES")},
	} {
		one, other := *linked, *c.other
		one.Config.Indices = []entity.Index{{Columns: []string{"post_id"}}}
		other.Config.Indices = one.Config.Indices
		for _, d := range bothDialects {
			t.Run(string(d)+" "+name, func(t *testing.T) {
				checkSharedTable(t, d, c.want, fkReg{posts, relatedTo(&one), relatedTo(&other)}, fkReg{posts, &one, &other})
			})
		}
	}
}

// checkSharedTable takes a database from before to after by a file and by
// DiffSchema, and starts one with after.
func checkSharedTable(t *testing.T, d migrate.Dialect, want string, before, after fkReg) {
	t.Helper()
	checkKeptKeys(t, d, want, []fkReg{before, after})
	if up := generated(t, d, after, after); up != "" {
		t.Errorf("the same plan again generates:\n%s", up)
	}
	diffed, booted := testdb.Open(t, d), testdb.Open(t, d)
	if err := migrate.AutoMigrate(diffed, before); err != nil {
		t.Fatal(err)
	}
	fkApply(t, diffed, mustDiff(t, diffed, after))
	if err := migrate.AutoMigrate(booted, after); err != nil {
		t.Fatal(err)
	}
	for how, db := range map[string]*sql.DB{"DiffSchema": diffed, "boot": booted} {
		if got := keyDefs(t, db, d); got != want {
			t.Errorf("foreign keys after %s:\n%s\nwant:\n%s", how, got, want)
		}
		noDifference(t, db, after)
	}
}

// An index only one entity declares was dropped by a file that nobody changed
// anything for.
func TestEntitiesOnOneTableShareItsIndexes(t *testing.T) {
	on := func(name string, idx ...entity.Index) *entity.Entity {
		ent := entity.Define(name, linkEntity("replies", "post_id", name == "b").Config)
		ent.Config.Indices = idx
		return ent
	}
	posts := codeEntity("posts", "id")
	named, lower := entity.Index{Name: "by_post", Columns: []string{"post_id"}}, entity.Index{Name: "by_lower", Expression: "lower(id)"}
	for name, after := range map[string]fkReg{
		"the first's":                {on("a", lower), on("b")},
		"the second's":               {on("a"), on("b", lower)},
		"both's":                     {on("a", lower), on("b", lower)},
		"two of one name":            {on("a", named), on("b", entity.Index{Name: "by_post", Columns: []string{"id"}})},
		"one for the relation":       {on("a", named), on("b")},
		"one for the relation, last": {on("a"), on("b", named)},
	} {
		for _, d := range bothDialects {
			t.Run(string(d)+" "+name, func(t *testing.T) {
				checkSharedTable(t, d, "replies FOREIGN KEY (post_id) REFERENCES posts(id)", fkReg{posts, on("a"), on("b")}, append(after, posts))
			})
		}
	}
}

// An entity without the column has neither the relation nor the index on it.
func TestEntityLacksWhatItsTableHas(t *testing.T) {
	linked := linkEntity("replies", "post_id", true)
	linked.Config.Indices = []entity.Index{{Name: "by_post", Columns: []string{"post_id"}}, {Name: "by_lower", Expression: "lower(Post_ID)"}}
	reg := fkReg{codeEntity("posts", "id"), linked, entity.Define("a_feed", keyedOn("replies", "id"))}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		if err := migrate.AutoMigrate(db, reg); err != nil {
			t.Error(err)
		}
		want := migrate.SnapshotFromRegistry(reg, d)
		for range 20 {
			if got := migrate.SnapshotFromRegistry(reg, d); !reflect.DeepEqual(got, want) {
				t.Fatalf("the snapshot is once %+v and once %+v", got, want)
			}
		}
	})
}

// Two entities can spell the columns of one relation in two ways.
func TestSharedRelationTakesTheEntitysSpelling(t *testing.T) {
	cols := func(names ...string) (out []schema.Field) {
		for _, name := range names {
			out = append(out, schema.Field{Name: name, Type: schema.String, Required: name == "code"})
		}
		return out
	}
	pairs := entity.Define("pairs", entity.EntityConfig{Table: "pairs", PrimaryKey: []string{"id", "code"}, Fields: cols("id", "code")}.WithTimestamps(false))
	links := relatedTo(entity.Define("links", keyedOn("links", "id", cols("x", "y")...)), entity.Relation{Type: entity.RelManyToOne, Name: "pair", Entity: "pairs", ForeignKey: []string{"x", "y"}})
	for _, name := range []string{"a_feed", "z_feed"} {
		reg := fkReg{pairs, links, entity.Define(name, keyedOn("links", "id", cols("X", "Y")...))}
		testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
			if err := migrate.AutoMigrate(db, reg); err != nil {
				t.Fatal(err)
			}
			noDifference(t, db, reg)
		})
	}
}

// What an unmanaged entity declares is not for the table its owner keeps.
func TestUnmanagedEntityAddsNothingToItsTable(t *testing.T) {
	view := entity.Define("a_view", linkEntity("replies", "post_id", true).Config)
	view.Config.Unmanaged = true
	view.Config.Indices = []entity.Index{{Name: "by_post", Columns: []string{"post_id"}}}
	reg := fkReg{codeEntity("posts", "id"), linkEntity("replies", "post_id", false)}
	for _, d := range bothDialects {
		if up := generated(t, d, reg, append(reg, view)); up != "" {
			t.Errorf("%s: an unmanaged entity on the table generates:\n%s", d, up)
		}
	}
}

// One entity's owner column keeps the type of the key it holds.
func TestSharedOwnerColumnKeepsItsType(t *testing.T) {
	people := entity.Define("people", entity.EntityConfig{Table: "people", PrimaryKey: []string{"id"}, Fields: []schema.Field{{Name: "id", Type: schema.Int, Required: true}}}.WithTimestamps(false))
	kids := entity.Define("kids", keyedOn("kids", "id", schema.Field{Name: "u_id", Type: schema.Relation}))
	kids.Config.Relations = []entity.Relation{entity.BelongsTo("person", "people", "u_id")}
	feed := entity.Define("feed", relatedTo(kids).Config)
	for _, d := range bothDialects {
		if up := generated(t, d, fkReg{people, ownedBy(kids, "u_id")}, fkReg{people, ownedBy(kids, "u_id"), feed}); up != "" {
			t.Errorf("%s: another entity on the table generates:\n%s", d, up)
		}
	}
}

// A changed key of a shared table, and a shared table that references one.
func TestSharedTableMeetsAKeyChange(t *testing.T) {
	const onCode = "replies FOREIGN KEY (post_id) REFERENCES posts(code)"
	named := func(name string, ent *entity.Entity) *entity.Entity { return entity.Define(name, ent.Config) }
	posts := func(key string) fkReg {
		return fkReg{codeEntity("posts", key), named("a_view", codeEntity("posts", key)), named("z_view", codeEntity("posts", key))}
	}
	tags := entity.Define("tags", keyedOn("tags", "id"))
	tagged := func(key string) fkReg {
		reg := append(posts(key), tags)
		reg[2] = relatedTo(reg[2], entity.ManyToMany("tags", "tags", "post_tags", "post_id", "tag_id"))
		return reg
	}
	onto := func(target string) *entity.Entity {
		return relatedTo(linkEntity("replies", "post_id", false), entity.BelongsTo("post", target, "post_id"))
	}
	circle := func(key string) fkReg {
		up := func(name string) *entity.Entity {
			return relatedTo(named(name, withFields(codeEntity("posts", key), schema.Field{Name: "best_id", Type: schema.String})), entity.BelongsTo("best", "replies", "best_id"))
		}
		return fkReg{up("posts"), relatedTo(up("a_view")), onto("a_view"), linkFeed}
	}
	const pivot = "post_tags FOREIGN KEY (post_id) REFERENCES posts(code) ON DELETE CASCADE\npost_tags FOREIGN KEY (tag_id) REFERENCES tags(id) ON DELETE CASCADE"
	for name, c := range map[string]struct {
		want          string
		before, after fkReg
	}{
		"two referrers on one table": {onCode, append(posts("id"), onto("posts"), linkFeed), append(posts("code"), onto("posts"), linkFeed)},
		"another entity's referrer":  {onCode, append(posts("id"), onto("z_view")), append(posts("code"), onto("z_view"))},
		"a circle":                   {"posts FOREIGN KEY (best_id) REFERENCES replies(id)\n" + onCode, circle("id"), circle("code")},
		"another entity's pivot":     {pivot, tagged("id"), tagged("code")},
	} {
		t.Run(name, func(t *testing.T) {
			checkSharedTable(t, migrate.DialectPostgres, c.want, c.before, c.after)
			db := testdb.Open(t, migrate.DialectPostgres)
			for _, reg := range []fkReg{c.before, c.after} {
				if err := migrate.AutoMigrate(db, reg); err != nil {
					t.Fatal(err)
				}
			}
			if got := keyDefs(t, db, migrate.DialectPostgres); got != c.want {
				t.Errorf("foreign keys after a second boot:\n%s\nwant:\n%s", got, c.want)
			}
		})
	}
}

// The rebuild of a table looks for foreign keys onto every entity on it. The
// snapshot is an older one, which has no CREATE TABLE to find them in.
func TestRebuildOfASharedTableIsRefused(t *testing.T) {
	const d = migrate.DialectSQLite
	views := func(ft schema.FieldType, rels ...entity.Relation) fkReg {
		up := schema.Field{Name: "up_id", Type: schema.String}
		return fkReg{entity.Define("a_view", keyedOn("posts", "id", up)), relatedTo(entity.Define("z_view", keyedOn("posts", "id", up, schema.Field{Name: "n", Type: ft})), rels...)}
	}
	kids := linkEntity("kids", "post_id", false)
	tagged := relatedTo(entity.Define("tags", keyedOn("tags", "id")), entity.ManyToMany("posts", "a_view", "post_tags", "tag_id", "post_id"))
	cascades := onDelete(entity.BelongsTo("post", "a_view", "post_id"), entity.OnDeleteCascade)
	for want, after := range map[string]fkReg{
		"CASCADE / SET NULL foreign keys in kids":      append(views(schema.Int), relatedTo(kids, cascades)),
		"CASCADE / SET NULL foreign keys in post_tags": append(views(schema.Int), tagged),
		"foreign keys in posts that reference it":      append(views(schema.Int, entity.BelongsTo("up", "a_view", "up_id")), kids),
	} {
		before := migrate.SnapshotFromRegistry(append(views(schema.String), after[2]), d)
		before.TableDDL = nil
		up, _, _, err := migrate.GenerateMigration(after, before, d)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("up = %q, %v; want a refusal for the %s", up, err, want)
		}
	}
}

// linkFeed is a second entity on the table of replies, without its relation.
var linkFeed = entity.Define("z_feed", linkEntity("replies", "post_id", false).Config)

// A feed that declares no relation still has rows that reference a post.
func TestSeedsRunAfterASharedParent(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		seeding := func(ent *entity.Entity, stmt string) *entity.Entity {
			out := *ent
			out.Config.Seed = seedWith(stmt)
			return &out
		}
		reg := fkReg{
			seeding(entity.Define("a_feed", linkFeed.Config), "INSERT INTO replies (id, post_id) VALUES ('1', 'p')"),
			seeding(codeEntity("posts", "id"), "INSERT INTO posts (id, code) VALUES ('p', 'p')"), linkEntity("replies", "post_id", true),
		}
		if err := migrate.AutoMigrate(db, reg); err != nil {
			t.Fatal(err)
		}
		if err := migrate.RunSeeds(t.Context(), db, reg); err != nil {
			t.Error(err)
		}
	})
}

func seedWith(stmt string) func(context.Context, *sql.DB) error {
	return func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, stmt)
		return err
	}
}

// The live diff listed a table once per entity on it, and the Postgres
// catalog queries then returned its key and foreign key columns once per
// listing: "change primary key (id, id) → (id)" on a database in sync.
func TestEntitiesSharingATableDiffClean(t *testing.T) {
	shared := func(name string) *entity.Entity {
		return entity.Define(name, entity.EntityConfig{
			Table:      "shr",
			Fields:     []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "up_id", Type: schema.String}},
			PrimaryKey: []string{"id"},
			Relations:  []entity.Relation{entity.BelongsTo("up", "shu", "up_id")},
		}.WithTimestamps(false))
	}
	parent := entity.Define("shu", entity.EntityConfig{
		Table:      "shu",
		Fields:     []schema.Field{{Name: "id", Type: schema.String, Required: true}},
		PrimaryKey: []string{"id"},
	}.WithTimestamps(false))
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		checkConverges(t, db, fkReg{parent, shared("active_rows"), shared("old_rows")})
	})
}

// Each entity on a table is compared with it on its own, so a column, index
// or foreign key that both gained was in the change set twice, and so was the
// drop of a column that neither declares any more. The second statement failed.
func TestEntitiesSharingATableChangeItOnce(t *testing.T) {
	sharing := func(name string, columns ...string) *entity.Entity {
		cfg := entity.EntityConfig{
			Table:      "shb",
			Fields:     []schema.Field{{Name: "id", Type: schema.String, Required: true}},
			PrimaryKey: []string{"id"},
		}.WithTimestamps(false)
		for _, column := range columns {
			cfg.Fields = append(cfg.Fields, schema.Field{Name: column, Type: schema.String})
			if column == "up_id" {
				cfg.Relations = []entity.Relation{entity.BelongsTo("up", "shu", column)}
			}
			if column == "state" {
				cfg.Indices = []entity.Index{{Columns: []string{column}, Unique: true}}
			}
		}
		return entity.Define(name, cfg)
	}
	parent := entity.Define("shu", entity.EntityConfig{
		Table:      "shu",
		Fields:     []schema.Field{{Name: "id", Type: schema.String, Required: true}},
		PrimaryKey: []string{"id"},
	}.WithTimestamps(false))
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		was := fkReg{parent, sharing("open_rows", "note"), sharing("shut_rows", "note")}
		for _, columns := range [][]string{{"note", "state"}, {"note", "state", "up_id"}, {"state", "up_id"}} {
			checkConverges(t, db, was)
			was = fkReg{parent, sharing("open_rows", columns...), sharing("shut_rows", columns...)}
			applyDiff(t, db, was)
			checkConverges(t, db, was)
		}
	})
}
