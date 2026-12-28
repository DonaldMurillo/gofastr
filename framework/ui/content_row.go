package ui

import (
	"context"
	"fmt"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

// ContentRowConfig configures a ContentRow.
type ContentRowConfig struct {
	// Ctx carries the request context the default labels are written in; nil is English.
	Ctx context.Context

	// Sidebar is the start column, usually a ui.Sidebar; it stacks above main below the breakpoint.
	Sidebar render.HTML
	// NavLabel labels the start column's nav landmark. Defaults to "Sidebar".
	NavLabel string
	// Toolbar is an optional row above main, beside the sidebar.
	Toolbar render.HTML
	// ToolbarLabel names the toolbar row's section landmark. Defaults to "Toolbar".
	ToolbarLabel string
	// Aside is the optional end column. It stacks below main, and takes no width
	// while it holds only an empty outlet.
	Aside render.HTML
	// AsideLabel labels the aside landmark. Defaults to "Context".
	AsideLabel string
	// Breakpoint is the width below which the row stacks: md (48rem, the default)
	// or lg (64rem). Match it to SidebarConfig.DrawerBreakpoint.
	Breakpoint StackBreakpoint
	// Viewport fills the viewport below a --size-header-height header at and above
	// the breakpoint, each column scrolling on its own. Put the footer inside main.
	Viewport bool
	// Sticky keeps the window as the scroller and sticks the nav column and the
	// Toolbar at --ui-sticky-top. It panics beside Viewport.
	Sticky bool
	// PhoneNavFlush drops the stacked nav column's rule on phones, for a sidebar
	// whose phone navigation lives outside the column.
	PhoneNavFlush bool
	// PhoneAsideFlush drops the stacked aside's rule and padding on phones, for an
	// aside whose phone form floats outside it (a TableOfContents PhoneSheet).
	PhoneAsideFlush bool
	// Dense gives the page the compact control density on a fine pointer; a touch
	// screen keeps the theme's values. For operator consoles.
	Dense bool
	// Class appends to the row root's class list.
	Class string
	// ExtraAttrs is forwarded to the root without the keys the component owns.
	ExtraAttrs html.Attrs
}

// ContentRow renders the content row around main. Placed in ui.Stack{Screen: true,
// Gap: ui.GapNone} between the header and the footer, it fills the page.
func ContentRow(cfg ContentRowConfig, main ...render.HTML) render.HTML {
	checkStackBreakpoint(cfg.Breakpoint)
	if cfg.Sticky && cfg.Viewport {
		panic("ui: ContentRow Sticky and Viewport are two scroll models; set one")
	}
	cls := "fui-content-row"
	if cfg.Sidebar != "" {
		cls += " fui-content-row--has-nav"
	}
	if cfg.Viewport {
		cls += " fui-content-row--viewport"
	}
	if cfg.Sticky {
		cls += " fui-content-row--sticky"
	}
	if cfg.PhoneNavFlush {
		cls += " fui-content-row--phone-nav-flush"
	}
	if cfg.PhoneAsideFlush {
		cls += " fui-content-row--phone-aside-flush"
	}
	if cfg.Dense {
		cls += " fui-content-row--dense"
	}
	if cfg.Breakpoint == StackBelowLG {
		cls += " fui-content-row--stack-below-lg"
	}
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}

	var body []render.HTML
	if cfg.Sidebar != "" {
		label := cfg.NavLabel
		if label == "" {
			label = i18nui.ContentRowSidebar.Text(cfg.Ctx)
		}
		body = append(body, html.Nav(html.NavConfig{Label: label, Class: "fui-content-row__nav"}, cfg.Sidebar))
	}
	if cfg.Toolbar != "" {
		label := cfg.ToolbarLabel
		if label == "" {
			label = i18nui.ContentRowToolbar.Text(cfg.Ctx)
		}
		body = append(body, html.Div(html.DivConfig{Class: "fui-content-row__workspace"},
			html.Section(html.SectionConfig{Label: label, Class: "fui-content-row__toolbar"}, cfg.Toolbar),
			render.Join(main...)))
	} else {
		body = append(body, main...)
	}
	if cfg.Aside != "" {
		label := cfg.AsideLabel
		if label == "" {
			label = i18nui.ContentRowAside.Text(cfg.Ctx)
		}
		var attrs html.Attrs
		if cfg.Viewport {
			// A Viewport aside scrolls on its own, and its content (an
			// activity feed) may hold nothing focusable: the region
			// takes focus itself so a keyboard can scroll it.
			attrs = html.Attrs{"tabindex": "0"}
		}
		body = append(body, html.Aside(html.AsideConfig{Label: label, Class: "fui-content-row__aside", ExtraAttrs: attrs}, cfg.Aside))
	}

	return contentRowStyle.WrapHTML(html.Div(html.DivConfig{
		Class:      cls,
		ExtraAttrs: html.SafeExtraAttrs(cfg.ExtraAttrs),
	}, body...))
}

var contentRowStyle = registry.LazyStyle{Name: "ui-content-row", CSS: contentRowCSS}

// rowBreakpointCSS is one posture of the sheet's responsive half, md or lg.
type rowBreakpointCSS struct {
	scope string
	maxw  string
	minw  string
}

