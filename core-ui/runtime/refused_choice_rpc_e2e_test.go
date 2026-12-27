package runtime

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// choiceCase drives one page. script runs in it with these helpers:
//
//	$(id)          the element
//	sent(n)        wait until the server holds n requests
//	inOrder()      send each request once the one before has arrived, for
//	               a case whose requests leave together
//	answer(n, st)  answer request n with st (0 drops the connection, -422
//	               sends the status and holds the body back)
//	asked()        wait for the confirm dialog
//	reply(part)    press its accept or cancel button
//	see()          note the ids checked now
type choiceCase struct {
	name, page string
	// missing answers one runtime module with a 404, slow delays one.
	missing, slow string
	script        string
	// want is what see noted, and sent every body the server got.
	want, sent []string
}

const choiceHelpers = `
const $ = (id) => document.getElementById(id), seen = [];
const wait = (ms) => new Promise((r) => setTimeout(r, ms));
const until = async (f) => { for (let i = 0; i < 200 && !f(); i++) await wait(25); };
const sent = (n) => fetch('/sent?n=' + n);
const inOrder = () => {
  const send = window.fetch; let n = 0, last = Promise.resolve();
  window.fetch = (url, o) => {
    if (!String(url).includes('/act')) return send(url, o);
    const at = ++n, answered = last.then(() => send(url, o));
    last = last.then(() => sent(at));
    return answered;
  };
};
const answer = async (n, st) => { await fetch('/answer?n=' + n + '&st=' + st); await wait(250); };
const asked = () => until(() => document.querySelector('body > dialog[open]'));
const reply = async (part) => { document.querySelector('body > dialog [data-cui-confirm-part="' + part + '"]').click(); await wait(250); };
const see = () => seen.push([...document.querySelectorAll('input:checked')].map((c) => c.id).join('+'));
await until(() => window.__gofastr);`

const mostRequests = 8

// heldRequests keeps every POST to /act until the page says how to answer
// it, so a case picks the order.
type heldRequests struct {
	t       *testing.T
	turn    chan int
	bodies  chan string
	arrived [mostRequests + 1]chan struct{}
	answers [mostRequests + 1]chan int
}

func holdRequests(t *testing.T) *heldRequests {
	h := &heldRequests{t: t, turn: make(chan int, 1), bodies: make(chan string, mostRequests)}
	for i := range h.answers {
		h.arrived[i], h.answers[i] = make(chan struct{}), make(chan int, 1)
	}
	h.turn <- 1
	return h
}

func (h *heldRequests) act(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	n := <-h.turn
	h.turn <- n + 1
	if n >= mostRequests {
		panic(http.ErrAbortHandler)
	}
	h.bodies <- string(body)
	close(h.arrived[n])
	switch status := <-h.answers[n]; status {
	case 0:
		h.answers[n+1] <- 0 // the browser sends a dropped POST once more
		panic(http.ErrAbortHandler)
	case http.StatusFound:
		http.Redirect(w, r, "/elsewhere", status)
	default:
		w.WriteHeader(max(status, -status))
		if status < 0 {
			_ = http.NewResponseController(w).Flush()
			<-h.answers[n]
		}
	}
}

// param is the integer in r's query under key.
func (h *heldRequests) param(r *http.Request, key string) int {
	n, err := strconv.Atoi(r.URL.Query().Get(key))
	if err != nil {
		h.t.Errorf("%s: %v", r.URL, err)
	}
	return n
}

func (h *heldRequests) sent(_ http.ResponseWriter, r *http.Request) {
	n := h.param(r, "n")
	select {
	case <-h.arrived[n]:
	case <-time.After(10 * time.Second):
		h.t.Errorf("the page never sent request %d", n)
	}
}

func (h *heldRequests) answer(_ http.ResponseWriter, r *http.Request) {
	h.answers[h.param(r, "n")] <- h.param(r, "st")
}

// release answers what a failed case left waiting, so the server closes.
func (h *heldRequests) release() {
	for _, a := range h.answers {
		select {
		case a <- http.StatusNoContent:
		default:
		}
	}
}

func (h *heldRequests) all() []string {
	got := []string{}
	for len(h.bodies) > 0 {
		got = append(got, <-h.bodies)
	}
	return got
}

func (c choiceCase) serve(t *testing.T) (*httptest.Server, *heldRequests) {
	h := holdRequests(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, MustRuntimeJS())
	})
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/act", h.act)
	mux.HandleFunc("/act/", h.act)
	mux.HandleFunc("/sent", h.sent)
	mux.HandleFunc("/answer", h.answer)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><html><body>%s%s<span id="ready">ready</span><script src="/__gofastr/runtime.js"></script></body></html>`, confirmTemplate, c.page)
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/__gofastr/runtime/" + c.missing + ".js":
			http.NotFound(w, r)
			return
		case "/__gofastr/runtime/" + c.slow + ".js":
			time.Sleep(400 * time.Millisecond)
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(h.release)
	return srv, h
}

func (c choiceCase) run(t *testing.T) {
	srv, h := c.serve(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var seen []string
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedptest.EvalInto(`(async () => {`+choiceHelpers+c.script+`; return seen; })()`, &seen, chromedp.EvalAwaitPromise),
	)
	if !slices.Equal(seen, c.want) {
		t.Errorf("checked: %q, want %q", seen, c.want)
	}
	if sent := h.all(); c.sent != nil && !slices.Equal(sent, c.sent) {
		t.Errorf("sent %q, want %q", sent, c.sent)
	}
}

// choices are a radio group a (rendered checked), b and c, each carrying
// data-cui-rpc and attrs, b also carrying onB.
func choices(attrs, onB string) string {
	return `<input type="radio" id="a" name="p" value="a" checked data-cui-rpc="/act"` + attrs + `>
