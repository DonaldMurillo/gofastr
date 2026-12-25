package hosttest

import (
	"context"
	"fmt"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
	"testing"
)

// TestInitialFocusSkipsHidden opens each focus-taking surface with hidden controls ahead of its first real stop:.
func TestInitialFocusSkipsHidden(t *testing.T) {
	hidden := render.HTML(`<div style="visibility:hidden"><button>Hidden</button></div>` +
		`<div style="content-visibility:hidden"><button>Skipped</button></div>` +
		`<details><summary tabindex="-1">Closed</summary><button>Closed child</button></details>` +
		`<div style="visibility:hidden"><input autofocus aria-label="Hidden autofocus"></div>`)
	for _, path := range []string{"native", "fallback"} {
		var beforeBoot []string
		if path == "fallback" {
			beforeBoot = []string{`delete Element.prototype.checkVisibility;`}
		}
		for _, surface := range []string{"widget", "intercept", "panehost"} {
			t.Run(path+"/"+surface, func(t *testing.T) {
				server := comboboxLinkSite(t, "ssr", surface, hidden)
				ctx := comboboxLinkPage(t, server, "ssr", surface, beforeBoot...)
				var initial string
				chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.trapInitialFocus`, &initial))
				if initial != "links" {
					t.Errorf("initial focus=%q, want the first visible stop links", initial)
				}
			})
		}
	}
}

func TestTrapKeepsNestedTabOrder(t *testing.T) {
	nested := headless.Disclosure(headless.DisclosureProps{
		ID: "nested", Summary: render.Text("Nested controls"), Open: true,
		Parts: headless.Parts{Attrs: headless.PartAttrs{headless.PartSummary: {"tabindex": "-1"}}},
		Content: render.Join(
			render.Tag("input", map[string]string{"id": "nested-first", "aria-label": "First"}),
			render.Tag("input", map[string]string{"id": "nested-negative", "aria-label": "Programmatic", "tabindex": " -4 "}),
			render.Tag("button", map[string]string{"id": "nested-second"}, render.Text("Second")),
		),
	}, nil)
	for _, surface := range []string{"widget", "intercept", "disclosure", "panehost"} {
		for _, position := range []string{"middle", "last", "only"} {
			t.Run(surface+"/"+position, func(t *testing.T) {
				trapKeepsNestedTabOrder(t, nested, surface, position)
			})
		}
	}
}

func trapKeepsNestedTabOrder(t *testing.T, nested render.HTML, surface, position string) {
	server := comboboxLinkSite(t, "ssr", surface, "")
	ctx := comboboxLinkPage(t, server, "ssr", surface)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`
		window.trapRoot = document.getElementById('links').closest('[data-cui-widget],[data-hui-disclosure],[data-hui-pane]') || document.getElementById('cui-intercept').lastElementChild;
		if (%q === 'only') trapRoot.querySelectorAll(__gofastr._focusSel).forEach(control => control.tabIndex = -1);
		trapRoot.insertAdjacentHTML('beforeend', %q);
		if (%q === 'middle') {
			const tail = document.createElement('button'); tail.id = 'outer-last'; tail.textContent = 'Last'; trapRoot.append(tail);
		}
	`, position, nested, position)))
	previous, next := "links", "links"
	if position == "middle" {
		next = "outer-last"
	} else if position == "only" {
		previous, next = "nested-second", "nested-first"
	}
	for _, step := range []struct {
		start   string
		reverse bool
		want    string
	}{
		{start: "nested-first", want: "nested-second"},
		{start: "nested-second", reverse: true, want: "nested-first"},
		{start: "nested-negative", want: "nested-second"},
		{start: "nested-negative", reverse: true, want: "nested-first"},
		{start: "nested-first", reverse: true, want: previous},
		{start: "nested-second", want: next},
	} {
		var focused string
		chromedptest.MustDo(t, ctx,
			focusAndTab(step.start, step.reverse),
			chromedptest.EvalInto(activeElementExpr, &focused),
		)
		if focused != step.want {
			t.Errorf("Tab from %s reverse=%t focused %q, want %s", step.start, step.reverse, focused, step.want)
		}
	}
}

// TestTrapWorksWithoutCheckVisibility runs every focus trap in a page with no Element.checkVisibility (WebKit before.
func TestTrapWorksWithoutCheckVisibility(t *testing.T) {
	for _, surface := range []string{"widget", "intercept", "disclosure", "panehost"} {
		t.Run(surface, func(t *testing.T) {
			trapWorksWithoutCheckVisibility(t, surface)
		})
	}
}

func trapWorksWithoutCheckVisibility(t *testing.T, surface string) {
	server := comboboxLinkSite(t, "ssr", surface, "")
	ctx := comboboxLinkPage(t, server, "ssr", surface)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`
		delete Element.prototype.checkVisibility;
		window.trapRoot = document.getElementById('links').closest('[data-cui-widget],[data-hui-disclosure],[data-hui-pane]') || document.getElementById('cui-intercept').lastElementChild;
		trapRoot.querySelectorAll(__gofastr._focusSel).forEach(control => control.tabIndex = -1);
		const first = document.createElement('input'); first.id = 'outer-first'; trapRoot.append(first);
		const last = document.createElement('button'); last.id = 'outer-last'; last.textContent = 'Last'; last.style.cssText = 'position:fixed;bottom:0;right:0'; trapRoot.append(last);
		const hidden = document.createElement('button'); hidden.id = 'hidden-last'; hidden.hidden = true; trapRoot.append(hidden);
		const outside = document.createElement('button'); outside.id = 'outside-afterend'; trapRoot.insertAdjacentElement('afterend', outside);
	`))
	for _, reverse := range []bool{false, true} {
		start, want := "outer-last", "outer-first"
		if reverse {
			start, want = "outer-first", "outer-last"
		}
		var focused string
		chromedptest.MustDo(t, ctx,
			focusAndTab(start, reverse),
			chromedptest.EvalInto(activeElementExpr, &focused),
		)
		if focused != want {
			t.Errorf("Tab from %s reverse=%t focused %s, want %s", start, reverse, focused, want)
		}
	}
}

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

// tabFromProgrammaticTarget gives the trap's programmatic focus target tabindex, moves it to position among the.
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

func TestTrapSkipsUnfocusable(t *testing.T) {
	nested := headless.Disclosure(headless.DisclosureProps{
		ID: "nested", Summary: render.Text("Nested controls"), Open: true,
		Parts: headless.Parts{Attrs: headless.PartAttrs{headless.PartSummary: {"tabindex": "-1"}}},
		Content: render.Join(
			render.Tag("input", map[string]string{"id": "nested-first", "aria-label": "Nested first"}),
			render.Tag("button", map[string]string{"id": "nested-last"}, render.Text("Nested last")),
		),
	}, nil)
	for _, surface := range []string{"widget", "intercept", "disclosure", "panehost"} {
		t.Run(surface, func(t *testing.T) {
			trapSkipsUnfocusable(t, nested, surface)
		})
	}
}

func trapSkipsUnfocusable(t *testing.T, nested render.HTML, surface string) {
	server := comboboxLinkSite(t, "ssr", surface, "")
	ctx := comboboxLinkPage(t, server, "ssr", surface)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`
		window.trapRoot = document.getElementById('links').closest('[data-cui-widget],[data-hui-disclosure],[data-hui-pane]') || document.getElementById('cui-intercept').lastElementChild;
		trapRoot.querySelectorAll(__gofastr._focusSel).forEach(control => control.tabIndex = -1);
		const first = document.createElement('input'); first.id = 'outer-first'; trapRoot.append(first);
		const last = document.createElement('button'); last.id = 'outer-last'; last.textContent = 'Last'; trapRoot.append(last);
		for (const position of ['beforebegin', 'afterend']) {
			const outside = document.createElement('button'); outside.id = 'outside-' + position;
			trapRoot.insertAdjacentElement(position, outside);
		}
		document.addEventListener('keydown', event => {
			if (event.key === 'Tab') window.trapTabTrusted = event.isTrusted;
		}, true);
	`))
	// The native pass uses Element.checkVisibility; the fallback
	// pass deletes it, as WebKit before Safari 17.4 has none.
	for _, path := range []string{"native", "fallback"} {
		if path == "fallback" {
			chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`delete Element.prototype.checkVisibility`))
		}
		for _, mode := range []string{"closed", "closed-summary", "closed-second-summary", "visibility-hidden", "content-visibility-hidden", "inert", "hidden", "display-none", "closed-css-visible", "visible", "disabled-fieldset", "disabled-tabindex"} {
			// ::details-content arrived after checkVisibility in every
			// engine, so no browser on the fallback path can show it.
			if path == "fallback" && mode == "closed-css-visible" {
				continue
			}
			for _, position := range []string{"first", "last"} {
				t.Run(path+"/"+mode+"/"+position, func(t *testing.T) {
					trapSkipsUnfocusableMode(t, ctx, nested, mode, position)
				})
			}
		}
	}
}

// trapSkipsUnfocusableMode puts nested at position in the trap, makes its panel unfocusable as mode says, and checks.
func trapSkipsUnfocusableMode(t *testing.T, ctx context.Context, nested render.HTML, mode, position string) {
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`{
		document.getElementById('nested')?.remove(); document.getElementById('nested-style')?.remove();
		trapRoot.insertAdjacentHTML(%q === 'first' ? 'afterbegin' : 'beforeend', %q);
		const nested = document.getElementById('nested'), panel = nested.querySelector('summary').nextElementSibling;
		const mode = %q;
		if (mode.startsWith('closed')) nested.open = false;
		if (mode === 'closed-summary') { const summary = nested.querySelector('summary'); summary.removeAttribute('tabindex'); summary.id = 'nested-summary'; }
		// Only a closed details' first summary is drawn; a later one keeps its box.
		if (mode === 'closed-second-summary') { const second = document.createElement('summary'); second.tabIndex = 0; second.textContent = 'Second'; nested.querySelector('summary').after(second); }
		if (mode === 'visibility-hidden') panel.style.visibility = 'hidden';
		if (mode === 'content-visibility-hidden') panel.style.contentVisibility = 'hidden';
		if (mode === 'inert') panel.inert = true;
		if (mode === 'hidden') panel.hidden = true;
		if (mode === 'display-none') panel.style.display = 'none';
		if (mode === 'closed-css-visible') {
			const style = document.createElement('style'); style.id = 'nested-style';
			style.textContent = '#nested::details-content { content-visibility:visible !important; }'; document.head.append(style);
		}
		if (mode === 'disabled-fieldset') {
			const fieldset = document.createElement('fieldset'); fieldset.disabled = true;
			fieldset.append(...panel.children); panel.append(fieldset);
		}
		if (mode === 'disabled-tabindex') panel.querySelectorAll('input,button').forEach(control => { control.disabled = true; control.tabIndex = 0; });
	}`, position, nested, mode)))
	first, last := "outer-first", "outer-last"
	if mode == "visible" || mode == "closed-css-visible" {
		if position == "first" {
			first = "nested-first"
		} else {
			last = "nested-last"
		}
	}
	if mode == "closed-summary" {
		if position == "first" {
			first = "nested-summary"
		} else {
			last = "nested-summary"
		}
	}
	for _, reverse := range []bool{true, false} {
		start, want := last, first
		if reverse {
			start, want = first, last
		}
		var state struct {
			Focused string
			Trusted bool
		}
		chromedptest.MustDo(t, ctx,
			focusAndTab(start, reverse),
			chromedptest.EvalInto(`({Focused: document.activeElement.id || document.activeElement.tagName, Trusted: trapTabTrusted})`, &state),
		)
		if state.Focused != want || !state.Trusted {
			t.Errorf("Tab from %s reverse=%t: %+v, want trusted focus on %s", start, reverse, state, want)
		}
	}
}
