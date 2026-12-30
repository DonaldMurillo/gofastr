package protocol

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/live"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

func newInternalTools(t *testing.T) (*live.Live, *Tools) {
	t.Helper()
	l, err := live.New(journal.NewMemory(), func() *framework.App { return framework.NewApp() })
	if err != nil {
		t.Fatal(err)
	}
	return l, New(l)
}

func staleEdit(tools *Tools, path string, version int) Result {
	prev := &world.Page{Path: path, Version: version, Tree: world.Node{ID: "a", Kind: "div"}}
	next := world.ClonePage(prev)
	next.Version++
	return tools.applyEdit(journal.OpUpdatePageElement, journal.UpdatePageElementPayload{Path: path, Prev: prev, New: next})
}

func TestStaleThemeAnswersConflict(t *testing.T) {
	l, tools := newInternalTools(t)
	ctx := context.Background()
	if r := tools.SetAppConfig(ctx, SetAppConfigArgs{Config: world.AppConfig{Name: "shop"}}); !r.OK {
		t.Fatalf("SetAppConfig: %+v", r)
	}
	var read world.AppConfig
	l.ReadSession(func(s *journal.Session) { read = s.World.App })
	if r := tools.SetAppConfig(ctx, SetAppConfigArgs{Config: world.AppConfig{Name: "store"}}); !r.OK {
		t.Fatalf("rename: %+v", r)
	}
	themed := read
	themed.Theme = map[string]string{"primary": "#123456"}
	if r := tools.applyEdit(journal.OpSetAppConfig, journal.SetAppConfigPayload{Config: themed, Prev: &read}); r.OK || r.Kind != "conflict" {
		t.Fatalf("stale theme = %+v, want conflict", r)
	}
	var name string
	l.ReadSession(func(s *journal.Session) { name = s.World.App.Name })
	if name != "store" {
		t.Fatalf("name = %q, want store", name)
	}
	if r := tools.SetTheme(ctx, SetThemeArgs{Theme: map[string]string{"primary": "#123456"}}); !r.OK {
		t.Fatalf("fresh SetTheme: %+v", r)
	}
}

func TestConflictHintsNameAReadThatAnswers(t *testing.T) {
	_, tools := newInternalTools(t)
	page := &world.Page{Path: "/p", Tree: world.Node{ID: "a", Kind: "div"}}
	if r := tools.AddPage(t.Context(), AddPageArgs{Page: page}); !r.OK {
		t.Fatalf("AddPage: %+v", r)
	}
	other := 7
	byVersion := tools.UpdatePageElement(t.Context(), UpdatePageElementArgs{Path: "/p", ElementID: "a", IfMatch: &other, Patch: PageElementOp{Op: "remove"}})
	staleApp := tools.applyEdit(journal.OpSetAppConfig, journal.SetAppConfigPayload{Prev: &world.AppConfig{Name: "old"}})
	for _, tc := range []struct {
		answer    Result
		says      string
		path, how string
	}{
		{byVersion, "if_match=7", "pages./p", `world_get with path "pages./p"`},
		{staleEdit(tools, "/p", 7), "now version 1", "pages./p", `world_get with path "pages./p"`},
		{staleEdit(tools, "/p", 1), "deleted and added again", "pages./p", `world_get with path "pages./p"`},
		{staleEdit(tools, "/gone", 1), "was deleted while", "", "world_get without a path"},
		{staleApp, "app config changed", "", "world_get without a path"},
	} {
		if tc.answer.Kind != "conflict" || !strings.Contains(tc.answer.Error, tc.says) {
			t.Errorf("answered %+v, want conflict saying %q", tc.answer, tc.says)
		}
		if hint := tc.answer.Hint; !strings.Contains(hint, tc.how) || strings.Contains(hint, "/kiln/world") {
			t.Errorf("%s: hint %q, want %s and no URL", tc.says, hint, tc.how)
		}
		if got := tools.WorldGet(t.Context(), WorldGetArgs{Path: tc.path}); !got.OK {
			t.Errorf("%s: world_get %q answers %+v", tc.says, tc.path, got)
		}
	}
}

func TestStalePatchAnswersConflict(t *testing.T) {
	l, tools := newInternalTools(t)
	page := &world.Page{Path: "/p", Tree: world.Node{Kind: "div", Children: []world.Node{{ID: "a", Kind: "paragraph", Props: map[string]any{"text": "x"}}}}}
	if r := tools.AddPage(context.Background(), AddPageArgs{Page: page}); !r.OK {
		t.Fatalf("AddPage: %+v", r)
	}
	var v1 *world.Page
	l.ReadSession(func(s *journal.Session) { v1 = world.ClonePage(s.World.Pages["/p"]) })
	if r := tools.UpdatePageElement(context.Background(), UpdatePageElementArgs{Path: "/p", ElementID: "a", Patch: PageElementOp{Op: "set_props", SetProps: map[string]any{"text": "first"}}}); !r.OK {
		t.Fatalf("first patch: %+v", r)
	}
	stale := world.ClonePage(v1)
	stale.Version = 2
	if r := tools.applyEdit(journal.OpUpdatePageElement, journal.UpdatePageElementPayload{Path: "/p", Prev: v1, New: stale}); r.OK || r.Kind != "conflict" || r.Hint != pageRefetchHint("/p") {
		t.Fatalf("stale patch = %+v, want conflict with refetch hint", r)
	}
	var text any
	l.ReadSession(func(s *journal.Session) { text = s.World.Pages["/p"].Tree.Children[0].Props["text"] })
	if text != "first" {
		t.Fatalf("text = %v, want first", text)
	}
}

