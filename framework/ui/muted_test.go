package ui

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

func TestMutedMarksAndWraps(t *testing.T) {
	t.Parallel()
	out := string(Muted(render.Text("3 drafts")))
	if !strings.Contains(out, `data-cui-comp="ui-muted"`) {
		t.Fatalf("Muted must carry the style marker: %s", out)
	}
	if !strings.Contains(out, `class="fui-muted"`) || !strings.Contains(out, "3 drafts") {
		t.Fatalf("Muted output wrong: %s", out)
	}
}

func TestEmptyValueIsMutedDash(t *testing.T) {
	t.Parallel()
	out := string(EmptyValue())
	if !strings.Contains(out, "—") || !strings.Contains(out, "fui-muted") {
		t.Fatalf("EmptyValue should be a muted em dash: %s", out)
	}
}

func TestMutedCSSUsesToken(t *testing.T) {
	t.Parallel()
	css := mutedCSS(style.Theme{})
	if !strings.Contains(css, "var(--color-text-muted") {
		t.Fatalf("muted color must come from the theme token: %s", css)
	}
}
