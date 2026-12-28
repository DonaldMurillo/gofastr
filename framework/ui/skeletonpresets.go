package ui

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

func skeletonClasses(root string) headless.Classes {
	return headless.Classes{
		headless.PartRoot: root, headless.PartSkeleton: "fui-skeleton__line", headless.PartVisuallyHidden: "fui-visually-hidden",
	}
}

func renderSkeletonPreset(label string, ctx context.Context, lines int, id, class string, safe html.Attrs, classes headless.Classes) render.HTML {
	if label == "" {
		label = i18nui.Loading.Text(bgCtx(ctx))
	}
	return skeletonPresetsStyle.WrapHTML(headless.Skeleton(headless.SkeletonProps{
		Label: label, Lines: lines, ID: id, ExtraAttrs: safe, Parts: rootClassParts(class),
	}, classes))
}

var (
	skeletonCardClasses     = lazyClasses{fn: func() headless.Classes { return skeletonClasses("fui-card fui-skeleton-card") }}
	skeletonRowClasses      = lazyClasses{fn: func() headless.Classes { return skeletonClasses("fui-skeleton-row") }}
	skeletonTimelineClasses = lazyClasses{fn: func() headless.Classes { return skeletonClasses("fui-skeleton-timeline") }}
	skeletonAvatarClasses   = lazyClasses{fn: func() headless.Classes { return skeletonClasses("fui-skeleton-avatar") }}
	skeletonLineClasses     = lazyClasses{fn: func() headless.Classes { return skeletonClasses("fui-skeleton-line") }}
)

// SkeletonCardConfig configures a SkeletonCard.
type SkeletonCardConfig struct {
	// BodyLines is the number of body lines. Defaults to 2.
	BodyLines int
	// ShowFooter adds a footer line below a hairline.
	ShowFooter bool
	// Label is the one polite announcement. Defaults to "Loading…".
	Label string
	// Ctx resolves the default label; nil uses English.
	Ctx   context.Context
	ID    string
	Class string
	// ExtraAttrs forwards attributes to the root; class, id, style, data-cui-* and aria-hidden are dropped.
	ExtraAttrs html.Attrs
}

// SkeletonCard renders a card-shaped loading placeholder: a title, body lines and an optional footer.
func SkeletonCard(cfg SkeletonCardConfig) render.HTML {
	lines := 1 + defaultSize(cfg.BodyLines, 2)
	c := cfg.Class
	if cfg.ShowFooter {
		lines++
		c = joinNonEmpty("fui-skeleton-card--footed", c)
	}
	return renderSkeletonPreset(cfg.Label, cfg.Ctx, lines, cfg.ID, c, headless.Safe(cfg.ExtraAttrs, "class", "id", "aria-hidden"), skeletonCardClasses.get())
}

// SkeletonRowConfig configures a SkeletonRow.
type SkeletonRowConfig struct {
	// HideChevron drops the trailing chevron, for a row that links nowhere.
	HideChevron bool
	// Label is the one polite announcement. Defaults to "Loading…".
	Label string
	// Ctx resolves the default label; nil uses English.
	Ctx   context.Context
	ID    string
	Class string
	// ExtraAttrs forwards attributes to the root; class, id, style, data-cui-* and aria-hidden are dropped.
	ExtraAttrs html.Attrs
}

// SkeletonRow renders a list-row loading placeholder: a label, a value and a chevron.
func SkeletonRow(cfg SkeletonRowConfig) render.HTML {
	c := cfg.Class
	if !cfg.HideChevron {
		c = joinNonEmpty("fui-skeleton-row--chevron", c)
	}
	return renderSkeletonPreset(cfg.Label, cfg.Ctx, 2, cfg.ID, c, headless.Safe(cfg.ExtraAttrs, "class", "id", "aria-hidden"), skeletonRowClasses.get())
}

