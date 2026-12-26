package board_test

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas/board"
	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
	"github.com/DonaldMurillo/gofastr/framework/testkit/nojstest"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/heapprofiler"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// host serves one board and does what the reader asks, except to the node
// "stuck", which stays, and past 900, where it puts a node back at 900.
type host struct {
	mu    sync.Mutex
	nodes []board.Node
	wires []board.Wire
	asked []string
}

func newHost() *host {
	in, out := []board.Port{{ID: "in"}}, []board.Port{{ID: "out"}}
	return &host{
		nodes: []board.Node{
			{ID: "a", Label: "First", X: 40, Y: 40, Out: []board.Port{{ID: "yes", Label: "yes"}, {ID: "no", Label: "no"}},
				Body: ui.Button(ui.ButtonConfig{ID: "inside", Label: "Inside", Size: ui.ButtonSizeSmall})},
			{ID: "b", Label: "Second", X: 400, Y: 40, In: in, Out: out, Body: html.Paragraph(html.TextConfig{}, render.Text("Some text"))},
			{ID: "stuck", Label: "Third", X: 400, Y: 240, In: in},
		},
		wires: []board.Wire{{From: "a", Out: "yes", To: "b", In: "in", Color: canvas.RGB(255, 0, 0), Middle: html.Span(html.TextConfig{ID: "middle"}, render.Text("5"))}},
	}
}

func (h *host) render() render.HTML {
	h.mu.Lock()
	defer h.mu.Unlock()
	say := interactive.SetSignal("board")
	return board.Render(board.Config{ID: "board", Label: "Three steps", Nodes: h.nodes, Wires: h.wires,
		Move: interactive.Post("/move").OnSuccess(say), Connect: interactive.Get("/connect").OnSuccess(say)})
}

func (h *host) move(r *http.Request) error {
	m, err := board.Moved(r)
	if err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.asked = append(h.asked, strings.TrimSpace(fmt.Sprintf("%s %s to %v %v", r.URL.Query().Get("id"), m.Node, m.X, m.Y)))
	if m.Node == "stuck" {
		return fmt.Errorf("stuck")
	}
	i := slices.IndexFunc(h.nodes, func(n board.Node) bool { return n.ID == m.Node })
	h.nodes[i].X, h.nodes[i].Y = min(m.X, 900), m.Y
	return nil
}

func (h *host) connect(r *http.Request) error {
	w, err := board.Connected(r)
	if err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.asked = append(h.asked, strings.Join([]string{w.From, w.Out, w.To, w.In}, " "))
	h.wires = append(h.wires, w)
	return nil
}

func (h *host) serve(change func(*http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := change(r); err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(h.render()))
	}
}

func (h *host) log() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.asked, ", ")
}

type screen struct {
	component.ContextOnly
	body func(context.Context) render.HTML
}

func (s screen) RenderCtx(ctx context.Context) render.HTML {
	return ui.Stack(ui.StackConfig{}, ui.PageHeader(ui.PageHeaderConfig{Title: "Board"}),
		html.Div(html.DivConfig{ID: "region", ExtraAttrs: html.Attrs{"data-cui-signal": "board", "data-cui-signal-mode": "html"}}, s.body(ctx)),
		ui.Button(ui.ButtonConfig{ID: "other", Label: "Other", ExtraAttrs: interactive.Get("/other").OnSuccess(interactive.SetSignal("board")).Attrs()}),
		ui.Button(ui.ButtonConfig{ID: "more", Label: "More", ExtraAttrs: interactive.Get("/other").OnSuccess(interactive.SetSignal("board")).Attrs()}))
}

// opened shows the board of one of two records, with links to it again and to the
// other, and a button that asks for it. What the address says in own and in signal
// is added to the ID of the board and to the name of its signal.
type opened struct {
	component.ContextOnly
	h *host
}

func (o opened) RenderCtx(ctx context.Context) render.HTML {
	q := uiapp.QueryFromContext(ctx)
	id := q.Get("id")
	return html.Div(html.DivConfig{ID: "opened"},
		ui.Button(ui.ButtonConfig{ID: "undo", Label: "Undo", ExtraAttrs: interactive.Get("/opened/other?" + ofRecord(q)).OnSuccess(interactive.SetSignal("opened" + q.Get("signal"))).Attrs()}),
		html.Link(html.LinkConfig{ID: "again", Href: "/pane?again&id=" + id, Text: "Again"}), html.Link(html.LinkConfig{ID: "next", Href: "/pane?id=2", Text: "Next"}),
		html.Div(html.DivConfig{ExtraAttrs: html.Attrs{"data-cui-signal": "opened" + q.Get("signal"), "data-cui-signal-mode": "html"}}, o.h.record(q)))
}

func ofRecord(q url.Values) string {
	return url.Values{"id": q["id"], "own": q["own"], "signal": q["signal"]}.Encode()
}

func (h *host) record(q url.Values) render.HTML {
	id, say := q.Get("id"), interactive.SetSignal("opened"+q.Get("signal"))
	h.mu.Lock()
	defer h.mu.Unlock()
	return board.Render(board.Config{ID: "board" + q.Get("own"), Label: "Opened " + id, Nodes: h.nodes,
		Move:    interactive.Post("/opened/move?"+ofRecord(q)).OnSuccess(say, interactive.PushState("/pane?moved&id="+id)),
		Connect: interactive.Get("/connect").OnSuccess(say)})
}

func startHost(t *testing.T) (*host, string) {
	t.Helper()
	h := newHost()
	site := uiapp.NewApp("board-e2e").WithTheme(theme.Default())
	page := func(path string, cfg func(q url.Values) board.Config) {
		site.RegisterScreen(uiapp.NewScreen(path, &screen{body: func(ctx context.Context) render.HTML {
			c := cfg(uiapp.QueryFromContext(ctx))
			c.ID = "board"
			return board.Render(c)
		}}), nil)
	}
	site.RegisterScreen(uiapp.NewScreen("/", &screen{body: func(context.Context) render.HTML { return h.render() }}), nil)
	page("/next", func(url.Values) board.Config {
		return board.Config{Label: "Another", Nodes: []board.Node{{ID: "a", Label: "Other"}}, Move: interactive.Post("/move")}
	})
	page("/record", func(q url.Values) board.Config {
		return board.Config{Label: "Record " + q.Get("id"), Nodes: h.nodes, Move: interactive.Post("/move?id=" + q.Get("id")).OnSuccess(interactive.SetSignal("board"))}
	})
	site.RegisterScreen(uiapp.NewScreen("/none", &screen{body: func(context.Context) render.HTML {
		return html.Div(html.DivConfig{}, html.Link(html.LinkConfig{ID: "to-1", Href: "/pane?id=1", Text: "No board"}), html.Link(html.LinkConfig{ID: "to-2", Href: "/pane?id=2", Text: "Nor here"}))
	}}), nil)
	site.Register("/pane", &opened{h: h}, nil, uiapp.InterceptFrom("/none", uiapp.ScreenDrawer))
	page("/empty", func(url.Values) board.Config { return board.Config{Label: "Only shown"} })
	page("/shown", func(url.Values) board.Config { return board.Config{Label: "Only shown", Nodes: h.nodes} })
	page("/quiet", func(url.Values) board.Config {
		return board.Config{Label: "Saved with no answer", Nodes: h.nodes, Move: interactive.Post("/quiet")}
	})
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "board-e2e"}))
	app.Router().Get("/other", h.serve(func(*http.Request) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.asked = append(h.asked, "other")
		return nil
	}))
	app.Router().Post("/move", h.serve(h.move))
	app.Router().Post("/opened/move", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := h.move(r); err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(h.record(r.URL.Query())))
	}))
	app.Router().Get("/opened/other", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(h.record(r.URL.Query())))
	}))
	app.Router().Get("/connect", h.serve(h.connect))
	app.Router().Post("/quiet", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	app.Mount(uihost.New(site))
	srv := httptest.NewServer(app.Router())
	t.Cleanup(srv.Close)
	return h, srv.URL
}

func do(js string) chromedp.Action[chromedp.Void] { return chromedp.Evaluate[chromedp.Void](js) }

func poll(js string) chromedp.Action[chromedp.Void] {
	return chromedp.Poll[chromedp.Void](js, chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(10*time.Second))
}

func ask(t *testing.T, tab context.Context, js string) string {
	t.Helper()
	var got string
	chromedptest.MustDo(t, tab, chromedptest.EvalInto(`String(`+js+`)`, &got))
	return got
}

