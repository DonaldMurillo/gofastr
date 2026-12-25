package contracts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
GOFASTR1109 testing/role-not-exercised GOFASTR1110 testing/coverage-manifest-unreadable
GOFASTR1201 accessibility/missing-alt GOFASTR1202 accessibility/missing-accessible-name GOFASTR1203 accessibility/unnamed-landmark GOFASTR1204 accessibility/incomplete-form-control
GOFASTR1205 accessibility/implicit-heading-level GOFASTR1206 accessibility/missing-element-metadata
GOFASTR1301 architecture/layer-violation GOFASTR1302 architecture/forbidden-import
GOFASTR1401 security/sql-string-concat GOFASTR1402 security/form-without-csrf GOFASTR1403 security/html-concat GOFASTR1404 security/insecure-cookie
GOFASTR1405 security/hardcoded-secret GOFASTR1406 security/forwarded-proto-without-enum GOFASTR1407 security/raw-json-body-decode GOFASTR1408 security/absolute-attempts-counter
GOFASTR1409 security/unfenced-claim-write GOFASTR1410 security/folded-key-save GOFASTR1411 security/fetch-metadata-copy GOFASTR1412 security/url-attr-html-escape
GOFASTR1413 security/vary-set-overwrites GOFASTR1414 security/dialect-twin-where-drift GOFASTR1415 security/erase-export-coverage GOFASTR1416 security/inline-ddl-constraint
GOFASTR1417 security/status-update-skips-stamps GOFASTR1418 security/nullable-primary-key GOFASTR1419 security/safe-default-off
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
	RegisterRules(r)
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
		RegisterRules(out)
	}()
	ok := sweepValidRule("ACME999")
	ok.Slug = "data/x-rule-ok"
	RegisterRules(ok)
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
		{"a/*/c", "a/b/c"}, {`cmd\**`, "cmd/gofastr/main.go"},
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
	cfg := mustLoadSettings(t, "contracts:\n  rules:\n    GOFASTR1902: error\n  routing: error\n")
	unguarded, untested := mustRule(t, RuleUnguardedMutation), mustRule(t, RuleUntestedRoute)
	if unguarded.Severity != SeverityWarn {
		t.Fatalf("premise broken: %s defaults to %v", unguarded.ID, unguarded.Severity)
	}
	if cfg.SeverityFor(unguarded) != SeverityError || cfg.SeverityFor(untested) != SeverityError || len(cfg.Relaxations()) == 0 {
		t.Errorf("escalation failed: unguarded=%v untested=%v relaxations=%v", cfg.SeverityFor(unguarded), cfg.SeverityFor(untested), cfg.Relaxations())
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
