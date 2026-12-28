package ui

import (
	"context"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// DropdownAlign picks which edge of the trigger the panel lines up with.
type DropdownAlign string

const (
	// DropdownStart lines the panel up with the trigger's start edge.
	DropdownStart DropdownAlign = "start"
	// DropdownEnd lines it up with the trigger's end edge.
	DropdownEnd DropdownAlign = "end"
)

// DropdownConfig configures a Dropdown, a floating panel for content that is not commands.
type DropdownConfig struct {
	// Label is the trigger's text. Required.
	Label string
	// Icon names a registered icon drawn before the label.
	Icon string
	// Count, above zero, draws a count badge after the label.
	Count int
	// Ctx writes Count and reaches an Avatar that sets none; nil is English.
	Ctx context.Context
	// Avatar draws the trigger as that avatar alone, named by Label.
	Avatar *AvatarConfig
	// Content is the panel. Required.
	Content render.HTML
	// Align picks the panel's edge; empty is DropdownStart.
	Align DropdownAlign
	// Open renders the panel open.
	Open bool

	ID    string
	Class string
	// ExtraAttrs land on the root details; open and class are the component's.
	ExtraAttrs html.Attrs
}

// Dropdown renders a trigger button and its floating panel.
func Dropdown(cfg DropdownConfig) render.HTML {
	if strings.TrimSpace(cfg.Label) == "" {
		panic("ui: Dropdown requires Label — the trigger is a button and needs a name")
	}
	if strings.TrimSpace(string(cfg.Content)) == "" {
		panic("ui: Dropdown requires Content — an empty panel opens onto nothing")
	}
	align := cfg.Align
	switch align {
	case "":
		align = DropdownStart
	case DropdownStart, DropdownEnd:
	default:
		panic("ui: Dropdown Align must be DropdownStart or DropdownEnd, got " + strconv.Quote(string(align)))
	}
	trigger := []render.HTML{}
	summaryClass := "fui-dropmenu__trigger"
	if cfg.Avatar != nil {
		if cfg.Icon != "" || cfg.Count > 0 {
			panic("ui: Dropdown Avatar draws the trigger; drop Icon and Count")
		}
		summaryClass += " fui-dropmenu__trigger--avatar"
		av := *cfg.Avatar
		if av.Ctx == nil {
			av.Ctx = cfg.Ctx
		}
		trigger = append(trigger, Avatar(av),
			html.Span(html.TextConfig{Class: "fui-visually-hidden"}, render.Text(cfg.Label)))
	} else {
		trigger = append(trigger, dropdownTextTrigger(cfg)...)
	}
	out := headless.Disclosure(headless.DisclosureProps{
		Summary:    headless.Own(render.Join(trigger...)),
		Content:    cfg.Content,
		Open:       cfg.Open,
		Dismiss:    true,
		ID:         cfg.ID,
		ExtraAttrs: headless.Safe(cfg.ExtraAttrs, "open", "class"),
	}, headless.Classes{
		headless.PartRoot:    cls("fui-dropmenu fui-dropmenu--"+string(align), cfg.Class),
		headless.PartSummary: summaryClass,
		headless.PartPanel:   "fui-dropmenu__panel",
	})
	return dropdownStyle.WrapHTML(out)
}

func dropdownTextTrigger(cfg DropdownConfig) []render.HTML {
	trigger := []render.HTML{}
	if cfg.Icon != "" {
		if !IconRegistered(cfg.Icon) {
			panic("ui: Dropdown Icon " + strconv.Quote(cfg.Icon) + " is not a registered icon")
		}
		trigger = append(trigger, Icon(cfg.Icon, IconConfig{Size: "16"}))
	}
	trigger = append(trigger, html.Span(html.TextConfig{Class: "fui-dropmenu__label"}, render.Text(cfg.Label)))
	if cfg.Count > 0 {
		trigger = append(trigger, html.Span(html.TextConfig{Class: "fui-dropmenu__count"},
			render.Text(i18n.Number(cfg.Ctx, cfg.Count))))
	}
	return trigger
}

var dropdownStyle = registry.LazyStyle{Name: "ui-dropdown", CSS: dropdownCSS}

func dropdownCSS(_ style.Theme) string {
	return staticCSS("dropdown.css")
}
