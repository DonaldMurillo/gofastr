package live_test

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	"github.com/DonaldMurillo/gofastr/kiln/db"
	"github.com/DonaldMurillo/gofastr/kiln/freeze"
	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/live"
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

func TestAddSeedUniqueRefusalHint(t *testing.T) {
	tools, d := oneConnLive(t)
	ent := &world.Entity{Name: "tags", Fields: []world.Field{{Name: "slug", Type: "string", Unique: true}}}
	mustOK(t, "add_entity tags", tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: ent}))
	before := databaseOf(t, d)
	r := tools.AddSeed(t.Context(), protocol.AddSeedArgs{Seed: &world.Seed{
		Entity: "tags",
		Rows:   []map[string]any{{"slug": "secret"}, {"slug": "secret"}},
	}})
	if r.OK || r.Kind != "validation" || !strings.Contains(r.Error, "tags.slug") {
		t.Fatalf("refusal = %+v, want validation error naming tags.slug", r)
	}
	if strings.Contains(r.Hint, "without the unique") || !strings.Contains(r.Hint, "add_seed") {
		t.Errorf("hint = %q, want add_seed guidance without schema-edit wording", r.Hint)
	}
	if strings.Contains(r.Error+r.Hint, "secret") {
		t.Errorf("refusal leaks row value: %+v", r)
	}
	if after := databaseOf(t, d); after != before {
		t.Errorf("refused seed left\n%s\nit was\n%s", after, before)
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

// --- Poison entry & boot-safety tests ---

func applyNoPanic(t *testing.T, l *live.Live, e journal.Entry, label string) error {
	t.Helper()
	var err error
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("SECURITY: %s panicked: %v", label, r)
		}
	}()
	err = l.Apply(e)
	return err
}

func assertApplyPoisonDoesNotWedge(t *testing.T, poison journal.Entry, countRemaining func(*world.World) int, label string) {
	t.Helper()
	l, _ := newTestLive(t, journal.NewMemory())
	applyEdit(t, l, "1", journal.OpAddEntity, journal.AddEntityPayload{Entity: &world.Entity{
		Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}},
	}})
	_ = applyNoPanic(t, l, poison, "Apply "+label)
	if got := countRemaining(l.Session().World); got != 0 {
		t.Errorf("poison %s survived in world: %d", label, got)
	}
	if n, _ := l.Journal().Len(); n != 1 {
		t.Errorf("journal len = %d, want 1", n)
	}
	follow := newEntry(t, "3", time.Now().Add(2*time.Second), journal.KindWorldEdit, journal.OpAddEntity,
		journal.AddEntityPayload{Entity: &world.Entity{Name: "comments", Fields: []world.Field{{Name: "body", Type: "string"}}}})
	if err := applyNoPanic(t, l, follow, "follow-up after "+label); err != nil {
		t.Fatalf("follow-up Apply: %v", err)
	}
	if _, ok := l.Session().World.Entities["comments"]; !ok {
		t.Error("comments entity missing after follow-up")
	}
}

func assertNewSurvivesPoisonJournal(t *testing.T, label string, entries ...journal.Entry) {
	t.Helper()
	j := journal.NewMemory()
	for _, e := range entries {
		if _, err := j.Append(e); err != nil {
			t.Fatal(err)
		}
	}
	d := sqltest.OpenMemory(t)
	var l *live.Live
	var nErr error
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("SECURITY: live.New panicked on %s: %v", label, r)
			}
		}()
		l, nErr = live.New(j, func() *framework.App { return framework.NewApp(framework.WithDB(d)) })
	}()
	if nErr != nil {
		return
	}
	follow := newEntry(t, "follow", time.Now().Add(3*time.Second), journal.KindWorldEdit, journal.OpAddEntity,
		journal.AddEntityPayload{Entity: &world.Entity{Name: "comments", Fields: []world.Field{{Name: "body", Type: "string"}}}})
	if err := applyNoPanic(t, l, follow, "Apply after booting "+label); err != nil {
		t.Fatalf("Apply after boot: %v", err)
	}
}

func TestApplyPoisonRouteDoesNotWedge(t *testing.T) {
	poison := newEntry(t, "2", time.Now().Add(time.Second), journal.KindWorldEdit, journal.OpAddRoute,
		journal.AddRoutePayload{Route: &world.Route{Method: "GET", Path: "posts"}})
	assertApplyPoisonDoesNotWedge(t, poison, func(w *world.World) int { return len(w.Routes) }, "add_route")
}

func TestNewSurvivesPoisonRouteJournal(t *testing.T) {
	poison := newEntry(t, "1", time.Now(), journal.KindWorldEdit, journal.OpAddRoute,
		journal.AddRoutePayload{Route: &world.Route{Method: "GET", Path: "posts"}})
	assertNewSurvivesPoisonJournal(t, "poison route", poison)
}

