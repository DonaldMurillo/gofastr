package verifycmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerifyAuditFlagTextAndJSON(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/verifyaudit\n\ngo 1.26\n",
		"main.go": `package main

import (
	"fmt"
	"net/http"
)

func handler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html")
	fmt.Fprint(w, "<!doctype html><html><body>Hi</body></html>")
}
`,
		"main_test.go": "package main\nimport \"testing\"\nfunc TestHandler(t *testing.T) {}\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Text mode: advisory GOFASTR2007 stays exit 0 while printing the code audit summary.
	out, code := captureVerify(t, []string{"--no-vet", "--audit", "--root", dir})
	if code != 0 {
		t.Fatalf("verify --audit exited %d, want 0 for advisory-only finding:\n%s", code, out)
	}
	if !strings.Contains(out, "GoFastr Code & Recipe Audit") || !strings.Contains(out, "GOFASTR2007") {
		t.Fatalf("expected code audit report with GOFASTR2007 in text output:\n%s", out)
	}

	// JSON mode: attaches "code_audit" object alongside verify diagnostics.
	jout, jcode := captureVerify(t, []string{"--no-vet", "--audit", "--json", "--root", dir})
	if jcode != 0 {
		t.Fatalf("verify --audit --json exited %d, want 0:\n%s", jcode, jout)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(jout), &parsed); err != nil {
		t.Fatalf("invalid JSON from verify --audit --json: %v\n%s", err, jout)
	}
	ca, ok := parsed["code_audit"].(map[string]any)
	if !ok {
		t.Fatalf("expected code_audit object in JSON output, got keys: %v", parsed)
	}
	if _, ok := ca["audit_findings"]; !ok {
		t.Fatalf("expected audit_findings inside code_audit JSON: %v", ca)
	}

	// --report --audit prints the code audit section in non-JSON mode.
	rout, rcode := captureVerify(t, []string{"--no-vet", "--report", "--audit", "--root", dir})
	if rcode != 0 {
		t.Fatalf("verify --report --audit exited %d, want 0:\n%s", rcode, rout)
	}
	if !strings.Contains(rout, "GoFastr Code & Recipe Audit") {
		t.Fatalf("expected code audit output with --report --audit:\n%s", rout)
	}

	// --sarif --audit also prints the code audit section in non-JSON mode.
	sarifPath := filepath.Join(dir, "verify.sarif")
	sout, scode := captureVerify(t, []string{"--no-vet", "--sarif", sarifPath, "--audit", "--root", dir})
	if scode != 0 {
		t.Fatalf("verify --sarif --audit exited %d, want 0:\n%s", scode, sout)
	}
	if !strings.Contains(sout, "GoFastr Code & Recipe Audit") {
		t.Fatalf("expected code audit output with --sarif --audit:\n%s", sout)
	}
}

