package style

import (
	"fmt"
	"strings"
)

// Shared overlay CSS tokens and property builders for drawers, sheets, and dialogs.
const (
	OverlayScrim         = "var(--ui-overlay-scrim, var(--ui-scrim, color-mix(in oklab, #09090b 62%, transparent)))"
	OverlayBlur          = "var(--ui-overlay-blur, 4px)"
	OverlayBorder        = "var(--stroke-thin, 1px) solid var(--color-border-strong, var(--color-border, #E4E4E7))"
	OverlayShadow        = "var(--shadow-xl, 0 16px 40px rgba(0, 0, 0, 0.28)), 0 0 0 var(--stroke-thin, 1px) color-mix(in oklab, var(--color-text, #09090B) 10%, transparent)"
	OverlayRadius        = "var(--radii-xl, 14px)"
	OverlayDrawerWidth   = "min(85vw, var(--ui-overlay-drawer-width, var(--ui-widget-drawer-width, 400px)))"
	OverlayEnterDuration = "var(--duration-overlay-enter, 200ms)"
	OverlayEnterEasing   = "var(--easing-ease-out, cubic-bezier(0.16, 1, 0.3, 1))"
)

// OverlayBackdropProps returns property/value pairs for the dimmed, frosted backdrop scrim.
func OverlayBackdropProps(bgOverride ...string) []string {
	bg := OverlayScrim
	if len(bgOverride) > 0 && bgOverride[0] != "" {
		bg = bgOverride[0]
	}
	blur := fmt.Sprintf("blur(%s)", OverlayBlur)
	return []string{
		"background", bg,
		"-webkit-backdrop-filter", blur,
		"backdrop-filter", blur,
	}
}

// OverlayBackdropCSS formats OverlayBackdropProps as CSS declarations.
func OverlayBackdropCSS(indent string, bgOverride ...string) string {
	return formatCSSDecls(indent, OverlayBackdropProps(bgOverride...))
}

// OverlayEdgeDrawerProps returns property/value pairs for a side-docked drawer ("start" or "end").
func OverlayEdgeDrawerProps(edge, widthExpr string) []string {
	if edge != "start" && edge != "end" {
		panic(fmt.Sprintf("style: OverlayEdgeDrawerProps edge must be \"start\" or \"end\", got %q", edge))
	}
	if widthExpr == "" {
		widthExpr = OverlayDrawerWidth
	}
	props := []string{
		"box-sizing", "border-box",
		"background", "var(--color-surface)",
		"inline-size", widthExpr,
		"block-size", "100dvh",
		"border", "0",
		"border-radius", "0",
		"box-shadow", OverlayShadow,
		"overflow", "auto",
		"overscroll-behavior", "contain",
	}
	if edge == "end" {
		props = append(props,
			"border-inline-start", OverlayBorder,
			"border-start-start-radius", OverlayRadius,
			"border-end-start-radius", OverlayRadius,
		)
	} else {
		props = append(props,
			"border-inline-end", OverlayBorder,
			"border-start-end-radius", OverlayRadius,
			"border-end-end-radius", OverlayRadius,
		)
	}
	return props
}

// OverlayEdgeDrawerCSS formats OverlayEdgeDrawerProps as indented CSS declarations.
func OverlayEdgeDrawerCSS(indent, edge, widthExpr string) string {
	return formatCSSDecls(indent, OverlayEdgeDrawerProps(edge, widthExpr))
}

// OverlayBottomSheetProps returns property/value pairs for a bottom-docked
// overlay sheet. maxHeightExpr defaults to "85dvh" when empty.
func OverlayBottomSheetProps(maxHeightExpr string) []string {
	if maxHeightExpr == "" {
		maxHeightExpr = "85dvh"
	}
	return []string{
		"box-sizing", "border-box",
		"background", "var(--color-surface)",
		"border", "0",
		"border-block-start", OverlayBorder,
		"border-radius", "0",
		"border-start-start-radius", OverlayRadius,
		"border-start-end-radius", OverlayRadius,
		"box-shadow", OverlayShadow,
		"max-block-size", maxHeightExpr,
		"overflow", "auto",
		"overscroll-behavior", "contain",
	}
}

// OverlayBottomSheetCSS formats OverlayBottomSheetProps as indented CSS declarations.
func OverlayBottomSheetCSS(indent, maxHeightExpr string) string {
	return formatCSSDecls(indent, OverlayBottomSheetProps(maxHeightExpr))
}

func formatCSSDecls(indent string, pairs []string) string {
	var b strings.Builder
	for i := 0; i+1 < len(pairs); i += 2 {
		b.WriteString(indent)
		b.WriteString(pairs[i])
		b.WriteString(": ")
		b.WriteString(pairs[i+1])
		b.WriteString(";\n")
	}
	return b.String()
}
