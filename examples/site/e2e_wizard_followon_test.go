package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	cdnetwork "github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

// =============================================================================
// Wizard, SearchInput-clear-on-Esc, Repeater MaxItems hardening tests
// =============================================================================
//
// These exercise interactive behaviour that pure SSR tests can't observe:
//   - StepWizard full flow (Next → step 2 → step 3 → Submit → server payload)
//   - Back preserves previously entered values (server-side accumulation)
//   - Final-step Submit can't push past N (no overflow)
//   - SearchInput clears its value on Escape
//   - FormRepeater Add button is disabled at MaxItems
//
// The wizard demo lives at /forms/wizard (wizardDemoPath). With the
// runtime each step is an island RPC that swaps the wizard region; the
// handler accumulates values via hidden fields and re-renders. On final
// Submit the region shows the confirmation (#wd-done) listing what the
// server received, which is what these tests read.

// ─── Wizard: happy-path full flow ──────────────────────────────────

func TestE2E_Wizard_HappyPath(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	var raw string
	err := chromedp.Do(ctx,
		// Navigate to /forms/wizard (site route).
		chromedp.Navigate(base+"/forms/wizard"),
		chromedp.WaitVisible(chromedp.CSS(`#wd-name`)),
		pageReady(),
		// A marker on window survives an island swap and dies with a
		// document load, so it proves every step stayed on this page.
		chromedptest.EvalInto(`window.__wdSamePage = true`, new(bool)),
		// Step 1: fill name + email then Continue.
		chromedp.SetValue(chromedp.CSS(`#wd-name`), "Ada Lovelace"),
		chromedp.SetValue(chromedp.CSS(`#wd-email`), "ada@example.com"),
		chromedp.Click(chromedp.CSS(`button[name="wizard_action"][value="next"]:not([hidden])`)),
		chromedp.WaitVisible(chromedp.CSS(`input[name="wd-theme"]`)),
		// Step 2 visible: assert the step heading, indicator state.
		chromedptest.EvalInto(`JSON.stringify((() => {
			var heading = document.querySelector('.fui-step-wizard__heading');
			var dots = document.querySelectorAll('.fui-step-wizard__step-dot');
			return {
				heading: heading ? heading.textContent.trim() : '',
				step0: dots[0] ? dots[0].getAttribute('data-state') : '',
				step1: dots[1] ? dots[1].getAttribute('data-state') : '',
			};
		})())`, &raw),
	)
	if err != nil {
		t.Fatalf("chromedp step 1→2: %v", err)
	}
	var s2 struct {
		Heading string
		Step0   string
		Step1   string
	}
	if err := json.Unmarshal([]byte(raw), &s2); err != nil {
		t.Fatalf("json: %v", err)
	}
	if !strings.Contains(s2.Heading, "Preferences") {
		t.Errorf("expected step 2 heading 'Preferences', got %q", s2.Heading)
	}
	if s2.Step0 != "done" {
		t.Errorf("step 0 should be completed, got attrs %q", s2.Step0)
	}
	if s2.Step1 != "current" {
		t.Errorf("step 1 should be current, got attrs %q", s2.Step1)
	}

	// Step 2: fill theme then Continue.
	err = chromedp.Do(ctx,
		chromedptest.EvalInto(`(() => {
			var r = document.querySelector('input[name="wd-theme"][value="dark"]');
			if (r) r.checked = true;
			return true;
		})()`, new(bool)),
		chromedp.Click(chromedp.CSS(`button[name="wizard_action"][value="next"]:not([hidden])`)),
		chromedp.WaitVisible(chromedp.CSS(`#wd-comments`)),
		// Step 3: assert heading + Submit visible (no Continue).
		chromedptest.EvalInto(`JSON.stringify((() => {
			var heading = document.querySelector('.fui-step-wizard__heading');
			var btns = document.querySelectorAll('button[name="wizard_action"]');
			var labels = Array.from(btns).map(b => b.textContent.trim());
			return {
				heading: heading ? heading.textContent.trim() : '',
				labels: labels,
			};
		})())`, &raw),
	)
	if err != nil {
		t.Fatalf("chromedp step 2→3: %v", err)
	}
	var s3 struct {
		Heading string
		Labels  []string
	}
	if err := json.Unmarshal([]byte(raw), &s3); err != nil {
		t.Fatalf("json: %v", err)
	}
	if !strings.Contains(s3.Heading, "Review") {
		t.Errorf("expected step 3 heading 'Review', got %q", s3.Heading)
	}
	if !containsAny(s3.Labels, "Submit") {
		t.Errorf("expected Submit button on final step, got labels %v", s3.Labels)
	}

	// Final: fill comments, Submit.
	err = chromedp.Do(ctx,
		chromedp.SetValue(chromedp.CSS(`#wd-comments`), "Looks good!"),
		chromedp.Click(chromedp.CSS(`button[name="wizard_action"][value="next"]:not([hidden])`)),
		chromedp.WaitVisible(chromedp.CSS(`#wd-done`)),
		chromedptest.EvalInto(wizardConfirmationJS, &raw),
	)
	if err != nil {
		t.Fatalf("chromedp submit: %v", err)
	}
	var got struct {
		SamePage bool
		Location string
		Values   map[string]string
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("json: %v", err)
	}
	if !got.SamePage {
		t.Error("a step reloaded the document; with the runtime each step must be an island swap")
	}
	if got.Location != base+wizardDemoPath {
		t.Errorf("the address moved to %q; the steps must not put values in the URL", got.Location)
	}
	want := map[string]string{"Full name": "Ada Lovelace", "Email": "ada@example.com", "Theme": "dark", "Comments": "Looks good!"}
	for label, v := range want {
		if got.Values[label] != v {
			t.Errorf("confirmation %s: want %q, got %q (all: %v)", label, v, got.Values[label], got.Values)
		}
	}
}

