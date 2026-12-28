package entity

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
)

// EntityDeclaration is the grouped JSON/YAML shape of an entity.
type EntityDeclaration struct {
	Name   string             `json:"name"`
	Table  string             `json:"table,omitempty"`
	Fields []FieldDeclaration `json:"fields"`
	// PrimaryKey mirrors EntityConfig.PrimaryKey as primary_key.
	PrimaryKey   []string               `json:"primary_key,omitempty"`
	Relations    []Relation             `json:"relations,omitempty"`
	Endpoints    []Endpoint             `json:"endpoints,omitempty"`
	Scope        *ScopeDeclaration      `json:"scope,omitempty"`
	Pagination   *PaginationDeclaration `json:"pagination,omitempty"`
	Exposure     *ExposureDeclaration   `json:"exposure,omitempty"`
	SearchFields []string               `json:"search_fields,omitempty"`
	StrictInput  bool                   `json:"strict_input,omitempty"`
	Timestamps   *bool                  `json:"timestamps,omitempty"`
	Indices      []Index                `json:"indices,omitempty"`
	Properties   map[string]any         `json:"properties,omitempty"`
	Renames      map[string]string      `json:"renames,omitempty"`
	// Display mirrors EntityConfig.Display; it has no flat shorthand.
	Display *DisplayConfig `json:"display,omitempty"`
	// States mirrors EntityConfig.States.
	States *StatesConfig `json:"states,omitempty"`
}

