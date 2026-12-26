package ui

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

func TestToolbarRequiresLabel(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("Toolbar without Label should panic")
		}
	}()
	Toolbar(ToolbarConfig{Groups: []ToolbarGroup{{Children: []render.HTML{}}}}) // shouldn't matter, panics before
}

func TestToolbarRequiresAtLeastOneGroup(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("Toolbar without Groups should panic")
		}
	}()
	Toolbar(ToolbarConfig{Label: "x"})
}

func TestToolbarEmitsLabelledGroup(t *testing.T) {
	t.Parallel()
	h := string(Toolbar(ToolbarConfig{
		Label: "Format",
		Groups: []ToolbarGroup{
			{Label: "Text", Children: []render.HTML{Button(ButtonConfig{Label: "Bold"})}},
		},
	}))
	root := h[:strings.Index(h, ">")+1]
	if !strings.Contains(root, `role="group"`) {
		t.Errorf("Toolbar root should have role=group:\n%s", root)
	}
	if !strings.Contains(root, `aria-label="Format"`) {
		t.Errorf("Toolbar root should have aria-label=Label:\n%s", root)
	}
}

func TestToolbarGroupRoleEmittedWhenLabeled(t *testing.T) {
	t.Parallel()
	h := string(Toolbar(ToolbarConfig{
		Label: "x",
		Groups: []ToolbarGroup{
			{Label: "Inline", Children: []render.HTML{Button(ButtonConfig{Label: "B"})}},
			{Children: []render.HTML{Button(ButtonConfig{Label: "X"})}}, // no Label
		},
	}))
	if !strings.Contains(h, `role="group"`) {
		t.Errorf("labeled group should have role=group:\n%s", h)
	}
	if !strings.Contains(h, `aria-label="Inline"`) {
		t.Errorf("labeled group should have aria-label:\n%s", h)
	}
	children := h[strings.Index(h, ">")+1:]
	if strings.Count(children, `role="group"`) != 1 {
		t.Errorf("only the labelled child group should have role=group:\n%s", children)
	}
}

func TestToolbarAlignVariantClass(t *testing.T) {
	t.Parallel()
	for _, a := range []string{"center", "end", "between"} {
		h := string(Toolbar(ToolbarConfig{
			Label:  "x",
			Align:  a,
			Groups: []ToolbarGroup{{Children: []render.HTML{Button(ButtonConfig{Label: "Z"})}}},
		}))
		if !strings.Contains(h, "fui-toolbar--"+a) {
			t.Errorf("Align=%s should emit .fui-toolbar--%s:\n%s", a, a, h)
		}
	}
}

func TestToolbarRejectsUnknownAlign(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("Toolbar with unknown Align should panic")
		}
	}()
	Toolbar(ToolbarConfig{
		Label:  "x",
		Align:  "bogus",
		Groups: []ToolbarGroup{{Children: []render.HTML{Button(ButtonConfig{Label: "Z"})}}},
	})
}

// ExtraAttrs land on the root element but never override what the
// component owns (#262): role and aria-label keep framework values.
func TestToolbarExtraAttrsCannotOverrideOwned(t *testing.T) {
	t.Parallel()
	h := string(Toolbar(ToolbarConfig{
		Label: "Format", Class: "mine",
		Groups: []ToolbarGroup{{Children: []render.HTML{Button(ButtonConfig{Label: "B"})}}},
		ExtraAttrs: map[string]string{
			"data-test": "hook", "role": "evil", "aria-label": "evil", "Class": "evil",
			"data-cui-comp": "spoof",
		},
	}))
	root := h[:strings.Index(h, ">")+1]
	for _, banned := range []string{"evil", "spoof"} {
		if strings.Contains(root, banned) {
			t.Errorf("owned attr overridden by ExtraAttrs (%q):\n%s", banned, root)
		}
	}
	for _, want := range []string{
		`data-test="hook"`, `role="group"`, `aria-label="Format"`, `class="fui-toolbar mine"`,
	} {
		if !strings.Contains(root, want) {
			t.Errorf("root missing %q:\n%s", want, root)
		}
	}
}

func TestToolbarCSSBetweenSuppressesSeparatorAndGroupsWrap(t *testing.T) {
	t.Parallel()
	css := toolbarCSS(style.DefaultTheme())
	for _, want := range []string{
		"flex-wrap: wrap;",
		"gap: var(--spacing-md, 8px);",
		"border-inline-start: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7);",
		`[data-cui-comp="ui-toolbar"].fui-toolbar--between > .fui-toolbar__group:has(+ .fui-toolbar__group)::after`,
		"display: none;",
		`[data-cui-comp="ui-toolbar"][data-hui-toolbar-ready]`,
		"position-anchor: --hui-disclosure;",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("toolbarCSS missing %q:\n%s", want, css)
		}
	}
	btnCSS := buttonStyle.Entry().CSSFor(style.DefaultTheme())
	if !strings.Contains(btnCSS, `.fui-button--ghost:hover:not([aria-pressed="true"])`) {
		t.Errorf("ghost button hover should not clobber aria-pressed=true background:\n%s", btnCSS)
	}
}

func TestToolbarCollapsibleEmitsOverflowDisclosureAndPin(t *testing.T) {
	t.Parallel()
	h := string(Toolbar(ToolbarConfig{
		Label:         "Formatting",
		Collapsible:   true,
		OverflowLabel: "More formatting",
		Groups: []ToolbarGroup{
			{Label: "Text", Pin: true, Children: []render.HTML{Button(ButtonConfig{Label: "Bold"})}},
			{Label: "Insert", Children: []render.HTML{Button(ButtonConfig{Label: "Link"})}},
		},
	}))
	for _, want := range []string{
		`data-hui-toolbar-overflow=""`,
		`data-hui-toolbar-pin=""`,
		`data-hui-toolbar-overflow-menu=""`,
		`data-hui-toolbar-overflow-panel=""`,
		`data-hui-disclosure=""`,
		`data-hui-disclosure-dismiss=""`,
		`aria-label="More formatting"`,
		`class="fui-toolbar__overflow"`,
		`class="fui-toolbar__overflow-trigger"`,
		`class="fui-toolbar__overflow-panel"`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("collapsible Toolbar missing %q:\n%s", want, h)
		}
	}
}
