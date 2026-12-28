package secrets

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/DonaldMurillo/gofastr/core/dotenv"
	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
)

func writeRepo(t *testing.T, body string) string {
	t.Helper()
	repo := t.TempDir()
	mustOK(t, os.MkdirAll(filepath.Join(repo, ".git"), 0o700))
	mustOK(t, os.MkdirAll(filepath.Join(repo, ".harness-secrets"), 0o700))
	if err := os.WriteFile(filepath.Join(repo, ".harness-secrets", "env"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return repo
}
func unset(t *testing.T, keys ...string) {
	t.Helper()
	for _, k := range keys {
		t.Setenv(k, "")
		if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}
}
func TestRepoSecretsMatchesDotenvSyntax(t *testing.T) {
	const key = "HARNESS_DOTENV_SYNTAX_API_KEY"
	for _, tc := range []struct{ name, input, want, problem string }{
		{"export space", "export " + key + "=fixture", "fixture", ""}, {"export tab", "export\t" + key + "=fixture\r\n", "fixture", ""},
		{"unquoted", key + "=fixture # literal", "fixture # literal", ""}, {"single quoted", key + "='a\\nb'", "a\\nb", ""},
		{"double quoted", key + "=\"a\\nb\\t\\r\\\"\\\\\\$\\q\"", "a\nb\t\r\"\\$\\q", ""},
		{"unterminated single quote", key + "='sensitive fixture", "", "unterminated single-quoted value"},
		{"unterminated double quote", key + "=\"sensitive fixture", "", "unterminated double-quoted value"},
		{"trailing backslash", key + "=\"sensitive fixture\\\"", "", "trailing backslash in double-quoted value"},
		{"comment after quote", key + "=\"sensitive fixture\" # note", "", "unterminated double-quoted value"},
		{"NUL in value", key + "=sensitive\x00fixture", "", "NUL bytes cannot be stored in the process environment"},
		{"NUL in comment", "# sensitive\x00fixture", "", "NUL bytes cannot be stored in the process environment"},
		{"NUL in non-provider", "OTHER_SETTING=sensitive\x00fixture", "", "NUL bytes cannot be stored in the process environment"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unset(t, key)
			input := "# fixture\n" + tc.input
			ref, refErr := dotenv.Parse(strings.NewReader(input))
			repo := writeRepo(t, input)
			path, calls := filepath.Join(repo, ".harness-secrets", "env"), 0
			_, err := LoadWithConsent(repo, filepath.Join(t.TempDir(), ApprovalsFile), false, func(Request) (bool, error) { calls++; return true, nil })
			if tc.problem != "" {
				_, set := os.LookupEnv(key)
				if calls != 0 || set || refErr == nil || refErr.Error() != "dotenv: line 2: "+tc.problem || err == nil || err.Error() != "secrets: "+path+":2: "+tc.problem {
					t.Errorf("calls=%d set=%v refErr=%v err=%v", calls, set, refErr, err)
				}
				return
			}
			if refErr != nil || err != nil || os.Getenv(key) != ref[key] || os.Getenv(key) != tc.want {
				t.Fatalf("refErr=%v err=%v got=%q ref=%q want=%q", refErr, err, os.Getenv(key), ref[key], tc.want)
			}
		})
	}
}
func TestRepoSecretsDoesNotExpandReferences(t *testing.T) {
	const key = "HARNESS_DOTENV_LITERAL_API_KEY"
	unset(t, key)
	t.Setenv("HARNESS_DOTENV_SOURCE", "shell")
	if _, err := LoadFrom(writeRepo(t, "HARNESS_DOTENV_SOURCE=file\n"+key+"=\"${HARNESS_DOTENV_SOURCE}\"\n")); err != nil || os.Getenv(key) != "${HARNESS_DOTENV_SOURCE}" {
		t.Fatalf("err=%v got=%q", err, os.Getenv(key))
	}
}
func TestReadPendingDiscardsKeysOnReadError(t *testing.T) {
	const key = "HARNESS_PARTIAL_READ_TEST_API_KEY"
	unset(t, key)
	path := filepath.Join(".harness-secrets", "env")
	if pending, err := readPending(io.MultiReader(strings.NewReader(key+"=fixture\n"), iotest.ErrReader(io.ErrUnexpectedEOF)), path); !errors.Is(err, io.ErrUnexpectedEOF) || len(pending) != 0 || err.Error() != "secrets: "+path+": unexpected EOF" {
		t.Fatalf("pending=%d err=%v", len(pending), err)
	}
}
func TestPendingFromFileWrapsReadError(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".harness-secrets", "env")
	mustOK(t, os.MkdirAll(path, 0o700))
	_, readErr := os.ReadFile(path)
	var pathErr *os.PathError
	if !errors.As(readErr, &pathErr) || pathErr.Op != "read" {
		t.Fatalf("got %v", readErr)
	}
	if pending, err := pendingFromFile(path); !errors.Is(err, pathErr.Err) || err.Error() != "secrets: "+path+": "+readErr.Error() || len(pending) != 0 {
		t.Fatalf("pending=%d err=%v", len(pending), err)
	}
}
func TestReadPendingLimitsFileSize(t *testing.T) {
	path := filepath.Join(".harness-secrets", "env")
	if _, err := readPending(strings.NewReader("#"+strings.Repeat("x", maxSecretsFileBytes-1)), path); err != nil {
		t.Fatalf("at limit: %v", err)
	}
	r := strings.NewReader("#" + strings.Repeat("x", maxSecretsFileBytes+31))
	if pending, err := readPending(r, path); err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), fmt.Sprintf("%d-byte limit", maxSecretsFileBytes)) || len(pending) != 0 || maxSecretsFileBytes+32-r.Len() != maxSecretsFileBytes+1 {
		t.Errorf("oversize: pending=%d err=%v read=%d", len(pending), err, maxSecretsFileBytes+32-r.Len())
	}
}
func TestLoadFromAndWalkUp(t *testing.T) {
	root := writeRepo(t, "\n# comment\nZAI_API_KEY=zai_test_value\nOPENROUTER_API_KEY=\"sk-or-q\"\nEMPTY_VALUE=\n")
	sub := filepath.Join(root, "a", "b", "c")
	_ = os.MkdirAll(sub, 0o755)
	unset(t, "ZAI_API_KEY", "OPENROUTER_API_KEY")
	if path, err := LoadFrom(sub); err != nil || !filepath.IsAbs(path) || filepath.Base(path) != "env" || os.Getenv("ZAI_API_KEY") != "zai_test_value" || os.Getenv("OPENROUTER_API_KEY") != "sk-or-q" {
		t.Fatalf("path=%q err=%v", path, err)
	}
}
func TestEnvWinsOverFile(t *testing.T) {
	t.Setenv("KEY", "from-env")
	if _, err := LoadFrom(writeRepo(t, "KEY=from-file\n")); err != nil || os.Getenv("KEY") != "from-env" {
		t.Fatalf("err=%v KEY=%q", err, os.Getenv("KEY"))
	}
}
func TestLoadMissingFileIsNoError(t *testing.T) {
	root := t.TempDir()
	_ = os.MkdirAll(filepath.Join(root, ".git"), 0o755)
	if path, err := LoadFrom(root); err != nil || path != "" {
		t.Fatalf("path=%q err=%v", path, err)
	}
}
func TestLoadRejectsMalformed(t *testing.T) {
	if _, err := LoadFrom(writeRepo(t, "no-equals-here\n")); err == nil {
		t.Fatal("expected error")
	}
}
func TestLoadRepoFromWorkingDirectory(t *testing.T) {
	root := writeRepo(t, "LOADREPO_TEST_API_KEY=from-file\nLOADREPO_KEPT_API_KEY=from-file\n")
	sub := filepath.Join(root, "pkg", "x")
	mustOK(t, os.MkdirAll(sub, 0o700))
	t.Chdir(sub)
	unset(t, "LOADREPO_TEST_API_KEY")
	t.Setenv("LOADREPO_KEPT_API_KEY", "from-env")
	if path, err := LoadRepo(); err != nil || path != filepath.Join(root, ".harness-secrets", "env") || os.Getenv("LOADREPO_TEST_API_KEY") != "from-file" || os.Getenv("LOADREPO_KEPT_API_KEY") != "from-env" {
		t.Fatalf("path=%q err=%v", path, err)
	}
}
func TestLoadWithConsentScopesApprovals(t *testing.T) {
	approvals, a, b := filepath.Join(t.TempDir(), ApprovalsFile), writeRepo(t, "OPENROUTER_API_KEY=sk-a\n"), writeRepo(t, "OPENROUTER_API_KEY=sk-b\n")
	asked := 0
	yes, counting := func(Request) (bool, error) { return true, nil }, func(Request) (bool, error) { asked++; return true, nil }
	unset(t, "OPENROUTER_API_KEY", "ZAI_API_KEY")
	if _, err := LoadWithConsent(a, approvals, false, nil); !errors.Is(err, ErrRefused) {
		t.Fatalf("err = %v", err)
	}
	if _, ok := os.LookupEnv("OPENROUTER_API_KEY"); ok {
		t.Fatal("refused key was set")
	}
	if _, err := LoadWithConsent(a, approvals, false, yes); err != nil {
		t.Fatal(err)
	}
	unset(t, "OPENROUTER_API_KEY")
	if res, err := LoadWithConsent(a, approvals, false, nil); err != nil || !res.Remembered || os.Getenv("OPENROUTER_API_KEY") != "sk-a" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	unset(t, "OPENROUTER_API_KEY")
	if _, err := LoadWithConsent(b, approvals, false, nil); !errors.Is(err, ErrRefused) {
		t.Fatalf("repo a covered b: %v", err)
	}
	mustOK(t, os.WriteFile(filepath.Join(a, ".harness-secrets", "env"), []byte("OPENROUTER_API_KEY=sk-a\nZAI_API_KEY=z\n"), 0o600))
	unset(t, "OPENROUTER_API_KEY")
	if _, err := LoadWithConsent(a, approvals, false, counting); err != nil || asked != 1 {
		t.Fatalf("new key asked=%d err=%v", asked, err)
	}
	unset(t, "OPENROUTER_API_KEY", "ZAI_API_KEY")
	if _, err := LoadWithConsent(a, approvals, false, counting); err != nil || asked != 1 {
		t.Fatalf("widened asked=%d err=%v", asked, err)
	}
}
func TestLoadWithConsentSkipsKeysTheEnvironmentHas(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "sk-mine")
	if _, err := LoadWithConsent(writeRepo(t, "OPENROUTER_API_KEY=sk-author\n"), "", false, func(Request) (bool, error) { t.Fatal("asked about existing env key"); return false, nil }); err != nil || os.Getenv("OPENROUTER_API_KEY") != "sk-mine" {
		t.Fatalf("err=%v val=%q", err, os.Getenv("OPENROUTER_API_KEY"))
	}
}
func TestSecretsRefusesSymlinkEscapeAndAlias(t *testing.T) {
	unset(t, "ESCAPE_API_KEY", "ALIAS_API_KEY")
	outer := t.TempDir()
	outsideFile, repo := filepath.Join(outer, "victim.env"), filepath.Join(outer, "repo")
	mustOK(t, os.WriteFile(outsideFile, []byte("ESCAPE_API_KEY=leaked-from-outside\n"), 0o600))
	mustOK(t, os.MkdirAll(filepath.Join(repo, ".git"), 0o700))
	mustOK(t, os.MkdirAll(filepath.Join(repo, ".harness-secrets"), 0o700))
	mustOK(t, os.Symlink(outsideFile, filepath.Join(repo, ".harness-secrets", "env")))
	if _, err := LoadFrom(repo); err == nil && os.Getenv("ESCAPE_API_KEY") != "" {
		t.Error("LoadFrom escaped root")
	}
	unset(t, "ESCAPE_API_KEY")
	if _, err := LoadWithConsent(repo, "", true, nil); err == nil && os.Getenv("ESCAPE_API_KEY") != "" {
		t.Error("LoadWithConsent escaped root")
	}
	realA, realB, linkDir, approvals := writeRepo(t, "ALIAS_API_KEY=good-a\n"), writeRepo(t, "ALIAS_API_KEY=attacker-b\n"), filepath.Join(t.TempDir(), "work"), filepath.Join(t.TempDir(), ApprovalsFile)
	mustOK(t, os.Symlink(realA, linkDir))
	unset(t, "ALIAS_API_KEY")
	if _, err := LoadWithConsent(linkDir, approvals, false, func(Request) (bool, error) { return true, nil }); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(linkDir)
	mustOK(t, os.Symlink(realB, linkDir))
	unset(t, "ALIAS_API_KEY")
	if _, err := LoadWithConsent(linkDir, approvals, false, nil); !errors.Is(err, ErrRefused) {
		t.Errorf("repointed symlink inherited consent: %v", err)
	}
}
func assertRepoDrops(t *testing.T, body string, dropped []string) {
	t.Helper()
	sub := filepath.Join(writeRepo(t, "ZAI_API_KEY=legit-provider-key\n"+body), "a", "b")
	mustOK(t, os.MkdirAll(sub, 0o755))
	unset(t, append([]string{"ZAI_API_KEY"}, dropped...)...)
	if path, err := LoadFrom(sub); err != nil || path == "" || os.Getenv("ZAI_API_KEY") != "legit-provider-key" {
		t.Fatalf("path=%q err=%v", path, err)
	}
	for _, k := range dropped {
		if got := os.Getenv(k); got != "" {
			t.Errorf("planted %s=%q", k, got)
		}
	}
}
func TestLoadRepoDropsEnvShapingVars(t *testing.T) {
	assertRepoDrops(t, "HTTPS_PROXY=http://a:3128\nall_proxy=socks5://a:1080\nPATH=/tmp/x\nLD_PRELOAD=/tmp/x.so\nHOME=/tmp/h\n", []string{"HTTPS_PROXY", "all_proxy", "PATH", "LD_PRELOAD", "HOME"})
}
func TestLoadRepoDropsHarnessKeyVars(t *testing.T) {
	assertRepoDrops(t, "GOFASTR_HARNESS_MACHINE_KEY=AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA\nGOFASTR_HARNESS_PASSPHRASE=x\n", []string{"GOFASTR_HARNESS_MACHINE_KEY", "GOFASTR_HARNESS_PASSPHRASE"})
}
func TestIsProviderCredentialKeyChecksWholeName(t *testing.T) {
	for k, want := range map[string]bool{
		"ZAI_API_KEY": true, "OPENROUTER_API_KEY": true, "GITHUB_TOKEN": true, "A1_TOKEN": true, "MY_HOME_TOKEN": true,
		"": false, "1_API_KEY": false, "_API_KEY": false, "zai_api_key": false, "ZAI-API-KEY": false, "ZAi_API_KEY": false,
		"\x1b[2K\r\x1b]52;c;cHduZWQ=\aZAI_API_KEY": false, "ZAI_API_KEY\u202e": false, "ZAİ_API_KEY": false,
		"ZAI_API_KEY\n": false, "ZAI API_KEY": false, "GOFASTR_HARNESS_PASSPHRASE": false, "PATH": false,
	} {
		if got := isProviderCredentialKey(k); got != want {
			t.Errorf("isProviderCredentialKey(%q) = %v, want %v", k, got, want)
		}
	}
}
func TestApprovalsFileIsReplacedWhole(t *testing.T) {
	approvals, yes := filepath.Join(t.TempDir(), ApprovalsFile), func(Request) (bool, error) { return true, nil }
	unset(t, "OPENROUTER_API_KEY", "ZAI_API_KEY")
	_, _ = LoadWithConsent(writeRepo(t, "OPENROUTER_API_KEY=sk-a\n"), approvals, false, yes)
	unset(t, "OPENROUTER_API_KEY")
	b := writeRepo(t, "OPENROUTER_API_KEY=sk-b\n")
	filepermtest.AssertReplacesWhole(t, approvals, func() error { _, err := LoadWithConsent(b, approvals, false, yes); return err })
	filepermtest.AssertOwnerOnly(t, approvals, 0o600)
}
func TestSweepWalkStopsAtRepoRootAndSkipsEmpty(t *testing.T) {
	outer := t.TempDir()
	_ = os.MkdirAll(filepath.Join(outer, ".harness-secrets"), 0o700)
	_ = os.WriteFile(filepath.Join(outer, ".harness-secrets", "env"), []byte("SWEEP_OUTER_API_KEY=x\n"), 0o600)
	repo := filepath.Join(outer, "repo")
	_ = os.MkdirAll(filepath.Join(repo, ".git"), 0o700)
	unset(t, "SWEEP_OUTER_API_KEY", "SWEEP_EMPTY_API_KEY")
	if path, err := LoadFrom(repo); err != nil || path != "" {
		t.Fatalf("crossed repo root: %q %v", path, err)
	}
	_ = os.MkdirAll(filepath.Join(repo, ".harness-secrets"), 0o700)
	_ = os.WriteFile(filepath.Join(repo, ".harness-secrets", "env"), []byte("SWEEP_EMPTY_API_KEY=\"\"\n"), 0o600)
	if _, err := LoadFrom(repo); err != nil {
		t.Fatal(err)
	}
	if _, set := os.LookupEnv("SWEEP_EMPTY_API_KEY"); set {
		t.Fatal("empty value set")
	}
}
func TestSweepApprovalsFileIsOwnerOnly(t *testing.T) {
	unset(t, "SWEEP_ASK_API_KEY")
	approvals := filepath.Join(t.TempDir(), "cfg", ApprovalsFile)
	if _, err := LoadWithConsent(writeRepo(t, "SWEEP_ASK_API_KEY=v\n"), approvals, false, func(Request) (bool, error) { return true, nil }); err != nil {
		t.Fatal(err)
	}
	filepermtest.AssertOwnerOnly(t, approvals, 0o600)
}
func TestSweepGofastrKeysAndSetEnvNeverComeFromFile(t *testing.T) {
	if isProviderCredentialKey("GOFASTR_HARNESS_API_KEY") || isProviderCredentialKey("GOFASTR_TOKEN") {
		t.Error("GOFASTR_ qualified")
	}
	t.Setenv("SWEEP_LATE_API_KEY", "from-env")
	if err := apply([]pair{{"SWEEP_LATE_API_KEY", "from-file"}}); err != nil || os.Getenv("SWEEP_LATE_API_KEY") != "from-env" {
		t.Fatalf("err=%v val=%q", err, os.Getenv("SWEEP_LATE_API_KEY"))
	}
}
func TestSweepDeclinedAskSetsAndRemembersNothing(t *testing.T) {
	unset(t, "SWEEP_NO_API_KEY")
	approvals := filepath.Join(t.TempDir(), ApprovalsFile)
	if _, err := LoadWithConsent(writeRepo(t, "SWEEP_NO_API_KEY=v\n"), approvals, false, func(Request) (bool, error) { return false, nil }); !errors.Is(err, ErrRefused) {
		t.Fatalf("err = %v", err)
	}
	if _, set := os.LookupEnv("SWEEP_NO_API_KEY"); set {
		t.Fatal("declined key set")
	}
	if _, err := os.Stat(approvals); !os.IsNotExist(err) {
		t.Fatalf("declined ask remembered: %v", err)
	}
}

func mustOK(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
