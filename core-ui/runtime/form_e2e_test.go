//gofastr:test-reads /framework/headless/leaveguard.js

package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/runtime/internal/treegate"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// An Escape pressed while an IME is composing cancels the conversion: it belongs to the candidate window, so.
func TestClearOnEscSkipsComposing(t *testing.T) {
	chromedptest.Parallel(t)
	page := `<!doctype html><html><head><title>ime</title></head><body>
<input id="clr" data-cui-clear-on-esc value="きょう">
<script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, nil)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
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
	chromedptest.Parallel(t)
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

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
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
	chromedptest.Parallel(t)
	page := namedControlPage(`<form id="f" action="/rpc/save" method="POST" data-cui-spa>`,
		`<input type="hidden" name="querySelector" value="x">`, false)
	srv := formErrorsServer(t, page, func(int32) (int, string) { return 200, `{"ok":true}` })
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var results string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Click(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`window.__results.length > 0`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`JSON.stringify(window.__results)`, &results))
	if results != `[true]` {
		t.Errorf("formresult events = %s, want [true]", results)
	}
}

// TestNamedControlDetachedFormRefusal: a form whose control is named isConnected leaves the page while its submit is.
func TestNamedControlDetachedFormRefusal(t *testing.T) {
	chromedptest.Parallel(t)
	page := namedControlPage(`<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST" data-cui-rpc-signal="save-result">`,
		`<input type="hidden" name="isConnected" value="x">`, true)
	srv := formErrorsServer(t, page, func(int32) (int, string) {
		return 422, `{"error":"validation failed","fields":{"email":["is taken"]}}`
	})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var signal string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Click(chromedp.ID(`save`)), chromedp.Poll[chromedp.Void](`!!window.__release`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`document.getElementById('f').remove(); window.__gofastr.setSignal('save-result', 'kept'); window.__release()`), chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(`JSON.stringify(window.__gofastr.getSignal('save-result'))`, &signal))
	if signal != `"kept"` {
		t.Errorf("a detached form's refusal replaced the signal: got %s, want \"kept\"", signal)
	}
}

// TestRemovedFormIsNotAnnounced: formerrors announces a refusal after a 50ms beat.
func TestRemovedFormIsNotAnnounced(t *testing.T) {
	chromedptest.Parallel(t)
	page := namedControlPage(`<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST">`, ``, false)
	srv := formErrorsServer(t, page, func(int32) (int, string) {
		return 422, `{"error":"validation failed","fields":{"email":["is taken"]}}`
	})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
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
	chromedptest.Parallel(t)
	page := namedControlPage(`<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST" data-cui-rpc-reset>`,
		`<input type="hidden" name="setAttribute" value="x"><input type="hidden" name="removeAttribute" value="x"><button type="button" name="reset">Reset</button>`, false)
	var hits atomic.Int32
	srv := formErrorsServer(t, page, func(n int32) (int, string) { hits.Store(n); return 200, `{"ok":true}` })
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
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
	chromedptest.Parallel(t)
	page := namedControlPage(`<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST" data-cui-rpc-reset>`, ``, false)
	var hits atomic.Int32
	srv := formErrorsServer(t, page, func(n int32) (int, string) { hits.Store(n); return 200, `{"ok":true}` })
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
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
	chromedptest.Parallel(t)
	for name, form := range map[string]string{
		"rpc":   `<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST">`,
		"plain": `<form id="f" action="/rpc/save" method="POST" data-cui-spa>`,
	} {
		t.Run(name, func(t *testing.T) { namedMatchesSubmit(t, form) })
	}
}

func namedMatchesSubmit(t *testing.T, form string) {
	srv := formErrorsServer(t, namedControlPage(form, namedMatches, false), func(int32) (int, string) { return 200, `{"ok":true}` })
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var results string
	var stayed bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`save`)), chromedp.Evaluate[chromedp.Void](`window.__stay = true`), chromedp.Click(chromedp.ID(`save`)), chromedp.Sleep(800*time.Millisecond), chromedptest.EvalInto(`window.__stay === true`, &stayed), chromedptest.EvalInto(`JSON.stringify(window.__results || null)`, &results))
	if !stayed || results != `[true]` {
		t.Errorf("page stayed %v, formresult events %s; want the page kept and [true]", stayed, results)
	}
}

// TestNamedMatchesFallbackReplays: a plain SPA form holding a control named matches, submitted while the RPC module fails to load.
func TestNamedMatchesFallbackReplays(t *testing.T) {
	chromedptest.Parallel(t)
	page := namedControlPage(`<form id="f" action="/rpc/save" method="POST" data-cui-spa>`, namedMatches, false)
	srv := formErrorsServer(t, page, func(int32) (int, string) { return 200, `{"ok":true}` })
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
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
	chromedptest.Parallel(t)
	for _, encoding := range []string{"application/json", "multipart/form-data", "text/plain"} {
		t.Run(encoding, func(t *testing.T) { submitterPostOverrides(t, encoding) })
	}
}

// submitterPostOverrides submits a GET form through a button whose
// form* attributes ask for a POST with encoding.
func submitterPostOverrides(t *testing.T, encoding string) {
	var recv atomic.Pointer[formRequest]
	base := startFormE2EServer(t, &recv)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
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
	chromedptest.Parallel(t)
	var recv atomic.Pointer[formRequest]
	base := startFormE2EServer(t, &recv)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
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
	chromedptest.Parallel(t)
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
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var kept bool
	chromedptest.MustDo(t, ctx, chromedp.Navigate(base+"/"), chromedp.WaitVisible(chromedp.ID(`go`)), chromedp.Click(chromedp.ID(`go`)), chromedp.Poll[chromedp.Void](`!!document.getElementById('answer')?.contentDocument?.getElementById('native-result')`), chromedptest.EvalInto(`location.pathname === '/' && !!document.getElementById('get-form') && !!document.getElementById('answer').contentDocument.getElementById('native-result')`, &kept))
	if !kept || query.Load() != "GET:files:grid" {
		t.Fatalf("base target did not retain the native frame submission: kept=%v, query=%v", kept, query.Load())
	}
}

func TestFormIntercept_GETMethodFieldDoesNotClobberMethod(t *testing.T) {
	chromedptest.Parallel(t)
	var recv atomic.Pointer[formRequest]
	base := startFormE2EServer(t, &recv)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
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
	chromedptest.Parallel(t)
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
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(base+"/"), chromedp.WaitVisible(chromedp.ID(`go`)), chromedp.Click(chromedp.ID(`go`)), chromedp.WaitVisible(chromedp.ID(`done`)))
	if got := query.Load(); got != "notes:files" {
		t.Fatalf("module failure lost the submitter or overrides: %v", got)
	}
}

// Exercise the real headless guard and themed asynchronous Cancel/Discard
// path, rather than stubbing the guard API whose invocation is under test.
func TestFormIntercept_GETRespectsLeaveGuard(t *testing.T) {
	chromedptest.Parallel(t)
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
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var afterCancel, afterDiscard bool
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`go`)), chromedp.Poll[chromedp.Void](`typeof __gofastr._leaveGuard?.ok === 'function'`), chromedp.SendKeys(chromedp.ID(`edit`), "unsaved"), chromedp.Evaluate[chromedp.Void](`window.__gofastr._interceptScope = () => null; window.confirm = () => {throw new Error('themed guard required')}`), chromedp.Click(chromedp.ID(`go`)), chromedp.Poll[chromedp.Void](`!!document.querySelector('body > dialog[open]')`, chromedp.WithPollingTimeout(4*time.Second)), chromedp.Click(chromedp.CSS(`body > dialog [data-cui-confirm-part="cancel"]`)), chromedp.Sleep(150*time.Millisecond), chromedptest.EvalInto(`location.pathname === '/' && document.getElementById('edit').value === 'unsaved' && document.getElementById('dirty').hasAttribute('data-hui-dirty')`, &afterCancel), chromedp.Click(chromedp.ID(`go`)), chromedp.Poll[chromedp.Void](`!!document.querySelector('body > dialog[open]')`, chromedp.WithPollingTimeout(4*time.Second)), chromedp.Click(chromedp.CSS(`body > dialog [data-cui-confirm-part="accept-danger"]`)), chromedp.Poll[chromedp.Void](`location.pathname === '/away' && location.search === '?q=files' && location.hash === '#result'`), chromedptest.EvalInto(`!document.getElementById('dirty').hasAttribute('data-hui-dirty')`, &afterDiscard))
	if !afterCancel || !afterDiscard {
		t.Fatalf("leave guard cancel/discard failed: cancel=%v discard=%v", afterCancel, afterDiscard)
	}
}

