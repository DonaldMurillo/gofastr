package headless

import (
	"strconv"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

const (
	PartResizableBar       Part = "resizable-bar"
	PartResizablePreset    Part = "resizable-preset"
	PartResizableSize      Part = "resizable-size"
	PartResizableStage     Part = "resizable-stage"
	PartResizablePane      Part = "resizable-pane"
	PartResizableSecondary Part = "resizable-secondary"
	PartResizableHandle    Part = "resizable-handle"
)

// ResizablePreset is one quick-size button in a Resizable bar (Width 0 resets to full).
type ResizablePreset struct {
	Label string
	Width int
}

// ResizableProps configures an interactive resizable container (horizontal/vertical, single/split).
type ResizableProps struct {
	ID            string
	Axis          string
	Label         string
	Min           int
	MinSecondary  int
	Max           int
	Initial       int
	Step          int
	Secondary     render.HTML
	HandleContent render.HTML
	Presets       []ResizablePreset
	ShowSize      bool
	// PersistKey stores the dragged size in localStorage under a namespaced
	// key and restores it on load, clamped to the current bounds.
	PersistKey string

	ExtraAttrs html.Attrs
	Parts      Parts
	Strings    *Strings
}

const (
	defaultResizableMinHorizontal = 240
	defaultResizableMinSplit      = 140
	defaultResizableMinVertical   = 120
	defaultResizableStep          = 24
)

func requireResizableNonNeg(what string, n int) {
	if n < 0 {
		panic("headless: Resizable " + what + " must be non-negative")
	}
}

func validateResizableBounds(p ResizableProps) (axis string, minSize, step int) {
	axis = p.Axis
	switch axis {
	case "", "horizontal":
		axis = "horizontal"
	case "vertical":
	default:
		panic("headless: Resizable unknown Axis " + axis + ` — use "" / "horizontal" or "vertical"`)
	}
	requireResizableNonNeg("Min", p.Min)
	requireResizableNonNeg("MinSecondary", p.MinSecondary)
	requireResizableNonNeg("Max", p.Max)
	minSize = resizableMinSize(axis, p.Min, p.Secondary != "")
	validateResizableInitial(p, minSize)
	requireResizableNonNeg("Step", p.Step)
	step = p.Step
	if step == 0 {
		step = defaultResizableStep
	}
	for _, pr := range p.Presets {
		requireResizableNonNeg("preset Width", pr.Width)
	}
	return axis, minSize, step
}

func resizableMinSize(axis string, minVal int, split bool) int {
	if minVal != 0 {
		return minVal
	}
	if axis == "vertical" {
		return defaultResizableMinVertical
	}
	if split {
		return defaultResizableMinSplit
	}
	return defaultResizableMinHorizontal
}

func validateResizableInitial(p ResizableProps, minSize int) {
	if p.Max > 0 && minSize > p.Max {
		panic("headless: Resizable Min (" + strconv.Itoa(minSize) + ") must not exceed Max (" + strconv.Itoa(p.Max) + ")")
	}
	requireResizableNonNeg("Initial", p.Initial)
	if p.Initial > 0 && p.Initial < minSize {
		panic("headless: Resizable Initial (" + strconv.Itoa(p.Initial) + ") must not be below Min (" + strconv.Itoa(minSize) + ")")
	}
	if p.Initial > 0 && p.Max > 0 && p.Initial > p.Max {
		panic("headless: Resizable Initial (" + strconv.Itoa(p.Initial) + ") must not exceed Max (" + strconv.Itoa(p.Max) + ")")
	}
}

func resizableBar(b Box, p ResizableProps, w *Strings) render.HTML {
	if len(p.Presets) == 0 && !p.ShowSize {
		return ""
	}
	var barKids []render.HTML
	for _, pr := range p.Presets {
		pressed := (p.Initial == 0 && pr.Width == 0) || (p.Initial > 0 && pr.Width == p.Initial)
		barKids = append(barKids, b.El("button", PartResizablePreset, internalKV(
			"type", "button", "aria-pressed", strconv.FormatBool(pressed),
			"data-hui-resizable-preset", strconv.Itoa(pr.Width),
		), render.Text(resizablePresetLabel(pr, w))))
	}
	if p.ShowSize {
		initText := w.ResizableFull
		if p.Initial > 0 {
			initText = strconv.Itoa(p.Initial) + "px"
		}
		barKids = append(barKids, b.El("span", PartResizableSize, Internal(Mark(nil, "data-hui-resizable-size")), render.Text(initText)))
	}
	return b.El("div", PartResizableBar, Internal(nil), barKids...)
}

func resizablePresetLabel(pr ResizablePreset, w *Strings) string {
	if pr.Label != "" {
		return pr.Label
	}
	if pr.Width == 0 {
		return w.ResizableFull
	}
	return strconv.Itoa(pr.Width) + "px"
}

func resizableHandle(b Box, p ResizableProps, axis string, minSize int, w *Strings) (render.HTML, bool) {
	// Per ARIA separator: a vertical bar separating left/right panes has
	// aria-orientation="vertical"; a horizontal bar separating top/bottom has
	// aria-orientation="horizontal".
	orient, defaultLabel := "vertical", w.ResizableHandle
	if axis == "vertical" {
		orient, defaultLabel = "horizontal", w.ResizableHeightHandle
	}
	handleOwn := allOwn(p.HandleContent)
	handleAttrs := internalIf(handleOwn, Mark(kv(
		"role", "separator", "aria-orientation", orient, "tabindex", "0",
		"aria-label", orDefault(p.Label, defaultLabel), "aria-valuemin", strconv.Itoa(minSize),
	), "data-hui-resizable-handle"))
	if p.Max > 0 {
		handleAttrs["aria-valuemax"] = strconv.Itoa(p.Max)
	}
	if p.Initial > 0 {
		putKV(handleAttrs, "aria-valuenow", strconv.Itoa(p.Initial), "aria-valuetext", strconv.Itoa(p.Initial)+"px")
	}
	var handleKids []render.HTML
	if p.HandleContent != "" {
		handleKids = append(handleKids, p.HandleContent)
	}
	return b.El("div", PartResizableHandle, handleAttrs, handleKids...), handleOwn
}

func Resizable(p ResizableProps, s Classes, children ...render.HTML) render.HTML {
	ensureResizableBehavior()
	axis, minSize, step := validateResizableBounds(p)
	split := p.Secondary != ""
	w := p.Strings.readOnly()
	b := p.Parts.Box(s)

	root := Mark(putKV(rootAttrs(p.ExtraAttrs, p.ID, "id"),
		"data-hui-resizable-axis", axis, "data-hui-resizable-min", strconv.Itoa(minSize), "data-hui-resizable-step", strconv.Itoa(step),
	), "data-hui-resizable")
	if split {
		Mark(root, "data-hui-resizable-split")
		minSec := p.MinSecondary
		if minSec == 0 {
			minSec = minSize
		}
		root["data-hui-resizable-min-secondary"] = strconv.Itoa(minSec)
	}
	if p.Max > 0 {
		root["data-hui-resizable-max"] = strconv.Itoa(p.Max)
	}
	if p.Initial > 0 {
		root["data-hui-resizable-initial"] = strconv.Itoa(p.Initial)
	}
	if p.PersistKey != "" {
		checkStorageKey("Resizable", p.PersistKey)
		root["data-hui-resizable-persist"] = p.PersistKey
	}

	var kids []render.HTML
	if bar := resizableBar(b, p, w); bar != "" {
		kids = append(kids, bar)
	}
	paneOwn := allOwn(children...)
	pane := b.El("div", PartResizablePane, internalIf(paneOwn, Mark(nil, "data-hui-resizable-pane")), children...)
	handle, handleOwn := resizableHandle(b, p, axis, minSize, w)

	stageKids := []render.HTML{pane, handle}
	secOwn := true
	if split {
		secOwn = allOwn(p.Secondary)
		stageKids = append(stageKids, b.El("div", PartResizableSecondary, internalIf(secOwn, Mark(nil, "data-hui-resizable-secondary")), p.Secondary))
	}
	kids = append(kids, b.El("div", PartResizableStage, internalIf(paneOwn && handleOwn && secOwn, nil), stageKids...))
	return b.El("div", PartRoot, root, kids...)
}

func registerSpec_resizable_1() {
	registerBuiltin(Spec{
		Name: "Resizable",
		Anatomy: []Part{
			PartRoot, PartResizableBar, PartResizablePreset, PartResizableSize,
			PartResizableStage, PartResizablePane, PartResizableHandle, PartResizableSecondary,
		},
		Hooks: []string{
			"data-hui-resizable", "data-hui-resizable-axis", "data-hui-resizable-split",
			"data-hui-resizable-min", "data-hui-resizable-min-secondary", "data-hui-resizable-max",
			"data-hui-resizable-initial", "data-hui-resizable-step", "data-hui-resizable-persist", "data-hui-resizable-preset",
			"data-hui-resizable-size", "data-hui-resizable-pane", "data-hui-resizable-secondary",
			"data-hui-resizable-handle",
		},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return Resizable(ResizableProps{
				Min: 240, Max: 800, Initial: 480, ShowSize: true,
				Secondary: render.HTML("<p>Secondary.</p>"), HandleContent: render.Text("⋮"),
				Presets: []ResizablePreset{{Label: "Phone", Width: 360}, {Width: 0}}, Parts: parts,
			}, s, render.HTML("<p>Primary.</p>"))
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("drag handle with width presets and readout",
					"the pane starts at full width in SSR and adjusts through --hui-resizable-size when dragged, keyboard-stepped on the role=separator handle, or switched with preset buttons",
					Resizable(ResizableProps{Min: 240, Max: 960, Initial: 480, Step: 32, ShowSize: true, Presets: []ResizablePreset{{Label: "360px", Width: 360}, {Label: "540px", Width: 540}, {Width: 0}}}, s, render.HTML("<p>Resizable body.</p>"))),
				specCase("vertical up-and-down resize",
					"Axis vertical switches the separator to aria-orientation=horizontal and binds vertical drag plus ArrowUp/ArrowDown stepping",
					Resizable(ResizableProps{Axis: "vertical", Min: 120, Initial: 220, ShowSize: true}, s, render.HTML("<p>Vertical resizable body.</p>"))),
				specCase("split view with custom handle",
					"passing Secondary renders two panes separated by the draggable handle while HandleContent replaces the default grip markup",
					Resizable(ResizableProps{Min: 160, MinSecondary: 160, PersistKey: "split.inspector", Secondary: render.HTML("<p>Inspector pane.</p>"), HandleContent: render.Text("⋮")}, s, render.HTML("<p>Editor pane.</p>"))),
			}
		},
	})
}
