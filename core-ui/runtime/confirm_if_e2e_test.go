package runtime

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// data-cui-confirm-if asks only while a field it matches holds words.
func TestConfirmIfAsksOnlyOverHeldWords(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int32
	base := startPollServer(t, `<!doctype html><html><head></head><body>
<button id="b" data-cui-rpc="/act" data-cui-rpc-method="POST" data-cui-confirm="What you wrote is not sent."
 data-cui-confirm-if="#objection textarea">Approve</button>
<form id="objection"><textarea id="t"></textarea></form>
`+confirmTemplate+`
<script src="/__gofastr/runtime.js"></script></body></html>`, map[string]http.HandlerFunc{
		"/act": func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{}`)
		},
	})
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	press := func(words string, asked bool) {
		t.Helper()
		var open bool
		if err := chromedp.Do(ctx,
			chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`document.getElementById('t').value = %q`, words)),
			chromedp.Click(chromedp.ID(`b`)),
			chromedp.Sleep(600*time.Millisecond),
			chromedptest.EvalInto(`!!document.querySelector('body > dialog[open]')`, &open),
		); err != nil {
			t.Fatal(err)
		}
		if open != asked {
			t.Fatalf("with %q in the field the question was asked: %v, want %v", words, open, asked)
		}
	}
	if err := chromedp.Do(ctx, chromedp.Navigate(base+"/"), chromedp.WaitVisible(chromedp.ID(`b`))); err != nil {
		t.Fatal(err)
	}
	press("", false)
	press("  \n", false)
	if hits.Load() != 2 {
		t.Fatalf("an empty field: %d requests, want 2", hits.Load())
	}
	press("Test it first", true)
	if hits.Load() != 2 {
		t.Fatalf("a request went out behind the question: %d", hits.Load())
	}
	if err := chromedp.Do(ctx, chromedp.Click(`body > dialog [data-cui-confirm-part="accept"]`), chromedp.Sleep(600*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 3 {
		t.Fatalf("after the yes: %d requests, want 3", hits.Load())
	}
}

// A form whose question is not asked still submits when the confirm module is already in: the browser
// drops a requestSubmit made while the first submit event is still being dispatched.
func TestConfirmIfSubmitsAFormOnceLoaded(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int32
	base := startPollServer(t, `<!doctype html><html><head></head><body>
<iframe name="to"></iframe>
<form action="/act" method="POST" target="to" data-cui-confirm="What you wrote is not sent." data-cui-confirm-if="#t"><button id="b">Approve</button></form>
<textarea id="t"></textarea>
`+confirmTemplate+`
<script src="/__gofastr/runtime.js"></script></body></html>`, map[string]http.HandlerFunc{
		"/act": func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			fmt.Fprint(w, `ok`)
		},
	})
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	if err := chromedp.Do(ctx, chromedp.Navigate(base+"/"), chromedp.WaitVisible(chromedp.ID(`b`)),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadModule`),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadModule('confirm').then(() => { window.confirmIn = true; })`),
		chromedp.Poll[chromedp.Void](`window.confirmIn === true`)); err != nil {
		t.Fatal(err)
	}
	for want := int32(1); want <= 2; want++ {
		if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID(`b`)), chromedp.Sleep(600*time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		if got := hits.Load(); got != want {
			t.Fatalf("after press %d the server got %d submits", want, got)
		}
	}
}
