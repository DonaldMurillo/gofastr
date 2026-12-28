package board_test

import (
	"context"
	"encoding/json"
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

type (
	action = chromedp.Action[chromedp.Void]
	point  struct{ X, Y float64 }
	host   struct {
		mu    sync.Mutex
		nodes []board.Node
		wires []board.Wire
		asked []string
	}
	fields struct {
		mu   sync.Mutex
		text string
		b    float64
		log  []string
	}
	screen struct {
		component.ContextOnly
		body func(context.Context) render.HTML
	}
	opened struct {
		component.ContextOnly
		h *host
	}
	page struct {
		t   *testing.T
		h   *host
		f   *fields
		tab context.Context
	}
	swapped struct{ what, from, does, to, want string }
)

const (
	grip    = `[data-fui-board-grip]`
	frames  = `new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => r(true))))`
	idle    = `!document.querySelector('[data-fui-board-send][aria-busy]')`
	textJS  = `el('a', 'input').value`
	person  = `[el('c', '[role=combobox]').value, el('c', '[type=hidden]').value]`
	pause   = `new Promise((r) => setTimeout(() => r(true), 500))`
	late    = `window.late = (text) => { let to; const a = new Response(new ReadableStream({ start: (it) => { to = it; } }), { headers: { 'Content-Type': 'text/html' } }); a.end = () => { to.enqueue(new TextEncoder().encode(text)); to.close(); }; return a; }; `
	helpers = `
	window.el = (node, part) => document.querySelector('[data-fui-board-node="' + node + '"]' + (part ? ' ' + part : ''));
	window.at = (node) => parseFloat(el(node).style.left) + ' ' + parseFloat(el(node).style.top);
	window.view = () => document.querySelector('[data-fui-board] > div');
	window.mid = (e) => { const r = e.getBoundingClientRect(); return { x: r.x + r.width / 2, y: r.y + r.height / 2 }; };
	window.pixel = (e) => {
		const c = document.querySelector('canvas'), r = c.getBoundingClientRect(), k = c.width / r.width, p = mid(e);
		const { data } = c.getContext('2d').getImageData(Math.floor((p.x - r.x) * k) - 1, Math.floor((p.y - r.y) * k) - 1, 3, 3);
		return Array.from({ length: 9 }, (_, i) => data.slice(4 * i, 4 * i + 4)).sort((a, b) => b[3] - a[3])[0].join();
	};
	window.swap = (change = (html) => html) => { window.__gofastr.setSignal('board', change(window.first)); };
	window.hold = (late) => {
		const real = window.real ||= window.__gofastr.fetch, send = (url, how) => real(url, how).finally(() => { answers++; });
		window.gates = []; window.answers = 0;
		window.__gofastr.fetch = async (url, how) => {
			if (!/move|connect|other|text/.test(url)) return real(url, how);
			const answer = late && await send(url, how);
			const said = await new Promise((go, no) => { gates.push(go); how.signal?.addEventListener('abort', () => no(how.signal.reason)); });
			return said || answer || send(url, how);
		};
	};
	window.refusal = () => new Response('{"error": "no"}', { status: 422, headers: { 'Content-Type': 'application/json' } });
	window.fire = (id) => { window.__gofastr.dispatchRPC(document.querySelector(id)); };
	window.errors = []; window.addEventListener('error', (e) => errors.push(e.message));
	window.type = (kind, key, more) => document.activeElement.dispatchEvent(new KeyboardEvent(kind, { key, bubbles: true, cancelable: true, ...more }));
	window.spot = (x, y) => pixel({ getBoundingClientRect: () => new DOMRect(x, y, 0, 0) });
	window.said = () => [...document.querySelectorAll('p[role=status].fui-visually-hidden')].map((e) => e.textContent).join();
	window.zoom = () => new DOMMatrix(getComputedStyle(view().firstElementChild.lastElementChild).transform).a;
	window.all = () => { const v = view().getBoundingClientRect(); return [...document.querySelectorAll('[data-fui-board-node]')].filter((n) => { const a = n.getBoundingClientRect(); return a.left >= v.left && a.right <= v.right && a.top >= v.top && a.bottom <= v.bottom; }).length; };
	window.meets = () => { const m = mid(document.querySelector('#middle')), a = mid(el('a', '[data-fui-board-out=yes] > span')), b = mid(el('b', '[data-fui-board-in] > span')); return Math.hypot(m.x - (a.x + b.x) / 2, m.y - (a.y + b.y) / 2) < 2; };
	window.sizes = () => Math.round(view().scrollLeft) + ' ' + Math.round(view().scrollTop);`
)

func newHost() *host {
	in, out := []board.Port{{ID: "in"}}, []board.Port{{ID: "out"}}
	return &host{
		nodes: []board.Node{
			{ID: "a", Label: "First", X: 40, Y: 40, Out: []board.Port{{ID: "yes", Label: "yes"}, {ID: "no", Label: "no"}}, Body: ui.Button(ui.ButtonConfig{ID: "inside", Label: "Inside", Size: ui.ButtonSizeSmall})},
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
	return board.Render(board.Config{ID: "board", Label: "Three steps", Nodes: h.nodes, Wires: h.wires, Move: interactive.Post("/move").OnSuccess(say), Connect: interactive.Get("/connect").OnSuccess(say)})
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
func htmlReply(w http.ResponseWriter, body render.HTML) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(body))
}
func (h *host) serve(change func(*http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := change(r); err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		htmlReply(w, h.render())
	}
}
func (h *host) log() string { h.mu.Lock(); defer h.mu.Unlock(); return strings.Join(h.asked, ", ") }
func ofRecord(q url.Values) string {
	return url.Values{"id": q["id"], "own": q["own"], "signal": q["signal"]}.Encode()
}
func (h *host) record(q url.Values) render.HTML {
	id, say := q.Get("id"), interactive.SetSignal("opened"+q.Get("signal"))
	h.mu.Lock()
	defer h.mu.Unlock()
	return board.Render(board.Config{ID: "board" + q.Get("own"), Label: "Opened " + id, Nodes: h.nodes,
		Move: interactive.Post("/opened/move?"+ofRecord(q)).OnSuccess(say, interactive.PushState("/pane?moved&id="+id)), Connect: interactive.Get("/connect").OnSuccess(say)})
}
func (s screen) RenderCtx(ctx context.Context) render.HTML {
	return ui.Stack(ui.StackConfig{}, ui.PageHeader(ui.PageHeaderConfig{Title: "Board"}),
		html.Div(html.DivConfig{ID: "region", ExtraAttrs: html.Attrs{"data-cui-signal": "board", "data-cui-signal-mode": "html"}}, s.body(ctx)),
		ui.Button(ui.ButtonConfig{ID: "other", Label: "Other", ExtraAttrs: interactive.Get("/other").OnSuccess(interactive.SetSignal("board")).Attrs()}),
		ui.Button(ui.ButtonConfig{ID: "more", Label: "More", ExtraAttrs: interactive.Get("/other").OnSuccess(interactive.SetSignal("board")).Attrs()}))
}
func (o opened) RenderCtx(ctx context.Context) render.HTML {
	q := uiapp.QueryFromContext(ctx)
	return html.Div(html.DivConfig{ID: "opened"},
		ui.Button(ui.ButtonConfig{ID: "undo", Label: "Undo", ExtraAttrs: interactive.Get("/opened/other?" + ofRecord(q)).OnSuccess(interactive.SetSignal("opened" + q.Get("signal"))).Attrs()}),
		html.Link(html.LinkConfig{ID: "again", Href: "/pane?again&id=" + q.Get("id"), Text: "Again"}), html.Link(html.LinkConfig{ID: "next", Href: "/pane?id=2", Text: "Next"}),
		html.Div(html.DivConfig{ExtraAttrs: html.Attrs{"data-cui-signal": "opened" + q.Get("signal"), "data-cui-signal-mode": "html"}}, o.h.record(q)))
}

func serveSite(t *testing.T, name string, build func(*uiapp.App, *framework.App)) string {
	t.Helper()
	site, app := uiapp.NewApp(name).WithTheme(theme.Default()), framework.NewApp(framework.WithConfig(framework.AppConfig{Name: name}))
	build(site, app)
	app.Mount(uihost.New(site))
	srv := httptest.NewServer(app.Router())
	t.Cleanup(srv.Close)
	return srv.URL
}

func startHost(t *testing.T) (*host, string) {
	t.Helper()
	h := newHost()
	return h, serveSite(t, "board-e2e", func(site *uiapp.App, app *framework.App) {
		pg := func(path string, cfg func(url.Values) board.Config) {
			site.RegisterScreen(uiapp.NewScreen(path, &screen{body: func(ctx context.Context) render.HTML {
				c := cfg(uiapp.QueryFromContext(ctx))
				c.ID = "board"
				return board.Render(c)
			}}), nil)
		}
		site.RegisterScreen(uiapp.NewScreen("/", &screen{body: func(context.Context) render.HTML { return h.render() }}), nil)
		pg("/next", func(url.Values) board.Config {
			return board.Config{Label: "Another", Nodes: []board.Node{{ID: "a", Label: "Other"}}, Move: interactive.Post("/move")}
		})
		pg("/record", func(q url.Values) board.Config {
			return board.Config{Label: "Record " + q.Get("id"), Nodes: h.nodes, Move: interactive.Post("/move?id=" + q.Get("id")).OnSuccess(interactive.SetSignal("board"))}
		})
		site.RegisterScreen(uiapp.NewScreen("/none", &screen{body: func(context.Context) render.HTML {
			return html.Div(html.DivConfig{}, html.Link(html.LinkConfig{ID: "to-1", Href: "/pane?id=1", Text: "No board"}), html.Link(html.LinkConfig{ID: "to-2", Href: "/pane?id=2", Text: "Nor here"}))
		}}), nil)
		site.Register("/pane", &opened{h: h}, nil, uiapp.InterceptFrom("/none", uiapp.ScreenDrawer))
		pg("/empty", func(url.Values) board.Config { return board.Config{Label: "Only shown"} })
		pg("/shown", func(url.Values) board.Config { return board.Config{Label: "Only shown", Nodes: h.nodes} })
		pg("/quiet", func(url.Values) board.Config {
			return board.Config{Label: "Saved with no answer", Nodes: h.nodes, Move: interactive.Post("/quiet")}
		})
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
			htmlReply(w, h.record(r.URL.Query()))
		}))
		app.Router().Get("/opened/other", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { htmlReply(w, h.record(r.URL.Query())) }))
		app.Router().Get("/connect", h.serve(h.connect))
		app.Router().Post("/quiet", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	})
}

func (f *fields) did(format string, a ...any) { f.log = append(f.log, fmt.Sprintf(format, a...)) }
func (f *fields) said() string                { f.mu.Lock(); defer f.mu.Unlock(); return strings.Join(f.log, ", ") }
func (f *fields) draw() render.HTML {
	f.mu.Lock()
	defer f.mu.Unlock()
	ans, people := interactive.SetSignal("board"), []ui.PickerOption{{Value: "1", Label: "Ada"}, {Value: "2", Label: "Ben"}}
	return board.Render(board.Config{ID: "board", Label: "Fields", Move: interactive.Post("/move").OnSuccess(ans), Nodes: []board.Node{
		{ID: "a", Label: "First", X: 40, Y: 40, Body: interactive.LiveSearch(html.Div(html.DivConfig{}, html.Input(html.InputConfig{Type: "text", Name: "text", Value: f.text, ExtraAttrs: html.Attrs{"aria-label": "Text"}})), interactive.Post("/text").OnSuccess(ans), 300)},
		{ID: "b", Label: "Second", X: 400, Y: f.b, Body: html.Input(html.InputConfig{Type: "text", Name: "plain", ExtraAttrs: html.Attrs{"aria-label": "Plain"}})},
		{ID: "c", Label: "Third", X: 40, Y: 240, Body: html.Form(html.FormConfig{Method: "post", Action: "/person"}, ui.Picker(ui.PickerConfig{Name: "person", Label: "Person", Value: "1", ValueLabel: "Ada", Endpoint: "/people", Options: people}))},
	}})
}

func openFields(t *testing.T) page {
	t.Helper()
	f := &fields{b: 40}
	base := serveSite(t, "board-fields", func(site *uiapp.App, app *framework.App) {
		site.RegisterScreen(uiapp.NewScreen("/", &screen{body: func(context.Context) render.HTML { return f.draw() }}), nil)
		answer := func(change func(*http.Request) error) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				f.mu.Lock()
				err := change(r)
				f.mu.Unlock()
				if err != nil {
					http.Error(w, err.Error(), http.StatusUnprocessableEntity)
					return
				}
				htmlReply(w, f.draw())
			})
		}
		app.Router().Post("/move", answer(func(r *http.Request) error {
			m, err := board.Moved(r)
			f.b = m.Y
			f.did("%s to %v", m.Node, m.Y)
			return err
		}))
		app.Router().Post("/text", answer(func(r *http.Request) error {
			var in struct{ Text string }
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				return err
			}
			f.did("%q", in.Text)
			if strings.HasPrefix(in.Text, "no") {
				return fmt.Errorf("refused")
			}
			f.text = in.Text
			return nil
		}))
		app.Router().Get("/other", answer(func(*http.Request) error { f.did("other"); return nil }))
	})
	p := openPage(t, base+"/")
	p.f = f
	return p
}

