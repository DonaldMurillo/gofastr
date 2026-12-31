package contentui

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/content"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
)

// Block is one type of block authors may use.
type Block struct {
	// Name is the block's type in the stored document. The name of a
	// standard block changes how that block is drawn; its Fields, Text and
	// Blocks then stay the standard ones.
	Name string
	// Label is the name an editor's menu shows; "" is made from Name.
	Label string
	// Fields are the block's properties, checked when a document is saved.
	Fields []schema.Field
	// Text is set for a block that holds formatted text of its own.
	Text bool
	// Blocks is set for a block that holds other blocks.
	Blocks bool
	// Render draws the block. An error or a panic leaves this one block out
	// of the page and is logged.
	Render func(Context) (render.HTML, error)
}

// Mark is one kind of formatting an app adds to the standard ones.
type Mark struct {
	Name   string
	Label  string
	Fields []schema.Field
	// Render draws the mark around text that is already HTML.
	Render func(c Context) (render.HTML, error)
}

// Context is what a block or mark is drawn from.
type Context struct {
	Ctx context.Context
	// Props are the properties, with each field's Default where the author
	// left one out.
	Props map[string]any
	// Text is the block's own text, or the text under a mark.
	Text render.HTML
	// Blocks is the blocks inside, drawn.
	Blocks render.HTML
}

// String is the property name as text, "" when it is not set.
func (c Context) String(name string) string { s, _ := c.Props[name].(string); return s }

// Int is the property name as a whole number, 0 when it is not set.
func (c Context) Int(name string) int {
	switch v := c.Props[name].(type) {
	case float64:
		return int(v)
	case json.Number: // 2^53 or more
		if n, err := v.Int64(); err == nil {
			return int(n)
		}
	case int:
		return v
	}
	return 0
}

// Bool is the property name, false when it is not set.
func (c Context) Bool(name string) bool { b, _ := c.Props[name].(bool); return b }

// Config is the content an app allows.
type Config struct {
	// Blocks and Marks are the app's own.
	Blocks []Block
	Marks  []Mark
	// Without lists the standard blocks and marks authors may not use.
	Without []string
}

// Set is the blocks and marks of one kind of content, such as an article.
type Set struct {
	blocks    map[string]*Block
	marks     map[string]*Mark
	order     []string // of blocks
	markOrder []string
}

var (
	unit      = 1.0
	six       = 6.0
	maxSpan   = 1000.0
	maxPixels = 100000.0
)

func alignField(values ...string) schema.Field {
	return schema.Field{Name: "align", Type: schema.Enum, Values: append([]string{"left", "center", "right"}, values...)}
}

func whole(name string, most *float64) schema.Field {
	return schema.Field{Name: name, Type: schema.Int, Min: &unit, Max: most}
}

func text(name string) schema.Field { return schema.Field{Name: name, Type: schema.String} }

func must(f schema.Field) schema.Field { f.Required = true; return f }

func standardBlocks() []Block {
	return []Block{
		{Name: content.Paragraph, Text: true, Fields: []schema.Field{alignField("justify")}},
		{Name: content.Heading, Text: true, Fields: []schema.Field{must(whole("level", &six)), alignField("justify")}},
		{Name: content.List, Blocks: true, Fields: []schema.Field{
			{Name: "style", Type: schema.Enum, Values: []string{"bullet", "number", "check"}, Required: true, Default: "bullet"}, {Name: "start", Type: schema.Int},
		}},
		{Name: content.ListItem, Blocks: true, Fields: []schema.Field{{Name: "checked", Type: schema.Bool}}},
		{Name: content.Quote, Blocks: true},
		{Name: content.Code, Text: true, Fields: []schema.Field{text("language"), text("meta")}},
		{Name: content.Divider},
		{Name: content.Image, Text: true, Fields: []schema.Field{
			must(text("src")), text("alt"), text("title"), whole("width", &maxPixels), whole("height", &maxPixels), text("href"),
		}},
		{Name: content.Table, Blocks: true},
		{Name: content.TableRow, Blocks: true},
		{Name: content.TableCell, Blocks: true, Fields: []schema.Field{
			{Name: "header", Type: schema.Bool}, {Name: "headerAxis", Type: schema.Enum, Values: []string{"column", "both"}}, whole("colspan", &maxSpan), whole("rowspan", &maxSpan), alignField("justify"),
		}},
		{Name: content.Callout, Blocks: true, Fields: []schema.Field{
			{Name: "variant", Type: schema.Enum, Values: []string{"info", "success", "warning", "danger", "neutral"}, Default: "info"}, text("title"),
		}},
		{Name: content.Toggle, Blocks: true, Fields: []schema.Field{must(text("summary")), {Name: "open", Type: schema.Bool}}},
		{Name: content.Columns, Blocks: true},
		{Name: content.Column, Blocks: true},
	}
}

