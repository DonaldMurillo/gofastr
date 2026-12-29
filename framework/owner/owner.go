// Package owner resolves the current row owner for CRUD.
package owner

import (
	"context"
	"log/slog"
	"strings"
	"sync/atomic"
)

// Extractor reads a stable owner ID from the verified principal on ctx, or returns false.
type Extractor func(ctx context.Context) (id any, ok bool)

type crossOwnerKey struct{}

// AllowCrossOwner lifts owner scoping for in-process CrudHandler calls; set it only from server-side Go you have gated, never from client input.
func AllowCrossOwner(ctx context.Context) context.Context {
	return context.WithValue(ctx, crossOwnerKey{}, true)
}

// IsCrossOwner reports whether ctx was marked by AllowCrossOwner.
func IsCrossOwner(ctx context.Context) bool {
	v, _ := ctx.Value(crossOwnerKey{}).(bool)
	return v
}

var extractor atomic.Pointer[Extractor]

// SetExtractor installs the process-wide extractor (nil clears), warning when it replaces one; call it only at init.
func SetExtractor(fn Extractor) {
	prev := extractor.Load()
	if fn == nil {
		extractor.Store(nil)
		return
	}
	extractor.Store(&fn)
	if prev != nil {
		slog.Default().Warn("framework/owner: SetExtractor replaced an existing extractor: likely an import-order accident between two batteries that both register one. The last-call-wins extractor is the one currently active.",
			"component", "framework/owner")
	}
}

// GetExtractor returns the process-wide extractor, or nil.
func GetExtractor() Extractor {
	p := extractor.Load()
	if p == nil {
		return nil
	}
	return *p
}

type extractorKey struct{}

// WithExtractor overrides the process default on ctx and its descendants, even for nil or refusal.
func WithExtractor(ctx context.Context, fn Extractor) context.Context {
	return context.WithValue(ctx, extractorKey{}, fn)
}

// Get returns the current owner ID, or (nil, false) when no owner is available.
func Get(ctx context.Context) (any, bool) {
	if ctx == nil {
		return nil, false
	}
	fn, local := ctx.Value(extractorKey{}).(Extractor)
	if !local {
		fn = GetExtractor()
	}
	if fn == nil {
		return nil, false
	}
	id, ok := fn(ctx)
	if !ok || id == nil {
		return nil, false
	}
	if s, isStr := id.(string); isStr && strings.TrimSpace(s) == "" {
		return nil, false
	}
	return id, true
}
