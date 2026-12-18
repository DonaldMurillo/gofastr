package framework

import (
	"context"
	"fmt"

	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

// Reader returns a crud.Reader of entity name for the caller on ctx.
// It errors when name is not registered or the app has no DB.
func (a *App) Reader(ctx context.Context, name string) (*crud.Reader, error) {
	if a.DB == nil {
		return nil, fmt.Errorf("app.Reader: no DB configured")
	}
	ent, err := a.Registry.Get(name)
	if err != nil {
		return nil, fmt.Errorf("app.Reader: %w", err)
	}
	return a.readHandler(ent).Reader(ctx), nil
}

func (a *App) readHandler(ent *entity.Entity) *crud.CrudHandler {
	if ch, ok := a.readHandlers.Load(ent); ok {
		return ch.(*crud.CrudHandler)
	}
	ch, _ := a.readHandlers.LoadOrStore(ent, a.wireCrudHandler(ent))
	return ch.(*crud.CrudHandler)
}
