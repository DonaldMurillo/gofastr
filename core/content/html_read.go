package content

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

func readHTML(src string) (Document, error) {
	nodes, err := html.ParseFragment(strings.NewReader(src), &html.Node{Type: html.ElementNode, Data: "body", DataAtom: atom.Body})
	if err != nil {
		return Document{}, fmt.Errorf("content: %w", err)
	}
	f := &flow{}
	for _, n := range nodes {
		if !withinDepth(n, 0) {
			return Document{}, fmt.Errorf("content: the HTML nests more than %d deep", maxHTMLDepth)
		}
		f.walk(n, nil)
	}
	f.flush()
	if f.err != nil {
		return Document{}, f.err
	}
	d := Document{Blocks: f.blocks}
	if err := d.Check(); err != nil {
		return Document{}, err
	}
	return d.Normalize(), nil
}

// flow collects the blocks of one container. Loose text gathers in text
// until a block ends it, and then becomes a block like as.
type flow struct {
	blocks []Block
	text   []Span
	as     *Block
	err    error
}

func (f *flow) flush() {
	if len(f.text) == 0 {
		return
	}
	b := Block{Type: Paragraph}
	if f.as != nil {
		b = Block{Type: f.as.Type, Props: f.as.Props}
	}
	b.Text, f.text = f.text, nil
	f.blocks = append(f.blocks, b)
}

func (f *flow) push(b Block) {
	f.flush()
	f.blocks = append(f.blocks, b)
}

func (f *flow) fail(format string, args ...any) {
	if f.err == nil {
		f.err = fmt.Errorf("content: "+format, args...)
	}
}

func (f *flow) children(n *html.Node, marks []Mark) {
	for c := n.FirstChild; c != nil && f.err == nil; c = c.NextSibling {
		f.walk(c, marks)
	}
}

// inside reads n's children as a container of their own.
func (f *flow) inside(n *html.Node, marks []Mark) []Block {
	return f.nested(func(sub *flow) { sub.children(n, marks) })
}

// nested is the blocks read finds one level down.
func (f *flow) nested(read func(sub *flow)) []Block {
	var sub flow
	read(&sub)
	sub.flush()
	if sub.err != nil && f.err == nil {
		f.err = sub.err
	}
	return sub.blocks
}

const maxHTMLDepth = 2 * MaxDepth

// Bound the whole tree before any walk, including checkbox and plain text searches.
func withinDepth(n *html.Node, depth int) bool {
	if n.Type != html.ElementNode {
		return true
	}
	if depth >= maxHTMLDepth {
		return false
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if !withinDepth(c, depth+1) {
			return false
		}
	}
	return true
}

// Elements that hold no content of the page.
var skippedTags = map[atom.Atom]bool{
	atom.Script: true, atom.Style: true, atom.Template: true, atom.Noscript: true, atom.Title: true,
	atom.Meta: true, atom.Link: true, atom.Base: true, atom.Head: true, atom.Colgroup: true, atom.Col: true, atom.Wbr: true,
}

// Elements that show something other than their text.
var refusedTags = map[atom.Atom]bool{
	atom.Iframe: true, atom.Video: true, atom.Audio: true, atom.Object: true, atom.Embed: true, atom.Canvas: true,
	atom.Svg: true, atom.Math: true, atom.Input: true, atom.Select: true, atom.Textarea: true, atom.Button: true,
	atom.Map: true, atom.Meter: true, atom.Progress: true, atom.Frameset: true,
}

var tagMarks = map[atom.Atom]string{
	atom.Strong: Bold, atom.B: Bold, atom.Em: Italic, atom.I: Italic, atom.U: Underline, atom.S: Strike, atom.Del: Strike,
	atom.Strike: Strike, atom.Mark: Highlight, atom.Sub: Subscript, atom.Sup: Superscript, atom.Code: InlineCode,
}

// Elements that end the paragraph before them and start another.
var breakingTags = map[atom.Atom]bool{
	atom.Div: true, atom.Section: true, atom.Article: true, atom.Main: true, atom.Header: true, atom.Footer: true,
	atom.Nav: true, atom.Aside: true, atom.Address: true, atom.Center: true, atom.Dl: true, atom.Dt: true, atom.Dd: true,
	atom.Fieldset: true, atom.Form: true, atom.Legend: true, atom.Hgroup: true, atom.Search: true, atom.Li: true,
	atom.Tr: true, atom.Td: true, atom.Th: true, atom.Caption: true, atom.Figure: true, atom.Figcaption: true, atom.Summary: true,
}

func (f *flow) walk(n *html.Node, marks []Mark) {
	switch n.Type {
	case html.TextNode:
		if strings.TrimLeft(n.Data, " \t\r\n\f") != "" || len(f.text) > 0 {
			f.text = append(f.text, Span{Text: strings.NewReplacer("\n", " ", "\x00", "").Replace(n.Data), Marks: marks})
		}
	case html.ElementNode:
		f.element(n, marks)
	}
}

