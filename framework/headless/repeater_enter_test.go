package headless

import (
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// The browser proof: Enter in a row's field is the host form's own
// implicit submission. With the module loaded it submits through the
// host's Save (its first submit control outside the repeater), and in
// no case through a Remove.
func TestE2E_RepeaterEnterSubmitsTheHostDefault(t *testing.T) {
	body := `<form id="rf" method="post" action="/save">` + string(enterRepeater()) +
		`<input type="hidden" name="requestSubmit" value="field"><button id="save" type="submit" name="intent" value="save">Save</button></form>`
	got := enterInRepeaterRow(t, body, "l1", `(e.submitter ? (e.submitter.id || 'nameless') : 'none') +
		'|remove=' + String(fd.getAll('remove')) + '|intent=' + String(fd.getAll('intent'))`)
	if got != "save|remove=|intent=save" {
		t.Fatalf("Enter in row 1's field submitted %q, want the form's Save with no remove", got)
	}
}

// With no submit control of its own the host form keeps the hidden
// default's nameless submission: still no Remove.
func TestE2E_RepeaterEnterWithNoHostButtonRemovesNothing(t *testing.T) {
	body := `<form id="rf" method="post" action="/save">` + string(enterRepeater()) + `</form>`
	got := enterInRepeaterRow(t, body, "l0", `'remove=' + String(fd.getAll('remove')) + '|add=' + String(fd.getAll('add'))`)
	if got != "remove=|add=" {
		t.Fatalf("Enter in row 0's field submitted %q, want no operation", got)
	}
}

// enterInRepeaterRow serves body, presses Enter in the field with id
// field, and returns what the #rf submit listener recorded: the JS
// expression record, evaluated with fd as the submission's FormData.
func enterInRepeaterRow(t *testing.T, body, field, record string) string {
	t.Helper()
	b := startBehaviorServer(t, body)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, controlsLoadedExpr(CollectionsBehaviorName)) {
		t.Fatal("the repeater marker never loaded headless-collections")
	}
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('rf').addEventListener('submit', (e) => {
			e.preventDefault();
			const fd = new FormData(e.target, e.submitter);
			window.__by = `+record+`;
		})`),
		chromedp.Focus(chromedp.ID(`#`+field)),
		chromedptest.PressEnter(),
	); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `window.__by !== undefined`) {
		t.Fatal("Enter submitted nothing")
	}
	var got string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`window.__by`, &got)); err != nil {
		t.Fatal(err)
	}
	return got
}
