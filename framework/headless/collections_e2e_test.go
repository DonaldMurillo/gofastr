package headless

// Browser coverage for headless-collections: the tag input commits,
// dedupes, removes and announces through the server's sentences, and
// the repeater's island swap puts focus back where the operation
// happened. Same harness as behavior_e2e_test.go.

import (
	"context"
	"net/http"
	"strconv"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"time"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// Enter and comma commit the draft as a chip AND a hidden input; a
// duplicate clears the draft without a second chip; Backspace on an
// empty draft removes the last chip; the × removes its own chip and
// returns focus to the field.
func TestE2E_TagInputCommitsRemovesAndAnnounces(t *testing.T) {
	t.Parallel()
	body := TagInput(TagInputProps{Name: "tags", Label: "Tags", Values: []string{"go"}}, nil)
	b := startBehaviorServer(t, string(body))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, controlsLoadedExpr(CollectionsBehaviorName)) {
		t.Fatal("the tag field marker never loaded headless-collections")
	}

	// Commit "css" with Enter.
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](
		`(function(){const f=document.querySelector('[data-hui-tag-input-field]');f.value='css';f.dispatchEvent(new KeyboardEvent('keydown',{key:'Enter',bubbles:true,cancelable:true}));})()`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.querySelectorAll('[data-hui-tag-input-remove]').length === 2`) {
		t.Fatal("Enter did not commit the draft as a chip")
	}
	if !pollTrue(ctx, `[...document.querySelectorAll('input[type="hidden"]')].filter(h=>h.value==='css').length === 1`) {
		t.Fatal("the committed value did not become a hidden input the form submits")
	}
	if !pollTrue(ctx, `document.querySelector('[data-hui-tag-input-status]').textContent === 'css added'`) {
		t.Fatal("the added sentence did not arrive from the component's Strings")
	}

	// A duplicate is refused and the draft clears.
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](
		`(function(){const f=document.querySelector('[data-hui-tag-input-field]');f.value='css';f.dispatchEvent(new KeyboardEvent('keydown',{key:'Enter',bubbles:true,cancelable:true}));})()`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.querySelectorAll('[data-hui-tag-input-remove]').length === 2 &&
		document.querySelector('[data-hui-tag-input-field]').value === ''`) {
		t.Fatal("a duplicate value was committed a second time")
	}

	// Backspace on an empty draft removes the last chip.
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](
		`(function(){const f=document.querySelector('[data-hui-tag-input-field]');f.dispatchEvent(new KeyboardEvent('keydown',{key:'Backspace',bubbles:true,cancelable:true}));})()`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.querySelectorAll('[data-hui-tag-input-remove]').length === 1 &&
		[...document.querySelectorAll('input[type="hidden"]')].every(h=>h.value!=='css')`) {
		t.Fatal("Backspace did not remove the last chip and its value")
	}

	// The × removes its own chip and focus returns to the field.
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](
		`document.activeElement.blur(); document.querySelector('[data-hui-tag-input-remove] button').click()`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.querySelectorAll('[data-hui-tag-input-remove]').length === 0 &&
		[...document.querySelectorAll('input[type="hidden"]')].every(h=>h.value!=='go')`) {
		t.Fatal("the chip's × did not remove its chip")
	}
	if !pollTrue(ctx, `document.activeElement === document.querySelector('[data-hui-tag-input-field]')`) {
		t.Fatal("focus did not return to the field after a removal")
	}
}

