package appspec

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	fwdsl "github.com/DonaldMurillo/gofastr/framework/dsl"
	fwentity "github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	fwfilter "github.com/DonaldMurillo/gofastr/framework/filter"
	fwmigrate "github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

type blockValidator func(screenName, kind, normKind string, entities map[string]framework.EntityDeclaration, block AppSpecBlock) error

var (
	plainHTMLBlockKinds = keySet(
		"", "text", "p", "paragraph", "section", "div", "article", "main", "header", "footer", "nav", "aside",
		"span", "strong", "em", "code", "pre", "small", "blockquote", "button", "input", "label", "form",
		"select", "option", "textarea", "fieldset", "image", "img", "list", "ul", "ol", "li",
		"table", "thead", "tbody", "tr", "th", "td",
	)
	blockValidators = map[string]blockValidator{
		"raw":           rejectRawBlock,
		"entity_list":   validateEntityListBlock,
		"entity_form":   validateEntityFormBlock,
		"entity_detail": validateEntityDetailBlock,
		"stat_card":     validateStatCardBlock,
		"entity_create": func(s, _, _ string, _ map[string]framework.EntityDeclaration, _ AppSpecBlock) error {
			return fmt.Errorf("app spec: screen %q uses entity_create, which is no longer a block kind: the list's create: synthesizes the create screen at <list>/create", s)
		},
		"entity_edit": func(s, _, _ string, _ map[string]framework.EntityDeclaration, _ AppSpecBlock) error {
			return fmt.Errorf("app spec: screen %q uses entity_edit, which is no longer a block kind: entity_detail's record page holds the edit form", s)
		},
	}
)

func init() {
	reg := func(fn blockValidator, kinds ...string) {
		for _, k := range kinds {
			blockValidators[k] = fn
		}
	}
	reg(validateHeadingBlock, "heading", "h1", "h2", "h3", "h4", "h5", "h6")
	reg(validateLinkBlock, "link", "a")
	reg(validateAuthFormBlock, "login_form", "signup_form")
	reg(validateChartBlock, "bar_chart", "pie_chart", "line_chart")
	reg(validateLayoutKindBlock, "stack", "cluster", "grid", "stat_grid")
	reg(validateCatalogKindBlock, "page_header", "hero", "card", "stat_row", "link_button", "callout", "markdown", "pricing", "divider")
	reg(validateControlKindBlock, "action_button", "custom_form", "text_field", "number_field", "checkbox", "switch", "select_field", "radio_group", "data_table", "item_list", "nav_links")
}

func validateAppSpecBlock(screenName string, entities map[string]framework.EntityDeclaration, block AppSpecBlock) error {
	kind := block.Kind
	if kind == "" {
		kind = block.Type
	}
	norm := asciicase.Lower(strings.TrimSpace(kind))
	if err := validateBlockPrelim(screenName, kind, norm, block); err != nil {
		return err
	}
	if fn := blockValidators[norm]; fn != nil {
		if err := fn(screenName, kind, norm, entities, block); err != nil {
			return err
		}
	} else if !plainHTMLBlockKinds[norm] {
		return fmt.Errorf("app spec: screen %q has unsupported block type %q", screenName, kind)
	}
	if !AppSpecCatalogKind(block.Kind) && AppSpecBlockUsesNodeRenderer(block) {
		if inner := appSpecCatalogUnderNode(block.Children); inner != "" {
			return fmt.Errorf("app spec: screen %q %s block cannot hold a %s block: node blocks draw only node kinds; put it in a stack, cluster, card or section", screenName, kind, inner)
		}
	}
	for _, child := range block.Children {
		if err := validateAppSpecBlock(screenName, entities, child); err != nil {
			return err
		}
	}
	return nil
}

func validateBlockPrelim(screenName, kind, norm string, block AppSpecBlock) error {
	if block.Bulk && norm != "entity_list" {
		return fmt.Errorf("app spec: screen %q bulk applies only to an entity_list block, not %q", screenName, kind)
	}
	if block.Filter != "" && norm != "entity_list" {
		return fmt.Errorf("app spec: screen %q filter applies only to an entity_list block, not %q", screenName, kind)
	}
	if req := requiredNodeProp(norm, len(block.Children)); req != "" {
		if value, _ := block.Props[req].(string); strings.TrimSpace(value) == "" {
			return fmt.Errorf("app spec: screen %q %s block %s is required", screenName, kind, req)
		}
	}
	if block.Kind != "" && AppSpecCatalogKind(kind) {
		return validateCatalogText(screenName, norm, block)
	}
	return nil
}

