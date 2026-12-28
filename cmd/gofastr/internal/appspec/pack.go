package appspec

import (
	"go/ast"
	"go/token"
	"math"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework"
	fwentity "github.com/DonaldMurillo/gofastr/framework/entity"
)

func AstString(e ast.Expr) string {
	if lit, ok := e.(*ast.BasicLit); ok && lit.Kind == token.STRING {
		if s, err := strconv.Unquote(lit.Value); err == nil {
			return s
		}
	}
	return ""
}

func astAccessPerm(e ast.Expr) string {
	if sel, ok := e.(*ast.SelectorExpr); ok && sel.Sel.Name == "Anyone" {
		if pkg, ok := sel.X.(*ast.Ident); ok && (pkg.Name == "framework" || pkg.Name == "entity") {
			return fwentity.Anyone
		}
	}
	return AstString(e)
}

func AstBool(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == "true"
}

// AstSelName returns the trailing identifier of pkg.Name, or a bare ident's name.
func AstSelName(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.SelectorExpr:
		return t.Sel.Name
	case *ast.Ident:
		return t.Name
	}
	return ""
}

func astPtrCallFloat(e ast.Expr) (float64, bool) {
	if call, ok := e.(*ast.CallExpr); ok && len(call.Args) == 1 {
		return astFloat(call.Args[0])
	}
	return 0, false
}

func astPtrCallBool(e ast.Expr) (bool, bool) {
	if call, ok := e.(*ast.CallExpr); ok && len(call.Args) == 1 {
		return AstBool(call.Args[0]), true
	}
	return false, false
}

func astFloat(e ast.Expr) (float64, bool) {
	if text, kind, ok := numberLit(e); ok && (kind == token.FLOAT || kind == token.INT) {
		f, err := strconv.ParseFloat(text, 64)
		return f, err == nil
	}
	return 0, false
}

func numberLit(e ast.Expr) (string, token.Token, bool) {
	sign := ""
	if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.SUB {
		sign, e = "-", u.X
	}
	lit, ok := e.(*ast.BasicLit)
	if !ok || (lit.Kind != token.INT && lit.Kind != token.FLOAT) {
		return "", token.ILLEGAL, false
	}
	return sign + strings.ReplaceAll(lit.Value, "_", ""), lit.Kind, true
}

func AstStringSlice(e ast.Expr) []string {
	cl, ok := e.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(cl.Elts))
	for _, el := range cl.Elts {
		out = append(out, AstString(el))
	}
	return out
}

// AstAny reads a literal as the YAML parser's types: string, int64, float64, bool, nil, map[string]any, []any.
func AstAny(e ast.Expr) any {
	if text, kind, ok := numberLit(e); ok {
		return parseAstNumber(text, kind)
	}
	switch t := e.(type) {
	case *ast.BasicLit:
		if t.Kind == token.STRING {
			if s, err := strconv.Unquote(t.Value); err == nil {
				return s
			}
		}
		return t.Value
	case *ast.Ident:
		return astIdentAny(t.Name)
	case *ast.CompositeLit:
		return astCompositeAny(t)
	}
	return nil
}

func parseAstNumber(text string, kind token.Token) any {
	if kind == token.INT {
		if i, err := strconv.ParseInt(text, 0, 64); err == nil {
			return i
		}
	} else if f, err := strconv.ParseFloat(text, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
		return f
	}
	return text
}

func astIdentAny(name string) any {
	switch name {
	case "true":
		return true
	case "false":
		return false
	case "nil":
		return nil
	}
	return name
}

func astCompositeAny(t *ast.CompositeLit) any {
	_, isMap := t.Type.(*ast.MapType)
	if !isMap && len(t.Elts) > 0 {
		_, isMap = t.Elts[0].(*ast.KeyValueExpr)
	}
	if isMap {
		m := map[string]any{}
		for _, el := range t.Elts {
			if kv, ok := el.(*ast.KeyValueExpr); ok {
				m[AstString(kv.Key)] = AstAny(kv.Value)
			}
		}
		return m
	}
	out := make([]any, 0, len(t.Elts))
	for _, el := range t.Elts {
		out = append(out, AstAny(el))
	}
	return out
}