func TestApplyPoisonPageDoesNotWedge(t *testing.T) {
	poison := newEntry(t, "2", time.Now().Add(time.Second), journal.KindWorldEdit, journal.OpAddPage,
		journal.AddPagePayload{Page: &world.Page{Path: "/users/{id}", Tree: world.Node{Kind: "div"}}})
	assertApplyPoisonDoesNotWedge(t, poison, func(w *world.World) int { return len(w.Pages) }, "add_page")
}

func TestNewSurvivesPoisonPageJournal(t *testing.T) {
	poison := newEntry(t, "1", time.Now(), journal.KindWorldEdit, journal.OpAddPage,
		journal.AddPagePayload{Page: &world.Page{Path: "/users/{id}", Tree: world.Node{Kind: "div"}}})
	assertNewSurvivesPoisonJournal(t, "poison page", poison)
}

func TestNewSurvivesCollisionJournal(t *testing.T) {
	ent := newEntry(t, "1", time.Now(), journal.KindWorldEdit, journal.OpAddEntity,
		journal.AddEntityPayload{Entity: &world.Entity{Name: "posts", Table: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}}})
	page := newEntry(t, "2", time.Now().Add(time.Second), journal.KindWorldEdit, journal.OpAddPage,
		journal.AddPagePayload{Page: &world.Page{Path: "/api/posts", Tree: world.Node{Kind: "div"}}})
	assertNewSurvivesPoisonJournal(t, "entity/page collision", ent, page)
}

func TestFallbackHTMLCarriesNoSniff(t *testing.T) {
	l, err := live.New(journal.NewMemory(), func() *framework.App { return framework.NewApp() })
	if err != nil {
		t.Fatal(err)
	}
	l.SetFallbackHTML("<!DOCTYPE html><html><body>host page</body></html>")
	req := httptest.NewRequest(http.MethodGet, "/nothing-here", nil)
	req.Header.Set("Accept", "text/html")
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, req)
	res := rec.Result()
	if res.StatusCode != http.StatusOK || !strings.Contains(rec.Body.String(), "host page") ||
		res.Header.Get("Content-Type") != "text/html; charset=utf-8" || res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("fallback headers/body = %d %v %q", res.StatusCode, res.Header, rec.Body.String())
	}
}

// --- Ephemeral DB lifecycle & session isolation ---

type dbHandle struct {
	path    string
	factory func() *framework.App
}

func newDBHandle(t *testing.T) *dbHandle {
	t.Helper()
	d, cleanup, err := db.EphemeralSQLite("kiln-sess")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	return &dbHandle{
		path:    db.PathFor(d),
		factory: func() *framework.App { return framework.NewApp(framework.WithDB(d)) },
	}
}

func bootSeededPosts(t *testing.T, j journal.Journal, d *dbHandle, marker string) (*live.Live, *protocol.Tools) {
	t.Helper()
	l, err := live.New(j, d.factory)
	if err != nil {
		t.Fatalf("live.New: %v", err)
	}
	tools := protocol.New(l)
	mustOK(t, "add_entity", tools.AddEntity(t.Context(), protocol.AddEntityArgs{
		Entity: &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}},
	}))
	mustOK(t, "add_seed", tools.AddSeed(t.Context(), protocol.AddSeedArgs{
		Seed: &world.Seed{Entity: "posts", Rows: []map[string]any{{"title": marker}}},
	}))
	return l, tools
}

func postMarkerVisible(t *testing.T, l *live.Live, marker string) bool {
	t.Helper()
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/posts", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/posts = %d %s", rec.Code, rec.Body.String())
	}
	return strings.Contains(rec.Body.String(), marker)
}

func assertNoGhostSeedInJournal(t *testing.T, l *live.Live) {
	t.Helper()
	l.ReadSession(func(sess *journal.Session) {
		for _, s := range sess.World.Seeds {
			if s != nil && s.Entity == "ghost" {
				t.Error("SECURITY: refused ghost seed in world")
			}
		}
	})
	entries, err := l.Journal().Read()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Kind == journal.KindWorldEdit && e.Op == journal.OpAddSeed {
			var p journal.AddSeedPayload
			if e.Decode(&p) == nil && p.Seed != nil && p.Seed.Entity == "ghost" {
				t.Error("SECURITY: refused ghost seed persisted in journal")
			}
		}
	}
}

func checkResetLeavesNoStale(t *testing.T, marker string, step func(*testing.T, *protocol.Tools)) {
	t.Helper()
	l, tools := bootSeededPosts(t, journal.NewMemory(), newDBHandle(t), marker)
	if !postMarkerVisible(t, l, marker) {
		t.Fatal("marker not visible before mutation")
	}
	step(t, tools)
	if postMarkerVisible(t, l, marker) {
		t.Error("SECURITY: stale rows remained or resurrected")
	}
}

