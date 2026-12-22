package canvas_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
)

// unpack reads a column the way canvas.js does.
func unpack(t *testing.T, raw json.RawMessage) []float64 {
	t.Helper()
	var min, max float64
	var data string
	if err := json.Unmarshal(raw, &[]any{&min, &max, &data}); err != nil {
		t.Fatal(err)
	}
	b, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]float64, len(b)/2)
	var q uint16
	for i := range out {
		q += uint16(b[2*i]) | uint16(b[2*i+1])<<8
		out[i] = min + (max-min)*float64(q)/65534
		if q == 65535 {
			out[i] = math.NaN()
		}
	}
	return out
}

func columns(t *testing.T, payload string) (out [][]float64) {
	t.Helper()
	var d struct {
		Cols []json.RawMessage `json:"cols"`
	}
	if err := json.Unmarshal([]byte(payload), &d); err != nil {
		t.Fatal(err)
	}
	for _, c := range d.Cols {
		out = append(out, unpack(t, c))
	}
	return out
}

func TestColumnsKeepTheirPlaces(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	xs, ys := make([]float64, 5000), make([]float64, 5000)
	for i := range xs {
		xs[i], ys[i] = rng.Float64()*1600-200, rng.Float64()*800
	}
	xs[7], ys[9] = math.NaN(), math.Inf(1)
	page := payload(t, draw(func(c *canvas.Context) { c.FillCircles(xs, ys, 2) }))
	if !strings.Contains(page, `"ops":["fillCircles ppn"]`) || !strings.HasSuffix(page, `"run":[0,0,1,2]}`) {
		t.Errorf("a cloud of points is %s", page[:200])
	}
	if perPoint := float64(len(page)) / 5000; perPoint > 5.4 {
		t.Errorf("%.2f bytes a point, the docs say about 5", perPoint)
	}
	for i, want := range [][]float64{xs, ys} {
		got := columns(t, page)[i]
		for j, v := range want {
			if gap := math.IsNaN(got[j]); gap != (math.IsNaN(v) || math.IsInf(v, 0)) || math.Abs(got[j]-v) > 1600.0/65534 && !gap {
				t.Fatalf("column %d: %v became %v", i, v, got[j])
			}
		}
	}
}

func TestShortColumns(t *testing.T) {
	for name, col := range map[string][]float64{"one value": {5, 5}, "no value": {math.NaN()}, "empty": {}} {
		got := columns(t, payload(t, draw(func(c *canvas.Context) { c.Polyline(col, col) })))
		if len(got[0]) != len(col) || len(col) == 2 && got[0][1] != 5 {
			t.Errorf("%s: %v became %v", name, col, got)
		}
	}
}

func TestRecordNamesEveryCall(t *testing.T) {
	calls := canvas.Record(canvas.Config{Width: 100, Height: 50, Label: "x", ID: "r", Draw: everything})
	seen := map[string][]any{}
	for _, c := range calls {
		seen[c.Name] = c.Args
	}
	for name, want := range map[string][]any{
		"save":        {},
		"translate":   {1.0, 1.0},
		"lineWidth":   {2.0},
		"lineCap":     {"round"},
		"setLineDash": {[]float64{1, 2}},
		"shadowColor": {canvas.Text},
		"shadowBlur":  {2.0},
		"font":        {canvas.Font{Size: 14, Italic: true, Family: canvas.MonoFont}},
		"arc":         {5.0, 5.0, 5.0, 0.0, math.Pi, true},
		"fillText":    {"a", 0.0, 0.0, 5.0},
		"polyline":    {[]float64{1, 2}, []float64{3, 4}},
		"label":       {canvas.LabelText{Text: "L", Align: canvas.AlignRight, Baseline: canvas.MiddleBaseline}, 1.0, 2.0},
	} {
		if got := seen[name]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %#v, want %#v", name, got, want)
		}
	}
	if g, ok := seen["fillStyle"][0].(*canvas.Gradient); !ok || g == nil {
		t.Errorf("fillStyle = %#v, want the gradient", seen["fillStyle"])
	}
	if src := seen["drawImage"][0]; src != canvas.ImageURL("/dot.png") {
		t.Errorf("drawImage = %#v", src)
	}
}