// wizardConfirmationJS reads the confirmation's label/value pairs, the
// address, and the same-page marker the happy path sets.
const wizardConfirmationJS = `JSON.stringify((() => {
	var values = {};
	document.querySelectorAll('#wd-done dt').forEach(dt => {
		var dd = dt.nextElementSibling;
		values[dt.textContent.trim()] = dd ? dd.textContent.trim() : '';
	});
	return {samePage: window.__wdSamePage === true, location: location.href, values: values};
})())`

// ─── Wizard: the whole flow without script ─────────────────────────
// With the runtime blocked, each step is a native POST the handler
// answers with the whole page from the host's document pipeline. The
// address stays /forms/wizard: no value rides in a URL.
func TestE2E_Wizard_NoScriptFlow(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := freshSiteBrowserCtx(t)

	var raw, afterEmpty string
	var emptySummary bool
	err := chromedp.Do(ctx,
		chromedptest.Send(cdnetwork.Enable, cdnetwork.EnableParams{}),
		chromedptest.Send(cdnetwork.SetBlockedURLs, cdnetwork.SetBlockedURLsParams{URLPatterns: []*cdnetwork.BlockPattern{
			{URLPattern: "*://*:*/*runtime.js*", Block: true},
			{URLPattern: "*://*:*/*__gofastr/runtime/*", Block: true},
		}}),
		chromedp.Navigate(base+wizardDemoPath),
		chromedp.WaitVisible(chromedp.CSS(`#wd-name`)),
		// An empty Continue comes back as step one with the summary.
		chromedp.Click(chromedp.CSS(`button[name="wizard_action"][value="next"]:not([hidden])`)),
		chromedp.WaitVisible(chromedp.ID(`wd-form-errors`)),
		chromedptest.Into(&afterEmpty, chromedp.Location()),
		chromedptest.EvalInto(`!!document.getElementById('wd-form-errors')`, &emptySummary),
		chromedp.SetValue(chromedp.CSS(`#wd-name`), "Grace Hopper"),
		chromedp.SetValue(chromedp.CSS(`#wd-email`), "grace@example.com"),
		chromedp.Click(chromedp.CSS(`button[name="wizard_action"][value="next"]:not([hidden])`)),
		chromedp.WaitVisible(chromedp.CSS(`input[name="wd-theme"][value="light"]`)),
		chromedp.Click(chromedp.CSS(`input[name="wd-theme"][value="light"]`)),
		chromedp.Click(chromedp.CSS(`button[name="wizard_action"][value="next"]:not([hidden])`)),
		chromedp.WaitVisible(chromedp.CSS(`#wd-comments`)),
		chromedp.SetValue(chromedp.CSS(`#wd-comments`), "No script"),
		chromedp.Click(chromedp.CSS(`button[name="wizard_action"][value="next"]:not([hidden])`)),
		chromedp.WaitVisible(chromedp.CSS(`#wd-done`)),
		chromedptest.EvalInto(wizardConfirmationJS, &raw),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !emptySummary {
		t.Error("no-script empty submit: the error summary never rendered")
	}
	var got struct {
		Location string
		Values   map[string]string
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("json: %v", err)
	}
	for _, loc := range []string{afterEmpty, got.Location} {
		if loc != base+wizardDemoPath {
			t.Errorf("no-script submit landed on %q, want %s with no query", loc, base+wizardDemoPath)
		}
	}
	want := map[string]string{"Full name": "Grace Hopper", "Email": "grace@example.com", "Theme": "light", "Comments": "No script"}
	for label, v := range want {
		if got.Values[label] != v {
			t.Errorf("no-script confirmation %s: want %q, got %q (all: %v)", label, v, got.Values[label], got.Values)
		}
	}
}

// ─── Wizard: an empty step-one submit is refused ───────────────────
// The form is novalidate (the server owns validation), so the browser
// would happily advance an empty step: the handler has to refuse it,
// re-render step one with the messages, and record nothing.
func TestE2E_Wizard_EmptySubmitStaysOnStepOne(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	var raw string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/forms/wizard"),
		pageReady(),
		// Continue with BOTH required fields empty (Click, not Submit:
		// chromedp.Submit does not fire the submit event).
		chromedp.Click(chromedp.CSS(`button[name="wizard_action"][value="next"]:not([hidden])`)),
	)
	if err != nil {
		t.Fatalf("chromedp empty submit: %v", err)
	}

	// With the runtime the click is an island swap; waitFor polls until
	// the failed step's summary arrives.
	if err := chromedp.Do(ctx, waitFor(
		`document.readyState === 'complete' && document.getElementById('wd-form-errors') !== null`,
	)); err != nil {
		t.Fatalf("the failed step's summary never rendered after the empty submit: %v", err)
	}

	err = chromedp.Do(ctx,
		chromedptest.EvalInto(`JSON.stringify((() => {
			var heading = document.querySelector('.fui-step-wizard__heading');
			var summary = document.querySelector('[data-hui-form-errors] [role="alert"], #wd-form-errors');
			var nameErr = document.getElementById('wd-name-error');
			var emailErr = document.getElementById('wd-email-error');
			return {
				heading: heading ? heading.textContent.trim() : '',
				summary: summary ? summary.textContent.trim() : '',
				nameErr: nameErr ? nameErr.textContent.trim() : '',
				emailErr: emailErr ? emailErr.textContent.trim() : '',
				// The VALUE, not its presence: aria-invalid="false" is a
				// non-empty string, so a control reporting no error to
				// assistive technology would satisfy a presence check.
				nameInvalid: (document.getElementById('wd-name') || {getAttribute: () => null}).getAttribute('aria-invalid') === 'true',
			};
		})())`, &raw),
	)
	if err != nil {
		t.Fatalf("chromedp probe of the failed step: %v", err)
	}
	var got struct {
		Heading     string
		Summary     string
		NameErr     string
		EmailErr    string
		NameInvalid bool
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("json: %v", err)
	}
	if !strings.Contains(got.Heading, "Personal info") {
		t.Errorf("an empty submit left step one (heading %q)", got.Heading)
	}
	if !strings.Contains(got.Summary, "Please fix") {
		t.Errorf("the validation summary is missing (summary %q)", got.Summary)
	}
	if !strings.Contains(got.NameErr, "full name is required") {
		t.Errorf("the name message is missing (nameErr %q)", got.NameErr)
	}
	if !strings.Contains(got.EmailErr, "email is required") {
		t.Errorf("the email message is missing (emailErr %q)", got.EmailErr)
	}
	if !got.NameInvalid {
		t.Error("the name control is not marked aria-invalid after the failed submit")
	}
	var confirmed bool
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`!!document.getElementById('wd-done')`, &confirmed)); err != nil {
		t.Fatalf("chromedp probe of the confirmation: %v", err)
	}
	if confirmed {
		t.Error("an empty submit reached the confirmation")
	}
}