// A data-cui-spa form with no method, or a non-GET one, keeps the fetch
// it had before GET forms navigated: only an explicit GET goes to the URL.
func TestFormIntercept_SPANonGETKeepsFetch(t *testing.T) {
	chromedptest.Parallel(t)
	for _, method := range []string{"", "patch"} {
		t.Run("method="+method, func(t *testing.T) {
			var recv atomic.Pointer[formRequest]
			base := startFormE2EServer(t, &recv)
			ctx := chromedptest.Context(t, chromedptest.Reusable())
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
	chromedptest.Parallel(t)
	var recv atomic.Pointer[formRequest]
	base := startFormE2EServer(t, &recv)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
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
	chromedptest.Parallel(t)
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
			ctx := chromedptest.Context(t, chromedptest.Reusable())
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
	chromedptest.Parallel(t)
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
	ctx := chromedptest.Context(t, chromedptest.Reusable())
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
	chromedptest.Parallel(t)
	var hits atomic.Int32
	url := debounceServer(t, &hits)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(url), chromedp.WaitVisible(chromedp.ID(`ready`)), typeAndWaitForTimer(), chromedp.Click(chromedp.ID(`go`)), chromedp.Sleep(1200*time.Millisecond))
	if n := hits.Load(); n != 1 {
		t.Fatalf("typing then submitting inside the debounce window sent %d POSTs, want 1", n)
	}
}

// A form that leaves the page inside its debounce window sends nothing: the timer fired against the detached form.
func TestDetachedFormSkipsPendingInputRPC(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int32
	url := debounceServer(t, &hits)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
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
	chromedptest.Parallel(t)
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

			ctx := chromedptest.Context(t, chromedptest.Reusable())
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
	ctx := chromedptest.Context(t, chromedptest.Reusable())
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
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

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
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
	chromedptest.Parallel(t)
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
	ctx := chromedptest.Context(t, chromedptest.Reusable())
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
	chromedptest.Parallel(t)
	var recv atomic.Pointer[formRequest]
	base := startFormE2EServer(t, &recv)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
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
	chromedptest.Parallel(t)
	var recv atomic.Pointer[formRequest]
	base := startFormE2EServer(t, &recv)
	ctx := chromedptest.Context(t, chromedptest.Reusable())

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
	ctx := chromedptest.Context(t, chromedptest.Reusable())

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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
	base := startPollServer(t, `<!doctype html><html><head><title>Dynamic form</title></head><body>
<form id="compose" data-cui-submit-on-enter><div id="part"><textarea id="initial"></textarea></div><input id="other"></form>
<form id="peer" data-cui-submit-on-enter><textarea id="peer-text"></textarea></form>
<script src="/__gofastr/runtime.js"></script></body></html>`, nil)
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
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
	chromedptest.Parallel(t)
	page := `<!doctype html><html><head><title>ime</title></head><body>
<form id="f" data-cui-submit-on-enter><textarea id="ta" name="requestSubmit">きょう</textarea></form>
<script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, nil)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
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

func formErrorsServer(t *testing.T, page string, answer func(n int32) (int, string)) *httptest.Server {
	t.Helper()
	var hits atomic.Int32
	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/rpc/save", func(w http.ResponseWriter, _ *http.Request) {
		status, body := answer(hits.Add(1))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { writeHTML(w, page) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func commitSite(t *testing.T, form string, inLayout, envelope bool) *httptest.Server {
	t.Helper()
	content := func(path string) string {
		inner := `<h1 id="page">` + path + `</h1><a id="to-b" href="/b">to b</a> <a id="to-fail" href="/fail">to fail</a>`
		if path == "/a" && !inLayout {
			inner += form
		}
		return inner
	}
	layoutForm, outlet := "", ""
	if inLayout {
		layoutForm = form
	}
	if envelope {
		outlet = `<div data-cui-outlet="l:site#side" id="side">SIDE</div>`
	}
	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/rpc/refuse", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		fmt.Fprint(w, `{"error":"validation failed","fields":{"email":["is required"]}}`)
	})
	page := func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", r.URL.Path)
			w.Header().Set("X-Gofastr-Swap", "l:site")
			if envelope {
				w.Header().Set("X-Gofastr-Envelope", "2")
				writeHTML(w, `<template data-cui-fill="l:site">`+content(r.URL.Path)+`</template><template data-cui-fill="l:site#side">SIDE</template>`)
				return
			}
			writeHTML(w, content(r.URL.Path))
			return
		}
		head := `<title>commit</title><script type="application/json" id="gofastr-routes">[{"path":"/a","layouts":["l:site"]},{"path":"/b","layouts":["l:site"]},{"path":"/fail","layouts":["l:site"]}]</script><script>
window.__gofastr_transport = (input, init) => {
  const u = String((input && input.url) || input);
  if (u.endsWith('/fail')) return Promise.reject(new TypeError('offline'));
  const p = fetch(input, init);
  if (window.__holdNav && u.endsWith('/b')) return new Promise((r) => { window.__releaseNav = () => r(p); });
  if (!u.includes('/rpc/refuse')) return p;
  return new Promise((r) => { window.__release = () => r(p); });
};</script>`
		writeHTML(w, htmlDoc(head, `<div data-cui-layout="site" data-cui-layout-key="l:site">`+outlet+layoutForm+`<main role="main" tabindex="-1" data-cui-layout-slot="l:site">`+content(r.URL.Path)+`</main></div>`))
	}
	mux.HandleFunc("/a", page)
	mux.HandleFunc("/b", page)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

var commitForms = map[string]string{
	"rpc":   `<form id="f" data-cui-rpc="/rpc/refuse" data-cui-rpc-method="POST">`,
	"plain": `<form id="f" action="/rpc/refuse" method="POST" data-cui-spa>`,
}

func commitForm(kind string) string {
	return commitForms[kind] + `<div data-hui-field=""><label for="email">Email</label><input id="email" name="email" value=""></div><button type="submit" id="save">Save</button></form>`
}

func refuseThenRetry(t *testing.T, page, fields, refused string, onRefused chromedp.Action[chromedp.Void], cleared string, onCleared chromedp.Action[chromedp.Void]) {
	t.Helper()
	srv := formErrorsServer(t, page, func(n int32) (int, string) {
		if n == 1 {
			return http.StatusUnprocessableEntity, `{"error":"validation failed","fields":` + fields + `}`
		}
		return http.StatusOK, `{"ok":true}`
	})
	tab := openTab(t, srv.URL+"/", chromedptest.Timeout(60*time.Second))
	tab.do(
		chromedp.WaitVisible(chromedp.ID(`go`)),
		chromedp.Click(chromedp.ID(`go`)),
		chromedp.Poll[chromedp.Void](refused, chromedp.WithPollingTimeout(10*time.Second)),
		onRefused,
		chromedp.Click(chromedp.ID(`go`)),
		chromedp.Poll[chromedp.Void](cleared, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(200*time.Millisecond),
		onCleared,
	)
}

func focusAfterRefusal(t *testing.T, body, fields, waitErr string, hold <-chan struct{}, act ...chromedp.Action[chromedp.Void]) string {
	t.Helper()
	done := make(chan struct{})
	srv := formErrorsServer(t, htmlPage(body), func(int32) (int, string) {
		if hold != nil {
			select {
			case <-hold:
			case <-done:
			}
		}
		return http.StatusUnprocessableEntity, `{"error":"validation failed","fields":` + fields + `}`
	})
	t.Cleanup(func() { close(done) })
	tab := openTab(t, srv.URL+"/", chromedptest.Timeout(60*time.Second))
	tab.do(act...)
	tab.waitJS(`!!document.getElementById('`+waitErr+`')`, chromedp.WithPollingTimeout(10*time.Second))
	return tab.evalStr(`(document.activeElement && document.activeElement.id) || ''`)
}

func clickSave() chromedp.Action[chromedp.Void] {
	return chromedp.Steps(chromedp.WaitVisible(chromedp.ID(`go`)), chromedp.Click(chromedp.ID(`go`)))
}

func typedRefusalServer(t *testing.T, body string, names ...string) string {
	t.Helper()
	fieldName := "title"
	if len(names) > 0 {
		fieldName = names[0]
	}
	base := newRuntimeSite(t,
		route("/rpc/fields", func(w http.ResponseWriter, r *http.Request) {
			handler.WriteError(w, r, handler.ValidationError(map[string][]schema.Violation{fieldName: {{Reason: schema.ReasonRequired}}}))
		}),
		route("/rpc/plain", func(w http.ResponseWriter, r *http.Request) {
			handler.WriteError(w, r, handler.ValidationError(nil))
		}),
		htmlRoute("/", `<!doctype html><html><head><title>typed</title></head><body>`+body+`<span id="ready">ready</span>`+
			`<script src="/__gofastr/runtime.js"></script>`+
			`<script>window.__toasts=[];window.__gofastr._toastOrFallback=(c)=>{window.__toasts.push(c);return Promise.resolve(null);};</script></body></html>`),
	)
	return base + "/"
}

func TestRuntimeModule_FormErrors(t *testing.T) {
	src, ok := Module("formerrors")
	if !ok {
		t.Fatal("formerrors module not embedded")
	}
	for _, want := range []string{
		`[data-hui-field]`, `[data-hui-choice]`, `[data-hui-field-error]`, `"live"`, `'filled'`,
		"aria-invalid", "aria-describedby", "cui-form-errors", "'polite'", "_toastOrFallback", "NS._formErrors", "loadedModules",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("formerrors module missing %q", want)
		}
	}
	for _, bad := range []string{"'alert'", "innerHTML", "fui-"} {
		if strings.Contains(src, bad) {
			t.Errorf("formerrors must not contain %q", bad)
		}
	}
	if size := ModuleSize("formerrors"); size > 5330 {
		t.Errorf("formerrors module is %d bytes, budget is 5330", size)
	}
	trimmed := strings.TrimSpace(src)
	if !strings.HasPrefix(trimmed, "(()=>{'use strict'") && !strings.HasPrefix(trimmed, "(() => {") || !strings.HasSuffix(trimmed, "})();") {
		t.Errorf("formerrors module should be an arrow IIFE, got %q", truncate(trimmed, 40))
	}
	rpc, _ := Module("rpc")
	if !strings.Contains(rpc, "loadModule('formerrors')") && !strings.Contains(rpc, `loadModule("formerrors")`) {
		t.Error("rpc.js must demand-load formerrors on a refused form submission")
	}
	if strings.Contains(rpc, "data-hui-field-error") {
		t.Error("rpc.js must not render form errors itself")
	}
}

func TestOtherFormSuccessKeepsTheRefusalAnnouncement(t *testing.T) {
	chromedptest.Parallel(t)
	for _, tc := range []struct{ name, formB string }{
		{"rpc", `<form id="b" data-cui-rpc="/rpc/ok" data-cui-rpc-method="POST">`},
		{"plain form", `<form id="b" action="/rpc/ok" method="POST" data-cui-spa>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			head := `<script>window.__gofastr_transport=(i,n)=>{const p=fetch(i,n);return String((i&&i.url)||i).includes('/rpc/ok')?new Promise(r=>{window.__releaseB=()=>r(p);}):p;};</script>`
			body := `<form id="a" data-cui-rpc="/rpc/refuse" data-cui-rpc-method="POST"><div data-hui-field=""><label for="a-email">Email</label><input id="a-email" name="email" value=""></div><button type="submit" id="go-a">Save A</button></form>` +
				tc.formB + `<div data-hui-field=""><label for="b-name">Name</label><input id="b-name" name="name" value="x"></div><button type="submit" id="go-b">Save B</button></form>` +
				`<script>new MutationObserver(()=>{if(document.getElementById('a-email').getAttribute('aria-invalid')!=='true'||!window.__releaseB||window.__released)return;window.__released=true;window.__releaseB();}).observe(document.getElementById('a-email'),{attributes:true,attributeFilter:['aria-invalid']});</script>`
			base := newRuntimeSite(t,
				route("/rpc/refuse", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusUnprocessableEntity)
					fmt.Fprint(w, `{"error":"validation failed","fields":{"email":["is required"]}}`)
				}),
				route("/rpc/ok", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }),
				htmlRoute("/", htmlDoc(head, body)),
			)
			tab := openTab(t, base+"/", chromedptest.Timeout(60*time.Second))
			tab.waitVisible("#go-b")
			tab.click("#go-b")
			tab.waitJS(`!!window.__releaseB`, chromedp.WithPollingTimeout(10*time.Second))
			tab.click("#go-a")
			tab.waitJS(`window.__released && document.getElementById('b').getAttribute('aria-busy') !== 'true'`, chromedp.WithPollingTimeout(10*time.Second))
			time.Sleep(300 * time.Millisecond)
			if !tab.evalBool(`!!window.__released`) {
				t.Fatal("form B answer never released")
			}
			if got := tab.evalStr(`document.getElementById('cui-form-errors')?.textContent || ''`); got != "Email: is required" {
				t.Errorf("region reads %q, want Email: is required", got)
			}
		})
	}
}

