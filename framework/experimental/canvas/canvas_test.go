package canvas_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"html"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	corehtml "github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
)

var drawingRe = regexp.MustCompile(`data-fui-canvas="([^"]*)"`)

func draw(f func(*canvas.Context)) render.HTML {
	return canvas.Render(canvas.Config{Width: 100, Height: 50, Label: "Test", Draw: f})
}

func payload(t *testing.T, h render.HTML) string {
	t.Helper()
	m := drawingRe.FindStringSubmatch(string(h))
	if m == nil {
		t.Fatalf("no drawing in %s", h)
	}
	return html.UnescapeString(m[1])
}

func wantContains(t *testing.T, got string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in %s", w, got)
		}
	}
}

func columns(t *testing.T, raw string) (out [][]float64) {
	t.Helper()
	var d struct {
		Cols []json.RawMessage `json:"cols"`
	}
	if err := json.Unmarshal([]byte(raw), &d); err != nil {
		t.Fatal(err)
	}
	for _, col := range d.Cols {
		var lo, hi float64
		var data string
		if err := json.Unmarshal(col, &[]any{&lo, &hi, &data}); err != nil {
			t.Fatal(err)
		}
		b, err := base64.StdEncoding.DecodeString(data)
		if err != nil {
			t.Fatal(err)
		}
		vs, q := make([]float64, len(b)/2), uint16(0)
		for i := range vs {
			q += uint16(b[2*i]) | uint16(b[2*i+1])<<8
			vs[i] = lo + (hi-lo)*float64(q)/65534
			if q == 65535 {
				vs[i] = math.NaN()
			}
		}
		out = append(out, vs)
	}
	return out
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
	want := `{"w":100,"h":50,"ops":["=fillStyle c","fillRect nnnn","=fillStyle g","=font f","fillText snn","setLineDash d"],"str":["hi"],"col":["var(--color-primary)","#ff0080"],"font":["italic 600 12.5px var(--font-body)"],"grad":[[[0,0,0,50],[0,0,1,1]]],"run":[0,0,1,0,0,100,50,2,0,1,0.33333334,0,10,10,2,0,3,0,4,0,1,2,5,2,4,2,5,0]}`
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
		if got, want := payload(t, page), `{"w":100,"h":50,"ops":["moveTo nn","lineTo nn"],"run":[0,1,2,1,3,4]}`; got != want || strings.Contains(string(page), "data-fui-canvas-box") {
			t.Errorf("%s: got %s (box=%v)", name, got, strings.Contains(string(page), "data-fui-canvas-box"))
		}
	}
}

func TestRefusals(t *testing.T) {
	t.Parallel()
	noop := func(*canvas.Context) {}
	cfg := func(c canvas.Config) func() { return func() { canvas.Render(c) } }
	call := func(f func(*canvas.Context)) func() { return func() { draw(f) } }
	red := canvas.Stop{Color: canvas.RGB(255, 0, 0)}
	for name, tc := range map[string]struct {
		do   func()
		want string
	}{
		"no label":           {cfg(canvas.Config{Width: 1, Height: 1, Draw: noop}), "Label"},
		"no draw":            {cfg(canvas.Config{Width: 1, Height: 1, Label: "x"}), "Draw"},
		"no size":            {cfg(canvas.Config{Label: "x", Draw: noop}), "0×0"},
		"side too long":      {cfg(canvas.Config{Width: 16385, Height: 1, Label: "x", Draw: noop}), "16385"},
		"too many pixels":    {cfg(canvas.Config{Width: 5000, Height: 5000, Label: "x", Draw: noop}), "16777216"},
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
		"transition":         {cfg(canvas.Config{Width: 1, Height: 1, Label: "x", Draw: noop, Transition: time.Second}), "Config.ID"},
		"negative time":      {cfg(canvas.Config{Width: 1, Height: 1, Label: "x", Draw: noop, ID: "a", Transition: -1}), "negative"},
		"select without id":  {cfg(canvas.Config{Width: 1, Height: 1, Label: "x", Draw: noop, Select: &canvas.Select{Label: "x", Action: interactive.Get("/a")}}), "Config.ID"},
		"select label":       {cfg(canvas.Config{Width: 1, Height: 1, Label: "x", Draw: noop, ID: "a", Select: &canvas.Select{Action: interactive.Get("/a")}}), "Select.Label"},
		"select post":        {cfg(canvas.Config{Width: 1, Height: 1, Label: "x", Draw: noop, ID: "a", Select: &canvas.Select{Label: "x", Action: interactive.Post("/a")}}), "interactive.Get"},
		"select confirm":     {cfg(canvas.Config{Width: 1, Height: 1, Label: "x", Draw: noop, ID: "a", Select: &canvas.Select{Label: "x", Action: interactive.Get("/a").WithConfirm("Sure?")}}), "WithConfirm"},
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
				if msg, _ := recover().(string); !strings.HasPrefix(msg, "canvas: ") || !strings.Contains(msg, tc.want) {
					t.Errorf("panic %q, want one naming %q", msg, tc.want)
				}
			}()
			tc.do()
		})
	}
}

