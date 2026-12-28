package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
)

// Engine runs the agent loop for one session.
type Engine struct {
	Session    ids.SessionID
	Bus        *Bus
	Provider   provider.Provider
	Model      string
	Dispatcher *Dispatcher
	Middleware []RequestMiddleware
	History    []provider.Message
	Tools      []provider.ToolSchema
	// Tree is the root cancellation node every turn's context derives from.
	Tree *CancelTree
	// OnTurnEnd, when set, runs just before TurnEnded is published.
	OnTurnEnd             func()
	MaxStreamBytesPerTurn int // zero means DefaultMaxStreamBytesPerTurn
}

// NewEngine returns an Engine with a fresh root CancelTree.
func NewEngine(session ids.SessionID, bus *Bus, p provider.Provider, model string, d *Dispatcher) *Engine {
	return &Engine{Session: session, Bus: bus, Provider: p, Model: model, Dispatcher: d, Tree: NewCancelTree(context.Background())}
}

// RunTurn sends input to the provider and dispatches tool calls until the model stops calling tools, publishing every step to the bus.
func (e *Engine) RunTurn(ctx context.Context, originator ids.ClientID, input []control.ContentBlock) error {
	turnNo := countTurns(e.History) + 1
	if _, err := e.Bus.Publish(control.TurnStarted{Turn: turnNo, Originator: originator, Content: input}, originator); err != nil {
		return err
	}
	timings, toolTimings, reason := map[string]time.Duration{}, []control.ToolTimingEntry(nil), "complete"
	defer func() { e.publishTurnEnd(turnNo, reason, originator, timings, toolTimings) }()
	e.History = append(e.History, provider.Message{Role: provider.RoleUser, Content: input})
	iterCap := maxInnerLoopIterations
	if isSub, _ := ctx.Value(subAgentCtxKey{}).(bool); isSub {
		iterCap = SubAgentMaxIterations
	}
	for iter := 1; ; iter++ {
		if iter > iterCap {
			publishErr(e.Bus, originator, "IterationLimit", fmt.Sprintf("inner loop exceeded %d provider rounds: turn aborted to avoid runaway tool calls", iterCap))
			reason = "iteration_limit"
			return nil
		}
		if err := ctx.Err(); err != nil {
			reason = "cancelled"
			return err
		}
		summary, elapsed, err := e.runRound(ctx, originator)
		timings["provider.chat"] += elapsed
		if err != nil {
			reason = "error"
			if ctx.Err() != nil {
				reason = "cancelled"
			}
			return err
		}
		e.emitUsage(originator, summary.Usage)
		e.History = append(e.History, provider.Message{Role: provider.RoleAssistant, Content: assistantContentFromSummary(summary)})
		if len(summary.ToolUses) == 0 {
			reason = e.finishReason(originator, summary)
			return nil
		}
		results, rt := e.dispatchTools(ctx, originator, summary.ToolUses)
		toolTimings = append(toolTimings, rt...)
		e.History = append(e.History, provider.Message{Role: provider.RoleUser, Content: results})
	}
}

func (e *Engine) runRound(ctx context.Context, originator ids.ClientID) (StreamSummary, time.Duration, error) {
	req, start := &provider.Request{Model: e.Model, Messages: slices.Clone(e.History), Tools: e.Tools}, time.Now()
	stream, err := ChainRequest(e.Provider.Chat, e.Middleware...)(ctx, req)
	if err != nil {
		if ctx.Err() == nil {
			publishErr(e.Bus, originator, control.ReasonInvalidCommand, err.Error())
		}
		return StreamSummary{}, 0, err
	}
	summary, err := CollectStreamWithCap(ctx, e.Bus, originator, stream, e.MaxStreamBytesPerTurn)
	return summary, time.Since(start), err
}

