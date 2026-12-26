package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// =============================================================================
// Form module E2E tests, retargeted from /components/forms to per-page routes
// =============================================================================
//
// The original tests targeted the website's combined /components/forms page.
// The site has NO combined forms page, each component lives at its own
// /components/<slug> URL. Tests are retargeted below; several are dropped.
//
// DROPPED sub-tests (no equivalent in site):
//   - TestE2E_ConditionalField_TogglesVisibility
//     /components/conditionalfield is a "Note" page (not live, no radio toggle).
//   - TestE2E_StepWizard_Renders (from combined page)
//     The site's /components/stepwizard page has a static demo (Action="#"), no
//     real POST endpoint, so button/back state can't be relied on for the same
//     interactive assertions. Wizard behavior is fully covered by
//     e2e_wizard_followon_test.go against the real /forms/wizard endpoint.
//   - TestE2E_FormRepeater_* (all repeater island tests)
//     /components/formrepeater is a "Note" page, no live island is wired. All
//     add/remove/value-preservation tests require a running RPC island.
//   - TestE2E_ValidationRoundTrip_ShowsErrors
//     Required a pre-submitted validation state from the combined page.
//   - TestE2E_FormErrorCallout_Renders
//     Required the combined page's danger-callout block.
//   - TestE2E_FormsPage_AllFormsHaveMethod
//   - TestE2E_Select_RendersWithOptions
//   - TestE2E_FormsPage_LabelsMatchInputs
//   - TestE2E_FormsPage_LoadsQuickly
//     All targeted /components/forms directly; no site equivalent.
//   - TestE2E_FormRepeater_RemoveSingleIsDisabled
//   - TestE2E_FormRepeater_RemoveFirstFromThree
//     Both required live repeater island.

// ─── PasswordInput ──────────────────────────────────────────────────
// Retargeted to /components/passwordinput.

func TestE2E_PasswordInput_RendersAndToggles(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	var raw string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/passwordinput"),
		pageReady(),
		chromedptest.EvalInto(`JSON.stringify((() => {
			var shell = document.querySelector('[data-hui-affix]');
			if (!shell) return {type:'',label:'',btnText:''};
			var input = shell.querySelector('[data-hui-affix-input]');
			var btn = shell.querySelector('[data-hui-reveal]');
			return {
				type: input ? input.type : '',
				label: btn ? btn.getAttribute('aria-label') : '',
				btnText: btn ? btn.textContent : ''
			};
		})())`, &raw),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	var result struct {
		Type    string `json:"type"`
		Label   string `json:"label"`
		BtnText string `json:"btnText"`
	}
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatalf("json: %v", err)
	}
	if result.Type != "password" {
		t.Errorf("expected initial type=password, got %q", result.Type)
	}
	if !strings.Contains(strings.ToLower(result.Label), "show") {
		t.Errorf("expected aria-label containing 'show', got %q", result.Label)
	}
	// The reveal button's visible word comes from Strings (RevealShow).
	if strings.TrimSpace(result.BtnText) == "" {
		t.Errorf("reveal button has no visible word: %q", result.BtnText)
	}

	// Click the reveal button: the headless module retypes the input and
	// swaps both visible text and aria-label to Hide / Hide password (no aria-pressed).
	var afterLabel, afterText string
	var hasPressed bool
	err = chromedp.Do(ctx,
		chromedptest.EvalInto(`(() => {
			var btn = document.querySelector('[data-hui-reveal]');
			if (btn) btn.click();
			var input = document.querySelector('[data-hui-affix-input]');
			return input ? input.type : '';
		})()`, &result.Type),
		chromedptest.EvalInto(`(() => {
			var btn = document.querySelector('[data-hui-reveal]');
			return btn ? btn.getAttribute('aria-label') : '';
		})()`, &afterLabel),
		chromedptest.EvalInto(`(() => {
			var btn = document.querySelector('[data-hui-reveal]');
			return btn ? btn.textContent : '';
		})()`, &afterText),
		chromedptest.EvalInto(`(() => {
			var btn = document.querySelector('[data-hui-reveal]');
			return !!(btn && btn.hasAttribute('aria-pressed'));
		})()`, &hasPressed),
	)
	if err != nil {
		t.Fatalf("chromedp reveal click: %v", err)
	}
	if result.Type != "text" {
		t.Errorf("expected type=text after reveal, got %q", result.Type)
	}
	if hasPressed {
		t.Errorf("expected no aria-pressed on Show/Hide action button")
	}
	if !strings.Contains(strings.ToLower(afterLabel), "hide") {
		t.Errorf("expected aria-label containing 'hide' after reveal, got %q", afterLabel)
	}
	if strings.TrimSpace(afterText) != "Hide" {
		t.Errorf("expected visible word Hide after reveal, got %q", afterText)
	}
}

