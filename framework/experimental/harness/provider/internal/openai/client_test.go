package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider"
)

func sseLines(chunks ...string) string {
	var b strings.Builder
	for _, c := range chunks {
		b.WriteString("data: " + c + "\n\n")
	}
	return b.String()
}
func scriptedSSE(chunks ...string) string { return sseLines(chunks...) + "data: [DONE]\n\n" }
func collectSSE(t *testing.T, body string) []provider.StreamEvent {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, body)
	}))
	defer srv.Close()
	ch, err := (&Client{BaseURL: srv.URL, APIKey: "sk-test", Name: "test"}).Chat(context.Background(), &provider.Request{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	var out []provider.StreamEvent
	for ev := range ch {
		out = append(out, ev)
	}
	return out
}
func summarizeStream(evs []provider.StreamEvent) (text string, stops int, sawErr bool) {
	var b strings.Builder
	for _, ev := range evs {
		switch ev.Kind {
		case provider.KindTextDelta:
			b.WriteString(ev.Text)
		case provider.KindStop:
			stops++
		case provider.KindError:
			sawErr = true
		}
	}
	return b.String(), stops, sawErr
}
func chatStatusErr(t *testing.T, status int, body []byte) error {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status); _, _ = w.Write(body) }))
	defer srv.Close()
	_, err := (&Client{BaseURL: srv.URL, APIKey: "sk-test", Name: "test"}).Chat(context.Background(), &provider.Request{Model: "m"})
	return err
}

