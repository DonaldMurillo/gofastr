package packcmd

import (
	"go/ast"
	"go/token"
	"net/url"
	"path"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
)

func reverseRenderBody(fn *ast.FuncDecl, helpers map[string]ast.Expr) []appspec.AppSpecBlock {
	if fn.Body == nil {
		return nil
	}
	for _, stmt := range fn.Body.List {
		call, firstChild, ok := screenRootCall(stmt)
		if !ok {
			continue
		}
		children := call.Args[firstChild:]
		synthesized := len(children) > 0 && packIsSynthesizedHeader(children[0])
		if synthesized {
			children = children[1:]
		}
		out := reverseChildren(children, helpers)
		if synthesized && appgen.AppSpecScreenDrawsH1(out) {
			if b, ok := reverseBlock(call.Args[firstChild], helpers); ok {
				out = append([]appspec.AppSpecBlock{b}, out...)
			}
		}
		return out
	}
	return nil
}

func screenRootCall(stmt ast.Stmt) (*ast.CallExpr, int, bool) {
	ret, ok := stmt.(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return nil, 0, false
	}
	call, ok := ret.Results[0].(*ast.CallExpr)
	if !ok {
		return nil, 0, false
	}
	switch callSel(call) {
	case "render.Tag":
		return call, 2, len(call.Args) >= 2
	case "html.Div":
		if len(call.Args) == 2 {
			if inner, ok := call.Args[1].(*ast.CallExpr); ok && isScreenStack(inner) {
				return inner, 1, true
			}
		}
		return call, 1, len(call.Args) >= 1
	case "ui.Stack":
		return call, 1, isScreenStack(call)
	}
	return nil, 0, false
}

func isScreenStack(call *ast.CallExpr) bool {
	if callSel(call) != "ui.Stack" || len(call.Args) < 1 {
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
	sel, selOK := kv.Value.(*ast.SelectorExpr)
	return ok && key.Name == "Gap" && selOK && sel.Sel.Name == "GapXL"
}

func packHelperReturns(files ...*ast.File) map[string]ast.Expr {
	out := map[string]ast.Expr{}
	for _, f := range files {
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || fn.Body == nil || (fn.Type.Params != nil && len(fn.Type.Params.List) > 0) || len(fn.Body.List) != 1 {
				continue
			}
			if ret, ok := fn.Body.List[0].(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
				out[fn.Name.Name] = ret.Results[0]
			}
		}
	}
	return out
}

func callSel(call *ast.CallExpr) string {
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
		if x := appgen.IdentName(sel.X); x != "" {
			return x + "." + sel.Sel.Name
		}
	}
	return ""
}

type blockReverser func(*ast.CallExpr, map[string]ast.Expr) (appspec.AppSpecBlock, bool)

var blockReversers map[string]blockReverser

func init() {
	blockReversers = map[string]blockReverser{
		"ui.Hero": func(c *ast.CallExpr, _ map[string]ast.Expr) (appspec.AppSpecBlock, bool) { return reverseHero(c), true },
		"ui.Section": func(c *ast.CallExpr, h map[string]ast.Expr) (appspec.AppSpecBlock, bool) {
			return reverseSection(c, h), true
		},
		"ui.Card":       reverseCard,
		"ui.PageHeader": propsBlock("page_header", "title", "Title", "subtitle", "Subtitle", "eyebrow", "Eyebrow"),
		"ui.LinkButton": reverseLinkButton,
		"ui.Callout":    reverseCallout,
		"ui.Divider": func(*ast.CallExpr, map[string]ast.Expr) (appspec.AppSpecBlock, bool) {
			return appspec.AppSpecBlock{Kind: "divider"}, true
		},
		"ui.Link":    reverseLink,
		"ui.Stack":   layoutReverser("stack"),
		"ui.Cluster": layoutReverser("cluster"),
		"ui.Grid":    reverseGrid,
		"ui.StatCard": func(c *ast.CallExpr, _ map[string]ast.Expr) (appspec.AppSpecBlock, bool) {
			return reverseStatCard(c), true
		},
		"ui.Markdown": func(c *ast.CallExpr, _ map[string]ast.Expr) (appspec.AppSpecBlock, bool) {
			return appspec.AppSpecBlock{Kind: "markdown", Text: fieldsOf(c, 0).str("Source")}, true
		},
		"ui.AuthCard": func(c *ast.CallExpr, _ map[string]ast.Expr) (appspec.AppSpecBlock, bool) {
			return reverseAuthCard(c), true
		},
		"html.Heading": reverseHeading,
		"render.Join":  func(c *ast.CallExpr, _ map[string]ast.Expr) (appspec.AppSpecBlock, bool) { return reverseEntityForm(c) },
		"html.Div":     reverseTextDiv,
		"html.Paragraph": func(c *ast.CallExpr, _ map[string]ast.Expr) (appspec.AppSpecBlock, bool) {
			return appspec.AppSpecBlock{Type: "paragraph", Class: fieldsOf(c, 0).str("Class"), Text: renderTextArg(c.Args[len(c.Args)-1])}, true
		},
		"render.Tag": func(c *ast.CallExpr, _ map[string]ast.Expr) (appspec.AppSpecBlock, bool) { return reverseRenderTag(c) },
	}
}

