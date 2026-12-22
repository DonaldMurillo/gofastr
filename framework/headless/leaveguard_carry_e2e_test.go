package headless

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"

	"github.com/chromedp/chromedp"
)

const carryPage = `<form id="save" action="/save" method="POST" data-cui-spa data-hui-leave-guard><input id="save-name" name="name"><button id="go" type="submit">Save</button></form>
<details><summary>More</summary><form id="other" action="/other" method="POST" data-cui-spa data-hui-leave-guard>
<input type="hidden" name="was" value="new" data-hui-carry><input type="hidden" name="return" value="new">
<textarea id="words" name="words"></textarea><select id="pick" name="pick"><option>a</option><option>b</option></select><input type="checkbox" id="box" name="box" value="1">%FILE%</form></details>`

// carryServer answers a save with the page it came from, or with another.
func carryServer(t *testing.T, page, back string) *behaviorServer {
	return startBehaviorServer(t, page, func(mux *http.ServeMux) {
		mux.HandleFunc("/save", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, back, http.StatusSeeOther) })
	})
}

func replaceFile(page, input string) string { return strings.Replace(page, "%FILE%", input, 1) }

const carryType = `for (const [id, v] of [['words', 'half written'], ['pick', 'b'], ['box', true], ['save-name', 'x']]) { const e = document.getElementById(id); typeof v === 'boolean' ? e.checked = v : e.value = v; e.dispatchEvent(new Event('input', {bubbles: true})); }
document.querySelector('[name=was]').value = 'old'; document.querySelector('[name=return]').value = 'old';`

// A save that comes back to its page keeps what another form on it holds, and does not ask.
func TestLeaveGuardCarriesTheOtherForm(t *testing.T) {
	b := carryServer(t, replaceFile(carryPage, ""), "/?notice=saved")
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `!!window.__gofastr._leaveGuard`) {
		t.Fatal("the leave guard never loaded")
	}
	var got, left string
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](carryType), chromedp.Click(chromedp.ID(`go`)))
	// The first polls can meet the page as it leaves.
	back := false
	for end := time.Now().Add(6 * time.Second); !back && time.Now().Before(end); {
		back = pollTrue(ctx, `location.search === '?notice=saved' && !!document.getElementById('other')?.hasAttribute('data-hui-dirty')`)
	}
	if !back {
		t.Fatal("the save did not bring the page back with the other form's edit in it")
	}
	chromedptest.MustDo(t, ctx,
		chromedptest.EvalInto(`[words.value, pick.value, box.checked, document.querySelector('[name=was]').value, document.querySelector('[name=return]').value, document.querySelector('details').open, document.getElementById('save-name').value, document.getElementById('save').hasAttribute('data-hui-dirty')].join('|')`, &got),
		chromedptest.EvalInto(`sessionStorage.getItem('gofastr:carry') || ''`, &left))
	if want := "half written|b|true|old|new|true||false"; got != want {
		t.Errorf("after the redraw the page holds %q, want %q", got, want)
	}
	if left != "" {
		t.Errorf("the words stayed in the tab's storage: %s", left)
	}
}

// Words are put aside only for the same page, and only when all of them can come back.
func TestLeaveGuardCarriesNothingElsewhere(t *testing.T) {
	for name, c := range map[string]struct{ back, extra, script string }{
		"another page": {back: "/away"},
		"a file":       {back: "/", script: `document.getElementById('file').dispatchEvent(new Event('change', {bubbles: true}));`},
	} {
		t.Run(name, func(t *testing.T) {
			b := carryServer(t, replaceFile(carryPage, `<input type="file" id="file" name="file">`), c.back)
			ctx := behaviorPage(t, b)
			if !pollTrue(ctx, `!!window.__gofastr._leaveGuard`) {
				t.Fatal("the leave guard never loaded")
			}
			var kept string
			var dirty bool
			chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](carryType+c.script+`window.__gofastr._leaveGuard.carry(`+"`"+c.back+"`"+`);`),
				chromedptest.EvalInto(`sessionStorage.getItem('gofastr:carry') || ''`, &kept),
				chromedptest.EvalInto(`document.getElementById('other').hasAttribute('data-hui-dirty')`, &dirty))
			if kept != "" || !dirty {
				t.Errorf("carried %q, still dirty %v; want nothing carried and the edit still guarded", kept, dirty)
			}
		})
	}
}

// Words for a form the redrawn page no longer has are shown, not dropped.
func TestLeaveGuardShowsWordsWhoseFormIsGone(t *testing.T) {
	b := carryServer(t, replaceFile(carryPage, ""), "/")
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `!!window.__gofastr._leaveGuard`) {
		t.Fatal("the leave guard never loaded")
	}
	// The form leaves the page the save comes back to before the guard looks for it.
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](carryType+`window.__gofastr._leaveGuard.carry('/?notice=saved');
const kept = JSON.parse(sessionStorage.getItem('gofastr:carry')); kept.forms.find((f) => f.said === 'half written').at[0] = '/no-such-form'; sessionStorage.setItem('gofastr:carry', JSON.stringify(kept)); location.reload();`))
	if !pollTrue(ctx, `/What you wrote was not sent\.[\s\S]*half written/.test(document.body.innerText)`) {
		t.Error("the words of a form that is gone are nowhere on the page")
	}
}
