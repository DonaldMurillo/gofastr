package appspec

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/codegen"
	coreyaml "github.com/DonaldMurillo/gofastr/core/yaml"
	"github.com/DonaldMurillo/gofastr/framework"
	fwentity "github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
)

var entityAllowedKeys = keySet(
	"name", "table", "fields", "relations", "endpoints", "scope", "pagination", "exposure",
	"soft_delete", "multi_tenant", "tenant_field", "owner_field", "cross_owner_read", "search_fields",
	"strict_input", "access", "public", "timestamps", "crud", "mcp", "cursor_field", "cursor_fields",
	"max_list_limit", "indices", "properties", "renames", "read_scope", "display", "states", "primary_key",
)

func decodeAppSpecEntities(node *coreyaml.Node) ([]framework.EntityDeclaration, error) {
	return decodeListOf(node, "entities", decodeAppSpecEntity)
}

func decodeAppSpecEntity(item *coreyaml.Node, context string) (framework.EntityDeclaration, error) {
	m, err := expectMap(item, context)
	if err != nil {
		return framework.EntityDeclaration{}, err
	}
	if err := rejectUnknownKeys(m, entityAllowedKeys, context); err != nil {
		return framework.EntityDeclaration{}, err
	}
	strictInput, err := protectiveBool(m, "strict_input", context)
	if err != nil {
		return framework.EntityDeclaration{}, err
	}
	decl := framework.EntityDeclaration{
		Name: stringValue(m["name"]), Table: stringValue(m["table"]),
		SearchFields: stringListValue(m["search_fields"]), StrictInput: strictInput,
		Properties: mapValue(m["properties"]), Renames: stringStringMapValue(m["renames"]),
	}
	if err := decodeEntityKeyAndMeta(m, context, &decl); err != nil {
		return framework.EntityDeclaration{}, err
	}
	if err := decodeEntityGroups(m, context, &decl); err != nil {
		return framework.EntityDeclaration{}, err
	}
	if err := decodeEntityMembers(m, context, &decl); err != nil {
		return framework.EntityDeclaration{}, err
	}
	if m["endpoints"] != nil {
		return framework.EntityDeclaration{}, fmt.Errorf("%s: an entity no longer lists endpoints; move each to the top-level endpoints: list with entity: %s and a handler link (entities/<file>.go#<Name>)", context, decl.Name)
	}
	return decl, nil
}

func decodeEntityKeyAndMeta(m map[string]*coreyaml.Node, context string, decl *framework.EntityDeclaration) error {
	if node := m["primary_key"]; node != nil {
		if node.Kind != coreyaml.List || len(node.List) == 0 {
			return fmt.Errorf("%s.primary_key: want a non-empty list of field names", context)
		}
		decl.PrimaryKey = stringListValue(node)
	}
	if m["timestamps"] != nil {
		v := boolValue(m["timestamps"])
		decl.Timestamps = &v
	}
	return nil
}

func decodeEntityGroups(m map[string]*coreyaml.Node, context string, decl *framework.EntityDeclaration) error {
	scope, err := decodeEntityScope(m["scope"], context+".scope")
	if err == nil {
		decl.Scope, err = mergeEntityScopeDeclaration(decl.Name, m, scope, context)
	}
	if err != nil {
		return err
	}
	pagination, err := decodeEntityPagination(m["pagination"], context+".pagination")
	if err == nil {
		decl.Pagination, err = mergeEntityPaginationDeclaration(decl.Name, m, pagination, context)
	}
	if err != nil {
		return err
	}
	flatAccess, err := decodeEntityAccess(m["access"], context+".access")
	if err != nil {
		return err
	}
	flatReadScope, err := decodeEntityReadScope(m["read_scope"], context+".read_scope")
	if err != nil {
		return err
	}
	exposure, err := decodeEntityExposure(m["exposure"], context+".exposure")
	if err != nil {
		return err
	}
	decl.Exposure, err = mergeEntityExposureDeclaration(decl.Name, m, exposure, flatAccess, flatReadScope, context)
	return err
}

