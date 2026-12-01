package engine

import (
	"context"
	"errors"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
)

// Dispatcher runs tool calls through the tool middleware chain and publishes their events.
type Dispatcher struct {
	bus      *Bus
	registry *tool.Registry
	mws      []tool.Middleware
	refused  map[string]bool
}

// NewDispatcher builds a Dispatcher for one session.
func NewDispatcher(bus *Bus, registry *tool.Registry, mws ...tool.Middleware) *Dispatcher {
	return &Dispatcher{bus: bus, registry: registry, mws: mws}
}

// Registry returns the dispatcher's tool registry.
func (d *Dispatcher) Registry() *tool.Registry { return d.registry }

// Dispatch runs call for originator; a middleware error comes back as an error result, and only an unknown tool returns an error.
func (d *Dispatcher) Dispatch(ctx context.Context, originator ids.ClientID, call tool.ToolCall) (*tool.ToolResult, error) {
	if d.refused[call.Name] {
		return &tool.ToolResult{
			IsError: true,
			Content: []control.ContentBlock{{Type: "text", Text: call.Name + " is not available here: a sub-agent cannot call it"}},
		}, nil
	}
	t, err := d.registry.Lookup(call.Name)
	if err != nil {
		return nil, err
	}
	_, _ = d.bus.Publish(control.ToolCallStarted{
		CallID:   call.ID,
		Tool:     call.Name,
		Args:     call.Input,
		Mutating: t.Mutating(),
	}, originator)

	sink := &busSink{bus: d.bus, callID: call.ID, originator: originator}
	base := func(ctx context.Context, c tool.ToolCall, s tool.EventSink) (*tool.ToolResult, error) {
		return t.Run(ctx, c, s)
	}
	handler := tool.Chain(base, d.mws...)

	ctx = WithOriginator(ctx, originator)
	ctx = WithMutatingFlag(ctx, t.Mutating())

	res, err := handler(ctx, call, sink)

	if err != nil {
		_, _ = d.bus.Publish(control.Error{
			Reason:  control.ReasonInvalidCommand,
			Message: err.Error(),
		}, originator)
		return &tool.ToolResult{
			IsError: true,
			Content: []control.ContentBlock{{Type: "text", Text: err.Error()}},
		}, nil
	}
	if res == nil {
		res = &tool.ToolResult{
			IsError: true,
			Content: []control.ContentBlock{{Type: "text", Text: "tool returned nil result"}},
		}
	}
	_, _ = d.bus.Publish(control.ToolResult{
		CallID:  call.ID,
		Content: res.Content,
		IsError: res.IsError,
	}, originator)
	return res, nil
}

type busSink struct {
	bus        *Bus
	callID     ids.CallID
	originator ids.ClientID
}

func (s *busSink) EmitProgress(partial string) {
	_, _ = s.bus.Publish(control.ToolCallProgress{
		CallID:  s.callID,
		Partial: partial,
	}, s.originator)
}

func (s *busSink) EmitEvent(e control.Event) {
	_, _ = s.bus.Publish(e, s.originator)
}

// ErrDispatcherNotReady names a dispatch before any tool source is registered.
var ErrDispatcherNotReady = errors.New("engine: dispatcher not ready (empty registry)")
