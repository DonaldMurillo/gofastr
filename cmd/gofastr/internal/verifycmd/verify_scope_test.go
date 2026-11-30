package verifycmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/codegen"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

const twoFixableRules = `package main

import (
	"net/http"

	"github.com/DonaldMurillo/gofastr/core/router"
)

func wire(r *router.Router) {
	r.Handle("post", "/orders", nil)
}

func login(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: "sid", Value: "x"})
}
`

func TestVerifyRuleFixLeavesOtherFixableRules(t *testing.T) {
	dir := clitest.WriteModule(t, map[string]string{"main.go": twoFixableRules})
	out, _ := captureVerify(t, []string{"--root", dir, "--no-vet", "--rule", contracts.RuleNonUppercaseVerb, "--fix"})
	body, err := os.ReadFile(filepath.Join(dir, "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"POST"`) {
		t.Fatalf("the asked-for rule was not fixed:\n%s\n%s", out, body)
	}
	if strings.Contains(string(body), "HttpOnly") {
		t.Errorf("--rule %s also fixed the cookie:\n%s", contracts.RuleNonUppercaseVerb, body)
	}
}

func TestVerifyFixReportsTheReRun(t *testing.T) {
	dir := clitest.WriteModule(t, map[string]string{"main.go": twoFixableRules})
	out, code := captureVerify(t, []string{"--root", dir, "--no-vet", "--json", "--fix", "routing", "security"})
	var doc struct {
		Diagnostics []struct {
			Rule string `json:"rule"`
		} `json:"diagnostics"`
		Fixed []contracts.FixedDiagnostic `json:"fixed"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, out)
	}
	if len(doc.Fixed) != 2 {
		t.Fatalf("fixed = %+v, want both findings", doc.Fixed)
	}
	if len(doc.Diagnostics) != 0 || code != 0 {
		t.Errorf("the report after --fix still lists %+v (exit %d): it was not re-run", doc.Diagnostics, code)
	}
}

func TestVerifyJSONCarriesInfoNotices(t *testing.T) {
	stamped, err := codegen.Stamp("app.go", "package main\n", codegen.Marker{Generator: "app", Kind: codegen.KindScaffold})
	if err != nil {
		t.Fatal(err)
	}
	dir := clitest.WriteModule(t, map[string]string{"app.go": stamped})
	out, _ := captureVerify(t, []string{"--root", dir, "--no-vet", "--json"})
	var doc struct {
		Notices []string `json:"notices"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("stdout is not one JSON document: %v\n%s", err, out)
	}
	if !strings.Contains(strings.Join(doc.Notices, "\n"), "Generated files: scaffold app") {
		t.Errorf("notices = %q, want the generated-files count", doc.Notices)
	}
}

func TestParseVerifyArgsCapabilityBeatsADirectory(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("routing", 0o700); err != nil {
		t.Fatal(err)
	}
	opts, err := parseVerifyArgs([]string{"routing"})
	if err != nil {
		t.Fatal(err)
	}
	if opts.root != "." || len(opts.capabilities) != 1 {
		t.Errorf("root = %q, capabilities = %v; want the capability", opts.root, opts.capabilities)
	}
}

// Upper-casing the verb makes the two routes one, a finding only a fresh analysis after --fix can see.
func TestVerifyFixReportsFindingsTheFixCaused(t *testing.T) {
	dir := clitest.WriteModule(t, map[string]string{"main.go": `package main

import "github.com/DonaldMurillo/gofastr/core/router"

func wire(r *router.Router) {
	r.Handle("post", "/orders", nil)
	r.Handle("POST", "/orders", nil)
}
`})
	out, code := captureVerify(t, []string{"--root", dir, "--no-vet", "--json", "--fix", "routing"})
	var doc struct {
		Diagnostics []struct {
			Rule string `json:"rule"`
		} `json:"diagnostics"`
		Fixed []contracts.FixedDiagnostic `json:"fixed"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, out)
	}
	if len(doc.Fixed) != 1 || doc.Fixed[0].Rule != contracts.RuleNonUppercaseVerb {
		t.Fatalf("fixed = %+v, want the one %s finding", doc.Fixed, contracts.RuleNonUppercaseVerb)
	}
	if len(doc.Diagnostics) != 1 || doc.Diagnostics[0].Rule != contracts.RuleDuplicateRoute || code == 0 {
		t.Errorf("after --fix the report lists %+v (exit %d), want the %s the fix caused: it was not re-run", doc.Diagnostics, code, contracts.RuleDuplicateRoute)
	}
}
