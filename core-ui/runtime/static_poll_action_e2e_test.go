package runtime

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// staticExportCSP is the policy framework/static ships with every page.
var staticExportCSP = "default-src 'self'; img-src 'self' data:; object-src 'none'; worker-src 'self'; " +
	"form-action 'self'; frame-ancestors 'none'; base-uri 'none'; " + middleware.TrustedTypesDirectives()

// staticProbeJS records every CSP violation and uncaught error before the
// runtime loads.
const staticProbeJS = `window.__cspErrors = [];
document.addEventListener('securitypolicyviolation', function(e){ window.__cspErrors.push(e.violatedDirective + ' ' + (e.sample || '')); });
window.addEventListener('error', function(e){ window.__cspErrors.push('error ' + e.message); });`

const staticPollActionBootJS = `window.__gofastr.loadModule('poll').then(function(){
  var e = {}; window.__gofastr._widgetPoll({pollMs: 200, statePath: '/poll', name: 'w'}, e); window.__wpWired = !!e.pollStop;
  return window.__gofastr.loadModule('action'); })
.then(function(){ return window.__gofastr.action.request('/act', 'POST'); })
.then(function(ok){ window.__acted = String(ok); });`

// startStaticPollActionServer serves the static or live composition and a page
// with a fast data-cui-poll region. It counts hits on /poll and /act.
func startStaticPollActionServer(t *testing.T, static bool) (string, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	js, err := RuntimeJS()
	if static {
		js, err = StaticJS()
	}
	if err != nil {
		t.Fatal(err)
	}
	var polls, acts atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(js))
	})
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		src, ok := Module(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(src))
	})
	mux.HandleFunc("/__gofastr/widgets.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("[]"))
	})
	mux.HandleFunc("/probe.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(staticProbeJS))
	})
	mux.HandleFunc("/boot.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(staticPollActionBootJS))
	})
	mux.HandleFunc("/poll", func(w http.ResponseWriter, r *http.Request) { polls.Add(1); w.Write([]byte("tick")) })
	mux.HandleFunc("/act", func(w http.ResponseWriter, r *http.Request) { acts.Add(1); w.WriteHeader(204) })
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		attr := ""
		if static {
			attr = " data-cui-static"
		}
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Security-Policy", staticExportCSP)
		fmt.Fprintf(w, `<!doctype html><html%s><head><title>s</title><script src="/probe.js"></script></head><body><main>
<div id="p" data-cui-poll="200ms" data-cui-poll-src="/poll">p</div>
<span id="ready">ready</span></main><script src="/__gofastr/runtime.js"></script>
<script src="/boot.js"></script>
</body></html>`, attr)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL, &polls, &acts
}

type staticRun struct {
	acted, toast string
	wired        bool
	visible      bool
	errs         []string
}

// toastProbe reads the needs-server notice wherever the runtime put it:
// the toast stack, the fallback region or the nav toast.
const toastProbe = `(() => {
  const el = [...document.querySelectorAll('[data-cui-toast-stack] *, [data-cui-toast-fallback] *, .cui-nav-toast')]
    .find((n) => /Needs the Go server/.test(n.textContent));
  if (!el) return {text: '', visible: false};
  const r = el.getBoundingClientRect();
  return {text: el.textContent, visible: r.width > 0 && r.height > 0 && getComputedStyle(el).visibility !== 'hidden'};
})()`

func runStaticPollAction(t *testing.T, base string) staticRun {
	t.Helper()
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var run staticRun
	var probe struct {
		Text    string `json:"text"`
		Visible bool   `json:"visible"`
	}
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Poll[chromedp.Void](`window.__acted !== undefined`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(900*time.Millisecond),
		chromedptest.EvalInto(`window.__acted`, &run.acted),
		chromedptest.EvalInto(`!!document.getElementById('p').__fuiPollWired || window.__wpWired`, &run.wired),
		chromedptest.EvalInto(toastProbe, &probe),
		chromedptest.EvalInto(`window.__cspErrors`, &run.errs),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	run.toast, run.visible = probe.Text, probe.Visible
	return run
}

func TestStaticPageStartsNoPollOrAction(t *testing.T) {
	chromedptest.Parallel(t)
	base, polls, acts := startStaticPollActionServer(t, true)
	run := runStaticPollAction(t, base)
	if run.wired {
		t.Error("static page armed a poll timer")
	}
	if n := polls.Load(); n != 0 {
		t.Errorf("static page polled %d times; want none", n)
	}
	if n := acts.Load(); n != 0 {
		t.Errorf("static action.request sent %d requests; want none", n)
	}
	if run.acted != "false" {
		t.Errorf("static action.request resolved %q; want false", run.acted)
	}
	if !strings.Contains(run.toast, "Needs the Go server") || !run.visible {
		t.Errorf("static action.request toast = %q (visible %v); want the visible needs-server notice", run.toast, run.visible)
	}
	if len(run.errs) > 0 {
		t.Errorf("static page broke its export CSP: %q", run.errs)
	}
}

func TestLivePageStillPollsAndActs(t *testing.T) {
	chromedptest.Parallel(t)
	base, polls, acts := startStaticPollActionServer(t, false)
	run := runStaticPollAction(t, base)
	if !run.wired || polls.Load() == 0 {
		t.Errorf("live page: poll armed %v, polled %d times; want armed and polled", run.wired, polls.Load())
	}
	if acts.Load() != 1 || run.acted != "true" {
		t.Errorf("live action.request: hits %d, resolved %q; want 1, true", acts.Load(), run.acted)
	}
}
