package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

// keyTyped is posts and a table that references it, both sides of type tp,
// and posts itself through up_id.
func keyTyped(tp schema.FieldType, action entity.OnDeleteAction) fkReg {
	id := func(table string, more ...schema.Field) entity.EntityConfig {
		cfg := keyedOn(table, "id", more...)
		cfg.Fields[0].Type = tp
		return cfg
	}
	posts := id("posts", schema.Field{Name: "up_id", Type: tp})
	posts.Relations = []entity.Relation{entity.BelongsTo("up", "posts", "up_id")}
	replies := keyedOn("replies", "id", schema.Field{Name: "post_id", Type: tp})
	replies.Relations = []entity.Relation{onDelete(entity.BelongsTo("post", "posts", "post_id"), action)}
	return fkReg{entity.Define("posts", posts), entity.Define("replies", replies)}
}

// numbered is posts keyed on a number beside its id.
func numbered(key string) *entity.Entity {
	cfg := keyedOn("posts", "id", schema.Field{Name: "num", Type: schema.Int, Required: true})
	cfg.PrimaryKey = []string{key}
	return entity.Define("posts", cfg)
}

// A foreign key holds both its columns to types Postgres can compare, so a
// key that changed from text to a number could not change while one
// referenced it (42804), whichever side went first.
func TestRetypedKeyTakesItsRelationsAlong(t *testing.T) {
	const own, onPosts = "posts FOREIGN KEY (up_id) REFERENCES posts(id)\n", "replies FOREIGN KEY (post_id) REFERENCES posts("
	text, number := schema.String, schema.Int
	reply := func(tp schema.FieldType) *entity.Entity {
		return relatedTo(entity.Define("replies", keyedOn("replies", "id", schema.Field{Name: "post_id", Type: tp})), entity.BelongsTo("post", "posts", "post_id"))
	}
	tags := entity.Define("tags", keyedOn("tags", "id"))
	tagged := func(key string, tp schema.FieldType) *entity.Entity {
		posts := codeEntity("posts", key)
		posts.Config.Fields[0].Type = tp
		return relatedTo(entity.Define("posts", posts.Config), entity.ManyToMany("tags", "tags", "post_tags", "post_id", "tag_id"))
	}
	const onTags = "post_tags FOREIGN KEY (post_id) REFERENCES posts(code) ON DELETE CASCADE\npost_tags FOREIGN KEY (tag_id) REFERENCES tags(id) ON DELETE CASCADE"
	cases := map[string]relationCase{
		"both sides":     {own + onPosts + "id)", []fkReg{keyTyped(text, ""), keyTyped(number, "")}},
		"and a new rule": {own + onPosts + "id) ON DELETE CASCADE", []fkReg{keyTyped(text, ""), keyTyped(number, entity.OnDeleteCascade)}},
		"and removed": {own[:len(own)-1], []fkReg{keyTyped(text, ""),
			{keyTyped(number, "")[0], relatedTo(keyTyped(number, "")[1])}}},
		"key moves to a number": {onPosts + "num)", []fkReg{{numbered("id"), reply(text)}, {numbered("num"), reply(number)}}},
		"under a join table":    {onTags, []fkReg{{tagged("id", text), tags}, {tagged("code", number), tags}}},
	}
	checkRelations(t, migrate.DialectPostgres, cases)
	checkRelations(t, migrate.DialectPostgres, map[string]relationCase{
		"with its table": {own[:len(own)-1], []fkReg{keyTyped(text, ""), keyTyped(number, "")[:1]}},
	})
	for name, c := range cases {
		t.Run("live "+name, func(t *testing.T) {
			const d = migrate.DialectPostgres
			db := testdb.Open(t, d)
			for _, reg := range c.steps {
				changes, err := migrate.DiffSchema(context.Background(), db, reg)
				if err != nil {
					t.Fatal(err)
				}
				fkApply(t, db, changes)
			}
			if got := keyDefs(t, db, d); got != c.want {
				t.Errorf("foreign keys:\n%s\nwant:\n%s", got, c.want)
			}
			if again, err := migrate.DiffSchema(context.Background(), db, c.steps[1]); err != nil || len(again) > 0 {
				t.Errorf("diffing again = %v, %v; want nothing", again, err)
			}
		})
	}
}

// The join table's own column would have to change type as well, so nothing
// is dropped that no later change adds back.
func TestRetypedKeyInPlaceIsRefusedUnderAJoinTable(t *testing.T) {
	db := testdb.Open(t, migrate.DialectPostgres)
	reg := func(tp schema.FieldType) fkReg {
		posts := keyedOn("posts", "id")
		posts.Fields[0].Type = tp
		return fkReg{relatedTo(entity.Define("posts", posts), entity.ManyToMany("tags", "tags", "post_tags", "post_id", "tag_id")),
			entity.Define("tags", keyedOn("tags", "id"))}
	}
	bootPlan(t, db, "1", reg(schema.String)...)
	changes, err := migrate.DiffSchema(context.Background(), db, reg(schema.Int))
	if err == nil || !strings.Contains(err.Error(), "migrate the pivot explicitly") || len(changes) != 0 {
		t.Fatalf("diff = %v, %v; want the join table's column refused", changes, err)
	}
}
