// Package prosemirror converts the JSON of an editor built on ProseMirror,
// such as Tiptap, to a content.Document and back.
package prosemirror

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/content"
	"github.com/DonaldMurillo/gofastr/core/content/internal/editorjson"
	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
)

// Node is a ProseMirror node, as Node.toJSON writes it.
type Node struct {
	Type    string         `json:"type"`
	Attrs   map[string]any `json:"attrs,omitempty"`
	Content []Node         `json:"content,omitempty"`
	Marks   []Mark         `json:"marks,omitempty"`
	Text    string         `json:"text,omitempty"`
}

// Mark is a ProseMirror mark.
type Mark struct {
	Type  string         `json:"type"`
	Attrs map[string]any `json:"attrs,omitempty"`
}

// Schema says how one editor spells what it holds. A type left out of
// Nodes or Marks is one the editor has no place for.
type Schema struct {
	// Name is the format's name.
	Name string
	// Nodes gives the editor's name for each content block type. The keys
	// "list.bullet", "list.number", "list.check" and "list_item.check"
	// name the lists, "table_cell.header" the header cell, and "break" the
	// line break.
	Nodes map[string]string
	// Marks gives the editor's name for each content mark.
	Marks map[string]string
	// Attrs gives the editor's attribute for each property a standard block
	// or mark can hold there, keyed "type.property". Encode refuses one that
	// is not listed, since the editor would drop it without a word.
	Attrs map[string]string
	// CodeAlone is set when the editor's code mark excludes every other.
	CodeAlone bool
	// InlineImage is set when the editor holds images inside paragraphs.
	InlineImage bool
	// Ignore lists attributes, "node.attr" in the editor's names or "attr"
	// for every node, that are dropped, as target, rel, class, id and
	// colwidth of the standard nodes always are. Any other attribute with
	// no property here is kept, for the block set to refuse.
	Ignore []string
	// Custom converts nodes of a shape of their own, by the editor's name.
	Custom map[string]Custom
}

// Custom converts one node whose shape is not a block with the node's
// attributes as properties.
type Custom struct {
	// Block is the content type Encode writes.
	Block string
	// Decode and Encode get blocks and nodes to convert what is inside.
	Decode func(n Node, blocks func([]Node) ([]content.Block, error)) (content.Block, error)
	Encode func(b content.Block, nodes func([]content.Block) ([]Node, error)) (Node, error)
}

var always = []string{"target", "rel", "class", "id", "colwidth"}

// Tiptap is the schema of Tiptap's own extensions: StarterKit, TextAlign,
// Image, the list, table, highlight, sub and superscript extensions, and
// Details.
func Tiptap() Schema {
	return Schema{
		Name: "tiptap",
		Nodes: map[string]string{
			content.Paragraph: "paragraph", content.Heading: "heading", content.Quote: "blockquote", content.Code: "codeBlock",
			"list.bullet": "bulletList", "list.number": "orderedList", "list.check": "taskList",
			content.ListItem: "listItem", "list_item.check": "taskItem", content.Divider: "horizontalRule", "break": "hardBreak",
			content.Image: "image", content.Table: "table", content.TableRow: "tableRow", content.TableCell: "tableCell",
			"table_cell.header": "tableHeader", content.Toggle: "details",
		},
		Marks: map[string]string{
			content.Bold: "bold", content.Italic: "italic", content.Underline: "underline", content.Strike: "strike",
			content.InlineCode: "code", content.Link: "link", content.Highlight: "highlight",
			content.Subscript: "subscript", content.Superscript: "superscript",
		},
		Attrs: map[string]string{
			"paragraph.align": "textAlign", "heading.align": "textAlign", "heading.level": "level", "code.language": "language",
			"list.start": "start", "list_item.checked": "checked",
			"image.src": "src", "image.alt": "alt", "image.title": "title", "image.width": "width", "image.height": "height",
			"table_cell.colspan": "colspan", "table_cell.rowspan": "rowspan", "table_cell.align": "align",
			"link.href": "href", "link.title": "title",
		},
		CodeAlone: true,
		Ignore:    []string{"orderedList.type"},
		Custom:    map[string]Custom{"details": {Block: content.Toggle, Decode: decodeDetails, Encode: encodeDetails}},
	}
}

