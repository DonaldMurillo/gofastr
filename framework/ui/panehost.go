package ui

import (
	"context"
	"net/url"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// PaneHostConfig configures a PaneHost.
type PaneHostConfig struct {
	// Primary is the always-visible main pane; PaneHost panics when it is empty.
	Primary render.HTML
	// Secondary is the first optional side pane, not rendered when empty.
	Secondary render.HTML
	// Tertiary is the second optional side pane.
	Tertiary render.HTML

	// SecondaryOpen and TertiaryOpen set the first-paint open state; a closed pane renders hidden.
	SecondaryOpen bool
	TertiaryOpen  bool

	// SecondaryLabel and TertiaryLabel name each side pane's region, "Secondary" and
	// "Tertiary" in Ctx's language when empty.
	SecondaryLabel string
	TertiaryLabel  string

	// Ctx is the render context the default pane names are said in; nil is English.
	Ctx context.Context

	// DeepLinkParam names the query parameter that records the open pane and the key
	// its trigger declares with interactive.PaneKey (?pane=secondary:ticket-42); empty
	// leaves the URL alone. Read it with PaneDeepLink to paint the pane open on the server.
	DeepLinkParam string

	ID    string
	Class string

	// ExtraAttrs is forwarded to the root without the keys the component owns.
	ExtraAttrs html.Attrs
}

// PaneHost renders a primary pane plus one or two openable side panes.
func PaneHost(cfg PaneHostConfig) render.HTML {
	if cfg.Primary == "" {
		panic("ui: PaneHost requires Primary")
	}

	secondaryOpen := cfg.Secondary != "" && cfg.SecondaryOpen
	tertiaryOpen := cfg.Tertiary != "" && cfg.TertiaryOpen

	rootCls := "fui-pane-host"
	if secondaryOpen {
		rootCls += " fui-pane-host--secondary-open"
	}
	if tertiaryOpen {
		rootCls += " fui-pane-host--tertiary-open"
	}
	if cfg.Class != "" {
		rootCls += " " + cfg.Class
	}

	classes := headless.Classes{headless.PartRoot: rootCls, headless.PartPane: "fui-pane-host__pane"}
	classes[headless.Part("pane--secondary")] = "fui-pane-host__pane--secondary"
	classes[headless.Part("pane--primary")] = "fui-pane-host__pane--primary"
	classes[headless.Part("pane--tertiary")] = "fui-pane-host__pane--tertiary"

	out := headless.PaneHost(headless.PaneHostProps{
		Primary:        cfg.Primary,
		Secondary:      cfg.Secondary,
		Tertiary:       cfg.Tertiary,
		SecondaryOpen:  cfg.SecondaryOpen,
		TertiaryOpen:   cfg.TertiaryOpen,
		SecondaryLabel: cfg.SecondaryLabel,
		TertiaryLabel:  cfg.TertiaryLabel,
		DeepLinkParam:  cfg.DeepLinkParam,
		ID:             cfg.ID,
		ExtraAttrs:     headless.Safe(cfg.ExtraAttrs, "class"),
		Strings:        StringsFor(cfg.Ctx),
	}, classes)
	return paneHostStyle.WrapHTML(out)
}

// PaneDeepLink reads a PaneHost deep link, <slot> or <slot>:<key>, from q. ok is
// false unless slot is secondary or tertiary. key is untrusted: look it up, never
// reflect it.
func PaneDeepLink(q url.Values, param string) (slot, key string, ok bool) {
	if param == "" || q == nil {
		return "", "", false
	}
	raw := q.Get(param)
	if raw == "" {
		return "", "", false
	}
	slot, key, _ = strings.Cut(raw, ":")
	if slot != "secondary" && slot != "tertiary" {
		return "", "", false
	}
	return slot, key, true
}

var paneHostStyle = registerStaticStyle("ui-pane-host", `[data-cui-comp="ui-pane-host"] { display: grid; grid-template-columns: minmax(0, 1fr); gap: var(--fui-pane-host-gap, var(--spacing-lg, 16px)); align-items: start; position: relative; }
[data-cui-comp="ui-pane-host"] .fui-pane-host__pane { min-width: 0; }
[data-cui-comp="ui-pane-host"] [data-hui-pane][hidden] { display: none; }
[data-cui-comp="ui-pane-host"].fui-pane-host--secondary-open, [data-cui-comp="ui-pane-host"][data-hui-pane-open~="secondary"] { grid-template-columns: minmax(0, 1fr) var(--fui-pane-host-secondary-w, 360px); }
[data-cui-comp="ui-pane-host"].fui-pane-host--tertiary-open:not(.fui-pane-host--secondary-open), [data-cui-comp="ui-pane-host"][data-hui-pane-open~="tertiary"]:not([data-hui-pane-open~="secondary"]) { grid-template-columns: minmax(0, 1fr) var(--fui-pane-host-tertiary-w, 300px); }
[data-cui-comp="ui-pane-host"].fui-pane-host--secondary-open.fui-pane-host--tertiary-open, [data-cui-comp="ui-pane-host"][data-hui-pane-open~="secondary"][data-hui-pane-open~="tertiary"] { grid-template-columns: minmax(0, 1fr) var(--fui-pane-host-secondary-w, 360px) var(--fui-pane-host-tertiary-w, 300px); }
[data-cui-comp="ui-pane-host"] .fui-pane-host__pane--secondary, [data-cui-comp="ui-pane-host"] .fui-pane-host__pane--tertiary { background: var(--color-surface, transparent); border: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7); border-radius: var(--radii-lg, 10px); padding: var(--spacing-lg, 16px); }
@media (max-width: 768px) {
  [data-cui-comp="ui-pane-host"], [data-cui-comp="ui-pane-host"].fui-pane-host--secondary-open, [data-cui-comp="ui-pane-host"].fui-pane-host--tertiary-open, [data-cui-comp="ui-pane-host"].fui-pane-host--secondary-open.fui-pane-host--tertiary-open, [data-cui-comp="ui-pane-host"][data-hui-pane-open~="secondary"], [data-cui-comp="ui-pane-host"][data-hui-pane-open~="tertiary"], [data-cui-comp="ui-pane-host"][data-hui-pane-open~="secondary"][data-hui-pane-open~="tertiary"] { grid-template-columns: minmax(0, 1fr); }
  [data-cui-comp="ui-pane-host"] [data-hui-pane="secondary"], [data-cui-comp="ui-pane-host"] [data-hui-pane="tertiary"] { position: fixed; inset-block: 0; inset-inline-end: 0; block-size: 100vh; z-index: var(--z-modal, 300); `+style.OverlayEdgeDrawerCSS("", "end", "min(85vw, var(--fui-pane-host-drawer-w, var(--ui-overlay-drawer-width, 400px)))")+` padding: var(--spacing-lg, 16px); padding-block-start: max(var(--spacing-lg, 16px), env(safe-area-inset-top, 0px)); padding-block-end: max(var(--spacing-lg, 16px), env(safe-area-inset-bottom, 0px)); padding-inline-end: max(var(--spacing-lg, 16px), env(safe-area-inset-right, 0px)); --ui-sticky-top: 0px; transition: translate `+style.OverlayEnterDuration+` `+style.OverlayEnterEasing+`, opacity var(--duration-fast, 150ms) var(--easing-ease-out, cubic-bezier(0.16, 1, 0.3, 1)), display `+style.OverlayEnterDuration+` allow-discrete; }
  [data-cui-comp="ui-pane-host"] [data-hui-pane="secondary"][hidden], [data-cui-comp="ui-pane-host"] [data-hui-pane="tertiary"][hidden] { translate: 100% 0; opacity: 0; pointer-events: none; }
  [dir="rtl"] [data-cui-comp="ui-pane-host"] [data-hui-pane="secondary"][hidden], [dir="rtl"] [data-cui-comp="ui-pane-host"] [data-hui-pane="tertiary"][hidden], [data-cui-comp="ui-pane-host"][dir="rtl"] [data-hui-pane="secondary"][hidden], [data-cui-comp="ui-pane-host"][dir="rtl"] [data-hui-pane="tertiary"][hidden] { translate: -100% 0; }
  @starting-style {
    [data-cui-comp="ui-pane-host"] [data-hui-pane="secondary"]:not([hidden]), [data-cui-comp="ui-pane-host"] [data-hui-pane="tertiary"]:not([hidden]) { translate: 100% 0; opacity: 0; }
    [dir="rtl"] [data-cui-comp="ui-pane-host"] [data-hui-pane="secondary"]:not([hidden]), [dir="rtl"] [data-cui-comp="ui-pane-host"] [data-hui-pane="tertiary"]:not([hidden]), [data-cui-comp="ui-pane-host"][dir="rtl"] [data-hui-pane="secondary"]:not([hidden]), [data-cui-comp="ui-pane-host"][dir="rtl"] [data-hui-pane="tertiary"]:not([hidden]) { translate: -100% 0; }
  }
}
[data-hui-pane-mode="overlay"] [data-hui-pane="secondary"]:not([hidden]), [data-hui-pane-mode="overlay"] [data-hui-pane="tertiary"]:not([hidden]) { position: fixed; inset-block: 0; inset-inline-end: 0; block-size: 100vh; z-index: var(--z-modal, 300); `+style.OverlayEdgeDrawerCSS("", "end", "min(85vw, var(--fui-pane-host-drawer-w, var(--ui-overlay-drawer-width, 400px)))")+` padding: var(--spacing-lg, 16px); padding-block-start: max(var(--spacing-lg, 16px), env(safe-area-inset-top, 0px)); padding-block-end: max(var(--spacing-lg, 16px), env(safe-area-inset-bottom, 0px)); padding-inline-end: max(var(--spacing-lg, 16px), env(safe-area-inset-right, 0px)); --ui-sticky-top: 0px; }
[data-hui-pane-mode="overlay"]::before { content: ""; position: fixed; inset: 0; `+style.OverlayBackdropCSS("", "var(--fui-pane-host-scrim, "+style.OverlayScrim+")")+` z-index: calc(var(--z-modal, 300) - 1); cursor: pointer; }
@media (prefers-reduced-motion: no-preference) {
  [data-hui-pane-mode="overlay"]::before { animation: fui-pane-host-scrim-in `+style.OverlayEnterDuration+` `+style.OverlayEnterEasing+`; }
  @keyframes fui-pane-host-scrim-in {
    from { opacity: 0; }
    to { opacity: 1; }
  }
}
@media (prefers-reduced-motion: reduce) {
  [data-cui-comp="ui-pane-host"] [data-hui-pane="secondary"], [data-cui-comp="ui-pane-host"] [data-hui-pane="tertiary"] { transition: none; }
  [data-hui-pane-mode="overlay"]::before { animation: none; }
}`)
