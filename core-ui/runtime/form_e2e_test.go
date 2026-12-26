//gofastr:test-reads /framework/headless/leaveguard.js
package runtime

import (
	"encoding/json"
	"fmt"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// An Escape pressed while an IME is composing cancels the conversion: it belongs to the candidate window, so.
func TestClearOnEscSkipsComposing(t *testing.T) {
	t.Parallel()
	page := `<!doctype html><html><head><title>ime</title></head><body>
<input id="clr" data-cui-clear-on-esc value="きょう">
<script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, nil)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	var composing, plain string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`!!(window.__gofastr && window.__gofastr.loadModule)`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadModule('widgethelpers'), true`), chromedp.Poll[chromedp.Void](`!!(window.__gofastr.loadedModules && window.__gofastr.loadedModules.widgethelpers)`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(`(function(){
			var c = document.getElementById('clr');
			c.dispatchEvent(new KeyboardEvent('keydown', {key:'Escape', bubbles:true, cancelable:true, isComposing:true}));
			return c.value;
		})()`, &composing), chromedptest.EvalInto(`(function(){
			var c = document.getElementById('clr');
			c.dispatchEvent(new KeyboardEvent('keydown', {key:'Escape', bubbles:true, cancelable:true}));
			return c.value;
		})()`, &plain))
	if composing != "きょう" {
		t.Fatalf("an Escape mid-composition cleared the field: %q", composing)
	}
	if plain != "" {
		t.Fatalf("a plain Escape after the composition left %q", plain)
	}
}

// TestDispatchRPC_HiddenCheckboxPairIsScalar pins the HTML checkbox idiom: a hidden input followed by a checkbox of.
func TestDispatchRPC_HiddenCheckboxPairIsScalar(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var bodies []map[string]any

	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/rpc/save", func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		mu.Lock()
		bodies = append(bodies, m)
		mu.Unlock()
		writeJSON(w, `{"ok":true}`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head><title>pair</title></head><body>
<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST">
  <input type="hidden" name="on" value="false">
  <input type="checkbox" id="on" name="on" value="true" checked>
  <input type="hidden" name="off" value="false">
  <input type="checkbox" id="off" name="off" value="true">
  <input type="checkbox" name="tag" value="a" checked>
  <input type="checkbox" name="tag" value="b" checked>
  <button type="submit" id="go">Go</button>
</form>
<script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`go`)), chromedp.Click(chromedp.ID(`go`)), chromedp.Sleep(700*time.Millisecond), chromedp.Click(chromedp.ID(`on`)), chromedp.Click(chromedp.ID(`off`)), chromedp.Click(chromedp.ID(`go`)), chromedp.Sleep(700*time.Millisecond))
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 {
		t.Fatalf("form RPC hit %d time(s), want 2", len(bodies))
	}
	first, second := bodies[0], bodies[1]
	if first["on"] != "true" {
		t.Errorf("checked pair = %v, want the scalar \"true\"", first["on"])
	}
	if first["off"] != "false" {
		t.Errorf("unchecked pair = %v, want the scalar \"false\"", first["off"])
	}
	if second["on"] != "false" || second["off"] != "true" {
		t.Errorf("after flipping: on=%v off=%v, want \"false\" and \"true\"", second["on"], second["off"])
	}
	tag, _ := first["tag"].([]any)
	if len(tag) != 2 {
		t.Errorf("tag=%v, want [a b]: a checkbox group is still an array", first["tag"])
	}
}

// namedControlPage is a page with one form whose controls are body.
func namedControlPage(form, body string, hold bool) string {
	transport := ``
	if hold {
		transport = `<script>window.__gofastr_transport = (input, init) => {
  const p = fetch(input, init);
  if (!String((input && input.url) || input).includes('/rpc/save')) return p;
  return new Promise((r) => { window.__release = () => r(p); });
};</script>`
	}
	return `<!doctype html><html><head><title>named</title>` + transport + `</head><body>
<div id="host">` + form + body + `
<div data-hui-field=""><label for="email">Email</label><input id="email" name="email" value="a@b.c"></div>
<button type="submit" id="save">Save</button></form></div>
<script>window.__results = []; document.addEventListener('gofastr:formresult', (e) => window.__results.push(e.detail.ok));</script>
<script src="/__gofastr/runtime.js"></script></body></html>`
}

// TestNamedControlKeepsPlainFormClean: a control named querySelector shadows the form's method (HTML's named access).
func TestNamedControlKeepsPlainFormClean(t *testing.T) {
	t.Parallel()
	page := namedControlPage(`<form id="f" action="/rpc/save" method="POST" data-cui-spa>`,
		`<input type="hidden" name="querySelector" value="x">`, false)
	srv := formErrorsServer(t, page, func(int32) (int, string) { return 200, `{"ok":true}` })
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	var results string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Click(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`window.__results.length > 0`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`JSON.stringify(window.__results)`, &results))
	if results != `[true]` {
		t.Errorf("formresult events = %s, want [true]", results)
	}
}

// TestNamedControlDetachedFormRefusal: a form whose control is named isConnected leaves the page while its submit is.
func TestNamedControlDetachedFormRefusal(t *testing.T) {
	t.Parallel()
	page := namedControlPage(`<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST" data-cui-rpc-signal="save-result">`,
		`<input type="hidden" name="isConnected" value="x">`, true)
	srv := formErrorsServer(t, page, func(int32) (int, string) {
		return 422, `{"error":"validation failed","fields":{"email":["is taken"]}}`
	})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	var signal string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Click(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`!!window.__release`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`document.getElementById('f').remove(); window.__gofastr.setSignal('save-result', 'kept'); window.__release()`), chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(`JSON.stringify(window.__gofastr.getSignal('save-result'))`, &signal))
	if signal != `"kept"` {
		t.Errorf("a detached form's refusal replaced the signal: got %s, want \"kept\"", signal)
	}
}

// TestRemovedFormIsNotAnnounced: formerrors announces a refusal after a 50ms beat.
func TestRemovedFormIsNotAnnounced(t *testing.T) {
	t.Parallel()
	page := namedControlPage(`<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST">`, ``, false)
	srv := formErrorsServer(t, page, func(int32) (int, string) {
		return 422, `{"error":"validation failed","fields":{"email":["is taken"]}}`
	})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	var region string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](`new MutationObserver((_, o) => {
  const f = document.getElementById('f');
  if (f?.querySelector('[aria-invalid="true"]')) { f.remove(); window.__removed = true; o.disconnect(); }
}).observe(document.body, { subtree: true, attributes: true, attributeFilter: ['aria-invalid'] })`), chromedp.Click(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`!!window.__removed`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`document.getElementById('cui-form-errors')?.textContent || ''`, &region))
	if region != "" {
		t.Errorf("the removed form's errors were announced: %q", region)
	}
}

