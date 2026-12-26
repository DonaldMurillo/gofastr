package live_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/kiln/freeze"
	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/protocol"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

type failAppendJournal struct {
	journal.Journal
	fail bool
}

func (f *failAppendJournal) Append(e journal.Entry) (int, error) {
	if f.fail {
		return 0, errors.New("disk full")
	}
	return f.Journal.Append(e)
}

func TestApplyRollsBackOnAppendFailure(t *testing.T) {
	fj := &failAppendJournal{Journal: journal.NewMemory()}
	l, _ := newTestLive(t, fj)
	applyEdit(t, l, "1", journal.OpAddEntity, journal.AddEntityPayload{Entity: &world.Entity{
		Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}},
	}})
	fj.fail = true
	if err := l.Apply(newEntry(t, "2", time.Now().Add(time.Second), journal.KindWorldEdit, journal.OpAddEntity,
		journal.AddEntityPayload{Entity: &world.Entity{Name: "comments", Fields: []world.Field{{Name: "body", Type: "string"}}}})); err == nil {
		t.Fatal("expected Apply to fail")
	}
	sess := l.Session()
	if sess.World.Entities["comments"] != nil || sess.World.Entities["posts"] == nil {
		t.Error("rollback left session inconsistent with journal")
	}
}

func TestRefusedDeleteKeepsCRUDRows(t *testing.T) {
	tools, d := oneConnLive(t)
	linkedWorld(t, tools)
	if _, err := d.Exec(`INSERT INTO authors (id, name) VALUES ('crud-1', 'kept')`); err != nil {
		t.Fatal(err)
	}
	approve(t, tools, "p1", "delete_entity", "authors")
	if r := tools.DeleteEntity(t.Context(), protocol.DeleteEntityArgs{Name: "authors", PlanID: "p1"}); r.OK {
		t.Fatalf("referenced delete succeeded: %+v", r)
	}
	if count(t, d, `SELECT count(*) FROM authors WHERE id = 'crud-1'`) != 1 || count(t, d, `SELECT count(*) FROM books`) != 1 {
		t.Fatal("refused delete lost rows")
	}
}

func TestDeleteSeededEntityFreezes(t *testing.T) {
	l, d := newTestLive(t, journal.NewMemory())
	tools, ctx := protocol.New(l), t.Context()
	mustOK(t, "set_app_config", tools.SetAppConfig(ctx, protocol.SetAppConfigArgs{Config: world.AppConfig{Name: "app", Module: "example.com/app"}}))
	for _, name := range []string{"posts", "tags"} {
		mustOK(t, "add_entity", tools.AddEntity(ctx, protocol.AddEntityArgs{Entity: &world.Entity{Name: name, Fields: []world.Field{{Name: "title", Type: "string"}}}}))
		mustOK(t, "add_seed", tools.AddSeed(ctx, protocol.AddSeedArgs{Seed: &world.Seed{Entity: name, Rows: []map[string]any{{"title": "hi"}}}}))
		mustOK(t, "add_hook", tools.AddHook(ctx, protocol.AddHookArgs{Hook: &world.Hook{
			ID: name + "_title", Entity: name, When: "before_create",
			Action: world.Action{Kind: world.ActionValidate, Params: map[string]any{"expression": `entity.title != ""`, "message": "title required"}},
		}}))
	}
	deleteEntity(t, tools, "posts")
	var seeds []*world.Seed
	var hooks []*world.Hook
	var specErr error
	l.ReadSession(func(s *journal.Session) {
		seeds, hooks = s.World.Seeds, s.World.Hooks
		_, specErr = freeze.AppSpecYAML(s.World)
	})
	if len(seeds) != 1 || seeds[0].Entity != "tags" || len(hooks) != 1 || hooks[0].Entity != "tags" || specErr != nil {
		t.Fatalf("after delete: seeds=%v hooks=%v specErr=%v", seeds, hooks, specErr)
	}
	mustOK(t, "undo", tools.Undo(ctx, protocol.UndoArgs{}))
	l.ReadSession(func(s *journal.Session) { seeds, hooks = s.World.Seeds, s.World.Hooks })
	if len(seeds) != 2 || len(hooks) != 2 || count(t, d, `SELECT count(*) FROM posts`) != 1 {
		t.Fatalf("after undo: seeds=%d hooks=%d", len(seeds), len(hooks))
	}
}