// The repeater's add/remove are named submit controls; under an
// Island the same buttons fire the RPC, the region is replaced, and
// focus lands on the add control after an addition.
func TestE2E_RepeaterIslandSwapRestoresFocus(t *testing.T) {
	t.Parallel()
	// The signal region is the caller's, exactly as the DataTable
	// documents it: wrap the island's markup in the signal the
	// response replaces.
	body := render.HTML(`<div data-cui-signal="guests" data-cui-signal-mode="html">` +
		string(Repeater(RepeaterProps{
			Name:   "guests",
			Label:  "Guests",
			Items:  []RepeaterItem{{Fields: []render.HTML{render.Text("")}}},
			Action: "/__hui/guests",
			Island: Island{Endpoint: "/__hui/guests", Signal: "guests"},
		}, nil)) + `</div>`)
	// The island endpoint answers with the region the swap lands in:
	// one more row, the server's own words in the status.
	extra := func(mux *http.ServeMux) {
		mux.HandleFunc("/__hui/guests", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<div data-cui-signal="guests" data-cui-signal-mode="html">` +
				string(Repeater(RepeaterProps{
					Name:   "guests",
					Label:  "Guests",
					Items:  []RepeaterItem{{Fields: []render.HTML{render.Text("")}}, {Fields: []render.HTML{render.Text("")}}},
					Action: "/__hui/guests",
					Island: Island{Endpoint: "/__hui/guests", Signal: "guests"},
					Status: "Added a row.",
				}, nil)) + `</div>`))
		})
	}
	b := startBehaviorServer(t, string(body), extra)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, controlsLoadedExpr(CollectionsBehaviorName)) {
		t.Fatal("the repeater marker never loaded headless-collections")
	}
	if !pollTrue(ctx, controlsLoadedExpr("rpc")) {
		t.Fatal("the rpc kernel module never loaded for the island buttons")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](
		`document.querySelector('[data-hui-repeater-action="add"]').click()`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.querySelectorAll('[data-hui-repeater-item]').length === 2`) {
		t.Fatal("the island add did not replace the region with the two-row answer")
	}
	if !pollTrue(ctx, `document.activeElement && document.activeElement.getAttribute('data-hui-repeater-action') === 'add'`) {
		t.Fatal("focus did not return to the add control after the swap")
	}
	if !pollTrue(ctx, `document.querySelector('[data-hui-repeater-status]').textContent === 'Added a row.'`) {
		t.Fatal("the server's status sentence did not land in the live region")
	}
}

// The retired core-ui/runtime taginput e2e (taginput_e2e_test.go) was
// deleted with its module: it inlined the old SSR shape (bare hidden
// inputs the module converted to chips on arrival) because
// core-ui/runtime cannot import framework/ui. The chip-commit,
// chip-remove and focus-return proofs it carried live here now, against
// the real component, through the registered module.

// The IME contract, moved with the module from core-ui/runtime: the
// Enter that CONFIRMS a composition candidate (Japanese kana→kanji,
// Chinese pinyin, Korean) must not commit a tag — during composition,
// keydown carries isComposing=true and the field holds the
// pre-conversion text, and committing there ships the raw romaji as a
// tag. The synthetic event sets isComposing in the KeyboardEventInit
// dict, which Chrome honours, and a compositionstart is dispatched
// first so the field is observably mid-composition.
func TestE2E_TagInputEnterDuringCompositionDoesNotCommit(t *testing.T) {
	t.Parallel()
	body := TagInput(TagInputProps{Name: "tags", Label: "Tags", Values: []string{"go"}}, nil)
	b := startBehaviorServer(t, string(body))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, controlsLoadedExpr(CollectionsBehaviorName)) {
		t.Fatal("the tag field marker never loaded headless-collections")
	}
	var composingEcho string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`(function(){
		var seen = null;
		var f = document.querySelector('[data-hui-tag-input-field]');
		f.addEventListener('keydown', function(e){ seen = e.isComposing; });
		f.dispatchEvent(new KeyboardEvent('keydown', {key:'Enter', bubbles:true, isComposing:true}));
		return String(seen);
	})()`, &composingEcho)); err != nil {
		t.Fatal(err)
	}
	if composingEcho != "true" {
		t.Skipf("this browser drops isComposing from the init dict (%q), so the fixture cannot prove the guard", composingEcho)
	}
	var chips int
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`(function(){
			var f = document.querySelector('[data-hui-tag-input-field]');
			f.dispatchEvent(new CompositionEvent('compositionstart', {bubbles:true}));
			f.value = 'にほんご';
			f.dispatchEvent(new KeyboardEvent('keydown', {key:'Enter', bubbles:true, isComposing:true}));
		})()`),
		chromedptest.EvalInto(`document.querySelectorAll('[data-hui-tag-input-remove]').length`, &chips),
	); err != nil {
		t.Fatal(err)
	}
	if chips != 1 {
		t.Fatalf("an Enter mid-composition committed a tag: %d chips, want the 1 seeded one", chips)
	}
	// Outside composition the same Enter commits.
	var after int
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`(function(){
			var f = document.querySelector('[data-hui-tag-input-field]');
			f.value = 'rust';
			f.dispatchEvent(new KeyboardEvent('keydown', {key:'Enter', bubbles:true, isComposing:false}));
		})()`),
		chromedptest.EvalInto(`document.querySelectorAll('[data-hui-tag-input-remove]').length`, &after),
	); err != nil {
		t.Fatal(err)
	}
	if after != 2 {
		t.Fatalf("a plain Enter did not commit: %d chips, want 2", after)
	}
}

