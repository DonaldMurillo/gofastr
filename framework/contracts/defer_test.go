package contracts

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/axecov"
)

func TestDeferralSettingsRejectUnsafeEntries(t *testing.T) {
	for _, body := range []string{
		"  defer: true",
		"  defer:\n    - rule: GOFASTR1902\n      route: POST /orders\n      reason: later",
		"  defer:\n    - rule: GOFASTR1101\n      route: GET /*\n      reason: later",
		"  defer:\n    - rule: GOFASTR1101\n      route: /orders\n      reason: later",
		"  defer:\n    - rule: GOFASTR1103\n      entity: orders",
		"  defer:\n    - rule: GOFASTR1103\n      entity: orders\n      reason: false",
		"  defer:\n    - rule: GOFASTR1107\n      hook: orders\n      reason: later",
		"  defer:\n    - rule: seo/missing-robots\n      route: https://example.com\n      reason: later",
		"  rules:\n    GOFASTR1101: off\n  defer:\n    - rule: GOFASTR1101\n      route: GET /orders\n      reason: later",
		"  defer:\n    - rule: GOFASTR1109\n      role: admin\n      reason: later\n    - rule: testing/role-not-exercised\n      role: admin\n      reason: duplicate",
	} {
		dir := t.TempDir()
		writeTemp(t, dir, "gofastr.settings.yml", "contracts:\n"+body+"\n")
		if _, err := LoadConfig(dir, ""); err == nil || !strings.Contains(err.Error(), "defer") {
			t.Errorf("expected deferral error for %s, got %v", body, err)
		}
	}
}

func TestDeferralsSurviveWaiversAndIncompleteAnalysis(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", dir)
	writeTemp(t, dir, "gofastr.settings.yml", `contracts:
  defer:
    - rule: GOFASTR1107
      hook: orders beforeCreate
      reason: Need hook tests
    - rule: GOFASTR1101
      route: GET /orders
      reason: Need route tests
    - rule: accessibility/missing-axe-coverage
      route: /orders
      reason: Need browser
    - rule: seo/missing-sitemap
      route: /orders
      reason: Check public links
`)
	cfg, err := LoadConfig(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	p := mustPass(t, dir, cfg)
	p.covered = make(map[deferKey]bool)
	p.RecordCovered(RuleRouteNotExercised, "GET /orders")
	// A line waiver removed the hook diagnostic from the ordinary report.
	raw := []Diagnostic{{RuleID: RuleHookNotFired, File: "orders.go", Line: 12, Evidence: map[string]string{"entity": "orders", "hook": "beforeCreate"}}}
	active := func(r Rule) bool { return r.ID == RuleRouteNotExercised }
	scoped := &Report{Unparsed: 1}
	scoped.evaluateDeferrals(p, active, raw, false)
	if len(scoped.Deferred) != 1 || scoped.PendingDeferrals() != 1 || scoped.Deferred[0].Status != "unverified" {
		t.Fatalf("incomplete scoped report: %+v", scoped.Deferred)
	}
	r := &Report{ConfigPath: cfg.Path}
	r.evaluateDeferrals(p, func(Rule) bool { return true }, raw, true)
	if r.PendingDeferrals() != 3 || r.Deferred[0].Status != "open" {
		t.Fatalf("lost deferred work: %+v", r.Deferred)
	}
	text := FormatText(r, TextOptions{})
	for _, s := range []string{"orders.go:12", "Need hook tests", "[resolved]", "defer --clean", "[unverified]", "Need browser", "gofastr verify to recheck this public page", "WithSitemap"} {
		if !strings.Contains(text, s) {
			t.Errorf("missing %q in %s", s, text)
		}
	}
	if only := r.Only("testing/route-not-exercised"); len(only.Deferred) != 1 || only.PendingDeferrals() != 0 {
		t.Fatalf("wrong filtered report: %+v", only.Deferred)
	}
	writeTemp(t, dir, axecov.FileName, `{"version":99,"pages":{"/orders":["light"]}}`)
	broken := &Report{}
	broken.evaluateDeferrals(p, func(Rule) bool { return true }, raw, true)
	if broken.Passed() || broken.Deferred[2].Status != "unverified" {
		t.Fatal("unknown axe manifest version counted as proof")
	}
}
