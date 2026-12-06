package deepcopy

import (
	"reflect"
	"testing"
	"time"
)

// Map is what keeps one holder of an event record from writing into
// another's. A copy that stops at the top level is indistinguishable from a
// correct one until a hook masks something NESTED, which is how a shallow
// version shipped and reached the event bus through a shared sub-map.

func TestDeepCopyRebuildsEveryNestedContainer(t *testing.T) {
	src := map[string]any{
		"id":     "r1",
		"scalar": 42,
		"nil":    nil,
		"object": map[string]any{"ssn": "111-22-3333"},
		"rows":   []map[string]any{{"pin": "9999"}},
		"mixed":  []any{map[string]any{"tok": "abc"}, "plain", 7},
	}
	cp := Map(src)

	// Mutating every nested container in the copy must leave the source alone.
	cp["object"].(map[string]any)["ssn"] = "***"
	cp["rows"].([]map[string]any)[0]["pin"] = "***"
	cp["mixed"].([]any)[0].(map[string]any)["tok"] = "***"

	if got := src["object"].(map[string]any)["ssn"]; got != "111-22-3333" {
		t.Errorf("nested map is shared with the copy: ssn=%v", got)
	}
	if got := src["rows"].([]map[string]any)[0]["pin"]; got != "9999" {
		t.Errorf("[]map[string]any element is shared with the copy: pin=%v", got)
	}
	if got := src["mixed"].([]any)[0].(map[string]any)["tok"]; got != "abc" {
		t.Errorf("[]any element is shared with the copy: tok=%v", got)
	}

	// Scalars and nil survive the round trip unchanged.
	if cp["scalar"] != 42 || cp["id"] != "r1" || cp["nil"] != nil {
		t.Errorf("scalars did not survive the copy: %#v", cp)
	}
}

// A scalar must come back EQUAL, not merely non-nil. The first version of this
// asserted `got == nil && v != nil`, which is unsatisfiable for every input it
// listed, returning a constant from the default branch left it green.
func TestDeepCopyValuePassesScalarsThrough(t *testing.T) {
	for _, v := range []any{nil, 1, "s", 2.5, true, int64(7), time.Unix(0, 0).UTC()} {
		if got := Value(v); got != v {
			t.Errorf("Value(%#v) = %#v, want the same value", v, got)
		}
	}
	// []byte is a slice, so it is COPIED rather than passed through, equal
	// contents, different backing array.
	b := []byte("secret")
	got, ok := Value(b).([]byte)
	if !ok || string(got) != "secret" {
		t.Fatalf("Value([]byte) = %#v, want equal contents", got)
	}
	got[0] = 'X'
	if b[0] != 's' {
		t.Error("[]byte was passed through by reference; a hook masking a BLOB column would " +
			"write into the event record")
	}
}

// The type switch names the shapes the framework itself produces. The shapes
// that matter are the ones an application's write hook injects, and a
// hand-written switch only covers what its author thought of. Each entry here
// was verified to be SHARED (not copied) by the first version.
func TestDeepCopyRebuildsUnnamedContainerShapes(t *testing.T) {
	src := map[string]any{
		"bytes":     []byte("4111111111111111"),
		"strings":   []string{"a", "b"},
		"strmap":    map[string]string{"ssn": "111-22-3333"},
		"mapslice":  map[string][]any{"k": {"v"}},
		"nestedmap": [][]map[string]any{{{"pin": "9999"}}},
		"ints":      []int{1, 2, 3},
	}
	cp := Map(src)

	// Mutate every container in the copy.
	copy(cp["bytes"].([]byte), []byte("****************"))
	cp["strings"].([]string)[0] = "***"
	cp["strmap"].(map[string]string)["ssn"] = "***"
	cp["mapslice"].(map[string][]any)["k"][0] = "***"
	cp["nestedmap"].([][]map[string]any)[0][0]["pin"] = "***"
	cp["ints"].([]int)[0] = 99

	if got := string(src["bytes"].([]byte)); got != "4111111111111111" {
		t.Errorf("[]byte is shared with the copy: %q", got)
	}
	if got := src["strings"].([]string)[0]; got != "a" {
		t.Errorf("[]string is shared with the copy: %q", got)
	}
	if got := src["strmap"].(map[string]string)["ssn"]; got != "111-22-3333" {
		t.Errorf("map[string]string is shared with the copy: %q", got)
	}
	if got := src["mapslice"].(map[string][]any)["k"][0]; got != "v" {
		t.Errorf("map[string][]any is shared with the copy: %v", got)
	}
	if got := src["nestedmap"].([][]map[string]any)[0][0]["pin"]; got != "9999" {
		t.Errorf("[][]map[string]any is shared with the copy: %v", got)
	}
	if got := src["ints"].([]int)[0]; got != 1 {
		t.Errorf("[]int is shared with the copy: %v", got)
	}
}

