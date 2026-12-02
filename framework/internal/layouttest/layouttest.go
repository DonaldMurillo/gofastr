// Package layouttest builds the tree layouts framework and uihost test
// fixtures render screens in: the chrome the removed fixed-template API
// emitted, spelled as tree layouts.
package layouttest

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// Bare is a layout whose body is the primary slot alone.
func Bare(name string) *app.Layout {
	return app.NewLayout(name, app.LayoutSpec{}, func(ctx context.Context, l *app.LayoutTree) render.HTML {
		return l.Primary()
	})
}

// Sidebar renders a sidebar nav beside the primary slot.
func Sidebar(name string, sidebar component.Component) *app.Layout {
	return app.NewLayout(name, app.LayoutSpec{}, func(ctx context.Context, l *app.LayoutTree) render.HTML {
		inner, _ := component.SafeRenderCtx(ctx, sidebar)
		return html.Div(html.DivConfig{Class: "layout-body"},
			//gofastr:allow(rawtext) a test fixture's nav label, matched by tests and never shown to a user
			html.Nav(html.NavConfig{Label: "Sidebar"}, inner),
			l.Primary(),
		)
	})
}
