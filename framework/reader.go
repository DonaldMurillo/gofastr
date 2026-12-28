package framework

import (
	"context"
	"fmt"

	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

// Reader returns a crud.Reader of entity name for the caller on ctx.
// It errors when name is not registered, the app has no DB, or the entity's
// CRUD routes mount in a route group, whose middleware needs a request.
func (a *App) Reader(ctx context.Context, name string) (*crud.Reader, error) {
	if a.DB == nil {
		return nil, fmt.Errorf("app.Reader: no DB configured")
	}
	ent, err := a.Registry.Get(name)
	if err != nil {
		return nil, fmt.Errorf("app.Reader: %w", err)
	}
	if a.entityGrouped(ent) && a.entityCRUDEnabled(ent) {
		return nil, fmt.Errorf("app.Reader: %q mounts its CRUD routes in a route group, and a Reader cannot run the group's middleware; declare the read rule in Exposure.Access or register it with App.Entity", name)
	}
	return a.readHandler(ent).Reader(ctx), nil
}

func (a *App) readHandler(ent *entity.Entity) *crud.CrudHandler {
	a.readHandlersMu.RLock()
	ch := a.readHandlers[ent]
	a.readHandlersMu.RUnlock()
	if ch != nil {
		return ch
	}
	wired := a.wireCrudHandler(ent)
	a.readHandlersMu.Lock()
	defer a.readHandlersMu.Unlock()
	if existing := a.readHandlers[ent]; existing != nil {
		return existing
	}
	if a.readHandlers == nil {
		a.readHandlers = make(map[*entity.Entity]*crud.CrudHandler)
	}
	a.readHandlers[ent] = wired
	return wired
}