// Nil containers and scalars must survive the reflective path unchanged.
func TestDeepCopyHandlesNilContainersAndScalars(t *testing.T) {
	var nilMap map[string]string
	var nilSlice []string
	src := map[string]any{
		"nilmap":   nilMap,
		"nilslice": nilSlice,
		"time":     time.Unix(0, 0).UTC(),
		"arr":      [2]string{"a", "b"},
	}
	cp := Map(src)
	if cp["nilmap"] != nil && !reflect.ValueOf(cp["nilmap"]).IsNil() {
		t.Errorf("nil map became non-nil: %#v", cp["nilmap"])
	}
	if cp["nilslice"] != nil && !reflect.ValueOf(cp["nilslice"]).IsNil() {
		t.Errorf("nil slice became non-nil: %#v", cp["nilslice"])
	}
	if cp["time"] != src["time"] {
		t.Errorf("time.Time did not survive: %v", cp["time"])
	}
	// An array is a value type, so the copy is independent either way; assert
	// the contents survived rather than identity.
	if cp["arr"].([2]string)[0] != "a" {
		t.Errorf("array did not survive: %#v", cp["arr"])
	}
}

// The reflective fallback's remaining shapes: an array of containers, a nil
// interface element, and a value kind it does not traverse.
func TestDeepCopyReflectCoversArraysAndNilElements(t *testing.T) {
	type holder struct{ N int }
	src := map[string]any{
		"arrOfMaps": [2]map[string]string{{"a": "1"}, {"b": "2"}},
		"withNil":   []any{nil, map[string]any{"k": "v"}},
		"structptr": &holder{N: 1},
	}
	cp := Map(src)

	cp["arrOfMaps"].([2]map[string]string)[0]["a"] = "MUT"
	if got := src["arrOfMaps"].([2]map[string]string)[0]["a"]; got != "1" {
		t.Errorf("an array's element maps are shared with the copy: %q", got)
	}
	cp["withNil"].([]any)[1].(map[string]any)["k"] = "MUT"
	if got := src["withNil"].([]any)[1].(map[string]any)["k"]; got != "v" {
		t.Errorf("a slice element beside a nil is shared with the copy: %q", got)
	}
	if cp["withNil"].([]any)[0] != nil {
		t.Errorf("a nil element did not survive: %#v", cp["withNil"])
	}
	// A pointer to a STRUCT is deliberately not traversed, cloning an
	// arbitrary struct means cloning whatever it embeds (a mutex, a file
	// handle, a driver connection).
	if cp["structptr"] != src["structptr"] {
		t.Errorf("a pointer to a struct should be passed through, not cloned")
	}
}

// A pointer to a plain CONTAINER is not covered by the struct rationale above:
// it is the record's own data one indirection out, and leaving it aliased put
// the response-hook copy and the record already handed to the event goroutine
// back on the same map, the concurrent-map-writes throw the reflective
// fallback exists to prevent.
func TestDeepCopyCopiesPointerContainers(t *testing.T) {
	nested := map[string]any{"secret": "stored"}
	list := []map[string]any{{"secret": "stored"}}
	anys := []any{map[string]any{"secret": "stored"}}
	src := map[string]any{"profile": &nested, "rows": &list, "items": &anys}

	cp := Map(src)

	(*cp["profile"].(*map[string]any))["secret"] = "***"
	if nested["secret"] != "stored" {
		t.Errorf("*map[string]any is shared with the copy: %#v", nested)
	}
	(*cp["rows"].(*[]map[string]any))[0]["secret"] = "***"
	if list[0]["secret"] != "stored" {
		t.Errorf("*[]map[string]any is shared with the copy: %#v", list)
	}
	(*cp["items"].(*[]any))[0].(map[string]any)["secret"] = "***"
	if anys[0].(map[string]any)["secret"] != "stored" {
		t.Errorf("*[]any is shared with the copy: %#v", anys)
	}
}

