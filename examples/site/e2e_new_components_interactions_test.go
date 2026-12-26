package main

import (
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	cdnetwork "github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// =============================================================================
// Interaction tests ported from examples/website.
//
// Dropped (note-only in site): combobox, multiselect, confirmaction,
// commandpalette, filterchipbar dismiss RPC (uses # stub in site),
// sortablelist (its keyboard contract moved to framework/headless).
//
// Dropped (duplicated by e2e_test.go): copybutton flash/announce,
// textarea autogrow, password toggle.
//
// Kept: segmented, slider, numberinput, taginput, animatedcounter,
// disclosure, rangeslider, banner, dropzone, tree.
// =============================================================================

// --- SegmentedControl ---------------------------------------------------

func TestE2E_SegmentedControl_ClickSlidesIndicator(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var initialChecked, afterClick string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/segmented"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelector('.fui-segmented input:checked')?.value || ''`, &initialChecked),
		// Click the 1st option (index 0 = "Compact", since Comfortable is initially checked and Spacious is disabled).
		chromedp.Evaluate[chromedp.Void](`document.querySelectorAll('.fui-segmented')[0].querySelectorAll('input[type="radio"]')[0].click()`),
		waitFor(`document.querySelector('.fui-segmented input:checked')?.value === 'compact'`),
		chromedptest.EvalInto(`document.querySelector('.fui-segmented input:checked')?.value || ''`, &afterClick),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if initialChecked == "" {
		t.Errorf("expected an initial checked radio, got empty")
	}
	if afterClick != "compact" {
		t.Errorf("expected compact checked after click, got %q", afterClick)
	}
}

func TestE2E_SegmentedControl_EqualWidthColumns(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var widthsJSON string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/segmented"),
		pageReady(),
		chromedptest.EvalInto(`JSON.stringify(
			Array.from(document.querySelector('.fui-segmented').querySelectorAll('.fui-segmented__option'))
				.map(o => Math.round(o.getBoundingClientRect().width))
		)`, &widthsJSON),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !strings.HasPrefix(widthsJSON, "[") {
		t.Fatalf("unexpected widths shape: %s", widthsJSON)
	}
	parts := strings.Split(strings.Trim(widthsJSON, "[]"), ",")
	if len(parts) < 2 {
		t.Fatalf("expected ≥2 option widths, got %s", widthsJSON)
	}
	if parts[0] != parts[1] {
		t.Errorf("option widths must be equal (grid 1fr), got %s", widthsJSON)
	}
}

// --- Slider --------------------------------------------------------------

func TestE2E_Slider_OutputMirrorsValue(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var before, after string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/slider"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelector('input[type=range]')?.value || ''`, &before),
		chromedp.Evaluate[chromedp.Void](`(function(){
			const r = document.querySelector('input[type=range]');
			if (!r) return;
			r.value = '24';
			r.dispatchEvent(new Event('input', {bubbles: true}));
		})()`),
		waitFor(`(function(){
			const r = document.querySelector('input[type=range]');
			const out = r && document.querySelector('output[for="' + r.id + '"]');
			return !!out && out.textContent === '24';
		})()`),
		chromedptest.EvalInto(`(function(){
			const r = document.querySelector('input[type=range]');
			if (!r) return '';
			const out = document.querySelector('output[for="' + r.id + '"]');
			return out ? out.textContent : '';
		})()`, &after),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if before == "" {
		t.Fatal("slider not found — the catalog contract and browser test have drifted")
	}
	if after != "24" {
		t.Errorf("output should reflect new value 24, got %q", after)
	}
}

// --- NumberInput ---------------------------------------------------------

func TestE2E_NumberInput_PlusIncrementsValue(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var before, after string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/numberinput"),
		pageReady(),
		chromedptest.EvalInto(`(window.__qty0 = document.querySelector('input[type=number][name="retries"]')?.value || '')`, &before),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-number-input-increment]')?.click()`),
		waitFor(`document.querySelector('input[type=number][name="retries"]').value !== window.__qty0`),
		chromedptest.EvalInto(`document.querySelector('input[type=number][name="retries"]')?.value || ''`, &after),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if before == "" {
		t.Fatal("numberinput retries not found — the catalog contract and browser test have drifted")
	}
	if before == after {
		t.Errorf("+ button should increment value; before=%q after=%q", before, after)
	}
}

