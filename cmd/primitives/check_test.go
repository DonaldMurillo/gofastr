package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/primitives"
)

func initCheckFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"AGENTS.md": "1. See `a/a-positive`.\n",
		"go.mod":    "module example.test/m\n\ngo 1.24\n",
		"a/a.go":    "package a\n\nfunc A() int { return 1 }\n",
		"b/b.go":    "package b\n\nfunc B() int { return 1 }\n",
		"docs/a.md": "# A\n",
		"primitives/northstars/architecture.yml": `northstar: architecture
summary: Architecture north star.
when:
  - changing a or b
covers:
  - a
decisions:
  - id: keep-a-clean
    date: 2026-12-10
    status: accepted
    decision: Keep A and B in lockstep.
    rejected:
      - option: Drift them.
        why: Drift causes bugs.
`,
		"primitives/a/primitive.yml": `primitive: a
summary: Package A.
code:
  - a/
docs:
  - docs/a.md
on_change:
  - Check docs/a.md whenever A changes.
twins:
  - job: Compute the constant.
    why: Separate packages for fixture.
    status: apart
    parity:
      - a.TestA
    sites:
      - path: a/a.go
        note: A()
      - path: b/b.go
        note: B()
invariants:
  - id: a-positive
    rule: A returns a positive integer.
    enforced_by:
      - test: a.TestA
  - id: a-reviewed
    rule: A never hides errors.
    judge: Does this change swallow an error in A?
`,
		"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\n",
	}
	for name, body := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"add", "-A"},
		{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "start"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return root
}

