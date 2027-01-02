package contentui_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/content"
	"github.com/DonaldMurillo/gofastr/core/content/lexical"
	"github.com/DonaldMurillo/gofastr/core/content/prosemirror"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/contentui"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

type blog struct {
	t   *testing.T
	app *framework.App
	ui  *entityui.UI
	db  *sql.DB
}

func newBlog(t *testing.T, field contentui.Field) *blog {
	t.Helper()
	return blogWithDefault(t, field, nil)
}

func blogWithDefault(t *testing.T, field contentui.Field, def any) *blog {
	t.Helper()
	db := sqltest.OpenMemory(t)
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{JSONCase: crud.CaseCamel}), framework.WithDB(db), framework.WithoutDefaultMiddleware())
	app.Entity("posts", entity.EntityConfig{
		Table: "posts",
		Fields: []schema.Field{
			{Name: "title", Type: schema.String, Required: true},
			{Name: "main_text", Type: schema.JSON, Required: true, Default: def},
			{Name: "side_note", Type: schema.JSON},
		},
		Display:  &entity.DisplayConfig{Columns: []string{"title", "main_text"}, Fields: map[string]entity.FieldDisplay{"main_text": {Input: "article"}}},
		Exposure: &entity.ExposureConfig{Public: true},
	})
	if err := framework.AutoMigrate(db, app.Registry); err != nil {
		t.Fatal(err)
	}
	field.Attach(app, "posts", "main_text")
	field.Attach(app, "posts", "side_note")
	ui := app.EntityUI(entityui.Extensions{Kinds: map[string]entityui.Kind{"article": field.Kind()}})
	return &blog{t: t, app: app, ui: ui, db: db}
}

// send returns the status, the body, and what the row then holds.
func (b *blog) send(method, path string, body any) (int, string) {
	b.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		b.t.Fatal(err)
	}
	r := httptest.NewRequest(method, path, strings.NewReader(string(raw)))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	b.app.Router().ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

func (b *blog) stored(column string) string {
	b.t.Helper()
	var s sql.NullString
	if err := b.db.QueryRow("SELECT " + column + " FROM posts ORDER BY rowid DESC LIMIT 1").Scan(&s); err != nil {
		b.t.Fatal(err)
	}
	return s.String
}

const hello = `{"version":1,"blocks":[{"type":"paragraph","text":[{"text":"Hello "},{"text":"you","marks":[{"type":"bold"}]}]}]}`

func TestEveryEditorIsStoredAlike(t *testing.T) {
	b := newBlog(t, contentui.Field{Set: article, Formats: []content.Format{prosemirror.Tiptap().Format(), lexical.New(lexical.Options{})}})
	tiptap := map[string]any{"type": "doc", "content": []any{map[string]any{"type": "paragraph", "content": []any{
		map[string]any{"type": "text", "text": "Hello "}, map[string]any{"type": "text", "text": "you", "marks": []any{map[string]any{"type": "bold"}}},
	}}}}
	tiptapText, _ := json.Marshal(tiptap)
	for name, v := range map[string]any{
		"the editor's own format": "Hello **you**",
		"the stored form":         json.RawMessage(hello),
		"the stored form as text": hello,
		"it as text, set out":     "\n{ \"blocks\": [{\"type\": \"paragraph\", \"text\": [{\"text\": \"Hello \"}, {\"text\": \"you\", \"marks\": [{\"type\": \"bold\"}]}]}], \"version\": 1 }",
		"named Markdown":          map[string]any{"format": "markdown", "value": "Hello **you**\n"},
		"named HTML":              map[string]any{"format": "html", "value": "<p>Hello <b>you</b></p>"},
		"Tiptap as JSON":          map[string]any{"format": "tiptap", "value": tiptap},
		"Tiptap as text":          map[string]any{"format": "tiptap", "value": string(tiptapText)},
		"Lexical":                 map[string]any{"format": "lexical", "value": json.RawMessage(`{"root":{"type":"root","children":[{"type":"paragraph","children":[{"type":"text","text":"Hello "},{"type":"text","text":"you","format":1}]}]}}`)},
	} {
		code, body := b.send("POST", "/posts", map[string]any{"title": name, "mainText": v})
		if code != http.StatusCreated {
			t.Errorf("%s: %d %s", name, code, body)
			continue
		}
		if got := b.stored("main_text"); got != hello {
			t.Errorf("%s is stored as %s", name, got)
		}
		if !strings.Contains(body, `"blocks":[`) {
			t.Errorf("%s: the answer does not hold the document: %s", name, body)
		}
	}
}