// SkeletonTimelineConfig configures a SkeletonTimeline.
type SkeletonTimelineConfig struct {
	// Rows is the number of event rows, a dot and three lines each. Defaults to 3.
	Rows int
	// Label is the one polite announcement. Defaults to "Loading…".
	Label string
	// Ctx resolves the default label; nil uses English.
	Ctx   context.Context
	ID    string
	Class string
	// ExtraAttrs forwards attributes to the root; class, id, style, data-cui-* and aria-hidden are dropped.
	ExtraAttrs html.Attrs
}

// SkeletonTimeline renders a loading placeholder in the shape of a ui.Timeline's events.
func SkeletonTimeline(cfg SkeletonTimelineConfig) render.HTML {
	return renderSkeletonPreset(cfg.Label, cfg.Ctx, defaultSize(cfg.Rows, 3)*4, cfg.ID, cfg.Class, headless.Safe(cfg.ExtraAttrs, "class", "id", "aria-hidden"), skeletonTimelineClasses.get())
}

// SkeletonAvatarConfig configures a SkeletonAvatar.
type SkeletonAvatarConfig struct {
	// HideSubline collapses the two stacked lines into one.
	HideSubline bool
	// Label is the one polite announcement. Defaults to "Loading…".
	Label string
	// Ctx resolves the default label; nil uses English.
	Ctx   context.Context
	ID    string
	Class string
	// ExtraAttrs forwards attributes to the root; class, id, style, data-cui-* and aria-hidden are dropped.
	ExtraAttrs html.Attrs
}

// SkeletonAvatar renders a loading placeholder of a circle beside a name line and a subline.
func SkeletonAvatar(cfg SkeletonAvatarConfig) render.HTML {
	lines := 3
	if cfg.HideSubline {
		lines = 2
	}
	return renderSkeletonPreset(cfg.Label, cfg.Ctx, lines, cfg.ID, cfg.Class, headless.Safe(cfg.ExtraAttrs, "class", "id", "aria-hidden"), skeletonAvatarClasses.get())
}

// SkeletonLineConfig configures a SkeletonLine.
type SkeletonLineConfig struct {
	// Label is the one polite announcement. Defaults to "Loading…".
	Label string
	// Ctx resolves the default label; nil uses English.
	Ctx   context.Context
	ID    string
	Class string
	// ExtraAttrs forwards attributes to the root; class, id, style, data-cui-* and aria-hidden are dropped.
	ExtraAttrs html.Attrs
}

// SkeletonLine renders one bar capped at a short run of text's width, for a one-line label.
func SkeletonLine(cfg SkeletonLineConfig) render.HTML {
	return renderSkeletonPreset(cfg.Label, cfg.Ctx, 1, cfg.ID, cfg.Class, headless.Safe(cfg.ExtraAttrs, "class", "id", "aria-hidden"), skeletonLineClasses.get())
}

var skeletonPresetsStyle = registerStaticStyle("ui-skeleton-presets", skeletonPresetsCSS)

