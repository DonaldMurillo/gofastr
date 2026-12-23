package board_test

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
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
	"github.com/chromedp/cdproto/emulation"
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
	h.asked = append(h.asked, fmt.Sprintf("%s to %v %v", m.Node, m.X, m.Y))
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
	body func() render.HTML
}

func (s screen) RenderCtx(context.Context) render.HTML {
	return ui.Stack(ui.StackConfig{}, ui.PageHeader(ui.PageHeaderConfig{Title: "Board"}),
		html.Div(html.DivConfig{ID: "region", ExtraAttrs: html.Attrs{"data-cui-signal": "board", "data-cui-signal-mode": "html"}}, s.body()))
}

func startHost(t *testing.T) (*host, string) {
	t.Helper()
	h := newHost()
	site := uiapp.NewApp("board-e2e").WithTheme(theme.Default())
	site.RegisterScreen(uiapp.NewScreen("/", &screen{body: h.render}), nil)
	site.RegisterScreen(uiapp.NewScreen("/next", &screen{body: func() render.HTML {
		return board.Render(board.Config{ID: "board", Label: "Another", Nodes: []board.Node{{ID: "a", Label: "Other"}}, Move: interactive.Post("/move")})
	}}), nil)
	for path, nodes := range map[string][]board.Node{"/empty": nil, "/shown": h.nodes} {
		site.RegisterScreen(uiapp.NewScreen(path, &screen{body: func() render.HTML {
			return board.Render(board.Config{ID: "board", Label: "Only shown", Nodes: nodes})
		}}), nil)
	}
	site.RegisterScreen(uiapp.NewScreen("/quiet", &screen{body: func() render.HTML {
		return board.Render(board.Config{ID: "board", Label: "Saved with no answer", Nodes: h.nodes, Move: interactive.Post("/quiet")})
	}}), nil)
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "board-e2e"}))
	app.Router().Post("/move", h.serve(h.move))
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
// node is on the board, mid where an element is in the window, and pixel what
// the drawing holds at the middle of an element. swap puts new markup in.
const helpers = `
	window.el = (node, part) => document.querySelector('[data-fui-board-node="' + node + '"]' + (part ? ' ' + part : ''));
	window.at = (node) => parseFloat(el(node).style.left) + ' ' + parseFloat(el(node).style.top);
	window.view = () => document.querySelector('[data-fui-board] > div');
	window.mid = (e) => { const r = e.getBoundingClientRect(); return { x: r.x + r.width / 2, y: r.y + r.height / 2 }; };
	window.pixel = (e) => {
		const c = document.querySelector('canvas'), r = c.getBoundingClientRect(), k = c.width / r.width, p = mid(e);
		return [...c.getContext('2d').getImageData(Math.floor((p.x - r.x) * k), Math.floor((p.y - r.y) * k), 1, 1).data].join();
	};
	window.swap = (change = (html) => html) => { const r = document.querySelector('#region'); window.__gofastr.setSignal('board', change(window.first)); };
	window.hold = () => { const real = window.__gofastr.fetch || window.fetch; window.gates = []; window.__gofastr.fetch = async (...a) => { if (/move|connect/.test(a[0])) await new Promise((go) => gates.push(go)); return real(...a); }; };
	window.errors = [];
	window.addEventListener('error', (e) => errors.push(e.message));
	window.type = (kind, key, more) => document.activeElement.dispatchEvent(new KeyboardEvent(kind, { key, bubbles: true, cancelable: true, ...more }));
	window.spot = (x, y) => pixel({ getBoundingClientRect: () => new DOMRect(x, y, 0, 0) });
	window.sizes = () => Math.round(view().scrollLeft) + ' ' + Math.round(view().scrollTop);
`

