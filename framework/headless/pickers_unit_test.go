package headless

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
)

func renderCombobox(p ComboboxProps) string       { return string(Combobox(p, nil)) }
func renderMultiSelect(p MultiSelectProps) string { return string(MultiSelect(p, nil)) }

func dpProps() DatePickerProps {
	return DatePickerProps{ID: "due", Label: "Due date", Name: "due_on",
		Island: Island{Endpoint: "/island/due", Signal: "due"}}
}

func tagWith(out, attr string) string {
	i := strings.Index(out, attr)
	if i < 0 {
		return ""
	}
	start := strings.LastIndex(out[:i], "<")
	end := strings.Index(out[i:], ">")
	return out[start : i+end+1]
}

func enterRepeater() render.HTML {
	return Repeater(RepeaterProps{Name: "links", Label: "Links", RemoveName: "remove", AddName: "add", Items: []RepeaterItem{
		{Fields: []render.HTML{render.HTML(`<input id="l0" name="url" value="a">`)}},
		{Fields: []render.HTML{render.HTML(`<input id="l1" name="url" value="b">`)}},
	}}, nil)
}

func sweepPickersDay(p DatePickerProps) string {
	p.ID, p.Label, p.Island = "d", "Due", Island{Endpoint: "/cal", Signal: "cal"}
	if p.Range == nil {
		p.Name = "due"
	}
	if p.Month == "" {
		p.Month = "2026-11"
	}
	return string(DatePicker(p, nil))
}

// --- Combobox ---

func TestComboboxSharedOptionsKeepOwnIDs(t *testing.T) {
	opts := []ComboboxOption{{Label: "Docs"}}
	a := renderCombobox(ComboboxProps{ID: "a", Name: "a", Label: "A", Options: opts})
	b := renderCombobox(ComboboxProps{ID: "b", Name: "b", Label: "B", Options: opts})
	hasAll(t, a, `id="a-listbox-opt-0"`)
	hasAll(t, b, `id="b-listbox-opt-0"`)
	if opts[0].ID != "" {
		t.Errorf("the render wrote %q into the caller's options", opts[0].ID)
	}
}

func TestComboboxRendersTheARIAContract(t *testing.T) {
	h := renderCombobox(ComboboxProps{ID: "q", Name: "q", Label: "Search", Options: []ComboboxOption{
		{Label: "Docs", Meta: "/docs"},
		{Label: "Examples", Href: "/examples"},
		{Value: "ex", Label: "Example row"},
	}})
	hasAll(t, h,
		`<input aria-autocomplete="list" aria-controls="q-listbox" aria-expanded="false" autocomplete="off" data-hui-combobox-input="" id="q" name="q" role="combobox"`,
		`<ul aria-label="Search results" data-cui-internal="" data-hui-combobox-count="{{n}} results" data-hui-combobox-listbox="" data-hui-combobox-static="" hidden="" id="q-listbox" role="listbox">`,
		`<li data-value="Docs" id="q-listbox-opt-0" role="option"><span>Docs</span><span>/docs</span></li>`,
		`<a data-cui-push-state="/examples" data-value="Examples" href="/examples" id="q-listbox-opt-1" role="option" tabindex="-1">`,
		`<li data-value="ex" id="q-listbox-opt-2" role="option">`,
		`<span data-cui-internal="" data-hui-combobox-no-results="No matches" data-hui-combobox-status="" role="status">`,
		`<label data-cui-internal="" for="q">Search</label>`,
	)
	if strings.Contains(h, `tabindex=`) && !strings.Contains(h, `tabindex="-1"`) {
		t.Errorf("the listbox or its rows joined the tab order:\n%s", h)
	}
}

func TestComboboxIslandRendersRPCAndNoScriptForm(t *testing.T) {
	h := renderCombobox(ComboboxProps{ID: "sq", Name: "q", Label: "Search",
		Island: &Island{Endpoint: "/island/search", Signal: "search"}, NoScriptAction: "/search"})
	hasAll(t, h,
		`<form action="/search" method="GET" role="none">`,
		`data-cui-rpc="/island/search" data-cui-rpc-debounce-ms="250" data-cui-rpc-method="POST" data-cui-rpc-signal="search" data-cui-rpc-trigger="input" data-hui-combobox-loader="" data-hui-combobox-loading="Loading…"`,
		`data-cui-signal="search" data-cui-signal-mode="html" data-hui-combobox-count="{{n}} results" data-hui-combobox-listbox=""`,
	)
	fast := renderCombobox(ComboboxProps{ID: "sq", Name: "q", Label: "S",
		Island: &Island{Endpoint: "/i", Signal: "s"}, NoScriptAction: "/s", DebounceMS: 50})
	hasAll(t, fast, `data-cui-rpc-debounce-ms="50"`)
}