func do(js string) action { return chromedp.Evaluate[chromedp.Void](js) }
func poll(js string) action {
	return chromedp.Poll[chromedp.Void](js, chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(10*time.Second))
}
func write(s string) action {
	return chromedptest.Send(input.InsertText, input.InsertTextParams{Text: s})
}
func step(node, key string) action {
	return do(fmt.Sprintf("el('%s', '%s').focus(); type('keydown', '%s'); type('keyup', '%[3]s')", node, grip, key))
}
func click(id string) action { return do(`document.querySelector('#` + id + `').click()`) }
func showsRecord(id string) action {
	return poll(`view()?.ariaLabel === 'Opened ` + id + `' && !!el('a').style.left`)
}
func (p point) by(x, y float64) point { return point{p.X + x, p.Y + y} }
func mouse(kind input.DispatchMouseEventType, p point, buttons int64) action {
	btn := input.MouseButtonNone
	if kind != input.DispatchMouseEventTypeMouseMoved || buttons > 0 {
		btn = input.MouseButtonLeft
	}
	return chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: kind, X: p.X, Y: p.Y, Button: btn, Buttons: buttons, ClickCount: 1})
}
func press(p point) action { return mouse(input.DispatchMouseEventTypeMousePressed, p, 1) }
func drag(p point) action  { return mouse(input.DispatchMouseEventTypeMouseMoved, p, 1) }
func drop(p point) action  { return mouse(input.DispatchMouseEventTypeMouseReleased, p, 0) }
func dragDrop(pts ...point) []action {
	out := []action{press(pts[0])}
	for _, q := range pts[1:] {
		out = append(out, drag(q))
	}
	return append(out, drop(pts[len(pts)-1]))
}

func openPage(t *testing.T, addr string) page {
	t.Helper()
	p := page{t: t, tab: chromedptest.Context(t, chromedptest.Timeout(60*time.Second))}
	p.do(chromedptest.Send(emulation.SetFocusEmulationEnabled, emulation.SetFocusEmulationEnabledParams{Enabled: true}),
		chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: "reduce"}}}),
		chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 1000, Height: 800, DeviceScaleFactor: 1}),
		chromedp.Navigate(addr), do(helpers), poll(`!!el('a')?.style.left && !!window.__gofastr.loadedModules.rpc && (!document.querySelector('[data-fui-board-edit]') || !!window.__gofastr.loadedModules['canvas-board-edit'])`),
		do(`window.first = document.querySelector('#region').innerHTML`))
	t.Cleanup(func() { p.eq(`errors`, "") })
	return p
}
func openBoard(t *testing.T) page {
	t.Helper()
	h, base := startHost(t)
	p := openPage(t, base+"/")
	p.h = h
	return p
}
func openPane(t *testing.T) page {
	t.Helper()
	return openBoard(t).do(do(`window.__gofastr.navigate('/none')`), poll(`location.pathname === '/none' && !!document.querySelector('#to-1')`), click("to-1"), showsRecord("1"))
}
func openSent(t *testing.T) page {
	t.Helper()
	return openBoard(t).do(do(`window.put = (v) => window.__gofastr.setSignal('board', page(v)); window.reply = (v) => new Response(page(v), { headers: { 'Content-Type': 'text/html; charset=utf-8' } }); window.one = (n) => el('b', '[name=' + n + ']')`))
}
func (p page) do(a ...action) page { p.t.Helper(); chromedptest.MustDo(p.t, p.tab, a...); return p }
func (p page) ask(js string) (got string) {
	p.t.Helper()
	p.do(chromedptest.EvalInto(`String(`+js+`)`, &got))
	return got
}
func (p page) eq(js, want string) page {
	p.t.Helper()
	if got := p.ask(js); got != want {
		p.t.Errorf("%s = %q, want %q", js, got, want)
	}
	return p
}
func (p page) logEq(want string) page {
	p.t.Helper()
	got := p.h.log()
	if got != want {
		p.t.Errorf("log = %q, want %q", got, want)
	}
	return p
}
func (p page) mid(js string) (pt point) {
	p.t.Helper()
	p.do(chromedptest.EvalInto(`mid(`+js+`)`, &pt))
	return pt
}
func (p page) gc(expr string) page {
	p.t.Helper()
	for i := 0; i < 20 && p.ask(expr) == "true"; i++ {
		p.do(poll(`new Promise((r) => setTimeout(() => r(true), 100))`), chromedptest.Send(heapprofiler.CollectGarbage, cdp.Empty{}))
	}
	return p.eq(expr, "false")
}
func (p page) visitRecord(id string) page {
	p.t.Helper()
	return p.do(do(`window.__gofastr.navigate('/record?id=`+id+`')`), poll(`view()?.ariaLabel === 'Record `+id+`' && !!el('a').style.left`))
}
func (p page) down(id string) page {
	return p.do(do(`el('`+id+`', '`+grip+`').focus()`), chromedp.KeyEvent(kb.ArrowDown))
}

func TestWiresMeetTheirPorts(t *testing.T) {
	chromedptest.Parallel(t)
	p := openBoard(t).eq(`pixel(document.querySelector('#middle'))`, "255,0,0,255").eq(`meets()`, "true")
	const middle = `Object.values(mid(document.querySelector('#middle')))`
	before := p.ask(middle)
	p.do(do(`swap((html) => [['b', 'a&#10;out&#10;yes', 'a\\nout\\nyes'], ['yes', 'yes&#10;in&#10;in', 'yes\\nin\\nin']].reduce((h, [id, attr, js]) => h.replace('-node="' + id + '"', '-node="' + attr + '"').replace('-out="' + id + '"', '-out="' + attr + '"').replace('&quot;' + id + '&quot;', '&quot;' + js + '&quot;'), html))`))
	p.eq(`[document.querySelectorAll('[data-fui-board-node^="a\\a "], [data-fui-board-out^="yes\\a "]').length, `+middle+`]`, "2,"+before)
}

func TestWiresFollowTheLayout(t *testing.T) {
	chromedptest.Parallel(t)
	p := openBoard(t)
	before := p.ask(`mid(document.querySelector('#middle')).y`)
	p.do(do(`document.querySelector('#inside').style.blockSize = '200px'`), poll(`mid(document.querySelector('#middle')).y > `+before+` + 20`)).
		eq(`pixel(document.querySelector('#middle'))`, "255,0,0,255").
		do(do(`document.documentElement.dir = 'rtl'; swap()`)).
		eq(`getComputedStyle(el('b')).direction + ' ' + (mid(el('a')).x < mid(el('b')).x)`, "rtl true").
		eq(`pixel(document.querySelector('#middle'))`, "255,0,0,255").
		do(do(`for (let i = 0; i < 3; i++) document.querySelector('#board-zoom-in').click()`))
	where := p.mid(`document.querySelector('#middle')`)
	empty := where.by(0, 160)
	p.do(dragDrop(empty, empty.by(-10, 0), empty.by(-60, 0))...)
	if got := p.mid(`document.querySelector('#middle')`); math.Abs(got.X-where.X+60) > 2 {
		t.Errorf("rtl pan: %v -> %v", where, got)
	}
}

func TestAnUpdateMovesANode(t *testing.T) {
	chromedptest.Parallel(t)
	p := openBoard(t)
	move := func(want string) {
		p.do(do(`swap(); window.start = ''`), poll(`at('b') === '400 40'`),
			do(`swap((h) => h.replace('data-fui-board-at="400 40"', 'data-fui-board-at="500 90"')); requestAnimationFrame(() => { window.start = at('b'); })`), poll(`!!window.start`)).eq(`window.start`, want)
	}
	move("500 90")
	p.do(chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{}))
	move("400 40")
	p.do(poll(`at('b') === '500 90'`))
}

func TestAHiddenBoardIsFittedWhenItShows(t *testing.T) {
	chromedptest.Parallel(t)
	p := openBoard(t)
	before := p.mid(`el('a')`)
	p.do(do(`document.querySelector('#region').hidden = true; swap((h) => h.replaceAll('id="board', 'id="late'))`),
		do(`document.querySelector('#region').hidden = false`), poll(`el('a').getBoundingClientRect().width > 0`), poll(`Math.abs(mid(el('a')).x - `+fmt.Sprint(before.X)+`) < 2`))
	was := p.ask(`mid(el('a')).x`)
	p.do(do(`document.querySelector('#region').replaceChildren()`), poll(frames), do(`swap((h) => h.replaceAll('id="board', 'id="late')); queueMicrotask(() => { window.back = mid(el('a')).x; })`)).eq(`back`, was)
	const w = `document.querySelector('#region').style.inlineSize = `
	p.do(do(w+`'900px'`), poll(`Math.abs(mid(el('a')).x - `+fmt.Sprint(before.X-50)+`) < 2`)).
		do(dragDrop(before.by(0, 200), before.by(-20, 200), before.by(-30, 200))...).
		do(poll(`Math.abs(mid(el('a')).x - `+fmt.Sprint(before.X-80)+`) < 2`), do(w+`'1000px'`), poll(`view().clientWidth > 950`), poll(frames))
	if got := p.mid(`el('a')`); got != before.by(-80, 0) {
		t.Errorf("wider view moved node to %v, want %v", got, before.by(-80, 0))
	}
}

func TestMovingANode(t *testing.T) {
	chromedptest.Parallel(t)
	p := openBoard(t)
	from := p.mid(`el('b', '` + grip + `')`)
	p.do(press(from), drag(from.by(20, 20)), drag(from.by(43, 58))).eq(`at('b') + ' ' + pixel(document.querySelector('#middle'))`, "440 100 255,0,0,255").
		do(do(`hold()`), drop(from.by(43, 58)), poll(`gates.length === 1`)).eq(`at('b')`, "440 100").
		do(do(`gates[0]()`), poll(`el('b').dataset.fuiBoardAt === '440 100'`)).logEq("b to 440 100")
	from = p.mid(`el('b', '` + grip + `')`)
	p.do(dragDrop(from, from.by(20, 20), from)...)
	text, btn := p.mid(`el('b', 'p:not(.board-title, .board-goes)')`), p.mid(`document.querySelector('#inside')`)
	p.do(dragDrop(btn, btn.by(50, 50))...).do(press(text), drag(text.by(0, 50))).
		eq(`[getSelection(), el('b').dispatchEvent(new Event('selectstart', { bubbles: true, cancelable: true }))]`, ",false").
		do(drop(text.by(0, 50)), poll(`gates.length === 2`), do(`gates[1]()`), poll(`el('b').dataset.fuiBoardAt === '440 150'`)).logEq("b to 440 100, b to 440 150")
}

func TestTheServerPutsTheNode(t *testing.T) {
	chromedptest.Parallel(t)
	p := openBoard(t).do(do(`el('b', '`+grip+`').focus(); for (let i = 0; i < 6; i++) type('keydown', 'ArrowRight', { shiftKey: true })`)).
		eq(`(({ left, right }, v) => left >= v.left && right <= v.right)(el('b').getBoundingClientRect(), view().getBoundingClientRect())`, "true").
		do(do(`type('keyup', 'ArrowRight')`), poll(`el('b').dataset.fuiBoardAt === '900 40' && `+idle)).eq(`at('b')`, "900 40").
		do(do(`window.__gofastr.navigate('/quiet')`), poll(`view()?.ariaLabel === 'Saved with no answer' && !!el('a').style.left`))
	p.down("a").do(poll(`!!document.querySelector('[data-cui-rpc="/quiet"]')`), poll(idle)).eq(`at('a')`, "40 60")
}

func TestARefusedMoveGoesBack(t *testing.T) {
	chromedptest.Parallel(t)
	p := openBoard(t)
	from := p.mid(`el('stuck', '` + grip + `')`)
	p.do(dragDrop(from, from.by(50, 50))...).do(poll(`at('stuck') === '400 240'`)).
		do(dragDrop(from, from.by(60, 60))...).do(poll(`at('stuck') === '400 240'`)).
		logEq("stuck to 450 290, stuck to 460 300").eq(`document.querySelectorAll('[data-fui-board-send]').length`, "1").
		do(do(`swap((h) => h.replace(/<template>.*<\/template>/s, '<template></template>'))`), poll(`!!el('a')?.style.left`))
	p.down("a").eq(`at('a')`, "40 40")
}

func TestADragThatEndsInNothing(t *testing.T) {
	chromedptest.Parallel(t)
	p := openBoard(t)
	from := p.mid(`el('b', '` + grip + `')`)
	p.do(do(`hold()`), press(from), drag(from.by(50, 50)), chromedp.KeyEvent(kb.Escape)).eq(`at('b')`, "400 40").
		do(drop(from.by(50, 50)), press(from)).eq(`type('keydown', 'Escape')`, "true").
		do(drop(from), press(from), drag(from.by(50, 50)), do(`swap((h) => h.replaceAll('board-node="b"', 'board-node="c"').replaceAll('&quot;b&quot;', '&quot;c&quot;'))`), drag(from.by(60, 60)), drop(from.by(60, 60)), poll(frames)).
		eq(`[at('c'), gates.length]`, "400 40,0").do(do(`swap()`)).eq(`at('b')`, "400 40")
}

func TestAShakyPressMovesNothing(t *testing.T) {
	chromedptest.Parallel(t)
	p := openBoard(t)
	from := p.mid(`el('b', '` + grip + `')`)
	p.do(do(`hold(); swap((h) => h.replace('data-fui-board-at="400 40"', 'data-fui-board-at="404 40"'))`)).
		do(dragDrop(from, from.by(2, 2))...).do(press(from), drag(from.by(50, 50)), mouse(input.DispatchMouseEventTypeMouseMoved, from.by(60, 60), 0)).eq(`at('b')`, "404 40").
		do(press(from), drag(from.by(50, 50)), do(`document.dispatchEvent(new PointerEvent('pointercancel', { pointerId: 1 }))`), drag(from.by(60, 60)), drop(from.by(60, 60)),
			chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMousePressed, X: from.X, Y: from.Y, Button: input.MouseButtonRight, Buttons: 2, ClickCount: 1}),
			chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMouseMoved, X: from.X + 50, Y: from.Y + 50, Button: input.MouseButtonRight, Buttons: 2}),
			chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMouseReleased, X: from.X + 50, Y: from.Y + 50, Button: input.MouseButtonRight, ClickCount: 1}), poll(frames)).
		eq(`[at('b'), gates.length]`, "404 40,0")
}

