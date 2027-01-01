package contracts

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/axecov"
	"github.com/DonaldMurillo/gofastr/internal/atomicfile"
)

// Catalog, rule validation, capability ordering, suggestions, globs, and config.

func TestCatalogRulesAreWellFormed(t *testing.T) {
	rules := AllRules()
	if len(rules) < 30 {
		t.Fatalf("catalog has only %d rules", len(rules))
	}
	for _, r := range rules {
		if err := validateRule(r); err != nil {
			t.Errorf("%s: %v", r.ID, err)
		}
		if len(r.Why) < 40 {
			t.Errorf("%s: Why too short: %q", r.ID, r.Why)
		}
		if len(r.Fix) < 20 {
			t.Errorf("%s: Fix too short: %q", r.ID, r.Fix)
		}
	}
}

func TestPollExamplesNamePollSrc(t *testing.T) {
	for _, r := range AllRules() {
		for i, ex := range r.Examples {
			if !strings.Contains(ex.Good, "data-cui-poll") {
				continue
			}
			if !strings.Contains(ex.Good, "data-cui-poll-src=") {
				t.Errorf("%s example %d: Good shows data-cui-poll without data-cui-poll-src: %s", r.ID, i, ex.Good)
			}
			if strings.Contains(ex.Good, "data-cui-island") {
				t.Errorf("%s example %d: Good names unread data-cui-island: %s", r.ID, i, ex.Good)
			}
		}
	}
}

func TestLookupRuleAcceptsIDAndSlug(t *testing.T) {
	byID, ok := LookupRule(RuleColonPathParam)
	bySlug, ok2 := LookupRule("routing/colon-path-parameter")
	if !ok || !ok2 || byID.ID != bySlug.ID {
		t.Fatalf("lookup mismatch: %+v (%v) vs %+v (%v)", byID, ok, bySlug, ok2)
	}
	if _, ok := LookupRule("gofastr9999"); ok {
		t.Fatal("unknown rule resolved")
	}
}

func TestLookupRuleRejectsFoldHomoglyphs(t *testing.T) {
	base := mustRule(t, "GOFASTR1003")
	low := strings.ToLower(base.ID)
	for _, c := range []struct {
		name, ref string
		want      bool
	}{
		{"exact ID", base.ID, true},
		{"lowercase ID", low, true},
		{"long-s fold", strings.Replace(low, "s", "ſ", 1), false},
		{"st ligature fold", strings.Replace(low, "st", "ﬅ", 1), false},
		{"exact slug", base.Slug, true},
		{"long-s slug", strings.Replace(base.Slug, "s", "ſ", 1), false},
	} {
		if _, got := LookupRule(c.ref); got != c.want {
			t.Errorf("SECURITY: [homoglyph] LookupRule(%q) (%s) = %v, want %v", c.ref, c.name, got, c.want)
		}
	}
}

const sweepPinnedRuleSpec = `
GOFASTR0001 meta/suppression-without-reason GOFASTR0002 meta/stale-suppression GOFASTR0003 meta/unknown-suppressed-rule GOFASTR0004 meta/malformed-suppression
GOFASTR1001 routing/duplicate-route GOFASTR1002 routing/colon-path-parameter GOFASTR1003 routing/untested-route GOFASTR1004 routing/in-page-state-as-route
GOFASTR1005 routing/non-uppercase-method GOFASTR1006 routing/prefix-without-segment-boundary GOFASTR1007 routing/foreign-router
GOFASTR1101 testing/route-not-exercised GOFASTR1102 testing/permission-not-exercised GOFASTR1103 testing/entity-crud-not-exercised GOFASTR1104 testing/coverage-below-minimum
GOFASTR1105 testing/disabled-test GOFASTR1106 testing/no-coverage-manifest GOFASTR1107 testing/hook-not-fired GOFASTR1108 testing/event-subscriber-not-exercised
GOFASTR1109 testing/role-not-exercised GOFASTR1110 testing/coverage-manifest-unreadable GOFASTR1112 testing/empty-test-recipe
GOFASTR1201 accessibility/missing-alt GOFASTR1202 accessibility/missing-accessible-name GOFASTR1203 accessibility/unnamed-landmark GOFASTR1204 accessibility/incomplete-form-control
GOFASTR1205 accessibility/implicit-heading-level GOFASTR1206 accessibility/missing-element-metadata
GOFASTR1301 architecture/layer-violation GOFASTR1302 architecture/forbidden-import
GOFASTR1401 security/sql-string-concat GOFASTR1402 security/form-without-csrf GOFASTR1403 security/html-concat GOFASTR1404 security/insecure-cookie
GOFASTR1405 security/hardcoded-secret GOFASTR1406 security/forwarded-proto-without-enum GOFASTR1407 security/raw-json-body-decode GOFASTR1408 security/absolute-attempts-counter
GOFASTR1409 security/unfenced-claim-write GOFASTR1410 security/folded-key-save GOFASTR1411 security/fetch-metadata-copy GOFASTR1412 security/url-attr-html-escape
GOFASTR1413 security/vary-set-overwrites GOFASTR1414 security/dialect-twin-where-drift GOFASTR1415 security/erase-export-coverage GOFASTR1416 security/inline-ddl-constraint
GOFASTR1417 security/status-update-skips-stamps GOFASTR1418 security/nullable-primary-key GOFASTR1419 security/safe-default-off GOFASTR1420 security/deploy-missing-proxy-trust
GOFASTR1501 performance/regexp-compile-per-call GOFASTR1502 performance/query-in-loop GOFASTR1503 performance/reflection-per-request
GOFASTR1601 data/ignored-exec
GOFASTR1701 entities/mcp-without-crud GOFASTR1702 entities/public-entity GOFASTR1703 entities/crud-without-auth
GOFASTR1801 rendering/bespoke-css GOFASTR1802 rendering/hard-navigation GOFASTR1803 rendering/bespoke-event-source GOFASTR1804 rendering/inline-style
GOFASTR1805 rendering/inline-script GOFASTR1806 rendering/unknown-theme-token GOFASTR1807 rendering/hardcoded-token-value GOFASTR1808 rendering/fallback-drift
GOFASTR1809 rendering/ownerless-stylesheet GOFASTR1810 rendering/kit-class-selector GOFASTR1811 rendering/important GOFASTR1812 rendering/raw-media-width
GOFASTR1813 rendering/animation-without-reduced-motion GOFASTR1814 rendering/stale-style-source GOFASTR1815 rendering/upstream-candidate GOFASTR1816 rendering/duplicate-style-name
GOFASTR1817 rendering/kit-root-restyled GOFASTR1818 rendering/owned-style-outside-owner GOFASTR1819 rendering/app-sheet-non-class GOFASTR1820 rendering/theme-token-redeclared
GOFASTR1821 rendering/duplicate-token-value GOFASTR1822 rendering/repeated-literal GOFASTR1823 rendering/bare-theme-literal GOFASTR1824 rendering/physical-side
GOFASTR1825 rendering/owned-statement-at-rule GOFASTR1826 rendering/flex-reverse
GOFASTR1901 permissions/unscoped-pii GOFASTR1902 permissions/unguarded-mutation GOFASTR1903 permissions/auth-not-wired GOFASTR1904 permissions/unregistered-permission
GOFASTR2001 ai/handrolled-crud GOFASTR2002 ai/handrolled-battery GOFASTR2003 ai/raw-sql-over-repository GOFASTR2004 ai/entity-route-by-hand
GOFASTR2005 ai/handrolled-component GOFASTR2006 ai/handrolled-script
GOFASTR2201 quality/cognitive-complexity GOFASTR2202 quality/duplicate-code GOFASTR2203 quality/conflict-marker GOFASTR2204 quality/process-artifact-markdown GOFASTR2205 quality/test-file-sprawl GOFASTR2206 quality/local-path-leak
`

// sweepRetiredRuleIDs holds deleted IDs; none may be issued again.
var sweepRetiredRuleIDs = map[string]bool{}

func parsePinnedRuleIDs() map[string]string {
	fields := strings.Fields(sweepPinnedRuleSpec)
	out := make(map[string]string, len(fields)/2)
	for i := 0; i+1 < len(fields); i += 2 {
		out[fields[i]] = fields[i+1]
	}
	return out
}

func checkPinnedRuleID(t *testing.T, id, slug string) {
	t.Helper()
	if sweepRetiredRuleIDs[id] {
		if _, ok := LookupRule(id); ok {
			t.Errorf("retired rule ID %s is in the catalog again", id)
		}
		return
	}
	r, ok := LookupRule(id)
	if !ok {
		t.Errorf("rule %s (%s) left the catalog: move it to sweepRetiredRuleIDs, never reuse the number", id, slug)
		return
	}
	if r.Slug != slug {
		t.Errorf("rule ID %s now names %q, it was issued for %q", id, r.Slug, slug)
	}
}

func TestSweepEngineRuleIDsAreNeverRecycled(t *testing.T) {
	pinned := parsePinnedRuleIDs()
	for id, slug := range pinned {
		checkPinnedRuleID(t, id, slug)
	}
	for _, r := range AllRules() {
		if strings.HasPrefix(r.ID, "GOFASTR") && pinned[r.ID] == "" && sweepRetiredRuleIDs[r.ID] {
			t.Errorf("rule %s reuses a retired ID", r.ID)
		}
	}
}

func TestSweepEngineRegisterRulesRequiresEveryDocField(t *testing.T) {
	mutations := map[string]func(*Rule){
		"Title": func(r *Rule) { r.Title = " " }, "Summary": func(r *Rule) { r.Summary = "" },
		"Why": func(r *Rule) { r.Why = "" }, "Fix": func(r *Rule) { r.Fix = "" },
		"Doc": func(r *Rule) { r.Doc = "" }, "Examples": func(r *Rule) { r.Examples = nil },
		"Example.Bad": func(r *Rule) { r.Examples = []Example{{Good: "g"}} },
		"SeverityOff": func(r *Rule) { r.Severity = SeverityOff },
	}
	for name, mutate := range mutations {
		r := sweepValidRule("SWEEPA101")
		mutate(&r)
		if err := validateRule(r); err == nil {
			t.Errorf("a rule with a bad %s was accepted", name)
		}
	}
	if err := validateRule(sweepValidRule("SWEEPA102")); err != nil {
		t.Fatalf("valid control rule refused: %v", err)
	}
}

func TestRuleWithoutAnExampleIsRejected(t *testing.T) {
	base := Rule{
		ID: "GOFASTR1099", Slug: "routing/example-gate-fixture", Title: "Fixture",
		Capability: CapRouting, Severity: SeverityWarn, Summary: "s", Why: "w", Fix: "f", Doc: "routing",
	}
	if err := validateRule(base); err == nil || !strings.Contains(err.Error(), "Example is required") {
		t.Errorf("empty examples err = %v", err)
	}
	withEx := base
	withEx.Examples = []Example{{Bad: "b", Good: "g"}}
	if err := validateRule(withEx); err != nil {
		t.Errorf("valid example rejected: %v", err)
	}
	halfEx := base
	halfEx.Examples = []Example{{Bad: "b"}}
	if err := validateRule(halfEx); err == nil {
		t.Error("example without Good accepted")
	}
}

func TestGofastrLookalikePrefixIsALegalCustomPrefix(t *testing.T) {
	defer func() {
		if rec := recover(); rec != nil {
			t.Fatalf("legal custom prefix panicked: %v", rec)
		}
	}()
	r := sweepValidRule("GOFASTRA123")
	r.Slug = "data/lookalike-prefix"
	registerRuleForTest(t, r)
}

func TestCustomPrefixSkipsTheBlockCheckGofastrKeepsIt(t *testing.T) {
	out := sweepValidRule("GOFASTR9901")
	out.Slug = "data/x-rule"
	func() {
		defer func() {
			if recover() == nil {
				t.Error("GOFASTR ID outside capability block accepted")
			}
		}()
		registerRuleForTest(t, out)
	}()
	ok := sweepValidRule("ACME999")
	ok.Slug = "data/x-rule-ok"
	registerRuleForTest(t, ok)
}

func TestAnalyzerCapabilitiesDerivedFromRules(t *testing.T) {
	a := &Analyzer{
		Name: "test-capabilities", Doc: "spans two capabilities",
		Rules: []string{RuleSQLStringConcat, RuleUnguardedMutation},
		Run:   func(*Pass) ([]Diagnostic, error) { return nil, nil },
	}
	caps := a.Capabilities()
	if len(caps) != 2 || caps[0] != CapPermissions || caps[1] != CapSecurity {
		t.Fatalf("capabilities = %v, want [permissions security]", caps)
	}
}

func TestSuggestRulesHandlesAMistypedID(t *testing.T) {
	if got := SuggestRules("GOFASTR1oo2"); len(got) == 0 || !strings.Contains(got[0], RuleColonPathParam) {
		t.Errorf("closest match did not rank first: %v", got)
	}
}

func TestSuggestRulesRanksClosestFirst(t *testing.T) {
	rule := mustRule(t, RuleHardcodedSecret)
	typo := rule.Slug[:len(rule.Slug)-1] + "x"
	got := SuggestRules(typo)
	if len(got) == 0 || !strings.Contains(got[0], rule.ID) || len(got) > 5 {
		t.Errorf("SuggestRules(%q) = %v", typo, got)
	}
}

func TestSuggestRulesStaysSilentOnAWildGuess(t *testing.T) {
	for _, in := range []string{"zzzzzzzzzzzz", ""} {
		if got := SuggestRules(in); len(got) != 0 {
			t.Errorf("SuggestRules(%q) = %v, want empty", in, got)
		}
	}
}

func TestSuggestRulesPrefersSubstringMatches(t *testing.T) {
	if got := SuggestRules("colon-path"); len(got) != 1 || !strings.Contains(got[0], RuleColonPathParam) {
		t.Errorf("partial slug = %v", got)
	}
}

func TestSuggestRulesBoundedOnHugeNeedle(t *testing.T) {
	needle := strings.Repeat("x", 4<<20)
	start := time.Now()
	SuggestRules(needle)
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("SECURITY: [complexity] SuggestRules took %v on %d bytes", d, len(needle))
	}
}

func TestSweepEngineSuggestRulesKeepsTheDistanceRanking(t *testing.T) {
	if got := SuggestRules("gofastr2x03"); len(got) == 0 || !strings.HasPrefix(got[0], RuleRawSQLOverRepo+" ") {
		t.Errorf("closest match not first: %v", got)
	}
}

func TestSweepEngineSuggestRulesCapsTheEditBudgetAtThree(t *testing.T) {
	for _, s := range SuggestRules("routing/unxxxxed-route") {
		if strings.Contains(s, "routing/untested-route") {
			t.Errorf("four-edit guess suggested: %v", s)
		}
	}
}

func TestParseCapabilityAcceptsAliases(t *testing.T) {
	cases := map[string]Capability{
		"a11y": CapAccessibility, "accessibility": CapAccessibility,
		"sec": CapSecurity, "perf": CapPerformance, "arch": CapArchitecture,
		"tests": CapTesting, "coverage": CapTesting, "authz": CapPermissions,
		"entity": CapEntities, "routes": CapRouting, "ui": CapRendering,
		"db": CapData, "guidance": CapAI, "meta": CapMeta, "  SECURITY  ": CapSecurity,
	}
	for in, want := range cases {
		if got, err := ParseCapability(in); err != nil || got != want {
			t.Errorf("ParseCapability(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := ParseCapability("nonsense"); err == nil {
		t.Error("unknown capability accepted")
	}
}

func TestCapabilitiesAreOrderedAndComplete(t *testing.T) {
	caps := Capabilities()
	if len(caps) == 0 {
		t.Fatal("no capabilities")
	}
	seen := map[Capability]bool{}
	for i, c := range caps {
		if !c.Valid() || c.Order() != i || seen[c] || c.Title() == "" {
			t.Errorf("invalid capability %q at %d", c, i)
		}
		seen[c] = true
	}
	for _, r := range AllRules() {
		if !seen[r.Capability] {
			t.Errorf("%s uses unlisted capability %q", r.ID, r.Capability)
		}
	}
	caps[0] = Capability("mutated")
	if Capabilities()[0] == Capability("mutated") {
		t.Error("Capabilities() exposed backing array")
	}
}

func TestUnknownCapabilitySortsLast(t *testing.T) {
	u := Capability("invented")
	if u.Valid() || u.Order() < len(Capabilities()) {
		t.Errorf("unknown capability valid=%v order=%d", u.Valid(), u.Order())
	}
}

func TestMatchGlob(t *testing.T) {
	matched := [][2]string{
		{"cmd/**", "cmd/gofastr/main.go"}, {"**/testdata/**", "a/b/testdata/c/d.go"},
		{"*.go", "main.go"}, {"**/*.go", "cmd/main.go"}, {"testdata", "a/testdata/b.go"},
		{"cmd/", "cmd/a/b.go"}, {"core/**", "core"}, {"core/**", "core/router/x.go"},
		{"a/*/c", "a/b/c"}, {`cmd\**`, "cmd/gofastr/main.go"}, {"ab**", "ab"},
		{`examples\site\styles.go`, "examples/site/styles.go"},
	}
	unmatched := [][2]string{
		{"cmd/**", "internal/cmd/x.go"}, {"**/testdata/**", "a/b/test/c.go"},
		{"*.go", "cmd/main.go"}, {"testdata", "a/testdatax/b.go"},
		{"a/*/c", "a/b/x/c"}, {"", "anything"}, {`cmd\**`, "internal/x.go"},
	}
	for _, p := range matched {
		if !matchGlob(p[0], p[1]) {
			t.Errorf("matchGlob(%q, %q) = false, want true", p[0], p[1])
		}
	}
	for _, p := range unmatched {
		if matchGlob(p[0], p[1]) {
			t.Errorf("matchGlob(%q, %q) = true, want false", p[0], p[1])
		}
	}
}

func TestMatchPathIsExported(t *testing.T) {
	if !MatchPath("core/**", "core/router") || MatchPath("core/**", "framework/app") {
		t.Error("MatchPath mismatch")
	}
}

func TestMatchPathRootAnchors(t *testing.T) {
	for _, pattern := range []string{"/gen/**", "/gen/", "/gen", "/gen/*.go"} {
		if !MatchPath(pattern, "gen/bad.go") && pattern != "/gen" {
			t.Errorf("%q did not match root subtree", pattern)
		}
		if MatchPath(pattern, "nested/gen/bad.go") {
			t.Errorf("%q matched nested subtree", pattern)
		}
	}
	if !MatchPath("/gen", "gen") || MatchPath("/gen", "nested/gen") {
		t.Error("literal root anchor lost its anchoring")
	}
}

func TestGlobTraversalPatternsInert(t *testing.T) {
	for _, pat := range []string{"..", "../**", "../a.go", `..\..\a.go`, "a/../../b.go", ""} {
		for _, p := range []string{"a.go", "a/b.go", "core/handler.go", "dist/x.go", "a/b/c/d.go"} {
			if matchGlob(pat, p) {
				t.Errorf("SECURITY: [traversal] %q matched %q", pat, p)
			}
		}
	}
	if !matchGlob("core/**", "core/handler/x.go") || !matchGlob("core/**", "core") || !MatchPath("core/*", "core/router") {
		t.Error("premise broken: glob matching")
	}
}

func TestDefaultConfigEnforcesEverything(t *testing.T) {
	cfg := DefaultConfig()
	for _, r := range AllRules() {
		if cfg.SeverityFor(r) != r.Severity || !cfg.Enabled(r) {
			t.Errorf("%s: default severity=%v enabled=%v", r.ID, cfg.SeverityFor(r), cfg.Enabled(r))
		}
	}
	if cfg.FailOn != SeverityError {
		t.Errorf("FailOn = %v, want error", cfg.FailOn)
	}
}

func TestSweepConfigDefaultDemandsEveryCoverageKind(t *testing.T) {
	if c := DefaultConfig().Coverage; !c.Routes || !c.Permissions || !c.Entities || c.MinimumSet {
		t.Errorf("default coverage not strict: %+v", c)
	}
}

func TestConfigRelaxations(t *testing.T) {
	cfg := mustLoadSettings(t, `contracts:
  exempt: ["vendorized/**"]
  performance: warn
  rules:
    GOFASTR1003: "off"
    security/html-concat:
      severity: warn
      exempt: ["templates/**"]
  coverage:
    minimum: 85
    routes: false
`)
	perf, untested, htmlConcat := mustRule(t, RuleRegexpCompilePerCall), mustRule(t, RuleUntestedRoute), mustRule(t, RuleHTMLConcat)
	if cfg.SeverityFor(perf) != SeverityWarn || cfg.Enabled(untested) || cfg.SeverityFor(htmlConcat) != SeverityWarn {
		t.Errorf("overrides not applied: perf=%v untested=%v html=%v", cfg.SeverityFor(perf), cfg.Enabled(untested), cfg.SeverityFor(htmlConcat))
	}
	if !cfg.ExemptFor(htmlConcat, "templates/page.go") || cfg.ExemptFor(perf, "templates/page.go") || !cfg.ExemptPath("vendorized/x.go") {
		t.Error("exemption scopes broken")
	}
	if !cfg.Coverage.MinimumSet || cfg.Coverage.Minimum != 85 || cfg.Coverage.Routes || len(cfg.Relaxations()) < 4 {
		t.Errorf("coverage=%+v relaxations=%v", cfg.Coverage, cfg.Relaxations())
	}
}

func TestRelaxationsListEveryExemptionForm(t *testing.T) {
	cfg := mustLoadSettings(t, "contracts:\n  exempt: [\"vendor/**\"]\n  rules:\n    GOFASTR1403:\n      exempt: [\"gen/**\"]\n  security:\n    exempt: [\"legacy/**\"]\n")
	assertContainsAll(t, strings.Join(cfg.Relaxations(), "\n"), "vendor/**", "GOFASTR1403", "gen/**", "security", "legacy/**")
}

func TestConfigRejectsUnknownRule(t *testing.T) {
	mustRejectSettings(t, "contracts:\n  rules:\n    GOFASTR9999: off\n", "GOFASTR9999")
}

func TestConfigHomoglyphRuleKeyRejected(t *testing.T) {
	mustRejectSettings(t, "contracts:\n  rules:\n    gofaſtr1003: off\n", "")
}

func TestConfigIgnoresAppSpecWithoutContractsBlock(t *testing.T) {
	dir := t.TempDir()
	writeTemp(t, dir, "gofastr.yml", "app:\n  name: demo\nentities:\n  - name: posts\n")
	if cfg, err := LoadConfig(dir, ""); err != nil || cfg.Path != "" {
		t.Fatalf("LoadConfig = %+v, %v", cfg, err)
	}
}

func TestConfigIgnoresContractsBlockInAppSpec(t *testing.T) {
	dir := t.TempDir()
	writeTemp(t, dir, "gofastr.yml", "app:\n  name: demo\ncontracts:\n  performance: \"off\"\n")
	cfg, err := LoadConfig(dir, "")
	if err != nil || !cfg.Enabled(mustRule(t, RuleRegexpCompilePerCall)) {
		t.Fatalf("gofastr.yml relaxed a rule: cfg=%+v err=%v", cfg, err)
	}
}

func TestConfigRefusesRetiredContractsFile(t *testing.T) {
	dir := t.TempDir()
	writeTemp(t, dir, "gofastr.contracts.yml", "contracts:\n  performance: \"off\"\n")
	if _, err := LoadConfig(dir, ""); err == nil || !strings.Contains(err.Error(), "gofastr.contracts.yml is no longer read") {
		t.Fatalf("err = %v", err)
	}
}

func TestMalformedConfigIsAnError(t *testing.T) {
	mustRejectSettings(t, "contracts:\n  rules:\n    GOFASTR1003: banana\n", "")
}

func TestConfigRefusesNonMapSection(t *testing.T) {
	mustRejectSettings(t, "contracts:\n  - strict: true\n", "contracts must be a map")
}

func TestSweepConfigUnknownSeverityIsAnError(t *testing.T) {
	mustRejectSettings(t, "contracts:\n  rules:\n    GOFASTR1003: warnn\n", "unknown severity")
}

func TestSweepConfigUnknownKeyIsAnError(t *testing.T) {
	mustRejectSettings(t, "contracts:\n  stirct: true\n", "unknown contracts key")
}

func TestSweepConfigRuleOverrideBeatsCapabilityOverride(t *testing.T) {
	cfg := mustLoadSettings(t, "contracts:\n  security: \"off\"\n  rules:\n    GOFASTR1403: warn\n")
	html := mustRule(t, RuleHTMLConcat)
	if cfg.SeverityFor(html) != SeverityWarn {
		t.Errorf("rule override lost: %v", cfg.SeverityFor(html))
	}
	for _, r := range RulesFor(CapSecurity) {
		if r.ID != html.ID && cfg.Enabled(r) {
			t.Errorf("capability off missed %s", r.ID)
		}
	}
}

func TestArchitectureConfigParses(t *testing.T) {
	cfg := mustLoadSettings(t, `contracts:
  architecture:
    layers:
      - name: app
        packages: ["app/**"]
      - name: core
        packages: ["core/**", "shared/**"]
    forbid:
      - from: "core/**"
        to: "app/**"
        reason: "core must not know about the app"
`)
	a := cfg.Architecture
	if !a.Configured() || len(a.Layers) != 2 || a.Layers[0].Name != "app" || a.Layers[1].Name != "core" || len(a.Layers[1].Packages) != 2 {
		t.Fatalf("layers = %+v", a.Layers)
	}
	if len(a.Forbid) != 1 || a.Forbid[0].From != "core/**" || a.Forbid[0].To != "app/**" || a.Forbid[0].Reason == "" {
		t.Errorf("forbid = %+v", a.Forbid)
	}
}

func TestUnconfiguredArchitectureIsSilent(t *testing.T) {
	if DefaultConfig().Architecture.Configured() {
		t.Error("default config claims an architecture")
	}
}

func TestLayerWithoutPackagesIsAnError(t *testing.T) {
	mustRejectSettings(t, "contracts:\n  architecture:\n    layers:\n      - name: app\n", "")
}

func TestCapabilityBlockFormsParse(t *testing.T) {
	sqlConcat := mustRule(t, RuleSQLStringConcat)
	if sqlConcat.Severity != SeverityError {
		t.Fatalf("premise broken: %s defaults to %v", sqlConcat.ID, sqlConcat.Severity)
	}
	for _, c := range []struct {
		body string
		want Severity
	}{
		{"contracts:\n  capabilities:\n    security: warn\n", SeverityWarn},
		{"contracts:\n  capabilities:\n    security: false\n", SeverityOff},
		{"contracts:\n  capabilities:\n    security:\n      enabled: false\n", SeverityOff},
		{"contracts:\n  capabilities:\n    security:\n      severity: info\n      exempt: [\"gen/**\"]\n", SeverityInfo},
		{"contracts:\n  security: warn\n", SeverityWarn},
	} {
		if got := mustLoadSettings(t, c.body).SeverityFor(sqlConcat); got != c.want {
			t.Errorf("%q -> %v, want %v", c.body, got, c.want)
		}
	}
}

func TestDisabledSettingWinsOverSeverityInTheSameMap(t *testing.T) {
	rule := mustRule(t, RuleSQLStringConcat)
	for _, c := range []struct {
		name, section string
		want          Severity
	}{
		{"capability", "  security:\n    enabled: false\n    severity: warn\n", SeverityOff},
		{"rule", "  rules:\n    GOFASTR1401:\n      severity: warn\n      enabled: false\n", SeverityOff},
		{"enabled rule", "  rules:\n    GOFASTR1401:\n      enabled: true\n      severity: warn\n", SeverityWarn},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := mustLoadSettings(t, "contracts:\n"+c.section).SeverityFor(rule); got != c.want {
				t.Errorf("severity = %v, want %v", got, c.want)
			}
		})
	}
}

