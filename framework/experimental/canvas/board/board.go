// Package board shows nodes joined by wires that a reader pans, zooms and rearranges.
package board

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas/board/internal/look"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// Limit is how far from (0, 0) a node can be, each way.
const Limit = 8000

//go:embed board.js
var boardJS string

//go:embed keep.js
var keepJS string

//go:embed view.js
var viewJS string

//go:embed send.js
var sendJS string

//go:embed edit.js
var editJS string

var (
	_ = registry.RegisterBehavior("canvas-board", boardJS, registry.Markers("[data-fui-board]"), registry.Requires("canvas"))
	_ = registry.RegisterBehavior("canvas-board-keep", keepJS, registry.Markers("[data-fui-board]"), registry.Requires("canvas-board"))
	_ = registry.RegisterBehavior("canvas-board-view", viewJS, registry.Markers("[data-fui-board]"), registry.Requires("canvas-board-keep"))
	_ = registry.RegisterBehavior("canvas-board-send", sendJS, registry.Markers("[data-fui-board-edit]"), registry.Requires("canvas-board-view"))
	_ = registry.RegisterBehavior("canvas-board-edit", editJS, registry.Markers("[data-fui-board-edit]"), registry.Requires("canvas-board-send"))
)

// Config configures one board. ID and Label are required.
type Config struct {
	// ID is the same each time: the browser finds the reader's zoom and place by it.
	ID string
	// Label says what the board shows, for screen readers.
	Label string
	Nodes []Node
	Wires []Wire
	// Move receives a node the reader moved, which its handler reads with Moved. While one
	// is out, the page's other controls that set the same signal cannot be used.
	Move interactive.Action
	// Connect receives a wire the reader drew, which its handler reads with Connected.
	Connect interactive.Action
	// Ctx is the request's context, which picks the language; nil uses English.
	Ctx        context.Context
	Class      string
	ExtraAttrs html.Attrs
}

// Node is one box, with its left top corner at (X, Y). ID and Label are required.
type Node struct {
	ID string
	// Label is its title and names its ports for a screen reader, so nodes need different ones.
	Label string
	Icon  render.HTML
	X, Y  float64
	Body  render.HTML
	// In are the ports on the left, where wires end, and Out those on the right.
	In, Out []Port
}

// Port is where a wire meets a node. The only port of a side needs no Label.
type Port struct {
	ID    string
	Label string
}

// Wire goes from the port Out of the node From to the port In of the node To.
type Wire struct {
	From, Out, To, In string
	// Color defaults to canvas.TextSubtle.
	Color canvas.Color
	// Middle is HTML at the middle of the wire, such as a button that removes it.
	Middle render.HTML
}

var (
	gripHelp = i18n.Define("board.grip_help", "Arrow keys move it, and Shift with an arrow key moves it further.")
	portOut  = i18n.Define("board.port_out", "Connect {{node}}")
	portIn   = i18n.Define("board.port_in", "To {{node}}")
	goesTo   = i18n.Define("board.goes_to", "Goes to {{node}}")
	zoomIn   = i18n.Define("board.zoom_in", "Zoom in")
	zoomOut  = i18n.Define("board.zoom_out", "Zoom out")
	zoomFit  = i18n.Define("board.zoom_fit", "Show everything")

	outNamed  = i18n.Define("board.port_out_named", "Connect {{node}}: {{port}}")
	inNamed   = i18n.Define("board.port_in_named", "To {{node}}: {{port}}")
	goesNamed = i18n.Define("board.goes_to_named", "{{port}}: Goes to {{node}}")
	wireName  = i18n.Define("board.wire", "{{from}} to {{to}}")
)

var said = map[string]i18n.Phrase{
	"at":     i18n.Define("board.said_at", "{{node}} is {{x}} across and {{y}} down."),
	"join":   i18n.Define("board.said_join", "Choose what {{node}} goes to. Escape stops."),
	"joined": i18n.Define("board.said_joined", "{{from}} goes to {{to}}."),
	"stop":   i18n.Define("board.said_stop", "Stopped. There is no new wire."),
	"zoom":   i18n.Define("board.said_zoom", "{{percent}}%"),
	"lost":   i18n.Define("board.said_lost", "Your last change to \"{{board}}\" may not be saved."),
}

