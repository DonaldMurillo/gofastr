package auditcmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/internal/codeaudit"
)

func TestAuditCodeHelpFlagsAndAdvisoryExitBehavior(t *testing.T) {
	origExit := cli.OsExit
	defer func() { cli.OsExit = origExit }()

	runExit := func(args []string) (code int) {
		cli.OsExit = func(c int) {
			code = c
			panic("osExit")
		}
		defer func() {
			if r := recover(); r != nil && r != "osExit" {
				panic(r)
			}
		}()
		runAuditCode(args)
		return code
	}

	if got := runExit([]string{"--help"}); got != 0 {
		t.Fatalf("audit code --help exited %d, want 0", got)
	}
	if got := runExit([]string{"recipes", "--help"}); got != 0 {
		t.Fatalf("audit code recipes --help exited %d, want 0", got)
	}
	if got := runExit([]string{"--bogus"}); got != 2 {
		t.Fatalf("audit code --bogus exited %d, want 2", got)
	}
	if got := runExit([]string{"--promote"}); got != 2 {
		t.Fatalf("audit code --promote without value exited %d, want 2", got)
	}

	// Build a minimal app with an advisory recipe nudge (GOFASTR2007).
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/cliapp\n\ngo 1.26\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "main.go"), []byte(`package main
import (
	"fmt"
	"net/http"
)
func h(w http.ResponseWriter, r *http.Request) {
	fmt.Fprint(w, "<!doctype html><html><body>raw</body></html>")
}
`), 0o644)

	// Default audit code exits 0 even with advisory findings.
	if got := runExit([]string{"--dir", dir}); got != 0 {
		t.Fatalf("default audit code on advisory-only app exited %d, want 0", got)
	}
	// Promoting GOFASTR2007 makes it a blocking finding, which fails the run.
	if got := runExit([]string{"--dir", dir, "--promote", "GOFASTR2007"}); got != 1 {
		t.Fatalf("promoted GOFASTR2007 exited %d, want 1", got)
	}
	// An analyzer that did not run fails the run, whatever the findings say.
	t.Setenv(contracts.AllowCommandsEnv, "")
	settingsFile := filepath.Join(dir, "gofastr.settings.yml")
	_ = os.WriteFile(settingsFile, []byte("contracts:\n  complexity:\n    command: [\"gocognit\"]\n"), 0o644)
	if got := runExit([]string{"--dir", dir}); got != 1 {
		t.Fatalf("audit code with a refused analyzer exited %d, want 1", got)
	}
	_ = os.Remove(settingsFile)
	// Explicit missing --model fails closed with exit 2 instead of silently falling back.
	missingModel := filepath.Join(dir, "missing.gguf")
	if got := runExit([]string{"--dir", dir, "--model", missingModel}); got != 2 {
		t.Fatalf("audit code with nonexistent explicit --model exited %d, want 2", got)
	}
}

func TestParseCodeArgsSpaceAndEqualsForms(t *testing.T) {
	got := parseCodeArgs([]string{
		"--dir", "/tmp/app",
		"--promote=GOFASTR2007,GOFASTR1111",
		"--demote", "GOFASTR1906",
		"--strict",
		"--no-s1",
		"--json",
	})
	if got.badFlag != "" || got.missingValue != "" {
		t.Fatalf("unexpected parse error: bad=%q missing=%q", got.badFlag, got.missingValue)
	}
	if got.dir != "/tmp/app" || len(got.promote) != 2 || len(got.demote) != 1 || !got.strict || !got.noS1 || !got.jsonOut {
		t.Fatalf("unexpected parsed code args: %+v", got)
	}
}

type hookAuditor struct{}

func (hookAuditor) Name() string { return "hook-model" }

func (hookAuditor) AuditCode(ctx context.Context, _ string) (codeaudit.NeuralCodeResult, error) {
	return codeaudit.NeuralCodeResult{
		RawText: "RECIPE: slot=$FILE0 recipe=testing-hygiene reason=add coverage\nRECIPE: slot=$FILE0 recipe=unknown",
	}, ctx.Err()
}

