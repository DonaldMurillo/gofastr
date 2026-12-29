package contentui

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/content"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// Editor is what an author writes a document in.
type Editor struct {
	// Format is what the editor opens and saves.
	Format content.Format
	// Input draws the editor: a form control called c.Name whose value
	// starts as c.Document and is, when the form is sent, the document in
	// Format.
	Input func(c EditorContext) render.HTML
}

// EditorContext is what an Editor's Input is drawn from.
type EditorContext struct {
	entityui.InputContext
	// Document is what is stored, in the editor's Format.
	Document string
	// Set is the content the author may write; Set.CatalogJSON is it for a
	// script.
	Set *Set
}

// MarkdownEditor is a text box for Markdown, the editor a Field has when it
// names none. It can hold every document.
func MarkdownEditor() Editor {
	return Editor{Format: content.Markdown{}, Input: func(c EditorContext) render.HTML {
		return ui.TextArea(ui.TextAreaConfig{
			Ctx: c.Ctx, ID: c.Control.ID, Name: c.Name, Label: c.Label, Help: c.Help, Placeholder: c.Placeholder,
			Value: c.Document, Required: c.Control.Required, Rows: 12, Autogrow: true, Monospace: true,
		})
	}}
}

// Field is an entity's content field: a schema.JSON field that takes a
// document from an editor and stores it in the content package's own form,
// so changing the editor changes no stored row.
type Field struct {
	// Set is the content the field takes; nil is the standard blocks.
	Set *Set
	// Editor is what the entity's forms draw; the zero Editor is
	// MarkdownEditor.
	Editor Editor
	// Formats are further formats a client may write the field in.
	Formats []content.Format
	// Options is how a record page draws the document.
	Options Options
}

func (f Field) filled() Field {
	if f.Set == nil {
		f.Set = New(Config{})
	}
	if f.Editor.Format == nil && f.Editor.Input == nil {
		f.Editor = MarkdownEditor()
	}
	if f.Editor.Format == nil || f.Editor.Input == nil {
		panic("contentui: an Editor needs both Format and Input")
	}
	return f
}

// App is the part of framework.App that Attach needs.
type App interface {
	CrudHandler(entity string) (*crud.CrudHandler, error)
	HookRegistry(entity string) *hook.HookRegistry
}

// Attach makes every write to the entity's field go through f. A write is
// one of
//
//   - a string in the editor's format, which is what a form sends;
//   - {"format": "<name>", "value": …} in the editor's format, one of
//     Formats, "markdown", "html" or "content";
//   - the stored form itself, {"version": 1, "blocks": […]}, as JSON or as
//     its text, or in Go a content.Document. Text that is JSON with a whole
//     number as version and a list as blocks is always read as this form.
//
// What does not read, or holds something f.Set does not allow, is refused
// with the reason on the field. An empty document is stored as null, which
// a Required field refuses. Attach panics when the app has no such entity,
// the field is not a schema.JSON one, or its Default is invalid.
func (f Field) Attach(app App, entity, field string) {
	f = f.filled()
	ch, err := app.CrudHandler(entity)
	if err != nil {
		panic("contentui: Attach: " + err.Error())
	}
	fields := ch.Entity.GetFields()
	i := slices.IndexFunc(fields, func(def schema.Field) bool { return def.Name == field })
	if i < 0 || fields[i].Type != schema.JSON {
		panic(fmt.Sprintf("contentui: Attach: entity %q has no schema.JSON field %q", entity, field))
	}
	if fields[i].Default != nil {
		f.attachDefault(&fields[i])
	}
	convert := func(ctx context.Context, data any) error {
		body, _ := data.(map[string]any)
		v, sent := body[field]
		if !sent || v == nil {
			return nil
		}
		raw, err := f.accept(v)
		if err != nil {
			return handler.ValidationError(map[string][]schema.Violation{field: {schema.AsViolation(err)}})
		}
		if raw == "" {
			body[field] = nil
			return nil
		}
		body[field] = raw
		return nil
	}
	hooks := app.HookRegistry(entity)
	hooks.RegisterHook(hook.BeforeCreate, convert)
	hooks.RegisterHook(hook.BeforeUpdate, convert)
}

// CRUD applies an omitted default after BeforeCreate, including on batch inserts.
func (f Field) attachDefault(def *schema.Field) {
	v := def.Default
	switch s := v.(type) {
	case string:
		v = json.RawMessage(s)
	case []byte:
		v = json.RawMessage(s)
	}
	raw, err := f.accept(v)
	if err != nil {
		panic(fmt.Sprintf("contentui: Attach: invalid Default for %q: %v", def.Name, err))
	}
	if raw != "" {
		def.Default = raw
		return
	}
	if def.Required {
		panic(fmt.Sprintf("contentui: Attach: empty Default for required field %q", def.Name))
	}
	def.Default = nil
}

// accept is the stored form of a written value, "" for an empty document.
func (f Field) accept(v any) (string, error) {
	d, err := f.read(v)
	if err != nil {
		return "", err
	}
	if err := f.Set.Check(d); err != nil {
		return "", err
	}
	d = d.Normalize()
	if len(d.Blocks) == 0 {
		return "", nil
	}
	raw, err := d.MarshalJSON()
	return string(raw), err
}

