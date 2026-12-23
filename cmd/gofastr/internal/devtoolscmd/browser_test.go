package devtoolscmd

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/debugger"
	"github.com/chromedp/cdproto/extensions"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/battery/log"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/live"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/DonaldMurillo/gofastr/internal/devstate"
)

type homeScreen struct{}

func (homeScreen) Render() render.HTML {
	return render.Join(
		island.NewIsland("orders", staticText("no orders")).WithPush().Render(),
		render.HTML(`<div data-cui-poll="1h" data-cui-poll-src="/stats"></div>
<output data-cui-signal="note"></output>
<p data-cui-comp="long-one" id="an-element-with-an-id-as-long-as-the-kit-gives-the-filters-of-a-toolbar"></p>
<a id="next" href="/next">Next</a>`),
	)
}

type nextScreen struct{}

func (nextScreen) Render() render.HTML { return render.HTML(`<h1>Next page</h1>`) }

// liveScreen follows a channel and takes no push of its own, so its tabs
// share one stream.
type liveScreen struct {
	component.ContextOnly
	news *live.Region
}

func (s liveScreen) RenderCtx(ctx context.Context) render.HTML {
	return s.news.Render(ctx, live.Params{})
}

// publishScreen tells the channel's readers that it changed.
type publishScreen struct {
	component.ContextOnly
	news *live.Channel
}

func (s publishScreen) RenderCtx(ctx context.Context) render.HTML {
	if err := s.news.Notify(ctx, live.Params{}); err != nil {
		return render.Text(err.Error())
	}
	return render.HTML(`<h1>Published</h1>`)
}

type staticText string

func (s staticText) Render() render.HTML { return render.Text(string(s)) }

var _ component.Component = homeScreen{}

// devApp serves a two-page app as gofastr dev runs one.
func devApp(t *testing.T) (*framework.App, *uihost.UIHost, *devstate.Recorder, string) {
	t.Helper()
	record, err := devstate.NewRecorder(t.TempDir(), "127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(record.Close)
	t.Setenv("GOFASTR_ENV", "development")
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_DEV_MCP", "")
	t.Setenv("GOFASTR_DEV_MCP_EXPOSE", "")
	t.Setenv(devstate.DirEnv, record.Dir())
	site := app.NewApp("devtools-test")
	site.Register("/", homeScreen{}, nil)
	site.Register("/next", nextScreen{}, nil)
	fw := framework.NewApp()
	news := fw.Live().Channel("news", func(context.Context, live.Params) (live.Audience, error) { return "all", nil })
	site.Register("/live", liveScreen{news: fw.Live().Region("news", func(context.Context, live.Params) (render.HTML, error) {
		return render.HTML(`<p>` + time.Now().Format(time.RFC3339Nano) + `</p>`), nil
	}, news)}, nil)
	site.Register("/publish", publishScreen{news: news}, nil)
	host := uihost.New(site)
	fw.RegisterPlugin(log.New(log.Config{Sinks: []log.Sink{log.NewRingSink(1)}, Console: log.ConsoleOff}))
	fw.Use(auth.CSRF(auth.WithCSRFSecret([]byte("devtools-test-key-of-32-bytes-ok"))))
	fw.Mount(host)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- fw.Serve(ln) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = fw.Shutdown(ctx)
		<-served
	})
	return fw, host, record, "http://" + ln.Addr().String()
}

func eval[T any](t *testing.T, ctx context.Context, expr string, opts ...chromedp.EvaluateOption) (out T) {
	t.Helper()
	chromedptest.MustDof(t, ctx, expr, chromedptest.EvalInto(expr, &out, opts...))
	return out
}

func waitFor(t *testing.T, ctx context.Context, what, expr string) {
	t.Helper()
	if err := chromedptest.Poll(ctx, expr, 30*time.Second); err != nil {
		t.Fatalf("%s: %v\npanel: %s", what, err, eval[string](t, ctx, `document.body.innerText`))
	}
}

// pristine names what the recorder still changes in the page, or "".
const pristine = `(() => {
	const native = (f) => /\[native code\]/.test(Function.prototype.toString.call(f));
	return [
		window.__gofastrDevtools === undefined || 'the recorder is still there',
		window.__setSignal === __gofastr.setSignal || 'setSignal is still wrapped',
		native(Object.getOwnPropertyDescriptor(MessageEvent.prototype, 'data').get) || 'MessageEvent.data is still wrapped',
		!document.querySelector('[popover]') || 'the highlight is still drawn',
		!window.__listening.size || 'it still listens for ' + [...window.__listening],
	].filter((r) => r !== true).join('; ');
})()`

