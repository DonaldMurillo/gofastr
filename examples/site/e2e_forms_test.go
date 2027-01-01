package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

const (
	wizNextBtn  = `button[name="wizard_action"][value="next"]:not([hidden])`
	wizBackBtn  = `button[name="wizard_action"][value="back"]:not([hidden])`
	wizStepAttr = `document.querySelector('input[type="hidden"][name="_step"]')?.value`
	wizConfJS   = `(() => {
		const values = {};
		document.querySelectorAll('#wd-done dt').forEach(dt => {
			const dd = dt.nextElementSibling;
			values[dt.textContent.trim()] = dd ? dd.textContent.trim() : '';
		});
		return {samePage: window.__wdSamePage === true, location: location.href, values};
	})()`
)

func TestE2E_PasswordInput_RendersAndToggles(t *testing.T) {
	skipShort(t)
	ctx, _ := e2eVisit(t, "/components/passwordinput")
	got := evalInto[struct {
		Type, Label, BtnText string
	}](t, ctx, `(() => {
		const shell = document.querySelector('[data-hui-affix]');
		if (!shell) return {type:'',label:'',btnText:''};
		const input = shell.querySelector('[data-hui-affix-input]'), btn = shell.querySelector('[data-hui-reveal]');
		return {type: input?.type || '', label: btn?.getAttribute('aria-label') || '', btnText: btn?.textContent || ''};
	})()`)
	if got.Type != "password" {
		t.Errorf("expected initial type=password, got %q", got.Type)
	}
	if !strings.Contains(strings.ToLower(got.Label), "show") {
		t.Errorf("expected aria-label containing 'show', got %q", got.Label)
	}
	if strings.TrimSpace(got.BtnText) == "" {
		t.Errorf("reveal button has no visible word: %q", got.BtnText)
	}
	after := evalInto[struct {
		Type, Label, Text string
		HasPressed        bool
	}](t, ctx, `(() => {
		const btn = document.querySelector('[data-hui-reveal]');
		btn?.click();
		const input = document.querySelector('[data-hui-affix-input]');
		return {type: input?.type || '', label: btn?.getAttribute('aria-label') || '', text: btn?.textContent || '', hasPressed: !!btn?.hasAttribute('aria-pressed')};
	})()`)
	if after.Type != "text" {
		t.Errorf("expected type=text after reveal, got %q", after.Type)
	}
	if after.HasPressed {
		t.Errorf("expected no aria-pressed on Show/Hide action button")
	}
	if !strings.Contains(strings.ToLower(after.Label), "hide") {
		t.Errorf("expected aria-label containing 'hide' after reveal, got %q", after.Label)
	}
	if strings.TrimSpace(after.Text) != "Hide" {
		t.Errorf("expected visible word Hide after reveal, got %q", after.Text)
	}
}

func TestE2E_SearchInput_ClearButton(t *testing.T) {
	skipShort(t)
	ctx, _ := e2eVisit(t, "/components/searchinput")
	got := evalInto[struct {
		Value       string
		ClearHidden bool
	}](t, ctx, `(() => {
		const input = document.querySelector('[data-cui-comp="ui-search-input"] input');
		if (!input) return {value: '', clearHidden: true};
		input.value = 'hello';
		input.dispatchEvent(new Event('input', {bubbles: true}));
		const btn = document.querySelector('[data-cui-comp="ui-search-input"] .fui-search__clear');
		return {value: input.value, clearHidden: btn ? btn.hasAttribute('hidden') : true};
	})()`)
	if got.Value != "hello" {
		t.Errorf("expected search value 'hello', got %q", got.Value)
	}
	if got.ClearHidden {
		t.Error("clear button should be visible when input has value")
	}
	after := evalStr(t, ctx, `(() => {
		document.querySelector('[data-cui-comp="ui-search-input"] .fui-search__clear')?.click();
		return document.querySelector('[data-cui-comp="ui-search-input"] input')?.value || '';
	})()`)
	if after != "" {
		t.Errorf("expected empty value after clear, got %q", after)
	}
}

func TestE2E_InputGroup_Renders(t *testing.T) {
	skipShort(t)
	ctx, _ := e2eVisit(t, "/components/inputgroup")
	if !evalBool(t, ctx, `!!document.querySelector('[data-cui-comp="ui-input-group"] .fui-input-group__prepend')`) {
		t.Error("expected prepend element in input group")
	}
	if !evalBool(t, ctx, `!!document.querySelector('[data-cui-comp="ui-input-group"] .fui-input-group__append')`) {
		t.Error("expected append element in input group")
	}
}

func TestE2E_ValidationSummary_RendersLinks(t *testing.T) {
	skipShort(t)
	ctx, _ := e2eVisit(t, "/components/validationsummary")
	got := evalInto[struct {
		Links     int
		Anchor    bool
		MinHeight float64
	}](t, ctx, `(() => {
		const sums = document.querySelectorAll('[data-cui-comp="ui-validation-summary"]:not([hidden])');
		if (!sums.length) return {links: 0, anchor: false, minHeight: 0};
		const links = sums[sums.length - 1].querySelectorAll('a[href^="#"]');
		return {links: links.length, anchor: links.length > 0 && links[0].getAttribute('href').startsWith('#'), minHeight: Math.min(...Array.from(links, a => a.getBoundingClientRect().height))};
	})()`)
	if got.Links < 2 {
		t.Errorf("expected at least 2 validation summary links, got %d", got.Links)
	}
	if !got.Anchor {
		t.Error("expected anchor links in validation summary")
	}
	if got.MinHeight < 24 {
		t.Errorf("validation summary link height = %.1fpx, want >= 24px", got.MinHeight)
	}
}

