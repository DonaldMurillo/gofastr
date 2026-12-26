package main

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// =============================================================================
// Behavioral e2e coverage for the multiselect + combobox patterns
// (previously note-only on the gallery; the demos are static-option /
// checkbox-group variants that need no backend wiring).
//
// The multiselect demo deliberately uses Value != Label ("cpp" vs
// "C++") so a chip that renders the raw form Value instead of the
// visible Label fails here.
// =============================================================================

// waitModule polls until the named demand-loaded runtime module is up.
func waitModule(expr string) chromedp.Action[chromedp.Void] {
	return chromedp.Poll[chromedp.Void](expr, chromedp.WithPollingInterval(50*1e6))
}

// --- Multiselect ----------------------------------------------------------

func TestE2E_MultiselectChipShowsLabel(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var bootChip, bothChips string
	var chipCount int
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/multiselect"),
		pageReady(),
		waitModule(`!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-multiselect'])`),
		waitFor(`(document.querySelector('[data-hui-multiselect-chip-text]')?.textContent || '') !== ''`),
		// us-east-1 ships Selected:true, the boot scan must render its chip
		// with the visible Label.
		chromedptest.EvalInto(`document.querySelector('[data-hui-multiselect-chip-text]')?.textContent || ''`, &bootChip),
		// Pick EU Central (Frankfurt) (Value "eu-central-1").
		chromedp.Evaluate[chromedp.Void](`document.getElementById('guide-regions-opt-1').click()`),
		waitFor(`document.querySelectorAll('[data-hui-multiselect-chip]').length === 2`),
		chromedptest.EvalInto(`document.querySelectorAll('[data-hui-multiselect-chip]').length`, &chipCount),
		chromedptest.EvalInto(`Array.from(document.querySelectorAll('[data-hui-multiselect-chip-text]')).map(s => s.textContent).join('|')`, &bothChips),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if bootChip != "US East (Virginia)" {
		t.Errorf("boot chip must show the Label %q, got %q", "US East (Virginia)", bootChip)
	}
	if chipCount != 2 {
		t.Errorf("expected 2 chips after picking EU Central, got %d", chipCount)
	}
	if bothChips != "US East (Virginia)|EU Central (Frankfurt)" {
		t.Errorf("chips must show Labels, not Values — want US East (Virginia)|EU Central (Frankfurt), got %q", bothChips)
	}
}

func TestE2E_MultiselectChipRemove(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var chipCount int
	var checked bool
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/multiselect"),
		pageReady(),
		waitModule(`!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-multiselect'])`),
		waitFor(`!!document.querySelector('[data-hui-multiselect-remove="guide-regions-opt-0"]')`),
		// Remove the pre-selected US East chip via its × button.
		chromedp.Click(chromedp.CSS(`[data-hui-multiselect-remove="guide-regions-opt-0"]`)),
		waitFor(`document.querySelectorAll('[data-hui-multiselect-chip]').length === 0 && !document.getElementById('guide-regions-opt-0').checked`),
		chromedptest.EvalInto(`document.querySelectorAll('[data-hui-multiselect-chip]').length`, &chipCount),
		chromedptest.EvalInto(`document.getElementById('guide-regions-opt-0').checked`, &checked),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if chipCount != 0 {
		t.Errorf("expected 0 chips after removal, got %d", chipCount)
	}
	if checked {
		t.Error("removing the chip must uncheck the linked checkbox")
	}
}

// --- Combobox --------------------------------------------------------------

func TestE2E_ComboboxFilterAndSelect(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var ssrExpanded, pickedValue, expandedAfterPick string
	var visibleOpts int
	var listboxHidden, ssrHidden bool
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/combobox"),
		pageReady(),
		waitModule(`!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-combobox'])`),
		// SSR state: static listboxes ship CLOSED (an SSR-open listbox
		// overlays the controls after it in a host form). Focus/typing
		// opens it.
		chromedptest.EvalInto(`document.getElementById('demo-combobox').getAttribute('aria-expanded')`, &ssrExpanded),
		chromedptest.EvalInto(`document.getElementById('demo-combobox-listbox').hasAttribute('hidden')`, &ssrHidden),
		// Focus opens the listbox; typing filters down to Accordion.
		chromedp.SendKeys(chromedp.ID(`demo-combobox`), "acc"),
		waitFor(`Array.from(document.querySelectorAll('#demo-combobox-listbox [role="option"]')).filter(o => !o.hidden).length === 1`),
		chromedptest.EvalInto(`Array.from(document.querySelectorAll('#demo-combobox-listbox [role="option"]')).filter(o => !o.hidden).length`, &visibleOpts),
		// Pick the surviving option.
		chromedp.Evaluate[chromedp.Void](`Array.from(document.querySelectorAll('#demo-combobox-listbox [role="option"]')).find(o => !o.hidden).click()`),
		waitFor(`document.getElementById('demo-combobox').value === 'accordion' && document.getElementById('demo-combobox-listbox').hasAttribute('hidden')`),
		chromedptest.EvalInto(`document.getElementById('demo-combobox').value`, &pickedValue),
		chromedptest.EvalInto(`document.getElementById('demo-combobox').getAttribute('aria-expanded')`, &expandedAfterPick),
		chromedptest.EvalInto(`document.getElementById('demo-combobox-listbox').hasAttribute('hidden')`, &listboxHidden),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if ssrExpanded != "false" || !ssrHidden {
		t.Errorf("static combobox must SSR closed (expanded=%q hidden=%v)", ssrExpanded, ssrHidden)
	}
	if visibleOpts != 1 {
		t.Errorf("typing 'acc' should leave 1 visible option, got %d", visibleOpts)
	}
	if pickedValue != "accordion" {
		t.Errorf("picking should fill the input with data-value, got %q", pickedValue)
	}
	if expandedAfterPick != "false" || !listboxHidden {
		t.Errorf("picking must close the listbox (expanded=%q hidden=%v)", expandedAfterPick, listboxHidden)
	}
}

func TestE2E_ComboboxEscapeDismisses(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var expanded, openedExpanded string
	var hidden bool
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/combobox"),
		pageReady(),
		waitModule(`!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-combobox'])`),
		// Click opens the closed-by-default listbox; Escape dismisses
		// it again.
		chromedp.Click(chromedp.ID(`demo-combobox`)),
		waitFor(`document.getElementById('demo-combobox').getAttribute('aria-expanded') === 'true'`),
		chromedptest.EvalInto(`document.getElementById('demo-combobox').getAttribute('aria-expanded')`, &openedExpanded),
		chromedp.SendKeys(chromedp.ID(`demo-combobox`), kb.Escape),
		waitFor(`document.getElementById('demo-combobox').getAttribute('aria-expanded') === 'false' && document.getElementById('demo-combobox-listbox').hasAttribute('hidden')`),
		chromedptest.EvalInto(`document.getElementById('demo-combobox').getAttribute('aria-expanded')`, &expanded),
		chromedptest.EvalInto(`document.getElementById('demo-combobox-listbox').hasAttribute('hidden')`, &hidden),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if openedExpanded != "true" {
		t.Errorf("click must open the listbox, got expanded=%q", openedExpanded)
	}
	if expanded != "false" || !hidden {
		t.Errorf("Escape must dismiss the open listbox (expanded=%q hidden=%v)", expanded, hidden)
	}
}
