// Package live keeps server-rendered regions, fields and small values
// current on permission-checked channels. A page joins the channels its
// content follows on the one SSE stream; a write bumps the channels it
// feeds, and the page reads the fresh HTML back through one stateless
// sync as the viewer. The channel's join function is the one gate.
//
// Each App has its own registry: get it with App.Live.
//
// Guide: framework/docs/content/live-data.md.
package live

import (
	"context"
	"encoding/json"
	"fmt"

	// The browser modules that read what this package renders.
	_ "github.com/DonaldMurillo/gofastr/core-ui/live"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/internal/livehub"
	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
)

func init() {
	livehub.NewLive = func(h *livehub.Hub) any { return &Live{h: h} }
}

// ErrConflict, returned from a mutation, answers 409 with the record as
// the caller now reads it.
var ErrConflict = livehub.ErrConflict

// Live is one App's live data: the channels, regions, fields and
// mutations it registered and the changes it publishes. App.Live returns
// it.
type Live struct{ h *livehub.Hub }

// Params are a region's render parameters, or the parameters that fill a
// channel pattern. A region's travel signed in the page, so a client
// cannot change them, but it can send them again: a descriptor carries no
// issue time and verifies until the app secret rotates. The joins of the
// channels the region follows run before every render, the first one in
// the page and every sync; the region's fn must still check what the
// params name that no channel covers.
type Params map[string]string

// Audience names one allowed view of a channel. Deny refuses.
type Audience string

// Deny is the audience that refuses the viewer.
const Deny Audience = ""

// Channel is a declared pattern and its admission policy on one App.
type Channel struct {
	h    *livehub.Hub
	spec *livehub.ChannelSpec
}

// Channel registers pattern ("project/{project_id}") with join, which
// runs as the viewer and returns the audience the viewer gets. Deny, or
// any non-nil error, refuses. join runs when a page joins, on every
// recheck, and before every region render (the first one in the page
// included), Feed or value read. Each stream's recheck runs join on that
// stream's own request context and shares no answer with another stream,
// so join may depend on the request's session (a token's scopes, a
// step-up), not only on the user id. Invalid, duplicate or overlapping
// patterns panic.
func (l *Live) Channel(pattern string, join func(ctx context.Context, p Params) (Audience, error)) *Channel {
	if join == nil {
		panic("live: channel " + pattern + " needs a join function")
	}
	spec := &livehub.ChannelSpec{Pattern: pattern, Join: func(ctx context.Context, p map[string]string) (string, error) {
		a, err := join(ctx, p)
		return string(a), err
	}}
	l.h.RegisterChannel(spec)
	return &Channel{h: l.h, spec: spec}
}

// From bumps the channel when entity is written; each by column fills
// the pattern parameter of the same name from the write's old and new
// values. No by columns: every write to entity bumps every address of
// the channel a page joined.
func (c *Channel) From(entity string, by ...string) *Channel {
	m := make(map[string]string, len(by))
	for _, col := range by {
		m[col] = col
	}
	c.h.AddSource(c.spec, entity, m)
	return c
}

// FromMap is From for columns whose parameter has another name: column
// to parameter.
func (c *Channel) FromMap(entity string, columnToParam map[string]string) *Channel {
	c.h.AddSource(c.spec, entity, columnToParam)
	return c
}

// CheckEachChange reruns join for each member before every delivery
// batch, so a revoked viewer gets no bump between rechecks.
func (c *Channel) CheckEachChange() *Channel {
	c.h.SetEachChange(c.spec)
	return c
}

// Values lets the channel carry a value. read returns the current
// revision and the complete object audience a may see; it serves first
// paint (Feed) and recovery (sync). The revision must keep rising, across
// a deletion and recreation of the value too: the page drops a snapshot
// older than the one it holds. A nil read panics.
func (c *Channel) Values(read func(ctx context.Context, p Params, a Audience) (rev uint64, obj map[string]any, err error)) *Channel {
	if read == nil {
		panic("live: channel " + c.spec.Pattern + ": Values needs a read function")
	}
	c.h.SetValues(c.spec, func(ctx context.Context, p map[string]string, a string) (uint64, map[string]any, error) {
		return read(ctx, p, Audience(a))
	})
	return c
}

// Notify bumps the channel at p for every admitted audience. Staged like
// Changed.
func (c *Channel) Notify(ctx context.Context, p Params) error {
	return c.h.Notify(ctx, c.spec, p)
}

// NotifyTo bumps the channel at p only for the listed audiences, in the
// stream and in the writer's receipt. Deny is refused. Staged like
// Changed.
func (c *Channel) NotifyTo(ctx context.Context, p Params, to Audience, more ...Audience) error {
	list := make([]string, 0, 1+len(more))
	list = append(list, string(to))
	for _, a := range more {
		list = append(list, string(a))
	}
	return c.h.NotifyTo(ctx, c.spec, p, list)
}

// Send moves the value at p from revision prev to rev by merging patch
// (RFC 7396: null deletes), for every admitted audience: the patch must
// be safe for all of them, and it transits the fanout. The page applies
// it only when prev is the revision it holds, and otherwise reads the
// value again. Needs Values. Staged like Changed.
func (c *Channel) Send(ctx context.Context, p Params, prev, rev uint64, patch map[string]any) error {
	return c.h.Send(ctx, c.spec, p, prev, rev, patch)
}

