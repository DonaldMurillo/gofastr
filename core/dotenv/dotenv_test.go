package dotenv_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/dotenv"
)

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

func mustParse(t *testing.T, in string) map[string]string {
	t.Helper()
	got, err := dotenv.Parse(strings.NewReader(in))
	mustOK(t, err)
	return got
}

func writeTempFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
	return p
}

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

	if _, err = dotenv.ParseLiteralValue(`"fixture`); err == nil || err.Error() != "unterminated double-quoted value" {
		t.Errorf("ParseLiteralValue error = %v, want unterminated double-quoted value", err)
	}
}

func TestParse_BasicKV(t *testing.T) {
	got := mustParse(t, "FOO=bar\nBAZ=qux\n")
	mustEq(t, got["FOO"], "bar")
	mustEq(t, got["BAZ"], "qux")
}

func TestParse_BlankLinesAndComments(t *testing.T) {
	got := mustParse(t, "\n# leading comment\nFOO=bar\n\n# another\nBAZ=qux # not stripped — inline-comment handling is shell-specific, skip\n")
	mustEq(t, got["FOO"], "bar")
	mustEq(t, got["BAZ"], "qux # not stripped — inline-comment handling is shell-specific, skip")
	if _, present := got["#"]; present {
		t.Fatalf("comment line leaked as key")
	}
}

func TestParse_DoubleQuotedWithEscapes(t *testing.T) {
	mustEq(t, mustParse(t, `MSG="hello\nworld\t\"q\"\\back"`)["MSG"], "hello\nworld\t\"q\"\\back")
}

func TestParse_SingleQuotedIsLiteral(t *testing.T) {
	mustEq(t, mustParse(t, `MSG='hello\nworld'`)["MSG"], `hello\nworld`)
}

func TestParse_ExportPrefix(t *testing.T) {
	got := mustParse(t, "export FOO=bar\n  export BAZ=qux")
	mustEq(t, got["FOO"], "bar")
	mustEq(t, got["BAZ"], "qux")
}

func TestParse_ExportAsKey(t *testing.T) {
	for _, line := range []string{"export=blue", "export = blue", "export\t= blue", "export export = blue"} {
		got := mustParse(t, line+"\n"+`COPY="${export}"`)
		mustEq(t, got["export"], "blue")
		mustEq(t, got["COPY"], "blue")
	}
}

func TestParse_LeadingTrailingWhitespace(t *testing.T) {
	mustEq(t, mustParse(t, "  FOO  =  bar  \n")["FOO"], "bar")
}

func TestParse_EmptyValue(t *testing.T) {
	got := mustParse(t, "FOO=")
	v, ok := got["FOO"]
	if !ok {
		t.Fatalf("FOO missing")
	}
	mustEq(t, v, "")
}

func TestParse_RejectsMalformed(t *testing.T) {
	for _, in := range []string{"NO_EQUALS", "=novalue", "123ABC=startswithdigit", `UNTERMINATED="oops`, `UNTERMINATED2='oops`} {
		t.Run(in, func(t *testing.T) {
			if _, err := dotenv.Parse(strings.NewReader(in)); err == nil {
				t.Fatalf("expected parse error for %q", in)
			}
		})
	}
}

