package canvas_test

import (
	"encoding/json"
	"html"
	"math"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	corehtml "github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
)

func draw(f func(*canvas.Context)) render.HTML {
	return canvas.Render(canvas.Config{Width: 100, Height: 50, Label: "Test", Draw: f})
}

var drawingRe = regexp.MustCompile(`data-fui-canvas="([^"]*)"`)

func payload(t *testing.T, h render.HTML) string {
	t.Helper()
	m := drawingRe.FindStringSubmatch(string(h))
	if m == nil {
		t.Fatalf("no drawing in %s", h)
	}
	return html.UnescapeString(m[1])
}

func TestDrawingWire(t *testing.T) {
	t.Parallel()
	fade := canvas.LinearGradient(0, 0, 0, 50, canvas.Stop{At: 0, Color: canvas.Primary}, canvas.Stop{At: 1, Color: canvas.RGB(255, 0, 128)})
	got := payload(t, draw(func(c *canvas.Context) {
		c.SetFillStyle(canvas.Primary)
		c.FillRect(0, 0, c.Width(), c.Height())
		c.SetFillStyle(fade)
		c.FillRect(1.0/3, 0, 10, 10)
		c.SetFillStyle(fade)
		c.SetFont(canvas.Font{Size: 12.5, Weight: 600, Italic: true})
		c.FillText("hi", 1, 2)
		c.SetLineDash(4, 2)
		c.SetLineDash()
	}))
	want := `{"w":100,"h":50,` +
		`"ops":["=fillStyle c","fillRect nnnn","=fillStyle g","=font f","fillText snn","setLineDash d"],` +
		`"str":["hi"],"col":["var(--color-primary)","#ff0080"],"font":["italic 600 12.5px var(--font-body)"],` +
		`"grad":[[[0,0,0,50],[0,0,1,1]]],` +
		`"run":[0,0,1,0,0,100,50,2,0,1,0.33333334,0,10,10,2,0,3,0,4,0,1,2,5,2,4,2,5,0]}`
	if got != want {
		t.Errorf("drawing\n got %s\nwant %s", got, want)
	}
}

func TestNonFiniteDropsTheCall(t *testing.T) {
	t.Parallel()
	for name, bad := range map[string]float64{"NaN": math.NaN(), "+Inf": math.Inf(1), "-Inf": math.Inf(-1), "past float32": 1e300} {
		page := draw(func(c *canvas.Context) {
			c.MoveTo(1, 2)
			c.LineTo(bad, 2)
			c.Arc(1, 2, bad, 0, 1, canvas.Clockwise)
			c.SetLineWidth(bad)
			c.SetGlobalAlpha(bad)
			c.SetLineDash(1, bad)
			c.SetShadow(canvas.Shadow{Color: canvas.Danger, Blur: 1, Y: bad})
			c.FillCircles([]float64{1}, []float64{2}, bad)
			c.Place("<p>x</p>", bad, 0, 1, 1)
			c.Label("x", bad, 0, canvas.AlignLeft, canvas.TopBaseline)
			c.LineTo(3, 4)
		})
		if got, want := payload(t, page), `{"w":100,"h":50,"ops":["moveTo nn","lineTo nn"],"run":[0,1,2,1,3,4]}`; got != want {
			t.Errorf("%s: drawing\n got %s\nwant %s", name, got, want)
		}
		if strings.Contains(string(page), "data-fui-canvas-box") {
			t.Errorf("%s: a dropped Place left its HTML in the page", name)
		}
	}
}

