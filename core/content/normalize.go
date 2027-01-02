package content

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
)

var markOrder = []string{Link, Highlight, Bold, Italic, Underline, Strike, Superscript, Subscript, InlineCode}

// The value a standard property has when it is left out.
var defaults = map[string]map[string]any{
	Paragraph: {"align": "left"},
	Heading:   {"align": "left"},
	List:      {"start": 1.0},
	ListItem:  {"checked": false},
	Code:      {"language": "", "meta": ""},
	Image:     {"alt": "", "title": "", "href": ""},
	TableCell: {"header": false, "colspan": 1.0, "rowspan": 1.0, "align": "left"},
	Callout:   {"title": ""},
	Toggle:    {"open": false},
	Link:      {"title": ""},
}

// Normalize returns the document in the one spelling its content has. Runs
// of spaces a page would show as one become one, spans under the same marks
// join, marks take a fixed order, a property is the type Parse gives it,
// one at its default goes, and so do empty paragraphs, headings and
// callouts, which a page does not show.
func (d Document) Normalize() Document { return Document{Blocks: normalizeBlocks(d.Blocks)} }

var calloutVariants = []string{"", "info", "success", "warning", "danger", "neutral"}

func normalizeBlocks(blocks []Block) []Block {
	var out []Block
	for _, b := range blocks {
		n := normalizeBlock(b)
		if len(b.Blocks) == 0 && (n.Type == Paragraph || n.Type == Heading) && strings.TrimSpace(n.PlainText()) == "" {
			continue
		}
		if isEmptyCallout(b, n) {
			continue
		}
		out = append(out, n)
	}
	return out
}

func isEmptyCallout(orig, norm Block) bool {
	if norm.Type != Callout || len(orig.Text) > 0 || len(norm.Blocks) > 0 {
		return false
	}
	for name, v := range orig.Props {
		if !emptyCalloutProp(name, v) {
			return false
		}
	}
	return true
}

func emptyCalloutProp(name string, v any) bool {
	if name != "title" && name != "variant" {
		return false
	}
	if v == nil {
		return true
	}
	s, ok := plain(v).(string)
	if !ok {
		return false
	}
	if name == "title" {
		return strings.TrimSpace(s) == ""
	}
	return slices.Contains(calloutVariants, s)
}

func normalizeBlock(b Block) Block {
	n := Block{Type: b.Type, Props: normalizeProps(b.Type, b.Props), Blocks: normalizeBlocks(b.Blocks)}
	if b.Type == Code {
		n.Text = codeText(b.Text)
	} else {
		n.Text = normalizeText(b.Text)
	}
	if b.Type == List && n.Props["style"] == nil {
		n.Props = withProp(n.Props, "style", "bullet")
	}
	return n
}

func withProp(props map[string]any, name string, v any) map[string]any {
	if props == nil {
		props = map[string]any{}
	}
	props[name] = v
	return props
}

func normalizeProps(owner string, props map[string]any) map[string]any {
	var out map[string]any
	for name, v := range props {
		if v = plain(v); v == nil {
			continue
		}
		if def, ok := defaults[owner][name]; ok && def == v {
			continue
		}
		out = withProp(out, name, v)
	}
	return out
}

// plain is v as Parse gives it: a Go integer or a string type of the app's
// own becomes the float64, json.Number or string its JSON is read as.
func plain(v any) any {
	switch v.(type) {
	case nil, string, float64, bool, json.Number, []any, map[string]any:
		return v
	}
	var out any
	raw, err := json.Marshal(v)
	if err != nil || jsonexact.Unmarshal(raw, &out) != nil {
		return v // Marshal reports it
	}
	return out
}

func codeText(spans []Span) []Span {
	var sb strings.Builder
	for _, s := range spans {
		sb.WriteString(s.Text)
	}
	text := strings.TrimRight(strings.ReplaceAll(sb.String(), "\r\n", "\n"), "\n")
	if text == "" {
		return nil
	}
	return []Span{{Text: text}}
}