func TestScale(t *testing.T) {
	y := canvas.Scale{Min: 0, Max: 250, From: 200, To: 0}
	if y.At(0) != 200 || y.At(250) != 0 || y.At(125) != 100 || y.Value(100) != 125 {
		t.Errorf("At and Value: %v %v %v %v", y.At(0), y.At(250), y.At(125), y.Value(100))
	}
	for _, tc := range []struct {
		scale canvas.Scale
		n     int
		want  []float64
	}{
		{y, 5, []float64{0, 50, 100, 150, 200, 250}},
		{canvas.Scale{Min: -3, Max: 7}, 4, []float64{-2.5, 0, 2.5, 5}},
		{canvas.Scale{Min: 1, Max: 1}, 4, nil},
		{canvas.Scale{Min: math.NaN(), Max: 1}, 4, nil},
		{y, 0, nil},
		{canvas.Scale{Min: 1e300, Max: math.Nextafter(1e300, 2e300)}, 4, nil},
	} {
		got := tc.scale.Ticks(tc.n)
		if len(got) > 2*max(tc.n, 1)+1 || tc.want != nil && !slices.Equal(got, tc.want) || tc.want == nil && tc.scale.Max == tc.scale.Min && got != nil {
			t.Errorf("%+v.Ticks(%d) = %v, want %v", tc.scale, tc.n, got, tc.want)
		}
	}
}

func TestTicksOfOddRanges(t *testing.T) {
	odd := []float64{0, 5e-324, 1e-310, 1, 1e15, 1e300, math.MaxFloat64, math.Inf(1), math.NaN()}
	for _, a := range odd {
		for _, b := range odd {
			for _, scale := range []canvas.Scale{{Min: a, Max: b}, {Min: -a, Max: b}, {Min: a, Max: math.Nextafter(a, math.Inf(1))}} {
				if got := scale.Ticks(4); len(got) > 6 {
					t.Errorf("%+v.Ticks(4) has %d ticks", scale, len(got))
				}
			}
		}
	}
}

func TestSelectedArea(t *testing.T) {
	read := func(query string) (canvas.Rect, error) {
		return canvas.SelectedArea(httptest.NewRequest(http.MethodGet, "/rows?"+query, nil))
	}
	for query, want := range map[string]canvas.Rect{
		"x0=1&y0=2&x1=11&y1=22": {X: 1, Y: 2, W: 10, H: 20},
		"x0=11&y0=22&x1=1&y1=2": {X: 1, Y: 2, W: 10, H: 20},
	} {
		if got, err := read(query); err != nil || got != want {
			t.Errorf("%s = %+v, %v", query, got, err)
		}
	}
	for _, query := range []string{"", "x0=1&y0=2&x1=1&y1=5", "x0=NaN&y0=0&x1=1&y1=1", "x0=0&y0=0&x1=Inf&y1=1", "x0=a&y0=0&x1=1&y1=1", "x0=1&y0=1"} {
		_, err := read(query)
		if refused, ok := errors.AsType[*handler.Error](err); !ok || refused.Code != http.StatusBadRequest {
			t.Errorf("%q = %v, want a 400", query, err)
		}
	}
}

func TestSelectAndLinkMarkup(t *testing.T) {
	const hostile = `"><script>alert(1)</script>`
	catalog := i18n.NewMapCatalog()
	catalog.Set("es", "canvas.select_help", i18n.Message{Text: "Ayuda"})
	spanish := i18n.WithTranslator(t.Context(), i18n.NewTranslator(catalog, "es"))
	got := string(canvas.Render(canvas.Config{
		Width: 100, Height: 50, Label: "Chart", ID: "c1",
		Select: &canvas.Select{Label: hostile, Ctx: spanish, Action: interactive.Get("/rows"), Area: canvas.Rect{X: 1, Y: 2, W: 10, H: 20}},
		Draw: func(c *canvas.Context) {
			c.Link("/a", hostile, 0, 0, 10, 10)
			c.Label(hostile, 0, 0, canvas.AlignLeft, canvas.TopBaseline)
			c.Link("javascript:alert(1)", "B", 0, 0, 10, 10)
		},
	}))
	if strings.Contains(got, "<script") || strings.Contains(got, "javascript:") {
		t.Errorf("hostile input reached the markup: %s", got)
	}
	for _, want := range []string{
		`data-fui-canvas-select="100 50"`, `data-cui-rpc="/rows"`, `aria-describedby="c1-select-help"`, `id="c1-select-help">Ayuda</p>`,
		`<span aria-hidden="true" class="fui-canvas__label`, `name="x0" type="hidden" value="1"`, `name="y1" type="hidden" value="22"`, `id="c1-tip-0"`, `id="c1-tip-2"`, `href="/a"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %s in %s", want, got)
		}
	}
}
