package appspec

import (
	"fmt"
	"go/ast"
	"go/token"
	"maps"
	"math"
	"slices"
	"strconv"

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
	return sign + lit.Value, lit.Kind, true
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
		if i, err := strconv.ParseInt(text, 10, 64); err == nil {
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

func relationTypeFromConstName(name string) framework.RelationType {
	for _, k := range RelationKinds {
		if k.ConstName == name {
			return k.Typ
		}
	}
	return framework.RelManyToOne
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

// UnreadableError names the entity and key pack could not read.
type UnreadableError struct {
	Entity, Key string
	Err         error
}

func (e *UnreadableError) Error() string {
	return fmt.Sprintf("entity %q: %s: %v", e.Entity, e.Key, e.Err)
}
func (e *UnreadableError) Unwrap() error { return e.Err }

// PackEntityDeclFromCall rebuilds an EntityDeclaration from an app.Entity(name, config) call.
func PackEntityDeclFromCall(call *ast.CallExpr) (framework.EntityDeclaration, error) {
	decl := framework.EntityDeclaration{Name: AstString(call.Args[0])}
	if _, err := keyedLiteralFields(call.Args[1]); err != nil {
		return decl, &UnreadableError{Entity: decl.Name, Key: "config", Err: err}
	}
	_, builders := unwrapBuilderCalls(call.Args[1])
	cfg := FieldVals(call.Args[1])
	packEntityKeys(&decl, cfg)
	if v, ok := cfg["Scope"]; ok {
		decl.Scope = packScopeDecl(v)
	}
	if v, ok := cfg["Pagination"]; ok {
		decl.Pagination = packPaginationDecl(v)
	}
	packEntityExtras(&decl, cfg)
	decl.Timestamps = packTimestamps(cfg, builders)
	var unreadable error
	strict, err := astLiteralFlag(cfg["StrictInput"])
	if err != nil {
		unreadable = &UnreadableError{Entity: decl.Name, Key: "StrictInput", Err: err}
	}
	decl.StrictInput = strict
	if v, ok := cfg["Exposure"]; ok {
		exposure, err := packExposureDecl(v)
		if err != nil {
			unreadable = &UnreadableError{Entity: decl.Name, Key: "Exposure", Err: err}
		}
		decl.Exposure = exposure
	}
	decl, err = packEntityLists(decl, cfg)
	if err != nil {
		return decl, err
	}
	return decl, unreadable
}

func packEntityKeys(decl *framework.EntityDeclaration, cfg map[string]ast.Expr) {
	decl.Table = AstString(cfg["Table"])
	decl.PrimaryKey = AstStringSlice(cfg["PrimaryKey"])
	decl.SearchFields = AstStringSlice(cfg["SearchFields"])
}

func packEntityExtras(decl *framework.EntityDeclaration, cfg map[string]ast.Expr) {
	if v, ok := cfg["Display"]; ok {
		decl.Display = packDisplayFromExpr(v)
	}
	if v, ok := cfg["States"]; ok {
		decl.States = packStatesFromExpr(v)
	}
	if m, ok := AstAny(cfg["Properties"]).(map[string]any); ok && len(m) > 0 {
		decl.Properties = m
	}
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

func packExposureDecl(v ast.Expr) (*framework.ExposureDeclaration, error) {
	x, err := literalFields(v)
	if err != nil {
		return nil, fmt.Errorf("Exposure: %w", err)
	}
	exposure := &framework.ExposureDeclaration{}
	for _, flag := range []boolDst{{"MCP", &exposure.MCP}, {"Public", &exposure.Public}, {"Reader", &exposure.Reader}} {
		if *flag.dst, err = astLiteralFlag(x[flag.key]); err != nil {
			return nil, fmt.Errorf("Exposure.%s: %w", flag.key, err)
		}
	}
	if exposure.CRUD, err = astCRUDFlag(x["CRUD"]); err != nil {
		return nil, fmt.Errorf("Exposure.CRUD: %w", err)
	}
	if exposure.Access, err = packAccessDecl(x["Access"]); err != nil {
		return nil, fmt.Errorf("Exposure.%w", err)
	}
	if exposure.ReadScope, err = packReadScopeDecl(x["ReadScope"]); err != nil {
		return nil, fmt.Errorf("Exposure.%w", err)
	}
	if *exposure == (framework.ExposureDeclaration{}) {
		return nil, nil
	}
	return exposure, nil
}

func literalFields(e ast.Expr) (map[string]ast.Expr, error) {
	if e == nil || isNilIdent(e) {
		return map[string]ast.Expr{}, nil
	}
	if _, builders := unwrapBuilderCalls(e); len(builders) > 0 {
		return nil, fmt.Errorf("pack cannot read what a method call sets here; write the value as a struct literal")
	}
	return keyedLiteralFields(e)
}

func keyedLiteralFields(e ast.Expr) (map[string]ast.Expr, error) {
	inner, _ := unwrapBuilderCalls(e)
	if ptr, ok := inner.(*ast.UnaryExpr); ok && ptr.Op == token.AND {
		inner = ptr.X
	}
	cl, ok := inner.(*ast.CompositeLit)
	if !ok {
		return nil, fmt.Errorf("pack reads only an inline struct literal here; write the value inline")
	}
	for _, el := range cl.Elts {
		if kv, ok := el.(*ast.KeyValueExpr); !ok || !isIdent(kv.Key) {
			return nil, fmt.Errorf("pack reads only keyed struct fields here; name each field")
		}
	}
	return FieldVals(e), nil
}

func isPtrHelper(fun ast.Expr) bool {
	id, ok := fun.(*ast.Ident)
	return ok && (id.Name == "boolPtr" || id.Name == "new")
}

func isIdent(e ast.Expr) bool    { _, ok := e.(*ast.Ident); return ok }
func isNilIdent(e ast.Expr) bool { id, ok := e.(*ast.Ident); return ok && id.Name == "nil" }

func astLiteralFlag(e ast.Expr) (bool, error) {
	if e == nil {
		return false, nil
	}
	if id, ok := e.(*ast.Ident); ok && (id.Name == "true" || id.Name == "false") {
		return id.Name == "true", nil
	}
	return false, fmt.Errorf("pack reads only the literal true or false here; write the value inline")
}

func astCRUDFlag(e ast.Expr) (*bool, error) {
	if e == nil || isNilIdent(e) {
		return nil, nil
	}
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 || !isPtrHelper(call.Fun) {
		return nil, fmt.Errorf("pack reads only boolPtr(true|false) or new(true|false) here; write the value inline")
	}
	on, err := astLiteralFlag(call.Args[0])
	if err != nil {
		return nil, err
	}
	return &on, nil
}

func astLiteralString(e ast.Expr) (string, error) {
	if e == nil {
		return "", nil
	}
	if lit, ok := e.(*ast.BasicLit); ok && lit.Kind == token.STRING {
		return strconv.Unquote(lit.Value)
	}
	return "", fmt.Errorf("pack reads only a string literal here; write the value inline")
}

func packAccessDecl(v ast.Expr) (*framework.AccessDeclaration, error) {
	if v == nil {
		return nil, nil
	}
	a, err := literalFields(v)
	if err != nil {
		return nil, fmt.Errorf("Access: %w", err)
	}
	out := &framework.AccessDeclaration{}
	for _, perm := range []scalarDst{{"Read", &out.Read}, {"Create", &out.Create}, {"Update", &out.Update}, {"Delete", &out.Delete}} {
		if *perm.dst, err = astLiteralPerm(a[perm.key]); err != nil {
			return nil, fmt.Errorf("Access.%s: %w", perm.key, err)
		}
	}
	return out, nil
}

func astLiteralPerm(e ast.Expr) (string, error) {
	if p := astAccessPerm(e); p == fwentity.Anyone {
		return p, nil
	}
	return astLiteralString(e)
}

func packReadScopeDecl(v ast.Expr) (*framework.ReadScopeDeclaration, error) {
	if v == nil {
		return nil, nil
	}
	r, err := literalFields(v)
	if err != nil {
		return nil, fmt.Errorf("ReadScope: %w", err)
	}
	rs := &framework.ReadScopeDeclaration{}
	if rs.Unrestricted, err = astLiteralString(r["Unrestricted"]); err != nil {
		return nil, fmt.Errorf("ReadScope.Unrestricted: %w", err)
	}
	if rs.Filter, err = packRowPredicates(r["Filter"]); err != nil {
		return nil, fmt.Errorf("ReadScope.Filter: %w", err)
	}
	if rs.Unrestricted == "" && len(rs.Filter) == 0 {
		return nil, nil
	}
	return rs, nil
}

func packRowPredicates(v ast.Expr) ([]framework.RowPredicateDeclaration, error) {
	if v == nil || isNilIdent(v) {
		return nil, nil
	}
	cl, ok := v.(*ast.CompositeLit)
	if !ok {
		return nil, fmt.Errorf("pack reads only an inline slice literal here; write the value inline")
	}
	out := make([]framework.RowPredicateDeclaration, 0, len(cl.Elts))
	for _, item := range cl.Elts {
		pred, err := packRowPredicate(item)
		if err != nil {
			return nil, err
		}
		out = append(out, pred)
	}
	return out, nil
}

func packRowPredicate(item ast.Expr) (framework.RowPredicateDeclaration, error) {
	var pred framework.RowPredicateDeclaration
	p, err := literalFields(item)
	if err != nil {
		return pred, err
	}
	for _, f := range []scalarDst{{"Field", &pred.Field}, {"Op", &pred.Op}, {"Value", &pred.Value}} {
		if *f.dst, err = astLiteralString(p[f.key]); err != nil {
			return pred, fmt.Errorf("%s: %w", f.key, err)
		}
	}
	if pred.Values, err = astLiteralStrings(p["Values"]); err != nil {
		return pred, fmt.Errorf("Values: %w", err)
	}
	return pred, nil
}

func astLiteralStrings(e ast.Expr) ([]string, error) {
	if e == nil || isNilIdent(e) {
		return nil, nil
	}
	cl, ok := e.(*ast.CompositeLit)
	if !ok {
		return nil, fmt.Errorf("pack reads only an inline slice of string literals here; write the value inline")
	}
	out := make([]string, 0, len(cl.Elts))
	for _, el := range cl.Elts {
		s, err := astLiteralString(el)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

func packEntityLists(decl framework.EntityDeclaration, cfg map[string]ast.Expr) (framework.EntityDeclaration, error) {
	var err error
	if v, ok := cfg["Fields"]; ok {
		if decl.Fields, err = packReadFields(v); err != nil {
			return decl, err
		}
	}
	if v, ok := cfg["Relations"]; ok {
		if decl.Relations, err = packReadRelations(v); err != nil {
			return decl, err
		}
	}
	if v, ok := cfg["Indices"]; ok {
		if decl.Indices, err = packReadIndices(v); err != nil {
			return decl, &UnreadableError{Entity: decl.Name, Key: "Indices", Err: err}
		}
	}
	return decl, nil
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

func packReadFields(e ast.Expr) ([]framework.FieldDeclaration, error) {
	cl, ok := e.(*ast.CompositeLit)
	if !ok {
		return nil, nil
	}
	out := make([]framework.FieldDeclaration, 0, len(cl.Elts))
	for _, el := range cl.Elts {
		f, err := packReadField(FieldVals(el))
		if err != nil {
			return out, err
		}
		out = append(out, f)
	}
	return out, nil
}

func packReadField(fv map[string]ast.Expr) (framework.FieldDeclaration, error) {
	name := AstString(fv["Name"])
	for _, key := range slices.Sorted(maps.Keys(fv)) {
		if !packHeldFieldKeys[key] && !packZeroLiteral(fv[key]) {
			return framework.FieldDeclaration{}, fmt.Errorf("field %q: schema.Field key %s has no app spec equivalent; pack would drop it", name, key)
		}
	}
	typeName := "String"
	if v, set := fv["Type"]; set {
		typeName = AstSelName(v)
	}
	typ, ok := schemaTypeToYAML[typeName]
	if !ok {
		return framework.FieldDeclaration{}, fmt.Errorf("field %q: Type %s has no app spec name", name, typeName)
	}
	maxVal, err := packFieldBound(name, "Max", fv["Max"])
	if err != nil {
		return framework.FieldDeclaration{}, err
	}
	minVal, err := packFieldBound(name, "Min", fv["Min"])
	if err != nil {
		return framework.FieldDeclaration{}, err
	}
	autoGen, err := packFieldAutoGen(name, fv["AutoGenerate"])
	if err != nil {
		return framework.FieldDeclaration{}, err
	}
	return framework.FieldDeclaration{
		Name: name, Type: typ, Required: AstBool(fv["Required"]), Unique: AstBool(fv["Unique"]),
		ReadOnly: AstBool(fv["ReadOnly"]), Hidden: AstBool(fv["Hidden"]), NoQuery: AstBool(fv["NoQuery"]),
		Pattern: AstString(fv["Pattern"]), To: AstString(fv["To"]), Many: AstBool(fv["Many"]),
		Default: AstAny(fv["Default"]), Values: AstStringSlice(fv["Values"]),
		Max: maxVal, Min: minVal, AutoGenerate: autoGen,
	}, nil
}

func packFieldBound(fieldName, key string, v ast.Expr) (*float64, error) {
	if v == nil || packZeroLiteral(v) {
		return nil, nil
	}
	n, ok := astPtrCallFloat(v)
	if !ok {
		return nil, fmt.Errorf("field %q: %s is not a literal number pack can read", fieldName, key)
	}
	return &n, nil
}

var autoGenConstToYAML = map[string]string{
	"AutoUUID": "uuid", "AutoTimestamp": "timestamp", "AutoIncrement": "increment",
}

func packFieldAutoGen(fieldName string, v ast.Expr) (string, error) {
	if v == nil {
		return "", nil
	}
	sel := AstSelName(v)
	if sel == "AutoNone" {
		return "", nil
	}
	yamlVal := autoGenConstToYAML[sel]
	if yamlVal == "" {
		return "", fmt.Errorf("field %q: AutoGenerate %s has no app spec name", fieldName, sel)
	}
	return yamlVal, nil
}

func packReadIndices(e ast.Expr) ([]framework.Index, error) {
	cl, ok := e.(*ast.CompositeLit)
	if !ok {
		return nil, nil
	}
	out := make([]framework.Index, 0, len(cl.Elts))
	for i, el := range cl.Elts {
		iv := FieldVals(el)
		name := AstString(iv["Name"])
		expression, err := astLiteralString(iv["Expression"])
		if err != nil {
			return nil, fmt.Errorf("index %d %q: cannot read a non-literal Expression", i, name)
		}
		out = append(out, framework.Index{
			Name: name, Columns: AstStringSlice(iv["Columns"]), Unique: AstBool(iv["Unique"]), Expression: expression,
		})
	}
	return out, nil
}

var onDeleteConstMap = map[string]framework.OnDeleteAction{
	"OnDeleteCascade": framework.OnDeleteCascade, "OnDeleteSetNull": framework.OnDeleteSetNull,
	"OnDeleteRestrict": framework.OnDeleteRestrict, "OnDeleteNoAction": framework.OnDeleteNoAction,
}

func packReadRelations(e ast.Expr) ([]framework.Relation, error) {
	cl, ok := e.(*ast.CompositeLit)
	if !ok {
		return nil, nil
	}
	out := make([]framework.Relation, 0, len(cl.Elts))
	for _, el := range cl.Elts {
		rv := FieldVals(el)
		var onDelete framework.OnDeleteAction
		if rawOD := rv["OnDelete"]; rawOD != nil {
			od := AstSelName(rawOD)
			var known bool
			if onDelete, known = onDeleteConstMap[od]; !known {
				return nil, fmt.Errorf("unsupported OnDelete action %q", od)
			}
		}
		out = append(out, framework.Relation{
			Type: relationTypeFromConstName(AstSelName(rv["Type"])), Name: AstString(rv["Name"]),
			Entity: AstString(rv["Entity"]), ForeignKey: AstStringSlice(rv["ForeignKey"]),
			Through: AstString(rv["Through"]), LocalKey: AstString(rv["LocalKey"]),
			ForeignKeyTarget: AstString(rv["ForeignKeyTarget"]), OnDelete: onDelete,
			CascadeWrite: AstBool(rv["CascadeWrite"]), Hidden: AstBool(rv["Hidden"]),
		})
	}
	return out, nil
}

func AstInt(e ast.Expr) (int, bool) {
	if text, kind, ok := numberLit(e); ok && kind == token.INT {
		if n, err := strconv.Atoi(text); err == nil {
			return n, true
		}
	}
	return 0, false
}