// TestNamedControlsLetTheFormFinish: controls named setAttribute, removeAttribute and reset shadow the form's own methods.
func TestNamedControlsLetTheFormFinish(t *testing.T) {
	t.Parallel()
	page := namedControlPage(`<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST" data-cui-rpc-reset>`,
		`<input type="hidden" name="setAttribute" value="x"><input type="hidden" name="removeAttribute" value="x"><button type="button" name="reset">Reset</button>`, false)
	var hits atomic.Int32
	srv := formErrorsServer(t, page, func(n int32) (int, string) { hits.Store(n); return 200, `{"ok":true}` })
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	var results, email string
	var busy bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('email').value = 'changed'`),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`window.__results.length > 0`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify(window.__results)`, &results),
		chromedptest.EvalInto(`document.getElementById('email').value`, &email),
		chromedptest.EvalInto(`(() => { const f = document.getElementById('f'); return f.hasAttribute('aria-busy') || f.classList.contains('cui-loading'); })()`, &busy),
		chromedp.Click(chromedp.ID(`save`)),
		chromedp.Poll[chromedp.Void](`window.__results.length > 1`, chromedp.WithPollingTimeout(5*time.Second)),
	); err != nil {
		t.Fatalf("chromedp: %v (results %s, hits %d)", err, results, hits.Load())
	}
	if results != `[true]` || email != "a@b.c" || busy {
		t.Errorf("after the save: results %s, email %q, busy %v; want [true], reset to \"a@b.c\", not busy", results, email, busy)
	}
	if hits.Load() != 2 {
		t.Errorf("saves sent = %d, want 2 (the form is free after the first)", hits.Load())
	}
}

// TestSecondPressAfterAResetSendsNothing: the second press of a double click can land after the first one's answer emptied the form.
func TestSecondPressAfterAResetSendsNothing(t *testing.T) {
	t.Parallel()
	page := namedControlPage(`<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST" data-cui-rpc-reset>`, ``, false)
	var hits atomic.Int32
	srv := formErrorsServer(t, page, func(n int32) (int, string) { hits.Store(n); return 200, `{"ok":true}` })
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](`(() => {
			const f = document.getElementById('f'), save = document.getElementById('save');
			f.addEventListener('gofastr:formresult', () => setTimeout(() => { window.__again = 1; save.click(); }, 50), { once: true });
			document.getElementById('email').value = 'changed'; save.click();
		})()`), chromedp.Poll[chromedp.Void](`window.__again`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Sleep(300*time.Millisecond))
	if n := hits.Load(); n != 1 {
		t.Errorf("a double press sent the form %d times, want 1", n)
	}
	chromedptest.MustDof(t, ctx, "a later press", chromedp.Click(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`window.__results.length > 1`, chromedp.WithPollingTimeout(5*time.Second)))
	if n := hits.Load(); n != 2 {
		t.Errorf("after a later press the form was sent %d times, want 2", n)
	}
}

// namedMatches is the control that shadows a form's matches method.
const namedMatches = `<input type="hidden" name="matches" value="x">`

// TestNamedMatchesKeepsSubmitIntercepted: a control named matches shadows the form's matches method (HTML's named access).
func TestNamedMatchesKeepsSubmitIntercepted(t *testing.T) {
	t.Parallel()
	for name, form := range map[string]string{
		"rpc":   `<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST">`,
		"plain": `<form id="f" action="/rpc/save" method="POST" data-cui-spa>`,
	} {
		t.Run(name, func(t *testing.T) { namedMatchesSubmit(t, form) })
	}
}

func namedMatchesSubmit(t *testing.T, form string) {
	srv := formErrorsServer(t, namedControlPage(form, namedMatches, false), func(int32) (int, string) { return 200, `{"ok":true}` })
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	var results string
	var stayed bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](`window.__stay = true`), chromedp.Click(chromedp.ID(`save`)), chromedp.Sleep(800*time.Millisecond), chromedptest.EvalInto(`window.__stay === true`, &stayed), chromedptest.EvalInto(`JSON.stringify(window.__results || null)`, &results))
	if !stayed || results != `[true]` {
		t.Errorf("page stayed %v, formresult events %s; want the page kept and [true]", stayed, results)
	}
}

