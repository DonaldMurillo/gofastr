package ui

import (
	"context"
	"strconv"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// CarouselSlide is one entry.
type CarouselSlide struct {
	// Content is the slide body (required).
	Content render.HTML
	// Label is the slide's accessible label. Default "Slide {n} of {total}".
	Label string
}

// CarouselConfig configures a Carousel.
type CarouselConfig struct {
	// Slides are the entries (≥1).
	Slides []CarouselSlide
	// Label names the carousel region (required).
	Label string
	// NoDots hides the pagination dots.
	NoDots bool
	// NoArrows hides the Prev/Next buttons.
	NoArrows bool
	// AutoRotateMs, when > 0, auto-advances every N ms and draws a pause
	// button after the dots. The rotation holds while the button says
	// paused, on hover, focus and a hidden tab, and starts paused under
	// prefers-reduced-motion until the reader presses play.
	AutoRotateMs int
	// Loop wraps Next on the last slide to the first, and Prev back.
	Loop bool
	// VisiblePerView (1 to 8, default 1) is the most slides shown side by side.
	VisiblePerView int
	ID             string
	Class          string
	// ExtraAttrs lands on the root; class, id, data-hui-*, role, aria-roledescription and aria-label are dropped.
	ExtraAttrs html.Attrs
	// Ctx is the request context the carousel's sentences are said in.
	Ctx context.Context
}

// Carousel renders the slider. It panics without Label or a slide, or
// with a slide that has no Content.
func Carousel(cfg CarouselConfig) render.HTML {
	if len(cfg.Slides) == 0 {
		panic("ui: Carousel requires ≥1 Slide")
	}
	if cfg.Label == "" {
		panic("ui: Carousel requires Label")
	}
	ctx := bgCtx(cfg.Ctx)

	classes := headless.Classes{
		headless.PartRoot: "fui-carousel", headless.PartCarouselStage: "fui-carousel__stage",
		headless.PartCarouselTrack: "fui-carousel__track", headless.PartCarouselSlide: "fui-carousel__slide",
		headless.PartCarouselDot: "fui-carousel__dot", headless.PartCarouselPrev: "fui-carousel__prev",
		headless.PartCarouselNext: "fui-carousel__next", headless.PartCarouselPause: "fui-carousel__pause",
		headless.PartMarker: "fui-carousel__dots", headless.PartVisuallyHidden: "fui-visually-hidden",
	}
	v := min(max(cfg.VisiblePerView, 1), 8)
	classes[headless.PartRoot] += " fui-carousel--cols-" + strconv.Itoa(v)
	if cfg.Class != "" {
		classes[headless.PartRoot] += " " + cfg.Class
	}

	slides := make([]headless.CarouselSlide, len(cfg.Slides))
	for i, s := range cfg.Slides {
		if s.Content == "" {
			panic("ui: Carousel slide requires Content")
		}
		slides[i] = headless.CarouselSlide{Content: s.Content, Label: s.Label}
	}
	id := cfg.ID
	if id == "" && !render.HasIDScope(ctx) {
		id = autoID("ui-carousel")
	}
	out := headless.Carousel(headless.CarouselProps{
		Label:          cfg.Label,
		Slides:         slides,
		Loop:           cfg.Loop,
		AutoRotateMS:   cfg.AutoRotateMs,
		VisiblePerView: v,
		NoDots:         cfg.NoDots,
		NoArrows:       cfg.NoArrows,
		ID:             id,
		ExtraAttrs:     headless.Safe(cfg.ExtraAttrs, "class", "role", "aria-roledescription", "aria-label"),
		Strings:        StringsFor(ctx),
		Ctx:            ctx,
	}, classes)
	return carouselStyle.WrapHTML(out)
}

var carouselStyle = registerStaticStyle("ui-carousel", `:where([data-cui-comp="ui-carousel"]).fui-carousel { position: relative; container-type: inline-size; inline-size: 100%; display: grid; grid-template-columns: minmax(0, 1fr) auto minmax(0, 1fr); align-items: center; }
[data-cui-comp="ui-carousel"] > .fui-carousel__stage { grid-column: 1 / -1; }
[data-cui-comp="ui-carousel"] > .fui-carousel__dots { grid-column: 2; }
[data-cui-comp="ui-carousel"] > .fui-carousel__pause { grid-column: 3; justify-self: end; }
[data-cui-comp="ui-carousel"] .fui-carousel__stage { position: relative; min-block-size: var(--spacing-touch-target, 44px); }
[data-cui-comp="ui-carousel"] .fui-carousel__stage:has(> .fui-carousel__prev) { padding-inline: calc(var(--spacing-touch-target, 44px) + var(--spacing-md, 8px)); }
[data-cui-comp="ui-carousel"] .fui-carousel__track { display: flex; gap: var(--ui-carousel-gap, var(--ui-layout-gap-md, var(--spacing-md, 8px))); overflow-x: auto; scroll-snap-type: x mandatory; scrollbar-width: thin; touch-action: manipulation; }
[data-cui-comp="ui-carousel"] .fui-carousel__slide { --_carousel-cols: var(--ui-carousel-cols, 1); flex: 0 0 calc((100% - (var(--_carousel-cols) - 1) * var(--ui-carousel-gap, var(--ui-layout-gap-md, var(--spacing-md, 8px)))) / var(--_carousel-cols)); scroll-snap-align: start; border-radius: var(--radii-md, 8px); overflow: clip; display: grid; align-content: start; }
[data-cui-comp="ui-carousel"] .fui-carousel__slide:has(> :only-child) { align-content: stretch; }
[data-cui-comp="ui-carousel"] .fui-carousel__track > .fui-carousel__slide > :focus-visible { outline-offset: calc(-2 * var(--stroke-focus-offset, 2px)); }
[data-cui-comp="ui-carousel"].fui-carousel--cols-1 { --ui-carousel-cols: 1; }
[data-cui-comp="ui-carousel"].fui-carousel--cols-2 { --ui-carousel-cols: 2; }
[data-cui-comp="ui-carousel"].fui-carousel--cols-3 { --ui-carousel-cols: 3; }
[data-cui-comp="ui-carousel"].fui-carousel--cols-4 { --ui-carousel-cols: 4; }
[data-cui-comp="ui-carousel"].fui-carousel--cols-5 { --ui-carousel-cols: 5; }
[data-cui-comp="ui-carousel"].fui-carousel--cols-6 { --ui-carousel-cols: 6; }
[data-cui-comp="ui-carousel"].fui-carousel--cols-7 { --ui-carousel-cols: 7; }
[data-cui-comp="ui-carousel"].fui-carousel--cols-8 { --ui-carousel-cols: 8; }
@container (max-width: 40rem) {
  [data-cui-comp="ui-carousel"] .fui-carousel__slide { --_carousel-cols: min(var(--ui-carousel-cols, 1), 2); }
}
@container (max-width: 26rem) {
  [data-cui-comp="ui-carousel"] .fui-carousel__slide { --_carousel-cols: 1; }
  [data-cui-comp="ui-carousel"]:has(> .fui-carousel__dots) > .fui-carousel__stage:has(> .fui-carousel__prev) { padding-inline: 0; }
  [data-cui-comp="ui-carousel"]:has(> .fui-carousel__dots) > .fui-carousel__stage > :is(.fui-carousel__prev, .fui-carousel__next) { display: none; }
}
`+cssFocusRing(`[data-cui-comp="ui-carousel"] .fui-carousel__track:focus-visible`)+`[data-cui-comp="ui-carousel"] .fui-carousel__prev, [data-cui-comp="ui-carousel"] .fui-carousel__next { position: absolute; inset-block-start: 50%; transform: translateY(-50%); z-index: 2; display: inline-flex; align-items: center; justify-content: center; min-block-size: var(--spacing-touch-target, 44px); min-inline-size: var(--spacing-touch-target, 44px); border: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7); border-radius: var(--radii-full, 9999px); background: var(--color-surface, #FFFFFF); box-shadow: var(--shadow-xs); color: var(--color-text, #09090B); cursor: pointer; touch-action: manipulation; transition: background var(--duration-fast, 150ms) var(--easing-ease-in-out, ease), box-shadow var(--duration-fast, 150ms) var(--easing-ease-in-out, ease), translate var(--duration-fast, 150ms) var(--easing-ease-in-out, ease); padding: 0; font: inherit; font-size: 0; }
[data-cui-comp="ui-carousel"] .fui-carousel__prev::before, [data-cui-comp="ui-carousel"] .fui-carousel__next::before { content: ""; inline-size: var(--ui-carousel-arrow-size, 9px); block-size: var(--ui-carousel-arrow-size, 9px); border-inline-start: var(--stroke-thick, 2px) solid currentColor; border-block-start: var(--stroke-thick, 2px) solid currentColor; }
[data-cui-comp="ui-carousel"] .fui-carousel__prev::before { transform: rotate(-45deg); }
[data-cui-comp="ui-carousel"] .fui-carousel__next::before { transform: rotate(135deg); }
[data-cui-comp="ui-carousel"] .fui-carousel__prev:dir(rtl)::before { transform: rotate(45deg); }
[data-cui-comp="ui-carousel"] .fui-carousel__next:dir(rtl)::before { transform: rotate(-135deg); }
[data-cui-comp="ui-carousel"] .fui-carousel__prev { inset-inline-start: 0; }
[data-cui-comp="ui-carousel"] .fui-carousel__next { inset-inline-end: 0; }
[data-cui-comp="ui-carousel"] .fui-carousel__prev:hover, [data-cui-comp="ui-carousel"] .fui-carousel__next:hover { background: var(--color-surface-soft, #F4F4F5); box-shadow: var(--ui-carousel-arrow-hover-shadow, var(--ui-press-hover-shadow, var(--shadow-xs))); translate: var(--ui-carousel-arrow-hover-translate, var(--ui-press-hover-translate, none)); }
[data-cui-comp="ui-carousel"] .fui-carousel__prev:active, [data-cui-comp="ui-carousel"] .fui-carousel__next:active { box-shadow: var(--ui-carousel-arrow-active-shadow, var(--ui-press-active-shadow, var(--ui-carousel-arrow-hover-shadow, var(--ui-press-hover-shadow, var(--shadow-xs))))); translate: var(--ui-carousel-arrow-active-translate, var(--ui-press-active-translate, var(--ui-carousel-arrow-hover-translate, var(--ui-press-hover-translate, none)))); }
[data-cui-comp="ui-carousel"] :is(.fui-carousel__prev, .fui-carousel__next)[aria-disabled="true"] { opacity: var(--ui-carousel-arrow-disabled-opacity, 0.4); cursor: default; background: var(--color-surface, #FFFFFF); box-shadow: var(--shadow-xs); translate: none; }
`+cssFocusRing(`[data-cui-comp="ui-carousel"] .fui-carousel__prev:focus-visible`, `[data-cui-comp="ui-carousel"] .fui-carousel__next:focus-visible`)+`[data-cui-comp="ui-carousel"] .fui-visually-hidden { position: absolute; inline-size: 1px; block-size: 1px; padding: 0; margin: -1px; overflow: clip; clip-path: inset(50%); white-space: nowrap; border: 0; }
[data-cui-comp="ui-carousel"] .fui-carousel__dots { display: flex; gap: calc(var(--spacing-sm, 4px) * 1.5); justify-content: center; margin-block-start: var(--spacing-xs, 2px); }
[data-cui-comp="ui-carousel"] .fui-carousel__dot { position: relative; display: inline-flex; align-items: center; justify-content: center; inline-size: var(--spacing-xl, 24px); block-size: var(--spacing-xl, 24px); padding: 0; border: 0; border-radius: var(--radii-full, 9999px); background: transparent; cursor: pointer; touch-action: manipulation; font-size: 0; color: transparent; }
[data-cui-comp="ui-carousel"] .fui-carousel__dot[hidden] { display: none; }
[data-cui-comp="ui-carousel"] .fui-carousel__dot::after { content: ""; position: absolute; inset-block-start: 50%; left: 50%; inline-size: var(--ui-carousel-dot-size, 10px); block-size: var(--ui-carousel-dot-size, 10px); border-radius: var(--radii-full, 9999px); background: var(--color-border, #E4E4E7); transform: translate(-50%, -50%); transition: background var(--duration-fast, 150ms) var(--easing-ease-in-out, ease), transform var(--duration-fast, 150ms) var(--easing-ease-in-out, ease); }
[data-cui-comp="ui-carousel"] .fui-carousel__dot[aria-current="true"]::after { background: var(--color-primary, #18181B); transform: translate(-50%, -50%) scale(1.2); }
`+cssFocusRing(`[data-cui-comp="ui-carousel"] .fui-carousel__dot:focus-visible`)+`[data-cui-comp="ui-carousel"] .fui-carousel__pause { display: inline-flex; align-items: center; justify-content: center; inline-size: var(--spacing-xl, 24px); block-size: var(--spacing-xl, 24px); margin-block-start: var(--spacing-xs, 2px); padding: 0; border: 0; border-radius: var(--radii-full, 9999px); background: transparent; color: var(--color-text-muted, #52525B); cursor: pointer; touch-action: manipulation; font: inherit; font-size: 0; }
@media (pointer: coarse) {
  [data-cui-comp="ui-carousel"] .fui-carousel__dots { gap: 0; }
  [data-cui-comp="ui-carousel"] .fui-carousel__dot, [data-cui-comp="ui-carousel"] .fui-carousel__pause { inline-size: var(--spacing-touch-target, 44px); block-size: var(--spacing-touch-target, 44px); }
}
[data-cui-comp="ui-carousel"] .fui-carousel__pause:hover { color: var(--color-text, #09090B); }
`+cssFocusRing(`[data-cui-comp="ui-carousel"] .fui-carousel__pause:focus-visible`)+`[data-cui-comp="ui-carousel"] .fui-carousel__pause::before { content: ""; box-sizing: border-box; inline-size: calc(var(--ui-carousel-pause-size, 10px) * 0.8); block-size: var(--ui-carousel-pause-size, 10px); border-inline: calc(var(--ui-carousel-pause-size, 10px) * 0.3) solid currentColor; }
[data-cui-comp="ui-carousel"] .fui-carousel__pause[aria-pressed="true"]::before { inline-size: var(--ui-carousel-pause-size, 10px); border: 0; background: currentColor; clip-path: polygon(10% 0, 100% 50%, 10% 100%); }
@media (scripting: none) {
  [data-cui-comp="ui-carousel"] :is(.fui-carousel__prev, .fui-carousel__next, .fui-carousel__dots, .fui-carousel__pause) { display: none; }
  [data-cui-comp="ui-carousel"] .fui-carousel__stage:has(> .fui-carousel__prev) { padding-inline: 0; }
}
@media (forced-colors: active) {
  [data-cui-comp="ui-carousel"] .fui-carousel__dot::after { forced-color-adjust: none; background: GrayText; }
  [data-cui-comp="ui-carousel"] .fui-carousel__dot[aria-current="true"]::after { background: Highlight; }
  [data-cui-comp="ui-carousel"] .fui-carousel__pause[aria-pressed="true"]::before { forced-color-adjust: none; background: ButtonText; }
}
@media (prefers-reduced-motion: reduce) {
  [data-cui-comp="ui-carousel"] .fui-carousel__track { scroll-behavior: auto; }
  [data-cui-comp="ui-carousel"] .fui-carousel__dot::after { transition: none; }
}`+inlineScrollEdgesCSS(`[data-cui-comp="ui-carousel"] .fui-carousel__track`))
