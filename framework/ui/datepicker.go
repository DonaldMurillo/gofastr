package ui

import (
	"context"
	"net/url"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// DatePickerDay is what the server knows about one day.
type DatePickerDay struct {
	// Disabled refuses the day, which stays in the grid as unavailable.
	Disabled bool
	// Note is a short line written on the day: "3 left", "Full".
	Note string
}

// DatePickerRange makes a DatePicker pick a start and an end.
type DatePickerRange struct {
	// StartName and EndName are the inputs' form names. Required.
	StartName, EndName string
	// Start and End are the current values, YYYY-MM-DD.
	Start, End string
	// StartLabel and EndLabel default to the localized Start/End date.
	StartLabel, EndLabel string
}

// DatePickerConfig configures a DatePicker and the DatePickerMonth its
// endpoint answers. Build both from one function of the request, so
// the page and the endpoint agree on the days.
type DatePickerConfig struct {
	// ID (a range's inputs are ID-start and ID-end), Label, Endpoint
	// and Name or Range are required.
	ID, Label string
	// Name and Value are a single date's form name and YYYY-MM-DD value.
	Name, Value string
	Range       *DatePickerRange

	// Endpoint is the same-origin path a month change GETs; it answers
	// DatePickerMonth.
	Endpoint string
	// Month is the Gregorian reference date from the query, YYYY-MM or YYYY-MM-DD.
	// If empty or invalid, the picker falls back to Value, Range.Start, Today,
	// then the current date. It shows that date's month in the reader's calendar,
	// held in Min..Max.
	Month string
	// MonthParam names the month query parameter. Default "month".
	MonthParam string
	// Path and Query build a month anchor's no-script href. Path is the
	// page's constant path, never r.URL.Path, which differs on the
	// endpoint.
	Path  string
	Query url.Values

	// Today is the reader's today, YYYY-MM-DD, in the reader's zone.
	Today string
	// Min and Max bound the dates. Today, Min and Max panic when they
	// are not YYYY-MM-DD dates.
	Min, Max string
	// Days is what the server knows about each day, keyed YYYY-MM-DD.
	Days map[string]DatePickerDay
	// WeekStart is the first column. Nil takes the reader's locale.
	WeekStart *time.Weekday

	Help, Error string
	Required    bool
	Disabled    bool
	Class       string
	// ExtraAttrs forwards attributes to the picker's root; keys the
	// component owns are dropped.
	ExtraAttrs html.Attrs
	Ctx        context.Context
}

var datePickerClasses = lazyClasses{fn: func() headless.Classes {
	return headless.Classes{
		headless.PartRoot:               "fui-datepicker",
		headless.PartLabel:              "fui-field__label",
		headless.PartDatePickerInputs:   "fui-datepicker__inputs",
		headless.PartDatePickerInput:    "fui-input",
		headless.PartDatePickerCalendar: "fui-datepicker__calendar",
		headless.PartDatePickerMonth:    "fui-datepicker__month",
		headless.PartVisuallyHidden:     "fui-visually-hidden",
		headless.PartDatePickerHeader:   "fui-datepicker__header",
		headless.PartDatePickerNav:      "fui-datepicker__nav",
		headless.PartDatePickerCaption:  "fui-datepicker__caption",
		headless.PartDatePickerGrid:     "fui-datepicker__grid",
		headless.PartDatePickerWeekday:  "fui-datepicker__weekday",
		headless.PartDatePickerCell:     "fui-datepicker__cell",
		headless.PartDatePickerDay:      "fui-datepicker__day",
		headless.PartDatePickerNote:     "fui-datepicker__note",
		headless.PartDatePickerStatus:   "fui-visually-hidden",
	}
}}

var datePickerGroupClasses = lazyClasses{fn: func() headless.Classes {
	return headless.Classes{
		headless.PartRoot:       "fui-datepicker-group",
		headless.PartLegend:     "fui-field__label",
		headless.PartGroupDesc:  "fui-field__hint",
		headless.PartGroupError: "fui-field__error",
		headless.PartFields:     "fui-datepicker-group__fields",
	}
}}

func (cfg DatePickerConfig) props(c *headless.FieldControl) headless.DatePickerProps {
	if cfg.Endpoint == "" {
		panic("ui: DatePicker requires Endpoint — a month change is an island the page serves")
	}
	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	p := headless.DatePickerProps{
		ID: cfg.ID, Label: cfg.Label, Name: cfg.Name, Value: cfg.Value,
		Month: cfg.Month, Today: cfg.Today, Min: cfg.Min, Max: cfg.Max,
		WeekStart: cfg.WeekStart,
		Island:    headless.Island{Endpoint: cfg.Endpoint, Signal: cfg.ID + "-calendar"},
		Path:      cfg.Path, Query: cfg.Query, MonthParam: cfg.MonthParam,
		Required: cfg.Required, Disabled: cfg.Disabled, Control: c,
		ExtraAttrs: headless.Safe(cfg.ExtraAttrs),
		Strings:    stringsForReadOnly(ctx),
	}
	if r := cfg.Range; r != nil {
		p.Range = &headless.DateRange{StartName: r.StartName, EndName: r.EndName,
			Start: r.Start, End: r.End, StartLabel: r.StartLabel, EndLabel: r.EndLabel}
	}
	if len(cfg.Days) > 0 {
		p.Days = make(map[string]headless.DateDay, len(cfg.Days))
		for k, d := range cfg.Days {
			p.Days[k] = headless.DateDay{Disabled: d.Disabled, Note: d.Note}
		}
	}
	return p
}

// DatePicker renders the field: a single date in a FormField, a range
// in a fieldset named by Label.
func DatePicker(cfg DatePickerConfig) render.HTML {
	if cfg.ID == "" || cfg.Label == "" {
		panic("ui: DatePicker requires ID and Label")
	}
	if cfg.Range != nil {
		picker := headless.Own(datePickerStyle.WrapHTML(headless.DatePicker(cfg.props(nil), datePickerClasses.get())))
		return formFieldStyle.WrapHTML(headless.Fieldset(headless.FieldsetProps{
			Legend:      cfg.Label,
			Description: cfg.Help,
			Error:       cfg.Error,
			ID:          cfg.ID + "-group",
			Parts:       rootClassParts(cfg.Class),
		}, datePickerGroupClasses.get(), picker))
	}
	control := func(c headless.FieldControl) render.HTML {
		return headless.Own(datePickerStyle.WrapHTML(headless.DatePicker(cfg.props(&c), datePickerClasses.get())))
	}
	return formFieldStyle.WrapHTML(headless.Field(headless.FieldProps{
		Label:    cfg.Label,
		For:      cfg.ID,
		Hint:     cfg.Help,
		Error:    cfg.Error,
		Required: cfg.Required,
		Parts:    rootClassParts(cfg.Class),
	}, fieldClasses.get(), control))
}

// DatePickerMonth renders the endpoint's answer: the calendar for
// cfg.Month, swapped into the page's picker in place. Pass the config
// the page built, with Month set from the request's MonthParam.
func DatePickerMonth(cfg DatePickerConfig) render.HTML {
	return headless.DatePickerMonth(cfg.props(nil), datePickerClasses.get())
}

var datePickerStyle = registry.LazyStyle{Name: "ui-datepicker", CSS: datePickerCSS}

func datePickerCSS(_ style.Theme) string {
	return staticCSS("datePicker.css")
}
