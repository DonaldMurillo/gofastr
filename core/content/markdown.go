package content

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/markdown"
)

// blockLanguage is the language of a code fence that holds one block's JSON.
const blockLanguage = "content-block"

// Markdown is the format of a plain text box, and what an agent writes most
// easily. It reads the Markdown core/markdown renders. A block Markdown has
// no spelling for is a code fence with the language content-block that
// holds the block's JSON, so every document can be written.
type Markdown struct{}

// Name is "markdown".
func (Markdown) Name() string { return "markdown" }

// Decode reads Markdown. Frontmatter is refused: it is not content.
func (Markdown) Decode(data []byte) (Document, error) {
	doc := markdown.Render(string(data))
	if doc.DepthExceeded {
		return Document{}, fmt.Errorf("content: Markdown blocks nest too deep: %w", ErrUnsupported)
	}
	if len(doc.Frontmatter) > 0 {
		return Document{}, fmt.Errorf("content: Markdown for a content field has no frontmatter: %w", ErrUnsupported)
	}
	return readHTML(string(doc.HTML))
}

// Encode writes the document as Markdown. Blocks that read back differently
// next to each other than alone are all written as fences.
func (f Markdown) Encode(d Document) ([]byte, error) {
	d = d.Normalize()
	parts := make([]string, 0, len(d.Blocks))
	for i := range d.Blocks {
		if i > 0 && d.Blocks[i].Type == List && d.Blocks[i-1].Type == List {
			parts = append(parts, "<!-- -->")
		}
		parts = append(parts, f.spell(d.Blocks[i]))
	}
	text := []byte(strings.Join(parts, "\n\n"))
	if back, err := f.Decode(text); err == nil && back.Equal(d) {
		return text, nil
	}
	parts = parts[:0]
	for i := range d.Blocks {
		parts = append(parts, mdFence(&d.Blocks[i]))
	}
	return []byte(strings.Join(parts, "\n\n")), nil
}

// spell writes b as Markdown when reading that gives b back, else as a fence.
func (f Markdown) spell(b Block) string {
	if text, ok := mdBlock(&b); ok {
		if back, err := f.Decode([]byte(text)); err == nil && back.Equal(Document{Blocks: []Block{b}}) {
			return text
		}
	}
	return mdFence(&b)
}

func mdFence(b *Block) string {
	raw, err := marshal(b)
	if err != nil {
		raw = []byte("{}")
	}
	return "```" + blockLanguage + "\n" + string(raw) + "\n```"
}

func mdBlock(b *Block) (string, bool) {
	switch b.Type {
	case Paragraph:
		return mdParagraph(b.Text), len(b.Props) == 0
	case Heading:
		return strings.Repeat("#", headingLevel(b)) + " " + mdSpans(b.Text), len(b.Props) == 1
	case Divider:
		return "---", true
	case Code:
		return mdCode(b), true
	case Image:
		return mdImage(b), len(b.Text) == 0
	case Quote:
		text, ok := mdBlocks(b.Blocks)
		return "> " + strings.ReplaceAll(text, "\n", "\n> "), ok
	case List:
		return mdList(b)
	case Table:
		return mdTable(b)
	default:
		return "", false
	}
}

func mdBlocks(blocks []Block) (string, bool) {
	parts := make([]string, len(blocks))
	for i := range blocks {
		text, ok := mdBlock(&blocks[i])
		if !ok {
			return "", false
		}
		parts[i] = text
	}
	return strings.Join(parts, "\n\n"), true
}

func mdList(b *Block) (string, bool) {
	style, n := strProp(b.Props, "style"), intProp(b.Props, "start", 1)
	if style == "check" {
		return "", false
	}
	var lines []string
	for i := range b.Blocks {
		marker := "- "
		if style == "number" {
			marker = strconv.Itoa(n+i) + ". "
		}
		item := &b.Blocks[i]
		if !tight(item.Blocks) {
			return "", false
		}
		text := mdParagraph(item.Blocks[0].Text)
		for j := range item.Blocks[1:] {
			sub, ok := mdList(&item.Blocks[1+j])
			if !ok {
				return "", false
			}
			text += "\n" + sub
		}
		lines = append(lines, marker+strings.ReplaceAll(text, "\n", "\n"+strings.Repeat(" ", len(marker))))
	}
	return strings.Join(lines, "\n"), true
}