func decodeEntityMembers(m map[string]*coreyaml.Node, context string, decl *framework.EntityDeclaration) error {
	var err error
	if decl.Fields, err = decodeFields(m["fields"]); err != nil {
		return err
	}
	if decl.Scope != nil && decl.Scope.OwnerField != "" && !appSpecEntityHasField(*decl, decl.Scope.OwnerField) {
		decl.Fields = append(decl.Fields, framework.FieldDeclaration{Name: decl.Scope.OwnerField, Type: "string", Hidden: true})
	}
	if decl.Scope != nil && decl.Scope.CrossOwnerRead != "" && decl.Scope.OwnerField == "" {
		return fmt.Errorf("app spec: entity %q sets cross_owner_read %q but has no owner_field (cross-owner read only applies to owner-scoped entities)", decl.Name, decl.Scope.CrossOwnerRead)
	}
	for _, check := range []func(framework.EntityDeclaration) error{
		validateEntitySearchFields, validateEntityReadScopeFields, validateEntityCursorFields,
	} {
		if err := check(*decl); err != nil {
			return err
		}
	}
	if decl.Relations, err = decodeRelations(m["relations"]); err != nil {
		return err
	}
	if decl.Indices, err = decodeIndices(m["indices"]); err != nil {
		return err
	}
	if decl.Display, err = decodeDisplayDeclaration(m["display"], context+".display"); err != nil {
		return err
	}
	decl.States, err = decodeStatesDeclaration(m["states"], context+".states")
	return err
}

func findEntityField(decl framework.EntityDeclaration, name string) *framework.FieldDeclaration {
	for i := range decl.Fields {
		if decl.Fields[i].Name == name {
			return &decl.Fields[i]
		}
	}
	return nil
}

func validateEntitySearchFields(decl framework.EntityDeclaration) error {
	for _, sf := range decl.SearchFields {
		found := findEntityField(decl, sf)
		switch {
		case found == nil:
			return fmt.Errorf("app spec: entity %q search_fields entry %q is not a declared field", decl.Name, sf)
		case found.Hidden:
			return fmt.Errorf("app spec: entity %q search_fields entry %q is Hidden (search would disclose its values)", decl.Name, sf)
		case found.NoQuery:
			return fmt.Errorf("app spec: entity %q search_fields entry %q is no_query (?q= would match on the stored value)", decl.Name, sf)
		case found.Type != "string" && found.Type != "text":
			return fmt.Errorf("app spec: entity %q search_fields entry %q must be string or text, got %q", decl.Name, sf, found.Type)
		}
	}
	return nil
}

func validateEntityReadScopeFields(decl framework.EntityDeclaration) error {
	rs := EntityDeclarationExposure(decl).ReadScope
	if rs == nil {
		return nil
	}
	for _, p := range rs.Filter {
		found := findEntityField(decl, p.Field)
		if found == nil {
			return fmt.Errorf("app spec: entity %q read_scope field %q is not a declared field", decl.Name, p.Field)
		}
		if found.Hidden {
			return fmt.Errorf("app spec: entity %q read_scope field %q is Hidden (a predicate on a masked column leaks its values through the row set)", decl.Name, p.Field)
		}
	}
	return nil
}

func validateEntityCursorFields(decl framework.EntityDeclaration) error {
	if decl.Pagination == nil {
		return nil
	}
	cursorFields := append(slices.Clone(decl.Pagination.CursorFields), decl.Pagination.CursorField)
	for _, cf := range cursorFields {
		if cf == "" {
			continue
		}
		if err := validateEntityCursorField(decl, cf); err != nil {
			return err
		}
	}
	return nil
}

func validateEntityCursorField(decl framework.EntityDeclaration, cf string) error {
	found, ok := appSpecColumn(decl, cf)
	if !ok {
		return fmt.Errorf("app spec: entity %q cursor field %q is not a declared field", decl.Name, cf)
	}
	if found == nil {
		return nil
	}
	isKey := slices.Contains(decl.PrimaryKey, cf) || (len(decl.PrimaryKey) == 0 && cf == "id")
	switch {
	case found.Hidden:
		return fmt.Errorf("app spec: entity %q cursor field %q is Hidden (it is not in the projection, so paging cannot read it)", decl.Name, cf)
	case found.NoQuery:
		return fmt.Errorf("app spec: entity %q cursor field %q is no_query (the cursor token would carry its stored value)", decl.Name, cf)
	case strings.EqualFold(strings.TrimSpace(found.Type), "json"):
		return fmt.Errorf("app spec: entity %q cursor field %q is json (keyset paging cannot compare a JSON document); page on a scalar column", decl.Name, cf)
	case !isKey && !found.Required && found.AutoGenerate == "":
		return fmt.Errorf("app spec: entity %q cursor field %q can hold NULL (keyset paging skips NULL rows); mark it required", decl.Name, cf)
	}
	return nil
}