func TestCapabilityExemptAppliesOnlyToItsCapability(t *testing.T) {
	cfg := mustLoadSettings(t, "contracts:\n  capabilities:\n    security:\n      exempt: [\"gen/**\"]\n")
	if !cfg.ExemptFor(mustRule(t, RuleSQLStringConcat), "gen/db.go") || cfg.ExemptFor(mustRule(t, RuleColonPathParam), "gen/db.go") {
		t.Error("capability exempt scope broken")
	}
}

func TestFailOnOffIsRejected(t *testing.T) {
	mustRejectSettings(t, "contracts:\n  fail-on: \"off\"\n", "")
}

func TestStrictLowersTheFailFloor(t *testing.T) {
	if got := mustLoadSettings(t, "contracts:\n  strict: true\n").FailOn; got != SeverityWarn {
		t.Errorf("FailOn = %v, want warn", got)
	}
}

func TestConfigCanEscalateNotOnlyRelax(t *testing.T) {
	cfg := mustLoadSettings(t, "contracts:\n  rules:\n    GOFASTR1502: error\n  routing: error\n")
	loop, untested := mustRule(t, RuleQueryInLoop), mustRule(t, RuleUntestedRoute)
	if loop.Severity != SeverityWarn {
		t.Fatalf("premise broken: %s defaults to %v", loop.ID, loop.Severity)
	}
	if cfg.SeverityFor(loop) != SeverityError || cfg.SeverityFor(untested) != SeverityError || len(cfg.Relaxations()) == 0 {
		t.Errorf("escalation failed: loop=%v untested=%v relaxations=%v", cfg.SeverityFor(loop), cfg.SeverityFor(untested), cfg.Relaxations())
	}
}

func TestCoverageMinimumMustBeFinite(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "contracts.yml")
	for _, spelling := range []string{"NaN", `"NaN"`, ".nan", "Inf", `"-Inf"`} {
		t.Run(spelling, func(t *testing.T) {
			if err := os.WriteFile(path, []byte("contracts:\n  coverage:\n    minimum: "+spelling+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadConfig(root, path); err == nil {
				t.Fatalf("accepted non-finite minimum %s", spelling)
			}
		})
	}
}

var settingsRejections = []struct{ name, yml, wantSub string }{
	{"exempt map", "contracts:\n  exempt:\n    a: b\n", "expected a string or a list of strings"},
	{"exempt nested list", "contracts:\n  exempt:\n    - [a]\n", "expected a scalar value"},
	{"strict word", "contracts:\n  strict: maybe\n", `expected true or false, got "maybe"`},
	{"strict list", "contracts:\n  strict: [a]\n", "expected a scalar value"},
	{"fail-on list", "contracts:\n  fail-on: [a]\n", "expected a scalar value"},
	{"fail-on word", "contracts:\n  fail_on: banana\n", "unknown severity"},
	{"coverage scalar", "contracts:\n  coverage: 5\n", "coverage must be a map"},
	{"coverage minimum word", "contracts:\n  coverage:\n    minimum: abc\n", `expected a number, got "abc"`},
	{"coverage minimum list", "contracts:\n  coverage:\n    minimum: [1]\n", "expected a scalar value"},
	{"coverage minimum range", "contracts:\n  coverage:\n    minimum: 120\n", "is not a percentage"},
	{"coverage profile list", "contracts:\n  coverage:\n    profile: [a]\n", "expected a scalar value"},
	{"coverage routes word", "contracts:\n  coverage:\n    routes: maybe\n", "expected true or false"},
	{"coverage unknown key", "contracts:\n  coverage:\n    bogus: 1\n", `unknown coverage key "bogus"`},
	{"architecture scalar", "contracts:\n  architecture: 5\n", "architecture must be a map"},
	{"architecture unknown key", "contracts:\n  architecture:\n    bogus: 1\n", `unknown architecture key "bogus"`},
	{"forbid scalar", "contracts:\n  architecture:\n    forbid: 5\n", "architecture.forbid must be a list"},
	{"forbid scalar entry", "contracts:\n  architecture:\n    forbid: [x]\n", "each forbid entry must be a map with from/to"},
	{"forbid without from", "contracts:\n  architecture:\n    forbid:\n      - to: b\n", `missing "from"`},
	{"forbid without to", "contracts:\n  architecture:\n    forbid:\n      - from: a\n", `missing "to"`},
	{"layers scalar", "contracts:\n  architecture:\n    layers: 5\n", "layers must be an ordered list"},
	{"layers scalar entry", "contracts:\n  layers: [x]\n", "each layer needs a name and packages"},
	{"layer without name", "contracts:\n  layers:\n    - packages: [a]\n", `missing "name"`},
	{"layer packages map", "contracts:\n  layers:\n    - name: app\n      packages:\n        a: b\n", "expected a string or a list of strings"},
	{"capabilities scalar", "contracts:\n  capabilities: 5\n", "capabilities must be a map"},
	{"capabilities unknown", "contracts:\n  capabilities:\n    bogus: warn\n", "bogus"},
	{"capabilities entry list", "contracts:\n  capabilities:\n    security: [a]\n", `capability "security" must be a severity or a map`},
	{"capability list", "contracts:\n  security: [a]\n", `capability "security" must be a severity or a map`},
	{"capability enabled word", "contracts:\n  security:\n    enabled: maybe\n", "expected true or false"},
	{"capability severity list", "contracts:\n  security:\n    severity: [a]\n", "expected a scalar value"},
	{"capability severity word", "contracts:\n  security:\n    severity: banana\n", "security: unknown severity"},
	{"capability exempt map", "contracts:\n  security:\n    exempt:\n      a: b\n", "expected a string or a list of strings"},
	{"capability unknown key", "contracts:\n  security:\n    bogus: 1\n", `unknown key "bogus" under capability "security"`},
	{"coverage key outside testing", "contracts:\n  security:\n    minimum: 80\n", `unknown key "minimum" under capability "security"`},
	{"rules scalar", "contracts:\n  rules: 5\n", "rules must be a map of rule ID to severity"},
	{"rule unknown key", "contracts:\n  rules:\n    GOFASTR1403:\n      bogus: 1\n", `unknown key "bogus" under rule GOFASTR1403`},
	{"promote unknown rule", "code_audit:\n  promote: [NOPE9999]\n", `code_audit.promote: unknown rule "NOPE9999"`},
	{"demote unknown rule", "code_audit:\n  demote: [NOPE9999]\n", `code_audit.demote: unknown rule "NOPE9999"`},
	{"promote map", "code_audit:\n  promote:\n    a: b\n", "expected a string or a list of strings"},
}

func TestConfigRejectsMalformedValues(t *testing.T) {
	for _, tc := range settingsRejections {
		t.Run(tc.name, func(t *testing.T) { mustRejectSettings(t, tc.yml, tc.wantSub) })
	}
}

func TestConfigExplicitPathMustExist(t *testing.T) {
	_, err := LoadConfig(t.TempDir(), filepath.Join(t.TempDir(), "absent.yml"))
	if err == nil || !strings.Contains(err.Error(), "read contracts config") {
		t.Fatalf("LoadConfig(missing explicit path) err = %v", err)
	}
}

func TestConfigScalarSpellingsParse(t *testing.T) {
	cfg := mustLoadSettings(t, `contracts:
  exclude: vendor/**
  strict: "yes"
  coverage:
    min: "85%"
    profile: 7
    routes: "no"
    permissions: "0"
    entities: false
  rules:
    GOFASTR1403: false
    GOFASTR1902: true
  architecture:
    forbid:
      - from: ui/**
        to: data/**
        reason: go through the service layer
`)
	if len(cfg.Exempt) != 1 || cfg.Exempt[0] != "vendor/**" || cfg.FailOn != SeverityWarn {
		t.Errorf("exempt=%v failOn=%v", cfg.Exempt, cfg.FailOn)
	}
	want := CoverageConfig{Minimum: 85, MinimumSet: true, Profile: "7"}
	if cfg.Coverage != want {
		t.Errorf("coverage = %+v, want %+v", cfg.Coverage, want)
	}
	if cfg.SeverityFor(mustRule(t, RuleHTMLConcat)) != SeverityOff || cfg.SeverityFor(mustRule(t, RuleUnguardedMutation)) != SeverityError {
		t.Errorf("boolean rule severities not applied: %v", cfg.Relaxations())
	}
	wantForbid := ForbidRule{From: "ui/**", To: "data/**", Reason: "go through the service layer"}
	if len(cfg.Architecture.Forbid) != 1 || cfg.Architecture.Forbid[0] != wantForbid || !cfg.Architecture.Configured() {
		t.Errorf("forbid = %+v", cfg.Architecture.Forbid)
	}
}

func TestConfigCoverageAliasesAndTopLevelLayers(t *testing.T) {
	cfg := mustLoadSettings(t, "contracts:\n  strict: \"off\"\n  fail_on: info\n  testing:\n    line-minimum: 72.5\n    routes: false\n  layers:\n    - name: app\n      packages: app/**\n    - name: core\n      packages: [core/**, \" \"]\n")
	if cfg.FailOn != SeverityInfo || cfg.Coverage.Minimum != 72.5 || !cfg.Coverage.MinimumSet || cfg.Coverage.Routes || !cfg.Coverage.Entities {
		t.Errorf("failOn=%v coverage=%+v", cfg.FailOn, cfg.Coverage)
	}
	layers := cfg.Architecture.Layers
	if len(layers) != 2 || layers[0].Name != "app" || len(layers[0].Packages) != 1 || layers[0].Packages[0] != "app/**" || len(layers[1].Packages) != 1 {
		t.Errorf("layers = %+v", layers)
	}
	if empty := mustLoadSettings(t, "contracts:\n  exempt: \"\"\n  coverage:\n    profile: 1.5\n"); len(empty.Exempt) != 0 || empty.Coverage.Profile != "1.5" {
		t.Errorf("exempt=%v profile=%q", empty.Exempt, empty.Coverage.Profile)
	}
	if got := mustLoadSettings(t, "contracts:\n  coverage:\n    profile: true\n").Coverage.Profile; got != "true" {
		t.Errorf("boolean profile = %q", got)
	}
	if got := mustLoadSettings(t, "contracts:\n  coverage:\n    profile: ~\n").Coverage.Profile; got != "" {
		t.Errorf("null profile = %q", got)
	}
}

func TestCodeAuditLanesMoveRuleSeverity(t *testing.T) {
	cfg := mustLoadSettings(t, "code_audit:\n  promote: [GOFASTR1902]\n  demote: GOFASTR1403\n")
	if cfg.Path == "" || cfg.SeverityFor(mustRule(t, RuleUnguardedMutation)) != SeverityError || cfg.SeverityFor(mustRule(t, RuleHTMLConcat)) != SeverityInfo {
		t.Errorf("path=%q relaxations=%v", cfg.Path, cfg.Relaxations())
	}
	if scalar := mustLoadSettings(t, "code_audit: nothing\n"); len(scalar.Relaxations()) != 0 {
		t.Errorf("a scalar code_audit section changed severities: %v", scalar.Relaxations())
	}
}

func TestNilConfigAndEmptyPathAreNeverExempt(t *testing.T) {
	rule := mustRule(t, RuleHTMLConcat)
	var none *Config
	if none.SeverityFor(rule) != rule.Severity || none.ExemptFor(rule, "a.go") || none.ExemptPath("a.go") || none.Relaxations() != nil {
		t.Error("nil config relaxed a rule")
	}
	cfg := mustLoadSettings(t, "contracts:\n  exempt: [\"**\"]\n")
	if cfg.ExemptFor(rule, "") || !cfg.ExemptFor(rule, "a.go") {
		t.Error("ExemptFor: a fileless finding must stay, a matching path must be exempt")
	}
}

// Report narrowing, Apply safety, output formats (Text/JSON/SARIF/Explain), and Baseline ratchet.

func TestOnlyNarrowsToTheNamedRules(t *testing.T) {
	r := &Report{
		Root: "/tmp/x", FailOn: SeverityWarn, Suppressed: 7, Baselined: 3,
		Diagnostics: []Diagnostic{diag("GOFASTR1002", "a.go"), diag("GOFASTR1400", "b.go"), diag("GOFASTR1002", "c.go")},
	}
	got := r.Only("GOFASTR1002")
	if len(got.Diagnostics) != 2 || got.Root != r.Root || got.FailOn != r.FailOn || got.Suppressed != 0 || got.Baselined != 0 || len(r.Diagnostics) != 3 {
		t.Fatalf("Only() = %+v", got)
	}
	for _, d := range got.Diagnostics {
		if d.RuleID != "GOFASTR1002" {
			t.Errorf("leaked %s", d.RuleID)
		}
	}
}

func TestOnlyAcceptsASlug(t *testing.T) {
	rule := mustRule(t, "GOFASTR1002")
	r := &Report{Diagnostics: []Diagnostic{diag("GOFASTR1002", "a.go"), diag("GOFASTR1400", "b.go")}}
	if n := len(r.Only(rule.Slug).Diagnostics); n != 1 {
		t.Fatalf("slug %q selected %d, want 1", rule.Slug, n)
	}
}

func TestOnlyUnknownRuleSelectsNothing(t *testing.T) {
	r := &Report{Diagnostics: []Diagnostic{diag("GOFASTR1002", "a.go"), diag("GOFASTR1400", "b.go")}}
	if len(r.Only("GOFASTR9999").Diagnostics) != 0 || len(r.Only().Diagnostics) != 0 {
		t.Fatal("unknown/empty rule selected diagnostics")
	}
}

func TestOnlyRecomputesTheDerivedTallies(t *testing.T) {
	full := &Report{
		FailOn: SeverityWarn,
		Diagnostics: []Diagnostic{
			{RuleID: "GOFASTR1002", Severity: SeverityError, Capability: CapRouting, File: "a.go", Line: 1},
			{RuleID: "GOFASTR1400", Severity: SeverityError, Capability: CapSecurity, File: "b.go", Line: 2},
		},
	}
	full.summarize()
	got := full.Only("GOFASTR1002")
	if full.Counts.Errors != 2 || got.Counts.Errors != 1 || got.Passed() {
		t.Fatalf("tallies mismatch: full=%+v got=%+v", full.Counts, got.Counts)
	}
	for _, c := range got.Summary {
		if c.Capability == CapSecurity && c.Total() > 0 {
			t.Errorf("security survived narrowing: %+v", c)
		}
	}
	if empty := full.Only(RuleInsecureCookie); empty.Counts.Errors != 0 || !empty.Passed() {
		t.Errorf("empty narrowed report should pass: %+v", empty.Counts)
	}
}

func TestOnlyReportsAnUnknownRuleName(t *testing.T) {
	narrowed := baselineReport(map[string]int{RuleUnguardedMutation + "|main.go": 1}).Only("ACMETYPO999")
	if len(narrowed.Diagnostics) != 0 || len(narrowed.Errors) == 0 || narrowed.Passed() {
		t.Fatalf("unknown rule narrowing = %+v", narrowed)
	}
}

func TestOnlyFilesTreatsNilAsNoRestriction(t *testing.T) {
	r := &Report{
		FailOn: SeverityWarn,
		Diagnostics: []Diagnostic{
			{RuleID: "GOFASTR1005", Severity: SeverityError, File: "a.go", Line: 1},
			{RuleID: "GOFASTR1005", Severity: SeverityError, File: "b.go", Line: 2},
		},
	}
	r.summarize()
	if len(r.OnlyFiles(nil).Diagnostics) != 2 || len(r.OnlyFiles(map[string]bool{}).Diagnostics) != 0 {
		t.Fatal("nil vs empty file set mismatch")
	}
	r.Deferred = []DeferredRequirement{{Status: "pending"}}
	if got := r.OnlyFiles(nil); len(got.Deferred) != 1 || &got.Deferred[0] == &r.Deferred[0] {
		t.Fatal("file filtering must preserve an independent production checklist")
	}
	got := r.OnlyFiles(map[string]bool{"a.go": true})
	if len(got.Diagnostics) != 1 || got.Diagnostics[0].File != "a.go" || got.Counts.Errors != 1 || len(r.Diagnostics) != 2 {
		t.Errorf("OnlyFiles mismatch: %+v", got)
	}
}

func TestNarrowingKeepsRunWideState(t *testing.T) {
	full := &Report{
		FailOn: SeverityWarn, Errors: []string{"routing: panic: boom"}, Unparsed: 2,
		Relaxations: []string{"rule GOFASTR1101 → info"}, Vet: &VetResult{Ran: true, Passed: true},
		Diagnostics: []Diagnostic{{RuleID: "GOFASTR1002", Severity: SeverityError, File: "a.go", Line: 1}},
	}
	full.summarize()
	for name, got := range map[string]*Report{"Only": full.Only("GOFASTR1002"), "OnlyFiles": full.OnlyFiles(map[string]bool{"a.go": true})} {
		if got.Passed() || len(got.Errors) != 1 || got.Unparsed != 2 || len(got.Relaxations) != 1 || got.Vet == nil {
			t.Errorf("%s dropped run-wide state: %+v", name, got)
		}
	}
	full.Suppressed, full.Baselined, full.OutsideChange = 7, 3, 41
	got := full.Only("GOFASTR1002")
	if got.Suppressed != 0 || got.Baselined != 0 || got.OutsideChange != 0 {
		t.Errorf("whole-run counts leaked: %+v", got)
	}
	got.Errors = append(got.Errors, "injected")
	if len(full.Errors) != 1 {
		t.Error("narrowed copy shares Errors slice")
	}
}

func TestPassedAccountsForTheVetStage(t *testing.T) {
	for _, c := range []struct {
		name string
		vet  *VetResult
		want bool
	}{
		{"nil", nil, true},
		{"passed", &VetResult{Ran: true, Passed: true}, true},
		{"failed", &VetResult{Ran: true, Passed: false}, false},
		{"skipped", &VetResult{Ran: false, Skipped: "--no-vet"}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := (&Report{FailOn: SeverityWarn, Vet: c.vet}).Passed(); got != c.want {
				t.Errorf("Passed() = %v, want %v", got, c.want)
			}
		})
	}
}

