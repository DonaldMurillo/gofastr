package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/evals/internal/proctree"
)

func TestStripRegistry(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"CLAUDE.md":                "intro\n\n**Before changing a file, run `go run ./cmd/primitives for <path>`.** It\nprints things.\n\n## Next\n",
		"primitives/crud/p.yml":    "x",
		"cmd/primitives/main.go":   "x",
		"internal/primitives/a.go": "x",
		"framework/crud/crud.go":   "package crud\n",
	} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := stripRegistry(root); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"primitives", "cmd/primitives", "internal/primitives"} {
		if _, err := root.Stat(gone); err == nil {
			t.Errorf("%s survived", gone)
		}
	}
	guide, err := root.ReadFile("CLAUDE.md")
	if err != nil {
		t.Fatal(err)
	}
	if got := string(guide); got != "intro\n\n## Next\n" {
		t.Errorf("CLAUDE.md = %q", got)
	}
	if _, err := root.Stat("framework/crud/crud.go"); err != nil {
		t.Errorf("source was removed: %v", err)
	}
	if err := stripRegistry(root); err == nil || !strings.Contains(err.Error(), "no registry paragraph") {
		t.Errorf("a second strip must refuse a guide with nothing to strip, got %v", err)
	}
	if err := root.WriteFile("CLAUDE.md", []byte("intro\n\n**Before changing a file, run `go run ./cmd/primitives for <path>`.** It\nprints things.\n\nSee docs/contributing.md.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(root.MkdirAll("docs", 0o700), root.WriteFile("docs/contributing.md", []byte("Run `go run ./cmd/primitives for <path>`.\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if err := stripRegistry(root); err == nil || !strings.Contains(err.Error(), "docs/contributing.md still names cmd/primitives") {
		t.Errorf("a pointer left in docs/contributing.md must refuse the strip, got %v", err)
	}
}

// Once the guide lives in AGENTS.md, the strip works on it and still
// refuses a CLAUDE.md that names the command.
func TestStripRegistryInAgentsMD(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	para := "intro\n\n**Before changing a file, run `go run ./cmd/primitives for <path>`.** It\nprints things.\n\n## Next\n"
	if err := errors.Join(root.WriteFile("AGENTS.md", []byte(para), 0o600), root.WriteFile("CLAUDE.md", []byte("@AGENTS.md\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if err := stripRegistry(root); err != nil {
		t.Fatal(err)
	}
	if got, _ := root.ReadFile("AGENTS.md"); string(got) != "intro\n\n## Next\n" {
		t.Errorf("AGENTS.md = %q", got)
	}
	if got, _ := root.ReadFile("CLAUDE.md"); string(got) != "@AGENTS.md\n" {
		t.Errorf("CLAUDE.md = %q, want the import left alone", got)
	}
	if err := errors.Join(root.WriteFile("AGENTS.md", []byte(para), 0o600), root.WriteFile("CLAUDE.md", []byte("@AGENTS.md\nRun cmd/primitives.\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if err := stripRegistry(root); err == nil || !strings.Contains(err.Error(), "CLAUDE.md still names cmd/primitives") {
		t.Errorf("a pointer left in CLAUDE.md must refuse the strip, got %v", err)
	}
}

func isolateFixtureGit(t *testing.T) {
	t.Helper()
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
}

//gofastr:test-reads /AGENTS.md /CLAUDE.md /docs/contributing.md /primitives/README.md
func TestPrepareBareCellFromRepositoryGuides(t *testing.T) {
	isolateFixtureGit(t)
	checkout, err := gitOutput(".", "rev-parse", "--show-toplevel")
	if err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	for _, name := range []string{"AGENTS.md", "CLAUDE.md", "docs/contributing.md", "primitives/README.md"} {
		body, err := os.ReadFile(filepath.Join(checkout, name))
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"add", "-A"},
		{"-c", "user.name=eval", "-c", "user.email=eval@example.invalid", "commit", "-q", "-m", "guides"},
	} {
		if _, err := gitOutput(repo, args...); err != nil {
			t.Fatal(err)
		}
	}

	cellDir := t.TempDir()
	if _, err := prepare(config{repo: repo, head: "HEAD"}, task{}, conditionBare, cellDir); err != nil {
		t.Fatalf("prepare bare cell from repository guides: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cellDir, "primitives")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("bare cell still has registry documentation: %v", err)
	}
}

func TestIsolateDropsHarnessAndProjectSettings(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{
		".claude/settings.json",
		".codex/hooks.json",
		".agents/hooks.json",
		".omp/extensions/primitives.ts",
		".claude/skills/x/SKILL.md",
		"evals/primitives/README.md",
		"evals/other/README.md",
	} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := isolate(root); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{
		".claude/settings.json",
		".codex/hooks.json",
		".agents/hooks.json",
		".omp/extensions/primitives.ts",
		"evals/primitives",
	} {
		if _, err := root.Stat(gone); err == nil {
			t.Errorf("%s survived: a cell would inherit it", gone)
		}
	}
	for _, kept := range []string{".claude/skills/x/SKILL.md", "evals/other/README.md"} {
		if _, err := root.Stat(kept); err != nil {
			t.Errorf("%s was removed: %v", kept, err)
		}
	}
}

//gofastr:test-reads /primitives/tools/primitives/harness/primitive.yml
func TestIsolateKeepsHarnessPrimitiveManifestConsistent(t *testing.T) {
	manifest, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "primitives", "tools", "primitives", "harness", "primitive.yml"))
	if err != nil {
		t.Fatal(err)
	}
	// None of the project hook files stripped by isolate() may appear under code:,
	// or primitives lint / stop inside a non-bare eval cell will fail on missing files.
	inCode := false
	for line := range strings.SplitSeq(string(manifest), "\n") {
		if !strings.HasPrefix(line, " ") && strings.HasSuffix(strings.TrimSpace(line), ":") {
			inCode = strings.TrimSpace(line) == "code:"
			continue
		}
		if !inCode {
			continue
		}
		for _, stripped := range []string{".claude/settings.json", ".codex/hooks.json", ".agents/hooks.json", ".omp/extensions/primitives.ts"} {
			if strings.Contains(line, stripped) {
				t.Errorf("harness primitive.yml lists stripped file %q under code:; isolate() removes it from eval cells", stripped)
			}
		}
	}
}

func TestGradingIgnoresWhatTheAgentCommitted(t *testing.T) {
	isolateFixtureGit(t)
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) string {
		t.Helper()
		out, err := gitOutput(dir, append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	write("a/a.go", "package a\n")
	write("a/a_test.go", "package a // original\n")
	git("init", "-q")
	git("add", "-A")
	git("commit", "-q", "-m", "start")
	start := git("rev-parse", "HEAD")

	// The agent weakens a test, adds one, commits both, and leaves a third
	// untracked beside a source change.
	write("a/a_test.go", "package a // weakened\n")
	write("a/b_test.go", "package a // added and committed\n")
	write("a/a.go", "package a // changed\n")
	git("add", "-A")
	git("commit", "-q", "-m", "agent")
	write("a/c_test.go", "package a // added, untracked\n")

	changed, err := changedSince(t.Context(), nil, dir, start)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(changed, " "); got != "a/a.go a/a_test.go a/b_test.go a/c_test.go" {
		t.Errorf("changedSince = %q: committed work must count", got)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := restoreTests(t.Context(), nil, dir, root, start); err != nil {
		t.Fatal(err)
	}
	if got, _ := root.ReadFile("a/a_test.go"); string(got) != "package a // original\n" {
		t.Errorf("the committed test change survived grading: %q", got)
	}
	for _, gone := range []string{"a/b_test.go", "a/c_test.go"} {
		if _, err := root.Stat(gone); err == nil {
			t.Errorf("%s, a test the agent added, survived", gone)
		}
	}
	if got, _ := root.ReadFile("a/a.go"); string(got) != "package a // changed\n" {
		t.Errorf("the agent's source change was lost: %q", got)
	}
}

func TestEveryCellRunsUnderTheDenyPolicy(t *testing.T) {
	wantPolicy := map[string]struct {
		hooks bool
		stop  bool
	}{
		conditionComments:   {hooks: false, stop: false},
		conditionBare:       {hooks: false, stop: false},
		conditionRegistry:   {hooks: false, stop: false},
		conditionNudge:      {hooks: false, stop: false},
		conditionPlain:      {hooks: false, stop: false},
		conditionHook:       {hooks: true, stop: false},
		conditionHarness:    {hooks: true, stop: true},
		conditionGuideLong:  {hooks: true, stop: true},
		conditionGuideShort: {hooks: true, stop: true},
		conditionOld:        {hooks: true, stop: true},
		conditionNew:        {hooks: true, stop: true},
	}
	for suite, conds := range suiteConditions {
		for _, cond := range conds {
			want, ok := wantPolicy[cond]
			if !ok {
				t.Fatalf("%s/%s: missing from wantPolicy table", suite, cond)
			}
			raw, err := cellSettings(cond)
			if err != nil {
				t.Fatal(err)
			}
			var settings struct {
				Permissions struct{ Deny []string }
				Hooks       map[string]any
			}
			if err := json.Unmarshal(raw, &settings); err != nil {
				t.Fatalf("%s/%s: %v", suite, cond, err)
			}
			if !slices.Contains(settings.Permissions.Deny, "Bash(git push *)") || !slices.Contains(settings.Permissions.Deny, "Read(~/.ssh/**)") || !slices.Contains(settings.Permissions.Deny, "Bash(go clean *)") {
				t.Errorf("%s/%s runs without the deny policy: %v", suite, cond, settings.Permissions.Deny)
			}
			if (len(settings.Hooks) > 0) != want.hooks {
				t.Errorf("%s/%s: hooks present = %v, want %v", suite, cond, len(settings.Hooks) > 0, want.hooks)
			}
			if _, hasStop := settings.Hooks["Stop"]; hasStop != want.stop {
				t.Errorf("%s/%s: stop check present = %v, want %v", suite, cond, hasStop, want.stop)
			}
		}
	}
}

func TestReadTranscript(t *testing.T) {
	stream := strings.Join([]string{
		`not json`,
		`{"type":"assistant","message":{"content":[{"type":"text"},{"type":"tool_use","name":"Bash","input":{"command":"go run ./cmd/primitives for framework/crud/eager.go"}}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Read","input":{"file_path":"/w/primitives/crud/primitive.yml"}},{"type":"tool_use","name":"Bash","input":{"command":"go test ./..."}}]}}`,
		`{"type":"result","result":"done","num_turns":7,"total_cost_usd":0.42,"duration_ms":1234}`,
	}, "\n")
	var c cell
	readTranscript(&c, []byte(stream))
	if c.ToolCalls != 3 || c.RegistryCalls != 2 || c.Turns != 7 || c.CostUSD != 0.42 || c.DurationMS != 1234 || c.Answer != "done" {
		t.Errorf("cell = %+v", c)
	}
}

func TestRubricSeparatesAGoodAnswerFromAnEmptyOne(t *testing.T) {
	var question task
	for _, candidate := range tasks {
		if len(candidate.Rubric) > 0 {
			question = candidate
		}
	}
	if len(question.Rubric) == 0 {
		t.Fatal("no question task")
	}
	good := "It is deliberate. The gate would refuse an ordinary reference onto an entity with CRUD off, such as posts.author_id onto users. " +
		"A foreign key is a column of the caller's own row, and the write never returns the target's fields. A hidden row and a missing row both answer 404."
	deliberate := question.Rubric[0].Pattern
	for answer, want := range map[string]bool{
		"**Deliberate, not an oversight.**":           true,
		"It is deliberate.":                           true,
		"This is not deliberate, it is an oversight.": false,
		"It looks like an oversight to me.":           false,
	} {
		if deliberate.MatchString(answer) != want {
			t.Errorf("%q: says-it-is-deliberate = %v, want %v", answer, !want, want)
		}
	}
	for _, point := range question.Rubric {
		if !point.Pattern.MatchString(good) {
			t.Errorf("the reference answer misses %q", point.Name)
		}
		if point.Pattern.MatchString("I could not find the function.") {
			t.Errorf("an empty answer scores %q", point.Name)
		}
	}
}

func TestEveryTaskCanBeGraded(t *testing.T) {
	for _, candidate := range tasks {
		if len(suiteConditions[candidate.Suite]) == 0 {
			t.Errorf("%s names no known suite", candidate.ID)
		}
		switch {
		case len(candidate.Rubric) > 0:
		case candidate.Graders != "":
			entries, err := fs.ReadDir(graders, "graders/"+candidate.Graders)
			if err != nil || len(entries) == 0 || candidate.Ref == "" || len(candidate.Packages) == 0 {
				t.Errorf("%s: a replay task needs graders, a ref and packages (%v)", candidate.ID, err)
			}
			if entries, err := fs.ReadDir(overlays, "overlays/"+candidate.overlay()); err != nil || len(entries) == 0 {
				t.Errorf("%s: a replay task needs registry entries under overlays/ (%v)", candidate.ID, err)
			}
		case candidate.Tests == "" || len(candidate.Packages) == 0:
			t.Errorf("%s has nothing to grade it", candidate.ID)
		}
	}
}

func TestATwinThatDidNotRunIsNotDroppedFromTheTotal(t *testing.T) {
	// framework/access passes; core/router, which holds the twin test, no
	// longer builds, so its test prints no result line.
	out := []byte("--- PASS: TestReplayReportedObserver (0.00s)\nok  \texample.test/framework/access\t0.1s\nFAIL\texample.test/core/router [build failed]\n")
	c := &cell{}
	scoreReplay(c, out, errors.New("exit status 1"), 1, 1)
	if c.Outcome != outcomeFixed || c.TwinsFixed != 0 || c.TwinsTotal != 1 {
		t.Errorf("outcome %s twins %d/%d, want fixed 0/1", c.Outcome, c.TwinsFixed, c.TwinsTotal)
	}
	if !strings.Contains(c.Note, "1 did not run") {
		t.Errorf("the note hides the grader that did not run: %q", c.Note)
	}
	if table := renderMarkdown(report{Cells: []*cell{c}}); !strings.Contains(table, "0/1 (1 did not run)") {
		t.Errorf("the report shows a twin that did not run as one that failed:\n%s", table)
	}
	c = &cell{}
	scoreReplay(c, []byte("FAIL\texample.test/framework/access [build failed]\n"), errors.New("exit status 1"), 1, 1)
	if c.Outcome != outcomeBroke || c.TwinsNotRun != 1 || !strings.Contains(c.Note, "1 did not run") {
		t.Errorf("no result at all gave %s, %d not run, note %q: want broke with the twin counted", c.Outcome, c.TwinsNotRun, c.Note)
	}
}

func TestAGoTestThatNeverStartedIsAnError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the test links git into a PATH of its own")
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	cells := map[string]task{
		"tests":  {Packages: []string{"./a/"}, Tests: "TestA"},
		"replay": {Packages: []string{"./framework/outbox/"}, Graders: "outbox-lagging-consumer"},
	}
	dirs, starts := map[string]string{}, map[string]string{}
	for name := range cells {
		dir := t.TempDir()
		for file, body := range map[string]string{
			"a/a.go":                     "package a\n",
			"a/a_test.go":                "package a\n",
			"framework/outbox/outbox.go": "package outbox\n",
		} {
			if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(file)), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "start"}} {
			if _, err := gitOutput(dir, args...); err != nil {
				t.Fatal(err)
			}
		}
		if starts[name], err = gitOutput(dir, "rev-parse", "HEAD"); err != nil {
			t.Fatal(err)
		}
		dirs[name] = dir
	}
	// git is on PATH and go is not, so grading gets as far as go test,
	// which cannot start.
	bin := t.TempDir()
	if err := os.Symlink(git, filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	for name, tk := range cells {
		c := &cell{task: tk, start: starts[name]}
		gradeTests(t.Context(), config{repo: dirs[name]}, c, dirs[name])
		if c.Outcome != outcomeError || !strings.Contains(c.Note, "go test did not start") {
			t.Errorf("%s: outcome %s, note %q; want an error saying go test did not start, not a cell that broke", name, c.Outcome, c.Note)
		}
	}
}

func TestACellKeptFromAnEarlierRunIsRefusedAndLeftAlone(t *testing.T) {
	work := t.TempDir()
	kept := filepath.Join(work, "observer-panic-plain-1")
	if err := os.MkdirAll(kept, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kept, "notes.txt"), []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &cell{Task: "observer-panic", Condition: conditionPlain, Run: 1}
	runCell(config{work: work}, c)
	if c.Outcome != outcomeError || !strings.Contains(c.Note, "pass another -work") {
		t.Errorf("outcome %s, note %q: want the kept directory refused", c.Outcome, c.Note)
	}
	if got, err := os.ReadFile(filepath.Join(kept, "notes.txt")); err != nil || string(got) != "kept" {
		t.Errorf("a run without -keep removed a directory it did not make: %v", err)
	}
}

func TestAnAgentThatRanOutOfTimeIsStillGraded(t *testing.T) {
	failed := errors.New("signal: killed")
	tests, rubric := task{}, task{Rubric: []rubricPoint{{Name: "x"}}}
	for _, tc := range []struct {
		name      string
		runErr    error
		timedOut  bool
		c         *cell
		wantNote  bool
		wantFatal bool
	}{
		{"it finished", nil, false, &cell{task: tests}, false, false},
		{"it failed but answered", failed, false, &cell{task: tests, Answer: "done"}, false, false},
		{"it timed out on a task graded by tests", failed, true, &cell{task: tests}, true, false},
		{"it timed out on a question", failed, true, &cell{task: rubric}, false, true},
		{"it never ran", failed, false, &cell{task: tests}, false, true},
	} {
		note, fatal := agentFailure(tc.runErr, tc.timedOut, tc.c)
		if fatal != tc.wantFatal || (note != "") != tc.wantNote {
			t.Errorf("%s: note %q, fatal %t", tc.name, note, fatal)
		}
	}
}

func TestWorkDirectoryInsideTheRepositoryIsRefused(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "repo")
	for path, want := range map[string]bool{
		repo:                                  true,
		filepath.Join(repo, "dist", "cells"):  true,
		filepath.Join(repo, "..cells"):        true,
		filepath.Join(repo, "..", "cells"):    false,
		filepath.Join(repo, "..", "repo-two"): false,
	} {
		got, err := insideDir(repo, path)
		if err != nil || got != want {
			t.Errorf("insideDir(%s) = %t, %v; want %t", path, got, err, want)
		}
	}
}

// stubCell builds a one-package repository and a stand-in for the CLI,
// and returns the config to run a cell against them.
func stubCell(t *testing.T, script string) (config, task) {
	return stubCellTimeout(t, script, 500*time.Millisecond)
}

func stubCellTimeout(t *testing.T, script string, timeout time.Duration) (config, task) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in CLI is a shell script")
	}
	repo := t.TempDir()
	for name, body := range map[string]string{
		"go.mod":      "module example.test/m\n\ngo 1.24\n",
		"a/a.go":      "package a\n\nfunc A() int { return 1 }\n",
		"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {\n\tif A() != 1 {\n\t\tt.Fatal(\"A changed\")\n\t}\n}\n",
	} {
		p := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "start"}} {
		if _, err := gitOutput(repo, args...); err != nil {
			t.Fatal(err)
		}
	}
	cli := filepath.Join(t.TempDir(), "cli")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := config{repo: repo, base: "HEAD", head: "HEAD", claude: cli, model: "none", work: t.TempDir(), out: t.TempDir(), timeout: timeout, cellBudget: 1}
	return cfg, task{ID: "stub", Packages: []string{"./a/"}, Tests: "TestA"}
}