func propsBlock(kind string, pairs ...string) blockReverser {
	return func(c *ast.CallExpr, _ map[string]ast.Expr) (appspec.AppSpecBlock, bool) {
		return block(kind, fieldsOf(c, 0).putStrs(nil, pairs...)), true
	}
}

func layoutReverser(kind string) blockReverser {
	return func(c *ast.CallExpr, h map[string]ast.Expr) (appspec.AppSpecBlock, bool) {
		return reverseLayoutBlock(kind, c, h), true
	}
}

func reverseBlock(e ast.Expr, helpers map[string]ast.Expr) (appspec.AppSpecBlock, bool) {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return appspec.AppSpecBlock{}, false
	}
	for _, fn := range []blockReverser{
		func(c *ast.CallExpr, h map[string]ast.Expr) (appspec.AppSpecBlock, bool) {
			return reverseEntityUI(c, h)
		},
		reverseEntityResource,
		reverseControlBlock,
		func(c *ast.CallExpr, _ map[string]ast.Expr) (appspec.AppSpecBlock, bool) { return reverseNodeBlock(c) },
		func(c *ast.CallExpr, _ map[string]ast.Expr) (appspec.AppSpecBlock, bool) { return reverseChartCall(c) },
	} {
		if b, ok := fn(call, helpers); ok {
			return b, true
		}
	}
	if fn := blockReversers[callSel(call)]; fn != nil {
		return fn(call, helpers)
	}
	return appspec.AppSpecBlock{}, false
}

func reverseCard(call *ast.CallExpr, helpers map[string]ast.Expr) (appspec.AppSpecBlock, bool) {
	c := fieldsOf(call, 0)
	if _, isCard := c["Description"]; !isCard && len(call.Args) == 2 {
		if child, ok := call.Args[1].(*ast.CallExpr); ok {
			if b, ok := reverseChartCall(child); ok {
				putStr(b.Props, "title", c.str("Heading"))
				return b, true
			}
		}
	}
	b := block("card", c.putStrs(nil, "heading", "Heading", "text", "Description"))
	b.Children = reverseChildren(call.Args[1:], helpers)
	return b, true
}

func reverseLinkButton(call *ast.CallExpr, _ map[string]ast.Expr) (appspec.AppSpecBlock, bool) {
	c := fieldsOf(call, 0)
	p := c.putStrs(nil, "label", "Label", "href", "Href")
	putStr(p, "variant", buttonVariant(c["Variant"]))
	return block("link_button", p), true
}

func reverseCallout(call *ast.CallExpr, _ map[string]ast.Expr) (appspec.AppSpecBlock, bool) {
	b := block("callout", fieldsOf(call, 0).putStrs(nil, "title", "Title"))
	if len(b.Props) == 0 {
		b.Props = nil
	}
	if len(call.Args) > 1 {
		b.Text = renderTextArg(call.Args[1])
	}
	return b, true
}

