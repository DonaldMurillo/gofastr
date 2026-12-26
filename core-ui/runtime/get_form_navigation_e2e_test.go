package runtime

//gofastr:test-reads /framework/headless/leaveguard.js

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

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
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/?spa=1"), chromedp.WaitVisible(chromedp.ID(`go`)),
		chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`(() => {
			const form = document.getElementById('f'); form.method = 'get'; form.action = '/wrong';
			const button = document.getElementById('go'); button.name = 'format'; button.value = 'selected';
			button.setAttribute('formmethod', 'post'); button.setAttribute('formaction', '/submit');
			button.setAttribute('formenctype', %q);
		})()`, encoding)),
		chromedp.Click(chromedp.ID(`go`)), chromedp.WaitVisible(chromedp.ID(`landed`)),
	); err != nil {
		t.Fatal(err)
	}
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
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/?spa=1"), chromedp.WaitVisible(chromedp.ID(`go`)),
		chromedp.Evaluate[chromedp.Void](`(() => {
			window.formDocumentProbe = 'kept';
			const frame = document.createElement('iframe'); frame.name = 'answer'; frame.id = 'answer'; document.body.append(frame);
			const button = document.getElementById('go'); button.name = 'chosen'; button.value = 'native'; button.setAttribute('formtarget', 'answer');
		})()`),
		chromedp.Click(chromedp.ID(`go`)),
		chromedp.Poll[chromedp.Void](`!!document.getElementById('answer').contentDocument?.getElementById('landed')`),
		chromedptest.EvalInto(`window.formDocumentProbe === 'kept' && location.pathname === '/'`, &original),
	); err != nil {
		t.Fatal(err)
	}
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
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<html><body><p id="native-result">done</p></body></html>`)
		},
	})
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var kept bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"), chromedp.WaitVisible(chromedp.ID(`go`)),
		chromedp.Click(chromedp.ID(`go`)),
		chromedp.Poll[chromedp.Void](`!!document.getElementById('answer')?.contentDocument?.getElementById('native-result')`),
		chromedptest.EvalInto(`location.pathname === '/' && !!document.getElementById('get-form') && !!document.getElementById('answer').contentDocument.getElementById('native-result')`, &kept),
	); err != nil {
		t.Fatal(err)
	}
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
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/?spa=1"), chromedp.WaitVisible(chromedp.ID(`go`)),
		chromedp.Evaluate[chromedp.Void](`(() => {
			const form = document.getElementById('f');
			form.setAttribute('method', 'get'); form.setAttribute('action', '/landing');
			form.innerHTML = '<input name="method" value="card"><button id="go">Search</button>';
			window.__gofastr.navigate = path => { window.methodFormDestination = path; };
		})()`),
		chromedp.Click(chromedp.ID(`go`)),
		chromedp.Poll[chromedp.Void](`typeof window.methodFormDestination === 'string'`),
		chromedptest.EvalInto(`window.methodFormDestination`, &destination),
	); err != nil {
		t.Fatal(err)
	}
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
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<html><body><div id="done">done</div></body></html>`)
		},
	})
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	if err := chromedp.Do(ctx, chromedp.Navigate(base+"/"), chromedp.WaitVisible(chromedp.ID(`go`)), chromedp.Click(chromedp.ID(`go`)), chromedp.WaitVisible(chromedp.ID(`done`))); err != nil {
		t.Fatal(err)
	}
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
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, js)
	})
	mux.HandleFunc("/guard.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write(guard)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><html><head><script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/away"}]</script></head><body><main role="main" tabindex="-1">
		<form id="dirty" data-hui-leave-guard data-hui-leave-guard-message="Discard edits?"><input id="edit" name="name"></form>
		<form id="search" method="get" action="/away#result" data-cui-spa><input name="q" value="files"><button id="go">Search</button></form>
		</main>`+confirmTemplate+`<script src="/__gofastr/runtime.js"></script><script src="/guard.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var afterCancel, afterDiscard bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`go`)),
		chromedp.Poll[chromedp.Void](`typeof __gofastr._leaveGuard?.ok === 'function'`),
		chromedp.SendKeys(chromedp.ID(`edit`), "unsaved"),
		// Even when an intercept resolver would claim this as a harmless
		// overlay, NS.navigate replaces the page and must guard its edits.
		chromedp.Evaluate[chromedp.Void](`window.__gofastr._interceptScope = () => null; window.confirm = () => {throw new Error('themed guard required')}`),
		chromedp.Click(chromedp.ID(`go`)), chromedp.Poll[chromedp.Void](`!!document.querySelector('body > dialog[open]')`, chromedp.WithPollingTimeout(4*time.Second)),
		chromedp.Click(chromedp.CSS(`body > dialog [data-cui-confirm-part="cancel"]`)),
		chromedp.Sleep(150*time.Millisecond),
		chromedptest.EvalInto(`location.pathname === '/' && document.getElementById('edit').value === 'unsaved' && document.getElementById('dirty').hasAttribute('data-hui-dirty')`, &afterCancel),
		chromedp.Click(chromedp.ID(`go`)), chromedp.Poll[chromedp.Void](`!!document.querySelector('body > dialog[open]')`, chromedp.WithPollingTimeout(4*time.Second)),
		chromedp.Click(chromedp.CSS(`body > dialog [data-cui-confirm-part="accept-danger"]`)),
		chromedp.Poll[chromedp.Void](`location.pathname === '/away' && location.search === '?q=files' && location.hash === '#result'`),
		chromedptest.EvalInto(`!document.getElementById('dirty').hasAttribute('data-hui-dirty')`, &afterDiscard),
	); err != nil {
		t.Fatal(err)
	}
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
			if err := chromedp.Do(ctx,
				chromedp.Navigate(base+"/?spa=1"), chromedp.WaitVisible(chromedp.ID(`go`)),
				chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`(() => {
					const form = document.getElementById('f');
					if (%q) form.setAttribute('method', %q); else form.removeAttribute('method');
				})()`, method, method)),
				chromedp.Click(chromedp.ID(`go`)), chromedp.WaitVisible(chromedp.ID(`landed`)),
			); err != nil {
				t.Fatal(err)
			}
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
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/?enctype=application/json"), chromedp.WaitVisible(chromedp.ID(`go`)),
		chromedp.Evaluate[chromedp.Void](`(() => {
			const form = document.getElementById('f');
			form.innerHTML = '<input name="q" value="files"><button id="go" formmethod="get" formaction="/landing">Search</button>';
			window.__gofastr.navigate = path => { window.jsonFormDestination = path; };
		})()`),
		chromedp.Click(chromedp.ID(`go`)),
		chromedp.Poll[chromedp.Void](`typeof window.jsonFormDestination === 'string'`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.EvalInto(`window.jsonFormDestination`, &destination),
	); err != nil {
		t.Fatal(err)
	}
	if destination != "/landing?q=files" {
		t.Fatalf("JSON form's GET submitter did not navigate: %q", destination)
	}
}