func (f *flow) element(n *html.Node, marks []Mark) {
	switch {
	case attrOf(n, blockAttr) != "":
		f.custom(attrOf(n, blockAttr))
	case n.Namespace != "" || refusedTags[n.DataAtom]:
		f.fail("a <%s> has no block: %w", n.Data, ErrUnsupported)
	case skippedTags[n.DataAtom]:
	case f.blockElement(n, marks):
	case breakingTags[n.DataAtom]:
		f.flush()
		f.children(n, styleMarks(n, marks))
		f.flush()
	default:
		f.inline(n, marks)
	}
}

func (f *flow) inline(n *html.Node, marks []Mark) {
	if name, ok := tagMarks[n.DataAtom]; ok && !(name == Bold && styleOf(n, "font-weight") == "normal") {
		marks = addMark(marks, Mark{Type: name})
	}
	marks = styleMarks(n, marks)
	switch n.DataAtom {
	case atom.Br:
		f.text = append(f.text, Span{Text: "\n", Marks: marks})
		return
	case atom.Img:
		f.image(n, marks)
		return
	case atom.A:
		if href := attrOf(n, "href"); href != "" {
			marks = addMark(marks, Mark{Type: Link, Props: propsOf("href", href, "title", attrOf(n, "title"))})
		}
	}
	f.children(n, marks)
}

// blockElement reads n as a block of its own and reports whether it is one.
func (f *flow) blockElement(n *html.Node, marks []Mark) bool {
	switch n.DataAtom {
	case atom.P:
		f.textBlock(n, marks, Block{Type: Paragraph, Props: propsOf("align", alignOf(n))})
	case atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6:
		f.textBlock(n, marks, Block{Type: Heading, Props: withProp(propsOf("align", alignOf(n)), "level", float64(n.Data[1]-'0'))})
	case atom.Ul, atom.Ol, atom.Menu:
		f.push(f.list(n, marks))
	case atom.Blockquote:
		f.push(Block{Type: Quote, Blocks: f.inside(n, marks)})
	case atom.Pre:
		f.code(n)
	case atom.Hr:
		f.push(Block{Type: Divider})
	case atom.Table:
		f.table(n, marks)
	case atom.Details:
		f.toggle(n, marks)
	case atom.Figure:
		f.figure(n, marks)
	case atom.Aside:
		v := attrOf(n, "data-callout")
		if v == "" {
			return false
		}
		f.push(Block{Type: Callout, Props: propsOf("variant", v, "title", attrOf(n, "data-title")), Blocks: f.inside(n, marks)})
	case atom.Div:
		if attrOf(n, "data-columns") == "" {
			return false
		}
		f.columns(n, marks)
	default:
		return false
	}
	return true
}

func (f *flow) textBlock(n *html.Node, marks []Mark, as Block) {
	f.flush()
	outer := f.as
	f.as = &as
	f.children(n, styleMarks(n, marks))
	f.flush()
	f.as = outer
}

func (f *flow) custom(raw string) {
	var b Block
	d := Document{}
	if err := d.UnmarshalJSON([]byte(`{"blocks":[` + raw + `]}`)); err != nil || len(d.Blocks) != 1 {
		f.fail("a %s attribute does not hold one block's JSON", blockAttr)
		return
	}
	b = d.Blocks[0]
	f.push(b)
}

func (f *flow) image(n *html.Node, marks []Mark) {
	props := propsOf("src", attrOf(n, "src"), "alt", attrOf(n, "alt"), "title", attrOf(n, "title"))
	for _, side := range []string{"width", "height"} {
		if v, err := strconv.Atoi(attrOf(n, side)); err == nil && v > 0 {
			props = withProp(props, side, float64(v))
		}
	}
	for _, m := range marks {
		if m.Type == Link {
			props = withProp(props, "href", m.Props["href"])
		}
	}
	f.push(Block{Type: Image, Props: props})
}

// figure gives a figcaption to the image before it; a figure around
// something else is read as its parts.
func (f *flow) figure(n *html.Node, marks []Mark) {
	f.flush()
	for c := n.FirstChild; c != nil && f.err == nil; c = c.NextSibling {
		last := len(f.blocks) - 1
		if c.DataAtom != atom.Figcaption || last < 0 || f.blocks[last].Type != Image {
			f.walk(c, marks)
			continue
		}
		f.flush()
		for i, b := range f.inside(c, marks) {
			if b.Type != Paragraph {
				f.fail("a caption holds a %s: %w", b.Type, ErrUnsupported)
			}
			if i > 0 {
				f.blocks[last].Text = append(f.blocks[last].Text, Span{Text: "\n"})
			}
			f.blocks[last].Text = append(f.blocks[last].Text, b.Text...)
		}
	}
	f.flush()
}

