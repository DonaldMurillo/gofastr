package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

var (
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
			"required":             []string{"code"},
			"additionalProperties": false,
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

func formResult(t *testing.T, out map[string]any) map[string]any {
	t.Helper()
	r, ok := out["result"].(map[string]any)
	if !ok {
		t.Fatalf("no result: %v", out)
	}
	return r
}

func formState(t *testing.T, out map[string]any) string {
	t.Helper()
	r := formResult(t, out)
	state, ok := r["requestState"].(string)
	if r["resultType"] != "input_required" || !ok || state == "" {
		t.Fatalf("not a pending form: %v", out)
	}
	return state
}

func formText(t *testing.T, out map[string]any) string {
	t.Helper()
	r := formResult(t, out)
	if r["resultType"] != "complete" {
		t.Fatalf("not complete: %v", out)
	}
	content, _ := r["content"].([]any)
	if len(content) != 1 {
		t.Fatalf("content: %v", out)
	}
	text, _ := content[0].(map[string]any)["text"].(string)
	return text
}

// A first call asks with a signed state, an accepted answer under that state completes, and the state refuses
// another caller, other arguments and a tampered or missing copy.
func TestFormContinuation(t *testing.T) {
	cfg := formFixture(false)
	s := formServer(t, cfg)
	token := formState(t, formRequest(t, s, formCaps, "", nil, formArgs))
	if strings.Contains(token, "alice") {
		t.Fatalf("state leaks the principal: %s", token)
	}
	answers := formAccept("details", map[string]any{"code": "demo"})
	if got := formText(t, formRequest(t, s, formCaps, token, answers, formArgs)); got != "accept" {
		t.Fatalf("answer: %q", got)
	}
	for _, state := range []string{"", token + "x", "x" + token, strings.TrimSuffix(token, token[len(token)-1:])} {
		if errCode(formRequest(t, s, formCaps, state, answers, formArgs)) != ErrInvalidParams {
			t.Fatalf("accepted state %q", state)
		}
	}
	if errCode(formRequest(t, s, formCaps, token, answers, map[string]any{"project": "b"})) != ErrInvalidParams {
		t.Fatal("accepted different arguments")
	}
	bad := formAccept("details", map[string]any{"code": "no"})
	if errCode(formRequest(t, s, formCaps, token, bad, formArgs)) != ErrInvalidParams {
		t.Fatal("accepted an answer the validator refuses")
	}
	cancel := map[string]any{"details": map[string]any{"action": "cancel"}}
	if got := formText(t, formRequest(t, s, formCaps, token, cancel, formArgs)); got != "cancel" {
		t.Fatalf("cancel: %q", got)
	}
}

// A retry under a valid state that holds no answer for the form's key, including one holding only unknown keys,
// asks again with the same state, and an answer beside unknown keys is read.
func TestFormAsksAgainWithoutItsAnswer(t *testing.T) {
	s := formServer(t, formFixture(false))
	token := formState(t, formRequest(t, s, formCaps, "", nil, formArgs))
	for _, answers := range []any{nil, map[string]any{}, map[string]any{"other": map[string]any{"action": "accept"}}} {
		if got := formState(t, formRequest(t, s, formCaps, token, answers, formArgs)); got != token {
			t.Fatalf("asked again with another state for %v", answers)
		}
	}
	answers := formAccept("details", map[string]any{"code": "demo"})
	answers["other"] = map[string]any{"action": "decline"}
	if got := formText(t, formRequest(t, s, formCaps, token, answers, formArgs)); got != "accept" {
		t.Fatalf("answer beside an unknown key: %q", got)
	}
}

// A client that declares no form elicitation gets -32021 naming the capability; an empty elicitation object is
// form support, as the spec says.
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
		if errCode(out) != ErrMissingRequiredClientCapability {
			t.Fatalf("%s: %v", name, out)
		}
		data, _ := out["error"].(map[string]any)["data"].(map[string]any)
		required, _ := data["requiredCapabilities"].(map[string]any)
		elicitation, _ := required["elicitation"].(map[string]any)
		if _, ok := elicitation["form"]; !ok {
			t.Fatalf("%s: data does not name the capability: %v", name, out)
		}
	}
	formState(t, formRequest(t, s, map[string]any{"elicitation": map[string]any{}}, "", nil, formArgs))
	formState(t, formRequest(t, s, formCaps, "", nil, formArgs))
}