func requiredNodeProp(norm string, childCount int) string {
	switch norm {
	case "label":
		if childCount == 0 {
			return "for"
		}
	case "fieldset":
		return "legend"
	case "image", "img":
		return "src"
	}
	return ""
}

func rejectRawBlock(screenName, _, _ string, _ map[string]framework.EntityDeclaration, _ AppSpecBlock) error {
	return fmt.Errorf("app spec: screen %q raw is not a render kind. Use a supported block kind such as paragraph or markdown", screenName)
}

func validateLayoutKindBlock(screenName, kind, _ string, _ map[string]framework.EntityDeclaration, block AppSpecBlock) error {
	return validateAppSpecLayoutBlock(screenName, kind, block.Props)
}

func validateCatalogKindBlock(screenName, _, norm string, _ map[string]framework.EntityDeclaration, block AppSpecBlock) error {
	return validateCatalogRequired(screenName, norm, block)
}

func validateControlKindBlock(screenName, _, norm string, _ map[string]framework.EntityDeclaration, block AppSpecBlock) error {
	return validateAppSpecControlBlock(screenName, norm, block)
}

func validateHeadingBlock(screenName, _, _ string, _ map[string]framework.EntityDeclaration, block AppSpecBlock) error {
	if block.Level != 0 && (block.Level < 1 || block.Level > 6) {
		return fmt.Errorf("app spec: screen %q heading level must be 1-6", screenName)
	}
	return nil
}

func requireSafeURL(screenName, subject, raw, help string) error {
	if !urlsafe.OK(raw, urlsafe.Anchor) {
		return fmt.Errorf("app spec: screen %q %s %q is not a safe %s", screenName, subject, raw, help)
	}
	return nil
}

func validateLinkBlock(screenName, _, _ string, _ map[string]framework.EntityDeclaration, block AppSpecBlock) error {
	text := block.Text
	if text == "" {
		text, _ = block.Props["text"].(string)
	}
	label, _ := block.Props["aria-label"].(string)
	labelledBy, _ := block.Props["aria-labelledby"].(string)
	if AppSpecBlockUsesNodeRenderer(block) && strings.TrimSpace(text) == "" && len(block.Children) == 0 && strings.TrimSpace(label) == "" && strings.TrimSpace(labelledBy) == "" {
		return fmt.Errorf("app spec: screen %q link block text or children are required unless aria-label or aria-labelledby supplies an accessible name", screenName)
	}
	href := block.Href
	if href == "" {
		href, _ = block.Props["href"].(string)
	}
	if href == "" {
		return fmt.Errorf("app spec: screen %q link block href is required", screenName)
	}
	return requireSafeURL(screenName, "link href", href, "link: use an http(s), mailto, fragment or relative URL")
}

func requireCRUDEntity(screenName, kind, entity string, entities map[string]framework.EntityDeclaration) (framework.EntityDeclaration, error) {
	if entity == "" {
		return framework.EntityDeclaration{}, fmt.Errorf("app spec: screen %q %s block entity is required", screenName, kind)
	}
	decl, ok := entities[entity]
	if !ok {
		return framework.EntityDeclaration{}, fmt.Errorf("app spec: screen %q %s targets unknown entity %q", screenName, kind, entity)
	}
	if !EntityDeclarationCRUDEnabled(decl) {
		return framework.EntityDeclaration{}, fmt.Errorf("app spec: screen %q %s target %q must enable crud", screenName, kind, entity)
	}
	return decl, nil
}

func requireSourceCRUDEntity(screenName, kind, srcEntity, crudSuffix string, entities map[string]framework.EntityDeclaration) (framework.EntityDeclaration, error) {
	if t := strings.Trim(srcEntity, "/"); t != srcEntity {
		return framework.EntityDeclaration{}, fmt.Errorf("app spec: screen %q %s source entity %q is a route, not an entity name: write %q", screenName, kind, srcEntity, t)
	}
	decl, known := entities[srcEntity]
	if !known {
		return framework.EntityDeclaration{}, fmt.Errorf("app spec: screen %q %s source targets unknown entity %q", screenName, kind, srcEntity)
	}
	if !EntityDeclarationCRUDEnabled(decl) {
		return framework.EntityDeclaration{}, fmt.Errorf("app spec: screen %q %s source entity %q must enable crud%s", screenName, kind, srcEntity, crudSuffix)
	}
	return decl, nil
}