// ─── Wizard: Back preserves values ──────────────────────────────────

func TestE2E_Wizard_BackPreservesState(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	var raw string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/forms/wizard"),
		pageReady(),
		// Step 1 → 2
		chromedp.SetValue(chromedp.CSS(`#wd-name`), "Grace"),
		chromedp.SetValue(chromedp.CSS(`#wd-email`), "grace@example.com"),
		chromedp.Click(chromedp.CSS(`button[name="wizard_action"][value="next"]:not([hidden])`)),
		waitFor(`document.querySelector('input[type="hidden"][name="_step"]')?.value === '1'`),
		pageReady(),
		// Step 2 → 3 (pick light)
		chromedptest.EvalInto(`(() => {
			var r = document.querySelector('input[name="wd-theme"][value="light"]');
			if (r) r.checked = true;
			return true;
		})()`, new(bool)),
		chromedp.Click(chromedp.CSS(`button[name="wizard_action"][value="next"]:not([hidden])`)),
		waitFor(`document.querySelector('input[type="hidden"][name="_step"]')?.value === '2'`),
		pageReady(),
		// Step 3 → Back to step 2
		chromedp.Click(chromedp.CSS(`button[name="wizard_action"][value="back"]:not([hidden])`)),
		waitFor(`document.querySelector('input[type="hidden"][name="_step"]')?.value === '1'`),
		pageReady(),
		// Step 2 must show the previously-checked radio.
		chromedptest.EvalInto(`JSON.stringify((() => {
			var checked = document.querySelector('input[name="wd-theme"]:checked');
			var heading = document.querySelector('.fui-step-wizard__heading');
			return {
				heading: heading ? heading.textContent.trim() : '',
				themeValue: checked ? checked.value : '',
			};
		})())`, &raw),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	var res struct {
		Heading    string
		ThemeValue string
	}
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		t.Fatalf("json: %v", err)
	}
	if !strings.Contains(res.Heading, "Preferences") {
		t.Errorf("expected to be back on step 2 (Preferences), got %q", res.Heading)
	}
	if res.ThemeValue != "light" {
		t.Errorf("expected wd-theme=light preserved on Back, got %q", res.ThemeValue)
	}
}

