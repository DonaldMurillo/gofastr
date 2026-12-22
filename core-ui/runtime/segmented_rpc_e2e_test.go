package runtime

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// segmentedRadio emits the exact <input type="radio"> markup the
// framework/ui.SegmentedControl component renders for one option (see
// framework/ui/segmented.go). Keeping the runtime-level fixture
// byte-equivalent to the component output means this test exercises the
// real dispatch path without crossing the core-ui → framework layer line;
// framework/ui/segmented_test.go pins that the component emits these
// attributes. rpc.js is the unit under test here, not the component.
const segmentedRadio = `
<input type="radio" name="%s" value="%s" class="fui-segmented__input" id="%s--%s"
       data-cui-rpc="%s" data-cui-rpc-method="POST"%s>`

func segmentedPage(form bool, extraInputAttrs, signalSpan string) string {
	var signalAttr string
	if signalSpan != "" {
		signalAttr = ` data-cui-rpc-signal="` + signalSpan + `"`
	}
	radio := func(val string) string {
		return fmt.Sprintf(segmentedRadio, "plan", val, "plan", val, "/plan/set", signalAttr+extraInputAttrs)
	}
	open, closeTag := "<div>", "</div>"
	if form {
		open, closeTag = `<form id="picker">`, `</form>`
	}
	echo := "single"
	if signalSpan == "" {
		echo = ""
	}
	return fmt.Sprintf(`<!doctype html><html><head><title>seg</title></head><body>
%s
  <div class="fui-segmented" role="radiogroup" aria-label="Plan" data-count="2">
    <label class="fui-segmented__option" for="plan--single" data-position="0">%s<span>Single machine</span></label>
    <label class="fui-segmented__option" for="plan--unlimited" data-position="1">%s<span>Unlimited machines</span></label>
  </div>
%s
<p>Chosen: <span id="echo" data-cui-signal="plan-echo" data-cui-signal-mode="text">%s</span></p>
<span id="ready">ready</span>
<script src="/__gofastr/runtime.js"></script>
</body></html>`, open, radio("single"), radio("unlimited"), closeTag, echo)
}

// planSetHandler records the decoded JSON body and replies with the chosen
// plan value, falling back to the SAME confident default a real handler
// uses when the field is missing. Before the fix the body is empty, so the
// handler reads plan="" and renders "single" even after the operator clicks
// "Unlimited machines": the bug is not a missing request, it is a request
// that arrives without the selection, producing a confidently wrong answer.
func planSetHandler(t *testing.T, mu *sync.Mutex, recorded *map[string]string, hits *int) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var m map[string]string
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &m)
		}
		mu.Lock()
		*hits++
		*recorded = m
		mu.Unlock()
		chosen := m["plan"]
		if chosen == "" {
			chosen = "single" // the confidently-wrong default the empty-body bug produces
		}
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, chosen)
	}
}

// TestSegmentedControl_RPCPostsSelectedValue is the core proof for #194: a
// SegmentedControl radio inside a <form> with RPCPath must POST a body
// carrying the CHOSEN segment's name=value so the handler renders the right
// value, not the default. The old rpc.js only serialized a FORM node, so a
// radio dispatched with an empty body and the handler fell through to its
// default, clicking "Unlimited machines" rendered "single".
func TestSegmentedControl_RPCPostsSelectedValue(t *testing.T) {
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var recorded map[string]string
	hits := 0

	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(js))
	})
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/plan/set", planSetHandler(t, &mu, &recorded, &hits))
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, segmentedPage(true, "", "plan-echo"))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	var echo string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		// Click the "Unlimited machines" radio. The browser checks it before
		// the click event fires, so new FormData(radio.form) carries plan=unlimited.
		chromedp.Click(chromedp.ID(`plan--unlimited`)),
		chromedp.Sleep(800*time.Millisecond),
		chromedptest.Into(&echo, chromedp.Text(chromedp.ID(`echo`))),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if hits != 1 {
		t.Fatalf("plan RPC hit %d time(s), want 1", hits)
	}
	got := recorded["plan"]
	if got != "unlimited" {
		t.Errorf("server received plan=%q, want \"unlimited\" — the radio's selection did not round-trip in the body (recorded=%v)", got, recorded)
	}
	// The echo is the user-visible symptom: before the fix the empty body made
	// the handler render its default, so the operator saw "single" after
	// clicking "Unlimited machines". Assert the CHOSEN value renders.
	if echo != "unlimited" {
		t.Errorf("echo rendered %q, want \"unlimited\" — the server echoed its default because the selection never arrived", echo)
	}
}

