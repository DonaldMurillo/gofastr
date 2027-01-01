package appgen

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/framework"
	fwentity "github.com/DonaldMurillo/gofastr/framework/entity"
)

// RenderGeneratedProject renders the entities package, one file per entity plus the register.go and events.go seams, and entities/client.
func RenderGeneratedProject(decls []framework.EntityDeclaration) ([]GeneratedFile, error) {
	return renderGeneratedProjectWithOrder(decls, 0)
}

func renderGeneratedProjectWithOrder(decls []framework.EntityDeclaration, orderOffset int) ([]GeneratedFile, error) {
	for _, decl := range decls {
		if _, err := decl.Config(); err != nil {
			return nil, err
		}
		if len(decl.Endpoints) > 0 {
			return nil, fmt.Errorf("entity %q: code generation does not support endpoints: endpoints require Go handlers and must be wired in code (use app.Entity with EntityConfig.Endpoints)", decl.Name)
		}
	}
	for _, decl := range decls {
		if err := validateDeclarationStates(decl); err != nil {
			return nil, fmt.Errorf("entity %q: %w", decl.Name, err)
		}
	}
	clientSrc, err := renderAppClient(decls)
	if err != nil {
		return nil, err
	}
	files := []GeneratedFile{
		{Name: "register.go", Content: RenderRegisterSeam()},
		{Name: "events.go", Content: renderEventHelpers()},
		{Name: "client/client.go", Content: clientSrc},
	}
	for i, decl := range decls {
		content, err := renderEntityFile(decl, orderOffset+i, decls)
		if err != nil {
			return nil, fmt.Errorf("entity %q: %w", decl.Name, err)
		}
		files = append(files, GeneratedFile{Name: entityFileName(decl.Name), Content: content})
	}
	if err := refuseDuplicateDecls(files); err != nil {
		return nil, err
	}
	return files, nil
}

// RenderRegisterSeam renders entities/register.go, identical for every project.
func RenderRegisterSeam() string {
	return `package entities

import (
	"sort"

	"github.com/DonaldMurillo/gofastr/framework"
)

// registrar pairs an entity's registration func with its declaration order.
// Each entity file appends one registrar in init(); RegisterAll runs them in
// declaration order, so the package behaves identically regardless of the
// lexical order Go runs each file's init() in. The order field is also how
// gofastr pack recovers the app spec's authored entity order from source.
type registrar struct {
	order int
	fn    func(app *framework.App)
}

var registrars []registrar

func boolPtr(v bool) *bool        { return &v }
func floatPtr(v float64) *float64 { return &v }

// RegisterAll registers every generated entity declaration with app, in
// declaration order. This file never holds an entity name: add an entity by
// dropping in a new entities/<name>.go that appends to registrars in init().
func RegisterAll(app *framework.App) {
	sort.SliceStable(registrars, func(i, j int) bool {
		return registrars[i].order < registrars[j].order
	})
	for _, r := range registrars {
		r.fn(app)
	}
}
`
}

func renderEntityFile(decl framework.EntityDeclaration, order int, decls []framework.EntityDeclaration) (string, error) {
	var sb strings.Builder
	strconvImport := ""
	if intID(decl) {
		strconvImport = "\t\"strconv\"\n"
	}
	sb.WriteString(`package entities

import (
	"context"
	"database/sql"
` + strconvImport + `
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
)

`)
	sb.WriteString(renderEntityModel(decl))
	sb.WriteString(renderEntityEnums(decl))
	sb.WriteString(renderEntityWriteShapes(decl, decls))
	sb.WriteString(renderEntityColumns(decl))
	sb.WriteString(renderEntityRepo(decl))
	sb.WriteString(renderEntityEvents(decl))
	registration, err := renderEntityRegistrationFunc(decl, order)
	if err != nil {
		return "", err
	}
	sb.WriteString(registration)
	return sb.String(), nil
}