func TestFontFamilies(t *testing.T) {
	t.Parallel()
	for _, f := range []canvas.Family{"", canvas.MonoFont, "serif", "Open Sans", "Inherit Me", `"a, inherit, b"`, "var(--x, inherit)", `"Exo 2"`, `'Exo 2', "Noto Sans" , sans-serif`, "var(--brand, Georgia), -apple-system", "ヒラギノ角ゴ", "Noto Serif", "ui-serif, math", "serif , Times"} {
		if p := payload(t, draw(func(c *canvas.Context) { c.SetFont(canvas.Font{Size: 1, Family: f}) })); !strings.Contains(p, `"font":["400 1px `) {
			t.Errorf("%q is drawn as %s", f, p)
		}
	}
	for _, f := range []canvas.Family{"inherit", "Exo, INITIAL", "revert-layer , serif", "revert-rule", "Serif Gothic", "Georgia, system-ui condensed", "\"a\rb\"", "'a\fb'", "var(--x, a;b)", "var(--x, })", "var(--x, a!b)"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%q is taken", f)
				}
			}()
			draw(func(c *canvas.Context) { c.SetFont(canvas.Font{Size: 1, Family: f}) })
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
	if canvas.Primary.Alpha(math.NaN()) != canvas.Primary.Alpha(0) {
		t.Error("Alpha(NaN) != Alpha(0)")
	}
	if got := payload(t, draw(func(c *canvas.Context) { c.SetGlobalAlpha(-1); c.SetGlobalAlpha(2) })); !strings.HasSuffix(got, `"run":[0,0,0,1]}`) {
		t.Errorf("SetGlobalAlpha recorded %s", got)
	}
	a := 0.3
	left := a - 0.1 - 0.2
	stops := canvas.ConicGradient(0, 0, 0, canvas.Stop{At: math.Nextafter(1, 2), Color: canvas.Primary}, canvas.Stop{At: left, Color: canvas.Primary}).Stops()
	if left >= 0 || stops[0].At != 1 || stops[1].At != 0 {
		t.Errorf("stops = %+v (left=%v)", stops, left)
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
	if strings.Contains(got, "<script") || strings.Contains(got, "javascript:") || strings.Count(got, `src="/logo.png"`) != 1 {
		t.Errorf("bad markup: %s", got)
	}
	root, rest, _ := strings.Cut(got, "<canvas")
	if strings.Contains(root, "data-fui-canvas") {
		t.Errorf("ExtraAttrs put data-fui-canvas on root: %q", root)
	}
	wantContains(t, root, `id="c1"`, `class="chart"`, `data-x="1"`, `data-cui-scope="canvas"`)
	wantContains(t, rest, `role="img"`, `aria-describedby="data"`, `width="100"`, `height="50"`)
}

