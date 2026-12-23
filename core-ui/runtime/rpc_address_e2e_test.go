package runtime

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// TestRPCAddressFollowsWhatThePageShows: the address of an RPC's answer names
// what that answer shows, so it is written when the whole answer is here, and the
// reader hears when the browser did not write it. It is there when the signal is
// set, for code that reads both. Past its limit Chrome ignores a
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
		"written":        {``, "go", "two /?at=two ?at=two"},
		"ignored":        {`history.pushState = () => {}`, "go", "two / Could not change the address: a reload shows an earlier state."},
		"refused":        {`history.pushState = () => { throw new DOMException('too many', 'SecurityError'); }`, "go", "two / Could not change the address: a reload shows an earlier state."},
		"half an answer": {``, "cut", "Request failed (?) — Network error: please try again / Cut off."},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
			var got string
			const shows = `[document.getElementById('is').textContent, location.pathname + location.search, ...(window.__set ? [window.__set] : []), ...[...document.querySelectorAll('[data-hui-toast-id]')].map((el) => el.querySelector('[data-hui-toast-title]')?.textContent ?? el.textContent)].join(' ')`
			if err := chromedp.Do(ctx,
				chromedp.Navigate(url+"/"),
				chromedp.WaitVisible(chromedp.ID(tc.press)),
				chromedp.Evaluate[chromedp.Void](tc.first+`; window.__shows = () => `+shows+`;
					const set = window.__gofastr.setSignal;
					window.__gofastr.setSignal = (name, value) => { if (name === 'is') window.__set ??= location.search; return set.call(window.__gofastr, name, value); }`),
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

// held answers /held in the page, with its head at once or when gate.head is
// called, and the end of its body when gate.end is.
const held = `
	window.gate = {};
	const real = window.__gofastr.fetch;
	const answer = () => new Response(new ReadableStream({ start: (body) => {
		gate.end = () => { body.enqueue(new TextEncoder().encode('done')); body.close(); };
	} }), { headers: { 'Content-Type': 'text/html', 'X-Gofastr-Push-State': '?at=held' } });
	window.__gofastr.fetch = (url, how) => !String(url).includes('/held') ? real.call(window.__gofastr, url, how)
		: window.late ? new Promise((then) => { gate.head = () => then(answer()); }) : Promise.resolve(answer());
	window.press = (beside) => {
		const button = document.createElement('button');
		button.setAttribute('data-cui-rpc', '/held');
		document.getElementById(beside).after(button);
		return window.__gofastr.loadModule('rpc').then(() => button.click());
	};`

// TestRPCAddressStaysWithTheReader: an answer that ends when the reader is on the
// way to another page, or has opened or closed a pane, leaves the address to what
// they see then.
func TestRPCAddressStaysWithTheReader(t *testing.T) {
	site := startInterceptStackServer(t)
	const escape = `document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))`
	const leave = `window.__gofastr.navigate('/slow-page')`
	back := `window.__gofastr.invalidate('/list'); history.back()`
	site.pageDelay.Store(800)
	for name, tc := range map[string]struct{ beside, first, act, until, want string }{
		"on the page":                   {"to-a", ``, ``, `true`, "/list?at=held"},
		"in the pane":                   {"a-sort", ``, ``, `true`, "/rec/a?at=held"},
		"a page that loads":             {"to-a", ``, leave, `location.pathname === '/slow-page'`, "/slow-page"},
		"a page that loads, a late one": {"to-a", `window.late = true;`, leave, `location.pathname === '/slow-page'`, "/slow-page"},
		"back to a page that loads":     {"plain-screen", ``, back, `location.pathname === '/list'`, "/list"},
		"a closed pane":                 {"a-sort", ``, escape, `!document.getElementById('a-sort')`, "/list"},
		"a closed pane, a late one":     {"a-sort", `window.late = true;`, escape, `!document.getElementById('a-sort')`, "/list"},
		"an open pane":                  {"to-a", ``, `document.getElementById('to-a').click()`, `!!document.getElementById('a-sort')`, "/rec/a"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
			chromedptest.MustDo(t, ctx, chromedp.Navigate(site.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID("ready")))
			switch tc.beside {
			case "a-sort":
				stackStep(t, ctx, 0)
			case "plain-screen":
				chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/plain')`))
			}
			wait := func(js string) chromedp.Action[chromedp.Void] {
				return chromedp.Poll[chromedp.Void](js, chromedp.WithPollingTimeout(10*time.Second))
			}
			var got string
			chromedptest.MustDo(t, ctx, wait(`!!document.getElementById('`+tc.beside+`')`),
				chromedp.Evaluate[chromedp.Void](held+tc.first+`press('`+tc.beside+`')`), wait(`!!(gate.end || gate.head)`),
				chromedp.Evaluate[chromedp.Void](tc.act), wait(tc.until),
				chromedp.Evaluate[chromedp.Void](`gate.head?.()`), wait(`!!gate.end`), chromedp.Evaluate[chromedp.Void](`gate.end()`),
				wait(`!document.querySelector('[aria-busy]')`), chromedp.Sleep(300*time.Millisecond),
				chromedptest.EvalInto(`location.pathname + location.search`, &got))
			if got != tc.want {
				t.Errorf("the address is %s, want %s", got, tc.want)
			}
		})
	}
}

// TestRPCInAnEmbedWritesNoAddress: an embed has no router, also when it loads the
// module for view transitions, and what an answer does there is all the same.
func TestRPCInAnEmbedWritesNoAddress(t *testing.T) {
	embedJS, err := EmbedJS()
	if err != nil {
		t.Fatal(err)
	}
	for name, mark := range map[string]string{"plain": ``, "with a transition": ` data-cui-vt="row"`} {
		t.Run(name, func(t *testing.T) {
			mux := http.NewServeMux()
			handleRuntimeModules(t, mux)
			mux.HandleFunc("/embed.js", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/javascript")
				fmt.Fprint(w, embedJS)
			})
			mux.HandleFunc("/api/two", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-Gofastr-Push-State", "/?at=two")
				fmt.Fprint(w, "two")
			})
			mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				fmt.Fprint(w, `<!doctype html><html><head><title>embed</title></head><body><p`+mark+`>Row</p>
<p id="is" data-cui-signal="is">one</p><button id="go" data-cui-rpc="/api/two" data-cui-rpc-signal="is" data-cui-rpc-error-toast="Failed.">Go</button>
`+toastStackHTML()+`<script src="/embed.js"></script></body></html>`)
			})
			srv := httptest.NewServer(mux)
			defer srv.Close()
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
			var got string
			chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("go")))
			if mark != "" && !interceptWait(ctx, `!!window.__gofastr.loadedModules?.transition`) {
				t.Fatal("the transition module does not load")
			}
			chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`history.pushState = () => { window.wrote = true; }`), chromedp.Click(chromedp.ID("go")),
				chromedp.Poll[chromedp.Void](`document.getElementById('is').textContent !== 'one'`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Sleep(400*time.Millisecond),
				chromedptest.EvalInto(`[document.getElementById('is').textContent, !!window.wrote, ...[...document.querySelectorAll('[data-hui-toast-id]')].map((el) => el.textContent)].join(' ')`, &got))
			if got != "two false" {
				t.Errorf("the embed shows %q, want %q", got, "two false")
			}
		})
	}
}