// UnmarshalJSON accepts grouped declarations and the flat shorthand; a flat key
// and its grouped key must agree. Numbers keep their exact digits.
func (d *EntityDeclaration) UnmarshalJSON(data []byte) error {
	type grouped EntityDeclaration
	var decoded grouped
	if err := jsonexact.Unmarshal(data, &decoded); err != nil {
		return err
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(data, &root); err != nil {
		return err
	}
	scopeJSON, err := declarationGroupJSON(root, "scope")
	if err != nil {
		return err
	}
	paginationJSON, err := declarationGroupJSON(root, "pagination")
	if err != nil {
		return err
	}
	exposureJSON, err := declarationGroupJSON(root, "exposure")
	if err != nil {
		return err
	}

	*d = EntityDeclaration(decoded)
	if err := mergeDeclarationGroup(d.Name, root, "scope", scopeJSON, &d.Scope); err != nil {
		return err
	}
	if err := mergeDeclarationGroup(d.Name, root, "pagination", paginationJSON, &d.Pagination); err != nil {
		return err
	}
	return mergeDeclarationGroup(d.Name, root, "exposure", exposureJSON, &d.Exposure)
}

// declField merges one flat key into its field of a declaration group.
type declField struct {
	key   string
	merge func(entity, group string, root, groupJSON map[string]json.RawMessage) error
}

// declFieldOf binds key to dst, keeping dst's concrete type so the merge
// decodes into it directly.
func declFieldOf[T any](key string, dst *T) declField {
	return declField{key, func(entity, group string, root, groupJSON map[string]json.RawMessage) error {
		return mergeDeclarationJSONField(entity, group, root, groupJSON, key, dst)
	}}
}

func (s *ScopeDeclaration) declFields() []declField {
	return []declField{
		declFieldOf("soft_delete", &s.SoftDelete),
		declFieldOf("multi_tenant", &s.MultiTenant),
		declFieldOf("tenant_field", &s.TenantField),
		declFieldOf("owner_field", &s.OwnerField),
		declFieldOf("cross_owner_read", &s.CrossOwnerRead),
	}
}

func (p *PaginationDeclaration) declFields() []declField {
	return []declField{
		declFieldOf("cursor_field", &p.CursorField),
		declFieldOf("cursor_fields", &p.CursorFields),
		declFieldOf("max_list_limit", &p.MaxListLimit),
	}
}

func (e *ExposureDeclaration) declFields() []declField {
	return []declField{
		declFieldOf("crud", &e.CRUD),
		declFieldOf("mcp", &e.MCP),
		declFieldOf("public", &e.Public),
		declFieldOf("reader", &e.Reader),
		declFieldOf("access", &e.Access),
		declFieldOf("read_scope", &e.ReadScope),
	}
}

// mergeDeclarationGroup merges the group's flat shorthand keys into *dst,
// creating it when only flat keys are set, stopping at the first error.
func mergeDeclarationGroup[G any, PG interface {
	*G
	declFields() []declField
}](entity string, root map[string]json.RawMessage, group string, groupJSON map[string]json.RawMessage, dst *PG) error {
	if *dst == nil {
		if !slices.ContainsFunc(PG(new(G)).declFields(), func(f declField) bool { _, ok := root[f.key]; return ok }) {
			return nil
		}
		*dst = new(G)
	}
	for _, f := range (*dst).declFields() {
		if err := f.merge(entity, group, root, groupJSON); err != nil {
			return err
		}
	}
	return nil
}

func declarationGroupJSON(root map[string]json.RawMessage, key string) (map[string]json.RawMessage, error) {
	raw, ok := root[key]
	if !ok {
		return nil, nil
	}
	var group map[string]json.RawMessage
	if err := json.Unmarshal(raw, &group); err != nil {
		return nil, fmt.Errorf("%s must be an object: %w", key, err)
	}
	return group, nil
}

func mergeDeclarationJSONField[T any](
	entityName, groupName string,
	root, group map[string]json.RawMessage,
	key string,
	target *T,
) error {
	flatRaw, flatSet := root[key]
	if !flatSet {
		return nil
	}
	var flat T
	//gofastr:allow(floatnum) T is a scope/pagination/exposure key type (bool, *bool, string, []string, int, *AccessDeclaration, *ReadScopeDeclaration): none holds an interface value
	if err := json.Unmarshal(flatRaw, &flat); err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	if groupedRaw, groupedSet := group[key]; groupedSet {
		var grouped T
		//gofastr:allow(floatnum) same T as the flat decode above: no interface value to round
		if err := json.Unmarshal(groupedRaw, &grouped); err != nil {
			return fmt.Errorf("%s.%s: %w", groupName, key, err)
		}
		if !reflect.DeepEqual(flat, grouped) {
			return fmt.Errorf(
				"entity %q: conflicting declaration values for %s and %s.%s (%v != %v)",
				entityName, key, groupName, key, flat, grouped,
			)
		}
	}
	*target = flat
	return nil
}

// ScopeDeclaration is the JSON/YAML shape of ScopeConfig.
type ScopeDeclaration struct {
	SoftDelete     bool   `json:"soft_delete,omitempty"`
	MultiTenant    bool   `json:"multi_tenant,omitempty"`
	TenantField    string `json:"tenant_field,omitempty"`
	OwnerField     string `json:"owner_field,omitempty"`
	CrossOwnerRead string `json:"cross_owner_read,omitempty"`
}

// PaginationDeclaration is the JSON/YAML shape of PaginationConfig.
type PaginationDeclaration struct {
	CursorField  string   `json:"cursor_field,omitempty"`
	CursorFields []string `json:"cursor_fields,omitempty"`
	MaxListLimit int      `json:"max_list_limit,omitempty"`
}

// ExposureDeclaration is the JSON/YAML shape of ExposureConfig.
type ExposureDeclaration struct {
	CRUD      *bool                 `json:"crud,omitempty"`
	MCP       bool                  `json:"mcp,omitempty"`
	Public    bool                  `json:"public,omitempty"`
	Reader    bool                  `json:"reader,omitempty"`
	Access    *AccessDeclaration    `json:"access,omitempty"`
	ReadScope *ReadScopeDeclaration `json:"read_scope,omitempty"`
}

// AccessDeclaration is the JSON/YAML shape of AccessControl.
type AccessDeclaration struct {
	Read   string `json:"read,omitempty"`
	Create string `json:"create,omitempty"`
	Update string `json:"update,omitempty"`
	Delete string `json:"delete,omitempty"`
}

// ReadScopeDeclaration is the JSON/YAML shape of ReadScopeConfig.
type ReadScopeDeclaration struct {
	Filter       []RowPredicateDeclaration `json:"filter,omitempty"`
	Unrestricted string                    `json:"unrestricted,omitempty"`
}

// RowPredicateDeclaration is the JSON/YAML shape of RowPredicate.
type RowPredicateDeclaration struct {
	Field  string   `json:"field"`
	Op     string   `json:"op,omitempty"`
	Value  string   `json:"value,omitempty"`
	Values []string `json:"values,omitempty"`
}

// FieldDeclaration is a JSON-friendly schema.Field.
type FieldDeclaration struct {
	Name         string   `json:"name"`
	Type         string   `json:"type"`
	Required     bool     `json:"required,omitempty"`
	Unique       bool     `json:"unique,omitempty"`
	Default      any      `json:"default,omitempty"`
	AutoGenerate string   `json:"auto_generate,omitempty"`
	ReadOnly     bool     `json:"read_only,omitempty"`
	Hidden       bool     `json:"hidden,omitempty"`
	NoQuery      bool     `json:"no_query,omitempty"`
	Max          *float64 `json:"max,omitempty"`
	Min          *float64 `json:"min,omitempty"`
	Pattern      string   `json:"pattern,omitempty"`
	Values       []string `json:"values,omitempty"`
	To           string   `json:"to,omitempty"`
	Many         bool     `json:"many,omitempty"`
}

// Config converts d into an EntityConfig sharing no slices, checking a declared primary key.
func (d EntityDeclaration) Config() (EntityConfig, error) {
	if d.Name == "" {
		return EntityConfig{}, fmt.Errorf("name is required")
	}
	fields := make([]schema.Field, 0, len(d.Fields))
	for _, fd := range d.Fields {
		field, err := fd.Field()
		if err != nil {
			return EntityConfig{}, fmt.Errorf("field %q: %w", fd.Name, err)
		}
		fields = append(fields, field)
	}

	scope := &ScopeConfig{}
	if d.Scope != nil {
		*scope = ScopeConfig{
			SoftDelete: d.Scope.SoftDelete, MultiTenant: d.Scope.MultiTenant,
			TenantField: d.Scope.TenantField, OwnerField: d.Scope.OwnerField,
			CrossOwnerRead: d.Scope.CrossOwnerRead,
		}
	}
	pagination := &PaginationConfig{}
	if d.Pagination != nil {
		*pagination = PaginationConfig{
			CursorField:  d.Pagination.CursorField,
			CursorFields: append([]string(nil), d.Pagination.CursorFields...),
			MaxListLimit: d.Pagination.MaxListLimit,
		}
	}
	exposure := &ExposureConfig{}
	if d.Exposure != nil {
		exposure.CRUD = d.Exposure.CRUD
		exposure.MCP = d.Exposure.MCP
		exposure.Public = d.Exposure.Public
		exposure.Reader = d.Exposure.Reader
		if d.Exposure.Access != nil {
			exposure.Access = AccessControl{
				Read: d.Exposure.Access.Read, Create: d.Exposure.Access.Create,
				Update: d.Exposure.Access.Update, Delete: d.Exposure.Access.Delete,
			}
		}
		if d.Exposure.ReadScope != nil {
			rs := &ReadScopeConfig{Unrestricted: d.Exposure.ReadScope.Unrestricted}
			rs.Filter = append([]RowPredicate(nil), readScopePredicates(d.Exposure.ReadScope.Filter)...)
			exposure.ReadScope = rs
		}
	}
	cfg := EntityConfig{
		Name:         d.Name,
		Table:        d.Table,
		Fields:       fields,
		PrimaryKey:   slices.Clone(d.PrimaryKey),
		Relations:    copyRelations(d.Relations),
		Endpoints:    copyEndpoints(d.Endpoints),
		Scope:        scope,
		Pagination:   pagination,
		Exposure:     exposure,
		SearchFields: slices.Clone(d.SearchFields),
		StrictInput:  d.StrictInput,
		Timestamps:   d.Timestamps,
		Indices:      copyIndices(d.Indices),
		Properties:   d.Properties,
		Renames:      d.Renames,
		Display:      copyDisplayConfig(d.Display),
		States:       copyStatesConfig(d.States),
	}
	if cfg.PrimaryKey == nil {
		return cfg, nil
	}
	if err := cfg.keyColumnsErr(); err != nil {
		return EntityConfig{}, err
	}
	if err := cfg.keyServedErr(); err != nil {
		return EntityConfig{}, err
	}
	return cfg, nil
}

func copyEndpoints(endpoints []Endpoint) []Endpoint {
	out := slices.Clone(endpoints)
	for i := range out {
		out[i].InputSchema = copyEndpointFields(out[i].InputSchema)
		out[i].OutputSchema = copyEndpointFields(out[i].OutputSchema)
	}
	return out
}

func copyEndpointFields(fields []schema.Field) []schema.Field {
	out := slices.Clone(fields)
	for i := range out {
		out[i].Values = slices.Clone(out[i].Values)
	}
	return out
}

func copyIndices(indices []Index) []Index {
	out := slices.Clone(indices)
	for i := range out {
		out[i].Columns = slices.Clone(out[i].Columns)
	}
	return out
}

func readScopePredicates(preds []RowPredicateDeclaration) []RowPredicate {
	if len(preds) == 0 {
		return nil
	}
	out := make([]RowPredicate, 0, len(preds))
	for _, p := range preds {
		out = append(out, RowPredicate{
			Field: p.Field, Op: p.Op, Value: p.Value,
			Values: append([]string(nil), p.Values...),
		})
	}
	return out
}

// Field converts a JSON field declaration into schema.Field.
func (fd FieldDeclaration) Field() (schema.Field, error) {
	if fd.Name == "" {
		return schema.Field{}, fmt.Errorf("name is required")
	}
	fieldType, err := parseFieldType(fd.Type)
	if err != nil {
		return schema.Field{}, err
	}
	auto, err := parseAutoGenerate(fd.AutoGenerate)
	if err != nil {
		return schema.Field{}, err
	}
	return schema.Field{
		Name:         fd.Name,
		Type:         fieldType,
		Required:     fd.Required,
		Unique:       fd.Unique,
		Default:      fd.Default,
		AutoGenerate: auto,
		ReadOnly:     fd.ReadOnly,
		Hidden:       fd.Hidden,
		NoQuery:      fd.NoQuery,
		Max:          fd.Max,
		Min:          fd.Min,
		Pattern:      fd.Pattern,
		Values:       slices.Clone(fd.Values),
		To:           fd.To,
		Many:         fd.Many,
	}, nil
}

var fieldTypes = []struct {
	name, alias string
	fieldType   schema.FieldType
}{
	{"string", "", schema.String},
	{"text", "", schema.Text},
	{"int", "integer", schema.Int},
	{"float", "number", schema.Float},
	{"decimal", "", schema.Decimal},
	{"bool", "boolean", schema.Bool},
	{"enum", "", schema.Enum},
	{"uuid", "", schema.UUID},
	{"timestamp", "datetime", schema.Timestamp},
	{"date", "", schema.Date},
	{"json", "", schema.JSON},
	{"relation", "", schema.Relation},
	{"image", "", schema.Image},
	{"file", "", schema.File},
}

// FieldTypeNames returns the names FieldDeclaration.Type takes.
func FieldTypeNames() []string {
	names := make([]string, len(fieldTypes))
	for i, t := range fieldTypes {
		names[i] = t.name
	}
	return names
}

func parseFieldType(value string) (schema.FieldType, error) {
	name := strings.ToLower(strings.TrimSpace(value))
	if name == "" {
		return schema.String, nil
	}
	for _, t := range fieldTypes {
		if name == t.name || name == t.alias {
			return t.fieldType, nil
		}
	}
	return schema.String, fmt.Errorf("unknown type %q", value)
}

func parseAutoGenerate(value string) (schema.AutoGenerate, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "none":
		return schema.AutoNone, nil
	case "uuid":
		return schema.AutoUUID, nil
	case "timestamp":
		return schema.AutoTimestamp, nil
	case "increment", "auto_increment":
		return schema.AutoIncrement, nil
	default:
		return schema.AutoNone, fmt.Errorf("unknown auto_generate %q", value)
	}
}
