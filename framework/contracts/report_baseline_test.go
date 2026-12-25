package contracts

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/atomicfile"
)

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
	assertContainsAll(t, FormatText(r, TextOptions{}), "could not be read or parsed")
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