func unwrapBuilderCalls(e ast.Expr) (ast.Expr, map[string][]ast.Expr) {
	builders := map[string][]ast.Expr{}
	for {
		call, ok := e.(*ast.CallExpr)
		if !ok {
			return e, builders
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return e, builders
		}
		builders[sel.Sel.Name] = call.Args
		e = sel.X
	}
}

// FieldVals returns the key to value expressions of a struct literal, builder calls unwrapped.
func FieldVals(e ast.Expr) map[string]ast.Expr {
	out := map[string]ast.Expr{}
	e, _ = unwrapBuilderCalls(e)
	if ptr, ok := e.(*ast.UnaryExpr); ok && ptr.Op == token.AND {
		e = ptr.X
	}
	cl, ok := e.(*ast.CompositeLit)
	if !ok {
		return out
	}
	for _, el := range cl.Elts {
		if kv, ok := el.(*ast.KeyValueExpr); ok {
			if id, ok := kv.Key.(*ast.Ident); ok {
				out[id.Name] = kv.Value
			}
		}
	}
	return out
}

var schemaTypeToYAML = map[string]string{
	"String": "string", "Text": "text", "Int": "int", "Float": "float",
	"Decimal": "decimal", "Bool": "bool", "Enum": "enum", "UUID": "uuid",
	"Timestamp": "timestamp", "Date": "date", "JSON": "json",
	"Relation": "relation", "Image": "image", "File": "file",
}

func relationTypeFromConstName(name string) (framework.RelationType, bool) {
	for _, k := range RelationKinds {
		if k.ConstName == name {
			return k.Typ, true
		}
	}
	return framework.RelManyToOne, false
}

func packDisplayFromExpr(e ast.Expr) *fwentity.DisplayConfig {
	d := FieldVals(e)
	out := &fwentity.DisplayConfig{
		Singular: AstString(d["Singular"]), Plural: AstString(d["Plural"]),
		TitleFields: AstStringSlice(d["TitleFields"]), Description: AstString(d["Description"]),
		Columns: AstStringSlice(d["Columns"]), Facets: AstStringSlice(d["Facets"]),
		NoDuplicate: AstBool(d["NoDuplicate"]), NoBulk: AstBool(d["NoBulk"]),
		PageSizes: astIntSlice(d["PageSizes"]),
		Views:     packDisplayViews(d["Views"]),
		Fields:    packDisplayFields(d["Fields"]),
	}
	if v, ok := d["Nav"]; ok {
		out.Nav = packDisplayNav(v)
	}
	if v, ok := d["Form"]; ok {
		f := FieldVals(v)
		out.Form = &fwentity.EntityForm{Main: packFormItems(f["Main"]), Side: packFormItems(f["Side"])}
	}
	if v, ok := d["Card"]; ok {
		c := FieldVals(v)
		out.Card = &fwentity.CardFields{
			Title: AstString(c["Title"]), Subtitle: AstString(c["Subtitle"]),
			Badge: AstString(c["Badge"]), Meta: AstStringSlice(c["Meta"]),
		}
	}
	if displayIsEmpty(out) {
		return nil
	}
	return out
}

func astIntSlice(e ast.Expr) []int {
	cl, ok := unwrapPtr(e).(*ast.CompositeLit)
	if !ok {
		return nil
	}
	var out []int
	for _, elt := range cl.Elts {
		if n, ok := AstInt(elt); ok {
			out = append(out, n)
		}
	}
	return out
}

func packDisplayNav(v ast.Expr) *fwentity.EntityNav {
	n := FieldVals(v)
	nav := &fwentity.EntityNav{
		Group: AstString(n["Group"]), Icon: AstString(n["Icon"]),
		Hide: AstBool(n["Hide"]), HideCount: AstBool(n["HideCount"]),
	}
	if order, ok := AstInt(n["Order"]); ok {
		nav.Order = order
	}
	return nav
}

