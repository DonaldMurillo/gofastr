package prosemirror_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/content"
	"github.com/DonaldMurillo/gofastr/core/content/internal/contenttest"
	"github.com/DonaldMurillo/gofastr/core/content/prosemirror"
)

func TestRefusesLossyNodes(t *testing.T) {
	f := prosemirror.Tiptap().Format()
	for _, n := range []string{
		`{"type":"codeBlock","content":[{"type":"image"}]}`,
		`{"type":"codeBlock","content":[{"type":"text","text":"x","marks":[{"type":"bold"}]}]}`,
		`{"type":"paragraph","content":[{"type":"image","marks":[{"type":"bold"}]}]}`,
	} {
		if _, err := f.Decode([]byte(`{"type":"doc","content":[` + n + `]}`)); !errors.Is(err, content.ErrUnsupported) {
			t.Errorf("%s: %v", n, err)
		}
	}
	raw := `{"type":"doc","content":[` + strings.Repeat(`{"type":"blockquote","content":[`, content.MaxDepth) + `{"type":"text","text":"x"}` + strings.Repeat(`]}`, content.MaxDepth) + `]}`
	if _, err := f.Decode([]byte(raw)); err == nil {
		t.Error("deep inline node accepted")
	}
}

func TestRandomDocumentsSurvive(t *testing.T) {
	contenttest.Random(t, prosemirror.Tiptap().With("own").Format(), 3000)
	contenttest.Random(t, prosemirror.Basic().With("own", "callout").Format(), 3000)
}

// The Go round trip cannot see these: the editor takes them off when it
// opens the document.
func TestEncodeRefusesWhatTheEditorWouldDrop(t *testing.T) {
	text := []content.Span{{Text: "x"}}
	for name, c := range map[string]struct {
		schema prosemirror.Schema
		block  content.Block
	}{
		"mixed custom content":               {prosemirror.Basic().With("own"), content.Block{Type: "own", Text: text, Blocks: []content.Block{{Type: content.Divider}}}},
		"alignment in the basic schema":      {prosemirror.Basic(), content.Block{Type: content.Paragraph, Props: map[string]any{"align": "center"}, Text: text}},
		"a language in the basic schema":     {prosemirror.Basic(), content.Block{Type: content.Code, Props: map[string]any{"language": "go"}, Text: text}},
		"bold on Tiptap's code":              {prosemirror.Tiptap(), content.Block{Type: content.Paragraph, Text: []content.Span{{Text: "x", Marks: []content.Mark{{Type: content.Bold}, {Type: content.InlineCode}}}}}},
		"a block the schema has no node for": {prosemirror.Tiptap(), content.Block{Type: "own"}},
	} {
		if _, err := c.schema.Format().Encode(content.Document{Blocks: []content.Block{c.block}}); !errors.Is(err, content.ErrUnsupported) {
			t.Errorf("%s: %v", name, err)
		}
	}
	both := prosemirror.Tiptap()
	both.CodeAlone = false
	bold := content.Document{Blocks: []content.Block{{Type: content.Paragraph, Text: []content.Span{{Text: "x", Marks: []content.Mark{{Type: content.Bold}, {Type: content.InlineCode}}}}}}}
	if _, err := content.Open(both.Format(), bold); err != nil {
		t.Errorf("a Tiptap whose code mark excludes nothing: %v", err)
	}
	// "id" is dropped from the standard marks only.
	term := prosemirror.Tiptap()
	term.Marks["term"] = "term"
	own := content.Document{Blocks: []content.Block{{Type: content.Paragraph, Text: []content.Span{{Text: "x", Marks: []content.Mark{{Type: "term", Props: map[string]any{"id": "t1"}}}}}}}}
	if _, err := content.Open(term.Format(), own); err != nil {
		t.Errorf("an app's own mark with a property named id: %v", err)
	}
	own.Blocks[0].Text[0].Marks[0].Props["id"] = int64(1<<60 + 1)
	if _, err := term.Format().Encode(own); !errors.Is(err, content.ErrUnsupported) {
		t.Errorf("unsafe mark id: %v", err)
	}
}

func TestALineBreakAloneIsText(t *testing.T) {
	d, err := prosemirror.Tiptap().With("own").Format().Decode([]byte(`{"type":"doc","content":[{"type":"own","content":[{"type":"hardBreak"}]}]}`))
	if err != nil || len(d.Blocks) != 1 || len(d.Blocks[0].Blocks) != 0 {
		t.Errorf("%+v, %v", d, err)
	}
}