// helpers for the page: el finds a node or one of its parts, at says where a
// node is on the board, mid where an element is in the window, and pixel the
// strongest color the drawing has within a pixel of the middle of an element.
// swap puts new markup in. hold keeps each request, or its answer when late is
// true, until its gate is opened, and fire sends the request of a control that is
// inert, as a timer does.
const helpers = `
	window.el = (node, part) => document.querySelector('[data-fui-board-node="' + node + '"]' + (part ? ' ' + part : ''));
	window.at = (node) => parseFloat(el(node).style.left) + ' ' + parseFloat(el(node).style.top);
	window.view = () => document.querySelector('[data-fui-board] > div');
	window.mid = (e) => { const r = e.getBoundingClientRect(); return { x: r.x + r.width / 2, y: r.y + r.height / 2 }; };
	window.pixel = (e) => {
		const c = document.querySelector('canvas'), r = c.getBoundingClientRect(), k = c.width / r.width, p = mid(e);
		const { data } = c.getContext('2d').getImageData(Math.floor((p.x - r.x) * k) - 1, Math.floor((p.y - r.y) * k) - 1, 3, 3);
		return Array.from({ length: 9 }, (_, i) => data.slice(4 * i, 4 * i + 4)).sort((a, b) => b[3] - a[3])[0].join();
	};
	window.swap = (change = (html) => html) => { const r = document.querySelector('#region'); window.__gofastr.setSignal('board', change(window.first)); };
	window.hold = (late) => {
		const real = window.real ||= window.__gofastr.fetch, send = (url, how) => real(url, how).finally(() => { answers++; });
		window.gates = [];
		window.answers = 0;
		window.__gofastr.fetch = async (url, how) => {
			if (!/move|connect|other|text/.test(url)) return real(url, how);
			const answer = late && await send(url, how);
			const said = await new Promise((go, no) => { gates.push(go); how.signal?.addEventListener('abort', () => no(how.signal.reason)); });
			return said || answer || send(url, how);
		};
	};
	window.refusal = () => new Response('{"error": "no"}', { status: 422, headers: { 'Content-Type': 'application/json' } });
	window.fire = (id) => { window.__gofastr.dispatchRPC(document.querySelector(id)); };
	window.errors = [];
	window.addEventListener('error', (e) => errors.push(e.message));
	window.type = (kind, key, more) => document.activeElement.dispatchEvent(new KeyboardEvent(kind, { key, bubbles: true, cancelable: true, ...more }));
	window.spot = (x, y) => pixel({ getBoundingClientRect: () => new DOMRect(x, y, 0, 0) });
	window.said = () => [...document.querySelectorAll('p[role=status].fui-visually-hidden')].map((e) => e.textContent).join();
	window.zoom = () => new DOMMatrix(getComputedStyle(view().firstElementChild.lastElementChild).transform).a;
	window.all = () => { const v = view().getBoundingClientRect(); return [...document.querySelectorAll('[data-fui-board-node]')].filter((n) => { const a = n.getBoundingClientRect(); return a.left >= v.left && a.right <= v.right && a.top >= v.top && a.bottom <= v.bottom; }).length; };
	window.meets = () => { const m = mid(document.querySelector('#middle')), a = mid(el('a', '[data-fui-board-out=yes] > span')), b = mid(el('b', '[data-fui-board-in] > span')); return Math.hypot(m.x - (a.x + b.x) / 2, m.y - (a.y + b.y) / 2) < 2; };
	window.sizes = () => Math.round(view().scrollLeft) + ' ' + Math.round(view().scrollTop);
`

func openBoard(t *testing.T) (*host, context.Context) {
	t.Helper()
	h, base := startHost(t)
	return h, openPage(t, base+"/")
}

func openPage(t *testing.T, address string) context.Context {
	t.Helper()
	tab := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDo(t, tab,
		chromedptest.Send(emulation.SetFocusEmulationEnabled, emulation.SetFocusEmulationEnabledParams{Enabled: true}),
		chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: "reduce"}}}),
		chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 1000, Height: 800, DeviceScaleFactor: 1}),
		chromedp.Navigate(address), do(helpers), poll(`!!el('a')?.style.left && !!window.__gofastr.loadedModules.rpc && (!document.querySelector('[data-fui-board-edit]') || !!window.__gofastr.loadedModules['canvas-board-edit'])`),
		do(`window.first = document.querySelector('#region').innerHTML`))
	t.Cleanup(func() {
		if got := ask(t, tab, `errors`); got != "" {
			t.Errorf("the page reports %s", got)
		}
	})
	return tab
}

type point struct{ X, Y float64 }

func middleOf(t *testing.T, tab context.Context, js string) point {
	t.Helper()
	var p point
	chromedptest.MustDo(t, tab, chromedptest.EvalInto(`mid(`+js+`)`, &p))
	return p
}

func mouse(kind input.DispatchMouseEventType, p point, buttons int64) chromedp.Action[chromedp.Void] {
	button := input.MouseButtonNone
	if kind != input.DispatchMouseEventTypeMouseMoved || buttons > 0 {
		button = input.MouseButtonLeft
	}
	return chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: kind, X: p.X, Y: p.Y, Button: button, Buttons: buttons, ClickCount: 1})
}

func press(p point) chromedp.Action[chromedp.Void] {
	return mouse(input.DispatchMouseEventTypeMousePressed, p, 1)
}
func drag(p point) chromedp.Action[chromedp.Void] {
	return mouse(input.DispatchMouseEventTypeMouseMoved, p, 1)
}
func drop(p point) chromedp.Action[chromedp.Void] {
	return mouse(input.DispatchMouseEventTypeMouseReleased, p, 0)
}

func (p point) by(x, y float64) point { return point{p.X + x, p.Y + y} }

const (
	grip = `[data-fui-board-grip]`
	// frames waits until the page was laid out and painted.
	frames = `new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => r(true))))`
	idle   = `!document.querySelector('[data-fui-board-send][aria-busy]')`
)

// A wire goes from port to port, in the color Go gave it.
func TestWiresMeetTheirPorts(t *testing.T) {
	t.Parallel()
	_, tab := openBoard(t)
	got := ask(t, tab, `pixel(document.querySelector('#middle'))`)
	if got != "255,0,0,255" {
		t.Errorf("the middle of the wire is %s, want red", got)
	}
	if got = ask(t, tab, `meets()`); got != "true" {
		t.Error("the middle of the wire is not between its ports")
	}
	// IDs that make one string when a line break joins them are still two ports.
	const middle = `Object.values(mid(document.querySelector('#middle')))`
	before := ask(t, tab, middle)
	chromedptest.MustDo(t, tab, do(`swap((html) => [['b', 'a&#10;out&#10;yes', 'a\\nout\\nyes'], ['yes', 'yes&#10;in&#10;in', 'yes\\nin\\nin']].reduce((html, [id, attr, json]) => html.replace('-node="' + id + '"', '-node="' + attr + '"').replace('-out="' + id + '"', '-out="' + attr + '"').replace('&quot;' + id + '&quot;', '&quot;' + json + '&quot;'), html))`))
	if got := ask(t, tab, `[document.querySelectorAll('[data-fui-board-node^="a\\a "], [data-fui-board-out^="yes\\a "]').length, `+middle+`]`); got != "2,"+before {
		t.Errorf("with line breaks in the IDs the wire's middle is at %s, want %s", got, before)
	}
}

// A node that grows takes its wires along, and a page read from right to left
// keeps its nodes where Go put them.
func TestWiresFollowTheLayout(t *testing.T) {
	t.Parallel()
	_, tab := openBoard(t)
	red := func(when string) {
		t.Helper()
		if got := ask(t, tab, `pixel(document.querySelector('#middle'))`); got != "255,0,0,255" {
			t.Errorf("%s the middle of the wire is %s, want red", when, got)
		}
	}
	before := ask(t, tab, `mid(document.querySelector('#middle')).y`)
	chromedptest.MustDo(t, tab, do(`document.querySelector('#inside').style.blockSize = '200px'`), poll(`mid(document.querySelector('#middle')).y > `+before+` + 20`))
	red("on a node that grew")
	chromedptest.MustDo(t, tab, do(`document.documentElement.dir = 'rtl'; swap()`))
	if got := ask(t, tab, `getComputedStyle(el('b')).direction + ' ' + (mid(el('a')).x < mid(el('b')).x)`); got != "rtl true" {
		t.Errorf("from right to left the text and the nodes are %s", got)
	}
	red("from right to left")
	chromedptest.MustDo(t, tab, do(`for (let i = 0; i < 3; i++) document.querySelector('#board-zoom-in').click()`))
	where := middleOf(t, tab, `document.querySelector('#middle')`)
	empty := where.by(0, 160)
	chromedptest.MustDo(t, tab, press(empty), drag(empty.by(-10, 0)), drag(empty.by(-60, 0)), drop(empty.by(-60, 0)))
	if got := middleOf(t, tab, `document.querySelector('#middle')`); math.Abs(got.X-where.X+60) > 2 {
		t.Errorf("from right to left a pan by -60 took the board from %v to %v", where, got)
	}
}

// A node that an update puts elsewhere moves there, at once for a reader who
// asked for less motion.
func TestAnUpdateMovesANode(t *testing.T) {
	t.Parallel()
	_, tab := openBoard(t)
	move := func() string {
		t.Helper()
		chromedptest.MustDo(t, tab, do(`swap(); window.start = ''`), poll(`at('b') === '400 40'`),
			do(`swap((html) => html.replace('data-fui-board-at="400 40"', 'data-fui-board-at="500 90"')); requestAnimationFrame(() => { window.start = at('b'); })`), poll(`!!window.start`))
		return ask(t, tab, `window.start`)
	}
	if got := move(); got != "500 90" {
		t.Errorf("with less motion the node is at %s", got)
	}
	chromedptest.MustDo(t, tab, chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{}))
	if got := move(); got != "400 40" {
		t.Errorf("the node starts at %s", got)
	}
	chromedptest.MustDo(t, tab, poll(`at('b') === '500 90'`))
}

// A board in a hidden part of the page shows its nodes when that opens.
func TestAHiddenBoardIsFittedWhenItShows(t *testing.T) {
	t.Parallel()
	_, tab := openBoard(t)
	before := middleOf(t, tab, `el('a')`)
	chromedptest.MustDo(t, tab, do(`document.querySelector('#region').hidden = true; swap((html) => html.replaceAll('id="board', 'id="late'))`),
		do(`document.querySelector('#region').hidden = false`), poll(`el('a').getBoundingClientRect().width > 0`),
		poll(`Math.abs(mid(el('a')).x - `+fmt.Sprint(before.X)+`) < 2`))

	// One that comes back to the page is as it was, also before a frame is drawn.
	const left = `mid(el('a')).x`
	was := ask(t, tab, left)
	chromedptest.MustDo(t, tab, do(`document.querySelector('#region').replaceChildren()`), poll(frames),
		do(`swap((html) => html.replaceAll('id="board', 'id="late')); queueMicrotask(() => { window.back = `+left+`; })`))
	if got := ask(t, tab, `back`); got != was {
		t.Errorf("a board that comes back has its first node at %s, want %s", got, was)
	}

	// One the reader has not touched stays in the middle of a view that changes.
	const width = `document.querySelector('#region').style.inlineSize = `
	chromedptest.MustDo(t, tab, do(width+`'900px'`), poll(`Math.abs(mid(el('a')).x - `+fmt.Sprint(before.X-50)+`) < 2`),
		press(before.by(0, 200)), drag(before.by(-20, 200)), drag(before.by(-30, 200)), drop(before.by(-30, 200)), poll(`Math.abs(mid(el('a')).x - `+fmt.Sprint(before.X-80)+`) < 2`), do(width+`'1000px'`), poll(`view().clientWidth > 950`), poll(frames))
	if got := middleOf(t, tab, `el('a')`); got != before.by(-80, 0) {
		t.Errorf("a wider view took the reader's place from %v to %v", before.by(-80, 0), got)
	}
}

