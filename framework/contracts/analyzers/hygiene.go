package analyzers

import (
	"errors"
	"fmt"
	"go/ast"
	"go/token"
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
	if p.Scoped() {
		return out, nil
	}
	treeDiags, treeErr := checkRepoTreeHygiene(p)
	out = append(out, treeDiags...)
	makeDiags, makeErr := checkEmptyMakefileTest(p)
	out = append(out, makeDiags...)
	out = append(out, checkDeployProxyTrust(p)...)
	return out, errors.Join(treeErr, makeErr)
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
	for _, hit := range repohygiene.LocalPathLeaks(rel, body, honorInline) {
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

func checkRepoTreeHygiene(p *contracts.Pass) ([]contracts.Diagnostic, error) {
	out, errs := walkHygieneDir(p.Root, p.Root)
	dotOut, dotErrs := scanCheckedInDotDirs(p.Root)
	return append(out, dotOut...), errors.Join(append(errs, dotErrs...)...)
}

// scanCheckedInDotDirs inspects checked-in CI configuration under .github while
// reusing sourcewalk.Walk so nested dependencies (e.g. node_modules) and dot
// directories remain excluded.
func scanCheckedInDotDirs(root string) ([]contracts.Diagnostic, []error) {
	ghDir := filepath.Join(root, ".github")
	if info, err := os.Stat(ghDir); err != nil || !info.IsDir() {
		return nil, nil
	}
	return walkHygieneDir(root, ghDir)
}

func walkHygieneDir(repoRoot, walkRoot string) ([]contracts.Diagnostic, []error) {
	var out []contracts.Diagnostic
	var errs []error
	_ = sourcewalk.Walk(walkRoot, func(full string, d fs.DirEntry, err error) error {
		if err != nil {
			errs = appendHygieneWalkErr(errs, repoRoot, full, err)
			return skipHygieneDir(d)
		}
		if d.IsDir() {
			if full != walkRoot && isHygieneSkipDir(d.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		diags, fileErr := scanRepoTreeFile(repoRoot, full, d.Name())
		out = append(out, diags...)
		if fileErr != nil {
			errs = append(errs, fileErr)
		}
		return nil
	})
	return out, errs
}

func appendHygieneWalkErr(errs []error, repoRoot, full string, err error) []error {
	if errors.Is(err, fs.ErrNotExist) {
		return errs
	}
	return append(errs, fmt.Errorf("walk %s: %w", hygieneRelPath(repoRoot, full), err))
}

func skipHygieneDir(d fs.DirEntry) error {
	if d != nil && d.IsDir() {
		return fs.SkipDir
	}
	return nil
}

func hygieneRelPath(root, full string) string {
	rel, err := filepath.Rel(root, full)
	if err != nil {
		return filepath.ToSlash(full)
	}
	return filepath.ToSlash(rel)
}

func scanRepoTreeFile(root, full, name string) ([]contracts.Diagnostic, error) {
	rel := hygieneRelPath(root, full)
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
		return out, nil
	}
	body, err := os.ReadFile(full)
	if err != nil {
		return out, fmt.Errorf("read %s: %w", rel, err)
	}
	out = append(out, conflictDiagnostics(rel, body, "merge conflict marker left in "+rel)...)
	if !isHygieneFixturePath(rel) {
		out = append(out, leakDiagnostics(rel, body, true, rel)...)
	}
	return out, nil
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

func checkEmptyMakefileTest(p *contracts.Pass) ([]contracts.Diagnostic, error) {
	body, err := os.ReadFile(filepath.Join(p.Root, "Makefile"))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read Makefile: %w", err)
	}
	line := repohygiene.EmptyMakefileTestLine(body)
	if line == 0 {
		return nil, nil
	}
	return []contracts.Diagnostic{{
		RuleID:  contracts.RuleEmptyTestRecipe,
		File:    "Makefile",
		Line:    line,
		Column:  1,
		Message: "Makefile `test:` target runs no executable test command (empty or echo-only recipe)",
	}}, nil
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

type proxyImportAliases struct {
	framework  string
	uihost     string
	island     string
	middleware string
}

func (a proxyImportAliases) empty() bool {
	return a.framework == "" && a.uihost == "" && a.island == "" && a.middleware == ""
}

func findProxyImportAliases(file *ast.File) proxyImportAliases {
	var aliases proxyImportAliases
	for _, imp := range file.Imports {
		if imp.Name != nil && imp.Name.Name == "_" {
			continue
		}
		path := strings.Trim(imp.Path.Value, "\"")
		name := importAliasName(imp, path)
		switch {
		case path == "github.com/DonaldMurillo/gofastr/framework" || strings.HasSuffix(path, "/framework"):
			aliases.framework = name
		case path == "github.com/DonaldMurillo/gofastr/framework/uihost" || strings.HasSuffix(path, "/framework/uihost"):
			aliases.uihost = name
		case path == "github.com/DonaldMurillo/gofastr/framework/island" || strings.HasSuffix(path, "/framework/island"):
			aliases.island = name
		case path == "github.com/DonaldMurillo/gofastr/core/middleware" || strings.HasSuffix(path, "/core/middleware"):
			aliases.middleware = name
		}
	}
	return aliases
}

func importAliasName(imp *ast.ImportSpec, path string) string {
	if imp.Name != nil {
		return imp.Name.Name
	}
	if idx := strings.LastIndexByte(path, '/'); idx >= 0 {
		return path[idx+1:]
	}
	return path
}

func fileConfiguresProxyTrust(file *ast.File) bool {
	aliases := findProxyImportAliases(file)
	if aliases.empty() {
		return false
	}
	configVars := collectProxyConfigVars(file, aliases)
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		if found || n == nil {
			return false
		}
		if isProxyTrustConfigExpr(n, aliases, configVars) {
			found = true
			return false
		}
		return true
	})
	return found
}

func collectProxyConfigVars(file *ast.File, aliases proxyImportAliases) map[string]bool {
	vars := map[string]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ValueSpec:
			recordValueSpecProxyVars(x, aliases, vars)
		case *ast.Field:
			recordTypedProxyVars(x.Type, x.Names, aliases, vars)
		case *ast.AssignStmt:
			recordProxyConfigAssigns(x, aliases, vars)
		}
		return true
	})
	return vars
}