// TestNamedMatchesFallbackReplays: a plain SPA form holding a control named matches, submitted while the RPC module fails to load.
func TestNamedMatchesFallbackReplays(t *testing.T) {
	t.Parallel()
	page := namedControlPage(`<form id="f" action="/rpc/save" method="POST" data-cui-spa>`, namedMatches, false)
	srv := formErrorsServer(t, page, func(int32) (int, string) { return 200, `{"ok":true}` })
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	const spyReplay = `window.__replays = 0; HTMLFormElement.prototype.requestSubmit = function () { window.__replays++; }`
	var replays int
	var cold bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedptest.EvalInto(`!window.__gofastr.loadedModules?.rpc`, &cold), chromedp.Evaluate[chromedp.Void](holdScript("rpc")+`; `+spyReplay), chromedp.Click(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`!!window.__failScript`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__failScript()`), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`window.__replays`, &replays))
	if !cold {
		t.Fatal("fixture: the RPC module was loaded before the submit")
	}
	if replays != 1 {
		t.Errorf("native replays after the module failed = %d, want 1", replays)
	}
}

func TestFormIntercept_SubmitterPostOverrides(t *testing.T) {
	t.Parallel()
	for _, encoding := range []string{"application/json", "multipart/form-data", "text/plain"} {
		t.Run(encoding, func(t *testing.T) { submitterPostOverrides(t, encoding) })
	}
}

// submitterPostOverrides submits a GET form through a button whose
// form* attributes ask for a POST with encoding.
func submitterPostOverrides(t *testing.T, encoding string) {
	var recv atomic.Pointer[formRequest]
	base := startFormE2EServer(t, &recv)
	ctx := chromedptest.Context(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(base+"/?spa=1"), chromedp.WaitVisible(chromedp.ID(`go`)), chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`(() => {
			const form = document.getElementById('f'); form.method = 'get'; form.action = '/wrong';
			const button = document.getElementById('go'); button.name = 'format'; button.value = 'selected';
			button.setAttribute('formmethod', 'post'); button.setAttribute('formaction', '/submit');
			button.setAttribute('formenctype', %q);
		})()`, encoding)), chromedp.Click(chromedp.ID(`go`)), chromedp.WaitVisible(chromedp.ID(`landed`)))
	got := recv.Load()
	if got == nil || got.method != "POST" || !strings.HasPrefix(got.contentType, encoding) {
		t.Fatalf("submitter overrides were lost: %+v", got)
	}
	if encoding == "multipart/form-data" {
		if got.formValues["format"] != "selected" {
			t.Fatalf("multipart omitted the selected submitter: %+v", got)
		}
	} else if !strings.Contains(got.jsonBody, "selected") {
		t.Fatalf("%s omitted the selected submitter: %+v", encoding, got)
	}
}

func TestFormIntercept_SubmitterTargetRemainsNative(t *testing.T) {
	t.Parallel()
	var recv atomic.Pointer[formRequest]
	base := startFormE2EServer(t, &recv)
	ctx := chromedptest.Context(t)
	var original bool
	chromedptest.MustDo(t, ctx, chromedp.Navigate(base+"/?spa=1"), chromedp.WaitVisible(chromedp.ID(`go`)), chromedp.Evaluate[chromedp.Void](`(() => {
			window.formDocumentProbe = 'kept';
			const frame = document.createElement('iframe'); frame.name = 'answer'; frame.id = 'answer'; document.body.append(frame);
			const button = document.getElementById('go'); button.name = 'chosen'; button.value = 'native'; button.setAttribute('formtarget', 'answer');
		})()`), chromedp.Click(chromedp.ID(`go`)), chromedp.Poll[chromedp.Void](`!!document.getElementById('answer').contentDocument?.getElementById('landed')`), chromedptest.EvalInto(`window.formDocumentProbe === 'kept' && location.pathname === '/'`, &original))
	got := recv.Load()
	if !original || got == nil || got.formValues["chosen"] != "native" {
		t.Fatalf("formtarget did not use its native browsing context: preserved=%v request=%+v", original, got)
	}
}

func TestFormIntercept_GETBaseTargetRemainsNative(t *testing.T) {
	t.Parallel()
	var query atomic.Value
	base := startPollServer(t, `<!doctype html><html><head><base target="answer"></head><body>
	<iframe id="answer" name="answer"></iframe>
	<form id="get-form" method="get" action="/result" data-cui-spa>
	<input name="q" value="files"><button id="go" name="view" value="grid">Search</button>
	</form><script src="/__gofastr/runtime.js"></script></body></html>`, map[string]http.HandlerFunc{
		"/result": func(w http.ResponseWriter, r *http.Request) {
			query.Store(r.Method + ":" + r.URL.Query().Get("q") + ":" + r.URL.Query().Get("view"))
			writeHTML(w, `<html><body><p id="native-result">done</p></body></html>`)
		},
	})
	ctx := chromedptest.Context(t)
	var kept bool
	chromedptest.MustDo(t, ctx, chromedp.Navigate(base+"/"), chromedp.WaitVisible(chromedp.ID(`go`)), chromedp.Click(chromedp.ID(`go`)), chromedp.Poll[chromedp.Void](`!!document.getElementById('answer')?.contentDocument?.getElementById('native-result')`), chromedptest.EvalInto(`location.pathname === '/' && !!document.getElementById('get-form') && !!document.getElementById('answer').contentDocument.getElementById('native-result')`, &kept))
	if !kept || query.Load() != "GET:files:grid" {
		t.Fatalf("base target did not retain the native frame submission: kept=%v, query=%v", kept, query.Load())
	}
}

func TestFormIntercept_GETMethodFieldDoesNotClobberMethod(t *testing.T) {
	t.Parallel()
	var recv atomic.Pointer[formRequest]
	base := startFormE2EServer(t, &recv)
	ctx := chromedptest.Context(t)
	var destination string
	chromedptest.MustDo(t, ctx, chromedp.Navigate(base+"/?spa=1"), chromedp.WaitVisible(chromedp.ID(`go`)), chromedp.Evaluate[chromedp.Void](`(() => {
			const form = document.getElementById('f');
			form.setAttribute('method', 'get'); form.setAttribute('action', '/landing');
			form.innerHTML = '<input name="method" value="card"><button id="go">Search</button>';
			window.__gofastr.navigate = path => { window.methodFormDestination = path; };
		})()`), chromedp.Click(chromedp.ID(`go`)), chromedp.Poll[chromedp.Void](`typeof window.methodFormDestination === 'string'`), chromedptest.EvalInto(`window.methodFormDestination`, &destination))
	if destination != "/landing?method=card" {
		t.Fatalf("named method control broke GET client navigation: %s", destination)
	}
}

func TestFormIntercept_GETMissingModulePreservesSubmitter(t *testing.T) {
	t.Parallel()
	var query atomic.Value
	base := startPollServer(t, `<!doctype html><html><body>
	<form method="post" action="/wrong" enctype="application/json" data-cui-spa>
	<input name="q" value="notes"><button id="go" name="submit" value="files" formmethod="get" formaction="/result" formenctype="application/x-www-form-urlencoded">Search</button>
	</form><script src="/__gofastr/runtime.js"></script></body></html>`, map[string]http.HandlerFunc{
		"/__gofastr/runtime/rpc.js": func(w http.ResponseWriter, r *http.Request) { http.Error(w, "missing", http.StatusServiceUnavailable) },
		"/result": func(w http.ResponseWriter, r *http.Request) {
			query.Store(r.URL.Query().Get("q") + ":" + r.URL.Query().Get("submit"))
			writeHTML(w, `<html><body><div id="done">done</div></body></html>`)
		},
	})
	ctx := chromedptest.Context(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(base+"/"), chromedp.WaitVisible(chromedp.ID(`go`)), chromedp.Click(chromedp.ID(`go`)), chromedp.WaitVisible(chromedp.ID(`done`)))
	if got := query.Load(); got != "notes:files" {
		t.Fatalf("module failure lost the submitter or overrides: %v", got)
	}
}

// Exercise the real headless guard and themed asynchronous Cancel/Discard
// path, rather than stubbing the guard API whose invocation is under test.
func TestFormIntercept_GETRespectsLeaveGuard(t *testing.T) {
	t.Parallel()
	guard, err := os.ReadFile("../../framework/headless/leaveguard.js")
	if err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	mux.HandleFunc("/guard.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write(guard)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeHTML(w, `<!doctype html><html><head><script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/away"}]</script></head><body><main role="main" tabindex="-1">
		<form id="dirty" data-hui-leave-guard data-hui-leave-guard-message="Discard edits?"><input id="edit" name="name"></form>
		<form id="search" method="get" action="/away#result" data-cui-spa><input name="q" value="files"><button id="go">Search</button></form>
		</main>`+confirmTemplate+`<script src="/__gofastr/runtime.js"></script><script src="/guard.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t)
	var afterCancel, afterDiscard bool
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`go`)), chromedp.Poll[chromedp.Void](`typeof __gofastr._leaveGuard?.ok === 'function'`), chromedp.SendKeys(chromedp.ID(`edit`), "unsaved"), chromedp.Evaluate[chromedp.Void](`window.__gofastr._interceptScope = () => null; window.confirm = () => {throw new Error('themed guard required')}`), chromedp.Click(chromedp.ID(`go`)), chromedp.Poll[chromedp.Void](`!!document.querySelector('body > dialog[open]')`, chromedp.WithPollingTimeout(4*time.Second)), chromedp.Click(chromedp.CSS(`body > dialog [data-cui-confirm-part="cancel"]`)), chromedp.Sleep(150*time.Millisecond), chromedptest.EvalInto(`location.pathname === '/' && document.getElementById('edit').value === 'unsaved' && document.getElementById('dirty').hasAttribute('data-hui-dirty')`, &afterCancel), chromedp.Click(chromedp.ID(`go`)), chromedp.Poll[chromedp.Void](`!!document.querySelector('body > dialog[open]')`, chromedp.WithPollingTimeout(4*time.Second)), chromedp.Click(chromedp.CSS(`body > dialog [data-cui-confirm-part="accept-danger"]`)), chromedp.Poll[chromedp.Void](`location.pathname === '/away' && location.search === '?q=files' && location.hash === '#result'`), chromedptest.EvalInto(`!document.getElementById('dirty').hasAttribute('data-hui-dirty')`, &afterDiscard))
	if !afterCancel || !afterDiscard {
		t.Fatalf("leave guard cancel/discard failed: cancel=%v discard=%v", afterCancel, afterDiscard)
	}
}

