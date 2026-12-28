package csscolor

import (
	"math"
	"testing"
)

func TestParse(t *testing.T) {
	for s, want := range map[string][4]float64{
		"#fff":                     {1, 1, 1, 1},
		"#FF000080":                {1, 0, 0, 128.0 / 255},
		"rgb(255 0 0 / 50%)":       {1, 0, 0, 0.5},
		"rgba(0, 51, 255, 0.2)":    {0, 0.2, 1, 0.2},
		"hsl(120 100% 50%)":        {0, 1, 0, 1},
		"oklch(0.628 0.2577 29.2)": {1, 0, 0, 1},
		"oklab(1 0 0 / 2)":         {1, 1, 1, 1},
		"oklab(1.5 0.1 0)":         {1, 0.88, 0.98, 1},
		"rgb(+2.55e2, 0,0)":        {1, 0, 0, 1},
		"rgb(none 0 100%/.5)":      {0, 0, 1, 0.5},
		"hsl(400grad 1e2% 50%)":    {1, 0, 0, 1},
		"HSL(-240DEG 100% 50%)":    {0, 1, 0, 1},
		"hsl(2.0944rad 100% 50%)":  {0, 1, 0, 1},
		"hsl(.5turn 150% 50%)":     {0, 1, 1, 1},
		"hsl(120 100% 150%)":       {1, 1, 1, 1},
		"hsl(none 100 50)":         {1, 0, 0, 1},
		"hsla(120, 100%, 50%, .5)": {0, 1, 0, 0.5},
		"rgb(300 -20 51)":          {1, 0, 0.2, 1},
		"rgb(100%, 0%, 20%, 50%)":  {1, 0, 0.2, 0.5},
		"rgb(255\t0\n51)":          {1, 0, 0.2, 1},
		"oklch(1.5 0.1 0 / none)":  {1, 0.88, 0.98, 0},
	} {
		r, g, b, a, ok := Parse(s)
		if !ok {
			t.Errorf("Parse(%q) failed", s)
		}
		for i, v := range []float64{r, g, b, a} {
			if math.Abs(v-want[i]) > 0.02 {
				t.Errorf("Parse(%q) channel %d = %v, want %v", s, i, v, want[i])
			}
		}
	}
	for _, s := range []string{"", "red", "#12", "var(--x)", "rgb(1 2)", "rgb(a b c)", "lab(1 2 3)", "rgb(1 2 3 / x)", "hsl(x 1% 1%)", "oklab(x 0 0)", "oklch(x 0 0)",
		"rgb(nan 0 0)", "rgb(inf 0 0)", "rgb(1_0 0 0)", "rgb(1. 0 0)", "rgb(0x1p4 0 0)", "rgb(1 2 3 4)", "rgb(1, 2, 3 / 4)", "rgb(1 2, 3)", "rgb(1,,2,3)", "rgb(1 2 3 / )", "rgb(1 2 var(--x))", "hsl(50% 50% 50%)",
		"rgb(10%, 20, 30)", "rgb(none, 0, 0)", "rgb(1, 2, 3, none)", "hsl(120, 50, 50)", "hsl(120, 50%, 50)", "oklab(0.6, 0.1, 0.1)", "oklch(0.6, 0.1, 30)", "hsl(nonedeg 50% 50%)", "rgb(255\u00a00 0)", "\u00a0#fff",
		"hsl(120%deg 100% 50%)", "hsl(50%grad 100% 50%)", "hsl(50%rad 100% 50%)", "oklch(0.5 0.1 50%turn)", "oklab(.5 1e200 0)", "oklch(0.5 0.1 1e308turn)", "hsl(1e308turn 100% 50%)"} {
		if _, _, _, _, ok := Parse(s); ok {
			t.Errorf("Parse(%q) succeeded", s)
		}
	}
}

func TestOKLabRoundTrip(t *testing.T) {
	for _, c := range [][3]float64{{0, 0, 0}, {1, 1, 1}, {0.1, 0.5, 0.9}, {1, 0, 0}} {
		r, g, b := FromOKLab(OKLab(c[0], c[1], c[2]))
		for i, v := range []float64{r, g, b} {
			if math.Abs(v-c[i]) > 1e-4 {
				t.Errorf("%v came back with channel %d = %v", c, i, v)
			}
		}
	}
}
