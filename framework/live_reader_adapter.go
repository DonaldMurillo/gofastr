package framework

import (
	"context"
	"net/http"

	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/internal/livehub"
)

// liveReader is the scoped reader live data reads through until
// App.Reader lands; then this file becomes a call to it.
func (a *App) liveReader(ctx context.Context, entity string) (livehub.Reader, error) {
	ch, err := a.CrudHandler(entity)
	if err != nil {
		return nil, err
	}
	if !ch.CanReadScoped(ctx) {
		return nil, errLiveUnreadable{}
	}
	return liveCrudReader{ch: ch, ctx: crud.WithReadHooks(ctx)}, nil
}

type liveCrudReader struct {
	ch  *crud.CrudHandler
	ctx context.Context
}

func (r liveCrudReader) List(opts crud.ListOptions) ([]map[string]any, error) {
	return r.ch.ListAll(r.ctx, opts)
}

func (r liveCrudReader) Get(id string, includes ...string) (map[string]any, error) {
	return r.ch.GetOne(r.ctx, id, includes)
}

// errLiveUnreadable is a caller the entity's read gates refuse; it reads
// as not found, so a reader cannot tell hidden from missing.
type errLiveUnreadable struct{}

func (errLiveUnreadable) Error() string   { return "not found" }
func (errLiveUnreadable) StatusCode() int { return http.StatusNotFound }
