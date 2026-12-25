package ui

import (
	stdhtml "html"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

func TestBarChartEmptyRendersEmptyState(t *testing.T) {
	t.Parallel()
	// No bars is a normal data-bound state (a brand-new user has no rows),
	// not misuse. It must render a calm empty state, never panic.
	h := string(BarChart(BarChartConfig{}))
	if !strings.Contains(h, `data-cui-comp="ui-chart-empty"`) {
		t.Errorf("empty BarChart should render the chart empty state:\n%s", h)
	}
	if strings.Contains(h, "<rect ") {
		t.Errorf("empty BarChart should not emit bars:\n%s", h)
	}
}

func TestBarChartRejectsNegative(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("BarChart with negative Value should panic")
		}
	}()
	BarChart(BarChartConfig{Bars: []BarChartBar{{Label: "x", Value: -1}}})
}

func TestBarChartEmitsRectPerBar(t *testing.T) {
	t.Parallel()
	h := string(BarChart(BarChartConfig{
		Bars: []BarChartBar{
			{Label: "A", Value: 10},
			{Label: "B", Value: 20},
			{Label: "C", Value: 30},
		},
	}))
	if c := strings.Count(h, "<rect "); c != 3 {
		t.Errorf("expected 3 <rect> bars, got %d:\n%s", c, h)
	}
}

func TestBarChartLabelEmitsTitle(t *testing.T) {
	t.Parallel()
	h := string(BarChart(BarChartConfig{
		Bars: []BarChartBar{{Label: "Q1", Value: 100}},
	}))
	if !strings.Contains(h, "<title>") {
		t.Errorf("Bar with Label should embed <title>:\n%s", h)
	}
	if !strings.Contains(h, "Q1: 100") {
		t.Errorf("title should include 'Label: Value':\n%s", h)
	}
}

func TestBarChartShowLabelsEmitsText(t *testing.T) {
	t.Parallel()
	on := string(BarChart(BarChartConfig{
		Bars:       []BarChartBar{{Label: "Q1", Value: 1}},
		ShowLabels: true,
	}))
	if !classTokenPresent(on, "fui-bar-chart__label") {
		t.Errorf("ShowLabels=true should emit .fui-bar-chart__label text:\n%s", on)
	}
}

func TestBarChartShowAxisEmitsValueLabels(t *testing.T) {
	t.Parallel()
	h := string(BarChart(BarChartConfig{
		Bars:     []BarChartBar{{Label: "x", Value: 100}},
		ShowAxis: true,
	}))
	if !classTokenPresent(h, "fui-bar-chart__axis-label") {
		t.Errorf("ShowAxis=true should emit axis labels:\n%s", h)
	}
}

func TestBarChartColorOverridesViaPalette(t *testing.T) {
	t.Parallel()
	h := string(BarChart(BarChartConfig{
		Bars: []BarChartBar{{Label: "x", Value: 1, Color: "danger"}},
	}))
	if !classTokenPresent(h, "fui-bar-chart__bar--danger") {
		t.Errorf("palette Color should add modifier class:\n%s", h)
	}
}

// Value labels ride above every bar by default so magnitudes are legible
// without hovering: the primary dashboard-readability fix.
func TestBarChartValueLabelsOnByDefault(t *testing.T) {
	t.Parallel()
	h := string(BarChart(BarChartConfig{
		Bars: []BarChartBar{{Label: "A", Value: 8}, {Label: "B", Value: 12}},
	}))
	if !classTokenPresent(h, "fui-bar-chart__value") {
		t.Errorf("value labels should render by default:\n%s", h)
	}
	// The rendered magnitude text must appear (12 with no separators).
	if !strings.Contains(h, ">12<") {
		t.Errorf("bar value 12 should be printed as a label:\n%s", h)
	}
}

func TestBarChartHideValuesOptOut(t *testing.T) {
	t.Parallel()
	h := string(BarChart(BarChartConfig{
		Bars:       []BarChartBar{{Label: "A", Value: 8}},
		HideValues: true,
	}))
	if classTokenPresent(h, "fui-bar-chart__value") {
		t.Errorf("HideValues=true must suppress value labels:\n%s", h)
	}
}

