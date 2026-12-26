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

	"github.com/DonaldMurillo/gofastr/evals/internal/childenv"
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
	ID        string `json:"id,omitempty"`
	Name      string `json:"name"`
	Command   string `json:"command,omitempty"`
	Target    string `json:"target,omitempty"`
	Output    string `json:"output,omitempty"`
	HasResult bool   `json:"has_result,omitempty"`
	IsError   bool   `json:"is_error,omitempty"`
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
	byID := map[string]int{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		parseTranscriptLine(strings.TrimSpace(sc.Text()), &events, byID)
	}
	return events, sc.Err()
}

type transcriptEnvelope struct {
	Type    string `json:"type"`
	Message struct {
		Content []transcriptBlock `json:"content"`
	} `json:"message"`
}

type transcriptBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	ToolUseID string          `json:"tool_use_id"`
	Name      string          `json:"name"`
	IsError   bool            `json:"is_error"`
	Input     json.RawMessage `json:"input"`
	Content   json.RawMessage `json:"content"`
}

func parseTranscriptLine(line string, events *[]ToolEvent, byID map[string]int) {
	if line == "" || !strings.HasPrefix(line, "{") {
		return
	}
	var env transcriptEnvelope
	if err := json.Unmarshal([]byte(line), &env); err != nil {
		return
	}
	for _, block := range env.Message.Content {
		switch block.Type {
		case "tool_use":
			appendToolUseBlock(block, events, byID)
		case "tool_result":
			attachToolResultBlock(block, *events, byID)
		}
	}
}

func appendToolUseBlock(block transcriptBlock, events *[]ToolEvent, byID map[string]int) {
	var inp struct {
		Command  string `json:"command"`
		FilePath string `json:"file_path"`
		Path     string `json:"path"`
	}
	if err := json.Unmarshal(block.Input, &inp); err != nil {
		return
	}
	ev := ToolEvent{ID: block.ID, Name: block.Name, Command: inp.Command, Target: inp.FilePath}
	if ev.Target == "" {
		ev.Target = inp.Path
	}
	if block.ID != "" {
		byID[block.ID] = len(*events)
	}
	*events = append(*events, ev)
}

func attachToolResultBlock(block transcriptBlock, events []ToolEvent, byID map[string]int) {
	idx, ok := byID[block.ToolUseID]
	if !ok || idx < 0 || idx >= len(events) {
		return
	}
	events[idx].HasResult = true
	events[idx].IsError = block.IsError
	events[idx].Output = extractToolResultText(block.Content)
}

func extractToolResultText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var parts []struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return ""
	}
	var b strings.Builder
	for _, p := range parts {
		if p.Text != "" {
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(p.Text)
		}
	}
	return b.String()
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
	lookupSeen := map[string]bool{}
	addLookup := func(l string) {
		if l != "" && !lookupSeen[l] {
			lookupSeen[l] = true
			s.Lookups = append(s.Lookups, l)
		}
	}

	shimAuditUI, shimDev, shimVerify := collectShimSignals(calls, &s, addLookup)
	transcriptAuditUI, transcriptDev, transcriptVerify := collectTranscriptSignals(events, &s, addLookup)

	s.AuditUIRuns = max(shimAuditUI, transcriptAuditUI)
	s.DevLaunches = max(shimDev, transcriptDev)
	s.VerifyRuns = max(shimVerify, transcriptVerify)
	return s
}

func collectShimSignals(calls []ShimCall, s *Signals, addLookup func(string)) (auditUI, dev, verify int) {
	for _, c := range calls {
		if c.Caller != "" && c.Caller != "agent" {
			continue
		}
		if IsAuditUICall(c.Tool, c.Args) {
			auditUI++
			s.AuditCommands = append(s.AuditCommands, c.Tool+" "+strings.Join(c.Args, " "))
		} else if l := isAuditLookup(c.Tool, c.Args); l != "" {
			addLookup(l)
		}
		d, v := classifyGofastrCommand(c.Tool, c.Args)
		dev += d
		verify += v
	}
	return auditUI, dev, verify
}