func renderEntityRegistrationFunc(decl framework.EntityDeclaration, order int) (string, error) {
	structName := appspec.ToCamelCase(decl.Name)
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("// register%s registers the %q entity with app.\n", structName, decl.Name))
	sb.WriteString(fmt.Sprintf("func register%s(app *framework.App) {\n", structName))
	body, err := RenderEntityRegistration(decl)
	if err != nil {
		return "", err
	}
	sb.WriteString(body)
	sb.WriteString("}\n\n")
	sb.WriteString(fmt.Sprintf("func init() {\n\tregistrars = append(registrars, registrar{order: %d, fn: register%s})\n}\n", order, structName))
	return sb.String(), nil
}

func RenderEntityRegistration(decl framework.EntityDeclaration) (string, error) {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("\tapp.Entity(%q, framework.EntityConfig{\n", decl.Name))
	if err := writeEntityColumns(&sb, decl); err != nil {
		return "", err
	}
	writeScopeConfig(&sb, decl.Scope)
	if len(decl.SearchFields) > 0 {
		sb.WriteString("\t\tSearchFields: []string{" + stringSliceLiteral(decl.SearchFields) + "},\n")
	}
	if decl.StrictInput {
		sb.WriteString("\t\tStrictInput: true,\n")
	}
	writeExposureConfig(&sb, decl.Exposure)
	writePaginationConfig(&sb, decl.Pagination)
	if err := writeEntityExtras(&sb, decl); err != nil {
		return "", err
	}
	sb.WriteString("\t}")
	if decl.Timestamps != nil {
		sb.WriteString(fmt.Sprintf(".WithTimestamps(%t)", *decl.Timestamps))
	}
	sb.WriteString(")\n")
	sb.WriteString(fmt.Sprintf("\t_ = %s{}\n", appspec.ToCamelCase(decl.Name)))
	return sb.String(), nil
}

func writeEntityColumns(sb *strings.Builder, decl framework.EntityDeclaration) error {
	if decl.Table != "" {
		sb.WriteString(fmt.Sprintf("\t\tTable: %q,\n", decl.Table))
	}
	if len(decl.PrimaryKey) > 0 {
		sb.WriteString("\t\tPrimaryKey: []string{" + stringSliceLiteral(decl.PrimaryKey) + "},\n")
	}
	sb.WriteString("\t\tFields: []schema.Field{\n")
	for _, field := range decl.Fields {
		literal, err := renderFieldLiteral(field)
		if err != nil {
			return fmt.Errorf("field %q: %w", field.Name, err)
		}
		sb.WriteString("\t\t\t" + literal + ",\n")
	}
	sb.WriteString("\t\t},\n")
	if len(decl.Relations) > 0 {
		sb.WriteString("\t\tRelations: []framework.Relation{\n")
		for _, rel := range decl.Relations {
			sb.WriteString("\t\t\t" + renderRelationLiteral(rel) + ",\n")
		}
		sb.WriteString("\t\t},\n")
	}
	return nil
}

type goLit struct{ parts []string }

func (g *goLit) raw(name, expr string) {
	if expr != "" {
		g.parts = append(g.parts, name+": "+expr)
	}
}

func (g *goLit) str(name, v string) {
	if v != "" {
		g.parts = append(g.parts, fmt.Sprintf("%s: %q", name, v))
	}
}

func (g *goLit) strReq(name, v string) { g.parts = append(g.parts, fmt.Sprintf("%s: %q", name, v)) }

func (g *goLit) flag(name string, v bool) {
	if v {
		g.parts = append(g.parts, name+": true")
	}
}

func (g *goLit) nonzero(name string, v int) {
	if v != 0 {
		g.parts = append(g.parts, fmt.Sprintf("%s: %d", name, v))
	}
}

func (g *goLit) strs(name string, v []string) {
	if len(v) > 0 {
		g.parts = append(g.parts, name+": []string{"+stringSliceLiteral(v)+"}")
	}
}

func (g *goLit) inline(prefix string) string { return prefix + "{" + strings.Join(g.parts, ", ") + "}" }