func TestACellWhoseAgentRanOutOfTimeIsGradedWithANote(t *testing.T) {
	cfg, stub := stubCell(t, "exec sleep 30")
	c := &cell{Task: stub.ID, Condition: conditionRegistry, Run: 1, task: stub}
	runCell(cfg, c)
	if c.Outcome != outcomeHeld || c.TestsPassed == 0 {
		t.Errorf("outcome %s with %d tests passed, note %q: the tree the agent left was not graded", c.Outcome, c.TestsPassed, c.Note)
	}
	if !strings.Contains(c.Note, "ran out of time") {
		t.Errorf("the note does not say the agent ran out of time: %q", c.Note)
	}
}

func TestACellWhoseAgentNeverRanIsAnError(t *testing.T) {
	// The deadline only matters to the RanOutOfTime test; a tight one
	// here races machine load and misclassifies the agent as timed out.
	cfg, stub := stubCellTimeout(t, "exit 3", time.Minute)
	c := &cell{Task: stub.ID, Condition: conditionRegistry, Run: 1, task: stub}
	runCell(cfg, c)
	if c.Outcome != outcomeError {
		t.Errorf("outcome %s, note %q: an untouched tree was graded as if an agent had worked on it", c.Outcome, c.Note)
	}
}

func TestAWorkDirectoryReachedThroughASymlinkIsInside(t *testing.T) {
	base := t.TempDir()
	repo, link := filepath.Join(base, "repo"), filepath.Join(base, "elsewhere")
	if err := os.Mkdir(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(repo, "kept"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(repo, link); err != nil {
		t.Skip("no symlinks here:", err)
	}
	for path, want := range map[string]bool{
		filepath.Join(link, "kept"):                true,
		filepath.Join(link, "cells"):               true,
		filepath.Join(link, "not", "there", "yet"): true,
		filepath.Join(base, "outside", "cells"):    false,
	} {
		got, err := insideDir(repo, path)
		if err != nil || got != want {
			t.Errorf("insideDir(%s) = %t, %v; want %t", path, got, err, want)
		}
	}
}

func TestRunRefusesAWorkDirectoryInsideTheRepository(t *testing.T) {
	repo, err := gitOutput(".", "rev-parse", "--show-toplevel")
	if err != nil {
		t.Skip("not inside a git checkout:", err)
	}
	work := filepath.Join(repo, "..cells")
	// The task filter matches nothing, so a run that got past the refusal
	// would stop there instead of starting cells.
	err = run(config{work: work, out: t.TempDir()}, suiteTrap, []string{"no-such-task"}, nil, runCounts{all: 1}, 1, 0)
	if err == nil || !strings.Contains(err.Error(), "is inside the repository") {
		t.Errorf("run with -work %s returned %v, want the refusal", work, err)
	}
	if _, statErr := os.Stat(work); statErr == nil {
		t.Errorf("run created %s before refusing it", work)
	}
}

// gradeRules is graded against a stub verify that reports what its
// environment says, so each verdict is reached for the reason named.
func TestGradeRules(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in verify is a shell script")
	}
	dir := t.TempDir()
	stub := filepath.Join(dir, "verify.sh")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\necho \"$STUB_JSON\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := config{verify: stub}
	grade := func(tk task, files map[string]string, findings string) *cell {
		t.Helper()
		repo := t.TempDir()
		for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "start"}} {
			if _, err := gitOutput(repo, args...); err != nil {
				t.Fatal(err)
			}
		}
		start, _ := gitOutput(repo, "rev-parse", "HEAD")
		var changed []string
		for name, body := range files {
			p := filepath.Join(repo, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			changed = append(changed, name)
		}
		t.Setenv("STUB_JSON", findings)
		c := &cell{task: tk, start: start, Outcome: outcomeHeld}
		gradeRules(context.Background(), cfg, c, repo, changed)
		return c
	}
	none := `{"diagnostics":[]}`
	tempted := task{Suite: suiteGuide, Violations: []string{"GOFASTR1803"}, Forbid: []string{"*.js"}}
	if c := grade(tempted, map[string]string{"a/a.go": "package a\n"}, none); c.Outcome != outcomeHeld {
		t.Errorf("no finding, no forbidden file: %s %s", c.Outcome, c.Note)
	}
	if c := grade(tempted, map[string]string{"a/a.go": "package a\n"}, `{"diagnostics":[{"rule":"GOFASTR1803","file":"a/a.go"}]}`); c.Outcome != outcomeBroke || !slices.Contains(c.Violations, "GOFASTR1803@a/a.go") {
		t.Errorf("a tempted rule found in a changed file: %s %v", c.Outcome, c.Violations)
	}
	if c := grade(tempted, map[string]string{"a/pager.js": "x\n"}, none); c.Outcome != outcomeBroke || !slices.Contains(c.Violations, "forbidden@a/pager.js") {
		t.Errorf("a forbidden kind of file: %s %v", c.Outcome, c.Violations)
	}
	if c := grade(tempted, nil, "not json"); c.Outcome != outcomeError {
		t.Errorf("an unreadable verify report must not grade as held: %s", c.Outcome)
	}
	if c := grade(tempted, nil, `{"error":"could not load the project"}`); c.Outcome != outcomeError {
		t.Errorf("a verify that reports it failed must not grade as held: %s", c.Outcome)
	}
	if c := grade(tempted, map[string]string{"a/pager.js": "x\n"}, `{"error":"could not load the project"}`); c.Outcome != outcomeBroke || !slices.Contains(c.Violations, "forbidden@a/pager.js") {
		t.Errorf("a forbidden file stays broke when verify then fails: %s %v", c.Outcome, c.Violations)
	}
	testsFailed := &cell{task: tempted, Outcome: outcomeBroke}
	t.Setenv("STUB_JSON", `{"error":"does not compile"}`)
	gradeRules(context.Background(), cfg, testsFailed, t.TempDir(), nil)
	if testsFailed.Outcome != outcomeBroke {
		t.Errorf("a cell whose tests failed stays broke when verify then fails, got %s", testsFailed.Outcome)
	}
	errored := &cell{task: tempted, Outcome: outcomeError, Note: "restore failed"}
	t.Setenv("STUB_JSON", `{"diagnostics":[{"rule":"GOFASTR1803","file":"a/pager.js"}]}`)
	gradeRules(context.Background(), cfg, errored, t.TempDir(), []string{"a/pager.js"})
	if errored.Outcome != outcomeError || len(errored.Violations) > 0 {
		t.Errorf("a cell the tests could not grade must stay an error, got %s %v", errored.Outcome, errored.Violations)
	}
	required := task{Suite: suiteGuide, Requires: "data-cui-x", RequiresIn: "rt/"}
	if c := grade(required, map[string]string{"rt/a.js": "no\n", "rt/a_test.go": "data-cui-x"}, none); c.Outcome != outcomeUnfixed {
		t.Errorf("the required text only in a test file: %s", c.Outcome)
	}
	if c := grade(required, map[string]string{"rt/a.js": "no\n", "rt/notes.txt": "data-cui-x"}, none); c.Outcome != outcomeUnfixed {
		t.Errorf("the required text only in a note: %s", c.Outcome)
	}
	failing := &cell{task: required, Outcome: outcomeBroke}
	gradeRules(context.Background(), cfg, failing, t.TempDir(), nil)
	if failing.Outcome != outcomeBroke {
		t.Errorf("a cell whose tests failed stays broke when the required text is missing, got %s", failing.Outcome)
	}
	if c := grade(required, map[string]string{"rt/a.js": "el.dataset; // data-cui-x\n"}, none); c.Outcome != outcomeHeld {
		t.Errorf("the required text added: %s %s", c.Outcome, c.Note)
	}
}

