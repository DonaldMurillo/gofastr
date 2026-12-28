package a

import "reflect"

// A test may walk the top level only: quiet.
func tagsInTest(t reflect.Type) []string {
	var out []string
	for i := 0; i < t.NumField(); i++ {
		out = append(out, t.Field(i).Tag.Get("json"))
	}
	return out
}
