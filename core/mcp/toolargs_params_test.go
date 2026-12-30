package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/stream"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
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
		mustOK(t, s.RegisterTool("t_open", "d", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return "ok", nil }))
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
			mustOK(t, s.RegisterTool(fmt.Sprintf("t_%03d", i), "d", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return "ok", nil }))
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
		mustOK(t, s.RegisterTool("t", "d", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return "ok", nil }))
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
	mustOK(t, s.RegisterTool("t", "", schema, func(context.Context, map[string]any) (any, error) { return "ok", nil }))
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
	mustOK(t, s.RegisterTool("t", "", map[string]any{"type": "object", "properties": map[string]any{}},
		func(context.Context, map[string]any) (any, error) { calls++; return "ok", nil }))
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
	mustOK(t, s.RegisterTool("ip", "d", map[string]any{"type": "object", "properties": map[string]any{"limit": map[string]any{"type": "integer"}}},
		func(context.Context, map[string]any) (any, error) { ran = true; return "ok", nil }))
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
	mustOK(t, s.RegisterTool("t", "d", nil, func(context.Context, map[string]any) (any, error) { ran++; return "ok", nil }))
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
	mustOK(t, s.RegisterTool("hidden_tool", "d", nil, func(context.Context, map[string]any) (any, error) { return nil, nil }))
	s.SetCallGate(func(string) error { return context.Canceled })
	if len(s.ListTools()) != 0 || !s.HasTool("hidden_tool") || s.HasTool("absent_tool") {
		t.Fatalf("ListTools=%d HasTool(hidden)=%v HasTool(absent)=%v", len(s.ListTools()), s.HasTool("hidden_tool"), s.HasTool("absent_tool"))
	}
}

