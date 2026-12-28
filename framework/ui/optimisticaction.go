package ui

import (
	"context"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// OptimisticActionConfig configures an OptimisticAction button.
type OptimisticActionConfig struct {
	// Endpoint is the URL the click fires against. Required.
	Endpoint string
	// Method is "POST" (default), "DELETE", "PATCH" or "PUT".
	Method string
	// IdleLabel is the rest-state text. Required.
	IdleLabel string
	// SuccessLabel is shown at once on click. Required.
	SuccessLabel string
	// IdleIcon renders beside IdleLabel.
	IdleIcon render.HTML
	// SuccessIcon renders beside SuccessLabel.
	SuccessIcon render.HTML
	// Variant is the Button variant. Default primary.
	Variant ButtonVariant
	// Size is the Button size.
	Size  ButtonSize
	ID    string
	Class string
	// ExtraAttrs land on the button; class, id, data-cui-*, type and data-state are dropped.
	ExtraAttrs html.Attrs
	// FailedText is the sentence announced on a refusal. Empty takes the Strings default.
	FailedText string
	// Disabled renders the button disabled at rest.
	Disabled bool
	// Ctx resolves the default words. Nil uses English.
	Ctx context.Context
}

// OptimisticAction renders a button that flips to SuccessLabel on
// click and rolls back when the request fails.
func OptimisticAction(cfg OptimisticActionConfig) render.HTML {
	if cfg.Endpoint == "" {
		panic("ui: OptimisticAction requires Endpoint")
	}
	if cfg.IdleLabel == "" {
		panic("ui: OptimisticAction requires IdleLabel")
	}
	if cfg.SuccessLabel == "" {
		panic("ui: OptimisticAction requires SuccessLabel")
	}
	ov := buttonVariant("OptimisticAction", cfg.Variant)
	checkButtonSize("OptimisticAction", cfg.Size)

	parts := headless.Parts{}
	if extra := strings.TrimSpace(buttonClassTokens(ov, cfg.Size) + " fui-optimistic-action " + cfg.Class); extra != "" {
		parts.Attrs = headless.PartAttrs{headless.PartRoot: {"class": strings.TrimSpace(extra)}}
	}
	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return optimisticActionStyle.WrapHTML(headless.OptimisticAction(headless.OptimisticActionProps{
		Endpoint:     cfg.Endpoint,
		Method:       cfg.Method,
		IdleLabel:    cfg.IdleLabel,
		SuccessLabel: cfg.SuccessLabel,
		IdleIcon:     cfg.IdleIcon,
		DoneIcon:     cfg.SuccessIcon,
		Variant:      string(ov),
		Size:         string(cfg.Size),
		Disabled:     cfg.Disabled,
		FailedText:   cfg.FailedText,
		ID:           cfg.ID,
		ExtraAttrs:   headless.Safe(cfg.ExtraAttrs, "type", "data-state"),
		Parts:        parts,
		Strings:      stringsForReadOnly(ctx),
	}, optimisticActionClasses.get()))
}

var optimisticActionClasses = lazyClasses{fn: func() headless.Classes {
	return headless.Classes{
		headless.PartRoot:           "fui-button",
		headless.PartActionIdle:     "fui-optimistic-action__label",
		headless.PartActionDone:     "fui-optimistic-action__label",
		headless.PartIcon:           "fui-optimistic-action__icon",
		headless.PartVisuallyHidden: "fui-visually-hidden",
	}
}}

var optimisticActionStyle = registry.LazyStyle{Name: "ui-optimistic-action", CSS: func(_ style.Theme) string {
	return staticCSS("ui_optimistic_action.css")
}}
