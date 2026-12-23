package live_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/kiln/protocol"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

func decodeEntity(t *testing.T, name, body string) *world.Entity {
	t.Helper()
	e := world.Entity{Name: name}
	if err := json.Unmarshal([]byte("{"+body+"}"), &e); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	return &e
}

// wrongEntities pairs an entity the runtime refuses with the smallest change
// that makes it right, and with what the refusal has to name.
var wrongEntities = map[string]struct{ wrong, names, hint, right string }{
	"enum without values": {
		`"fields":[{"name":"state","type":"enum"}]`, `"state"`, "values",
		`"fields":[{"name":"state","type":"enum","values":["open"]}]`},
	"relation field without a target": {
		`"fields":[{"name":"author","type":"relation"}]`, `"author"`, "to",
		`"fields":[{"name":"author","type":"relation","to":"authors"}]`},
	"unknown auto_generate": {
		`"fields":[{"name":"at","type":"timestamp","auto_generate":"now"}]`, `"now"`, "uuid, timestamp or increment",
		`"fields":[{"name":"at","type":"timestamp","auto_generate":"timestamp"}]`},
	"default of another type": {
		`"fields":[{"name":"n","type":"int","default":"many"}]`, `"n" has the default many`, "or leave it out",
		`"fields":[{"name":"n","type":"int","default":3}]`},
	"default outside the values": {
		`"fields":[{"name":"state","type":"enum","values":["open"],"default":"done"}]`, `"state" has the default done`, "values",
		`"fields":[{"name":"state","type":"enum","values":["open"],"default":"open"}]`},
	"default a decimal cannot hold": {
		`"fields":[{"name":"price","type":"decimal","default":"cheap"}]`, `"price" has the default cheap`, "or leave it out",
		`"fields":[{"name":"price","type":"decimal","default":5}]`},
	"key type no id can name": {
		`"fields":[{"name":"id","type":"json"}]`, `"id"`, "uuid",
		`"fields":[{"name":"id","type":"uuid","auto_generate":"uuid"}]`},
	"relation of an unknown type": {
		`"fields":[],"relations":[{"name":"author","type":"owned_by","entity":"authors"}]`, `"owned_by"`, "belongs_to",
		`"fields":[],"relations":[{"name":"author","type":"belongs_to","entity":"authors"}]`},
	"foreign key that is no field": {
		`"fields":[],"relations":[{"name":"author","type":"belongs_to","entity":"authors","foreign_key":"author_id"}]`, `"author_id"`, "add that field",
		`"fields":[{"name":"author_id","type":"string"}],"relations":[{"name":"author","type":"belongs_to","entity":"authors","foreign_key":"author_id"}]`},
	"pivot without its columns": {
		`"fields":[],"relations":[{"name":"authors","type":"many_to_many","entity":"authors","through":"tag_authors"}]`, `"authors"`, "local_key",
		`"fields":[],"relations":[{"name":"authors","type":"many_to_many","entity":"authors","through":"tag_authors","local_key":"tag_id","foreign_key_target":"author_id"}]`},
	"relation named like a field": {
		`"fields":[{"name":"author","type":"string"}],"relations":[{"name":"author","type":"has_many","entity":"authors"}]`, `"author"`, "rename",
		`"fields":[{"name":"author","type":"string"}],"relations":[{"name":"writers","type":"has_many","entity":"authors"}]`},
	"table name with a space": {
		`"table":"my tags","fields":[]`, `"my tags"`, "set table",
		`"table":"my_tags","fields":[]`},
	"table of another database": {
		`"table":"shop.tags","fields":[]`, `"shop.tags"`, "set table",
		`"table":"main.tags","fields":[]`},
	"table name SQLite keeps": {
		`"table":"SQLite_tags","fields":[]`, `"SQLite_tags"`, "sqlite_",
		`"table":"tags_sqlite","fields":[]`},
	"owner_field with a space": {
		`"owner_field":"user id","fields":[]`, `"user id"`, "user_id",
		`"owner_field":"user_id","fields":[]`},
	"owner_field with a dot": {
		`"owner_field":"user.id","fields":[]`, `"user.id"`, "user_id",
		`"owner_field":"user_id","fields":[]`},
	"cross_owner_read without an owner": {
		`"cross_owner_read":"tags:read:any","fields":[]`, "cross_owner_read", "owner_field",
		`"cross_owner_read":"tags:read:any","owner_field":"user_id","fields":[]`},
	"search on no field": {
		`"search_fields":["label"],"fields":[{"name":"title","type":"string"}]`, `search_fields names "label"`, "id, title, created_at",
		`"search_fields":["title"],"fields":[{"name":"title","type":"string"}]`},
	"search on a number": {
		`"search_fields":["n"],"fields":[{"name":"n","type":"int"}]`, `search_fields names "n"`, "string and text",
		`"search_fields":["n"],"fields":[{"name":"n","type":"text"}]`},
	"cursor on no field": {
		`"cursor_field":"rank","fields":[]`, `cursor_field names "rank"`, "created_at",
		`"cursor_field":"created_at","fields":[]`},
	"cursors on no field": {
		`"cursor_fields":["created_at","rank"],"fields":[]`, `cursor_fields names "rank"`, "add that field",
		`"cursor_fields":["created_at","rank"],"fields":[{"name":"rank","type":"int","required":true}]`},
	"cursor on an optional field": {
		`"cursor_field":"rank","fields":[{"name":"rank","type":"int"}]`, `cursor_field names "rank"`, "required",
		`"cursor_field":"rank","fields":[{"name":"rank","type":"int","required":true}]`},
	"cursor named twice": {
		`"cursor_fields":["id","id"],"fields":[]`, `"id" twice`, "once",
		`"cursor_fields":["id"],"fields":[]`},
	"index on no field": {
		`"indices":[{"columns":["label"]}],"fields":[{"name":"title","type":"string"}]`, `indices names "label"`, "add that field",
		`"indices":[{"columns":["title"]}],"fields":[{"name":"title","type":"string"}]`},
	"index name with a space": {
		`"indices":[{"name":"by title","columns":["title"]}],"fields":[{"name":"title","type":"string"}]`, `"by title"`, "index name",
		`"indices":[{"name":"by_title","columns":["title"]}],"fields":[{"name":"title","type":"string"}]`},
	"two indexes with one name": {
		`"indices":[{"name":"i","columns":["a"]},{"name":"i","columns":["b"]}],"fields":[{"name":"a","type":"string"},{"name":"b","type":"string"}]`, "named i", "name",
		`"indices":[{"name":"i","columns":["a"]},{"columns":["b"]}],"fields":[{"name":"a","type":"string"},{"name":"b","type":"string"}]`},
	"index without columns": {
		`"indices":[{"name":"i","columns":[]}],"fields":[{"name":"title","type":"string"}]`, `index "i" names no columns`, "in columns",
		`"indices":[{"name":"i","columns":["title"]}],"fields":[{"name":"title","type":"string"}]`},
	"index column named twice": {
		`"indices":[{"columns":["title","title"]}],"fields":[{"name":"title","type":"string"}]`, `"title" twice`, "once",
		`"indices":[{"columns":["title"]}],"fields":[{"name":"title","type":"string"}]`},
	"index name SQLite keeps": {
		`"indices":[{"name":"sqlite_i","columns":["title"]}],"fields":[{"name":"title","type":"string"}]`, `"sqlite_i"`, "sqlite_",
		`"indices":[{"name":"i","columns":["title"]}],"fields":[{"name":"title","type":"string"}]`},
	"index named like a table": {
		`"indices":[{"name":"authors","columns":["title"]}],"fields":[{"name":"title","type":"string"}]`, "a table named authors", "differently",
		`"indices":[{"name":"by_title","columns":["title"]}],"fields":[{"name":"title","type":"string"}]`},
	"relation without an entity": {
		`"fields":[],"relations":[{"name":"writers","type":"has_many"}]`, `"writers" names no entity`, "in entity",
		`"fields":[],"relations":[{"name":"writers","type":"has_many","entity":"authors"}]`},
	"pivot to an entity that is not there": {
		`"fields":[],"relations":[{"name":"labels","type":"many_to_many","entity":"labels","through":"pairs","local_key":"a_id","foreign_key_target":"b_id"}]`, `"labels" needs entity "labels"`, "add that entity first",
		`"fields":[],"relations":[{"name":"labels","type":"many_to_many","entity":"authors","through":"pairs","local_key":"a_id","foreign_key_target":"b_id"}]`},
	"pivot SQLite keeps": {
		`"fields":[],"relations":[{"name":"writers","type":"many_to_many","entity":"authors","through":"sqlite_pairs","local_key":"a_id","foreign_key_target":"b_id"}]`, `"writers"`, "sqlite_",
		`"fields":[],"relations":[{"name":"writers","type":"many_to_many","entity":"authors","through":"pairs","local_key":"a_id","foreign_key_target":"b_id"}]`},
	"pivot in an entity's table without its columns": {
		`"fields":[],"relations":[{"name":"writers","type":"many_to_many","entity":"authors","through":"authors","local_key":"a_id","foreign_key_target":"id"}]`, `entity "authors", which has no field "a_id"`, "no entity uses in through",
		`"fields":[],"relations":[{"name":"writers","type":"many_to_many","entity":"authors","through":"pairs","local_key":"a_id","foreign_key_target":"b_id"}]`},
	"pivot in an entity's table spelled otherwise": {
		`"fields":[],"relations":[{"name":"writers","type":"many_to_many","entity":"authors","through":"main.authors","local_key":"name","foreign_key_target":"id"}]`, `"main.authors"`, "spell through",
		`"fields":[],"relations":[{"name":"writers","type":"many_to_many","entity":"authors","through":"authors","local_key":"name","foreign_key_target":"id"}]`},
	"pattern that is no expression": {
		`"fields":[{"name":"code","type":"string","pattern":"(a"}]`, `"code" has the pattern "(a"`, "regexp",
		`"fields":[{"name":"code","type":"string","pattern":"(a)"}]`},
	"file field file storage cannot name": {
		`"fields":[{"name":"con","type":"file"}]`, `"con"`, "rename it",
		`"fields":[{"name":"icon","type":"file"}]`},
	"camelCase over a runtime column": {
		`"fields":[{"name":"createdAt","type":"timestamp"}]`, `"createdAt" and "created_at"`, "leave out one",
		`"fields":[]`},
	"two spellings of one JSON name": {
		`"fields":[{"name":"first_name","type":"string"},{"name":"firstName","type":"string"}]`, `"first_name" and "firstName"`, "rename",
		`"fields":[{"name":"first_name","type":"string"}]`},
}

