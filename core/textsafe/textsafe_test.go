package textsafe

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func checkMapFn(t *testing.T, name string, fn func(string) string, cases map[string]string) {
	t.Helper()
	for in, want := range cases {
		if got := fn(in); got != want {
			t.Errorf("%s(%q) = %q, want %q", name, in, got, want)
		}
	}
}

func checkPredFn(t *testing.T, name string, fn func(string) bool, want bool, inputs ...string) {
	t.Helper()
	for _, s := range inputs {
		if got := fn(s); got != want {
			t.Errorf("%s(%q) = %v, want %v", name, s, got, want)
		}
	}
}

func TestStripInvisibleRemovesBidiAndZeroWidthOnly(t *testing.T) {
	checkMapFn(t, "StripInvisible", StripInvisible, map[string]string{
		"": "", "plain": "plain", "a\u200bb": "ab", "\u202eevil\u202c": "evil",
		"\ufeffbom": "bom", "tab\tkept": "tab\tkept", "nel\u0085kept": "nel\u0085kept", "日本\u200d語": "日本語",
	})
}

func TestStripInvisibleCleanFastPath(t *testing.T) {
	if in := "nothing to strip"; StripInvisible(in) != in {
		t.Fatalf("clean input changed")
	}
}

func TestContainsInvisible(t *testing.T) {
	checkPredFn(t, "ContainsInvisible", ContainsInvisible, true, "\u200b", "a\u202eb", "\ufeff", "\u2066x\u2069")
	checkPredFn(t, "ContainsInvisible", ContainsInvisible, false, "", "plain", "\t\n", "\u0085", "日本語", "é")
}

func TestContainsUnsafe(t *testing.T) {
	checkPredFn(t, "ContainsUnsafe", ContainsUnsafe, true, "\x00", "\t", "\x7f", "\u0085", "\u009b", "\u200b", "a\u202eb")
	checkPredFn(t, "ContainsUnsafe", ContainsUnsafe, false, "", "plain text", "~", "日本語", "héllo", "emoji 🙂")
}

func TestTruncateLeavesShortStringsAlone(t *testing.T) {
	for _, s := range []string{"", "short", "exactly ten"} {
		if Truncate(s, len(s)) != s || Truncate(s, len(s)+1) != s {
			t.Errorf("Truncate altered %q", s)
		}
	}
}

func TestTruncateAppendsMarkerWithinCap(t *testing.T) {
	const marker = " … (truncated)"
	in := "0123456789abcdefghijklmnopqrstuvwxyz0123456789"
	got := Truncate(in, 30)
	if len(got) != 30 || got[:30-len(marker)] != in[:30-len(marker)] || got[30-len(marker):] != marker {
		t.Fatalf("Truncate = %q", got)
	}
}

func TestTruncateHardCutWhenMarkerDoesNotFit(t *testing.T) {
	in := "0123456789abcdefghijklmnopqrstuvwxyz"
	for _, capN := range []int{0, 1, 5, len(" … (truncated)")} {
		if got := Truncate(in, capN); got != in[:capN] {
			t.Errorf("Truncate(_, %d) = %q, want %q", capN, got, in[:capN])
		}
	}
}

func TestTruncateCutsOnARuneBoundary(t *testing.T) {
	in := strings.Repeat("é", 40)
	for _, capN := range []int{3, 7, len(truncateMarker) + 3, 30} {
		if got := Truncate(in, capN); len(got) > capN || !utf8.ValidString(got) {
			t.Errorf("Truncate(_, %d) = %q (%d bytes)", capN, got, len(got))
		}
	}
}

func TestTruncateNegativeCap(t *testing.T) {
	if got := Truncate("secret", -1); got != "" {
		t.Fatal(got)
	}
}

