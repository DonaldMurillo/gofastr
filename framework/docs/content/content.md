# Rich content

Let people write articles in an editor and get a GoFastr page back. You choose
the editor. The database keeps one format that belongs to no editor, and Go draws
it with the components the rest of your site uses. The page needs no editor code
in the browser.

Two packages do the work:

- `core/content` holds the saved format and the converters for Tiptap,
  ProseMirror, Lexical, HTML and Markdown.
- `framework/contentui` holds your own blocks, draws a document as a page, and
  puts one in an entity field.

## Quickstart

Say what an article may hold. The standard blocks come with it; add your own with
a name, its fields and a function that draws it:

<!-- gofastr:compile
stmt: _ = article
var products interface{ Price(ctx context.Context, sku string) (string, error) }
import "context"
-->
```go
import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/contentui"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

article := contentui.New(contentui.Config{Blocks: []contentui.Block{{
	Name:   "product_card",
	Fields: []schema.Field{{Name: "sku", Type: schema.String, Required: true}},
	Render: func(c contentui.Context) (render.HTML, error) {
		price, err := products.Price(c.Ctx, c.String("sku"))
		if err != nil {
			return "", err
		}
		return ui.Card(ui.CardConfig{Heading: c.String("sku")}, render.Text(price)), nil
	},
}}})
```

Store it in a `schema.JSON` field. `Attach` checks and converts every write to the
field, and `Kind` draws the editor on the entity's forms:

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/framework"
import "github.com/DonaldMurillo/gofastr/framework/contentui"
import "github.com/DonaldMurillo/gofastr/core/schema"
import "github.com/DonaldMurillo/gofastr/framework/entity"
import "github.com/DonaldMurillo/gofastr/framework/entityui"
var app *framework.App
var article *contentui.Set
stmt: _ = screens
-->
```go
app.Entity("posts", entity.EntityConfig{
	Table: "posts",
	Fields: []schema.Field{
		{Name: "title", Type: schema.String, Required: true},
		{Name: "body", Type: schema.JSON},
	},
	Display: &entity.DisplayConfig{
		Columns: []string{"title", "body"},
		Fields:  map[string]entity.FieldDisplay{"body": {Input: "article"}},
	},
})

body := contentui.Field{Set: article}
body.Attach(app, "posts", "body")
screens := app.EntityUI(entityui.Extensions{
	Kinds: map[string]entityui.Kind{"article": body.Kind()},
})
```

Draw it on a page:

<!-- gofastr:compile
import "context"
import "github.com/DonaldMurillo/gofastr/core/render"
import "github.com/DonaldMurillo/gofastr/framework/contentui"
var article *contentui.Set
var ctx context.Context
var row map[string]any
stmt: _, _ = page, err
-->
```go
var page render.HTML
doc, err := contentui.Read(row["body"])
if err == nil {
	page = article.Render(ctx, doc, contentui.Options{Measure: true})
}
```

That runs as it is. A `Field` that names no editor gets a Markdown text box, which
works without JavaScript and can hold every block, your own included.

An article that looks the same to everyone can also be a
[shared page](shared-pages.md): drawn once, answered from memory and kept at your
CDN until someone saves the row.

## What is saved

```json
{"version": 1, "blocks": [
  {"type": "heading", "props": {"level": 2}, "text": [{"text": "Bread"}]},
  {"type": "paragraph", "text": [
    {"text": "Start "}, {"text": "early", "marks": [{"type": "bold"}]}, {"text": "."}]},
  {"type": "product_card", "props": {"sku": "RYE-1"}}
]}
```

A block has a type, properties, and either text or more blocks. The same article
saved from two editors is the same JSON, so you can change editors and keep every
row.

| Standard block | Properties |
|---|---|
| `paragraph` | `align` |
| `heading` | `level` (1 to 6), `align` |
| `list`, `list_item` | `style` (`bullet`, `number`, `check`), `start`; `checked` on an item |
| `quote` | none |
| `code` | `language`, `meta` (the options of a [code fence](ui-new-components.md)) |
| `image` | `src`, `alt`, `title`, `width`, `height`, `href`; its text is the caption |
| `divider` | none |
| `table`, `table_row`, `table_cell` | `header`, `headerAxis` (`column` or `both`, omitted for a row header), `colspan`, `rowspan`, `align` on a cell |
| `callout` | `variant`, `title` |
| `toggle` | `summary`, `open` |
| `columns`, `column` | none |

The marks are `bold`, `italic`, `underline`, `strike`, `code`, `highlight`,
`subscript`, `superscript` and `link` (`href`, `title`).

A document is cleaned when it is read: neighbouring runs with the same marks are
joined and empty paragraphs, headings and callouts (no nonblank title and no
non-empty child blocks) are dropped. `Document` also has `Text` for a
search column, `Excerpt` for a summary, and `Headings` for a table of contents
whose links match the `id`s on the page. Blank headings take no ID.

