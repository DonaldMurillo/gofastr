package analyzers_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

func TestVitalsThresholdsAndExactDeferral(t *testing.T) {
	dir := t.TempDir()
	cfg := contracts.DefaultConfig()
	cfg.Deferrals = []contracts.Deferral{{RuleID: contracts.RuleSEOLCP, Selector: "route", Target: "/plans", Reason: "New hero image pending"}}
	p, err := contracts.NewPass(dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".gofastr"), 0700); err != nil {
		t.Fatal(err)
	}
	page := func(path string, lcp, cls, inp float64) contracts.SEOPage {
		return contracts.SEOPage{Path: path, Checks: map[string]bool{
			contracts.RuleSEOTitle: true, contracts.RuleSEODescription: true, contracts.RuleSEOCanonical: true,
			contracts.RuleSEOIndexing: true, contracts.RuleSEOSitemap: true, contracts.RuleSEORobots: true,
		}, Vitals: &contracts.CoreWebVitals{LCPMillis: &lcp, CLS: &cls, INPMillis: &inp}}
	}
	run := func(version int, pages ...contracts.SEOPage) *contracts.Report {
		t.Helper()
		data, err := json.Marshal(contracts.SEOAudit{Version: version, Source: p.SEOSource(), Pages: pages})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, contracts.SEOFile), data, 0600); err != nil {
			t.Fatal(err)
		}
		r, err := contracts.Run(p, contracts.RunOptions{Analyzers: []string{"seo"}})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	const version = contracts.SEOAuditVersion
	good := page("/plans", 2500, 0.1, 200)
	if r := run(version, good); !r.Passed() || r.PendingDeferrals() != 0 || len(r.Deferred) != 1 {
		t.Fatalf("at threshold: %+v", r)
	}
	slow := page("/plans", 2500.01, 0, 0)
	if r := run(version, slow); !r.Passed() || r.PendingDeferrals() != 1 || r.Deferred[0].Status != "open" {
		t.Fatalf("deferred page: %+v", r)
	}
	r := run(version, slow, page("/other", 2501, 0.10001, 201))
	if r.Passed() || r.Counts.Errors != 3 {
		t.Fatalf("unrelated page escaped: %+v", r)
	}
	for _, id := range []string{contracts.RuleSEOLCP, contracts.RuleSEOCLS, contracts.RuleSEOINP} {
		d := assertHas(t, r.Diagnostics, id)
		if d.Evidence["route"] != "/other" || d.Evidence["limit"] == "" || d.Evidence["value"] == "" || d.Severity != contracts.SeverityError {
			t.Fatalf("bad evidence: %+v", d)
		}
	}
	good.Vitals = nil
	if r := run(version, good); r.Passed() || r.PendingDeferrals() != 1 || r.Counts.Errors != 2 {
		t.Fatalf("missing measurements passed: %+v", r)
	}
	p.RequireSEO = true
	if r := run(1, good); r.Passed() || r.PendingDeferrals() != 1 || len(r.Errors) == 0 {
		t.Fatalf("pre-vitals evidence passed: %+v", r)
	}
}