func (g *goLit) inlineNonEmpty(prefix string) string {
	if len(g.parts) == 0 {
		return ""
	}
	return g.inline(prefix)
}

func (g *goLit) writeBlock(sb *strings.Builder, indent, header string) {
	sb.WriteString(indent + header + "{\n")
	for _, p := range g.parts {
		sb.WriteString(indent + "\t" + p + ",\n")
	}
	sb.WriteString(indent + "},\n")
}

func writeScopeConfig(sb *strings.Builder, scope *framework.ScopeDeclaration) {
	if !scopeDeclHasContent(scope) {
		return
	}
	var g goLit
	g.flag("SoftDelete", scope.SoftDelete)
	g.flag("MultiTenant", scope.MultiTenant)
	g.str("TenantField", scope.TenantField)
	g.str("OwnerField", scope.OwnerField)
	g.str("CrossOwnerRead", scope.CrossOwnerRead)
	g.writeBlock(sb, "\t\t", "Scope: &framework.ScopeConfig")
}

func writeExposureConfig(sb *strings.Builder, x *framework.ExposureDeclaration) {
	if !exposureDeclHasContent(x) {
		return
	}
	var g goLit
	if x.CRUD != nil {
		g.raw("CRUD", fmt.Sprintf("boolPtr(%t)", *x.CRUD))
	}
	g.flag("MCP", x.MCP)
	g.flag("Public", x.Public)
	g.flag("Reader", x.Reader)
	g.raw("Access", renderAccessLiteral(x.Access))
	g.raw("ReadScope", renderReadScopeLiteral(x.ReadScope))
	g.writeBlock(sb, "\t\t", "Exposure: &framework.ExposureConfig")
}

func writePaginationConfig(sb *strings.Builder, p *framework.PaginationDeclaration) {
	if !paginationDeclHasContent(p) {
		return
	}
	var g goLit
	g.str("CursorField", p.CursorField)
	g.strs("CursorFields", p.CursorFields)
	g.nonzero("MaxListLimit", p.MaxListLimit)
	g.writeBlock(sb, "\t\t", "Pagination: &framework.PaginationConfig")
}

func writeEntityExtras(sb *strings.Builder, decl framework.EntityDeclaration) error {
	if len(decl.Indices) > 0 {
		sb.WriteString("\t\tIndices: []framework.Index{\n")
		for _, idx := range decl.Indices {
			sb.WriteString("\t\t\t" + renderIndexLiteral(idx) + ",\n")
		}
		sb.WriteString("\t\t},\n")
	}
	if literal := renderStatesLiteral(decl.States); literal != "" {
		sb.WriteString("\t\tStates: " + literal + ",\n")
	}
	if literal := renderDisplayLiteral(decl.Display); literal != "" {
		sb.WriteString("\t\tDisplay: " + literal + ",\n")
	}
	if len(decl.Properties) > 0 {
		literal, err := renderGoLiteral(decl.Properties)
		if err != nil {
			return fmt.Errorf("properties: %w", err)
		}
		sb.WriteString("\t\tProperties: " + literal + ",\n")
	}
	return nil
}

func renderDisplayLiteral(d *fwentity.DisplayConfig) string {
	if d == nil {
		return ""
	}
	var g goLit
	g.str("Singular", d.Singular)
	g.str("Plural", d.Plural)
	g.strs("TitleFields", d.TitleFields)
	g.str("Description", d.Description)
	g.strs("Columns", d.Columns)
	g.raw("Nav", renderDisplayNavLiteral(d.Nav))
	g.raw("Views", renderDisplayViewsLiteral(d.Views))
	g.strs("Facets", d.Facets)
	g.raw("Form", renderDisplayFormLiteral(d.Form))
	g.raw("Card", renderDisplayCardLiteral(d.Card))
	g.raw("Fields", renderDisplayFieldsLiteral(d.Fields))
	if len(d.PageSizes) > 0 {
		g.raw("PageSizes", "[]int{"+intsLiteral(d.PageSizes)+"}")
	}
	g.flag("NoDuplicate", d.NoDuplicate)
	g.flag("NoBulk", d.NoBulk)
	return g.inline("&framework.DisplayConfig")
}

