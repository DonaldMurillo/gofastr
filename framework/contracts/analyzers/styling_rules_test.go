package analyzers_test

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core-ui/ownstyle"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
)

func ownedPair(t *testing.T, dir, pkg, name, css string) map[string]string {
	t.Helper()
	kind := ownstyle.KindScoped
	if name == "app" {
		kind = ownstyle.KindApp
	}
	sheet, diags := ownstyle.Parse(css)
	if len(diags) > 0 {
		t.Fatalf("fixture CSS does not parse: %v", diags)
	}
	model, _ := ownstyle.Model(sheet)
	gen, err := ownstyle.GenerateFile(name, kind, css, model, pkg, false)
	if err != nil {
		t.Fatalf("generate %s: %v", name, err)
	}
	return map[string]string{
		dir + "/" + ownstyle.StyleFileName(name):     css,
		dir + "/" + ownstyle.GeneratedFileName(name): gen,
	}
}

func tokensPair(t *testing.T, dir, pkg, name, css string) map[string]string {
	t.Helper()
	f, diags := ownstyle.ParseTokens(css)
	for _, d := range diags {
		if d.Severity == ownstyle.SeverityError {
			t.Fatalf("fixture tokens does not parse: %v", diags)
		}
	}
	gen, err := ownstyle.GenerateTokensFile(name, css, f, pkg, false)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		dir + "/" + ownstyle.TokensFileName(name):          css,
		dir + "/" + ownstyle.GeneratedTokensFileName(name): gen,
	}
}

func cssOnly(t *testing.T, name, css string) []contracts.Diagnostic {
	t.Helper()
	return fixture(t, ownedPair(t, "board", "board", name, css))
}

func fireAndQuiet(t *testing.T, rule, name, bad string, line, col int, good string) contracts.Diagnostic {
	t.Helper()
	d := assertOne(t, cssOnly(t, name, bad), rule)
	if d.File != "board/"+ownstyle.StyleFileName(name) || d.Line != line || d.Column != col {
		t.Errorf("%s at %s:%d:%d, want board/%s:%d:%d", rule, d.File, d.Line, d.Column, ownstyle.StyleFileName(name), line, col)
	}
	assertNot(t, cssOnly(t, name, good), rule, "documented fix")
	return d
}

func mainImporting(imports ...string) string {
	var b strings.Builder
	b.WriteString("package main\nimport (\n")
	for _, ip := range imports {
		fmt.Fprintf(&b, "\t%q\n", ip)
	}
	return b.String() + ")\nfunc main() {}\n"
}

func renderDiagnostics(ds []contracts.Diagnostic) []string {
	out := make([]string, len(ds))
	for i, d := range ds {
		out[i] = fmt.Sprintf("%s %s:%d:%d %s", d.RuleID, d.File, d.Line, d.Column, d.Message)
	}
	slices.Sort(out)
	return out
}

func twoProgramsFixture(t *testing.T) map[string]string {
	t.Helper()
	const css = ".brand { color: #ab34cd; }\n"
	return mergeFiles(
		map[string]string{
			"cmd/alpha/main.go": mainImporting("example.com/app/alpha/siteheader"),
			"cmd/beta/main.go":  mainImporting("example.com/app/beta/siteheader"),
		},
		ownedPair(t, "alpha/siteheader", "siteheader", "siteheader", css),
		ownedPair(t, "beta/siteheader", "siteheader", "siteheader", css),
	)
}

func sweepTwoCards(t *testing.T, files map[string]string) []contracts.Diagnostic {
	t.Helper()
	files["one/one.go"] = "package one\nvar One = 1\n"
	files["two/two.go"] = "package two\nvar Two = 2\n"
	return fixture(t, mergeFiles(files,
		ownedPair(t, "one", "one", "card", ".a { order: 1; }\n"),
		ownedPair(t, "two", "two", "card", ".b { order: 1; }\n"),
	))
}

func screenPair(t *testing.T, attach string) map[string]string {
	return mergeFiles(ownedPair(t, "board", "board", "board", ".column { order: 1; }\n"), map[string]string{
		"board/screen.go": "package board\nimport uiapp \"github.com/DonaldMurillo/gofastr/core-ui/app\"\n" + attach + "\nfunc column() string { return Style.Column() }\n",
	})
}

func assertDesignRuleTable(t *testing.T, rule string, cases [][2]string) {
	t.Helper()
	for _, tc := range cases {
		ds := fixture1(t, "framework/ui/x.go", "package ui\n\nvar css = `"+tc[0]+"`\n")
		assertOne(t, ds, rule, tc[1])
	}
}

func quoteCSSLines(css string) []string {
	lines := strings.SplitAfter(css, "\n")
	for i, line := range lines {
		lines[i] = strconv.Quote(line)
	}
	return lines
}

// --- owned styles ---

const boardCSS = ":scope { display: grid; }\n.column {\n  grid-column: span 2;\n  padding: var(--spacing-md);\n}\n.column.over-limit { color: var(--color-danger); }\n.lane { padding: var(--spacing-md); }\n"
const kitViewPrefix = "package view\n\nimport (\n\t\"example.com/app/board\"\n\t\"github.com/DonaldMurillo/gofastr/framework/ui\"\n)\n\n"
const widgetsUse = "package widgets\n\nimport \"example.com/app/board\"\n\nfunc lane() string {\n\treturn board.Style.Column()\n}\n"

func TestOwnedUnknownTokenOnce(t *testing.T) {
	fireAndQuiet(t, contracts.RuleUnknownThemeToken, "board", ".a {\n  color: var(--colr-primary);\n}\n", 2, 14, ".a {\n  color: var(--color-primary);\n}\n")
}
func TestOwnedHardcodedTokenValue(t *testing.T) {
	xs := style.ThemeToTokens(style.DefaultTheme())["text-xs"]
	if xs == "" {
		t.Fatal("theme has no text-xs")
	}
	fireAndQuiet(t, contracts.RuleHardcodedTokenValue, "board", ".a { font-size: "+xs+"; }\n", 1, 17, ".a { font-size: var(--text-xs); }\n")
}
func TestOwnedFallbackDrift(t *testing.T) {
	md := style.ThemeToTokens(style.DefaultTheme())["spacing-md"]
	fireAndQuiet(t, contracts.RuleFallbackDrift, "board", ".a { padding: var(--spacing-md, 13px); }\n", 1, 15, ".a { padding: var(--spacing-md, "+md+"); }\n")
}
func TestOwnedKitClassSelector(t *testing.T) {
	fireAndQuiet(t, contracts.RuleKitClassSelector, "board", ".col .fui-card-header { gap: 0; }\n", 1, 6, ".col .title { gap: 0; }\n")
}
func TestOwnedImportant(t *testing.T) {
	fireAndQuiet(t, contracts.RuleImportant, "board", ".a { order: 1 !important; }\n", 1, 15, ".a { order: 1; }\n")
}
func TestOwnedRawMediaWidth(t *testing.T) {
	fireAndQuiet(t, contracts.RuleRawMediaWidth, "board", "@media (min-width: 700px) { .a { order: 1; } }\n", 1, 20, "@media (--above-md) { .a { order: 1; } }\n")
}

func TestOwnedInvalidCustomMedia(t *testing.T) {
	for _, tc := range [][2]string{
		{"(--typo)", "unknown custom media --typo"},
		{"(--above-typo)", "unknown custom media --above-typo: the theme declares breakpoints"},
		{"not (--dark)", "custom medium --dark must stand alone or combine with `and`"},
	} {
		t.Run(tc[0], func(t *testing.T) {
			d := fireAndQuiet(t, contracts.RuleStaleStyleSource, "board", ".a {\n  @media "+tc[0]+" { color: inherit; }\n}\n", 2, 3, ".a {\n  @media ( --above-md ) and (--dark) { color: inherit; }\n}\n")
			if !strings.Contains(d.Message, tc[1]) {
				t.Errorf("message = %q, want %q", d.Message, tc[1])
			}
		})
	}
}