func decodeStrictConfig[T any](node *coreyaml.Node, context string) (*T, error) {
	if node == nil {
		return nil, nil
	}
	data, err := json.Marshal(codegen.AnyValue(node))
	if err != nil {
		return nil, fmt.Errorf("app spec: %s: %w", context, err)
	}
	var cfg T
	if err := jsonexact.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("app spec: %s: %w", context, err)
	}
	return &cfg, nil
}

func decodeDisplayDeclaration(node *coreyaml.Node, context string) (*fwentity.DisplayConfig, error) {
	return decodeStrictConfig[fwentity.DisplayConfig](node, context)
}

func decodeStatesDeclaration(node *coreyaml.Node, context string) (*fwentity.StatesConfig, error) {
	return decodeStrictConfig[fwentity.StatesConfig](node, context)
}

func mergeGroupField[T comparable](name, group, key string, groupMap map[string]*coreyaml.Node, flat T, target *T) error {
	if groupMap[key] != nil && flat != *target {
		return entityDeclarationConflict(name, key, group+"."+key, flat, *target)
	}
	*target = flat
	return nil
}

func mergeEntityScopeDeclaration(
	name string, root map[string]*coreyaml.Node, grouped *fwentity.ScopeDeclaration, context string,
) (*fwentity.ScopeDeclaration, error) {
	groupMap, err := optionalEntityGroupMap(root["scope"], context+".scope")
	if err != nil || (grouped == nil && !hasEntityDeclarationKey(root, "soft_delete", "multi_tenant", "tenant_field", "owner_field", "cross_owner_read")) {
		return nil, err
	}
	if grouped == nil {
		grouped = &fwentity.ScopeDeclaration{}
	}
	if err := mergeProtectedBools(name, "scope", root, groupMap, context, boolDst{"soft_delete", &grouped.SoftDelete}, boolDst{"multi_tenant", &grouped.MultiTenant}); err != nil {
		return nil, err
	}
	if err := mergeRequiredScalars(name, "scope", root, groupMap, context, scalarDst{"tenant_field", &grouped.TenantField}, scalarDst{"owner_field", &grouped.OwnerField}, scalarDst{"cross_owner_read", &grouped.CrossOwnerRead}); err != nil {
		return nil, err
	}
	return grouped, nil
}

func mergeProtectedBools(name, group string, root, groupMap map[string]*coreyaml.Node, context string, entries ...boolDst) error {
	for _, entry := range entries {
		if root[entry.key] == nil {
			continue
		}
		flat, err := protectiveBool(root, entry.key, context)
		if err != nil {
			return err
		}
		if err := mergeGroupField(name, group, entry.key, groupMap, flat, entry.dst); err != nil {
			return err
		}
	}
	return nil
}

func mergeRequiredScalars(name, group string, root, groupMap map[string]*coreyaml.Node, context string, entries ...scalarDst) error {
	for _, entry := range entries {
		if root[entry.key] == nil {
			continue
		}
		flat, err := requireScalarString(root[entry.key], context, entry.key)
		if err != nil {
			return err
		}
		if err := mergeGroupField(name, group, entry.key, groupMap, flat, entry.dst); err != nil {
			return err
		}
	}
	return nil
}

func mergeEntityPaginationDeclaration(
	name string, root map[string]*coreyaml.Node, grouped *fwentity.PaginationDeclaration, context string,
) (*fwentity.PaginationDeclaration, error) {
	groupMap, err := optionalEntityGroupMap(root["pagination"], context+".pagination")
	if err != nil || (grouped == nil && !hasEntityDeclarationKey(root, "cursor_field", "cursor_fields", "max_list_limit")) {
		return nil, err
	}
	if grouped == nil {
		grouped = &fwentity.PaginationDeclaration{}
	}
	if err := mergePaginationFields(name, root, groupMap, grouped, context); err != nil {
		return nil, err
	}
	return grouped, nil
}

