package codeaudit

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
	_ "github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
)

func writeAppTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for rel, content := range files {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := files["go.mod"]; !ok {
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/sampleapp\n\ngo 1.26\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestRunSeparatesVerifyAndAuditLanesAndSupportsMoveBetweenThem(t *testing.T) {
	dir := writeAppTree(t, map[string]string{
		"main.go": `package main

import (
	"database/sql"
	"fmt"
	"net/http"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func wire(app *framework.App, r *router.Router, db *sql.DB, mgr *auth.Manager) {
	app.Use(auth.SessionMiddleware(mgr))
	app.Entity("invoices", entity.EntityConfig{
		Fields: []entity.Field{{Name: "tenant_id"}, {Name: "total"}},
		Scope:  &entity.ScopeConfig{MultiTenant: true},
	})
	r.Get("/customers", func(w http.ResponseWriter, req *http.Request) {
		_, _ = db.Query("SELECT id FROM notes")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		fmt.Fprint(w, "<!doctype html><html><body>hi</body></html>")
	})
	r.Get("/pricing", func(w http.ResponseWriter, req *http.Request) {})
}
`,
	})

	// 1. Default run: GOFASTR1905 (tenant middleware missing) lands in blocking verify lane;
	// GOFASTR2007/2009/1111 + Tier 1 S1 (unguarded /customers, unscoped SQL) land in advisory audit lane.
	g, err := Run(context.Background(), RunConfig{Root: dir})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !g.HasBlockingFailures() {
		t.Fatalf("expected blocking verify finding (GOFASTR1905), got %+v", g.VerifyFindings)
	}

	hasIn := func(list []CodeFinding, id string) bool {
		for _, f := range list {
			if f.RuleID == id {
				return true
			}
		}
		return false
	}
	if !hasIn(g.VerifyFindings, contracts.RuleTenantMisconfigured) {
		t.Fatalf("expected %s in VerifyFindings, got %+v", contracts.RuleTenantMisconfigured, g.VerifyFindings)
	}
	for _, wantAudit := range []string{
		contracts.RuleHandrolledHTMLPage,
		contracts.RuleHandrolledMiddleware,
		contracts.RuleMissingTests,
		"code.s1.unguarded_private_get",
		"code.s1.unscoped_tenant_query",
	} {
		if !hasIn(g.AuditFindings, wantAudit) {
			t.Errorf("expected %s in AuditFindings; got %+v", wantAudit, g.AuditFindings)
		}
	}
	// /pricing is clearly public and must NOT be flagged as private or escalated.
	for _, f := range g.AuditFindings {
		if strings.Contains(f.Summary, "/pricing") {
			t.Errorf("false positive on public route /pricing: %+v", f)
		}
	}

	// 2. Seamless lane movement: promote GOFASTR2007 to verify, demote GOFASTR1905 to audit.
	moved, err := Run(context.Background(), RunConfig{
		Root:    dir,
		Promote: []string{contracts.RuleHandrolledHTMLPage},
		Demote:  []string{contracts.RuleTenantMisconfigured},
	})
	if err != nil {
		t.Fatalf("Run with promote/demote: %v", err)
	}
	if !hasIn(moved.VerifyFindings, contracts.RuleHandrolledHTMLPage) {
		t.Fatalf("expected promoted GOFASTR2007 in VerifyFindings")
	}
	if hasIn(moved.VerifyFindings, contracts.RuleTenantMisconfigured) || !hasIn(moved.AuditFindings, contracts.RuleTenantMisconfigured) {
		t.Fatalf("expected demoted GOFASTR1905 moved from VerifyFindings to AuditFindings")
	}

	rep := FormatReport(moved)
	if !strings.Contains(rep, "Blocking Contract Errors") || !strings.Contains(rep, "Optional Best Practices & Recipe Nudges") {
		t.Fatalf("unexpected report formatting:\n%s", rep)
	}
}

func TestCodeAuditYAMLCustomRulesAndStrictRejection(t *testing.T) {
	dir := writeAppTree(t, map[string]string{
		"gofastr.settings.yml": `version: 1
code_audit:
  promote:
    - GOFASTR2007
  protected_route_prefixes:
    - /partner
  require_tests_for:
    - handlers/
  rules:
    - id: team.no_fmt_println
      kind: recipe
      files: ["handlers/**"]
      forbid_pattern: 'fmt\.Println\('
      recipe: batteries
      summary: "Use structured logging instead of fmt.Println"
      fix: "Use slog or battery/log."
`,
		"handlers/partner.go": `package handlers

import (
	"fmt"
	"net/http"

	"github.com/DonaldMurillo/gofastr/core/router"
)

func Mount(r *router.Router) {
	r.Get("/partner/webhooks", func(w http.ResponseWriter, req *http.Request) {
		fmt.Println("debug")
	})
}
`,
	})

	g, err := Run(context.Background(), RunConfig{Root: dir, DisableS1: true})
	if err != nil {
		t.Fatalf("Run with code_audit YAML: %v", err)
	}
	foundProtected, foundTests, foundPattern := false, false, false
	for _, f := range g.VerifyFindings {
		if f.RuleID == "custom.protected_route_prefix" {
			foundProtected = true
		}
		if f.RuleID == "custom.require_tests_for" {
			foundTests = true
		}
	}
	for _, f := range g.AuditFindings {
		if f.RuleID == "team.no_fmt_println" && f.Advisory {
			foundPattern = true
		}
	}
	if !foundProtected || !foundTests || !foundPattern {
		t.Fatalf("missing expected custom findings: protected=%t tests=%t pattern=%t (verify=%+v audit=%+v)",
			foundProtected, foundTests, foundPattern, g.VerifyFindings, g.AuditFindings)
	}

	// Unknown key rejected strictly.
	if _, err := ParseConfigYAML("bad.yml", []byte("code_audit:\n  mystery_key: true\n")); err == nil {
		t.Fatalf("expected unknown key in code_audit YAML to fail")
	}
}

func TestTier1EscalationAndBYOLLMVerifierRejectsHallucinations(t *testing.T) {
	dir := writeAppTree(t, map[string]string{
		"main.go": `package main

import (
	"net/http"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
)

func wire(app *framework.App, r *router.Router, mgr *auth.Manager) {
	app.Use(auth.SessionMiddleware(mgr))
	// Borderline route (/reports): p_private sits in [0.45, 0.78) -> ESCALATE!
	r.Get("/reports", func(w http.ResponseWriter, req *http.Request) {})
}
`,
		"main_test.go": `package main
import "testing"
func TestReports(t *testing.T) {}
`,
	})

	// Without BYO-LLM -> surfaces honest ESCALATE.
	gEsc, err := Run(context.Background(), RunConfig{Root: dir})
	if err != nil {
		t.Fatalf("Run without LLM: %v", err)
	}
	if len(gEsc.Escalations) != 1 {
		t.Fatalf("expected 1 borderline ESCALATE on /reports, got %+v", gEsc.Escalations)
	}
	realSlot := gEsc.Escalations[0].Slot

	// Mock Tier 2 BYO-LLM returning 1 valid RECIPE + 1 hallucinated slot + 1 unknown recipe.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message": map[string]any{
					"content": strings.Join([]string{
						"RECIPE: slot=" + realSlot + " recipe=auth reason=Reports route needs auth middleware fix=Guard /reports with auth.RequireAuth.",
						"RECIPE: slot=$ROUTE999 recipe=auth reason=Hallucinated route fix=Ignored.",
						"RECIPE: slot=" + realSlot + " recipe=fake-recipe reason=Hallucinated recipe fix=Ignored.",
					}, "\n"),
				},
			}},
		})
	}))
	defer srv.Close()

	gLLM, err := Run(context.Background(), RunConfig{
		Root:   dir,
		BYOLLM: BYOLLMConfig{Endpoint: srv.URL, Model: "mock-llm"},
	})
	if err != nil {
		t.Fatalf("Run with BYO-LLM: %v", err)
	}
	if len(gLLM.Escalations) != 0 {
		t.Fatalf("expected escalation to be settled by verified BYO-LLM decision, remaining=%+v", gLLM.Escalations)
	}
	verifiedCount := 0
	for _, f := range gLLM.AuditFindings {
		if f.Stage == StageBYOLLM {
			verifiedCount++
			if f.RecipeID != "auth" || f.SymbolSlot != realSlot {
				t.Fatalf("unexpected verified BYO-LLM finding: %+v", f)
			}
		}
	}
	if verifiedCount != 1 {
		t.Fatalf("expected exactly 1 verified BYO-LLM finding (2 hallucinations rejected), got %d", verifiedCount)
	}
}