func reverseLink(call *ast.CallExpr, _ map[string]ast.Expr) (appspec.AppSpecBlock, bool) {
	c := fieldsOf(call, 0)
	return appspec.AppSpecBlock{Type: "link", Href: c.str("Href"), Text: c.str("Text"), Class: c.str("Class")}, true
}

func reverseGrid(call *ast.CallExpr, helpers map[string]ast.Expr) (appspec.AppSpecBlock, bool) {
	if len(call.Args) > 1 {
		if first, ok := call.Args[1].(*ast.CallExpr); ok && callSel(first) == "ui.PricingCard" {
			return reversePricing(call), true
		}
	}
	cfg := fieldsOf(call, 0)
	_, hasGap := cfg["Gap"]
	allStats := allCallsNamed(call.Args[1:], "ui.StatCard")
	if !hasGap && (allStats || cfg.str("Min") == "12rem") {
		b := reverseLayoutBlock("stat_row", call, helpers)
		b.Props = nil
		return b, true
	}
	if allStats {
		return reverseLayoutBlock("stat_grid", call, helpers), true
	}
	return reverseLayoutBlock("grid", call, helpers), true
}

func allCallsNamed(args []ast.Expr, want string) bool {
	if len(args) == 0 {
		return false
	}
	for _, arg := range args {
		if child, ok := arg.(*ast.CallExpr); !ok || callSel(child) != want {
			return false
		}
	}
	return true
}

func reverseHeading(call *ast.CallExpr, _ map[string]ast.Expr) (appspec.AppSpecBlock, bool) {
	c := fieldsOf(call, 0)
	lvl := 1
	if n, ok := appspec.AstInt(c["Level"]); ok {
		lvl = n
	}
	return appspec.AppSpecBlock{Type: "heading", Level: lvl, Class: c.str("Class"), Text: renderTextArg(call.Args[len(call.Args)-1])}, true
}

func reverseTextDiv(call *ast.CallExpr, _ map[string]ast.Expr) (appspec.AppSpecBlock, bool) {
	if len(call.Args) == 2 {
		if text, ok := call.Args[1].(*ast.CallExpr); ok && callSel(text) == "render.Text" {
			return appspec.AppSpecBlock{Type: "div", Class: fieldsOf(call, 0).str("Class"), Text: renderTextArg(text)}, true
		}
	}
	return appspec.AppSpecBlock{}, false
}

func reverseChildren(args []ast.Expr, helpers map[string]ast.Expr) []appspec.AppSpecBlock {
	var out []appspec.AppSpecBlock
	for _, arg := range args {
		if child, ok := reverseBlock(arg, helpers); ok {
			out = append(out, child)
		}
	}
	return out
}

func reverseEntityForm(call *ast.CallExpr) (appspec.AppSpecBlock, bool) {
	if len(call.Args) != 2 {
		return appspec.AppSpecBlock{}, false
	}
	header, hOK := call.Args[0].(*ast.CallExpr)
	form, fOK := call.Args[1].(*ast.CallExpr)
	if !hOK || callSel(header) != "ui.PageHeader" || !fOK || callSel(form) != "ui.Form" || len(form.Args) == 0 {
		return appspec.AppSpecBlock{}, false
	}
	markers := extraAttrMarkers(fieldsOf(form, 0)["ExtraAttrs"])
	if markers["data-entity-form"] == "" {
		return appspec.AppSpecBlock{}, false
	}
	b := appspec.AppSpecBlock{
		Kind: "entity_form", Entity: markers["data-entity-form"],
		Mode: markers["data-entity-mode"], Text: fieldsOf(header, 0).str("Title"),
	}
	for _, arg := range form.Args[1:] {
		name := entityFormControlField(arg)
		if name == "" {
			return appspec.AppSpecBlock{}, false
		}
		b.Fields = append(b.Fields, name)
	}
	return b, true
}