// Uniform data must not render as full-height slabs: with headroom the
// tallest bar sits well below the plot ceiling. We assert the rendered
// bar height is meaningfully less than the plot height.
func TestBarChartUniformDataHasHeadroom(t *testing.T) {
	t.Parallel()
	h := string(BarChart(BarChartConfig{
		Bars:   []BarChartBar{{Label: "A", Value: 8}, {Label: "B", Value: 8}, {Label: "C", Value: 8}, {Label: "D", Value: 8}},
		Height: 180,
	}))
	// Grab the first bar's height attribute.
	before, _, ok := strings.Cut(h, `class="fui-bar-chart__bar`)
	if !ok {
		t.Fatalf("no bar rendered:\n%s", h)
	}
	hi := strings.LastIndex(before, ` height="`)
	if hi < 0 {
		t.Fatalf("bar has no height:\n%s", h)
	}
	rest := h[hi+len(` height="`):]
	val := rest[:strings.Index(rest, `"`)]
	bh, err := strconv.ParseFloat(val, 64)
	if err != nil {
		t.Fatalf("unparseable bar height %q: %v", val, err)
	}
	// Plot band is ~165px (180 minus the value-label top gutter). A uniform
	// bar pinned at 100% would fill it; with the nice-rounded headroom the
	// tallest bar lands near 80%, so it must be clearly short of the ceiling.
	if bh > 140 {
		t.Errorf("uniform bar height %v looks like a full-height slab (no headroom)", bh)
	}
}

// FitHeight hugs the tallest bar: the SVG height becomes the gutters
// plus exactly the tallest bar's 96px, so the blank band the fixed
// height pads above the caps is gone — while the bar RATIOS (the
// nice-maximum headroom) stay identical to the fixed-height chart.
func TestBarChartFitHeightHugsTallestBar(t *testing.T) {
	t.Parallel()
	bars := []BarChartBar{
		{Label: "Open", Value: 4},
		{Label: "In progress", Value: 2},
		{Label: "Blocked", Value: 1},
		{Label: "Done", Value: 6},
	}
	fit := string(BarChart(BarChartConfig{Bars: bars, FitHeight: true, ShowLabels: true}))
	// SVG height: top gutter 15 + labels gutter 22 (one 12px line, the
	// 6px baseline clearance, 4px under) + plot where the tallest (6)
	// lands at 96px. dataMax 6 → valueMax niceCeil(6/0.85)=8 → plot =
	// 96*8/6 = 128 → height = 15+128+22 = 165.
	if !strings.Contains(fit, `height="165"`) {
		t.Errorf("FitHeight svg height should hug the bars (want 165):\n%s", fit)
	}
	// The tallest bar rect itself: (6/8)*128 = 96.
	if !strings.Contains(fit, ` height="96"`) {
		t.Errorf("FitHeight tallest bar should be 96px:\n%s", fit)
	}
	// Ratios unchanged: the fixed-height chart's tallest/fixed-plot
	// ratio equals the fitted chart's 96/128.
	if !strings.Contains(fit, `viewBox="0 0 320 165"`) {
		t.Errorf("FitHeight must resize the viewBox with the height:\n%s", fit)
	}
	// A fixed Height still wins over FitHeight (explicit sizing).
	fixed := string(BarChart(BarChartConfig{Bars: bars, FitHeight: true, Height: 200}))
	if !strings.Contains(fixed, `height="200"`) {
		t.Errorf("explicit Height must beat FitHeight:\n%s", fixed)
	}
	// Zero data must not divide by zero.
	zero := string(BarChart(BarChartConfig{Bars: []BarChartBar{{Label: "x", Value: 0}}, FitHeight: true}))
	if !strings.Contains(zero, `height="111"`) { // 15 + 96 + 0 (no labels)
		t.Errorf("all-zero FitHeight should still size sanely (want 111):\n%s", zero)
	}
}

// A baseline grounds the bars even without the full axis.
func TestBarChartAlwaysDrawsBaseline(t *testing.T) {
	t.Parallel()
	h := string(BarChart(BarChartConfig{
		Bars: []BarChartBar{{Label: "A", Value: 3}},
	}))
	if !classTokenPresent(h, "fui-bar-chart__baseline") {
		t.Errorf("baseline line should always render:\n%s", h)
	}
}

