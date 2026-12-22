package ui

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// StatusPillTone selects the colour treatment of a StatusPill.
type StatusPillTone string

const (
	StatusPillNeutral StatusPillTone = ""       // muted text on the surface
	StatusPillAccent  StatusPillTone = "accent" // full-strength text and a primary dot
)

// StatusPillConfig configures a StatusPill.
type StatusPillConfig struct {
	Label string // visible text; required unless Slice is set
	// Slice binds the label to a client signal and wins over Label. The
	// server paints the slice's value for Ctx, and the runtime replaces
	// the text when the signal changes. A store.Computed slice keeps its
	// reducer wiring.
	Slice *store.Slice[string]
	// Ctx is the request Slice reads its value from; nil reads the default.
	Ctx   context.Context
	Tone  StatusPillTone // default StatusPillNeutral
	Dot   bool           // a leading status dot
	Class string
	ID    string
	// ExtraAttrs reach the root; class, id and data-cui-* are dropped.
	ExtraAttrs html.Attrs
}

// StatusPill renders a presentational status kicker ("● v0.0.4"): an
// optional dot and a short label in a rounded pill.
func StatusPill(cfg StatusPillConfig) render.HTML {
	if cfg.Label == "" && cfg.Slice == nil {
		panic("ui: StatusPill requires Label or Slice")
	}
	switch cfg.Tone {
	case StatusPillNeutral, StatusPillAccent:
	default:
		panic("ui: StatusPill unknown Tone " + string(cfg.Tone) +
			`. Pick "" (neutral) or "accent"`)
	}
	cls := "fui-status-pill"
	if cfg.Tone != StatusPillNeutral {
		cls += " fui-status-pill--" + string(cfg.Tone)
	}
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}
	children := []render.HTML{}
	if cfg.Dot {
		children = append(children, html.Span(html.TextConfig{
			Class:      "fui-status-pill__dot",
			ExtraAttrs: html.Attrs{"aria-hidden": "true"},
		}))
	}
	if cfg.Slice != nil {
		// The signal rewrites its element's text, so it binds a label
		// span of its own and the dot beside it survives the update.
		children = append(children, cfg.Slice.Bind(cfg.Ctx, "span",
			map[string]string{"class": "fui-status-pill__label", "data-cui-internal": ""}))
	} else {
		children = append(children, render.Text(cfg.Label))
	}
	return statusPillStyle.WrapHTML(
		html.Span(html.TextConfig{Class: cls, ID: cfg.ID, ExtraAttrs: html.SafeExtraAttrs(cfg.ExtraAttrs)}, children...))
}

var statusPillStyle = registry.RegisterStyle("ui-status-pill", statusPillCSS)

func statusPillCSS(_ style.Theme) string {
	return `[data-cui-comp="ui-status-pill"] {
  display: inline-flex;
  align-items: center;
  gap: calc(var(--spacing-sm, 4px) * 1.5);
  padding: var(--spacing-xs, 2px) calc(var(--spacing-sm, 4px) * 2.5);
  font-family: var(--ui-status-pill-font, inherit);
  font-size: var(--text-xs, 0.75rem);
  font-weight: var(--font-weight-medium);
  text-transform: var(--ui-status-pill-case, none);
  white-space: nowrap;
  color: var(--color-text-muted, #52525B);
  background: var(--color-surface, transparent);
  border: var(--stroke-thin, 1px) solid var(--ui-status-pill-border, var(--color-border, #E4E4E7));
  border-radius: var(--radii-full, 9999px);
}
/* Author-origin display beats the UA's [hidden]{display:none}, so a
   pill a script hides with el.hidden = true would stay visible.
   hidden="until-found" is excluded: the UA keeps that state
   revealable (content-visibility), and display: none would break it. */
[data-cui-comp="ui-status-pill"][hidden]:not([hidden="until-found"]) {
  display: none;
}
[data-cui-comp="ui-status-pill"] .fui-status-pill__dot {
  width: var(--ui-status-pill-dot-size, 6px);
  height: var(--ui-status-pill-dot-size, 6px);
  border-radius: var(--radii-full, 9999px);
  background: var(--color-text-subtle, currentColor);
}
[data-cui-comp="ui-status-pill"].fui-status-pill--accent {
  /* Accent is carried by the dot and the full-strength text; the frame
     stays a hairline so a near-black primary never draws a heavy ring. */
  color: var(--color-text, currentColor);
  border-color: var(--ui-status-pill-accent-border, var(--color-border, #E4E4E7));
  background: var(--ui-status-pill-accent-bg, var(--color-surface-soft, var(--color-surface, transparent)));
}
[data-cui-comp="ui-status-pill"].fui-status-pill--accent .fui-status-pill__dot {
  background: var(--color-primary, currentColor);
}`
}