func TestRefusals(t *testing.T) {
	t.Parallel()
	noop := func(*canvas.Context) {}
	config := func(cfg canvas.Config) func() { return func() { canvas.Render(cfg) } }
	call := func(f func(*canvas.Context)) func() { return func() { draw(f) } }
	red := canvas.Stop{Color: canvas.RGB(255, 0, 0)}
	for name, tc := range map[string]struct {
		do   func()
		want string
	}{
		"no label":           {config(canvas.Config{Width: 1, Height: 1, Draw: noop}), "Label"},
		"no draw":            {config(canvas.Config{Width: 1, Height: 1, Label: "x"}), "Draw"},
		"no size":            {config(canvas.Config{Label: "x", Draw: noop}), "0×0"},
		"side too long":      {config(canvas.Config{Width: 16385, Height: 1, Label: "x", Draw: noop}), "16385"},
		"too many pixels":    {config(canvas.Config{Width: 5000, Height: 5000, Label: "x", Draw: noop}), "16777216"},
		"restore":            {call(func(c *canvas.Context) { c.Save(); c.Restore(); c.Restore() }), "Restore"},
		"line width":         {call(func(c *canvas.Context) { c.SetLineWidth(0) }), "lineWidth"},
		"thin line width":    {call(func(c *canvas.Context) { c.SetLineWidth(1e-50) }), "lineWidth"},
		"miter limit":        {call(func(c *canvas.Context) { c.SetMiterLimit(-1) }), "miterLimit"},
		"dash":               {call(func(c *canvas.Context) { c.SetLineDash(1, -1) }), "SetLineDash"},
		"arc radius":         {call(func(c *canvas.Context) { c.Arc(0, 0, -1, 0, 1, canvas.Clockwise) }), "Arc"},
		"arcTo radius":       {call(func(c *canvas.Context) { c.ArcTo(0, 0, 1, 1, -1) }), "ArcTo"},
		"ellipse radius":     {call(func(c *canvas.Context) { c.Ellipse(0, 0, 1, -1, 0, 0, 1, canvas.Clockwise) }), "Ellipse"},
		"round rect radius":  {call(func(c *canvas.Context) { c.RoundRect(0, 0, 1, 1, -1) }), "RoundRect"},
		"shadow blur":        {call(func(c *canvas.Context) { c.SetShadow(canvas.Shadow{Blur: -1}) }), "SetShadow"},
		"cap":                {call(func(c *canvas.Context) { c.SetLineCap("rond") }), "rond"},
		"join":               {call(func(c *canvas.Context) { c.SetLineJoin("") }), "lineJoin"},
		"align":              {call(func(c *canvas.Context) { c.SetTextAlign("middle") }), "middle"},
		"baseline":           {call(func(c *canvas.Context) { c.SetTextBaseline("center") }), "center"},
		"composite":          {call(func(c *canvas.Context) { c.SetGlobalComposite("blend") }), "blend"},
		"color":              {call(func(c *canvas.Context) { c.SetFillStyle(canvas.Color("bogus")) }), "bogus"},
		"empty color":        {call(func(c *canvas.Context) { c.SetFillStyle(canvas.Color("")) }), "empty"},
		"color url":          {call(func(c *canvas.Context) { c.SetFillStyle(canvas.Color("url(x)")) }), "url(x)"},
		"font size":          {call(func(c *canvas.Context) { c.SetFont(canvas.Font{}) }), "Size"},
		"thin font size":     {call(func(c *canvas.Context) { c.SetFont(canvas.Font{Size: 1e-50}) }), "Size"},
		"font family":        {call(func(c *canvas.Context) { c.SetFont(canvas.Font{Size: 1, Family: "Exo 2"}) }), `"Exo 2"`},
		"font family end":    {call(func(c *canvas.Context) { c.SetFont(canvas.Font{Size: 1, Family: "Exo; color: red"}) }), "Family"},
		"font family list":   {call(func(c *canvas.Context) { c.SetFont(canvas.Font{Size: 1, Family: "Exo,"}) }), "Family"},
		"font weight":        {call(func(c *canvas.Context) { c.SetFont(canvas.Font{Size: 1, Weight: 1001}) }), "1001"},
		"columns":            {call(func(c *canvas.Context) { c.Polyline([]float64{1}, nil) }), "1 xs and 0 ys"},
		"circles radius":     {call(func(c *canvas.Context) { c.FillCircles(nil, nil, -1) }), "FillCircles"},
		"link without id":    {call(func(c *canvas.Context) { c.Link("/a", "A", 0, 0, 1, 1) }), "Config.ID"},
		"link without label": {call(func(c *canvas.Context) { c.Link("/a", "", 0, 0, 1, 1) }), "label"},
		"transition":         {config(canvas.Config{Width: 1, Height: 1, Label: "x", Draw: noop, Transition: time.Second}), "Config.ID"},
		"negative time":      {config(canvas.Config{Width: 1, Height: 1, Label: "x", Draw: noop, ID: "a", Transition: -1}), "negative"},
		"select without id":  {config(canvas.Config{Width: 1, Height: 1, Label: "x", Draw: noop, Select: &canvas.Select{Label: "x", Action: interactive.Get("/a")}}), "Config.ID"},
		"select label":       {config(canvas.Config{Width: 1, Height: 1, Label: "x", Draw: noop, ID: "a", Select: &canvas.Select{Action: interactive.Get("/a")}}), "Select.Label"},
		"select post":        {config(canvas.Config{Width: 1, Height: 1, Label: "x", Draw: noop, ID: "a", Select: &canvas.Select{Label: "x", Action: interactive.Post("/a")}}), "interactive.Get"},
		"select confirm":     {config(canvas.Config{Width: 1, Height: 1, Label: "x", Draw: noop, ID: "a", Select: &canvas.Select{Label: "x", Action: interactive.Get("/a").WithConfirm("Sure?")}}), "WithConfirm"},
		"label align":        {call(func(c *canvas.Context) { c.Label("a", 0, 0, canvas.AlignStart, canvas.TopBaseline) }), "start"},
		"label baseline":     {call(func(c *canvas.Context) { c.Label("a", 0, 0, canvas.AlignLeft, canvas.HangingBaseline) }), "hanging"},
		"image":              {call(func(c *canvas.Context) { c.DrawImage("", 0, 0, 1, 1) }), "src"},
		"gradient stops":     {func() { canvas.LinearGradient(0, 0, 1, 1) }, "no stops"},
		"gradient stop":      {func() { canvas.ConicGradient(0, 0, 0, canvas.Stop{At: 2, Color: canvas.Primary}) }, "stop at 2"},
		"gradient stop low":  {func() { canvas.ConicGradient(0, 0, 0, canvas.Stop{At: -1e-6, Color: canvas.Primary}) }, "stop at -1e-06"},
		"gradient by hand":   {call(func(c *canvas.Context) { c.SetFillStyle(&canvas.Gradient{}) }), "LinearGradient"},
		"gradient nil":       {call(func(c *canvas.Context) { c.SetFillStyle((*canvas.Gradient)(nil)) }), "LinearGradient"},
		"gradient radius":    {func() { canvas.RadialGradient(0, 0, -1, 0, 0, 1, red) }, "-1"},
		"gradient not a num": {func() { canvas.LinearGradient(math.NaN(), 0, 1, 1, red) }, "NaN"},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				msg, _ := recover().(string)
				if !strings.HasPrefix(msg, "canvas: ") || !strings.Contains(msg, tc.want) {
					t.Errorf("panic %q, want one naming %q", msg, tc.want)
				}
			}()
			tc.do()
		})
	}
}

