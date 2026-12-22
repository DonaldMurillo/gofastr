// Package acp adapts Kiln's protocol.Tools surface to the Agent Client Protocol via core/acp.
package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	acpcore "github.com/DonaldMurillo/gofastr/core/acp"
	"github.com/DonaldMurillo/gofastr/kiln/agent"
	"github.com/DonaldMurillo/gofastr/kiln/internal/kid"
	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/protocol"
)

const noProviderNote = "kiln acp: no model provider is attached to this agent, so this prompt was only journaled. " +
	"Drive Kiln's tools over `kiln mcp`, the HTTP panel, or attach a provider with kiln/acp.WithProvider."

// Agent implements core/acp.Agent and core/acp.SessionLoader over protocol.Tools.
type Agent struct {
	tools    *protocol.Tools
	provider agent.Provider
	maxTurns int

	mu       sync.Mutex
	sessions map[string]*session
}

// Option customizes an Agent.
type Option func(*Agent)

// WithProvider attaches the in-process model provider used for prompt turns.
func WithProvider(p agent.Provider) Option {
	return func(a *Agent) { a.provider = p }
}

// WithMaxTurns caps provider turns per prompt (0 defaults to 16).
func WithMaxTurns(n int) Option {
	return func(a *Agent) { a.maxTurns = n }
}

// New constructs an Agent over tools.
func New(tools *protocol.Tools, opts ...Option) *Agent {
	a := &Agent{tools: tools, sessions: map[string]*session{}}
	for _, o := range opts {
		o(a)
	}
	return a
}

// NewServer constructs a core/acp.Server backed by New(tools, opts...).
func NewServer(tools *protocol.Tools, opts ...Option) *acpcore.Server {
	return acpcore.NewServer(New(tools, opts...), nil)
}

// Info identifies the agent in the initialize handshake.
func (a *Agent) Info() acpcore.Implementation {
	return acpcore.Implementation{Name: "kiln", Title: "Kiln", Version: "0.1.0"}
}

// NewSession mints a process-lifetime conversation.
func (a *Agent) NewSession(ctx context.Context, cwd string) (acpcore.Session, error) {
	if a.tools == nil {
		return nil, errors.New("kiln/acp: nil tools")
	}
	id := "kiln-" + kid.Hex(16)
	s := &session{agent: a, id: id, turn: make(chan struct{}, 1)}
	a.mu.Lock()
	a.sessions[id] = s
	a.mu.Unlock()
	return s, nil
}

// LoadSession restores a process-local session and replays its tagged chat turns.
func (a *Agent) LoadSession(ctx context.Context, sessionID, cwd string, out *acpcore.Client) (acpcore.Session, error) {
	a.mu.Lock()
	s, ok := a.sessions[sessionID]
	a.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("session %q: %w", sessionID, acpcore.ErrSessionNotFound)
	}
	var replay []acpcore.Update
	a.tools.Live().ReadSession(func(sess *journal.Session) {
		for _, ev := range sess.Chat {
			if ev.Message == nil || ev.Message.ACPSession != sessionID {
				continue
			}
			switch ev.Kind {
			case journal.KindChatUser:
				replay = append(replay, acpcore.UserMessageChunk(ev.EntryID, ev.Message.Text))
			case journal.KindChatAssistant:
				replay = append(replay, acpcore.AgentMessageChunk(ev.EntryID, ev.Message.Text))
			}
		}
	})
	for _, u := range replay {
		if err := out.Update(u); err != nil {
			break
		}
	}
	return s, nil
}

type session struct {
	agent   *Agent
	id      string
	turn    chan struct{}
	history []agent.Message
}

func (s *session) ID() string { return s.id }

