package chat

import (
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/theme"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

func pageCSS() string {
	return pageCSSFor(nil)
}

func pageCSSFor(app *world.AppConfig) string {
	t := theme.PageTheme()
	applyAppOverrides(&t, app)
	return theme.PageCSS(t)
}

func applyAppOverrides(t *style.Theme, app *world.AppConfig) {
	if app == nil || len(app.Theme) == 0 {
		return
	}
	for k, v := range app.Theme {
		if !world.SafeThemeValue(v) {
			continue
		}
		switch k {
		case "primary":
			t.Colors.Primary = style.Color{Name: t.Colors.Primary.Name, Value: v}
		case "primary-fg":
			t.Colors.PrimaryFg = style.Color{Name: t.Colors.PrimaryFg.Name, Value: v}
		case "secondary":
			t.Colors.Secondary = style.Color{Name: t.Colors.Secondary.Name, Value: v}
		case "background":
			t.Colors.Background = style.Color{Name: t.Colors.Background.Name, Value: v}
		case "surface":
			t.Colors.Surface = style.Color{Name: t.Colors.Surface.Name, Value: v}
		case "surface-soft":
			t.Colors.SurfaceSoft = style.Color{Name: t.Colors.SurfaceSoft.Name, Value: v}
		case "text":
			t.Colors.Text = style.Color{Name: t.Colors.Text.Name, Value: v}
		case "text-muted":
			t.Colors.TextMuted = style.Color{Name: t.Colors.TextMuted.Name, Value: v}
		case "text-subtle":
			t.Colors.TextSubtle = style.Color{Name: t.Colors.TextSubtle.Name, Value: v}
		case "border":
			t.Colors.Border = style.Color{Name: t.Colors.Border.Name, Value: v}
		case "border-strong":
			t.Colors.BorderStrong = style.Color{Name: t.Colors.BorderStrong.Name, Value: v}
		case "accent":
			t.Colors.Accent = style.Color{Name: t.Colors.Accent.Name, Value: v}
		case "success":
			t.Colors.Success = style.Color{Name: t.Colors.Success.Name, Value: v}
		case "warning":
			t.Colors.Warning = style.Color{Name: t.Colors.Warning.Name, Value: v}
		case "danger":
			t.Colors.Danger = style.Color{Name: t.Colors.Danger.Name, Value: v}
		case "danger-fg":
			t.Colors.DangerFg = style.Color{Name: t.Colors.DangerFg.Name, Value: v}
		case "info":
			t.Colors.Info = style.Color{Name: t.Colors.Info.Name, Value: v}
		}
	}
}
