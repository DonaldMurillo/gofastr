package prosemirror_test

import (
	"errors"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/content"
	"github.com/DonaldMurillo/gofastr/core/content/internal/contenttest"
	"github.com/DonaldMurillo/gofastr/core/content/prosemirror"
)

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
}

func TestALineBreakAloneIsText(t *testing.T) {
	d, err := prosemirror.Tiptap().With("own").Format().Decode([]byte(`{"type":"doc","content":[{"type":"own","content":[{"type":"hardBreak"}]}]}`))
	if err != nil || len(d.Blocks) != 1 || len(d.Blocks[0].Blocks) != 0 {
		t.Errorf("%+v, %v", d, err)
	}
}