// recorderPage opens a page of the test app and returns page.js to run in it.
func recorderPage(t *testing.T) (ctx context.Context, source string) {
	t.Helper()
	body, err := scripts.ReadFile("extension/page.js")
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, url := devApp(t)
	ctx = chromedptest.Context(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(url))
	if err := chromedptest.Poll(ctx, `!!window.__gofastr?._signals`, 30*time.Second); err != nil {
		t.Fatal(err)
	}
	return ctx, string(body)
}

// shown sets a signal to value and gives what the panel would show for it,
// what JSON.stringify makes of it cut to the same length, the reads of a leaf
// and the characters given to JSON.stringify.
const shown = `(value) => {
	const stringify = JSON.stringify;
	let written = 0;
	JSON.stringify = (v, ...rest) => { written += typeof v === 'string' ? v.length : 0; return stringify(v, ...rest); };
	window.reads = 0;
	__gofastr.setSignal('shown', value);
	const Text = __gofastrDevtools.pull().signals.find((s) => s.name === 'shown').value;
	const Reads = window.reads;
	JSON.stringify = stringify;
	let Want;
	try { Want = String(stringify(value)); } catch { Want = '[object]'; }
	return { Text, Want: Want.length > 2000 ? Want.slice(0, 2000) + '…' : Want, Reads, Written: written };
}`

func TestRecorderReadsNoMoreThanItShows(t *testing.T) {
	ctx, source := recorderPage(t)
	eval[any](t, ctx, `(`+source+`)(), window.shown = `+shown+`,
		window.leaf = () => ({ get x() { window.reads++; return 1; } }),
		window.many = (n, make) => Array.from({ length: n }, (_, i) => make(i)),
		window.List = class extends Array { constructor(items) { super(); window.reads += 1e6; for (const i of items) this.push(i); } }, 0`)
	for _, value := range []string{
		`many(50000, leaf)`,
		`Object.fromEntries(many(50000, (i) => ['k' + i, leaf()]))`,
		`many(16, leaf).reduce((v) => ({ a: v, b: v }), leaf())`,
		`['x'.repeat(5e6), ...many(50000, leaf)]`,
		`many(2000, (i) => 'x'.repeat(2000))`,
		`({ ['x'.repeat(5e6)]: leaf() })`,
		`(() => { const a = many(3000, () => 0); return a.fill(a); })()`,
		`(() => { const a = {}; for (let i = 0; i < 3000; i++) a['k' + i] = a; return a; })()`,
		`({ body: 'x'.repeat(1990), list: (() => { const l = new List([1, 2, 3]); window.reads = 0; return l; })() })`,
		`many(400, () => ({ a: undefined, b() {}, c: Symbol('c') }))`,
		`({ a: [1, 'b"\\\n', undefined, , NaN, -0], c: { d: true, e: undefined, 'f g': null }, h: [], i: {} })`,
		`[new Date(0), new Map([[1, 2]]), new String('s'), new Number(3), new Boolean(false), { toJSON: (k) => 'at ' + k }, Object.create({ inherited: 1 })]`,
		`'a string'`, `'"'.repeat(3000)`, `() => 1`, `undefined`, `null`, `0`,
		`({ toJSON() { const a = [0, { toJSON() { a.push(9); return 1; } }]; return a; } })`,
		`(String.prototype.toJSON = Number.prototype.toJSON = () => 'wrong', { a: 'x', n: 1 })`,
	} {
		got := eval[struct {
			Text, Want     string
			Reads, Written int
		}](t, ctx, `shown(`+value+`)`)
		if got.Text != got.Want {
			t.Errorf("%s is shown as %.80q, want %.80q", value, got.Text, got.Want)
		}
		if got.Reads > 5000 || got.Written > 15000 {
			t.Errorf("%s: read %d parts and wrote %d characters", value, got.Reads, got.Written)
		}
	}
	for value, want := range map[string]string{
		`[3n, document.createElement('h1'), document]`: `["3n","<h1>","#document"]`,
		`Object.defineProperties({}, Object.fromEntries(many(50000, (i) => ['k' + i, { enumerable: true, get() { window.reads++; } }])))`: `{…`,
	} {
		got := eval[struct {
			Text  string
			Reads int
		}](t, ctx, `shown(`+value+`)`)
		if got.Text != want || got.Reads > 25000 {
			t.Errorf("%s is shown as %.80q after %d reads, want %q", value, got.Text, got.Reads, want)
		}
	}
}

