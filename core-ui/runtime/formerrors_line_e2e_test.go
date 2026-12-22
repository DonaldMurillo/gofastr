package runtime

import (
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"

	"github.com/chromedp/chromedp"
)

// A refusal that names no field stays in a form the reader types into
// until the next answer; a form that is only a button keeps its shape.
func TestRefusalNamingNoFieldStaysInTheForm(t *testing.T) {
	url := typedRefusalServer(t, `<form id="typed" data-cui-rpc="/rpc/plain" data-cui-rpc-method="POST"><textarea name="body">words</textarea><button id="save" type="submit">Save</button></form>
<form id="bare" data-cui-rpc="/rpc/plain" data-cui-rpc-method="POST"><input type="hidden" name="id" value="1"><button id="press" type="submit">Close</button></form>`, "title")
	ctx := chromedptest.Context(t)
	wait := chromedp.WithPollingTimeout(5 * time.Second)
	var lines, bare int
	var words string
	chromedptest.MustDo(t, ctx, chromedp.Navigate(url),
		chromedp.Click(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`window.__toasts.length === 1`, wait),
		chromedp.Click(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`window.__toasts.length === 2`, wait),
		chromedp.Click(chromedp.ID(`press`)), chromedp.Poll[chromedp.Void](`window.__toasts.length === 3`, wait),
		chromedptest.EvalInto(`document.querySelectorAll('#typed > [data-hui-field-error]').length`, &lines),
		chromedptest.EvalInto(`document.querySelector('#typed').lastElementChild.textContent`, &words),
		chromedptest.EvalInto(`document.querySelectorAll('#bare > [data-hui-field-error]').length`, &bare))
	if lines != 1 || words != "validation failed" {
		t.Errorf("two refusals left %d lines, the last %q; want one with the server's message", lines, words)
	}
	if bare != 0 {
		t.Errorf("a form with nothing to type into got %d error lines", bare)
	}
}
