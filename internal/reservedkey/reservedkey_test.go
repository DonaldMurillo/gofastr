package reservedkey

import "testing"

func TestIsNamesTheThreeKeys(t *testing.T) {
	for name, want := range map[string]bool{
		"__proto__": true, "constructor": true, "prototype": true,
		"proto": false, "Constructor": false, "count": false, "": false,
	} {
		if Is(name) != want {
			t.Errorf("Is(%q) = %v, want %v", name, !want, want)
		}
	}
}