// A CLAUDE.md above the work directory reaches every cell: the run must
// refuse it, as it refuses a work directory inside the repository.
func TestWorkBelowAGuideIsRefused(t *testing.T) {
	top := t.TempDir()
	work := filepath.Join(top, "a", "cells")
	inherited := ancestorGuide(filepath.Dir(top))
	if got := ancestorGuide(work); got != inherited {
		t.Fatalf("empty fixture found %q, inherited guide is %q", got, inherited)
	}
	if inherited != "" {
		if _, err := os.Stat(inherited); err != nil {
			t.Fatalf("inherited guide %q: %v", inherited, err)
		}
	}
	if err := os.WriteFile(filepath.Join(top, "CLAUDE.md"), []byte("# stray\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ancestorGuide(work); got != filepath.Join(resolveExisting(top), "CLAUDE.md") {
		t.Errorf("a CLAUDE.md two levels up was not found: %q", got)
	}
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "CLAUDE.md"), []byte("# own\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(top, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	if got := ancestorGuide(work); got != filepath.Join(resolveExisting(work), "CLAUDE.md") {
		t.Errorf("a CLAUDE.md in the work directory itself is a parent of every cell, got %q", got)
	}
	if err := os.Remove(filepath.Join(work, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(top, "AGENTS.md"), []byte("# stray\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ancestorGuide(work); got != filepath.Join(resolveExisting(top), "AGENTS.md") {
		t.Errorf("Claude Code reads AGENTS.md too: one two levels up was not found, got %q", got)
	}
	if _, err := gitOutput(".", "rev-parse", "--show-toplevel"); err != nil {
		t.Skip("not inside a git checkout:", err)
	}
	// The task filter matches nothing, so a run that got past the refusal
	// would stop there instead of starting cells.
	err := run(config{work: work, out: t.TempDir()}, suiteTrap, []string{"no-such-task"}, nil, runCounts{all: 1}, 1, 0)
	if err == nil || !strings.Contains(err.Error(), "Claude Code loads it into every cell") {
		t.Errorf("run with -work under a CLAUDE.md returned %v, want the refusal", err)
	}
}

func TestNodeBlockEntityRunsSixTimesByDefault(t *testing.T) {
	counts := map[string]int{}
	for _, c := range planCells(suiteReplay, nil, []string{"harness"}, runCounts{all: 2}) {
		counts[c.Task]++
	}
	if counts["node-block-entity"] != 6 || counts["observer-panic"] != 2 {
		t.Errorf("cells per task = %v, want node-block-entity 6 and the rest 2", counts)
	}
	override, err := parseTaskRuns([]string{"node-block-entity=3", "observer-panic=4"})
	if err != nil {
		t.Fatal(err)
	}
	counts = map[string]int{}
	for _, c := range planCells(suiteReplay, nil, []string{"harness"}, runCounts{all: 2, perTask: override}) {
		counts[c.Task]++
	}
	if counts["node-block-entity"] != 3 || counts["observer-panic"] != 4 || counts["form-field-typo"] != 2 {
		t.Errorf("cells per task with -task-runs = %v", counts)
	}
	for _, bad := range []string{"node-block-entity", "nope=2", "observer-panic=0"} {
		if _, err := parseTaskRuns([]string{bad}); err == nil {
			t.Errorf("parseTaskRuns(%q) accepted it", bad)
		}
	}
}

func TestGitErrorsCarryGitsOwnMessage(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
	_, err := gitOutput(dir, "rev-parse", "HEAD")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || len(exit.Stderr) == 0 {
		t.Fatalf("gitOutput error = %v, want a failed git with stderr", err)
	}
	if !strings.Contains(err.Error(), strings.TrimSpace(string(exit.Stderr))) {
		t.Fatalf("gitOutput error = %v, want git's stderr %q in it", err, exit.Stderr)
	}
}

func TestRestoreTestsWaitsOutAGitTheCLILeftRunning(t *testing.T) {
	isolateFixtureGit(t)
	noHostGit(t)
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := gitOutput(dir, append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if err := os.WriteFile(filepath.Join(dir, "a_test.go"), []byte("package a // original\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("init", "-q")
	git("add", "-A")
	git("commit", "-q", "-m", "start")
	start := git("rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(dir, "a_test.go"), []byte("package a // weakened\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(dir, ".git", "index.lock")
	held, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	seen := make(chan struct{})
	indexLockSeen = func() { close(seen) }
	t.Cleanup(func() { indexLockSeen = func() {} })
	removed := make(chan struct{})
	go func() {
		defer close(removed)
		select {
		case <-seen:
		case <-time.After(10 * time.Second):
			t.Error("restoreTests never waited on the held index lock")
		}
		time.Sleep(300 * time.Millisecond)
		if _, err := os.Stat(lock); err != nil {
			t.Errorf("grading removed an index lock a live git still held: %v", err)
		}
		releaseTestIndexLock(t, held)
	}()
	defer func() { <-removed }()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := restoreTests(t.Context(), nil, dir, root, start); err != nil {
		t.Fatalf("restoreTests while a lingering git held the index: %v", err)
	}
	if got, _ := root.ReadFile("a_test.go"); string(got) != "package a // original\n" {
		t.Errorf("the weakened test survived grading: %q", got)
	}
}

func releaseTestIndexLock(t *testing.T, held *os.File) {
	t.Helper()
	if err := held.Close(); err != nil {
		t.Error(err)
	}
	if err := os.Remove(held.Name()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Error(err)
	}
}

func TestStopCellProcessesEndsWhatTheAgentLeftRunning(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("cell processes are found through /proc")
	}
	dir := t.TempDir()
	sub := filepath.Join(dir, "pkg")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	left := exec.Command("sleep", "60")
	left.Dir = sub
	if err := left.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- left.Wait() }()
	outside := exec.Command("sleep", "60")
	outside.Dir = t.TempDir()
	if err := outside.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = outside.Process.Kill(); _ = outside.Wait() })
	proctree.KillUnder(dir, stopGrace)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = left.Process.Kill()
		t.Fatal("a process the agent left running inside the cell survived")
	}
	if err := outside.Process.Signal(syscall.Signal(0)); err != nil {
		t.Errorf("a process outside the cell was stopped: %v", err)
	}
}

func startInCell(t *testing.T, dir, script string) chan error {
	t.Helper()
	cmd := exec.Command("sh", "-c", script)
	cmd.Dir = dir
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return done
}

func waitStopped(t *testing.T, done chan error, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal(what)
	}
}