func renderDisplayNavLiteral(nav *fwentity.EntityNav) string {
	if nav == nil {
		return ""
	}
	var g goLit
	g.str("Group", nav.Group)
	g.str("Icon", nav.Icon)
	g.nonzero("Order", nav.Order)
	g.flag("Hide", nav.Hide)
	g.flag("HideCount", nav.HideCount)
	return g.inlineNonEmpty("&framework.EntityNav")
}

func renderDisplayViewsLiteral(views []fwentity.ListView) string {
	if len(views) == 0 {
		return ""
	}
	parts := make([]string, len(views))
	for i, v := range views {
		var g goLit
		g.strReq("Key", v.Key)
		g.str("Label", v.Label)
		g.str("Where", v.Where)
		g.str("Sort", v.Sort)
		g.str("As", v.As)
		g.flag("Default", v.Default)
		parts[i] = g.inline("")
	}
	return "[]framework.ListView{" + strings.Join(parts, ", ") + "}"
}

func renderDisplayFormLiteral(form *fwentity.EntityForm) string {
	if form == nil {
		return ""
	}
	var g goLit
	if len(form.Main) > 0 {
		g.raw("Main", formItemsLiteral(form.Main))
	}
	if len(form.Side) > 0 {
		g.raw("Side", formItemsLiteral(form.Side))
	}
	return g.inlineNonEmpty("&framework.EntityForm")
}

func renderDisplayCardLiteral(card *fwentity.CardFields) string {
	if card == nil {
		return ""
	}
	var g goLit
	g.str("Title", card.Title)
	g.str("Subtitle", card.Subtitle)
	g.str("Badge", card.Badge)
	g.strs("Meta", card.Meta)
	return g.inlineNonEmpty("&framework.CardFields")
}

func renderDisplayFieldsLiteral(fields map[string]fwentity.FieldDisplay) string {
	if len(fields) == 0 {
		return ""
	}
	parts := make([]string, 0, len(fields))
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		h := fields[name]
		var g goLit
		g.str("Label", h.Label)
		g.str("Help", h.Help)
		g.str("Placeholder", h.Placeholder)
		g.flag("Locked", h.Locked)
		g.flag("Omit", h.Omit)
		g.str("ShowWhen", h.ShowWhen)
		g.str("Input", h.Input)
		parts = append(parts, fmt.Sprintf("%q: %s", name, g.inline("")))
	}
	return "map[string]framework.FieldDisplay{" + strings.Join(parts, ", ") + "}"
}

func formItemsLiteral(items []fwentity.FormItem) string {
	var parts []string
	for _, it := range items {
		var g goLit
		switch {
		case it.Field != "":
			g.strReq("Field", it.Field)
		case len(it.Row) > 0:
			g.strs("Row", it.Row)
		case it.Section != "":
			g.strReq("Section", it.Section)
			g.str("Help", it.Help)
			g.flag("Collapsed", it.Collapsed)
			if len(it.Items) > 0 {
				g.raw("Items", formItemsLiteral(it.Items))
			}
		default:
			continue
		}
		parts = append(parts, g.inline(""))
	}
	return "[]framework.FormItem{" + strings.Join(parts, ", ") + "}"
}

func renderStatesLiteral(s *fwentity.StatesConfig) string {
	if s == nil {
		return ""
	}
	var g goLit
	g.strReq("Field", s.Field)
	g.strs("Initial", s.Initial)
	if len(s.Transitions) > 0 {
		parts := make([]string, len(s.Transitions))
		for i, tr := range s.Transitions {
			var t goLit
			t.strReq("Key", tr.Key)
			t.str("Label", tr.Label)
			t.strs("From", tr.From)
			t.str("To", tr.To)
			t.str("Stamp", tr.Stamp)
			t.str("Variant", tr.Variant)
			t.str("Permission", tr.Permission)
			t.flag("System", tr.System)
			parts[i] = t.inline("")
		}
		g.raw("Transitions", "[]framework.Transition{"+strings.Join(parts, ", ")+"}")
	}
	g.flag("Advisory", s.Advisory)
	return g.inline("&framework.StatesConfig")
}

