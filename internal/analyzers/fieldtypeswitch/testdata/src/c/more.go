package c

import (
	lookalike "c/other"
	"c/schema"
)

// AutoGenerate is a closed enum too.
func autoGen(a schema.AutoGenerate) string {
	switch a { // want `switch on AutoGenerate handles 1 of 2 constants`
	case schema.UUID:
		return "uuid"
	}
	return ""
}

// Another package's FieldType is not the schema enum.
func otherEnum(t lookalike.FieldType) string {
	switch t {
	case lookalike.A:
		return "a"
	}
	return ""
}
