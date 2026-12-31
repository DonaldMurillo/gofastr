package codeaudit

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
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

func hasCodeFinding(list []CodeFinding, id string) bool {
	for _, f := range list {
		if f.RuleID == id {
			return true
		}
	}
	return false
}

func assertAuditContainsAll(t *testing.T, list []CodeFinding, ruleIDs []string) {
	t.Helper()
	for _, want := range ruleIDs {
		if !hasCodeFinding(list, want) {
			t.Errorf("expected %s in AuditFindings; got %+v", want, list)
		}
	}
}

func assertNoFindingSummaryContains(t *testing.T, list []CodeFinding, substr string) {
	t.Helper()
	for _, f := range list {
		if strings.Contains(f.Summary, substr) {
			t.Errorf("false positive on %s: %+v", substr, f)
		}
	}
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

	g, err := Run(context.Background(), RunConfig{Root: dir})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !g.HasBlockingFailures() || !hasCodeFinding(g.VerifyFindings, contracts.RuleTenantMisconfigured) {
		t.Fatalf("expected %s in VerifyFindings, got %+v", contracts.RuleTenantMisconfigured, g.VerifyFindings)
	}
	assertAuditContainsAll(t, g.AuditFindings, []string{
		contracts.RuleHandrolledHTMLPage,
		contracts.RuleHandrolledMiddleware,
		contracts.RuleMissingTests,
		"code.s1.unguarded_private_get",
		"code.s1.unscoped_tenant_query",
	})
	assertNoFindingSummaryContains(t, g.AuditFindings, "/pricing")

	moved, err := Run(context.Background(), RunConfig{
		Root:    dir,
		Promote: []string{contracts.RuleHandrolledHTMLPage},
		Demote:  []string{contracts.RuleTenantMisconfigured},
	})
	if err != nil {
		t.Fatalf("Run with promote/demote: %v", err)
	}
	if !hasCodeFinding(moved.VerifyFindings, contracts.RuleHandrolledHTMLPage) {
		t.Fatalf("expected promoted GOFASTR2007 in VerifyFindings")
	}
	if hasCodeFinding(moved.VerifyFindings, contracts.RuleTenantMisconfigured) || !hasCodeFinding(moved.AuditFindings, contracts.RuleTenantMisconfigured) {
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
	foundProtected := hasCodeFinding(g.VerifyFindings, "custom.protected_route_prefix")
	foundTests := hasCodeFinding(g.VerifyFindings, "custom.require_tests_for")
	foundPattern := false
	for _, f := range g.AuditFindings {
		if f.RuleID == "team.no_fmt_println" && f.Advisory {
			foundPattern = true
		}
	}
	if !foundProtected || !foundTests || !foundPattern {
		t.Fatalf("missing expected custom findings: protected=%t tests=%t pattern=%t (verify=%+v audit=%+v)",
			foundProtected, foundTests, foundPattern, g.VerifyFindings, g.AuditFindings)
	}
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
	r.Get("/reports", func(w http.ResponseWriter, req *http.Request) {})
}
`,
		"main_test.go": `package main
import "testing"
func TestReports(t *testing.T) {}
`,
	})

	gEsc, err := Run(context.Background(), RunConfig{Root: dir})
	if err != nil {
		t.Fatalf("Run without LLM: %v", err)
	}
	if len(gEsc.Escalations) != 1 {
		t.Fatalf("expected 1 borderline ESCALATE on /reports, got %+v", gEsc.Escalations)
	}
	realSlot := gEsc.Escalations[0].Slot

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "stop",
				"message": map[string]any{
					"content": strings.Join([]string{
						"RECIPE: slot=" + realSlot + " recipe=auth reason=Reports route needs auth middleware fix=Guard /reports with auth.RequireSession().",
						"RECIPE: slot=$ROUTE999 recipe=auth reason=Hallucinated route fix=Ignored.",
						"RECIPE: slot=" + realSlot + " recipe=fake-recipe reason=Hallucinated recipe fix=Ignored.",
						"HYGIENE: slot=$FILE0 rule=code.llm.scope reason=Non-escalated file slot fix=Ignored.",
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
	catalogLen := len(CanonicalRecipes())
	cases := []struct {
		topic   string
		wantIDs []string
	}{
		{"jobs", []string{"background-jobs"}},
		{"webhook", []string{"background-jobs", "webhooks"}},
		{"email", []string{"background-jobs", "email"}},
		{"upload", []string{"uploads-storage"}},
		{"sse", []string{"realtime-polling"}},
		{"sql", []string{"entities-crud", "raw-sql-hygiene"}},
	}
	for _, tc := range cases {
		recs := MatchRecipes(tc.topic)
		if len(recs) >= catalogLen {
			t.Fatalf("MatchRecipes(%q) fell back to full catalog (%d recipes)", tc.topic, len(recs))
		}
		gotIDs := make([]string, len(recs))
		for i, r := range recs {
			gotIDs[i] = r.ID
		}
		if !slices.Equal(gotIDs, tc.wantIDs) {
			t.Fatalf("MatchRecipes(%q) = %v, want %v", tc.topic, gotIDs, tc.wantIDs)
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

func TestLaneOverridesRejectOverlapAndCanonicalizeIDs(t *testing.T) {
	if _, err := ParseConfigYAML("overlap.yml", []byte("code_audit:\n  promote: [gofastr2007]\n  demote: [GOFASTR2007]\n")); err == nil {
		t.Fatal("expected ParseConfigYAML to reject overlapping promote/demote rules")
	}

	dir := writeAppTree(t, map[string]string{
		"main.go": `package main

import (
	"fmt"
	"net/http"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func wire(app *framework.App, r *router.Router) {
	app.Entity("invoices", entity.EntityConfig{
		Fields: []entity.Field{{Name: "tenant_id"}},
		Scope:  &entity.ScopeConfig{MultiTenant: true},
	})
	r.Get("/home", func(w http.ResponseWriter, req *http.Request) {
		fmt.Fprint(w, "<!doctype html><html><body>hi</body></html>")
	})
}
`,
	})

	g, err := Run(context.Background(), RunConfig{
		Root:      dir,
		DisableS1: true,
		Promote:   []string{"gofastr2007"},
		Demote:    []string{"gofastr1905"},
	})
	if err != nil {
		t.Fatalf("Run with lowercase promote/demote: %v", err)
	}
	if !hasCodeFinding(g.VerifyFindings, contracts.RuleHandrolledHTMLPage) {
		t.Fatalf("expected lowercase promoted GOFASTR2007 in VerifyFindings, got %+v", g.VerifyFindings)
	}
	if hasCodeFinding(g.VerifyFindings, contracts.RuleTenantMisconfigured) || !hasCodeFinding(g.AuditFindings, contracts.RuleTenantMisconfigured) {
		t.Fatalf("expected lowercase demoted GOFASTR1905 in AuditFindings")
	}
}

func TestBYOLLMRejectsTruncatedAndInsecureAPIKeyTransport(t *testing.T) {
	mask := &CodeMask{
		Routes: map[string]analyzers.Route{"$ROUTE0": {Method: "GET", Pattern: "/reports", File: "main.go", Line: 10}},
	}
	escs := []CodeEscalation{{Slot: "$ROUTE0", File: "main.go", Line: 10, Target: "GET /reports", Reason: "borderline"}}

	truncSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "length",
				"message":       map[string]any{"content": "PASS: slot=$ROUTE0 reason=truncated"},
			}},
		})
	}))
	defer truncSrv.Close()

	findings, rem, tr := EscalateBorderlineToBYOLLM(context.Background(), BYOLLMConfig{
		Endpoint: truncSrv.URL,
		Model:    "mock",
	}, escs, mask)
	if len(findings) != 0 || len(rem) != 1 || tr.Decision != "ERROR" {
		t.Fatalf("expected truncated LLM response to retain escalation, findings=%+v rem=%+v trace=%+v", findings, rem, tr)
	}

	httpHits := 0
	cleartextSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpHits++
		w.WriteHeader(http.StatusOK)
	}))
	defer cleartextSrv.Close()

	_, remKey, trKey := EscalateBorderlineToBYOLLM(context.Background(), BYOLLMConfig{
		Endpoint: cleartextSrv.URL,
		Model:    "mock",
		APIKey:   "test-placeholder-token", // not-a-secret: synthetic test fixture
	}, escs, mask)
	if httpHits != 0 || len(remKey) != 1 || trKey.Decision != "ERROR" {
		t.Fatalf("expected HTTP endpoint with APIKey to be rejected before dialing, hits=%d rem=%+v trace=%+v", httpHits, remKey, trKey)
	}

	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, cleartextSrv.URL, http.StatusFound)
	}))
	defer tlsSrv.Close()

	_, remRedir, trRedir := EscalateBorderlineToBYOLLM(context.Background(), BYOLLMConfig{
		Endpoint: tlsSrv.URL,
		Model:    "mock",
		APIKey:   "test-placeholder-token", // not-a-secret: synthetic test fixture
		Client:   tlsSrv.Client(),
	}, escs, mask)
	if httpHits != 0 || len(remRedir) != 1 || trRedir.Decision != "ERROR" {
		t.Fatalf("expected HTTPS->HTTP redirect with APIKey to be refused, hits=%d rem=%+v trace=%+v", httpHits, remRedir, trRedir)
	}
}

func TestBaselineSuppressionDoesNotReviveS1RouteFindings(t *testing.T) {
	dir := writeAppTree(t, map[string]string{
		"main.go": `package main

import (
	"net/http"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
)

func wire(app *framework.App, authMgr *auth.Manager, r *router.Router) {
	app.Use(auth.SessionMiddleware(authMgr))
	r.Get("/admin/users", func(w http.ResponseWriter, req *http.Request) {})
}
`,
		"main_test.go": "package main\nimport \"testing\"\nfunc TestWire(t *testing.T) {}\n",
	})

	cfg := contracts.DefaultConfig()
	cfg.FailOn = contracts.SeverityWarn
	pass, err := contracts.NewPass(dir, cfg)
	if err != nil {
		t.Fatalf("NewPass: %v", err)
	}
	rep, err := contracts.Run(pass, contracts.RunOptions{})
	if err != nil {
		t.Fatalf("contracts.Run: %v", err)
	}
	basePath := filepath.Join(dir, contracts.BaselineFileName)
	if err := contracts.WriteBaseline(basePath, contracts.NewBaseline(rep, time.Now(), "test")); err != nil {
		t.Fatalf("WriteBaseline: %v", err)
	}

	g, err := Run(context.Background(), RunConfig{
		Root:         dir,
		Strict:       true,
		BaselinePath: basePath,
	})
	if err != nil {
		t.Fatalf("Run with baseline: %v", err)
	}
	if hasCodeFinding(g.VerifyFindings, contracts.RuleUnguardedSensitiveGet) || hasCodeFinding(g.AuditFindings, contracts.RuleUnguardedSensitiveGet) {
		t.Fatalf("baselined GOFASTR1906 should stay suppressed: verify=%+v audit=%+v", g.VerifyFindings, g.AuditFindings)
	}
	if hasCodeFinding(g.VerifyFindings, "code.s1.unguarded_private_get") || hasCodeFinding(g.AuditFindings, "code.s1.unguarded_private_get") {
		t.Fatalf("baselined GOFASTR1906 must not be revived by S1: verify=%+v audit=%+v", g.VerifyFindings, g.AuditFindings)
	}
	if len(g.Escalations) != 0 {
		t.Fatalf("baselined GOFASTR1906 must not produce S1 escalations, got %+v", g.Escalations)
	}
}

func TestSQLFindingLocations(t *testing.T) {
	dir := writeAppTree(t, map[string]string{"queries.go": `package main
import "database/sql"
import "github.com/DonaldMurillo/gofastr/framework"; import q "github.com/DonaldMurillo/gofastr/core/query"
func wire(app *framework.App, db *sql.DB, table string) {
	app.Entity("notes", framework.EntityConfig{Scope:&framework.ScopeConfig{MultiTenant:true}})
	db.Query("SELECT id FROM notes")
	db.Query("SELECT id FROM " + table)
	db.Query("SELECT id FROM notes WHERE tenant_id=?", 1)
	db.QueryRow("SELECT title FROM notes")
	db.Exec("UPDATE " + table + " SET title = ?", "test")
	db.Exec("UPDATE " + q.QuoteFolded(table) + " SET title = ?", "test")
	db.Exec("UPDATE " + q.QuoteIdent(table) + " SET title = 'x' WHERE id = " + q.QuoteIdent(table))
	db.Exec("UPDATE notes SET title = '" + q.QuoteIdent(table) + "'")
	db.Exec("UPDATE " + formatter.QuoteIdent(table) + " SET title = ?", "test")
}
`})
	for _, aud := range []NeuralCodeAuditor{
		nil,
		&stubNeuralAuditor{name: "gguf", reply: "PASS: batch clean"},
		&stubNeuralAuditor{name: "gguf", reply: "HYGIENE: slot=$FILE0 rule=code.s1.raw_sql_interpolation reason=file signal"},
	} {
		g, err := Run(context.Background(), RunConfig{Root: dir, NeuralAuditor: aud})
		if err != nil {
			t.Fatal(err)
		}
		got := map[string][]int{}
		for _, f := range g.AuditFindings {
			if f.File == "queries.go" {
				got[f.RuleID] = append(got[f.RuleID], f.Line)
			}
		}
		for id, want := range map[string][]int{"code.s1.unscoped_tenant_query": {6, 9}, "code.s1.raw_sql_interpolation": {7, 10, 13, 14}} {
			if !slices.Equal(got[id], want) {
				t.Errorf("%T: %s lines = %v, want %v", aud, id, got[id], want)
			}
		}
	}
}

// Map order must not reach the report, the JSON or the model's prompt.
func TestS1RouteOrderIsStable(t *testing.T) {
	mask := &CodeMask{Routes: map[string]analyzers.Route{}}
	for i := range 12 {
		mask.Routes[fmt.Sprintf("$ROUTE%d", i)] = analyzers.Route{Method: "GET", Pattern: fmt.Sprintf("/reports/%d", i)}
	}
	_, first := evalBorderlineRoutes(mask, true, false, nil, nil)
	if len(first) != 12 {
		t.Fatalf("escalations = %d, want 12", len(first))
	}
	for range 20 {
		if _, again := evalBorderlineRoutes(mask, true, false, nil, nil); !reflect.DeepEqual(first, again) {
			t.Fatalf("order changed between runs:\n%+v\n%+v", first, again)
		}
	}
}

// Two files with the same number of html calls: the same one is named each run.
func TestDensestHTMLFileTieIsStable(t *testing.T) {
	files := map[string]string{}
	for i := range 8 {
		files[fmt.Sprintf("page%d.go", i)] = "package main\n\n// html. html. html.\n"
	}
	p, err := contracts.NewPass(writeAppTree(t, files), nil)
	if err != nil {
		t.Fatal(err)
	}
	mask := BuildCodeMask(p)
	first, _ := densestHTMLFileSlot(p, mask, nil)
	for range 20 {
		if again, _ := densestHTMLFileSlot(p, mask, nil); again != first {
			t.Fatalf("the tie went to %s, then to %s", first, again)
		}
	}
}

func TestRunReportsAnAnalyzerThatDidNotRun(t *testing.T) {
	t.Setenv(contracts.AllowCommandsEnv, "")
	dir := writeAppTree(t, map[string]string{
		"main.go":              "package main\n\nfunc main() {}\n",
		"gofastr.settings.yml": "contracts:\n  complexity:\n    command: [\"gocognit\"]\n",
	})
	g, err := Run(context.Background(), RunConfig{Root: dir})
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Errors) != 1 || !g.HasBlockingFailures() {
		t.Errorf("errors %q, blocking %t, want the refused analyzer to block", g.Errors, g.HasBlockingFailures())
	}
	report := FormatReport(g)
	if strings.Contains(report, "Clean:") || !strings.Contains(report, "Set "+contracts.AllowCommandsEnv+"=1") {
		t.Errorf("report hides the refused analyzer:\n%s", report)
	}
}

func TestReportSaysLLMReviewFailed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad key", http.StatusUnauthorized)
	}))
	defer srv.Close()
	esc := []CodeEscalation{{Slot: "$ROUTE0", File: "main.go", Line: 3, Target: "GET /reports", Reason: "no guard found"}}
	_, left, trace := EscalateBorderlineToBYOLLM(context.Background(), BYOLLMConfig{Endpoint: srv.URL, Model: "m"}, esc, &CodeMask{})
	report := FormatReport(&CodeGraph{Escalations: left, Traces: []CodeTrace{trace}})
	if !strings.Contains(report, "LLM review failed") || !strings.Contains(report, "401") {
		t.Fatalf("the report does not say the LLM request failed:\n%s", report)
	}
	if report := FormatReport(&CodeGraph{Escalations: esc}); strings.Contains(report, "LLM review failed") {
		t.Fatalf("a run with no LLM claims a failed review:\n%s", report)
	}
}
