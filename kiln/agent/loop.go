package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/DonaldMurillo/gofastr/kiln/internal/toolargs"
	"github.com/DonaldMurillo/gofastr/kiln/protocol"
)

// Loop drives a multi-turn tool-use conversation between Provider and Tools.
type Loop struct {
	Provider    Provider
	Tools       *protocol.Tools
	MaxTurns    int
	OnEvent     func(StreamEvent)
	ContextHook func(ctx context.Context, userText string) string

	messages []Message
}

// Run journals userText and runs provider turns until end_turn, MaxTurns, or ctx cancellation.
func (l *Loop) Run(ctx context.Context, userText string) error {
	if l.Provider == nil {
		return fmt.Errorf("agent: nil Provider")
	}
	if l.Tools == nil {
		return fmt.Errorf("agent: nil Tools")
	}
	if l.MaxTurns <= 0 {
		l.MaxTurns = 16
	}
	l.Tools.Chat(ctx, protocol.ChatArgs{Role: "user", Text: userText})
	l.messages = append(l.messages, Message{Role: "user", Text: userText})
	for turn := range l.MaxTurns {
		done, err := l.runTurn(ctx, turn)
		if err != nil {
			return err
		}
		if done {
			return nil
		}
	}
	return fmt.Errorf("agent: exceeded MaxTurns (%d)", l.MaxTurns)
}

func (l *Loop) runTurn(ctx context.Context, turn int) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	req := Request{
		System:   l.buildSystemPrompt(ctx),
		Messages: l.messages,
		Tools:    l.Tools.List(),
		OnEvent:  l.OnEvent,
	}
	t, err := l.Provider.Stream(ctx, req)
	if cerr := ctx.Err(); cerr != nil {
		return false, cerr
	}
	if err != nil {
		return false, fmt.Errorf("provider turn %d: %w", turn, err)
	}
	if t.Text != "" {
		l.Tools.Chat(ctx, protocol.ChatArgs{Role: "assistant", Text: t.Text})
	}
	l.messages = append(l.messages, Message{Role: "assistant", Text: t.Text, ToolCalls: t.ToolCalls})
	if len(t.ToolCalls) == 0 {
		return true, nil
	}
	return false, l.runTurnToolCalls(ctx, t.ToolCalls)
}

func (l *Loop) buildSystemPrompt(ctx context.Context) string {
	system := BuildPromptLive(l.Tools.Live(), l.Tools.List()).String()
	if l.ContextHook != nil {
		if extra := l.ContextHook(ctx, lastUserText(l.messages)); extra != "" {
			return extra + "\n\n" + system
		}
	}
	return system
}

func (l *Loop) runTurnToolCalls(ctx context.Context, calls []ToolCall) error {
	for i, call := range calls {
		if err := ctx.Err(); err != nil {
			l.messages = append(l.messages, notRun(calls[i:])...)
			return err
		}
		res := l.dispatchTool(ctx, call)
		l.messages = append(l.messages, Message{
			Role:      "tool_result",
			ToolUseID: call.CallID,
			Result:    &res,
		})
	}
	return nil
}

func notRun(calls []ToolCall) []Message {
	out := make([]Message, 0, len(calls))
	for _, call := range calls {
		res := protocol.Result{OK: false, Kind: "cancelled", Error: "not run: the run was cancelled"}
		out = append(out, Message{Role: "tool_result", ToolUseID: call.CallID, Result: &res})
	}
	return out
}

func (l *Loop) dispatchTool(ctx context.Context, call ToolCall) protocol.Result {
	if l.OnEvent != nil {
		l.OnEvent(StreamEvent{Kind: "tool_call_dispatched", Text: call.Name})
	}
	res := dispatch(ctx, l.Tools, call)
	if l.OnEvent != nil {
		l.OnEvent(StreamEvent{Kind: "tool_call_returned", Text: call.Name})
	}
	return res
}

func dispatch(ctx context.Context, t *protocol.Tools, call ToolCall) protocol.Result {
	buf, err := json.Marshal(call.Args)
	if err != nil {
		return protocol.Result{OK: false, Error: err.Error(), Kind: "validation"}
	}
	res, err := toolargs.Call(ctx, t, call.Name, buf)
	if errors.Is(err, toolargs.ErrUnknownTool) {
		return protocol.Result{OK: false, Error: "unknown tool: " + call.Name, Kind: "not_found", Hint: "call only the tool names listed in the framework slab"}
	}
	if err != nil {
		return protocol.Result{OK: false, Error: err.Error(), Kind: "validation"}
	}
	return res
}

// Dispatch invokes call on t through toolargs.Call.
func Dispatch(ctx context.Context, t *protocol.Tools, call ToolCall) protocol.Result {
	return dispatch(ctx, t, call)
}

func lastUserText(msgs []Message) string {
	for _, msg := range slices.Backward(msgs) {
		if msg.Role == "user" {
			return msg.Text
		}
	}
	return ""
}
