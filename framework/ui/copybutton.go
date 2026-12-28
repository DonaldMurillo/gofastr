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

var copyButtonClasses = lazyClasses{fn: func() headless.Classes {
	return headless.Classes{
		headless.PartRoot:       "fui-copy-btn-wrap",
		headless.PartControl:    "fui-copy-btn",
		headless.PartIcon:       "fui-copy-btn__icon",
		headless.PartLabel:      "fui-copy-btn__label",
		headless.PartCopyCopied: "fui-copy-btn__copied",
		headless.PartCopyFailed: "fui-copy-btn__failed",
		headless.PartStatus:     "fui-visually-hidden",
	}
}}

// CopyButton renders the button.
func CopyButton(cfg CopyButtonConfig) render.HTML {
	if cfg.Tile && (cfg.IconOnly || cfg.Inline || cfg.Ghost) {
		panic("ui: CopyButton Tile cannot be combined with IconOnly, Inline or Ghost")
	}
	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	strings := stringsForReadOnly(ctx)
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
	}, copyButtonClasses.get()))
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

var copyButtonStyle = registry.LazyStyle{Name: "ui-copy-btn", CSS: copyButtonCSS}

func copyButtonCSS(_ style.Theme) string {
	return staticCSS("copyButton.css")
}
