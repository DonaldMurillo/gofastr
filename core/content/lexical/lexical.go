// Package lexical converts the JSON of a Lexical editor state to a
// content.Document and back.
package lexical

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/content"
	"github.com/DonaldMurillo/gofastr/core/content/internal/editorjson"
	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
)

// Node is a serialized Lexical node, whose own fields sit next to type.
type Node = map[string]any

// Options names what an editor holds beyond Lexical's own nodes.
type Options struct {
	// Blocks are the app's own blocks the editor has a node for. The node
	// has the block's name as its type and its properties as fields.
	Blocks []string
	// Image is the type of the editor's image node, a block with src,
	// altText, width and height; "" for an editor without one.
	Image string
}

// New returns the converter for an editor with the nodes of Lexical's
// rich-text, list, link, code and table packages, its horizontal rule, and
// what o adds.
func New(o Options) content.Format { return format{o} }

type format struct{ o Options }

func (format) Name() string { return "lexical" }

var marks = []struct {
	bit  int
	name string
}{
	{1, content.Bold}, {2, content.Italic}, {4, content.Strike}, {8, content.Underline}, {16, content.InlineCode},
	{32, content.Subscript}, {64, content.Superscript}, {128, content.Highlight},
	{256, "lowercase"}, {512, "uppercase"}, {1024, "capitalize"},
}

// The fields every element node has, and the ones a page has no use for.
var plumbing = []string{"type", "version", "children", "direction", "format", "indent", "textFormat", "textStyle", "$"}

func unsupported(what string, args ...any) error {
	return fmt.Errorf("content: lexical has no "+what+": %w", append(args, content.ErrUnsupported)...)
}

func str(n Node, key string) string {
	s, _ := n[key].(string)
	return s
}

func num(n Node, key string) float64 {
	f, _ := n[key].(float64)
	return f
}

// Read and bound every child before conversion, including inline links,
// code inside code and the rows and cells consumed by table.
func readChildren(n Node, depth int) error {
	if depth > content.MaxDepth {
		return fmt.Errorf("content: lexical nodes nest more than %d deep", content.MaxDepth)
	}
	raw, exists := n["children"]
	if !exists {
		return nil
	}
	list, ok := raw.([]any)
	if !ok {
		return unsupported("children outside an array")
	}
	nodes := make([]Node, len(list))
	for i, c := range list {
		child, ok := c.(Node)
		if !ok || str(child, "type") == "" {
			return unsupported("child without a node type")
		}
		if err := readChildren(child, depth+1); err != nil {
			return err
		}
		nodes[i] = child
	}
	n["children"] = nodes
	return nil
}

func children(n Node) []Node {
	nodes, _ := n["children"].([]Node)
	return nodes
}

func (f format) Decode(data []byte) (content.Document, error) {
	var state struct {
		Root Node `json:"root"`
	}
	if err := jsonexact.Unmarshal(data, &state); err != nil {
		return content.Document{}, fmt.Errorf("content: lexical: %w", err)
	}
	if str(state.Root, "type") != "root" {
		return content.Document{}, fmt.Errorf("content: lexical data has no root node")
	}
	if err := readChildren(state.Root, 0); err != nil {
		return content.Document{}, err
	}
	r := reader{f}
	blocks, err := r.blocks(children(state.Root))
	if err != nil {
		return content.Document{}, err
	}
	d := content.Document{Blocks: blocks}
	if err := d.Check(); err != nil {
		return content.Document{}, err
	}
	return d.Normalize(), nil
}

type reader struct{ f format }

// blocks reads a container's children. Lexical lets loose text sit next to
// blocks, and that text becomes a paragraph.
func (r reader) blocks(nodes []Node) ([]content.Block, error) {
	var out []content.Block
	for i := 0; i < len(nodes); {
		j := i
		for j < len(nodes) && r.inline(nodes[j]) {
			j++
		}
		if j > i {
			blocks, err := r.text(content.Block{Type: content.Paragraph}, nodes[i:j])
			if err != nil {
				return nil, err
			}
			out, i = append(out, blocks...), j
			continue
		}
		blocks, err := r.block(nodes[i])
		if err != nil {
			return nil, err
		}
		out = append(out, blocks...)
		i++
	}
	return out, nil
}

func (r reader) inline(n Node) bool {
	switch str(n, "type") {
	case "text", "linebreak", "tab", "link", "autolink", "hashtag", "code-highlight":
		return true
	default:
		return false
	}
}