<input type="radio" id="b" name="p" value="b" data-cui-rpc="/act"` + attrs + onB + `>
<input type="radio" id="c" name="p" value="c" data-cui-rpc="/act"` + attrs + `>`
}

func inForm(controls string) string { return `<form id="f">` + controls + `</form>` }

// saved is a form whose Save posts all of controls.
func saved(controls, attrs string) string {
	return `<form id="f" data-cui-rpc="/act/save"` + attrs + `>` + controls + `<button id="save">Save</button></form>`
}

const (
	rpcBox   = `<input type="checkbox" id="x" name="x" data-cui-rpc="/act">`
	rpcBox2  = `<input type="checkbox" id="y" name="y" data-cui-rpc="/act">`
	plainD   = `<input type="radio" id="d" name="p" value="d">`
	plainE   = `<input type="radio" id="e" name="p" value="e">`
	reset    = ` data-cui-rpc-reset`
	askAttr  = ` data-cui-confirm="Sure?"`
	onSignal = ` data-cui-rpc-signal="s"`
	// unnamed boxes post on click, and no form sends them.
	unnamed  = `<input type="checkbox" id="v" data-cui-rpc="/act">`
	unnamed2 = `<input type="checkbox" id="w" data-cui-rpc="/act">`
	plainBox = `<input type="checkbox" id="n" name="n">`
	refresh  = `<button id="k" data-cui-rpc="/act/refresh"` + onSignal + `>Refresh</button>`
	onSaved  = `$('f').addEventListener('gofastr:formresult', (e) => seen.push('saved ' + e.detail.ok)); `
	onInput  = ` data-cui-rpc-trigger="input" data-cui-rpc-debounce-ms="10"`
	onGet    = ` data-cui-rpc-method="GET"`
)

// The click is not cancelled, so nothing but the answer says whether the
// server has the choice the page shows. One it did not take goes back.
func TestRefusedCheckableRPCGoesBack(t *testing.T) {
	chromedptest.Parallel(t)
	const island = `<div id="island">`
	swap := `$('island').innerHTML = $('island').innerHTML;`
	for _, tc := range []choiceCase{
		{name: "checkbox accepted", page: rpcBox, script: `$('x').click(); await answer(1, 200); see()`, want: []string{"x"}},
		{name: "checkbox refused", page: rpcBox, script: `$('x').click(); await answer(1, 403); see()`, want: []string{""}},
		{name: "checkbox refused in a form", page: inForm(rpcBox), script: `$('x').click(); await answer(1, 422); see()`, want: []string{""}},
		{name: "checkbox unanswered", page: rpcBox, script: `$('x').click(); await answer(1, 0); see()`, want: []string{""}},
		{name: "checkbox off refused after on", page: rpcBox,
			script: `$('x').click(); await answer(1, 200); $('x').click(); await answer(2, 500); see()`, want: []string{"x"}},
		{name: "checkbox refused twice", page: inForm(rpcBox),
			script: `$('x').click(); await sent(1); $('x').click(); await sent(2); $('f').addEventListener('change', () => seen.push('changed')); await answer(2, 429); see(); await answer(1, 422); see()`,
			want:   []string{"changed", "x", "changed", ""}},
		{name: "checkbox a script set before the first click", page: rpcBox,
			script: `$('x').checked = true; $('x').click(); await answer(1, 422); see()`, want: []string{"x"}},
		{name: "checkbox whose click an older boot cancelled", page: rpcBox,
			script: `$('x').addEventListener('click', (e) => { e.preventDefault(); e.stopPropagation(); window.__gofastr._rpc(e.target); });