// An entity the runtime refuses names what to change and is accepted once that
// is changed. Each of these used to answer "internal error".
func TestWrongEntityNamesWhatToChange(t *testing.T) {
	for tool, send := range map[string]func(*testing.T, *protocol.Tools, string) protocol.Result{
		"add_entity": func(t *testing.T, tools *protocol.Tools, body string) protocol.Result {
			return tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: decodeEntity(t, "tags", body)})
		},
		"update_entity": func(t *testing.T, tools *protocol.Tools, body string) protocol.Result {
			return tools.UpdateEntity(t.Context(), protocol.UpdateEntityArgs{Entity: decodeEntity(t, "notes", body), PlanID: "p1"})
		},
	} {
		for name, tc := range wrongEntities {
			t.Run(tool+"/"+name, func(t *testing.T) {
				tools, d := authorWithTheSameName(t)
				approve(t, tools, "p1", "update_entity", "notes")
				before := databaseOf(t, d)
				refusedNaming(t, send(t, tools, tc.wrong), tc.names, tc.hint)
				if after := databaseOf(t, d); after != before {
					t.Errorf("the refused edit left\n%s\nit was\n%s", after, before)
				}
				mustOK(t, "the entity put right", send(t, tools, tc.right))
			})
		}
	}
}

// An edit refused because of another entity, or of the rows, names both sides
// of the clash. Each of these used to answer "internal error".
func TestEditClashNamesWhatToChange(t *testing.T) {
	update := func(name, body string) func(*testing.T, *protocol.Tools) protocol.Result {
		return func(t *testing.T, tools *protocol.Tools) protocol.Result {
			approve(t, tools, "p1", "update_entity", name)
			return tools.UpdateEntity(t.Context(), protocol.UpdateEntityArgs{Entity: decodeEntity(t, name, body), PlanID: "p1"})
		}
	}
	add := func(name, body string) func(*testing.T, *protocol.Tools) protocol.Result {
		return func(t *testing.T, tools *protocol.Tools) protocol.Result {
			return tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: decodeEntity(t, name, body)})
		}
	}
	for name, tc := range map[string]struct {
		edit        func(*testing.T, *protocol.Tools) protocol.Result
		names, hint string
	}{
		"id made an int over text ids": {update("notes", `"fields":[{"name":"id","type":"int"}]`), "notes.id", "uuid or a string"},
		"seed with a text id for an int": {func(t *testing.T, tools *protocol.Tools) protocol.Result {
			return tools.AddSeed(t.Context(), protocol.AddSeedArgs{Seed: &world.Seed{Entity: "counted", Rows: []map[string]any{{"id": "secret"}}}})
		}, "counted.id", "whole number"},
		"table named like an index":            {add("tags", `"table":"idx_notes_author_id","fields":[]`), "an index named idx_notes_author_id", "differently"},
		"file field on an entity with a colon": {add("a:b", `"table":"ab","fields":[{"name":"scan","type":"file"}]`), `named "a:b"`, "rename it"},
		"add_field of a file on such an entity": {func(t *testing.T, tools *protocol.Tools) protocol.Result {
			return tools.AddField(t.Context(), protocol.AddFieldArgs{Entity: "c:d", Field: world.Field{Name: "scan", Type: "image"}})
		}, `named "c:d"`, "rename it"},
		"delete of a many_to_many target": {func(t *testing.T, tools *protocol.Tools) protocol.Result {
			approve(t, tools, "p1", "delete_entity", "labels")
			return tools.DeleteEntity(t.Context(), protocol.DeleteEntityArgs{Name: "labels", PlanID: "p1"})
		}, `"labels" needs entity "labels"`, "remove the relation"},
		"join entity losing a key": {update("pairs", `"fields":[{"name":"a_id","type":"uuid"}]`), `entity "pairs", which has no field "b_id"`, "foreign_key_target"},
	} {
		t.Run(name, func(t *testing.T) {
			tools, d := authorWithTheSameName(t)
			for _, e := range []struct{ name, body string }{
				{"counted", `"fields":[{"name":"id","type":"int"}]`},
				{"c:d", `"table":"cd","fields":[]`},
				{"labels", `"fields":[]`},
				{"pairs", `"fields":[{"name":"a_id","type":"uuid"},{"name":"b_id","type":"uuid"}]`},
				{"items", `"fields":[],"relations":[{"name":"labels","type":"many_to_many","entity":"labels","through":"item_labels","local_key":"a_id","foreign_key_target":"b_id"},
					{"name":"writers","type":"many_to_many","entity":"authors","through":"pairs","local_key":"a_id","foreign_key_target":"b_id"}]`},
			} {
				mustOK(t, "add "+e.name, add(e.name, e.body)(t, tools))
			}
			before := databaseOf(t, d)
			r := tc.edit(t, tools)
			refusedNaming(t, r, tc.names, tc.hint)
			if strings.Contains(r.Error+r.Hint, "secret") {
				t.Errorf("the refusal repeats a row's value: %+v", r)
			}
			if after := databaseOf(t, d); after != before {
				t.Errorf("the refused edit left\n%s\nit was\n%s", after, before)
			}
		})
	}
}