// A data-cui-spa form with no method, or a non-GET one, keeps the fetch
// it had before GET forms navigated: only an explicit GET goes to the URL.
func TestFormIntercept_SPANonGETKeepsFetch(t *testing.T) {
	t.Parallel()
	for _, method := range []string{"", "patch"} {
		t.Run("method="+method, func(t *testing.T) {
			var recv atomic.Pointer[formRequest]
			base := startFormE2EServer(t, &recv)
			ctx := chromedptest.Context(t)
			chromedptest.MustDo(t, ctx, chromedp.Navigate(base+"/?spa=1"), chromedp.WaitVisible(chromedp.ID(`go`)), chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`(() => {
					const form = document.getElementById('f');
					if (%q) form.setAttribute('method', %q); else form.removeAttribute('method');
				})()`, method, method)), chromedp.Click(chromedp.ID(`go`)), chromedp.WaitVisible(chromedp.ID(`landed`)))
			want := "POST"
			if method != "" {
				want = strings.ToUpper(method)
			}
			got := recv.Load()
			if got == nil || got.method != want || got.formValues["password"] != "hunter22" {
				t.Fatalf("want a %s body, got %+v", want, got)
			}
		})
	}
}

// A JSON form whose submitter picks GET navigates with the query; fetch
// refuses a GET with a body, so the submission would otherwise be lost.
func TestFormIntercept_JSONSubmitterGETNavigates(t *testing.T) {
	t.Parallel()
	var recv atomic.Pointer[formRequest]
	base := startFormE2EServer(t, &recv)
	ctx := chromedptest.Context(t)
	var destination string
	chromedptest.MustDo(t, ctx, chromedp.Navigate(base+"/?enctype=application/json"), chromedp.WaitVisible(chromedp.ID(`go`)), chromedp.Evaluate[chromedp.Void](`(() => {
			const form = document.getElementById('f');
			form.innerHTML = '<input name="q" value="files"><button id="go" formmethod="get" formaction="/landing">Search</button>';
			window.__gofastr.navigate = path => { window.jsonFormDestination = path; };
		})()`), chromedp.Click(chromedp.ID(`go`)), chromedp.Poll[chromedp.Void](`typeof window.jsonFormDestination === 'string'`, chromedp.WithPollingTimeout(5*time.Second)), chromedptest.EvalInto(`window.jsonFormDestination`, &destination))
	if destination != "/landing?q=files" {
		t.Fatalf("JSON form's GET submitter did not navigate: %q", destination)
	}
}

// With the rpc module down, a marked form the bridge would POST or PATCH is not replayed natively: the browser would.
func TestFormIntercept_MissingModuleKeepsNonGETPut(t *testing.T) {
	t.Parallel()
	for _, method := range []string{"", "patch"} {
		t.Run("method="+method, func(t *testing.T) {
			var hits atomic.Int32
			attr := ""
			if method != "" {
				attr = ` method="` + method + `"`
			}
			base := startPollServer(t, `<!doctype html><html><body>
	<form action="/save"`+attr+` data-cui-spa><input name="password" value="hunter22"><button id="go">Save</button></form>
	<script src="/__gofastr/runtime.js"></script></body></html>`, map[string]http.HandlerFunc{
				"/__gofastr/runtime/rpc.js": func(w http.ResponseWriter, r *http.Request) { http.Error(w, "missing", http.StatusServiceUnavailable) },
				"/save": func(w http.ResponseWriter, r *http.Request) {
					hits.Add(1)
					fmt.Fprint(w, `<html><body>saved</body></html>`)
				},
			})
			ctx := chromedptest.Context(t)
			var path string
			chromedptest.MustDo(t, ctx, chromedp.Navigate(base+"/"), chromedp.WaitVisible(chromedp.ID(`go`)), chromedp.Evaluate[chromedp.Void](`(() => { const warn = console.warn; console.warn = (...a) => { window.rpcWarned = true; warn(...a); }; })()`), chromedp.Click(chromedp.ID(`go`)), chromedp.Poll[chromedp.Void](`window.rpcWarned === true`, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`location.pathname + location.search`, &path))
			if hits.Load() != 0 || path != "/" {
				t.Fatalf("module failure replayed the form natively: hits=%d at %q", hits.Load(), path)
			}
		})
	}
}

// A JSON form whose submitter picks GET needs no JSON body, so a module
// failure replays it as the browser's own GET.
func TestFormIntercept_MissingModuleJSONGETReplays(t *testing.T) {
	t.Parallel()
	var query atomic.Value
	base := startPollServer(t, `<!doctype html><html><body>
	<form method="post" action="/wrong" enctype="application/json">
	<input name="q" value="notes"><button id="go" formmethod="get" formaction="/result">Search</button>
	</form><script src="/__gofastr/runtime.js"></script></body></html>`, map[string]http.HandlerFunc{
		"/__gofastr/runtime/rpc.js": func(w http.ResponseWriter, r *http.Request) { http.Error(w, "missing", http.StatusServiceUnavailable) },
		"/result": func(w http.ResponseWriter, r *http.Request) {
			query.Store(r.Method + ":" + r.URL.Query().Get("q"))
			writeHTML(w, `<html><body><div id="done">done</div></body></html>`)
		},
	})
	ctx := chromedptest.Context(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(base+"/"), chromedp.WaitVisible(chromedp.ID(`go`)), chromedp.Click(chromedp.ID(`go`)), chromedp.WaitVisible(chromedp.ID(`done`)))
	if got := query.Load(); got != "GET:notes" {
		t.Fatalf("module failure dropped the JSON form's GET: %v", got)
	}
}