func TestFormErrorKeepsHintDescribedBy(t *testing.T) {
	chromedptest.Parallel(t)
	page := htmlPage(`<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST"><div data-hui-field=""><label for="email">Email</label><input id="email" name="email" value="" aria-describedby="email-hint"><p id="email-hint">We never share it.</p></div><button type="submit" id="go">Save</button></form>`)
	var afterReport, afterClear string
	refuseThenRetry(t, page, `{"email":["is not an address"]}`,
		`!!document.getElementById('email-error')`,
		chromedptest.EvalInto(`document.getElementById('email').getAttribute('aria-describedby') || ''`, &afterReport),
		`!document.getElementById('email-error')`,
		chromedptest.EvalInto(`document.getElementById('email').getAttribute('aria-describedby') || ''`, &afterClear))
	if afterReport != "email-hint email-error" || afterClear != "email-hint" {
		t.Errorf("aria-describedby report=%q clear=%q, want 'email-hint email-error' / 'email-hint'", afterReport, afterClear)
	}
}

func TestRefusedSubmitFocusesFirstInvalidField(t *testing.T) {
	chromedptest.Parallel(t)
	got := focusAfterRefusal(t, `<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST"><div data-hui-field=""><label for="name">Name</label><input id="name" name="name" value="ok"></div><div data-hui-field=""><label for="email">Email</label><input id="email" name="email" value=""></div><div data-hui-field=""><label for="city">City</label><input id="city" name="city" value=""></div><button type="submit" id="go">Save</button></form>`,
		`{"city":["is required"],"email":["is required"]}`, "city-error", nil, clickSave())
	if got != "email" {
		t.Errorf("focus = %q, want email", got)
	}
}

func TestRefusedInputDispatchKeepsFocus(t *testing.T) {
	chromedptest.Parallel(t)
	got := focusAfterRefusal(t, `<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST" data-cui-rpc-trigger="input" data-cui-rpc-debounce-ms="10"><div data-hui-field=""><label for="email">Email</label><input id="email" name="email" value=""></div><div data-hui-field=""><label for="city">City</label><input id="city" name="city" value=""></div></form>`,
		`{"email":["is required"]}`, "email-error", nil, chromedp.WaitVisible(chromedp.ID(`city`)), chromedp.SendKeys(chromedp.ID(`city`), "Lisbon"))
	if got != "city" {
		t.Errorf("focus = %q, want city", got)
	}
}

func TestRefusedSubmitFocusesAnExternalControl(t *testing.T) {
	chromedptest.Parallel(t)
	got := focusAfterRefusal(t, `<div data-hui-field=""><label for="code">Code</label><input id="code" name="code" form="f" value=""></div><form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST"><div data-hui-field=""><label for="email">Email</label><input id="email" name="email" value=""></div><button type="submit" id="go">Save</button></form>`,
		`{"email":["is required"],"code":["is required"]}`, "code-error", nil, clickSave())
	if got != "code" {
		t.Errorf("focus = %q, want code", got)
	}
}

func TestLateRefusalLeavesFocusOutsideTheForm(t *testing.T) {
	chromedptest.Parallel(t)
	release := make(chan struct{})
	got := focusAfterRefusal(t, `<input id="search" aria-label="Search"><form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST"><div data-hui-field=""><label for="email">Email</label><input id="email" name="email" value=""></div><button type="submit" id="go">Save</button></form>`,
		`{"email":["is required"]}`, "email-error", release, clickSave(), chromedp.Focus(chromedp.ID(`search`)),
		chromedp.Func(func(context.Context, *chromedp.Target) error { close(release); return nil }))
	if got != "search" {
		t.Errorf("focus = %q, want search", got)
	}
}

func TestRefusedClickDispatchKeepsFocus(t *testing.T) {
	chromedptest.Parallel(t)
	got := focusAfterRefusal(t, `<form id="f"><div data-hui-field=""><label for="email">Email</label><input id="email" name="email" value=""></div><button type="button" id="plan" data-cui-rpc="/rpc/save" name="plan" value="pro">Pro</button></form>`,
		`{"email":["is required"]}`, "email-error", nil, chromedp.WaitVisible(chromedp.ID(`plan`)), chromedp.Click(chromedp.ID(`plan`)))
	if got == "email" {
		t.Errorf("click-dispatched refusal moved focus to %q", got)
	}
}

func TestRefusedSubmitSkipsAHiddenInput(t *testing.T) {
	chromedptest.Parallel(t)
	got := focusAfterRefusal(t, `<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST"><div data-hui-field=""><label for="owner-q">Owner</label><input id="owner-q" value=""><input type="hidden" id="owner" name="owner" value=""></div><div data-hui-field=""><label for="email">Email</label><input id="email" name="email" value=""></div><button type="submit" id="go">Save</button></form>`,
		`{"owner":["is required"],"email":["is required"]}`, "email-error", nil, clickSave())
	if got != "email" {
		t.Errorf("focus = %q, want email", got)
	}
}

func TestRefusedSubmitFocusesTheCheckedRadio(t *testing.T) {
	chromedptest.Parallel(t)
	got := focusAfterRefusal(t, `<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST"><fieldset data-hui-field=""><legend>Plan</legend><input type="radio" id="p-free" name="plan" value="free"><input type="radio" id="p-pro" name="plan" value="pro" checked><input type="radio" id="p-team" name="plan" value="team"></fieldset><button type="submit" id="go">Save</button></form>`,
		`{"plan":["is not available"]}`, "p-team-error", nil, clickSave())
	if got != "p-pro" {
		t.Errorf("focus = %q, want p-pro", got)
	}
}

func TestRefusedSubmitSkipsADisabledControl(t *testing.T) {
	chromedptest.Parallel(t)
	got := focusAfterRefusal(t, `<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST"><div data-hui-field=""><label for="owner">Owner</label><input id="owner" name="owner" value="ann" disabled></div><div data-hui-field=""><label for="email">Email</label><input id="email" name="email" value=""></div><button type="submit" id="go">Save</button></form>`,
		`{"owner":["is required"],"email":["is required"]}`, "email-error", nil, clickSave())
	if got != "email" {
		t.Errorf("focus = %q, want email", got)
	}
}

