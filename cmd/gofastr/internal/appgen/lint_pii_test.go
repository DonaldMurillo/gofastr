package appgen

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

// gofastr generate refuses unscoped PII with exit 1 before writing any
// files, matching gofastr validate.
func TestGenerateRefusesUnscopedPII(t *testing.T) {
	for _, asJSON := range []bool{false, true} {
		dir := t.TempDir()
		clitest.CovT_chdir(t, dir)
		clitest.WriteFileAll(t, filepath.Join(dir, "bp.yml"), clitest.PiiTripYML)
		var code int
		out := clitest.CovT_capOutput(t, func() {
			code = clitest.CovT_capExit(t, func() {
				GenerateFromAppSpec(GenerateOptions{Spec: filepath.Join(dir, "bp.yml"), outputDir: "gen", dryRun: false, json: asJSON})
			})
		})
		if code != 1 {
			t.Fatalf("unscoped PII (json=%v) must block generate with exit 1, got %d\n%s", asJSON, code, out)
		}
		for _, want := range []string{"patients", "owner_field"} {
			if !strings.Contains(out, want) {
				t.Fatalf("output (json=%v) should contain %q:\n%s", asJSON, want, out)
			}
		}
		if _, err := os.Stat(filepath.Join(dir, "gen")); !os.IsNotExist(err) {
			t.Fatalf("generate (json=%v) wrote output dir despite unscoped PII", asJSON)
		}
	}
}