// debounceServer serves an input-triggered RPC form with a slow
// debounce and a submit button, counting POSTs to /save.
func debounceServer(t *testing.T, hits *atomic.Int32) string {
	t.Helper()

	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/save", func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		writeJSON(w, `{}`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head><title>debounce</title></head><body>
<div id="host"><form id="f" data-cui-rpc="/save" data-cui-rpc-method="POST"
      data-cui-rpc-trigger="input" data-cui-rpc-debounce-ms="500">
  <input id="q" name="q" value="">
  <button type="submit" id="go">Save</button>
</form></div>
<span id="ready">ready</span>
<script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL + "/"
}

// typeAndWaitForTimer types into the field and waits until the rpc
// module has loaded, so the debounce timer is armed.
func typeAndWaitForTimer() chromedp.Action[chromedp.Void] {
	return chromedp.Steps(
		chromedp.SendKeys(chromedp.ID(`q`), "abc"),
		chromedp.Poll[chromedp.Void](`!!(window.__gofastr.loadedModules || {}).rpc`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Sleep(50*time.Millisecond),
	)
}

// A submit that lands inside the debounce window sends the form once.
func TestSubmitCancelsPendingInputRPC(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	url := debounceServer(t, &hits)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(url), chromedp.WaitVisible(chromedp.ID(`ready`)), typeAndWaitForTimer(), chromedp.Click(chromedp.ID(`go`)), chromedp.Sleep(1200*time.Millisecond))
	if n := hits.Load(); n != 1 {
		t.Fatalf("typing then submitting inside the debounce window sent %d POSTs, want 1", n)
	}
}

// A form that leaves the page inside its debounce window sends nothing: the timer fired against the detached form.
func TestDetachedFormSkipsPendingInputRPC(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	url := debounceServer(t, &hits)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(url), chromedp.WaitVisible(chromedp.ID(`ready`)), typeAndWaitForTimer(), chromedp.Evaluate[chromedp.Void](`document.getElementById('host').innerHTML = '<p>next page</p>'; true`), chromedp.Sleep(1200*time.Millisecond))
	if n := hits.Load(); n != 0 {
		t.Fatalf("a form removed inside its debounce window sent %d POSTs, want 0", n)
	}
}

// serveInputTriggerRPC serves the runtime plus one HTML page whose data-cui-rpc carrier posts JSON to endpoint.
func serveInputTriggerRPC(t *testing.T, endpoint, pageHTML string) (string, *atomic.Int32, *atomic.Pointer[map[string]string]) {
	t.Helper()

	var last atomic.Pointer[map[string]string]
	var hits atomic.Int32

	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.HandleFunc(endpoint, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		body := map[string]string{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		last.Store(&body)
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte("ok"))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, pageHTML)
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL, &hits, &last
}

// TestInputTrigger drives one input-triggered RPC round trip per carrier shape a hand-written island can take: each.
func TestInputTrigger(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		sel       string // the control waited for before driving it
		act       chromedp.Action[chromedp.Void]
		endpoint  string
		pageHTML  string
		wantKey   string
		wantVal   string
		noFireWhy string // failure text when the RPC never fires
		wantWhy   string // tail of the body-mismatch failure
	}{
		{
			// A <select> change is delivered as an `input` event in every modern browser, so a hand-written island can drive a.
			name:     "SelectFiresRPC",
			sel:      `#cat`,
			act:      chromedp.SetValue(chromedp.ID(`cat`), "parts"),
			endpoint: "/filter",
			pageHTML: `<!doctype html><html><head><title>select-trigger</title></head><body>
  <form data-cui-rpc="/filter" data-cui-rpc-method="POST"
        data-cui-rpc-trigger="input" data-cui-rpc-debounce-ms="1">
    <select id="cat" name="category">
      <option value="all">All</option>
      <option value="tools">Tools</option>
      <option value="parts">Parts</option>
    </select>
  </form>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`,
			wantKey:   "category",
			wantVal:   "parts",
			noFireWhy: "selecting an option did not fire the input-triggered RPC — the wrap-in-form recipe is broken",
			wantWhy:   " — the JSON key is the control's `name` attribute, not its id",
		},
		{
			// The combobox renders its RPC carrier as a <div>, not a <form>, so an embedding host <form> survives HTML parsing.
			name:     "DivCarrierSendsControls",
			sel:      `#q`,
			act:      chromedp.SendKeys(chromedp.ID(`q`), "acc"),
			endpoint: "/search",
			pageHTML: `<!doctype html><html><head><title>div-carrier</title></head><body>
  <div data-cui-rpc="/search" data-cui-rpc-method="POST"
       data-cui-rpc-trigger="input" data-cui-rpc-debounce-ms="1">
    <input id="q" name="q" type="text" autocomplete="off">
  </div>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`,
			wantKey:   "q",
			wantVal:   "acc",
			noFireWhy: "typing in a div-carrier input did not fire the RPC",
			wantWhy:   " from the div carrier's control",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base, hits, last := serveInputTriggerRPC(t, tc.endpoint, tc.pageHTML)

			ctx := chromedptest.Context(t)
			chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.WaitVisible(chromedp.ID(tc.sel)), tc.act, chromedp.Sleep(400*time.Millisecond))

			if hits.Load() == 0 {
				t.Fatal(tc.noFireWhy)
			}
			got := last.Load()
			if got == nil {
				t.Fatal("RPC fired but no body recorded")
			}
			if (*got)[tc.wantKey] != tc.wantVal {
				t.Fatalf("expected {%q:%q}%s, got %v", tc.wantKey, tc.wantVal, tc.wantWhy, *got)
			}
		})
	}
}