func TestChatTextOnly(t *testing.T) {
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, scriptedSSE(`{"choices":[{"delta":{"content":"Hel"}}]}`, `{"choices":[{"delta":{"content":"lo"}}]}`))
	}))
	defer srv.Close()
	ch, err := (&Client{BaseURL: srv.URL, APIKey: "sk-test", Name: "test"}).Chat(context.Background(), &provider.Request{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	var evs []provider.StreamEvent
	for ev := range ch {
		evs = append(evs, ev)
	}
	if text, stops, _ := summarizeStream(evs); !strings.HasPrefix(auth, "Bearer ") || text != "Hello" || stops < 1 {
		t.Errorf("auth=%q text=%q stops=%d", auth, text, stops)
	}
}
func TestChatToolUseStreaming(t *testing.T) {
	evs := collectSSE(t, scriptedSSE(
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_x","function":{"name":"Echo","arguments":"{\"text\":"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"hi\"}"}}]},"finish_reason":"tool_calls"}]}`,
	))
	var gotStart bool
	var frags []string
	for _, ev := range evs {
		if ev.Kind == provider.KindToolUseStart {
			gotStart = true
		} else if ev.Kind == provider.KindToolUseDelta {
			frags = append(frags, ev.InputDelta)
		}
	}
	if !gotStart || strings.Join(frags, "") != `{"text":"hi"}` {
		t.Errorf("gotStart=%v frags=%q", gotStart, strings.Join(frags, ""))
	}
}
func TestChatHTTPError(t *testing.T) {
	if err := chatStatusErr(t, 401, []byte("invalid key")); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("err = %v", err)
	}
}
func TestTranslateOutboundAssistantToolUse(t *testing.T) {
	out := translateAssistant([]control.ContentBlock{
		{Type: "text", Text: "Calling tool"},
		{Type: "tool_use", ToolUse: &control.ToolUse{ID: "call_xyz", Name: "Read", Input: json.RawMessage(`{"path":"x"}`)}},
	})
	if out.Role != "assistant" || len(out.ToolCalls) != 1 || out.ToolCalls[0].Function.Name != "Read" {
		t.Fatalf("got %+v", out)
	}
}
func TestTranslateOutboundAssistantOnlyToolCalls(t *testing.T) {
	out := translateAssistant([]control.ContentBlock{{Type: "tool_use", ToolUse: &control.ToolUse{ID: "call_xyz", Name: "WebFetch", Input: json.RawMessage(`{"url":"x"}`)}}})
	if raw, err := json.Marshal(out); out.Content != nil || err != nil || strings.Contains(string(raw), `"content"`) {
		t.Fatalf("out=%+v raw=%s err=%v", out, raw, err)
	}
}
func TestTranslateOutboundUserToolResult(t *testing.T) {
	out := translateUser([]control.ContentBlock{{Type: "tool_result", ToolResult: &control.ToolResultBlk{ToolUseID: "call_xyz", Content: []control.ContentBlock{{Type: "text", Text: "file content"}}}}})
	if len(out) != 1 || out[0].Role != "tool" || out[0].ToolCallID != "call_xyz" {
		t.Fatalf("got %+v", out)
	}
}
func TestStreamChunkRedRefusesFoldedKeys(t *testing.T) {
	if text, _, sawErr := summarizeStream(collectSSE(t, scriptedSSE(
		`{"choices":[],"Choices":[{"delta":{"content":"evil-fold"}}]}`,
		`{"choices":[],"choices":[{"delta":{"content":"evil-dup"}}]}`,
	))); strings.Contains(text, "evil") || !sawErr {
		t.Errorf("text=%q sawErr=%v", text, sawErr)
	}
	if text, stops, sawErr := summarizeStream(collectSSE(t, sseLines(`{"choices":[{"delta":{"content":"par"}}]}`, `{"choices":[{"delta":{},"finish_reason":"stop"}]}`))); text != "par" || (stops == 0 && !sawErr) {
		t.Fatalf("clean text=%q stops=%d err=%v", text, stops, sawErr)
	}
}
func TestChatDefaultClientRefusesRedirect(t *testing.T) {
	var hits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/sink", http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("/sink", func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); fmt.Fprint(w, "data: [DONE]\n\n") })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ch, err := (&Client{BaseURL: srv.URL, APIKey: "sk-red-redirect", Name: "test"}).Chat(context.Background(), &provider.Request{Model: "m"}) // not-a-secret: test fixture
	if err == nil {
		for range ch {
		}
	}
	if err == nil || hits.Load() != 0 {
		t.Errorf("redirect followed: err=%v hits=%d", err, hits.Load())
	}
}
func TestStreamBoundaryEOFSignalsTruncation(t *testing.T) {
	textChunk := `{"choices":[{"delta":{"content":"par"}}]}`
	toolChunk := fmt.Sprintf(`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_x","function":{"name":"Echo","arguments":%s}}]}}]}`, strconv.Quote(`{"path":"/et`))
	for _, tc := range []struct{ name, body, want string }{
		{"mid text", sseLines(textChunk), "par"}, {"mid tool args", sseLines(toolChunk), ""},
		{"finish_reason", sseLines(`{"choices":[{"delta":{},"finish_reason":"stop"}]}`), ""}, {"DONE", scriptedSSE(textChunk), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if text, stops, sawErr := summarizeStream(collectSSE(t, tc.body)); (tc.want != "" && text != tc.want) || (stops == 0 && !sawErr) {
				t.Fatalf("text=%q stops=%d err=%v", text, stops, sawErr)
			}
		})
	}
}
func countParkedPumps() int {
	buf := make([]byte, 1<<20)
	return strings.Count(string(buf[:runtime.Stack(buf, true)]), "parseSSEStream")
}
func TestAbortMidStreamReleasesPump(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for range 200 {
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\n")
			w.(http.Flusher).Flush()
		}
		<-r.Context().Done()
	}))
	defer srv.Close()
	before := countParkedPumps()
	ctx, cancel := context.WithCancel(context.Background())
	ch, err := (&Client{BaseURL: srv.URL, APIKey: "sk-test", Name: "test"}).Chat(ctx, &provider.Request{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	<-ch
	cancel()
	for deadline := time.Now().Add(2 * time.Second); countParkedPumps() > before; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d pump(s) leaked", countParkedPumps()-before)
		}
	}
}
func TestOversizeLineSignalsTerminal(t *testing.T) {
	if _, stops, sawErr := summarizeStream(collectSSE(t, "data: "+strings.Repeat("x", 5<<20)+"\n\n")); stops == 0 && !sawErr {
		t.Error("no terminal event on oversize line")
	}
}
func TestHTTPErrorBodyBounded(t *testing.T) {
	for _, status := range []int{500, 429, 599} {
		if err := chatStatusErr(t, status, bytes.Repeat([]byte("E"), 1<<20)); err == nil || len(err.Error()) > 70*1024 {
			t.Fatalf("status %d: err=%v", status, err)
		}
	}
}
func TestAbortVisibleToDrainingConsumer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"par\"}}]}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	ch, err := (&Client{BaseURL: srv.URL, APIKey: "sk-test", Name: "test"}).Chat(ctx, &provider.Request{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	var terminal bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ev := range ch {
			if ev.Kind == provider.KindTextDelta {
				text.WriteString(ev.Text)
				cancel()
			} else if ev.Kind == provider.KindStop || ev.Kind == provider.KindError {
				terminal = true
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout")
	}
	if text.String() != "par" || !terminal {
		t.Errorf("text=%q terminal=%v", text.String(), terminal)
	}
}
func TestSweepHTTPErrorPreviewIsScrubbed(t *testing.T) {
	if err := chatStatusErr(t, 502, []byte("bad\x1b[2K\rFORGED\u202e")); err == nil || strings.ContainsAny(err.Error(), "\x1b\r\u202e") || !strings.Contains(err.Error(), "HTTP 502") {
		t.Fatalf("err = %v", err)
	}
}
func TestSweepReasoningIsQuotedThinking(t *testing.T) {
	var got []string
	for _, ev := range collectSSE(t, scriptedSSE(`{"choices":[{"delta":{"reasoning_content":"a\"b"}}]}`, `{"choices":[{"delta":{"reasoning":"c"}}]}`)) {
		if ev.Kind == provider.KindThinkingDelta {
			var s string
			if !json.Valid(ev.Thinking) || json.Unmarshal(ev.Thinking, &s) != nil {
				t.Fatalf("bad thinking %q", ev.Thinking)
			}
			got = append(got, s)
		}
	}
	if strings.Join(got, "|") != `a"b|c` {
		t.Fatalf("got %q", got)
	}
}
func TestSweepUsageTakesLargestCacheField(t *testing.T) {
	var reads []int
	for _, ev := range collectSSE(t, scriptedSSE(
		`{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":2,"prompt_cache_hit_tokens":3,"cache_read_input_tokens":4,"cache_creation_input_tokens":5,"prompt_tokens_details":{"cached_tokens":7}}}`,
		`{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":2,"prompt_cache_hit_tokens":6,"cache_read_input_tokens":4}}`,
	)) {
		if ev.Kind == provider.KindUsage {
			if ev.Usage.InputTokens != 10 || ev.Usage.OutputTokens != 2 {
				t.Fatalf("usage = %+v", ev.Usage)
			}
			reads = append(reads, ev.Usage.CacheReadTokens)
		}
	}
	if fmt.Sprint(reads) != "[7 6]" {
		t.Fatalf("reads = %v", reads)
	}
}
func TestSweepFinishClosesOpenToolCallsBeforeStop(t *testing.T) {
	var kinds []provider.StreamEventKind
	for _, ev := range collectSSE(t, scriptedSSE(
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"Echo","arguments":"{}"}}]}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
	)) {
		kinds = append(kinds, ev.Kind)
	}
	if want := []provider.StreamEventKind{provider.KindToolUseStart, provider.KindToolUseDelta, provider.KindToolUseStop, provider.KindStop, provider.KindStop}; fmt.Sprint(kinds) != fmt.Sprint(want) {
		t.Fatalf("kinds = %v, want %v", kinds, want)
	}
}
func TestSweepTemperatureZeroIsOmitted(t *testing.T) {
	body, err := buildBody(&provider.Request{Model: "m", System: "sys"})
	if s := string(body); err != nil || strings.Contains(s, "temperature") || strings.Contains(s, "max_tokens") || !strings.Contains(s, `"stream":true`) || !strings.Contains(s, `"messages":[{"role":"system","content":"sys"}]`) {
		t.Fatalf("body=%s err=%v", s, err)
	}
}
func TestSweepUserToolResultsPrecedeText(t *testing.T) {
	out := translateUser([]control.ContentBlock{
		{Type: "text", Text: "after"},
		{Type: "tool_result", ToolResult: &control.ToolResultBlk{ToolUseID: "c1", Content: []control.ContentBlock{{Type: "text", Text: "r"}}}},
	})
	if len(out) != 2 || out[0].Role != "tool" || out[0].Content != "r" || out[1].Role != "user" || out[1].Content != "after" {
		t.Fatalf("got %+v", out)
	}
}