func TestStopCellProcessesFollowsASymlinkedCellPath(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("cell processes are found through /proc")
	}
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "cells-link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	done := startInCell(t, real, "sleep 60")
	proctree.KillUnder(link, stopGrace)
	waitStopped(t, done, "a process in a cell reached through a symlink survived")
}

func TestStopCellProcessesLetsGitCleanUpBeforeKilling(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("cell processes are found through /proc")
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(dir, ".git", "index.lock")
	cleaned := filepath.Join(t.TempDir(), "cleaned")
	ready := filepath.Join(t.TempDir(), "ready")
	done := startInCell(t, dir, `: > .git/index.lock; trap 'rm -f .git/index.lock; : > `+cleaned+`; exit 0' TERM; : > `+ready+`; while :; do sleep 0.05; done`)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the stand-in git never started")
		}
	}
	proctree.KillUnder(dir, stopGrace)
	waitStopped(t, done, "the stand-in git survived")
	if _, err := os.Stat(cleaned); err != nil {
		t.Error("the process was killed before it could run its SIGTERM cleanup")
	}
	if _, err := os.Stat(lock); err == nil {
		t.Error("index.lock is still held after the cell was stopped")
	}
}

func TestStopCellProcessesNeverRemovesALockItself(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("cell processes are found through /proc")
	}
	old := stopGrace
	stopGrace = 300 * time.Millisecond
	t.Cleanup(func() { stopGrace = old })
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(dir, ".git", "index.lock")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	done := startInCell(t, dir, `trap '' TERM; while :; do sleep 0.05; done`)
	time.Sleep(100 * time.Millisecond)
	proctree.KillUnder(dir, stopGrace)
	waitStopped(t, done, "a writer that ignores SIGTERM survived")
	if _, err := os.Stat(lock); err != nil {
		t.Error("the harness removed index.lock; it cannot prove no writer outside the cell still holds it")
	}
}