func packCompositeSlice[T any](v ast.Expr, decode func(map[string]ast.Expr) T) []T {
	cl, ok := unwrapPtr(v).(*ast.CompositeLit)
	if !ok {
		return nil
	}
	out := make([]T, 0, len(cl.Elts))
	for _, elt := range cl.Elts {
		out = append(out, decode(FieldVals(elt)))
	}
	return out
}

func packDisplayViews(v ast.Expr) []fwentity.ListView {
	cl, ok := unwrapPtr(v).(*ast.CompositeLit)
	if !ok {
		return nil
	}
	views := make([]fwentity.ListView, 0, len(cl.Elts))
	for _, elt := range cl.Elts {
		m := FieldVals(elt)
		lv := fwentity.ListView{
			Key: AstString(m["Key"]), Label: AstString(m["Label"]),
			Where: AstString(m["Where"]), Sort: AstString(m["Sort"]),
			As: AstString(m["As"]), Default: AstBool(m["Default"]),
		}
		views = append(views, lv)
	}
	return views
}

func packDisplayFields(v ast.Expr) map[string]fwentity.FieldDisplay {
	cl, ok := unwrapPtr(v).(*ast.CompositeLit)
	if !ok {
		return nil
	}
	out := map[string]fwentity.FieldDisplay{}
	for _, elt := range cl.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		h := FieldVals(kv.Value)
		out[AstString(kv.Key)] = fwentity.FieldDisplay{
			Label: AstString(h["Label"]), Help: AstString(h["Help"]),
			Placeholder: AstString(h["Placeholder"]), Locked: AstBool(h["Locked"]),
			Omit: AstBool(h["Omit"]), ShowWhen: AstString(h["ShowWhen"]), Input: AstString(h["Input"]),
		}
	}
	return out
}

func packFormItems(e ast.Expr) []fwentity.FormItem {
	return packCompositeSlice(e, func(m map[string]ast.Expr) fwentity.FormItem {
		return fwentity.FormItem{
			Field: AstString(m["Field"]), Row: AstStringSlice(m["Row"]),
			Section: AstString(m["Section"]), Help: AstString(m["Help"]),
			Collapsed: AstBool(m["Collapsed"]), Items: packFormItems(m["Items"]),
		}
	})
}

func packStatesFromExpr(e ast.Expr) *fwentity.StatesConfig {
	s := FieldVals(e)
	out := &fwentity.StatesConfig{
		Field:    AstString(s["Field"]),
		Initial:  AstStringSlice(s["Initial"]),
		Advisory: AstBool(s["Advisory"]),
		Transitions: packCompositeSlice(s["Transitions"], func(m map[string]ast.Expr) fwentity.Transition {
			return fwentity.Transition{
				Key: AstString(m["Key"]), Label: AstString(m["Label"]),
				From: AstStringSlice(m["From"]), To: AstString(m["To"]),
				Stamp: AstString(m["Stamp"]), Variant: AstString(m["Variant"]),
				Permission: AstString(m["Permission"]), System: AstBool(m["System"]),
			}
		}),
	}
	if out.Field == "" {
		return nil
	}
	return out
}

func unwrapPtr(e ast.Expr) ast.Expr {
	if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
		return u.X
	}
	return e
}

func displayIsEmpty(d *fwentity.DisplayConfig) bool {
	return d.Singular == "" && d.Plural == "" && len(d.TitleFields) == 0 && d.Description == "" &&
		len(d.Columns) == 0 && len(d.Views) == 0 && len(d.Facets) == 0 && len(d.Fields) == 0 &&
		len(d.PageSizes) == 0 && !d.NoDuplicate && !d.NoBulk &&
		d.Nav == nil && d.Form == nil && d.Card == nil
}

