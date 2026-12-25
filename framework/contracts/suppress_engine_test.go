package contracts

import (
	"encoding/json"
	"maps"
	"os"
	"strings"
	"sync"
	"testing"
)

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