const spaces = " \t\r\f\n"

func normalizeText(spans []Span) []Span {
	var t textWriter
	for _, s := range spans {
		marks, rest := normalizeMarks(s.Marks), s.Text
		for rest != "" {
			word := strings.TrimLeft(rest, spaces)
			if gap := rest[:len(rest)-len(word)]; gap != "" {
				t.breaks += strings.Count(gap, "\n")
				t.space, t.spaceMarks = true, marks
			}
			end := strings.IndexAny(word, spaces)
			if end < 0 {
				end = len(word)
			}
			if end > 0 {
				t.gap(marks)
				t.add(word[:end], marks)
			}
			rest = word[end:]
		}
	}
	return t.done()
}

// textWriter keeps the spaces and line breaks a browser would show. It owes
// each until the visible text after it.
type textWriter struct {
	out        []Span
	text       strings.Builder // of a span under marks, not yet in out
	marks      []Mark
	breaks     int
	space      bool
	spaceMarks []Mark
}

func (t *textWriter) add(text string, marks []Mark) {
	if t.text.Len() > 0 && !sameMarks(t.marks, marks) {
		t.done()
	}
	t.text.WriteString(text)
	t.marks = marks
}

func (t *textWriter) done() []Span {
	if t.text.Len() > 0 {
		t.out = append(t.out, Span{Text: t.text.String(), Marks: t.marks})
		t.text.Reset()
	}
	return t.out
}

// gap writes what is owed before text under next. A line break has the
// marks of the text on both sides of it, since not every editor can mark
// one. A space loses the bold or italic it does not share with both sides,
// which shows nothing there and which Markdown cannot write.
func (t *textWriter) gap(next []Mark) {
	prev := t.marks
	drop := func(marks []Mark, loose func(Mark) bool) []Mark {
		return slices.DeleteFunc(slices.Clone(marks), func(m Mark) bool {
			return loose(m) && !(hasMark(prev, m) && hasMark(next, m))
		})
	}
	switch {
	case t.text.Len() == 0:
	case t.breaks > 0:
		t.add(strings.Repeat("\n", t.breaks), drop(prev, func(Mark) bool { return true }))
	case t.space:
		t.add(" ", drop(t.spaceMarks, func(m Mark) bool { return m.Type == Bold || m.Type == Italic }))
	}
	t.breaks, t.space = 0, false
}

func hasMark(marks []Mark, m Mark) bool {
	return slices.ContainsFunc(marks, func(o Mark) bool { return sameMark(o, m) })
}

func normalizeMarks(marks []Mark) []Mark {
	if len(marks) == 0 {
		return nil
	}
	var out []Mark
	seen := map[string]bool{}
	for _, m := range marks {
		if seen[m.Type] {
			continue
		}
		seen[m.Type] = true
		out = append(out, Mark{Type: m.Type, Props: normalizeProps(m.Type, m.Props)})
	}
	slices.SortStableFunc(out, func(a, b Mark) int {
		if d := markRank(a.Type) - markRank(b.Type); d != 0 {
			return d
		}
		return strings.Compare(a.Type, b.Type)
	})
	return out
}

func markRank(name string) int {
	if i := slices.Index(markOrder, name); i >= 0 {
		return i
	}
	return len(markOrder)
}

func sameMarks(a, b []Mark) bool {
	if len(a) != len(b) {
		return false
	}
	if len(a) == 0 || &a[0] == &b[0] {
		return true
	}
	return slices.EqualFunc(a, b, sameMark)
}

func sameMark(a, b Mark) bool {
	return a.Type == b.Type && maps.EqualFunc(a.Props, b.Props, sameValue)
}

func sameValue(a, b any) bool {
	if s, ok := a.(string); ok {
		return s == b
	}
	x, errA := marshal(a)
	y, errB := marshal(b)
	return errA == nil && errB == nil && string(x) == string(y)
}