func standardMarks() []Mark {
	return []Mark{
		{Name: content.Link, Fields: []schema.Field{must(text("href")), text("title")}},
		{Name: content.Bold}, {Name: content.Italic}, {Name: content.Underline}, {Name: content.Strike}, {Name: content.Highlight},
		{Name: content.Subscript}, {Name: content.Superscript}, {Name: content.InlineCode},
	}
}

// New returns the standard blocks and marks with cfg's changes. It panics
// on a config that could not work.
func New(cfg Config) *Set {
	s := &Set{blocks: map[string]*Block{}, marks: map[string]*Mark{}}
	for _, b := range standardBlocks() {
		s.blocks[b.Name], s.order = &b, append(s.order, b.Name)
	}
	for _, m := range standardMarks() {
		s.marks[m.Name], s.markOrder = &m, append(s.markOrder, m.Name)
	}
	for _, name := range cfg.Without {
		if s.blocks[name] == nil && s.marks[name] == nil {
			panic(fmt.Sprintf("contentui: Without names %q, which is not a standard block or mark", name))
		}
		delete(s.blocks, name)
		delete(s.marks, name)
	}
	added := map[string]bool{}
	for _, b := range cfg.Blocks {
		if added[b.Name] {
			panic(fmt.Sprintf("contentui: two blocks are named %q", b.Name))
		}
		added[b.Name] = true
		s.addBlock(b)
	}
	for _, m := range cfg.Marks {
		s.addMark(m)
	}
	s.order = slices.DeleteFunc(s.order, func(name string) bool { return s.blocks[name] == nil })
	s.markOrder = slices.DeleteFunc(s.markOrder, func(name string) bool { return s.marks[name] == nil })
	return s
}

func (s *Set) addBlock(b Block) {
	probe := content.Document{Blocks: []content.Block{{Type: b.Name}}}
	if err := probe.Check(); err != nil {
		panic(fmt.Sprintf("contentui: block %q: %v", b.Name, err))
	}
	if b.Render == nil {
		panic(fmt.Sprintf("contentui: block %q has no Render", b.Name))
	}
	if _, standard := content.StandardBlock(b.Name); !standard {
		b.Fields = checkFields("block "+b.Name, b.Fields)
		s.blocks[b.Name], s.order = &b, append(s.order, b.Name)
		return
	}
	old := s.blocks[b.Name]
	if old == nil {
		panic(fmt.Sprintf("contentui: block %q is both drawn and in Without", b.Name))
	}
	if len(b.Fields) > 0 || b.Text || b.Blocks {
		panic(fmt.Sprintf("contentui: %q is a standard block, whose Fields, Text and Blocks cannot change", b.Name))
	}
	old.Render, old.Label = b.Render, b.Label
}

func (s *Set) addMark(m Mark) {
	probe := content.Document{Blocks: []content.Block{{Type: "x", Text: []content.Span{{Text: "x", Marks: []content.Mark{{Type: m.Name}}}}}}}
	if err := probe.Check(); err != nil {
		panic(fmt.Sprintf("contentui: mark %q: %v", m.Name, err))
	}
	if m.Render == nil || content.StandardMark(m.Name) || s.marks[m.Name] != nil {
		panic(fmt.Sprintf("contentui: mark %q needs a Render and a name of its own", m.Name))
	}
	m.Fields = checkFields("mark "+m.Name, m.Fields)
	s.marks[m.Name], s.markOrder = &m, append(s.markOrder, m.Name)
}