// plainFormPage serves runtime.js, its modules, and one page whose body is
// form. submit handles the form's POST.
func plainFormPage(t *testing.T, head, form string, submit http.Handler, wrap func(http.Handler) http.Handler) string {
	t.Helper()

	if wrap == nil {
		wrap = func(h http.Handler) http.Handler { return h }
	}
	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.Handle("/submit", wrap(submit))
	mux.Handle("/", wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := middleware.MaskCSRFToken(middleware.TokenFromContext(r.Context()))
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><html><head><title>plain form</title>%s</head><body>%s
<script src="/__gofastr/runtime.js"></script></body></html>`,
			strings.ReplaceAll(head, "{{tok}}", tok), strings.ReplaceAll(form, "{{tok}}", tok))
	})))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

// submitPlainForm clicks #go and waits for the bridge's formresult.
func submitPlainForm(t *testing.T, url string, after ...chromedp.Action[chromedp.Void]) {
	t.Helper()
	ctx := chromedptest.Context(t)
	actions := []chromedp.Action[chromedp.Void]{
		chromedp.Navigate(url + "/"),
		chromedp.WaitVisible(chromedp.ID(`go`)),
		chromedp.Poll[chromedp.Void](`typeof __gofastr.loadModule === 'function'`),
		chromedp.Evaluate[chromedp.Void](`window.__seen = []; document.getElementById('f').addEventListener('gofastr:formresult', e => window.__seen.push(e.detail.ok));`),
		chromedp.Click(chromedp.ID(`go`)),
		chromedp.Poll[chromedp.Void](`window.__seen.length > 0`, chromedp.WithPollingTimeout(5*time.Second)),
	}
	chromedptest.MustDo(t, ctx, append(actions, after...)...)
}

// A JSON body carries no form field middleware.CSRF can read, so the bridge sends the page's token as the.
func TestJSONFormSendsCSRFHeader(t *testing.T) {
	t.Parallel()
	var status atomic.Int64
	csrf := middleware.CSRF(middleware.CSRFConfig{CookieName: "auth_csrf"})
	url := plainFormPage(t, `<meta name="csrf-token" content="{{tok}}">`,
		`<form id="f" action="/submit" method="POST" enctype="application/json">
  <input type="text" name="email" value="a@b.com">
  <button id="go" type="submit">Submit</button>
</form>`,
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }),
		func(next http.Handler) http.Handler {
			guarded := csrf(next)
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				rec := httptest.NewRecorder()
				guarded.ServeHTTP(rec, r)
				if r.URL.Path == "/submit" {
					status.Store(int64(rec.Code))
				}
				for k, v := range rec.Header() {
					w.Header()[k] = v
				}
				w.WriteHeader(rec.Code)
				w.Write(rec.Body.Bytes())
			})
		})
	submitPlainForm(t, url)
	if got := status.Load(); got != http.StatusNoContent {
		t.Fatalf("JSON form behind middleware.CSRF answered %d, want 204", got)
	}
}

// A refused data-cui-spa submit shows the server's field errors in place,
// like a refused data-cui-rpc form.
func TestSPAFormShowsFieldErrors(t *testing.T) {
	t.Parallel()
	url := plainFormPage(t, "",
		`<form id="f" action="/submit" method="POST" data-cui-spa>
  <div data-hui-field><input id="email" type="text" name="email" value="a@b.com"></div>
  <button id="go" type="submit">Submit</button>
</form>`,
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprint(w, `{"error":"Validation failed","fields":{"email":["already taken"]}}`)
		}), nil)
	var msg string
	submitPlainForm(t, url,
		chromedp.Poll[chromedp.Void](`document.getElementById('email').getAttribute('aria-invalid') === 'true'`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.Into(&msg, chromedp.Text(chromedp.CSS(`[data-hui-field-error]`))),
	)
	if msg != "already taken" {
		t.Fatalf("field error = %q, want %q", msg, "already taken")
	}
}

// A data-cui-spa submit answered 2xx with no redirect still delivers the
// server's toast.
func TestSPAFormDeliversToastHeader(t *testing.T) {
	t.Parallel()
	url := plainFormPage(t, "",
		`<form id="f" action="/submit" method="POST" data-cui-spa>
  <input type="text" name="email" value="a@b.com">
  <button id="go" type="submit">Submit</button>
</form>`,
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Gofastr-Toast", `[{"variant":"success","title":"Saved"}]`)
			w.WriteHeader(http.StatusNoContent)
		}), nil)
	var title string
	submitPlainForm(t, url,
		chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-cui-toast-fallback] strong')`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.Into(&title, chromedp.Text(chromedp.CSS(`[data-cui-toast-fallback] strong`))),
	)
	if title != "Saved" {
		t.Fatalf("toast title = %q, want Saved", title)
	}
}

// A plain form with enctype="application/json" posts every successful control, and a name that repeats (a checkbox.
func TestPlainJSONForm_MultiValueFormKeys(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var got map[string]any
	hits := 0

	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/save", func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		mu.Lock()
		hits++
		got = m
		mu.Unlock()
		writeJSON(w, `{"ok":true}`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head><title>mv</title></head><body>
<form id="f" action="/save" method="post" enctype="application/json">
  <input name="single" value="x">
  <input name="constructor" value="admin">
  <input type="checkbox" name="tag" value="a" checked>
  <input type="checkbox" name="tag" value="b" checked>
  <select name="role" multiple>
    <option value="r1" selected>r1</option>
    <option value="r2">r2</option>
    <option value="r3" selected>r3</option>
  </select>
  <input type="hidden" name="on" value="false">
  <input type="checkbox" name="on" value="true" checked>
  <input type="hidden" name="off" value="false">
  <input type="checkbox" name="off" value="true">
  <button type="submit" id="go">Go</button>
</form>
<script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`go`)), chromedp.Click(chromedp.ID(`go`)), chromedp.Sleep(700*time.Millisecond))
	mu.Lock()
	defer mu.Unlock()
	if hits != 1 {
		t.Fatalf("form posted %d time(s), want 1", hits)
	}
	if got["single"] != "x" {
		t.Errorf("single=%v, want \"x\": a name that occurs once stays a scalar", got["single"])
	}
	if got["constructor"] != "admin" {
		t.Errorf("constructor=%v, want \"admin\": a field named after a prototype member stays a scalar", got["constructor"])
	}
	for name, want := range map[string][]string{"tag": {"a", "b"}, "role": {"r1", "r3"}} {
		vals, _ := got[name].([]any)
		if len(vals) != len(want) {
			t.Errorf("%s=%v, want %v: a repeated name posts every value", name, got[name], want)
			continue
		}
		for i, w := range want {
			if fmt.Sprint(vals[i]) != w {
				t.Errorf("%s=%v, want %v", name, got[name], want)
				break
			}
		}
	}
	if got["on"] != "true" {
		t.Errorf("on=%v, want \"true\": a checked hidden+checkbox pair is the checkbox's one value", got["on"])
	}
	if got["off"] != "false" {
		t.Errorf("off=%v, want \"false\": an unchecked hidden+checkbox pair is the hidden's one value", got["off"])
	}
}

// A plain form the runtime intercepts (enctype="application/json", or data-cui-spa) and POSTs creates, exactly as a.
func TestPlainFormPOSTResubmitInFlightSendsOnce(t *testing.T) {
	t.Parallel()
	thrice := `(() => { const f = document.getElementById('f'); f.requestSubmit(); f.requestSubmit(); f.requestSubmit(); })()`
	for _, tc := range []struct {
		name, attrs string
		want        int32
	}{
		{"json post", `method="post" enctype="application/json"`, 1},
		{"spa post", `method="post" data-cui-spa`, 1},
		{"spa no method", `data-cui-spa`, 1},
		{"json put", `method="put" enctype="application/json"`, 3},
	} {
		t.Run(tc.name, func(t *testing.T) { plainFormResubmitSendsOnce(t, tc.attrs, thrice, tc.want) })
	}
}

