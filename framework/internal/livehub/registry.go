// Package livehub is the server half of framework/live: each App's
// registry of channels, regions, fields and mutations, the channel
// memberships of the streams this replica holds, change staging on the
// commit queue, delivery to the streams' mailboxes, and the sync and
// mutation endpoints. The public API lives in framework/live; the App
// owns one Hub.
package livehub

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core/render"
)

// ErrConflict is returned by a mutation whose version no longer matches.
var ErrConflict = errors.New("live: version conflict")

// ChannelSpec is a registered channel: a pattern, the join that admits a
// viewer and names its audience, the writes that bump it and the value
// it may carry.
type ChannelSpec struct {
	Pattern string
	// Join runs as the viewer and returns the audience it gets, "" to
	// refuse.
	Join func(ctx context.Context, p map[string]string) (string, error)

	segs    []seg
	params  []string
	sources map[string][]map[string]string // entity → each From's column → param
	each    bool                           // CheckEachChange
	values  func(ctx context.Context, p map[string]string, audience string) (uint64, map[string]any, error)
}

// RegionSpec is a registered region.
type RegionSpec struct {
	Name     string
	Channels []*ChannelSpec
	Render   func(ctx context.Context, p map[string]string) (render.HTML, error)

	// recEntity and recParam are ForRecord's: the region shows the
	// record of recEntity whose key is its Params[recParam].
	recEntity, recParam string
}

// FieldSpec is a registered field: one column of one entity.
type FieldSpec struct {
	Entity, Column string
	Render         func(ctx context.Context, row map[string]any) render.HTML
}

// Change is one mutation request: the field's entity and column, and the
// record, value and version the client sent.
type Change struct{ Entity, ID, Field, Value, Version string }

// MutationSpec is a registered mutation: it writes Field and nothing
// else.
type MutationSpec struct {
	Name  string
	Field *FieldSpec
	Fn    func(ctx context.Context, c Change) error
}

type registry struct {
	mu        sync.RWMutex
	channels  []*ChannelSpec
	regions   map[string]*RegionSpec
	fields    map[string]*FieldSpec // "entity.column"
	mutations map[string]*MutationSpec
	by        map[string][]string // entity → columns a change of it reports
	recheck   map[string][]string // entity → RecheckOn columns
	held      map[string]bool     // entities with a field, whose records a page may hold
	versions  map[string]string   // entity → the integer column its writes raise
}

func newRegistry() *registry {
	return &registry{
		regions:   map[string]*RegionSpec{},
		fields:    map[string]*FieldSpec{},
		mutations: map[string]*MutationSpec{},
		by:        map[string][]string{},
		recheck:   map[string][]string{},
		held:      map[string]bool{},
		versions:  map[string]string{},
	}
}

// CheckName panics on a name a URL or wire key cannot carry.
func CheckName(kind, name string) {
	if name == "" || strings.ContainsAny(name, "#:=./?& \t\r\n") {
		panic(fmt.Sprintf("live: %s name %q must be non-empty and hold none of # : = . / ? & or spaces", kind, name))
	}
}

// RegisterChannel adds c. An invalid pattern, or one some address of an
// already registered pattern also matches, panics.
func (h *Hub) RegisterChannel(c *ChannelSpec) {
	segs, err := parsePattern(c.Pattern)
	if err != nil {
		panic(err.Error())
	}
	if c.Join == nil {
		panic("live: channel " + c.Pattern + " needs a join function")
	}
	c.segs, c.params, c.sources = segs, patternParams(segs), map[string][]map[string]string{}
	reg := h.reg
	reg.mu.Lock()
	for _, o := range reg.channels {
		if overlaps(o.segs, segs) {
			reg.mu.Unlock()
			panic("live: channel " + c.Pattern + " overlaps channel " + o.Pattern + ": some address would match both")
		}
	}
	reg.channels = append(reg.channels, c)
	reg.mu.Unlock()
	h.activate()
}