// PackEntityDeclFromCall rebuilds an EntityDeclaration from an app.Entity(name, config) call.
func PackEntityDeclFromCall(call *ast.CallExpr) (framework.EntityDeclaration, error) {
	config, builders := unwrapBuilderCalls(call.Args[1])
	cfg := FieldVals(config)
	decl := framework.EntityDeclaration{
		Name: AstString(call.Args[0]), Table: AstString(cfg["Table"]),
		PrimaryKey: AstStringSlice(cfg["PrimaryKey"]), SearchFields: AstStringSlice(cfg["SearchFields"]),
		StrictInput: AstBool(cfg["StrictInput"]), Timestamps: packTimestamps(cfg, builders),
		Scope: packScopeDecl(cfg["Scope"]), Exposure: packExposureDecl(cfg["Exposure"]), Pagination: packPaginationDecl(cfg["Pagination"]),
		Fields: packReadFields(cfg["Fields"]), Relations: packReadRelations(cfg["Relations"]), Indices: packReadIndices(cfg["Indices"]),
		Display: packDisplayFromExpr(cfg["Display"]), States: packStatesFromExpr(cfg["States"]),
	}
	if m, ok := AstAny(cfg["Properties"]).(map[string]any); ok && len(m) > 0 {
		decl.Properties = m
	}
	return decl, unreadableSetting(call)
}

func packScopeDecl(v ast.Expr) *framework.ScopeDeclaration {
	s := FieldVals(v)
	scope := &framework.ScopeDeclaration{
		SoftDelete: AstBool(s["SoftDelete"]), MultiTenant: AstBool(s["MultiTenant"]),
		TenantField: AstString(s["TenantField"]), OwnerField: AstString(s["OwnerField"]),
		CrossOwnerRead: AstString(s["CrossOwnerRead"]),
	}
	if *scope == (framework.ScopeDeclaration{}) {
		return nil
	}
	return scope
}

func packPaginationDecl(v ast.Expr) *framework.PaginationDeclaration {
	p := FieldVals(v)
	pagination := &framework.PaginationDeclaration{
		CursorField: AstString(p["CursorField"]), CursorFields: AstStringSlice(p["CursorFields"]),
	}
	if limit, ok := AstInt(p["MaxListLimit"]); ok {
		pagination.MaxListLimit = limit
	}
	if pagination.CursorField == "" && len(pagination.CursorFields) == 0 && pagination.MaxListLimit == 0 {
		return nil
	}
	return pagination
}

func packTimestamps(cfg map[string]ast.Expr, builders map[string][]ast.Expr) *bool {
	if args, ok := builders["WithTimestamps"]; ok && len(args) == 1 {
		b := AstBool(args[0])
		return &b
	}
	if b, ok := astPtrCallBool(cfg["Timestamps"]); ok {
		return &b
	}
	return nil
}

func packExposureDecl(v ast.Expr) *framework.ExposureDeclaration {
	x := FieldVals(v)
	exposure := &framework.ExposureDeclaration{
		MCP: AstBool(x["MCP"]), Public: AstBool(x["Public"]), Reader: AstBool(x["Reader"]),
		Access: packAccessDecl(x["Access"]), ReadScope: packReadScopeDecl(x["ReadScope"]),
	}
	if crud, ok := astPtrCallBool(x["CRUD"]); ok {
		exposure.CRUD = &crud
	}
	if *exposure == (framework.ExposureDeclaration{}) {
		return nil
	}
	return exposure
}

func packAccessDecl(v ast.Expr) *framework.AccessDeclaration {
	if v == nil {
		return nil
	}
	a := FieldVals(v)
	return &framework.AccessDeclaration{
		Read: astAccessPerm(a["Read"]), Create: astAccessPerm(a["Create"]),
		Update: astAccessPerm(a["Update"]), Delete: astAccessPerm(a["Delete"]),
	}
}

func packReadScopeDecl(v ast.Expr) *framework.ReadScopeDeclaration {
	r := FieldVals(v)
	rs := &framework.ReadScopeDeclaration{
		Unrestricted: AstString(r["Unrestricted"]),
		Filter: packCompositeSlice(r["Filter"], func(p map[string]ast.Expr) framework.RowPredicateDeclaration {
			return framework.RowPredicateDeclaration{
				Field: AstString(p["Field"]), Op: AstString(p["Op"]),
				Value: AstString(p["Value"]), Values: AstStringSlice(p["Values"]),
			}
		}),
	}
	if rs.Unrestricted == "" && len(rs.Filter) == 0 {
		return nil
	}
	return rs
}