func TestFontFamilies(t *testing.T) {
	t.Parallel()
	for _, family := range []canvas.Family{"", canvas.MonoFont, "serif", "Open Sans", "Inherit Me", `"a, inherit, b"`, "var(--x, inherit)", `"Exo 2"`, `'Exo 2', "Noto Sans" , sans-serif`, "var(--brand, Georgia), -apple-system", "ヒラギノ角ゴ", "Noto Serif", "ui-serif, math", "serif , Times"} {
		page := payload(t, draw(func(c *canvas.Context) { c.SetFont(canvas.Font{Size: 1, Family: family}) }))
		if !strings.Contains(page, `"font":["400 1px `) {
			t.Errorf("%q is drawn as %s", family, page)
		}
	}
	// With one of these the browser ignores the size and the weight too.
	for _, family := range []canvas.Family{"inherit", "Exo, INITIAL", "revert-layer , serif", "revert-rule", "Serif Gothic", "Georgia, system-ui condensed", "\"a\rb\"", "'a\fb'", "var(--x, a;b)", "var(--x, })", "var(--x, a!b)"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%q is taken", family)
				}
			}()
			draw(func(c *canvas.Context) { c.SetFont(canvas.Font{Size: 1, Family: family}) })
		}()
	}
}

func TestAlphaIsHeldToItsRange(t *testing.T) {
	t.Parallel()
	for in, want := range map[float64]string{-1: "0.01%", 0: "0.01%", 0.25: "25%", 0.1 + 0.2: "30%", 1.0000001: "100%", 2: "100%"} {
		if got := string(canvas.Primary.Alpha(in)); got != "color-mix(in oklab, var(--color-primary) "+want+", transparent)" {
			t.Errorf("Alpha(%v) = %s, want %s", in, got, want)
		}
	}
	if got, want := canvas.Primary.Alpha(math.NaN()), canvas.Primary.Alpha(0); got != want {
		t.Errorf("Alpha(NaN) = %s, want %s", got, want)
	}
	if got := payload(t, draw(func(c *canvas.Context) { c.SetGlobalAlpha(-1); c.SetGlobalAlpha(2) })); !strings.HasSuffix(got, `"run":[0,0,0,1]}`) {
		t.Errorf("SetGlobalAlpha(-1) and (2) record %s", got)
	}
	// A share of a total can land a rounding step past 1, and what is left of
	// one a step below 0.
	left := 0.3
	for _, share := range []float64{0.1, 0.2} {
		left -= share
	}
	stops := canvas.ConicGradient(0, 0, 0, canvas.Stop{At: math.Nextafter(1, 2), Color: canvas.Primary}, canvas.Stop{At: left, Color: canvas.Primary}).Stops()
	if left >= 0 || stops[0].At != 1 || stops[1].At != 0 {
		t.Errorf("stops a step past the ends are at %v and %v, the second given as %v", stops[0].At, stops[1].At, left)
	}
}

