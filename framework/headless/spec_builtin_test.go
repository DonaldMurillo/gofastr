package headless

import "testing"

func TestBuiltinSpecNamesMatchRegisteredSpecs(t *testing.T) {
	specs := Specs()
	if len(specs) < len(builtinSpecNames) {
		t.Fatalf("Specs() returned %d specs, fewer than %d builtinSpecNames", len(specs), len(builtinSpecNames))
	}
	got := make(map[string]bool, len(specs))
	for _, sp := range specs {
		got[sp.Name] = true
		if !builtinSpecNames[sp.Name] {
			t.Errorf("spec %q registered by registerBuiltinSpecs is missing from builtinSpecNames", sp.Name)
		}
	}
	for name := range builtinSpecNames {
		if !got[name] {
			t.Errorf("builtinSpecNames entry %q was not registered by registerBuiltinSpecs", name)
		}
	}
}
