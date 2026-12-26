package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/primitives"
)

func initIntentGraphFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"AGENTS.md": "1. See `a/no-open`.\n",
		"go.mod":    "module example.test/m\n\ngo 1.24\n",
		"pkg/a/a.go": `package a
func A() int { return 1 }
func helper() int { return 2 }
`,
		"pkg/a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\n",
		"pkg/b/b.go":      "package b\n\nfunc B() int { return 1 }\n",
		"pkg/b/b_test.go": "package b\n\nimport \"testing\"\n\nfunc TestB(t *testing.T) {}\n",
		"docs/a.md":       "# A\n",
		"primitives/northstars/arch.yml": `northstar: arch
summary: Architecture north star.
when:
  - changing pkg/a or pkg/b
covers: [a, b]
decisions:
  - id: keep-a-clean
    date: 2026-12-20
    status: accepted
    decision: Keep A independent of B.
    rejected:
      - option: Import B directly.
        why: Creates a cycle.
`,
		"primitives/a/primitive.yml": `primitive: a
summary: Package A.
code:
  - pkg/a/
docs:
  - docs/a.md
imports:
  - deny: pkg/b
    from: [pkg/a]
    why: A stays independent of B.
    instead: Use an interface.
obligations:
  - kind: extra_tests
    targets: [pkg/b]
    why: B verifies A's contract.
  - kind: co_change
    when: exported_api_changed
    targets: [docs/a.md]
    why: Exported API updates docs/a.md.
  - kind: manual_gate
    surface: visual_browser
    instruction: Inspect A visually.
invariants:
  - id: no-open
    rule: Package A never calls os.OpenFile.
    enforced_by:
      - check: "forbid_call(os.OpenFile)"
  - id: marker-reviewed
    rule: Sensitive markers are never trusted.
    where: "trustedMarker"
    judge: Does this marker grant authority?
`,
		"primitives/b/primitive.yml": `primitive: b
summary: Package B.
code:
  - pkg/b/
`,
	}
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var out, errBuf bytes.Buffer
	if code := run(root, []string{"gen"}, strings.NewReader(""), &out, &errBuf); code != 0 {
		t.Fatalf("gen fixture exit %d: %s\n%s", code, out.String(), errBuf.String())
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"add", "-A"},
		{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "start"},
	} {
		gitRun(t, root, args...)
	}
	return root
}

func TestPlanAndCompileRuleCLI(t *testing.T) {
	root := initIntentGraphFixture(t)

	var out, errBuf bytes.Buffer
	if code := run(root, []string{"plan"}, strings.NewReader(""), &out, &errBuf); code != 2 {
		t.Fatalf("empty plan exit = %d, want 2", code)
	}

	out.Reset()
	errBuf.Reset()
	if code := run(root, []string{"plan", "--json", "Import pkg/b inside pkg/a/a.go"}, strings.NewReader(""), &out, &errBuf); code != 1 {
		t.Fatalf("blocked plan exit = %d, want 1\nout=%s\nerr=%s", code, out.String(), errBuf.String())
	}
	var plan primitives.WorkPlan
	if err := json.Unmarshal(out.Bytes(), &plan); err != nil {
		t.Fatalf("unmarshal plan: %v\n%s", err, out.String())
	}
	if plan.Status != primitives.StatusBlocked || len(plan.Conflicts) == 0 {
		t.Fatalf("unexpected plan: %+v", plan)
	}

	out.Reset()
	errBuf.Reset()
	if code := run(root, []string{"plan", "Refactor helper in pkg/a/a.go"}, strings.NewReader(""), &out, &errBuf); code != 0 {
		t.Fatalf("settled plan exit = %d, want 0\n%s\n%s", code, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), "WORK PLAN [settled]") || !strings.Contains(out.String(), "HOW (extra tests):\n  - pkg/b") {
		t.Fatalf("unexpected plan output:\n%s", out.String())
	}

	out.Reset()
	errBuf.Reset()
	if code := run(root, []string{"compile-rule", "--json", "--primitive", "a", "A never calls os.OpenFile"}, strings.NewReader(""), &out, &errBuf); code != 0 {
		t.Fatalf("compile-rule exit = %d, want 0\n%s", code, errBuf.String())
	}
	var compiled primitives.CompiledRule
	if err := json.Unmarshal(out.Bytes(), &compiled); err != nil {
		t.Fatalf("unmarshal compiled: %v\n%s", err, out.String())
	}
	if compiled.Status != primitives.StatusSettled || !compiled.VerifiedOnLive {
		t.Fatalf("unexpected compiled rule: %+v", compiled)
	}
}