func TestRefusedEntryLeavesPlanUnspent(t *testing.T) {
	l, _ := newTestLive(t, journal.NewMemory())
	approve(t, protocol.New(l), "p1", "delete_hook", "h1")
	del := newEntry(t, "d1", time.Now(), journal.KindWorldEdit, journal.OpDeleteHook, journal.DeleteHookPayload{ID: "h1", PlanID: "p1"})
	if err := l.Apply(del); err == nil {
		t.Fatal("delete_hook of absent hook applied")
	}
	l.ReadSession(func(sess *journal.Session) {
		if len(sess.Consumed["p1"]) != 0 {
			t.Errorf("plan spent on refusal: %v", sess.Consumed)
		}
	})
}

// --- Refusal wording, conflict detection, and wrong entity specs ---

func authorWithTheSameName(t *testing.T) (*protocol.Tools, *sql.DB) {
	t.Helper()
	tools, d := oneConnLive(t)
	for _, e := range []*world.Entity{&authorsEntity, note(func(*world.Entity) {})} {
		mustOK(t, "add_entity "+e.Name, tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: e}))
	}
	for _, q := range []string{
		`INSERT INTO authors (id, name) VALUES ('a1', 'secret'), ('a2', 'secret')`,
		`INSERT INTO notes (id, author_id) VALUES ('n1', 'a1')`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return tools, d
}

func decodeEntity(t *testing.T, name, body string) *world.Entity {
	t.Helper()
	e := world.Entity{Name: name}
	if err := json.Unmarshal([]byte("{"+body+"}"), &e); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	return &e
}

func refusedNaming(t *testing.T, r protocol.Result, names, hint string) {
	t.Helper()
	if r.OK || (r.Kind != "validation" && r.Kind != "conflict") || !strings.Contains(r.Error, names) || !strings.Contains(r.Hint, hint) {
		t.Errorf("refusal = %+v, want validation/conflict naming %s with hint %q", r, names, hint)
	}
}

func TestRowsRefusalTellsTheAgentWhatToChange(t *testing.T) {
	uniqueName := authorsEntity
	uniqueName.Fields = []world.Field{{Name: "name", Type: "string", Unique: true}}
	for _, tc := range []struct {
		name, want string
		edit       func(*testing.T, *protocol.Tools) protocol.Result
	}{
		{"unique over repeated values", "authors.name", func(t *testing.T, tools *protocol.Tools) protocol.Result {
			approve(t, tools, "p1", "update_entity", "authors")
			return tools.UpdateEntity(t.Context(), protocol.UpdateEntityArgs{Entity: &uniqueName, PlanID: "p1"})
		}},
		{"delete of an entity rows point at", "still point at", func(t *testing.T, tools *protocol.Tools) protocol.Result {
			approve(t, tools, "p1", "delete_entity", "authors")
			return tools.DeleteEntity(t.Context(), protocol.DeleteEntityArgs{Name: "authors", PlanID: "p1"})
		}},
		{"seed naming no parent", "does not exist", func(t *testing.T, tools *protocol.Tools) protocol.Result {
			return tools.AddSeed(t.Context(), protocol.AddSeedArgs{Seed: &world.Seed{
				Entity: "notes", Rows: []map[string]any{{"title": "secret", "author_id": "nobody"}},
			}})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tools, d := authorWithTheSameName(t)
			before := databaseOf(t, d)
			r := tc.edit(t, tools)
			if r.OK || r.Kind != "validation" || !strings.Contains(r.Error, tc.want) || r.Hint == "" {
				t.Errorf("refusal = %+v, want validation saying %q", r, tc.want)
			}
			if strings.Contains(r.Error+r.Hint, "secret") {
				t.Errorf("refusal leaked row value: %+v", r)
			}
			if after := databaseOf(t, d); after != before {
				t.Errorf("refused edit changed DB")
			}
		})
	}
}