func mergePaginationFields(name string, root, groupMap map[string]*coreyaml.Node, grouped *fwentity.PaginationDeclaration, context string) error {
	if node := root["cursor_field"]; node != nil {
		if err := mergeGroupField(name, "pagination", "cursor_field", groupMap, stringValue(node), &grouped.CursorField); err != nil {
			return err
		}
	}
	if node := root["cursor_fields"]; node != nil {
		flat := stringListValue(node)
		if groupMap["cursor_fields"] != nil && !slices.Equal(flat, grouped.CursorFields) {
			return entityDeclarationConflict(name, "cursor_fields", "pagination.cursor_fields", flat, grouped.CursorFields)
		}
		grouped.CursorFields = flat
	}
	if root["max_list_limit"] != nil {
		flat, err := intValue(root, "max_list_limit", context)
		if err != nil {
			return err
		}
		return mergeGroupField(name, "pagination", "max_list_limit", groupMap, flat, &grouped.MaxListLimit)
	}
	return nil
}

func mergeEntityExposureDeclaration(
	name string, root map[string]*coreyaml.Node, grouped *fwentity.ExposureDeclaration,
	flatAccess *fwentity.AccessDeclaration, flatReadScope *fwentity.ReadScopeDeclaration, context string,
) (*fwentity.ExposureDeclaration, error) {
	groupMap, err := optionalEntityGroupMap(root["exposure"], context+".exposure")
	if err != nil || (grouped == nil && !hasEntityDeclarationKey(root, "crud", "mcp", "public", "access", "read_scope")) {
		return nil, err
	}
	if grouped == nil {
		grouped = &fwentity.ExposureDeclaration{}
	}
	if err := mergeExposureFlags(name, root, groupMap, grouped); err != nil {
		return nil, err
	}
	if flatAccess != nil {
		if groupMap["access"] != nil && (grouped.Access == nil || *flatAccess != *grouped.Access) {
			return nil, entityDeclarationConflict(name, "access", "exposure.access", flatAccess, grouped.Access)
		}
		grouped.Access = flatAccess
	}
	if flatReadScope != nil {
		if groupMap["read_scope"] != nil && (grouped.ReadScope == nil || !reflect.DeepEqual(*flatReadScope, *grouped.ReadScope)) {
			return nil, entityDeclarationConflict(name, "read_scope", "exposure.read_scope", flatReadScope, grouped.ReadScope)
		}
		grouped.ReadScope = flatReadScope
	}
	return grouped, nil
}

func mergeExposureFlags(name string, root, groupMap map[string]*coreyaml.Node, grouped *fwentity.ExposureDeclaration) error {
	if node := root["crud"]; node != nil {
		flat := boolValue(node)
		if groupMap["crud"] != nil && (grouped.CRUD == nil || flat != *grouped.CRUD) {
			set := any("null")
			if grouped.CRUD != nil {
				set = *grouped.CRUD
			}
			return entityDeclarationConflict(name, "crud", "exposure.crud", flat, set)
		}
		grouped.CRUD = &flat
	}
	for _, entry := range []boolDst{{"mcp", &grouped.MCP}, {"public", &grouped.Public}} {
		if node := root[entry.key]; node != nil {
			if err := mergeGroupField(name, "exposure", entry.key, groupMap, boolValue(node), entry.dst); err != nil {
				return err
			}
		}
	}
	return nil
}

func optionalEntityGroupMap(node *coreyaml.Node, context string) (map[string]*coreyaml.Node, error) {
	if node == nil {
		return map[string]*coreyaml.Node{}, nil
	}
	return expectMap(node, context)
}

func hasEntityDeclarationKey(root map[string]*coreyaml.Node, keys ...string) bool {
	for _, key := range keys {
		if root[key] != nil {
			return true
		}
	}
	return false
}

func entityDeclarationConflict(name, flatPath, groupedPath string, flat, grouped any) error {
	return fmt.Errorf("app spec: entity %q has conflicting values for %s and %s (%v != %v)", name, flatPath, groupedPath, flat, grouped)
}

