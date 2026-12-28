package dotenv

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func bombEnv(k int) string {
	lines := make([]string, 0, k+1)
	lines = append(lines, "A=a")
	for i := 1; i <= k; i++ {
		ref := "${" + string(rune('A'+i-1)) + "}"
		lines = append(lines, string(rune('A'+i))+`="`+strings.Repeat(ref, 3)+`"`)
	}
	return strings.Join(lines, "\n")
}

func writeEnvFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestParseErrorDoesNotEchoValue(t *testing.T) {
	for _, tc := range []struct{ name, in string }{
		{"missing equals leaks the secret", "API_TOKEN sk-live-QQ77zzWWvvUU11223344\n"},
		{"space instead of equals", "PASSWORD hunter2 with spaces\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(strings.NewReader(tc.in))
			if err == nil {
				t.Fatalf("expected a parse error for %q", tc.in)
			}
			if strings.Contains(err.Error(), "sk-live-QQ77") || strings.Contains(err.Error(), "hunter2") {
				t.Errorf("SECURITY: [dotenv] parse error echoes file content: %v", err)
			}
		})
	}
}

func TestParseErrorNamesShapeNotContent(t *testing.T) {
	if _, err := Parse(strings.NewReader("BAD-KEY=\"some long secret value\"")); err == nil || strings.Contains(err.Error(), "some long secret value") {
		t.Errorf("invalid-key error: %v", err)
	}
	if _, err := Parse(strings.NewReader("MSG=\"never closed\n")); err == nil || strings.Contains(err.Error(), "never closed") {
		t.Errorf("unterminated-quote error: %v", err)
	}
}

func TestParseExpansionOutputBounded(t *testing.T) {
	in := bombEnv(12)
	out, err := Parse(strings.NewReader(in))
	if err != nil {
		return
	}
	total := 0
	for _, v := range out {
		total += len(v)
	}
	if total > 10*len(in) {
		t.Errorf("SECURITY: [dotenv] expanded %d bytes to %d bytes without error", len(in), total)
	}
}

func TestParseLinearChainStillExpands(t *testing.T) {
	out, err := Parse(strings.NewReader("A=hello\nB=\"${A} world\"\nC=\"${B}!\"\n"))
	if err != nil || out["C"] != "hello world!" {
		t.Fatalf("out=%v err=%v", out, err)
	}
}

func TestExpandEnvRecursionBounded(t *testing.T) {
	env := func(k string) (string, bool) {
		m := map[string]string{"SELF": "${SELF}", "A": "${B}", "B": "${A}", "LOOP": "${LOCAL_LOOP}"}
		v, ok := m[k]
		return v, ok
	}
	if got := Expand("${SELF}", nil, env); got != "${SELF}" {
		t.Errorf("env self-reference = %q", got)
	}
	if got := Expand("${A}", nil, env); got != "${B}" {
		t.Errorf("env mutual cycle = %q", got)
	}
	if got := Expand("${LOCAL_LOOP}", map[string]string{"LOCAL_LOOP": "${LOOP}"}, env); got != "${LOOP}" {
		t.Errorf("local<->env cycle = %q", got)
	}
	chain := map[string]string{}
	for i := range 40 {
		chain[fmt.Sprintf("V%d", i)] = fmt.Sprintf("${V%d}", i+1)
	}
	if got := Expand("${V0}", chain, nil); got != "${V1}" {
		t.Errorf("SECURITY: [dotenv] chain expanded past one link: %q", got)
	}
}

func TestParseBudgetErrorEchoesNoValues(t *testing.T) {
	_, err := Parse(strings.NewReader(bombEnv(14)))
	if err == nil {
		t.Fatal("expansion budget failed to trip on a 14-line bomb")
	}
	if msg := err.Error(); strings.Contains(msg, "aaaaaa") || !strings.Contains(msg, "expansion") {
		t.Errorf("unexpected budget error: %s", msg)
	}
}

func TestParseBudgetStopsWhileBuilding(t *testing.T) {
	in := "A=" + strings.Repeat("a", 8<<10) + "\nB=\"" + strings.Repeat("${A}", 16384) + "\"\n"
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	_, err := Parse(strings.NewReader(in))
	runtime.ReadMemStats(&after)
	if err == nil || !strings.Contains(err.Error(), "expansion") {
		t.Fatalf("one-line ${A} flood parsed without a budget error: %v", err)
	}
	if got, limit := after.TotalAlloc-before.TotalAlloc, uint64(16<<20); got > limit {
		t.Errorf("SECURITY: [dotenv] allocated %d bytes (limit %d)", got, limit)
	}
}

func TestKeysFollowASCIIGrammar(t *testing.T) {
	for _, key := range []string{"é", "A١", "字"} {
		if _, err := Parse(strings.NewReader(key + "=value")); err == nil {
			t.Errorf("accepted non-ASCII key %q", key)
		}
	}
}

func TestInteriorQuotesStayInValue(t *testing.T) {
	for input, want := range map[string]string{`KEY='it''s'`: `it''s`, `KEY='one'two'`: `one'two`, `KEY="one"two"`: `one"two`} {
		if got, err := Parse(strings.NewReader(input)); err != nil || got["KEY"] != want {
			t.Errorf("%s: KEY=%q err=%v want=%q", input, got["KEY"], err, want)
		}
	}
}