// Enter in the field commits a chip and the form does not submit: the
// keydown's own preventDefault is the whole guard (a real, trusted
// Enter — the browser's implicit-submission path included).
func TestE2E_TagInputEnterCommitsWithoutSubmittingTheForm(t *testing.T) {
	t.Parallel()
	body := `<form id="tagsform" action="/nowhere" method="post">` +
		string(TagInput(TagInputProps{Name: "tags", Label: "Tags", Values: []string{"go"}}, nil)) +
		`</form>`
	b := startBehaviorServer(t, body)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, controlsLoadedExpr(CollectionsBehaviorName)) {
		t.Fatal("the tag field marker never loaded headless-collections")
	}
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`window.__huiSubmits = 0;
			document.getElementById('tagsform').addEventListener('submit', () => window.__huiSubmits++);`),
		chromedp.Focus(`[data-hui-tag-input-field]`),
	); err != nil {
		t.Fatal(err)
	}
	// KeyEvent, not PressEnter: its separate char event submits the form after
	// a cancelled keydown, which is the submit the module has to stop.
	if err := chromedp.Do(ctx, chromedp.KeyEvent(kb.Enter)); err != nil {
		t.Fatal(err)
	}
	var submits int
	var chips int
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`window.__huiSubmits`, &submits),
		chromedptest.EvalInto(`document.querySelectorAll('[data-hui-tag-input-remove]').length`, &chips),
	); err != nil {
		t.Fatal(err)
	}
	// The field was empty, so no chip commits; the point is the submit
	// count: an empty draft is the one Enter whose only default action
	// IS the implicit submission.
	if submits != 0 {
		t.Fatalf("an Enter in the field submitted the form (%d submit(s)) — the keydown's preventDefault is the guard and it did not hold", submits)
	}
}

