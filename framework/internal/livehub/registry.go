// Package livehub is the server half of framework/live: the registries of
// regions, fields and mutations, the per-connection topic index, change
// staging on the commit queue, and the sync and mutation endpoints. The
// public API lives in framework/live; the App wires a Hub per app.
package livehub

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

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

// Change is one mutation request.
type Change struct{ ID, Field, Value, Version, Key string }

// MutationSpec is a registered mutation.
type MutationSpec struct {
	Name string
	Fn   func(ctx context.Context, c Change) error
}

type registry struct {
	mu        sync.RWMutex
	regions   map[string]*RegionSpec
	fields    map[string]*FieldSpec // "entity.column"
	mutations map[string]*MutationSpec
	by        map[string][]string // entity → By and Actor columns of every dep
}

var reg = &registry{
	regions:   map[string]*RegionSpec{},
	fields:    map[string]*FieldSpec{},
	mutations: map[string]*MutationSpec{},
	by:        map[string][]string{},
}

// CheckName panics on a name a topic or URL cannot carry.
func CheckName(kind, name string) {
	if name == "" || strings.ContainsAny(name, "#:=./?& \t\r\n") {
		panic(fmt.Sprintf("live: %s name %q must be non-empty and hold none of # : = . / ? & or spaces", kind, name))
	}
}

// RegisterRegion adds r; a second region of the same name panics.
func RegisterRegion(r *RegionSpec) {
	CheckName("region", r.Name)
	reg.mu.Lock()
	defer reg.mu.Unlock()
	if _, dup := reg.regions[r.Name]; dup {
		panic("live: region " + r.Name + " registered twice")
	}
	for _, d := range r.Deps {
		CheckName("entity", d.Entity)
		cols := append(append([]string(nil), d.By...), d.Actor)
		for _, c := range cols {
			if c == "" {
				continue
			}
			CheckName("column", c)
			if !contains(reg.by[d.Entity], c) {
				reg.by[d.Entity] = append(reg.by[d.Entity], c)
			}
		}
	}
	reg.regions[r.Name] = r
}

// RegisterField adds f; a second field for one column panics.
func RegisterField(f *FieldSpec) {
	CheckName("entity", f.Entity)
	CheckName("column", f.Column)
	key := f.Entity + "." + f.Column
	reg.mu.Lock()
	defer reg.mu.Unlock()
	if _, dup := reg.fields[key]; dup {
		panic("live: field " + key + " registered twice")
	}
	reg.fields[key] = f
}

// RegisterMutation adds m; a second mutation of the same name panics.
func RegisterMutation(m *MutationSpec) {
	CheckName("mutation", m.Name)
	reg.mu.Lock()
	defer reg.mu.Unlock()
	if _, dup := reg.mutations[m.Name]; dup {
		panic("live: mutation " + m.Name + " registered twice")
	}
	reg.mutations[m.Name] = m
}

func region(name string) *RegionSpec {
	reg.mu.RLock()
	defer reg.mu.RUnlock()
	return reg.regions[name]
}

func field(entity, column string) *FieldSpec {
	reg.mu.RLock()
	defer reg.mu.RUnlock()
	return reg.fields[entity+"."+column]
}

// fieldsByColumn returns the fields of every entity with column.
func fieldsByColumn(column string) []*FieldSpec {
	reg.mu.RLock()
	defer reg.mu.RUnlock()
	var out []*FieldSpec
	for _, f := range reg.fields {
		if f.Column == column {
			out = append(out, f)
		}
	}
	return out
}

func mutation(name string) *MutationSpec {
	reg.mu.RLock()
	defer reg.mu.RUnlock()
	return reg.mutations[name]
}

// registered reports whether the process declared any region or field;
// with none, a write has nothing to mark.
func registered() bool {
	reg.mu.RLock()
	defer reg.mu.RUnlock()
	return len(reg.regions) > 0 || len(reg.fields) > 0
}

// ByColumns names the columns of entity some region depends on by value.
func ByColumns(entity string) []string {
	reg.mu.RLock()
	defer reg.mu.RUnlock()
	return append([]string(nil), reg.by[entity]...)
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
