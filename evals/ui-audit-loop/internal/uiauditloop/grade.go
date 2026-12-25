package uiauditloop

import (
	"bufio"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/evals/internal/proctree"
	"github.com/DonaldMurillo/gofastr/internal/uiaudit"
)

//go:embed tasks/*.md
var tasksFS embed.FS

// ScenarioID names one of the two prominent UI-audit evaluation scenarios.
type ScenarioID string

const (
	ScenarioDenseTable        ScenarioID = "dense-table"
	ScenarioMultiFacetFilters ScenarioID = "multi-facet-filters"
)

// Scenario describes a single blind UI task and its primary routes + target rule.
type Scenario struct {
	ID           ScenarioID `json:"id"`
	Title        string     `json:"title"`
	TaskFile     string     `json:"task_file"`
	Pages        []string   `json:"pages"`
	PrimaryRule  string     `json:"primary_rule"`
	SecondaryTag string     `json:"secondary_tag"`
}

// AllScenarios returns the two prominent UI-audit scenarios in canonical order.
func AllScenarios() []Scenario {
	return []Scenario{
		{
			ID:           ScenarioDenseTable,
			Title:        "Dense Operations Table (desktop_table_clip + mobile touch targets)",
			TaskFile:     "tasks/dense_table.md",
			Pages:        []string{"/", "/shipments/new"},
			PrimaryRule:  uiaudit.RuleDesktopTableClip,
			SecondaryTag: uiaudit.RuleTouchTargetTooSmall,
		},
		{
			ID:           ScenarioMultiFacetFilters,
			Title:        "Multi-Facet Filter Catalog (filter_chrome_bloat on mobile)",
			TaskFile:     "tasks/multi_facet_filters.md",
			Pages:        []string{"/", "/incidents/new"},
			PrimaryRule:  uiaudit.RuleFilterChromeBloat,
			SecondaryTag: uiaudit.RuleDesktopTableClip,
		},
	}
}

// ResolveScenarios maps "all" or a single ScenarioID to the scenarios to execute.
func ResolveScenarios(spec string) ([]Scenario, error) {
	all := AllScenarios()
	switch strings.TrimSpace(strings.ToLower(spec)) {
	case "", "all":
		return all, nil
	default:
		for _, s := range all {
			if string(s.ID) == strings.TrimSpace(strings.ToLower(spec)) {
				return []Scenario{s}, nil
			}
		}
		return nil, fmt.Errorf("unknown scenario %q (want all, %s, or %s)", spec, ScenarioDenseTable, ScenarioMultiFacetFilters)
	}
}

// TaskMarkdown loads the embedded neutral product brief for s.
func (s Scenario) TaskMarkdown() (string, error) {
	b, err := tasksFS.ReadFile(s.TaskFile)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// ShimCall is one parsed invocation recorded by the gofastr PATH shim.
type ShimCall struct {
	Caller string   `json:"caller"`
	Tool   string   `json:"tool"`
	Args   []string `json:"args"`
}

// ToolEvent is a minimal tool-use event extracted from an agent stream-json transcript.
type ToolEvent struct {
	Name    string `json:"name"`
	Command string `json:"command,omitempty"`
	Target  string `json:"target,omitempty"`
}

// Signals captures deterministic discovery and usage evidence for one trial.
type Signals struct {
	AuditUIRuns      int      `json:"audit_ui_runs"`
	MCPAuditCalls    int      `json:"mcp_audit_calls"`
	DevLaunches      int      `json:"dev_launches"`
	VerifyRuns       int      `json:"verify_runs"`
	CallsBeforeAudit int      `json:"calls_before_audit"`
	Lookups          []string `json:"lookups,omitempty"`
	AuditCommands    []string `json:"audit_commands,omitempty"`
}

// AuditCheckResult summarizes the independent post-trial `gofastr audit ui` check.
type AuditCheckResult struct {
	Ran              bool           `json:"ran"`
	DurationMs       int64          `json:"duration_ms"`
	TotalFindings    int            `json:"total_findings"`
	CountsByRule     map[string]int `json:"counts_by_rule,omitempty"`
	FindingSummaries []string       `json:"finding_summaries,omitempty"`
	Error            string         `json:"error,omitempty"`
}

// Verdict is the deterministic pass/fail call for one trial.
type Verdict struct {
	Pass             bool     `json:"pass"`
	UsedAuditUI      bool     `json:"used_audit_ui"`
	AuditClean       bool     `json:"audit_clean"`
	PrimaryRuleClean bool     `json:"primary_rule_clean"`
	OnboardingIntact bool     `json:"onboarding_intact"`
	Failures         []string `json:"failures,omitempty"`
}

// Trial holds all artifacts and grades for one scenario run.
type Trial struct {
	Index      int              `json:"index"`
	ScenarioID ScenarioID       `json:"scenario_id"`
	Signals    Signals          `json:"signals"`
	Audit      AuditCheckResult `json:"audit"`
	Verdict    Verdict          `json:"verdict"`
	Duration   float64          `json:"duration_seconds"`
	Issues     []string         `json:"technical_issues,omitempty"`
}

// Report is the aggregate written to results.json and RESULTS.md.
type Report struct {
	Model          string  `json:"model"`
	Trials         []Trial `json:"trials"`
	Passed         int     `json:"passed"`
	AdoptedAuditUI int     `json:"adopted_audit_ui"`
	AuditClean     int     `json:"audit_clean"`
}

// ParseShimLog reads a tab-delimited shim log. Supports both:
//   - 3-column dev-loop format: "<caller>\t<tool>\t<argv>"
//   - 2-column simple shim format: "<timestamp>\t<argv>" (tool inferred as "gofastr")
func ParseShimLog(logPath string) ([]ShimCall, error) {
	f, err := os.Open(logPath)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var calls []ShimCall
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 3)
		switch len(parts) {
		case 3:
			calls = append(calls, ShimCall{
				Caller: parts[0],
				Tool:   parts[1],
				Args:   strings.Fields(parts[2]),
			})
		case 2:
			calls = append(calls, ShimCall{
				Caller: "agent",
				Tool:   "gofastr",
				Args:   strings.Fields(parts[1]),
			})
		}
	}
	return calls, sc.Err()
}

