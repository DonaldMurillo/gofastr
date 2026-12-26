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
	chromedptest.Parallel(t)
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
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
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
	chromedptest.Parallel(t)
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
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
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

// sent answers each request for /sent/<name> when the test calls its gate, with an
// address that names it and counts.
const sent = `
	const G = window.__gofastr, gate = {}, id = (it) => document.getElementById(it);
	const real = G.fetch;
	G.fetch = (url, how) => {
		const name = /sent\/(\w+)/.exec(url)?.[1];
		if (!name) return real.call(G, url, how);
		return new Promise((then) => (gate[name] ||= []).push(() => then(new Response(name, { headers: { 'Content-Type': 'text/html', 'X-Gofastr-Push-State': '?at=' + name + gate[name].length } }))));
	};
	const until = async (what) => {
		for (let i = 0; i < 400; i++) { if (what()) return; await new Promise((r) => setTimeout(r, 20)); }
		throw new Error('never: ' + what);
	};
	// Every step ends with a while for what must not happen.
	const rest = () => new Promise((r) => setTimeout(r, 150));
	const put = (beside, name, tag = 'button') => {
		const el = document.createElement(tag);
		el.setAttribute('data-cui-rpc', '/sent/' + name);
		el.setAttribute('data-cui-rpc-signal', name);
		id(beside).after(el);
		return el;
	};
	const press = async (beside, name) => { put(beside, name).click(); await until(() => gate[name]); };
	const answer = async (name, n = 0) => { await until(() => gate[name]?.[n]); gate[name][n](); await until(() => G.getSignal(name) === name); await rest(); };
	const open = async () => { id('to-a').click(); await until(() => id('a-sort')); };
	const shut = async () => { id('a-close').click(); await until(() => !id('a-sort') && location.pathname === '/list'); await rest(); };
	const widget = async (name, from) => { await until(() => G._widgetCatalog?.[name]); await G.openWidget(name, { btn: id(from) }); await until(() => id(name + '-action')); };
	// Back to the first of two contents of a pane, which takes a while to come.
	const loads = async () => {
		await open(); id('pg-slow').click(); await until(() => id('rec-a-page-slow'));
		id('pg-2').click(); await until(() => id('rec-a-page-2')); await rest();
		history.back(); await until(() => at() === '/rec/a?page=slow');
	};
	// The button of a pane whose answer opens a widget, and goes to dest. Without a
	// signal it is disabled meanwhile, which takes the focus from it.
	const opens = async (dest) => {
		await until(() => G._widgetCatalog?.nested);
		const button = put('a-sort', 'one');
		button.removeAttribute('data-cui-rpc-signal');
		button.setAttribute('data-cui-rpc-open', 'nested');
		if (dest) button.setAttribute('data-cui-rpc-navigate', dest);
		button.focus(); button.click();
		await until(() => gate.one && document.activeElement === document.body);
	};
	const at = () => location.pathname + location.search;`