func TestADragCrossesAFrame(t *testing.T) {
	chromedptest.Parallel(t)
	p := openBoard(t)
	from := p.mid(`el('b', '` + grip + `')`)
	p.do(do(`const f = document.createElement('iframe'); f.style.cssText = 'position: fixed; inset: 0 0 0 740px; height: 800px'; document.body.append(f)`),
		press(from), drag(from.by(20, 20)), drag(from.by(100, 50))).eq(`at('b')`, "500 90").
		do(do(`swap()`), drag(from.by(110, 60)), drop(from.by(110, 60)), poll(`el('b').dataset.fuiBoardAt === '510 100'`)).logEq("b to 510 100")
}

func TestABoardThatIsOnlyShown(t *testing.T) {
	chromedptest.Parallel(t)
	_, base := startHost(t)
	p := page{t: t, tab: chromedptest.Context(t, chromedptest.Timeout(60*time.Second))}
	p.do(chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 1000, Height: 800, DeviceScaleFactor: 1}),
		chromedp.Navigate(base+"/shown"), do(helpers), poll(`!!el('a')?.style.left && !!window.__gofastr.loadedModules['canvas-board-view']`), do(`window.first = document.querySelector('#region').innerHTML`))
	a, txt := p.mid(`el('a')`), p.mid(`el('b', 'p:not(.board-title, .board-goes)')`)
	p.do(dragDrop(txt, txt.by(30, 30))...)
	if got := p.mid(`el('a')`); got != a {
		t.Errorf("drag on text moved board: %v -> %v", a, got)
	}
	empty := a.by(0, 200)
	p.do(dragDrop(empty, empty.by(20, 20), empty.by(150, 100))...)
	if got := p.mid(`el('a')`); got != a.by(150, 100) {
		t.Errorf("pan moved board to %v, want %v", got, a.by(150, 100))
	}
	p.eq(`'canvas-board-edit' in window.__gofastr.loadedModules`, "false").
		do(do(`window.__gofastr.navigate('/empty')`), poll(`location.pathname === '/empty' && !!view() && !el('a') && view().firstElementChild.style.width === view().clientWidth + 'px'`), do(`swap()`), poll(`!!el('a')?.style.left`))
	if got := p.mid(`el('a')`); got != a {
		t.Errorf("first nodes at %v, want %v", got, a)
	}
	p.eq(`errors`, "")
}

func TestAnUpdateDuringADrag(t *testing.T) {
	chromedptest.Parallel(t)
	p := openBoard(t)
	from := p.mid(`el('b', '` + grip + `')`)
	p.do(press(from), drag(from.by(50, 50)), do(`swap()`)).eq(`at('b')`, "450 90").
		do(drag(from.by(60, 60)), drop(from.by(60, 60)), poll(`el('b').dataset.fuiBoardAt === '460 100'`)).logEq("b to 460 100")
}

func TestMovesGoInOrder(t *testing.T) {
	chromedptest.Parallel(t)
	openBoard(t).do(do(`hold()`)).down("a").do(poll(`gates.length === 1`)).down("b").do(chromedp.KeyEvent(kb.ArrowDown), chromedp.KeyEvent(kb.ArrowRight)).
		eq(`[gates.length, at('a'), at('b')]`, "1,40 60,420 80").
		do(do(`gates[0]()`), poll(`gates.length === 2`)).eq(`[at('a'), at('b')]`, "40 60,420 80").
		do(do(`gates[1]()`), poll(`el('b').dataset.fuiBoardAt === '420 80' && `+idle)).logEq("a to 40 60, b to 420 80").
		down("b").do(chromedp.KeyEvent(kb.ArrowDown), do(`gates[2]()`), poll(`gates.length === 4`)).eq(`at('b')`, "420 120").
		do(do(`type('keydown', 'ArrowDown')`), do(`gates[3]()`), poll(`el('b').dataset.fuiBoardAt === '420 120' && `+idle)).eq(`at('b')`, "420 140")
}

func TestALateAnswerLeavesTheNextPageAlone(t *testing.T) {
	chromedptest.Parallel(t)
	p := openBoard(t).do(do(`hold()`)).down("a").down("b").do(poll(`gates.length === 1`),
		do(`window.__gofastr.navigate('/next')`), poll(`location.pathname === '/next' && !!el('a')?.style.left && at('a') === '0 0'`),
		do(`gates[0]()`), poll(`gates.length === 2`), do(`gates[1]()`))
	for i := 0; p.h.log() != "a to 40 60, b to 400 60" && i < 500; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	p.logEq("a to 40 60, b to 400 60").do(poll(`new Promise((r) => setTimeout(() => r(true), 200))`)).eq(`document.querySelectorAll('[data-fui-board-node]').length + ' ' + at('a')`, "1 0 0")
}

func TestMovingByKeyboard(t *testing.T) {
	chromedptest.Parallel(t)
	openBoard(t).do(do(`el('b', '`+grip+`').focus(); type('keydown', 'ArrowRight'); type('keydown', 'ArrowRight'); type('keydown', 'ArrowDown', { shiftKey: true });`)).
		eq(`at('b') + ' ' + said()`, "440 140 Second is 440 across and 140 down.").logEq("").
		do(do(`type('keyup', 'ArrowRight');`), poll(`el('b').dataset.fuiBoardAt === '440 140'`)).logEq("b to 440 140").
		eq(`document.activeElement === el('b', '`+grip+`')`, "true").
		eq(`[type('keydown', 'ArrowRight', { ctrlKey: true }), type('keydown', 'Escape'), at('b')]`, "true,true,440 140").
		do(do(`type('keydown', 'ArrowRight'); type('keydown', 'ArrowLeft'); type('keyup', 'ArrowLeft'); swap((h) => h.replace('data-fui-board-at="400 40"', 'data-fui-board-at="440 140"'))`)).
		logEq("b to 440 140").eq(`at('b')`, "440 140").
		do(do(`swap((h) => h.replace('data-fui-board-at="400 40"', 'data-fui-board-at="8000 40"'))`), poll(`at('b') === '8000 40'`), do(`el('b', '`+grip+`').focus(); type('keydown', 'ArrowRight')`)).eq(`at('b')`, "8000 40").
		do(do(`type('keydown', 'ArrowLeft'); swap((h) => h.replaceAll('board-node="b"', 'board-node="c"').replaceAll('&quot;b&quot;', '&quot;c&quot;'))`), poll(`!!el('c')?.style.left`),
			do(`document.dispatchEvent(new KeyboardEvent('keyup', { key: 'ArrowLeft' })); swap((h) => h.replace('data-fui-board-at="400 40"', 'data-fui-board-at="440 140"'))`), poll(`!!el('b')?.style.left`)).
		logEq("b to 440 140").eq(`at('b')`, "440 140").
		do(do(`el('b', '`+grip+`').focus(); type('keydown', 'ArrowUp', { shiftKey: true }); type('keydown', 'ArrowUp', { shiftKey: true }); document.activeElement.blur()`), poll(`el('b').dataset.fuiBoardAt === '440 -60' && `+idle),
			do(`el('b', '`+grip+`').focus(); type('keydown', 'ArrowDown'); window.dispatchEvent(new Event('blur'))`), poll(`el('b').dataset.fuiBoardAt === '440 -40'`))
}

func TestConnecting(t *testing.T) {
	chromedptest.Parallel(t)
	const out, in = `[data-fui-board-out]`, `[data-fui-board-in]`
	p := openBoard(t)
	drawn := func(when string, a, b point) {
		if strings.HasSuffix(p.ask(fmt.Sprintf(`spot(%v, %v)`, (a.X+b.X)/2, (a.Y+b.Y)/2)), ",0") {
			t.Errorf("%s: no wire", when)
		}
	}
	from, to := p.mid(`el('b', '`+out+` > span')`), p.mid(`el('stuck', '`+in+` > span')`)
	p.do(press(from), drag(from.by(20, 20)), drag(to), do(`swap()`)).eq(`document.querySelector('#board').classList.contains('is-joining') && el('b', '`+out+`').ariaPressed`, "true")
	drawn("before drop", from, to)
	p.do(do(`hold(); document.querySelector('#region').dataset.cuiWidget = ''`), drop(to), poll(`gates.length === 1`))
	drawn("while asked", from, to)
	p.eq(`document.querySelector('[data-fui-board-send]').parentElement.id`, "region").
		do(do(`gates[0](); window.__gofastr.fetch = window.fetch.bind(window)`), poll(`document.querySelector('[data-fui-board]').dataset.fuiBoard.includes('["b","out","stuck","in"]')`))
	from, to = p.mid(`el('a', '[data-fui-board-out=no] > span')`), p.mid(`el('stuck')`)
	p.do(dragDrop(from, from.by(20, 20), to)...).do(poll(`document.querySelector('[data-fui-board]').dataset.fuiBoard.includes('["a","no","stuck","in"]')`)).
		do(do(`el('a', '[data-fui-board-out=no]').focus()`), chromedp.KeyEvent(kb.Enter)).eq(`said()`, "Choose what First goes to. Escape stops.")
	away := from.by(80, 200)
	p.do(mouse(input.DispatchMouseEventTypeMouseMoved, away, 0))
	drawn("under pointer", from, away)
	const want = "b out stuck in, a no stuck in, a no b in"
	p.do(do(`el('b', '`+in+`').focus()`), chromedp.KeyEvent(kb.Enter), poll(`document.querySelector('[data-fui-board]').dataset.fuiBoard.includes('["a","no","b","in"]')`)).logEq(want).
		do(do(`el('a', '[data-fui-board-out=no]').focus()`), chromedp.KeyEvent(kb.Enter), chromedp.KeyEvent(kb.Escape), do(`el('b', '`+in+`').focus()`), chromedp.KeyEvent(kb.Enter)).
		do(dragDrop(from, from.by(20, 90))...).eq(`document.querySelector('#board').classList.contains('is-joining')`, "false").logEq(want).
		do(do(`el('b', '`+out+`').click(); swap((h) => h.replaceAll('board-node="b"', 'board-node="c"').replaceAll('&quot;b&quot;', '&quot;c&quot;'))`), poll(`!!el('c')?.style.left`)).
		eq(`document.querySelector('#board').classList.contains('is-joining')`, "false")
}

func TestPanAndZoom(t *testing.T) {
	chromedptest.Parallel(t)
	p := openBoard(t)
	node := `el('b', '` + grip + `')`
	near := func(what string, a, b point) {
		if dx, dy := a.X-b.X, a.Y-b.Y; dx*dx+dy*dy > 4 {
			t.Errorf("%s: %v -> %v", what, a, b)
		}
	}
	at := p.mid(node)
	for range 3 {
		p.do(chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMouseWheel, X: at.X, Y: at.Y, DeltaX: 0.01, DeltaY: -20, Modifiers: 2}))
	}
	p.do(poll(`zoom() > 1.7`))
	near("zoom", at, p.mid(node))
	p.eq(`Math.round(document.querySelector('canvas').width / document.querySelector('canvas').getBoundingClientRect().width * 100)`, "100").
		eq(`pixel(document.querySelector('#middle'))`, "255,0,0,255")
	empty := at.by(-60, 150)
	p.do(dragDrop(empty, empty.by(-10, -10), empty.by(-80, -60))...)
	near("pan", at.by(-80, -60), p.mid(node))
	p.do(do(`view().scrollLeft -= 7`), poll(frames))
	before := p.ask(`sizes()`)
	p.do(do(`swap()`)).eq(`sizes()`, before).do(press(at.by(-80, -60)), drag(at.by(-70, -50)))
	was := p.ask(`at('b')`)
	p.do(chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMouseWheel, X: at.X - 70, Y: at.Y - 50, DeltaX: 0.01, DeltaY: 60}),
		poll(`at('b') !== '`+was+`'`), chromedp.KeyEvent(kb.Escape), drop(at.by(-70, -50))).eq(`Math.round(zoom() * 10)`, "18")
	before = p.ask(`zoom() + ' ' + sizes()`)
	p.do(do(`swap()`), poll(frames)).eq(`zoom() + ' ' + sizes()`, before).eq(`meets()`, "true").
		do(do(`view().scrollLeft -= 5; document.querySelector('#region').replaceChildren()`), poll(frames), do(`swap()`)).eq(`zoom() + ' ' + sizes()`, before).
		do(do(`window.__gofastr.navigate('/next')`), poll(`view()?.ariaLabel === 'Another' && !!el('a').style.left`), chromedp.NavigateBack(), poll(`!!el('b')?.style.left`)).eq(`zoom() + ' ' + sizes()`, before).
		do(do(`document.querySelector('#board-zoom-fit').click()`)).eq(`all()`, "3").
		do(do(`for (let i = 0; i < 20; i++) document.querySelector('#board-zoom-out').click()`)).eq(`zoom() + ' ' + said()`, "0.25 25%")
}

func TestTouch(t *testing.T) {
	chromedptest.Parallel(t)
	openBoard(t).eq(`(el('b', 'p:not(.board-title)').dispatchEvent(new PointerEvent('pointerdown', { pointerType: 'touch', isPrimary: true, bubbles: true })), window.__gofastr._board.drag)`, "null").
		eq(`[view(), el('b'), el('b', '`+grip+`'), el('b', '[data-fui-board-out]')].map((e) => getComputedStyle(e).touchAction)`, "auto,auto,none,none")
}

