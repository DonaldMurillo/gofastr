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

// staleStep is how the server answers one request: wait, then either
// refuse (400 with a field error), succeed, or fail the fetch.
// headFirst sends the status line before the wait, so fetch resolves
// early and the body arrives late.
type staleStep struct {
	wait      time.Duration
	refuse    bool
	drop      bool
	headFirst bool
}

func (s staleStep) serve(w http.ResponseWriter, r *http.Request, crossOrigin string) {
	if s.drop {
		// A redirect to another origin that sends no CORS headers fails
		// the fetch with a TypeError, the network-error path. (A closed
		// connection makes Chrome retry the POST instead.)
		time.Sleep(s.wait)
		http.Redirect(w, r, crossOrigin, http.StatusTemporaryRedirect)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	status, body := http.StatusOK, `{"ok":true}`
	if s.refuse {
		status, body = http.StatusBadRequest, `{"error":"validation failed","fields":{"title":["required"]},"success":false}`
	}
	if s.headFirst {
		w.WriteHeader(status)
		w.(http.Flusher).Flush()
		time.Sleep(s.wait)
	} else {
		time.Sleep(s.wait)
		w.WriteHeader(status)
	}
	fmt.Fprint(w, body)
}

// TestDispatchRPC_StaleFormResponseDropped: a form with no
// data-cui-rpc-signal has no abort controller, so two quick submits
// race. Whatever the older request does after the newer one starts, it
// must not touch the page: no errors painted over a newer success, no
// errors cleared after a newer refusal, no stale result for the leave
// guard, no reset of what the user typed since, no error toast, and no
// busy state dropped while the newer request is still out. Each case pins one of the guards in rpc.js.
// The form PATCHes: a POST form drops a re-submit while its own POST is
// in flight (TestFormPOSTResubmitInFlightSendsOnce), so only a PUT or
// PATCH form, or a button in the form, can race two submits.
func TestDispatchRPC_StaleFormResponseDropped(t *testing.T) {
	chromedptest.Parallel(t)
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	ms := time.Millisecond
	for _, tc := range []staleCase{
		{name: "late refusal", first: staleStep{wait: 700 * ms, refuse: true}, gap: 100 * ms, probeAt: 1500 * ms,
			probe: `document.getElementById('title').getAttribute('aria-invalid') !== 'true'`},
		{name: "late success", first: staleStep{wait: 700 * ms}, second: staleStep{refuse: true}, gap: 100 * ms, probeAt: 1500 * ms,
			probe: `document.getElementById('title').getAttribute('aria-invalid') === 'true'`},
		// Only the newer success may tell the leave guard how the form
		// stands: a stale {ok:false} would mark it unsaved again.
		{name: "late refusal body", first: staleStep{wait: 700 * ms, refuse: true, headFirst: true}, gap: 300 * ms, probeAt: 1500 * ms,
			probe: `document.getElementById('title').getAttribute('aria-invalid') !== 'true' && window.__results.join() === 'true'`},
		{name: "late success body", first: staleStep{wait: 700 * ms, headFirst: true}, second: staleStep{refuse: true}, gap: 300 * ms,
			formAttrs: ` data-cui-rpc-reset`, probeAt: 1500 * ms,
			probe: `document.getElementById('title').value === 'kept'`},
		{name: "slow errors module", first: staleStep{wait: 200 * ms, refuse: true}, gap: 400 * ms, slow: "formerrors", probeAt: 1500 * ms,
			probe: `document.getElementById('title').getAttribute('aria-invalid') !== 'true'`},
		{name: "late network error", first: staleStep{wait: 700 * ms, drop: true}, gap: 100 * ms,
			formAttrs: ` data-cui-rpc-error-toast="Failed"`, probeAt: 1500 * ms,
			probe: `window.__toasts.length === 0`},
		// A button inside the form sends the slow request; the form's own
		// submit supersedes it. The form's errors follow the newer answer,
		// and the button still clears its own busy state.
		{name: "button then form", first: staleStep{wait: 700 * ms, refuse: true}, probeAt: 1500 * ms,
			inner:  `<button type="button" id="chk" data-cui-rpc="/rpc/check">Check</button>`,
			script: `document.getElementById('chk').click(); setTimeout(() => f.requestSubmit(), 100);`,
			probe:  `document.getElementById('title').getAttribute('aria-invalid') !== 'true' && !document.getElementById('chk').disabled && !document.getElementById('chk').hasAttribute('aria-busy')`},
		// A signal listener dispatches the form again, synchronously, as
		// the first answer lands (a submit through the bridge would wait a
		// microtask for the module); the first dispatch must not then
		// reset the form under it.
		{name: "listener resubmits", second: staleStep{wait: 1000 * ms}, probeAt: 500 * ms,
			formAttrs: ` data-cui-rpc-signal="saved" data-cui-rpc-reset`,
			script: `let again = true;
  window.__gofastr._signals.saved = {value: undefined, listeners: [() => {
    if (!again) return;
    again = false;
    document.getElementById('title').value = 'kept';
    window.__gofastr.dispatchRPC(f, null, {confirmed: true});
  }]};
  f.requestSubmit();`,
			probe: `document.getElementById('title').value === 'kept'`},
		// The first save succeeds and queues its result dialog behind a
		// slow widgets module; a newer refusal lands before it loads.
		{name: "slow widgets module", first: staleStep{wait: 200 * ms}, second: staleStep{refuse: true}, slow: "widgets",
			formAttrs: ` data-cui-rpc-open="result"`, probeAt: 1500 * ms,
			script: `window.__opened = [];
  let ow;
  Object.defineProperty(window.__gofastr, 'openWidget', {configurable: true,
    get: () => ow, set: (fn) => { ow = (n, o) => { window.__opened.push(n); return fn(n, o); }; }});
  f.requestSubmit();
  setTimeout(() => f.requestSubmit(), 400);`,
			probe: `window.__opened.length === 0`},
		{name: "busy until newer", first: staleStep{wait: 300 * ms}, second: staleStep{wait: 1200 * ms}, gap: 100 * ms, probeAt: 700 * ms,
			probe: `document.getElementById('f').getAttribute('aria-busy') === 'true'`},
		// Toast rendering is awaited before navigation. A newer submit
		// during that await must also suppress the older navigation.
		{name: "superseded during toast", second: staleStep{refuse: true}, probeAt: 1500 * ms,
			formAttrs: ` data-cui-rpc-success-toast="Saved" data-cui-rpc-navigate="/saved"`,
			script: `window.__navigations = [];
  window.__toastReleased = false;
  window.__gofastr.navigate = (path) => window.__navigations.push(path);
  window.__gofastr._toastOrFallback = () => window.__gofastr.dispatchRPC(f, null, {confirmed: true})
    .then(() => { window.__toastReleased = true; });
  f.requestSubmit();`,
			probe: `window.__toastReleased && window.__results.join() === 'true,false' && window.__navigations.length === 0`},
	} {
		t.Run(tc.name, func(t *testing.T) { runStaleCase(t, js, tc) })
	}
}

const staleSlowModule = 600 * time.Millisecond

type staleCase struct {
	name string
	// first and second answer the two requests; gap is how long after
	// the first the default script sends the second.
	first, second staleStep
	gap           time.Duration
	formAttrs     string
	inner         string        // extra markup inside the form
	script        string        // replaces the two-submit sequence
	slow          string        // runtime module served after staleSlowModule
	probeAt       time.Duration // when to read the page
	probe         string        // JS expression that must be true
}

// staleCaseServer serves the case's PATCH form, answering its first RPC
// with tc.first and every later one with tc.second.
func staleCaseServer(t *testing.T, js string, tc staleCase) *httptest.Server {
	t.Helper()
	var hits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(js))
	})
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
		src, ok := Module(name)
		if !ok {
			http.NotFound(w, r)
			return
		}
		if name == tc.slow {
			time.Sleep(staleSlowModule)
		}
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(src))
	})
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	t.Cleanup(other.Close)
	mux.HandleFunc("/rpc/", func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			tc.first.serve(w, r, other.URL)
			return
		}
		tc.second.serve(w, r, other.URL)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><html><head><title>stale</title></head><body>