// A developer may have DevTools pause on caught exceptions.
func TestLongValuesDoNotPauseTheDebugger(t *testing.T) {
	ctx, source := recorderPage(t)
	paused := make(chan string, 100)
	pauses := chromedp.Events(ctx, debugger.Paused)
	go func() {
		for e, err := range pauses {
			if err != nil {
				return
			}
			paused <- e.CallFrames[0].FunctionName
			if _, err := chromedp.Call(ctx, debugger.Resume, debugger.ResumeParams{}); err != nil {
				return
			}
		}
	}()
	eval[any](t, ctx, `(`+source+`)()`)
	if _, err := chromedp.Call(ctx, debugger.Enable, debugger.EnableParams{}); err != nil {
		t.Fatal(err)
	}
	if _, err := chromedp.Call(ctx, debugger.SetPauseOnExceptions, debugger.SetPauseOnExceptionsParams{State: debugger.SetPauseOnExceptionsStateAll}); err != nil {
		t.Fatal(err)
	}
	eval[any](t, ctx, `try { throw new Error('seen'); } catch {}`)
	if len(paused) != 1 {
		t.Fatal("the debugger does not pause, so this test proves nothing")
	}
	<-paused
	eval[any](t, ctx, `__gofastr.setSignal('long', Array(3000).fill('x')), __gofastr.setSignal('wide', { a: { b: 'x'.repeat(5000) } }), __gofastrDevtools.pull(), 0`)
	if n := len(paused); n != 0 {
		t.Errorf("reading long values paused the debugger %d times, first in %s", n, <-paused)
	}
}

// Tabs of one viewer share a stream that one of them holds.
func TestEveryTabRecordsThePushes(t *testing.T) {
	ctx, source := recorderPage(t)
	url := eval[string](t, ctx, `location.origin`)
	first, closeFirst := chromedp.NewContext(ctx)
	t.Cleanup(closeFirst)
	second, closeSecond := chromedp.NewContext(ctx)
	t.Cleanup(closeSecond)
	tabs := []context.Context{first, second}
	for _, tab := range tabs {
		chromedptest.MustDo(t, tab, chromedp.Navigate(url+"/live"))
		waitFor(t, tab, "the open, shared stream", `!!window.__gofastr?.sseStatus?.connected && !!__gofastr.loadedModules['sse-tabs']`)
		eval[any](t, tab, `(`+source+`)(), window.pushes = [], 0`)
	}
	chromedptest.MustDo(t, ctx, chromedp.Navigate(url+"/publish"))
	const kept = `window.pushes.push(...__gofastrDevtools.pull().events.filter((e) => e.kind.startsWith('push')).map((e) => e.kind + ' ' + e.detail))`
	var shown [2][]string
	for i, tab := range tabs {
		waitFor(t, tab, fmt.Sprintf("the push in tab %d", i+1), kept+`, pushes.length > 0`)
	}
	time.Sleep(500 * time.Millisecond) // the page may publish more than once
	for i, tab := range tabs {
		shown[i] = eval[[]string](t, tab, kept+`, pushes`)
		if n := len(slices.Compact(slices.Sorted(slices.Values(shown[i])))); n != len(shown[i]) || !strings.HasPrefix(shown[i][0], `push: live {"b":[{"k":"news"`) {
			t.Errorf("tab %d recorded %d of %d different pushes: %q", i+1, len(shown[i]), n, shown[i])
		}
	}
	const odd = `((app, shared) => {
		const read = (target, data) => { let got; target.onmessage = (e) => { got = e.data; }; target.dispatchEvent(new MessageEvent('message', { data })); return got === data; };
		const frame = (type, data) => ({ t: 'frame', type, data });
		const kept = [read(app, frame('live', 'the app\'s')), read(shared, frame('island', '{}')), read(shared, frame('live', { toString: 1, valueOf: 1 })), read(shared, null)];
		const { BroadcastChannel } = window;
		delete window.BroadcastChannel;
		kept.push(read(app, 'without the class'));
		window.BroadcastChannel = BroadcastChannel;
		return kept.join() + ' ' + __gofastrDevtools.pull().events.map((e) => e.kind + ' ' + e.detail).join();
	})(new BroadcastChannel('an-app'), new BroadcastChannel('gofastr-sse /test'))`
	if got := eval[string](t, second, odd); got != "true,true,true,true,true " {
		t.Errorf("messages that are no pushes: read and recorded as %q", got)
	}
	if !slices.Equal(shown[0], shown[1]) {
		t.Errorf("the tabs recorded different pushes: %q and %q", shown[0], shown[1])
	}
}

