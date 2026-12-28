package packcmd

import (
	"go/ast"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/internal/astbase"
)

func reverseNodeBlock(call *ast.CallExpr) (appspec.AppSpecBlock, bool) {
	if callSel(call) == "noderender.RenderTrustedNode" && len(call.Args) == 1 {
		return reverseNodeLit(call.Args[0])
	}
	render, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || render.Sel.Name != "Render" || len(call.Args) != 0 {
		return appspec.AppSpecBlock{}, false
	}
	wrap, ok := render.X.(*ast.CallExpr)
	if !ok || len(wrap.Args) != 2 {
		return appspec.AppSpecBlock{}, false
	}
	name := appspec.AstString(wrap.Args[0])
	comp, ok := wrap.Args[1].(*ast.CompositeLit)
	if !ok || name == "" || appgen.IdentName(comp.Type) != "nodeComponent" {
		return appspec.AppSpecBlock{}, false
	}
	b, ok := reverseNodeLit(appspec.FieldVals(comp)["node"])
	if !ok {
		return appspec.AppSpecBlock{}, false
	}
	switch callSel(wrap) {
	case "island.NewIsland":
		b.Island = name
	case "component.NewWidget":
		b.Widget = name
	default:
		return appspec.AppSpecBlock{}, false
	}
	return b, true
}

func reverseNodeLit(e ast.Expr) (appspec.AppSpecBlock, bool) {
	lit, ok := e.(*ast.CompositeLit)
	if !ok || !isNodeLitType(lit.Type) {
		return appspec.AppSpecBlock{}, false
	}
	fields := appspec.FieldVals(lit)
	kind := appspec.AstString(fields["Kind"])
	if kind == "" {
		return appspec.AppSpecBlock{}, false
	}
	var b appspec.AppSpecBlock
	if strings.EqualFold(kind, "section") {
		b.Type = kind
	} else {
		b.Kind = kind
	}
	if props, ok := appspec.AstAny(fields["Props"]).(map[string]any); ok && len(props) > 0 {
		b.Props = props
	}
	children, ok := reverseNodeChildren(fields["Children"])
	if !ok {
		return appspec.AppSpecBlock{}, false
	}
	b.Children = children
	return b, true
}

func isNodeLitType(t ast.Expr) bool {
	if t == nil {
		return true
	}
	sel, ok := t.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Node"
}

func reverseNodeChildren(expr ast.Expr) ([]appspec.AppSpecBlock, bool) {
	children, ok := expr.(*ast.CompositeLit)
	if !ok {
		return nil, true
	}
	out := make([]appspec.AppSpecBlock, 0, len(children.Elts))
	for _, el := range children.Elts {
		child, ok := reverseNodeLit(el)
		if !ok {
			return nil, false
		}
		out = append(out, child)
	}
	return out, true
}

type packScreenAction struct {
	name, clientJS string
}

func packScreenActions(file *ast.File) map[string][]packScreenAction {
	out := map[string][]packScreenAction{}
	for _, d := range file.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Recv == nil || len(fn.Recv.List) != 1 || fn.Name.Name != "Actions" || fn.Body == nil {
			continue
		}
		recv := astbase.RecvBaseName(fn)
		for _, stmt := range fn.Body.List {
			if a, ok := parseScreenActionStmt(stmt); ok {
				out[recv] = append(out[recv], a)
			}
		}
	}
	return out
}

func parseScreenActionStmt(stmt ast.Stmt) (packScreenAction, bool) {
	es, ok := stmt.(*ast.ExprStmt)
	if !ok {
		return packScreenAction{}, false
	}
	call, ok := es.X.(*ast.CallExpr)
	if !ok || callSel(call) != "component.On" || len(call.Args) < 2 {
		return packScreenAction{}, false
	}
	a := packScreenAction{name: appspec.AstString(call.Args[0])}
	for _, opt := range call.Args[2:] {
		if oc, ok := opt.(*ast.CallExpr); ok && callSel(oc) == "component.WithClientJS" && len(oc.Args) == 1 {
			a.clientJS = appspec.AstString(oc.Args[0])
		}
	}
	return a, a.name != ""
}

func packAttachActions(blocks []appspec.AppSpecBlock, actions []packScreenAction) {
	if len(actions) == 0 {
		return
	}
	for i := range blocks {
		attachBlockActions(&blocks[i], actions)
	}
}

func attachBlockActions(b *appspec.AppSpecBlock, actions []packScreenAction) {
	packAttachActions(b.Children, actions)
	first, _ := b.Props["data-action"].(string)
	firstIdx := actionIndex(actions, first)
	if first == "" || firstIdx < 0 {
		return
	}
	act := appspec.AppSpecAction{Name: first, ClientJS: actions[firstIdx].clientJS}
	delete(b.Props, "data-action")
	if ev, _ := b.Props["data-action-type"].(string); ev == "input" || ev == "change" || ev == "submit" {
		act.Event = ev
		delete(b.Props, "data-action-type")
	}
	b.Actions = append(b.Actions, act)
	b.Actions = append(b.Actions, extractLaterActions(b.Props, actions)...)
	if len(b.Props) == 0 {
		b.Props = nil
	}
}

func extractLaterActions(props map[string]any, actions []packScreenAction) []appspec.AppSpecAction {
	var later []appspec.AppSpecAction
	for key, v := range props {
		name, _ := v.(string)
		ev, ok := strings.CutPrefix(key, "data-action-")
		idx := actionIndex(actions, name)
		if !ok || ev == "type" || name == "" || idx < 0 {
			continue
		}
		later = append(later, appspec.AppSpecAction{Name: name, Event: ev, ClientJS: actions[idx].clientJS})
		delete(props, key)
	}
	slices.SortStableFunc(later, func(x, y appspec.AppSpecAction) int {
		if d := actionIndex(actions, x.Name) - actionIndex(actions, y.Name); d != 0 {
			return d
		}
		return strings.Compare(x.Event, y.Event)
	})
	return later
}

func actionIndex(actions []packScreenAction, name string) int {
	return slices.IndexFunc(actions, func(a packScreenAction) bool { return a.name == name })
}

func packIsSynthesizedHeader(e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok || callSel(call) != "ui.PageHeader" || len(call.Args) != 1 {
		return false
	}
	lit, ok := call.Args[0].(*ast.CompositeLit)
	if !ok || len(lit.Elts) != 1 {
		return false
	}
	kv, ok := lit.Elts[0].(*ast.KeyValueExpr)
	if !ok {
		return false
	}
	key, ok := kv.Key.(*ast.Ident)
	return ok && key.Name == "Title"
}