func TestMovingANode(t *testing.T) {
	t.Parallel()
	h, tab := openBoard(t)
	from := middleOf(t, tab, `el('b', '`+grip+`')`)
	chromedptest.MustDo(t, tab, press(from), drag(from.by(20, 20)), drag(from.by(43, 58)))
	if got := ask(t, tab, `at('b') + ' ' + pixel(document.querySelector('#middle'))`); got != "440 100 255,0,0,255" {
		t.Errorf("under the pointer the node and its wire are %s", got)
	}
	chromedptest.MustDo(t, tab, do(`hold()`), drop(from.by(43, 58)), poll(`gates.length === 1`))
	if got := ask(t, tab, `at('b')`); got != "440 100" {
		t.Errorf("while the server is asked the node is at %s", got)
	}
	chromedptest.MustDo(t, tab, do(`gates[0]()`), poll(`el('b').dataset.fuiBoardAt === '440 100'`))
	if got := h.log(); got != "b to 440 100" {
		t.Errorf("the server was asked to put %s", got)
	}

	// One that is put back where it was is not sent.
	from = middleOf(t, tab, `el('b', '`+grip+`')`)
	chromedptest.MustDo(t, tab, press(from), drag(from.by(20, 20)), drag(from), drop(from))

	// Text on a node moves it too, and a control on it does not.
	text := middleOf(t, tab, `el('b', 'p:not(.board-title, .board-goes)')`)
	button := middleOf(t, tab, `document.querySelector('#inside')`)
	chromedptest.MustDo(t, tab, press(button), drag(button.by(50, 50)), drop(button.by(50, 50)), press(text), drag(text.by(0, 50)))
	if got := ask(t, tab, `[getSelection(), el('b').dispatchEvent(new Event('selectstart', { bubbles: true, cancelable: true }))]`); got != ",false" {
		t.Errorf("the drag marks text: %q", got)
	}
	chromedptest.MustDo(t, tab, drop(text.by(0, 50)), poll(`gates.length === 2`), do(`gates[1]()`), poll(`el('b').dataset.fuiBoardAt === '440 150'`))
	if got := h.log(); got != "b to 440 100, b to 440 150" {
		t.Errorf("the server was asked to put %s", got)
	}
}

// The server has the last word: a place it changed is the one that shows, and
// one it answers without a board stays.
func TestTheServerPutsTheNode(t *testing.T) {
	t.Parallel()
	_, tab := openBoard(t)
	chromedptest.MustDo(t, tab, do(`el('b', '`+grip+`').focus(); for (let i = 0; i < 6; i++) type('keydown', 'ArrowRight', { shiftKey: true })`))
	if got := ask(t, tab, `(({ left, right }, v) => left >= v.left && right <= v.right)(el('b').getBoundingClientRect(), view().getBoundingClientRect())`); got != "true" {
		t.Error("the node left the view and the view stayed")
	}
	chromedptest.MustDo(t, tab, do(`type('keyup', 'ArrowRight')`), poll(`el('b').dataset.fuiBoardAt === '900 40' && `+idle))
	if got := ask(t, tab, `at('b')`); got != "900 40" {
		t.Errorf("the server put the node at 900 40 and it shows at %s", got)
	}
	chromedptest.MustDo(t, tab, do(`window.__gofastr.navigate('/quiet')`), poll(`view()?.ariaLabel === 'Saved with no answer' && !!el('a').style.left`),
		do(`el('a', '`+grip+`').focus()`), chromedp.KeyEvent(kb.ArrowDown), poll(`!!document.querySelector('[data-cui-rpc="/quiet"]')`), poll(idle))
	if got := ask(t, tab, `at('a')`); got != "40 60" {
		t.Errorf("after an answer without a board the node is at %s", got)
	}
}

func TestARefusedMoveGoesBack(t *testing.T) {
	t.Parallel()
	h, tab := openBoard(t)
	from := middleOf(t, tab, `el('stuck', '`+grip+`')`)
	chromedptest.MustDo(t, tab, press(from), drag(from.by(50, 50)), drop(from.by(50, 50)), poll(`at('stuck') === '400 240'`),
		press(from), drag(from.by(60, 60)), drop(from.by(60, 60)), poll(`at('stuck') === '400 240'`))
	if got := h.log(); got != "stuck to 450 290, stuck to 460 300" {
		t.Errorf("the server was asked to put %s", got)
	}
	if got := ask(t, tab, `document.querySelectorAll('[data-fui-board-send]').length`); got != "1" {
		t.Errorf("%s forms are left on the page, want the last", got)
	}
	// Without its form the board can send nothing, and shows that.
	chromedptest.MustDo(t, tab, do(`swap((html) => html.replace(/<template>.*<\/template>/s, '<template></template>'))`), poll(`!!el('a')?.style.left`),
		do(`el('a', '`+grip+`').focus()`), chromedp.KeyEvent(kb.ArrowDown))
	if got := ask(t, tab, `at('a')`); got != "40 40" {
		t.Errorf("the node nobody can move is at %s", got)
	}
}

// Escape, and a board that comes without the node, end a drag. Nothing is sent.
func TestADragThatEndsInNothing(t *testing.T) {
	t.Parallel()
	_, tab := openBoard(t)
	from := middleOf(t, tab, `el('b', '`+grip+`')`)
	chromedptest.MustDo(t, tab, do(`hold()`), press(from), drag(from.by(50, 50)), chromedp.KeyEvent(kb.Escape))
	if got := ask(t, tab, `at('b')`); got != "400 40" {
		t.Errorf("after Escape the node is at %s", got)
	}
	// A press is no drag yet, so the page gets the Escape.
	chromedptest.MustDo(t, tab, drop(from.by(50, 50)), press(from))
	if got := ask(t, tab, `type('keydown', 'Escape')`); got != "true" {
		t.Error("Escape during a press does not reach the page")
	}
	chromedptest.MustDo(t, tab, drop(from), press(from), drag(from.by(50, 50)),
		do(`swap((html) => html.replaceAll('board-node="b"', 'board-node="c"').replaceAll('&quot;b&quot;', '&quot;c&quot;'))`), drag(from.by(60, 60)), drop(from.by(60, 60)), poll(frames))
	if got := ask(t, tab, `[at('c'), gates.length]`); got != "400 40,0" {
		t.Errorf("where the new node is, and how often the server was asked: %s", got)
	}
	chromedptest.MustDo(t, tab, do(`swap()`))
	if got := ask(t, tab, `at('b')`); got != "400 40" {
		t.Errorf("the node comes back at %s", got)
	}
}

// A press that shakes moves nothing, and neither does a drag whose end the page
// did not see.
func TestAShakyPressMovesNothing(t *testing.T) {
	t.Parallel()
	_, tab := openBoard(t)
	from := middleOf(t, tab, `el('b', '`+grip+`')`)
	chromedptest.MustDo(t, tab, do(`hold(); swap((html) => html.replace('data-fui-board-at="400 40"', 'data-fui-board-at="404 40"'))`),
		press(from), drag(from.by(2, 2)), drop(from.by(2, 2)), press(from), drag(from.by(50, 50)), mouse(input.DispatchMouseEventTypeMouseMoved, from.by(60, 60), 0))
	if got := ask(t, tab, `at('b')`); got != "404 40" {
		t.Errorf("without a button the node follows the pointer to %s", got)
	}
	chromedptest.MustDo(t, tab,
		press(from), drag(from.by(50, 50)), do(`document.dispatchEvent(new PointerEvent('pointercancel', { pointerId: 1 }))`), drag(from.by(60, 60)), drop(from.by(60, 60)),
		chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMousePressed, X: from.X, Y: from.Y, Button: input.MouseButtonRight, Buttons: 2, ClickCount: 1}),
		chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMouseMoved, X: from.X + 50, Y: from.Y + 50, Button: input.MouseButtonRight, Buttons: 2}),
		chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMouseReleased, X: from.X + 50, Y: from.Y + 50, Button: input.MouseButtonRight, ClickCount: 1}), poll(frames))
	if got := ask(t, tab, `[at('b'), gates.length]`); got != "404 40,0" {
		t.Errorf("where the node is, and how often the server was asked: %s", got)
	}
}

// A drag goes on over an iframe, which gets the events of its own place.
func TestADragCrossesAFrame(t *testing.T) {
	t.Parallel()
	h, tab := openBoard(t)
	from := middleOf(t, tab, `el('b', '`+grip+`')`)
	chromedptest.MustDo(t, tab, do(`const f = document.createElement('iframe'); f.style.cssText = 'position: fixed; inset: 0 0 0 740px; height: 800px'; document.body.append(f)`),
		press(from), drag(from.by(20, 20)), drag(from.by(100, 50)))
	if got := ask(t, tab, `at('b')`); got != "500 90" {
		t.Errorf("over the iframe the node is at %s", got)
	}
	chromedptest.MustDo(t, tab, do(`swap()`), drag(from.by(110, 60)), drop(from.by(110, 60)), poll(`el('b').dataset.fuiBoardAt === '510 100'`))
	if got := h.log(); got != "b to 510 100" {
		t.Errorf("the server was asked to put %s", got)
	}
}

