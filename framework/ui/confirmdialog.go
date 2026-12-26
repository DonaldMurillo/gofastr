package ui

import (
	"context"
	"sync"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
	"github.com/DonaldMurillo/gofastr/core/render"

	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

var (
	defaultConfirmTemplateOnce sync.Once
	defaultConfirmTemplateHTML render.HTML
)

func confirmDialogTemplate(ctx context.Context) render.HTML {
	if !hasActiveTranslator(ctx) {
		defaultConfirmTemplateOnce.Do(func() {
			defaultConfirmTemplateHTML = renderConfirmDialogTemplate(context.Background())
		})
		return defaultConfirmTemplateHTML
	}
	return renderConfirmDialogTemplate(ctx)
}

func renderConfirmDialogTemplate(ctx context.Context) render.HTML {
	confirm := i18nui.DialogConfirm.Text(ctx)
	button := func(label string, v ButtonVariant, part string) render.HTML {
		return Button(ButtonConfig{
			Ctx:        ctx,
			Label:      label,
			Variant:    v,
			ExtraAttrs: html.Attrs{"data-cui-confirm-part": part},
		})
	}
	return confirmDialogStyle.WrapHTML(render.Tag("dialog", map[string]string{
		"class":            "fui-confirm-dialog",
		"role":             "alertdialog",
		"aria-modal":       "true",
		"aria-labelledby":  "fui-confirm-dialog-title",
		"aria-describedby": "fui-confirm-dialog-message",
	},
		html.Heading(html.HeadingConfig{
			Level: 2, ID: "fui-confirm-dialog-title", Class: "fui-confirm-dialog__title",
			ExtraAttrs: html.Attrs{"data-cui-confirm-part": "title", "data-cui-internal": ""},
		}, render.Text(i18nui.DialogConfirmTitle.Text(ctx))),
		html.Paragraph(html.TextConfig{
			ID: "fui-confirm-dialog-message", Class: "fui-confirm-dialog__message",
			ExtraAttrs: html.Attrs{"data-cui-confirm-part": "message", "data-cui-internal": ""},
		}),
		html.Div(html.DivConfig{
			Class:      "fui-confirm-dialog__actions",
			ExtraAttrs: html.Attrs{"data-cui-internal": ""},
		},
			button(i18nui.DialogCancel.Text(ctx), ButtonSecondary, "cancel"),
			button(confirm, ButtonPrimary, "accept"),
			button(confirm, ButtonDanger, "accept-danger"),
		),
	))
}

var _ = registry.RegisterTemplate(preset.ConfirmTemplate, confirmDialogTemplate)

var confirmDialogStyle = registry.RegisterStyle("ui-confirm-dialog", confirmDialogCSS)

func confirmDialogCSS(_ style.Theme) string {
	return staticCSS("confirmDialog.css") + style.OverlayBackdropCSS("  ") + staticCSS("confirmDialog_2.css")
}