func TestEmptyListsAreArrays(t *testing.T) {
	s := NewServer()
	mustOK(t, s.RegisterTool("hidden", "", nil, func(context.Context, map[string]any) (any, error) { return nil, nil }))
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

func postRPC(h http.Handler, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func postWithCT(h http.Handler, ct, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func newSecurityTestServer(t *testing.T) *Server {
	t.Helper()
	s := NewServer()
	if err := s.RegisterTool("echo", "Echo", nil, func(_ context.Context, p map[string]any) (any, error) { return p, nil }); err != nil {
		t.Fatal(err)
	}
	return s
}

func oversizedMCPRequestBody(t *testing.T) *bytes.Reader {
	t.Helper()
	params, err := json.Marshal(map[string]any{"name": "echo", "arguments": map[string]any{"payload": strings.Repeat("A", 2<<20)}})
	if err != nil {
		t.Fatal(err)
	}
	reqBody, err := json.Marshal(Request{JSONRPC: "2.0", ID: 1, Method: "tools/call", Params: params})
	if err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(reqBody)
}

func serveHeldSSEGet(t *testing.T, s *Server, h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r = r.WithContext(ctx)
	w, done := httptest.NewRecorder(), make(chan struct{})
	go func() { defer close(done); h.ServeHTTP(w, r) }()
	for deadline := time.Now().Add(3 * time.Second); sseRegistryCount(s) == 0; time.Sleep(2 * time.Millisecond) {
		select {
		case <-done:
			return w
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("SSE GET handler neither registered a subscriber nor returned")
		}
	}
	cancel()
	<-done
	return w
}

func rpcReplies(t *testing.T, body string) map[string]string {
	t.Helper()
	s := NewServer()
	var buf bytes.Buffer
	if err := s.ServeStdio(context.Background(), strings.NewReader(body+"\n"), &buf); err != nil {
		t.Fatalf("ServeStdio: %v", err)
	}
	return map[string]string{
		"ServeHTTP":  postRPC(s, body).Body.String(),
		"ServeSSE":   postRPC(s.ServeSSE("/mcp"), body).Body.String(),
		"ServeStdio": buf.String(),
	}
}

func rpcErrorOf(t *testing.T, transport, reply string) (any, *RPCError) {
	t.Helper()
	var resp Response
	if err := json.Unmarshal([]byte(reply), &resp); err != nil {
		t.Fatalf("%s reply %q: %v", transport, reply, err)
	}
	if resp.Error == nil {
		t.Fatalf("%s answered %q, want error", transport, reply)
	}
	return resp.ID, resp.Error
}

func postWithVersionHeader(t *testing.T, h http.Handler, body string, versions ...string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	for _, v := range versions {
		r.Header.Add(ProtocolVersionHeader, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestToolResultEncodeFailureIsError(t *testing.T) {
	nan := map[string]any{"score": math.NaN()}
	for name, out := range map[string]any{
		"plain value":            nan,
		"structured only":        ToolResult{Structured: nan},
		"structured beside text": &ToolResult{Content: []Content{TextContent("hi")}, Structured: nan},
	} {
		t.Run(name, func(t *testing.T) {
			s := NewServer()
			_ = s.RegisterTool("bad", "", nil, func(context.Context, map[string]any) (any, error) { return out, nil })
			resp := callTool(t, s, "bad", nil)
			if resp.Error == nil || resp.Error.Code != ErrInternalError {
				t.Fatalf("got result=%#v err=%#v, want internal error", resp.Result, resp.Error)
			}
			if strings.Contains(resp.Error.Message, "NaN") || strings.Contains(resp.Error.Message, "unsupported") {
				t.Fatalf("encode error leaked: %q", resp.Error.Message)
			}
		})
	}
}

func TestStructuredKeepsTextContent(t *testing.T) {
	s := NewServer()
	_ = s.RegisterTool("ok", "", nil, func(context.Context, map[string]any) (any, error) {
		return ToolResult{Content: []Content{TextContent("hi")}, Structured: map[string]any{"n": 1}}, nil
	})
	resp := callTool(t, s, "ok", nil)
	if out, ok := resp.Result.(toolsCallResult); resp.Error != nil || !ok || len(out.Content) != 1 || out.Content[0].Text != "hi" {
		t.Fatalf("result=%#v err=%#v", resp.Result, resp.Error)
	}
}

func TestHugeNumericIDEchoed(t *testing.T) {
	got := postRPC(NewServer(), `{"jsonrpc":"2.0","id":1e400,"method":"ping"}`).Body.String()
	if !strings.Contains(got, `"id":1e400`) || strings.Contains(got, `"error"`) {
		t.Fatalf("reply %s", got)
	}
}

func TestEnvelopeErrorCodes(t *testing.T) {
	for _, c := range []struct {
		name, body string
		code       int
	}{
		{"malformed JSON", `{"jsonrpc":"2.0","id":1,`, ErrParse},
		{"duplicate key", `{"jsonrpc":"2.0","id":1,"id":2,"method":"ping"}`, ErrInvalidRequest},
		{"wrong version", `{"jsonrpc":"1.0","id":1,"method":"ping"}`, ErrInvalidRequest},
	} {
		for transport, reply := range rpcReplies(t, c.body) {
			if _, e := rpcErrorOf(t, transport, reply); e.Code != c.code {
				t.Errorf("%s on %s: code=%d want=%d", c.name, transport, e.Code, c.code)
			}
		}
	}
}

func TestNonScalarIDRefused(t *testing.T) {
	for _, id := range []string{`true`, `{"a":1}`, `[1]`} {
		for transport, reply := range rpcReplies(t, `{"jsonrpc":"2.0","id":`+id+`,"method":"ping"}`) {
			if gotID, e := rpcErrorOf(t, transport, reply); e.Code != ErrInvalidRequest || gotID != nil {
				t.Errorf("id %s on %s: code=%d id=%v", id, transport, e.Code, gotID)
			}
		}
	}
	s := NewServer()
	for _, id := range []any{true, map[string]any{"a": 1}, []any{1}} {
		if r := s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: id, Method: "ping"}); r.Error == nil || r.Error.Code != ErrInvalidRequest || r.ID != nil {
			t.Errorf("HandleRequest id %v: %+v", id, r)
		}
	}
	for _, id := range []any{"a", 7, 7.5, nil} {
		if r := s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: id, Method: "ping"}); r.Error != nil {
			t.Errorf("HandleRequest id %v refused: %v", id, r.Error)
		}
	}
}

func TestIDLessInvalidRequestAnswered(t *testing.T) {
	for _, body := range []string{`null`, `{}`, `{"jsonrpc":"1.0","method":"ping"}`, `{"jsonrpc":"2.0"}`} {
		for transport, reply := range rpcReplies(t, body) {
			if reply == "" {
				t.Errorf("%s: %s got no reply", transport, body)
				continue
			}
			if id, e := rpcErrorOf(t, transport, reply); e.Code != ErrInvalidRequest || id != nil {
				t.Errorf("%s: %s code=%d id=%v", transport, body, e.Code, id)
			}
		}
	}
}

func TestIDLessMessageGetsNoReply(t *testing.T) {
	const ping = `{"jsonrpc":"2.0","method":"ping"}`
	s := NewServer()
	for name, h := range map[string]http.Handler{"ServeHTTP": s, "ServeSSE": s.ServeSSE("/mcp")} {
		if rec := postRPC(h, ping); rec.Code != http.StatusAccepted || rec.Body.Len() != 0 {
			t.Errorf("%s answered id-less ping: %d %q", name, rec.Code, rec.Body.String())
		}
	}
	var buf bytes.Buffer
	if err := s.ServeStdio(context.Background(), strings.NewReader(ping+"\n"), &buf); err != nil || buf.Len() != 0 {
		t.Errorf("ServeStdio err=%v out=%q", err, buf.String())
	}
	for transport, reply := range rpcReplies(t, `{"jsonrpc":"2.0","id":null,"method":"ping"}`) {
		var resp Response
		if err := json.Unmarshal([]byte(reply), &resp); err != nil || resp.Error != nil || resp.Result == nil {
			t.Errorf("%s null-id ping: %q", transport, reply)
		}
	}
}

func TestMCPRejectsForeignOrigin(t *testing.T) {
	postOrigin := func(origin, host string) int {
		r := httptest.NewRequest("POST", "http://app.example.com/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		r.Header.Set("Content-Type", "application/json")
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if host != "" {
			r.Host = host
		}
		w := httptest.NewRecorder()
		NewServer().ServeHTTP(w, r)
		return w.Code
	}
	for _, tc := range []struct {
		name, origin string
		want403      bool
	}{
		{"foreign origin rejected", "https://evil.example", true},
		{"same origin allowed", "http://app.example.com", false},
		{"no origin allowed (curl/stdio clients)", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := postOrigin(tc.origin, "app.example.com"); (got == 403) != tc.want403 {
				t.Fatalf("status=%d want403=%v", got, tc.want403)
			}
		})
	}
}

func TestMCPHostPinRejectsRebind(t *testing.T) {
	call := func(pinned []string, host string) int {
		s := NewServer()
		if pinned != nil {
			s.SetAllowedHosts(pinned)
		}
		r := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Host = host
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w.Code
	}
	pins := []string{"127.0.0.1:8080", "localhost:8080"}
	if got := call(pins, "evil.test:8080"); got != 403 {
		t.Errorf("rebound Host got %d, want 403", got)
	}
	if got := call(pins, "127.0.0.1:8080"); got == 403 {
		t.Error("pinned loopback Host rejected")
	}
	if got := call(nil, "app.example.com"); got == 403 {
		t.Error("unpinned server rejected ordinary Host")
	}
}

func TestSSEGetHandlerEnforcesOrigin(t *testing.T) {
	get := func(origin, host string) int {
		s := NewServer()
		r := httptest.NewRequest("GET", "http://app.example.com/mcp", nil)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		r.Host = host
		return serveHeldSSEGet(t, s, s.ServeSSE("/mcp"), r).Code
	}
	if got := get("https://evil.example", "app.example.com"); got != 403 {
		t.Errorf("SECURITY: [csrf] cross-origin SSE GET got %d, want 403", got)
	}
	if got := get("http://app.example.com", "app.example.com"); got == 403 {
		t.Error("same-origin SSE GET rejected")
	}
	if got := get("", "app.example.com"); got == 403 {
		t.Error("originless SSE GET rejected")
	}
}

func TestLoopbackPinDoesNotImplyLoopbackBind(t *testing.T) {
	call := func(host string) int {
		s := NewServer()
		s.SetRequireLoopbackHost(true)
		r := httptest.NewRequest("POST", "http://192.168.1.20:8080/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Host = host
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w.Code
	}
	if got := call("192.168.1.20:8080"); got != 403 {
		t.Errorf("loopback pin accepted LAN Host: %d", got)
	}
	if got := call("localhost:8080"); got == 403 {
		t.Log("forged loopback Host refused")
	}
	src, err := os.ReadFile("transport.go")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(src)
	i := strings.Index(doc, "// SetRequireLoopbackHost")
	if i < 0 || !strings.Contains(doc[i:min(i+900, len(doc))], "bind") {
		t.Fatalf("SECURITY: [exposure] SetRequireLoopbackHost doc missing bind warning")
	}
}

func postFetchMeta(allowed, origins, fetchSites []string) int {
	s := NewServer()
	if len(allowed) > 0 {
		s.SetAllowedOrigins(allowed)
	}
	r := httptest.NewRequest("POST", "http://app.example.com/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Host = "app.example.com"
	for _, o := range origins {
		r.Header.Add("Origin", o)
	}
	for _, fs := range fetchSites {
		r.Header.Add("Sec-Fetch-Site", fs)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w.Code
}

func TestMCPRefusesCrossSiteFetchMetadata(t *testing.T) {
	for _, tc := range []struct {
		name       string
		allowed    []string
		origins    []string
		fetchSites []string
	}{
		{"cross-site without Origin", nil, nil, []string{"cross-site"}},
		{"two-line mixed-case Sec-Fetch-Site", nil, nil, []string{"same-origin", "Cross-Site"}},
		{"same-site scheme downgrade without allowlist", nil, []string{"https://app.example.com"}, []string{"same-site"}},
		{"same-site with unrelated allowlist", []string{"https://tunnel.example"}, []string{"http://app.example.com"}, []string{"SAME-SITE"}},
		{"duplicate Origin under cross-site", []string{"https://tunnel.example"}, []string{"https://tunnel.example", "https://evil.example"}, []string{"cross-site"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := postFetchMeta(tc.allowed, tc.origins, tc.fetchSites); got != 403 {
				t.Errorf("SECURITY: [csrf-fetchmeta] %s got %d, want 403", tc.name, got)
			}
		})
	}
	if got := postFetchMeta(nil, []string{"http://app.example.com"}, []string{"same-origin"}); got == 403 {
		t.Errorf("control same-origin refused: %d", got)
	}
	if got := postFetchMeta([]string{"https://tunnel.example"}, []string{"https://tunnel.example"}, []string{"cross-site"}); got == 403 {
		t.Errorf("control allow-listed cross-site refused: %d", got)
	}
	s := NewServer()
	r := httptest.NewRequest("GET", "http://app.example.com/mcp", nil)
	r.Host = "app.example.com"
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	if got := serveHeldSSEGet(t, s, s.ServeSSE("/mcp"), r).Code; got != 403 {
		t.Errorf("cross-site SSE GET without Origin got %d, want 403", got)
	}
}

func TestServeStdioReturnsOnCancelWhileIdle(t *testing.T) {
	in, w := io.Pipe()
	defer w.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- NewServer().ServeStdio(ctx, in, io.Discard) }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ServeStdio=%v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ServeStdio stayed blocked after cancel")
	}
}

type failWriter struct{ err error }

func (w failWriter) Write([]byte) (int, error) { return 0, w.err }

func TestServeStdioReturnsWriteError(t *testing.T) {
	closed := errors.New("closed pipe")
	for name, input := range map[string]string{
		"reply":          `{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n",
		"envelope error": `{"jsonrpc":"2.0","id":1` + "\n",
		"line too long":  strings.Repeat("x", maxMCPBodyBytes+1) + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			if err := NewServer().ServeStdio(context.Background(), strings.NewReader(input+`{"jsonrpc":"2.0","id":2,"method":"ping"}`+"\n"), failWriter{closed}); !errors.Is(err, closed) {
				t.Errorf("ServeStdio=%v, want write error", err)
			}
		})
	}
}

func TestStdioEnvelopeAmbiguityRefused(t *testing.T) {
	var execs atomic.Int32
	s := NewServer()
	mustOK(t, s.RegisterTool("t", "records args", map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}}},
		func(_ context.Context, p map[string]any) (any, error) {
			execs.Add(1)
			name, _ := p["name"].(string)
			return "ran:" + name, nil
		}))
	shapes := []struct{ name, line string }{
		{"duplicate method", `{"jsonrpc":"2.0","id":1,"method":"tools/call","method":"ping","params":{"name":"t","arguments":{"name":"first"}}}`},
		{"case-folded params", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"t","arguments":{"name":"first"}},"Params":{"name":"t","arguments":{"name":"smuggled"}}}`},
		{"duplicate id", `{"jsonrpc":"2.0","id":1,"id":2,"method":"tools/call","params":{"name":"t","arguments":{"name":"first"}}}`},
	}
	var out bytes.Buffer
	var in strings.Builder
	for _, sh := range shapes {
		in.WriteString(sh.line + "\n")
	}
	if err := s.ServeStdio(context.Background(), strings.NewReader(in.String()), &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != len(shapes) {
		t.Fatalf("stdio answered %d lines, want %d", len(lines), len(shapes))
	}
	for i, sh := range shapes {
		if _, err := rpcErrorOf(t, "stdio:"+sh.name, lines[i]); err == nil {
			t.Errorf("SECURITY: [stdio-envelope] %s executed", sh.name)
		}
		if rec := postRPC(s, sh.line); rec.Code != http.StatusBadRequest {
			t.Errorf("control %s: HTTP status=%d want 400", sh.name, rec.Code)
		}
	}
	if execs.Load() != 0 {
		t.Fatalf("SECURITY: [stdio-envelope] %d ambiguous envelopes reached handler", execs.Load())
	}
}

func TestUnencodableResponseAnswered(t *testing.T) {
	s := NewServer()
	mustOK(t, s.RegisterTool("nan", "", nil, func(context.Context, map[string]any) (any, error) {
		return []Content{{Type: "text", Text: "x", Meta: map[string]any{"score": math.NaN()}}}, nil
	}))
	const call = `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"nan"}}`
	assertInternal := func(t *testing.T, label, body string) {
		t.Helper()
		var resp struct {
			ID    json.Number `json:"id"`
			Error *RPCError   `json:"error"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(body)), &resp); err != nil || resp.ID != "7" || resp.Error == nil || resp.Error.Code != ErrInternalError {
			t.Fatalf("%s: reply=%q err=%v", label, body, err)
		}
		if strings.Contains(body, "NaN") || strings.Contains(body, "unsupported") {
			t.Fatalf("%s: encode error leaked: %q", label, body)
		}
	}
	t.Run("ServeHTTP", func(t *testing.T) { assertInternal(t, "ServeHTTP", postRPC(s, call).Body.String()) })
	t.Run("ServeSSE json", func(t *testing.T) { assertInternal(t, "ServeSSE", postRPC(s.ServeSSE("/mcp"), call).Body.String()) })
	t.Run("ServeSSE event-stream", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(call))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
		rec := httptest.NewRecorder()
		s.ServeSSE("/mcp").ServeHTTP(rec, req)
		events := parseSSEEvents(rec.Body.String())
		if len(events) != 1 {
			t.Fatalf("SSE reply=%q", rec.Body.String())
		}
		assertInternal(t, "ServeSSE event-stream", events[0].data)
	})
	t.Run("ServeStdio", func(t *testing.T) {
		var out bytes.Buffer
		if err := s.ServeStdio(context.Background(), strings.NewReader(call+"\n"), &out); err != nil {
			t.Fatal(err)
		}
		assertInternal(t, "ServeStdio", out.String())
	})
}

func assertFallbackLine(t *testing.T, label string, got []byte, wantID, wantMsg string) {
	t.Helper()
	var wire struct {
		ID    json.RawMessage `json:"id"`
		Error *RPCError       `json:"error"`
	}
	if len(got) == 0 || got[len(got)-1] != '\n' || json.Unmarshal(got, &wire) != nil || string(wire.ID) != wantID || wire.Error == nil || wire.Error.Code != ErrInternalError || wire.Error.Message != wantMsg {
		t.Fatalf("%s: got %q, want id=%s msg=%q", label, got, wantID, wantMsg)
	}
}

func TestMarshalJSONRPCLine(t *testing.T) {
	got := MarshalJSONRPCLine(Response{JSONRPC: "2.0", ID: 7, Result: "ok"}, 7, "fallback")
	var resp Response
	if len(got) == 0 || got[len(got)-1] != '\n' || json.Unmarshal(got, &resp) != nil || resp.Result != "ok" {
		t.Fatalf("unexpected encoded response %q", got)
	}
	bad := Response{JSONRPC: "2.0", Result: math.NaN()}
	for _, tc := range []struct {
		name   string
		id     any
		wantID string
	}{{"int", 7, "7"}, {"string", "req-1", `"req-1"`}, {"raw number", json.RawMessage(`-3`), "-3"}, {"nil raw", json.RawMessage(nil), "null"}} {
		assertFallbackLine(t, tc.name, MarshalJSONRPCLine(bad, tc.id, "custom fallback"), tc.wantID, "custom fallback")
	}
	for _, id := range []any{math.NaN(), func() {}, json.RawMessage{}, json.RawMessage("{")} {
		assertFallbackLine(t, "unencodable id", MarshalJSONRPCLine(bad, id, "last resort"), "null", "last resort")
	}
}

func TestNumericIDEchoedExactly(t *testing.T) {
	const ping, want = `{"jsonrpc":"2.0","id":9007199254740993,"method":"ping"}`, `"id":9007199254740993`
	for tr, reply := range rpcReplies(t, ping) {
		if !strings.Contains(reply, want) {
			t.Errorf("%s reply=%s want %s", tr, reply, want)
		}
	}
}

func TestHTTPNotificationGetsNoReply(t *testing.T) {
	const note = `{"jsonrpc":"2.0","method":"notifications/initialized"}`
	s := NewServer()
	for name, h := range map[string]http.Handler{"ServeHTTP": s, "ServeSSE": s.ServeSSE("/mcp")} {
		if rec := postRPC(h, note); rec.Code != http.StatusAccepted || rec.Body.Len() != 0 {
			t.Errorf("%s: %d %q", name, rec.Code, rec.Body.String())
		}
	}
	if rec := postRPC(s, `{"jsonrpc":"2.0","id":1,"method":"notifications/initialized"}`); rec.Code != http.StatusOK || rec.Body.Len() == 0 {
		t.Errorf("id-carrying notification: %d %q", rec.Code, rec.Body.String())
	}
}

func checkOversized(t *testing.T, h http.Handler) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/mcp", oversizedMCPRequestBody(t))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("SECURITY: [mcp-body] oversized body returned %d, want 413", rec.Code)
	}
}

func TestServeHTTP_RejectsOversizedBody(t *testing.T) { checkOversized(t, newSecurityTestServer(t)) }
func TestServeSSEPost_RejectsOversizedBody(t *testing.T) {
	checkOversized(t, newSecurityTestServer(t).ServeSSE("/mcp"))
}

func checkUnsupportedCT(t *testing.T, h http.Handler, ct string) {
	t.Helper()
	if rec := postWithCT(h, ct, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("SECURITY: [mcp-http] accepted Content-Type %q with %d", ct, rec.Code)
	}
}

func TestServeHTTP_RejectsTextPlain(t *testing.T) {
	checkUnsupportedCT(t, newSecurityTestServer(t), "text/plain")
}
func TestServeHTTP_RejectsMissingContentType(t *testing.T) {
	checkUnsupportedCT(t, newSecurityTestServer(t), "")
}
func TestServeSSEPost_RejectsTextPlain(t *testing.T) {
	checkUnsupportedCT(t, newSecurityTestServer(t).ServeSSE("/mcp"), "text/plain")
}
func TestServeSSEPost_RejectsMissingContentType(t *testing.T) {
	checkUnsupportedCT(t, newSecurityTestServer(t).ServeSSE("/mcp"), "")
}

func TestServeHTTP_SetsNoStore(t *testing.T) {
	if got := postRPC(newSecurityTestServer(t), `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`).Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control=%q, want no-store", got)
	}
}

func TestServeSSEGet_SetsNoStore(t *testing.T) {
	s := newSecurityTestServer(t)
	rec := serveHeldSSEGet(t, s, s.ServeSSE("/mcp"), httptest.NewRequest(http.MethodGet, "/mcp", nil))
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control=%q, want no-store", got)
	}
}

func TestStreamSSE_StripsInjectedEventNewlines(t *testing.T) {
	var buf bytes.Buffer
	StreamSSE(&buf, "message\nadmin", `{"ok":true}`)
	if strings.Contains(buf.String(), "event: message\nadmin") || strings.Contains(buf.String(), "\nadmin\n") {
		t.Fatalf("SECURITY: [mcp-sse] retained newline in event name: %q", buf.String())
	}
}

func TestStreamSSE_StripsInjectedEventNUL(t *testing.T) {
	var buf bytes.Buffer
	StreamSSE(&buf, "message\x00admin", `{"ok":true}`)
	if strings.Contains(buf.String(), "\x00") {
		t.Fatalf("SECURITY: [mcp-sse] retained NUL in event name: %q", buf.String())
	}
}

func checkSSESingleEventPayload(t *testing.T, payload string) {
	t.Helper()
	var buf bytes.Buffer
	StreamSSE(&buf, "message", payload)
	evs := parseSSEEvents(buf.String())
	if len(evs) != 1 || evs[0].event != "message" || evs[0].data != payload {
		t.Fatalf("SECURITY: [mcp-sse] got %+v raw=%q", evs, buf.String())
	}
}

func TestStreamSSE_DataCannotInjectSecondEvent(t *testing.T) {
	checkSSESingleEventPayload(t, "hello\n\nevent: forged\ndata: owned")
}
func TestStreamSSE_DataCannotInjectIDDirective(t *testing.T) {
	checkSSESingleEventPayload(t, "hello\nid: forged")
}
func TestStreamSSE_DataCannotInjectRetryDirective(t *testing.T) {
	checkSSESingleEventPayload(t, "hello\nretry: 1")
}

func TestTransportSmugglingNeverSkipsGate(t *testing.T) {
	var calls atomic.Int32
	s := NewServer()
	s.SetGate(requireUser)
	mustOK(t, s.RegisterTool("secret", "Secret", nil, func(context.Context, map[string]any) (any, error) { calls.Add(1); return "pwned", nil }))
	sse := s.ServeSSE("/mcp")
	for _, tc := range []struct{ name, body string }{
		{"batch", `[{"jsonrpc":"2.0","id":1,"method":"initialize"},{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"secret"}}]`},
		{"notification", `{"jsonrpc":"2.0","method":"tools/call","params":{"name":"secret"}}`},
		{"init-params", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","name":"secret","arguments":{}}}`},
		{"concat", `{"jsonrpc":"2.0","id":1,"method":"initialize"}{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"secret"}}`},
	} {
		for name, h := range map[string]http.Handler{"ServeHTTP": s, "ServeSSE": sse} {
			if body := postRPC(h, tc.body).Body.String(); strings.Contains(body, "pwned") {
				t.Errorf("SECURITY: [authz] %s %s executed gated tool: %s", name, tc.name, body)
			}
		}
		var out bytes.Buffer
		if err := s.ServeStdio(context.Background(), strings.NewReader(tc.body+"\n"), &out); err != nil || strings.Contains(out.String(), "pwned") {
			t.Errorf("SECURITY: [authz] ServeStdio %s err=%v out=%s", tc.name, err, out.String())
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("SECURITY: [authz] smuggling invoked tool %d times", calls.Load())
	}
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"secret"}}`))
	req = req.WithContext(authed(req.Context()))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "pwned") {
		t.Fatalf("authenticated control failed: %d %s", rec.Code, rec.Body.String())
	}
}

func assertBadVersionResp(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	var resp struct {
		ID    any `json:"id"`
		Error struct {
			Code int `json:"code"`
			Data struct {
				Supported []string `json:"supported"`
			} `json:"data"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp.Error.Code != ErrInvalidRequest || resp.ID != float64(7) ||
		strings.Join(resp.Error.Data.Supported, ",") != strings.Join(SupportedProtocolVersions(), ",") {
		t.Fatalf("unexpected 400 body: %s", w.Body)
	}
}

func TestVersionHeaderRefusesUnsupported(t *testing.T) {
	s := NewServer()
	const list = `{"jsonrpc":"2.0","id":7,"method":"tools/list"}`
	cases := []struct {
		name     string
		versions []string
		want     int
	}{
		{"absent", nil, http.StatusOK},
		{"newest handshake", []string{LatestHandshakeVersion}, http.StatusOK},
		{"older supported", []string{"2025-03-26"}, http.StatusOK},
		{"unknown", []string{"2099-01-01"}, http.StatusBadRequest},
		{"dropped revision", []string{"2024-11-05"}, http.StatusBadRequest},
		{"empty", []string{""}, http.StatusBadRequest},
		{"repeated", []string{LatestHandshakeVersion, LatestHandshakeVersion}, http.StatusBadRequest},
	}
	for name, h := range map[string]http.Handler{"ServeHTTP": s, "ServeSSE": s.ServeSSE("/mcp")} {
		t.Run(name, func(t *testing.T) {
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					w := postWithVersionHeader(t, h, list, tc.versions...)
					if w.Code != tc.want {
						t.Fatalf("status=%d want=%d body=%s", w.Code, tc.want, w.Body)
					}
					if tc.want == http.StatusBadRequest {
						assertBadVersionResp(t, w)
					}
				})
			}
		})
	}
}