// TestRPCAddressIsOfThePaneTheControlIsIn: an answer writes the address when it is
// that of the page or the pane its control is in, whatever happened meanwhile and
// whenever the request went out, and leaves that of another alone.
func TestRPCAddressIsOfThePaneTheControlIsIn(t *testing.T) {
	chromedptest.Parallel(t)
	site := ownedModalSite(t, "back", false, "")
	for name, tc := range map[string]struct{ run, want string }{
		"two controls of a pane": {`await open(); await press('a-sort', 'one'); await press('a-sort', 'two'); await answer('one'); const first = at(); await answer('two'); return first + ' ' + at();`,
			"/rec/a?at=one1 /rec/a?at=two1"},
		"two controls after a pane": {`await open(); await shut(); await press('to-a', 'one'); await press('to-a', 'two'); await answer('one'); const first = at(); await answer('two'); return first + ' ' + at();`,
			"/list?at=one1 /list?at=two1"},
		"a pane that came and went": {`await press('to-a', 'one'); await open(); await shut(); await answer('one'); return at();`,
			"/list?at=one1"},
		"a request of the page under a pane": {`const input = put('to-a', 'one', 'input'); await open(); G.dispatchRPC(input, 'input'); await answer('one'); return at();`,
			"/rec/a"},
		"a pane that is closing": {`const go = history.go; history.go = (n) => setTimeout(() => go.call(history, n), 400);
			await press('to-a', 'one'); await open(); id('a-close').click(); await answer('one'); const first = at(); await until(() => at() !== first); await rest(); return first + ' ' + at();`,
			"/rec/a /list"},
		"a Back that was declined": {`const go = history.go; history.go = (n) => setTimeout(() => go.call(history, n), 400);
			await open(); await press('a-sort', 'one'); const was = G._leaveGuard; G._leaveGuard = { ...was, ok: () => false }; history.back(); await until(() => at() === '/list'); G._leaveGuard = was;
			await answer('one'); const first = at(); await until(() => at() !== '/list').catch(() => 0); await rest(); return first + ' ' + at() + ' ' + !!id('a-sort');`,
			"/list /rec/a true"},
		"a link to a page": {`const go = history.go; history.go = (n) => setTimeout(() => go.call(history, n), 400);
			await press('to-a', 'one'); await open(); id('a-page').click(); await until(() => !id('a-sort')); await answer('one'); return at();`,
			"/rec/a"},
		"Back to what a pane had": {`await open(); id('pg-slow').click(); await until(() => id('rec-a-page-slow')); id('pg-2').click(); await until(() => id('rec-a-page-2')); await press('pg-2', 'one');
			history.back(); await until(() => at() === '/rec/a?page=slow'); await answer('one'); const first = at(); await until(() => id('rec-a-page-slow')); return first + ' ' + at();`,
			"/rec/a?page=slow /rec/a?page=slow"},
		"a pane with another content": {`await open(); await press('a-sort', 'one'); id('pg-2').click(); await until(() => id('rec-a-page-2')); await answer('one'); return at();`,
			"/rec/a?page=2"},
		"a pane after Back": {`await open(); id('pg-2').click(); await until(() => id('rec-a-page-2')); history.back(); await until(() => id('rec-a')); await press('a-sort', 'one'); await answer('one'); return at();`,
			"/rec/a?at=one1"},
		"a widget that a pane opened": {`await open(); await widget('nested', 'a-close'); await press('nested-action', 'one'); await answer('one'); return at();`,
			"/rec/a?at=one1"},
		"a widget that the page opened": {`await widget('unrelated', 'to-a'); await open(); await press('unrelated-action', 'one'); await answer('one'); return at();`,
			"/rec/a"},
		"a pane over the pane": {`await open(); await press('a-sort', 'one'); await press('a-sort', 'two'); id('a-to-rel').click(); await until(() => id('rel-r1')); await answer('one'); const first = at();
			history.back(); await until(() => !id('rel-r1')); await rest(); await answer('two'); return first + ' ' + at();`,
			"/rel/r1 /rec/a?at=two1"},
		"a widget that an answer opened in a pane": {`await open(); await opens(); gate.one[0](); await until(() => id('nested-action')); await press('nested-action', 'two'); await answer('two'); const first = at(); await shut(); return first + ' ' + at() + ' ' + !!id('nested-action');`,
			"/rec/a?at=two1 /list false"},
		"a widget that an answer opened as it closed the pane": {`await open(); await opens('/list'); gate.one[0](); await until(() => id('nested-action') && !id('a-sort')); await rest(); await press('nested-action', 'two'); await answer('two'); return at();`,
			"/list?at=two1"},
		"a widget that an answer opened as it renewed the pane": {`await open(); const old = id('a-sort'); await opens('/rec/a'); gate.one[0](); await until(() => id('nested-action') && id('a-sort') !== old); await rest(); return at() + ' ' + !!id('nested-action');`,
			"/rec/a?at=one1 true"},
		"a widget that an answer opened after the pane": {`await open(); await opens(); await shut(); gate.one[0](); await until(() => id('nested-action')); await press('nested-action', 'two'); await answer('two'); return at();`,
			"/list?at=two1"},
		"a widget that outlives its pane": {`await until(() => G._widgetCatalog?.nested); G._widgetCatalog.loose = { hidden: true, cfg: { name: 'loose', chromePath: '/chrome/loose' } };
			const load = G.fetch; G.fetch = (url, how) => String(url).includes('/chrome/loose') ? Promise.resolve(new Response('<div data-cui-widget="loose"><button id="loose-action">x</button></div>')) : load(url, how);
			await open(); await widget('loose', 'a-close'); await shut(); await press('loose-action', 'one'); await answer('one'); return at();`,
			"/list?at=one1"},
		// The pane has the address Back went to and not yet its content, and what
		// comes next drops the request for that, or the request fails.
		"a pane over one that loads": {`await open(); id('pg-slow').click(); await until(() => id('rec-a-page-slow')); const home = document.createElement('a'); home.href = '/rec/a'; id('pg-2').after(home); home.click(); await until(() => id('a-to-rel')); await rest();
			history.back(); await until(() => at() === '/rec/a?page=slow'); id('a-to-rel').click(); await until(() => id('rel-r1')); await rest(); history.back(); await until(() => id('rec-a-page-slow')); await press('pg-2', 'one'); await answer('one'); return at();`,
			"/rec/a?at=one1"},
		"a pane that stays as it was": {`await loads(); const kept = id('rec-a-page-2'), was = G._leaveGuard; G._leaveGuard = { ...was, ok: () => false }; document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true })); G._leaveGuard = was;
			await press('pg-2', 'one'); await answer('one'); const first = at(), over = document.createElement('a'); over.href = '/rel/r1'; id('pg-2').after(over);
			over.click(); await until(() => id('rel-r1')); await rest(); history.back(); await until(() => !id('rel-r1')); await new Promise((r) => setTimeout(r, 800)); return first + ' ' + (id('rec-a-page-2') === kept);`,
			"/rec/a?at=one1 true"},
		// As the leave guard does when the reader stays.
		"a pane with a link that was declined": {`await loads(); G._navEpoch++; await press('pg-2', 'one'); await answer('one'); return at();`,
			"/rec/a?at=one1"},
		"a pane that does not load": {`await open(); id('pg-2').click(); await until(() => id('rec-a-page-2')); const load = G.fetch; G.fetch = (url, how) => url === '/rec/a' ? Promise.reject(new TypeError('offline')) : load(url, how);
			let asked; G._navAsk = () => { asked = true; }; history.back(); await until(() => asked); await press('pg-2', 'one'); await answer('one'); return at();`,
			"/rec/a?at=one1"},
		"a write that the browser ignores": {`history.pushState({ second: 'the second' }, '', '/list'); await open(); const push = history.pushState; history.pushState = () => {}; await press('a-sort', 'one'); await answer('one'); history.pushState = push;
			const first = at(); await shut(); return first + ' ' + history.state.second + ' ' + at();`,
			"/rec/a the second /list"},
		"a page that does not load": {`const load = window.fetch; let fail; window.fetch = (url, how) => String(url.url || url).includes('/plain') ? new Promise((_, no) => { fail = no; }) : load.call(window, url, how);
			G.navigate('/plain'); await until(() => fail); await press('to-a', 'one'); await press('to-a', 'two'); await answer('one'); const first = at();
			fail(new TypeError('offline')); await until(() => location.pathname === '/list'); await rest(); await answer('two'); return first + ' ' + at();`,
			"/plain /list?at=two1"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
			var got string
			chromedptest.MustDo(t, ctx, chromedp.Navigate(site.URL+"/list"), chromedp.WaitVisible(chromedp.ID("ready")),
				chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadModule('rpc').then(async () => {`+sent+tc.run+`}).then((v) => { window.got = v; }, (e) => { window.got = String(e); })`),
				chromedp.Poll[chromedp.Void](`!!window.got`, chromedp.WithPollingTimeout(30*time.Second)), chromedptest.EvalInto(`window.got`, &got))
			if got != tc.want {
				t.Errorf("the address is %s, want %s", got, tc.want)
			}
		})
	}
}

// TestRPCInAnEmbedWritesNoAddress: an embed has no router, also when it loads the
// module for view transitions, and what an answer does there is all the same.
func TestRPCInAnEmbedWritesNoAddress(t *testing.T) {
	chromedptest.Parallel(t)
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
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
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
