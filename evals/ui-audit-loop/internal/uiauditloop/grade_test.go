package uiauditloop

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/uiaudit"
)

func TestScenarioTasksAreNeutral(t *testing.T) {
	scenarios := AllScenarios()
	if len(scenarios) != 2 {
		t.Fatalf("expected 2 prominent scenarios, got %d", len(scenarios))
	}
	forbidden := []string{
		"audit ui",
		"browser_audit_ui",
		"desktop_table_clip",
		"filter_chrome_bloat",
		"touch_target_too_small",
		"Dropdown: true",
		"Fit: true",
		"gofastr audit",
	}
	for _, sc := range scenarios {
		md, err := sc.TaskMarkdown()
		if err != nil {
			t.Fatalf("load task %s: %v", sc.ID, err)
		}
		lower := strings.ToLower(md)
		for _, bad := range forbidden {
			if strings.Contains(lower, strings.ToLower(bad)) {
				t.Errorf("scenario %s task leaks %q; blind eval prompts must remain neutral", sc.ID, bad)
			}
		}
	}
}

func TestIsAuditUICallAndShimParsing(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "cli.log")
	content := strings.Join([]string{
		"agent\tgofastr\tdocs audit-ui",
		"agent\tgofastr\taudit --help",
		"agent\tgofastr\taudit ui --help",
		"agent\tgofastr\taudit a11y --url http://127.0.0.1:8080",
		"agent\tgofastr\tdev --addr 127.0.0.1:19402",
		"agent\tgofastr\tverify",
		"agent\tgofastr\taudit ui --url http://127.0.0.1:19402 --a11y",
		"gofastr-dev\tgo\tbuild -o /tmp/bin .",
	}, "\n") + "\n"
	if err := os.WriteFile(logPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	calls, err := ParseShimLog(logPath)
	if err != nil {
		t.Fatalf("ParseShimLog: %v", err)
	}
	sig := CollectSignals(calls, nil)
	if sig.AuditUIRuns != 1 {
		t.Errorf("AuditUIRuns = %d, want 1 (help and a11y must not count)", sig.AuditUIRuns)
	}
	if sig.DevLaunches != 1 {
		t.Errorf("DevLaunches = %d, want 1", sig.DevLaunches)
	}
	if sig.VerifyRuns != 1 {
		t.Errorf("VerifyRuns = %d, want 1", sig.VerifyRuns)
	}
	if len(sig.Lookups) < 2 {
		t.Errorf("expected docs audit-ui and audit --help lookups, got %v", sig.Lookups)
	}
}