// Basic is the schema of prosemirror-schema-basic with the lists of
// prosemirror-schema-list and the tables of prosemirror-tables.
func Basic() Schema {
	return Schema{
		Name: "prosemirror",
		Nodes: map[string]string{
			content.Paragraph: "paragraph", content.Heading: "heading", content.Quote: "blockquote", content.Code: "code_block",
			"list.bullet": "bullet_list", "list.number": "ordered_list", content.ListItem: "list_item",
			content.Divider: "horizontal_rule", "break": "hard_break", content.Image: "image", content.Table: "table",
			content.TableRow: "table_row", content.TableCell: "table_cell", "table_cell.header": "table_header",
		},
		Marks: map[string]string{
			content.Bold: "strong", content.Italic: "em", content.InlineCode: "code", content.Link: "link",
		},
		Attrs: map[string]string{
			"heading.level": "level", "list.start": "order", "image.src": "src", "image.alt": "alt", "image.title": "title",
			"table_cell.colspan": "colspan", "table_cell.rowspan": "rowspan", "link.href": "href", "link.title": "title",
		},
		InlineImage: true,
	}
}

// With returns the schema with nodes for more blocks, each under the same
// name in the editor and with its properties as attributes.
func (s Schema) With(blocks ...string) Schema {
	s.Nodes, s.Attrs = maps.Clone(s.Nodes), maps.Clone(s.Attrs)
	for _, b := range blocks {
		s.Nodes[b] = b
		props, _ := content.StandardBlock(b)
		for _, p := range props {
			s.Attrs[b+"."+p] = p
		}
	}
	return s
}

// Format returns the converter for editors with this schema.
func (s Schema) Format() content.Format {
	f := &format{Schema: s, blocks: map[string]string{}, marks: map[string]string{}, props: map[string]string{}}
	for k, v := range s.Nodes {
		f.blocks[v] = k
	}
	for k, v := range s.Marks {
		f.marks[v] = k
	}
	for k, v := range s.Attrs {
		owner, prop, _ := strings.Cut(k, ".")
		f.props[owner+"."+v] = prop
	}
	return f
}

type format struct {
	Schema
	blocks, marks, props map[string]string // from the editor's names
}

func (f *format) Name() string { return f.Schema.Name }

func (f *format) unsupported(what, name string) error {
	return fmt.Errorf("content: %s has no %s %q: %w", f.Schema.Name, what, name, content.ErrUnsupported)
}

func (f *format) Decode(data []byte) (content.Document, error) {
	var doc Node
	if err := jsonexact.Unmarshal(data, &doc); err != nil {
		return content.Document{}, fmt.Errorf("content: %s: %w", f.Schema.Name, err)
	}
	if doc.Type != "doc" {
		return content.Document{}, fmt.Errorf("content: %s data starts with a %q node, not doc", f.Schema.Name, doc.Type)
	}
	if err := checkDepth(doc.Content, 1); err != nil {
		return content.Document{}, err
	}
	blocks, err := f.decodeBlocks(doc.Content)
	if err != nil {
		return content.Document{}, err
	}
	d := content.Document{Blocks: blocks}
	if err := d.Check(); err != nil {
		return content.Document{}, err
	}
	return d.Normalize(), nil
}

// Check the original tree, including inline nodes and custom wrappers that
// disappear when converted to blocks.
func checkDepth(nodes []Node, depth int) error {
	if depth > content.MaxDepth && len(nodes) > 0 {
		return fmt.Errorf("content: ProseMirror nodes nest more than %d deep", content.MaxDepth)
	}
	for i := range nodes {
		if err := checkDepth(nodes[i].Content, depth+1); err != nil {
			return err
		}
	}
	return nil
}