// Long category labels must wrap onto multiple <tspan> lines rather than
// truncating mid-word, and the full text stays reachable via <title>.
func TestBarChartLongLabelsWrap(t *testing.T) {
	t.Parallel()
	h := string(BarChart(BarChartConfig{
		Bars: []BarChartBar{
			{Label: "Waiting On The Customer To Reply", Value: 5},
			{Label: "Resolved", Value: 8},
			{Label: "In Progress", Value: 6},
			{Label: "Escalated", Value: 4},
		},
		ShowLabels: true,
		Width:      320,
	}))
	if !strings.Contains(h, "<tspan") {
		t.Errorf("long labels should wrap using <tspan> lines:\n%s", h)
	}
	if !strings.Contains(h, "Waiting On The Customer To Reply") {
		t.Errorf("full label text should survive in <title>:\n%s", h)
	}
	for _, m := range regexp.MustCompile(`(?s)<text[^>]*fui-bar-chart__label[^>]*>(.*?)</text>`).FindAllStringSubmatch(h, -1) {
		if n := strings.Count(m[1], "<tspan"); n > 2 {
			t.Errorf("a category label runs to %d lines, want at most two: %s", n, m[1])
		}
	}
}

// A label line fits its own slot with air on each side. Under the
// pseudo-locale Meridian's "[Çááñçééĺééď]" (13 runes, 84.8px at 12px)
// ran past its 82px slot into its neighbour and off the plot. 6.5px is
// that line's measured width per rune.
func TestBarChartLabelsFitSlot(t *testing.T) {
	t.Parallel()
	labels := []string{"Trialing", "Active", "Past due", "Canceled"}
	// Narrow slots too: 12 and 20 bars leave room for under four runes.
	for _, n := range []int{4, 12, 20} {
		var bars []BarChartBar
		for i := range n {
			bars = append(bars, BarChartBar{Label: i18nui.Pseudo(labels[i%len(labels)]), Value: 3})
		}
		h := string(BarChart(BarChartConfig{Bars: bars, ShowLabels: true, Width: 320}))
		room := (320.0-float64(n-1)*8)/float64(n) + 8 - 4
		for _, m := range regexp.MustCompile(`<tspan[^>]*>([^<]*)</tspan>`).FindAllStringSubmatch(h, -1) {
			if w := float64(utf8.RuneCountInString(stdhtml.UnescapeString(m[1]))) * 6.5; w > room {
				t.Errorf("%d bars: label line %q is about %.0fpx, over the %.0fpx its slot leaves", n, m[1], w, room)
			}
		}
	}
}

// An unrecognized Color (a bare word like "draft") is not a valid CSS
// color. An SVG fill="draft" renders black. It must fall back to the
// theme primary class instead of emitting the bad value verbatim.
func TestBarChartInvalidColorFallsBack(t *testing.T) {
	t.Parallel()
	h := string(BarChart(BarChartConfig{
		Bars: []BarChartBar{{Label: "x", Value: 1, Color: "draft"}},
	}))
	if !classTokenPresent(h, "fui-bar-chart__bar--primary") {
		t.Errorf("unrecognized Color should fall back to primary class:\n%s", h)
	}
	if strings.Contains(h, `fill="draft"`) {
		t.Errorf("unrecognized Color must not be emitted as a raw fill:\n%s", h)
	}
}

// A hex Color is a valid CSS color and passes straight through to fill.
func TestBarChartHexColorPassesThrough(t *testing.T) {
	t.Parallel()
	h := string(BarChart(BarChartConfig{
		Bars: []BarChartBar{{Label: "x", Value: 1, Color: "#ff6b35"}},
	}))
	if !strings.Contains(h, `fill="#ff6b35"`) {
		t.Errorf("hex Color should pass through as fill:\n%s", h)
	}
}

// A var(--…) Color is a valid CSS color and passes straight through.
func TestBarChartVarColorPassesThrough(t *testing.T) {
	t.Parallel()
	h := string(BarChart(BarChartConfig{
		Bars: []BarChartBar{{Label: "x", Value: 1, Color: "var(--color-success)"}},
	}))
	if !strings.Contains(h, `fill="var(--color-success)"`) {
		t.Errorf("var() Color should pass through as fill:\n%s", h)
	}
}