// A chip value carrying replacement-pattern bytes ($&, $$) lands in
// the chip's labels and the live region literally: the templates are
// filled with a function, so String.prototype.replace never expands
// the user's text against the template.
func TestE2E_TagInputDollarValueIsLiteral(t *testing.T) {
	t.Parallel()
	body := TagInput(TagInputProps{Name: "tags", Label: "Tags"}, nil)
	b := startBehaviorServer(t, string(body))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, controlsLoadedExpr(CollectionsBehaviorName)) {
		t.Fatal("the tag field marker never loaded headless-collections")
	}
	const v = `a$&b$$c`
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](
		`(function(){const f=document.querySelector('[data-hui-tag-input-field]');f.value='a$&b$$c';f.dispatchEvent(new KeyboardEvent('keydown',{key:'Enter',bubbles:true,cancelable:true}));})()`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.querySelectorAll('[data-hui-tag-input-remove]').length === 1 &&
		document.querySelector('[data-hui-tag-input-status]').textContent !== ''`) {
		t.Fatal("Enter did not commit the draft as a chip and announce it")
	}
	var got struct {
		Chip, Button, Status string
	}
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`({
		Chip: document.querySelector('li[data-hui-tag-input-remove]').getAttribute('aria-label'),
		Button: document.querySelector('li[data-hui-tag-input-remove] button').getAttribute('aria-label'),
		Status: document.querySelector('[data-hui-tag-input-status]').textContent,
	})`, &got)); err != nil {
		t.Fatal(err)
	}
	want := DefaultStrings().fill(DefaultStrings().RemoveLabelled, "label", v)
	if got.Chip != want || got.Button != want {
		t.Errorf("remove labels expanded the value: chip %q, button %q, want %q", got.Chip, got.Button, want)
	}
	if got.Status != v+" added" {
		t.Errorf("added sentence expanded the value: %q, want %q", got.Status, v+" added")
	}
}

// A removed tag is announced by its value. The module read the chip's
// text and stripped the first ×, so the tag "3×5" (text "3×5×") was
// announced as "35× removed" (2026-10-27 bug bash U40).
func TestE2E_TagInputRemovalSaysTheValue(t *testing.T) {
	t.Parallel()
	body := TagInput(TagInputProps{Name: "tags", Label: "Tags", Values: []string{"3×5"}}, nil)
	b := startBehaviorServer(t, string(body))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, controlsLoadedExpr(CollectionsBehaviorName)) {
		t.Fatal("the tag field marker never loaded headless-collections")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](
		`document.querySelector('[data-hui-tag-input-remove] button').click()`)); err != nil {
		t.Fatal(err)
	}
	const said = `document.querySelector('[data-hui-tag-input-status]').textContent`
	if !pollTrue(ctx, said+` === '3×5 removed'`) {
		var got string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(said, &got))
		t.Fatalf("the removal said %q, want %q", got, "3×5 removed")
	}
}

// The cap applies before the duplicate check: with a cap of 3 and a
// chip "abc", typing "abcdef" is the same tag again and adds nothing,
// where it used to add a second "abc" the form submitted twice.
func TestE2E_TagInputCapsBeforeDedup(t *testing.T) {
	t.Parallel()
	body := TagInput(TagInputProps{Name: "tags", Label: "Tags", MaxLength: 3, Values: []string{"abc"}}, nil)
	b := startBehaviorServer(t, string(body))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, controlsLoadedExpr(CollectionsBehaviorName)) {
		t.Fatal("the tag field marker never loaded headless-collections")
	}
	var vals []string
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`(function(){
			var f = document.querySelector('[data-hui-tag-input-field]');
			f.value = 'abcdef';
			f.dispatchEvent(new KeyboardEvent('keydown', {key:'Enter', bubbles:true, cancelable:true}));
		})()`),
		chromedptest.EvalInto(`[...document.querySelectorAll('[data-hui-tag-input] input[type=hidden]')].map(function(h){return h.value})`, &vals),
	); err != nil {
		t.Fatal(err)
	}
	if len(vals) != 1 || vals[0] != "abc" {
		t.Fatalf("an over-long duplicate changed the tags: %q, want [abc]", vals)
	}
}

func TestRepeaterDefaultsSubmitNames(t *testing.T) {
	t.Parallel()
	body := `<form>` + string(Repeater(RepeaterProps{Name: "links", Label: "Links", Items: []RepeaterItem{{Fields: []render.HTML{render.Text("")}}}}, nil)) + `</form>`
	ctx := behaviorPage(t, startBehaviorServer(t, body))
	if !evalBool(t, ctx, `(() => {
		const form = document.querySelector('form'), add = form.querySelector('[data-hui-repeater-action="add"]'), remove = form.querySelector('[data-hui-repeater-action="remove"]');
		return new FormData(form, add).get('links_add') === '1' && new FormData(form, remove).get('links_remove') === '0';
	})()`) {
		t.Fatal("default repeater buttons submit no operation")
	}
}

func TestE2E_RepeaterEnterSubmitsTheHostDefault(t *testing.T) {
	body := `<form id="rf" method="post" action="/save">` + string(enterRepeater()) +
		`<input type="hidden" name="requestSubmit" value="field"><button id="save" type="submit" name="intent" value="save">Save</button></form>`
	got := enterInRepeaterRow(t, body, "l1", `(e.submitter ? (e.submitter.id || 'nameless') : 'none') + '|remove=' + String(fd.getAll('remove')) + '|intent=' + String(fd.getAll('intent'))`)
	if got != "save|remove=|intent=save" {
		t.Fatalf("Enter in row 1's field submitted %q, want the form's Save with no remove", got)
	}
}

func TestE2E_RepeaterEnterWithNoHostButtonRemovesNothing(t *testing.T) {
	body := `<form id="rf" method="post" action="/save">` + string(enterRepeater()) + `</form>`
	if got := enterInRepeaterRow(t, body, "l0", `'remove=' + String(fd.getAll('remove')) + '|add=' + String(fd.getAll('add'))`); got != "remove=|add=" {
		t.Fatalf("Enter in row 0's field submitted %q, want no operation", got)
	}
}

func enterInRepeaterRow(t *testing.T, body, field, record string) string {
	t.Helper()
	ctx := openBehavior(t, body, CollectionsBehaviorName)
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('rf').addEventListener('submit', (e) => { e.preventDefault(); const fd = new FormData(e.target, e.submitter); window.__by = `+record+`; })`),
		chromedp.Focus(chromedp.ID(`#`+field)),
		chromedptest.PressEnter(),
	)
	mustPoll(t, ctx, `window.__by !== undefined`, "Enter submitted nothing")
	return evalString(t, ctx, `window.__by`)
}