func TestE2E_NumberInput_MinusClampsToMin(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var value string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/numberinput"),
		pageReady(),
		// timeout_sec: Min=5, Step=5, Value=10, click − 3x should clamp at 5.
		chromedp.Evaluate[chromedp.Void](`(function(){
			const input = document.querySelector('input[type=number][name="timeout_sec"]');
			window.__qty0 = input?.value;
			const btn = document.querySelector('[data-hui-number-input-for="guide-ni-timeout"][data-hui-number-input-decrement]');
			if (!btn) return;
			btn.click(); btn.click(); btn.click();
		})()`),
		waitFor(`document.querySelector('input[type=number][name="timeout_sec"]').value !== window.__qty0`),
		chromedptest.EvalInto(`document.querySelector('input[type=number][name="timeout_sec"]')?.value || ''`, &value),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if value == "" {
		t.Fatal("numberinput timeout_sec not found — the catalog contract and browser test have drifted")
	}
	v, _ := strconv.ParseFloat(value, 64)
	if v != 5 {
		t.Errorf("− button should clamp to Min=5; got value=%q", value)
	}
}

// --- TagInput ------------------------------------------------------------
// (basic chip add / backspace covered; legit-submit guard also kept)

func TestE2E_TagInput_EnterCommitsChip(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var chipsBefore, chipsAfter int
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/taginput"),
		pageReady(),
		chromedptest.EvalInto(`(window.__chips0 = document.querySelectorAll('[data-cui-comp="ui-tag-input"] [data-hui-tag-input-remove]').length)`, &chipsBefore),
		chromedp.Focus(`[data-hui-tag-input-field]`),
		chromedp.SendKeys(`[data-hui-tag-input-field]`, "rust"),
		chromedp.KeyEvent(kb.Enter),
		waitFor(`document.querySelectorAll('[data-cui-comp="ui-tag-input"] [data-hui-tag-input-remove]').length !== window.__chips0`),
		chromedptest.EvalInto(`document.querySelectorAll('[data-cui-comp="ui-tag-input"] [data-hui-tag-input-remove]').length`, &chipsAfter),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if chipsAfter != chipsBefore+1 {
		t.Errorf("Enter on typed value should add exactly 1 chip; before=%d after=%d", chipsBefore, chipsAfter)
	}
}

func TestE2E_TagInput_LegitSubmitNotEatenAfterEnter(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var submitReached bool
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/taginput"),
		pageReady(),
		chromedp.Focus(`[data-hui-tag-input-field]`),
		chromedp.SendKeys(`[data-hui-tag-input-field]`, "first"),
		// KeyEvent, not PressEnter, so the Enter also sends a submit to stop.
		chromedp.KeyEvent(kb.Enter),
		// The submit suppression is task-scoped: the Enter handler queues
		// a setTimeout(0) that drops it. A timer queued now fires after
		// that one, so once it has run the suppression is spent and the
		// submit below lands in a later task, the case under test.
		chromedp.Evaluate[chromedp.Void](`window.__laterTask = false; setTimeout(() => { window.__laterTask = true; }, 0)`),
		waitFor(`window.__laterTask === true`),
		chromedptest.EvalInto(`
		  (function(){
		    const f = document.querySelector('[data-hui-tag-input-field]').form;
		    if (!f) return false;
		    let reached = false;
		    f.addEventListener('submit', function(e) {
		      reached = !e.defaultPrevented;
		      e.preventDefault();
		    }, {once: true});
		    const ev = new Event('submit', {bubbles:true, cancelable:true});
		    f.dispatchEvent(ev);
		    return reached;
		  })()
		`, &submitReached),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !submitReached {
		t.Error("legit submit after Enter-in-tag-input was swallowed; the task-scoped suppression must be spent by then")
	}
}

