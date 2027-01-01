package verifycmd

import (
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core/settings"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
	"github.com/DonaldMurillo/gofastr/framework/localrun"
	"github.com/DonaldMurillo/gofastr/framework/semcov"
	"github.com/DonaldMurillo/gofastr/internal/contractstest"
)

func TestParseVerifyArgs(t *testing.T) {
	cases := []struct {
		name  string
		args  []string
		check func(*testing.T, verifyOptions)
	}{
		{"defaults", nil, func(t *testing.T, o verifyOptions) {
			if o.root != "." || o.json || o.list || o.fix {
				t.Errorf("unexpected defaults: %+v", o)
			}
		}},
		{"capabilities", []string{"routing", "security"}, func(t *testing.T, o verifyOptions) {
			if len(o.capabilities) != 2 ||
				o.capabilities[0] != contracts.CapRouting ||
				o.capabilities[1] != contracts.CapSecurity {
				t.Errorf("capabilities = %v", o.capabilities)
			}
		}},
		{"capability alias", []string{"a11y"}, func(t *testing.T, o verifyOptions) {
			if len(o.capabilities) != 1 || o.capabilities[0] != contracts.CapAccessibility {
				t.Errorf("a11y did not resolve: %v", o.capabilities)
			}
		}},
		{"space-form flag", []string{"--explain", "GOFASTR1002"}, func(t *testing.T, o verifyOptions) {
			if o.explain != "GOFASTR1002" {
				t.Errorf("explain = %q", o.explain)
			}
		}},
		{"equals-form flag", []string{"--explain=GOFASTR1002"}, func(t *testing.T, o verifyOptions) {
			if o.explain != "GOFASTR1002" {
				t.Errorf("explain = %q", o.explain)
			}
		}},
		{"analyzer list", []string{"--analyzer=routing,security"}, func(t *testing.T, o verifyOptions) {
			if len(o.analyzers) != 2 {
				t.Errorf("analyzers = %v", o.analyzers)
			}
		}},
		{"rule list", []string{"--rule=GOFASTR1002,routing/colon-path-parameter"}, func(t *testing.T, o verifyOptions) {
			if len(o.rules) != 2 {
				t.Errorf("rules = %v", o.rules)
			}
		}},
		{"rule space form", []string{"--rule", "GOFASTR1005"}, func(t *testing.T, o verifyOptions) {
			if len(o.rules) != 1 || o.rules[0] != "GOFASTR1005" {
				t.Errorf("rules = %v", o.rules)
			}
		}},
		{"booleans", []string{"--json", "--fix", "--strict", "--timings", "--no-vet"}, func(t *testing.T, o verifyOptions) {
			if !o.json || !o.fix || !o.strict || !o.timings || !o.noVet {
				t.Errorf("booleans not set: %+v", o)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			opts, err := parseVerifyArgs(c.args)
			if err != nil {
				t.Fatalf("parse %v: %v", c.args, err)
			}
			c.check(t, opts)
		})
	}
}

func TestParseVerifyArgsRejectsUnknownFlag(t *testing.T) {
	if _, err := parseVerifyArgs([]string{"--nope"}); err == nil {
		t.Fatal("unknown flag accepted")
	}
}

func TestParseVerifyArgsRejectsUnknownCapability(t *testing.T) {
	_, err := parseVerifyArgs([]string{"nonsense"})
	if err == nil {
		t.Fatal("unknown capability accepted — a typo would silently run everything")
	}
	if !strings.Contains(err.Error(), "nonsense") {
		t.Errorf("error does not name the input: %v", err)
	}
}

func TestParseVerifyArgsAcceptsDirectoryAsRoot(t *testing.T) {
	dir := t.TempDir()
	opts, err := parseVerifyArgs([]string{dir})
	if err != nil {
		t.Fatal(err)
	}
	if opts.root != dir {
		t.Errorf("root = %q, want %q", opts.root, dir)
	}
}

// captureVerify runs the command with stdout captured and osExit
// recorded, returning the output and the last requested exit code.
func captureVerify(t *testing.T, args []string) (string, int) {
	t.Helper()
	return runVerifyCaptured(t, args, clitest.CovT_capStdout)
}

// captureVerifyBoth is captureVerify with stderr joined after stdout: the
// report and help go to stdout, the ✗ verdict line to stderr (cli.Fail),
// and a failing run asserts either.
func captureVerifyBoth(t *testing.T, args []string) (string, int) {
	t.Helper()
	return runVerifyCaptured(t, args, clitest.CovT_capOutput)
}

// runVerifyCaptured records osExit without stopping RunVerify, so the run
// finishes its output before the code is read.
func runVerifyCaptured(t *testing.T, args []string, capture func(*testing.T, func()) string) (string, int) {
	t.Helper()
	// cmd/affected sets it for the sweep, and verify would read the repo's
	// semantic-coverage manifest instead of the fixture's.
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", "")
	t.Setenv("GOFASTR_SEMANTIC_COVERAGE_DIR", "")
	origExit := cli.OsExit
	code := 0
	cli.OsExit = func(c int) { code = c }
	defer func() { cli.OsExit = origExit }()
	out := capture(t, func() { RunVerify(args) })
	return out, code
}

func TestVerifyCleanProjectExitsZero(t *testing.T) {
	dir := clitest.WriteModule(t, map[string]string{
		"main.go": "package main\n\nfunc main() {}\n",
	})
	out, code := captureVerify(t, []string{"--root", dir, "--no-vet"})
	if code != 0 {
		t.Fatalf("exit = %d, want 0\n%s", code, out)
	}
	if !strings.Contains(out, "Contracts verified") {
		t.Errorf("missing success line:\n%s", out)
	}
}

func TestVerifyFindingExitsOne(t *testing.T) {
	dir := clitest.WriteModule(t, map[string]string{
		"db.go": `package main

import "database/sql"

func f(db *sql.DB, id string) {
	_, _ = db.Exec("DELETE FROM sessions WHERE id = $1", id)
}
`,
	})
	out, code := captureVerify(t, []string{"--root", dir, "--no-vet"})
	if code != 1 {
		t.Fatalf("exit = %d, want 1\n%s", code, out)
	}
	if !strings.Contains(out, contracts.RuleIgnoredExec) {
		t.Errorf("finding not reported:\n%s", out)
	}
	// A finding without its remedy is just a complaint.
	if !strings.Contains(out, "fix:") || !strings.Contains(out, "why:") {
		t.Errorf("report omits why/fix:\n%s", out)
	}
}

func TestVerifyJSONIsParseable(t *testing.T) {
	dir := clitest.WriteModule(t, map[string]string{
		"db.go": `package main

import "database/sql"

func f(db *sql.DB, id string) {
	_, _ = db.Exec("DELETE FROM sessions WHERE id = $1", id)
}
`,
	})
	out, code := captureVerify(t, []string{"--root", dir, "--json"})
	if code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	var doc struct {
		Schema      int  `json:"schema"`
		Passed      bool `json:"passed"`
		Diagnostics []struct {
			Rule    string `json:"rule"`
			RuleDoc struct {
				Fix string `json:"fix"`
			} `json:"ruleDoc"`
		} `json:"diagnostics"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &doc); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, out)
	}
	if doc.Schema != contracts.JSONSchemaVersion || doc.Passed {
		t.Errorf("schema=%d passed=%v", doc.Schema, doc.Passed)
	}
	if len(doc.Diagnostics) == 0 || doc.Diagnostics[0].RuleDoc.Fix == "" {
		t.Error("JSON diagnostics do not carry their rule")
	}
}

func TestVerifyExplainUnknownRuleExitsTwo(t *testing.T) {
	out, code := captureVerify(t, []string{"--explain", "GOFASTR9999"})
	if code != 2 {
		t.Fatalf("exit = %d, want 2 (usage error)\n%s", code, out)
	}
}

func TestVerifyExplainPrintsWhyAndFix(t *testing.T) {
	out, code := captureVerify(t, []string{"--explain", "routing/colon-path-parameter"})
	if code != 0 {
		t.Fatalf("exit = %d\n%s", code, out)
	}
	for _, want := range []string{"GOFASTR1002", "Why", "Fix", "Suppress once", "gofastr docs"} {
		if !strings.Contains(out, want) {
			t.Errorf("explain output missing %q:\n%s", want, out)
		}
	}
}

func TestVerifyListCoversEveryRule(t *testing.T) {
	out, code := captureVerify(t, []string{"--list"})
	if code != 0 {
		t.Fatalf("exit = %d", code)
	}
	for _, r := range contracts.AllRules() {
		if !strings.Contains(out, r.ID) {
			t.Errorf("--list omits %s", r.ID)
		}
	}
}

func TestVerifyBadConfigExitsTwo(t *testing.T) {
	dir := clitest.WriteModule(t, map[string]string{
		"main.go":              "package main\n\nfunc main() {}\n",
		"gofastr.settings.yml": "contracts:\n  rules:\n    GOFASTR9999: off\n",
	})
	out, code := captureVerify(t, []string{"--root", dir, "--no-vet"})
	if code != 2 {
		t.Fatalf("exit = %d, want 2 for a bad config\n%s", code, out)
	}
}

func TestVerifyFixRewritesAndRevalidates(t *testing.T) {
	dir := clitest.WriteModule(t, map[string]string{
		"main.go": `package main

import (
	"net/http"

	"github.com/DonaldMurillo/gofastr/core/router"
)

var _ = http.NotFound

func wire(r *router.Router) {
	r.Handle("post", "/orders", nil)
}
`,
	})
	out, _ := captureVerify(t, []string{"--root", dir, "--no-vet", "--fix", "routing"})
	body, err := os.ReadFile(filepath.Join(dir, "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `r.Handle("POST", "/orders", nil)`) {
		t.Fatalf("fix not applied:\n%s", body)
	}
	if !strings.Contains(out, "fixed "+contracts.RuleNonUppercaseVerb) {
		t.Errorf("fix not reported:\n%s", out)
	}
}

// ----------------------------------------------------------------------
// Baseline: the adoption ratchet, through the CLI
// ----------------------------------------------------------------------

// unguardedModule is a project with two findings the strict gate catches.
func unguardedModule(t *testing.T) string {
	t.Helper()
	return clitest.WriteModule(t, map[string]string{
		"main.go": `package main

import (
	"net/http"

	"github.com/DonaldMurillo/gofastr/core/router"
)

var _ = http.NotFound

func wire(r *router.Router) {
	r.Handle("DELETE", "/users/{id}", nil)
	r.Handle("POST", "/orders", nil)
}
`,
	})
}

func TestVerifyBaselineRatchet(t *testing.T) {
	dir := unguardedModule(t)

	// Strict fails before there is a baseline. That is the wall an
	// existing codebase hits, and the reason the feature exists.
	if _, code := captureVerify(t, []string{"--root", dir, "--no-vet", "--strict"}); code != 1 {
		t.Fatalf("strict exit before baseline = %d, want 1", code)
	}

	out, code := captureVerify(t, []string{"--root", dir, "--no-vet", "--strict", "--baseline-write"})
	if code != 0 {
		t.Fatalf("--baseline-write exit = %d\n%s", code, out)
	}
	if !strings.Contains(out, "finding(s) accepted") {
		t.Errorf("baseline write did not report what it accepted:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(dir, contracts.BaselineFileName)); err != nil {
		t.Fatalf("baseline file not written: %v", err)
	}

	// Same code, same run: now it passes.
	out, code = captureVerify(t, []string{"--root", dir, "--no-vet", "--strict"})
	if code != 0 {
		t.Fatalf("strict exit after baseline = %d, want 0\n%s", code, out)
	}
	if !strings.Contains(out, "absorbed by the baseline") {
		t.Errorf("the report does not admit what the baseline absorbed:\n%s", out)
	}
}

func TestVerifyBaselineStillFailsOnANewFinding(t *testing.T) {
	// The whole point of a ratchet: it carries old debt and refuses new.
	dir := unguardedModule(t)
	if _, code := captureVerify(t, []string{"--root", dir, "--no-vet", "--strict", "--baseline-write"}); code != 0 {
		t.Fatal("baseline write failed")
	}

	body, err := os.ReadFile(filepath.Join(dir, "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	grown := strings.Replace(string(body),
		`	r.Handle("POST", "/orders", nil)`,
		"\tr.Handle(\"POST\", \"/orders\", nil)\n\tr.Handle(\"PUT\", \"/invoices/{id}\", nil)", 1)
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(grown), 0o644); err != nil {
		t.Fatal(err)
	}

	out, code := captureVerify(t, []string{"--root", dir, "--no-vet", "--strict"})
	if code != 1 {
		t.Fatalf("a NEW finding did not fail the gate: exit %d\n%s", code, out)
	}
	if !strings.Contains(out, "/invoices/{id}") {
		t.Errorf("the new finding was not the one reported:\n%s", out)
	}
	// The pre-existing two must still be absorbed, or the baseline is
	// doing nothing and every run is just failing.
	if !strings.Contains(out, "absorbed by the baseline") {
		t.Errorf("pre-existing debt stopped being absorbed:\n%s", out)
	}
}

// The suppressed-slot guarantee has to survive narrowing. Only() drops
// the suppression identities with the other run-wide counters, so when
// --rule narrowed the report BEFORE the baseline was applied, the freed
// slot absorbed a brand-new finding and the run exited 0, on exactly
// the invocation the dev loop advertises (`verify --rule X --fix`).
func TestVerifyRuleFilterHonoursSuppressedSlots(t *testing.T) {
	dir := unguardedModule(t)
	if _, code := captureVerify(t, []string{"--root", dir, "--no-vet", "--strict", "--baseline-write"}); code != 0 {
		t.Fatal("baseline write failed")
	}

	// Suppress one baselined finding and add a NEW one of the same rule
	// in the same file: total occurrences grew, the gate must fail.
	body, err := os.ReadFile(filepath.Join(dir, "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(string(body),
		`	r.Handle("POST", "/orders", nil)`,
		"\tr.Handle(\"POST\", \"/orders\", nil) //gofastr:allow(GOFASTR1902) accepted while migrating\n"+
			"\tr.Handle(\"PUT\", \"/invoices/{id}\", nil)", 1)
	if edited == string(body) {
		t.Fatal("test premise: the route to suppress was not found")
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}

	full, code := captureVerify(t, []string{"--root", dir, "--no-vet", "--strict"})
	if code != 1 {
		t.Fatalf("premise: the full run must catch the growth, exit %d\n%s", code, full)
	}
	narrowed, code := captureVerify(t, []string{"--root", dir, "--no-vet", "--strict", "--rule", "GOFASTR1902"})
	if code != 1 {
		t.Fatalf("--rule exit = %d, want 1 — narrowing reopened the suppressed slot\n%s", code, narrowed)
	}
	if !strings.Contains(narrowed, "GOFASTR1902") {
		t.Errorf("the new finding is missing from the narrowed report:\n%s", narrowed)
	}
}

// A narrowed report must not carry whole-run baseline arithmetic: with
// the baseline applied to the Only() copy, entries for every OTHER rule
// went unconsumed and were reported as "over-accepting", nudging the
// user to re-record away debt that is still very much live.
func TestVerifyRuleFilterDoesNotMisreportOtherRulesDebt(t *testing.T) {
	dir := clitest.WriteModule(t, map[string]string{
		"main.go": `package main

import "github.com/DonaldMurillo/gofastr/core/router"

func wire(r *router.Router) {
	r.Handle("DELETE", "/users/{id}", nil)
	r.Handle("GET", "/legacy/:id", nil)
}
`,
	})
	if _, code := captureVerify(t, []string{"--root", dir, "--no-vet", "--strict", "--baseline-write"}); code != 0 {
		t.Fatal("baseline write failed")
	}
	// Premise: the baseline must hold debt for MORE than the narrowed
	// rule, or this test cannot see the misreport.
	blob, err := os.ReadFile(filepath.Join(dir, contracts.BaselineFileName))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(blob), "GOFASTR1902") || !strings.Contains(string(blob), "GOFASTR1002") {
		t.Fatalf("premise: baseline does not carry two rules:\n%s", blob)
	}

	out, code := captureVerify(t, []string{"--root", dir, "--no-vet", "--strict", "--rule", "GOFASTR1902"})
	if code != 0 {
		t.Fatalf("exit = %d, want 0 — the finding is baselined\n%s", code, out)
	}
	if strings.Contains(out, "over-accepting") {
		t.Errorf("a narrowed run reported other rules' baseline entries as over-accepting:\n%s", out)
	}
}

// --baseline-write records "the debt this project accepts". Recording it
// from a narrowed run silently ERASED every other rule's accepted debt,
// so the next full verify/build failed on findings the team had already
// signed off. A partial record is never what that flag means.
func TestVerifyBaselineWriteRejectsNarrowedRuns(t *testing.T) {
	dir := unguardedModule(t)
	for _, args := range [][]string{
		{"--root", dir, "--no-vet", "--strict", "--rule", "GOFASTR1902", "--baseline-write"},
		{"--root", dir, "--no-vet", "--strict", "--baseline-write", "routing"},
		{"--root", dir, "--no-vet", "--strict", "--analyzer", "routing", "--baseline-write"},
	} {
		out, code := captureVerify(t, args)
		if code != 2 {
			t.Errorf("%v: exit = %d, want 2 — a narrowed baseline erases other rules' debt\n%s", args, code, out)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, contracts.BaselineFileName)); !os.IsNotExist(err) {
		t.Error("a narrowed --baseline-write still wrote the file")
	}
}

// In --json mode, stdout IS the document on every path. Operational
// failures used to print prose there (fail writes to stdout), so the
// consumer most likely to parse the output got a corrupt document on
// exactly the runs that went wrong. A failure now ships AS the document:
// `{"error": "..."}`, still exit 2.
func TestVerifyJSONFailurePathsStayParseable(t *testing.T) {
	dir := clitest.WriteModule(t, map[string]string{
		"main.go":              "package main\n\nfunc main() {}\n",
		"gofastr.settings.yml": "rules:\n  - this is not\n   valid: yaml: at all\n",
	})
	out, code := captureVerify(t, []string{"--root", dir, "--no-vet", "--json"})
	if code != 2 {
		t.Fatalf("exit = %d, want 2\n%s", code, out)
	}
	var doc struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("stdout is not a JSON document: %v\n%s", err, out)
	}
	if doc.Error == "" {
		t.Errorf("the document does not say what failed:\n%s", out)
	}
}

func TestVerifyJSONFixFailureCarriesPartialWrites(t *testing.T) {
	dir := clitest.WriteModule(t, map[string]string{
		"a.go": "package main\n\nimport \"github.com/DonaldMurillo/gofastr/core/router\"\n\n" +
			"func wireA(r *router.Router) {\n\tr.Handle(\"post\", \"/a\", nil)\n}\n",
		"b.go": "package main\n\nimport \"github.com/DonaldMurillo/gofastr/core/router\"\n\n" +
			"func wireB(r *router.Router) {\n\tr.Handle(\"put\", \"/b\", nil)\n}\n",
	})
	// Discovery reads the linked source; Apply refuses it after a.go.
	contractstest.ObstructApply(t, filepath.Join(dir, "b.go"))

	out, code := captureVerify(t, []string{"--root", dir, "--no-vet", "--json", "--fix"})
	if code != 2 {
		t.Fatalf("exit = %d, want 2\n%s", code, out)
	}
	var doc struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("stdout is not a JSON document: %v\n%s", err, out)
	}
	if !strings.Contains(doc.Error, "already written") || !strings.Contains(doc.Error, "a.go") {
		t.Errorf("the document does not admit the partial write: %q", doc.Error)
	}
}

// A failing tree in --sarif mode must not end on the green "SARIF
// written" line alone. The exit code says it failed, and the terminal
// should too.
func TestVerifySarifModeStatesTheVerdictOnFailure(t *testing.T) {
	dir := unguardedModule(t)
	sarif := filepath.Join(dir, "out.sarif")
	out, code := captureVerifyBoth(t, []string{"--root", dir, "--no-vet", "--strict", "--sarif", sarif})
	if code != 1 {
		t.Fatalf("exit = %d, want 1\n%s", code, out)
	}
	if !strings.Contains(out, "error(s)") && !strings.Contains(out, "warning(s)") {
		t.Errorf("a failing run ended without a verdict:\n%s", out)
	}
}

// The failure half of --baseline-write went through failRun; the SUCCESS
// half still printed prose to stdout in --json mode, the one remaining
// path where a JSON consumer got an unparseable document on a run that
// worked.
func TestVerifyJSONBaselineWriteEmitsJSON(t *testing.T) {
	dir := unguardedModule(t)
	out, code := captureVerify(t, []string{"--root", dir, "--no-vet", "--strict", "--json", "--baseline-write"})
	if code != 0 {
		t.Fatalf("exit = %d, want 0\n%s", code, out)
	}
	var doc struct {
		BaselineWritten string `json:"baselineWritten"`
		Accepted        int    `json:"accepted"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("stdout is not a JSON document: %v\n%s", err, out)
	}
	if doc.BaselineWritten == "" || doc.Accepted != 2 {
		t.Errorf("document does not say what was recorded: %+v", doc)
	}
}

// --sarif is a file destination and --json is a stdout format; asking
// for both must produce both, not silently drop the file.
func TestVerifySarifIsWrittenAlongsideJSON(t *testing.T) {
	dir := clitest.WriteModule(t, map[string]string{
		"main.go": "package main\n\nfunc main() {}\n",
	})
	sarif := filepath.Join(dir, "out.sarif")
	out, code := captureVerify(t, []string{"--root", dir, "--no-vet", "--json", "--sarif", sarif})
	if code != 0 {
		t.Fatalf("exit = %d, want 0\n%s", code, out)
	}
	if !json.Valid([]byte(out)) {
		t.Fatalf("stdout is not valid JSON:\n%s", out)
	}
	info, err := os.Stat(sarif)
	if err != nil || info.Size() == 0 {
		t.Errorf("the SARIF file was not written: %v", err)
	}
}

// Apply writes file by file and stops at the first refusal, so a fix
// pass that fails may already have rewritten earlier files. Exiting with
// only the error reports a clean failure over a half-changed tree.
func TestVerifyFixReportsPartialWritesOnFailure(t *testing.T) {
	dir := clitest.WriteModule(t, map[string]string{
		"a.go": `package main

import "github.com/DonaldMurillo/gofastr/core/router"

func wireA(r *router.Router) {
	r.Handle("post", "/a", nil)
}
`,
		"b.go": `package main

import "github.com/DonaldMurillo/gofastr/core/router"

func wireB(r *router.Router) {
	r.Handle("put", "/b", nil)
}
`,
	})
	// Discovery reads the linked source; Apply refuses it after a.go.
	contractstest.ObstructApply(t, filepath.Join(dir, "b.go"))

	out, code := captureVerifyBoth(t, []string{"--root", dir, "--no-vet", "--fix"})
	if code != 2 {
		t.Fatalf("exit = %d, want 2\n%s", code, out)
	}
	body, err := os.ReadFile(filepath.Join(dir, "a.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"POST"`) {
		t.Fatal("test premise: a.go was not rewritten before the failure")
	}
	if !strings.Contains(out, "a.go") || !strings.Contains(out, "already written") {
		t.Errorf("the output does not admit a.go was rewritten before the failure:\n%s", out)
	}
}

func TestVerifyBaselineReportsPaidDownDebt(t *testing.T) {
	dir := unguardedModule(t)
	if _, code := captureVerify(t, []string{"--root", dir, "--no-vet", "--strict", "--baseline-write"}); code != 0 {
		t.Fatal("baseline write failed")
	}

	body, _ := os.ReadFile(filepath.Join(dir, "main.go"))
	shrunk := strings.Replace(string(body), "\tr.Handle(\"DELETE\", \"/users/{id}\", nil)\n", "", 1)
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(shrunk), 0o644); err != nil {
		t.Fatal(err)
	}

	out, code := captureVerify(t, []string{"--root", dir, "--no-vet", "--strict"})
	if code != 0 {
		t.Fatalf("exit = %d after paying debt down\n%s", code, out)
	}
	// The nudge is what keeps a baseline shrinking instead of ossifying:
	// a fixed finding keeps its allowance until someone re-records, and
	// that slack is where a new finding could hide.
	if !strings.Contains(out, "over-accepting") {
		t.Errorf("paid-down debt was not reported:\n%s", out)
	}
}

func TestVerifyExplicitMissingBaselineIsAnError(t *testing.T) {
	// An explicit --baseline naming a file that is not there is a typo or
	// a bad path, not "run without a baseline". Passing silently would
	// turn the gate off exactly when someone thought they had enabled it.
	dir := unguardedModule(t)
	out, code := captureVerify(t, []string{
		"--root", dir, "--no-vet", "--baseline", filepath.Join(dir, "absent.json"),
	})
	if code != 2 {
		t.Fatalf("exit = %d, want 2 for a missing explicit baseline\n%s", code, out)
	}
}

func TestVerifyWithoutABaselineIsNotNagged(t *testing.T) {
	// No baseline is the normal state for a new project.
	dir := clitest.WriteModule(t, map[string]string{"main.go": "package main\n\nfunc main() {}\n"})
	out, code := captureVerify(t, []string{"--root", dir, "--no-vet", "--strict"})
	if code != 0 {
		t.Fatalf("exit = %d\n%s", code, out)
	}
	if strings.Contains(out, "baseline") {
		t.Errorf("a project with no baseline was told about baselines:\n%s", out)
	}
}

// --rule narrows the report. The footer, the exit code and Passed are all
// derived from the diagnostics, so a narrowed report that keeps the full
// run's tallies prints its findings under "0 error(s)" and exits 0, a
// silent pass on a run that just failed.
func TestVerifyRuleFilterNarrowsReportAndExitCode(t *testing.T) {
	dir := t.TempDir()
	writeVerifyFixture(t, dir)

	all, allCode := captureVerifyBoth(t, []string{"--root", dir, "--no-vet"})
	if !strings.Contains(all, "GOFASTR1002") || !strings.Contains(all, "GOFASTR1005") {
		t.Fatalf("fixture does not produce both rules:\n%s", all)
	}
	if allCode != 1 {
		t.Fatalf("unfiltered run exited %d, want 1", allCode)
	}

	out, code := captureVerifyBoth(t, []string{"--root", dir, "--no-vet", "--rule", "GOFASTR1005"})
	if strings.Contains(out, "GOFASTR1002") {
		t.Errorf("--rule leaked another rule's finding:\n%s", out)
	}
	if !strings.Contains(out, "GOFASTR1005") {
		t.Errorf("--rule dropped the rule asked for:\n%s", out)
	}
	if !strings.Contains(out, "1 error(s)") {
		t.Errorf("footer does not count the narrowed findings:\n%s", out)
	}
	if code != 1 {
		t.Errorf("narrowed run holding an error exited %d, want 1", code)
	}

	// Narrowing to a rule this tree does not violate is a genuine pass.
	clean, cleanCode := captureVerifyBoth(t, []string{"--root", dir, "--no-vet", "--rule", "GOFASTR1404"})
	if cleanCode != 0 {
		t.Errorf("narrowing to a clean rule exited %d, want 0:\n%s", cleanCode, clean)
	}
}

func TestVerifyRuleFilterRejectsAnUnknownRule(t *testing.T) {
	dir := t.TempDir()
	writeVerifyFixture(t, dir)
	out, code := captureVerifyBoth(t, []string{"--root", dir, "--no-vet", "--rule", "GOFASTR9999"})
	if code != 2 {
		t.Errorf("unknown rule exited %d, want 2:\n%s", code, out)
	}
	if !strings.Contains(out, "GOFASTR9999") {
		t.Errorf("error does not name the rule: %s", out)
	}
}

// --rule with --fix is the pairing the flag exists for: apply one rule's
// edits and leave the rest for review.
func TestVerifyRuleFilterFixesOnlyThatRule(t *testing.T) {
	dir := t.TempDir()
	writeVerifyFixture(t, dir)
	out, _ := captureVerify(t, []string{"--root", dir, "--no-vet", "--rule", "GOFASTR1005", "--fix"})
	if !strings.Contains(out, "fixed GOFASTR1005") {
		t.Fatalf("the fix did not run:\n%s", out)
	}
	body, err := os.ReadFile(filepath.Join(dir, "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), `"post"`) {
		t.Errorf("the lowercase verb survived:\n%s", body)
	}
	if !strings.Contains(string(body), "/widgets/:id") {
		t.Errorf("--rule fixed a rule it was not asked to:\n%s", body)
	}
}

func writeVerifyFixture(t *testing.T, dir string) {
	t.Helper()
	const src = `package main

import "github.com/DonaldMurillo/gofastr/core/router"

func main() {
	r := router.New()
	r.Handle("GET", "/widgets/:id", nil)
	r.Handle("post", "/widgets", nil)
}
`
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
}

// --json used to skip the vet stage entirely, so the consumer most likely
// to act on the output, an agent, was the only one that got a report on
// code that does not build, with nothing in the payload admitting it.
func TestVerifyJSONRunsVetAndReportsIt(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/vetgap\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A vet failure needing nothing but stdlib, so the test does not
	// depend on module resolution.
	const bad = `package main

import "fmt"

func main() {
	fmt.Printf("%d\n", "not a number")
}
`
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}

	out, code := captureVerify(t, []string{"--root", dir, "--json"})
	if code != 1 {
		t.Fatalf("a vet failure exited %d, want 1:\n%s", code, out)
	}
	var doc struct {
		Passed      bool `json:"passed"`
		Diagnostics []struct {
			Rule string `json:"rule"`
		} `json:"diagnostics"`
		Vet *struct {
			Ran    bool   `json:"ran"`
			Passed bool   `json:"passed"`
			Output string `json:"output"`
		} `json:"vet"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("output is not valid JSON (vet must not print to stdout): %v\n%s", err, out)
	}
	if doc.Vet == nil || !doc.Vet.Ran || doc.Vet.Passed {
		t.Fatalf("vet stage not reported as run-and-failed: %+v", doc.Vet)
	}
	if doc.Vet.Output == "" {
		t.Error("the vet output was not attached; the reader has to re-run it to see what broke")
	}
	if doc.Passed {
		t.Error("a run that failed its precondition reported passed")
	}
	// Mirror the text path: findings from a tree that does not build are
	// not reported at all.
	if len(doc.Diagnostics) != 0 {
		t.Errorf("diagnostics reported on a tree that fails vet: %+v", doc.Diagnostics)
	}
}

func TestVerifyJSONRecordsASkippedVet(t *testing.T) {
	dir := t.TempDir()
	writeVerifyFixture(t, dir)
	out, _ := captureVerify(t, []string{"--root", dir, "--json", "--no-vet"})
	var doc struct {
		Vet *struct {
			Ran     bool   `json:"ran"`
			Skipped string `json:"skipped"`
		} `json:"vet"`
		Diagnostics []struct{} `json:"diagnostics"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out)
	}
	if doc.Vet == nil || doc.Vet.Ran {
		t.Fatalf("a skipped vet stage was not recorded: %+v", doc.Vet)
	}
	if doc.Vet.Skipped != "--no-vet" {
		t.Errorf("skip reason = %q, want --no-vet", doc.Vet.Skipped)
	}
	// A skipped stage has no verdict. Emitting `"passed": false` on a
	// skip is the "we did not check" reading as "it failed". A consumer
	// keying on vet.passed alone would fail every --no-vet run.
	var raw struct {
		Vet map[string]any `json:"vet"`
	}
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		t.Fatal(err)
	}
	if _, present := raw.Vet["passed"]; present {
		t.Errorf("a skipped vet stage carries a passed verdict: %v", raw.Vet)
	}
	// The analyzers still ran. Only the precondition was skipped.
	if len(doc.Diagnostics) == 0 {
		t.Error("--no-vet suppressed the analyzers too")
	}
}