// rpcControlServer serves page at / and the plan handler at /plan/set,
// plus a hidden widget named dlg whose chrome is the same page fragment.
func rpcControlServer(t *testing.T, page, chrome string, plan http.HandlerFunc) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, MustRuntimeJS())
	})
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[{"hidden":true,"cfg":{"name":"dlg","chromePath":"/chrome/dlg"}}]`)
	})
	mux.HandleFunc("/chrome/dlg", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<div class="cui-widget" data-cui-widget="dlg" role="dialog" aria-label="dlg">`+chrome+`</div>`)
	})
	mux.HandleFunc("/plan/set", plan)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, page)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

const rpcControlPage = `<!doctype html><html><body>%s<span id="ready">ready</span><script src="/__gofastr/runtime.js"></script></body></html>`

const twoPlans = `<form><label for="plan--single"><input type="radio" name="plan" value="single" id="plan--single" checked data-cui-rpc="/plan/set" data-cui-rpc-signal="plan-echo"><span>Single</span></label>
<label for="plan--unlimited"><input type="radio" name="plan" value="unlimited" id="plan--unlimited" data-cui-rpc="/plan/set" data-cui-rpc-signal="plan-echo"><span>Unlimited</span></label></form>
<p id="echo" data-cui-signal="plan-echo">single</p>`

// A data-cui-rpc radio keeps the choice the reader made. The dispatcher
// used to cancel the click, and a cancelled click puts a radio or a
// checkbox back, so the POST carried the new value while the page showed
// the old one. The choice is made on the input, on its label, with an
// arrow key, and inside a mounted widget root, whose own listener
// dispatches it.
func TestCheckableRPCKeepsTheChoice(t *testing.T) {
	for _, tc := range []struct {
		name   string
		widget bool
		act    []chromedp.Action[chromedp.Void]
	}{
		{name: "input", act: []chromedp.Action[chromedp.Void]{chromedp.Click(chromedp.ID(`plan--unlimited`))}},
		{name: "label", act: []chromedp.Action[chromedp.Void]{chromedp.Click(chromedp.CSS(`label[for="plan--unlimited"] span`))}},
		{name: "arrow key", act: []chromedp.Action[chromedp.Void]{chromedp.Focus(chromedp.ID(`plan--single`)), chromedp.KeyEvent(kb.ArrowRight)}},
		{name: "widget root", widget: true, act: []chromedp.Action[chromedp.Void]{
			chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('dlg')`, chromedp.EvalAsValue),
			chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-cui-widget="dlg"]')?.__fuiW`, chromedp.WithPollingTimeout(5*time.Second)),
			chromedp.Click(chromedp.ID(`plan--unlimited`)),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var recorded map[string]string
			hits := 0
			body, chrome := twoPlans, ""
			if tc.widget {
				body, chrome = "", twoPlans
			}
			srv := rpcControlServer(t, fmt.Sprintf(rpcControlPage, body), chrome, planSetHandler(t, &mu, &recorded, &hits))
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
			steps := append([]chromedp.Action[chromedp.Void]{chromedp.Navigate(srv.URL + "/"), chromedp.WaitVisible(chromedp.ID(`ready`))}, tc.act...)
			var got string
			steps = append(steps,
				chromedp.Poll[chromedp.Void](`document.getElementById('echo').textContent === 'unlimited'`, chromedp.WithPollingTimeout(5*time.Second)),
				chromedptest.EvalInto(`document.querySelector('input[name="plan"]:checked').value`, &got),
			)
			chromedptest.MustDo(t, ctx, steps...)
			if got != "unlimited" {
				t.Errorf("after the POST the checked radio is %q, want \"unlimited\"", got)
			}
			mu.Lock()
			defer mu.Unlock()
			if hits != 1 {
				t.Errorf("one choice sent %d requests, want 1", hits)
			}
		})
	}
}

