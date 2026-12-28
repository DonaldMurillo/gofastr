package b

import "reflect"

// A test may set a field it knows is exported without asking first.
func setInTest(v reflect.Value, i int, val string) {
	v.Field(i).SetString(val)
}