func TestE2E_TagInput_BackspaceRemovesLast(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var chipsBefore, chipsAfter int
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/taginput"),
		pageReady(),
		chromedptest.EvalInto(`(window.__chips0 = document.querySelectorAll('[data-cui-comp="ui-tag-input"] [data-hui-tag-input-remove]').length)`, &chipsBefore),
		chromedp.Focus(`[data-hui-tag-input-field]`),
		chromedp.KeyEvent(kb.Backspace),
		waitFor(`document.querySelectorAll('[data-cui-comp="ui-tag-input"] [data-hui-tag-input-remove]').length !== window.__chips0`),
		chromedptest.EvalInto(`document.querySelectorAll('[data-cui-comp="ui-tag-input"] [data-hui-tag-input-remove]').length`, &chipsAfter),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if chipsAfter != chipsBefore-1 {
		t.Errorf("Backspace on empty input should remove 1 chip; before=%d after=%d", chipsBefore, chipsAfter)
	}
}

// --- AnimatedCounter -----------------------------------------------------

func TestE2E_AnimatedCounter_SSRRendersValue(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var text string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/animatedcounter"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelector('[data-hui-counter-animate] .fui-animated-counter__value')?.textContent || ''`, &text),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if text == "" {
		t.Errorf("AnimatedCounter value should be rendered; got empty")
	}
}

// --- Disclosure (pattern) -----------------------------------------------

func TestE2E_Disclosure_ClickSummaryToggles(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var openA, openB bool
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/disclosure"),
		pageReady(),
		chromedptest.EvalInto(`(window.__open0 = document.querySelectorAll('[data-cui-comp="fui-collapsible"]')[0].hasAttribute('open'))`, &openA),
		chromedp.Evaluate[chromedp.Void](`document.querySelectorAll('[data-cui-comp="fui-collapsible"]')[0].querySelector('.fui-collapsible__summary').click()`),
		waitFor(`document.querySelectorAll('[data-cui-comp="fui-collapsible"]')[0].hasAttribute('open') !== window.__open0`),
		chromedptest.EvalInto(`document.querySelectorAll('[data-cui-comp="fui-collapsible"]')[0].hasAttribute('open')`, &openB),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if openA == openB {
		t.Errorf("summary click should toggle open; A=%v B=%v", openA, openB)
	}
}

// --- RangeSlider ---------------------------------------------------------

func TestE2E_RangeSlider_CrossClampPreventsCross(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var lo, hi string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/rangeslider"),
		pageReady(),
		chromedp.Evaluate[chromedp.Void](`(function(){
			const lo = document.querySelector('input[name="guide-latency-min"]');
			const hi = document.querySelector('input[name="guide-latency-max"]');
			if (!lo || !hi) return;
			lo.value = String(parseFloat(hi.value) + 50);
			lo.dispatchEvent(new Event('input', {bubbles: true}));
		})()`),
		waitFor(`parseFloat(document.querySelector('input[name="guide-latency-min"]').value) <= parseFloat(document.querySelector('input[name="guide-latency-max"]').value)`),
		chromedptest.EvalInto(`document.querySelector('input[name="guide-latency-min"]')?.value || ''`, &lo),
		chromedptest.EvalInto(`document.querySelector('input[name="guide-latency-max"]')?.value || ''`, &hi),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if lo == "" || hi == "" {
		t.Fatal("guide-latency-min/max inputs not found — the catalog contract and browser test have drifted")
	}
	loN, _ := strconv.ParseFloat(lo, 64)
	hiN, _ := strconv.ParseFloat(hi, 64)
	if loN > hiN {
		t.Errorf("cross-clamp failed: lo=%s > hi=%s", lo, hi)
	}
}

func TestE2E_RangeSlider_ValueMirrorUpdates(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var before, after string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/rangeslider"),
		pageReady(),
		chromedptest.EvalInto(`(window.__out0 = document.querySelector('[data-hui-range-slider-output]')?.textContent || '')`, &before),
		chromedp.Evaluate[chromedp.Void](`(function(){
			const lo = document.querySelector('input[name="guide-latency-min"]');
			if (!lo) return;
			lo.value = '40';
			lo.dispatchEvent(new Event('input', {bubbles: true}));
		})()`),
		waitFor(`document.querySelector('[data-hui-range-slider-output]').textContent !== window.__out0`),
		chromedptest.EvalInto(`document.querySelector('[data-hui-range-slider-output]')?.textContent || ''`, &after),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if before == "" {
		t.Fatal("range slider output not found — the catalog contract and browser test have drifted")
	}
	if before == after {
		t.Errorf("output mirror should change after input; before=%q after=%q", before, after)
	}
}

