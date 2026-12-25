package ui

import (
	"strings"
	"testing"
)

func TestGlobalSearchRequiresAllCoreFields(t *testing.T) {
	t.Parallel()
	cases := []GlobalSearchConfig{
		{Name: "q", Label: "Search", RPCPath: "/s", SignalName: "search", NoScriptAction: "/search"}, // no ID
		{ID: "s", Label: "Search", RPCPath: "/s", SignalName: "search", NoScriptAction: "/search"},   // no Name
		{ID: "s", Name: "q", RPCPath: "/s", SignalName: "search", NoScriptAction: "/search"},         // no Label
		{ID: "s", Name: "q", Label: "Search", SignalName: "search", NoScriptAction: "/search"},       // no RPCPath
		{ID: "s", Name: "q", Label: "Search", RPCPath: "/s", NoScriptAction: "/search"},              // no SignalName
		{ID: "s", Name: "q", Label: "Search", RPCPath: "/s", SignalName: "x"},                        // no NoScriptAction
	}
	for i, c := range cases {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("case %d should panic but didn't", i)
				}
			}()
			GlobalSearch(c)
		}()
	}
}

func TestGlobalSearchEmitsCombobox(t *testing.T) {
	t.Parallel()
	h := string(GlobalSearch(GlobalSearchConfig{
		ID: "global-search", Name: "q",
		Label: "Search the site", RPCPath: "/api/search",
		SignalName: "search-results", NoScriptAction: "/search",
	}))
	if !strings.Contains(h, `<form action="/search" class="fui-global-search__field" method="GET" role="none" data-cui-internal="">`) {
		t.Errorf("the no-script GET form should wrap the combobox:\n%s", h)
	}
	if !strings.Contains(h, `id="global-search"`) {
		t.Errorf("expected the combobox input id to surface:\n%s", h)
	}
	if !strings.Contains(h, `data-cui-rpc="/api/search"`) {
		t.Errorf("combobox should fire RPC to RPCPath:\n%s", h)
	}
}

func TestGlobalSearchShortcutDefaultsToSlash(t *testing.T) {
	t.Parallel()
	h := string(GlobalSearch(GlobalSearchConfig{
		ID: "s", Name: "q", Label: "Search", RPCPath: "/s", SignalName: "x", NoScriptAction: "/s",
	}))
	if !strings.Contains(h, `data-hui-shortcut-focus="/"`) {
		t.Errorf("default Shortcut should be '/':\n%s", h)
	}
	if !strings.Contains(h, `data-hui-shortcut-target="#s"`) {
		t.Errorf("wrapper should target the inner input by id selector:\n%s", h)
	}
}

func TestGlobalSearchShortcutDisabled(t *testing.T) {
	t.Parallel()
	// Pass a sentinel space to disable.
	h := string(GlobalSearch(GlobalSearchConfig{
		ID: "s", Name: "q", Label: "Search", RPCPath: "/s", SignalName: "x", NoScriptAction: "/s",
		Shortcut: " ",
	}))
	if strings.Contains(h, "data-hui-shortcut-focus") {
		t.Errorf("Shortcut=\" \" should disable the focus binding:\n%s", h)
	}
}

func TestGlobalSearchShortcutChordCustom(t *testing.T) {
	t.Parallel()
	h := string(GlobalSearch(GlobalSearchConfig{
		ID: "s", Name: "q", Label: "Search", RPCPath: "/s", SignalName: "x", NoScriptAction: "/s",
		Shortcut: "k",
	}))
	if !strings.Contains(h, `data-hui-shortcut-focus="k"`) {
		t.Errorf("Shortcut=k should bind to the k chord:\n%s", h)
	}
}

func TestGlobalSearchStickyClass(t *testing.T) {
	t.Parallel()
	on := string(GlobalSearch(GlobalSearchConfig{
		ID: "s", Name: "q", Label: "Search", RPCPath: "/s", SignalName: "x", NoScriptAction: "/s",
		Sticky: true,
	}))
	if !strings.Contains(on, "fui-global-search--sticky") {
		t.Errorf("Sticky=true should add modifier class:\n%s", on)
	}
}

func TestGlobalSearchExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := GlobalSearch(GlobalSearchConfig{
		ID: "s", Name: "q", Label: "Search", RPCPath: "/s", SignalName: "sig", NoScriptAction: "/s",
		ExtraAttrs: map[string]string{"data-test": "hook"},
	})
	root := string(h)[:strings.Index(string(h), ">")+1]
	if !strings.Contains(root, `data-test="hook"`) {
		t.Errorf("global search root missing data-test:\n%s", root)
	}
}

func TestGlobalSearchRowsFollowsIDAndClasses(t *testing.T) {
	t.Parallel()
	cfg := GlobalSearchConfig{
		ID: "catalog-lookup", Name: "q", Label: "Search",
		RPCPath: "/s", SignalName: "sig", NoScriptAction: "/search",
	}
	opts := []ComboboxOption{
		{Label: "DatePicker", Meta: "Dates", Href: "/components/datepicker"},
		{Label: "No results", Disabled: true},
	}
	got := string(cfg.Rows(opts))
	if got != string(GlobalSearchRows(cfg.ID, opts)) {
		t.Errorf("cfg.Rows and GlobalSearchRows diverged:\n%s", got)
	}
	for _, want := range []string{
		`id="catalog-lookup-listbox-opt-0"`,
		`class="fui-global-search__option"`,
		`class="fui-global-search__option-label"`,
		`class="fui-global-search__option-meta"`,
		`href="/components/datepicker"`,
		`aria-disabled="true"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("GlobalSearchRows missing %q:\n%s", want, got)
		}
	}
}

func TestGlobalSearchRowsRequiresID(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic on empty id")
		}
	}()
	GlobalSearchRows("", nil)
}
