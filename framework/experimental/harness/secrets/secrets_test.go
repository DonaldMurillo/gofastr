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
)

func TestRepoSecretsMatchesDotenvSyntax(t *testing.T) {
	const key = "HARNESS_DOTENV_SYNTAX_API_KEY"
	for _, tc := range []struct {
		name, input, want, problem string
	}{
		{"export space", "export " + key + "=fixture", "fixture", ""},
		{"export tab", "export\t" + key + "=fixture\r\n", "fixture", ""},
		{"unquoted", key + "=fixture # literal", "fixture # literal", ""},
		{"single quoted", key + "='a\\nb'", "a\\nb", ""},
		{"double quoted", key + "=\"a\\nb\\t\\r\\\"\\\\\\$\\q\"", "a\nb\t\r\"\\$\\q", ""},
		{"unterminated single quote", key + "='sensitive fixture", "", "unterminated single-quoted value"},
		{"unterminated double quote", key + "=\"sensitive fixture", "", "unterminated double-quoted value"},
		{"trailing backslash", key + "=\"sensitive fixture\\\"", "", "trailing backslash in double-quoted value"},
		{"comment after quote", key + "=\"sensitive fixture\" # note", "", "unterminated double-quoted value"},
		{"NUL in value", key + "=sensitive\x00fixture", "", "NUL bytes cannot be stored in the process environment"},
		{"NUL in comment", "# sensitive\x00fixture", "", "NUL bytes cannot be stored in the process environment"},
		{"NUL in non-provider assignment", "OTHER_SETTING=sensitive\x00fixture", "", "NUL bytes cannot be stored in the process environment"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unset(t, key)
			input := "# fixture\n" + tc.input
			ref, refErr := dotenv.Parse(strings.NewReader(input))
			repo := writeRepo(t, input)
			path := filepath.Join(repo, ".harness-secrets", "env")
			calls := 0
			_, err := LoadWithConsent(repo, filepath.Join(t.TempDir(), ApprovalsFile), false, func(Request) (bool, error) {
				calls++
				return true, nil
			})
			if tc.problem != "" {
				assertDotenvSyntaxError(t, key, path, tc.problem, refErr, err, calls)
				return
			}
			if refErr != nil || err != nil {
				t.Fatalf("dotenv error = %v; harness error = %v", refErr, err)
			}
			if got := os.Getenv(key); got != ref[key] || got != tc.want {
				t.Errorf("harness = %q, dotenv = %q, want %q", got, ref[key], tc.want)
			}
		})
	}
}

func assertDotenvSyntaxError(t *testing.T, key, path, problem string, dotenvErr, harnessErr error, calls int) {
	t.Helper()
	if calls != 0 {
		t.Errorf("asked for consent %d time(s) for a malformed file", calls)
	}
	if _, set := os.LookupEnv(key); set {
		t.Error("a malformed secrets file loaded a key")
	}
	ref := "dotenv: line 2: " + problem
	if dotenvErr == nil || dotenvErr.Error() != ref {
		t.Errorf("dotenv error = %v, want %q", dotenvErr, ref)
	}
	want := "secrets: " + path + ":2: " + problem
	if harnessErr == nil || harnessErr.Error() != want {
		t.Errorf("harness error = %v, want %q", harnessErr, want)
	}
}

func TestRepoSecretsDoesNotExpandReferences(t *testing.T) {
	const key = "HARNESS_DOTENV_LITERAL_API_KEY"
	unset(t, key)
	t.Setenv("HARNESS_DOTENV_SOURCE", "shell")
	repo := writeRepo(t, "HARNESS_DOTENV_SOURCE=file\n"+key+"=\"${HARNESS_DOTENV_SOURCE}\"\n")
	if _, err := LoadFrom(repo); err != nil {
		t.Fatal(err)
	}
	if got, want := os.Getenv(key), "${HARNESS_DOTENV_SOURCE}"; got != want {
		t.Errorf("harness = %q, want the literal reference %q", got, want)
	}
}

func TestReadPendingDiscardsKeysOnReadError(t *testing.T) {
	const key = "HARNESS_PARTIAL_READ_TEST_API_KEY"
	t.Setenv(key, "")
	if err := os.Unsetenv(key); err != nil {
		t.Fatal(err)
	}
	valid := strings.NewReader(key + "=fixture\n")
	r := io.MultiReader(valid, iotest.ErrReader(io.ErrUnexpectedEOF))
	path := filepath.Join(".harness-secrets", "env")
	pending, err := readPending(r, path)
	if !errors.Is(err, io.ErrUnexpectedEOF) || len(pending) != 0 {
		t.Fatalf("readPending returned %d pending keys, error %v; want no keys and unexpected EOF", len(pending), err)
	}
	want := "secrets: " + path + ": unexpected EOF"
	if err.Error() != want {
		t.Fatalf("readPending error = %q, want %q", err, want)
	}
}

func TestPendingFromFileWrapsReadError(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".harness-secrets", "env")
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	_, readErr := os.ReadFile(path)
	var pathErr *os.PathError
	if !errors.As(readErr, &pathErr) || pathErr.Op != "read" {
		t.Fatalf("fixture must fail on read, got %v", readErr)
	}
	pending, err := pendingFromFile(path)
	want := "secrets: " + path + ": " + readErr.Error()
	if !errors.Is(err, pathErr.Err) || err.Error() != want || len(pending) != 0 {
		t.Fatalf("pendingFromFile returned %d keys and error %q, want no keys and %q", len(pending), err, want)
	}
}