// AddSource makes writes to entity bump c, each column of colToParam
// filling the parameter it maps to. A parameter the pattern lacks panics.
func (h *Hub) AddSource(c *ChannelSpec, entity string, colToParam map[string]string) {
	CheckName("entity", entity)
	for col, p := range colToParam {
		CheckName("column", col)
		if !slices.Contains(c.params, p) {
			panic(fmt.Sprintf("live: channel %s has no param %q for column %s.%s", c.Pattern, p, entity, col))
		}
	}
	reg := h.reg
	reg.mu.Lock()
	defer reg.mu.Unlock()
	c.sources[entity] = append(c.sources[entity], maps.Clone(colToParam))
	for _, col := range slices.Sorted(maps.Keys(colToParam)) {
		if !slices.Contains(reg.by[entity], col) {
			reg.by[entity] = append(reg.by[entity], col)
		}
	}
}

// SetEachChange makes c's join run for each member before each delivery.
func (h *Hub) SetEachChange(c *ChannelSpec) {
	h.reg.mu.Lock()
	c.each = true
	h.reg.mu.Unlock()
}

// SetValues lets c carry a value read by read.
func (h *Hub) SetValues(c *ChannelSpec, read func(ctx context.Context, p map[string]string, audience string) (uint64, map[string]any, error)) {
	if read == nil {
		panic("live: channel " + c.Pattern + ": Values needs a read function")
	}
	h.reg.mu.Lock()
	c.values = read
	h.reg.mu.Unlock()
}

// RegisterRecheckOn makes every write to entity recheck the users named
// by column's old and new values.
func (h *Hub) RegisterRecheckOn(entity, column string) {
	CheckName("entity", entity)
	CheckName("column", column)
	reg := h.reg
	reg.mu.Lock()
	if !slices.Contains(reg.recheck[entity], column) {
		reg.recheck[entity] = append(reg.recheck[entity], column)
	}
	if !slices.Contains(reg.by[entity], column) {
		reg.by[entity] = append(reg.by[entity], column)
	}
	reg.mu.Unlock()
	h.activate()
}

// RegisterRegion adds r; a second region of the same name panics.
func (h *Hub) RegisterRegion(r *RegionSpec) {
	CheckName("region", r.Name)
	for _, c := range r.Channels {
		if c == nil || c.segs == nil {
			panic("live: region " + r.Name + " follows a channel this App did not register")
		}
	}
	reg := h.reg
	reg.mu.Lock()
	if _, dup := reg.regions[r.Name]; dup {
		reg.mu.Unlock()
		panic("live: region " + r.Name + " registered twice")
	}
	reg.regions[r.Name] = r
	reg.mu.Unlock()
	h.activate()
}

// SetForRecord marks r as showing the record of entity whose key is its
// Params[param].
func (h *Hub) SetForRecord(r *RegionSpec, entity, param string) {
	CheckName("entity", entity)
	CheckName("param", param)
	h.reg.mu.Lock()
	r.recEntity, r.recParam = entity, param
	h.reg.mu.Unlock()
}

// RegisterField adds f; a second field for one column panics.
func (h *Hub) RegisterField(f *FieldSpec) {
	CheckName("entity", f.Entity)
	CheckName("column", f.Column)
	key := f.Entity + "." + f.Column
	reg := h.reg
	reg.mu.Lock()
	if _, dup := reg.fields[key]; dup {
		reg.mu.Unlock()
		panic("live: field " + key + " registered twice")
	}
	reg.fields[key] = f
	reg.held[f.Entity] = true
	reg.mu.Unlock()
	h.activate()
}

// RegisterMutation adds m; a second mutation of the same name panics.
func (h *Hub) RegisterMutation(m *MutationSpec) {
	CheckName("mutation", m.Name)
	if m.Field == nil || h.field(m.Field.Entity, m.Field.Column) != m.Field {
		panic("live: mutation " + m.Name + " needs a field this App registered")
	}
	reg := h.reg
	reg.mu.Lock()
	if _, dup := reg.mutations[m.Name]; dup {
		reg.mu.Unlock()
		panic("live: mutation " + m.Name + " registered twice")
	}
	reg.mutations[m.Name] = m
	reg.mu.Unlock()
	h.activate()
}

