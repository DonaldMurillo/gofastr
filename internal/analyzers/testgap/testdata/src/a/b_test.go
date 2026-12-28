package a

import "testing"

var lang string

func TestAllowedTypes(t *testing.T) {
	if allowedTypes[0] == "" || denyExts[0] == "" {
		t.Fatal("image/png must be listed")
	}
	if !allowedLang(lang) {
		t.Fatal("RUST must be allowed")
	}
}