func decodeEntityScope(node *coreyaml.Node, context string) (*fwentity.ScopeDeclaration, error) {
	if node == nil {
		return nil, nil
	}
	m, err := expectAllowedMap(node, context, "soft_delete", "multi_tenant", "tenant_field", "owner_field", "cross_owner_read")
	if err != nil {
		return nil, err
	}
	var out fwentity.ScopeDeclaration
	if err := decodeProtectiveBools(m, context, boolDst{"soft_delete", &out.SoftDelete}, boolDst{"multi_tenant", &out.MultiTenant}); err != nil {
		return nil, err
	}
	if err := requireScalars(m, context, scalarDst{"tenant_field", &out.TenantField}, scalarDst{"owner_field", &out.OwnerField}, scalarDst{"cross_owner_read", &out.CrossOwnerRead}); err != nil {
		return nil, err
	}
	return &out, nil
}

func decodeEntityPagination(node *coreyaml.Node, context string) (*fwentity.PaginationDeclaration, error) {
	if node == nil {
		return nil, nil
	}
	m, err := expectAllowedMap(node, context, "cursor_field", "cursor_fields", "max_list_limit")
	if err != nil {
		return nil, err
	}
	maxListLimit, err := intValue(m, "max_list_limit", context)
	if err != nil {
		return nil, err
	}
	return &fwentity.PaginationDeclaration{
		CursorField: stringValue(m["cursor_field"]), CursorFields: stringListValue(m["cursor_fields"]), MaxListLimit: maxListLimit,
	}, nil
}

func decodeEntityExposure(node *coreyaml.Node, context string) (*fwentity.ExposureDeclaration, error) {
	if node == nil {
		return nil, nil
	}
	m, err := expectAllowedMap(node, context, "crud", "mcp", "public", "reader", "access", "read_scope")
	if err != nil {
		return nil, err
	}
	var crud *bool
	if m["crud"] != nil {
		v := boolValue(m["crud"])
		crud = &v
	}
	access, err := decodeEntityAccess(m["access"], context+".access")
	if err != nil {
		return nil, err
	}
	readScope, err := decodeEntityReadScope(m["read_scope"], context+".read_scope")
	if err != nil {
		return nil, err
	}
	return &fwentity.ExposureDeclaration{
		CRUD: crud, MCP: boolValue(m["mcp"]), Public: boolValue(m["public"]), Reader: boolValue(m["reader"]),
		Access: access, ReadScope: readScope,
	}, nil
}

func decodeEntityAccess(node *coreyaml.Node, context string) (*fwentity.AccessDeclaration, error) {
	if node == nil {
		return nil, nil
	}
	m, err := expectAllowedMap(node, context, "read", "create", "update", "delete")
	if err != nil {
		return nil, err
	}
	var out fwentity.AccessDeclaration
	if err := requireScalars(m, context, scalarDst{"read", &out.Read}, scalarDst{"create", &out.Create}, scalarDst{"update", &out.Update}, scalarDst{"delete", &out.Delete}); err != nil {
		return nil, err
	}
	return &out, nil
}

func requireScalarString(node *coreyaml.Node, context, key string) (string, error) {
	if blankNode(node) {
		return "", nil
	}
	if node.Kind != coreyaml.Scalar {
		return "", fmt.Errorf("%s: %q must be a single value, got a %s", context, key, yamlKindName(node.Kind))
	}
	return fmt.Sprint(node.Value), nil
}

func yamlKindName(k coreyaml.Kind) string {
	switch k {
	case coreyaml.Scalar:
		return "value"
	case coreyaml.List:
		return "list"
	case coreyaml.Map:
		return "map"
	}
	return "node"
}