func openBoard(t *testing.T) (*host, context.Context) {
	t.Helper()
	h, base := startHost(t)
	tab := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDo(t, tab,
		chromedptest.Send(emulation.SetFocusEmulationEnabled, emulation.SetFocusEmulationEnabledParams{Enabled: true}),
		chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: "reduce"}}}),
		chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 1000, Height: 800, DeviceScaleFactor: 1}),
		chromedp.Navigate(base+"/"), do(helpers), poll(`!!el('a')?.style.left && !!window.__gofastr.loadedModules.rpc && !!window.__gofastr.loadedModules['canvas-board-edit']`),
		do(`window.first = document.querySelector('#region').innerHTML`))
	t.Cleanup(func() {
		if got := ask(t, tab, `errors`); got != "" {
			t.Errorf("the page reports %s", got)
		}
	})
	return h, tab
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
	idle = `!document.querySelector('[data-fui-board-send][aria-busy]')`
)

// A wire goes from port to port, in the color Go gave it.
func TestWiresMeetTheirPorts(t *testing.T) {
	_, tab := openBoard(t)
	got := ask(t, tab, `pixel(document.querySelector('#middle'))`)
	if got != "255,0,0,255" {
		t.Errorf("the middle of the wire is %s, want red", got)
	}
	start := middleOf(t, tab, `el('a', '[data-fui-board-out=yes] > span')`)
	end := middleOf(t, tab, `el('b', '[data-fui-board-in] > span')`)
	middle := middleOf(t, tab, `document.querySelector('#middle')`)
	if dx, dy := middle.X-(start.X+end.X)/2, middle.Y-(start.Y+end.Y)/2; dx*dx+dy*dy > 4 {
		t.Errorf("the middle is at %v, between %v and %v", middle, start, end)
	}
}

// A node that grows takes its wires along, and a page read from right to left
// keeps its nodes where Go put them.
func TestWiresFollowTheLayout(t *testing.T) {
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
	_, tab := openBoard(t)
	before := middleOf(t, tab, `el('a')`)
	chromedptest.MustDo(t, tab, do(`document.querySelector('#region').hidden = true; swap((html) => html.replaceAll('id="board', 'id="late'))`),
		do(`document.querySelector('#region').hidden = false`), poll(`el('a').getBoundingClientRect().width > 0`),
		poll(`Math.abs(mid(el('a')).x - `+fmt.Sprint(before.X)+`) < 2`))

	// One the reader has not touched stays in the middle of a view that changes.
	const width = `document.querySelector('#region').style.inlineSize = `
	chromedptest.MustDo(t, tab, do(width+`'900px'`), poll(`Math.abs(mid(el('a')).x - `+fmt.Sprint(before.X-50)+`) < 2`),
		press(before.by(0, 200)), drag(before.by(-20, 200)), drag(before.by(-30, 200)), drop(before.by(-30, 200)), poll(`Math.abs(mid(el('a')).x - `+fmt.Sprint(before.X-80)+`) < 2`), do(width+`'1000px'`), poll(`view().clientWidth > 950`))
	if got := middleOf(t, tab, `el('a')`); got != before.by(-80, 0) {
		t.Errorf("a wider view took the reader's place from %v to %v", before.by(-80, 0), got)
	}
}

func TestMovingANode(t *testing.T) {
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
	_, tab := openBoard(t)
	chromedptest.MustDo(t, tab, do(`el('b', '`+grip+`').focus(); for (let i = 0; i < 6; i++) type('keydown', 'ArrowRight', { shiftKey: true })`))
	if got := ask(t, tab, `(({ left, right }, v) => left >= v.left && right <= v.right)(el('b').getBoundingClientRect(), view().getBoundingClientRect())`); got != "true" {
		t.Error("the node left the view and the view stayed")
	}
	chromedptest.MustDo(t, tab, do(`type('keyup', 'ArrowRight')`), poll(`el('b').dataset.fuiBoardAt === '900 40' && `+idle))
	if got := ask(t, tab, `at('b')`); got != "900 40" {
		t.Errorf("the server put the node at 900 40 and it shows at %s", got)
	}
	chromedptest.MustDo(t, tab, do(`window.__gofastr.navigate('/quiet')`), poll(`location.pathname === '/quiet' && !!el('a')?.style.left`),
		do(`el('a', '`+grip+`').focus()`), chromedp.KeyEvent(kb.ArrowDown), poll(`!!document.querySelector('[data-fui-board-send]')`), poll(idle))
	if got := ask(t, tab, `at('a')`); got != "40 60" {
		t.Errorf("after an answer without a board the node is at %s", got)
	}
}