func extraAttrMarkers(expr ast.Expr) map[string]string {
	merge, ok := expr.(*ast.CallExpr)
	if !ok || callSel(merge) != "html.MergeAttrs" || len(merge.Args) == 0 {
		return nil
	}
	lit, ok := merge.Args[0].(*ast.CompositeLit)
	if !ok {
		return nil
	}
	markers := map[string]string{}
	for _, el := range lit.Elts {
		if kv, ok := el.(*ast.KeyValueExpr); ok {
			markers[appspec.AstString(kv.Key)] = appspec.AstString(kv.Value)
		}
	}
	return markers
}

func entityFormControlField(control ast.Expr) string {
	var id, wire string
	ast.Inspect(control, func(n ast.Node) bool {
		if id != "" && wire != "" {
			return false
		}
		recordControlFieldAttr(n, &id, &wire)
		return true
	})
	if id == "" {
		return wire
	}
	if formID, field, scoped := strings.Cut(id, "-"); scoped && strings.HasPrefix(formID, "entity_form_") && field != "" && appspec.WireKey(field) == wire {
		return field
	}
	return id
}

func recordControlFieldAttr(n ast.Node, id, wire *string) {
	kv, ok := n.(*ast.KeyValueExpr)
	if !ok {
		return
	}
	key, ok := kv.Key.(*ast.Ident)
	if !ok {
		return
	}
	switch key.Name {
	case "ID", "For":
		if v, found := strings.CutPrefix(appspec.AstString(kv.Value), "field-"); found && *id == "" {
			*id = v
		}
	case "Name":
		if *wire == "" {
			*wire = appspec.AstString(kv.Value)
		}
	}
}

func reverseLayoutBlock(kind string, call *ast.CallExpr, helpers map[string]ast.Expr) appspec.AppSpecBlock {
	b := appspec.AppSpecBlock{Kind: kind, Props: map[string]any{}}
	cfg := fieldsOf(call, 0)
	if min := cfg.str("Min"); kind == "grid" || (kind == "stat_grid" && min != "12rem") {
		putStr(b.Props, "min", min)
	}
	if gap := reverseGap(cfg.sel("Gap")); gap != "" && gap != "md" {
		b.Props["gap"] = gap
	}
	if kind == "stack" || kind == "cluster" {
		putStr(b.Props, "align", reverseAlignMap[cfg.sel("Align")])
		putStr(b.Props, "justify", reverseJustifyMap[cfg.sel("Justify")])
	}
	putBool(b.Props, "no_wrap", kind == "cluster" && cfg.bool("NoWrap"))
	b.Children = reverseChildren(call.Args[1:], helpers)
	if len(b.Props) == 0 {
		b.Props = nil
	}
	return b
}

var (
	reverseGapMap = map[string]string{
		"GapNone": "none", "GapXS": "xs", "GapSM": "sm", "GapMD": "md",
		"GapLG": "lg", "GapXL": "xl", "Gap2XL": "2xl",
	}
	reverseAlignMap = map[string]string{
		"AlignStart": "start", "AlignCenter": "center", "AlignEnd": "end",
		"AlignBaseline": "baseline", "AlignStretch": "stretch",
	}
	reverseJustifyMap = map[string]string{
		"JustifyStart": "start", "JustifyCenter": "center", "JustifyEnd": "end",
		"JustifyBetween": "between", "JustifyAround": "around",
	}
	buttonVariantMap = map[string]string{
		"ButtonPrimary": "primary", "ButtonSecondary": "secondary",
		"ButtonDanger": "danger", "ButtonGhost": "ghost",
	}
	chartKindBySel = map[string]string{
		"ui.BarChart": "bar_chart", "ui.PieChart": "pie_chart", "ui.LineChart": "line_chart",
	}
)

func reverseGap(name string) string { return reverseGapMap[name] }

func expandHelperExpr(node ast.Expr, helpers map[string]ast.Expr, hops *int) (ast.Expr, bool) {
	for *hops <= 32 {
		c, ok := node.(*ast.CallExpr)
		if !ok {
			return node, true
		}
		if _, isSel := c.Fun.(*ast.SelectorExpr); isSel {
			return node, true
		}
		id, isIdent := c.Fun.(*ast.Ident)
		body, found := ast.Expr(nil), false
		if isIdent && len(c.Args) == 0 {
			body, found = helpers[id.Name]
		}
		if !found {
			return nil, false
		}
		*hops++
		node = body
	}
	return nil, false
}