func TestTextThatOnlyLooksLikeADocumentIsProse(t *testing.T) {
	b := newBlog(t, contentui.Field{Set: article})
	for _, text := range []string{`{}`, `{"version":1}`, `{"blocks":[]}`, `{"version":"2.28","blocks":[]}`} {
		if code, body := b.send("POST", "/posts", map[string]any{"title": text, "mainText": text}); code != http.StatusCreated {
			t.Errorf("%s: %d %s", text, code, body)
			continue
		}
		if got := b.stored("main_text"); !strings.Contains(got, `"type":"paragraph"`) || !strings.Contains(got, strings.ReplaceAll(text, `"`, `\"`)) {
			t.Errorf("%s is stored as %s", text, got)
		}
	}
}

func TestAWriteIsRefusedWithTheReasonOnTheField(t *testing.T) {
	b := newBlog(t, contentui.Field{Set: article})
	for name, c := range map[string]struct {
		v    any
		want string
	}{
		"blank paragraph with children": {json.RawMessage(`{"blocks":[{"type":"paragraph","blocks":[{"type":"divider"}]}]}`), "holds blocks"},
		"marked code":                   {json.RawMessage(`{"blocks":[{"type":"code","text":[{"text":"x","marks":[{"type":"underline"}]}]}]}`), "mark"},
		"duplicate marks":               {`{"version":1,"blocks":[{"type":"paragraph","text":[{"text":"x","marks":[{"type":"bold"},{"type":"bold"}]}]}]}`, "mark"},
		"tagged duplicate links":        {json.RawMessage(`{"format":"content","value":{"blocks":[{"type":"paragraph","text":[{"text":"x","marks":[{"type":"link","props":{"href":"/x"}},{"type":"link","props":{"href":"javascript:x"}}]}]}]}}`), "mark"},
		"disallowed blank span":         {json.RawMessage(`{"blocks":[{"type":"paragraph","text":[{"text":" ","marks":[{"type":"underline"}]},{"text":"x"}]}]}`), "underline"},
		"a block it does not allow":     {json.RawMessage(`{"blocks":[{"type":"video"}]}`), "is not a block this content allows"},
		"a script link":                 {"[x](javascript:alert)", ""},
		"a format it does not take":     {map[string]any{"format": "word", "value": "x"}, `format \"word\" is not one this field takes`},
		"an editor's bare JSON":         {json.RawMessage(`{"type":"doc","content":[]}`), "unknown field"},
		"a number":                      {4, "mainText"},
		"a newer version":               {json.RawMessage(`{"version":9,"blocks":[]}`), "version"},
		"a newer version as text":       {`{"version":9,"blocks":[]}`, "version"},
		"a broken one as text":          {`{"version":1,"blocks":[{"text":[]}]}`, "a block name is"},
		"nothing":                       {"  ", "is required"},
		"only empty paragraphs":         {json.RawMessage(`{"blocks":[{"type":"paragraph"}]}`), "is required"},
	} {
		code, body := b.send("POST", "/posts", map[string]any{"title": "x", "mainText": c.v})
		if c.want == "" { // reading Markdown already takes the address off
			if code != http.StatusCreated || strings.Contains(b.stored("main_text"), "javascript") {
				t.Errorf("%s: %d %s", name, code, b.stored("main_text"))
			}
			continue
		}
		if code != http.StatusBadRequest || !strings.Contains(body, c.want) || !strings.Contains(body, "mainText") && !strings.Contains(body, "main_text") {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
}

func TestAnUpdateConvertsAndAnotherFieldLeavesTheDocument(t *testing.T) {
	b := newBlog(t, contentui.Field{Set: article})
	_, body := b.send("POST", "/posts", map[string]any{"title": "x", "mainText": "one", "sideNote": "aside"})
	var row struct {
		ID   string `json:"id"`
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &row); err != nil {
		t.Fatal(err)
	}
	id := row.ID + row.Data.ID
	if code, body := b.send("PATCH", "/posts/"+id, map[string]any{"title": "y"}); code != 200 || !strings.Contains(b.stored("main_text"), "one") {
		t.Errorf("%d %s", code, body)
	}
	if code, body := b.send("PATCH", "/posts/"+id, map[string]any{"mainText": "Hello **you**", "sideNote": ""}); code != 200 || b.stored("main_text") != hello || b.stored("side_note") != "" {
		t.Errorf("%d %s: %q %q", code, body, b.stored("main_text"), b.stored("side_note"))
	}
	if code, body := b.send("PATCH", "/posts/"+id, map[string]any{"mainText": ""}); code < 400 {
		t.Errorf("emptying a required field: %d %s", code, body)
	}
}

func TestEmptyCalloutResavesLegacyRecord(t *testing.T) {
	b := newBlog(t, contentui.Field{Set: article})
	legacy := `{"version":1,"blocks":[{"type":"paragraph","text":[{"text":"Hello "},{"text":"you","marks":[{"type":"bold"}]}]},{"type":"callout","props":{"variant":"info","title":"  "},"blocks":[{"type":"paragraph","text":[{"text":" "}]}]}]}`
	const id = "legacy-1"
	if _, err := b.db.Exec(`INSERT INTO posts (id, title, main_text) VALUES (?, ?, ?)`, id, "Old title", legacy); err != nil {
		t.Fatal(err)
	}
	form := string(component.RenderComponentCtx(context.Background(), b.ui.Record("posts", id)))
	if !strings.Contains(form, "<textarea") || !strings.Contains(form, "Hello **you**</textarea>") || strings.Contains(form, "cannot open this document") {
		t.Errorf("legacy record form not editable:\n%s", form)
	}
	tiptapField := contentui.Field{Set: article, Editor: contentui.Editor{
		Format: prosemirror.Tiptap().Format(),
		Input: func(c contentui.EditorContext) render.HTML {
			return render.HTML(`<div data-tiptap-editor>` + c.Document + `</div>`)
		},
	}}
	tiptapForm := string(tiptapField.Kind().Input(entityui.InputContext{Ctx: t.Context(), Value: legacy}))
	if !strings.Contains(tiptapForm, "data-tiptap-editor") || strings.Contains(tiptapForm, "cannot open this document") {
		t.Errorf("legacy record not editable in Tiptap:\n%s", tiptapForm)
	}
	if code, body := b.send("PATCH", "/posts/"+id, map[string]any{"title": "New title", "mainText": json.RawMessage(legacy)}); code != http.StatusOK || b.stored("main_text") != hello {
		t.Fatalf("resave legacy record: %d %s (stored %s)", code, body, b.stored("main_text"))
	}
	var title string
	if err := b.db.QueryRow(`SELECT title FROM posts WHERE id = ?`, id).Scan(&title); err != nil || title != "New title" {
		t.Fatalf("title = %q (%v)", title, err)
	}
	if _, err := b.db.Exec(`UPDATE posts SET main_text = ? WHERE id = ?`, legacy, id); err != nil {
		t.Fatal(err)
	}
	if code, body := b.send("PATCH", "/posts/"+id, map[string]any{
		"title":    "Form title",
		"mainText": "Hello **you**\n\n```content-block\n{\"type\":\"callout\"}\n```",
	}); code != http.StatusOK || b.stored("main_text") != hello {
		t.Fatalf("form resave: %d %s (stored %s)", code, body, b.stored("main_text"))
	}
}

func TestEmptyCalloutDroppedAcrossWritePaths(t *testing.T) {
	b := newBlog(t, contentui.Field{Set: article, Formats: []content.Format{
		prosemirror.Tiptap().With("callout").Format(),
		lexical.New(lexical.Options{Blocks: []string{"callout"}}),
	}})
	for name, v := range map[string]any{
		"json nested empty": json.RawMessage(`{"blocks":[{"type":"paragraph","text":[{"text":"Hello "},{"text":"you","marks":[{"type":"bold"}]}]},{"type":"callout","blocks":[{"type":"callout"}]}]}`),
		"markdown form":     "Hello **you**\n\n```content-block\n{\"type\":\"callout\",\"props\":{\"title\":\"  \"}}\n```",
		"html":              map[string]any{"format": "html", "value": `<p>Hello <b>you</b></p><aside data-callout="info" data-title="  "><p> </p></aside>`},
		"tiptap":            map[string]any{"format": "tiptap", "value": json.RawMessage(`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Hello "},{"type":"text","text":"you","marks":[{"type":"bold"}]}]},{"type":"callout","attrs":{"variant":"info","title":" "},"content":[{"type":"paragraph"}]}]}`)},
		"lexical":           map[string]any{"format": "lexical", "value": json.RawMessage(`{"root":{"type":"root","children":[{"type":"paragraph","children":[{"type":"text","text":"Hello "},{"type":"text","text":"you","format":1}]},{"type":"callout","variant":"info","title":" ","children":[{"type":"paragraph","children":[]}]}]}}`)},
	} {
		if code, body := b.send("POST", "/posts", map[string]any{"title": name, "mainText": v}); code != http.StatusCreated || b.stored("main_text") != hello {
			t.Errorf("%s: %d %s (stored %s)", name, code, body, b.stored("main_text"))
		}
	}
	if code, body := b.send("POST", "/posts", map[string]any{"title": "only", "mainText": json.RawMessage(`{"blocks":[{"type":"callout"}]}`)}); code != http.StatusBadRequest || !strings.Contains(body, "is required") {
		t.Errorf("required empty callout: %d %s", code, body)
	}
	if code, body := b.send("POST", "/posts", map[string]any{"title": "opt", "mainText": "Hello **you**", "sideNote": json.RawMessage(`{"blocks":[{"type":"callout","props":{"title":"  "}}]}`)}); code != http.StatusCreated || b.stored("side_note") != "" {
		t.Errorf("optional empty callout: %d %s (stored %q)", code, body, b.stored("side_note"))
	}
}

func TestCalloutKeepsRealAndRefusesInvalidAcrossPaths(t *testing.T) {
	b := newBlog(t, contentui.Field{Set: article, Formats: []content.Format{
		prosemirror.Tiptap().With("callout").Format(),
		lexical.New(lexical.Options{Blocks: []string{"callout"}}),
	}})
	for name, raw := range map[string]string{
		"title":   `{"blocks":[{"type":"callout","props":{"title":"Note"}}]}`,
		"text":    `{"blocks":[{"type":"callout","blocks":[{"type":"paragraph","text":[{"text":"hi"}]}]}]}`,
		"image":   `{"blocks":[{"type":"callout","blocks":[{"type":"image","props":{"src":"/a.png"}}]}]}`,
		"divider": `{"blocks":[{"type":"callout","blocks":[{"type":"divider"}]}]}`,
	} {
		if code, body := b.send("POST", "/posts", map[string]any{"title": name, "mainText": json.RawMessage(raw)}); code != http.StatusCreated || !strings.Contains(b.stored("main_text"), `"type":"callout"`) {
			t.Errorf("keep %s: %d %s (stored %s)", name, code, body, b.stored("main_text"))
		}
	}
	for name, tc := range map[string]struct {
		v    any
		want string
	}{
		"json bad variant":     {json.RawMessage(`{"blocks":[{"type":"callout","props":{"variant":"bogus"}}]}`), "variant must be one of"},
		"json unknown prop":    {json.RawMessage(`{"blocks":[{"type":"callout","props":{"extra":"x"}}]}`), `has a property \"extra\" it does not know`},
		"json unknown nil":     {json.RawMessage(`{"blocks":[{"type":"callout","props":{"extra":null}}]}`), `has a property \"extra\" it does not know`},
		"json direct text":     {json.RawMessage(`{"blocks":[{"type":"callout","text":[{"text":"hi"}]}]}`), "holds text, which it has no place for"},
		"json whitespace text": {json.RawMessage(`{"blocks":[{"type":"callout","text":[{"text":"  "}]}]}`), "holds text, which it has no place for"},
		"json invalid child":   {json.RawMessage(`{"blocks":[{"type":"callout","blocks":[{"type":"product_card"}]}]}`), "sku is required"},
		"html bad variant":     {map[string]any{"format": "html", "value": `<aside data-callout="bogus"></aside>`}, "variant must be one of"},
		"md bad variant":       {"```content-block\n{\"type\":\"callout\",\"props\":{\"variant\":\"bogus\"}}\n```", "variant must be one of"},
		"tiptap bad variant":   {map[string]any{"format": "tiptap", "value": json.RawMessage(`{"type":"doc","content":[{"type":"callout","attrs":{"variant":"bogus"}}]}`)}, "variant must be one of"},
		"lexical bad variant":  {map[string]any{"format": "lexical", "value": json.RawMessage(`{"root":{"type":"root","children":[{"type":"callout","variant":"bogus","children":[]}]}}`)}, "variant must be one of"},
	} {
		if code, body := b.send("POST", "/posts", map[string]any{"title": name, "mainText": tc.v}); code != http.StatusBadRequest || !strings.Contains(body, tc.want) {
			t.Errorf("refuse %s: %d %s (want %q)", name, code, body, tc.want)
		}
	}
}

func (b *blog) screens(value string) (form, detail string) {
	b.t.Helper()
	if code, body := b.send("POST", "/posts", map[string]any{"title": "x", "mainText": json.RawMessage(value)}); code != http.StatusCreated {
		b.t.Fatalf("%d %s", code, body)
	}
	var id string
	if err := b.db.QueryRow("SELECT id FROM posts ORDER BY rowid DESC LIMIT 1").Scan(&id); err != nil {
		b.t.Fatal(err)
	}
	draw := func(c component.Component) string {
		return string(component.RenderComponentCtx(context.Background(), c))
	}
	return draw(b.ui.Record("posts", id)), draw(b.ui.List("posts"))
}

// UpdateAll runs no hook, and still stores a document as every other write does.
func TestABulkUpdateGoesThroughTheField(t *testing.T) {
	b := newBlog(t, contentui.Field{Set: article})
	for _, title := range []string{"one", "two"} {
		if code, body := b.send("POST", "/posts", map[string]any{"title": title, "mainText": "old"}); code != http.StatusCreated {
			t.Fatal(code, body)
		}
	}
	ch, err := b.app.CrudHandler("posts")
	if err != nil {
		t.Fatal(err)
	}
	ran := 0
	b.app.HookRegistry("posts").RegisterHook(hook.BeforeUpdate, func(context.Context, any) error { ran++; return nil })
	all := crud.NewTypedQuery[map[string]any](ch)
	fields := map[string]any{"mainText": "Hello **you**", "side_note": ""}
	if n, err := all.UpdateAll(context.Background(), fields); err != nil || n != 2 || fields["mainText"] != "Hello **you**" {
		t.Fatalf("UpdateAll = %d (%v), and the body handed in is %v", n, err, fields)
	}
	if got := b.stored("main_text"); got != hello {
		t.Errorf("stored as %s", got)
	}
	if n, err := all.UpdateAll(context.Background(), map[string]any{"main_text": map[string]any{"format": "none", "value": "x"}}); err == nil || n != 0 {
		t.Errorf("a document the field does not take: %d (%v)", n, err)
	}
	if got := b.stored("main_text"); got != hello || ran != 0 {
		t.Errorf("after the refusal the row holds %s; other hooks ran %d times", got, ran)
	}
}

func TestTheFormOpensTheEditor(t *testing.T) {
	b := newBlog(t, contentui.Field{Set: article})
	form, list := b.screens(hello)
	if !strings.Contains(form, "<textarea") || !strings.Contains(form, "Hello **you**</textarea>") {
		t.Errorf("the form has no Markdown box:\n%s", form)
	}
	if !strings.Contains(list, "Hello you") {
		t.Errorf("the list lacks the excerpt:\n%s", list)
	}
}

func TestADocumentTheEditorWouldLosePartOfIsNotOpened(t *testing.T) {
	small := contentui.Editor{Format: prosemirror.Basic().Format(), Input: func(c contentui.EditorContext) render.HTML {
		return render.Tag("textarea", map[string]string{"name": c.Name, "data-blocks": c.Set.CatalogJSON()}, render.Text(c.Document))
	}}
	b := newBlog(t, contentui.Field{Set: article, Editor: small})
	form, _ := b.screens(hello)
	form = html.UnescapeString(form)
	if !strings.Contains(form, `{"type":"doc"`) || !strings.Contains(form, "product_card") {
		t.Errorf("the editor did not get its document or the blocks:\n%s", form)
	}
	form, _ = b.screens(`{"blocks":[{"type":"paragraph","text":[{"text":"keep me"}]},{"type":"product_card","props":{"sku":"RYE"}}]}`)
	if strings.Contains(form, `name="mainText"`) || strings.Contains(form, `name="main_text"`) {
		t.Errorf("a document the editor cannot hold got a form control:\n%s", form)
	}
	for _, want := range []string{"cannot open this document", "keep me", "RYE", "product_card"} {
		if !strings.Contains(form, want) {
			t.Errorf("the form lacks %q", want)
		}
	}
}

func TestLargeIDShowsReadOnlyPreview(t *testing.T) {
	set := contentui.New(contentui.Config{Blocks: []contentui.Block{{Name: "card", Fields: []schema.Field{{Name: "id", Type: schema.Int}}, Render: func(c contentui.Context) (render.HTML, error) { return render.Text("card preview"), nil }}}})
	for _, format := range []content.Format{lexical.New(lexical.Options{Blocks: []string{"card"}}), prosemirror.Tiptap().With("card").Format()} {
		field := contentui.Field{Set: set, Editor: contentui.Editor{Format: format, Input: func(c contentui.EditorContext) render.HTML { return "editor input" }}}
		form := field.Kind().Input(entityui.InputContext{Ctx: t.Context(), Value: `{"version":1,"blocks":[{"type":"card","props":{"id":9007199254740993}}]}`})
		if !strings.Contains(string(form), "card preview") || strings.Contains(string(form), "editor input") {
			t.Errorf("%s: %s", format.Name(), form)
		}
	}
}

func TestGoCodeWritesADocumentOrItsText(t *testing.T) {
	b := newBlog(t, contentui.Field{Set: article})
	ch, err := b.app.CrudHandler("posts")
	if err != nil {
		t.Fatal(err)
	}
	d, err := content.Parse([]byte(hello))
	if err != nil {
		t.Fatal(err)
	}
	type size string
	card := content.Document{Blocks: []content.Block{{Type: "product_card", Props: map[string]any{"sku": "RYE", "size": size("large")}}}}
	if _, err := ch.CreateOne(t.Context(), map[string]any{"title": "typed", "main_text": card}); err != nil {
		t.Error(err)
	}
	for name, v := range map[string]any{"a document": d, "its text": hello, "its bytes": []byte(hello), "Markdown": "Hello **you**"} {
		if _, err := ch.CreateOne(t.Context(), map[string]any{"title": name, "main_text": v}); err != nil {
			t.Errorf("%s: %v", name, err)
		} else if got := b.stored("main_text"); got != hello {
			t.Errorf("%s is stored as %s", name, got)
		}
	}
}

func TestAttachedDefault(t *testing.T) {
	b := blogWithDefault(t, contentui.Field{Set: article}, strings.Replace(hello, "Hello ", " Hello   ", 1))
	if code, body := b.send("POST", "/posts", map[string]any{"title": "default"}); code != http.StatusCreated || b.stored("main_text") != hello {
		t.Errorf("default: %d %s", code, body)
	}
	defer func() {
		if recover() == nil {
			t.Error("attached a forbidden default")
		}
	}()
	blogWithDefault(t, contentui.Field{Set: article}, `{"version":1,"blocks":[{"type":"video"}]}`)
}

func TestAttachRefusesAFieldItCannotGuard(t *testing.T) {
	b := newBlog(t, contentui.Field{Set: article})
	for name, at := range map[string][2]string{
		"no such entity": {"psots", "main_text"}, "no such field": {"posts", "main_txt"},
		"the name in the API": {"posts", "mainText"}, "a text field": {"posts", "title"},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s was accepted", name)
				}
			}()
			contentui.Field{}.Attach(b.app, at[0], at[1])
		}()
	}
}