$('x').click(); await answer(1, 422); see(); $('x').click(); await answer(2, 422); see()`, want: []string{"", ""}, sent: []string{"", ""}},
		{name: "checkbox off refused while on waits", page: inForm(rpcBox),
			script: `$('x').click(); await sent(1); $('x').click(); await sent(2); await answer(2, 429); see(); await answer(1, 200); see()`,
			want:   []string{"x", "x"}},
		{name: "checkbox a signal moved since", page: `<input type="checkbox" id="x" data-cui-rpc="/act" data-cui-signal="on" data-cui-signal-mode="attr" data-cui-signal-attr="checked">`,
			script: `$('x').click(); await answer(1, 200); window.__gofastr.setSignal('on', false); $('x').click(); await answer(2, 422); see()`,
			want:   []string{""}},
		{name: "radio refused", page: inForm(choices("", "")), script: `$('b').click(); await answer(1, 422); see()`, want: []string{"a"}},
		{name: "radio redirected", page: inForm(choices("", "")), script: `$('b').click(); await answer(1, 302); see()`, want: []string{"a"}},
		{name: "radio refused after another", page: choices("", ""),
			script: `$('b').click(); await answer(1, 200); $('c').click(); await answer(2, 500); see()`, want: []string{"b"}},
		{name: "radio refused after a newer choice", page: inForm(choices("", "")),
			script: `$('b').click(); await sent(1); $('c').click(); await sent(2); await answer(1, 422); see(); await answer(2, 422); see()`,
			want:   []string{"c", "a"}},
		{name: "radio refused while an older one waits", page: inForm(choices("", "")),
			script: `$('b').click(); await sent(1); $('c').click(); await sent(2); await answer(2, 422); see(); await answer(1, 200); see()`,
			want:   []string{"b", "b"}},
		{name: "radios accepted out of order", page: inForm(choices("", "")),
			script: `$('b').click(); await sent(1); $('c').click(); await sent(2); await answer(2, 200); await answer(1, 200); $('a').click(); await answer(3, 422); see()`,
			want:   []string{"c"}},
		{name: "radio refused after a newer one was accepted", page: inForm(choices("", "")),
			script: `$('b').click(); await sent(1); $('c').click(); await sent(2); await answer(2, 200); $('a').click(); await sent(3); await answer(3, 422); see()`,
			want:   []string{"c"}},
		{name: "radio refused beside another group", page: inForm(choices("", "") + `<input type="radio" id="q" name="q">`),
			script: `$('q').click(); $('b').click(); await answer(1, 422); see()`, want: []string{"a+q"}},
		{name: "radio refused beside a checkbox of the same name", page: inForm(choices("", "") + `<input type="checkbox" id="q" name="p">`),
			script: `$('q').click(); $('b').click(); await answer(1, 422); see()`, want: []string{"a+q"}},
		{name: "radio refused outside a form of the same name", page: choices("", "") + inForm(plainD),
			script: `$('d').click(); $('b').click(); await answer(1, 422); see()`, want: []string{"a+d"}},
		{name: "radio accepted outside a form of the same name",
			page:   choices("", "") + inForm(`<input type="radio" id="f1" name="p" checked><input type="radio" id="f2" name="p" data-cui-rpc="/act">`+plainD),
			script: `$('d').click(); $('b').click(); await answer(1, 200); $('f2').click(); await answer(2, 422); see()`, want: []string{"b+f1"}},
		{name: "radios of the same name in other forms",
			page: `<form id="g"><input type="radio" id="g1" name="p" checked><input type="radio" id="g2" name="p"></form>