func reverseEntityResource(call *ast.CallExpr, helpers map[string]ast.Expr) (appspec.AppSpecBlock, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || (sel.Sel.Name != "List" && sel.Sel.Name != "Detail" && sel.Sel.Name != "Form") {
		return appspec.AppSpecBlock{}, false
	}
	var b appspec.AppSpecBlock
	node, hops := sel.X, 0
	for {
		resolved, ok := expandHelperExpr(node, helpers, &hops)
		if !ok {
			return appspec.AppSpecBlock{}, false
		}
		if idx, isIdx := resolved.(*ast.IndexExpr); isIdx {
			if appgen.IdentName(idx.X) != "appResources" {
				return appspec.AppSpecBlock{}, false
			}
			b.Entity = appspec.AstString(idx.Index)
			break
		}
		c, isCall := resolved.(*ast.CallExpr)
		if !isCall {
			return appspec.AppSpecBlock{}, false
		}
		s := c.Fun.(*ast.SelectorExpr)
		applyEntityResourceOpt(&b, s.Sel.Name, c.Args)
		node = s.X
	}
	b.Kind = entityResourceKind(sel.Sel.Name, call.Args)
	return b, true
}

func applyEntityResourceOpt(b *appspec.AppSpecBlock, name string, args []ast.Expr) {
	switch name {
	case "WithColumns":
		b.Fields = appendAstStrings(b.Fields, args)
	case "WithLimit":
		if len(args) == 1 {
			if n, ok := appspec.AstInt(args[0]); ok {
				b.Limit = n
			}
		}
	case "WithCreate":
		b.Create = true
	case "WithHeading":
		b.Text = singleAstString(args, b.Text)
	case "WithEmpty":
		b.EmptyText = singleAstString(args, b.EmptyText)
	}
}

func entityResourceKind(method string, args []ast.Expr) string {
	switch method {
	case "List":
		return "entity_list"
	case "Detail":
		return "entity_detail"
	default:
		if len(args) == 2 && appspec.AstString(args[1]) == "" {
			return "entity_create"
		}
		return "entity_edit"
	}
}

type entityUIState struct {
	noCreate, deletes bool
	wheres            int
	omit              []string
}

func reverseEntityUI(e ast.Expr, helpers map[string]ast.Expr) (appspec.AppSpecBlock, bool) {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return appspec.AppSpecBlock{}, false
	}
	var b appspec.AppSpecBlock
	var state entityUIState
	node, hops := ast.Expr(call), 0
	for {
		resolved, ok := expandHelperExpr(node, helpers, &hops)
		if !ok {
			return appspec.AppSpecBlock{}, false
		}
		c, ok := resolved.(*ast.CallExpr)
		if !ok {
			return appspec.AppSpecBlock{}, false
		}
		s := c.Fun.(*ast.SelectorExpr)
		if appgen.IdentName(s.X) == "appUI" {
			return finishEntityUI(b, s.Sel.Name, c.Args, state)
		}
		if !applyEntityUIOpt(&b, s.Sel.Name, c.Args, &state) {
			return appspec.AppSpecBlock{}, false
		}
		node = s.X
		hops++
	}
}

func finishEntityUI(b appspec.AppSpecBlock, method string, args []ast.Expr, state entityUIState) (appspec.AppSpecBlock, bool) {
	if len(args) < 1 {
		return appspec.AppSpecBlock{}, false
	}
	switch method {
	case "List":
		b.Kind, b.Create = "entity_list", !state.noCreate
	case "Record":
		b.Kind = "entity_detail"
		if !state.deletes {
			b.Kind, b.Mode = "entity_form", "edit"
			if len(state.omit) > 0 {
				b.Props = map[string]any{packOmitProp: state.omit}
			}
		}
	case "Create":
		b.Kind = "entity_create"
	default:
		return appspec.AppSpecBlock{}, false
	}
	b.Entity = appspec.AstString(args[0])
	return b, true
}

