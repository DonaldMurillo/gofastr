package textsafe

import (
	"strings"
	"testing"
)

func TestStripANSIRemovesWholeSequences(t *testing.T) {
	for in, want := range map[string]string{
		"\x1b[1mok\x1b[0m":           "ok",
		"\x1b[\x1b[31m31mred":        "31m31mred",
		"\x1b]0;title\x07after":      "after",
		"\x1b]8;;http://x\x1b\\link": "link",
		"\u009b31mred\u009b0m":       "red",
		"\u009d0;title\u009cafter":   "after",
		"\x1bPdcs\x1b\\x":            "x",
		"\x1b(Bplain":                "plain",
		"no escapes here":            "no escapes here",
		"trailing\x1b":               "trailing",
		"\x1b[\x1b[\x1b[0m0m1mx":     "0m1mx",
	} {
		got := StripANSI(in)
		if got != want {
			t.Errorf("StripANSI(%q) = %q, want %q", in, got, want)
		}
		if strings.ContainsAny(got, "\x1b\u009b\u009d\u0090") {
			t.Errorf("StripANSI(%q) left an introducer: %q", in, got)
		}
	}
}

// A C1 introducer may arrive as its raw 8-bit byte, which is not valid
// UTF-8, as well as its UTF-8 encoding; a byte 0x80-0x9F inside a valid
// UTF-8 rune is a continuation byte and stays.
func TestStripANSIRemovesRaw8BitIntroducers(t *testing.T) {
	for in, want := range map[string]string{
		"\x9b31mred\x9b0m":       "red",
		"\x9d0;title\x07after":   "after",
		"\x9d0;title\x9cafter":   "after",
		"\x90dcs\x9cx":           "x",
		"\x9d0;本ě\x07ok":         "ok",
		"日本ě\x9b1mx":             "日本ěx",
		"ěš 本":                   "ěš 本",
		"bad\xffbyte\x9c":        "bad\xffbyte\x9c",
		"\x9b":                   "",
		"mixed\x1b[1m\x9b2mtext": "mixedtext",
	} {
		if got := StripANSI(in); got != want {
			t.Errorf("StripANSI(%q) = %q, want %q", in, got, want)
		}
	}
}