var packHeldFieldKeys = keySet(
	"Name", "Type", "Required", "Unique", "Default", "AutoGenerate", "ReadOnly", "Hidden", "NoQuery",
	"Max", "Min", "Pattern", "Values", "To", "Many",
)

func packZeroLiteral(e ast.Expr) bool {
	switch t := e.(type) {
	case *ast.BasicLit:
		return t.Value == `""` || t.Value == "``" || t.Value == "0"
	case *ast.Ident:
		return t.Name == "false" || t.Name == "nil"
	}
	return false
}

func packReadFields(e ast.Expr) []framework.FieldDeclaration {
	return packCompositeSlice(e, func(fv map[string]ast.Expr) framework.FieldDeclaration {
		typ := "string"
		if v, set := fv["Type"]; set {
			typ = schemaTypeToYAML[AstSelName(v)]
		}
		return framework.FieldDeclaration{
			Name: AstString(fv["Name"]), Type: typ, Required: AstBool(fv["Required"]), Unique: AstBool(fv["Unique"]),
			ReadOnly: AstBool(fv["ReadOnly"]), Hidden: AstBool(fv["Hidden"]), NoQuery: AstBool(fv["NoQuery"]),
			Pattern: AstString(fv["Pattern"]), To: AstString(fv["To"]), Many: AstBool(fv["Many"]),
			Default: AstAny(fv["Default"]), Values: AstStringSlice(fv["Values"]),
			Max: packFieldBound(fv["Max"]), Min: packFieldBound(fv["Min"]),
			AutoGenerate: autoGenConstToYAML[AstSelName(fv["AutoGenerate"])],
		}
	})
}

func packFieldBound(v ast.Expr) *float64 {
	if n, ok := astPtrCallFloat(v); ok {
		return &n
	}
	return nil
}

var autoGenConstToYAML = map[string]string{
	"AutoNone": "", "AutoUUID": "uuid", "AutoTimestamp": "timestamp", "AutoIncrement": "increment",
}

func packReadIndices(e ast.Expr) []framework.Index {
	return packCompositeSlice(e, func(iv map[string]ast.Expr) framework.Index {
		return framework.Index{
			Name: AstString(iv["Name"]), Columns: AstStringSlice(iv["Columns"]),
			Unique: AstBool(iv["Unique"]), Expression: AstString(iv["Expression"]),
		}
	})
}

var onDeleteConstMap = map[string]framework.OnDeleteAction{
	"OnDeleteCascade": framework.OnDeleteCascade, "OnDeleteSetNull": framework.OnDeleteSetNull,
	"OnDeleteRestrict": framework.OnDeleteRestrict, "OnDeleteNoAction": framework.OnDeleteNoAction,
}

func packReadRelations(e ast.Expr) []framework.Relation {
	return packCompositeSlice(e, func(rv map[string]ast.Expr) framework.Relation {
		typ, _ := relationTypeFromConstName(AstSelName(rv["Type"]))
		return framework.Relation{
			Type: typ, Name: AstString(rv["Name"]),
			Entity: AstString(rv["Entity"]), ForeignKey: AstStringSlice(rv["ForeignKey"]),
			Through: AstString(rv["Through"]), LocalKey: AstString(rv["LocalKey"]),
			ForeignKeyTarget: AstString(rv["ForeignKeyTarget"]), OnDelete: onDeleteConstMap[AstSelName(rv["OnDelete"])],
			CascadeWrite: AstBool(rv["CascadeWrite"]), Hidden: AstBool(rv["Hidden"]),
		}
	})
}

func AstInt(e ast.Expr) (int, bool) {
	if text, kind, ok := numberLit(e); ok && kind == token.INT {
		if n, err := strconv.ParseInt(text, 0, strconv.IntSize); err == nil {
			return int(n), true
		}
	}
	return 0, false
}
