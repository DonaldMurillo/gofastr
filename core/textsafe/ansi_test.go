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
