package ui

import (
	"fmt"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

var (
	layoutStyle = registerStaticStyle("ui-layout", `[data-cui-comp="ui-layout"] { box-sizing: border-box; }
[data-cui-comp="ui-layout"].fui-stack--trim-margins > * { margin-block: 0; }
:where([data-cui-comp="ui-layout"]).fui-stack--screen { min-block-size: 100dvh; }
[data-cui-comp="ui-layout"].fui-stack--screen > :last-child { margin-block-start: auto; }
:where([data-cui-comp="ui-layout"]).fui-stack--sticky-header { --ui-sticky-top: calc(var(--size-header-height, 56px) + var(--fui-safe-block-start, 0px)); }
:where([data-cui-comp="ui-layout"]).fui-stack--sticky-header > header { position: sticky; inset-block-start: var(--fui-safe-block-start, 0px); z-index: calc(var(--z-sticky, 200) + 1); }
:where([data-cui-comp="ui-layout"].fui-stack--sticky-header :is(:focus, :target)) { scroll-margin-block-start: calc(var(--ui-sticky-top, 0px) + var(--ui-sheet-bar-offset, 0px) + var(--spacing-sm, 4px)); }
:where([data-cui-comp="ui-layout"]).fui-stack { display: flex; flex-direction: column; gap: var(--ui-layout-gap-md, var(--spacing-md, 8px)); }
:where([data-cui-comp="ui-layout"]).fui-cluster { display: flex; flex-direction: row; flex-wrap: wrap; gap: var(--ui-layout-gap-md, var(--spacing-md, 8px)); align-items: center; }
[data-cui-comp="ui-layout"].fui-cluster--nowrap { flex-wrap: nowrap; }
:where([data-cui-comp="ui-layout"]).fui-cluster--shrink { min-inline-size: 0; }
[data-cui-comp="ui-layout"].fui-cluster--shrink > :not(:last-child) { flex-shrink: 0; }
[data-cui-comp="ui-layout"].fui-cluster--shrink > :last-child { min-inline-size: 0; }
:where([data-cui-comp="ui-layout"]).fui-grid { display: grid; gap: var(--ui-layout-gap-md, var(--spacing-md, 8px)); grid-template-columns: repeat(auto-fit, minmax(min(var(--ui-grid-min, 16rem), 100%), 1fr)); }
[data-cui-comp="ui-layout"].fui-grid--fill { grid-template-columns: repeat(auto-fill, minmax(min(var(--ui-grid-min, 16rem), 100%), 1fr)); }
@supports (width: attr(data-min type(<length>))) {
  [data-cui-comp="ui-layout"].fui-grid[data-min] { --ui-grid-min: attr(data-min type(<length>), 16rem); }
}
`+gridMinStepsCSS()+`
:where([data-cui-comp="ui-layout"]).fui-center { display: flex; align-items: center; justify-content: center; }
:where([data-cui-comp="ui-layout"]).fui-center--viewport { min-block-size: 100vh; min-block-size: 100dvh; }
:where([data-cui-comp="ui-layout"]).fui-center--screen { min-block-size: 100dvh; }
:where([data-cui-comp="ui-layout"]).fui-spacer { flex: 1 1 auto; align-self: stretch; }
[data-cui-comp="ui-layout"].fui-box { background: transparent; }
[data-cui-comp="ui-layout"].fui-box--surface { background: var(--color-surface, #FFFFFF); border-radius: var(--radii-md, 8px); }
[data-cui-comp="ui-layout"].fui-box--outlined { border: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7); border-radius: var(--radii-md, 8px); }
:where([data-cui-comp="ui-layout"]).fui-box--bounded { max-block-size: var(--ui-box-bounded-size, 20rem); overflow: auto; overscroll-behavior: contain; --ui-sticky-top: 0px; }
`+cssFocusRing(`:where([data-cui-comp="ui-layout"]).fui-box--bounded:focus-visible`)+`[data-cui-comp="ui-layout"].fui-box--pad-sm { padding: var(--spacing-sm, 4px); }
[data-cui-comp="ui-layout"].fui-box--pad-md { padding: var(--spacing-md, 8px); }
[data-cui-comp="ui-layout"].fui-box--pad-lg { padding: var(--spacing-lg, 16px); }
[data-cui-comp="ui-layout"].fui-box--pad-xl { padding: var(--spacing-xl, 24px); }
[data-cui-comp="ui-layout"].fui-layout--gap-none { gap: 0; }
[data-cui-comp="ui-layout"].fui-layout--gap-xs { gap: var(--ui-layout-gap-xs, var(--spacing-xs, 2px)); }
[data-cui-comp="ui-layout"].fui-layout--gap-sm { gap: var(--ui-layout-gap-sm, var(--spacing-sm, 4px)); }
[data-cui-comp="ui-layout"].fui-layout--gap-lg { gap: var(--ui-layout-gap-lg, var(--spacing-lg, 16px)); }
[data-cui-comp="ui-layout"].fui-layout--gap-xl { gap: var(--ui-layout-gap-xl, var(--spacing-xl, 24px)); }
[data-cui-comp="ui-layout"].fui-layout--gap-2xl { gap: var(--ui-layout-gap-2xl, var(--spacing-2xl, 32px)); }
[data-cui-comp="ui-layout"].fui-layout--align-start { align-items: flex-start; }
[data-cui-comp="ui-layout"].fui-layout--align-center { align-items: center; }
[data-cui-comp="ui-layout"].fui-layout--align-end { align-items: flex-end; }
[data-cui-comp="ui-layout"].fui-layout--align-baseline { align-items: baseline; }
[data-cui-comp="ui-layout"].fui-layout--align-stretch { align-items: stretch; }
[data-cui-comp="ui-layout"].fui-layout--justify-start { justify-content: flex-start; }
[data-cui-comp="ui-layout"].fui-layout--justify-center { justify-content: center; }
[data-cui-comp="ui-layout"].fui-layout--justify-end { justify-content: flex-end; }
[data-cui-comp="ui-layout"].fui-layout--justify-between { justify-content: space-between; }
[data-cui-comp="ui-layout"].fui-layout--justify-around { justify-content: space-around; }`)
	stickyStyle = registerStaticStyle("ui-sticky", `[data-cui-comp="ui-sticky"] { position: -webkit-sticky; position: sticky; z-index: var(--z-sticky, 200); }
:where([data-cui-comp="ui-sticky"])[data-fui-z-tier="dropdown"] { z-index: var(--z-dropdown, 100); }
:where([data-cui-comp="ui-sticky"])[data-fui-z-tier="modal"] { z-index: var(--z-modal, 300); }
:where([data-cui-comp="ui-sticky"])[data-fui-z-tier="popover"] { z-index: var(--z-popover, 400); }
:where([data-cui-comp="ui-sticky"])[data-fui-z-tier="toast"] { z-index: var(--z-toast, 500); }
[data-cui-comp="ui-sticky"]::after { content: ""; position: absolute; inset-inline: 0; bottom: -1px; height: 1px; background: var(--color-border, #E4E4E7); opacity: 0; transition: opacity var(--duration-fast, 150ms); }
:where([data-cui-comp="ui-sticky"]).fui-sticky--top { top: var(--ui-sticky-top, 0px); }
:where([data-cui-comp="ui-sticky"]).fui-sticky--bottom { bottom: 0; }
:where([data-cui-comp="ui-sticky"]).fui-sticky--offset-sm { top: calc(var(--ui-sticky-top, 0px) + var(--spacing-sm, 4px)); }
:where([data-cui-comp="ui-sticky"]).fui-sticky--offset-md { top: calc(var(--ui-sticky-top, 0px) + var(--spacing-md, 8px)); }
:where([data-cui-comp="ui-sticky"]).fui-sticky--offset-lg { top: calc(var(--ui-sticky-top, 0px) + var(--spacing-lg, 16px)); }
:where([data-cui-comp="ui-sticky"]).fui-sticky--offset-xl { top: calc(var(--ui-sticky-top, 0px) + var(--spacing-xl, 24px)); }
:where([data-cui-comp="ui-sticky"].fui-sticky--bottom):is(.fui-sticky--offset-0, .fui-sticky--offset-sm, .fui-sticky--offset-md, .fui-sticky--offset-lg, .fui-sticky--offset-xl) { top: auto; }
:where([data-cui-comp="ui-sticky"].fui-sticky--bottom).fui-sticky--offset-sm { bottom: var(--spacing-sm, 4px); }
:where([data-cui-comp="ui-sticky"].fui-sticky--bottom).fui-sticky--offset-md { bottom: var(--spacing-md, 8px); }
:where([data-cui-comp="ui-sticky"].fui-sticky--bottom).fui-sticky--offset-lg { bottom: var(--spacing-lg, 16px); }
:where([data-cui-comp="ui-sticky"].fui-sticky--bottom).fui-sticky--offset-xl { bottom: var(--spacing-xl, 24px); }
@supports (container-type: scroll-state) {
  [data-cui-comp="ui-sticky"].fui-sticky--top { container-type: scroll-state; }
  @container scroll-state(stuck: top) {
    [data-cui-comp="ui-sticky"].fui-sticky--top::after { opacity: 1; }
  }
}`)
	aspectRatioStyle = registerStaticStyle("ui-aspect-ratio", `[data-cui-comp="ui-aspect-ratio"] { position: relative; width: 100%; }
[data-cui-comp="ui-aspect-ratio"] > * { position: absolute; inset: 0; width: 100%; height: 100%; }
[data-cui-comp="ui-aspect-ratio"] > iframe { box-sizing: border-box; border: var(--stroke-thin, 1px) solid var(--color-border, #e4e4e7); border-radius: var(--radii-md, 8px); }
[data-cui-comp="ui-aspect-ratio"].fui-ar--1-1 { aspect-ratio: 1 / 1; }
[data-cui-comp="ui-aspect-ratio"].fui-ar--4-3 { aspect-ratio: 4 / 3; }
[data-cui-comp="ui-aspect-ratio"].fui-ar--16-9 { aspect-ratio: 16 / 9; }
[data-cui-comp="ui-aspect-ratio"].fui-ar--21-9 { aspect-ratio: 21 / 9; }
[data-cui-comp="ui-aspect-ratio"].fui-ar--3-4 { aspect-ratio: 3 / 4; }
[data-cui-comp="ui-aspect-ratio"].fui-ar--3-2 { aspect-ratio: 3 / 2; }
[data-cui-comp="ui-aspect-ratio"].fui-ar--2-3 { aspect-ratio: 2 / 3; }
[data-cui-comp="ui-aspect-ratio"].fui-ar--auto > * { position: static; width: auto; height: auto; }`)
	cardStyle  = registry.RegisterStyle("ui-card", cardCSS)
	imageStyle = registerStaticStyle("ui-image", `[data-cui-comp="ui-image"] { display: inline-block; position: relative; max-inline-size: 100%; overflow: hidden; line-height: 0; contain: layout style; }
[data-cui-comp="ui-image"] .fui-image__img { display: block; max-inline-size: 100%; block-size: auto; object-fit: cover; background: var(--color-surface-soft, #F4F4F5); }
[data-cui-comp="ui-image"].fui-image--fit-contain .fui-image__img { object-fit: contain; }
[data-cui-comp="ui-image"].fui-image--fit-fill .fui-image__img { object-fit: fill; }
[data-cui-comp="ui-image"].fui-image--rounded, [data-cui-comp="ui-image"].fui-image--rounded .fui-image__img, [data-cui-comp="ui-image"].fui-image--rounded .fui-image__lqip, [data-cui-comp="ui-image"].fui-image--rounded picture { border-radius: var(--radii-md, 8px); }
[data-cui-comp="ui-image"] .fui-image__lqip { position: absolute; inset: 0; inline-size: 100%; block-size: 100%; object-fit: cover; }
[data-cui-comp="ui-image"] .fui-image__img, [data-cui-comp="ui-image"] picture { position: relative; }
[data-cui-comp="ui-image"].fui-image--fit-contain .fui-image__lqip { object-fit: contain; }
[data-cui-comp="ui-image"].fui-image--fit-fill .fui-image__lqip { object-fit: fill; }
[data-cui-comp="ui-image"].fui-image--placeheld { background: var(--color-surface-soft, #F4F4F5); }
[data-cui-comp="ui-image"].fui-image--placeheld .fui-image__img { background: transparent; }
[data-cui-comp="ui-image"].fui-image--aspect-1-1 .fui-image__img { aspect-ratio: 1 / 1; inline-size: 100%; block-size: auto; }
[data-cui-comp="ui-image"].fui-image--aspect-4-3 .fui-image__img { aspect-ratio: 4 / 3; inline-size: 100%; block-size: auto; }
[data-cui-comp="ui-image"].fui-image--aspect-16-9 .fui-image__img { aspect-ratio: 16 / 9; inline-size: 100%; block-size: auto; }
[data-cui-comp="ui-image"].fui-image--aspect-21-9 .fui-image__img { aspect-ratio: 21 / 9; inline-size: 100%; block-size: auto; }
[data-cui-comp="ui-image"].fui-image--aspect-3-4 .fui-image__img { aspect-ratio: 3 / 4; inline-size: 100%; block-size: auto; }
[data-cui-comp="ui-image"].fui-image--decorative .fui-image__img {}`)
	toggleStyle  = registry.RegisterStyle("ui-toggle", toggleCSS)
	tooltipStyle = registerStaticStyle("ui-tooltip", `[data-cui-comp="ui-tooltip"] { --fui-tooltip-gap: calc(var(--spacing-sm, 4px) * 1.5); position: relative; display: inline-block; }
[data-cui-comp="ui-tooltip"] .fui-tooltip__pop { display: none; position: absolute; inset-block-end: calc(100% + var(--fui-tooltip-gap)); left: 50%; transform: translateX(-50%) translateY(4px); background: var(--color-text); color: var(--color-surface); padding: calc(var(--spacing-sm, 4px) * 1.5) calc(var(--spacing-sm, 4px) * 3); font-size: var(--text-xs, 0.75rem); line-height: var(--leading-tight, 1.2); border-radius: var(--radii-md); pointer-events: none; opacity: 0; visibility: hidden; inline-size: max-content; max-inline-size: var(--ui-tooltip-pop-max-width, 240px); z-index: var(--z-popover); transition: opacity var(--duration-fast, 150ms) var(--easing-ease-in-out, ease), transform var(--duration-fast, 150ms) var(--easing-ease-in-out, ease), visibility 0s var(--duration-fast, 150ms); }
[data-cui-comp="ui-tooltip"]:not([data-hui-tooltip-live]):hover .fui-tooltip__pop, [data-cui-comp="ui-tooltip"]:not([data-hui-tooltip-live]):focus-within .fui-tooltip__pop { display: block; opacity: 1; visibility: visible; transform: translateX(-50%) translateY(0); transition-delay: 0s; }
[data-cui-comp="ui-tooltip"].fui-tooltip--bottom .fui-tooltip__pop { inset-block-end: auto; inset-block-start: calc(100% + var(--fui-tooltip-gap)); transform: translateX(-50%) translateY(-4px); }
[data-cui-comp="ui-tooltip"].fui-tooltip--bottom:hover .fui-tooltip__pop, [data-cui-comp="ui-tooltip"].fui-tooltip--bottom:focus-within .fui-tooltip__pop { transform: translateX(-50%) translateY(0); }
[data-cui-comp="ui-tooltip"].fui-tooltip--left .fui-tooltip__pop { inset-block-end: 50%; left: auto; inset-inline-end: calc(100% + var(--fui-tooltip-gap)); transform: translateY(50%) translateX(4px); }
[data-cui-comp="ui-tooltip"].fui-tooltip--left:hover .fui-tooltip__pop, [data-cui-comp="ui-tooltip"].fui-tooltip--left:focus-within .fui-tooltip__pop { transform: translateY(50%) translateX(0); }
[data-cui-comp="ui-tooltip"].fui-tooltip--right .fui-tooltip__pop { inset-block-end: 50%; left: auto; inset-inline-start: calc(100% + var(--fui-tooltip-gap)); transform: translateY(50%) translateX(-4px); }
[data-cui-comp="ui-tooltip"].fui-tooltip--right:hover .fui-tooltip__pop, [data-cui-comp="ui-tooltip"].fui-tooltip--right:focus-within .fui-tooltip__pop { transform: translateY(50%) translateX(0); }
`+cssReducedMotion(`[data-cui-comp="ui-tooltip"] .fui-tooltip__pop { transition: none; transform: translateX(-50%) translateY(0); }`)+`[data-cui-comp="ui-tooltip"][data-hui-tooltip-live] .fui-tooltip__pop[popover] { position: fixed; inset: auto; block-size: max-content; margin: 0; border: 0; overflow: visible; transform: none; pointer-events: auto; opacity: 0; visibility: hidden; transition: none; }
[data-cui-comp="ui-tooltip"][data-hui-tooltip-live] .fui-tooltip__pop[popover]::backdrop { display: none; }
[data-cui-comp="ui-tooltip"][data-hui-tooltip-live] .fui-tooltip__pop[popover]:popover-open { display: block; opacity: 1; visibility: visible; }
`+cssForcedColors(`[data-cui-comp="ui-tooltip"] .fui-tooltip__pop, [data-cui-comp="ui-tooltip"][data-hui-tooltip-live] .fui-tooltip__pop[popover] { border: var(--stroke-thin, 1px) solid CanvasText; }`)+`@supports (anchor-scope: --x) and (position-area: top) {
  [data-cui-comp="ui-tooltip"][data-hui-tooltip-live] { anchor-name: --fui-tooltip; anchor-scope: --fui-tooltip; }
  [data-cui-comp="ui-tooltip"][data-hui-tooltip-live] .fui-tooltip__pop[popover] { position-anchor: --fui-tooltip; position-area: top; position-try-fallbacks: flip-block; margin: var(--fui-tooltip-gap); }
  [data-cui-comp="ui-tooltip"][data-hui-tooltip-live].fui-tooltip--bottom .fui-tooltip__pop[popover] { position-area: bottom; }
  [data-cui-comp="ui-tooltip"][data-hui-tooltip-live].fui-tooltip--left .fui-tooltip__pop[popover] { position-area: self-inline-start; position-try-fallbacks: flip-inline, bottom, top; }
  [data-cui-comp="ui-tooltip"][data-hui-tooltip-live].fui-tooltip--right .fui-tooltip__pop[popover] { position-area: self-inline-end; position-try-fallbacks: flip-inline, bottom, top; }
}`)
	tagStyle     = registry.RegisterStyle("ui-tag", tagCSS)
	spinnerStyle = registerStaticStyle("ui-spinner", `[data-cui-comp="ui-spinner"] { display: flex; align-items: center; justify-content: center; gap: var(--spacing-sm, 4px); --_spinner-size: var(--ui-spinner-size, 1.5rem); }
[data-cui-comp="ui-spinner"].fui-spinner--sm { --ui-spinner-size: 1rem; }
[data-cui-comp="ui-spinner"].fui-spinner--lg { --ui-spinner-size: 2.5rem; }
:where([data-cui-comp="ui-spinner"]).fui-spinner--inline { display: inline-flex; }
[data-cui-comp="ui-spinner"] .fui-spinner__ring { display: inline-block; inline-size: var(--_spinner-size); block-size: var(--_spinner-size); border-radius: 50%; border: var(--stroke-thick, 2px) solid var(--color-border, #E4E4E7); border-top-color: var(--color-primary, #18181B); animation: fui-spinner-rotate var(--duration-slow, 400ms) linear infinite; }
[data-cui-comp="ui-spinner"] .fui-spinner__dots { display: inline-flex; align-items: center; gap: var(--spacing-sm, 4px); }
[data-cui-comp="ui-spinner"] .fui-spinner__dot { display: inline-block; inline-size: calc(var(--_spinner-size) * 0.28); block-size: calc(var(--_spinner-size) * 0.28); border-radius: 50%; background: var(--color-primary, #18181B); animation: fui-spinner-pulse 1.2s var(--easing-ease-in-out, ease-in-out) infinite both; }
[data-cui-comp="ui-spinner"] .fui-spinner__dot:nth-child(1) { animation-delay: -0.32s; }
[data-cui-comp="ui-spinner"] .fui-spinner__dot:nth-child(2) { animation-delay: -0.16s; }
[data-cui-comp="ui-spinner"] .fui-spinner__grid { display: grid; grid-template-columns: repeat(3, 1fr); gap: calc(var(--_spinner-size) * 0.08); inline-size: var(--_spinner-size); block-size: var(--_spinner-size); }
[data-cui-comp="ui-spinner"] .fui-spinner__cell { display: block; background: var(--color-primary, #18181B); border-radius: calc(var(--radii-sm, 6px) / 3); animation: fui-spinner-grid 1.3s var(--easing-ease-in-out, ease-in-out) infinite both; }
[data-cui-comp="ui-spinner"] .fui-spinner__cell:nth-child(1) { animation-delay: 0.0s; }
[data-cui-comp="ui-spinner"] .fui-spinner__cell:nth-child(2) { animation-delay: 0.1s; }
[data-cui-comp="ui-spinner"] .fui-spinner__cell:nth-child(3) { animation-delay: 0.2s; }
[data-cui-comp="ui-spinner"] .fui-spinner__cell:nth-child(4) { animation-delay: 0.1s; }
[data-cui-comp="ui-spinner"] .fui-spinner__cell:nth-child(5) { animation-delay: 0.2s; }
[data-cui-comp="ui-spinner"] .fui-spinner__cell:nth-child(6) { animation-delay: 0.3s; }
[data-cui-comp="ui-spinner"] .fui-spinner__cell:nth-child(7) { animation-delay: 0.2s; }
[data-cui-comp="ui-spinner"] .fui-spinner__cell:nth-child(8) { animation-delay: 0.3s; }
[data-cui-comp="ui-spinner"] .fui-spinner__cell:nth-child(9) { animation-delay: 0.4s; }
@keyframes fui-spinner-rotate {
  to { transform: rotate(360deg); }
}
@keyframes fui-spinner-pulse {
  0%, 80%, 100% { opacity: var(--opacity-faint, 0.2); transform: scale(0.8); }
  40% { opacity: 1; transform: scale(1); }
}
@keyframes fui-spinner-grid {
  0%, 70%, 100% { opacity: var(--opacity-faint, 0.2); transform: scale(0.7); }
  35% { opacity: 1; transform: scale(1); }
}
@keyframes fui-spinner-breathe {
  0%, 100% { opacity: 1; }
  50% { opacity: var(--opacity-faint, 0.2); }
}
`+cssReducedMotion(`[data-cui-comp="ui-spinner"] .fui-spinner__ring, [data-cui-comp="ui-spinner"] .fui-spinner__dot, [data-cui-comp="ui-spinner"] .fui-spinner__cell { animation: fui-spinner-breathe 2.4s var(--easing-ease-in-out, ease-in-out) infinite both; transform: none; }`)+cssVisuallyHiddenNoBorder(`.fui-visually-hidden`)+`@media (forced-colors: active) {
  [data-cui-comp="ui-spinner"] .fui-spinner__ring { forced-color-adjust: none; border-color: GrayText; border-top-color: Highlight; }
  [data-cui-comp="ui-spinner"] .fui-spinner__dot, [data-cui-comp="ui-spinner"] .fui-spinner__cell { forced-color-adjust: none; background: CanvasText; }
}`)
	dividerStyle = registerStaticStyle("ui-divider", `[data-cui-comp="ui-divider"] { border: 0; background: var(--color-border, #E4E4E7); }
:where(hr)[data-cui-comp="ui-divider"] { block-size: 1px; inline-size: 100%; margin: var(--spacing-md, 8px) 0; }
:where([data-cui-comp="ui-divider"]).fui-divider--vertical { display: inline-block; inline-size: 1px; block-size: 1em; margin: 0 var(--spacing-sm, 4px); vertical-align: middle; }
:where([data-cui-comp="ui-divider"]).fui-divider--labelled { display: flex; align-items: center; gap: var(--spacing-md, 8px); margin: var(--spacing-md, 8px) 0; background: transparent; color: var(--color-text-muted, #52525B); font-size: var(--text-sm, 0.875rem); font-weight: var(--font-weight-medium); }
[data-cui-comp="ui-divider"] .fui-divider__line { flex: 1 1 0; block-size: 1px; background: var(--color-border, #E4E4E7); }
`+cssForcedColors(`[data-cui-comp="ui-divider"]:not(.fui-divider--labelled), [data-cui-comp="ui-divider"] .fui-divider__line { forced-color-adjust: none; background: CanvasText; }`))
)

func gridMinStepsCSS() string {
	var b strings.Builder
	for n := 1; n <= 64; n++ {
		fmt.Fprintf(&b, "[data-cui-comp=\"ui-layout\"].fui-grid[data-min=\"%drem\"] { --ui-grid-min: %drem; }\n", n, n)
	}
	return b.String()
}

func layoutCSS(_ style.Theme) string {
	return staticCSS("layout.css") + gridMinStepsCSS() + staticCSS("layout_2.css")
}

func cardCSS(t style.Theme) string {
	return staticCSS("card.css") +
		style.BelowMD(t) +
		staticCSS("card_2.css") +
		customModsCSS(cardMods, "ui-card", "fui-card", t)
}

func imageCSS(_ style.Theme) string {
	return staticCSS("image.css")
}

func toggleCSS(t style.Theme) string {
	return staticCSS("toggle.css") + style.BelowMD(t) + staticCSS("toggle_2.css")
}

func tooltipCSS(_ style.Theme) string {
	return staticCSS("tooltip.css")
}

func tagCSS(t style.Theme) string {
	return staticCSS("tag.css") + style.BelowMD(t) + staticCSS("tag_2.css") + customStatusCSS("ui-tag", "fui-tag", t)
}

func spinnerCSS(_ style.Theme) string {
	return staticCSS("spinner.css")
}

func dividerCSS(_ style.Theme) string {
	return staticCSS("divider.css")
}

func stickyCSS(_ style.Theme) string {
	return staticCSS("sticky.css")
}

func aspectRatioCSS(_ style.Theme) string {
	return staticCSS("aspectRatio.css")
}