func decodeEntityReadScope(node *coreyaml.Node, context string) (*fwentity.ReadScopeDeclaration, error) {
	if node == nil {
		return nil, nil
	}
	m, err := expectAllowedMap(node, context, "unrestricted", "filter")
	if err != nil {
		return nil, err
	}
	filter, err := decodeListOf(m["filter"], context+".filter", decodeReadScopePredicate)
	if err != nil {
		return nil, err
	}
	unrestricted, err := requireScalarString(m["unrestricted"], context, "unrestricted")
	if err != nil {
		return nil, err
	}
	if len(filter) == 0 {
		filter = nil
		if unrestricted == "" {
			return nil, fmt.Errorf("%s declares no filter and no unrestricted, so it filters nothing; remove the block or add a filter", context)
		}
	}
	return &fwentity.ReadScopeDeclaration{Filter: filter, Unrestricted: unrestricted}, nil
}

func decodeReadScopePredicate(item *coreyaml.Node, predContext string) (fwentity.RowPredicateDeclaration, error) {
	pm, err := expectAllowedMap(item, predContext, "field", "op", "value", "values")
	if err != nil {
		return fwentity.RowPredicateDeclaration{}, err
	}
	pred := fwentity.RowPredicateDeclaration{Values: stringListValue(pm["values"])}
	if err := requireScalars(pm, predContext, scalarDst{"field", &pred.Field}, scalarDst{"op", &pred.Op}, scalarDst{"value", &pred.Value}); err != nil {
		return fwentity.RowPredicateDeclaration{}, err
	}
	if err := validateReadScopePredicate(pred, predContext); err != nil {
		return fwentity.RowPredicateDeclaration{}, err
	}
	return pred, nil
}

func validateReadScopePredicate(pred fwentity.RowPredicateDeclaration, predContext string) error {
	if pred.Field == "" {
		return fmt.Errorf("%s.field is required (a predicate with no column matches nothing)", predContext)
	}
	switch pred.Op {
	case "", "eq", "neq":
		if pred.Value == "" && len(pred.Values) == 0 {
			return fmt.Errorf("%s: op %q needs a value (eq/neq compare one value; empty means eq)", predContext, pred.Op)
		}
		if len(pred.Values) > 0 {
			return fmt.Errorf("%s: op %q must not set values (only in/not_in take a list)", predContext, pred.Op)
		}
	case "in", "not_in":
		if len(pred.Values) == 0 {
			return fmt.Errorf("%s: op %q requires a non-empty values list", predContext, pred.Op)
		}
		if pred.Value != "" {
			return fmt.Errorf("%s: op %q must not also set value (value and values are mutually exclusive)", predContext, pred.Op)
		}
	default:
		return fmt.Errorf("%s.op is %q; must be one of eq, neq, in, not_in (empty means eq)", predContext, pred.Op)
	}
	return nil
}

func decodeIndices(node *coreyaml.Node) ([]framework.Index, error) {
	return decodeListOf(node, "indices", func(item *coreyaml.Node, ctx string) (framework.Index, error) {
		m, err := expectAllowedMap(item, ctx, "name", "columns", "unique")
		if err != nil {
			return framework.Index{}, err
		}
		unique, err := protectiveBool(m, "unique", ctx)
		if err != nil {
			return framework.Index{}, err
		}
		return framework.Index{Name: stringValue(m["name"]), Columns: stringListValue(m["columns"]), Unique: unique}, nil
	})
}

func decodeFields(node *coreyaml.Node) ([]framework.FieldDeclaration, error) {
	return decodeListOf(node, "fields", decodeField)
}

func decodeField(item *coreyaml.Node, context string) (framework.FieldDeclaration, error) {
	m, err := expectAllowedMap(item, context,
		"name", "type", "required", "unique", "default", "auto_generate", "read_only", "hidden", "no_query", "max", "min", "pattern", "values", "to", "many")
	if err != nil {
		return framework.FieldDeclaration{}, err
	}
	field := framework.FieldDeclaration{
		Name: stringValue(m["name"]), Type: stringValue(m["type"]), Default: scalarValue(m["default"]),
		AutoGenerate: stringValue(m["auto_generate"]), Pattern: stringValue(m["pattern"]),
		Values: stringListValue(m["values"]), To: stringValue(m["to"]), Many: boolValue(m["many"]),
	}
	if err := decodeProtectiveBools(m, context,
		boolDst{"required", &field.Required}, boolDst{"unique", &field.Unique},
		boolDst{"read_only", &field.ReadOnly}, boolDst{"hidden", &field.Hidden}, boolDst{"no_query", &field.NoQuery},
	); err != nil {
		return framework.FieldDeclaration{}, err
	}
	if field.Max, err = floatValue(m, "max", context); err != nil {
		return framework.FieldDeclaration{}, err
	}
	if field.Min, err = floatValue(m, "min", context); err != nil {
		return framework.FieldDeclaration{}, err
	}
	if only := emptyFieldRange(field); only != "" {
		return framework.FieldDeclaration{}, fmt.Errorf("%s %q can hold no value: its min and max ask for a %s, so the app would refuse every one, at line %d", context, field.Name, only, item.Line)
	}
	return field, nil
}