func TestAWholeTurnGoesItsOwnWay(t *testing.T) {
	t.Parallel()
	const whole = 2 * math.Pi
	for _, tc := range []struct {
		from, to float64
		turn     canvas.Turn
		want     float64
	}{
		{1, 1 + whole, canvas.Clockwise, 1 + whole}, {1, 1 - whole, canvas.Clockwise, 1 + whole},
		{1, 1 + whole, canvas.Counterclockwise, 1 - whole}, {1, 1 - whole, canvas.Counterclockwise, 1 - whole},
		{1, 1 + math.Pi, canvas.Counterclockwise, 1 + math.Pi}, {1, 0, canvas.Clockwise, 0},
		{1, 1, canvas.Clockwise, 1}, {1, 1 - 5, canvas.Clockwise, 1 - 5}, {2.22, 2.22 - whole, canvas.Clockwise, 2.22 + whole},
	} {
		calls := canvas.Record(canvas.Config{Width: 100, Height: 50, Label: "x", Draw: func(c *canvas.Context) { c.Arc(10, 10, 5, tc.from, tc.to, tc.turn) }})
		if got := calls[0].Args[4].(float64); math.Abs(got-tc.want) > 1e-6 {
			t.Errorf("arc(%v..%v, %v) = %v, want %v", tc.from, tc.to, tc.turn, got, tc.want)
		}
	}
}

func TestMarkupWithNothingExtra(t *testing.T) {
	t.Parallel()
	if got := string(draw(func(c *canvas.Context) { c.SetFont(canvas.Font{Size: 10}) })); strings.Contains(got, "aria-describedby") || !strings.Contains(html.UnescapeString(got), `"font":["400 10px var(--font-body)"]`) {
		t.Errorf("plain drawing = %s", got)
	}
}

func TestFallbackReplacesLabel(t *testing.T) {
	t.Parallel()
	wantContains(t, string(canvas.Render(canvas.Config{Width: 1, Height: 1, Label: "Sales", Fallback: "<p>table</p>", Draw: func(*canvas.Context) {}})), "<noscript><p>table</p></noscript>")
	wantContains(t, string(draw(func(*canvas.Context) {})), "<noscript>Test</noscript>")
}

func TestTokensAreInTheTheme(t *testing.T) {
	t.Parallel()
	css := style.CSSCustomPropertiesOf(theme.Default())
	source, err := os.ReadFile("canvas.go")
	if err != nil {
		t.Fatal(err)
	}
	tokens := regexp.MustCompile(`"var\((--[^)]*)\)"`).FindAllSubmatch(source, -1)
	if len(tokens) < 20 {
		t.Fatalf("canvas.go has %d tokens", len(tokens))
	}
	for _, tok := range tokens {
		if !strings.Contains(css, string(tok[1])+":") {
			t.Errorf("theme declares no %s", tok[1])
		}
	}
}

func TestDrawingIsJSON(t *testing.T) {
	t.Parallel()
	got := payload(t, draw(func(c *canvas.Context) { c.Translate(1e6, -0.00001); c.FillText("\xff \u2028 <&>'", 1, 1) }))
	var out struct {
		Str []string  `json:"str"`
		Run []float64 `json:"run"`
	}
	if err := json.Unmarshal([]byte(got), &out); err != nil || out.Str[0] != "\ufffd \u2028 <&>'" || out.Run[1] != 1e6 {
		t.Fatalf("round trip (%v) = %+v in %s", err, out, got)
	}
}

func TestColumnsKeepTheirPlaces(t *testing.T) {
	t.Parallel()
	rng, xs, ys := rand.New(rand.NewPCG(1, 2)), make([]float64, 5000), make([]float64, 5000)
	for i := range xs {
		xs[i], ys[i] = rng.Float64()*1600-200, rng.Float64()*800
	}
	xs[7], ys[9] = math.NaN(), math.Inf(1)
	page := payload(t, draw(func(c *canvas.Context) { c.FillCircles(xs, ys, 2) }))
	if !strings.Contains(page, `"ops":["fillCircles ppn"]`) || !strings.HasSuffix(page, `"run":[0,0,1,2]}`) || float64(len(page))/5000 > 5.4 {
		t.Errorf("bad column payload (%.2f B/pt): %s", float64(len(page))/5000, page[:min(200, len(page))])
	}
	for i, want := range [][]float64{xs, ys} {
		for j, got := range columns(t, page)[i] {
			if v, gap := want[j], math.IsNaN(got); gap != (math.IsNaN(v) || math.IsInf(v, 0)) || math.Abs(got-v) > 1600.0/65534 && !gap {
				t.Fatalf("col %d[%d]: %v -> %v", i, j, v, got)
			}
		}
	}
}