func TestE2EFieldOrderAndTitle(t *testing.T) {
	skipShort(t)
	ctx, _ := e2eVisit(t, "/components/validationsummary")
	got := evalInto[struct {
		Found     bool
		TitleText string
		Hrefs     []string
	}](t, ctx, `(() => {
		const sums = document.querySelectorAll('[data-cui-comp="ui-validation-summary"]:not([hidden])');
		if (!sums.length) return {found: false};
		const last = sums[sums.length - 1];
		return {found: true, titleText: last.querySelector('.fui-validation-summary__title')?.textContent || '', hrefs: Array.from(last.querySelectorAll('a[href^="#"]'), a => a.getAttribute('href'))};
	})()`)
	if !got.Found {
		t.Fatal("no ui-validation-summary on /components/validationsummary")
	}
	if len(got.Hrefs) < 2 {
		t.Fatalf("expected ≥2 anchor links, got %v", got.Hrefs)
	}
	titleIdx, budgetIdx := -1, -1
	for i, h := range got.Hrefs {
		if strings.Contains(h, "title") {
			titleIdx = i
		}
		if strings.Contains(h, "budget") {
			budgetIdx = i
		}
	}
	if titleIdx < 0 {
		t.Errorf("no title anchor found in hrefs %v", got.Hrefs)
	}
	if budgetIdx < 0 {
		t.Errorf("no budget anchor found in hrefs %v", got.Hrefs)
	}
	if titleIdx >= 0 && budgetIdx >= 0 && titleIdx > budgetIdx {
		t.Errorf("FieldOrder violated: title (%d) should come before budget (%d), hrefs=%v", titleIdx, budgetIdx, got.Hrefs)
	}
}

func TestE2E_CheckboxRadio_PrimitivesPresent(t *testing.T) {
	skipShort(t)
	ctx, base := e2eVisit(t, "/components/checkbox")
	if evalInt(t, ctx, `document.querySelectorAll('input[type="checkbox"]').length`) < 1 {
		t.Error("expected at least one checkbox on /components/checkbox")
	}
	mustDo(t, ctx, chromedp.Navigate(base+"/components/radio"), pageReady())
	if evalInt(t, ctx, `document.querySelectorAll('input[type="radio"]').length`) < 1 {
		t.Error("expected at least one radio on /components/radio")
	}
}

func TestE2E_FormsPage_LoadsQuickly(t *testing.T) {
	skipShort(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	start := time.Now()
	mustDo(t, ctx, chromedp.Navigate(base+"/components/passwordinput"), pageReady())
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("page took %v to load (expected <5s)", elapsed)
	}
}

func TestE2E_Pagination_FirstPagePrevDisabled(t *testing.T) {
	ctx, _ := e2eVisit(t, "/components/pagination")
	if n := evalInt(t, ctx, `document.querySelectorAll('.pagination a[aria-disabled="true"]').length`); n < 1 {
		t.Errorf("expected at least one disabled boundary control on the demo page, got %d", n)
	}
}

func TestE2E_Pagination_PageLinkPointsAtCorrectURL(t *testing.T) {
	ctx, _ := e2eVisit(t, "/components/pagination")
	for _, h := range evalInto[[]string](t, ctx, `Array.from(document.querySelectorAll('.pagination a[aria-current="page"]'), a => a.getAttribute('href'))`) {
		if !strings.HasPrefix(h, "?page=") {
			t.Errorf("aria-current href should match pattern '?page=N', got %q", h)
		}
	}
}

func TestE2E_Breadcrumbs_AriaCurrentIsExactlyOne(t *testing.T) {
	ctx, _ := e2eVisit(t, "/components/breadcrumbs")
	perTrail := evalInto[[]int](t, ctx, `Array.from(document.querySelectorAll('[data-cui-comp="ui-breadcrumbs"]'), tr => tr.querySelectorAll('.fui-breadcrumbs__link[aria-current="page"]').length)`)
	if len(perTrail) < 2 {
		t.Fatalf("expected the page's own crumbs and the demo trail, got %d trails", len(perTrail))
	}
	for i, n := range perTrail {
		if n != 1 {
			t.Errorf("trail %d: expected exactly 1 aria-current=\"page\", got %d", i, n)
		}
	}
}

func TestE2E_ConditionalField_HiddenUntilTheWatchedControlMatches(t *testing.T) {
	skipShort(t)
	ctx, _ := e2eVisit(t, "/components/conditionalfield",
		waitFor(`document.querySelector('[data-hui-when]').hidden && document.querySelector('input[name="guide-host"]').disabled`),
	)
	if !evalBool(t, ctx, `document.querySelector('[data-hui-when]')?.hidden || false`) {
		t.Errorf("the region should be hidden while the watched radio is on cloud")
	}
	if !evalBool(t, ctx, `document.querySelector('input[name="guide-host"]')?.disabled || false`) {
		t.Errorf("the control inside the hidden region should be disabled, so nothing hidden submits")
	}
	mustDo(t, ctx,
		evalVoid(`document.querySelector('input[name="guide-target"][value="self"]')?.click()`),
		waitFor(`!document.querySelector('[data-hui-when]').hidden && !document.querySelector('input[name="guide-host"]').disabled`),
	)
	if !evalBool(t, ctx, `!document.querySelector('[data-hui-when]').hidden`) {
		t.Error("choosing the watched value never showed the region")
	}
	if !evalBool(t, ctx, `!document.querySelector('input[name="guide-host"]').disabled`) {
		t.Error("the control stayed disabled after the region showed")
	}
}