func TestRetryClearsAnExternalControlsError(t *testing.T) {
	chromedptest.Parallel(t)
	for name, outside := range map[string]string{
		"field":       `<div data-hui-field=""><label for="code">Code</label><input id="code" name="code" form="f" value=""></div>`,
		"bare choice": `<label data-hui-choice=""><input type="checkbox" id="code" name="code" form="f" value="yes"> Agree</label>`,
	} {
		t.Run(name, func(t *testing.T) {
			srv := formErrorsServer(t, htmlPage(outside+`<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST"><div data-hui-field=""><label for="email">Email</label><input id="email" name="email" value=""></div><button type="submit" id="go">Save</button></form>`), func(n int32) (int, string) {
				if n == 1 {
					return http.StatusUnprocessableEntity, `{"error":"validation failed","fields":{"code":["is required"]}}`
				}
				return http.StatusUnprocessableEntity, `{"error":"validation failed","fields":{"email":["is required"]}}`
			})
			tab := openTab(t, srv.URL+"/", chromedptest.Timeout(60*time.Second))
			tab.do(clickSave())
			tab.waitJS(`!!document.getElementById('code-error')`, chromedp.WithPollingTimeout(10*time.Second))
			tab.click("#go")
			tab.waitJS(`!!document.getElementById('email-error')`, chromedp.WithPollingTimeout(10*time.Second))
			if f := tab.evalStr(`document.activeElement && document.activeElement.id`); f != "email" {
				t.Errorf("focus = %q, want email", f)
			}
			if st := tab.evalStr(`const c = document.getElementById('code'); (c.getAttribute('aria-invalid') || '') + '|' + !!document.getElementById('code-error') + '|' + (c.getAttribute('aria-describedby') || '')`); st != "|false|" {
				t.Errorf("external control state = %q, want |false|", st)
			}
		})
	}
}

func TestRefusedSubmitSkipsADisabledFieldset(t *testing.T) {
	chromedptest.Parallel(t)
	got := focusAfterRefusal(t, `<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST"><fieldset disabled><div data-hui-field=""><label for="owner">Owner</label><input id="owner" name="owner" value=""></div></fieldset><div data-hui-field=""><label for="email">Email</label><input id="email" name="email" value=""></div><button type="submit" id="go">Save</button></form>`,
		`{"owner":["is required"],"email":["is required"]}`, "email-error", nil, clickSave())
	if got != "email" {
		t.Errorf("focus = %q, want email", got)
	}
}

func TestRefusedRadioGroupWithADisabledLastRadio(t *testing.T) {
	chromedptest.Parallel(t)
	for name, body := range map[string]string{
		"adjacent":         `<fieldset data-hui-field=""><legend>Plan</legend><input type="radio" id="p-free" name="plan" value="free"><input type="radio" id="p-team" name="plan" value="team" disabled></fieldset><div data-hui-field=""><label for="email">Email</label><input id="email" name="email" value=""></div>`,
		"split by a field": `<div data-hui-field=""><input type="radio" id="p-free" name="plan" value="free" aria-label="Free"></div><div data-hui-field=""><label for="email">Email</label><input id="email" name="email" value=""></div><div data-hui-field=""><input type="radio" id="p-team" name="plan" value="team" aria-label="Team" disabled></div>`,
	} {
		t.Run(name, func(t *testing.T) {
			got := focusAfterRefusal(t, `<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST">`+body+`<button type="submit" id="go">Save</button></form>`,
				`{"plan":["is required"],"email":["is required"]}`, "email-error", nil, clickSave())
			if got != "p-free" {
				t.Errorf("focus = %q, want p-free", got)
			}
		})
	}
}

func TestRefusedPlainFormSubmitFocusesFirstInvalidField(t *testing.T) {
	chromedptest.Parallel(t)
	got := focusAfterRefusal(t, `<form id="f" action="/rpc/save" method="POST" data-cui-spa><div data-hui-field=""><label for="name">Name</label><input id="name" name="name" value="ok"></div><div data-hui-field=""><label for="email">Email</label><input id="email" name="email" value=""></div><div data-hui-field=""><label for="city">City</label><input id="city" name="city" value=""></div><button type="submit" id="go">Save</button></form>`,
		`{"city":["is required"],"email":["is required"]}`, "city-error", nil, clickSave())
	if got != "email" {
		t.Errorf("focus = %q, want email", got)
	}
}

func TestRefusedSubmitSkipsAnUnrenderedField(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, wrap string }{
		{"hidden", `<div hidden>`},
		{"display none", `<div style="display:none">`},
		{"inert", `<div inert>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := focusAfterRefusal(t, `<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST">`+tc.wrap+`<div data-hui-field=""><label for="owner">Owner</label><input id="owner" name="owner" value=""></div></div><div data-hui-field=""><label for="email">Email</label><input id="email" name="email" value=""></div><button type="submit" id="go">Save</button></form>`,
				`{"owner":["is required"],"email":["is required"]}`, "email-error", nil, clickSave())
			if got != "email" {
				t.Errorf("focus = %q, want email", got)
			}
		})
	}
}

func TestRefusalHeldAcrossNavigationIsDropped(t *testing.T) {
	chromedptest.Parallel(t)
	for _, kind := range []string{"rpc", "plain"} {
		for _, inLayout := range []bool{false, true} {
			name := kind + " detached"
			if inLayout {
				name = kind + " in layout"
			}
			t.Run(name, func(t *testing.T) {
				srv := commitSite(t, commitForm(kind), inLayout, false)
				tab := openTab(t, srv.URL+"/a", chromedptest.Timeout(60*time.Second))
				tab.waitVisible("#save")
				tab.eval(`window.__soft = 1`)
				tab.click("#save")
				tab.waitJS(`!!window.__release`, chromedp.WithPollingTimeout(10*time.Second))
				tab.click("#to-b")
				tab.waitJS(`document.getElementById('page')?.textContent === '/b'`, chromedp.WithPollingTimeout(10*time.Second))
				tab.eval(`window.__release()`)
				time.Sleep(600 * time.Millisecond)
				if !tab.evalBool(`window.__soft === 1`) {
					t.Fatal("nav to /b was not soft")
				}
				if reg, inv := tab.evalStr(`document.getElementById('cui-form-errors')?.textContent || ''`), tab.evalInt(`document.querySelectorAll('[aria-invalid="true"]').length`); reg != "" || inv != 0 {
					t.Errorf("refusal leaked onto /b: region=%q invalid=%d", reg, inv)
				}
			})
		}
	}
}

func TestPlainFormSuccessBeatsHeldErrorsModule(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int32
	base := newRuntimeSite(t,
		route("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
			name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
			src, ok := Module(name)
			if !ok {
				http.NotFound(w, r)
				return
			}
			if name == "formerrors" {
				time.Sleep(800 * time.Millisecond)
			}
			writeJS(w, src)
		}),
		route("/save", func(w http.ResponseWriter, _ *http.Request) {
			if hits.Add(1) == 1 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnprocessableEntity)
				fmt.Fprint(w, `{"error":"validation failed","fields":{"email":["is required"]}}`)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}),
		pageRoute("/", `<form id="f" action="/save" method="POST" data-cui-spa><div data-hui-field=""><label for="email">Email</label><input id="email" name="email" value=""></div><button type="submit" id="save">Save</button></form>`),
	)
	tab := openTab(t, base+"/", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#save")
	tab.click("#save")
	tab.waitJS(`!document.getElementById('f').hasAttribute('aria-busy') && performance.getEntriesByType('resource').some((e) => e.name.includes('/save'))`, chromedp.WithPollingTimeout(10*time.Second))
	time.Sleep(100 * time.Millisecond)
	tab.click("#save")
	tab.waitJS(`performance.getEntriesByType('resource').filter((e) => e.name.includes('/save')).length === 2`, chromedp.WithPollingTimeout(10*time.Second))
	tab.waitJS(`!!window.__gofastr.loadedModules?.formerrors`, chromedp.WithPollingTimeout(10*time.Second))
	time.Sleep(300 * time.Millisecond)
	if hits.Load() != 2 {
		t.Fatalf("hits=%d, want 2", hits.Load())
	}
	if inv, reg := tab.evalStr(`document.getElementById('email').getAttribute('aria-invalid') || ''`), tab.evalStr(`document.getElementById('cui-form-errors')?.textContent || ''`); inv != "" || reg != "" {
		t.Errorf("superseded refusal landed: invalid=%q region=%q", inv, reg)
	}
}

func TestTwoRefusalsInOneBeatAreBothRead(t *testing.T) {
	chromedptest.Parallel(t)
	refuse := func(field string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprintf(w, `{"error":"validation failed","fields":{%q:["is required"]}}`, field)
		}
	}
	head := `<script>window.__gofastr_transport=(i,n)=>{const p=fetch(i,n);return String((i&&i.url)||i).includes('/rpc/')?new Promise(r=>{(window.__held||=[]).push(()=>r(p));}):p;};</script>`
	body := `<form id="a" data-cui-rpc="/rpc/a" data-cui-rpc-method="POST"><div data-hui-field=""><label for="first">First</label><input id="first" name="first" value=""></div></form>` +
		`<form id="b" data-cui-rpc="/rpc/b" data-cui-rpc-method="POST"><div data-hui-field=""><label for="second">Second</label><input id="second" name="second" value=""></div></form>`
	base := newRuntimeSite(t, route("/rpc/a", refuse("first")), route("/rpc/b", refuse("second")), htmlRoute("/", htmlDoc(head, body)))
	tab := openTab(t, base+"/", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#b")
	tab.waitJS(`!!window.__gofastr?.loadModule`, chromedp.WithPollingTimeout(10*time.Second))
	tab.eval(`window.__gofastr.loadModule('formerrors')`)
	tab.waitJS(`!!window.__gofastr.loadedModules?.formerrors`, chromedp.WithPollingTimeout(10*time.Second))
	tab.eval(`document.getElementById('a').requestSubmit(); document.getElementById('b').requestSubmit()`)
	tab.waitJS(`(window.__held || []).length === 2`, chromedp.WithPollingTimeout(10*time.Second))
	tab.eval(`window.__held.forEach((go) => go())`)
	tab.waitJS(`document.getElementById('second').getAttribute('aria-invalid') === 'true' && document.getElementById('first').getAttribute('aria-invalid') === 'true'`, chromedp.WithPollingTimeout(10*time.Second))
	time.Sleep(300 * time.Millisecond)
	if reg := tab.evalStr(`document.getElementById('cui-form-errors')?.textContent || ''`); !strings.Contains(reg, "First: is required") || !strings.Contains(reg, "Second: is required") {
		t.Errorf("region reads %q, want both refusals", reg)
	}
}

