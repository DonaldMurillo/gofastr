//go:build chromium

package ui

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
)

// The reveal button sits transparent at rest as a ghost button inset in
// the shell, and keeps the same inline width between "Show" and "Hide"
// so toggling does not jitter the input. Light and dark.
func TestPasswordRevealRestTransparentAndStableWidth(t *testing.T) {
	t.Parallel()
	th := theme.Default()
	for _, scheme := range []string{"light", "dark"} {
		css := th.CSSCustomProperties() + passwordInputStyle.Entry().CSSFor(th)
		page := PasswordInput(PasswordInputConfig{Name: "pw", ID: "pw"})
		m := geometryOf(t, css, page, `(() => {
			document.documentElement.setAttribute('data-color-scheme', '`+scheme+`');
			const btn = document.querySelector('[data-hui-reveal]');
			const rest = getComputedStyle(btn).backgroundColor;
			const wShow = Math.round(btn.getBoundingClientRect().width);
			btn.textContent = btn.getAttribute('data-hui-reveal-hide') || 'Hide';
			const wHide = Math.round(btn.getBoundingClientRect().width);
			return {restClear: rest === 'rgba(0, 0, 0, 0)' ? 1 : 0, sameWidth: Math.abs(wShow - wHide) <= 2 ? 1 : 0};
		})()`)
		if m["restClear"] != 1 {
			t.Errorf("%s: the resting reveal button is not transparent", scheme)
		}
		if m["sameWidth"] != 1 {
			t.Errorf("%s: reveal button width changed between Show and Hide", scheme)
		}
	}
}

// The input sat transparent on the shell's surface with no colour of
// its own, so the browser's field text (black) painted a revealed
// password black on the dark surface (seen in the D10 screenshots).
// The typed text takes --color-text in both schemes, as .fui-input's
// does.
func TestPasswordInputTextFollowsTheScheme(t *testing.T) {
	t.Parallel()
	th := theme.Default()
	css := th.CSSCustomProperties() + passwordInputStyle.Entry().CSSFor(th)
	for _, scheme := range []string{"light", "dark"} {
		m := geometryOf(t, css, PasswordInput(PasswordInputConfig{Name: "pw", ID: "pw"}), `(() => {
			document.documentElement.setAttribute('data-color-scheme', '`+scheme+`');
			const probe = document.createElement('span');
			probe.style.color = 'var(--color-text)';
			document.body.append(probe);
			return {same: getComputedStyle(document.getElementById('pw')).color === getComputedStyle(probe).color ? 1 : 0};
		})()`)
		if m["same"] != 1 {
			t.Errorf("%s: the password input's text is not --color-text", scheme)
		}
	}
}
