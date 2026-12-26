package ui

import (
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

func registerStaticStyle(name, css string, opts ...registry.Option) *registry.Style {
	return registry.RegisterStyle(name, func(_ style.Theme) string { return css }, opts...)
}

func registerStaticCSS(name, file string, opts ...registry.Option) *registry.Style {
	return registry.RegisterStyle(name, func(_ style.Theme) string { return staticCSS(file) }, opts...)
}

func cssFocusRing(selectors ...string) string {
	return strings.Join(selectors, ", ") + " { outline: var(--stroke-focus, 2px) solid var(--color-text-subtle); outline-offset: var(--stroke-focus-offset, 2px); }\n"
}

func cssFocusRingInset(selectors ...string) string {
	return strings.Join(selectors, ", ") + " { outline: var(--stroke-focus, 2px) solid var(--color-text-subtle); outline-offset: calc(-1 * var(--stroke-focus-offset, 2px)); }\n"
}

func cssFocusRingHalf(selectors ...string) string {
	return strings.Join(selectors, ", ") + " { outline: var(--stroke-focus, 2px) solid var(--color-text-subtle); outline-offset: calc(var(--stroke-focus-offset, 2px) / 2); }\n"
}

func cssVisuallyHidden(sel string) string {
	return sel + " { position: absolute; inline-size: 1px; block-size: 1px; padding: 0; margin: -1px; overflow: clip; clip-path: inset(50%); white-space: nowrap; }\n"
}

func cssVisuallyHiddenNoBorder(sel string) string {
	return sel + " { position: absolute; inline-size: 1px; block-size: 1px; padding: 0; margin: -1px; overflow: clip; clip-path: inset(50%); white-space: nowrap; border: 0; }\n"
}

var chartToneVars = [...]struct{ name, val string }{
	{"primary", "var(--color-primary, #18181B)"},
	{"info", "var(--color-info, #1D4ED8)"},
	{"success", "var(--color-success, #166534)"},
	{"warning", "var(--color-warning, #854D0E)"},
	{"danger", "var(--color-danger, #B91C1C)"},
}

func cssChartPalette(selFmt, prop string) string {
	var b strings.Builder
	for _, t := range chartToneVars {
		b.WriteString(strings.ReplaceAll(selFmt, "%s", t.name))
		b.WriteString(" { ")
		b.WriteString(prop)
		b.WriteString(": ")
		b.WriteString(t.val)
		b.WriteString("; }\n")
	}
	return b.String()
}

func cssInvalidRule(sel, decls string) string {
	return sel + `:is(:user-invalid, [aria-invalid="true"]) { ` + decls + " }\n"
}

func cssReducedMotion(body string) string {
	return "@media (prefers-reduced-motion: reduce) { " + body + " }\n"
}

func cssForcedColors(body string) string {
	return "@media (forced-colors: active) { " + body + " }\n"
}
