package headless

import (
	"context"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	xhtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// NumberInput parts.
const (
	PartNumberDecrement Part = "number-decrement"
	PartNumberIncrement Part = "number-increment"
)

// NumberInputProps configures a number field with explicit −/+ buttons.
type NumberInputProps struct {
	// Name is the form-field name. Required.
	Name string
	// Label names the control and both buttons. Required.
	Label string
	// Value is the initial value as text, rendered as given.
	Value string
	// Min and Max bound the value; nil is unbounded, Min above Max is refused.
	Min *int
	Max *int
	// Step is the stepper granularity. Default 1; positive only.
	Step     int
	Required bool
	// Disabled also disables the buttons.
	Disabled bool
	// Help and Error describe the input, the error first.
	Help  string
	Error string

	ID         string
	ExtraAttrs html.Attrs

	Parts   Parts
	Strings *Strings

	// Ctx scopes the id derived from Name when ID is empty.
	Ctx context.Context
}

// NumberInput renders the number field between its steppers.
func NumberInput(p NumberInputProps, s Classes) render.HTML {
	ensureControlsBehavior()
	requireNonEmpty("NumberInput", "Name", p.Name, "a control with no name submits nothing")
	requireTrimmed("NumberInput", "Label", p.Label, "the control and both buttons are named from it")
	step := resolveStep("NumberInput", p.Step)
	if p.Min != nil && p.Max != nil {
		checkIntRange("NumberInput", "Min", "Max", *p.Min, *p.Max, "an empty range is a configuration error, not a field")
	}
	id, value := instanceID(p.Ctx, p.ID, p.Name, "-hint", "-error"), scrubControlBytes(p.Value)
	w, b := p.Strings.readOnly(), p.Parts.Box(s)
	describedBy, hintID, errID := Describe(id, p.Help, p.Error)

	input := putKV(html.Attrs{"type": "number", "step": strconv.Itoa(step)}, "value", value)
	if p.Min != nil {
		input["min"] = strconv.Itoa(*p.Min)
		if *p.Min >= 0 {
			input["inputmode"] = "numeric"
		}
	}
	if p.Max != nil {
		input["max"] = strconv.Itoa(*p.Max)
	}
	applyControlAttrs(input, p.Name, id, describedBy, p.Required, p.Disabled, p.Error != "")

	stepper := func(part Part, hook, label, glyph string) render.HTML {
		a := Flag(html.Attrs{"type": "button", hook: "", "aria-label": label, "data-hui-number-input-for": id}, "disabled", p.Disabled)
		return b.El("button", part, a, render.Text(glyph))
	}
	own := putKV(Safe(p.ExtraAttrs, "role", "aria-label", "type", "name", "step",
		"value", "min", "max", "disabled", "required", "aria-invalid", "aria-describedby"),
		"role", "group", "aria-label", p.Label)
	return b.El("div", PartRoot, own,
		fieldLabelEl(b, id, p.Label),
		fieldHintEl(b, hintID, p.Help),
		b.El("div", PartFieldRow, Internal(nil),
			stepper(PartNumberDecrement, "data-hui-number-input-decrement", w.fill(w.NumberDecrement, "label", p.Label), "−"),
			b.El("input", PartControl, input),
			stepper(PartNumberIncrement, "data-hui-number-input-increment", w.fill(w.NumberIncrement, "label", p.Label), "+"),
		),
		fieldErrorEl(b, errID, p.Error),
	)
}

func resolveStep(component string, step int) int {
	if step == 0 {
		return 1
	}
	checkPositive(component, "Step", step, "")
	return step
}

func resolveSliderRange(component string, minVal, maxVal, step int) (lo, hi, st int) {
	lo, hi = minVal, maxVal
	if lo == 0 && hi == 0 {
		hi = 100
	}
	if lo >= hi {
		panic("headless: " + component + " Min " + strconv.Itoa(lo) + " must be below Max " + strconv.Itoa(hi))
	}
	return lo, hi, resolveStep(component, step)
}

func clampInt(v, lo, hi int) int {
	return min(max(v, lo), hi)
}

// Slider parts.
const (
	PartSliderOutput Part = "slider-output"
	PartSliderEdges  Part = "slider-edges"
	PartSliderEdge   Part = "slider-edge"
)

// SliderProps configures a labelled range control.
type SliderProps struct {
	// Name is the form-field name. Required.
	Name string
	// Label is the visible label. Required.
	Label string
	// Min and Max bound the range; both zero means 0..100, Min not below Max is refused.
	Min int
	Max int
	// Step is the granularity. Default 1; positive only.
	Step int
	// Value is the initial value, clamped into Min..Max.
	Value int
	// ShowValue renders a live output beside the label, and speaks the
	// same words on the thumb as aria-valuetext.
	ShowValue bool
	// ShowEdgeLabels renders Min and Max under the track.
	ShowEdgeLabels bool
	Disabled       bool

	ID         string
	ExtraAttrs html.Attrs

	Parts   Parts
	Strings *Strings

	// Ctx scopes the id derived from Name when ID is empty.
	Ctx context.Context
}

// Slider renders the labelled range control.
func Slider(p SliderProps, s Classes) render.HTML {
	ensureControlsBehavior()
	requireNonEmpty("Slider", "Name", p.Name, "a control with no name submits nothing")
	requireTrimmed("Slider", "Label", p.Label, "the control is named by it")
	minV, maxV, step := resolveSliderRange("Slider", p.Min, p.Max, p.Step)
	value := clampInt(p.Value, minV, maxV)
	id, w, b := instanceID(p.Ctx, p.ID, p.Name), p.Strings.readOnly(), p.Parts.Box(s)

	input := Flag(html.Attrs{
		"type": "range", "name": p.Name, "id": id,
		"min": strconv.Itoa(minV), "max": strconv.Itoa(maxV), "step": strconv.Itoa(step), "value": strconv.Itoa(value),
	}, "disabled", p.Disabled)
	var output render.HTML
	if p.ShowValue {
		// The output's words, spoken: headless-controls keeps both live,
		// and it loads only for a slider with an output, so a bare
		// slider speaks its native value instead of a stale text.
		input["aria-valuetext"] = w.Number(value)
		output = b.El("output", PartSliderOutput, Internal(html.Attrs{"for": id, "data-hui-slider-output": ""}), render.Text(w.Number(value)))
	}
	var edges render.HTML
	if p.ShowEdgeLabels {
		edges = b.El("div", PartSliderEdges, Internal(nil),
			b.El("span", PartSliderEdge, nil, render.Text(w.Number(minV))),
			b.El("span", PartSliderEdge, nil, render.Text(w.Number(maxV))),
		)
	}
	own := Mark(Safe(p.ExtraAttrs, "role", "aria-label", "type", "name", "min", "max", "step", "value", "disabled"), "data-hui-slider")
	if p.Disabled {
		own["data-state"] = "disabled"
	}
	return b.El("div", PartRoot, own, fieldLabelEl(b, id, p.Label), output, b.El("input", PartControl, Internal(input)), edges)
}

// RangeSlider parts.
const (
	PartRangeLow    Part = "range-low"
	PartRangeHigh   Part = "range-high"
	PartRangeOutput Part = "range-output"
	PartRangeTrack  Part = "range-track"
)

// RangeSliderProps configures the two-thumb range pair.
type RangeSliderProps struct {
	// Name is the base form-field name; the thumbs submit as Name-min and Name-max.
	Name string
	// Label names the group and both thumbs. Required.
	Label string
	// Min, Max, Step as for Slider.
	Min  int
	Max  int
	Step int
	// ValueLow and ValueHigh are the thumbs' values; nil sits on Min or Max.
	ValueLow  *int
	ValueHigh *int
	// ShowValue renders the pair's output sentence (Strings.RangeValue).
	ShowValue bool
	Disabled  bool

	ID         string
	ExtraAttrs html.Attrs

	Parts   Parts
	Strings *Strings

	// Ctx scopes the id derived from Name when ID is empty.
	Ctx context.Context
}

func resolveRangePair(loPtr, hiPtr *int, minV, maxV int) (lo, hi int) {
	lo, hi = minV, maxV
	if loPtr != nil {
		lo = clampInt(*loPtr, minV, maxV)
	}
	if hiPtr != nil {
		hi = clampInt(*hiPtr, minV, maxV)
	}
	if lo > hi {
		lo, hi = hi, lo
	}
	return lo, hi
}

// RangeSlider renders the two-thumb range pair.
func RangeSlider(p RangeSliderProps, s Classes) render.HTML {
	ensureControlsBehavior()
	requireNonEmpty("RangeSlider", "Name", p.Name, "a control with no name submits nothing")
	requireTrimmed("RangeSlider", "Label", p.Label, "the group and both thumbs are named from it")
	minV, maxV, step := resolveSliderRange("RangeSlider", p.Min, p.Max, p.Step)
	lo, hi := resolveRangePair(p.ValueLow, p.ValueHigh, minV, maxV)
	id, w, b := instanceID(p.Ctx, p.ID, p.Name, "-min", "-max"), p.Strings.readOnly(), p.Parts.Box(s)

	thumb := func(part Part, suffix, hook, name string, val int) render.HTML {
		a := Flag(html.Attrs{
			"type": "range", "name": p.Name + "-" + suffix, "id": id + "-" + suffix,
			"min": strconv.Itoa(minV), "max": strconv.Itoa(maxV), "step": strconv.Itoa(step),
			"value": strconv.Itoa(val), "aria-label": name, hook: "",
		}, "disabled", p.Disabled)
		return b.El("input", part, a)
	}
	var output render.HTML
	if p.ShowValue {
		output = b.El("output", PartRangeOutput, Internal(html.Attrs{
			"for": id + "-min " + id + "-max", "data-hui-range-slider-output": w.RangeValue,
		}), render.Text(w.fill(w.RangeValue, "low", lo, "high", hi)))
	}
	own := Mark(putKV(rootAttrs(p.ExtraAttrs, p.ID, "role", "aria-label", "type", "name",
		"min", "max", "step", "value", "disabled"), "role", "group", "aria-label", p.Label), "data-hui-range-slider")
	if p.Disabled {
		own["data-state"] = "disabled"
	}
	return b.El("div", PartRoot, own,
		b.El("span", PartLabel, Internal(nil), render.Text(p.Label)),
		output,
		b.El("div", PartRangeTrack, Internal(nil),
			thumb(PartRangeLow, "min", "data-hui-range-slider-low", w.fill(w.RangeLow, "label", p.Label), lo),
			thumb(PartRangeHigh, "max", "data-hui-range-slider-high", w.fill(w.RangeHigh, "label", p.Label), hi),
		),
	)
}

// ValidateRepeatedIcon panics if icon markup contains any HTML/SVG id
// attribute, because rating icons repeat once per slot (and twice in a
// partial display slot), which would produce duplicate DOM IDs.
func ValidateRepeatedIcon(component string, icon render.HTML) {
	if icon == "" {
		return
	}
	nodes, err := xhtml.ParseFragment(strings.NewReader(string(icon)), &xhtml.Node{
		Type: xhtml.ElementNode, DataAtom: atom.Div, Data: "div",
	})
	if err != nil {
		return
	}
	for _, n := range nodes {
		if nodeHasIDAttr(n) {
			panic(component + " Icon must not contain id attributes (the icon repeats per slot)")
		}
	}
}

func nodeHasIDAttr(n *xhtml.Node) bool {
	if n.Type == xhtml.ElementNode {
		for _, a := range n.Attr {
			if a.Key == "id" {
				return true
			}
		}
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if nodeHasIDAttr(c) {
			return true
		}
	}
	return false
}

// Rating parts.
const (
	PartOptionChoice Part = "option-choice"
)

// RatingProps configures a rating as a radio group.
type RatingProps struct {
	// Name is the form-field name the chosen value 1..Max submits under. Required.
	Name string
	// Label names the group. Required.
	Label string
	// Max is the ceiling. Default 5; below 1 is refused.
	Max int
	// Value is the current choice, 0 (none) to Max.
	Value int
	// Icon is the glyph in every choice; the default is a star.
	// Because Icon repeats once per choice, custom SVGs must not contain
	// id attributes.
	Icon     render.HTML
	Disabled bool

	ID         string
	ExtraAttrs html.Attrs

	Parts   Parts
	Strings *Strings

	// Ctx scopes the choice ids (<ID or Name>-1..-Max).
	Ctx context.Context
}

// Rating renders the rating as a radio group, choices in order 1..Max.
func Rating(p RatingProps, s Classes) render.HTML {
	requireNonEmpty("Rating", "Name", p.Name, "a control with no name submits nothing")
	requireNonEmpty("Rating", "Label", p.Label, "the group is named by it")
	if !ownedSlot(p.Icon) {
		ValidateRepeatedIcon("headless: Rating", p.Icon)
	}
	maxV := p.Max
	if maxV == 0 {
		maxV = 5
	}
	if maxV < 1 {
		panic("headless: Rating Max " + strconv.Itoa(maxV) + " is below 1 — a rating with no choices is decoration")
	}
	value := clampInt(p.Value, 0, maxV)
	w, b, glyph := p.Strings.readOnly(), p.Parts.Box(s), orDefaultHTML(p.Icon, render.Text("★"))

	own := putKV(rootAttrs(p.ExtraAttrs, p.ID, "role", "aria-label"), "role", "radiogroup", "aria-label", p.Label)
	family := make([]string, maxV)
	for i := range family {
		family[i] = "-" + strconv.Itoa(i+1)
	}
	base := instanceID(p.Ctx, p.ID, p.Name, family...)
	items := make([]render.HTML, 0, maxV*2)
	for i := 1; i <= maxV; i++ {
		idV := base + "-" + strconv.Itoa(i)
		radio := Flag(Flag(html.Attrs{
			"type": "radio", "name": p.Name, "id": idV, "value": strconv.Itoa(i),
			"aria-label": w.fill(w.RatingChoice, "n", i, "max", maxV),
		}, "checked", value == i), "disabled", p.Disabled)
		label := internalIf(p.Icon == "" || ownedSlot(p.Icon), html.Attrs{"for": idV})
		items = append(items,
			b.El("input", PartControl, Internal(radio)),
			b.El("label", PartOptionChoice, label, b.El("span", PartIcon, kv("aria-hidden", "true"), glyph)),
		)
	}
	return b.El("fieldset", PartRoot, own, items...)
}

func registerSpec_controls_1() {
	one, five, ten := 1, 5, 10
	registerBuiltin(Spec{
		Name: "NumberInput", Anatomy: []Part{PartRoot, PartLabel, PartFieldRow, PartControl, PartNumberDecrement, PartNumberIncrement, PartHint, PartError},
		Hooks: []string{"data-hui-number-input-decrement", "data-hui-number-input-increment", "data-hui-number-input-for"},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return NumberInput(NumberInputProps{Name: "port", Label: "Port", Parts: parts}, s)
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("unbounded, with help", "a real, named number input works with no script at all, and the rule it obeys rides its description — the buttons are enhancement only",
					NumberInput(NumberInputProps{Name: "port", Label: "Port", Value: "8080", Help: "1024 to 65535"}, s)),
				specCase("bounded at both edges", "the bounds are on the input (the browser enforces them for typing) and the buttons' names say which field they step — the hook the module resolves the input by rides each button",
					NumberInput(NumberInputProps{Name: "replicas", Label: "Replicas", Value: "3", Min: &one, Max: &ten}, s)),
				specCase("disabled with an error", "disabled takes the buttons out with the input, and the violation is read before the rule because the correction arrives before the reminder",
					NumberInput(NumberInputProps{Name: "quota", Label: "Quota", Value: "2", Min: &one, Max: &ten, Disabled: true, Error: "Below the minimum"}, s)),
			}
		},
	})
	registerBuiltin(Spec{
		Name: "Slider", Anatomy: []Part{PartRoot, PartLabel, PartControl, PartSliderOutput, PartSliderEdges, PartSliderEdge},
		Hooks: []string{"data-hui-slider", "data-hui-slider-output"},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return Slider(SliderProps{Name: "cpu", Label: "CPU share", Parts: parts}, s)
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("with a live output", "the output is a real form output associated with the input, its SSR text is the true value, and the hook it carries is how the module keeps it in step while the thumb moves",
					Slider(SliderProps{Name: "cpu", Label: "CPU share", Value: 40, ShowValue: true, ShowEdgeLabels: true}, s)),
				specCase("bare, no output", "a slider with no output renders no hook at all — markup carried for no one is the defect the hooks gate exists to catch",
					Slider(SliderProps{Name: "mem", Label: "Memory"}, s)),
				specCase("bounded custom step", "a step the value lands on: the browser, the server and the module all read the same three attributes, and a value between steps renders as given — data, not a broken prop",
					Slider(SliderProps{Name: "batch", Label: "Batch size", Min: 10, Max: 100, Step: 10, Value: 50, ShowValue: true}, s)),
			}
		},
	})
	registerBuiltin(Spec{
		Name: "RangeSlider", Anatomy: []Part{PartRoot, PartLabel, PartRangeOutput, PartRangeTrack, PartRangeLow, PartRangeHigh},
		Hooks: []string{"data-hui-range-slider", "data-hui-range-slider-low", "data-hui-range-slider-high", "data-hui-range-slider-output"},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return RangeSlider(RangeSliderProps{Name: "price", Label: "Price", Parts: parts}, s)
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("a full default pair", "two named range inputs the form submits as -min and -max, each thumb named (Minimum/Maximum) because two anonymous thumbs in one group tell a screen reader user nothing",
					RangeSlider(RangeSliderProps{Name: "price", Label: "Price", ShowValue: true}, s)),
				specCase("a narrowed pair", "the output sentence travels with the output (the module re-formats through it, so a translated page says its own words live) and a crossed pair renders ordered — the same repair the module makes of a drag",
					RangeSlider(RangeSliderProps{Name: "age", Label: "Age", Min: 18, Max: 65, Step: 1, ValueLow: new(25), ValueHigh: new(40), ShowValue: true}, s)),
				specCase("equal values", "low equal to high is a real pair — a single-point range, rendered as given rather than repaired",
					RangeSlider(RangeSliderProps{Name: "window", Label: "Window", ValueLow: &five, ValueHigh: &five}, s)),
				specCase("a pair set to zero", "nil is the unset pair, so a set value is honoured even when it is zero — a posted 0 to 0 renders as posted instead of widening back to the whole range",
					RangeSlider(RangeSliderProps{Name: "delay", Label: "Delay", ValueLow: new(0), ValueHigh: new(0), ShowValue: true}, s)),
			}
		},
	})
	registerBuiltin(Spec{
		Name: "Rating", Anatomy: []Part{PartRoot, PartControl, PartOptionChoice, PartIcon},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return Rating(RatingProps{Name: "score", Label: "Score", Parts: parts}, s)
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("no selection", "zero is a real value — no rating chosen — and the radios still submit nothing rather than a pretend zero",
					Rating(RatingProps{Name: "score", Label: "Score"}, s)),
				specCase("a middle choice", "each radio says its own name (\"3 out of 5\") and the checked one is the group's value the form POSTs — the whole contract, with no module at all",
					Rating(RatingProps{Name: "score", Label: "Score", Value: 3}, s)),
				specCase("a caller's glyph, disabled", "the glyph is presentation, hidden from assistive technology and swappable, and disabled takes the group out without unravelling the names",
					Rating(RatingProps{Name: "heat", Label: "Heat", Value: 2, Disabled: true, Icon: render.HTML(`<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M12 2z"/></svg>`)}, s)),
			}
		},
	})
}