var (
	randShape = regexp.MustCompile(`^e[0-9a-f]{32}$`)
	allDigits = regexp.MustCompile(`^e[0-9]{32}$`)
)

func TestNextEntryIDUnpredictable(t *testing.T) {
	_, tools := newInternalTools(t)
	for range 2 {
		id := tools.nextEntryID()
		if id == "" || allDigits.MatchString(id) || !randShape.MatchString(id) {
			t.Errorf("entry id %q is not random e<32 hex>", id)
		}
	}
}

func TestEntityInvalidWordsEachRefusal(t *testing.T) {
	title := world.Field{Name: "title", Type: "string", Required: true}
	with := func(mut func(*world.Entity)) *world.Entity {
		e := &world.Entity{Name: "posts", Fields: []world.Field{title, {Name: "views", Type: "int"}}}
		mut(e)
		return e
	}
	fields := func(name string, fs ...world.Field) *world.Entity { return &world.Entity{Name: name, Fields: fs} }
	for _, tc := range []struct {
		name string
		e    *world.Entity
		want string
	}{
		{"valid", with(func(e *world.Entity) {
			e.SearchFields, e.CursorFields = []string{"title"}, []string{"title", "id"}
			e.Indices = []world.Index{{Name: "by_title", Columns: []string{"title", "views"}}}
		}), ""},
		{"field name", fields("posts", world.Field{Name: "bad name", Type: "string"}), `field name "bad name" cannot be a column name`},
		{"field type", fields("posts", world.Field{Name: "x", Type: "nope"}), `entity "posts": field "x": `},
		{"auto_generate", fields("posts", world.Field{Name: "x", Type: "string", AutoGenerate: "nope"}), `field "x" has the unknown auto_generate "nope"`},
		{"file folder", fields("con", world.Field{Name: "scan", Type: "file"}), `field "scan" holds files, which are kept in a folder named "con"`},
		{"empty enum", fields("posts", world.Field{Name: "state", Type: "enum"}), `field "state" is an enum with no values`},
		{"relation target", fields("posts", world.Field{Name: "author", Type: "relation"}), `field "author" is a relation with no target`},
		{"pattern", fields("posts", world.Field{Name: "slug", Type: "string", Pattern: "(?=x)"}), `has the pattern "(?=x)", which is not a regular expression`},
		{"default", fields("posts", world.Field{Name: "state", Type: "enum", Values: []string{"open"}, Default: "shut"}), `field "state" has the default shut, which the field itself would refuse`},
		{"id type", fields("posts", world.Field{Name: "id", Type: "bool"}), `field "id" is the record's key, and its type cannot be one`},
		{"table name", with(func(e *world.Entity) { e.Table = "sqlite_posts" }), `"sqlite_posts" cannot be a table name`},
		{"owner field", with(func(e *world.Entity) { e.OwnerField = "user id" }), `owner_field "user id" cannot be a column name`},
		{"cross owner read", with(func(e *world.Entity) { e.CrossOwnerRead = "admin" }), `sets cross_owner_read, which lifts owner scoping, and has no owner_field`},
		{"relation type", with(func(e *world.Entity) { e.Relations = []world.Relation{{Name: "tags", Type: "nope", Entity: "tags"}} }), `relation "tags" has the unknown type "nope"`},
		{"relation entity", with(func(e *world.Entity) { e.Relations = []world.Relation{{Name: "tags", Type: "has_many"}} }), `relation "tags" names no entity`},
		{"through", with(func(e *world.Entity) {
			e.Relations = []world.Relation{{Name: "tags", Type: "many_to_many", Entity: "tags", Through: "sqlite_pt", LocalKey: "post_id", ForeignKeyTarget: "tag_id"}}
		}), `relation "tags" needs a table name in through and column names in local_key and foreign_key_target`},
		{"json name clash", fields("posts", world.Field{Name: "user_name", Type: "string"}, world.Field{Name: "userName", Type: "string"}), `fields "user_name" and "userName" are both "userName" in JSON`},
		{"relation named like a field", with(func(e *world.Entity) {
			e.Relations = []world.Relation{{Name: "title", Type: "has_many", Entity: "tags"}}
		}), `"title" names both a field and a relation`},
		{"foreign key", with(func(e *world.Entity) {
			e.Relations = []world.Relation{{Name: "author", Type: "belongs_to", Entity: "users", ForeignKey: "author_id"}}
		}), `the foreign_key of relation "author" names "author_id", which is not one of its fields`},
		{"search field missing", with(func(e *world.Entity) { e.SearchFields = []string{"ghost"} }), `search_fields names "ghost", which is not one of its fields`},
		{"search field type", with(func(e *world.Entity) { e.SearchFields = []string{"views"} }), `search_fields names "views", which search cannot read`},
		{"cursor field missing", with(func(e *world.Entity) { e.CursorField = "ghost" }), `cursor_field names "ghost", which is not one of its fields`},
		{"cursor field twice", with(func(e *world.Entity) { e.CursorFields = []string{"title", "title"} }), `cursor_fields names "title" twice`},
		{"cursor field nullable", with(func(e *world.Entity) { e.CursorFields = []string{"views"} }), `cursor_fields names "views", which a list cannot be paged by`},
		{"index name", with(func(e *world.Entity) { e.Indices = []world.Index{{Name: "sqlite_ix", Columns: []string{"title"}}} }), `"sqlite_ix" cannot be an index name`},
		{"index without columns", with(func(e *world.Entity) { e.Indices = []world.Index{{Name: "ix"}} }), `index "ix" names no columns`},
		{"index column missing", with(func(e *world.Entity) { e.Indices = []world.Index{{Columns: []string{"ghost"}}} }), `indices names "ghost", which is not one of its fields`},
		{"index column repeated", with(func(e *world.Entity) { e.Indices = []world.Index{{Name: "ix", Columns: []string{"title", "title"}}} }), `index "ix" names "title" twice`},
		{"index column repeated in another case", with(func(e *world.Entity) { e.Indices = []world.Index{{Name: "ix", Columns: []string{"title", "TITLE"}}} }), `index "ix" names "TITLE" twice`},
	} {
		r := entityInvalid(tc.e)
		if r.OK != (tc.want == "") || !strings.Contains(r.Error, tc.want) || (!r.OK && (r.Hint == "" || r.Kind == "")) {
			t.Errorf("%s: answered %+v, want a hinted refusal containing %q", tc.name, r, tc.want)
		}
	}
}

