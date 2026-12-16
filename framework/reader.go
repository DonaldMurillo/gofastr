package framework

import (
	"context"
	"fmt"

	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

// Reader returns a crud.Reader of entity name for the caller on ctx: reads
// that run every gate a GET runs, whether or not the entity's CRUD routes
// are mounted. It errors when name is not registered or the app has no DB.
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

// readHandler is the handler App.Reader reads ent through, wired on first
// use and kept, at most one per registered entity. A Reader never writes
// through it or hands it out, and everything wireCrudHandler reads is set
// by NewApp, so one serves every caller; wiring one per call rebuilt its
// field snapshot twice.
func (a *App) readHandler(ent *entity.Entity) *crud.CrudHandler {
	if ch, ok := a.readHandlers.Load(ent); ok {
		return ch.(*crud.CrudHandler)
	}
	ch, _ := a.readHandlers.LoadOrStore(ent, a.wireCrudHandler(ent))
	return ch.(*crud.CrudHandler)
}
