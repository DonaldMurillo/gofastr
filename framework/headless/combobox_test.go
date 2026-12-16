package headless

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
)

func renderCombobox(p ComboboxProps) string { return string(Combobox(p, nil)) }

// Two comboboxes sharing one options slice each derive their own
// option ids: a render never writes its ids into the caller's slice.
func TestComboboxSharedOptionsKeepOwnIDs(t *testing.T) {
	opts := []ComboboxOption{{Label: "Docs"}}
	a := renderCombobox(ComboboxProps{ID: "a", Name: "a", Label: "A", Options: opts})
	b := renderCombobox(ComboboxProps{ID: "b", Name: "b", Label: "B", Options: opts})
	if !strings.Contains(a, `id="a-listbox-opt-0"`) || !strings.Contains(b, `id="b-listbox-opt-0"`) {
		t.Errorf("a shared options slice carried one render's ids into the next:\n%s\n%s", a, b)
	}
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
	for _, want := range []string{
		`<input aria-autocomplete="list" aria-controls="q-listbox" aria-expanded="false" autocomplete="off" data-hui-combobox-input="" id="q" name="q" role="combobox"`,
		`<ul aria-label="Search results" data-cui-internal="" data-hui-combobox-count="{{n}} results" data-hui-combobox-listbox="" data-hui-combobox-static="" hidden="" id="q-listbox" role="listbox">`,
		`<li data-value="Docs" id="q-listbox-opt-0" role="option"><span>Docs</span><span>/docs</span></li>`,
		`<a data-cui-push-state="/examples" data-value="Examples" href="/examples" id="q-listbox-opt-1" role="option" tabindex="-1">`,
		`<li data-value="ex" id="q-listbox-opt-2" role="option">`,
		`<span data-cui-internal="" data-hui-combobox-no-results="No matches" data-hui-combobox-status="" role="status">`,
		`<label data-cui-internal="" for="q">Search</label>`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("combobox missing %q:\n%s", want, h)
		}
	}
	// The input keeps focus; the listbox is linked but never a stop.
	if strings.Contains(h, `tabindex`+"=") {
		if !strings.Contains(h, `tabindex="-1"`) {
			t.Errorf("the listbox or its rows joined the tab order:\n%s", h)
		}
	}
}

func TestComboboxIslandRendersRPCAndNoScriptForm(t *testing.T) {
	h := renderCombobox(ComboboxProps{ID: "sq", Name: "q", Label: "Search",
		Island:         &Island{Endpoint: "/island/search", Signal: "search"},
		NoScriptAction: "/search"})
	for _, want := range []string{
		`<form action="/search" method="GET" role="none">`,
		`data-cui-rpc="/island/search" data-cui-rpc-debounce-ms="250" data-cui-rpc-method="POST" data-cui-rpc-signal="search" data-cui-rpc-trigger="input" data-hui-combobox-loader="" data-hui-combobox-loading="Loading…"`,
		`data-cui-signal="search" data-cui-signal-mode="html" data-hui-combobox-count="{{n}} results" data-hui-combobox-listbox=""`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("island combobox missing %q:\n%s", want, h)
		}
	}
	// A custom debounce travels; a custom action URL that is
	// cross-origin is refused at render.
	fast := renderCombobox(ComboboxProps{ID: "sq", Name: "q", Label: "S",
		Island: &Island{Endpoint: "/i", Signal: "s"}, NoScriptAction: "/s", DebounceMS: 50})
	if !strings.Contains(fast, `data-cui-rpc-debounce-ms="50"`) {
		t.Errorf("the custom debounce never travelled:\n%s", fast)
	}
}

func TestComboboxUnsafeOptionHrefDropsNavAffordance(t *testing.T) {
	h := renderCombobox(ComboboxProps{ID: "q", Name: "q", Label: "S", Options: []ComboboxOption{
		{Label: "Evil", Href: "javascript:alert(1)"},
	}})
	if strings.Contains(h, "data-cui-push-state") {
		t.Errorf("an unsafe option href kept its navigation affordance:\n%s", h)
	}
	if !strings.Contains(h, `data-value="Evil"`) {
		t.Errorf("the option itself must survive (the pick still fills the input):\n%s", h)
	}
}