func TestResetLeavesNoStaleRowsInDB(t *testing.T) {
	const marker = "stale-row-from-old-world"
	reAddPosts := func(t *testing.T, tools *protocol.Tools) {
		mustOK(t, "re-add posts", tools.AddEntity(t.Context(), protocol.AddEntityArgs{
			Entity: &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}},
		}))
	}
	t.Run("reset_session then re-add serves empty table", func(t *testing.T) {
		checkResetLeavesNoStale(t, marker, func(t *testing.T, tools *protocol.Tools) {
			mustOK(t, "reset_session", tools.ResetSession(t.Context(), protocol.ResetSessionArgs{}))
			reAddPosts(t, tools)
		})
	})
	t.Run("undo of add_seed leaves no rows", func(t *testing.T) {
		checkResetLeavesNoStale(t, marker, func(t *testing.T, tools *protocol.Tools) {
			mustOK(t, "undo", tools.Undo(t.Context(), protocol.UndoArgs{}))
		})
	})
	t.Run("approved delete_entity then re-add serves empty table", func(t *testing.T) {
		checkResetLeavesNoStale(t, marker, func(t *testing.T, tools *protocol.Tools) {
			deleteEntity(t, tools, "posts")
			reAddPosts(t, tools)
		})
	})
	t.Run("reboot from journal rebuilds seeded rows", func(t *testing.T) {
		j, err := journal.OpenJSONL(filepath.Join(t.TempDir(), "session.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		defer j.Close()
		bootSeededPosts(t, j, newDBHandle(t), marker)
		l2, err := live.New(j, newDBHandle(t).factory)
		if err != nil {
			t.Fatalf("reboot live.New: %v", err)
		}
		if !postMarkerVisible(t, l2, marker) {
			t.Error("SECURITY: reboot failed to re-derive seeded rows")
		}
	})
}

func TestFailedSeedSideEffectRollsBack(t *testing.T) {
	l, err := live.New(journal.NewMemory(), newDBHandle(t).factory)
	if err != nil {
		t.Fatal(err)
	}
	tools := protocol.New(l)
	mustOK(t, "add_entity", tools.AddEntity(t.Context(), protocol.AddEntityArgs{
		Entity: &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}},
	}))
	res := tools.AddSeed(t.Context(), protocol.AddSeedArgs{Seed: &world.Seed{Entity: "ghost", Rows: []map[string]any{{"title": "x"}}}})
	if res.OK || res.Kind != "validation" {
		t.Fatalf("missing-entity seed = %+v, want validation refusal", res)
	}
	assertNoGhostSeedInJournal(t, l)
	mustOK(t, "chat", tools.Chat(t.Context(), protocol.ChatArgs{Role: "user", Text: "still alive"}))
}

func TestConcurrentWorldsShareNothing(t *testing.T) {
	a, b := newDBHandle(t), newDBHandle(t)
	if a.path == b.path {
		t.Fatalf("shared ephemeral DB path: %s", a.path)
	}
	bootSeededPosts(t, journal.NewMemory(), a, "world-a-row")
	lb, err := live.New(journal.NewMemory(), b.factory)
	if err != nil {
		t.Fatal(err)
	}
	mustOK(t, "add_entity B", protocol.New(lb).AddEntity(t.Context(), protocol.AddEntityArgs{
		Entity: &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}},
	}))
	if postMarkerVisible(t, lb, "world-a-row") {
		t.Error("SECURITY: world A rows visible in world B")
	}
}

func TestEphemeralCleanupRemovesWorld(t *testing.T) {
	d, cleanup, err := db.EphemeralSQLite("kiln-cleanup")
	if err != nil {
		t.Fatal(err)
	}
	path := db.PathFor(d)
	if path == "" {
		t.Fatal("PathFor empty")
	}
	if _, err := d.Exec(`CREATE TABLE residue (secret TEXT); INSERT INTO residue VALUES ('world-data')`); err != nil {
		t.Fatal(err)
	}
	cleanup()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("SECURITY: ephemeral DB %s survived cleanup (%v)", path, err)
	}
	cleanup()
}

// --- SSE event-kind header scrubbing ---

func readBufUntil(buf *bufio.Reader, body *[]byte, marker string, deadline time.Time) bool {
	for time.Now().Before(deadline) {
		b, err := buf.ReadByte()
		if err == io.EOF {
			return false
		}
		if err != nil {
			continue
		}
		*body = append(*body, b)
		if strings.Contains(string(*body), marker) {
			return true
		}
	}
	return false
}

func checkSSEScrubCase(t *testing.T, kind, summary, wantEvent string) {
	t.Helper()
	l, _ := newTestLive(t, journal.NewMemory())
	resp, cancel := openSSEStream(t, l)
	buf := bufio.NewReader(resp.Body)
	var body []byte
	deadline := time.Now().Add(3 * time.Second)
	if !readBufUntil(buf, &body, "event: ready", deadline) {
		t.Fatalf("stream never opened: %q", body)
	}
	l.Notify(kind, summary)
	if !readBufUntil(buf, &body, `"summary":"`+summary+`"`, deadline) {
		t.Fatalf("event never streamed: %q", body)
	}
	cancel()
	lines := strings.Split(strings.ReplaceAll(string(body), "\r", "\n"), "\n")
	for _, ln := range lines {
		if strings.HasPrefix(ln, "data: injected") || strings.HasPrefix(ln, "event: injected") {
			t.Errorf("injected SSE line %q in %q", ln, body)
		}
	}
	if wantEvent != "" && !slices.Contains(lines, wantEvent) {
		t.Errorf("missing clean event line %q in %q", wantEvent, body)
	}
}