func (f Field) read(v any) (content.Document, error) {
	switch t := v.(type) {
	case content.Document:
		// Use the JSON types of Go properties without normalizing away marks or children.
		if err := t.Check(); err != nil {
			return content.Document{}, err
		}
	case string:
		return f.readText(t)
	case []byte:
		return f.readText(string(t))
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return content.Document{}, err
	}
	var tagged struct {
		Format string          `json:"format"`
		Value  json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(raw, &tagged); err != nil || tagged.Format == "" {
		return readNative(raw)
	}
	format := f.format(tagged.Format)
	if format == nil {
		return content.Document{}, fmt.Errorf("format %q is not one this field takes", tagged.Format)
	}
	var s string
	if json.Unmarshal(tagged.Value, &s) == nil {
		tagged.Value = []byte(s)
	}
	return decodeInput(format, tagged.Value)
}

// Leave the original structure and marks intact until Set.Check sees them.
func readNative(data []byte) (content.Document, error) {
	var d content.Document
	if len(strings.TrimSpace(string(data))) == 0 {
		return d, nil
	}
	err := d.UnmarshalJSON(data)
	return d, err
}

func decodeInput(format content.Format, data []byte) (content.Document, error) {
	switch format.(type) {
	case content.JSON, *content.JSON:
		return readNative(data)
	}
	return format.Decode(data)
}

// readText reads the editor's format, or the stored form as text, which is
// what Go code that copies a row hands over.
func (f Field) readText(s string) (content.Document, error) {
	if strings.TrimSpace(s) == "" {
		return content.Document{}, nil
	}
	var stored struct {
		Version *int               `json:"version"`
		Blocks  *[]json.RawMessage `json:"blocks"`
	}
	if json.Unmarshal([]byte(s), &stored) == nil && stored.Version != nil && stored.Blocks != nil {
		return readNative([]byte(s))
	}
	return decodeInput(f.Editor.Format, []byte(s))
}

func (f Field) format(name string) content.Format {
	known := append([]content.Format{f.Editor.Format}, f.Formats...)
	for _, format := range append(known, content.Markdown{}, content.HTML{}, content.JSON{}) {
		if format.Name() == name {
			return format
		}
	}
	return nil
}

// Read is the document in a stored value: the JSON text of a column, or
// what a read of the row decoded it to.
func Read(v any) (content.Document, error) {
	switch t := v.(type) {
	case nil:
		return content.Document{}, nil
	case string:
		return content.Parse([]byte(t))
	case []byte:
		return content.Parse(t)
	case json.RawMessage:
		return content.Parse(t)
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return content.Document{}, err
		}
		return content.Parse(raw)
	}
}

var (
	cannotOpen = i18n.Define("contentui.cannot_open", "This editor cannot open this document, so it is shown and not editable here.")
	unreadable = i18n.Define("contentui.unreadable", "The stored document cannot be read.")
)

// Kind draws the field in the entity's screens: the editor on forms, the
// document itself on a record page and its first words in a list. Register
// it under a name in entityui.Extensions.Kinds and give the field that name
// in Display.Fields[…].Input.
func (f Field) Kind() entityui.Kind {
	f = f.filled()
	excerpt := func(c entityui.CellContext) string {
		d, err := Read(c.Value)
		if err != nil {
			return unreadable.Text(c.Ctx)
		}
		return d.Excerpt(120)
	}
	return entityui.Kind{
		Input: f.input,
		Text:  excerpt,
		Cell:  func(c entityui.CellContext) render.HTML { return render.Text(excerpt(c)) },
		Detail: func(c entityui.CellContext) render.HTML {
			d, err := Read(c.Value)
			if err != nil {
				return render.Text(unreadable.Text(c.Ctx))
			}
			return f.Set.Render(c.Ctx, d, f.Options)
		},
	}
}

func (f Field) input(c entityui.InputContext) render.HTML {
	d, err := Read(c.Value)
	if err != nil {
		return f.shown(c, unreadable, err, "")
	}
	var doc []byte
	if !d.Empty() {
		if doc, err = content.Open(f.Editor.Format, d); err != nil {
			return f.shown(c, cannotOpen, err, f.Set.Render(c.Ctx, d, f.Options))
		}
	}
	return f.Editor.Input(EditorContext{InputContext: c, Document: string(doc), Set: f.Set})
}

// shown stands in for an editor that would lose part of the document. It
// has no form control, so saving the form leaves the document as it is.
func (f Field) shown(c entityui.InputContext, why i18n.Phrase, err error, page render.HTML) render.HTML {
	note := ui.Callout(ui.CalloutConfig{Variant: ui.StatusWarning, Title: c.Label, Standing: true}, render.Text(why.Text(c.Ctx)+" "+err.Error()))
	if page == "" {
		return note
	}
	return ui.Stack(ui.StackConfig{}, note, page)
}
