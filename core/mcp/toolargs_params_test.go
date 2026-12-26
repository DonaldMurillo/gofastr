package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
)

var (
	goInternals  = regexp.MustCompile(`interface \{\}|map\[|struct|Params\.|Go value|of type|json: |cannot unmarshal|invalid character`)
	shapedSchema = map[string]any{
		"type": "object",
		"properties": map[string]any{
			"count": map[string]any{"type": "integer", "minimum": 0},
			"label": map[string]any{"type": "string", "maxLength": 16},
		},
		"required":             []string{"count"},
		"additionalProperties": false,
	}
)

func callRawParams(s *Server, method, rawParams string) Response {
	return s.HandleRequest(context.Background(), Request{
		JSONRPC: "2.0", ID: 1, Method: method, Params: json.RawMessage(rawParams),
	})
}

func expectRefusedParams(t *testing.T, surface, rawParams string, resp Response) {
	t.Helper()
	if resp.Error == nil || resp.Error.Code != ErrInvalidParams {
		t.Errorf("SECURITY: [param-ambiguity] %s accepted params %s (resp=%+v)", surface, rawParams, resp)
	}
}

func regStatic(t *testing.T, s *Server, uri string, ran *bool) {
	t.Helper()
	if err := s.RegisterResource(uri, "res-"+uri, "text/plain", func(context.Context) (ResourceContents, error) {
		*ran = true
		return ResourceContents{Text: "body of " + uri}, nil
	}); err != nil {
		t.Fatal(err)
	}
}

func argsRefusal(resp Response) (string, bool) {
	if resp.Error != nil {
		return "", false
	}
	r, ok := resp.Result.(toolsCallResult)
	if !ok || !r.IsError || len(r.Content) != 1 {
		return "", false
	}
	return r.Content[0].Text, true
}

func dispatchViaJSONRPC(t *testing.T, s *Server, args string) (Response, bool, map[string]any) {
	t.Helper()
	ran := false
	var got map[string]any
	if err := s.RegisterTool("shaped", "typed tool", shapedSchema, func(_ context.Context, p map[string]any) (any, error) {
		ran, got = true, p
		return "ok", nil
	}); err != nil {
		t.Fatal(err)
	}
	params, _ := json.Marshal(map[string]any{"name": "shaped", "arguments": json.RawMessage(args)})
	return callRawParams(s, "tools/call", string(params)), ran, got
}

func callKWTool(t *testing.T, schema map[string]any, args string, opts ...ToolOption) (*RPCError, bool) {
	t.Helper()
	ran := false
	s := NewServer()
	if err := s.RegisterTool("kw", "d", schema, func(_ context.Context, _ map[string]any) (any, error) {
		ran = true
		return "ok", nil
	}, opts...); err != nil {
		t.Fatal(err)
	}
	params, _ := json.Marshal(map[string]any{"name": "kw", "arguments": json.RawMessage(args)})
	resp := callRawParams(s, "tools/call", string(params))
	if resp.Error != nil {
		t.Fatalf("argument refusal answered as protocol error %d (%s)", resp.Error.Code, resp.Error.Message)
	}
	if msg, refused := argsRefusal(resp); refused {
		return &RPCError{Code: ErrInvalidParams, Message: msg}, ran
	}
	return nil, ran
}

