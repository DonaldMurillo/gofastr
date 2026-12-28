package content_test

import (
	"errors"
	"os"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/content"
	"github.com/DonaldMurillo/gofastr/core/content/lexical"
	"github.com/DonaldMurillo/gofastr/core/content/prosemirror"
)

// The .json files are what Tiptap 3.35.3, prosemirror-model 1.26.0 with the
// basic, list and table schemas, and Lexical 0.54.0 gave in Chromium for
// article.html.
func TestTheSameArticleFromEveryEditorIsTheSamePage(t *testing.T) {
	var want, from string
	for file, f := range map[string]content.Format{
		"article.html":             content.HTML{},
		"article.markdown":         content.Markdown{},
		"article.tiptap.json":      prosemirror.Tiptap().Format(),
		"article.prosemirror.json": prosemirror.Basic().Format(),
		"article.lexical.json":     lexical.New(lexical.Options{}),
	} {
		data, err := os.ReadFile("testdata/" + file)
		if err != nil {
			t.Fatal(err)
		}
		d, err := f.Decode(data)
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		page := string(d.HTML(content.HTMLOptions{}))
		if want == "" {
			want, from = page, file
		}
		if page != want {
			t.Errorf("%s and %s render differently:\n%s\n\n%s", file, from, page, want)
		}
		if _, err := content.Open(f, d); err != nil {
			t.Errorf("%s: %v", file, err)
		}
	}
	t.Log(want)
}

// FuzzDecode feeds every reader the same bytes. Whatever a reader accepts is
// a document that can be saved, parsed and shown.
func FuzzDecode(f *testing.F) {
	formats := []content.Format{content.JSON{}, content.HTML{}, content.Markdown{}, prosemirror.Tiptap().Format(), prosemirror.Basic().Format(), lexical.New(lexical.Options{Image: "image"})}
	entries, err := os.ReadDir("testdata")
	if err != nil {
		f.Fatal(err)
	}
	for _, e := range entries {
		if data, err := os.ReadFile("testdata/" + e.Name()); err == nil {
			f.Add(data)
		}
	}
	f.Add([]byte(`{"type":"doc","content":[{"type":"details","content":[{"type":"detailsSummary"},{"type":"image","attrs":{"src":1}}]},{"type":"heading","attrs":{"level":"x"}}]}`))
	f.Add([]byte(`{"root":{"type":"root","children":[{"type":"image"},{"type":"list","children":[{"type":"listitem","children":[{"type":"list"}]}]},{"type":"heading","tag":"h99"},{"type":"table","children":[1]}]}}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		for _, format := range formats {
			if d, err := format.Decode(data); err == nil {
				checkUsable(t, format.Name(), d)
			}
		}
	})
}

func checkUsable(t *testing.T, format string, d content.Document) {
	raw, err := d.Marshal()
	if err != nil {
		t.Fatalf("%s: Marshal: %v", format, err)
	}
	back, err := content.Parse(raw)
	if err != nil || !back.Equal(d) {
		t.Fatalf("%s: %s does not read back: %v", format, raw, err)
	}
	_, _, _ = d.HTML(content.HTMLOptions{}), d.Excerpt(80), d.Headings("")
	if _, err := content.Open(content.HTML{}, d); err != nil && !errors.Is(err, content.ErrUnsupported) {
		t.Fatalf("%s: %s: %v", format, raw, err)
	}
}
