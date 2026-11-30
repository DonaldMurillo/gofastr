package i18nui

import (
	"context"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
)

var fillParityLine = i18n.Define("test.i18nui.fill_parity", "x")

// HTML and i18n.Fill fill the same placeholders and leave the same ones as written; HTML only escapes the text.
func TestHTMLFillsLikeFill(t *testing.T) {
	for _, s := range []string{
		"plain", "{{a}} and {{ b }}", "{{nope}} {{a}}", "{{x {{a}}", "{{a", "a}}", "{{}}", "{{ }}{{a}}}}", "{{a}}{{b}}",
	} {
		cat := i18n.NewMapCatalog()
		cat.Set("fr", fillParityLine.Key(), i18n.Message{Text: s})
		ctx := i18n.WithTranslator(i18n.WithContext(context.Background(), i18n.Locale{Tag: "fr"}), i18n.NewTranslator(cat, "en"))
		got := HTML(ctx, fillParityLine, map[string]render.HTML{"a": "A", "b": "B"})
		want := render.Text(i18n.Fill(s, map[string]any{"a": "A", "b": "B"}))
		if got != want {
			t.Errorf("%q: HTML %q, Fill %q", s, got, want)
		}
	}
}
