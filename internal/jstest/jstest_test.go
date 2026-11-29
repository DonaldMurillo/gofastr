package jstest

import (
	"slices"
	"strings"
	"testing"
)

const sample = `/* header: never fetch("https://evil.example") */
 * still the header
// checkOrigin(origin) is required
const ok = checkOrigin(origin); // trailing note
fetch("https://cdn.example/x.js");
`

func TestNonCommentJSDropsProse(t *testing.T) {
	got := NonCommentJS(sample)
	if strings.Contains(got, "header") || strings.Contains(got, "required") || strings.Contains(got, "trailing note") {
		t.Fatalf("comment prose survived:\n%s", got)
	}
	if !strings.Contains(got, "const ok = checkOrigin(origin);") {
		t.Fatalf("code was dropped:\n%s", got)
	}
}

// A URL's own "//" is not a comment start: the fetch line is reported, the header is not.
func TestExternalURLCodeLinesKeepsTheScheme(t *testing.T) {
	got := ExternalURLCodeLines(sample)
	want := []string{`fetch("https://cdn.example/x.js");`}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}
