package a

import (
	"context"

	app "example.app/core-ui/app"
)

var testLayout = app.NewLayout("test", app.LayoutSpec{}, func(ctx context.Context, l *app.LayoutTree) app.HTML {
	_, _ = app.MatchFromContext(ctx)
	return l.Primary()
})