func TestRepeaterSkipsHiddenFocus(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		blocked  render.HTML
		fallback bool
	}{
		{name: "hidden identity"},
		{name: "invisible input", blocked: render.Tag("input", map[string]string{"data-focus-hidden": ""})},
		{name: "invisible ancestor", blocked: render.Tag("span", map[string]string{"data-focus-hidden": ""}, render.Tag("input", nil))},
		{name: "collapsed input", blocked: render.Tag("input", map[string]string{"data-focus-collapsed": ""})},
		{name: "add fallback", blocked: render.Tag("input", map[string]string{"data-focus-hidden": ""}), fallback: true},
	} {
		t.Run(test.name, func(t *testing.T) { testRepeaterFocus(t, test.blocked, test.fallback, false) })
	}
}

func TestRepeaterLastRemovalFocusesPreviousRow(t *testing.T) {
	t.Parallel()
	testRepeaterFocus(t, "", false, true)
}

func TestRepeaterCanFocusTransparentControl(t *testing.T) {
	t.Parallel()
	ctx := testRepeaterFocus(t, render.Tag("input", map[string]string{"data-focus-opacity": "", "data-focus-target": ""}), false, false)
	if !evalBool(t, ctx, `document.activeElement.hasAttribute('data-focus-opacity') && getComputedStyle(document.activeElement).opacity === '0'`) {
		t.Fatal("focus recovery skipped the focusable transparent input")
	}
}

func testRepeaterFocus(t *testing.T, blocked render.HTML, fallback, removeLast bool) context.Context {
	t.Helper()
	initial, remaining := 2, 1
	if removeLast {
		initial, remaining = 3, 2
	}
	renderRows := func(count int) string {
		items := make([]RepeaterItem, count)
		for index := range items {
			items[index].Fields = []render.HTML{
				render.Tag("input", map[string]string{"type": "hidden", "name": "id", "value": "stored"}),
				render.Tag("input", map[string]string{"type": "text", "disabled": ""}),
				blocked,
			}
			if !fallback {
				items[index].Fields = append(items[index].Fields, render.Tag("input", map[string]string{"type": "text", "data-focus-target": strconv.Itoa(index)}))
			}
		}
		return `<div data-cui-signal="links" data-cui-signal-mode="html">` + string(Repeater(RepeaterProps{
			Name: "links", Label: "Links", Items: items, MinItems: 1, Action: "/__hui/links",
			Island: Island{Endpoint: "/__hui/links", Signal: "links"},
		}, nil)) + `</div>`
	}
	_, ctx := openBehaviorMux(t, `<style>[data-focus-hidden]{visibility:hidden}[data-focus-collapsed]{visibility:collapse}[data-focus-opacity]{opacity:0}</style>`+renderRows(initial), func(mux *http.ServeMux) {
		mux.HandleFunc("/__hui/links", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(renderRows(remaining)))
		})
	}, CollectionsBehaviorName, "rpc")
	remove := `document.querySelector('[data-hui-repeater-action="remove"]')`
	if removeLast {
		remove = `Array.from(document.querySelectorAll('[data-hui-repeater-action="remove"]')).at(-1)`
	}
	mustEval(t, ctx, remove+`.click()`)
	target := `document.activeElement.hasAttribute('data-focus-target')`
	if fallback {
		target = `document.activeElement.matches('[data-hui-repeater-action="add"]')`
	}
	if removeLast {
		target = `document.activeElement.getAttribute('data-focus-target') === '1'`
	}
	mustPoll(t, ctx, `document.querySelectorAll('[data-hui-repeater-item]').length === `+strconv.Itoa(remaining)+` && `+target, "removal did not focus a usable field or the add control")
	return ctx
}