<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="PATCH"`+tc.formAttrs+`>
  <div class="fui-field" data-hui-field="" data-cui-comp="ui-form-field">
    <label class="fui-field__label" for="title">Title</label>
    <input class="fui-input" id="title" name="title" value="">
  </div>`+tc.inner+`
  <button type="submit">Save</button>
</form>
<script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func runStaleCase(t *testing.T, js string, tc staleCase) {
	srv := staleCaseServer(t, js, tc)

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	script := tc.script
	if script == "" {
		script = fmt.Sprintf(`f.requestSubmit();
  setTimeout(() => { document.getElementById('title').value = 'kept'; f.requestSubmit(); }, %d);`, tc.gap.Milliseconds())
	}
	submit := fmt.Sprintf(`(() => {
  window.__toasts = [];
  window.__results = [];
  document.addEventListener('gofastr:formresult', (e) => window.__results.push(e.detail.ok));
  window.__gofastr._toastOrFallback = (o) => window.__toasts.push(o);
  const f = document.getElementById('f');
  %s
})()`, script)
	var ok bool
	chromedptest.MustDof(t, ctx, "chromedp",
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`f`)),
		chromedp.Evaluate[chromedp.Void](submit),
		chromedp.Sleep(tc.probeAt),
		chromedptest.EvalInto(tc.probe, &ok),
	)
	if !ok {
		t.Errorf("after %v: %s is false", tc.probeAt, tc.probe)
	}
}
