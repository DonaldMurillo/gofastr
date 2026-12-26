package runtime

import (
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// holdConfirmSheet makes each component sheet a link that never loads
// until window.__loadSheets() fires their load events.
const holdConfirmSheet = `window.__sheets = [];
window.__loadSheets = () => window.__sheets.forEach((l) => l.dispatchEvent(new Event('load')));
window.__gofastr.loadComponentCSS = (n) => {
  if (document.querySelector('link[data-cui-style="' + n + '"]')) return;
  const l = document.createElement('link');
  l.rel = 'stylesheet';
  l.setAttribute('data-cui-style', n);
  document.head.appendChild(l);
  window.__sheets.push(l);
}`

// TestConfirmWaitingOnSheetStaysOnItsPage: a gated save asked on /a
// whose dialog waits on its sheet. The reader moves to /b and focuses a
// link there, then the sheet loads. No dialog opens on /b, focus stays
// where the reader put it, and nothing is sent. Before the fix the page
// check ran before the sheet wait, so /a's dialog opened modal on /b
// and took focus.
func TestConfirmWaitingOnSheetStaysOnItsPage(t *testing.T) {
	chromedptest.Parallel(t)
	tpl := strings.Replace(confirmTemplate, `<dialog>`, `<dialog data-cui-comp="confirm-probe">`, 1)
	for _, c := range confirmCarriers {
		t.Run(c.name, func(t *testing.T) { confirmSheetAfterNav(t, c.form+tpl, c.click) })
	}
}

func confirmSheetAfterNav(t *testing.T, form, click string) {
	srv := commitSite(t, form, true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var shown, kept bool
	var bodies string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)+`; `+holdConfirmSheet),
		setEmail("on-a"),
		chromedp.Click(chromedp.ID(click)),
		chromedp.Poll[chromedp.Void](`window.__sheets.length > 0`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Click(chromedp.ID(`to-b`)),
		waitOnB,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('to-b').focus(); window.__focused = document.activeElement; window.__loadSheets()`),
		chromedp.Sleep(400*time.Millisecond),
		chromedptest.EvalInto(`!!document.querySelector('body > dialog')`, &shown),
		chromedptest.EvalInto(`document.activeElement === window.__focused`, &kept),
		chromedp.Evaluate[chromedp.Void](acceptConfirm),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify(window.__bodies)`, &bodies),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if shown || !kept || bodies != `[]` {
		t.Errorf("/a's question on /b: dialog shown %v, focus kept %v, bodies %s; want false, true, []", shown, kept, bodies)
	}
}

// TestStaleConfirmLetsNextPageAsk: a gated save asked on /a whose
// dialog still waits on its sheet when the reader moves to /b. /b's
// sheet is in, so a gated save asked there opens its dialog at once,
// while /a's sheet is still held, and its accept sends the save. Before
// the fix /a's unopened question still counted as the one being asked,
// so /b's was declined and nothing opened.
func TestStaleConfirmLetsNextPageAsk(t *testing.T) {
	chromedptest.Parallel(t)
	tpl := strings.Replace(confirmTemplate, `<dialog>`, `<dialog data-cui-comp="confirm-probe">`, 1)
	for _, c := range confirmCarriers {
		t.Run(c.name, func(t *testing.T) { confirmOnNextPage(t, c.form+tpl, c.click) })
	}
}

func confirmOnNextPage(t *testing.T, form, click string) {
	srv := commitSite(t, form, true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var shown bool
	var bodies int
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)+`; `+holdConfirmSheet),
		chromedp.Click(chromedp.ID(click)),
		chromedp.Poll[chromedp.Void](`window.__sheets.length > 0`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Click(chromedp.ID(`to-b`)),
		waitOnB,
		// /b's sheet: applied, so its dialog need not wait. /a's question
		// still waits on the load event of the link it saw.
		chromedp.Evaluate[chromedp.Void](`window.__sheets[0].remove(); window.__gofastr.loadComponentCSS = () => {}`),
		setEmail("on-b"),
		chromedp.Click(chromedp.ID(click)),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`!!document.querySelector('body > dialog')?.open`, &shown),
		chromedp.Evaluate[chromedp.Void](acceptConfirm),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`window.__bodies.length`, &bodies),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !shown || bodies != 1 {
		t.Errorf("/b's question while /a's waits: dialog open %v, saves sent %d; want true, 1", shown, bodies)
	}
}