// TestRefusedCheckableRPCGoesBack: the click is not cancelled, so nothing
// but the answer says whether the server took the choice. One it did not
// take goes back to the last one it did.
func TestRefusedCheckableRPCGoesBack(t *testing.T) {
	const box = `<input type="checkbox" id="b" name="on" data-cui-rpc="/plan/set">`
	const radios = `<input type="radio" id="a" name="p" value="a" checked data-cui-rpc="/plan/set"><input type="radio" id="b" name="p" value="b" data-cui-rpc="/plan/set"><input type="radio" id="c" name="p" value="c" data-cui-rpc="/plan/set">`
	for _, tc := range []struct {
		name, page string
		// answers are the server's, in order: a status, or 0 for a
		// connection dropped before one; noModule serves no rpc.js.
		answers  []int
		noModule bool
		clicks   []string
		want     string
	}{
		{name: "checkbox accepted", page: box, answers: []int{200}, clicks: []string{"b"}, want: "b"},
		{name: "checkbox accepted on then off", page: box, answers: []int{200, 200}, clicks: []string{"b", "b"}, want: ""},
		{name: "checkbox refused", page: box, answers: []int{403}, clicks: []string{"b"}, want: ""},
		{name: "checkbox refused in a form", page: `<form>` + box + `</form>`, answers: []int{422}, clicks: []string{"b"}, want: ""},
		{name: "checkbox off refused after on", page: box, answers: []int{200, 500}, clicks: []string{"b", "b"}, want: "b"},
		{name: "checkbox unanswered", page: box, answers: []int{0}, clicks: []string{"b"}, want: ""},
		{name: "checkbox without rpc.js", page: box, noModule: true, clicks: []string{"b"}, want: ""},
		{name: "radio refused", page: `<form>` + radios + `</form>`, answers: []int{422}, clicks: []string{"b"}, want: "a"},
		{name: "radio refused after another", page: radios, answers: []int{200, 500}, clicks: []string{"b", "c"}, want: "b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer, _ := answering(tc.answers)
			srv := rpcControlServer(t, fmt.Sprintf(rpcControlPage, tc.page), "", answer)
			if tc.noModule {
				withoutModule(srv, "rpc")
			}
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
			steps := []chromedp.Action[chromedp.Void]{chromedp.Navigate(srv.URL + "/"), chromedp.WaitVisible(chromedp.ID(`ready`))}
			for _, id := range tc.clicks {
				steps = append(steps, chromedp.Click(chromedp.ID(id)), chromedp.Sleep(700*time.Millisecond))
			}
			var got string
			steps = append(steps, chromedptest.EvalInto(`[...document.querySelectorAll(':checked')].map((c) => c.id).join()`, &got))
			chromedptest.MustDo(t, ctx, steps...)
			if got != tc.want {
				t.Errorf("checked after the last answer: %q, want %q", got, tc.want)
			}
		})
	}
}

// TestReplacedRadioRPCIsNotSent: two radios clicked while rpc.js loads
// are dispatched after the second click. The first one's request would
// carry the second's choice, and its refusal would put the group back
// under the choice the server took.
func TestReplacedRadioRPCIsNotSent(t *testing.T) {
	const radios = `<form><input type="radio" id="a" name="p" value="a" checked data-cui-rpc="/plan/set"><input type="radio" id="b" name="p" value="b" data-cui-rpc="/plan/set"><input type="radio" id="c" name="p" value="c" data-cui-rpc="/plan/set"></form>`
	answer, bodies := answering([]int{http.StatusNoContent})
	srv := rpcControlServer(t, fmt.Sprintf(rpcControlPage, radios), "", answer)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	var got string
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('b').click(); document.getElementById('c').click()`, chromedp.EvalAsValue),
		chromedp.Sleep(1200*time.Millisecond),
		chromedptest.EvalInto(`document.querySelector(':checked').id + ' kept=' + document.querySelector('[checked]')?.id`, &got),
	)
	if got != "c kept=c" {
		t.Errorf("after two quick choices the group shows %s, want c kept=c", got)
	}
	if n := len(bodies); n != 1 {
		t.Fatalf("two quick choices sent %d requests, want the last one only", n)
	}
	if body := <-bodies; body != `{"p":"c"}` {
		t.Errorf("sent %s, want c", body)
	}
}

// A tab opened before a deploy holds a boot.js without _rpcClick and can
// load this build's widgets.js. Its RPC buttons still send.
func TestWidgetRPCClickUnderAnOlderBoot(t *testing.T) {
	answer, bodies := answering([]int{http.StatusNoContent})
	srv := rpcControlServer(t, fmt.Sprintf(rpcControlPage, "")+`<script>delete window.__gofastr._rpcClick</script>`, `<button type="button" id="go" data-cui-rpc="/plan/set">Go</button>`, answer)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('dlg')`, chromedp.EvalAsValue),
		chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-cui-widget="dlg"]')?.__fuiW`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Click(chromedp.ID(`go`)),
		chromedp.Sleep(700*time.Millisecond),
	)
	if n := len(bodies); n != 1 {
		t.Errorf("the button sent %d requests, want 1", n)
	}
}