func refusedNaming(t *testing.T, r protocol.Result, names, hint string) {
	t.Helper()
	if r.OK || (r.Kind != "validation" && r.Kind != "conflict") || !strings.Contains(r.Error, names) || !strings.Contains(r.Hint, hint) {
		t.Errorf("refusal = %+v, want a validation or conflict error naming %s, with a hint saying %q", r, names, hint)
	}
}

// add_field answers in the same words as the two entity tools.
func TestWrongFieldNamesWhatToChange(t *testing.T) {
	for name, tc := range map[string]struct {
		wrong       world.Field
		names, hint string
		right       world.Field
	}{
		"enum without values": {world.Field{Name: "state", Type: "enum"}, `"state"`, "values",
			world.Field{Name: "state", Type: "enum", Values: []string{"open"}}},
		"default of another type": {world.Field{Name: "n", Type: "int", Default: "many"}, "the default many", "or leave it out",
			world.Field{Name: "n", Type: "int"}},
		"pattern that is no expression": {world.Field{Name: "code", Type: "string", Pattern: "[a"}, `the pattern "[a"`, "regexp",
			world.Field{Name: "code", Type: "string", Pattern: "[a]"}},
		"camelCase over a runtime column": {world.Field{Name: "updatedAt", Type: "timestamp"}, `"updated_at"`, "rename",
			world.Field{Name: "edited_at", Type: "timestamp"}},
	} {
		t.Run(name, func(t *testing.T) {
			tools, _ := authorWithTheSameName(t)
			add := func(f world.Field) protocol.Result {
				return tools.AddField(t.Context(), protocol.AddFieldArgs{Entity: "authors", Field: f})
			}
			refusedNaming(t, add(tc.wrong), tc.names, tc.hint)
			mustOK(t, "the field put right", add(tc.right))
		})
	}
}

