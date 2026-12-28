package c

import "c/schema"

// A test may switch on a subset: quiet.
func subsetInTest(t schema.FieldType) bool {
	switch t {
	case schema.String:
		return true
	}
	return false
}
