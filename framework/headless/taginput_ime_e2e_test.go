package headless

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// Safari ends a composition with a keydown whose isComposing is already
// false and whose keyCode is the IME's 229. That Enter confirms the
// conversion; it must not commit the field as a tag (found by
// core-ui/check's keyguard lint, the combobox's e2988bd2 fix applied to
// the tag field).
func TestE2E_TagInputSafariCompositionEnterDoesNotCommit(t *testing.T) {
	t.Parallel()
	body := TagInput(TagInputProps{Name: "tags", Label: "Tags", Values: []string{"go"}}, nil)
	b := startBehaviorServer(t, string(body))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, controlsLoadedExpr(CollectionsBehaviorName)) {
		t.Fatal("the tag field marker never loaded headless-collections")
	}
	var got string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`(function(){
		var f = document.querySelector('[data-hui-tag-input-field]');
		var chips = function () { return document.querySelectorAll('[data-hui-tag-input-remove]').length; };
		f.value = '日本語';
		f.dispatchEvent(new KeyboardEvent('keydown', {key:'Enter', keyCode:229, bubbles:true, cancelable:true}));
		var safari = chips() + ':' + f.value;
		f.dispatchEvent(new KeyboardEvent('keydown', {key:'Enter', bubbles:true, cancelable:true}));
		return safari + '|' + chips();
	})()`, &got)); err != nil {
		t.Fatal(err)
	}
	if got != "1:日本語|2" {
		t.Fatalf("[chips:field after Safari's composition Enter|chips after a plain Enter] = %q, want 1:日本語|2", got)
	}
}

func TestTagInputCommaAndPaste(t *testing.T) {
	t.Parallel()
	body := TagInput(TagInputProps{Name: "tags", Label: "Tags"}, nil)
	ctx := behaviorPage(t, startBehaviorServer(t, "<form>"+string(body)+"</form>"))
	if !pollTrue(ctx, controlsLoadedExpr(CollectionsBehaviorName)) {
		t.Fatal("collections did not load")
	}
	chromedptest.MustDof(t, ctx, "typing a comma",
		chromedp.Evaluate[chromedp.Void](`document.addEventListener('submit', e => {e.preventDefault(); window.submitted = true})`),
		chromedp.SendKeys(`[data-hui-tag-input-field]`, "desktop,"))
	got := evalString(t, ctx, `(() => {
		if (window.submitted) return 'submitted';
		const field = document.querySelector('[data-hui-tag-input-field]');
		const send = (value, inputType, isComposing = false) => {
			field.value = value;
			field.dispatchEvent(new InputEvent('input', {bubbles: true, inputType, isComposing}));
		};
		field.dispatchEvent(new KeyboardEvent('keydown', {key: 'Unidentified', keyCode: 229, bubbles: true}));
		send('one,', 'insertText');
		send('a,b,a', 'insertFromPaste');
		send('日本,', 'insertCompositionText', true);
		if (field.value !== '日本,') return 'committed during composition';
		field.dispatchEvent(new CompositionEvent('compositionend', {bubbles: true}));
		if (field.value) return 'composition left a draft';

		// A paste before the module loaded left text but no input event to handle.
		field.value = 'early,late';
		field.blur();
		return new FormData(field.form).getAll('tags').join('|') + ';' + field.value;
	})()`)
	if got != "desktop|one|a|b|日本|early|late;" {
		t.Fatalf("committed tags and draft = %q", got)
	}
}

// A native maxlength on the draft would refuse the comma after a full tag
// and cut a pasted list, so the script holds each tag to the cap instead.
// The keys and the paste are real: setting value skips the native limit.
func TestTagInputCommaAtTheLengthCap(t *testing.T) {
	t.Parallel()
	body := TagInput(TagInputProps{Name: "tags", Label: "Tags", MaxLength: 3}, nil)
	ctx := behaviorPage(t, startBehaviorServer(t, "<form>"+string(body)+"</form>"))
	if !pollTrue(ctx, controlsLoadedExpr(CollectionsBehaviorName)) {
		t.Fatal("collections did not load")
	}
	const state = `(() => {
		const field = document.querySelector('[data-hui-tag-input-field]');
		return new FormData(field.form).getAll('tags').join('|') + ';' + field.value;
	})()`
	chromedptest.MustDof(t, ctx, "typing a full tag and a comma",
		chromedp.SendKeys(`[data-hui-tag-input-field]`, "abc,"))
	if got := evalString(t, ctx, state); got != "abc;" {
		t.Fatalf("after typing abc, tags and draft = %q, want abc;", got)
	}
	chromedptest.MustDof(t, ctx, "typing past the cap",
		chromedp.SendKeys(`[data-hui-tag-input-field]`, "wxyz"))
	if got := evalString(t, ctx, state); got != "abc;wxy" {
		t.Fatalf("after typing wxyz, tags and draft = %q, want abc;wxy", got)
	}
	evalString(t, ctx, `(() => {
		const field = document.querySelector('[data-hui-tag-input-field]');
		field.focus();
		field.select();
		document.execCommand('insertText', false, 'one,two,three');
		field.blur();
		return '';
	})()`)
	if got := evalString(t, ctx, state); got != "abc|one|two|thr;" {
		t.Fatalf("after pasting a list, tags and draft = %q, want abc|one|two|thr;", got)
	}
}