func TestExitCodeAndFailOn(t *testing.T) {
	r := &Report{FailOn: SeverityError, Diagnostics: []Diagnostic{{Severity: SeverityWarn}}}
	if !r.Passed() || r.ExitCode() != 0 {
		t.Error("warnings failed default run")
	}
	r.FailOn = SeverityWarn
	if r.Passed() || r.ExitCode() != 1 {
		t.Error("--strict did not fail warnings")
	}
}

func TestDiagnosticLocationDegradesGracefully(t *testing.T) {
	for _, c := range []struct {
		d    Diagnostic
		want string
	}{
		{Diagnostic{}, "<project>"},
		{Diagnostic{File: "a.go"}, "a.go"},
		{Diagnostic{File: "a.go", Line: 7}, "a.go:7"},
		{Diagnostic{File: "a.go", Line: 7, Column: 3}, "a.go:7:3"},
	} {
		if got := c.d.Location(); got != c.want {
			t.Errorf("Location() = %q, want %q", got, c.want)
		}
	}
}

func TestDiagnosticsSortWorstFirst(t *testing.T) {
	ds := []Diagnostic{
		{Severity: SeverityInfo, Capability: CapRouting, File: "a.go", Line: 1, RuleID: "GOFASTR1003"},
		{Severity: SeverityError, Capability: CapSecurity, File: "z.go", Line: 9, RuleID: "GOFASTR1401"},
		{Severity: SeverityWarn, Capability: CapRouting, File: "a.go", Line: 2, RuleID: "GOFASTR1004"},
		{Severity: SeverityError, Capability: CapRouting, File: "a.go", Line: 5, RuleID: "GOFASTR1001"},
	}
	sortDiagnostics(ds)
	if ds[0].RuleID != "GOFASTR1001" || ds[1].RuleID != "GOFASTR1401" || ds[2].Severity != SeverityWarn || ds[3].Severity != SeverityInfo {
		t.Fatalf("sort broken: %+v", ds)
	}
}

func TestDedupeKeepsFirstOccurrence(t *testing.T) {
	ds := dedupe([]Diagnostic{
		{RuleID: "A", File: "a.go", Line: 1, Message: "same"},
		{RuleID: "A", File: "a.go", Line: 1, Message: "same"},
		{RuleID: "A", File: "a.go", Line: 2, Message: "same"},
		{RuleID: "B", File: "a.go", Line: 1, Message: "same"},
	})
	if len(ds) != 3 {
		t.Fatalf("dedupe left %d, want 3", len(ds))
	}
}

func editReport(root, rule, file string, edits ...TextEdit) *Report {
	return &Report{Root: root, FailOn: SeverityWarn, Diagnostics: []Diagnostic{{
		RuleID: rule, File: file, Line: 1, Fix: &SuggestedFix{Description: "fix", Edits: edits},
	}}}
}

func assertFileContent(t *testing.T, path, want string) {
	t.Helper()
	if got, err := os.ReadFile(path); err != nil || string(got) != want {
		t.Fatalf("%s = %q (err=%v), want %q", path, got, err, want)
	}
}

func TestReportApplyRejectsStaleEdit(t *testing.T) {
	dir := t.TempDir()
	path := writeTemp(t, dir, "a.go", "package a\n")
	if _, err := editReport(dir, RuleNonUppercaseVerb, "a.go", TextEdit{File: "a.go", Start: 0, End: 9999, New: "x"}).Apply(); err == nil {
		t.Fatal("out-of-range edit applied")
	}
	assertFileContent(t, path, "package a\n")
}

func TestReportApplyRejectsChangedContent(t *testing.T) {
	dir := t.TempDir()
	path := writeTemp(t, dir, "a.go", "package abcd\n")
	if _, err := editReport(dir, RuleNonUppercaseVerb, "a.go", TextEdit{File: "a.go", Start: 8, End: 12, Old: "wxyz", New: "PKGX"}).Apply(); err == nil {
		t.Fatal("mismatched Old edit applied")
	}
	assertFileContent(t, path, "package abcd\n")
	if _, err := editReport(dir, RuleNonUppercaseVerb, "a.go", TextEdit{File: "a.go", Start: 8, End: 12, Old: "abcd", New: "pkgx"}).Apply(); err != nil {
		t.Fatalf("matching Old refused: %v", err)
	}
	assertFileContent(t, path, "package pkgx\n")
}

func TestReportApplyRefusesAnEditThatBreaksParsing(t *testing.T) {
	body := "package a\n\nfunc f() {\n}\n"
	dir := t.TempDir()
	path := writeTemp(t, dir, "a.go", body)
	brace := strings.LastIndex(body, "}")
	if _, err := editReport(dir, RuleInsecureCookie, "a.go", TextEdit{File: "a.go", Start: brace, End: brace + 1, Old: "}", New: "\nSecure: true,\n}"}).Apply(); err == nil {
		t.Fatal("parse-breaking edit applied")
	}
	assertFileContent(t, path, body)

	writeTemp(t, dir, "b.go", "package a\n\nfunc f( {\n}\n")
	if _, err := editReport(dir, RuleInsecureCookie, "b.go", TextEdit{File: "b.go", Start: 0, End: 7, Old: "package", New: "package"}).Apply(); err != nil {
		t.Fatalf("already-unparsable input refused: %v", err)
	}
}

func TestReportApplyRejectsOverlap(t *testing.T) {
	dir := t.TempDir()
	writeTemp(t, dir, "a.go", "package aaaa\n")
	r := &Report{Root: dir, Diagnostics: []Diagnostic{
		{RuleID: RuleNonUppercaseVerb, File: "a.go", Fix: &SuggestedFix{Description: "one", Edits: []TextEdit{{File: "a.go", Start: 0, End: 8, New: "x"}}}},
		{RuleID: RuleNonUppercaseVerb, File: "a.go", Fix: &SuggestedFix{Description: "two", Edits: []TextEdit{{File: "a.go", Start: 4, End: 12, New: "y"}}}},
	}}
	if _, err := r.Apply(); err == nil {
		t.Fatal("overlapping edits applied")
	}
}

func TestReportApplyWritesNonOverlappingEdits(t *testing.T) {
	dir := t.TempDir()
	path := writeTemp(t, dir, "a.go", "aaaa bbbb cccc\n")
	r := &Report{Root: dir, Diagnostics: []Diagnostic{
		{RuleID: RuleNonUppercaseVerb, File: "a.go", Fix: &SuggestedFix{Description: "first", Edits: []TextEdit{{File: "a.go", Start: 0, End: 4, New: "AAAA"}}}},
		{RuleID: RuleNonUppercaseVerb, File: "a.go", Fix: &SuggestedFix{Description: "second", Edits: []TextEdit{{File: "a.go", Start: 10, End: 14, New: "CCCC"}}}},
	}}
	if applied, err := r.Apply(); err != nil || len(applied) != 2 {
		t.Fatalf("applied=%d err=%v", len(applied), err)
	}
	assertFileContent(t, path, "AAAA bbbb CCCC\n")
}

func TestApplyRefusesToWriteOutsideTheRoot(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "project")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	const original = "package victim\n\nvar Secret = \"keep\"\n"
	victim := writeTemp(t, parent, "victim.go", original)
	at := strings.Index(original, `"keep"`)
	edit := TextEdit{Start: at, End: at + len(`"keep"`), New: `"pwned"`}
	for _, c := range []struct{ name, file string }{
		{"parent traversal", "../victim.go"}, {"deep traversal", "a/../../victim.go"}, {"absolute path", victim},
	} {
		t.Run(c.name, func(t *testing.T) {
			if applied, err := editReport(root, "GOFASTR1005", c.file, edit).Apply(); err == nil || len(applied) != 0 {
				t.Fatalf("Apply(%q) = %v, %v", c.file, applied, err)
			}
		})
	}
	assertFileContent(t, victim, original)
}

func TestApplyAcceptsPathsInsideTheRoot(t *testing.T) {
	root := t.TempDir()
	body := "package svc\n\nvar x = \"post\"\n"
	target := writeTemp(t, root, "internal/svc/main.go", body)
	start := strings.Index(body, `"post"`)
	if applied, err := editReport(root, "GOFASTR1005", "internal/svc/main.go", TextEdit{Start: start, End: start + len(`"post"`), New: `"POST"`}).Apply(); err != nil || len(applied) != 1 {
		t.Fatalf("applied=%d err=%v", len(applied), err)
	}
	assertFileContent(t, target, "package svc\n\nvar x = \"POST\"\n")
}

func assertCrossFileRejected(t *testing.T, target string) {
	t.Helper()
	const source = "abcdefgh\n"
	root := t.TempDir()
	writeTemp(t, root, "a.css", source)
	writeTemp(t, root, "b.css", source)
	r := editReport(root, "", "a.css",
		TextEdit{File: "a.css", Start: 0, End: 1, Old: "a", New: "A"},
		TextEdit{File: target, Start: 1, End: 2, Old: "b", New: "B"},
	)
	if applied, err := r.Apply(); err == nil || len(applied) != 0 {
		t.Errorf("Apply = %v, %v; want rejection", applied, err)
	}
	assertFileContent(t, filepath.Join(root, "a.css"), source)
	assertFileContent(t, filepath.Join(root, "b.css"), source)
}

func TestApplyRejectsCrossFileEdits(t *testing.T) {
	for _, target := range []string{"b.css", "../outside.css"} {
		t.Run(target, func(t *testing.T) { assertCrossFileRejected(t, target) })
	}
}

func TestApplyRefusesSymlinkEscape(t *testing.T) {
	outside := t.TempDir()
	const orig = "//gofastr:allow(GOFASTR1403) stale\npackage a\n"
	victim := writeTemp(t, outside, "victim.go", orig)
	root := t.TempDir()
	if err := os.Symlink(victim, filepath.Join(root, "stale.go")); err != nil {
		t.Skipf("symlink refused: %v", err)
	}
	_, err := editReport(root, RuleSuppressionStale, "stale.go", TextEdit{Start: 0, End: len(orig), Old: orig, New: ""}).Apply()
	if body, rerr := os.ReadFile(victim); err == nil && rerr == nil && string(body) != orig {
		t.Fatalf("SECURITY: [path-escape] wrote through symlink to %s", victim)
	}
}

func TestApplyRefusesLinkedDirEscape(t *testing.T) {
	outside := t.TempDir()
	const orig = "//gofastr:allow(GOFASTR1403) stale\npackage a\n"
	victim := writeTemp(t, outside, "victim.go", orig)
	root := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "sub")); err != nil {
		t.Skipf("symlink refused: %v", err)
	}
	if _, err := editReport(root, RuleSuppressionStale, "sub/victim.go", TextEdit{Start: 0, End: len(orig), Old: orig, New: ""}).Apply(); err == nil {
		t.Fatal("SECURITY: [path-escape] accepted linked dir")
	}
	assertFileContent(t, victim, orig)
}

func TestApplyCleansLocalSpellings(t *testing.T) {
	const orig = "//gofastr:allow(GOFASTR1403) stale\npackage a\n"
	for _, rel := range []string{"sub//a.go", "sub/./a.go", "other/../sub/a.go"} {
		root := t.TempDir()
		target := writeTemp(t, root, "sub/a.go", orig)
		if _, err := editReport(root, RuleSuppressionStale, rel, TextEdit{Start: 0, End: len(orig), Old: orig, New: ""}).Apply(); err != nil {
			t.Errorf("Apply(%q): %v", rel, err)
			continue
		}
		assertFileContent(t, target, "")
	}
}

func TestApplyRefusesTraversalAndAbs(t *testing.T) {
	dir := t.TempDir()
	for _, rel := range []string{"../evil.go", "a/../../evil.go", "/etc/passwd", ".."} {
		if _, err := editReport(dir, "GOFASTR0002", rel, TextEdit{New: "x"}).Apply(); err == nil {
			t.Errorf("SECURITY: [path-escape] accepted %q", rel)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "evil.go")); err == nil {
		t.Error("SECURITY: [path-escape] created evil.go")
	}
}

func TestSweepReportApplyKeepsCRLFLineEndings(t *testing.T) {
	dir := t.TempDir()
	src := "package a\r\n\r\nvar x = 1\r\n"
	path := writeTemp(t, dir, "a.go", src)
	start := strings.Index(src, "1")
	if _, err := editReport(dir, RuleHTMLConcat, "a.go", TextEdit{File: "a.go", Start: start, End: start + 1, Old: "1", New: "2"}).Apply(); err != nil {
		t.Fatal(err)
	}
	assertFileContent(t, path, "package a\r\n\r\nvar x = 2\r\n")
}

func TestSweepReportApplyRefusesAnInvertedEdit(t *testing.T) {
	dir := t.TempDir()
	path := writeTemp(t, dir, "a.txt", "abcdefgh\n")
	if _, err := editReport(dir, RuleHTMLConcat, "a.txt", TextEdit{File: "a.txt", Start: 5, End: 3, New: "x"}).Apply(); err == nil {
		t.Error("inverted edit applied")
	}
	assertFileContent(t, path, "abcdefgh\n")
}

// Output formats.

func TestFormatJSONCarriesTheWholeRule(t *testing.T) {
	rule := mustRule(t, RuleColonPathParam)
	r := &Report{Root: "/tmp/app", FailOn: SeverityError, Diagnostics: []Diagnostic{{
		RuleID: rule.ID, Slug: rule.Slug, Capability: rule.Capability, Severity: SeverityError,
		File: "main.go", Line: 12, Message: "boom", Rule: &rule,
	}}}
	r.summarize()
	data, err := FormatJSON(r)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Schema      int  `json:"schema"`
		Passed      bool `json:"passed"`
		Diagnostics []struct {
			RuleDoc struct {
				Why string `json:"why"`
				Fix string `json:"fix"`
			} `json:"ruleDoc"`
		} `json:"diagnostics"`
	}
	mustUnmarshalJSON(t, data, &doc)
	if doc.Schema != JSONSchemaVersion || doc.Passed || doc.Diagnostics[0].RuleDoc.Why == "" || doc.Diagnostics[0].RuleDoc.Fix == "" {
		t.Errorf("JSON doc incomplete: %+v", doc)
	}
}

func TestFormatJSONCarriesTheVetStage(t *testing.T) {
	blob, err := FormatJSON(&Report{FailOn: SeverityWarn, Vet: &VetResult{Ran: true, Passed: false, Output: "main.go:1:1: bad"}})
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Passed bool `json:"passed"`
		Vet    *struct {
			Ran    bool   `json:"ran"`
			Passed bool   `json:"passed"`
			Output string `json:"output"`
		} `json:"vet"`
	}
	mustUnmarshalJSON(t, blob, &doc)
	if doc.Vet == nil || !doc.Vet.Ran || doc.Vet.Passed || doc.Vet.Output == "" || doc.Passed {
		t.Errorf("vet stage mismatch: %+v", doc)
	}
	if clean, err := FormatJSON(&Report{FailOn: SeverityWarn}); err != nil || strings.Contains(string(clean), `"vet"`) {
		t.Errorf("unexpected vet field: %v\n%s", err, clean)
	}
}

func TestSweepReportSkippedVetHasNoVerdict(t *testing.T) {
	skipped, err := json.Marshal(&VetResult{Skipped: "--no-vet"})
	if err != nil || strings.Contains(string(skipped), `"passed"`) {
		t.Fatalf("skipped vet = %s, err = %v", skipped, err)
	}
	if failed, _ := json.Marshal(&VetResult{Ran: true}); !strings.Contains(string(failed), `"passed":false`) {
		t.Errorf("failed vet dropped verdict: %s", failed)
	}
}

func sweepWithheldReport() *Report {
	r := &Report{FailOn: SeverityError, Suppressed: 2, Baselined: 3, BaselineFixed: 1, OutsideChange: 4, Capabilities: []Capability{CapRouting}}
	r.summarize()
	return r
}

func TestSweepReportJSONAdmitsWhatItDidNotReport(t *testing.T) {
	blob, err := FormatJSON(sweepWithheldReport())
	if err != nil {
		t.Fatal(err)
	}
	assertContainsAll(t, string(blob), `"suppressed": 2`, `"baselined": 3`, `"baselineFixed": 1`, `"outsideChange": 4`, `"diagnostics": []`, `"summary": []`)
}

func TestSweepReportFooterAdmitsWhatItDidNotReport(t *testing.T) {
	assertContainsAll(t, FormatText(sweepWithheldReport(), TextOptions{}),
		"2 findings suppressed", "3 pre-existing findings", "1 baseline entry is now over-accepting",
		"4 findings outside the changed files", "only checked: routing")
}

func TestFormatCatalogJSONIsSelfContained(t *testing.T) {
	data, err := FormatCatalogJSON(AllRules())
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Schema int `json:"schema"`
		Rules  []struct {
			ID, DocURL, DocCommand, Suppress, Why string
		} `json:"rules"`
	}
	mustUnmarshalJSON(t, data, &doc)
	if doc.Schema != JSONSchemaVersion || len(doc.Rules) != len(AllRules()) {
		t.Fatalf("schema=%d rules=%d", doc.Schema, len(doc.Rules))
	}
	for _, r := range doc.Rules {
		if r.DocURL == "" || r.DocCommand == "" || r.Suppress == "" || r.Why == "" || !strings.Contains(r.Suppress, r.ID) {
			t.Errorf("%s missing derived field: %+v", r.ID, r)
		}
	}
}

type sarifDoc struct {
	Version string     `json:"version"`
	Runs    []sarifRun `json:"runs"`
}

type sarifRun struct {
	Tool struct {
		Driver struct {
			Rules []struct {
				ID      string `json:"id"`
				HelpURI string `json:"helpUri"`
			} `json:"rules"`
		} `json:"driver"`
	} `json:"tool"`
	OriginalURIBaseIDs map[string]struct {
		URI string `json:"uri"`
	} `json:"originalUriBaseIds"`
	Results []struct {
		RuleID    string `json:"ruleId"`
		Level     string `json:"level"`
		Locations []struct {
			PhysicalLocation struct {
				ArtifactLocation struct {
					URI       string `json:"uri"`
					URIBaseID string `json:"uriBaseId"`
				} `json:"artifactLocation"`
				Region struct {
					StartLine int `json:"startLine"`
				} `json:"region"`
			} `json:"physicalLocation"`
		} `json:"locations"`
	} `json:"results"`
}