func TestABatchGoesThroughTheSameCheck(t *testing.T) {
	b := newBlog(t, contentui.Field{Set: article})
	code, body := b.send("POST", "/posts/_batch", map[string]any{"items": []any{
		map[string]any{"title": "a", "mainText": "Hello **you**"},
	}})
	if code >= 300 || b.stored("main_text") != hello {
		t.Errorf("batch: %d %s", code, body)
	}
	code, body = b.send("POST", "/posts/_batch", map[string]any{"items": []any{
		map[string]any{"title": "b", "mainText": json.RawMessage(`{"blocks":[{"type":"video"}]}`)},
	}})
	if code < 400 || !strings.Contains(body, "is not a block this content allows") {
		t.Errorf("a batch with a refused document: %d %s", code, body)
	}
}

type articlePage struct {
	component.ContextOnly
	draws *int
	fails *bool
}

func (articlePage) ScreenTitle(context.Context) string       { return "Article" }
func (articlePage) ScreenDescription(context.Context) string { return "" }
func (articlePage) ScreenType() coreapp.ScreenType           { return coreapp.ScreenPage }
func (p articlePage) RenderCtx(ctx context.Context) render.HTML {
	*p.draws++
	set := contentui.New(contentui.Config{Blocks: []contentui.Block{{Name: "price", Render: func(contentui.Context) (render.HTML, error) {
		if *p.fails {
			return "", errors.New("shop is down")
		}
		return "<p>$4</p>", nil
	}}}})
	return set.Render(ctx, content.Document{Blocks: []content.Block{{Type: "price"}}}, contentui.Options{})
}

func TestASharedPageWithAFailedBlockIsNotKept(t *testing.T) {
	draws, fails := 0, true
	site := coreapp.NewApp("shop")
	site.Register("/a", articlePage{draws: &draws, fails: &fails}, nil, coreapp.Shared(coreapp.SharedPage{}))
	r := router.New()
	uihost.New(site).Mount(r)
	visit := func() string {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", "/a", nil))
		return w.Body.String()
	}
	visit()
	fails = false
	if page := visit(); !strings.Contains(page, "$4") {
		t.Error("the page drawn while the block failed was kept")
	}
	before := draws
	if visit(); draws != before {
		t.Error("the whole page is drawn again; the test proves nothing about keeping")
	}
}
