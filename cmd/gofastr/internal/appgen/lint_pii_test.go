package appgen

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

// gofastr generate refuses unscoped PII with exit 1 before writing any
// files, matching gofastr validate.
func TestGenerateRefusesUnscopedPII(t *testing.T) {
	assertGenerateRefusesPII(t, false)
	assertGenerateRefusesPII(t, true)
	assertGenerateAllowsOwnerPII(t)
}

func assertGenerateRefusesPII(t *testing.T, asJSON bool) {
	t.Helper()
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	clitest.WriteFileAll(t, filepath.Join(dir, "bp.yml"), clitest.PiiTripYML)
	var code int
	var stdout string
	stderr := clitest.CovT_capStderr(t, func() {
		stdout = clitest.CovT_capStdout(t, func() {
			code = clitest.CovT_capExit(t, func() {
				GenerateFromAppSpec(GenerateOptions{Spec: filepath.Join(dir, "bp.yml"), outputDir: "gen", outputSet: true, dryRun: false, json: asJSON})
			})
		})
	})
	if code != 1 {
		t.Fatalf("unscoped PII (json=%v) must block generate with exit 1, got %d\nstdout=%s\nstderr=%s", asJSON, code, stdout, stderr)
	}
	if asJSON {
		assertPIIJSONError(t, stdout)
	} else {
		assertPIITextError(t, stdout, stderr)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "bp.yml" {
		t.Fatalf("generate (json=%v) wrote files despite unscoped PII: %v", asJSON, entries)
	}
}

func assertPIIJSONError(t *testing.T, stdout string) {
	t.Helper()
	var doc struct {
		Files  []any `json:"files"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatalf("json stdout did not parse as one JSON object: %v\n%s", err, stdout)
	}
	if len(doc.Errors) != 1 || !strings.Contains(doc.Errors[0].Message, "patients") || !strings.Contains(doc.Errors[0].Message, "owner_field") {
		t.Fatalf("json errors = %+v, want 1 finding naming patients and owner_field", doc.Errors)
	}
}

func assertPIITextError(t *testing.T, stdout, stderr string) {
	t.Helper()
	if stdout != "" {
		t.Fatalf("text mode wrote unexpected stdout: %q", stdout)
	}
	for _, want := range []string{"patients", "owner_field"} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr should contain %q:\n%s", want, stderr)
		}
	}
}

func assertGenerateAllowsOwnerPII(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	clitest.WriteFileAll(t, filepath.Join(dir, "bp.yml"), clitest.PiiOwnerYML)
	var code int
	clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() {
			GenerateFromAppSpec(GenerateOptions{Spec: filepath.Join(dir, "bp.yml"), outputDir: "gen", outputSet: true, dryRun: false})
		})
	})
	if code != -1 {
		t.Fatalf("owner-scoped PII control failed with exit %d", code)
	}
	if _, err := os.Stat(filepath.Join(dir, "gen", "entities", "patients.go")); err != nil {
		t.Fatalf("owner-scoped PII control did not write gen/entities/patients.go: %v", err)
	}
}