func TestRefusalNamingNoFieldStaysInTheForm(t *testing.T) {
	chromedptest.Parallel(t)
	url := typedRefusalServer(t, `<form id="typed" data-cui-rpc="/rpc/plain" data-cui-rpc-method="POST"><textarea name="body">words</textarea><button id="save" type="submit">Save</button></form>
<form id="far" data-cui-rpc="/rpc/plain" data-cui-rpc-method="POST"><button id="top" type="submit">Save</button><textarea name="body">words</textarea>`+strings.Repeat("<p>line</p>", 80)+`</form>
<form id="low" data-cui-rpc="/rpc/plain" data-cui-rpc-method="POST"><div id="tall" style="height:90vh"></div><textarea name="body">words</textarea><button id="again" type="submit">Save</button></form>
<form id="bare" data-cui-rpc="/rpc/plain" data-cui-rpc-method="POST"><input type="hidden" name="id" value="1"><button id="press" type="submit">Close</button></form>`, "title")
	tab := openTab(t, url)
	tab.click("#save")
	tab.waitJS(`document.getElementById('cui-form-errors')?.textContent === 'validation failed'`)
	tab.eval(`(() => { const region = document.getElementById('cui-form-errors'); new MutationObserver(() => { if (region.textContent === '') window.__cleared = true; }).observe(region, {childList: true, characterData: true, subtree: true}); })()`)
	tab.click("#save")
	tab.waitJS(`window.__cleared === true && document.getElementById('cui-form-errors').textContent === 'validation failed'`)
	toasts := tab.evalInt(`window.__toasts.length`)
	tab.click("#top")
	tab.waitJS(`window.__toasts.length === 1`)
	tab.click("#press")
	tab.waitJS(`window.__toasts.length === 2`)
	lines := tab.evalInt(`document.querySelectorAll('#typed > [data-hui-field-error]').length`)
	words := tab.evalStr(`document.querySelector('#typed').lastElementChild.textContent`)
	bare := tab.evalInt(`document.querySelectorAll('#bare > [data-hui-field-error]').length`)
	tab.eval(`(() => { const b = document.getElementById('again'); scrollTo(0, scrollY + b.getBoundingClientRect().bottom - innerHeight); b.click(); })()`)
	tab.waitJS(`document.querySelector('#low > [data-hui-field-error]')`)
	low := tab.evalStr(`(() => { const b = document.querySelector('#low > [data-hui-field-error]').getBoundingClientRect(); return [b.top > -1 && b.bottom < innerHeight + 1, window.__toasts.length].join(); })()`)
	if low != "true,2" || lines != 1 || words != "validation failed" || toasts != 0 || bare != 0 {
		t.Errorf("low=%s lines=%d words=%q toasts=%d bare=%d", low, lines, words, toasts, bare)
	}
}

func TestAChangedFieldLosesItsRefusal(t *testing.T) {
	chromedptest.Parallel(t)
	url := typedRefusalServer(t, `<form id="f" data-cui-rpc="/rpc/fields" data-cui-rpc-method="POST"><div data-hui-field><label for="a">A</label><input id="a" name="title" aria-describedby="hint"><p id="hint">Hint</p></div><div data-hui-field><label for="b">B</label><input id="b" name="other" aria-invalid="true" aria-describedby="b-error"><p id="b-error" data-hui-field-error="filled">Kept</p></div><button id="save" type="submit">Save</button></form>`, "title")
	const state = `(() => { const a = document.getElementById('a'), b = document.getElementById('b'); return [a.getAttribute('aria-invalid'), a.getAttribute('aria-describedby'), document.querySelectorAll('#f [data-hui-field-error="live"]').length, b.getAttribute('aria-invalid')].join(); })()`
	tab := openTab(t, url)
	tab.click("#save")
	tab.waitJS(`document.getElementById('a').getAttribute('aria-invalid') === 'true'`)
	tab.eval(`document.getElementById('b').setAttribute('aria-invalid', 'true')`)
	if got := tab.evalStr(state); got != "true,hint a-error,1,true" {
		t.Fatalf("refused state = %s", got)
	}
	tab.do(chromedp.SendKeys(chromedp.ID(`a`), "Words"))
	if got := tab.evalStr(state); got != ",hint,0,true" {
		t.Errorf("changed state = %s", got)
	}
}

func TestAChangedFieldKeepsAnotherChecksMark(t *testing.T) {
	chromedptest.Parallel(t)
	url := typedRefusalServer(t, `<form id="f" data-cui-rpc="/rpc/fields" data-cui-rpc-method="POST" novalidate><div data-hui-field><label for="a">A</label><input id="a" name="title"></div><div data-hui-field><label for="mail">M</label><input id="mail" name="mail" type="email"></div><button id="save" type="submit">Save</button></form><form><div data-hui-field><label for="json">J</label><input id="json" name="json"></div></form>`, "title")
	const marks = `['a', 'json', 'mail'].map((id) => document.getElementById(id).getAttribute('aria-invalid')).join()`
	tab := openTab(t, url)
	tab.eval(`document.addEventListener('input', ({target: t}) => { if (t.id === 'json') { const bad = !t.value.endsWith('}'); t.setCustomValidity(bad ? 'no' : ''); bad ? t.setAttribute('aria-invalid', 'true') : t.removeAttribute('aria-invalid'); } });
document.addEventListener('focusout', ({target: t}) => { if (t.id === 'mail') setTimeout(() => t.matches(':user-invalid') && t.setAttribute('aria-invalid', 'true')); })`)
	tab.click("#save")
	tab.waitJS(`document.getElementById('a').getAttribute('aria-invalid') === 'true'`)
	tab.do(chromedp.SendKeys(chromedp.ID(`mail`), "x"), chromedp.SendKeys(chromedp.ID(`a`), "Words"))
	tab.waitJS(`document.getElementById('mail').getAttribute('aria-invalid') === 'true'`)
	tab.do(chromedp.SendKeys(chromedp.ID(`json`), "{1"), chromedp.SendKeys(chromedp.ID(`mail`), "y"))
	if broken := tab.evalStr(marks); broken != ",true,true" {
		t.Errorf("broken marks = %q, want ,true,true", broken)
	}
	tab.do(chromedp.SendKeys(chromedp.ID(`json`), "}"), chromedp.SendKeys(chromedp.ID(`mail`), "@client.test"))
	if mended := tab.evalStr(marks); mended != ",," {
		t.Errorf("mended marks = %q, want ,,", mended)
	}
}

func TestSaveAfterACorrectionTakesOneClick(t *testing.T) {
	chromedptest.Parallel(t)
	url := typedRefusalServer(t, `<form id="f" data-cui-rpc="/rpc/fields" data-cui-rpc-method="POST"><div data-hui-field><label for="a">A</label><input id="a" name="title"></div><button id="save" type="submit">Save</button></form>`, "title")
	tab := openTab(t, url)
	tab.click("#save")
	tab.waitJS(`document.getElementById('a').getAttribute('aria-invalid') === 'true'`)
	tab.eval(`document.querySelector('[data-hui-field-error="live"]').style.height = '80px'`)
	tab.do(chromedp.SendKeys(chromedp.ID(`a`), "Words"), chromedp.Click(chromedp.ID(`save`)))
	tab.waitJS(`document.getElementById('a').getAttribute('aria-invalid') === 'true'`)
}

func TestARefusalTakesTheSavedNoticeAway(t *testing.T) {
	chromedptest.Parallel(t)
	url := typedRefusalServer(t, `<p id="saved" data-cui-clear-on-refusal>Saved.</p><p id="other">Stays.</p><form id="f" data-cui-rpc="/rpc/plain" data-cui-rpc-method="POST"><textarea name="body">words</textarea><button id="save" type="submit">Save</button></form>`, "title")
	tab := openTab(t, url)
	tab.click("#save")
	tab.waitJS(`document.querySelector('#f > [data-hui-field-error]')`)
	if left := tab.evalStr(`[!!document.getElementById('saved'), !!document.getElementById('other')].join()`); left != "false,true" {
		t.Errorf("after refusal [saved, other] = %s, want false,true", left)
	}
}