func TestComboboxRefusesBrokenConfiguration(t *testing.T) {
	cases := []struct {
		name string
		p    ComboboxProps
	}{
		{"no id", ComboboxProps{Name: "q", Label: "S", Options: []ComboboxOption{{Label: "a"}}}},
		{"no name", ComboboxProps{ID: "q", Label: "S", Options: []ComboboxOption{{Label: "a"}}}},
		{"whitespace-only label", ComboboxProps{ID: "q", Name: "q", Label: "   ", Options: []ComboboxOption{{Label: "a"}}}},
		{"no island and no options", ComboboxProps{ID: "q", Name: "q", Label: "S"}},
		{"island without no-script action", ComboboxProps{ID: "q", Name: "q", Label: "S",
			Island: &Island{Endpoint: "/i", Signal: "s"}}},
		{"island with # action", ComboboxProps{ID: "q", Name: "q", Label: "S",
			Island: &Island{Endpoint: "/i", Signal: "s"}, NoScriptAction: "#"}},
		{"cross-origin action", ComboboxProps{ID: "q", Name: "q", Label: "S",
			Island: &Island{Endpoint: "/i", Signal: "s"}, NoScriptAction: "//evil.example/x"}},
		{"partial island", ComboboxProps{ID: "q", Name: "q", Label: "S",
			Island: &Island{Endpoint: "/i"}, NoScriptAction: "/s"}},
		{"negative debounce", ComboboxProps{ID: "q", Name: "q", Label: "S", DebounceMS: -1,
			Options: []ComboboxOption{{Label: "a"}}}},
		{"duplicate option ids", ComboboxProps{ID: "q", Name: "q", Label: "S", Options: []ComboboxOption{
			{ID: "dup", Label: "a"}, {ID: "dup", Label: "b"},
		}}},
	}
	for _, tc := range cases {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: rendering should have been refused", tc.name)
				}
			}()
			Combobox(tc.p, nil)
		}()
	}
}

func TestComboboxScrubbedCarriedStrings(t *testing.T) {
	h := renderCombobox(ComboboxProps{ID: "q", Name: "q", Label: "Sea\r\nrch", Placeholder: "Find\r\ndocs",
		Options: []ComboboxOption{{Label: "Do\r\ncs"}}})
	for _, want := range []string{
		`<label data-cui-internal="" for="q">Search</label>`,
		`placeholder="Finddocs"`,
		`<span>Docs</span>`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("carried text was not scrubbed into %q:\n%s", want, h)
		}
	}
}

// Pick mode: the input searches and a hidden input carries the picked
// value. The search input is detached from any host form (its form
// attribute names no form), so only the hidden value submits; the
// first rows ride the island listbox without the static marker, and
// there is no no-script form to nest inside the host form.
func TestComboboxPickRendersHiddenValue(t *testing.T) {
	h := renderCombobox(ComboboxProps{ID: "f-customer", Name: "q", Label: "Customer",
		Island:  &Island{Endpoint: "/api/invoices/_options/customer_id", Signal: "pick-customer"},
		Pick:    &ComboboxPick{Name: "customer_id", Value: "c1", Label: "Ada"},
		Options: []ComboboxOption{{Value: "c1", Label: "Ada"}, {Value: "c2", Label: "Grace"}},
	})
	for _, want := range []string{
		`<input data-cui-internal="" data-hui-combobox-value="" name="customer_id" type="hidden" value="c1">`,
		`form="f-customer-search"`,
		`value="Ada"`,
		`data-hui-combobox-pick=""`,
		`data-cui-rpc="/api/invoices/_options/customer_id"`,
		`<li data-label="Grace" data-value="c2" id="f-customer-listbox-opt-1" role="option">`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("pick combobox missing %q:\n%s", want, h)
		}
	}
	for _, bad := range []string{"<form", "data-hui-combobox-static"} {
		if strings.Contains(h, bad) {
			t.Errorf("pick combobox carries %q:\n%s", bad, h)
		}
	}
	withForm := renderCombobox(ComboboxProps{ID: "f-ext", Name: "q", Label: "Customer",
		Island: &Island{Endpoint: "/o", Signal: "s"},
		Pick:   &ComboboxPick{Name: "customer_id", Value: "c1", Label: "Ada", Form: "outer"},
	})
	if !strings.Contains(withForm, `form="outer"`) {
		t.Errorf("pick hidden input dropped Pick.Form:\n%s", withForm)
	}
	// A pick with a no-script form would nest a form in its host.
	defer func() {
		if recover() == nil {
			t.Fatal("a pick combobox with a NoScriptAction did not panic")
		}
	}()
	renderCombobox(ComboboxProps{ID: "f", Name: "q", Label: "C",
		Island: &Island{Endpoint: "/o", Signal: "s"}, NoScriptAction: "/x",
		Pick: &ComboboxPick{Name: "c"}})
}

