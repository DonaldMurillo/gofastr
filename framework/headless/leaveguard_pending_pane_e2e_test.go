package headless

import (
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestPaneDeclineDropsPendingReply(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"close", "return"} {
		for _, reply := range []string{"layer", "query"} {
			t.Run(action+"/"+reply, func(t *testing.T) {
				paneDeclineDropsPendingReply(t, action, reply)
			})
		}
	}
}

func paneDeclineDropsPendingReply(t *testing.T, action, reply string) {
	started, release := make(chan struct{}), make(chan struct{})
	var startedOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	hold := func(request *http.Request) bool {
		startedOnce.Do(func() { close(started) })
		return awaitRelease(request, release)
	}
	body := `<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/rec/:id","intercept":{"from":"/","as":"drawer"}},{"path":"/rel/:id","intercept":{"from":"/rec/:id","as":"drawer"}}]</script><a id="open" href="/rec/1">Open</a>` + leaveDialogTemplate
	server := startBehaviorServer(t, body, func(mux *http.ServeMux) {
		mux.HandleFunc("/rec/1", serveGuardedPane(reply, hold))
		mux.HandleFunc("/rel/1", func(w http.ResponseWriter, request *http.Request) {
			if !hold(request) {
				return
			}
			w.Header().Set("X-Gofastr-Overlay", "drawer")
			fmt.Fprint(w, `<p id="late-pane">Late layer</p>`)
		})
	})
	t.Cleanup(unblock)
	ctx := behaviorPage(t, server)
	chromedptest.MustDo(t, ctx,
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.intercept`),
		chromedp.Click(chromedp.ID(`open`)),
		chromedp.Poll[chromedp.Void](`!!document.getElementById('gf-name') && !!window.__gofastr.loadedModules['headless-leaveguard']`),
		chromedp.Evaluate[chromedp.Void](`const cssReady = window.__gofastr._cssReady.bind(window.__gofastr); window.__gofastr._cssReady = async html => { await cssReady(html); if (html.includes('late-pane')) window.replySeen = true; };`),
		chromedp.Click(chromedp.ID(`pending`)),
	)
	waitSignal(t, started, 5*time.Second, "pending pane request did not start")
	gesture := `document.getElementById('close').click()`
	if action == "return" {
		gesture = `window.__gofastr._interceptReturn('/', document.getElementById('gf-name'))`
	}
	chromedptest.MustDo(t, ctx,
		leaveGuardEdit(`#gf-name`, "unsaved"),
		chromedp.Evaluate[chromedp.Void](gesture),
		chromedp.Poll[chromedp.Void](`!!document.querySelector('body > dialog[open]')`),
	)
	unblock()
	chromedptest.MustDo(t, ctx, chromedp.Poll[chromedp.Void](`window.replySeen === true`))
	var intact bool
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`!document.getElementById('late-pane') && !!document.getElementById('gf-name') && document.getElementById('gf-name').value === 'unsaved'`, &intact))
	if !intact {
		t.Error("pending reply replaced or covered the guarded pane while its dialog was open")
	}
	chromedptest.MustDo(t, ctx, leaveDialogClick("accept-danger"))
	if !pollTrue(ctx, `location.pathname === '/' && !document.getElementById('cui-intercept')`) {
		t.Error("Discard did not close the captured pane and return to the page")
	}
}

// serveGuardedPane answers the record's pane with a guarded form and a
// link to the pending reply, a layer or a query move as reply says, and
// answers that query move once hold lets it.
func serveGuardedPane(reply string, hold func(*http.Request) bool) http.HandlerFunc {
	return func(w http.ResponseWriter, request *http.Request) {
		if request.URL.RawQuery != "" {
			if !hold(request) {
				return
			}
			w.Header().Set("X-Gofastr-Overlay", "drawer")
			fmt.Fprint(w, `<p id="late-pane">Late query</p>`)
			return
		}
		w.Header().Set("X-Gofastr-Overlay", "drawer")
		fmt.Fprint(w, `<div id="guarded-pane">`+leaveDialogForm+`<a id="pending" href="`+map[string]string{"layer": "/rel/1", "query": "/rec/1?tab=slow"}[reply]+`">Pending</a><button id="close" data-cui-intercept-close>Close</button></div>`)
	}
}

func TestPaneRetryKeepsNewLayer(t *testing.T) {
	t.Parallel()
	body := `<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/rec/:id","intercept":{"from":"/","as":"drawer"}}]</script>` +
		leaveDialogTemplate + `<a id="open" href="/rec/1">Open</a><a id="next" href="/rec/2">Next</a>`
	server := startBehaviorServer(t, body, func(mux *http.ServeMux) {
		mux.HandleFunc("/rec/1", func(w http.ResponseWriter, request *http.Request) {
			w.Header().Set("X-Gofastr-Overlay", "drawer")
			fmt.Fprint(w, leaveDialogForm+`<button id="close" data-cui-intercept-close>Close</button>`)
		})
		mux.HandleFunc("/rec/2", func(w http.ResponseWriter, request *http.Request) {
			w.Header().Set("X-Gofastr-Overlay", "drawer")
			fmt.Fprint(w, `<p id="new-pane">New pane</p>`)
		})
	})
	ctx := behaviorPage(t, server)
	if err := chromedp.Do(ctx,
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.intercept`),
		chromedp.Click(chromedp.ID(`open`)),
		leaveGuardEdit(`#gf-name`, "unsaved"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('close').click()`),
		chromedp.Poll[chromedp.Void](`!!document.querySelector('body > dialog[open]')`),
		chromedp.Evaluate[chromedp.Void](`history.replaceState(null, '', '/'); window.dispatchEvent(new CustomEvent('gofastr:navigate', { detail: { root: document } })); document.getElementById('next').click();`),
		chromedp.Poll[chromedp.Void](`!!document.getElementById('new-pane')`),
		leaveDialogClick("accept-danger"),
		chromedp.Poll[chromedp.Void](`!document.querySelector('body > dialog[open]')`),
		chromedp.Evaluate[chromedp.Void](`requestAnimationFrame(() => requestAnimationFrame(() => window.retrySettled = true))`),
		chromedp.Poll[chromedp.Void](`window.retrySettled === true`),
	); err != nil {
		t.Fatal(err)
	}
	var intact bool
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`!!document.getElementById('new-pane') && location.pathname === '/rec/2'`, &intact)); err != nil {
		t.Fatal(err)
	}
	if !intact {
		t.Fatal("Discard closed a replacement instead of its captured pane")
	}
}