func (f *format) decodeBlocks(nodes []Node) ([]content.Block, error) {
	var out []content.Block
	for i := range nodes {
		blocks, err := f.decodeBlock(&nodes[i])
		if err != nil {
			return nil, err
		}
		out = append(out, blocks...)
	}
	return out, nil
}

// decodeBlock is more than one block for a paragraph with images in it.
func (f *format) decodeBlock(n *Node) ([]content.Block, error) {
	if c, ok := f.Custom[n.Type]; ok {
		b, err := c.Decode(*n, f.decodeBlocks)
		return []content.Block{b}, err
	}
	name, known := f.blocks[n.Type]
	if !known {
		name = n.Type
	}
	b := content.Block{Type: name}
	switch base, kind, _ := strings.Cut(name, "."); {
	case base == content.List:
		//gofastr:allow(GOFASTR1804) a list block's property, not an HTML attribute
		b = content.Block{Type: base, Props: map[string]any{"style": kind}}
	case kind == "header":
		b = content.Block{Type: base, Props: map[string]any{"header": true}}
	default:
		b.Type = base
	}
	_, standard := content.StandardBlock(b.Type)
	f.takeAttrs(&b, n, standard)
	switch b.Type {
	case content.Paragraph, content.Heading:
		return f.decodeText(b, n.Content)
	case content.Code:
		return f.decodeCode(b, n.Content)
	}
	if f.hasText(n) {
		return f.decodeText(b, n.Content)
	}
	var err error
	b.Blocks, err = f.decodeBlocks(n.Content)
	return []content.Block{b}, err
}

func (f *format) decodeCode(b content.Block, nodes []Node) ([]content.Block, error) {
	for _, c := range nodes {
		if c.Type != "text" || len(c.Marks) > 0 || len(c.Content) > 0 {
			return nil, f.unsupported("place in plain code for", c.Type)
		}
		b.Text = append(b.Text, content.Span{Text: c.Text})
	}
	return []content.Block{b}, nil
}

func (f *format) hasText(n *Node) bool {
	return slices.ContainsFunc(n.Content, func(c Node) bool { return c.Type == "text" || f.blocks[c.Type] == "break" })
}

func (f *format) takeAttrs(b *content.Block, n *Node, standard bool) {
	for name, v := range n.Attrs {
		if v == nil || standard && slices.Contains(always, name) || slices.Contains(f.Ignore, name) || slices.Contains(f.Ignore, n.Type+"."+name) {
			continue
		}
		if to, ok := f.props[b.Type+"."+name]; ok {
			name = to
		}
		if b.Props == nil {
			b.Props = map[string]any{}
		}
		b.Props[name] = v
	}
}

func (f *format) decodeText(b content.Block, nodes []Node) ([]content.Block, error) {
	var out []content.Block
	part := content.Block{Type: b.Type, Props: b.Props}
	for i := range nodes {
		n := &nodes[i]
		marks, err := f.decodeMarks(n)
		if err != nil {
			return nil, err
		}
		switch {
		case n.Type == "text":
			part.Text = append(part.Text, content.Span{Text: strings.ReplaceAll(n.Text, "\n", " "), Marks: marks})
		case f.blocks[n.Type] == "break":
			part.Text = append(part.Text, content.Span{Text: "\n", Marks: marks})
		case f.blocks[n.Type] == content.Image:
			image := content.Block{Type: content.Image, Props: map[string]any{}}
			f.takeAttrs(&image, n, true)
			for _, m := range marks {
				if m.Type != content.Link || len(marks) > 1 {
					return nil, f.unsupported("mark on an inline image", m.Type)
				}
				image.Props["href"] = m.Props["href"]
			}
			out = append(out, part, image)
			part = content.Block{Type: b.Type, Props: b.Props}
		default:
			return nil, f.unsupported("converter for the inline node", n.Type)
		}
	}
	return append(out, part), nil
}