const skeletonPresetsCSS = `
[data-cui-comp="ui-skeleton-presets"] .fui-visually-hidden { position: absolute; inline-size: 1px; block-size: 1px; padding: 0; margin: -1px; overflow: clip; clip-path: inset(50%); white-space: nowrap; }
.fui-skeleton__line { display: block; background: linear-gradient( 90deg, var(--color-border, #E4E4E7) 0%, color-mix(in oklab, var(--color-border, #E4E4E7) 60%, var(--color-surface, #FFFFFF) 40%) 50%, var(--color-border, #E4E4E7) 100% ); background-size: 200% 100%; animation: fui-skeleton-shimmer 1.4s var(--easing-ease-in-out, ease-in-out) infinite; border-radius: var(--radii-full, 9999px); block-size: var(--ui-skeleton-bar-height, 0.85rem); inline-size: 100%; }
@keyframes fui-skeleton-shimmer {
  0% { background-position: 200% 0; }
  100% { background-position: -200% 0; }
}
@media (prefers-reduced-motion: reduce) {
  .fui-skeleton__line { animation: none; }
}
.fui-skeleton-card { display: grid; gap: var(--spacing-sm, 4px); padding: var(--spacing-lg, 16px); }
.fui-skeleton-card > .fui-skeleton__line:first-child { inline-size: 50%; }
.fui-skeleton-card > .fui-skeleton__line:nth-child(2) { margin-block-start: calc(var(--spacing-md, 8px) - var(--spacing-sm, 4px)); }
.fui-skeleton-card > .fui-skeleton__line[data-hui-skeleton-last]:nth-child(n+3) { inline-size: 65%; }
.fui-skeleton-card--footed > .fui-skeleton__line[data-hui-skeleton-last] { inline-size: 35%; margin-block-start: var(--spacing-md, 8px); padding-block-start: var(--spacing-md, 8px); border-block-start: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7); }
.fui-skeleton-card--footed > .fui-skeleton__line:nth-last-child(3):nth-child(n+3) { inline-size: 65%; }
.fui-skeleton-row { display: grid; grid-template-columns: 1fr auto; gap: var(--spacing-md, 8px); align-items: center; padding-block: var(--spacing-sm, 4px); padding-inline: var(--spacing-md, 8px); border-block-end: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7); }
.fui-skeleton-row--chevron { grid-template-columns: 1fr auto auto; }
.fui-skeleton-row > .fui-skeleton__line:first-child { inline-size: 40%; }
.fui-skeleton-row > .fui-skeleton__line:nth-child(2) { inline-size: 25%; }
.fui-skeleton-row--chevron::after { content: ""; display: inline-block; inline-size: var(--ui-skeleton-row-chevron-size, 0.5rem); block-size: var(--ui-skeleton-row-chevron-size, 0.5rem); border-block-start: var(--stroke-thick, 2px) solid var(--color-border, #E4E4E7); border-inline-end: var(--stroke-thick, 2px) solid var(--color-border, #E4E4E7); transform: rotate(45deg); opacity: var(--opacity-muted, 0.6); }
.fui-skeleton-row--chevron:dir(rtl)::after { transform: rotate(-45deg); }
.fui-skeleton-avatar { position: relative; display: grid; row-gap: var(--spacing-xs, 2px); align-content: center; min-block-size: var(--ui-skeleton-avatar-size, 2.5rem); padding-inline-start: calc(var(--ui-skeleton-avatar-size, 2.5rem) + var(--spacing-md, 8px)); }
.fui-skeleton-avatar > .fui-skeleton__line:first-child { position: absolute; inset-block-start: 0; inline-size: var(--ui-skeleton-avatar-size, 2.5rem); block-size: var(--ui-skeleton-avatar-size, 2.5rem); border-radius: var(--radii-full, 9999px); }
.fui-skeleton-avatar > .fui-skeleton__line:nth-child(2) { inline-size: 60%; }
.fui-skeleton-avatar > .fui-skeleton__line:nth-child(3) { inline-size: 40%; }
.fui-skeleton-timeline { display: grid; grid-template-columns: var(--spacing-lg, 16px) 1fr; column-gap: var(--spacing-md, 8px); row-gap: var(--spacing-xs, 2px); align-content: start; }
.fui-skeleton-timeline > .fui-skeleton__line:nth-child(4n+1) { grid-row: span 3; justify-self: center; align-self: start; inline-size: var(--ui-skeleton-timeline-dot-size, 12px); block-size: var(--ui-skeleton-timeline-dot-size, 12px); border-radius: var(--radii-full, 9999px); margin-block-start: var(--spacing-xs, 2px); }
.fui-skeleton-timeline > .fui-skeleton__line:nth-child(4n+2) { grid-column: 2; inline-size: 60%; }
.fui-skeleton-timeline > .fui-skeleton__line:nth-child(4n+3) { grid-column: 2; }
.fui-skeleton-timeline > .fui-skeleton__line:nth-child(4n+4) { grid-column: 2; inline-size: 65%; margin-block-end: var(--spacing-lg, 16px); }
.fui-skeleton-timeline > .fui-skeleton__line[data-hui-skeleton-last] { margin-block-end: 0; }
.fui-skeleton-line { display: block; }
.fui-skeleton-line > .fui-skeleton__line { inline-size: min(100%, var(--ui-skeleton-line-max-width, 12rem)); }
`