func TestAxe(t *testing.T) {
	chromedptest.Parallel(t)
	_, base := startHost(t)
	tab, cancel := chromedp.NewContext(axetest.NewBrowser(t))
	defer cancel()
	(page{t: t, tab: tab}).do(chromedp.Navigate(base+"/"), do(helpers), poll(`!!el('a')?.style.left`))
	vs, err := axetest.ScanSchemes(tab, axetest.Schemes, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range vs {
		t.Errorf("%v", v)
	}
}

func TestWithoutJavaScript(t *testing.T) {
	chromedptest.Parallel(t)
	_, base := startHost(t)
	tab, cancel := nojstest.NewTab(t, axetest.NewBrowser(t))
	defer cancel()
	probs, err := nojstest.Check(tab, base+"/")
	if err != nil {
		t.Fatal(err)
	}
	nojstest.Report(t, "/", probs)
	(page{t: t, tab: tab}).eq(`document.querySelector('.board-goes').textContent + getComputedStyle(document.querySelector('.board-goes')).clipPath`, "yes: Goes to Secondnone")
}

func TestARecordKeepsItsChanges(t *testing.T) {
	chromedptest.Parallel(t)
	p := openBoard(t).visitRecord("1").do(do(`hold(); for (let i = 0; i < 3; i++) document.querySelector('#board-zoom-in').click()`)).
		down("a").down("b").do(poll(`gates.length === 1`), poll(frames))
	const place = `zoom() + ' ' + Math.round(mid(el('a')).x)`
	before := p.ask(place)
	p.visitRecord("2").eq(`[at('a'), at('b'), zoom() < parseFloat('`+before+`')]`, "40 40,400 40,true").
		down("stuck").do(poll(frames)).eq(`gates.length`, "1")
	from := p.mid(`el('b', '` + grip + `')`)
	p.do(press(from), drag(from.by(20, 20)), drag(from.by(50, 50)), do(`gates[0]()`), poll(`gates.length === 2`), do(`gates[1]()`), poll(`gates.length === 3`), do(`gates[2]()`),
		chromedp.NavigateBack(), poll(`view()?.ariaLabel === 'Record 1' && !!el('a').style.left`)).eq(place, before).
		do(drag(from.by(60, 60)), drop(from.by(60, 60))).down("stuck").do(poll(`gates.length === 4`), do(`gates[3]()`), poll(idle)).
		logEq("1 a to 40 60, 1 b to 400 60, 2 stuck to 400 260, 1 stuck to 400 260")
}

func TestTheQueueGoesOn(t *testing.T) {
	chromedptest.Parallel(t)
	p := openBoard(t).do(do(`hold(); window.region = document.querySelector('#region'); region.dataset.cuiWidget = ''; window.home = region.parentElement`)).
		down("a").down("b").do(poll(`gates.length === 1`), do(`region.remove(); gates[0]()`), poll(`gates.length === 2`), do(`gates[1]()`), poll(`answers === 2`), poll(idle), do(`delete region.dataset.cuiWidget; home.append(region); swap()`)).
		logEq("a to 40 60, b to 400 60")
	const refuse = `document.addEventListener('submit', window.no = (e) => { e.preventDefault(); e.stopImmediatePropagation(); if (!document.__fuiStaticDispatch) e.target.dispatchEvent(new CustomEvent('gofastr:formresult', { detail: { ok: false } })); }, true)`
	for _, static := range []string{"", "document.__fuiStaticDispatch = true; "} {
		p.do(do(static+refuse)).down("b").eq(`at('b')`, "400 40").do(do(`document.removeEventListener('submit', window.no, true); delete document.__fuiStaticDispatch`))
	}
	p.down("b").do(poll(`gates.length === 3`))
}

func TestTheOtherControlsWait(t *testing.T) {
	chromedptest.Parallel(t)
	const other, more = `document.querySelector('#other')`, `document.querySelector('#more')`
	const waits = `[gates.length, ` + other + `.inert, ` + more + `.inert]`
	p := openBoard(t).do(do(`hold(); document.querySelector('#inside').inert = true`)).down("b")
	btn := p.mid(other)
	p.do(poll(`gates.length === 1`), press(btn), drop(btn)).eq(waits, "1,true,true").
		do(do(`gates[0]()`), poll(`!`+other+`.inert && `+idle), press(btn), drop(btn), poll(`gates.length === 2`)).down("b").eq(`[at('b'), `+waits+`]`, "400 80,2,false,true").
		do(do(`gates[1]()`), poll(`gates.length === 3`), do(`gates[2]()`), poll(`el('b').dataset.fuiBoardAt === '400 80' && `+idle)).
		logEq("b to 400 60, other, b to 400 80").eq(waits, "3,false,false").
		do(do(more+`.focus(); `+other+`.click()`), poll(`gates.length === 4`)).eq(waits, "4,false,false").
		do(do(`gates[3]()`), poll(`!`+other+`.ariaBusy`), do(more+`.blur(); `+more+`.inert = true; `+other+`.click()`), poll(`gates.length === 5`), do(`gates[4]()`), poll(`!`+other+`.ariaBusy`), poll(frames)).eq(waits, "5,false,true").
		do(do(`const box = document.createElement('div'); box.setAttribute('data-cui-rpc-signal', 'board'); `+other+`.before(box); box.append(document.createElement('select'), `+other+`); `+other+`.focus(); `+other+`.click()`), poll(`gates.length === 6`)).
		eq(`[document.querySelector('#other').parentNode.inert, document.querySelector('#other').inert, document.querySelector('#other').previousSibling.inert]`, "false,false,true").
		do(do(`gates[5]()`), poll(`!`+other+`.previousSibling.inert`), do(other+`.previousSibling.focus(); `+other+`.click()`), poll(`gates.length === 7`)).
		eq(`[document.activeElement === `+other+`.previousSibling, `+other+`.previousSibling.inert]`, "true,false").
		do(do(`gates[6]()`), poll(`!`+other+`.ariaBusy`), do(`window.__gofastr.navigate('/shown')`), poll(`view()?.ariaLabel === 'Only shown' && !!el('a').style.left`), press(btn), drop(btn), poll(`gates.length === 8`)).eq(waits, "8,false,false")
}

func TestADragOfWhatIsGone(t *testing.T) {
	chromedptest.Parallel(t)
	p := openBoard(t).do(do(`hold()`))
	from, port := p.mid(`el('b', '`+grip+`')`), p.mid(`el('b', '[data-fui-board-out]')`)
	const none, renamed = `document.querySelector('#region').replaceChildren()`, `swap((h) => h.replaceAll('board-out="out"', 'board-out="o"'))`
	const other = `swap((h) => h.replaceAll('board-node="b"', 'board-node="c"').replaceAll('&quot;b&quot;', '&quot;c&quot;'))`
	for _, tc := range []struct {
		at   point
		gone string
	}{{from, none}, {port, none}, {from, other}, {port, other}, {port, renamed}} {
		for _, first := range [][]action{{press(tc.at), drag(tc.at.by(20, 20)), drag(tc.at.by(50, 50)), do(tc.gone)}, {press(tc.at), do(tc.gone)}} {
			p.do(append(first, drag(tc.at.by(52, 50)), drag(tc.at.by(62, 50)))...).eq(`document.querySelectorAll('.is-joining, .is-held').length`, "0").do(do(`swap()`), drop(tc.at.by(62, 50)), do(`swap()`))
		}
	}
	p.eq(`[at('b'), document.querySelector('#board').classList.contains('is-joining'), gates.length]`, "400 40,false,0")
	end := p.mid(`el('stuck')`)
	p.do(press(port), drag(port.by(20, 20)), drag(end), do(renamed), drop(end), do(`swap()`), press(port), do(renamed), drag(port.by(20, 20)), drag(end), drop(end), do(`swap()`),
		press(from), drag(from.by(20, 20)), drag(from.by(50, 50)), do(none), drop(from.by(50, 50)), do(`swap()`), poll(frames)).eq(`[at('b'), gates.length]`, "400 40,0")
}

func TestAnUpdateKeepsWhatIsTyped(t *testing.T) {
	chromedptest.Parallel(t)
	p := openBoard(t)
	flds := func(v string) string {
		return `swap((h) => h.replace('Some text', 'Some text<input name="x" type="hidden" value="1"><input name="note" value="` + v + `"><input name="note" value="2"><input type="checkbox" name="on"><select name="pick"><option>1<option>2</select><textarea name="long"></textarea><input type="file" name="file">'))`
	}
	const vals = `[...el('b').querySelectorAll('[name]')].map((e) => e.type === 'checkbox' ? e.checked : e.value).join()`
	p.do(do(flds("")), poll(`!!el('b', '[name=note]')`), do(`el('b', '[name=on]').checked = true; el('b', '[name=pick]').value = '2'; el('b', '[name=long]').value = 'text'; el('b', '[name=note]').focus()`),
		write("hello"), do(`document.activeElement.setSelectionRange(1, 3)`), do(flds("")), poll(`document.activeElement.name === 'note'`)).
		eq(vals+` + ' ' + [document.activeElement.selectionStart, document.activeElement.selectionEnd]`, "1,hello,2,true,2,text, 1,3").
		do(do(flds("new"))).eq(vals, "1,new,2,true,2,text,")
	boxes := func(vs ...string) string {
		return `swap((h) => h.replace('Some text', 'Some text<input name="note"><input name="note">' + ['` + strings.Join(vs, `', '`) + `'].map((v) => '<input type="checkbox" name="to" value="' + v + '">').join('')))`
	}
	p.do(do(boxes("x", "y")), do(`el('b', '[value=x]').checked = true; el('b').querySelectorAll('[name=note]')[1].focus()`), do(boxes("y", "x", "z"))).
		eq(`[...el('b').querySelectorAll(':checked')].map((e) => e.value) + ' ' + [...el('b').querySelectorAll('[name=note]')].indexOf(document.activeElement)`, "x 1")
}

func TestAnUpdateLeavesTheFocusAlone(t *testing.T) {
	chromedptest.Parallel(t)
	openBoard(t).do(do(`el('b', '`+grip+`').focus()`), do(`swap()`)).eq(`document.activeElement === el('b', '`+grip+`')`, "true").
		do(do(`document.activeElement.blur()`), do(`swap()`)).eq(`document.activeElement.tagName`, "BODY")
}

func TestShowEverything(t *testing.T) {
	chromedptest.Parallel(t)
	const gap = `parseFloat(view().firstElementChild.style.backgroundSize)`
	p := openBoard(t).do(do(`swap((h) => h.replaceAll('id="board', 'id="late').replace('data-fui-board-at="400 240"', 'data-fui-board-at="5000 240"'))`)).
		eq(`[zoom(), all(), [...document.querySelectorAll('[data-fui-board] button')].filter((e) => { const r = e.getBoundingClientRect(); return Math.min(r.width, r.height) < 24; }).map((e) => e.id || e.outerHTML)]`, "0.75,2,inside").
		eq(`(document.querySelector('#late-zoom-in').click(), [zoom(), `+gap+`])`, "0.9375,18.75").
		do(do(`document.querySelector('#late-zoom-fit').click()`), poll(`all() === 3`)).eq(`[20 * zoom() < 8, `+gap+` >= 8, `+gap+` < 16]`, "true,true,true").
		do(do(`document.querySelector('#region').style.inlineSize = '600px'`), poll(`view().clientWidth < 610 && all() === 3`))
	was := p.ask(`zoom()`)
	p.eq(`(document.querySelector('#late-zoom-out').click(), zoom())`, was)
}

func TestANewNodeShows(t *testing.T) {
	chromedptest.Parallel(t)
	const none, more = `swap((h) => h.replace('data-fui-board-node="stuck" ', 'hidden '))`, `swap((h) => h.replace('data-fui-board-at="400 240"', 'data-fui-board-at="800 240"'))`
	p := openBoard(t).do(do(none), do(more)).eq(`all()`, "3").do(do(`document.querySelector('#board-zoom-in').click()`), do(none))
	was := p.ask(`sizes()`)
	p.do(do(more)).eq(`sizes()`, was)
}

func TestAWireWaitsForItsEnd(t *testing.T) {
	chromedptest.Parallel(t)
	const out, in, joining = `[data-fui-board-out]`, `[data-fui-board-in]`, `document.querySelector('#board').classList.contains('is-joining')`
	p := openBoard(t)
	empty, hdr, from, own := p.mid(`el('a')`).by(0, 200), p.mid(`document.querySelector('h1')`), p.mid(`el('b', '`+out+`')`), p.mid(`el('b')`)
	p.do(do(`el('b', '`+out+`').focus()`), chromedp.KeyEvent(kb.Enter), do(`document.querySelector('#board-zoom-out').click()`)).eq(joining, "true").
		do(dragDrop(empty, empty.by(-10, 0), empty.by(-50, 0))...).eq(joining, "true").
		do(press(hdr), drop(hdr)).eq(joining, "false").
		do(do(`el('b', '`+out+`').focus()`), chromedp.KeyEvent(kb.Enter)).eq(joining, "true").
		do(press(empty), drop(empty)).eq(joining, "false").eq(`said()`, "Stopped. There is no new wire.").
		do(do(`el('b', '`+out+`').focus()`), chromedp.KeyEvent(kb.Enter), chromedp.KeyEvent(kb.Escape)).eq(joining, "false").
		do(dragDrop(from, from.by(20, 20), own)...).eq(joining, "false").
		do(do(`el('b', '`+out+`').focus()`), chromedp.KeyEvent(kb.Enter), do(`el('stuck', '`+in+`').focus()`), chromedp.KeyEvent(kb.Enter),
			poll(`document.querySelector('[data-fui-board]').dataset.fuiBoard.includes('["b","out","stuck","in"]') && `+idle)).
		logEq("b out stuck in").eq(`said()`, "Second goes to Third.")
}

func TestWhatTheBoardLeavesAlone(t *testing.T) {
	chromedptest.Parallel(t)
	p := openBoard(t).do(do(`el('b', '` + grip + `').focus()`))
	for _, more := range []string{"{ altKey: true }", "{ metaKey: true }", "{ isComposing: true }", "{ keyCode: 229 }"} {
		p.eq(`[type('keydown', 'ArrowDown', `+more+`), at('b')]`, "true,400 40")
	}
	const start = `(more) => { window.__gofastr._board.drag = null; view().dispatchEvent(new PointerEvent('pointerdown', { pointerType: 'mouse', isPrimary: true, bubbles: true, ...more })); return !!window.__gofastr._board.drag; }`
	p.eq(`(window.heard = 0, document.body.addEventListener('keydown', () => { heard++; }), type('keydown', 'ArrowDown'), type('keyup', 'ArrowDown'), heard)`, "0").
		do(poll(`el('b').dataset.fuiBoardAt === '400 60' && `+idle)).eq(`[{}, { isPrimary: false }, { button: 1 }].map(`+start+`)`, "true,false,false").
		do(do(`(`+start+`)({ pointerId: 99 }); swap()`), poll(frames)).eq(`at('b')`, "400 40")
	from := p.mid(`el('b', '` + grip + `')`)
	p.do(do(`hold()`), press(from), drag(from.by(20, 20))).eq(`el('b').dispatchEvent(new Event('dragstart', { bubbles: true, cancelable: true }))`, "false").
		do(chromedp.KeyEvent(kb.Escape), drop(from.by(20, 20)))
	for _, tc := range [][2]string{{"", "true 1.00"}, {"metaKey: true", "false 1.65"}, {"ctrlKey: true", "false 2.00"}} {
		p.eq(`view().dispatchEvent(new WheelEvent('wheel', { deltaY: -1000, cancelable: true, `+tc[0]+` })) + ' ' + zoom().toFixed(2)`, tc[1])
	}
	p.eq(`gates.length`, "0").logEq("b to 400 60")
}

func TestPortsForAFinger(t *testing.T) {
	chromedptest.Parallel(t)
	const sz = `[matchMedia('(pointer: coarse)').matches, ...['[data-fui-board-in]', '[data-fui-board-out]'].map((s) => { const p = el('b', s).getBoundingClientRect(), n = el('b').getBoundingClientRect(); return [p.width, p.height, Math.abs(mid(el('b', s + ' > span')).x - (s.includes('in]') ? n.left : n.right)) <= 1].join(' '); })]`
	openBoard(t).eq(sz, "false,32 32 true,32 32 true").
		do(chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 1000, Height: 800, DeviceScaleFactor: 1, Mobile: true}),
			chromedptest.Send(emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: true})).eq(sz, "true,40 40 true,40 40 true")
}