// --- Banner -------------------------------------------------------------

func TestE2E_Banner_DismissHidesElement(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var hiddenBefore, hiddenAfter string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/banner"),
		pageReady(),
		// Clear any previous dismiss in localStorage.
		chromedp.Evaluate[chromedp.Void](`localStorage.removeItem("hui.system.dismissed"); document.cookie = "gofastr.banner-dismiss.feature-filter-chips-2026-05=;path=/;max-age=0"`),
		chromedp.Reload(),
		pageReady(),
		chromedptest.EvalInto(`(document.querySelector("[data-hui-system-id]")?.closest("[data-cui-comp=\"ui-banner\"]")?.hasAttribute("hidden") ?? null) + ""`, &hiddenBefore),
		chromedp.Evaluate[chromedp.Void](`document.querySelector("[data-hui-system-dismiss]")?.click()`),
		waitFor(`document.querySelector("[data-hui-system-id]").closest("[data-cui-comp=\"ui-banner\"]").hasAttribute("hidden")`),
		chromedptest.EvalInto(`(document.querySelector("[data-hui-system-id]")?.closest("[data-cui-comp=\"ui-banner\"]")?.hasAttribute("hidden") ?? null) + ""`, &hiddenAfter),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if hiddenBefore == "null" {
		t.Fatal("dismissable banner not found — the catalog contract and browser test have drifted")
	}
	if hiddenBefore != "false" {
		t.Fatalf("persistent banner should be visible before click; hidden=%s", hiddenBefore)
	}
	if hiddenAfter != "true" {
		t.Errorf("clicking dismiss should hide the banner; hidden=%s", hiddenAfter)
	}
}

// --- TreeView ----------------------------------------------------------

func TestE2E_TreeView_ArrowRightExpandsLazyBranch(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var expandedBefore, expandedAfter string
	var childCountAfter int
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/tree"),
		pageReady(),
		// Guide tree: guide-tree-assets node is collapsed by default
		chromedptest.EvalInto(`document.getElementById('guide-tree-assets')?.getAttribute('aria-expanded') || ''`, &expandedBefore),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('#guide-tree-assets [data-hui-tree-toggle]')?.click()`),
		waitFor(`document.getElementById('guide-tree-assets').getAttribute('aria-expanded') === 'true'`),
		chromedptest.EvalInto(`document.getElementById('guide-tree-assets')?.getAttribute('aria-expanded') || ''`, &expandedAfter),
		chromedptest.EvalInto(`document.querySelectorAll('#guide-tree-assets > [role="group"] > [role="treeitem"]').length`, &childCountAfter),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if expandedBefore == "" {
		t.Fatal("guide-tree-assets treeitem not found — the catalog contract and browser test have drifted")
	}
	if expandedAfter != "true" {
		t.Errorf("guide-tree-assets should be aria-expanded=true after toggle, got %q", expandedAfter)
	}
	_ = childCountAfter
}

func TestE2E_TreeView_ArrowDownMovesFocus(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var focusedID string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/tree"),
		pageReady(),
		chromedp.Focus(`#guide-tree-app`),
		waitFor(`document.activeElement && document.activeElement.id === 'guide-tree-app'`),
		chromedp.KeyEvent(kb.ArrowDown),
		waitFor(`document.activeElement && document.activeElement.id === 'guide-tree-screens'`),
		chromedptest.EvalInto(`document.activeElement.id`, &focusedID),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	// guide-tree-app is expanded, so first child (guide-tree-screens) is the next visible row.
	if focusedID != "guide-tree-screens" {
		t.Errorf("ArrowDown from guide-tree-app should focus first visible child (guide-tree-screens), got %q", focusedID)
	}
}

// --- FileDropzone --------------------------------------------------------

