package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
)

const (
	runnerClaude = "claude"
	runnerAgy    = "agy"
)

const (
	agyHookCommand = `top=$(git rev-parse --show-toplevel) && cd "$top" && go run ./cmd/primitives hook`
	agyStopCommand = `top=$(git rev-parse --show-toplevel) && cd "$top" && go run ./cmd/primitives stop`
)

func normalizeRunner(r string) (string, error) {
	if r == "" {
		return runnerClaude, nil
	}
	switch r {
	case runnerClaude, runnerAgy:
		return r, nil
	default:
		return "", fmt.Errorf("unknown -runner %q: want %q or %q", r, runnerClaude, runnerAgy)
	}
}

func conditionHasHook(condition string) bool {
	return condition == conditionHook || conditionHasStop(condition)
}

func conditionHasStop(condition string) bool {
	switch condition {
	case conditionHarness, conditionGuideLong, conditionGuideShort, conditionOld, conditionNew:
		return true
	default:
		return false
	}
}

// agyHooks returns the .agents/hooks.json payload for Antigravity CLI cells,
// or nil when the condition runs without hooks.
func agyHooks(condition string) ([]byte, error) {
	if !conditionHasHook(condition) {
		return nil, nil
	}
	entry := map[string]any{
		"PreInvocation": []map[string]any{
			{"type": "command", "command": agyHookCommand, "timeout": 30},
		},
	}
	if conditionHasStop(condition) {
		entry["Stop"] = []map[string]any{
			{"type": "command", "command": agyStopCommand, "timeout": 420},
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(map[string]any{"primitives": entry}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// writeRunnerConfig writes the runner-specific project settings/hooks file
// inside an isolated cell directory.
func writeRunnerConfig(cfg config, root *os.Root, condition string) error {
	runner, err := normalizeRunner(cfg.runner)
	if err != nil {
		return err
	}
	if runner == runnerAgy {
		// Keep an empty placeholder at .claude/settings.json so primitives lint
		// (e.g. tools.sessionlinks applies: .claude/settings.json) stays clean
		// inside isolated Antigravity cells without inheriting any Claude hooks.
		if err := root.MkdirAll(".claude", 0o700); err != nil {
			return err
		}
		if err := root.WriteFile(".claude/settings.json", []byte("{}\n"), 0o600); err != nil {
			return err
		}
		hooks, err := agyHooks(condition)
		if err != nil || len(hooks) == 0 {
			return err
		}
		if err := root.MkdirAll(".agents", 0o700); err != nil {
			return err
		}
		return root.WriteFile(".agents/hooks.json", hooks, 0o600)
	}
	settings, err := cellSettings(condition)
	if err != nil {
		return err
	}
	if err := root.MkdirAll(".claude", 0o700); err != nil {
		return err
	}
	return root.WriteFile(".claude/settings.json", settings, 0o600)
}

// agentCommandSpec builds the executable and argv for a single cell run.
func agentCommandSpec(cfg config, dir, prompt string) (string, []string, error) {
	runner, err := normalizeRunner(cfg.runner)
	if err != nil {
		return "", nil, err
	}
	if runner == runnerAgy {
		prog := cfg.agy
		if prog == "" {
			prog = "agy"
		}
		// Antigravity cells do not read Claude's Permissions.Deny rules; only
		// .agents/hooks.json applies. Keep runs in a disposable environment or
		// under -as-user.
		args := []string{
			"-p", prompt,
			"--model", cfg.model,
			"--output-format", "stream-json",
			"--dangerously-skip-permissions",
		}
		if cfg.effort != "" {
			args = append(args, "--effort", cfg.effort)
		}
		if cfg.timeout > 0 {
			args = append(args, "--print-timeout", cfg.timeout.String())
		}
		return prog, args, nil
	}
	prog := cfg.claude
	if prog == "" {
		prog = "claude"
	}
	args := []string{
		"-p", prompt,
		"--model", cfg.model,
		"--output-format", "stream-json", "--verbose",
		"--permission-mode", "acceptEdits",
		"--allowedTools", "Read", "Edit", "Write", "Grep", "Glob", "Bash",
		"--setting-sources", "project",
		"--strict-mcp-config",
		"--no-session-persistence",
		"--max-budget-usd", fmt.Sprintf("%.2f", cfg.cellBudget),
		"--settings", filepath.Join(dir, ".claude", "settings.json"),
	}
	return prog, args, nil
}

type agyStreamEvent struct {
	Event      string `json:"event"`
	StepUpdate *struct {
		StepIndex int    `json:"step_index"`
		State     string `json:"state"`
		StepType  string `json:"step_type"`
		ToolName  string `json:"tool_name"`
		ToolInfo  *struct {
			Name       string          `json:"name"`
			Parameters json.RawMessage `json:"parameters"`
		} `json:"tool_info"`
	} `json:"step_update"`
	Result *struct {
		Status          string  `json:"status"`
		Response        string  `json:"response"`
		Error           string  `json:"error"`
		NumTurns        int     `json:"num_turns"`
		DurationSeconds float64 `json:"duration_seconds"`
	} `json:"result"`
}

func consumeAgyEvent(c *cell, raw []byte, seenToolSteps, seenRegistrySteps map[int]bool) bool {
	var ev agyStreamEvent
	if json.Unmarshal(raw, &ev) != nil || ev.Event == "" {
		return false
	}
	switch ev.Event {
	case "step_update":
		su := ev.StepUpdate
		if su == nil {
			return true
		}
		isTool := su.StepType == "tool" || su.ToolName != "" || (su.ToolInfo != nil && su.ToolInfo.Name != "")
		if !isTool {
			return true
		}
		if !seenToolSteps[su.StepIndex] {
			seenToolSteps[su.StepIndex] = true
			c.ToolCalls++
		}
		if !seenRegistrySteps[su.StepIndex] && su.ToolInfo != nil && namesRegistry(su.ToolInfo.Parameters) {
			seenRegistrySteps[su.StepIndex] = true
			c.RegistryCalls++
		}
	case "result":
		if ev.Result == nil {
			return true
		}
		c.Answer = ev.Result.Response
		c.Turns = ev.Result.NumTurns
		if ev.Result.DurationSeconds > 0 {
			c.DurationMS = int64(math.Round(ev.Result.DurationSeconds * 1000))
		}
	}
	return true
}

func namesRegistry(raw []byte) bool {
	return bytes.Contains(raw, []byte("primitives/")) || bytes.Contains(raw, []byte("cmd/primitives"))
}

// preparedManifest records cells created by -prepare-only so -grade-only can
// grade them after an external harness (such as Antigravity subagents) finishes.
type preparedManifest struct {
	Runner  string         `json:"runner"`
	Model   string         `json:"model"`
	Base    string         `json:"base"`
	Head    string         `json:"head"`
	Started string         `json:"started"`
	Work    string         `json:"work"`
	Cells   []preparedCell `json:"cells"`
}

type preparedCell struct {
	Name      string `json:"name"`
	Dir       string `json:"dir"`
	Task      string `json:"task"`
	Condition string `json:"condition"`
	Run       int    `json:"run"`
	Start     string `json:"start"`
	Prompt    string `json:"prompt"`
}

func cellPrompt(c *cell) string {
	if c.Condition == conditionNudge {
		return c.task.Prompt + nudge
	}
	return c.task.Prompt
}

func taskByID(id string) (task, bool) {
	for _, t := range tasks {
		if t.ID == id {
			return t, true
		}
	}
	return task{}, false
}

func formatRunnerSummary(r report) string {
	runner := r.Runner
	if runner == "" {
		runner = runnerClaude
	}
	var parts []string
	parts = append(parts, fmt.Sprintf("Runner `%s`, model `%s`", runner, r.Model))
	parts = append(parts, fmt.Sprintf("base `%s`, head `%s`", r.Base, r.Head))
	if r.SpentUSD > 0 {
		parts = append(parts, fmt.Sprintf("spent $%.2f", r.SpentUSD))
	}
	return strings.Join(parts, "; ") + "."
}
