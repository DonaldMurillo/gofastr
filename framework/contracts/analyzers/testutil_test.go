package analyzers_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
	_ "github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
)

const testGoMod = "module example.com/app\n\ngo 1.26\n"

// fixture builds a throwaway module from a file map and runs every analyzer over it.
func fixture(t *testing.T, files map[string]string) []contracts.Diagnostic {
	t.Helper()
	return fixtureWith(t, contracts.DefaultConfig(), contracts.RunOptions{}, files)
}

func fixture1(t *testing.T, name, body string) []contracts.Diagnostic {
	t.Helper()
	return fixture(t, map[string]string{name: body})
}

func fixtureWith(t *testing.T, cfg *contracts.Config, opts contracts.RunOptions, files map[string]string) []contracts.Diagnostic {
	t.Helper()
	if _, ok := files["go.mod"]; !ok {
		cp := make(map[string]string, len(files)+1)
		for k, v := range files {
			cp[k] = v
		}
		cp["go.mod"] = testGoMod
		files = cp
	}
	dir := t.TempDir()
	seedFixture(t, dir, files)
	return runFixtureWith(t, dir, cfg, opts)
}

func fixtureRoot(t *testing.T, rootRel string, files map[string]string) []contracts.Diagnostic {
	t.Helper()
	dir := t.TempDir()
	seedFixture(t, dir, files)
	return runFixtureWith(t, filepath.Join(dir, rootRel), contracts.DefaultConfig(), contracts.RunOptions{})
}

func seedFixture(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func runFixture(t *testing.T, root string) []contracts.Diagnostic {
	t.Helper()
	return runFixtureWith(t, root, contracts.DefaultConfig(), contracts.RunOptions{})
}

func runFixtureWith(t *testing.T, root string, cfg *contracts.Config, opts contracts.RunOptions) []contracts.Diagnostic {
	t.Helper()
	pass, err := contracts.NewPass(root, cfg)
	if err != nil {
		t.Fatal(err)
	}
	report, err := contracts.Run(pass, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Errors) > 0 {
		t.Fatalf("analyzer errors: %v", report.Errors)
	}
	return report.Diagnostics
}

func rules(ds []contracts.Diagnostic) map[string]int {
	out := map[string]int{}
	for _, d := range ds {
		out[d.RuleID]++
	}
	return out
}

func countRule(t *testing.T, ds []contracts.Diagnostic, rule string) []contracts.Diagnostic {
	t.Helper()
	var out []contracts.Diagnostic
	for _, d := range ds {
		if d.RuleID == rule {
			out = append(out, d)
		}
	}
	return out
}

func assertHas(t *testing.T, ds []contracts.Diagnostic, ruleID string) contracts.Diagnostic {
	t.Helper()
	for _, d := range ds {
		if d.RuleID == ruleID {
			return d
		}
	}
	t.Fatalf("expected %s; got %v", ruleID, rules(ds))
	return contracts.Diagnostic{}
}

func assertNot(t *testing.T, ds []contracts.Diagnostic, ruleID, why string) {
	t.Helper()
	for _, d := range ds {
		if d.RuleID == ruleID {
			t.Fatalf("false positive %s at %s (%s): %s", ruleID, d.Location(), why, d.Message)
		}
	}
}

func assertOne(t *testing.T, ds []contracts.Diagnostic, ruleID string, wantSubs ...string) contracts.Diagnostic {
	t.Helper()
	hs := countRule(t, ds, ruleID)
	if len(hs) != 1 {
		t.Fatalf("want 1 %s, got %d: %v", ruleID, len(hs), hs)
	}
	for _, sub := range wantSubs {
		if !strings.Contains(hs[0].Message, sub) {
			t.Errorf("%s message %q missing %q", ruleID, hs[0].Message, sub)
		}
	}
	return hs[0]
}

func assertCount(t *testing.T, ds []contracts.Diagnostic, ruleID string, want int) []contracts.Diagnostic {
	t.Helper()
	hs := countRule(t, ds, ruleID)
	if len(hs) != want {
		t.Fatalf("want %d %s, got %d: %v", want, ruleID, len(hs), hs)
	}
	return hs
}

func ruleLines(t *testing.T, ruleID, src string) []int {
	t.Helper()
	return ruleLinesNamed(t, ruleID, "main.go", src, contracts.RunOptions{})
}

func ruleLinesNamed(t *testing.T, ruleID, file, src string, opts contracts.RunOptions) []int {
	t.Helper()
	ds := fixtureWith(t, contracts.DefaultConfig(), opts, map[string]string{file: src})
	var lines []int
	for _, d := range ds {
		if d.RuleID == ruleID && d.File == file {
			lines = append(lines, d.Line)
		}
	}
	slices.Sort(lines)
	return lines
}

func diagLines(ds []contracts.Diagnostic) []int {
	out := make([]int, len(ds))
	for i, d := range ds {
		out[i] = d.Line
	}
	return out
}

func lineOf(src, needle string) int {
	idx := strings.Index(src, needle)
	if idx < 0 {
		return -1
	}
	return strings.Count(src[:idx], "\n") + 1
}

func mergeFiles(maps ...map[string]string) map[string]string {
	out := map[string]string{}
	for _, m := range maps {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}