func parseSARIF(t *testing.T, r *Report) sarifDoc {
	t.Helper()
	data, err := FormatSARIF(r, "test")
	if err != nil {
		t.Fatal(err)
	}
	var doc sarifDoc
	mustUnmarshalJSON(t, data, &doc)
	return doc
}

func TestFormatSARIFIsWellFormed(t *testing.T) {
	rule := mustRule(t, RuleSQLStringConcat)
	doc := parseSARIF(t, &Report{Diagnostics: []Diagnostic{{RuleID: rule.ID, Severity: SeverityError, File: "db.go", Line: 7, Message: "concat", Rule: &rule}}})
	run := doc.Runs[0]
	if doc.Version != "2.1.0" || len(run.Tool.Driver.Rules) != 1 || run.Tool.Driver.Rules[0].ID != rule.ID || run.Results[0].Level != "error" || run.Results[0].Locations[0].PhysicalLocation.Region.StartLine != 7 {
		t.Fatalf("SARIF mismatch: %+v", doc)
	}
}

func TestFormatSARIFDeclaresItsUriBase(t *testing.T) {
	rule := mustRule(t, RuleIgnoredExec)
	run := parseSARIF(t, &Report{Root: "/work/app/sub", Diagnostics: []Diagnostic{{RuleID: rule.ID, Severity: SeverityError, File: "db.go", Line: 3, Message: "discarded", Rule: &rule}}}).Runs[0]
	al := run.Results[0].Locations[0].PhysicalLocation.ArtifactLocation
	base, ok := run.OriginalURIBaseIDs[al.URIBaseID]
	if al.URIBaseID == "" || !ok || !strings.HasPrefix(base.URI, "file:///") || !strings.HasSuffix(base.URI, "/") || base.URI+al.URI != "file:///work/app/sub/db.go" {
		t.Fatalf("uriBase mismatch: al=%+v base=%+v", al, base)
	}
}

func assertSARIFResultValid(t *testing.T, i int, run sarifRun, declared map[string]int) {
	t.Helper()
	res := run.Results[i]
	if declared[res.RuleID] == 0 {
		t.Errorf("result[%d] references undeclared rule %s", i, res.RuleID)
	}
	if len(res.Locations) == 0 {
		t.Fatalf("result[%d] has no location", i)
	}
	al := res.Locations[0].PhysicalLocation.ArtifactLocation
	if strings.HasPrefix(al.URI, "/") || strings.Contains(al.URI, ":\\") {
		t.Errorf("result[%d] URI is absolute: %q", i, al.URI)
	}
	if _, ok := run.OriginalURIBaseIDs[al.URIBaseID]; al.URIBaseID == "" || !ok {
		t.Errorf("result[%d] uriBaseId %q undeclared", i, al.URIBaseID)
	}
}

func TestFormatSARIFIsReferentiallyIntactAcrossRules(t *testing.T) {
	ids := []string{RuleColonPathParam, RuleNonUppercaseVerb, RuleSQLStringConcat}
	report := &Report{FailOn: SeverityWarn}
	for i, id := range ids {
		rule := mustRule(t, id)
		for n := range 2 {
			r := rule
			report.Diagnostics = append(report.Diagnostics, Diagnostic{
				RuleID: rule.ID, Slug: rule.Slug, Capability: rule.Capability,
				Severity: SeverityError, File: "pkg/a.go", Line: i*10 + n + 1, Message: "finding", Rule: &r,
			})
		}
	}
	report.summarize()
	run := parseSARIF(t, report).Runs[0]
	declared := map[string]int{}
	for _, r := range run.Tool.Driver.Rules {
		declared[r.ID]++
		if declared[r.ID] != 1 {
			t.Errorf("rule %s declared %d times", r.ID, declared[r.ID])
		}
	}
	if len(run.Results) != len(ids)*2 {
		t.Fatalf("got %d results, want %d", len(run.Results), len(ids)*2)
	}
	for i := range run.Results {
		assertSARIFResultValid(t, i, run, declared)
	}
}

func TestFormatTextIsPlainWithoutColor(t *testing.T) {
	rule := mustRule(t, RuleIgnoredExec)
	r := &Report{FailOn: SeverityError, Diagnostics: []Diagnostic{{
		RuleID: rule.ID, Slug: rule.Slug, Capability: rule.Capability, Severity: SeverityError,
		File: "a.go", Line: 3, Message: "discarded", Rule: &rule,
	}}}
	r.summarize()
	out := FormatText(r, TextOptions{})
	if strings.Contains(out, "\033[") {
		t.Error("ANSI escapes emitted with Color off")
	}
	assertContainsAll(t, out, rule.ID, "a.go:3", "discarded", "why:", "fix:")
}

func TestFormatTextReportsRelaxations(t *testing.T) {
	r := &Report{FailOn: SeverityError, Relaxations: []string{"capability security → off"}}
	r.summarize()
	assertContainsAll(t, FormatText(r, TextOptions{}), "relaxations in effect", "security → off")
}

func TestSweepReportFooterListsEveryConfiguredChange(t *testing.T) {
	report := tripRunFiles(t, map[string]string{
		"a.go":                 "package a\n",
		"gofastr.settings.yml": "contracts:\n  exempt: [\"gen/**\"]\n  performance: warn\n  security:\n    exempt: [\"legacy/**\"]\n  rules:\n    GOFASTR1003: error\n    GOFASTR1403:\n      exempt: [\"tpl/**\"]\n",
	}, nil)
	assertContainsAll(t, FormatText(report, TextOptions{}),
		"exempt path gen/**", "capability performance → warn", "capability security exempt at legacy/**",
		"rule GOFASTR1003 → error", "rule GOFASTR1403 exempt at tpl/**")
}

func TestReportSurfacesUnparsedCount(t *testing.T) {
	r := &Report{FailOn: SeverityWarn, Unparsed: 2}
	text := FormatText(r, TextOptions{})
	assertContainsAll(t, text, "could not be read or parsed")
	if strings.Contains(text, "Contracts verified") {
		t.Errorf("a report with unparsed files reads as verified:\n%s", text)
	}
	blob, err := FormatJSON(r)
	if err != nil {
		t.Fatal(err)
	}
	assertContainsAll(t, string(blob), `"unparsed": 2`)
	if clean, err := FormatJSON(&Report{FailOn: SeverityWarn}); err != nil || strings.Contains(string(clean), "unparsed") {
		t.Errorf("clean run emitted unparsed: %v\n%s", err, clean)
	}
}

func TestTextFooterCannotForgeLines(t *testing.T) {
	text := FormatText(&Report{
		FailOn: SeverityWarn, Relaxations: []string{"exempt path real\nforged relaxation\rnext"},
		Errors: []string{"broken: error\nforged error\rnext"},
	}, TextOptions{})
	if strings.Contains(text, "\nforged") || strings.Contains(text, "\rnext") {
		t.Fatalf("footer injected physical line: %q", text)
	}
	assertContainsAll(t, text, `real\nforged relaxation\rnext`, `error\nforged error\rnext`)
}

func TestReportTextFreeOfControlBytes(t *testing.T) {
	_, sup := probePass(t, map[string]string{
		"esc.go":  "package a\n\n//gofastr:allow(GOFASTR1403\x1b[31mFAKE) reviewing\nfunc f() {}\n",
		"del.go":  "package a\n\n//gofastr:allow(GOFASTR1403\x7f) reviewing\nfunc f() {}\n",
		"nul.go":  "package a\n\n//gofastr:allow(GOFASTR1403\x00) reviewing\nfunc f() {}\n",
		"vt.go":   "package a\n\n//gofastr:allow(GOFASTR1403\x0b) reviewing\nfunc f() {}\n",
		"evil.go": "//gofastr:allow(GOFASTR7777) typo\npackage a\n",
	})
	if len(sup.issues) == 0 {
		t.Fatal("premise failed: no suppression issues")
	}
	sup.issues = append(sup.issues, Diagnostic{RuleID: "GOFASTR7777", File: "ev\x1bil.go", Line: 1, Message: "unknown rule"})
	out := FormatText(&Report{Diagnostics: sup.issues}, TextOptions{})
	for i, b := range []byte(out) {
		if (b < 0x20 && b != '\n' && b != '\t') || b == 0x7f {
			t.Fatalf("SECURITY: [term-inject] byte %#02x at %d: %q", b, i, out[max(0, i-40):min(len(out), i+40)])
		}
	}
}

func TestReportFooterScrubsControls(t *testing.T) {
	text := FormatText(&Report{Errors: []string{"error\x1b[31m\x7f"}, Relaxations: []string{"exempt\x1b[32m\x00"}}, TextOptions{})
	if strings.ContainsAny(text, "\x1b\x7f\x00") {
		t.Fatalf("raw terminal controls in footer: %q", text)
	}
}

func TestFormatExplainCoversTheWholeRule(t *testing.T) {
	rule := mustRule(t, RuleColonPathParam)
	out := FormatExplain(rule, false)
	if strings.Contains(out, "\033[") {
		t.Error("ANSI escapes with color off")
	}
	assertContainsAll(t, out, rule.ID, rule.Title, "What", "Why", "Fix", "Example", "Docs", "Suppress once", "Relax project-wide", rule.Doc)
}

func TestFormatTextRendersTimingsExamplesAndColor(t *testing.T) {
	rule := mustRule(t, RuleIgnoredExec)
	rule.Examples = []Example{{Caption: "Check the result", Bad: "db.Exec(q)\nreturn nil", Good: "_, err := db.Exec(q)"}}
	find := Diagnostic{
		RuleID: rule.ID, Slug: rule.Slug, Capability: rule.Capability, Severity: SeverityInfo, Rule: &rule,
		File: "a.go", Line: 3, Message: "discarded", Snippet: strings.Repeat("x", 200),
		Suggestion: "check the error", Fix: &SuggestedFix{Description: "wrap the call"},
	}
	r := &Report{
		FailOn: SeverityError, Diagnostics: []Diagnostic{find}, Duration: 2500 * time.Microsecond,
		Timings: []AnalyzerTiming{{Name: "one", Millis: 1.5, Diagnostics: 1}, {Name: "two", Millis: 0.25, Diagnostics: 2}},
	}
	r.summarize()
	out := FormatText(r, TextOptions{Verbose: true, Timings: true, Color: true})
	assertContainsAll(t, out, "\033[2m· info \033[0m", "\033[1m"+rule.ID+"\033[0m",
		strings.Repeat("x", 109)+"…", "check the error", "\033[32mautofix:\033[0m wrap the call",
		"example:\033[0m Check the result", "\033[31m✗\033[0m db.Exec(q)\n", "\033[31m✗\033[0m return nil\n", "\033[32m✓\033[0m _, err := db.Exec(q)\n",
		"1 info", "Analyzer timings", "1.5ms  1 finding\n", "0.2ms  2 findings\n", "2.5ms\n")
	if strings.Contains(out, strings.Repeat("x", 110)) {
		t.Error("a 200-byte snippet was not truncated")
	}

	assertContainsAll(t, FormatExplain(rule, false), "Example: Check the result\n  ✗ db.Exec(q)\n  ✗ return nil\n  ✓ _, err := db.Exec(q)\n")

	clean := FormatText(&Report{Timings: r.Timings, Duration: r.Duration}, TextOptions{Timings: true})
	assertContainsAll(t, clean, "no findings", "Analyzer timings", "one")
	if quiet := FormatText(&Report{}, TextOptions{Timings: true}); strings.Contains(quiet, "Analyzer timings") {
		t.Errorf("a run with no timings printed a timings table:\n%s", quiet)
	}
}

func TestFormatTextCountsEachSeverityAndFallsBackWithoutARule(t *testing.T) {
	r := &Report{Diagnostics: []Diagnostic{
		{RuleID: "ACME101", Capability: CapSecurity, Severity: SeverityError, Message: "one"},
		{RuleID: "ACME101", Capability: CapSecurity, Severity: SeverityError, Message: "two"},
		{RuleID: "ACME102", Capability: CapSecurity, Severity: SeverityWarn, Message: "three"},
	}}
	r.summarize()
	out := FormatText(r, TextOptions{})
	assertContainsAll(t, out, "✗ error ACME101  ACME101", "⚠ warn  ACME102  ACME102", "2 errors, 1 warning\n")
	if strings.Contains(out, "why:") || strings.Contains(out, "docs:") {
		t.Errorf("a finding without a catalog rule printed rule prose:\n%s", out)
	}
	if got := r.Summary[0].Total(); got != 3 {
		t.Errorf("Summary[0].Total() = %d, want 3", got)
	}
	if wrap("  ", 10, "") != "" || wrap("aaa bbb ccc", 7, "> ") != "aaa bbb\n> ccc" {
		t.Errorf("wrap = %q", wrap("aaa bbb ccc", 7, "> "))
	}
}

func TestFormatSARIFJoinsSuggestionAndDropsAnInvertedRegionEnd(t *testing.T) {
	rule := mustRule(t, RuleSQLStringConcat)
	data, err := FormatSARIF(&Report{Root: "proj", Diagnostics: []Diagnostic{{
		RuleID: rule.ID, Rule: &rule, Severity: SeverityInfo, File: "a.go", Line: 9, EndLine: 4, Message: "concatenated", Suggestion: "bind it",
	}}}, "test")
	if err != nil {
		t.Fatal(err)
	}
	assertContainsAll(t, string(data), `"text": "concatenated: bind it"`, `"level": "note"`, `"startLine": 9`, `"uri": "file:///proj/"`)
	if strings.Contains(string(data), "endLine") {
		t.Errorf("an end line before the start line was emitted:\n%s", data)
	}
	empty, err := FormatSARIF(&Report{}, "test")
	if err != nil || !strings.Contains(string(empty), `"rules": []`) || !strings.Contains(string(empty), `"results": []`) {
		t.Errorf("empty report SARIF = %s, %v", empty, err)
	}
}

func TestDiagnosticsSortBreaksTiesByLineRuleThenMessage(t *testing.T) {
	at := func(line int, rule, msg string) Diagnostic {
		return Diagnostic{Severity: SeverityWarn, Capability: CapRouting, File: "a.go", Line: line, RuleID: rule, Message: msg}
	}
	ds := []Diagnostic{at(2, "B", "x"), at(1, "B", "z"), at(1, "B", "y"), at(1, "A", "z")}
	sortDiagnostics(ds)
	var got []string
	for _, d := range ds {
		got = append(got, fmt.Sprintf("%d%s%s", d.Line, d.RuleID, d.Message))
	}
	if strings.Join(got, " ") != "1Az 1By 1Bz 2Bx" {
		t.Errorf("order = %v", got)
	}
	if Capability("").Title() != "" || CapData.Title() != "Data" {
		t.Errorf("titles = %q, %q", Capability("").Title(), CapData.Title())
	}
}

func TestReportApplyNeedsAnExistingRoot(t *testing.T) {
	r := editReport(filepath.Join(t.TempDir(), "gone"), RuleHTMLConcat, "a.go", TextEdit{Start: 0, End: 0, New: "x"})
	if applied, err := r.Apply(); err == nil || !strings.Contains(err.Error(), "apply fixes: open root") || len(applied) != 0 {
		t.Errorf("Apply on a missing root = %v, %v", applied, err)
	}
}

// Baseline ratchet.

func baselineReport(files map[string]int) *Report {
	r := &Report{FailOn: SeverityWarn}
	for key, n := range files {
		parts := strings.SplitN(key, "|", 2)
		rule, _ := LookupRule(parts[0])
		for i := range n {
			r.Diagnostics = append(r.Diagnostics, Diagnostic{
				RuleID: rule.ID, Slug: rule.Slug, Capability: rule.Capability,
				Severity: SeverityWarn, File: parts[1], Line: i + 1, Message: fmt.Sprintf("finding %d", i),
			})
		}
	}
	sortDiagnostics(r.Diagnostics)
	r.summarize()
	return r
}

func TestBaselineAbsorbsExistingFindings(t *testing.T) {
	counts := map[string]int{RuleUnguardedMutation + "|main.go": 3, RuleUntestedRoute + "|api.go": 2}
	before := baselineReport(counts)
	b := NewBaseline(before, time.Unix(0, 0), "")
	if before.Passed() || b.Total() != 5 {
		t.Fatalf("premise: passed=%v total=%d", before.Passed(), b.Total())
	}
	after := baselineReport(counts)
	if res := after.ApplyBaseline(b); res.Accepted != 5 || len(after.Diagnostics) != 0 || !after.Passed() || after.Baselined != 5 {
		t.Fatalf("after baseline: res=%+v diag=%d passed=%v baselined=%d", res, len(after.Diagnostics), after.Passed(), after.Baselined)
	}
}

func TestBaselineDoesNotAbsorbNewFindings(t *testing.T) {
	b := NewBaseline(baselineReport(map[string]int{RuleUnguardedMutation + "|main.go": 1}), time.Unix(0, 0), "")
	grown := baselineReport(map[string]int{RuleUnguardedMutation + "|main.go": 2})
	if res := grown.ApplyBaseline(b); res.Accepted != 1 || len(grown.Diagnostics) != 1 || grown.Passed() {
		t.Fatalf("grown: res=%+v diag=%d passed=%v", res, len(grown.Diagnostics), grown.Passed())
	}
	if res := baselineReport(map[string]int{RuleUnguardedMutation + "|other.go": 1}).ApplyBaseline(b); res.Accepted != 0 {
		t.Errorf("unlisted file absorbed: %d", res.Accepted)
	}
	if res := baselineReport(map[string]int{RuleSQLStringConcat + "|main.go": 1}).ApplyBaseline(b); res.Accepted != 0 {
		t.Errorf("unrecorded rule absorbed: %d", res.Accepted)
	}
}

func TestBaselineReportsPaidDownDebt(t *testing.T) {
	b := NewBaseline(baselineReport(map[string]int{RuleUnguardedMutation + "|main.go": 3}), time.Unix(0, 0), "")
	fixed := baselineReport(map[string]int{RuleUnguardedMutation + "|main.go": 1})
	res := fixed.ApplyBaseline(b)
	if res.Accepted != 1 || len(res.Fixed) != 1 || res.Fixed[0].Baseline != 3 || res.Fixed[0].Current != 1 || fixed.BaselineFixed != 1 {
		t.Fatalf("res=%+v baselineFixed=%d", res, fixed.BaselineFixed)
	}
}

func TestBaselineKeepsTheWorstFindingVisible(t *testing.T) {
	rule := mustRule(t, RuleUnguardedMutation)
	r := &Report{FailOn: SeverityWarn, Diagnostics: []Diagnostic{
		{RuleID: rule.ID, Capability: rule.Capability, Severity: SeverityWarn, File: "main.go", Message: "warn"},
		{RuleID: rule.ID, Capability: rule.Capability, Severity: SeverityError, File: "main.go", Message: "error"},
	}}
	sortDiagnostics(r.Diagnostics)
	r.ApplyBaseline(&Baseline{Schema: BaselineSchemaVersion, Counts: map[string]map[string]int{RuleUnguardedMutation: {"main.go": 1}}})
	if len(r.Diagnostics) != 1 || r.Diagnostics[0].Severity != SeverityWarn {
		t.Fatalf("remaining = %+v", r.Diagnostics)
	}
}

func TestBaselineRoundTripsThroughDisk(t *testing.T) {
	path := filepath.Join(t.TempDir(), BaselineFileName)
	b := NewBaseline(baselineReport(map[string]int{RuleUnguardedMutation + "|main.go": 2}), time.Unix(0, 0), "accepted while migrating")
	if err := WriteBaseline(path, b); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadBaseline(path); err != nil || got.Total() != 2 || got.Note != "accepted while migrating" || got.Schema != BaselineSchemaVersion {
		t.Fatalf("round trip = %+v, err = %v", got, err)
	}
}

func TestMissingBaselineIsNotAnError(t *testing.T) {
	if b, err := ReadBaseline(filepath.Join(t.TempDir(), "absent.json")); err != nil || b != nil {
		t.Fatalf("ReadBaseline(missing) = %v, %v", b, err)
	}
}

func TestBaselineRejectsAFutureSchema(t *testing.T) {
	path := writeTemp(t, t.TempDir(), "b.json", `{"schema":99,"counts":{}}`)
	if _, err := ReadBaseline(path); err == nil {
		t.Fatal("future schema accepted")
	}
}

func TestBaselineDiskEdges(t *testing.T) {
	dir := t.TempDir()
	nested := filepath.Join(dir, "a", "b", "baseline.json")
	if err := WriteBaseline(nested, &Baseline{Schema: BaselineSchemaVersion}); err != nil {
		t.Fatalf("WriteBaseline into a missing directory: %v", err)
	}
	if b, err := ReadBaseline(nested); err != nil || b.Counts == nil || b.Total() != 0 {
		t.Errorf("ReadBaseline(no counts) = %+v, %v", b, err)
	}
	blocker := writeTemp(t, dir, "file", "x")
	if err := WriteBaseline(filepath.Join(blocker, "sub", "b.json"), &Baseline{}); err == nil || !strings.Contains(err.Error(), "create ") {
		t.Errorf("WriteBaseline under a regular file = %v", err)
	}
	if _, err := ReadBaseline(writeTemp(t, dir, "bad.json", "{not json")); err == nil || !strings.Contains(err.Error(), "parse baseline") {
		t.Errorf("ReadBaseline(malformed) = %v", err)
	}
	if _, err := ReadBaseline(filepath.Join(blocker, "b.json")); err == nil || !strings.Contains(err.Error(), "read baseline") {
		t.Errorf("ReadBaseline(under a regular file) = %v", err)
	}
	var none *Baseline
	if none.Total() != 0 {
		t.Error("nil baseline has a total")
	}
}

