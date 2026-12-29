package content

import (
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// HTMLOptions changes how a Document is written as HTML.
type HTMLOptions struct {
	// TopLevel is the level a level 1 heading is written at; 0 is 1. The
	// levels below it move with it, down to h6.
	TopLevel int
	// IDPrefix goes in front of each heading's id.
	IDPrefix string
	// Block draws b, or reports false to leave it to Renderer.Standard. The
	// pointer is into the document the Renderer was made for.
	Block func(b *Block) (render.HTML, bool)
	// Mark draws a mark that is not one of the standard ones around inner.
	// A nil Mark leaves inner as it is.
	Mark func(m Mark, inner render.HTML) render.HTML
}

// HTML writes the document in plain elements, which is what a feed, an
// email or an HTML editor takes. All text is escaped, and a link or image
// whose address urlsafe refuses loses it.
func (d Document) HTML(o HTMLOptions) render.HTML { return NewRenderer(d, o).Blocks(d.Blocks) }

// Renderer writes parts of one document as HTML, so code that draws some
// blocks itself can leave the ones between to it.
type Renderer struct {
	o      HTMLOptions
	ids    map[*Block]string
	editor bool
}

// NewRenderer returns a Renderer for d, whose blocks must not change after.
func NewRenderer(d Document, o HTMLOptions) *Renderer {
	r := &Renderer{o: o, ids: map[*Block]string{}}
	d.eachHeading(o.IDPrefix, func(b *Block, ref HeadingRef) { r.ids[b] = ref.ID })
	return r
}

// Blocks writes blocks, a slice of the document's own, asking o.Block first.
func (r *Renderer) Blocks(blocks []Block) render.HTML {
	w := htmlWriter{Renderer: r}
	w.blocks(blocks)
	return render.HTML(w.sb.String())
}

// Standard writes b as its standard element without asking o.Block about b
// itself.
func (r *Renderer) Standard(b *Block) render.HTML {
	w := htmlWriter{Renderer: r}
	w.standard(b)
	return render.HTML(w.sb.String())
}

// Text writes marked text.
func (r *Renderer) Text(spans []Span) render.HTML {
	return (&htmlWriter{Renderer: r}).marked(spans, 0)
}

type htmlWriter struct {
	*Renderer
	sb strings.Builder
}

func (w *htmlWriter) blocks(blocks []Block) {
	for i := range blocks {
		if w.o.Block != nil {
			if h, ok := w.o.Block(&blocks[i]); ok {
				w.sb.WriteString(string(h))
				continue
			}
		}
		w.standard(&blocks[i])
	}
}

// attr writes a name and value the way core/markdown does: escaped, in
// double quotes, and not at all when empty.
func (w *htmlWriter) attr(name, value string) {
	if value == "" {
		return
	}
	w.sb.WriteString(" " + name + `="` + render.Escape(value) + `"`)
}

func (w *htmlWriter) open(tag string, attrs ...string) {
	w.sb.WriteString("<" + tag)
	for i := 0; i < len(attrs); i += 2 {
		w.attr(attrs[i], attrs[i+1])
	}
	w.sb.WriteByte('>')
}

func (w *htmlWriter) wrap(tag string, blocks []Block, attrs ...string) {
	w.open(tag, attrs...)
	w.sb.WriteByte('\n')
	w.blocks(blocks)
	w.sb.WriteString("</" + tag + ">\n")
}

func (w *htmlWriter) standard(b *Block) {
	switch b.Type {
	case Paragraph:
		w.textBlock("p", b)
	case Heading:
		if w.ids[b] == "" {
			return
		}
		level := min(headingLevel(b)+max(w.o.TopLevel, 1)-1, 6)
		w.textBlock("h"+strconv.Itoa(level), b, "id", w.ids[b])
	case List:
		w.list(b)
	case Quote:
		w.wrap("blockquote", b.Blocks)
	case Code:
		w.code(b)
	case Divider:
		w.sb.WriteString("<hr>\n")
	case Image:
		w.image(b)
	case Table:
		w.table(b)
	case Callout:
		w.wrap("aside", b.Blocks, "data-callout", orStr(strProp(b.Props, "variant"), "info"), "data-title", strProp(b.Props, "title"))
	case Toggle:
		w.toggle(b)
	case Columns:
		w.wrap("div", b.Blocks, "data-columns", strconv.Itoa(len(b.Blocks)))
	case Column:
		w.wrap("div", b.Blocks, "data-column", "1")
	default:
		w.other(b)
	}
}

func orStr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// other holds a block HTML has no element for, whole, so reading the HTML
// back gives the block.
func (w *htmlWriter) other(b *Block) {
	if raw, err := marshal(b); err == nil {
		w.open("div", blockAttr, string(raw))
		w.sb.WriteString("</div>\n")
	}
}

func (w *htmlWriter) textBlock(tag string, b *Block, attrs ...string) {
	w.open(tag, append(attrs, "class", alignClass(b), "dir", textDir(b.Text))...)
	w.spans(b.Text)
	w.sb.WriteString("</" + tag + ">\n")
}

func alignClass(b *Block) string {
	switch a := strProp(b.Props, "align"); a {
	case "center", "right", "justify":
		return alignPrefix + a
	default:
		return ""
	}
}

// textDir is "auto" for text with a right-to-left letter in it, so the
// browser takes the direction from the words, and "" for the rest.
func textDir(spans []Span) string {
	for _, s := range spans {
		for _, r := range s.Text {
			if r >= 0x0590 && r <= 0x08FF || r >= 0xFB1D && r <= 0xFDFF || r >= 0xFE70 && r <= 0xFEFF {
				return "auto"
			}
		}
	}
	return ""
}

func (w *htmlWriter) list(b *Block) {
	tag, attrs, style := "ul", []string(nil), strProp(b.Props, "style")
	switch style {
	case "number":
		tag = "ol"
		if n := intProp(b.Props, "start", 1); n != 1 {
			attrs = []string{"start", strconv.Itoa(n)}
		}
	case "check":
		attrs = []string{"class", checkListClass}
	}
	w.open(tag, attrs...)
	w.sb.WriteByte('\n')
	for i := range b.Blocks {
		w.item(&b.Blocks[i], style == "check")
	}
	w.sb.WriteString("</" + tag + ">\n")
}

func (w *htmlWriter) item(b *Block, check bool) {
	rest, text := b.Blocks, []Span(nil)
	if tight(b.Blocks) {
		text, rest = b.Blocks[0].Text, b.Blocks[1:]
	}
	w.open("li", "dir", textDir(text))
	if check {
		w.sb.WriteString(`<label><input type="checkbox" disabled`)
		if boolProp(b.Props, "checked") {
			w.sb.WriteString(" checked")
		}
		w.sb.WriteString("> ")
	}
	w.spans(text)
	if check {
		w.sb.WriteString("</label>")
	}
	if len(rest) > 0 {
		w.sb.WriteByte('\n')
		w.blocks(rest)
	}
	w.sb.WriteString("</li>\n")
}

// tight reports whether an item or cell is one plain paragraph, or one
// followed by lists, which is written without its <p>.
func tight(blocks []Block) bool {
	if len(blocks) == 0 || blocks[0].Type != Paragraph || len(blocks[0].Props) > 0 {
		return false
	}
	return !slices.ContainsFunc(blocks[1:], func(b Block) bool { return b.Type != List })
}

func (w *htmlWriter) code(b *Block) {
	w.sb.WriteString(`<pre tabindex="0"><code`)
	if lang := strProp(b.Props, "language"); lang != "" {
		w.attr("class", langPrefix+lang)
	}
	w.attr("data-meta", strProp(b.Props, "meta"))
	w.sb.WriteString(">" + render.Escape(b.PlainText()) + "\n</code></pre>\n")
}

func (w *htmlWriter) image(b *Block) {
	src := urlsafe.Clean(strProp(b.Props, "src"), urlsafe.ImageSource)
	if src == "" {
		return
	}
	caption := len(b.Text) > 0
	if caption {
		w.sb.WriteString("<figure>")
	}
	href := urlsafe.CleanAnchor(strProp(b.Props, "href"))
	if href != "" {
		w.open("a", "href", href)
	}
	w.sb.WriteString("<img")
	w.attr("src", src)
	w.sb.WriteString(` alt="` + render.Escape(strProp(b.Props, "alt")) + `"`)
	w.attr("title", strProp(b.Props, "title"))
	for _, side := range []string{"width", "height"} {
		if n := intProp(b.Props, side, 0); n > 0 {
			w.attr(side, strconv.Itoa(n))
		}
	}
	w.sb.WriteString(` loading="lazy" decoding="async">`)
	if href != "" {
		w.sb.WriteString("</a>")
	}
	if caption {
		w.sb.WriteString("<figcaption>")
		w.spans(b.Text)
		w.sb.WriteString("</figcaption></figure>")
	}
	w.sb.WriteByte('\n')
}

func (w *htmlWriter) table(b *Block) {
	head := 0
	for head < len(b.Blocks) && headerRow(&b.Blocks[head]) {
		head++
	}
	if head == len(b.Blocks) {
		head = min(head, 1)
	}
	w.sb.WriteString("<table>\n")
	w.rows("thead", b.Blocks[:head])
	w.rows("tbody", b.Blocks[head:])
	w.sb.WriteString("</table>\n")
}

func headerRow(r *Block) bool {
	return len(r.Blocks) > 0 && !slices.ContainsFunc(r.Blocks, func(c Block) bool { return !boolProp(c.Props, "header") })
}

func (w *htmlWriter) rows(tag string, rows []Block) {
	if len(rows) == 0 {
		return
	}
	w.sb.WriteString("<" + tag + ">\n")
	for i := range rows {
		w.sb.WriteString("<tr>")
		for j := range rows[i].Blocks {
			w.cell(&rows[i].Blocks[j])
		}
		w.sb.WriteString("</tr>\n")
	}
	w.sb.WriteString("</" + tag + ">\n")
}

func (w *htmlWriter) cell(b *Block) {
	tag := "td"
	if boolProp(b.Props, "header") {
		tag = "th"
	}
	attrs := []string{"class", alignClass(b)}
	if w.editor {
		attrs = append(attrs, "data-header-axis", strProp(b.Props, "headerAxis"))
	}
	for _, side := range []string{"colspan", "rowspan"} {
		if n := intProp(b.Props, side, 1); n > 1 {
			attrs = append(attrs, side, strconv.Itoa(n))
		}
	}
	if len(b.Blocks) == 1 && tight(b.Blocks) {
		w.open(tag, append(attrs, "dir", textDir(b.Blocks[0].Text))...)
		w.spans(b.Blocks[0].Text)
	} else {
		w.open(tag, attrs...)
		w.blocks(b.Blocks)
	}
	w.sb.WriteString("</" + tag + ">")
}

func (w *htmlWriter) toggle(b *Block) {
	w.sb.WriteString("<details")
	if boolProp(b.Props, "open") {
		w.sb.WriteString(" open")
	}
	w.sb.WriteString("><summary>" + render.Escape(strProp(b.Props, "summary")) + "</summary>\n")
	w.blocks(b.Blocks)
	w.sb.WriteString("</details>\n")
}

func (w *htmlWriter) spans(spans []Span) { w.sb.WriteString(string(w.marked(spans, 0))) }

// marked writes spans whose first depth marks are already open, so
// neighbours under one link share its element.
func (w *htmlWriter) marked(spans []Span, depth int) render.HTML {
	var sb strings.Builder
	for i := 0; i < len(spans); {
		if len(spans[i].Marks) <= depth {
			sb.WriteString(strings.ReplaceAll(render.Escape(spans[i].Text), "\n", "<br>\n"))
			i++
			continue
		}
		m, j := spans[i].Marks[depth], i+1
		for j < len(spans) && len(spans[j].Marks) > depth && sameMark(spans[j].Marks[depth], m) {
			j++
		}
		sb.WriteString(string(w.mark(m, w.marked(spans[i:j], depth+1))))
		i = j
	}
	return render.HTML(sb.String())
}

var markTags = map[string]string{
	Bold: "strong", Italic: "em", Underline: "u", Strike: "s", Highlight: "mark",
	Subscript: "sub", Superscript: "sup", InlineCode: "code",
}

func (w *htmlWriter) mark(m Mark, inner render.HTML) render.HTML {
	if tag, ok := markTags[m.Type]; ok {
		return render.Tag(tag, nil, inner)
	}
	if m.Type != Link {
		if w.o.Mark != nil {
			return w.o.Mark(m, inner)
		}
		return inner
	}
	href := urlsafe.CleanAnchor(strProp(m.Props, "href"))
	if href == "" {
		return inner
	}
	sub := htmlWriter{}
	sub.open("a", "href", href, "title", strProp(m.Props, "title"))
	return render.HTML(sub.sb.String()) + inner + "</a>"
}
