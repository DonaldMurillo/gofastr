package hook

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

// HookType enumerates the lifecycle hook points for entity operations.
type HookType int

const (
	BeforeCreate HookType = iota
	AfterCreate
	BeforeUpdate
	AfterUpdate
	BeforeDelete
	AfterDelete
	BeforeList
	AfterList
	BeforeGet
	AfterGet
)

// HookFunc is a lifecycle hook: an error stops the chain, a write hook's error (After too) makes the write roll back, a read hook's error fails the read.
type HookFunc func(ctx context.Context, data any) error

// HookRegistry stores lifecycle hooks grouped by hook type, safe for concurrent use.
type HookRegistry struct {
	mu         sync.RWMutex
	hooks      map[HookType][]HookFunc
	converters []HookFunc
	label      string
}

// NewHookRegistry creates an empty HookRegistry.
func NewHookRegistry() *HookRegistry {
	return &HookRegistry{
		hooks: make(map[HookType][]HookFunc),
	}
}

// RegisterHook appends fn to the hooks for hookType; hooks run in registration order.
func (hr *HookRegistry) RegisterHook(hookType HookType, fn HookFunc) {
	hr.mu.Lock()
	defer hr.mu.Unlock()
	if hr.hooks == nil {
		hr.hooks = make(map[HookType][]HookFunc)
	}
	hr.hooks[hookType] = append(hr.hooks[hookType], fn)
}

// RegisterConverter registers fn, which turns a value of a written body into the form its column
// stores, as a BeforeCreate and a BeforeUpdate hook. A bulk update, which has no record, runs it too.
func (hr *HookRegistry) RegisterConverter(fn HookFunc) {
	hr.RegisterHook(BeforeCreate, fn)
	hr.RegisterHook(BeforeUpdate, fn)
	hr.mu.Lock()
	defer hr.mu.Unlock()
	hr.converters = append(hr.converters, fn)
}

// Convert runs the converters on body and returns the first error, a panic as *PanicError.
func (hr *HookRegistry) Convert(ctx context.Context, body map[string]any) error {
	hr.mu.RLock()
	fns := slices.Clone(hr.converters)
	hr.mu.RUnlock()
	return runChain(ctx, fns, body)
}

func runChain(ctx context.Context, fns []HookFunc, data any) error {
	for _, fn := range fns {
		if err := runHookSafely(ctx, fn, data); err != nil {
			return err
		}
	}
	return nil
}

// ExecuteHooks runs the hooks for hookType in order and returns the first error, a panic as *PanicError.
func (hr *HookRegistry) ExecuteHooks(ctx context.Context, hookType HookType, data any) error {
	hr.mu.RLock()
	fns := hr.copyHooksLocked(hookType)
	label := hr.label
	hr.mu.RUnlock()
	if len(fns) == 0 {
		return nil
	}
	if fn := observer.Load(); fn != nil {
		func() {
			defer textsafe.LogPanic(ctx, "hook: observer panicked; ignored")
			(*fn)(Firing{Entity: label, Type: hookType})
		}()
	}
	return runChain(ctx, fns, data)
}

// PanicError is a hook's panic, a server error rather than a refusal; Error carries only the Go type, never Value.
type PanicError struct {
	// Value is what the hook passed to panic.
	Value any
}

func (e *PanicError) Error() string { return fmt.Sprintf("hook panic (%T)", e.Value) }

func runHookSafely(ctx context.Context, fn HookFunc, data any) (err error) {
	defer func() {
		if r := recover(); r != nil {
			textsafe.LogRecovered(ctx, nil, "hook: lifecycle hook panicked; the operation fails", r, nil)
			err = &PanicError{Value: r}
		}
	}()
	return fn(ctx, data)
}

// HooksFor returns a copy of the hooks registered for hookType, or a non-nil empty slice.
func (hr *HookRegistry) HooksFor(hookType HookType) []HookFunc {
	hr.mu.RLock()
	defer hr.mu.RUnlock()
	return hr.copyHooksLocked(hookType)
}

// copyHooksLocked copies the hook list for hookType; the caller holds the read lock.
func (hr *HookRegistry) copyHooksLocked(hookType HookType) []HookFunc {
	registered := hr.hooks[hookType]
	hooks := make([]HookFunc, len(registered))
	copy(hooks, registered)
	return hooks
}
