package analyzers_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/axecov"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/framework/semcov"
)

func TestProductionDefaults(t *testing.T) {
	for _, id := range []string{"GOFASTR1101", "GOFASTR1102", "GOFASTR1103", "GOFASTR1109", "GOFASTR1902"} {
		rule, ok := contracts.LookupRule(id)
		if !ok || contracts.DefaultConfig().SeverityFor(rule) != contracts.SeverityError {
			t.Errorf("%s must fail at the default threshold", id)
		}
	}
}

func TestDeferralEvidenceIsExactAndRunScoped(t *testing.T) {
	dir := t.TempDir()
	write := func(file, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, file), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/app\n\ngo 1.26\n")
	write("main.go", entitySource+`
func check() { access.Can("orders:read") }
`)
	write("gofastr.settings.yml", `contracts:
  defer:
    - rule: GOFASTR1103
      entity: orders
      reason: Waiting on fixtures
    - rule: GOFASTR1102
      permission: orders:read
      reason: Waiting on auth tests
    - rule: accessibility/missing-axe-coverage
      route: /pricing
      reason: Browser tests pending
    - rule: seo/missing-description
      route: /pricing
      reason: Copy review
`)
	cfg, err := contracts.LoadConfig(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	pass, err := contracts.NewPass(dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	check := func(want ...string) *contracts.Report {
		t.Helper()
		r, err := contracts.Run(pass, contracts.RunOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Errors) != 0 || len(r.Deferred) != len(want) {
			t.Fatalf("errors %v, deferred %+v", r.Errors, r.Deferred)
		}
		for i, status := range want {
			if r.Deferred[i].Status != status {
				t.Fatalf("want %s for %+v", status, r.Deferred[i])
			}
		}
		return r
	}
	check("unverified", "unverified", "unverified", "unverified")
	if err := axecov.Record(dir, "/other", "light"); err != nil {
		t.Fatal(err)
	}
	write(semcov.FileName, `{"version":1,"permissions":["orders:write"]}`)
	r := check("open", "open", "open", "unverified")
	if d := assertHas(t, r.Diagnostics, contracts.RuleEntityNotExercised); d.Evidence["entity"] != "posts" || d.Severity != contracts.SeverityError {
		t.Fatalf("unrelated entity must still fail: %+v", d)
	}
	for _, d := range r.Diagnostics {
		if d.RuleID == contracts.RulePermissionNotExercised || d.RuleID == contracts.RuleEntityNotExercised && d.Evidence["entity"] == "orders" {
			t.Fatalf("unexpected ordinary finding %+v", d)
		}
	}
	write(semcov.FileName, `{"version":1,"permissions":["orders:read"],"entities":{"orders":["create"]}}`)
	if err := axecov.Record(dir, "/pricing", "light"); err != nil {
		t.Fatal(err)
	}
	r = check("resolved", "resolved", "resolved", "unverified")
	if r.PendingDeferrals() != 1 {
		t.Fatal("Missing SEO audit must remain pending")
	}
	data, err := contracts.FormatSARIF(r, "test")
	var doc struct {
		Runs []struct {
			Properties struct {
				Deferred []contracts.DeferredRequirement
			}
		}
	}
	if err != nil || json.Unmarshal(data, &doc) != nil || len(doc.Runs) != 1 || len(doc.Runs[0].Properties.Deferred) != 4 {
		t.Fatalf("missing SARIF checklist: %v %s", err, data)
	}
	cfg.Coverage.Entities = false
	check("unverified", "resolved", "resolved", "unverified")
	if err := os.Remove(filepath.Join(dir, semcov.FileName)); err != nil {
		t.Fatal(err)
	}
	check("unverified", "unverified", "resolved", "unverified")
}

func TestPermissionOnlyPackageRequiresCoverage(t *testing.T) {
	ds := testingRun(t, contracts.DefaultConfig(), map[string]string{
		"main.go":       "package main\nfunc check() { access.Can(\"orders:read\") }\n",
		semcov.FileName: `{"version":1}`,
	})
	assertHas(t, ds, contracts.RulePermissionNotExercised)
}