func TestVersionHeaderLeavesInitializeToNegotiation(t *testing.T) {
	w := postWithVersionHeader(t, NewServer(), `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2099-01-01"}}`, "2099-01-01")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"protocolVersion":"`+LatestHandshakeVersion+`"`) {
		t.Fatalf("initialize=%d %s", w.Code, w.Body)
	}
}

func TestVersionHeaderRefusesNotification(t *testing.T) {
	if w := postWithVersionHeader(t, NewServer(), `{"jsonrpc":"2.0","method":"notifications/initialized"}`, "2099-01-01"); w.Code != http.StatusBadRequest {
		t.Fatalf("status=%d want 400", w.Code)
	}
}

func TestVersionHeaderRefusesStream(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	r := httptest.NewRequest(http.MethodGet, "/mcp", nil).WithContext(ctx)
	r.Header.Set(ProtocolVersionHeader, "2099-01-01")
	w := httptest.NewRecorder()
	NewServer().ServeSSE("/mcp").ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status=%d want 400", w.Code)
	}
}

func TestVersionHeaderRefusalNullsInvalidID(t *testing.T) {
	s := NewServer()
	for name, h := range map[string]http.Handler{"ServeHTTP": s, "ServeSSE": s.ServeSSE("/mcp")} {
		w := postWithVersionHeader(t, h, `{"jsonrpc":"2.0","id":{"x":1},"method":"tools/list"}`, "2099-01-01")
		var resp map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || w.Code != http.StatusBadRequest || resp["id"] != nil {
			t.Fatalf("%s=%d %s (err=%v)", name, w.Code, w.Body, err)
		}
	}
}

func TestVersionHeaderRepeatedSaysRepeated(t *testing.T) {
	w := postWithVersionHeader(t, NewServer(), `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, "2025-06-18", "2025-06-18")
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "repeated "+ProtocolVersionHeader) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestVersionHeaderOpensStreamWhenSupported(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	srv := httptest.NewServer(NewServer().ServeSSE("/mcp"))
	defer srv.Close()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/mcp", nil)
	req.Header.Set(ProtocolVersionHeader, "2025-06-18")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if first, err := bufio.NewReader(resp.Body).ReadString('\n'); resp.StatusCode != http.StatusOK || err != nil || first != "event: endpoint\n" {
		t.Fatalf("GET=%d first=%q err=%v", resp.StatusCode, first, err)
	}
}

