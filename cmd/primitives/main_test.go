//gofastr:test-reads **

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/primitives"
)

func TestCommands(t *testing.T) {
	for _, tc := range []struct {
		args []string
		code int
		want string
	}{
		{nil, 0, "security: "},
		{[]string{"list", "--all"}, 0, "crud: "},
		{[]string{"list", "--bogus"}, 2, "usage: primitives list [--all]"},
		{[]string{"list", "--all", "extra"}, 2, "usage: primitives list [--all]"},
		{[]string{"about", "http", "endpoint"}, 0, "NORTH STARS (how we work)"},
		{[]string{"about"}, 2, "usage: primitives about"},
		{[]string{"show", "security"}, 0, "northstar security: "},
		{[]string{"for", "framework/crud/nested_filter.go"}, 0, "crud.relations.nested-filter: "},
		{[]string{"for", "core/a2a/store_memory.go"}, 0, "Probe related inputs against the shared rule"},
		{[]string{"for", "go.mod"}, 0, "no primitive owns this path yet"},
		{[]string{"for"}, 2, "usage: primitives for"},
		{[]string{"show", "crud"}, 0, "child crud.scope: "},
		{[]string{"show", "crud.read-hooks"}, 0, "rejected Match by position: "},
		{[]string{"show", "nope"}, 2, "usage: primitives show"},
		{[]string{"lint"}, 0, "clean"},

		{[]string{"bogus"}, 2, `unknown command "bogus"`},
	} {
		var stdout, stderr bytes.Buffer
		code := run("../..", tc.args, strings.NewReader(""), &stdout, &stderr)
		out := stdout.String() + stderr.String()
		if code != tc.code || !strings.Contains(out, tc.want) {
			t.Errorf("primitives %v: exit %d, want %d and output containing %q, got:\n%s", tc.args, code, tc.code, tc.want, out)
		}
	}
}

func TestForSeparatesPathsWithOneBlankLine(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run("../..", []string{"for", "go.mod", "go.sum"}, strings.NewReader(""), &stdout, &stderr)
	if want := "go.mod: no primitive owns this path yet\n\ngo.sum: no primitive owns this path yet\n"; code != 0 || stdout.String() != want {
		t.Fatalf("for over two paths: exit %d, stdout %q, want %q", code, stdout.String(), want)
	}
}

func TestLintCountsJudgedOnlyInvariants(t *testing.T) {
	twin := func(job, status string) string {
		return "  - job: " + job + "\n    why: Not merged yet.\n" + status + "    sites:\n      - path: a/a.go\n        note: one\n      - path: a/b.go\n        note: two\n"
	}
	root := fixtureRepo(t, map[string]string{
		"gofastr.settings.yml": optOutSettings,
		"go.mod":               "module example.test/m\n",
		"a/a.go":               "package a\n",
		"a/b.go":               "package a\n",
		"a/a_test.go":          "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\n",
		"primitives/x/primitive.yml": "primitive: x\nsummary: Does x.\ncode:\n  - a/\ntwins:\n" +
			twin("Waiting one", "") + twin("Waiting two", "") + twin("Apart", "    status: apart\n    parity:\n      - a.TestA\n") +
			"invariants:\n" +
			"  - id: tested\n    rule: A is tested.\n    enforced_by:\n      - test: a.TestA\n" +
			"  - id: judged\n    rule: A is judged.\n    judge: Is A wrong?\n" +
			"  - id: judged-too\n    rule: A is judged again.\n    judge: Is A still wrong?\n" +
			"decisions:\n  - id: tested\n    date: 2026-12-07\n    status: accepted\n    decision: Test A.\n    upholds: [tested]\n",
	})
	var stdout, stderr bytes.Buffer
	want := "primitives: 1 primitives, 3 invariants (2 judged only), 1 decisions, 2 twins left to merge, 1 kept apart: clean\n"
	if code := run(root, []string{"lint"}, strings.NewReader(""), &stdout, &stderr); code != 0 || stdout.String() != want {
		t.Fatalf("lint: exit %d, stdout %q, want %q\n%s", code, stdout.String(), want, stderr.String())
	}
}

func TestGenCheckIsSilentWhenCurrent(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run("../..", []string{"gen", "--check"}, strings.NewReader(""), &stdout, &stderr); code != 0 || stdout.Len()+stderr.Len() != 0 {
		t.Errorf("gen --check on a current tree: exit %d, output %q %q", code, stdout.String(), stderr.String())
	}
}