func (r reader) block(n Node) ([]content.Block, error) {
	one := func(b content.Block, err error) ([]content.Block, error) { return []content.Block{b}, err }
	switch t := str(n, "type"); t {
	case "paragraph":
		if num(n, "indent") > 0 {
			return nil, unsupported("place on a page for an indented paragraph")
		}
		return r.text(content.Block{Type: content.Paragraph, Props: alignOf(n)}, children(n))
	case "heading":
		level, _ := strconv.Atoi(strings.TrimPrefix(str(n, "tag"), "h"))
		props := alignOf(n)
		props["level"] = float64(level)
		return r.text(content.Block{Type: content.Heading, Props: props}, children(n))
	case "quote":
		blocks, err := r.paragraphs(children(n))
		return one(content.Block{Type: content.Quote, Blocks: blocks}, err)
	case "list":
		return one(r.list(n))
	case "code":
		return one(content.Block{Type: content.Code, Props: map[string]any{"language": n["language"]}, Text: codeText(children(n))}, nil)
	case "horizontalrule":
		return one(content.Block{Type: content.Divider}, nil)
	case "table":
		return one(r.table(n))
	default:
		if t == r.f.o.Image && t != "" {
			return one(imageOf(n), nil)
		}
		return one(r.own(n))
	}
}

func (r reader) own(n Node) (content.Block, error) {
	b := content.Block{Type: str(n, "type"), Props: map[string]any{}}
	for k, v := range n {
		if !slices.Contains(plumbing, k) {
			b.Props[k] = v
		}
	}
	blocks, err := r.blocks(children(n))
	b.Blocks = blocks
	return b, err
}

func alignOf(n Node) map[string]any {
	switch a := str(n, "format"); a {
	case "center", "right", "justify":
		return map[string]any{"align": a}
	case "end":
		return map[string]any{"align": "right"}
	default:
		return map[string]any{}
	}
}

func imageOf(n Node) content.Block {
	props := map[string]any{"src": n["src"], "alt": n["altText"]}
	for _, side := range []string{"width", "height"} {
		if v := num(n, side); v > 0 { // the playground writes 0 or "inherit" for none
			props[side] = v
		}
	}
	return content.Block{Type: content.Image, Props: props}
}

func codeText(nodes []Node) []content.Span {
	var out []content.Span
	for _, n := range nodes {
		switch str(n, "type") {
		case "linebreak":
			out = append(out, content.Span{Text: "\n"})
		case "code": // what importing <pre><code> gives
			out = append(out, codeText(children(n))...)
		default:
			out = append(out, content.Span{Text: str(n, "text")})
		}
	}
	return out
}

// text reads inline nodes into blocks like as, more than one when an image
// sits between them.
func (r reader) text(as content.Block, nodes []Node) ([]content.Block, error) {
	part := content.Block{Type: as.Type, Props: as.Props}
	var out []content.Block
	for _, n := range nodes {
		if t := str(n, "type"); t != "" && t == r.f.o.Image {
			out = append(out, part, imageOf(n))
			part = content.Block{Type: as.Type, Props: as.Props}
			continue
		}
		spans, err := r.spans(n, nil)
		if err != nil {
			return nil, err
		}
		part.Text = append(part.Text, spans...)
	}
	return append(out, part), nil
}

func (r reader) spans(n Node, link []content.Mark) ([]content.Span, error) {
	switch t := str(n, "type"); t {
	case "text", "hashtag", "code-highlight":
		return textSpan(n, link)
	case "tab":
		return []content.Span{{Text: "\t", Marks: link}}, nil
	case "linebreak":
		return []content.Span{{Text: "\n", Marks: link}}, nil
	case "link", "autolink":
		if n["isUnlinked"] != true {
			if len(link) != 0 {
				return nil, unsupported("nested links")
			}
			link = []content.Mark{{Type: content.Link, Props: map[string]any{"href": n["url"], "title": n["title"]}}}
		}
		var out []content.Span
		for _, c := range children(n) {
			spans, err := r.spans(c, link)
			if err != nil {
				return nil, err
			}
			out = append(out, spans...)
		}
		return out, nil
	default:
		return nil, unsupported("converter for the inline node %q", t)
	}
}

func textSpan(n Node, link []content.Mark) ([]content.Span, error) {
	s := content.Span{Text: strings.ReplaceAll(str(n, "text"), "\n", " "), Marks: slices.Clip(link)}
	bits := int(num(n, "format"))
	for _, m := range marks {
		if bits&m.bit != 0 {
			s.Marks = append(s.Marks, content.Mark{Type: m.name})
			bits &^= m.bit
		}
	}
	if bits != 0 {
		return nil, unsupported("meaning known for the text format %d", bits)
	}
	if style := str(n, "style"); strings.TrimSpace(style) != "" {
		s.Marks = append(s.Marks, content.Mark{Type: "style", Props: map[string]any{"css": style}})
	}
	return []content.Span{s}, nil
}

