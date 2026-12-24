package migrate_test

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

// checkLeftAlone generates after on top of before, wants no DDL for replies
// and wants Postgres to refuse the Up, with every foreign key still there.
func checkLeftAlone(t *testing.T, before []fkReg, after fkReg) {
	t.Helper()
	const d = migrate.DialectPostgres
	db := testdb.Open(t, d)
	var plans []migrate.Plan
	for _, reg := range before {
		plans = append(plans, migrate.Plan{Registry: reg})
	}
	genChain(t, db, d, plans...)
	keys := keyDefs(t, db, d)
	up, _, _, err := migrate.GeneratePlan(migrate.Plan{Registry: after}, migrate.SnapshotFromRegistry(before[len(before)-1], d), d)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(up, "replies") {
		t.Errorf("the file alters replies:\n%s", up)
	}
	if _, err := db.Exec(up); err == nil || !strings.Contains(err.Error(), "2BP01") {
		t.Errorf("Up = %v, want Postgres to refuse it (2BP01)", err)
	}
	if got := keyDefs(t, db, d); got != keys {
		t.Errorf("foreign keys after the refused Up:\n%s\nwant:\n%s", got, keys)
	}
}

// The plan writes no DDL for an unmanaged table or one with no fields. Its
// foreign key was dropped all the same when the entity became one in the
// file that changed the parent, and nothing put it back.
func TestKeptKeysLeaveUnmanagedTablesAlone(t *testing.T) {
	replies := linkEntity("replies", "post_id", true)
	unmanaged, bare := linkEntity("replies", "post_id", true), linkEntity("replies", "post_id", false)
	unmanaged.Config.Unmanaged = true
	bare.Config.Fields = nil
	for kind, child := range map[string]*entity.Entity{"unmanaged": unmanaged, "no fields": bare} {
		after := fkReg{codeEntity("posts", "code"), child}
		t.Run("key changes, "+kind, func(t *testing.T) {
			checkLeftAlone(t, []fkReg{{codeEntity("posts", "id"), replies}}, after)
		})
		t.Run("index goes, "+kind, func(t *testing.T) {
			checkLeftAlone(t, []fkReg{{codeEntity("posts", "id", uxCode)}, {codeEntity("posts", "code", uxCode), replies}}, after)
		})
	}
}

// A rename hint may stay after its rename has run. With a new name past 63
// bytes and the old name declared again, the live columns, read as Postgres
// cut them, made the hint look pending, and the app no longer booted once
// the parent's key changed: "no relation declares it".
func TestBootKeyChangeWithFinishedRenameToLongName(t *testing.T) {
	replies := linkEntity("replies", longLink, true)
	replies.Config.Fields = append(replies.Config.Fields, schema.Field{Name: "old_ref", Type: schema.String})
	replies.Config.Renames = map[string]string{"old_ref": longLink}
	const d = migrate.DialectPostgres
	db := testdb.Open(t, d)
	for _, key := range []string{"id", "code", "code"} {
		if err := migrate.AutoMigrate(db, fkReg{codeEntity("posts", key), replies}); err != nil {
			t.Fatalf("boot with posts keyed on %s: %v", key, err)
		}
		want := "replies FOREIGN KEY (" + longLink[:63] + ") REFERENCES posts(" + key + ")"
		if got := keyDefs(t, db, d); got != want {
			t.Fatalf("foreign keys with posts keyed on %s:\n%s\nwant:\n%s", key, got, want)
		}
	}
}

// A foreign key made while a unique index on the parent's key column is
// older than the key sits on that index. Postgres then refused to drop the
// index (2BP01), and a key change left the old foreign key beside the new.
func TestDroppedUniqueIndexKeepsForeignKeys(t *testing.T) {
	const onCode = "replies FOREIGN KEY (post_id) REFERENCES posts(code)"
	replies := linkEntity("replies", "post_id", true)
	renamed := linkEntity("replies", "link", true)
	renamed.Config.Renames = map[string]string{"post_id": "link"}
	unique := func(key string) *entity.Entity {
		ent := codeEntity("posts", key)
		ent.Config.Fields[1].Unique = true
		return ent
	}
	tags := entity.Define("tags", keyedOn("tags", "id"))
	tagged := func(idx ...entity.Index) *entity.Entity {
		ent := codeEntity("posts", "code", idx...)
		ent.Config.Relations = []entity.Relation{entity.ManyToMany("tags", "tags", "post_tags", "post_id", "tag_id")}
		return ent
	}
	posts := func(key string, idx ...entity.Index) *entity.Entity { return codeEntity("posts", key, idx...) }
	byCode := entity.Index{Columns: []string{"code"}, Unique: true}
	slug := keyedOn("posts", "id", schema.Field{Name: "slug", Type: schema.String, Required: true})
	slug.PrimaryKey, slug.Renames = []string{"slug"}, map[string]string{"code": "slug"}
	slug.Indices = []entity.Index{{Columns: []string{"slug"}, Unique: true}}
	articles := codeEntity("articles", "id", uxCode)
	cases := map[string]struct {
		want  string
		steps []fkReg
	}{
		"name moves": {onCode, []fkReg{{posts("id", uxCode)}, {posts("code", uxCode), replies}, {posts("code"), replies, articles}}},
		"removed":    {onCode, []fkReg{{posts("id", uxCode)}, {posts("code", uxCode), replies}, {posts("code"), replies}}},
		"redefined": {onCode, []fkReg{{posts("id", uxCode)}, {posts("code", uxCode), replies},
			{posts("code", entity.Index{Name: "ux_code", Columns: []string{"id"}, Unique: true}), replies}}},
		"no longer Unique": {onCode, []fkReg{{unique("id")}, {unique("code"), replies}, {posts("code"), replies}}},
		"child column renamed": {"replies FOREIGN KEY (link) REFERENCES posts(code)",
			[]fkReg{{posts("id", uxCode)}, {posts("code", uxCode), replies}, {posts("code"), renamed}}},
		"indexed column renamed": {"replies FOREIGN KEY (post_id) REFERENCES posts(slug)",
			[]fkReg{{posts("id", byCode)}, {posts("code", byCode), replies}, {entity.Define("posts", slug), replies}}},
		"pivot": {"post_tags FOREIGN KEY (post_id) REFERENCES posts(code) ON DELETE CASCADE\npost_tags FOREIGN KEY (tag_id) REFERENCES tags(id) ON DELETE CASCADE",
			[]fkReg{{posts("id", uxCode), tags}, {tagged(uxCode), tags}, {tagged(), tags, articles}}},
		"key changes": {"replies FOREIGN KEY (post_id) REFERENCES posts(id)",
			[]fkReg{{posts("id", uxCode)}, {posts("code", uxCode), replies}, {posts("id", uxCode), replies}}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) { checkKeptKeys(t, migrate.DialectPostgres, c.want, c.steps) })
	}
}