func decodeNumbers(t *testing.T, raw string) any {
	t.Helper()
	var v any
	dec := json.NewDecoder(bytes.NewReader([]byte(raw)))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestParamsDecodeErrorsNameNoGoTypes(t *testing.T) {
	s := NewServer()
	for _, tc := range []struct{ method, params, want string }{
		{"prompts/get", `{"name":5}`, "invalid params: name: expected a string, got a number"},
		{"resources/read", `{"uri":[1]}`, "invalid params: uri: expected a string, got an array"},
		{"tools/call", `{"name":true}`, "invalid params: name: expected a string, got a boolean"},
		{"tools/list", `{"cursor":{}}`, "invalid list params: cursor: expected a string, got an object"},
	} {
		resp := callRawParams(s, tc.method, tc.params)
		if resp.Error == nil {
			t.Errorf("%s %s: no error", tc.method, tc.params)
			continue
		}
		if resp.Error.Message != tc.want {
			t.Errorf("%s %s: message %q, want %q", tc.method, tc.params, resp.Error.Message, tc.want)
		}
		if m := goInternals.FindString(resp.Error.Message); m != "" {
			t.Errorf("%s: message %q carries Go internals %q", tc.method, resp.Error.Message, m)
		}
	}
}

func checkDupToolCall(t *testing.T) {
	s, targetRan := NewServer(), false
	for _, n := range []string{"t_open", "t_target"} {
		name := n
		if err := s.RegisterTool(name, "d", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) {
			targetRan = targetRan || name == "t_target"
			return "ok", nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	raw := `{"name":"t_open","name":"t_target","arguments":{}}`
	expectRefusedParams(t, "tools/call", raw, callRawParams(s, "tools/call", raw))
	if targetRan {
		t.Error("SECURITY: [param-ambiguity] tools/call executed duplicate target")
	}
}

func checkDupResourceURI(t *testing.T, method string) {
	s, openRan, secretRan := NewServer(), false, false
	regStatic(t, s, "ui://open/x", &openRan)
	regStatic(t, s, "ui://secret/x", &secretRan)
	raw := `{"uri":"ui://open/x","uri":"ui://secret/x"}`
	expectRefusedParams(t, method, raw, callRawParams(s, method, raw))
	if secretRan {
		t.Errorf("SECURITY: [param-ambiguity] %s read duplicate secret uri", method)
	}
}

func TestParamsDuplicateKeysRefused(t *testing.T) {
	t.Run("tools/call duplicate name", checkDupToolCall)
	t.Run("tools/call case-folded name", func(t *testing.T) {
		s := NewServer()
		_ = s.RegisterTool("t_open", "d", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return "ok", nil })
		raw := `{"name":"t_open","Name":"t_open"}`
		expectRefusedParams(t, "tools/call", raw, callRawParams(s, "tools/call", raw))
	})
	t.Run("prompts/get duplicate name", func(t *testing.T) {
		s, openRan, targetRan := NewServer(), false, false
		rec := func(flag *bool) PromptHandler {
			return func(context.Context, map[string]string) ([]PromptMessage, error) { *flag = true; return nil, nil }
		}
		mustRegisterPrompt(t, s, "p_open", rec(&openRan))
		mustRegisterPrompt(t, s, "p_target", rec(&targetRan))
		raw := `{"name":"p_open","name":"p_target"}`
		expectRefusedParams(t, "prompts/get", raw, callRawParams(s, "prompts/get", raw))
		if targetRan {
			t.Error("SECURITY: [param-ambiguity] prompts/get executed duplicate target")
		}
	})
	for _, method := range []string{"resources/read", "resources/subscribe", "resources/unsubscribe"} {
		t.Run(method+" duplicate uri", func(t *testing.T) { checkDupResourceURI(t, method) })
	}
	t.Run("tools/list duplicate cursor", func(t *testing.T) {
		s := NewServer()
		for i := range defaultListPageSize + 5 {
			_ = s.RegisterTool(fmt.Sprintf("t_%03d", i), "d", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return "ok", nil })
		}
		lr, _ := callRawParams(s, "tools/list", `{}`).Result.(toolsListResult)
		if lr.NextCursor == "" {
			t.Fatal("expected page-2 cursor")
		}
		raw := fmt.Sprintf(`{"cursor":"forged","cursor":%q}`, lr.NextCursor)
		expectRefusedParams(t, "tools/list", raw, callRawParams(s, "tools/list", raw))
	})
	t.Run("every method refuses duplicate params", func(t *testing.T) {
		s := NewServer()
		_ = s.RegisterTool("t", "d", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return "ok", nil })
		raw := `{"cursor":"a","cursor":"b"}`
		for _, method := range []string{"tools/list", "resources/list", "resources/templates/list", "prompts/list", "initialize"} {
			expectRefusedParams(t, method, raw, callRawParams(s, method, raw))
		}
	})
}