func (f *flow) list(n *html.Node, marks []Mark) Block {
	list, style := Block{Type: List}, "bullet"
	if n.DataAtom == atom.Ol {
		style = "number"
		if start, err := strconv.Atoi(attrOf(n, "start")); err == nil {
			list.Props = withProp(list.Props, "start", float64(start))
		}
	}
	for c := n.FirstChild; c != nil && f.err == nil; c = c.NextSibling {
		switch {
		case c.Type == html.CommentNode, c.Type != html.ElementNode && strings.TrimSpace(c.Data) == "":
		case c.DataAtom == atom.Li:
			item, check := f.item(c, marks)
			if check {
				style = "check"
			}
			list.Blocks = append(list.Blocks, item)
		default:
			f.strayInList(&list, c, marks)
		}
	}
	list.Props = withProp(list.Props, "style", style)
	return list
}

// strayInList puts what sits straight inside a list, such as another list,
// in the item before it.
func (f *flow) strayInList(list *Block, n *html.Node, marks []Mark) {
	stray := f.nested(func(sub *flow) { sub.walk(n, marks) })
	if len(list.Blocks) == 0 {
		list.Blocks = []Block{{Type: ListItem}}
	}
	last := &list.Blocks[len(list.Blocks)-1]
	last.Blocks = append(last.Blocks, stray...)
}

func (f *flow) item(n *html.Node, marks []Mark) (item Block, check bool) {
	item = Block{Type: ListItem}
	if box := findCheckbox(n); box != nil {
		check = true
		if hasAttr(box, "checked") {
			item.Props = map[string]any{"checked": true}
		}
		box.Parent.RemoveChild(box)
	}
	item.Blocks = f.inside(n, marks)
	return item, check
}

// findCheckbox is the checkbox an item starts with, which may sit in a
// label or paragraph.
func findCheckbox(n *html.Node) *html.Node {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		switch {
		case c.Type == html.TextNode && strings.TrimSpace(c.Data) == "":
		case c.DataAtom == atom.Input && attrOf(c, "type") == "checkbox":
			return c
		case c.DataAtom == atom.Label || c.DataAtom == atom.P || c.DataAtom == atom.Span:
			return findCheckbox(c)
		default:
			return nil
		}
	}
	return nil
}

func plainCodeWrapper(n *html.Node) bool {
	return !hasAttr(n, blockAttr) && !hasAttr(n, "style") && !hasAttr(n, "href")
}

// Use a lone code element's text and metadata, skipping indentation around it.
func codeSource(pre *html.Node) *html.Node {
	src := pre
	for c := pre.FirstChild; c != nil; c = c.NextSibling {
		switch {
		case c.Type == html.CommentNode, c.Type == html.TextNode && strings.TrimSpace(c.Data) == "":
			continue
		case src == pre && c.DataAtom == atom.Code && plainCodeWrapper(c):
			src = c
		default:
			return pre
		}
	}
	return src
}

func codeLanguage(nodes ...*html.Node) string {
	lang := ""
	for _, node := range nodes {
		for _, class := range strings.Fields(attrOf(node, "class")) {
			if l, ok := strings.CutPrefix(class, langPrefix); ok {
				lang = l
			}
		}
	}
	return lang
}

func (f *flow) code(n *html.Node) {
	src := codeSource(n)
	lang := codeLanguage(n, src)
	text := f.rawText(src)
	if lang == blockLanguage {
		f.custom(text)
		return
	}
	f.push(Block{Type: Code, Props: propsOf("language", lang, "meta", attrOf(src, "data-meta")), Text: []Span{{Text: text}}})
}

func (f *flow) rawText(n *html.Node) string {
	code := n.DataAtom == atom.Pre || n.DataAtom == atom.Code
	var sb strings.Builder
	for c := range n.Descendants() {
		switch {
		case c.Type == html.TextNode:
			sb.WriteString(c.Data)
		case c.DataAtom == atom.Br:
			sb.WriteByte('\n')
		case code && c.DataAtom == atom.Span && plainCodeWrapper(c):
			continue
		case code && c.DataAtom == atom.Code && plainCodeWrapper(c) && !hasAttr(c, "data-meta") && codeLanguage(c) == "":
			continue
		case c.Type == html.ElementNode:
			f.fail("a <%s> cannot hold <%s>: %w", n.Data, c.Data, ErrUnsupported)
			return ""
		}
	}
	return sb.String()
}