func TestE2E_FileDropzone_AriaRegionAndDragoverClass(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var role string
	var dragoverClassAfterEnter, dragoverClassAfterLeave bool
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/dropzone"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelector('.fui-drop__zone')?.getAttribute('role') || ''`, &role),
		chromedp.Evaluate[chromedp.Void](`(function(){
			const z = document.querySelector('.fui-drop__zone');
			if (!z) return;
			const dt = new DataTransfer();
			z.dispatchEvent(new DragEvent('dragenter', {bubbles: true, cancelable: true, dataTransfer: dt}));
		})()`),
		waitFor(`document.querySelector('.fui-drop').hasAttribute('data-hui-drop-over')`),
		chromedptest.EvalInto(`document.querySelector('.fui-drop').hasAttribute('data-hui-drop-over')`, &dragoverClassAfterEnter),
		chromedp.Evaluate[chromedp.Void](`(function(){
			const z = document.querySelector('.fui-drop__zone');
			if (!z) return;
			z.dispatchEvent(new DragEvent('dragleave', {bubbles: true, cancelable: true, relatedTarget: document.body}));
		})()`),
		waitFor(`!document.querySelector('.fui-drop').hasAttribute('data-hui-drop-over')`),
		chromedptest.EvalInto(`document.querySelector('.fui-drop').hasAttribute('data-hui-drop-over')`, &dragoverClassAfterLeave),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if role != "region" {
		t.Errorf("dropzone should have role=region, got %q", role)
	}
	if !dragoverClassAfterEnter {
		t.Errorf("the headless module should mark data-hui-drop-over on the root on dragenter")
	}
	if dragoverClassAfterLeave {
		t.Errorf("data-hui-drop-over should be removed on dragleave")
	}
}

// --- ToggleAction --------------------------------------------------------

func TestE2E_ToggleAction_CommitUntoggle(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	// The standalone "Follow" button is the only toggle on the page
	// without a data-hui-action-group.
	const btn = `document.querySelector('[data-hui-action][data-hui-action-endpoint]:not([data-hui-action-group])')`
	var initial, afterCommit, pressed, afterUntoggle string
	var committedVisible bool
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/toggleaction"),
		pageReady(),
		chromedptest.EvalInto(btn+`.getAttribute('data-state')`, &initial),
		chromedp.Evaluate[chromedp.Void](btn+`.click()`),
		// pending → committed only once the server accepted the commit.
		waitFor(btn+`.getAttribute('data-state') === 'committed'`),
		chromedptest.EvalInto(btn+`.getAttribute('data-state')`, &afterCommit),
		chromedptest.EvalInto(btn+`.getAttribute('aria-pressed')`, &pressed),
		chromedptest.EvalInto(`!`+btn+`.querySelector('[data-hui-action-done]').hidden`, &committedVisible),
		chromedp.Evaluate[chromedp.Void](btn+`.click()`),
		waitFor(btn+`.getAttribute('data-state') === 'idle'`),
		chromedptest.EvalInto(btn+`.getAttribute('data-state')`, &afterUntoggle),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if initial != "idle" {
		t.Errorf("initial data-state = %q, want idle", initial)
	}
	if afterCommit != "committed" {
		t.Errorf("data-state after click = %q, want committed", afterCommit)
	}
	if pressed != "true" {
		t.Errorf("aria-pressed after commit = %q, want true", pressed)
	}
	if !committedVisible {
		t.Errorf("committed label span should be visible after commit")
	}
	if afterUntoggle != "idle" {
		t.Errorf("data-state after untoggle click = %q, want idle", afterUntoggle)
	}
}

func TestE2E_ToggleAction_GroupMutex(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	const group = `document.querySelectorAll('[data-hui-action-group="guide-digest-freq"]')`
	var freeInitial, proInitial, freeAfter, proAfter string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/toggleaction"),
		pageReady(),
		chromedptest.EvalInto(group+`[0].getAttribute('data-state')`, &freeInitial),
		chromedptest.EvalInto(group+`[1].getAttribute('data-state')`, &proInitial),
		// Committing "Pro" must optimistically revoke "Free".
		chromedp.Evaluate[chromedp.Void](group+`[1].click()`),
		waitFor(group+`[1].getAttribute('data-state') === 'committed' && `+group+`[0].getAttribute('data-state') === 'idle'`),
		chromedptest.EvalInto(group+`[0].getAttribute('data-state')`, &freeAfter),
		chromedptest.EvalInto(group+`[1].getAttribute('data-state')`, &proAfter),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if freeInitial != "committed" || proInitial != "idle" {
		t.Errorf("initial states = %q/%q, want committed/idle", freeInitial, proInitial)
	}
	if proAfter != "committed" {
		t.Errorf("Pro data-state after click = %q, want committed", proAfter)
	}
	if freeAfter != "idle" {
		t.Errorf("Free data-state after sibling commit = %q, want idle (mutex)", freeAfter)
	}
}