func TestServeSSEScrubEventKind(t *testing.T) {
	for _, tc := range []struct{ name, kind, summary, wantEvent string }{
		{"clean kind streams intact", "world_edit", "clean-marker", "event: world_edit"},
		{"LF in kind cannot inject fields", "world_edit\ndata: injected", "lf-marker", ""},
		{"CR in kind cannot inject fields", "world_edit\rdata: injected", "cr-marker", ""},
		{"CRLF in kind cannot inject fields", "world_edit\r\ndata: injected", "crlf-marker", ""},
	} {
		t.Run(tc.name, func(t *testing.T) { checkSSEScrubCase(t, tc.kind, tc.summary, tc.wantEvent) })
	}
}

func libraryWorld(t *testing.T, tools *protocol.Tools) {
	t.Helper()
	for _, e := range []*world.Entity{
		{Name: "authors", Fields: []world.Field{{Name: "name", Type: "string"}, {Name: "handle", Type: "string", Required: true, Unique: true}}},
		{Name: "books", Fields: []world.Field{{Name: "title", Type: "string"}, {Name: "isbn", Type: "string", Required: true, Unique: true}, {Name: "author_id", Type: "uuid"}},
			Relations: []world.Relation{{Name: "author", Type: "belongs_to", Entity: "authors", ForeignKey: "author_id"}}},
	} {
		mustOK(t, "add_entity "+e.Name, tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: e}))
	}
	for _, s := range []*world.Seed{
		{Entity: "authors", Rows: []map[string]any{{"id": "a1", "name": "ada", "handle": "@ada"}}},
		{Entity: "books", Rows: []map[string]any{{"id": "b1", "title": "notes", "isbn": "1", "author_id": "a1"}}},
	} {
		mustOK(t, "add_seed "+s.Entity, tools.AddSeed(t.Context(), protocol.AddSeedArgs{Seed: s}))
	}
}

func linkedWorld(t *testing.T, tools *protocol.Tools) {
	t.Helper()
	for _, e := range []*world.Entity{
		{Name: "authors", Fields: []world.Field{{Name: "name", Type: "string"}}},
		{Name: "books", Fields: []world.Field{{Name: "title", Type: "string"}, {Name: "author_id", Type: "uuid"}},
			Relations: []world.Relation{{Name: "author", Type: "belongs_to", Entity: "authors", ForeignKey: "author_id"}}},
	} {
		mustOK(t, "add_entity "+e.Name, tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: e}))
	}
	for _, s := range []*world.Seed{
		{Entity: "authors", Rows: []map[string]any{{"id": "a1", "name": "ada"}}},
		{Entity: "books", Rows: []map[string]any{{"title": "notes", "author_id": "a1"}}},
	} {
		mustOK(t, "add_seed "+s.Entity, tools.AddSeed(t.Context(), protocol.AddSeedArgs{Seed: s}))
	}
}

func seedFixture(t *testing.T) (*protocol.Tools, *sql.DB) {
	t.Helper()
	l, d := newTestLive(t, journal.NewMemory())
	tools := protocol.New(l)
	mustOK(t, "add_entity", tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: &world.Entity{
		Name:   "posts",
		Fields: []world.Field{{Name: "title", Type: "string", Unique: true}, {Name: "body", Type: "string"}},
	}}))
	if _, err := d.Exec(`INSERT INTO posts (id, title) VALUES ('crud-1', 'kept')`); err != nil {
		t.Fatalf("crud row: %v", err)
	}
	return tools, d
}

// --- Auto-migration & field drops ---

func TestLiveAutoMigratesOnEntityAdd(t *testing.T) {
	tools, _ := oneConnLive(t)
	applyEdit(t, tools.Live(), "1", journal.OpAddEntity, journal.AddEntityPayload{Entity: &world.Entity{
		Name: "posts", Fields: []world.Field{{Name: "title", Type: "string", Required: true}},
	}})
	rec := httptest.NewRecorder()
	tools.Live().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/posts", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %q", rec.Code, rec.Body.String())
	}
}

func TestLiveAddsFieldColumn(t *testing.T) {
	tools, d := oneConnLive(t)
	applyEdit(t, tools.Live(), "1", journal.OpAddEntity, journal.AddEntityPayload{Entity: &world.Entity{
		Name: "posts", Fields: []world.Field{{Name: "title", Type: "string", Required: true}},
	}})
	applyEdit(t, tools.Live(), "2", journal.OpAddField, journal.AddFieldPayload{Entity: "posts", Field: world.Field{Name: "body", Type: "text"}})
	if cols := columnsOf(t, d, "posts"); !slices.Contains(cols, "body") {
		t.Errorf("expected body column, got %v", cols)
	}
}

