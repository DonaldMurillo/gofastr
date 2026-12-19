package journal

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

// Kind discriminates Entry payloads.
type Kind string

const (
	KindWorldEdit     Kind = "world_edit"
	KindChatUser      Kind = "chat_user"
	KindChatAssistant Kind = "chat_assistant"
	KindToolCall      Kind = "tool_call"
	KindToolResult    Kind = "tool_result"
	KindPlanProposed  Kind = "plan_proposed"
	KindPlanApproved  Kind = "plan_approved"
	KindPlanRejected  Kind = "plan_rejected"
)

// Op names a world mutation operation. Only set when Kind == KindWorldEdit.
type Op string

const (
	OpAddEntity         Op = "add_entity"
	OpUpdateEntity      Op = "update_entity"
	OpDeleteEntity      Op = "delete_entity"
	OpAddField          Op = "add_field"
	OpDeleteField       Op = "delete_field"
	OpAddPage           Op = "add_page"
	OpDeletePage        Op = "delete_page"
	OpUpdatePageElement Op = "update_page_element"
	OpAddHook           Op = "add_hook"
	OpDeleteHook        Op = "delete_hook"
	OpAddRoute          Op = "add_route"
	OpDeleteRoute       Op = "delete_route"
	OpAddSeed           Op = "add_seed"
	OpAddMiddleware     Op = "add_middleware"
	OpSetAppConfig      Op = "set_app_config"
	OpSetScaffold       Op = "set_scaffold"
)

// Entry is one record in the append-only session log.
type Entry struct {
	ID        string          `json:"id"`
	Timestamp time.Time       `json:"ts"`
	Kind      Kind            `json:"kind"`
	Op        Op              `json:"op,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
}

// NewEntry marshals payload into an Entry with the given metadata.
func NewEntry(id string, ts time.Time, kind Kind, op Op, payload any) (Entry, error) {
	var raw json.RawMessage
	if payload != nil {
		buf, err := json.Marshal(payload)
		if err != nil {
			return Entry{}, fmt.Errorf("journal: marshal payload: %w", err)
		}
		raw = buf
	}
	return Entry{
		ID:        id,
		Timestamp: ts,
		Kind:      kind,
		Op:        op,
		Payload:   raw,
	}, nil
}

// Decode unmarshals e.Payload into v using exact integer decoding.
func (e Entry) Decode(v any) error {
	if len(e.Payload) == 0 {
		return nil
	}
	return jsonexact.Unmarshal(e.Payload, v)
}

type AddEntityPayload struct {
	Entity *world.Entity `json:"entity"`
}

type UpdateEntityPayload struct {
	Entity *world.Entity `json:"entity"`
	Prev   *world.Entity `json:"prev,omitempty"`
	PlanID string        `json:"plan_id,omitempty"`
}

type DeleteEntityPayload struct {
	Name   string        `json:"name"`
	Prev   *world.Entity `json:"prev,omitempty"`
	PlanID string        `json:"plan_id,omitempty"`
}

type AddFieldPayload struct {
	Entity string      `json:"entity"`
	Field  world.Field `json:"field"`
}

type DeleteFieldPayload struct {
	Entity string       `json:"entity"`
	Field  string       `json:"field"`
	Prev   *world.Field `json:"prev,omitempty"`
	PlanID string       `json:"plan_id,omitempty"`
}

type AddPagePayload struct {
	Page *world.Page `json:"page"`
}

type DeletePagePayload struct {
	Path   string      `json:"path"`
	Prev   *world.Page `json:"prev,omitempty"`
	PlanID string      `json:"plan_id,omitempty"`
}

// UpdatePageElementPayload carries the post-patch page snapshot and prior page.
type UpdatePageElementPayload struct {
	Path string      `json:"path"`
	New  *world.Page `json:"new"`
	Prev *world.Page `json:"prev,omitempty"`
}

type AddHookPayload struct {
	Hook *world.Hook `json:"hook"`
}

type DeleteHookPayload struct {
	ID     string      `json:"id"`
	Prev   *world.Hook `json:"prev,omitempty"`
	PlanID string      `json:"plan_id,omitempty"`
}

type AddRoutePayload struct {
	Route *world.Route `json:"route"`
}

type DeleteRoutePayload struct {
	Method string       `json:"method"`
	Path   string       `json:"path"`
	Prev   *world.Route `json:"prev,omitempty"`
	PlanID string       `json:"plan_id,omitempty"`
}

type AddSeedPayload struct {
	Seed *world.Seed `json:"seed"`
}

type AddMiddlewarePayload struct {
	Middleware *world.Middleware `json:"middleware"`
}

// SetAppConfigPayload replaces the world AppConfig, optionally guarded by Prev.
type SetAppConfigPayload struct {
	Config world.AppConfig  `json:"config"`
	Prev   *world.AppConfig `json:"prev,omitempty"`
}

// SetScaffoldPayload replaces the app-spec scaffold surfaces in one snapshot.
type SetScaffoldPayload struct {
	Nav        []world.NavItem       `json:"nav,omitempty"`
	Endpoints  []*world.EndpointStub `json:"endpoints,omitempty"`
	Middleware []world.NamedStub     `json:"middleware,omitempty"`
	Plugins    []world.NamedStub     `json:"plugins,omitempty"`
	Helpers    []world.NamedStub     `json:"helpers,omitempty"`
	Prev       *ScaffoldSnapshot     `json:"prev,omitempty"`
}

type ScaffoldSnapshot struct {
	Nav        []world.NavItem       `json:"nav,omitempty"`
	Endpoints  []*world.EndpointStub `json:"endpoints,omitempty"`
	Middleware []world.NamedStub     `json:"middleware,omitempty"`
	Plugins    []world.NamedStub     `json:"plugins,omitempty"`
	Helpers    []world.NamedStub     `json:"helpers,omitempty"`
}

type ChatMessagePayload struct {
	Text       string `json:"text"`
	ACPSession string `json:"acp_session,omitempty"`
}

type ToolCallPayload struct {
	CallID string         `json:"call_id"`
	Name   string         `json:"name"`
	Args   map[string]any `json:"args,omitempty"`
}

type ToolResultPayload struct {
	CallID string `json:"call_id"`
	OK     bool   `json:"ok"`
	Result any    `json:"result,omitempty"`
	Error  string `json:"error,omitempty"`
	Kind   string `json:"kind,omitempty"`
	Hint   string `json:"hint,omitempty"`
}

// PlanTarget names a destructive op and target authorized by a plan.
type PlanTarget struct {
	Op   string `json:"op"`
	Name string `json:"name"`
}

type PlanProposedPayload struct {
	PlanID  string       `json:"plan_id"`
	Steps   []string     `json:"steps"`
	Reason  string       `json:"reason,omitempty"`
	Targets []PlanTarget `json:"targets,omitempty"`
}

type PlanApprovedPayload struct {
	PlanID   string `json:"plan_id"`
	Modified bool   `json:"modified,omitempty"`
}

// PlanRejectedPayload records a rejected plan proposal.
type PlanRejectedPayload struct {
	PlanID string `json:"plan_id"`
	Reason string `json:"reason,omitempty"`
}
