package ui

import (
	"context"
	stdhtml "html"

	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/lazyre"
	"github.com/DonaldMurillo/gofastr/core/markdown"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/searchmode"
)

// MarkdownConfig configures a Markdown renderer.
type MarkdownConfig struct {
	// Source is the raw markdown text (required).
	Source string
	// Compact tightens spacing for inline previews.
	Compact bool
	// Continues keeps the room above a heading that opens this prose, for
	// prose that follows a component of the same article.
	Continues bool
	// Measure caps the line length at --ui-markdown-measure (72ch).
	Measure bool
	// TopLevel is the level a "#" heading renders at, down to h6; 0 is h1. Set 2 inside a page with its own h1.
	TopLevel int
	ID       string
	Class    string
	// ExtraAttrs lands on the root <div>; class, id and data-cui-* are dropped.
	ExtraAttrs html.Attrs
	// Ctx is the request context the code blocks' words are said in.
	Ctx context.Context
}

type markdownNode struct {
	cfg  MarkdownConfig
	body string // the prose as HTML, instead of cfg.Source
}

func (n markdownNode) RenderTo(w *render.Buf) {
	markdownStyle.Register()
	w.WriteString(`<div class="fui-markdown`)
	if n.cfg.Compact {
		w.WriteString(" fui-markdown--compact")
	}
	if n.cfg.Measure {
		w.WriteString(" fui-markdown--measure")
	}
	if n.cfg.Continues {
		w.WriteString(" fui-markdown--continues")
	}
	if n.cfg.Class != "" {
		w.PutByte(' ')
		w.WriteEscaped(n.cfg.Class)
	}
	w.WriteString(`" data-cui-comp="ui-markdown"`)
	if n.cfg.ID != "" {
		w.WriteAttr("id", n.cfg.ID)
	}
	if extra := html.SafeExtraAttrs(n.cfg.ExtraAttrs); len(extra) > 0 {
		w.WriteAttrs(extra)
	}
	w.PutByte('>')
	body := n.body
	if body == "" {
		body = lowerHeadings(string(markdown.RenderHTML(n.cfg.Source)), n.cfg.TopLevel)
	}
	w.WriteString(enrichCodeBlocks(n.cfg.Ctx, scrollTables(body)))
	w.WriteString("</div>")
}

// MarkdownNode returns a lazy [render.Node] for [Markdown], streaming rendered
// prose and highlighted code blocks directly into the page buffer.
func MarkdownNode(cfg MarkdownConfig) render.Node {
	if cfg.Source == "" {
		panic("ui: Markdown requires Source")
	}
	return markdownNode{cfg: cfg}
}

// Markdown renders Source as themed prose, each fenced block a highlighted CodeBlock. It panics without Source.
func Markdown(cfg MarkdownConfig) render.HTML {
	return render.Render(MarkdownNode(cfg))
}

// MarkdownHTML renders prose that is already HTML, in the elements
// core/markdown writes, as Markdown renders its Source. The HTML must be
// trusted, and TopLevel does not change it. It panics without body, or with
// a Source.
func MarkdownHTML(cfg MarkdownConfig, body render.HTML) render.HTML {
	if body == "" || cfg.Source != "" {
		panic("ui: MarkdownHTML requires body, and takes no Source")
	}
	return render.Render(markdownNode{cfg: cfg, body: string(body)})
}

// core/markdown escapes the source's own tags, so every heading tag is one it wrote.
var headingTag = lazyre.Pattern{Expr: `(</?h)([1-6])`}

func lowerHeadings(body string, top int) string {
	if top <= 1 {
		return body
	}
	return headingTag.ReplaceAllStringFunc(body, func(tag string) string {
		level := int(tag[len(tag)-1] - '0')
		return tag[:len(tag)-1] + strconv.Itoa(min(level+top-1, 6))
	})
}

// scrollTables wraps each table in a focusable box that scrolls sideways.
func scrollTables(body string) string {
	body = strings.ReplaceAll(body, "<table>", `<div class="fui-markdown__table" tabindex="0"><table>`)
	return strings.ReplaceAll(body, "</table>", "</table></div>")
}

// enrichCodeBlocks re-renders each escaped <pre><code> block core/markdown
// emits as a highlighted CodeBlock with a copy button.
func enrichCodeBlocks(ctx context.Context, body string) string {
	contentOnly := searchmode.ContentOnly(ctx)
	if contentOnly && !strings.Contains(body, `data-meta="`) {
		return body
	}
	const openPre = `<pre tabindex="0"><code`
	const closer = `</code></pre>`
	var out strings.Builder
	i := 0
	for {
		idx := strings.Index(body[i:], openPre)
		if idx < 0 {
			out.WriteString(body[i:])
			break
		}
		idx += i
		out.WriteString(body[i:idx])
		rest := body[idx+len(openPre):]
		gt := strings.IndexByte(rest, '>')
		if gt < 0 {
			out.WriteString(body[idx:])
			break
		}
		end := strings.Index(rest[gt+1:], closer)
		if end < 0 {
			out.WriteString(body[idx:])
			break
		}
		blockEnd := idx + len(openPre) + gt + 1 + end + len(closer)
		writeEnrichedCodeBlock(ctx, &out, contentOnly, rest[:gt], rest[gt+1:gt+1+end], body[idx:blockEnd])
		i = blockEnd
	}
	return out.String()
}

