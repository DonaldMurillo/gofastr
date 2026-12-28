package localfirst

import (
	"cmp"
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
	// kept is the wire keys of the columns a caller is shown.
	kept map[string]bool
	// writable is the wire keys a caller of the entity's update route may set.
	writable map[string]bool
	// defaults is the wire keys the database or a create fills when left out.
	defaults map[string]bool
	// links is the entity each wire key's value names a row of, and optional
	// the ones a new row can do without.
	links    map[string]string
	optional map[string]bool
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
		r.describe()
		out = append(out, r)
	}
	return out, errors.Join(errs...)
}

// browserTables refuses a table the browser build cannot make. The build
// makes one for every entity the app manages, copied or not.
func browserTables(app *framework.App) error {
	var errs []error
	for _, e := range app.Registry.All() {
		if !e.Config.Unmanaged && strings.Contains(e.GetTable(), ".") {
			errs = append(errs, fmt.Errorf("localfirst: entity %q: its table %q names a schema, which the browser's one database file does not have; give it a table name without a dot", e.GetName(), e.GetTable()))
		}
	}
	return errors.Join(errs...)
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
	return cmp.Or(r.checkUnique(), r.checkLinks(names))
}

func (r *replicated) checkLinks(names []string) error {
	for _, f := range r.ent.GetFields() {
		if f.Many && f.To != "" && !slices.Contains(names, f.To) {
			return notSynced(f.Name, f.To)
		}
	}
	for _, rel := range r.ent.Config.Relations {
		if rel.Type == entity.RelManyToMany {
			return fmt.Errorf("its relation %q keeps its links in the table %q, which a sync does not carry; make %q an entity with a relation to each side and add it to Entities", rel.Name, rel.Through, rel.Through)
		}
		if rel.Type != entity.RelManyToOne || slices.Contains(names, rel.Entity) || slices.Contains(rel.ForeignKey, r.ent.Config.Scope.OwnerField) {
			continue
		}
		return notSynced(strings.Join(rel.ForeignKey, ", "), rel.Entity)
	}
	return nil
}

func notSynced(column, target string) error {
	return fmt.Errorf("%s points at %q, which is not synced, so a browser could not check it; add %q to Entities", column, target, target)
}

// checkUnique refuses a unique column in which every row of a browser would
// have the same value: a mask, or what stands for one the browser is not sent.
func (r *replicated) checkUnique() error {
	cfg := r.ent.Config
	for _, f := range r.ent.GetFields() {
		indexed := slices.ContainsFunc(cfg.Indices, func(i entity.Index) bool { return i.Unique && slices.Contains(i.Columns, f.Name) })
		if !f.Unique && !indexed {
			continue
		}
		if f.Mask != nil {
			return fmt.Errorf("%s is masked and unique, and a browser is sent the same mask for each row, so it could hold one row only; drop Mask or the unique index", f.Name)
		}
		filled := f.Name == cfg.Scope.OwnerField || cfg.Scope.MultiTenant && f.Name == cfg.TenantColumn()
		if f.Hidden && !filled && !entity.CanHoldNull(f, r.ent.KeyColumns()) {
			return fmt.Errorf("%s is hidden, required and unique, so a browser, which is not sent it, could hold one row only; drop Required", f.Name)
		}
	}
	return nil
}

func (r *replicated) describe() {
	r.writable, r.defaults, r.links, r.optional = r.writableKeys(), map[string]bool{}, map[string]string{}, map[string]bool{}
	r.kept = map[string]bool{}
	for _, f := range r.ent.GetFields() {
		r.kept[r.ch.WireKey(f.Name)] = !f.Hidden
		r.defaults[r.ch.WireKey(f.Name)] = f.Default != nil
		r.optional[r.ch.WireKey(f.Name)] = f.Default == nil && entity.CanHoldNull(f, r.ent.KeyColumns())
		if f.To != "" {
			r.links[r.ch.WireKey(f.Name)] = f.To
		}
	}
	for _, rel := range r.ent.Config.Relations {
		if rel.Type == entity.RelManyToOne && len(rel.ForeignKey) == 1 {
			r.links[r.ch.WireKey(rel.ForeignKey[0])] = rel.Entity
		}
	}
}

func (r *replicated) writableKeys() map[string]bool {
	cfg := r.ent.Config
	out := map[string]bool{}
	for _, f := range r.ent.GetFields() {
		switch {
		case f.AutoGenerate != schema.AutoNone, f.Hidden, f.ReadOnly && !r.stateField(f.Name),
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

func (r *replicated) stateWire() string {
	if r.ent.Config.States == nil {
		return ""
	}
	return r.ch.WireKey(r.ent.Config.States.Field)
}

func (r *replicated) keyWire() string { return r.ch.WireKey(r.ent.KeyColumns()[0]) }