func stringSliceLiteral(values []string) string {
	quoted := make([]string, len(values))
	for i, v := range values {
		quoted[i] = fmt.Sprintf("%q", v)
	}
	return strings.Join(quoted, ", ")
}

func intsLiteral(values []int) string {
	parts := make([]string, len(values))
	for i, v := range values {
		parts[i] = strconv.Itoa(v)
	}
	return strings.Join(parts, ", ")
}

func scopeDeclHasContent(s *fwentity.ScopeDeclaration) bool {
	return s != nil && *s != (fwentity.ScopeDeclaration{})
}

func exposureDeclHasContent(e *fwentity.ExposureDeclaration) bool {
	return e != nil && (e.CRUD != nil || e.MCP || e.Public || e.Reader || e.Access != nil || readScopeDeclHasContent(e.ReadScope))
}

func paginationDeclHasContent(p *fwentity.PaginationDeclaration) bool {
	return p != nil && (p.CursorField != "" || len(p.CursorFields) > 0 || p.MaxListLimit != 0)
}

func readScopeDeclHasContent(rs *fwentity.ReadScopeDeclaration) bool {
	return rs != nil && (rs.Unrestricted != "" || len(rs.Filter) > 0)
}

func renderAccessLiteral(access *fwentity.AccessDeclaration) string {
	if access == nil {
		return ""
	}
	var g goLit
	for _, op := range []struct{ key, perm string }{
		{"Read", access.Read}, {"Create", access.Create}, {"Update", access.Update}, {"Delete", access.Delete},
	} {
		if op.perm == fwentity.Anyone {
			g.raw(op.key, "framework.Anyone")
		} else {
			g.str(op.key, op.perm)
		}
	}
	return g.inlineNonEmpty("framework.AccessControl")
}

func renderReadScopeLiteral(rs *fwentity.ReadScopeDeclaration) string {
	if !readScopeDeclHasContent(rs) {
		return ""
	}
	var g goLit
	g.str("Unrestricted", rs.Unrestricted)
	if len(rs.Filter) > 0 {
		preds := make([]string, len(rs.Filter))
		for i, p := range rs.Filter {
			var pg goLit
			pg.strReq("Field", p.Field)
			pg.str("Op", p.Op)
			pg.str("Value", p.Value)
			pg.strs("Values", p.Values)
			preds[i] = pg.inline("framework.RowPredicate")
		}
		g.raw("Filter", "[]framework.RowPredicate{"+strings.Join(preds, ", ")+"}")
	}
	return g.inline("&framework.ReadScopeConfig")
}

func renderIndexLiteral(idx framework.Index) string {
	var g goLit
	g.str("Name", idx.Name)
	g.strs("Columns", idx.Columns)
	g.flag("Unique", idx.Unique)
	g.str("Expression", idx.Expression)
	return g.inline("")
}