// With the rpc module down, a marked form the bridge would POST or PATCH is
// not replayed natively: the browser would send it as a GET with its fields
// in the URL. It stays put with the module warning.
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
			if err := chromedp.Do(ctx,
				chromedp.Navigate(base+"/"), chromedp.WaitVisible(chromedp.ID(`go`)),
				chromedp.Evaluate[chromedp.Void](`(() => { const warn = console.warn; console.warn = (...a) => { window.rpcWarned = true; warn(...a); }; })()`),
				chromedp.Click(chromedp.ID(`go`)),
				chromedp.Poll[chromedp.Void](`window.rpcWarned === true`, chromedp.WithPollingTimeout(5*time.Second)),
				chromedp.Sleep(300*time.Millisecond),
				chromedptest.EvalInto(`location.pathname + location.search`, &path),
			); err != nil {
				t.Fatal(err)
			}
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
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<html><body><div id="done">done</div></body></html>`)
		},
	})
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	if err := chromedp.Do(ctx, chromedp.Navigate(base+"/"), chromedp.WaitVisible(chromedp.ID(`go`)), chromedp.Click(chromedp.ID(`go`)), chromedp.WaitVisible(chromedp.ID(`done`))); err != nil {
		t.Fatal(err)
	}
	if got := query.Load(); got != "GET:notes" {
		t.Fatalf("module failure dropped the JSON form's GET: %v", got)
	}
}