<input type="radio" id="h1" name="p" checked><input type="radio" id="h2" name="p">` + inForm(choices("", "")),
			script: `$('g2').click(); $('h2').click(); $('b').click(); await answer(1, 422); see()`, want: []string{"g2+h2+a"}},
		{name: "radio refused after a choice that sends nothing", page: inForm(choices("", "") + plainD),
			script: `$('b').click(); await sent(1); $('d').click(); await answer(1, 422); see()`, want: []string{"d"}},
		{name: "island swapped before a refusal", page: island + choices("", "") + `</div>`,
			script: `$('b').click(); await sent(1); ` + swap + `$('c').click(); await sent(2); await answer(1, 422); see(); await answer(2, 200); see()`,
			want:   []string{"c", "c"}},
		{name: "island swapped before rpc.js arrives", page: island + choices("", "") + `</div>`, slow: "rpc",
			script: `$('b').click(); ` + swap + `await answer(1, 200); $('c').click(); await answer(2, 422); see()`, want: []string{"a"}},
		{name: "island swapped before an answer", page: island + choices("", "") + `</div>`,
			script: `$('b').click(); await sent(1); ` + swap + `await answer(1, 200); see(); $('c').click(); await answer(2, 422); see()`,
			want:   []string{"a", "a"}},
		{name: "checkboxes sharing a signal", page: strings.ReplaceAll(inForm(rpcBox+rpcBox2), `="/act"`, `="/act" data-cui-rpc-signal="s"`),
			script: `$('x').click(); await sent(1); $('y').click(); await sent(2); await wait(250); see(); await answer(2, 500); see()`,
			want:   []string{"x+y", ""}},
		{name: "radios sharing a signal", page: inForm(choices(` data-cui-rpc-signal="s"`, "")),
			script: `$('b').click(); await sent(1); $('c').click(); await sent(2); await answer(2, 422); see()`, want: []string{"b"}},
		{name: "another button on the signal", page: `<input type="checkbox" id="x" data-cui-rpc="/act" data-cui-rpc-signal="s"><button id="k" data-cui-rpc="/act/refresh" data-cui-rpc-signal="s">Refresh</button>`,
			script: `$('x').click(); await sent(1); $('k').click(); await sent(2); await answer(2, 500); see()`, want: []string{"x"}},
		{name: "radios without a name", page: strings.ReplaceAll(choices("", "")+plainD, ` name="p"`, ""),
			script: `$('d').click(); $('b').click(); await answer(1, 422); see()`, want: []string{"a+d"}},
		{name: "options swapped beside the refused one", page: inForm(`<input type="radio" id="a" name="p" checked data-cui-rpc="/act"><div id="island">` + plainD + `<input type="radio" id="c" name="p" data-cui-rpc="/act"></div>`),
			script: `$('c').click(); await answer(1, 200); $('island').innerHTML = '<input type="radio" id="c" name="p" checked data-cui-rpc="/act">'; $('a').click(); await answer(2, 422); see()`,
			want:   []string{"c"}},
		{name: "a newer choice beside swapped options", page: inForm(plainD + `<input type="radio" id="a" name="p" checked>` + island + `<input type="radio" id="b" name="p" data-cui-rpc="/act"></div>`),
			script: `$('b').click(); await sent(1); ` + swap + `$('d').click(); await answer(1, 422); see()`, want: []string{"d"}},
		{name: "refused before a newer one on its signal", page: inForm(choices(` data-cui-rpc-signal="s"`, "")),
			script: `$('b').click(); await answer(1, -422); $('c').click(); await answer(2, 422); see()`, want: []string{"a"}},
		{name: "input trigger keeps a refused choice", page: inForm(choices(onInput, "")),
			script: `$('b').click(); await sent(1); await answer(1, 422); see()`, want: []string{"b"}},
		{name: "a sibling posting the same form elsewhere", page: inForm(rpcBox + strings.Replace(rpcBox2, "/act", "/act/y", 1)),
			script: `$('x').click(); await sent(1); $('y').click(); await sent(2); await answer(1, 422); see(); await answer(2, 200); see()`,
			want:   []string{"y", "y"}},
		{name: "a sibling posting the same form there", page: inForm(rpcBox + rpcBox2),
			script: `$('x').click(); await sent(1); $('y').click(); await sent(2); await answer(1, 422); see(); await answer(2, 200); see()`,
			want:   []string{"x+y", "x+y"}},
		{name: "a sibling carrying a choice that sends nothing", page: inForm(choices("", "") + plainD + rpcBox),
			script: `$('d').click(); $('x').click(); await answer(1, 200); $('c').click(); await answer(2, 422); see()`, want: []string{"d+x"}},
		{name: "a sibling carrying a choice refused on its own", page: saved(choices("", "")+plainD+rpcBox, ""),
			script: `$('d').click(); $('save').click(); await answer(1, 200); $('c').click(); await sent(2); $('x').click(); await answer(2, 422); await answer(3, 200); $('b').click(); await answer(4, 422); see()`,
			want:   []string{"c+x"}},
		{name: "a sibling filtering by the same form", page: strings.ReplaceAll(inForm(rpcBox+rpcBox2), `="/act"`, `="/act"`+onGet),
			script: `$('x').click(); await sent(1); $('y').click(); await sent(2); await answer(1, 422); see(); await answer(2, 200); see()`,
			want:   []string{"x+y", "x+y"}},
		{name: "a sibling sending a body of its own", page: inForm(rpcBox + strings.Replace(rpcBox2, `="/act"`, `="/act" data-cui-rpc-body='{"y":1}'`, 1)),
			script: `$('x').click(); await sent(1); $('y').click(); await sent(2); await answer(1, 422); see(); await answer(2, 200); see()`,
			want:   []string{"y", "y"}},
		{name: "a save sent since, then another control", page: saved(rpcBox+rpcBox2, ""),
			script: `$('x').click(); await sent(1); $('save').click(); await sent(2); $('y').click(); await sent(3); await answer(3, 422); await answer(1, 422); see(); await answer(2, 200); see()`,
			want:   []string{"x", "x"}},
		{name: "a refused save", page: saved(choices("", ""), ""),
			script: `$('b').click(); await sent(1); $('save').click(); await sent(2); await answer(1, 422); see(); await answer(2, 422); see(); $('c').click(); await answer(3, 422); see()`,
			want:   []string{"b", "a", "a"}},
		{name: "two choices and the save that carried the last, all refused", page: saved(choices("", ""), ""),
			script: `$('b').click(); await sent(1); $('c').click(); await sent(2); $('save').click(); await sent(3); await answer(2, 422); await answer(1, 422); see(); await answer(3, 422); see()`,
			want:   []string{"c", "a"}},
		{name: "a choice undone after the save that carried it, all refused", page: saved(rpcBox, ""),
			script: `$('x').click(); await sent(1); $('save').click(); await sent(2); $('x').click(); await answer(1, 422); await answer(3, 422); see(); await answer(2, 422); see()`,
			want:   []string{"x", ""}},
		{name: "a save without the refused control's name", page: saved(`<input type="checkbox" id="x" data-cui-rpc="/act" data-cui-rpc-signal="s">`, ""),
			script: `$('x').click(); await sent(1); $('save').click(); await sent(2); await answer(1, 422); see(); await answer(2, 200)`, want: []string{""}},
		{name: "a save without the refused control, disabled", page: saved(rpcBox, ""),
			script: `$('x').click(); await sent(1); $('x').disabled = true; $('save').click(); await sent(2); await answer(1, 422); see(); await answer(2, 200)`,
			want:   []string{""}, sent: []string{`{"x":"on"}`, `{}`}},
		{name: "a plain form's save answered with a redirect", page: `<form id="f" data-cui-spa method="post" action="/act/save">` + rpcBox + `<input id="t" name="t"><button id="save">Save</button></form>`,
			script: `$('x').click(); await sent(1); $('save').click(); await sent(2); $('t').value = 'more'; await answer(1, 422); await answer(2, 302); see()`, want: []string{"x"}},
		{name: "a save sent before rpc.js arrives", page: saved(choices("", "")+plainD+plainE, ""), slow: "rpc",
			script: `$('d').click(); $('save').click(); $('e').click(); await answer(1, 200); $('c').click(); await answer(2, 422); see()`,
			want:   []string{"d"}, sent: []string{`{"p":"d"}`, `{"p":"c"}`}},
		{name: "a refused save leaves fields it alone sent", page: saved(`<input type="checkbox" id="x" name="x">`, ""),
			script: `$('x').click(); $('save').click(); await answer(1, 422); see()`, want: []string{"x"}},
		{name: "a refused save after one that carried the choice", page: saved(rpcBox, ""),
			script: `$('x').click(); await sent(1); $('save').click(); await sent(2); await answer(1, 422); await answer(2, 200); $('f').reset(); $('save').click(); await answer(3, 422); see()`,
			want:   []string{""}},
		{name: "a refused save after a choice that stayed", page: saved(rpcBox, ""),
			script: `$('f').addEventListener('change', (e) => e.isTrusted || seen.push('moved'));
