package mcp

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestEmptyListsAreArrays(t *testing.T) {
	s := NewServer()
	if err := s.RegisterTool("hidden", "", nil, func(context.Context, map[string]any) (any, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	s.SetCallGate(func(string) error { return errors.New("no") })
	for _, method := range []string{"tools/list", "prompts/list", "resources/list", "resources/templates/list"} {
		body := postRPC(s, `{"jsonrpc":"2.0","id":1,"method":"`+method+`"}`).Body.String()
		if strings.Contains(body, ":null") || !strings.Contains(body, ":[]") {
			t.Errorf("%s with nothing visible answered %s, want an empty array", method, body)
		}
	}
}
