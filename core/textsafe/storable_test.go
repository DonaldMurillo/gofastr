package textsafe

import "testing"

func TestStorable(t *testing.T) {
	for _, value := range []string{"", "plain", "café 東京 🐈", "line\n\tbreak", "\u202e", "�"} {
		if !Storable(value) {
			t.Errorf("Storable(%q) = false", value)
		}
	}
	for _, value := range []string{"\x00", "a\x00b", "bad\xff", "\xc0\x80", "\xed\xa0\x80", "\xed\xbf\xbf"} {
		if Storable(value) {
			t.Errorf("Storable(%q) = true", value)
		}
	}
}

func TestStorableText(t *testing.T) {
	for in, want := range map[string]string{
		"":                       "",
		"plain café":             "plain café",
		"read\x00fault\xff\xfe.": "read\uFFFDfault\uFFFD.",
		"cut rune \xe2\x82":      "cut rune \uFFFD",
		"line\r\nbreak":          "line%0d%0abreak",
	} {
		got := StorableText(in)
		if got != want || !Storable(got) {
			t.Errorf("StorableText(%q) = %q (storable %v), want %q", in, got, Storable(got), want)
		}
	}
}