func TestCompoundEnumComparesNumbers(t *testing.T) {
	schema := map[string]any{"type": "object", "properties": map[string]any{
		"pick": map[string]any{"enum": []any{
			map[string]any{"n": 1, "tags": []any{"a", 2}},
			[]any{1, map[string]any{"m": int64(3)}},
		}},
	}}
	for _, raw := range []string{`{"n":1,"tags":["a",2]}`, `{"n":1.0,"tags":["a",2e0]}`, `[1,{"m":3}]`} {
		var v any
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			t.Fatal(err)
		}
		if err := validateToolArgs(schema, map[string]any{"pick": v}); err != nil {
			t.Errorf("%s refused: %v", raw, err)
		}
		if err := validateToolArgs(schema, map[string]any{"pick": decodeNumbers(t, raw)}); err != nil {
			t.Errorf("%s as json.Number refused: %v", raw, err)
		}
	}
	for _, raw := range []string{
		`{"n":2,"tags":["a",2]}`, `{"n":1,"tags":["a",2],"x":0}`, `{"n":1}`,
		`{"n":1,"tagz":["a",2]}`, `{"n":"1","tags":["a",2]}`, `[1]`, `[1,{"m":3},4]`, `[{"m":3},1]`,
	} {
		if err := validateToolArgs(schema, map[string]any{"pick": decodeNumbers(t, raw)}); err == nil {
			t.Errorf("SECURITY: [tool-args] %s matched an enum it is not in", raw)
		}
	}
	type key string
	typed := map[string]any{"enum": []any{map[key]int{"k": 5}, []string{"x"}}}
	for _, raw := range []string{`{"k":5}`, `["x"]`} {
		if err := validateValue(typed, decodeNumbers(t, raw), "v"); err != nil {
			t.Errorf("%s against a typed member refused: %v", raw, err)
		}
	}
}

func TestValidateToolArgumentsMatchesToolsCall(t *testing.T) {
	schema := map[string]any{
		"type": "object", "additionalProperties": false, "required": []string{"mode"}, "minProperties": 2,
		"properties": map[string]any{
			"mode": map[string]any{"type": "string", "enum": []string{"a", "b"}},
			"name": map[string]any{"type": "string", "maxLength": 2},
			"tags": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "maxItems": 1},
		},
	}
	s := NewServer()
	_ = s.RegisterTool("t", "", schema, func(context.Context, map[string]any) (any, error) { return "ok", nil })
	for name, c := range map[string]struct {
		args   map[string]any
		refuse bool
	}{
		"valid":              {map[string]any{"mode": "a"}, false},
		"missing required":   {map[string]any{}, true},
		"not in enum":        {map[string]any{"mode": "c"}, true},
		"undeclared key":     {map[string]any{"mode": "a", "x": 1}, true},
		"wrong item type":    {map[string]any{"mode": "a", "tags": []any{1}}, true},
		"maxLength ignored":  {map[string]any{"mode": "a", "name": strings.Repeat("n", 9)}, false},
		"maxItems ignored":   {map[string]any{"mode": "a", "tags": []any{"x", "y"}}, false},
		"minProperties gone": {map[string]any{"mode": "b"}, false},
	} {
		direct := ValidateToolArguments(schema, c.args)
		_, viaCall := s.CallTool(context.Background(), "t", c.args)
		if (direct != nil) != c.refuse || (viaCall != nil) != c.refuse {
			t.Errorf("%s: ValidateToolArguments=%v CallTool=%v, want refused=%v", name, direct, viaCall, c.refuse)
		}
	}
}

func TestToolsCallRefusesNullArguments(t *testing.T) {
	s, calls := NewServer(), 0
	_ = s.RegisterTool("t", "", map[string]any{"type": "object", "properties": map[string]any{}},
		func(context.Context, map[string]any) (any, error) { calls++; return "ok", nil })
	if r := callRawParams(s, "tools/call", `{"name":"t","arguments":null}`); r.Error == nil || r.Error.Code != ErrInvalidParams || calls != 0 {
		t.Errorf("null arguments: err=%v calls=%d", r.Error, calls)
	}
	if r := callRawParams(s, "tools/call", `{"name":"t"}`); r.Error != nil || calls != 1 {
		t.Errorf("omitted arguments: err=%v calls=%d", r.Error, calls)
	}
}

