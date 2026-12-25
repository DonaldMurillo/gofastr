package ui

import (
	"strconv"
	"strings"
	"testing"
)

func TestFilterChipBarRendersChips(t *testing.T) {
	t.Parallel()
	out := string(FilterChipBar(FilterChipBarConfig{
		Filters: []FilterChip{
			{Label: "Status: Active", DismissPath: "/filters/status/clear"},
			{Label: "Tag: urgent", DismissPath: "/filters/tag/urgent/clear", Variant: StatusWarning},
		},
	}))
	wants := []string{
		`role="group"`,
		`aria-label="Active filters"`,
		`Status: Active`,
		`Tag: urgent`,
		`data-cui-rpc="/filters/status/clear"`,
		`data-cui-rpc="/filters/tag/urgent/clear"`,
		`aria-label="Remove filter Status: Active"`,
		`aria-label="Remove filter Tag: urgent"`,
		`ui-tag--warning`,
	}
	for _, w := range wants {
		if !strings.Contains(out, w) {
			t.Errorf("FilterChipBar missing %q\nout: %s", w, out)
		}
	}
	if n := strings.Count(out, `data-cui-rpc-signal="filter-bar"`); n != 2 {
		t.Errorf("expected both unbound dismiss actions to target filter-bar, got %d:\n%s", n, out)
	}
}

func TestFilterChipBarEmpty(t *testing.T) {
	t.Parallel()
	out := string(FilterChipBar(FilterChipBarConfig{}))
	if !strings.Contains(out, `role="group"`) || !strings.Contains(out, `aria-label="Active filters"`) {
		t.Errorf("expected an empty labelled group, got: %s", out)
	}
	if strings.Contains(out, "fui-tag") {
		t.Errorf("did not expect any chips when empty, got: %s", out)
	}
}

func TestFilterChipBarClearAll(t *testing.T) {
	t.Parallel()
	out := string(FilterChipBar(FilterChipBarConfig{
		Filters: []FilterChip{
			{Label: "x", DismissPath: "/x/clear"},
		},
		ClearAllPath:  "/filters/clear-all",
		ClearAllLabel: "Reset filters",
	}))
	wants := []string{
		`data-cui-rpc="/filters/clear-all"`,
		`>Reset filters</a>`,
		`fui-filter-bar__clear`,
	}
	for _, w := range wants {
		if !strings.Contains(out, w) {
			t.Errorf("FilterChipBar Clear all missing %q\nout: %s", w, out)
		}
	}
}

func TestFilterChipBarClearAllOmittedWhenEmpty(t *testing.T) {
	t.Parallel()
	out := string(FilterChipBar(FilterChipBarConfig{
		ClearAllPath: "/filters/clear-all",
	}))
	if strings.Contains(out, "/filters/clear-all") {
		t.Errorf("Clear all should not render with zero filters, got: %s", out)
	}
}

func TestFilterChipBarRPCSignal(t *testing.T) {
	t.Parallel()
	out := string(FilterChipBar(FilterChipBarConfig{
		Filters: []FilterChip{
			{Label: "x", DismissPath: "/x/clear"},
		},
		RPCSignal:    "outer-filters",
		SignalName:   "chips",
		ClearAllPath: "/clear",
	}))
	for _, w := range []string{
		`data-cui-signal="chips"`,
		`data-cui-signal-mode="html"`,
	} {
		if !strings.Contains(out, w) {
			t.Errorf("missing %q in: %s", w, out)
		}
	}
	if n := strings.Count(out, `data-cui-rpc-signal="outer-filters"`); n != 2 {
		t.Errorf("expected both actions to target the explicit RPCSignal, got %d:\n%s", n, out)
	}
}

func TestFilterChipBarPanicsOnInvalidChip(t *testing.T) {
	t.Parallel()
	cases := []FilterChip{
		{Label: "", DismissPath: "/x"},
		{Label: "x", DismissPath: ""},
	}
	for i, c := range cases {
		t.Run("case-"+strconv.Itoa(i), func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("expected panic for invalid chip")
				}
			}()
			FilterChipBar(FilterChipBarConfig{Filters: []FilterChip{c}})
		})
	}
}