func TestAnOldBoardIsLetGo(t *testing.T) {
	chromedptest.Parallel(t)
	p := openBoard(t)
	port := p.mid(`el('b', '[data-fui-board-out]')`)
	p.do(do(`window.old = ['#board', '[data-fui-board-node]', 'canvas'].map((s) => new WeakRef(document.querySelector(s)))`),
		press(port), drag(port.by(20, 20)), drag(port.by(50, 50)), chromedp.KeyEvent(kb.Escape), drop(port.by(50, 50))).
		down("b").do(poll(`el('b').dataset.fuiBoardAt === '400 60' && `+idle), chromedp.KeyEvent(kb.ArrowDown), poll(`el('b').dataset.fuiBoardAt === '400 80' && `+idle)).
		gc(`old.some((ref) => ref.deref())`).eq(`old.map((ref) => !!ref.deref())`, "false,false,false").
		do(do(`window.old = new WeakRef(document.querySelector('canvas')); swap((h) => h.replaceAll('id="board', 'id="late'))`), poll(frames), do(`swap((h) => h.replaceAll('id="board', 'id="later'))`)).
		gc(`!!old.deref()`).eq(`document.querySelectorAll('p[role=status].fui-visually-hidden').length`, "1")
}

func TestABoardInTheLayout(t *testing.T) {
	chromedptest.Parallel(t)
	const layout = `new DOMMatrix(getComputedStyle(kept.querySelector('[data-fui-board] > div > div > :last-child')).transform).a`
	p := openBoard(t).do(do(`swap((h) => h.replaceAll('id="board', 'id="late'))`), poll(`!!el('a').style.left`),
		do(`window.kept = document.querySelector('#region'); kept.removeAttribute('data-cui-signal'); document.body.append(kept); document.querySelector('#late-zoom-in').click()`))
	before := p.ask(layout)
	p.do(do(`window.__gofastr.navigate('/next')`), poll(`view()?.ariaLabel === 'Another' && !!el('a').style.left`), do(`window.old = kept.firstElementChild; kept.replaceChildren(old.cloneNode(true))`), poll(frames)).eq(layout, before)
}

func TestTheBoardsThatAreKept(t *testing.T) {
	chromedptest.Parallel(t)
	p := openBoard(t).visitRecord("0")
	fitted, zoomed, others := p.ask(`zoom()`), p.ask(`(document.querySelector('#board-zoom-in').click(), zoom())`), make([]string, 20)
	for i := range others {
		others[i] = fmt.Sprint(i + 1)
	}
	for _, id := range append(others[:19:19], "0", "20", "0") {
		p.visitRecord(id)
	}
	p.eq(`zoom()`, zoomed)
	for _, id := range append(others, "0") {
		p.visitRecord(id)
	}
	p.eq(`zoom()`, fitted)
}

func TestAnUpdateWhileTyping(t *testing.T) {
	p := openFields(t)
	downB := step("b", "ArrowDown")
	p.do(do(`hold(); el('a', 'input').focus()`), write("hel"), poll(`gates.length === 1`), write("lo"), do(`gates[0]()`), poll(`el('a', 'input').defaultValue === 'hel'`)).
		eq(`[`+textJS+`, document.activeElement === el('a', 'input')]`, "hello,true").
		do(poll(`gates.length === 2`), do(`gates[1]()`), poll(`el('a', 'input').defaultValue === 'hello' && `+idle), write("!"), downB, poll(`gates.length === 3`), do(`gates[2]()`), poll(`el('b').dataset.fuiBoardAt === '400 60'`)).eq(textJS, "hello!").
		do(poll(`gates.length === 4`), do(`gates[3]()`), poll(`el('a', 'input').defaultValue === 'hello!'`))
	if got := p.f.said(); got != `"hel", "hello", b to 60, "hello!"` {
		t.Errorf("said = %s", got)
	}
	p.do(do(`el('a', 'input').focus(); fire('#more')`), poll(`gates.length === 5`), write("?"), poll(`gates.length === 6`), poll(frames), do(`fire('#other')`), poll(`gates.length === 7`), do(`gates[6]()`), poll(`gates.length === 8`), do(`gates[7]()`), poll(`el('a', 'input').defaultValue === '?hello!'`))
	if !strings.HasSuffix(p.f.said(), `"hello!", other, "?hello!"`) {
		t.Errorf("said = %s", p.f.said())
	}
	p.do(do(`window.__gofastr.fetch = real; el('a', 'input').select()`), write("no"), poll(pause), downB, poll(`el('b').dataset.fuiBoardAt === '400 80'`), poll(pause), downB, poll(`el('b').dataset.fuiBoardAt === '400 100'`), poll(pause)).eq(textJS, "no")
	if !strings.HasSuffix(p.f.said(), `"no", b to 80, b to 100`) {
		t.Errorf("said = %s", p.f.said())
	}
}

func TestAnUpdateKeepsWhatIsPicked(t *testing.T) {
	chromedptest.Parallel(t)
	openFields(t).do(do(`el('c', '[role=combobox]').focus()`), chromedp.KeyEvent(kb.ArrowDown), poll(`!el('c', '[role=listbox]').hidden`),
		do(`window.heard = []; for (const its of ['input', 'change']) document.addEventListener(its, (e) => heard.push(its + ' ' + e.target.name)); [...el('c').querySelectorAll('[role=option]')].find((o) => o.textContent.includes('Ben')).click(); heard.length = 0; window.first = document.querySelector('#region').innerHTML`),
		step("b", "ArrowDown"), poll(`el('b').dataset.fuiBoardAt === '400 60'`)).eq(`[`+person+`, heard]`, "Ben,2,input person,change person").
		do(do(`el('c', '[role=combobox]').focus(); document.activeElement.blur()`), step("b", "ArrowDown"), poll(`el('b').dataset.fuiBoardAt === '400 80'`), poll(frames)).eq(person, "Ben,2")
}

func (s swapped) check(p page) {
	p.t.Helper()
	const held = `[...el('b').querySelectorAll('[name]')].map((e) => e.type === 'checkbox' || e.type === 'radio' ? e.value + e.checked : e.value).join() + ' ' + (document.activeElement.id || document.activeElement.name || document.activeElement.tagName)`
	const wheel = `(() => { const was = zoom(); for (const deltaY of [50, -50]) { view().dispatchEvent(new WheelEvent('wheel', { deltaY, ctrlKey: true, bubbles: true, cancelable: true })); if (zoom() !== was) return true; } })()`
	put := func(f string) action { return do(`swap((h) => h.replace('Some text', '` + f + `'))`) }
	p.do(do(`document.activeElement.blur(); window.one = (s) => el('b', s)`), do(`swap()`), poll(frames), put(s.from), poll(frames), do(s.does), put(s.to), poll(frames)).eq(held, s.want).eq(wheel, "true")
}

func TestAnUpdateFindsTheField(t *testing.T) {
	chromedptest.Parallel(t)
	p := openBoard(t)
	for _, s := range []swapped{
		{"row above goes", `<input name="n" id="n1" value="1"><input name="n" id="n2" value="1">`, `one('#n2').value = '25'; one('#n2').focus()`, `<input name="n" id="n2" value="1">`, "25 n2"},
		{"row above comes", `<input name="n" id="n1" value="1">`, `one('#n1').value = '25'; one('#n1').focus()`, `<input name="n" id="n0" value="1"><input name="n" id="n1" value="1">`, "1,25 n1"},
		{"no-id goes", `<input name="n" value="1"><input name="n" value="1">`, `one('[name]:last-of-type').value = '25'; one('[name]:last-of-type').focus()`, `<input name="n" value="1">`, "1 DIV"},
		{"no-id comes", `<input name="n" value="1">`, `one('[name]').value = '25'; one('[name]').focus()`, `<input name="n" value="1"><input name="n" value="1">`, "1,1 DIV"},
		{"to file", `<input name="t">`, `one('input').value = '2'`, `<input type="file" name="t">`, " BODY"},
		{"two stay", `<input name="n" value="1"><input name="n" value="1">`, `one('[name]:last-of-type').value = '25'`, `<input name="n" value="1"><input name="n" value="1">`, "1,25 BODY"},
		{"to select", `<input name="t">`, `one('input').value = '2'`, `<select name="t"><option>1<option>2</select>`, "1 BODY"},
		{"hidden", `<input type="hidden" name="h" value="1">`, `one('input').value = '2'`, `<input type="hidden" name="h" value="1">`, "2 BODY"},
		{"slider", `<input type="range" name="k">`, `window.heard = 0; document.addEventListener('input', () => heard++)`, `<input type="range" name="k">`, "50 BODY"},
	} {
		s.check(p)
	}
	p.eq(`heard`, "0").do(do(`window.put = () => swap((h) => h.replace('Some text', '<input type="file" name="f">')); put()`),
		do(`const f = new DataTransfer(); f.items.add(new File(['x'], 'one.txt')); one('input').files = f.files; put()`), poll(frames)).eq(`one('input').files[0]?.name`, "one.txt")
}

func TestAnUpdateFindsTheChoice(t *testing.T) {
	chromedptest.Parallel(t)
	p := openBoard(t)
	for _, s := range []swapped{
		{"server picks other", `<input type="radio" name="r" value="a" checked><input type="radio" name="r" value="b"><input type="radio" name="r" value="c">`, `one('[value=b]').click()`, `<input type="radio" name="r" value="a"><input type="radio" name="r" value="b"><input type="radio" name="r" value="c" checked>`, "afalse,bfalse,ctrue BODY"},
		{"server kept first", `<input type="radio" name="r" value="a" checked><input type="radio" name="r" value="b">`, `one('[value=b]').click()`, `<input type="radio" name="r" value="a" checked><input type="radio" name="r" value="b">`, "afalse,btrue BODY"},
		{"server picks none", `<input type="radio" name="r" value="a" checked><input type="radio" name="r" value="b">`, `one('[value=b]').click()`, `<input type="radio" name="r" value="a"><input type="radio" name="r" value="b">`, "afalse,bfalse BODY"},
		{"chosen goes", `<input type="radio" name="r" value="a" checked><input type="radio" name="r" value="b">`, `one('[value=b]').click()`, `<input type="radio" name="r" value="a" checked>`, "atrue BODY"},
		{"form + node", `<form><input type="radio" name="r" value="a" checked></form><input type="radio" name="r" value="b"><input type="radio" name="r" value="c">`, `one('[value=c]').click()`, `<form><input type="radio" name="r" value="a" checked></form><input type="radio" name="r" value="b"><input type="radio" name="r" value="c">`, "atrue,bfalse,ctrue BODY"},
		{"two names", `<input type="radio" name="r" value="a" checked><input type="radio" name="s" value="b" checked><input type="radio" name="s" value="c">`, `one('[value=c]').click()`, `<input type="radio" name="r" value="a" checked><input type="radio" name="s" value="b" checked><input type="radio" name="s" value="c">`, "atrue,bfalse,ctrue BODY"},
		{"two forms", `<form><input type="radio" name="r" value="a" checked><input type="radio" name="r" value="b"></form><form><input type="radio" name="r" value="c" checked><input type="radio" name="r" value="d"></form>`, `one('[value=d]').click()`, `<form><input type="radio" name="r" value="a"><input type="radio" name="r" value="b" checked></form><form><input type="radio" name="r" value="c" checked><input type="radio" name="r" value="d"></form>`, "afalse,btrue,cfalse,dtrue BODY"},
		{"box checked", `<input type="checkbox" name="c" value="1">`, ``, `<input type="checkbox" name="c" value="1" checked>`, "1true BODY"},
		{"option first", `<input type="radio" name="r" value="a"><input type="radio" name="r" value="b">`, `one('[value=b]').click(); one('[value=b]').focus()`, `<input type="radio" name="r" value="z"><input type="radio" name="r" value="a"><input type="radio" name="r" value="b">`, "zfalse,afalse,btrue r"},
		{"box + hidden", `<input type="hidden" name="on" value="0"><input type="checkbox" name="on" value="1">`, `one('[type=checkbox]').click()`, `<input type="checkbox" name="on" value="1"><input type="hidden" name="on" value="0">`, "1true,0 BODY"},
		{"select other", `<select name="s"><option>1<option>2<option>3</select>`, `one('select').value = '2'`, `<select name="s"><option>1<option>2<option selected>3</select>`, "3 BODY"},
		{"select prepended", `<select name="s"><option>1<option>2</select>`, `one('select').value = '2'`, `<select name="s"><option>0<option>1<option>2</select>`, "0 BODY"},
		{"select appended", `<select name="s"><option>1<option>2</select>`, `one('select').value = '2'`, `<select name="s"><option>1<option>2<option>3</select>`, "2 BODY"},
		{"select swapped", `<select name="s"><option selected>1<option>2</select>`, `one('select').value = '2'`, `<select name="s"><option>2<option selected>1</select>`, "2 BODY"},
		{"multi swapped", `<select multiple name="s"><option selected>1<option selected>2<option>3</select>`, `for (const it of one('select').options) it.selected = it.value === '3'`, `<select multiple name="s"><option selected>2<option selected>1<option>3</select>`, "3 BODY"},
		{"choice gone", `<select name="s"><option>1<option>2<option selected>3</select>`, `one('select').value = '2'`, `<select name="s"><option>1<option selected>3</select>`, "3 BODY"},
		{"first disabled", `<select name="s"><option disabled>1<option>2<option>3</select>`, `one('select').value = '3'`, `<select name="s"><option disabled>1<option selected>2<option>3</select>`, "3 BODY"},
		{"unselect", `<select multiple name="s"><option selected>1<option selected>2</select>`, `one('option').selected = false`, `<select multiple name="s"><option selected>1<option selected>2</select>`, "2 BODY"},
	} {
		s.check(p)
	}
}