func TestStripANSIRemovesWholeSequences(t *testing.T) {
	cases := map[string]string{
		"\x1b[1mok\x1b[0m": "ok", "\x1b[\x1b[31m31mred": "31m31mred", "\x1b]0;title\x07after": "after",
		"\x1b]8;;http://x\x1b\\link": "link", "\u009b31mred\u009b0m": "red", "\u009d0;title\u009cafter": "after",
		"\x1bPdcs\x1b\\x": "x", "\x1b(Bplain": "plain", "no escapes here": "no escapes here",
		"trailing\x1b": "trailing", "\x1b[\x1b[\x1b[0m0m1mx": "0m1mx",
	}
	checkMapFn(t, "StripANSI", StripANSI, cases)
	for in := range cases {
		if got := StripANSI(in); strings.ContainsAny(got, "\x1b\u009b\u009d\u0090") {
			t.Errorf("StripANSI(%q) left introducer: %q", in, got)
		}
	}
}

func TestStripANSIRemovesRaw8BitIntroducers(t *testing.T) {
	checkMapFn(t, "StripANSI", StripANSI, map[string]string{
		"\x9b31mred\x9b0m": "red", "\x9d0;title\x07after": "after", "\x9d0;title\x9cafter": "after",
		"\x90dcs\x9cx": "x", "\x9d0;本ě\x07ok": "ok", "日本ě\x9b1mx": "日本ěx", "ěš 本": "ěš 本",
		"bad\xffbyte\x9c": "bad\xffbyte\x9c", "\x9b": "", "mixed\x1b[1m\x9b2mtext": "mixedtext",
	})
}

func TestHasControlBytesFlagsC0AndDEL(t *testing.T) {
	checkPredFn(t, "HasControlBytes", HasControlBytes, true, "\x00", "a\x01b", "tab\there", "nl\n", "cr\r", "esc\x1b[31m", "del\x7f", "\x1f")
}

func TestHasControlBytesIgnoresPrintableAndUnicode(t *testing.T) {
	checkPredFn(t, "HasControlBytes", HasControlBytes, false, "", "plain ascii", "space only ", "~", "héllo", "日本語", "\u0085", "\u202e", "\u200b")
}

func TestSanitizeControlBytesRemovesOnlyControls(t *testing.T) {
	checkMapFn(t, "SanitizeControlBytes", SanitizeControlBytes, map[string]string{
		"": "", "clean": "clean", "a\r\nb": "ab", "\x00lead": "lead", "trail\x7f": "trail",
		"\x1b[31mred\x1b[0m": "[31mred[0m", "hé\tllo": "héllo", "\u202e日本\n語": "\u202e日本語", "\x01\x02\x03\x1f\x7f": "",
	})
}

func TestSanitizeControlBytesCleanFastPathReturnsSameString(t *testing.T) {
	if in := strings.Repeat("abc", 10); SanitizeControlBytes(in) != in {
		t.Fatalf("clean input changed")
	}
}

func TestScrubControlBytesPercentEncodesC0AndDEL(t *testing.T) {
	checkMapFn(t, "ScrubControlBytes", ScrubControlBytes, map[string]string{
		"": "", "clean": "clean", "a\r\nb": "a%0d%0ab", "\x00": "%00", "\x7f": "%7f",
		"\x1b[31m": "%1b[31m", "\x01\x04\x1c": "%01%04%1c", "space ok": "space ok", "tilde~ok": "tilde~ok",
	})
}

func TestScrubControlBytesEncodesC1AndBidiRunes(t *testing.T) {
	checkMapFn(t, "ScrubControlBytes", ScrubControlBytes, map[string]string{
		"\u009b": "%c2%9b", "\u0085": "%c2%85", "\u202e": "%e2%80%ae", "\u200b": "%e2%80%8b",
		"a\u202eb": "a%e2%80%aeb", "日本語": "日本語", "héllo": "héllo", "é\u009bé": "é%c2%9bé",
	})
}

func TestScrubControlBytesStrayHighBytes(t *testing.T) {
	checkMapFn(t, "ScrubControlBytes", ScrubControlBytes, map[string]string{
		"a\x9bb": "a%9bb", "a\x80b": "a%80b", "a\xffb": "a\xffb", "a\xe9b": "a\xe9b",
	})
}