// answering answers each request with the next status, dropping the
// connection for a 0, and sends the request's body on bodies.
func answering(answers []int) (h http.HandlerFunc, bodies chan string) {
	bodies = make(chan string, 8)
	return func(w http.ResponseWriter, r *http.Request) {
		status := answers[min(len(bodies), len(answers)-1)] // a browser resends after a dropped connection
		body, _ := io.ReadAll(r.Body)
		bodies <- string(body)
		if status == 0 {
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(status)
	}, bodies
}

// withoutModule makes srv answer 404 for one runtime module.
func withoutModule(srv *httptest.Server, name string) {
	served := srv.Config.Handler
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/__gofastr/runtime/"+name+".js" {
			http.NotFound(w, r)
			return
		}
		served.ServeHTTP(w, r)
	})
}

// TestConfirmedCheckboxRPCAcceptedSendsTheChoice: the question puts the
// box back while it is open, and accepting it sent that old value.
func TestConfirmedCheckboxRPCAcceptedSendsTheChoice(t *testing.T) {
	for _, trigger := range []string{"click", "input"} {
		t.Run(trigger, func(t *testing.T) { acceptCheckbox(t, trigger) })
	}
}

func acceptCheckbox(t *testing.T, trigger string) {
	t.Helper()
	answer, bodies := answering([]int{http.StatusNoContent})
	srv := rpcControlServer(t, fmt.Sprintf(rpcControlPage, confirmTemplate+`<form><input type="checkbox" id="go" name="on" value="yes" data-cui-rpc="/plan/set" data-cui-confirm="Turn it on?" data-cui-rpc-trigger="`+trigger+`"></form>`), "", answer)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	var checked bool
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL),
		chromedp.Click(chromedp.ID(`go`)),
		chromedp.WaitVisible(chromedp.CSS(`body > dialog [data-cui-confirm-part="accept"]`)),
		chromedp.Click(chromedp.CSS(`body > dialog [data-cui-confirm-part="accept"]`)),
		chromedp.Sleep(700*time.Millisecond),
		chromedptest.EvalInto(`document.getElementById('go').checked`, &checked),
	)
	if !checked || len(bodies) != 1 {
		t.Fatalf("accepting left the box checked=%v after %d requests, want true after 1", checked, len(bodies))
	}
	if body := <-bodies; body != `{"on":"yes"}` {
		t.Errorf("accepting sent %s, want the box on", body)
	}
}

// A checkbox behind data-cui-confirm shows what was sent, so a declined
// question leaves it as it was and sends nothing.
func TestConfirmedCheckboxRPCDeclinedStaysPut(t *testing.T) {
	srv, hits, _ := busyRig(t, confirmTemplate+`<input type="checkbox" id="go" name="on" data-cui-rpc="/rpc" data-cui-confirm="Turn it on?">`)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	var checked bool
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL),
		chromedp.Click(chromedp.ID(`go`)),
		chromedp.Poll[chromedp.Void](`!!document.querySelector('body > dialog[open]')`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.KeyEvent(kb.Escape),
		chromedp.Poll[chromedp.Void](`!document.querySelector('body > dialog')`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(`document.getElementById('go').checked`, &checked),
	)
	if checked {
		t.Error("declining the question left the checkbox on")
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("a declined question sent %d requests, want 0", n)
	}
}

// TestSegmentedControl_RPCExplicitBodyWins pins the precedence contract:
// an explicit data-cui-rpc-body must still win over form serialization so
// existing callers that hand-craft a JSON body are not regressed. This test
// passes before AND after the fix, it is a regression guard for the
// precedence the fix must preserve.
func TestSegmentedControl_RPCExplicitBodyWins(t *testing.T) {
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var recorded map[string]string
	hits := 0

	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(js))
	})
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/plan/set", planSetHandler(t, &mu, &recorded, &hits))
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		// data-cui-rpc-body on the radio; the form also carries a plan field
		// whose value differs, so the assertion can tell which source won.
		fmt.Fprint(w, segmentedPage(true, ` data-cui-rpc-body='{"plan":"override"}'`, ""))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Click(chromedp.ID(`plan--unlimited`)),
		chromedp.Sleep(800*time.Millisecond),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if hits != 1 {
		t.Fatalf("plan RPC hit %d time(s), want 1", hits)
	}
	if recorded["plan"] != "override" {
		t.Errorf("plan=%q, want \"override\" — explicit data-cui-rpc-body must win over form serialization", recorded["plan"])
	}
}