type wiring struct {
	Wires [][4]string       `json:"wires"`
	Say   map[string]string `json:"say"`
}

// Render returns the board. It panics on a mistake, such as a Wire that ends at no port.
func Render(cfg Config) render.HTML {
	check(cfg)
	data := wiring{Wires: [][4]string{}, Say: map[string]string{}}
	for name, phrase := range said {
		data.Say[name] = phrase.Text(cfg.Ctx)
	}
	helpID := cfg.ID + "-help"
	var over []render.HTML
	for _, n := range cfg.Nodes {
		over = append(over, cfg.node(n, helpID))
	}
	for i, w := range cfg.Wires {
		data.Wires = append(data.Wires, [4]string{w.From, w.Out, w.To, w.In})
		if w.Middle != "" {
			over = append(over, render.Tag("div", map[string]string{
				"class": look.Style.BoardMiddle(), "data-fui-board-middle": strconv.Itoa(i), "role": "group",
				"aria-label": wireName.Text(cfg.Ctx, map[string]any{"from": cfg.nodeOf(w.From).Label, "to": cfg.nodeOf(w.To).Label}),
			}, w.Middle))
		}
	}
	payload, err := json.Marshal(data)
	if err != nil {
		panic("board: encode wires: " + err.Error())
	}
	attrs := html.SafeExtraAttrs(cfg.ExtraAttrs)
	if attrs == nil {
		attrs = html.Attrs{}
	}
	attrs["data-fui-board"] = string(payload)
	if !cfg.Move.IsZero() || !cfg.Connect.IsZero() {
		attrs["data-fui-board-edit"] = ""
	}
	return look.Style.Scope(html.Div(
		html.DivConfig{ID: cfg.ID, Class: cfg.Class, ExtraAttrs: attrs},
		render.Tag("div", map[string]string{"class": look.Style.BoardView(), "role": "group", "aria-label": cfg.Label, "tabindex": "0"},
			div(look.Style.BoardWorld(), cfg.drawing(), div(look.Style.BoardLayer(), over...))),
		cfg.tools(),
		render.Tag("p", map[string]string{"id": helpID, "hidden": ""}, render.Text(gripHelp.Text(cfg.Ctx))),
		render.Tag("template", nil, form("move", cfg.Move, "node", "x", "y"), form("connect", cfg.Connect, "from", "out", "to", "in")),
	))
}

func div(class string, parts ...render.HTML) render.HTML {
	return render.Tag("div", map[string]string{"class": class}, parts...)
}

// drawing records five calls for each wire, and for the one a reader draws; board.js fills them in.
func (cfg Config) drawing() render.HTML {
	return render.Tag("div", map[string]string{"class": look.Style.BoardDrawing(), "aria-hidden": "true"}, canvas.Render(canvas.Config{
		Width: 1, Height: 1, Label: cfg.Label,
		Draw: func(c *canvas.Context) {
			c.SetLineWidth(2)
			for _, w := range append(slices.Clone(cfg.Wires), Wire{Color: canvas.Accent}) {
				color := w.Color
				if color == "" {
					color = canvas.TextSubtle
				}
				c.SetStrokeStyle(color)
				c.BeginPath()
				c.MoveTo(0, 0)
				c.BezierCurveTo(0, 0, 0, 0, 0, 0)
				c.Stroke()
			}
		},
	}))
}

