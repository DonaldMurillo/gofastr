package hosttest

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

func TestCancelledEnterKeepsCombobox(t *testing.T) {
	for _, rows := range []string{"ssr", "island", "search"} {
		for _, listener := range []string{"document-before-boot", "input"} {
			t.Run(rows+"/"+listener, func(t *testing.T) {
				cancelledEnterKeepsCombobox(t, rows, listener)
			})
		}
	}
}

func cancelledEnterKeepsCombobox(t *testing.T, rows, listener string) {
	server := comboboxLinkSite(t, rows, "", "")
	const cancel = `event => {
		if (event.key === 'Enter' && event.target.id === 'links' && window.cancelComboboxEnter !== false) {
			window.cancelledEnterTrusted = event.isTrusted; event.preventDefault();
		}
	}`
	var beforeBoot []string
	if listener == "document-before-boot" {
		beforeBoot = []string{`document.addEventListener('keydown', ` + cancel + `);`}
	}
	ctx := comboboxLinkPage(t, server, rows, "", beforeBoot...)
	recordComboboxHistory(t, ctx)
	enter := chromedptest.PressEnter()
	if listener == "input" {
		chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`pickedInput.addEventListener('keydown', `+cancel+`);`))
	}
	chromedptest.MustDo(t, ctx,
		chromedp.KeyEvent(kb.Home),
		chromedp.Evaluate[chromedp.Void](`window.enterInputValue = pickedInput.value; window.enterActiveOption = pickedInput.getAttribute('aria-activedescendant')`),
		chromedp.Poll[chromedp.Void](`!!enterActiveOption && !!document.getElementById(enterActiveOption).getAttribute('href')`),
		enter,
	)
	var state struct {
		Path                                        string
		Pushes, Replaces, Navigations, Programmatic int
		Trusted, Unchanged                          bool
	}
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`({
		Path: location.pathname + location.search + location.hash,
		Pushes: historyPushes, Replaces: historyReplaces, Navigations: navEvents,
		Programmatic: programmaticPicks, Trusted: cancelledEnterTrusted,
		Unchanged: pickedInput.value === enterInputValue && !pickedList.hidden &&
			pickedInput.getAttribute('aria-activedescendant') === enterActiveOption
	})`, &state))
	if state.Path != "/" || state.Pushes != 0 || state.Replaces != 0 || state.Navigations != 0 || state.Programmatic != 0 || !state.Trusted || !state.Unchanged {
		t.Fatalf("cancelled Enter changed the combobox or navigated: %+v", state)
	}
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`window.cancelComboboxEnter = false`),
		enter,
		chromedp.Poll[chromedp.Void](`programmaticPicks === 1 && historyPushes === 1 && navEvents === 1`),
	); err != nil {
		t.Fatalf("uncancelled Enter did not navigate once: %v", err)
	}
}