func applyEntityUIOpt(b *appspec.AppSpecBlock, name string, args []ast.Expr, state *entityUIState) bool {
	switch name {
	case "Columns":
		b.Fields = appendAstStrings(b.Fields, args)
	case "As":
		b.Mode = singleAstString(args, b.Mode)
	case "PageSize":
		if len(args) == 1 {
			if n, ok := appspec.AstInt(args[0]); ok {
				b.Limit = n
			}
		}
	case "NoCreate":
		state.noCreate = true
	case "Bulk":
		b.Bulk = true
	case "Where":
		return applyEntityUIWhere(b, args, state)
	case "Heading":
		if len(args) >= 1 {
			b.Text = appspec.AstString(args[0])
		}
	case "Empty":
		b.EmptyText = singleAstString(args, b.EmptyText)
	case "Delete":
		state.deletes = true
	case "Omit":
		state.omit = appendAstStrings(state.omit, args)
	case "Key", "Base", "NoLinks", "Duplicate", "RenderCtx", "Actions", "Related", "RelatedAt":
	default:
		return false
	}
	return true
}

func applyEntityUIWhere(b *appspec.AppSpecBlock, args []ast.Expr, state *entityUIState) bool {
	state.wheres++
	if state.wheres > 1 || len(args) != 2 {
		return false
	}
	field, fOK := args[0].(*ast.BasicLit)
	value, vOK := args[1].(*ast.BasicLit)
	if !fOK || !vOK || field.Kind != token.STRING || value.Kind != token.STRING {
		return false
	}
	b.Filter = appspec.AstString(field) + "=" + appspec.AstString(value)
	return true
}

func appendAstStrings(dst []string, args []ast.Expr) []string {
	for _, a := range args {
		dst = append(dst, appspec.AstString(a))
	}
	return dst
}

func singleAstString(args []ast.Expr, fallback string) string {
	if len(args) == 1 {
		return appspec.AstString(args[0])
	}
	return fallback
}

func reverseHero(call *ast.CallExpr) appspec.AppSpecBlock {
	c := fieldsOf(call, 0)
	p := c.putStrs(nil, "eyebrow", "Eyebrow", "title", "Title", "subtitle", "Subtitle")
	if actions := c.lit("Actions"); actions != nil {
		for _, el := range actions.Elts {
			if ac, ok := el.(*ast.CallExpr); ok && callSel(ac) == "ui.LinkButton" {
				lc := fieldsOf(ac, 0)
				if buttonVariant(lc["Variant"]) != "secondary" {
					lc.putStrs(p, "cta_text", "Label", "cta_href", "Href")
				} else {
					lc.putStrs(p, "secondary_text", "Label", "secondary_href", "Href")
				}
			}
		}
	}
	if img := c.call("Media"); img != nil && callSel(img) == "html.Image" {
		putStr(p, "image", fieldsOf(img, 0).str("Src"))
	}
	return block("hero", p)
}

func reverseSection(call *ast.CallExpr, helpers map[string]ast.Expr) appspec.AppSpecBlock {
	b := block("section", fieldsOf(call, 0).putStrs(nil,
		"heading", "Heading", "eyebrow", "Eyebrow", "description", "Description",
		"label", "Label", "class", "Class", "id", "ID"))
	for _, arg := range call.Args[1:] {
		if wrap, ok := arg.(*ast.CallExpr); ok && (callSel(wrap) == "ui.Grid" || callSel(wrap) == "ui.Stack") {
			b.Children = append(b.Children, reverseChildren(wrap.Args[1:], helpers)...)
		}
	}
	return b
}

