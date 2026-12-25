package uiauditloop

import (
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