func (cfg Config) node(n Node, helpID string) render.HTML {
	title := render.Join(n.Icon, render.Text(n.Label))
	if !cfg.Move.IsZero() {
		title = render.Tag("button", map[string]string{
			"type": "button", "class": look.Style.BoardGrip(), "aria-describedby": helpID, "data-fui-board-grip": "",
		}, title)
	}
	parts := []render.HTML{render.Tag("p", map[string]string{"class": look.Style.BoardTitle()}, title), n.Body}
	if goes := cfg.goes(n); len(goes) > 0 {
		parts = append(parts, render.Tag("p", map[string]string{"class": look.Style.BoardGoes()}, goes...))
	}
	parts = append(parts,
		cfg.ports(n, n.In, "in", portIn, inNamed, look.Style.BoardPortsIn()),
		cfg.ports(n, n.Out, "out", portOut, outNamed, look.Style.BoardPortsOut()),
	)
	return render.Tag("div", map[string]string{
		"class": look.Style.BoardNode(), "role": "group", "aria-label": n.Label,
		"data-fui-board-node": n.ID, "data-fui-board-at": number(n.X) + " " + number(n.Y),
	}, parts...)
}

func (cfg Config) nodeOf(id string) Node {
	return cfg.Nodes[slices.IndexFunc(cfg.Nodes, func(n Node) bool { return n.ID == id })]
}

func (cfg Config) name(plain, named i18n.Phrase, n Node, p Port) string {
	if p.Label != "" {
		plain = named
	}
	return plain.Text(cfg.Ctx, map[string]any{"node": n.Label, "port": p.Label})
}

func (cfg Config) goes(n Node) []render.HTML {
	var out []render.HTML
	for _, w := range cfg.Wires {
		if w.From != n.ID {
			continue
		}
		if len(out) > 0 {
			out = append(out, render.VoidTag("br", nil))
		}
		out = append(out, render.Text(cfg.name(goesTo, goesNamed, cfg.nodeOf(w.To), n.Out[port(n.Out, w.Out)])))
	}
	return out
}

func (cfg Config) ports(n Node, ports []Port, side string, plain, named i18n.Phrase, class string) render.HTML {
	if len(ports) == 0 {
		return ""
	}
	var out []render.HTML
	for _, p := range ports {
		attrs := map[string]string{"class": look.Style.BoardPort(), "data-fui-board-" + side: p.ID}
		tag := "span"
		if !cfg.Connect.IsZero() {
			tag = "button"
			attrs["type"], attrs["aria-label"] = "button", cfg.name(plain, named, n, p)
			if side == "out" {
				attrs["aria-pressed"] = "false"
			}
		}
		parts := []render.HTML{render.Tag("span", map[string]string{"class": look.Style.BoardDot()})}
		if p.Label != "" {
			parts = append(parts, render.Tag("span", map[string]string{"class": look.Style.BoardName()}, render.Text(p.Label)))
		}
		out = append(out, render.Tag(tag, attrs, parts...))
	}
	return div(look.Style.BoardPorts()+" "+class, out...)
}

func (cfg Config) tools() render.HTML {
	button := func(icon string, label i18n.Phrase, does string) render.HTML {
		return ui.Button(ui.ButtonConfig{
			Label: label.Text(cfg.Ctx), Icon: icon, IconOnly: true, Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall,
			ID: cfg.ID + "-zoom-" + does, Ctx: cfg.Ctx,
		})
	}
	return div(look.Style.BoardTools(), ui.Cluster(ui.ClusterConfig{Gap: ui.GapXS},
		button("zoom-out", zoomOut, "out"), button("zoom-in", zoomIn, "in"), button("maximize", zoomFit, "fit")))
}

func form(name string, action interactive.Action, fields ...string) render.HTML {
	if action.IsZero() {
		return ""
	}
	inputs := make([]render.HTML, len(fields))
	for i, field := range fields {
		inputs[i] = render.VoidTag("input", map[string]string{"type": "hidden", "name": field})
	}
	return interactive.OnSubmit(render.Tag("form", map[string]string{"hidden": "", "data-fui-board-send": name}, inputs...), action)
}

func number(v float64) string {
	if math.IsNaN(v) {
		v = 0
	}
	return strconv.FormatFloat(min(max(v, -Limit), Limit), 'f', -1, 32)
}

func port(ports []Port, id string) int {
	return slices.IndexFunc(ports, func(p Port) bool { return p.ID == id })
}

