package packcmd

import (
	"go/ast"
	"go/token"
	"strconv"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"golang.org/x/tools/go/ast/astutil"
)

var packFrameworkPhrases = map[string]string{
	"AuthEmail":    i18nui.AuthEmail.English(),
	"AuthPassword": i18nui.AuthPassword.English(),
	"EntitySelect": i18nui.EntitySelect.English(),
}

func packResolvePhrases(file *ast.File) *ast.File {
	english := collectDefinedPhrases(file)
	astutil.Apply(file, nil, func(c *astutil.Cursor) bool {
		if call, ok := c.Node().(*ast.CallExpr); ok {
			if en, ok := PackPhraseEnglish(call, english); ok {
				c.Replace(&ast.BasicLit{ValuePos: call.Pos(), Kind: token.STRING, Value: strconv.Quote(en)})
			}
		}
		return true
	})
	return file
}

func collectDefinedPhrases(file *ast.File) map[string]string {
	english := map[string]string{}
	for _, d := range file.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.VAR {
			continue
		}
		for _, spec := range gd.Specs {
			if name, text, ok := parsePhraseDefine(spec); ok {
				english[name] = text
			}
		}
	}
	return english
}

func parsePhraseDefine(spec ast.Spec) (string, string, bool) {
	vs, ok := spec.(*ast.ValueSpec)
	if !ok || len(vs.Names) != 1 || len(vs.Values) != 1 {
		return "", "", false
	}
	call, ok := vs.Values[0].(*ast.CallExpr)
	if !ok || !PackIsSel(call.Fun, "i18n", "Define") || len(call.Args) != 2 {
		return "", "", false
	}
	if lit, ok := call.Args[1].(*ast.BasicLit); ok && lit.Kind == token.STRING {
		return vs.Names[0].Name, appspec.AstString(lit), true
	}
	return "", "", false
}

// PackPhraseEnglish is the English a phrase read says, when call is one.
func PackPhraseEnglish(call *ast.CallExpr, english map[string]string) (string, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	switch {
	case sel.Sel.Name == "Text" && len(call.Args) == 1:
		switch x := sel.X.(type) {
		case *ast.Ident:
			en, ok := english[x.Name]
			return en, ok
		case *ast.SelectorExpr:
			if pkg, ok := x.X.(*ast.Ident); ok && pkg.Name == "i18nui" {
				en, ok := packFrameworkPhrases[x.Sel.Name]
				return en, ok
			}
		}
	case PackIsSel(call.Fun, "i18nui", "FieldLabel") && len(call.Args) == 5:
		return AstStringLit(call.Args[4])
	case PackIsSel(call.Fun, "i18nui", "FieldValueLabel") && len(call.Args) == 5:
		if v, ok := AstStringLit(call.Args[4]); ok {
			return appspec.ToDisplayName(v), true
		}
	}
	return "", false
}

// AstStringLit is astString that also says whether e was a string literal.
func AstStringLit(e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	return s, err == nil
}

func PackIsSel(e ast.Expr, pkg, name string) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == pkg
}