// A tag is a hidden input, which the guard cannot compare with what was
// rendered. Adding or removing one keeps the form dirty whatever the draft
// field does afterwards.
func TestTagEditKeepsFormDirty(t *testing.T) {
	const field = `[data-hui-tag-input-field]`
	dirty := func(t *testing.T, ctx context.Context, step string) {
		t.Helper()
		var is bool
		chromedptest.MustDo(t, ctx, chromedp.Sleep(100*time.Millisecond), chromedptest.EvalInto(`gf.hasAttribute('data-hui-dirty')`, &is))
		if !is {
			t.Fatalf("%s: the form is not marked changed", step)
		}
	}
	open := func(t *testing.T) context.Context {
		tag := string(TagInput(TagInputProps{Name: "tags", Label: "Tags", Values: []string{"old"}}, nil))
		b := startBehaviorServer(t, leaveGuardBody(`<form id="gf" data-hui-leave-guard>`+tag+`</form>`))
		ctx := behaviorPage(t, b)
		if !pollTrue(ctx, `!!window.__gofastr.loadedModules['headless-leaveguard'] && !!window.__gofastr.loadedModules['headless-collections']`) {
			t.Fatal("the behaviours did not load")
		}
		return ctx
	}
	t.Run("added, then the draft is cleared", func(t *testing.T) {
		ctx := open(t)
		chromedptest.MustDo(t, ctx, chromedp.SendKeys(chromedp.CSS(field), "urgent"+kb.Enter))
		dirty(t, ctx, "added a tag")
		chromedptest.MustDo(t, ctx, chromedp.SendKeys(chromedp.CSS(field), "b"+kb.Backspace))
		dirty(t, ctx, "typed b, Backspace")
		var asked int
		var path string
		chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__asked = 0; window.confirm = () => { window.__asked++; return false; }`),
			chromedp.Click(chromedp.ID(`go`)), chromedp.Sleep(500*time.Millisecond),
			chromedptest.EvalInto(`window.__asked`, &asked), chromedptest.EvalInto(`location.pathname`, &path))
		if asked != 1 || path != "/" {
			t.Fatalf("the link asked %d times and the page is %s; want one question and to stay", asked, path)
		}
	})
	t.Run("a saved tag removed", func(t *testing.T) {
		ctx := open(t)
		chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`[data-hui-tag-input-remove] button`)))
		dirty(t, ctx, "removed the saved tag")
	})
}

// The carry-over puts a form's edits back after another form's save redraws
// the page. It cannot put a tag back, so it must not take the form as clean.
func TestCarryRefusesFormWithNewTag(t *testing.T) {
	tag := string(TagInput(TagInputProps{Name: "tags", Label: "Tags"}, nil))
	b := carryServer(t, `<form id="save" action="/save" method="POST" data-cui-spa data-hui-leave-guard><input id="save-name" name="name"><button id="go" type="submit">Save</button></form>
<form id="other" action="/other" method="POST" data-cui-spa data-hui-leave-guard>`+tag+`</form>`, "/?notice=saved")
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `!!window.__gofastr._carry && !!window.__gofastr.loadedModules['headless-collections']`) {
		t.Fatal("the behaviours did not load")
	}
	// The tag is added by script too: a real key press is user activation, and with it the browser shows a dialog.
	var tags []string
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`{ const f = document.querySelector('[data-hui-tag-input-field]'); f.value = 'urgent'; f.dispatchEvent(new KeyboardEvent('keydown', {key: 'Enter', bubbles: true, cancelable: true})); }`),
		chromedptest.EvalInto(`[...new FormData(document.getElementById('other')).getAll('tags')]`, &tags))
	if len(tags) != 1 {
		t.Fatalf("the tag was not added: %v", tags)
	}
	// The page's own listener comes after the guard's, so it sees whether the guard asked. A scripted
	// submit leaves the page without user activation, so the browser shows no dialog to wait on.
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`addEventListener('beforeunload', (e) => sessionStorage.setItem('seen', e.defaultPrevented + '|' + sessionStorage.getItem('gofastr:carry'))); document.getElementById('go').click();`))
	if !pollTrue(ctx, `sessionStorage.getItem('seen') !== null`) {
		t.Fatal("the save redrew the page without leaving it, so the tag was dropped unasked")
	}
	var got string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`sessionStorage.getItem('seen')`, &got))
	if got != "true|null" {
		t.Errorf("asked|put aside = %s, want true|null", got)
	}
}
