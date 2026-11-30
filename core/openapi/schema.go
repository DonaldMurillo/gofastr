package openapi

import "github.com/DonaldMurillo/gofastr/core/schema"

// FieldToSchema returns the OpenAPI 3.1 schema object for one field.
func FieldToSchema(field schema.Field) map[string]any {
	prop := schema.FieldProperty(field)
	switch field.Type {
	case schema.Relation:
		prop["format"] = "uuid"
	case schema.File:
		prop["format"] = "binary"
	default:
		// Every other type keeps FieldProperty's format.
	}
	if field.ReadOnly || field.AutoGenerate != schema.AutoNone {
		prop["readOnly"] = true
	}
	return prop
}

// Nullable widens prop to accept null: a type T becomes [T, "null"] and
// an enum gains null.
func Nullable(prop map[string]any) {
	if t, ok := prop["type"].(string); ok {
		prop["type"] = []any{t, "null"}
	}
	if values, ok := prop["enum"].([]string); ok {
		enum := make([]any, 0, len(values)+1)
		for _, v := range values {
			enum = append(enum, v)
		}
		prop["enum"] = append(enum, nil)
	}
}

// FieldsToSchema returns the object schema for fields, keyed by wire name,
// leaving out every Hidden field.
func FieldsToSchema(fields []schema.Field) map[string]any {
	properties := make(map[string]any, len(fields))
	required := make([]string, 0)

	for _, f := range fields {
		if f.Hidden {
			continue
		}
		name := f.Name
		if f.WireName != "" {
			name = f.WireName
		}
		properties[name] = FieldToSchema(f)
		if f.Required {
			required = append(required, name)
		}
	}

	obj := map[string]any{
		"type":       "object",
		"properties": properties,
	}
	if len(required) > 0 {
		obj["required"] = required
	}

	return obj
}
