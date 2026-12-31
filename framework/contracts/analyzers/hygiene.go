package analyzers

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/internal/repohygiene"
	"github.com/DonaldMurillo/gofastr/internal/sourcewalk"
)

func init() {
	contracts.Register(&contracts.Analyzer{
		Name: "hygiene",
		Doc:  "Repository hygiene: conflict markers (GOFASTR2203), process-artifact markdown (GOFASTR2204), test-file sprawl (GOFASTR2205), local machine path leaks (GOFASTR2206), empty Makefile test recipes (GOFASTR1112), and deploy proxy trust (GOFASTR1420).",
		Rules: []string{
			contracts.RuleEmptyTestRecipe,
			contracts.RuleDeployMissingProxyTrust,
			contracts.RuleConflictMarker,
			contracts.RuleProcessArtifactMarkdown,
			contracts.RuleTestFileSprawl,
			contracts.RuleLocalPathLeak,
		},
		Run: runHygiene,
	})
}

func runHygiene(p *contracts.Pass) ([]contracts.Diagnostic, error) {
	var out []contracts.Diagnostic
	out = append(out, checkPassSourceHygiene(p)...)
	out = append(out, checkTestFileSprawl(p)...)
	if !p.Scoped() {
		out = append(out, checkRepoTreeHygiene(p)...)
		out = append(out, checkEmptyMakefileTest(p)...)
		out = append(out, checkDeployProxyTrust(p)...)
	}
	return out, nil
}

func checkPassSourceHygiene(p *contracts.Pass) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	seen := map[string]bool{}
	groups := []struct {
		files     []contracts.SourceFile
		checkLeak bool
	}{
		{p.AppFiles(), true},
		{p.TestFiles(), false},
		{p.StyleFiles(), true},
		{p.ScriptFiles(), true},
	}
	for _, g := range groups {
		for _, f := range g.files {
			if seen[f.Rel] {
				continue
			}
			seen[f.Rel] = true
			out = append(out, scanPassSourceFile(p, f, g.checkLeak)...)
		}
	}
	return out
}

func scanPassSourceFile(p *contracts.Pass, f contracts.SourceFile, checkLeak bool) []contracts.Diagnostic {
	src, ok := p.Source(f.Rel)
	if !ok {
		return nil
	}
	out := conflictDiagnostics(f.Rel, src, "merge conflict marker left in source")
	if !checkLeak || f.IsTest || f.IsGenerated || isHygieneFixturePath(f.Rel) {
		return out
	}
	return append(out, leakDiagnostics(f.Rel, src, false, "source")...)
}

func conflictDiagnostics(rel string, body []byte, msg string) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, line := range repohygiene.ConflictMarkerLines(rel, body) {
		out = append(out, contracts.Diagnostic{
			RuleID:  contracts.RuleConflictMarker,
			File:    rel,
			Line:    line,
			Column:  1,
			Message: msg,
		})
	}
	return out
}

func leakDiagnostics(rel string, body []byte, honorInline bool, label string) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, hit := range repohygiene.LocalPathLeaks(body, honorInline) {
		out = append(out, contracts.Diagnostic{
			RuleID:  contracts.RuleLocalPathLeak,
			File:    rel,
			Line:    hit.Line,
			Column:  1,
			Message: fmt.Sprintf("%s contains %s", label, hit.Kind),
		})
	}
	return out
}

func checkTestFileSprawl(p *contracts.Pass) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, f := range p.TestFiles() {
		if repohygiene.IsSprawlTestFileName(f.Rel) {
			out = append(out, contracts.Diagnostic{
				RuleID:  contracts.RuleTestFileSprawl,
				File:    f.Rel,
				Line:    1,
				Column:  1,
				Message: fmt.Sprintf("ad-hoc phase/wave/round/hotfix test file %q; append to an existing domain *_test.go suite", filepath.Base(f.Rel)),
			})
		}
	}
	return out
}

func checkRepoTreeHygiene(p *contracts.Pass) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	_ = sourcewalk.Walk(p.Root, func(full string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if full != p.Root && isHygieneSkipDir(d.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		out = append(out, scanRepoTreeFile(p.Root, full, d.Name())...)
		return nil
	})
	return out
}