func recordValueSpecProxyVars(spec *ast.ValueSpec, aliases proxyImportAliases, vars map[string]bool) {
	if isProxyConfigTypeExpr(spec.Type, aliases) {
		for _, id := range spec.Names {
			vars[id.Name] = true
		}
		return
	}
	for i, val := range spec.Values {
		if i < len(spec.Names) && isProxyConfigValueExpr(val, aliases) {
			vars[spec.Names[i].Name] = true
		}
	}
}

func recordTypedProxyVars(typ ast.Expr, names []*ast.Ident, aliases proxyImportAliases, vars map[string]bool) {
	if !isProxyConfigTypeExpr(typ, aliases) {
		return
	}
	for _, id := range names {
		vars[id.Name] = true
	}
}

func recordProxyConfigAssigns(assign *ast.AssignStmt, aliases proxyImportAliases, vars map[string]bool) {
	for i, rhs := range assign.Rhs {
		if i >= len(assign.Lhs) {
			break
		}
		id, ok := assign.Lhs[i].(*ast.Ident)
		if !ok {
			continue
		}
		if isProxyConfigValueExpr(rhs, aliases) {
			vars[id.Name] = true
		}
	}
}

func isProxyConfigValueExpr(expr ast.Expr, aliases proxyImportAliases) bool {
	if u, ok := expr.(*ast.UnaryExpr); ok && u.Op == token.AND {
		expr = u.X
	}
	if lit, ok := expr.(*ast.CompositeLit); ok {
		return isProxyConfigTypeExpr(lit.Type, aliases)
	}
	if call, ok := expr.(*ast.CallExpr); ok && len(call.Args) == 1 {
		if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "new" {
			return isProxyConfigTypeExpr(call.Args[0], aliases)
		}
	}
	return false
}

func isProxyConfigTypeExpr(expr ast.Expr, aliases proxyImportAliases) bool {
	if star, ok := expr.(*ast.StarExpr); ok {
		expr = star.X
	}
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}
	return (pkg.Name == aliases.framework && sel.Sel.Name == "AppConfig") ||
		(pkg.Name == aliases.middleware && sel.Sel.Name == "CSRFConfig")
}

func isProxyTrustConfigExpr(n ast.Node, aliases proxyImportAliases, configVars map[string]bool) bool {
	switch x := n.(type) {
	case *ast.CompositeLit:
		return isProxyTrustStructLit(x, aliases)
	case *ast.AssignStmt:
		return assignsTrustedProxies(x, configVars)
	case *ast.CallExpr:
		return isWithTrustedProxiesCall(x.Fun, aliases)
	default:
		return false
	}
}

func isProxyTrustStructLit(lit *ast.CompositeLit, aliases proxyImportAliases) bool {
	if !isProxyConfigTypeExpr(lit.Type, aliases) {
		return false
	}
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "TrustedProxies" {
			return true
		}
	}
	return false
}

func assignsTrustedProxies(assign *ast.AssignStmt, configVars map[string]bool) bool {
	for _, lhs := range assign.Lhs {
		sel, ok := lhs.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "TrustedProxies" {
			continue
		}
		if id, ok := sel.X.(*ast.Ident); ok && configVars[id.Name] {
			return true
		}
		if parent, ok := sel.X.(*ast.SelectorExpr); ok && parent.Sel.Name == "Config" {
			return true
		}
	}
	return false
}

func isWithTrustedProxiesCall(fun ast.Expr, aliases proxyImportAliases) bool {
	sel, ok := fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "WithTrustedProxies" {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}
	return pkg.Name == aliases.uihost || pkg.Name == aliases.island || pkg.Name == aliases.framework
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
