package app

import "github.com/DonaldMurillo/gofastr/core-ui/style"

// InterceptOverlayCSS returns the chrome for an intercepted route's overlay, the drawer or sheet
// that a soft navigation from a declared origin presents instead of a full page (see intercept.go).
func InterceptOverlayCSS() string {
	return `/* Intercepted-route overlay: a scrim over the page that stays
   mounted underneath, with each layer docked to an edge. */
[data-cui-intercept-overlay] {
  position: fixed;
  inset: 0;
  /* --z-modal is the framework's overlay tier (300), the same one
     ui.PaneHost's drawer and sticky's "modal" tier use. Anything lower
     paints UNDER app chrome — a sticky site header sits at 50 — and the
     top of the overlay gets clipped. */
  z-index: var(--z-modal, 300);
` + style.OverlayBackdropCSS("  ", "var(--ui-intercept-overlay-bg, "+style.OverlayScrim+")") + `  /* A record's form needs room: half the viewport, between 480px and
     720px, unless the theme's knob says otherwise. */
  --cui-intercept-drawer-w: var(--ui-intercept-drawer-w, clamp(480px, 50vw, 720px));
}
/* Every layer is positioned on its own, so stacked layers overlap
   instead of sharing the host's width. */
[data-cui-intercept-overlay] > * {
  position: absolute;
  background-color: var(--color-surface, #fff);
  color: var(--color-text, #09090B);
  overflow-y: auto;
  overscroll-behavior: contain;
  /* The layer's inset, named so chrome inside it (ui.DrawerBar) can
     bleed to the layer's edges. */
  --cui-intercept-pad: clamp(calc(var(--spacing-sm, 4px) * 5), 3vw, var(--spacing-2xl, 32px));
  padding: var(--cui-intercept-pad);
  box-shadow: var(--ui-intercept-shadow, ` + style.OverlayShadow + `);
}
/* Stacked layers: only the top one is live; the runtime marks the rest
   inert. Every layer over another casts the scrim over everything under
   it (an outer spread shadow paints over earlier siblings, never over
   the layer itself), the way the first layer sits over the page's
   scrim, so each lower layer dims one step per layer above it. */
[data-cui-intercept-overlay] > * + * {
  box-shadow: 0 0 0 100vmax var(--ui-intercept-overlay-bg, ` + style.OverlayScrim + `), var(--ui-intercept-shadow, ` + style.OverlayShadow + `);
}
/* Drawer: docked to the inline end, full height. Stacked drawers
   overlap there, each one a step narrower than the layer under it, so
   the lower layers stay visible as a strip at the inline start. */
[data-cui-intercept-overlay] > [data-cui-intercept-as="drawer"] {
  inset-block: 0;
  inset-inline-end: 0;
  width: min(var(--cui-intercept-drawer-w), 100%);
  border-inline-start: ` + style.OverlayBorder + `;
  border-start-start-radius: ` + style.OverlayRadius + `;
  border-end-start-radius: ` + style.OverlayRadius + `;
}
[data-cui-intercept-overlay] > [data-cui-intercept-as="drawer"]:nth-child(2) {
  width: min(calc(var(--cui-intercept-drawer-w) - var(--ui-intercept-stack-step, var(--spacing-2xl, 32px))), 100%);
}
[data-cui-intercept-overlay] > [data-cui-intercept-as="drawer"]:nth-child(3) {
  width: min(calc(var(--cui-intercept-drawer-w) - 2 * var(--ui-intercept-stack-step, var(--spacing-2xl, 32px))), 100%);
}
[data-cui-intercept-overlay] > [data-cui-intercept-as="drawer"]:nth-child(4) {
  width: min(calc(var(--cui-intercept-drawer-w) - 3 * var(--ui-intercept-stack-step, var(--spacing-2xl, 32px))), 100%);
}
/* Sheet: docked to the bottom, capped so the page stays visible above.
   Stacked sheets overlap at the bottom edge, full width. */
[data-cui-intercept-overlay] > [data-cui-intercept-as="sheet"] {
  inset-inline: 0;
  inset-block-end: 0;
  max-height: var(--ui-intercept-sheet-h, 85vh);
  border-top: ` + style.OverlayBorder + `;
  border-start-start-radius: ` + style.OverlayRadius + `;
  border-start-end-radius: ` + style.OverlayRadius + `;
  --cui-intercept-handle-h: 28px;
}
/* Grab handle: hidden on side-docked desktop drawers, visible atop
   bottom-docked sheets so touch users can drag to resize or dismiss. */
[data-cui-intercept-overlay] > * > [data-cui-drag-handle="true"] {
  display: none;
}
[data-cui-intercept-overlay] > [data-cui-intercept-as="sheet"] > [data-cui-drag-handle="true"] {
  position: sticky;
  inset-block-start: calc(-1 * var(--cui-intercept-pad, 0px));
  z-index: 2;
  display: flex;
  align-items: center;
  justify-content: center;
  block-size: var(--cui-intercept-handle-h, 28px);
  margin: calc(-1 * var(--cui-intercept-pad, 0px)) calc(-1 * var(--cui-intercept-pad, 0px)) var(--cui-intercept-pad, 0px);
  background: var(--color-surface, #fff);
  cursor: grab;
  touch-action: none;
}
[data-cui-intercept-overlay] > * > [data-cui-drag-handle="true"]::before {
  content: "";
  inline-size: var(--ui-intercept-handle-width, 36px);
  block-size: var(--ui-intercept-handle-height, 4px);
  border-radius: var(--radii-full, 9999px);
  background: var(--color-border-strong, var(--color-border, #d4d4d8));
}
[data-cui-intercept-overlay] > [data-cui-dragging="true"] {
  animation: none;
  transition: none;
}
[data-cui-intercept-overlay] > [data-cui-dragging="true"] > [data-cui-drag-handle="true"] {
  cursor: grabbing;
}
/* Below the drawer breakpoint a side drawer is a poor fit; present it
   as a sheet instead. Matches the pane-host collapse at the same width. */
@media (max-width: 768px) {
  /* :nth-child(n) outranks the per-depth widths above; stacked sheets
     overlap at the bottom edge, full width. */
  [data-cui-intercept-overlay] > [data-cui-intercept-as="drawer"]:nth-child(n) {
    inset-block-start: auto;
    inset-inline: 0;
    width: 100%;
    height: auto;
    max-height: var(--ui-intercept-sheet-h, 85vh);
    border-inline-start: none;
    border-top: ` + style.OverlayBorder + `;
    border-start-start-radius: ` + style.OverlayRadius + `;
    border-start-end-radius: ` + style.OverlayRadius + `;
    border-end-start-radius: 0;
    --cui-intercept-handle-h: 28px;
  }
  [data-cui-intercept-overlay] > [data-cui-intercept-as="drawer"] > [data-cui-drag-handle="true"] {
    position: sticky;
    inset-block-start: calc(-1 * var(--cui-intercept-pad, 0px));
    z-index: 2;
    display: flex;
    align-items: center;
    justify-content: center;
    block-size: var(--cui-intercept-handle-h, 28px);
    margin: calc(-1 * var(--cui-intercept-pad, 0px)) calc(-1 * var(--cui-intercept-pad, 0px)) var(--cui-intercept-pad, 0px);
    background: var(--color-surface, #fff);
    cursor: grab;
    touch-action: none;
  }
}
@media (prefers-reduced-motion: no-preference) {
  [data-cui-intercept-overlay] > * { animation: cui-intercept-in ` + style.OverlayEnterDuration + ` ` + style.OverlayEnterEasing + `; }
  @keyframes cui-intercept-in {
    from { transform: translateY(8px); opacity: var(--opacity-muted, 0.6); }
    to   { transform: none; opacity: 1; }
  }
}
`
}
