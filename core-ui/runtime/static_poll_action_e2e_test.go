package runtime

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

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
	mux.HandleFunc("/poll", func(w http.ResponseWriter, r *http.Request) { polls.Add(1); w.Write([]byte("tick")) })
	mux.HandleFunc("/act", func(w http.ResponseWriter, r *http.Request) { acts.Add(1); w.WriteHeader(204) })
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		attr := ""
		if static {
			attr = " data-cui-static"
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><html%s><head><title>s</title></head><body><main>
<div id="p" data-cui-poll="200ms" data-cui-poll-src="/poll">p</div>
<span id="ready">ready</span></main><script src="/__gofastr/runtime.js"></script>
<script>window.__gofastr.loadModule('poll').then(function(){
  var e = {}; window.__gofastr._widgetPoll({pollMs: 200, statePath: '/poll', name: 'w'}, e); window.__wpWired = !!e.pollStop;
  return window.__gofastr.loadModule('action'); })
.then(function(){ return window.__gofastr.action.request('/act', 'POST'); })
.then(function(ok){ window.__acted = String(ok); });</script>
</body></html>`, attr)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL, &polls, &acts
}

func runStaticPollAction(t *testing.T, base string) (acted, toast string, wired bool) {
	t.Helper()
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Poll[chromedp.Void](`window.__acted !== undefined`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(900*time.Millisecond),
		chromedptest.EvalInto(`window.__acted`, &acted),
		chromedptest.EvalInto(`!!document.getElementById('p').__fuiPollWired || window.__wpWired`, &wired),
		chromedptest.EvalInto(`(document.querySelector('[data-cui-toast-fallback]') || {}).textContent || ''`, &toast),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	return acted, toast, wired
}

func TestStaticPageStartsNoPollOrAction(t *testing.T) {
	base, polls, acts := startStaticPollActionServer(t, true)
	acted, toast, wired := runStaticPollAction(t, base)
	if wired {
		t.Error("static page armed a poll timer")
	}
	if n := polls.Load(); n != 0 {
		t.Errorf("static page polled %d times; want none", n)
	}
	if n := acts.Load(); n != 0 {
		t.Errorf("static action.request sent %d requests; want none", n)
	}
	if acted != "false" {
		t.Errorf("static action.request resolved %q; want false", acted)
	}
	if !strings.Contains(toast, "Needs the Go server") {
		t.Errorf("static action.request toast = %q; want the needs-server notice", toast)
	}
}

func TestLivePageStillPollsAndActs(t *testing.T) {
	base, polls, acts := startStaticPollActionServer(t, false)
	acted, _, wired := runStaticPollAction(t, base)
	if !wired || polls.Load() == 0 {
		t.Errorf("live page: poll armed %v, polled %d times; want armed and polled", wired, polls.Load())
	}
	if acts.Load() != 1 || acted != "true" {
		t.Errorf("live action.request: hits %d, resolved %q; want 1, true", acts.Load(), acted)
	}
}