func TestAnUpdateAfterTheFieldsWereSent(t *testing.T) {
	chromedptest.Parallel(t)
	const held, brd = `[...el('b').querySelectorAll('[name]')].map((e) => e.type === 'checkbox' ? e.checked : e.value).join()`, `data-cui-rpc-signal="board"`
	p := openSent(t).do(do(`window.page = (v) => window.first.replace('Some text', '<form><input name="sent" value="' + v + '"><input name="later" value="' + v + '"><input type="checkbox" name="on"><button type="button" data-cui-rpc="/other" ' + window.more + '>Send</button></form>')`))
	again := func(s string) string {
		return `one('sent').value = '` + s + `'; el('b', 'button[data-cui-rpc]').click()`
	}
	for _, tc := range []struct {
		more string
		then []string
		want string
	}{
		{brd, []string{`gates[0](reply('X'))`}, "X,X,false"},
		{brd, []string{`one('later').value = 'xy'; gates[0](reply('X'))`}, "X,xy,false"},
		{brd, []string{`gates[0](reply(''))`}, ",,false"},
		{brd + ` data-cui-rpc-success-toast="Sent"`, []string{`gates[0](reply(''))`}, ",,false"},
		{`data-cui-rpc-signal="none"`, []string{`gates[0](reply(''))`, `put('')`}, "x,x,true"},
		{brd, []string{`put('')`}, "x,x,true"},
		{brd, []string{`el('b', 'form').dispatchEvent(new CustomEvent('gofastr:formresult', { bubbles: true, detail: { ok: true } })); put('')`}, "x,x,true"},
		{brd, []string{again("xy"), again("xyz"), `put('x')`}, "xyz,x,true"},
		{`data-cui-rpc-signal="none"`, []string{`gates[0](reply(''))`, again("xy"), `put('x')`}, "xy,x,true"},
		{`data-cui-rpc-signal="none"`, []string{again("xy"), `gates[1](reply(''))`, `put('x')`}, "x,x,true"},
		{brd, []string{`one('sent').value = ''; put('x')`}, ",x,true"},
		{brd, []string{`gates[0](refusal())`, `put('')`}, "x,x,true"},
		{brd, []string{`put('')`, `gates[0](refusal())`, `put('')`}, "x,x,true"},
		{brd, []string{`fire('#other')`, `gates[1](reply(''))`}, "x,x,true"},
	} {
		p.do(do(`swap(); window.more = '`+tc.more+`'; hold()`), poll(frames), do(`put('')`), poll(frames), do(`one('sent').value = one('later').value = 'x'; one('on').click(); el('b', 'button[data-cui-rpc]').click()`), poll(`gates.length === 1`))
		for _, js := range tc.then {
			p.do(do(js), poll(frames), poll(frames))
		}
		p.eq(held, tc.want)
	}
	p.do(do(`hold(); window.page = (v) => window.first.replace('Some text', '<form>' + ['a', 'b', 'c'].map((o) => '<input type="radio" name="pick" value="' + o + '"' + (o === v ? ' checked' : '') + '>').join('') + '<button type="button" data-cui-rpc="/other" data-cui-rpc-signal="board">Send</button></form>'); put('a')`), poll(frames),
		do(`el('b', '[value=b]').click(); el('b', 'button[data-cui-rpc]').click()`), poll(`gates.length === 1`), do(`el('b', '[value=c]').click(); put('b')`), poll(frames)).eq(`el('b', '[name=pick]:checked').value`, "c")
}

func TestAnUpdateAfterAFileWasSent(t *testing.T) {
	chromedptest.Parallel(t)
	openSent(t).do(do(`hold(); window.pick = (s) => { const a = new DataTransfer(); a.items.add(new File([s], 'one.txt', { lastModified: 1 })); one('sent').files = a.files; }; window.page = () => window.first.replace('Some text', '<form><input type="file" name="sent"><button type="button" data-cui-rpc="/other" data-cui-rpc-signal="board">Send</button></form>'); put()`), poll(frames),
		do(`pick('x'); el('b', 'button[data-cui-rpc]').click()`), poll(`gates.length === 1`), do(`pick('xy'); gates[0](reply())`), poll(frames), poll(frames)).eq(`one('sent').files[0]?.size`, "2")
}

func TestAnUpdateAfterARefusal(t *testing.T) {
	chromedptest.Parallel(t)
	p := openSent(t).do(do(`document.addEventListener('input', () => heard++)`))
	for _, form := range []string{`method="post" action="/other" data-cui-spa`, `data-cui-rpc="/other" data-cui-rpc-method="POST"`} {
		for _, tc := range [][2]string{{``, "x,0"}, {`gates[0](new Response(''))`, "x,0"}, {`gates[0](refusal())`, "x,1"}} {
			p.do(do(`swap(); hold(); window.page = (v) => window.first.replace('Some text', '<form `+form+`><input name="sent" value="' + v + '"></form>')`), poll(frames), do(`put('')`), poll(frames),
				do(`one('sent').value = 'x'; one('sent').form.requestSubmit()`), poll(`gates.length === 1`), do(tc[0]), poll(frames), poll(frames), do(`window.heard = 0; put('')`), poll(frames)).eq(`[one('sent').value, heard]`, tc[1])
		}
	}
}

func TestARefusalAfterAnUpdate(t *testing.T) {
	chromedptest.Parallel(t)
	const asks = `[one('sent').value, one('later').value, !dispatchEvent(new Event('beforeunload', { cancelable: true })), heard]`
	p := openSent(t).do(do(`document.addEventListener('input', () => heard++)`))
	for _, form := range []string{`method="post" action="/other" data-cui-spa`, `data-cui-rpc="/other" data-cui-rpc-method="POST"`} {
		for _, tc := range [][2]string{
			{``, "x,,false,0"}, {`gates[0](refusal())`, "x,,true,1"},
			{`put(''); await new Promise(requestAnimationFrame); gates[0](refusal())`, "x,,true,1"},
			{`put('x'); await new Promise(requestAnimationFrame); gates[0](refusal())`, "x,x,false,0"},
			{`one('sent').form.requestSubmit(); while (gates.length < 2) await new Promise(requestAnimationFrame); gates[0](refusal())`, "x,,false,0"},
			{`one('sent').form.reset(); gates[0](refusal())`, ",,false,0"},
		} {
			p.do(do(`swap(); hold(); window.page = (v) => window.first.replace('Some text', '<form data-hui-leave-guard `+form+`><input name="sent" value="' + v + '"><input name="later" value="' + v + '"></form>')`), poll(frames), do(`put('')`), poll(`!!window.__gofastr.loadedModules['headless-leaveguard']`), poll(frames),
				do(`one('sent').value = 'x'; one('sent').form.requestSubmit()`), poll(`gates.length === 1`), do(`put('')`), poll(frames), do(`window.heard = 0; (async () => { `+tc[0]+` })()`), poll(frames), poll(frames), poll(frames)).eq(asks, tc[1]).
				do(do(`gates.forEach((go) => go(refusal()))`), poll(frames))
		}
	}
	p.do(do(`swap(); hold(); window.page = (m) => window.first.replace('Some text', '<form data-hui-leave-guard data-cui-rpc="/other" data-cui-rpc-method="POST"><input type="range" name="sent" value="0" max="' + m + '"><input name="later"></form>'); put(100)`), poll(frames),
		do(`one('sent').value = 20; one('sent').form.requestSubmit()`), poll(`gates.length === 1`), do(`put(10)`), poll(frames), do(`window.heard = 0; gates[0](refusal())`), poll(frames), poll(frames)).eq(asks, "10,,true,1").
		do(do(late+`swap(); hold(); window.page = (v) => window.first.replace('Some text', '<form data-hui-leave-guard data-cui-rpc="/other" data-cui-rpc-method="POST"><input name="sent" value="' + v + '"><input name="later"></form>'); put('')`), poll(frames),
			do(`one('sent').value = 'x'; one('sent').form.requestSubmit()`), poll(`gates.length === 1`), do(`window.taken = 0; document.addEventListener('gofastr:formresult', () => taken++); window.answer = late('ok'); gates[0](answer)`), poll(`taken === 1`),
			do(`put('')`), poll(frames), do(`window.heard = 0; answer.end()`), poll(frames), poll(frames)).eq(asks, "x,,false,0").
		do(do(`hold(); const r = document.querySelector('#region'), f = document.createElement('form'); f.method = 'post'; f.action = '/other'; f.setAttribute('data-cui-spa', ''); r.before(f); f.append(r); window.page = (v) => window.first.replace('Some text', '<input name="sent" value="' + v + '">'); put('')`), poll(frames),
			do(`one('sent').value = 'x'; one('sent').form.requestSubmit()`), poll(`gates.length === 1`), do(`put('')`), poll(frames), do(`window.old = new WeakRef(one('sent')); put('')`), poll(frames)).gc(`!!old.deref()`).
		do(do(`window.old = new WeakRef(one('sent')); window.heard = 0; gates[0](new Response(''))`), poll(frames), poll(frames)).eq(`[one('sent').value, heard]`, "x,1").
		do(do(`put('')`), poll(frames)).gc(`!!old.deref()`)
	openFields(t).do(do(`hold(); el('a', 'input').focus()`), write("no"), poll(`gates.length === 1`), do(`swap()`), poll(frames), do(`gates[0](refusal())`), poll(pause), poll(pause)).eq(`[`+textJS+`, gates.length]`, "no,1")
}

func TestAnAnswerToAFormAroundTheBoard(t *testing.T) {
	chromedptest.Parallel(t)
	p := openSent(t).do(do(`hold(); const f = document.createElement('form'), r = document.querySelector('#region'); f.id = 'around'; r.before(f); f.append(r); for (const [k, v] of [['rpc', '/other'], ['rpc-method', 'POST'], ['rpc-signal', 'board'], ['rpc-success-toast', 'Sent']]) f.setAttribute('data-cui-' + k, v); window.page = (v) => window.first.replace('Some text', '<input name="sent" value="' + v + '"><button id="add" type="button" data-cui-rpc="/other" data-cui-rpc-signal="board" data-cui-rpc-success-toast="Sent">Add</button>')`))
	for _, by := range []string{"#around", "#add"} {
		p.do(do(`hold(); put('')`), poll(frames), do(`one('sent').value = 'x'; fire('`+by+`')`), poll(`gates.length === 1`), do(`gates[0](reply(''))`), poll(frames), poll(frames)).eq(`one('sent').value`, "")
	}
}

func TestAnUpdateDuringASave(t *testing.T) {
	chromedptest.Parallel(t)
	p := openFields(t).do(do(`hold(); el('a', 'input').focus()`), write("hel"), poll(`gates.length === 1`), do(`swap()`), poll(frames)).
		eq(`[`+textJS+`, document.activeElement === el('a', 'input')]`, "hel,true").
		do(write("lo"), do(`swap((h) => h.replace('name="text"', 'name="text" value="hel"'))`), poll(frames)).eq(`[`+textJS+`, el('a', 'input').defaultValue]`, "hello,hel").
		do(poll(`gates.length === 2`), do(`gates[1]()`), poll(`el('a', 'input').defaultValue === 'hello'`))
	if got := p.f.said(); got != `"hello"` {
		t.Errorf("said = %s", got)
	}
	p.do(do(`window.first = document.querySelector('#region').innerHTML; window.old = new WeakRef(document.querySelector('canvas')); el('a', 'input').select()`), write("no"), poll(`gates.length === 3`), do(`gates[2](refusal())`), poll(frames), do(`swap()`), poll(frames), do(`swap()`)).
		gc(`!!old.deref()`).do(poll(pause)).eq(`[`+textJS+`, !!old.deref(), gates.length]`, "no,false,3").
		do(do(`window.__gofastr.fetch = real; const live = el('a', '[data-cui-rpc]').cloneNode(false), r = document.querySelector('#region'); live.setAttribute('data-cui-rpc', '/other'); live.setAttribute('data-cui-rpc-method', 'GET'); r.before(live); live.append(r); el('b', '[name=plain]').focus()`), write("x"), poll(`el('b', '[name=plain]').value === ''`), poll(pause), poll(pause))
	if got := p.f.said(); got != `"hello", other` {
		t.Errorf("said = %s", got)
	}
}