func TestRefusalIsReadFromOnePoliteRegion(t *testing.T) {
	t.Parallel()
	page := htmlPage(`<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST"><div data-hui-field=""><label for="email">Email</label><input id="email" name="email" value=""></div><div data-hui-field=""><label for="city">City</label><input id="city" name="city" value=""><p id="city-error" data-hui-field-error=""></p></div><fieldset data-hui-field=""><legend>Plan</legend><label data-hui-choice=""><input type="radio" id="p-free" name="plan" value="free"> Free</label><label data-hui-choice=""><input type="radio" id="p-pro" name="plan" value="pro"> Pro</label></fieldset><button type="submit" id="go">Save</button></form>`)
	var got struct {
		Text, Role, Live string
		Alerts, Count    int
	}
	var after string
	refuseThenRetry(t, page, `{"email":["is required"],"city":["is required","too short"],"plan":["pick one"]}`,
		`(document.getElementById('cui-form-errors')?.textContent || '') !== ''`,
		chromedptest.EvalInto(`(() => { const r = document.getElementById('cui-form-errors'); return { text: r.textContent, role: r.getAttribute('role'), live: r.getAttribute('aria-live'), alerts: document.querySelectorAll('[role="alert"]').length, count: document.querySelectorAll('#cui-form-errors').length }; })()`, &got),
		`!document.getElementById('email').hasAttribute('aria-invalid')`,
		chromedptest.EvalInto(`document.getElementById('cui-form-errors').textContent`, &after))
	if got.Text != "Email: is required. City: is required, too short. Plan: pick one" || got.Role != "status" || got.Live != "polite" || got.Count != 1 || got.Alerts != 0 || after != "" {
		t.Errorf("live region mismatch: %+v after=%q", got, after)
	}
}

func TestRefusalNamesTheGroupAndClearsOnNavigation(t *testing.T) {
	t.Parallel()
	page := htmlPage(`<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST"><fieldset><legend>Plan</legend><label data-hui-choice=""><input type="radio" name="plan" value="a"> Alpha</label><label data-hui-choice=""><input type="radio" name="plan" value="b"> Beta</label></fieldset><div data-hui-field=""><label>Nickname <input name="nick" value=""></label></div><button type="submit" id="go">Save</button></form>`)
	var text, nickDescribed, after string
	refuseThenRetry(t, page, `{"plan":["pick one"],"nick":["is required"]}`,
		`(document.getElementById('cui-form-errors')?.textContent || '') !== ''`,
		chromedp.Steps(
			chromedptest.EvalInto(`document.getElementById('cui-form-errors').textContent`, &text),
			chromedptest.EvalInto(`(() => { const i = document.querySelector('[name=nick]'); const id = i.getAttribute('aria-describedby'); const n = id && document.getElementById(id); return n ? n.textContent : ''; })()`, &nickDescribed),
			chromedp.Evaluate[chromedp.Void](`window.dispatchEvent(new Event('gofastr:navigate'))`),
			chromedp.Sleep(100*time.Millisecond),
			chromedptest.EvalInto(`document.getElementById('cui-form-errors').textContent`, &after),
		), `true`, chromedp.Steps())
	if text != "Plan: pick one. Nickname: is required" || nickDescribed != "is required" || after != "" {
		t.Errorf("group refusal mismatch: text=%q nick=%q after=%q", text, nickDescribed, after)
	}
}

func TestRefusalSentDuringNavigationIsDroppedAfterCommit(t *testing.T) {
	chromedptest.Parallel(t)
	for _, kind := range []string{"rpc", "plain"} {
		for _, envelope := range []bool{false, true} {
			name := kind + " plain navigator"
			if envelope {
				name = kind + " envelope navigator"
			}
			t.Run(name, func(t *testing.T) { refusalDuringNavCase(t, kind, envelope) })
		}
	}
}