// A field something else in the entity still names is not deleted, and the
// refusal says which list names it and leaves the plan unspent.
func TestDeleteFieldNamesWhatStillUsesIt(t *testing.T) {
	const title = `"fields":[{"name":"title","type":"string","required":true}]`
	for name, tc := range map[string]struct{ body, where string }{
		"search": {`"search_fields":["title"],` + title, "search_fields"},
		"cursor": {`"cursor_field":"title",` + title, "cursor_field"},
		"index":  {`"indices":[{"columns":["title"]}],` + title, "indices"},
		"key":    {`"relations":[{"name":"author","type":"belongs_to","entity":"authors","foreign_key":"title"}],` + title, `relation "author"`},
	} {
		t.Run(name, func(t *testing.T) {
			tools, _ := authorWithTheSameName(t)
			mustOK(t, "add tags", tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: decodeEntity(t, "tags", tc.body)}))
			approve(t, tools, "p1", "update_entity", "tags")
			approve(t, tools, "p2", "delete_field", "tags.title")
			remove := func() protocol.Result {
				return tools.DeleteField(t.Context(), protocol.DeleteFieldArgs{Entity: "tags", Field: "title", PlanID: "p2"})
			}
			refusedNaming(t, remove(), tc.where, "update_entity")
			mustOK(t, "stop naming the field", tools.UpdateEntity(t.Context(), protocol.UpdateEntityArgs{Entity: decodeEntity(t, "tags", title), PlanID: "p1"}))
			mustOK(t, "delete it", remove())
		})
	}
}