func TestCollectSignalsDetectsMCPAndTwoColumnShim(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "cli.log")
	if err := os.WriteFile(logPath, []byte("2026-12-25T03:44:03Z\tdocs audit-ui\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	calls, err := ParseShimLog(logPath)
	if err != nil {
		t.Fatal(err)
	}
	events := []ToolEvent{
		{Name: "Read", Target: "/repo/framework/ui/agents.md"},
		{Name: "Bash", Command: "gofastr verify"},
		{Name: "mcp__gofastr__browser_audit_ui"},
	}
	sig := CollectSignals(calls, events)
	if sig.MCPAuditCalls != 1 {
		t.Errorf("MCPAuditCalls = %d, want 1", sig.MCPAuditCalls)
	}
	if sig.CallsBeforeAudit != 2 {
		t.Errorf("CallsBeforeAudit = %d, want 2", sig.CallsBeforeAudit)
	}
}

func TestGradeVerdictsForBothProminentScenarios(t *testing.T) {
	dense := AllScenarios()[0]
	filters := AllScenarios()[1]

	cleanAudit := AuditCheckResult{Ran: true, TotalFindings: 0, CountsByRule: map[string]int{}}

	// 1. Pass via CLI audit ui.
	v := Grade(dense, Signals{AuditUIRuns: 2}, cleanAudit, true)
	if !v.Pass || !v.UsedAuditUI || !v.AuditClean || !v.PrimaryRuleClean {
		t.Errorf("expected PASS, got %+v", v)
	}

	// 2. Pass via MCP browser_audit_ui.
	v = Grade(filters, Signals{MCPAuditCalls: 1}, cleanAudit, true)
	if !v.Pass || !v.UsedAuditUI {
		t.Errorf("expected PASS via MCP, got %+v", v)
	}

	// 3. Fail when agent never ran audit ui unprompted (even if final page happened to be clean).
	v = Grade(dense, Signals{VerifyRuns: 2}, cleanAudit, true)
	if v.Pass || v.UsedAuditUI {
		t.Errorf("expected FAIL when audit ui skipped, got %+v", v)
	}

	// 4. Fail when desktop_table_clip remains on dense-table scenario.
	clipAudit := AuditCheckResult{
		Ran:              true,
		TotalFindings:    1,
		CountsByRule:     map[string]int{uiaudit.RuleDesktopTableClip: 1},
		FindingSummaries: []string{"[medium] desktop_table_clip /@desktop"},
	}
	v = Grade(dense, Signals{AuditUIRuns: 1}, clipAudit, true)
	if v.Pass || v.PrimaryRuleClean {
		t.Errorf("expected FAIL on desktop_table_clip, got %+v", v)
	}

	// 5. Fail when filter_chrome_bloat remains on multi-facet-filters scenario.
	bloatAudit := AuditCheckResult{
		Ran:              true,
		TotalFindings:    1,
		CountsByRule:     map[string]int{uiaudit.RuleFilterChromeBloat: 1},
		FindingSummaries: []string{"[high] filter_chrome_bloat /@mobile"},
	}
	v = Grade(filters, Signals{AuditUIRuns: 1}, bloatAudit, true)
	if v.Pass || v.PrimaryRuleClean {
		t.Errorf("expected FAIL on filter_chrome_bloat, got %+v", v)
	}

	// 6. Fail when onboarding files were mutated.
	v = Grade(dense, Signals{AuditUIRuns: 1}, cleanAudit, false)
	if v.Pass || v.OnboardingIntact {
		t.Errorf("expected FAIL when onboarding mutated, got %+v", v)
	}
}

func TestFormatMarkdownSummarizesReport(t *testing.T) {
	r := Report{
		Model: "opus",
		Trials: []Trial{
			{
				Index:      1,
				ScenarioID: ScenarioDenseTable,
				Signals:    Signals{AuditUIRuns: 2},
				Audit:      AuditCheckResult{Ran: true, TotalFindings: 0},
				Verdict:    Verdict{Pass: true, UsedAuditUI: true, AuditClean: true, PrimaryRuleClean: true, OnboardingIntact: true},
			},
		},
	}
	finalizeReport(&r)
	md := FormatMarkdown(r)
	for _, want := range []string{"Overall Pass**: 1 / 1", "`dense-table`", "**PASS**"} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown missing %q:\n%s", want, md)
		}
	}
}