// ComboboxRows renders an island answer's rows with the listbox's ids.
func TestComboboxRows(t *testing.T) {
	h := string(ComboboxRows("f-listbox", []ComboboxOption{{Value: "c1", Label: "Ada"}, {Label: "More", Disabled: true}}, nil))
	for _, want := range []string{
		`<li data-label="Ada" data-value="c1" id="f-listbox-opt-0" role="option">`,
		`aria-disabled="true"`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("rows missing %q:\n%s", want, h)
		}
	}
}

func TestComboboxEmptyTextRendersSiblingAndStatusHook(t *testing.T) {
	def := renderCombobox(ComboboxProps{ID: "q", Name: "q", Label: "Search",
		Options: []ComboboxOption{{Label: "Card"}}})
	for _, want := range []string{
		`<p aria-hidden="true" data-cui-internal="" data-hui-combobox-empty="" hidden="">No matches</p>`,
		`data-hui-combobox-no-results="No matches"`,
	} {
		if !strings.Contains(def, want) {
			t.Errorf("default combobox missing %q:\n%s", want, def)
		}
	}
	custom := renderCombobox(ComboboxProps{ID: "q", Name: "q", Label: "Search",
		EmptyText: "Nothing matched\r\nthat query",
		Options:   []ComboboxOption{{Label: "Card"}}})
	for _, want := range []string{
		`<p aria-hidden="true" data-cui-internal="" data-hui-combobox-empty="" hidden="">Nothing matchedthat query</p>`,
		`data-hui-combobox-no-results="Nothing matchedthat query"`,
	} {
		if !strings.Contains(custom, want) {
			t.Errorf("custom EmptyText combobox missing %q:\n%s", want, custom)
		}
	}
}

func TestComboboxIslandSeedsInitialOptions(t *testing.T) {
	h := renderCombobox(ComboboxProps{
		ID:             "hub",
		Name:           "q",
		Label:          "Jump",
		Island:         &Island{Endpoint: "/api/search", Signal: "hub-res"},
		NoScriptAction: "/search",
		Options:        []ComboboxOption{{Label: "Dashboard", Href: "/dashboard"}},
		Inline:         true,
	})
	for _, want := range []string{
		`data-cui-rpc="/api/search"`,
		`data-cui-signal="hub-res"`,
		`data-cui-signal-mode="html"`,
		`data-value="Dashboard"`,
		`href="/dashboard"`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("island combobox with initial options missing %q:\n%s", want, h)
		}
	}
	if strings.Contains(h, "data-hui-combobox-static") {
		t.Errorf("island combobox with initial options should not carry static filter hook:\n%s", h)
	}
}

func TestComboboxEmptyHTMLFallback(t *testing.T) {
	empty := render.HTML(`<li role="option" aria-disabled="true">Start typing</li>`)
	h := renderCombobox(ComboboxProps{
		ID:             "empty",
		Name:           "q",
		Label:          "Search",
		Island:         &Island{Endpoint: "/api/search", Signal: "res"},
		NoScriptAction: "/search",
		EmptyHTML:      empty,
	})
	if !strings.Contains(h, string(empty)) {
		t.Errorf("empty island combobox did not render EmptyHTML:\n%s", h)
	}
	withOpts := renderCombobox(ComboboxProps{
		ID:             "filled",
		Name:           "q",
		Label:          "Search",
		Island:         &Island{Endpoint: "/api/search", Signal: "res"},
		NoScriptAction: "/search",
		Options:        []ComboboxOption{{Label: "Home", Href: "/"}},
		EmptyHTML:      empty,
	})
	if strings.Contains(withOpts, "Start typing") {
		t.Errorf("Options should suppress EmptyHTML:\n%s", withOpts)
	}
}

func TestComboboxControlAttrs(t *testing.T) {
	full := renderCombobox(ComboboxProps{
		ID:      "fld",
		Name:    "q",
		Label:   "Search",
		Options: []ComboboxOption{{Label: "Docs"}},
		Control: &FieldControl{ID: "fld", DescribedBy: "fld-hint", Invalid: true, Required: true},
	})
	for _, want := range []string{`aria-describedby="fld-hint"`, `aria-invalid="true"`, `aria-required="true"`} {
		if !strings.Contains(full, want) {
			t.Errorf("controlled combobox missing %q:\n%s", want, full)
		}
	}
	plain := renderCombobox(ComboboxProps{
		ID:      "fld2",
		Name:    "q",
		Label:   "Search",
		Options: []ComboboxOption{{Label: "Docs"}},
		Control: &FieldControl{ID: "fld2"},
	})
	for _, bad := range []string{`aria-describedby=`, `aria-invalid=`, `aria-required=`} {
		if strings.Contains(plain, bad) {
			t.Errorf("plain controlled combobox unexpectedly emitted %q:\n%s", bad, plain)
		}
	}
}