func TestInitializeNegotiatesVersion(t *testing.T) {
	for _, tc := range []struct{ name, params, want string }{
		{"echo newest", `{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"c","version":"1"}}`, "2025-11-25"},
		{"echo 2025-06-18", `{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"c","version":"1"}}`, "2025-06-18"},
		{"echo older supported", `{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"c","version":"1"}}`, "2025-03-26"},
		{"modern revision is not a handshake", `{"protocolVersion":"2026-07-28","capabilities":{}}`, LatestHandshakeVersion},
		{"unknown future version", `{"protocolVersion":"2099-01-01","capabilities":{}}`, LatestHandshakeVersion},
		{"unsupported old version", `{"protocolVersion":"2024-11-05","capabilities":{}}`, LatestHandshakeVersion},
		{"empty version", `{"protocolVersion":"","capabilities":{}}`, LatestHandshakeVersion},
		{"missing version", `{"capabilities":{}}`, LatestHandshakeVersion},
		{"non-string version", `{"protocolVersion":20250326}`, LatestHandshakeVersion},
		{"no params", ``, LatestHandshakeVersion},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := Request{JSONRPC: "2.0", ID: 1, Method: "initialize"}
			if tc.params != "" {
				req.Params = json.RawMessage(tc.params)
			}
			resp := NewServer().HandleRequest(context.Background(), req)
			m, _ := resp.Result.(map[string]any)
			if resp.Error != nil || m["protocolVersion"] != tc.want {
				t.Fatalf("err=%v protocolVersion=%v want=%s", resp.Error, m["protocolVersion"], tc.want)
			}
		})
	}
}

func TestSupportedProtocolVersionsList(t *testing.T) {
	list := SupportedProtocolVersions()
	if len(list) < 2 || list[0] != LatestProtocolVersion {
		t.Fatalf("SupportedProtocolVersions()=%v", list)
	}
	list[0] = "mutated"
	if SupportedProtocolVersions()[0] != LatestProtocolVersion {
		t.Fatal("SupportedProtocolVersions aliased internal slice")
	}
}

func TestInitialize(t *testing.T) {
	s := NewServer()
	s.SetServerName("acme")
	resp := s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "initialize"})
	m, ok := resp.Result.(map[string]any)
	caps, _ := m["capabilities"].(map[string]any)
	si, _ := m["serverInfo"].(map[string]any)
	if resp.Error != nil || !ok || m["protocolVersion"] == nil || caps["tools"] == nil || si["name"] != "acme" || si["version"] == "" {
		t.Fatalf("initialize=%+v", resp)
	}
}

func TestPing(t *testing.T) {
	if resp := NewServer().HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 7, Method: "ping"}); resp.Error != nil || resp.Result == nil {
		t.Fatalf("ping=%+v", resp)
	}
}

func TestInitialize_KeepsToolsListWorking(t *testing.T) {
	s := NewServer()
	mustOK(t, s.RegisterTool("ping", "pong", nil, func(context.Context, map[string]any) (any, error) { return "pong", nil }))
	if list := s.HandleRequest(context.Background(), Request{JSONRPC: "2.0", ID: 1, Method: "tools/list"}); list.Error != nil {
		t.Fatalf("tools/list=%v", list.Error)
	}
}

type sseEvent struct{ event, data string }

func parseSSEEvents(s string) []sseEvent {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	var events []sseEvent
	var cur sseEvent
	var dataLines []string
	dispatch := func() {
		if len(dataLines) > 0 || cur.event != "" {
			cur.data = strings.Join(dataLines, "\n")
			events = append(events, cur)
		}
		cur, dataLines = sseEvent{}, nil
	}
	for line := range strings.SplitSeq(s, "\n") {
		if line == "" {
			dispatch()
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, hasColon := strings.Cut(line, ":")
		if hasColon && strings.HasPrefix(value, " ") {
			value = value[1:]
		}
		if field == "event" {
			cur.event = value
		} else if field == "data" {
			dataLines = append(dataLines, value)
		}
	}
	return events
}

func listenBody(id, notifications string) string {
	return `{"jsonrpc":"2.0","id":` + id + `,"method":"subscriptions/listen","params":{` + modernMeta + `,"notifications":` + notifications + `}}`
}

type listenStream struct {
	resp   *http.Response
	lines  *bufio.Reader
	cancel context.CancelFunc
}

func openListen(t *testing.T, url, body string) *listenStream {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url+"/mcp", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set(ProtocolVersionHeader, "2026-07-28")
	req.Header.Set(MethodHeader, "subscriptions/listen")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	ls := &listenStream{resp: resp, lines: bufio.NewReader(resp.Body), cancel: cancel}
	t.Cleanup(func() { cancel(); resp.Body.Close() })
	return ls
}

func (ls *listenStream) next(t *testing.T) map[string]any {
	t.Helper()
	var data strings.Builder
	for {
		line, err := ls.lines.ReadString('\n')
		if err != nil {
			t.Fatalf("stream ended: %v", err)
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case strings.HasPrefix(line, "data: "):
			data.WriteString(strings.TrimPrefix(line, "data: "))
		case line == "" && data.Len() > 0:
			var m map[string]any
			if err := json.Unmarshal([]byte(data.String()), &m); err != nil {
				t.Fatalf("event %q: %v", data.String(), err)
			}
			return m
		}
	}
}

func subscriptionID(m map[string]any) any {
	p, _ := m["params"].(map[string]any)
	meta, _ := p["_meta"].(map[string]any)
	return meta[MetaSubscriptionID]
}

func listenServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	s := modernServer(t)
	mustOK(t, s.RegisterResource("r://b", "b", "text/plain", func(context.Context) (ResourceContents, error) { return ResourceContents{Text: "b"}, nil }))
	srv := httptest.NewServer(s.ServeSSE("/mcp"))
	t.Cleanup(srv.Close)
	return s, srv
}

func waitSubscribers(t *testing.T, s *Server, n int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if sseRegistryCount(s) == n {
			return
		}
	}
	t.Fatalf("server never held %d streams", n)
}