func TestPointsAreCopied(t *testing.T) {
	t.Parallel()
	cfg := canvas.Config{Width: 100, Height: 50, Label: "x", Draw: func(c *canvas.Context) {
		xs, ys := []float64{0, 1}, make([]float64, 2)
		for _, s := range [][]float64{{1, 2}, {10, 20}} {
			copy(ys, s)
			c.Polyline(xs, ys)
			c.FillCircles(xs, ys, 1)
		}
	}}
	got, calls := columns(t, payload(t, canvas.Render(cfg))), canvas.Record(cfg)
	for i, want := range [][]float64{{1, 2}, {1, 2}, {10, 20}, {10, 20}} {
		if !slices.Equal(got[2*i+1], want) || !reflect.DeepEqual(calls[i].Args[1], want) {
			t.Errorf("call %d: wire=%v record=%v want=%v", i, got[2*i+1], calls[i].Args[1], want)
		}
	}
}

func TestShortColumns(t *testing.T) {
	t.Parallel()
	for name, col := range map[string][]float64{"one value": {5, 5}, "no value": {math.NaN()}, "empty": {}} {
		if got := columns(t, payload(t, draw(func(c *canvas.Context) { c.Polyline(col, col) }))); len(got[0]) != len(col) || len(col) == 2 && got[0][1] != 5 {
			t.Errorf("%s: %v -> %v", name, col, got)
		}
	}
}

func TestRecordNamesEveryCall(t *testing.T) {
	t.Parallel()
	seen := map[string][]any{}
	for _, c := range canvas.Record(canvas.Config{Width: 100, Height: 50, Label: "x", ID: "r", Draw: everything}) {
		seen[c.Name] = c.Args
	}
	for name, want := range map[string][]any{
		"save": {}, "translate": {1.0, 1.0}, "lineWidth": {2.0}, "lineCap": {"round"}, "setLineDash": {[]float64{1, 2}},
		"shadowColor": {canvas.Text}, "shadowBlur": {2.0}, "font": {canvas.Font{Size: 14, Italic: true, Family: canvas.MonoFont}},
		"arc": {5.0, 5.0, 5.0, 0.0, math.Pi, true}, "fillText": {"a", 0.0, 0.0, 5.0},
		"ellipse": {5.0, 5.0, 5.0, 2.0, 0.0, 0.0, math.Pi, false}, "polyline": {[]float64{1, 2}, []float64{3, 4}},
		"label": {canvas.LabelText{Text: "L", Align: canvas.AlignRight, Baseline: canvas.MiddleBaseline}, 1.0, 2.0},
	} {
		if !reflect.DeepEqual(seen[name], want) {
			t.Errorf("%s = %#v, want %#v", name, seen[name], want)
		}
	}
	if g, ok := seen["fillStyle"][0].(*canvas.Gradient); !ok || g == nil {
		t.Errorf("fillStyle = %#v", seen["fillStyle"])
	}
	if seen["drawImage"][0] != canvas.ImageURL("/dot.png") {
		t.Errorf("drawImage = %#v", seen["drawImage"][0])
	}
	if link, ok := seen["place"][0].(render.HTML); !ok || !strings.Contains(string(link), "Home") {
		t.Errorf("place = %#v", seen["place"])
	}
}

