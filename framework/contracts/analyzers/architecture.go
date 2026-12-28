package analyzers

import (
	"fmt"
	"go/ast"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

func init() {
	contracts.Register(&contracts.Analyzer{
		Name:  "architecture",
		Doc:   "Dependency direction: layer ordering and explicitly forbidden import edges.",
		Rules: []string{contracts.RuleLayerViolation, contracts.RuleForbiddenImport},
		Run:   runArchitecture,
	})
}

func layerOfImport(arch contracts.ArchitectureConfig, importPath, modulePath string) (int, string, bool) {
	for i, layer := range arch.Layers {
		for _, pattern := range layer.Packages {
			if matchImportPath(pattern, importPath, modulePath) {
				return i, layer.Name, true
			}
		}
	}
	return 0, "", false
}

func runArchitecture(p *contracts.Pass) ([]contracts.Diagnostic, error) {
	arch := p.Config.Architecture
	if !arch.Configured() {
		return nil, nil
	}
	var out []contracts.Diagnostic
	for _, f := range p.AppFiles() {
		if file, ok := p.AST(f.Rel); ok {
			out = append(out, checkFileArchImports(p, arch, f, file)...)
		}
	}
	return out, nil
}

func checkFileArchImports(p *contracts.Pass, arch contracts.ArchitectureConfig, f contracts.SourceFile, file *ast.File) []contracts.Diagnostic {
	fromIdx, fromName, fromKnown := layerOfImport(arch, f.Package, p.ModulePath)
	var out []contracts.Diagnostic
	for _, imp := range file.Imports {
		target, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		out = append(out, forbiddenImportDiags(p, arch, f, imp, target)...)
		if fromKnown {
			if d, ok := layerViolationDiag(p, arch, f, imp, target, fromIdx, fromName); ok {
				out = append(out, d)
			}
		}
	}
	return out
}

func forbiddenImportDiags(p *contracts.Pass, arch contracts.ArchitectureConfig, f contracts.SourceFile, imp *ast.ImportSpec, target string) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, forbid := range arch.Forbid {
		if !matchImportPath(forbid.From, f.Package, p.ModulePath) || !matchImportPath(forbid.To, target, p.ModulePath) {
			continue
		}
		d := diag(p, contracts.RuleForbiddenImport, f.Rel, imp.Pos(), fmt.Sprintf("%s must not import %s", f.Package, target))
		if forbid.Reason != "" {
			d.Suggestion = forbid.Reason
		}
		d.Evidence = map[string]string{"from": f.Package, "to": target}
		out = append(out, d)
	}
	return out
}

func layerViolationDiag(p *contracts.Pass, arch contracts.ArchitectureConfig, f contracts.SourceFile, imp *ast.ImportSpec, target string, fromIdx int, fromName string) (contracts.Diagnostic, bool) {
	toIdx, toName, toKnown := layerOfImport(arch, target, p.ModulePath)
	if !toKnown || toIdx >= fromIdx {
		return contracts.Diagnostic{}, false
	}
	d := diag(p, contracts.RuleLayerViolation, f.Rel, imp.Pos(), fmt.Sprintf(
		"%s (layer %q) imports %s (layer %q): %q sits above %q", f.Package, fromName, target, toName, toName, fromName))
	d.Evidence = map[string]string{"from": f.Package, "fromLayer": fromName, "to": target, "toLayer": toName}
	return d, true
}

func matchImportPath(pattern, importPath, modulePath string) bool {
	if contracts.MatchPath(pattern, importPath) {
		return true
	}
	if modulePath == "" || importPath == modulePath {
		return false
	}
	rel, ok := strings.CutPrefix(importPath, modulePath+"/")
	return ok && contracts.MatchPath(pattern, rel)
}
