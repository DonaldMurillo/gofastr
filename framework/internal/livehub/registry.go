// Package livehub is the server half of framework/live: each App's
// registry of regions, fields and mutations, the per-connection topic
// index, change staging on the commit queue, and the sync and mutation
// endpoints. The public API lives in framework/live; the App owns one Hub.
package livehub

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core/render"
)

// ErrConflict is returned by a mutation whose version no longer matches.
var ErrConflict = errors.New("live: version conflict")

// DepSpec is one dependency of a region: every row of Entity, rows whose
// By columns equal the region's params of the same name, or rows whose
// Actor column is the viewer's user id.
type DepSpec struct {
	Entity string
	By     []string
	Actor  string
}

// RegionSpec is a registered region.
type RegionSpec struct {
	Name   string
	Deps   []DepSpec
	Render func(ctx context.Context, p map[string]string) (render.HTML, error)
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
	regions   map[string]*RegionSpec
	fields    map[string]*FieldSpec // "entity.column"
	mutations map[string]*MutationSpec
	by        map[string][]string // entity → By and Actor columns of every dep
	held      map[string]bool     // entities with a field, whose records a page may hold
	versions  map[string]string   // entity → the integer column its writes raise
}

func newRegistry() *registry {
	return &registry{
		regions:   map[string]*RegionSpec{},
		fields:    map[string]*FieldSpec{},
		mutations: map[string]*MutationSpec{},
		by:        map[string][]string{},
		held:      map[string]bool{},
		versions:  map[string]string{},
	}
}

// CheckName panics on a name a topic or URL cannot carry.
func CheckName(kind, name string) {
	if name == "" || strings.ContainsAny(name, "#:=./?& \t\r\n") {
		panic(fmt.Sprintf("live: %s name %q must be non-empty and hold none of # : = . / ? & or spaces", kind, name))
	}
}

// RegisterRegion adds r; a second region of the same name panics.
func (h *Hub) RegisterRegion(r *RegionSpec) {
	CheckName("region", r.Name)
	for _, d := range r.Deps {
		CheckName("entity", d.Entity)
		for _, c := range append(append([]string(nil), d.By...), d.Actor) {
			if c != "" {
				CheckName("column", c)
			}
		}
	}
	reg := h.reg
	reg.mu.Lock()
	if _, dup := reg.regions[r.Name]; dup {
		reg.mu.Unlock()
		panic("live: region " + r.Name + " registered twice")
	}
	for _, d := range r.Deps {
		for _, c := range append(append([]string(nil), d.By...), d.Actor) {
			if c != "" && !contains(reg.by[d.Entity], c) {
				reg.by[d.Entity] = append(reg.by[d.Entity], c)
			}
		}
	}
	reg.regions[r.Name] = r
	reg.mu.Unlock()
	h.activate()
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

// registered reports whether this hub declared any region or field.
func (h *Hub) registered() bool {
	h.reg.mu.RLock()
	defer h.reg.mu.RUnlock()
	return len(h.reg.regions) > 0 || len(h.reg.fields) > 0
}

// holdable reports whether a page may hold records of entity: some field
// renders one of its columns.
func (h *Hub) holdable(entity string) bool {
	h.reg.mu.RLock()
	defer h.reg.mu.RUnlock()
	return h.reg.held[entity]
}

// ByColumns names the columns of entity some region depends on by value.
func (h *Hub) ByColumns(entity string) []string {
	h.reg.mu.RLock()
	defer h.reg.mu.RUnlock()
	return append([]string(nil), h.reg.by[entity]...)
}

// maxIDLen bounds a held record id.
const maxIDLen = 256

// validID reports a record id a sync may register: non-empty, bounded,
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

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// NewLive wraps a hub in framework/live's handle; framework/live sets it
// when it loads, so the App can build the handle without live exporting a
// constructor.
var NewLive func(*Hub) any