func reverseStatCard(call *ast.CallExpr) appspec.AppSpecBlock {
	c := fieldsOf(call, 0)
	p := c.putStrs(nil, "label", "Label")
	if vc := c.call("Value"); vc != nil && len(vc.Args) == 6 && (callSel(vc) == "appUI.StatValue" || (appgen.IdentName(vc.Fun) == "statValue" && callSel(vc) == "")) {
		p["source"] = props2("entity", appspec.AstString(vc.Args[1]), "agg", appspec.AstString(vc.Args[2]), "field", appspec.AstString(vc.Args[3]), "filter", appspec.AstString(vc.Args[4]))
		putStr(p, "format", appspec.AstString(vc.Args[5]))
	} else {
		putStr(p, "value", c.str("Value"))
	}
	return block("stat_card", p)
}

func reversePricing(call *ast.CallExpr) appspec.AppSpecBlock {
	plans := []any{}
	for _, arg := range call.Args[1:] {
		pc, ok := arg.(*ast.CallExpr)
		if !ok || callSel(pc) != "ui.PricingCard" {
			continue
		}
		c := fieldsOf(pc, 0)
		plan := c.putStrs(nil,
			"name", "Name", "price", "Price", "period", "Period", "description", "Description",
			"cta_text", "CTALabel", "cta_href", "CTAHref")
		putStrs(plan, "features", appspec.AstStringSlice(c["Features"]))
		putBool(plan, "featured", c.bool("Featured"))
		plans = append(plans, plan)
	}
	return block("pricing", map[string]any{"plans": plans})
}

func reverseAuthCard(call *ast.CallExpr) appspec.AppSpecBlock {
	c := fieldsOf(call, 0)
	action, next, forgot := reverseAuthForm(c.call("Body"))
	footerHref := htmlAttr(rawString(c["Footer"]), "href")
	if footerHref == "" {
		if link := c.call("Footer"); link != nil && callSel(link) == "ui.Link" {
			footerHref = fieldsOf(link, 0).str("Href")
		}
	}
	kind, hrefKey := "login_form", "register_href"
	if u, err := url.Parse(action); err == nil && path.Base(u.Path) == appspec.AuthRegisterSegment {
		kind, hrefKey = "signup_form", "login_href"
	}
	return appspec.AppSpecBlock{Kind: kind, Text: c.str("Title"), Props: props2("action", action, "next", next, hrefKey, footerHref, "forgot_href", forgot)}
}

func reverseAuthForm(form *ast.CallExpr) (action, next, forgot string) {
	if form == nil || callSel(form) != "ui.Form" {
		return "", "", ""
	}
	action = fieldsOf(form, 0).str("Action")
	for _, arg := range form.Args[1:] {
		child, ok := arg.(*ast.CallExpr)
		if !ok {
			continue
		}
		switch callSel(child) {
		case "ui.Link":
			forgot = fieldsOf(child, 0).str("Href")
		case "html.Input":
			if ic := fieldsOf(child, 0); ic.str("Name") == "next" {
				v := ic["Value"]
				if pathOr, ok := v.(*ast.CallExpr); ok && callSel(pathOr) == "handler.SafeRelativePathOr" && len(pathOr.Args) == 2 {
					v = pathOr.Args[1]
				}
				next = appspec.AstString(v)
			}
		}
	}
	return action, next, forgot
}

func rawString(e ast.Expr) string {
	if call, ok := e.(*ast.CallExpr); ok && callSel(call) == "render.Raw" && len(call.Args) == 1 {
		return appspec.AstString(call.Args[0])
	}
	return ""
}

func htmlAttr(html, attr string) string {
	if _, rest, ok := strings.Cut(html, attr+`="`); ok {
		if val, _, closed := strings.Cut(rest, `"`); closed {
			return val
		}
	}
	return ""
}

func reverseRenderTag(call *ast.CallExpr) (appspec.AppSpecBlock, bool) {
	switch appspec.AstString(call.Args[0]) {
	case "p":
		return appspec.AppSpecBlock{Type: "paragraph", Text: renderTextArg(call.Args[len(call.Args)-1])}, true
	case "section":
		if len(call.Args) != 3 {
			return appspec.AppSpecBlock{}, false
		}
		return appspec.AppSpecBlock{Type: "section", Class: tagAttrClass(call.Args[1]), Text: renderTextArg(call.Args[2])}, true
	case "div":
		return reverseChartDiv(call.Args[2:])
	}
	return appspec.AppSpecBlock{}, false
}

