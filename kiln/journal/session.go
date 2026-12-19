package journal

import (
	"time"

	"github.com/DonaldMurillo/gofastr/kiln/world"
)

// Session is the materialized state derived from replaying a journal.
type Session struct {
	World     *world.World               `json:"world"`
	Chat      []ChatEvent                `json:"chat"`
	Plans     map[string]*Plan           `json:"plans"`
	Consumed  map[string]map[string]bool `json:"consumed,omitempty"`
	replaying bool
}

// ChatEvent is one entry on the conversation timeline.
type ChatEvent struct {
	EntryID   string              `json:"entry_id"`
	Timestamp time.Time           `json:"ts"`
	Kind      Kind                `json:"kind"`
	Message   *ChatMessagePayload `json:"message,omitempty"`
	Call      *ToolCallPayload    `json:"call,omitempty"`
	Result    *ToolResultPayload  `json:"result,omitempty"`
}

// Plan represents a proposed, approved, or rejected multi-step plan.
type Plan struct {
	PlanID       string       `json:"plan_id"`
	ProposedAt   time.Time    `json:"proposed_at"`
	Steps        []string     `json:"steps"`
	Reason       string       `json:"reason,omitempty"`
	Targets      []PlanTarget `json:"targets,omitempty"`
	Approved     bool         `json:"approved,omitempty"`
	ApprovedAt   time.Time    `json:"approved_at"`
	Modified     bool         `json:"modified,omitempty"`
	Rejected     bool         `json:"rejected,omitempty"`
	RejectedAt   time.Time    `json:"rejected_at"`
	RejectReason string       `json:"reject_reason,omitempty"`
}

// NewSession returns an empty Session with an empty world.
func NewSession() *Session {
	return &Session{
		World:    world.New(),
		Plans:    map[string]*Plan{},
		Consumed: map[string]map[string]bool{},
	}
}