func TestRecorderLeavesThePageAsItFoundIt(t *testing.T) {
	ctx, source := recorderPage(t)
	for _, end := range []string{`__gofastrDevtools.stop()`, `window.__idle.fn()`} {
		eval[any](t, ctx, `(() => {
			window.__setSignal = __gofastr.setSignal;
			const { setTimeout: set, clearTimeout: clear } = window, idle = new Set();
			window.setTimeout = (fn, ms, ...rest) => { const id = set(fn, ms, ...rest); if (ms > 60000) { window.__idle = { fn }; idle.add(id); } return id; };
			window.clearTimeout = (id) => { idle.delete(id); clear(id); };
			const listening = window.__listening = new Set(), { addEventListener: on, removeEventListener: off } = window;
			window.addEventListener = (type, ...rest) => { listening.add(type); on.call(window, type, ...rest); };
			window.removeEventListener = (type, ...rest) => { listening.delete(type); off.call(window, type, ...rest); };
			(`+source+`)();
			window.__armed = idle.size;
			__gofastrDevtools.pull();
			__gofastrDevtools.highlight(__gofastrDevtools.pull().regions[0].id);
			window.__timers = idle.size;
			Object.assign(window, { setTimeout: set, clearTimeout: clear, addEventListener: on });
		})()`)
		if n := eval[int](t, ctx, `window.__armed * 10 + window.__timers`); n != 11 {
			t.Errorf("idle timers before a pull and after two: %02d, want one each time", n)
		}
		if eval[string](t, ctx, pristine) == "" {
			t.Fatal("the recorder changed nothing, so its undoing proves nothing")
		}
		if left := eval[string](t, ctx, end+`, `+pristine); left != "" {
			t.Errorf("after %s: %s", end, left)
		}
		eval[any](t, ctx, `delete window.addEventListener, delete window.removeEventListener`)
	}

	const lit = `!!document.querySelector('[popover]')`
	light := `__gofastrDevtools.highlight(__gofastrDevtools.pull().regions.find((r) => r.name === 'long-one').id)`
	eval[any](t, ctx, `(`+source+`)(), `+light)
	if !eval[bool](t, ctx, lit) {
		t.Fatal("nothing is highlighted")
	}
	const follows = `(() => {
		const sheet = new CSSStyleSheet();
		sheet.replaceSync('[popover] { transition: all 1s }');
		document.adoptedStyleSheets.push(sheet);
		const el = document.querySelector('[data-cui-comp=long-one]'), box = document.querySelector('[popover]');
		const at = (e) => { const r = e.getBoundingClientRect(); return [r.left, r.top, r.width, r.height].map(Math.round).join(' '); };
		el.style.cssText = 'display: block; margin: 40px 0 0 30px; width: 123px; height: 45px';
		__gofastrDevtools.pull();
		const moved = at(el) === at(box) || at(box) + ', want ' + at(el);
		el.style.display = 'none';
		__gofastrDevtools.pull();
		const hidden = getComputedStyle(box).visibility === 'hidden' || 'drawn for a hidden element';
		el.style.display = 'block';
		__gofastrDevtools.pull();
		const back = getComputedStyle(box).visibility === 'visible' || 'gone for an element shown again';
		return [moved, hidden, back].filter((r) => r !== true).join('; ');
	})()`
	if wrong := eval[string](t, ctx, follows); wrong != "" {
		t.Errorf("the highlight does not follow its element: %s", wrong)
	}
	if err := chromedptest.Poll(ctx, `!document.querySelector('[popover]')`, 10*time.Second); err != nil {
		t.Error("the highlight outlasts a panel that has gone")
	}
	eval[any](t, ctx, light)
	if eval[bool](t, ctx, `document.querySelector('[data-cui-comp=long-one]').remove(), __gofastrDevtools.pull(), `+lit) {
		t.Error("the highlight outlasts its element")
	}
}