// A board without actions pans and does not load what it cannot use, and one
// without nodes waits for them.
func TestABoardThatIsOnlyShown(t *testing.T) {
	t.Parallel()
	_, base := startHost(t)
	tab := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDo(t, tab, chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 1000, Height: 800, DeviceScaleFactor: 1}),
		chromedp.Navigate(base+"/shown"), do(helpers), poll(`!!el('a')?.style.left && !!window.__gofastr.loadedModules['canvas-board-view']`),
		do(`window.first = document.querySelector('#region').innerHTML`))
	a := middleOf(t, tab, `el('a')`)
	text := middleOf(t, tab, `el('b', 'p:not(.board-title, .board-goes)')`)
	chromedptest.MustDo(t, tab, press(text), drag(text.by(30, 30)), drop(text.by(30, 30)))
	if got := middleOf(t, tab, `el('a')`); got != a {
		t.Errorf("a drag on text moved the board from %v to %v", a, got)
	}
	empty := a.by(0, 200)
	chromedptest.MustDo(t, tab, press(empty), drag(empty.by(20, 20)), drag(empty.by(150, 100)), drop(empty.by(150, 100)))
	if got := middleOf(t, tab, `el('a')`); got != a.by(150, 100) {
		t.Errorf("a pan by 150 100 moved the board from %v to %v", a, got)
	}
	if got := ask(t, tab, `'canvas-board-edit' in window.__gofastr.loadedModules`); got != "false" {
		t.Error("the page loaded the module that edits")
	}
	chromedptest.MustDo(t, tab, do(`window.__gofastr.navigate('/empty')`), poll(`location.pathname === '/empty' && !!view() && !el('a') && view().firstElementChild.style.width === view().clientWidth + 'px'`),
		do(`swap()`), poll(`!!el('a')?.style.left`))
	if got := middleOf(t, tab, `el('a')`); got != a {
		t.Errorf("the first nodes of a board show at %v, want %v", got, a)
	}
	if got := ask(t, tab, `errors`); got != "" {
		t.Errorf("the page reports %s", got)
	}
}

// An update leaves alone what the reader is in the middle of.
func TestAnUpdateDuringADrag(t *testing.T) {
	t.Parallel()
	h, tab := openBoard(t)
	from := middleOf(t, tab, `el('b', '`+grip+`')`)
	chromedptest.MustDo(t, tab, press(from), drag(from.by(50, 50)), do(`swap()`))
	if got := ask(t, tab, `at('b')`); got != "450 90" {
		t.Errorf("after the update the node is at %s", got)
	}
	chromedptest.MustDo(t, tab, drag(from.by(60, 60)), drop(from.by(60, 60)), poll(`el('b').dataset.fuiBoardAt === '460 100'`))
	if got := h.log(); got != "b to 460 100" {
		t.Errorf("the server was asked to put %s", got)
	}
}

// Moves go one after another, and only the last place of a node that waits.
func TestMovesGoInOrder(t *testing.T) {
	t.Parallel()
	h, tab := openBoard(t)
	chromedptest.MustDo(t, tab, do(`hold()`), do(`el('a', '`+grip+`').focus()`), chromedp.KeyEvent(kb.ArrowDown), poll(`gates.length === 1`),
		do(`el('b', '`+grip+`').focus()`), chromedp.KeyEvent(kb.ArrowDown), chromedp.KeyEvent(kb.ArrowDown), chromedp.KeyEvent(kb.ArrowRight))
	if got := ask(t, tab, `[gates.length, at('a'), at('b')]`); got != "1,40 60,420 80" {
		t.Errorf("while the first waits: %s", got)
	}
	chromedptest.MustDo(t, tab, do(`gates[0]()`), poll(`gates.length === 2`))
	if got := ask(t, tab, `[at('a'), at('b')]`); got != "40 60,420 80" {
		t.Errorf("after the first answer the nodes are at %s", got)
	}
	chromedptest.MustDo(t, tab, do(`gates[1]()`), poll(`el('b').dataset.fuiBoardAt === '420 80' && `+idle))
	if got := h.log(); got != "a to 40 60, b to 420 80" {
		t.Errorf("the server was asked to put %s", got)
	}

	// The answer to a move leaves the node where the next one has it, whether
	// that waits or its key is still down.
	chromedptest.MustDo(t, tab, do(`el('b', '`+grip+`').focus()`), chromedp.KeyEvent(kb.ArrowDown), chromedp.KeyEvent(kb.ArrowDown), do(`gates[2]()`), poll(`gates.length === 4`))
	if got := ask(t, tab, `at('b')`); got != "420 120" {
		t.Errorf("while its next move is on its way the node is at %s", got)
	}
	chromedptest.MustDo(t, tab, do(`type('keydown', 'ArrowDown')`), do(`gates[3]()`), poll(`el('b').dataset.fuiBoardAt === '420 120' && `+idle))
	if got := ask(t, tab, `at('b')`); got != "420 140" {
		t.Errorf("while the key is down the node is at %s", got)
	}
}

// Where another page has a board of the same name, no answer to this one
// changes it.
func TestALateAnswerLeavesTheNextPageAlone(t *testing.T) {
	t.Parallel()
	h, tab := openBoard(t)
	chromedptest.MustDo(t, tab, do(`hold()`), do(`el('a', '`+grip+`').focus()`), chromedp.KeyEvent(kb.ArrowDown),
		do(`el('b', '`+grip+`').focus()`), chromedp.KeyEvent(kb.ArrowDown), poll(`gates.length === 1`),
		do(`window.__gofastr.navigate('/next')`), poll(`location.pathname === '/next' && !!el('a')?.style.left && at('a') === '0 0'`),
		do(`gates[0]()`), poll(`gates.length === 2`), do(`gates[1]()`))
	for i := 0; h.log() != "a to 40 60, b to 400 60" && i < 500; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if got := h.log(); got != "a to 40 60, b to 400 60" {
		t.Errorf("the server was asked to put %s", got)
	}
	chromedptest.MustDo(t, tab, poll(`new Promise((r) => setTimeout(() => r(true), 200))`))
	if got := ask(t, tab, `document.querySelectorAll('[data-fui-board-node]').length + ' ' + at('a')`); got != "1 0 0" {
		t.Errorf("the next page's board is now %s", got)
	}
}

func TestMovingByKeyboard(t *testing.T) {
	t.Parallel()
	h, tab := openBoard(t)
	chromedptest.MustDo(t, tab, do(`el('b', '`+grip+`').focus()`),
		do(`type('keydown', 'ArrowRight'); type('keydown', 'ArrowRight'); type('keydown', 'ArrowDown', { shiftKey: true });`))
	if got := ask(t, tab, `at('b') + ' ' + said()`); got != "440 140 Second is 440 across and 140 down." {
		t.Errorf("the node is at %s", got)
	}
	if got := h.log(); got != "" {
		t.Errorf("before the key is up the server was asked to put %s", got)
	}
	chromedptest.MustDo(t, tab, do(`type('keyup', 'ArrowRight');`), poll(`el('b').dataset.fuiBoardAt === '440 140'`))
	if got := h.log(); got != "b to 440 140" {
		t.Errorf("the server was asked to put %s", got)
	}
	if got := ask(t, tab, `document.activeElement === el('b', '`+grip+`')`); got != "true" {
		t.Error("the answer took the focus away from the title")
	}
	// A key that is the page's, and moves that end where they began, send nothing.
	if got := ask(t, tab, `[type('keydown', 'ArrowRight', { ctrlKey: true }), type('keydown', 'Escape'), at('b')]`); got != "true,true,440 140" {
		t.Errorf("Ctrl with an arrow key, Escape and the node: %s", got)
	}
	chromedptest.MustDo(t, tab, do(`type('keydown', 'ArrowRight'); type('keydown', 'ArrowLeft'); type('keyup', 'ArrowLeft')`),
		do(`swap((html) => html.replace('data-fui-board-at="400 40"', 'data-fui-board-at="440 140"'))`))
	if got := h.log(); got != "b to 440 140" || ask(t, tab, `at('b')`) != "440 140" {
		t.Errorf("the server was asked to put %s", got)
	}
	// A node stops at the edge, and one that an update takes away is not sent.
	chromedptest.MustDo(t, tab, do(`swap((html) => html.replace('data-fui-board-at="400 40"', 'data-fui-board-at="8000 40"'))`), poll(`at('b') === '8000 40'`),
		do(`el('b', '`+grip+`').focus(); type('keydown', 'ArrowRight')`))
	if got := ask(t, tab, `at('b')`); got != "8000 40" {
		t.Errorf("past the edge the node is at %s", got)
	}
	chromedptest.MustDo(t, tab, do(`type('keydown', 'ArrowLeft'); swap((html) => html.replaceAll('board-node="b"', 'board-node="c"').replaceAll('&quot;b&quot;', '&quot;c&quot;'))`), poll(`!!el('c')?.style.left`),
		do(`document.dispatchEvent(new KeyboardEvent('keyup', { key: 'ArrowLeft' })); swap((html) => html.replace('data-fui-board-at="400 40"', 'data-fui-board-at="440 140"'))`), poll(`!!el('b')?.style.left`))
	if got := h.log(); got != "b to 440 140" || ask(t, tab, `at('b')`) != "440 140" {
		t.Errorf("the server was asked to put %s", got)
	}
	chromedptest.MustDo(t, tab, do(`el('b', '`+grip+`').focus()`))
	// Leaving the title or the window sends too.
	chromedptest.MustDo(t, tab, do(`type('keydown', 'ArrowUp', { shiftKey: true }); type('keydown', 'ArrowUp', { shiftKey: true }); document.activeElement.blur()`), poll(`el('b').dataset.fuiBoardAt === '440 -60' && `+idle),
		do(`el('b', '`+grip+`').focus(); type('keydown', 'ArrowDown'); window.dispatchEvent(new Event('blur'))`), poll(`el('b').dataset.fuiBoardAt === '440 -40'`))
}

