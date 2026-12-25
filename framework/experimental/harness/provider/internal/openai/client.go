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
// A nil HTTP uses a client that refuses redirects; Name prefixes its errors; Headers go on every request.
type Client struct {
	BaseURL string
	APIKey  string
	HTTP    *http.Client
	Headers map[string]string
	Name    string
}

// Chat issues a Chat Completions request and streams events.
func (c *Client) Chat(ctx context.Context, req *provider.Request) (<-chan provider.StreamEvent, error) {
	body, err := buildBody(req)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	resp, err := c.do(httpReq, chatTimeout)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return nil, statusError(c.Name, resp)
	}

	ch := make(chan provider.StreamEvent, 32)
	go parseSSEStream(ctx, resp.Body, ch)
	return ch, nil
}

const (
	chatTimeout = 5 * time.Minute
	getTimeout  = 30 * time.Second
)

// GetJSON fetches BaseURL+path and decodes at most maxBody bytes of a 200 answer into v, refusing duplicate or case-folded keys.
func (c *Client) GetJSON(ctx context.Context, path string, maxBody int64, v any) error {
	what := c.Name + " " + path
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+path, nil)
	if err != nil {
		return err
	}
	resp, err := c.do(req, getTimeout)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return statusError(what, resp)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return fmt.Errorf("%s: read: %w", what, err)
	}
	if err := decodeStrict(raw, v); err != nil {
		return fmt.Errorf("%s: parse: %w", what, err)
	}
	return nil
}

// SetBearer sets the Authorization header a provider request carries its API key in.
func SetBearer(h http.Header, key string) { h.Set("Authorization", "Bearer "+key) }