func validateEntityListBlock(screenName, _, _ string, entities map[string]framework.EntityDeclaration, block AppSpecBlock) error {
	decl, err := requireCRUDEntity(screenName, "entity_list", block.Entity, entities)
	if err != nil {
		return err
	}
	if len(block.Fields) == 0 {
		return fmt.Errorf("app spec: screen %q entity_list block fields are required", screenName)
	}
	if err := validateEntityListFields(screenName, decl, block.Entity, block.Fields); err != nil {
		return err
	}
	if err := validateEntityListFilter(screenName, decl, block.Filter); err != nil {
		return err
	}
	if block.Limit < 0 {
		return fmt.Errorf("app spec: screen %q entity_list limit must be >= 0", screenName)
	}
	switch strings.ToLower(strings.TrimSpace(block.Mode)) {
	case "", "table", "cards":
		return nil
	default:
		return fmt.Errorf("app spec: screen %q entity_list mode %q is not a presentation; use table or cards", screenName, block.Mode)
	}
}

func validateEntityListFields(screenName string, decl framework.EntityDeclaration, entity string, fields []string) error {
	listed := map[string]bool{}
	for _, field := range fields {
		col, ok := EntityListColumn(decl, field)
		switch {
		case !ok:
			return fmt.Errorf("app spec: screen %q entity_list field %q is not defined on entity %q", screenName, field, entity)
		case col.Hidden:
			return fmt.Errorf("app spec: screen %q entity_list field %q is hidden on entity %q: a list cannot show it", screenName, field, entity)
		case decl.Display != nil && decl.Display.Fields[col.Name].Omit:
			return fmt.Errorf("app spec: screen %q entity_list field %q is omitted by entity %q's display.fields: a list cannot show it", screenName, field, entity)
		case listed[col.Name]:
			return fmt.Errorf("app spec: screen %q entity_list field %q is listed twice", screenName, field)
		}
		listed[col.Name] = true
	}
	return nil
}

func validateEntityFormBlock(screenName, _, _ string, entities map[string]framework.EntityDeclaration, block AppSpecBlock) error {
	decl, err := requireCRUDEntity(screenName, "entity_form", block.Entity, entities)
	if err != nil {
		return err
	}
	mode := strings.ToLower(strings.TrimSpace(block.Mode))
	if mode != "" && mode != "create" && mode != "edit" {
		return fmt.Errorf("app spec: screen %q entity_form mode must be \"create\" or \"edit\"", screenName)
	}
	listed := map[string]bool{}
	for _, entry := range block.Fields {
		if err := validateEntityFormField(screenName, decl, block.Entity, mode, entry, listed); err != nil {
			return err
		}
	}
	return nil
}

func validateEntityFormField(screenName string, decl framework.EntityDeclaration, entity, mode, entry string, listed map[string]bool) error {
	field := findEntityField(decl, entry)
	if field == nil {
		return fmt.Errorf("app spec: screen %q entity_form field %q is not defined on entity %q", screenName, entry, entity)
	}
	switch CreateFormFieldOmission(*field) {
	case CreateFormFieldHidden:
		return fmt.Errorf("app spec: screen %q entity_form field %q is hidden on entity %q: a form cannot draw it", screenName, entry, entity)
	case CreateFormFieldReadOnly:
		if mode != "edit" {
			return fmt.Errorf("app spec: screen %q entity_form field %q is read_only or auto_generate on entity %q: a create form cannot draw it", screenName, entry, entity)
		}
	case CreateFormFieldServerFilled:
		if mode != "edit" {
			return fmt.Errorf("app spec: screen %q entity_form field %q is a column the server fills: a create form cannot draw it", screenName, entry)
		}
	}
	if listed[entry] {
		return fmt.Errorf("app spec: screen %q entity_form field %q is listed twice", screenName, entry)
	}
	listed[entry] = true
	return nil
}

func validateEntityDetailBlock(screenName, _, _ string, entities map[string]framework.EntityDeclaration, block AppSpecBlock) error {
	if _, err := requireCRUDEntity(screenName, "entity_detail", block.Entity, entities); err != nil {
		return err
	}
	if block.Text != "" || len(block.Fields) > 0 {
		return fmt.Errorf("app spec: screen %q entity_detail takes no text or fields: the record page draws the entity's display: block, so name the record with display.title_fields and lay out its fields with display.form", screenName)
	}
	return nil
}

