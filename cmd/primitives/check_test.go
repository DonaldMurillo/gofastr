package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func initCheckFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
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
		{"check", "--range"},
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

type errWriter struct{}

func (errWriter) Write([]byte) (int, error) { return 0, os.ErrClosed }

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
	fakeGo := filepath.Join(binDir, "go")
	script := `#!/bin/sh
case "$3" in
  hook) printf '{"hookSpecificOutput":{"hookEventName":"PostToolUse","additionalContext":"twin-notice"}}\n' ;;
  stop) printf '{"decision":"block","reason":"stop-reason"}\n' ;;
esac
`
	if err := os.WriteFile(fakeGo, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	js := `
import ext from ` + "`" + filepath.ToSlash(extPath) + "`" + `;
const handlers = new Map();
ext({ on(ev, fn) { handlers.set(ev, fn); } });
const ctx = { cwd: ` + "`" + filepath.ToSlash(root) + "`" + `, sessionManager: { getSessionId: () => "omp-1" } };
const r1 = await handlers.get("tool_result")({ toolName: "read" }, ctx);
if (r1 !== undefined) throw new Error("read tool should be skipped");
const r2 = await handlers.get("tool_result")({ toolName: "edit" }, ctx);
if (r2?.additionalContext !== "twin-notice") throw new Error("edit should return additionalContext: " + JSON.stringify(r2));
const s1 = await handlers.get("session_stop")({ session_id: "omp-1", stop_hook_active: true }, ctx);
if (s1 !== undefined) throw new Error("stop_hook_active should skip");
const s2 = await handlers.get("session_stop")({ session_id: "omp-1", stop_hook_active: false }, ctx);
if (s2?.decision !== "block" || s2?.reason !== "stop-reason") throw new Error("session_stop should return block: " + JSON.stringify(s2));
`
	cmd := exec.Command(bunBin, "-e", js)
	cmd.Env = append(os.Environ(), "PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("bun extension test failed: %v\n%s", err, out)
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