// reflectValue's Interface arm: reached only for an interface-typed
// element inside a REFLECTIVELY copied container, map[string][]any, or a
// named map type. The typed fast paths cover map[string]any and []any
// directly, so nothing in the suite exercised this, and it is the same
// write-through class one container deeper.
func TestDeepCopyReflectDescendsIntoInterfaceElements(t *testing.T) {
	inner := map[string]any{"pin": "9999"}
	type Extra map[string]any
	src := map[string]any{
		"mapOfAnySlice": map[string][]any{"k": {inner}},
		"namedMap":      Extra{"nested": map[string]any{"ssn": "111"}},
	}
	cp := Map(src)

	cp["mapOfAnySlice"].(map[string][]any)["k"][0].(map[string]any)["pin"] = "***"
	if got := src["mapOfAnySlice"].(map[string][]any)["k"][0].(map[string]any)["pin"]; got != "9999" {
		t.Errorf("an interface element inside map[string][]any is shared with the copy: %q", got)
	}
	cp["namedMap"].(Extra)["nested"].(map[string]any)["ssn"] = "***"
	if got := src["namedMap"].(Extra)["nested"].(map[string]any)["ssn"]; got != "111" {
		t.Errorf("an interface element inside a named map type is shared with the copy: %q", got)
	}
}

// The pointer arm traverses only pointers to containers, and only when
// there is something to traverse. These are the refusals: a nil pointer
// has no pointee, and a pointer to a struct is deliberately left aliased
// (cloning an arbitrary struct means cloning whatever it embeds, a
// mutex, a file handle, a driver connection).
func TestDeepCopyRefusesUncopyablePointers(t *testing.T) {
	type opaque struct{ N int }
	var nilMap *map[string]any
	ptrStruct := &opaque{N: 1}

	row := map[string]any{
		"nil_map_ptr": nilMap,
		"struct_ptr":  ptrStruct,
		"nil_iface":   nil,
		"ptr_slice":   []*opaque{nil, ptrStruct},
	}
	cp := Map(row)

	if cp["nil_map_ptr"] != any(nilMap) {
		t.Error("a nil *map was not passed through untouched")
	}
	if cp["struct_ptr"] != any(ptrStruct) {
		t.Error("a *struct was cloned; the struct exclusion is deliberate")
	}
	if cp["nil_iface"] != nil {
		t.Error("a nil interface value was not passed through")
	}
	// The slice-element copy the old fixture asserted is covered by
	// TestDeepCopyReflectCoversArraysAndNilElements; this test keeps
	// only the pointer refusals.
	if got := cp["ptr_slice"].([]*opaque); got[0] != nil || got[1] != ptrStruct {
		t.Error("a []*struct element was not passed through untouched")
	}
}

// Arrays and maps reach elements through reflectValue rather than
// the typed fast paths, so they exercise the interface- and pointer-element
// arms. A nil interface element and a nil container pointer both have
// nothing to clone and must survive the walk untouched.
func TestDeepCopyWalksArrayAndMapElements(t *testing.T) {
	inner := map[string]any{"k": "v"}
	var nilMapPtr *map[string]any

	row := map[string]any{
		"arr":       [2]any{nil, inner},
		"ptr_map":   map[string]*map[string]any{"a": nilMapPtr, "b": &inner},
		"nil_slice": []any(nil),
	}
	cp := Map(row)

	arr := cp["arr"].([2]any)
	if arr[0] != nil {
		t.Error("a nil interface element did not survive the array walk")
	}
	arr[1].(map[string]any)["k"] = "mutated"
	if inner["k"] != "v" {
		t.Error("mutating the copied array element reached the original map")
	}
	if s, ok := cp["nil_slice"].([]any); !ok || s != nil {
		t.Errorf("the nil slice fixture became %#v; want nil preserved", cp["nil_slice"])
	}

	m := cp["ptr_map"].(map[string]*map[string]any)
	if m["a"] != nil {
		t.Error("a nil *map value did not survive the map walk")
	}
	if m["b"] == &inner {
		t.Error("a *map value was aliased rather than copied")
	}
}

// Anything that is not a container falls through untouched. Channels and
// funcs are the honest examples: there is no meaningful clone, and the
// pointer work must not have widened the walk into them.
func TestDeepCopyPassesThroughOpaqueKinds(t *testing.T) {
	ch := make(chan int, 1)
	fn := func() {}
	row := map[string]any{"chan": ch, "func": fn}

	cp := Map(row)
	if cp["chan"] != any(ch) {
		t.Error("a channel was not passed through untouched")
	}
	if cp["func"] == nil {
		t.Error("a func was dropped rather than passed through")
	}
}

