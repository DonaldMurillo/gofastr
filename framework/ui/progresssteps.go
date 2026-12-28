package ui

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

// ProgressStepStatus is the rendered state of a single step.
type ProgressStepStatus string

const (
	ProgressStepUpcoming ProgressStepStatus = ""
	ProgressStepCurrent  ProgressStepStatus = "current"
	ProgressStepComplete ProgressStepStatus = "complete"
)

// ProgressStepsOrientation chooses horizontal (default) or vertical layout.
type ProgressStepsOrientation string

const (
	ProgressStepsHorizontal ProgressStepsOrientation = ""
	ProgressStepsVertical   ProgressStepsOrientation = "vertical"
)

// ProgressStep is one entry in the indicator.
type ProgressStep struct {
	// Label is the step's name. Required.
	Label string
	// Hint is an optional line below the label.
	Hint   string
	Status ProgressStepStatus
	// Href links a complete step back, or links the immediate next
	// upcoming step after ProgressStepCurrent forward; current steps
	// and later upcoming steps ignore it.
	Href string
}

// ProgressStepsConfig configures a step indicator.
type ProgressStepsConfig struct {
	// Steps are the entries in order, at least one.
	Steps       []ProgressStep
	Orientation ProgressStepsOrientation
	// Label is the nav's aria-label. Default the reader's "Progress".
	Label string
	// Ctx sets the locale of the default label; nil is English.
	Ctx context.Context

	ID    string
	Class string
	// ExtraAttrs go on the <nav>, less class, id, data-cui-* and aria-label.
	ExtraAttrs html.Attrs
}

var progressStepsClasses = lazyClasses{fn: func() headless.Classes {
	return headless.Classes{
		headless.PartRoot:     "fui-progress-steps__list",
		headless.PartStep:     "fui-progress-steps__item",
		headless.PartStepRow:  "fui-progress-steps__row",
		headless.PartMarker:   "fui-progress-steps__marker",
		headless.PartStepText: "fui-progress-steps__text",
		headless.PartLabel:    "fui-progress-steps__label",
		headless.PartStepHint: "fui-progress-steps__hint",
	}
}}

func buildProgressSteps(raw []ProgressStep) []headless.Step {
	steps := make([]headless.Step, len(raw))
	for i, s := range raw {
		if s.Label == "" {
			panic("ui: ProgressSteps step requires Label")
		}
		state := progressStepState(s.Status)
		var marker render.HTML
		if s.Status == ProgressStepComplete {
			marker = render.HTML(progressStepsCheckIcon())
		}
		href := ""
		if s.Status == ProgressStepComplete ||
			(s.Status == ProgressStepUpcoming && i > 0 && raw[i-1].Status == ProgressStepCurrent) {
			href = s.Href
		}
		steps[i] = headless.Step{
			Label:  s.Label,
			Hint:   s.Hint,
			Href:   href,
			Marker: marker,
			State:  state,
		}
	}
	return steps
}

func progressStepState(status ProgressStepStatus) string {
	switch status {
	case ProgressStepUpcoming:
		return "todo"
	case ProgressStepCurrent:
		return "current"
	case ProgressStepComplete:
		return "done"
	default:
		panic("ui: ProgressSteps step unknown Status " + string(status) +
			`. Pick one of: "" (upcoming), current, complete`)
	}
}

// ProgressSteps renders a step indicator in a labelled nav, each step in
// the Status it was given.
func ProgressSteps(cfg ProgressStepsConfig) render.HTML {
	if len(cfg.Steps) == 0 {
		panic("ui: ProgressSteps requires at least one Step")
	}
	switch cfg.Orientation {
	case ProgressStepsHorizontal, ProgressStepsVertical:
	default:
		panic("ui: ProgressSteps unknown Orientation " + string(cfg.Orientation) +
			`. Pick one of: "" (horizontal), vertical`)
	}
	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	label := cfg.Label
	if label == "" {
		label = i18nui.ProgressLabel.Text(ctx)
	}
	navClass := cfg.Class
	if cfg.Orientation == ProgressStepsVertical {
		navClass = joinNonEmpty("fui-progress-steps--vertical", navClass)
	}
	navAttrs := headless.Safe(cfg.ExtraAttrs, "class", "id", "aria-label")
	if navAttrs == nil {
		navAttrs = html.Attrs{}
	}
	navAttrs["class"] = joinNonEmpty("fui-progress-steps", navClass)
	navAttrs["aria-label"] = label
	if cfg.ID != "" {
		navAttrs["id"] = cfg.ID
	}

	list, err := registry.InjectAttribute(headless.Steps(headless.StepsProps{
		Steps:   buildProgressSteps(cfg.Steps),
		Strings: stringsForReadOnly(cfg.Ctx),
	}, progressStepsClasses.get()), "data-cui-internal", "")
	if err != nil {
		panic(err)
	}
	return progressStepsStyle.WrapHTML(render.Tag("nav", navAttrs, list))
}

func progressStepsCheckIcon() string {
	return string(Icon("check", IconConfig{Size: "14"}))
}

var progressStepsStyle = registry.LazyStyle{Name: "ui-progress-steps", CSS: progressStepsCSS}

func progressStepsCSS(_ style.Theme) string {
	return staticCSS("progressSteps.css")
}