func TestLiveStartsWithoutEntitiesIsHealthy(t *testing.T) {
	tools, _ := oneConnLive(t)
	rec := httptest.NewRecorder()
	tools.Live().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("expected 404 with no entities, got %d body=%q", rec.Code, rec.Body.String())
	}
}

func TestDeleteRequiredFieldFreesCreates(t *testing.T) {
	tools, d := oneConnLive(t)
	mustOK(t, "add_entity", tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: &world.Entity{
		Name: "posts", Fields: []world.Field{{Name: "title", Type: "string", Required: true}, {Name: "body", Type: "string", Required: true}},
	}}))
	mustOK(t, "add_seed", tools.AddSeed(t.Context(), protocol.AddSeedArgs{Seed: &world.Seed{
		Entity: "posts", Rows: []map[string]any{{"id": "p1", "title": "a", "body": "b"}},
	}}))
	approve(t, tools, "p1", "delete_field", "posts.body")
	mustOK(t, "delete_field", tools.DeleteField(t.Context(), protocol.DeleteFieldArgs{Entity: "posts", Field: "body", PlanID: "p1"}))
	if slices.Contains(columnsOf(t, d, "posts"), "body") {
		t.Error("deleted field column remained")
	}
	if _, err := d.Exec(`INSERT INTO posts (id, title) VALUES ('p2', 't')`); err != nil {
		t.Fatalf("create after delete_field: %v", err)
	}
	if n := count(t, d, `SELECT count(*) FROM posts WHERE id = 'p1' AND title = 'a'`); n != 1 {
		t.Error("pre-delete row lost")
	}
	checkConnRestored(t, d)
}

func TestDeleteUniqueFieldRebuildsTable(t *testing.T) {
	for _, tc := range []struct {
		name, entity, field, create, kept, keyed, keyedWhat, orphan string
	}{
		{
			"parent", "authors", "handle",
			`INSERT INTO authors (id, name) VALUES ('a2', 'bo')`,
			`SELECT count(*) FROM authors WHERE id = 'a1' AND name = 'ada'`,
			`SELECT count(*) FROM pragma_foreign_key_list('books') WHERE "table" = 'authors'`, "foreign keys to authors",
			`INSERT INTO books (id, title, isbn, author_id) VALUES ('b2', 'x', '2', 'nobody')`,
		},
		{
			"child", "books", "isbn",
			`INSERT INTO books (id, title, author_id) VALUES ('b2', 'x', 'a1')`,
			`SELECT count(*) FROM books WHERE id = 'b1' AND author_id = 'a1'`,
			`SELECT count(*) FROM sqlite_master WHERE type = 'index' AND tbl_name = 'books' AND sql LIKE '%author_id%'`, "indexes on author_id",
			`INSERT INTO books (id, title, author_id) VALUES ('b3', 'y', 'nobody')`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tools, d := oneConnLive(t)
			libraryWorld(t, tools)
			approve(t, tools, "p1", "delete_field", tc.entity+"."+tc.field)
			mustOK(t, "delete_field", tools.DeleteField(t.Context(), protocol.DeleteFieldArgs{Entity: tc.entity, Field: tc.field, PlanID: "p1"}))
			if slices.Contains(columnsOf(t, d, tc.entity), tc.field) {
				t.Error("deleted column remained")
			}
			if _, err := d.Exec(tc.create); err != nil {
				t.Fatalf("create: %v", err)
			}
			if count(t, d, tc.kept) != 1 || count(t, d, tc.keyed) != 1 {
				t.Errorf("kept or %s check failed", tc.keyedWhat)
			}
			if _, err := d.Exec(tc.orphan); err == nil {
				t.Error("orphan insert accepted")
			}
			checkConnRestored(t, d)
		})
	}
}

func TestUpdateEntityRelaxesColumns(t *testing.T) {
	tools, d := oneConnLive(t)
	mustOK(t, "add_entity", tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: &world.Entity{
		Name: "posts", Fields: []world.Field{{Name: "title", Type: "string", Required: true}, {Name: "body", Type: "string", Required: true}},
	}}))
	mustOK(t, "add_seed", tools.AddSeed(t.Context(), protocol.AddSeedArgs{Seed: &world.Seed{
		Entity: "posts", Rows: []map[string]any{{"id": "p1", "title": "a", "body": "b"}},
	}}))
	updateEntity(t, tools, &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}})
	if slices.Contains(columnsOf(t, d, "posts"), "body") {
		t.Error("removed field remained")
	}
	if _, err := d.Exec(`INSERT INTO posts (id) VALUES ('p2')`); err != nil {
		t.Fatalf("create without optional title: %v", err)
	}
	if count(t, d, `SELECT count(*) FROM posts WHERE id = 'p1' AND title = 'a'`) != 1 {
		t.Error("pre-update row lost")
	}
	checkConnRestored(t, d)
}

