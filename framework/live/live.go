// Package live keeps server-rendered regions and fields current. A write
// marks topics stale on the SSE bus; the page reads the fresh HTML back
// through one authorized sync as the viewer. No row data rides the bus.
//
// Guide: framework/docs/content/live-data.md.
package live

import (
	"context"
	"time"

	// The browser modules that read what this package renders.
	_ "github.com/DonaldMurillo/gofastr/core-ui/live"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/internal/livehub"
)

// ErrConflict, returned from a mutation, answers 409 with the record as
// the caller now reads it.
var ErrConflict = livehub.ErrConflict

// Params are a region's render parameters. They travel signed in the
// page, so a client cannot change them.
type Params map[string]string

// Dep is what a region reads: an entity, optionally narrowed by column
// values from its Params or by the viewer's user id.
type Dep struct{ d livehub.DepSpec }

// On depends on entity. Each By column narrows the dependency to rows
// whose column equals the Params value of the same name; a column absent
// from Params falls back to the whole entity.
func On(entity string, by ...string) Dep {
	return Dep{livehub.DepSpec{Entity: entity, By: append([]string(nil), by...)}}
}

// OnActor depends on the rows of entity whose column is the viewer's user
// id.
func OnActor(entity, column string) Dep {
	return Dep{livehub.DepSpec{Entity: entity, Actor: column}}
}

// Region is a named piece of a page that re-renders when what it depends
// on changes.
type Region struct{ spec *livehub.RegionSpec }

// NewRegion registers region name. fn runs as the viewer, on the first
// page load and on every sync after a dependency changes. A second region
// of the same name panics.
func NewRegion(name string, fn func(ctx context.Context, p Params) (render.HTML, error), deps ...Dep) *Region {
	spec := &livehub.RegionSpec{
		Name:   name,
		Render: func(ctx context.Context, p map[string]string) (render.HTML, error) { return fn(ctx, p) },
	}
	for _, d := range deps {
		spec.Deps = append(spec.Deps, d.d)
	}
	livehub.RegisterRegion(spec)
	return &Region{spec: spec}
}

// Render renders the region with p as the caller on ctx, wrapped in the
// element the client syncs.
func (r *Region) Render(ctx context.Context, p Params) render.HTML {
	return livehub.RenderRegion(ctx, r.spec, p)
}

// Field is one column of an entity rendered the same way everywhere it
// appears, so a sync can replace every copy of it.
type Field struct{ spec *livehub.FieldSpec }

// NewField registers the rendering of entity's column. A second field for
// the same column panics.
func NewField(entity, column string, fn func(ctx context.Context, row map[string]any) render.HTML) *Field {
	spec := &livehub.FieldSpec{Entity: entity, Column: column, Render: fn}
	livehub.RegisterField(spec)
	return &Field{spec: spec}
}

// Render renders column of row bound to the record and its version.
func (f *Field) Render(ctx context.Context, row map[string]any) render.HTML {
	return livehub.RenderField(ctx, f.spec, row)
}

// Option returns the attributes of a submit button that sets the field of
// row to value through m. With script it is an optimistic write; without,
// a form post that lands back on the page.
func (f *Field) Option(ctx context.Context, row map[string]any, m *Mutation, value string) map[string]string {
	return livehub.OptionAttrs(ctx, f.spec, row, m.spec, value)
}

// Change is one write a mutation receives: the record, the field, the new
// value, the version the client saw and its idempotency key.
type Change struct{ ID, Field, Value, Version, Key string }

// Mutation is a named write the page can post.
type Mutation struct{ spec *livehub.MutationSpec }

// NewMutation registers mutation name. fn runs in a transaction as the
// caller; it returns ErrConflict when c.Version is stale. A second
// mutation of the same name panics.
func NewMutation(name string, fn func(ctx context.Context, c Change) error) *Mutation {
	spec := &livehub.MutationSpec{Name: name, Fn: func(ctx context.Context, c livehub.Change) error {
		return fn(ctx, Change(c))
	}}
	livehub.RegisterMutation(spec)
	return &Mutation{spec: spec}
}

// Changed stages a write to entity's record id on ctx's transaction. It
// goes out after the outer commit and is dropped on rollback, savepoint
// rollback included; outside a transaction it goes out at once. values
// holds each By column the write touched, mapped to its value or to a
// slice of its old and new values. A By column missing from values
// refreshes every region that depends on that column.
func Changed(ctx context.Context, entity, id string, values map[string]any) {
	livehub.Changed(ctx, entity, id, values)
}

// Version is the version Field.Render stamps on row; a mutation compares
// it with Change.Version to detect a stale write.
func Version(row map[string]any) string { return livehub.Version(row) }

// Flush sends the changes ctx's transaction staged without waiting out
// the flush window, or, outside a transaction, every waiting frame.
func Flush(ctx context.Context) { livehub.Flush(ctx) }

// Option configures live data on an App; see framework.WithLive.
type Option func(*livehub.Hub)

// Window bounds the adaptive flush window: frames go out at once after a
// quiet spell, then batch over a window that grows from min to max under
// load. The defaults are 100 ms and 400 ms.
func Window(min, max time.Duration) Option {
	return func(h *livehub.Hub) { h.SetWindow(min, max) }
}
