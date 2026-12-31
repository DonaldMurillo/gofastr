package lexical_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/content"
	"github.com/DonaldMurillo/gofastr/core/content/internal/contenttest"
	"github.com/DonaldMurillo/gofastr/core/content/lexical"
)

func TestRefusesMalformedChildren(t *testing.T) {
	f := lexical.New(lexical.Options{})
	for _, child := range []string{
		`1`, `{"type":"paragraph","children":[null]}`, `{"type":"quote","children":{}}`,
		`{"type":"table","children":[{"type":"paragraph"}]}`,
		`{"type":"table","children":[{"type":"tablerow","children":[{"type":"text"}]}]}`,
	} {
		if _, err := f.Decode([]byte(`{"root":{"type":"root","children":[` + child + `]}}`)); !errors.Is(err, content.ErrUnsupported) {
			t.Errorf("%s: %v", child, err)
		}
	}
}

func TestHeaderStatesSurvive(t *testing.T) {
	f := lexical.New(lexical.Options{})
	for _, state := range []string{"2", "3"} {
		raw := `{"root":{"type":"root","children":[{"type":"table","children":[{"type":"tablerow","children":[{"type":"tablecell","headerState":` + state + `}]}]}]}}`
		d, err := f.Decode([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		got, err := content.Open(f, d)
		if err != nil || !strings.Contains(string(got), `"headerState":`+state) {
			t.Errorf("state %s: %s %v", state, got, err)
		}
	}
}

func TestNestingLimit(t *testing.T) {
	for _, kind := range []string{"link", "autolink", "code", "quote", "own", "table"} {
		begin, end := `{"type":"`+kind+`","children":[`, `]}`
		if kind == "table" {
			begin += `{"type":"tablerow","children":[{"type":"tablecell","children":[`
			end += `]}]}`
		}
		raw := `{"root":{"type":"root","children":[` + strings.Repeat(begin, 60) + `{"type":"text","text":"x"}` + strings.Repeat(end, 60) + `]}}`
		if _, err := lexical.New(lexical.Options{}).Decode([]byte(raw)); err == nil || !strings.Contains(err.Error(), "lexical") {
			t.Errorf("%s: %v", kind, err)
		}
	}
}

func TestInvalidListAndLinkValues(t *testing.T) {
	for _, name := range []string{"style", "href", "title"} {
		t.Run(name, func(t *testing.T) {
			props := map[string]any{name: map[string]any{"key": 1}}
			b := content.Block{Type: content.List, Props: props}
			if name != "style" {
				m := content.Mark{Type: content.Link, Props: props}
				b = content.Block{Type: content.Paragraph, Text: []content.Span{{Text: "x", Marks: []content.Mark{m}}, {Text: "y", Marks: []content.Mark{m, {Type: content.Bold}}}}}
			}
			if _, err := lexical.New(lexical.Options{}).Encode(content.Document{Blocks: []content.Block{b, b}}); !errors.Is(err, content.ErrUnsupported) {
				t.Errorf("got %v", err)
			}
		})
	}
}

func TestRandomDocumentsSurvive(t *testing.T) {
	contenttest.Random(t, lexical.New(lexical.Options{Image: "image", Blocks: []string{"own"}}), 3000)
}

// Lexical joins neighbouring lists of one kind when it opens a document.
func TestNeighbouringListsStayApart(t *testing.T) {
	f := lexical.New(lexical.Options{})
	list := func(style, item string) content.Block {
		return content.Block{Type: content.List, Props: map[string]any{"style": style}, Blocks: []content.Block{{Type: content.ListItem, Blocks: []content.Block{{Type: content.Paragraph, Text: []content.Span{{Text: item}}}}}}}
	}
	d := content.Document{Blocks: []content.Block{list("number", "a"), list("number", "b"), list("bullet", "c")}}
	raw, err := content.Open(f, d)
	if err != nil {
		t.Fatal(err)
	}
	var state struct {
		Root struct{ Children []struct{ Type string } }
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, n := range state.Root.Children {
		kinds = append(kinds, n.Type)
	}
	if got := strings.Join(kinds, " "); got != "list paragraph list list" {
		t.Errorf("the editor gets %s", got)
	}
	if back, err := f.Decode(raw); err != nil || !back.Equal(d.Normalize()) {
		t.Errorf("read back as %v, %v", back, err)
	}
}
