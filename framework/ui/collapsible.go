package ui

import (
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

var collapsibleStyle = registerStaticStyle("fui-collapsible",
	`[data-cui-comp="fui-collapsible"]{border-bottom:var(--stroke-thin, 1px) solid var(--fui-border, var(--color-border, #E4E4E7));color:var(--fui-foreground, var(--color-text, #09090B))}`+
		`[data-cui-comp="fui-collapsible"] .fui-collapsible__summary{display:flex;align-items:center;justify-content:space-between;gap:var(--spacing-lg, 16px);min-block-size:var(--spacing-touch-target, 44px);padding:var(--spacing-md, 8px) 0;cursor:pointer;font-size:var(--text-sm, .875rem);font-weight:var(--font-weight-medium);color:var(--fui-foreground, var(--color-text, #09090B));list-style:none;user-select:none}`+
		`@media (hover: hover){[data-cui-comp="fui-collapsible"] > .fui-collapsible__summary:hover{text-decoration:underline;text-underline-offset:0.25em}}`+
		`[data-cui-comp="fui-collapsible"] > .fui-collapsible__summary::-webkit-details-marker{display:none}`+
		`[data-cui-comp="fui-collapsible"] > .fui-collapsible__summary::after{content:"";flex:none;inline-size:var(--ui-collapsible-chevron-size, 16px);block-size:var(--ui-collapsible-chevron-size, 16px);background:var(--fui-muted, var(--color-text-muted, #52525B));-webkit-mask:var(--fui-chevron-down-mask) center / contain no-repeat;mask:var(--fui-chevron-down-mask) center / contain no-repeat}`+
		`@media (prefers-reduced-motion: no-preference){[data-cui-comp="fui-collapsible"] > .fui-collapsible__summary::after{transition:rotate var(--duration-fast, 150ms) var(--easing-ease-out, ease)}}`+
		`[data-cui-comp="fui-collapsible"][open] > .fui-collapsible__summary::after{rotate:180deg}`+
		`@media (forced-colors: active){[data-cui-comp="fui-collapsible"] > .fui-collapsible__summary::after{forced-color-adjust:none;background:CanvasText}}`+
		`[data-cui-comp="fui-collapsible"] .fui-collapsible__summary:focus-visible{outline:var(--stroke-focus, 2px) solid var(--color-text-subtle);outline-offset:var(--stroke-focus-offset, 2px);border-radius:var(--radii-sm, 6px)}`+
		`[data-cui-comp="fui-collapsible"] .fui-collapsible__content{padding:0 0 var(--spacing-lg, 16px);font-size:var(--text-sm, .875rem);color:var(--fui-foreground, var(--color-text, #09090B))}`)

// CollapsibleConfig configures an expand/collapse <details> section.
type CollapsibleConfig struct {
	Summary string // required: the always-visible header
	Open    bool   // start expanded
	Class   string
	ID      string
	// Name joins sections into one native <details name> group: opening one closes the others.
	Name string
	// ExtraAttrs lands on the <details>; class, id, data-hui-* and open are dropped.
	ExtraAttrs html.Attrs
}

// Collapsible renders a <details> with a clickable summary and the body
// in a fui-collapsible__content div. It panics without Summary.
func Collapsible(cfg CollapsibleConfig, body ...render.HTML) render.HTML {
	return render.Render(CollapsibleNode(cfg, htmlNodes(body)...))
}