// checkFields returns fields with each Default as a stored document holds it.
func checkFields(owner string, fields []schema.Field) []schema.Field {
	seen := map[string]bool{}
	fields = slices.Clone(fields)
	for i, f := range fields {
		if f.Name == "" || seen[f.Name] {
			panic(fmt.Sprintf("contentui: %s has a field without a name or two named %q", owner, f.Name))
		}
		seen[f.Name] = true
		if f.Hidden || f.ReadOnly || f.AutoGenerate != schema.AutoNone || f.Unique || f.Many || f.WireName != "" {
			panic(fmt.Sprintf("contentui: %s field %q sets an option that does nothing in a block: Hidden, ReadOnly, AutoGenerate, Unique, Many or WireName", owner, f.Name))
		}
		probe := content.Document{Blocks: []content.Block{{Type: "x", Props: map[string]any{f.Name: f.Default}}}}
		if err := probe.Check(); err != nil {
			panic(fmt.Sprintf("contentui: %s: %v", owner, err))
		}
		if f.Default == nil {
			continue
		}
		f.Default = probe.Normalize().Blocks[0].Props[f.Name]
		if !propertyType(f, f.Default) {
			panic(fmt.Sprintf("contentui: %s field %q has a Default of the wrong JSON type", owner, f.Name))
		}
		if err := schema.Validate(f, f.Default); err != nil {
			panic(fmt.Sprintf("contentui: %s field %q has a Default its own rules refuse: %v", owner, f.Name, err))
		}
		fields[i] = f
	}
	return fields
}

// Catalog is the content authors may write, for an editor to make its menus
// and forms from. The standard blocks and marks come first.
type Catalog struct {
	Blocks []BlockInfo `json:"blocks"`
	Marks  []MarkInfo  `json:"marks"`
}

// BlockInfo describes a block to an editor.
type BlockInfo struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	// Own is set for a block that is not a standard one.
	Own    bool `json:"own,omitempty"`
	Text   bool `json:"text,omitempty"`
	Blocks bool `json:"blocks,omitempty"`
	// Fields is a JSON Schema object. Its "x-order" is the property names in
	// the order the block declares them.
	Fields map[string]any `json:"fields"`
}

// MarkInfo describes a mark to an editor.
type MarkInfo struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	// Own is set for a mark that is not a standard one.
	Own    bool           `json:"own,omitempty"`
	Fields map[string]any `json:"fields"` // as in BlockInfo
}

// Catalog lists the blocks and marks authors may use.
func (s *Set) Catalog() Catalog {
	c := Catalog{Blocks: make([]BlockInfo, 0, len(s.order)), Marks: make([]MarkInfo, 0, len(s.markOrder))}
	for _, name := range s.order {
		b := s.blocks[name]
		_, standard := content.StandardBlock(name)
		c.Blocks = append(c.Blocks, BlockInfo{Name: name, Label: label(b.Label, name), Own: !standard, Text: b.Text, Blocks: b.Blocks, Fields: describe(b.Fields)})
	}
	for _, name := range s.markOrder {
		m := s.marks[name]
		c.Marks = append(c.Marks, MarkInfo{Name: name, Label: label(m.Label, name), Own: !content.StandardMark(name), Fields: describe(m.Fields)})
	}
	return c
}

func describe(fields []schema.Field) map[string]any {
	order := make([]string, len(fields))
	for i, f := range fields {
		order[i] = f.Name
	}
	out := schema.JSONSchema(fields)
	out["x-order"] = order
	return out
}

// CatalogJSON is Catalog as JSON, for a data attribute or a script.
func (s *Set) CatalogJSON() string {
	raw, err := json.Marshal(s.Catalog())
	if err != nil {
		panic(fmt.Sprintf("contentui: a field has a Default that is not JSON: %v", err))
	}
	return string(raw)
}

func label(given, name string) string {
	if given != "" {
		return given
	}
	words := strings.ReplaceAll(strings.ReplaceAll(name, "_", " "), "-", " ")
	return strings.ToUpper(words[:1]) + words[1:]
}