func TestReadPendingLimitsFileSize(t *testing.T) {
	path := filepath.Join(".harness-secrets", "env")
	for _, size := range []int{maxSecretsFileBytes, maxSecretsFileBytes + 32} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			r := strings.NewReader("#" + strings.Repeat("x", size-1))
			pending, err := readPending(r, path)
			if size == maxSecretsFileBytes {
				if err != nil {
					t.Fatalf("exactly at the limit: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), fmt.Sprintf("%d-byte limit", maxSecretsFileBytes)) || len(pending) != 0 {
				t.Errorf("oversize read returned %d keys and error %v; want a path and size error and no keys", len(pending), err)
			}
			if got, want := size-r.Len(), maxSecretsFileBytes+1; got != want {
				t.Errorf("read %d bytes from oversize file, want %d", got, want)
			}
		})
	}
}

func TestLoadFromAndWalkUp(t *testing.T) {
	// Set up: <tmp>/.git, <tmp>/.harness-secrets/env, <tmp>/a/b/c
	root := t.TempDir()
	_ = os.MkdirAll(filepath.Join(root, ".git"), 0o755)
	_ = os.MkdirAll(filepath.Join(root, ".harness-secrets"), 0o755)
	_ = os.WriteFile(filepath.Join(root, ".harness-secrets", "env"), []byte(`
# comment
ZAI_API_KEY=zai_test_value
OPENROUTER_API_KEY="sk-or-q"
EMPTY_VALUE=
`), 0o600)
	_ = os.MkdirAll(filepath.Join(root, "a", "b", "c"), 0o755)

	// Clear env then load.
	t.Setenv("ZAI_API_KEY", "")
	t.Setenv("OPENROUTER_API_KEY", "")
	_ = os.Unsetenv("ZAI_API_KEY")
	_ = os.Unsetenv("OPENROUTER_API_KEY")

	path, err := LoadFrom(filepath.Join(root, "a", "b", "c"))
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(path) || filepath.Base(path) != "env" {
		t.Errorf("loaded path = %q", path)
	}
	if got := os.Getenv("ZAI_API_KEY"); got != "zai_test_value" {
		t.Errorf("ZAI_API_KEY = %q", got)
	}
	if got := os.Getenv("OPENROUTER_API_KEY"); got != "sk-or-q" {
		t.Errorf("OPENROUTER_API_KEY = %q", got)
	}
}

func TestEnvWinsOverFile(t *testing.T) {
	root := t.TempDir()
	_ = os.MkdirAll(filepath.Join(root, ".harness-secrets"), 0o755)
	_ = os.WriteFile(filepath.Join(root, ".harness-secrets", "env"),
		[]byte("KEY=from-file\n"), 0o600)

	// Set the env var first.
	t.Setenv("KEY", "from-env")

	if _, err := LoadFrom(root); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("KEY"); got != "from-env" {
		t.Errorf("KEY = %q, want from-env (env should win)", got)
	}
}

func TestLoadMissingFileIsNoError(t *testing.T) {
	root := t.TempDir()
	_ = os.MkdirAll(filepath.Join(root, ".git"), 0o755) // stop walk at this dir
	path, err := LoadFrom(root)
	if err != nil {
		t.Fatal(err)
	}
	if path != "" {
		t.Errorf("expected empty path when no file, got %q", path)
	}
}

func TestLoadRejectsMalformed(t *testing.T) {
	root := t.TempDir()
	_ = os.MkdirAll(filepath.Join(root, ".harness-secrets"), 0o755)
	_ = os.WriteFile(filepath.Join(root, ".harness-secrets", "env"),
		[]byte("no-equals-here\n"), 0o600)
	_, err := LoadFrom(root)
	if err == nil {
		t.Fatal("expected error for malformed line")
	}
}

// LoadRepo starts the walk at the working directory, and a key the
// process already holds is left alone.
func TestLoadRepoFromWorkingDirectory(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".harness-secrets"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".harness-secrets", "env"),
		[]byte("LOADREPO_TEST_API_KEY=from-file\nLOADREPO_KEPT_API_KEY=from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(root, "pkg", "x")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(sub)
	t.Setenv("LOADREPO_TEST_API_KEY", "")
	os.Unsetenv("LOADREPO_TEST_API_KEY")
	t.Setenv("LOADREPO_KEPT_API_KEY", "from-env")

	path, err := LoadRepo()
	if err != nil {
		t.Fatalf("LoadRepo: %v", err)
	}
	if want := filepath.Join(root, ".harness-secrets", "env"); path != want {
		t.Fatalf("LoadRepo path = %q, want %q", path, want)
	}
	if got := os.Getenv("LOADREPO_TEST_API_KEY"); got != "from-file" {
		t.Fatalf("LOADREPO_TEST_API_KEY = %q, want from-file", got)
	}
	if got := os.Getenv("LOADREPO_KEPT_API_KEY"); got != "from-env" {
		t.Fatalf("an env value was overridden by the file: %q", got)
	}
}