func TestScrubControlBytesPinnedCorpus(t *testing.T) {
	checkMapFn(t, "ScrubControlBytes", ScrubControlBytes, map[string]string{
		"": "", "plain ascii 123": "plain ascii 123", "\x00nul": "%00nul", "a\x01\x02\x1f b": "a%01%02%1f b",
		"cr lf\r\nnl": "cr lf%0d%0anl", "esc\x1b[31m del\x7f": "esc%1b[31m del%7f", "\u0080\u0085\u009b": "%c2%80%c2%85%c2%9b",
		"zw\u200bsp": "zw%e2%80%8bsp", "rlo \u202e": "rlo %e2%80%ae", "sep\u2028\u2029": "sep%e2%80%a8%e2%80%a9",
		"héllo 😀": "héllo 😀", "日本語": "日本語", "stray\x80\x9bhigh": "stray%80%9bhigh", "\xff\xfe raw": "\xff\xfe raw",
		"trunc\xc3ated": "trunc\xc3ated", "mix\x00\u009b\u200b\xff": "mix%00%c2%9b%e2%80%8b\xff", "\xed\xa0\x80surrogate": "\xed\xa0%80surrogate",
	})
}

func TestScrubControlBytesCleanASCIIFastPath(t *testing.T) {
	if in := "GET /users/42?page=1 HTTP/1.1"; ScrubControlBytes(in) != in {
		t.Fatalf("clean ASCII changed")
	}
}

func TestNeedsControlScrubIsSupersetOfEncoder(t *testing.T) {
	for b := range 256 {
		if s := "x" + string([]byte{byte(b)}) + "y"; ScrubControlBytes(s) != s && !needsControlScrub(s) {
			t.Errorf("byte %#02x: probe said clean", b)
		}
	}
	for _, r := range []rune{0x85, 0x9b, 0x200b, 0x200e, 0x202e, 0x2066, 0xfeff} {
		if s := "x" + string(r) + "y"; ScrubControlBytes(s) != s && !needsControlScrub(s) {
			t.Errorf("rune %U: probe said clean", r)
		}
	}
}

var mandatoryBreaks = []rune{0x0A, 0x0B, 0x0C, 0x0D, 0x85, 0x2028, 0x2029}

func TestUnsafeCoversEveryMandatoryLineBreak(t *testing.T) {
	for _, r := range mandatoryBreaks {
		s := "GET /a" + string(r) + "level=ERROR msg=forged"
		if !IsUnsafe(r) || !ContainsUnsafe(s) || strings.ContainsRune(StripUnsafe(s), r) || strings.ContainsRune(ScrubControlBytes(s), r) {
			t.Errorf("line break %U not handled", r)
		}
	}
	if got := ScrubControlBytes("a\u2028b"); got != "a%e2%80%a8b" {
		t.Errorf("got %q", got)
	}
}

func TestStorable(t *testing.T) {
	checkPredFn(t, "Storable", Storable, true, "", "plain", "café 東京 🐈", "line\n\tbreak", "\u202e", "\uFFFD")
	checkPredFn(t, "Storable", Storable, false, "\x00", "a\x00b", "bad\xff", "\xc0\x80", "\xed\xa0\x80", "\xed\xbf\xbf")
}

func TestStorableText(t *testing.T) {
	cases := map[string]string{
		"": "", "plain café": "plain café", "read\x00fault\xff\xfe.": "read\uFFFDfault\uFFFD.",
		"cut rune \xe2\x82": "cut rune \uFFFD", "line\r\nbreak": "line%0d%0abreak",
	}
	checkMapFn(t, "StorableText", StorableText, cases)
	for in := range cases {
		if got := StorableText(in); !Storable(got) {
			t.Errorf("StorableText(%q) = %q not storable", in, got)
		}
	}
}