func TestConnecting(t *testing.T) {
	t.Parallel()
	const out, in = `[data-fui-board-out]`, `[data-fui-board-in]`
	h, tab := openBoard(t)
	from, to := middleOf(t, tab, `el('b', '`+out+` > span')`), middleOf(t, tab, `el('stuck', '`+in+` > span')`)
	chromedptest.MustDo(t, tab, press(from), drag(from.by(20, 20)), drag(to), do(`swap()`))
	if got := ask(t, tab, `document.querySelector('#board').classList.contains('is-joining') && el('b', '`+out+`').ariaPressed`); got != "true" {
		t.Error("nothing shows that a wire is on its way")
	}
	drawn := func(when string, a, b point) {
		t.Helper()
		if got := ask(t, tab, fmt.Sprintf(`spot(%v, %v)`, (a.X+b.X)/2, (a.Y+b.Y)/2)); strings.HasSuffix(got, ",0") {
			t.Errorf("%s there is no wire", when)
		}
	}
	drawn("before the drop", from, to)
	chromedptest.MustDo(t, tab, do(`hold(); document.querySelector('#region').dataset.cuiWidget = ''`), drop(to), poll(`gates.length === 1`))
	drawn("while the server is asked", from, to)
	if got := ask(t, tab, `document.querySelector('[data-fui-board-send]').parentElement.id`); got != "region" {
		t.Errorf("the form is in %q, want the widget of its board", got)
	}
	chromedptest.MustDo(t, tab, do(`gates[0](); window.__gofastr.fetch = window.fetch.bind(window)`), poll(`document.querySelector('[data-fui-board]').dataset.fuiBoard.includes('["b","out","stuck","in"]')`))

	// The middle of a node with one port on its left takes the wire too.
	from, to = middleOf(t, tab, `el('a', '[data-fui-board-out=no] > span')`), middleOf(t, tab, `el('stuck')`)
	chromedptest.MustDo(t, tab, press(from), drag(from.by(20, 20)), drag(to), drop(to), poll(`document.querySelector('[data-fui-board]').dataset.fuiBoard.includes('["a","no","stuck","in"]')`))

	// Two presses, as a keyboard makes them.
	chromedptest.MustDo(t, tab, do(`el('a', '[data-fui-board-out=no]').focus()`), chromedp.KeyEvent(kb.Enter))
	if got := ask(t, tab, `said()`); got != "Choose what First goes to. Escape stops." {
		t.Errorf("the board says %q", got)
	}
	away := from.by(80, 200)
	chromedptest.MustDo(t, tab, mouse(input.DispatchMouseEventTypeMouseMoved, away, 0))
	drawn("under the pointer", from, away)
	chromedptest.MustDo(t, tab, do(`el('b', '`+in+`').focus()`), chromedp.KeyEvent(kb.Enter), poll(`document.querySelector('[data-fui-board]').dataset.fuiBoard.includes('["a","no","b","in"]')`))
	const want = "b out stuck in, a no stuck in, a no b in"
	if got := h.log(); got != want {
		t.Errorf("the server was asked for %s, want %s", got, want)
	}

	// Escape and a drop on nothing leave no wire.
	chromedptest.MustDo(t, tab, do(`el('a', '[data-fui-board-out=no]').focus()`), chromedp.KeyEvent(kb.Enter), chromedp.KeyEvent(kb.Escape),
		do(`el('b', '`+in+`').focus()`), chromedp.KeyEvent(kb.Enter), press(from), drag(from.by(20, 90)), drop(from.by(20, 90)))
	if got := ask(t, tab, `document.querySelector('#board').classList.contains('is-joining')`); got != "false" || h.log() != want {
		t.Errorf("joining: %s, and the server was asked for %s", got, h.log())
	}

	// So does an update that takes away where the wire starts.
	chromedptest.MustDo(t, tab, do(`el('b', '`+out+`').click(); swap((html) => html.replaceAll('board-node="b"', 'board-node="c"').replaceAll('&quot;b&quot;', '&quot;c&quot;'))`), poll(`!!el('c')?.style.left`))
	if got := ask(t, tab, `document.querySelector('#board').classList.contains('is-joining')`); got != "false" {
		t.Error("the board waits for the end of a wire that starts nowhere")
	}
}

func TestPanAndZoom(t *testing.T) {
	t.Parallel()
	_, tab := openBoard(t)
	node := `el('b', '` + grip + `')`
	near := func(what string, a, b point) {
		t.Helper()
		if dx, dy := a.X-b.X, a.Y-b.Y; dx*dx+dy*dy > 4 {
			t.Errorf("%s: it moved from %v to %v", what, a, b)
		}
	}
	const zoom = `zoom()`
	at := middleOf(t, tab, node)
	for range 3 {
		chromedptest.MustDo(t, tab, chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{
			Type: input.DispatchMouseEventTypeMouseWheel, X: at.X, Y: at.Y, DeltaX: 0.01, DeltaY: -20, Modifiers: 2}))
	}
	chromedptest.MustDo(t, tab, poll(zoom+` > 1.7`))
	near("a zoom", at, middleOf(t, tab, node))
	if got := ask(t, tab, `Math.round(document.querySelector('canvas').width / document.querySelector('canvas').getBoundingClientRect().width * 100)`); got != "100" {
		t.Errorf("zoomed in, the canvas has %s%% of the pixels on the screen", got)
	}
	if got := ask(t, tab, `pixel(document.querySelector('#middle'))`); got != "255,0,0,255" {
		t.Errorf("zoomed in, the middle of the wire is %s, want red", got)
	}

	// A drag on the empty board moves what is under the pointer with it.
	empty := at.by(-60, 150)
	chromedptest.MustDo(t, tab, press(empty), drag(empty.by(-10, -10)), drag(empty.by(-80, -60)), drop(empty.by(-80, -60)))
	near("a pan", at.by(-80, -60), middleOf(t, tab, node))

	chromedptest.MustDo(t, tab, do(`view().scrollLeft -= 7`), poll(frames))
	before := ask(t, tab, `sizes()`)
	chromedptest.MustDo(t, tab, do(`swap()`))
	if got := ask(t, tab, `sizes()`); got != before {
		t.Errorf("an update after a scroll took the view from %s to %s", before, got)
	}
	// The wheel scrolls, also under a node on its way.
	chromedptest.MustDo(t, tab, press(at.by(-80, -60)), drag(at.by(-70, -50)))
	was := ask(t, tab, `at('b')`)
	chromedptest.MustDo(t, tab, chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMouseWheel, X: at.X - 70, Y: at.Y - 50, DeltaX: 0.01, DeltaY: 60}),
		poll(`at('b') !== '`+was+`'`), chromedp.KeyEvent(kb.Escape), drop(at.by(-70, -50)))
	if got := ask(t, tab, `Math.round(`+zoom+` * 10)`); got != "18" {
		t.Errorf("the wheel zoomed to %s tenths", got)
	}

	before = ask(t, tab, zoom+` + ' ' + sizes()`)
	chromedptest.MustDo(t, tab, do(`swap()`), poll(frames))
	if got := ask(t, tab, zoom+` + ' ' + sizes()`); got != before {
		t.Errorf("an update took the view from %s to %s", before, got)
	}
	if got := ask(t, tab, `meets()`); got != "true" {
		t.Error("after an update of a board that is zoomed in the wire misses its ports")
	}
	chromedptest.MustDo(t, tab, do(`view().scrollLeft -= 5; document.querySelector('#region').replaceChildren()`),
		poll(frames), do(`swap()`))
	if got := ask(t, tab, zoom+` + ' ' + sizes()`); got != before {
		t.Errorf("a board that was away took the view from %s to %s", before, got)
	}
	chromedptest.MustDo(t, tab, do(`window.__gofastr.navigate('/next')`), poll(`view()?.ariaLabel === 'Another' && !!el('a').style.left`),
		chromedp.NavigateBack(), poll(`!!el('b')?.style.left`))
	if got := ask(t, tab, zoom+` + ' ' + sizes()`); got != before {
		t.Errorf("another page and back took the view from %s to %s", before, got)
	}

	chromedptest.MustDo(t, tab, do(`document.querySelector('#board-zoom-fit').click()`))
	if got := ask(t, tab, `all()`); got != "3" {
		t.Error("Show everything leaves a node out of the view")
	}
	chromedptest.MustDo(t, tab, do(`for (let i = 0; i < 20; i++) document.querySelector('#board-zoom-out').click()`))
	if got := ask(t, tab, zoom+` + ' ' + said()`); got != "0.25 25%" {
		t.Errorf("zoomed all the way out the board is at %s", got)
	}
}

// A finger on a node or beside it scrolls the board, and one on a title or a
// port moves them.
func TestTouch(t *testing.T) {
	t.Parallel()
	_, tab := openBoard(t)
	if got := ask(t, tab, `(el('b', 'p:not(.board-title)').dispatchEvent(new PointerEvent('pointerdown', { pointerType: 'touch', isPrimary: true, bubbles: true })), window.__gofastr._board.drag)`); got != "null" {
		t.Error("a finger beside the title takes hold of the node")
	}
	if got := ask(t, tab, `[view(), el('b'), el('b', '`+grip+`'), el('b', '[data-fui-board-out]')].map((e) => getComputedStyle(e).touchAction)`); got != "auto,auto,none,none" {
		t.Errorf("the view, a node, its title and its port let a finger do %s", got)
	}
}