// paragraphs reads inline nodes as paragraphs parted by a blank line, the
// way Lexical holds more than one in a quote or a list item.
func (r reader) paragraphs(nodes []Node) ([]content.Block, error) {
	var out []content.Block
	start := 0
	add := func(end int) error {
		blocks, err := r.blocks(nodes[start:end])
		out = append(out, blocks...)
		return err
	}
	for i := 0; i+1 < len(nodes); i++ {
		if str(nodes[i], "type") == "linebreak" && str(nodes[i+1], "type") == "linebreak" {
			if err := add(i); err != nil {
				return nil, err
			}
			start = i + 2
			i++
		}
	}
	return out, add(len(nodes))
}

func (r reader) list(n Node) (content.Block, error) {
	//gofastr:allow(GOFASTR1804) a list block's property, not an HTML attribute
	b := content.Block{Type: content.List, Props: map[string]any{"style": str(n, "listType")}}
	if b.Props["style"] == "number" {
		b.Props["start"] = n["start"]
	}
	for _, c := range children(n) {
		if str(c, "type") != "listitem" {
			return b, unsupported("place on a page for a %q in a list", str(c, "type"))
		}
		blocks, err := r.paragraphs(children(c))
		if err != nil {
			return b, err
		}
		// Lexical keeps a nested list in an item of its own.
		nested := len(blocks) > 0 && !slices.ContainsFunc(blocks, func(b content.Block) bool { return b.Type != content.List })
		if last := len(b.Blocks) - 1; nested && last >= 0 {
			b.Blocks[last].Blocks = append(b.Blocks[last].Blocks, blocks...)
			continue
		}
		item := content.Block{Type: content.ListItem, Blocks: blocks}
		if c["checked"] == true {
			item.Props = map[string]any{"checked": true}
		}
		b.Blocks = append(b.Blocks, item)
	}
	return b, nil
}

func (r reader) table(n Node) (content.Block, error) {
	table := content.Block{Type: content.Table}
	for _, tr := range children(n) {
		if str(tr, "type") != "tablerow" {
			return table, unsupported("place in a table for %q", str(tr, "type"))
		}
		row := content.Block{Type: content.TableRow}
		for _, td := range children(tr) {
			cell, err := r.cell(td)
			if err != nil {
				return table, err
			}
			row.Blocks = append(row.Blocks, cell)
		}
		table.Blocks = append(table.Blocks, row)
	}
	return table, nil
}

func (r reader) cell(td Node) (content.Block, error) {
	if str(td, "type") != "tablecell" {
		return content.Block{}, unsupported("place in a table row for %q", str(td, "type"))
	}
	props := alignOf(td)
	switch td["headerState"] {
	case nil, 0.0:
	case 1.0:
		props["header"] = true
	case 2.0:
		props["header"], props["headerAxis"] = true, "column"
	case 3.0:
		props["header"], props["headerAxis"] = true, "both"
	default:
		return content.Block{}, unsupported("such table header state")
	}
	for from, to := range map[string]string{"colSpan": "colspan", "rowSpan": "rowspan"} {
		if v := num(td, from); v > 1 {
			props[to] = v
		}
	}
	blocks, err := r.blocks(children(td))
	return content.Block{Type: content.TableCell, Props: props, Blocks: blocks}, err
}

func (f format) Encode(d content.Document) ([]byte, error) {
	nodes, err := f.encodeBlocks(d.Normalize().Blocks)
	if err != nil {
		return nil, err
	}
	if len(nodes) == 0 {
		nodes = []any{element("paragraph", nil)}
	}
	return editorjson.Encode(map[string]any{"root": element("root", nodes)})
}

func element(kind string, nodes []any, fields ...any) Node {
	if nodes == nil {
		nodes = []any{}
	}
	n := Node{"type": kind, "version": 1, "direction": nil, "format": "", "indent": 0, "children": nodes}
	for i := 0; i < len(fields); i += 2 {
		n[fields[i].(string)] = fields[i+1]
	}
	return n
}

func (f format) encodeBlocks(blocks []content.Block) ([]any, error) {
	var out []any
	for i := range blocks {
		n, err := f.encodeBlock(&blocks[i])
		if err != nil {
			return nil, err
		}
		if i > 0 && sameLists(&blocks[i-1], &blocks[i]) {
			out = append(out, element("paragraph", nil))
		}
		out = append(out, n)
	}
	return out, nil
}