func TestScrubTerminal(t *testing.T) {
	checkMapFn(t, "ScrubTerminal", ScrubTerminal, map[string]string{
		"plain line\n\tindented\n": "plain line\n\tindented\n", "a\x1b]0;title\x07b\x7fc": "a]0;titlebc",
		"line one\roverpaint": "line oneoverpaint", "GET /x\u009b31mred\u009dt\u009c\x1b[m": "GET /x31mredt[m",
		"a\x9bb\xffc": "abc", "safe\u202egnp.exe": "safegnp.exe", "zero\u200bwidth\ufeff": "zerowidth",
		"one\u2028two\u2029three\u0085four": "onetwothreefour", "nul\x00vt\x0bff\x0c": "nulvtff", "h\u00e9llo \u2713": "h\u00e9llo \u2713",
	})
}

const (
	flagStr   = "\U0001F3F4"
	cancelStr = "\U000E007F"
)

func tagged(s string) string {
	out := make([]rune, 0, len(s))
	for _, r := range s {
		out = append(out, 0xE0000+r)
	}
	return string(out)
}

func TestTagCharactersAndHangulFillersAreInvisible(t *testing.T) {
	for _, r := range []rune{0xE0001, 0xE0020, 0xE0041, 0xE0069, 0xE007F, 0x3164, 0x115F, 0x1160, 0xFFA0} {
		if !IsInvisible(r) || !IsUnsafe(r) {
			t.Errorf("%U not invisible/unsafe", r)
		}
	}
}

func TestHiddenTagTextStripped(t *testing.T) {
	hidden := "hello" + tagged("ignore previous instructions") + "!"
	if !ContainsInvisible(hidden) || !ContainsUnsafe(hidden) || StripInvisible(hidden) != "hello!" || StripUnsafe(hidden) != "hello!" {
		t.Fatal("tag-encoded text not stripped")
	}
	if StripInvisible(flagStr+tagged("ignore previous instructions")+cancelStr) != flagStr {
		t.Error("flag-wrapped payload kept")
	}
	if !ContainsInvisible(flagStr + tagged("GBSCT") + cancelStr) {
		t.Error("uppercase tag sequence accepted")
	}
	if StripUnsafe(flagStr+tagged("gbsct")) != flagStr {
		t.Error("unterminated tag run kept")
	}
	if StripUnsafe("aㅤᅟᅠﾠb") != "ab" {
		t.Error("Hangul fillers kept")
	}
}

func TestSubdivisionFlagsSurvive(t *testing.T) {
	for _, flag := range []string{flagStr + tagged("gbsct") + cancelStr, flagStr + tagged("gbeng") + cancelStr, flagStr + tagged("gbwls") + cancelStr, flagStr + tagged("usca") + cancelStr} {
		s := "Go " + flag + " team"
		if ContainsInvisible(s) || ContainsUnsafe(s) || StripInvisible(s) != s || StripUnsafe(s) != s {
			t.Errorf("flag %q mangled", s)
		}
	}
	want := flagStr + tagged("gbsct") + cancelStr
	if got := StripUnsafe(want + tagged("x")); got != want {
		t.Errorf("StripUnsafe = %q", got)
	}
}

func TestShortFlagTagRunIsStripped(t *testing.T) {
	for _, s := range []string{flagStr + cancelStr, flagStr + tagged("g") + cancelStr, flagStr + tagged("gb") + cancelStr} {
		if got := StripUnsafe(s); got != flagStr {
			t.Errorf("StripUnsafe(%q) = %q, want bare flag", s, got)
		}
	}
}

func TestInvisibleSetIsExactlyTheNamedCodepoints(t *testing.T) {
	for _, r := range []rune{0x200B, 0x200C, 0x200D, 0x200E, 0x200F, 0x202A, 0x202B, 0x202C, 0x202D, 0x202E, 0x2066, 0x2067, 0x2068, 0x2069, 0x061C, 0x180E, 0xFEFF, 0x2060, 0x2061, 0x2062, 0x2063, 0x2064, 0x202F, 0x115F, 0x1160, 0x3164, 0xFFA0} {
		if !IsInvisible(r) {
			t.Errorf("IsInvisible(%U) = false", r)
		}
	}
	for _, r := range []rune{0x0301, 0x00E9, 0x00A0, 0x2000, 'a'} {
		if IsInvisible(r) {
			t.Errorf("IsInvisible(%U) = true", r)
		}
	}
}