func (e *Engine) emitUsage(originator ids.ClientID, u provider.Usage) {
	if u.InputTokens == 0 && u.OutputTokens == 0 {
		return
	}
	var usd float64
	if p, ok := provider.PricingForModel(e.Provider.Name(), e.Model); ok {
		usd = provider.USDForUsage(p, u)
	}
	_, _ = e.Bus.Publish(control.CostIncremented{Provider: e.Provider.Name(), Model: e.Model, InputTokens: u.InputTokens, OutputTokens: u.OutputTokens, CacheTokens: u.CacheReadTokens, USD: usd}, originator)
}

func (e *Engine) finishReason(originator ids.ClientID, s StreamSummary) string {
	if s.Text == "" && len(s.Thinking) == 0 {
		publishErr(e.Bus, originator, "EmptyResponse", "model returned no content (finish_reason="+s.FinishReason+")")
		return "empty"
	}
	if s.FinishReason == "length" || s.FinishReason == "yield" {
		return s.FinishReason
	}
	return "complete"
}

func (e *Engine) dispatchTools(ctx context.Context, originator ids.ClientID, uses []control.ToolUse) ([]control.ContentBlock, []control.ToolTimingEntry) {
	results, timings := make([]control.ContentBlock, len(uses)), make([]control.ToolTimingEntry, len(uses))
	callCtx := tool.WithRegistry(tool.WithSpawner(tool.WithSession(ctx, e.Session), e), e.Dispatcher.Registry())
	var wg sync.WaitGroup
	for i, tu := range uses {
		wg.Go(func() { results[i], timings[i] = e.runOneTool(callCtx, originator, tu) })
	}
	wg.Wait()
	return results, timings
}

func (e *Engine) runOneTool(ctx context.Context, originator ids.ClientID, tu control.ToolUse) (control.ContentBlock, control.ToolTimingEntry) {
	callID, err := ids.ParseCall(tu.ID)
	if err != nil {
		callID = ids.NewCallID()
	}
	start := time.Now()
	tr, dErr := e.Dispatcher.Dispatch(ctx, originator, tool.ToolCall{ID: callID, Name: tu.Name, Input: tu.Input})
	timing, blk := control.ToolTimingEntry{CallID: callID, Tool: tu.Name, Duration: time.Since(start)}, control.ToolResultBlk{ToolUseID: tu.ID}
	if dErr != nil {
		publishErr(e.Bus, originator, control.ReasonInvalidCommand, dErr.Error())
		blk.Content, blk.IsError = SimpleInput(dErr.Error()), true
	} else {
		blk.Content, blk.IsError = CapToolResultContent(tr.Content), tr.IsError
	}
	return control.ContentBlock{Type: "tool_result", ToolResult: &blk}, timing
}

func (e *Engine) publishTurnEnd(turn int, reason string, originator ids.ClientID, components map[string]time.Duration, toolTimings []control.ToolTimingEntry) {
	if e.OnTurnEnd != nil {
		e.OnTurnEnd()
	}
	_, _ = e.Bus.Publish(control.TurnEnded{Turn: turn, Reason: reason}, originator)
	_, _ = e.Bus.Publish(control.TurnTiming{Turn: turn, Components: components, ToolCalls: toolTimings}, originator)
}

func assistantContentFromSummary(s StreamSummary) []control.ContentBlock {
	var out []control.ContentBlock
	if s.Text != "" {
		out = append(out, control.ContentBlock{Type: "text", Text: s.Text})
	}
	for _, tu := range s.ToolUses {
		out = append(out, control.ContentBlock{Type: "tool_use", ToolUse: &tu})
	}
	for _, th := range s.Thinking {
		out = append(out, control.ContentBlock{Type: "thinking", Thinking: th})
	}
	return out
}