$('x').click(); await sent(1); $('x').click(); await sent(2); await answer(1, 422); await answer(2, 422); see(); $('x').checked = true; $('save').click(); await answer(3, 422); see()`,
			want: []string{"", "x"}},
		{name: "a choice only a save sent", page: saved(choices("", "")+plainD, ""),
			script: `$('d').click(); $('save').click(); await answer(1, 200); $('c').click(); await answer(2, 422); see()`, want: []string{"d"}},
		{name: "a search sent since", page: `<form id="f" data-cui-rpc="/act/find"` + onGet + onInput + `>` + rpcBox + `</form>`,
			script: `$('x').click(); await sent(2); await answer(1, 422); see(); await answer(2, 200); see()`, want: []string{"", ""}},
		{name: "a save sent since carries the choice", page: saved(rpcBox, ""),
			script: `$('f').addEventListener('gofastr:formresult', (e) => seen.push('saved ' + e.detail.ok));
$('x').click(); await sent(1); $('save').click(); await sent(2); await answer(1, 422); see(); await answer(2, 200); see()`,
			want: []string{"x", "saved true", "x"}},
		{name: "a queued save carries the choice", page: saved(rpcBox, ""),
			script: `$('save').click(); await sent(1); $('x').click(); await sent(2); $('save').click(); await wait(100); await answer(2, 422); see(); await answer(1, 200); await sent(3); await answer(3, 200); see()`,
			want:   []string{"x", "x"}, sent: []string{`{}`, `{"x":"on"}`, `{"x":"on"}`}},
		{name: "a queued save with a body of its own", page: saved(rpcBox, ` data-cui-rpc-body='{"v":1}'`),
			script: `$('save').click(); await sent(1); $('x').click(); await sent(2); $('f').setAttribute('data-cui-rpc-body', '{"v":2}'); $('save').click(); await wait(100); await answer(2, 422); see(); await answer(1, 200); await answer(3, 200)`,
			want:   []string{""}, sent: []string{`{"v":1}`, `{"x":"on"}`, `{"v":2}`}},
		{name: "a queued save dropped since", page: saved(rpcBox, ""),
			script: `$('save').click(); await sent(1); $('x').click(); await sent(2); $('save').click(); await wait(100); await answer(2, 422); see(); $('x').click(); await sent(3); $('save').click(); await wait(100); await answer(3, 422); see(); await answer(1, 200)`,
			want:   []string{"x", ""}, sent: []string{`{}`, `{"x":"on"}`, `{}`}},
		{name: "a queued save dropped with its page", page: saved(rpcBox, ""),
			script: `$('save').click(); await sent(1); $('x').click(); await sent(2); $('save').click(); await wait(100); window.__gofastr._navShown++; await answer(1, 200); await answer(2, 422); see()`,
			want:   []string{""}, sent: []string{`{}`, `{"x":"on"}`}},
		{name: "a save that resets the form starts over", page: saved(choices("", ""), reset),
			script: `$('b').click(); await answer(1, 200); $('save').click(); await answer(2, 200); see(); $('c').click(); await answer(3, 422); see()`,
			want:   []string{"a", "a"}},
		{name: "a save that resets the form, then an older acceptance", page: saved(choices("", ""), reset),
			script: `$('b').click(); await sent(1); $('save').click(); await sent(2); await answer(2, 200); see(); await answer(1, 200); $('c').click(); await answer(3, 422); see()`,
			want:   []string{"a", "a"}},
		{name: "a refusal after a save that reset the form, an older request out", page: saved(choices("", ""), reset),
			script: `$('b').click(); await sent(1); $('save').click(); await sent(2); await answer(2, 200); $('c').click(); await answer(3, 422); see()`,
			want:   []string{"a"}},
		{name: "a save that resets the form, then an older refusal", page: saved(choices("", ""), reset),
			script: `$('b').click(); await sent(1); $('save').click(); await sent(2); await answer(2, 200); $('b').click(); await sent(3); await answer(1, 422); see(); await answer(3, 200); see()`,
			want:   []string{"b", "b"}},
		{name: "put back while a save that does not send it is out", page: saved(unnamed+unnamed2, reset),
			script: onSaved + `$('w').checked = true; $('v').click(); await sent(1); $('save').click(); await sent(2); await answer(1, 422); see(); await answer(2, 200); see()`,
			want:   []string{"w", "saved true", ""}},
		{name: "put back while a button's request is out", page: inForm(rpcBox + `<button type="button" id="k" data-cui-rpc="/act/publish">Publish</button>`),
			script: onSaved + `$('x').click(); await sent(1); $('k').click(); await sent(2); await answer(1, 422); await answer(2, 200); see()`,
			want:   []string{"saved true", ""}},
		{name: "put back while a queued save waits", page: saved(unnamed+plainBox, reset),
			script: `$('save').click(); await sent(1); $('v').click(); await sent(2); $('n').click(); $('save').click(); await wait(100); await answer(2, 422); see(); await answer(1, 200); await sent(3); await answer(3, 200); see()`,
			want:   []string{"n", ""}, sent: []string{`{}`, `{}`, `{"n":"on"}`}},
		{name: "put back while a save's body arrives", page: saved(unnamed+unnamed2, reset),
			script: onSaved + `$('w').checked = true; $('v').click(); await sent(1); $('save').click(); await sent(2); await answer(2, -200); await answer(1, 422); see(); await answer(2, 200); see()`,
			want:   []string{"saved true", "w", ""}},
		{name: "a save replaced on its signal", page: saved(rpcBox, onSignal) + refresh,
			script: `$('x').click(); await sent(1); $('save').click(); await sent(2); $('k').click(); await sent(3); await answer(1, 422); see()`,
			want:   []string{"x"}},
		{name: "bound to its own signal", page: inForm(`<input type="checkbox" id="x" name="x" data-cui-rpc="/act"` + onSignal + ` data-cui-signal="s" data-cui-signal-mode="attr" data-cui-signal-attr="checked">`),
			script: `$('x').click(); await answer(1, 422); see(); $('x').click(); await answer(2, 302); see()`,
			want:   []string{"", ""}},
		{name: "radios clicked around a save before rpc.js", page: saved(choices("", ""), ""), slow: "rpc",
			script: `inOrder(); $('b').click(); $('save').click(); $('c').click(); await sent(2); await answer(2, 422); see(); await answer(1, 422); see()`,
			want:   []string{"b", "a"}, sent: []string{`{"p":"b"}`, `{"p":"c"}`}},
		{name: "a checkbox clicked around a save before rpc.js", page: saved(rpcBox, ""), slow: "rpc",
			script: `inOrder(); $('x').click(); $('save').click(); $('x').click(); await sent(3); await answer(1, 422); await answer(3, 422); see(); await answer(2, 422); see()`,
			want:   []string{"x", ""}, sent: []string{`{}`, `{"x":"on"}`, `{}`}},
		{name: "radio disabled before a save, then refused", page: saved(choices("", ""), ""),
			script: `$('b').click(); await sent(1); $('b').disabled = true; $('save').click(); await answer(1, 422); see(); await answer(2, 204); see()`,
			want:   []string{"a", "a"}, sent: []string{`{"p":"b"}`, `{}`}},
		{name: "radio disabled before a save, then accepted", page: saved(choices("", ""), ""),
			script: `$('b').click(); await sent(1); $('b').disabled = true; $('save').click(); await answer(2, 204); await answer(1, 204); $('c').click(); await answer(3, 422); see()`,
			want:   []string{"b"}},
		{name: "input and change events follow", page: inForm(choices("", "")),
			script: `$('b').click(); for (const t of ['input', 'change']) $('f').addEventListener(t, (e) => seen.push(t + ' ' + e.target.id)); await answer(1, 422)`,
			want:   []string{"input a", "change a"}},
		{name: "no rpc.js", missing: "rpc",
			page:   inForm(choices("", "")) + `<form><input type="radio" id="g1" name="p" checked><input type="radio" id="g2" name="p"></form><input type="checkbox" id="x" data-cui-rpc="/act">`,
			script: `document.body.addEventListener('change', (e) => e.isTrusted || seen.push('changed ' + e.target.id)); $('g2').checked = true; $('b').click(); $('x').click(); await wait(600); see()`,
			want:   []string{"changed b", "changed x", "a+g2"}},
		{name: "no rpc.js, beside a checkbox of the same name and another group", missing: "rpc",
			page:   inForm(choices("", "") + `<input type="checkbox" id="q" name="p"><input type="radio" id="g1" name="g" checked><input type="radio" id="g2" name="g">`),
			script: `$('q').click(); $('g2').click(); $('b').click(); await wait(600); see()`, want: []string{"a+q+g2"}},
		{name: "no rpc.js, radios with an empty name", missing: "rpc",
			page:   inForm(`<input type="radio" id="u" name="" data-cui-rpc="/act"><input type="radio" id="v" name="">`),
			script: `$('v').click(); $('u').click(); await wait(600); see()`, want: []string{"v"}},
		{name: "no rpc.js, clicks since", missing: "rpc",
			page:   inForm(choices("", "")+plainD) + rpcBox + rpcBox2 + `<input type="radio" id="u" data-cui-rpc="/act">`,
			script: `$('b').click(); $('d').click(); $('x').checked = true; $('x').click(); $('y').click(); $('y').click(); $('u').click(); await wait(600); see()`,
			want:   []string{"d+x"}},
		{name: "no rpc.js, radios swapped in since", missing: "rpc",
			page:   `<div id="page">` + choices("", "") + `</div>`,
			script: "$('b').click(); $('page').innerHTML = `" + choices("", "") + plainD + "`; $('d').click(); await wait(600); see()",
			want:   []string{"d"}},
		{name: "no rpc.js, an unnamed radio rendered checked", missing: "rpc", page: `<input type="radio" id="u" data-cui-rpc="/act" checked>`,
			script: `$('u').click(); await wait(600); see()`, want: []string{"u"}},
		{name: "no rpc.js, then the browser's own submit", missing: "rpc",
			page: `<form id="f" method="post" action="/act" data-cui-spa>` + rpcBox + `<button id="save">Save</button></form>`,
			script: `$('f').addEventListener('submit', (e) => { if ($('f')._cuiNativeSubmit) { e.preventDefault(); seen.push('sent x ' + new FormData($('f')).get('x')); } });
