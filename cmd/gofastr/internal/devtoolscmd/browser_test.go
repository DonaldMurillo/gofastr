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
	"github.com/chromedp/cdproto/extensions"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/battery/log"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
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

type staticText string

func (s staticText) Render() render.HTML { return render.Text(string(s)) }

var _ component.Component = homeScreen{}

// devApp serves a two-page app as gofastr dev runs one.
func devApp(t *testing.T) (*framework.App, *uihost.UIHost, string) {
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
	host := uihost.New(site)
	fw := framework.NewApp()
	fw.RegisterPlugin(log.New(log.Config{Sinks: []log.Sink{log.NewRingSink(1)}, Console: log.ConsoleOff}))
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
	return fw, host, "http://" + ln.Addr().String()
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
	].filter((r) => r !== true).join('; ');
})()`

func TestRecorderLeavesThePageAsItFoundIt(t *testing.T) {
	source, err := scripts.ReadFile("extension/page.js")
	if err != nil {
		t.Fatal(err)
	}
	_, _, url := devApp(t)
	ctx := chromedptest.Context(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(url))
	if err := chromedptest.Poll(ctx, `!!window.__gofastr?._signals`, 30*time.Second); err != nil {
		t.Fatal(err)
	}
	for _, end := range []string{`__gofastrDevtools.stop()`, `window.__idle.fn()`} {
		eval[any](t, ctx, `(() => {
			window.__setSignal = __gofastr.setSignal;
			const timer = window.setTimeout;
			window.setTimeout = (fn, ms, ...rest) => { if (ms > 60000) window.__idle = { fn, ms }; return timer(fn, ms, ...rest); };
			(`+string(source)+`)();
			const first = __gofastrDevtools.pull().regions[0];
			__gofastrDevtools.highlight(first.id);
			window.setTimeout = timer;
		})()`)
		if eval[string](t, ctx, pristine) == "" {
			t.Fatal("the recorder changed nothing, so its undoing proves nothing")
		}
		if left := eval[string](t, ctx, end+`, `+pristine); left != "" {
			t.Errorf("after %s: %s", end, left)
		}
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
	fw, host, url := devApp(t)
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
	waitFor(t, d.panel, "the signal", rows("signals", "note", hostile, "page"))
	tab("events")
	waitFor(t, d.panel, "the signal event", rows("events", "signal", hostile))
	if eval[bool](t, d.panel, `!!document.getElementById('injected')`) {
		t.Error("SECURITY: [markup-injection] the panel parsed a signal's value as HTML")
	}

	session := eval[string](t, d.page, `new URL(document.querySelector('meta[name=gofastr-sse]').content, location).searchParams.get('session')`)
	host.PushUpdate("orders", "<b>one order</b>", session)
	waitFor(t, d.panel, "the push", rows("events", "push: island", "one order"))
	waitFor(t, d.page, "the pushed update in the page", `document.querySelector('[data-island=orders] b')?.textContent === 'one order'`)

	tab("requests")
	eval[any](t, d.page, `document.getElementById('next').click()`)
	waitFor(t, d.panel, "the navigation request", rows("requests", "navigation", "GET /next", "200"))
	tab("events")
	waitFor(t, d.panel, "the navigation event", rows("events", "gofastr:navigate", "/next"))

	tab("server")
	waitFor(t, d.panel, "the screen of this page", `document.getElementById('server-screen').textContent.includes('nextScreen')`)
	waitFor(t, d.panel, "its source", `/browser_test\.go:\d+/.test(document.getElementById('server-source').textContent)`)
	waitFor(t, d.panel, "the app's pages", rows("pages", "/next", "nextScreen"))
	if eval[bool](t, d.panel, rows("requests", "/mcp")) {
		t.Error("the Requests tab lists the panel's own calls")
	}

	tab("logs")
	waitFor(t, d.panel, "a line from before the tab was open", rows("logs", "INFO", "http.access GET /next 200"))
	waitFor(t, d.panel, "the live badge", `document.getElementById('logs-state').textContent === 'live'`)
	for _, order := range []string{"first", "second"} {
		fw.Logger().Error("order failed", "order", order, "reason", hostile)
		waitFor(t, d.panel, "the "+order+" new line", rows("logs", "ERROR", "order failed order="+order, `<img src=x id=injected>`))
	}
	if n := eval[int](t, d.panel, `[...document.querySelectorAll('[data-table=logs] tbody tr')].filter((r) => r.textContent.includes('order=first')).length`); n != 1 {
		t.Errorf("the first line is listed %d times, want once", n)
	}
	if eval[bool](t, d.panel, `!!document.getElementById('injected')`) {
		t.Error("SECURITY: [markup-injection] the panel parsed a log line as HTML")
	}
	if eval[bool](t, d.panel, rows("logs", "/mcp")) {
		t.Error("the Logs tab lists the panel's own calls")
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

	eval[any](t, d.page, `history.back()`)
	tab("page")
	waitFor(t, d.panel, "the island again", rows("regions", "orders"))
	const inspect = `[...document.querySelectorAll('[data-table=regions] tbody tr')].find((r) => r.textContent.includes('orders')).querySelector('button')`
	eval[any](t, d.panel, inspect+`.focus()`)
	waitFor(t, d.page, "the highlight over the island", `(() => {
		const box = document.querySelector('[popover]')?.getBoundingClientRect(), el = document.querySelector('[data-island=orders]').getBoundingClientRect();
		return !!box && box.top === el.top && box.width === el.width && el.width > 0;
	})()`)
	eval[any](t, d.panel, `document.activeElement.blur(); document.documentElement.dispatchEvent(new PointerEvent('pointerleave'))`)
	waitFor(t, d.page, "the highlight's end", `!document.querySelector('[popover]')`)

	eval[any](t, d.panel, inspect+`.click()`)
	waitFor(t, d.front, "the switch to the Elements panel", `__view.tabbedPane.selectedTabId === 'elements'`)

	chromedptest.MustDo(t, d.page, chromedp.Navigate("about:blank"))
	waitFor(t, d.panel, "the answer for another site", `!document.getElementById('absent').hidden && document.getElementById('present').hidden`)

	select {
	case thrown := <-d.thrown:
		t.Errorf("the panel threw: %s", thrown)
	default:
	}
}