// ─── Wizard: final-step Submit doesn't overflow ────────────────────

func TestE2E_Wizard_FinalStepNoOverflow(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	// Drive to step 3, then simulate a stale POST with step=3 and wizard_action=next.
	// Step one is filled: the handler validates before advancing, so an
	// empty submit would (correctly) stay on step one.
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/forms/wizard"),
		pageReady(),
		chromedp.SetValue(chromedp.CSS(`#wd-name`), "Ada Lovelace"),
		chromedp.SetValue(chromedp.CSS(`#wd-email`), "ada@example.com"),
		chromedp.Click(chromedp.CSS(`button[name="wizard_action"][value="next"]:not([hidden])`)),
		waitFor(`document.querySelector('input[type="hidden"][name="_step"]')?.value === '1'`),
		pageReady(),
		chromedp.Click(chromedp.CSS(`button[name="wizard_action"][value="next"]:not([hidden])`)),
		waitFor(`document.querySelector('input[type="hidden"][name="_step"]')?.value === '2'`),
		pageReady(),
	)
	if err != nil {
		t.Fatalf("chromedp drive to step 3: %v", err)
	}

	// On step 3, query for buttons, confirm Submit is the active action.
	var raw string
	err = chromedp.Do(ctx,
		chromedptest.EvalInto(`JSON.stringify((() => {
			var dots = document.querySelectorAll('.fui-step-wizard__step-dot');
			var current = -1;
			dots.forEach((d, i) => { if (d.getAttribute('data-state') === 'current') current = i; });
			var hiddenStep = document.querySelector('input[type="hidden"][name="_step"]');
			return {
				dots: dots.length,
				current: current,
				hiddenStep: hiddenStep ? hiddenStep.value : '',
			};
		})())`, &raw),
	)
	if err != nil {
		t.Fatalf("chromedp probe: %v", err)
	}
	var probe struct {
		Dots       int
		Current    int
		HiddenStep string
	}
	if err := json.Unmarshal([]byte(raw), &probe); err != nil {
		t.Fatalf("json: %v", err)
	}
	if probe.Current != 2 || probe.Dots != 3 {
		t.Fatalf("expected on final step 2/3, got current=%d dots=%d", probe.Current, probe.Dots)
	}

	// Now click Submit and confirm the wizard either submits OR re-renders
	// at the final step, never advances to a non-existent step 4.
	err = chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`button[name="wizard_action"][value="next"]:not([hidden])`)),
		waitFor(`!!document.getElementById('wd-done')`),
		pageReady(),
		chromedptest.EvalInto(`JSON.stringify((() => {
			// After submit, either confirmation page or still wizard step 2.
			var confirm = document.getElementById('wd-done');
			var dots = document.querySelectorAll('.fui-step-wizard__step-dot');
			var current = -1;
			dots.forEach((d, i) => { if (d.getAttribute('data-state') === 'current') current = i; });
			return {
				confirm: !!confirm,
				dots: dots.length,
				current: current,
			};
		})())`, &raw),
	)
	if err != nil {
		t.Fatalf("chromedp submit click: %v", err)
	}
	var after struct {
		Confirm bool
		Dots    int
		Current int
	}
	if err := json.Unmarshal([]byte(raw), &after); err != nil {
		t.Fatalf("json: %v", err)
	}
	if !after.Confirm && after.Current > 2 {
		t.Errorf("Submit on final step pushed current past 2 (overflow): got current=%d, dots=%d, confirm=%v", after.Current, after.Dots, after.Confirm)
	}
	if !after.Confirm {
		t.Errorf("expected confirmation page after final Submit, got current=%d dots=%d", after.Current, after.Dots)
	}
}