func writeEnrichedCodeBlock(ctx context.Context, out *strings.Builder, contentOnly bool, attrs, inner, rawBlock string) {
	metaAttr := codeAttr(attrs, `data-meta="`)
	meta := parseFenceMeta(metaAttr)
	if contentOnly {
		if meta.filename != "" {
			out.WriteString(`<span>`)
			out.WriteString(render.Escape(meta.filename))
			out.WriteString(`</span> `)
		}
		out.WriteString(rawBlock)
		return
	}
	lang := codeAttr(attrs, `class="language-`)
	raw := stdhtml.UnescapeString(inner)
	extra := html.Attrs{}
	if metaAttr != "" {
		extra["data-meta"] = stdhtml.UnescapeString(metaAttr)
	}
	block := CodeBlock(CodeBlockConfig{
		Lines:          HighlightLines(raw, lang),
		Language:       lang,
		Filename:       meta.filename,
		LineNumbers:    meta.lineNumbers,
		Scroll:         meta.scroll,
		HighlightLines: meta.highlight,
		Diff:           meta.diff,
		HighlightWords: meta.words,
		Wrap:           meta.wrap,
		ShowCopy:       true,
		ExtraAttrs:     extra,
		Ctx:            ctx,
	})
	out.WriteString(string(block))
}

// codeAttr returns the quoted value after marker in a <code> tag's attributes, or "".
func codeAttr(attrs, marker string) string {
	_, after, ok := strings.Cut(attrs, marker)
	if !ok {
		return ""
	}
	if before, _, ok := strings.Cut(after, "\""); ok {
		return before
	}
	return ""
}

// fenceMeta is the CodeBlock options a fence's info string carries:
//
//	```go title="main.go" showLineNumbers {2,5-7} diff words="err,nil" wrap scroll
type fenceMeta struct {
	filename    string
	lineNumbers bool
	scroll      bool
	diff        bool
	wrap        bool
	highlight   []LineRange
	words       []string
}

func parseFenceMeta(meta string) fenceMeta {
	var out fenceMeta
	for _, tok := range splitFenceMeta(stdhtml.UnescapeString(meta)) {
		if len(tok) > 1 && tok[0] == '{' && tok[len(tok)-1] == '}' {
			if r, err := ParseLineRanges(tok[1 : len(tok)-1]); err == nil {
				out.highlight = r
			}
			continue
		}
		key, val, hasVal := strings.Cut(tok, "=")
		switch strings.ToLower(key) {
		case "title", "filename":
			if hasVal {
				out.filename = strings.Trim(val, `"'`)
			}
		case "showlinenumbers":
			out.lineNumbers = !hasVal || strings.Trim(val, `"'`) != "false"
		case "scroll":
			out.scroll = !hasVal || strings.Trim(val, `"'`) != "false"
		case "diff":
			out.diff = !hasVal || strings.Trim(val, `"'`) != "false"
		case "wrap":
			out.wrap = !hasVal || strings.Trim(val, `"'`) != "false"
		case "nowrap":
			out.wrap = false
		case "highlight":
			if hasVal {
				if r, err := ParseLineRanges(strings.Trim(val, `"'`)); err == nil {
					out.highlight = r
				}
			}
		case "words":
			if hasVal {
				for _, w := range strings.Split(strings.Trim(val, `"'`), ",") {
					if w != "" {
						out.words = append(out.words, w)
					}
				}
			}
		}
	}
	return out
}

// splitFenceMeta splits on whitespace outside quotes.
func splitFenceMeta(meta string) []string {
	var toks []string
	var cur strings.Builder
	var quote byte
	flush := func() {
		if cur.Len() > 0 {
			toks = append(toks, cur.String())
			cur.Reset()
		}
	}
	for i := 0; i < len(meta); i++ {
		c := meta[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
			cur.WriteByte(c)
		case c == '"' || c == '\'':
			quote = c
			cur.WriteByte(c)
		case c == ' ' || c == '\t':
			flush()
		default:
			cur.WriteByte(c)
		}
	}
	flush()
	return toks
}

var markdownStyle = registerStaticCSS("ui-markdown", "markdown.css")