func TestComboboxUnsafeOptionHrefDropsNavAffordance(t *testing.T) {
	h := renderCombobox(ComboboxProps{ID: "q", Name: "q", Label: "S", Options: []ComboboxOption{
		{Label: "Evil", Href: "javascript:alert(1)"},
	}})
	hasNone(t, h, "data-cui-push-state")
	hasAll(t, h, `data-value="Evil"`)
}

func TestComboboxRefusesBrokenConfiguration(t *testing.T) {
	isl := &Island{Endpoint: "/i", Signal: "s"}
	opts := []ComboboxOption{{Label: "a"}}
	for _, tc := range []struct {
		name string
		p    ComboboxProps
	}{
		{"no id", ComboboxProps{Name: "q", Label: "S", Options: opts}},
		{"no name", ComboboxProps{ID: "q", Label: "S", Options: opts}},
		{"whitespace-only label", ComboboxProps{ID: "q", Name: "q", Label: "   ", Options: opts}},
		{"no island and no options", ComboboxProps{ID: "q", Name: "q", Label: "S"}},
		{"island without no-script action", ComboboxProps{ID: "q", Name: "q", Label: "S", Island: isl}},
		{"island with # action", ComboboxProps{ID: "q", Name: "q", Label: "S", Island: isl, NoScriptAction: "#"}},
		{"cross-origin action", ComboboxProps{ID: "q", Name: "q", Label: "S", Island: isl, NoScriptAction: "//evil.example/x"}},
		{"partial island", ComboboxProps{ID: "q", Name: "q", Label: "S", Island: &Island{Endpoint: "/i"}, NoScriptAction: "/s"}},
		{"negative debounce", ComboboxProps{ID: "q", Name: "q", Label: "S", DebounceMS: -1, Options: opts}},
		{"duplicate option ids", ComboboxProps{ID: "q", Name: "q", Label: "S", Options: []ComboboxOption{{ID: "dup", Label: "a"}, {ID: "dup", Label: "b"}}}},
	} {
		mustRefuse(t, tc.name, func() { Combobox(tc.p, nil) })
	}
}

func TestComboboxScrubbedCarriedStrings(t *testing.T) {
	h := renderCombobox(ComboboxProps{ID: "q", Name: "q", Label: "Sea\r\nrch", Placeholder: "Find\r\ndocs",
		Options: []ComboboxOption{{Label: "Do\r\ncs"}}})
	hasAll(t, h, `<label data-cui-internal="" for="q">Search</label>`, `placeholder="Finddocs"`, `<span>Docs</span>`)
}

func TestComboboxPickRendersHiddenValue(t *testing.T) {
	h := renderCombobox(ComboboxProps{ID: "f-customer", Name: "q", Label: "Customer",
		Island:  &Island{Endpoint: "/api/invoices/_options/customer_id", Signal: "pick-customer"},
		Pick:    &ComboboxPick{Name: "customer_id", Value: "c1", Label: "Ada"},
		Options: []ComboboxOption{{Value: "c1", Label: "Ada"}, {Value: "c2", Label: "Grace"}},
	})
	hasAll(t, h,
		`<input data-cui-internal="" data-hui-combobox-value="" name="customer_id" type="hidden" value="c1">`,
		`form="f-customer-search"`, `value="Ada"`, `data-hui-combobox-pick=""`,
		`data-cui-rpc="/api/invoices/_options/customer_id"`,
		`<li data-label="Grace" data-value="c2" id="f-customer-listbox-opt-1" role="option">`,
	)
	hasNone(t, h, "<form", "data-hui-combobox-static")
	withForm := renderCombobox(ComboboxProps{ID: "f-ext", Name: "q", Label: "Customer",
		Island: &Island{Endpoint: "/o", Signal: "s"},
		Pick:   &ComboboxPick{Name: "customer_id", Value: "c1", Label: "Ada", Form: "outer"},
	})
	hasAll(t, withForm, `form="outer"`)
	mustRefuse(t, "pick combobox with NoScriptAction", func() {
		Combobox(ComboboxProps{ID: "f", Name: "q", Label: "C",
			Island: &Island{Endpoint: "/o", Signal: "s"}, NoScriptAction: "/x", Pick: &ComboboxPick{Name: "c"}}, nil)
	})
}

func TestComboboxRows(t *testing.T) {
	h := ComboboxRows("f-listbox", []ComboboxOption{{Value: "c1", Label: "Ada"}, {Label: "More", Disabled: true}}, nil)
	hasAll(t, h, `<li data-label="Ada" data-value="c1" id="f-listbox-opt-0" role="option">`, `aria-disabled="true"`)
}