func TestCheckCommand(t *testing.T) {
	root := initCheckFixture(t)

	// Stage a change to a/a.go without updating docs/a.md.
	if err := os.WriteFile(filepath.Join(root, "a/a.go"), []byte("package a\n\nfunc A() int { return 2 }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "add", "a/a.go")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git add: %v\n%s", err, out)
	}

	var stdout, stderr bytes.Buffer
	if code := run(root, []string{"check", "--staged"}, strings.NewReader(""), &stdout, &stderr); code != 0 {
		t.Fatalf("check --staged exited %d, stderr=%q", code, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{
		"TWINS",
		"Compute the constant.",
		"docs/a.md",
		"Check docs/a.md whenever A changes.",
		"JUDGED INVARIANTS",
		"Does this change swallow an error in A?",
		"GOVERNING NORTH STARS",
		"keep-a-clean",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("check --staged output missing %q:\n%s", want, out)
		}
	}

	if strings.Contains(out, "RULE / DECISION EDITS") {
		t.Errorf("check --staged output should omit RULE / DECISION EDITS when no rules changed:\n%s", out)
	}
	// JSON mode parses cleanly and contains structured sections.
	stdout.Reset()
	stderr.Reset()
	if code := run(root, []string{"check", "--staged", "--json"}, strings.NewReader(""), &stdout, &stderr); code != 0 {
		t.Fatalf("check --staged --json exited %d, stderr=%q", code, stderr.String())
	}
	var report checkReport
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatalf("json decode: %v\n%s", err, stdout.String())
	}
	if report.Scope != "staged" || len(report.Twins) != 1 || len(report.NorthStars) != 1 || len(report.Judged) != 1 {
		t.Fatalf("unexpected report: %+v", report)
	}

	// A lint violation fails check with exit 1.
	badManifest := strings.Replace(mustRead(t, filepath.Join(root, "primitives/a/primitive.yml")), "docs/a.md", "docs/missing.md", 1)
	if err := os.WriteFile(filepath.Join(root, "primitives/a/primitive.yml"), []byte(badManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(root, []string{"check", "--base", "HEAD"}, strings.NewReader(""), &stdout, &stderr); code != 1 {
		t.Fatalf("broken registry exited %d, want 1\nstdout=%s\nstderr=%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "REGISTRY PROBLEMS") {
		t.Errorf("expected REGISTRY PROBLEMS in stdout:\n%s", stdout.String())
	}
}

func TestCheckUsageAndWriteErrors(t *testing.T) {
	root := initCheckFixture(t)
	for _, bad := range [][]string{
		{"check", "--staged", "--base", "HEAD"},
		{"check", "--unknown"},
		{"check", "--base"},
		{"check", "--base", "--json"},
		{"check", "--range"},
		{"check", "--range", "--output=x"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(root, bad, strings.NewReader(""), &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "usage: primitives check") {
			t.Fatalf("%v exited %d (stderr=%q), want exit 2 with usage", bad, code, stderr.String())
		}
	}
	var stderr bytes.Buffer
	if code := run(root, []string{"check", "--base", "HEAD"}, strings.NewReader(""), errWriter{}, &stderr); code != 2 {
		t.Fatalf("write error exited %d, want 2", code)
	}
}

func runHookCmd(t *testing.T, root, subcmd, input string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if code := run(root, []string{subcmd}, strings.NewReader(input), &stdout, &stderr); code != 0 {
		t.Fatalf("%s exited %d: %s", subcmd, code, stderr.String())
	}
	return stdout.String()
}

func TestAntigravityHookAndStopWireFormat(t *testing.T) {
	root := initCheckFixture(t)
	if err := os.WriteFile(filepath.Join(root, "a/a.go"), []byte("package a\n\nfunc A() int { return 2 }\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// First PreInvocation injects a strict protojson systemMessage step.
	in := `{"conversationId":"conv-1","hookEventName":"PreInvocation","invocationNum":1}`
	out := runHookCmd(t, root, "hook", in)
	var hookRes struct {
		InjectSteps []struct {
			SystemMessage struct {
				SystemMessage string `json:"systemMessage"`
			} `json:"systemMessage"`
		} `json:"injectSteps"`
	}
	if err := json.Unmarshal([]byte(out), &hookRes); err != nil {
		t.Fatalf("invalid JSON %q: %v", out, err)
	}
	if len(hookRes.InjectSteps) != 1 || !strings.Contains(hookRes.InjectSteps[0].SystemMessage.SystemMessage, "Compute the constant.") {
		t.Fatalf("unexpected injectSteps: %+v", hookRes)
	}

	// Second PreInvocation in same conversation returns empty JSON object {}.
	if got := strings.TrimSpace(runHookCmd(t, root, "hook", in)); got != "{}" {
		t.Fatalf("expected {} on repeat PreInvocation, got %q", got)
	}

	// Stop skips on non-NO_TOOL_CALL reasons or while background tasks run (fullyIdle:false).
	for _, skipIn := range []string{
		`{"conversationId":"conv-1","hookEventName":"Stop","continuationActive":false,"terminationReason":"USER_CANCELED"}`,
		`{"conversationId":"conv-1","hookEventName":"Stop","continuationActive":false,"terminationReason":"NO_TOOL_CALL","fullyIdle":false}`,
		`{"conversationId":"conv-1","hookEventName":"Stop","continuationActive":true,"terminationReason":"NO_TOOL_CALL"}`,
	} {
		if got := strings.TrimSpace(runHookCmd(t, root, "stop", skipIn)); got != "{}" {
			t.Fatalf("expected {} for %s, got %q", skipIn, got)
		}
	}

	// Stop on NO_TOOL_CALL emits decision:"continue" with reminders.
	stopOut := runHookCmd(t, root, "stop", `{"conversationId":"conv-1","hookEventName":"Stop","continuationActive":false,"terminationReason":"NO_TOOL_CALL"}`)
	var stopRes struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(stopOut), &stopRes); err != nil {
		t.Fatalf("invalid stop JSON %q: %v", stopOut, err)
	}
	if stopRes.Decision != "continue" || !strings.Contains(stopRes.Reason, "docs/a.md") {
		t.Fatalf("unexpected stop response: %+v", stopRes)
	}
}

func TestCodexHookAndStopWireFormat(t *testing.T) {
	root := initCheckFixture(t)
	if err := os.WriteFile(filepath.Join(root, "a/a.go"), []byte("package a\n\nfunc A() int { return 2 }\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	postIn := `{"hook_event_name":"PostToolUse","session_id":"codex-1","turn_id":"t1","tool_name":"apply_patch","cwd":"."}`
	if code := run(root, []string{"hook"}, strings.NewReader(postIn), &stdout, &stderr); code != 0 {
		t.Fatalf("codex hook exited %d: %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"hookEventName":"PostToolUse"`) || !strings.Contains(stdout.String(), "Compute the constant.") {
		t.Fatalf("unexpected codex hook output: %s", stdout.String())
	}

	stdout.Reset()
	stopIn := `{"hook_event_name":"Stop","session_id":"codex-1","turn_id":"t1","stop_hook_active":false}`
	if code := run(root, []string{"stop"}, strings.NewReader(stopIn), &stdout, &stderr); code != 0 {
		t.Fatalf("codex stop exited %d: %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"decision":"block"`) || !strings.Contains(stdout.String(), "docs/a.md") {
		t.Fatalf("unexpected codex stop output: %s", stdout.String())
	}
}

func TestCheckRangeAndStaleGeneratedFile(t *testing.T) {
	root := initCheckFixture(t)

	// Commit a change to a/a.go, then leave an unrelated dirty edit in b/b.go;
	// --range HEAD~1...HEAD must inspect only the committed change.
	if err := os.WriteFile(filepath.Join(root, "a/a.go"), []byte("package a\n\nfunc A() int { return 3 }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", "a/a.go"},
		{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "change a"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "b/b.go"), []byte("package b\n\nfunc B() int { return 99 }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := run(root, []string{"check", "--range", "HEAD~1...HEAD", "--json"}, strings.NewReader(""), &stdout, &stderr); code != 0 {
		t.Fatalf("check --range exited %d: %s", code, stderr.String())
	}
	var report checkReport
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatalf("json decode: %v", err)
	}
	if len(report.Changed) != 1 || report.Changed[0] != "a/a.go" {
		t.Fatalf("expected only committed a/a.go in --range, got %v", report.Changed)
	}

	// Adding an import ban without running `primitives gen` fails check with exit 1.
	manifestPath := filepath.Join(root, "primitives/a/primitive.yml")
	withBan := mustRead(t, manifestPath) + "imports:\n  - deny: b\n    from: [a]\n    why: Keep a decoupled.\n    instead: Pass an interface.\n"
	if err := os.WriteFile(manifestPath, []byte(withBan), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(root, []string{"check", "--base", "HEAD"}, strings.NewReader(""), &stdout, &stderr); code != 1 {
		t.Fatalf("stale generated file exited %d, want 1\nstdout=%s\nstderr=%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "primitives gen") {
		t.Fatalf("expected stale generated file problem, got:\n%s", stdout.String())
	}
}

func TestCheckAndStopDetectRuleEdits(t *testing.T) {
	root := initCheckFixture(t)
	weakenFixtureRules(t, root)

	// check --base HEAD reports both rule edits in text.
	out := runCheckOK(t, root, "check", "--base", "HEAD")
	for _, want := range []string{
		"RULE / DECISION EDITS",
		"edited invariant a/a-positive (primitives/a/primitive.yml)",
		"edited decision northstar:architecture/keep-a-clean (primitives/northstars/architecture.yml)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("check output missing %q:\n%s", want, out)
		}
	}

	// check --staged detects staged rule edits.
	gitRun(t, root, "add", "primitives/a/primitive.yml", "primitives/northstars/architecture.yml")
	if report := runCheckJSON(t, root, "check", "--staged", "--json"); len(report.RuleEdits) != 2 {
		t.Fatalf("expected 2 staged rule edits, got %+v", report.RuleEdits)
	}

	// stop surfaces the escalation reminder once per session (including 75-char session IDs), then stays quiet on repeat.
	longID := strings.Repeat("s", 75)
	stopIn := `{"hook_event_name":"Stop","session_id":"` + longID + `","stop_hook_active":false}`
	firstStop := runHookCmd(t, root, "stop", stopIn)
	if !strings.Contains(firstStop, "a/a-positive") || !strings.Contains(firstStop, "northstar:architecture/keep-a-clean") || !strings.Contains(firstStop, "escalate") {
		t.Fatalf("first stop missing rule-edit escalation:\n%s", firstStop)
	}
	if secondStop := strings.TrimSpace(runHookCmd(t, root, "stop", stopIn)); secondStop != "" {
		t.Fatalf("second stop should not repeat acknowledged rule-edit reminder, got %q", secondStop)
	}

	// check --range detects committed rule edits across single ref (against working tree), A..B, and diverged A...B.
	gitRun(t, root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "weaken rules")
	// Add an unstaged edit to a-reviewed so single-ref --range HEAD~1 proves it reads the working tree (3 edits), not the index/HEAD (2 edits).
	primPath := filepath.Join(root, "primitives/a/primitive.yml")
	unstaged := strings.Replace(mustRead(t, primPath), "A never hides errors.", "A sometimes hides errors.", 1)
	if err := os.WriteFile(primPath, []byte(unstaged), 0o600); err != nil {
		t.Fatal(err)
	}
	if rr := runCheckJSON(t, root, "check", "--range", "HEAD~1", "--json"); len(rr.RuleEdits) != 3 {
		t.Fatalf("range HEAD~1 expected 3 rule edits (including working tree), got %+v", rr.RuleEdits)
	}
	gitRun(t, root, "checkout", "--", "primitives/a/primitive.yml")
	verifyDivergedRuleRange(t, root)
}

func verifyDivergedRuleRange(t *testing.T, root string) {
	t.Helper()
	// Create a diverged base branch off HEAD~1 that edits only the north star,
	// and a feature branch off HEAD~1 that edits only primitives/a/primitive.yml.
	gitRun(t, root, "checkout", "-q", "-b", "base-div", "HEAD~1")
	nsPath := filepath.Join(root, "primitives/northstars/architecture.yml")
	nsBody := strings.Replace(mustRead(t, nsPath), "Keep A and B in lockstep.", "Base branch wording.", 1)
	if err := os.WriteFile(nsPath, []byte(nsBody), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", "primitives/northstars/architecture.yml")
	gitRun(t, root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "base edit")

	gitRun(t, root, "checkout", "-q", "-b", "feat-div", "HEAD~1")
	primPath := filepath.Join(root, "primitives/a/primitive.yml")
	primBody := strings.Replace(mustRead(t, primPath), "A returns a positive integer.", "Feature branch wording.", 1)
	if err := os.WriteFile(primPath, []byte(primBody), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", "primitives/a/primitive.yml")
	gitRun(t, root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "feat edit")

	// Symmetric range base-div...feat-div compares merge-base..feat-div (1 edit: a/a-positive).
	sym := runCheckJSON(t, root, "check", "--range", "base-div...feat-div", "--json")
	if len(sym.RuleEdits) != 1 || sym.RuleEdits[0].ID != "a-positive" {
		t.Fatalf("base-div...feat-div expected only a-positive, got %+v", sym.RuleEdits)
	}
	// --base base-div on feat-div also diffs from merge-base (no false positives from base-div's northstar edit).
	baseReport := runCheckJSON(t, root, "check", "--base", "base-div", "--json")
	if len(baseReport.RuleEdits) != 1 || baseReport.RuleEdits[0].ID != "a-positive" {
		t.Fatalf("--base base-div expected only a-positive, got %+v", baseReport.RuleEdits)
	}
	// Single-ref --range base-div compares base-div directly to working tree (sees both edits).
	singleDiv := runCheckJSON(t, root, "check", "--range", "base-div", "--json")
	if len(singleDiv.RuleEdits) != 2 {
		t.Fatalf("--range base-div expected 2 rule edits, got %+v", singleDiv.RuleEdits)
	}
	// Two-dot range base-div..feat-div compares tree-to-tree (2 edits: a-positive and keep-a-clean).
	twoDot := runCheckJSON(t, root, "check", "--range", "base-div..feat-div", "--json")
	if len(twoDot.RuleEdits) != 2 {
		t.Fatalf("base-div..feat-div expected 2 rule edits, got %+v", twoDot.RuleEdits)
	}
	verifyOpenEndedAndIOErrors(t, root)
}

func verifyOpenEndedAndIOErrors(t *testing.T, root string) {
	t.Helper()
	// Stage a second edit in the index (not HEAD) so open-ended "base-div..."
	// proves it resolves the omitted right side to HEAD (1 edit), not the index (2 edits).
	primPath := filepath.Join(root, "primitives/a/primitive.yml")
	staged := strings.Replace(mustRead(t, primPath), "A never hides errors.", "Staged weakening.", 1)
	if err := os.WriteFile(primPath, []byte(staged), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", "primitives/a/primitive.yml")
	openSym := runCheckJSON(t, root, "check", "--range", "base-div...", "--json")
	if len(openSym.RuleEdits) != 1 || openSym.RuleEdits[0].ID != "a-positive" {
		t.Fatalf("base-div... expected 1 HEAD edit (not staged index), got %+v", openSym.RuleEdits)
	}
	gitRun(t, root, "reset", "-q", "--hard", "HEAD")

	// Deleting a northstar file reports its decision as removed, whereas a non-ENOENT
	// read error (a directory at that path) does not falsely report removals.
	nsPath := filepath.Join(root, "primitives/northstars/architecture.yml")
	if err := os.Remove(nsPath); err != nil {
		t.Fatal(err)
	}
	before, after := readRuleVersions(root, primitives.CheckOptions{Base: "HEAD"}, "HEAD", "primitives/northstars/architecture.yml")
	if len(before) == 0 || len(after) != 0 {
		t.Fatalf("deleted file readRuleVersions got before=%d after=%d, want non-empty before and empty after", len(before), len(after))
	}
	if err := os.Mkdir(nsPath, 0o700); err != nil {
		t.Fatal(err)
	}
	before, after = readRuleVersions(root, primitives.CheckOptions{Base: "HEAD"}, "HEAD", "primitives/northstars/architecture.yml")
	if len(before) != 0 || len(after) != 0 {
		t.Fatalf("non-ENOENT readRuleVersions got before=%d after=%d, want empty/empty", len(before), len(after))
	}
	if err := os.Remove(nsPath); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "checkout", "--", "primitives/northstars/architecture.yml")
	verifyRenamedRuleFiles(t, root, nsPath)
}

func TestCheckAndStopReportDroppedImportBans(t *testing.T) {
	root := initCheckFixture(t)
	primPath := filepath.Join(root, "primitives/a/primitive.yml")
	bare := mustRead(t, primPath)
	banned := bare + "imports:\n  - deny: b\n    from: [a]\n    why: A stands alone.\n    instead: Pass the value in.\n"
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(primPath, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(banned)
	if code := run(root, []string{"gen"}, strings.NewReader(""), io.Discard, io.Discard); code != 0 {
		t.Fatalf("gen exited %d", code)
	}
	gitRun(t, root, "add", "-A")
	gitRun(t, root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "ban b in a")

	write(bare)
	if code := run(root, []string{"gen"}, strings.NewReader(""), io.Discard, io.Discard); code != 0 {
		t.Fatalf("gen exited %d", code)
	}
	const want = "removed import a/b (primitives/a/primitive.yml)"
	out := runCheckOK(t, root, "check", "--base", "HEAD")
	if head, _, _ := strings.Cut(out, "\n"); !strings.HasPrefix(head, "RULE / DECISION EDITS") || !strings.Contains(out, want) {
		t.Errorf("check does not lead with %q:\n%s", want, out)
	}
	if notice := ruleEditStopNotice(root, "s", "HEAD", []string{"primitives/a/primitive.yml"}); !strings.Contains(notice, want) {
		t.Errorf("stop does not name %q:\n%s", want, notice)
	}
}

func verifyRenamedRuleFiles(t *testing.T, root, nsPath string) {
	t.Helper()
	// Renaming a rule file (--no-renames) still surfaces the old path's removals across --staged, --base, and --range.
	renamedNS := filepath.Join(root, "primitives/northstars/renamed.yml")
	renamedBody := strings.Replace(mustRead(t, nsPath), "northstar: architecture", "northstar: renamed", 1)
	if err := os.WriteFile(renamedNS, []byte(renamedBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(nsPath); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", "-A")
	for _, args := range [][]string{
		{"check", "--staged", "--json"},
		{"check", "--base", "HEAD", "--json"},
	} {
		renamedReport := runCheckJSON(t, root, args...)
		if len(renamedReport.RuleEdits) != 1 || renamedReport.RuleEdits[0].Change != "removed" || renamedReport.RuleEdits[0].ID != "keep-a-clean" {
			t.Fatalf("%v on renamed rule file should report removal of old path's decision, got %+v", args, renamedReport.RuleEdits)
		}
	}
	gitRun(t, root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "rename ns")
	rangeRenamed := runCheckJSON(t, root, "check", "--range", "HEAD~1...HEAD", "--json")
	if len(rangeRenamed.RuleEdits) != 1 || rangeRenamed.RuleEdits[0].Change != "removed" || rangeRenamed.RuleEdits[0].ID != "keep-a-clean" {
		t.Fatalf("--range on renamed rule file should report removal of old path's decision, got %+v", rangeRenamed.RuleEdits)
	}
}

func weakenFixtureRules(t *testing.T, root string) {
	t.Helper()
	primPath := filepath.Join(root, "primitives/a/primitive.yml")
	primBody := strings.Replace(mustRead(t, primPath), "A returns a positive integer.", "A returns any integer.", 1)
	if err := os.WriteFile(primPath, []byte(primBody), 0o600); err != nil {
		t.Fatal(err)
	}
	nsPath := filepath.Join(root, "primitives/northstars/architecture.yml")
	nsBody := strings.Replace(mustRead(t, nsPath), "Keep A and B in lockstep.", "Let A and B drift.", 1)
	if err := os.WriteFile(nsPath, []byte(nsBody), 0o600); err != nil {
		t.Fatal(err)
	}
}

func runCheckOK(t *testing.T, root string, args ...string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if code := run(root, args, strings.NewReader(""), &stdout, &stderr); code != 0 {
		t.Fatalf("%v exited %d: %s", args, code, stderr.String())
	}
	return stdout.String()
}

func runCheckJSON(t *testing.T, root string, args ...string) checkReport {
	t.Helper()
	out := runCheckOK(t, root, args...)
	var report checkReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("json decode (%v): %v\n%s", args, err, out)
	}
	return report
}

func gitRun(t *testing.T, root string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

type errWriter struct{}

func (errWriter) Write([]byte) (int, error) { return 0, os.ErrClosed }

func layeredFixture(t *testing.T) string {
	t.Helper()
	root := initCheckFixture(t)
	const manifest, star = "primitives/a/primitive.yml", "primitives/northstars/architecture.yml"
	putFixture(t, root, manifest, mustRead(t, filepath.Join(root, manifest))+`imports:
  - deny: b
    from: [a]
    why: Keep A standalone.
    instead: Pass values in.
obligations:
  - kind: extra_tests
    command: go test ./a/
    targets: [a/]
  - kind: extra_tests
    targets: [b/]
  - kind: run_gen
    command: go generate ./a/
    verified_by: a.TestA
  - kind: manual_gate
    surface: visual_browser
    instruction: Look at the page.
`)
	putFixture(t, root, star, strings.Replace(mustRead(t, filepath.Join(root, star)), "  - a\n", "  - a\n  - b\n", 1)+`  - id: let-them-drift
    date: 2026-12-01
    status: superseded
    superseded_by: keep-a-clean
    decision: Let A and B drift.
    rejected:
      - option: Lock them.
        why: Too strict at the time.
invariants:
  - id: in-step
    rule: A and B move together.
    judge: Did B move too?
    applies: [b/]
`)
	putFixture(t, root, "primitives/b/primitive.yml", "primitive: b\nsummary: Package B.\ncode: [b/]\n")
	putFixture(t, root, "a/shared.go", "package a\n\nfunc SharedHelper() {}\n")
	putFixture(t, root, "b/shared.go", "package b\n\nfunc SharedHelper() {}\n")
	return root
}

func TestSubcommandsPrintWhatTheRegistryHolds(t *testing.T) {
	root := layeredFixture(t)
	const usage = "usage: primitives "
	for _, tc := range []struct {
		args   string
		code   int
		want   []string
		absent string
	}{
		{"lint", 0, []string{"1 north stars, 2 primitives, 3 invariants (2 judged only), 2 decisions", ": clean\n"}, "finding"},
		{"about zzzunmatched", 0, []string{`No north star or primitive matched "zzzunmatched".`, "\nNorth stars:\n  architecture: Architecture north star.\n"}, "ALREADY BUILT"},
		{"about architecture", 0, []string{"  invariant in-step: A and B move together.\n    judge: Did B move too?\n", "decision keep-a-clean"}, "let-them-drift"},
		{"about package", 0, []string{"ALREADY BUILT (reuse before building)\n  a: Package A. [a/]\n  b: Package B. [b/]\n"}, "NORTH STARS"},
		{"show architecture", 0, []string{"    applies: b/\n", "  decision let-them-drift (superseded by keep-a-clean): Let A and B drift.\n"}, usage},
		{"show a", 0, []string{"  obligation extra_tests: go test ./a/ (a/)\n  obligation extra_tests: b/\n  obligation run_gen: go generate ./a/ (verified by a.TestA)\n  obligation manual_gate [visual_browser]: Look at the page.\n"}, usage},
		{"show", 2, []string{usage + "show <id>"}, "Package A"},
		{"gen extra", 2, []string{usage + "gen [--check]"}, "fixed"},
		{"gen --check", 1, []string{"a/primitives_imports_test.go: missing\nprimitives: generated files are stale; run `gofastr primitives gen`\n"}, "fixed"},
		{"judge --json a/a.go", 0, []string{`"invariant": "a-reviewed"`, `"a/a.go"`}, "in-step"},
		{"judge --json docs/a.md", 0, []string{"[]\n"}, "null"},
		{"check --json --base HEAD", 1, []string{`"id": "keep-a-clean"`, `"owner": "architecture/in-step"`}, "let-them-drift"},
		{"assurance --bogus", 2, []string{usage + "assurance [id] [--json]"}, "invariants"},
		{"assurance a b", 2, []string{usage + "assurance [id] [--json]"}, "invariants"},
		{"compile-rule --primitive nope Some rule", 2, []string{`primitives: unknown primitive "nope"`}, "COMPILED"},
		{"compile-rule --bogus x", 2, []string{usage + "compile-rule"}, "COMPILED"},
		{"compile-rule -- --json stays text", 0, []string{`    rule: "--json stays text"`}, "{"},
		{"plan Fix it", 0, []string{"WORK PLAN [needs_info]", "OPEN QUESTIONS:\n  - [who] Which package, file path, or symbol is this task changing?\n"}, "WHO ("},
		{"plan Rename SharedHelper", 1, []string{"WHO (cross-package sibling symbols):\n  - SharedHelper -> primitives [a, b] (a/shared.go, b/shared.go)\n"}, "OPEN QUESTIONS"},
	} {
		out := commandOutput(t, root, tc.code, strings.Fields(tc.args)...)
		for _, want := range tc.want {
			if !strings.Contains(out, want) {
				t.Errorf("%s: output lacks %q:\n%s", tc.args, want, out)
			}
		}
		if strings.Contains(out, tc.absent) {
			t.Errorf("%s: output holds %q:\n%s", tc.args, tc.absent, out)
		}
	}
}

func TestJSONCommandsReportAFailedWrite(t *testing.T) {
	root := layeredFixture(t)
	for _, args := range []string{"judge --json a/a.go", "plan --json Fix it", "compile-rule --json Some rule", "assurance --json"} {
		var stderr bytes.Buffer
		code := run(root, strings.Fields(args), strings.NewReader(""), errWriter{}, &stderr)
		if code != 2 || !strings.Contains(stderr.String(), "primitives: "+os.ErrClosed.Error()) {
			t.Errorf("%s on a closed stdout exited %d: %q", args, code, stderr.String())
		}
	}
}

func TestStopGovernanceAndDirectiveComments(t *testing.T) {
	root := layeredFixture(t)
	c, _, err := primitives.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	checked := &primitives.Primitive{Invariants: []primitives.Invariant{{EnforcedBy: []primitives.Enforcer{{Kind: primitives.KindCheck}}}}}
	tested := &primitives.Primitive{Invariants: []primitives.Invariant{{EnforcedBy: []primitives.Enforcer{{Kind: primitives.KindTest}}}}}
	for _, tc := range []struct {
		name string
		p    *primitives.Primitive
		file string
		want bool
	}{
		{"no rules", &primitives.Primitive{}, "a/a.go", false},
		{"a static check over a data file", checked, "docs/a.md", true},
		{"a test over a data file", tested, "docs/a.md", false},
		{"a test over a source file", tested, "a/a.go", true},
	} {
		if got := primitiveGovernedForStop(c, tc.p, tc.file); got != tc.want {
			t.Errorf("%s: governed = %v, want %v", tc.name, got, tc.want)
		}
	}
	putFixture(t, root, "a/a.go", "package a\n\n//lint:ignore U1000 kept\nfunc A() int { return 1 }\n")
	if !commentOnly(root, "HEAD", "a/a.go", "") || commentOnly(root, "HEAD", "a/a.go", "", "//lint:") {
		t.Error("a //lint: comment changes the code only for a project that names the prefix")
	}
}

func TestRunCLIFindsTheProjectAndPinsTheStagedIndex(t *testing.T) {
	root := initCheckFixture(t)
	index := filepath.Join(root, ".git", "index")
	t.Chdir(filepath.Join(root, "a"))
	t.Setenv("GIT_INDEX_FILE", index)
	t.Setenv("GIT_NO_REPLACE_OBJECTS", "")
	sink, err := os.Create(filepath.Join(t.TempDir(), "output"))
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	stdout, stderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = sink, sink
	defer func() { os.Stdout, os.Stderr = stdout, stderr }()
	for _, tc := range []struct {
		args   string
		code   int
		pinned bool
		want   string
	}{
		{"check --staged --bogus", 2, false, "usage: primitives check"},
		{"for a.go", 0, false, "a: Package A."},
		{"check --staged", 0, true, ""},
		{"show nope", 2, true, "usage: primitives show <id>"},
	} {
		if err := sink.Truncate(0); err != nil {
			t.Fatal(err)
		}
		code := runCLI(strings.Fields(tc.args))
		out := mustRead(t, sink.Name())
		pinned := os.Getenv("GIT_INDEX_FILE") != index && os.Getenv("GIT_NO_REPLACE_OBJECTS") == "1"
		if code != tc.code || pinned != tc.pinned || !strings.Contains(out, tc.want) {
			t.Errorf("%s exited %d with the index pinned = %v:\n%s", tc.args, code, pinned, out)
		}
	}
	if _, err := os.Stat(os.Getenv("GIT_INDEX_FILE")); !os.IsNotExist(err) {
		t.Errorf("the pinned index outlived its command: %v", err)
	}
	t.Chdir(t.TempDir())
	if code := runCLI([]string{"list"}); code != 2 || !strings.Contains(mustRead(t, sink.Name()), "primitives: no primitives/ directory") {
		t.Errorf("list outside a project exited %d", code)
	}
}

func TestOMPExtensionGuards(t *testing.T) {
	bunBin, err := exec.LookPath("bun")
	if err != nil {
		t.Skip("bun not installed")
	}
	extPath, err := filepath.Abs(filepath.Join("..", "..", ".omp", "extensions", "primitives.ts"))
	if err != nil {
		t.Fatal(err)
	}
	root := initCheckFixture(t)
	if err := os.WriteFile(filepath.Join(root, "a/a.go"), []byte("package a\n\nfunc A() int { return 2 }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Provide a fake `go` on PATH that echoes predictable Claude-format hook/stop JSON
	// so we exercise the TypeScript extension guards without waiting for `go run`.
	binDir := t.TempDir()
	writeFakeGoForOMP(t, binDir)
	js := `
import { mkdirSync, writeFileSync } from "node:fs";
import ext from ` + "`" + filepath.ToSlash(extPath) + "`" + `;
const handlers = new Map();
ext({ on(ev, fn) { handlers.set(ev, fn); } });
const ctx = { cwd: ` + "`" + filepath.ToSlash(root) + "`" + `, sessionManager: { getSessionId: () => "omp-1" } };
const r1 = await handlers.get("tool_result")({ toolName: "read" }, ctx);
if (r1 !== undefined) throw new Error("read tool should be skipped");
const r2 = await handlers.get("tool_result")({ toolName: "edit" }, ctx);
if (r2?.additionalContext !== "twin-notice") throw new Error("edit should return additionalContext: " + JSON.stringify(r2));
const c1 = await handlers.get("tool_call")({ toolName: "read", input: {} }, ctx);
if (c1 !== undefined) throw new Error("read tool should not reach the merge check");
const c2 = await handlers.get("tool_call")({ toolName: "bash", input: { command: "gh pr merge 1" } }, ctx);
if (c2?.block !== true) throw new Error("a merge check that cannot run should refuse: " + JSON.stringify(c2));
mkdirSync(ctx.cwd + "/scripts", { recursive: true });
writeFileSync(ctx.cwd + "/scripts/merge-gate.sh", "#!/bin/sh\nexit 0\n", { mode: 0o755 });
const c3 = await handlers.get("tool_call")({ toolName: "bash", input: { command: "gh pr merge 1" } }, ctx);
if (c3 !== undefined) throw new Error("an allowed merge should run: " + JSON.stringify(c3));
writeFileSync(ctx.cwd + "/scripts/merge-gate.sh", "echo '{\"hookSpecificOutput\":{\"additionalContext\":\"read review\"}}'\n");
const c4 = await handlers.get("tool_call")({ toolName: "bash", input: { command: "gh pr merge 1" } }, ctx);
if (c4?.block || c4?.additionalContext !== "read review") throw new Error("merge advice missing: " + JSON.stringify(c4));
const s1 = await handlers.get("session_stop")({ session_id: "omp-1", stop_hook_active: true }, ctx);
if (s1 !== undefined) throw new Error("stop_hook_active should skip");
const s2 = await handlers.get("session_stop")({ session_id: "omp-1", stop_hook_active: false }, ctx);
if (s2?.decision !== "block" || s2?.reason !== "stop-reason") throw new Error("session_stop should return block: " + JSON.stringify(s2));
writeFileSync(ctx.cwd + "/quiet-stop", "");
const s3 = await handlers.get("session_stop")({ session_id: "omp-1", stop_hook_active: false }, ctx);
if (s3 !== undefined) throw new Error("a review reminder that cannot run should say nothing: " + JSON.stringify(s3));
writeFileSync(ctx.cwd + "/scripts/review-nudge.sh", "#!/bin/sh\ngrep -q '\"cwd\"' && printf '{\"decision\":\"block\",\"reason\":\"hand-it-over\"}\\n'\n", { mode: 0o755 });
const s4 = await handlers.get("session_stop")({ session_id: "omp-1", stop_hook_active: false }, ctx);
if (s4?.decision !== "block" || s4?.reason !== "hand-it-over") throw new Error("session_stop should pass the review reminder on: " + JSON.stringify(s4));
`
	cmd := exec.Command(bunBin, "-e", js)
	cmd.Env = prependPathEnv(os.Environ(), binDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("bun extension test failed: %v\n%s", err, out)
	}
}

func writeFakeGoForOMP(t *testing.T, binDir string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		src := filepath.Join(t.TempDir(), "main.go")
		body := `package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) <= 3 {
		return
	}
	switch os.Args[3] {
	case "hook":
		fmt.Println(` + "`" + `{"hookSpecificOutput":{"hookEventName":"PostToolUse","additionalContext":"twin-notice"}}` + "`" + `)
	case "stop":
		if _, err := os.Stat("quiet-stop"); err == nil {
			return
		}
		fmt.Println(` + "`" + `{"decision":"block","reason":"stop-reason"}` + "`" + `)
	}
}
`
		if err := os.WriteFile(src, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("go", "build", "-o", filepath.Join(binDir, "go.exe"), src).CombinedOutput(); err != nil {
			t.Fatalf("build fake go.exe: %v\n%s", err, out)
		}
		return
	}
	fakeGo := filepath.Join(binDir, "go")
	script := `#!/bin/sh
case "$3" in
  hook) printf '{"hookSpecificOutput":{"hookEventName":"PostToolUse","additionalContext":"twin-notice"}}\n' ;;
  stop) [ -f quiet-stop ] || printf '{"decision":"block","reason":"stop-reason"}\n' ;;
esac
`
	if err := os.WriteFile(fakeGo, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
}

func prependPathEnv(base []string, dir string) []string {
	if runtime.GOOS != "windows" {
		return append(base, "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	env := make([]string, 0, len(base)+1)
	for _, kv := range base {
		name, _, _ := strings.Cut(kv, "=")
		if !strings.EqualFold(name, "PATH") {
			env = append(env, kv)
		}
	}
	return append(env, "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestCodeRemovalExcludedFromEscalationAndStopNotice(t *testing.T) {
	var buf bytes.Buffer
	writeCheckRuleEdits(&buf, []primitives.RuleEdit{
		{File: "primitives/demo/primitive.yml", Owner: "demo", Kind: "code", ID: "demo/old.go", Change: "removed"},
	})
	got := buf.String()
	if strings.Contains(got, "RULE / DECISION EDITS") {
		t.Fatalf("code removal should not appear under RULE / DECISION EDITS:\n%s", got)
	}
	if !strings.Contains(got, "REMOVED CODE REFERENCES") || !strings.Contains(got, "demo/old.go") {
		t.Fatalf("expected code removal under REMOVED CODE REFERENCES:\n%s", got)
	}

	root := initCheckFixture(t)
	primPath := filepath.Join(root, "primitives", "demo", "primitive.yml")
	if err := os.MkdirAll(filepath.Dir(primPath), 0o755); err != nil {
		t.Fatal(err)
	}
	before := "primitive: demo\nsummary: Demo.\ncode:\n  - demo/a.go\n  - demo/b.go\n"
	if err := os.WriteFile(primPath, []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", ".")
	gitRun(t, root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "add demo")
	after := "primitive: demo\nsummary: Demo.\ncode:\n  - demo/a.go\n"
	if err := os.WriteFile(primPath, []byte(after), 0o644); err != nil {
		t.Fatal(err)
	}
	if notice := ruleEditStopNotice(root, "sess-code-only", "HEAD", []string{"primitives/demo/primitive.yml"}); notice != "" {
		t.Fatalf("code-only removal should not trigger stop escalation notice, got:\n%s", notice)
	}
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
