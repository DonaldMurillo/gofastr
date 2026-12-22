package ui

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// CopyButtonConfig configures the copy button.
type CopyButtonConfig struct {
	// Target is the id of the element whose text is copied; a leading "#" is dropped. Required.
	Target string
	// Label is the text before copying. Default "Copy".
	Label string
	// CopiedLabel is the text shown briefly after success. Default "Copied".
	// The button is always wide enough for it, so keep it short.
	CopiedLabel string
	// FailedLabel is the text shown for a few seconds when the clipboard
	// refuses the copy. Default "Not copied".
	FailedLabel string
	// IconOnly hides the visible label and keeps an accessible name.
	IconOnly bool
	// Icon names a registered icon drawn in place of the copy glyph, or before the label.
	Icon string
	// Inline sits the button in a line of text with a 24px target.
	Inline bool
	// Ghost draws the button with no border, fill or shadow until hover.
	Ghost bool
	// Tile draws a full-width tile with the icon above the label; it excludes IconOnly, Inline and Ghost.
	Tile bool
	// AriaLabel overrides the accessible name. IconOnly defaults it to "Copy to clipboard".
	AriaLabel string
	// AnnounceText is the status message on success. Default "Copied".
	AnnounceText string
	// ToastOnCopy also fires a toast on success.
	ToastOnCopy bool
	// ToastTitle defaults to "Copied".
	ToastTitle string
	// ToastBody defaults to empty.
	ToastBody string
	// ToastVariant is "success" (default), "info", "warning" or "danger".
	ToastVariant string
	// ToastTTLms is the toast timeout. Default 3000.
	ToastTTLms int
	// Ctx resolves the default words. Nil uses English.
	Ctx context.Context
	// ID lands on the button, not the wrapper.
	ID    string
	Class string
	// ExtraAttrs land on the wrapper; class, id and data-cui-* are dropped.
	ExtraAttrs html.Attrs
}

var copyButtonClasses = headless.Classes{
	headless.PartRoot:       "fui-copy-btn-wrap",
	headless.PartControl:    "fui-copy-btn",
	headless.PartIcon:       "fui-copy-btn__icon",
	headless.PartLabel:      "fui-copy-btn__label",
	headless.PartCopyCopied: "fui-copy-btn__copied",
	headless.PartCopyFailed: "fui-copy-btn__failed",
	headless.PartStatus:     "fui-visually-hidden",
}

// CopyButton renders the button.
func CopyButton(cfg CopyButtonConfig) render.HTML {
	if cfg.Tile && (cfg.IconOnly || cfg.Inline || cfg.Ghost) {
		panic("ui: CopyButton Tile cannot be combined with IconOnly, Inline or Ghost")
	}
	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	strings := StringsFor(ctx)
	title := ""
	if cfg.Tile {
		title = cfg.Label
		if title == "" {
			title = strings.CopyLabel
		}
	}
	var toast *headless.CopyToast
	if cfg.ToastOnCopy {
		toast = &headless.CopyToast{
			Title:   cfg.ToastTitle,
			Body:    cfg.ToastBody,
			Variant: cfg.ToastVariant,
			TTLMS:   cfg.ToastTTLms,
		}
	}
	return copyButtonStyle.WrapHTML(headless.CopyButton(headless.CopyButtonProps{
		Target:         cfg.Target,
		Label:          cfg.Label,
		CopiedLabel:    cfg.CopiedLabel,
		FailedLabel:    cfg.FailedLabel,
		AnnounceText:   cfg.AnnounceText,
		IconOnly:       cfg.IconOnly,
		Icon:           copyButtonIcon(cfg),
		AriaLabel:      cfg.AriaLabel,
		Title:          title,
		Toast:          toast,
		CSSStateLabels: true,
		ID:             cfg.ID,
		ExtraAttrs:     html.SafeExtraAttrs(cfg.ExtraAttrs),
		Parts:          copyButtonParts(cfg),
		Strings:        strings,
	}, copyButtonClasses))
}

func copyButtonIcon(cfg CopyButtonConfig) render.HTML {
	if cfg.Icon == "" || !IconRegistered(cfg.Icon) {
		return ""
	}
	size := "16"
	if cfg.Tile {
		size = "24"
	}
	return headless.Own(Icon(cfg.Icon, IconConfig{Size: size}))
}