func TestRowsRefusalNamesColumnsNeverValues(t *testing.T) {
	for _, tc := range []struct {
		op         journal.Op
		err        string
		kind       string
		says, hint string
	}{
		{journal.OpAddSeed, "seed 1: UNIQUE constraint failed: posts.slug (2067)", "validation", "rows repeat a value in posts.slug, which must be unique", "send add_seed again"},
		{journal.OpUpdateEntity, "x: UNIQUE constraint failed: a.b (1) then UNIQUE constraint failed: posts.slug, posts.lang (2067)", "validation", "repeat a value in posts.slug, posts.lang,", "send the edit without the unique"},
		{journal.OpAddSeed, "NOT NULL constraint failed: posts.title (1299)", "validation", "a row has no value for posts.title, which is required", "make the field optional"},
		{journal.OpAddField, "duplicate column name: Title", "conflict", "the table already has a column named Title", "compared without case"},
		{journal.OpAddEntity, `index name "ix" is used on both posts and tags`, "conflict", "already has another index named ix", "index names are shared by every table"},
		{journal.OpAddEntity, "there is already a table named posts", "conflict", "the database already has a table named posts", "share one set of names"},
		{journal.OpUpdateEntity, "rebuild posts: copy rows: datatype mismatch", "validation", "a row's posts.id is not a whole number", "make id a uuid or a string"},
		{journal.OpAddEntity, `relation "tags" references unknown entity "tag"`, "validation", `the many_to_many relation "tags" needs entity "tag"`, "add that entity first"},
		{journal.OpAddEntity, `entity "posts" relation "tags": join entity "post_tags" declares no column "tag_id"`, "validation", `relation "tags" of entity "posts" goes through the table of entity "post_tags", which has no field "tag_id"`, "local_key"},
		{journal.OpAddEntity, `relation "tags": through table "pt" and join entity "post_tags"'s table "post_tags"`, "validation", `relation "tags" goes through "pt", and entity "post_tags" spells that table "post_tags"`, "spell through"},
		{journal.OpDeleteEntity, "FOREIGN KEY constraint failed", "validation", "rows of another entity still point at rows of this one", "send delete_entity again"},
		{journal.OpAddSeed, "FOREIGN KEY constraint failed", "validation", "a row points at a related row that does not exist", "add the related row first"},
		{journal.OpAddSeed, "disk I/O error", "", "", ""},
	} {
		r, worded := rowsRefusal(tc.op, errors.New(tc.err))
		if worded != (tc.kind != "") || r.Kind != tc.kind || !strings.Contains(r.Error, tc.says) || !strings.Contains(r.Hint, tc.hint) {
			t.Errorf("%s after %q: answered %+v (worded=%v), want %s saying %q with hint %q", tc.op, tc.err, r, worded, tc.kind, tc.says, tc.hint)
		}
	}
}