func runInvalidMediaCase(t *testing.T, prefix, config string, baseline bool) {
	t.Helper()
	const sheetPath = "board/board.style.css"
	const rule = contracts.RuleStaleStyleSource
	dir := t.TempDir()
	files := ownedPair(t, "board", "board", "board", prefix+"@media (--typo) { .a { color: inherit; } }\n")
	files["go.mod"] = testGoMod
	if config != "" {
		files["gofastr.settings.yml"] = "contracts:\n" + config
	}
	seedFixture(t, dir, files)
	cfg, err := contracts.LoadConfig(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	pass, err := contracts.NewPass(dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	report, err := contracts.Run(pass, contracts.RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if baseline {
		if rec := contracts.NewBaseline(report, time.Time{}, ""); rec.Counts[rule][sheetPath] != 0 {
			t.Errorf("baseline recorded invalid media: %v", rec.Counts)
		}
		report.ApplyBaseline(&contracts.Baseline{Counts: map[string]map[string]int{rule: {sheetPath: 1}}})
	}
	d := assertHas(t, report.Diagnostics, rule)
	if d.File != sheetPath || d.Line != 1+strings.Count(prefix, "\n") || d.Column != 1 || d.Severity != contracts.SeverityError || !strings.Contains(d.Message, "unknown custom media --typo") {
		t.Errorf("unexpected diagnostic: %+v", d)
	}
}

func TestOwnedInvalidMediaCannotBeWaived(t *testing.T) {
	for _, tc := range []struct {
		name, prefix, config string
		baseline             bool
	}{
		{name: "line waiver", prefix: "/* gofastr:allow(GOFASTR1814) accepted debt */\n"},
		{name: "file waiver", prefix: "/* gofastr:allow-file(GOFASTR1814) accepted debt */\n"},
		{name: "rule disabled", config: "  rules:\n    GOFASTR1814: off\n"},
		{name: "rule downgraded", config: "  rules:\n    GOFASTR1814: warn\n"},
		{name: "path exemption", config: "  rules:\n    GOFASTR1814:\n      exempt: [board/board.style.css]\n"},
		{name: "global path exemption", config: "  exempt: [board/board.style.css]\n"},
		{name: "baseline", baseline: true},
	} {
		t.Run(tc.name, func(t *testing.T) { runInvalidMediaCase(t, tc.prefix, tc.config, tc.baseline) })
	}
}

func TestOwnedStaleStyleSourceCanBeWaived(t *testing.T) {
	files := ownedPair(t, "board", "board", "board", ".a { color: inherit; }\n")
	files["board/board.style.css"] = "/* gofastr:allow(GOFASTR1814) defer regeneration */\n" + files["board/board.style.css"]
	ds := fixture(t, files)
	assertNot(t, ds, contracts.RuleStaleStyleSource, "waived")
	assertNot(t, ds, contracts.RuleSuppressionStale, "not stale")
}

func TestKitRootStyleFiresOnNestedMediaDeclarations(t *testing.T) {
	css := ".column {\n  @media (--above-md) {\n    margin: 0;\n    color: inherit;\n    .child { color: inherit; }\n    @keyframes fade { from { color: inherit; } }\n  }\n}\n"
	ds := fixture(t, mergeFiles(ownedPair(t, "board", "board", "board", css), map[string]string{
		"view/view.go": kitViewPrefix + "func v() any { return ui.Card(ui.CardConfig{Class: board.Style.Column()}) }\n",
	}))
	d := assertOne(t, ds, contracts.RuleKitRootStyle, "color: .column")
	if d.Line != 4 || d.Column != 5 {
		t.Fatalf("want 4:5, got %v", d)
	}
}

func TestOwnedAnimationIsWarn(t *testing.T) {
	d := fireAndQuiet(t, contracts.RuleAnimationNoReduced, "board",
		"@keyframes pulse { to { opacity: 0; } }\n.a { animation: pulse 1s; }\n", 2, 6,
		"@keyframes pulse { to { opacity: 0; } }\n.a { animation: pulse 1s; }\n@media (--reduced-motion) { .a { animation: none; } }\n")
	if d.Severity != contracts.SeverityWarn {
		t.Errorf("severity = %s, want warn", d.Severity)
	}
}
func TestOwnedAppSheetSelector(t *testing.T) {
	fireAndQuiet(t, contracts.RuleAppSheetSelector, "app", "h2 { order: 1; }\n", 1, 1, ".title { order: 1; }\n")
}
func TestOwnedTokenCustomProperty(t *testing.T) {
	fireAndQuiet(t, contracts.RuleTokenCustomProperty, "board", ":scope { --color-primary: red; }\n", 1, 10, ":scope { --board-accent: var(--color-primary); }\n")
}
func TestOwnedStatementAtRule(t *testing.T) {
	fireAndQuiet(t, contracts.RuleOwnedStatementAtRule, "board", "@import url(fonts.css);\n.a { order: 1; }\n", 1, 1, ".a { order: 1; }\n")
}
func TestOwnedChecksSkipTestdata(t *testing.T) {
	ds := fixture1(t, "testdata/board.style.css", ".a { order: 1 !important; }\n")
	assertNot(t, ds, contracts.RuleImportant, "testdata")
	assertNot(t, ds, contracts.RuleUpstreamCandidate, "testdata")
}

func TestUpstreamCandidateListsEverySheet(t *testing.T) {
	ds := fixture(t, mergeFiles(
		ownedPair(t, "board", "board", "board", ":scope.fresh { order: 1; }\n.column { order: 1; }\n.column.over-limit { order: 2; }\n.card.priority--urgent { order: 3; }\n"),
		ownedPair(t, "site", "site", "app", ".lede { order: 1; }\n"),
	))
	want := map[string][2]string{"board/board.style.css": {`"board"`, "5 classes"}, "site/app.style.css": {`"app"`, "1 class;"}}
	for _, d := range assertCount(t, ds, contracts.RuleUpstreamCandidate, 2) {
		w, ok := want[d.File]
		if !ok || d.Severity != contracts.SeverityInfo || !strings.Contains(d.Message, w[0]) || !strings.Contains(d.Message, w[1]) {
			t.Errorf("unexpected listing: %+v", d)
		}
	}
	assertNot(t, fixture1(t, "main.go", "package main\n"), contracts.RuleUpstreamCandidate, "no owned sheet")
}

func TestDuplicateStyleNameAcrossDirs(t *testing.T) {
	ds := fixture(t, mergeFiles(ownedPair(t, "board", "board", "card", ".a { order: 1; }\n"), ownedPair(t, "review", "review", "card", ".b { order: 1; }\n")))
	for _, d := range assertCount(t, ds, contracts.RuleDuplicateStyleName, 2) {
		other := "review/card.style.css"
		if d.File == other {
			other = "board/card.style.css"
		}
		if !strings.Contains(d.Message, other) {
			t.Errorf("%s message %q missing %s", d.File, d.Message, other)
		}
	}
	assertNot(t, fixture(t, mergeFiles(ownedPair(t, "board", "board", "board-card", ".a { order: 1; }\n"), ownedPair(t, "review", "review", "review-card", ".b { order: 1; }\n"))), contracts.RuleDuplicateStyleName, "distinct")
}

func TestKitRootStyleFiresOnClassField(t *testing.T) {
	ds := fixture(t, mergeFiles(ownedPair(t, "board", "board", "board", boardCSS), map[string]string{
		"view/view.go": kitViewPrefix + "func v() any { return ui.Card(ui.CardConfig{Class: board.Style.Column()}) }\n",
	}))
	found := assertCount(t, ds, contracts.RuleKitRootStyle, 2)
	if d := found[0]; d.File != "board/board.style.css" || d.Line != 4 || d.Column != 3 || !strings.Contains(d.Message, "ui.Card's Class at view/view.go:8") {
		t.Errorf("first finding = %s:%d:%d %q", d.File, d.Line, d.Column, d.Message)
	}
	if found[1].Line != 6 {
		t.Errorf("second finding line %d, want 6", found[1].Line)
	}
}

func TestKitRootStyleFiresOnWithCall(t *testing.T) {
	ds := fixture(t, mergeFiles(ownedPair(t, "board", "board", "board", boardCSS), map[string]string{
		"view/view.go": kitViewPrefix + "func v() any { return ui.Card(ui.CardConfig{Class: board.Style.ColumnWith(board.ColumnVariants{OverLimit: true})}) }\n",
	}))
	assertCount(t, ds, contracts.RuleKitRootStyle, 2)
}

func TestKitRootStyleFiresOnScopedKitRoot(t *testing.T) {
	cardGo := "package board\nimport \"github.com/DonaldMurillo/gofastr/framework/ui\"\nfunc card() any { return Style.Scope(ui.Card(ui.CardConfig{})) }\n"
	assertNot(t, fixture(t, mergeFiles(ownedPair(t, "board", "board", "board", boardCSS), map[string]string{"board/card.go": cardGo})), contracts.RuleKitRootStyle, "placement only")
	d := assertOne(t, fixture(t, mergeFiles(ownedPair(t, "board", "board", "board", ":scope { display: grid; background: var(--color-surface); }\n"), map[string]string{"board/card.go": cardGo})), contracts.RuleKitRootStyle)
	if d.Line != 1 || d.Column != 25 {
		t.Fatalf("want 1:25, got %v", d)
	}
}

func TestKitRootStyleQuietOffKitRoots(t *testing.T) {
	ds := fixture(t, mergeFiles(ownedPair(t, "board", "board", "board", boardCSS), map[string]string{
		"view/view.go": "package view\nimport (\"example.com/app/board\"; \"github.com/DonaldMurillo/gofastr/core-ui/html\")\nfunc v() any { return board.Style.Scope(html.Div(html.DivConfig{Class: board.Style.Column()})) }\n",
		"view/kit.go":  "package view\nimport \"github.com/DonaldMurillo/gofastr/framework/ui\"\nfunc k() any { return ui.Card(ui.CardConfig{Class: \"plain\"}) }\n",
	}))
	assertNot(t, ds, contracts.RuleKitRootStyle, "off kit roots")
}

func TestOwnedHandleLeakFromScreen(t *testing.T) {
	d := assertOne(t, fixture(t, mergeFiles(screenPair(t, `var S = uiapp.NewScreen("/board", nil).WithStyle(Style)`), map[string]string{"widgets/lane.go": widgetsUse})), contracts.RuleOwnedHandleLeak, "Screen.WithStyle in board")
	if d.File != "widgets/lane.go" || d.Line != 6 || d.Column != 9 {
		t.Errorf("finding = %s:%d:%d %q", d.File, d.Line, d.Column, d.Message)
	}
}
func TestOwnedHandleLeakFromLayout(t *testing.T) {
	assertOne(t, fixture(t, mergeFiles(screenPair(t, `var L = uiapp.LayoutSpec{Name: "board", Style: Style}`), map[string]string{"widgets/lane.go": widgetsUse})), contracts.RuleOwnedHandleLeak)
}
func TestOwnedHandleLeakQuietForComponent(t *testing.T) {
	assertNot(t, fixture(t, mergeFiles(screenPair(t, `var _ = uiapp.LayoutSpec{Name: "board"}`), map[string]string{"widgets/lane.go": widgetsUse})), contracts.RuleOwnedHandleLeak, "component style")
}
func TestOwnedHandleLeakQuietInHomePkg(t *testing.T) {
	d := assertOne(t, fixture(t, mergeFiles(screenPair(t, `var _ = uiapp.NewScreen`), map[string]string{
		"main.go":         "package main\nimport (uiapp \"github.com/DonaldMurillo/gofastr/core-ui/app\"; \"example.com/app/board\")\nvar S = uiapp.NewScreen(\"/board\", nil).WithStyle(board.Style)\n",
		"widgets/lane.go": widgetsUse,
	})), contracts.RuleOwnedHandleLeak)
	if d.File != "widgets/lane.go" {
		t.Fatalf("want widgets/lane.go, got %v", d)
	}
}

// --- owned style programs ---

func TestDuplicateStyleQuietAcrossPrograms(t *testing.T) {
	ds := fixture(t, twoProgramsFixture(t))
	assertCount(t, ds, contracts.RuleUpstreamCandidate, 2)
	assertNot(t, ds, contracts.RuleDuplicateStyleName, "separate binaries")
	assertNot(t, ds, contracts.RuleRepeatedLiteral, "separate binaries")
}

func TestDuplicateStyleNameWithinProgram(t *testing.T) {
	ds := fixture(t, mergeFiles(
		map[string]string{"cmd/app/main.go": mainImporting("example.com/app/one", "example.com/app/two")},
		ownedPair(t, "one", "one", "card", ".a { order: 1; }\n"),
		ownedPair(t, "two", "two", "card", ".b { order: 1; }\n"),
	))
	for _, d := range assertCount(t, ds, contracts.RuleDuplicateStyleName, 2) {
		other := "two/card.style.css"
		if d.File == other {
			other = "one/card.style.css"
		}
		if !strings.Contains(d.Message, other) {
			t.Errorf("%s message %q missing %s", d.File, d.Message, other)
		}
	}
}

func TestDuplicateStyleLineOneMarkerCovers(t *testing.T) {
	ds := fixture(t, mergeFiles(
		map[string]string{"cmd/app/main.go": mainImporting("example.com/app/one", "example.com/app/two")},
		ownedPair(t, "one", "one", "card", "/* gofastr:allow(GOFASTR1816) one template stamped per tenant program, see #77 */\n.a { order: 1; }\n"),
		ownedPair(t, "two", "two", "card", ".b { order: 1; }\n"),
	))
	for _, d := range ds {
		if d.File == "one/card.style.css" && (d.RuleID == contracts.RuleDuplicateStyleName || d.RuleID == contracts.RuleSuppressionStale) {
			t.Errorf("line-1 marker failed: %v", d)
		}
	}
	assertCount(t, ds, contracts.RuleDuplicateStyleName, 1)
}

func TestRepeatedLiteralWithinProgram(t *testing.T) {
	ds := fixture(t, mergeFiles(
		map[string]string{"cmd/app/main.go": mainImporting("example.com/app/one", "example.com/app/two")},
		ownedPair(t, "one", "one", "card", ".x { color: #ab34cd; }\n"),
		ownedPair(t, "two", "two", "lane", ".y { color: #ab34cd; }\n"),
	))
	assertCount(t, ds, contracts.RuleRepeatedLiteral, 2)
}

func TestUnreachedSheetsGroupTogether(t *testing.T) {
	ds := fixture(t, mergeFiles(
		map[string]string{"cmd/app/main.go": mainImporting("example.com/app/live")},
		ownedPair(t, "live", "live", "shell", ".s { order: 1; }\n"),
		ownedPair(t, "a", "a", "card", ".a { order: 1; }\n"),
		ownedPair(t, "b", "b", "card", ".b { order: 1; }\n"),
	))
	for _, d := range assertCount(t, ds, contracts.RuleDuplicateStyleName, 2) {
		if !strings.HasPrefix(d.File, "a/") && !strings.HasPrefix(d.File, "b/") {
			t.Errorf("reported reached sheet %s", d.File)
		}
	}
}

func TestDuplicateStyleMergedAcrossPrograms(t *testing.T) {
	ds := fixture(t, mergeFiles(
		map[string]string{
			"cmd/alpha/main.go": mainImporting("example.com/app/shared", "example.com/app/one"),
			"cmd/beta/main.go":  mainImporting("example.com/app/shared", "example.com/app/two"),
		},
		ownedPair(t, "shared", "shared", "card", ".s { color: #ab34cd; }\n"),
		ownedPair(t, "one", "one", "card", ".o { color: #111111; }\n"),
		ownedPair(t, "two", "two", "card", ".t { color: #222222; }\n"),
	))
	wantIn := map[string][]string{"shared/card.style.css": {"one/card.style.css", "two/card.style.css"}, "one/card.style.css": {"shared/card.style.css"}, "two/card.style.css": {"shared/card.style.css"}}
	wantOut := map[string]string{"one/card.style.css": "two/card.style.css", "two/card.style.css": "one/card.style.css"}
	for _, d := range assertCount(t, ds, contracts.RuleDuplicateStyleName, 3) {
		for _, sub := range wantIn[d.File] {
			if !strings.Contains(d.Message, sub) {
				t.Errorf("%s message %q missing %s", d.File, d.Message, sub)
			}
		}
		if bad := wantOut[d.File]; bad != "" && strings.Contains(d.Message, bad) {
			t.Errorf("%s message %q unexpectedly names %s", d.File, d.Message, bad)
		}
	}
}

func TestRepeatedLiteralMergedAcrossPrograms(t *testing.T) {
	ds := fixture(t, mergeFiles(
		map[string]string{
			"cmd/alpha/main.go": mainImporting("example.com/app/shared", "example.com/app/one"),
			"cmd/beta/main.go":  mainImporting("example.com/app/shared", "example.com/app/two"),
		},
		ownedPair(t, "shared", "shared", "brand", ".s { color: #ab34cd; }\n"),
		ownedPair(t, "one", "one", "card", ".o { color: #ab34cd; }\n"),
		ownedPair(t, "two", "two", "lane", ".t { color: #ab34cd; }\n"),
	))
	for _, d := range assertCount(t, ds, contracts.RuleRepeatedLiteral, 3) {
		if d.File == "shared/brand.style.css" && (!strings.Contains(d.Message, "one/card.style.css") || !strings.Contains(d.Message, "two/lane.style.css")) {
			t.Errorf("shared message missing partner: %q", d.Message)
		}
	}
}

func TestOwnedStyleProgramsDeterministic(t *testing.T) {
	files := twoProgramsFixture(t)
	if a, b := renderDiagnostics(fixture(t, files)), renderDiagnostics(fixture(t, files)); !slices.Equal(a, b) {
		t.Fatalf("runs disagree:\n%v\n%v", a, b)
	}
}

func TestSharedSheetNeedsEachProgramsTokens(t *testing.T) {
	ds := fixture(t, mergeFiles(
		map[string]string{
			"cmd/alpha/main.go":      mainImporting("example.com/app/shared", "example.com/app/themea"),
			"cmd/beta/main.go":       mainImporting("example.com/app/shared"),
			"themea/themea.go":       "package themea\n",
			"themea/acme.tokens.css": "@property --size-hero-gap { syntax: \"<length>\"; inherits: true; initial-value: clamp(2rem, 6vw, 5rem); }\n",
		},
		ownedPair(t, "shared", "shared", "hero", ".hero { padding-block: var(--size-hero-gap); }\n"),
	))
	if d := assertOne(t, ds, contracts.RuleUnknownThemeToken); d.File != "shared/hero.style.css" {
		t.Errorf("reported %s", d.File)
	}
}

func TestNestedModuleImportsResolve(t *testing.T) {
	ds := fixture(t, mergeFiles(
		map[string]string{"go.mod": testGoMod, "other/go.mod": "module example.com/other\n\ngo 1.26\n", "cmd/app/main.go": mainImporting("example.com/app/good", "example.com/other/x")},
		ownedPair(t, "good", "good", "card", ".a { order: 1; }\n"),
		ownedPair(t, "other/x", "x", "card", ".b { order: 1; }\n"),
	))
	assertCount(t, ds, contracts.RuleDuplicateStyleName, 2)
}

func TestGroupingFindsModuleAboveRoot(t *testing.T) {
	ds := fixtureRoot(t, "sub", mergeFiles(
		map[string]string{"go.mod": testGoMod, "sub/cmd/alpha/main.go": mainImporting("example.com/app/sub/alpha/siteheader"), "sub/cmd/beta/main.go": mainImporting("example.com/app/sub/beta/siteheader")},
		ownedPair(t, "sub/alpha/siteheader", "siteheader", "siteheader", ".brand { color: #ab34cd; }\n"),
		ownedPair(t, "sub/beta/siteheader", "siteheader", "siteheader", ".brand { color: #ab34cd; }\n"),
	))
	assertNot(t, ds, contracts.RuleDuplicateStyleName, "two binaries")
}

func TestBuildIgnoreMainIsNoProgram(t *testing.T) {
	ds := fixture(t, mergeFiles(
		map[string]string{"one/main.go": "//go:build ignore\n\npackage main\nfunc main() {}\n", "two/main.go": "//go:build ignore\n\npackage main\nfunc main() {}\n"},
		ownedPair(t, "one", "one", "card", ".a { order: 1; }\n"),
		ownedPair(t, "two", "two", "card", ".b { order: 1; }\n"),
	))
	assertCount(t, ds, contracts.RuleDuplicateStyleName, 2)
}

func TestPlatformSplitDuplicateIsQuiet(t *testing.T) {
	ds := sweepTwoCards(t, map[string]string{
		"cmd/app/main.go":          "package main\nfunc main() {}\n",
		"cmd/app/styles_darwin.go": "package main\nimport \"example.com/app/one\"\nvar _ = one.One\n",
		"cmd/app/alt.go":           "//go:build linux\n\npackage main\nimport \"example.com/app/two\"\nvar _ = two.Two\n",
	})
	assertNot(t, ds, contracts.RuleDuplicateStyleName, "platform split")
}

// --- GOFASTR1806: unknown-theme-token ---

func TestUnknownThemeTokenIsReported(t *testing.T) {
	d := assertOne(t, fixture1(t, "app.css", ".card { border-radius: var(--radius-lg); }\n"), contracts.RuleUnknownThemeToken, "radius-lg", "radii-lg")
	if d.File != "app.css" || d.Line != 1 {
		t.Errorf("got %s:%d", d.File, d.Line)
	}
}
func TestKnownThemeTokenIsClean(t *testing.T) {
	assertNot(t, fixture1(t, "app.css", ".card { border-radius: var(--radii-lg); color: var(--color-text); }\n"), contracts.RuleUnknownThemeToken, "known")
}
func TestVarWithFallbackIsClean(t *testing.T) {
	assertNot(t, fixture1(t, "app.css", ".card { border-radius: var(--radius-lg, 8px); }\n"), contracts.RuleUnknownThemeToken, "fallback")
}
func TestRuntimeOwnedPrefixReferenceIsClean(t *testing.T) {
	assertNot(t, fixture1(t, "app.css", ".panel { translate: var(--hui-panel-shift); }\n.drawer { translate: var(--cui-drawer-shift); }\n"), contracts.RuleUnknownThemeToken, "runtime prefixes")
}
func TestLocallyDeclaredPropertyIsClean(t *testing.T) {
	assertNot(t, fixture1(t, "app.css", ":root { --brand: #fff; }\n.header { color: var(--brand); }\n"), contracts.RuleUnknownThemeToken, "local")
}
func TestPropertyDeclaredInAnotherFileIsClean(t *testing.T) {
	assertNot(t, fixture(t, map[string]string{"base.css": ":root { --brand: #fff; }\n", "app.css": ".header { color: var(--brand); }\n"}), contracts.RuleUnknownThemeToken, "cross-file")
}
func TestUiKnobReferenceIsClean(t *testing.T) {
	assertNot(t, fixture1(t, "app.css", ".shell { max-width: var(--ui-container-pad-start); }\n"), contracts.RuleUnknownThemeToken, "ui knob")
}
func TestNestedFallbackIsClean(t *testing.T) {
	assertNot(t, fixture1(t, "app.css", ".card { border-radius: var(--nope, var(--radii-lg)); }\n"), contracts.RuleUnknownThemeToken, "nested fallback")
}
func TestTokenInCSSCommentIsClean(t *testing.T) {
	assertNot(t, fixture1(t, "app.css", "/* do not use var(--radius-lg), it is a typo */\n.card { margin: 0 }\n"), contracts.RuleUnknownThemeToken, "comment")
}
func TestTokenInCSSStringIsClean(t *testing.T) {
	assertNot(t, fixture1(t, "app.css", ".x::after { content: \"var(--not-a-token)\"; }\n"), contracts.RuleUnknownThemeToken, "string")
}
func TestTokenAfterStringWithOpenComment(t *testing.T) {
	d := assertOne(t, fixture1(t, "app.css", ".x::after { content: \"/*\"; }\n.y { color: var(--radius-lg); }\n"), contracts.RuleUnknownThemeToken)
	if d.File != "app.css" || d.Line != 2 {
		t.Errorf("got %s:%d", d.File, d.Line)
	}
}
func TestDeclarationAfterStringStillCounts(t *testing.T) {
	assertNot(t, fixture1(t, "app.css", ".x::after { content: \"/*\"; }\n:root { --brand: #fff; }\n.a { color: var(--brand); }\n"), contracts.RuleUnknownThemeToken, "decl after string")
}
func TestEscapedQuoteDoesNotEndString(t *testing.T) {
	assertNot(t, fixture1(t, "app.css", ".x::after { content: \"a\\\"var(--nope)b\"; }\n"), contracts.RuleUnknownThemeToken, "escaped quote")
}
func TestSingleQuotedStringIsClean(t *testing.T) {
	assertNot(t, fixture1(t, "app.css", ".x::after { content: 'var(--not-a-token)'; }\n"), contracts.RuleUnknownThemeToken, "single quote")
}
func TestReferenceAfterClosedStringReports(t *testing.T) {
	if d := assertOne(t, fixture1(t, "app.css", ".x { content: \"hi\"; color: var(--radius-lg); }\n"), contracts.RuleUnknownThemeToken); d.Line != 1 {
		t.Errorf("got line %d", d.Line)
	}
}
func TestCSSAllowDirectiveSuppresses(t *testing.T) {
	assertNot(t, fixture1(t, "static/app.css", "/* gofastr:allow(GOFASTR1806) set inline */\n.a { color: var(--brand-x); }\n"), contracts.RuleUnknownThemeToken, "allow")
}
func TestCSSAllowFileDirective(t *testing.T) {
	assertNot(t, fixture1(t, "static/app.css", "/* gofastr:allow-file(GOFASTR1806) vendored */\n.a { color: var(--brand-x); }\n.b { gap: var(--brand-y); }\n"), contracts.RuleUnknownThemeToken, "allow-file")
}
func TestCSSWithoutDirectiveStillReports(t *testing.T) {
	assertHas(t, fixture1(t, "static/app.css", ".a { color: var(--brand-x); }\n"), contracts.RuleUnknownThemeToken)
}
func TestSupportsConditionDoesNotDeclare(t *testing.T) {
	if d := assertOne(t, fixture1(t, "app.css", "@supports (--radius-lg: 0) {\n  .a { border-radius: var(--radius-lg); }\n}\n"), contracts.RuleUnknownThemeToken); d.Line != 2 {
		t.Errorf("got line %d", d.Line)
	}
}
func TestDeclarationInsideAtRuleCounts(t *testing.T) {
	assertNot(t, fixture1(t, "app.css", "@media screen { @supports (display: grid) { :root { --brand: #fff; } } }\n.b { color: var(--brand); }\n"), contracts.RuleUnknownThemeToken, "nested decl")
}
func TestAtPropertyRegistrationCounts(t *testing.T) {
	assertNot(t, fixture1(t, "app.css", "@property --brand { syntax: \"<color>\"; inherits: false; initial-value: #fff; }\n.b { color: var(--brand); }\n"), contracts.RuleUnknownThemeToken, "@property")
}
func TestUppercaseVarIsReported(t *testing.T) {
	assertCount(t, fixture1(t, "app.css", ".a { border-radius: VAR(--radius-lg); }\n.b { color: Var(--nope-at-all); }\n"), contracts.RuleUnknownThemeToken, 2)
}
func TestUppercaseAtPropertyCounts(t *testing.T) {
	assertNot(t, fixture1(t, "app.css", "@PROPERTY --brand { syntax: \"<color>\"; }\n.b { color: var(--brand); }\n"), contracts.RuleUnknownThemeToken, "@PROPERTY")
}
func TestCustomPropertyNameStaysCaseSensitive(t *testing.T) {
	assertOne(t, fixture1(t, "app.css", ":root { --Mixed: #fff; }\n.b { color: var(--mixed); }\n"), contracts.RuleUnknownThemeToken, "mixed")
}

// --- GOFASTR1824: physical-side ---

func TestPhysicalSidesAreReported(t *testing.T) {
	assertDesignRuleTable(t, contracts.RulePhysicalSide, [][2]string{
		{".a { border-right: var(--stroke-thin, 1px) solid var(--color-border); }", "border-inline-end"},
		{".a { padding-left: var(--spacing-lg, 16px); }", "padding-inline-start"},
		{".a { margin-right: auto; }", "margin-inline-end"},
		{".a { border-left-color: red; }", "border-inline-start-color"},
		{".a { left: var(--spacing-sm, 4px); }", "inset-inline-start"},
		{".a { right: 0; }", "inset-inline-end"},
		{".a { text-align: left; }", "text-align: start"},
		{".a { float: right; }", "float: inline-end"},
		{".a { border-top-left-radius: var(--radii-md, 8px); }", "border-start-start-radius"},
		{".a { background-position: right 12px center; }", ":dir(rtl)"},
		{".a { padding: var(--spacing-xs, 2px) var(--spacing-xs, 2px) var(--spacing-xs, 2px) var(--spacing-md, 8px); }", "padding-inline"},
		{".a { margin: 0 calc(var(--spacing-md, 8px) * -1) 0 0; }", "margin-inline"},
		{".a { border-radius: var(--radii-md, 8px) 0 0 var(--radii-md, 8px); }", "border-start-start"},
	})
}

func TestPhysicalSideAfterDirBlockOnSameLine(t *testing.T) {
	assertOne(t, fixture1(t, "framework/ui/x.go", "package ui\nvar css = `:dir(rtl) .chev { BORDER-LEFT: 1px solid red } .menü { BORDER-RIGHT: 1px solid var(--color-border); }`\n"), contracts.RulePhysicalSide, "border-inline-end")
}

func TestSameLineBackgroundMirrorIsQuiet(t *testing.T) {
	b, err := os.ReadFile("testdata/review/physicalside.go")
	if err != nil {
		t.Fatal(err)
	}
	assertNot(t, fixture1(t, "framework/ui/x.go", string(b)), contracts.RulePhysicalSide, "mirrored")
}

func TestLTRBackgroundOverrideDoesNotMirrorRTL(t *testing.T) {
	b, err := os.ReadFile("testdata/review/physicalside-ltr.go")
	if err != nil {
		t.Fatal(err)
	}
	if d := assertOne(t, fixture1(t, "framework/ui/x.go", string(b)), contracts.RulePhysicalSide); d.Line != 3 {
		t.Fatalf("want line 3, got %+v", d)
	}
}

func TestPhysicalSideInSetPairIsReported(t *testing.T) {
	assertCount(t, fixture1(t, "core-ui/widget/page.go", "package widget\nfunc f(ss *Sheet) { ss.Rule(\".a\").Set(\"LEFT\", \"{spacing.lg}\", \"TEXT-ALIGN\", \"right\").End() }\n"), contracts.RulePhysicalSide, 2)
}

func TestPhysicalSideBuilderDirOverride(t *testing.T) {
	for _, tc := range []struct {
		body string
		want int
	}{
		{"ss.Rule(\".a:dir(rtl)\").Set(\"margin-left\", \"4px\").End()", 0},
		{"ss.Rule(\".a\").Pseudo(\":dir(rtl)\", \"left\", \"8px\").End()", 0},
		{"ss.Rule(\".a:dir(rtl)\")\nss.Set(\"margin-left\", \"4px\")", 0},
		{"ss.Rule(\".a:dir(rtl)\").End()\nss.Rule(\".b\")\nss.Set(\"margin-left\", \"4px\")", 1},
		{"ss.Rule(\".a\")\nif rtlOnly { ss.Rule(\".a:dir(rtl)\") }\nss.Set(\"margin-left\", \"4px\")", 1},
		{"ss.Rule(\".a:dir(rtl)\")\nif rtlOnly { ss.Rule(\".b\") }\nss.Set(\"margin-left\", \"4px\")", 1},
		{"ss.Rule(\".a:dir(rtl)\")\nif rtlOnly { ss.Set(\"margin-left\", \"4px\") }", 1},
		{"if rtlOnly { ss.Rule(\".a:dir(rtl)\"); ss.Set(\"margin-left\", \"4px\") }", 0},
		{"ss.Rule(\".a:dir(rtl), .b\").Set(\"margin-left\", \"4px\").End()", 1},
		{"ss.Rule(\".a, .b:dir(rtl)\")\nss.Set(\"margin-left\", \"4px\")", 1},
		{"ss.Rule(\".a:dir(rtl):is(.x, .y), .b:dir(ltr)\").Set(\"margin-left\", \"4px\").End()", 0},
		{"ss.Rule(\".a:is(:dir(rtl), .b)\").Set(\"margin-left\", \"4px\").End()", 1},
		{"ss.Rule(\".a:dir(rtl)\").Child(\".b, .c\", \"left\", \"8px\").End()", 1},
		{"ss.Rule(\".a:dir(rtl)\").Child(\".b, .c:dir(ltr)\", \"left\", \"8px\").End()", 0},
		{"ss.Rule(\".a\").Pseudo(\":hover\", \"left\", \"8px\").End()", 1},
	} {
		assertCount(t, fixture1(t, "core-ui/widget/page.go", "package widget\nfunc f(ss *Sheet, rtlOnly bool) {\n"+tc.body+"\n}\n"), contracts.RulePhysicalSide, tc.want)
	}
}

func TestPhysicalSideCSSDirOverride(t *testing.T) {
	for _, tc := range []struct {
		name, css string
		want      int
	}{
		{"mixed list", ".a:dir(rtl), .b { margin-left: 4px; }", 1},
		{"multiline mixed list", ".a,\n.b:dir(rtl)\n{ margin-left: 4px; }", 1},
		{"all directional", ".a:dir(rtl):is(.x, .y),\n.b:dir(ltr) { margin-left: 4px; }", 0},
		{"nested dir is insufficient", ".a:is(:dir(rtl), .b) { margin-left: 4px; }", 1},
		{"mixed list is no RTL mirror", ".a { background-position: right 12px center; }\n.a:dir(rtl), .b { background-position: left 12px center; }", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, in := range [][2]string{
				{"framework/ui/x.style.css", tc.css},
				{"framework/ui/raw.go", "package ui\nvar other = `unclosed(`\nvar css = `" + tc.css + "`"},
				{"framework/ui/quoted.go", "package ui\nvar css = " + strings.Join(quoteCSSLines(tc.css), " +\n")},
			} {
				assertCount(t, fixture1(t, in[0], in[1]), contracts.RulePhysicalSide, tc.want)
			}
		})
	}
}

func TestPhysicalSideIgnoresGoCompositeFields(t *testing.T) {
	assertNot(t, fixture1(t, "battery/desktop/windows/shell_windows.go", "package windows\nfunc resize(w, h int) { _ = struct{ Left, Top, Right, Bottom int32 }{Right: int32(w), Bottom: int32(h)} }\n"), contracts.RulePhysicalSide, "Go struct")
}
func TestPhysicalSideIgnoresGoStringPairsOutsideBuilders(t *testing.T) {
	assertNot(t, fixture1(t, "framework/ui/x.go", "package ui\nimport \"net/url\"\nvar c = []string{\"right\", \"12px\"}\nfunc u(q url.Values) { q.Set(\"left\", \"12px\") }\n"), contracts.RulePhysicalSide, "non-style")
}
func TestPhysicalSideInSeparateBuilderCall(t *testing.T) {
	src := "package widget\n\nfunc f(ss *Sheet) {\n\tss.Rule(\".a\")\n\tss.Set(\n\t\t\"right\",\n\t\t\"12px\",\n\t)\n}\n"
	if d := assertOne(t, fixture1(t, "core-ui/widget/page.go", src), contracts.RulePhysicalSide); d.Line != 6 {
		t.Fatalf("want line 6, got %v", d)
	}
}
func TestPhysicalSideInDesignSystemStylesheet(t *testing.T) {
	if d := assertOne(t, fixture1(t, "framework/ui/panel.style.css", "/* .a { left: 0; } */\n.a { right: 0; }\n.a:dir(rtl) { left: 0; }\n"), contracts.RulePhysicalSide); d.Line != 2 {
		t.Fatalf("want line 2, got %v", d)
	}
}
func TestPhysicalSideQuietCases(t *testing.T) {
	for _, src := range []string{
		"var css = `.a { padding-inline-start: var(--spacing-lg, 16px); inset-inline-end: 0; text-align: start; }`",
		"var css = `.a { left: 50%; transform: translateX(-50%); }`",
		"var css = `.a { left: auto; inset-inline-start: calc(100% + 4px); }`",
		"var css = `.a { padding: var(--spacing-sm, 4px) var(--spacing-md, 8px); margin: 0 auto 0 auto; inset: 0 0 auto 0; }`",
		"var css = `.a:dir(rtl) { background-position: left 12px center; }`",
		"var css = `.a:dir(rtl) { margin-left: var(--spacing-sm, 4px); }`",
		"var css = `.a { background-position: right 12px center; }\n.a:dir(rtl) { background-position: left 12px center; }`",
		"func f(h *int) { left := *h; _ = left }",
		"var words = []string{\"join\", \"left\", \"right\", \"inner\"}",
		"var css = `.a { text-align: center; float: none; }`",
	} {
		assertNot(t, fixture1(t, "framework/ui/x.go", "package ui\n"+src+"\n"), contracts.RulePhysicalSide, src)
	}
	assertNot(t, fixture1(t, "framework/dev/overlay.go", "package dev\nvar css = `.a { margin-left: auto; }`\n"), contracts.RulePhysicalSide, "dev")
	assertNot(t, fixture1(t, "internal/app/page.go", "package app\nvar css = `.a { margin-left: auto; }`\n"), contracts.RulePhysicalSide, "app")
}
func TestPhysicalSideAllowMarker(t *testing.T) {
	assertNot(t, fixture1(t, "framework/ui/x.go", "package ui\nvar css = `.a {\n` +\n\t//gofastr:allow(GOFASTR1824) measured from left edge\n\t`  left: var(--x, 0px);\n}`\n"), contracts.RulePhysicalSide, "allowed")
}
func TestPhysicalSideDirBlockAcrossLines(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want int
	}{
		{"var css = `.a:dir(rtl) {\n  margin-left: var(--spacing-sm, 4px);\n}`", 0},
		{"var css = `.a:dir(rtl) {\n  margin-left: 0;\n}\n.b {\n  margin-left: var(--spacing-sm, 4px);\n}`", 1},
		{"var css = `.a { background-position: right 12px center; }\n.a:dir(rtl) {\n  BACKGROUND-POSITION: left 12px center;\n}`", 0},
		{"var css = `.a { background-position: right 12px center; }`\n// a :dir(rtl) rule could flip background-position here\n", 1},
	} {
		assertCount(t, fixture1(t, "framework/ui/x.go", "package ui\n"+tc.src+"\n"), contracts.RulePhysicalSide, tc.want)
	}
}

// --- GOFASTR1807: hardcoded-token-value ---

func TestHardcodedTokenValueInCSSStringIsReported(t *testing.T) {
	d := assertOne(t, fixture1(t, "core-ui/style/page.go", "package style\n\nvar css = `.eyebrow { font-size: 0.75rem; }`\n"), contracts.RuleHardcodedTokenValue, "text-xs", "var(--text-xs)")
	if d.File != "core-ui/style/page.go" || d.Line != 3 {
		t.Errorf("got %s:%d", d.File, d.Line)
	}
}
func TestHardcodedTokenValueInSetPairIsReported(t *testing.T) {
	hs := assertCount(t, fixture1(t, "core-ui/widget/page.go", "package widget\n\nfunc f(ss *Sheet) {\n\tss.Rule(\".card\").Set(\"gap\", \"8px\").End()\n\tss.Rule(\".card\").Set(\"padding-top\", \"16px\").End()\n}\n"), contracts.RuleHardcodedTokenValue, 2)
	if !strings.Contains(hs[0].Message, "spacing-md") || !strings.Contains(hs[1].Message, "spacing-lg") || hs[0].Line != 4 || hs[1].Line != 5 {
		t.Errorf("unexpected: %v", hs)
	}
}
func TestPairFiresOncePerValueNotPerLine(t *testing.T) {
	assertOne(t, fixture1(t, "core-ui/widget/page.go", "package widget\nfunc f(ss *Sheet) { ss.Rule(\".h2\").Set(\"font-size\", \"1.5rem\", \"font-weight\", \"650\").End() }\n"), contracts.RuleHardcodedTokenValue, "text-2xl")
}
func TestTokenDeclarationItselfIsClean(t *testing.T) {
	assertNot(t, fixture1(t, "core-ui/style/root.go", "package style\nvar root = `:root { --text-xs: 0.75rem; --spacing-md: 8px; }`\n"), contracts.RuleHardcodedTokenValue, "decl")
}
func TestVarReferenceIsClean(t *testing.T) {
	assertNot(t, fixture1(t, "core-ui/style/sheet.go", "package style\nvar css = `.code .pn { color: var(--color-code-text); } .card { gap: var(--spacing-md, 8px); }`\n"), contracts.RuleHardcodedTokenValue, "var ref")
	assertNot(t, fixture1(t, "core-ui/widget/sheet.go", "package widget\nfunc f(ss *Sheet) { ss.Rule(\".card\").Set(\"gap\", \"var(--spacing-md, 8px)\").End() }\n"), contracts.RuleHardcodedTokenValue, "builder var")
}
func TestBareKeywordValueIsClean(t *testing.T) {
	assertNot(t, fixture1(t, "core-ui/style/none.go", "package style\nvar css = `.list { box-shadow: none; }`\n"), contracts.RuleHardcodedTokenValue, "keyword")
}
func TestOffScaleValueIsClean(t *testing.T) {
	assertNot(t, fixture1(t, "core-ui/style/off.go", "package style\nvar css = `.x { font-size: 0.72rem; } .pill { border-radius: 999px; } .y { gap: 6px; }`\n"), contracts.RuleHardcodedTokenValue, "off-scale")
}
func TestShorthandWithValueComponentIsClean(t *testing.T) {
	assertNot(t, fixture1(t, "core-ui/style/shorthand.go", "package style\nvar css = `.field { padding: 8px 12px; margin: 0 auto; }`\n"), contracts.RuleHardcodedTokenValue, "shorthand")
}
func TestBuilderTokenRefIsClean(t *testing.T) {
	assertNot(t, fixture1(t, "core-ui/widget/ref.go", "package widget\nfunc f(ss *Sheet) { ss.Rule(\".card\").Set(\"font-size\", \"{text.xs}\", \"gap\", \"{spacing.md}\").End() }\n"), contracts.RuleHardcodedTokenValue, "builder ref")
}
func TestAppSurfaceIsClean(t *testing.T) {
	ds := fixture1(t, "main.go", "package main\nvar css = `.card { font-size: 0.75rem; }`\n")
	assertNot(t, ds, contracts.RuleHardcodedTokenValue, "app surface")
	assertHas(t, ds, contracts.RuleBespokeCSS)
}
func TestMediaQueryBreakpointIsClean(t *testing.T) {
	assertNot(t, fixture1(t, "core-ui/style/media.go", "package style\nvar q = ss.Media(\"(min-width: 768px)\", nil)\n"), contracts.RuleHardcodedTokenValue, "media query")
}
func TestZIndexTokenValueIsReported(t *testing.T) {
	assertOne(t, fixture1(t, "core-ui/style/overlay.go", "package style\nvar css = `.overlay { z-index: 300; }`\n"), contracts.RuleHardcodedTokenValue, "z-modal")
}
func TestHexValueComparesCaseInsensitively(t *testing.T) {
	assertOne(t, fixture1(t, "core-ui/style/hex.go", "package style\nvar css = `.chip { background: #ffffff; }`\n"), contracts.RuleHardcodedTokenValue, "color-surface")
}
func TestImportantSuffixStillCompares(t *testing.T) {
	assertOne(t, fixture1(t, "core-ui/style/imp.go", "package style\nvar css = `.alert { color: #B91C1C !important; }`\n"), contracts.RuleHardcodedTokenValue, "color-danger")
}
func TestHardcodedTokenValueAllowDirectiveSuppresses(t *testing.T) {
	assertNot(t, fixture1(t, "core-ui/style/knob.go", "package style\n//gofastr:allow(GOFASTR1807) theme-invariant\nvar css = `.knob { font-size: 0.75rem; }`\n"), contracts.RuleHardcodedTokenValue, "allowed")
	assertOne(t, fixture1(t, "core-ui/style/knob2.go", "package style\nvar css = `.knob { font-size: 0.75rem; }`\n"), contracts.RuleHardcodedTokenValue)
}

// --- GOFASTR1823: bare-theme-literal ---

func TestBareThemeLiteralsAreReported(t *testing.T) {
	assertDesignRuleTable(t, contracts.RuleBareThemeLiteral, [][2]string{
		{".a { border: 1px solid var(--color-border); }", "--stroke-thin"},
		{".a { BORDER: 1px solid var(--color-border); }", "--stroke-thin"},
		{".a { border-block-end: 2px dashed red; }", "--stroke-"},
		{".a { border-inline-start-width: 3px; }", "--stroke-"},
		{".a { outline: 2px solid var(--color-text-subtle); }", "--stroke-focus"},
		{".a { outline-offset: -2px; }", "--stroke-focus-offset"},
		{".a { box-shadow: inset 0 0 0 1px var(--color-border); }", "--stroke-"},
		{".a { border-radius: 999px; }", "--radii-full"},
		{".a { border-top-left-radius: 2px; }", "--radii-sm"},
		{".a { transition: color 150ms ease, background .2s; }", "--duration-"},
		{".a { animation: spin 120ms ease-out; }", "--duration-"},
		{".a { z-index: 9999; }", "--z-"},
		{".a { border-width: calc(1px + 1px); }", "--stroke-"},
		{".a { transition: color var(--duration-fast, 150ms) ease; }", "--easing-"},
		{".a { transition-timing-function: ease-in-out; }", "--easing-"},
		{".a { animation: pop var(--duration-fast, 150ms) cubic-bezier(0.2, 0, 0, 1); }", "--easing-"},
		{".a { transition-delay: 80ms; }", "--duration-"},
	})
}

func TestBareThemeLiteralInSetPairIsReported(t *testing.T) {
	assertOne(t, fixture1(t, "core-ui/widget/page.go", "package widget\nfunc f(ss *Sheet) { ss.Rule(\".card\").Set(\"BORDER\", \"1px solid {colors.border}\").End() }\n"), contracts.RuleBareThemeLiteral)
}

func TestBareThemeLiteralQuietCases(t *testing.T) {
	for _, css := range []string{
		".a { border: var(--stroke-thin, 1px) solid var(--color-border); }",
		".a { outline-offset: calc(-1 * var(--stroke-focus-offset, 2px)); }",
		".a { border: 0; outline: 0; border-width: 0; }",
		".a { border-radius: var(--radii-full, 9999px); }",
		".a { border-radius: 50%; }",
		".a { border-radius: var(--radii-md, 8px) var(--radii-md, 8px) 0 0; }",
		".a { border-radius: calc(var(--radii-sm, 6px) / 3); }",
		".a { border-radius: calc(var(--radii-md, 8px) - 2px); }",
		".a { transition: color var(--duration-fast, 150ms) var(--easing-ease-out, ease); }",
		".a { animation: spin 1s linear infinite; }",
		".a { animation: blink 1s steps(2, start) infinite; }",
		".a { animation: ease-pulse 1s linear infinite; }",
		".a { animation-delay: 120ms; }",
		".a { transition-delay: 0s; transition-delay: 600ms; }",
		".a { z-index: 2; }",
		".a { z-index: var(--z-modal, 300); }",
		".a { inline-size: 1px; block-size: 1px; margin: -1px; }",
		".a { box-shadow: 0 1px 0 var(--color-border); }",
		".a { box-shadow: var(--shadow-md); }",
		".a { padding: var(--spacing-md, 8px) calc(var(--spacing-sm, 4px) * 1.5); }",
		".a { gap: 0; padding: 1px; margin-block: 0 1px; }",
		".a { width: 100%; max-width: 60ch; height: 100vh; inline-size: 2em; }",
		".a { width: var(--ui-checkbox-box-size, 18px); }",
		".a { top: calc(100% + var(--spacing-xs, 2px)); }",
		".a { font-size: 1.25em; font-size: var(--text-sm, 0.875rem); }",
		".a { line-height: 1; line-height: 0; line-height: var(--leading-snug, 1.4); }",
		".a { letter-spacing: 0; letter-spacing: var(--tracking-wide, 0.04em); }",
		".a { opacity: 0; opacity: 1; opacity: var(--opacity-muted, 0.6); }",
		".a { font-weight: var(--font-weight-semibold, 600); font-weight: inherit; font-weight: bolder; }",
		".a { font-weight: calc(var(--font-weight-semibold, 600) + 50); }",
		".a { font: inherit; font: var(--text-sm, 0.875rem)/var(--leading-snug, 1.4) var(--font-body); }",
		".a { font: 1em/1 monospace; }",
		".a { color: var(--color-text, #111); background: transparent; fill: currentColor; }",
		"@media (max-width: 640px) { .a { display: none; } }",
	} {
		assertNot(t, fixture1(t, "framework/ui/x.go", "package ui\nvar css = `"+css+"`\n"), contracts.RuleBareThemeLiteral, css)
	}
	assertNot(t, fixture1(t, "internal/app/x.go", "package app\nvar css = `.a { border: 1px solid red; }`\n"), contracts.RuleBareThemeLiteral, "outside design system")
}

func TestBareScaleLiteralsAreReported(t *testing.T) {
	assertDesignRuleTable(t, contracts.RuleBareThemeLiteral, [][2]string{
		{".a { padding: 6px 12px; }", "--spacing-"},
		{".a { margin-top: 0.75rem; }", "--spacing-"},
		{".a { column-gap: 12px; }", "--spacing-"},
		{".a { top: 12px; }", "--spacing-* or a --ui-"},
		{".a { inset-inline-end: -6px; }", "--spacing-* or a --ui-"},
		{".a { width: 18px; }", "--ui-<component>-<part>"},
		{".a { max-inline-size: 20rem; }", "--ui-<component>-<part>"},
		{".a { flex-basis: 240px; }", "--ui-<component>-<part>"},
		{".a { font-size: 13px; }", "--text-"},
		{".a { font-size: 0.8125rem; }", "--text-"},
		{".a { line-height: 1.45; }", "--leading-"},
		{".a { line-height: 20px; }", "--leading-"},
		{".a { letter-spacing: 0.02em; }", "--tracking-"},
		{".a { letter-spacing: -1px; }", "--tracking-"},
		{".a { opacity: 0.85; }", "--opacity-"},
		{".a { box-shadow: 0 1px 2px rgba(0,0,0,.05); }", "--shadow-"},
		{".a { box-shadow: 0 4px 12px var(--color-shadow); }", "--shadow-"},
		{".a { box-shadow: 0 1px 0 rgba(0,0,0,.1); }", "--shadow-"},
		{".a { color: #fff; }", "--color-"},
		{".a { background: rgba(0, 0, 0, 0.5); }", "--color-"},
		{".a { border-color: white; }", "--color-"},
		{".a { text-shadow: 0 1px 0 oklch(0.2 0 0); }", "--color-"},
		{".a { border-radius: 0.5rem; }", "--radii-"},
		{".a { border-radius: 62.5rem; }", "--radii-full"},
		{".a { font-weight: 600; }", "--font-weight-"},
		{".a { font-weight: 650; }", "--font-weight-"},
		{".a { font-weight: bold; }", "--font-weight-"},
		{".a { font: 13px/1.4 system-ui; }", "--text-"},
		{".a { font: 13px system-ui; }", "--text-"},
		{".a { font: 600 var(--text-sm, 0.875rem) var(--font-body); }", "--font-weight-"},
		{".a { font: var(--text-sm, 0.875rem)/1.4 var(--font-body); }", "--leading-"},
		{".a { grid-gap: 12px; }", "--spacing-"},
		{".a { scroll-margin-top: 24px; }", "--spacing-"},
		{".a { scroll-padding-inline: 1rem; }", "--spacing-"},
	})
	assertOne(t, fixture1(t, "battery/admin/x.go", "package admin\nfunc f(ss *Sheet) { ss.Rule(\".card\").Set(\"padding\", \"10px\").End() }\n"), contracts.RuleBareThemeLiteral)
}

func TestDevSurfaceSkipsScaleArms(t *testing.T) {
	assertNot(t, fixture1(t, "framework/dev/x.go", "package dev\nvar css = `.a { padding: 6px; width: 18px; color: #fff; opacity: 0.85; }`\n"), contracts.RuleBareThemeLiteral, "dev scale")
	assertOne(t, fixture1(t, "framework/dev/x.go", "package dev\nvar css = `.a { border: 2px solid #fff; }`\n"), contracts.RuleBareThemeLiteral)
}

// --- GOFASTR1808: fallback-drift ---

func TestFallbackDriftInCSSStringIsReported(t *testing.T) {
	d := assertOne(t, fixture1(t, "framework/ui/card.go", "package ui\n\nvar css = `.card { padding: var(--spacing-md, 12px); }`\n"), contracts.RuleFallbackDrift, "--spacing-md", "12px", "8px", "var(--spacing-md, 8px)")
	if d.File != "framework/ui/card.go" || d.Line != 3 {
		t.Errorf("got %s:%d", d.File, d.Line)
	}
}
func TestFallbackDriftInSetPairIsReported(t *testing.T) {
	assertOne(t, fixture1(t, "core-ui/widget/page.go", "package widget\nfunc f(ss *Sheet) { ss.Rule(\".x\").Set(\"font-size\", \"var(--text-sm, 0.85rem)\").End() }\n"), contracts.RuleFallbackDrift, "0.875rem")
}
func TestFallbackMatchingTokenIsQuiet(t *testing.T) {
	assertNot(t, fixture1(t, "framework/ui/card.go", "package ui\nvar css = `.card { padding: var(--spacing-md, 8px); gap: var(--spacing-lg, 1rem); transition: all var(--duration-fast, .15s); }`\n"), contracts.RuleFallbackDrift, "matching")
}
func TestRemFallbackOffByAStepIsReported(t *testing.T) {
	assertOne(t, fixture1(t, "framework/ui/card.go", "package ui\nvar css = `.card { gap: var(--spacing-lg, 1.5rem); }`\n"), contracts.RuleFallbackDrift)
}
func TestKeywordAndNestedFallbacksAreQuiet(t *testing.T) {
	assertNot(t, fixture1(t, "framework/ui/card.go", "package ui\nvar css = `.card { color: var(--color-text, currentColor); background: var(--color-surface, transparent); outline-color: var(--color-text, var(--fui-ink)); padding: var(--spacing-md, var(--spacing-sm)); width: var(--spacing-md, calc(1px + 2px)); }`\n"), contracts.RuleFallbackDrift, "keywords/nested")
}
func TestColourFallbackDriftIsReported(t *testing.T) {
	assertOne(t, fixture1(t, "framework/ui/card.go", "package ui\nvar css = `.card { color: var(--color-danger, #DC2626); }`\n"), contracts.RuleFallbackDrift, "var(--color-danger, #B91C1C)")
}
func TestColourFallbackMatchingSchemeIsQuiet(t *testing.T) {
	css := ".card { color: var(--color-danger, #B91C1C); fill: var(--color-danger, #b91c1c); background: var(--color-surface, #fff); }\n" +
		"[data-color-scheme=\"dark\"] .card { color: var(--color-danger, #F87171); }\n" +
		"@media (prefers-color-scheme: dark) {\n  .card { color: var(--color-danger, #F87171); }\n}\n" +
		".after { color: var(--color-danger, #B91C1C); }\n" +
		".a{color:var(--color-danger, #B91C1C)} @media (prefers-color-scheme: dark){.a{color:var(--color-danger, #F87171)}} .b{fill:var(--color-danger, #B91C1C)} [data-theme=dark] .b{fill:var(--color-danger, #F87171)}"
	assertNot(t, fixture1(t, "framework/ui/card.go", "package ui\nvar css = `"+css+"`\n"), contracts.RuleFallbackDrift, "matching scheme")
}
func TestDarkValueInLightRuleIsReported(t *testing.T) {
	assertOne(t, fixture1(t, "framework/ui/card.go", "package ui\nvar css = `.eyebrow { color: var(--color-text-subtle, #A1A1AA); }`\n"), contracts.RuleFallbackDrift, "var(--color-text-subtle, #71717A)")
}
func TestLightValueInDarkBlockIsReported(t *testing.T) {
	src := "package ui\n\nvar css = `@media (prefers-color-scheme: dark) {\n  .card { color: var(--color-danger, #B91C1C); }\n}`\n"
	if d := assertOne(t, fixture1(t, "framework/ui/card.go", src), contracts.RuleFallbackDrift, "var(--color-danger, #F87171)"); d.Line != 4 {
		t.Fatalf("want line 4, got %v", d)
	}
}
func TestNonHexColourFallbacksAreReported(t *testing.T) {
	assertCount(t, fixture1(t, "framework/ui/card.go", "package ui\nvar css = `.card { border-color: var(--color-border, rgba(0,0,0,0.1)); color: var(--color-danger, red); fill: var(--color-danger, #B91C1C80); stroke: var(--tk-kw, #FFFFFF); stop-color: var(--tk-pn, red); }`\n"), contracts.RuleFallbackDrift, 5)
}
func TestDesktopThemeColourFallbacksAreQuiet(t *testing.T) {
	assertOne(t, fixture1(t, "battery/desktop/ui/frame.go", "package ui\nvar css = `.frame { color: var(--color-text, #F5F5F7); padding: var(--spacing-md, 12px); }`\n"), contracts.RuleFallbackDrift, "--spacing-md")
}
func TestFallbackDriftOutsideDesignSystemIsQuiet(t *testing.T) {
	assertNot(t, fixture1(t, "main.go", "package main\nvar css = `.card { padding: var(--spacing-md, 12px); }`\n"), contracts.RuleFallbackDrift, "app surface")
}
func TestUnknownColourTokenFallbackIsQuiet(t *testing.T) {
	assertNot(t, fixture1(t, "framework/ui/card.go", "package ui\nvar css = `.card { color: var(--color-brand, #123456); }`\n"), contracts.RuleFallbackDrift, "unknown token")
}
func TestSplicedColourFallbackIsQuiet(t *testing.T) {
	assertNot(t, fixture1(t, "framework/ui/theme/brutal.go", "package theme\nfunc hard(px, ink string) string { return px + \" 0 var(--color-border, \" + ink + \")\" }\n"), contracts.RuleFallbackDrift, "spliced")
}

// --- GOFASTR1814 & tokens ---

const styleGenCSS = "/* One card. */\n:scope { display: grid; gap: var(--spacing-xs); }\n.key { color: var(--color-text-muted); }\n"
const heroGap = "@property --size-hero-gap { syntax: \"<length>\"; inherits: true; initial-value: clamp(2rem, 6vw, 5rem); }\n"

func styleGenGolden(css string) string {
	out, err := ownstyle.GenerateFile("board", ownstyle.KindScoped, css, &ownstyle.SheetModel{}, "ui", false)
	if err != nil {
		return "// Code generated by \"gofastr gen styles\" from board.style.css. DO NOT EDIT.\n// Source hash: sha256:" + ownstyle.SourceHash(css) + "\n\npackage ui\n"
	}
	return out
}

func TestStaleStyleSourceFiresOnMissingSibling(t *testing.T) {
	d := assertHas(t, fixture(t, map[string]string{"ui/board.style.css": styleGenCSS, "ui/ui.go": "package ui\n"}), contracts.RuleStaleStyleSource)
	if d.Message != "board.style.css has no generated sibling board_style.gen.go; run gofastr gen styles" {
		t.Errorf("message = %q", d.Message)
	}
}
func TestStaleStyleSourceFiresOnStaleHash(t *testing.T) {
	d := assertHas(t, fixture(t, map[string]string{"ui/board.style.css": styleGenCSS, "ui/ui.go": "package ui\n", "ui/board_style.gen.go": styleGenGolden(":scope { display: grid; }\n")}), contracts.RuleStaleStyleSource)
	if d.Message != "board.style.css changed since its Go was generated; run gofastr gen styles" {
		t.Errorf("message = %q", d.Message)
	}
}
func TestStaleStyleSourceFiresOnHashlessSibling(t *testing.T) {
	assertHas(t, fixture(t, map[string]string{"ui/board.style.css": styleGenCSS, "ui/ui.go": "package ui\n", "ui/board_style.gen.go": "// Code generated by \"gofastr gen styles\" from board.style.css. DO NOT EDIT.\npackage ui\nvar Style = 1\n"}), contracts.RuleStaleStyleSource)
}
func TestStaleStyleSourceQuietOnFreshPair(t *testing.T) {
	assertNot(t, fixture(t, map[string]string{"ui/board.style.css": styleGenCSS, "ui/ui.go": "package ui\n", "ui/board_style.gen.go": styleGenGolden(styleGenCSS)}), contracts.RuleStaleStyleSource, "fresh")
}
func TestStaleStyleSourceIgnoresMarker(t *testing.T) {
	marked := "/* gofastr:generated generator=app kind=scaffold version=dev sum=0123456789abcdef */\n" + styleGenCSS
	assertNot(t, fixture(t, map[string]string{"ui/board.style.css": marked, "ui/ui.go": "package ui\n", "ui/board_style.gen.go": styleGenGolden(styleGenCSS)}), contracts.RuleStaleStyleSource, "marker only")
	assertHas(t, fixture(t, map[string]string{"ui/board.style.css": marked + ".extra { color: var(--color-text); }\n", "ui/ui.go": "package ui\n", "ui/board_style.gen.go": styleGenGolden(styleGenCSS)}), contracts.RuleStaleStyleSource)
}
func TestStaleStyleSourceStripsBOM(t *testing.T) {
	assertNot(t, fixture(t, map[string]string{"ui/board.style.css": "\xEF\xBB\xBF" + styleGenCSS, "ui/ui.go": "package ui\n", "ui/board_style.gen.go": styleGenGolden(styleGenCSS)}), contracts.RuleStaleStyleSource, "BOM")
}
func TestStaleStyleSourceIgnoresPlainCSS(t *testing.T) {
	assertNot(t, fixture1(t, "static/app.css", ".a { color: red; }\n"), contracts.RuleStaleStyleSource, "plain css")
}
func TestStaleStyleSourceSkipsTestdata(t *testing.T) {
	assertNot(t, fixture1(t, "testdata/board.style.css", styleGenCSS), contracts.RuleStaleStyleSource, "testdata")
}

func TestAppTokensAreKnownToOwnedSheets(t *testing.T) {
	sheet := ownedPair(t, "home", "home", "hero", ":scope { padding-block: var(--size-hero-gap); }\n")
	assertHas(t, fixture(t, sheet), contracts.RuleUnknownThemeToken)
	ds := fixture(t, mergeFiles(sheet, tokensPair(t, "theme", "theme", "acme", heroGap)))
	assertNot(t, ds, contracts.RuleUnknownThemeToken, "declared")
	assertNot(t, ds, contracts.RuleOwnerlessStylesheet, "owned")
	assertNot(t, ds, contracts.RuleStaleStyleSource, "fresh")
}
func TestAppTokenLiteralIs1807(t *testing.T) {
	ds := fixture(t, mergeFiles(tokensPair(t, "theme", "theme", "acme", heroGap), ownedPair(t, "home", "home", "hero", ":scope { min-height: clamp(2rem, 6vw, 5rem); }\n")))
	assertOne(t, ds, contracts.RuleHardcodedTokenValue, "--size-hero-gap")
}
func TestStaleTokensFileIs1814(t *testing.T) {
	pair := tokensPair(t, "theme", "theme", "acme", heroGap)
	pair["theme/acme.tokens.css"] = strings.Replace(heroGap, "5rem", "6rem", 1)
	if d := assertOne(t, fixture(t, pair), contracts.RuleStaleStyleSource); d.File != "theme/acme.tokens.css" {
		t.Errorf("got %v", d)
	}
	assertOne(t, fixture(t, map[string]string{"theme/acme.tokens.css": heroGap, "theme/theme.go": "package theme\n"}), contracts.RuleStaleStyleSource, "acme_tokens.gen.go")
}
func TestDuplicateTokenValueAtVerify(t *testing.T) {
	css := "@property --color-brand { syntax: \"<color>\"; inherits: true; initial-value: #18181B; }\n"
	d := assertOne(t, fixture(t, tokensPair(t, "theme", "theme", "acme", css)), contracts.RuleDuplicateTokenValue)
	if d.File != "theme/acme.tokens.css" || d.Line != 1 || d.Column != 11 {
		t.Fatalf("got %v", d)
	}
	assertNot(t, fixture(t, tokensPair(t, "theme", "theme", "acme", "/* gofastr:allow(GOFASTR1821) intentional */\n"+css)), contracts.RuleDuplicateTokenValue, "waived")
	assertOne(t, fixture(t, tokensPair(t, "theme", "theme", "acme", css+"@media (--dark) { :root { --color-brand: #FAFAFA; } }\n")), contracts.RuleDuplicateTokenValue)
	assertNot(t, fixture(t, tokensPair(t, "theme", "theme", "acme", css+"@media (--dark) { :root { --color-brand: #112233; } }\n")), contracts.RuleDuplicateTokenValue, "distinct dark")
}
func TestRepeatedLiteralAtVerify(t *testing.T) {
	ds := fixture(t, mergeFiles(ownedPair(t, "article", "article", "article", ".body { max-width: 37rem; }\n"), ownedPair(t, "help", "help", "help", ".answer { max-width: 37rem; }\n")))
	for _, d := range assertCount(t, ds, contracts.RuleRepeatedLiteral, 2) {
		if d.Severity != contracts.SeverityWarn {
			t.Errorf("severity = %s, want warn", d.Severity)
		}
	}
	ds = fixture(t, mergeFiles(
		tokensPair(t, "theme", "theme", "acme", "@property --size-reading-width { syntax: \"<length>\"; inherits: true; initial-value: 37rem; }\n"),
		ownedPair(t, "article", "article", "article", ".body { max-width: var(--size-reading-width); }\n"),
		ownedPair(t, "help", "help", "help", ".answer { max-width: var(--size-reading-width); }\n"),
	))
	assertNot(t, ds, contracts.RuleRepeatedLiteral, "shared token")
}
func TestOwnedFallbackNoLongerWaives1806(t *testing.T) {
	fireAndQuiet(t, contracts.RuleUnknownThemeToken, "board", ".a { color: var(--host-ink, #111); }\n", 1, 17, "/* gofastr:allow(GOFASTR1806) host page */\n.a { color: var(--host-ink, #111); }\n")
}

// --- flex-reverse, stylesheets, stripcomments, kit_media, inline-style ---

func TestFlexReverseIsReported(t *testing.T) {
	pre := "package ui\n\nfunc ratingCSS() string {\n\treturn `[data-cui-comp=\"ui-rating\"] {\n  display: inline-flex;\n  /* Flex-direction:row-reverse turns our reverse-DOM order back\n     into 1..N visual order. */\n  flex-direction: row-reverse;\n  justify-content: flex-end;\n}`\n}\n"
	if d := assertOne(t, fixture1(t, "framework/ui/rating.go", pre), contracts.RuleFlexReverse, "row-reverse"); d.Line != 8 {
		t.Fatalf("want line 8, got %v", d)
	}
	for _, tc := range [][2]string{
		{"framework/ui/x.go", "var css = `.a { flex-direction: column-reverse; }`"},
		{"framework/ui/x.go", "var css = `.a { flex-flow: row-reverse wrap; }`"},
		{"framework/ui/x.go", "var css = `.a { FLEX-DIRECTION: Row-Reverse !important; }`"},
		{"core-ui/widget/page.go", "func f(ss *Sheet) { ss.Rule(\".a\").Set(\"display\", \"flex\", \"FLEX-DIRECTION\", \"Row-Reverse\").End() }"},
		{"battery/admin/x.go", "var css = `.a{display:flex;flex-direction:row-reverse}`"},
	} {
		assertOne(t, fixture1(t, tc[0], "package x\n"+tc[1]+"\n"), contracts.RuleFlexReverse)
	}
}
func TestFlexReverseQuietCases(t *testing.T) {
	for _, src := range []string{
		"var css = `.a { display: inline-flex; flex-direction: row; }\n.a:has(~ .b:checked) { color: var(--ui-rating-color); }`",
		"var css = `.a { flex-flow: column wrap; flex-direction: column; }`",
		"var css = `.a { flex-wrap: wrap-reverse; flex-flow: row wrap-reverse; }`",
		"var css = `.a { /* flex-direction: row-reverse */ display: flex; }`",
		"// flex-direction: row-reverse is refused\nvar css = `.a { display: flex; }`",
		"var note = \"the old sheet used row-reverse\"",
		"var css = `.a { animation-direction: alternate-reverse; }`",
	} {
		assertNot(t, fixture1(t, "framework/ui/x.go", "package ui\n"+src+"\n"), contracts.RuleFlexReverse, src)
	}
	assertNot(t, fixture1(t, "framework/dev/overlay.go", "package dev\nvar css = `.a { flex-direction: row-reverse; }`\n"), contracts.RuleFlexReverse, "dev")
	assertNot(t, fixture1(t, "internal/app/page.go", "package app\nvar css = `.a { flex-direction: row-reverse; }`\n"), contracts.RuleFlexReverse, "app")
}
func TestFlexReverseAllowMarker(t *testing.T) {
	assertNot(t, fixture1(t, "framework/ui/x.go", "package ui\nvar css = `.a {\n` +\n\t//gofastr:allow(GOFASTR1826) decorative\n\t`  flex-direction: row-reverse;\n}`\n"), contracts.RuleFlexReverse, "allowed")
}

func TestOwnerlessStylesheet(t *testing.T) {
	ds := fixture(t, map[string]string{
		"main.go":                 "package main\nimport _ \"embed\"\n//go:embed app.css\nvar css string\n",
		"app.css":                 "/* embedded */\n.card { display: flex; }\n.other { margin: 0; }\n",
		"static/site.css":         "@import url('other.css');\n",
		"core-ui/style/owned.css": ".card { display: flex; }\n",
		"empty.css":               "/* doc */\n",
	})
	for _, d := range assertCount(t, ds, contracts.RuleOwnerlessStylesheet, 2) {
		if (d.File != "app.css" && d.File != "static/site.css") || (d.File == "app.css" && d.Line != 2) {
			t.Errorf("unexpected: %+v", d)
		}
	}
}
func TestStylesheetNeverBespokeCSS(t *testing.T) {
	ds := fixture(t, map[string]string{"app.css": ".card { display: flex; }\n", "board/board.style.css": ".column { display: grid; }\n"})
	assertNot(t, ds, contracts.RuleBespokeCSS, "stylesheet file")
	if d := assertOne(t, ds, contracts.RuleOwnerlessStylesheet); d.File != "app.css" {
		t.Errorf("got %s", d.File)
	}
}
func TestOwnerlessStylesheetAllow(t *testing.T) {
	for _, dir := range []string{"allow(GOFASTR1809)", "allow(rendering/ownerless-stylesheet)", "allow-file(GOFASTR1809)"} {
		t.Run(dir, func(t *testing.T) {
			ds := fixture1(t, "app.css", "/* gofastr:"+dir+" vendor sheet */\n.card { display: flex; }\n.other { margin: 0; }\n")
			assertNot(t, ds, contracts.RuleOwnerlessStylesheet, "allowed")
			assertNot(t, ds, contracts.RuleSuppressionStale, "not stale")
		})
	}
	assertHas(t, fixture1(t, "app.css", "/* gofastr:allow(GOFASTR1809) */\n.card { display: flex; }\n"), contracts.RuleOwnerlessStylesheet)
}
func TestOwnerlessStylesheetTokensAndTestdata(t *testing.T) {
	ds := fixture(t, map[string]string{
		"tokens.css":                     ":root { --brand: #fff; --font: \"display: flex;\"; }\n.layout:hover { --width: clamp(1rem, 2vw, 4rem) }\n",
		"nested.css":                     "@media (width > 30rem) { :root { --brand: red; } }\n",
		"mixed.css":                      ":root { --brand: red; }\n.card { display: flex; }\n",
		"testdata/style.css":             ".fixture { display: flex; }\n",
		"core/static/testdata/style.css": ".fixture { display: flex; }\n",
		"testdata-like/style.css":        ".real { display: flex; }\n",
	})
	for _, d := range assertCount(t, ds, contracts.RuleOwnerlessStylesheet, 2) {
		if d.File != "mixed.css" && d.File != "testdata-like/style.css" {
			t.Errorf("unexpected: %s", d.File)
		}
	}
}

func TestGlobStringKeepsLaterCSSVisible(t *testing.T) {
	assertHas(t, fixture1(t, "page.go", "package main\nvar pattern = \"locales/*.json\"\nconst css = `.card { border-radius: 8px; }`\n"), contracts.RuleBespokeCSS)
}
func TestAcceptHeaderKeepsLaterNavVisible(t *testing.T) {
	assertHas(t, fixture1(t, "js.go", "package main\nvar accept = `*/*`\nvar glob = '/'\nvar any = \"*/*\"\nconst a = \"image/*\"\nconst script = `location.href = '/orders'`\n"), contracts.RuleHardNavigation)
}
func TestURLStringKeepsRestOfLine(t *testing.T) {
	assertHas(t, fixture1(t, "page.go", "package main\nvar u, css = \"https://cdn.example\", `.card { border-radius: 8px; }`\n"), contracts.RuleBespokeCSS)
}
func TestFileInputFormCountsItsCSRF(t *testing.T) {
	assertNot(t, fixture1(t, "form.go", "package main\nvar CSRFInputFromCtx = func(any) string { return \"\" }\nfunc page(ctx any) string { return `<form method=\"POST\" enctype=\"multipart/form-data\"><input type=\"file\" accept=\"image/*\">` + CSRFInputFromCtx(ctx) + `</form>` }\n"), contracts.RuleFormWithoutCSRF, "CSRF after image/*")
}
func TestBacktickRuneDoesNotHideComments(t *testing.T) {
	assertNot(t, fixture1(t, "doc.go", "package main\nvar tick = '`'\n// fontFaceCSS holds the @font-face rules.\nvar fontFaceCSS string\n"), contracts.RuleBespokeCSS, "comment")
}
func TestBlockCommentStillStripped(t *testing.T) {
	assertNot(t, fixture1(t, "doc.go", "package main\n/*\n.card { border-radius: 8px; }\n*/\nvar x = 1 /* @font-face */\n"), contracts.RuleBespokeCSS, "block comment")
}
func TestEmittedCommentStringIsProse(t *testing.T) {
	src := "package main\n\nvar src = \"// fontFaceCSS holds the @font-face rules\\n\" +\n\t\"// for every surface.\\n\"\n\nconst css = `.card { color: red; } /* knob notes:\n@media is not used here */`\n"
	for _, d := range countRule(t, fixture1(t, "gen.go", src), contracts.RuleBespokeCSS) {
		if d.Line != 6 {
			t.Errorf("1801 at line %d, want 6", d.Line)
		}
	}
}

func TestKitMediaWidth(t *testing.T) {
	const kit = "framework/ui/probe.go"
	d := assertOne(t, fixture1(t, kit, "package ui\nconst css = `\n@layer kit {\n@media (900px >= width) { .probe { display: grid } }\n@container (width < 900px) { .probe { display: block } }\n/* @media (min-width: 700px) { .probe {} } */\n@media (forced-colors: active) { .probe {} }\n}`\n"), contracts.RuleRawMediaWidth)
	if d.File != kit || d.Line != 4 || d.Column != 9 {
		t.Errorf("got %s:%d:%d", d.File, d.Line, d.Column)
	}
}
func TestKitBuilderMediaWidth(t *testing.T) {
	const kit = "framework/ui/probe.go"
	d := assertOne(t, fixture1(t, kit, "package ui\nfunc create(sheet *StyleSheet) {\n\tsheet.Media(\"(max-width: 760px)\", func(*StyleSheet){})\n}\n"), contracts.RuleRawMediaWidth)
	if d.File != kit || d.Line != 3 || d.Column != 27 {
		t.Errorf("got %s:%d:%d", d.File, d.Line, d.Column)
	}
}
func TestKitMediaWidthAcrossGoConcatenation(t *testing.T) {
	ds := fixture1(t, "framework/ui/probe.go", "package ui\nconst fixed = \"@media (max-width: \" + \"600px\" + \") { .probe {} }\"\nfunc adaptive(w string) string { return \"@media (width <= \" + w + \") { .probe {} }\" }\nconst allowed = \"@container (width <= \" + \"600px\" + \") { .probe {} }\"\nconst named = \"@media (--above-\" + \"md\" + \") { .probe {} }\"\nfunc builder(s *StyleSheet) { s.Media(\"(max-width: \" + \"600px\" + \")\", func(*StyleSheet){}) }\n")
	assertCount(t, ds, contracts.RuleRawMediaWidth, 3)
}
func TestKitMediaWidthInSprintf(t *testing.T) {
	ds := fixture1(t, "framework/ui/probe.go", "package ui\nimport format \"fmt\"\nfunc widthCSS(w string, n int) string {\n\treturn format.Sprintf(\"@media (min-width: %s) { .probe {} }\", w) +\n\t\tformat.Sprintf(\"@media (width < %[1]dpx) { .probe {} }\", n) +\n\t\tformat.Sprintf(\"@container (width < %s) { .probe {} }\", w) +\n\t\tformat.Sprintf(\"@media (hover: hover) { .probe { opacity: %d%% } }\", n)\n}\n")
	assertCount(t, ds, contracts.RuleRawMediaWidth, 2)
}

func TestInlineStyleKeywordValueIsReported(t *testing.T) {
	assertCount(t, fixture1(t, "ui.go", "package main\nvar a = `<div style=\"display: none\">x</div>`\nvar b = `<div style=\"color: red\">y</div>`\nvar c = `<div style=\"flex: 1\">z</div>`\nvar d = `<div style=\"overflow: hidden\">w</div>`\n"), contracts.RuleInlineStyle, 4)
}
func TestInlineStyleComputedSpellingsReported(t *testing.T) {
	assertCount(t, fixture1(t, "ui.go", "package main\nvar m = map[string]string{\"style\": \"display:none\"}\nfunc f(attrs map[string]string) { attrs[\"style\"] = \"flex:1\" }\n"), contracts.RuleInlineStyle, 2)
}

// --- sweep_styling ---

const sweepMainOne = "package main\nimport \"example.com/app/one\"\nvar _ = one.One\nfunc main() {}\n"

func TestSweepStylingMaxWidthInMediaIsNotBespokeCSS(t *testing.T) {
	assertNot(t, fixture1(t, "page.go", "package main\nfunc f(ss sheet) { ss.Media(\"(max-width: 900px)\", func(r rule) { r.Set() }) }\n"), contracts.RuleBespokeCSS, "media")
}
func TestSweepStylingCapitalisedFieldIsNotCSS(t *testing.T) {
	assertNot(t, fixture1(t, "theme.go", "package main\nvar t = Theme{Colors: Palette{Background: \"#15141B\", Color: \"#FFFFFF\"}}\n"), contracts.RuleBespokeCSS, "theme field")
}
func TestSweepStylingHeadlessScriptOwnsNavigation(t *testing.T) {
	assertNot(t, fixture(t, map[string]string{"main.go": "package main\n", "framework/headless/js/nav.js": "if (!window.gofastrNav) { location.assign(href); }\n"}), contracts.RuleHardNavigation, "headless nav")
}
func TestSweepStylingBareLocationAssignInScript(t *testing.T) {
	assertHas(t, fixture(t, map[string]string{"main.go": "package main\n", "static/app.js": "function go(next) { location = next; }\n"}), contracts.RuleHardNavigation)
}
func TestSweepStylingDeepQualifiedHrefIsReported(t *testing.T) {
	assertHas(t, fixture(t, map[string]string{"main.go": "package main\n", "static/app.js": "window.top.location.href = next;\n"}), contracts.RuleHardNavigation)
}
func TestSweepStylingLongTriggerIsClippedOnRunes(t *testing.T) {
	d := assertHas(t, fixture1(t, "page.go", "package main\nconst css = `.a { font-family: a"+strings.Repeat("é", 40)+"; }`\n"), contracts.RuleBespokeCSS)
	if !utf8.ValidString(d.Message) || !strings.Contains(d.Message, "…") {
		t.Fatalf("invalid clip: %q", d.Message)
	}
}
func TestSweepStylingStyleTagWithoutColonIsReported(t *testing.T) {
	assertHas(t, fixture1(t, "page.go", "package main\nfunc f(w writer) { w.Write([]byte(\"<style>\")) }\n"), contracts.RuleBespokeCSS)
}
func TestSweepStylingSupportsConditionDeclaresNothing(t *testing.T) {
	assertOne(t, fixture1(t, "app.css", "@media screen { @supports (--brand: red) { .a { color: var(--brand); } } }\n"), contracts.RuleUnknownThemeToken)
}
func TestSweepStylingQuoteInCSSCommentIsProse(t *testing.T) {
	assertHas(t, fixture1(t, "app.css", "/* don't */ .x { color: var(--radius-lg); }\n"), contracts.RuleUnknownThemeToken)
}
func TestSweepStylingCustomPropertyIsNotATokenBypass(t *testing.T) {
	assertNot(t, fixture1(t, "core-ui/style/page.go", "package style\nvar css = `.eyebrow { --font-size: 0.75rem; }`\n"), contracts.RuleHardcodedTokenValue, "custom prop")
}
func TestSweepStylingKeywordAndFontFallbacksAreQuiet(t *testing.T) {
	assertNot(t, fixture1(t, "framework/ui/card.go", "package ui\nvar css = `.card { color: var(--color-text, inherit); font-family: var(--font-mono, Arial); }`\n"), contracts.RuleFallbackDrift, "keyword/font")
}
func TestSweepStylingURLSlashesAreNotACSSComment(t *testing.T) {
	assertHas(t, fixture1(t, "app.css", ".a { background: url(https://cdn.example/x.png); color: var(--radius-lg); }\n"), contracts.RuleUnknownThemeToken)
}
func TestSweepStylingUnixTagSkipsWindows(t *testing.T) {
	assertNot(t, sweepTwoCards(t, map[string]string{"cmd/app/main.go": "package main\nfunc main() {}\n", "cmd/app/styles_windows.go": "package main\nimport \"example.com/app/one\"\nvar _ = one.One\n", "cmd/app/alt.go": "//go:build unix\n\npackage main\nimport \"example.com/app/two\"\nvar _ = two.Two\n"}), contracts.RuleDuplicateStyleName, "windows!=unix")
}
func TestSweepStylingCustomTagCountsAsSet(t *testing.T) {
	assertHas(t, sweepTwoCards(t, map[string]string{"cmd/app/main.go": sweepMainOne, "cmd/app/alt.go": "//go:build extra\n\npackage main\nimport \"example.com/app/two\"\nvar _ = two.Two\n"}), contracts.RuleDuplicateStyleName)
}
func TestSweepStylingUnderscoreFileNeverBuilds(t *testing.T) {
	assertNot(t, sweepTwoCards(t, map[string]string{"cmd/app/main.go": sweepMainOne, "cmd/app/_alt.go": "package main\nimport \"example.com/app/two\"\nvar _ = two.Two\n"}), contracts.RuleDuplicateStyleName, "_alt.go")
}
func TestSweepStylingMalformedConstraintNeverBuilds(t *testing.T) {
	assertNot(t, sweepTwoCards(t, map[string]string{"cmd/app/main.go": sweepMainOne, "cmd/app/alt.go": "//go:build linux &&\n\npackage main\nimport \"example.com/app/two\"\nvar _ = two.Two\n"}), contracts.RuleDuplicateStyleName, "malformed")
}
func TestSweepStylingConstraintBelowPackageIsAComment(t *testing.T) {
	assertHas(t, sweepTwoCards(t, map[string]string{"cmd/app/main.go": sweepMainOne, "cmd/app/alt.go": "package main\n//go:build ignore\nimport \"example.com/app/two\"\nvar _ = two.Two\n"}), contracts.RuleDuplicateStyleName)
}
func TestSweepStylingLegacyPlusBuildIsRead(t *testing.T) {
	assertNot(t, sweepTwoCards(t, map[string]string{"cmd/app/main.go": sweepMainOne, "cmd/app/alt.go": "// +build ignore\n\npackage main\nimport \"example.com/app/two\"\nvar _ = two.Two\n"}), contracts.RuleDuplicateStyleName, "+build ignore")
}
func TestSweepStylingOSArchSuffixPairConstrains(t *testing.T) {
	assertNot(t, sweepTwoCards(t, map[string]string{"cmd/app/main.go": "package main\nfunc main() {}\n", "cmd/app/styles_linux.go": "package main\nimport \"example.com/app/one\"\nvar _ = one.One\n", "cmd/app/alt_darwin_arm64.go": "package main\nimport \"example.com/app/two\"\nvar _ = two.Two\n"}), contracts.RuleDuplicateStyleName, "linux!=darwin")
}
func TestSweepStylingArchSuffixConstrains(t *testing.T) {
	assertNot(t, sweepTwoCards(t, map[string]string{"cmd/app/main.go": "package main\nfunc main() {}\n", "cmd/app/styles_amd64.go": "package main\nimport \"example.com/app/one\"\nvar _ = one.One\n", "cmd/app/alt_arm64.go": "package main\nimport \"example.com/app/two\"\nvar _ = two.Two\n"}), contracts.RuleDuplicateStyleName, "amd64!=arm64")
}
func TestSweepStylingReverseKeywordOnAnotherPropertyIsQuiet(t *testing.T) {
	assertNot(t, fixture1(t, "framework/ui/card.go", "package ui\nvar css = `.card { --dir: row-reverse; animation-direction: row-reverse; }`\n"), contracts.RuleFlexReverse, "other prop")
}
func TestSweepStylingSharedSheetFindingIsReportedOnce(t *testing.T) {
	dir := t.TempDir()
	seedFixture(t, dir, map[string]string{"go.mod": testGoMod, "cmd/a/main.go": "package main\nimport _ \"example.com/app/lib\"\nfunc main() {}\n", "cmd/b/main.go": "package main\nimport _ \"example.com/app/lib\"\nfunc main() {}\n", "lib/lib.go": "package lib\n"})
	pass, err := contracts.NewPass(dir, contracts.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	got := analyzers.CheckStylePrograms(pass, []analyzers.SheetInput{{Path: "lib/card.style.css", Src: ".a { color: var(--nope-x); }\n"}}, nil)
	if fs := got.SheetFindings["lib/card.style.css"]; len(fs) != 1 {
		t.Fatalf("want 1 finding, got %v", fs)
	}
}
func TestSweepStylingEveryShippedPlatformIsGrouped(t *testing.T) {
	assertNot(t, sweepTwoCards(t, map[string]string{"cmd/a/main_darwin.go": sweepMainOne, "cmd/b/main_darwin.go": "package main\nimport \"example.com/app/two\"\nvar _ = two.Two\nfunc main() {}\n"}), contracts.RuleDuplicateStyleName, "darwin binaries")
}
func TestSweepStylingTestFilesAreNotLinked(t *testing.T) {
	assertNot(t, sweepTwoCards(t, map[string]string{"cmd/app/main.go": sweepMainOne, "cmd/app/main_test.go": "package main\nimport \"example.com/app/two\"\nvar _ = two.Two\n"}), contracts.RuleDuplicateStyleName, "test file")
}
func TestSweepStylingImportantIsNotPartOfTheEasing(t *testing.T) {
	assertHas(t, fixture1(t, "framework/ui/card.go", "package ui\nvar css = `.card { transition-timing-function: ease!important; }`\n"), contracts.RuleBareThemeLiteral)
}

func TestBareThemeLiteralInDesignSystemStylesheetIsReported(t *testing.T) {
	assertDesignStylesheetRule(t, stylesheetRuleCheck{
		ruleID: contracts.RuleBareThemeLiteral,
		rel:    "framework/ui/styles/card.css",
		css:    "/* .a { border: 1px solid red; } */\n.a { border: 1px solid var(--color-border); }\n.b { padding: var(--spacing-md, 8px); }\n",
		want:   []stylesheetFindingExpect{{line: 2, sub: "--stroke-thin"}},
		devRel: "framework/dev/styles/panel.css",
		devCSS: ".a { padding: 6px; color: #fff; }\n",
	})
}

func TestFallbackDriftInDesignSystemStylesheetIsReported(t *testing.T) {
	assertDesignStylesheetRule(t, stylesheetRuleCheck{
		ruleID: contracts.RuleFallbackDrift,
		rel:    "framework/ui/styles/card.css",
		css: "/* .a { padding: var(--spacing-md, 12px); } */\n" +
			".card { padding: var(--spacing-md, 12px); }\n" +
			"[data-color-scheme=\"dark\"] .card { color: var(--color-danger, #F87171); }\n" +
			"@media (prefers-color-scheme: dark) {\n" +
			"  .card::after { content: \"}\"; }\n" +
			"  .card { color: var(--color-danger, #B91C1C); }\n" +
			"}\n",
		want: []stylesheetFindingExpect{
			{line: 2, sub: "--spacing-md"},
			{line: 6, sub: "#F87171"},
		},
	})
}

func TestFallbackDriftStylesheetMultilineDarkPreludeAndDeclStrings(t *testing.T) {
	assertDesignStylesheetRule(t, stylesheetRuleCheck{
		ruleID: contracts.RuleFallbackDrift,
		rel:    "framework/ui/styles/url.css",
		css: "@media (prefers-color-scheme: dark) {\n" +
			"  .icon { background-image: url(\"icons/}.svg\"); }\n" +
			"  .card { color: var(--color-danger, #F87171); }\n" +
			"}\n",
	})
	assertDesignStylesheetRule(t, stylesheetRuleCheck{
		ruleID: contracts.RuleFallbackDrift,
		rel:    "framework/ui/styles/dark.css",
		css: "@media (prefers-color-scheme: dark)\n" +
			"{\n" +
			"  .card { color: var(--color-danger, #F87171); }\n" +
			"}\n" +
			"@media (prefers-color-scheme: dark) { .same { color: var(--color-danger, #F87171); } }\n" +
			"[data-theme=\"dark\"] .sel { color: var(--color-danger, #F87171); }\n" +
			".note::after { content: \"data-theme=dark\"; } .light {\n" +
			"  color: var(--color-danger, #B91C1C);\n" +
			"}\n",
	})
	assertDesignStylesheetRule(t, stylesheetRuleCheck{
		ruleID: contracts.RuleFallbackDrift,
		rel:    "framework/ui/styles/dark_bad.css",
		css: "@media (prefers-color-scheme: dark)\n" +
			"{\n" +
			"  .card { color: var(--color-danger, #B91C1C); }\n" +
			"}\n",
		want: []stylesheetFindingExpect{{line: 3, sub: "#F87171"}},
	})
}

func TestFallbackDriftGoLiteralsScopePendingDarkPreludes(t *testing.T) {
	ds := designFixture(t, "framework/ui/card.go", "package ui\n\n"+
		"const darkSelector = \"[data-theme=dark]\"\n"+
		"const css = `.card { color: var(--color-danger, #B91C1C); }`\n"+
		"var multiline = `\n"+
		"@media (prefers-color-scheme: dark)\n"+
		"{\n"+
		"  .dark { color: var(--color-danger, #F87171); }\n"+
		"}`\n"+
		"func media(ss *style.StyleSheet) {\n"+
		"\tss.Media(\"(prefers-color-scheme: dark)\", func(inner *style.StyleSheet) {\n"+
		"\t\tinner.Rule(\".card\").\n"+
		"\t\t\tSet(\"color\", \"var(--color-danger, #F87171)\").End()\n"+
		"\t})\n"+
		"}\n"+
		"func build(b *strings.Builder) {\n"+
		"\tb.WriteString(\"@media (prefers-color-scheme: dark) {\")\n"+
		"\tb.WriteString(\".x { color: var(--color-danger, #F87171); }\")\n"+
		"\tb.WriteByte('}')\n"+
		"}\n"+
		"const after = `.y { color: var(--color-danger, #B91C1C); }`\n")
	if found := countRule(t, ds, contracts.RuleFallbackDrift); len(found) != 0 {
		t.Fatalf("separate dark selector literal must not leak pending dark state, multiline raw literals and Media callbacks must stay dark, and WriteByte('}') must close the block: %v", found)
	}
	bad := designFixture(t, "framework/ui/bad.go", "package ui\n\n"+
		"var multiline = `\n"+
		"@media (prefers-color-scheme: dark)\n"+
		"{\n"+
		"  .dark { color: var(--color-danger, #B91C1C); }\n"+
		"}`\n")
	if found := countRule(t, bad, contracts.RuleFallbackDrift); len(found) != 1 || !strings.Contains(found[0].Message, "#F87171") {
		t.Fatalf("want 1 GOFASTR1808 naming #F87171 for light fallback in multiline Go dark block, got %v", found)
	}
}

func TestFlexReverseInDesignSystemStylesheetIsReported(t *testing.T) {
	assertDesignStylesheetRule(t, stylesheetRuleCheck{
		ruleID: contracts.RuleFlexReverse,
		rel:    "framework/ui/styles/rating.css",
		css:    "/* flex-direction: row-reverse; */\n.a { flex-direction: row-reverse; }\n.b { flex-direction: row; }\n",
		want:   []stylesheetFindingExpect{{line: 2, sub: "row-reverse"}},
		devRel: "framework/dev/styles/panel.css",
		devCSS: ".a { flex-direction: row-reverse; }\n",
	})
}

func TestHardcodedTokenValueInDesignSystemStylesheetIsReported(t *testing.T) {
	assertDesignStylesheetRule(t, stylesheetRuleCheck{
		ruleID: contracts.RuleHardcodedTokenValue,
		rel:    "framework/ui/styles/card.css",
		css:    "/* .comment { font-size: 0.75rem; } */\n.eyebrow { font-size: 0.75rem; }\n.ok { font-size: var(--text-xs, 0.75rem); }\n",
		want:   []stylesheetFindingExpect{{line: 2, sub: "text-xs"}},
	})
}