func TestMatchRecipesLookup(t *testing.T) {
	if got := MatchRecipes("tenant isolation"); len(got) == 0 || got[0].ID != "multi-tenant" {
		t.Fatalf("expected multi-tenant recipe first for 'tenant isolation', got %+v", got)
	}
	if got := MatchRecipes("jwt session cookie"); len(got) == 0 || got[0].ID != "auth" {
		t.Fatalf("expected auth recipe for 'jwt session cookie', got %+v", got)
	}
	if got := MatchRecipes("all"); len(got) < 14 {
		t.Fatalf("expected full canonical recipe catalog (>=14), got %d", len(got))
	}
}

func TestDomainRecipesAndRawSQLInterpolation(t *testing.T) {
	for _, topic := range []string{"jobs", "webhook", "email", "upload", "sse", "sql"} {
		recs := MatchRecipes(topic)
		if len(recs) == 0 {
			t.Fatalf("MatchRecipes(%q) returned empty", topic)
		}
	}
	dir := writeAppTree(t, map[string]string{
		"main.go": `package main

import (
	"database/sql"
	"fmt"
)

func badQuery(db *sql.DB, name string) {
	_, _ = db.Query(fmt.Sprintf("SELECT id FROM orders WHERE name = '%s'", name))
}
`,
		"main_test.go": `package main
import "testing"
func TestBad(t *testing.T) {}
`,
	})
	g, err := Run(context.Background(), RunConfig{Root: dir})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	found := false
	for _, f := range g.AuditFindings {
		if f.RuleID == "code.s1.raw_sql_interpolation" && f.RecipeID == "raw-sql-hygiene" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected code.s1.raw_sql_interpolation finding, got %+v", g.AuditFindings)
	}
}
