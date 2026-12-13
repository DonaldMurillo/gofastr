package dotenv_test

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/dotenv"
)

func TestSplitAssignment(t *testing.T) {
	for _, line := range []string{"KEY = a=b", "export KEY = a=b", "export\tKEY = a=b"} {
		key, value, ok := dotenv.SplitAssignment(line)
		if !ok || key != "KEY" || value != "a=b" {
			t.Errorf("SplitAssignment(%q) = (%q, %q, %t), want (KEY, a=b, true)", line, key, value, ok)
		}
	}
	if _, _, ok := dotenv.SplitAssignment("export KEY"); ok {
		t.Error("SplitAssignment accepted a line without '='")
	}
}

func TestParseLiteralValue(t *testing.T) {
	t.Setenv("DOTENV_LITERAL_TEST", "environment value")
	got, err := dotenv.ParseLiteralValue(`"\n${DOTENV_LITERAL_TEST}"`)
	mustOK(t, err)
	mustEq(t, got, "\n${DOTENV_LITERAL_TEST}")

	got, err = dotenv.ParseLiteralValue(`'\n${DOTENV_LITERAL_TEST}'`)
	mustOK(t, err)
	mustEq(t, got, `\n${DOTENV_LITERAL_TEST}`)

	_, err = dotenv.ParseLiteralValue(`"fixture`)
	if err == nil || err.Error() != "unterminated double-quoted value" {
		t.Errorf("ParseLiteralValue error = %v, want unterminated double-quoted value", err)
	}
}

func TestParse_BasicKV(t *testing.T) {
	got, err := dotenv.Parse(strings.NewReader("FOO=bar\nBAZ=qux\n"))
	mustOK(t, err)
	mustEq(t, got["FOO"], "bar")
	mustEq(t, got["BAZ"], "qux")
}

func TestParse_BlankLinesAndComments(t *testing.T) {
	in := `
# leading comment
FOO=bar

# another
BAZ=qux # not stripped — inline-comment handling is shell-specific, skip
`
	got, err := dotenv.Parse(strings.NewReader(in))
	mustOK(t, err)
	mustEq(t, got["FOO"], "bar")
	// Inline # after value is part of the value when unquoted. Real
	// dotenv loaders disagree on this; we pick "no inline-comment
	// surgery" to keep the parser predictable.
	mustEq(t, got["BAZ"], "qux # not stripped — inline-comment handling is shell-specific, skip")
	if _, present := got["#"]; present {
		t.Fatalf("comment line leaked as key")
	}
}

func TestParse_DoubleQuotedWithEscapes(t *testing.T) {
	in := `MSG="hello\nworld\t\"q\"\\back"`
	got, err := dotenv.Parse(strings.NewReader(in))
	mustOK(t, err)
	mustEq(t, got["MSG"], "hello\nworld\t\"q\"\\back")
}

func TestParse_SingleQuotedIsLiteral(t *testing.T) {
	// Per shell convention, single-quoted values do NOT interpret
	// escapes. Backslashes pass through verbatim.
	in := `MSG='hello\nworld'`
	got, err := dotenv.Parse(strings.NewReader(in))
	mustOK(t, err)
	mustEq(t, got["MSG"], `hello\nworld`)
}

func TestParse_ExportPrefix(t *testing.T) {
	in := "export FOO=bar\n  export BAZ=qux"
	got, err := dotenv.Parse(strings.NewReader(in))
	mustOK(t, err)
	mustEq(t, got["FOO"], "bar")
	mustEq(t, got["BAZ"], "qux")
}

func TestParse_ExportAsKey(t *testing.T) {
	for _, line := range []string{"export=blue", "export = blue", "export\t= blue", "export export = blue"} {
		got, err := dotenv.Parse(strings.NewReader(line + "\n" + `COPY="${export}"`))
		mustOK(t, err)
		mustEq(t, got["export"], "blue")
		mustEq(t, got["COPY"], "blue")
	}
}

func TestParse_LeadingTrailingWhitespace(t *testing.T) {
	in := "  FOO  =  bar  \n"
	got, err := dotenv.Parse(strings.NewReader(in))
	mustOK(t, err)
	// Key whitespace stripped; value whitespace OUTSIDE quotes stripped.
	mustEq(t, got["FOO"], "bar")
}

func TestParse_EmptyValue(t *testing.T) {
	got, err := dotenv.Parse(strings.NewReader("FOO="))
	mustOK(t, err)
	v, ok := got["FOO"]
	if !ok {
		t.Fatalf("FOO missing")
	}
	mustEq(t, v, "")
}

func TestParse_RejectsMalformed(t *testing.T) {
	cases := []string{
		"NO_EQUALS",
		"=novalue",               // empty key
		"123ABC=startswithdigit", // illegal key
		`UNTERMINATED="oops`,     // unclosed double-quote
		`UNTERMINATED2='oops`,    // unclosed single-quote
	}
	for _, in := range cases {
		t.Run(in, func(t *testing.T) {
			if _, err := dotenv.Parse(strings.NewReader(in)); err == nil {
				t.Fatalf("expected parse error for %q", in)
			}
		})
	}
}

func TestParse_DuplicateKeyLastWins(t *testing.T) {
	got, err := dotenv.Parse(strings.NewReader("FOO=one\nFOO=two\n"))
	mustOK(t, err)
	mustEq(t, got["FOO"], "two")
}

func TestSplitLine(t *testing.T) {
	key, val, ok, err := dotenv.SplitLine("  export FOO = bar  ")
	mustOK(t, err)
	if !ok || key != "FOO" || val != "bar" {
		t.Fatalf("got (%q, %q, %v), want (FOO, bar, true)", key, val, ok)
	}
	key, val, ok, err = dotenv.SplitLine("export\tTAB_KEY=baz")
	mustOK(t, err)
	if !ok || key != "TAB_KEY" || val != "baz" {
		t.Fatalf("tab export got (%q, %q, %v)", key, val, ok)
	}
	for _, blank := range []string{"", "   \t\r\n", "  # comment"} {
		if _, _, ok, err := dotenv.SplitLine(blank); err != nil || ok {
			t.Fatalf("blank/comment %q: got ok=%v err=%v", blank, ok, err)
		}
	}
	if _, _, _, err := dotenv.SplitLine("NO_EQUALS"); err == nil {
		t.Fatal("expected error for missing '='")
	}
	if _, _, _, err := dotenv.SplitLine("FOO=a\x00b"); err == nil {
		t.Fatal("expected error for NUL byte")
	}
}

func mustOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
}

func mustEq(t *testing.T, got, want string) {
	t.Helper()
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
