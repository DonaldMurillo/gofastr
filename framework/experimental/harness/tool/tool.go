// Package tool defines the Tool interface, Registry, and Middleware chain.
package tool

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
)

// MaxSpawnDepth is the sub-agent depth at which the Agent tool refuses to spawn another sub-agent.
const MaxSpawnDepth = 2

// ErrToolUnknown is wrapped by the error Lookup returns for an unregistered tool.
var ErrToolUnknown = errors.New("tool: unknown")

type (
	sessionCtxKey    struct{}
	registryCtxKey   struct{}
	spawnDepthCtxKey struct{}
	spawnerCtxKey    struct{}
	// Spawner runs a sub-agent with a fresh history in the current session and returns its final assistant text.
	Spawner interface {
		Spawn(ctx context.Context, systemHint string, userPrompt string) (string, error)
	}
	// Tool is a callable tool: Mutating reports side effects, and Run is concurrency-safe.
	Tool interface {
		Name() string
		Description() string
		InputSchema() []byte
		Mutating() bool
		Run(ctx context.Context, call ToolCall, sink EventSink) (*ToolResult, error)
	}
	// ToolCall is an invocation of a tool by the model or by a plugin.
	ToolCall struct {
		ID    ids.CallID
		Name  string
		Input json.RawMessage
	}
	// ToolResult is the outcome of a tool call, fed back to the model.
	ToolResult struct {
		Content []control.ContentBlock
		IsError bool
	}
	// EventSink publishes events for the current call.
	EventSink interface {
		EmitProgress(partial string)
		EmitEvent(e control.Event)
	}
	// Handler runs the rest of a middleware chain, ending in the tool.
	Handler func(ctx context.Context, call ToolCall, sink EventSink) (*ToolResult, error)
	// Middleware wraps a Handler, such as the permission gate or a timeout.
	Middleware func(ctx context.Context, call ToolCall, sink EventSink, next Handler) (*ToolResult, error)
	// ToolSource is a named set of tools, such as "builtin" or "mcp:kiln".
	ToolSource interface {
		Name() string
		Tools(ctx context.Context) ([]Tool, error)
	}
	// Registry is the catalog of tools by name, merged from its sources.
	Registry struct {
		mu      sync.RWMutex
		sources map[string]ToolSource
		tools   map[string]toolEntry
	}
	toolEntry struct {
		tool   Tool
		source string
	}
)

func ctxVal[T any](ctx context.Context, k any) (T, bool) { v, ok := ctx.Value(k).(T); return v, ok }

// Context accessors for session ID, tool registry, spawn depth (default 0), and sub-agent spawner.
func WithSession(ctx context.Context, s ids.SessionID) context.Context {
	return context.WithValue(ctx, sessionCtxKey{}, s)
}

// SessionFromContext returns the session ID set by WithSession, or false when none is attached.
func SessionFromContext(ctx context.Context) (ids.SessionID, bool) {
	return ctxVal[ids.SessionID](ctx, sessionCtxKey{})
}
func WithRegistry(ctx context.Context, r *Registry) context.Context {
	return context.WithValue(ctx, registryCtxKey{}, r)
}
func RegistryFromContext(ctx context.Context) (*Registry, bool) {
	return ctxVal[*Registry](ctx, registryCtxKey{})
}
func WithSpawnDepth(ctx context.Context, depth int) context.Context {
	return context.WithValue(ctx, spawnDepthCtxKey{}, depth)
}
func SpawnDepthFromContext(ctx context.Context) int {
	v, _ := ctxVal[int](ctx, spawnDepthCtxKey{})
	return v
}
func WithSpawner(ctx context.Context, s Spawner) context.Context {
	return context.WithValue(ctx, spawnerCtxKey{}, s)
}

// SpawnerFromContext returns the Spawner attached by WithSpawner, or false when none is attached.
func SpawnerFromContext(ctx context.Context) (Spawner, bool) {
	return ctxVal[Spawner](ctx, spawnerCtxKey{})
}

// Chain wraps base in ms so that the first middleware listed sees the call first.
func Chain(base Handler, ms ...Middleware) Handler {
	h := base
	for _, m := range slices.Backward(ms) {
		next := h
		h = func(ctx context.Context, call ToolCall, sink EventSink) (*ToolResult, error) {
			return m(ctx, call, sink, next)
		}
	}
	return h
}

// NewRegistry / Register / Replace / Lookup / List / SourceOf manage registered ToolSources.
func NewRegistry() *Registry {
	return &Registry{sources: map[string]ToolSource{}, tools: map[string]toolEntry{}}
}

// Register adds src and its tools, or errors and changes nothing when the source or a tool name is taken.
func (r *Registry) Register(ctx context.Context, src ToolSource) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.sources[src.Name()]; exists {
		return fmt.Errorf("tool: source %q already registered", src.Name())
	}
	tools, err := src.Tools(ctx)
	if err != nil {
		return fmt.Errorf("tool: source %q Tools(): %w", src.Name(), err)
	}
	for _, t := range tools {
		if existing, dup := r.tools[t.Name()]; dup {
			return fmt.Errorf("tool: name %q exposed by both %q and %q", t.Name(), existing.source, src.Name())
		}
	}
	r.sources[src.Name()] = src
	r.putLocked(src.Name(), tools)
	return nil
}

// Replace swaps a registered source's tools for tools, or errors and changes nothing when another source owns a name.
func (r *Registry) Replace(ctx context.Context, sourceName string, tools []Tool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.sources[sourceName]; !exists {
		return fmt.Errorf("tool: source %q not registered", sourceName)
	}
	for _, t := range tools {
		if existing, dup := r.tools[t.Name()]; dup && existing.source != sourceName {
			return fmt.Errorf("tool: name %q collides with source %q", t.Name(), existing.source)
		}
	}
	maps.DeleteFunc(r.tools, func(_ string, e toolEntry) bool { return e.source == sourceName })
	r.putLocked(sourceName, tools)
	return nil
}
func (r *Registry) putLocked(source string, tools []Tool) {
	for _, t := range tools {
		r.tools[t.Name()] = toolEntry{t, source}
	}
}

// Lookup returns the named tool, or an error wrapping ErrToolUnknown.
func (r *Registry) Lookup(name string) (Tool, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if e, ok := r.tools[name]; ok {
		return e.tool, nil
	}
	return nil, fmt.Errorf("%w: %q not registered", ErrToolUnknown, name)
}
func (r *Registry) List() []Tool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Tool, 0, len(r.tools))
	for _, e := range r.tools {
		out = append(out, e.tool)
	}
	slices.SortFunc(out, func(a, b Tool) int { return cmp.Compare(a.Name(), b.Name()) })
	return out
}
func (r *Registry) SourceOf(toolName string) string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.tools[toolName].source
}