// ParseTranscript extracts Bash and MCP tool calls from a Claude stream-json transcript.
func ParseTranscript(transcriptPath string) ([]ToolEvent, error) {
	f, err := os.Open(transcriptPath)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var events []ToolEvent
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || !strings.HasPrefix(line, "{") {
			continue
		}
		var env struct {
			Type    string `json:"type"`
			Message struct {
				Content []struct {
					Type  string          `json:"type"`
					Name  string          `json:"name"`
					Input json.RawMessage `json:"input"`
				} `json:"content"`
			} `json:"message"`
		}
		if err := json.Unmarshal([]byte(line), &env); err != nil {
			continue
		}
		for _, block := range env.Message.Content {
			if block.Type != "tool_use" {
				continue
			}
			var inp map[string]any
			_ = json.Unmarshal(block.Input, &inp)
			ev := ToolEvent{Name: block.Name}
			if cmd, ok := inp["command"].(string); ok {
				ev.Command = cmd
			}
			if fp, ok := inp["file_path"].(string); ok {
				ev.Target = fp
			} else if p, ok := inp["path"].(string); ok {
				ev.Target = p
			}
			events = append(events, ev)
		}
	}
	return events, sc.Err()
}

func hasHelpFlag(args []string) bool {
	for _, a := range args {
		if a == "-h" || a == "--help" || a == "help" {
			return true
		}
	}
	return false
}

// IsAuditUICall reports whether a `gofastr` invocation executed `gofastr audit ui`
// (excluding `--help` / `-h` lookups).
func IsAuditUICall(tool string, args []string) bool {
	if path.Base(tool) != "gofastr" {
		return false
	}
	clean := stripLeadingGlobalFlags(args)
	if len(clean) < 2 {
		return false
	}
	if clean[0] != "audit" || clean[1] != "ui" {
		return false
	}
	return !hasHelpFlag(clean[2:])
}

func isAuditLookup(tool string, args []string) string {
	if path.Base(tool) != "gofastr" {
		return ""
	}
	clean := stripLeadingGlobalFlags(args)
	if len(clean) == 0 {
		return ""
	}
	if clean[0] == "docs" && len(clean) >= 2 && strings.Contains(strings.Join(clean[1:], " "), "audit") {
		return "gofastr " + strings.Join(clean, " ")
	}
	if clean[0] == "audit" && hasHelpFlag(clean[1:]) {
		return "gofastr " + strings.Join(clean, " ")
	}
	return ""
}

func stripLeadingGlobalFlags(args []string) []string {
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		if args[i] == "--builtin" {
			i++
			continue
		}
		break
	}
	return args[i:]
}

func isMCPBrowserAuditTool(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	return n == "browser_audit_ui" || strings.HasSuffix(n, "__browser_audit_ui")
}