// Spawn runs userPrompt as a sub-agent with a fresh history on a private bus and returns its last assistant text.
func (e *Engine) Spawn(ctx context.Context, systemHint, userPrompt string) (string, error) {
	originator := ids.NewClientID()
	subBus := NewSubBus(e.Bus, string(originator))
	defer subBus.Close()
	subDisp := NewDispatcher(subBus, e.Dispatcher.Registry(), e.Dispatcher.mws...)
	subDisp.refused = metaToolNames
	sub := &Engine{
		Session: e.Session, Bus: subBus, Provider: e.Provider, Model: e.Model, Dispatcher: subDisp, Middleware: e.Middleware, Tree: NewCancelTree(ctx),
		Tools:   slices.DeleteFunc(slices.Clone(e.Tools), func(t provider.ToolSchema) bool { return metaToolNames[t.Name] }),
		History: []provider.Message{{Role: provider.RoleSystem, Content: SimpleInput(subAgentFocusHint)}},
	}
	if systemHint != "" {
		sub.History = append(sub.History, provider.Message{Role: provider.RoleSystem, Content: SimpleInput(systemHint)})
	}
	subCtx := context.WithValue(tool.WithSpawnDepth(ctx, tool.SpawnDepthFromContext(ctx)+1), subAgentCtxKey{}, true)
	if err := sub.RunTurn(subCtx, originator, SimpleInput(userPrompt)); err != nil {
		return "", err
	}
	return lastAssistantText(sub.History), nil
}

func lastAssistantText(h []provider.Message) string {
	for _, m := range slices.Backward(h) {
		if m.Role != provider.RoleAssistant {
			continue
		}
		var b strings.Builder
		for _, blk := range m.Content {
			if blk.Type == "text" {
				b.WriteString(blk.Text)
			}
		}
		if b.Len() > 0 {
			return b.String()
		}
	}
	return ""
}

type subAgentCtxKey struct{}

var metaToolNames = map[string]bool{"TaskList": true, "Agent": true}

const (
	maxInnerLoopIterations = 25
	// SubAgentMaxIterations caps the provider rounds of one sub-agent turn.
	SubAgentMaxIterations      = 8
	subAgentFocusHint          = "You are a focused sub-agent. Complete ONLY the specific task the parent asked for and return a concise summary (1-3 short paragraphs). Use at most 3-4 tool calls. Don't over-explore, don't re-plan, don't ask for clarification."
	maxToolResultBytesPerBlock = 64 << 10
)

// CapToolResultContent cuts every text block over 64 KiB and appends a notice saying so.
func CapToolResultContent(blocks []control.ContentBlock) []control.ContentBlock {
	out := slices.Clone(blocks)
	for i, b := range out {
		if b.Type == "text" && len(b.Text) > maxToolResultBytesPerBlock {
			out[i].Text = b.Text[:maxToolResultBytesPerBlock] + fmt.Sprintf("\n\n[... engine-capped at %d bytes; tool returned %d total ...]", maxToolResultBytesPerBlock, len(b.Text))
		}
	}
	return out
}

func countTurns(h []provider.Message) int {
	n := 0
	for _, m := range h {
		if m.Role == provider.RoleUser && (len(m.Content) == 0 || m.Content[0].Type != "tool_result") {
			n++
		}
	}
	return n
}

// SimpleInput wraps text as one text content block.
func SimpleInput(text string) []control.ContentBlock {
	return []control.ContentBlock{{Type: "text", Text: text}}
}

// FormatMessages renders history one message per line, for debugging.
func FormatMessages(h []provider.Message) string {
	var b strings.Builder
	for _, m := range h {
		if blob, err := json.Marshal(m.Content); err != nil {
			fmt.Fprintf(&b, "%s: <unencodable: %s>\n", m.Role, err)
		} else {
			fmt.Fprintf(&b, "%s: %s\n", m.Role, blob)
		}
	}
	return b.String()
}

// String returns a short description of the Engine.
func (e *Engine) String() string {
	return fmt.Sprintf("Engine{session=%s, provider=%s, model=%s, turns=%d}", e.Session, e.Provider.Name(), e.Model, countTurns(e.History))
}
