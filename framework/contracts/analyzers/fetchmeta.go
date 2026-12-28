package analyzers

import (
	"go/ast"
	"net/textproto"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

// GOFASTR1411: a private copy of the Sec-Fetch-Site cross-site predicate.

const fetchMetaMsg = "this file reads Sec-Fetch-Site itself: the cross-site predicate is security-critical and lives in one place, and every private copy so far has diverged (the setup and kiln copies early-allowed \"same-site\", a sibling subdomain the Strict cookie still rides) — call handler.IsCrossSiteRequest (Sec-Fetch-Site first, Origin-host compare as the fallback) and keep the response shape local"

func ruleFetchMetadata(p *contracts.Pass, rel string, file *ast.File) []contracts.Diagnostic {
	if rel == "core/handler" || strings.HasPrefix(rel, "core/handler/") {
		return nil
	}
	var out []contracts.Diagnostic
	ast.Inspect(file, func(n ast.Node) bool {
		if isSecFetchSiteRead(n) {
			out = append(out, diag(p, contracts.RuleFetchMetadata, rel, n.Pos(), fetchMetaMsg))
		}
		return true
	})
	return out
}

func isSecFetchSiteRead(n ast.Node) bool {
	switch v := n.(type) {
	case *ast.CallExpr:
		recv, method, _, ok := selectorCall(v)
		if !ok || (method != "Get" && method != "Values") || len(v.Args) != 1 || !headerish(recv) {
			return false
		}
		name, ok := stringLit(v.Args[0])
		return ok && textproto.CanonicalMIMEHeaderKey(name) == "Sec-Fetch-Site"
	case *ast.IndexExpr:
		name, ok := stringLit(v.Index)
		return ok && name == "Sec-Fetch-Site" && headerish(v.X)
	}
	return false
}

func headerish(e ast.Expr) bool {
	switch v := e.(type) {
	case *ast.SelectorExpr:
		return v.Sel != nil && v.Sel.Name == "Header"
	case *ast.Ident:
		return true
	}
	return false
}