func contentRowCSS(_ style.Theme) string {
	md := rowBreakpointCSS{scope: ":not(.fui-content-row--stack-below-lg)", maxw: "47.99rem", minw: "48rem"}
	lg := rowBreakpointCSS{scope: ".fui-content-row--stack-below-lg", maxw: "63.99rem", minw: "64rem"}
	return staticCSS("contentRow.css") + compactControlHeight + ` !important;
    --fui-density-control-h: ` + compactControlHeight + ` !important;
    --fui-density-gap: ` + compactGap + staticCSS("contentRow_2.css") + md.viewportCSS() + md.stickyCSS() + md.stackCSS() + lg.viewportCSS() + lg.stickyCSS() + lg.stackCSS()
}

func (b rowBreakpointCSS) stickyCSS() string {
	css := fmt.Sprintf(`@media (min-width: %s) {
  .fui-content-row--sticky:SCOPE: .fui-content-row__nav { position: sticky; inset-block-start: var(--fui-content-row-top); align-self: flex-start; block-size: calc(100dvh - var(--fui-content-row-top)); overflow-y: auto; overscroll-behavior: contain; --ui-sticky-top: 0px; }
}
`, b.minw)
	return strings.ReplaceAll(css, ":SCOPE:", b.scope)
}

func (b rowBreakpointCSS) viewportCSS() string {
	css := fmt.Sprintf(`@media (min-width: %s) {
  :where(.fui-content-row--viewport):SCOPE: { block-size: calc(100dvh - var(--size-header-height, 56px)); min-block-size: 0; flex: 1 1 auto; overflow: clip; }
  .fui-content-row--viewport:SCOPE: .fui-content-row__workspace { min-block-size: 0; }
  .fui-content-row--viewport:SCOPE: .fui-content-row__nav,
  .fui-content-row--viewport:SCOPE: .fui-content-row__aside,
  .fui-content-row--viewport:SCOPE: > main,
  .fui-content-row--viewport:SCOPE: > .layout-content,
  .fui-content-row--viewport:SCOPE: .fui-content-row__workspace > main,
  .fui-content-row--viewport:SCOPE: .fui-content-row__workspace > .layout-content { min-block-size: 0; overflow-y: auto; --ui-sticky-top: 0px; }
  .fui-content-row--viewport:SCOPE: > main,
  .fui-content-row--viewport:SCOPE: .fui-content-row__workspace > main,
  .fui-content-row--viewport:SCOPE: > .layout-content,
  .fui-content-row--viewport:SCOPE: .fui-content-row__workspace > .layout-content { padding: var(--spacing-lg); }
  .fui-content-row--viewport:SCOPE: .fui-content-row__workspace .layout-content .layout-content { padding: 0; gap: 0; }
}
`, b.minw)
	return strings.ReplaceAll(css, ":SCOPE:", b.scope)
}

func (b rowBreakpointCSS) stackCSS() string {
	css := fmt.Sprintf(`@media (max-width: %s) {
  :where(.fui-content-row):SCOPE: { display: block; }
  .fui-content-row:SCOPE: .fui-content-row__nav { border-inline-end: none; border-bottom: var(--stroke-thin, 1px) solid var(--color-border, #e4e4e7); }
  /* The stacked nav band holds the menu trigger. It takes main's inline
     gutter, so the trigger lines up with the page content instead of
     sitting flush in the viewport corner. */
  .fui-content-row--has-nav:SCOPE: .fui-content-row__nav { padding: var(--spacing-sm, 4px) clamp(var(--spacing-xl, 24px), 3vw, calc(var(--spacing-sm, 4px) * 10)); }
  .fui-content-row--viewport.fui-content-row--has-nav:SCOPE: .fui-content-row__nav { padding: var(--spacing-sm, 4px) var(--spacing-md, 8px); }
  .fui-content-row:SCOPE: .fui-content-row__aside { border-inline-start: none; border-block-start: var(--stroke-thin, 1px) solid var(--color-border); }
  .fui-content-row--viewport:SCOPE: .fui-content-row__workspace > main,
  .fui-content-row--viewport:SCOPE: .fui-content-row__workspace > .layout-content { padding: var(--spacing-md); }
  .fui-content-row--viewport:SCOPE: .fui-content-row__workspace .layout-content .layout-content { padding: 0; gap: 0; }
  /* PhoneNavFlush: the caller says the sidebar's phone navigation lives
     outside the column (a SectionMenu's floating pill, a NativeMobile
     sidebar whose trigger the page header hosts), so the stacked band
     renders empty and must not draw its separator. */
  .fui-content-row--phone-nav-flush:SCOPE: .fui-content-row__nav { border: 0; padding: 0; }
  /* PhoneAsideFlush: the same for the aside, whose phone form (a
     contents list's pill and sheet) floats over the page. */
  .fui-content-row--phone-aside-flush:SCOPE: .fui-content-row__aside { border: 0; padding: 0; }
  /* An aside whose phone form is a bar pinned under the header (a
     contents list's PhoneSheetTop) moves above the main column and
     sticks there itself: the bar alone is as tall as the aside, so it
     has no room to stick in, and stacked last it would trail the
     article. The row turns to a column so the aside can move. */
  :where(.fui-content-row:has(> .fui-content-row__aside .cui-sheet-pill--bar)):SCOPE: { display: flex; flex-direction: column; }
  .fui-content-row:SCOPE: .fui-content-row__nav { order: -2; }
  .fui-content-row:SCOPE: .fui-content-row__aside:has(.cui-sheet-pill--bar) { order: -1; position: sticky; inset-block-start: var(--ui-sticky-top, 0px); z-index: calc(var(--z-sticky, 200) - 1); border: 0; padding: 0; }
}
`, b.maxw)
	return strings.ReplaceAll(css, ":SCOPE:", b.scope)
}