func TestCheckStagedBlocksCheckDSLAndCoChange(t *testing.T) {
	root := initIntentGraphFixture(t)

	badSrc := "package a\nimport \"os\"\nfunc A() int { _, _ = os.OpenFile(\"x\", 0, 0); return 1 }\nfunc helper() int { return 2 }\n"
	goodSrc := "package a\nfunc A() int { return 1 }\nfunc helper() int { return 2 }\n"
	if err := os.WriteFile(filepath.Join(root, "pkg/a/a.go"), []byte(badSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", "pkg/a/a.go")
	if err := os.WriteFile(filepath.Join(root, "pkg/a/a.go"), []byte(goodSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	if code := run(root, []string{"check", "--staged"}, strings.NewReader(""), &out, &errBuf); code != 1 {
		t.Fatalf("check --staged exit = %d, want 1\nout=%s\nerr=%s", code, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), "forbidden call os.OpenFile") {
		t.Fatalf("check --staged missed staged check violation:\n%s", out.String())
	}

	internalEdit := "package a\nfunc A() int { return 1 }\nfunc helper() int { return 99 }\n"
	if err := os.WriteFile(filepath.Join(root, "pkg/a/a.go"), []byte(internalEdit), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", "pkg/a/a.go")
	out.Reset()
	errBuf.Reset()
	if code := run(root, []string{"check", "--staged"}, strings.NewReader(""), &out, &errBuf); code != 0 {
		t.Fatalf("internal edit exit = %d, want 0\nout=%s\nerr=%s", code, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), "MANUAL GATES") || strings.Contains(out.String(), "marker-reviewed") {
		t.Fatalf("expected manual gate and pruned where-unmatched judge, got:\n%s", out.String())
	}

	apiEdit := "package a\nfunc A(x int) int { return trustedMarker(x) }\nfunc trustedMarker(x int) int { return x }\n"
	if err := os.WriteFile(filepath.Join(root, "pkg/a/a.go"), []byte(apiEdit), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", "pkg/a/a.go")
	out.Reset()
	errBuf.Reset()
	if code := run(root, []string{"check", "--staged"}, strings.NewReader(""), &out, &errBuf); code != 1 {
		t.Fatalf("exported API edit without docs exit = %d, want 1\nout=%s", code, out.String())
	}
	if !strings.Contains(out.String(), "obligation co_change (a, when=exported_api_changed)") {
		t.Fatalf("missing co_change problem:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "Site: pkg/a/a.go:2 (A)") {
		t.Fatalf("missing matched where site:\n%s", out.String())
	}

	if err := os.WriteFile(filepath.Join(root, "docs/a.md"), []byte("# A updated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", "docs/a.md")
	out.Reset()
	errBuf.Reset()
	if code := run(root, []string{"check", "--staged"}, strings.NewReader(""), &out, &errBuf); code != 0 {
		t.Fatalf("co_change satisfied exit = %d, want 0\nout=%s", code, out.String())
	}
}

func TestStopRunsExtraTestsAndJudgePrintsWhereSites(t *testing.T) {
	root := initIntentGraphFixture(t)
	if err := os.Remove(filepath.Join(root, "pkg/a/primitives_imports_test.go")); err != nil {
		t.Fatal(err)
	}
	primBytes, err := os.ReadFile(filepath.Join(root, "primitives/a/primitive.yml"))
	if err != nil {
		t.Fatal(err)
	}
	noImports := strings.Replace(string(primBytes), "imports:\n  - deny: pkg/b\n    from: [pkg/a]\n    why: A stays independent of B.\n    instead: Use an interface.\n", "", 1)
	if err := os.WriteFile(filepath.Join(root, "primitives/a/primitive.yml"), []byte(noImports), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", "-A")
	gitRun(t, root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "drop imports for vet")

	if err := os.WriteFile(filepath.Join(root, "pkg/b/b_test.go"), []byte("package b\nimport \"testing\"\nfunc TestB(t *testing.T) { t.Fatal(\"boom\") }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "pkg/a/a.go"), []byte("package a\nfunc A() int { return trustedMarker() }\nfunc trustedMarker() int { return 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	if code := run(root, []string{"judge", "pkg/a/a.go", "pkg/b/b.go"}, strings.NewReader(""), &out, &errBuf); code != 0 {
		t.Fatalf("judge exit = %d: %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "site: pkg/a/a.go:2 (A)") || strings.Contains(out.String(), "pkg/b/b.go") {
		t.Fatalf("unexpected judge where output:\n%s", out.String())
	}

	out.Reset()
	errBuf.Reset()
	stopIn := `{"cwd":` + jsonString(root) + `,"transcript_path":""}`
	if code := run(root, []string{"stop"}, strings.NewReader(stopIn), &out, &errBuf); code != 0 {
		t.Fatalf("stop exit = %d: %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"decision":"block"`) || !strings.Contains(out.String(), "boom") {
		t.Fatalf("stop should run extra_tests package pkg/b and block on TestB failure, got:\n%s", out.String())
	}
}

func TestStopManualGateNoticeOnceAndPlanDecisions(t *testing.T) {
	root := initIntentGraphFixture(t)
	primBytes, err := os.ReadFile(filepath.Join(root, "primitives/a/primitive.yml"))
	if err != nil {
		t.Fatal(err)
	}
	withDec := string(primBytes) + `decisions:
  - id: keep-helper-local
    date: 2026-12-20
    status: accepted
    decision: Keep helper local inside package A.
    rejected:
      - option: Reuse helper across packages with global state.
        why: Global state breaks parallel tests.
`
	if err := os.WriteFile(filepath.Join(root, "primitives/a/primitive.yml"), []byte(withDec), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", "primitives/a/primitive.yml")
	gitRun(t, root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "add decision")

	var out, errBuf bytes.Buffer
	if code := run(root, []string{"plan", "Reuse helper across packages with global state in pkg/a/a.go"}, strings.NewReader(""), &out, &errBuf); code != 0 {
		t.Fatalf("guarded plan exit = %d: %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "WORK PLAN [guarded]") || !strings.Contains(out.String(), "WHAT (matched decisions):") || !strings.Contains(out.String(), "rejected_decision") {
		t.Fatalf("expected matched decision and rejected_decision guard in plan:\n%s", out.String())
	}

	if err := os.Remove(filepath.Join(root, "pkg/a/primitives_imports_test.go")); err != nil {
		t.Fatal(err)
	}
	noImports := strings.Replace(withDec, "imports:\n  - deny: pkg/b\n    from: [pkg/a]\n    why: A stays independent of B.\n    instead: Use an interface.\n", "", 1)
	if err := os.WriteFile(filepath.Join(root, "primitives/a/primitive.yml"), []byte(noImports), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", "-A")
	gitRun(t, root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "drop imports for vet")

	if err := os.WriteFile(filepath.Join(root, "pkg/a/a.go"), []byte("package a\nfunc A() int { return 1 }\nfunc helper() int { return 3 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stopIn := `{"cwd":` + jsonString(root) + `,"session_id":"session-one"}`
	out.Reset()
	errBuf.Reset()
	if code := run(root, []string{"stop"}, strings.NewReader(stopIn), &out, &errBuf); code != 0 {
		t.Fatalf("first stop exit = %d: %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "Manual verification gates") || !strings.Contains(out.String(), "Inspect A visually.") {
		t.Fatalf("first stop missed manual_gate reminder:\n%s", out.String())
	}

	out.Reset()
	errBuf.Reset()
	if code := run(root, []string{"stop"}, strings.NewReader(stopIn), &out, &errBuf); code != 0 {
		t.Fatalf("second stop exit = %d: %s", code, errBuf.String())
	}
	if strings.Contains(out.String(), "Manual verification gates") {
		t.Fatalf("second stop repeated manual_gate reminder in same session:\n%s", out.String())
	}
}

func writeFixtureTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func initGitRepoWithCommit(t *testing.T, root, msg string) {
	t.Helper()
	gitRun(t, root, "init", "-q")
	gitRun(t, root, "add", "-A")
	gitRun(t, root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", msg)
}

func TestPolyglotNonGoCLIStopAndCheck(t *testing.T) {
	root := t.TempDir()
	writeFixtureTree(t, root, map[string]string{
		"AGENTS.md": "1. Never inject raw HTML. `ui/no-raw-html`.\n",
		"primitives.yml": `strict: true
concepts:
  - effect: raw_html
    surface: ui
    match: '(?i)\bdangerouslySetInnerHTML\b'
    rule: ui/no-raw-html
    severity: block
    instead: "Render escaped JSX text."
    primitives: [ui]
`,
		"docs/ui.md": "# UI\n",
		"src/card.ts": `export function renderCard(title: string): string {
  // dangerouslySetInnerHTML in comment is allowed
  return title;
}
`,
		"primitives/northstars/web.yml": `northstar: web
summary: Web UI safety.
when: [editing UI]
covers: [ui]
decisions:
  - id: escaped-text
    date: 2026-12-20
    status: accepted
    decision: Escape all UI text.
    rejected:
      - option: Raw HTML injection.
        why: Creates XSS risks.
`,
		"primitives/ui/primitive.yml": `primitive: ui
summary: Card UI component.
code: [src/]
docs: [docs/ui.md]
obligations:
  - kind: co_change
    when: exported_api_changed
    targets: [docs/ui.md]
    why: Keep UI docs aligned with exported TS signatures.
  - kind: manual_gate
    surface: visual_browser
    instruction: Check card layout in browser.
invariants:
  - id: no-raw-html
    rule: Never use dangerouslySetInnerHTML.
    enforced_by:
      - check: 'forbid_pattern("dangerouslySetInnerHTML") in src/'
`,
	})
	initGitRepoWithCommit(t, root, "start")

	assertPolyglotPlanAndCheck(t, root)
	assertPolyglotStopAndHooks(t, root)
}

func assertPolyglotPlanAndCheck(t *testing.T, root string) {
	t.Helper()
	var out, errBuf bytes.Buffer
	if code := run(root, []string{"plan", "Use dangerouslySetInnerHTML in renderCard"}, strings.NewReader(""), &out, &errBuf); code != 1 {
		t.Fatalf("polyglot blocked plan exit = %d, want 1\nout=%s\nerr=%s", code, out.String(), errBuf.String())
	}
	if err := os.WriteFile(filepath.Join(root, "src/card.ts"), []byte("export function renderCard(title: string, dense: boolean): string {\n  return dense ? title : title.trim();\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", "src/card.ts")
	out.Reset()
	errBuf.Reset()
	if code := run(root, []string{"check", "--staged"}, strings.NewReader(""), &out, &errBuf); code != 1 {
		t.Fatalf("polyglot co_change violation exit = %d, want 1\nout=%s\nerr=%s", code, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), "obligation co_change (ui, when=exported_api_changed)") {
		t.Fatalf("missing polyglot co_change problem:\n%s", out.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := run(root, []string{"plan", "--", "Fix", "--flag", "in", "renderCard"}, strings.NewReader(""), &out, &errBuf); code != 0 || !strings.Contains(out.String(), "WORK PLAN [settled]") {
		t.Fatalf("plan with -- separator failed (code=%d):\n%s\n%s", code, out.String(), errBuf.String())
	}
}

func assertPolyglotStopAndHooks(t *testing.T, root string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, "docs/ui.md"), []byte("# UI updated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", "docs/ui.md")
	stopIn := `{"cwd":` + jsonString(root) + `,"session_id":"poly-session"}`
	var out, errBuf bytes.Buffer
	if code := run(root, []string{"stop"}, strings.NewReader(stopIn), &out, &errBuf); code != 0 {
		t.Fatalf("polyglot stop exit = %d, want 0\nout=%s\nerr=%s", code, out.String(), errBuf.String())
	}
	if strings.Contains(out.String(), `"decision":"block"`) && !strings.Contains(out.String(), "Manual verification gates") {
		t.Fatalf("polyglot stop should not fail on missing go.mod; got:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "Check card layout in browser.") {
		t.Fatalf("polyglot stop missed manual_gate reminder:\n%s", out.String())
	}
	if err := primitives.InstallHook(root); err != nil {
		t.Fatalf("InstallHook on non-Go primitives.yml repo failed: %v", err)
	}
	if err := primitives.InstallHook(root); err != nil {
		t.Fatalf("idempotent InstallHook on non-Go repo failed: %v", err)
	}
	hookData, err := os.ReadFile(filepath.Join(root, ".git/hooks/pre-commit"))
	if err != nil || !strings.Contains(string(hookData), "exec primitives check --staged") {
		t.Fatalf("unexpected non-Go pre-commit hook: err=%v data=%q", err, string(hookData))
	}
	assertPolyglotCommandRootAndDocs(t, root)
}

func assertPolyglotCommandRootAndDocs(t *testing.T, root string) {
	t.Helper()
	t.Chdir(filepath.Join(root, "src"))
	gotRoot, tree, err := primitives.CommandRoot([]string{"check", "--staged"})
	if err != nil || tree == "" {
		t.Fatalf("CommandRoot(check --staged) on non-Go primitives.yml repo failed: root=%q tree=%q err=%v", gotRoot, tree, err)
	}
	c, findings, err := primitives.Load(root)
	if err != nil || len(findings) != 0 {
		t.Fatalf("Load polyglot repo: err=%v findings=%v", err, findings)
	}
	defer c.Close()
	if notices := docsNotices(c, []string{"src/card.ts"}, nil); len(notices) == 0 || !strings.Contains(notices[0].text, "docs/ui.md") {
		t.Fatalf("expected docsNotice for changed TS source file, got %+v", notices)
	}
	if notices := docsNotices(c, []string{"src/card.test.ts"}, nil); len(notices) != 0 {
		t.Fatalf("TS test file should not emit docsNotice, got %+v", notices)
	}
}

func TestCLIAndGitAdversarialRound3(t *testing.T) {
	root := t.TempDir()
	writeFixtureTree(t, root, map[string]string{
		"primitives.yml":    "strict: true\n",
		"AGENTS.md":         "1. Never inject raw HTML. `ui/no-raw-html`.\n",
		"docs/ui.md":        "# UI\n",
		"src/ui/card.ts":    "export function renderCard(title: string): string {\n  return title;\n}\n",
		"src/ui/my card.ts": "export function renderSpaceCard(a: string): string {\n  return a;\n}\n",
		"primitives/northstars/frontend.yml": `northstar: frontend
summary: Keep UI safe.
when: [changing UI]
covers: [ui]
decisions:
  - id: escaped-only
    date: 2026-12-20
    status: accepted
    decision: Escape UI text.
    rejected:
      - option: Raw HTML.
        why: XSS.
`,
		"primitives/ui/primitive.yml": `primitive: ui
summary: UI cards.
code: [src/ui/]
docs: [docs/ui.md]
invariants:
  - id: no-raw-html
    rule: Never use dangerouslySetInnerHTML.
    enforced_by:
      - check: 'forbid_pattern("dangerouslySetInnerHTML") in src/ui/'
`,
	})
	gitRun(t, root, "init", "-q")
	gitRun(t, root, "add", "-A")

	var out, errBuf bytes.Buffer
	if code := run(root, []string{"check", "--staged", "--json"}, strings.NewReader(""), &out, &errBuf); code != 0 {
		t.Fatalf("initial unborn-HEAD check --staged exit = %d\nout=%s\nerr=%s", code, out.String(), errBuf.String())
	}
	gitRun(t, root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "init")

	assertNonGoStopAndShowRound3(t, root)
	assertCLIFlagsAndGitEdgeCasesRound3(t, root)
}

func assertNonGoStopAndShowRound3(t *testing.T, root string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, "src/ui/card.ts"), []byte("export const x = dangerouslySetInnerHTML;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	stopIn := `{"cwd":` + jsonString(root) + `,"session_id":"r3-non-go-stop"}`
	if code := run(root, []string{"stop"}, strings.NewReader(stopIn), &out, &errBuf); code != 0 {
		t.Fatalf("stop exit = %d: %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"decision":"block"`) || !strings.Contains(out.String(), "forbid_pattern") {
		t.Fatalf("non-Go stop missed forbid_pattern without obligations/on_change:\n%s", out.String())
	}
	writeFixtureTree(t, root, map[string]string{
		"src/ui/card.ts": "export function renderCard(title: string): string {\n  return title;\n}\n",
		"primitives/ui/primitive.yml": `primitive: ui
summary: UI cards.
code: [src/ui/]
docs: [docs/ui.md]
obligations:
  - kind: extra_tests
    command: "npm test -- src/ui"
    why: Run UI tests.
  - kind: co_change
    when: exported_api_changed
    targets: [docs/ui.md]
    why: Keep UI docs in sync.
invariants:
  - id: no-raw-html
    rule: Never use dangerouslySetInnerHTML.
    enforced_by:
      - check: 'forbid_pattern("dangerouslySetInnerHTML") in src/ui/'
`,
	})
	gitRun(t, root, "add", "-A")
	gitRun(t, root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "oblig")
	out.Reset()
	errBuf.Reset()
	if code := run(root, []string{"show", "ui"}, strings.NewReader(""), &out, &errBuf); code != 0 || !strings.Contains(out.String(), "npm test -- src/ui") {
		t.Fatalf("show ui missed extra_tests command (code=%d):\n%s\n%s", code, out.String(), errBuf.String())
	}
}

func assertCLIFlagsAndGitEdgeCasesRound3(t *testing.T, root string) {
	t.Helper()
	var out, errBuf bytes.Buffer
	for _, badArgs := range [][]string{
		{"plan", "   "},
		{"plan", "--"},
		{"plan", "--json", "--json", "inspect ui"},
		{"compile-rule", "   "},
		{"compile-rule", "--json", "--json", "Never use eval"},
		{"compile-rule", "--primitive", "--json", "Never use eval"},
		{"compile-rule", "--primitive=", "Never use eval"},
		{"compile-rule", "--primitive", "ui", "--primitive", "ui", "Never use eval"},
		{"check", "--json", "--json"},
		{"check", "--base="},
	} {
		out.Reset()
		errBuf.Reset()
		if code := run(root, badArgs, strings.NewReader(""), &out, &errBuf); code != 2 || strings.Contains(errBuf.String(), `unknown primitive "--json"`) {
			t.Fatalf("args %v -> code=%d stderr=%q, want usage exit 2", badArgs, code, errBuf.String())
		}
	}
	out.Reset()
	errBuf.Reset()
	if code := run(root, []string{"check", "--base=HEAD"}, strings.NewReader(""), &out, &errBuf); code != 0 {
		t.Fatalf("check --base=HEAD failed (code=%d): %s\n%s", code, out.String(), errBuf.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := run(root, []string{"compile-rule", "--primitive=ui", "Never use eval in src/ui/"}, strings.NewReader(""), &out, &errBuf); code != 0 {
		t.Fatalf("compile-rule --primitive=ui failed (code=%d): %s", code, errBuf.String())
	}
	if err := os.WriteFile(filepath.Join(root, "src/ui/my card.ts"), []byte("export function renderSpaceCard(a: string, b: number): string {\n  return a;\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", "src/ui/my card.ts")
	out.Reset()
	errBuf.Reset()
	if code := run(root, []string{"check", "--staged"}, strings.NewReader(""), &out, &errBuf); code != 1 || !strings.Contains(out.String(), "obligation co_change") {
		t.Fatalf("check --staged missed co_change on space filename (code=%d):\n%s", code, out.String())
	}
	gitRun(t, root, "reset", "--hard", "HEAD")
	if err := os.WriteFile(filepath.Join(root, "src/ui/icon.png"), []byte{0x89, 0x50, 0x4e, 0x47, 0x00, 0xff}, 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", "src/ui/icon.png")
	out.Reset()
	errBuf.Reset()
	if code := run(root, []string{"check", "--staged"}, strings.NewReader(""), &out, &errBuf); code != 0 {
		t.Fatalf("binary file in owned dir broke check --staged (code=%d):\n%s\n%s", code, out.String(), errBuf.String())
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
