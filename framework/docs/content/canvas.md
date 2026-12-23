# Canvas (`framework/experimental/canvas`, experimental)

> **Experimental:** the package can change or go away in any release, with no upgrade note. Pin an exact version if you use it.

`canvas.Render` draws on an HTML `<canvas>` from Go. Your `Draw` function calls typed methods named after the browser's 2D context. You write no JavaScript. The [live examples](https://gofastr.dev/examples/canvas) show a chart you can mark, bars that move and 100,000 points, with their Go source.

| On the server, in Go | In the browser |
|---|---|
| Your `Draw` function runs once and its calls are written into the page | A module of under 3 KB (gzip) draws the calls |
| The theme's token names go into the page, not their values | The colors are looked up, and looked up again when the reader switches to dark mode |
| Each update is a new drawing | The marks move from the old drawing to the new one |
| Your handler gets the area a reader marked, in the drawing's units | The box is drawn while the reader drags it; a second module of under 3 KB does that |
| `canvaspng` draws the same `Draw` function as a PNG | Nothing |

A page with no canvas loads neither module.

Use it when a drawing has thousands of marks, or needs gradients, shadows or blending. For bars, lines, pies, scatter plots and heat maps of a few hundred marks, use the [`framework/ui` charts](ui-new-components.md): they are SVG, so their text can be selected and they show without JavaScript. For a workflow editor or a diagram the reader rearranges, use [a board of nodes and wires](#a-board-of-nodes-and-wires). Write your own JavaScript instead when the drawing has to change on every frame, as a game or a drawing program does. The browser cannot ask this package for the next frame.

## Draw something

<!-- gofastr:compile
-->
```go
package main

import (
	"strconv"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
)

// Latency draws one dot for each request: its hour across, its milliseconds up.
func Latency(hours, ms []float64) render.HTML {
	const w, h = 720, 300
	x := canvas.Scale{Min: 0, Max: 24, From: 0, To: w}
	y := canvas.Scale{Min: 0, Max: 500, From: h - 20, To: 20}
	across, up := make([]float64, len(hours)), make([]float64, len(ms))
	for i := range hours {
		// One dot far above the axis would make the places of all of them coarse.
		across[i], up[i] = x.At(hours[i]), y.At(min(ms[i], 500))
	}
	return canvas.Render(canvas.Config{
		Width: w, Height: h,
		Label: "How long each request took today",
		Draw: func(c *canvas.Context) {
			c.SetFillStyle(canvas.Border)
			for _, v := range y.Ticks(5) {
				c.FillRect(0, y.At(v), w, 1)
				c.Label(strconv.Itoa(int(v))+" ms", 0, y.At(v), canvas.AlignLeft, canvas.BottomBaseline)
			}
			c.SetFillStyle(canvas.Accent.Alpha(0.5))
			c.FillCircles(across, up, 4)
		},
	})
}

func main() {
	_ = Latency([]float64{1.5, 9.2, 13}, []float64{120, 80, 410})
}
```

`Render` returns `render.HTML`, so the drawing goes anywhere a component goes.

| `Config` field | What it does |
|---|---|
| `Width`, `Height` | Size in CSS pixels, the units `Draw` uses. Required. Each is at most 16384, and their product 16777216, past which iOS Safari draws nothing. |
| `Label` | What the drawing shows. Required. Screen readers read it, and it takes the drawing's place when JavaScript is off. |
| `DescribedBy` | The id of an element that holds the data as text, such as a table. |
| `Fallback` | HTML shown instead of `Label` when JavaScript is off. |
| `Draw` | The function that records the drawing. Required. |
| `Transition` | How long marks take to move to their new places after an update. Needs `ID`. |
| `Select` | Lets the reader mark an area. Needs `ID`. |
| `ID`, `Class`, `ExtraAttrs` | Go on the `<div>` around the canvas. A drawing with a `Transition`, a `Select` or a `Link` needs an `ID`, the same each time you render it. Give the drawings of two records different ones: the page takes the same `ID` for the same drawing. |

`canvas.Scale` turns values into pixels: `At` gives a value's pixel, `Value` gives a pixel's value, and `Ticks(n)` gives about `n` round values for an axis. It is linear. For a log axis, scale the logarithm.

## The calls

`Context` methods carry the browser's names: `BeginPath`, `MoveTo`, `LineTo`, `Arc`, `Fill`, `Stroke`, `Clip`, `Save`, `Restore`, `Translate`, `FillText`, `DrawImage` and the rest. A property such as `lineWidth` is a `Set` method: `SetLineWidth(2)`. Angles are in radians. These differ from the browser:

- Words are typed constants: `canvas.RoundCap`, `canvas.AlignCenter`, `canvas.Multiply`, `canvas.Counterclockwise`.
- `FillEvenOdd` and `ClipEvenOdd` replace the fill rule argument, and `FillTextWithin` takes the maximum width.
- `SetShadow(canvas.Shadow{...})` sets the four shadow properties at once, and `canvas.Shadow{}` turns the shadow off.
- `SetFont` takes a `canvas.Font`. Its `Family` defaults to the theme's body font. `canvas.HeadingFont` and `canvas.MonoFont` are the other two.

`FillCircles`, `Polyline`, `Label`, `Link` and `Place` are not in the browser. The sections below cover them.

`SetFillStyle` and `SetStrokeStyle` take a `Color` or a `*Gradient`:

```go
c.SetFillStyle(canvas.Danger)              // a theme token
c.SetFillStyle(canvas.Danger.Alpha(0.3))   // the same, at 30% opacity
c.SetFillStyle(canvas.RGB(14, 165, 233))   // a color you computed
c.SetFillStyle(canvas.Color("oklch(0.7 0.15 230)"))
c.SetFillStyle(canvas.LinearGradient(0, 0, 0, 200,
	canvas.Stop{At: 0, Color: canvas.Info},
	canvas.Stop{At: 1, Color: canvas.Surface}))
```

A theme token follows the page: switching to dark mode, or to another page theme, redraws the canvas in the new colors. The canvas is also redrawn when a web font arrives, when an image loads, and when the window moves to a screen with another pixel ratio. When `gofastr dev` [swaps in](dev-livereload.md#hot-swap) a changed theme token, a canvas can keep the old color until it is drawn again. Reload the page to see the new one.

`DrawImage(src, x, y, w, h)` draws the picture once it has loaded. The URL goes through the same check as `html.Image`, and a refused or broken one draws nothing.

## Thousands of points

`FillCircles(xs, ys, radius)` fills a circle at each point, and `Polyline(xs, ys)` adds a line through the points to the path. They send each column of numbers as 16-bit steps between its smallest and largest value, so a point lands within 1/65,000 of the column's range. One point far from the rest makes that range large: a reading of an hour on an axis of 500 ms and 260 pixels moves the others by up to 14 pixels. Hold each value to the axis first, as `Latency` above does with `min`. A `NaN` leaves out a circle and breaks a line.

This is the HTML of a drawing of circles, for points at random places and for a series such as a day of readings:

| How the points are sent | 5,000 points | 100,000 points |
|---|---|---|
| `FillCircles`, before compression | 27 KB | 534 KB |
| `FillCircles`, gzip | 10 KB (series) to 20 KB (random) | 182 KB to 518 KB |
| `BeginPath`, `Arc` and `Fill` for each point, gzip | 40 KB to 53 KB | 806 KB to 1.1 MB |
| The same points as JSON with two decimals, gzip | 27 KB to 32 KB | 447 KB to 627 KB |

The browser draws every circle in turn. 100,000 of them took 0.2 to 0.3 seconds in headless Chromium on a 2.1 GHz server with no graphics card, and the page does not answer the reader in that time. When many points share a pixel, count them in Go and draw a heat map instead.

For other shapes, set a style once for all the marks that share it, and put shapes of one color in one path when they do not overlap. Coordinates keep about seven significant digits.

## Text

`Label(text, x, y, align, baseline)` writes small, muted text as HTML over the drawing. It keeps its size when the canvas shrinks to fit a phone, so leave it room. Screen readers skip it, because `Config.Label` and `DescribedBy` say what the drawing shows.

`FillText` draws the text into the picture. It shrinks with the canvas. Use it where text has to be scaled, rotated or blended with the marks. The server cannot measure text: place it with `SetTextAlign`, or cap it with `FillTextWithin`.

## Links and other HTML

`Link(href, label, x, y, w, h)` makes a rectangle of the drawing a link. Its label shows as a tooltip on hover and on keyboard focus. Readers can Tab to it, open it in a new tab, and find it in a list when JavaScript is off.

`Place(html, x, y, w, h)` puts any HTML in a rectangle over the drawing, such as a button. Both follow the current transform, move with a `Transition` and shrink with the canvas. Each one is an element in the page, so link the marks a reader would open, not thousands of them.

The canvas has an [owned style](layouts.md#owned-styles-stylecss), where the style of your screen or layout stops. Your style still reaches the canvas's outer element by its `Class`. To use it on HTML you place, put it on that HTML: `BoardStyle.Scope(html)`.

## Let a reader mark an area

`Config.Select` lets a reader drag a box over the drawing. Arrow keys, Shift and arrow keys, Enter and Escape do the same from the keyboard. The box goes to your handler in the drawing's pixels, and `Scale.Value` turns those back into your values:

<!-- gofastr:compile
-->
```go
package main

import (
	"context"
	"fmt"
	"net/http"

	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
)

var hours = canvas.Scale{Min: 0, Max: 24, From: 0, To: 720}

// chooseHours goes in Config.Select. The answer fills the page's element
// with data-cui-signal="rows" and data-cui-signal-mode="html".
func chooseHours(ctx context.Context) *canvas.Select {
	return &canvas.Select{
		Label:  "Choose hours to list",
		Action: interactive.Get("/requests").OnSuccess(interactive.SetSignal("rows")),
		Ctx:    ctx,
	}
}

func listRequests(w http.ResponseWriter, r *http.Request) {
	area, err := canvas.SelectedArea(r)
	if err != nil {
		http.Error(w, "bad area", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if area == (canvas.Rect{}) { // the reader pressed Escape
		fmt.Fprint(w, "<p>Mark some hours.</p>")
		return
	}
	from, to := hours.Value(area.X), hours.Value(area.X+area.W)
	fmt.Fprintf(w, "<p>%.1f to %.1f o'clock</p>", from, to) // query for the rows here
}

func main() {
	_ = chooseHours(context.Background())
	http.HandleFunc("GET /requests", listRequests)
}
```

| `Select` field | What it does |
|---|---|
| `Label` | What marking an area does, for screen readers. Required. |
| `Action` | The `interactive.Get` that receives the area. Required. A `Post` panics, because marking an area reads, and so does `WithConfirm`, which would ask after every drag. |
| `Area` | The area already marked. What is outside the drawing is cut off. |
| `Ctx` | The request's context, which picks the language of what screen readers say. The default is English. The catalog keys are `canvas.select_help`, which names the keys, and `canvas.select_box`, which says where the box is after a key moves it. |

Escape takes the box away; press it again to close a popover or a modal around the drawing. When the server has the box, Escape also calls your handler, and `SelectedArea` returns the zero `Rect`. A box your handler refuses counts as not sent: the reader can move it and send it again. When it refuses to clear the box, the box comes back. `SelectedArea` returns an error for an area that is missing, empty or not made of finite numbers. The numbers come from the browser, so a reader can send an area outside the drawing.

The drawing can sit in a form of yours. Your form does not send the box; only `Action` does.

On a touch screen, dragging sideways marks an area and dragging up or down scrolls the page.

A box the reader is dragging, or moving with the keys, stays while a poll replaces the drawing. An answer that comes when the drawing is no longer in the page is dropped. A box on its way stays too. Once its answer is in, it stays only when the next drawing sets `Area`, so on a chart that moves on, send your values back in the poll's address and compute `Area` from them. The requests chart in the live examples does this. If your handler changes the box, for example to whole bars, send the drawing back in its answer: until the next drawing, the page shows the box as the reader sent it.

## Change a drawing

A drawing is part of the server's HTML, so it changes the way any HTML does ([reactivity](reactivity.md)): return a new `canvas.Render` from an island RPC, or put it in a `data-cui-poll` region. The runtime draws the new canvas when it is swapped in.

Set `Transition` to have the marks move to their new places:

```go
canvas.Render(canvas.Config{
	ID: "pages", Width: 520, Height: 448, Label: "Words in each docs page",
	Transition: 600 * time.Millisecond,
	Draw:       drawBars(pages),
})
```

The marks move from what the last drawing with this `ID` shows, with or without a `Transition` of its own. The two drawings must make the same calls in the same order. When they do not, the new one shows at once, and so does one that arrives after its place in the page was empty or held a "Loading" line. To move bars to a new order, loop over them in a fixed order and change their coordinates. Positions, sizes and points move; colors and text switch at once. A reader whose system asks for less motion sees the new drawing at once.

## A board of nodes and wires

`framework/experimental/canvas/board` shows nodes joined by wires, as a workflow editor does. The reader drags the board to pan it, zooms it, moves the nodes and draws new wires. Your handler gets each change and answers with the board that comes of it. The [workflow editor](https://gofastr.dev/examples/workflow) in the live examples is built with it.

Here `loadSteps` and `saveSteps` are yours, and read and write a `flow` in your database:

<!-- gofastr:compile
import "context"
type flow struct { X, Y float64; Wires []board.Wire }
func loadSteps(context.Context) flow { return flow{} }
func saveSteps(context.Context, flow) error { return nil }
-->
```go
import (
	"fmt"
	"net/http"

	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas/board"
)

// steps draws the board. The page has it in an element with
// data-cui-signal="steps" and data-cui-signal-mode="html".
func steps(f flow) render.HTML {
	return board.Render(board.Config{
		ID:    "steps",
		Label: "What happens to an order",
		Nodes: []board.Node{
			{ID: "order", Label: "New order", X: 40, Y: 40, Out: []board.Port{{ID: "next"}}},
			{ID: "mail", Label: "Send an email", X: f.X, Y: f.Y, In: []board.Port{{ID: "in"}}},
		},
		Wires:   f.Wires,
		Move:    interactive.Post("/steps/move").OnSuccess(interactive.SetSignal("steps")),
		Connect: interactive.Post("/steps/connect").OnSuccess(interactive.SetSignal("steps")),
	})
}

func moveStep(f *flow, r *http.Request) error {
	m, err := board.Moved(r)
	if err != nil {
		return err
	}
	if m.Node != "mail" {
		return handler.Errorf(http.StatusUnprocessableEntity, "That step stays where it is.")
	}
	f.X, f.Y = m.X, m.Y
	return nil
}

func connectSteps(f *flow, r *http.Request) error {
	wire, err := board.Connected(r)
	if err != nil {
		return err
	}
	if wire.From != "order" || wire.To != "mail" || len(f.Wires) > 0 {
		return handler.Errorf(http.StatusUnprocessableEntity, "Those two cannot be connected.")
	}
	f.Wires = []board.Wire{{From: "order", Out: "next", To: "mail", In: "in"}}
	return nil
}

// change saves what an edit makes of the board, and answers with it.
func change(edit func(*flow, *http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f := loadSteps(r.Context())
		err := edit(&f, r)
		if err == nil {
			err = saveSteps(r.Context(), f)
		}
		if err != nil {
			handler.WriteError(w, r, err)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, steps(f))
	}
}

func main() {
	http.HandleFunc("POST /steps/move", change(moveStep))
	http.HandleFunc("POST /steps/connect", change(connectSteps))
}
```

The nodes are HTML, so a node's `Body` can hold a form, a table or a chart, and the page's own controls work in it. Only the wires are on a canvas. An app's or a screen's own style stops at the board: scope the HTML you put in `Body` or `Middle` with `YourStyle.Scope(html)`.

| `Config` field | What it does |
|---|---|
| `ID` | The id of the board's `<div>`, the same each time you render it and on nothing else in the page, an open pane or widget over it included. The browser finds the reader's zoom and place by it. Give the boards of two records different IDs, such as `"board-" + id`, when an answer can bring one in the place of the other: with one `ID`, a move that still waits is sent for the wrong record. Give them different IDs also when they open in a widget at one address, or the second has the zoom and place of the first. Required. |
| `Label` | What the board shows, for screen readers. Required. |
| `Nodes` | Each has an `ID` that stays with it, a `Label` for its title, an `Icon`, the place of its left top corner (`X`, `Y`), a `Body`, and its ports: `In` on the left, `Out` on the right. Give the nodes different labels, such as "Send an email 2": a screen reader user knows the ports and wires by them. Each port has an `ID`, and a `Label` when it is not the only one of its side. |
| `Wires` | Each goes from the port `Out` of the node `From` to the port `In` of the node `To`. `Color` is a `canvas.Color`. `Middle` is HTML at the middle of the wire, such as a button that removes it. |
| `Move` | The action that gets a node the reader moved. `board.Moved` reads it. Without `Move` the nodes stay where they are, and with it a drag does not select their text. |
| `Connect` | The action that gets a wire the reader drew. `board.Connected` reads it. Without `Connect` the reader draws none. |
| `Ctx` | The request's context, which picks the language of the board's own words. The catalog keys start with `board.`. |
| `Class`, `ExtraAttrs` | Go on the board's `<div>`. The board is 30rem high and as wide as what it is in; a `Class` can change that. In something that is as wide as its content, such as a `preset.FloatingPanel`, give it a width, or it has none. That panel is at most 360 pixels wide. |

`Render` panics on a missing `ID`, two nodes with one `ID`, two ports with one `ID` on the same side of a node, a space in the board's `ID`, a missing `Label`, a wire that ends where there is no port, and an action with `WithConfirm`.

`board.Moved` and `board.Connected` return a 400 for a change without the IDs of its nodes, and for a place off the board. The IDs come from the browser: check that the nodes are the reader's to change and that the wire makes sense.

| To do this | With a pointer | With the keyboard |
|---|---|---|
| Move a node | Drag its title, or a part of it that is no control | Arrow keys on its title; Shift and an arrow key go five times as far |
| Connect two nodes | Drag from a dot on the right of a node to another node, or press both dots | Enter on both dots |
| Stop | Escape | Escape |
| Pan | Drag the empty board, turn the wheel, or drag with a finger | Arrow keys on the board |
| Zoom, 25% to 200% | The buttons, a pinch on a trackpad, or Ctrl or Cmd and the wheel | The buttons |

A node lands on a multiple of 10, at most `board.Limit` (8000) from (0, 0) each way. The changes are sent one at a time and in order. The page's other controls that set the same signal take turns with the board: while one request is on its way the others cannot be used, and a change of the board waits for its answer. The control with the focus and the fields of the form that was sent stay usable. When one of them, or a timer, asks for the signal meanwhile, the runtime drops the request before. The board sends its change again after that answer if the answer does not show it, so your handler can get one change twice. It does this only while it is on the page. Once the reader has gone to another page, a request there for the same signal ends the turn of all the changes that wait: the board sends none of them, and a toast says that some may not be saved. No other control sends its request again. A node stays where the reader put it until your handler answers. When the handler refuses, the node goes back or the wire goes away, and the reader sees the message of your `handler.Errorf` in a toast. The board does the same when no answer comes. When an answer breaks off in the middle, the change goes too if the action sets a signal, but your handler can have saved it, and the next update shows it. Only an action with [`OnErrorToast`](interactive-patterns.md) tells the reader of that one, so give it to both, as the workflow editor does. Nodes that a new board puts elsewhere move there in 0.3 seconds, or at once when the reader's system asks for less motion.

The zoom, the scroll, the keyboard focus, a drag, a half-drawn wire and what the reader typed or chose in a node's fields survive an update of the board. The zoom and the scroll also survive leaving the page and coming back by a link or the Back button, and a pane or a widget that is loaded or opened again at the same address. What the reader typed and a half-drawn wire do not.

- Give each field in a node a `name`, and an `id` too when a node has several of one name and their number can change. The browser finds a field by them. A field it does not find shows what the server sent.
- Give a button in a node an `id` or a `name`, and one beside the board, in the same region, an `id`. It then has the focus again after the answer to it. A `ui.Menu` needs its `ID`.
- A field that the server sends with a new value shows that value. In the answer to its own form a field shows what your handler made of it, also when that is the old value or an empty one, unless the reader typed more since. A button in a form sends the form's fields too, so the handler of the button must save them or give them back.
- A field in an `interactive.LiveSearch` saves what the reader typed also when an update comes before it was sent.

A board opens with every node in view, but at 75% or more, so that its dots stay large enough to press. The button "Show everything" goes as far down as it has to. Until the reader pans or zooms, the board does this again when a node is added or the view changes its size. A small `ui.Button` in a node is under 24 pixels high at 75%.

When the reader leaves the page, the changes that still wait are sent one after the other, and no answer to them is shown. The same goes for a board in an intercepted pane or a widget when that closes, and for one in a pane that shows another record or is loaded again. If others can change the same board, put its revision in the paths of `Move` and `Connect`, such as `/board/move?rev=12`, and refuse a request with an old one. Otherwise a late move puts a node back where another reader took it from. The changes of a reader who left then go with the old revision, so your handler refuses all but the first, and the reader does not see that.

Give each record's board a signal of its own, such as `"steps-" + id`, when a pane can show more than one record and has another control that sets the signal, such as an Undo button. Name it in the element around the board, in `Move` and `Connect`, and in that control. The answer to that button can come when the pane shows the next record. With one signal for both, it puts the board of the first record there, and what the reader changes then is saved for the first record. A move that waited for the answer still goes to its own record, but only when each board has its own `ID`.

Give an `ID` to one node only. An answer that replaces the nodes, as "Start again" does in the workflow editor, needs IDs that the board before did not have. A change that the reader made meanwhile is still sent, for the old `ID`, and your handler can refuse it. With the same IDs it would move one of the new nodes.

To keep the board in the page's address, answer with an `X-Gofastr-Push-State` header, as the workflow editor does, and register the screen with `app.NoScreenCache()`. Without it, Back to the first address shows the board as it is now, not as it was. The address changes when the whole answer is there. When the reader is on another page by then, or has a pane open over the board, it stays as it is: a reload after the pane closes shows the board without that change, until the next change writes the address. A board that is itself in an intercepted pane writes the address of that pane. Browsers limit how often a page can change its address. Past that limit the board changes, the address does not, and a toast says so. The next change writes the address again.

Anyone can write an address. Check its size before you compute anything from it, and refuse one that your handlers could not have written, also a request that says one thing twice: answer an edit with an error, and call [`app.SetStatus(ctx, http.StatusNotFound)`](porting.md) in the screen and show no board. Do not show another board in its place: the reader would change that one and think it is theirs. When you can read a part of the address, offer that part as a link, and let the reader choose. The workflow editor does this for a link that ends before its wires.

Without JavaScript the nodes are in a grid, with their forms and links, and the wires and ports are hidden. Each node says in words where its wires go. Screen readers read those words with JavaScript too.

The page keeps the HTML of a widget from the first time it opens until the reader goes to another page: opened again, it can show the board without the changes made since. With a revision in the paths, your handler then refuses every change to it until an update brings the new revision or the reader goes to another page. Put a board that the reader opens more than once in an [intercepted pane](ui-getting-started.md#intercepting-routes-drawers--sheets), which asks the server each time.

There is no way to mark several nodes, copy and paste, or draw freehand. A pointer moves a node only by a drag. A reader who leaves the page or the pane while a change is on its way, and is back before its answer, sees the board without it until the next update. So does one whose pane is loaded again meanwhile. When the board is in the page's address, the next change is then made from that older board. Two readers of one board see each other's changes only when you [poll or push](reactivity.md) the board. A finger moves a node by its title and draws a wire from a dot, and a pinch on a touch screen does not zoom the board.

## Draw a PNG

`canvaspng` draws the same `Config` as a picture in Go, for an email, a chat message, a link preview or a report. It needs no browser and no cgo.

<!-- gofastr:compile
-->
```go
package main

import (
	"log"
	"os"

	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas/canvaspng"
	"golang.org/x/image/font/gofont/goregular"
)

func main() {
	chart := canvas.Config{
		Width: 200, Height: 60, Label: "Load today",
		Draw: func(c *canvas.Context) {
			c.SetFillStyle(canvas.Accent)
			c.FillRect(0, 30, 150, 20)
			c.Label("75%", 0, 26, canvas.AlignLeft, canvas.BottomBaseline)
		},
	}
	f, err := os.CreateTemp("", "load-*.png")
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	if err := canvaspng.Encode(f, chart, canvaspng.Options{Scale: 2, Fonts: []canvaspng.Font{{Data: goregular.TTF}}}); err != nil {
		log.Fatal(err)
	}
}
```

| `Options` field | What it does |
|---|---|
| `Theme` | The theme color tokens take their values from. The default is `theme.Default()`. |
| `Dark` | Uses the theme's dark colors. |
| `Scale` | Pixels for each CSS pixel. The default is 1. |
| `Background` | The color behind the drawing. The default is the theme's background, and `"transparent"` leaves it clear. |
| `Fonts` | The TrueType or OpenType files text is drawn with: `Family`, `Weight`, `Italic` and `Data`. A file with no `Family` is used for every family without its own. |
| `Image` | Returns the picture for a `DrawImage` URL. |

`Encode` returns an error instead of leaving something out: text with no font file, a letter the font does not have, an image with no `Image` function, an image over 65,535 pixels on a side or 268,435,456 in all, or a color it cannot read. A picture has at most 16,777,216 pixels, and a very long one cannot have a wide shadow blur. One text has at most 10,000 characters. It lays text out left to right with kerning and without ligatures. Arabic, Hebrew, Hindi and other scripts whose letters join, stack or run right to left are an error. HTML from `Place` and `Link` is left out of the picture; `Label` is drawn, in the default theme's size of 12 pixels.

The picture is close to the browser's and not identical. In our eight test drawings, at one and two pixels to a CSS pixel, the average color difference from Chromium with font hinting off is at most 0.12%, and at most 0.8% in any part of 50 by 50 CSS pixels. Text differs most. Hinting fits small letters to the pixels and is a setting of the reader's system: with the slight hinting that Ubuntu uses, the same drawings differ by at most 0.2% on average and 1.25% in such a part.

A 1600 by 800 picture of text took about 0.1 seconds on the same server, and one with 100,000 circles about 1.3 seconds. A line that crosses the picture between every two points takes longest, and its time grows with the number of points times the height of the picture: in an 800 by 300 picture, 10,000 such points took about 0.4 seconds and 200,000 about 11 seconds. One `Stroke` whose outline has more than 4 million corners in the picture is an error; a line of 500,000 points has about that many. Two more drawings that took about 10 seconds at that size: `FillCircles` with 10,000 points and a shadow blur of 30, which blurs each circle on its own (the same circles in one path took 0.5 seconds), and `Fill` of a path whose 100,000 points jump all over the picture. Past a few hundred thousand dashes in the picture, they are drawn longer with nearly the same shade. Keep the PNG instead of drawing it for every request.

## Test a drawing

`canvas.Record(cfg)` runs `Draw` and returns its calls, each with a `Name` and its `Args`. Use it to check what a drawing does without a browser:

```go
for _, call := range canvas.Record(chart(readings)) {
	if call.Name == "fillCircles" && len(call.Args[0].([]float64)) != len(readings) {
		t.Error("a reading is missing from the chart")
	}
}
```

## Calls the browser would refuse

- A `NaN` or infinite number drops its call, as it does in the browser, so a missing reading leaves a gap.
- `Color.Alpha` and `SetGlobalAlpha` hold their number to 0 to 1, so an opacity computed from data needs no check. `Color.Alpha` reads `NaN` as 0.
- A call the browser would throw on or ignore panics in Go and names the method or property: a negative radius, a line width of 0, a word outside its constants, a color that is not CSS, a font `Family` that is not a CSS list of names, a `Restore` with no `Save`, or a gradient position or font size that is not a finite number.

Go does not check what is inside a color function: the browser draws `color-mix(in oklab, nonsense)` in the page's text color. In a `Family`, put a name with a digit or punctuation in quotes: `"Exo 2", sans-serif`. `inherit`, `initial`, `unset`, `revert`, `revert-layer`, `revert-rule` and `default` are not names, and a name without quotes cannot start with the word of a family CSS has, as `Serif Gothic` does: with one of these the browser ignores the whole font. Drawings that come out empty are not refused: `FillTextWithin` with no room, or a rectangle with no width.

A panic while a screen renders gives the reader the site's error page with status 500, and the log has the message. Check a size or radius that comes from data before you draw with it.

## What it does not do

There is no animation loop and no way to read pixels back. `Path2D`, image patterns and filters are not covered. Hover shows only what a `Link` or `Place` holds: there is no event for the pointer moving over a mark. The browser tests run in Chromium only.

## Common mistakes

- **Leaving the data out of the page.** A screen reader gets only `Label`. When the numbers matter, render them in a table as well and name its id in `DescribedBy`.
- **Drawing for a desktop only.** A canvas wider than its container shrinks as a whole, and `FillText` shrinks with it. Use `Label` for text, and leave twice the room it needs on a desktop.
- **Writing `canvas.RGB` where a token fits.** A fixed color does not change in dark mode.
- **Looping over a map in `Draw`.** Go changes the order each time, so a `Transition` has nothing to match.