// sameLists reports two lists the editor would join when it opens them, so
// an empty paragraph, which decoding drops, goes between them.
func sameLists(a, b *content.Block) bool {
	return a.Type == content.List && b.Type == content.List && str(a.Props, "style") == str(b.Props, "style")
}

func (f format) encodeBlock(b *content.Block) (Node, error) {
	align, _ := b.Props["align"].(string)
	switch b.Type {
	case content.Paragraph:
		text, err := encodeText(b.Text)
		return element("paragraph", text, "format", align, "textFormat", 0, "textStyle", ""), err
	case content.Heading:
		text, err := encodeText(b.Text)
		return element("heading", text, "format", align, "tag", fmt.Sprintf("h%v", b.Props["level"])), err
	case content.Quote:
		text, err := encodeParagraphs(b.Blocks, "a quote")
		return element("quote", text), err
	case content.List:
		return f.encodeList(b, 0)
	case content.Code:
		if b.Props["meta"] != nil {
			return nil, unsupported("place for a code block's options")
		}
		return element("code", encodeCode(b.PlainText()), "language", b.Props["language"]), nil
	case content.Divider:
		return Node{"type": "horizontalrule", "version": 1}, nil
	case content.Table:
		return f.encodeTable(b)
	case content.Image:
		return f.encodeImage(b)
	default:
		return f.encodeOwn(b)
	}
}

func (f format) encodeOwn(b *content.Block) (Node, error) {
	if !slices.Contains(f.o.Blocks, b.Type) {
		return nil, unsupported("node for the block %q", b.Type)
	}
	n := Node{}
	maps.Copy(n, b.Props)
	n["type"], n["version"] = b.Type, 1
	if len(b.Text) > 0 {
		return nil, unsupported("place for the text of the block %q", b.Type)
	}
	if len(b.Blocks) > 0 {
		nodes, err := f.encodeBlocks(b.Blocks)
		if err != nil {
			return nil, err
		}
		n["children"] = nodes
	}
	return n, nil
}

func (f format) encodeImage(b *content.Block) (Node, error) {
	if f.o.Image == "" || len(b.Text) > 0 || b.Props["href"] != nil || b.Props["title"] != nil {
		return nil, unsupported("place for this image, or for its caption, title or link")
	}
	n := Node{"type": f.o.Image, "version": 1, "src": b.Props["src"], "altText": "", "width": 0, "height": 0}
	for from, to := range map[string]string{"alt": "altText", "width": "width", "height": "height"} {
		if v := b.Props[from]; v != nil {
			n[to] = v
		}
	}
	return n, nil
}

func encodeText(spans []content.Span) ([]any, error) {
	var out []any
	for i := 0; i < len(spans); {
		href := linkOf(spans[i])
		j := i + 1
		for j < len(spans) && href != nil && sameLink(linkOf(spans[j]), href) {
			j++
		}
		var run []any
		for _, s := range spans[i:j] {
			nodes, err := encodeSpan(s)
			if err != nil {
				return nil, err
			}
			run = append(run, nodes...)
		}
		if href != nil {
			run = []any{element("link", run, "url", href["href"], "title", href["title"], "rel", nil, "target", nil)}
		}
		out, i = append(out, run...), j
	}
	return out, nil
}

func linkOf(s content.Span) map[string]any {
	for _, m := range s.Marks {
		if m.Type == content.Link {
			return m.Props
		}
	}
	return nil
}

func sameLink(a, b map[string]any) bool {
	return a != nil && str(a, "href") == str(b, "href") && str(a, "title") == str(b, "title")
}

func encodeSpan(s content.Span) ([]any, error) {
	bits, style := 0, ""
	for _, m := range s.Marks {
		i := slices.IndexFunc(marks, func(k struct {
			bit  int
			name string
		}) bool {
			return k.name == m.Type
		})
		switch {
		case i >= 0:
			bits |= marks[i].bit
		case m.Type == "style":
			style, _ = m.Props["css"].(string)
		case m.Type == content.Link:
			_, href := m.Props["href"].(string)
			_, title := m.Props["title"].(string)
			if !href || (!title && m.Props["title"] != nil) {
				return nil, unsupported("link with non-string href or title")
			}
		default:
			return nil, unsupported("mark %q", m.Type)
		}
	}
	var out []any
	for i, line := range strings.Split(s.Text, "\n") {
		if i > 0 {
			out = append(out, Node{"type": "linebreak", "version": 1})
		}
		if line != "" {
			out = append(out, textNode("text", line, bits, style))
		}
	}
	return out, nil
}

