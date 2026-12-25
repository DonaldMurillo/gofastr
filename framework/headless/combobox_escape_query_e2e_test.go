package headless

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestComboboxClearStaysClosed(t *testing.T) {
	t.Parallel()
	server := startBehaviorServer(t, string(Combobox(ComboboxProps{
		ID: "clear", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Juniper"}, {Label: "Maple"}},
	}, nil)))
	ctx := behaviorPage(t, server)
	if !pollTrue(ctx, comboboxLoaded) {
		t.Fatal("combobox module did not load")
	}
	for _, query := range []string{"jun", "map"} {
		var closed bool
		if err := chromedp.Do(ctx,
			chromedp.Click(chromedp.ID(`clear`)),
			chromedp.SendKeys(chromedp.ID(`clear`), query),
			chromedp.Evaluate[chromedp.Void](`(() => {
				const input = document.getElementById('clear');
				window.clears = 0;
				input.addEventListener('input', () => window.clears++, {once: true});
				for (const count of [1, 2]) input.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true, cancelable: true}));
			})()`),
			chromedptest.EvalInto(`document.getElementById('clear').value === '' && document.getElementById('clear').getAttribute('aria-expanded') === 'false' && !document.getElementById('clear').getAttribute('aria-activedescendant') && document.getElementById('clear-listbox').hidden && window.clears === 1`, &closed),
		); err != nil {
			t.Fatal(err)
		}
		if !closed {
			t.Fatalf("clearing %q with the second Escape reopened the list", query)
		}
	}
}

func TestComboboxRetainedDismissedStaysClosedOnRescan(t *testing.T) {
	t.Parallel()
	server := startBehaviorServer(t, string(Combobox(ComboboxProps{
		ID: "retained", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Juniper"}, {Label: "Maple"}},
	}, nil)))
	ctx := behaviorPage(t, server)
	if !pollTrue(ctx, comboboxLoaded) {
		t.Fatal("combobox module did not load")
	}
	var ok bool
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.ID(`retained`)),
		chromedp.SendKeys(chromedp.ID(`retained`), "jun"),
		chromedp.Evaluate[chromedp.Void](`(() => {
			const input = document.getElementById('retained');
			// Single Escape dismisses the popup while keeping the typed value.
			input.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true, cancelable: true}));
			window.replayed = 0;
			input.addEventListener('input', () => window.replayed++);
			window.__gofastr._moduleScanners['headless-combobox'](document);
		})()`),
		chromedptest.EvalInto(`document.getElementById('retained').value === 'jun' && document.getElementById('retained').getAttribute('aria-expanded') === 'false' && document.getElementById('retained-listbox').hidden && window.replayed === 0`, &ok),
	); err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("rescanning a retained, dismissed static combobox with non-empty text reopened it or replayed input")
	}

	// Zero-match focused state must remain in empty-message mode (mode 2) on
	// rescan instead of reopening the hidden listbox (mode 1).
	var zeroOK bool
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.ID(`retained`)),
		chromedp.SendKeys(chromedp.ID(`retained`), "zzz"),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr._moduleScanners['headless-combobox'](document)`),
		chromedptest.EvalInto(`document.getElementById('retained').getAttribute('aria-expanded') === 'false' && document.getElementById('retained-listbox').hidden && document.querySelector('[data-hui-combobox-empty]')?.hidden === false`, &zeroOK),
	); err != nil {
		t.Fatal(err)
	}
	if !zeroOK {
		t.Fatal("rescanning a focused static combobox in zero-match state hid the empty message or set aria-expanded=true")
	}
}