// initGitFixture builds a one-commit repo with two violating files and
// then edits only one, which is the shape --changed exists for.
func initGitFixture(t *testing.T) (dir string) {
	t.Helper()
	dir = t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/chgfix\n\ngo 1.24\n")
	write("untouched.go", `package main

import "github.com/DonaldMurillo/gofastr/core/router"

func Untouched(r *router.Router) { r.Handle("put", "/untouched", nil) }
`)
	write("changed.go", `package main

import "github.com/DonaldMurillo/gofastr/core/router"

func Changed(r *router.Router) { r.Handle("get", "/changed", nil) }
`)
	run("init", "-q")
	run("config", "user.email", "t@example.com")
	run("config", "user.name", "t")
	run("add", "-A")
	run("commit", "-qm", "base")
	// Touch only changed.go.
	write("changed.go", `package main

import "github.com/DonaldMurillo/gofastr/core/router"

func Changed(r *router.Router) { r.Handle("get", "/changed2", nil) }
`)
	return dir
}

func readFixtureFile(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// --changed --fix used to rewrite the whole tree and then report only the
// changed files, so a pre-commit hook silently edited files the change
// never touched and the output the user read never said so.
func TestVerifyChangedFixLeavesUntouchedFilesAlone(t *testing.T) {
	dir := initGitFixture(t)
	out, _ := captureVerify(t, []string{"--root", dir, "--no-vet", "--changed", "--fix"})

	if strings.Contains(readFixtureFile(t, dir, "untouched.go"), `"put"`) == false {
		t.Errorf("--changed --fix rewrote a file the change never touched:\n%s", out)
	}
	if strings.Contains(readFixtureFile(t, dir, "changed.go"), `"get"`) {
		t.Errorf("--changed --fix did not fix the changed file:\n%s", out)
	}
}

// The nil-file-set path: without --changed, --fix still fixes everything.
func TestVerifyFixWithoutChangedFixesEverything(t *testing.T) {
	dir := initGitFixture(t)
	captureVerify(t, []string{"--root", dir, "--no-vet", "--fix"})

	if strings.Contains(readFixtureFile(t, dir, "untouched.go"), `"put"`) {
		t.Error("--fix skipped a file; the unfiltered path narrowed to nothing")
	}
	if strings.Contains(readFixtureFile(t, dir, "changed.go"), `"get"`) {
		t.Error("--fix skipped the changed file")
	}
}

// Asking to fix a rule that has no autofix used to do nothing silently:
// the user got the finding back unchanged with no way to tell whether the
// tool failed or the rule simply is not fixable. `contracts_fix` over MCP
// has always said so outright; the CLI has to match.
func TestVerifyFixExplainsAnUnfixableRule(t *testing.T) {
	dir := t.TempDir()
	writeVerifyFixture(t, dir)

	out, _ := captureVerify(t, []string{"--root", dir, "--no-vet", "--rule", "GOFASTR1002", "--fix"})
	if !strings.Contains(out, "no autofix") {
		t.Errorf("the run did not say the rule cannot be autofixed:\n%s", out)
	}
	if !strings.Contains(out, "GOFASTR1002") {
		t.Errorf("the message does not name the rule:\n%s", out)
	}

	// A fixable rule must not draw the warning.
	clean, _ := captureVerify(t, []string{"--root", dir, "--no-vet", "--rule", "GOFASTR1005", "--fix"})
	if strings.Contains(clean, "no autofix") {
		t.Errorf("a fixable rule was reported as unfixable:\n%s", clean)
	}
	if !strings.Contains(clean, "fixed GOFASTR1005") {
		t.Errorf("the fixable rule was not applied:\n%s", clean)
	}
}

// Naming three rules where two are fixable must still fix those two. The
// notice is advisory, not a refusal.
func TestVerifyFixWithMixedRulesStillFixesTheFixableOnes(t *testing.T) {
	dir := t.TempDir()
	writeVerifyFixture(t, dir)

	out, _ := captureVerify(t, []string{"--root", dir, "--no-vet", "--rule", "GOFASTR1002,GOFASTR1005", "--fix"})
	if !strings.Contains(out, "no autofix") {
		t.Errorf("the unfixable rule drew no notice:\n%s", out)
	}
	if !strings.Contains(out, "fixed GOFASTR1005") {
		t.Errorf("the fixable rule was skipped:\n%s", out)
	}
	body, err := os.ReadFile(filepath.Join(dir, "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), `"post"`) {
		t.Errorf("the fixable rule's edit did not land:\n%s", body)
	}
}

// With --changed the fix is scoped to the changed files, so fixable
// findings can exist and still not be touched. Saying "no finding carries
// a mechanical fix" would be false; the message has to distinguish them.
func TestVerifyFixReportsFixablesOutsideTheChange(t *testing.T) {
	// The CHANGED file must hold only an unfixable finding, and the
	// untouched one a fixable finding. Otherwise the fix lands in the
	// changed file and this branch never runs.
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/chg\n\ngo 1.26\n")
	// Fixable (lowercase verb), never touched by the change.
	write("untouched.go", "package main\n\nimport \"github.com/DonaldMurillo/gofastr/core/router\"\n\nfunc u(r *router.Router) { r.Handle(\"post\", \"/u\", nil) }\n")
	// Unfixable (colon param): GOFASTR1002 deliberately has no autofix.
	write("changed.go", "package main\n\nimport \"github.com/DonaldMurillo/gofastr/core/router\"\n\nfunc c(r *router.Router) { r.Handle(\"GET\", \"/c/:id\", nil) }\n")
	run("init", "-q")
	run("config", "user.email", "t@example.com")
	run("config", "user.name", "t")
	run("add", "-A")
	run("commit", "-qm", "base")
	write("changed.go", "package main\n\nimport \"github.com/DonaldMurillo/gofastr/core/router\"\n\nfunc c(r *router.Router) { r.Handle(\"GET\", \"/c2/:id\", nil) }\n")

	out, _ := captureVerify(t, []string{"--root", dir, "--no-vet", "--changed", "--fix"})
	if !strings.Contains(out, "elsewhere") {
		t.Errorf("the run did not say fixable findings sit outside the change:\n%s", out)
	}
	if strings.Contains(out, "nothing in scope carries") {
		t.Errorf("claimed nothing is fixable when something is:\n%s", out)
	}
	if strings.Contains(readFixtureFile(t, dir, "untouched.go"), `"POST"`) {
		t.Error("--changed --fix reached outside the change after all")
	}
	if !strings.Contains(readFixtureFile(t, dir, "untouched.go"), `"post"`) {
		t.Error("the untouched file's fixable finding was consumed")
	}
}

// Once a root is given, a bare word that is not a capability is a typo,
// not a second root to skip.
func TestParseVerifyArgsRejectsAWordAfterTheRoot(t *testing.T) {
	dir, other := t.TempDir(), t.TempDir()
	for _, args := range [][]string{
		{"--root", ".", "sercurity"},
		{"--root=.", "sercurity"},
		{dir, "sercurity"},
		{"--root", dir, other},
	} {
		_, err := parseVerifyArgs(args)
		if err == nil {
			t.Errorf("parseVerifyArgs(%q) accepted the last word", args)
			continue
		}
		if last := args[len(args)-1]; !strings.Contains(err.Error(), last) && !strings.Contains(err.Error(), strconv.Quote(last)) {
			t.Errorf("parseVerifyArgs(%q): error does not name %q: %v", args, last, err)
		}
	}
}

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

func TestSameLineRouteDeferral(t *testing.T) {
	dir := clitest.WriteModule(t, map[string]string{
		"main.go": `package main
import "github.com/DonaldMurillo/gofastr/core/router"
func wire(r *router.Router) { r.Get("/one", nil); r.Post("/one", nil) }`,
		"main_test.go": "package main\nconst path=\"/another\"\n",
		settings.FileName: `contracts:
  defer:
    - rule: GOFASTR1003
      route: GET /one
      reason: Client pending
`})
	if out, code := captureVerify(t, []string{"--root", dir, "--no-vet", "--strict", "--rule", "GOFASTR1003"}); code != 1 || !strings.Contains(out, "POST /one") {
		t.Fatalf("POST hidden by GET deferral: %d %s", code, out)
	}
}

func TestDeferConcurrentEdits(t *testing.T) {
	dir := t.TempDir()
	const count = 12
	errors := make(chan error, count)
	for i := range count {
		go func() {
			errors <- editDeferrals(dir, &contracts.Deferral{RuleID: "GOFASTR1101", Selector: "route", Target: "GET /orders/" + strconv.Itoa(i), Reason: "pending"})
		}()
	}
	for range count {
		if err := <-errors; err != nil {
			t.Error(err)
		}
	}
	cfg, err := contracts.LoadConfig(dir, "")
	if err != nil || len(cfg.Deferrals) != count {
		t.Fatalf("lost concurrent edits: %+v %v", cfg, err)
	}
}

func TestVerifyDeferredBaselineRoundTrip(t *testing.T) {
	dir := clitest.WriteModule(t, map[string]string{
		"main.go": deferRoutes, "main_test.go": "package main\nconst path=\"/unrelated\"\n",
		settings.FileName: `contracts:
  defer:
    - rule: GOFASTR1003
      route: "GET /orders"
      reason: Test client pending
`})
	args := []string{"--root", dir, "--no-vet", "--strict", "--rule", "GOFASTR1003"}
	if out, code := captureVerify(t, []string{"--root", dir, "--no-vet", "--strict", "--baseline-write"}); code != 0 {
		t.Fatalf("write: %s", out)
	}
	if out, code := captureVerify(t, args); code != 0 {
		t.Fatalf("read: %s", out)
	}
	waived := strings.Replace(deferRoutes, " r.Handle", " //gofastr:allow(GOFASTR1003) client pending\n r.Handle", 1)
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(waived), 0600); err != nil {
		t.Fatal(err)
	}
	if out, code := captureVerify(t, args); code != 0 || !strings.Contains(out, "1 blocking production") {
		t.Fatalf("line waiver consumed another route's baseline: %s", out)
	}
}

func TestVerifySEOFilterRequiresAudit(t *testing.T) {
	t.Setenv("GOFASTR_SEO_URL", "")
	dir := clitest.WriteModule(t, map[string]string{"main.go": `package main
import "github.com/DonaldMurillo/gofastr/framework/uihost"
func main(){uihost.New(nil)}`})
	for _, id := range []string{"GOFASTR2101", "seo/missing-description", "GOFASTR1207"} {
		if out, code := captureVerifyBoth(t, []string{"--no-vet", "--root", dir, "--rule", id, "--json"}); code == 0 || !strings.Contains(out, "no public page audit") {
			t.Errorf("%s: %d %s", id, code, out)
		}
	}
}

func TestDeferRejectsInvalidWithoutChangingSettings(t *testing.T) {
	const original = "contracts:\n  strict: true\n"
	dir := clitest.WriteModule(t, map[string]string{settings.FileName: original})
	for _, args := range [][]string{
		{"accessibility/missing-axe-coverage", "--route", "//never-scanned", "--reason", "later"},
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

func TestInheritedDeferralUsesOwnerCoverage(t *testing.T) {
	t.Setenv("GOFASTR_SEMANTIC_COVERAGE_DIR", "")
	dir := clitest.WriteModule(t, map[string]string{
		"cmd/server/main.go":                         deferRoutes,
		".gofastr/semantic-coverage.json":            `{"version":1,"routes":{}}`,
		"cmd/server/.gofastr/semantic-coverage.json": `{"version":1,"routes":{"/orders":["GET"]}}`,
	})
	if err := runDefer([]string{"GOFASTR1101", "--root", dir, "--route", "GET /orders", "--reason", "Pending orders test"}); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(dir, "cmd", "server")
	out, code := captureVerify(t, []string{"--root", child, "--deferred", "--json"})
	if code != 0 || !strings.Contains(out, `"pending":1`) {
		t.Errorf("inherited checklist: %d %s", code, out)
	}
	out, code = captureVerify(t, []string{"--root", child, "--config", filepath.Join(dir, settings.FileName), "--deferred", "--json"})
	if code != 0 || !strings.Contains(out, `"pending":0`) || !strings.Contains(out, `"status":"resolved"`) {
		t.Errorf("explicit config should use selected root: %d %s", code, out)
	}
	out, code = captureVerify(t, []string{"--root", t.TempDir(), "--deferred", "--json"})
	if code != 0 || !strings.Contains(out, `"deferred":[]`) {
		t.Errorf("empty checklist: %d %s", code, out)
	}
	if err := runDefer([]string{"--root", child, "--clean"}); err != nil {
		t.Fatal(err)
	}
	if cfg, err := contracts.LoadConfig(dir, ""); err != nil || len(cfg.Deferrals) != 1 {
		t.Fatalf("child cleanup lost the parent's open deferral: %+v %v", cfg, err)
	}
}

func TestDeferEditAndClean(t *testing.T) {
	t.Setenv("GOFASTR_SEMANTIC_COVERAGE_DIR", "")
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", "")
	for _, initial := range []string{"", "version: 1\rcontracts:\r  defer: [] # keep\r  strict: true\r", "version: 1\r\ncontracts:\r  defer: [] # keep\n  strict: true\r", "contracts:\n", "version: 1\r\ncontracts:\n  strict: true\n", "contracts:\n    defer: [] # keep\n", "contracts: # keep {}\n", "version: 1\r\ncontracts:\r\n  # keep\r\n  strict: true\r\ncodegen:\r\n  out: hello\r\n"} {
		t.Run(initial, func(t *testing.T) {
			checkDeferEdit(t, initial)

		})
	}
}

func TestFullAppSelectsOnlyRunnableRoots(t *testing.T) {
	t.Setenv("GOFASTR_VERIFY_CHILD", "")
	t.Setenv("GOWORK", "off")
	dir := clitest.WriteModule(t, map[string]string{})
	check := func(want bool) {
		t.Helper()
		p, err := contracts.NewPass(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := (verifyOptions{}).fullApp(p); got != want {
			t.Fatalf("full app = %v, want %v", got, want)
		}
		for _, o := range []verifyOptions{{changed: true}, {noVet: true}, {rules: []string{"GOFASTR1101"}}, {fix: true}, {baselineWrite: true}} {
			if o.fullApp(p) {
				t.Fatalf("unexpected execution for %+v", o)
			}
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "generate.go"), []byte("//go:build ignore\n\npackage main\nfunc main() {}"), 0600); err != nil {
		t.Fatal(err)
	}
	check(false)
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main() {}"), 0600); err != nil {
		t.Fatal(err)
	}
	check(true)
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("//go:build tagged\n\npackage main\nfunc main() {}"), 0600); err != nil {
		t.Fatal(err)
	}
	check(false)
	t.Setenv("GOFLAGS", "-tags=tagged")
	check(true)
	t.Setenv("GOFASTR_VERIFY_CHILD", "1")
	check(false)
}

func TestRunningAppRequiresLocalDevAndSameDirectory(t *testing.T) {
	dir := t.TempDir()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	base := "http://" + listener.Addr().String()
	runs := []localrun.Record{
		{Dir: dir, Dev: true, URL: "https://example.org", PID: 17},
		{Dir: dir, URL: base, PID: 17},
		{Dir: t.TempDir(), Dev: true, URL: base, PID: 17},
		{Dir: dir, Dev: true, URL: base},
		{Dir: dir, Dev: true, URL: base, PID: 17},
	}
	if got := runningApp(dir, 17, runs); got != runs[4].URL {
		t.Fatalf("wrong server %s", got)
	}
	if got := runningApp(dir, 17, runs[:4]); got != "" {
		t.Fatalf("unexpected server %s", got)
	}
	_ = listener.Close()
	if got := runningApp(dir, 17, runs); got != "" {
		t.Fatalf("used dead listener %s", got)
	}
}

func TestVerifyCommandRunsAppTests(t *testing.T) {
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFASTR_VERIFY_CHILD", "")
	dir := clitest.WriteModule(t, map[string]string{"main.go": "package main\nfunc main(){}",
		"main_test.go": `package main
import "testing"
func TestFail(t *testing.T){t.Fatal("app regression")}`})
	t.Setenv("GOFASTR_SEMANTIC_COVERAGE_DIR", dir)
	out, code := captureVerify(t, []string{"--root", dir, "--json"})
	var result struct {
		Schema         int
		Passed         bool
		AnalyzerErrors []string
	}
	if code != 1 || json.Unmarshal([]byte(out), &result) != nil || result.Passed || result.Schema == 0 || len(result.AnalyzerErrors) != 1 || !strings.Contains(result.AnalyzerErrors[0], "app regression") {
		t.Fatalf("verify exit %d: %s", code, out)
	}
	if out, code := captureVerifyBoth(t, []string{"--root", dir, "security"}); code != 0 || strings.Contains(out, "app regression") {
		t.Fatalf("filtered verify exit %d: %s", code, out)
	}
}

func TestVerifyPackageDetectsOnlyReachableScreens(t *testing.T) {
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFASTR_VERIFY_CHILD", "")
	dir := clitest.WriteModule(t, map[string]string{
		"go.mod":             "module github.com/DonaldMurillo/gofastr\n\ngo 1.27\n",
		"cmd/worker/main.go": "package main\nfunc main(){}",
		"cmd/web/main.go": `package main
import "github.com/DonaldMurillo/gofastr/pages"
func main(){pages.Register()}`,
		"pages/pages.go": `package pages
import "github.com/DonaldMurillo/gofastr/framework/uihost"
func Register(){uihost.New(nil)}`,
		"framework/uihost/host.go": "package uihost\nfunc New(any){}",
	})
	alias := filepath.Join(t.TempDir(), "app")
	if err := os.Symlink(dir, alias); err == nil {
		t.Chdir(alias)
		t.Setenv("PWD", alias)
		dir = alias
	}
	for pkg, want := range map[string]bool{"./cmd/worker": false, "./cmd/web": true} {
		v := verifyRun{opts: verifyOptions{root: dir, pkg: &pkg}}
		if err := v.load(); err != nil {
			t.Fatal(err)
		}
		if got := analyzers.HasScreens(v.pass); got != want {
			t.Errorf("%s screens = %v, want %v", pkg, got, want)
		}
	}
}

func TestVerifyPackageRunsProjectTests(t *testing.T) {
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFASTR_VERIFY_CHILD", "")
	dir := clitest.WriteModule(t, map[string]string{
		"cmd/server/main.go": "package main\nfunc main(){}",
		"lib/lib_test.go": `package lib
import "testing"
func TestFail(t *testing.T){t.Fatal("project regression")}`,
	})
	args := []string{"--root", dir, "--pkg", "./cmd/server", "--json"}
	if out, code := captureVerify(t, args); code != 1 || !strings.Contains(out, "project regression") {
		t.Fatalf("nested app missed project tests: %d %s", code, out)
	}
	for _, pkg := range []string{"./lib", "./missing", "./...", "-help", ""} {
		if out, code := captureVerify(t, []string{"--root", dir, "--pkg=" + pkg}); code != 2 {
			t.Errorf("invalid --pkg %q: %d %s", pkg, code, out)
		}
	}
}

func TestVerifyPackageRequiresFullRun(t *testing.T) {
	dir := clitest.WriteModule(t, map[string]string{"main.go": "package main\nfunc main(){}"})
	for _, flags := range [][]string{{"--list"}, {"--deferred"}, {"--explain", "GOFASTR1101"}, {"--no-vet"}, {"--rule", "GOFASTR1101"}} {
		out, code := captureVerifyBoth(t, append([]string{"--root", dir, "--pkg", "."}, flags...))
		if code != 2 || !strings.Contains(out, "--pkg") {
			t.Errorf("flags %v: %d %.140s", flags, code, out)
		}
	}
}

func TestPreviewRejectsSymlinkedAssets(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "static"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root, filepath.Join(root, "static", "data")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := copyPreviewAssets(dir, root); err == nil {
		t.Fatal("copied symlink into verification preview")
	}
}

func TestPreviewEnvCarriesWindowsNames(t *testing.T) {
	host := map[string]string{"SYSTEMROOT": `C:\Windows`, "SYSTEMDRIVE": "C:", "WINDIR": `C:\Windows`,
		"COMSPEC": `C:\Windows\cmd.exe`, "PATHEXT": "", "DATABASE_URL": "postgres://db"}
	get := func(key string) string { return host[key] }
	if env := previewEnvFor("linux", "/scratch", get); env != nil {
		t.Fatalf("linux preview env = %q", env)
	}
	want := []string{`TEMP=D:\scratch`, `TMP=D:\scratch`, `USERPROFILE=D:\scratch`, `APPDATA=D:\scratch`, `LOCALAPPDATA=D:\scratch`,
		`SYSTEMROOT=C:\Windows`, "SYSTEMDRIVE=C:", `WINDIR=C:\Windows`, `COMSPEC=C:\Windows\cmd.exe`}
	if got := previewEnvFor("windows", `D:\scratch`, get); !slices.Equal(got, want) {
		t.Fatalf("windows preview env = %q, want %q", got, want)
	}
}

func TestPreviewExitShowsStderrTail(t *testing.T) {
	t.Setenv("GOWORK", "off")
	users := t.TempDir()
	t.Setenv(localrun.EnvDir, users)
	dir := clitest.WriteModule(t, map[string]string{"main.go": `package main
import ("fmt";"os";"strings")
func main(){ fmt.Fprint(os.Stderr, "first line\n", strings.Repeat("x", 8192), "\nregistry ", os.Getenv("GOFASTR_RUNS_DIR"), "\nboot refused: no manifest\n"); os.Exit(3) }`})
	_, _, err := startPreview(dir, ".")
	if err == nil {
		t.Fatal("preview that exits at boot started")
	}
	msg := err.Error()
	if !strings.Contains(msg, "exit status 3") || !strings.Contains(msg, "boot refused: no manifest") || strings.Contains(msg, "first line") || len(msg) > previewStderrTail+200 {
		t.Fatalf("preview exit error = %.300q (%d bytes)", msg, len(msg))
	}
	if !strings.Contains(msg, "registry "+os.TempDir()) || strings.Contains(msg, users) {
		t.Fatalf("the preview registers among the user's running apps: %.300q", msg)
	}
}

func TestVerifyWorkspaceKeepsSiblingCoverage(t *testing.T) {
	t.Setenv("GOFASTR_SEMANTIC_COVERAGE_DIR", "")
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", "")
	ws := t.TempDir()
	write := func(root, name, body string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(ws, "go.work", "go 1.27.5\nuse (\n ./a\n ./b\n)\n")
	const shared = `{"version":1,"routes":{"/shared":["GET"]}}`
	write(ws, semcov.FileName, shared)
	for _, name := range []string{"a", "b"} {
		root, source := filepath.Join(ws, name), t.TempDir()
		write(root, "go.mod", "module example.org/"+name+"\ngo 1.27.5\n")
		write(root, "main.go", deferRoutes)
		write(source, semcov.FileName, `{"version":1,"routes":{"/orders":["GET"],"/other":["GET"]}}`)
		if err := publishSemantic(root, source); err != nil {
			t.Fatal(err)
		}
	}
	if err := publishSemantic(filepath.Join(ws, "b"), t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(ws, semcov.FileName)); err != nil || string(got) != shared {
		t.Errorf("changed shared manifest: %s %v", got, err)
	}
	for name, want := range map[string]int{"a": 0, "b": 1} {
		if out, code := captureVerify(t, []string{"--root", filepath.Join(ws, name), "--no-vet", "--rule", "GOFASTR1101"}); code != want {
			t.Errorf("app %s exit %d: %s", name, code, out)
		}
	}
}

func TestAppTestsRefreshEvidenceAndPropagateFailures(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", dir)
	t.Setenv("GOFASTR_SEMANTIC_COVERAGE_DIR", dir)
	t.Setenv("GOWORK", "off")
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.org/sample\ngo 1.24\n")
	write("main.go", "package main\nfunc main(){}")
	if err := os.Mkdir(filepath.Join(dir, ".gofastr"), 0700); err != nil {
		t.Fatal(err)
	}
	if args := appTestCommand(dir, t.TempDir()).Args; !slices.Equal(args, []string{"go", "test", "-count=1", "-timeout=60m", "./..."}) {
		t.Fatalf("unexpected verification command: %q", args)
	}
	write(".gofastr/axe-coverage.json", `{"version":2,"pages":{"/removed":["light"]}}`)
	write(semcov.FileName, `{"version":1,"routes":{"/removed":["GET"]}}`)
	if err := runAppTests(dir, nil); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, ".gofastr", "axe-coverage.json")); err != nil || strings.Contains(string(data), "/removed") {
		t.Fatalf("stale scan: %s %v", data, err)
	}
	if m, err := semcov.Read(dir); err != nil || len(m.Routes) != 0 {
		t.Fatalf("old test credited %v, %v", m, err)
	}
	write("main_test.go", `package main
import "testing"
func TestFail(t *testing.T){t.Fatal("denial should return 403")}`)
	if err := runAppTests(dir, nil); err == nil || !strings.Contains(err.Error(), "denial should return 403") {
		t.Fatalf("lost failed test: %v", err)
	}
}

func checkDeferEdit(t *testing.T, initial string) {
	t.Helper()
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
	checkSettingsPreserved(t, path, initial)
}
func checkSettingsPreserved(t *testing.T, path, initial string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasSuffix(initial, "  strict: true\r") && !strings.HasSuffix(string(data), "  strict: true\r") {
		t.Fatalf("bare CR changed: %q", data)
	}
	if strings.Contains(initial, "# keep") && !strings.Contains(string(data), "# keep") {
		t.Fatalf("comment lost: %s", data)
	}
	if strings.Contains(initial, "codegen:") && !strings.HasSuffix(string(data), "  strict: true\r\ncodegen:\r\n  out: hello\r\n") {
		t.Fatalf("unrelated settings changed: %s", data)
	}
}
