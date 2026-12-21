package primitives

import (
	"encoding/json"
	"io"
	"strings"
)

type HookEvent struct {
	Event   string `json:"hook_event_name"`
	Session string `json:"session_id"`
	Active  bool   `json:"stop_hook_active"`

	// Antigravity hooks send camelCase protojson fields.
	CamelEvent         string `json:"hookEventName"`
	ConversationID     string `json:"conversationId"`
	ContinuationActive bool   `json:"continuationActive"`
	TerminationReason  string `json:"terminationReason"`
	FullyIdle          *bool  `json:"fullyIdle"`
}

func (e HookEvent) antigravity() bool {
	return e.ConversationID != "" || e.CamelEvent != ""
}

func (e HookEvent) SessionID() string {
	if e.Session != "" {
		return e.Session
	}
	return e.ConversationID
}

func (e HookEvent) eventName() string {
	if e.Event != "" {
		return e.Event
	}
	return e.CamelEvent
}

func (e HookEvent) SkipStop() bool {
	if e.Active || e.ContinuationActive {
		return true
	}
	if e.antigravity() {
		if e.FullyIdle != nil && !*e.FullyIdle {
			return true
		}
		if e.TerminationReason != "" && e.TerminationReason != "NO_TOOL_CALL" {
			return true
		}
	}
	return false
}

func ReadHookEvent(stdin io.Reader) (HookEvent, error) {
	var event HookEvent
	err := json.NewDecoder(stdin).Decode(&event)
	return event, err
}

func WriteHookOutput(stdout io.Writer, event HookEvent, text string) int {
	if event.antigravity() {
		return writeAntigravityHook(stdout, text)
	}
	if text == "" {
		return 0
	}
	out := map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": event.eventName(), "additionalContext": text}}
	if err := json.NewEncoder(stdout).Encode(out); err != nil {
		return 2
	}
	return 0
}

func writeAntigravityHook(stdout io.Writer, text string) int {
	out := map[string]any{}
	if text != "" {
		out["injectSteps"] = []map[string]any{
			{"systemMessage": map[string]string{"systemMessage": text}},
		}
	}
	if err := json.NewEncoder(stdout).Encode(out); err != nil {
		return 2
	}
	return 0
}

func WriteStopOutput(stdout io.Writer, event HookEvent, reason string) int {
	if event.antigravity() {
		out := map[string]string{}
		if reason != "" {
			out["decision"] = "continue"
			out["reason"] = reason
		}
		if err := json.NewEncoder(stdout).Encode(out); err != nil {
			return 2
		}
		return 0
	}
	if reason == "" {
		return 0
	}
	if err := json.NewEncoder(stdout).Encode(map[string]string{"decision": "block", "reason": reason}); err != nil {
		return 2
	}
	return 0
}

func StopBlock(problems []string) string {
	return "What you changed does not pass yet. Fix it before you finish.\n\n" + strings.Join(problems, "\n")
}