func (c *Client) do(req *http.Request, timeout time.Duration) (*http.Response, error) {
	SetBearer(req.Header, c.APIKey)
	for k, v := range c.Headers {
		req.Header.Set(k, v)
	}
	client := c.HTTP
	if client == nil {
		client = &http.Client{
			Timeout: timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	return client.Do(req)
}

func statusError(what string, resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	return fmt.Errorf("%s: HTTP %d: %s", what, resp.StatusCode, textsafe.StripUnsafe(string(raw)))
}

func decodeStrict(data []byte, v any) error {
	if err := handler.CheckObjectKeys(data, handler.FoldJSONKey); err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

type requestBody struct {
	Model       string          `json:"model"`
	Messages    []openaiMessage `json:"messages"`
	Stream      bool            `json:"stream"`
	Temperature *float64        `json:"temperature,omitempty"`
	MaxTokens   *int            `json:"max_tokens,omitempty"`
	Tools       []openaiTool    `json:"tools,omitempty"`
}

type openaiMessage struct {
	Role       string           `json:"role"`
	Content    any              `json:"content,omitempty"`
	ToolCalls  []openaiToolCall `json:"tool_calls,omitempty"`
	ToolCallID string           `json:"tool_call_id,omitempty"`
}

type openaiToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function openaiToolCallFn `json:"function"`
}

type openaiToolCallFn struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type openaiTool struct {
	Type     string             `json:"type"`
	Function openaiToolFunction `json:"function"`
}

type openaiToolFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

func buildBody(req *provider.Request) ([]byte, error) {
	out := requestBody{
		Model:  req.Model,
		Stream: true,
	}
	if req.Temperature > 0 {
		t := req.Temperature
		out.Temperature = &t
	}
	if req.MaxTokens > 0 {
		out.MaxTokens = &req.MaxTokens
	}
	if system := systemPrompt(req); system != "" {
		out.Messages = append(out.Messages, openaiMessage{Role: "system", Content: system})
	}
	for _, m := range req.Messages {
		out.Messages = append(out.Messages, translateOutbound(m)...)
	}
	for _, t := range req.Tools {
		out.Tools = append(out.Tools, openaiTool{
			Type: "function",
			Function: openaiToolFunction{
				Name:        t.Name,
				Description: t.Description,
				Parameters:  t.InputSchema,
			},
		})
	}
	return json.Marshal(out)
}

func systemPrompt(req *provider.Request) string {
	parts := []string{req.System}
	for _, m := range req.Messages {
		if m.Role == provider.RoleSystem {
			parts = append(parts, flattenToolResultContent(m.Content))
		}
	}
	parts = slices.DeleteFunc(parts, func(text string) bool { return text == "" })
	return strings.Join(parts, "\n\n")
}

func translateOutbound(m provider.Message) []openaiMessage {
	switch m.Role {
	case provider.RoleAssistant:
		var text strings.Builder
		var toolCalls []openaiToolCall
		for _, b := range m.Content {
			switch b.Type {
			case "text":
				text.WriteString(b.Text)
			case "tool_use":
				if b.ToolUse != nil {
					toolCalls = append(toolCalls, openaiToolCall{
						ID:   b.ToolUse.ID,
						Type: "function",
						Function: openaiToolCallFn{
							Name:      b.ToolUse.Name,
							Arguments: string(b.ToolUse.Input),
						},
					})
				}
			}
		}
		var contentField any
		if t := text.String(); t != "" {
			contentField = t
		} else if len(toolCalls) == 0 {
			contentField = ""
		}
		return []openaiMessage{{
			Role:      "assistant",
			Content:   contentField,
			ToolCalls: toolCalls,
		}}
	case provider.RoleUser:
		var out []openaiMessage
		var text strings.Builder
		for _, b := range m.Content {
			switch b.Type {
			case "tool_result":
				if b.ToolResult != nil {
					content := flattenToolResultContent(b.ToolResult.Content)
					out = append(out, openaiMessage{
						Role:       "tool",
						Content:    content,
						ToolCallID: b.ToolResult.ToolUseID,
					})
				}
			case "text":
				text.WriteString(b.Text)
			}
		}
		if text.Len() > 0 {
			out = append(out, openaiMessage{Role: "user", Content: text.String()})
		}
		return out
	case provider.RoleSystem:
		return nil
	}
	return nil
}

func flattenToolResultContent(blocks []control.ContentBlock) string {
	var b strings.Builder
	for _, c := range blocks {
		if c.Type == "text" {
			b.WriteString(c.Text)
		}
	}
	return b.String()
}

type streamChunk struct {
	Choices []streamChoice `json:"choices"`
	Usage   *struct {
		PromptTokens             int `json:"prompt_tokens"`
		CompletionTokens         int `json:"completion_tokens"`
		PromptCacheHit           int `json:"prompt_cache_hit_tokens,omitempty"`
		CacheReadInputTokens     int `json:"cache_read_input_tokens,omitempty"`
		CacheCreationInputTokens int `json:"cache_creation_input_tokens,omitempty"`
		PromptTokensDetails      *struct {
			CachedTokens int `json:"cached_tokens,omitempty"`
		} `json:"prompt_tokens_details,omitempty"`
	} `json:"usage,omitempty"`
}

type streamChoice struct {
	Delta struct {
		Content          string          `json:"content,omitempty"`
		ToolCalls        []deltaToolCall `json:"tool_calls,omitempty"`
		ReasoningContent string          `json:"reasoning_content,omitempty"`
		Reasoning        string          `json:"reasoning,omitempty"`
	} `json:"delta"`
	FinishReason *string `json:"finish_reason,omitempty"`
}

type deltaToolCall struct {
	Index    int                `json:"index"`
	ID       string             `json:"id,omitempty"`
	Function *deltaToolCallFunc `json:"function,omitempty"`
}

type deltaToolCallFunc struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

func parseSSEStream(ctx context.Context, body io.ReadCloser, ch chan<- provider.StreamEvent) {
	defer body.Close()
	defer close(ch)
	p := &streamPump{ctx: ctx, ch: ch, calls: map[int]*control.ToolUse{}}
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		payload, ok := strings.CutPrefix(scanner.Text(), "data: ")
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
	if err := scanner.Err(); err != nil {
		p.send(provider.StreamEvent{Kind: provider.KindError, Err: err})
	} else if !p.finished {
		p.send(provider.StreamEvent{Kind: provider.KindError, Err: ErrStreamTruncated})
	}
}

type streamPump struct {
	ctx          context.Context
	ch           chan<- provider.StreamEvent
	calls        map[int]*control.ToolUse
	started      []int
	finished     bool
	finishReason string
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

func (p *streamPump) chunk(chunk *streamChunk) bool {
	for i := range chunk.Choices {
		if !p.choice(&chunk.Choices[i]) {
			return false
		}
	}
	if chunk.Usage == nil {
		return true
	}
	cacheRead := max(chunk.Usage.CacheReadInputTokens, chunk.Usage.PromptCacheHit)
	if chunk.Usage.PromptTokensDetails != nil {
		cacheRead = max(cacheRead, chunk.Usage.PromptTokensDetails.CachedTokens)
	}
	return p.send(provider.StreamEvent{Kind: provider.KindUsage, Usage: &provider.Usage{
		InputTokens:      chunk.Usage.PromptTokens,
		OutputTokens:     chunk.Usage.CompletionTokens,
		CacheReadTokens:  cacheRead,
		CacheWriteTokens: chunk.Usage.CacheCreationInputTokens,
	}})
}

func (p *streamPump) choice(c *streamChoice) bool {
	if reasoning := c.Delta.ReasoningContent + c.Delta.Reasoning; reasoning != "" {
		if quoted, err := json.Marshal(reasoning); err == nil && !p.send(provider.StreamEvent{Kind: provider.KindThinkingDelta, Thinking: quoted}) {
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
	fn := cmp.Or(tc.Function, &deltaToolCallFunc{})
	call := p.calls[tc.Index]
	if call == nil {
		call = &control.ToolUse{}
		p.calls[tc.Index] = call
	}
	call.ID = cmp.Or(tc.ID, call.ID)
	call.Name = cmp.Or(call.Name, fn.Name)
	if call.Name != "" && !slices.Contains(p.started, tc.Index) {
		if !p.send(provider.StreamEvent{Kind: provider.KindToolUseStart, ToolUse: &control.ToolUse{ID: call.ID, Name: call.Name}}) {
			return false
		}
		p.started = append(p.started, tc.Index)
	}
	return fn.Arguments == "" || p.send(provider.StreamEvent{
		Kind:       provider.KindToolUseDelta,
		ToolUseID:  call.ID,
		InputDelta: fn.Arguments,
	})
}

func (p *streamPump) finish(reason string) bool {
	for _, idx := range p.started {
		if !p.send(provider.StreamEvent{Kind: provider.KindToolUseStop, ToolUseID: p.calls[idx].ID}) {
			return false
		}
	}
	p.finished = true
	p.finishReason = cmp.Or(reason, p.finishReason)
	return p.send(provider.StreamEvent{Kind: provider.KindStop, FinishReason: reason})
}

// ErrStreamTruncated is the error event sent when the SSE body ends without [DONE] or a finish_reason.
var ErrStreamTruncated = errors.New("openai: stream ended without a terminal event")

// ErrNoBody is returned when an HTTP response had no body to parse.
var ErrNoBody = errors.New("openai: empty response body")