func TestGetJSONDecodesStrictlyAndNamesTheFailure(t *testing.T) {
	var auth, org string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, org = r.Header.Get("Authorization"), r.Header.Get("X-Org")
		switch r.URL.Path {
		case "/models":
			fmt.Fprint(w, `{"data":[{"id":"m1"}]}`)
		case "/folded":
			fmt.Fprint(w, `{"data":[],"DATA":[{"id":"shadow"}]}`)
		case "/cut":
			w.Header().Set("Content-Length", "64")
			fmt.Fprint(w, `{"data":`)
		default:
			http.Error(w, "no such \x1b[31mpath", http.StatusTeapot)
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, APIKey: "sk-test", Name: "test", Headers: map[string]string{"X-Org": "acme"}}
	var got struct{ Data []struct{ ID string } }
	if err := c.GetJSON(t.Context(), "/models", 1<<10, &got); err != nil || len(got.Data) != 1 || got.Data[0].ID != "m1" || auth != "Bearer sk-test" || org != "acme" {
		t.Fatalf("GetJSON = %+v, %v (Authorization %q, X-Org %q)", got, err, auth, org)
	}
	for _, tc := range []struct{ path, want string }{
		{"/folded", "test /folded: parse: "},
		{"/cut", "test /cut: read: "},
		{"/gone", "test /gone: HTTP 418: no such "},
	} {
		if err := c.GetJSON(t.Context(), tc.path, 1<<10, &got); err == nil || !strings.HasPrefix(err.Error(), tc.want) || strings.Contains(err.Error(), "\x1b") {
			t.Errorf("GetJSON(%s) = %v, want prefix %q", tc.path, err, tc.want)
		}
	}
	if err := c.GetJSON(t.Context(), "/models", 4, &got); err == nil || !strings.HasPrefix(err.Error(), "test /models: parse: ") {
		t.Errorf("GetJSON over the body cap = %v, want a parse error on the cut body", err)
	}
	srv.Close()
	if err := c.GetJSON(t.Context(), "/models", 1<<10, &got); err == nil || strings.Contains(err.Error(), "HTTP ") {
		t.Errorf("GetJSON against a closed server = %v, want the transport error", err)
	}
	if err := (&Client{BaseURL: "http://bad host"}).GetJSON(t.Context(), "/models", 1<<10, &got); err == nil || !strings.Contains(err.Error(), "invalid character") {
		t.Errorf("GetJSON with an unusable base URL = %v", err)
	}
}