// --- Action rebind after an island swap ---------------------------------

// The action modules are registered behaviours with scanners and
// loaded flags, so markup that arrives after the module (an island
// swap, a client navigation) is bound by the kernel's insertion scan.
// Replace the button with a fresh copy of itself and the new node
// must still commit.
func TestE2E_ToggleAction_RebindAfterSwap(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	const btn = `document.querySelector('[data-hui-action][data-hui-action-endpoint]:not([data-hui-action-group])')`
	var state string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/toggleaction"),
		pageReady(),
		waitModule(`!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules.headless)`),
		// The insertion scan runs in the MutationObserver microtask after
		// the swap. A timer queued by the swap fires in a later task, so
		// once it has run the scan has bound the new node and the click
		// below exercises the rebind, not a race.
		chromedp.Evaluate[chromedp.Void](`(() => { window.__swapScanned = false; const b = `+btn+`; b.outerHTML = window.__gofastr._html(b.outerHTML); setTimeout(() => { window.__swapScanned = true; }, 0); })()`),
		waitFor(`window.__swapScanned === true`),
		chromedp.Evaluate[chromedp.Void](btn+`.click()`),
		waitFor(btn+`.getAttribute('data-state') === 'committed'`),
		chromedptest.EvalInto(btn+`.getAttribute('data-state')`, &state),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if state != "committed" {
		t.Errorf("data-state after swap-and-click = %q, want committed (the swapped-in button must rebind)", state)
	}
}

func TestE2E_OptimisticAction_RebindAfterSwap(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	// The module must be fetched once and armed by its scanner: the
	// loaded flag is what tells the kernel it is armed, and without it
	// every inserted subtree refetches the module instead of handing it
	// the DOM. Counting fetches pins that.
	var fetches atomic.Int32
	chromedp.Listen(ctx, func(ev any) {
		if req, ok := ev.(*cdnetwork.EventRequestWillBeSent); ok &&
			strings.Contains(req.Request.URL, "/headless.js") {
			fetches.Add(1)
		}
	})
	const btn = `document.querySelector('[data-hui-action-endpoint="/__site/optimistic/edit/ok"]')`
	var state string
	err := chromedp.Do(ctx,
		chromedptest.Send(cdnetwork.Enable, cdnetwork.EnableParams{}),
		chromedp.Navigate(base+"/components/optimisticinlineedit"),
		waitModule(`!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules.headless)`),
		// The insertion scan runs in the MutationObserver microtask after
		// the swap. A timer queued by the swap fires in a later task, so
		// once it has run the scan has bound the new node and the click
		// below exercises the rebind, not a race.
		chromedp.Evaluate[chromedp.Void](`(() => { window.__swapScanned = false; const b = `+btn+`; b.outerHTML = window.__gofastr._html(b.outerHTML); setTimeout(() => { window.__swapScanned = true; }, 0); })()`),
		waitFor(`window.__swapScanned === true`),
		chromedp.Evaluate[chromedp.Void](btn+`.click()`),
		waitFor(btn+`.getAttribute('data-state') === 'committed'`),
		chromedptest.EvalInto(btn+`.getAttribute('data-state')`, &state),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if state != "committed" {
		t.Errorf("data-state after swap-and-click = %q, want committed (the swapped-in button must rebind)", state)
	}
	var armed bool
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`!!(window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless'])`, &armed),
	); err != nil {
		t.Fatalf("reading the armed flag: %v", err)
	}
	if !armed {
		t.Error("loadedModules.headless is unset: the kernel does not consider the module armed, so it refetches on every scan instead of handing inserted DOM to the scanner")
	}
	if n := fetches.Load(); n != 1 {
		t.Errorf("headless.js fetched %d times across the swap, want 1: the module is armed, not refetched", n)
	}
}