// RegisterVersionColumn versions entity's records by its integer column.
// Declaring a second, different column for one entity panics.
func (h *Hub) RegisterVersionColumn(entity, column string) {
	CheckName("entity", entity)
	CheckName("column", column)
	reg := h.reg
	reg.mu.Lock()
	defer reg.mu.Unlock()
	if old, dup := reg.versions[entity]; dup && old != column {
		panic("live: entity " + entity + " already versions by " + old + ", not " + column)
	}
	reg.versions[entity] = column
}

func (h *Hub) versionColumn(entity string) string {
	h.reg.mu.RLock()
	defer h.reg.mu.RUnlock()
	return h.reg.versions[entity]
}

// activate runs Env.Activate once, on the first registration.
func (h *Hub) activate() {
	h.activateOnce.Do(func() {
		if h.env.Activate != nil {
			h.env.Activate()
		}
	})
}

func (h *Hub) region(name string) *RegionSpec {
	h.reg.mu.RLock()
	defer h.reg.mu.RUnlock()
	return h.reg.regions[name]
}

func (h *Hub) field(entity, column string) *FieldSpec {
	h.reg.mu.RLock()
	defer h.reg.mu.RUnlock()
	return h.reg.fields[entity+"."+column]
}

func (h *Hub) mutation(name string) *MutationSpec {
	h.reg.mu.RLock()
	defer h.reg.mu.RUnlock()
	return h.reg.mutations[name]
}

// registered reports whether this hub declared any channel, region or
// field: only then does a write cost a publish.
func (h *Hub) registered() bool {
	h.reg.mu.RLock()
	defer h.reg.mu.RUnlock()
	return len(h.reg.channels) > 0 || len(h.reg.regions) > 0 || len(h.reg.fields) > 0
}

// holdable reports whether a page may hold records of entity: some field
// renders one of its columns.
func (h *Hub) holdable(entity string) bool {
	h.reg.mu.RLock()
	defer h.reg.mu.RUnlock()
	return h.reg.held[entity]
}

// ByColumns names the columns of entity whose values a change reports:
// every From column of a channel and every RecheckOn column.
func (h *Hub) ByColumns(entity string) []string {
	h.reg.mu.RLock()
	defer h.reg.mu.RUnlock()
	return append([]string(nil), h.reg.by[entity]...)
}

func (h *Hub) recheckColumns(entity string) []string {
	h.reg.mu.RLock()
	defer h.reg.mu.RUnlock()
	return h.reg.recheck[entity]
}

// channelFor is the channel whose pattern addr matches, with its params.
func (h *Hub) channelFor(addr string) (*ChannelSpec, map[string]string, bool) {
	if addr == "" || len(addr) > MaxAddr || !utf8.ValidString(addr) {
		return nil, nil, false
	}
	h.reg.mu.RLock()
	defer h.reg.mu.RUnlock()
	for _, c := range h.reg.channels {
		if p, ok := c.match(addr); ok {
			return c, p, true
		}
	}
	return nil, nil, false
}

// sourcesOf lists every channel that writes to entity bump, with each
// From's column → param map.
func (h *Hub) sourcesOf(entity string) []channelSource {
	h.reg.mu.RLock()
	defer h.reg.mu.RUnlock()
	var out []channelSource
	for _, c := range h.reg.channels {
		for _, m := range c.sources[entity] {
			out = append(out, channelSource{c, m})
		}
	}
	return out
}

// sourcesOn is each From of ch that names entity, as column → param.
func (h *Hub) sourcesOn(ch *ChannelSpec, entity string) []map[string]string {
	h.reg.mu.RLock()
	defer h.reg.mu.RUnlock()
	return ch.sources[entity]
}

type channelSource struct {
	ch   *ChannelSpec
	cols map[string]string
}

// maxIDLen bounds a held record id.
const maxIDLen = 256

// validID reports a record id a sync may hold: non-empty, bounded,
// UTF-8, no control characters.
func validID(id string) bool {
	if id == "" || len(id) > maxIDLen || !utf8.ValidString(id) {
		return false
	}
	for _, r := range id {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func contains(list []string, s string) bool { return slices.Contains(list, s) }

// NewLive wraps a hub in framework/live's handle; framework/live sets it
// when it loads, so the App can build the handle without live exporting a
// constructor.
var NewLive func(*Hub) any