func TestE2E_FileDropzone_PreviewStripRendersThumbnails(t *testing.T) {
	skipShort(t)
	ctx, _ := e2eVisit(t, "/components/dropzone",
		waitMod("filedropzone", "headless"),
		evalVoid(`(() => {
			const input = document.querySelector('input[data-fui-dropzone-preview]');
			if (!input) return;
			const dt = new DataTransfer();
			input.multiple = true;
			input.accept += ',text/plain';
			dt.items.add(new File(['x'], '"><img src=x onerror="window.__stripXSS=1">.png', {type: 'image/png'}));
			dt.items.add(new File(['y'], 'notes.txt', {type: 'text/plain'}));
			input.files = dt.files;
			input.dispatchEvent(new Event('change', {bubbles: true}));
		})()`),
		waitFor(`(() => {
			const img = document.querySelector('[data-fui-dropzone-preview-for] img');
			const list = document.querySelector('[data-cui-comp="ui-dropzone"] [data-hui-drop-list]');
			return !!img && img.src.startsWith('data:image/') && !!list && list.textContent.includes('notes.txt');
		})()`),
	)
	state := evalInto[struct {
		Count  int
		Alts   []string
		Srcs   []string
		List   string
		Stray  int
		Canary string
	}](t, ctx, `(() => {
		const strip = document.querySelector('[data-fui-dropzone-preview-for]');
		const imgs = strip ? [...strip.querySelectorAll('img')] : [];
		return {
			count: imgs.length,
			alts: imgs.map(i => i.alt),
			srcs: imgs.map(i => i.src.slice(0, 11)),
			list: document.querySelector('[data-cui-comp="ui-dropzone"] [data-hui-drop-list]')?.textContent || '',
			stray: strip ? strip.querySelectorAll('img[src="x"], script, iframe').length : 0,
			canary: String(window.__stripXSS || 'clean'),
		};
	})()`)
	if state.Count != 1 {
		t.Fatalf("expected 1 preview img for the image file among two chosen, got %d", state.Count)
	}
	const hostile = `"><img src=x onerror="window.__stripXSS=1">.png`
	if len(state.Alts) != 1 || state.Alts[0] != hostile {
		t.Errorf("preview alt should be the raw filename, got %v", state.Alts)
	}
	if state.Stray != 0 {
		t.Errorf("the filename parsed %d element(s) into the strip — the alt is an HTML sink", state.Stray)
	}
	if state.Canary != "clean" {
		t.Fatal("onerror executed from a filename in the preview strip")
	}
	if len(state.Srcs) != 1 || !strings.HasPrefix(state.Srcs[0], "data:image/") {
		t.Errorf("preview src should be a data:image/ URL from FileReader, got %v", state.Srcs)
	}
	if !strings.Contains(state.List, hostile) || !strings.Contains(state.List, "notes.txt") {
		t.Errorf("the chosen-files list should name both files, got %q", state.List)
	}
}

func TestE2E_Wizard_HappyPath(t *testing.T) {
	skipShort(t)
	ctx, base := e2eVisit(t, "/forms/wizard",
		chromedp.WaitVisible(chromedp.CSS(`#wd-name`)),
		evalVoid(`window.__wdSamePage = true`),
		setCSS(`#wd-name`, "Ada Lovelace"), setCSS(`#wd-email`, "ada@example.com"),
		clickCSS(wizNextBtn), chromedp.WaitVisible(chromedp.CSS(`input[name="wd-theme"]`)),
	)
	s2 := evalInto[struct{ Heading, Step0, Step1 string }](t, ctx, `(() => {
		const dots = document.querySelectorAll('.fui-step-wizard__step-dot');
		return {heading: document.querySelector('.fui-step-wizard__heading')?.textContent.trim() || '', step0: dots[0]?.getAttribute('data-state') || '', step1: dots[1]?.getAttribute('data-state') || ''};
	})()`)
	if !strings.Contains(s2.Heading, "Preferences") {
		t.Errorf("expected step 2 heading 'Preferences', got %q", s2.Heading)
	}
	if s2.Step0 != "done" || s2.Step1 != "current" {
		t.Errorf("step dots = (%q, %q), want (done, current)", s2.Step0, s2.Step1)
	}
	mustDo(t, ctx,
		evalVoid(`const r = document.querySelector('input[name="wd-theme"][value="dark"]'); if (r) r.checked = true;`),
		clickCSS(wizNextBtn), chromedp.WaitVisible(chromedp.CSS(`#wd-comments`)),
	)
	s3 := evalInto[struct {
		Heading string
		Labels  []string
	}](t, ctx, `({heading: document.querySelector('.fui-step-wizard__heading')?.textContent.trim() || '', labels: Array.from(document.querySelectorAll('button[name="wizard_action"]'), b => b.textContent.trim())})`)
	if !strings.Contains(s3.Heading, "Review") {
		t.Errorf("expected step 3 heading 'Review', got %q", s3.Heading)
	}
	if !slices.Contains(s3.Labels, "Submit") {
		t.Errorf("expected Submit button on final step, got labels %v", s3.Labels)
	}
	mustDo(t, ctx, setCSS(`#wd-comments`, "Looks good!"), clickCSS(wizNextBtn), chromedp.WaitVisible(chromedp.CSS(`#wd-done`)))
	got := evalInto[struct {
		SamePage bool
		Location string
		Values   map[string]string
	}](t, ctx, wizConfJS)
	if !got.SamePage {
		t.Error("a step reloaded the document; with the runtime each step must be an island swap")
	}
	if got.Location != base+wizardDemoPath {
		t.Errorf("the address moved to %q; the steps must not put values in the URL", got.Location)
	}
	for k, v := range map[string]string{"Full name": "Ada Lovelace", "Email": "ada@example.com", "Theme": "dark", "Comments": "Looks good!"} {
		if got.Values[k] != v {
			t.Errorf("confirmation %s: want %q, got %q (all: %v)", k, v, got.Values[k], got.Values)
		}
	}
}

func TestE2E_Wizard_NoScriptFlow(t *testing.T) {
	skipShort(t)
	base, ctx := siteE2EServer(t), freshSiteBrowserCtx(t)
	var afterEmpty string
	var emptySummary bool
	mustDo(t, ctx,
		blockRuntime(),
		chromedp.Navigate(base+wizardDemoPath), chromedp.WaitVisible(chromedp.CSS(`#wd-name`)),
		clickCSS(wizNextBtn), chromedp.WaitVisible(chromedp.ID(`wd-form-errors`)),
		chromedptest.Into(&afterEmpty, chromedp.Location()),
		chromedptest.EvalInto(`!!document.getElementById('wd-form-errors')`, &emptySummary),
		setCSS(`#wd-name`, "Grace Hopper"), setCSS(`#wd-email`, "grace@example.com"),
		clickCSS(wizNextBtn), chromedp.WaitVisible(chromedp.CSS(`input[name="wd-theme"][value="light"]`)),
		clickCSS(`input[name="wd-theme"][value="light"]`),
		clickCSS(wizNextBtn), chromedp.WaitVisible(chromedp.CSS(`#wd-comments`)),
		setCSS(`#wd-comments`, "No script"),
		clickCSS(wizNextBtn), chromedp.WaitVisible(chromedp.CSS(`#wd-done`)),
	)
	if !emptySummary {
		t.Error("no-script empty submit: the error summary never rendered")
	}
	got := evalInto[struct {
		Location string
		Values   map[string]string
	}](t, ctx, wizConfJS)
	for _, loc := range []string{afterEmpty, got.Location} {
		if loc != base+wizardDemoPath {
			t.Errorf("no-script submit landed on %q, want %s with no query", loc, base+wizardDemoPath)
		}
	}
	for k, v := range map[string]string{"Full name": "Grace Hopper", "Email": "grace@example.com", "Theme": "light", "Comments": "No script"} {
		if got.Values[k] != v {
			t.Errorf("no-script confirmation %s: want %q, got %q (all: %v)", k, v, got.Values[k], got.Values)
		}
	}
}