func (f *format) decodeMarks(n *Node) ([]content.Mark, error) {
	var out []content.Mark
	for _, m := range n.Marks {
		name, known := f.marks[m.Type]
		if !known {
			name = m.Type
		}
		as := content.Block{Type: name}
		f.takeAttrs(&as, &Node{Type: m.Type, Attrs: m.Attrs}, content.StandardMark(name))
		out = append(out, content.Mark{Type: name, Props: as.Props})
	}
	return out, nil
}

func (f *format) Encode(d content.Document) ([]byte, error) {
	nodes, err := f.encodeBlocks(d.Normalize().Blocks)
	if err != nil {
		return nil, err
	}
	doc := Node{Type: "doc", Content: f.filled(nodes)}
	return editorjson.Encode(doc)
}

// filled is nodes, or the one empty paragraph an editor needs in place of
// nothing.
func (f *format) filled(nodes []Node) []Node {
	if len(nodes) == 0 {
		return []Node{{Type: f.Nodes[content.Paragraph]}}
	}
	return nodes
}

func (f *format) encodeBlocks(blocks []content.Block) ([]Node, error) {
	var out []Node
	for i := range blocks {
		n, err := f.encodeBlock(&blocks[i], "")
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, nil
}

// encodeBlock writes b; kind is the style of the list an item is in.
func (f *format) encodeBlock(b *content.Block, kind string) (Node, error) {
	for name, c := range f.Custom {
		if c.Block == b.Type {
			n, err := c.Encode(*b, f.encodeBlocks)
			n.Type = name
			return n, err
		}
	}
	return f.encodeNode(b, kind)
}

func (f *format) encodeNode(b *content.Block, kind string) (Node, error) {
	if len(b.Text) > 0 && len(b.Blocks) > 0 {
		return Node{}, f.unsupported("place for both text and child blocks in", b.Type)
	}
	if b.Type == content.List {
		kind, _ = b.Props["style"].(string)
	}
	key, drop := nodeKey(b, kind)
	name, ok := f.Nodes[key]
	if !ok {
		return Node{}, f.unsupported("node for the block", key)
	}
	if b.Type == content.Image {
		return f.encodeImage(b, Node{Type: name})
	}
	_, standard := content.StandardBlock(b.Type)
	attrs, err := f.attrs(b.Type, !standard, b.Props, drop)
	if err != nil {
		return Node{}, err
	}
	n := Node{Type: name, Attrs: attrs}
	if b.Type == content.Code {
		if text := b.PlainText(); text != "" {
			n.Content = []Node{{Type: "text", Text: text}}
		}
		return n, nil
	}
	if len(b.Text) > 0 {
		n.Content, err = f.encodeText(b.Text)
		return n, err
	}
	for i := range b.Blocks {
		c, err := f.encodeBlock(&b.Blocks[i], kind)
		if err != nil {
			return Node{}, err
		}
		n.Content = append(n.Content, c)
	}
	return f.shape(b, n), nil
}

// nodeKey is the key of b in Schema.Nodes, and the property it stands for.
func nodeKey(b *content.Block, listStyle string) (key, drop string) {
	switch {
	case b.Type == content.List:
		return "list." + listStyle, "style"
	case b.Type == content.ListItem && listStyle == "check":
		return "list_item.check", ""
	case b.Type == content.TableCell && b.Props["header"] == true:
		return "table_cell.header", "header"
	default:
		return b.Type, ""
	}
}

// shape adds the paragraphs ProseMirror's own schemas ask for where a
// document may have none. Normalize takes them out again.
func (f *format) shape(b *content.Block, n Node) Node {
	switch b.Type {
	case content.ListItem:
		if len(b.Blocks) == 0 || b.Blocks[0].Type != content.Paragraph {
			n.Content = append(f.filled(nil), n.Content...)
		}
	case content.TableCell, content.Quote, content.Callout, content.Column:
		n.Content = f.filled(n.Content)
	}
	return n
}

// attrs is the editor's spelling of props. A block or mark that is not a
// standard one is the app's, and has its properties under their own names.
func (f *format) attrs(owner string, own bool, props map[string]any, drop ...string) (map[string]any, error) {
	out := map[string]any{}
	for _, name := range slices.Sorted(maps.Keys(props)) {
		if slices.Contains(drop, name) {
			continue
		}
		to, ok := f.Attrs[owner+"."+name]
		if !ok && !own {
			return nil, f.unsupported("place for the property", owner+"."+name)
		}
		out[orStr(to, name)] = props[name]
	}
	return out, nil
}

func orStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (f *format) encodeImage(b *content.Block, n Node) (Node, error) {
	if len(b.Text) > 0 {
		return Node{}, f.unsupported("place for", "an image's caption")
	}
	if href, ok := b.Props["href"]; ok {
		if !f.InlineImage || f.Marks[content.Link] == "" {
			return Node{}, f.unsupported("place for", "an image's link")
		}
		n.Marks = []Mark{{Type: f.Marks[content.Link], Attrs: map[string]any{"href": href}}}
	}
	var err error
	if n.Attrs, err = f.attrs(content.Image, false, b.Props, "href"); err != nil {
		return Node{}, err
	}
	if f.InlineImage {
		return Node{Type: f.Nodes[content.Paragraph], Content: []Node{n}}, nil
	}
	return n, nil
}

func (f *format) encodeText(spans []content.Span) ([]Node, error) {
	var out []Node
	for _, s := range spans {
		marks, err := f.encodeMarks(s.Marks)
		if err != nil {
			return nil, err
		}
		for i, line := range strings.Split(s.Text, "\n") {
			if i > 0 {
				if f.Nodes["break"] == "" {
					return nil, f.unsupported("node for", "a line break")
				}
				out = append(out, Node{Type: f.Nodes["break"], Marks: marks})
			}
			if line != "" {
				out = append(out, Node{Type: "text", Text: line, Marks: marks})
			}
		}
	}
	return out, nil
}

func (f *format) encodeMarks(marks []content.Mark) ([]Mark, error) {
	var out []Mark
	for _, m := range marks {
		name, ok := f.Marks[m.Type]
		if !ok {
			return nil, f.unsupported("mark", m.Type)
		}
		if m.Type == content.InlineCode && f.CodeAlone && len(marks) > 1 {
			return nil, f.unsupported("way to put another mark on", m.Type)
		}
		attrs, err := f.attrs(m.Type, !content.StandardMark(m.Type), m.Props)
		if err != nil {
			return nil, err
		}
		out = append(out, Mark{Type: name, Attrs: attrs})
	}
	return out, nil
}

func decodeDetails(n Node, blocks func([]Node) ([]content.Block, error)) (content.Block, error) {
	b := content.Block{Type: content.Toggle, Props: map[string]any{"summary": "", "open": n.Attrs["open"] == true}}
	for _, c := range n.Content {
		if c.Type != "detailsSummary" {
			if c.Type != "detailsContent" {
				return b, fmt.Errorf("content: a details node holds a %q: %w", c.Type, content.ErrUnsupported)
			}
			inner, err := blocks(c.Content)
			if err != nil {
				return b, err
			}
			b.Blocks = append(b.Blocks, inner...)
			continue
		}
		var words strings.Builder
		for _, t := range c.Content {
			if len(t.Marks) > 0 || t.Type != "text" {
				return b, fmt.Errorf("content: a details summary is plain text: %w", content.ErrUnsupported)
			}
			words.WriteString(t.Text)
		}
		b.Props["summary"] = strings.Join(strings.Fields(words.String()), " ")
	}
	return b, nil
}

func encodeDetails(b content.Block, nodes func([]content.Block) ([]Node, error)) (Node, error) {
	inner, err := nodes(b.Blocks)
	if len(inner) == 0 {
		inner = []Node{{Type: "paragraph"}}
	}
	summary := Node{Type: "detailsSummary"}
	if s, _ := b.Props["summary"].(string); s != "" {
		summary.Content = []Node{{Type: "text", Text: s}}
	}
	n := Node{Content: []Node{summary, {Type: "detailsContent", Content: inner}}}
	if b.Props["open"] == true {
		n.Attrs = map[string]any{"open": true}
	}
	return n, err
}
