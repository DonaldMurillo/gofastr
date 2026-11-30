package jstest

import (
	"slices"
	"strings"
	"testing"
)

const sample = "/* header: never fetch(\"https://evil.example\") */\n" +
	" * still the header\n" +
	"// checkOrigin(origin) is required\n" +
	"const ok = checkOrigin(origin); // trailing note\n" +
	"fetch(\"https://cdn.example/x.js\");\n" +
	"x(); // see https://evil.example\n" +
	"img.src = \"http://plain.example/p.png\";\n"

func TestNonCommentJSDropsProse(t *testing.T) {
	got := NonCommentJS(sample)
	if strings.Contains(got, "header") || strings.Contains(got, "required") || strings.Contains(got, "trailing note") {
		t.Fatalf("comment prose survived:\n%s", got)
	}
	if !strings.Contains(got, "const ok = checkOrigin(origin);") {
		t.Fatalf("code was dropped:\n%s", got)
	}
}

func TestExternalURLCodeLinesKeepsTheScheme(t *testing.T) {
	got := ExternalURLCodeLines(sample)
	want := []string{`fetch("https://cdn.example/x.js");`, `x(); // see https://evil.example`, `img.src = "http://plain.example/p.png";`}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}