$('x').click(); $('save').click(); await wait(600); see()`,
			want: []string{"sent x on", ""}},
		{name: "a button without rpc.js", missing: "rpc",
			page:   inForm(`<input type="radio" id="a" name="p" checked><input type="radio" id="b" name="p"><button type="button" id="k" name="p" data-cui-rpc="/act">Check</button>`),
			script: `$('b').click(); $('f').addEventListener('change', see); $('k').click(); await wait(600); see()`, want: []string{"b"}},
	} {
		t.Run(tc.name, tc.run)
	}
}

// A checkbox or radio behind data-cui-confirm sends its new value once the
// question is accepted. A declined question, or one that cannot be asked,
// sends nothing and puts the choice back. A second click while the first
// one's question loads is not a second answer.
func TestConfirmedCheckableRPC(t *testing.T) {
	chromedptest.Parallel(t)
	askBox := `<input type="checkbox" id="x" name="x" data-cui-rpc="/act"` + askAttr
	for _, tc := range []choiceCase{
		{name: "checkbox accepted", page: inForm(askBox + `>`),
			script: `$('x').click(); await asked(); await reply('accept'); await answer(1, 204); see()`, want: []string{"x"}, sent: []string{`{"x":"on"}`}},
		{name: "radio accepted, then refused", page: inForm(choices("", askAttr)),
			script: `$('b').click(); await asked(); await reply('accept'); await answer(1, 422); see()`, want: []string{"a"}, sent: []string{`{"p":"b"}`}},
		{name: "checkbox accepted on input", page: inForm(askBox + onInput + `>`),
			script: `$('x').click(); await asked(); await reply('accept'); await answer(1, 204); see()`, want: []string{"x"}, sent: []string{`{"x":"on"}`}},
		{name: "checkbox declined", page: inForm(askBox + `>`),
			script: `$('x').click(); await asked(); await reply('cancel'); see()`, want: []string{""}, sent: []string{}},
		{name: "checkbox declined on input", page: inForm(askBox + onInput + `>`),
			script: `$('x').click(); await asked(); await reply('cancel'); see()`, want: []string{"x"}, sent: []string{}},
		{name: "checkbox clicked twice", page: inForm(askBox + `>`), slow: "confirm",
			script: `$('x').click(); await wait(100); $('x').click(); await asked(); see(); await reply('accept'); await answer(1, 204); see()`,
			want:   []string{"x", "x"}, sent: []string{`{"x":"on"}`}},
		{name: "declined after a save carried it", page: saved(askBox+`>`, ""), slow: "confirm",
			script: `$('f').addEventListener('gofastr:formresult', (e) => seen.push('saved ' + e.detail.ok));