func refusalDuringNavCase(t *testing.T, kind string, envelope bool) {
	srv := commitSite(t, commitForm(kind), true, envelope)
	tab := openTab(t, srv.URL+"/a", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#save")
	tab.eval(`window.__soft = 1; window.__holdNav = true`)
	tab.click("#to-b")
	tab.waitJS(`!!window.__releaseNav`, chromedp.WithPollingTimeout(10*time.Second))
	tab.click("#save")
	tab.waitJS(`!!window.__release`, chromedp.WithPollingTimeout(10*time.Second))
	tab.eval(`window.__releaseNav()`)
	tab.waitJS(`document.getElementById('page')?.textContent === '/b'`, chromedp.WithPollingTimeout(10*time.Second))
	tab.eval(`window.__release()`)
	time.Sleep(600 * time.Millisecond)
	if !tab.evalBool(`window.__soft === 1`) || tab.evalBool(`!!window.__gofastr._navHooks.envelope`) != envelope {
		t.Fatal("fixture nav mismatch")
	}
	if reg, inv := tab.evalStr(`document.getElementById('cui-form-errors')?.textContent || ''`), tab.evalInt(`document.querySelectorAll('[aria-invalid="true"]').length`); reg != "" || inv != 0 {
		t.Errorf("/a refusal leaked onto /b: region=%q invalid=%d", reg, inv)
	}
}

func TestRefusalAfterFailedNavigationIsReported(t *testing.T) {
	chromedptest.Parallel(t)
	for _, kind := range []string{"rpc", "plain"} {
		for _, inLayout := range []bool{false, true} {
			name := kind + " in main"
			if inLayout {
				name = kind + " in layout"
			}
			t.Run(name, func(t *testing.T) {
				srv := commitSite(t, commitForm(kind), inLayout, false)
				tab := openTab(t, srv.URL+"/a", chromedptest.Timeout(60*time.Second))
				tab.waitVisible("#save")
				tab.eval(`window.__soft = 1`)
				tab.click("#save")
				tab.waitJS(`!!window.__release`, chromedp.WithPollingTimeout(10*time.Second))
				tab.click("#to-fail")
				tab.waitJS(`!!document.querySelector('.cui-nav-toast.is-visible') && location.pathname === '/a'`, chromedp.WithPollingTimeout(10*time.Second))
				tab.eval(`window.__release()`)
				tab.waitJS(`document.getElementById('email').getAttribute('aria-invalid') === 'true'`, chromedp.WithPollingTimeout(10*time.Second))
				time.Sleep(300 * time.Millisecond)
				if !tab.evalBool(`window.__soft === 1`) || tab.evalStr(`document.getElementById('page').textContent`) != "/a" {
					t.Fatal("failed nav did not stay on /a")
				}
				if reg := tab.evalStr(`document.getElementById('cui-form-errors')?.textContent || ''`); !strings.Contains(reg, "Email: is required") {
					t.Errorf("region reads %q, want Email: is required", reg)
				}
			})
		}
	}
}

func TestPlainFormOlderSuccessKeepsNewerRefusal(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int32
	head := `<script>window.__gofastr_transport=(i,n)=>{const p=fetch(i,n);return String((i&&i.url)||i).includes('/save')?new Promise(r=>{(window.__held||={})[String(n.body)]=()=>r(p);}):p;};
addEventListener('gofastr:formresult',(e)=>(window.__results||=[]).push(e.detail.ok));</script>`
	base := newRuntimeSite(t,
		route("/save", func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			if r.FormValue("email") == "old@example.com" {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprint(w, `{"error":"validation failed","fields":{"email":["is taken"]}}`)
		}),
		htmlRoute("/", htmlDoc(head, `<form id="f" action="/save" method="PUT" data-cui-spa><div data-hui-field=""><label for="email">Email</label><input id="email" name="email" value="old@example.com"></div><button type="submit" id="save">Save</button></form>`)),
	)
	const older, newer = `email=old%40example.com`, `email=new%40example.com`
	tab := openTab(t, base+"/", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#save")
	tab.waitJS(`!!window.__gofastr?.loadModule`, chromedp.WithPollingTimeout(10*time.Second))
	tab.eval(`window.__gofastr.loadModule('formerrors')`)
	tab.waitJS(`!!window.__gofastr.loadedModules?.formerrors`, chromedp.WithPollingTimeout(10*time.Second))
	tab.click("#save")
	tab.waitJS(`!!window.__held?.['`+older+`']`, chromedp.WithPollingTimeout(10*time.Second))
	tab.eval(`document.getElementById('email').value = 'new@example.com'`)
	tab.click("#save")
	tab.waitJS(`!!window.__held?.['`+newer+`']`, chromedp.WithPollingTimeout(10*time.Second))
	tab.eval(`window.__held['` + newer + `']()`)
	tab.waitJS(`document.getElementById('email').getAttribute('aria-invalid') === 'true'`, chromedp.WithPollingTimeout(10*time.Second))
	time.Sleep(150 * time.Millisecond)
	tab.eval(`window.__held['` + older + `']()`)
	time.Sleep(400 * time.Millisecond)
	if hits.Load() != 2 {
		t.Fatalf("hits=%d, want 2", hits.Load())
	}
	if inv, reg := tab.evalStr(`document.getElementById('email').getAttribute('aria-invalid') || ''`), tab.evalStr(`document.getElementById('cui-form-errors')?.textContent || ''`); inv != "true" || !strings.Contains(reg, "Email: is taken") {
		t.Errorf("older success erased newer refusal: invalid=%q region=%q", inv, reg)
	}
	var results []bool
	tab.evalJSON(`window.__results || []`, &results)
	for _, ok := range results {
		if ok {
			t.Errorf("formresult reported clean after newer refusal: %v", results)
		}
	}
}

func TestOneFormSuccessKeepsTheOthersRefusal(t *testing.T) {
	chromedptest.Parallel(t)
	refuseOnce := func(field string) http.HandlerFunc {
		var n atomic.Int32
		return func(w http.ResponseWriter, _ *http.Request) {
			if n.Add(1) > 1 {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprintf(w, `{"error":"validation failed","fields":{%q:["is required"]}}`, field)
		}
	}
	head := `<script>window.__hold=true;window.__gofastr_transport=(i,n)=>{const p=fetch(i,n);return window.__hold&&String((i&&i.url)||i).includes('/rpc/')?new Promise(r=>{(window.__held||=[]).push(()=>r(p));}):p;};</script>`
	body := `<form id="a" data-cui-rpc="/rpc/a" data-cui-rpc-method="POST"><div data-hui-field=""><label for="first">First</label><input id="first" name="first" value=""></div></form>` +
		`<form id="b" data-cui-rpc="/rpc/b" data-cui-rpc-method="POST"><div data-hui-field=""><label for="second">Second</label><input id="second" name="second" value=""></div></form>`
	base := newRuntimeSite(t, route("/rpc/a", refuseOnce("first")), route("/rpc/b", refuseOnce("second")), htmlRoute("/", htmlDoc(head, body)))
	const regionText = `document.getElementById('cui-form-errors')?.textContent || ''`
	tab := openTab(t, base+"/", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#b")
	tab.waitJS(`!!window.__gofastr?.loadModule`, chromedp.WithPollingTimeout(10*time.Second))
	tab.eval(`window.__gofastr.loadModule('formerrors')`)
	tab.waitJS(`!!window.__gofastr.loadedModules?.formerrors`, chromedp.WithPollingTimeout(10*time.Second))
	tab.eval(`document.getElementById('a').requestSubmit(); document.getElementById('b').requestSubmit()`)
	tab.waitJS(`(window.__held || []).length === 2`, chromedp.WithPollingTimeout(10*time.Second))
	tab.eval(`window.__hold = false; window.__held.forEach((go) => go())`)
	tab.waitJS(regionText+`.includes('First') && `+regionText+`.includes('Second')`, chromedp.WithPollingTimeout(10*time.Second))
	tab.eval(`document.getElementById('a').requestSubmit()`)
	tab.waitJS(`!document.getElementById('first').hasAttribute('aria-invalid')`, chromedp.WithPollingTimeout(10*time.Second))
	time.Sleep(150 * time.Millisecond)
	if afterA := tab.evalStr(regionText); strings.Contains(afterA, "First") || !strings.Contains(afterA, "Second: is required") {
		t.Errorf("after A saved region = %q, want only Second", afterA)
	}
	tab.eval(`document.getElementById('b').requestSubmit()`)
	tab.waitJS(`!document.getElementById('second').hasAttribute('aria-invalid')`, chromedp.WithPollingTimeout(10*time.Second))
	time.Sleep(150 * time.Millisecond)
	if afterB := tab.evalStr(regionText); afterB != "" {
		t.Errorf("after both saved region = %q, want empty", afterB)
	}
}

const ssrErroredFormBody = `<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST">
  <div data-hui-field=""><label for="a">A</label><input id="a" name="a" value="" aria-invalid="true" aria-describedby="a-error"><p id="a-error" role="alert" data-hui-field-error="">A was wrong</p></div>
  <div data-hui-field=""><label for="b">B</label><input id="b" name="b" value="" aria-invalid="true" aria-describedby="b-error"><p id="b-error" role="alert" data-hui-field-error="">B was wrong</p></div>
  <button type="submit" id="go">Save</button></form>`

const ssrErrorState = `JSON.stringify({a:document.getElementById('a-error').textContent,b:document.getElementById('b-error').textContent,aInvalid:document.getElementById('a').getAttribute('aria-invalid')||'',bInvalid:document.getElementById('b').getAttribute('aria-invalid')||''})`

func TestSSRErrorClearedOnJSRetry(t *testing.T) {
	chromedptest.Parallel(t)
	srv := formErrorsServer(t, htmlPage(ssrErroredFormBody), func(int32) (int, string) {
		return http.StatusUnprocessableEntity, `{"error":"validation failed","fields":{"b":["B is still wrong"]}}`
	})
	tab := openTab(t, srv.URL+"/", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#go")
	tab.click("#go")
	tab.waitJS(`document.getElementById('b-error').textContent === 'B is still wrong'`, chromedp.WithPollingTimeout(10*time.Second))
	if st := tab.evalStr(ssrErrorState); st != `{"a":"","b":"B is still wrong","aInvalid":"","bInvalid":"true"}` {
		t.Errorf("state = %s", st)
	}
}

func TestSSRErrorClearedOnJSSuccess(t *testing.T) {
	chromedptest.Parallel(t)
	srv := formErrorsServer(t, htmlPage(ssrErroredFormBody), func(int32) (int, string) { return http.StatusOK, `{"ok":true}` })
	tab := openTab(t, srv.URL+"/", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#go")
	tab.click("#go")
	tab.waitJS(`document.getElementById('a-error').textContent === '' && document.getElementById('b-error').textContent === ''`)
	if st := tab.evalStr(ssrErrorState); st != `{"a":"","b":"","aInvalid":"","bInvalid":""}` {
		t.Errorf("state = %s", st)
	}
}

func TestSSRExternalErrorClearedOnJSSuccess(t *testing.T) {
	chromedptest.Parallel(t)
	outside := map[string]string{
		"field":       `<div data-hui-field=""><label for="x">X</label><input id="x" name="x" form="f" value="" aria-invalid="true" aria-describedby="x-error"><p id="x-error" role="alert" data-hui-field-error="">X was wrong</p></div>`,
		"bare choice": `<label data-hui-choice=""><input type="checkbox" id="x" name="x" form="f" value="yes" aria-invalid="true" aria-describedby="x-error"> X</label><p id="x-error" role="alert" data-hui-field-error="">X was wrong</p>`,
	}
	forms := map[string]string{
		"rpc":   `<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST">`,
		"plain": `<form id="f" action="/rpc/save" method="POST" enctype="application/json">`,
	}
	for kind, open := range forms {
		for shape, field := range outside {
			page := htmlPage(`<section>` + field + `</section>` + open + `<div data-hui-field=""><label for="email">Email</label><input id="email" name="email" value="a@b.c"></div><button type="submit" id="go">Save</button></form>`)
			t.Run(kind+" "+shape, func(t *testing.T) {
				srv := formErrorsServer(t, page, func(int32) (int, string) { return http.StatusOK, `{"ok":true}` })
				tab := openTab(t, srv.URL+"/", chromedptest.Timeout(60*time.Second))
				tab.waitVisible("#go")
				if !tab.evalBool(`!window.__gofastr?.loadedModules?.formerrors`) {
					t.Fatal("formerrors loaded before retry")
				}
				tab.click("#go")
				tab.waitJS(`document.getElementById('x-error').textContent === ''`)
				if st := tab.evalStr(`(document.getElementById('x').getAttribute('aria-invalid') || '') + '|' + document.getElementById('x-error').textContent`); st != "|" {
					t.Errorf("external control state = %q, want |", st)
				}
			})
		}
	}
}

func TestRetryClearsServerSummary(t *testing.T) {
	chromedptest.Parallel(t)
	forms := map[string]string{
		"rpc":   `<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST" data-hui-form-errors="">`,
		"plain": `<form id="f" action="/rpc/save" method="POST" data-cui-spa data-hui-form-errors="">`,
	}
	for _, kind := range []string{"rpc", "plain"} {
		for _, c := range []struct {
			name   string
			warm   bool
			status int
		}{{"cold 200", false, 200}, {"warm 200", true, 200}, {"422", false, 422}} {
			t.Run(kind+" "+c.name, func(t *testing.T) { retryClearsSummaryCase(t, forms[kind], c.warm, c.status) })
		}
	}
}

func retryClearsSummaryCase(t *testing.T, formOpen string, warm bool, status int) {
	body := `{"ok":true}`
	if status != 200 {
		body = `{"error":"validation failed","fields":{"email":["is taken"]}}`
	}
	page := htmlPage(formOpen + `<div role="alert" tabindex="-1">Try again</div><div data-hui-field=""><label for="email">Email</label><input id="email" name="email" value="a@b.c"></div><button type="submit" id="save">Save</button></form>`)
	srv := formErrorsServer(t, page, func(int32) (int, string) { return status, body })
	tab := openTab(t, srv.URL+"/", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#save")
	if warm {
		tab.do(chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadModule('formerrors').then(() => true)`, chromedp.EvalAwaitPromise))
	}
	tab.eval(`window.__results = []; document.getElementById('f').addEventListener('gofastr:formresult', (e) => window.__results.push(e.detail.ok))`)
	tab.click("#save")
	tab.waitJS(`window.__results.length > 0`, chromedp.WithPollingTimeout(10*time.Second))
	time.Sleep(400 * time.Millisecond)
	if tab.evalBool(`[...document.querySelectorAll('[role="alert"]')].some((e) => e.textContent.includes('Try again'))`) || tab.evalBool(`document.getElementById('f').hasAttribute('data-hui-form-errors')`) {
		t.Errorf("summary outlived answer %d", status)
	}
	want := 1
	if status == 200 {
		want = 0
	}
	if got := tab.evalInt(`document.querySelectorAll('[aria-invalid="true"]').length`); got != want {
		t.Errorf("invalid count = %d, want %d", got, want)
	}
}

func TestWireErrorsMatchNamesExactly(t *testing.T) {
	chromedptest.Parallel(t)
	for _, name := range []string{"addressLine1", "address_line1"} {
		t.Run(name, func(t *testing.T) {
			url := typedRefusalServer(t, fmt.Sprintf(`<form data-cui-rpc="/rpc/fields" data-cui-rpc-method="POST"><div data-hui-field><label for="author">Author</label><input id="author" name="%s"></div><button id="save" type="submit">Save</button></form>`, name), "addressLine1")
			tab := openTab(t, url)
			tab.click("#save")
			tab.waitJS(`!!window.__gofastr.loadedModules.formerrors && (!!document.getElementById('author').getAttribute('aria-invalid') || !!document.querySelector('form>[data-hui-field-error]'))`)
			inv := tab.evalStr(`document.getElementById('author').getAttribute('aria-invalid') || ''`)
			lines := tab.evalInt(`document.querySelectorAll('form>[data-hui-field-error]').length`)
			matched := name == "addressLine1"
			if (inv == "true") != matched || (lines == 0) != matched {
				t.Fatalf("field %q: invalid=%q lines=%d", name, inv, lines)
			}
		})
	}
}

func TestFormErrorsReadTypedHandlerEnvelope(t *testing.T) {
	chromedptest.Parallel(t)
	url := typedRefusalServer(t, `<form id="f" data-cui-rpc="/rpc/fields" data-cui-rpc-method="POST"><div data-hui-field=""><label for="f-title">Title</label><input id="f-title" name="title" value=""></div><button type="submit" id="go">Save</button></form><form id="g" data-cui-rpc="/rpc/plain" data-cui-rpc-method="POST"><button type="submit" id="go2">Save</button></form>`)
	tab := openTab(t, url, chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#ready")
	tab.click("#go")
	tab.waitJS(`window.__gofastr.loadedModules.formerrors === true && (document.getElementById('f-title').getAttribute('aria-invalid') === 'true' || window.__toasts.length > 0)`, chromedp.WithPollingTimeout(10*time.Second))
	if inv, msg := tab.evalStr(`document.getElementById('f-title').getAttribute('aria-invalid') || ''`), tab.evalStr(`(document.getElementById('f-title-error') || {}).textContent || ''`); inv != "true" || msg == "" {
		t.Fatalf("typed refusal: invalid=%q msg=%q", inv, msg)
	}
	tab.click("#go2")
	tab.waitJS(`window.__toasts.length > 0`, chromedp.WithPollingTimeout(10*time.Second))
	if title := tab.evalStr(`window.__toasts[window.__toasts.length - 1].title`); title != "validation failed" {
		t.Fatalf("toast title = %q, want validation failed", title)
	}
}

func TestRPCErrorToastReadsTypedHandlerEnvelope(t *testing.T) {
	chromedptest.Parallel(t)
	url := typedRefusalServer(t, `<button id="b" data-cui-rpc="/rpc/plain" data-cui-rpc-error-toast="Could not save">Go</button>`)
	tab := openTab(t, url, chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#ready")
	tab.click("#b")
	tab.waitJS(`window.__toasts.length > 0`, chromedp.WithPollingTimeout(10*time.Second))
	if body := tab.evalStr(`window.__toasts[0].body`); body != "validation failed" {
		t.Fatalf("error toast body = %q, want validation failed", body)
	}
}

// runtimeJSAttrs is the attribute set the fragment map below must own.
func runtimeJSAttrs(t *testing.T) []string {
	t.Helper()
	attrs, err := treegate.RuntimeJSAttrs(".")
	if err != nil {
		t.Fatal(err)
	}
	return attrs
}

// --- Runtime composition gate (spec: scratchpad/SPEC-runtime-composer.md) ---
//
// The tests below extend the attribute parity gates in internal/treegate
// to the attribute→fragment map declared in fragments.go. Together they enforce
// that every data-cui-* attribute in the runtime sources has exactly one
// declared owner (a core fragment or an on-demand module), that the
// declared set never drifts ahead of the source, and that the fragment
// dependency graph is well-formed. This is the build-time half of Hard
// rule 5: a new attribute without an owning fragment fails the build
// before it can ship, and a removed attribute leaves a stale entry that
// also fails.
//
// They read treegate.RuntimeJSAttrs, the same source-of-truth scanner the
// doc-parity gates use, so there is one definition of "what attributes
// exist", not two.

// TestFragmentMapComplete is gate item 1: every data-cui-* attribute the
// runtime JS references must have a declared owning fragment or module in
// fragments.go. A new attribute that ships without an entry here fails the
// build, which is the point: composition cannot serve an attribute whose
// owner it does not know, and the map is how it knows.
func TestFragmentMapComplete(t *testing.T) {
	var unowned []string
	for _, a := range runtimeJSAttrs(t) {
		kind, _ := attrOwner(a)
		if kind == "" {
			unowned = append(unowned, a)
		}
	}
	if len(unowned) > 0 {
		t.Errorf("%d data-cui-* attribute(s) referenced by the runtime sources have "+
			"no owning fragment or module in fragments.go (runtime-composer gate):\n  %s\n"+
			"Assign each to the fragment (fragmentAttrs) or src/*.js module (moduleAttrs) "+
			"that implements its handler — see the ownership rule in fragments.go.",
			len(unowned), strings.Join(unowned, "\n  "))
	}
}

// TestFragmentMapNoStale is gate item 2: every attribute declared in
// fragments.go must still exist in the runtime sources. A stale entry is
// usually a rename or removal that forgot to update the map; left in place
// it would make the composition serve a fragment for a marker nobody emits.
func TestFragmentMapNoStale(t *testing.T) {
	src := map[string]struct{}{}
	for _, a := range runtimeJSAttrs(t) {
		src[a] = struct{}{}
	}
	check := func(owner, attr string) {
		if _, ok := src[attr]; !ok {
			t.Errorf("attribute %q declared under %q in fragments.go is NOT present in any "+
				"runtime source (runtime.js or src/*.js) — it was likely renamed or removed; "+
				"drop the entry or reassign the new name.", attr, owner)
		}
	}
	for frag, attrs := range fragmentAttrs {
		for _, a := range attrs {
			check("fragment "+frag, a)
		}
	}
	for mod, attrs := range moduleAttrs {
		for _, a := range attrs {
			check("module "+mod, a)
		}
	}
}

// TestFragmentMapNoDuplicate asserts the two tables never assign the same
// attribute twice. A double-assignment would make the completeness gate
// ambiguous about which owner serves the marker, and is almost always a
// transcription error introduced while splitting the map.
func TestFragmentMapNoDuplicate(t *testing.T) {
	seen := make(map[string]string) // attr -> first owner
	record := func(owner, attr string) {
		if prev, ok := seen[attr]; ok {
			t.Errorf("attribute %q is assigned to BOTH %q and %q — each data-cui-* attribute "+
				"has exactly one owner; pick the fragment/module that implements its handler.",
				attr, prev, owner)
		}
		seen[attr] = owner
	}
	for frag, attrs := range fragmentAttrs {
		for _, a := range attrs {
			record("fragment "+frag, a)
		}
	}
	for mod, attrs := range moduleAttrs {
		for _, a := range attrs {
			record("module "+mod, a)
		}
	}
}

// TestFragmentNamesValid is gate item 3: every key in fragmentAttrs must be
// one of the declared fragment names in `fragments`. A typo here
// (e.g. "widget-boot" vs "widgets-boot") would otherwise silently produce a
// fragment that no composition can name.
func TestFragmentNamesValid(t *testing.T) {
	for frag := range fragmentAttrs {
		if _, ok := fragments[frag]; !ok {
			t.Errorf("fragmentAttrs key %q is not in the declared fragment set `fragments` "+
				"— fix the typo or add the fragment to `fragments`.", frag)
		}
	}
}

// TestFragmentDepsAcyclic is gate item 4: the declared dependency edges
// must form a DAG and every named dependency must resolve to a declared
// fragment. Without this the composer's closure could recurse infinitely or
// reference a fragment that does not exist, which is the failure mode that
// turns the map from a gate into mere documentation.
func TestFragmentDepsAcyclic(t *testing.T) {
	const (
		white = 0 // unvisited
		gray  = 1 // on the current DFS path (back-edge ⇒ cycle)
		black = 2 // fully explored
	)
	color := make(map[string]int, len(fragments))
	var visit func(name string, path []string) bool
	visit = func(name string, path []string) bool {
		switch color[name] {
		case gray:
			t.Errorf("fragment dependency cycle: %s -> %s",
				strings.Join(append(path, name), " -> "), name)
			return false
		case black:
			return true
		}
		def, ok := fragments[name]
		if !ok {
			t.Errorf("dependency %q is referenced in a fragment's deps but is not a declared "+
				"fragment — add it to `fragments` or fix the name.", name)
			return false
		}
		color[name] = gray
		for _, d := range def.deps {
			if !visit(d, append(path, name)) {
				return false
			}
		}
		color[name] = black
		return true
	}
	// Visit in sorted order so any failure report is stable across runs.
	names := make([]string, 0, len(fragments))
	for n := range fragments {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		visit(n, nil)
	}
}

// TestFragmentModulesValid extends gate item 3 to module-owned attributes:
// every key in moduleAttrs must be a real embedded runtime module (a file
// under src/*.js served at /__gofastr/runtime/<name>.js). A module name that
// no .js file backs would direct a marker's demand-load at a 404. Named
// TestFragment* so every gate test runs under a single -run filter.
func TestFragmentModulesValid(t *testing.T) {
	real := map[string]struct{}{}
	for _, n := range ModuleNames() {
		real[n] = struct{}{}
	}
	var stale []string
	for mod := range moduleAttrs {
		if _, ok := real[mod]; !ok {
			stale = append(stale, mod)
		}
	}
	if len(stale) > 0 {
		sort.Strings(stale)
		t.Errorf("%d moduleAttrs key(s) are not embedded src/*.js modules:\n  %s\n"+
			"Every moduleAttrs key must match a src/<name>.js file. Drop the entry or "+
			"add the module file.", len(stale), strings.Join(stale, "\n  "))
	}
}
