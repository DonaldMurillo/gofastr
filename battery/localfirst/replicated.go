package localfirst

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

type replicated struct {
	name string
	ent  *entity.Entity
	ch   *crud.CrudHandler
	// writable is the wire keys a caller of the entity's update route may set.
	writable map[string]bool
}

func replicate(app *framework.App, names []string) ([]*replicated, error) {
	var out []*replicated
	var errs []error
	for _, name := range names {
		ch, err := app.CrudHandler(name)
		if err != nil {
			errs = append(errs, fmt.Errorf("localfirst: entity %q: %w", name, err))
			continue
		}
		r := &replicated{name: name, ent: ch.Entity, ch: ch}
		if err := r.check(app, names); err != nil {
			errs = append(errs, fmt.Errorf("localfirst: entity %q: %w", name, err))
			continue
		}
		r.writable = r.writableKeys()
		out = append(out, r)
	}
	return out, errors.Join(errs...)
}

func (r *replicated) check(app *framework.App, names []string) error {
	cfg := r.ent.Config
	switch {
	case !app.EntityCRUDMounted(r.ent):
		return errors.New("its CRUD routes are off, so the server gives its rows to nobody; turn Exposure.CRUD on or leave it out of Entities")
	case r.ent.Version != "":
		return fmt.Errorf("it is registered in the route group %q, whose middleware a sync would not run; register it with App.Entity", r.ent.Version)
	case app.EntityReadOnlyMounted(r.ent):
		return errors.New("it is a database view; sync the entities it reads and every browser computes it")
	case cfg.Unmanaged:
		return errors.New("it is Unmanaged, so the browser build has no table for it")
	}
	keys := r.ent.KeyColumns()
	if len(keys) != 1 {
		return fmt.Errorf("its key has %d columns; a synced entity has one", len(keys))
	}
	for _, f := range r.ent.GetFields() {
		if f.Name == keys[0] && f.AutoGenerate == schema.AutoIncrement {
			return fmt.Errorf("the database numbers its key %q, so two browsers offline would give two rows the same one; use a UUID key", f.Name)
		}
	}
	for _, rel := range cfg.Relations {
		if rel.Type != entity.RelManyToOne || slices.Contains(names, rel.Entity) || slices.Contains(rel.ForeignKey, cfg.Scope.OwnerField) {
			continue
		}
		return fmt.Errorf("%s points at %q, which is not synced, so a browser could not check it; add %q to Entities",
			strings.Join(rel.ForeignKey, ", "), rel.Entity, rel.Entity)
	}
	return nil
}

func (r *replicated) writableKeys() map[string]bool {
	cfg := r.ent.Config
	out := map[string]bool{}
	for _, f := range r.ent.GetFields() {
		switch {
		case f.AutoGenerate != schema.AutoNone, f.Hidden, f.ReadOnly && !r.stateField(f.Name), f.Many,
			f.Name == cfg.Scope.OwnerField, cfg.Scope.MultiTenant && f.Name == cfg.TenantColumn(),
			slices.Contains(r.ent.KeyColumns(), f.Name):
			continue
		}
		out[r.ch.WireKey(f.Name)] = true
	}
	return out
}

func (r *replicated) stateField(name string) bool {
	return r.ent.Config.States != nil && r.ent.Config.States.Field == name
}

func (r *replicated) keyWire() string { return r.ch.WireKey(r.ent.KeyColumns()[0]) }