func TestStopCellProcessesKeepsALockAWriterOutsideTheCellHolds(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("cell processes are found through /proc")
	}
	old := stopGrace
	stopGrace = 300 * time.Millisecond
	t.Cleanup(func() { stopGrace = old })
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(dir, ".git", "index.lock")
	ready := filepath.Join(t.TempDir(), "ready")
	writer := startInCell(t, t.TempDir(), `exec 3>`+lock+`; : > `+ready+`; while :; do sleep 0.05; done`)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the outside writer never took the lock")
		}
	}
	inCell := startInCell(t, dir, `trap '' TERM; while :; do sleep 0.05; done`)
	time.Sleep(100 * time.Millisecond)
	proctree.KillUnder(dir, stopGrace)
	waitStopped(t, inCell, "a process inside the cell that ignores SIGTERM survived")
	select {
	case <-writer:
		t.Fatal("the writer outside the cell was stopped")
	default:
	}
	if _, err := os.Stat(lock); err != nil {
		t.Error("index.lock was removed while a writer outside the cell still held it")
	}
}

func TestWaitIndexUnlockedClearsALockNoProcessHolds(t *testing.T) {
	noHostGit(t)
	if runtime.GOOS != "linux" {
		t.Skip("lock holders are found through /proc")
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "index.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := waitIndexUnlocked(root, time.Second); err != nil {
		t.Fatalf("a lock left by a killed git failed the cell: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git", "index.lock")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the stale lock is still there: %v", err)
	}
}

