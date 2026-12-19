package ui

import (
	"context"
	_ "embed"
	"sync"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	gofastrruntime "github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui/icons"
)

//go:embed dictate.js
var dictateJS string

var (
	dictateButtonLabel       = i18n.Define("ui.dictate.label", "Dictate")
	defaultDictateButtonOnce sync.Once
	defaultDictateButtonHTML render.HTML
)

func dictateButtonTemplate(ctx context.Context) render.HTML {
	if !hasActiveTranslator(ctx) {
		defaultDictateButtonOnce.Do(func() {
			defaultDictateButtonHTML = renderDictateButtonTemplate(context.Background())
		})
		return defaultDictateButtonHTML
	}
	return renderDictateButtonTemplate(ctx)
}

func renderDictateButtonTemplate(ctx context.Context) render.HTML {
	return Button(ButtonConfig{
		Ctx:      ctx,
		Label:    dictateButtonLabel.Text(ctx),
		Icon:     icons.Mic,
		IconOnly: true,
		Variant:  ButtonGhost,
	})
}

func init() {
	gofastrruntime.RegisterStrings(dictateButtonLabel)
}

var (
	_ = registry.RegisterTemplate(preset.DictateButtonTemplate, dictateButtonTemplate)
	_ = registry.RegisterBehavior(
		"dictate",
		dictateJS,
		registry.Markers("[data-cui-dictate]"),
		registry.Requires("compute"),
	)
)
