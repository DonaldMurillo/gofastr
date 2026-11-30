package samepath

import "testing"

func TestValid(t *testing.T) {
	for p, want := range map[string]bool{
		"/":                 true,
		"/a/b":              true,
		"/a/b?x=1&y=/z":     true,
		"/caf%C3%A9":        true,
		"":                  false,
		"a/b":               false,
		"//evil.example/x":  false,
		"/%2Fevil.example":  false,
		"/a#f":              false,
		`/a\b`:              false,
		"/a?x=\\":           false,
		"/a/%5Cb":           false,
		"/a\x00b":           false,
		"/a\u0085b":         false,
		"/a/%0Ab":           false,
		"/a/%C2%85":         false,
		"/a/./b":            false,
		"/a/../b":           false,
		"/a/%2e%2e/b":       false,
		"/a/%2E/b":          false,
		"/a/%zz":            false,
		"https://x.test/a":  false,
		"javascript:alert1": false,
	} {
		if got := Valid(p); got != want {
			t.Errorf("Valid(%q) = %v, want %v", p, got, want)
		}
	}
}