func TestRebuildRefusalKeepsTable(t *testing.T) {
	tools, d := oneConnLive(t)
	libraryWorld(t, tools)
	if _, err := d.Exec(`INSERT INTO books (id, title, isbn, author_id) VALUES ('crud1', 'kept', '9', 'a1')`); err != nil {
		t.Fatal(err)
	}
	mustOK(t, "add_field", tools.AddField(t.Context(), protocol.AddFieldArgs{Entity: "books", Field: world.Field{Name: "code", Type: "string", Required: true}}))
	approve(t, tools, "p1", "delete_field", "books.isbn")
	if r := tools.DeleteField(t.Context(), protocol.DeleteFieldArgs{Entity: "books", Field: "isbn", PlanID: "p1"}); r.OK {
		t.Fatalf("delete_field succeeded: %+v", r)
	}
	if !slices.Contains(columnsOf(t, d, "books"), "isbn") ||
		count(t, d, `SELECT count(*) FROM books WHERE id IN ('b1', 'crud1')`) != 2 ||
		count(t, d, `SELECT count(*) FROM sqlite_master WHERE type = 'index' AND tbl_name = 'books' AND sql LIKE '%author_id%'`) != 1 {
		t.Error("refused rebuild mutated table or indexes")
	}
	if _, err := d.Exec(`INSERT INTO books (id, title, isbn) VALUES ('b4', 'z', '9')`); err == nil {
		t.Error("isbn lost uniqueness")
	}
	checkConnRestored(t, d)
}

func TestRefusedDropKeepsEveryColumn(t *testing.T) {
	tools, d := oneConnLive(t)
	mustOK(t, "add_entity", tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: &world.Entity{
		Name: "posts", Fields: []world.Field{
			{Name: "title", Type: "string"},
			{Name: "body", Type: "string", Required: true},
			{Name: "tag", Type: "string", Required: true, Unique: true},
		},
	}}))
	if _, err := d.Exec(`INSERT INTO posts (id, title, body, tag) VALUES ('crud1', 'kept', 'b', 't')`); err != nil {
		t.Fatal(err)
	}
	mustOK(t, "add_field", tools.AddField(t.Context(), protocol.AddFieldArgs{Entity: "posts", Field: world.Field{Name: "code", Type: "string", Required: true}}))
	approve(t, tools, "p1", "update_entity", "posts")
	if r := tools.UpdateEntity(t.Context(), protocol.UpdateEntityArgs{PlanID: "p1", Entity: &world.Entity{
		Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}, {Name: "code", Type: "string", Required: true}},
	}}); r.OK {
		t.Fatalf("update_entity succeeded: %+v", r)
	}
	cols := columnsOf(t, d, "posts")
	if !slices.Contains(cols, "body") || !slices.Contains(cols, "tag") || count(t, d, `SELECT count(*) FROM posts WHERE id = 'crud1' AND body = 'b'`) != 1 {
		t.Errorf("refused update dropped columns/data: cols=%v", cols)
	}
	checkConnRestored(t, d)
}

// --- Reset FK & boot rederive ---

