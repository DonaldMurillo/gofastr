package ui

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui/icons"
)

// FullscreenConfig configures a Fullscreen container whose content renders
// inline (or trigger-only) and promotes into a full-viewport top-layer
// <dialog> when opened.
type FullscreenConfig struct {
	ID string
	// Title names the fullscreen overlay dialog and shows in its top chrome bar.
	Title string
	// TriggerLabel overrides the localized "Open fullscreen" button label.
	TriggerLabel string
	// CloseLabel overrides the localized "Exit fullscreen" button label.
	CloseLabel string
	// TriggerOnly hides the inline preview and renders only the launch button;
	// clicking it opens the content directly in the fullscreen overlay.
	TriggerOnly bool
	// Padded adds comfortable inner padding inside the fullscreen body for
	// page-level content (leave false for edge-to-edge shells like Workbench).
	Padded bool

	Class      string
	ExtraAttrs html.Attrs
	Ctx        context.Context
}

var fullscreenClasses = headless.Classes{
	headless.PartRoot:                "fui-fullscreen",
	headless.PartFullscreenBar:       "fui-fullscreen__bar",
	headless.PartFullscreenTrigger:   buttonClassTokens(ButtonSecondary, ButtonSizeSmall) + " fui-fullscreen__trigger",
	headless.PartFullscreenSlot:      "fui-fullscreen__slot",
	headless.PartFullscreenContent:   "fui-fullscreen__content",
	headless.PartFullscreenDialog:    "fui-fullscreen__dialog",
	headless.PartFullscreenDialogBar: "fui-fullscreen__dialog-bar",
	headless.PartFullscreenTitle:     "fui-fullscreen__title",
	headless.PartFullscreenClose:     buttonClassTokens(ButtonGhost, ButtonSizeSmall) + " fui-fullscreen__close",
	headless.PartFullscreenBody:      "fui-fullscreen__body",
}

// Fullscreen wraps content with an "Open fullscreen" trigger that moves the
// live DOM subtree into a full-viewport top-layer <dialog> and restores it
// inline on close or Escape.
func Fullscreen(cfg FullscreenConfig, children ...render.HTML) render.HTML {
	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	w := StringsFor(ctx)
	openLabel := cfg.TriggerLabel
	if openLabel == "" {
		openLabel = w.FullscreenOpen
	}
	closeLabel := cfg.CloseLabel
	if closeLabel == "" {
		closeLabel = w.FullscreenClose
	}

	openContent := headless.Own(render.Join(
		Icon(icons.Maximize2, IconConfig{Size: "14"}),
		html.Span(html.TextConfig{}, render.Text(openLabel)),
	))
	closeContent := headless.Own(render.Join(
		Icon(icons.Minimize2, IconConfig{Size: "14"}),
		html.Span(html.TextConfig{}, render.Text(closeLabel)),
	))

	cls := cfg.Class
	if cfg.Padded {
		cls = joinNonEmpty("fui-fullscreen--padded", cls)
	}
	if cfg.TriggerOnly {
		cls = joinNonEmpty("fui-fullscreen--trigger-only", cls)
	}

	return buttonStyle.WrapHTML(fullscreenStyle.WrapHTML(headless.Fullscreen(headless.FullscreenProps{
		ID:             cfg.ID,
		Title:          cfg.Title,
		TriggerLabel:   openLabel,
		TriggerContent: openContent,
		CloseLabel:     closeLabel,
		CloseContent:   closeContent,
		TriggerOnly:    cfg.TriggerOnly,
		ExtraAttrs:     headless.Safe(cfg.ExtraAttrs, "class", "id"),
		Parts:          rootClassParts(cls),
		Strings:        w,
	}, fullscreenClasses, children...)))
}

var fullscreenStyle = registry.RegisterStyle("ui-fullscreen", fullscreenCSS)