func reverseChartDiv(args []ast.Expr) (appspec.AppSpecBlock, bool) {
	var chart appspec.AppSpecBlock
	var title string
	for _, arg := range args {
		child, ok := arg.(*ast.CallExpr)
		if !ok {
			continue
		}
		if callSel(child) == "html.Heading" && len(child.Args) > 0 {
			title = renderTextArg(child.Args[len(child.Args)-1])
		} else if chart.Kind == "" {
			chart, _ = reverseChartCall(child)
		}
	}
	if chart.Kind == "" {
		return appspec.AppSpecBlock{}, false
	}
	putStr(chart.Props, "title", title)
	return chart, true
}

func tagAttrClass(e ast.Expr) string {
	if lit, ok := e.(*ast.CompositeLit); ok {
		for _, el := range lit.Elts {
			if kv, ok := el.(*ast.KeyValueExpr); ok && appspec.AstString(kv.Key) == "class" {
				return appspec.AstString(kv.Value)
			}
		}
	}
	return ""
}

func reverseChartCall(call *ast.CallExpr) (appspec.AppSpecBlock, bool) {
	if appgen.IdentName(call.Fun) == "lineChart" || callSel(call) == "appUI.LineChart" {
		return block("line_chart", map[string]any{"source": chartSource(call)}), true
	}
	kind := chartKindBySel[callSel(call)]
	if kind == "" {
		return appspec.AppSpecBlock{}, false
	}
	props := map[string]any{}
	cfg := fieldsOf(call, 0)
	if dataCall := cfg.call("Bars"); dataCall != nil {
		props["source"] = chartSource(dataCall)
	} else if dataCall := cfg.call("Slices"); dataCall != nil {
		props["source"] = chartSource(dataCall)
	}
	return block(kind, props), true
}

func chartSource(dataCall *ast.CallExpr) map[string]any {
	if len(dataCall.Args) != 3 {
		return map[string]any{}
	}
	return props2("entity", appspec.AstString(dataCall.Args[1]), "group_by", appspec.AstString(dataCall.Args[2]))
}

type astFields map[string]ast.Expr

func fieldsOf(call *ast.CallExpr, i int) astFields {
	if i < len(call.Args) {
		return astFields(appspec.FieldVals(call.Args[i]))
	}
	return astFields{}
}

func cfgOf(call *ast.CallExpr, i int) map[string]ast.Expr { return fieldsOf(call, i) }

func (f astFields) str(k string) string            { return appspec.AstString(f[k]) }
func (f astFields) bool(k string) bool             { return appspec.AstBool(f[k]) }
func (f astFields) sel(k string) string            { return appspec.AstSelName(f[k]) }
func (f astFields) call(k string) *ast.CallExpr    { c, _ := f[k].(*ast.CallExpr); return c }
func (f astFields) lit(k string) *ast.CompositeLit { l, _ := f[k].(*ast.CompositeLit); return l }
func (f astFields) putStrs(dst map[string]any, pairs ...string) map[string]any {
	if dst == nil {
		dst = map[string]any{}
	}
	for i := 0; i+1 < len(pairs); i += 2 {
		putStr(dst, pairs[i], f.str(pairs[i+1]))
	}
	return dst
}

func block(kind string, props map[string]any) appspec.AppSpecBlock {
	return appspec.AppSpecBlock{Kind: kind, Props: props}
}

func props2(kv ...string) map[string]any {
	m := map[string]any{}
	for i := 0; i+1 < len(kv); i += 2 {
		putStr(m, kv[i], kv[i+1])
	}
	return m
}

func renderTextArg(e ast.Expr) string {
	if call, ok := e.(*ast.CallExpr); ok && callSel(call) == "render.Text" && len(call.Args) == 1 {
		return appspec.AstString(call.Args[0])
	}
	return ""
}

func buttonVariant(e ast.Expr) string { return buttonVariantMap[appspec.AstSelName(e)] }