// devTools is a Chrome of its own: an extension does not run in the
// isolated contexts chromedptest shares one Chrome between.
type devTools struct {
	browser, page, front, panel context.Context
	thrown                      chan string
}

func openDevTools(t *testing.T, dir, url string) *devTools {
	t.Helper()
	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.ExecPath(chromedptest.BrowserPath(t)),
		chromedp.NoSandbox,
		chromedp.Flag("disable-extensions", false),
		chromedp.Flag("enable-unsafe-extension-debugging", true),
		chromedp.Flag("auto-open-devtools-for-tabs", true),
		chromedp.WindowSize(1600, 900),
		chromedp.WSURLReadTimeout(90*time.Second), chromedp.StartTimeout(90*time.Second),
	)
	alloc, stop := chromedp.NewExecAllocator(context.Background(), opts...)
	t.Cleanup(stop)
	alloc, cancel := context.WithTimeout(alloc, 4*time.Minute)
	t.Cleanup(cancel)
	d := &devTools{thrown: make(chan string, 100)}
	var closeBrowser context.CancelFunc
	d.browser, closeBrowser = chromedp.NewContext(alloc)
	t.Cleanup(closeBrowser)
	if err := chromedptest.StartWithin(d.browser, 90*time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := cdp.Call(d.browser, chromedp.FromContext(d.browser).Browser, extensions.LoadUnpacked, extensions.LoadUnpackedParams{Path: dir}); err != nil {
		t.Fatalf("load the extension: %v", err)
	}
	var closePage context.CancelFunc
	d.page, closePage = chromedp.NewContext(d.browser)
	t.Cleanup(closePage)
	chromedptest.MustDo(t, d.page, chromedp.Navigate(url))
	d.panel = d.openPanel(t, url)
	return d
}

func (d *devTools) attach(t *testing.T, what string, is func(*target.Info) bool, opts ...chromedp.ContextOption) context.Context {
	t.Helper()
	var infos []*target.Info
	for range 300 {
		var err error
		if infos, err = chromedp.Targets(d.browser); err != nil {
			t.Fatal(err)
		}
		if i := slices.IndexFunc(infos, is); i >= 0 {
			ctx, cancel := chromedp.NewContext(d.browser, append(opts, chromedp.WithTargetID(infos[i].TargetID))...)
			t.Cleanup(cancel)
			chromedptest.MustDof(t, ctx, "attach to "+what)
			return ctx
		}
		time.Sleep(100 * time.Millisecond)
	}
	for _, i := range infos {
		t.Logf("target %s %q %s", i.Type, i.Title, i.URL)
	}
	t.Fatalf("no %s", what)
	return nil
}

func (d *devTools) openPanel(t *testing.T, url string) context.Context {
	t.Helper()
	// The browser's first tab has a DevTools window too, from before the
	// extension was loaded.
	d.front = d.attach(t, "DevTools window of the app", func(i *target.Info) bool {
		return strings.HasPrefix(i.URL, "devtools://") && strings.Contains(i.Title, strings.TrimPrefix(url, "http://"))
	})
	eval[any](t, d.front, `(async () => {
		const { InspectorView } = await import('./ui/legacy/legacy.js');
		const view = window.__view = InspectorView.InspectorView.instance();
		for (;;) {
			const id = view.tabbedPane.tabIds().find((id) => /GoFastr/.test(id));
			if (id) return void await view.showPanel(id);
			await new Promise((done) => setTimeout(done, 100));
		}
	})()`, chromedp.EvalAwaitPromise)
	return d.attach(t, "GoFastr panel", func(i *target.Info) bool { return strings.HasSuffix(i.URL, "/panel.html") },
		chromedp.WithListener(func(ev any) {
			if e, ok := ev.(*runtime.EventExceptionThrown); ok {
				select {
				case d.thrown <- exceptionText(e.ExceptionDetails):
				default:
				}
			}
		}))
}

func exceptionText(e *runtime.ExceptionDetails) string {
	if e.Exception != nil && e.Exception.Description != "" {
		return e.Exception.Description
	}
	return e.Text
}