func TestARefusedMoveGoesBack(t *testing.T) {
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
	h, tab := openBoard(t)
	from := middleOf(t, tab, `el('b', '`+grip+`')`)
	chromedptest.MustDo(t, tab, press(from), drag(from.by(50, 50)), chromedp.KeyEvent(kb.Escape))
	if got := ask(t, tab, `at('b')`); got != "400 40" {
		t.Errorf("after Escape the node is at %s", got)
	}
	chromedptest.MustDo(t, tab, drop(from.by(50, 50)), press(from), drag(from.by(50, 50)),
		do(`swap((html) => html.replaceAll('board-node="b"', 'board-node="c"').replaceAll('&quot;b&quot;', '&quot;c&quot;'))`), drag(from.by(60, 60)), drop(from.by(60, 60)))
	if got := ask(t, tab, `at('c')`); got != "400 40" || h.log() != "" {
		t.Errorf("the new node is at %s, and the server was asked %q", got, h.log())
	}
	chromedptest.MustDo(t, tab, do(`swap()`))
	if got := ask(t, tab, `at('b')`); got != "400 40" {
		t.Errorf("the node comes back at %s", got)
	}
}

// A press that shakes moves nothing, and neither does a drag whose end the page
// did not see.
func TestAShakyPressMovesNothing(t *testing.T) {
	h, tab := openBoard(t)
	from := middleOf(t, tab, `el('b', '`+grip+`')`)
	chromedptest.MustDo(t, tab, do(`swap((html) => html.replace('data-fui-board-at="400 40"', 'data-fui-board-at="404 40"'))`),
		press(from), drag(from.by(2, 2)), drop(from.by(2, 2)), press(from), drag(from.by(50, 50)), mouse(input.DispatchMouseEventTypeMouseMoved, from.by(60, 60), 0),
		press(from), drag(from.by(50, 50)), do(`document.dispatchEvent(new PointerEvent('pointercancel', { pointerId: 1 }))`), drag(from.by(60, 60)), drop(from.by(60, 60)),
		chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMousePressed, X: from.X, Y: from.Y, Button: input.MouseButtonRight, Buttons: 2, ClickCount: 1}),
		chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMouseMoved, X: from.X + 50, Y: from.Y + 50, Button: input.MouseButtonRight, Buttons: 2}),
		chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMouseReleased, X: from.X + 50, Y: from.Y + 50, Button: input.MouseButtonRight, ClickCount: 1}))
	if got := ask(t, tab, `at('b')`); got != "404 40" || h.log() != "" {
		t.Errorf("the node is at %s, and the server was asked %q", got, h.log())
	}
}