func TestAxe(t *testing.T) {
	t.Parallel()
	_, base := startHost(t)
	tab, cancel := chromedp.NewContext(axetest.NewBrowser(t))
	defer cancel()
	chromedptest.MustDo(t, tab, chromedp.Navigate(base+"/"), do(helpers), poll(`!!el('a')?.style.left`))
	violations, err := axetest.ScanSchemes(tab, axetest.Schemes, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range violations {
		t.Errorf("%v", v)
	}
}

func TestWithoutJavaScript(t *testing.T) {
	t.Parallel()
	_, base := startHost(t)
	tab, cancel := nojstest.NewTab(t, axetest.NewBrowser(t))
	defer cancel()
	problems, err := nojstest.Check(tab, base+"/")
	if err != nil {
		t.Fatal(err)
	}
	nojstest.Report(t, "/", problems)
	if got := ask(t, tab, `document.querySelector('.board-goes').textContent + getComputedStyle(document.querySelector('.board-goes')).clipPath`); got != "yes: Goes to Secondnone" {
		t.Errorf("the page says %q", got)
	}
}

// Two records on one path are two boards: a change goes to the one it was made
// on, and shows only there.
func TestARecordKeepsItsChanges(t *testing.T) {
	t.Parallel()
	h, tab := openBoard(t)
	open := func(id string) chromedp.Action[chromedp.Void] {
		return poll(`view()?.ariaLabel === 'Record ` + id + `' && !!el('a').style.left`)
	}
	visit := func(id string) []chromedp.Action[chromedp.Void] {
		return []chromedp.Action[chromedp.Void]{do(`window.__gofastr.navigate('/record?id=` + id + `')`), open(id)}
	}
	chromedptest.MustDo(t, tab, visit("1")...)
	chromedptest.MustDo(t, tab, do(`hold(); for (let i = 0; i < 3; i++) document.querySelector('#board-zoom-in').click()`),
		do(`el('a', '`+grip+`').focus()`), chromedp.KeyEvent(kb.ArrowDown), do(`el('b', '`+grip+`').focus()`), chromedp.KeyEvent(kb.ArrowDown), poll(`gates.length === 1`), poll(frames))
	const place = `zoom() + ' ' + Math.round(mid(el('a')).x)`
	before := ask(t, tab, place)
	chromedptest.MustDo(t, tab, visit("2")...)
	if got := ask(t, tab, `[at('a'), at('b'), zoom() < parseFloat('`+before+`')]`); got != "40 40,400 40,true" {
		t.Errorf("record 2 shows %s", got)
	}
	// Its own move waits for the answers to those of record 1.
	chromedptest.MustDo(t, tab, do(`el('stuck', '`+grip+`').focus()`), chromedp.KeyEvent(kb.ArrowDown), poll(frames))
	if got := ask(t, tab, `gates.length`); got != "1" {
		t.Errorf("%s requests are out at a time", got)
	}
	from := middleOf(t, tab, `el('b', '`+grip+`')`)
	chromedptest.MustDo(t, tab, press(from), drag(from.by(20, 20)), drag(from.by(50, 50)),
		do(`gates[0]()`), poll(`gates.length === 2`), do(`gates[1]()`), poll(`gates.length === 3`), do(`gates[2]()`), chromedp.NavigateBack(), open("1"))
	if got := ask(t, tab, place); got != before {
		t.Errorf("record 1 comes back at %s, want %s", got, before)
	}
	chromedptest.MustDo(t, tab, drag(from.by(60, 60)), drop(from.by(60, 60)), do(`el('stuck', '`+grip+`').focus()`), chromedp.KeyEvent(kb.ArrowDown), poll(`gates.length === 4`), do(`gates[3]()`), poll(idle))
	if got := h.log(); got != "1 a to 40 60, 1 b to 400 60, 2 stuck to 400 260, 1 stuck to 400 260" {
		t.Errorf("the server was asked to put %s", got)
	}
}

// What cannot be sent goes back, and does not keep the next change waiting.
func TestTheQueueGoesOn(t *testing.T) {
	t.Parallel()
	h, tab := openBoard(t)
	down := func(id string) []chromedp.Action[chromedp.Void] {
		return []chromedp.Action[chromedp.Void]{do(`el('` + id + `', '` + grip + `').focus()`), chromedp.KeyEvent(kb.ArrowDown)}
	}
	// The dialog of the board closes while a second move waits.
	chromedptest.MustDo(t, tab, do(`hold(); window.region = document.querySelector('#region'); region.dataset.cuiWidget = ''; window.home = region.parentElement`))
	chromedptest.MustDo(t, tab, append(down("a"), down("b")...)...)
	chromedptest.MustDo(t, tab, poll(`gates.length === 1`), do(`region.remove(); gates[0]()`), poll(`gates.length === 2`), do(`gates[1]()`), poll(`answers === 2`), poll(idle), do(`delete region.dataset.cuiWidget; home.append(region); swap()`))
	if got := h.log(); got != "a to 40 60, b to 400 60" {
		t.Errorf("the server was asked to put %s", got)
	}
	// Nothing sends the form: rpc.js did not load, or the site is a static export.
	refuse := `document.addEventListener('submit', window.no = (e) => { e.preventDefault(); e.stopImmediatePropagation(); if (!document.__fuiStaticDispatch) e.target.dispatchEvent(new CustomEvent('gofastr:formresult', { detail: { ok: false } })); }, true)`
	for _, static := range []string{"", "document.__fuiStaticDispatch = true; "} {
		chromedptest.MustDo(t, tab, do(static+refuse))
		chromedptest.MustDo(t, tab, down("b")...)
		if got := ask(t, tab, `at('b')`); got != "400 40" {
			t.Errorf("a move nobody sent leaves the node at %s", got)
		}
		chromedptest.MustDo(t, tab, do(`document.removeEventListener('submit', window.no, true); delete document.__fuiStaticDispatch`))
	}
	chromedptest.MustDo(t, tab, down("b")...)
	chromedptest.MustDo(t, tab, poll(`gates.length === 3`))
}

// An answer is a whole board, so the board and the page's other controls that
// ask for it take turns. A page without a board that changes has no such answer.
func TestTheOtherControlsWait(t *testing.T) {
	t.Parallel()
	h, tab := openBoard(t)
	const other = `document.querySelector('#other')`
	down := []chromedp.Action[chromedp.Void]{do(`el('b', '` + grip + `').focus()`), chromedp.KeyEvent(kb.ArrowDown)}
	chromedptest.MustDo(t, tab, do(`hold(); document.querySelector('#inside').inert = true`))
	chromedptest.MustDo(t, tab, down...)
	button := middleOf(t, tab, other)
	chromedptest.MustDo(t, tab, poll(`gates.length === 1`), press(button), drop(button))
	const waits = `[gates.length, ` + other + `.inert, document.querySelector('#more').inert]`
	if got := ask(t, tab, waits); got != "1,true,true" {
		t.Errorf("while a move is out: %s", got)
	}
	chromedptest.MustDo(t, tab, do(`gates[0]()`), poll(`!`+other+`.inert && `+idle), press(button), drop(button), poll(`gates.length === 2`))
	chromedptest.MustDo(t, tab, down...)
	if got := ask(t, tab, `[at('b'), `+waits+`]`); got != "400 80,2,false,true" {
		t.Errorf("while the button's request is out: %s", got)
	}
	chromedptest.MustDo(t, tab, do(`gates[1]()`), poll(`gates.length === 3`), do(`gates[2]()`), poll(`el('b').dataset.fuiBoardAt === '400 80' && `+idle))
	if got := h.log() + ask(t, tab, waits); got != "b to 400 60, other, b to 400 80"+"3,false,false" {
		t.Errorf("the server was asked for %s", got)
	}
	// A control that has the focus keeps it, and what the app made inert stays so.
	const more = `document.querySelector('#more')`
	chromedptest.MustDo(t, tab, do(more+`.focus(); `+other+`.click()`), poll(`gates.length === 4`))
	if got := ask(t, tab, waits); got != "4,false,false" {
		t.Errorf("with the focus on the other button: %s", got)
	}
	chromedptest.MustDo(t, tab, do(`gates[3]()`), poll(`!`+other+`.ariaBusy`), do(more+`.blur(); `+more+`.inert = true; `+other+`.click()`), poll(`gates.length === 5`), do(`gates[4]()`), poll(`!`+other+`.ariaBusy`), poll(frames))
	if got := ask(t, tab, waits); got != "5,false,true" {
		t.Errorf("with a button the app made inert: %s", got)
	}
	// Next to a button that has the focus in one control are others that wait.
	chromedptest.MustDo(t, tab, do(`const box = document.createElement('div'); box.setAttribute('data-cui-rpc-signal', 'board'); `+other+`.before(box); box.append(document.createElement('select'), `+other+`); `+other+`.focus(); `+other+`.click()`), poll(`gates.length === 6`))
	if got := ask(t, tab, `[document.querySelector('#other').parentNode.inert, document.querySelector('#other').inert, document.querySelector('#other').previousSibling.inert]`); got != "false,false,true" {
		t.Errorf("around a button that has the focus: %s", got)
	}
	chromedptest.MustDo(t, tab, do(`gates[5]()`), poll(`!`+other+`.previousSibling.inert`), do(other+`.previousSibling.focus(); `+other+`.click()`), poll(`gates.length === 7`))
	if got := ask(t, tab, `[document.activeElement === `+other+`.previousSibling, `+other+`.previousSibling.inert]`); got != "true,false" {
		t.Errorf("a list next to the button keeps the focus, and is inert: %s", got)
	}
	chromedptest.MustDo(t, tab, do(`gates[6]()`), poll(`!`+other+`.ariaBusy`))
	chromedptest.MustDo(t, tab, do(`window.__gofastr.navigate('/shown')`), poll(`view()?.ariaLabel === 'Only shown' && !!el('a').style.left`), press(button), drop(button), poll(`gates.length === 8`))
	if got := ask(t, tab, waits); got != "8,false,false" {
		t.Errorf("on a page where the board is only shown: %s", got)
	}
}

// A drag of a board that left the page, or of a node that left the board, ends
// and sends nothing, also when it goes before the first move.
func TestADragOfWhatIsGone(t *testing.T) {
	t.Parallel()
	_, tab := openBoard(t)
	chromedptest.MustDo(t, tab, do(`hold()`))
	from, port := middleOf(t, tab, `el('b', '`+grip+`')`), middleOf(t, tab, `el('b', '[data-fui-board-out]')`)
	const none, renamed = `document.querySelector('#region').replaceChildren()`, `swap((html) => html.replaceAll('board-out="out"', 'board-out="o"'))`
	const other = `swap((html) => html.replaceAll('board-node="b"', 'board-node="c"').replaceAll('&quot;b&quot;', '&quot;c&quot;'))`
	for _, tc := range []struct {
		at   point
		gone string
	}{{from, none}, {port, none}, {from, other}, {port, other}, {port, renamed}} {
		for _, first := range [][]chromedp.Action[chromedp.Void]{{press(tc.at), drag(tc.at.by(20, 20)), drag(tc.at.by(50, 50)), do(tc.gone)}, {press(tc.at), do(tc.gone)}} {
			chromedptest.MustDo(t, tab, append(first, drag(tc.at.by(52, 50)), drag(tc.at.by(62, 50)))...)
			if got := ask(t, tab, `document.querySelectorAll('.is-joining, .is-held').length`); got != "0" {
				t.Errorf("after %s the drag from %v goes on", tc.gone, tc.at)
			}
			chromedptest.MustDo(t, tab, do(`swap()`), drop(tc.at.by(62, 50)), do(`swap()`))
		}
	}
	if got := ask(t, tab, `[at('b'), document.querySelector('#board').classList.contains('is-joining'), gates.length]`); got != "400 40,false,0" {
		t.Errorf("after the drags the board has %s", got)
	}
	// The pointer comes up on a node that could have taken the wire, and where
	// the board was.
	end := middleOf(t, tab, `el('stuck')`)
	chromedptest.MustDo(t, tab, press(port), drag(port.by(20, 20)), drag(end), do(renamed), drop(end), do(`swap()`),
		press(port), do(renamed), drag(port.by(20, 20)), drag(end), drop(end), do(`swap()`))
	chromedptest.MustDo(t, tab, press(from), drag(from.by(20, 20)), drag(from.by(50, 50)), do(none), drop(from.by(50, 50)), do(`swap()`), poll(frames))
	if got := ask(t, tab, `[at('b'), gates.length]`); got != "400 40,0" {
		t.Errorf("the node, and the requests: %s", got)
	}
}

// What the reader typed in a node stays when the board is replaced, with the
// focus and the caret, unless the server sends something else.
func TestAnUpdateKeepsWhatIsTyped(t *testing.T) {
	t.Parallel()
	_, tab := openBoard(t)
	fields := func(value string) string {
		return `swap((html) => html.replace('Some text', 'Some text<input name="x" type="hidden" value="1"><input name="note" value="` + value + `"><input name="note" value="2"><input type="checkbox" name="on"><select name="pick"><option>1<option>2</select><textarea name="long"></textarea><input type="file" name="file">'))`
	}
	const values = `[...el('b').querySelectorAll('[name]')].map((e) => e.type === 'checkbox' ? e.checked : e.value).join()`
	chromedptest.MustDo(t, tab, do(fields("")), poll(`!!el('b', '[name=note]')`),
		do(`el('b', '[name=on]').checked = true; el('b', '[name=pick]').value = '2'; el('b', '[name=long]').value = 'text'; el('b', '[name=note]').focus()`),
		chromedptest.Send(input.InsertText, input.InsertTextParams{Text: "hello"}), do(`document.activeElement.setSelectionRange(1, 3)`), do(fields("")), poll(`document.activeElement.name === 'note'`))
	if got := ask(t, tab, values+` + ' ' + [document.activeElement.selectionStart, document.activeElement.selectionEnd]`); got != "1,hello,2,true,2,text, 1,3" {
		t.Errorf("after an update the node holds %s", got)
	}
	chromedptest.MustDo(t, tab, do(fields("new")))
	if got := ask(t, tab, values); got != "1,new,2,true,2,text," {
		t.Errorf("after the server changed one the node holds %s", got)
	}
	// Two fields can have one name, and boxes come in another order.
	boxes := func(values ...string) string {
		return `swap((html) => html.replace('Some text', '` + "Some text<input name=\"note\"><input name=\"note\">" + `' + ['` + strings.Join(values, `', '`) + `'].map((v) => '<input type="checkbox" name="to" value="' + v + '">').join('')))`
	}
	chromedptest.MustDo(t, tab, do(boxes("x", "y")), do(`el('b', '[value=x]').checked = true; el('b').querySelectorAll('[name=note]')[1].focus()`), do(boxes("y", "x", "z")))
	if got := ask(t, tab, `[...el('b').querySelectorAll(':checked')].map((e) => e.value) + ' ' + [...el('b').querySelectorAll('[name=note]')].indexOf(document.activeElement)`); got != "x 1" {
		t.Errorf("after the boxes changed places the checked ones, and the field with the focus: %s", got)
	}
}

// Focus that the reader took away stays away.
func TestAnUpdateLeavesTheFocusAlone(t *testing.T) {
	t.Parallel()
	_, tab := openBoard(t)
	chromedptest.MustDo(t, tab, do(`el('b', '`+grip+`').focus()`), do(`swap()`))
	if got := ask(t, tab, `document.activeElement === el('b', '`+grip+`')`); got != "true" {
		t.Error("an update took the focus")
	}
	chromedptest.MustDo(t, tab, do(`document.activeElement.blur()`), do(`swap()`))
	if got := ask(t, tab, `document.activeElement.tagName`); got != "BODY" {
		t.Errorf("an update put the focus on %s", got)
	}
}

// A board opens at a size its own controls can be hit at, though not a small
// button an app puts in a node. Show everything goes as far as it has to, also
// when the view then changes.
func TestShowEverything(t *testing.T) {
	t.Parallel()
	_, tab := openBoard(t)
	far := func(x string) string {
		return `swap((html) => html.replaceAll('id="board', 'id="late').replace('data-fui-board-at="400 240"', 'data-fui-board-at="` + x + ` 240"'))`
	}
	chromedptest.MustDo(t, tab, do(far("5000")))
	if got := ask(t, tab, `[zoom(), all(), [...document.querySelectorAll('[data-fui-board] button')].filter((e) => { const r = e.getBoundingClientRect(); return Math.min(r.width, r.height) < 24; }).map((e) => e.id || e.outerHTML)]`); got != "0.75,2,inside" {
		t.Errorf("the board opens with %s", got)
	}
	// The dots of the grid never come so close that they hide the wires.
	const gap = `parseFloat(view().firstElementChild.style.backgroundSize)`
	if got := ask(t, tab, `(document.querySelector('#late-zoom-in').click(), [zoom(), `+gap+`])`); got != "0.9375,18.75" {
		t.Errorf("after Zoom in, the zoom and the pixels between two dots are %s", got)
	}
	chromedptest.MustDo(t, tab, do(`document.querySelector('#late-zoom-fit').click()`), poll(`all() === 3`))
	if got := ask(t, tab, `[20 * zoom() < 8, `+gap+` >= 8, `+gap+` < 16]`); got != "true,true,true" {
		t.Errorf("at %s the dots are %s pixels apart", ask(t, tab, `zoom()`), ask(t, tab, gap))
	}
	chromedptest.MustDo(t, tab, do(`document.querySelector('#region').style.inlineSize = '600px'`), poll(`view().clientWidth < 610 && all() === 3`))
	was := ask(t, tab, `zoom()`)
	if got := ask(t, tab, `(document.querySelector('#late-zoom-out').click(), zoom())`); got != was {
		t.Errorf("Zoom out goes from %s to %s", was, got)
	}
}

// A node that comes with an update shows, unless the reader chose the place.
func TestANewNodeShows(t *testing.T) {
	t.Parallel()
	_, tab := openBoard(t)
	const none, more = `swap((html) => html.replace('data-fui-board-node="stuck" ', 'hidden '))`, `swap((html) => html.replace('data-fui-board-at="400 240"', 'data-fui-board-at="800 240"'))`
	chromedptest.MustDo(t, tab, do(none), do(more))
	if got := ask(t, tab, `all()`); got != "3" {
		t.Errorf("%s of 3 nodes show", got)
	}
	chromedptest.MustDo(t, tab, do(`document.querySelector('#board-zoom-in').click()`), do(none))
	was := ask(t, tab, `sizes()`)
	chromedptest.MustDo(t, tab, do(more))
	if got := ask(t, tab, `sizes()`); got != was {
		t.Errorf("a new node took the view from %s to %s", was, got)
	}
}

// The reader can look for the end of a wire, and hears what became of it.
func TestAWireWaitsForItsEnd(t *testing.T) {
	t.Parallel()
	const out, in = `[data-fui-board-out]`, `[data-fui-board-in]`
	h, tab := openBoard(t)
	joining := func(when, want string) {
		t.Helper()
		if got := ask(t, tab, `document.querySelector('#board').classList.contains('is-joining')`); got != want {
			t.Errorf("%s: joining is %s", when, got)
		}
	}
	empty := middleOf(t, tab, `el('a')`).by(0, 200)
	chromedptest.MustDo(t, tab, do(`el('b', '`+out+`').focus()`), chromedp.KeyEvent(kb.Enter), do(`document.querySelector('#board-zoom-out').click()`))
	joining("after Zoom out", "true")
	chromedptest.MustDo(t, tab, press(empty), drag(empty.by(-10, 0)), drag(empty.by(-50, 0)), drop(empty.by(-50, 0)))
	joining("after a pan", "true")
	page := middleOf(t, tab, `document.querySelector('h1')`)
	chromedptest.MustDo(t, tab, press(page), drop(page))
	joining("after a click outside the board", "false")
	chromedptest.MustDo(t, tab, do(`el('b', '`+out+`').focus()`), chromedp.KeyEvent(kb.Enter))
	joining("after Enter on the port", "true")
	chromedptest.MustDo(t, tab, press(empty), drop(empty))
	joining("after a click on the board", "false")
	if got := ask(t, tab, `said()`); got != "Stopped. There is no new wire." {
		t.Errorf("the board says %q", got)
	}
	chromedptest.MustDo(t, tab, do(`el('b', '`+out+`').focus()`), chromedp.KeyEvent(kb.Enter), chromedp.KeyEvent(kb.Escape))
	joining("after Escape", "false")

	// The node a wire comes from is no end for it, except by its own port.
	from, own := middleOf(t, tab, `el('b', '`+out+`')`), middleOf(t, tab, `el('b')`)
	chromedptest.MustDo(t, tab, press(from), drag(from.by(20, 20)), drag(own), drop(own))
	joining("after a drop on its own node", "false")
	chromedptest.MustDo(t, tab, do(`el('b', '`+out+`').focus()`), chromedp.KeyEvent(kb.Enter), do(`el('stuck', '`+in+`').focus()`), chromedp.KeyEvent(kb.Enter),
		poll(`document.querySelector('[data-fui-board]').dataset.fuiBoard.includes('["b","out","stuck","in"]') && `+idle))
	if got := h.log() + ": " + ask(t, tab, `said()`); got != "b out stuck in: Second goes to Third." {
		t.Errorf("the server was asked for %s", got)
	}
}

// What is not the board's stays the page's.
func TestWhatTheBoardLeavesAlone(t *testing.T) {
	t.Parallel()
	h, tab := openBoard(t)
	chromedptest.MustDo(t, tab, do(`el('b', '`+grip+`').focus()`))
	for _, more := range []string{"{ altKey: true }", "{ metaKey: true }", "{ isComposing: true }", "{ keyCode: 229 }"} {
		if got := ask(t, tab, `[type('keydown', 'ArrowDown', `+more+`), at('b')]`); got != "true,400 40" {
			t.Errorf("an arrow key with %s: %s", more, got)
		}
	}
	if got := ask(t, tab, `(window.heard = 0, document.body.addEventListener('keydown', () => { heard++; }), type('keydown', 'ArrowDown'), type('keyup', 'ArrowDown'), heard)`); got != "0" {
		t.Error("the page hears a key that moved a node")
	}
	chromedptest.MustDo(t, tab, poll(`el('b').dataset.fuiBoardAt === '400 60' && `+idle))
	const start = `(more) => { window.__gofastr._board.drag = null; view().dispatchEvent(new PointerEvent('pointerdown', { pointerType: 'mouse', isPrimary: true, bubbles: true, ...more })); return !!window.__gofastr._board.drag; }`
	if got := ask(t, tab, `[{}, { isPrimary: false }, { button: 1 }].map(`+start+`)`); got != "true,false,false" {
		t.Errorf("a press, one of a second finger and one of the wheel start a pan: %s", got)
	}
	// This press ended where the page did not see it.
	chromedptest.MustDo(t, tab, do(`(`+start+`)({ pointerId: 99 }); swap()`), poll(frames))
	if got := ask(t, tab, `at('b')`); got != "400 40" {
		t.Errorf("an update after a press that ended elsewhere leaves the node at %s", got)
	}
	from := middleOf(t, tab, `el('b', '`+grip+`')`)
	chromedptest.MustDo(t, tab, do(`hold()`), press(from), drag(from.by(20, 20)))
	if got := ask(t, tab, `el('b').dispatchEvent(new Event('dragstart', { bubbles: true, cancelable: true }))`); got != "false" {
		t.Error("the browser drags a picture in the node")
	}
	chromedptest.MustDo(t, tab, chromedp.KeyEvent(kb.Escape), drop(from.by(20, 20)))
	wheel := func(more string) string {
		return ask(t, tab, `view().dispatchEvent(new WheelEvent('wheel', { deltaY: -1000, cancelable: true, `+more+` })) + ' ' + zoom().toFixed(2)`)
	}
	for more, want := range map[string]string{"": "true 1.00"} {
		if got := wheel(more); got != want {
			t.Errorf("the wheel with %q: %s, want %s", more, got, want)
		}
	}
	if got := wheel("metaKey: true"); got != "false 1.65" {
		t.Errorf("Cmd and the wheel: %s", got)
	}
	if got := wheel("ctrlKey: true"); got != "false 2.00" {
		t.Errorf("past 200%% the wheel zooms to %s", got)
	}
	if got := ask(t, tab, `gates.length`); got != "0" || h.log() != "b to 400 60" {
		t.Errorf("the server was asked for %s, and then %s times more", h.log(), got)
	}
}

// A finger gets larger ports.
func TestPortsForAFinger(t *testing.T) {
	t.Parallel()
	_, tab := openBoard(t)
	const size = `[matchMedia('(pointer: coarse)').matches, ...['[data-fui-board-in]', '[data-fui-board-out]'].map((side) => { const p = el('b', side).getBoundingClientRect(), n = el('b').getBoundingClientRect(); return [p.width, p.height, Math.abs(mid(el('b', side + ' > span')).x - (side.includes('in]') ? n.left : n.right)) <= 1].join(' '); })]`
	if got := ask(t, tab, size); got != "false,32 32 true,32 32 true" {
		t.Errorf("with a mouse the ports are %s", got)
	}
	chromedptest.MustDo(t, tab, chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 1000, Height: 800, DeviceScaleFactor: 1, Mobile: true}),
		chromedptest.Send(emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: true}))
	if got := ask(t, tab, size); got != "true,40 40 true,40 40 true" {
		t.Errorf("with a finger the ports are %s", got)
	}
}

