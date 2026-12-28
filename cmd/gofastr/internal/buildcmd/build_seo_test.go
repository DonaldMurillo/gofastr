package buildcmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

func TestBuildRequiresCurrentPublicPageAudit(t *testing.T) {
	t.Setenv("GOFASTR_SEO_URL", "")
	t.Setenv("GOFASTR_SEMANTIC_COVERAGE_DIR", "")
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", "")
	dir := clitest.WriteModule(t, map[string]string{
		"main.go": `package main
import "github.com/DonaldMurillo/gofastr/core-ui/app"
func wire() { app.NewScreen("/pricing",nil) }`,
	})
	if buildContractsGate(dir) {
		t.Fatal("screen app passed without an audit")
	}
	write := func(file, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	pass, err := contracts.NewPass(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".gofastr"), 0700); err != nil {
		t.Fatal(err)
	}
	checks := map[string]bool{contracts.RuleSEOTitle: true, contracts.RuleSEODescription: true,
		contracts.RuleSEOCanonical: true, contracts.RuleSEOSitemap: true, contracts.RuleSEORobots: false, contracts.RuleSEOIndexing: true}
	lcp, cls, inp := 2500.0, 0.1, 200.0
	vitals := &contracts.CoreWebVitals{LCPMillis: &lcp, CLS: &cls, INPMillis: &inp}
	audit := contracts.SEOAudit{Version: contracts.SEOAuditVersion, Source: pass.SEOSource(), Pages: []contracts.SEOPage{{Path: "/pricing", Checks: checks, Vitals: vitals}}}
	save := func() {
		b, err := json.Marshal(audit)
		if err != nil {
			t.Fatal(err)
		}
		write(contracts.SEOFile, string(b))
	}
	save()
	if buildContractsGate(dir) {
		t.Fatal("invalid robots.txt should block an ordinary build")
	}
	write("gofastr.settings.yml", `contracts:
  defer:
    - rule: seo/missing-robots
      route: /pricing
      reason: Crawler policy pending
`)
	cfg, err := contracts.LoadConfig(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, skip := range []bool{true, false} {
		if checkBuildContracts(dir, cfg, skip) {
			t.Fatal("deferring a production error unblocked the build")
		}
	}
	checks[contracts.RuleSEORobots] = true
	save()
	if !buildContractsGate(dir) {
		t.Fatal("resolved page still blocked")
	}
	inp = 208
	save()
	if buildContractsGate(dir) {
		t.Fatal("over-budget public page passed production")
	}
	inp = 200
	save()
	write("other.go", "package main\n")
	if buildContractsGate(dir) {
		t.Fatal("app changed after audit")
	}
	delete(checks, contracts.RuleSEORobots)
	audit.Source = "invalid"
	save()
	if checkBuildContracts(dir, cfg, true) {
		t.Fatal("unverified entry bypassed the gate")
	}
}