// ─── SearchInput ────────────────────────────────────────────────────
// Retargeted to /components/searchinput.

func TestE2E_SearchInput_ClearButton(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	var value string
	var clearHidden bool
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/searchinput"),
		pageReady(),
		// Type into the search input.
		chromedptest.EvalInto(`(() => {
			var input = document.querySelector('[data-cui-comp="ui-search-input"] input');
			if (!input) return '';
			input.value = 'hello';
			input.dispatchEvent(new Event('input', {bubbles: true}));
			return input.value;
		})()`, &value),
		// Check clear button is visible.
		chromedptest.EvalInto(`(() => {
			var btn = document.querySelector('[data-cui-comp="ui-search-input"] .fui-search__clear');
			return btn ? btn.hasAttribute('hidden') : true;
		})()`, &clearHidden),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if value != "hello" {
		t.Errorf("expected search value 'hello', got %q", value)
	}
	if clearHidden {
		t.Error("clear button should be visible when input has value")
	}

	// Click clear.
	err = chromedp.Do(ctx,
		chromedptest.EvalInto(`(() => {
			var btn = document.querySelector('[data-cui-comp="ui-search-input"] .fui-search__clear');
			if (btn) btn.click();
			var input = document.querySelector('[data-cui-comp="ui-search-input"] input');
			return input ? input.value : '';
		})()`, &value),
	)
	if err != nil {
		t.Fatalf("chromedp clear click: %v", err)
	}
	if value != "" {
		t.Errorf("expected empty value after clear, got %q", value)
	}
}

// ─── InputGroup ─────────────────────────────────────────────────────
// Retargeted to /components/inputgroup.
// The site demo: Prepend="$", input, Append="USD".

func TestE2E_InputGroup_Renders(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	var hasPrepend, hasAppend bool
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/inputgroup"),
		pageReady(),
		chromedptest.EvalInto(`!!document.querySelector('[data-cui-comp="ui-input-group"] .fui-input-group__prepend')`, &hasPrepend),
		chromedptest.EvalInto(`!!document.querySelector('[data-cui-comp="ui-input-group"] .fui-input-group__append')`, &hasAppend),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !hasPrepend {
		t.Error("expected prepend element in input group")
	}
	if !hasAppend {
		t.Error("expected append element in input group")
	}
}

// ─── ValidationSummary ──────────────────────────────────────────────
// Retargeted to /components/validationsummary.
// Site demo has 2 errors: email + password. FieldOrder: ["email","password"].

func TestE2E_ValidationSummary_RendersLinks(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	var raw string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/validationsummary"),
		pageReady(),
		chromedptest.EvalInto(`JSON.stringify((() => {
			var summaries = document.querySelectorAll('[data-cui-comp="ui-validation-summary"]:not([hidden])');
			if (summaries.length === 0) return {links:0, anchor:false, minHeight:0};
			var last = summaries[summaries.length - 1];
			var links = last.querySelectorAll('a[href^="#"]');
			return {
				links: links.length,
				anchor: links.length > 0 && links[0].getAttribute('href').startsWith('#'),
				minHeight: Math.min(...Array.from(links, a => a.getBoundingClientRect().height))
			};
		})())`, &raw),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	var result struct {
		Links     int     `json:"links"`
		Anchor    bool    `json:"anchor"`
		MinHeight float64 `json:"minHeight"`
	}
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatalf("json: %v", err)
	}
	// Site demo has 2 errors (email + password).
	if result.Links < 2 {
		t.Errorf("expected at least 2 validation summary links, got %d", result.Links)
	}
	if !result.Anchor {
		t.Error("expected anchor links in validation summary")
	}
	if result.MinHeight < 24 {
		t.Errorf("validation summary link height = %.1fpx, want >= 24px", result.MinHeight)
	}
}

