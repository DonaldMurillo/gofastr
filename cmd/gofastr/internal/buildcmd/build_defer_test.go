package buildcmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core/settings"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

func TestBuildDeferredRequiresEvidence(t *testing.T) {
	t.Setenv("GOFASTR_SEMANTIC_COVERAGE_DIR", "")
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", "")
	dir := clitest.WriteModule(t, map[string]string{
		"main.go": `package main
import "github.com/DonaldMurillo/gofastr/core/router"
func wire(r *router.Router){ r.Handle("GET","/orders",nil) }
`,
		settings.FileName: `contracts:
  rules:
    GOFASTR1101: info
  defer:
    - rule: testing/route-not-exercised
      route: "GET /orders"
      reason: Need integration coverage
`,
		contracts.BaselineFileName: `{"schema":1,"counts":{"GOFASTR1101":{"main.go":1}}}`,
	})
	cfg, err := contracts.LoadConfig(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	check := func(want bool) {
		t.Helper()
		for _, skip := range []bool{true, false} {
			if got := checkBuildContracts(dir, cfg, skip); got != want {
				t.Fatalf("skip=%v got %v want %v", skip, got, want)
			}
		}
	}
	check(false)
	if err := os.MkdirAll(filepath.Join(dir, ".gofastr"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"POST", "GET"} {
		body := `{"version":1,"routes":{"/orders":["` + method + `"]}}`
		if err := os.WriteFile(filepath.Join(dir, ".gofastr", "semantic-coverage.json"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		check(method == "GET")
	}
}