func TestFilterChipBarCustomLabel(t *testing.T) {
	t.Parallel()
	out := string(FilterChipBar(FilterChipBarConfig{
		Filters: []FilterChip{{Label: "x", DismissPath: "/x"}},
		Label:   "Search filters",
	}))
	if !strings.Contains(out, `aria-label="Search filters"`) {
		t.Errorf("expected custom Label, got: %s", out)
	}
}

func TestFilterChipBarExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := FilterChipBar(FilterChipBarConfig{
		Filters: []FilterChip{
			{Label: "Status: Active", DismissPath: "/filters/status/clear"},
		},
		ExtraAttrs: map[string]string{"data-test": "hook"},
	})
	wantRootHook(t, string(h), "filter bar root")
}

// TestFilterChipBarIslandSwapContract: the bar's chips clear through
// the island/RPC rail — each chip's form carries the endpoint and the
// bar the signal — and nothing on the surface invents a bespoke
// handler: the whole bar re-renders from the RPC response through the
// signal swap, the Batch 2 contract.
func TestFilterChipBarIslandSwapContract(t *testing.T) {
	t.Parallel()
	h := string(FilterChipBar(FilterChipBarConfig{
		Label:        "Filters",
		SignalName:   "chips",
		ClearAllPath: "/filters/clear",
		Filters:      []FilterChip{{Label: "Open", DismissPath: "/filters/open"}},
	}))
	if !strings.Contains(h, `data-cui-signal="chips"`) || !strings.Contains(h, `data-cui-signal-mode="html"`) {
		t.Errorf("the bar must swap wholesale through its signal:\n%s", h)
	}
	for _, path := range []string{"/filters/open", "/filters/clear"} {
		action := `data-cui-rpc="` + path + `"`
		_, rest, found := strings.Cut(h, action)
		attrs, _, _ := strings.Cut(rest, ">")
		if !found || !strings.Contains(attrs, `data-cui-rpc-method="POST"`) ||
			!strings.Contains(attrs, `data-cui-rpc-signal="chips"`) {
			t.Errorf("%s must POST and target the bound chips signal:\n%s", path, h)
		}
	}
	// No bespoke handler: the surface carries no onclick, no inline
	// script, and no bespoke EventSource — the island contract only.
	for _, forbidden := range []string{"onclick=", "<script", "EventSource"} {
		if strings.Contains(h, forbidden) {
			t.Errorf("the bar must not carry %q — the island rail owns the swap:\n%s", forbidden, h)
		}
	}
}

// A chip's dismissal is a mutation: the × POSTs DismissBody to
// DismissPath and writes no URL of its own.
func TestFilterChipDismissPostsBody(t *testing.T) {
	t.Parallel()
	h := string(FilterChipBar(FilterChipBarConfig{
		Filters: []FilterChip{{Label: "Tag: urgent", DismissPath: "/filters/remove", DismissBody: `{"tag":"urgent"}`}},
	}))
	start := strings.Index(h, `data-cui-rpc="/filters/remove"`)
	if start < 0 {
		t.Fatalf("no dismiss control for the chip:\n%s", h)
	}
	open := strings.LastIndex(h[:start], "<a")
	el := h[open : start+strings.Index(h[start:], ">")+1]
	for _, want := range []string{
		`data-cui-rpc-method="POST"`,
		`data-cui-rpc-body="{&quot;tag&quot;:&quot;urgent&quot;}"`,
	} {
		if !strings.Contains(el, want) {
			t.Errorf("chip dismiss missing %s:\n%s", want, el)
		}
	}
	if strings.Contains(el, "data-cui-push-state") {
		t.Errorf("a POST dismissal must not push its endpoint as the URL:\n%s", el)
	}
}
