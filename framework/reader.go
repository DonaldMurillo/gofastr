package framework

import (
	"context"
	"fmt"

	"github.com/DonaldMurillo/gofastr/framework/crud"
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
	return a.wireCrudHandler(ent).Reader(ctx), nil
}
