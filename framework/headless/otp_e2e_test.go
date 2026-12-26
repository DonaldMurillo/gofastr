package headless

import (
	"context"
	"strconv"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/core/render"
)

func TestE2E_OneTimeCodeTypingPasteKeyboardAndFormSubmit(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	field := Field(FieldProps{Label: "Verification code", For: "otp-e2e", Required: true}, nil,
		func(c FieldControl) render.HTML {
			return OneTimeCode(OneTimeCodeProps{
				Name:        "code",
				ID:          c.ID,
				Digits:      6,
				GroupSize:   3,
				Required:    c.Required,
				DescribedBy: c.DescribedBy,
			}, nil)
		})
	page := `<form id="f">` + string(field) + `<button type="submit">Send</button></form>`

	b := startBehaviorServer(t, page)
	ctx := behaviorPage(t, b)

	const ready = `!!(window.__gofastr?.loadedModules?.['headless-otp'] &&
		window.__gofastr.loadedModules['headless-validity'] &&
		document.querySelector('[data-hui-otp]')?.hasAttribute('data-hui-otp-ready'))`
	if !pollTrue(ctx, ready) {
		t.Fatal("OTP and field validity modules did not boot")
	}
	assertOTPTypingAndForm(t, ctx)
	assertOTPBackspaceAndNav(t, ctx)
	assertOTPPasteAutofillAndReset(t, ctx)
}

func assertOTPTypingAndForm(t *testing.T, ctx context.Context) {
	t.Helper()
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.CSS(`label[for="otp-e2e"]`))); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.activeElement?.getAttribute('data-hui-otp-cell') === '0'`) {
		t.Fatal("clicking label did not redirect focus to first digit cell")
	}
	if err := chromedp.Do(ctx, chromedp.SendKeys(chromedp.CSS(`[data-hui-otp-cell="0"]`), "0a42819")); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.getElementById('otp-e2e').value === '042819' && [...document.querySelectorAll('[data-hui-otp-cell]')].map(c => c.value).join('') === '042819'`) {
		t.Fatal("typing digits did not populate all cells and sync canonical input")
	}
	if !pollTrue(ctx, `(() => { const fd = [...new FormData(document.getElementById('f')).entries()]; return fd.length === 1 && fd[0][0] === 'code' && fd[0][1] === '042819'; })()`) {
		t.Fatal("form serialization should submit exactly one code=042819 field")
	}
}

