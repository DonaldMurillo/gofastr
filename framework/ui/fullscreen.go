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

var fullscreenClasses = lazyClasses{fn: func() headless.Classes {
	return headless.Classes{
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
}}

// Fullscreen wraps content with an "Open fullscreen" trigger that moves the
// live DOM subtree into a full-viewport top-layer <dialog> and restores it
// inline on close or Escape.
func Fullscreen(cfg FullscreenConfig, children ...render.HTML) render.HTML {
	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	w := stringsForReadOnly(ctx)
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
	}, fullscreenClasses.get(), children...)))
}

var fullscreenStyle = registry.LazyStyle{Name: "ui-fullscreen", CSS: fullscreenCSS}

func fullscreenCSS(_ style.Theme) string {
	return staticCSS("fullscreen.css")
}
