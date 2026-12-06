package mcp

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const extendedFormCapability = "openai/elicitation"

// FormConfig describes one form requested during a modern tools/call.
// Principal must come from authenticated server context, never client metadata.
// Validate must enforce all application constraints, including schema keywords
// not implemented by ValidateToolArguments. Do not request secrets in forms.
type FormConfig struct {
	Key, Message string
	Schema map[string]any
	Extended bool
	Secret []byte
	Principal string
	TTL time.Duration
	Validate func(map[string]any) error
}

// FormAnswer is untrusted user input, not evidence of authorization.
type FormAnswer struct {
	Action string
	Content map[string]any
}

type formCallKey struct{}
type formCall struct {
	name string
	args map[string]any
	meta json.RawMessage
	responses json.RawMessage
	state string
}

type formPending struct {
	ResultType string `json:"resultType"`
	InputRequests map[string]any `json:"inputRequests"`
	RequestState string `json:"requestState"`
}

func invalidForm(message string) error {
	return &RPCError{Code: ErrInvalidParams, Message: message}
}

// SupportsForm reports capability advertisement on the current request.
// The legacy server-initiated transport is deliberately not emulated.
func SupportsForm(ctx context.Context, extended bool) bool {
	call, ok := ctx.Value(formCallKey{}).(formCall)
	if !ok || !isModern(ctx) {
		return false
	}
	var meta map[string]any
	if json.Unmarshal(call.meta, &meta) != nil {
		return false
	}
	caps, _ := meta[MetaClientCapabilities].(map[string]any)
	elicitation, _ := caps["elicitation"].(map[string]any)
	if _, ok := elicitation["form"].(map[string]any); !ok {
		return false
	}
	if !extended {
		return true
	}
	extensions, _ := caps["extensions"].(map[string]any)
	ext, _ := extensions[extendedFormCapability].(map[string]any)
	_, ok = ext["form"].(map[string]any)
	return ok
}

// ElicitForm returns either a terminal answer or a pending result to return
// directly from the tool handler. The caller must do no consequential work
// until a validated answer is received. Continuations are authenticated and
// expiring but replayable; use application idempotency for any side effect.
func ElicitForm(ctx context.Context, cfg FormConfig) (*FormAnswer, any, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if !SupportsForm(ctx, cfg.Extended) {
		return nil, nil, &RPCError{Code: ErrMissingRequiredClientCapability, Message: "form elicitation is unavailable; use the application form"}
	}
	if cfg.Key == "" || len(cfg.Key) > 128 || strings.TrimSpace(cfg.Message) == "" || cfg.Principal == "" || len(cfg.Secret) < 32 || cfg.Validate == nil {
		return nil, nil, fmt.Errorf("mcp: invalid form configuration")
	}
	if cfg.Schema["type"] != "object" {
		return nil, nil, fmt.Errorf("mcp: form schema must be an object")
	}
	if cfg.TTL == 0 {
		cfg.TTL = 5 * time.Minute
	}
	if cfg.TTL < time.Second || cfg.TTL > 15*time.Minute {
		return nil, nil, fmt.Errorf("mcp: form TTL outside supported range")
	}
	call := ctx.Value(formCallKey{}).(formCall)
	binding, err := json.Marshal([]any{cfg.Principal, call.name, call.args, cfg.Key, cfg.Message, cfg.Schema, cfg.Extended})
	if err != nil {
		return nil, nil, err
	}
	if call.state == "" {
		if len(call.responses) != 0 {
			return nil, nil, invalidForm("missing form request state")
		}
		state := signForm(cfg.Secret, binding, time.Now().Add(cfg.TTL).Unix())
		return nil, pendingForm(cfg, state), nil
	}
	if !verifyForm(cfg.Secret, binding, call.state, time.Now().Unix()) {
		return nil, nil, invalidForm("invalid or expired form request state")
	}
	if len(call.responses) == 0 {
		return nil, pendingForm(cfg, call.state), nil
	}
	answer, err := decodeFormAnswer(call.responses, cfg)
	return answer, nil, err
}

func pendingForm(cfg FormConfig, state string) formPending {
	params := map[string]any{"mode": "form", "message": cfg.Message, "requestedSchema": cfg.Schema}
	if cfg.Extended {
		params["requestedSchema"] = map[string]any{"type": "object", "properties": map[string]any{}}
		params["_meta"] = map[string]any{extendedFormCapability: map[string]any{"requestedSchema": cfg.Schema}}
	}
	return formPending{
		ResultType: "input_required",
		InputRequests: map[string]any{cfg.Key: map[string]any{"method": "elicitation/create", "params": params}},
		RequestState: state,
	}
}

func signForm(secret, binding []byte, expires int64) string {
	exp := strconv.FormatInt(expires, 10)
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte("gofastr:mcp:form:v1:" + exp + ":"))
	_, _ = mac.Write(binding)
	return exp + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func verifyForm(secret, binding []byte, state string, now int64) bool {
	exp, _, ok := strings.Cut(state, ".")
	if !ok || len(state) > 128 {
		return false
	}
	expires, err := strconv.ParseInt(exp, 10, 64)
	if err != nil || expires <= now {
		return false
	}
	return hmac.Equal([]byte(state), []byte(signForm(secret, binding, expires)))
}

func decodeFormAnswer(raw json.RawMessage, cfg FormConfig) (*FormAnswer, error) {
	if len(raw) > 65536 {
		return nil, invalidForm("form answer too large")
	}
	var responses map[string]json.RawMessage
	if json.Unmarshal(raw, &responses) != nil || len(responses) != 1 {
		return nil, invalidForm("invalid form responses")
	}
	var answer struct {
		Action string `json:"action"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(responses[cfg.Key], &answer) != nil {
		return nil, invalidForm("missing or invalid form answer")
	}
	switch answer.Action {
	case "decline", "cancel":
		if len(answer.Content) != 0 {
			return nil, invalidForm("unexpected form content")
		}
		return &FormAnswer{Action: answer.Action}, nil
	case "accept":
		content, err := decodeToolArguments(answer.Content)
		if err != nil || content == nil {
			return nil, invalidForm("invalid form content")
		}
		if ValidateToolArguments(cfg.Schema, content) != nil || cfg.Validate(content) != nil {
			return nil, invalidForm("form answer failed validation")
		}
		return &FormAnswer{Action: answer.Action, Content: content}, nil
	default:
		return nil, invalidForm("invalid form action")
	}
}