func TestEndpointEventNamesMountPath(t *testing.T) {
	ts := httptest.NewServer(NewServer().ServeSSE("/mcp"))
	t.Cleanup(ts.Close)
	resp, err := ts.Client().Get(ts.URL + "/mcp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	br := bufio.NewReader(resp.Body)
	var lines []string
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("stream ended early: %v", err)
		}
		if line = strings.TrimRight(line, "\r\n"); line == "" {
			break
		}
		lines = append(lines, line)
	}
	if len(lines) != 2 || lines[0] != "event: endpoint" || lines[1] != "data: /mcp" {
		t.Fatalf("first event=%q", lines)
	}
}

func TestListenFiltersAndTags(t *testing.T) {
	s, srv := listenServer(t)
	a := openListen(t, srv.URL, listenBody(`"sub-a"`, `{"toolsListChanged":true,"resourceSubscriptions":["r://a","r://a"]}`))
	if a.resp.StatusCode != http.StatusOK || a.resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("listen=%d %s", a.resp.StatusCode, a.resp.Header.Get("Content-Type"))
	}
	ack := a.next(t)
	p, _ := ack["params"].(map[string]any)
	honored, _ := p["notifications"].(map[string]any)
	if ack["method"] != "notifications/subscriptions/acknowledged" || subscriptionID(ack) != "sub-a" ||
		honored["toolsListChanged"] != true || honored["promptsListChanged"] != nil || len(honored["resourceSubscriptions"].([]any)) != 1 {
		t.Fatalf("ack=%v", ack)
	}
	b := openListen(t, srv.URL, listenBody(`7`, `{"promptsListChanged":true,"resourceSubscriptions":["r://b"]}`))
	if ack := b.next(t); subscriptionID(ack) != float64(7) {
		t.Fatalf("ack=%v", ack)
	}
	waitSubscribers(t, s, 2)
	s.NotifyToolsListChanged()
	s.NotifyPromptsListChanged()
	s.NotifyResourcesListChanged()
	s.NotifyResourceUpdated("r://b")
	s.NotifyResourceUpdated("r://a")
	expect := func(ls *listenStream, id any, method, uri string) {
		t.Helper()
		got := ls.next(t)
		gp, _ := got["params"].(map[string]any)
		if got["method"] != method || subscriptionID(got) != id || (uri != "" && gp["uri"] != uri) {
			t.Fatalf("delivered=%v want %s %s %v", got, method, uri, id)
		}
	}
	expect(a, "sub-a", "notifications/tools/list_changed", "")
	expect(a, "sub-a", "notifications/resources/updated", "r://a")
	expect(b, float64(7), "notifications/prompts/list_changed", "")
	expect(b, float64(7), "notifications/resources/updated", "r://b")
}

func TestListenHonorsResourceGate(t *testing.T) {
	s := modernServer(t)
	mustOK(t, s.RegisterResource("r://secret", "s", "text/plain",
		func(context.Context) (ResourceContents, error) { return ResourceContents{Text: "s"}, nil },
		WithResourceGate(func(context.Context) error { return errors.New("no") })))
	srv := httptest.NewServer(s.ServeSSE("/mcp"))
	t.Cleanup(srv.Close)
	ls := openListen(t, srv.URL, listenBody(`1`, `{"toolsListChanged":true,"resourceSubscriptions":["r://secret"]}`))
	ls.next(t)
	waitSubscribers(t, s, 1)
	s.NotifyResourceUpdated("r://secret")
	s.NotifyToolsListChanged()
	if got := ls.next(t); got["method"] != "notifications/tools/list_changed" {
		t.Fatalf("delivered=%v", got)
	}
}

func TestListenReleasesOnClose(t *testing.T) {
	s, srv := listenServer(t)
	a := openListen(t, srv.URL, listenBody(`1`, `{"resourceSubscriptions":["r://a"]}`))
	a.next(t)
	b := openListen(t, srv.URL, listenBody(`2`, `{"resourceSubscriptions":["r://b"]}`))
	b.next(t)
	waitSubscribers(t, s, 2)
	held := func(uri string) int { s.sseMu.Lock(); defer s.sseMu.Unlock(); return s.listenSubs[uri] }
	if held("r://a") != 1 || held("r://b") != 1 {
		t.Fatalf("held a=%d b=%d", held("r://a"), held("r://b"))
	}
	a.cancel()
	waitSubscribers(t, s, 1)
	if held("r://a") != 0 || held("r://b") != 1 {
		t.Fatalf("after close: held a=%d b=%d", held("r://a"), held("r://b"))
	}
}

func TestListenRefusals(t *testing.T) {
	s, srv := listenServer(t)
	for _, tc := range []struct{ name, notifications string }{
		{"uris not an array", `{"resourceSubscriptions":"r://a"}`},
		{"empty uri", `{"resourceSubscriptions":[""]}`},
		{"flag not a bool", `{"toolsListChanged":"yes"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ls := openListen(t, srv.URL, listenBody(`1`, tc.notifications))
			var out map[string]any
			if err := json.NewDecoder(ls.resp.Body).Decode(&out); err != nil || errCode(out) != ErrInvalidParams {
				t.Fatalf("listen=%v err=%v", out, err)
			}
		})
	}
	s.SetGate(func(context.Context) error { return errors.New("no") })
	ls := openListen(t, srv.URL, listenBody(`1`, `{"toolsListChanged":true}`))
	var out map[string]any
	if err := json.NewDecoder(ls.resp.Body).Decode(&out); err != nil || out["error"] == nil {
		t.Fatalf("refusing gate=%v err=%v", out, err)
	}
}

func TestListenOnlyOnStreamingTransport(t *testing.T) {
	s := modernServer(t)
	if status, out := modernPOST(t, s, listenBody(`1`, `{"toolsListChanged":true}`),
		map[string]string{ProtocolVersionHeader: "2026-07-28", MethodHeader: "subscriptions/listen"}); status != http.StatusNotFound || errCode(out) != ErrMethodNotFound {
		t.Fatalf("ServeHTTP listen=%d %v", status, out)
	}
	if direct := handleJSON(t, s, listenBody(`1`, `{}`)); errCode(direct) != ErrMethodNotFound {
		t.Fatalf("HandleRequest listen=%v", direct)
	}
	discover := `{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{` + modernMeta + `}}`
	hdr := map[string]string{ProtocolVersionHeader: "2026-07-28", MethodHeader: "server/discover"}
	caps := func(out map[string]any) map[string]any {
		r, _ := out["result"].(map[string]any)
		c, _ := r["capabilities"].(map[string]any)
		return c
	}
	_, plain := modernPOST(t, s, discover, hdr)
	if tools, _ := caps(plain)["tools"].(map[string]any); tools == nil || tools["listChanged"] != nil {
		t.Fatalf("ServeHTTP caps=%v", caps(plain))
	}
	_, streaming := modernPOST(t, s.ServeSSE("/mcp"), discover, hdr)
	tools, _ := caps(streaming)["tools"].(map[string]any)
	res, _ := caps(streaming)["resources"].(map[string]any)
	if tools["listChanged"] != true || res["subscribe"] != true || res["listChanged"] != true {
		t.Fatalf("ServeSSE caps=%v", caps(streaming))
	}
}

func TestListenRefusesAmbiguousEnvelope(t *testing.T) {
	_, srv := listenServer(t)
	for _, tc := range []struct {
		name, body string
		code       float64
	}{
		{"object id", strings.Replace(listenBody(`1`, `{}`), `"id":1`, `"id":{"x":1}`, 1), ErrInvalidRequest},
		{"duplicate filter key", listenBody(`1`, `{"toolsListChanged":false,"toolsListChanged":true}`), ErrInvalidRequest},
		{"case-folded filter key", listenBody(`1`, `{"toolsListChanged":true,"TOOLSLISTCHANGED":true}`), ErrInvalidRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ls := openListen(t, srv.URL, tc.body)
			var out map[string]any
			if err := json.NewDecoder(ls.resp.Body).Decode(&out); err != nil || errCode(out) != tc.code {
				t.Fatalf("listen=%v err=%v want=%v", out, err, tc.code)
			}
		})
	}
}

func TestListenCapsURIsPerCaller(t *testing.T) {
	s, srv := listenServer(t)
	parts := make([]string, maxResourceSubscriptionsPerCaller)
	for i := range parts {
		parts[i] = `"r://a/` + strings.Repeat("x", i%7) + string(rune('a'+i%26)) + "/" + strconv.Itoa(i) + `"`
	}
	a := openListen(t, srv.URL, listenBody(`1`, `{"resourceSubscriptions":[`+strings.Join(parts, ",")+`]}`))
	if ack := a.next(t); ack["method"] != "notifications/subscriptions/acknowledged" {
		t.Fatalf("first stream=%v", ack)
	}
	waitSubscribers(t, s, 1)
	b := openListen(t, srv.URL, listenBody(`2`, `{"resourceSubscriptions":["r://one-more"]}`))
	var out map[string]any
	if err := json.NewDecoder(b.resp.Body).Decode(&out); err != nil || errCode(out) != ErrInvalidParams {
		t.Fatalf("past cap=%v err=%v", out, err)
	}
	same := openListen(t, srv.URL, listenBody(`3`, `{"resourceSubscriptions":["r://a/a/0"]}`))
	if ack := same.next(t); ack["method"] != "notifications/subscriptions/acknowledged" {
		t.Fatalf("existing uri=%v", ack)
	}
}

func TestListenSurvivesLegacyUnsubscribe(t *testing.T) {
	s, srv := listenServer(t)
	ls := openListen(t, srv.URL, listenBody(`1`, `{"resourceSubscriptions":["r://a"]}`))
	ls.next(t)
	waitSubscribers(t, s, 1)
	for range 2 {
		resp, err := http.Post(srv.URL+"/mcp", "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":9,"method":"resources/unsubscribe","params":{"uri":"r://a"}}`))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	s.NotifyResourceUpdated("r://a")
	if got := ls.next(t); got["method"] != "notifications/resources/updated" {
		t.Fatalf("after legacy unsubscribe=%v", got)
	}
}

