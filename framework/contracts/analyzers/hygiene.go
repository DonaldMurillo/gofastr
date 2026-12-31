package analyzers

import (
	"fmt"
	"go/ast"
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
	out = append(out, scanCheckedInDotDirs(p.Root)...)
	return out
}

// scanCheckedInDotDirs inspects checked-in CI configuration under .github that
// sourcewalk.Walk skips via its dot-directory exclusion invariant.
func scanCheckedInDotDirs(root string) []contracts.Diagnostic {
	ghDir := filepath.Join(root, ".github")
	if info, err := os.Stat(ghDir); err != nil || !info.IsDir() {
		return nil
	}
	var out []contracts.Diagnostic
	_ = filepath.WalkDir(ghDir, func(full string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		out = append(out, scanRepoTreeFile(root, full, d.Name())...)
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
	return name == "testdata" || name == "evals"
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
	case ".md", ".sh", ".yml", ".yaml", ".toml", ".html", ".json":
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
		file, ok := p.AST(f.Rel)
		if !ok {
			continue
		}
		if fileConfiguresProxyTrust(file) {
			return "", 0
		}
		if authFile == "" {
			if line := fileAuthWiringLine(p, file); line > 0 {
				authFile, authLine = f.Rel, line
			}
		}
	}
	return authFile, authLine
}

func fileConfiguresProxyTrust(file *ast.File) bool {
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		if found || n == nil {
			return false
		}
		if isProxyTrustNode(n) {
			found = true
			return false
		}
		return true
	})
	return found
}

func isProxyTrustNode(n ast.Node) bool {
	switch x := n.(type) {
	case *ast.KeyValueExpr:
		id, ok := x.Key.(*ast.Ident)
		return ok && id.Name == "TrustedProxies"
	case *ast.SelectorExpr:
		return x.Sel.Name == "TrustedProxies"
	case *ast.CallExpr:
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
			return sel.Sel.Name == "WithTrustedProxies"
		}
		id, ok := x.Fun.(*ast.Ident)
		return ok && id.Name == "WithTrustedProxies"
	default:
		return false
	}
}

func authImportAlias(file *ast.File) string {
	for _, imp := range file.Imports {
		path := strings.Trim(imp.Path.Value, "\"")
		if path != "github.com/DonaldMurillo/gofastr/battery/auth" && !strings.HasSuffix(path, "/battery/auth") {
			continue
		}
		if imp.Name != nil {
			if imp.Name.Name == "_" {
				continue
			}
			return imp.Name.Name
		}
		return "auth"
	}
	return ""
}

func fileAuthWiringLine(p *contracts.Pass, file *ast.File) int {
	alias := authImportAlias(file)
	if alias == "" {
		return 0
	}
	line := 0
	ast.Inspect(file, func(n ast.Node) bool {
		if line > 0 || n == nil {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok || !isAuthWiringCall(call.Fun, alias) {
			return true
		}
		line = p.Position(call.Pos()).Line
		return false
	})
	return line
}

func isAuthWiringCall(fun ast.Expr, alias string) bool {
	sel, ok := fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	if sel.Sel.Name == "WithBFFPosture" {
		return true
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == alias && (sel.Sel.Name == "New" || sel.Sel.Name == "SessionMiddleware")
}