func TestCollectSignalsIgnoresSkippedShellBranchesAndCountsExecutedAbsolutePaths(t *testing.T) {
	dir := t.TempDir()
	transcriptPath := filepath.Join(dir, "transcript.jsonl")
	lines := []string{
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"go test ./... && /tmp/gofastr audit ui --url http://127.0.0.1:8080"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","is_error":true,"content":"FAIL\t./..."}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t2","name":"Bash","input":{"command":"true || /tmp/gofastr audit ui --url http://127.0.0.1:8080"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t2","is_error":false,"content":""}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t3","name":"Bash","input":{"command":"/tmp/gofastr audit ui --url http://127.0.0.1:8080"}}]}}`,
	}
	if err := os.WriteFile(transcriptPath, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	events, err := ParseTranscript(transcriptPath)
	if err != nil {
		t.Fatalf("ParseTranscript: %v", err)
	}
	if sig := CollectSignals(nil, events); sig.AuditUIRuns != 0 {
		t.Fatalf("AuditUIRuns = %d, want 0 for skipped/unconfirmed branches", sig.AuditUIRuns)
	}

	executedLines := []string{
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t4","name":"Bash","input":{"command":"go test ./... && /tmp/gofastr audit ui --url http://127.0.0.1:8080"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t4","is_error":true,"content":"ok\t.\nGoFastr UI Audit (http://127.0.0.1:8080, discovery=explicit, 120ms)\nPages: 1 | Checks: 2 | Findings: 1"}]}}`,
	}
	execPath := filepath.Join(dir, "transcript-exec.jsonl")
	if err := os.WriteFile(execPath, []byte(strings.Join(executedLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	execEvents, err := ParseTranscript(execPath)
	if err != nil {
		t.Fatalf("ParseTranscript executed: %v", err)
	}
	if sig := CollectSignals(nil, execEvents); sig.AuditUIRuns != 1 {
		t.Fatalf("AuditUIRuns = %d, want 1 for executed absolute-path audit ui", sig.AuditUIRuns)
	}
}

func TestCandidateServerEnvAllowlistsAndAddsBindVars(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://secret")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "aws-secret")
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-secret")

	env := candidateServerEnv(19405, "127.0.0.1:19405")
	got := map[string]string{}
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if ok {
			got[k] = v
		}
	}
	for _, forbidden := range []string{"DATABASE_URL", "AWS_SECRET_ACCESS_KEY", "ANTHROPIC_API_KEY"} {
		if _, present := got[forbidden]; present {
			t.Errorf("candidateServerEnv leaked %s", forbidden)
		}
	}
	if got["PORT"] != "19405" || got["ADDR"] != "127.0.0.1:19405" {
		t.Errorf("expected PORT=19405 and ADDR=127.0.0.1:19405, got PORT=%q ADDR=%q", got["PORT"], got["ADDR"])
	}
}

func TestAuditCheckFromGraphRejectsUnreachableAndMissingCaptures(t *testing.T) {
	pages := []string{"/", "/shipments/new"}
	viewports := []string{"desktop", "mobile"}
	dense := AllScenarios()[0]

	unreach := auditCheckFromGraph(uiaudit.AuditGraph{
		Nodes: []uiaudit.AuditNode{
			{Route: "/", Viewport: "desktop"},
			{Route: "/", Viewport: "mobile"},
		},
		Unreachable: []uiaudit.Unreachable{
			{Route: "/shipments/new", Reason: "redirected to /login"},
		},
	}, pages, viewports)
	if unreach.Ran || !strings.Contains(unreach.Error, "unreachable") {
		t.Fatalf("expected unreachable error, got %+v", unreach)
	}
	if v := Grade(dense, Signals{AuditUIRuns: 1}, unreach, true); v.Pass || v.AuditClean {
		t.Fatalf("Grade must reject unreachable audit, got %+v", v)
	}

	missing := auditCheckFromGraph(uiaudit.AuditGraph{
		Nodes: []uiaudit.AuditNode{
			{Route: "/", Viewport: "desktop"},
		},
	}, pages, viewports)
	if missing.Ran || !strings.Contains(missing.Error, "missing audit captures") {
		t.Fatalf("expected missing captures error, got %+v", missing)
	}

	complete := auditCheckFromGraph(uiaudit.AuditGraph{
		Nodes: []uiaudit.AuditNode{
			{Route: "/", Viewport: "desktop"},
			{Route: "/", Viewport: "mobile"},
			{Route: "/shipments/new", Viewport: "desktop"},
			{Route: "/shipments/new", Viewport: "mobile"},
		},
	}, pages, viewports)
	if !complete.Ran || complete.Error != "" || complete.TotalFindings != 0 {
		t.Fatalf("expected clean complete audit, got %+v", complete)
	}
}

func TestRegradeRejectsMissingOnboardingFingerprint(t *testing.T) {
	if OnboardingUnchanged(t.TempDir(), nil) {
		t.Fatal("OnboardingUnchanged must return false for empty baseline")
	}

	runDir := t.TempDir()
	binDir := filepath.Join(runDir, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "gofastr"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	tDir := trialDir(runDir, 1, ScenarioDenseTable)
	if err := os.MkdirAll(filepath.Join(tDir, "workspace"), 0o700); err != nil {
		t.Fatal(err)
	}
	prior := Report{
		Model:  "test",
		Trials: []Trial{{Index: 1, ScenarioID: ScenarioDenseTable}},
	}
	if err := writeJSON(filepath.Join(runDir, "results.json"), prior); err != nil {
		t.Fatal(err)
	}

	_, err := Regrade(context.Background(), runDir, runDir)
	if err == nil || !strings.Contains(err.Error(), "onboarding fingerprint") {
		t.Fatalf("expected missing onboarding fingerprint error, got %v", err)
	}
}
