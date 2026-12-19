package framework

import (
	"context"

	"github.com/DonaldMurillo/gofastr/framework/internal/livehub"
)

func (a *App) liveReader(ctx context.Context, entity string) (livehub.Reader, error) {
	return a.Reader(ctx, entity)
}
