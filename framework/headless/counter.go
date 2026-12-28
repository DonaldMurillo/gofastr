package headless

import (
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// Counter parts.
const (
	PartCounterDecrement Part = "counter-decrement"
	PartCounterValue     Part = "counter-value"
	PartCounterIncrement Part = "counter-increment"
)

// CounterProps configures a counter whose value lives in a client signal.
type CounterProps struct {
	// Signal is the client signal the count lives in. Required.
	Signal string
	// Name renders the value as a named number input the form submits.
	Name string
	// Value is the first value, rendered as text and, unless Seeded, handed to the signal on arrival.
	Value int
	// Seeded reports that the page seeds Signal itself, so the counter hands the runtime no value.
	Seeded bool
	// Step is the increment size. Default 1; must be positive.
	Step int
	// Label names the group; blank takes Strings.CounterLabel.
	Label string
	// AnimateFrom is the value the count animates from on arrival; nil means no animation.
	AnimateFrom *int
	// DurationMS bounds the animation; zero takes the module's default and negative is refused.
	DurationMS int
	// Display renders the value alone, a figure with no step buttons, group role or live region.
	Display bool

	ID         string
	ExtraAttrs html.Attrs

	Parts   Parts
	Strings *Strings
}

// Counter renders the value between its two buttons.
func Counter(p CounterProps, s Classes) render.HTML {
	ensureControlsBehavior()
	step := validateCounterProps(p)
	w, b := p.Strings.readOnly(), p.Parts.Box(s)
	label := p.Label
	if strings.TrimSpace(label) == "" {
		label = w.CounterLabel
	}
	own := rootAttrs(p.ExtraAttrs, p.ID, "role", "aria-label")
	if !p.Display {
		putKV(own, "role", "group", "aria-label", label)
		if !p.Seeded && jsSafeInt(p.Value) {
			own["data-hui-counter-value"] = strconv.Itoa(p.Value)
		}
	}
	if p.AnimateFrom != nil && jsSafeInt(p.Value) && jsSafeInt(*p.AnimateFrom) {
		Mark(putKV(own, "data-hui-counter-from", strconv.Itoa(*p.AnimateFrom), "data-hui-counter-to", strconv.Itoa(p.Value)), "data-hui-counter-animate")
		if p.DurationMS > 0 {
			own["data-hui-counter-ms"] = strconv.Itoa(p.DurationMS)
		}
	}
	value := counterValueEl(b, w, p, step, label)
	if p.Display {
		return b.El("div", PartRoot, own, value)
	}
	plusVal := p.Signal
	if step != 1 {
		plusVal = p.Signal + ":" + strconv.Itoa(step)
	}
	return b.El("div", PartRoot, own,
		b.El("button", PartCounterDecrement, internalKV("type", "button", "aria-label", w.CounterDecrement, "data-cui-signal-inc", p.Signal+":"+strconv.Itoa(-step)), render.Text("−")),
		value,
		b.El("button", PartCounterIncrement, internalKV("type", "button", "aria-label", w.CounterIncrement, "data-cui-signal-inc", plusVal), render.Text("+")),
	)
}

func validateCounterProps(p CounterProps) int {
	requireNonEmpty("Counter", "Signal", p.Signal, "the buttons change a value the page holds; without the signal they change nothing")
	checkSignalName(p.Signal)
	step := resolveStep("Counter", p.Step)
	checkNonNegative("Counter", "DurationMS", p.DurationMS, "a countdown is not an animation duration")
	if p.Display && p.Name != "" {
		panic("headless: Counter Display with Name " + strconv.Quote(p.Name) + " — a display figure is not a form field; drop Name, or Display for a control")
	}
	return step
}

func counterValueEl(b Box, w *Strings, p CounterProps, step int, label string) render.HTML {
	if p.Name != "" {
		return b.El("input", PartCounterValue, Internal(Merge(kv(
			"type", "number", "name", p.Name, "step", strconv.Itoa(step), "value", strconv.Itoa(p.Value), "aria-label", label,
		), Bind{Signal: p.Signal, Mode: "attr", Attr: "value"}.attrs())))
	}
	live := kv("data-cui-signal", p.Signal, "data-cui-signal-mode", "number")
	if !p.Display {
		live["aria-live"] = "polite"
	}
	return b.El("span", PartCounterValue, Internal(live), render.Text(w.Number(p.Value)))
}

func registerSpec_counter_1() {
	registerBuiltin(Spec{
		Name: "Counter", Anatomy: []Part{PartRoot, PartCounterDecrement, PartCounterValue, PartCounterIncrement},
		Hooks: []string{"data-hui-counter-value", "data-hui-counter-animate", "data-hui-counter-from", "data-hui-counter-to", "data-hui-counter-ms"},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return Counter(CounterProps{Signal: "qty", Label: "Quantity", Parts: parts}, s)
		},
		Cases: func(k Kit) []Case {
			s, zero := k.Classes, 0
			return []Case{
				specCase("a signal counter", "the value is on the page before any script runs and the buttons speak the kernel's increment contract — the counter works with no module of this package loaded at all",
					Counter(CounterProps{Signal: "qty", Label: "Quantity", Value: 2}, s)),
				specCase("animated", "the final value is the SSR text, so a reader without script sees the true count while the animation is only presentation, and reduced motion keeps the number",
					Counter(CounterProps{Signal: "deployed", Label: "Deployed", Value: 4820, AnimateFrom: &zero, DurationMS: 600}, s)),
				specCase("display only", "a figure that animates in is read, not operated: no step buttons, no group role, and no live region to read out each frame of the tick-up; the page around it names the number",
					Counter(CounterProps{Signal: "signups", Value: 12483, AnimateFrom: &zero, Display: true}, s)),
				specCase("the unlabelled group names itself", "a counter with no label of its own still names its group — the default word is the one Strings carries, so a translated page says it in the reader's language",
					Counter(CounterProps{Signal: "hits", Value: 7}, s)),
				specCase("named, for a form", "a named number input submits without script, and the signal writes its value attribute so the display and the submitted field are one number",
					Counter(CounterProps{Signal: "seats", Label: "Seats", Name: "seats", Value: 4}, s)),
			}
		},
	})
}

func jsSafeInt(n int) bool {
	const max = 1<<53 - 1
	return int64(n) >= -max && int64(n) <= max // int64: a 32-bit int cannot hold max
}
