// Package openai implements the shared OpenAI Chat Completions streaming wire client.
package openai

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider"
)

// Client speaks the OpenAI Chat Completions wire format with SSE streaming.
type Client struct {
	BaseURL, APIKey, Name string
	HTTP                  *http.Client
	Headers               map[string]string
}

var (
	// ErrStreamTruncated is sent when the SSE body ends without [DONE] or a finish_reason.
	ErrStreamTruncated = errors.New("openai: stream ended without a terminal event")
	// ErrNoBody is returned when an HTTP response had no body to parse.
	ErrNoBody = errors.New("openai: empty response body")
)

// SetBearer sets the Authorization header a provider request carries its API key in.
func SetBearer(h http.Header, key string) { h.Set("Authorization", "Bearer "+key) }

// Chat / GetJSON issue streaming Chat Completions or strict-decoded GET JSON requests.
func (c *Client) Chat(ctx context.Context, req *provider.Request) (<-chan provider.StreamEvent, error) {
	body, err := buildBody(req)
	if err != nil {
		return nil, err
	}
	resp, err := c.open(ctx, http.MethodPost, "/chat/completions", bytes.NewReader(body), 5*time.Minute, c.Name, "Content-Type", "application/json", "Accept", "text/event-stream")
	if err != nil {
		return nil, err
	}
	ch := make(chan provider.StreamEvent, 32)
	go parseSSEStream(ctx, resp.Body, ch)
	return ch, nil
}
func (c *Client) GetJSON(ctx context.Context, path string, maxBody int64, v any) error {
	what := c.Name + " " + path
	resp, err := c.open(ctx, http.MethodGet, path, nil, 30*time.Second, what)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return fmt.Errorf("%s: read: %w", what, err)
	}
	if err := decodeStrict(raw, v); err != nil {
		return fmt.Errorf("%s: parse: %w", what, err)
	}
	return nil
}
func (c *Client) open(ctx context.Context, method, path string, body io.Reader, timeout time.Duration, errPrefix string, hdrs ...string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, body)
	if err != nil {
		return nil, err
	}
	for i := 0; i+1 < len(hdrs); i += 2 {
		req.Header.Set(hdrs[i], hdrs[i+1])
	}
	SetBearer(req.Header, c.APIKey)
	for k, v := range c.Headers {
		req.Header.Set(k, v)
	}
	resp, err := cmp.Or(c.HTTP, &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		resp.Body.Close()
		return nil, fmt.Errorf("%s: HTTP %d: %s", errPrefix, resp.StatusCode, textsafe.StripUnsafe(string(raw)))
	}
	return resp, nil
}
func decodeStrict(data []byte, v any) error {
	if err := handler.CheckObjectKeys(data, handler.FoldJSONKey); err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

type (
	openaiMessage struct {
		Role       string           `json:"role"`
		Content    any              `json:"content,omitempty"`
		ToolCalls  []openaiToolCall `json:"tool_calls,omitempty"`
		ToolCallID string           `json:"tool_call_id,omitempty"`
	}
	openaiToolFn struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments,omitempty"`
	}
	openaiToolCall struct {
		ID       string       `json:"id"`
		Type     string       `json:"type"`
		Function openaiToolFn `json:"function"`
	}
	deltaToolCall struct {
		Index    int
		ID       string
		Function *openaiToolFn
	}
	streamChoice struct {
		Delta struct {
			Content, Reasoning string
			ToolCalls          []deltaToolCall `json:"tool_calls"`
			ReasoningContent   string          `json:"reasoning_content"`
		}
		FinishReason *string `json:"finish_reason"`
	}
	streamChunk struct {
		Choices []streamChoice
		Usage   *struct {
			PromptTokens             int `json:"prompt_tokens"`
			CompletionTokens         int `json:"completion_tokens"`
			PromptCacheHit           int `json:"prompt_cache_hit_tokens"`
			CacheReadInputTokens     int `json:"cache_read_input_tokens"`
			CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
			PromptTokensDetails      *struct {
				CachedTokens int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		}
	}
	streamPump struct {
		ctx          context.Context
		ch           chan<- provider.StreamEvent
		calls        map[int]*control.ToolUse
		started      []int
		finished     bool
		finishReason string
	}
)

func buildBody(req *provider.Request) ([]byte, error) {
	type toolFn struct {
		Name        string          `json:"name"`
		Description string          `json:"description,omitempty"`
		Parameters  json.RawMessage `json:"parameters,omitempty"`
	}
	type wireTool struct {
		Type     string `json:"type"`
		Function toolFn `json:"function"`
	}
	out := struct {
		Model       string          `json:"model"`
		Messages    []openaiMessage `json:"messages"`
		Stream      bool            `json:"stream"`
		Temperature float64         `json:"temperature,omitempty"`
		MaxTokens   int             `json:"max_tokens,omitempty"`
		Tools       []wireTool      `json:"tools,omitempty"`
	}{Model: req.Model, Stream: true, Temperature: max(req.Temperature, 0), MaxTokens: max(req.MaxTokens, 0)}
	sys := []string{req.System}
	var body []openaiMessage
	for _, m := range req.Messages {
		switch m.Role {
		case provider.RoleSystem:
			sys = append(sys, flattenText(m.Content))
		case provider.RoleAssistant:
			body = append(body, translateAssistant(m.Content))
		case provider.RoleUser:
			body = append(body, translateUser(m.Content)...)
		}
	}
	if s := strings.Join(slices.DeleteFunc(sys, func(x string) bool { return x == "" }), "\n\n"); s != "" {
		out.Messages = append(out.Messages, openaiMessage{Role: "system", Content: s})
	}
	out.Messages = append(out.Messages, body...)
	for _, t := range req.Tools {
		out.Tools = append(out.Tools, wireTool{"function", toolFn{t.Name, t.Description, t.InputSchema}})
	}
	return json.Marshal(out)
}
func translateAssistant(blocks []control.ContentBlock) openaiMessage {
	var text strings.Builder
	var calls []openaiToolCall
	for _, b := range blocks {
		if b.Type == "text" {
			text.WriteString(b.Text)
		} else if b.Type == "tool_use" && b.ToolUse != nil {
			calls = append(calls, openaiToolCall{b.ToolUse.ID, "function", openaiToolFn{b.ToolUse.Name, string(b.ToolUse.Input)}})
		}
	}
	var content any = text.String()
	if content == "" && len(calls) > 0 {
		content = nil
	}
	return openaiMessage{Role: "assistant", Content: content, ToolCalls: calls}
}
func translateUser(blocks []control.ContentBlock) []openaiMessage {
	var out []openaiMessage
	var text strings.Builder
	for _, b := range blocks {
		if b.Type == "tool_result" && b.ToolResult != nil {
			out = append(out, openaiMessage{Role: "tool", Content: flattenText(b.ToolResult.Content), ToolCallID: b.ToolResult.ToolUseID})
		} else if b.Type == "text" {
			text.WriteString(b.Text)
		}
	}
	if text.Len() > 0 {
		out = append(out, openaiMessage{Role: "user", Content: text.String()})
	}
	return out
}
func flattenText(blocks []control.ContentBlock) string {
	var b strings.Builder
	for _, c := range blocks {
		if c.Type == "text" {
			b.WriteString(c.Text)
		}
	}
	return b.String()
}
func parseSSEStream(ctx context.Context, body io.ReadCloser, ch chan<- provider.StreamEvent) {
	defer body.Close()
	defer close(ch)
	p := &streamPump{ctx: ctx, ch: ch, calls: map[int]*control.ToolUse{}}
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		payload, ok := strings.CutPrefix(sc.Text(), "data: ")
		if !ok {
			continue
		}
		if payload == "[DONE]" {
			p.send(provider.StreamEvent{Kind: provider.KindStop, FinishReason: cmp.Or(p.finishReason, "stop")})
			return
		}
		var chunk streamChunk
		if err := decodeStrict([]byte(payload), &chunk); err != nil {
			p.send(provider.StreamEvent{Kind: provider.KindError, Err: fmt.Errorf("parse chunk: %w", err)})
			return
		}
		if !p.chunk(&chunk) {
			return
		}
	}
	if err := sc.Err(); err != nil || !p.finished {
		p.send(provider.StreamEvent{Kind: provider.KindError, Err: cmp.Or(err, ErrStreamTruncated)})
	}
}
func (p *streamPump) send(ev provider.StreamEvent) bool {
	select {
	case p.ch <- ev:
		return true
	default:
	}
	select {
	case p.ch <- ev:
		return true
	case <-p.ctx.Done():
		return false
	}
}
func (p *streamPump) chunk(c *streamChunk) bool {
	for i := range c.Choices {
		if !p.choice(&c.Choices[i]) {
			return false
		}
	}
	if c.Usage == nil {
		return true
	}
	cacheRead := max(c.Usage.CacheReadInputTokens, c.Usage.PromptCacheHit)
	if c.Usage.PromptTokensDetails != nil {
		cacheRead = max(cacheRead, c.Usage.PromptTokensDetails.CachedTokens)
	}
	return p.send(provider.StreamEvent{Kind: provider.KindUsage, Usage: &provider.Usage{
		InputTokens: c.Usage.PromptTokens, OutputTokens: c.Usage.CompletionTokens,
		CacheReadTokens: cacheRead, CacheWriteTokens: c.Usage.CacheCreationInputTokens,
	}})
}
func (p *streamPump) choice(c *streamChoice) bool {
	if r := c.Delta.ReasoningContent + c.Delta.Reasoning; r != "" {
		if q, err := json.Marshal(r); err == nil && !p.send(provider.StreamEvent{Kind: provider.KindThinkingDelta, Thinking: q}) {
			return false
		}
	}
	if c.Delta.Content != "" && !p.send(provider.StreamEvent{Kind: provider.KindTextDelta, Text: c.Delta.Content}) {
		return false
	}
	for _, tc := range c.Delta.ToolCalls {
		if !p.toolCall(tc) {
			return false
		}
	}
	return c.FinishReason == nil || p.finish(*c.FinishReason)
}
func (p *streamPump) toolCall(tc deltaToolCall) bool {
	call := p.calls[tc.Index]
	if call == nil {
		call = &control.ToolUse{}
		p.calls[tc.Index] = call
	}
	call.ID = cmp.Or(tc.ID, call.ID)
	var args string
	if tc.Function != nil {
		call.Name, args = cmp.Or(call.Name, tc.Function.Name), tc.Function.Arguments
	}
	if call.Name != "" && !slices.Contains(p.started, tc.Index) {
		if !p.send(provider.StreamEvent{Kind: provider.KindToolUseStart, ToolUse: &control.ToolUse{ID: call.ID, Name: call.Name}}) {
			return false
		}
		p.started = append(p.started, tc.Index)
	}
	return args == "" || p.send(provider.StreamEvent{Kind: provider.KindToolUseDelta, ToolUseID: call.ID, InputDelta: args})
}
func (p *streamPump) finish(reason string) bool {
	for _, idx := range p.started {
		if !p.send(provider.StreamEvent{Kind: provider.KindToolUseStop, ToolUseID: p.calls[idx].ID}) {
			return false
		}
	}
	p.finished, p.finishReason = true, cmp.Or(reason, p.finishReason)
	return p.send(provider.StreamEvent{Kind: provider.KindStop, FinishReason: reason})
}
