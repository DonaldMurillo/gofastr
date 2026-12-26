package auditcmd

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func assertInvalidInstallPreservesDest(t *testing.T, srcFile, srcURL, dest string, existing []byte) {
	t.Helper()
	_, _, err := installAndVerifyModel(srcFile, srcURL, dest, "", false)
	if err == nil || !strings.Contains(err.Error(), "GGUF verification") {
		t.Fatalf("expected GGUF verification error, got %v", err)
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(existing) {
		t.Fatalf("existing dest overwritten: got %q, want %q", got, existing)
	}
}

func TestInstallAndVerifyModelPreservesExistingDestOnInvalidGGUF(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "model.gguf")
	existing := []byte("previous-good-model-bytes")
	if err := os.WriteFile(dest, existing, 0o644); err != nil {
		t.Fatal(err)
	}

	badSrc := filepath.Join(dir, "bad.gguf")
	if err := os.WriteFile(badSrc, []byte("not-a-gguf-file"), 0o644); err != nil {
		t.Fatal(err)
	}
	assertInvalidInstallPreservesDest(t, badSrc, "", dest, existing)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("corrupt-download-payload"))
	}))
	defer srv.Close()
	assertInvalidInstallPreservesDest(t, "", srv.URL+"/bad.gguf", dest, existing)
}

func TestInstallModelArtifactRefusesUnpinnedDefaultRelease(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "model.gguf")
	_, err := installModelArtifact("", "", dest, "", false)
	if err == nil || !strings.Contains(err.Error(), "no pinned SHA-256") {
		t.Fatalf("expected unpinned default release refusal, got %v", err)
	}
}