func TestBaselineFixedEntriesSortByFileThenRule(t *testing.T) {
	base := &Baseline{Schema: BaselineSchemaVersion, Counts: map[string]map[string]int{
		RuleUnguardedMutation: {"b.go": 1, "a.go": 2}, RuleHTMLConcat: {"a.go": 1},
	}}
	res := (&Report{FailOn: SeverityWarn}).ApplyBaseline(base)
	var got []string
	for _, f := range res.Fixed {
		got = append(got, fmt.Sprintf("%s|%s|%d>%d", f.File, f.RuleID, f.Baseline, f.Current))
	}
	want := []string{"a.go|" + RuleHTMLConcat + "|1>0", "a.go|" + RuleUnguardedMutation + "|2>0", "b.go|" + RuleUnguardedMutation + "|1>0"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("fixed = %v, want %v", got, want)
	}
}

func TestNilBaselineIsANoOp(t *testing.T) {
	r := baselineReport(map[string]int{RuleUnguardedMutation + "|main.go": 2})
	if res := r.ApplyBaseline(nil); res.Accepted != 0 || len(r.Diagnostics) != 2 {
		t.Error("nil baseline modified report")
	}
}

func TestBaselineRecordsOnlyGatingFindings(t *testing.T) {
	gating, info := mustRule(t, RuleUnguardedMutation), mustRule(t, RuleRouteNotExercised)
	r := &Report{FailOn: SeverityWarn, Diagnostics: []Diagnostic{
		{RuleID: gating.ID, Capability: gating.Capability, Severity: SeverityWarn, File: "a.go"},
		{RuleID: gating.ID, Capability: gating.Capability, Severity: SeverityError, File: "a.go"},
		{RuleID: info.ID, Capability: info.Capability, Severity: SeverityInfo, File: "b.go"},
	}}
	b := NewBaseline(r, time.Unix(0, 0), "")
	if _, recorded := b.Counts[info.ID]; b.Total() != 2 || recorded {
		t.Fatalf("baseline = %+v", b.Counts)
	}
	after := &Report{FailOn: SeverityWarn, Diagnostics: append([]Diagnostic(nil), r.Diagnostics...)}
	after.ApplyBaseline(b)
	if len(after.Diagnostics) != 1 || after.Diagnostics[0].RuleID != info.ID || !after.Passed() {
		t.Fatalf("after = %+v passed=%v", after.Diagnostics, after.Passed())
	}
}

