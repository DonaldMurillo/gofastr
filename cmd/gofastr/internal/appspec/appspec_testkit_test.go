package appspec

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTempSpec(t *testing.T, yml string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gofastr.yml")
	if err := os.WriteFile(path, []byte(yml), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeSpecDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func mustDecode(t *testing.T, yml string) AppSpec {
	t.Helper()
	bp, err := DecodeAppSpecFile(writeTempSpec(t, yml))
	if err != nil {
		t.Fatalf("DecodeAppSpecFile failed: %v\n%s", err, yml)
	}
	return bp
}

func mustLoad(t *testing.T, yml string) AppSpec {
	t.Helper()
	bp, err := LoadAppSpec(writeTempSpec(t, yml))
	if err != nil {
		t.Fatalf("LoadAppSpec failed: %v\n%s", err, yml)
	}
	return bp
}

func assertErrContains(t *testing.T, err error, context string, substrs ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: expected error containing %v, got nil", context, substrs)
	}
	msg := err.Error()
	for _, sub := range substrs {
		if !strings.Contains(msg, sub) {
			t.Fatalf("%s: error %q missing %q", context, msg, sub)
		}
	}
}

func wantDecodeErr(t *testing.T, yml string, substrs ...string) error {
	t.Helper()
	_, err := DecodeAppSpecFile(writeTempSpec(t, yml))
	assertErrContains(t, err, "DecodeAppSpecFile", substrs...)
	return err
}

func wantLoadErr(t *testing.T, yml string, substrs ...string) error {
	t.Helper()
	_, err := LoadAppSpec(writeTempSpec(t, yml))
	assertErrContains(t, err, "LoadAppSpec", substrs...)
	return err
}

func wantValidateErr(t *testing.T, bp AppSpec, substrs ...string) error {
	t.Helper()
	err := ValidateAppSpec(bp)
	assertErrContains(t, err, "ValidateAppSpec", substrs...)
	return err
}

func assertContains(t *testing.T, haystack, needle string) {
	t.Helper()
	if !strings.Contains(haystack, needle) {
		t.Fatalf("missing %q in:\n%s", needle, haystack)
	}
}