$('x').click(); await wait(100); $('save').click(); await asked(); await reply('cancel'); see(); await answer(1, 200); see()`,
			want: []string{"x", "saved true", "x"}, sent: []string{`{"x":"on"}`}},
		{name: "declined while a button's request is out", page: inForm(askBox + `><button type="button" id="k" data-cui-rpc="/act/publish">Publish</button>`), slow: "confirm",
			script: onSaved + `$('x').click(); await wait(100); $('k').click(); await sent(1); await asked(); await reply('cancel'); see(); await answer(1, 200)`,
			want:   []string{"", "saved true"}},
		{name: "radio accepted", page: inForm(choices("", askAttr)),
			script: `$('b').click(); await asked(); await reply('accept'); await answer(1, 204); see()`, want: []string{"b"}, sent: []string{`{"p":"b"}`}},
		{name: "radio declined", page: inForm(choices("", askAttr)),
			script: `$('b').click(); await asked(); await reply('cancel'); see()`, want: []string{"a"}, sent: []string{}},
		{name: "radio clicked twice", page: inForm(choices("", askAttr)), slow: "confirm",
			script: `$('b').click(); await wait(100); $('b').click(); await asked(); see(); await reply('accept'); await answer(1, 204); see()`,
			want:   []string{"b", "b"}, sent: []string{`{"p":"b"}`}},
		{name: "two radios that both ask", page: inForm(choices(askAttr, "")), slow: "confirm",
			script: `$('b').click(); await wait(100); $('c').click(); await asked(); see(); await reply('accept'); await answer(1, 204); see()`,
			want:   []string{"b", "b"}, sent: []string{`{"p":"b"}`}},
		{name: "declined after another radio was sent", page: inForm(choices("", askAttr)), slow: "confirm",
			script: `$('b').click(); await wait(100); $('c').click(); await asked(); await sent(1); await reply('cancel'); see(); await answer(1, 204); see()`,
			want:   []string{"c", "c"}, sent: []string{`{"p":"c"}`}},
		{name: "accepted after another radio was sent", page: inForm(choices("", askAttr)), slow: "confirm",
			script: `$('f').addEventListener('change', (e) => e.isTrusted || seen.push('moved ' + e.target.id));
