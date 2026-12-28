package slash

import (
	"errors"
	"reflect"
	"testing"
)

func mustParse(t *testing.T, in string) Cmd {
	t.Helper()
	c, err := Parse(in)
	if err != nil {
		t.Fatalf("Parse(%q): %v", in, err)
	}
	return c
}

func assertArgs(t *testing.T, in string, want ...string) {
	t.Helper()
	if got := mustParse(t, in).Args; !reflect.DeepEqual(got, want) {
		t.Errorf("Parse(%q).Args = %q, want %q", in, got, want)
	}
}

func TestParseBuiltin(t *testing.T) {
	if c := mustParse(t, "/help"); !c.IsBuiltin || c.Name != "help" || c.Namespace != "" {
		t.Errorf("c = %+v", c)
	}
}

func TestParseNamespaced(t *testing.T) {
	c := mustParse(t, "/skills:gofastr-ui some arg")
	if c.IsBuiltin || c.Namespace != "skills" || c.Name != "gofastr-ui" || !reflect.DeepEqual(c.Args, []string{"some", "arg"}) {
		t.Errorf("c = %+v", c)
	}
}

func TestParseQuotedArgs(t *testing.T) {
	assertArgs(t, `/sessions:branch "session id with spaces" --at 5`, "session id with spaces", "--at", "5")
}

func TestParseEscapesInsideQuotes(t *testing.T) {
	assertArgs(t, `/x:y "say \"hi\""`, `say "hi"`)
}

func TestParseEscapeSequences(t *testing.T) {
	assertArgs(t, `/x "a\nb\tc\\d\"e" \q`, "a\nb\tc\\d\"e", "q")
}

func TestParseRejectsNonSlash(t *testing.T) {
	if _, err := Parse("help"); !errors.Is(err, ErrNotSlashCommand) {
		t.Fatalf("err = %v", err)
	}
}

func TestParseRejectsEmpty(t *testing.T) {
	if _, err := Parse("/"); err == nil {
		t.Fatal("expected error for bare /")
	}
}

func TestParseRejectsEmptyName(t *testing.T) {
	if _, err := Parse("/skills:"); err == nil {
		t.Fatal("expected error for trailing colon")
	}
}

func TestAllBuiltinsHaveNames(t *testing.T) {
	for _, b := range AllBuiltins() {
		if b.Name == "" {
			t.Error("builtin with empty name")
		}
	}
}
