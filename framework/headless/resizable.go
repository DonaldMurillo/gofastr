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

func validateResizableBounds(p ResizableProps) (axis string, minSize, step int) {
	axis = p.Axis
	switch axis {
	case "", "horizontal":
		axis = "horizontal"
	case "vertical":
	default:
		panic("headless: Resizable unknown Axis " + axis + ` — use "" / "horizontal" or "vertical"`)
	}
	if p.Min < 0 {
		panic("headless: Resizable Min must be non-negative")
	}
	if p.MinSecondary < 0 {
		panic("headless: Resizable MinSecondary must be non-negative")
	}
	if p.Max < 0 {
		panic("headless: Resizable Max must be non-negative")
	}
	minSize = resizableMinSize(axis, p.Min, p.Secondary != "")
	validateResizableInitial(p, minSize)
	if p.Step < 0 {
		panic("headless: Resizable Step must be non-negative")
	}
	step = p.Step
	if step == 0 {
		step = defaultResizableStep
	}
	for _, pr := range p.Presets {
		if pr.Width < 0 {
			panic("headless: Resizable preset Width must be non-negative")
		}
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
	if p.Initial < 0 {
		panic("headless: Resizable Initial must be non-negative")
	}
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
		lbl := resizablePresetLabel(pr, w)
		pressed := "false"
		if (p.Initial == 0 && pr.Width == 0) || (p.Initial > 0 && pr.Width == p.Initial) {
			pressed = "true"
		}
		barKids = append(barKids, b.El("button", PartResizablePreset, Internal(Attrs(map[string]string{
			"type":                      "button",
			"aria-pressed":              pressed,
			"data-hui-resizable-preset": strconv.Itoa(pr.Width),
		})), render.Text(lbl)))
	}
	if p.ShowSize {
		initText := w.ResizableFull
		if p.Initial > 0 {
			initText = strconv.Itoa(p.Initial) + "px"
		}
		barKids = append(barKids, b.El("span", PartResizableSize,
			Internal(Mark(nil, "data-hui-resizable-size")), render.Text(initText)))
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
	orient := "vertical"
	defaultLabel := w.ResizableHandle
	if axis == "vertical" {
		orient = "horizontal"
		defaultLabel = w.ResizableHeightHandle
	}
	handleOwn := allOwn(p.HandleContent)
	handleAttrs := internalIf(handleOwn, Mark(Attrs(map[string]string{
		"role":             "separator",
		"aria-orientation": orient,
		"tabindex":         "0",
		"aria-label":       orDefault(p.Label, defaultLabel),
		"aria-valuemin":    strconv.Itoa(minSize),
	}), "data-hui-resizable-handle"))
	if p.Max > 0 {
		handleAttrs["aria-valuemax"] = strconv.Itoa(p.Max)
	}
	if p.Initial > 0 {
		handleAttrs["aria-valuenow"] = strconv.Itoa(p.Initial)
		handleAttrs["aria-valuetext"] = strconv.Itoa(p.Initial) + "px"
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

	rootAttrs := Merge(Safe(p.ExtraAttrs, "id"), Attrs(map[string]string{
		"id":                      p.ID,
		"data-hui-resizable-axis": axis,
		"data-hui-resizable-min":  strconv.Itoa(minSize),
		"data-hui-resizable-step": strconv.Itoa(step),
	}))
	Mark(rootAttrs, "data-hui-resizable")
	if split {
		Mark(rootAttrs, "data-hui-resizable-split")
		minSec := p.MinSecondary
		if minSec == 0 {
			minSec = minSize
		}
		rootAttrs["data-hui-resizable-min-secondary"] = strconv.Itoa(minSec)
	}
	if p.Max > 0 {
		rootAttrs["data-hui-resizable-max"] = strconv.Itoa(p.Max)
	}
	if p.Initial > 0 {
		rootAttrs["data-hui-resizable-initial"] = strconv.Itoa(p.Initial)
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
	return b.El("div", PartRoot, rootAttrs, kids...)
}

func registerSpec_resizable_1() {
	registerBuiltin(Spec{
		Name: "Resizable",
		Anatomy: []Part{
			PartRoot, PartResizableBar, PartResizablePreset, PartResizableSize,
			PartResizableStage, PartResizablePane, PartResizableHandle, PartResizableSecondary,
		},
		Hooks: []string{
			"data-hui-resizable",
			"data-hui-resizable-axis",
			"data-hui-resizable-split",
			"data-hui-resizable-min",
			"data-hui-resizable-min-secondary",
			"data-hui-resizable-max",
			"data-hui-resizable-initial",
			"data-hui-resizable-step",
			"data-hui-resizable-preset",
			"data-hui-resizable-size",
			"data-hui-resizable-pane",
			"data-hui-resizable-secondary",
			"data-hui-resizable-handle",
		},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return Resizable(ResizableProps{
				Min:           240,
				Max:           800,
				Initial:       480,
				ShowSize:      true,
				Secondary:     render.HTML("<p>Secondary.</p>"),
				HandleContent: render.Text("⋮"),
				Presets:       []ResizablePreset{{Label: "Phone", Width: 360}, {Width: 0}},
				Parts:         parts,
			}, s, render.HTML("<p>Primary.</p>"))
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{{
				Name: "drag handle with width presets and readout",
				Why:  "the pane starts at full width in SSR and adjusts through --hui-resizable-size when dragged, keyboard-stepped on the role=separator handle, or switched with preset buttons",
				HTML: Resizable(ResizableProps{
					Min:      240,
					Max:      960,
					Initial:  480,
					Step:     32,
					ShowSize: true,
					Presets: []ResizablePreset{
						{Label: "360px", Width: 360},
						{Label: "540px", Width: 540},
						{Width: 0},
					},
				}, s, render.HTML("<p>Resizable body.</p>")),
			}, {
				Name: "vertical up-and-down resize",
				Why:  "Axis vertical switches the separator to aria-orientation=horizontal and binds vertical drag plus ArrowUp/ArrowDown stepping",
				HTML: Resizable(ResizableProps{
					Axis:     "vertical",
					Min:      120,
					Initial:  220,
					ShowSize: true,
				}, s, render.HTML("<p>Vertical resizable body.</p>")),
			}, {
				Name: "split view with custom handle",
				Why:  "passing Secondary renders two panes separated by the draggable handle while HandleContent replaces the default grip markup",
				HTML: Resizable(ResizableProps{
					Min:           160,
					MinSecondary:  160,
					Secondary:     render.HTML("<p>Inspector pane.</p>"),
					HandleContent: render.Text("⋮"),
				}, s, render.HTML("<p>Editor pane.</p>")),
			}}
		},
	})
}
