package framework

import (
	"context"

	"github.com/DonaldMurillo/gofastr/framework/internal/livehub"
)

// liveReader is the scoped reader live data renders and reads records
// through: App.Reader, so every gate a GET runs applies to the viewer.
func (a *App) liveReader(ctx context.Context, entity string) (livehub.Reader, error) {
	return a.Reader(ctx, entity)
}
