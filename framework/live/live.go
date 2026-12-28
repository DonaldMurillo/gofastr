// Package live keeps server-rendered regions, fields and values current on
// permission-checked channels; the guide is framework/docs/content/live-data.md.
package live

import (
	"context"
	"encoding/json"
	"fmt"

	// The browser modules that read what this package renders.
	corelive "github.com/DonaldMurillo/gofastr/core-ui/live"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/internal/livehub"
	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
	"github.com/DonaldMurillo/gofastr/internal/liveseam"
)

// NewFromHub wraps h in a Live handle for package framework's App.Live.
func NewFromHub(h *livehub.Hub) *Live { return &Live{h: h} }

// ErrConflict, returned from a mutation, answers 409 with the current record.
var ErrConflict error = livehub.ErrConflict

// Live is one App's live data registry; App.Live returns it.
type Live struct{ h *livehub.Hub }

// Params fill a channel pattern or a region's render; signed, not secret.
type Params map[string]string

// Audience names one allowed view of a channel.
type Audience string

// Deny is the audience that refuses the viewer.
const Deny Audience = ""

// Channel is a declared pattern and its admission policy on one App.
type Channel struct {
	h    *livehub.Hub
	spec *livehub.ChannelSpec
}

// Channel registers pattern with join, which admits the viewer or refuses.
func (l *Live) Channel(pattern string, join func(ctx context.Context, p Params) (Audience, error)) *Channel {
	corelive.EnsureRegistered()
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

// From bumps the channel when entity is written, filling params from by columns.
func (c *Channel) From(entity string, by ...string) *Channel {
	m := make(map[string]string, len(by))
	for _, col := range by {
		m[col] = col
	}
	c.h.AddSource(c.spec, entity, m)
	return c
}

// FromMap is From with a column-to-param map.
func (c *Channel) FromMap(entity string, columnToParam map[string]string) *Channel {
	c.h.AddSource(c.spec, entity, columnToParam)
	return c
}

// CheckEachChange reruns join for each member before every delivery batch.
func (c *Channel) CheckEachChange() *Channel {
	c.h.SetEachChange(c.spec)
	return c
}

// Values lets the channel carry a JSON value whose revision only rises.
func (c *Channel) Values(read func(ctx context.Context, p Params, a Audience) (rev uint64, obj map[string]any, err error)) *Channel {
	if read == nil {
		panic("live: channel " + c.spec.Pattern + ": Values needs a read function")
	}
	c.h.SetValues(c.spec, func(ctx context.Context, p map[string]string, a string) (uint64, map[string]any, error) {
		return read(ctx, p, Audience(a))
	})
	return c
}

// Notify bumps the channel at p for every admitted audience after the commit.
func (c *Channel) Notify(ctx context.Context, p Params) error {
	return c.h.Notify(ctx, c.spec, p)
}

// NotifyTo bumps the channel at p only for the listed audiences after the commit.
func (c *Channel) NotifyTo(ctx context.Context, p Params, to Audience, more ...Audience) error {
	list := make([]string, 0, 1+len(more))
	list = append(list, string(to))
	for _, a := range more {
		list = append(list, string(a))
	}
	return c.h.NotifyTo(ctx, c.spec, p, list)
}

// Send merges patch (RFC 7396) into the value at p, moving it from prev to rev.
func (c *Channel) Send(ctx context.Context, p Params, prev, rev uint64, patch map[string]any) error {
	return c.h.Send(ctx, c.spec, p, prev, rev, patch)
}

// Recheck reruns join on every replica for every member of the channel at p.
func (c *Channel) Recheck(ctx context.Context, p Params) error {
	return c.h.RecheckAddress(ctx, c.spec, p)
}

// Recheck reruns join on every replica for every stream of userID.
func (l *Live) Recheck(ctx context.Context, userID string) error {
	return l.h.RecheckUser(ctx, userID)
}

// RecheckOn calls Recheck for the user ids in column on every write to entity.
func (l *Live) RecheckOn(entity, column string) {
	l.h.RegisterRecheckOn(entity, column)
}

// Feed seeds dst from key of the channel value at p and returns its wiring element.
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
	if !liveseam.ClaimSlice(ctx, dst.Name(), seed.Addr) {
		panic(fmt.Sprintf("live: slice %s is fed from two channel addresses on one page", dst.Name()))
	}
	dst.Seed(ctx, v)
	return livehub.RenderFeed(seed, key, dst.Name()), nil
}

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

