package analyzers_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
	_ "github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
)

const exampleFilePrelude = `package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)
`

func snippetNeedsFileScope(s string) bool {
	for _, kw := range []string{"var ", "func ", "type ", "const ", "//", "import "} {
		if strings.HasPrefix(s, kw) {
			return true
		}
	}
	return false
}

func wrapExample(snippet string) string {
	s := strings.TrimSpace(snippet)
	if snippetNeedsFileScope(s) {
		return exampleFilePrelude + "\n" + s + "\n"
	}
	return exampleFilePrelude + "\nfunc example(r *router.Router, app *framework.App, policy *access.Policy, db *sql.DB, w http.ResponseWriter, req *http.Request) {\n" + s + "\n}\n"
}

func ruleFiresOn(t *testing.T, ruleID, snippet string) bool {
	t.Helper()
	return len(countRule(t, fixture1(t, "main.go", wrapExample(snippet)), ruleID)) > 0
}

func TestNoRuleFiresOnItsOwnGoodExample(t *testing.T) {
	checked := 0
	for _, r := range contracts.AllRules() {
		for i, ex := range r.Examples {
			if strings.TrimSpace(ex.Good) == "" {
				continue
			}
			checked++
			if ruleFiresOn(t, r.ID, ex.Good) {
				t.Errorf("%s (%s) fires on its own good example #%d:\n%s", r.ID, r.Slug, i, ex.Good)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no good examples were checked")
	}
	t.Logf("checked %d good examples", checked)
}

var examplesNeedingMoreContext = map[string]string{
	contracts.RuleAxeViolation:   "requires a rendered browser document",
	contracts.RuleSEOLCP:         "requires a browser paint measurement",
	contracts.RuleSEOCLS:         "requires browser layout shift measurements",
	contracts.RuleSEOINP:         "requires browser Event Timing measurements",
	contracts.RuleSEOTitle:       "needs a public screen or browser audit evidence",
	contracts.RuleSEODescription: "needs a public screen or browser audit evidence",
	contracts.RuleSEOCanonical:   "needs a public screen or browser audit evidence",
	contracts.RuleSEOSitemap:     "needs a public screen or browser audit evidence",
	contracts.RuleSEORobots:      "needs a public screen or browser audit evidence",
	contracts.RuleSEOIndexing:    "needs a public screen or browser audit evidence",
	contracts.RuleSEOUnreachable: "needs a public screen or browser audit evidence",
	contracts.RuleSEOCoverage:    "needs a public screen or browser audit evidence",

	contracts.RuleUnscopedPII:             "needs an entity declaration with PII-shaped columns and no scoping",
	contracts.RuleAuthNotWired:            "needs the app's auth wiring to be absent",
	contracts.RuleLayerViolation:          "needs a module path and a multi-package layout",
	contracts.RuleQueryInLoop:             "needs a loop whose body queries with the loop variable",
	contracts.RuleDisabledTest:            "needs a _test.go file",
	contracts.RuleHookNotFired:            "needs a semantic-coverage manifest",
	contracts.RuleEventNotEmitted:         "needs a semantic-coverage manifest",
	contracts.RuleRoleNotExercised:        "needs a semantic-coverage manifest",
	contracts.RuleHandrolledCRUD:          "needs an entity declaration to contrast with",
	contracts.RuleUntestedRoute:           "needs a module that has test files",
	contracts.RuleForbiddenImport:         "needs a contracts.architecture.forbid entry",
	contracts.RuleRouteNotExercised:       "needs a semantic-coverage manifest",
	contracts.RulePermissionNotExercised:  "needs a semantic-coverage manifest",
	contracts.RuleEntityNotExercised:      "needs a semantic-coverage manifest",
	contracts.RuleCoverageBelowMinimum:    "reads a coverage profile and configured floor",
	contracts.RuleCoverageManifestBroken:  "needs a corrupt JSON manifest",
	contracts.RuleNoCoverageManifest:      "fires on absence of a manifest",
	contracts.RuleHandrolledBattery:       "needs hand-rolled subsystem imports",
	contracts.RuleRawSQLOverRepo:          "needs an entity declaration whose table the query targets",
	contracts.RuleUnknownThemeToken:       "fires on a .css file", // not-a-secret: rule id constant
	contracts.RuleHardcodedTokenValue:     "fires only inside design-system trees",
	contracts.RuleFallbackDrift:           "fires only inside design-system trees",
	contracts.RuleStaleStyleSource:        "needs a .style.css and sibling gen file",
	contracts.RuleOwnerlessStylesheet:     "fires on a .css file",
	contracts.RuleKitClassSelector:        "fires on a *.style.css",
	contracts.RuleImportant:               "fires on a *.style.css",
	contracts.RuleRawMediaWidth:           "fires on a *.style.css",
	contracts.RuleAnimationNoReduced:      "fires on a *.style.css",
	contracts.RuleUpstreamCandidate:       "lists *.style.css files",
	contracts.RuleDuplicateStyleName:      "needs two *.style.css files in two directories",
	contracts.RuleKitRootStyle:            "needs a *.style.css, generated handle, and kit root call",
	contracts.RuleOwnedHandleLeak:         "needs a generated handle attached in one pkg and used in another",
	contracts.RuleAppSheetSelector:        "fires on app.style.css",
	contracts.RuleTokenCustomProperty:     "fires on a *.style.css",
	contracts.RuleOwnedStatementAtRule:    "fires on a *.style.css",
	contracts.RuleDuplicateTokenValue:     "fires on a *.tokens.css",
	contracts.RuleRepeatedLiteral:         "needs two *.style.css files",
	contracts.RuleBareThemeLiteral:        "fires only inside design-system trees",
	contracts.RulePhysicalSide:            "fires only inside design-system trees",
	contracts.RuleFlexReverse:             "fires only inside design-system trees",
	contracts.RuleHandrolledScript:        "fires on a .js file",
	contracts.RuleEraseCover:              "fires only on store code under core/, framework/, battery/",
	contracts.RuleDuplicateCode:           "needs two >= 80-token duplicate AST blocks",
	contracts.RuleEmptyTestRecipe:         "fires on a repository Makefile",
	contracts.RuleDeployMissingProxyTrust: "needs a Dockerfile or PaaS deploy manifest alongside battery/auth",
	contracts.RuleProcessArtifactMarkdown: "fires on an all-caps process-artifact .md filename",
	contracts.RuleTestFileSprawl:          "fires on a *_test.go filename",
}

func TestEveryRuleFiresOnItsOwnBadExample(t *testing.T) {
	var covered, skipped []string
	for _, r := range contracts.AllRules() {
		if len(r.Examples) == 0 || strings.TrimSpace(r.Examples[0].Bad) == "" {
			continue
		}
		if why, ok := examplesNeedingMoreContext[r.ID]; ok {
			if ruleFiresOn(t, r.ID, r.Examples[0].Bad) {
				t.Errorf("%s is exempted (%q) but its bad example now fires", r.ID, why)
			}
			skipped = append(skipped, r.ID)
			continue
		}
		if !ruleFiresOn(t, r.ID, r.Examples[0].Bad) {
			t.Errorf("%s (%s) does not fire on its own bad example:\n%s", r.ID, r.Slug, r.Examples[0].Bad)
			continue
		}
		covered = append(covered, r.ID)
	}
	sort.Strings(covered)
	sort.Strings(skipped)
	if len(covered) == 0 {
		t.Fatal("no bad examples fired")
	}
	t.Logf("%d rules proven by their own example; %d need a purpose-built fixture: %s", len(covered), len(skipped), strings.Join(skipped, " "))
}

func TestEveryCatalogRuleHasAnAnalyzer(t *testing.T) {
	claimed := map[string]bool{}
	for _, a := range contracts.Analyzers() {
		for _, id := range a.Rules {
			claimed[id] = true
		}
	}
	if len(claimed) == 0 {
		t.Fatal("no analyzers registered")
	}
	for _, r := range contracts.AllRules() {
		if r.Capability != contracts.CapMeta && !claimed[r.ID] {
			t.Errorf("%s (%s) is in the catalog but no analyzer emits it", r.ID, r.Slug)
		}
	}
}

func TestInlineScriptRuleHonoursItsSkips(t *testing.T) {
	opts := contracts.RunOptions{Analyzers: []string{"rendering"}}
	fires := func(body string) bool {
		return len(ruleLinesNamed(t, contracts.RuleInlineScript, "ui.go", body, opts)) > 0
	}
	const inline = "package main\nfunc bad() string { return `<script>alert(1)</script>` }\n"
	if !fires(inline) {
		t.Error("inline script not reported")
	}
	if fires("//check-csp:ignore-file\n" + inline) {
		t.Error("//check-csp:ignore-file did not exempt file")
	}
	if fires("package main\nfunc good() string { return `<script src=\"/s.js\" defer></script>` }\n") {
		t.Error("external script was reported")
	}
}

func TestRenderingPreFilterDropsNothing(t *testing.T) {
	opts := contracts.RunOptions{Analyzers: []string{"rendering"}}
	for _, c := range []struct{ name, line, rule string }{
		{"hard nav, no colon", "func go() { window.location.reload() }", contracts.RuleHardNavigation},
		{"hard nav assignment", "func go() { location.href = `/orders` }", contracts.RuleHardNavigation},
		{"event source, no colon", "var s = `new EventSource('/x')`", contracts.RuleBespokeEventSource},
		{"at-rule", "var css = `@media (min-width: 40rem) { .a { color: red } }`", contracts.RuleBespokeCSS},
		{"style tag", "var s = `<style>.a{color:red}</style>`", contracts.RuleBespokeCSS},
		{"inline style attr", "var s = `<div style=\"margin-top: 4px\"></div>`", contracts.RuleInlineStyle},
	} {
		t.Run(c.name, func(t *testing.T) {
			if len(ruleLinesNamed(t, c.rule, "ui.go", "package main\n\n"+c.line+"\n", opts)) == 0 {
				t.Errorf("%s not reported for:\n%s", c.rule, c.line)
			}
		})
	}
}

func skipWalkDir(root, path string, d fs.DirEntry) bool {
	if !d.IsDir() {
		return false
	}
	name := d.Name()
	if path != root && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
		return true
	}
	return name == "dist" || name == "node_modules" || name == "testdata"
}

func collectAllOtherTests(t *testing.T, root string) string {
	t.Helper()
	var body strings.Builder
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if skipWalkDir(root, path, d) {
			return filepath.SkipDir
		}
		if strings.HasSuffix(path, "_test.go") && filepath.Base(path) != "catalog_examples_test.go" {
			if b, readErr := os.ReadFile(path); readErr == nil {
				body.Write(b)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	if body.Len() == 0 {
		t.Fatal("no test sources read")
	}
	return body.String()
}

//gofastr:test-reads *_test.go
func TestExemptedRulesAreTestedElsewhere(t *testing.T) {
	root, err := repoRoot()
	if err != nil {
		t.Skipf("cannot locate the module root: %v", err)
	}
	all := collectAllOtherTests(t, root)
	constants, err := ruleConstantNames(root)
	if err != nil || len(constants) == 0 {
		t.Fatalf("read rule constants: err=%v count=%d", err, len(constants))
	}
	for id, why := range examplesNeedingMoreContext {
		rule, ok := contracts.LookupRule(id)
		if !ok {
			t.Errorf("%s is exempted but not in the catalog", id)
			continue
		}
		if !strings.Contains(all, id) && !strings.Contains(all, rule.Slug) && (constants[id] == "" || !strings.Contains(all, constants[id])) {
			t.Errorf("%s (%s) is exempted (%q) but no other test references it", id, rule.Slug, why)
		}
	}
}

func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, statErr := os.Stat(filepath.Join(dir, "go.mod")); statErr == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fs.ErrNotExist
		}
		dir = parent
	}
}

var reRuleConstant = regexp.MustCompile(`(Rule[A-Za-z0-9]+)\s*=\s*"(GOFASTR\d+)"`)

func ruleConstantNames(root string) (map[string]string, error) {
	body, err := os.ReadFile(filepath.Join(root, "framework", "contracts", "catalog.go"))
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, m := range reRuleConstant.FindAllStringSubmatch(string(body), -1) {
		out[m[2]] = m[1]
	}
	return out, nil
}