func (f *flow) table(n *html.Node, marks []Mark) {
	f.flush()
	table := Block{Type: Table}
	var rows func(n *html.Node)
	rows = func(n *html.Node) {
		for c := n.FirstChild; c != nil && f.err == nil; c = c.NextSibling {
			switch c.DataAtom {
			case atom.Thead, atom.Tbody, atom.Tfoot:
				rows(c)
			case atom.Caption:
				f.blocks = append(f.blocks, f.inside(c, marks)...)
			case atom.Tr:
				table.Blocks = append(table.Blocks, f.row(c, marks))
			}
		}
	}
	rows(n)
	f.blocks = append(f.blocks, table)
}

func (f *flow) row(n *html.Node, marks []Mark) Block {
	row := Block{Type: TableRow}
	for c := n.FirstChild; c != nil && f.err == nil; c = c.NextSibling {
		if c.DataAtom != atom.Td && c.DataAtom != atom.Th {
			continue
		}
		props := withProp(propsOf("align", alignOf(c), "headerAxis", attrOf(c, "data-header-axis")), "header", c.DataAtom == atom.Th)
		for _, side := range []string{"colspan", "rowspan"} {
			if v, err := strconv.Atoi(attrOf(c, side)); err == nil && v > 1 {
				props[side] = float64(v)
			}
		}
		row.Blocks = append(row.Blocks, Block{Type: TableCell, Props: props, Blocks: f.inside(c, marks)})
	}
	return row
}

func (f *flow) toggle(n *html.Node, marks []Mark) {
	b := Block{Type: Toggle, Props: map[string]any{"open": hasAttr(n, "open"), "summary": ""}}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.DataAtom == atom.Summary {
			b.Props["summary"] = strings.Join(strings.Fields(f.rawText(c)), " ")
			n.RemoveChild(c)
			break
		}
	}
	b.Blocks = f.inside(n, marks)
	f.push(b)
}

func (f *flow) columns(n *html.Node, marks []Mark) {
	b := Block{Type: Columns}
	for c := n.FirstChild; c != nil && f.err == nil; c = c.NextSibling {
		switch {
		case c.Type == html.CommentNode, c.Type == html.TextNode && strings.TrimSpace(c.Data) == "":
		case c.DataAtom == atom.Div:
			b.Blocks = append(b.Blocks, Block{Type: Column, Blocks: f.inside(c, marks)})
		default:
			f.fail("columns hold only div elements: %w", ErrUnsupported)
		}
	}
	f.push(b)
}

func addMark(marks []Mark, m Mark) []Mark {
	if slices.ContainsFunc(marks, func(old Mark) bool { return old.Type == m.Type }) {
		return marks
	}
	return append(slices.Clip(marks), m)
}

// styleMarks adds the marks an editor writes as inline styles.
func styleMarks(n *html.Node, marks []Mark) []Mark {
	if !hasAttr(n, "style") {
		return marks
	}
	if w := styleOf(n, "font-weight"); w == "bold" || w == "bolder" || len(w) == 3 && w >= "600" {
		marks = addMark(marks, Mark{Type: Bold})
	}
	if styleOf(n, "font-style") == "italic" {
		marks = addMark(marks, Mark{Type: Italic})
	}
	line := styleOf(n, "text-decoration") + " " + styleOf(n, "text-decoration-line")
	if strings.Contains(line, "underline") {
		marks = addMark(marks, Mark{Type: Underline})
	}
	if strings.Contains(line, "line-through") {
		marks = addMark(marks, Mark{Type: Strike})
	}
	return marks
}

func styleOf(n *html.Node, name string) string {
	for decl := range strings.SplitSeq(attrOf(n, "style"), ";") {
		if k, v, ok := strings.Cut(decl, ":"); ok && strings.EqualFold(strings.TrimSpace(k), name) {
			return strings.ToLower(strings.TrimSpace(v))
		}
	}
	return ""
}

func alignOf(n *html.Node) string {
	a := orStr(styleOf(n, "text-align"), strings.ToLower(attrOf(n, "align")))
	for _, class := range strings.Fields(attrOf(n, "class")) {
		if v, ok := strings.CutPrefix(class, alignPrefix); ok {
			a = v
		}
	}
	switch a {
	case "center", "right", "justify":
		return a
	case "end":
		return "right"
	default:
		return ""
	}
}

func attrOf(n *html.Node, name string) string {
	for _, a := range n.Attr {
		if a.Key == name && a.Namespace == "" {
			return a.Val
		}
	}
	return ""
}

func hasAttr(n *html.Node, name string) bool {
	return slices.ContainsFunc(n.Attr, func(a html.Attribute) bool { return a.Key == name })
}

// propsOf is the name and value pairs that are not empty.
func propsOf(pairs ...string) map[string]any {
	out := map[string]any{}
	for i := 0; i < len(pairs); i += 2 {
		if pairs[i+1] != "" {
			out[pairs[i]] = pairs[i+1]
		}
	}
	return out
}