Use JSON numbers and booleans for numeric and boolean properties. For example,
write `{"level":4}` and `{"open":true}`. Each mark can appear once per span.
Code blocks take plain text, and an empty callout is dropped on save rather
than refused (a callout with invalid properties or child blocks is still refused).
The native reader rejects invalid UTF-8 and unpaired Unicode surrogate escapes.

## Use another editor

An editor is a converter plus a form control. The control's value is the document
in the editor's own data. This is Tiptap:

<!-- gofastr:compile
var editorJS string
var article *contentui.Set
stmt: _ = body
-->
```go
import (
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core/content/prosemirror"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/contentui"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// editorJS is the bundled script below. The page loads it only where the
// [data-editor] element is.
_ = registry.RegisterBehavior("article-editor", editorJS, registry.Markers("[data-editor]"))

body := contentui.Field{Set: article, Editor: contentui.Editor{
	Format: prosemirror.Tiptap().With("product_card").Format(),
	Input: func(c contentui.EditorContext) render.HTML {
		return ui.FormField(ui.FormFieldConfig{
			Label: c.Label, For: c.Control.ID, Help: c.Help,
			Input: func(headless.FieldControl) render.HTML {
				return render.Tag("div",
					map[string]string{"data-editor": c.Label, "data-catalog": c.Set.CatalogJSON()},
					render.VoidTag("input", map[string]string{"type": "hidden", "name": c.Name, "value": c.Document}))
			},
		})
	},
}}
```

And its script. It makes one Tiptap node for each block you wrote in Go, from the
list in `data-catalog`:

```js
import { Editor, Node } from '@tiptap/core'
import StarterKit from '@tiptap/starter-kit'

const own = block => Node.create({
  name: block.name, group: 'block', atom: true,
  addAttributes: () => Object.fromEntries(
    Object.keys(block.fields.properties || {}).map(name => [name, { default: null }])),
  parseHTML: () => [{ tag: `div[data-block="${block.name}"]` }],
  renderHTML: () => ['div', { 'data-block': block.name }, block.label],
})

function mount(el) {
  if (el.dataset.mounted) return
  el.dataset.mounted = '1'
  const input = el.querySelector('input')
  const blocks = JSON.parse(el.dataset.catalog).blocks.filter(block => block.own)
  new Editor({
    element: el,
    injectCSS: false,
    extensions: [StarterKit, ...blocks.map(own)],
    editorProps: { attributes: { 'aria-label': el.dataset.editor } },
    content: input.value ? JSON.parse(input.value) : { type: 'doc', content: [{ type: 'paragraph' }] },
    onUpdate: ({ editor }) => {
      input.value = JSON.stringify(editor.getJSON())
      input.dispatchEvent(new Event('input', { bubbles: true }))
    },
  })
}

const app = window.__gofastr
const scan = root => (root || document).querySelectorAll('[data-editor]').forEach(mount)
app.loadedModules['article-editor'] = true
app._moduleScanners = app._moduleScanners || {}
app._moduleScanners['article-editor'] = scan
scan()
```