func TestVerifyAuditLocalModelFallback(t *testing.T) {
	dir := writeVerifyAuditFixture(t)
	model := filepath.Join(dir, "broken.gguf")
	if err := os.WriteFile(model, []byte("invalid model"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "query.go"), []byte(`package main
import "database/sql"
func query(db *sql.DB, id string) { db.Query("SELECT name FROM users WHERE id=" + id) }
`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, spec := range []string{model, "off"} {
		t.Setenv("GOFASTR_CODE_AUDIT_MODEL", spec)
		out, code := captureVerify(t, []string{"--no-vet", "--audit", "--json", "--root", dir})
		if code != 0 {
			t.Fatalf("verify --audit exit %d: %s", code, out)
		}
		neural, local := auditStages(t, out)
		if neural != (spec == model) || !local || !strings.Contains(out, "code.s1.raw_sql_interpolation") {
			t.Fatalf("model %q: expected local SQL check and fallback only with broken model: %s", spec, out)
		}
	}
}

// auditStages reports which audit stages ran, and fails unless a model stage fell back from broken.gguf.
func auditStages(t *testing.T, out string) (neural, local bool) {
	t.Helper()
	var result struct {
		Audit struct {
			Traces []struct{ Stage, Model, Decision string }
		} `json:"code_audit"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("verify --audit JSON: %v: %s", err, out)
	}
	for _, tr := range result.Audit.Traces {
		local = local || tr.Stage == "calibrated_s1"
		if tr.Stage != "neural_gguf" {
			continue
		}
		neural = true
		if tr.Model != "gguf:broken" || tr.Decision != "FALLBACK(error)" {
			t.Fatalf("unexpected model trace: %+v", tr)
		}
	}
	return neural, local
}

func writeVerifyAuditFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/verifyauditcfg\n\ngo 1.26\n",
		"main.go": `package main

import (
	"fmt"
	"net/http"
)

func handler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html")
	fmt.Fprint(w, "<!doctype html><html><body>Hi</body></html>")
}
`,
		"main_test.go": "package main\nimport \"testing\"\nfunc TestHandler(t *testing.T) {}\n",
		"ci.yml": `contracts:
  rules:
    GOFASTR2007: error
`,
		"bad-audit.yml": `code_audit:
  rules:
    - id: custom.bad_regex
      forbid_pattern: "["
`,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestVerifyAuditHonorsRuleFilterAndConfig(t *testing.T) {
	dir := writeVerifyAuditFixture(t)

	out, code := captureVerify(t, []string{"--no-vet", "--audit", "--rule", "GOFASTR1005", "--root", dir})
	if code != 0 {
		t.Fatalf("verify --audit --rule GOFASTR1005 exited %d, want 0:\n%s", code, out)
	}
	if strings.Contains(out, "GOFASTR2007") {
		t.Fatalf("expected --rule GOFASTR1005 to filter GOFASTR2007 out of attached audit:\n%s", out)
	}

	cfgOut, cfgCode := captureVerify(t, []string{"--no-vet", "--audit", "--json", "--config", filepath.Join(dir, "ci.yml"), "--root", dir})
	if cfgCode != 1 {
		t.Fatalf("verify --config ci.yml --audit exited %d, want 1:\n%s", cfgCode, cfgOut)
	}
	var cfgParsed struct {
		CodeAudit struct {
			VerifyFindings []struct {
				RuleID string `json:"rule_id"`
			} `json:"verify_findings"`
		} `json:"code_audit"`
	}
	if err := json.Unmarshal([]byte(cfgOut), &cfgParsed); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, cfgOut)
	}
	for _, f := range cfgParsed.CodeAudit.VerifyFindings {
		if f.RuleID == "GOFASTR2007" {
			return
		}
	}
	t.Fatalf("expected GOFASTR2007 in code_audit.verify_findings under ci.yml, got %+v", cfgParsed.CodeAudit)
}

func TestVerifyAuditFailsOnBadAuditConfig(t *testing.T) {
	dir := writeVerifyAuditFixture(t)
	bad := filepath.Join(dir, "bad-audit.yml")
	out, code := captureVerify(t, []string{"--no-vet", "--audit", "--json", "--config", bad, "--root", dir})
	if code != 2 {
		t.Fatalf("verify --audit with a broken code_audit rule exited %d, want 2:\n%s", code, out)
	}
	if !json.Valid([]byte(out)) || !strings.Contains(out, "code_audit.rules[0].forbid_pattern") {
		t.Fatalf("the error is not one JSON document naming the bad key:\n%s", out)
	}
}

func TestVerifyAuditFailsOnBlockingFinding(t *testing.T) {
	dir := writeVerifyAuditFixture(t)
	routes := `package main

import (
	"net/http"

	"github.com/DonaldMurillo/gofastr/core/router"
)

func mount(r *router.Router) {
	r.Get("/partner/invoices", http.HandlerFunc(handler))
}
`
	settings := "code_audit:\n  protected_route_prefixes: [/partner]\n"
	for name, content := range map[string]string{"routes.go": routes, "gofastr.settings.yml": settings} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if out, code := captureVerify(t, []string{"--no-vet", "--root", dir}); code != 0 {
		t.Fatalf("verify without --audit exited %d, want 0:\n%s", code, out)
	}
	for _, flags := range [][]string{nil, {"--report"}, {"--json"}, {"--sarif", filepath.Join(dir, "v.sarif")}} {
		args := append([]string{"--no-vet", "--audit", "--root", dir}, flags...)
		out, code := captureVerify(t, args)
		if !strings.Contains(out, "custom.protected_route_prefix") {
			t.Fatalf("%v: the open /partner route is not reported:\n%s", flags, out)
		}
		if code != 1 {
			t.Errorf("%v: exit %d with a blocking audit finding, want 1", flags, code)
		}
		if strings.Contains(out, "Contracts verified.") || strings.Contains(out, `"passed": true`) {
			t.Errorf("%v: the output claims a pass:\n%s", flags, out)
		}
	}
}

func TestVerifyRefusesBaselineWriteWithAudit(t *testing.T) {
	dir := writeVerifyAuditFixture(t)
	if err := (verifyOptions{baselineWrite: true, audit: true}).conflict(); err == nil || !strings.Contains(err.Error(), "--baseline-write and --audit cannot be combined") {
		t.Fatalf("expected conflict error for --baseline-write --audit, got %v", err)
	}
	_, code := captureVerify(t, []string{"--no-vet", "--baseline-write", "--audit", "--root", dir})
	if code != 2 {
		t.Fatalf("verify --baseline-write --audit exited %d, want 2", code)
	}
}

func TestVerifyAuditSelectedConfigIgnoresDefaultSettingsOverrides(t *testing.T) {
	dir := writeVerifyAuditFixture(t)
	// Default gofastr.settings.yml promotes GOFASTR2007 to error, while alt.yml keeps default advisory severity.
	if err := os.WriteFile(filepath.Join(dir, "gofastr.settings.yml"), []byte("contracts:\n  rules:\n    GOFASTR2007: error\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	altCfg := filepath.Join(dir, "alt.yml")
	if err := os.WriteFile(altCfg, []byte("contracts:\n  fail_on: error\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, code := captureVerify(t, []string{"--no-vet", "--audit", "--json", "--config", altCfg, "--root", dir})
	if code != 0 {
		t.Fatalf("verify --config alt.yml --audit exited %d, want 0:\n%s", code, out)
	}
	var parsed struct {
		CodeAudit struct {
			VerifyFindings []struct {
				RuleID string `json:"rule_id"`
			} `json:"verify_findings"`
			AuditFindings []struct {
				RuleID string `json:"rule_id"`
			} `json:"audit_findings"`
		} `json:"code_audit"`
	}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out)
	}
	for _, f := range parsed.CodeAudit.VerifyFindings {
		if f.RuleID == "GOFASTR2007" {
			t.Fatalf("GOFASTR2007 leaked from default gofastr.settings.yml into verify_findings under --config alt.yml")
		}
	}
	for _, f := range parsed.CodeAudit.AuditFindings {
		if f.RuleID == "GOFASTR2007" {
			return
		}
	}
	t.Fatalf("expected GOFASTR2007 in audit_findings under alt.yml, got %+v", parsed.CodeAudit)
}

func TestVerifyAuditPreservesFailOnInfo(t *testing.T) {
	dir := writeVerifyAuditFixture(t)
	infoCfg := filepath.Join(dir, "fail-info.yml")
	if err := os.WriteFile(infoCfg, []byte("contracts:\n  fail_on: info\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, code := captureVerify(t, []string{"--no-vet", "--audit", "--json", "--config", infoCfg, "--root", dir})
	if code != 1 {
		t.Fatalf("verify --config fail-info.yml --audit exited %d, want 1:\n%s", code, out)
	}
	var parsed struct {
		CodeAudit struct {
			VerifyFindings []struct {
				RuleID string `json:"rule_id"`
			} `json:"verify_findings"`
			AuditFindings []struct {
				RuleID string `json:"rule_id"`
			} `json:"audit_findings"`
		} `json:"code_audit"`
	}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out)
	}
	for _, f := range parsed.CodeAudit.AuditFindings {
		if f.RuleID == "GOFASTR2007" {
			t.Fatalf("GOFASTR2007 placed in non-blocking audit_findings under fail_on: info: %+v", parsed.CodeAudit)
		}
	}
	for _, f := range parsed.CodeAudit.VerifyFindings {
		if f.RuleID == "GOFASTR2007" {
			return
		}
	}
	t.Fatalf("expected GOFASTR2007 in code_audit.verify_findings under fail_on: info, got %+v", parsed.CodeAudit)
}

func TestVerifyAuditHonorsBaselineAndAnalyzerFilter(t *testing.T) {
	dir := writeVerifyAuditFixture(t)
	ciCfg := filepath.Join(dir, "ci.yml")
	basePath := filepath.Join(dir, "baseline.json")

	if out, code := captureVerify(t, []string{"--no-vet", "--config", ciCfg, "--baseline-write", "--baseline", basePath, "--root", dir}); code != 0 {
		t.Fatalf("baseline-write exited %d, want 0:\n%s", code, out)
	}

	assertNoRule := func(label, raw string, ruleID string) {
		t.Helper()
		var parsed struct {
			CodeAudit struct {
				VerifyFindings []struct {
					RuleID string `json:"rule_id"`
				} `json:"verify_findings"`
				AuditFindings []struct {
					RuleID string `json:"rule_id"`
				} `json:"audit_findings"`
			} `json:"code_audit"`
		}
		if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
			t.Fatalf("%s: invalid JSON: %v\n%s", label, err, raw)
		}
		for _, f := range append(parsed.CodeAudit.VerifyFindings, parsed.CodeAudit.AuditFindings...) {
			if f.RuleID == ruleID {
				t.Fatalf("%s: unexpected %s in code_audit findings: %+v", label, ruleID, parsed.CodeAudit)
			}
		}
	}

	baseOut, baseCode := captureVerify(t, []string{"--no-vet", "--audit", "--json", "--config", ciCfg, "--baseline", basePath, "--root", dir})
	if baseCode != 0 {
		t.Fatalf("verify --audit with baseline exited %d, want 0:\n%s", baseCode, baseOut)
	}
	assertNoRule("baseline", baseOut, "GOFASTR2007")

	anOut, anCode := captureVerify(t, []string{"--no-vet", "--audit", "--json", "--analyzer", "security", "--root", dir})
	if anCode != 0 {
		t.Fatalf("verify --audit --analyzer security exited %d, want 0:\n%s", anCode, anOut)
	}
	assertNoRule("analyzer=security", anOut, "GOFASTR2007")
}