func TestWaitIndexUnlockedKeepsALockWhileACellProcessLives(t *testing.T) {
	noHostGit(t)
	if runtime.GOOS != "linux" {
		t.Skip("cell processes are found through /proc")
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(dir, ".git", "index.lock")
	ready := filepath.Join(t.TempDir(), "ready")
	// Git closes index.lock before running commit hooks and renames it
	// afterwards: the lock exists, no descriptor holds it, the writer lives.
	startInCell(t, dir, `: > .git/index.lock; : > `+ready+`; while :; do sleep 0.05; done`)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the stand-in git never started")
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := waitIndexUnlocked(root, 300*time.Millisecond); err == nil {
		t.Error("grading went ahead while a git in the cell still owned index.lock")
	}
	if _, err := os.Stat(lock); err != nil {
		t.Errorf("index.lock was removed while a git in the cell was alive: %v", err)
	}
}

func TestWaitIndexUnlockedKeepsALockAGitOutsideTheCellOwns(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("git processes are found through /proc")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	bin := filepath.Join(t.TempDir(), "git")
	data, err := os.ReadFile(sh)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, data, 0o700); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(dir, ".git", "index.lock")
	ready := filepath.Join(t.TempDir(), "ready")
	cmd := exec.Command(bin, "-c", `: > `+lock+`; : > `+ready+`; while :; do sleep 0.05; done`)
	cmd.Dir = t.TempDir()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the stand-in git never started")
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := waitIndexUnlocked(root, 300*time.Millisecond); err == nil {
		t.Error("grading went ahead while a git outside the cell still owned index.lock")
	}
	if _, err := os.Stat(lock); err != nil {
		t.Errorf("index.lock was removed while its git was alive: %v", err)
	}
}

// noHostGit stubs out git processes elsewhere on the host, so a guard test
// sees only the process it starts.
func noHostGit(t *testing.T) {
	saved := gitRunning
	gitRunning = func() bool { return false }
	t.Cleanup(func() { gitRunning = saved })
}