func mdCode(b *Block) string {
	text := b.PlainText()
	longest, run := 2, 0
	for _, r := range text {
		if r == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	fence := strings.Repeat("`", longest+1)
	info := strings.TrimSpace(strProp(b.Props, "language") + " " + strProp(b.Props, "meta"))
	return fence + info + "\n" + text + "\n" + fence
}

func mdImage(b *Block) string {
	return "!" + mdLink(mdEscape(strProp(b.Props, "alt")), strProp(b.Props, "src"), strProp(b.Props, "title"))
}

func mdLink(text, dest, title string) string {
	if title != "" {
		dest += ` "` + strings.ReplaceAll(title, `"`, `\"`) + `"`
	}
	return "[" + text + "](" + dest + ")"
}

func mdTable(b *Block) (string, bool) {
	var lines []string
	for i := range b.Blocks {
		var cells, rule []string
		for j := range b.Blocks[i].Blocks {
			c := &b.Blocks[i].Blocks[j]
			if len(c.Blocks) > 1 || len(c.Blocks) == 1 && !tight(c.Blocks) {
				return "", false
			}
			text := ""
			if len(c.Blocks) == 1 {
				text = mdSpans(c.Blocks[0].Text)
			}
			cells = append(cells, strings.ReplaceAll(text, "|", `\|`))
			rule = append(rule, mdRule(strProp(c.Props, "align")))
		}
		lines = append(lines, "| "+strings.Join(cells, " | ")+" |")
		if i == 0 {
			lines = append(lines, "| "+strings.Join(rule, " | ")+" |")
		}
	}
	return strings.Join(lines, "\n"), len(lines) > 0
}

func mdRule(align string) string {
	switch align {
	case "center":
		return ":---:"
	case "right":
		return "---:"
	default:
		return "---"
	}
}

func mdParagraph(spans []Span) string {
	lines := strings.Split(mdSpans(spans), "\n")
	for i, line := range lines {
		lines[i] = escapeLineStart(line)
	}
	return strings.Join(lines, "\n")
}

// escapeLineStart keeps text such as "1. " or "# " from starting a block.
func escapeLineStart(line string) string {
	digits := len(line) - len(strings.TrimLeft(line, "0123456789"))
	switch {
	case line == "":
	case digits > 0 && strings.HasPrefix(line[digits:], ". "):
		return line[:digits] + `\` + line[digits:]
	case strings.ContainsRune("#>-+~=", rune(line[0])):
		return `\` + line
	}
	return line
}

var mdMarks = map[string][2]string{Bold: {"**", "**"}, Italic: {"*", "*"}}

func mdSpans(spans []Span) string { return mdMarked(spans, 0) }

func mdMarked(spans []Span, depth int) string {
	var sb strings.Builder
	for i := 0; i < len(spans); {
		if len(spans[i].Marks) <= depth {
			sb.WriteString(strings.ReplaceAll(mdEscape(spans[i].Text), "\n", "\\\n"))
			i++
			continue
		}
		m, j := spans[i].Marks[depth], i+1
		for j < len(spans) && len(spans[j].Marks) > depth && sameMark(spans[j].Marks[depth], m) {
			j++
		}
		switch tag, ok := mdMarks[m.Type]; {
		case ok:
			sb.WriteString(tag[0] + mdMarked(spans[i:j], depth+1) + tag[1])
		case m.Type == InlineCode:
			sb.WriteString("`" + spans[i].Text + "`")
		case m.Type == Link:
			sb.WriteString(mdLink(mdMarked(spans[i:j], depth+1), strProp(m.Props, "href"), strProp(m.Props, "title")))
		default:
			sb.WriteString(mdMarked(spans[i:j], depth+1)) // spell sees the loss and writes a fence
		}
		i = j
	}
	return sb.String()
}

func mdEscape(s string) string {
	var sb strings.Builder
	for _, r := range s {
		if strings.ContainsRune("\\`*_[]", r) {
			sb.WriteByte('\\')
		}
		sb.WriteRune(r)
	}
	return sb.String()
}
