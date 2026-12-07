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
	"unicode/utf8"
)

const extendedFormCapability = "openai/elicitation"

const (
	minFormSecret    = 32
	maxFormKey       = 128
	maxFormResponses = 64 << 10
	minFormTTL       = time.Second
	maxFormTTL       = 15 * time.Minute
	defaultFormTTL   = 5 * time.Minute
)

// FormConfig describes one form requested during a modern tools/call.
// Principal must come from authenticated server context, never client metadata.
// Validate must enforce all application constraints, including schema keywords
// not implemented by ValidateToolArguments. Do not request secrets in forms.
type FormConfig struct {
	Key, Message string
	Schema       map[string]any
	Extended     bool
	Secret       []byte
	Principal    string
	TTL          time.Duration
	Validate     func(map[string]any) error
}

// FormAnswer is untrusted user input, not evidence of authorization.
type FormAnswer struct {
	Action  string
	Content map[string]any
}

type formCallKey struct{}
type formCall struct {
	name      string
	args      json.RawMessage
	meta      json.RawMessage
	responses json.RawMessage
	state     string
	depth     int
}

// enterTool counts the tool handlers ctx is inside; ElicitForm serves only the top-level one.
func enterTool(ctx context.Context) context.Context {
	call, ok := ctx.Value(formCallKey{}).(formCall)
	if !ok {
		return ctx
	}
	call.depth++
	return context.WithValue(ctx, formCallKey{}, call)
}

func nestedForm(ctx context.Context) bool {
	call, ok := ctx.Value(formCallKey{}).(formCall)
	return ok && call.depth > 1
}

type formPending struct {
	ResultType    string         `json:"resultType"`
	InputRequests map[string]any `json:"inputRequests"`
	RequestState  string         `json:"requestState"`
}

func invalidForm(message string) error {
	return &RPCError{Code: ErrInvalidParams, Message: message}
}

// SupportsForm reports capability advertisement on the current request.
// The legacy server-initiated transport is deliberately not emulated.
func SupportsForm(ctx context.Context, extended bool) bool {
	call, ok := ctx.Value(formCallKey{}).(formCall)
	if !ok || !isModern(ctx) || call.depth > 1 {
		return false
	}
	meta, err := decodeRequestMeta(call.meta)
	if err != nil {
		return false
	}
	caps, _ := meta[MetaClientCapabilities].(map[string]any)
	if !declaresForm(caps) {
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

func declaresForm(caps map[string]any) bool {
	elicitation, ok := caps["elicitation"].(map[string]any)
	if !ok {
		return false
	}
	if len(elicitation) == 0 {
		return true
	}
	_, ok = elicitation["form"].(map[string]any)
	return ok
}

func missingFormCapability(extended bool) error {
	required := map[string]any{"elicitation": map[string]any{"form": map[string]any{}}}
	if extended {
		required["extensions"] = map[string]any{extendedFormCapability: map[string]any{"form": map[string]any{}}}
	}
	return &RPCError{
		Code:    ErrMissingRequiredClientCapability,
		Message: "form elicitation is unavailable; use the application form",
		Data:    map[string]any{"requiredCapabilities": required},
	}
}

func checkFormConfig(cfg *FormConfig) error {
	if cfg.Key == "" || len(cfg.Key) > maxFormKey || strings.TrimSpace(cfg.Message) == "" || cfg.Principal == "" || !utf8.ValidString(cfg.Principal) || len(cfg.Secret) < minFormSecret || cfg.Validate == nil {
		return fmt.Errorf("mcp: invalid form configuration")
	}
	if cfg.Schema["type"] != "object" {
		return fmt.Errorf("mcp: form schema must be an object")
	}
	if cfg.TTL == 0 {
		cfg.TTL = defaultFormTTL
	}
	if cfg.TTL < minFormTTL || cfg.TTL > maxFormTTL {
		return fmt.Errorf("mcp: form TTL outside supported range")
	}
	return nil
}

// ElicitForm returns either a terminal answer or a pending result to return
// directly from the tool handler. The caller must do no consequential work
// until a validated answer is received. Continuations are authenticated and
// expiring but replayable; use application idempotency for any side effect.
func ElicitForm(ctx context.Context, cfg FormConfig) (*FormAnswer, any, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if nestedForm(ctx) {
		return nil, nil, &RPCError{Code: ErrInternalError, Message: "form elicitation is refused in a nested tool call"}
	}
	if !SupportsForm(ctx, cfg.Extended) {
		return nil, nil, missingFormCapability(cfg.Extended)
	}
	if err := checkFormConfig(&cfg); err != nil {
		return nil, nil, err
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
	answer, err := decodeFormAnswer(call.responses, cfg)
	if err != nil || answer != nil {
		return answer, nil, err
	}
	return nil, pendingForm(cfg, call.state), nil
}

func pendingForm(cfg FormConfig, state string) formPending {
	params := map[string]any{"mode": "form", "message": cfg.Message, "requestedSchema": cfg.Schema}
	if cfg.Extended {
		params["requestedSchema"] = map[string]any{"type": "object", "properties": map[string]any{}}
		params["_meta"] = map[string]any{extendedFormCapability: map[string]any{"requestedSchema": cfg.Schema}}
	}
	return formPending{
		ResultType:    "input_required",
		InputRequests: map[string]any{cfg.Key: map[string]any{"method": "elicitation/create", "params": params}},
		RequestState:  state,
	}
}

func signForm(secret, binding []byte, expires int64) string {
	exp := strconv.FormatInt(expires, 10)
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte("gofastr:mcp:form:v1:" + exp + ":"))
	_, _ = mac.Write(binding)
	return exp + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func verifyForm(secret, binding []byte, stateToken string, now int64) bool {
	exp, _, ok := strings.Cut(stateToken, ".")
	if !ok {
		return false
	}
	expires, err := strconv.ParseInt(exp, 10, 64)
	if err != nil || expires <= now {
		return false
	}
	wantToken := signForm(secret, binding, expires)
	return hmac.Equal([]byte(stateToken), []byte(wantToken))
}

// decodeFormAnswer returns nil, nil when the responses hold no answer under
// cfg.Key, so the caller asks again.
func decodeFormAnswer(raw json.RawMessage, cfg FormConfig) (*FormAnswer, error) {
	if len(raw) > maxFormResponses {
		return nil, invalidForm("form answer too large")
	}
	var responses map[string]json.RawMessage
	if len(raw) != 0 && json.Unmarshal(raw, &responses) != nil {
		return nil, invalidForm("invalid form responses")
	}
	own, ok := responses[cfg.Key]
	if !ok {
		return nil, nil
	}
	var answer struct {
		Action  string          `json:"action"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(own, &answer) != nil {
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
