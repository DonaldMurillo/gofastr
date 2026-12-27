package runtime

import (
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"

	"github.com/chromedp/chromedp"
)

// A refusal that names no field stays in a form the reader types into
// until the next answer, and is not toasted as well while that line is
// in view; a form that is only a button keeps its shape and is toasted.
func TestRefusalNamingNoFieldStaysInTheForm(t *testing.T) {
	chromedptest.Parallel(t)
	url := typedRefusalServer(t, `<form id="typed" data-cui-rpc="/rpc/plain" data-cui-rpc-method="POST"><textarea name="body">words</textarea><button id="save" type="submit">Save</button></form>
<form id="far" data-cui-rpc="/rpc/plain" data-cui-rpc-method="POST"><button id="top" type="submit">Save</button><textarea name="body">words</textarea>`+strings.Repeat("<p>line</p>", 80)+`</form>
<form id="low" data-cui-rpc="/rpc/plain" data-cui-rpc-method="POST"><div id="tall" style="height:90vh"></div><textarea name="body">words</textarea><button id="again" type="submit">Save</button></form>
<form id="bare" data-cui-rpc="/rpc/plain" data-cui-rpc-method="POST"><input type="hidden" name="id" value="1"><button id="press" type="submit">Close</button></form>`, "title")
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	wait := chromedp.WithPollingTimeout(5 * time.Second)
	var lines, bare, toasts int
	var words string
	chromedptest.MustDo(t, ctx, chromedp.Navigate(url),
		chromedp.Click(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`document.getElementById('cui-form-errors')?.textContent === 'validation failed'`, wait),
		chromedp.Click(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`document.getElementById('cui-form-errors').textContent === ''`, wait),
		chromedp.Poll[chromedp.Void](`document.getElementById('cui-form-errors').textContent === 'validation failed'`, wait),
		chromedptest.EvalInto(`window.__toasts.length`, &toasts),
		chromedp.Click(chromedp.ID(`top`)), chromedp.Poll[chromedp.Void](`window.__toasts.length === 1`, wait),
		chromedp.Click(chromedp.ID(`press`)), chromedp.Poll[chromedp.Void](`window.__toasts.length === 2`, wait),
		chromedptest.EvalInto(`document.querySelectorAll('#typed > [data-hui-field-error]').length`, &lines),
		chromedptest.EvalInto(`document.querySelector('#typed').lastElementChild.textContent`, &words),
		chromedptest.EvalInto(`document.querySelectorAll('#bare > [data-hui-field-error]').length`, &bare))
	// A line just under the window comes into view, and is not toasted.
	var low string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`(() => { const b = document.getElementById('again'); scrollTo(0, scrollY + b.getBoundingClientRect().bottom - innerHeight); b.click(); })()`),
		chromedp.Poll[chromedp.Void](`document.querySelector('#low > [data-hui-field-error]')`, wait),
		chromedptest.EvalInto(`(() => { const b = document.querySelector('#low > [data-hui-field-error]').getBoundingClientRect(); return [b.top > -1 && b.bottom < innerHeight + 1, window.__toasts.length].join(); })()`, &low))
	if low != "true,2" {
		t.Errorf("a line just out of sight: [in view, toasts] = %s", low)
	}
	if lines != 1 || words != "validation failed" {
		t.Errorf("two refusals left %d lines, the last %q; want one with the server's message", lines, words)
	}
	if toasts != 0 {
		t.Errorf("%d toasts repeat a line the reader can see", toasts)
	}
	if bare != 0 {
		t.Errorf("a form with nothing to type into got %d error lines", bare)
	}
}