func TestRecordKeepsEachStyle(t *testing.T) {
	t.Parallel()
	fades := []*canvas.Gradient{canvas.LinearGradient(0, 0, 1, 1, canvas.Stop{Color: canvas.Text}), canvas.LinearGradient(0, 0, 2, 2, canvas.Stop{Color: canvas.Text})}
	fonts, order := []canvas.Font{{Size: 10}, {Size: 12, Weight: 700}, {Size: 10, Weight: 400, Family: canvas.BodyFont}}, []int{0, 1, 2, 1, 0}
	calls := canvas.Record(canvas.Config{Width: 100, Height: 50, Label: "x", Draw: func(c *canvas.Context) {
		for _, i := range order {
			c.SetFont(fonts[i])
			c.SetFillStyle(fades[i%2])
		}
	}})
	for at, i := range order {
		if calls[2*at].Args[0] != fonts[i] || calls[2*at+1].Args[0] != fades[i%2] {
			t.Errorf("style %d = %v %v", at, calls[2*at].Args[0], calls[2*at+1].Args[0])
		}
	}
}

func TestScale(t *testing.T) {
	t.Parallel()
	y := canvas.Scale{Min: 0, Max: 250, From: 200, To: 0}
	if y.At(0) != 200 || y.At(250) != 0 || y.At(125) != 100 || y.Value(100) != 125 {
		t.Errorf("At/Value: %v %v %v %v", y.At(0), y.At(250), y.At(125), y.Value(100))
	}
	for _, tc := range []struct {
		scale canvas.Scale
		n     int
		want  []float64
	}{
		{y, 5, []float64{0, 50, 100, 150, 200, 250}}, {canvas.Scale{Min: -3, Max: 7}, 4, []float64{-2.5, 0, 2.5, 5}},
		{canvas.Scale{Min: 1, Max: 1}, 4, nil}, {canvas.Scale{Min: math.NaN(), Max: 1}, 4, nil}, {y, 0, nil},
		{canvas.Scale{Min: 0, Max: 0.6}, 3, []float64{0, 0.2, 0.4, 0.6}}, {canvas.Scale{Min: -0.6, Max: 0}, 3, []float64{-0.6, -0.4, -0.2, 0}},
		{canvas.Scale{Min: 1e300, Max: math.Nextafter(1e300, 2e300)}, 4, nil}, {canvas.Scale{Min: 5e-17, Max: 1}, 5, []float64{0, 0.2, 0.4, 0.6, 0.8, 1}},
		{canvas.Scale{Min: -1, Max: math.Copysign(0, -1)}, 2, []float64{-1, -0.5, 0}}, {canvas.Scale{Min: 0.05, Max: 0.15}, 4, []float64{0.05, 0.075, 0.1, 0.125, 0.15}},
	} {
		got := tc.scale.Ticks(tc.n)
		if len(got) > 2*max(tc.n, 1)+1 || !slices.Equal(got, tc.want) || (got == nil) != (tc.want == nil) || slices.ContainsFunc(got, func(v float64) bool { return v == 0 && math.Signbit(v) }) {
			t.Errorf("%+v.Ticks(%d) = %v, want %v", tc.scale, tc.n, got, tc.want)
		}
	}
}

func TestTicksOfOddRanges(t *testing.T) {
	t.Parallel()
	odd := []float64{0, 5e-324, 1e-310, 1, 1e15, 1e300, math.MaxFloat64, math.Inf(1), math.NaN()}
	for _, a := range odd {
		for _, b := range odd {
			for _, sc := range []canvas.Scale{{Min: a, Max: b}, {Min: -a, Max: b}, {Min: a, Max: math.Nextafter(a, math.Inf(1))}} {
				got, slack := sc.Ticks(4), (sc.Max-sc.Min)/1e8
				off := func(v float64) bool { return !(v >= sc.Min-slack && v <= sc.Max+slack) }
				if len(got) > 6 || len(slices.Compact(slices.Clone(got))) < len(got) || slices.ContainsFunc(got, off) || got != nil && !(sc.Max > sc.Min) {
					t.Errorf("%+v.Ticks(4) = %v", sc, got)
				}
			}
		}
	}
}

