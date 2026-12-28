package provider

import (
	"context"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
)

type (
	// Provider is the interface every LLM transport implements.
	Provider interface {
		Name() string
		Chat(ctx context.Context, req *Request) (<-chan StreamEvent, error)
		Models(ctx context.Context) ([]Model, error)
		TokenCount(ctx context.Context, model string, msgs []Message) (int, error)
	}
	// Request is a provider-agnostic model invocation.
	Request struct {
		Model, System string
		Messages      []Message
		Tools         []ToolSchema
		Temperature   float64
		MaxTokens     int
		CacheHints    []CacheBreakpoint
		Extra         map[string]any
	}
	// Message is a canonical Anthropic-shape message (role + content blocks).
	Message struct {
		Role    Role
		Content []control.ContentBlock
	}
	Role string
	// ToolSchema is the tool catalog entry surfaced to the model; InputSchema is JSON Schema.
	ToolSchema struct {
		Name, Description string
		InputSchema       []byte
	}
	// CacheBreakpoint marks the Request.Messages index where a prompt cache should be anchored.
	CacheBreakpoint struct {
		MessageIndex int
		Marker       string
	}
	// Model describes a model the provider exposes.
	Model struct {
		ID, Name                 string
		ContextWindow, MaxOutput int
		Pricing                  Pricing
		Capabilities             Capabilities
	}
	// Pricing is USD per million tokens.
	Pricing struct{ InputPerMTok, OutputPerMTok, CacheReadPerMTok, CacheWritePerMTok float64 }
	// Capabilities describes optional features a model supports.
	Capabilities struct{ Vision, Thinking, ToolUse, PromptCache bool }
	// StreamEvent is one canonical event of a streaming response.
	StreamEvent struct {
		Kind                     StreamEventKind
		Text, ToolUseID          string
		InputDelta, FinishReason string
		Thinking                 []byte
		ToolUse                  *control.ToolUse
		Usage                    *Usage
		Err                      error
	}
	StreamEventKind int
	// Usage is the token accounting from a provider's response.
	Usage struct{ InputTokens, OutputTokens, CacheReadTokens, CacheWriteTokens int }
)

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

const (
	KindTextDelta StreamEventKind = iota
	KindThinkingDelta
	KindToolUseStart
	KindToolUseDelta
	KindToolUseStop
	KindUsage
	KindStop
	KindError
)
