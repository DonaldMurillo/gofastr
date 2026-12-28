package verifycmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core/settings"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

const deferRoutes = `package main
import "github.com/DonaldMurillo/gofastr/core/router"
func wire(r *router.Router){
 r.Handle("GET","/orders",nil)
 r.Handle("GET","/other",nil)
}
`

func TestDeferredExactRuleAndBaseline(t *testing.T) {
	dir := clitest.WriteModule(t, map[string]string{
		"main.go": deferRoutes, "main_test.go": "package main\nconst path=\"/unrelated\"\n",
		settings.FileName: `contracts:
  rules:
    GOFASTR1003: error
  defer:
    - rule: routing/untested-route
      route: "GET /orders"
      reason: Test client pending
`,
		contracts.BaselineFileName: `{"schema":1,"counts":{"GOFASTR1003":{"main.go":1}}}`,
	})
	out, code := captureVerify(t, []string{"--root", dir, "--no-vet", "--strict", "--json"})
	var doc struct {
		Deferred    []contracts.DeferredRequirement
		Diagnostics []contracts.Diagnostic
		Baselined   int
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err)
	}
	if code != 1 || len(doc.Deferred) != 1 || doc.Deferred[0].Status != "open" || doc.Deferred[0].Location == "" || doc.Baselined != 0 {
		t.Fatalf("must reserve the deferred slot: %s", out)
	}
	if len(doc.Diagnostics) == 0 || doc.Diagnostics[0].Evidence["pattern"] != "/other" {
		t.Fatalf("other route escaped: %s", out)
	}
	if err := os.WriteFile(filepath.Join(dir, "main_test.go"), []byte("package main\nconst path=\"/other\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	out, code = captureVerify(t, []string{"--root", dir, "--no-vet", "--strict"})
	if code != 0 || !strings.Contains(out, "Test client pending") || !strings.Contains(out, "1 blocking production") {
		t.Fatalf("strict verify should report the obligation and pass: %d %s", code, out)
	}
	out, code = captureVerify(t, []string{"--root", dir, "--deferred", "--json"})
	if code != 0 || !strings.Contains(out, `"pending":1`) {
		t.Fatalf("deferred list: %d %s", code, out)
	}
	_, code = captureVerify(t, []string{"--root", dir, "--no-vet", "--strict", "--baseline-write"})
	b, err := contracts.ReadBaseline(filepath.Join(dir, contracts.BaselineFileName))
	if err != nil || code != 0 || b == nil || b.Total() != 0 {
		t.Fatalf("baseline absorbed a deferral: %v %+v", err, b)
	}
}

func TestDeferRejectsInvalidWithoutChangingSettings(t *testing.T) {
	const original = "contracts:\n  strict: true\n"
	dir := clitest.WriteModule(t, map[string]string{settings.FileName: original})
	for _, args := range [][]string{
		{"GOFASTR1401", "--route", "GET /orders", "--reason", "later"},
		{"GOFASTR1902", "--route", "POST /orders", "--reason", "later"},
		{"GOFASTR9999", "--route", "GET /orders", "--reason", "later"},
		{"GOFASTR1101", "--route", "GET /*", "--reason", "later"},
		{"GOFASTR1101", "--route", "/orders", "--reason", "later"},
		{"GOFASTR1101", "--entity", "orders", "--reason", "later"},
		{"GOFASTR1101", "--route", "GET /orders", "--reason", "  "},
		{"GOFASTR1101", "--route", "GET /orders", "--reason", "a\nb"},
		{"GOFASTR1101", "--route", "GET /orders", "--role", "user", "--reason", "later"},
		{"GOFASTR1101", "--route", "GET /orders", "--reason", "--clean"},
		{"GOFASTR1101", "--route", "GET /orders", "--reason", "one", "--reason", "two"},
		{"--clean", "--list"},
	} {
		if err := runDefer(append(args, "--root", dir)); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, settings.FileName))
	if err != nil || string(data) != original {
		t.Fatalf("settings changed: %s %v", data, err)
	}
}

func TestDeferEditAndClean(t *testing.T) {
	t.Setenv("GOFASTR_SEMANTIC_COVERAGE_DIR", "")
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", "")
	for _, initial := range []string{"", "contracts:\n", "contracts:\n    defer: [] # keep\n", "version: 1\r\ncontracts:\r\n  # keep\r\n  strict: true\r\ncodegen:\r\n  out: hello\r\n"} {
		t.Run(initial, func(t *testing.T) {
			dir := clitest.WriteModule(t, map[string]string{"main.go": deferRoutes, "main_test.go": "package main\nconst url=\"/orders\"\n"})
			path := filepath.Join(dir, settings.FileName)
			if initial != "" {
				if err := os.WriteFile(path, []byte(initial), 0600); err != nil {
					t.Fatal(err)
				}
			}
			run := func(args ...string) {
				t.Helper()
				if err := runDefer(append(args, "--root", dir)); err != nil {
					t.Fatal(err)
				}
			}
			run("GOFASTR1003", "--route", "GET /orders", "--reason", "quote \" and # comment")
			if err := runDefer([]string{"routing/untested-route", "--route", "GET /orders", "--reason", "duplicate", "--root", dir}); err == nil {
				t.Fatal("duplicate via slug")
			}
			run("--clean")
			cfg, err := contracts.LoadConfig(dir, "")
			if err != nil || len(cfg.Deferrals) != 0 {
				t.Fatalf("cleanup: %+v %v", cfg, err)
			}
			run("GOFASTR1101", "--route", "GET /orders", "--reason", "integration tests")
			run("seo/missing-canonical", "--route", "/pricing", "--reason", "domain")
			run("GOFASTR1003", "--route", "GET /orders", "--reason", "tests")
			run("--clean")
			cfg, err = contracts.LoadConfig(dir, "")
			if err != nil || len(cfg.Deferrals) != 2 || cfg.Deferrals[0].RuleID != "GOFASTR1101" || cfg.Deferrals[1].RuleID != contracts.RuleSEOCanonical {
				t.Fatalf("unverified requirement lost: %+v %v", cfg, err)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(initial, "# keep") && !strings.Contains(string(data), "# keep") {
				t.Fatalf("comment lost: %s", data)
			}
			if strings.Contains(initial, "codegen:") && !strings.HasSuffix(string(data), "  strict: true\r\ncodegen:\r\n  out: hello\r\n") {
				t.Fatalf("unrelated settings changed: %s", data)
			}
		})
	}
}