func TestSelectedArea(t *testing.T) {
	t.Parallel()
	read := func(q string) (canvas.Rect, error) {
		return canvas.SelectedArea(httptest.NewRequest(http.MethodGet, "/rows?"+q, nil))
	}
	for q, want := range map[string]canvas.Rect{
		"x0=1&y0=2&x1=11&y1=22": {X: 1, Y: 2, W: 10, H: 20}, "x0=11&y0=22&x1=1&y1=2": {X: 1, Y: 2, W: 10, H: 20}, "now=5&x0=&y0=&x1=&y1=": {},
	} {
		if got, err := read(q); err != nil || got != want {
			t.Errorf("%s = %+v, %v", q, got, err)
		}
	}
	for _, q := range []string{"", "x0=1&y0=2&x1=1&y1=5", "x0=NaN&y0=0&x1=1&y1=1", "x0=0&y0=0&x1=Inf&y1=1", "x0=a&y0=0&x1=1&y1=1", "x0=1&y0=1", "x0=1&y0=1&x1=&y1=", "x0=&y0=", "x0=-1.7e308&y0=0&x1=1.7e308&y1=1"} {
		if _, err := read(q); func() bool {
			r, ok := errors.AsType[*handler.Error](err)
			return !ok || r.Code != http.StatusBadRequest
		}() {
			t.Errorf("%q = %v, want 400", q, err)
		}
	}
}

func TestTheServersAreaIsCutToTheDrawing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		area canvas.Rect
		want string
	}{
		{canvas.Rect{X: 1, Y: 2, W: 10, H: 20}, "1 2 11 22"}, {canvas.Rect{X: -150, Y: 10, W: 200, H: 5000}, "0 10 50 50"},
		{canvas.Rect{X: 100, Y: 0, W: 10, H: 10}, "   "}, {canvas.Rect{X: 5, Y: 5, W: -1, H: 10}, "   "}, {canvas.Rect{X: math.NaN(), Y: 0, W: 10, H: 10}, "   "},
	} {
		page := string(canvas.Render(canvas.Config{Width: 100, Height: 50, Label: "x", ID: "c", Draw: func(*canvas.Context) {}, Select: &canvas.Select{Label: "x", Action: interactive.Get("/rows"), Area: tc.area}}))
		var got []string
		for _, name := range []string{"x0", "y0", "x1", "y1"} {
			_, rest, _ := strings.Cut(page, `name="`+name+`" type="hidden" value="`)
			v, _, _ := strings.Cut(rest, `"`)
			got = append(got, v)
		}
		if s := strings.Join(got, " "); s != tc.want {
			t.Errorf("%+v -> %q, want %q", tc.area, s, tc.want)
		}
	}
}

func TestSelectAndLinkMarkup(t *testing.T) {
	t.Parallel()
	const hostile = `"><script>alert(1)</script>`
	cat := i18n.NewMapCatalog()
	cat.Set("es", "canvas.select_help", i18n.Message{Text: "Ayuda"})
	got := string(canvas.Render(canvas.Config{
		Width: 100, Height: 50, Label: "Chart", ID: "c1",
		Select: &canvas.Select{Label: hostile, Ctx: i18n.WithTranslator(t.Context(), i18n.NewTranslator(cat, "es")), Action: interactive.Get("/rows"), Area: canvas.Rect{X: 1, Y: 2, W: 10, H: 20}},
		Draw: func(c *canvas.Context) {
			c.Link("/a", hostile, 0, 0, 10, 10)
			c.Label(hostile, 0, 0, canvas.AlignLeft, canvas.TopBaseline)
			c.Link("javascript:alert(1)", "B", 0, 0, 10, 10)
		},
	}))
	if strings.Contains(got, "<script") || strings.Contains(got, "javascript:") {
		t.Errorf("hostile markup: %s", got)
	}
	wantContains(t, got, `data-fui-canvas-select="100 50"`, `data-cui-rpc="/rows"`, `aria-describedby="c1-select-help"`, `id="c1-select-help">Ayuda</p>`, `<span aria-hidden="true" class="canvas-label`, `name="x0" type="hidden" value="1"`, `name="y1" type="hidden" value="22"`, `id="c1-tip-0"`, `id="c1-tip-2"`, `href="/a"`)
}
