# Canvas (`framework/experimental/canvas`, experimental)

> **Experimental:** the package can change or go away in any release, with no upgrade note. Pin an exact version if you use it.

`canvas.Render` draws on an HTML `<canvas>` from Go. Your `Draw` function calls typed methods named after the browser's 2D context. The server records the calls into the page, and a runtime module replays them in the browser. You write no JavaScript, and a page with no canvas does not load the module.

Use it when a drawing has thousands of marks, or needs gradients, shadows or blending. For bars, lines, pies, scatter plots and heat maps of ordinary size, use the [`framework/ui` charts](ui-new-components.md): they are SVG, so their text can be selected and they show without JavaScript.

## Draw something

<!-- gofastr:compile
-->
```go
package main

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
)

// LoadGrid draws one row per day and one cell per reading, darker for more load.
func LoadGrid(days []string, load [][]float64) render.HTML {
	return canvas.Render(canvas.Config{
		Width: 640, Height: 200,
		Label: "Server load by day and half hour",
		Draw: func(c *canvas.Context) {
			const left = 44
			rowH := c.Height() / float64(len(days))
			c.SetFont(canvas.Font{Size: 12})
			c.SetTextBaseline(canvas.MiddleBaseline)
			for i, day := range days {
				y := float64(i) * rowH
				c.SetFillStyle(canvas.TextMuted)
				c.FillText(day, 0, y+rowH/2)
				cellW := (c.Width() - left) / float64(len(load[i]))
				for j, v := range load[i] { // v is 0 to 1
					c.SetFillStyle(canvas.Primary.Alpha(v))
					c.FillRect(left+float64(j)*cellW, y, cellW-2, rowH-2)
				}
			}
		},
	})
}

func main() {
	_ = LoadGrid([]string{"Mon", "Tue"}, [][]float64{{0.1, 0.8}, {0.4, 0.2}})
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
| `ID`, `Class`, `ExtraAttrs` | Go on the `<div>` around the canvas. |

## The calls

`Context` methods carry the browser's names: `BeginPath`, `MoveTo`, `LineTo`, `Arc`, `Fill`, `Stroke`, `Clip`, `Save`, `Restore`, `Translate`, `FillText`, `DrawImage` and the rest. A property such as `lineWidth` is a `Set` method: `SetLineWidth(2)`. Angles are in radians. These differ from the browser:

- Words are typed constants: `canvas.RoundCap`, `canvas.AlignCenter`, `canvas.Multiply`, `canvas.Counterclockwise`.
- `FillEvenOdd` and `ClipEvenOdd` replace the fill rule argument, and `FillTextWithin` takes the maximum width.
- `SetShadow(canvas.Shadow{...})` sets the four shadow properties at once, and `canvas.Shadow{}` turns the shadow off.
- `SetFont` takes a `canvas.Font`. Its `Family` defaults to the theme's body font. `canvas.HeadingFont` and `canvas.MonoFont` are the other two.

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

A theme token follows the page: switching to dark mode, or to another page theme, redraws the canvas in the new colors. The canvas is also redrawn when a web font arrives, when an image loads, and when the window moves to a screen with another pixel ratio.

`DrawImage(src, x, y, w, h)` draws the picture once it has loaded. The URL goes through the same check as `html.Image`, and a refused or broken one draws nothing.

## Change a drawing

A drawing is part of the server's HTML, so it changes the way any HTML does ([reactivity](reactivity.md)): return a new `canvas.Render` from an island RPC, or put it in a `data-cui-poll` region. The runtime draws the new canvas when it is swapped in.

There is no animation loop, no pointer input and no way to read pixels back. Text cannot be measured on the server either: place it with `SetTextAlign`, or cap it with `FillTextWithin`. `Path2D`, image patterns and filters are not covered.

## Calls the browser would refuse

- A `NaN` or infinite number drops its call, as it does in the browser, so a missing reading leaves a gap.
- A call the browser would throw on or ignore panics in Go and names the method or property: a negative radius, a line width of 0, a `SetGlobalAlpha` above 1, a word outside its constants, a color that is not CSS, a `Restore` with no `Save`, or a gradient position or font size that is not a finite number.
- `Color.Alpha` holds its number to 0 to 1 and reads `NaN` as 0, so an opacity computed from data needs no check.

Coordinates keep about seven significant digits.

## Size

Each call is a few numbers in the page: 5000 circles, each with its own `BeginPath`, `Arc` and `Fill`, make about 240 KB of HTML before compression. Set a style once for all the marks that share it, and put shapes of one color in one path when they do not overlap.

## Common mistakes

- **Leaving the data out of the page.** A screen reader gets only `Label`. When the numbers matter, render them in a table as well and name its id in `DescribedBy`.
- **Expecting text to keep its size on a phone.** A canvas wider than its container shrinks as a whole, text included. Render a narrower drawing with fewer labels for a narrow column.
- **Writing `canvas.RGB` where a token fits.** A fixed color does not change in dark mode.
