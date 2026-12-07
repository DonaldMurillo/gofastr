package hosttest

import (
	"context"
	"fmt"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestTrapKeepsProgrammaticFocus(t *testing.T) {
	for _, surface := range []string{"widget", "intercept", "disclosure", "panehost"} {
		t.Run(surface, func(t *testing.T) {
			trapKeepsProgrammaticFocus(t, surface)
		})
	}
}

func trapKeepsProgrammaticFocus(t *testing.T, surface string) {
	server := comboboxLinkSite(t, "ssr", surface, `<button tabindex="-1" autofocus>Programmatic focus</button>`)
	ctx := comboboxLinkPage(t, server, "ssr", surface)
	if surface == "widget" {
		var initial string
		chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`trapInitialFocus`, &initial))
		if initial != "BUTTON" {
			t.Errorf("autofocus target was not selected on open: %q", initial)
		}
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`
		window.trapRoot = document.getElementById('links').closest('[data-cui-widget],[data-hui-disclosure],[data-hui-pane]') || document.getElementById('cui-intercept').lastElementChild;
		window.trapTarget = trapRoot.querySelector('[autofocus]');
		window.trapFirst = document.createElement('input'); trapFirst.id = 'trap-first';
		window.trapLast = document.createElement('input'); trapLast.id = 'trap-last';
		trapRoot.prepend(trapFirst); trapRoot.append(trapLast);
		for (const position of ['beforebegin', 'afterend']) {
			const outside = document.createElement('button'); outside.id = 'outside-' + position;
			trapRoot.insertAdjacentElement(position, outside);
		}
	`))
	for _, tabindex := range []string{"-1", "-7", " -12 "} {
		for _, position := range []string{"before", "middle", "after"} {
			for _, reverse := range []bool{true, false} {
				tabFromProgrammaticTarget(t, ctx, tabindex, position, reverse)
			}
		}
	}
	for _, reverse := range []bool{true, false} {
		var retained bool
		chromedptest.MustDo(t, ctx,
			chromedp.Evaluate[chromedp.Void](`trapRoot.querySelectorAll(__gofastr._focusSel).forEach(control => control.tabIndex = -1); trapTarget.focus()`),
			tab(reverse),
			chromedptest.EvalInto(`document.activeElement === trapTarget`, &retained),
		)
		if !retained {
			t.Errorf("empty trap lost focus, reverse=%t", reverse)
		}
	}
}

// tabFromProgrammaticTarget gives the trap's programmatic focus target
// tabindex, moves it to position among the trap's controls, focuses it,
// presses Tab, Shift+Tab when reverse, and checks where focus lands.
func tabFromProgrammaticTarget(t *testing.T, ctx context.Context, tabindex, position string, reverse bool) {
	t.Helper()
	var focused string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`
			trapTarget.setAttribute('tabindex', %q);
			if (%q === 'before') trapFirst.before(trapTarget);
			else if (%q === 'after') trapLast.after(trapTarget);
			else trapFirst.after(trapTarget);
			trapTarget.focus();
		`, tabindex, position, position)),
		tab(reverse),
		chromedptest.EvalInto(activeElementExpr, &focused),
	)
	want := "trap-first"
	if reverse && position != "middle" {
		want = "trap-last"
	} else if !reverse && position == "middle" {
		want = "links"
	}
	if focused != want {
		t.Errorf("tabindex=%q position=%s reverse=%t focused %q, want %s", tabindex, position, reverse, focused, want)
	}
}