func TestComboboxEmptyTextRendersSiblingAndStatusHook(t *testing.T) {
	def := renderCombobox(ComboboxProps{ID: "q", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Card"}}})
	hasAll(t, def,
		`<p aria-hidden="true" data-cui-internal="" data-hui-combobox-empty="" hidden="">No matches</p>`,
		`data-hui-combobox-no-results="No matches"`,
	)
	custom := renderCombobox(ComboboxProps{ID: "q", Name: "q", Label: "Search",
		EmptyText: "Nothing matched\r\nthat query", Options: []ComboboxOption{{Label: "Card"}}})
	hasAll(t, custom,
		`<p aria-hidden="true" data-cui-internal="" data-hui-combobox-empty="" hidden="">Nothing matchedthat query</p>`,
		`data-hui-combobox-no-results="Nothing matchedthat query"`,
	)
}

func TestComboboxIslandSeedsInitialOptions(t *testing.T) {
	h := renderCombobox(ComboboxProps{ID: "hub", Name: "q", Label: "Jump",
		Island: &Island{Endpoint: "/api/search", Signal: "hub-res"}, NoScriptAction: "/search",
		Options: []ComboboxOption{{Label: "Dashboard", Href: "/dashboard"}}, Inline: true})
	hasAll(t, h, `data-cui-rpc="/api/search"`, `data-cui-signal="hub-res"`, `data-cui-signal-mode="html"`, `data-value="Dashboard"`, `href="/dashboard"`)
	hasNone(t, h, "data-hui-combobox-static")
}

func TestComboboxEmptyHTMLFallback(t *testing.T) {
	empty := render.HTML(`<li role="option" aria-disabled="true">Start typing</li>`)
	base := ComboboxProps{ID: "empty", Name: "q", Label: "Search",
		Island: &Island{Endpoint: "/api/search", Signal: "res"}, NoScriptAction: "/search", EmptyHTML: empty}
	hasAll(t, renderCombobox(base), string(empty))
	base.ID, base.Options = "filled", []ComboboxOption{{Label: "Home", Href: "/"}}
	hasNone(t, renderCombobox(base), "Start typing")
}

func TestComboboxControlAttrs(t *testing.T) {
	opts := []ComboboxOption{{Label: "Docs"}}
	full := renderCombobox(ComboboxProps{ID: "fld", Name: "q", Label: "Search", Options: opts,
		Control: &FieldControl{ID: "fld", DescribedBy: "fld-hint", Invalid: true, Required: true}})
	hasAll(t, full, `aria-describedby="fld-hint"`, `aria-invalid="true"`, `aria-required="true"`)
	plain := renderCombobox(ComboboxProps{ID: "fld2", Name: "q", Label: "Search", Options: opts,
		Control: &FieldControl{ID: "fld2"}})
	hasNone(t, plain, `aria-describedby=`, `aria-invalid=`, `aria-required=`)
}

func TestComboboxStaticNoScriptActionIsChecked(t *testing.T) {
	opts := []ComboboxOption{{Label: "Docs"}}
	for _, bad := range []string{"javascript:alert(1)", "https://evil.example/s", "//evil.example/s", `/\evil.example/s`, "#"} {
		mustRefuse(t, "static combobox NoScriptAction "+bad, func() {
			Combobox(ComboboxProps{ID: "q", Name: "q", Label: "Search", NoScriptAction: bad, Options: opts}, nil)
		})
	}
	hasAll(t, Combobox(ComboboxProps{ID: "q", Name: "q", Label: "Search", NoScriptAction: "/search", Options: opts}, nil), `action="/search"`)
}

func TestComboboxMetaIsItsOwnPart(t *testing.T) {
	cls := Classes{PartComboboxOption: "opt", PartComboboxMeta: "meta"}
	opts := []ComboboxOption{{Label: "Docs", Meta: "/docs"}}
	for name, h := range map[string]string{
		"Combobox":     string(Combobox(ComboboxProps{ID: "q", Name: "q", Label: "Search", Options: opts}, cls)),
		"ComboboxRows": string(ComboboxRows("q-listbox", opts, cls)),
	} {
		if n := strings.Count(h, `class="opt"`); n != 1 {
			t.Errorf("%s: option class count = %d, want 1:\n%s", name, n, h)
		}
		hasAll(t, h, `<span class="meta"`, `/docs</span>`)
	}
}

func TestComboboxRowsRefusesDuplicateIDs(t *testing.T) {
	for _, options := range [][]ComboboxOption{
		{{ID: "repeated", Label: "Cedar"}, {ID: "repeated", Label: "Birch"}},
		{{ID: "results-opt-1", Label: "Cedar"}, {Label: "Birch"}},
		{{Label: "Cedar"}, {ID: "results-opt-0", Label: "Birch"}},
	} {
		t.Run(options[0].ID, func(t *testing.T) {
			mustRefuse(t, "duplicate option IDs", func() { ComboboxRows("results", options, nil) })
		})
	}
}

// --- Collections (TagInput & Repeater) ---

func TestTagInputValuesAreChipsAndInputs(t *testing.T) {
	got := TagInput(TagInputProps{Name: "tags", Label: "Tags", Values: []string{"go", "css"}}, nil)
	hasAll(t, got,
		`aria-label="Remove go"`,
		`name="tags" type="hidden" value="go"`,
		`data-hui-tag-input-added="{{name}} added"`,
		`data-hui-tag-input-removed="{{name}} removed"`,
		`aria-label="Add Tags"`,
	)
	capped := TagInput(TagInputProps{Name: "tags", Label: "Tags", Values: []string{"production"}, MaxLength: 4}, nil)
	hasAll(t, capped, `value="prod"`)
}

func TestTagInputRefusesBrokenFields(t *testing.T) {
	mustPanic(t, "Name", func() { TagInput(TagInputProps{Label: "Tags"}, nil) })
	mustPanic(t, "Label", func() { TagInput(TagInputProps{Name: "tags"}, nil) })
	mustPanic(t, "negative", func() { TagInput(TagInputProps{Name: "tags", Label: "Tags", MaxLength: -1}, nil) })
}

func TestRepeaterSubmitControlsAreNamed(t *testing.T) {
	got := Repeater(RepeaterProps{Name: "links", Label: "Links",
		Items: []RepeaterItem{{Fields: []render.HTML{render.Text("")}}}, AddName: "links_add", RemoveName: "links_remove"}, nil)
	hasAll(t, got,
		`name="links_add" type="submit"`,
		`name="links_remove" type="submit" value="0"`,
		`aria-label="Remove item 1"`,
		`data-hui-repeater-index="0"`,
	)
}

func TestRepeaterIslandEmitsTheRPCContract(t *testing.T) {
	got := Repeater(RepeaterProps{Name: "guests", Label: "Guests",
		Items: []RepeaterItem{{Fields: []render.HTML{render.Text("")}}}, Action: "/island/guests",
		Island: Island{Endpoint: "/island/guests", Signal: "guests"}}, nil)
	hasAll(t, got, `data-cui-rpc="/island/guests?op=add"`, `data-cui-rpc="/island/guests?index=0&amp;op=remove"`, `data-cui-rpc-signal="guests"`)
	plain := Repeater(RepeaterProps{Name: "links", Items: []RepeaterItem{{Fields: []render.HTML{render.Text("")}}}}, nil)
	hasNone(t, plain, "data-cui-rpc")
}

func TestRepeaterRefusesBrokenConfigurations(t *testing.T) {
	for _, tc := range []struct {
		sub string
		p   RepeaterProps
	}{
		{"Name", RepeaterProps{}},
		{"above MaxItems", RepeaterProps{Name: "r", MinItems: 3, MaxItems: 2}},
		{"above MaxItems", RepeaterProps{Name: "r", MaxItems: 1, Items: []RepeaterItem{{}, {}}}},
		{"no Action", RepeaterProps{Name: "r", Island: Island{Endpoint: "/i", Signal: "s"}}},
		{"requires Island", RepeaterProps{Name: "r", Action: "/island/r"}},
		{"needs a Signal", RepeaterProps{Name: "r", Action: "/island/r", Island: Island{Endpoint: "/island/r"}}},
		{"negative", RepeaterProps{Name: "r", MinItems: -1}},
	} {
		mustPanic(t, tc.sub, func() { Repeater(tc.p, nil) })
	}
}

func TestRepeaterFloorsAndCeilingsDisable(t *testing.T) {
	atFloor := Repeater(RepeaterProps{Name: "owners", Items: []RepeaterItem{{}}, MinItems: 1, AddName: "owners_add", RemoveName: "owners_remove"}, nil)
	hasAll(t, atFloor, `disabled="" name="owners_remove"`)
	atCeiling := Repeater(RepeaterProps{Name: "owners", Items: []RepeaterItem{{}}, MaxItems: 1}, nil)
	hasAll(t, atCeiling, `data-hui-repeater-action="add" disabled=""`)
}

func TestTagInputScrubsControlBytesInValues(t *testing.T) {
	got := TagInput(TagInputProps{Name: "tags", Label: "Tags", Values: []string{"go\r\nrm"}}, nil)
	hasAll(t, got, ">gorm<button", `value="gorm"`)
	hasNone(t, got, "\r")
}

func TestTagInputValueRidesInsideItsChip(t *testing.T) {
	got := string(TagInput(TagInputProps{Name: "tags", Label: "Tags", Values: []string{"go", "css"}}, nil))
	hidden, chipEnd := strings.Index(got, `type="hidden"`), strings.Index(got, "</li>")
	if hidden < 0 || chipEnd < 0 || hidden > chipEnd {
		t.Errorf("first hidden input is not inside first chip:\n%s", got)
	}
}

func TestTagInputDisabledDisablesRemoveButtons(t *testing.T) {
	got := TagInput(TagInputProps{Name: "tags", Label: "Tags", Values: []string{"go"}, Disabled: true}, nil)
	hasAll(t, got, `aria-label="Remove go" disabled="" type="button"`)
}

func TestRepeaterActionIsWhereOperationsGo(t *testing.T) {
	h := string(Repeater(RepeaterProps{Name: "guests", Label: "Guests",
		Items:  []RepeaterItem{{Fields: []render.HTML{render.HTML(`<input name="g">`)}}},
		Action: "/island/guests/ops", Island: Island{Endpoint: "/island/guests", Signal: "guests"}}, nil))
	rpcs := regexp.MustCompile(`data-cui-rpc="([^"]*)"`).FindAllStringSubmatch(h, -1)
	if len(rpcs) != 2 {
		t.Fatalf("want 2 RPC attrs, got %v", rpcs)
	}
	for _, m := range rpcs {
		if !strings.HasPrefix(m[1], "/island/guests/ops?") {
			t.Fatalf("operation posts to %q, not Action", m[1])
		}
	}
	hasAll(t, h, `data-cui-rpc-signal="guests"`)
}

func TestRepeaterDefaultButtonCarriesNoOperation(t *testing.T) {
	first := regexp.MustCompile(`<button[^>]*type="submit"[^>]*>`).FindString(string(enterRepeater()))
	hasNone(t, first, `name=`, `data-hui-repeater-action`)
	hasAll(t, first, ` hidden=""`, `tabindex="-1"`)
}

// --- DatePicker ---

func TestDatePickerRefusals(t *testing.T) {
	for _, tc := range []struct {
		want string
		edit func(*DatePickerProps)
	}{
		{"requires ID", func(p *DatePickerProps) { p.ID = "" }},
		{"requires Name", func(p *DatePickerProps) { p.Name = "" }},
		{"requires Island", func(p *DatePickerProps) { p.Island = Island{} }},
		{"Range requires StartName", func(p *DatePickerProps) { p.Name, p.Range = "", &DateRange{EndName: "b"} }},
		{"Range refuses Name", func(p *DatePickerProps) { p.Range = &DateRange{StartName: "a", EndName: "b"} }},
		{"Range refuses Control", func(p *DatePickerProps) {
			p.Name, p.Range, p.Control = "", &DateRange{StartName: "a", EndName: "b"}, &FieldControl{ID: "due"}
		}},
		{"is not the input's ID", func(p *DatePickerProps) { p.Control = &FieldControl{ID: "other"} }},
		{"Min \"2026-13-01\" is not a date", func(p *DatePickerProps) { p.Min = "2026-13-01" }},
		{"Today \"11/02/2026\" is not a date", func(p *DatePickerProps) { p.Today = "11/02/2026" }},
		{"is before Min", func(p *DatePickerProps) { p.Min, p.Max = "2026-11-10", "2026-11-01" }},
		{"carries its own query", func(p *DatePickerProps) { p.Path = "/book?room=1" }},
		{"must be same-origin", func(p *DatePickerProps) { p.Path = "//evil.example/book" }},
		{"is not a weekday", func(p *DatePickerProps) { d := time.Weekday(7); p.WeekStart = &d }},
	} {
		t.Run(tc.want, func(t *testing.T) {
			p := dpProps()
			tc.edit(&p)
			mustPanic(t, tc.want, func() { DatePicker(p, nil) })
		})
	}
}

func TestDatePickerUserInputFallsBack(t *testing.T) {
	p := dpProps()
	p.Month, p.Value, p.Today = "2026-1x", "not-a-date", "2026-03-04"
	out := DatePicker(p, nil)
	hasAll(t, out, `data-hui-datepicker-grid="2026-03"`, `value="not-a-date"`)
	hasNone(t, out, `aria-selected="true"`)
	p.Value = "2026-05-09"
	hasAll(t, DatePicker(p, nil), `data-hui-datepicker-grid="2026-05"`)
}

func TestDatePickerBounds(t *testing.T) {
	p := dpProps()
	p.Month, p.Min, p.Max = "2026-11", "2026-11-03", "2026-11-28"
	p.Days = map[string]DateDay{"2026-11-10": {Disabled: true}}
	out := string(DatePickerMonth(p, nil))
	for d, refused := range map[string]bool{
		"2026-11-02": true, "2026-11-10": true, "2026-11-29": true,
		"2026-11-03": false, "2026-11-28": false, "2026-11-15": false,
	} {
		tag := tagWith(out, `data-hui-date="`+d+`"`)
		if tag == "" {
			t.Fatalf("no day %s", d)
		}
		if got := strings.Contains(tag, `aria-disabled="true"`); got != refused {
			t.Errorf("%s refused = %v, want %v: %s", d, got, refused, tag)
		}
	}
	for _, nav := range []string{"prev-month", "next-month", "prev-year", "next-year"} {
		tag := tagWith(out, `data-hui-datepicker-nav="`+nav+`"`)
		hasAll(t, tag, `aria-disabled="true"`)
		hasNone(t, tag, "href=", "data-cui-rpc")
	}
	hasAll(t, tagWith(out, `data-hui-date="2026-11-03"`), `tabindex="0"`)
}

func TestDatePickerHoldsTheMonthInBounds(t *testing.T) {
	p := dpProps()
	p.Today, p.Min, p.Max = "2026-01-15", "2026-03-01", "2027-02-10"
	out := string(DatePickerMonth(p, nil))
	hasAll(t, out, `data-hui-datepicker-grid="2026-03"`)
	hasAll(t, tagWith(out, `data-hui-datepicker-nav="next-year"`), `href="?month=2027-02"`)
	hasAll(t, tagWith(out, `data-hui-datepicker-nav="prev-month"`), `aria-disabled="true"`)
	for month, want := range map[string]string{"2025-06": "2026-03", "2030-01": "2027-02", "0000-01": "2026-03"} {
		p.Month = month
		hasAll(t, DatePickerMonth(p, nil), `data-hui-datepicker-grid="`+want+`"`)
	}
}

func TestDatePickerRangeGridIsMultiselectable(t *testing.T) {
	p := dpProps()
	p.Month = "2026-11"
	hasNone(t, DatePickerMonth(p, nil), "aria-multiselectable")
	p.Name, p.Range = "", &DateRange{StartName: "a", EndName: "b", Start: "2026-11-02", End: "2026-11-04"}
	out := string(DatePickerMonth(p, nil))
	hasAll(t, tagWith(out, `role="grid"`), `aria-multiselectable="true"`)
	hasAll(t, tagWith(out, `data-hui-date="2026-11-03"`), `aria-pressed="true"`)
}

func TestDatePickerFollowsTheLocale(t *testing.T) {
	p := dpProps()
	p.Month = "2026-11"
	p.Strings = DefaultStrings().ForRequest(i18n.WithContext(context.Background(), i18n.Locale{Tag: "fr"}))
	hasAll(t, DatePickerMonth(p, nil), `<th abbr="lundi" scope="col">lun.</th>`, `>novembre 2026<`)
	p.Strings = DefaultStrings().ForRequest(i18n.WithContext(context.Background(), i18n.Locale{Tag: "ar-EG"}))
	hasAll(t, DatePickerMonth(p, nil), `<span>١٢</span>`)
}

// --- MultiSelect ---

func TestMultiSelectRendersTheCheckboxGroup(t *testing.T) {
	h := renderMultiSelect(MultiSelectProps{Name: "langs", Label: "Pick languages", ID: "demo", Options: []MultiSelectOption{
		{Value: "go", Label: "Go", Selected: true},
		{Value: "cpp", Label: "C++"},
		{Value: "csharp", Label: "C Sharp", Disabled: true},
	}})
	hasAll(t, h,
		`data-hui-multiselect=""`, `data-hui-multiselect-chips=""`, `aria-live="polite"`,
		`data-hui-multiselect-placeholder="Choose…"`, `data-hui-multiselect-remove-label="Remove {{label}}"`,
		`data-hui-disclosure=""`, `<summary>Pick languages</summary>`, `role="group"`,
		`aria-label="Pick languages"`, `type="checkbox"`, `name="langs"`, `value="go"`,
		`id="demo-opt-0"`, `for="demo-opt-0"`, `checked`, `disabled`, `>C++<`,
	)
	if n := strings.Count(h, `name="langs"`); n != 3 {
		t.Errorf("name=langs count = %d, want 3", n)
	}
	if n := strings.Count(h, `type="checkbox"`); n != 3 {
		t.Errorf("checkbox count = %d, want 3", n)
	}
	hasNone(t, h, "data-hui-multiselect-chip=")
}

func TestMultiSelectSaysItsWordsThroughStrings(t *testing.T) {
	h := renderMultiSelect(MultiSelectProps{Name: "x", Label: "Choisir",
		Options: []MultiSelectOption{{Value: "a", Label: "A"}},
		Strings: &Strings{MultiSelectPlaceholder: "Aucun choisi", RemoveLabelled: "Retirer {{label}}"}})
	hasAll(t, h, `data-hui-multiselect-placeholder="Aucun choisi"`, `data-hui-multiselect-remove-label="Retirer {{label}}"`)
}

func TestMultiSelectPlaceholderPropWins(t *testing.T) {
	h := renderMultiSelect(MultiSelectProps{Name: "x", Label: "L", Placeholder: "No languages selected",
		Options: []MultiSelectOption{{Value: "a", Label: "A"}}})
	hasAll(t, h, `data-hui-multiselect-placeholder="No languages selected"`)
}

func TestMultiSelectOpenAttr(t *testing.T) {
	opts := []MultiSelectOption{{Value: "a", Label: "A"}}
	hasAll(t, renderMultiSelect(MultiSelectProps{Name: "x", Label: "L", Open: true, Options: opts}), `open=""`)
	hasNone(t, renderMultiSelect(MultiSelectProps{Name: "x", Label: "L", Options: opts}), `open=""`)
}

func TestMultiSelectIDScopeAndFallback(t *testing.T) {
	h := renderMultiSelect(MultiSelectProps{Name: "langs", Label: "L", Options: []MultiSelectOption{
		{Value: "C++", Label: "C plus plus"}, {Value: "C#", Label: "C sharp"},
	}})
	hasAll(t, h, `id="langs-opt-0"`, `id="langs-opt-1"`)
}

func TestMultiSelectScrubsCarriedLabels(t *testing.T) {
	h := renderMultiSelect(MultiSelectProps{Name: "x", Label: "L", Options: []MultiSelectOption{{Value: "a", Label: "Ev\r\nil<script>"}}})
	if strings.ContainsAny(h, "\r\n") {
		t.Errorf("control bytes reached the DOM:\n%q", h)
	}
	hasNone(t, h, "<script>")
}

func TestMultiSelectHostileValueAndPlaceholderAreScrubbed(t *testing.T) {
	h := renderMultiSelect(MultiSelectProps{Name: "x", Label: "L", Placeholder: "Pi\x00ck \"none\"",
		Options: []MultiSelectOption{{Value: "ev\r\nil\"<script>", Label: "A"}}})
	if strings.ContainsAny(h, "\r\n\x00") {
		t.Errorf("control bytes reached the DOM:\n%q", h)
	}
	hasNone(t, h, "<script>")
	hasAll(t, h, `value="evil&quot;&lt;script&gt;"`, `data-hui-multiselect-placeholder="Pick &quot;none&quot;"`)
}

func TestMultiSelectRefusesBrokenConfiguration(t *testing.T) {
	opts := []MultiSelectOption{{Value: "a", Label: "A"}}
	for _, tc := range []struct {
		name string
		p    MultiSelectProps
	}{
		{"no name", MultiSelectProps{Label: "L", Options: opts}},
		{"blank label", MultiSelectProps{Name: "x", Options: opts}},
		{"no options", MultiSelectProps{Name: "x", Label: "L"}},
		{"empty value", MultiSelectProps{Name: "x", Label: "L", Options: []MultiSelectOption{{Value: "", Label: "A"}}}},
		{"blank option label", MultiSelectProps{Name: "x", Label: "L", Options: []MultiSelectOption{{Value: "a", Label: " "}}}},
	} {
		mustRefuse(t, tc.name, func() { MultiSelect(tc.p, nil) })
	}
}

// --- Picker sweep contracts ---

func TestSweepPickersRangeSliderZeroLowIsHonoured(t *testing.T) {
	got := RangeSlider(RangeSliderProps{Name: "t", Label: "Temp", Min: -10, Max: 10, ValueLow: new(0), ValueHigh: new(5)}, nil)
	hasAll(t, got, `name="t-min" step="1" type="range" value="0"`)
}

func TestSweepPickersComboboxPickRefusals(t *testing.T) {
	isl := &Island{Endpoint: "/i", Signal: "s"}
	mustPanic(t, "Pick requires Island", func() {
		Combobox(ComboboxProps{ID: "c", Name: "q", Label: "C", Pick: &ComboboxPick{Name: "c_id"}, Options: []ComboboxOption{{Label: "a"}}}, nil)
	})
	mustPanic(t, "Pick requires Name", func() {
		Combobox(ComboboxProps{ID: "c", Name: "q", Label: "C", Island: isl, Pick: &ComboboxPick{}}, nil)
	})
	mustPanic(t, "Control.ID", func() {
		Combobox(ComboboxProps{ID: "c", Name: "q", Label: "C", Options: []ComboboxOption{{Label: "a"}}, Control: &FieldControl{ID: "other"}}, nil)
	})
}

func TestSweepPickersComboboxDisabledOptionIsNoLink(t *testing.T) {
	got := Combobox(ComboboxProps{ID: "c", Name: "q", Label: "C", Options: []ComboboxOption{{Label: "Docs", Href: "/docs", Disabled: true}}}, nil)
	hasNone(t, got, `href=`, `data-cui-push-state`)
	hasAll(t, got, `aria-disabled="true"`)
}

func TestSweepPickersMultiSelectRequiresDisclosureBehavior(t *testing.T) {
	e, ok := uiregistry.LookupBehavior(MultiSelectBehaviorName)
	if !ok || !slices.Contains(e.Requires, DisclosureBehaviorName) {
		t.Fatalf("%s does not require %s", MultiSelectBehaviorName, DisclosureBehaviorName)
	}
}

func TestSweepPickersMultiSelectUnfilledDisclosureIsOwned(t *testing.T) {
	got := MultiSelect(MultiSelectProps{Name: "l", Label: "L", Options: []MultiSelectOption{{Value: "a", Label: "A"}}}, nil)
	hasAll(t, got, `<details data-hui-disclosure="" data-cui-internal="">`)
}

func TestSweepPickersDatePickerMonthNavIsAnIsland(t *testing.T) {
	isl := Island{Endpoint: "/cal", Signal: "cal"}
	got := string(DatePicker(DatePickerProps{ID: "d", Label: "Due", Name: "due", Value: "2026-11-05", Month: "2026-11", Min: "2026-11-01", Island: isl}, nil))
	navs := regexp.MustCompile(`<a [^>]*data-hui-datepicker-nav="[^"]*"[^>]*>`).FindAllString(got, -1)
	if len(navs) != 4 {
		t.Fatalf("want 4 nav anchors, got %d", len(navs))
	}
	for _, a := range navs {
		hasNone(t, a, "aria-label", "data-cui-push-state")
		if strings.Contains(a, "href=") {
			hasAll(t, a, `data-cui-rpc-error-toast="`)
		}
	}
	hasAll(t, got, `<a aria-disabled="true" data-hui-datepicker-nav="prev-month">`, `aria-pressed="true" data-hui-date="2026-11-05" tabindex="0"`)
	later := DatePicker(DatePickerProps{ID: "d", Label: "Due", Name: "due", Month: "2027-03", Min: "2026-11-01", Island: isl}, nil)
	hasAll(t, later, `data-hui-datepicker-month-span="2026-11-01/2026-11-01/2026-11-30" data-hui-datepicker-nav="prev-year" href="?month=2026-11"`)
}

func TestSweepPickersDatePickerTabStopOrder(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		p          DatePickerProps
	}{
		{"today in the month", "2026-11-10", DatePickerProps{Today: "2026-11-10"}},
		{"the first pickable day", "2026-11-02", DatePickerProps{Today: "2026-10-05", Days: map[string]DateDay{"2026-11-01": {Disabled: true}}}},
		{"the selected day before today", "2026-11-20", DatePickerProps{Value: "2026-11-20", Today: "2026-11-10"}},
	} {
		got := sweepPickersDay(tc.p)
		hasAll(t, got, `data-hui-date="`+tc.want+`" tabindex="0"`)
		if n := strings.Count(got, `tabindex="0"`); n != 1 {
			t.Errorf("%s: %d tab stops, want 1", tc.name, n)
		}
	}
}

func TestSweepPickersDatePickerHalfRangeSelectsStartOnly(t *testing.T) {
	got := sweepPickersDay(DatePickerProps{Range: &DateRange{StartName: "a", EndName: "b", Start: "2026-11-10", End: "2026-11-05"}})
	if n := strings.Count(got, `aria-selected="true"`); n != 1 {
		t.Errorf("aria-selected count = %d, want 1", n)
	}
	hasAll(t, got, `<td aria-selected="true" data-hui-datepicker-range="start">`)
}

func TestSweepPickersDatePickerYearZeroMonthFallsBack(t *testing.T) {
	for _, month := range []string{"0000-01", "0000-01-01"} {
		hasAll(t, sweepPickersDay(DatePickerProps{Month: month, Value: "2026-05-09"}), `data-hui-datepicker-grid="2026-05"`)
	}
}

func TestSweepPickersDatePickerNoteDescribesItsDay(t *testing.T) {
	hasAll(t, sweepPickersDay(DatePickerProps{Days: map[string]DateDay{"2026-11-21": {Note: "2 left"}}}),
		`aria-describedby="d-note-2026-11-21"`, `id="d-note-2026-11-21"`)
}

func TestSweepPickersDatePickerReplaysColdClicks(t *testing.T) {
	e, ok := uiregistry.LookupBehavior(DatePickerBehaviorName)
	if !ok {
		t.Fatal("headless-datepicker is not registered")
	}
	for _, sel := range []string{"[data-hui-date]", "[data-hui-datepicker-nav]"} {
		if !slices.ContainsFunc(e.Interactions, func(i uiregistry.Interaction) bool { return i.Event == "click" && i.Selector == sel }) {
			t.Errorf("click on %s not replayed", sel)
		}
	}
}

func TestSweepPickersRepeaterActionIsSameOrigin(t *testing.T) {
	mustPanic(t, "same-origin", func() {
		Repeater(RepeaterProps{Name: "r", Action: "//evil.example/x", Island: Island{Endpoint: "/i", Signal: "s"}}, nil)
	})
}

func TestSweepPickersNumbersLoadsOnNumberSignals(t *testing.T) {
	e, ok := uiregistry.LookupBehavior(NumbersBehaviorName)
	if !ok || !slices.Equal(e.Markers, []string{`[data-cui-signal-mode="number"]`}) {
		t.Fatalf("headless-numbers markers = %+v", e)
	}
}

func TestSweepPickersRepeaterDefaultControlNames(t *testing.T) {
	got := Repeater(RepeaterProps{Name: "links", Items: []RepeaterItem{{}}}, nil)
	hasAll(t, got, `name="links_add"`, `name="links_remove"`, `name="links_add" type="submit" value="1"`)
}
