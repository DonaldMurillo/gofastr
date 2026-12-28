package ui

import (
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// TimelineEventVariant colors the dot on the rail.
type TimelineEventVariant string

const (
	TimelineNeutral TimelineEventVariant = ""
	TimelineSuccess TimelineEventVariant = "success"
	TimelineWarn    TimelineEventVariant = "warn"
	TimelineDanger  TimelineEventVariant = "danger"
	TimelineInfo    TimelineEventVariant = "info"
)

// TimelineEvent is one entry in the Timeline.
type TimelineEvent struct {
	// Title is the headline; exactly one of Title and Lead is set.
	Title string
	// Lead is caller markup in place of Title; the caller escapes it.
	Lead render.HTML
	// Meta is secondary text after the title.
	Meta string
	// When is the readable timestamp; Machine is its RFC 3339 form,
	// drawn as <time datetime>. An invalid pair panics.
	When    string
	Machine string
	Body    render.HTML
	Variant TimelineEventVariant
	// Icon names a registered icon drawn in the marker; an unknown name
	// draws the plain dot.
	Icon string
}

// TimelineConfig configures a Timeline.
type TimelineConfig struct {
	Events []TimelineEvent
	ID     string
	Class  string
	// ExtraAttrs land on the <ol>; class, id, style and data-cui-* are
	// the component's.
	ExtraAttrs html.Attrs
}

var timelineClasses = lazyClasses{fn: func() headless.Classes {
	return headless.Classes{
		headless.PartRoot:         "fui-timeline",
		headless.PartTimelineItem: "fui-timeline__item",
		headless.PartTimelineMark: "fui-timeline__dot",
		headless.PartTimelineHead: "fui-timeline__header",
		headless.PartTimelineMeta: "fui-timeline__meta",
		headless.PartTimelineTime: "fui-timeline__meta",
		headless.PartTimelineBody: "fui-timeline__content",
		headless.PartTitle:        "fui-timeline__title",
		headless.PartDesc:         "fui-timeline__detail",

		headless.Part("timeline-mark--success"): "fui-timeline__dot--success",
		headless.Part("timeline-mark--warn"):    "fui-timeline__dot--warn",
		headless.Part("timeline-mark--danger"):  "fui-timeline__dot--danger",
		headless.Part("timeline-mark--info"):    "fui-timeline__dot--info",
	}
}}

// Timeline renders events as an ordered list on a vertical rail, on
// headless.Timeline. It panics on no events or an unknown Variant.
func Timeline(cfg TimelineConfig) render.HTML {
	if len(cfg.Events) == 0 {
		panic("ui: Timeline requires at least one Event")
	}
	events := make([]headless.Event, len(cfg.Events))
	for i, e := range cfg.Events {
		if (e.Title == "") == (e.Lead == "") {
			panic("ui: Timeline event requires exactly one of Title and Lead")
		}
		switch e.Variant {
		case TimelineNeutral, TimelineSuccess, TimelineWarn, TimelineDanger, TimelineInfo:
		default:
			panic("ui: Timeline event unknown Variant " + string(e.Variant) +
				`. Pick one of: "" (neutral), success, warn, danger, info`)
		}
		body := e.Body
		if body != "" {
			body = render.Tag("div", map[string]string{"class": "fui-timeline__body"}, body)
		}
		var icon render.HTML
		if e.Icon != "" && IconRegistered(e.Icon) {
			icon = Icon(e.Icon, IconConfig{})
		}
		events[i] = headless.Event{
			Title:   e.Title,
			Lead:    e.Lead,
			Meta:    e.Meta,
			When:    e.When,
			Machine: e.Machine,
			Body:    body,
			Tone:    string(e.Variant),
			Icon:    icon,
		}
	}

	attrs := headless.Safe(cfg.ExtraAttrs, "class", "id")
	if attrs == nil {
		attrs = html.Attrs{}
	}
	if cfg.Class != "" {
		attrs["class"] = cfg.Class
	}
	parts := headless.Parts{Attrs: headless.PartAttrs{headless.PartRoot: attrs}}

	return timelineStyle.WrapHTML(headless.Timeline(headless.TimelineProps{
		ID:     cfg.ID,
		Events: events,
		Parts:  parts,
	}, timelineClasses.get()))
}

var timelineStyle = registry.LazyStyle{Name: "ui-timeline", CSS: timelineCSS}

func timelineCSS(_ style.Theme) string {
	return staticCSS("timeline.css")
}