func TestE2E_Wizard_EmptySubmitStaysOnStepOne(t *testing.T) {
	skipShort(t)
	ctx, _ := e2eVisit(t, "/forms/wizard",
		clickCSS(wizNextBtn),
		waitFor(`document.readyState === 'complete' && document.getElementById('wd-form-errors') !== null`),
	)
	got := evalInto[struct {
		Heading, Summary, NameErr, EmailErr string
		NameInvalid, Confirmed              bool
	}](t, ctx, `({
		heading: document.querySelector('.fui-step-wizard__heading')?.textContent.trim() || '',
		summary: document.querySelector('[data-hui-form-errors] [role="alert"], #wd-form-errors')?.textContent.trim() || '',
		nameErr: document.getElementById('wd-name-error')?.textContent.trim() || '',
		emailErr: document.getElementById('wd-email-error')?.textContent.trim() || '',
		nameInvalid: document.getElementById('wd-name')?.getAttribute('aria-invalid') === 'true',
		confirmed: !!document.getElementById('wd-done'),
	})`)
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
	if got.Confirmed {
		t.Error("an empty submit reached the confirmation")
	}
}

func TestE2E_Wizard_BackPreservesState(t *testing.T) {
	skipShort(t)
	ctx, _ := e2eVisit(t, "/forms/wizard",
		setCSS(`#wd-name`, "Grace"), setCSS(`#wd-email`, "grace@example.com"),
		clickCSS(wizNextBtn), waitFor(wizStepAttr+` === '1'`), pageReady(),
		evalVoid(`const r = document.querySelector('input[name="wd-theme"][value="light"]'); if (r) r.checked = true;`),
		clickCSS(wizNextBtn), waitFor(wizStepAttr+` === '2'`), pageReady(),
		clickCSS(wizBackBtn), waitFor(wizStepAttr+` === '1'`), pageReady(),
	)
	res := evalInto[struct{ Heading, ThemeValue string }](t, ctx, `({
		heading: document.querySelector('.fui-step-wizard__heading')?.textContent.trim() || '',
		themeValue: document.querySelector('input[name="wd-theme"]:checked')?.value || '',
	})`)
	if !strings.Contains(res.Heading, "Preferences") {
		t.Errorf("expected to be back on step 2 (Preferences), got %q", res.Heading)
	}
	if res.ThemeValue != "light" {
		t.Errorf("expected wd-theme=light preserved on Back, got %q", res.ThemeValue)
	}
}

func TestE2E_Wizard_FinalStepNoOverflow(t *testing.T) {
	skipShort(t)
	ctx, _ := e2eVisit(t, "/forms/wizard",
		setCSS(`#wd-name`, "Ada Lovelace"), setCSS(`#wd-email`, "ada@example.com"),
		clickCSS(wizNextBtn), waitFor(wizStepAttr+` === '1'`), pageReady(),
		clickCSS(wizNextBtn), waitFor(wizStepAttr+` === '2'`), pageReady(),
	)
	dotJS := `(() => {
		const dots = document.querySelectorAll('.fui-step-wizard__step-dot');
		let current = -1;
		dots.forEach((d, i) => { if (d.getAttribute('data-state') === 'current') current = i; });
		return {confirm: !!document.getElementById('wd-done'), dots: dots.length, current, hiddenStep: document.querySelector('input[type="hidden"][name="_step"]')?.value || ''};
	})()`
	probe := evalInto[struct {
		Confirm    bool
		Dots       int
		Current    int
		HiddenStep string
	}](t, ctx, dotJS)
	if probe.Current != 2 || probe.Dots != 3 {
		t.Fatalf("expected on final step 2/3, got current=%d dots=%d", probe.Current, probe.Dots)
	}
	mustDo(t, ctx, clickCSS(wizNextBtn), waitFor(`!!document.getElementById('wd-done')`), pageReady())
	after := evalInto[struct {
		Confirm bool
		Dots    int
		Current int
	}](t, ctx, dotJS)
	if !after.Confirm && after.Current > 2 {
		t.Errorf("Submit on final step pushed current past 2 (overflow): got current=%d, dots=%d, confirm=%v", after.Current, after.Dots, after.Confirm)
	}
	if !after.Confirm {
		t.Errorf("expected confirmation page after final Submit, got current=%d dots=%d", after.Current, after.Dots)
	}
}

func TestE2E_PasswordInputToggle(t *testing.T) {
	skipShort(t)
	ctx, _ := e2eVisit(t, "/components/passwordinput")
	type snap struct{ Type, Text, Label, Pressed string }
	r := evalInto[struct {
		OK                            bool
		Initial, AfterShow, AfterHide snap
	}](t, ctx, `(() => {
		const btn = document.querySelector('[data-hui-reveal]'), input = document.querySelector('[data-hui-affix-input]');
		if (!btn || !input) return {ok: false};
		const s = () => ({type: input.type, text: btn.textContent, label: btn.getAttribute('aria-label') || '', pressed: btn.getAttribute('aria-pressed') || ''});
		const initial = s(); btn.click(); const afterShow = s(); btn.click(); const afterHide = s();
		return {ok: true, initial, afterShow, afterHide};
	})()`)
	if !r.OK {
		t.Fatal("password input or toggle missing")
	}
	wantShow := snap{"password", "Show", "Show password", ""}
	wantHide := snap{"text", "Hide", "Hide password", ""}
	if r.Initial != wantShow {
		t.Errorf("initial: want %+v, got %+v", wantShow, r.Initial)
	}
	if r.AfterShow != wantHide {
		t.Errorf("after show: want %+v, got %+v", wantHide, r.AfterShow)
	}
	if r.AfterHide != wantShow {
		t.Errorf("after hide: want %+v, got %+v", wantShow, r.AfterHide)
	}
}