func scanRepoTreeFile(root, full, name string) []contracts.Diagnostic {
	rel, err := filepath.Rel(root, full)
	if err != nil {
		return nil
	}
	rel = filepath.ToSlash(rel)
	var out []contracts.Diagnostic
	if repohygiene.IsProcessArtifactMarkdown(name) {
		out = append(out, contracts.Diagnostic{
			RuleID:  contracts.RuleProcessArtifactMarkdown,
			File:    rel,
			Line:    1,
			Column:  1,
			Message: fmt.Sprintf("all-caps process artifact markdown %q should not be committed; move lasting rules into primitives/", rel),
		})
	}
	if !isExtraHygieneTextFile(rel) {
		return out
	}
	body, err := os.ReadFile(full)
	if err != nil {
		return out
	}
	out = append(out, conflictDiagnostics(rel, body, "merge conflict marker left in "+rel)...)
	if !isHygieneFixturePath(rel) {
		out = append(out, leakDiagnostics(rel, body, true, rel)...)
	}
	return out
}

func isHygieneSkipDir(name string) bool {
	switch name {
	case ".git", "vendor", "node_modules", "dist", "bin", "build", "tmp", "testdata", "evals":
		return true
	}
	return strings.HasPrefix(name, ".")
}

func isHygieneFixturePath(rel string) bool {
	return strings.Contains(rel, "/testdata/") || strings.HasPrefix(rel, "testdata/") ||
		strings.Contains(rel, "/evals/") || strings.HasPrefix(rel, "evals/")
}

func isExtraHygieneTextFile(rel string) bool {
	base := filepath.Base(rel)
	switch base {
	case "Makefile", "Dockerfile", "go.mod":
		return true
	}
	switch strings.ToLower(filepath.Ext(rel)) {
	case ".md", ".sh", ".yml", ".yaml", ".toml", ".html":
		return true
	default:
		return false
	}
}

func checkEmptyMakefileTest(p *contracts.Pass) []contracts.Diagnostic {
	body, err := os.ReadFile(filepath.Join(p.Root, "Makefile"))
	if err != nil {
		return nil
	}
	line := repohygiene.EmptyMakefileTestLine(body)
	if line == 0 {
		return nil
	}
	return []contracts.Diagnostic{{
		RuleID:  contracts.RuleEmptyTestRecipe,
		File:    "Makefile",
		Line:    line,
		Column:  1,
		Message: "Makefile `test:` target runs no executable test command (empty or echo-only recipe)",
	}}
}

func checkDeployProxyTrust(p *contracts.Pass) []contracts.Diagnostic {
	manifest := findDeployArtifact(p.Root)
	if manifest == "" {
		return nil
	}
	authFile, authLine := findAuthWiringWithoutProxyTrust(p)
	if authFile == "" {
		return nil
	}
	return []contracts.Diagnostic{{
		RuleID:  contracts.RuleDeployMissingProxyTrust,
		File:    authFile,
		Line:    authLine,
		Column:  1,
		Message: fmt.Sprintf("deploy manifest %s exists alongside battery/auth, but TrustedProxies is not configured", manifest),
		Evidence: map[string]string{
			"manifest": manifest,
		},
	}}
}

func findDeployArtifact(root string) string {
	for _, name := range repohygiene.DeployArtifacts {
		if info, err := os.Stat(filepath.Join(root, name)); err == nil && info.Mode().IsRegular() {
			return name
		}
	}
	return ""
}

func findAuthWiringWithoutProxyTrust(p *contracts.Pass) (string, int) {
	var authFile string
	var authLine int
	for _, f := range p.AppFiles() {
		if frameworkSource(p, f.Rel) {
			continue
		}
		src, ok := p.Source(f.Rel)
		if !ok {
			continue
		}
		text := string(src)
		if strings.Contains(text, "TrustedProxies") || strings.Contains(text, "WithTrustedProxies") {
			return "", 0
		}
		if authFile == "" && strings.Contains(text, "battery/auth") {
			if line := findAuthCallLine(text); line > 0 {
				authFile, authLine = f.Rel, line
			}
		}
	}
	return authFile, authLine
}

func findAuthCallLine(src string) int {
	for i, line := range strings.Split(src, "\n") {
		if strings.Contains(line, "auth.New(") || strings.Contains(line, "SessionMiddleware(") || strings.Contains(line, "WithBFFPosture(") {
			return i + 1
		}
	}
	return 0
}
