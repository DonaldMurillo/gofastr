package appspec

import (
	"testing"

	coreyaml "github.com/DonaldMurillo/gofastr/core/yaml"
	"github.com/DonaldMurillo/gofastr/framework"
)

// ── appspec.go scalar/value helpers ─────────────────────────────────

func sc(v any) *coreyaml.Node { return &coreyaml.Node{Kind: coreyaml.Scalar, Value: v} }

func lst(n ...*coreyaml.Node) *coreyaml.Node {
	return &coreyaml.Node{Kind: coreyaml.List, List: n}
}

func mp(m map[string]*coreyaml.Node) *coreyaml.Node {
	return &coreyaml.Node{Kind: coreyaml.Map, Map: m}
}

func TestAppSpecScalarHelpers(t *testing.T) {
	// boolValue
	if !boolValue(sc(true)) || boolValue(sc("false")) {
		t.Fatal("boolValue bool")
	}
	if !boolValue(sc("TRUE")) {
		t.Fatal("boolValue string true")
	}
	if boolValue(nil) || boolValue(lst()) {
		t.Fatal("boolValue non-scalar")
	}
	// scalarValue
	if scalarValue(sc("hi")) != "hi" || scalarValue(lst()) != nil {
		t.Fatal("scalarValue")
	}
}

func TestAppSpecNumberHelpers(t *testing.T) {
	numbers := map[string]*coreyaml.Node{"int": sc(int64(5)), "float": sc(1.5), "word": sc("x")}
	// intValue
	if n, err := intValue(numbers, "int", "c"); n != 5 || err != nil {
		t.Fatalf("intValue int = %d, %v", n, err)
	}
	if n, err := intValue(numbers, "absent", "c"); n != 0 || err != nil {
		t.Fatalf("intValue absent = %d, %v", n, err)
	}
	for _, key := range []string{"float", "word"} {
		if n, err := intValue(numbers, key, "c"); err == nil {
			t.Fatalf("intValue %s = %d, want an error", key, n)
		}
	}
	// floatValue
	if n, err := floatValue(numbers, "float", "c"); err != nil || n == nil || *n != 1.5 {
		t.Fatalf("floatValue float = %v, %v", n, err)
	}
	if n, err := floatValue(numbers, "absent", "c"); n != nil || err != nil {
		t.Fatalf("floatValue absent = %v, %v", n, err)
	}
	if n, err := floatValue(numbers, "word", "c"); err == nil {
		t.Fatalf("floatValue word = %v, want an error", n)
	}
}

func TestExpectMapAndList(t *testing.T) {
	if _, err := expectMap(nil, "x"); err == nil {
		t.Fatal("nil map should error")
	}
	if _, err := expectMap(lst(), "x"); err == nil {
		t.Fatal("list-as-map should error")
	}
	if _, err := expectMap(mp(nil), "x"); err != nil {
		t.Fatalf("valid map: %v", err)
	}
	if l, err := expectList(nil, "x"); err != nil || l != nil {
		t.Fatal("nil list → nil,nil")
	}
	if _, err := expectList(sc("x"), "y"); err == nil {
		t.Fatal("scalar-as-list should error")
	}
	if _, err := expectList(lst(sc("a")), "y"); err != nil {
		t.Fatalf("valid list: %v", err)
	}
}

func TestRelationTypeFromStringAndScreenType(t *testing.T) {
	good := map[string]framework.RelationType{
		"": framework.RelManyToOne, "belongs_to": framework.RelManyToOne,
		"has_one": framework.RelHasOne, "has_many": framework.RelHasMany,
		"many_to_many": framework.RelManyToMany,
	}
	for in, want := range good {
		got, err := relationTypeFromString(in)
		if err != nil || got != want {
			t.Errorf("relationTypeFromString(%q)=%v,%v want %v", in, got, err, want)
		}
	}
	if _, err := relationTypeFromString("bogus"); err == nil {
		t.Fatal("bad relation type")
	}

	st := map[string]string{
		"": "app.ScreenPage", "page": "app.ScreenPage", "drawer": "app.ScreenDrawer",
		"sheet": "app.ScreenSheet", "dialog": "app.ScreenDialog", "modal": "app.ScreenDialog",
	}
	for in, want := range st {
		got, err := ScreenTypeConst(in)
		if err != nil || got != want {
			t.Errorf("screenTypeConst(%q)=%q,%v want %q", in, got, err, want)
		}
	}
	if _, err := ScreenTypeConst("bogus"); err == nil {
		t.Fatal("bad screen type")
	}
}

func TestAppSpecThemeColorPathAll(t *testing.T) {
	keys := []string{"primary", "primary-fg", "secondary", "background", "surface",
		"surface-soft", "text", "text-muted", "text-subtle", "border", "border-strong",
		"accent", "success", "warning", "danger", "danger-fg", "info"}
	for _, k := range keys {
		if _, ok := AppSpecThemeColorPath(k); !ok {
			t.Errorf("appSpecThemeColorPath(%q) not ok", k)
		}
	}
	if _, ok := AppSpecThemeColorPath("nonsense"); ok {
		t.Fatal("unknown key should be !ok")
	}
}
