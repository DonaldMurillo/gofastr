// Package contenttest makes the documents the content formats are tested with.
package contenttest

import (
	"math/rand/v2"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/content"
)

var marks = []string{content.Link, content.Bold, content.Italic, content.Underline, content.Strike, content.Highlight, content.Subscript, content.Superscript, content.InlineCode}

func props(kv ...any) map[string]any {
	out := map[string]any{}
	for i := 0; i < len(kv); i += 2 {
		out[kv[i].(string)] = kv[i+1]
	}
	return out
}

// Document is a random document: every standard block, text full of the
// characters formats trip over, and containers up to a few deep.
func Document(r *rand.Rand) content.Document {
	return content.Document{Blocks: maker{r}.blocks(0)}
}

type maker struct{ *rand.Rand }

func pick[T any](m maker, from ...T) T { return from[m.IntN(len(from))] }

func (m maker) word() string {
	return pick(m, "a", " ", "  ", "b c", "\n", "*x*", "_y", "1. ", "# ", "|", "`t`", "``", "<b>", "&amp;", "\\", "\u00a0", "é", "שלום", "- ", "~~", "[l](m)", "!", "+ ", "> ", "```", "\"", "---", "<!--", "-->", "http://x.y")
}

func (m maker) text(marked bool) []content.Span {
	var out []content.Span
	for range m.IntN(5) {
		s := content.Span{Text: m.word() + m.word()}
		for marked && m.IntN(3) == 0 {
			s.Marks = append(s.Marks, m.mark())
		}
		out = append(out, s)
	}
	return out
}

func (m maker) mark() content.Mark {
	mark := content.Mark{Type: pick(m, marks...)}
	if mark.Type == content.Link {
		mark.Props = props("href", pick(m, "/a", "https://x.y/?a=b&c=(d)", "#q"), "title", pick(m, "", `q "t"`))
	}
	return mark
}

// blocks often puts a second list of the same style after a list, which some
// formats would read as one.
func (m maker) blocks(depth int) []content.Block {
	var out []content.Block
	for range m.IntN(4) {
		b := m.block(depth)
		out = append(out, b)
		if b.Type == content.List && m.IntN(2) == 0 {
			out = append(out, m.list(depth, b.Props["style"]))
		}
	}
	return out
}

func (m maker) block(depth int) content.Block {
	kinds := 12
	if depth > 3 {
		kinds = 6
	}
	switch m.IntN(kinds) {
	case 0:
		return content.Block{Type: content.Heading, Props: props("level", float64(1+m.IntN(6))), Text: m.text(true)}
	case 1:
		return content.Block{Type: content.Code, Props: props("language", pick(m, "", "go")), Text: m.text(false)}
	case 2:
		return content.Block{Type: content.Divider}
	case 3:
		return content.Block{Type: content.Image, Props: props("src", "/i.png", "alt", m.word()), Text: m.text(true)}
	case 6:
		return m.list(depth, pick(m, "bullet", "number", "check"))
	case 7:
		return content.Block{Type: content.Quote, Blocks: m.blocks(depth + 1)}
	case 8:
		return m.table(depth)
	case 9:
		return content.Block{Type: content.Toggle, Props: props("summary", "s", "open", m.IntN(2) == 0), Blocks: m.blocks(depth + 1)}
	case 10:
		return content.Block{Type: content.Callout, Props: props("variant", "info"), Blocks: m.blocks(depth + 1)}
	case 11:
		return content.Block{Type: "own", Props: props("x", m.word()), Blocks: m.blocks(depth + 1)}
	default:
		return content.Block{Type: content.Paragraph, Props: props("align", pick(m, "left", "center")), Text: m.text(true)}
	}
}

func (m maker) list(depth int, style any) content.Block {
	b := content.Block{Type: content.List, Props: props("style", style)}
	for range 1 + m.IntN(3) {
		b.Blocks = append(b.Blocks, content.Block{Type: content.ListItem, Blocks: m.blocks(depth + 1)})
	}
	return b
}

func (m maker) table(depth int) content.Block {
	b := content.Block{Type: content.Table}
	for range 1 + m.IntN(3) {
		row := content.Block{Type: content.TableRow}
		for range 2 {
			cell := props("header", m.IntN(2) == 0)
			if cell["header"] == true && m.IntN(3) == 0 {
				cell["headerAxis"] = pick(m, "column", "both")
			}
			row.Blocks = append(row.Blocks, content.Block{Type: content.TableCell, Props: cell, Blocks: m.blocks(depth + 2)})
		}
		b.Blocks = append(b.Blocks, row)
	}
	return b
}

// Smallest is the smallest block of d that f loses something of.
func Smallest(t *testing.T, f content.Format, d content.Document) content.Document {
	best := d
	each(d.Normalize().Blocks, func(b *content.Block) {
		one := content.Document{Blocks: []content.Block{*b}}
		if len(raw(t, one)) >= len(raw(t, best)) {
			return
		}
		if _, err := content.Open(f, one); err != nil {
			best = one
		}
	})
	return best
}

func raw(t *testing.T, d content.Document) []byte {
	t.Helper()
	data, err := d.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func each(blocks []content.Block, f func(b *content.Block)) {
	for i := range blocks {
		f(&blocks[i])
		each(blocks[i].Blocks, f)
	}
}

// Fit is d with only the blocks f can write.
func Fit(f content.Format, d content.Document) content.Document {
	var out content.Document
	for _, b := range d.Blocks {
		if _, err := f.Encode(content.Document{Blocks: []content.Block{b}}); err == nil {
			out.Blocks = append(out.Blocks, b)
		}
	}
	return out
}

// Random checks that f reads back what it writes for n random documents, and
// that it writes a fair share of the blocks in them.
func Random(t *testing.T, f content.Format, n uint64) {
	t.Helper()
	all, kept := 0, map[string]int{}
	for seed := range n {
		d := Document(rand.New(rand.NewPCG(seed, 2))).Normalize()
		fit := Fit(f, d)
		all += len(d.Blocks)
		for _, b := range fit.Blocks {
			kept[b.Type]++
		}
		if _, err := content.Open(f, fit); err != nil {
			small := Smallest(t, f, fit)
			data, encodeErr := f.Encode(small)
			back, decodeErr := f.Decode(data)
			t.Fatalf("seed %d, %s: %v\nwant %.900s\ngot  %.900s %v\nas   %.900s %v", seed, f.Name(), err, raw(t, small), raw(t, back), decodeErr, data, encodeErr)
		}
	}
	t.Logf("%s wrote %v of %d blocks", f.Name(), kept, all)
	for _, b := range []string{content.Paragraph, content.Heading, content.List, content.Quote, content.Code, content.Table, content.Divider} {
		if kept[b] < int(n)/200 {
			t.Errorf("%s wrote only %d %s blocks of %d documents", f.Name(), kept[b], b, n)
		}
	}
}