func TestListenAndLegacyShareCallerCap(t *testing.T) {
	s, srv := listenServer(t)
	parts := make([]string, maxResourceSubscriptionsPerCaller)
	for i := range parts {
		parts[i] = `"r://cap/` + strconv.Itoa(i) + `"`
	}
	ls := openListen(t, srv.URL, listenBody(`1`, `{"resourceSubscriptions":[`+strings.Join(parts, ",")+`]}`))
	ls.next(t)
	waitSubscribers(t, s, 1)
	r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	r.RemoteAddr = "127.0.0.1:1"
	ctx := WithRequest(context.Background(), r)
	if resp := s.HandleRequest(ctx, Request{JSONRPC: "2.0", ID: 1, Method: "resources/subscribe", Params: json.RawMessage(`{"uri":"r://one-more"}`)}); resp.Error == nil || resp.Error.Code != ErrInvalidParams {
		t.Fatalf("past shared cap=%+v", resp)
	}
	if again := s.HandleRequest(ctx, Request{JSONRPC: "2.0", ID: 1, Method: "resources/subscribe", Params: json.RawMessage(`{"uri":"r://cap/0"}`)}); again.Error != nil {
		t.Fatalf("re-subscribe=%v", again.Error)
	}
}

func TestListenFilterKeepsBufferFree(t *testing.T) {
	s := NewServer()
	sub, ok := s.addFilteredSSESubscriber(context.Background(), "k", &listenFilter{uris: map[string]bool{"r://a": true}})
	if !ok {
		t.Fatal("subscriber refused")
	}
	for range 4 * sseSubBufferSize {
		s.NotifyToolsListChanged()
	}
	s.sseMu.Lock()
	_, alive := s.sseSubs[sub]
	queued := len(sub.ch)
	s.sseMu.Unlock()
	if !alive || queued != 0 {
		t.Fatalf("alive=%v queued=%d", alive, queued)
	}
}

func TestListenGracefulClosure(t *testing.T) {
	s, srv := listenServer(t)
	s.SetSSESeatCap(1)
	s.SetSSESeatOverflow(SeatOverflowEvictOldest)
	first := openListen(t, srv.URL, listenBody(`"a"`, `{"toolsListChanged":true}`))
	first.next(t)
	waitSubscribers(t, s, 1)
	second := openListen(t, srv.URL, listenBody(`"b"`, `{"toolsListChanged":true}`))
	second.next(t)
	got := first.next(t)
	r, _ := got["result"].(map[string]any)
	meta, _ := r["_meta"].(map[string]any)
	if got["id"] != "a" || r["resultType"] != "complete" || meta[MetaSubscriptionID] != "a" {
		t.Fatalf("evicted message=%v", got)
	}
}

type slowClose struct {
	http.ResponseWriter
	release <-chan struct{}
}

func (w slowClose) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w slowClose) Write(p []byte) (int, error) {
	if strings.Contains(string(p), `"resultType":"complete"`) {
		<-w.release
	}
	return w.ResponseWriter.Write(p)
}

func TestEvictedListenLeavesReplacementSubscribed(t *testing.T) {
	s := modernServer(t)
	s.SetSSESeatCap(1)
	s.SetSSESeatOverflow(SeatOverflowEvictOldest)
	release, closed := make(chan struct{}), make(chan struct{}, 2)
	h := s.ServeSSE("/mcp")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(slowClose{ResponseWriter: w, release: release}, r)
		closed <- struct{}{}
	}))
	t.Cleanup(srv.Close)
	first := openListen(t, srv.URL, listenBody(`"a"`, `{"resourceSubscriptions":["r://a"]}`))
	first.next(t)
	second := openListen(t, srv.URL, listenBody(`"b"`, `{"toolsListChanged":true,"resourceSubscriptions":["r://a"]}`))
	second.next(t)
	close(release)
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("evicted stream never closed")
	}
	s.NotifyResourceUpdated("r://a")
	s.NotifyToolsListChanged()
	if got := second.next(t); got["method"] != "notifications/resources/updated" {
		t.Fatalf("replacement got=%v", got)
	}
}

func TestListenSeatRefusalIsJSON(t *testing.T) {
	s, srv := listenServer(t)
	s.SetSSESeatCap(1)
	first := openListen(t, srv.URL, listenBody(`1`, `{"toolsListChanged":true}`))
	first.next(t)
	waitSubscribers(t, s, 1)
	second := openListen(t, srv.URL, listenBody(`2`, `{"toolsListChanged":true}`))
	var out map[string]any
	if second.resp.StatusCode != http.StatusTooManyRequests || json.NewDecoder(second.resp.Body).Decode(&out) != nil || errCode(out) != ErrTooManyStreams || out["id"] != float64(2) {
		t.Fatalf("seat refusal=%d %v", second.resp.StatusCode, out)
	}
}

func TestStreamSSEFramesLikeStreamEncode(t *testing.T) {
	for _, c := range []struct{ name, data, want string }{
		{"", "", "data: \n\n"},
		{"tick", "hello", "event: tick\ndata: hello\n\n"},
		{"ok\ndata: pwned", "a\nb\n\nevent: forged", "event: ok\ndata: a\ndata: b\ndata: \ndata: event: forged\n\n"},
		{"x\x00y", "\n\n", "event: x\ndata: \ndata: \ndata: \n\n"},
		{"name", "line1\nline2\nline3", "event: name\ndata: line1\ndata: line2\ndata: line3\n\n"},
	} {
		var b strings.Builder
		StreamSSE(&b, c.name, c.data)
		if b.String() != c.want {
			t.Errorf("StreamSSE(%q,%q)=%q want %q", c.name, c.data, b.String(), c.want)
		}
		if enc := stream.Encode(stream.Event{Type: stream.Custom, Name: c.name, Data: c.data}); enc != b.String() {
			t.Errorf("StreamSSE != stream.Encode: %q vs %q", b.String(), enc)
		}
	}
	for _, c := range []struct{ data, want string }{
		{"a\r\nb\rc", "event: e\ndata: a\ndata: b\ndata: c\n\n"},
		{"nul\x00kept", "event: e\ndata: nul\x00kept\n\n"},
	} {
		var b strings.Builder
		StreamSSE(&b, "e", c.data)
		if b.String() != c.want {
			t.Errorf("StreamSSE(%q)=%q want %q", c.data, b.String(), c.want)
		}
	}
}

func TestSSEPostMixedCaseAccept(t *testing.T) {
	h := newSecurityTestServer(t).ServeSSE("/mcp")
	for _, tc := range []struct{ accept, want string }{
		{"Text/Event-Stream", "text/event-stream"},
		{"text/event-stream", "text/event-stream"},
		{"text/event-stream;q=1", "application/json"},
		{"text/event-stream, application/json", "application/json"},
		{"", "application/json"},
	} {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", tc.accept)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if got := rec.Header().Get("Content-Type"); got != tc.want {
			t.Errorf("Accept %q: Content-Type=%q want %q", tc.accept, got, tc.want)
		}
	}
}

func TestStreamSSE_RoundTripsJSONRPCPayload(t *testing.T) {
	original := map[string]any{"jsonrpc": "2.0", "id": float64(7), "result": map[string]any{"msg": "draft event: sale and more data: leaked"}}
	encoded, _ := json.Marshal(original)
	var buf bytes.Buffer
	StreamSSE(&buf, "message", string(encoded))
	evs := parseSSEEvents(buf.String())
	if len(evs) != 1 || evs[0].event != "message" {
		t.Fatalf("events=%+v", evs)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(evs[0].data), &decoded); err != nil || !reflect.DeepEqual(decoded, original) {
		t.Fatalf("SECURITY: [mcp-sse] roundtrip mismatch: err=%v got=%#v", err, decoded)
	}
}

func TestStreamSSE_MultilineDataRoundTrips(t *testing.T) {
	checkSSESingleEventPayload(t, "line1\nline2 has event: x\ndata: y\nline4")
}

func TestStreamSSE_CRAndCRLFStayData(t *testing.T) {
	for _, payload := range []string{"hello\n\nevent: forged\ndata: owned", "a\revent: forged\r\rb", "x\r\nid: 7\r\nretry: 1", "nul\x00byte"} {
		var buf bytes.Buffer
		StreamSSE(&buf, "", payload)
		body := buf.String()
		for _, line := range strings.Split(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(body), "\n") {
			if line != "" && !strings.HasPrefix(line, "data:") {
				t.Errorf("payload %q: non-data line %q", payload, line)
			}
		}
		if strings.Count(body, "\n\n") != 1 {
			t.Errorf("payload %q: framed %q", payload, body)
		}
	}
}

var streamPort atomic.Int32

type streamAttempt struct {
	rec  *httptest.ResponseRecorder
	done chan struct{}
}

func startStream(t *testing.T, h http.Handler, ctx context.Context) *streamAttempt {
	t.Helper()
	return startStreamWith(t, h, ctx, "192.0.2.1", "")
}

