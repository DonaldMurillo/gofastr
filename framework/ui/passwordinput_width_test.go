//go:build chromium

package ui

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
)

func TestPasswordInputReservesBothTranslatedWidths(t *testing.T) {
	t.Parallel()
	th := theme.Default()
	css := th.CSSCustomProperties() + passwordInputStyle.Entry().CSSFor(th)
	for _, words := range [][2]string{{"Afficher le mot de passe", "Masquer"}, {"Afficher", "Masquer le mot de passe"}} {
		ctx := stringsCtx(map[i18n.Phrase]string{
			i18nui.PasswordRevealShow: words[0],
			i18nui.PasswordRevealHide: words[1],
		})
		page := PasswordInput(PasswordInputConfig{Name: "pw", ID: "pw", Ctx: ctx})
		widths := geometryOf(t, css, page, `(() => {
			const btn = document.querySelector('[data-hui-reveal]');
			const show = btn.offsetWidth;
			btn.textContent = btn.dataset.huiRevealHide;
			return {show, hide: btn.offsetWidth};
		})()`)
		if widths["show"] != widths["hide"] || widths["show"] < 100 {
			t.Errorf("widths for %q: %v", words, widths)
		}
	}
}
