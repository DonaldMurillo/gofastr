package content

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/idslug"
)

// Text is the words of the document with a blank line between blocks, for
// a search index or a feed.
func (d Document) Text() string {
	var parts []string
	eachBlock(d.Blocks, func(b *Block) {
		if s, ok := b.Props["title"].(string); ok && b.Type == Callout {
			parts = append(parts, s)
		}
		if s, ok := b.Props["summary"].(string); ok && b.Type == Toggle {
			parts = append(parts, s)
		}
		if s := strings.TrimSpace(b.PlainText()); s != "" {
			parts = append(parts, s)
		}
	})
	return strings.Join(parts, "\n\n")
}

// PlainText is the block's own text without its marks.
func (b Block) PlainText() string {
	var sb strings.Builder
	for _, s := range b.Text {
		sb.WriteString(s.Text)
	}
	return sb.String()
}

// Excerpt is the start of the document's words on one line, cut at a word
// to at most limit characters. Code and headings are left out unless there
// is nothing else.
func (d Document) Excerpt(limit int) string {
	var parts []string
	eachBlock(d.Blocks, func(b *Block) {
		if b.Type != Heading && b.Type != Code && b.Type != Image {
			parts = append(parts, strings.Fields(b.PlainText())...)
		}
	})
	if len(parts) == 0 {
		parts = strings.Fields(d.Text())
	}
	return cutWords(strings.Join(parts, " "), limit)
}

func cutWords(s string, limit int) string {
	r := []rune(s)
	if limit <= 0 || len(r) <= limit {
		return s
	}
	cut := string(r[:max(limit-1, 0)])
	if i := strings.LastIndexByte(cut, ' '); i > 0 && r[limit-1] != ' ' {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " .,;:") + "…"
}

func eachBlock(blocks []Block, visit func(*Block)) {
	for i := range blocks {
		visit(&blocks[i])
		eachBlock(blocks[i].Blocks, visit)
	}
}

// HeadingRef is a heading of the document and the id its element carries.
type HeadingRef struct {
	ID    string
	Text  string
	Level int
}

// Headings lists the document's headings in order, for a table of contents.
// The ids are the ones HTML gives the elements under the same prefix.
func (d Document) Headings(idPrefix string) []HeadingRef {
	var out []HeadingRef
	d.eachHeading(idPrefix, func(_ *Block, ref HeadingRef) { out = append(out, ref) })
	return out
}

func (d Document) eachHeading(prefix string, visit func(*Block, HeadingRef)) {
	next := map[string]int{}
	eachBlock(d.Blocks, func(b *Block) {
		if b.Type != Heading {
			return
		}
		text := strings.Join(strings.Fields(b.PlainText()), " ")
		if text == "" {
			return
		}
		base := prefix + orStr(idslug.Make(text), "section")
		id := base
		for next[id] != 0 {
			id = base + "-" + strconv.Itoa(next[base])
			next[base]++
		}
		next[id] = 2
		visit(b, HeadingRef{ID: id, Text: text, Level: headingLevel(b)})
	})
}

func headingLevel(b *Block) int { return min(max(intProp(b.Props, "level", 2), 1), 6) }

func intProp(props map[string]any, name string, def int) int {
	switch v := props[name].(type) {
	case float64:
		return int(v)
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return int(n)
		}
	case int:
		return v
	}
	return def
}

func strProp(props map[string]any, name string) string {
	s, _ := props[name].(string)
	return s
}

func boolProp(props map[string]any, name string) bool {
	v, _ := props[name].(bool)
	return v
}