func emptyFieldRange(f framework.FieldDeclaration) string {
	lo, hi, noun := math.Inf(-1), math.Inf(1), "value"
	if f.Min != nil {
		lo = *f.Min
	}
	if f.Max != nil {
		hi = *f.Max
	}
	switch kind := strings.ToLower(strings.TrimSpace(f.Type)); {
	case FieldAutoGenerated(f):
		return ""
	case appSpecTextType(kind):
		noun = "length"
		lo, hi = max(math.Ceil(lo), 0), math.Floor(hi)
		if f.Required {
			lo = max(lo, 1)
		}
	case appSpecIntType(kind):
		lo, hi = math.Ceil(lo), math.Floor(hi)
	case !slices.Contains([]string{"float", "number", "decimal"}, kind):
		return ""
	}
	if lo <= hi {
		return ""
	}
	number := func(n float64) string { return strconv.FormatFloat(n, 'f', -1, 64) }
	return noun + " of at least " + number(lo) + " and at most " + number(hi)
}

var onDeleteActions = map[string]framework.OnDeleteAction{
	"cascade": framework.OnDeleteCascade, "set_null": framework.OnDeleteSetNull,
	"set null": framework.OnDeleteSetNull, "restrict": framework.OnDeleteRestrict,
	"no_action": framework.OnDeleteNoAction, "no action": framework.OnDeleteNoAction,
}

func decodeRelations(node *coreyaml.Node) ([]framework.Relation, error) {
	return decodeListOf(node, "relations", decodeRelation)
}

func decodeRelation(item *coreyaml.Node, ctx string) (framework.Relation, error) {
	m, err := expectAllowedMap(item, ctx,
		"type", "name", "entity", "foreign_key", "through", "local_key", "foreign_key_target", "on_delete", "cascade_write", "hidden")
	if err != nil {
		return framework.Relation{}, err
	}
	relType, err := relationTypeFromString(stringValue(m["type"]))
	if err != nil {
		return framework.Relation{}, err
	}
	var onDelete framework.OnDeleteAction
	if odVal := stringValue(m["on_delete"]); odVal != "" {
		var ok bool
		if onDelete, ok = onDeleteActions[strings.ToLower(odVal)]; !ok {
			return framework.Relation{}, fmt.Errorf("%s: unknown on_delete action %q", ctx, odVal)
		}
	}
	hidden, err := protectiveBool(m, "hidden", ctx)
	if err != nil {
		return framework.Relation{}, err
	}
	foreignKey, err := decodeRelationForeignKey(m["foreign_key"], ctx)
	if err != nil {
		return framework.Relation{}, err
	}
	return framework.Relation{
		Type: relType, Name: stringValue(m["name"]), Entity: stringValue(m["entity"]),
		ForeignKey: foreignKey, Through: stringValue(m["through"]), LocalKey: stringValue(m["local_key"]),
		ForeignKeyTarget: stringValue(m["foreign_key_target"]), OnDelete: onDelete,
		CascadeWrite: boolValue(m["cascade_write"]), Hidden: hidden,
	}, nil
}

func decodeRelationForeignKey(node *coreyaml.Node, ctx string) ([]string, error) {
	if node != nil && node.Kind == coreyaml.List {
		fk := stringListValue(node)
		if len(fk) == 0 || slices.Contains(fk, "") {
			return nil, fmt.Errorf("%s.foreign_key: want a column name or a non-empty list of them", ctx)
		}
		return fk, nil
	}
	if fk := stringValue(node); fk != "" {
		return []string{fk}, nil
	}
	return nil, nil
}