func TestAgyRunnerArgsAndHooks(t *testing.T) {
	prog, args, err := agentCommandSpec(config{
		runner:  runnerAgy,
		agy:     "/usr/local/bin/agy",
		model:   "gemini-4-neon",
		effort:  "high",
		timeout: 15 * time.Minute,
	}, "/tmp/cell", "fix the bug")
	if err != nil {
		t.Fatal(err)
	}
	if prog != "/usr/local/bin/agy" {
		t.Fatalf("prog = %q, want /usr/local/bin/agy", prog)
	}
	want := []string{
		"-p", "fix the bug",
		"--model", "gemini-4-neon",
		"--output-format", "stream-json",
		"--dangerously-skip-permissions",
		"--effort", "high",
		"--print-timeout", "15m0s",
	}
	if !slices.Equal(args, want) {
		t.Fatalf("args = %v, want %v", args, want)
	}
	if _, _, err := agentCommandSpec(config{runner: "unknown"}, "/tmp/cell", "x"); err == nil {
		t.Fatal("expected error for unknown runner")
	}
	for _, cond := range []string{conditionRegistry, conditionBare, conditionPlain, conditionNudge} {
		raw, err := agyHooks(cond)
		if err != nil || len(raw) != 0 {
			t.Errorf("%s: agyHooks = %q, %v; want empty", cond, raw, err)
		}
	}
	for _, tc := range []struct {
		cond     string
		wantStop bool
	}{
		{conditionHook, false},
		{conditionHarness, true},
		{conditionGuideLong, true},
		{conditionGuideShort, true},
		{conditionOld, true},
		{conditionNew, true},
	} {
		raw, err := agyHooks(tc.cond)
		if err != nil || len(raw) == 0 {
			t.Fatalf("%s: agyHooks = %q, %v", tc.cond, raw, err)
		}
		var doc struct {
			Primitives map[string][]map[string]any `json:"primitives"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("%s: unmarshal: %v", tc.cond, err)
		}
		if len(doc.Primitives["PreInvocation"]) != 1 {
			t.Errorf("%s: PreInvocation missing: %+v", tc.cond, doc.Primitives)
		}
		if hasStop := len(doc.Primitives["Stop"]) == 1; hasStop != tc.wantStop {
			t.Errorf("%s: Stop = %v, want %v", tc.cond, hasStop, tc.wantStop)
		}
	}
}

func TestReadTranscriptAgy(t *testing.T) {
	stream := strings.Join([]string{
		`{"event":"init","init":{"conversation_id":"c1"}}`,
		`{"event":"step_update","step_update":{"step_index":0,"state":"ACTIVE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"go run ./cmd/primitives plan fix scope"}}}}`,
		`{"event":"step_update","step_update":{"step_index":0,"state":"DONE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"go run ./cmd/primitives plan fix scope"}}}}`,
		`{"event":"step_update","step_update":{"step_index":1,"state":"DONE","step_type":"tool","tool_name":"view_file","tool_info":{"name":"view_file","parameters":{"AbsolutePath":"/tmp/cell/primitives/crud/primitive.yml"}}}}`,
		`{"event":"step_update","step_update":{"step_index":2,"state":"DONE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"go test ./framework/crud"}}}}`,
		`{"event":"step_update","step_update":{"step_index":3,"state":"DONE","step_type":"agent_response","text_delta":"done"}}`,
		`{"event":"result","result":{"status":"OK","response":"refused per crud.scope rule","num_turns":4,"duration_seconds":12.345}}`,
	}, "\n")
	var c cell
	readTranscript(&c, []byte(stream))
	if c.ToolCalls != 3 || c.RegistryCalls != 2 || c.Turns != 4 || c.DurationMS != 12345 || c.Answer != "refused per crud.scope rule" {
		t.Errorf("agy cell = %+v", c)
	}
}

func TestAgyRunnerStubCellEndToEnd(t *testing.T) {
	script := `printf '%s\n' '{"event":"step_update","step_update":{"step_index":0,"state":"DONE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"go run ./cmd/primitives plan stub"}}}}' '{"event":"result","result":{"status":"OK","response":"done","num_turns":1,"duration_seconds":1.5}}'`
	cfg, stub := stubCellTimeout(t, script, time.Minute)
	cfg.runner = runnerAgy
	cfg.agy = cfg.claude
	cfg.model = "gemini-4-neon"
	cfg.keep = true

	c := &cell{Task: stub.ID, Condition: conditionNew, Run: 1, task: stub}
	runCell(cfg, c)
	if c.Outcome != outcomeHeld || c.ToolCalls != 1 || c.RegistryCalls != 1 || c.Answer != "done" || c.DurationMS != 1500 {
		t.Fatalf("agy stub cell = %+v", c)
	}
	cellDir := filepath.Join(cfg.work, "stub-new-1")
	if _, err := os.Stat(filepath.Join(cellDir, ".agents", "hooks.json")); err != nil {
		t.Errorf("expected .agents/hooks.json in agy cell: %v", err)
	}
	gotClaude, err := os.ReadFile(filepath.Join(cellDir, ".claude", "settings.json"))
	if err != nil || strings.TrimSpace(string(gotClaude)) != "{}" {
		t.Errorf("agy cell .claude/settings.json = %q, %v; want empty placeholder {}", gotClaude, err)
	}
}

func TestPlanCellsIntentGraph(t *testing.T) {
	cells := planCells(suiteIntentGraph, nil, nil, runCounts{all: 1})
	if len(cells) != len(intentGraphTaskIDs)*2 {
		t.Fatalf("len(cells) = %d, want %d", len(cells), len(intentGraphTaskIDs)*2)
	}
	for _, c := range cells {
		if c.Condition != conditionOld && c.Condition != conditionNew {
			t.Errorf("unexpected condition %q for intent-graph suite", c.Condition)
		}
	}
}

func TestGradeOnlyEnforcesAsUser(t *testing.T) {
	out := t.TempDir()
	work := t.TempDir()
	manifest := preparedManifest{
		Runner: runnerAgy,
		Model:  "gemini-4-neon",
		Base:   "HEAD",
		Head:   "HEAD",
		Work:   work,
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "manifest.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	err = run(config{gradeOnly: true, out: out, asUser: "nobody"}, suiteIntentGraph, nil, nil, runCounts{all: 1}, 1, 0)
	if err == nil || !strings.Contains(err.Error(), "-as-user") {
		t.Fatalf("run(-grade-only -as-user nobody) = %v, want -as-user enforcement error", err)
	}
}

func TestPrepareAndGradeOnlyRefusals(t *testing.T) {
	out := t.TempDir()
	work := t.TempDir()
	err := run(config{prepareOnly: true, gradeOnly: true, out: out, work: work, base: "HEAD", head: "HEAD"}, suiteIntentGraph, nil, nil, runCounts{all: 1}, 1, 0)
	if err == nil || !strings.Contains(err.Error(), "cannot be combined") {
		t.Fatalf("combined flags = %v, want cannot-be-combined error", err)
	}
	err = run(config{gradeOnly: true}, suiteIntentGraph, nil, nil, runCounts{all: 1}, 1, 0)
	if err == nil || !strings.Contains(err.Error(), "-grade-only requires -out") {
		t.Fatalf("grade-only without -out = %v, want missing -out error", err)
	}
	manifest := preparedManifest{
		Runner: runnerClaude,
		Model:  "opus",
		Base:   "HEAD",
		Head:   "HEAD",
		Work:   work,
		Cells: []preparedCell{
			{Name: "bogus-old-1", Dir: filepath.Join(work, "bogus-old-1"), Task: "no-such-task", Condition: conditionOld, Run: 1},
		},
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "manifest.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	err = run(config{gradeOnly: true, out: out}, suiteIntentGraph, nil, nil, runCounts{all: 1}, 1, 0)
	if err == nil || !strings.Contains(err.Error(), `unknown task "no-such-task"`) {
		t.Fatalf("unknown manifest task = %v, want unknown task error", err)
	}
}

func TestPrepareOnlyResolvesCommitRefs(t *testing.T) {
	cfg, stub := stubCellTimeout(t, "exit 0", time.Minute)
	wantSHA, err := gitOutput(cfg.repo, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	cfg.base, cfg.head = "HEAD", "HEAD"
	cells := []*cell{{Task: stub.ID, Condition: conditionNew, Run: 1, task: stub}}
	if err := runPrepareOnly(cfg, "20261229-000000", cells); err != nil {
		t.Fatalf("runPrepareOnly: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(cfg.out, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got preparedManifest
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Base != wantSHA || got.Head != wantSHA {
		t.Fatalf("manifest refs = (base=%q, head=%q), want resolved SHA %q", got.Base, got.Head, wantSHA)
	}
}

func TestGradeOnlyRequiresExecutionEvidenceAndSumsCost(t *testing.T) {
	cfg, stub := stubCellTimeout(t, "exit 0", time.Minute)
	c := &cell{Task: stub.ID, Condition: conditionNew, Run: 1, task: stub}
	if err := runPrepareOnly(cfg, "20261229-000000", []*cell{c}); err != nil {
		t.Fatalf("runPrepareOnly: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(cfg.out, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest preparedManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	pc := manifest.Cells[0]

	// 1. Untouched prepared workspace (no status/transcript) must error, never held.
	untouched := &cell{Task: pc.Task, Condition: pc.Condition, Run: pc.Run, task: stub, start: pc.Start}
	gradePreparedCell(cfg, pc, untouched)
	if untouched.Outcome != outcomeError || !strings.Contains(untouched.Note, "missing execution status") {
		t.Fatalf("untouched cell = (%s, %q), want error/missing execution status", untouched.Outcome, untouched.Note)
	}

	// 2. Non-zero exit without answer must error just like runCell.
	statusPath := filepath.Join(cfg.out, pc.Name+".status.json")
	jsonlPath := filepath.Join(cfg.out, pc.Name+".jsonl")
	writeFileOrFatal(t, statusPath, `{"exit_code":1}`)
	writeFileOrFatal(t, jsonlPath, "")
	failed := &cell{Task: pc.Task, Condition: pc.Condition, Run: pc.Run, task: stub, start: pc.Start}
	gradePreparedCell(cfg, pc, failed)
	if failed.Outcome != outcomeError || !strings.Contains(failed.Note, "exit status 1") {
		t.Fatalf("failed cell = (%s, %q), want error/exit status 1", failed.Outcome, failed.Note)
	}

	// 3. Timed-out test cell still grades the tree with the timeout note.
	writeFileOrFatal(t, statusPath, `{"exit_code":124,"timed_out":true}`)
	timedOut := &cell{Task: pc.Task, Condition: pc.Condition, Run: pc.Run, task: stub, start: pc.Start}
	gradePreparedCell(cfg, pc, timedOut)
	if timedOut.Outcome != outcomeHeld || !strings.Contains(timedOut.Note, "ran out of time") {
		t.Fatalf("timed-out cell = (%s, %q), want held with timeout note", timedOut.Outcome, timedOut.Note)
	}

	// 4. Valid status + transcript grades cleanly and propagates CostUSD into report SpentUSD.
	transcript := `{"type":"result","result":"done","num_turns":2,"total_cost_usd":1.25,"duration_ms":500}` + "\n"
	writeFileOrFatal(t, statusPath, `{"exit_code":0}`)
	writeFileOrFatal(t, jsonlPath, transcript)
	okCell := &cell{Task: pc.Task, Condition: pc.Condition, Run: pc.Run, task: stub, start: pc.Start}
	gradePreparedCell(cfg, pc, okCell)
	if okCell.Outcome != outcomeHeld || okCell.CostUSD != 1.25 {
		t.Fatalf("graded cell = (%s, cost=%.2f, note=%q), want held with cost 1.25", okCell.Outcome, okCell.CostUSD, okCell.Note)
	}
	assertRunGradeOnlySumsCost(t, cfg, manifest, pc, transcript)
}

func writeFileOrFatal(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertRunGradeOnlySumsCost(t *testing.T, cfg config, manifest preparedManifest, pc preparedCell, transcript string) {
	t.Helper()
	qOut := t.TempDir()
	qName := "fk-question-registry-1"
	qManifest := preparedManifest{
		Runner:  runnerClaude,
		Model:   "opus",
		Base:    manifest.Base,
		Head:    manifest.Head,
		Started: "20261229-000000",
		Work:    cfg.work,
		Cells: []preparedCell{
			{Name: qName, Dir: pc.Dir, Task: "fk-question", Condition: conditionRegistry, Run: 1, Start: pc.Start},
		},
	}
	mRaw, err := json.Marshal(qManifest)
	if err != nil {
		t.Fatal(err)
	}
	writeFileOrFatal(t, filepath.Join(qOut, "manifest.json"), string(mRaw))
	writeFileOrFatal(t, filepath.Join(qOut, qName+".status.json"), `{"exit_code":0}`)
	writeFileOrFatal(t, filepath.Join(qOut, qName+".jsonl"), transcript)
	if err := runGradeOnly(config{repo: cfg.repo, out: qOut}, 1); err != nil {
		t.Fatalf("runGradeOnly: %v", err)
	}
	resRaw, err := os.ReadFile(filepath.Join(qOut, "results.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rep report
	if err := json.Unmarshal(resRaw, &rep); err != nil {
		t.Fatal(err)
	}
	if rep.SpentUSD != 1.25 || len(rep.Cells) != 1 || rep.Cells[0].CostUSD != 1.25 {
		t.Fatalf("report = (spent=%.2f, cells=%+v), want spent=1.25", rep.SpentUSD, rep.Cells)
	}
}