// Nothing on the page holds on to a board that an update replaced, so a long
// session of edits does not fill the memory.
func TestAnOldBoardIsLetGo(t *testing.T) {
	t.Parallel()
	_, tab := openBoard(t)
	port := middleOf(t, tab, `el('b', '[data-fui-board-out]')`)
	chromedptest.MustDo(t, tab, do(`window.old = ['#board', '[data-fui-board-node]', 'canvas'].map((s) => new WeakRef(document.querySelector(s)))`),
		press(port), drag(port.by(20, 20)), drag(port.by(50, 50)), chromedp.KeyEvent(kb.Escape), drop(port.by(50, 50)),
		do(`el('b', '`+grip+`').focus()`), chromedp.KeyEvent(kb.ArrowDown), poll(`el('b').dataset.fuiBoardAt === '400 60' && `+idle), chromedp.KeyEvent(kb.ArrowDown), poll(`el('b').dataset.fuiBoardAt === '400 80' && `+idle))
	for i := 0; i < 20 && ask(t, tab, `old.some((ref) => ref.deref())`) == "true"; i++ {
		chromedptest.MustDo(t, tab, poll(`new Promise((r) => setTimeout(() => r(true), 100))`), chromedptest.Send(heapprofiler.CollectGarbage, cdp.Empty{}))
	}
	if got := ask(t, tab, `old.map((ref) => !!ref.deref())`); got != "false,false,false" {
		t.Errorf("the page still holds the board, a node and the canvas: %s", got)
	}
	// So is one whose place another board takes.
	chromedptest.MustDo(t, tab, do(`window.old = new WeakRef(document.querySelector('canvas')); swap((html) => html.replaceAll('id="board', 'id="late'))`), poll(frames), do(`swap((html) => html.replaceAll('id="board', 'id="later'))`))
	for i := 0; i < 20 && ask(t, tab, `!!old.deref()`) == "true"; i++ {
		chromedptest.MustDo(t, tab, poll(`new Promise((r) => setTimeout(() => r(true), 100))`), chromedptest.Send(heapprofiler.CollectGarbage, cdp.Empty{}))
	}
	if got := ask(t, tab, `[!!old.deref(), document.querySelectorAll('p[role=status].fui-visually-hidden').length]`); got != "false,1" {
		t.Errorf("the page still holds the board before, and speaks for so many: %s", got)
	}
}