func TestParse_DuplicateKeyLastWins(t *testing.T) {
	mustEq(t, mustParse(t, "FOO=one\nFOO=two\n")["FOO"], "two")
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

func TestExpand_BasicSubstitution(t *testing.T) {
	mustEq(t, dotenv.Expand("hello ${NAME}", map[string]string{"NAME": "world"}, nil), "hello world")
}

func TestExpand_BareDollarVarNotExpanded(t *testing.T) {
	mustEq(t, dotenv.Expand("$NAME and ${NAME}", map[string]string{"NAME": "world"}, nil), "$NAME and world")
}

func TestExpand_UndefinedIsEmpty(t *testing.T) {
	mustEq(t, dotenv.Expand("x=${MISSING}y", nil, nil), "x=y")
}

func envX(k string) (string, bool) { return "from-env", k == "X" }

func TestExpand_PrefersLocalOverEnv(t *testing.T) {
	mustEq(t, dotenv.Expand("${X}", map[string]string{"X": "from-local"}, envX), "from-local")
}

func TestExpand_FallsBackToEnv(t *testing.T) {
	mustEq(t, dotenv.Expand("${X}", nil, envX), "from-env")
}

func TestExpand_StoredValueNotReexpanded(t *testing.T) {
	local := map[string]string{"BIN": "/usr/bin", "PATH": "${BIN}:/local", "A": "${A}"}
	mustEq(t, dotenv.Expand("${PATH}", local, nil), "${BIN}:/local")
	mustEq(t, dotenv.Expand("[${A}]", local, nil), "[${A}]")
}

func TestExpand_MalformedUnclosedLeftVerbatim(t *testing.T) {
	mustEq(t, dotenv.Expand("prefix ${OOPS", map[string]string{"OOPS": "ignored"}, nil), "prefix ${OOPS")
}

func TestExpand_EmptyBraceLeftVerbatim(t *testing.T) {
	mustEq(t, dotenv.Expand("a${}b", nil, nil), "a${}b")
}

func TestParse_DoubleQuotedExpandsLocal(t *testing.T) {
	mustEq(t, mustParse(t, "BASE=hello\nGREET=\"${BASE} world\"\n")["GREET"], "hello world")
}

func TestParse_SingleQuotedDoesNotExpand(t *testing.T) {
	mustEq(t, mustParse(t, "BASE=hello\nGREET='${BASE} world'\n")["GREET"], "${BASE} world")
}

func TestParse_EscapedDollarLiteral(t *testing.T) {
	mustEq(t, mustParse(t, "BASE=hello\nGREET=\"\\${BASE} stays literal\"\n")["GREET"], "${BASE} stays literal")
}

func TestParse_RefKeepsStoredValue(t *testing.T) {
	got := mustParse(t, "BASE=hello\nPW='a${BASE}c'\nDSN=\"postgres://u:${PW}@h/db\"\nGREET=\"\\${BASE}\"\nMSG=\"${GREET}!\"\n")
	mustEq(t, got["DSN"], "postgres://u:a${BASE}c@h/db")
	mustEq(t, got["MSG"], "${BASE}!")
}

func TestParse_BackslashThenRefExpands(t *testing.T) {
	mustEq(t, mustParse(t, "DIR=tools\nP=\"C:\\\\${DIR}\"\n")["P"], `C:\tools`)
}

func TestExpand_EnvValueVerbatim(t *testing.T) {
	env := func(k string) (string, bool) { return "$y${z}", k == "X" }
	mustEq(t, dotenv.Expand("[${X}]", map[string]string{"z": "boom"}, env), "[$y${z}]")
}

func TestParse_DoubleQuotedEscapes(t *testing.T) {
	for in, want := range map[string]string{
		`V="a\tb"`: "a\tb", `V="a\rb"`: "a\rb", `V="a\nb"`: "a\nb",
		`V="a\\b"`: `a\b`, `V="say \"hi\""`: `say "hi"`, `V="a\qb"`: `a\qb`, `V="${open \t"`: "${open \t",
	} {
		mustEq(t, mustParse(t, in+"\n")["V"], want)
	}
}

func TestParse_TrailingBackslashRefused(t *testing.T) {
	if _, err := dotenv.Parse(strings.NewReader(`V="a\"` + "\n")); err == nil {
		t.Fatal(`V="a\" parsed; want an error`)
	}
}

func TestParse_ExportTabPrefix(t *testing.T) {
	mustEq(t, mustParse(t, "export\tV=1\n")["V"], "1")
}

func TestApply_ExistingEnvWins(t *testing.T) {
	const k = "DOTENV_TEST_EXISTING"
	t.Setenv(k, "from-env")
	loaded, skipped := dotenv.Apply(map[string]string{k: "from-file"})
	if len(loaded) != 0 || len(skipped) != 1 || skipped[0] != k || os.Getenv(k) != "from-env" {
		t.Errorf("loaded=%v skipped=%v env=%q", loaded, skipped, os.Getenv(k))
	}
}

func TestApply_SetsMissing(t *testing.T) {
	const k = "DOTENV_TEST_NEW"
	os.Unsetenv(k)
	t.Cleanup(func() { os.Unsetenv(k) })
	loaded, skipped := dotenv.Apply(map[string]string{k: "from-file"})
	if len(loaded) != 1 || loaded[0] != k || len(skipped) != 0 || os.Getenv(k) != "from-file" {
		t.Errorf("loaded=%v skipped=%v env=%q", loaded, skipped, os.Getenv(k))
	}
}

func TestApply_Idempotent(t *testing.T) {
	const k = "DOTENV_TEST_IDEM"
	os.Unsetenv(k)
	t.Cleanup(func() { os.Unsetenv(k) })
	_, _ = dotenv.Apply(map[string]string{k: "v1"})
	loaded, skipped := dotenv.Apply(map[string]string{k: "v2"})
	if len(loaded) != 0 || len(skipped) != 1 || os.Getenv(k) != "v1" {
		t.Errorf("second call loaded=%v skipped=%v env=%q", loaded, skipped, os.Getenv(k))
	}
}

func TestLoad_FileMissingIsNonError(t *testing.T) {
	got, err := dotenv.Load(filepath.Join(t.TempDir(), "nope.env"))
	if err != nil || len(got) != 0 {
		t.Fatalf("missing file: got=%v err=%v", got, err)
	}
}

func TestLoad_EarlierFileWins(t *testing.T) {
	dir := t.TempDir()
	got, err := dotenv.Load(
		writeTempFile(t, dir, ".env.local", "K=local\nUNIQUE=l\n"),
		writeTempFile(t, dir, ".env", "K=base\nFROMBASE=b\n"),
	)
	mustOK(t, err)
	if got["K"] != "local" || got["UNIQUE"] != "l" || got["FROMBASE"] != "b" {
		t.Errorf("got = %v", got)
	}
}

func TestLoadAndApply_AppliesAcrossFiles(t *testing.T) {
	dir := t.TempDir()
	a := writeTempFile(t, dir, "a.env", "DOTENV_TEST_LAA_A=alpha\n")
	b := writeTempFile(t, dir, "b.env", "DOTENV_TEST_LAA_B=beta\n")
	t.Cleanup(func() { os.Unsetenv("DOTENV_TEST_LAA_A"); os.Unsetenv("DOTENV_TEST_LAA_B") })
	mustOK(t, dotenv.LoadAndApply(a, b))
	mustEq(t, os.Getenv("DOTENV_TEST_LAA_A"), "alpha")
	mustEq(t, os.Getenv("DOTENV_TEST_LAA_B"), "beta")
}

func TestLoad_MalformedFileReturnsError(t *testing.T) {
	if _, err := dotenv.Load(writeTempFile(t, t.TempDir(), ".env", "NO_EQUALS_HERE\n")); err == nil {
		t.Fatalf("expected parse error for malformed file")
	}
}