func validateAuthFormBlock(screenName, kind, _ string, _ map[string]framework.EntityDeclaration, block AppSpecBlock) error {
	if v, ok := block.Props["action"]; ok {
		action, isStr := v.(string)
		if !isStr {
			return fmt.Errorf("app spec: screen %q %s action must be a string", screenName, kind)
		}
		if err := requireSafeURL(screenName, kind+" action", action, "form action: use an http(s) or root-relative URL"); err != nil {
			return err
		}
	}
	for _, key := range []string{"register_href", "login_href", "forgot_href"} {
		if href, _ := block.Props[key].(string); href != "" {
			if err := requireSafeURL(screenName, kind+" "+key, href, "link: use an http(s), root-relative, fragment, mailto or tel URL"); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateChartBlock(screenName, kind, _ string, entities map[string]framework.EntityDeclaration, block AppSpecBlock) error {
	src, ok := block.Props["source"].(map[string]any)
	if !ok {
		return fmt.Errorf("app spec: screen %q %s requires source: {entity: ..., group_by: ...}", screenName, kind)
	}
	srcEntity, _ := src["entity"].(string)
	groupBy, _ := src["group_by"].(string)
	if srcEntity == "" || groupBy == "" {
		return fmt.Errorf("app spec: screen %q %s source needs both entity and group_by", screenName, kind)
	}
	decl, err := requireSourceCRUDEntity(screenName, kind, srcEntity, " (the chart reads its rows via the CRUD handler)", entities)
	if err != nil {
		return err
	}
	if err := requireGroupableColumn(screenName, kind, "group_by", groupBy, "the chart renders each distinct stored value as a bar or slice label", decl); err != nil {
		return err
	}
	if col, _ := appSpecColumn(decl, groupBy); col != nil {
		if t := strings.ToLower(strings.TrimSpace(col.Type)); t == "json" || (t == "relation" && col.Many) {
			return fmt.Errorf("app spec: screen %q %s group_by %q is a %s field, which the chart cannot group by", screenName, kind, groupBy, appSpecGroupKind(col))
		}
	}
	fields, err := AppSpecEntityFields(decl)
	if err != nil {
		return fmt.Errorf("app spec: entity %q: %w", srcEntity, err)
	}
	if err := entityui.CheckChartFields(srcEntity, fields, groupBy); err != nil {
		return fmt.Errorf("app spec: screen %q %s %q: %w", screenName, kind, AppSpecBlockName(block, "title", srcEntity), err)
	}
	return nil
}

func validateStatCardBlock(screenName, _, _ string, entities map[string]framework.EntityDeclaration, block AppSpecBlock) error {
	if err := validateCatalogRequired(screenName, "stat_card", block); err != nil {
		return err
	}
	rawSrc, hasSrc := block.Props["source"]
	if !hasSrc {
		return nil
	}
	src, ok := rawSrc.(map[string]any)
	if !ok {
		return nil
	}
	srcEntity, _ := src["entity"].(string)
	if srcEntity == "" {
		return fmt.Errorf("app spec: screen %q stat_card source needs entity", screenName)
	}
	decl, err := requireSourceCRUDEntity(screenName, "stat_card", srcEntity, "", entities)
	if err != nil {
		return err
	}
	if err := validateStatCardFilter(screenName, srcEntity, decl, block, src); err != nil {
		return err
	}
	if err := validateStatCardAgg(screenName, decl, block, src); err != nil {
		return err
	}
	fields, err := AppSpecEntityFields(decl)
	if err != nil {
		return fmt.Errorf("app spec: entity %q: %w", srcEntity, err)
	}
	agg, _ := src["agg"].(string)
	srcField, _ := src["field"].(string)
	filter, _ := src["filter"].(string)
	if err := entityui.CheckStatFields(srcEntity, fields, agg, srcField, filter, AppSpecProp(block, "format")); err != nil {
		return fmt.Errorf("app spec: screen %q stat_card %q: %w", screenName, AppSpecBlockName(block, "label", srcEntity), err)
	}
	return nil
}

func validateStatCardFilter(screenName, srcEntity string, decl framework.EntityDeclaration, block AppSpecBlock, src map[string]any) error {
	f, _ := src["filter"].(string)
	if f == "" {
		return nil
	}
	col := strings.TrimSpace(strings.SplitN(f, "=", 2)[0])
	if field := findEntityField(decl, col); field != nil {
		if field.Hidden {
			return fmt.Errorf("app spec: screen %q stat_card filter column %q is hidden (the count would disclose its values)", screenName, col)
		}
		if field.NoQuery {
			return fmt.Errorf("app spec: screen %q stat_card filter column %q is no_query (the count would match on the stored value)", screenName, col)
		}
	}
	return validateStatCardFilterValues(screenName, AppSpecBlockName(block, "label", srcEntity), decl, f)
}

func validateStatCardAgg(screenName string, decl framework.EntityDeclaration, block AppSpecBlock, src map[string]any) error {
	agg, _ := src["agg"].(string)
	format := AppSpecProp(block, "format")
	switch agg {
	case "", "count":
		if f, _ := src["field"].(string); f != "" {
			return fmt.Errorf("app spec: screen %q stat_card counts rows and takes no source.field (got %q); set agg: sum to total it", screenName, f)
		}
		if format != "" {
			return fmt.Errorf("app spec: screen %q stat_card counts rows and takes no format (got %q)", screenName, format)
		}
	case "sum":
		if format != "" && format != "money" {
			return fmt.Errorf("app spec: screen %q stat_card format %q is not money (or empty)", screenName, format)
		}
		f, _ := src["field"].(string)
		if err := requireGroupableColumn(screenName, "stat_card", "source.field", f,
			"the card renders the total of the stored values, which at one row is the value itself", decl); err != nil {
			return err
		}
		if col, _ := appSpecColumn(decl, f); col == nil || !appSpecNumericType(col.Type) {
			return fmt.Errorf("app spec: screen %q stat_card sums source.field %q, which is not an int, float or decimal field", screenName, f)
		}
	default:
		return fmt.Errorf("app spec: screen %q stat_card source agg %q is not count or sum", screenName, agg)
	}
	return nil
}

func validateEntityListFilter(screenName string, decl framework.EntityDeclaration, filter string) error {
	if filter == "" {
		return nil
	}
	if strings.Contains(filter, " ") || strings.Count(filter, "=") != 1 {
		return fmt.Errorf("app spec: screen %q entity_list filter %q is not the pinned spelling; use field=value", screenName, filter)
	}
	field, value, _ := strings.Cut(filter, "=")
	if field == "" || value == "" || !statFilterWord.MatchString(field) || !statFilterWord.MatchString(value) {
		return fmt.Errorf("app spec: screen %q entity_list filter %q is not the pinned spelling; use field=value", screenName, filter)
	}
	f, ok := EntityListPinColumn(decl, field)
	if !ok {
		return fmt.Errorf("app spec: screen %q entity_list filter column %q is not defined on entity %q", screenName, field, decl.Name)
	}
	if f.Hidden {
		return fmt.Errorf("app spec: screen %q entity_list filter column %q is hidden (the pinned list would disclose its values)", screenName, f.Name)
	}
	if f.NoQuery {
		return fmt.Errorf("app spec: screen %q entity_list filter column %q is no_query (the pinned list would match on the stored value)", screenName, f.Name)
	}
	sf, err := f.Field()
	if err != nil {
		return fmt.Errorf("app spec: screen %q entity_list filter column %q: %w", screenName, f.Name, err)
	}
	if !fwfilter.OpSuitsType(fwfilter.OpEq, sf.Type) {
		return fmt.Errorf("app spec: screen %q entity_list filter column %q is a %s field, which no filter can match on", screenName, f.Name, f.Type)
	}
	return validateFilterValue(screenName, "entity_list filter", f, value, true)
}

// EntityListPinColumn resolves an entity_list pin's field, by name or camel JSON spelling, to its declared column.
func EntityListPinColumn(decl framework.EntityDeclaration, field string) (framework.FieldDeclaration, bool) {
	for _, f := range decl.Fields {
		if f.Name == field || ToCamelJSON(f.Name) == field {
			return f, true
		}
	}
	return framework.FieldDeclaration{}, false
}

// EntityListColumn resolves an entity_list fields entry to its declared column, or the generated id of an id-keyed entity.
func EntityListColumn(decl framework.EntityDeclaration, field string) (framework.FieldDeclaration, bool) {
	if f, ok := EntityListPinColumn(decl, field); ok {
		return f, true
	}
	if field == "id" && DeclKeyIsID(decl) {
		return framework.FieldDeclaration{Name: "id"}, true
	}
	return framework.FieldDeclaration{}, false
}

func validateFilterValue(screenName, what string, f fwentity.FieldDeclaration, value string, member bool) error {
	sf, err := f.Field()
	if err != nil {
		return fmt.Errorf("app spec: screen %q %s column %q: %w", screenName, what, f.Name, err)
	}
	if _, err := fwfilter.CoerceValue(f.Name, sf.Type, value); err != nil {
		return fmt.Errorf("app spec: screen %q %s value %q does not fit %s column %q", screenName, what, value, f.Type, f.Name)
	}
	if member && len(sf.Values) > 0 && !slices.Contains(sf.Values, value) {
		return fmt.Errorf("app spec: screen %q %s value %q is not one of enum column %q's values %v", screenName, what, value, f.Name, sf.Values)
	}
	return nil
}

func validateStatCardFilterValues(screenName, card string, decl framework.EntityDeclaration, filter string) error {
	fields, err := AppSpecEntityFields(decl)
	if err != nil {
		return fmt.Errorf("app spec: entity %q: %w", decl.Name, err)
	}
	pred, err := fwdsl.ParsePredicate(filter, fields)
	if err != nil {
		return fmt.Errorf("app spec: screen %q stat_card %q filter %q: %w", screenName, card, filter, err)
	}
	if pred == nil {
		return nil
	}
	byName := make(map[string]fwentity.FieldDeclaration, len(decl.Fields))
	for _, f := range decl.Fields {
		byName[f.Name] = f
	}
	return walkStatFilterPred(screenName, byName, pred)
}

func walkStatFilterPred(screenName string, byName map[string]fwentity.FieldDeclaration, p *fwfilter.Predicate) error {
	for i := range p.Children {
		if err := walkStatFilterPred(screenName, byName, &p.Children[i]); err != nil {
			return err
		}
	}
	f, ok := byName[p.Field]
	if len(p.Children) > 0 || !ok {
		return nil
	}
	switch p.Op {
	case fwfilter.OpIn:
		for _, v := range p.Values {
			if err := validateFilterValue(screenName, "stat_card filter", f, v, true); err != nil {
				return err
			}
		}
	case fwfilter.OpEq, fwfilter.OpNe:
		return validateFilterValue(screenName, "stat_card filter", f, p.Value, true)
	}
	return nil
}

// AppSpecEntityFields returns the fields the generated entity registers, the system columns entity.Define injects included.
func AppSpecEntityFields(decl framework.EntityDeclaration) ([]schema.Field, error) {
	cfg, err := decl.Config()
	if err != nil {
		return nil, err
	}
	return cfg.WithSystemFields().Fields, nil
}

// AppSpecBlockName is a stat card's or chart's name in boot-check errors: its label or title prop, else the entity.
func AppSpecBlockName(block AppSpecBlock, prop, entity string) string {
	if name := AppSpecProp(block, prop); name != "" {
		return name
	}
	return entity
}

func appSpecCatalogUnderNode(blocks []AppSpecBlock) string {
	for _, b := range blocks {
		if AppSpecCatalogKind(b.Kind) && !strings.EqualFold(strings.TrimSpace(b.Kind), "section") {
			return b.Kind
		}
		kind := b.Kind
		if kind == "" {
			kind = b.Type
		}
		switch strings.ToLower(strings.TrimSpace(kind)) {
		case "entity_list", "entity_form", "entity_detail", "login_form", "signup_form":
			return kind
		}
		if inner := appSpecCatalogUnderNode(b.Children); inner != "" {
			return inner
		}
	}
	return ""
}

func layoutStringProp(screenName, kind string, props map[string]any, name string) (string, error) {
	value, ok := props[name]
	if !ok {
		return "", nil
	}
	text, ok := value.(string)
	if !ok {
		return "", fmt.Errorf("app spec: screen %q %s prop %q must be a string", screenName, kind, name)
	}
	return strings.ToLower(strings.TrimSpace(text)), nil
}

func checkLayoutEnumProp(screenName, kind string, props map[string]any, name, errKind string, allowed []string) error {
	val, err := layoutStringProp(screenName, kind, props, name)
	if err != nil {
		return err
	}
	if val != "" && !slices.Contains(allowed, val) {
		return fmt.Errorf("app spec: screen %q %s %s %q is %s", screenName, kind, name, val, errKind)
	}
	return nil
}

var (
	layoutGapValues     = []string{"none", "xs", "sm", "md", "lg", "xl", "2xl"}
	layoutAlignValues   = []string{"start", "center", "end", "baseline", "stretch"}
	layoutJustifyValues = []string{"start", "center", "end", "between", "around"}
)

func validateAppSpecLayoutBlock(screenName, kind string, props map[string]any) error {
	isLinear := kind == "stack" || kind == "cluster"
	checks := []struct {
		applies bool
		name    string
		errKind string
		allowed []string
	}{
		{true, "gap", "not a design token", layoutGapValues},
		{isLinear, "align", "unsupported", layoutAlignValues},
		{isLinear, "justify", "unsupported", layoutJustifyValues},
	}
	for _, c := range checks {
		if !c.applies {
			continue
		}
		if err := checkLayoutEnumProp(screenName, kind, props, c.name, c.errKind, c.allowed); err != nil {
			return err
		}
	}
	if kind == "cluster" {
		if value, ok := props["no_wrap"]; ok {
			if _, ok := value.(bool); !ok {
				return fmt.Errorf("app spec: screen %q cluster prop %q must be a boolean", screenName, "no_wrap")
			}
		}
	}
	if kind == "grid" || kind == "stat_grid" {
		_, err := layoutStringProp(screenName, kind, props, "min")
		return err
	}
	return nil
}

func validateAppSpecActions(screenName string, blocks []AppSpecBlock) error {
	names := map[string]bool{}
	for _, block := range blocks {
		if err := validateBlockActions(screenName, names, block); err != nil {
			return err
		}
	}
	return nil
}

func validateBlockActions(screenName string, names map[string]bool, block AppSpecBlock) error {
	events := map[string]bool{}
	for i, action := range block.Actions {
		if err := validateOneBlockAction(screenName, names, events, i, len(block.Actions), action); err != nil {
			return err
		}
	}
	for _, child := range block.Children {
		if err := validateBlockActions(screenName, names, child); err != nil {
			return err
		}
	}
	return nil
}

func validateOneBlockAction(screenName string, names, events map[string]bool, i, total int, action AppSpecAction) error {
	name, event := strings.TrimSpace(action.Name), AppSpecActionEvent(action)
	if name == "" {
		name = event
	}
	switch {
	case !isGoFastrActionEvent(event):
		return fmt.Errorf("app spec: screen %q action %q event %q is not supported", screenName, name, event)
	case events[event]:
		return fmt.Errorf("app spec: screen %q duplicate event %q on one block", screenName, event)
	case event == "click" && total > 1 && i != 0:
		return fmt.Errorf("app spec: screen %q click action must be first when combined with other actions", screenName)
	case names[name]:
		return fmt.Errorf("app spec: screen %q duplicate action %q", screenName, name)
	case action.ClientJS == "":
		return fmt.Errorf("app spec: screen %q action %q client_js is required", screenName, name)
	}
	events[event], names[name] = true, true
	return nil
}

func isGoFastrActionEvent(event string) bool {
	switch strings.ToLower(strings.TrimSpace(event)) {
	case "click", "input", "change", "submit":
		return true
	}
	return false
}

func appSpecGroupKind(col *framework.FieldDeclaration) string {
	if col.Many {
		return "many-to-many relation"
	}
	return "json"
}

func appSpecNumericType(t string) bool {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "int", "integer", "float", "number", "decimal":
		return true
	}
	return false
}

func requireGroupableColumn(screenName, kind, key, col, why string, decl framework.EntityDeclaration) error {
	found, ok := appSpecColumn(decl, col)
	if !ok {
		return fmt.Errorf("app spec: screen %q %s %s %q is not defined on entity %q", screenName, kind, key, col, decl.Name)
	}
	if found == nil {
		return nil
	}
	if found.Hidden {
		return fmt.Errorf("app spec: screen %q %s %s %q is hidden (it is not in the projection, so every row would group under the same empty value)", screenName, kind, key, col)
	}
	if found.NoQuery {
		return fmt.Errorf("app spec: screen %q %s %s %q is no_query (%s)", screenName, kind, key, col, why)
	}
	return nil
}

func entityKeyCols(d framework.EntityDeclaration) []string {
	if DeclKeyIsID(d) {
		return []string{"id"}
	}
	return d.PrimaryKey
}

func appSpecRelationKeys(decl framework.EntityDeclaration, rel framework.Relation, target framework.EntityDeclaration) error {
	holder, ref := decl, target
	switch rel.Type {
	case fwentity.RelManyToMany:
		if len(entityKeyCols(decl)) > 1 || len(entityKeyCols(target)) > 1 {
			return fmt.Errorf("app spec: entity %q relation %q is many_to_many, and a many_to_many links two one-column keys: declare a join entity that belongs to both sides instead", decl.Name, rel.Name)
		}
		return nil
	case fwentity.RelHasOne, fwentity.RelHasMany:
		holder, ref = target, decl
	}
	fks, key := rel.ForeignKey, entityKeyCols(ref)
	if len(fks) == 0 {
		return nil
	}
	if len(fks) != len(key) {
		return fmt.Errorf("app spec: entity %q relation %q names foreign key (%s), and %q is keyed on (%s): name one foreign-key column per key column, in key order", decl.Name, rel.Name, strings.Join(fks, ", "), ref.Name, strings.Join(key, ", "))
	}
	if len(fks) == 1 {
		return nil
	}
	return validateCompositeFK(decl.Name, rel.Name, holder, ref, fks, key)
}

func validateCompositeFK(declName, relName string, holder, ref framework.EntityDeclaration, fks, key []string) error {
	for i, c := range fks {
		if slices.ContainsFunc(fks[:i], func(p string) bool { return strings.EqualFold(p, c) }) {
			return fmt.Errorf("app spec: entity %q relation %q names foreign-key column %q twice", declName, relName, c)
		}
		if findEntityField(holder, c) == nil {
			return fmt.Errorf("app spec: entity %q relation %q names foreign-key column %q, which is not a declared field of %q: declare each column of a multi-column foreign key", declName, relName, c, holder.Name)
		}
		if st := holder.States; st != nil && (st.Field == c || slices.ContainsFunc(st.Transitions, func(t fwentity.Transition) bool { return t.Stamp == c })) {
			return fmt.Errorf("app spec: entity %q relation %q names foreign-key column %q, which %q's transitions write: a move would change the reference with no check, so keep state fields out of multi-column foreign keys", declName, relName, c, holder.Name)
		}
	}
	return validateCompositeFKTypes(declName, relName, holder, ref, fks, key)
}

func validateCompositeFKTypes(declName, relName string, holder, ref framework.EntityDeclaration, fks, key []string) error {
	for i, c := range fks {
		f, _ := appSpecColumn(holder, c)
		k, _ := appSpecColumn(ref, key[i])
		if f == nil || k == nil {
			continue
		}
		if ft, kt := appSpecTypeFamily(f), appSpecTypeFamily(k); ft != "" && kt != "" && ft != kt {
			return fmt.Errorf("app spec: entity %q relation %q names foreign-key column %q, typed %s, for key column %q of %q, typed %s: type each column like the key column it references", declName, relName, c, f.Type, key[i], ref.Name, k.Type)
		}
	}
	return nil
}

func appSpecTypeFamily(f *framework.FieldDeclaration) string {
	if appSpecIntType(f.Type) {
		return "integer"
	}
	sf, err := f.Field()
	if err != nil || sf.Type == schema.Relation {
		return ""
	}
	t := fwmigrate.SQLType(sf, fwmigrate.DialectPostgres)
	if i := strings.IndexByte(t, '('); i >= 0 {
		t = t[:i]
	}
	switch strings.ToUpper(t) {
	case "SMALLINT", "INTEGER", "INT", "BIGINT", "SERIAL", "BIGSERIAL":
		return "integer"
	case "TEXT", "VARCHAR", "CHAR", "CHARACTER VARYING":
		return "text"
	}
	return strings.ToLower(t)
}

func validateCreateFormCoversRequired(screenName string, entities map[string]framework.EntityDeclaration, hooks []AppSpecHook, block AppSpecBlock) error {
	if !IsEntityFormBlock(block) || IsEditFormBlock(block) || len(block.Fields) == 0 {
		return nil
	}
	decl, ok := entities[block.Entity]
	if !ok || appSpecHasBeforeCreate(hooks, decl.Name) {
		return nil
	}
	serverSet := keySet("id", "created_at", "updated_at", "deleted_at")
	if decl.Scope != nil && decl.Scope.OwnerField != "" {
		serverSet[decl.Scope.OwnerField] = true
	}
	for _, col := range decl.States.Guarded() {
		serverSet[col] = true
	}
	var missing []string
	for _, field := range decl.Fields {
		if !field.Required || field.Default != nil || serverSet[field.Name] ||
			FieldAutoGenerated(field) || field.Hidden || field.ReadOnly ||
			slices.Contains(block.Fields, field.Name) {
			continue
		}
		missing = append(missing, strconv.Quote(field.Name))
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("app spec: screen %q entity_form creates %q but its fields: leave out required %s, which has no default: every submit would answer 400. List it in fields: (a relation draws a picker), give it a default, or drop fields: to draw every field", screenName, decl.Name, strings.Join(missing, ", "))
}