func TestResetDropsLinkedTables(t *testing.T) {
	tools, d := oneConnLive(t)
	if count(t, d, `PRAGMA foreign_keys`) != 1 {
		t.Fatal("foreign_keys not 1")
	}
	linkedWorld(t, tools)
	if count(t, d, `SELECT count(*) FROM books WHERE author_id = 'a1'`) != 1 {
		t.Fatal("linked book row missing")
	}
	mustOK(t, "reset_session", tools.ResetSession(t.Context(), protocol.ResetSessionArgs{}))
	if count(t, d, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name IN ('authors', 'books')`) != 0 {
		t.Fatal("reset left tables behind")
	}
	if count(t, d, `PRAGMA foreign_keys`) != 1 {
		t.Fatal("foreign_keys not restored")
	}
}

func TestResetReportsRederiveFailure(t *testing.T) {
	tools, d := oneConnLive(t)
	linkedWorld(t, tools)
	if _, err := d.Exec(`PRAGMA query_only = ON`); err != nil {
		t.Fatal(err)
	}
	if res := tools.ResetSession(t.Context(), protocol.ResetSessionArgs{}); res.OK {
		t.Fatal("reset_session answered OK on query_only DB")
	}
}

func TestBootFailsWhenRederiveFails(t *testing.T) {
	d, cleanup, err := db.EphemeralSQLite("kiln-boot-err")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	d.SetMaxOpenConns(1)
	if _, err := d.Exec(`CREATE TABLE stale (id TEXT); PRAGMA query_only = ON`); err != nil {
		t.Fatal(err)
	}
	if _, err := live.New(journal.NewMemory(), func() *framework.App { return framework.NewApp(framework.WithDB(d)) }); err == nil {
		t.Fatal("live.New booted over query_only DB")
	}
}

// --- Seeding ---

func TestSeededRowIsFetchable(t *testing.T) {
	l, d := newTestLive(t, journal.NewMemory())
	tools := protocol.New(l)
	mustOK(t, "add_entity", tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: &world.Entity{
		Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}},
	}}))
	mustOK(t, "add_seed", tools.AddSeed(t.Context(), protocol.AddSeedArgs{
		Seed: &world.Seed{Entity: "posts", Rows: []map[string]any{{"title": "hello"}}},
	}))
	var id *string
	if err := d.QueryRow(`SELECT id FROM posts`).Scan(&id); err != nil || id == nil || *id == "" {
		t.Fatalf("seeded id = %v, %v", id, err)
	}
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/posts/"+*id, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/posts/%s = %d: %s", *id, rec.Code, rec.Body)
	}
}

func TestSeedJSONFieldInserts(t *testing.T) {
	l, d := newTestLive(t, journal.NewMemory())
	tools := protocol.New(l)
	mustOK(t, "add_entity", tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: &world.Entity{
		Name: "posts", Fields: []world.Field{
			{Name: "title", Type: "string"}, {Name: "meta", Type: "json"},
			{Name: "tags", Type: "json"}, {Name: "raw", Type: "json"},
		},
	}}))
	mustOK(t, "add_seed", tools.AddSeed(t.Context(), protocol.AddSeedArgs{Seed: &world.Seed{Entity: "posts", Rows: []map[string]any{{
		"title": "hello", "meta": map[string]any{"a": float64(1)}, "tags": []any{"x", "y"}, "raw": `{"b":2}`,
	}}}}))
	var id, meta, tags, raw string
	if err := d.QueryRow(`SELECT id, meta, tags, raw FROM posts`).Scan(&id, &meta, &tags, &raw); err != nil {
		t.Fatal(err)
	}
	if meta != `{"a":1}` || tags != `["x","y"]` || raw != `{"b":2}` {
		t.Fatalf("stored meta=%s tags=%s raw=%s", meta, tags, raw)
	}
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/posts/"+id, nil))
	var got struct {
		Data struct {
			Meta map[string]any `json:"meta"`
			Tags []string       `json:"tags"`
		} `json:"data"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got.Data.Meta["a"] != float64(1) || len(got.Data.Tags) != 2 {
		t.Fatalf("GET = %d %s", rec.Code, rec.Body)
	}
}

func TestSeedUnknownColumnIsValidation(t *testing.T) {
	tools, d := seedFixture(t)
	r := tools.AddSeed(t.Context(), protocol.AddSeedArgs{Seed: &world.Seed{
		Entity: "posts", Rows: []map[string]any{{"title": "a", "summary": "x"}},
	}})
	if r.OK || r.Kind != "validation" || !strings.Contains(r.Error, `"summary"`) {
		t.Fatalf("refusal = %+v", r)
	}
	if got := query(t, d, `SELECT title FROM posts ORDER BY title`); !slices.Equal(got, []string{"kept"}) {
		t.Fatalf("posts = %v", got)
	}
}

func TestFailedSeedKeepsLiveRows(t *testing.T) {
	tools, d := seedFixture(t)
	if r := tools.AddSeed(t.Context(), protocol.AddSeedArgs{Seed: &world.Seed{
		Entity: "posts", Rows: []map[string]any{{"title": "dup"}, {"title": "dup"}},
	}}); r.OK {
		t.Fatalf("duplicate unique seed succeeded: %+v", r)
	}
	if got := query(t, d, `SELECT title FROM posts ORDER BY title`); !slices.Equal(got, []string{"kept"}) {
		t.Fatalf("posts = %v", got)
	}
}

func seedShape(l *live.Live) (rows int, cols, last, weights []string) {
	l.ReadSession(func(s *journal.Session) {
		sd := s.World.Seeds[0]
		rows = len(sd.Rows)
		cols = slices.Sorted(maps.Keys(sd.Rows[0]))
		last = slices.Sorted(maps.Keys(sd.Rows[len(sd.Rows)-1]))
		weights = slices.Sorted(maps.Keys(sd.Weights))
	})
	return
}

func runDropFieldSeedCase(t *testing.T, op string, edit func(*protocol.Tools) protocol.Result) {
	t.Helper()
	l, d := newTestLive(t, journal.NewMemory())
	tools, ctx := protocol.New(l), t.Context()
	mustOK(t, "add_entity", tools.AddEntity(ctx, protocol.AddEntityArgs{Entity: &world.Entity{
		Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}, {Name: "body", Type: "string"}},
	}}))
	mustOK(t, "add_seed", tools.AddSeed(ctx, protocol.AddSeedArgs{Seed: &world.Seed{
		Entity:  "posts",
		Rows:    []map[string]any{{"id": "s1", "title": "a", "body": "b"}, {"body": "only"}},
		Weights: map[string]map[string]int{"body": {"b": 1}, "title": {"a": 1}},
	}}))
	target := map[string]string{"delete_field": "posts.body", "update_entity": "posts"}[op]
	approve(t, tools, "p1", op, target)
	snap := tools.WorldGet(ctx, protocol.WorldGetArgs{}).Result.(*world.World)
	mustOK(t, op, edit(tools))
	if snap.Seeds[0].Rows[0]["body"] != "b" {
		t.Fatalf("snapshot mutated")
	}
	if rows, cols, last, weights := seedShape(l); rows != 2 || !slices.Equal(cols, []string{"id", "title"}) || !slices.Equal(last, []string{"id"}) || !slices.Equal(weights, []string{"title"}) {
		t.Fatalf("seed after %s: %d %v %v %v", op, rows, cols, last, weights)
	}
	if err := l.Reload(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	var all, titled int
	if err := d.QueryRow(`SELECT count(*), count(title) FROM posts`).Scan(&all, &titled); err != nil || all != 2 || titled != 1 {
		t.Fatalf("after reload: all=%d titled=%d err=%v", all, titled, err)
	}
	mustOK(t, "undo", tools.Undo(ctx, protocol.UndoArgs{}))
	if rows, cols, last, weights := seedShape(l); rows != 2 || !slices.Equal(cols, []string{"body", "id", "title"}) || !slices.Equal(last, []string{"body", "id"}) || !slices.Equal(weights, []string{"body", "title"}) {
		t.Fatalf("seed after undo: %d %v %v %v", rows, cols, last, weights)
	}
}