func TestToolArgRefusalIsDeterministic(t *testing.T) {
	for name, c := range map[string]struct {
		schema, args map[string]any
	}{
		"unknown arguments": {
			map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{"a": map[string]any{"type": "string"}}},
			map[string]any{"x1": 1, "x2": 2, "x3": 3, "x4": 4},
		},
		"invalid properties": {
			map[string]any{"type": "object", "properties": map[string]any{
				"p1": map[string]any{"type": "string"}, "p2": map[string]any{"type": "string"},
				"p3": map[string]any{"type": "string"}, "p4": map[string]any{"type": "string"},
			}},
			map[string]any{"p1": 1, "p2": 2, "p3": 3, "p4": 4},
		},
		"extras against a subschema": {
			map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}},
			map[string]any{"e1": 1, "e2": 2, "e3": 3, "e4": 4},
		},
	} {
		first := validateToolArgs(c.schema, c.args)
		if first == nil {
			t.Fatalf("%s: accepted", name)
		}
		for range 64 {
			if got := validateToolArgs(c.schema, c.args); got == nil || got.Error() != first.Error() {
				t.Fatalf("%s: refusal changed: %q then %v", name, first, got)
			}
		}
	}
}

func TestToolCallArgsMatchInputSchema(t *testing.T) {
	for _, tc := range []struct{ name, args string }{
		{"string where integer declared", `{"count":"7","label":"x"}`},
		{"object where string declared", `{"count":1,"label":{"injected":true}}`},
		{"missing required count", `{"label":"x"}`},
		{"extra key under additionalProperties:false", `{"count":1,"evil":"x"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, ran, got := dispatchViaJSONRPC(t, NewServer(), tc.args)
			if _, refused := argsRefusal(resp); !refused || ran {
				t.Errorf("SECURITY: [tool-args] %s: resp=%+v ran=%v got=%v", tc.args, resp, ran, got)
			}
		})
	}
	t.Run("conforming control still runs", func(t *testing.T) {
		if resp, ran, _ := dispatchViaJSONRPC(t, NewServer(), `{"count":1,"label":"ok"}`); resp.Error != nil || !ran {
			t.Fatalf("conforming arguments refused: resp=%+v ran=%v", resp, ran)
		}
	})
}

func checkKWArgs(t *testing.T, schema map[string]any, okArgs, badArgs []string, opts ...ToolOption) {
	t.Helper()
	for _, a := range okArgs {
		if err, ran := callKWTool(t, schema, a, opts...); err != nil || !ran {
			t.Errorf("%s refused: err=%v ran=%v", a, err, ran)
		}
	}
	for _, a := range badArgs {
		if err, ran := callKWTool(t, schema, a, opts...); err == nil || ran {
			t.Errorf("SECURITY: [tool-args] %s accepted (err=%v ran=%v)", a, err, ran)
		}
	}
}

func TestToolCallArgsSchemaKeywords(t *testing.T) {
	for _, tc := range []struct {
		name    string
		schema  map[string]any
		ok, bad []string
		opts    []ToolOption
	}{
		{"enum enforced", map[string]any{"type": "object", "properties": map[string]any{"level": map[string]any{"type": "string", "enum": []string{"DEBUG", "INFO"}}}}, []string{`{"level":"INFO"}`}, []string{`{"level":"QUIET"}`}, nil},
		{"string slice type union", map[string]any{"type": "object", "properties": map[string]any{"note": map[string]any{"type": []string{"string", "null"}}}}, []string{`{"note":null}`}, []string{`{"note":{}}`}, nil},
		{"array items enforced", map[string]any{"type": "object", "properties": map[string]any{"ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}}}, []string{`{"ids":["a","b"]}`}, []string{`{"ids":["a",7]}`}, nil},
		{"additionalProperties absent allows extras", map[string]any{"type": "object", "properties": map[string]any{"q": map[string]any{"type": "string"}}}, []string{`{"q":"x","anything":"else"}`}, nil, nil},
		{"additionalProperties subschema validates extras", map[string]any{"type": "object", "properties": map[string]any{"cmd": map[string]any{"type": "string"}}, "required": []string{"cmd"}, "additionalProperties": map[string]any{"type": "string"}}, []string{`{"cmd":"ls","ENV":"x"}`}, []string{`{"cmd":"ls","ENV":{"nested":true}}`}, nil},
		{"nested object properties enforced", map[string]any{"type": "object", "properties": map[string]any{"filter": map[string]any{"type": "object", "required": []string{"field"}, "properties": map[string]any{"field": map[string]any{"type": "string"}, "value": map[string]any{"type": "string"}}, "additionalProperties": false}}}, []string{`{"filter":{"field":"f","value":"v"}}`}, []string{`{"filter":{"value":"v"}}`, `{"filter":{"field":"f","evil":1}}`}, nil},
		{"LaxArgs opts out of validation", shapedSchema, []string{`{"count":"7","evil":"x"}`}, nil, []ToolOption{WithLaxArgs()}},
	} {
		t.Run(tc.name, func(t *testing.T) { checkKWArgs(t, tc.schema, tc.ok, tc.bad, tc.opts...) })
	}
	t.Run("integer enum exact", func(t *testing.T) {
		schema := map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "integer", "enum": []any{int64(9007199254740993), 7}}}}
		checkKWArgs(t, schema, []string{`{"id":9007199254740993}`, `{"id":7}`, `{"id":7.0}`}, []string{`{"id":9007199254740992}`})
		for _, v := range []any{int32(7), uint8(7), uint64(7), float32(7)} {
			if err := validateToolArgs(schema, map[string]any{"id": v}); err != nil {
				t.Errorf("%T(7) refused: %v", v, err)
			}
		}
	})
	t.Run("integer spelled with point or exp", func(t *testing.T) {
		schema := map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "integer"}}}
		wrap := func(nums []string) []string {
			out := make([]string, len(nums))
			for i, n := range nums {
				out[i] = `{"id":` + n + `}`
			}
			return out
		}
		checkKWArgs(t, schema,
			wrap([]string{"9007199254740993", "9007199254740993e0", "9007199254740993.0", "9007199254740993E+0", "90071992547409930e-1", "1e999", "1e99999999999", "10e9223372036854775807", "0e-5", "-9007199254740993.000"}),
			wrap([]string{"9007199254740993.5", "9007199254740993e-1", "1e-999999999", "1.5", "1.0000000000000001", "1e-99999999999", "1.5e-9223372036854775808"}),
		)
	})
}

func TestToolCallArgsInProcessChokepoint(t *testing.T) {
	s, ran := NewServer(), false
	_ = s.RegisterTool("ip", "d", map[string]any{"type": "object", "properties": map[string]any{"limit": map[string]any{"type": "integer"}}},
		func(context.Context, map[string]any) (any, error) { ran = true; return "ok", nil })
	if _, err := s.CallTool(context.Background(), "ip", map[string]any{"limit": "50"}); err == nil || ran {
		t.Fatalf("SECURITY: [tool-args] CallTool skipped validation: err=%v ran=%v", err, ran)
	}
	if _, err := s.CallTool(context.Background(), "ip", map[string]any{"limit": 50}); err != nil || !ran {
		t.Fatalf("in-process Go int refused: err=%v ran=%v", err, ran)
	}
}

func TestToolArgsEnumHugeExponent(t *testing.T) {
	schema := map[string]any{"type": "object", "properties": map[string]any{"n": map[string]any{"enum": []any{1, 2.5, json.Number("7")}}}}
	for _, huge := range []string{"1e999999", "-1e999999", "1e-999999", "1e99999999999999999999"} {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		err := validateToolArgs(schema, map[string]any{"n": json.Number(huge)})
		runtime.ReadMemStats(&after)
		if err == nil {
			t.Errorf("%s matched enum", huge)
		}
		if grew := after.TotalAlloc - before.TotalAlloc; grew > 64<<10 {
			t.Errorf("SECURITY: [tool-args] %s allocated %d bytes", huge, grew)
		}
	}
}

func TestToolArgsEnumExactText(t *testing.T) {
	for _, c := range []struct {
		arg, member any
		want        bool
	}{
		{json.Number("9007199254740993"), int64(9007199254740993), true},
		{json.Number("9007199254740992"), int64(9007199254740993), false},
		{json.Number("9007199254740993e0"), int64(9007199254740993), true},
		{json.Number("9007199254740992.0"), int64(9007199254740993), false},
		{json.Number("9007199254740993"), float64(1 << 53), false},
		{json.Number("9007199254740992"), float64(1 << 53), true},
		{json.Number("1.0"), 1, true},
		{json.Number("1e2"), 100, true},
		{json.Number("10.0e1"), uint8(100), true},
		{json.Number("1.0000000000000001"), 1, false},
		{json.Number("0.5"), 0.5, true},
		{json.Number("0.1"), 0.1, false},
		{json.Number("-1.0"), -1, true},
		{json.Number("1"), -1, false},
		{json.Number("-0.0e5"), 0, true},
		{json.Number("1e999999"), json.Number("10e999998"), true},
		{json.Number("1e999999"), json.Number("1e1000000"), false},
		{json.Number("1e99999999999999999999"), json.Number("0.1e100000000000000000000"), true},
		{json.Number("1e99999999999999999999"), json.Number("1e99999999999999999998"), false},
		{float64(1e300), json.Number("1e300"), false},
		{float64(1 << 60), json.Number("1152921504606846976"), true},
		{int64(-5), float32(-5), true},
		{json.Number("1E+2"), 100, true},
		{json.Number(""), 0, false},
		{json.Number("1e"), 1, false},
	} {
		if got := jsonEqual(c.arg, c.member); got != c.want {
			t.Errorf("jsonEqual(%v %T, %v %T) = %v, want %v", c.arg, c.arg, c.member, c.member, got, c.want)
		}
	}
}

func TestToolCallArgsRefusalNamesProperty(t *testing.T) {
	resp, _, _ := dispatchViaJSONRPC(t, NewServer(), `{"count":"7"}`)
	if msg, refused := argsRefusal(resp); !refused || !strings.Contains(msg, "arguments.count") {
		t.Fatalf("refusal=%v msg=%q", refused, msg)
	}
}

func TestToolResultContentNeverNull(t *testing.T) {
	for name, out := range map[string]any{
		"nil []Content":           []Content(nil),
		"bare IsError ToolResult": ToolResult{IsError: true},
		"empty *ToolResult":       &ToolResult{},
	} {
		t.Run(name, func(t *testing.T) {
			s := NewServer()
			_ = s.RegisterTool("t", "", nil, func(context.Context, map[string]any) (any, error) { return out, nil })
			b, err := json.Marshal(callTool(t, s, "t", nil))
			if err != nil || !strings.Contains(string(b), `"content":[]`) {
				t.Fatalf("err=%v reply=%s", err, b)
			}
		})
	}
}

func TestPromptMessagesNeverNull(t *testing.T) {
	s := NewServer()
	mustRegisterPrompt(t, s, "empty", func(context.Context, map[string]string) ([]PromptMessage, error) { return nil, nil })
	b, err := json.Marshal(callRawParams(s, "prompts/get", `{"name":"empty"}`))
	if err != nil || !strings.Contains(string(b), `"messages":[]`) {
		t.Fatalf("err=%v reply=%s", err, b)
	}
}

func TestCallToolForRunsServerGate(t *testing.T) {
	s, ran := NewServer(), 0
	_ = s.RegisterTool("t", "d", nil, func(context.Context, map[string]any) (any, error) { ran++; return "ok", nil })
	s.SetGate(func(context.Context) error { return errors.New("closed") })
	_, err := s.CallToolFor(context.Background(), "t", nil)
	if rpcErr, ok := err.(*RPCError); !ok || rpcErr.Code != ErrInvalidParams || rpcErr.Message != "closed" || ran != 0 {
		t.Fatalf("SECURITY: [authz] CallToolFor under refusing gate: err=%v ran=%d", err, ran)
	}
	s.SetGate(func(context.Context) error { return nil })
	if out, err := s.CallToolFor(context.Background(), "t", nil); err != nil || out != "ok" || ran != 1 {
		t.Fatalf("allowing gate: out=%v err=%v ran=%d", out, err, ran)
	}
}

func TestHasToolSeesGatedTools(t *testing.T) {
	s := NewServer()
	_ = s.RegisterTool("hidden_tool", "d", nil, func(context.Context, map[string]any) (any, error) { return nil, nil })
	s.SetCallGate(func(string) error { return context.Canceled })
	if len(s.ListTools()) != 0 || !s.HasTool("hidden_tool") || s.HasTool("absent_tool") {
		t.Fatalf("ListTools=%d HasTool(hidden)=%v HasTool(absent)=%v", len(s.ListTools()), s.HasTool("hidden_tool"), s.HasTool("absent_tool"))
	}
}

func TestEmptyListsAreArrays(t *testing.T) {
	s := NewServer()
	_ = s.RegisterTool("hidden", "", nil, func(context.Context, map[string]any) (any, error) { return nil, nil })
	s.SetCallGate(func(string) error { return errors.New("no") })
	for _, method := range []string{"tools/list", "prompts/list", "resources/list", "resources/templates/list"} {
		body := postRPC(s, `{"jsonrpc":"2.0","id":1,"method":"`+method+`"}`).Body.String()
		if strings.Contains(body, ":null") || !strings.Contains(body, ":[]") {
			t.Errorf("%s answered %s, want empty array", method, body)
		}
	}
}

func TestGatedListsSortByTheirKey(t *testing.T) {
	s := NewServer()
	uris := []string{"ui://x", "ui://z", "ui://y"}
	for i, name := range []string{"c", "a", "b"} {
		mustRegisterPrompt(t, s, name, noopPrompt)
		mustRegisterResource(t, s, uris[i], name)
		mustRegisterTemplate(t, s, uris[i]+"/{id}", name)
	}
	for _, tc := range []struct {
		method, key, field string
		want               []string
	}{
		{"prompts/list", "prompts", "name", []string{"a", "b", "c"}},
		{"resources/list", "resources", "uri", []string{"ui://x", "ui://y", "ui://z"}},
		{"resources/templates/list", "resourceTemplates", "uriTemplate", []string{"ui://x/{id}", "ui://y/{id}", "ui://z/{id}"}},
	} {
		pages := walkList(t, s, context.Background(), tc.method)
		if got := pageFieldNames(pages[0], tc.key, tc.field); len(pages) != 1 || !slices.Equal(got, tc.want) {
			t.Errorf("%s: %d pages, first %v, want %v", tc.method, len(pages), got, tc.want)
		}
	}
}

func TestCursorSecretIsSharedAcrossServers(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	a, b := NewServer(), NewServer()
	a.SetCursorSecret(key)
	b.SetCursorSecret(key)
	cursor := a.encodeListCursor("tools/list", 100)
	if off, err := b.decodeListCursor("tools/list", cursor); err != nil || off != 100 {
		t.Fatalf("shared secret: offset=%d err=%v", off, err)
	}
	if _, err := NewServer().decodeListCursor("tools/list", cursor); err == nil {
		t.Fatal("server with random key accepted cursor")
	}
}

func TestCursorSecretIsCopied(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	s := NewServer()
	s.SetCursorSecret(key)
	cursor := s.encodeListCursor("tools/list", 100)
	key[0] ^= 0xff
	if _, err := s.decodeListCursor("tools/list", cursor); err != nil {
		t.Fatalf("mutating caller slice changed key: %v", err)
	}
}
