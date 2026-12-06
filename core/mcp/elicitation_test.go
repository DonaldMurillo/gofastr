package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func formFixture(extended bool) FormConfig {
	return FormConfig{
		Key: "details", Message: "Enter a project code", Extended: extended,
		Secret: []byte(strings.Repeat("s", 32)), Principal: "alice",
		Schema: map[string]any{"type":"object", "properties":map[string]any{"code":map[string]any{"type":"string"}}, "required":[]string{"code"}, "additionalProperties":false},
		Validate: func(v map[string]any) error {
			if v["code"] != "demo" { return errors.New("invalid code") }
			return nil
		},
	}
}

func formServer(t *testing.T, cfg FormConfig) *Server {
	t.Helper()
	s := NewServer()
	if err := s.RegisterTool("form", "form", map[string]any{"type":"object"}, func(ctx context.Context, _ map[string]any) (any,error) {
		answer, pending, err := ElicitForm(ctx, cfg)
		if err != nil || pending != nil { return pending, err }
		return ToolResult{Content: []Content{TextContent(answer.Action)}}, nil
	}); err != nil { t.Fatal(err) }
	return s
}

func formRequest(t *testing.T, s *Server, caps map[string]any, state string, answers any, args map[string]any) map[string]any {
	t.Helper()
	p := map[string]any{"name":"form","arguments":args,"_meta":map[string]any{MetaProtocolVersion:LatestProtocolVersion,MetaClientCapabilities:caps}}
	if state != "" { p["requestState"] = state }
	if answers != nil { p["inputResponses"] = answers }
	raw, err := json.Marshal(map[string]any{"jsonrpc":"2.0","id":1,"method":"tools/call","params":p})
	if err != nil { t.Fatal(err) }
	return handleJSON(t,s,string(raw))
}

func TestFormContinuation(t *testing.T) {
	cfg := formFixture(false)
	s := formServer(t,cfg)
	caps := map[string]any{"elicitation":map[string]any{"form":map[string]any{}}}
	args := map[string]any{"project":"a"}
	initial := formRequest(t,s,caps,"",nil,args)
	r, ok := initial["result"].(map[string]any)
	if !ok || r["resultType"] != "input_required" { t.Fatalf("initial: %v",initial) }
	token, ok := r["requestState"].(string)
	if !ok || token == "" || strings.Contains(token,"alice") { t.Fatalf("bad token: %v",r) }
	answers := map[string]any{"details":map[string]any{"action":"accept","content":map[string]any{"code":"demo"}}}
	out := formRequest(t,s,caps,token,answers,args)
	if result, ok := out["result"].(map[string]any); !ok || result["resultType"] != "complete" { t.Fatalf("answer: %v",out) }
	for _, state := range []string{"",token+"x"} {
		if errCode(formRequest(t,s,caps,state,answers,args)) != ErrInvalidParams { t.Fatal("accepted invalid state") }
	}
	if errCode(formRequest(t,s,caps,token,answers,map[string]any{"project":"b"})) != ErrInvalidParams { t.Fatal("accepted different arguments") }
	cfg.Principal = "bob"
	if errCode(formRequest(t,formServer(t,cfg),caps,token,answers,args)) != ErrInvalidParams { t.Fatal("accepted different caller") }
	bad := map[string]any{"details":map[string]any{"action":"accept","content":map[string]any{"code":"no"}}}
	if errCode(formRequest(t,s,caps,token,bad,args)) != ErrInvalidParams { t.Fatal("accepted invalid answer") }
	cancel := map[string]any{"details":map[string]any{"action":"cancel"}}
	if result, ok := formRequest(t,s,caps,token,cancel,args)["result"].(map[string]any); !ok || result["resultType"] != "complete" { t.Fatal("cancel not terminal") }
}

func TestExtendedFormCapabilityAndWire(t *testing.T) {
	s := formServer(t,formFixture(true))
	base := map[string]any{"elicitation":map[string]any{"form":map[string]any{}}}
	if errCode(formRequest(t,s,base,"",nil,map[string]any{})) != ErrMissingRequiredClientCapability { t.Fatal("accepted missing extension") }
	base["extensions"] = map[string]any{extendedFormCapability:map[string]any{"form":map[string]any{}}}
	r := formRequest(t,s,base,"",nil,map[string]any{})["result"].(map[string]any)
	params := r["inputRequests"].(map[string]any)["details"].(map[string]any)["params"].(map[string]any)
	if len(params["requestedSchema"].(map[string]any)["properties"].(map[string]any)) != 0 { t.Fatal("base schema not empty") }
	if params["_meta"].(map[string]any)[extendedFormCapability].(map[string]any)["requestedSchema"] == nil { t.Fatal("extended schema missing") }
	legacy := handleJSON(t,s,`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"form","arguments":{}}}`)
	if errCode(legacy) != ErrMissingRequiredClientCapability { t.Fatal("legacy should use application form") }
}

func TestFormStateExpiry(t *testing.T) {
	key := []byte(strings.Repeat("s",32))
	now := time.Now().Unix()
	token := signForm(key,[]byte("binding"),now)
	if verifyForm(key,[]byte("binding"),token,now) { t.Fatal("accepted expired token") }
}
