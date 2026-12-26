package headless

import (
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"

	"github.com/chromedp/chromedp"
)

// An edit taken back is no edit: the guard compares each control with
// what the page rendered or, after a save that kept the form, with what
// was saved.
func TestLeaveGuardForgetsAnEditTakenBack(t *testing.T) {
	t.Parallel()
	b := startBehaviorServer(t, leaveGuardBody(`<form id="gf" data-hui-leave-guard data-cui-rpc="/__hui/ok" data-cui-rpc-method="POST">
		<textarea id="gf-text" name="text">first</textarea>
		<select id="gf-pick" name="pick"><option>a</option><option selected>b</option></select>
		<input type="checkbox" id="gf-box" name="box">
		<label><input type="radio" id="gf-r1" name="r" value="1" checked>1</label><label><input type="radio" id="gf-r2" name="r" value="2">2</label>
		<input type="hidden" id="gf-hidden" name="h" value="x">
		<button id="gf-save" type="submit">Save</button></form>`))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `!!window.__gofastr.loadedModules['headless-leaveguard']`) {
		t.Fatal("the guard marker never loaded headless-leaveguard")
	}
	set := `(id, v) => { const e = document.getElementById(id); typeof v === 'boolean' ? e.checked = v : e.value = v; e.dispatchEvent(new Event('change', {bubbles: true})); return document.getElementById('gf').hasAttribute('data-hui-dirty'); }`
	steps := []struct {
		name, call string
		dirty      bool
	}{
		{"typed", `('gf-text', 'second')`, true},
		{"typed back", `('gf-text', 'first')`, false},
		{"picked", `('gf-pick', 'a')`, true},
		{"ticked too", `('gf-box', true)`, true},
		{"picked back, still ticked", `('gf-pick', 'b')`, true},
		{"unticked", `('gf-box', false)`, false},
		{"other radio", `('gf-r2', true)`, true},
		{"first radio again", `('gf-r1', true)`, false},
	}
	check := func(name, call string, want bool) {
		t.Helper()
		var got bool
		chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(`+set+`)`+call, &got))
		if got != want {
			t.Errorf("%s: dirty = %v, want %v", name, got, want)
		}
	}
	for _, s := range steps {
		check(s.name, s.call, s.dirty)
	}
	check("before the save", `('gf-text', 'second')`, true)
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`gf-save`)),
		chromedp.Poll[chromedp.Void](`!document.getElementById('gf').hasAttribute('data-hui-dirty')`, chromedp.WithPollingTimeout(5*time.Second)))
	check("back to the rendered words, which are not the saved ones", `('gf-text', 'first')`, true)
	check("the saved words", `('gf-text', 'second')`, false)
	// A hidden input's rendered value follows its value, so its edit cannot be compared.
	check("hidden", `('gf-hidden', 'y')`, true)
	check("another control taken back", `('gf-text', 'second')`, true)
}