func textNode(kind, text string, bits int, style string) Node {
	//gofastr:allow(GOFASTR1804) Lexical's own property of a text node, not an HTML attribute
	return Node{"type": kind, "version": 1, "text": text, "format": bits, "style": style, "mode": "normal", "detail": 0}
}

func encodeCode(text string) []any {
	if text == "" {
		return nil
	}
	var out []any
	for i, line := range strings.Split(text, "\n") {
		if i > 0 {
			out = append(out, Node{"type": "linebreak", "version": 1})
		}
		for j, part := range strings.Split(line, "\t") {
			if j > 0 {
				tab := textNode("tab", "\t", 0, "")
				tab["detail"] = 2
				out = append(out, tab)
			}
			if part != "" {
				out = append(out, textNode("code-highlight", part, 0, ""))
			}
		}
	}
	return out
}

func encodeParagraphs(blocks []content.Block, where string) ([]any, error) {
	var out []any
	for i := range blocks {
		if blocks[i].Type != content.Paragraph || len(blocks[i].Props) > 0 {
			return nil, unsupported("place in %s for a %s", where, blocks[i].Type)
		}
		if i > 0 {
			br := Node{"type": "linebreak", "version": 1}
			out = append(out, br, br)
		}
		text, err := encodeText(blocks[i].Text)
		if err != nil {
			return nil, err
		}
		out = append(out, text...)
	}
	return out, nil
}

func (f format) encodeList(b *content.Block, indent int) (Node, error) {
	style, ok := b.Props["style"].(string)
	if !ok {
		return nil, unsupported("list with non-string style")
	}
	start, tag := b.Props["start"], "ul"
	if start == nil {
		start = 1
	}
	if style == "number" {
		tag = "ol"
	}
	var items []any
	value := 1
	if s, ok := start.(float64); ok {
		value = int(s)
	}
	for i := range b.Blocks {
		blocks := b.Blocks[i].Blocks
		at := slices.IndexFunc(blocks, func(b content.Block) bool { return b.Type == content.List })
		if at < 0 {
			at = len(blocks)
		}
		text, err := encodeParagraphs(blocks[:at], "a list item")
		if err != nil {
			return nil, err
		}
		item := element("listitem", text, "value", value, "indent", indent)
		if style == "check" {
			item["checked"] = b.Blocks[i].Props["checked"] == true
		}
		value++
		nested, err := f.encodeNested(blocks[at:], value, indent)
		if err != nil {
			return nil, err
		}
		items = append(append(items, item), nested...)
	}
	return element("list", items, "listType", style, "start", start, "tag", tag), nil
}

// encodeNested is the lists inside an item, each an item of its own there.
func (f format) encodeNested(lists []content.Block, value, indent int) ([]any, error) {
	var items []any
	for i := range lists {
		if lists[i].Type != content.List {
			return nil, unsupported("place in a list item for a %s after a list", lists[i].Type)
		}
		sub, err := f.encodeList(&lists[i], indent+1)
		if err != nil {
			return nil, err
		}
		items = append(items, element("listitem", []any{sub}, "value", value, "indent", indent))
	}
	return items, nil
}

func (f format) encodeCell(c *content.Block) (Node, error) {
	nodes, err := f.encodeBlocks(c.Blocks)
	if err != nil {
		return nil, err
	}
	if len(nodes) == 0 {
		nodes = []any{element("paragraph", nil)}
	}
	align, _ := c.Props["align"].(string)
	cell := element("tablecell", nodes, "format", align, "headerState", 0, "colSpan", 1, "rowSpan", 1, "backgroundColor", nil)
	if c.Props["header"] == true {
		switch c.Props["headerAxis"] {
		case "column":
			cell["headerState"] = 2
		case "both":
			cell["headerState"] = 3
		case nil:
			cell["headerState"] = 1
		default:
			return nil, unsupported("such table header axis")
		}
	}
	for from, to := range map[string]string{"colspan": "colSpan", "rowspan": "rowSpan"} {
		if v := c.Props[from]; v != nil {
			cell[to] = v
		}
	}
	return cell, nil
}

func (f format) encodeTable(b *content.Block) (Node, error) {
	var rows []any
	for i := range b.Blocks {
		var cells []any
		for j := range b.Blocks[i].Blocks {
			cell, err := f.encodeCell(&b.Blocks[i].Blocks[j])
			if err != nil {
				return nil, err
			}
			cells = append(cells, cell)
		}
		rows = append(rows, element("tablerow", cells))
	}
	return element("table", rows), nil
}
