package headless

import (
	"slices"
	"strconv"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// Combobox parts.
const (
	PartComboboxForm    Part = "combobox-form"
	PartComboboxInput   Part = "combobox-input"
	PartComboboxListbox Part = "combobox-listbox"
	PartComboboxOption  Part = "combobox-option"
	PartComboboxEmpty   Part = "combobox-empty"
	PartComboboxStatus  Part = "combobox-status"
	PartComboboxMeta    Part = "combobox-meta"
)

// ComboboxOption is one row in the listbox.
type ComboboxOption struct {
	// ID is the option's stable id. Empty takes "<listboxID>-opt-<n>".
	ID string
	// Value is what a pick writes into the input. Empty takes Label.
	Value string
	// Label is the option's visible text. Required.
	Label string
	// Meta is secondary text beside the label (a path, a kind).
	Meta string
	// Href turns the option into an anchor; an unsafe one is dropped.
	Href string
	// Disabled removes the option from keyboard navigation.
	Disabled bool
}

// ComboboxPick is a picker's submitted value.
type ComboboxPick struct {
	// Name is the hidden input's form name. Required.
	Name string
	// Value is the picked option's value and Label the input's text; empty when none.
	Value, Label string
	// Form is the hidden input's form attribute, when not the enclosing form.
	Form string
}

// ComboboxProps configures the combobox.
type ComboboxProps struct {
	// ID is the input's id; the listbox takes "<ID>-listbox". Required.
	ID string
	// Name is the form-submit name on the input. Required.
	Name string
	// Label names the input. Required.
	Label string

	Placeholder string

	// Island is the endpoint that re-renders the listbox and its signal.
	Island *Island

	// NoScriptAction is the same-origin GET destination; required with Island.
	NoScriptAction string

	// Options is the initial list rendered in the listbox. Without Island it
	// is filtered client-side; with Island it renders at first paint until
	// the endpoint swaps in results.
	Options []ComboboxOption

	// EmptyHTML is the fallback listbox HTML rendered at first paint when
	// Options is empty.
	EmptyHTML render.HTML

	// Pick makes a picker inside a host form; it requires Island and refuses NoScriptAction.
	Pick *ComboboxPick

	// Control hands the input to a host Field, which labels and describes it.
	Control *FieldControl

	// DebounceMS is the input debounce. Zero takes 250; negative is refused.
	DebounceMS int

	// Inline lays the listbox out in flow, and Escape goes on to the surface around it.
	Inline bool

	// AutoHighlight makes the first enabled option active whenever the listbox
	// opens or receives island results, so Enter activates the top match.
	AutoHighlight bool

	// FetchOnFocus dispatches input when the input gains focus with an empty
	// listbox, asking the island endpoint for initial suggestions. Requires Island.
	FetchOnFocus bool

	// EmptyText is the non-clickable message shown when filtering or searching
	// yields no matches. Empty falls back to Strings.ComboboxNoResults ("No matches").
	EmptyText string

	ExtraAttrs html.Attrs

	Parts   Parts
	Strings *Strings
}

func checkComboboxProps(p ComboboxProps) {
	requireNonEmpty("Combobox", "ID", p.ID, "the listbox is paired to the input by it")
	requireNonEmpty("Combobox", "Name", p.Name, "the no-script form submits the query under it")
	checkLabel("Combobox", "Label", p.Label)
	checkComboboxSources(p)
	if p.NoScriptAction != "" {
		checkSameOrigin("Combobox", "NoScriptAction", p.NoScriptAction)
	}
	checkNonNegative("Combobox", "DebounceMS", p.DebounceMS, "a negative debounce fires before the keystroke")
}

func checkComboboxSources(p ComboboxProps) {
	if p.Pick != nil {
		if p.Island == nil {
			panic("headless: Combobox Pick requires Island — a picker searches the server")
		}
		if p.NoScriptAction != "" {
			panic("headless: Combobox Pick refuses NoScriptAction — its form would nest inside the host form the picker submits with")
		}
		requireNonEmpty("Combobox Pick", "Name", p.Pick.Name, "the hidden input submits the picked value under it")
	}
	if p.Island == nil && p.FetchOnFocus {
		panic("headless: Combobox FetchOnFocus requires Island — a static combobox already has its options")
	}
	if p.Island == nil && len(p.Options) == 0 {
		panic("headless: Combobox requires Island or Options — a combobox whose results come from nowhere is a text field")
	}
	if p.Island != nil {
		p.Island.check()
		if p.NoScriptAction == "" && p.Pick == nil {
			panic("headless: Combobox requires NoScriptAction when Island is set — a reader without script must still reach the results")
		}
	}
}

func comboboxInputAttrs(p ComboboxProps, listboxID string) html.Attrs {
	attrs := Flag(Flag(Flag(Mark(kv(
		"type", "text", "id", p.ID, "name", p.Name, "role", "combobox",
		"aria-autocomplete", "list", "aria-controls", listboxID, "aria-expanded", "false",
		"autocomplete", "off", "spellcheck", "false",
		"placeholder", scrubControlBytes(p.Placeholder),
	), "data-hui-combobox-input"), "data-hui-combobox-inline", p.Inline),
		"data-hui-combobox-auto-highlight", p.AutoHighlight),
		"data-hui-combobox-fetch-on-focus", p.FetchOnFocus)
	applyComboboxControl(attrs, p.ID, p.Control)
	if p.Pick != nil {
		attrs["form"] = p.ID + "-search"
		attrs["value"] = scrubControlBytes(p.Pick.Label)
	}
	return attrs
}

func applyComboboxControl(attrs html.Attrs, id string, c *FieldControl) {
	if c == nil {
		return
	}
	if c.ID != id {
		panic("headless: Combobox Control.ID " + c.ID + " is not the input's ID " + id + " — the field's label would name nothing")
	}
	putKV(attrs, "aria-describedby", c.DescribedBy)
	if c.Invalid {
		attrs["aria-invalid"] = "true"
	}
	if c.Required {
		attrs["aria-required"] = "true"
	}
}

func comboboxCarrierAttrs(p ComboboxProps, w *Strings, debounce int) html.Attrs {
	if p.Island == nil {
		return html.Attrs{}
	}
	return Mark(kv(
		"data-cui-rpc", p.Island.Endpoint, "data-cui-rpc-method", "POST",
		"data-cui-rpc-trigger", "input", "data-cui-rpc-debounce-ms", strconv.Itoa(debounce),
		"data-cui-rpc-signal", p.Island.Signal, "data-hui-combobox-loading", w.ComboboxLoading,
	), "data-hui-combobox-loader")
}

func comboboxListbox(b Box, p ComboboxProps, w *Strings, listboxID string) (html.Attrs, []render.HTML) {
	attrs := Mark(kv(
		"id", listboxID, "role", "listbox",
		"aria-label", scrubControlBytes(p.Label)+" "+w.ComboboxResultsLabel,
		"data-hui-combobox-count", w.ComboboxResultCount,
	), "data-hui-combobox-listbox", "hidden")
	if p.Island != nil {
		putKV(attrs, "data-cui-signal", p.Island.Signal, "data-cui-signal-mode", "html")
	} else {
		Mark(attrs, "data-hui-combobox-static")
	}
	rows := make([]render.HTML, 0, len(p.Options))
	for _, o := range p.Options {
		rows = append(rows, comboboxOptionEl(b, o, p.Pick != nil, false))
	}
	if len(rows) == 0 && p.EmptyHTML != "" {
		rows = append(rows, p.EmptyHTML)
	}
	return attrs, rows
}

func comboboxPickInput(pick *ComboboxPick) render.HTML {
	return render.VoidTag("input", Internal(Mark(kv("type", "hidden", "name", pick.Name, "value", pick.Value, "form", pick.Form), "data-hui-combobox-value")))
}

// Combobox renders the search input with its listbox.
func Combobox(p ComboboxProps, s Classes) render.HTML {
	ensureComboboxBehavior()
	checkComboboxProps(p)
	w := p.Strings.readOnly()
	debounce := p.DebounceMS
	if debounce == 0 {
		debounce = 250
	}
	listboxID := p.ID + "-listbox"
	p.Options = slices.Clone(p.Options)
	checkNoDuplicateIDs("Combobox", deriveOptionIDs(listboxID, p.Options))

	b := p.Parts.Box(s)
	wrapped := p.NoScriptAction != ""
	noResults := orDefault(scrubControlBytes(p.EmptyText), w.ComboboxNoResults)
	carrierAttrs := internalIf(!wrapped, comboboxCarrierAttrs(p, w, debounce))
	listboxAttrs, rows := comboboxListbox(b, p, w, listboxID)
	listboxAttrs = internalIf(!wrapped, listboxAttrs)
	statusAttrs := internalIf(!wrapped, Mark(kv("role", "status", "data-hui-combobox-no-results", noResults), "data-hui-combobox-status"))
	emptyAttrs := internalIf(!wrapped, Mark(kv("aria-hidden", "true"), "data-hui-combobox-empty", "hidden"))

	var body []render.HTML
	if p.Control == nil {
		body = append(body, b.El("label", PartLabel, internalIf(!wrapped, kv("for", p.ID)), render.Text(scrubControlBytes(p.Label))))
	}
	if p.Pick != nil {
		body = append(body, comboboxPickInput(p.Pick))
	}
	body = append(body,
		b.El("div", PartComboboxForm, carrierAttrs, b.El("input", PartComboboxInput, comboboxInputAttrs(p, listboxID))),
		b.El("ul", PartComboboxListbox, listboxAttrs, rows...),
		b.El("p", PartComboboxEmpty, emptyAttrs, render.Text(noResults)),
		b.El("span", PartComboboxStatus, statusAttrs, render.HTML("")),
	)

	root := internalIf(wrapped, Flag(Mark(Safe(p.ExtraAttrs, "role"), "data-hui-combobox"), "data-hui-combobox-pick", p.Pick != nil))
	inner := b.El("div", PartRoot, root, body...)
	if wrapped {
		return b.El("form", PartComboboxForm, kv("action", p.NoScriptAction, "method", "GET", "role", "none"), inner)
	}
	return inner
}

// ComboboxRows renders the option rows an island endpoint answers for
// the listbox listboxID, ids "<listboxID>-opt-<n>" unless set.
func ComboboxRows(listboxID string, opts []ComboboxOption, s Classes) render.HTML {
	b := Parts{}.Box(s)
	opts = slices.Clone(opts)
	rows := make([]render.HTML, 0, len(opts))
	checkNoDuplicateIDs("ComboboxRows", deriveOptionIDs(listboxID, opts))
	for _, o := range opts {
		rows = append(rows, comboboxOptionEl(b, o, true, true))
	}
	return render.Join(rows...)
}

// deriveOptionIDs fills each option's empty ID as "<listboxID>-opt-<i>",
// refuses a broken ID and returns the ids in order; Combobox and its
// island answer derive them the same way or the rows stop matching.
func deriveOptionIDs(listboxID string, opts []ComboboxOption) []string {
	ids := make([]string, 0, len(opts))
	for i := range opts {
		if opts[i].ID == "" {
			opts[i].ID = listboxID + "-opt-" + strconv.Itoa(i)
		}
		checkFragmentID("Combobox option", "ID", opts[i].ID)
		ids = append(ids, opts[i].ID)
	}
	return ids
}

func comboboxOptionEl(b Box, o ComboboxOption, labelled, root bool) render.HTML {
	attrs := kv("id", o.ID, "role", "option", "data-value", scrubControlBytes(orDefault(o.Value, o.Label)))
	if labelled {
		attrs["data-label"] = scrubControlBytes(o.Label)
	}
	if o.Disabled {
		attrs["aria-disabled"] = "true"
	}
	href := urlsafe.Clean(o.Href, urlsafe.Anchor)
	linked := href != "" && !o.Disabled
	if linked {
		putKV(attrs, "data-cui-push-state", href, "href", href, "tabindex", "-1")
	}
	own := internalIf(root && !linked, nil)
	kids := []render.HTML{b.El("span", PartText, own, render.Text(scrubControlBytes(o.Label)))}
	if o.Meta != "" {
		kids = append(kids, b.El("span", PartComboboxMeta, own, render.Text(scrubControlBytes(o.Meta))))
	}
	if linked {
		return render.Tag("li", internalIf(!root, kv("role", "none")), b.El("a", PartComboboxOption, internalIf(root, attrs), kids...))
	}
	return b.El("li", PartComboboxOption, attrs, kids...)
}

func registerSpec_combobox_1() {
	registerBuiltin(Spec{
		Name: "Combobox",
		Anatomy: []Part{PartRoot, PartLabel, PartComboboxForm, PartComboboxInput,
			PartComboboxListbox, PartComboboxOption, PartComboboxEmpty, PartComboboxStatus, PartText, PartComboboxMeta},
		Hooks: []string{"data-hui-combobox", "data-hui-combobox-input",
			"data-hui-combobox-listbox", "data-hui-combobox-static",
			"data-hui-combobox-loader", "data-hui-combobox-empty", "data-hui-combobox-status",
			"data-hui-combobox-count", "data-hui-combobox-no-results",
			"data-hui-combobox-loading", "data-hui-combobox-pick",
			"data-hui-combobox-value", "data-hui-combobox-inline",
			"data-hui-combobox-auto-highlight", "data-hui-combobox-fetch-on-focus"},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return Combobox(ComboboxProps{ID: "q", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Docs"}, {Label: "Examples"}}, Parts: parts}, s)
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("a static combobox", "the options are real content the server rendered, the input owns the keyboard, and no script is needed to read the list",
					Combobox(ComboboxProps{ID: "q", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Docs", Meta: "/docs"}, {Label: "Examples", Href: "/examples"}}}, s)),
				specCase("an island combobox", "the results region is bound to the island's signal, and the no-script path is the same-origin GET form wrapping the whole combobox",
					Combobox(ComboboxProps{ID: "site-q", Name: "q", Label: "Search", Island: &Island{Endpoint: "/island/search", Signal: "search"}, NoScriptAction: "/search"}, s)),
				specCase("a picker", "the search input is detached from the host form and a hidden input submits the picked value, so a picker sits inside a record form",
					Combobox(ComboboxProps{ID: "f-customer", Name: "q", Label: "Customer", Island: &Island{Endpoint: "/api/invoices/_options/customer_id", Signal: "pick-customer"}, Pick: &ComboboxPick{Name: "customer_id", Value: "c1", Label: "Ada"}, Options: []ComboboxOption{{Value: "c1", Label: "Ada"}}}, s)),
				specCase("an inline combobox", "the listbox is the surface's own content, a command palette's result list, so Escape goes on to close the dialog instead of stopping at the list",
					Combobox(ComboboxProps{ID: "cmd", Name: "q", Label: "Commands", Inline: true, Options: []ComboboxOption{{Label: "New invoice"}}}, s)),
				specCase("an auto-highlighted island combobox", "FetchOnFocus asks the island for initial suggestions on focus and AutoHighlight makes the first enabled option active on each result set",
					Combobox(ComboboxProps{ID: "quick", Name: "q", Label: "Quick open", Inline: true, AutoHighlight: true, FetchOnFocus: true, Island: &Island{Endpoint: "/island/quick", Signal: "quick"}, NoScriptAction: "/search"}, s)),
			}
		},
	})
	registerBuiltin(Spec{
		Name:    "ComboboxRows",
		Anatomy: []Part{PartComboboxOption, PartText, PartComboboxMeta},
		Cases: func(k Kit) []Case {
			return []Case{specCase("an island answer",
				"the rows an endpoint swaps into a listbox carry the listbox's ids and each label a picker writes back",
				render.Tag("ul", map[string]string{"role": "listbox", "id": "f-listbox", "aria-label": "Customers"},
					ComboboxRows("f-listbox", []ComboboxOption{{Value: "c1", Label: "Ada", Meta: "ada@example.com"}}, k.Classes)))}
		},
	})
}
