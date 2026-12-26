package ui

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

// TestSearchInputActionVariantKeepsBoxStyle pins #239: with Action set,
// WrapHTML injects data-cui-comp into the <search> (the outermost tag),
// so every rule keyed on the marker attribute as an ANCESTOR stops
// matching the label — the box shell landed on the form and the label
// lost all styling. The shell must key on the .fui-search class,
// which the label carries in both variants.
func TestSearchInputActionVariantKeepsBoxStyle(t *testing.T) {
	t.Parallel()
	h := SearchInput(SearchInputConfig{Name: "q", ID: "q", Action: "/search"})
	root := string(h)[:strings.Index(string(h), ">")+1]
	if !strings.Contains(root, "<search") || !strings.Contains(root, `data-cui-comp="ui-search-input"`) {
		t.Fatalf("action variant root should be the marked <search> landmark:\n%s", root)
	}
	css := searchInputCSS(style.Theme{})
	if !strings.Contains(css, ".fui-search {") {
		t.Errorf("shell rule must key on the .fui-search class (the label), which exists in both variants:\n%s", css)
	}
	if strings.Contains(css, `[data-cui-comp="ui-search-input"] `) {
		t.Errorf("marker-attribute descendant selectors cannot match in the Action variant (the form carries the marker):\n%s", css)
	}
	if !strings.Contains(css, ".fui-search__form {") {
		t.Errorf("form rule must be a plain class rule (the form IS the marked element):\n%s", css)
	}
}

func TestSearchInputSubmitButton(t *testing.T) {
	t.Parallel()
	h := string(SearchInput(SearchInputConfig{Name: "q", ID: "q", Action: "/search", SubmitLabel: "Find <it>"}))
	if !strings.Contains(h, `type="submit"`) || !strings.Contains(h, "Find &lt;it&gt;") || strings.Index(h, "</label>") > strings.Index(h, `type="submit"`) {
		t.Errorf("the submit button should follow the field's label, inside the form:\n%s", h)
	}
	if strings.Contains(string(SearchInput(SearchInputConfig{Name: "q", ID: "q", Action: "/search"})), `type="submit"`) {
		t.Error("no SubmitLabel should mean no button")
	}
	defer func() {
		if recover() == nil {
			t.Fatal("SubmitLabel without Action should panic")
		}
	}()
	SearchInput(SearchInputConfig{Name: "q", ID: "q", SubmitLabel: "Search"})
}

func TestSearchInputRequiresName(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("SearchInput without Name should panic")
		}
	}()
	SearchInput(SearchInputConfig{ID: "q"})
}

func TestSearchInputRequiresID(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("SearchInput without ID should panic")
		}
	}()
	SearchInput(SearchInputConfig{Name: "q"})
}

func TestSearchInputEmitsTypeSearch(t *testing.T) {
	t.Parallel()
	h := string(SearchInput(SearchInputConfig{Name: "q", ID: "q"}))
	if !strings.Contains(h, `type="search"`) {
		t.Errorf("expected type=search:\n%s", h)
	}
	if !strings.Contains(h, `name="q"`) {
		t.Errorf("expected name=q:\n%s", h)
	}
	if !strings.Contains(h, `id="q"`) {
		t.Errorf("expected id=q:\n%s", h)
	}
}

func TestSearchInputDefaultPlaceholder(t *testing.T) {
	t.Parallel()
	h := string(SearchInput(SearchInputConfig{Name: "q", ID: "q"}))
	if !strings.Contains(h, `placeholder="Search..."`) {
		t.Errorf("expected default placeholder:\n%s", h)
	}
}

func TestSearchInputCustomPlaceholder(t *testing.T) {
	t.Parallel()
	h := string(SearchInput(SearchInputConfig{
		Name: "q", ID: "q", Placeholder: "Find users...",
	}))
	if !strings.Contains(h, `placeholder="Find users..."`) {
		t.Errorf("expected custom placeholder:\n%s", h)
	}
}

func TestSearchInputHasAriaLabel(t *testing.T) {
	t.Parallel()
	h := string(SearchInput(SearchInputConfig{Name: "q", ID: "q"}))
	if !strings.Contains(h, `aria-label="Search"`) {
		t.Errorf("expected aria-label=Search:\n%s", h)
	}
}

func TestSearchInputEmitsSearchIcon(t *testing.T) {
	t.Parallel()
	h := string(SearchInput(SearchInputConfig{Name: "q", ID: "q"}))
	if !strings.Contains(h, "fui-search__icon") {
		t.Errorf("expected search icon:\n%s", h)
	}
}

func TestSearchInputEmitsClearButton(t *testing.T) {
	t.Parallel()
	h := string(SearchInput(SearchInputConfig{Name: "q", ID: "q"}))
	if !strings.Contains(h, "fui-search__clear") {
		t.Errorf("expected clear button:\n%s", h)
	}
	if !strings.Contains(h, `aria-label="Clear search"`) {
		t.Errorf("expected aria-label Clear search:\n%s", h)
	}
}

func TestSearchInputWithoutActionNoForm(t *testing.T) {
	t.Parallel()
	h := string(SearchInput(SearchInputConfig{Name: "q", ID: "q"}))
	if strings.Contains(h, `<form`) {
		t.Errorf("no Action should not wrap in form:\n%s", h)
	}
}