// TestSegmentedControl_RPCNoFormDoesNotError pins requirement #3: a form
// control with NO enclosing form (node.form === null) and no explicit body
// keeps today's behaviour, the request fires with an empty body and the
// runtime must not throw serializing a null form. This passes before AND
// after the fix; it guards against the fix introducing a FormData(null) throw.
func TestSegmentedControl_RPCNoFormDoesNotError(t *testing.T) {
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var recorded map[string]string
	hits := 0

	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(js))
	})
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/plan/set", planSetHandler(t, &mu, &recorded, &hits))
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		// No <form> wrapper: node.form is null on every radio. A page-level
		// error recorder runs BEFORE the runtime so a FormData(null) throw is
		// observable, hit==1 alone would not distinguish "no body" from "threw
		// before fetch".
		fmt.Fprint(w, `<!doctype html><html><head><title>seg-noform</title></head><body>
<script>window.__pageErrors=[];window.addEventListener('error',function(e){window.__pageErrors.push(e.message||String(e));});</script>
<div class="fui-segmented" role="radiogroup" aria-label="Plan" data-count="2">
  <label class="fui-segmented__option" for="plan--single" data-position="0">
    <input type="radio" name="plan" value="single" class="fui-segmented__input" id="plan--single" data-cui-rpc="/plan/set" data-cui-rpc-method="POST" data-cui-rpc-signal="plan-echo" checked>
    <span>Single machine</span>
  </label>
  <label class="fui-segmented__option" for="plan--unlimited" data-position="1">
    <input type="radio" name="plan" value="unlimited" class="fui-segmented__input" id="plan--unlimited" data-cui-rpc="/plan/set" data-cui-rpc-method="POST" data-cui-rpc-signal="plan-echo">
    <span>Unlimited machines</span>
  </label>
</div>
<span id="echo" data-cui-signal="plan-echo" data-cui-signal-mode="text">single</span>
<span id="ready">ready</span>
<script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	var pageErrs []string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Click(chromedp.ID(`plan--unlimited`)),
		chromedp.Sleep(700*time.Millisecond),
		chromedptest.EvalInto(`window.__pageErrors`, &pageErrs),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if hits != 1 {
		t.Fatalf("plan RPC hit %d time(s), want 1 — a form control with no enclosing form must still dispatch (empty body), not error", hits)
	}
	if len(pageErrs) > 0 {
		t.Errorf("unexpected page error(s) dispatching a form-control RPC with no form: %v", pageErrs)
	}
	// No form → legacy empty body. The recorded map has no plan; that is
	// today's documented behaviour, NOT a regression.
	if plan, ok := recorded["plan"]; ok && plan != "" {
		t.Errorf("no-form control posted plan=%q unexpectedly; a control with no enclosing form must keep the legacy empty body", plan)
	}
}

// TestKiln_RPCFormControlCarriesValue covers the SIBLING dispatcher
// (_dispatchKiln) for the same class of bug: a data-kiln-tool form control
// inside a <form> must carry its value, not post ” (data-kiln-args). The
// kiln path only serializes a FORM node today, so a radio posts an empty
// JSON body. Explicit data-kiln-args still wins; this uses a bare control
// so the new form-serialization branch is the one under test.
func TestKiln_RPCFormControlCarriesValue(t *testing.T) {
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var recorded map[string]string
	hits := 0

	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(js))
	})
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/kiln/tool/set-plan", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var m map[string]string
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &m)
		}
		mu.Lock()
		hits++
		recorded = m
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{}`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		// kiln-app body class satisfies _dispatchKiln's gate so it runs.
		fmt.Fprint(w, `<!doctype html><html><head><title>kiln</title></head><body class="kiln-app">
<form id="picker">
  <div class="fui-segmented" role="radiogroup" aria-label="Plan" data-count="2">
    <label class="fui-segmented__option" for="plan--single" data-position="0">
      <input type="radio" name="plan" value="single" class="fui-segmented__input" id="plan--single" data-kiln-tool="set-plan" checked>
      <span>Single machine</span>
    </label>
    <label class="fui-segmented__option" for="plan--unlimited" data-position="1">
      <input type="radio" name="plan" value="unlimited" class="fui-segmented__input" id="plan--unlimited" data-kiln-tool="set-plan">
      <span>Unlimited machines</span>
    </label>
  </div>
</form>
<span id="ready">ready</span>
<script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Click(chromedp.ID(`plan--unlimited`)),
		chromedp.Sleep(700*time.Millisecond),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if hits != 1 {
		t.Fatalf("kiln tool hit %d time(s), want 1", hits)
	}
	if recorded["plan"] != "unlimited" {
		t.Errorf("kiln tool received plan=%q, want \"unlimited\" — a data-kiln-tool form control must serialize its form, not post '' (recorded=%v)", recorded["plan"], recorded)
	}
}