func (s *session) Prompt(ctx context.Context, prompt []acpcore.ContentBlock, out *acpcore.Client) (string, error) {
	text := strings.TrimSpace(acpcore.PromptText(prompt))
	if text == "" {
		return acpcore.StopRefusal, nil
	}
	select {
	case s.turn <- struct{}{}:
	case <-ctx.Done():
		return acpcore.StopCancelled, nil
	}
	defer func() { <-s.turn }()
	if res := s.agent.tools.Chat(ctx, protocol.ChatArgs{Role: "user", Text: text, ACPSession: s.id}); !res.OK {
		return "", fmt.Errorf("journal user message: %s", res.Error)
	}

	if s.agent.provider == nil {
		_ = out.Update(acpcore.AgentMessageChunk(s.messageID(), noProviderNote))
		_ = s.agent.tools.Chat(context.Background(), protocol.ChatArgs{Role: "assistant", Text: noProviderNote, ACPSession: s.id})
		return acpcore.StopRefusal, nil
	}
	return s.runTurns(ctx, text, out)
}

func (s *session) messageID() string {
	return "msg_" + kid.Hex(16)
}

func (s *session) runTurns(ctx context.Context, userText string, out *acpcore.Client) (string, error) {
	maxTurns := s.agent.maxTurns
	if maxTurns <= 0 {
		maxTurns = 16
	}
	messages := append(s.history, agent.Message{Role: "user", Text: userText})
	defer func() { s.history = messages }()
	for turn := range maxTurns {
		if ctx.Err() != nil {
			return acpcore.StopCancelled, nil
		}
		t, cancelled, err := s.streamTurn(ctx, turn, messages, out)
		if cancelled {
			return acpcore.StopCancelled, nil
		}
		if err != nil {
			return "", err
		}
		messages = append(messages, agent.Message{Role: "assistant", Text: t.Text, ToolCalls: t.ToolCalls})
		if len(t.ToolCalls) == 0 {
			return acpcore.StopEndTurn, nil
		}
		var stop string
		messages, stop = s.runTurnToolCalls(ctx, t.ToolCalls, messages, out)
		if stop != "" {
			return stop, nil
		}
	}
	return acpcore.StopMaxTurnRequests, nil
}

func (s *session) streamTurn(ctx context.Context, turn int, messages []agent.Message, out *acpcore.Client) (agent.Turn, bool, error) {
	system := agent.BuildPromptLive(s.agent.tools.Live(), s.agent.tools.List()).String()
	msgID := s.messageID()
	streamed := false
	req := agent.Request{
		System:   system,
		Messages: messages,
		Tools:    s.agent.tools.List(),
		OnEvent: func(ev agent.StreamEvent) {
			if ev.Kind == "text" && ev.Text != "" {
				streamed = true
				_ = out.Update(acpcore.AgentMessageChunk(msgID, ev.Text))
			}
		},
	}
	t, err := s.agent.provider.Stream(ctx, req)
	if ctx.Err() != nil {
		return agent.Turn{}, true, nil
	}
	if err != nil {
		return agent.Turn{}, false, fmt.Errorf("provider turn %d: %w", turn, err)
	}
	if t.Text != "" {
		if !streamed {
			_ = out.Update(acpcore.AgentMessageChunk(msgID, t.Text))
		}
		_ = s.agent.tools.Chat(ctx, protocol.ChatArgs{Role: "assistant", Text: t.Text, ACPSession: s.id})
	}
	return t, false, nil
}

func (s *session) runTurnToolCalls(ctx context.Context, calls []agent.ToolCall, messages []agent.Message, out *acpcore.Client) ([]agent.Message, string) {
	for i, call := range calls {
		if ctx.Err() != nil {
			return append(messages, notRun(calls[i:])...), acpcore.StopCancelled
		}
		res, stop := s.runToolCall(ctx, call, out)
		if stop != "" {
			return append(messages, notRun(calls[i:])...), stop
		}
		messages = append(messages, agent.Message{Role: "tool_result", ToolUseID: call.CallID, Result: &res})
	}
	return messages, ""
}

func notRun(calls []agent.ToolCall) []agent.Message {
	out := make([]agent.Message, 0, len(calls))
	for _, call := range calls {
		res := protocol.Result{OK: false, Kind: "cancelled", Error: "not run: the prompt was cancelled"}
		out = append(out, agent.Message{Role: "tool_result", ToolUseID: call.CallID, Result: &res})
	}
	return out
}