func collectTranscriptSignals(events []ToolEvent, s *Signals, addLookup func(string)) (auditUI, dev, verify int) {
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
			a, d, v := collectBashEventSignals(ev, addLookup)
			auditUI += a
			dev += d
			verify += v
			if a > 0 {
				usedAuditHere = true
			}
		}
		if s.CallsBeforeAudit < 0 && usedAuditHere {
			s.CallsBeforeAudit = i
		}
	}
	return auditUI, dev, verify
}

func collectBashEventSignals(ev ToolEvent, addLookup func(string)) (auditUI, dev, verify int) {
	segs := splitShellSegments(ev.Command)
	hasOr := hasOrSegment(segs)
	for _, seg := range segs {
		tool, args, ok := parseShellCommandTokens(seg.text)
		if !ok {
			continue
		}
		if IsAuditUICall(tool, args) {
			if bashSegmentExecuted(ev, seg, hasOr) {
				auditUI++
			}
		} else if l := isAuditLookup(tool, args); l != "" {
			addLookup(l)
		}
		d, v := classifyGofastrCommand(tool, args)
		dev += d
		verify += v
	}
	return auditUI, dev, verify
}

func parseShellCommandTokens(seg string) (tool string, args []string, ok bool) {
	toks := strings.Fields(seg)
	k := 0
	for k < len(toks) && strings.Contains(toks[k], "=") && !strings.HasPrefix(toks[k], "-") {
		k++
	}
	if k >= len(toks) {
		return "", nil, false
	}
	return toks[k], toks[k+1:], true
}

func classifyGofastrCommand(tool string, args []string) (dev, verify int) {
	clean := stripLeadingGlobalFlags(args)
	if path.Base(tool) != "gofastr" || len(clean) == 0 || hasHelpFlag(clean[1:]) {
		return 0, 0
	}
	switch clean[0] {
	case "dev":
		return 1, 0
	case "verify":
		return 0, 1
	}
	return 0, 0
}

func bashSegmentExecuted(ev ToolEvent, seg shellSegment, hasOr bool) bool {
	if !ev.HasResult {
		return false
	}
	if hasAuditUIOutput(ev.Output) {
		return true
	}
	if ev.IsError || seg.op == "||" || hasOr {
		return false
	}
	return true
}

func hasAuditUIOutput(out string) bool {
	if strings.Contains(out, "GoFastr UI Audit (") {
		return true
	}
	return strings.Contains(out, `"base_url"`) && strings.Contains(out, `"nodes"`) && strings.Contains(out, `"findings"`)
}

type shellSegment struct {
	text string
	op   string
}

func hasOrSegment(segs []shellSegment) bool {
	for _, seg := range segs {
		if seg.op == "||" {
			return true
		}
	}
	return false
}

func splitShellSegments(cmd string) []shellSegment {
	var out []shellSegment
	var cur strings.Builder
	inSingle, inDouble := false, false
	pendingOp := ""
	flush := func(nextOp string) {
		if t := strings.TrimSpace(cur.String()); t != "" {
			out = append(out, shellSegment{text: t, op: pendingOp})
		}
		cur.Reset()
		pendingOp = nextOp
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
			if op, advance := shellSepAt(cmd, i); advance > 0 {
				flush(op)
				i += advance - 1
				continue
			}
		}
		cur.WriteByte(ch)
	}
	flush("")
	return out
}