func startStreamWith(t *testing.T, h http.Handler, ctx context.Context, remoteIP, xff string) *streamAttempt {
	t.Helper()
	at := &streamAttempt{rec: httptest.NewRecorder(), done: make(chan struct{})}
	req := httptest.NewRequest(http.MethodGet, "/sse", nil).WithContext(ctx)
	req.Header.Set("Accept", "text/event-stream")
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	req.RemoteAddr = fmt.Sprintf("%s:%d", remoteIP, 20000+streamPort.Add(1))
	go func() { defer close(at.done); h.ServeHTTP(at.rec, req) }()
	return at
}

func waitDone(t *testing.T, attempts []*streamAttempt, n int) []*streamAttempt {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		var done []*streamAttempt
		for _, at := range attempts {
			select {
			case <-at.done:
				done = append(done, at)
			default:
			}
		}
		if len(done) >= n {
			return done
		}
	}
	t.Fatalf("timed out waiting for %d/%d streams", n, len(attempts))
	return nil
}

func drainStreams(t *testing.T, s *Server, cancel context.CancelFunc, attempts []*streamAttempt) {
	t.Helper()
	cancel()
	for _, at := range attempts {
		<-at.done
	}
	if got := sseRegistryCount(s); got != 0 {
		t.Errorf("registry kept %d subscribers", got)
	}
}

func TestSSESubscriberSeatsBounded(t *testing.T) {
	s := NewServer()
	s.SetGate(func(context.Context) error { return errors.New("gate refused") })
	h := s.ServeSSE("/sse")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	attempts := make([]*streamAttempt, 64)
	for i := range attempts {
		attempts[i] = startStreamWith(t, h, ctx, "192.0.2.1", "")
	}
	done := waitDone(t, attempts, 64)
	if held := sseRegistryCount(s); held != 0 {
		t.Errorf("SECURITY: [mcp-sse-seats] refused caller holds %d seats", held)
	}
	for _, at := range done {
		if at.rec.Code != http.StatusForbidden {
			t.Errorf("status=%d want 403", at.rec.Code)
		}
	}
	drainStreams(t, s, cancel, attempts)
}

func TestSSESubscriberSeatsRefusePastCap(t *testing.T) {
	s := NewServer()
	h := s.ServeSSE("/sse")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	attempts := make([]*streamAttempt, 64)
	for i := range attempts {
		attempts[i] = startStreamWith(t, h, ctx, "192.0.2.1", "")
	}
	waitForSubscribers(t, s, defaultSSESeatCap)
	refused := waitDone(t, attempts, 64-defaultSSESeatCap)
	if sseRegistryCount(s) != defaultSSESeatCap || len(refused) != 64-defaultSSESeatCap {
		t.Fatalf("held=%d refused=%d", sseRegistryCount(s), len(refused))
	}
	for _, at := range refused {
		if at.rec.Code != http.StatusTooManyRequests {
			t.Errorf("status=%d want 429", at.rec.Code)
		}
	}
	drainStreams(t, s, cancel, attempts)
}

func TestSSESubscriberSeatsEvictOldest(t *testing.T) {
	s := NewServer()
	s.SetSSESeatCap(2)
	s.SetSSESeatOverflow(SeatOverflowEvictOldest)
	h := s.ServeSSE("/sse")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := startStreamWith(t, h, ctx, "192.0.2.1", "")
	waitForSubscribers(t, s, 1)
	b := startStreamWith(t, h, ctx, "192.0.2.1", "")
	waitForSubscribers(t, s, 2)
	c := startStreamWith(t, h, ctx, "192.0.2.1", "")
	select {
	case <-a.done:
	case <-time.After(3 * time.Second):
		t.Fatal("oldest seat not evicted")
	}
	waitForSubscribers(t, s, 2)
	select {
	case <-b.done:
		t.Fatal("b evicted")
	case <-c.done:
		t.Fatal("c evicted")
	default:
	}
	drainStreams(t, s, cancel, []*streamAttempt{a, b, c})
}

func TestSSESeatKeyGroupsIPv6PrefixAndHonorsTrustedProxies(t *testing.T) {
	trusted := clientip.ParseProxies([]string{"10.0.0.1"})
	mk := func(remote, xff string, trust bool) (*http.Request, context.Context) {
		r := httptest.NewRequest(http.MethodGet, "/mcp", nil)
		r.RemoteAddr = remote
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		ctx := r.Context()
		if trust {
			ctx = clientip.WithTrusted(ctx, trusted)
		}
		return r, ctx
	}
	rA, cA := mk("[2001:db8:abcd:1234::1]:1111", "", false)
	rB, cB := mk("[2001:db8:abcd:1234::99]:2222", "", false)
	if a, b := sseSeatKey(cA, rA), sseSeatKey(cB, rB); a != b || a != "peer:2001:db8:abcd:1234::/64" {
		t.Fatalf("IPv6 /64 keys=%q %q", a, b)
	}
	rS, cS := mk("203.0.113.10:5555", "198.51.100.7", false)
	if got := sseSeatKey(cS, rS); got != "peer:203.0.113.10" {
		t.Fatalf("untrusted XFF=%q", got)
	}
	rP, cP := mk("10.0.0.1:4444", "2001:db8:cafe:1::42", true)
	if got := sseSeatKey(cP, rP); got != "peer:2001:db8:cafe:1::/64" {
		t.Fatalf("trusted XFF=%q", got)
	}
	if got := sseSeatKey(context.Background(), rP.WithContext(cP)); got != "peer:2001:db8:cafe:1::/64" {
		t.Fatalf("r.Context trusted=%q", got)
	}
	rN, cN := mk("10.0.0.1:4444", "", true)
	if got := sseSeatKey(cN, rN); got != "peer:10.0.0.1" {
		t.Fatalf("no XFF=%q", got)
	}
	rE, cE := mk("", "", false)
	if got := sseSeatKey(cE, rE); got != "anon" {
		t.Fatalf("empty=%q", got)
	}
}

func TestSSESeatKeyIgnoresXFFFromUntrustedPeerWhenProxiesSet(t *testing.T) {
	ctx := clientip.WithTrusted(context.Background(), clientip.ParseProxies([]string{"10.0.0.1"}))
	keys := map[string]bool{}
	for i, xff := range []string{"198.51.100.7", "198.51.100.8", "2001:db8:beef::1"} {
		r := httptest.NewRequest(http.MethodGet, "/mcp", nil).WithContext(ctx)
		r.RemoteAddr = fmt.Sprintf("203.0.113.10:%d", 6000+i)
		r.Header.Set("X-Forwarded-For", xff)
		keys[sseSeatKey(ctx, r)] = true
	}
	if len(keys) != 1 || !keys["peer:203.0.113.10"] {
		t.Fatalf("SECURITY: [mcp-sse-seats] rotating XFF changed seat key: %v", keys)
	}
	s := NewServer()
	s.SetSSESeatCap(2)
	h := s.ServeSSE("/sse")
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	attempts := make([]*streamAttempt, 3)
	for i := range attempts {
		attempts[i] = startStreamWith(t, h, streamCtx, "203.0.113.10", fmt.Sprintf("198.51.100.%d", 20+i))
	}
	waitForSubscribers(t, s, 2)
	if refused := waitDone(t, attempts, 1); len(refused) != 1 || refused[0].rec.Code != http.StatusTooManyRequests {
		t.Fatalf("SECURITY: [mcp-sse-seats] rotating XFF escaped cap")
	}
	drainStreams(t, s, cancel, attempts)
}

func TestRevokedIdleStreamCloses(t *testing.T) {
	var revoked atomic.Bool
	s := NewServer()
	s.sseKeepAlive = 20 * time.Millisecond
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
	revoked.Store(true)
	select {
	case ev, ok := <-events:
		if ok {
			t.Fatalf("SECURITY: [revocation] revoked idle stream received %+v", ev)
		}
		waitForSubscribers(t, s, 0)
	case <-time.After(3 * time.Second):
		t.Fatal("SECURITY: [revocation] revoked idle stream stayed open")
	}
}

func TestIdleStreamSurvivesKeepAlive(t *testing.T) {
	s := NewServer()
	s.sseKeepAlive = 10 * time.Millisecond
	events := openStream(t, newNotificationServer(t, s), true)
	waitForSubscribers(t, s, 1)
	time.Sleep(100 * time.Millisecond)
	s.NotifyToolsListChanged()
	if ev := awaitSSE(t, events, "list_changed after keep-alives"); ev.event != "message" {
		t.Fatalf("event=%q want message", ev.event)
	}
}

type idUser string

func (u idUser) GetID() string { return string(u) }

func subscribeCall(t *testing.T, s *Server, ctx context.Context, method, uri string) {
	t.Helper()
	params, _ := json.Marshal(map[string]string{"uri": uri})
	if resp := s.HandleRequest(ctx, Request{JSONRPC: "2.0", ID: 1, Method: method, Params: params}); resp.Error != nil {
		t.Fatalf("%s %s: %v", method, uri, resp.Error)
	}
}

func TestUnsubscribeReleasesOnlyOwn(t *testing.T) {
	s := NewServer()
	events := openStream(t, newNotificationServer(t, s), false)
	waitForSubscribers(t, s, 1)
	alice, mallory := handler.SetUser(context.Background(), idUser("alice")), handler.SetUser(context.Background(), idUser("mallory"))
	subscribeCall(t, s, alice, "resources/subscribe", "docs://x")
	subscribeCall(t, s, mallory, "resources/unsubscribe", "docs://x")
	subscribeCall(t, s, mallory, "resources/unsubscribe", "docs://x")
	s.NotifyResourceUpdated("docs://x")
	if method, uri := decodeNotification(t, awaitSSE(t, events, "update")); method != "notifications/resources/updated" || uri != "docs://x" {
		t.Fatalf("got %q %q", method, uri)
	}
	subscribeCall(t, s, alice, "resources/unsubscribe", "docs://x")
	s.NotifyResourceUpdated("docs://x")
	expectNoSSE(t, events, "update after own unsubscribe")
}