func (s *session) runToolCall(ctx context.Context, call agent.ToolCall, out *acpcore.Client) (protocol.Result, string) {
	title, kind := toolCallPresentation(call.Name)
	_ = out.Update(acpcore.NewToolCall(acpcore.ToolCall{
		ToolCallID: call.CallID,
		Title:      title,
		Kind:       kind,
		Status:     acpcore.ToolStatusPending,
	}))

	descriptor, known := s.agent.tools.Describe(call.Name)
	destructive := known && descriptor.Destructive
	if call.Name == "approve_plan" || destructive {
		allowed, stop := s.requestToolPermission(ctx, call, out)
		if stop != "" {
			return protocol.Result{}, stop
		}
		if !allowed {
			if call.Name == "approve_plan" {
				return protocol.Result{OK: false, Kind: "needs_plan", Error: "user rejected the plan", Hint: "propose a different plan or stop"}, ""
			}
			return protocol.Result{OK: false, Kind: "permission", Error: "user rejected " + call.Name, Hint: "ask the user to run " + call.Name + " from the operator panel"}, ""
		}
	}

	_ = out.Update(acpcore.ToolCallUpdateFrame(acpcore.ToolCallUpdate{
		ToolCallID: call.CallID, Status: new(acpcore.ToolStatusInProgress),
	}))
	res := agent.Dispatch(ctx, s.agent.tools, call)

	status := acpcore.ToolStatusCompleted
	if !res.OK {
		status = acpcore.ToolStatusFailed
	}
	_ = out.Update(acpcore.ToolCallUpdateFrame(acpcore.ToolCallUpdate{
		ToolCallID: call.CallID,
		Status:     new(status),
		Content:    []acpcore.ToolCallContent{acpcore.TextToolContent(resultText(res))},
	}))
	return res, ""
}

func (s *session) requestToolPermission(ctx context.Context, call agent.ToolCall, out *acpcore.Client) (bool, string) {
	outcome, err := out.RequestPermission(ctx,
		acpcore.ToolCallUpdate{ToolCallID: call.CallID, Title: new("Approve " + strings.ReplaceAll(call.Name, "_", " "))},
		[]acpcore.PermissionOption{
			{OptionID: "allow-once", Name: "Allow once", Kind: acpcore.PermissionAllowOnce},
			{OptionID: "reject-once", Name: "Reject", Kind: acpcore.PermissionRejectOnce},
		})
	switch {
	case err != nil:
		if ctx.Err() != nil {
			return false, acpcore.StopCancelled
		}
		_ = out.Update(acpcore.ToolCallUpdateFrame(acpcore.ToolCallUpdate{
			ToolCallID: call.CallID, Status: new(acpcore.ToolStatusFailed),
			Content: []acpcore.ToolCallContent{acpcore.TextToolContent("permission request failed: " + err.Error())},
		}))
		return false, ""
	case outcome.Outcome == acpcore.OutcomeSelected && outcome.OptionID == "allow-once":
		return true, ""
	}
	_ = out.Update(acpcore.ToolCallUpdateFrame(acpcore.ToolCallUpdate{
		ToolCallID: call.CallID, Status: new(acpcore.ToolStatusFailed),
		Content: []acpcore.ToolCallContent{acpcore.TextToolContent("rejected by user")},
	}))
	return false, ""
}

func resultText(res protocol.Result) string {
	if res.OK {
		if res.Result == nil {
			return "ok"
		}
		b, err := json.Marshal(res.Result)
		if err != nil {
			return "ok, but the result could not be encoded: " + err.Error()
		}
		return string(b)
	}
	out := "error: " + res.Error
	if res.Kind != "" {
		out += " (kind: " + res.Kind + ")"
	}
	if res.Hint != "" {
		out += "\nhint: " + res.Hint
	}
	return out
}

func toolCallPresentation(name string) (title, kind string) {
	title = strings.ReplaceAll(name, "_", " ")
	switch {
	case name == "world_get":
		return title, acpcore.ToolKindRead
	case name == "propose_plan":
		return title, acpcore.ToolKindThink
	case strings.HasPrefix(name, "delete_"):
		return title, acpcore.ToolKindDelete
	case strings.HasPrefix(name, "add_"), strings.HasPrefix(name, "update_"), strings.HasPrefix(name, "set_"):
		return title, acpcore.ToolKindEdit
	default:
		return title, acpcore.ToolKindOther
	}
}