func TestSearchInputWithActionWrapsForm(t *testing.T) {
	t.Parallel()
	h := string(SearchInput(SearchInputConfig{
		Name: "q", ID: "q", Action: "/search",
	}))
	if !strings.Contains(h, `<form`) {
		t.Errorf("Action set should wrap in form:\n%s", h)
	}
	if !strings.Contains(h, `<search class="fui-search__landmark" data-cui-comp="ui-search-input"><form action="/search" class="fui-search__form" data-cui-internal=""`) {
		t.Errorf("expected the form inside a <search> landmark:\n%s", h)
	}
	if strings.Contains(h, `role="search"`) {
		t.Errorf("the <search> element is the landmark; role=search is redundant:\n%s", h)
	}
	if !strings.Contains(h, `action="/search"`) {
		t.Errorf("expected action=/search:\n%s", h)
	}
	if !strings.Contains(h, `method="GET"`) {
		t.Errorf("expected default method=GET:\n%s", h)
	}
}

// A-1: Clear button must be keyboard-reachable (WCAG 2.1.1).
// tabindex="-1" removes it from tab order. Keyboard users can never activate it.
func TestSearchInputClearButtonKeyboardReachable(t *testing.T) {
	t.Parallel()
	h := string(SearchInput(SearchInputConfig{Name: "q", ID: "q"}))
	if strings.Contains(h, `tabindex="-1"`) {
		t.Errorf("clear button must not have tabindex=-1 (keyboard unreachable):\n%s", h)
	}
}

func TestSearchInputCustomMethod(t *testing.T) {
	t.Parallel()
	h := string(SearchInput(SearchInputConfig{
		Name: "q", ID: "q", Action: "/search", Method: "POST",
	}))
	if !strings.Contains(h, `method="POST"`) {
		t.Errorf("expected method=POST:\n%s", h)
	}
}

// K-1: SearchInput must validate Method, same as D-1 for Form.
func TestSearchInputPanicOnInvalidMethod(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("SearchInput with invalid Method should panic")
		}
	}()
	SearchInput(SearchInputConfig{Name: "q", ID: "q", Action: "/s", Method: "DELETE"})
}

// ExtraAttrs land on the <input>, sanitized (#262): type/name keep
// framework values, but "value" must stay caller-settable — the
// resource UI prefills the current search term through it.
func TestSearchInputExtraAttrsSanitizedValuePasses(t *testing.T) {
	t.Parallel()
	h := SearchInput(SearchInputConfig{
		Name: "q", ID: "q", Class: "mine",
		ExtraAttrs: map[string]string{
			"data-test": "hook", "value": "needle", "type": "hidden", "Name": "evil",
		},
	})
	input := extraAttrsOpeningTag(t, string(h), "input")
	for _, banned := range []string{"hidden", "evil"} {
		if strings.Contains(input, banned) {
			t.Errorf("owned attr overridden by ExtraAttrs (%q):\n%s", banned, input)
		}
	}
	for _, want := range []string{
		`data-test="hook"`, `value="needle"`, `type="search"`, `name="q"`, `id="q"`,
	} {
		if !strings.Contains(input, want) {
			t.Errorf("input missing %q:\n%s", want, input)
		}
	}
}

func TestSearchInputTypedValueAndLabel(t *testing.T) {
	t.Parallel()
	h := SearchInput(SearchInputConfig{
		Name: "q", ID: "q", Value: "invoice", Label: "Filter invoices",
		ExtraAttrs: map[string]string{"value": "ignored", "aria-label": "ignored-label"},
	})
	input := extraAttrsOpeningTag(t, string(h), "input")
	for _, want := range []string{`value="invoice"`, `aria-label="Filter invoices"`} {
		if !strings.Contains(input, want) {
			t.Errorf("input missing %q:\n%s", want, input)
		}
	}
	for _, banned := range []string{"ignored"} {
		if strings.Contains(input, banned) {
			t.Errorf("typed Value/Label should take precedence over ExtraAttrs (%q):\n%s", banned, input)
		}
	}
}

// TestSearchInputKeepsThePagesWords: the browser would refill the field on
// Back with the next search's words, beside this page's results.
func TestSearchInputKeepsThePagesWords(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		cfg  SearchInputConfig
		want string
	}{
		"get":   {SearchInputConfig{Name: "q", ID: "q", Action: "/find", Value: "cache"}, `autocomplete="off"`},
		"empty": {SearchInputConfig{Name: "q", ID: "q", Action: "/find"}, `autocomplete="off"`},
		"own":   {SearchInputConfig{Name: "q", ID: "q", Action: "/find", ExtraAttrs: map[string]string{"autocomplete": "on"}}, `autocomplete="on"`},
	} {
		if got := string(SearchInput(tc.cfg)); !strings.Contains(got, tc.want) {
			t.Errorf("%s: %s lacks %s", name, got, tc.want)
		}
	}
	if got := string(SearchInput(SearchInputConfig{Name: "q", ID: "q"})); strings.Contains(got, "autocomplete") {
		t.Errorf("a field with no form of its own sets autocomplete: %s", got)
	}
}