func TestMarkup(t *testing.T) {
	t.Parallel()
	const hostile = `"><script>alert(1)</script>`
	got := string(canvas.Render(canvas.Config{
		Width: 100, Height: 50, Label: hostile, DescribedBy: "data", ID: "c1", Class: "chart",
		ExtraAttrs: corehtml.Attrs{"data-x": "1", "data-fui-canvas": "{}"},
		Draw: func(c *canvas.Context) {
			c.FillText(hostile, 0, 0)
			c.DrawImage("javascript:alert(1)", 0, 0, 1, 1)
			c.DrawImage("/logo.png", 0, 0, 1, 1)
			c.DrawImage("/logo.png", 1, 1, 1, 1)
		},
	}))
	if strings.Contains(got, "<script") || strings.Contains(got, "javascript:") {
		t.Errorf("hostile input reached the markup: %s", got)
	}
	root, rest, _ := strings.Cut(got, "<canvas")
	for _, want := range []string{`id="c1"`, `class="chart"`, `data-x="1"`, `data-cui-scope="canvas"`} {
		if !strings.Contains(root, want) {
			t.Errorf("root %q lacks %s", root, want)
		}
	}
	if strings.Contains(root, "data-fui-canvas") {
		t.Errorf("ExtraAttrs put a drawing on the root: %q", root)
	}
	for _, want := range []string{`role="img"`, `aria-describedby="data"`, `width="100"`, `height="50"`} {
		if !strings.Contains(rest, want) {
			t.Errorf("canvas lacks %s: %s", want, rest)
		}
	}
	if n := strings.Count(got, `src="/logo.png"`); n != 1 {
		t.Errorf("one image drawn twice is in the page %d times", n)
	}
}