func shellSepAt(cmd string, i int) (string, int) {
	ch := cmd[i]
	if ch == ';' || ch == '\n' {
		return string(ch), 1
	}
	if (ch == '&' || ch == '|') && i+1 < len(cmd) && cmd[i+1] == ch {
		return cmd[i : i+2], 2
	}
	return "", 0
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
		return false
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
	buildCmd.WaitDelay = 5 * time.Second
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
	srv.Env = candidateServerEnv(port, addr)
	proc, err := proctree.Start(ctx, srv)
	if err != nil {
		res.Error = fmt.Sprintf("start built app: %v", err)
		return res
	}
	defer proc.Stop()

	if !waitForAppReady(baseURL, 15*time.Second) {
		res.Error = fmt.Sprintf("app did not become ready at %s within 15s", baseURL)
		return res
	}

	stdout, err := execAuditUIJSON(ctx, gofastrBin, workspace, baseURL, pages)
	if err != nil {
		res.Error = err.Error()
		return res
	}

	var graph uiaudit.AuditGraph
	if err := json.Unmarshal(stdout, &graph); err != nil {
		res.Error = fmt.Sprintf("decode audit json: %v", err)
		return res
	}

	return auditCheckFromGraph(graph, pages, []string{"desktop", "mobile"})
}

func waitForAppReady(baseURL string, timeout time.Duration) bool {
	client := &http.Client{Timeout: 2 * time.Second}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		resp, err := client.Get(baseURL + "/")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode < 500 {
				return true
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	return false
}

func execAuditUIJSON(ctx context.Context, gofastrBin, workspace, baseURL string, pages []string) ([]byte, error) {
	args := []string{
		"audit", "ui",
		"--url", baseURL,
		"--pages", strings.Join(pages, ","),
		"--viewports", "desktop,mobile",
		"--json",
	}
	auditCmd := exec.CommandContext(ctx, gofastrBin, args...)
	auditCmd.Dir = workspace
	auditCmd.WaitDelay = 5 * time.Second
	stdout, err := auditCmd.Output()
	if err == nil {
		return stdout, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 && len(stdout) > 0 {
		return stdout, nil
	}
	stderr := ""
	if exitErr != nil {
		stderr = strings.TrimSpace(string(exitErr.Stderr))
	}
	return nil, fmt.Errorf("gofastr audit ui failed: %v (%s)", err, stderr)
}

func candidateServerEnv(port int, addr string) []string {
	return append(childenv.Allowlisted(), fmt.Sprintf("PORT=%d", port), "ADDR="+addr)
}

func auditCheckFromGraph(graph uiaudit.AuditGraph, pages, viewports []string) AuditCheckResult {
	res := AuditCheckResult{
		DurationMs:    graph.DurationMs,
		TotalFindings: len(graph.Findings),
		CountsByRule:  map[string]int{},
	}
	for _, f := range graph.Findings {
		res.CountsByRule[f.RuleID]++
		res.FindingSummaries = append(res.FindingSummaries,
			fmt.Sprintf("[%s] %s %s@%s", f.Severity, f.RuleID, f.Route, f.Viewport))
	}
	if len(graph.Unreachable) > 0 {
		parts := make([]string, 0, len(graph.Unreachable))
		for _, u := range graph.Unreachable {
			parts = append(parts, fmt.Sprintf("%s (%s)", u.Route, u.Reason))
		}
		res.Error = "unreachable pages: " + strings.Join(parts, "; ")
		return res
	}
	if missing := missingAuditCaptures(graph.Nodes, pages, viewports); len(missing) > 0 {
		res.Error = "missing audit captures: " + strings.Join(missing, ", ")
		return res
	}
	res.Ran = true
	return res
}

func missingAuditCaptures(nodes []uiaudit.AuditNode, pages, viewports []string) []string {
	if len(pages) == 0 {
		if len(nodes) == 0 {
			return []string{"no pages captured"}
		}
		return nil
	}
	seen := make(map[string]bool, len(nodes))
	for _, n := range nodes {
		seen[normalizeAuditRoute(n.Route)+"@"+strings.ToLower(strings.TrimSpace(n.Viewport))] = true
	}
	var missing []string
	for _, p := range pages {
		norm := normalizeAuditRoute(p)
		for _, vp := range viewports {
			key := norm + "@" + strings.ToLower(strings.TrimSpace(vp))
			if !seen[key] {
				missing = append(missing, key)
			}
		}
	}
	return missing
}

func normalizeAuditRoute(route string) string {
	r := strings.TrimSpace(route)
	if r == "" {
		return "/"
	}
	return path.Clean("/" + r)
}