$('b').click(); await wait(100); $('c').click(); await asked(); await sent(1); await reply('accept'); await sent(2); see(); await answer(1, 204); await answer(2, 422); see()`,
			want: []string{"moved b", "b", "moved c", "c"}, sent: []string{`{"p":"c"}`, `{"p":"b"}`}},
		{name: "refused after an accepted question", page: inForm(choices("", askAttr)), slow: "confirm",
			script: `$('b').click(); await wait(100); $('c').click(); await asked(); await answer(1, 204); await reply('accept'); await answer(2, 204); $('a').click(); await answer(3, 422); see()`,
			want:   []string{"b"}},
		{name: "a button without confirm.js", page: `<button id="k" data-cui-rpc="/act"` + askAttr + `>Go</button>`, missing: "confirm",
			script: `console.warn = (m) => seen.push(m); $('k').click(); await wait(600)`, want: []string{"[gofastr] RPC module unavailable"}, sent: []string{}},
		{name: "no confirm.js", page: inForm(choices("", "") + askBox + `>`), missing: "confirm",
			script: `$('b').click(); await answer(1, 204); $('c').setAttribute('data-cui-confirm', 'Sure?'); $('c').click(); $('x').click(); await wait(600); see()`,
			want:   []string{"b"}, sent: []string{`{"p":"b"}`}},
	} {
		t.Run(tc.name, tc.run)
	}
}

// Clicks, saves and answers in random orders end on what the server last
// accepted: the newest accepted request that carries the control, or the
// rendered choice. The save is a PUT, which is never held back, so the
// order requests leave in is the order they were made in.
func TestCheckableRPCInAnyOrder(t *testing.T) {
	chromedptest.Parallel(t)
	choiceCase{page: `<div id="page"></div>`, script: `
const NS = window.__gofastr, out = [], turn = async () => { for (let i = 0; i < 9; i++) await new Promise((r) => { const c = new MessageChannel(); c.port1.onmessage = r; c.port2.postMessage(0); }); };
for (const m of ['rpc', 'confirm', 'formerrors']) await NS.loadModule(m);
let seed = 7, question, sentSoFar;
const rnd = (n) => { seed = (seed * 1103515245 + 12345) & 0x7fffffff; return (seed >> 8) % n; };
NS.fetch = (url, o) => new Promise((done, drop) => out.push({ n: ++sentSoFar, url, body: JSON.parse(o.body), done, drop }));
NS.ask = () => new Promise((done) => { question = done; });
const radio = (id, more) => '<input type="radio" id="' + id + '" name="p" value="' + id + '" data-cui-rpc="/act" ' + more + '>';
for (let trial = 0; trial < 400 && !seen.length; trial++) {
  $('page').innerHTML = '<form id="f" data-cui-rpc="/act/save" data-cui-rpc-method="PUT">' + radio('a', 'checked') + radio('b', trial % 2 ? 'data-cui-confirm="Sure?"' : '') + radio('c', '') +
    '<input type="checkbox" id="x" name="x" data-cui-rpc="/act"><input type="checkbox" id="y" name="y" data-cui-rpc="/act/y"></form>';
  const log = [], accepted = [];
  sentSoFar = 0;
  const answered = async () => {
    if (question) { const yes = !!rnd(2), q = question; question = null; log.push(yes ? 'yes' : 'no'); q(yes); return turn(); }
    const [r] = out.splice(rnd(out.length), 1), ok = rnd(5) < 2;
    log.push('request ' + r.n + (ok ? ' accepted' : ' refused'));
    if (ok) accepted.push(r);
    rnd(4) || ok ? r.done(new Response('{}', { status: ok ? 200 : 422 })) : r.drop(new TypeError('dropped'));
    await turn();
  };
  const one = () => $('f').querySelectorAll('[type=radio]:checked').length === 1 || seen.push('not one radio checked after ' + log.join(', '));
  for (let i = 4 + rnd(9); i > 0; i--) {
    const k = rnd(10);
    if (k > 6) { if (question || out.length) await answered(); }
    else if (k > 5) { log.push('save'); $('f').requestSubmit(); }
    else if (!question) { log.push('abcxxy'[k]); $('abcxxy'[k]).click(); }
    await turn(); one();
  }
  while (question || out.length) { await answered(); one(); }
  const last = (path) => accepted.filter((r) => r.url === path || r.url === '/act/save').sort((r, s) => s.n - r.n)[0]?.body;
  const want = [(last('/act') || { p: 'a' }).p, last('/act')?.x ? 'x' : '', last('/act/y')?.y ? 'y' : ''].filter(Boolean).join('+');
  const got = [...$('f').querySelectorAll('input:checked')].map((c) => c.id).join('+');
  if (got !== want) seen.push('shows ' + got + ', the server has ' + want + ' after ' + log.join(', '));
}`}.run(t)
}