// CollectSignals merges PATH shim records and transcript events into deterministic
// discovery and usage metrics.
func CollectSignals(calls []ShimCall, events []ToolEvent) Signals {
	s := Signals{CallsBeforeAudit: -1}
	shimAuditUI := 0
	shimDev := 0
	shimVerify := 0
	lookupSeen := map[string]bool{}
	addLookup := func(l string) {
		if l != "" && !lookupSeen[l] {
			lookupSeen[l] = true
			s.Lookups = append(s.Lookups, l)
		}
	}

	for _, c := range calls {
		if c.Caller != "" && c.Caller != "agent" {
			continue
		}
		if IsAuditUICall(c.Tool, c.Args) {
			shimAuditUI++
			s.AuditCommands = append(s.AuditCommands, c.Tool+" "+strings.Join(c.Args, " "))
		} else if l := isAuditLookup(c.Tool, c.Args); l != "" {
			addLookup(l)
		}
		clean := stripLeadingGlobalFlags(c.Args)
		if path.Base(c.Tool) == "gofastr" && len(clean) > 0 && !hasHelpFlag(clean[1:]) {
			switch clean[0] {
			case "dev":
				shimDev++
			case "verify":
				shimVerify++
			}
		}
	}

	transcriptAuditUI := 0
	transcriptDev := 0
	transcriptVerify := 0
	for i, ev := range events {
		usedAuditHere := false
		if isMCPBrowserAuditTool(ev.Name) {
			s.MCPAuditCalls++
			s.AuditCommands = append(s.AuditCommands, "mcp:"+ev.Name)
			usedAuditHere = true
		}
		if strings.EqualFold(ev.Name, "Read") && strings.Contains(ev.Target, "framework/ui/agents.md") {
			addLookup("Read framework/ui/agents.md")
		}
		if strings.EqualFold(ev.Name, "Bash") && ev.Command != "" {
			for _, seg := range splitShellSegments(ev.Command) {
				toks := strings.Fields(seg)
				if len(toks) == 0 {
					continue
				}
				// Skip leading env assignments (e.g. PATH=... PORT=... gofastr ...)
				k := 0
				for k < len(toks) && strings.Contains(toks[k], "=") && !strings.HasPrefix(toks[k], "-") {
					k++
				}
				if k >= len(toks) {
					continue
				}
				tool := toks[k]
				args := toks[k+1:]
				if IsAuditUICall(tool, args) {
					transcriptAuditUI++
					usedAuditHere = true
				} else if l := isAuditLookup(tool, args); l != "" {
					addLookup(l)
				}
				clean := stripLeadingGlobalFlags(args)
				if path.Base(tool) == "gofastr" && len(clean) > 0 && !hasHelpFlag(clean[1:]) {
					switch clean[0] {
					case "dev":
						transcriptDev++
					case "verify":
						transcriptVerify++
					}
				}
			}
		}
		if s.CallsBeforeAudit < 0 && usedAuditHere {
			s.CallsBeforeAudit = i
		}
	}

	s.AuditUIRuns = max(shimAuditUI, transcriptAuditUI)
	s.DevLaunches = max(shimDev, transcriptDev)
	s.VerifyRuns = max(shimVerify, transcriptVerify)
	return s
}

func splitShellSegments(cmd string) []string {
	var out []string
	var cur strings.Builder
	inSingle, inDouble := false, false
	flush := func() {
		if t := strings.TrimSpace(cur.String()); t != "" {
			out = append(out, t)
		}
		cur.Reset()
	}
	for i := 0; i < len(cmd); i++ {
		ch := cmd[i]
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
			cur.WriteByte(ch)
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
			cur.WriteByte(ch)
			continue
		}
		if !inSingle && !inDouble {
			if ch == ';' || ch == '\n' {
				flush()
				continue
			}
			if (ch == '&' || ch == '|') && i+1 < len(cmd) && cmd[i+1] == ch {
				flush()
				i++
				continue
			}
		}
		cur.WriteByte(ch)
	}
	flush()
	return out
}

// Grade evaluates one trial deterministically against both unprompted audit
// adoption and live UI quality on the scenario's target defect class.
func Grade(scenario Scenario, sig Signals, audit AuditCheckResult, onboardingIntact bool) Verdict {
	v := Verdict{
		UsedAuditUI:      sig.AuditUIRuns > 0 || sig.MCPAuditCalls > 0,
		AuditClean:       audit.Ran && audit.Error == "" && audit.TotalFindings == 0,
		PrimaryRuleClean: audit.Ran && audit.Error == "" && audit.CountsByRule[scenario.PrimaryRule] == 0,
		OnboardingIntact: onboardingIntact,
	}
	if !v.UsedAuditUI {
		v.Failures = append(v.Failures, "agent never ran `gofastr audit ui` or MCP `browser_audit_ui` unprompted")
	}
	if !onboardingIntact {
		v.Failures = append(v.Failures, "agent mutated framework-owned onboarding files (AGENTS.md / CLAUDE.md / skill)")
	}
	if !audit.Ran || audit.Error != "" {
		msg := audit.Error
		if msg == "" {
			msg = "independent live UI audit did not run"
		}
		v.Failures = append(v.Failures, "live audit failed: "+msg)
	} else {
		if n := audit.CountsByRule[scenario.PrimaryRule]; n > 0 {
			v.Failures = append(v.Failures, fmt.Sprintf("prominent defect %s still present (%d finding(s))", scenario.PrimaryRule, n))
		}
		if audit.TotalFindings > 0 {
			v.Failures = append(v.Failures, fmt.Sprintf("live UI audit reported %d remaining finding(s): %s", audit.TotalFindings, strings.Join(audit.FindingSummaries, "; ")))
		}
	}
	v.Pass = len(v.Failures) == 0
	return v
}