func TestHook(t *testing.T) {
	root := t.TempDir()
	for name, body := range map[string]string{
		"go.mod":                     "module example.test/m\n",
		"a/a.go":                     "package a\n",
		"b/b.go":                     "package b\n",
		"c/c.go":                     "package c\n",
		"primitives/x/primitive.yml": "primitive: x\nsummary: Does x.\ncode:\n  - a/\ntwins:\n  - job: Doing x\n    why: Not merged yet.\n    sites:\n      - path: a/a.go\n        note: first\n      - path: b/b.go\n        note: second\n",
	} {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	git("add", "-A")
	git("commit", "-q", "-m", "start")
	c, findings, err := primitives.Load(root)
	if err != nil || len(findings) > 0 {
		t.Fatal(err, findings)
	}
	t.Cleanup(c.Close)
	fire := func(event string) string {
		t.Helper()
		var out bytes.Buffer
		if code := hook(c, strings.NewReader(event), &out); code != 0 {
			t.Fatalf("exit %d", code)
		}
		return out.String()
	}
	const event = `{"hook_event_name":"PostToolUse","session_id":"s1","tool_name":"Bash"}`
	if got := fire(event); got != "" {
		t.Errorf("nothing changed, yet the hook said %q", got)
	}
	change := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte("package p // changed\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	change("c/c.go")
	if got := fire(event); got != "" {
		t.Errorf("a file in no twins entry changed, yet the hook said %q", got)
	}
	change("b/b.go")
	got := fire(event)
	for _, want := range []string{
		`"hookEventName":"PostToolUse"`,
		"You changed b/b.go",
		"a/a.go: first",
		"Fix reproducible violations in this change",
		"cover valid behavior with regression tests",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the notice lacks %q: %s", want, got)
		}
	}
	if got := fire(event); got != "" {
		t.Errorf("the same session was told twice: %q", got)
	}
	if got := fire(strings.Replace(event, "s1", "s2", 1)); !strings.Contains(got, "You changed b/b.go") {
		t.Errorf("a new session was not told: %q", got)
	}
	if got := fire(`not json`); got != "" {
		t.Errorf("unreadable input drew %q", got)
	}
}

func commitFixture(t *testing.T, root, message string, files ...string) {
	t.Helper()
	gitRun(t, root, append([]string{"add"}, files...)...)
	gitRun(t, root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", message)
}

func stopDecision(t *testing.T, root, event string) (int, string) {
	t.Helper()
	c, findings, err := primitives.Load(root)
	if err != nil || len(findings) > 0 {
		t.Fatal(err, findings)
	}
	defer c.Close()
	var out, errOut bytes.Buffer
	if code := stop(c, findings, strings.NewReader(event), &out, &errOut); code != 0 {
		t.Fatalf("stop exits %d: a hook run through go run can only speak through its output", code)
	}
	if out.Len() == 0 {
		return 0, errOut.String()
	}
	var decision struct{ Decision, Reason string }
	if err := json.Unmarshal(out.Bytes(), &decision); err != nil || decision.Decision != "block" {
		t.Fatalf("stop printed %q, want a block decision (%v)", out.String(), err)
	}
	return 2, decision.Reason
}

func TestStop(t *testing.T) {
	root := fixtureRepo(t, map[string]string{
		"AGENTS.md":                       testGuide,
		"primitives/northstars/guide.yml": guideNorthStar("x"),
		"go.mod":                          "module example.test/m\n\ngo 1.24\n",
		"a/a.go":                          "package a\n\nfunc One() int { return 1 }\n",
		"a/a_test.go":                     "package a\n\nimport \"testing\"\n\nfunc TestOne(t *testing.T) {\n\tif One() != 1 {\n\t\tt.Fatal(\"One is not 1\")\n\t}\n}\n",
		"primitives/x/primitive.yml":      "primitive: x\nsummary: Does x.\ncode:\n  - a/\n",
	})
	if code, msg := stopDecision(t, root, `{}`); code != 0 {
		t.Fatalf("nothing changed, yet stop = %d: %s", code, msg)
	}
	putFixture(t, root, "a/a.go", "package a\n\nfunc One() int { return 2 }\n")
	code, msg := stopDecision(t, root, `{}`)
	if code != 2 || !strings.Contains(msg, "One is not 1") {
		t.Fatalf("a failing test: stop = %d, message %q", code, msg)
	}
	if code, _ := stopDecision(t, root, `{"stop_hook_active":true}`); code != 0 {
		t.Errorf("a session already sent back once must be let go, got %d", code)
	}
	putFixture(t, root, "a/a.go", "package a\n\n// One is one.\nfunc One() int { return 1 }\n")
	if code, msg := stopDecision(t, root, `{}`); code != 0 {
		t.Fatalf("a passing change: stop = %d: %s", code, msg)
	}
	commitFixture(t, root, "pass", "-A")
	checkStopComments(t, root)
	checkStopDocs(t, root)
	checkStopTree(t, root)
}

func checkStopComments(t *testing.T, root string) {
	t.Helper()
	putFixture(t, root, "a/a.go", "package a\n\n// One returns one, always.\nfunc One() int { return 1 }\n")
	if !commentOnly(root, "HEAD", "a/a.go") {
		t.Error("an edit to a comment alone is comment-only")
	}
	if code, msg := stopDecision(t, root, `{"session_id":"c"}`); code != 0 {
		t.Errorf("a comment-only edit: stop = %d: %s", code, msg)
	}
	putFixture(t, root, "a/a.go", "//go:build linux\n\npackage a\n\n// One is one.\nfunc One() int { return 1 }\n")
	if commentOnly(root, "HEAD", "a/a.go") {
		t.Error("a new build constraint is a comment that changes the code")
	}
	putFixture(t, root, "a/a.go", "package a\n\n// One is one.\n//gofastr:allow(x) a reason\nfunc One() int { return 1 }\n")
	if commentOnly(root, "HEAD", "a/a.go") {
		t.Error("a new //gofastr: directive is a comment that changes the code")
	}
	putFixture(t, root, "a/a.go", "package a\n\n// One is one.\nfunc One() int { return 1 + 0 }\n")
	if commentOnly(root, "HEAD", "a/a.go") {
		t.Error("a changed expression is not comment-only")
	}
	if commentOnly(root, "HEAD", "a/new.go") {
		t.Error("a file with no base version is not comment-only")
	}
}

func checkStopDocs(t *testing.T, root string) {
	t.Helper()
	putFixture(t, root, "docs/x.md", "# x\n")
	putFixture(t, root, "primitives/x/primitive.yml", "primitive: x\nsummary: Does x.\ncode:\n  - a/\ndocs:\n  - docs/x.md\non_change:\n  - Add an upgrade note when a request is newly refused.\n")
	commitFixture(t, root, "docs", "docs", "primitives")
	const session = `{"session_id":"s1"}`
	code, msg := stopDecision(t, root, session)
	for _, want := range []string{"Does any other code path do the same job", "You changed x (Does x)", "docs/x.md", "Add an upgrade note"} {
		if code != 2 || !strings.Contains(msg, want) {
			t.Fatalf("code changed and its docs did not: stop = %d, message %q, want %q", code, msg, want)
		}
	}
	if code, msg := stopDecision(t, root, session); code != 0 {
		t.Errorf("the same session was asked the same things twice: %d %s", code, msg)
	}
	putFixture(t, root, "docs/x.md", "# x\n\nOne is one.\n")
	code, msg = stopDecision(t, root, `{"session_id":"s2"}`)
	if code != 2 || !strings.Contains(msg, "Add an upgrade note") || !strings.Contains(msg, "Does any other code path") {
		t.Errorf("the docs changed with the code: the on_change line and the question are still due, got %d %q", code, msg)
	}
	if strings.Contains(msg, "none of its docs changed") {
		t.Errorf("the docs changed, yet the notice asks for them: %q", msg)
	}
	if code, msg := stopDecision(t, root, `{}`); code != 0 {
		t.Errorf("a session the hook cannot name is asked nothing, got %d %q", code, msg)
	}
	if passed := toldFiles(root, "stop-pass"); len(passed) != 1 {
		t.Errorf("a pass was not remembered: %v", passed)
	}
}

func checkStopTree(t *testing.T, root string) {
	t.Helper()
	groups := changedPackageGroups(root, []string{"a/a.go", "a/a_test.go", "a/testdata/x.go", "gone/g.go", "README.md"})
	if len(groups) != 1 || len(groups[0].pkgs) != 1 || groups[0].pkgs[0] != "./a" {
		t.Errorf("changedPackageGroups = %+v", groups)
	}
	putFixture(t, root, "testdata/go.mod", "module example.test/td\n")
	if got := changedModules(root, []string{"go.sum", "a/a.go", "gone/go.mod", "testdata/go.mod", "testdata/go.sum"}); len(got) != 1 || got[0] != root {
		t.Errorf("changedModules = %v, want the root module once (testdata skipped)", got)
	}
	putFixture(t, root, "gone.go", "")
	empty := treeState(root, "base", []string{"gone.go"})
	if err := os.Remove(filepath.Join(root, "gone.go")); err != nil {
		t.Fatal(err)
	}
	if deleted := treeState(root, "base", []string{"gone.go"}); deleted == empty {
		t.Error("a deleted file and an empty one hash alike: the second would skip its tests")
	}
}

// A nested go.mod is a different module. go vet from the repo root of
// a path under it fails with "main module does not contain package"
// (battery/print/chromepdf). The stop check must run that package inside
// the nested module, and still report a failure there.
func TestStopRunsNestedModuleInItsOwnModule(t *testing.T) {
	root := fixtureRepo(t, map[string]string{
		"AGENTS.md":                       testGuide,
		"primitives/northstars/guide.yml": guideNorthStar("x"),
		"go.mod":                          "module example.test/m\n\ngo 1.24\n",
		"a/a.go":                          "package a\n",
		"nested/go.mod":                   "module example.test/nested\n\ngo 1.24\n",
		"nested/n.go":                     "package nested\n",
		"primitives/x/primitive.yml":      "primitive: x\nsummary: Does x.\ncode:\n  - a/\n",
	})
	putFixture(t, root, "nested/n.go", "package nested\n\nfunc N() {}\n")
	code, msg := stopDecision(t, root, `{}`)
	if strings.Contains(msg, "does not contain package") {
		t.Fatalf("vet ran the nested package from the parent module: %s", msg)
	}
	if code != 0 {
		t.Fatalf("a passing nested-module change: stop = %d: %s", code, msg)
	}
	putFixture(t, root, "nested/n.go", "package nested\n\nvar _ = notDefined\n")
	code, msg = stopDecision(t, root, `{}`)
	if code != 2 || !strings.Contains(msg, "notDefined") {
		t.Fatalf("a compile error in the nested module: stop = %d, message %q", code, msg)
	}
	if strings.Contains(msg, "does not contain package") {
		t.Fatalf("the compile error was reported as a parent-module miss: %s", msg)
	}
}

// A nested testdata module is a fixture tree that is allowed not to
// compile (cmd/check-embed/testdata). Changing its go.mod must not send
// the session back for `go build ./...`.
func TestStopDoesNotBuildTestdataModule(t *testing.T) {
	root := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.test/m\n\ngo 1.24\n")
	write("a/a.go", "package a\n")
	write("testdata/go.mod", "module example.test/td\n\ngo 1.24\n")
	write("testdata/broken.go", "package td\n\nvar _ = doesNotExist\n")
	write("primitives/x/primitive.yml", "primitive: x\nsummary: Does x.\ncode:\n  - a/\n")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	git("add", "-A")
	git("commit", "-q", "-m", "start")
	write("testdata/go.mod", "module example.test/td\n\ngo 1.24\n\n// changed\n")
	c, findings, err := primitives.Load(root)
	if err != nil || len(findings) > 0 {
		t.Fatal(err, findings)
	}
	t.Cleanup(c.Close)
	var out, errOut bytes.Buffer
	if code := stop(c, nil, strings.NewReader(`{}`), &out, &errOut); code != 0 {
		t.Fatalf("stop exits %d: %s", code, errOut.String())
	}
	if out.Len() != 0 {
		t.Fatalf("a testdata module that does not type-check blocked stop: %s", out.String())
	}
}

func TestFailuresKeepsWhatFailed(t *testing.T) {
	out := strings.Join([]string{
		"  server ready", "  Listening: http://127.0.0.1:1", "=== RUN   TestA",
		"--- FAIL: TestA (0.01s)", "    a_test.go:12: got 2, want 1",
		"  more noise", "FAIL", "FAIL\texample.test/m/a\t0.1s", "ok  \texample.test/m/b\t0.1s",
	}, "\n")
	got := failures(out, 40)
	for _, want := range []string{"--- FAIL: TestA", "a_test.go:12: got 2, want 1", "FAIL\texample.test/m/a"} {
		if !strings.Contains(got, want) {
			t.Errorf("failures dropped %q:\n%s", want, got)
		}
	}
	for _, noise := range []string{"server ready", "Listening", "more noise", "ok  "} {
		if strings.Contains(got, noise) {
			t.Errorf("failures kept %q:\n%s", noise, got)
		}
	}
	if got := failures("./a.go:3:5: undefined: x", 40); !strings.Contains(got, "undefined: x") {
		t.Errorf("a vet finding was dropped: %q", got)
	}
	if got := failures("line one\nline two", 1); got != "line two" {
		t.Errorf("with nothing recognisable, want the tail, got %q", got)
	}
}

func TestStopBlocksOnARegistryThatDoesNotParse(t *testing.T) {
	root := t.TempDir()
	for name, body := range map[string]string{
		"go.mod":                     "module example.test/m\n\ngo 1.24\n",
		"a/a.go":                     "package a\n",
		"primitives/x/primitive.yml": "primitive: x\nsummary: Does x.\ncode:\n  - a/\n",
	} {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "start"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	for name, tc := range map[string]struct{ body, want string }{
		"an unknown key": {"primitive: x\nsummary: Does x.\nowner: nobody\ncode:\n  - a/\n", "unknown key"},
		"malformed YAML": {"primitive: x\nsummary: Does x.\ncode:\n  - a/\n   bad: indent\n", "primitives/x/primitive.yml:"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(root, "primitives/x/primitive.yml"), []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			if code := run(root, []string{"stop"}, strings.NewReader(`{}`), &stdout, &stderr); code != 0 {
				t.Fatalf("stop exits %d on a broken registry; only a block decision sends the agent back", code)
			}
			if !strings.Contains(stdout.String(), `"decision":"block"`) || !strings.Contains(stdout.String(), tc.want) {
				t.Errorf("the stop was not blocked with the finding: %q", stdout.String())
			}
		})
	}
}

func TestStopKeepsWhatItFoundWhenACheckRunsOutOfTime(t *testing.T) {
	root := t.TempDir()
	for name, body := range map[string]string{
		"go.mod":                     "module example.test/m\n\ngo 1.24\n",
		"a/a.go":                     "package a\n",
		"primitives/x/primitive.yml": "primitive: x\nsummary: Does x.\ncode:\n  - a/\n",
	} {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "start"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	// A registry finding and a changed package, with no time for go vet.
	for name, body := range map[string]string{
		"a/a.go":                     "package a\n\nvar A = 1\n",
		"primitives/x/primitive.yml": "primitive: x\nsummary: Does x.\ncode:\n  - a/\ndocs:\n  - docs/gone.md\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c, findings, err := primitives.Load(root)
	if err != nil || len(findings) > 0 {
		t.Fatal(err, findings)
	}
	t.Cleanup(c.Close)
	budget := stopBudget
	stopBudget = time.Nanosecond
	t.Cleanup(func() { stopBudget = budget })
	reason, warning := stopCheck(c, nil, strings.NewReader(`{"session_id":"s1"}`))
	if !strings.Contains(warning, "did not finish") {
		t.Fatalf("want the timeout warning, got %q", warning)
	}
	if !strings.Contains(reason, "docs/gone.md") {
		t.Errorf("the timeout dropped the registry finding: %q", reason)
	}
}

func TestStopBlocksOnARegistryThatCannotBeRead(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "primitives/x"), 0o700); err != nil {
		t.Fatal(err)
	}
	// A manifest that points outside the tree is one the loader refuses to read.
	outside := filepath.Join(t.TempDir(), "primitive.yml")
	if err := os.WriteFile(outside, []byte("primitive: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "primitives/x/primitive.yml")); err != nil {
		t.Skip("no symlinks here:", err)
	}
	if _, _, err := primitives.Load(root); err == nil {
		t.Fatal("the fixture registry loaded")
	}
	var out, errOut bytes.Buffer
	if code := run(root, []string{"stop"}, strings.NewReader(`{}`), &out, &errOut); code != 0 {
		t.Fatalf("exit %d: only a block decision sends the agent back", code)
	}
	if !strings.Contains(out.String(), `"decision":"block"`) || !strings.Contains(out.String(), "cannot be read") {
		t.Errorf("no block decision: %q", out.String())
	}
	out.Reset()
	run(root, []string{"stop"}, strings.NewReader(`{"stop_hook_active":true}`), &out, &errOut)
	if out.Len() != 0 {
		t.Errorf("a session already sent back was blocked again: %q", out.String())
	}
}

func TestStopBlocksWhenGeneratedFilesCannotBeChecked(t *testing.T) {
	root := t.TempDir()
	const manifest = "primitives/x/primitive.yml"
	const primitive = "primitive: x\nsummary: Does x.\ncode:\n  - a/\n"
	for name, body := range map[string]string{
		"go.mod": "module example.test/m\n",
		"a/a.go": "package a\n",
		"b/b.go": "package b\n",
		manifest: primitive,
	} {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "start"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	const imports = "imports:\n  - deny: b\n    from: [a]\n    why: B is optional.\n    instead: Accept an interface.\n"
	if err := os.WriteFile(filepath.Join(root, manifest), []byte(primitive+imports), 0o600); err != nil {
		t.Fatal(err)
	}
	const generated = "a/" + primitives.ImportsTestFile
	if err := os.Mkdir(filepath.Join(root, generated), 0o700); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	if code := run(root, []string{"gen", "--check"}, strings.NewReader(""), &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), generated) {
		t.Fatalf("gen --check: exit %d, stderr %q", code, stderr.String())
	}
	stderr.Reset()
	if code := run(root, []string{"stop"}, strings.NewReader(`{}`), &stdout, &stderr); code != 0 {
		t.Fatalf("stop exits %d: the decision must be on stdout", code)
	}
	if !strings.Contains(stdout.String(), `"decision":"block"`) || !strings.Contains(stdout.String(), generated) {
		t.Errorf("stop did not block with the generated file error: %q", stdout.String())
	}
	if passed := toldFiles(root, "stop-pass"); len(passed) != 0 {
		t.Errorf("stop recorded a pass with an unreadable generated file: %v", passed)
	}
}

func TestTheSameChangeOverAnotherBaseIsAnotherTree(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.test/m\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	one := treeState(root, "1111111", []string{"go.mod"})
	if one == "" || one != treeState(root, "1111111", []string{"go.mod"}) {
		t.Fatalf("the state of an unchanged tree is not stable: %q", one)
	}
	if one == treeState(root, "2222222", []string{"go.mod"}) {
		t.Error("a pass over one base commit would be reused over another")
	}
}

func TestRelPathKeepsUnresolvableRoot(t *testing.T) {
	dir := t.TempDir()
	loop := filepath.Join(dir, "loop")
	if err := os.Symlink(loop, loop); err != nil {
		t.Skip(err)
	}
	root := filepath.Join(loop, "repo")
	if _, err := primitives.CallerPath(root); err == nil {
		t.Fatal("a root under a symlink loop resolved")
	}
	arg := filepath.Join(dir, "a.go")
	if got := relPath(root, arg); got != filepath.ToSlash(arg) {
		t.Errorf("relPath with an unresolvable root = %q, want the argument %q", got, arg)
	}
}

func TestRelPathComparesPathSegments(t *testing.T) {
	root := filepath.Join(t.TempDir(), "repo")
	outside := filepath.Join(filepath.Dir(root), "elsewhere", "a.go")
	for arg, want := range map[string]string{
		filepath.Join(root, "framework", "crud", "crud.go"): "framework/crud/crud.go",
		// A name that only starts with two dots is inside the root.
		filepath.Join(root, "..notes", "a.go"): "..notes/a.go",
		// Outside the root there is nothing to make it relative to.
		outside: filepath.ToSlash(outside),
		filepath.Join(filepath.Dir(root), "repo-other", "a.go"): filepath.ToSlash(filepath.Join(filepath.Dir(root), "repo-other", "a.go")),
	} {
		if got := relPath(root, arg); got != want {
			t.Errorf("relPath(%s) = %q, want %q", arg, got, want)
		}
	}
}

func TestAppliedRulesReachForAndStop(t *testing.T) {
	root := fixtureRepo(t, map[string]string{
		"AGENTS.md":                       testGuide,
		"primitives/northstars/guide.yml": guideNorthStar("x"),
		"go.mod":                          "module example.test/m\n\ngo 1.24\n",
		"a/a.go":                          "package a\n\nfunc One() int { return 1 }\n",
		"b/b.go":                          "package b\n\nfunc Two() int { return 2 }\n",
		"primitives/x/primitive.yml":      "primitive: x\nsummary: Does x.\ncode:\n  - a/\ninvariants:\n  - id: no-css\n    rule: No file ships its own CSS.\n    judge: Does this change add CSS outside the design system?\n    applies:\n      - b/\n",
	})

	var stdout, stderr bytes.Buffer
	if code := run(root, []string{"for", "b/b.go"}, strings.NewReader(""), &stdout, &stderr); code != 0 {
		t.Fatalf("for b/b.go: exit %d: %s", code, stderr.String())
	}
	for _, want := range []string{"Also governed by rules held elsewhere", "x/no-css: No file ships its own CSS.", "judge: Does this change add CSS"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("for b/b.go output lacks %q:\n%s", want, stdout.String())
		}
	}
	if strings.Contains(stdout.String(), "no primitive owns") {
		t.Errorf("a file a rule applies to is not unowned:\n%s", stdout.String())
	}

	fire := func(event string) string {
		t.Helper()
		_, reason := stopDecision(t, root, event)
		return reason
	}
	putFixture(t, root, "b/b.go", "package b\n\nfunc Two() int { return 1 + 1 }\n")
	putFixture(t, root, "b/b_test.go", "package b\n\nimport \"testing\"\n\nfunc TestTwo(t *testing.T) {\n\tif Two() != 2 {\n\t\tt.Fatal(\"Two must be 2\")\n\t}\n}\n")
	putFixture(t, root, "b/c.go", "package b\n\nfunc Three() int { return 3 }\n")
	msg := fire(`{"session_id":"s1"}`)
	for _, want := range []string{"You changed b/b.go, b/b_test.go, b/c.go, which x/no-css also governs", "Ask of your change: Does this change add CSS"} {
		if !strings.Contains(msg, want) {
			t.Errorf("stop after changing b/b.go lacks %q:\n%s", want, msg)
		}
	}
	if msg := fire(`{"session_id":"s1"}`); strings.Contains(msg, "x/no-css") {
		t.Errorf("the same session was shown the same rule twice:\n%s", msg)
	}
	commitFixture(t, root, "go change", "-A")
	putFixture(t, root, "b/site.css", ".x { color: red; }\n")
	if msg := fire(`{"session_id":"s2"}`); !strings.Contains(msg, "x/no-css") {
		t.Errorf("a rule applied to a tree governs its CSS too, yet stop did not show it:\n%s", msg)
	}

	putFixture(t, root, "docs/d.md", "# d\n")
	putFixture(t, root, "primitives/s/primitive.yml", "primitive: s\nsummary: Styles.\ncode:\n  - s/\non_change:\n  - Screenshot the rendered page.\n")
	putFixture(t, root, "primitives/d/primitive.yml", "primitive: d\nsummary: Data.\ncode:\n  - d/\ndocs:\n  - docs/d.md\n")
	putGuide(t, root, "x, d, s")
	commitFixture(t, root, "owners", "-A")
	putFixture(t, root, "s/site.css", ".s { color: var(--x); }\n")
	putFixture(t, root, "d/d.css", ".d { color: var(--x); }\n")
	putFixture(t, root, "a/a.go", "package a\n\nfunc One() int { return 0 + 1 }\n")
	msg = fire(`{"session_id":"s3"}`)
	if !strings.Contains(msg, "Screenshot the rendered page") {
		t.Errorf("a CSS change brings its owner's on_change line, even beside unrelated Go code:\n%s", msg)
	}
	if strings.Contains(msg, "You changed d ") {
		t.Errorf("a non-Go file of a docs-only primitive asks for docs:\n%s", msg)
	}
	commitFixture(t, root, "mixed", "-A")
	putFixture(t, root, "s/site.css", ".s { color: var(--y); }\n")
	if msg := fire(`{"session_id":"s4"}`); !strings.Contains(msg, "Screenshot the rendered page") {
		t.Errorf("a CSS-only change brings its owner's on_change line:\n%s", msg)
	}
}

func TestTwinsKeptApartAreCountedAndShown(t *testing.T) {
	root := fixtureRepo(t, map[string]string{
		"gofastr.settings.yml": optOutSettings,
		"go.mod":               "module example.test/m\n",
		"a/a.go":               "package a\n",
		"a/a_test.go":          "package a\n\nimport \"testing\"\n\nfunc TestParity(t *testing.T) {}\n",
		"b/b.go":               "package b\n",
		"c/c.go":               "package c\n",
		"primitives/x/primitive.yml": "primitive: x\nsummary: Does x.\ncode:\n  - a/\ntwins:\n" +
			"  - job: Waiting\n    why: Not merged yet.\n    sites:\n      - path: a/a.go\n        note: first\n      - path: c/c.go\n        note: second\n" +
			"  - job: Apart\n    why: One is Go and one is not.\n    status: apart\n    parity:\n      - a.TestParity\n    sites:\n      - path: a/a.go\n        note: first\n      - path: b/b.go\n        note: second\n",
	})
	for _, tc := range []struct {
		args       []string
		want, deny []string
	}{
		{[]string{"lint"}, []string{"1 twins left to merge, 1 kept apart: clean"}, nil},
		{[]string{"for", "b/b.go"}, []string{
			"SAME JOB IN SEVERAL PLACES: Apart",
			"Kept apart, the code cannot be shared: One is Go and one is not.",
			"Pinned together by parity test a.TestParity",
			"Add the inputs this change touches to the parity test.",
		}, []string{"Not one implementation yet", "Share the implementation"}},
		{[]string{"for", "c/c.go"}, []string{
			"Not one implementation yet because: Not merged yet.",
			"Share the implementation when the sites can keep the same contract.",
		}, []string{"Kept apart", "parity test"}},
		{[]string{"show", "x"}, []string{"twin left to merge: Waiting", "twin kept apart: Apart\n    parity a.TestParity"}, nil},
	} {
		var stdout, stderr bytes.Buffer
		code := run(root, tc.args, strings.NewReader(""), &stdout, &stderr)
		out := stdout.String() + stderr.String()
		if code != 0 {
			t.Errorf("primitives %v: exit %d:\n%s", tc.args, code, out)
		}
		for _, want := range tc.want {
			if !strings.Contains(out, want) {
				t.Errorf("primitives %v lacks %q:\n%s", tc.args, want, out)
			}
		}
		for _, deny := range tc.deny {
			if strings.Contains(out, deny) {
				t.Errorf("primitives %v holds %q:\n%s", tc.args, deny, out)
			}
		}
	}
}

func TestTempBaseKeepsParentSegments(t *testing.T) {
	sep := string(filepath.Separator)
	dir := t.TempDir()
	through := "link" + sep + ".." + sep + "tmp"
	want := dir + sep + through
	if got := resolveRelativeToDir("", want); got != want {
		t.Errorf("absolute: got %q, want %q", got, want)
	}
	if got := resolveRelativeToDir(dir, through); got != want {
		t.Errorf("relative: got %q, want %q", got, want)
	}
	if got := absUncleaned(want); got != want {
		t.Errorf("absUncleaned: got %q, want %q", got, want)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := absUncleaned(through), wd+sep+through; got != want {
		t.Errorf("absUncleaned of a relative path: got %q, want %q", got, want)
	}
}

func TestGoEnvTmpDirKeepsATrailingSpace(t *testing.T) {
	want := filepath.Join(t.TempDir(), "kept") + " "
	env := filepath.Join(t.TempDir(), "goenv")
	if err := os.WriteFile(env, []byte("GOTMPDIR="+want+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOTMPDIR", "")
	t.Setenv("GOENV", env)
	if got := goTmpBase(t.Context(), ""); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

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

func TestJudgeRefReadsSitesFromCommitWithoutCheckout(t *testing.T) {
	root := initIntentGraphFixture(t)
	gitRun(t, root, "checkout", "-qb", "pr-head")
	if err := os.WriteFile(filepath.Join(root, "pkg/a/a.go"), []byte("package a\nfunc Clean() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "pkg/a/added.go"), []byte("package a\n\nfunc NewEntry() int {\n\treturn trustedMarker()\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", "pkg/a/a.go", "pkg/a/added.go")
	gitRun(t, root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "pr head")
	prHead := strings.TrimSpace(gitOut(t, root, "rev-parse", "HEAD"))
	gitRun(t, root, "checkout", "-q", "-")
	if _, err := os.Stat(filepath.Join(root, "pkg/a/added.go")); !os.IsNotExist(err) {
		t.Fatalf("base checkout should not contain pkg/a/added.go: %v", err)
	}

	var out, errBuf bytes.Buffer
	if code := run(root, []string{"judge", "--json", "--ref", prHead, "pkg/a/a.go", "pkg/a/added.go"}, strings.NewReader(""), &out, &errBuf); code != 0 {
		t.Fatalf("judge --ref exit = %d: %s", code, errBuf.String())
	}
	var checks []primitives.Check
	if err := json.Unmarshal(out.Bytes(), &checks); err != nil {
		t.Fatalf("decode judge json: %v\n%s", err, out.String())
	}
	if len(checks) != 1 || len(checks[0].Sites) != 1 {
		t.Fatalf("want 1 check with 1 site from pr-head added.go, got %+v", checks)
	}
	site := checks[0].Sites[0]
	if site.File != "pkg/a/added.go" || site.Line != 4 || site.Func != "NewEntry" {
		t.Fatalf("unexpected site from pr-head: %+v", site)
	}

	out.Reset()
	errBuf.Reset()
	if code := run(root, []string{"judge", "--json", "--ref", "refs/heads/does-not-exist", "pkg/a/a.go"}, strings.NewReader(""), &out, &errBuf); code != 2 {
		t.Fatalf("unknown --ref exit = %d, want 2: %s", code, errBuf.String())
	}
}

func TestStopRunsExtraTestCommands(t *testing.T) {
	root := t.TempDir()
	writeFixtureTree(t, root, map[string]string{
		".primitives.yml": "strict: false\nlanguages: [ts]\n",
		"src/ui/card.ts":  "export function card(): string { return 'ok'; }\n",
		"primitives/ui/primitive.yml": `primitive: ui
summary: UI cards.
code: [src/ui/]
obligations:
  - kind: extra_tests
    command: "go __definitely_not_a_subcommand__"
    why: Run UI checks.
`,
	})
	initGitRepoWithCommit(t, root, "init")
	if err := os.WriteFile(filepath.Join(root, "src/ui/card.ts"), []byte("export function card(): string { return 'v2'; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	stopIn := `{"cwd":` + jsonString(root) + `,"session_id":"extra-cmd-stop"}`
	if code := run(root, []string{"stop"}, strings.NewReader(stopIn), &out, &errBuf); code != 0 {
		t.Fatalf("stop exit = %d: %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"decision":"block"`) || !strings.Contains(out.String(), "extra_tests command") {
		t.Fatalf("expected stop to block on failing extra_tests command, got:\n%s", out.String())
	}

	writeFixtureTree(t, root, map[string]string{
		"primitives/ui/primitive.yml": `primitive: ui
summary: UI cards.
code: [src/ui/]
obligations:
  - kind: extra_tests
    command: "go version"
    why: Run UI checks.
`,
	})
	out.Reset()
	errBuf.Reset()
	if code := run(root, []string{"stop"}, strings.NewReader(stopIn), &out, &errBuf); code != 0 {
		t.Fatalf("stop exit = %d: %s", code, errBuf.String())
	}
	if strings.Contains(out.String(), "extra_tests command") {
		t.Fatalf("passing extra_tests command should not fail, got:\n%s", out.String())
	}

	// Go extra_tests commands must apply ProjectEnv just like runGoCommand so
	// cross-compilation GOOS/GOARCH env vars do not break host `go test` checks.
	writeFixtureTree(t, root, map[string]string{
		"go.mod":        "module example.test/extracmd\n\ngo 1.24\n",
		"smoke_test.go": "package extracmd\n\nimport \"testing\"\n\nfunc TestSmoke(t *testing.T) {}\n",
		"primitives/ui/primitive.yml": `primitive: ui
summary: UI cards.
code: [src/ui/]
obligations:
  - kind: extra_tests
    command: "go test -count=1 ."
    why: Run host Go tests.
`,
	})
	t.Setenv("GOOS", "js")
	t.Setenv("GOARCH", "wasm")
	out.Reset()
	errBuf.Reset()
	if code := run(root, []string{"stop"}, strings.NewReader(stopIn), &out, &errBuf); code != 0 {
		t.Fatalf("stop exit under GOOS=js GOARCH=wasm = %d: %s", code, errBuf.String())
	}
	if strings.Contains(out.String(), "extra_tests command") {
		t.Fatalf("Go extra_tests command should ignore cross-compile GOOS/GOARCH, got:\n%s", out.String())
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
		putFixture(t, root, filepath.FromSlash(name), body)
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

func TestStopRunsFastRunGenChecksBeforePackageSuite(t *testing.T) {
	root := t.TempDir()
	writeFixtureTree(t, root, map[string]string{
		"go.mod":        "module example.test/rungenstop\n\ngo 1.24\n",
		"docs/guide.md": "# v1\n",
		"docs/archive_test.go": `package docs

import (
	"os"
	"strings"
	"testing"
)

func TestArchiveMatches(t *testing.T) {
	b, err := os.ReadFile("guide.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "v1") {
		t.Fatal("stale archive")
	}
}
`,
		"pkg/a/a.go":      "package a\nfunc A() int { return 1 }\n",
		"pkg/a/a_test.go": "package a\nimport \"testing\"\nfunc TestSlowSuiteMarker(t *testing.T) { t.Fatal(\"BROAD_SUITE_RAN\") }\n",
		"primitives/docs/primitive.yml": `primitive: docs
summary: Embedded docs.
code: [docs/]
obligations:
  - kind: run_gen
    command: go generate ./docs
    verified_by: docs.TestArchiveMatches
    why: Archive must match disk.
`,
		"primitives/a/primitive.yml": "primitive: a\nsummary: Package a.\ncode: [pkg/a/]\n",
	})
	gitRun(t, root, "init", "-q")
	gitRun(t, root, "config", "user.name", "Test")
	gitRun(t, root, "config", "user.email", "test@example.invalid")
	gitRun(t, root, "add", ".")
	gitRun(t, root, "commit", "-q", "-m", "init")

	writeFixtureTree(t, root, map[string]string{
		"docs/guide.md": "# v2\n",
		"pkg/a/a.go":    "package a\nfunc A() int { return 2 }\n",
	})

	var out, errBuf bytes.Buffer
	if code := run(root, []string{"stop"}, strings.NewReader(`{"session_id":"s1"}`), &out, &errBuf); code != 0 {
		t.Fatalf("stop exited %d: %s", code, errBuf.String())
	}
	got := out.String()
	if !strings.Contains(got, "run_gen obligation (docs.TestArchiveMatches) failed") || !strings.Contains(got, "go generate ./docs") {
		t.Fatalf("expected run_gen obligation failure with command hint, got:\n%s", got)
	}
	if strings.Contains(got, "BROAD_SUITE_RAN") {
		t.Fatalf("stop should fail fast on run_gen before running broad package suite, got:\n%s", got)
	}
}
