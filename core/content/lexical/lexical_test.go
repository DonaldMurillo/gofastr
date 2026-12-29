package lexical_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/content"
	"github.com/DonaldMurillo/gofastr/core/content/internal/contenttest"
	"github.com/DonaldMurillo/gofastr/core/content/lexical"
)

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
