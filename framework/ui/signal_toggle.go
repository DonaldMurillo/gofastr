package ui

import (
	"context"
	"fmt"
	"strconv"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

var signalToggleStyle = registry.LazyStyle{Name: "fui-toggle", CSS: signalToggleCSS}

func signalToggleCSS(t style.Theme) string {
	return staticCSS("signalToggle.css") +
		staticCSS("signalToggle_2.css") +
		staticCSS("signalToggle_3.css") +
		`[data-cui-comp="fui-toggle"][aria-checked="true"] .fui-toggle__track{background:var(--fui-primary, var(--color-primary, #18181B))}` +
		`[data-cui-comp="fui-toggle"][aria-checked="true"] .fui-toggle__thumb{transform:translateX(calc(var(--fui-toggle-dir, 1) * (var(--_toggle-track-w) - var(--_toggle-thumb) - var(--ui-toggle-thumb-inset, 2px) * 2)));background:var(--color-primary-fg, #fff)}` +
		`[data-cui-comp="fui-toggle"]:dir(rtl){--fui-toggle-dir:-1}` +
		`[data-cui-comp="fui-toggle"]:focus-visible{outline:var(--stroke-focus, 2px) solid var(--color-text-subtle);outline-offset:var(--stroke-focus-offset, 2px);border-radius:var(--radii-sm, 6px)}` +
		`@media ` + style.BelowMD(t) + `, (pointer: coarse){[data-cui-comp="fui-toggle"]{--_toggle-track-w:var(--ui-toggle-track-width, var(--ui-toggle-track-width-touch, 3rem));--_toggle-thumb:var(--ui-toggle-thumb-size, var(--ui-toggle-thumb-size-touch, 1.5rem))}}`
}

// SignalToggleConfig configures a switch that flips a client signal.
type SignalToggleConfig struct {
	// SignalName is the signal flipped. Required unless Slice is set.
	SignalName string
	// Slice supplies the signal name and first-paint value; it wins over SignalName.
	Slice *store.Slice[bool]
	// Label is the aria-label. Default: the signal name.
	Label string
	// Class adds classes.
	Class string
	// Ctx is the render context a Slice's first paint is read from.
	Ctx context.Context
	// ExtraAttrs land on the button; class, data-cui-*, type, role, aria-checked and aria-label are dropped.
	ExtraAttrs html.Attrs
}

// SignalToggle renders a <button role="switch"> bound to a boolean signal.
func SignalToggle(cfg SignalToggleConfig) render.HTML {
	name := cfg.SignalName
	initial := false
	if cfg.Slice != nil {
		name = cfg.Slice.Name()
		initial = cfg.Slice.Value(cfg.Ctx)
	}
	if name == "" {
		panic("ui: SignalToggle requires SignalName or Slice")
	}
	label := cfg.Label
	if label == "" {
		label = name
	}
	cls := "fui-toggle"
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}
	initStr := strconv.FormatBool(initial)

	escName := render.Escape(name)
	escLabel := render.Escape(label)
	escCls := render.Escape(cls)

	extraAttrs := serializeExtraAttrs(html.SafeExtraAttrs(cfg.ExtraAttrs,
		"type", "role", "aria-checked", "aria-label"))

	inner := fmt.Sprintf(
		`<span class="fui-toggle__track" data-cui-internal=""><span class="fui-toggle__thumb"></span></span>`+
			`<span class="fui-toggle__label" data-cui-internal="" data-cui-signal="%s">%s</span>`,
		escName, initStr,
	)

	//gofastr:allow(GOFASTR1403) every operand is render.Escape output, render.Attr output or the fixed inner markup
	return render.HTML(fmt.Sprintf(
		`<button type="button" class="%s" data-cui-comp="fui-toggle"`+
			` data-cui-signal-toggle="%s"`+
			` data-cui-signal="%s" data-cui-signal-mode="attr" data-cui-signal-attr="aria-checked"`+
			` role="switch" aria-checked="%s" aria-label="%s"%s>%s</button>`,
		escCls, escName, escName, initStr, escLabel, extraAttrs, inner,
	))
}