func copyButtonParts(cfg CopyButtonConfig) headless.Parts {
	attrs := headless.PartAttrs{}
	var btnMods string
	for _, m := range []struct {
		on  bool
		cls string
	}{
		{cfg.IconOnly, "fui-copy-btn--icon"},
		{cfg.Inline, "fui-copy-btn--inline"},
		{cfg.Ghost, "fui-copy-btn--ghost"},
		{cfg.Tile, "fui-copy-btn--tile"},
		{cfg.Class != "", cfg.Class},
	} {
		if m.on {
			if btnMods != "" {
				btnMods += " "
			}
			btnMods += m.cls
		}
	}
	if btnMods != "" {
		attrs[headless.PartControl] = html.Attrs{"class": btnMods}
	}
	if cfg.Tile {
		attrs[headless.PartRoot] = html.Attrs{"class": "fui-copy-btn-wrap--tile"}
	}
	if len(attrs) == 0 {
		return headless.Parts{}
	}
	return headless.Parts{Attrs: attrs}
}

var copyButtonStyle = registry.RegisterStyle("ui-copy-btn", copyButtonCSS)

func copyButtonCSS(_ style.Theme) string {
	return `[data-cui-comp="ui-copy-btn"] {
  display: inline-block;
}
/* The --ui-copy-btn-* knobs let a host surface restyle the button
   without reaching into it: the framed CodeBlock head sets them for a
   quiet button on its dark chrome. */
[data-cui-comp="ui-copy-btn"] .fui-copy-btn {
  display: inline-grid;
  align-items: center;
  justify-content: center;
  gap: var(--spacing-sm, 4px);
  min-height: var(--ui-copy-btn-size, var(--spacing-touch-target, 44px));
  min-width: var(--ui-copy-btn-size, var(--spacing-touch-target, 44px));
  padding: calc(var(--spacing-sm, 4px) * 1.5) var(--spacing-md, 8px);
  border: var(--stroke-thin, 1px) solid var(--ui-copy-btn-border, var(--color-border, #E4E4E7));
  border-radius: var(--radii-md, 8px);
  background: var(--ui-copy-btn-bg, var(--color-surface, #fff));
  color: var(--ui-copy-btn-color, var(--color-text, #09090B));
  box-shadow: var(--ui-copy-btn-shadow, var(--shadow-xs));
  font: inherit;
  font-size: var(--text-sm, 0.875rem);
  font-weight: var(--font-weight-medium);
  cursor: pointer;
  transition: background-color var(--duration-fast, 150ms) var(--easing-ease-in-out, ease), border-color var(--duration-fast, 150ms) var(--easing-ease-in-out, ease), color var(--duration-fast, 150ms) var(--easing-ease-in-out, ease), box-shadow var(--duration-fast, 150ms) var(--easing-ease-in-out, ease), translate var(--duration-fast, 150ms) var(--easing-ease-in-out, ease);
}
/* Hover keeps the theme's own surface pair: surface-soft is defined by every
   theme in both schemes, so text set to --color-text stays readable (a rule
   that names an undefined token silently renders its fallback constant
   instead, which is how dark themes once got near-white on white here). */
[data-cui-comp="ui-copy-btn"] .fui-copy-btn:hover {
  background: var(--ui-copy-btn-hover-bg, var(--color-surface-soft, #F4F4F5));
  color: var(--ui-copy-btn-hover-color, var(--ui-copy-btn-color, var(--color-text, #09090B)));
  box-shadow: var(--ui-copy-btn-hover-shadow, var(--ui-press-hover-shadow, var(--ui-copy-btn-shadow, var(--shadow-xs))));
  translate: var(--ui-copy-btn-hover-translate, var(--ui-press-hover-translate, none));
}
/* Knobs: --ui-copy-btn-hover-shadow / -active-shadow and
   --ui-copy-btn-hover-translate / -active-translate over the shared
   --ui-press-* knobs. */
[data-cui-comp="ui-copy-btn"] .fui-copy-btn:active {
  box-shadow: var(--ui-copy-btn-active-shadow, var(--ui-press-active-shadow, var(--ui-copy-btn-hover-shadow, var(--ui-press-hover-shadow, var(--ui-copy-btn-shadow, var(--shadow-xs))))));
  translate: var(--ui-copy-btn-active-translate, var(--ui-press-active-translate, var(--ui-copy-btn-hover-translate, var(--ui-press-hover-translate, none))));
}
[data-cui-comp="ui-copy-btn"] .fui-copy-btn:focus-visible {
  outline: var(--stroke-focus, 2px) solid var(--color-text-subtle);
  outline-offset: var(--stroke-focus-offset, 2px);
}
/* The label and the two state words share one cell, and the copied word
   holds its place while hidden, so the button is one width before and
   after a copy. The icon ends where that cell starts: a button with no
   icon has no track, and no gap, before its words. A button centres its
   text, so the words need no rule for it. Kept short: every landing page
   inlines this sheet within a fixed budget. */
[data-cui-comp="ui-copy-btn"] .fui-copy-btn > * { grid-area: 1 / 1; }
[data-cui-comp="ui-copy-btn"] .fui-copy-btn__copied { visibility: hidden; }
[data-cui-comp="ui-copy-btn"] .fui-copy-btn__failed { display: none; }
/* Success tint mixes the theme's own success color over the surface, so it
   adapts to light and dark schemes alike (--color-success-bg was never a real
   token; its light fallback always applied). */
[data-cui-comp="ui-copy-btn"][data-hui-copy-state="done"] .fui-copy-btn { background: color-mix(in oklab, var(--color-success, #166534) 14%, transparent); border-color: var(--color-success, #166534); }
/* The label leaves the eye but not the accessible name or its cell while
   the copied or failed word shows: that word is aria-hidden, so hiding
   the label with display none left the button unnamed. */
[data-cui-comp="ui-copy-btn"]:is([data-hui-copy-state="done"], [data-hui-copy-state="failed"]) .fui-copy-btn__label { opacity: 0; }
[data-cui-comp="ui-copy-btn"][data-hui-copy-state="done"] .fui-copy-btn__copied { visibility: visible; color: var(--color-success, #166534); }
/* A refused clipboard is shown, not only announced: the danger tint and,
   on a labelled button, the short failed label for the module's window. */
[data-cui-comp="ui-copy-btn"][data-hui-copy-state="failed"] .fui-copy-btn { background: color-mix(in oklab, var(--color-danger, #B91C1C) 12%, transparent); border-color: var(--color-danger, #B91C1C); }
[data-cui-comp="ui-copy-btn"][data-hui-copy-state="failed"] .fui-copy-btn__failed { display: inline; color: var(--color-danger, #B91C1C); }
[data-cui-comp="ui-copy-btn"] .fui-copy-btn--icon { padding: calc(var(--spacing-sm, 4px) * 1.5) calc(var(--spacing-sm, 4px) * 2.5); }
/* Inline: the knobs set on the button itself, so the base rules draw
   it quiet; WCAG 2.5.8's 24px floor stands in for the touch target. */
[data-cui-comp="ui-copy-btn"] .fui-copy-btn--inline {
  --ui-copy-btn-size: 1.5rem;
  --ui-copy-btn-border: transparent;
  --ui-copy-btn-bg: transparent;
  --ui-copy-btn-shadow: none;
  --ui-copy-btn-color: var(--color-text-muted, #52525b);
  --ui-copy-btn-hover-color: var(--color-text, #09090B);
  position: relative;
  padding: var(--spacing-xs, 2px);
}
/* Ghost: the knobs set on the button itself, sized and padded like a
   small icon Button so a row of them lines up. */
[data-cui-comp="ui-copy-btn"] .fui-copy-btn--ghost {
  --ui-copy-btn-size: auto;
  --ui-copy-btn-border: transparent;
  --ui-copy-btn-bg: transparent;
  --ui-copy-btn-shadow: none;
  padding: calc(var(--spacing-sm, 4px) * 1.5);
}
@media (pointer: coarse) {
  [data-cui-comp="ui-copy-btn"] .fui-copy-btn--inline::after { content: ""; position: absolute; inset: calc((var(--spacing-touch-target, 44px) - 100%) / -2); }
  [data-cui-comp="ui-copy-btn"] .fui-copy-btn--ghost { --ui-copy-btn-size: var(--spacing-touch-target, 44px); }
}
/* The icon glyph: one line-box tall so the aria-hidden ⧉ never stretches
   the icon-only button past the touch target the base rule sets. */
[data-cui-comp="ui-copy-btn"] .fui-copy-btn__icon {
  grid-column: auto / 1;
  line-height: 1;
}
/* Copyable catalog tiles share the feedback and keyboard behavior of the
   regular button. Keep one glyph, a quiet label and an even footprint. */
:where([data-cui-comp="ui-copy-btn"]).fui-copy-btn-wrap--tile {
  display: block;
  block-size: 100%;
}
[data-cui-comp="ui-copy-btn"] .fui-copy-btn--tile {
  display: grid;
  grid-template-columns: minmax(0, 1fr);
  align-content: center;
  inline-size: 100%;
  min-inline-size: 0;
  min-block-size: var(--ui-copy-btn-tile-min-height, 6rem);
  block-size: 100%;
  gap: var(--spacing-md, 8px);
  padding: var(--spacing-lg, 16px) var(--spacing-sm, 4px);
  box-shadow: none;
  font-size: var(--text-xs, 0.75rem);
  font-weight: var(--font-weight-normal, 400);
}
[data-cui-comp="ui-copy-btn"] .fui-copy-btn--tile .fui-copy-btn__icon {
  display: flex;
  justify-self: center;
  grid-area: auto / 1 / 1;
}
[data-cui-comp="ui-copy-btn"] .fui-copy-btn--tile :is(.fui-copy-btn__label, .fui-copy-btn__copied, .fui-copy-btn__failed) {
  max-inline-size: 100%;
  overflow: hidden;
  white-space: nowrap;
  text-overflow: ellipsis;
}
`
}