func renderFieldLiteral(field framework.FieldDeclaration) (string, error) {
	typeConst, err := schemaConstName(field.Type)
	if err != nil {
		return "", err
	}
	autoConst, err := autoGenerateConstName(field.AutoGenerate)
	if err != nil {
		return "", err
	}
	var g goLit
	g.strReq("Name", field.Name)
	g.raw("Type", "schema."+typeConst)
	g.flag("Required", field.Required)
	g.flag("Unique", field.Unique)
	g.flag("ReadOnly", field.ReadOnly)
	g.flag("Hidden", field.Hidden)
	g.flag("NoQuery", field.NoQuery)
	if field.Default != nil {
		literal, err := renderGoLiteral(field.Default)
		if err != nil {
			return "", fmt.Errorf("default value: %w", err)
		}
		g.raw("Default", literal)
	}
	if autoConst != "AutoNone" {
		g.raw("AutoGenerate", "schema."+autoConst)
	}
	if field.Max != nil {
		g.raw("Max", fmt.Sprintf("floatPtr(%g)", *field.Max))
	}
	if field.Min != nil {
		g.raw("Min", fmt.Sprintf("floatPtr(%g)", *field.Min))
	}
	g.str("Pattern", field.Pattern)
	g.strs("Values", field.Values)
	g.str("To", field.To)
	g.flag("Many", field.Many)
	return g.inline(""), nil
}

func renderRelationLiteral(rel framework.Relation) string {
	var g goLit
	g.raw("Type", "framework."+relationTypeConst(rel.Type))
	g.strReq("Name", rel.Name)
	g.strReq("Entity", rel.Entity)
	g.strs("ForeignKey", rel.ForeignKey)
	g.str("Through", rel.Through)
	g.str("LocalKey", rel.LocalKey)
	g.str("ForeignKeyTarget", rel.ForeignKeyTarget)
	if rel.OnDelete != "" {
		g.raw("OnDelete", "framework."+onDeleteConstName(rel.OnDelete))
	}
	g.flag("CascadeWrite", rel.CascadeWrite)
	g.flag("Hidden", rel.Hidden)
	return g.inline("")
}

var onDeleteConstNames = map[framework.OnDeleteAction]string{
	framework.OnDeleteCascade:  "OnDeleteCascade",
	framework.OnDeleteSetNull:  "OnDeleteSetNull",
	framework.OnDeleteRestrict: "OnDeleteRestrict",
	framework.OnDeleteNoAction: "OnDeleteNoAction",
}

func onDeleteConstName(action framework.OnDeleteAction) string {
	if name, ok := onDeleteConstNames[action]; ok {
		return name
	}
	return "OnDeleteNoAction"
}

// RelationKindFor returns the kind of t, belongs_to for one it does not know.
func RelationKindFor(t framework.RelationType) appspec.RelationKind {
	for _, k := range appspec.RelationKinds {
		if k.Typ == t {
			return k
		}
	}
	return appspec.RelationKind{Typ: framework.RelManyToOne, ConstName: "RelManyToOne", Yaml: "belongs_to"}
}

func relationTypeConst(t framework.RelationType) string {
	return RelationKindFor(t).ConstName
}

type goExpr string

func renderGoLiteral(value any) (string, error) {
	switch v := value.(type) {
	case goExpr:
		return string(v), nil
	case nil:
		return "nil", nil
	case bool:
		return fmt.Sprintf("%t", v), nil
	case string:
		return fmt.Sprintf("%q", v), nil
	case float64:
		if v == float64(int64(v)) {
			return fmt.Sprintf("%d", int64(v)), nil
		}
		return fmt.Sprintf("%g", v), nil
	case int, int32, int64:
		return fmt.Sprintf("%d", v), nil
	case json.Number:
		return renderJSONNumberLiteral(v)
	case map[string]any:
		return renderGoMapLiteral(v)
	case []any:
		return renderGoSliceLiteral(v)
	case []string:
		return "[]string{" + stringSliceLiteral(v) + "}", nil
	default:
		return "", fmt.Errorf("unsupported default literal of type %T", value)
	}
}

func renderJSONNumberLiteral(v json.Number) (string, error) {
	if i, err := v.Int64(); err == nil {
		return fmt.Sprintf("%d", i), nil
	}
	f, err := v.Float64()
	if err != nil {
		return "", fmt.Errorf("default literal %q: %w", v.String(), err)
	}
	return renderGoLiteral(f)
}

