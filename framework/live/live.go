// Package live keeps server-rendered regions and fields current. A write
// marks topics stale on the SSE bus; the page reads the fresh HTML back
// through one authorized sync as the viewer. No row data rides the bus.
//
// Each App has its own registry: get it with App.Live.
//
// Guide: framework/docs/content/live-data.md.
package live

import (
	"context"

	// The browser modules that read what this package renders.
	_ "github.com/DonaldMurillo/gofastr/core-ui/live"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/internal/livehub"
)

func init() {
	livehub.NewLive = func(h *livehub.Hub) any { return &Live{h: h} }
}

// ErrConflict, returned from a mutation, answers 409 with the record as
// the caller now reads it.
var ErrConflict = livehub.ErrConflict

// Live is one App's live data: the regions, fields and mutations it
// registered and the changes it publishes. App.Live returns it.
type Live struct{ h *livehub.Hub }

// Params are a region's render parameters. They travel signed in the
// page, so a client cannot change them, but it can send them again: a
// descriptor carries no issue time and verifies until the app secret
// rotates. Render must check, on every call, that the viewer may read
// what the params name.
type Params map[string]string

// Dep is what a region reads: an entity, optionally narrowed by column
// values from its Params or by the viewer's user id.
type Dep struct{ d livehub.DepSpec }

// On depends on entity. Each By column narrows the dependency to rows
// whose column equals the Params value of the same name. Rendering the
// region with Params that lack a By column panics, naming both.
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
type Region struct {
	h    *livehub.Hub
	spec *livehub.RegionSpec
}

// Region registers region name. fn runs as the viewer, on the first page
// load and on every sync after a dependency changes. A second region of
// the same name on this App panics.
func (l *Live) Region(name string, fn func(ctx context.Context, p Params) (render.HTML, error), deps ...Dep) *Region {
	spec := &livehub.RegionSpec{
		Name:   name,
		Render: func(ctx context.Context, p map[string]string) (render.HTML, error) { return fn(ctx, p) },
	}
	for _, d := range deps {
		spec.Deps = append(spec.Deps, d.d)
	}
	l.h.RegisterRegion(spec)
	return &Region{h: l.h, spec: spec}
}

// Render renders the region with p as the caller on ctx, wrapped in the
// element the client syncs.
func (r *Region) Render(ctx context.Context, p Params) render.HTML {
	return r.h.RenderRegion(ctx, r.spec, p)
}

// Field is one column of an entity rendered the same way everywhere it
// appears, so a sync can replace every copy of it.
type Field struct {
	h    *livehub.Hub
	spec *livehub.FieldSpec
}

// Field registers the rendering of entity's column. A second field for
// the same column on this App panics.
func (l *Live) Field(entity, column string, fn func(ctx context.Context, row map[string]any) render.HTML) *Field {
	spec := &livehub.FieldSpec{Entity: entity, Column: column, Render: fn}
	l.h.RegisterField(spec)
	return &Field{h: l.h, spec: spec}
}

// Render renders column of row bound to the record and its version.
func (f *Field) Render(ctx context.Context, row map[string]any) render.HTML {
	return f.h.RenderField(ctx, f.spec, row)
}

// Option returns the attributes of a submit button that sets the field of
// row to value through m. With script it is an optimistic write; without,
// a form post that lands back on the page. m must be one of this field's
// mutations; a nil m or another field's panics.
func (f *Field) Option(ctx context.Context, row map[string]any, m *Mutation, value string) map[string]string {
	if m == nil {
		panic("live: Field.Option on " + f.spec.Entity + "." + f.spec.Column + " needs a mutation; register one with Field.Mutation")
	}
	if m.spec.Field != f.spec {
		panic("live: mutation " + m.spec.Name + " writes " + m.spec.Field.Entity + "." + m.spec.Field.Column + ", not " + f.spec.Entity + "." + f.spec.Column)
	}
	return f.h.OptionAttrs(ctx, f.spec, row, m.spec, value)
}

// Change is one write a mutation receives. Entity and Field are the
// mutation's own field. ID, Value and Version are what the client sent:
// check that the caller may write record ID and that Value is one the
// field allows.
type Change struct{ Entity, ID, Field, Value, Version string }

// Mutation is a named write of one field the page can post.
type Mutation struct{ spec *livehub.MutationSpec }

// Mutation registers mutation name, which writes this field: a request
// naming another entity or column answers 400 before fn runs. fn runs in
// a transaction as the caller; it returns ErrConflict when c.Version is
// stale. A second mutation of the same name on this App panics.
func (f *Field) Mutation(name string, fn func(ctx context.Context, c Change) error) *Mutation {
	spec := &livehub.MutationSpec{Name: name, Field: f.spec, Fn: func(ctx context.Context, c livehub.Change) error {
		return fn(ctx, Change(c))
	}}
	f.h.RegisterMutation(spec)
	return &Mutation{spec: spec}
}

// Changed tells this App's live data about a write to entity's record id
// that did not go through the CRUD routes. Inside a transaction it waits
// for the outer commit on ctx's commit queue and is dropped on rollback,
// savepoint rollback included; outside one it goes out at once. In a
// transaction with no commit queue (db.WithTx alone) it stages nothing and
// returns ErrNoCommitQueue. values holds each By column the write
// touched, mapped to its value or to a slice of its old and new values. A
// By column missing from values refreshes every region that depends on
// that column.
func (l *Live) Changed(ctx context.Context, entity, id string, values map[string]any) error {
	return l.h.Stage(ctx, entity, id, values)
}

// ErrNoCommitQueue is what Changed returns inside a transaction that
// carries no commit queue.
var ErrNoCommitQueue = livehub.ErrNoCommitQueue

// VersionColumn versions entity's records by its integer column instead
// of updated_at, which a fast pair of writes can tie. Every write to the
// entity must raise the column, the CRUD routes' included, or its fields
// stop moving: the page takes only a newer version. A second, different
// column for one entity panics.
func (l *Live) VersionColumn(entity, column string) {
	l.h.RegisterVersionColumn(entity, column)
}

// Version is the version Field.Render stamps on a row of entity; a
// mutation compares it with Change.Version to detect a stale write. It is
// "w" and the VersionColumn's value when one is declared and holds a
// non-negative integer, else "v" and updated_at in Unix microseconds,
// else "h" and a hash of the row.
func (l *Live) Version(entity string, row map[string]any) string {
	return l.h.Version(entity, row)
}