func TestRepeatedNamesAnswerConflict(t *testing.T) {
	field := func(name string) world.Field { return world.Field{Name: name, Type: "string"} }
	addField := func(name string) func(*testing.T, *protocol.Tools) protocol.Result {
		return func(t *testing.T, tools *protocol.Tools) protocol.Result {
			return tools.AddField(t.Context(), protocol.AddFieldArgs{Entity: "authors", Field: field(name)})
		}
	}
	addEntity := func(e world.Entity) func(*testing.T, *protocol.Tools) protocol.Result {
		return func(t *testing.T, tools *protocol.Tools) protocol.Result {
			return tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: &e})
		}
	}
	for name, tc := range map[string]struct {
		edit func(*testing.T, *protocol.Tools) protocol.Result
		want string
	}{
		"add_field in another case":       {addField("Name"), "authors.name"},
		"add_field over the id":           {addField("ID"), "ID"},
		"add_field over a timestamp":      {addField("Created_At"), "created_at"},
		"add_entity with a repeat":        {addEntity(world.Entity{Name: "tags", Fields: []world.Field{field("a"), field("a")}}), "tags.a"},
		"add_entity in another case":      {addEntity(world.Entity{Name: "tags", Fields: []world.Field{field("a"), field("A")}}), "tags.a"},
		"add_entity name in another case": {addEntity(world.Entity{Name: "Authors", Fields: []world.Field{field("a")}}), `"authors"`},
		"add_entity on a used table":      {addEntity(world.Entity{Name: "tags", Table: "authors", Fields: []world.Field{field("a")}}), `"authors"`},
		"update_entity in another case": {func(t *testing.T, tools *protocol.Tools) protocol.Result {
			approve(t, tools, "p1", "update_entity", "authors")
			return tools.UpdateEntity(t.Context(), protocol.UpdateEntityArgs{
				Entity: &world.Entity{Name: "authors", Fields: []world.Field{field("name"), field("NAME")}}, PlanID: "p1",
			})
		}, "authors.name"},
	} {
		t.Run(name, func(t *testing.T) {
			tools, d := authorWithTheSameName(t)
			before := databaseOf(t, d)
			if r := tc.edit(t, tools); r.OK || r.Kind != "conflict" || !strings.Contains(r.Error, tc.want) || r.Hint == "" {
				t.Errorf("refusal = %+v, want conflict naming %s", r, tc.want)
			}
			if databaseOf(t, d) != before {
				t.Errorf("refused edit changed DB")
			}
		})
	}
}

func checkUnusableField(t *testing.T, field world.Field, hint string, edit func(*protocol.Tools) protocol.Result) {
	t.Helper()
	tools, d := authorWithTheSameName(t)
	before := databaseOf(t, d)
	if r := edit(tools); r.OK || r.Kind != "validation" || !strings.Contains(r.Error, `"`+field.Name+`"`) || !strings.Contains(r.Hint, hint) {
		t.Errorf("refusal = %+v, want validation naming %q with hint %q", r, field.Name, hint)
	}
	if databaseOf(t, d) != before {
		t.Errorf("refused edit changed DB")
	}
}

func TestUnusableFieldAnswersValidation(t *testing.T) {
	types := strings.Join(entity.FieldTypeNames(), ", ")
	const letters = "starts with a letter or _"
	for name, tc := range map[string]struct {
		field world.Field
		hint  string
	}{
		"unknown type":      {world.Field{Name: "a", Type: "zzz"}, types},
		"space in the name": {world.Field{Name: "a b", Type: "string"}, letters},
		"dash in the name":  {world.Field{Name: "a-b", Type: "string"}, letters},
		"dot in the name":   {world.Field{Name: "a.b", Type: "string"}, letters},
		"leading digit":     {world.Field{Name: "1a", Type: "string"}, letters},
	} {
		for tool, edit := range map[string]func(*protocol.Tools) protocol.Result{
			"add_field": func(tools *protocol.Tools) protocol.Result {
				return tools.AddField(t.Context(), protocol.AddFieldArgs{Entity: "authors", Field: tc.field})
			},
			"add_entity": func(tools *protocol.Tools) protocol.Result {
				return tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: &world.Entity{Name: "tags", Fields: []world.Field{tc.field}}})
			},
			"update_entity": func(tools *protocol.Tools) protocol.Result {
				approve(t, tools, "p1", "update_entity", "authors")
				return tools.UpdateEntity(t.Context(), protocol.UpdateEntityArgs{Entity: &world.Entity{Name: "authors", Fields: []world.Field{tc.field}}, PlanID: "p1"})
			},
		} {
			t.Run(tool+"/"+name, func(t *testing.T) { checkUnusableField(t, tc.field, tc.hint, edit) })
		}
	}
}