func TestSubscriptionRecordBounded(t *testing.T) {
	s, refused := NewServer(), 0
	for i := range maxResourceSubscriptionPairs + 500 {
		r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		r.RemoteAddr = fmt.Sprintf("[2001:db8:%x::1]:4000", i+1)
		params, _ := json.Marshal(map[string]string{"uri": fmt.Sprintf("docs://%d", i%10)})
		if resp := s.HandleRequest(WithRequest(context.Background(), r), Request{JSONRPC: "2.0", ID: 1, Method: "resources/subscribe", Params: params}); resp.Error != nil {
			refused++
		}
	}
	s.sseMu.Lock()
	pairs, uris := len(s.resourceSubsBy), len(s.resourceSubs)
	s.sseMu.Unlock()
	if pairs > maxResourceSubscriptionPairs || refused == 0 || uris != 10 {
		t.Fatalf("pairs=%d refused=%d uris=%d", pairs, refused, uris)
	}
	r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	r.RemoteAddr = "[2001:db8:1::1]:4000"
	params, _ := json.Marshal(map[string]string{"uri": "docs://0"})
	if resp := s.HandleRequest(WithRequest(context.Background(), r), Request{JSONRPC: "2.0", ID: 1, Method: "resources/subscribe", Params: params}); resp.Error != nil {
		t.Fatalf("re-subscribe refused: %v", resp.Error)
	}
}

func TestSubscribePerCallerDistinctURICap(t *testing.T) {
	s := NewServer()
	alice, bob := handler.SetUser(context.Background(), idUser("alice")), handler.SetUser(context.Background(), idUser("bob"))
	for i := range maxResourceSubscriptionsPerCaller {
		subscribeCall(t, s, alice, "resources/subscribe", fmt.Sprintf("docs://alice/%d", i))
	}
	params, _ := json.Marshal(map[string]string{"uri": "docs://alice/extra"})
	if resp := s.HandleRequest(alice, Request{JSONRPC: "2.0", ID: 2, Method: "resources/subscribe", Params: params}); resp.Error == nil {
		t.Errorf("SECURITY: [dos] caller exceeded per-caller cap")
	}
	subscribeCall(t, s, alice, "resources/subscribe", "docs://alice/0")
	subscribeCall(t, s, bob, "resources/subscribe", "docs://bob/0")
	subscribeCall(t, s, bob, "resources/subscribe", "docs://bob/1")
}

func TestSubscribePerCallerCapGroupsIPv6ByPrefix(t *testing.T) {
	s := NewServer()
	sub := func(host, uri string) Response {
		r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		r.RemoteAddr = "[" + host + "]:4000"
		params, _ := json.Marshal(map[string]string{"uri": uri})
		return s.HandleRequest(WithRequest(context.Background(), r), Request{JSONRPC: "2.0", ID: 1, Method: "resources/subscribe", Params: params})
	}
	for i := range maxResourceSubscriptionsPerCaller {
		if resp := sub(fmt.Sprintf("2001:db8::%x", i+1), fmt.Sprintf("docs://sixtyfour/%d", i)); resp.Error != nil {
			t.Fatalf("subscribe %d failed: %v", i, resp.Error)
		}
	}
	if resp := sub("2001:db8:0:0:dead::1", "docs://sixtyfour/extra"); resp.Error == nil {
		t.Errorf("SECURITY: [dos] rotating hosts inside /64 drew fresh budget")
	}
	if resp := sub("2001:db9::1", "docs://other/0"); resp.Error != nil {
		t.Errorf("different /64 refused: %v", resp.Error)
	}
}

func TestUnsubscribeKeepsOtherCallers(t *testing.T) {
	s := NewServer()
	events := openStream(t, newNotificationServer(t, s), false)
	waitForSubscribers(t, s, 1)
	alice, bob := handler.SetUser(context.Background(), idUser("alice")), handler.SetUser(context.Background(), idUser("bob"))
	subscribeCall(t, s, alice, "resources/subscribe", "docs://y")
	subscribeCall(t, s, bob, "resources/subscribe", "docs://y")
	subscribeCall(t, s, bob, "resources/unsubscribe", "docs://y")
	subscribeCall(t, s, bob, "resources/unsubscribe", "docs://y")
	s.NotifyResourceUpdated("docs://y")
	if method, _ := decodeNotification(t, awaitSSE(t, events, "update")); method != "notifications/resources/updated" {
		t.Fatalf("got %q", method)
	}
}

func TestListenFilterEncodesOnlyWhatItSubscribedTo(t *testing.T) {
	all := &listenFilter{id: "sub-1", tools: true, prompts: true, resources: true, uris: map[string]bool{"r://a": true}}
	none := &listenFilter{id: "sub-2"}
	for _, tc := range []struct {
		method  string
		params  any
		wantURI string
		deliver bool
	}{
		{"notifications/tools/list_changed", nil, "", true},
		{"notifications/prompts/list_changed", nil, "", true},
		{"notifications/resources/list_changed", nil, "", true},
		{"notifications/resources/updated", resourceUpdatedParams{URI: "r://a"}, "r://a", true},
		{"notifications/resources/updated", resourceUpdatedParams{URI: "r://other"}, "", false},
		{"notifications/resources/updated", "not params", "", false},
		{"notifications/message", nil, "", false},
	} {
		n := sseNotification{method: tc.method, params: tc.params}
		data, ok := all.encode(n)
		if ok != tc.deliver || all.accepts(n) != tc.deliver {
			t.Errorf("%s %v: encode ok=%t accepts=%t, want %t", tc.method, tc.params, ok, all.accepts(n), tc.deliver)
		}
		if skipped, ok := none.encode(n); ok || skipped != nil || none.accepts(n) {
			t.Errorf("%s: a filter that subscribed to nothing delivered %s", tc.method, skipped)
		}
		if !tc.deliver {
			continue
		}
		var got struct {
			Method string
			Params struct {
				URI  string
				Meta map[string]any `json:"_meta"`
			}
		}
		if err := json.Unmarshal(data, &got); err != nil || got.Method != tc.method || got.Params.URI != tc.wantURI || got.Params.Meta[MetaSubscriptionID] != "sub-1" {
			t.Errorf("%s encoded as %s (%v)", tc.method, data, err)
		}
	}
}

func TestSmallPublicHelpersReturnWhatTheyWereGiven(t *testing.T) {
	if got := AudioContent([]byte{1, 2, 3}, "audio/wav"); got.Type != "audio" || got.Data != "AQID" || got.MimeType != "audio/wav" {
		t.Errorf("AudioContent = %+v", got)
	}
	versions := HandshakeProtocolVersions()
	versions[0] = "mutated"
	if again := HandshakeProtocolVersions(); again[0] != LatestHandshakeVersion || !slices.Contains(SupportedProtocolVersions(), again[len(again)-1]) {
		t.Errorf("HandshakeProtocolVersions = %v after a caller changed its copy", again)
	}
	denied := errors.New("sign in first")
	if ShowRefusal(nil) != nil || !errors.Is(ShowRefusal(denied), denied) || !refusalShown(fmt.Errorf("gate: %w", ShowRefusal(denied))) || refusalShown(denied) {
		t.Error("ShowRefusal must mark and wrap a non-nil error only")
	}
	meta := map[string]any{"trace": map[string]any{"id": "t1"}}
	ctx := ContextWithRequestMeta(context.Background(), meta)
	meta["trace"].(map[string]any)["id"] = "changed"
	if got := RequestMeta(ctx); got["trace"].(map[string]any)["id"] != "t1" || RequestMeta(ContextWithRequestMeta(ctx, nil)) != nil {
		t.Errorf("RequestMeta = %v, want the copy taken at ContextWithRequestMeta", got)
	}
	var tpl ResourceTemplate
	WithResourceTemplateMeta(map[string]any{"ui": "card"})(&tpl)
	srv := NewServer()
	srv.SetServerInfo("demo", "1.2.3")
	if name, version := srv.ServerInfo(); name != "demo" || version != "1.2.3" || tpl.Meta["ui"] != "card" {
		t.Errorf("ServerInfo = %q %q, template meta = %v", name, version, tpl.Meta)
	}
}

func TestValidateTypeAndMaxBytesLookup(t *testing.T) {
	var tooBig *http.MaxBytesError
	wrapped := fmt.Errorf("read: %w", &http.MaxBytesError{Limit: 9})
	if !errorAsMaxBytes(wrapped, &tooBig) || tooBig.Limit != 9 || errorAsMaxBytes(errors.New("eof"), &tooBig) || errorAsMaxBytes(nil, &tooBig) {
		t.Error("errorAsMaxBytes must find a wrapped *http.MaxBytesError and nothing else")
	}
	for _, tc := range []struct {
		schemaType, value any
		wantErr           string
	}{
		{[]string{"string", "null"}, nil, ""},
		{[]any{"integer", 7, "string"}, "x", ""},
		{[]any{"integer", 7, "boolean"}, "x", "args.n: expected type integer or boolean, got string"},
		{"number", json.Number("3"), ""},
		{"integer", json.Number("3.5"), "args.n: expected type integer, got number"},
		{42, "anything", ""},
	} {
		if err := validateType(tc.schemaType, tc.value, "args.n"); (err == nil) != (tc.wantErr == "") || (err != nil && err.Error() != tc.wantErr) {
			t.Errorf("validateType(%v, %v) = %v, want %q", tc.schemaType, tc.value, err, tc.wantErr)
		}
	}
}