// The error under a refused field goes once the reader has changed that
// field, with its mark and its description; the others keep theirs.
func TestAChangedFieldLosesItsRefusal(t *testing.T) {
	chromedptest.Parallel(t)
	url := typedRefusalServer(t, `<form id="f" data-cui-rpc="/rpc/fields" data-cui-rpc-method="POST">
<div data-hui-field><label for="a">A</label><input id="a" name="title" aria-describedby="hint"><p id="hint">Hint</p></div>
<div data-hui-field><label for="b">B</label><input id="b" name="other" aria-invalid="true" aria-describedby="b-error"><p id="b-error" data-hui-field-error="filled">Kept</p></div>
<button id="save" type="submit">Save</button></form>`, "title")
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	wait := chromedp.WithPollingTimeout(5 * time.Second)
	state := `(() => { const a = document.getElementById('a'), b = document.getElementById('b'); return [a.getAttribute('aria-invalid'), a.getAttribute('aria-describedby'), document.querySelectorAll('#f [data-hui-field-error="live"]').length, b.getAttribute('aria-invalid')].join(); })()`
	var refused, changed string
	chromedptest.MustDo(t, ctx, chromedp.Navigate(url),
		chromedp.Click(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`document.getElementById('a').getAttribute('aria-invalid') === 'true'`, wait),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('b').setAttribute('aria-invalid', 'true')`),
		chromedptest.EvalInto(state, &refused),
		chromedp.SendKeys(chromedp.ID(`a`), "Words"), chromedptest.EvalInto(state, &changed))
	if refused != "true,hint a-error,1,true" {
		t.Fatalf("after the refusal [invalid, described by, error lines, other invalid] = %s", refused)
	}
	if changed != ",hint,0,true" {
		t.Errorf("after the change [invalid, described by, error lines, other invalid] = %s", changed)
	}
}

// A field the browser or its own check still refuses keeps that mark as the reader types, also after a refusal
// has loaded this module; only the server's refusal goes with the change.
func TestAChangedFieldKeepsAnotherChecksMark(t *testing.T) {
	chromedptest.Parallel(t)
	url := typedRefusalServer(t, `<form id="f" data-cui-rpc="/rpc/fields" data-cui-rpc-method="POST" novalidate>
<div data-hui-field><label for="a">A</label><input id="a" name="title"></div>
<div data-hui-field><label for="mail">M</label><input id="mail" name="mail" type="email"></div>
<button id="save" type="submit">Save</button></form>
<form><div data-hui-field><label for="json">J</label><input id="json" name="json"></div></form>`, "title")
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	wait := chromedp.WithPollingTimeout(5 * time.Second)
	marks := `['a', 'json', 'mail'].map((id) => document.getElementById(id).getAttribute('aria-invalid')).join()`
	var broken, mended string
	chromedptest.MustDo(t, ctx, chromedp.Navigate(url),
		// What the JSON hook and the validity module do as a value changes.
		chromedp.Evaluate[chromedp.Void](`document.addEventListener('input', ({target: t}) => { if (t.id === 'json') { const bad = !t.value.endsWith('}'); t.setCustomValidity(bad ? 'no' : ''); bad ? t.setAttribute('aria-invalid', 'true') : t.removeAttribute('aria-invalid'); } });
document.addEventListener('focusout', ({target: t}) => { if (t.id === 'mail') setTimeout(() => t.matches(':user-invalid') && t.setAttribute('aria-invalid', 'true')); })`),
		chromedp.Click(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`document.getElementById('a').getAttribute('aria-invalid') === 'true'`, wait),
		chromedp.SendKeys(chromedp.ID(`mail`), "x"), chromedp.SendKeys(chromedp.ID(`a`), "Words"),
		chromedp.Poll[chromedp.Void](`document.getElementById('mail').getAttribute('aria-invalid') === 'true'`, wait),
		chromedp.SendKeys(chromedp.ID(`json`), "{1"), chromedp.SendKeys(chromedp.ID(`mail`), "y"), chromedptest.EvalInto(marks, &broken),
		chromedp.SendKeys(chromedp.ID(`json`), "}"), chromedp.SendKeys(chromedp.ID(`mail`), "@client.test"), chromedptest.EvalInto(marks, &mended))
	if broken != ",true,true" {
		t.Errorf("while the values are wrong the marks are %q, want the two checks' to stand", broken)
	}
	if mended != ",," {
		t.Errorf("once they are right the marks are %q, want none", mended)
	}
}

// The first click on Save after a correction sends the form. The error left
// as the mouse went down once, and the button moved out from under it.
func TestSaveAfterACorrectionTakesOneClick(t *testing.T) {
	chromedptest.Parallel(t)
	url := typedRefusalServer(t, `<form id="f" data-cui-rpc="/rpc/fields" data-cui-rpc-method="POST">
<div data-hui-field><label for="a">A</label><input id="a" name="title"></div>
<button id="save" type="submit">Save</button></form>`, "title")
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	wait := chromedp.WithPollingTimeout(5 * time.Second)
	refused := chromedp.Poll[chromedp.Void](`document.getElementById('a').getAttribute('aria-invalid') === 'true'`, wait)
	if err := chromedp.Do(ctx, chromedp.Navigate(url), chromedp.Click(chromedp.ID(`save`)), refused,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-field-error="live"]').style.height = '80px'`),
		chromedp.SendKeys(chromedp.ID(`a`), "Words"), chromedp.Click(chromedp.ID(`save`)), refused); err != nil {
		t.Fatalf("the click on Save sent nothing: %v", err)
	}
}

// A notice that an earlier save went through does not stand beside the
// refusal of the next one.
func TestARefusalTakesTheSavedNoticeAway(t *testing.T) {
	chromedptest.Parallel(t)
	url := typedRefusalServer(t, `<p id="saved" data-cui-clear-on-refusal>Saved.</p><p id="other">Stays.</p>
<form id="f" data-cui-rpc="/rpc/plain" data-cui-rpc-method="POST"><textarea name="body">words</textarea><button id="save" type="submit">Save</button></form>`, "title")
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var left string
	chromedptest.MustDo(t, ctx, chromedp.Navigate(url), chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`document.querySelector('#f > [data-hui-field-error]')`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.EvalInto(`[!!document.getElementById('saved'), !!document.getElementById('other')].join()`, &left))
	if left != "false,true" {
		t.Errorf("after the refusal [saved notice, other words] stand: %s", left)
	}
}