// ─── PasswordInput toggle ──────────────────────────────────────────
// Retargeted to /components/passwordinput (individual site page).

func TestE2E_PasswordInputToggle(t *testing.T) {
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
			var btn = document.querySelector('[data-hui-reveal]');
			var input = document.querySelector('[data-hui-affix-input]');
			if (!btn || !input) return {ok: false};
			var initial = {type: input.type, text: btn.textContent, label: btn.getAttribute('aria-label'), pressed: btn.getAttribute('aria-pressed')};
			btn.click();
			var afterShow = {type: input.type, text: btn.textContent, label: btn.getAttribute('aria-label'), pressed: btn.getAttribute('aria-pressed')};
			btn.click();
			var afterHide = {type: input.type, text: btn.textContent, label: btn.getAttribute('aria-label'), pressed: btn.getAttribute('aria-pressed')};
			return {ok: true, initial: initial, afterShow: afterShow, afterHide: afterHide};
		})())`, &raw),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	var r struct {
		OK        bool
		Initial   struct{ Type, Text, Label, Pressed string }
		AfterShow struct{ Type, Text, Label, Pressed string }
		AfterHide struct{ Type, Text, Label, Pressed string }
	}
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		t.Fatalf("json: %v", err)
	}
	if !r.OK {
		t.Fatal("password input or toggle missing")
	}
	if r.Initial.Type != "password" || r.Initial.Text != "Show" || r.Initial.Label != "Show password" || r.Initial.Pressed != "" {
		t.Errorf("initial: want type=password Show/Show password (no aria-pressed), got %+v", r.Initial)
	}
	if r.AfterShow.Type != "text" || r.AfterShow.Text != "Hide" || r.AfterShow.Label != "Hide password" || r.AfterShow.Pressed != "" {
		t.Errorf("after show: want type=text Hide/Hide password (no aria-pressed), got %+v", r.AfterShow)
	}
	if r.AfterHide.Type != "password" || r.AfterHide.Text != "Show" || r.AfterHide.Label != "Show password" || r.AfterHide.Pressed != "" {
		t.Errorf("after hide: want type=password Show/Show password (no aria-pressed), got %+v", r.AfterHide)
	}
}

// ─── SearchInput: Escape clears value ──────────────────────────────
// Retargeted to /components/searchinput (individual site page).

func TestE2E_SearchInputClearOnEsc(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	var raw string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/searchinput"),
		pageReady(),
		// Type a value into the SearchInput.
		chromedptest.EvalInto(`(() => {
			var input = document.querySelector('[data-cui-comp="ui-search-input"] input');
			if (!input) return false;
			input.focus();
			input.value = 'pizza';
			input.dispatchEvent(new Event('input', {bubbles: true}));
			return true;
		})()`, new(bool)),
		// Now press Escape on the input via keyboard event.
		chromedptest.EvalInto(`(() => {
			var input = document.querySelector('[data-cui-comp="ui-search-input"] input');
			if (!input) return '';
			input.focus();
			var ev = new KeyboardEvent('keydown', {key: 'Escape', bubbles: true, cancelable: true});
			input.dispatchEvent(ev);
			return input.value;
		})()`, &raw),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if raw != "" {
		t.Errorf("expected SearchInput cleared on Escape, got %q", raw)
	}
}

// ─── Repeater MaxItems: Add button is disabled at 5 ────────────────
// The formrepeater catalog entry is a "Note" (not a live island) in site,
// this sub-test is dropped because the site's /components/formrepeater page
// does NOT wire up a live repeater with MaxItems. The full island behavior is
// tested via dedicated formrepeater tests in e2e_form_module_test.go once a
// per-page island is available.

// containsAny reports whether any element of haystack equals needle.
func containsAny(haystack []string, needle string) bool {
	return slices.Contains(haystack, needle)
}
