package analyzers

import (
	"go/ast"
	"go/token"
	"regexp"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/ownstyle"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

var kitStyleDirs = []string{"framework/ui/", "framework/uihost/", "core-ui/app/", "core-ui/interactive/", "core-ui/style/"}

func runRenderingAndKitMedia(p *contracts.Pass) ([]contracts.Diagnostic, error) {
	out, err := runRendering(p)
	return append(out, checkKitMediaWidths(p)...), err
}

func checkKitMediaWidths(p *contracts.Pass) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, f := range p.AppFiles() {
		if hasPrefixAny(f.Rel, kitStyleDirs) {
			out = append(out, checkGoKitMedia(p, f.Rel)...)
		}
	}
	for _, f := range p.StyleFiles() {
		if !hasPrefixAny(f.Rel, kitStyleDirs) || isOwnedStylePath(f.Rel) {
			continue
		}
		if src, ok := p.Source(f.Rel); ok {
			out = append(out, kitMediaDiagnostics(f.Rel, string(src), 1, 1)...)
		}
	}
	return out
}

func checkGoKitMedia(p *contracts.Pass, path string) []contracts.Diagnostic {
	file, ok := p.AST(path)
	if !ok {
		return nil
	}
	var out []contracts.Diagnostic
	for node := range ast.Preorder(file) {
		switch n := node.(type) {
		case *ast.BasicLit:
			if n.Kind == token.STRING && strings.Contains(strings.ToLower(n.Value), "@media") {
				pos := p.FileSet().PositionFor(n.Pos(), false)
				out = append(out, kitMediaDiagnostics(path, n.Value[1:len(n.Value)-1], pos.Line, pos.Column+1)...)
			}
		case *ast.CallExpr:
			out = append(out, kitBuilderMedia(p, path, n)...)
		}
	}
	return out
}

func kitBuilderMedia(p *contracts.Pass, path string, call *ast.CallExpr) []contracts.Diagnostic {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Media" || len(call.Args) != 2 {
		return nil
	}
	lit, ok := call.Args[0].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return nil
	}
	const prefix = "@media "
	pos := p.FileSet().PositionFor(lit.Pos(), false)
	return kitMediaDiagnostics(path, prefix+lit.Value[1:len(lit.Value)-1]+" {", pos.Line, pos.Column+1-len(prefix))
}

var mediaPrelude = regexp.MustCompile(`(?i)@media\b\s*[^{};]*\{`)

func kitMediaDiagnostics(path, css string, line, column int) []contracts.Diagnostic {
	css = blankCSSCommentsAndStrings(css)
	var out []contracts.Diagnostic
	for _, span := range mediaPrelude.FindAllStringIndex(css, -1) {
		prelude := css[span[0]:span[1]]
		for _, d := range ownstyle.Check(path, prelude+"}", ownstyle.KindScoped, ownedStyleTokens()) {
			if d.Rule == ownstyle.RuleRawMediaWidth {
				out = append(out, kitMediaFinding(path, css, span[0], line, column, d))
			}
		}
	}
	return out
}

func kitMediaFinding(path, css string, start, line, column int, d ownstyle.Diagnostic) contracts.Diagnostic {
	before := css[:start]
	line += strings.Count(before, "\n") + d.Line - 1
	switch newline := strings.LastIndexByte(before, '\n'); {
	case d.Line > 1:
		column = 1
	case newline >= 0:
		column = start - newline
	default:
		column += start
	}
	return contracts.Diagnostic{RuleID: contracts.RuleRawMediaWidth, File: path, Line: line,
		Column: column + d.Col - 1, Message: "raw width in a kit viewport query. Use @container for a layout that responds to its own width"}
}