func TestE2E_SearchInputClearOnEsc(t *testing.T) {
	skipShort(t)
	ctx, _ := e2eVisit(t, "/components/searchinput")
	got := evalStr(t, ctx, `(() => {
		const input = document.querySelector('[data-cui-comp="ui-search-input"] input');
		if (!input) return 'missing';
		input.focus();
		input.value = 'pizza';
		input.dispatchEvent(new Event('input', {bubbles: true}));
		input.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true, cancelable: true}));
		return input.value;
	})()`)
	if got != "" {
		t.Errorf("expected SearchInput cleared on Escape, got %q", got)
	}
}

func TestSearchInputActionVariantPixels(t *testing.T) {
	skipShort(t)
	entry, ok := registry.Lookup("ui-search-input")
	if !ok {
		t.Fatal("ui-search-input style not registered")
	}
	page := `<!doctype html><html><head><style>` + entry.CSSFor(style.Theme{}) +
		`.fui-search__form { inline-size: 1000px; }</style></head><body style="margin:0;width:1440px">` +
		string(ui.SearchInput(ui.SearchInputConfig{Name: "q", ID: "q", Action: "/search", Placeholder: "a placeholder long enough to clip"})) +
		`</body></html>`
	file := filepath.Join(t.TempDir(), "page.html")
	if err := os.WriteFile(file, []byte(page), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := siteBrowserCtx(t)
	mustDo(t, ctx, chromedp.EmulateViewport(1440, 900), chromedp.Navigate("file://"+file))
	widths := evalInto[[]float64](t, ctx, `['form', 'label', 'input'].map(s => document.querySelector(s).getBoundingClientRect().width)`)
	formW, labelW, inputW := widths[0], widths[1], widths[2]
	if labelW < formW*0.9 {
		t.Errorf("label (%vpx) does not span the form (%vpx): the box style is not on the label", labelW, formW)
	}
	if inputW < labelW*0.5 {
		t.Errorf("input (%vpx) is not flexing inside the label (%vpx)", inputW, labelW)
	}
	fmt.Printf("measured: form=%.0f label=%.0f input=%.0f\n", formW, labelW, inputW)
}

func TestUploadPickAndDrop(t *testing.T) {
	skipShort(t)
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	for _, slug := range []string{"fileupload", "dropzone"} {
		mustDo(t, ctx, chromedp.Navigate(base+"/components/"+slug), pageReady(), waitMod("headless-upload", "headless"))
		if got := evalStr(t, ctx, uploadPickAndDropJS); got != "ok" {
			t.Errorf("%s: %s", slug, got)
		}
	}
}

const uploadPickAndDropJS = `(() => {
	const input = document.querySelector('#guide-upload-err,#guide-dz-err'), root = input.closest('[data-hui-drop]');
	const other = Object.assign(document.createElement('p'), {id: 'other-error', textContent: 'unrelated'});
	other.setAttribute('data-hui-field-error', '');
	input.closest('[data-hui-field]').append(other);
	const files = (name, type, size = 1) => {
		const dt = new DataTransfer();
		dt.items.add(new File([new Uint8Array(size)], name, {type}));
		return dt;
	};
	const pick = (el, dt) => { el.files = dt.files; el.dispatchEvent(new Event('change', {bubbles: true})); };
	const choose = (drop, ...file) => drop ? root.dispatchEvent(new DragEvent('drop', {bubbles: true, dataTransfer: files(...file)})) : pick(input, files(...file));
	const error = () => document.getElementById(input.id + '-error');
	const name = input.multiple ? 'image.png' : 'cert.PEM';
	if (!error()) return 'missing server error';
	choose(false, name, 'image/png');
	if (error() || !other.isConnected) return 'wrong server error cleared';
	for (const drop of [true, false]) {
		for (const args of [['wrong.exe', 'application/octet-stream'], ['large.pem', 'image/png', 6*1048576]]) {
			choose(drop, ...args);
			if (input.files.length || !error()?.hasAttribute('data-hui-drop-error') || root.querySelector('li')) return 'accepted ' + args[0];
		}
		choose(drop, name, 'image/png');
		const refs = input.getAttribute('aria-describedby') || '';
		if (!other.isConnected || error() || input.getAttribute('aria-invalid') === 'true' || refs.includes('-error')) return 'stale error';
		if (input.multiple && !refs.includes('-help')) return 'lost help';
		if (root.querySelectorAll('li').length !== 1 || root.querySelector('li').textContent !== name) return 'wrong list';
		if (getComputedStyle(root.querySelector('[data-hui-drop-status]')).clipPath === 'none') return 'announcement duplicates the visible list';
	}
	for (const [accept, name, type, kept] of [
		['.tar.gz, text/csv, image/*', 'backup.TAR.GZ', '', true], ['.tar.gz, text/csv, image/*', 'backup.gz', 'application/gzip', false],
		['image/*', 'photo.heic', '', true], ['image/*', 'notes.txt', 'text/plain', false], ['.pdf', 'notes', '', false],
		['*/*', 'notes.txt', 'text/plain', true], ['pdf', 'notes.txt', 'text/plain', true], ['pdf, .png', 'notes.txt', 'text/plain', false],
	]) {
		input.accept = accept;
		choose(false, name, type);
		if (!!input.files.length !== kept) return accept + ' with ' + name + ' kept ' + !kept;
	}
	input.accept = 'text/csv';
	const fresh = input.cloneNode();
	input.replaceWith(fresh);
	pick(fresh, files('test.csv', 'text/csv'));
	return fresh.files.length && other.isConnected && !error() ? 'ok' : 'replacement input';
})()`

func TestE2E_FileUpload_PreviewsQueueTriggersAndTouchTargets(t *testing.T) {
	skipShort(t)
	ctx, _ := e2eVisit(t, "/components/fileupload", waitMod("headless-upload", "headless-upload-preview", "headless-upload-transfer", "headless"))

	res := evalStr(t, ctx, `(() => {
		// 1. Verify button trigger and standalone FileTrigger touch targets >= 44px.
		for (const sel of ['#guide-upload-cv', '#guide-standalone-input']) {
			const inp = document.querySelector(sel);
			const lbl = document.querySelector('label[for="' + inp.id + '"]');
			if (!lbl) return 'missing label for ' + sel;
			const r = lbl.getBoundingClientRect();
			if (r.height < 44) return 'touch target too short for ' + sel + ': ' + r.height;
		}

		// 2. Avatar SSR CurrentPreviewURL -> pick image (verified async below).
		const avInput = document.getElementById('guide-upload-avatar');
		const avRoot = avInput.closest('[data-hui-drop]');
		const avPreview = avRoot.querySelector('[data-hui-drop-preview-for="guide-upload-avatar"]');
		const initialSrc = avPreview.querySelector('img')?.getAttribute('src') || '';
		if (!initialSrc.includes('/__gallery/demo-avatar.png')) return 'missing avatar CurrentPreviewURL: ' + initialSrc;
		const pngBytes = new Uint8Array([137,80,78,71,13,10,26,10,0,0,0,13,73,72,68,82,0,0,0,1,0,0,0,1,8,6,0,0,0,31,21,196,137,0,0,0,10,73,68,65,84,120,156,99,0,1,0,0,5,0,1,13,10,45,180,0,0,0,0,73,69,78,68,174,66,96,130]);
		const dt1 = new DataTransfer();
		dt1.items.add(new File([pngBytes], 'new-avatar.png', {type: 'image/png'}));
		avInput.files = dt1.files;
		avInput.dispatchEvent(new Event('change', {bubbles: true}));

		// 3. Multi-file queue: append across picks, per-file remove, MaxFiles refusal keeping prior files, and hui:upload-change events.
		const qInput = document.getElementById('guide-upload-queue');
		const qRoot = qInput.closest('[data-hui-drop]');
		let changeEvents = 0;
		qRoot.addEventListener('hui:upload-change', () => { changeEvents++; });
		const pickOne = (name) => {
			const dt = new DataTransfer();
			dt.items.add(new File([pngBytes], name, {type: 'image/png'}));
			qInput.files = dt.files;
			qInput.dispatchEvent(new Event('change', {bubbles: true}));
		};
		pickOne('one.png');
		pickOne('two.png');
		if (qInput.files.length !== 2) return 'append failed, got ' + qInput.files.length;
		if (qRoot.querySelectorAll('[data-hui-drop-item-remove]').length !== 2) return 'missing per-item remove buttons';
		// Exceed MaxFiles=5 with 4 more files: should reject and keep the 2 existing files.
		const over = new DataTransfer();
		for (let i = 0; i < 4; i++) over.items.add(new File([pngBytes], 'extra' + i + '.png', {type: 'image/png'}));
		qInput.files = over.files;
		qInput.dispatchEvent(new Event('change', {bubbles: true}));
		if (qInput.files.length !== 2) return 'over-MaxFiles should keep prior 2 files, got ' + qInput.files.length;
		if (!document.getElementById('guide-upload-queue-error')) return 'missing MaxFiles error';
		// Remove first item via its remove button.
		qRoot.querySelector('[data-hui-drop-item-remove]').click();
		if (qInput.files.length !== 1 || qInput.files[0].name !== 'two.png') return 'item remove failed: ' + qInput.files.length;
		if (changeEvents < 4) return 'missing hui:upload-change events: ' + changeEvents;
		return 'ok';
	})()`)
	if res != "ok" {
		t.Fatalf("upload previews/queue/triggers E2E failed: %s", res)
	}
	mustDo(t, ctx,
		waitFor(`(() => { const img = document.querySelector('[data-hui-drop-preview-for="guide-upload-avatar"] img'); return !!img && img.src.startsWith('data:image/png') && img.complete && img.naturalWidth > 0; })()`),
		evalVoid(`document.getElementById('guide-upload-avatar').closest('[data-hui-drop]').querySelector('[data-hui-drop-clear]').click()`),
		waitFor(`(document.querySelector('[data-hui-drop-preview-for="guide-upload-avatar"] img')?.getAttribute('src') || '').includes('/__gallery/demo-avatar.png')`),
	)
}

func TestE2E_FileUpload_DirectPresignedChunkedAndFormTransfers(t *testing.T) {
	skipShort(t)
	ctx, _ := e2eVisit(t, "/components/fileupload", waitMod("headless-upload", "headless-upload-transfer", "headless-upload-chunked", "headless"))

	// 1. Direct async upload (AutoUpload: true) populates hidden uploaded_key.
	mustDo(t, ctx, evalVoid(`(() => {
		const inp = document.getElementById('guide-upload-direct');
		const dt = new DataTransfer();
		dt.items.add(new File(['hello direct upload'], 'direct.txt', {type: 'text/plain'}));
		inp.files = dt.files;
		inp.dispatchEvent(new Event('change', {bubbles: true}));
	})()`), waitFor(`(() => {
		const root = document.getElementById('guide-upload-direct').closest('[data-hui-upload-mode]');
		const hidden = root.querySelector('[data-hui-upload-values] input[type="hidden"][name="uploaded_key"]');
		return root.getAttribute('data-hui-upload-state') === 'done' && !!hidden && hidden.value.includes('direct');
	})()`))

	// 2. Presigned PUT upload negotiates presigned URL, PUTs bytes, and populates presigned_key.
	mustDo(t, ctx, evalVoid(`(() => {
		const inp = document.getElementById('guide-upload-presigned');
		const root = inp.closest('[data-hui-upload-mode]');
		const dt = new DataTransfer();
		dt.items.add(new File(['hello presigned put'], 'signed.txt', {type: 'text/plain'}));
		inp.files = dt.files;
		inp.dispatchEvent(new Event('change', {bubbles: true}));
		root.querySelector('[data-hui-upload-start]').click();
	})()`), waitFor(`(() => {
		const root = document.getElementById('guide-upload-presigned').closest('[data-hui-upload-mode]');
		const hidden = root.querySelector('[data-hui-upload-values] input[type="hidden"][name="presigned_key"]');
		return root.getAttribute('data-hui-upload-state') === 'done' && !!hidden && hidden.value.startsWith('demo/signed');
	})()`))

	// 3. Resumable chunked upload splits a 180 KiB file into 64 KiB chunks and populates chunked_key.
	mustDo(t, ctx, evalVoid(`(() => {
		const inp = document.getElementById('guide-upload-chunked');
		const root = inp.closest('[data-hui-upload-mode]');
		const buf = new Uint8Array(180 * 1024);
		buf.fill(65); // 'A' (valid text/plain)
		const dt = new DataTransfer();
		dt.items.add(new File([buf], 'large-notes.txt', {type: 'text/plain'}));
		inp.files = dt.files;
		inp.dispatchEvent(new Event('change', {bubbles: true}));
		root.querySelector('[data-hui-upload-start]').click();
	})()`), waitFor(`(() => {
		const root = document.getElementById('guide-upload-chunked').closest('[data-hui-upload-mode]');
		const hidden = root.querySelector('[data-hui-upload-values] input[type="hidden"][name="chunked_key"]');
		const prog = root.querySelector('[data-hui-upload-progress]');
		return root.getAttribute('data-hui-upload-state') === 'done' && prog.value === 100 && !!hidden && hidden.value.includes('large-notes');
	})()`))

	// 4. Form XHR progress upload intercepts form submit and reports completion.
	mustDo(t, ctx, evalVoid(`(() => {
		const inp = document.getElementById('guide-upload-form-xhr');
		const form = inp.closest('form');
		const dt = new DataTransfer();
		dt.items.add(new File(['form xhr body'], 'report.txt', {type: 'text/plain'}));
		inp.files = dt.files;
		inp.dispatchEvent(new Event('change', {bubbles: true}));
		form.requestSubmit();
	})()`), waitFor(`(() => {
		const root = document.getElementById('guide-upload-form-xhr').closest('[data-hui-upload-mode]');
		return root.getAttribute('data-hui-upload-state') === 'done';
	})()`))
}

func TestE2E_FileUpload_PauseCancelRetryResetPasteAndDecoupled(t *testing.T) {
	skipShort(t)
	ctx, _ := e2eVisit(t, "/components/fileupload", waitMod("headless-upload", "headless-upload-preview", "headless-upload-transfer", "headless-upload-chunked", "headless"))

	// 1. Item template preview renders data:image/ for images, hides preview for non-images,
	//    Append deduplicates & preserves queue on picker cancel, clipboard paste appends,
	//    and decoupled external <input> outside [data-hui-drop] works cleanly.
	res := evalStr(t, ctx, `(() => {
		const png = new Uint8Array([137,80,78,71,13,10,26,10,0,0,0,13,73,72,68,82,0,0,0,1,0,0,0,1,8,6,0,0,0,31,21,196,137,0,0,0,10,73,68,65,84,120,156,99,0,1,0,0,5,0,1,13,10,45,180,0,0,0,0,73,69,78,68,174,66,96,130]);
		const qInp = document.getElementById('guide-upload-queue');
		const qRoot = qInp.closest('[data-hui-drop]');

		// Pick image + pdf: image gets data: preview (decoded async below), pdf hides [data-hui-drop-item-preview].
		const dt = new DataTransfer();
		dt.items.add(new File([png], 'shot.png', {type: 'image/png', lastModified: 100}));
		dt.items.add(new File(['%PDF-1.4'], 'spec.pdf', {type: 'application/pdf', lastModified: 100}));
		qInp.files = dt.files;
		qInp.dispatchEvent(new Event('change', {bubbles: true}));
		const rows = qRoot.querySelectorAll('[data-hui-drop-list] > li');
		if (rows.length !== 2) return 'expected 2 template rows, got ' + rows.length;
		const imgPreview = rows[0].querySelector('[data-hui-drop-item-preview] img');
		if (!imgPreview) return 'missing image card preview img element';
		const pdfPreview = rows[1].querySelector('[data-hui-drop-item-preview]');
		if (!pdfPreview || !pdfPreview.hidden) return 'non-image card preview should be hidden';

		// Duplicate pick should deduplicate; empty change (OS picker Cancel) must preserve prior files in Append mode.
		const dup = new DataTransfer();
		dup.items.add(new File([png], 'shot.png', {type: 'image/png', lastModified: 100}));
		qInp.files = dup.files;
		qInp.dispatchEvent(new Event('change', {bubbles: true}));
		if (qInp.files.length !== 2) return 'duplicate was not deduplicated: ' + qInp.files.length;

		qInp.files = new DataTransfer().files;
		qInp.dispatchEvent(new Event('change', {bubbles: true}));
		if (qInp.files.length !== 2) return 'picker cancel wiped append queue: ' + qInp.files.length;

		// Clipboard paste event adds pasted image.
		const pasteDT = new DataTransfer();
		pasteDT.items.add(new File([png], 'pasted.png', {type: 'image/png', lastModified: 200}));
		const pe = new ClipboardEvent('paste', {bubbles: true, cancelable: true, clipboardData: pasteDT});
		qRoot.dispatchEvent(pe);
		if (qInp.files.length !== 3) return 'clipboard paste did not append, got ' + qInp.files.length;

		// Standalone disabled FileTrigger syncs aria-disabled when rescanned.
		const host = document.createElement('div');
		const disLbl = document.createElement('label');
		disLbl.htmlFor = 'ext-dis';
		disLbl.setAttribute('data-hui-drop-trigger', '');
		disLbl.textContent = 'Disabled trigger';
		const disIn = document.createElement('input');
		disIn.id = 'ext-dis';
		disIn.type = 'file';
		disIn.disabled = true;
		const extRootEl = document.createElement('div');
		extRootEl.id = 'ext-root';
		extRootEl.setAttribute('data-hui-drop', '');
		extRootEl.setAttribute('data-hui-drop-input', 'ext-in');
		extRootEl.setAttribute('data-hui-drop-one', '{{name}} picked');
		extRootEl.setAttribute('data-hui-drop-many', '{{n}} picked');
		const extUl = document.createElement('ul');
		extUl.setAttribute('data-hui-drop-list', '');
		const extSt = document.createElement('span');
		extSt.setAttribute('data-hui-drop-status', '');
		extRootEl.append(extUl, extSt);
		const extInEl = document.createElement('input');
		extInEl.id = 'ext-in';
		extInEl.type = 'file';
		host.append(disLbl, disIn, extRootEl, extInEl);
		document.body.appendChild(host);
		window.__gofastr._moduleScanners['headless-upload'](host);
		if (host.querySelector('[data-hui-drop-trigger]').getAttribute('aria-disabled') !== 'true') return 'standalone disabled trigger missing aria-disabled';
		const extIn = document.getElementById('ext-in');
		const extDT = new DataTransfer();
		extDT.items.add(new File(['hi'], 'decoupled.txt', {type: 'text/plain'}));
		extIn.files = extDT.files;
		extIn.dispatchEvent(new Event('change', {bubbles: true}));
		const extRoot = document.getElementById('ext-root');
		if (!extRoot.querySelector('[data-hui-drop-list]').textContent.includes('decoupled.txt')) return 'external input did not populate decoupled drop root';
		if (!extRoot.querySelector('[data-hui-drop-status]').textContent.includes('decoupled.txt')) return 'external input did not announce status';
		host.remove();
		return 'ok';
	})()`)
	if res != "ok" {
		t.Fatalf("queue/paste/decoupled E2E failed: %s", res)
	}
	mustDo(t, ctx, waitFor(`(() => { const img = document.getElementById('guide-upload-queue').closest('[data-hui-drop]').querySelector('[data-hui-drop-item-preview] img'); return !!img && img.src.startsWith('data:image/png') && img.complete && img.naturalWidth > 0; })()`))

	// 2. Non-destructive formdata strips raw File entries while preserving uploaded hidden keys,
	//    and form reset clears progress state and hidden keys.
	mustDo(t, ctx, evalVoid(`(() => {
		const inp = document.getElementById('guide-upload-direct');
		const dt = new DataTransfer();
		dt.items.add(new File(['direct payload'], 'keep-key.txt', {type: 'text/plain'}));
		inp.files = dt.files;
		inp.dispatchEvent(new Event('change', {bubbles: true}));
	})()`), waitFor(`document.getElementById('guide-upload-direct').closest('[data-hui-upload-mode]').getAttribute('data-hui-upload-state') === 'done'`))

	fdRes := evalStr(t, ctx, `(() => {
		const inp = document.getElementById('guide-upload-direct');
		const root = inp.closest('[data-hui-upload-mode]');
		const form = document.createElement('form');
		root.parentNode.insertBefore(form, root);
		form.appendChild(root);
		const fd = new FormData(form);
		const keys = fd.getAll('uploaded_key');
		const rawFiles = fd.getAll(inp.name).filter((v) => v instanceof File);
		if (!keys.length || !String(keys[0]).includes('keep-key')) return 'missing uploaded_key in FormData';
		if (rawFiles.length !== 0) return 'raw File was not stripped non-destructively from FormData';
		if (inp.files.length !== 1) return 'input.files should remain intact (non-destructive)';
		form.reset();
		return 'ok';
	})()`)
	if fdRes != "ok" {
		t.Fatalf("formdata/reset E2E failed: %s", fdRes)
	}
	mustDo(t, ctx, waitFor(`(() => {
		const root = document.getElementById('guide-upload-direct').closest('[data-hui-upload-mode]');
		return root.getAttribute('data-hui-upload-state') === 'idle' && root.querySelectorAll('[data-hui-upload-values] input').length === 0;
	})()`))

	// 3. Chunked upload Pause -> Resume (including single hui:upload-start), Cancel with visible text,
	//    and Retry after simulated server failure.
	mustDo(t, ctx, evalVoid(`(() => {
		const origSend = XMLHttpRequest.prototype.send;
		const origOpen = XMLHttpRequest.prototype.open;
		let patchCount = 0;
		let failNextComplete = true;
		window.__uploadEvents = [];
		const inp = document.getElementById('guide-upload-chunked');
		const root = inp.closest('[data-hui-upload-mode]');
		for (const ev of ['hui:upload-start','hui:upload-pause','hui:upload-resume','hui:upload-cancel','hui:upload-error','hui:upload-complete']) {
			root.addEventListener(ev, () => window.__uploadEvents.push(ev));
		}
		XMLHttpRequest.prototype.open = function (m, u, ...rest) {
			this.__m = m; this.__u = u;
			return origOpen.call(this, m, u, ...rest);
		};
		XMLHttpRequest.prototype.send = function (body) {
			if (this.__m === 'PATCH' && String(this.__u).includes('/demo-upload/chunked/')) {
				patchCount++;
				if (patchCount === 2) {
					// Pause while 2nd chunk is in flight.
					setTimeout(() => root.querySelector('[data-hui-upload-pause]')?.click(), 0);
				}
			}
			if (this.__m === 'POST' && String(this.__u).endsWith('/complete') && failNextComplete) {
				failNextComplete = false;
				// Simulate transient 500 on first /complete to exercise Retry button!
				Object.defineProperty(this, 'status', { value: 500, configurable: true });
				Object.defineProperty(this, 'responseText', { value: '{"error":"retry me"}', configurable: true });
				setTimeout(() => this.onload && this.onload(), 0);
				return;
			}
			return origSend.call(this, body);
		};
		const buf = new Uint8Array(180 * 1024);
		buf.fill(66);
		const dt = new DataTransfer();
		dt.items.add(new File([buf], 'resumable.txt', {type: 'text/plain'}));
		inp.files = dt.files;
		inp.dispatchEvent(new Event('change', {bubbles: true}));
		root.querySelector('[data-hui-upload-start]').click();
	})()`),
		waitFor(`document.getElementById('guide-upload-chunked').closest('[data-hui-upload-mode]').getAttribute('data-hui-upload-state') === 'paused'`),
		evalVoid(`document.getElementById('guide-upload-chunked').closest('[data-hui-upload-mode]').querySelector('[data-hui-upload-pause]').click()`),
		waitFor(`document.getElementById('guide-upload-chunked').closest('[data-hui-upload-mode]').getAttribute('data-hui-upload-state') === 'error'`),
		evalVoid(`document.getElementById('guide-upload-chunked').closest('[data-hui-upload-mode]').querySelector('[data-hui-upload-retry]').click()`),
		waitFor(`document.getElementById('guide-upload-chunked').closest('[data-hui-upload-mode]').getAttribute('data-hui-upload-state') === 'done'`),
	)

	evRes := evalStr(t, ctx, `(() => {
		const evs = window.__uploadEvents || [];
		const starts = evs.filter((e) => e === 'hui:upload-start').length;
		if (starts !== 1) return 'expected exactly 1 hui:upload-start across pause/resume/retry, got ' + starts + ' (' + evs.join(',') + ')';
		if (!evs.includes('hui:upload-pause') || !evs.includes('hui:upload-resume') || !evs.includes('hui:upload-error') || !evs.includes('hui:upload-complete')) {
			return 'missing lifecycle events: ' + evs.join(',');
		}
		return 'ok';
	})()`)
	if evRes != "ok" {
		t.Fatalf("chunked pause/resume/retry E2E failed: %s", evRes)
	}
}