func renderGoMapLiteral(m map[string]any) (string, error) {
	parts := make([]string, 0, len(m))
	for _, key := range slices.Sorted(maps.Keys(m)) {
		literal, err := renderGoLiteral(m[key])
		if err != nil {
			return "", err
		}
		parts = append(parts, fmt.Sprintf("%q: %s", key, literal))
	}
	return "map[string]any{" + strings.Join(parts, ", ") + "}", nil
}

func renderGoSliceLiteral(items []any) (string, error) {
	parts := make([]string, 0, len(items))
	for _, item := range items {
		literal, err := renderGoLiteral(item)
		if err != nil {
			return "", err
		}
		parts = append(parts, literal)
	}
	return "[]any{" + strings.Join(parts, ", ") + "}", nil
}

func renderEntityModel(decl framework.EntityDeclaration) string {
	structName := appspec.ToCamelCase(decl.Name)
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("type %s struct {\n", structName))
	keyIsID := appspec.DeclKeyIsID(decl)
	if keyIsID {
		sb.WriteString("\tID " + goIDType(decl) + " `json:\"id\"`\n")
	}
	for _, field := range decl.Fields {
		if keyIsID && field.Name == "id" {
			continue
		}
		typ := entityFieldGoType(structName, field)
		if !readFieldTakesValue(decl, field) {
			typ = "*" + typ
		}
		sb.WriteString(fmt.Sprintf("\t%s %s `json:%q`\n", appspec.ToCamelCase(field.Name), typ, readFieldTag(typ, field)))
	}
	for _, rel := range decl.Relations {
		targetStruct := appspec.ToCamelCase(rel.Entity)
		fieldName := appspec.ToCamelCase(rel.Name)
		jsonTag := appspec.WireKey(rel.Name)
		switch rel.Type {
		case framework.RelHasOne, framework.RelManyToOne:
			sb.WriteString(fmt.Sprintf("\t%s *%s `json:\"%s,omitempty\"`\n", fieldName, targetStruct, jsonTag))
		case framework.RelHasMany, framework.RelManyToMany:
			sb.WriteString(fmt.Sprintf("\t%s []*%s `json:\"%s,omitempty\"`\n", fieldName, targetStruct, jsonTag))
		}
	}
	sb.WriteString("}\n\n")
	return sb.String()
}

func schemaConstName(value string) (string, error) {
	switch strings.ToLower(value) {
	case "", "string":
		return "String", nil
	case "text":
		return "Text", nil
	case "int", "integer":
		return "Int", nil
	case "float", "number":
		return "Float", nil
	case "decimal":
		return "Decimal", nil
	case "bool", "boolean":
		return "Bool", nil
	case "enum":
		return "Enum", nil
	case "uuid":
		return "UUID", nil
	case "timestamp", "datetime":
		return "Timestamp", nil
	case "date":
		return "Date", nil
	case "json":
		return "JSON", nil
	case "relation":
		return "Relation", nil
	case "image":
		return "Image", nil
	case "file":
		return "File", nil
	default:
		return "", fmt.Errorf("unknown field type %q", value)
	}
}

func autoGenerateConstName(value string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "none":
		return "AutoNone", nil
	case "uuid":
		return "AutoUUID", nil
	case "timestamp":
		return "AutoTimestamp", nil
	case "increment", "auto_increment":
		return "AutoIncrement", nil
	default:
		return "", fmt.Errorf("unknown auto_generate %q", value)
	}
}

// readFieldTag is the JSON tag of a field read back from the API. A plain
// number or bool keeps its zero: omitempty would drop a position of 0 or a
// false that the record really holds.
func readFieldTag(typ string, field framework.FieldDeclaration) string {
	key := appspec.WireKey(field.Name)
	switch typ {
	case "int", "float64", "bool":
		return key
	}
	return key + ",omitempty"
}

func goTypeForField(value string) string {
	switch strings.ToLower(value) {
	case "int", "integer":
		return "int"
	case "float", "number":
		return "float64"
	case "bool", "boolean":
		return "bool"
	case "json":
		return "any"
	default:
		return "string"
	}
}
