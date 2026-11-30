package a

import (
	"reflect"
	"strconv"
)

func setInTest(v reflect.Value, s string) {
	f, _ := strconv.ParseFloat(s, 64)
	v.SetFloat(f)
}