// TestE2EFieldOrderAndTitle verifies deterministic order + custom-title
// features. The site demo uses FieldOrder=["email","password"] with no
// custom Title (so the default title text is shown). Anchors are "#email"
// and "#password" (not "#val-*", that was the website's demo).
//
// Softened from website: we only assert field order is deterministic and
// anchors start with "#"; we do NOT assert a custom title (site uses default).
func TestE2EFieldOrderAndTitle(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	var raw string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/validationsummary"),
		pageReady(),
		chromedptest.EvalInto(`JSON.stringify((() => {
			var sums = document.querySelectorAll('[data-cui-comp="ui-validation-summary"]:not([hidden])');
			if (sums.length === 0) return {found: false};
			var last = sums[sums.length - 1];
			var links = Array.from(last.querySelectorAll('a[href^="#"]'));
			return {
				found: true,
				titleText: (last.querySelector('.fui-validation-summary__title') || {}).textContent || '',
				hrefs: links.map(a => a.getAttribute('href')),
			};
		})())`, &raw),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	var result struct {
		Found     bool     `json:"found"`
		TitleText string   `json:"titleText"`
		Hrefs     []string `json:"hrefs"`
	}
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatalf("json: %v", err)
	}
	if !result.Found {
		t.Fatal("no ui-validation-summary on /components/validationsummary")
	}
	if len(result.Hrefs) < 2 {
		t.Fatalf("expected ≥2 anchor links, got %v", result.Hrefs)
	}
	// Field order must be deterministic: title before budget.
	// The guide renders FieldOrder: ["guide-title", "guide-budget"].
	titleIdx, budgetIdx := -1, -1
	for i, h := range result.Hrefs {
		if strings.Contains(h, "title") {
			titleIdx = i
		}
		if strings.Contains(h, "budget") {
			budgetIdx = i
		}
	}
	if titleIdx < 0 {
		t.Errorf("no title anchor found in hrefs %v", result.Hrefs)
	}
	if budgetIdx < 0 {
		t.Errorf("no budget anchor found in hrefs %v", result.Hrefs)
	}
	if titleIdx >= 0 && budgetIdx >= 0 && titleIdx > budgetIdx {
		t.Errorf("FieldOrder violated: title (%d) should come before budget (%d), hrefs=%v",
			titleIdx, budgetIdx, result.Hrefs)
	}
}

// ─── Checkbox/Radio Primitives ──────────────────────────────────────
// Retargeted to /components/checkbox and /components/radio individually.

func TestE2E_CheckboxRadio_PrimitivesPresent(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	// Check /components/checkbox has a checkbox input.
	var checkboxCount int
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/checkbox"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelectorAll('input[type="checkbox"]').length`, &checkboxCount),
	); err != nil {
		t.Fatalf("chromedp checkbox: %v", err)
	}
	if checkboxCount < 1 {
		t.Error("expected at least one checkbox on /components/checkbox")
	}

	// Check /components/radio has radio inputs.
	var radioCount int
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/radio"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelectorAll('input[type="radio"]').length`, &radioCount),
	); err != nil {
		t.Fatalf("chromedp radio: %v", err)
	}
	if radioCount < 1 {
		t.Error("expected at least one radio on /components/radio")
	}
}

// ─── Page Load Timing ──────────────────────────────────────────────
// Retargeted to /components/passwordinput as a representative form component.

func TestE2E_FormsPage_LoadsQuickly(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	start := time.Now()
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/passwordinput"),
		pageReady(),
	)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if elapsed > 5*time.Second {
		t.Errorf("page took %v to load (expected <5s)", elapsed)
	}
}
