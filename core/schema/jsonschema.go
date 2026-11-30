package schema

import (
	"math"
	"slices"
)

// JSONSchema returns the JSON Schema draft-07 object for fields, keyed by wire name.
func JSONSchema(fields []Field) map[string]any {
	properties := make(map[string]any, len(fields))
	required := make([]string, 0)

	for _, f := range fields {
		prop := fieldToJSONSchema(f)
		name := f.Name
		if f.WireName != "" {
			name = f.WireName
		}
		properties[name] = prop
		if f.Required {
			required = append(required, name)
		}
	}

	schema := map[string]any{
		"$schema": "http://json-schema.org/draft-07/schema#",
		"type":    "object",
	}

	if len(properties) > 0 {
		schema["properties"] = properties
	}
	if len(required) > 0 {
		schema["required"] = required
	}

	return schema
}

func fieldToJSONSchema(f Field) map[string]any {
	prop := FieldProperty(f)
	switch f.Type {
	case UUID:
		prop["pattern"] = uuidRe.String()
	case Relation:
		prop["format"] = "relation"
	case File:
		prop["format"] = "uri"
	default:
		// Every other type keeps FieldProperty's format.
	}
	return prop
}

// FieldProperty is the JSON Schema property for f that JSONSchema and the OpenAPI schemas both start from: its type and format, length and numeric bounds, pattern, enum, default and relation flags.
// A relation and a file carry no format; each caller sets its own.
func FieldProperty(f Field) map[string]any {
	prop := map[string]any{}
	switch f.Type {
	case String, Text:
		prop["type"] = "string"
		if f.Type == Text {
			prop["format"] = "textarea"
		}
		if f.Min != nil {
			if n, ok := LengthBound(*f.Min, math.Ceil); ok {
				prop["minLength"] = n
			}
		}
		if f.Max != nil {
			if n, ok := LengthBound(*f.Max, math.Floor); ok {
				prop["maxLength"] = n
			}
		}
		if f.Pattern != "" {
			prop["pattern"] = f.Pattern
		}
	case Int, Float:
		prop["type"] = "number"
		if f.Type == Int {
			prop["type"] = "integer"
		}
		if f.Min != nil {
			prop["minimum"] = *f.Min
		}
		if f.Max != nil {
			prop["maximum"] = *f.Max
		}
	case Decimal:
		prop["type"] = "string"
		prop["format"] = "decimal"
	case Bool:
		prop["type"] = "boolean"
	case Enum:
		prop["type"] = "string"
		if len(f.Values) > 0 {
			prop["enum"] = slices.Clone(f.Values)
		}
	case UUID:
		prop["type"] = "string"
		prop["format"] = "uuid"
	case Timestamp:
		prop["type"] = "string"
		prop["format"] = "date-time"
	case Date:
		prop["type"] = "string"
		prop["format"] = "date"
	case JSON:
	case Relation:
		prop["type"] = "string"
		if f.To != "" {
			prop["x-relation"] = f.To
		}
		if f.Many {
			prop["x-many"] = true
		}
	case Image:
		prop["type"] = "string"
		prop["format"] = "uri"
	case File:
		prop["type"] = "string"
	}
	if f.Default != nil {
		prop["default"] = f.Default
	}
	return prop
}
