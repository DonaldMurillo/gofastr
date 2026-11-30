package yaml

import (
	"strings"
	"testing"
)

func TestYAMLKeyRejectReason_EachVectorIndependently(t *testing.T) {
	for _, tc := range []struct{ name, key, wantSubstr string }{
		{"empty", "", "empty key"},
		{"newline only", "a\nb", "control or invisible"},
		{"carriage return only", "a\rb", "control or invisible"},
		{"flow indicator only", "a[b", "flow indicators"},
		{"tab only", "a\tb", "control or invisible"},
		{"leading space only", " a", "edge whitespace"},
		{"trailing space only", "a ", "edge whitespace"},
		{"DEL only", "a\x7fb", "control or invisible"},
		{"bidi override only", "a\u202eb", "control or invisible"},
		{"zero width only", "a\u200bb", "control or invisible"},
		{"invalid UTF-8 only", "a\xffb", "control or invisible"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := KeyRejectReason(tc.key); !strings.Contains(got, tc.wantSubstr) {
				t.Errorf("KeyRejectReason(%q) = %q, want it to mention %q", tc.key, got, tc.wantSubstr)
			}
		})
	}
}

// Keys that must keep working. Over-rejection breaks real packs, which is
// worse than the bug this guard closes.
func TestYAMLKeyRejectReason_AcceptsRealKeys(t *testing.T) {
	for _, key := range []string{
		"name", "created_at", "data-label", "primary-fg", "text-muted",
		"icon", "-a", "a-b", "a.b", "a b", "Title", "id",
	} {
		if reason := KeyRejectReason(key); reason != "" {
			t.Errorf("KeyRejectReason(%q) = %q; this is a legitimate key shape", key, reason)
		}
	}
}

func TestFormatKeyRoundTrips(t *testing.T) {
	for _, key := range []string{"plain", "café: #1", "`back\\slash'\"key", "- key", "&key", "*key", "!key"} {
		text := FormatKey(key) + ": value"
		doc, err := Parse(text)
		if err != nil {
			t.Errorf("FormatKey(%q): Parse(%q): %v", key, text, err)
			continue
		}
		if got := doc.Map[key]; got == nil || got.Value != "value" || len(doc.Map) != 1 {
			t.Errorf("FormatKey(%q): %q did not preserve the mapping", key, text)
		}
	}
}
