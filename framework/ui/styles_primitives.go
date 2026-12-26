package ui

import (
	"fmt"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

var (
	layoutStyle      = registry.RegisterStyle("ui-layout", layoutCSS)
	stickyStyle      = registry.RegisterStyle("ui-sticky", stickyCSS)
	aspectRatioStyle = registry.RegisterStyle("ui-aspect-ratio", aspectRatioCSS)
	cardStyle        = registry.RegisterStyle("ui-card", cardCSS)
	imageStyle       = registry.RegisterStyle("ui-image", imageCSS)
	toggleStyle      = registry.RegisterStyle("ui-toggle", toggleCSS)
	tooltipStyle     = registry.RegisterStyle("ui-tooltip", tooltipCSS)
	tagStyle         = registry.RegisterStyle("ui-tag", tagCSS)
	spinnerStyle     = registry.RegisterStyle("ui-spinner", spinnerCSS)
	dividerStyle     = registry.RegisterStyle("ui-divider", dividerCSS)
)

func gridMinStepsCSS() string {
	var b strings.Builder
	for n := 1; n <= 64; n++ {
		fmt.Fprintf(&b, "[data-cui-comp=\"ui-layout\"].fui-grid[data-min=\"%drem\"] { --ui-grid-min: %drem; }\n", n, n)
	}
	return b.String()
}

func layoutCSS(_ style.Theme) string {
	return `[data-cui-comp="ui-layout"] {
  box-sizing: border-box;
}
[data-cui-comp="ui-layout"].fui-stack--trim-margins > * { margin-block: 0; }
/* Screen: the page column — at least one viewport tall, last child
   pushed to the bottom, so a short page keeps its footer at the
   bottom of the screen. margin-block-start:auto (not justify-content)
   so earlier children and their gaps keep their rhythm. */
:where([data-cui-comp="ui-layout"]).fui-stack--screen { min-block-size: 100dvh; }
[data-cui-comp="ui-layout"].fui-stack--screen > :last-child { margin-block-start: auto; }
/* StickyHeader: the page frame pins its banner and publishes the
   banner's height as --ui-sticky-top, the offset every sticky part
   below it reads. The banner paints one step above content stickies:
   at a container's end they move above their offset and behind it. */
:where([data-cui-comp="ui-layout"]).fui-stack--sticky-header { --ui-sticky-top: calc(var(--size-header-height, 56px) + var(--fui-safe-block-start, 0px)); }
:where([data-cui-comp="ui-layout"]).fui-stack--sticky-header > header { position: sticky; inset-block-start: var(--fui-safe-block-start, 0px); z-index: calc(var(--z-sticky, 200) + 1); }
/* A focused control scrolls clear of the sticky bars (WCAG 2.4.11).
   The browser counts a control behind the header as in view and leaves
   it there; a scroll margin of the published offset (plus a phone
   sheet's bar and the focus ring's room) makes it scroll out. A control
   in a sticky bar is already where the bar holds it, and the browser
   does not scroll for it. */
:where([data-cui-comp="ui-layout"].fui-stack--sticky-header :is(:focus, :target)) {
  scroll-margin-block-start: calc(var(--ui-sticky-top, 0px) + var(--ui-sheet-bar-offset, 0px) + var(--spacing-sm, 4px));
}
:where([data-cui-comp="ui-layout"]).fui-stack {
  display: flex;
  flex-direction: column;
  gap: var(--ui-layout-gap-md, var(--spacing-md, 8px));
}
:where([data-cui-comp="ui-layout"]).fui-cluster {
  display: flex;
  flex-direction: row;
  flex-wrap: wrap;
  gap: var(--ui-layout-gap-md, var(--spacing-md, 8px));
  align-items: center;
}
[data-cui-comp="ui-layout"].fui-cluster--nowrap { flex-wrap: nowrap; }
/* Shrink: the row narrows below its content, the last child takes the
   squeeze, and the earlier children keep their size. */
:where([data-cui-comp="ui-layout"]).fui-cluster--shrink { min-inline-size: 0; }
[data-cui-comp="ui-layout"].fui-cluster--shrink > :not(:last-child) { flex-shrink: 0; }
[data-cui-comp="ui-layout"].fui-cluster--shrink > :last-child { min-inline-size: 0; }

:where([data-cui-comp="ui-layout"]).fui-grid {
  display: grid;
  gap: var(--ui-layout-gap-md, var(--spacing-md, 8px));
  /* min(…, 100%): a column minimum wider than the container (a 24rem
     card grid on a phone) shrinks to the container instead of
     overflowing it. */
  grid-template-columns: repeat(auto-fit, minmax(min(var(--ui-grid-min, 16rem), 100%), 1fr));
}
[data-cui-comp="ui-layout"].fui-grid--fill {
  grid-template-columns: repeat(auto-fill, minmax(min(var(--ui-grid-min, 16rem), 100%), 1fr));
}
/* GridConfig.Min rides on data-min (no inline style under the CSP).
   Where typed attr() is supported the attribute IS the minimum, any
   length; elsewhere the whole-rem steps below cover 1rem–64rem, the
   range the framework and its generators emit. */
@supports (width: attr(data-min type(<length>))) {
  [data-cui-comp="ui-layout"].fui-grid[data-min] { --ui-grid-min: attr(data-min type(<length>), 16rem); }
}
` + gridMinStepsCSS() + `

:where([data-cui-comp="ui-layout"]).fui-center {
  display: flex;
  align-items: center;
  justify-content: center;
}
:where([data-cui-comp="ui-layout"]).fui-center--viewport { min-block-size: 100vh; min-block-size: 100dvh; }
:where([data-cui-comp="ui-layout"]).fui-center--screen   { min-block-size: 100dvh; }

:where([data-cui-comp="ui-layout"]).fui-spacer {
  flex: 1 1 auto;
  align-self: stretch;
}

[data-cui-comp="ui-layout"].fui-box { background: transparent; }
[data-cui-comp="ui-layout"].fui-box--surface {
  background: var(--color-surface, #FFFFFF);
  border-radius: var(--radii-md, 8px);
}
[data-cui-comp="ui-layout"].fui-box--outlined {
  border: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7);
  border-radius: var(--radii-md, 8px);
}
/* Bounded: a scrolling window at a fixed cap. Knob: --ui-box-bounded-size.
   It scrolls on its own, so a sticky part inside pins to its top, not
   under the page header. */
:where([data-cui-comp="ui-layout"]).fui-box--bounded {
  max-block-size: var(--ui-box-bounded-size, 20rem);
  overflow: auto;
  overscroll-behavior: contain;
  --ui-sticky-top: 0px;
}
:where([data-cui-comp="ui-layout"]).fui-box--bounded:focus-visible {
  outline: var(--stroke-focus, 2px) solid var(--color-text-subtle);
  outline-offset: var(--stroke-focus-offset, 2px);
}
[data-cui-comp="ui-layout"].fui-box--pad-sm { padding: var(--spacing-sm, 4px); }
[data-cui-comp="ui-layout"].fui-box--pad-md { padding: var(--spacing-md, 8px); }
[data-cui-comp="ui-layout"].fui-box--pad-lg { padding: var(--spacing-lg, 16px); }
[data-cui-comp="ui-layout"].fui-box--pad-xl { padding: var(--spacing-xl, 24px); }

/* gap modifiers — apply to ui-stack/ui-cluster/ui-grid. Knobs:
   --ui-layout-gap-xs/-sm/-md/-lg/-xl/-2xl, each defaulting to its
   spacing token. A gap is the room between things, not the padding
   inside them, so a theme whose cards cast a hard offset shadow widens
   the gaps without inflating every padding on the spacing scale. */
[data-cui-comp="ui-layout"].fui-layout--gap-none { gap: 0; }
[data-cui-comp="ui-layout"].fui-layout--gap-xs   { gap: var(--ui-layout-gap-xs, var(--spacing-xs, 2px)); }
[data-cui-comp="ui-layout"].fui-layout--gap-sm   { gap: var(--ui-layout-gap-sm, var(--spacing-sm, 4px)); }
[data-cui-comp="ui-layout"].fui-layout--gap-lg   { gap: var(--ui-layout-gap-lg, var(--spacing-lg, 16px)); }
[data-cui-comp="ui-layout"].fui-layout--gap-xl   { gap: var(--ui-layout-gap-xl, var(--spacing-xl, 24px)); }
[data-cui-comp="ui-layout"].fui-layout--gap-2xl  { gap: var(--ui-layout-gap-2xl, var(--spacing-2xl, 32px)); }

/* alignment modifiers. */
[data-cui-comp="ui-layout"].fui-layout--align-start    { align-items: flex-start; }
[data-cui-comp="ui-layout"].fui-layout--align-center   { align-items: center; }
[data-cui-comp="ui-layout"].fui-layout--align-end      { align-items: flex-end; }
[data-cui-comp="ui-layout"].fui-layout--align-baseline { align-items: baseline; }
[data-cui-comp="ui-layout"].fui-layout--align-stretch  { align-items: stretch; }

[data-cui-comp="ui-layout"].fui-layout--justify-start   { justify-content: flex-start; }
[data-cui-comp="ui-layout"].fui-layout--justify-center  { justify-content: center; }
[data-cui-comp="ui-layout"].fui-layout--justify-end     { justify-content: flex-end; }
[data-cui-comp="ui-layout"].fui-layout--justify-between { justify-content: space-between; }
[data-cui-comp="ui-layout"].fui-layout--justify-around  { justify-content: space-around; }`
}

func cardCSS(t style.Theme) string {
	return `[data-cui-comp="ui-card"] {
  display: flex;
  flex-direction: column;
  background: var(--color-surface);
  color: var(--color-text);
  border: var(--stroke-thin, 1px) solid var(--color-border);
  border-radius: var(--radii-xl);
  box-shadow: var(--shadow-xs);
  overflow: clip;
  text-decoration: none;
}
/* Anchored cards clear a sticky header on fragment and SPA pushState
   scrollIntoView navigation, reading the same scroll-margin knob as
   ui.Section and ui.Markdown headings. */
[data-cui-comp="ui-card"][id] {
  scroll-margin-block-start: var(--ui-section-scroll-margin, calc(var(--ui-sticky-top, 0px) + var(--ui-sheet-bar-offset, 0px)));
}
[data-cui-comp="ui-card"].fui-card--outlined {
  box-shadow: none;
}
[data-cui-comp="ui-card"].fui-card--flat {
  box-shadow: none;
  border-color: transparent;
  background: transparent;
}
[data-cui-comp="ui-card"].fui-card--interactive {
  transition: border-color var(--duration-fast, 150ms) var(--easing-ease-in-out, ease),
              box-shadow var(--duration-fast, 150ms) ease,
              translate var(--duration-fast, 150ms) ease;
  cursor: pointer;
}
/* Knobs: --ui-card-hover-shadow / -active-shadow and
   --ui-card-hover-translate / -active-translate, each falling back to
   the shared --ui-press-* knob, then to the state before it. */
[data-cui-comp="ui-card"].fui-card--interactive:hover {
  border-color: var(--color-border-strong);
  box-shadow: var(--ui-card-hover-shadow, var(--ui-press-hover-shadow, var(--shadow-sm)));
  translate: var(--ui-card-hover-translate, var(--ui-press-hover-translate, none));
}
[data-cui-comp="ui-card"].fui-card--interactive:active {
  box-shadow: var(--ui-card-active-shadow, var(--ui-press-active-shadow, var(--ui-card-hover-shadow, var(--ui-press-hover-shadow, var(--shadow-sm)))));
  translate: var(--ui-card-active-translate, var(--ui-press-active-translate, var(--ui-card-hover-translate, var(--ui-press-hover-translate, none))));
}
[data-cui-comp="ui-card"].fui-card--interactive[aria-current="page"] {
  background: var(--color-surface-soft);
  border-color: var(--color-text);
}
[data-cui-comp="ui-card"].fui-card--interactive:focus-visible {
  outline: var(--stroke-focus, 2px) solid var(--color-text-subtle);
  outline-offset: var(--stroke-focus-offset, 2px);
}
/* HeadingHref: the heading's link is the card's one link, stretched over
   the card by its ::after; the header action, the footer and the body's
   own controls sit above it and stay clickable. A card nested in the
   body is lifted whole, not its heading link, whose ::after must still
   stretch over the inner card. The ring is drawn on the
   card when the link has keyboard focus. */
:where([data-cui-comp="ui-card"].fui-card--stretched) { position: relative; }
[data-cui-comp="ui-card"].fui-card--stretched .fui-card__heading-link {
  color: inherit;
  text-decoration: none;
  outline: none;
}
[data-cui-comp="ui-card"].fui-card--stretched .fui-card__heading-link::after {
  content: "";
  position: absolute;
  inset: 0;
  border-radius: inherit;
}
[data-cui-comp="ui-card"].fui-card--stretched :is(.fui-card__action, .fui-card__footer),
[data-cui-comp="ui-card"].fui-card--stretched .fui-card__body :is(a[href]:not(.fui-card__heading-link), button, input, select, textarea, summary, label, iframe, video, audio, img[usemap], [tabindex], [role="button"], [role="link"], [contenteditable]:not([contenteditable="false"]), .fui-card) {
  position: relative;
  z-index: 1;
}
[data-cui-comp="ui-card"].fui-card--stretched:has(.fui-card__heading-link:focus-visible) {
  outline: var(--stroke-focus, 2px) solid var(--color-text-subtle);
  outline-offset: var(--stroke-focus-offset, 2px);
}
[data-cui-comp="ui-layout"].fui-grid > [data-cui-comp="ui-card"]:not(.fui-card--row) {
  container: fui-card / inline-size;
}
[data-cui-comp="ui-card"] .fui-card__inner {
  display: flex;
  flex-direction: column;
  flex: 1 1 auto;
}
[data-cui-comp="ui-card"] .fui-card__header {
  padding: var(--spacing-xl, 24px) var(--spacing-xl, 24px) 0;
  display: flex;
  flex-direction: column;
  gap: calc(var(--spacing-sm, 4px) * 1.5);
}
/* The header pads its own bottom when no body follows it: it is the
   last child, or the always-drawn body slot after it is empty (with or
   without a footer below). */
[data-cui-comp="ui-card"] .fui-card__header:last-child,
[data-cui-comp="ui-card"] .fui-card__header:has(+ .fui-card__body:empty) { padding-block-end: var(--spacing-xl, 24px); }
/* With an Action the header is two columns: the heading and its
   description, then the control at the end, level with the heading. */
[data-cui-comp="ui-card"] .fui-card__header:has(> .fui-card__action) {
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto;
  column-gap: var(--spacing-md, 8px);
}
[data-cui-comp="ui-card"] .fui-card__action {
  grid-column: 2;
  grid-row: 1 / span 2;
  align-self: start;
  display: flex;
  align-items: center;
  gap: var(--spacing-sm, 4px);
}
@container fui-card (inline-size <= 24rem) {
  [data-cui-comp="ui-card"]:not(.fui-card--row) .fui-card__header:has(> .fui-card__action) {
    grid-template-columns: minmax(0, 1fr);
    row-gap: var(--spacing-sm, 4px);
  }
  [data-cui-comp="ui-card"]:not(.fui-card--row) .fui-card__header:has(> .fui-card__action) > .fui-card__action {
    grid-column: 1;
    grid-row: auto;
    flex-wrap: wrap;
    margin-block-start: var(--spacing-xs, 2px);
  }
}
@media ` + style.BelowMD(t) + ` {
  [data-cui-comp="ui-card"]:not(.fui-card--row) .fui-card__header:has(> .fui-card__action) {
    grid-template-columns: minmax(0, 1fr);
    row-gap: var(--spacing-sm, 4px);
  }
  [data-cui-comp="ui-card"]:not(.fui-card--row) .fui-card__header:has(> .fui-card__action) > .fui-card__action {
    grid-column: 1;
    grid-row: auto;
    flex-wrap: wrap;
    margin-block-start: var(--spacing-xs, 2px);
  }
}
[data-cui-comp="ui-card"] .fui-card__heading {
  margin: 0;
  font-size: var(--text-base, 1rem);
  font-weight: var(--font-weight-semibold);
  letter-spacing: var(--tracking-snug, -0.01em);
  line-height: calc(var(--leading-snug, 1.4) - 0.1);
  color: var(--color-text);
  overflow-wrap: anywhere;
  text-wrap: balance;
}
[data-cui-comp="ui-card"] .fui-card__description {
  margin: 0;
  font-size: var(--text-sm, 0.875rem);
  color: var(--color-text-muted);
  overflow-wrap: anywhere;
}
[data-cui-comp="ui-card"] .fui-card__body {
  padding: var(--spacing-xl, 24px);
  color: var(--color-text);
  flex: 1 1 auto;
}
/* The primitive always draws the body node — it is where an island
   swap lands — so the sheet collapses it when empty: a card with no
   body content gains no space. */
[data-cui-comp="ui-card"] .fui-card__body:empty { display: none; }
[data-cui-comp="ui-card"] .fui-card__header + .fui-card__body {
  padding-top: var(--spacing-lg, 16px);
}
[data-cui-comp="ui-card"] .fui-card__footer {
  margin-top: auto;
  padding: var(--spacing-lg, 16px) var(--spacing-xl, 24px);
  border-top: var(--stroke-thin, 1px) solid var(--color-border);
  display: flex;
  align-items: center;
  gap: var(--spacing-md, 8px);
}
[data-cui-comp="ui-card"].fui-card--row { box-shadow: none; border-color: transparent; border-radius: var(--radii-sm); background: transparent; overflow: visible; }
[data-cui-comp="ui-card"].fui-card--row.fui-card--interactive:hover { transform: none; translate: none; box-shadow: none; background: var(--color-surface-soft); }
[data-cui-comp="ui-card"].fui-card--row.fui-card--interactive:active { translate: none; box-shadow: none; }
[data-cui-comp="ui-card"].fui-card--row.fui-card--interactive[aria-current="page"] { border-color: var(--color-border-strong); }
[data-cui-comp="ui-card"].fui-card--row .fui-card__inner { display: grid; grid-template-columns: minmax(0, 1fr) fit-content(45%); align-items: center; gap: var(--spacing-xs) var(--spacing-sm); padding: var(--spacing-xs) var(--spacing-sm); }
:where([data-cui-comp="ui-card"]:not(:has(> .fui-card__inner))).fui-card--row { display: grid; grid-template-columns: minmax(0, 1fr) fit-content(45%); align-items: center; gap: var(--spacing-xs, 2px) var(--spacing-sm, 4px); padding: var(--spacing-md, 8px) var(--spacing-md, 8px); }
[data-cui-comp="ui-card"].fui-card--row .fui-card__header { display: contents; }
[data-cui-comp="ui-card"].fui-card--row .fui-card__heading { grid-column: 1; grid-row: 1; font-size: var(--text-xs); font-weight: var(--font-weight-normal); color: var(--color-text-muted); }
[data-cui-comp="ui-card"].fui-card--row .fui-card__action { grid-column: 2; grid-row: 1; align-self: center; }
[data-cui-comp="ui-card"].fui-card--row .fui-card__description { grid-column: 1 / -1; grid-row: 2; color: var(--color-text); line-height: calc(var(--leading-snug, 1.4) - 0.1); }
[data-cui-comp="ui-card"].fui-card--row .fui-card__body { grid-column: 2; grid-row: 1; padding: 0; }
[data-cui-comp="ui-card"].fui-card--row:has(.fui-card__action) .fui-card__body { grid-column: 1 / -1; grid-row: 3; }
[data-cui-comp="ui-card"].fui-card--row .fui-card__footer { grid-column: 1 / -1; padding: 0; border-top: 0; font-size: var(--text-xs, 0.75rem); gap: var(--spacing-sm, 4px); }` +
		customModsCSS(cardMods, "ui-card", "fui-card", t)
}

func imageCSS(_ style.Theme) string {
	return `[data-cui-comp="ui-image"] {
  display: inline-block;
  position: relative;
  max-inline-size: 100%;
  overflow: hidden;
  line-height: 0;
  /* contain ensures the aspect-ratio rules below don't bleed out. */
  contain: layout style;
}
[data-cui-comp="ui-image"] .fui-image__img {
  display: block;
  max-inline-size: 100%;
  block-size: auto;
  object-fit: cover;
  background: var(--color-surface-soft, #F4F4F5);
}
[data-cui-comp="ui-image"].fui-image--fit-contain .fui-image__img { object-fit: contain; }
[data-cui-comp="ui-image"].fui-image--fit-fill    .fui-image__img { object-fit: fill;    }
/* The root is included so its own background (which --placeheld sets, to
   back the letterbox bars) is rounded too — otherwise its square corners
   peek out around the rounded image. */
[data-cui-comp="ui-image"].fui-image--rounded,
[data-cui-comp="ui-image"].fui-image--rounded     .fui-image__img,
[data-cui-comp="ui-image"].fui-image--rounded     .fui-image__lqip,
[data-cui-comp="ui-image"].fui-image--rounded     picture {
  border-radius: var(--radii-md, 8px);
}

/* Low-quality placeholder: a decoded BlurHash or tiny LQIP, stacked behind
   the real image so something content-shaped is on screen before the real
   pixels land. It is an element rather than a background because a data URL
   is per-instance data and this project cannot emit per-instance CSS —
   inline style attributes are blocked by the CSP and by the
   noinlinestyles linter, and a data URL cannot be enumerated into a class.

   Both layers are positioned, so paint order follows tree order: the
   placeholder is emitted first and the real image covers it. No z-index and
   no JavaScript are involved, and the placeholder is simply left in place
   once the image has loaded. */
[data-cui-comp="ui-image"] .fui-image__lqip {
  position: absolute;
  inset: 0;
  inline-size: 100%;
  block-size: 100%;
  object-fit: cover;
}
[data-cui-comp="ui-image"] .fui-image__img,
[data-cui-comp="ui-image"] picture {
  position: relative;
}
/* The placeholder must letterbox exactly like the image in front of it.
   Without this, a fit-contain image (which does not fill its box) would show
   a cover-cropped blur through the empty bars — permanently, since the
   placeholder is never removed. */
[data-cui-comp="ui-image"].fui-image--fit-contain .fui-image__lqip { object-fit: contain; }
[data-cui-comp="ui-image"].fui-image--fit-fill    .fui-image__lqip { object-fit: fill;    }
/* With a placeholder present the grey resting fill moves to the root, so it
   still backs the letterbox bars while the blur — not the grey — is what
   shows through the image itself. */
[data-cui-comp="ui-image"].fui-image--placeheld {
  background: var(--color-surface-soft, #F4F4F5);
}
[data-cui-comp="ui-image"].fui-image--placeheld .fui-image__img {
  background: transparent;
}
[data-cui-comp="ui-image"].fui-image--aspect-1-1  .fui-image__img { aspect-ratio: 1 / 1;  inline-size: 100%; block-size: auto; }
[data-cui-comp="ui-image"].fui-image--aspect-4-3  .fui-image__img { aspect-ratio: 4 / 3;  inline-size: 100%; block-size: auto; }
[data-cui-comp="ui-image"].fui-image--aspect-16-9 .fui-image__img { aspect-ratio: 16 / 9; inline-size: 100%; block-size: auto; }
[data-cui-comp="ui-image"].fui-image--aspect-21-9 .fui-image__img { aspect-ratio: 21 / 9; inline-size: 100%; block-size: auto; }
[data-cui-comp="ui-image"].fui-image--aspect-3-4  .fui-image__img { aspect-ratio: 3 / 4;  inline-size: 100%; block-size: auto; }

/* Decorative class — allows alt="" without alt-text warnings. */
[data-cui-comp="ui-image"].fui-image--decorative .fui-image__img {
  /* visual same as default; the marker exists for the linter / a11y
     audit to know empty alt is intentional. */
}`
}

func toggleCSS(t style.Theme) string {
	return `/* Choice rows are drawn from the native input itself
   (appearance: none): headless.Choice's anatomy has no indicator
   span, and an input cannot host a pseudo-element — so the box, the
   dot and the switch's thumb are background layers keyed to :checked.
   The row keeps its own wrapping-label structure and deliberately
   ignores the field sheet's --fui-field-columns: a choice row is one
   inline run, not a label track above a control track. */
.fui-choice {
  display: inline-flex;
  flex-wrap: nowrap;
  align-items: center;
  gap: var(--spacing-md, 8px);
  cursor: pointer;
  /* Token-scaled touch target; the label wrap is the accessible
     target (WCAG 2.5.8), the row keeps the comfortable height. The
     height counts the inset: a checkbox in a table row is the target's
     height, not 8px more. */
  box-sizing: border-box;
  min-block-size: var(--spacing-touch-target, 44px);
  padding-block: var(--spacing-sm, 4px);
}
.fui-choice__input {
  appearance: none;
  -webkit-appearance: none;
  flex-shrink: 0;
  box-sizing: border-box;
  inline-size: var(--ui-choice-box-size, 1.25rem);
  block-size: var(--ui-choice-box-size, 1.25rem);
  margin: 0;
  /* An unchecked box is drawn by its border alone, so the border is a
     control boundary (WCAG 1.4.11, 3:1), not a hairline: text-subtle
     clears it in both schemes, border-strong does not. */
  border: var(--stroke-thin, 1px) solid var(--ui-control-border, var(--color-text-subtle));
  background: var(--color-surface);
  box-shadow: var(--shadow-xs);
  cursor: inherit;
  transition: background-color var(--duration-fast, 150ms) var(--easing-ease-in-out, ease),
              border-color var(--duration-fast, 150ms) ease;
}
.fui-choice__text {
  flex: 1 1 auto;
  font-size: var(--text-sm);
  color: var(--color-text, #09090B);
  line-height: var(--leading-snug, 1.4);
  min-inline-size: 0;
}
.fui-choice:has(.fui-choice__hint) {
  align-items: flex-start;
}
.fui-choice__hint {
  display: block;
  margin-block-start: var(--spacing-xs, 2px);
  font-size: var(--text-sm, 0.875rem);
  color: var(--color-text-muted, #52525B);
}

/* ─── Checkbox: the check is two gradient strokes, so its ink is a
   token (--color-primary-fg) rather than a hex baked into an SVG.
   Each stroke is the 50% line of a corner-keyword gradient, which
   runs exactly corner to corner of its tile whatever the tile's
   aspect: "to top right" draws the short leg (\) and "to bottom
   right" the long leg (/), and the two tiles share the corner where
   the legs meet. Angle gradients (45deg, 135deg) only hit the corners
   of a square tile, which drew a broken, crossed mark. ─── */
.fui-choice--checkbox .fui-choice__input {
  border-radius: calc(var(--radii-sm) - 2px);
}
.fui-choice--checkbox .fui-choice__input:checked {
  background-color: var(--color-primary, #18181B);
  border-color: var(--color-primary, #18181B);
  background-image:
    linear-gradient(to top right, transparent calc(50% - 1px), var(--color-primary-fg, #FFFFFF) calc(50% - 1px), var(--color-primary-fg, #FFFFFF) calc(50% + 1px), transparent calc(50% + 1px)),
    linear-gradient(to bottom right, transparent calc(50% - 1px), var(--color-primary-fg, #FFFFFF) calc(50% - 1px), var(--color-primary-fg, #FFFFFF) calc(50% + 1px), transparent calc(50% + 1px));
  background-repeat: no-repeat;
  background-size: 5px 5px, 8px 9px;
  background-position: 3px 8px, 7px 4px;
}

/* A mixed box (a select-all over a partial selection) is a filled box
   with a bar. */
.fui-choice--checkbox .fui-choice__input:indeterminate {
  background-color: var(--color-primary, #18181B);
  border-color: var(--color-primary, #18181B);
  background-image: linear-gradient(var(--color-primary-fg, #FFFFFF), var(--color-primary-fg, #FFFFFF));
  background-repeat: no-repeat;
  background-size: 50% 2px;
  background-position: center;
}

/* ─── Radio: the dot is a hard-stop radial gradient. ─── */
.fui-choice--radio .fui-choice__input {
  border-radius: 50%;
}
.fui-choice--radio .fui-choice__input:checked {
  border-color: var(--color-primary, #18181B);
  background-image: radial-gradient(circle at center, var(--color-primary, #18181B) 0 5px, transparent 5.5px);
}

/* ─── Switch: the track IS the input; the thumb is a positioned
   gradient that slides with background-position. ─── */
.fui-switch {
  display: inline-flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--spacing-md, 8px);
  cursor: pointer;
  min-block-size: var(--spacing-touch-target, 44px);
  padding-block: var(--spacing-sm, 4px);
}
.fui-switch__input {
  appearance: none;
  -webkit-appearance: none;
  flex-shrink: 0;
  box-sizing: border-box;
  inline-size: var(--ui-switch-track-width, 2.25rem);
  block-size: var(--ui-switch-track-height, 1.25rem);
  margin: 0;
  border: var(--stroke-thin, 1px) solid var(--ui-control-border, var(--color-text-subtle));
  border-radius: var(--radii-full, 9999px);
  background-color: var(--color-surface-soft, #F4F4F5);
  background-image: radial-gradient(circle closest-side, var(--color-text-muted, #52525B) 0 80%, transparent 88%);
  background-repeat: no-repeat;
  background-size: calc(var(--ui-switch-track-height, 1.25rem) - var(--stroke-thin, 1px) * 2) calc(var(--ui-switch-track-height, 1.25rem) - var(--stroke-thin, 1px) * 2);
  background-position: left var(--stroke-thin, 1px) center;
  cursor: inherit;
  transition: background-color var(--duration-fast, 150ms) var(--easing-ease-in-out, ease),
              background-position var(--duration-fast, 150ms) ease;
}
.fui-switch__input:checked {
  background-color: var(--color-primary, #18181B);
  border-color: var(--color-primary, #18181B);
  background-image: radial-gradient(circle closest-side, var(--color-primary-fg, #FFFFFF) 0 82%, transparent 90%);
  background-position: right var(--stroke-thin, 1px) center;
}
/* The thumb starts and ends on the reading direction's sides. */
.fui-switch__input:dir(rtl) { background-position: right var(--stroke-thin, 1px) center; }
.fui-switch__input:checked:dir(rtl) { background-position: left var(--stroke-thin, 1px) center; }
@media ` + style.BelowMD(t) + `, (pointer: coarse) {
  .fui-switch,
  .fui-switch + :is(.fui-choice-field__error, .fui-choice-field__hint, [data-hui-field-error]) {
    --ui-switch-track-width: var(--ui-switch-track-width-touch, 3rem);
    --ui-switch-track-height: var(--ui-switch-track-height-touch, 1.75rem);
  }
}
.fui-switch__text {
  flex: 1 1 auto;
  font-size: var(--text-sm);
  color: var(--color-text, #09090B);
  line-height: var(--leading-snug, 1.4);
}

/* ─── Shared state styling, from the state attributes themselves. ─── */
.fui-choice__input:focus-visible,
.fui-switch__input:focus-visible {
  outline: var(--stroke-focus, 2px) solid var(--color-text-subtle);
  outline-offset: var(--stroke-focus-offset, 2px);
}
.fui-choice--checkbox .fui-choice__input:is(:user-invalid, [aria-invalid="true"]),
.fui-choice--radio .fui-choice__input:is(:user-invalid, [aria-invalid="true"]),
.fui-choice__input:is(:user-invalid, [aria-invalid="true"]),
.fui-switch__input:is(:user-invalid, [aria-invalid="true"]) {
  border-color: var(--color-danger, #B91C1C);
}
.fui-choice--radio .fui-choice__input:checked:is(:user-invalid, [aria-invalid="true"]) {
  background-image: radial-gradient(circle at center, var(--color-danger, #B91C1C) 0 5px, transparent 5.5px);
}
.fui-choice__input:disabled,
.fui-switch__input:disabled {
  opacity: var(--opacity-muted, 0.6);
  cursor: not-allowed;
}
.fui-choice:has(.fui-choice__input:disabled),
.fui-switch:has(.fui-switch__input:disabled) {
  opacity: var(--opacity-muted, 0.6);
  cursor: not-allowed;
}

/* ─── The errored-run shell: a standalone choice with a message. ─── */
.fui-choice-field {
  display: grid;
  gap: var(--spacing-xs, 2px);
  justify-items: start;
}
.fui-choice-field__error,
.fui-choice-field__hint,
.fui-choice + [data-hui-field-error],
.fui-switch + [data-hui-field-error] {
  margin: 0;
  /* Under the label's text, where a hint inside the label sits. */
  padding-inline-start: calc(var(--ui-choice-box-size, 1.25rem) + var(--spacing-md, 8px));
  font-size: var(--text-sm, 0.875rem);
}
.fui-switch + :is(.fui-choice-field__error, .fui-choice-field__hint, [data-hui-field-error]) {
  padding-inline-start: calc(var(--ui-switch-track-width, 2.25rem) + var(--spacing-md, 8px));
}
/* The row keeps its touch target, but its spare height goes above the
   label so the error reads as part of the choice it belongs to. */
.fui-choice:not(.fui-choice-group *):has(+ [data-hui-field-error]:not(:empty)) {
  padding-block-start: max(var(--spacing-sm, 4px), calc(var(--spacing-touch-target, 44px) - var(--ui-choice-box-size, 1.25rem) - var(--spacing-sm, 4px)));
}
/* The hook alias dresses the paragraph the runtime's form-errors module
   places after a bare choice or switch (see the field sheet's twin). */
.fui-choice-field__error,
.fui-choice + [data-hui-field-error],
.fui-switch + [data-hui-field-error] { color: var(--color-danger, #B91C1C); }
.fui-choice-field__hint { color: var(--color-text-muted, #52525B); }

/* ─── Choice groups: a real fieldset, laid out as a stack of rows. ─── */
.fui-choice-group {
  border: none;
  padding: 0;
  margin: 0;
  display: grid;
  gap: var(--spacing-sm, 4px);
}
.fui-choice-group__legend {
  font-weight: var(--font-weight-medium);
  font-size: var(--text-sm, 0.875rem);
  color: var(--color-text, #09090B);
  padding: 0;
  margin-bottom: var(--spacing-xs, 2px);
}
/* The same required mark a field's label carries, drawn from the same
   state attribute: an asterisk with empty alternative text, so the
   legend's accessible name stays clean. The rule itself is on the
   leaves' required attributes; this is the cue beside it. */
.fui-choice-group__legend[data-required]::after {
  content: " *";
  content: " *" / "";
  color: var(--color-danger, #B91C1C);
}
.fui-choice-group__hint,
.fui-choice-group__error {
  margin: 0;
  font-size: var(--text-sm, 0.875rem);
}
.fui-choice-group__hint  { color: var(--color-text-muted, #52525B); }
.fui-choice-group__error { color: var(--color-danger, #B91C1C); }

/* Forced colours (Windows high contrast) drop background images and
   author colours, which is all the tick, the dot and the thumb are
   drawn with. The controls opt out and redraw in system colours. */
@media (forced-colors: active) {
  .fui-choice__input,
  .fui-switch__input {
    forced-color-adjust: none;
    border-color: CanvasText;
    background-color: Canvas;
  }
  .fui-choice__input:focus-visible,
  .fui-switch__input:focus-visible { outline-color: Highlight; }
  .fui-choice__input:disabled,
  .fui-switch__input:disabled { border-color: GrayText; }
  .fui-choice--checkbox .fui-choice__input:checked {
    background-color: Highlight;
    border-color: Highlight;
    background-image:
      linear-gradient(to top right, transparent calc(50% - 1px), HighlightText calc(50% - 1px), HighlightText calc(50% + 1px), transparent calc(50% + 1px)),
      linear-gradient(to bottom right, transparent calc(50% - 1px), HighlightText calc(50% - 1px), HighlightText calc(50% + 1px), transparent calc(50% + 1px));
  }
  .fui-choice--checkbox .fui-choice__input:indeterminate {
    background-color: Highlight;
    border-color: Highlight;
    background-image: linear-gradient(HighlightText, HighlightText);
  }
  .fui-choice--radio .fui-choice__input:checked {
    border-color: Highlight;
    background-image: radial-gradient(circle at center, Highlight 0 5px, transparent 5.5px);
  }
  .fui-switch__input {
    background-image: radial-gradient(circle, CanvasText 0 58%, transparent 66%);
  }
  .fui-switch__input:checked {
    background-color: Highlight;
    border-color: Highlight;
    background-image: radial-gradient(circle, HighlightText 0 58%, transparent 66%);
  }
}`
}

func tooltipCSS(_ style.Theme) string {
	return `[data-cui-comp="ui-tooltip"] {
  /* The pop's distance from its trigger, by CSS and by the module. */
  --fui-tooltip-gap: calc(var(--spacing-sm, 4px) * 1.5);
  position: relative;
  display: inline-block;
  /* Allow keyboard focus on the wrapper for :focus-within to reveal
     the pop without requiring focus on a particular descendant
     element. */
}
[data-cui-comp="ui-tooltip"] .fui-tooltip__pop {
  display: none;
  position: absolute;
  inset-block-end: calc(100% + var(--fui-tooltip-gap));
  left: 50%;
  transform: translateX(-50%) translateY(4px);
  background: var(--color-text);
  color: var(--color-surface);
  padding: calc(var(--spacing-sm, 4px) * 1.5) calc(var(--spacing-sm, 4px) * 3);
  font-size: var(--text-xs, 0.75rem);
  line-height: var(--leading-tight, 1.2);
  border-radius: var(--radii-md);
  pointer-events: none;
  opacity: 0;
  visibility: hidden;
  inline-size: max-content;
  max-inline-size: var(--ui-tooltip-pop-max-width, 240px);
  z-index: var(--z-popover);
  transition: opacity var(--duration-fast, 150ms) var(--easing-ease-in-out, ease),
              transform var(--duration-fast, 150ms) ease,
              visibility 0s var(--duration-fast, 150ms);
}
[data-cui-comp="ui-tooltip"]:not([data-hui-tooltip-live]):hover .fui-tooltip__pop,
[data-cui-comp="ui-tooltip"]:not([data-hui-tooltip-live]):focus-within .fui-tooltip__pop {
  display: block;
  opacity: 1;
  visibility: visible;
  transform: translateX(-50%) translateY(0);
  transition-delay: 0s;
}

[data-cui-comp="ui-tooltip"].fui-tooltip--bottom .fui-tooltip__pop {
  inset-block-end: auto;
  inset-block-start: calc(100% + var(--fui-tooltip-gap));
  transform: translateX(-50%) translateY(-4px);
}
[data-cui-comp="ui-tooltip"].fui-tooltip--bottom:hover .fui-tooltip__pop,
[data-cui-comp="ui-tooltip"].fui-tooltip--bottom:focus-within .fui-tooltip__pop {
  transform: translateX(-50%) translateY(0);
}
[data-cui-comp="ui-tooltip"].fui-tooltip--left .fui-tooltip__pop {
  inset-block-end: 50%;
  left: auto;
  inset-inline-end: calc(100% + var(--fui-tooltip-gap));
  transform: translateY(50%) translateX(4px);
}
[data-cui-comp="ui-tooltip"].fui-tooltip--left:hover .fui-tooltip__pop,
[data-cui-comp="ui-tooltip"].fui-tooltip--left:focus-within .fui-tooltip__pop {
  transform: translateY(50%) translateX(0);
}
[data-cui-comp="ui-tooltip"].fui-tooltip--right .fui-tooltip__pop {
  inset-block-end: 50%;
  left: auto;
  inset-inline-start: calc(100% + var(--fui-tooltip-gap));
  transform: translateY(50%) translateX(-4px);
}
[data-cui-comp="ui-tooltip"].fui-tooltip--right:hover .fui-tooltip__pop,
[data-cui-comp="ui-tooltip"].fui-tooltip--right:focus-within .fui-tooltip__pop {
  transform: translateY(50%) translateX(0);
}

@media (prefers-reduced-motion: reduce) {
  [data-cui-comp="ui-tooltip"] .fui-tooltip__pop { transition: none; transform: translateX(-50%) translateY(0); }
}

/* Raised by headless-tooltip: the pop is a manual popover in the top
   layer, shown and hidden by the module, so :hover no longer shows it
   and no ancestor's overflow clips it. It takes the pointer, so it can
   be hovered. The module places it where anchor positioning is absent;
   the block below places it where it is present. */
[data-cui-comp="ui-tooltip"][data-hui-tooltip-live] .fui-tooltip__pop[popover] {
  position: fixed;
  inset: auto;
  block-size: max-content;
  margin: 0;
  border: 0;
  overflow: visible;
  transform: none;
  pointer-events: auto;
  opacity: 0;
  visibility: hidden;
  transition: none;
}
[data-cui-comp="ui-tooltip"][data-hui-tooltip-live] .fui-tooltip__pop[popover]::backdrop {
  display: none;
}
[data-cui-comp="ui-tooltip"][data-hui-tooltip-live] .fui-tooltip__pop[popover]:popover-open {
  display: block;
  opacity: 1;
  visibility: visible;
}
/* Forced colours turn the background to Canvas: a border keeps the pop's
   edge. */
@media (forced-colors: active) {
  [data-cui-comp="ui-tooltip"] .fui-tooltip__pop,
  [data-cui-comp="ui-tooltip"][data-hui-tooltip-live] .fui-tooltip__pop[popover] {
    border: var(--stroke-thin, 1px) solid CanvasText;
  }
}
@supports (anchor-scope: --x) and (position-area: top) {
  [data-cui-comp="ui-tooltip"][data-hui-tooltip-live] {
    anchor-name: --fui-tooltip;
    anchor-scope: --fui-tooltip;
  }
  [data-cui-comp="ui-tooltip"][data-hui-tooltip-live] .fui-tooltip__pop[popover] {
    position-anchor: --fui-tooltip;
    position-area: top;
    position-try-fallbacks: flip-block;
    margin: var(--fui-tooltip-gap);
  }
  [data-cui-comp="ui-tooltip"][data-hui-tooltip-live].fui-tooltip--bottom .fui-tooltip__pop[popover] { position-area: bottom; }
  [data-cui-comp="ui-tooltip"][data-hui-tooltip-live].fui-tooltip--left .fui-tooltip__pop[popover] { position-area: self-inline-start; position-try-fallbacks: flip-inline, bottom, top; }
  [data-cui-comp="ui-tooltip"][data-hui-tooltip-live].fui-tooltip--right .fui-tooltip__pop[popover] { position-area: self-inline-end; position-try-fallbacks: flip-inline, bottom, top; }
}`
}

func tagCSS(t style.Theme) string {
	return `[data-cui-comp="ui-tag"] {
  display: inline-flex;
  /* A chip keeps its own width in a flex column too (a Card header,
     a Stack), where a flex item with an auto width stretches. */
  inline-size: fit-content;
  align-items: center;
  gap: var(--spacing-xs, 2px);
  padding: var(--spacing-xs, 2px) var(--spacing-md, 8px);
  border: var(--stroke-thin, 1px) solid transparent;
  border-radius: var(--radii-md);
  font-size: var(--text-xs, 0.75rem);
  font-weight: var(--font-weight-medium);
  line-height: var(--ui-tag-line-height, 1rem);
  text-decoration: none;
  text-transform: var(--ui-tag-case, none);
  /* In a box narrower than the chip (a phone row's cell) the label
     ends with an ellipsis; the icon and the dismiss keep their size. */
  min-inline-size: 0;
}
[data-cui-comp="ui-tag"] .fui-tag__label {
  min-inline-size: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
[data-cui-comp="ui-tag"] .fui-tag__icon,
[data-cui-comp="ui-tag"] .fui-tag__dismiss {
  flex: none;
}
/* Same drawing as ui-badge: the tint is 15% of the status hue, the ink
   mixes the hue toward --color-text so it holds AA on the tint in
   either scheme. */
[data-cui-comp="ui-tag"].fui-tag--neutral {
  background: var(--color-surface-soft);
  color: var(--color-text);
  border-color: var(--color-border);
}
[data-cui-comp="ui-tag"].fui-tag--success {
  background: color-mix(in oklab, var(--color-success) 15%, var(--color-surface) 85%);
  color: color-mix(in oklab, var(--color-success) 55%, var(--color-text) 45%);
  border-color: color-mix(in oklab, var(--color-success) 30%, var(--color-surface) 70%);
}
[data-cui-comp="ui-tag"].fui-tag--warning {
  background: color-mix(in oklab, var(--color-warning) 15%, var(--color-surface) 85%);
  color: color-mix(in oklab, var(--color-warning) 55%, var(--color-text) 45%);
  border-color: color-mix(in oklab, var(--color-warning) 30%, var(--color-surface) 70%);
}
[data-cui-comp="ui-tag"].fui-tag--danger {
  background: color-mix(in oklab, var(--color-danger) 15%, var(--color-surface) 85%);
  color: color-mix(in oklab, var(--color-danger) 55%, var(--color-text) 45%);
  border-color: color-mix(in oklab, var(--color-danger) 30%, var(--color-surface) 70%);
}
[data-cui-comp="ui-tag"].fui-tag--info {
  background: color-mix(in oklab, var(--color-info) 15%, var(--color-surface) 85%);
  color: color-mix(in oklab, var(--color-info) 55%, var(--color-text) 45%);
  border-color: color-mix(in oklab, var(--color-info) 30%, var(--color-surface) 70%);
}
[data-cui-comp="ui-tag"].fui-tag--interactive {
  cursor: pointer;
  transition: border-color var(--duration-fast, 150ms) var(--easing-ease-in-out, ease), box-shadow var(--duration-fast, 150ms) var(--easing-ease-in-out, ease), translate var(--duration-fast, 150ms) var(--easing-ease-in-out, ease);
}
/* Knobs: --ui-tag-hover-shadow / -active-shadow and
   --ui-tag-hover-translate / -active-translate over the shared
   --ui-press-* knobs. */
[data-cui-comp="ui-tag"].fui-tag--interactive:hover {
  border-color: var(--color-border-strong);
  box-shadow: var(--ui-tag-hover-shadow, var(--ui-press-hover-shadow, none));
  translate: var(--ui-tag-hover-translate, var(--ui-press-hover-translate, none));
}
[data-cui-comp="ui-tag"].fui-tag--interactive:active {
  box-shadow: var(--ui-tag-active-shadow, var(--ui-press-active-shadow, var(--ui-tag-hover-shadow, var(--ui-press-hover-shadow, none))));
  translate: var(--ui-tag-active-translate, var(--ui-press-active-translate, var(--ui-tag-hover-translate, var(--ui-press-hover-translate, none))));
}
[data-cui-comp="ui-tag"]:focus-visible {
  outline: var(--stroke-focus, 2px) solid var(--color-text-subtle);
  outline-offset: var(--stroke-focus-offset, 2px);
}
[data-cui-comp="ui-tag"] .fui-tag__dismiss {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  inline-size: var(--ui-tag-dismiss-size, 1.1rem);
  block-size:  var(--ui-tag-dismiss-size, 1.1rem);
  margin-inline-end: calc(var(--spacing-sm, 4px) * -1);
  border: 0;
  background: transparent;
  color: inherit;
  opacity: var(--ui-tag-dismiss-opacity, 0.7);
  cursor: pointer;
  border-radius: 50%;
  font-size: var(--text-base, 1rem);
  line-height: 1;
  padding: 0;
  /* A dismiss with a DismissPath renders as an <a>; the × is an icon,
     not link text, so it carries no underline. */
  text-decoration: none;
}
[data-cui-comp="ui-tag"] .fui-tag__dismiss:hover { opacity: 1; background: color-mix(in oklab, currentColor 12%, transparent); }
@media ` + style.BelowMD(t) + `, (pointer: coarse) {
  [data-cui-comp="ui-tag"]:where(:has(> .fui-tag__dismiss)) {
    --ui-tag-dismiss-size: var(--spacing-touch-target, 44px);
    max-inline-size: 100%;
    padding-block: 0;
    padding-inline-end: 0;
    font-size: var(--text-sm, 0.875rem);
  }
  [data-cui-comp="ui-tag"] .fui-tag__dismiss { margin-inline-end: 0; }
}
[data-cui-comp="ui-tag"] .fui-tag__dismiss:focus-visible {
  outline: var(--stroke-focus, 2px) solid var(--color-text-subtle);
  outline-offset: var(--stroke-focus-offset, 2px);
}` + customStatusCSS("ui-tag", "fui-tag", t)
}

func spinnerCSS(_ style.Theme) string {
	return `[data-cui-comp="ui-spinner"] {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: var(--spacing-sm, 4px);
  --_spinner-size: var(--ui-spinner-size, 1.5rem);
}
[data-cui-comp="ui-spinner"].fui-spinner--sm { --ui-spinner-size: 1rem; }
[data-cui-comp="ui-spinner"].fui-spinner--lg { --ui-spinner-size: 2.5rem; }
:where([data-cui-comp="ui-spinner"]).fui-spinner--inline { display: inline-flex; }
[data-cui-comp="ui-spinner"] .fui-spinner__ring {
  display: inline-block;
  inline-size: var(--_spinner-size);
  block-size:  var(--_spinner-size);
  border-radius: 50%;
  border: var(--stroke-thick, 2px) solid var(--color-border, #E4E4E7);
  border-top-color: var(--color-primary, #18181B);
  animation: fui-spinner-rotate var(--duration-slow, 400ms) linear infinite;
}
[data-cui-comp="ui-spinner"] .fui-spinner__dots {
  display: inline-flex;
  align-items: center;
  gap: var(--spacing-sm, 4px);
}
[data-cui-comp="ui-spinner"] .fui-spinner__dot {
  display: inline-block;
  inline-size: calc(var(--_spinner-size) * 0.28);
  block-size:  calc(var(--_spinner-size) * 0.28);
  border-radius: 50%;
  background: var(--color-primary, #18181B);
  animation: fui-spinner-pulse 1.2s var(--easing-ease-in-out, ease-in-out) infinite both;
}
[data-cui-comp="ui-spinner"] .fui-spinner__dot:nth-child(1) { animation-delay: -0.32s; }
[data-cui-comp="ui-spinner"] .fui-spinner__dot:nth-child(2) { animation-delay: -0.16s; }

/* SpinnerGrid — 3×3 cells with a diagonal-ripple delay schedule. */
[data-cui-comp="ui-spinner"] .fui-spinner__grid {
  display: grid;
  grid-template-columns: repeat(3, 1fr);
  gap: calc(var(--_spinner-size) * 0.08);
  inline-size: var(--_spinner-size);
  block-size:  var(--_spinner-size);
}
[data-cui-comp="ui-spinner"] .fui-spinner__cell {
  display: block;
  background: var(--color-primary, #18181B);
  border-radius: calc(var(--radii-sm, 6px) / 3);
  animation: fui-spinner-grid 1.3s var(--easing-ease-in-out, ease-in-out) infinite both;
}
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
  40%           { opacity: 1;   transform: scale(1); }
}
@keyframes fui-spinner-grid {
  0%, 70%, 100% { opacity: var(--opacity-faint, 0.2); transform: scale(0.7); }
  35%           { opacity: 1;   transform: scale(1); }
}

/* Reduced motion stops the spin, the pulse and the ripple: every part
   holds still and only its opacity breathes, so the spinner still says
   "working" without anything moving. */
@keyframes fui-spinner-breathe {
  0%, 100% { opacity: 1; }
  50%      { opacity: var(--opacity-faint, 0.2); }
}
@media (prefers-reduced-motion: reduce) {
  [data-cui-comp="ui-spinner"] .fui-spinner__ring,
  [data-cui-comp="ui-spinner"] .fui-spinner__dot,
  [data-cui-comp="ui-spinner"] .fui-spinner__cell {
    animation: fui-spinner-breathe 2.4s var(--easing-ease-in-out, ease-in-out) infinite both;
    transform: none;
  }
}

.fui-visually-hidden {
  position: absolute;
  inline-size: 1px;
  block-size: 1px;
  padding: 0;
  margin: -1px;
  overflow: clip;
  clip-path: inset(50%);
  white-space: nowrap;
  border: 0;
}

/* Forced colours paint every border side one colour and every
   background Canvas, so the ring would not turn and the dots would
   vanish: system colours keep the motion visible. */
@media (forced-colors: active) {
  [data-cui-comp="ui-spinner"] .fui-spinner__ring {
    forced-color-adjust: none;
    border-color: GrayText;
    border-top-color: Highlight;
  }
  [data-cui-comp="ui-spinner"] .fui-spinner__dot,
  [data-cui-comp="ui-spinner"] .fui-spinner__cell {
    forced-color-adjust: none;
    background: CanvasText;
  }
}`
}

func dividerCSS(_ style.Theme) string {
	return `[data-cui-comp="ui-divider"] {
  border: 0;
  background: var(--color-border, #E4E4E7);
}
:where(hr)[data-cui-comp="ui-divider"] {
  block-size: 1px;
  inline-size: 100%;
  margin: var(--spacing-md, 8px) 0;
}
:where([data-cui-comp="ui-divider"]).fui-divider--vertical {
  display: inline-block;
  inline-size: 1px;
  block-size: 1em;
  margin: 0 var(--spacing-sm, 4px);
  vertical-align: middle;
}
:where([data-cui-comp="ui-divider"]).fui-divider--labelled {
  display: flex;
  align-items: center;
  gap: var(--spacing-md, 8px);
  margin: var(--spacing-md, 8px) 0;
  background: transparent;
  color: var(--color-text-muted, #52525B);
  font-size: var(--text-sm, 0.875rem);
  font-weight: var(--font-weight-medium);
}
[data-cui-comp="ui-divider"] .fui-divider__line {
  flex: 1 1 0;
  block-size: 1px;
  background: var(--color-border, #E4E4E7);
}
/* The line is a background, which forced colours paint as Canvas. */
@media (forced-colors: active) {
  [data-cui-comp="ui-divider"]:not(.fui-divider--labelled),
  [data-cui-comp="ui-divider"] .fui-divider__line {
    forced-color-adjust: none;
    background: CanvasText;
  }
}`
}

func stickyCSS(_ style.Theme) string {
	return `[data-cui-comp="ui-sticky"] {
  position: -webkit-sticky;
  position: sticky;
  z-index: var(--z-sticky, 200);
}
:where([data-cui-comp="ui-sticky"])[data-fui-z-tier="dropdown"] { z-index: var(--z-dropdown, 100); }
:where([data-cui-comp="ui-sticky"])[data-fui-z-tier="modal"]    { z-index: var(--z-modal, 300); }
:where([data-cui-comp="ui-sticky"])[data-fui-z-tier="popover"]  { z-index: var(--z-popover, 400); }
:where([data-cui-comp="ui-sticky"])[data-fui-z-tier="toast"]    { z-index: var(--z-toast, 500); }
[data-cui-comp="ui-sticky"]::after {
  content: "";
  position: absolute;
  inset-inline: 0;
  bottom: -1px;
  height: 1px;
  background: var(--color-border, #E4E4E7);
  opacity: 0;
  transition: opacity var(--duration-fast, 150ms);
}
/* Edge offsets. A top edge starts at --ui-sticky-top: under a
   StickyHeader page's header, or the window's top. */
:where([data-cui-comp="ui-sticky"]).fui-sticky--top { top: var(--ui-sticky-top, 0px); }
:where([data-cui-comp="ui-sticky"]).fui-sticky--bottom { bottom: 0; }
:where([data-cui-comp="ui-sticky"]).fui-sticky--offset-sm { top: calc(var(--ui-sticky-top, 0px) + var(--spacing-sm, 4px)); }
:where([data-cui-comp="ui-sticky"]).fui-sticky--offset-md { top: calc(var(--ui-sticky-top, 0px) + var(--spacing-md, 8px)); }
:where([data-cui-comp="ui-sticky"]).fui-sticky--offset-lg { top: calc(var(--ui-sticky-top, 0px) + var(--spacing-lg, 16px)); }
:where([data-cui-comp="ui-sticky"]).fui-sticky--offset-xl { top: calc(var(--ui-sticky-top, 0px) + var(--spacing-xl, 24px)); }
/* A bottom edge takes its offset from the bottom and leaves top alone:
   the offset rules above set top, which would also pin a bottom bar to
   the top of the viewport once it scrolls past. */
:where([data-cui-comp="ui-sticky"].fui-sticky--bottom):is(.fui-sticky--offset-0, .fui-sticky--offset-sm, .fui-sticky--offset-md, .fui-sticky--offset-lg, .fui-sticky--offset-xl) { top: auto; }
:where([data-cui-comp="ui-sticky"].fui-sticky--bottom).fui-sticky--offset-sm { bottom: var(--spacing-sm, 4px); }
:where([data-cui-comp="ui-sticky"].fui-sticky--bottom).fui-sticky--offset-md { bottom: var(--spacing-md, 8px); }
:where([data-cui-comp="ui-sticky"].fui-sticky--bottom).fui-sticky--offset-lg { bottom: var(--spacing-lg, 16px); }
:where([data-cui-comp="ui-sticky"].fui-sticky--bottom).fui-sticky--offset-xl { bottom: var(--spacing-xl, 24px); }
/* A subtle bottom hairline while a top-sticky element is stuck. Only
   a browser that can report the stuck state draws it: a rule keyed on
   document position drew it at rest, mid-page. */
@supports (container-type: scroll-state) {
  [data-cui-comp="ui-sticky"].fui-sticky--top { container-type: scroll-state; }
  @container scroll-state(stuck: top) {
    [data-cui-comp="ui-sticky"].fui-sticky--top::after { opacity: 1; }
  }
}`
}

func aspectRatioCSS(_ style.Theme) string {
	return `[data-cui-comp="ui-aspect-ratio"] {
  position: relative;
  width: 100%;
}
[data-cui-comp="ui-aspect-ratio"] > * {
  position: absolute;
  inset: 0;
  width: 100%;
  height: 100%;
}
/* An embed fills the box: the browser's inset iframe border gives way to
   the kit's hairline. */
[data-cui-comp="ui-aspect-ratio"] > iframe {
  box-sizing: border-box;
  border: var(--stroke-thin, 1px) solid var(--color-border, #e4e4e7);
  border-radius: var(--radii-md, 8px);
}
[data-cui-comp="ui-aspect-ratio"].fui-ar--1-1  { aspect-ratio: 1 / 1; }
[data-cui-comp="ui-aspect-ratio"].fui-ar--4-3  { aspect-ratio: 4 / 3; }
[data-cui-comp="ui-aspect-ratio"].fui-ar--16-9 { aspect-ratio: 16 / 9; }
[data-cui-comp="ui-aspect-ratio"].fui-ar--21-9 { aspect-ratio: 21 / 9; }
[data-cui-comp="ui-aspect-ratio"].fui-ar--3-4  { aspect-ratio: 3 / 4; }
[data-cui-comp="ui-aspect-ratio"].fui-ar--3-2  { aspect-ratio: 3 / 2; }
[data-cui-comp="ui-aspect-ratio"].fui-ar--2-3  { aspect-ratio: 2 / 3; }
/* auto: no aspect-ratio, child sizes naturally */
[data-cui-comp="ui-aspect-ratio"].fui-ar--auto > * {
  position: static;
  width: auto;
  height: auto;
}`
}