func assertOTPBackspaceAndNav(t *testing.T, ctx context.Context) {
	t.Helper()
	if err := chromedp.Do(ctx, chromedp.KeyEvent(kb.Backspace), chromedp.KeyEvent(kb.Backspace)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.getElementById('otp-e2e').value === '0428' && document.activeElement?.getAttribute('data-hui-otp-cell') === '4'`) {
		t.Fatal("Backspace did not clear and step back to previous cell")
	}
	if err := chromedp.Do(ctx, chromedp.KeyEvent(kb.ArrowLeft)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.activeElement?.getAttribute('data-hui-otp-cell') === '3'`) {
		t.Fatal("ArrowLeft did not move to cell 3")
	}
	if err := chromedp.Do(ctx, chromedp.KeyEvent(kb.Tab)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.activeElement?.getAttribute('data-hui-otp-cell') === '4'`) {
		t.Fatal("Tab did not advance to cell 4")
	}
}

func assertOTPPasteAutofillAndReset(t *testing.T, ctx context.Context) {
	t.Helper()
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		const cell = document.querySelector('[data-hui-otp-cell="4"]');
		cell.focus();
		const dt = new DataTransfer();
		dt.setData('text/plain', '009-321');
		cell.dispatchEvent(new ClipboardEvent('paste', { bubbles: true, cancelable: true, clipboardData: dt }));
	})()`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.getElementById('otp-e2e').value === '009321' && [...document.querySelectorAll('[data-hui-otp-cell]')].map(c => c.value).join('') === '009321'`) {
		t.Fatal("pasting formatted 6-digit code did not distribute cleanly across all cells")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		const c0 = document.querySelector('[data-hui-otp-cell="0"]');
		c0.value = '123456';
		c0.dispatchEvent(new Event('input', { bubbles: true }));
	})()`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.getElementById('otp-e2e').value === '123456' && [...document.querySelectorAll('[data-hui-otp-cell]')].map(c => c.value).join('') === '123456'`) {
		t.Fatal("SMS autofill into cell 0 did not distribute across all cells")
	}
	assertOTPInvalidAfterBlur(t, ctx)
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('f').reset()`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.getElementById('otp-e2e').value === '' && [...document.querySelectorAll('[data-hui-otp-cell]')].every(c => c.value === '')`) {
		t.Fatal("form reset did not clear segmented cells")
	}
}

func assertOTPInvalidAfterBlur(t *testing.T, ctx context.Context) {
	t.Helper()
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`new Promise(done => {
		const digit = document.querySelector('[data-hui-otp-cell="0"]');
		digit.focus();
		digit.blur();
		document.getElementById('otp-e2e').setAttribute('aria-invalid', 'true');
		// Read after the field's deferred focusout check of the valid digit.
		setTimeout(done, 0);
	})`, chromedp.EvalAwaitPromise)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.getElementById('otp-e2e').getAttribute('aria-invalid') === 'true' &&
		document.querySelector('[data-hui-otp]').hasAttribute('data-invalid') &&
		[...document.querySelectorAll('[data-hui-otp-cell]')].every(c => c.getAttribute('aria-invalid') === 'true')`) {
		t.Fatal("aria-invalid mutation on canonical input did not mirror to cells")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('otp-e2e').removeAttribute('aria-invalid')`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `!document.querySelector('[data-hui-otp]').hasAttribute('data-invalid') &&
		[...document.querySelectorAll('[data-hui-otp-cell]')].every(c => !c.hasAttribute('aria-invalid'))`) {
		t.Fatal("clearing the code error left digits marked invalid")
	}
}

func TestE2E_OneTimeCodeCanonicalAutofill(t *testing.T) {
	t.Parallel()
	field := Field(FieldProps{Label: "Recovery code", For: "otp"}, nil, func(c FieldControl) render.HTML {
		return OneTimeCode(OneTimeCodeProps{ID: c.ID, Name: "code"}, nil)
	})
	ctx := behaviorPage(t, startBehaviorServer(t, string(field)))
	if !pollTrue(ctx, `!!document.querySelector('[data-hui-otp-ready]')`) {
		t.Fatal("OTP not bound")
	}
	if got := axNameOf(t, ctx, "[data-hui-otp-cells]"); got != "Recovery code" {
		t.Errorf("group named %q", got)
	}
	got := evalString(t, ctx, `(() => {
		const input=document.getElementById('otp'), cells=[...document.querySelectorAll('[data-hui-otp-cell]')];
		function fill(type,value) {
			input.value=value;
			input.dispatchEvent(new Event(type,{bubbles:true}));
			return cells.map(c=>c.value).join('');
		}
		const before=fill('input','012-345'), after=fill('change','789012');
		cells[2].dispatchEvent(new KeyboardEvent('keydown',{key:'Delete',bubbles:true}));
		return [before,after,cells.map(c=>c.value||'_').join(''),input.value].join('/');
	})()`)
	if got != "012345/789012/78_012/78012" {
		t.Fatalf("canonical input/change and cell deletion: %q", got)
	}
}

// The browser honours autofocus once per document, so a code a client
// navigation brings takes focus from the page, and from nothing in use.
func TestE2E_OneTimeCodeAutofocusAfterArrival(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	code := func(id string) string {
		return string(OneTimeCode(OneTimeCodeProps{Name: "code", ID: id, Digits: 4, Autofocus: true}, nil))
	}
	ctx := behaviorPage(t, startBehaviorServer(t, `<button id="busy">Busy</button><main id="page" tabindex="-1"></main><div id="first">`+code("one")+`</div>`))
	if !pollTrue(ctx, `document.activeElement?.closest('#first') && document.activeElement.getAttribute('data-hui-otp-cell') === '0'`) {
		t.Fatal("a fresh page did not put the cursor in the first cell")
	}
	for from, want := range map[string]string{"page": "0", "busy": "null"} {
		if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
			const page = document.getElementById('page');
			document.getElementById('`+from+`').focus();
			page.innerHTML = `+strconv.Quote(code("two"))+`;
			window.__gofastr._moduleScanners['headless-otp'](page);
			window.settled = false;
			requestAnimationFrame(() => requestAnimationFrame(() => { window.settled = true; }));
		})()`)); err != nil {
			t.Fatal(err)
		}
		if !pollTrue(ctx, `window.settled && String(document.activeElement.getAttribute('data-hui-otp-cell')) === '`+want+`'`) {
			t.Errorf("from %s the focus is not where it should be, cell %s", from, want)
		}
	}
}