func TestADroppedChangeGoesAgain(t *testing.T) {
	chromedptest.Parallel(t)
	p := openBoard(t).do(do(`hold()`), step("b", "ArrowDown"), poll(`gates.length === 1`), do(`fire('#other')`), poll(`gates.length === 2`), do(`gates[1]()`), poll(`gates.length === 3`)).
		eq(`[at('b'), el('b').dataset.fuiBoardAt]`, "400 60,400 40").
		do(do(`gates[2]()`), poll(`el('b').dataset.fuiBoardAt === '400 60' && `+idle)).logEq("other, b to 400 60").
		do(do(`hold(true)`), step("b", "ArrowDown"), poll(`gates.length === 1`), do(`fire('#other')`), poll(`gates.length === 2`), do(`gates[1]()`), poll(`el('b').dataset.fuiBoardAt === '400 80' && `+idle), poll(frames),
			do(`el('b', '[data-fui-board-out]').click(); el('stuck', '[data-fui-board-in]').click()`), poll(`gates.length === 3`), do(`fire('#other')`), poll(`gates.length === 4`))
	if strings.Contains(p.ask(`said()`), "joined") {
		t.Error("said joined early")
	}
	p.do(do(`gates[3]()`), poll(`said().includes('Third')`), poll(frames)).logEq("other, b to 400 60, b to 400 80, other, b out stuck in, other").eq(`[gates.length, el('b', '[data-fui-board-out]').ariaPressed]`, "4,false")
}

func TestAChangeOvertakenOnTheNextPage(t *testing.T) {
	chromedptest.Parallel(t)
	const toasts = `[...document.querySelectorAll('#cui-toast-fallback strong')].map((el) => el.textContent)`
	p := openBoard(t)
	check := func(asked, said string) {
		p.do(poll(idle), poll(`(`+toasts+`).length > 0 || new Promise((r) => setTimeout(() => r(true), 500))`))
		for i := 0; i < 200 && p.h.log() != asked; i++ {
			time.Sleep(20 * time.Millisecond)
		}
		p.logEq(asked).eq(toasts, said)
	}
	p.visitRecord("1").do(do(`hold()`), step("a", "ArrowDown"), step("b", "ArrowDown"), poll(`gates.length === 1`)).visitRecord("2").do(do(`fire('#other')`), poll(`gates.length === 2`), do(`gates[1]()`))
	check("other", `Some changes to "Record 1" may not be saved.`)
	p.do(do(`document.querySelector('#cui-toast-fallback').replaceChildren(); hold()`), step("a", "ArrowDown"), poll(`gates.length === 1`), do(`fire('#other')`), poll(`gates.length === 2`)).visitRecord("1").do(do(`gates[1]()`))
	check("other, other", `Some changes to "Three steps" may not be saved.`)
	p.do(do(`document.querySelector('#cui-toast-fallback').replaceChildren(); hold()`), step("a", "ArrowDown"), step("b", "ArrowDown"), poll(`gates.length === 1`), do(`fire('#other')`), poll(`gates.length === 2`), do(`gates[1]()`), poll(`gates.length === 3`)).visitRecord("2").do(do(`gates[2]()`), poll(`gates.length === 4`), do(`gates[3]()`))
	check("other, other, other, a to 40 60, b to 400 60", "")
	p.do(do(`hold()`), step("stuck", "ArrowDown"), poll(`gates.length === 1`), do(`gates[0](new Response(new ReadableStream({ start: (b) => { window.body = b; } }), { headers: { 'Content-Type': 'text/html' } }))`), poll(frames)).visitRecord("1").do(do(`fire('#other')`), poll(`gates.length === 2`), do(`body.error(new DOMException('', 'AbortError')); gates[1]()`))
	check("other, other, other, a to 40 60, b to 400 60, other", "")
	p.do(do(`hold(); fire('#other')`), poll(`gates.length === 1`), step("a", "ArrowDown"), poll(frames)).visitRecord("2").do(do(`document.querySelector('#more').setAttribute('data-cui-rpc-signal', 'else'); fire('#more')`), poll(`gates.length === 2`), do(`gates[1](); gates[0]()`), poll(`gates.length === 3`), do(`gates[2]()`))
	check("other, other, other, a to 40 60, b to 400 60, other, other, other, a to 40 80", "")
	p.do(do(`hold(); fire('#other')`), poll(`gates.length === 1`), step("a", "ArrowDown"), poll(frames)).visitRecord("1").do(do(`fire('#other')`), poll(`gates.length === 2`), do(`gates[1]()`))
	check("other, other, other, a to 40 60, b to 400 60, other, other, other, a to 40 80, other", `Some changes to "Record 2" may not be saved.`)
	p.do(poll(`view()?.ariaLabel === 'Three steps' && !!el('a').style.left`), do(`document.querySelector('#cui-toast-fallback').replaceChildren(); hold(); fire('#other')`), poll(`gates.length === 1`), step("a", "ArrowDown"), poll(frames), do(`fire('#other')`), poll(`gates.length === 2`)).visitRecord("2").do(do(`gates[1]()`))
	check("other, other, other, a to 40 60, b to 400 60, other, other, other, a to 40 80, other, other", `Some changes to "Three steps" may not be saved.`)
}

func TestABoardOvertakesNothing(t *testing.T) {
	chromedptest.Parallel(t)
	p := openBoard(t).do(do(`swap((h) => h + h.replaceAll('id="board', 'id="late'))`), poll(`!!document.querySelector('#late [data-fui-board-node]')?.style.left`),
		do(`hold()`), step("a", "ArrowDown"), step("b", "ArrowDown"), poll(`gates.length === 1`),
		do(`document.querySelector('#late [data-fui-board-node="stuck"] `+grip+`').focus(); type('keydown', 'ArrowDown'); type('keyup', 'ArrowDown')`), poll(frames))
	for i := range 3 {
		p.do(poll(fmt.Sprintf(`gates.length === %d`, i+1)), do(fmt.Sprintf(`gates[%d]()`, i)))
	}
	p.do(poll(`answers === 3`)).logEq("a to 40 60, b to 400 60, stuck to 400 260")
}

func TestAChangeGoesNoMoreThanItMust(t *testing.T) {
	chromedptest.Parallel(t)
	const busy = `for (const s of ['lamp', '']) { const l = document.createElement('i'); l.className = 'cui-loading'; if (s) l.setAttribute('data-cui-rpc-signal', s); document.body.append(l); l.setAttribute('aria-busy', 'true'); setTimeout(() => l.remove()); }`
	openBoard(t).do(do(`hold()`), step("b", "ArrowDown"), poll(`gates.length === 1`), do(`fire('#other')`), poll(`gates.length === 2`), do(`gates[1]()`), poll(`gates.length === 3`), do(`gates[2](refusal())`), poll(idle), poll(frames)).
		eq(`[gates.length, at('b'), document.querySelector('#other').inert]`, "3,400 40,false").
		do(do(`hold()`), step("b", "ArrowDown"), poll(`gates.length === 1`), do(busy), poll(frames), do(`gates[0](refusal())`), poll(idle), poll(frames)).eq(`[gates.length, at('b')]`, "1,400 40").
		do(do(`hold(true)`), step("b", "ArrowDown"), poll(`gates.length === 1`), do(`el('b', '[data-fui-board-out]').click(); el('stuck', '[data-fui-board-in]').click(); fire('#other')`), poll(`gates.length === 2`), do(`gates[1]()`), poll(`gates.length === 3`), do(`gates[2]()`), poll(`said().includes('Third') && `+idle)).
		logEq("other, b to 400 60, other, b out stuck in").
		do(do(`hold(); swap((h) => h.replaceAll(' data-cui-rpc-signal="board"', ''))`), poll(frames), step("b", "ArrowDown"), step("a", "ArrowDown"), poll(`gates.length > 0`), do(busy), poll(frames)).eq(`gates.length`, "1").
		do(do(`gates[0]()`), poll(`gates.length === 2`), do(`gates[1]()`), poll(idle), poll(frames)).eq(`[gates.length, at('b'), at('a')]`, "2,400 60,40 60")
}

func TestNewControlsWait(t *testing.T) {
	chromedptest.Parallel(t)
	openBoard(t).do(do(`hold()`), step("b", "ArrowDown"), poll(`gates.length === 1`), do(`swap((h) => h.replace('Some text', '<button data-cui-rpc="/other" data-cui-rpc-signal="board" name="new">New</button>'))`), poll(frames)).
		eq(`[el('b', '[name=new]').inert, at('b')]`, "true,400 60").
		do(do(`document.querySelector('#region').append(Object.assign(document.createElement('button'), { id: 'beside' })); document.querySelector('#beside').setAttribute('data-cui-rpc-signal', 'board'); document.querySelector('#beside').focus()`),
			do(`swap((h) => h + '<button id="beside" data-cui-rpc="/other" data-cui-rpc-signal="board">Beside</button>')`), poll(frames)).eq(`[document.activeElement.id, document.querySelector('#beside').inert, document.querySelector('#other').inert]`, "beside,false,true").
		do(do(`gates[0]()`), poll(`el('b').dataset.fuiBoardAt === '400 60' && `+idle),
			do(`document.activeElement.blur(); const other = document.querySelector('#other'), box = document.createElement('div'); box.setAttribute('data-cui-rpc-signal', 'board'); other.before(box); box.append(document.createElement('select'), other); fire('#other')`), poll(`gates.length === 2`)).
		eq(`[box.inert, box.firstChild.inert, other.inert]`, "false,true,false")
}

func TestWhatCanBeUsedMeanwhile(t *testing.T) {
	chromedptest.Parallel(t)
	const st = `[...document.querySelectorAll('#region form, #alone')].map((el) => Number(el.inert)).join('') + ' ' + [...el('b', 'form').elements].map((el) => Number(!!el.closest('[inert]'))).join('') + ' ' + (document.activeElement.name || '')`
	const own = `['#region', '#inside', '#board-zoom-in'].map((id) => document.querySelector(id).closest('[inert]')?.id), !!el('a', '` + grip + `').closest('[inert]'), !!el('a', '[data-fui-board-out]').closest('[inert]')`
	openBoard(t).do(do(`const ask = ' data-cui-rpc-signal="board" data-cui-rpc=', form = (to, more = '') => '<form' + ask + to + '><input name="one">' + more + '</form>'; window.put = () => swap((h) => h.replace(/<button(?=[^>]*id="inside")/, form('/other') + '<button').replace('Some text', form('/other', '<input name="two"><button type="button"' + ask + '/other>Remove</button>') + form('/text') + form('/other')) + form('/other') + form('/other') + form('/text') + '<button id="alone"' + ask + '/other>Alone</button>'); window.go = (f) => window.__gofastr.dispatchRPC(f); put()`), poll(frames),
		do(`hold(); el('b', '[name=one]').focus(); go(el('b', 'form'))`), poll(`gates.length === 1`)).eq(st, "10111111 001 one").
		do(do(`put(); el('b', 'form').before(Object.assign(document.createElement('button'), { id: 'first' })); document.querySelector('#first').setAttribute('data-cui-rpc', '/text')`), poll(frames)).eq(st, "10111111 001 one").
		do(do(`gates[0]()`), poll(`!document.querySelector('#other').inert`), do(`put()`), poll(frames), do(`document.activeElement.blur(); hold(); go(document.querySelectorAll('#region form')[4])`), poll(`gates.length === 1`)).eq(st, "11110111 111 ").
		do(do(`put()`), poll(frames)).eq(st, "11110011 111 ").
		do(do(`gates[0]()`), poll(`!document.querySelector('#other').inert`), do(`put()`), poll(frames), do(`hold(); go(document.querySelector('#alone'))`), poll(`gates.length === 1`), do(`put()`), poll(frames)).eq(st, "11111111 111 ").
		do(do(`gates[0]()`), poll(`!document.querySelector('#other').inert`), do(`hold(); const r = document.querySelector('#region'), box = document.createElement('div'); r.before(box); box.append(r); box.setAttribute('data-cui-rpc-signal', 'board'); fire('#other')`), poll(`gates.length === 1`)).eq(`[`+own+`]`, ",inside,,false,false")
}

func TestARequestBeforeTheBoard(t *testing.T) {
	chromedptest.Parallel(t)
	h, base := startHost(t)
	p := openPage(t, base+"/shown")
	p.h = h
	p.do(do(`hold(); document.querySelector('#other').click()`), poll(`gates.length === 1`),
		do(`if (window.__gofastr.loadedModules['canvas-board-send']) throw new Error('too soon'); window.asks = document.createElement('i'); asks.setAttribute('data-cui-rpc-signal', 'board'); asks.setAttribute('aria-busy', 'true'); document.body.append(asks.cloneNode(), asks); asks.className = 'cui-loading'; window.__gofastr.navigate('/')`),
		poll(`view()?.ariaLabel === 'Three steps' && !!window.__gofastr.loadedModules['canvas-board-edit']`), step("b", "ArrowDown"), poll(frames)).eq(`[at('b'), !!document.querySelector('[data-fui-board-send]')]`, "400 60,false").
		do(do(`const f = document.createElement('form'); f.setAttribute('data-cui-rpc', '/other'); f.setAttribute('data-cui-rpc-signal', 'board'); document.body.append(f); for (const el of [f, document.querySelector('#more')]) el.setAttribute('aria-busy', 'true'); asks.removeAttribute('aria-busy'); window.__gofastr.fetch = real`), poll(`el('b').dataset.fuiBoardAt === '400 60'`))
	if !strings.HasSuffix(h.log(), "b to 400 60") {
		t.Errorf("log = %s", h.log())
	}
}

func TestAMoveThatWaitsForItsCode(t *testing.T) {
	chromedptest.Parallel(t)
	openBoard(t).visitRecord("1").do(do(`window.dispatch = window.__gofastr.dispatchRPC; window.__gofastr.dispatchRPC = () => {}`), step("a", "ArrowDown"), poll(frames),
		do(`window.__gofastr.dispatchRPC = dispatch`)).visitRecord("2").do(step("a", "ArrowRight"), poll(`el('a').dataset.fuiBoardAt === '60 40'`)).logEq("1 a to 40 60, 2 a to 60 40")
}

