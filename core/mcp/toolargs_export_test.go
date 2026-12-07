package mcp

import (
	"context"
	"strings"
	"testing"
)

func TestValidateToolArgumentsMatchesToolsCall(t *testing.T) {
	schema := map[string]any{
		"type": "object", "additionalProperties": false, "required": []string{"mode"},
		"minProperties": 2,
		"properties": map[string]any{
			"mode": map[string]any{"type": "string", "enum": []string{"a", "b"}},
			"name": map[string]any{"type": "string", "maxLength": 2},
			"tags": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "maxItems": 1},
		},
	}
	s := NewServer()
	if err := s.RegisterTool("t", "", schema, func(context.Context, map[string]any) (any, error) { return "ok", nil }); err != nil {
		t.Fatal(err)
	}
	cases := map[string]struct {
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
	}
	for name, c := range cases {
		direct := ValidateToolArguments(schema, c.args)
		_, viaCall := s.CallTool(context.Background(), "t", c.args)
		if (direct != nil) != c.refuse || (viaCall != nil) != c.refuse {
			t.Errorf("%s: ValidateToolArguments=%v CallTool=%v, want refused=%v", name, direct, viaCall, c.refuse)
		}
	}
}