func TestAWholeTurnGoesItsOwnWay(t *testing.T) {
	t.Parallel()
	const whole = 2 * math.Pi
	for _, tc := range []struct {
		from, to float64
		turn     canvas.Turn
		want     float64
	}{
		{1, 1 + whole, canvas.Clockwise, 1 + whole},
		{1, 1 - whole, canvas.Clockwise, 1 + whole},
		{1, 1 + whole, canvas.Counterclockwise, 1 - whole},
		{1, 1 - whole, canvas.Counterclockwise, 1 - whole},
		{1, 1 + math.Pi, canvas.Counterclockwise, 1 + math.Pi},
		{1, 0, canvas.Clockwise, 0},
		{1, 1, canvas.Clockwise, 1},
		{1, 1 - 5, canvas.Clockwise, 1 - 5},
		// The browser reads these angles as less than a whole turn.
		{2.22, 2.22 - whole, canvas.Clockwise, 2.22 + whole},
	} {
		calls := canvas.Record(canvas.Config{Width: 100, Height: 50, Label: "x", Draw: func(c *canvas.Context) {
			c.Arc(10, 10, 5, tc.from, tc.to, tc.turn)
		}})
		if got := calls[0].Args[4].(float64); math.Abs(got-tc.want) > 1e-6 {
			t.Errorf("an arc from %v to %v, turn %v, ends at %v, want %v", tc.from, tc.to, tc.turn, got, tc.want)
		}
	}
}

func TestMarkupWithNothingExtra(t *testing.T) {
	t.Parallel()
	got := string(draw(func(c *canvas.Context) { c.SetFont(canvas.Font{Size: 10}) }))
	if strings.Contains(got, "aria-describedby") || !strings.Contains(html.UnescapeString(got), `"font":["400 10px var(--font-body)"]`) {
		t.Errorf("a plain drawing is %s", got)
	}
}

func TestFallbackReplacesLabel(t *testing.T) {
	t.Parallel()
	got := string(canvas.Render(canvas.Config{Width: 1, Height: 1, Label: "Sales", Fallback: "<p>table</p>", Draw: func(*canvas.Context) {}}))
	if !strings.Contains(got, "<noscript><p>table</p></noscript>") {
		t.Errorf("no fallback in %s", got)
	}
	if got := string(draw(func(*canvas.Context) {})); !strings.Contains(got, "<noscript>Test</noscript>") {
		t.Errorf("no label for a reader without JavaScript in %s", got)
	}
}

func TestTokensAreInTheTheme(t *testing.T) {
	t.Parallel()
	css := style.CSSCustomPropertiesOf(theme.Default())
	source, err := os.ReadFile("values.go")
	if err != nil {
		t.Fatal(err)
	}
	tokens := regexp.MustCompile(`"var\((--[^)]*)\)"`).FindAllSubmatch(source, -1)
	if len(tokens) < 20 {
		t.Fatalf("values.go has %d tokens", len(tokens))
	}
	for _, token := range tokens {
		if !strings.Contains(css, string(token[1])+":") {
			t.Errorf("the theme declares no %s", token[1])
		}
	}
}

func TestDrawingIsJSON(t *testing.T) {
	t.Parallel()
	got := payload(t, draw(func(c *canvas.Context) {
		c.Translate(1e6, -0.00001)
		c.FillText("\xff \u2028 <&>'", 1, 1)
	}))
	var out struct {
		Str []string  `json:"str"`
		Run []float64 `json:"run"`
	}
	if err := json.Unmarshal([]byte(got), &out); err != nil {
		t.Fatalf("%v in %s", err, got)
	}
	if out.Str[0] != "\ufffd \u2028 <&>'" || out.Run[1] != 1e6 {
		t.Errorf("round trip = %+v", out)
	}
}
