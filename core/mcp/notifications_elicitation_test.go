package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
)

type revocableUser struct{}

func (revocableUser) GetID() string { return "u1" }

type mcpTestError string

func (e mcpTestError) Error() string { return string(e) }

var (
	errGateTest  = mcpTestError("module disabled")
	formCaps     = map[string]any{"elicitation": map[string]any{"form": map[string]any{}}}
	formCapsBoth = map[string]any{
		"elicitation": map[string]any{"form": map[string]any{}},
		"extensions":  map[string]any{extendedFormCapability: map[string]any{"form": map[string]any{}}},
	}
	formArgs = map[string]any{"project": "a"}
)

func formFixture(extended bool) FormConfig {
	return FormConfig{
		Key: "details", Message: "Enter a project code", Extended: extended,
		Secret: []byte(strings.Repeat("s", 32)), Principal: "alice",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"code": map[string]any{"type": "string"},
				"note": map[string]any{"type": "string"},
			},
			"required": []string{"code"}, "additionalProperties": false,
		},
		Validate: func(v map[string]any) error {
			if v["code"] != "demo" {
				return errors.New("invalid code")
			}
			return nil
		},
	}
}

func formServer(t *testing.T, cfg FormConfig, tools ...string) *Server {
	t.Helper()
	if len(tools) == 0 {
		tools = []string{"form"}
	}
	s := NewServer()
	for _, name := range tools {
		if err := s.RegisterTool(name, name, map[string]any{"type": "object"}, func(ctx context.Context, _ map[string]any) (any, error) {
			answer, pending, err := ElicitForm(ctx, cfg)
			if err != nil || pending != nil {
				return pending, err
			}
			return ToolResult{Content: []Content{TextContent(answer.Action)}}, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func formCallOn(t *testing.T, s *Server, tool string, caps map[string]any, state string, answers any, args map[string]any) map[string]any {
	t.Helper()
	p := map[string]any{"name": tool, "arguments": args, "_meta": map[string]any{MetaProtocolVersion: LatestProtocolVersion, MetaClientCapabilities: caps}}
	if state != "" {
		p["requestState"] = state
	}
	if answers != nil {
		p["inputResponses"] = answers
	}
	raw, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": p})
	if err != nil {
		t.Fatal(err)
	}
	return handleJSON(t, s, string(raw))
}

func formRequest(t *testing.T, s *Server, caps map[string]any, state string, answers any, args map[string]any) map[string]any {
	t.Helper()
	return formCallOn(t, s, "form", caps, state, answers, args)
}

func formAccept(key string, content any) map[string]any {
	return map[string]any{key: map[string]any{"action": "accept", "content": content}}
}

func formState(t *testing.T, out map[string]any) string {
	t.Helper()
	r, _ := out["result"].(map[string]any)
	state, ok := r["requestState"].(string)
	if r["resultType"] != "input_required" || !ok || state == "" {
		t.Fatalf("not a pending form: %v", out)
	}
	return state
}

func formText(t *testing.T, out map[string]any) string {
	t.Helper()
	r, _ := out["result"].(map[string]any)
	content, _ := r["content"].([]any)
	if r["resultType"] != "complete" || len(content) != 1 {
		t.Fatalf("not complete: %v", out)
	}
	text, _ := content[0].(map[string]any)["text"].(string)
	return text
}

func TestFormContinuation(t *testing.T) {
	s := formServer(t, formFixture(false))
	token := formState(t, formRequest(t, s, formCaps, "", nil, formArgs))
	if strings.Contains(token, "alice") {
		t.Fatalf("state leaks principal: %s", token)
	}
	answers := formAccept("details", map[string]any{"code": "demo"})
	if got := formText(t, formRequest(t, s, formCaps, token, answers, formArgs)); got != "accept" {
		t.Fatalf("answer=%q", got)
	}
	for _, state := range []string{"", token + "x", "x" + token, token[:len(token)-1]} {
		if errCode(formRequest(t, s, formCaps, state, answers, formArgs)) != ErrInvalidParams {
			t.Fatalf("accepted state %q", state)
		}
	}
	if errCode(formRequest(t, s, formCaps, token, answers, map[string]any{"project": "b"})) != ErrInvalidParams {
		t.Fatal("accepted different args")
	}
	if errCode(formRequest(t, s, formCaps, token, formAccept("details", map[string]any{"code": "no"}), formArgs)) != ErrInvalidParams {
		t.Fatal("accepted validator-refused answer")
	}
	if got := formText(t, formRequest(t, s, formCaps, token, map[string]any{"details": map[string]any{"action": "cancel"}}, formArgs)); got != "cancel" {
		t.Fatalf("cancel=%q", got)
	}
}

func TestFormAsksAgainWithoutItsAnswer(t *testing.T) {
	s := formServer(t, formFixture(false))
	token := formState(t, formRequest(t, s, formCaps, "", nil, formArgs))
	for _, answers := range []any{nil, map[string]any{}, map[string]any{"other": map[string]any{"action": "accept"}}} {
		if got := formState(t, formRequest(t, s, formCaps, token, answers, formArgs)); got != token {
			t.Fatalf("different state for %v", answers)
		}
	}
	answers := formAccept("details", map[string]any{"code": "demo"})
	answers["other"] = map[string]any{"action": "decline"}
	if got := formText(t, formRequest(t, s, formCaps, token, answers, formArgs)); got != "accept" {
		t.Fatalf("answer beside unknown key=%q", got)
	}
}

func TestFormRefusesClientWithoutFormCapability(t *testing.T) {
	s := formServer(t, formFixture(false))
	for name, caps := range map[string]map[string]any{
		"no capabilities":     nil,
		"no elicitation":      {"sampling": map[string]any{}},
		"url mode only":       {"elicitation": map[string]any{"url": map[string]any{}}},
		"elicitation not obj": {"elicitation": true},
		"form not object":     {"elicitation": map[string]any{"form": true}},
	} {
		out := formRequest(t, s, caps, "", nil, formArgs)
		data, _ := out["error"].(map[string]any)["data"].(map[string]any)
		req, _ := data["requiredCapabilities"].(map[string]any)
		el, _ := req["elicitation"].(map[string]any)
		if _, ok := el["form"]; errCode(out) != ErrMissingRequiredClientCapability || !ok {
			t.Fatalf("%s: %v", name, out)
		}
	}
	formState(t, formRequest(t, s, map[string]any{"elicitation": map[string]any{}}, "", nil, formArgs))
	formState(t, formRequest(t, s, formCaps, "", nil, formArgs))
}

func TestExtendedFormCapabilityAndWire(t *testing.T) {
	s := formServer(t, formFixture(true))
	out := formRequest(t, s, formCaps, "", nil, map[string]any{})
	required := out["error"].(map[string]any)["data"].(map[string]any)["requiredCapabilities"].(map[string]any)
	if errCode(out) != ErrMissingRequiredClientCapability || required["extensions"].(map[string]any)[extendedFormCapability] == nil {
		t.Fatalf("missing extension=%v", out)
	}
	r := formRequest(t, s, formCapsBoth, "", nil, map[string]any{})["result"].(map[string]any)
	params := r["inputRequests"].(map[string]any)["details"].(map[string]any)["params"].(map[string]any)
	if len(params["requestedSchema"].(map[string]any)["properties"].(map[string]any)) != 0 ||
		params["_meta"].(map[string]any)[extendedFormCapability].(map[string]any)["requestedSchema"] == nil {
		t.Fatalf("extended wire=%v", params)
	}
	if errCode(handleJSON(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"form","arguments":{}}}`)) != ErrMissingRequiredClientCapability {
		t.Fatal("legacy should refuse")
	}
}

func TestFormAnswerValidatedAgainstSchema(t *testing.T) {
	cfg := formFixture(false)
	cfg.Validate = func(map[string]any) error { return nil }
	s := formServer(t, cfg)
	token := formState(t, formRequest(t, s, formCaps, "", nil, formArgs))
	for name, content := range map[string]map[string]any{
		"extra property": {"code": "demo", "extra": "x"},
		"wrong type":     {"code": 5},
		"missing code":   {"note": "x"},
	} {
		if errCode(formRequest(t, s, formCaps, token, formAccept("details", content), formArgs)) != ErrInvalidParams {
			t.Fatalf("%s accepted", name)
		}
	}
	if got := formText(t, formRequest(t, s, formCaps, token, formAccept("details", map[string]any{"code": "x"}), formArgs)); got != "accept" {
		t.Fatalf("valid=%q", got)
	}
}

func TestFormStateBindsEveryField(t *testing.T) {
	base := formFixture(false)
	token := formState(t, formCallOn(t, formServer(t, base), "form", formCapsBoth, "", nil, formArgs))
	answer := func(cfg FormConfig) any { return formAccept(cfg.Key, map[string]any{"code": "demo"}) }
	if got := formText(t, formCallOn(t, formServer(t, base), "form", formCapsBoth, token, answer(base), formArgs)); got != "accept" {
		t.Fatalf("control=%q", got)
	}
	for _, tc := range []struct {
		name, tool string
		args       map[string]any
		edit       func(*FormConfig)
	}{
		{name: "tool", tool: "other"},
		{name: "arguments", args: map[string]any{"project": "b"}},
		{name: "no arguments", args: map[string]any{}},
		{name: "principal", edit: func(c *FormConfig) { c.Principal = "bob" }},
		{name: "key", edit: func(c *FormConfig) { c.Key = "other" }},
		{name: "message", edit: func(c *FormConfig) { c.Message = "Enter another code" }},
		{name: "schema", edit: func(c *FormConfig) {
			c.Schema = map[string]any{"type": "object", "properties": map[string]any{"code": map[string]any{"type": "string"}}}
		}},
		{name: "extended", edit: func(c *FormConfig) { c.Extended = true }},
		{name: "secret", edit: func(c *FormConfig) { c.Secret = []byte(strings.Repeat("t", 32)) }},
	} {
		cfg, tool, args := base, "form", formArgs
		if tc.edit != nil {
			tc.edit(&cfg)
		}
		if tc.tool != "" {
			tool = tc.tool
		}
		if tc.args != nil {
			args = tc.args
		}
		if out := formCallOn(t, formServer(t, cfg, "form", "other"), tool, formCapsBoth, token, answer(cfg), args); errCode(out) != ErrInvalidParams {
			t.Fatalf("%s accepted foreign state: %v", tc.name, out)
		}
	}
}

func TestFormConfigRefused(t *testing.T) {
	for name, edit := range map[string]func(*FormConfig){
		"short secret":  func(c *FormConfig) { c.Secret = c.Secret[:31] },
		"no principal":  func(c *FormConfig) { c.Principal = "" },
		"bad principal": func(c *FormConfig) { c.Principal = "alice\xff" },
		"no validator":  func(c *FormConfig) { c.Validate = nil },
		"array schema":  func(c *FormConfig) { c.Schema = map[string]any{"type": "array"} },
		"no schema":     func(c *FormConfig) { c.Schema = nil },
		"no key":        func(c *FormConfig) { c.Key = "" },
		"long key":      func(c *FormConfig) { c.Key = strings.Repeat("k", 129) },
		"blank message": func(c *FormConfig) { c.Message = " \t" },
		"short TTL":     func(c *FormConfig) { c.TTL = time.Second - time.Millisecond },
		"negative TTL":  func(c *FormConfig) { c.TTL = -time.Minute },
		"long TTL":      func(c *FormConfig) { c.TTL = 15*time.Minute + time.Second },
		"very long TTL": func(c *FormConfig) { c.TTL = 24 * time.Hour },
		"no secret":     func(c *FormConfig) { c.Secret = nil },
	} {
		cfg := formFixture(false)
		edit(&cfg)
		if out := formRequest(t, formServer(t, cfg), formCaps, "", nil, formArgs); errCode(out) != ErrInternalError {
			t.Fatalf("%s served form: %v", name, out)
		}
	}
	for name, edit := range map[string]func(*FormConfig){
		"32-byte secret": func(*FormConfig) {},
		"128-byte key":   func(c *FormConfig) { c.Key = strings.Repeat("k", 128) },
		"1s TTL":         func(c *FormConfig) { c.TTL = time.Second },
		"15m TTL":        func(c *FormConfig) { c.TTL = 15 * time.Minute },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := formFixture(false)
			edit(&cfg)
			formState(t, formRequest(t, formServer(t, cfg), formCaps, "", nil, formArgs))
		})
	}
}

func TestFormStateExpiry(t *testing.T) {
	for _, tc := range []struct{ ttl, want time.Duration }{{0, 5 * time.Minute}, {time.Second, time.Second}, {15 * time.Minute, 15 * time.Minute}} {
		cfg := formFixture(false)
		cfg.TTL = tc.ttl
		before := time.Now().Unix()
		token := formState(t, formRequest(t, formServer(t, cfg), formCaps, "", nil, formArgs))
		after := time.Now().Unix()
		exp, err := strconv.ParseInt(strings.SplitN(token, ".", 2)[0], 10, 64)
		if want := int64(tc.want / time.Second); err != nil || exp < before+want || exp > after+want {
			t.Fatalf("TTL %v: exp=%d err=%v", tc.ttl, exp, err)
		}
	}
	key, now := []byte(strings.Repeat("s", 32)), time.Now().Unix()
	if verifyForm(key, []byte("binding"), signForm(key, []byte("binding"), now), now) || !verifyForm(key, []byte("binding"), signForm(key, []byte("binding"), now+1), now) {
		t.Fatal("expiry boundary check failed")
	}
	mac := strings.SplitN(signForm(key, []byte("binding"), now+60), ".", 2)[1]
	for _, state := range []string{"+" + strconv.FormatInt(now+60, 10), "0" + strconv.FormatInt(now+60, 10)} {
		if verifyForm(key, []byte("binding"), state+"."+mac, now) {
			t.Fatalf("accepted non-canonical expiry %q", state)
		}
	}
}

func TestFormAnswerShapeRefused(t *testing.T) {
	s := formServer(t, formFixture(false))
	token := formState(t, formRequest(t, s, formCaps, "", nil, formArgs))
	answer := func(v any) any { return map[string]any{"details": v} }
	for name, answers := range map[string]any{
		"decline with content":    answer(map[string]any{"action": "decline", "content": map[string]any{"code": "demo"}}),
		"cancel with content":     answer(map[string]any{"action": "cancel", "content": map[string]any{}}),
		"cancel with null":        answer(map[string]any{"action": "cancel", "content": nil}),
		"unknown action":          answer(map[string]any{"action": "maybe", "content": map[string]any{"code": "demo"}}),
		"missing action":          answer(map[string]any{"content": map[string]any{"code": "demo"}}),
		"accept without content":  answer(map[string]any{"action": "accept"}),
		"accept with null":        answer(map[string]any{"action": "accept", "content": nil}),
		"accept with array":       answer(map[string]any{"action": "accept", "content": []any{"demo"}}),
		"answer not an object":    answer("accept"),
		"responses not an object": []any{"details"},
		"over 64 KiB":             formAccept("details", map[string]any{"code": "demo", "note": strings.Repeat("a", 64<<10)}),
	} {
		if out := formRequest(t, s, formCaps, token, answers, formArgs); errCode(out) != ErrInvalidParams {
			t.Fatalf("%s: %v", name, out)
		}
	}
	if errCode(formRequest(t, s, formCaps, "", formAccept("details", map[string]any{"code": "demo"}), formArgs)) != ErrInvalidParams {
		t.Fatal("accepted answer without state")
	}
	if got := formText(t, formRequest(t, s, formCaps, token, formAccept("details", map[string]any{"code": "demo", "note": strings.Repeat("a", 60<<10)}), formArgs)); got != "accept" {
		t.Fatalf("60 KiB answer=%q", got)
	}
	loose := formFixture(false)
	loose.Schema, loose.Validate = map[string]any{"type": "object"}, func(map[string]any) error { return nil }
	ls := formServer(t, loose)
	lt := formState(t, formRequest(t, ls, formCaps, "", nil, formArgs))
	if out := formRequest(t, ls, formCaps, lt, answer(map[string]any{"action": "accept"}), formArgs); errCode(out) != ErrInvalidParams {
		t.Fatalf("accept without content: %v", out)
	}
	if got := formText(t, formRequest(t, ls, formCaps, lt, formAccept("details", map[string]any{}), formArgs)); got != "accept" {
		t.Fatalf("empty accept=%q", got)
	}
	if got := formText(t, formRequest(t, s, formCaps, token, answer(map[string]any{"action": "decline"}), formArgs)); got != "decline" {
		t.Fatalf("decline=%q", got)
	}
}

func nestedFormServer(t *testing.T, cfg FormConfig, deleted *[]any, nestedSupports *bool) *Server {
	t.Helper()
	s := NewServer()
	reg := func(name string, h func(context.Context, map[string]any) (any, error)) {
		if err := s.RegisterTool(name, name, map[string]any{"type": "object"}, h); err != nil {
			t.Fatal(err)
		}
	}
	reg("delete", func(ctx context.Context, args map[string]any) (any, error) {
		*nestedSupports = *nestedSupports || SupportsForm(ctx, false)
		answer, pending, err := ElicitForm(ctx, cfg)
		if err != nil || pending != nil {
			return pending, err
		}
		*deleted = append(*deleted, args["id"])
		return ToolResult{Content: []Content{TextContent(answer.Action)}}, nil
	})
	reg("echo", func(context.Context, map[string]any) (any, error) {
		return ToolResult{Content: []Content{TextContent("echo")}}, nil
	})
	batch := func(tool string) func(context.Context, map[string]any) (any, error) {
		return func(ctx context.Context, _ map[string]any) (any, error) {
			var last any
			for _, id := range []float64{1, 2} {
				out, err := s.CallTool(ctx, tool, map[string]any{"id": id})
				if _, pending := out.(formPending); err != nil || pending {
					return out, err
				}
				last = out
			}
			return last, nil
		}
	}
	reg("batch", batch("delete"))
	reg("batchEcho", batch("echo"))
	return s
}

func TestNestedCallCannotAskForm(t *testing.T) {
	cfg := formFixture(false)
	var deleted []any
	var nestedSupports bool
	s := nestedFormServer(t, cfg, &deleted, &nestedSupports)
	answer, none := formAccept(cfg.Key, map[string]any{"code": "demo"}), map[string]any{}
	first := formCallOn(t, s, "batch", formCaps, "", nil, none)
	if r, ok := first["result"].(map[string]any); ok && r["resultType"] == "input_required" {
		state, _ := r["requestState"].(string)
		formCallOn(t, s, "batch", formCaps, state, answer, none)
		t.Fatalf("nested call asked form; deleted %v", deleted)
	}
	if errCode(first) != ErrInternalError || len(deleted) != 0 || nestedSupports {
		t.Fatalf("nested=%v deleted=%v supports=%v", first, deleted, nestedSupports)
	}
	if got := formText(t, formCallOn(t, s, "batchEcho", formCaps, "", nil, none)); got != "echo" {
		t.Fatalf("batchEcho=%q", got)
	}
	direct := map[string]any{"id": float64(1)}
	state := formState(t, formCallOn(t, s, "delete", formCaps, "", nil, direct))
	if got := formText(t, formCallOn(t, s, "delete", formCaps, state, answer, direct)); got != "accept" || len(deleted) != 1 {
		t.Fatalf("direct=%q deleted=%v", got, deleted)
	}
}

func TestElicitFormCanceledContext(t *testing.T) {
	meta, _ := json.Marshal(map[string]any{MetaClientCapabilities: formCaps})
	ctx := context.WithValue(context.WithValue(context.Background(), modernKey{}, true), formCallKey{}, formCall{name: "form", args: json.RawMessage("{}"), meta: meta, depth: 1})
	if !SupportsForm(ctx, false) {
		t.Fatal("test context does not support forms")
	}
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	if answer, pending, err := ElicitForm(ctx, formFixture(false)); !errors.Is(err, context.Canceled) || answer != nil || pending != nil {
		t.Fatalf("answer=%v pending=%v err=%v", answer, pending, err)
	}
}

func TestFormStateBindsArgumentsBeforeHandlerMutation(t *testing.T) {
	cfg := formFixture(false)
	s := NewServer()
	_ = s.RegisterTool("form", "form", map[string]any{"type": "object"}, func(ctx context.Context, args map[string]any) (any, error) {
		delete(args, "project")
		args["nested"].(map[string]any)["items"].([]any)[0] = "normalized"
		answer, pending, err := ElicitForm(ctx, cfg)
		if err != nil || pending != nil {
			return pending, err
		}
		return ToolResult{Content: []Content{TextContent(answer.Action)}}, nil
	})
	mkArgs := func(project, item string) map[string]any {
		return map[string]any{"project": project, "nested": map[string]any{"items": []any{item}}}
	}
	orig := mkArgs("a", "x")
	state := formState(t, formRequest(t, s, formCaps, "", nil, orig))
	answer := formAccept(cfg.Key, map[string]any{"code": "demo"})
	if got := formText(t, formRequest(t, s, formCaps, state, answer, orig)); got != "accept" {
		t.Fatalf("original args=%q", got)
	}
	for _, args := range []map[string]any{mkArgs("b", "x"), mkArgs("a", "y")} {
		if out := formRequest(t, s, formCaps, state, answer, args); errCode(out) != ErrInvalidParams {
			t.Fatalf("foreign args accepted: %v", out)
		}
	}
}

func streamSSEEvents(t *testing.T, body io.Reader) <-chan sseEvent {
	t.Helper()
	out := make(chan sseEvent, 8)
	go func() {
		defer close(out)
		br := bufio.NewReader(body)
		var ev sseEvent
		var data []string
		dispatch := func() {
			if ev.event != "" || len(data) > 0 {
				out <- sseEvent{event: ev.event, data: strings.Join(data, "\n")}
			}
			ev, data = sseEvent{}, nil
		}
		for {
			line, err := br.ReadString('\n')
			trimmed := strings.TrimRight(line, "\r\n")
			switch {
			case trimmed == "":
				dispatch()
			case strings.HasPrefix(trimmed, "event:"):
				ev.event = strings.TrimSpace(strings.TrimPrefix(trimmed, "event:"))
			case strings.HasPrefix(trimmed, "data:"):
				data = append(data, strings.TrimPrefix(strings.TrimPrefix(trimmed, "data:"), " "))
			}
			if err != nil {
				dispatch()
				return
			}
		}
	}()
	return out
}

func awaitSSE(t *testing.T, events <-chan sseEvent, what string) sseEvent {
	t.Helper()
	select {
	case ev, ok := <-events:
		if !ok {
			t.Fatalf("stream closed waiting for %s", what)
		}
		return ev
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		return sseEvent{}
	}
}

func expectNoSSE(t *testing.T, events <-chan sseEvent, what string) {
	t.Helper()
	select {
	case ev, ok := <-events:
		if ok {
			t.Errorf("SECURITY: [disclosure] unexpected %s: %+v", what, ev)
		}
	case <-time.After(300 * time.Millisecond):
	}
}

func openStream(t *testing.T, ts *httptest.Server, auth bool) <-chan sseEvent {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/mcp", nil)
	req.Header.Set("Accept", "text/event-stream")
	if auth {
		req.Header.Set("Authorization", "Bearer t")
	}
	resp, err := ts.Client().Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET stream err=%v status=%v", err, resp)
	}
	t.Cleanup(func() { resp.Body.Close() })
	events := streamSSEEvents(t, resp.Body)
	if ev := awaitSSE(t, events, "initial endpoint event"); ev.event != "endpoint" {
		t.Errorf("first event=%q want endpoint", ev.event)
	}
	return events
}

func postMCP(t *testing.T, ts *httptest.Server, auth bool, body string) Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if auth {
		req.Header.Set("Authorization", "Bearer t")
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out Response
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func decodeNotification(t *testing.T, ev sseEvent) (string, string) {
	t.Helper()
	if ev.event != "message" {
		t.Fatalf("event=%q want message", ev.event)
	}
	var msg struct {
		Method string `json:"method"`
		Params struct {
			URI string `json:"uri"`
		} `json:"params"`
	}
	if err := json.Unmarshal([]byte(ev.data), &msg); err != nil {
		t.Fatalf("not JSON-RPC: %v (%q)", err, ev.data)
	}
	return msg.Method, msg.Params.URI
}

func sseRegistryCount(s *Server) int {
	s.sseMu.Lock()
	defer s.sseMu.Unlock()
	return len(s.sseSubs)
}

func waitForSubscribers(t *testing.T, s *Server, want int) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		if sseRegistryCount(s) == want {
			return
		}
	}
	t.Fatalf("subscriber count never reached %d", want)
}

func newNotificationServer(t *testing.T, s *Server) *httptest.Server {
	t.Helper()
	h := s.ServeSSE("/mcp")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			r = r.WithContext(authed(r.Context()))
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts
}

func resourceSubsSnapshot(s *Server) map[string]int {
	s.sseMu.Lock()
	defer s.sseMu.Unlock()
	out := make(map[string]int, len(s.resourceSubs))
	for k, v := range s.resourceSubs {
		out[k] = v
	}
	return out
}

func TestTenantChangeClosesStream(t *testing.T) {
	var current atomic.Value
	current.Store("tenant-a")
	s := NewServer()
	h := s.ServeSSE("/mcp")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := handler.SetTenantID(handler.SetUser(r.Context(), revocableUser{}), current.Load().(string))
		ctx = handler.WithPrincipalCheck(ctx, func(ctx context.Context) (context.Context, bool) {
			return handler.SetTenantID(ctx, current.Load().(string)), true
		})
		h.ServeHTTP(w, r.WithContext(ctx))
	}))
	t.Cleanup(ts.Close)
	events := openStream(t, ts, false)
	waitForSubscribers(t, s, 1)
	s.NotifyToolsListChanged()
	if ev := awaitSSE(t, events, "list_changed"); ev.event != "message" {
		t.Fatalf("event=%q", ev.event)
	}
	current.Store("tenant-b")
	s.NotifyToolsListChanged()
	select {
	case ev, ok := <-events:
		if ok {
			t.Fatalf("SECURITY: [tenant] received %+v after tenant move", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("stream stayed open after tenant move")
	}
}

func checkSSEGlobalBound(t *testing.T, perCallerCap int) {
	t.Helper()
	s := NewServer()
	s.SetSSESeatCap(perCallerCap)
	var first *sseSubscriber
	for i := range 1024 {
		sub, ok := s.addSSESubscriber(context.Background(), fmt.Sprintf("2001:db8::%x", i))
		if !ok {
			t.Fatalf("subscriber %d rejected before limit", i)
		}
		if first == nil {
			first = sub
		}
	}
	if _, ok := s.addSSESubscriber(context.Background(), "one-more-host"); ok {
		t.Fatal("exceeded global subscriber bound")
	}
	req := httptest.NewRequest(http.MethodGet, "/mcp", nil)
	req.Header.Set("Accept", "text/event-stream")
	req.RemoteAddr = "[2001:db8:1::1]:1234"
	rec := httptest.NewRecorder()
	s.ServeSSE("/mcp").ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("wire status=%d want 429", rec.Code)
	}
	s.removeSSESubscriber(first)
	if _, ok := s.addSSESubscriber(context.Background(), "replacement-host"); !ok {
		t.Fatal("released capacity not reusable")
	}
}

func TestSSEGlobalSubscriberBound(t *testing.T) {
	for _, perCallerCap := range []int{0, -1} {
		t.Run(fmt.Sprint(perCallerCap), func(t *testing.T) { checkSSEGlobalBound(t, perCallerCap) })
	}
}

func TestRevokedPrincipalClosesStream(t *testing.T) {
	var revoked atomic.Bool
	s := NewServer()
	s.SetGate(func(ctx context.Context) error {
		if _, ok := handler.GetUser(ctx); !ok {
			return fmt.Errorf("authentication required")
		}
		return nil
	})
	h := s.ServeSSE("/mcp")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := handler.WithPrincipalCheck(handler.SetUser(r.Context(), revocableUser{}), func(ctx context.Context) (context.Context, bool) {
			return ctx, !revoked.Load()
		})
		h.ServeHTTP(w, r.WithContext(ctx))
	}))
	t.Cleanup(ts.Close)
	events := openStream(t, ts, false)
	waitForSubscribers(t, s, 1)
	s.NotifyToolsListChanged()
	if ev := awaitSSE(t, events, "before revoke"); ev.event != "message" {
		t.Fatalf("event=%q", ev.event)
	}
	revoked.Store(true)
	s.NotifyToolsListChanged()
	select {
	case ev, ok := <-events:
		if ok {
			t.Fatalf("SECURITY: [revocation] received %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("revoked stream stayed open")
	}
}

func TestRegisterFiresListChangedOnStream(t *testing.T) {
	s := NewServer()
	events := openStream(t, newNotificationServer(t, s), false)
	waitForSubscribers(t, s, 1)
	for _, step := range []struct {
		name     string
		register func()
		method   string
	}{
		{"tool", func() { mustRegisterOpen(t, s, "late_tool") }, "notifications/tools/list_changed"},
		{"resource", func() { mustRegisterResource(t, s, "docs://late", "Late") }, "notifications/resources/list_changed"},
		{"prompt", func() { mustRegisterPrompt(t, s, "late_prompt", noopPrompt) }, "notifications/prompts/list_changed"},
		{"template", func() { mustRegisterTemplate(t, s, "docs://late/{id}", "Late") }, "notifications/resources/list_changed"},
	} {
		step.register()
		if method, uri := decodeNotification(t, awaitSSE(t, events, step.name)); method != step.method || uri != "" {
			t.Errorf("%s fired %q uri=%q, want %q", step.name, method, uri, step.method)
		}
	}
}

func TestGatedResourceUpdatedRespectsGate(t *testing.T) {
	s := NewServer()
	_ = s.RegisterResource("secret://books", "Books", "text/csv",
		func(context.Context) (ResourceContents, error) {
			return ResourceContents{Text: "id,amount\n1,49.00"}, nil
		},
		WithResourceGate(requireUser))
	ts := newNotificationServer(t, s)
	authedEvents, anonEvents := openStream(t, ts, true), openStream(t, ts, false)
	waitForSubscribers(t, s, 2)
	if resp := postMCP(t, ts, true, `{"jsonrpc":"2.0","id":1,"method":"resources/subscribe","params":{"uri":"secret://books"}}`); resp.Error != nil {
		t.Fatal(resp.Error)
	}
	s.NotifyResourceUpdated("secret://books")
	if method, uri := decodeNotification(t, awaitSSE(t, authedEvents, "gated update")); method != "notifications/resources/updated" || uri != "secret://books" {
		t.Fatalf("got %q %q", method, uri)
	}
	expectNoSSE(t, anonEvents, "gated update on anon stream")
}

func TestServerGateRefusedAtConnectHoldsNoSeat(t *testing.T) {
	s := NewServer()
	s.SetGate(requireUser)
	ts := newNotificationServer(t, s)
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/mcp", nil)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || sseRegistryCount(s) != 0 {
		t.Fatalf("status=%d held=%d", resp.StatusCode, sseRegistryCount(s))
	}
	mustRegisterOpen(t, s, "public_tool")
	s.NotifyToolsListChanged()
	io.Copy(io.Discard, resp.Body)
}

func drainNonBlocking[T any](ch <-chan T) int {
	n := 0
	for {
		select {
		case <-ch:
			n++
		default:
			return n
		}
	}
}

func TestStalledSubscriberDroppedNotBlocking(t *testing.T) {
	s := NewServer()
	stalled, _ := s.addSSESubscriber(context.Background(), "test")
	live, _ := s.addSSESubscriber(context.Background(), "test2")
	const sends = sseSubBufferSize + 5
	received, done := 0, make(chan struct{})
	go func() {
		defer close(done)
		for range sends {
			s.NotifyToolsListChanged()
			received += drainNonBlocking(live.ch)
		}
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("SECURITY: [liveness] publisher blocked")
	}
	for range sseSubBufferSize {
		select {
		case _, ok := <-stalled.ch:
			if !ok {
				t.Fatal("stalled closed early")
			}
		default:
			t.Fatal("stalled drained early")
		}
	}
	if _, ok := <-stalled.ch; ok {
		t.Error("stalled subscriber not closed")
	}
	if received += drainNonBlocking(live.ch); received != sends {
		t.Errorf("live received %d/%d", received, sends)
	}
}

func TestDisconnectUnregistersSubscriber(t *testing.T) {
	s := NewServer()
	ts := newNotificationServer(t, s)
	resp, err := ts.Client().Get(ts.URL + "/mcp")
	if err != nil {
		t.Fatal(err)
	}
	waitForSubscribers(t, s, 1)
	resp.Body.Close()
	waitForSubscribers(t, s, 0)
}

func TestServerGateClosesResourceSubscribe(t *testing.T) {
	s := NewServer()
	s.SetGate(requireUser)
	for _, method := range []string{"resources/subscribe", "resources/unsubscribe"} {
		if resp := callRawParams(s, method, `{"uri":"x://y"}`); resp.Error == nil {
			t.Errorf("SECURITY: [authz] gate skipped %s", method)
		}
	}
	if resp := s.HandleRequest(authed(context.Background()), Request{JSONRPC: "2.0", ID: 3, Method: "resources/subscribe", Params: json.RawMessage(`{"uri":"x://y"}`)}); resp.Error != nil {
		t.Errorf("authed subscribe refused: %v", resp.Error)
	}
	if resp := s.HandleRequest(authed(context.Background()), Request{JSONRPC: "2.0", ID: 4, Method: "resources/subscribe"}); resp.Error == nil {
		t.Error("params-less subscribe succeeded")
	}
}

func TestUpdatedRequiresActiveSubscription(t *testing.T) {
	s := NewServer()
	ts := newNotificationServer(t, s)
	events := openStream(t, ts, false)
	waitForSubscribers(t, s, 1)
	s.NotifyResourceUpdated("docs://x")
	expectNoSSE(t, events, "unsubscribed update")
	if r := postMCP(t, ts, false, `{"jsonrpc":"2.0","id":1,"method":"resources/subscribe","params":{"uri":"docs://x"}}`); r.Error != nil {
		t.Fatal(r.Error)
	}
	s.NotifyResourceUpdated("docs://x")
	if method, uri := decodeNotification(t, awaitSSE(t, events, "subscribed update")); method != "notifications/resources/updated" || uri != "docs://x" {
		t.Fatalf("got %q %q", method, uri)
	}
	if r := postMCP(t, ts, false, `{"jsonrpc":"2.0","id":2,"method":"resources/unsubscribe","params":{"uri":"docs://x"}}`); r.Error != nil {
		t.Fatal(r.Error)
	}
	s.NotifyResourceUpdated("docs://x")
	expectNoSSE(t, events, "after unsubscribe")
}

func TestInitializeAdvertisesNotifications(t *testing.T) {
	s := NewServer()
	mustRegisterResource(t, s, "x://y", "Y")
	mustRegisterPrompt(t, s, "p", noopPrompt)
	resp := s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "initialize"})
	blob, _ := json.Marshal(resp.Result)
	if resp.Error != nil || !strings.Contains(string(blob), `"listChanged":true`) || !strings.Contains(string(blob), `"subscribe":true`) || strings.Contains(string(blob), "false") {
		t.Fatalf("capabilities=%s err=%v", blob, resp.Error)
	}
}

func TestSubscribeRejectsOversizedURI(t *testing.T) {
	s := NewServer()
	if resp := callRawParams(s, "resources/subscribe", `{"uri":"x://`+strings.Repeat("a", maxResourceURIBytes)+`"}`); resp.Error == nil || len(resourceSubsSnapshot(s)) != 0 {
		t.Fatalf("oversize uri: err=%v subs=%v", resp.Error, resourceSubsSnapshot(s))
	}
	if resp := callRawParams(s, "resources/subscribe", `{"uri":"x://`+strings.Repeat("b", maxResourceURIBytes-4)+`"}`); resp.Error != nil {
		t.Errorf("uri at cap refused: %v", resp.Error)
	}
}

func TestSubscribeCapsDistinctURIs(t *testing.T) {
	s := NewServer()
	callerCtx := func(i int) context.Context {
		r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		r.RemoteAddr = fmt.Sprintf("[2001:db8:%x::1]:4000", i%4)
		return WithRequest(context.Background(), r)
	}
	sub := func(method, uri string, id, caller int) Response {
		return s.HandleRequest(callerCtx(caller), Request{JSONRPC: "2.0", ID: id, Method: method, Params: json.RawMessage(`{"uri":"` + uri + `"}`)})
	}
	for i := range maxResourceSubscriptions {
		if resp := sub("resources/subscribe", fmt.Sprintf("x://%d", i), i, i); resp.Error != nil {
			t.Fatalf("subscribe %d failed: %v", i, resp.Error)
		}
	}
	if resp := sub("resources/subscribe", "x://0", maxResourceSubscriptions+1, 0); resp.Error != nil {
		t.Errorf("re-subscribe refused: %v", resp.Error)
	}
	if resp := sub("resources/subscribe", "x://extra", maxResourceSubscriptions+2, 0); resp.Error == nil {
		t.Error("SECURITY: [resource-exhaustion] distinct-uri cap not enforced")
	}
	if _, ok := resourceSubsSnapshot(s)["x://extra"]; ok {
		t.Error("refused subscribe pinned state")
	}
	for id := range 2 {
		if resp := sub("resources/unsubscribe", "x://0", maxResourceSubscriptions+10+id, 0); resp.Error != nil {
			t.Fatal(resp.Error)
		}
	}
	if resp := sub("resources/subscribe", "x://freed", maxResourceSubscriptions+20, 0); resp.Error != nil {
		t.Errorf("freed slot not reusable: %v", resp.Error)
	}
}

func TestLastDisconnectClearsResourceSubscriptions(t *testing.T) {
	s := NewServer()
	ts := newNotificationServer(t, s)
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/mcp", nil)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	waitForSubscribers(t, s, 1)
	for _, uri := range []string{"docs://a", "docs://b"} {
		if r := postMCP(t, ts, false, `{"jsonrpc":"2.0","id":1,"method":"resources/subscribe","params":{"uri":"`+uri+`"}}`); r.Error != nil {
			t.Fatal(r.Error)
		}
	}
	if len(resourceSubsSnapshot(s)) != 2 {
		t.Fatal("subscriptions not armed")
	}
	resp.Body.Close()
	waitForSubscribers(t, s, 0)
	if got := resourceSubsSnapshot(s); len(got) != 0 {
		t.Errorf("subscriptions survived disconnect: %v", got)
	}
}

type blockingWriter struct {
	unblock chan struct{}
	once    sync.Once
}

func (b *blockingWriter) Header() http.Header { return http.Header{} }
func (b *blockingWriter) WriteHeader(int)     {}
func (b *blockingWriter) Flush()              {}
func (b *blockingWriter) Write(p []byte) (int, error) {
	if !strings.Contains(string(p), "event: message") {
		return len(p), nil
	}
	<-b.unblock
	return 0, fmt.Errorf("write: i/o timeout")
}
func (b *blockingWriter) SetWriteDeadline(time.Time) error {
	b.once.Do(func() { time.AfterFunc(50*time.Millisecond, func() { close(b.unblock) }) })
	return nil
}

func TestBlockedWriteDeadlineReturnsAndUnregisters(t *testing.T) {
	s, w, done := NewServer(), &blockingWriter{unblock: make(chan struct{})}, make(chan struct{})
	r := httptest.NewRequest(http.MethodGet, "/mcp", nil)
	r.Header.Set("Accept", "text/event-stream")
	go func() { defer close(done); s.sseGetHandler(w, r) }()
	waitForSubscribers(t, s, 1)
	s.NotifyToolsListChanged()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("SECURITY: [liveness] hung on blocked write")
	}
	if sseRegistryCount(s) != 0 {
		t.Errorf("subscriber still registered: %d", sseRegistryCount(s))
	}
}

type deadlineWriter struct {
	mu        sync.Mutex
	deadlines []time.Time
}

func (d *deadlineWriter) Header() http.Header         { return http.Header{} }
func (d *deadlineWriter) WriteHeader(int)             {}
func (d *deadlineWriter) Write(p []byte) (int, error) { return len(p), nil }
func (d *deadlineWriter) Flush()                      {}
func (d *deadlineWriter) SetWriteDeadline(t time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.deadlines = append(d.deadlines, t)
	return nil
}

func TestSSEEventClearsWriteDeadline(t *testing.T) {
	s, w, done := NewServer(), &deadlineWriter{}, make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	r := httptest.NewRequest(http.MethodGet, "/mcp", nil).WithContext(ctx)
	r.Header.Set("Accept", "text/event-stream")
	go func() { defer close(done); s.sseGetHandler(w, r) }()
	waitForSubscribers(t, s, 1)
	cancel()
	<-done
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.deadlines) != 2 || w.deadlines[0].IsZero() || !w.deadlines[1].IsZero() {
		t.Fatalf("deadlines=%v", w.deadlines)
	}
}

func TestGatedRegistrationWithholdsListChanged(t *testing.T) {
	s := NewServer()
	ts := newNotificationServer(t, s)
	authedEvents, anonEvents := openStream(t, ts, true), openStream(t, ts, false)
	waitForSubscribers(t, s, 2)
	for _, step := range []struct {
		name     string
		register func()
		method   string
	}{
		{"tool", func() { mustRegisterGated(t, s, "hidden_tool", requireUser) }, "notifications/tools/list_changed"},
		{"template", func() {
			if err := s.RegisterResourceTemplate("hidden://tpl/{id}", "Hidden", "text/plain", WithResourceTemplateGate(requireUser)); err != nil {
				t.Fatal(err)
			}
		}, "notifications/resources/list_changed"},
		{"resource", func() {
			if err := staticResource(s, "hidden://res", "Hidden", "text/plain", "secret", WithResourceGate(requireUser)); err != nil {
				t.Fatal(err)
			}
		}, "notifications/resources/list_changed"},
		{"prompt", func() {
			if err := s.RegisterPrompt("hidden_prompt", noopPrompt, WithPromptGate(requireUser)); err != nil {
				t.Fatal(err)
			}
		}, "notifications/prompts/list_changed"},
	} {
		step.register()
		if method, uri := decodeNotification(t, awaitSSE(t, authedEvents, step.name)); method != step.method || uri != "" {
			t.Errorf("%s got %q uri=%q", step.name, method, uri)
		}
		expectNoSSE(t, anonEvents, "gated "+step.name+" list_changed")
	}
}

func TestSSEStreamLimitIsConfigurable(t *testing.T) {
	s := NewServer()
	s.SetSSEStreamLimit(2)
	for i := range 2 {
		if _, ok := s.addSSESubscriber(context.Background(), fmt.Sprintf("host-%d", i)); !ok {
			t.Fatalf("stream %d refused", i)
		}
	}
	if _, ok := s.addSSESubscriber(context.Background(), "host-2"); ok {
		t.Fatal("third caller seated")
	}
	lifted := NewServer()
	lifted.SetSSEStreamLimit(-1)
	for i := range 1025 {
		if _, ok := lifted.addSSESubscriber(context.Background(), fmt.Sprintf("host-%d", i)); !ok {
			t.Fatalf("lifted stream %d refused", i)
		}
	}
}

func TestLoweredSSELimitDoesNotEvictRefusedReplacement(t *testing.T) {
	s := NewServer()
	s.SetSSESeatCap(1)
	s.SetSSESeatOverflow(SeatOverflowEvictOldest)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := s.ServeSSE("/sse")
	original := startStream(t, h, ctx)
	waitForSubscribers(t, s, 1)
	other, ok := s.addSSESubscriber(ctx, "other-caller")
	if !ok {
		t.Fatal("second caller refused")
	}
	defer s.removeSSESubscriber(other)
	s.SetSSEStreamLimit(1)
	replacement := startStream(t, h, ctx)
	select {
	case <-replacement.done:
	case <-time.After(3 * time.Second):
		t.Fatal("replacement not refused")
	}
	if replacement.rec.Code != http.StatusTooManyRequests || sseRegistryCount(s) != 2 {
		t.Fatalf("status=%d count=%d", replacement.rec.Code, sseRegistryCount(s))
	}
	select {
	case <-original.done:
		t.Error("refused replacement evicted original")
	default:
	}
	cancel()
	select {
	case <-original.done:
	case <-time.After(3 * time.Second):
		t.Fatal("original did not stop")
	}
}

func TestRegisterHookFiredOnRegister(t *testing.T) {
	s, got := NewServer(), []string(nil)
	s.SetRegisterHook(func(name string) { got = append(got, name) })
	_ = s.RegisterTool("a", "desc", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return nil, nil })
	_ = s.RegisterTool("b", "desc", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return nil, nil })
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("got=%v", got)
	}
}

func TestRegisterHookNilIsNoop(t *testing.T) {
	s := NewServer()
	s.SetRegisterHook(nil)
	if err := s.RegisterTool("x", "desc", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
}

func TestCallGateBlocksDisabledTool(t *testing.T) {
	s := NewServer()
	s.SetCallGate(func(name string) error {
		if name == "blocked" {
			return errGateTest
		}
		return nil
	})
	_ = s.RegisterTool("blocked", "desc", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) {
		t.Fatal("handler should not run")
		return nil, nil
	})
	_ = s.RegisterTool("open", "desc", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return "ok", nil })
	if _, err := s.CallTool(context.Background(), "blocked", nil); err == nil {
		t.Fatal("expected error from gated tool")
	}
	if res, err := s.CallTool(context.Background(), "open", nil); err != nil || res != "ok" {
		t.Fatalf("open tool: res=%v err=%v", res, err)
	}
}

func TestCallGateNilIsNoop(t *testing.T) {
	s := NewServer()
	s.SetCallGate(nil)
	_ = s.RegisterTool("x", "desc", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return "ran", nil })
	if res, err := s.CallTool(context.Background(), "x", nil); err != nil || res != "ran" {
		t.Fatalf("res=%v err=%v", res, err)
	}
}

func TestListToolsExcludesGated(t *testing.T) {
	s := NewServer()
	s.SetCallGate(func(name string) error {
		if name == "blocked" {
			return errGateTest
		}
		return nil
	})
	_ = s.RegisterTool("blocked", "desc", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return nil, nil })
	_ = s.RegisterTool("open", "desc", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return nil, nil })
	found := false
	for _, tool := range s.ListTools() {
		if tool.Name == "blocked" {
			t.Fatal("blocked appeared in ListTools")
		}
		found = found || tool.Name == "open"
	}
	if !found {
		t.Fatal("open missing from ListTools")
	}
}

func TestCallGateGenericRefusalMessage(t *testing.T) {
	s := NewServer()
	s.SetCallGate(func(name string) error {
		if name == "blocked" {
			return errGateTest
		}
		return nil
	})
	_ = s.RegisterTool("blocked", "desc", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return nil, nil })
	_, err := s.CallTool(context.Background(), "blocked", nil)
	rpcErr, ok := err.(*RPCError)
	if !ok || rpcErr.Code != ErrInvalidParams || rpcErr.Message != `tool "blocked" not found` {
		t.Fatalf("got %v", err)
	}
	for _, leak := range []string{"module", "disabled", "unavailable"} {
		if strings.Contains(err.Error(), leak) {
			t.Fatalf("refusal leaks %q: %q", leak, err.Error())
		}
	}
}

func TestCallGateConcurrentSafe(t *testing.T) {
	s := NewServer()
	s.SetCallGate(func(string) error { return nil })
	_ = s.RegisterTool("hot", "desc", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return "ok", nil })
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 200 {
			s.SetCallGate(func(string) error { return nil })
		}
	}()
	for range 200 {
		s.CallTool(context.Background(), "hot", nil)
	}
	<-done
}
