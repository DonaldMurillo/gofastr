package runtime

// What a save's success may do to a form the reader kept editing, and
// what a queued JSON save sends once the form's controls changed.

import (
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// TestSaveSuccessKeepsNewerEdits: the reader saves, then types on
// without saving while that save is in flight (in flight), or saves a
// second value that queues and then types on (queued). When the save
// answers 200 the form is not reported clean and a
// data-cui-rpc-reset form is not reset: the typed value stays and the
// leave guard keeps it dirty. A save with nothing typed after it still
// reports clean and resets (untouched). Before the fix every success
// reported clean and reset, erasing the unsaved "three".
func TestSaveSuccessKeepsNewerEdits(t *testing.T) {
	chromedptest.Parallel(t)
	forms := map[string]string{
		"rpc":   strings.Replace(commitForm("rpc"), `data-cui-rpc-method="POST"`, `data-cui-rpc-method="POST" data-cui-rpc-reset`, 1),
		"plain": commitForm("plain"),
	}
	for kind, form := range forms {
		for _, tc := range []struct{ name, flow, results, value string }{
			{"in flight", `setEmail('one'); save(); await held(1); setEmail('three'); window.__held[0]();`, `[]`, "three"},
			{"queued", `setEmail('one'); save(); await held(1); setEmail('two'); save(); await tick(); setEmail('three'); window.__held[0](); await held(2); window.__held[1]();`, `[]`, "three"},
			{"untouched", `setEmail('one'); save(); await held(1); window.__held[0]();`, `[true]`, map[bool]string{true: "", false: "one"}[kind == "rpc"]},
		} {
			t.Run(kind+" "+tc.name, func(t *testing.T) { saveKeepsEdits(t, form, tc.flow, tc.results, tc.value) })
		}
	}
}

// editFlow defines the helpers a flow script uses: setEmail, save (a
// click on Save), tick (a beat for the submit bridge, which dispatches
// after a microtask, to take the save) and held(n) (wait until n saves
// are held).
const editFlow = `const setEmail = (v) => { document.getElementById('email').value = v; };
const save = () => document.getElementById('save').click();
const tick = () => new Promise((r) => setTimeout(r, 100));
const held = async (n) => { for (let i = 0; i < 200 && window.__held.length < n; i++) await new Promise((r) => setTimeout(r, 25)); };`

func runHeldSaveFlow(t *testing.T, srvURL, setupJS, flow string, settle time.Duration, tail ...chromedp.Action[chromedp.Void]) {
	t.Helper()
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	actions := []chromedp.Action[chromedp.Void]{
		chromedp.Navigate(srvURL + "/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer) + `; ` + setupJS),
		chromedp.Evaluate[chromedp.Void](`(async () => { `+editFlow+` `+flow+` })()`, chromedp.EvalAwaitPromise),
		chromedp.Sleep(settle),
	}
	if err := chromedp.Do(ctx, append(actions, tail...)...); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
}

func saveKeepsEdits(t *testing.T, form, flow, wantResults, wantValue string) {
	srv := commitSite(t, form, true, false)
	var results, value string
	runHeldSaveFlow(t, srv.URL, recordResults, flow, 500*time.Millisecond,
		chromedptest.EvalInto(`JSON.stringify(window.__results)`, &results),
		chromedptest.EvalInto(`document.getElementById('email').value`, &value),
	)
	if results != wantResults || value != wantValue {
		t.Errorf("after the save answered: results %s, field %q; want %s, %q", results, value, wantResults, wantValue)
	}
}

// pairForm is a form whose bool field renders the hidden + checkbox
// pair, as kind sends it: a data-cui-rpc form or a plain JSON form.
func pairForm(kind string) string {
	open := `<form id="f" data-cui-rpc="/rpc/refuse" data-cui-rpc-method="POST">`
	if kind == "plain" {
		open = `<form id="f" action="/rpc/refuse" method="POST" enctype="application/json">`
	}
	return open + `<input type="hidden" name="x" value="false"><input type="checkbox" id="x" name="x" value="true" checked>` +
		`<input id="email" name="email" value=""><button type="submit" id="save">Save</button></form>`
}

// TestQueuedJSONSendsTheConfirmedPair: a JSON save queued behind the
// one in flight, then the pair's checkbox leaves the form before the
// queued save goes out. It sends the pair as one value, "true", as it
// read when the reader saved. Before the fix the body was built when it
// went out, from the controls then: the lone hidden input split the
// pair into ["false","true"].
func TestQueuedJSONSendsTheConfirmedPair(t *testing.T) {
	chromedptest.Parallel(t)
	for _, kind := range []string{"rpc", "plain"} {
		t.Run(kind, func(t *testing.T) { queuedPairSent(t, kind) })
	}
}

func queuedPairSent(t *testing.T, kind string) {
	srv := commitSite(t, pairForm(kind), true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var second string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)),
		setEmail("one"),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
		setEmail("two"),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('x').remove(); window.__held[0]()`),
		chromedp.Poll[chromedp.Void](`window.__bodies.length === 2`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(`window.__bodies[1]`, &second),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !strings.Contains(second, `"x":"true"`) || !strings.Contains(second, `"email":"two"`) {
		t.Errorf("queued save sent %s, want the pair as \"x\":\"true\" with \"email\":\"two\"", second)
	}
}