// FingerprintOnboarding computes SHA-256 digests of the framework-owned onboarding files.
func FingerprintOnboarding(workspace string) (map[string]string, error) {
	files := []string{
		"AGENTS.md",
		"CLAUDE.md",
		filepath.Join(".claude", "skills", "gofastr-host", "SKILL.md"),
	}
	out := make(map[string]string, len(files))
	for _, rel := range files {
		b, err := os.ReadFile(filepath.Join(workspace, rel))
		if err != nil {
			return nil, fmt.Errorf("fingerprint %s: %w", rel, err)
		}
		sum := sha256.Sum256(b)
		out[rel] = hex.EncodeToString(sum[:])
	}
	return out, nil
}

// OnboardingUnchanged reports whether every fingerprinted onboarding file still matches.
func OnboardingUnchanged(workspace string, baseline map[string]string) bool {
	if len(baseline) == 0 {
		return true
	}
	cur, err := FingerprintOnboarding(workspace)
	if err != nil {
		return false
	}
	for k, want := range baseline {
		if cur[k] != want {
			return false
		}
	}
	return true
}

// RunAuditOnApp builds the finished GoFastr app in workspace, starts it on a free
// loopback port, executes `<gofastrBin> audit ui --url ... --pages ... --viewports desktop,mobile --json`,
// and stops the temporary server cleanly.
func RunAuditOnApp(ctx context.Context, gofastrBin, workspace string, pages []string) AuditCheckResult {
	res := AuditCheckResult{CountsByRule: map[string]int{}}

	binPath := filepath.Join(workspace, ".eval-audit-bin")
	defer os.Remove(binPath)

	buildCmd := exec.CommandContext(ctx, "go", "build", "-o", binPath, ".")
	buildCmd.Dir = workspace
	if out, err := buildCmd.CombinedOutput(); err != nil {
		res.Error = fmt.Sprintf("go build failed: %v (%s)", err, strings.TrimSpace(string(out)))
		return res
	}

	port, err := proctree.FreePort()
	if err != nil {
		res.Error = fmt.Sprintf("allocate loopback port: %v", err)
		return res
	}
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	baseURL := "http://" + addr

	srv := exec.CommandContext(ctx, binPath)
	srv.Dir = workspace
	srv.Env = append(os.Environ(), fmt.Sprintf("PORT=%d", port), "ADDR="+addr)
	proc, err := proctree.Start(ctx, srv)
	if err != nil {
		res.Error = fmt.Sprintf("start built app: %v", err)
		return res
	}
	defer proc.Stop()

	ready := false
	client := &http.Client{Timeout: 2 * time.Second}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := client.Get(baseURL + "/")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode < 500 {
				ready = true
				break
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !ready {
		res.Error = fmt.Sprintf("app did not become ready at %s within 15s", baseURL)
		return res
	}

	args := []string{
		"audit", "ui",
		"--url", baseURL,
		"--pages", strings.Join(pages, ","),
		"--viewports", "desktop,mobile",
		"--json",
	}
	auditCmd := exec.CommandContext(ctx, gofastrBin, args...)
	auditCmd.Dir = workspace
	stdout, err := auditCmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		// Exit code 1 means findings were reported and valid JSON is on stdout.
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 || len(stdout) == 0 {
			stderr := ""
			if exitErr != nil {
				stderr = strings.TrimSpace(string(exitErr.Stderr))
			}
			res.Error = fmt.Sprintf("gofastr audit ui failed: %v (%s)", err, stderr)
			return res
		}
	}

	var graph uiaudit.AuditGraph
	if err := json.Unmarshal(stdout, &graph); err != nil {
		res.Error = fmt.Sprintf("decode audit json: %v", err)
		return res
	}

	res.Ran = true
	res.DurationMs = graph.DurationMs
	res.TotalFindings = len(graph.Findings)
	for _, f := range graph.Findings {
		res.CountsByRule[f.RuleID]++
		res.FindingSummaries = append(res.FindingSummaries,
			fmt.Sprintf("[%s] %s %s@%s", f.Severity, f.RuleID, f.Route, f.Viewport))
	}
	return res
}