// Recheck reruns join, on every replica, for every member of the
// channel at p. Staged like Changed.
func (c *Channel) Recheck(ctx context.Context, p Params) error {
	return c.h.RecheckAddress(ctx, c.spec, p)
}

// Recheck reruns join, on every replica, for every channel userID's
// streams hold, drops what is now denied, and makes their pages re-read
// and retry denied channels. Staged like Changed.
func (l *Live) Recheck(ctx context.Context, userID string) error {
	return l.h.RecheckUser(ctx, userID)
}

// RecheckOn calls Recheck for the old and new user ids in column
// whenever entity is written; a write whose old value is unknown
// rechecks every stream of the tenant.
func (l *Live) RecheckOn(entity, column string) {
	l.h.RegisterRecheckOn(entity, column)
}

// Feed fills store slice dst from key of the channel value at p (key ""
// is the channel's bump counter) and returns the inert wiring element.
// Show dst with its own Bind, BindAttr or Computed. It runs the
// channel's join as the viewer: a refusal returns an error and no
// element. A key the value lacks, or holds as null, seeds dst's zero
// value; a key on a channel with no Values, or a value that does not
// decode into T, returns an error and seeds nothing. One address per
// slice per page; a second one panics.
func Feed[T any](ctx context.Context, c *Channel, p Params, key string, dst *store.Slice[T]) (render.HTML, error) {
	checkFeedCounter(c, key, dst)
	if key != "" && !c.spec.HasValues() {
		return "", fmt.Errorf("live: Feed of %s with key %q: the channel has no Values", c.spec.Pattern, key)
	}
	seed, err := c.h.ReadFeed(ctx, c.spec, p)
	if err != nil {
		return "", err
	}
	v, err := feedValue[T](key, seed.Obj)
	if err != nil {
		return "", fmt.Errorf("live: Feed of %s key %q into slice %s: %w", seed.Addr, key, dst.Name(), err)
	}
	if !store.Claim(ctx, dst.Name(), seed.Addr) {
		panic(fmt.Sprintf("live: slice %s is fed from two channel addresses on one page", dst.Name()))
	}
	dst.Seed(ctx, v)
	return livehub.RenderFeed(seed, key, dst.Name()), nil
}

// checkFeedCounter panics when key "" feeds the bump counter into a slice
// that is neither int nor float64.
func checkFeedCounter[T any](c *Channel, key string, dst *store.Slice[T]) {
	if key != "" {
		return
	}
	var zero T
	if _, ok := any(zero).(int); ok {
		return
	}
	if _, ok := any(zero).(float64); ok {
		return
	}
	panic(fmt.Sprintf("live: Feed of %s with key \"\" fills the bump counter; slice %s must be int or float64", c.spec.Pattern, dst.Name()))
}

// feedValue is key of the channel object obj decoded as a T: the zero T
// when key is "", obj is nil or the object lacks key, an error when the
// key's value does not decode into T.
func feedValue[T any](key string, obj json.RawMessage) (T, error) {
	var v T
	if key == "" || obj == nil {
		return v, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(obj, &fields); err != nil {
		return v, err
	}
	if raw, ok := fields[key]; ok {
		if err := jsonexact.Unmarshal(raw, &v); err != nil {
			var zero T
			return zero, err
		}
	}
	return v, nil
}

// Region is a named piece of a page that re-renders when a channel it
// follows is bumped.
type Region struct {
	h    *livehub.Hub
	spec *livehub.RegionSpec
}

// Region registers region name, which follows each channel at the
// address its Params fill in. fn runs as the viewer, on the first page
// load and on every sync after a bump, and only once the join of every
// channel it follows admitted the viewer. Rendering with Params missing a
// pattern param panics. A second region of the same name on this App
// panics.
func (l *Live) Region(name string, fn func(ctx context.Context, p Params) (render.HTML, error), channels ...*Channel) *Region {
	spec := &livehub.RegionSpec{
		Name:   name,
		Render: func(ctx context.Context, p map[string]string) (render.HTML, error) { return fn(ctx, p) },
	}
	for _, c := range channels {
		if c == nil || c.h != l.h {
			panic("live: region " + name + " follows a channel another App registered")
		}
		spec.Channels = append(spec.Channels, c.spec)
	}
	l.h.RegisterRegion(spec)
	return &Region{h: l.h, spec: spec}
}

// ForRecord marks the region as showing one record of entity, whose key
// is its Params[param]: it re-reads only on bumps naming that record, or
// bumps naming no record.
func (r *Region) ForRecord(entity, param string) *Region {
	r.h.SetForRecord(r.spec, entity, param)
	return r
}

// Render renders the region with p as the caller on ctx, wrapped in the
// element the client syncs. It runs the join of every channel the region
// follows first, once per address per request; a refusal, like a failed
// render, gives an empty element with no descriptor, and fn never runs.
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
// returns ErrNoCommitQueue. values holds each From and RecheckOn column
// the write touched, mapped to its value or to a slice of its old and new
// values. A column missing from values is unknown: the write bumps every
// joined address its channel could name, with no record tag.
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
