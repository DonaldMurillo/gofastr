package agent

import (
	"context"

	"github.com/DonaldMurillo/gofastr/kiln/protocol"
)

// Provider runs one LLM turn and returns the assistant text and tool calls.
type Provider interface {
	Stream(ctx context.Context, req Request) (Turn, error)
}

// Request is one turn's input to a Provider.
type Request struct {
	System   string
	Messages []Message
	Tools    []protocol.Descriptor
	OnEvent  func(StreamEvent)
}

// Message is one turn or tool result in the rolling conversation.
type Message struct {
	Role      string
	Text      string
	ToolCalls []ToolCall
	ToolUseID string
	Result    *protocol.Result
}

// ToolCall is the assistant's request to invoke a Kiln tool.
type ToolCall struct {
	CallID string         `json:"call_id"`
	Name   string         `json:"name"`
	Args   map[string]any `json:"args"`
}

// Turn is the provider's response to one Stream call.
type Turn struct {
	Text       string
	ToolCalls  []ToolCall
	StopReason string
}

// StreamEvent is an incremental streaming notification emitted during a turn.
type StreamEvent struct {
	Kind string
	Text string
}
