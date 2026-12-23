package runtime

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// TestRPCAddressFollowsWhatThePageShows: the address of an RPC's answer names
// what that answer shows, so it is written when the whole answer is here, and the
// reader hears when the browser did not write it. Past its limit Chrome ignores a
// write without an error, and Safari throws. The browser of a test has no limit.
func TestRPCAddressFollowsWhatThePageShows(t *testing.T) {
	page := `<!doctype html><html><head><title>rpc address</title></head><body>
<p id="is" data-cui-signal="is">one</p>
<button id="go" data-cui-rpc="/api/two" data-cui-rpc-signal="is">Go</button>
<button id="cut" data-cui-rpc="/api/cut" data-cui-rpc-signal="is" data-cui-rpc-error-toast="Cut off.">Cut</button>
` + toastStackHTML() + `
<script src="/__gofastr/runtime.js"></script>
</body></html>`
	url := startPollServer(t, page, map[string]http.HandlerFunc{
		"/api/two": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Gofastr-Push-State", "/?at=two")
			fmt.Fprint(w, "two")
		},
		"/api/cut": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Gofastr-Push-State", "/?at=cut")
			w.Header().Set("Content-Length", "100")
			fmt.Fprint(w, "half")
		},
	})
	for name, tc := range map[string]struct{ first, press, want string }{
		"written":        {``, "go", "two /?at=two"},
		"ignored":        {`history.pushState = () => {}`, "go", "two / Could not change the address: a reload shows an earlier state."},
		"refused":        {`history.pushState = () => { throw new DOMException('too many', 'SecurityError'); }`, "go", "two / Could not change the address: a reload shows an earlier state."},
		"half an answer": {``, "cut", "Request failed (?) — Network error: please try again / Cut off."},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
			var got string
			const shows = `[document.getElementById('is').textContent, location.pathname + location.search, ...[...document.querySelectorAll('[data-hui-toast-id]')].map((el) => el.querySelector('[data-hui-toast-title]')?.textContent ?? el.textContent)].join(' ')`
			if err := chromedp.Do(ctx,
				chromedp.Navigate(url+"/"),
				chromedp.WaitVisible(chromedp.ID(tc.press)),
				chromedp.Evaluate[chromedp.Void](tc.first+`; window.__shows = () => `+shows),
				chromedp.Click(chromedp.ID(tc.press)),
				chromedp.Poll[chromedp.Void](`document.getElementById('is').textContent !== 'one' && !document.querySelector('[aria-busy]')`, chromedp.WithPollingTimeout(10*time.Second)),
				chromedp.Sleep(400*time.Millisecond), // the toasts module
				chromedptest.EvalInto(`window.__shows()`, &got),
			); err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("the page shows %q, want %q", got, tc.want)
			}
		})
	}
}