func fullscreenCSS(_ style.Theme) string {
	return `[data-cui-comp="ui-fullscreen"] {
  display: flex;
  flex-direction: column;
  gap: var(--spacing-sm, 4px);
  inline-size: 100%;
  min-inline-size: 0;
}
[data-cui-comp="ui-fullscreen"] .fui-fullscreen__bar {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: var(--spacing-xs, 2px);
}
[data-cui-comp="ui-fullscreen"].fui-fullscreen--trigger-only .fui-fullscreen__bar {
  justify-content: flex-start;
}
@media (pointer: coarse) {
  [data-cui-comp="ui-fullscreen"] .fui-fullscreen__trigger,
  [data-cui-comp="ui-fullscreen"] .fui-fullscreen__close {
    min-block-size: var(--spacing-touch-target, 44px);
  }
}
[data-cui-comp="ui-fullscreen"] .fui-fullscreen__slot {
  min-inline-size: 0;
}
[data-cui-comp="ui-fullscreen"] .fui-fullscreen__slot[hidden] {
  display: none;
}
[data-cui-comp="ui-fullscreen"] .fui-fullscreen__dialog {
  display: none;
}
[data-cui-comp="ui-fullscreen"] .fui-fullscreen__dialog[open] {
  display: flex;
  flex-direction: column;
  position: fixed;
  inset: 0;
  inline-size: 100vw;
  inline-size: 100dvw;
  block-size: 100vh;
  block-size: 100dvh;
  max-inline-size: none;
  max-block-size: none;
  margin: 0;
  padding: 0;
  border: 0;
  background: var(--color-background);
  color: var(--color-text);
  overflow: hidden;
  box-sizing: border-box;
}
[data-cui-comp="ui-fullscreen"] .fui-fullscreen__dialog::backdrop {
  background: var(--color-background);
}
@media (prefers-reduced-motion: no-preference) {
  [data-cui-comp="ui-fullscreen"] .fui-fullscreen__dialog[open] {
    animation: fui-fullscreen-in var(--duration-fast, 150ms) var(--easing-ease-out, cubic-bezier(0.16, 1, 0.3, 1));
  }
  @keyframes fui-fullscreen-in {
    from { opacity: 0; }
    to { opacity: 1; }
  }
}
[data-cui-comp="ui-fullscreen"] .fui-fullscreen__dialog-bar {
  flex: 0 0 auto;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--spacing-sm, 4px);
  padding: var(--spacing-sm, 4px) var(--spacing-md, 8px);
  border-block-end: var(--stroke-thin, 1px) solid var(--color-border);
  background: var(--color-surface);
  min-block-size: var(--spacing-touch-target, 44px);
  box-sizing: border-box;
}
[data-cui-comp="ui-fullscreen"] .fui-fullscreen__title {
  font-size: var(--text-sm, 0.875rem);
  font-weight: var(--font-weight-semibold, 600);
  color: var(--color-text);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  min-inline-size: 0;
}
[data-cui-comp="ui-fullscreen"] .fui-fullscreen__close {
  margin-inline-start: auto;
  flex: 0 0 auto;
}
[data-cui-comp="ui-fullscreen"] .fui-fullscreen__body {
  flex: 1 1 auto;
  min-block-size: 0;
  min-inline-size: 0;
  overflow: auto;
  display: flex;
  flex-direction: column;
  --ui-box-bounded-size: 100%;
}
[data-cui-comp="ui-fullscreen"].fui-fullscreen--padded .fui-fullscreen__body {
  padding: var(--spacing-lg, 16px);
}
[data-cui-comp="ui-fullscreen"] .fui-fullscreen__body > .fui-fullscreen__content {
  flex: 1 1 auto;
  min-block-size: 0;
  min-inline-size: 0;
  display: flex;
  flex-direction: column;
}
/* Lift inline preview caps (like Box{Bounded: true} around Workbench) so shells
   fill the fullscreen overlay edge to edge. Lowered with :where() so caller
   classes on those roots always win. */
:where([data-cui-comp="ui-fullscreen"] .fui-fullscreen__body) .fui-box--bounded {
  max-block-size: none;
  block-size: 100%;
  border: 0;
  border-radius: 0;
  flex: 1 1 auto;
}
:where([data-cui-comp="ui-fullscreen"] .fui-fullscreen__body .fui-box--bounded) > [data-cui-comp="ui-workbench"] {
  block-size: 100%;
}
@media (pointer: coarse) {
  [data-cui-comp="ui-fullscreen"] .fui-fullscreen__trigger,
  [data-cui-comp="ui-fullscreen"] .fui-fullscreen__close {
    min-block-size: var(--spacing-touch-target, 44px);
  }
}`
}
