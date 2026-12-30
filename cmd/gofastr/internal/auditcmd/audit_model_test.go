package auditcmd

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/internal/auditgguf"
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

func TestModelInstallDefaultsToPinnedReleaseAndRefusesConflictingSources(t *testing.T) {
	for _, spec := range []auditgguf.ReleaseModelSpec{
		auditgguf.DefaultReleaseModel,
		auditgguf.DefaultCodeReleaseModel,
	} {
		if !strings.HasPrefix(spec.URL, "https://github.com/DonaldMurillo/gofastr/releases/download/audit-s1-v1/") {
			t.Errorf("default release %s URL = %q, want audit-s1-v1 GitHub release URL", spec.Name, spec.URL)
		}
		if len(spec.SHA256) != 64 {
			t.Errorf("default release %s SHA256 len = %d, want 64 hex chars", spec.Name, len(spec.SHA256))
		}
	}

	// Conflicting --file and --url must exit 2.
	code, out := clitest.CovT_capUsage(t, func() {
		runAuditModelInstall([]string{"--file", "local.gguf", "--url", "https://example.invalid/m.gguf"})
	})
	if code != 2 || !strings.Contains(out, "pass either --file or --url, not both") {
		t.Fatalf("conflicting sources: exit %d, output %q; want exit 2", code, out)
	}

	// Unpinned default release must be refused without making a network request.
	origUI := auditgguf.DefaultReleaseModel
	t.Cleanup(func() { auditgguf.DefaultReleaseModel = origUI })
	auditgguf.DefaultReleaseModel.SHA256 = ""
	if _, err := installModelArtifact("", "", filepath.Join(t.TempDir(), "m.gguf"), "", false); err == nil || !strings.Contains(err.Error(), "no pinned URL/SHA-256") {
		t.Fatalf("unpinned default release = %v, want pinned refusal", err)
	}

	// Default install downloads from DefaultReleaseModel.URL and enforces its pinned SHA-256.
	payload := []byte("verified-release-bytes")
	sum := sha256.Sum256(payload)
	wantHex := hex.EncodeToString(sum[:])
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	auditgguf.DefaultReleaseModel = auditgguf.ReleaseModelSpec{
		Name:   "test-default",
		URL:    srv.URL + "/gofastr-audit-s1-q4_0.gguf",
		SHA256: wantHex,
	}
	dest := filepath.Join(t.TempDir(), "installed.gguf")
	gotHex, err := installModelArtifact("", "", dest, "", false)
	if err != nil || gotHex != wantHex {
		t.Fatalf("default installModelArtifact = (%q, %v), want (%q, nil)", gotHex, err, wantHex)
	}
}
