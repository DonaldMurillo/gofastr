package contracts

import (
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func writeTemp(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func mustPass(t *testing.T, dir string, cfg *Config) *Pass {
	t.Helper()
	p, err := NewPass(dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func mustRule(t *testing.T, id string) Rule {
	t.Helper()
	r, ok := LookupRule(id)
	if !ok {
		t.Fatalf("rule %s missing from catalog", id)
	}
	return r
}

func mustLoadSettings(t *testing.T, yml string) *Config {
	t.Helper()
	dir := t.TempDir()
	writeTemp(t, dir, "gofastr.settings.yml", yml)
	cfg, err := LoadConfig(dir, "")
	if err != nil {
		t.Fatalf("LoadConfig(%q): %v", yml, err)
	}
	return cfg
}

func mustRejectSettings(t *testing.T, yml, wantSub string) {
	t.Helper()
	dir := t.TempDir()
	writeTemp(t, dir, "gofastr.settings.yml", yml)
	_, err := LoadConfig(dir, "")
	if err == nil || (wantSub != "" && !strings.Contains(err.Error(), wantSub)) {
		t.Fatalf("LoadConfig(%q) err = %v, want substring %q", yml, err, wantSub)
	}
}

func probePass(t *testing.T, files map[string]string) (*Pass, *suppressionSet) {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		writeTemp(t, dir, name, body)
	}
	p := mustPass(t, dir, DefaultConfig())
	return p, collectSuppressions(p)
}

func diag(rule, file string) Diagnostic { return Diagnostic{RuleID: rule, File: file, Line: 1} }

func gitRunner(t *testing.T, dir string) func(...string) {
	t.Helper()
	return func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

func sweepGitRepo(t *testing.T) (string, func(...string)) {
	t.Helper()
	dir := t.TempDir()
	git := gitRunner(t, dir)
	git("init", "-q", "-b", "main", ".")
	git("config", "user.email", "t@example.com")
	git("config", "user.name", "t")
	writeTemp(t, dir, "base.go", "package a\n")
	git("add", "-A")
	git("commit", "-qm", "base")
	return dir, git
}

func restrictPassFixture(t *testing.T, path string, mode fs.FileMode) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires Unix permissions and a non-root user")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(path, info.Mode().Perm()); err != nil {
			t.Error(err)
		}
	})
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func registerTempAnalyzer(t *testing.T, a *Analyzer) {
	t.Helper()
	Register(a)
	t.Cleanup(func() {
		analyzerMu.Lock()
		delete(analyzers, a.Name)
		analyzerMu.Unlock()
	})
}

var registerOnce sync.Once

func registerTripAnalyzer() {
	registerOnce.Do(func() {
		Register(&Analyzer{
			Name: "test-trip", Doc: "emits GOFASTR1403 on every line containing trip()",
			Rules: []string{RuleHTMLConcat},
			Run: func(p *Pass) ([]Diagnostic, error) {
				var ds []Diagnostic
				for _, f := range p.Files() {
					for i, line := range p.Lines(f.Rel) {
						if strings.Contains(line, "trip()") {
							ds = append(ds, Diagnostic{RuleID: RuleHTMLConcat, File: f.Rel, Line: i + 1, Message: "tripped"})
						}
					}
				}
				return ds, nil
			},
		})
	})
}

func tripRun(t *testing.T, source string) *Report {
	t.Helper()
	return tripRunFiles(t, map[string]string{"a.go": source}, nil)
}

func tripRunFiles(t *testing.T, files map[string]string, mutateCfg func(*Config)) *Report {
	t.Helper()
	registerTripAnalyzer()
	dir := t.TempDir()
	for name, body := range files {
		writeTemp(t, dir, name, body)
	}
	cfg, err := LoadConfig(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if mutateCfg != nil {
		mutateCfg(cfg)
	}
	report, err := Run(mustPass(t, dir, cfg), RunOptions{Analyzers: []string{"test-trip"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Errors) > 0 {
		t.Fatalf("analyzer errors: %v", report.Errors)
	}
	return report
}

func assertContainsAll(t *testing.T, text string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("output missing %q:\n%s", want, text)
		}
	}
}

func mustUnmarshalJSON(t *testing.T, data []byte, dst any) {
	t.Helper()
	if err := json.Unmarshal(data, dst); err != nil {
		t.Fatal(err)
	}
}

func relPaths(fs []SourceFile) []string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = f.Rel
	}
	return out
}

func sweepValidRule(id string) Rule {
	return Rule{
		ID: id, Slug: "data/sweep-" + strings.ToLower(id), Title: "t", Capability: CapData,
		Severity: SeverityWarn, Summary: "s", Why: "w", Fix: "f", Doc: "entity-declarations",
		Examples: []Example{{Bad: "b", Good: "g"}},
	}
}