func TestAuditHookGroupsLocalModel(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"go.mod": "module example.com/hookmodel\n\ngo 1.26\n",
		"handler.go": `package main
import "database/sql"
func list(db *sql.DB, id string) { db.Query("SELECT name FROM users WHERE id=" + id) }
`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	groups := []hookAuditGroup{{root: dir, targets: []string{"handler.go"}}}
	_, notes := auditHookGroups(t.Context(), groups, hookAuditor{})
	output := strings.Join(notes, "\n")
	if !strings.Contains(output, "code.s1.recipe.testing-hygiene") || strings.Contains(output, "code.s1.recipe.unknown") ||
		!strings.Contains(output, "code.s1.raw_sql_interpolation") {
		t.Fatalf("expected verified recipe and deterministic SQL warning: %s", output)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, notes = auditHookGroups(ctx, groups, hookAuditor{})
	output = strings.Join(notes, "\n")
	if strings.Contains(output, "code.s1.recipe.testing-hygiene") || !strings.Contains(output, "code.s1.raw_sql_interpolation") {
		t.Fatalf("expected fallback on cancelled inference: %s", output)
	}
	dlCtx, dlCancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer dlCancel()
	_, notes = auditHookGroups(dlCtx, groups, hookAuditor{})
	if !strings.Contains(strings.Join(notes, "\n"), "[hook timeout]") {
		t.Fatalf("expected visible [hook timeout] notice on deadline exceeded, got:\n%s", strings.Join(notes, "\n"))
	}
}

func TestAuditHookScopesDiscoveryToTargetDirectory(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/scopedhook\n\ngo 1.26\n"), 0o644)
	for _, sub := range []string{"edited", "unrelated", "setup"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const sseHandler = "package %s\nimport (\"fmt\"; \"net/http\")\nfunc Stream(w http.ResponseWriter, r *http.Request) {\n\tw.Header().Set(\"Content-Type\", \"text/event-stream\")\n\tfmt.Fprint(w, \"data: hi\\n\\n\")\n}\n"
	_ = os.WriteFile(filepath.Join(dir, "edited", "handler.go"), []byte(strings.Replace(sseHandler, "%s", "edited", 1)), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "unrelated", "other.go"), []byte(strings.Replace(sseHandler, "%s", "unrelated", 1)), 0o644)
	// Broken syntax in an unrelated package must not slow down or break package-scoped hook auditing.
	_ = os.WriteFile(filepath.Join(dir, "unrelated", "broken.go"), []byte("package unrelated\nfunc {\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "setup", "setup.go"), []byte("package setup\nimport \"github.com/DonaldMurillo/gofastr/battery/auth\"\nfunc NewAuth() *auth.Manager { return auth.New(auth.AuthConfig{}) }\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nimport (\"github.com/DonaldMurillo/gofastr/battery/auth\"; \"github.com/DonaldMurillo/gofastr/framework\"; \"example.com/scopedhook/setup\")\nfunc main() { app := framework.NewApp(); app.Use(auth.SessionMiddleware(setup.NewAuth())) }\n"), 0o644)

	// Assert discovery scope directly on the unfiltered CodeGraph before collectHookNotes filters by target file.
	graph, err := codeaudit.Run(t.Context(), codeaudit.RunConfig{Root: dir, TargetFiles: []string{"edited/handler.go"}})
	if err != nil {
		t.Fatalf("scoped codeaudit.Run error: %v", err)
	}
	if len(graph.Traces) == 0 || !strings.Contains(graph.Traces[0].Reason, "across 1 app file(s)") {
		t.Fatalf("expected scoped discovery of exactly 1 app file, traces=%+v", graph.Traces)
	}
	assertNoFindingInDir(t, graph, "unrelated/")
	assertScopedCrossPackageAuthClean(t, dir)

	groups := []hookAuditGroup{{root: dir, targets: []string{"edited/handler.go"}}}
	_, notes := auditHookGroups(t.Context(), groups, nil)
	output := strings.Join(notes, "\n")
	if !strings.Contains(output, "GOFASTR2012") || !strings.Contains(output, "edited/handler.go") {
		t.Fatalf("expected scoped hook to report GOFASTR2012 in edited/handler.go, got:\n%s", output)
	}
}

func assertNoFindingInDir(t *testing.T, graph *codeaudit.CodeGraph, prefix string) {
	t.Helper()
	for _, f := range append(append([]codeaudit.CodeFinding(nil), graph.VerifyFindings...), graph.AuditFindings...) {
		if strings.HasPrefix(f.File, prefix) {
			t.Fatalf("scoped codeaudit unexpectedly reported finding in %s: %+v", prefix, f)
		}
	}
}

func assertScopedCrossPackageAuthClean(t *testing.T, dir string) {
	t.Helper()
	graph, err := codeaudit.Run(t.Context(), codeaudit.RunConfig{Root: dir, TargetFiles: []string{"setup/setup.go"}})
	if err != nil {
		t.Fatalf("scoped auth codeaudit.Run error: %v", err)
	}
	for _, f := range append(append([]codeaudit.CodeFinding(nil), graph.VerifyFindings...), graph.AuditFindings...) {
		if f.RuleID == contracts.RuleAuthNotWired {
			t.Fatalf("scoped audit falsely emitted cross-package %s: %+v", contracts.RuleAuthNotWired, f)
		}
	}
}

func TestRunAuditCodeHook(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/hookapp\n\ngo 1.26\n"), 0o644)
	badFile := filepath.Join(dir, "handler.go")
	_ = os.WriteFile(badFile, []byte(`package main
import (
	"fmt"
	"net/http"
)
func h(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprint(w, "data: hi\n\n")
}
`), 0o644)

	// Claude/Codex PostToolUse event on edited .go file -> emits additionalContext nudge.
	var out bytes.Buffer
	in := strings.NewReader(`{"hook_event_name":"PostToolUse","tool_input":{"file_path":"` + filepath.ToSlash(badFile) + `"}}`)
	runAuditCodeHook(in, &out, dir)
	if !strings.Contains(out.String(), "GOFASTR2012") || !strings.Contains(out.String(), "realtime-polling") {
		t.Fatalf("expected PostToolUse hook output to include GOFASTR2012 & realtime-polling recipe, got:\n%s", out.String())
	}

	// Non-Go edit -> silent.
	out.Reset()
	runAuditCodeHook(strings.NewReader(`{"hook_event_name":"PostToolUse","tool_input":{"file_path":"README.md"}}`), &out, dir)
	if strings.TrimSpace(out.String()) != "" {
		t.Fatalf("expected empty output for non-Go file edit, got: %q", out.String())
	}

	// Codex apply_patch payload in tool_input.command -> extracts edited .go path and emits nudge.
	out.Reset()
	codexPayload := `{"hook_event_name":"PostToolUse","tool_name":"apply_patch","tool_input":{"command":"*** Begin Patch\n*** Update File: handler.go\n@@\n+x\n*** End Patch"}}`
	runAuditCodeHook(strings.NewReader(codexPayload), &out, dir)
	if !strings.Contains(out.String(), "GOFASTR2012") || !strings.Contains(out.String(), "realtime-polling") {
		t.Fatalf("expected Codex apply_patch hook output to include GOFASTR2012 & realtime-polling recipe, got:\n%s", out.String())
	}

	// Regular Bash command -> silent.
	out.Reset()
	runAuditCodeHook(strings.NewReader(`{"hook_event_name":"PostToolUse","tool_name":"Bash","tool_input":{"command":"go test ./..."}}`), &out, dir)
	if strings.TrimSpace(out.String()) != "" {
		t.Fatalf("expected empty output for Bash command, got: %q", out.String())
	}

	// Codex apply_patch editing only test or non-Go files -> silent.
	out.Reset()
	nonGoPatch := `{"hook_event_name":"PostToolUse","tool_name":"apply_patch","tool_input":{"command":"*** Begin Patch\n*** Update File: handler_test.go\n*** Add File: notes.md\n*** End Patch"}}`
	runAuditCodeHook(strings.NewReader(nonGoPatch), &out, dir)
	if strings.TrimSpace(out.String()) != "" {
		t.Fatalf("expected empty output for test/non-Go apply_patch, got: %q", out.String())
	}
}

func TestRunAuditCodeHookSymlinkAndPayloadCwd(t *testing.T) {
	realDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(realDir, "go.mod"), []byte("module example.com/hookmod\n\ngo 1.26\n"), 0o644)
	handlersDir := filepath.Join(realDir, "handlers")
	subDir := filepath.Join(realDir, "sub", "nested")
	if err := os.MkdirAll(handlersDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sseFile := filepath.Join(handlersDir, "sse.go")
	_ = os.WriteFile(sseFile, []byte(`package handlers
import (
	"fmt"
	"net/http"
)
func Stream(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprint(w, "data: hi\n\n")
}
`), 0o644)

	// 1. Symlinked root vs real edited file path (and symlinked file path vs real root).
	linkDir := filepath.Join(t.TempDir(), "link-app")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	var out bytes.Buffer
	runAuditCodeHook(strings.NewReader(`{"hook_event_name":"PostToolUse","tool_input":{"file_path":"`+filepath.ToSlash(sseFile)+`"}}`), &out, linkDir)
	if !strings.Contains(out.String(), "GOFASTR2012") {
		t.Fatalf("expected GOFASTR2012 across symlinked root, got:\n%s", out.String())
	}

	out.Reset()
	linkFile := filepath.Join(linkDir, "handlers", "sse.go")
	runAuditCodeHook(strings.NewReader(`{"hook_event_name":"PostToolUse","tool_input":{"file_path":"`+filepath.ToSlash(linkFile)+`"}}`), &out, realDir)
	if !strings.Contains(out.String(), "GOFASTR2012") {
		t.Fatalf("expected GOFASTR2012 for symlinked file path, got:\n%s", out.String())
	}

	// 2. Payload cwd inside a subdirectory walks up to go.mod and resolves sibling edits.
	out.Reset()
	unrelatedCwd := t.TempDir()
	payload := `{"hook_event_name":"PostToolUse","cwd":"` + filepath.ToSlash(subDir) + `","tool_input":{"file_path":"../../handlers/sse.go"}}`
	runAuditCodeHook(strings.NewReader(payload), &out, unrelatedCwd)
	if !strings.Contains(out.String(), "GOFASTR2012") {
		t.Fatalf("expected GOFASTR2012 when payload cwd is a subdirectory of go.mod root, got:\n%s", out.String())
	}

	// 3. Payload cwd is a parent workspace directory above a nested Go module.
	wsDir := t.TempDir()
	nestedMod := filepath.Join(wsDir, "apps", "web")
	if err := os.MkdirAll(filepath.Join(nestedMod, "handlers"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(nestedMod, "go.mod"), []byte("module example.com/nestedweb\n\ngo 1.26\n"), 0o644)
	_ = os.WriteFile(filepath.Join(nestedMod, "handlers", "sse.go"), []byte(`package handlers
import (
	"fmt"
	"net/http"
)
func Stream(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprint(w, "data: hi\n\n")
}
`), 0o644)
	out.Reset()
	wsPayload := `{"hook_event_name":"PostToolUse","cwd":"` + filepath.ToSlash(wsDir) + `","tool_input":{"file_path":"apps/web/handlers/sse.go"}}`
	runAuditCodeHook(strings.NewReader(wsPayload), &out, unrelatedCwd)
	if !strings.Contains(out.String(), "GOFASTR2012") || !strings.Contains(out.String(), "handlers/sse.go") {
		t.Fatalf("expected GOFASTR2012 rooted at nested module for workspace cwd, got:\n%s", out.String())
	}

	// 4. When cwd already belongs to a parent Go module, keep parent module context and settings.
	parentDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(parentDir, "go.mod"), []byte("module example.com/parentmod\n\ngo 1.26\n"), 0o644)
	_ = os.WriteFile(filepath.Join(parentDir, "gofastr.settings.yml"), []byte("contracts:\n  rules:\n    GOFASTR2012: off\n"), 0o644)
	fixtureDir := filepath.Join(parentDir, "testdata", "fixture")
	if err := os.MkdirAll(fixtureDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(fixtureDir, "go.mod"), []byte("module example.com/fixture\n\ngo 1.26\n"), 0o644)
	_ = os.WriteFile(filepath.Join(fixtureDir, "sse.go"), []byte(`package fixture
import (
	"fmt"
	"net/http"
)
func Stream(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprint(w, "data: hi\n\n")
}
`), 0o644)
	out.Reset()
	parentPayload := `{"hook_event_name":"PostToolUse","cwd":"` + filepath.ToSlash(parentDir) + `","tool_input":{"file_path":"testdata/fixture/sse.go"}}`
	runAuditCodeHook(strings.NewReader(parentPayload), &out, unrelatedCwd)
	if strings.Contains(out.String(), "GOFASTR2012") {
		t.Fatalf("expected parent module settings to suppress GOFASTR2012 in nested fixture module, got:\n%s", out.String())
	}
}