func TestParserRejectsNULValues(t *testing.T) {
	_, err := Parse(strings.NewReader("# comment\nKEY=private-prefix\x00private-suffix"))
	if err == nil {
		t.Fatal("NUL value accepted")
	}
	if got := err.Error(); !strings.Contains(got, "line 2") || !strings.Contains(got, "NUL") || strings.Contains(got, "private-") {
		t.Errorf("expected line and reason without the value, got %q", got)
	}
}

func TestInvalidKeyErrorsDoNotEchoSecrets(t *testing.T) {
	if _, err := Parse(strings.NewReader("PASSWORD hunter2 = typo")); err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("invalid key error: %v", err)
	}
}

func TestParseIgnoresLeadingUTF8BOM(t *testing.T) {
	if got, err := Parse(strings.NewReader("\ufeffKEY=value\n")); err != nil || got["KEY"] != "value" {
		t.Fatalf("Parse = %v, %v", got, err)
	}
}

func TestParseStripsLeadingBOM(t *testing.T) {
	if got, err := Parse(strings.NewReader("\ufeffFOO=bar\nBAZ=qux\n")); err != nil || got["FOO"] != "bar" || got["BAZ"] != "qux" {
		t.Fatalf("got=%q err=%v", got, err)
	}
}

func TestLoad_ExpandFallsBackToEnviron(t *testing.T) {
	t.Setenv("GOFASTR_DOTENV_TEST_HOME", "/home/op")
	p := writeEnvFile(t, t.TempDir(), ".env", `PATH_TPL="${GOFASTR_DOTENV_TEST_HOME}/bin"`+"\n")
	if got, err := Load(p); err != nil || got["PATH_TPL"] != "/home/op/bin" {
		t.Fatalf("PATH_TPL=%q err=%v", got["PATH_TPL"], err)
	}
}

func TestLoad_ExpandReadsEarlierFileValue(t *testing.T) {
	dir := t.TempDir()
	local := writeEnvFile(t, dir, ".env.local", "DB_HOST=db.internal\n")
	base := writeEnvFile(t, dir, ".env", "DB_HOST=localhost\nDATABASE_URL=\"postgres://${DB_HOST}/app\"\n")
	got, err := Load(local, base)
	if err != nil || got["DB_HOST"] != "db.internal" || got["DATABASE_URL"] != "postgres://db.internal/app" {
		t.Fatalf("got=%v err=%v", got, err)
	}
}

func TestLoad_EnvironBeatsFileKeys(t *testing.T) {
	t.Setenv("GOFASTR_DOTENV_TEST_X", "from-env")
	p := writeEnvFile(t, t.TempDir(), ".env", "GOFASTR_DOTENV_TEST_X=from-file\nY=\"${GOFASTR_DOTENV_TEST_X}\"\n")
	if got, err := Load(p); err != nil || got["Y"] != "from-env" {
		t.Fatalf("Y=%q err=%v", got["Y"], err)
	}
}

func TestLoad_EnvironBeatsEarlierFile(t *testing.T) {
	t.Setenv("GOFASTR_DOTENV_TEST_DBHOST", "prod")
	dir := t.TempDir()
	local := writeEnvFile(t, dir, ".env.local", "GOFASTR_DOTENV_TEST_DBHOST=db.internal\n")
	base := writeEnvFile(t, dir, ".env", "URL=\"postgres://${GOFASTR_DOTENV_TEST_DBHOST}/app\"\n")
	if got, err := Load(local, base); err != nil || got["URL"] != "postgres://prod/app" {
		t.Fatalf("URL=%q err=%v", got["URL"], err)
	}
}

func TestParse_ReadsNoEnvironment(t *testing.T) {
	t.Setenv("GOFASTR_DOTENV_TEST_ENV", "leaked")
	if got, err := Parse(strings.NewReader(`A="${GOFASTR_DOTENV_TEST_ENV}"`)); err != nil || got["A"] != "" {
		t.Fatalf("A=%q err=%v", got["A"], err)
	}
}

func TestLoad_EnvValueCountsAsBudgetInput(t *testing.T) {
	t.Setenv("GOFASTR_DOTENV_TEST_BIG", strings.Repeat("p", 4096))
	dir := t.TempDir()
	if got, err := Load(writeEnvFile(t, dir, "once", `P="${GOFASTR_DOTENV_TEST_BIG}"`+"\n")); err != nil || len(got["P"]) != 4096 {
		t.Fatalf("once: len=%d err=%v", len(got["P"]), err)
	}
	many := writeEnvFile(t, dir, "many", `P="`+strings.Repeat("${GOFASTR_DOTENV_TEST_BIG}", 64)+`"`+"\n")
	if _, err := Load(many); err == nil || !strings.Contains(err.Error(), "expansion exceeded") {
		t.Fatalf("many: err = %v", err)
	}
}

func TestLoad_EnvCreditCarriesToLaterLines(t *testing.T) {
	t.Setenv("GOFASTR_DOTENV_TEST_BIG", strings.Repeat("p", 4096))
	p := writeEnvFile(t, t.TempDir(), ".env", `P="${GOFASTR_DOTENV_TEST_BIG}"`+"\nQ=plain\nR=\"${Q}\"\n")
	if got, err := Load(p); err != nil || got["Q"] != "plain" || got["R"] != "plain" {
		t.Fatalf("got=%v err=%v", got, err)
	}
}