func TestTwoBoardsInOneRegion(t *testing.T) {
	chromedptest.Parallel(t)
	const seen = `[window.__gofastr._board.boardOf(document.querySelector('#late')).zoom, late('[name]').value, document.activeElement === late('[name]'), document.querySelector('#late').classList.contains('is-joining'), said()]`
	p := openBoard(t).do(do(`window.both = () => swap((h) => { h = h.replace('Some text', '<input name="note">'); return h + h.replaceAll('id="board', 'id="late'); }); both()`), poll(`!!document.querySelector('#late [data-fui-board-node]')?.style.left`),
		do(`window.late = (s) => document.querySelector('#late [data-fui-board-node="b"] ' + s); document.querySelector('#late-zoom-in').click(); late('[name]').value = 'typed'; late('[name]').focus(); late('[data-fui-board-out]').click(); late('[name]').focus()`))
	before := p.ask(seen)
	p.do(do(`both()`), poll(frames), do(`both()`), poll(frames)).eq(seen, before)
	if !strings.HasPrefix(before, "1.25,typed,true,true,") || !strings.Contains(before, "Choose what Second goes to") {
		t.Errorf("second board = %s", before)
	}
}

func TestTheBoardSpeaksInADialog(t *testing.T) {
	chromedptest.Parallel(t)
	const line = `[...document.querySelectorAll('p[role=status].fui-visually-hidden')].map((e) => e.closest('dialog, #region, main, body').id || e.parentNode.tagName)`
	openBoard(t).eq(line, "BODY").
		do(do(`const box = document.createElement('dialog'); box.id = 'box'; document.body.append(box); box.append(document.querySelector('#region')); box.showModal()`), step("b", "ArrowDown")).
		eq(`[`+line+`, said()]`, "box,Second is 400 across and 60 down.").
		do(poll(`el('b').dataset.fuiBoardAt === '400 60' && `+idle), do(`document.activeElement.blur(); box.close(); document.body.append(document.querySelector('#region')); document.querySelector('#region').dataset.cuiWidget = ''; swap()`)).eq(line, "region")
}

func TestABoardInAPane(t *testing.T) {
	chromedptest.Parallel(t)
	closed := []action{do(`history.back()`), poll(`!document.querySelector('#cui-intercept') && location.pathname === '/none'`)}
	const where = `[location.pathname + location.search, !!document.querySelector('#cui-intercept'), document.querySelectorAll('[data-fui-board-send]').length]`
	for name, tc := range map[string]struct {
		leave     []action
		id, where string
	}{
		"closed":       {closed, "", "/none,false,0"},
		"another pane": {append(closed, click("to-2"), showsRecord("2")), "2", "/pane?id=2,true,0"},
		"the next":     {[]action{click("next"), showsRecord("2")}, "2", "/pane?id=2,true,0"},
		"itself":       {[]action{do(`window.was = view()`), click("again"), poll(`view() !== was`), showsRecord("1")}, "1", "/pane?again&id=1,true,0"},
	} {
		t.Run(name, func(t *testing.T) {
			p := openPane(t).do(do(`hold()`), step("a", "ArrowDown"), step("b", "ArrowDown"), poll(`gates.length === 1`)).do(tc.leave...).
				do(poll(frames), do(`gates[0]()`), poll(`gates.length === 2`), do(`gates[1](); window.__gofastr.fetch = real`), poll(`answers === 2`), poll(idle), poll(frames)).eq(where, tc.where).logEq("1 a to 40 60, 1 b to 400 60")
			if tc.id == "" {
				p.do(click("to-1"), showsRecord("1")).eq(`[at('a'), at('b')]`, "40 60,400 60")
				return
			}
			p.do(step("a", "ArrowDown"), poll(`el('b').dataset.fuiBoardAt === '400 60' && `+idle)).eq(where, "/pane?moved&id="+tc.id+",true,1").
				eq(`[!!document.querySelector('#cui-intercept p[role=status].fui-visually-hidden'), said()]`, "true,First is 40 across and 60 down.")
			if !strings.HasSuffix(p.h.log(), ", "+tc.id+" a to 40 60") {
				t.Errorf("log = %s", p.h.log())
			}
		})
	}
}

func TestALateAnswerInAPane(t *testing.T) {
	chromedptest.Parallel(t)
	for name, tc := range map[string]struct{ own, wait, shows, then string }{
		"an ID": {"own", "400 60,1", "1", "2 b to 400 60"}, "a signal": {"signal", "400 60,2", "2", "2 b to 400 60, 2 a to 40 60"},
	} {
		t.Run(name, func(t *testing.T) {
			open := func(link, id string) action {
				return do(`{ const to = document.querySelector('#` + link + `'); to.setAttribute('href', to.getAttribute('href') + '&` + tc.own + `=-` + id + `'); to.click(); }`)
			}
			p := openBoard(t).do(do(`window.__gofastr.navigate('/none')`), poll(`location.pathname === '/none' && !!document.querySelector('#to-1')`), open("to-1", "1"), showsRecord("1"),
				do(`hold()`), click("undo"), poll(`gates.length === 1`), open("next", "2"), showsRecord("2"), step("b", "ArrowDown"), poll(frames)).eq(`[at('b'), gates.length]`, tc.wait).
				do(do(`gates[0]()`), poll(`gates.length === 2`), showsRecord(tc.shows), do(`gates[1](); window.__gofastr.fetch = real`), poll(`answers === 2`), poll(idle), poll(frames))
			if tc.shows == "2" {
				p.do(step("a", "ArrowDown"), poll(`el('a').dataset.fuiBoardAt === '40 60' && `+idle), showsRecord("2"))
			}
			p.logEq(tc.then)
		})
	}
}

func TestEscapeInAPane(t *testing.T) {
	chromedptest.Parallel(t)
	for _, what := range []string{"wire", "drag"} {
		t.Run(what, func(t *testing.T) {
			p := openPane(t).do(click("next"), showsRecord("2"))
			from := p.mid(`el('b', '` + grip + `')`)
			begin := []action{do(`el('b', '[data-fui-board-out]').click()`)}
			if what == "drag" {
				begin = []action{press(from), drag(from.by(20, 20)), drag(from.by(50, 50))}
			}
			esc := func(want string) {
				p.do(do(`window.began = !!was.querySelector('.is-joining, .is-held'); type('keydown', 'Escape')`)).eq(`[began, !!was.querySelector('.is-joining, .is-held'), !!document.querySelector('#cui-intercept')]`, want)
			}
			p.do(append(begin, do(`window.was = document.querySelector('#opened')`))...)
			esc("true,false,true")
			p.do(drop(from.by(50, 50))).do(append(begin, do(`history.back()`), poll(`!was.isConnected`), showsRecord("1"))...)
			esc("true,false,false")
		})
	}
}

func TestABoardInAnotherWidget(t *testing.T) {
	chromedptest.Parallel(t)
	openBoard(t).do(do(`hold(); document.querySelector('#region').replaceChildren(); window.put = (id) => { const box = document.createElement('div'), h = first.replaceAll('"/move"', '"/move?id=' + id + '"'); box.dataset.cuiWidget = 'record'; box.innerHTML = window.__gofastr._html?.(h) ?? h; document.body.append(box); return box; }; window.box = put(1)`),
		poll(`!!el('a')?.style.left`), step("a", "ArrowDown"), step("b", "ArrowDown"), poll(`gates.length === 1`),
		do(`box.remove(); put(2)`), poll(`!!el('a')?.style.left`), poll(frames), do(`gates[0]()`), poll(`gates.length === 2`), do(`gates[1]()`), poll(`answers === 2`)).logEq("1 a to 40 60, 1 b to 400 60")
}

func TestARefusedWireIsNotJoined(t *testing.T) {
	chromedptest.Parallel(t)
	p := openBoard(t).do(do(`window.__gofastr.fetch = async () => refusal(); el('b', '[data-fui-board-out]').click(); el('stuck', '[data-fui-board-in]').click()`), poll(`!!document.querySelector('[data-fui-board-send]')`), poll(idle), poll(frames))
	if strings.Contains(p.ask(`said()`), "Third") {
		t.Error("said Third after refusal")
	}
	p.eq(`[...document.querySelectorAll('#other, #more')].map((el) => el.inert)`, "false,false")
}

func TestAnAnswerThatBreaksOff(t *testing.T) {
	chromedptest.Parallel(t)
	openBoard(t).do(do(`hold(); window.cut = () => new Response(new ReadableStream({ start: (it) => { it.enqueue(new Uint8Array(9)); it.error(new Error('cut')); } }), { headers: { 'Content-Type': 'text/html' } }); el('b', '[data-fui-board-out]').click(); el('stuck', '[data-fui-board-in]').click()`),
		step("b", "ArrowDown"), step("a", "ArrowDown"), poll(`gates.length === 1`), do(`gates[0](cut())`), poll(`gates.length === 2`), poll(frames)).eq(`[said().includes('Third'), at('b')]`, "false,400 60").
		do(do(`gates[1](cut())`), poll(`gates.length === 3`), poll(frames)).eq(`[at('b'), at('a')]`, "400 40,40 60").
		do(do(`gates[2]()`), poll(`el('a').dataset.fuiBoardAt === '40 60' && `+idle), poll(frames), step("b", "ArrowDown"), poll(`gates.length === 4`), do(`gates[3]()`), poll(`el('b').dataset.fuiBoardAt === '400 60' && `+idle)).logEq("a to 40 60, b to 400 60")
	openBoard(t).do(do(late+`swap((h) => h.replaceAll('id="board', 'id="kept')); document.body.append(document.querySelector('#region'))`), poll(`!!el('b')?.style.left`), poll(frames),
		do(`hold()`), step("b", "ArrowDown"), poll(`gates.length === 1`), do(`gates[0](refusal())`), poll(`at('b') === '400 40'`), step("b", "ArrowDown"), poll(`gates.length === 2`), do(`window.answer = late(''); gates[1](answer)`), poll(pause),
		do(`window.__gofastr.navigate('/none')`), poll(`document.querySelector('main').textContent.includes('No board')`), do(`answer.end()`), poll(idle), poll(frames)).eq(`at('b')`, "400 60")
}

func TestAPageThatWasLeftIsLetGo(t *testing.T) {
	chromedptest.Parallel(t)
	p := openBoard(t).do(do(`window.left = []`))
	for _, id := range []string{"1", "2", "3"} {
		p.visitRecord(id).do(step("a", "ArrowDown"), poll(`document.querySelectorAll('[data-fui-board-send]').length === 1 && `+idle), do(`left.push(new WeakRef(document.querySelector('canvas')))`))
	}
	const place = `zoom() + ' ' + Math.round(mid(el('a')).x)`
	before := p.ask(`(document.querySelector('#board-zoom-in').click(), ` + place + `)`)
	p.do(do(`window.__gofastr.navigate('/none')`), poll(`!view()`), poll(frames)).eq(`[document.querySelectorAll('[data-fui-board-send]').length, document.querySelectorAll('p[role=status].fui-visually-hidden').length]`, "0,0").
		gc(`left.some((ref) => ref.deref())`).eq(`left.map((ref) => !!ref.deref())`, "false,false,false").
		do(chromedp.NavigateBack(), poll(`view()?.ariaLabel === 'Record 3' && !!el('a').style.left`)).eq(place, before)
}

func TestAnUpdateRightAfterAKey(t *testing.T) {
	chromedptest.Parallel(t)
	p := openBoard(t).do(do(`for (let i = 0; i < 3; i++) document.querySelector('#board-zoom-in').click(); view().scrollTo(0, 0)`), poll(frames),
		do(`el('stuck', '`+grip+`').focus({ preventScroll: true }); type('keydown', 'ArrowDown', { shiftKey: true }); window.was = sizes(); swap()`), poll(frames))
	if got := p.ask(`[sizes() === was, was !== '0 0', sizes(), was]`); !strings.HasPrefix(got, "true,true") {
		t.Errorf("scroll lost: %s", got)
	}
}

func TestAnAnswerToABoardThatIsAway(t *testing.T) {
	chromedptest.Parallel(t)
	const place = `zoom() + ' ' + sizes()`
	p := openBoard(t).do(do(`for (let i = 0; i < 3; i++) document.querySelector('#board-zoom-in').click(); hold()`), step("a", "ArrowDown"), poll(`gates.length === 1`), poll(frames))
	before := p.ask(place)
	p.do(do(`const r = window.fetch; window.fetch = async () => { window.fetch = r; return refusal(); }; document.querySelector('#region').replaceChildren(); gates[0]()`), poll(idle), poll(frames), do(`swap()`), poll(frames)).eq(`[at('a'), `+place+`]`, "40 40,"+before)
}

func TestAClickBeforeTheBoardIsReady(t *testing.T) {
	chromedptest.Parallel(t)
	openBoard(t).do(do(`swap(); el('b').click(); el('b', '[data-fui-board-out]').click()`), poll(frames)).eq(`document.querySelector('#board').classList.contains('is-joining')`, "false")
}

func TestAControlBesideTheBoardKeepsTheFocus(t *testing.T) {
	chromedptest.Parallel(t)
	openBoard(t).do(do(`window.two = [1, 2].map(() => { const el = document.createElement('button'); el.setAttribute('aria-controls', 'both'); document.body.append(el); return el; }); two[1].focus(); swap()`), poll(frames)).eq(`two.indexOf(document.activeElement)`, "1").
		do(do(`window.beside = () => swap((h) => '<button id="run">Run</button><button>Stop</button><button aria-controls="list">Menu</button>' + h); beside()`), poll(`!!el('b')?.style.left`), do(`document.querySelector('#run').focus()`), do(`beside()`), poll(frames)).eq(`document.activeElement.id`, "run").
		do(do(`document.querySelector('[aria-controls=list]').focus(); beside()`), poll(frames)).eq(`document.activeElement.textContent`, "Menu").
		do(do(`document.querySelector('#run + button').focus(); beside()`), poll(frames)).eq(`document.activeElement.tagName`, "BODY")
}