// The extended form needs both capabilities and carries its schema in _meta with an empty standard schema.
func TestExtendedFormCapabilityAndWire(t *testing.T) {
	s := formServer(t, formFixture(true))
	out := formRequest(t, s, formCaps, "", nil, map[string]any{})
	if errCode(out) != ErrMissingRequiredClientCapability {
		t.Fatal("accepted missing extension")
	}
	required := out["error"].(map[string]any)["data"].(map[string]any)["requiredCapabilities"].(map[string]any)
	if required["extensions"].(map[string]any)[extendedFormCapability] == nil {
		t.Fatalf("data does not name the extension: %v", out)
	}
	r := formRequest(t, s, formCapsBoth, "", nil, map[string]any{})["result"].(map[string]any)
	params := r["inputRequests"].(map[string]any)["details"].(map[string]any)["params"].(map[string]any)
	if len(params["requestedSchema"].(map[string]any)["properties"].(map[string]any)) != 0 {
		t.Fatal("base schema not empty")
	}
	if params["_meta"].(map[string]any)[extendedFormCapability].(map[string]any)["requestedSchema"] == nil {
		t.Fatal("extended schema missing")
	}
	legacy := handleJSON(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"form","arguments":{}}}`)
	if errCode(legacy) != ErrMissingRequiredClientCapability {
		t.Fatal("legacy should use application form")
	}
}

// The server checks an accepted answer against the requested schema itself, even when the application validator
// would let it through.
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
			t.Fatalf("%s: accepted an answer the schema refuses", name)
		}
	}
	if got := formText(t, formRequest(t, s, formCaps, token, formAccept("details", map[string]any{"code": "x"}), formArgs)); got != "accept" {
		t.Fatalf("valid answer: %q", got)
	}
}

// A state answers only the call it was minted for: the same caller, tool, arguments, form key, message, schema and
// mode, under the same secret.
func TestFormStateBindsEveryField(t *testing.T) {
	base := formFixture(false)
	token := formState(t, formCallOn(t, formServer(t, base), "form", formCapsBoth, "", nil, formArgs))
	answer := func(cfg FormConfig) any { return formAccept(cfg.Key, map[string]any{"code": "demo"}) }
	if got := formText(t, formCallOn(t, formServer(t, base), "form", formCapsBoth, token, answer(base), formArgs)); got != "accept" {
		t.Fatalf("control: %q", got)
	}
	cases := []struct {
		name string
		tool string
		args map[string]any
		edit func(*FormConfig)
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
	}
	for _, tc := range cases {
		cfg := base
		if tc.edit != nil {
			tc.edit(&cfg)
		}
		tool, args := "form", formArgs
		if tc.tool != "" {
			tool = tc.tool
		}
		if tc.args != nil {
			args = tc.args
		}
		s := formServer(t, cfg, "form", "other")
		if out := formCallOn(t, s, tool, formCapsBoth, token, answer(cfg), args); errCode(out) != ErrInvalidParams {
			t.Fatalf("%s: a state minted for another %s was accepted: %v", tc.name, tc.name, out)
		}
	}
}

// ElicitForm refuses a configuration without a 32-byte secret, a valid UTF-8 principal (JSON would sign "alice\xff"
// and "alice\xfe" alike), a validator, an object schema, a key of 1 to 128 bytes, a message, or a TTL from 1s to
// 15m, and accepts each bound itself.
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
			t.Fatalf("%s: served a form: %v", name, out)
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

// The state expires TTL after it is minted (5 minutes when unset), and a state at its expiry second is refused.
func TestFormStateExpiry(t *testing.T) {
	for _, tc := range []struct {
		ttl, want time.Duration
	}{{0, 5 * time.Minute}, {time.Second, time.Second}, {15 * time.Minute, 15 * time.Minute}} {
		cfg := formFixture(false)
		cfg.TTL = tc.ttl
		before := time.Now().Unix()
		token := formState(t, formRequest(t, formServer(t, cfg), formCaps, "", nil, formArgs))
		after := time.Now().Unix()
		exp, err := strconv.ParseInt(strings.SplitN(token, ".", 2)[0], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		if want := int64(tc.want / time.Second); exp < before+want || exp > after+want {
			t.Fatalf("TTL %v: state expires at %d, want %d+[%d,%d]", tc.ttl, exp, want, before, after)
		}
	}
	key := []byte(strings.Repeat("s", 32))
	now := time.Now().Unix()
	if verifyForm(key, []byte("binding"), signForm(key, []byte("binding"), now), now) {
		t.Fatal("accepted a state at its expiry second")
	}
	if !verifyForm(key, []byte("binding"), signForm(key, []byte("binding"), now+1), now) {
		t.Fatal("refused a state before its expiry")
	}
	for _, state := range []string{"+" + strconv.FormatInt(now+60, 10), "0" + strconv.FormatInt(now+60, 10)} {
		mac := strings.SplitN(signForm(key, []byte("binding"), now+60), ".", 2)[1]
		if verifyForm(key, []byte("binding"), state+"."+mac, now) {
			t.Fatalf("accepted a non-canonical expiry %q", state)
		}
	}
}

// An answer whose shape is wrong is refused: content on decline or cancel, an unknown or missing action, an accept
// without object content, malformed responses, and responses over 64 KiB.
func TestFormAnswerShapeRefused(t *testing.T) {
	cfg := formFixture(false)
	s := formServer(t, cfg)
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
		t.Fatal("accepted an answer without a state")
	}
	near := formAccept("details", map[string]any{"code": "demo", "note": strings.Repeat("a", 60<<10)})
	if got := formText(t, formRequest(t, s, formCaps, token, near, formArgs)); got != "accept" {
		t.Fatalf("answer under 64 KiB: %q", got)
	}
	loose := formFixture(false)
	loose.Schema = map[string]any{"type": "object"}
	loose.Validate = func(map[string]any) error { return nil }
	looseServer := formServer(t, loose)
	looseToken := formState(t, formRequest(t, looseServer, formCaps, "", nil, formArgs))
	if out := formRequest(t, looseServer, formCaps, looseToken, answer(map[string]any{"action": "accept"}), formArgs); errCode(out) != ErrInvalidParams {
		t.Fatalf("accept without content passed a schema with nothing required: %v", out)
	}
	if got := formText(t, formRequest(t, looseServer, formCaps, looseToken, formAccept("details", map[string]any{}), formArgs)); got != "accept" {
		t.Fatalf("accept with empty content: %q", got)
	}
	decline := answer(map[string]any{"action": "decline"})
	if got := formText(t, formRequest(t, s, formCaps, token, decline, formArgs)); got != "decline" {
		t.Fatalf("decline: %q", got)
	}
}

// nestedFormServer serves delete, which asks cfg's form and records the id it deletes, echo, which asks nothing,
// and batch and batchEcho, which run delete or echo for ids 1 and 2 through CallTool.
func nestedFormServer(t *testing.T, cfg FormConfig, deleted *[]any, nestedSupports *bool) *Server {
	t.Helper()
	s := NewServer()
	register := func(name string, h func(context.Context, map[string]any) (any, error)) {
		if err := s.RegisterTool(name, name, map[string]any{"type": "object"}, h); err != nil {
			t.Fatal(err)
		}
	}
	register("delete", func(ctx context.Context, args map[string]any) (any, error) {
		*nestedSupports = *nestedSupports || SupportsForm(ctx, false)
		answer, pending, err := ElicitForm(ctx, cfg)
		if err != nil || pending != nil {
			return pending, err
		}
		*deleted = append(*deleted, args["id"])
		return ToolResult{Content: []Content{TextContent(answer.Action)}}, nil
	})
	register("echo", func(context.Context, map[string]any) (any, error) {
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
	register("batch", batch("delete"))
	register("batchEcho", batch("echo"))
	return s
}

// A tool that runs other tools through CallTool cannot let them ask forms: the nested ElicitForm refuses with -32603
// before any work, SupportsForm reports false there, so one answer can never be spent by two nested deletes, while a
// nested call that asks no form still runs and the same tool asked directly still gets its form.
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
		t.Fatalf("a nested call asked a form, and one answer ran deletes %v", deleted)
	}
	if errCode(first) != ErrInternalError || len(deleted) != 0 || nestedSupports {
		t.Fatalf("nested form: %v, deleted %v, SupportsForm %v", first, deleted, nestedSupports)
	}
	if got := formText(t, formCallOn(t, s, "batchEcho", formCaps, "", nil, none)); got != "echo" {
		t.Fatalf("nested call without a form: %q", got)
	}
	direct := map[string]any{"id": float64(1)}
	state := formState(t, formCallOn(t, s, "delete", formCaps, "", nil, direct))
	if got := formText(t, formCallOn(t, s, "delete", formCaps, state, answer, direct)); got != "accept" || len(deleted) != 1 {
		t.Fatalf("direct form: %q, deleted %v", got, deleted)
	}
}

func TestElicitFormCanceledContext(t *testing.T) {
	meta, err := json.Marshal(map[string]any{MetaClientCapabilities: formCaps})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(context.Background(), modernKey{}, true)
	ctx = context.WithValue(ctx, formCallKey{}, formCall{name: "form", args: json.RawMessage("{}"), meta: meta, depth: 1})
	if !SupportsForm(ctx, false) {
		t.Fatal("test context does not support forms")
	}
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	answer, pending, err := ElicitForm(ctx, formFixture(false))
	if !errors.Is(err, context.Canceled) || answer != nil || pending != nil {
		t.Fatalf("canceled form: answer=%v pending=%v err=%v", answer, pending, err)
	}
}

func TestFormStateBindsArgumentsBeforeHandlerMutation(t *testing.T) {
	cfg := formFixture(false)
	s := NewServer()
	err := s.RegisterTool("form", "form", map[string]any{"type": "object"}, func(ctx context.Context, args map[string]any) (any, error) {
		delete(args, "project")
		args["nested"].(map[string]any)["items"].([]any)[0] = "normalized"
		answer, pending, err := ElicitForm(ctx, cfg)
		if err != nil || pending != nil {
			return pending, err
		}
		return ToolResult{Content: []Content{TextContent(answer.Action)}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	arguments := func(project, item string) map[string]any {
		return map[string]any{"project": project, "nested": map[string]any{"items": []any{item}}}
	}
	original := arguments("a", "x")
	state := formState(t, formRequest(t, s, formCaps, "", nil, original))
	answer := formAccept(cfg.Key, map[string]any{"code": "demo"})
	if got := formText(t, formRequest(t, s, formCaps, state, answer, original)); got != "accept" {
		t.Fatalf("unchanged original arguments refused: %q", got)
	}
	for _, args := range []map[string]any{arguments("b", "x"), arguments("a", "y")} {
		if out := formRequest(t, s, formCaps, state, answer, args); errCode(out) != ErrInvalidParams {
			t.Fatalf("state accepted for different original arguments: %v", out)
		}
	}
}
