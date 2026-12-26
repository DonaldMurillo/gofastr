package runtime

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// A polled region keeps the form its open confirm dialog asks about.
func TestPolledRegionWaitsForAnOpenConfirm(t *testing.T) {
	chromedptest.Parallel(t)
	var polls, sent atomic.Int32
	base := startPollServer(t, `<!doctype html><html><head></head><body>
<div id="r" data-cui-poll="5s" data-cui-poll-src="/part"><form method="post" action="/act" data-cui-confirm="Sure?"><button id="b">Go</button></form></div>
`+confirmTemplate+`
<script src="/__gofastr/runtime.js"></script></body></html>`, map[string]http.HandlerFunc{
		"/part": func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintf(w, `<p>poll %d</p>`, polls.Add(1)) },
		"/act":  func(w http.ResponseWriter, _ *http.Request) { sent.Add(1); fmt.Fprint(w, `<p id="done">done</p>`) },
	})
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		chromedp.Click(chromedp.ID(`b`)),
		chromedp.Poll[chromedp.Void](`!!document.querySelector('body > dialog[open]') && window.__gofastr.pollStatus?.ticks > 0`),
		chromedp.Click(`body > dialog [data-cui-confirm-part="accept"]`),
		chromedp.WaitVisible(chromedp.ID(`done`)),
	); err != nil {
		t.Fatal(err)
	}
	if polls.Load() == 0 || sent.Load() != 1 {
		t.Errorf("polled %d times and submitted %d times, want at least one poll and one submit", polls.Load(), sent.Load())
	}
}
