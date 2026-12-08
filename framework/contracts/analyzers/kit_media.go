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
	imports := importAliases(file)
	var out []contracts.Diagnostic
	ast.Inspect(file, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.BasicLit, *ast.BinaryExpr:
			expr := n.(ast.Expr)
			if css, ok := kitMediaSource(expr); ok && strings.Contains(strings.ToLower(css), "@media") {
				pos := p.FileSet().PositionFor(n.Pos(), false)
				out = append(out, kitMediaDiagnostics(path, css, pos.Line, pos.Column+1)...)
				return false
			}
		case *ast.CallExpr:
			if css, ok := kitFormattedMedia(n, imports); ok {
				pos := p.FileSet().PositionFor(n.Args[0].Pos(), false)
				out = append(out, kitMediaDiagnostics(path, css, pos.Line, pos.Column+1)...)
				return false
			}
			out = append(out, kitBuilderMedia(p, path, n)...)
		}
		return true
	})
	return out
}

var kitFormatVerb = regexp.MustCompile(`%%|%(?:\[[1-9][0-9]*\])?[-+# 0]*[0-9]*(?:\.[0-9]+)?[a-zA-Z]`)

func kitFormattedMedia(n *ast.CallExpr, imports map[string]string) (string, bool) {
	call, ok := qualifiedCall(n, imports, "fmt", "Sprintf")
	if !ok || len(call.Args) < 2 {
		return "", false
	}
	format, ok := stringLit(call.Args[0])
	if !ok || !strings.Contains(strings.ToLower(format), "@media") {
		return "", false
	}
	return kitFormatVerb.ReplaceAllStringFunc(format, func(verb string) string {
		if verb == "%%" {
			return "%"
		}
		return "0px"
	}), true
}

func kitMediaSource(expr ast.Expr) (string, bool) {
	switch e := expr.(type) {
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false
		}
		left, leftOK := kitMediaSource(e.X)
		right, rightOK := kitMediaSource(e.Y)
		if !leftOK && !rightOK {
			return "", false
		}
		if !leftOK {
			left = "0px"
		}
		if !rightOK {
			right = "0px"
		}
		return left + right, true
	case *ast.ParenExpr:
		return kitMediaSource(e.X)
	case *ast.BasicLit:
		return stringLit(e)
	default:
		return "", false
	}
}

func kitBuilderMedia(p *contracts.Pass, path string, call *ast.CallExpr) []contracts.Diagnostic {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Media" || len(call.Args) != 2 {
		return nil
	}
	query, ok := kitMediaSource(call.Args[0])
	if !ok {
		return nil
	}
	const prefix = "@media "
	pos := p.FileSet().PositionFor(call.Args[0].Pos(), false)
	return kitMediaDiagnostics(path, prefix+query+" {", pos.Line, pos.Column+1-len(prefix))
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