func assertBaselineSnapshotKept(t *testing.T, p string, size int) {
	t.Helper()
	if err := WriteBaseline(p, &Baseline{Schema: BaselineSchemaVersion, Note: strings.Repeat("old", size), Counts: map[string]map[string]int{}}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := atomicfile.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if err := WriteBaseline(p, &Baseline{Schema: BaselineSchemaVersion, Note: "replacement", Counts: map[string]map[string]int{}}); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(reader); err != nil || !bytes.Equal(got, before) {
		t.Fatalf("reader lost snapshot (err=%v old=%d got=%d)", err, len(before), len(got))
	}
	if cur, err := ReadBaseline(p); err != nil || cur.Note != "replacement" {
		t.Fatalf("current=%+v err=%v", cur, err)
	}
}

func TestBaselineReadersKeepWholeSnapshot(t *testing.T) {
	p := filepath.Join(t.TempDir(), BaselineFileName)
	for _, size := range []int{64, 128 * 1024} {
		assertBaselineSnapshotKept(t, p, size)
	}
}

func TestSuppressedFindingKeepsItsBaselineSlot(t *testing.T) {
	b := NewBaseline(tripRun(t, "package a\n\nfunc f() {\n\ttrip()\n\ttrip()\n}\n"), time.Unix(0, 0), "")
	after := tripRun(t, "package a\n\nfunc f() {\n\ttrip() //gofastr:allow(GOFASTR1403) accepted\n\ttrip()\n\ttrip()\n}\n")
	if b.Total() != 2 || after.Suppressed != 1 || len(after.Diagnostics) != 2 {
		t.Fatalf("premise broken: total=%d sup=%d vis=%d", b.Total(), after.Suppressed, len(after.Diagnostics))
	}
	if res := after.ApplyBaseline(b); res.Accepted != 1 || len(after.Diagnostics) != 1 || after.Passed() {
		t.Fatalf("slot leaked: res=%+v vis=%d passed=%v", res, len(after.Diagnostics), after.Passed())
	}
}

func TestWaivedStaleDirectiveKeepsItsBaselineSlot(t *testing.T) {
	run := func(src string) *Report {
		return tripRunFiles(t, map[string]string{"a.go": src}, func(c *Config) { c.FailOn = SeverityWarn })
	}
	b := NewBaseline(run("package a\n\n//gofastr:allow(GOFASTR1403) gone\nfunc f() {}\n"), time.Unix(0, 0), "")
	after := run("package a\n\n//gofastr:allow(GOFASTR0002) vendor\n//gofastr:allow(GOFASTR1403) gone\nfunc f() {}\n\n//gofastr:allow(GOFASTR1403) also gone\nfunc g() {}\n")
	if b.Counts[RuleSuppressionStale]["a.go"] != 1 || after.Suppressed != 1 || len(after.Diagnostics) != 1 {
		t.Fatalf("premise broken: counts=%v sup=%d vis=%d", b.Counts, after.Suppressed, len(after.Diagnostics))
	}
	after.ApplyBaseline(b)
	if len(after.Diagnostics) != 1 {
		t.Errorf("waived stale slot absorbed new debt: vis=%d", len(after.Diagnostics))
	}
}

func TestApplyBaselineIsSingleShot(t *testing.T) {
	b := NewBaseline(tripRun(t, "package a\n\nfunc f() {\n\ttrip()\n\ttrip()\n}\n"), time.Unix(0, 0), "")
	r := tripRun(t, "package a\n\nfunc f() {\n\ttrip() //gofastr:allow(GOFASTR1403) accepted\n\ttrip()\n}\n")
	if first := r.ApplyBaseline(b); first.Accepted != 1 || r.Baselined != 1 || r.BaselineFixed != 1 {
		t.Fatalf("first apply: %+v baselined=%d fixed=%d", first, r.Baselined, r.BaselineFixed)
	}
	if second := r.ApplyBaseline(b); second.Accepted != 0 || len(second.Fixed) != 0 || r.Baselined != 1 || r.BaselineFixed != 1 {
		t.Errorf("second apply mutated state: %+v baselined=%d fixed=%d", second, r.Baselined, r.BaselineFixed)
	}
}

func TestSuppressedSlotHoldsAcrossFailOnMismatch(t *testing.T) {
	r := tripRunFiles(t, map[string]string{
		"a.go":                 "package a\n\nfunc f() {\n\ttrip() //gofastr:allow(GOFASTR1403) migrating\n\ttrip()\n}\n",
		"gofastr.settings.yml": "contracts:\n  rules:\n    GOFASTR1403: warn\n",
	}, nil)
	if r.Suppressed != 1 || len(r.Diagnostics) != 1 {
		t.Fatalf("premise: sup=%d vis=%d", r.Suppressed, len(r.Diagnostics))
	}
	r.ApplyBaseline(&Baseline{Schema: BaselineSchemaVersion, Counts: map[string]map[string]int{RuleHTMLConcat: {"a.go": 1}}})
	if len(r.Diagnostics) != 1 {
		t.Errorf("suppressed warn slot absorbed new finding: vis=%d", len(r.Diagnostics))
	}
}

func TestSuppressedSlotIsReportedAsOverAccepting(t *testing.T) {
	b := NewBaseline(tripRun(t, "package a\n\nfunc f() {\n\ttrip()\n\ttrip()\n}\n"), time.Unix(0, 0), "")
	after := tripRun(t, "package a\n\nfunc f() {\n\ttrip() //gofastr:allow(GOFASTR1403) accepted\n\ttrip()\n}\n")
	res := after.ApplyBaseline(b)
	if res.Accepted != 1 || len(after.Diagnostics) != 0 || len(res.Fixed) != 1 || res.Fixed[0].Baseline != 2 || res.Fixed[0].Current != 1 {
		t.Fatalf("res=%+v vis=%d", res, len(after.Diagnostics))
	}
}

func TestSweepReportNarrowedCopyCannotReapplyTheBaseline(t *testing.T) {
	b := &Baseline{Schema: BaselineSchemaVersion, Counts: map[string]map[string]int{RuleHTMLConcat: {"a.go": 1}}}
	r := &Report{FailOn: SeverityError, Diagnostics: []Diagnostic{
		{RuleID: RuleHTMLConcat, File: "a.go", Line: 1, Severity: SeverityError},
		{RuleID: RuleHTMLConcat, File: "a.go", Line: 2, Severity: SeverityError},
	}}
	r.ApplyBaseline(b)
	if res := r.Only(RuleHTMLConcat).ApplyBaseline(b); res.Accepted != 0 {
		t.Errorf("narrowed copy re-applied baseline: %+v", res)
	}
}

// Suppressions, scope parity, stale autofix, and Run / analyzer engine semantics.

// Must run before any test that permanently registers an analyzer.
func TestRunRefusesWhenNoAnalyzersAreRegistered(t *testing.T) {
	if n := len(Analyzers()); n != 0 {
		t.Skipf("registry is not empty (%d analyzers)", n)
	}
	dir := t.TempDir()
	cfg, err := LoadConfig(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if rep, err := Run(mustPass(t, dir, cfg), RunOptions{}); err == nil || !strings.Contains(err.Error(), "no analyzers registered") {
		t.Fatalf("Run with empty registry = %+v, %v", rep, err)
	}
}

func panicText(f func()) (msg string) {
	defer func() { msg = fmt.Sprint(recover()) }()
	f()
	return ""
}

func TestSeverityTextFormsRoundTrip(t *testing.T) {
	for sev, level := range map[Severity]string{SeverityError: "error", SeverityWarn: "warning", SeverityInfo: "note", SeverityOff: "note"} {
		text, _ := sev.MarshalText()
		var back Severity
		if err := back.UnmarshalText(text); err != nil || back != sev || sev.sarifLevel() != level {
			t.Errorf("%v: text=%q back=%v err=%v sarif=%q", sev, text, back, err, sev.sarifLevel())
		}
	}
	kept := SeverityWarn
	if err := kept.UnmarshalText([]byte("loud")); err == nil || kept != SeverityWarn {
		t.Errorf("UnmarshalText(loud) = %v, left %v", err, kept)
	}
	if got := Severity(42).String(); got != "severity(42)" {
		t.Errorf("unknown severity renders as %q", got)
	}
}

func TestValidateRuleNamesTheBrokenIdentityField(t *testing.T) {
	mutations := map[string]func(*Rule){
		"must be an uppercase prefix":  func(r *Rule) { r.ID = "sweep1" },
		"must be kebab-case":           func(r *Rule) { r.Slug = "Data/Sweep" },
		`unknown capability "nowhere"`: func(r *Rule) { r.Capability = "nowhere" },
		"does not match capability":    func(r *Rule) { r.Slug = "routing/sweep" },
	}
	for want, mutate := range mutations {
		r := sweepValidRule("SWEEPA103")
		mutate(&r)
		if err := validateRule(r); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("validateRule err = %v, want %q", err, want)
		}
	}
	if docless := (Rule{}); docless.DocURL() != "" || docless.DocCommand() != "" {
		t.Errorf("a rule without a doc topic advertises %q / %q", docless.DocURL(), docless.DocCommand())
	}
}

func TestRegisterRulesRefusesDuplicatesAndInvalidRules(t *testing.T) {
	existing := mustRule(t, RuleHTMLConcat)
	reused := sweepValidRule("SWEEPA104")
	reused.Slug, reused.Capability = existing.Slug, existing.Capability
	cases := map[string]Rule{
		"duplicate rule ID " + existing.ID: existing,
		"duplicate rule slug":              reused,
		"contracts: rule ID":               {ID: "bad"},
	}
	for want, rule := range cases {
		if msg := panicText(func() { RegisterRules(rule) }); !strings.Contains(msg, want) {
			t.Errorf("RegisterRules panic = %q, want %q", msg, want)
		}
	}
	if _, ok := LookupRule("SWEEPA104"); ok {
		t.Error("a refused rule reached the catalog")
	}
}

func TestRegisterRefusesIncompleteAndDuplicateAnalyzers(t *testing.T) {
	registerTripAnalyzer()
	run := func(*Pass) ([]Diagnostic, error) { return nil, nil }
	cases := map[string]*Analyzer{
		"analyzer needs a name":        nil,
		"sweep-norun has no Run":       {Name: "sweep-norun", Rules: []string{RuleHTMLConcat}},
		"sweep-norules declares no":    {Name: "sweep-norules", Run: run},
		"duplicate analyzer test-trip": {Name: "test-trip", Rules: []string{RuleHTMLConcat}, Run: run},
	}
	before := len(Analyzers())
	for want, a := range cases {
		if msg := panicText(func() { Register(a) }); !strings.Contains(msg, want) {
			t.Errorf("Register panic = %q, want %q", msg, want)
		}
	}
	if len(Analyzers()) != before {
		t.Errorf("a refused analyzer was registered: %d -> %d", before, len(Analyzers()))
	}
}

func TestHasAnalyzerRuleMatching(t *testing.T) {
	registerTripAnalyzer()
	if !HasAnalyzerRuleMatching(func(id string) bool { return id == RuleHTMLConcat }) {
		t.Error("a declared rule was not found")
	}
	if HasAnalyzerRuleMatching(func(string) bool { return false }) {
		t.Error("a predicate that matches nothing reported a match")
	}
}

func TestRunRefusesUnusablePassesAndUnknownAnalyzers(t *testing.T) {
	registerTripAnalyzer()
	if _, err := Run(nil, RunOptions{}); err == nil || !strings.Contains(err.Error(), "nil pass") {
		t.Errorf("Run(nil) err = %v", err)
	}
	if _, err := Run(mustPass(t, t.TempDir(), nil), RunOptions{}); err == nil || !strings.Contains(err.Error(), "no analysable source files") {
		t.Errorf("Run(empty tree) err = %v", err)
	}
	dir := t.TempDir()
	writeTemp(t, dir, "a.go", "package a\n")
	if _, err := Run(mustPass(t, dir, nil), RunOptions{Analyzers: []string{"sweep-absent"}}); err == nil || !strings.Contains(err.Error(), `unknown analyzer "sweep-absent"`) {
		t.Errorf("Run(unknown analyzer) err = %v", err)
	}
}

func TestRunReportsAnalyzerErrorsAndUnknownSuppressedRules(t *testing.T) {
	registerTempAnalyzer(t, &Analyzer{
		Name: "sweep-failing", Rules: []string{RuleHTMLConcat},
		Run: func(*Pass) ([]Diagnostic, error) { return nil, fmt.Errorf("index unavailable") },
	})
	dir := t.TempDir()
	writeTemp(t, dir, "a.go", "package a\n\n//gofastr:allow() no rule named\nfunc f() {}\n")
	report, err := Run(mustPass(t, dir, nil), RunOptions{Analyzers: []string{"sweep-failing"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Errors) != 1 || report.Errors[0] != "sweep-failing: index unavailable" || report.Passed() {
		t.Errorf("errors = %v passed = %v", report.Errors, report.Passed())
	}
	if len(report.Diagnostics) != 1 || report.Diagnostics[0].RuleID != RuleSuppressionMalformed || !strings.Contains(report.Diagnostics[0].Message, "`//gofastr:allow()` names no rule") {
		t.Errorf("diagnostics = %+v", report.Diagnostics)
	}
}

func assertSuppressedLines(t *testing.T, sup *suppressionSet, file string, rule Rule, cases map[int]bool) {
	t.Helper()
	for line, want := range cases {
		if got := sup.suppressed(Diagnostic{File: file, Line: line}, rule); got != want {
			t.Errorf("%s:%d (%s) suppressed = %v, want %v", file, line, rule.ID, got, want)
		}
	}
}

func assertSingleIssue(t *testing.T, sup *suppressionSet, wantRule string) {
	t.Helper()
	if len(sup.issues) != 1 || sup.issues[0].RuleID != wantRule {
		t.Fatalf("issues = %+v, want one %s", sup.issues, wantRule)
	}
}

func TestSuppressionCoversItsLine(t *testing.T) {
	_, sup := probePass(t, map[string]string{
		"a.go": "package a\n\nfunc f() {\n\ttrip() //gofastr:allow(GOFASTR1403) trailing form\n\ttrip()\n}\n\n//gofastr:allow(GOFASTR1403) standalone form\nfunc g() { trip() }\n",
	})
	assertSuppressedLines(t, sup, "a.go", mustRule(t, RuleHTMLConcat), map[int]bool{4: true, 5: false, 9: true})
}

func TestSweepConfigStandaloneDirectiveCoversItsLineAndTheNextCode(t *testing.T) {
	_, sup := probePass(t, map[string]string{
		"a.go": "package a\n\n//gofastr:allow(GOFASTR1403, GOFASTR1003) reviewed\n\nfunc g() { trip() }\nfunc h() { trip() }\n",
	})
	assertSuppressedLines(t, sup, "a.go", mustRule(t, RuleHTMLConcat), map[int]bool{3: true, 5: true, 6: false})
	assertSuppressedLines(t, sup, "a.go", mustRule(t, RuleUntestedRoute), map[int]bool{5: true})
}

func TestStandaloneDirectiveCoversAMultiLineStringLiteral(t *testing.T) {
	_, sup := probePass(t, map[string]string{
		"a.go": "package a\n\n//gofastr:allow(GOFASTR1403) reviewed template\nvar page = `<div>\n` + trip() + `\n</div>`\n\nvar other = trip()\n",
	})
	assertSuppressedLines(t, sup, "a.go", mustRule(t, RuleHTMLConcat), map[int]bool{4: true, 5: true, 6: false, 8: false})
}

func TestTrailingCSSSuppressionCoversItsOwnLine(t *testing.T) {
	_, sup := probePass(t, map[string]string{
		"app.css": ".quoted { content: \"/* gofastr:allow(GOFASTR1806) literal */\"; }\n.legacy { color: var(--vendor-ink); } /* gofastr:allow(GOFASTR1806) vendor widget */\n.other { color: var(--vendor-ink); }\n",
	})
	assertSuppressedLines(t, sup, "app.css", mustRule(t, RuleUnknownThemeToken), map[int]bool{1: false, 2: true, 3: false})
}

func TestLeadingBlockDirectiveCoversItsOwnLine(t *testing.T) {
	_, sup := probePass(t, map[string]string{
		"a.go": "package a\n\nfunc f() {\n\t/*gofastr:allow(GOFASTR1403) reviewed*/ trip()\n}\n",
	})
	assertSuppressedLines(t, sup, "a.go", mustRule(t, RuleHTMLConcat), map[int]bool{4: true, 5: false})
}

func TestSuppressionInStringLiteralIsNotLive(t *testing.T) {
	_, sup := probePass(t, map[string]string{
		"doc.go": "package a\n\n// Suppress it with `//gofastr:allow(GOFASTR1403) reason` on the line.\nconst example = \"//gofastr:allow(GOFASTR1403) inside a string\"\n\nfunc f() { trip() }\n",
	})
	rule := mustRule(t, RuleHTMLConcat)
	for line := 1; line <= 6; line++ {
		if sup.suppressed(Diagnostic{File: "doc.go", Line: line}, rule) {
			t.Fatalf("line %d suppressed by quoted directive", line)
		}
	}
	if len(sup.issues) != 0 {
		t.Errorf("quoted directives produced meta findings: %+v", sup.issues)
	}
}

func TestSweepConfigDirectiveInsideARawStringIsNotLive(t *testing.T) {
	_, sup := probePass(t, map[string]string{
		"a.go": "package a\n\nconst doc = `\n//gofastr:allow(GOFASTR1403) documented, not live\n`\n\nfunc f() { trip() }\n",
	})
	rule := mustRule(t, RuleHTMLConcat)
	for line := 1; line <= 7; line++ {
		if sup.suppressed(Diagnostic{File: "a.go", Line: line}, rule) {
			t.Fatalf("line %d suppressed by directive inside raw string", line)
		}
	}
}

func TestSuppressionRequiresAReason(t *testing.T) {
	_, sup := probePass(t, map[string]string{"a.go": "package a\n\nfunc f() { g() } //gofastr:allow(GOFASTR1403)\n"})
	assertSingleIssue(t, sup, RuleSuppressionNoReason)
}

func TestSuppressionRejectsCatchAll(t *testing.T) {
	_, sup := probePass(t, map[string]string{"a.go": "package a\n\n//gofastr:allow(all) blanket\nfunc f() {}\n"})
	assertSingleIssue(t, sup, RuleSuppressionMalformed)
}

func TestSuppressionCatchAllSpellingsInert(t *testing.T) {
	for _, ref := range []string{"all", "ALL", " All ", "*", "**", "all,GOFASTR1403"} {
		_, sup := probePass(t, map[string]string{"a.go": "package a\n\n//gofastr:allow(" + ref + ") because upstream\nfunc f() {}\n"})
		if len(sup.byFile) != 0 || len(sup.issues) == 0 {
			t.Errorf("SECURITY: [catch-all] allow(%q) byFile=%+v issues=%+v", ref, sup.byFile, sup.issues)
		}
	}
}

func TestSuppressionRejectsUnknownRule(t *testing.T) {
	_, sup := probePass(t, map[string]string{"a.go": "package a\n\n//gofastr:allow(GOFASTR7777) typo\nfunc f() {}\n"})
	assertSingleIssue(t, sup, RuleSuppressionUnknownRule)
}

func TestSuppressionHomoglyphRefStaysUnknown(t *testing.T) {
	_, sup := probePass(t, map[string]string{"a.go": "package a\n\n//gofastr:allow(gofaſtr1003) reviewing upstream churn\nfunc f() {}\n"})
	if len(sup.byFile) != 0 {
		t.Errorf("SECURITY: [homoglyph] became live suppression: %+v", sup.byFile)
	}
	assertSingleIssue(t, sup, RuleSuppressionUnknownRule)
}

func TestSuppressionAcceptsAnalyzerName(t *testing.T) {
	_, sup := probePass(t, map[string]string{"a.go": "package a\n\n//gofastr:allow(mapwriter) one-entry map\nfunc f() {}\n"})
	if len(sup.issues) != 0 || len(sup.stale(func(Rule) bool { return true })) != 0 {
		t.Fatalf("analyzer marker flagged: issues=%+v", sup.issues)
	}
}

func TestSuppressionRejectsFileScopedAnalyzerName(t *testing.T) {
	_, sup := probePass(t, map[string]string{"a.go": "//gofastr:allow-file(mapwriter) whole file\npackage a\n\nfunc f() {}\n"})
	assertSingleIssue(t, sup, RuleSuppressionMalformed)
}

func TestFileScopedSuppression(t *testing.T) {
	_, sup := probePass(t, map[string]string{"a.go": "//gofastr:allow-file(GOFASTR1403) fixture\npackage a\n\nfunc f() {}\nfunc g() {}\n"})
	assertSuppressedLines(t, sup, "a.go", mustRule(t, RuleHTMLConcat), map[int]bool{1: true, 4: true, 5: true, 99: true})
}

type allowScopeCase struct {
	Name      string   `json:"name"`
	Lines     []string `json:"lines"`
	Covered   []int    `json:"covered"`
	Uncovered []int    `json:"uncovered"`
}

func assertAllowScopeCase(t *testing.T, rule Rule, tc allowScopeCase) {
	t.Helper()
	src := strings.ReplaceAll(strings.Join(tc.Lines, "\n"), "RULE", RuleHTMLConcat)
	_, sup := probePass(t, map[string]string{"a.go": src})
	isCovered := func(line int) bool {
		for _, s := range sup.byFile["a.go"] {
			if s.covers(rule, line) {
				return true
			}
		}
		return false
	}
	for _, line := range tc.Covered {
		if !isCovered(line) {
			t.Errorf("line %d not covered", line)
		}
	}
	for _, line := range tc.Uncovered {
		if isCovered(line) {
			t.Errorf("line %d covered", line)
		}
	}
}

func TestAllowScopeParity(t *testing.T) {
	raw, err := os.ReadFile("../../internal/analyzers/names/testdata/allow_scope.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []allowScopeCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	rule := mustRule(t, RuleHTMLConcat)
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) { assertAllowScopeCase(t, rule, tc) })
	}
}

func assertStaleAutofix(t *testing.T, file, src, want string) {
	t.Helper()
	dir := t.TempDir()
	writeTemp(t, dir, "go.mod", "module example.com/app\n\ngo 1.26\n")
	writeTemp(t, dir, file, src)
	pass := mustPass(t, dir, DefaultConfig())
	stale := collectSuppressions(pass).stale(func(Rule) bool { return true })
	if len(stale) != 1 {
		t.Fatalf("want one stale directive, got %v", stale)
	}
	fix := stale[0].deletion(pass)
	if fix == nil || len(fix.Edits) != 1 {
		t.Fatalf("no fix produced: %+v", fix)
	}
	e := fix.Edits[0]
	if got := src[:e.Start] + e.New + src[e.End:]; got != want {
		t.Errorf("got:\n%q\nwant:\n%q", got, want)
	}
}

func TestStaleSuppressionAutofixDeletesOnlyTheDirective(t *testing.T) {
	for _, c := range []struct{ name, file, src, want string }{
		{"on its own line", "a.go", "package main\n\nfunc a() {\n\t//gofastr:allow(GOFASTR1005) stale\n\tprintln(1)\n}\n", "package main\n\nfunc a() {\n\tprintln(1)\n}\n"},
		{"trailing a statement", "a.go", "package main\n\nfunc a() {\n\tprintln(1) //gofastr:allow(GOFASTR1005) stale\n}\n", "package main\n\nfunc a() {\n\tprintln(1) \n}\n"},
		{"before a statement", "a.go", "package main\n\nfunc a() {\n\t/* gofastr:allow(GOFASTR1005) stale */ println(1)\n}\n", "package main\n\nfunc a() {\n\t println(1)\n}\n"},
		{"after a quoted marker", "a.go", "package main\nvar a = \"/* gofastr:allow(GOFASTR1005) literal */\" /*  gofastr:allow(GOFASTR1005) stale */\n", "package main\nvar a = \"/* gofastr:allow(GOFASTR1005) literal */\" \n"},
		{"multiline CSS before other code", "a.css", "\uFEFF.a {} /* gofastr:allow(GOFASTR1806) stale\r\n*/ .b {}\r\n", "\uFEFF.a {}  .b {}\r\n"},
		{"script with CRLF", "a.js", "void 0; // gofastr:allow(GOFASTR1802) stale\r\n", "void 0; \r\n"},
	} {
		t.Run(c.name, func(t *testing.T) { assertStaleAutofix(t, c.file, c.src, c.want) })
	}
}

func TestStaleSuppressionAutofixRefusesToGuess(t *testing.T) {
	dir := t.TempDir()
	writeTemp(t, dir, "go.mod", "module example.com/app\n\ngo 1.26\n")
	writeTemp(t, dir, "a.go", "package main\n\nfunc a() {}\n")
	pass := mustPass(t, dir, DefaultConfig())
	if stale := collectSuppressions(pass).stale(func(Rule) bool { return true }); len(stale) != 0 {
		t.Errorf("unexpected stale findings: %v", stale)
	}
	s := suppression{File: "a.go"}
	s.Comment.Text = "//gofastr:allow(GOFASTR1005) stale"
	s.Comment.End = len(s.Comment.Text)
	if fix := s.deletion(pass); fix != nil {
		t.Errorf("changed span produced fix: %+v", fix)
	}
	s.Comment.End = 999
	if fix := s.deletion(pass); fix != nil {
		t.Error("out-of-bounds span produced fix")
	}
}

func TestRunRejectsUndeclaredRule(t *testing.T) {
	dir := t.TempDir()
	writeTemp(t, dir, "a.go", "package a\n")
	registerTempAnalyzer(t, &Analyzer{
		Name: "test-smuggler", Doc: "emits undeclared rule", Rules: []string{RuleUntestedRoute},
		Run: func(*Pass) ([]Diagnostic, error) {
			return []Diagnostic{{RuleID: RuleSQLStringConcat, File: "a.go", Line: 1, Message: "smuggled"}}, nil
		},
	})
	report, err := Run(mustPass(t, dir, DefaultConfig()), RunOptions{Analyzers: []string{"test-smuggler"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range report.Diagnostics {
		if d.RuleID == RuleSQLStringConcat {
			t.Fatal("undeclared rule reported")
		}
	}
	if len(report.Errors) == 0 || report.Passed() {
		t.Fatalf("breach dropped: errors=%v passed=%v", report.Errors, report.Passed())
	}
}

func TestSweepEngineRegisterRejectsAnUndeclaredCatalogRule(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("analyzer with undeclared catalog rule registered")
		}
	}()
	Register(&Analyzer{Name: "sweep-unknown-rule", Rules: []string{"SWEEPZ999"}, Run: func(*Pass) ([]Diagnostic, error) { return nil, nil }})
}

func TestSweepEngineRunTakesSeverityFromTheCatalog(t *testing.T) {
	registerTempAnalyzer(t, &Analyzer{
		Name: "sweep-claim", Rules: []string{RuleHTMLConcat},
		Run: func(*Pass) ([]Diagnostic, error) {
			return []Diagnostic{{RuleID: RuleHTMLConcat, File: "a.go", Line: 1, Message: "claimed", Severity: SeverityInfo, Slug: "made/up", Capability: CapAI}}, nil
		},
	})
	dir := t.TempDir()
	writeTemp(t, dir, "a.go", "package a\n")
	report, err := Run(mustPass(t, dir, DefaultConfig()), RunOptions{Analyzers: []string{"sweep-claim"}})
	if err != nil || len(report.Diagnostics) != 1 {
		t.Fatalf("report=%+v err=%v", report, err)
	}
	rule, d := mustRule(t, RuleHTMLConcat), report.Diagnostics[0]
	if d.Severity != rule.Severity || d.Slug != rule.Slug || d.Capability != rule.Capability || d.Suggestion != rule.Fix || d.Rule == nil || d.Rule.ID != rule.ID {
		t.Errorf("catalog fields not attached: %+v", d)
	}
}

func TestSweepEngineNarrowedRunKeepsOtherSuppressionsQuiet(t *testing.T) {
	report := tripRun(t, "package a\n\n//gofastr:allow(GOFASTR1003) covered by e2e\nfunc f() {}\n")
	for _, d := range report.Diagnostics {
		if d.RuleID == RuleSuppressionStale {
			t.Fatalf("unrelated suppression reported stale: %+v", d)
		}
	}
}

func assertCapSplitRun(t *testing.T, pass *Pass, name string, cap Capability, rule string, wantSup int, wantStale bool) {
	t.Helper()
	r, err := Run(pass, RunOptions{Analyzers: []string{name}, Capabilities: []Capability{cap}})
	if err != nil {
		t.Fatal(err)
	}
	if r.Suppressed != wantSup {
		t.Errorf("suppressed = %d, want %d", r.Suppressed, wantSup)
	}
	got := map[string]int{}
	for _, d := range r.Diagnostics {
		got[d.RuleID]++
	}
	want := map[string]int{rule: 1, RuleSuppressionNoReason: 1}
	if wantStale {
		want[RuleSuppressionStale] = 1
	}
	if !maps.Equal(got, want) {
		t.Errorf("findings = %v, want %v", got, want)
	}
}

func TestSweepEngineCapabilityFiltersRulesAndWaivers(t *testing.T) {
	const name = "test-capability-split"
	registerTempAnalyzer(t, &Analyzer{
		Name: name, Rules: []string{RuleHTMLConcat, RuleUnscopedPII},
		Run: func(*Pass) ([]Diagnostic, error) {
			return []Diagnostic{
				{RuleID: RuleHTMLConcat, File: "a.go", Line: 2},
				{RuleID: RuleUnscopedPII, File: "a.go", Line: 3},
				{RuleID: RuleUnscopedPII, File: "a.go", Line: 4},
			}, nil
		},
	})
	dir := t.TempDir()
	writeTemp(t, dir, "a.go", "package a\nvar a = 1\nvar b = 2\nvar c = 3 //gofastr:allow(GOFASTR1901) test waiver\n//gofastr:allow(GOFASTR1901) stale\n//gofastr:allow(GOFASTR1403)\n")
	writeTemp(t, dir, "b.go", "package a\n//gofastr:allow(GOFASTR0002) keep waiver\n//gofastr:allow(GOFASTR1901) gone\nvar d = 4\n")
	pass := mustPass(t, dir, DefaultConfig())
	t.Run("security", func(t *testing.T) { assertCapSplitRun(t, pass, name, CapSecurity, RuleHTMLConcat, 0, false) })
	t.Run("permissions", func(t *testing.T) { assertCapSplitRun(t, pass, name, CapPermissions, RuleUnscopedPII, 2, true) })
}

func TestSweepEngineCountsParseFailuresFoundBySuppressionCollection(t *testing.T) {
	registerTripAnalyzer()
	dir := t.TempDir()
	writeTemp(t, dir, "broken.go", "package a\nfunc broken( {\n")
	p := mustPass(t, dir, DefaultConfig())
	for range 2 {
		r, err := Run(p, RunOptions{Analyzers: []string{"test-trip"}})
		if err != nil || r.Unparsed != 1 || r.Passed() {
			t.Errorf("run = %+v, err = %v; want unparsed=1 passed=false", r, err)
		}
	}
}

func TestSweepEngineLineWaiverOfAStaleDirectiveIsNotItselfStale(t *testing.T) {
	report := tripRun(t, "package a\n\n//gofastr:allow(GOFASTR0002) kept\n//gofastr:allow(GOFASTR1403) no longer trips\nfunc f() {}\n")
	for _, d := range report.Diagnostics {
		if d.RuleID == RuleSuppressionStale {
			t.Errorf("stale finding survived line waiver: %+v", d)
		}
	}
	if report.Suppressed != 1 {
		t.Errorf("Suppressed = %d, want 1", report.Suppressed)
	}
}

func TestSweepEngineRunReportsAConclusionTwoAnalyzersShareOnce(t *testing.T) {
	for _, name := range []string{"sweep-twin-a", "sweep-twin-b"} {
		registerTempAnalyzer(t, &Analyzer{
			Name: name, Rules: []string{RuleHTMLConcat},
			Run: func(*Pass) ([]Diagnostic, error) {
				return []Diagnostic{{RuleID: RuleHTMLConcat, File: "a.go", Line: 1, Message: "same"}}, nil
			},
		})
	}
	dir := t.TempDir()
	writeTemp(t, dir, "a.go", "package a\n")
	report, err := Run(mustPass(t, dir, DefaultConfig()), RunOptions{Analyzers: []string{"sweep-twin-a", "sweep-twin-b"}})
	if err != nil || len(report.Diagnostics) != 1 {
		t.Fatalf("diagnostics = %+v, err = %v", report.Diagnostics, err)
	}
}

func TestSweepEngineRunAppliesTheConfiguredSeverity(t *testing.T) {
	report := tripRunFiles(t, map[string]string{
		"gofastr.settings.yml": "contracts:\n  rules:\n    GOFASTR1403: info\n",
		"a.go":                 "package a\n\nfunc f() { trip() }\n",
	}, nil)
	if len(report.Diagnostics) != 1 || report.Diagnostics[0].Severity != SeverityInfo {
		t.Errorf("configured severity not applied: %+v", report.Diagnostics)
	}
}

var customOnce sync.Once

func registerCustomAuditRule() {
	customOnce.Do(func() {
		RegisterRules(Rule{
			ID: "ACME101", Slug: "data/orders-are-audited", Title: "Order writes bypass audit",
			Capability: CapData, Severity: SeverityError, Summary: "A write to orders skips audit.Record.",
			Why: "Regulated flows must leave a trail; a silent write is an audit failure.",
			Fix: "Wrap the write in audit.Record(...).", Doc: "entity-declarations",
			Examples: []Example{{Bad: `db.Exec("UPDATE orders ...")`, Good: `audit.Record(ctx, func() { db.Exec("UPDATE orders ...") })`}},
		})
		Register(&Analyzer{
			Name: "acme-audit", Doc: "flags rawOrderWrite()", Rules: []string{"ACME101"},
			Run: func(p *Pass) ([]Diagnostic, error) {
				var ds []Diagnostic
				for _, f := range p.Files() {
					for i, line := range p.Lines(f.Rel) {
						if strings.Contains(line, "rawOrderWrite()") {
							ds = append(ds, Diagnostic{RuleID: "ACME101", File: f.Rel, Line: i + 1, Message: "order write outside audit"})
						}
					}
				}
				return ds, nil
			},
		})
	})
}

func runCustomAudit(t *testing.T, source, config string) *Report {
	t.Helper()
	dir := t.TempDir()
	writeTemp(t, dir, "a.go", source)
	cfgPath := ""
	if config != "" {
		cfgPath = writeTemp(t, dir, "gofastr.settings.yml", config)
	}
	cfg, err := LoadConfig(dir, cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	report, err := Run(mustPass(t, dir, cfg), RunOptions{Analyzers: []string{"acme-audit"}})
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func TestCustomRulesRideTheWholePipeline(t *testing.T) {
	registerCustomAuditRule()
	report := runCustomAudit(t, "package a\n\nfunc f() { rawOrderWrite() }\n", "")
	if len(report.Diagnostics) != 1 || report.Diagnostics[0].RuleID != "ACME101" || report.Passed() {
		t.Fatalf("diagnostics = %+v, passed = %v", report.Diagnostics, report.Passed())
	}
	if d := report.Diagnostics[0]; d.Severity != SeverityError || d.Rule == nil || d.Rule.Why == "" {
		t.Errorf("custom finding missing rule doc: %+v", d)
	}
	suppressed := runCustomAudit(t, "package a\n\nfunc f() { rawOrderWrite() } //gofastr:allow(ACME101) legacy\n", "")
	if len(suppressed.Diagnostics) != 0 || suppressed.Suppressed != 1 {
		t.Errorf("suppression did not apply: %+v", suppressed.Diagnostics)
	}
	if relaxed := runCustomAudit(t, "package a\n\nfunc f() { rawOrderWrite() }\n", "contracts:\n  rules:\n    ACME101: off\n"); len(relaxed.Diagnostics) != 0 {
		t.Errorf("config did not disable custom rule: %+v", relaxed.Diagnostics)
	}
}

func countStaleFindings(r *Report) int {
	n := 0
	for _, d := range r.Diagnostics {
		if d.RuleID == RuleSuppressionStale {
			n++
		}
	}
	return n
}

func TestStaleSuppressionIsWaivableLikeAnyFinding(t *testing.T) {
	const staleFile = "package a\n\n//gofastr:allow(GOFASTR1403) no longer trips\nfunc f() {}\n"
	if got := countStaleFindings(tripRun(t, staleFile)); got != 1 {
		t.Fatalf("premise: stale findings = %d, want 1", got)
	}
	waived := tripRun(t, "package a\n\n//gofastr:allow-file(GOFASTR0002) vendored\n\n//gofastr:allow(GOFASTR1403) no longer trips\nfunc f() {}\n")
	if countStaleFindings(waived) != 0 || waived.Suppressed == 0 {
		t.Errorf("waived stale failed: suppressed=%d diags=%+v", waived.Suppressed, waived.Diagnostics)
	}
	exempt := tripRunFiles(t, map[string]string{
		"a.go":                 staleFile,
		"gofastr.settings.yml": "contracts:\n  rules:\n    GOFASTR0002:\n      exempt: [\"a.go\"]\n",
	}, nil)
	if countStaleFindings(exempt) != 0 {
		t.Errorf("exempt stale findings = %+v", exempt.Diagnostics)
	}
}

func TestStaleSuppressionRuleCanBeTurnedOff(t *testing.T) {
	off := tripRunFiles(t, map[string]string{
		"a.go":                 "package a\n\n//gofastr:allow(GOFASTR1403) no longer trips\nfunc f() {}\n",
		"gofastr.settings.yml": "contracts:\n  rules:\n    GOFASTR0002: off\n",
	}, nil)
	if countStaleFindings(off) != 0 || len(off.Diagnostics) != 0 {
		t.Errorf("stale rule off still reported: %+v", off.Diagnostics)
	}
}

func TestReportWaiversCarryTheReason(t *testing.T) {
	registerTempAnalyzer(t, &Analyzer{
		Name: "waiver-claim", Rules: []string{RulePublicEntity},
		Run: func(*Pass) ([]Diagnostic, error) {
			return []Diagnostic{{RuleID: RulePublicEntity, File: "a.go", Line: 3, Message: "entity is Public"}}, nil
		},
	})
	dir := t.TempDir()
	writeTemp(t, dir, "a.go", "package a\n\nvar x = 1 //gofastr:allow("+RulePublicEntity+") read by the kiosk\n")
	r, err := Run(mustPass(t, dir, DefaultConfig()), RunOptions{Analyzers: []string{"waiver-claim"}})
	if err != nil {
		t.Fatal(err)
	}
	want := Waiver{Rule: RulePublicEntity, File: "a.go", Line: 3, Message: "entity is Public", Reason: "read by the kiosk"}
	if len(r.Diagnostics) != 0 || r.Suppressed != 1 || len(r.Waivers) != 1 || r.Waivers[0] != want {
		t.Errorf("findings=%+v suppressed=%d waivers=%+v", r.Diagnostics, r.Suppressed, r.Waivers)
	}
	if out, err := FormatJSON(r); err != nil || strings.Contains(string(out), "kiosk") {
		t.Errorf("JSON leaked waiver: %v\n%s", err, out)
	}
}

func TestPanickingAnalyzerDoesNotKillTheRun(t *testing.T) {
	registerTempAnalyzer(t, &Analyzer{
		Name: "test-panicker", Doc: "panics on purpose", Rules: []string{RuleUntestedRoute},
		Run: func(*Pass) ([]Diagnostic, error) { panic("boom") },
	})
	dir := t.TempDir()
	writeTemp(t, dir, "a.go", "package a\n")
	report, err := Run(mustPass(t, dir, DefaultConfig()), RunOptions{})
	if err != nil {
		t.Fatalf("panicking analyzer aborted run: %v", err)
	}
	named := false
	for _, e := range report.Errors {
		if strings.Contains(e, "test-panicker") && strings.Contains(e, "boom") {
			named = true
		}
	}
	if !named || report.Passed() {
		t.Fatalf("panic not attributed or run passed: errors=%v passed=%v", report.Errors, report.Passed())
	}
}

func writeTemp(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func mustPass(t *testing.T, dir string, cfg *Config) *Pass {
	t.Helper()
	p, err := NewPass(dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func mustRule(t *testing.T, id string) Rule {
	t.Helper()
	r, ok := LookupRule(id)
	if !ok {
		t.Fatalf("rule %s missing from catalog", id)
	}
	return r
}

func mustLoadSettings(t *testing.T, yml string) *Config {
	t.Helper()
	dir := t.TempDir()
	writeTemp(t, dir, "gofastr.settings.yml", yml)
	cfg, err := LoadConfig(dir, "")
	if err != nil {
		t.Fatalf("LoadConfig(%q): %v", yml, err)
	}
	return cfg
}

func mustRejectSettings(t *testing.T, yml, wantSub string) {
	t.Helper()
	dir := t.TempDir()
	writeTemp(t, dir, "gofastr.settings.yml", yml)
	_, err := LoadConfig(dir, "")
	if err == nil || (wantSub != "" && !strings.Contains(err.Error(), wantSub)) {
		t.Fatalf("LoadConfig(%q) err = %v, want substring %q", yml, err, wantSub)
	}
}

func probePass(t *testing.T, files map[string]string) (*Pass, *suppressionSet) {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		writeTemp(t, dir, name, body)
	}
	p := mustPass(t, dir, DefaultConfig())
	return p, collectSuppressions(p)
}

func diag(rule, file string) Diagnostic { return Diagnostic{RuleID: rule, File: file, Line: 1} }

func gitRunner(t *testing.T, dir string) func(...string) {
	t.Helper()
	return func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

func sweepGitRepo(t *testing.T) (string, func(...string)) {
	t.Helper()
	dir := t.TempDir()
	git := gitRunner(t, dir)
	git("init", "-q", "-b", "main", ".")
	git("config", "user.email", "t@example.com")
	git("config", "user.name", "t")
	writeTemp(t, dir, "base.go", "package a\n")
	git("add", "-A")
	git("commit", "-qm", "base")
	return dir, git
}

func restrictPassFixture(t *testing.T, path string, mode fs.FileMode) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires Unix permissions and a non-root user")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(path, info.Mode().Perm()); err != nil {
			t.Error(err)
		}
	})
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func registerTempAnalyzer(t *testing.T, a *Analyzer) {
	t.Helper()
	Register(a)
	t.Cleanup(func() {
		analyzerMu.Lock()
		delete(analyzers, a.Name)
		analyzerMu.Unlock()
	})
}

var registerOnce sync.Once

func registerTripAnalyzer() {
	registerOnce.Do(func() {
		Register(&Analyzer{
			Name: "test-trip", Doc: "emits GOFASTR1403 on every line containing trip()",
			Rules: []string{RuleHTMLConcat},
			Run: func(p *Pass) ([]Diagnostic, error) {
				var ds []Diagnostic
				for _, f := range p.Files() {
					for i, line := range p.Lines(f.Rel) {
						if strings.Contains(line, "trip()") {
							ds = append(ds, Diagnostic{RuleID: RuleHTMLConcat, File: f.Rel, Line: i + 1, Message: "tripped"})
						}
					}
				}
				return ds, nil
			},
		})
	})
}

func tripRun(t *testing.T, source string) *Report {
	t.Helper()
	return tripRunFiles(t, map[string]string{"a.go": source}, nil)
}

func tripRunFiles(t *testing.T, files map[string]string, mutateCfg func(*Config)) *Report {
	t.Helper()
	registerTripAnalyzer()
	dir := t.TempDir()
	for name, body := range files {
		writeTemp(t, dir, name, body)
	}
	cfg, err := LoadConfig(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if mutateCfg != nil {
		mutateCfg(cfg)
	}
	report, err := Run(mustPass(t, dir, cfg), RunOptions{Analyzers: []string{"test-trip"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Errors) > 0 {
		t.Fatalf("analyzer errors: %v", report.Errors)
	}
	return report
}

func assertContainsAll(t *testing.T, text string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("output missing %q:\n%s", want, text)
		}
	}
}

func mustUnmarshalJSON(t *testing.T, data []byte, dst any) {
	t.Helper()
	if err := json.Unmarshal(data, dst); err != nil {
		t.Fatal(err)
	}
}

func relPaths(fs []SourceFile) []string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = f.Rel
	}
	return out
}

func registerRuleForTest(t *testing.T, r Rule) {
	t.Helper()
	RegisterRules(r)
	t.Cleanup(func() {
		ruleMu.Lock()
		defer ruleMu.Unlock()
		delete(rulesByID, r.ID)
		delete(rulesBySlug, r.Slug)
	})
}

func sweepValidRule(id string) Rule {
	return Rule{
		ID: id, Slug: "data/sweep-" + strings.ToLower(id), Title: "t", Capability: CapData,
		Severity: SeverityWarn, Summary: "s", Why: "w", Fix: "f", Doc: "entity-declarations",
		Examples: []Example{{Bad: "b", Good: "g"}},
	}
}

func TestSEOPageDeferralMatchesBrowserPath(t *testing.T) {
	dir := t.TempDir()
	writeTemp(t, dir, "gofastr.settings.yml", `contracts:
  defer:
    - rule: seo/missing-description
      route: /café
      reason: Later
    - rule: GOFASTR2101
      route: /café/a%2Fb
      reason: Later
`)
	cfg, err := LoadConfig(dir, "")
	if err != nil || cfg.Deferrals[0].Target != "/caf%C3%A9" || cfg.Deferrals[1].Target != "/caf%C3%A9/a%2Fb" {
		t.Fatalf("page targets: %+v %v", cfg, err)
	}
}

func TestDeferralSettingsRejectUnsafeEntries(t *testing.T) {
	for _, body := range []string{
		"  defer:\n    - rule: GOFASTR2101\n      route: /café\n      reason: later\n    - rule: GOFASTR2101\n      route: /caf%C3%A9\n      reason: duplicate",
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
	checkDeferralOrder(t, p)
}

func checkDeferralOrder(t *testing.T, p *Pass) {
	t.Helper()
	covered := Deferral{RuleID: RuleRouteNotExercised, Selector: "route", Target: "GET /orders", Reason: "later"}
	invalid := Deferral{RuleID: RuleRouteNotExercised, Selector: "route", Reason: "later"}
	for i, order := range [][]Deferral{{invalid, covered}, {covered, invalid}} {
		p.Config.Deferrals = order
		mixed := &Report{}
		mixed.evaluateDeferrals(p, func(Rule) bool { return true }, nil, false)
		if len(mixed.Errors) != 1 || len(mixed.Deferred) != 1 || mixed.Deferred[0].Status != "unverified" {
			t.Fatalf("invalid entry at index %d: errors %v, deferred %+v", i, mixed.Errors, mixed.Deferred)
		}
	}
}

func TestDeferralsReadTheAxeManifestAndRefuseAWrongSelector(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", dir)
	writeTemp(t, dir, "gofastr.settings.yml", "contracts:\n  defer:\n"+
		"    - rule: accessibility/missing-axe-coverage\n      route: /orders\n      reason: Need browser\n")
	cfg, err := LoadConfig(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	p := mustPass(t, dir, cfg)
	for manifest, want := range map[string]string{
		`{"version":2,"pages":{"/orders":["light"]}}`: "resolved",
		`{"version":2,"pages":{"/other":["light"]}}`:  "open",
	} {
		writeTemp(t, dir, axecov.FileName, manifest)
		scanned := &Report{}
		scanned.evaluateDeferrals(p, func(Rule) bool { return true }, nil, true)
		if got := scanned.Deferred[0].Status; got != want {
			t.Errorf("axe deferral with manifest %s is %q, want %q", manifest, got, want)
		}
	}
	fresh := mustPass(t, dir, cfg)
	fresh.RecordCovered(RuleRouteNotExercised, "GET /orders")
	if fresh.covered != nil {
		t.Error("a pass outside a run recorded coverage evidence")
	}
	fresh.Config.Deferrals = []Deferral{{RuleID: RuleHookNotFired, Selector: "route", Target: "orders beforeCreate", Reason: "later"}}
	handBuilt := &Report{}
	handBuilt.evaluateDeferrals(fresh, func(Rule) bool { return true }, nil, true)
	if len(handBuilt.Deferred) != 0 || len(handBuilt.Errors) != 1 || !strings.Contains(handBuilt.Errors[0], "invalid deferral") {
		t.Errorf("a deferral with the wrong selector gave %+v, errors %v", handBuilt.Deferred, handBuilt.Errors)
	}
}

func TestRunMovesADeferredFindingOutOfTheReportAndItsBaselineSlot(t *testing.T) {
	dir := t.TempDir()
	writeTemp(t, dir, "gofastr.settings.yml", "contracts:\n  strict: true\n  defer:\n"+
		"    - rule: "+RuleUntestedRoute+"\n      route: GET /orders\n      reason: Need route tests\n"+
		"    - rule: "+RuleEntityNotExercised+"\n      entity: orders\n      reason: Need entity tests\n")
	writeTemp(t, dir, "orders.go", "package a\n\nfunc list() {}\nfunc create() {}\nfunc entity() {} //gofastr:allow("+RuleEntityNotExercised+") covered by hand\n")
	route := func(line int, method string) Diagnostic {
		return Diagnostic{RuleID: RuleUntestedRoute, File: "orders.go", Line: line, Message: "untested",
			Evidence: map[string]string{"method": method, "pattern": "/orders"}}
	}
	registerTempAnalyzer(t, &Analyzer{
		Name: "test-defer", Doc: "emits two route findings and one entity finding",
		Rules: []string{RuleUntestedRoute, RuleEntityNotExercised},
		Run: func(*Pass) ([]Diagnostic, error) {
			return []Diagnostic{route(3, "GET"), route(4, "POST"), {
				RuleID: RuleEntityNotExercised, File: "orders.go", Line: 5, Message: "not exercised",
				Suggestion: "Create an order in a test.", Evidence: map[string]string{"entity": "orders"},
			}}, nil
		},
	})
	cfg, err := LoadConfig(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	run := func() *Report {
		t.Helper()
		report, err := Run(mustPass(t, dir, cfg), RunOptions{Analyzers: []string{"test-defer"}})
		if err != nil {
			t.Fatal(err)
		}
		return report
	}
	report := run()
	if len(report.Diagnostics) != 1 || report.Diagnostics[0].Line != 4 {
		t.Fatalf("diagnostics = %+v, want only the POST route that nobody deferred", report.Diagnostics)
	}
	if len(report.Deferred) != 2 || report.PendingDeferrals() != 2 {
		t.Fatalf("deferred = %+v, want both entries open", report.Deferred)
	}
	if got := report.Deferred[0]; got.Status != "open" || got.Location != "orders.go:3" || got.Fix != mustRule(t, RuleUntestedRoute).Fix {
		t.Errorf("deferred route = %+v, want it open at orders.go:3 with the rule's fix", got)
	}
	if got := report.Deferred[1]; got.Status != "open" || got.Location != "orders.go:5" || got.Fix != "Create an order in a test." {
		t.Errorf("waived and deferred entity = %+v, want it open at orders.go:5 with the finding's own fix", got)
	}
	assertDeferredRouteBaseline(t, report, run)
	if got := (&Report{}).FormatDeferred(); !strings.Contains(got, "No deferred requirements") {
		t.Errorf("empty checklist = %q", got)
	}
}

func assertDeferredRouteBaseline(t *testing.T, report *Report, run func() *Report) {
	t.Helper()
	want := []BaselineDeferral{{RuleUntestedRoute, "orders.go", "GET /orders"}}
	baseline := NewBaseline(report, time.Unix(0, 0), "")
	if !slices.Equal(baseline.Deferred, want) || baseline.Counts[RuleUntestedRoute]["orders.go"] != 1 {
		t.Fatalf("baseline = %+v, want one accepted route and the deferred one beside it", baseline)
	}
	if res := run().ApplyBaseline(baseline); res.Accepted != 1 || len(res.Fixed) != 0 {
		t.Errorf("same deferrals as the baseline: %+v, want the POST route accepted and nothing fixed", res)
	}
	baseline.Counts[RuleUntestedRoute]["orders.go"], baseline.Deferred = 2, nil
	freed := []BaselineDelta{{RuleID: RuleUntestedRoute, File: "orders.go", Baseline: 2, Current: 1}}
	if res := run().ApplyBaseline(baseline); res.Accepted != 1 || !slices.Equal(res.Fixed, freed) {
		t.Errorf("deferred after the baseline: %+v, want its slot claimed and reported as %+v", res, freed)
	}
}

func TestSEOSourceFollowsTheAppSourceAndItsPublicFiles(t *testing.T) {
	dir := t.TempDir()
	writeTemp(t, dir, "main.go", "package main\n")
	writeTemp(t, dir, "main_test.go", "package main\n")
	writeTemp(t, dir, "public/index.html", "<title>a</title>")
	writeTemp(t, dir, "public/robots.txt", "User-agent: *\n")
	link := filepath.Join(dir, "public", "moved.html")
	if err := os.Symlink("gone.html", link); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	source := func() string { return mustPass(t, dir, DefaultConfig()).SEOSource() }
	last := source()
	if len(last) != 64 || last != source() {
		t.Fatalf("fingerprint %q is not a stable SHA-256", last)
	}
	writeTemp(t, dir, "main_test.go", "package main\n\nvar t int\n")
	if got := source(); got != last {
		t.Error("a test file changed the fingerprint")
	}
	for name, change := range map[string]func(){
		"a source file":         func() { writeTemp(t, dir, "main.go", "package main\n\nvar v int\n") },
		"a page":                func() { writeTemp(t, dir, "public/index.html", "<title>b</title>") },
		"robots.txt":            func() { writeTemp(t, dir, "public/robots.txt", "User-agent: *\nDisallow: /\n") },
		"where a link points":   func() { retarget(t, link, "elsewhere.html") },
		"a sitemap that is new": func() { writeTemp(t, dir, "public/sitemap.xml", "<urlset/>") },
	} {
		change()
		got := source()
		if got == last || len(got) != 64 {
			t.Errorf("changing %s left the fingerprint at %q", name, got)
		}
		last = got
	}
	p := mustPass(t, dir, DefaultConfig())
	if err := os.Remove(filepath.Join(dir, "public", "index.html")); err != nil {
		t.Fatal(err)
	}
	if got := p.SEOSource(); got != "" {
		t.Errorf("a page deleted after discovery still gave the fingerprint %q", got)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if got := p.SEOSource(); got != "" {
		t.Errorf("a deleted root still gave the fingerprint %q", got)
	}
}

func retarget(t *testing.T, link, dest string) {
	t.Helper()
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dest, link); err != nil {
		t.Fatal(err)
	}
}

func assertQualityRelaxations(t *testing.T, tuned *Config) {
	t.Helper()
	if tuned.Complexity.Max != 25 || tuned.Complexity.IncludeTests {
		t.Fatalf("complexity config = %+v", tuned.Complexity)
	}
	if tuned.Duplication.Tokens != 120 || tuned.Duplication.IncludeTests {
		t.Fatalf("duplication config = %+v", tuned.Duplication)
	}
	cRule, _ := LookupRule(RuleCognitiveComplexity)
	dRule, _ := LookupRule(RuleDuplicateCode)
	if tuned.SeverityFor(cRule) != SeverityWarn || !tuned.ExemptFor(cRule, "legacy/a.go") || !tuned.ExemptFor(dRule, "fixtures/b.go") {
		t.Fatalf("unexpected severity/exempt: sev=%v cEx=%v dEx=%v", tuned.SeverityFor(cRule), tuned.ExemptFor(cRule, "legacy/a.go"), tuned.ExemptFor(dRule, "fixtures/b.go"))
	}
	rels := strings.Join(tuned.Relaxations(), "\n")
	for _, want := range []string{"complexity max → 25", "complexity include_tests → false", "duplication tokens → 120", "duplication include_tests → false"} {
		if !strings.Contains(rels, want) {
			t.Errorf("Relaxations() missing %q:\n%s", want, rels)
		}
	}
}

func TestQualityConfigTuningAndDisabling(t *testing.T) {
	def := DefaultConfig()
	if def.Complexity.Max != DefaultMaxComplexity || !def.Complexity.IncludeTests ||
		def.Duplication.Tokens != DefaultDuplicationTokens || !def.Duplication.IncludeTests || len(def.Relaxations()) != 0 {
		t.Fatalf("unexpected quality defaults: %+v %+v %v", def.Complexity, def.Duplication, def.Relaxations())
	}
	tuned := mustLoadSettings(t, `contracts:
  complexity:
    max: 25
    include_tests: false
    severity: warn
    exempt: ["legacy/**"]
  dupl:
    threshold: 120
    include-tests: false
    exempt: ["fixtures/**"]
`)
	assertQualityRelaxations(t, tuned)

	cRule, _ := LookupRule(RuleCognitiveComplexity)
	dRule, _ := LookupRule(RuleDuplicateCode)
	for name, yml := range map[string]string{
		"max 0":           "contracts:\n  complexity:\n    max: 0\n  duplication:\n    tokens: 0\n",
		"enabled false":   "contracts:\n  complexity:\n    enabled: false\n  duplication:\n    enabled: false\n",
		"scalar off":      "contracts:\n  complexity: off\n  duplication: false\n",
		"quality cap off": "contracts:\n  quality: off\n",
		"rules off":       "contracts:\n  rules:\n    GOFASTR2201: off\n    GOFASTR2202: off\n",
	} {
		cfg := mustLoadSettings(t, yml)
		if cfg.Enabled(cRule) || cfg.Enabled(dRule) {
			t.Errorf("%s: expected both quality rules disabled", name)
		}
	}
	for _, tc := range []struct{ name, yml, sub string }{
		{"negative max", "contracts:\n  complexity:\n    max: -1\n", "non-negative integer"},
		{"negative tokens", "contracts:\n  duplication:\n    tokens: -5\n", "non-negative integer"},
		{"non-int max", "contracts:\n  complexity:\n    max: high\n", "non-negative integer"},
		{"bad include_tests", "contracts:\n  duplication:\n    include_tests: maybe\n", "expected true or false"},
		{"unknown complexity key", "contracts:\n  complexity:\n    bogus: 1\n", `unknown key "bogus" under complexity`},
		{"unknown duplication key", "contracts:\n  duplication:\n    bogus: 1\n", `unknown key "bogus" under duplication`},
		{"scalar command", "contracts:\n  complexity:\n    command: gocognit\n", "must be a non-empty list of strings"},
		{"empty command", "contracts:\n  complexity:\n    command: []\n", "must not be empty"},
		{"non-string command arg", "contracts:\n  duplication:\n    command: [dupl, 80]\n", "must be a string"},
		{"blank command bin", "contracts:\n  complexity:\n    command: [\"  \"]\n", "must not be empty"},
	} {
		mustRejectSettings(t, tc.yml, tc.sub)
	}
}

func TestReplaceAnalyzerAndCommandConfig(t *testing.T) {
	// Replace swaps a registered analyzer by name without panicking.
	const testName = "test-replaceable-quality"
	first := &Analyzer{Name: testName, Doc: "first", Rules: []string{RuleCognitiveComplexity}, Run: func(*Pass) ([]Diagnostic, error) { return nil, nil }}
	second := &Analyzer{Name: testName, Doc: "second", Rules: []string{RuleCognitiveComplexity}, Run: func(*Pass) ([]Diagnostic, error) { return nil, nil }}
	Replace(first)
	Replace(second)
	t.Cleanup(func() {
		analyzerMu.Lock()
		delete(analyzers, testName)
		analyzerMu.Unlock()
	})
	analyzerMu.RLock()
	got := analyzers[testName]
	analyzerMu.RUnlock()
	if got != second {
		t.Fatalf("Replace did not swap analyzer %q", testName)
	}

	dir := t.TempDir()
	yml := `contracts:
  complexity:
    command: ["gocognit", "-over", "{threshold}", "{files}"]
  duplication:
    command: ["dupl", "-t", "{threshold}", "-files"]
`
	writeTemp(t, dir, "gofastr.settings.yml", yml)
	cfg, err := LoadConfig(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Discovered || len(cfg.Complexity.Command) != 4 || len(cfg.Duplication.Command) != 4 {
		t.Fatalf("unexpected discovered command config: %+v %+v", cfg.Complexity, cfg.Duplication)
	}
	rels := strings.Join(cfg.Relaxations(), "\n")
	if !strings.Contains(rels, "complexity command → gocognit") || !strings.Contains(rels, "duplication command → dupl") {
		t.Errorf("Relaxations() missing commands:\n%s", rels)
	}
	if err := cfg.CheckExternalCommands(); !errors.Is(err, ErrExternalCommandNotAllowed) {
		t.Fatalf("CheckExternalCommands() = %v, want ErrExternalCommandNotAllowed", err)
	}
	cfg.AllowCommands = true
	if err := cfg.CheckExternalCommands(); err != nil {
		t.Fatalf("CheckExternalCommands() with AllowCommands=true: %v", err)
	}
	explicit, err := LoadConfig(dir, filepath.Join(dir, "gofastr.settings.yml"))
	if err != nil || explicit.Discovered || explicit.CheckExternalCommands() != nil {
		t.Fatalf("explicit LoadConfig: err=%v discovered=%v check=%v", err, explicit.Discovered, explicit.CheckExternalCommands())
	}
	t.Setenv(AllowCommandsEnv, "1")
	discovered, err := LoadConfig(dir, "")
	if err != nil || discovered.CheckExternalCommands() != nil {
		t.Fatalf("env opt-in: err=%v check=%v", err, discovered.CheckExternalCommands())
	}
}

func TestScopedAndRangeSuppressions(t *testing.T) {
	ruleComplex := mustRule(t, RuleCognitiveComplexity)
	ruleHTML := mustRule(t, RuleHTMLConcat)

	// 1. //gofastr:allow inside a func doc comment covers `func Foo()` only, not body lines.
	_, sup := probePass(t, map[string]string{"doc.go": strings.Join([]string{
		"package a",
		"",
		"//gofastr:allow(GOFASTR2201) parser state machine",
		"// Foo documents the parser.",
		"func Foo() {",
		"\t_ = 1",
		"}",
	}, "\n") + "\n"})
	if !sup.suppressed(Diagnostic{File: "doc.go", Line: 5}, ruleComplex) {
		t.Error("doc-comment //gofastr:allow did not cover func declaration line")
	}
	if sup.suppressed(Diagnostic{File: "doc.go", Line: 6}, ruleComplex) {
		t.Error("plain //gofastr:allow in func doc comment must not widen into body")
	}

	// 2. //gofastr:allow-block covers the whole func or block, not lines after it.
	_, supBlock := probePass(t, map[string]string{"blk.go": strings.Join([]string{
		"package a",
		"",
		"//gofastr:allow-block(GOFASTR1403) legacy builder",
		"// Build builds HTML.",
		"func Build() {",
		"\t_ = 1",
		"\t_ = 2",
		"}",
		"func Other() { _ = 3 }",
	}, "\n") + "\n"})
	if !supBlock.suppressed(Diagnostic{File: "blk.go", Line: 6}, ruleHTML) || !supBlock.suppressed(Diagnostic{File: "blk.go", Line: 7}, ruleHTML) {
		t.Error("allow-block did not cover func body")
	}
	if supBlock.suppressed(Diagnostic{File: "blk.go", Line: 9}, ruleHTML) {
		t.Error("allow-block leaked past end of func")
	}

	// 3. //gofastr:allow-begin / //gofastr:allow-end covers range and autofixes stale pair.
	rangeSrc := strings.Join([]string{
		"package a",
		"",
		"func f() {",
		"\t//gofastr:allow-begin(GOFASTR1403) legacy section",
		"\t_ = 1",
		"\t_ = 2",
		"\t//gofastr:allow-end(GOFASTR1403)",
		"\t_ = 3",
		"}",
	}, "\n") + "\n"
	passRange, supRange := probePass(t, map[string]string{"r.go": rangeSrc})
	if len(supRange.issues) != 0 {
		t.Fatalf("unexpected issues on valid range: %+v", supRange.issues)
	}
	if !supRange.suppressed(Diagnostic{File: "r.go", Line: 5}, ruleHTML) || !supRange.suppressed(Diagnostic{File: "r.go", Line: 6}, ruleHTML) {
		t.Error("allow-begin/end did not cover inner lines")
	}
	if supRange.suppressed(Diagnostic{File: "r.go", Line: 8}, ruleHTML) {
		t.Error("allow-begin/end leaked past allow-end")
	}
	assertStaleRangeAutofix(t, passRange)
	assertMalformedScopedDirectives(t)
}

func assertStaleRangeAutofix(t *testing.T, pass *Pass) {
	t.Helper()
	stale := collectSuppressions(pass).stale(func(Rule) bool { return true })
	if len(stale) != 1 {
		t.Fatalf("want 1 stale range suppression, got %d", len(stale))
	}
	fix := stale[0].deletion(pass)
	if fix == nil || len(fix.Edits) != 2 {
		t.Fatalf("want 2 edits deleting begin+end, got %+v", fix)
	}
}

func assertMalformedScopedDirectives(t *testing.T) {
	t.Helper()
	for _, tc := range []struct {
		name string
		src  string
		want string
	}{
		{"unclosed begin", "package a\nfunc f() {\n\t//gofastr:allow-begin(GOFASTR1403) forgot end\n\t_ = 1\n}\n", "never closed"},
		{"unmatched end", "package a\nfunc f() {\n\t//gofastr:allow-end\n}\n", "no matching"},
		{"block on non-block", "package a\nfunc f() {\n\t//gofastr:allow-block(GOFASTR1403) not a block\n\t_ = 1\n}\n", "must precede or sit on a Go declaration or block"},
		{"vet analyzer in block", "package a\n//gofastr:allow-block(mapwriter) bad\nfunc f() {}\n", "only honors line-level"},
		{"vet analyzer in begin", "package a\nfunc f() {\n\t//gofastr:allow-begin(mapwriter) bad\n\t//gofastr:allow-end\n}\n", "only honors line-level"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, sup := probePass(t, map[string]string{"bad.go": tc.src})
			if len(sup.issues) == 0 || !strings.Contains(sup.issues[0].Message, tc.want) {
				t.Fatalf("got issues %+v, want substring %q", sup.issues, tc.want)
			}
		})
	}
}

func TestConfigAllowEntriesAndWriter(t *testing.T) {
	assertConfigAllowMatching(t)
	assertConfigAllowValidation(t)
	assertAppendAllowEntriesRoundTrip(t)
}

func assertConfigAllowMatching(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	writeTemp(t, dir, "go.mod", "module example.com/app\n\ngo 1.27\n")
	writeTemp(t, dir, "pkg/a/a.go", "package a\n\ntype Parser struct{}\n\nfunc (p *Parser) ParseExpr() {\n\t_ = 1\n}\n")
	writeTemp(t, dir, "pkg/b/b.go", "package b\n\nfunc CopyExpr() {\n\t_ = 1\n}\n")
	writeTemp(t, dir, "gofastr.settings.yml", `version: 1
contracts:
  allow:
    - rule: quality/cognitive-complexity
      file: pkg/a/a.go
      function: ParseExpr
      reason: recursive descent mirrors grammar
    - rule: GOFASTR2202
      files:
        - pkg/a/*.go
        - pkg/b/*.go
      functions:
        - "(*Parser).ParseExpr"
        - CopyExpr
      reason: separate microservices share wire schema
    - rule: GOFASTR1403
      file: pkg/a/a.go
      match: "legacy snippet"
      reason: static legacy template
`)
	cfg, err := LoadConfig(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	pass := mustPass(t, dir, cfg)
	if !strings.Contains(strings.Join(cfg.Relaxations(), "\n"), "allow GOFASTR2201") {
		t.Errorf("Relaxations() missing allow entry: %v", cfg.Relaxations())
	}
	reason, ok := cfg.AllowFor(pass, Diagnostic{RuleID: RuleCognitiveComplexity, File: "pkg/a/a.go", Line: 5}, mustRule(t, RuleCognitiveComplexity))
	if !ok || reason != "recursive descent mirrors grammar" {
		t.Fatalf("AllowFor complexity = (%q, %v), want matched", reason, ok)
	}
	dupRule := mustRule(t, RuleDuplicateCode)
	if _, ok := cfg.AllowFor(pass, Diagnostic{RuleID: RuleDuplicateCode, File: "pkg/a/a.go", Line: 6, Evidence: map[string]string{"matches": "pkg/b/b.go:3-5"}}, dupRule); !ok {
		t.Fatal("AllowFor duplicate pair did not match")
	}
	if _, ok := cfg.AllowFor(pass, Diagnostic{RuleID: RuleDuplicateCode, File: "pkg/a/a.go", Line: 6, Evidence: map[string]string{"matches": "pkg/c/c.go:3-5"}}, dupRule); ok {
		t.Fatal("AllowFor duplicate pair must not match unlisted third file")
	}
	if _, ok := cfg.AllowFor(pass, Diagnostic{RuleID: RuleHTMLConcat, File: "pkg/a/a.go", Line: 6, Message: "has legacy snippet here"}, mustRule(t, RuleHTMLConcat)); !ok {
		t.Fatal("AllowFor match substring did not match")
	}
	// When gofastr.settings.yml sits in a parent directory of pass.Root, AllowFor rebases d.File and peers relative to the settings directory.
	subPass := mustPass(t, filepath.Join(dir, "pkg"), cfg)
	if _, ok := cfg.AllowFor(subPass, Diagnostic{RuleID: RuleCognitiveComplexity, File: "a/a.go", Line: 5}, mustRule(t, RuleCognitiveComplexity)); !ok {
		t.Fatal("AllowFor ancestor-config single-file entry did not match subdir pass")
	}
	if _, ok := cfg.AllowFor(subPass, Diagnostic{RuleID: RuleDuplicateCode, File: "a/a.go", Line: 6, Evidence: map[string]string{"matches": "b/b.go:3-5"}}, dupRule); !ok {
		t.Fatal("AllowFor ancestor-config multi-file entry did not match subdir pass")
	}
}

func assertConfigAllowValidation(t *testing.T) {
	t.Helper()
	for _, tc := range []struct{ yml, sub string }{
		{"contracts:\n  allow:\n    - rule: all\n      file: a.go\n      reason: no\n", "not allowed"},
		{"contracts:\n  allow:\n    - rule: GOFASTR2201\n      file: a.go\n", "non-empty reason"},
		{"contracts:\n  allow:\n    - rule: GOFASTR2201\n      reason: too broad\n", "at least one selector"},
		{"contracts:\n  allow:\n    - rule: GOFASTR9999\n      file: a.go\n      reason: bad\n", "unknown rule"},
		{"contracts:\n  allow:\n    - rule: GOFASTR2201\n      file: a.go\n      reason: ok\n      bogus: 1\n", "unknown key"},
	} {
		mustRejectSettings(t, tc.yml, tc.sub)
	}
}

func assertAppendAllowEntriesRoundTrip(t *testing.T) {
	t.Helper()
	assertAllowEdgeCases(t)
	assertAllowNonMatchesAndReceivers(t)
	assertReplaceAndCheckRuleCommandGuards(t, t.TempDir())
}

func assertAllowEdgeCases(t *testing.T) {
	t.Helper()
	// Pointer-receiver * must NOT act as a glob wildcard; generics normalize cleanly.
	if MatchFuncName("(*Store).Save", "(*CacheStore).Save") {
		t.Fatal("pointer-receiver * acted as glob wildcard")
	}
	if !MatchFuncName("(*Store[T]).Save", "(*Store).Save") || !MatchFuncName("(*Store).Save", "(*Store[K,V]).Save") || !MatchFuncName("Store.Save", "(*Store).Save") || !MatchFuncName("Save*", "(*Store).SaveAll") {
		t.Fatal("generic/receiver/glob MatchFuncName mismatch")
	}
	if !MatchFuncName("*Parser*", "(*Parser).Run") || !MatchFuncName("*Parser.Run", "(*Parser).Run") || MatchFuncName("", "a") {
		t.Fatal("glob/empty MatchFuncName mismatch")
	}
	// Canonical allow-begin(ID) closed by allow-end(slug) + LabeledStmt allow-block + CSS allow-block refusal.
	_, sup := probePass(t, map[string]string{
		"a.go":  "package a\nfunc f() {\n\t//gofastr:allow-begin(GOFASTR2202) why\n\t_ = 1\n\t//gofastr:allow-end(quality/duplicate-code)\n\t//gofastr:allow-block(GOFASTR1403) why\nloop:\n\tfor { break loop }\n}\n",
		"b.css": "/* gofastr:allow-block(GOFASTR1811) bad */\n.x { color: red; }\n",
	})
	if len(sup.issues) != 1 || sup.issues[0].File != "b.css" {
		t.Fatalf("expected only CSS allow-block issue, got %+v", sup.issues)
	}
	_, edgeSup := probePass(t, map[string]string{
		"edge.go": "package a\nfunc f() {\n\t//gofastr:allow-end(GOFASTR1403)\n\t//gofastr:allow-begin(GOFASTR1403)\n\t//gofastr:allow-end(GOFASTR1403)\n\t//gofastr:allow-begin(GOFASTR2201) why\n\t//gofastr:allow-end(NOPE9999)\n}\n",
	})
	if len(edgeSup.issues) < 3 {
		t.Fatalf("expected >= 3 suppression issues, got %+v", edgeSup.issues)
	}
}

func assertAllowNonMatchesAndReceivers(t *testing.T) {
	t.Helper()
	sub := t.TempDir()
	writeTemp(t, sub, "go.mod", "module example.com/app\n\ngo 1.27\n")
	writeTemp(t, sub, "a.go", "package a\ntype G[T any] struct{}\ntype M[K comparable, V any] struct{}\nfunc (g *G[T]) Run() {\n\t_ = 1\n}\nfunc (m *M[K, V]) Get() {\n\t_ = 2\n}\n")
	writeTemp(t, sub, "b.go", "package a\nvar Top = 1\nfunc Twin() {\n\t_ = 1\n}\n")
	pass := mustPass(t, sub, DefaultConfig())
	if EnclosingFuncName(pass, "a.go", 5) != "(*G).Run" || EnclosingFuncName(pass, "a.go", 8) != "(*M).Get" {
		t.Fatalf("generic EnclosingFuncName failed: %q %q", EnclosingFuncName(pass, "a.go", 5), EnclosingFuncName(pass, "a.go", 8))
	}
	if EnclosingFuncName(nil, "a.go", 5) != "" || EnclosingFuncName(pass, "missing.go", 5) != "" || FuncDisplayName(nil) != "" {
		t.Fatal("nil/missing EnclosingFuncName or FuncDisplayName failed")
	}
	dup := Diagnostic{RuleID: RuleDuplicateCode, File: "a.go", Line: 5, Evidence: map[string]string{"matches": "b.go:4-5"}}
	if got := DiagnosticGroupFiles(dup); len(got) != 2 || got[0] != "a.go" || got[1] != "b.go" {
		t.Fatalf("DiagnosticGroupFiles = %v", got)
	}
	if got := DiagnosticGroupFunctions(pass, dup); len(got) != 2 {
		t.Fatalf("DiagnosticGroupFunctions = %v", got)
	}
	assertAllowEntryRejectsAndMisses(t, pass)
}

func assertAllowEntryRejectsAndMisses(t *testing.T, pass *Pass) {
	t.Helper()
	cfg := DefaultConfig()
	cfg.Allow = []AllowEntry{
		{Rule: RuleCognitiveComplexity, File: "a.go", Function: "(*G).Run", Match: "score", Reason: "ok"},
		{Rule: RuleDuplicateCode, Files: []string{"a.go", "b.go"}, Functions: []string{"(*G).Run", "Twin"}, Reason: "ok"},
	}
	for _, tc := range []struct {
		d Diagnostic
		r Rule
	}{
		{Diagnostic{RuleID: RuleHTMLConcat, File: "a.go", Line: 5}, mustRule(t, RuleHTMLConcat)},
		{Diagnostic{RuleID: RuleCognitiveComplexity, File: "other.go", Line: 5, Message: "score"}, mustRule(t, RuleCognitiveComplexity)},
		{Diagnostic{RuleID: RuleCognitiveComplexity, File: "a.go", Line: 8, Message: "score"}, mustRule(t, RuleCognitiveComplexity)},
		{Diagnostic{RuleID: RuleCognitiveComplexity, File: "a.go", Line: 5, Message: "other"}, mustRule(t, RuleCognitiveComplexity)},
		{Diagnostic{RuleID: RuleDuplicateCode, File: "", Line: 5}, mustRule(t, RuleDuplicateCode)},
		{Diagnostic{RuleID: RuleDuplicateCode, File: "a.go", Line: 1}, mustRule(t, RuleDuplicateCode)},
		{Diagnostic{RuleID: RuleDuplicateCode, File: "a.go", Line: 5, Evidence: map[string]string{"matches": "badentry, a.go:0-0"}}, mustRule(t, RuleDuplicateCode)},
		{Diagnostic{RuleID: RuleDuplicateCode, File: "a.go", Line: 5, Evidence: map[string]string{"matches": "b.go:2-2"}}, mustRule(t, RuleDuplicateCode)},
		{Diagnostic{RuleID: RuleDuplicateCode, File: "a.go", Line: 5, Evidence: map[string]string{"matches": "a.go:8-8"}}, mustRule(t, RuleDuplicateCode)},
	} {
		if _, ok := cfg.AllowFor(pass, tc.d, tc.r); ok {
			t.Errorf("AllowFor unexpectedly matched %+v", tc.d)
		}
	}
	if got := DiagnosticFuncName(pass, Diagnostic{Evidence: map[string]string{"function": "ExplicitFn"}}); got != "ExplicitFn" {
		t.Fatalf("DiagnosticFuncName evidence = %q", got)
	}
	e := AllowEntry{Rule: "quality/cognitive-complexity", Files: []string{" ./a.go "}, Functions: []string{" (*G).Run "}, Reason: " ok "}
	if err := e.Validate(); err != nil || e.Rule != RuleCognitiveComplexity || e.Key() == "" {
		t.Fatalf("AllowEntry.Validate = (%+v, %v)", e, err)
	}
	for _, bad := range []AllowEntry{
		{Rule: RuleCognitiveComplexity, Files: []string{""}, Reason: "ok"},
		{Rule: RuleCognitiveComplexity, Functions: []string{""}, Reason: "ok"},
		{Rule: "", File: "a.go", Reason: "ok"},
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("AllowEntry(%+v).Validate() = nil, want error", bad)
		}
	}
	slugCfg := DefaultConfig()
	slugCfg.Allow = []AllowEntry{{Rule: "quality/cognitive-complexity", File: "a.go", Reason: "ok"}}
	if _, ok := slugCfg.AllowFor(pass, Diagnostic{RuleID: RuleCognitiveComplexity, File: "a.go", Line: 5}, mustRule(t, RuleCognitiveComplexity)); !ok {
		t.Fatal("AllowFor did not match rule slug entry")
	}
	for _, tc := range []struct{ yml, sub string }{
		{"contracts:\n  allow: bad\n", "must be a list"},
		{"contracts:\n  allow:\n    - scalar\n", "must be a map"},
		{"contracts:\n  allow:\n    - rule: GOFASTR2201\n      files: []\n      reason: ok\n", "must not be empty"},
		{"contracts:\n  allow:\n    - rule: GOFASTR2201\n      files: [\"\"]\n      reason: ok\n", "must not be empty"},
		{"contracts:\n  allow:\n    - rule: GOFASTR2201\n      functions:\n        a: 1\n      reason: ok\n", "expected a string or a list of strings"},
		{"contracts:\n  allow:\n    - rule: GOFASTR2201\n      functions: [\"\"]\n      reason: ok\n", "must not be empty"},
		{"contracts:\n  allow:\n    - file: a.go\n      reason: ok\n", "requires a rule"},
	} {
		mustRejectSettings(t, tc.yml, tc.sub)
	}
}

func assertReplaceAndCheckRuleCommandGuards(t *testing.T, dir string) {
	t.Helper()
	yml := "version: 1\ncontracts:\n  complexity:\n    command: [\"gocognit\"]\n  duplication:\n    command: [\"dupl\"]\n"
	writeTemp(t, dir, "cmd.yml", yml)
	cfg, err := LoadConfig(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Path = filepath.Join(dir, "cmd.yml")
	cfg.Discovered = true
	cfg.Complexity.Command = []string{"gocognit"}
	cfg.Duplication.Command = []string{"dupl"}
	if err := cfg.CheckRuleCommand(RuleCognitiveComplexity); !errors.Is(err, ErrExternalCommandNotAllowed) {
		t.Fatalf("CheckRuleCommand(2201) = %v", err)
	}
	if err := cfg.CheckRuleCommand(RuleDuplicateCode); !errors.Is(err, ErrExternalCommandNotAllowed) {
		t.Fatalf("CheckRuleCommand(2202) = %v", err)
	}
	if err := cfg.CheckRuleCommand(RuleHTMLConcat); err != nil {
		t.Fatalf("CheckRuleCommand(non-quality) = %v, want nil", err)
	}
	if err := cfg.CheckRuleCommand(RuleCognitiveComplexity); !strings.Contains(err.Error(), "complexity: gocognit. Set "+AllowCommandsEnv+"=1") {
		t.Errorf("refusal without flags = %v, want the variable alone", err)
	}
	cfg.CommandFlags = []string{"--yes", "--settings x.yml"}
	if err := cfg.CheckExternalCommands(); !strings.Contains(err.Error(), "complexity: gocognit; duplication: dupl. Pass --yes, --settings x.yml, or set "+AllowCommandsEnv+"=1") {
		t.Errorf("refusal with flags = %v, want the flags and the variable", err)
	}
	cfg.AllowCommands = true
	if err := cfg.CheckRuleCommand(RuleCognitiveComplexity); err != nil {
		t.Fatalf("CheckRuleCommand(allowed) = %v, want nil", err)
	}
	const sentinel = "test-atomic-replace-sentinel"
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected Replace panic on slug rule ID")
		}
		analyzerMu.RLock()
		_, leaked := analyzers[sentinel]
		analyzerMu.RUnlock()
		if leaked {
			t.Fatal("Replace partially mutated registry before panicking")
		}
	}()
	Replace(
		&Analyzer{Name: sentinel, Doc: "ok", Rules: []string{RuleCognitiveComplexity}, Run: func(*Pass) ([]Diagnostic, error) { return nil, nil }},
		&Analyzer{Name: "bad-slug", Doc: "bad", Rules: []string{"quality/cognitive-complexity"}, Run: func(*Pass) ([]Diagnostic, error) { return nil, nil }},
	)
}