// The typed fast paths must preserve nilness the way the reflective
// fallback does: a payload's JSON null reaches response hooks and the
// event record as null, not as an empty object or array, and an empty
// non-nil byte slice does not collapse to nil. Map keeps its own
// top-level contract: a nil ROW copies to an empty map.
func TestValuePreservesNilnessOnTypedPaths(t *testing.T) {
	var nilMap map[string]any
	if m, ok := Value(nilMap).(map[string]any); !ok || m != nil {
		t.Errorf("Value(nil map) = %#v; want the nil map back", Value(nilMap))
	}
	var nilRows []map[string]any
	if s, ok := Value(nilRows).([]map[string]any); !ok || s != nil {
		t.Errorf("Value(nil []map) = %#v; want the nil slice back", Value(nilRows))
	}
	var nilAny []any
	if s, ok := Value(nilAny).([]any); !ok || s != nil {
		t.Errorf("Value(nil []any) = %#v; want the nil slice back", Value(nilAny))
	}
	if b, ok := Value([]byte{}).([]byte); !ok || b == nil {
		t.Error("Value(empty []byte) collapsed the empty slice to nil")
	}

	row := map[string]any{
		"obj":   map[string]any(nil),
		"rows":  []map[string]any(nil),
		"items": []any(nil),
	}
	cp := Map(row)
	if m, ok := cp["obj"].(map[string]any); !ok || m != nil {
		t.Errorf("nested nil map became %#v; want null preserved", cp["obj"])
	}
	if s, ok := cp["rows"].([]map[string]any); !ok || s != nil {
		t.Errorf("nested nil []map became %#v; want null preserved", cp["rows"])
	}
	if s, ok := cp["items"].([]any); !ok || s != nil {
		t.Errorf("nested nil []any became %#v; want null preserved", cp["items"])
	}

	if got := Map(nil); got == nil || len(got) != 0 {
		t.Errorf("Map(nil) = %#v; want the documented empty map", got)
	}
}

func TestValuePreservesNilMapSliceSlots(t *testing.T) {
	src := []map[string]any{nil, {}, {"nested": map[string]any{"value": "original"}}}
	cp := Value(src).([]map[string]any)
	if cp[0] != nil {
		t.Errorf("nil slot became %#v", cp[0])
	}
	if cp[1] == nil || len(cp[1]) != 0 {
		t.Fatalf("empty slot became %#v", cp[1])
	}
	cp[0] = map[string]any{"added": true}
	cp[1]["added"] = true
	cp[2]["nested"].(map[string]any)["value"] = "changed"
	if src[0] != nil || len(src[1]) != 0 || src[2]["nested"].(map[string]any)["value"] != "original" {
		t.Fatalf("copy writes reached the source: %#v", src)
	}
}

func TestValuePreservesDefinedPointerTypes(t *testing.T) {
	type rowPtr *map[string]string
	row := map[string]string{"field": "original"}
	if _, ok := Value(rowPtr(&row)).(rowPtr); !ok {
		t.Error("copy lost the defined pointer type")
	}
	got := Value([]rowPtr{&row}).([]rowPtr)
	(*got[0])["field"] = "copied"
	if row["field"] != "original" {
		t.Fatal("copied pointer shares its map with the source")
	}
}

type promotedLeaf struct {
	Tags []string
}

type promoted struct {
	promotedLeaf
	Meta map[string]int
}

type pointerLeaf struct {
	Labels []string
}

type withPromoted struct {
	promoted
	*pointerLeaf
	Name string
}

func TestExportedDetachesFieldsPromotedThroughValueEmbeds(t *testing.T) {
	shared := &pointerLeaf{Labels: []string{"shared"}}
	src := withPromoted{
		promoted:    promoted{promotedLeaf: promotedLeaf{Tags: []string{"a"}}, Meta: map[string]int{"n": 1}},
		pointerLeaf: shared,
		Name:        "n",
	}
	cp := Exported(src).(withPromoted)
	cp.Tags[0] = "EDIT"
	cp.Meta["n"] = 2
	if src.Tags[0] != "a" || src.Meta["n"] != 1 {
		t.Fatalf("promoted fields still shared: Tags=%v Meta=%v", src.Tags, src.Meta)
	}
	if cp.Name != "n" || cp.pointerLeaf != shared || shared.Labels[0] != "shared" {
		t.Fatalf("pointer embed = %p %v, want the original pointer, untouched", cp.pointerLeaf, shared.Labels)
	}
}