// A registered status variant name resolves to its accent color (token
// shorthand like {colors.primary} → var(--color-primary)) and becomes
// the bar fill.
func TestBarChartStatusVariantColor(t *testing.T) {
	t.Parallel()
	h := string(BarChart(BarChartConfig{
		Bars: []BarChartBar{{Label: "x", Value: 1, Color: string(testBetaStatus)}},
	}))
	if !strings.Contains(h, `fill="var(--color-primary)"`) {
		t.Errorf("registered status variant should resolve to its accent fill:\n%s", h)
	}
}

func TestBarChartExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := BarChart(BarChartConfig{
		Bars:       []BarChartBar{{Label: "x", Value: 1}},
		ExtraAttrs: map[string]string{"data-test": "hook"},
	})
	wantRootHook(t, string(h), "svg root")
}

func TestChartExtraAttrsOnEmptyPlaceholder(t *testing.T) {
	t.Parallel()
	// Zero-data charts render the shared placeholder; a host's test
	// hook must still resolve there (chartEmpty is shared by bar,
	// line, and pie, so one chart covers the branch).
	h := BarChart(BarChartConfig{
		ExtraAttrs: map[string]string{"data-test": "hook", "role": "spoofed"},
	})
	root := string(h)[:strings.Index(string(h), ">")+1]
	if !strings.Contains(root, `data-test="hook"`) {
		t.Errorf("empty placeholder missing data-test:\n%s", root)
	}
	if !strings.Contains(root, `role="img"`) {
		t.Errorf("owned role overridden on placeholder:\n%s", root)
	}
}

// Every bar is drawn inside the chart, however many there are. A 3px
// floor on the bar over a fixed 8px gap ran the bars off the right edge
// (40 bars in the default 320px drew 29), and the lost ones could
// include the tallest, the bar the scale is cut to.
func TestBarChartManyBarsStayInsideThePlot(t *testing.T) {
	rect := regexp.MustCompile(`<rect x="([-0-9.]+)" y="[-0-9.]+" width="([-0-9.]+)"`)
	for _, axis := range []bool{false, true} {
		for _, n := range []int{1, 2, 29, 30, 40, 60, 200, 1000} {
			bars := make([]BarChartBar, n)
			for i := range bars {
				bars[i] = BarChartBar{Label: "b", Value: float64(i + 1)}
			}
			h := string(BarChart(BarChartConfig{Bars: bars, ShowAxis: axis}))
			rects := rect.FindAllStringSubmatch(h, -1)
			if len(rects) != n {
				t.Fatalf("%d bars: found %d rects", n, len(rects))
			}
			prevEnd := 0.0
			for i, m := range rects {
				x, _ := strconv.ParseFloat(m[1], 64)
				w, _ := strconv.ParseFloat(m[2], 64)
				if w <= 0 || x < prevEnd-0.011 || x+w > 320.011 {
					t.Errorf("%d bars (axis %v): bar %d spans %v to %v, outside the 320px chart or over bar %d",
						n, axis, i, x, x+w, i-1)
					break
				}
				prevEnd = x + w
			}
		}
	}
}

// The axis gutter holds the longest tick label. A fixed gutter held
// three characters, so a count in the thousands lost its first digits
// ("1,500" read ".500") off the chart's left edge.
func TestBarChartAxisGutterFitsItsLongestLabel(t *testing.T) {
	t.Parallel()
	label := regexp.MustCompile(`<text x="([0-9.]+)"[^>]*fui-bar-chart__axis-label[^>]*>([^<]+)</text>`)
	for _, peak := range []float64{8, 1300, 2_400_000} {
		h := string(BarChart(BarChartConfig{Bars: []BarChartBar{{Label: "a", Value: peak}, {Label: "b", Value: peak / 2}}, ShowAxis: true, Width: 480}))
		found := label.FindAllStringSubmatch(h, -1)
		if len(found) < 2 {
			t.Fatalf("peak %v: no axis labels in %s", peak, h)
		}
		for _, m := range found {
			// The label ends at x and runs left from there.
			x, err := strconv.ParseFloat(m[1], 64)
			if err != nil {
				t.Fatal(err)
			}
			if need := float64(utf8.RuneCountInString(m[2])) * 7; x < need {
				t.Errorf("peak %v: label %q ends at x=%v and needs %v: it starts off the chart", peak, m[2], x, need)
			}
		}
	}
}