// A board in the layout is the same one on the next page.
func TestABoardInTheLayout(t *testing.T) {
	t.Parallel()
	_, tab := openBoard(t)
	chromedptest.MustDo(t, tab, do(`swap((html) => html.replaceAll('id="board', 'id="late'))`), poll(`!!el('a').style.left`),
		do(`window.kept = document.querySelector('#region'); kept.removeAttribute('data-cui-signal'); document.body.append(kept); document.querySelector('#late-zoom-in').click()`))
	const layout = `new DOMMatrix(getComputedStyle(kept.querySelector('[data-fui-board] > div > div > :last-child')).transform).a`
	before := ask(t, tab, layout)
	chromedptest.MustDo(t, tab, do(`window.__gofastr.navigate('/next')`), poll(`view()?.ariaLabel === 'Another' && !!el('a').style.left`),
		do(`window.old = kept.firstElementChild; kept.replaceChildren(old.cloneNode(true))`), poll(frames))
	if got := ask(t, tab, layout); got != before {
		t.Errorf("an update on the next page took the zoom from %s to %s", before, got)
	}
}

// The browser keeps the view of the last 20 boards.
func TestTheBoardsThatAreKept(t *testing.T) {
	t.Parallel()
	_, tab := openBoard(t)
	visit := func(ids ...int) {
		for _, id := range ids {
			chromedptest.MustDo(t, tab, do(fmt.Sprintf(`window.__gofastr.navigate('/record?id=%d')`, id)), poll(fmt.Sprintf(`view()?.ariaLabel === 'Record %d' && !!el('a').style.left`, id)))
		}
	}
	visit(0)
	fitted := ask(t, tab, `zoom()`)
	zoomed := ask(t, tab, `(document.querySelector('#board-zoom-in').click(), zoom())`)
	others := make([]int, 20)
	for i := range others {
		others[i] = i + 1
	}
	visit(append(others[:19:19], 0, 20, 0)...)
	if got := ask(t, tab, `zoom()`); got != zoomed {
		t.Errorf("a board among the last 20 is at zoom %s, want %s", got, zoomed)
	}
	visit(append(others, 0)...)
	if got := ask(t, tab, `zoom()`); got != fitted {
		t.Errorf("after 20 other boards the zoom is %s, want %s", got, fitted)
	}
}
