package ui

import (
	"context"
	"net/url"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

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

	classes := headless.Classes{
		headless.PartRoot: rootCls,
		headless.PartPane: "fui-pane-host__pane",
	}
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
		Strings:        stringsForReadOnly(cfg.Ctx),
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

var paneHostStyle = registry.LazyStyle{Name: "ui-pane-host", CSS: paneHostCSS}

func paneHostCSS(_ style.Theme) string {
	return staticCSS("paneHost.css") + style.OverlayEdgeDrawerCSS("    ", "end", "min(85vw, var(--fui-pane-host-drawer-w, var(--ui-overlay-drawer-width, 400px)))") + staticCSS("paneHost_2.css") + style.OverlayEnterDuration + ` ` + style.OverlayEnterEasing + `,
      opacity var(--duration-fast, 150ms) var(--easing-ease-out, cubic-bezier(0.16, 1, 0.3, 1)),
      display ` + style.OverlayEnterDuration + staticCSS("paneHost_3.css") + style.OverlayEdgeDrawerCSS("  ", "end", "min(85vw, var(--fui-pane-host-drawer-w, var(--ui-overlay-drawer-width, 400px)))") + staticCSS("paneHost_4.css") + style.OverlayBackdropCSS("  ", "var(--fui-pane-host-scrim, "+style.OverlayScrim+")") + `  z-index: calc(var(--z-modal, 300) - 1);
  cursor: pointer;
}
@media (prefers-reduced-motion: no-preference) {
  [data-hui-pane-mode="overlay"]::before {
    animation: fui-pane-host-scrim-in ` + style.OverlayEnterDuration + ` ` + style.OverlayEnterEasing + staticCSS("paneHost_5.css")
}