func check(cfg Config) {
	switch {
	case cfg.ID == "" || strings.ContainsFunc(cfg.ID, unicode.IsSpace):
		panic("board: Config.ID is required and has no spaces: the browser finds the reader's zoom and place by it")
	case cfg.Label == "":
		panic("board: Config.Label is required: it is the board's name for a screen reader")
	}
	for name, action := range map[string]interactive.Action{"Move": cfg.Move, "Connect": cfg.Connect} {
		if !action.IsZero() && action.Attrs()["data-cui-confirm"] != "" {
			panic("board: Config." + name + " cannot have WithConfirm: it would ask after every drag")
		}
	}
	nodes := checkNodes(cfg.Nodes)
	for i, w := range cfg.Wires {
		if port(nodes[w.From].Out, w.Out) < 0 {
			panic(fmt.Sprintf("board: wire %d starts at %q of %q, and there is no such port", i, w.Out, w.From))
		}
		if port(nodes[w.To].In, w.In) < 0 {
			panic(fmt.Sprintf("board: wire %d ends at %q of %q, and there is no such port", i, w.In, w.To))
		}
	}
}

func checkNodes(list []Node) map[string]Node {
	nodes := map[string]Node{}
	for i, n := range list {
		if _, twice := nodes[n.ID]; twice || n.ID == "" {
			panic(fmt.Sprintf("board: node %d has the ID %q: each node needs its own", i, n.ID))
		}
		if n.Label == "" {
			panic(fmt.Sprintf("board: node %q has no Label", n.ID))
		}
		checkPorts(n, "In", n.In)
		checkPorts(n, "Out", n.Out)
		nodes[n.ID] = n
	}
	return nodes
}

func checkPorts(n Node, side string, ports []Port) {
	ids, labels := map[string]bool{}, map[string]bool{}
	for i, p := range ports {
		if p.ID == "" || ids[p.ID] {
			panic(fmt.Sprintf("board: port %d of %s of node %q has the ID %q: each port of a side needs its own", i, side, n.ID, p.ID))
		}
		if len(ports) > 1 && (p.Label == "" || labels[p.Label]) {
			panic(fmt.Sprintf("board: port %d of %s of node %q has the Label %q: ports that share a side each need their own", i, side, n.ID, p.Label))
		}
		ids[p.ID], labels[p.Label] = true, true
	}
}

// Move is where a reader put a node.
type Move struct {
	Node string
	X, Y float64
}

// Moved reads the Move that Config.Move sent. Check that the node is the reader's to move.
func Moved(r *http.Request) (Move, error) {
	var in struct {
		Node string      `query:"node" json:"node"`
		X    json.Number `query:"x" json:"x"`
		Y    json.Number `query:"y" json:"y"`
	}
	if err := handler.Bind(r, &in); err != nil {
		return Move{}, err
	}
	x, errX := in.X.Float64()
	y, errY := in.Y.Float64()
	on := func(v float64) bool { return math.Abs(v) <= Limit }
	if in.Node == "" || errX != nil || errY != nil || !on(x) || !on(y) {
		return Move{}, bad("node, x and y must put a node on the board")
	}
	return Move{Node: in.Node, X: x, Y: y}, nil
}

// Connected reads the Wire that Config.Connect sent. Check that both nodes are the reader's.
func Connected(r *http.Request) (Wire, error) {
	var in struct {
		From string `query:"from" json:"from"`
		Out  string `query:"out" json:"out"`
		To   string `query:"to" json:"to"`
		In   string `query:"in" json:"in"`
	}
	if err := handler.Bind(r, &in); err != nil {
		return Wire{}, err
	}
	if in.From == "" || in.To == "" {
		return Wire{}, bad("from and to must name two nodes")
	}
	return Wire{From: in.From, Out: in.Out, To: in.To, In: in.In}, nil
}

func bad(detail string) error {
	return handler.Fail(http.StatusBadRequest, handler.ReasonInvalidParams, map[string]any{"detail": detail})
}