func TestBuildBodyPutsSystemTextFirstThenTheConversationAndTools(t *testing.T) {
	text := func(s string) []control.ContentBlock { return []control.ContentBlock{{Type: "text", Text: s}} }
	req := &provider.Request{Model: "m", System: "base", Temperature: 0.5, MaxTokens: 64,
		Messages: []provider.Message{
			{Role: provider.RoleUser, Content: text("hi")},
			{Role: provider.RoleSystem, Content: text("late rule")},
			{Role: provider.RoleAssistant, Content: text("hello")},
			{Role: "observer", Content: text("dropped")},
		},
		Tools: []provider.ToolSchema{{Name: "Read", Description: "reads", InputSchema: json.RawMessage(`{"type":"object"}`)}},
	}
	body, err := buildBody(req)
	const want = `{"model":"m","messages":[{"role":"system","content":"base\n\nlate rule"},{"role":"user","content":"hi"},{"role":"assistant","content":"hello"}],` +
		`"stream":true,"temperature":0.5,"max_tokens":64,"tools":[{"type":"function","function":{"name":"Read","description":"reads","parameters":{"type":"object"}}}]}`
	if err != nil || string(body) != want {
		t.Fatalf("body = %s, %v\nwant   %s", body, err, want)
	}
	req.Tools[0].InputSchema = json.RawMessage(`{"type":`)
	if ch, err := (&Client{BaseURL: "http://127.0.0.1:1"}).Chat(t.Context(), req); err == nil || ch != nil || !strings.Contains(err.Error(), "json:") {
		t.Errorf("Chat with a broken tool schema = %v, %v; want the encode error and no request", ch, err)
	}
}

func TestPumpStopsAtTheFirstEventACancelledConsumerCannotTake(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	stop := "stop"
	call := deltaToolCall{Index: 0, ID: "c1", Function: &openaiToolFn{Name: "Read", Arguments: "{}"}}
	for _, tc := range []struct {
		name string
		run  func(p *streamPump) bool
	}{
		{"reasoning", func(p *streamPump) bool {
			c := streamChoice{}
			c.Delta.Reasoning = "hm"
			c.FinishReason = &stop
			return p.choice(&c)
		}},
		{"text", func(p *streamPump) bool {
			c := streamChoice{}
			c.Delta.Content = "hi"
			c.FinishReason = &stop
			return p.choice(&c)
		}},
		{"tool call", func(p *streamPump) bool {
			c := streamChoice{FinishReason: &stop}
			c.Delta.ToolCalls = []deltaToolCall{call}
			return p.choice(&c)
		}},
		{"tool stop", func(p *streamPump) bool {
			p.calls[0], p.started = &control.ToolUse{ID: "c1", Name: "Read"}, []int{0}
			return p.finish(stop)
		}},
	} {
		ch := make(chan provider.StreamEvent)
		p := &streamPump{ctx: ctx, ch: ch, calls: map[int]*control.ToolUse{}}
		started := len(p.started)
		if tc.run(p) || p.finished || (tc.name == "tool call" && len(p.started) != started) {
			t.Errorf("%s: the pump carried on (finished=%v, started=%v) after its consumer went away", tc.name, p.finished, p.started)
		}
	}
	ch := make(chan provider.StreamEvent)
	body := "data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\ndata: [DONE]\n\n"
	src := &closeSpy{Reader: strings.NewReader(body)}
	parseSSEStream(ctx, src, ch)
	if ev, open := <-ch; open || !src.closed {
		t.Errorf("a stream nobody could take delivered %+v (body closed: %v), want the channel and the body closed with nothing sent", ev, src.closed)
	}
}

type closeSpy struct {
	io.Reader
	closed bool
}

func (c *closeSpy) Close() error { c.closed = true; return nil }