// checkDockedColumns shows each table at the docked panel's width and looks for every column in its first row.
func checkDockedColumns(t *testing.T, panel context.Context, tables ...string) {
	t.Helper()
	for _, table := range tables {
		waitFor(t, panel, "a row of the "+table+" table", `!!document.querySelector('[data-table=`+table+`] tbody tr')`)
		lost := eval[string](t, panel, `(() => {
			const table = document.querySelector('[data-table=`+table+`]');
			for (const v of document.querySelectorAll('[data-view]')) v.hidden = !v.contains(table);
			return [...table.querySelectorAll('tbody tr:first-child [data-field]')].filter((f) => !f.closest('td, th').checkVisibility()).map((f) => f.dataset.field).join();
		})()`)
		if lost != "" {
			t.Errorf("a docked panel leaves out %s of the %s table", lost, table)
		}
	}
}

// rows is a panel expression: some row of table holds every one of texts.
func rows(table string, texts ...string) string {
	return fmt.Sprintf(`!document.querySelector('[data-table=%[1]s]').hidden && [...document.querySelectorAll('[data-table=%[1]s] tbody tr')]
		.some((row) => %[2]s.every((text) => row.textContent.includes(text)))`, table, jsStrings(texts))
}

func jsStrings(texts []string) string {
	quoted := make([]string, len(texts))
	for i, s := range texts {
		quoted[i] = fmt.Sprintf("%q", s)
	}
	return "[" + strings.Join(quoted, ",") + "]"
}