var wrongEntities = map[string]struct{ wrong, names, hint, right string }{
	"enum without values":                            {`"fields":[{"name":"state","type":"enum"}]`, `"state"`, "values", `"fields":[{"name":"state","type":"enum","values":["open"]}]`},
	"relation field without a target":                {`"fields":[{"name":"author","type":"relation"}]`, `"author"`, "to", `"fields":[{"name":"author","type":"relation","to":"authors"}]`},
	"unknown auto_generate":                          {`"fields":[{"name":"at","type":"timestamp","auto_generate":"now"}]`, `"now"`, "uuid, timestamp or increment", `"fields":[{"name":"at","type":"timestamp","auto_generate":"timestamp"}]`},
	"default of another type":                        {`"fields":[{"name":"n","type":"int","default":"many"}]`, `"n" has the default many`, "or leave it out", `"fields":[{"name":"n","type":"int","default":3}]`},
	"default outside the values":                     {`"fields":[{"name":"state","type":"enum","values":["open"],"default":"done"}]`, `"state" has the default done`, "values", `"fields":[{"name":"state","type":"enum","values":["open"],"default":"open"}]`},
	"default a decimal cannot hold":                  {`"fields":[{"name":"price","type":"decimal","default":"cheap"}]`, `"price" has the default cheap`, "or leave it out", `"fields":[{"name":"price","type":"decimal","default":5}]`},
	"key type no id can name":                        {`"fields":[{"name":"id","type":"json"}]`, `"id"`, "uuid", `"fields":[{"name":"id","type":"uuid","auto_generate":"uuid"}]`},
	"relation of an unknown type":                    {`"fields":[],"relations":[{"name":"author","type":"owned_by","entity":"authors"}]`, `"owned_by"`, "belongs_to", `"fields":[],"relations":[{"name":"author","type":"belongs_to","entity":"authors"}]`},
	"foreign key that is no field":                   {`"fields":[],"relations":[{"name":"author","type":"belongs_to","entity":"authors","foreign_key":"author_id"}]`, `"author_id"`, "add that field", `"fields":[{"name":"author_id","type":"string"}],"relations":[{"name":"author","type":"belongs_to","entity":"authors","foreign_key":"author_id"}]`},
	"pivot without its columns":                      {`"fields":[],"relations":[{"name":"authors","type":"many_to_many","entity":"authors","through":"tag_authors"}]`, `"authors"`, "local_key", `"fields":[],"relations":[{"name":"authors","type":"many_to_many","entity":"authors","through":"tag_authors","local_key":"tag_id","foreign_key_target":"author_id"}]`},
	"relation named like a field":                    {`"fields":[{"name":"author","type":"string"}],"relations":[{"name":"author","type":"has_many","entity":"authors"}]`, `"author"`, "rename", `"fields":[{"name":"author","type":"string"}],"relations":[{"name":"writers","type":"has_many","entity":"authors"}]`},
	"table name with a space":                        {`"table":"my tags","fields":[]`, `"my tags"`, "set table", `"table":"my_tags","fields":[]`},
	"table of another database":                      {`"table":"shop.tags","fields":[]`, `"shop.tags"`, "set table", `"table":"main.tags","fields":[]`},
	"table name SQLite keeps":                        {`"table":"SQLite_tags","fields":[]`, `"SQLite_tags"`, "sqlite_", `"table":"tags_sqlite","fields":[]`},
	"owner_field with a space":                       {`"owner_field":"user id","fields":[]`, `"user id"`, "user_id", `"owner_field":"user_id","fields":[]`},
	"owner_field with a dot":                         {`"owner_field":"user.id","fields":[]`, `"user.id"`, "user_id", `"owner_field":"user_id","fields":[]`},
	"cross_owner_read without an owner":              {`"cross_owner_read":"tags:read:any","fields":[]`, "cross_owner_read", "owner_field", `"cross_owner_read":"tags:read:any","owner_field":"user_id","fields":[]`},
	"search on no field":                             {`"search_fields":["label"],"fields":[{"name":"title","type":"string"}]`, `search_fields names "label"`, "id, title, created_at", `"search_fields":["title"],"fields":[{"name":"title","type":"string"}]`},
	"search on a number":                             {`"search_fields":["n"],"fields":[{"name":"n","type":"int"}]`, `search_fields names "n"`, "string and text", `"search_fields":["n"],"fields":[{"name":"n","type":"text"}]`},
	"cursor on no field":                             {`"cursor_field":"rank","fields":[]`, `cursor_field names "rank"`, "created_at", `"cursor_field":"created_at","fields":[]`},
	"cursors on no field":                            {`"cursor_fields":["created_at","rank"],"fields":[]`, `cursor_fields names "rank"`, "add that field", `"cursor_fields":["created_at","rank"],"fields":[{"name":"rank","type":"int","required":true}]`},
	"cursor on an optional field":                    {`"cursor_field":"rank","fields":[{"name":"rank","type":"int"}]`, `cursor_field names "rank"`, "required", `"cursor_field":"rank","fields":[{"name":"rank","type":"int","required":true}]`},
	"cursor named twice":                             {`"cursor_fields":["id","id"],"fields":[]`, `"id" twice`, "once", `"cursor_fields":["id"],"fields":[]`},
	"index on no field":                              {`"indices":[{"columns":["label"]}],"fields":[{"name":"title","type":"string"}]`, `indices names "label"`, "add that field", `"indices":[{"columns":["title"]}],"fields":[{"name":"title","type":"string"}]`},
	"index name with a space":                        {`"indices":[{"name":"by title","columns":["title"]}],"fields":[{"name":"title","type":"string"}]`, `"by title"`, "index name", `"indices":[{"name":"by_title","columns":["title"]}],"fields":[{"name":"title","type":"string"}]`},
	"two indexes with one name":                      {`"indices":[{"name":"i","columns":["a"]},{"name":"i","columns":["b"]}],"fields":[{"name":"a","type":"string"},{"name":"b","type":"string"}]`, "named i", "name", `"indices":[{"name":"i","columns":["a"]},{"columns":["b"]}],"fields":[{"name":"a","type":"string"},{"name":"b","type":"string"}]`},
	"index without columns":                          {`"indices":[{"name":"i","columns":[]}],"fields":[{"name":"title","type":"string"}]`, `index "i" names no columns`, "in columns", `"indices":[{"name":"i","columns":["title"]}],"fields":[{"name":"title","type":"string"}]`},
	"index column named twice":                       {`"indices":[{"columns":["title","title"]}],"fields":[{"name":"title","type":"string"}]`, `"title" twice`, "once", `"indices":[{"columns":["title"]}],"fields":[{"name":"title","type":"string"}]`},
	"index name SQLite keeps":                        {`"indices":[{"name":"sqlite_i","columns":["title"]}],"fields":[{"name":"title","type":"string"}]`, `"sqlite_i"`, "sqlite_", `"indices":[{"name":"i","columns":["title"]}],"fields":[{"name":"title","type":"string"}]`},
	"index named like a table":                       {`"indices":[{"name":"authors","columns":["title"]}],"fields":[{"name":"title","type":"string"}]`, "a table named authors", "differently", `"indices":[{"name":"by_title","columns":["title"]}],"fields":[{"name":"title","type":"string"}]`},
	"relation without an entity":                     {`"fields":[],"relations":[{"name":"writers","type":"has_many"}]`, `"writers" names no entity`, "in entity", `"fields":[],"relations":[{"name":"writers","type":"has_many","entity":"authors"}]`},
	"pivot to an entity that is not there":           {`"fields":[],"relations":[{"name":"labels","type":"many_to_many","entity":"labels","through":"pairs","local_key":"a_id","foreign_key_target":"b_id"}]`, `"labels" needs entity "labels"`, "add that entity first", `"fields":[],"relations":[{"name":"labels","type":"many_to_many","entity":"authors","through":"pairs","local_key":"a_id","foreign_key_target":"b_id"}]`},
	"pivot SQLite keeps":                             {`"fields":[],"relations":[{"name":"writers","type":"many_to_many","entity":"authors","through":"sqlite_pairs","local_key":"a_id","foreign_key_target":"b_id"}]`, `"writers"`, "sqlite_", `"fields":[],"relations":[{"name":"writers","type":"many_to_many","entity":"authors","through":"pairs","local_key":"a_id","foreign_key_target":"b_id"}]`},
	"pivot in an entity's table without its columns": {`"fields":[],"relations":[{"name":"writers","type":"many_to_many","entity":"authors","through":"authors","local_key":"a_id","foreign_key_target":"id"}]`, `entity "authors", which has no field "a_id"`, "no entity uses in through", `"fields":[],"relations":[{"name":"writers","type":"many_to_many","entity":"authors","through":"pairs","local_key":"a_id","foreign_key_target":"b_id"}]`},
	"pivot in an entity's table spelled otherwise":   {`"fields":[],"relations":[{"name":"writers","type":"many_to_many","entity":"authors","through":"main.authors","local_key":"name","foreign_key_target":"id"}]`, `"main.authors"`, "spell through", `"fields":[],"relations":[{"name":"writers","type":"many_to_many","entity":"authors","through":"authors","local_key":"name","foreign_key_target":"id"}]`},
	"pattern that is no expression":                  {`"fields":[{"name":"code","type":"string","pattern":"(a"}]`, `"code" has the pattern "(a"`, "regexp", `"fields":[{"name":"code","type":"string","pattern":"(a)"}]`},
	"file field file storage cannot name":            {`"fields":[{"name":"con","type":"file"}]`, `"con"`, "rename it", `"fields":[{"name":"icon","type":"file"}]`},
	"camelCase over a runtime column":                {`"fields":[{"name":"createdAt","type":"timestamp"}]`, `"createdAt" and "created_at"`, "leave out one", `"fields":[]`},
	"two spellings of one JSON name":                 {`"fields":[{"name":"first_name","type":"string"},{"name":"firstName","type":"string"}]`, `"first_name" and "firstName"`, "rename", `"fields":[{"name":"first_name","type":"string"}]`},
}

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
				if databaseOf(t, d) != before {
					t.Errorf("refused edit changed DB")
				}
				mustOK(t, "put right", send(t, tools, tc.right))
			})
		}
	}
}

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
				{"items", `"fields":[],"relations":[{"name":"labels","type":"many_to_many","entity":"labels","through":"item_labels","local_key":"a_id","foreign_key_target":"b_id"},{"name":"writers","type":"many_to_many","entity":"authors","through":"pairs","local_key":"a_id","foreign_key_target":"b_id"}]`},
			} {
				mustOK(t, "add "+e.name, add(e.name, e.body)(t, tools))
			}
			before := databaseOf(t, d)
			r := tc.edit(t, tools)
			refusedNaming(t, r, tc.names, tc.hint)
			if strings.Contains(r.Error+r.Hint, "secret") || databaseOf(t, d) != before {
				t.Errorf("leaked secret or changed DB: %+v", r)
			}
		})
	}
}

