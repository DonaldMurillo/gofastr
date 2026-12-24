package framework

import (
	"database/sql"
	"slices"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

// sharedColumnApp mounts, at /v1 and /v2 alike, posts whose comments and likes
// both use post_id, and a tree whose children and parent both use parent_id.
func sharedColumnApp(t *testing.T, db *sql.DB) *App {
	t.Helper()
	config := func(table string, fields []schema.Field, rels ...entity.Relation) entity.EntityConfig {
		return entity.EntityConfig{Table: table, Fields: fields, Relations: rels,
			Exposure: &entity.ExposureConfig{Public: true}}.WithTimestamps(false)
	}
	child := []schema.Field{{Name: "title", Type: schema.String}, {Name: "post_id", Type: schema.Relation, To: "posts"}}
	node := []schema.Field{{Name: "title", Type: schema.String}, {Name: "parent_id", Type: schema.Relation, To: "nodes"}}
	app := NewApp(WithDB(db), WithoutDefaultMiddleware())
	for _, version := range []string{"/v1", "/v2"} {
		g := app.Group(version)
		app.GroupEntity(g, "posts", config("posts", baseFields(),
			entity.HasMany("comments", "comments", "post_id"), entity.HasMany("likes", "likes", "post_id")))
		app.GroupEntity(g, "comments", config("comments", child, entity.BelongsTo("post", "posts", "post_id")))
		app.GroupEntity(g, "likes", config("likes", child, entity.BelongsTo("post", "posts", "post_id")))
		app.GroupEntity(g, "nodes", config("nodes", node,
			entity.HasMany("children", "nodes", "parent_id"), entity.BelongsTo("parent", "nodes", "parent_id")))
	}
	if err := AutoMigrate(db, app.Registry); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	return app
}

// A has_many names a column of the child table, so two relations naming one
// column are not one relation: an entity that has both registers at two
// versions, migrates, and reads each of them at each version.
func TestVersionsShareRelationsNamingOneColumn(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := sharedColumnApp(t, db)
		post := relID(t, app, "/v1/posts", map[string]any{"title": "p"})
		relDo(t, app, "", "POST", "/v1/comments", map[string]any{"title": "c", "post_id": post})
		relDo(t, app, "", "POST", "/v2/likes", map[string]any{"title": "l", "post_id": post})
		root := relID(t, app, "/v1/nodes", map[string]any{"title": "root"})
		leaf := relID(t, app, "/v2/nodes", map[string]any{"title": "leaf", "parent_id": root})
		if rec := serveKeyedAs(t, app, "", "POST", "/v1/nodes", map[string]any{"title": "x", "parent_id": "none"}); rec.Code < 400 {
			t.Errorf("a node under no parent = %d %s; want the foreign key refused", rec.Code, rec.Body)
		}
		for _, version := range []string{"/v1", "/v2"} {
			for _, read := range []struct{ path, relation, want string }{
				{"/posts/" + post, "comments", "c"},
				{"/posts/" + post, "likes", "l"},
				{"/nodes/" + root, "children", "leaf"},
			} {
				row := relDo(t, app, "", "GET", version+read.path+"?include="+read.relation, nil)
				if got := relList(relField(row, read.relation), "title"); !slices.Equal(got, []string{read.want}) {
					t.Errorf("%s%s %s = %v, want [%s]", version, read.path, read.relation, got, read.want)
				}
			}
			row := relDo(t, app, "", "GET", version+"/nodes/"+leaf+"?include=parent", nil)
			if got := relField(row, "parent", "title"); got != "root" {
				t.Errorf("%s leaf's parent = %v, want root", version, got)
			}
		}
	})
}

// Two versions still have to agree on what one owned column references, under
// whatever name each gives the relation.
func TestVersionsAgreeOnAnOwnedColumn(t *testing.T) {
	cfg := func(rels ...entity.Relation) entity.EntityConfig {
		return entity.EntityConfig{Table: "posts",
			Fields:    []schema.Field{{Name: "title", Type: schema.String}, {Name: "owner_id", Type: schema.String}},
			Relations: rels}.WithTimestamps(false)
	}
	replies := entity.HasMany("replies", "replies", "owner_id")
	unnamed := cfg(entity.ManyToMany("", "tags", "post_tags", "post_id", "tag_id"), entity.ManyToMany("", "users", "post_users", "post_id", "user_id"))
	if msg, panicked := registerTwoVersions(t, unnamed, unnamed); panicked {
		t.Errorf("two unnamed pivots, the same in both versions, were refused: %s", msg)
	}
	if _, panicked := registerTwoVersions(t,
		cfg(replies, entity.BelongsTo("owner", "users", "owner_id")),
		cfg(replies, entity.BelongsTo("team", "teams", "owner_id"))); !panicked {
		t.Error("owner_id referencing users in v1 and teams in v2 was accepted")
	}
}