// plainFormResubmitSendsOnce submits a form with attrs three times at once, wanting want requests, and for a POST.
func plainFormResubmitSendsOnce(t *testing.T, attrs, thrice string, want int32) {
	srv, hits, hold := busyRig(t, `<form id="f" action="/rpc" `+attrs+`><input id="title" name="title" value="x"><button type="submit">Save</button></form>`)
	ctx := chromedptest.Context(t)
	var busy bool
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL),
		chromedp.WaitReady(chromedp.CSS(`#f`)),
		chromedp.Evaluate[chromedp.Void](thrice),
		chromedp.Sleep(500*time.Millisecond),
		chromedptest.EvalInto(`document.getElementById('f').getAttribute('aria-busy') === 'true'`, &busy),
	)
	if n := hits.Load(); n != want {
		t.Fatalf("three submits sent %d requests, want %d", n, want)
	}
	if want != 1 {
		return
	}
	if !busy {
		t.Error("the form is not aria-busy while its POST is in flight")
	}
	// A different payload while the first is out: queued, sent
	// when the first settles.
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`(() => { const f = document.getElementById('f'); document.getElementById('title').value = 'y'; f.requestSubmit(); })()`),
		chromedp.Sleep(300*time.Millisecond),
	)
	if n := hits.Load(); n != 1 {
		t.Fatalf("a changed submit while the first is in flight: %d requests, want it held behind the first", n)
	}
	close(hold)
	chromedptest.MustDo(t, ctx,
		chromedp.Poll[chromedp.Void](`!document.getElementById('f').hasAttribute('aria-busy')`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Sleep(200*time.Millisecond),
	)
	if n := hits.Load(); n != 2 {
		t.Fatalf("after the first POST settled: %d requests in total, want 2 (the first and the changed one)", n)
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('f').requestSubmit()`),
		chromedp.Sleep(300*time.Millisecond),
	)
	if n := hits.Load(); n != 3 {
		t.Fatalf("a submit after everything settled: %d requests in total, want 3", n)
	}
}

// formIntercept e2e suite, verifies the runtime.js submit interceptor's safe-by-default behaviour:

type formRequest struct {
	method      string
	contentType string
	formValues  map[string]string
	jsonBody    string
}

// The dispatcher hands marked GET forms to the existing navigator with a native-shaped query, rather than asking.
func TestFormIntercept_GETUsesClientNavigation(t *testing.T) {
	t.Parallel()
	var recv atomic.Pointer[formRequest]
	base := startFormE2EServer(t, &recv)
	ctx := chromedptest.Context(t)
	var destination string
	chromedptest.MustDo(t, ctx, chromedp.Navigate(base+"/?spa=1"), chromedp.WaitVisible(chromedp.ID(`go`)), chromedp.Poll[chromedp.Void](`typeof __gofastr.navigate === 'function'`), chromedp.Evaluate[chromedp.Void](`(() => {
			const form = document.getElementById('f');
			form.method = 'post'; form.action = '/wrong';
			form.innerHTML = '<input name="q" value="arrow &amp; down"><input name="tag" value="files"><input name="tag" value="arrows"><input name="ignored" value="disabled" disabled><button id="go" type="submit" name="view" value="grid" formaction="/landing?stale=1#results" formmethod="get" formtarget="_SELF">Search</button>';
			window.__gofastr.navigate = async path => { window.getFormDestination = path; };
		})()`), chromedp.Click(chromedp.ID(`go`)), chromedp.Poll[chromedp.Void](`typeof window.getFormDestination === 'string'`), chromedptest.EvalInto(`window.getFormDestination`, &destination))
	got, err := url.Parse(destination)
	if err != nil {
		t.Fatal(err)
	}
	query := got.Query()
	if got.Path != "/landing" || got.Fragment != "results" || query.Get("q") != "arrow & down" || query.Get("view") != "grid" || strings.Join(query["tag"], ",") != "files,arrows" || query.Has("stale") || query.Has("ignored") {
		t.Fatalf("GET navigation lost native form semantics: %s", destination)
	}
	if recv.Load() != nil {
		t.Error("GET navigation posted to the form action")
	}
}

func parseFormSubmitReq(r *http.Request) *formRequest {
	req := &formRequest{
		method:      r.Method,
		contentType: r.Header.Get("Content-Type"),
		formValues:  map[string]string{},
	}
	ct := req.contentType
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = ct[:i]
	}
	switch strings.TrimSpace(strings.ToLower(ct)) {
	case "multipart/form-data":
		_ = r.ParseMultipartForm(4096)
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}
		copyFirstFormValues(req.formValues, r.PostForm)
	case "application/x-www-form-urlencoded":
		_ = r.ParseForm()
		copyFirstFormValues(req.formValues, r.PostForm)
	case "application/json", "text/plain":
		buf := make([]byte, 4096)
		n, _ := r.Body.Read(buf)
		req.jsonBody = string(buf[:n])
	}
	return req
}

func copyFirstFormValues(dst map[string]string, vals map[string][]string) {
	for k, v := range vals {
		if len(v) > 0 {
			dst[k] = v[0]
		}
	}
}

// startFormE2EServer spins a tiny test app hosting the test form and /submit + /landing.
func startFormE2EServer(t *testing.T, recv *atomic.Pointer[formRequest]) string {
	t.Helper()
	return newRuntimeServer(t, func(mux *http.ServeMux) {
		mux.HandleFunc("/landing", func(w http.ResponseWriter, r *http.Request) {
			writeHTML(w, `<!doctype html><html><body><h1 id="landed">landed</h1></body></html>`)
		})
		mux.HandleFunc("/submit", func(w http.ResponseWriter, r *http.Request) {
			recv.Store(parseFormSubmitReq(r))
			http.Redirect(w, r, "/landing", http.StatusSeeOther)
		})
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			enctype := r.URL.Query().Get("enctype")
			attrs := ""
			if r.URL.Query().Get("spa") == "1" {
				attrs += ` data-cui-spa`
			}
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, `<!doctype html><html><head><title>form-intercept e2e</title></head><body>`+
				`<form id="f" action="/submit" method="POST" enctype="%s"%s>`+
				`<input type="text" name="email" value="a@b.com">`+
				`<input type="text" name="password" value="hunter22">`+
				`<button id="go" type="submit">Submit</button></form>`+
				`<script src="/__gofastr/runtime.js"></script></body></html>`, enctype, attrs)
		})
	})
}

func TestFormIntercept_FormEnctypeSendsFormEncoded(t *testing.T) {
	t.Parallel()
	var recv atomic.Pointer[formRequest]
	base := startFormE2EServer(t, &recv)
	ctx := chromedptest.Context(t)

	var finalURL string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/?enctype=application/x-www-form-urlencoded"),
		chromedp.WaitVisible(chromedp.ID(`go`)),
		chromedp.Click(chromedp.ID(`go`)),
		chromedp.WaitVisible(chromedp.ID(`landed`)),
		chromedptest.Into(&finalURL, chromedp.Location()),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}

	if !strings.HasSuffix(finalURL, "/landing") {
		t.Errorf("did not navigate to /landing — got %q", finalURL)
	}
	got := recv.Load()
	if got == nil {
		t.Fatal("server did not receive submit")
	}
	if !strings.HasPrefix(strings.ToLower(got.contentType), "application/x-www-form-urlencoded") {
		t.Errorf("Content-Type = %q, want application/x-www-form-urlencoded", got.contentType)
	}
	if got.formValues["email"] != "a@b.com" || got.formValues["password"] != "hunter22" {
		t.Errorf("form values not parsed by ParseForm: %+v", got.formValues)
	}
}

// submitFormE2E starts the form E2E server, loads the form page with the given query string, clicks #go, waits for.
func submitFormE2E(t *testing.T, query string) *formRequest {
	t.Helper()
	var recv atomic.Pointer[formRequest]
	base := startFormE2EServer(t, &recv)
	ctx := chromedptest.Context(t)

	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"+query),
		chromedp.WaitVisible(chromedp.ID(`go`)),
		chromedp.Click(chromedp.ID(`go`)),
		chromedp.WaitVisible(chromedp.ID(`landed`)),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	got := recv.Load()
	if got == nil {
		t.Fatal("server did not receive submit")
	}
	return got
}

// TestFormIntercept_NativeByDefaultForNoEnctype pins the safe-by-default behaviour: a form with no enctype attribute.
func TestFormIntercept_NativeByDefaultForNoEnctype(t *testing.T) {
	t.Parallel()
	got := submitFormE2E(t, "")
	if !strings.HasPrefix(strings.ToLower(got.contentType), "application/x-www-form-urlencoded") {
		t.Errorf("expected native urlencoded for default-enctype form; Content-Type=%q (got intercepted?)", got.contentType)
	}
	if got.formValues["email"] != "a@b.com" {
		t.Errorf("native submit form values missing: %+v", got.formValues)
	}
}

// TestFormIntercept_JSONEnctypeIsIntercepted pins that explicit enctype="application/json" still opts INTO the SPA.
func TestFormIntercept_JSONEnctypeIsIntercepted(t *testing.T) {
	t.Parallel()
	got := submitFormE2E(t, "?enctype=application/json")
	if !strings.HasPrefix(strings.ToLower(got.contentType), "application/json") {
		t.Errorf("enctype=application/json should produce JSON; Content-Type=%q", got.contentType)
	}
	if !strings.Contains(got.jsonBody, `"email":"a@b.com"`) {
		t.Errorf("JSON body missing email: %q", got.jsonBody)
	}
}

// TestFormIntercept_DataFuiSPAOptsIn pins that data-cui-spa on a plain urlencoded form opts INTO interception with.
func TestFormIntercept_DataFuiSPAOptsIn(t *testing.T) {
	t.Parallel()
	got := submitFormE2E(t, "?spa=1")
	// data-cui-spa + no enctype → urlencoded body via the interceptor.
	if !strings.HasPrefix(strings.ToLower(got.contentType), "application/x-www-form-urlencoded") {
		t.Errorf("data-cui-spa should keep urlencoded body; Content-Type=%q", got.contentType)
	}
	if got.formValues["email"] != "a@b.com" {
		t.Errorf("spa intercept form values missing: %+v", got.formValues)
	}
}

// Compile-time check: sync is in use for the formRequest tests above.
var _ sync.Mutex

func TestEnterSubmitsInsertedTextareas(t *testing.T) {
	t.Parallel()
	base := startPollServer(t, `<!doctype html><html><head><title>Dynamic form</title></head><body>
<form id="compose" data-cui-submit-on-enter><div id="part"><textarea id="initial"></textarea></div><input id="other"></form>
<form id="peer" data-cui-submit-on-enter><textarea id="peer-text"></textarea></form>
<script src="/__gofastr/runtime.js"></script></body></html>`, nil)
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second))
	var got string
	chromedptest.MustDo(t, ctx, chromedp.Navigate(base), chromedp.Poll[chromedp.Void](`window.__gofastr?.loadedModules?.widgethelpers`), chromedptest.EvalInto(`(() => {
			const counts = {compose: 0, peer: 0};
			for (const id of Object.keys(counts)) document.getElementById(id).addEventListener('submit', event => { event.preventDefault(); counts[id]++; });
			const key = (id, type, options = {}) => {
				const event = new KeyboardEvent(type, {key: 'Enter', bubbles: true, cancelable: true, ...options});
				document.getElementById(id).dispatchEvent(event);
				return event.defaultPrevented;
			};
			key('initial', 'keydown');
			document.getElementById('part').innerHTML = '<textarea id="replacement"></textarea>';
			const ignored = [
				key('replacement', 'keydown', {shiftKey: true}),
				key('replacement', 'keydown', {isComposing: true}),
				key('replacement', 'keydown', {keyCode: 229}),
				key('other', 'keydown'), key('other', 'keypress')
			];
			key('replacement', 'keydown');
			const suppressed = key('replacement', 'keypress');
			document.getElementById('part').insertAdjacentHTML('beforeend', '<textarea id="appended"></textarea>');
			key('appended', 'keydown');
			key('peer-text', 'keydown');
			return counts.compose+'|'+counts.peer+'|'+ignored.every(value => !value)+'|'+suppressed;
		})()`, &got))
	if got != "3|1|true|true" {
		t.Fatalf("[compose submits|peer submits|modified and non-textarea keys ignored|keypress suppressed] = %q, want 3|1|true|true", got)
	}
}

// The Enter that confirms an IME conversion belongs to the input method, so data-cui-submit-on-enter does not submit the form on it.
func TestSubmitOnEnterSkipsComposing(t *testing.T) {
	t.Parallel()
	page := `<!doctype html><html><head><title>ime</title></head><body>
<form id="f" data-cui-submit-on-enter><textarea id="ta" name="requestSubmit">きょう</textarea></form>
<script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, nil)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	var got string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`!!(window.__gofastr && window.__gofastr.loadModule)`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__subs = 0; document.getElementById('f').addEventListener('submit', (e) => { e.preventDefault(); window.__subs++; }); true`), chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadModule('widgethelpers'), true`), chromedp.Poll[chromedp.Void](`!!(window.__gofastr.loadedModules && window.__gofastr.loadedModules.widgethelpers)`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(`(function(){
			var ta = document.getElementById('ta');
			ta.dispatchEvent(new KeyboardEvent('keydown', {key:'Enter', bubbles:true, cancelable:true, isComposing:true}));
			var chrome = window.__subs;
			ta.dispatchEvent(new KeyboardEvent('keydown', {key:'Enter', keyCode:229, bubbles:true, cancelable:true}));
			var safari = window.__subs;
			ta.dispatchEvent(new KeyboardEvent('keydown', {key:'Enter', bubbles:true, cancelable:true}));
			return chrome + '|' + safari + '|' + window.__subs;
		})()`, &got))
	if got != "0|0|1" {
		t.Fatalf("[submits after the composing Enter (isComposing)|(keyCode 229)|a plain Enter] = %q, want 0|0|1", got)
	}
}