func TestWrongFieldNamesWhatToChange(t *testing.T) {
	for name, tc := range map[string]struct {
		wrong       world.Field
		names, hint string
		right       world.Field
	}{
		"enum without values":             {world.Field{Name: "state", Type: "enum"}, `"state"`, "values", world.Field{Name: "state", Type: "enum", Values: []string{"open"}}},
		"default of another type":         {world.Field{Name: "n", Type: "int", Default: "many"}, "the default many", "or leave it out", world.Field{Name: "n", Type: "int"}},
		"pattern that is no expression":   {world.Field{Name: "code", Type: "string", Pattern: "[a"}, `the pattern "[a"`, "regexp", world.Field{Name: "code", Type: "string", Pattern: "[a]"}},
		"camelCase over a runtime column": {world.Field{Name: "updatedAt", Type: "timestamp"}, `"updated_at"`, "rename", world.Field{Name: "edited_at", Type: "timestamp"}},
	} {
		t.Run(name, func(t *testing.T) {
			tools, _ := authorWithTheSameName(t)
			add := func(f world.Field) protocol.Result {
				return tools.AddField(t.Context(), protocol.AddFieldArgs{Entity: "authors", Field: f})
			}
			refusedNaming(t, add(tc.wrong), tc.names, tc.hint)
			mustOK(t, "put right", add(tc.right))
		})
	}
}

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
			mustOK(t, "stop naming", tools.UpdateEntity(t.Context(), protocol.UpdateEntityArgs{Entity: decodeEntity(t, "tags", title), PlanID: "p1"}))
			mustOK(t, "delete", remove())
		})
	}
}
