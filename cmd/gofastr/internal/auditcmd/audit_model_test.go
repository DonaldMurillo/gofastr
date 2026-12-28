package auditcmd

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

func assertInvalidInstallPreservesDest(t *testing.T, srcFile, srcURL, dest string, existing []byte) {
	t.Helper()
	_, _, err := installAndVerifyModel(srcFile, srcURL, dest, "")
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

func TestModelInstallNeedsFileOrURL(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1") // a download attempt fails fast instead of reaching GitHub
	for _, args := range [][]string{
		nil,
		{"--code"},
		{"--sha256", strings.Repeat("a", 64)},
	} {
		code, out := clitest.CovT_capUsage(t, func() { runAuditModelInstall(args) })
		if code != 2 || !strings.Contains(out, "no default model is published yet") {
			t.Errorf("audit model install %v: exit %d, output %q; want exit 2 and the plain reason", args, code, out)
		}
	}
}
