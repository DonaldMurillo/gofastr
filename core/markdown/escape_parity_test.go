package markdown

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
)

var escapeParityInputs = []string{`a&b`, `x<y>z`, `say "hi"`, `it's`, `&amp;`, `'"<>&`}

// TestMarkdownEscapesLikeRender runs one table through paragraph text, a
// code span and an image's alt attribute, requiring render.Escape's
// spelling in each.
func TestMarkdownEscapesLikeRender(t *testing.T) {
	for _, in := range escapeParityInputs {
		want := render.Escape(in)
		for _, c := range []struct{ src, hold string }{
			{"p " + in, "<p>p " + want + "</p>"},
			{"`" + in + "`", "<code>" + want + "</code>"},
			{"![" + in + "](/i.png)", `alt="` + want + `"`},
		} {
			if got := string(RenderHTML(c.src)); !strings.Contains(got, c.hold) {
				t.Errorf("%q rendered %q, want it to hold %q", c.src, got, c.hold)
			}
		}
	}
}