// Region is a named piece of a page that re-renders when its channels bump.
type Region struct {
	h    *livehub.Hub
	spec *livehub.RegionSpec
}

// Region registers region name, rendered by fn as the viewer, following channels.
func (l *Live) Region(name string, fn func(ctx context.Context, p Params) (render.HTML, error), channels ...*Channel) *Region {
	corelive.EnsureRegistered()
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

// ForRecord makes the region re-read only for bumps naming its record or none.
func (r *Region) ForRecord(entity, param string) *Region {
	r.h.SetForRecord(r.spec, entity, param)
	return r
}

// Render renders the region as the caller in the element the page syncs.
func (r *Region) Render(ctx context.Context, p Params) render.HTML {
	return r.h.RenderRegion(ctx, r.spec, p)
}

// Field is one column of an entity rendered the same way everywhere it appears.
type Field struct {
	h    *livehub.Hub
	spec *livehub.FieldSpec
}

// Field registers the rendering of entity's column.
func (l *Live) Field(entity, column string, fn func(ctx context.Context, row map[string]any) render.HTML) *Field {
	corelive.EnsureRegistered()
	spec := &livehub.FieldSpec{Entity: entity, Column: column, Render: fn}
	l.h.RegisterField(spec)
	return &Field{h: l.h, spec: spec}
}

// Render renders column of row bound to the record and its version.
func (f *Field) Render(ctx context.Context, row map[string]any) render.HTML {
	return f.h.RenderField(ctx, f.spec, row)
}

// Option returns a submit button's attributes that set the field of row to value.
func (f *Field) Option(ctx context.Context, row map[string]any, m *Mutation, value string) map[string]string {
	if m == nil {
		panic("live: Field.Option on " + f.spec.Entity + "." + f.spec.Column + " needs a mutation; register one with Field.Mutation")
	}
	if m.spec.Field != f.spec {
		panic("live: mutation " + m.spec.Name + " writes " + m.spec.Field.Entity + "." + m.spec.Field.Column + ", not " + f.spec.Entity + "." + f.spec.Column)
	}
	return f.h.OptionAttrs(ctx, f.spec, row, m.spec, value)
}

// Change is one write a mutation receives, as the client sent it.
type Change struct{ Entity, ID, Field, Value, Version string }

// Mutation is a named write of one field the page can post.
type Mutation struct{ spec *livehub.MutationSpec }

// Mutation registers mutation name, which writes this field in a transaction.
func (f *Field) Mutation(name string, fn func(ctx context.Context, c Change) error) *Mutation {
	spec := &livehub.MutationSpec{Name: name, Field: f.spec, Fn: func(ctx context.Context, c livehub.Change) error {
		return fn(ctx, Change(c))
	}}
	f.h.RegisterMutation(spec)
	return &Mutation{spec: spec}
}

// Changed tells live data about a write that bypassed the CRUD routes.
func (l *Live) Changed(ctx context.Context, entity, id string, values map[string]any) error {
	return l.h.Stage(ctx, entity, id, values)
}

// ErrNoCommitQueue is Changed's error in a transaction with no commit queue.
var ErrNoCommitQueue = livehub.ErrNoCommitQueue

// VersionColumn versions entity's records by an integer column every write raises.
func (l *Live) VersionColumn(entity, column string) {
	l.h.RegisterVersionColumn(entity, column)
}

// Version is the version Field.Render stamps on a row of entity.
func (l *Live) Version(entity string, row map[string]any) string {
	return l.h.Version(entity, row)
}