// Every axis label sits inside the drawing. Centred on its gridline, the
// top one reached above y=0 and the bottom one below the height when no
// value labels or category labels made room, and the edge cut both.
func TestBarChartAxisLabelsStayInsideTheDrawing(t *testing.T) {
	t.Parallel()
	label := regexp.MustCompile(`<text x="[0-9.]+" y="(-?[0-9.]+)"[^>]*fui-bar-chart__axis-label`)
	height := regexp.MustCompile(`<svg width="\d+" height="(\d+)"`)
	bars := []BarChartBar{{Label: "a", Value: 96}, {Label: "b", Value: 40}}
	for name, cfg := range map[string]BarChartConfig{
		"values hidden":     {Bars: bars, ShowAxis: true, HideValues: true, Height: 180},
		"values and labels": {Bars: bars, ShowAxis: true, ShowLabels: true, Height: 180},
		"hugging its bars":  {Bars: bars, ShowAxis: true, HideValues: true, FitHeight: true},
		"a short chart":     {Bars: bars, ShowAxis: true, HideValues: true, Height: 40},
	} {
		h := string(BarChart(cfg))
		total, _ := strconv.ParseFloat(height.FindStringSubmatch(h)[1], 64)
		found := label.FindAllStringSubmatch(h, -1)
		if len(found) < 2 {
			t.Fatalf("%s: no axis labels", name)
		}
		for _, m := range found {
			// y is the text's baseline: a 12px line reaches about 9px
			// above it and 3px below.
			y, _ := strconv.ParseFloat(m[1], 64)
			if y-9 < 0 || y+3 > total {
				t.Errorf("%s: a label with its baseline at y=%v leaves a drawing %v high", name, y, total)
			}
		}
	}
}

// Max fixes the top of the scale, so a percentage reads against 100 and
// not against whatever round number is above the tallest bar.
func TestBarChartMaxFixesTheScale(t *testing.T) {
	ticks := func(cfg BarChartConfig) []string {
		cfg.ShowAxis = true
		var out []string
		for _, m := range regexp.MustCompile(`fui-bar-chart__axis-label[^>]*>([^<]+)</text>`).FindAllStringSubmatch(string(BarChart(cfg)), -1) {
			out = append(out, m[1])
		}
		return out
	}
	bars := []BarChartBar{{Label: "a", Value: 96}, {Label: "b", Value: 40}}
	if got := ticks(BarChartConfig{Bars: bars}); !slices.Contains(got, "150") {
		t.Fatalf("with no Max the scale rounds up from the data: %v", got)
	}
	if got := ticks(BarChartConfig{Bars: bars, Max: 100}); !slices.Contains(got, "100") || slices.Contains(got, "150") {
		t.Fatalf("Max 100: ticks %v", got)
	}
	// A bar past Max grows the scale; a Max that is no number is none.
	top := 0.0
	for _, tick := range ticks(BarChartConfig{Bars: bars, Max: 50}) {
		if v, err := strconv.ParseFloat(tick, 64); err == nil && v > top {
			top = v
		}
	}
	if top < 96 {
		t.Fatalf("a bar of 96 with Max 50: the scale tops out at %v, under the bar", top)
	}
	for _, bad := range []float64{-5, math.NaN(), math.Inf(1)} {
		if got := ticks(BarChartConfig{Bars: bars, Max: bad}); !slices.Contains(got, "150") {
			t.Fatalf("Max %v changed the scale: %v", bad, got)
		}
	}
	// The tallest bar of a fixed scale is drawn against it: 50 of 100
	// is half the plot, not most of it.
	rect := regexp.MustCompile(`<rect[^>]*height="([0-9.]+)"[^>]*fui-bar-chart__bar`)
	hOf := func(cfg BarChartConfig) float64 {
		m := rect.FindStringSubmatch(string(BarChart(cfg)))
		if m == nil {
			t.Fatalf("no bar in %s", BarChart(cfg))
		}
		v, _ := strconv.ParseFloat(m[1], 64)
		return v
	}
	half := []BarChartBar{{Label: "a", Value: 50}}
	free, fixed := hOf(BarChartConfig{Bars: half, HideValues: true, Height: 200}), hOf(BarChartConfig{Bars: half, HideValues: true, Height: 200, Max: 100})
	if fixed < 95 || fixed > 105 || free <= fixed {
		t.Fatalf("a bar of 50: %v high against a free scale, %v against Max 100 in a 200px chart", free, fixed)
	}
}