// A drag goes on over an iframe, which gets the events of its own place.
func TestADragCrossesAFrame(t *testing.T) {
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
	h, tab := openBoard(t)
	chromedptest.MustDo(t, tab, do(`el('b', '`+grip+`').focus()`),
		do(`type('keydown', 'ArrowRight'); type('keydown', 'ArrowRight'); type('keydown', 'ArrowDown', { shiftKey: true });`))
	if got := ask(t, tab, `at('b') + ' ' + document.querySelector('#board > [role=status]').textContent`); got != "440 140 Second is 440 across and 140 down." {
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
	const out, in = `[data-fui-board-out]`, `[data-fui-board-in]`
	h, tab := openBoard(t)
	from, to := middleOf(t, tab, `el('b', '`+out+`')`), middleOf(t, tab, `el('stuck', '`+in+`')`)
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
	from, to = middleOf(t, tab, `el('a', '[data-fui-board-out=no]')`), middleOf(t, tab, `el('stuck')`)
	chromedptest.MustDo(t, tab, press(from), drag(from.by(20, 20)), drag(to), drop(to), poll(`document.querySelector('[data-fui-board]').dataset.fuiBoard.includes('["a","no","stuck","in"]')`))

	// Two presses, as a keyboard makes them.
	chromedptest.MustDo(t, tab, do(`el('a', '[data-fui-board-out=no]').focus()`), chromedp.KeyEvent(kb.Enter))
	if got := ask(t, tab, `document.querySelector('#board > [role=status]').textContent`); got != "Choose what First goes to. Escape stops." {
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
	_, tab := openBoard(t)
	node := `el('b', '` + grip + `')`
	near := func(what string, a, b point) {
		t.Helper()
		if dx, dy := a.X-b.X, a.Y-b.Y; dx*dx+dy*dy > 4 {
			t.Errorf("%s: it moved from %v to %v", what, a, b)
		}
	}
	zoom := `new DOMMatrix(getComputedStyle(view().firstElementChild.lastElementChild).transform).a`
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

	const frames = `new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => r(true))))`
	chromedptest.MustDo(t, tab, do(`view().scrollLeft -= 7`), poll(frames))
	// The wheel scrolls, also under a node on its way.
	chromedptest.MustDo(t, tab, press(at.by(-80, -60)), drag(at.by(-70, -50)))
	was := ask(t, tab, `at('b')`)
	chromedptest.MustDo(t, tab, chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMouseWheel, X: at.X - 70, Y: at.Y - 50, DeltaX: 0.01, DeltaY: 60}),
		poll(`at('b') !== '`+was+`'`), chromedp.KeyEvent(kb.Escape), drop(at.by(-70, -50)))
	if got := ask(t, tab, `Math.round(`+zoom+` * 10)`); got != "18" {
		t.Errorf("the wheel zoomed to %s tenths", got)
	}

	before := ask(t, tab, zoom+` + ' ' + sizes()`)
	chromedptest.MustDo(t, tab, do(`swap()`))
	if got := ask(t, tab, zoom+` + ' ' + sizes()`); got != before {
		t.Errorf("an update took the view from %s to %s", before, got)
	}
	chromedptest.MustDo(t, tab, do(`view().scrollLeft -= 5; document.querySelector('#region').replaceChildren()`),
		poll(frames), do(`swap()`))
	if got := ask(t, tab, zoom+` + ' ' + sizes()`); got != before {
		t.Errorf("a board that was away took the view from %s to %s", before, got)
	}
	chromedptest.MustDo(t, tab, do(`window.__gofastr.navigate('/next')`), poll(`location.pathname === '/next' && !!el('a')?.style.left`),
		chromedp.NavigateBack(), poll(`location.pathname === '/' && !!el('b')?.style.left`))
	if got := ask(t, tab, zoom+` + ' ' + sizes()`); got != before {
		t.Errorf("another page and back took the view from %s to %s", before, got)
	}

	chromedptest.MustDo(t, tab, do(`document.querySelector('#board-zoom-fit').click()`))
	if got := ask(t, tab, `[...document.querySelectorAll('[data-fui-board-node]')].every((n) => { const a = n.getBoundingClientRect(), v = view().getBoundingClientRect(); return a.left >= v.left && a.right <= v.right && a.top >= v.top && a.bottom <= v.bottom; })`); got != "true" {
		t.Error("Show everything leaves a node out of the view")
	}
	chromedptest.MustDo(t, tab, do(`for (let i = 0; i < 20; i++) document.querySelector('#board-zoom-out').click()`))
	if got := ask(t, tab, zoom+` + ' ' + document.querySelector('#board > [role=status]').textContent`); got != "0.25 25%" {
		t.Errorf("zoomed all the way out the board is at %s", got)
	}
}

// A finger on a node or beside it scrolls the board, and one on a title or a
// port moves them.
func TestTouch(t *testing.T) {
	_, tab := openBoard(t)
	if got := ask(t, tab, `(el('b', 'p:not(.board-title)').dispatchEvent(new PointerEvent('pointerdown', { pointerType: 'touch', isPrimary: true, bubbles: true })), window.__gofastr._board.drag)`); got != "null" {
		t.Error("a finger beside the title takes hold of the node")
	}
	if got := ask(t, tab, `[view(), el('b'), el('b', '`+grip+`'), el('b', '[data-fui-board-out]')].map((e) => getComputedStyle(e).touchAction)`); got != "auto,auto,none,none" {
		t.Errorf("the view, a node, its title and its port let a finger do %s", got)
	}
}

func TestAxe(t *testing.T) {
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
