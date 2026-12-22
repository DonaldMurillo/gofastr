package a

import (
	"context"

	app "github.com/DonaldMurillo/gofastr/core-ui/app"
)

var testLayout = app.NewLayout("test", app.LayoutSpec{}, func(ctx context.Context, l *app.LayoutTree) app.HTML {
	_, _ = app.MatchFromContext(ctx)
	return l.Primary()
})