func TestDropFieldStripsSeedRows(t *testing.T) {
	for _, tc := range []struct {
		op   string
		edit func(*protocol.Tools) protocol.Result
	}{
		{"delete_field", func(tools *protocol.Tools) protocol.Result {
			return tools.DeleteField(t.Context(), protocol.DeleteFieldArgs{Entity: "posts", Field: "body", PlanID: "p1"})
		}},
		{"update_entity", func(tools *protocol.Tools) protocol.Result {
			return tools.UpdateEntity(t.Context(), protocol.UpdateEntityArgs{PlanID: "p1", Entity: &world.Entity{
				Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}},
			}})
		}},
	} {
		t.Run(tc.op, func(t *testing.T) { runDropFieldSeedCase(t, tc.op, tc.edit) })
	}
}

func TestSeedIDsSurviveRestart(t *testing.T) {
	d, cleanup, err := db.EphemeralSQLite("kiln-seed-replay-ids")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	factory := func() *framework.App { return framework.NewApp(framework.WithDB(d)) }
	j := journal.NewMemory()
	l, err := live.New(j, factory)
	if err != nil {
		t.Fatal(err)
	}
	tools, ctx := protocol.New(l), t.Context()
	for _, e := range []*world.Entity{
		{Name: "authors", Fields: []world.Field{{Name: "name", Type: "string"}}},
		{Name: "books", Fields: []world.Field{{Name: "title", Type: "string"}, {Name: "author_id", Type: "uuid"}},
			Relations: []world.Relation{{Name: "author", Type: "belongs_to", Entity: "authors", ForeignKey: "author_id"}}},
	} {
		mustOK(t, "add_entity "+e.Name, tools.AddEntity(ctx, protocol.AddEntityArgs{Entity: e}))
	}
	mustOK(t, "add_seed authors", tools.AddSeed(ctx, protocol.AddSeedArgs{Seed: &world.Seed{Entity: "authors", Rows: []map[string]any{{"name": "ada"}}}}))
	var authorID string
	if err := d.QueryRow(`SELECT id FROM authors WHERE name = 'ada'`).Scan(&authorID); err != nil {
		t.Fatal(err)
	}
	mustOK(t, "add_seed books", tools.AddSeed(ctx, protocol.AddSeedArgs{Seed: &world.Seed{Entity: "books", Rows: []map[string]any{{"title": "notes", "author_id": authorID}}}}))
	if _, err := live.New(j, factory); err != nil {
		t.Fatalf("restart: %v", err)
	}
	var got string
	if err := d.QueryRow(`SELECT id FROM authors WHERE name = 'ada'`).Scan(&got); err != nil || got != authorID {
		t.Fatalf("author id after restart = %q (%v), want %q", got, err, authorID)
	}
	if count(t, d, `SELECT count(*) FROM books WHERE author_id = ?`, authorID) != 1 {
		t.Fatal("book row lost after restart")
	}
}

func TestSeedWritesEntityTable(t *testing.T) {
	for _, tc := range []struct {
		name   string
		entity *world.Entity
		table  string
	}{
		{"declared table", &world.Entity{Name: "post", Table: "posts"}, "posts"},
		{"default snake table", &world.Entity{Name: "blogPosts"}, "blog_posts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, d := newTestLive(t, journal.NewMemory())
			tools := protocol.New(l)
			tc.entity.Fields = []world.Field{{Name: "title", Type: "string"}}
			mustOK(t, "add_entity", tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: tc.entity}))
			mustOK(t, "add_seed", tools.AddSeed(t.Context(), protocol.AddSeedArgs{
				Seed: &world.Seed{Entity: tc.entity.Name, Rows: []map[string]any{{"title": "hello"}}},
			}))
			if n := count(t, d, `SELECT count(*) FROM `+tc.table); n != 1 {
				t.Errorf("%s has %d rows, want 1", tc.table, n)
			}
		})
	}
}