func TestPanelInDevTools(t *testing.T) {
	dir := t.TempDir()
	if err := write(dir); err != nil {
		t.Fatal(err)
	}
	fw, host, record, url := devApp(t)
	d := openDevTools(t, dir, url)
	tab := func(name string) { eval[any](t, d.panel, `document.querySelector('nav a[href="#`+name+`"]').click()`) }

	waitFor(t, d.panel, "the island", rows("regions", "island", "orders", "takes server pushes"))
	waitFor(t, d.panel, "the poll", rows("regions", "poll", "/stats", "every 1h"))
	if w := eval[float64](t, d.panel, `[...document.querySelectorAll('[data-table=regions] [data-field=name]')].find((n) => n.textContent === 'long-one').closest('td, th').getBoundingClientRect().width`); w < 150 {
		t.Errorf("a long element name leaves %v pixels for the component's name", w)
	}
	waitFor(t, d.panel, "the path", `document.getElementById('page-path').textContent === '/'`)
	waitFor(t, d.panel, "the open stream", `document.getElementById('page-stream').textContent === 'open'`)

	const hostile = `<img src=x id=injected>`
	eval[any](t, d.page, fmt.Sprintf(`__gofastr.setSignal('note', %q)`, hostile))
	tab("signals")
	waitFor(t, d.panel, "the signal", rows("signals", "note", hostile, "page", "1 element"))
	tab("events")
	waitFor(t, d.panel, "the signal event", rows("events", "signal", hostile))
	eval[any](t, d.page, `__gofastr.setSignal('odd', new Proxy({}, { get() { throw new Error('unreadable'); } }))`)
	waitFor(t, d.panel, "a value that cannot be read", rows("signals", "odd", "[object]", "page"))
	if eval[bool](t, d.panel, `!!document.getElementById('injected')`) {
		t.Error("SECURITY: [markup-injection] the panel parsed a signal's value as HTML")
	}

	session := eval[string](t, d.page, `new URL(document.querySelector('meta[name=gofastr-sse]').content, location).searchParams.get('session')`)
	host.PushUpdate("orders", "<b>one order</b>", session)
	waitFor(t, d.panel, "the push", rows("events", "push: island", "one order"))
	waitFor(t, d.page, "the pushed update in the page", `document.querySelector('[data-island=orders] b')?.textContent === 'one order'`)

	checkDockedColumns(t, d.panel, "regions", "signals")
	tab("requests")
	eval[any](t, d.page, `document.getElementById('next').click()`)
	waitFor(t, d.panel, "the navigation request", rows("requests", "navigation", "GET /next", "200"))
	checkDockedColumns(t, d.panel, "requests")
	tab("events")
	waitFor(t, d.panel, "the navigation event", rows("events", "gofastr:navigate", "/next"))

	tab("server")
	waitFor(t, d.panel, "the screen of this page", `document.getElementById('server-screen').textContent.includes('nextScreen')`)
	waitFor(t, d.panel, "its source", `/browser_test\.go:\d+/.test(document.getElementById('server-source').textContent)`)
	waitFor(t, d.panel, "the app's pages", rows("pages", "/next", "nextScreen"))
	checkDockedColumns(t, d.panel, "pages")
	const build = `document.getElementById('server-build').textContent`
	before := eval[string](t, d.panel, build)
	record.Phase(devstate.Building, "")
	record.Started(1)
	eval[any](t, d.page, `location.reload()`)
	waitFor(t, d.panel, "the build after a reload of the same page", fmt.Sprintf(`%s !== %q && %[1]s.includes('build')`, build, before))
	before = eval[string](t, d.panel, build)
	record.Phase(devstate.Building, "")
	record.Started(1)
	eval[any](t, d.page, `(() => {
		const { fetch } = __gofastr;
		__gofastr.fetch = (url, ...rest) => { window.__asked = url === location.origin + '/mcp' && rest[0].redirect === 'error'; return fetch(url, ...rest); };
		window.__gofastrLiveReload = { build: 'swapped' };
	})()`)
	waitFor(t, d.panel, "the build after a hot swap", fmt.Sprintf(`%s !== %q && %[1]s.includes('build')`, build, before))
	if !eval[bool](t, d.page, `window.__asked`) {
		t.Error("the panel's calls follow a <base> of the page or a redirect to another server")
	}
	if eval[bool](t, d.panel, rows("requests", "/mcp")) {
		t.Error("the Requests tab lists the panel's own calls")
	}

	tab("logs")
	waitFor(t, d.panel, "a line from before the tab was open", rows("logs", "INFO", "http.access GET /next 200"))
	waitFor(t, d.panel, "the live badge", `document.getElementById('logs-state').textContent === 'live'`)
	const calls = `[...document.querySelectorAll('[data-table=logs] tbody tr')].filter((r) => r.textContent.includes('/mcp')).length`
	served := eval[int](t, d.panel, calls)
	fw.Logger().Info("booked", "time", time.Now().Add(time.Hour))
	waitFor(t, d.panel, "a line with a time of its own", rows("logs", "INFO", "booked"))
	eval[any](t, d.panel, `(() => { const line = [...document.querySelectorAll('[data-table=logs] tbody tr')].find((r) => r.textContent.includes('booked')); getSelection().selectAllChildren(line.querySelector('[data-field=line]')); })()`)
	for _, order := range []string{"first", "second"} {
		fw.Logger().Error("order failed", "order", order, "reason", hostile)
		waitFor(t, d.panel, "the "+order+" new line", rows("logs", "ERROR", "order failed order="+order, `<img src=x id=injected>`))
	}
	if n := eval[int](t, d.panel, `[...document.querySelectorAll('[data-table=logs] tbody tr')].filter((r) => r.textContent.includes('order=first')).length`); n != 1 {
		t.Errorf("the first line is listed %d times, want once", n)
	}
	if got := eval[string](t, d.panel, `String(getSelection())`); !strings.Contains(got, "booked") {
		t.Errorf("the selected line is %q after new ones arrived", got)
	}
	if eval[bool](t, d.panel, `!!document.getElementById('injected')`) {
		t.Error("SECURITY: [markup-injection] the panel parsed a log line as HTML")
	}
	if n := eval[int](t, d.panel, calls); n != served {
		t.Errorf("%d calls to /mcp joined the log while the Logs tab read it", n-served)
	}
	eval[any](t, d.front, `(async () => { window.__gofastrTab = __view.tabbedPane.selectedTabId; await __view.showPanel('elements'); })()`, chromedp.EvalAwaitPromise)
	time.Sleep(500 * time.Millisecond)
	fw.Logger().Info("logged out of view")
	time.Sleep(2500 * time.Millisecond)
	if eval[bool](t, d.panel, rows("logs", "logged out of view")) {
		t.Error("the panel went on asking for log lines behind another DevTools tab")
	}
	eval[any](t, d.front, `(async () => { await __view.showPanel(__gofastrTab); })()`, chromedp.EvalAwaitPromise)
	waitFor(t, d.panel, "the line logged out of view", rows("logs", "logged out of view"))

	eval[any](t, d.page, `(() => {
		const { answer } = __gofastrDevtools;
		window.__old = [{ time: '2100-01-01T00:00:00Z', level: 'INFO', msg: 'ahead' }, { time: 'tomorrow', level: 'INFO', msg: 'no date' }];
		__gofastrDevtools.answer = (id) => {
			const a = answer(id), got = a?.text && JSON.parse(a.text);
			if (!got?.entries) return a;
			if (window.__refuse) return { refused: true };
			return { text: JSON.stringify({ ...got, entries: [...got.entries, ...window.__old.splice(0)] }) };
		};
	})()`)
	waitFor(t, d.panel, "a line without a date from an older server", rows("logs", "tomorrow", "no date"))
	fw.Logger().Info("after the odd times")
	waitFor(t, d.panel, "the line after them", rows("logs", "after the odd times"))

	eval[any](t, d.page, `window.__refuse = true`)
	waitFor(t, d.panel, "the refusal, with a way to ask again", `document.getElementById('logs-absent').checkVisibility() && document.getElementById('ask-logs').checkVisibility()`)
	eval[any](t, d.page, `window.__refuse = false, window.__gofastrLiveReload = { build: 'with a log' }`)
	waitFor(t, d.panel, "the log of the next build", `document.getElementById('logs-present').checkVisibility()`)

	eval[any](t, d.page, `history.back()`)
	tab("page")
	waitFor(t, d.panel, "the island again", rows("regions", "orders"))
	const inspect = `[...document.querySelectorAll('[data-table=regions] tbody tr')].find((r) => r.textContent.includes('orders')).querySelector('button')`
	eval[any](t, d.panel, inspect+`.focus()`)
	waitFor(t, d.page, "the highlight over the island", `(() => {
		const box = document.querySelector('[popover]')?.getBoundingClientRect(), el = document.querySelector('[data-island=orders]').getBoundingClientRect();
		return !!box && box.top === el.top && box.width === el.width && el.width > 0;
	})()`)
	eval[any](t, d.panel, `document.activeElement.blur()`)
	waitFor(t, d.page, "the highlight's end without the focus", `!document.querySelector('[popover]')`)

	if got := eval[string](t, d.panel, inspect+`.ariaLabel`); got != "Inspect orders" {
		t.Errorf("the button of the orders row is called %q", got)
	}
	const hover = inspect + `.dispatchEvent(new PointerEvent('pointerover', { bubbles: true }))`
	eval[any](t, d.panel, hover)
	waitFor(t, d.page, "the highlight under the pointer", `!!document.querySelector('[popover]')`)
	eval[any](t, d.panel, `document.documentElement.dispatchEvent(new PointerEvent('pointerleave'))`)
	waitFor(t, d.page, "the highlight's end without the pointer", `!document.querySelector('[popover]')`)
	for _, visit := range []string{"first", "second"} {
		eval[any](t, d.panel, hover)
		waitFor(t, d.page, "the highlight of the "+visit+" visit", `!!document.querySelector('[popover]')`)
		eval[any](t, d.front, `(async () => { await __view.showPanel('elements'); })()`, chromedp.EvalAwaitPromise)
		waitFor(t, d.page, "its end behind another DevTools tab", `!document.querySelector('[popover]')`)
		eval[any](t, d.front, `(async () => { await __view.showPanel(__gofastrTab); })()`, chromedp.EvalAwaitPromise)
	}

	eval[any](t, d.panel, inspect+`.focus()`)
	waitFor(t, d.page, "the highlight again", `!!document.querySelector('[popover]')`)
	eval[any](t, d.panel, inspect+`.click()`)
	waitFor(t, d.front, "the switch to the Elements panel", `__view.tabbedPane.selectedTabId === 'elements'`)
	waitFor(t, d.page, "the highlight's end after Inspect", `!document.querySelector('[popover]')`)

	chromedptest.MustDo(t, d.page, chromedp.Navigate(strings.Replace(url, "127.0.0.1", "localhost", 1)))
	waitFor(t, d.panel, "a request to what is now another origin", rows("requests", "navigation", "GET "+url+"/next"))
	waitFor(t, d.panel, "a request to the page's origin", rows("requests", "page load", "GET /"))

	chromedptest.MustDo(t, d.page, chromedp.Navigate("about:blank"))
	waitFor(t, d.panel, "the answer for another site", `!document.getElementById('absent').hidden && document.getElementById('present').hidden`)

	select {
	case thrown := <-d.thrown:
		t.Errorf("the panel threw: %s", thrown)
	default:
	}
}