And one rule in an [owned style sheet](layouts.md#owned-styles-stylecss) of your app:

```css
[data-editor] { white-space: pre-wrap; }
```

`Set.CatalogJSON` is everything the set allows: `blocks` and `marks`, each with its
`name`, its `label`, its `fields` as a JSON Schema object and `own` when it is yours.
The `x-order` of that object is the property names in the order you declared them.
Leave a button out of your editor when its mark is not in the list. A list item, a
quote and a table cell hold text, lists, code, images and tables, but not a callout,
a toggle, columns or a block of your own.

Bundle it as one file (`esbuild editor.js --bundle --minify --format=iife`) and
embed it. The default [security policy](security.md#trusted-types) lets a page load
scripts from your own server only, so bundle the editor instead of loading it from
a public CDN.

| Editor | Converter | Trusted Types policy it needs for paste |
|---|---|---|
| Tiptap | `prosemirror.Tiptap()` | `ProseMirrorClipboard` |
| ProseMirror | `prosemirror.Basic()`, or a `Schema` of your own | `ProseMirrorClipboard` |
| Lexical | `lexical.New(lexical.Options{…})` | `lexical` |
| An HTML editor | `content.HTML{}` | see its docs |
| A Markdown editor | `content.Markdown{}` | see its docs |

Name the policy in
`middleware.SecurityHeadersConfig{TrustedTypesPolicies: []string{"ProseMirrorClipboard"}}`.
Without it people can type, but pasting formatted text fails.

For any other editor, write a `content.Format`: `Name`, `Decode` from its data to a
`Document`, and `Encode` back. `Encode` returns an error that wraps
`content.ErrUnsupported` for a block the editor has no place for.

### When an editor cannot hold a document

Editors differ. Tiptap has no captions on images, and Lexical's quotes hold no
lists. A converter never drops such a block. The form shows the document, says what
the editor has no place for, and leaves the field out, so saving the other fields
does not change it. The Markdown text box can open every document.

Tiptap, ProseMirror and Lexical refuse numbers outside JavaScript's safe integer
range (−9,007,199,254,740,991 through 9,007,199,254,740,991). Use a string
property for larger IDs that need to pass through a JavaScript editor.

`Document.HTML` draws a page, while `content.HTML{}.Encode` checks that reading
the HTML back preserves the document. A custom mark without an HTML spelling
returns `content.ErrUnsupported`. Use plain text in a details summary and in
preformatted code. A column group takes one `div` per column. Content imports
reject excessive nesting, including Markdown that would render a nested block
as literal text.

## Writing through the API

The entity's routes take the field in any of these forms:

- a string in the editor's own data, which is what the form sends
- `{"format": "markdown", "value": "# Bread"}`; `html`, `content` and the names of
  the converters in `Field.Formats` work too
- the saved form itself

Go code that writes through `CrudHandler` can also pass a `content.Document`.

Whatever does not fit is refused with a `400` and the reason on the field, such as
`block 2 (product_card) sku is required`. That covers a block or mark the set does
not have, a property that fails its field's rules, a link or image address that is
not safe, and HTML the converter has no block for, such as an `<iframe>`. An empty
document is stored as null. `Attach` validates a JSON field's `Default` at startup
and panics if it fails the same checks. A create that omits the field uses the
canonical saved form of the default.

## Options

`contentui.Config`:

| Field | What it does |
|---|---|
| `Blocks` | Your own blocks. Use a standard block's name to change how it is drawn. |
| `Marks` | Your own formatting, such as a footnote. |
| `Without` | Standard blocks and marks authors may not use. |

`contentui.Block`:

| Field | What it does |
|---|---|
| `Name`, `Label` | The type in the saved document, and its name in an editor's menu. |
| `Fields` | Its properties, checked with the same rules as an entity's fields. `Render` gets a field's `Default` where the author left it out, and `New` panics on one that breaks the field's own rules. |
| `Text` | It holds formatted text, handed to `Render` as `Context.Text`. |
| `Blocks` | It holds other blocks, handed over as `Context.Blocks`. |
| `Render` | Draws it. |

`contentui.Options`, for `Set.Render` and `Field.Options`:

| Field | What it does |
|---|---|
| `TopLevel` | The level a level 1 heading is drawn at. Set 2 when the page has its own title. |
| `IDPrefix` | Goes before every heading `id`, for two documents on one page. |
| `Measure` | Keeps lines at a reading width. |
| `Compact` | Tightens the spacing. |

`contentui.Field`:

| Field | What it does |
|---|---|
| `Set` | What the field takes. The standard blocks when nil. |
| `Editor` | The converter and the form control. A Markdown text box when empty. |
| `Formats` | More converters the API takes. |
| `Options` | How a record page draws the document. |

## When a block fails

`Render` runs on every page view, so a card can show today's price. If it returns
an error or panics, the page leaves out that one block and logs it. A shared page is
not kept while a block fails. A block you removed from the set is left out of old
documents in the same way, with a warning in the log; the saved document still
has it.

## Common mistakes

- **Attaching without `Kind`, or the other way round.** `Attach` is the check on
  the server. `Kind` is only what the form shows. Use both from the same `Field`.
- **Attaching before the entity exists, or under its API name.** `Attach` panics at
  startup unless the entity is registered and the field is a `schema.JSON` one. Use
  the name from the schema, `main_text`, not `mainText`.
- **Pasting pictures into the text.** An image's `src` is an address. The save
  request holds at most 1 MiB, so [upload](uploads.md) the file and store its
  address.
- **Sending the field through [upsert](hooks-and-transactions.md).** Upsert refuses an
  entity that has a `BeforeUpdate` hook, and `Attach` adds one. `UpdateAll` works, and
  checks and converts the value like any other write.
- **Leaving out `white-space: pre-wrap` around a ProseMirror editor.** The security
  policy blocks the style tag Tiptap adds. Without the rule the browser types
  non-breaking spaces, and they are saved.
- **Passing an empty string as Tiptap's content.** Tiptap reads a string as HTML,
  which the security policy blocks. Pass the JSON, as above.
- **Expecting bold code from Tiptap.** Its code mark allows no other mark on the
  same text, so the converter refuses to open such a document. Extend the mark with
  `excludes: ''` and set `CodeAlone` to false on the schema to allow both.
