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
	origCode := auditgguf.DefaultCodeReleaseModel
	t.Cleanup(func() {
		auditgguf.DefaultReleaseModel = origUI
		auditgguf.DefaultCodeReleaseModel = origCode
	})
	auditgguf.DefaultReleaseModel.SHA256 = ""
	if _, err := installModelArtifact("", "", filepath.Join(t.TempDir(), "m.gguf"), "", false); err == nil || !strings.Contains(err.Error(), "no pinned URL/SHA-256") {
		t.Fatalf("unpinned default release = %v, want pinned refusal", err)
	}

	// Default installs for both UI and Code must forward spec.SHA256 to InstallFromURL:
	// a matching pin installs cleanly and a mismatched pin fails without leaving a file.
	payload := []byte("verified-release-bytes")
	sum := sha256.Sum256(payload)
	wantHex := hex.EncodeToString(sum[:])
	wrongHex := strings.Repeat("0", 64)
	if wrongHex == wantHex {
		wrongHex = strings.Repeat("1", 64)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	for _, tc := range []struct {
		name    string
		forCode bool
		setSpec func(spec auditgguf.ReleaseModelSpec)
	}{
		{name: "ui", forCode: false, setSpec: func(s auditgguf.ReleaseModelSpec) { auditgguf.DefaultReleaseModel = s }},
		{name: "code", forCode: true, setSpec: func(s auditgguf.ReleaseModelSpec) { auditgguf.DefaultCodeReleaseModel = s }},
	} {
		assertDefaultReleasePinEnforcement(t, tc.name, tc.forCode, srv.URL, wantHex, wrongHex, tc.setSpec)
	}
}

func assertDefaultReleasePinEnforcement(t *testing.T, name string, forCode bool, srvURL, wantHex, wrongHex string, setSpec func(auditgguf.ReleaseModelSpec)) {
	t.Helper()
	url := srvURL + "/" + name + ".gguf"
	setSpec(auditgguf.ReleaseModelSpec{Name: "test-" + name, URL: url, SHA256: wantHex})
	okDest := filepath.Join(t.TempDir(), name+"-ok.gguf")
	gotHex, err := installModelArtifact("", "", okDest, "", forCode)
	if err != nil || gotHex != wantHex {
		t.Fatalf("%s matching pin = (%q, %v), want (%q, nil)", name, gotHex, err, wantHex)
	}

	setSpec(auditgguf.ReleaseModelSpec{Name: "test-" + name, URL: url, SHA256: wrongHex})
	badDest := filepath.Join(t.TempDir(), name+"-bad.gguf")
	if _, err := installModelArtifact("", "", badDest, "", forCode); err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("%s mismatched pin = %v, want sha256 mismatch error", name, err)
	}
	if _, err := os.Stat(badDest); !os.IsNotExist(err) {
		t.Fatalf("%s mismatched pin left installed file at %s (stat err=%v)", name, badDest, err)
	}
}
