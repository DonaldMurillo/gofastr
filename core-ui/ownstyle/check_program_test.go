package ownstyle

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

func defaultTokens(t *testing.T) map[string]string {
	t.Helper()
	return style.ThemeToTokens(style.DefaultTheme())
}

func joinDiags(ds []Diagnostic) string {
	out := make([]string, len(ds))
	for i, d := range ds {
		out[i] = d.String()
	}
	return strings.Join(out, "\n")
}

func hasRule(ds []Diagnostic, rule string) bool {
	for _, d := range ds {
		if d.Rule == rule {
			return true
		}
	}
	return false
}

func hasRulePrefix(ds []Diagnostic, rule, prefix string) bool {
	for _, d := range ds {
		if d.Rule == rule && strings.HasPrefix(d.String(), prefix) {
			return true
		}
	}
	return false
}

func hasRuleContaining(ds []Diagnostic, rule, sub string) bool {
	for _, d := range ds {
		if d.Rule == rule && strings.Contains(d.Message, sub) {
			return true
		}
	}
	return false
}

func hasRuleAtCol(ds []Diagnostic, rule string, col int) bool {
	for _, d := range ds {
		if d.Rule == rule && d.Col == col {
			return true
		}
	}
	return false
}

func countRule(ds []Diagnostic, rule string) int {
	n := 0
	for _, d := range ds {
		if d.Rule == rule {
			n++
		}
	}
	return n
}

type cssCase struct{ src, want string }

func checkCases(t *testing.T, rule string, cases []cssCase) {
	t.Helper()
	tok := defaultTokens(t)
	for _, tc := range cases {
		ds := Check("t.style.css", tc.src, KindScoped, tok)
		if tc.want == "" {
			if len(ds) != 0 {
				t.Errorf("%q: unexpected %s", tc.src, joinDiags(ds))
			}
			continue
		}
		if !hasRulePrefix(ds, rule, tc.want) {
			t.Errorf("%q: want %q, got %s", tc.src, tc.want, joinDiags(ds))
		}
	}
}

func checkExact(t *testing.T, kind Kind, cases []cssCase) {
	t.Helper()
	tok := defaultTokens(t)
	for _, tc := range cases {
		ds := Check("t.style.css", tc.src, kind, tok)
		if tc.want == "" {
			if len(ds) != 0 {
				t.Errorf("%q: unexpected %s", tc.src, joinDiags(ds))
			}
			continue
		}
		if len(ds) != 1 || !strings.HasPrefix(ds[0].String(), tc.want) {
			t.Errorf("%q: want %q, got %s", tc.src, tc.want, joinDiags(ds))
		}
	}
}

func TestChainedMediaRangeReportsBothBounds(t *testing.T) {
	source, err := os.ReadFile("testdata/chained-range.style.css")
	if err != nil {
		t.Fatal(err)
	}
	tok := defaultTokens(t)
	for _, query := range strings.Split(strings.TrimSpace(string(source)), "\n") {
		var widths []Diagnostic
		for _, d := range Check("range.style.css", query, KindScoped, tok) {
			if d.Rule == RuleRawMediaWidth {
				widths = append(widths, d)
			}
		}
		if len(widths) != 2 || widths[0].Col == widths[1].Col {
			t.Errorf("query %q: got %v, want distinct lower and upper bound findings", query, widths)
		}
	}
}

func TestCheckRawMediaWidthDirections(t *testing.T) {
	tok := defaultTokens(t)
	for _, tc := range []struct{ query, want, reject string }{
		{"max-width: 768px", "(--below-md) if you mean below", "--above-"},
		{"width < 768px", "(--below-md)", "--above-"},
		{"768px >= width", "(--below-md) if you mean below", "--above-"},
		{"width >= 768px", "(--above-md)", "--below-"},
		{"768px < width", "(--above-md) if you mean at or above", "--below-"},
		{"width = 768px", "no custom medium expresses equality", "--above-"},
		{"max-width: 767.98px", "(--below-md)", "--above-"},
	} {
		t.Run(tc.query, func(t *testing.T) {
			ds := Check("card.style.css", "@media ("+tc.query+") { .a { color: inherit; } }", KindScoped, tok)
			if len(ds) != 1 || ds[0].Rule != RuleRawMediaWidth || !strings.Contains(ds[0].Message, tc.want) || strings.Contains(ds[0].Message, tc.reject) {
				t.Errorf("want width diagnostic containing %q and no %q, got %v", tc.want, tc.reject, ds)
			}
		})
	}
}

const inboxCSS = `:scope { padding: 16px; color: #52525B; }
.title { font-size: var(--text-xxl); }
.banner { display: none !important; }
@media (min-width: 900px) { :scope { padding: 0; } }
.pulse { animation: pulse 1s infinite; }
@keyframes pulse { 50% { opacity: .4; } }
.card { background: var(--color-surface-soft); }   /* .card is passed to ui.Card's Class */
.card .fui-card__body { gap: 0; }
`

func TestCheckInboxExample(t *testing.T) {
	diags := Check("inbox.style.css", inboxCSS, KindScoped, defaultTokens(t))
	want := strings.Join([]string{
		"1:19 error GOFASTR1807 16px is --spacing-lg; write var(--spacing-lg)",
		"1:32 error GOFASTR1807 #52525B is --color-text-muted; write var(--color-text-muted)",
		"2:25 error GOFASTR1806 --text-xxl is not a theme token (did you mean --text-2xl?)",
		"3:25 error GOFASTR1811 !important: owned sheets load in the design system's order; specificity never needs it",
		"4:20 error GOFASTR1812 900px is not a theme breakpoint; use (--above-md) 768px or (--above-lg) 1024px",
		"5:10 warn GOFASTR1813 animation with no @media (--reduced-motion) block",
		"8:7 error GOFASTR1810 .fui-card__body is a kit class (.cui-*, .hui-*, .fui-*); style the content you pass into the slot instead",
	}, "\n")
	if got := joinDiags(diags); got != want {
		t.Fatalf("diagnostics differ.\n--- want ---\n%s\n--- got ---\n%s", want, got)
	}
}

func TestCheckWorkedExamplesAreClean(t *testing.T) {
	tok := defaultTokens(t)
	for _, tc := range goldenCases {
		t.Run(tc.file, func(t *testing.T) {
			src, err := os.ReadFile("testdata/" + tc.file)
			if err != nil {
				t.Fatal(err)
			}
			if diags := Check(tc.file, string(src), tc.kind, tok); len(diags) != 0 {
				t.Fatalf("expected zero diagnostics, got:\n%s", joinDiags(diags))
			}
		})
	}
}

func TestCheckUnknownTokens(t *testing.T) {
	tok := defaultTokens(t)
	for _, tc := range []cssCase{
		{".a{color:var(--zzz)}", "GOFASTR1806 --zzz is not a theme token"},
		{".a{color:var(--zzz, red)}", "GOFASTR1806 --zzz is not a theme token"},
		{".a{--zzz:red;color:var(--zzz)}", ""},
		{"@property --zzz { syntax: \"<color>\"; }\n.a{color:var(--zzz)}", ""},
		{".a{color:var(--fui-density-control-h)}", ""},
		{".a{color:var(--ui-x)}", ""},
		{".a{content:\"var(--zzz)\"}", ""},
		{".a{color:red /* var(--zzz) */}", ""},
	} {
		ds := Check("t.style.css", tc.src, KindScoped, tok)
		if tc.want == "" {
			if len(ds) != 0 {
				t.Errorf("%q: unexpected %s", tc.src, joinDiags(ds))
			}
			continue
		}
		if len(ds) != 1 || ds[0].Rule != RuleUnknownThemeToken || !strings.HasPrefix(ds[0].String(), "1:") || !strings.Contains(ds[0].Message, strings.TrimPrefix(tc.want, "GOFASTR1806 ")) {
			t.Errorf("%q: want one %q, got %s", tc.src, tc.want, joinDiags(ds))
		}
	}
}

func TestTokenSuggestionsKeepRuneDistanceAndCutoff(t *testing.T) {
	if got, ok := closestToken("--radius-éé", []string{"--radius-aa"}); !ok || got != "--radius-aa" {
		t.Errorf("closestToken = %q, %v, want --radius-aa at distance two", got, ok)
	}
	if got := editDistance("éééé", "", 2); got != 3 {
		t.Errorf("editDistance = %d, want cutoff + 1", got)
	}
}

func TestCheckHardcodedTokenValues(t *testing.T) {
	checkCases(t, RuleHardcodedTokenValue, []cssCase{
		{".a{padding:16px}", "1:12 error GOFASTR1807 16px is --spacing-lg; write var(--spacing-lg)"},
		{".a{color:#52525B}", "1:10 error GOFASTR1807 #52525B is --color-text-muted; write var(--color-text-muted)"},
		{".a{padding:8px 16px}", ""}, {".a{margin:0}", ""}, {".a{padding:13px}", ""},
		{".a{padding:var(--spacing-lg, 16px)}", ""}, {".a{font-size:16px}", ""},
		{".a{padding:16px !important}", "1:12"}, {".a{padding:16px /* lg */}", "1:12"},
		{".a{border-width:1px}", "1:17 error GOFASTR1807 1px is --stroke-thin; write var(--stroke-thin)"},
		{".a{outline-offset:2px}", "1:19 error GOFASTR1807 2px is --stroke-focus"},
		{".a{opacity:.6}", "1:12 error GOFASTR1807 .6 is --opacity-muted"},
		{".a{line-height:1.60}", "1:16 error GOFASTR1807 1.60 is --leading-relaxed"},
		{".a{letter-spacing:-.01em}", "1:19 error GOFASTR1807 -.01em is --tracking-snug"},
		{".a{padding:+16.0px}", "1:12 error GOFASTR1807 +16.0px is --spacing-lg"},
		{".a{padding-inline:16px}", "1:19 error GOFASTR1807 16px is --spacing-lg"},
		{".a{margin-block-start:16px}", "1:23 error GOFASTR1807 16px is --spacing-lg"},
	})
}

func TestCheckThemeNumberSpelling(t *testing.T) {
	tokens := defaultTokens(t)
	if _, ok := tokens["opacity-muted"]; !ok {
		t.Fatal("token map has no opacity-muted")
	}
	tokens["opacity-muted"] = ".60"
	ds := Check("t.style.css", ".a{opacity:0.6}", KindScoped, tokens)
	if !hasRuleContaining(ds, RuleHardcodedTokenValue, "--opacity-muted") {
		t.Fatalf("0.6 against a .60 token: want 1807 naming --opacity-muted, got %s", joinDiags(ds))
	}
}

func TestCheckFallbackDrift(t *testing.T) {
	checkCases(t, RuleFallbackDrift, []cssCase{
		{".a{padding:var(--spacing-md, 8px)}", ""},
		{".a{padding:var(--spacing-lg, 1rem)}", ""},
		{".a{transition-duration:var(--duration-normal, 250ms)}", ""},
		{".a{transition-duration:var(--duration-normal, 400ms)}", "1:24"},
		{".a{border-width:var(--stroke-thin, 1px)}", ""},
		{".a{border-width:var(--stroke-thin, 2px)}", "1:17"},
		{".a{color:var(--color-text, #18181B)}", ""},
		{".a{padding:var(--spacing-lg, var(--spacing-md))}", ""},
		{".a{padding:var(--spacing-lg, var(--spacing-md, 8px))}", ""},
		{".a{padding:var(--spacing-lg, clamp(4px, 2vw, 8px))}", ""},
		{".a{padding:var(--spacing-lg, min(8px, 2vw))}", ""},
	})
	ds := Check("t.style.css", ".a{padding:var(--spacing-xxl, 8px)}", KindScoped, defaultTokens(t))
	if !hasRule(ds, RuleUnknownThemeToken) || hasRule(ds, RuleFallbackDrift) {
		t.Errorf("unknown name with fallback should be GOFASTR1806 only, got %s", joinDiags(ds))
	}
}

func TestCheckKitClassAndAttributeSelectors(t *testing.T) {
	checkExact(t, KindScoped, []cssCase{
		{".card .fui-card__body { gap: 0; }", "1:7 error GOFASTR1810"},
		{".a .fui-sidebar__item { color: red; }", "1:4 error GOFASTR1810"},
		{".a [data-cui-scope=\"x\"] { color: red; }", "1:4 error GOFASTR1810"},
		{".column[data-drop-over] { outline: red; }", ""},
		{".a{content:\".fui-card__body\"}", ""},
	})
}

func TestCheckRawMediaWidths(t *testing.T) {
	checkCases(t, RuleRawMediaWidth, []cssCase{
		{"@media (min-width: 900px) { .a { color: red; } }", "1:20 error GOFASTR1812 900px is not a theme breakpoint"},
		{"@media (max-width: 900px) { .a { color: red; } }", "1:20"},
		{"@media screen and (min-width: 768px) { .a { color: red; } }", "1:31 error GOFASTR1812 768px is the md breakpoint; use (--above-md) so the theme can move it"},
		{"@media (--above-md) { .a { color: red; } }", ""},
		{"@container (min-width: 26rem) { .a { color: red; } }", ""},
		{"@media (hover: hover) { .a { color: red; } }", ""},
		{"@media (aspect-ratio: 16/9) { .a { color: red; } }", ""},
		{"@media (width >= 900px) { .a { color: red; } }", "1:18"},
		{"@media (900px >= width) { .a { color: red; } }", "1:9 error GOFASTR1812"},
		{"@media (768px <= min-width) { .a { color: red; } }", "1:9 error GOFASTR1812 768px is the md breakpoint"},
	})
}

func TestCheckAnimationReducedMotion(t *testing.T) {
	checkExact(t, KindScoped, []cssCase{
		{":scope.fresh { animation: settle var(--duration-slow) 1; }\n@media (--reduced-motion) { :scope.fresh { animation: none; } }\n", ""},
		{".pulse { animation: pulse 1s infinite; }", "1:10 warn GOFASTR1813 animation with no @media (--reduced-motion) block"},
		{".a { animation: none; }", ""},
		{".a { animation-name: pulse; }", "1:6 warn GOFASTR1813"},
	})
}

func TestCheckAppSheetRules(t *testing.T) {
	if ds := Check("t.style.css", "h2 { color: red; }\n.a { --x: 1; }", KindScoped, defaultTokens(t)); len(ds) != 0 {
		t.Fatalf("scoped sheets may select elements and declare custom properties: %s", joinDiags(ds))
	}
	checkExact(t, KindApp, []cssCase{
		{"p { color: red; }", "1:1 error GOFASTR1819"},
		{"h2.title { color: red; }", "1:1 error GOFASTR1819"},
		{":scope { color: red; }", "1:1 error GOFASTR1819"},
		{".a, p { color: red; }", "1:5 error GOFASTR1819"},
		{".priority.level--urgent { color: red; }", ""},
		{".a { --accent: #B91C1C; }", "1:6 error GOFASTR1819"},
	})
}

func TestCheckTokenCustomProperty(t *testing.T) {
	tok := defaultTokens(t)
	ds := Check("t.style.css", ".a { --color-primary: #000; }", KindScoped, tok)
	if len(ds) == 0 || ds[0].Rule != RuleTokenCustomProperty || !strings.HasPrefix(ds[0].String(), "1:6 error GOFASTR1820 --color-primary is a theme token") {
		t.Fatalf("want 1820, got %s", joinDiags(ds))
	}
	if ds := Check("t.style.css", ".a { --accent: #B91C1C; }", KindScoped, tok); len(ds) != 0 {
		t.Fatalf("unexpected %s", joinDiags(ds))
	}
	ds = Check("t.style.css", ".a { --color-primary: #000; }", KindApp, tok)
	if countRule(ds, RuleTokenCustomProperty) != 1 || countRule(ds, RuleAppSheetSelector) != 1 {
		t.Fatalf("want 1820+1819, got %s", joinDiags(ds))
	}
}

func TestCheckParseErrorsSurface(t *testing.T) {
	ds := Check("t.style.css", ".a { color: red", KindScoped, defaultTokens(t))
	if len(ds) == 0 || ds[len(ds)-1].Rule != RuleParseError {
		t.Fatalf("want a parse error, got %s", joinDiags(ds))
	}
	for _, d := range ds {
		if d.Severity != SeverityError {
			t.Errorf("parse diagnostic not an error: %s", d)
		}
	}
	_ = fmt.Sprint(ds)
}

func TestCheckAppSheetExemptsKeyframeSelectors(t *testing.T) {
	ds := Check("t.style.css", ".a { animation: spin 1s; }\n@keyframes spin { to { rotate: 1turn; } 50% { opacity: .5; } }\n", KindApp, defaultTokens(t))
	if hasRuleContaining(ds, RuleAppSheetSelector, "to is not") || hasRuleContaining(ds, RuleAppSheetSelector, "50%") {
		t.Fatalf("keyframe selector flagged: %s", joinDiags(ds))
	}
	if !hasRule(ds, RuleAnimationWithoutReducedMotion) {
		t.Errorf("1813 should still fire for the animation: %s", joinDiags(ds))
	}
}

func TestCheckAppSheetSubjectMessageAsWritten(t *testing.T) {
	tok := defaultTokens(t)
	ds := Check("t.style.css", ":scope { color: red; }", KindApp, tok)
	if len(ds) != 1 || ds[0].Rule != RuleAppSheetSelector || !strings.Contains(ds[0].Message, "app sheet: :scope ") || !strings.Contains(ds[0].Message, "the app owner has no root element; its scope is :root") {
		t.Fatalf("diags: %s", joinDiags(ds))
	}
	if ds = Check("t.style.css", ":scope.fresh { color: red; }", KindApp, tok); len(ds) != 1 || !strings.Contains(ds[0].Message, ":scope.fresh") {
		t.Fatalf("compound subject mangled: %s", joinDiags(ds))
	}
	if ds = Check("t.style.css", "p { color: red; }", KindApp, tok); len(ds) != 1 || !strings.Contains(ds[0].Message, "p is not a class selector") {
		t.Fatalf("element message changed: %s", joinDiags(ds))
	}
}

func TestCheckRawMediaWidthRemEmMatchesBreakpoint(t *testing.T) {
	tok := defaultTokens(t)
	ds := Check("t.style.css", "@media (min-width: 48rem) { .a { color: red; } }", KindScoped, tok)
	if len(ds) != 1 || ds[0].Rule != RuleRawMediaWidth || !strings.Contains(ds[0].Message, "48rem is 768px, the md breakpoint; use (--above-md)") {
		t.Fatalf("diags: %s", joinDiags(ds))
	}
	if ds = Check("t.style.css", "@media (min-width: 50rem) { .a { color: red; } }", KindScoped, tok); len(ds) != 1 || !strings.Contains(ds[0].Message, "50rem is not a theme breakpoint") {
		t.Fatalf("non-matching rem: %s", joinDiags(ds))
	}
	if ds = Check("t.style.css", "@media (min-width: 60rem) { .a { color: red; } }", KindScoped, tok); !strings.Contains(ds[0].Message, "(--above-md)") || !strings.Contains(ds[0].Message, "(--above-lg)") {
		t.Fatalf("bracketing message for rem: %s", joinDiags(ds))
	}
}

func TestCheckStatementAtRule(t *testing.T) {
	tok := defaultTokens(t)
	for _, tc := range []struct {
		src  string
		kind Kind
		want string
	}{
		{"@import url(fonts.css);\n.a{order:1}", KindScoped, "1:1"},
		{".a{order:1}\n@charset \"utf-8\";", KindScoped, "2:1"},
		{"@namespace svg url(http://www.w3.org/2000/svg);", KindApp, "1:1"},
		{"@IMPORT \"x.css\";", KindApp, "1:1"},
		{"@layer base, overrides;\n.a{order:1}", KindScoped, ""},
		{"@media (--above-md){.a{order:1}}", KindScoped, ""},
		{"@supports (display:grid){.a{order:1}}", KindScoped, ""},
		{"@container (min-width: 30rem){.a{order:1}}", KindScoped, ""},
	} {
		ds := Check("t.style.css", tc.src, tc.kind, tok)
		if tc.want == "" {
			if hasRule(ds, RuleStatementAtRule) {
				t.Errorf("%q: unexpected %s", tc.src, joinDiags(ds))
			}
			continue
		}
		if countRule(ds, RuleStatementAtRule) != 1 || !hasRulePrefix(ds, RuleStatementAtRule, tc.want+" error ") {
			t.Errorf("%q: want one %s at %s, got %s", tc.src, RuleStatementAtRule, tc.want, joinDiags(ds))
		}
	}
}

func TestCheckEscapedCustomProperty(t *testing.T) {
	tok := defaultTokens(t)
	if ds := Check("t.style.css", `.a { --\63 olor-primary: #000; }`, KindScoped, tok); len(ds) == 0 || ds[0].Rule != RuleTokenCustomProperty {
		t.Fatalf("escaped token redeclaration: want 1820, got %s", joinDiags(ds))
	}
	for _, src := range []string{
		`.b { color: var(--\63 olor-primary); }`,
		`.c { --\66 oo: 1px; margin: var(--foo); }`,
		"@property \\2d-foo { syntax: \"<length>\"; }\n.d { margin: var(--foo); }",
	} {
		if ds := Check("t.style.css", src, KindScoped, tok); len(ds) != 0 {
			t.Fatalf("%s: unexpected %s", src, joinDiags(ds))
		}
	}
}

func TestCheckEscapedPropertyName(t *testing.T) {
	checkExact(t, KindScoped, []cssCase{
		{`.p { \61 nimation: pulse 1s infinite; }`, "1:6 warn GOFASTR1813"},
		{`.p { ANIMATION: pulse 1s infinite; }`, "1:6 warn GOFASTR1813"},
		{`.p { Animation-Name: pulse; }`, "1:6 warn GOFASTR1813"},
		{`.a { \70 adding: 16px; }`, "1:18 error GOFASTR1807 16px is --spacing-lg"},
		{`.a { PADDING: 16px; }`, "1:15 error GOFASTR1807 16px is --spacing-lg"},
	})
}

func kitSelectorHits(t *testing.T, sel string) int {
	t.Helper()
	return countRule(Check("x.style.css", sel+" { display: block; }", KindScoped, defaultTokens(t)), RuleKitClassSelector)
}

func TestKitClassBarUnderEveryPrefix(t *testing.T) {
	for _, sel := range []string{".fui-panel", ".cui-hidden", ".card .cui-dropdown", ".hui-tabs__list"} {
		if kitSelectorHits(t, sel) == 0 {
			t.Errorf("%s: no GOFASTR1810", sel)
		}
	}
	if kitSelectorHits(t, ".cuisine") != 0 {
		t.Error(".cuisine reported as a kit class")
	}
}

func TestRuntimeOwnedVarPrefixIsClean(t *testing.T) {
	src := ".panel { translate: var(--hui-panel-shift); }\n.drawer { translate: var(--cui-drawer-shift); }\n"
	if hasRule(Check("x.style.css", src, KindScoped, defaultTokens(t)), RuleUnknownThemeToken) {
		t.Error("runtime-owned prefix reported")
	}
}

func TestSelectorCommentsCannotHideKitClass(t *testing.T) {
	for _, sel := range []string{".a/**/.fui-card", "./**/fui-card"} {
		if kitSelectorHits(t, sel) == 0 {
			t.Errorf("%s: kit class not diagnosed", sel)
		}
	}
}

func TestKitClassReachedByAttrOrEscape(t *testing.T) {
	for _, sel := range []string{
		`.col [class~="fui-card-header"]`, `.col [class~=fui-card-header]`, `.col [class^="fui-"]`,
		`.col [class^="fui"]`, `.col [class|="hui"]`, `.col [class*="cui-"]`, `.col [class*="ui-"]`,
		`.col [class="x fui-card"]`, `.col [CLASS~="fui-card"]`, `.col [cl\61ss~="fui-card"]`,
		`.col [class~="FUI-card" i]`, `.col [class~="\66 ui-card"]`, `.col .\66 ui-card-header`,
		`.col .\66ui-card-header`, `.col .f\ui-card`, `.col [DATA-CUI-scope]`, `.col [data-\63 ui-scope]`,
	} {
		if kitSelectorHits(t, sel) != 1 {
			t.Errorf("%s: want one GOFASTR1810", sel)
		}
	}
}

func TestAppClassAttrAndEscapePass(t *testing.T) {
	for _, sel := range []string{
		`.col [class~="my-card"]`, `.col [class^="card"]`, `.col [class*="card"]`, `.col [class*="-"]`,
		`.col [class~="my-fui-thing"]`, `.col [class~="FUI-card"]`, `.col [class]`,
		`.col [title~="fui-card"]`, `.my-fui-thing`, `.col .\63 ard`, `.col .a\:b`,
	} {
		if n := kitSelectorHits(t, sel); n != 0 {
			t.Errorf("%s: %d GOFASTR1810, want none", sel, n)
		}
	}
}

func kitRootLines(t *testing.T, css string, roots ...KitRoot) []int {
	t.Helper()
	var lines []int
	for _, d := range CheckKitRoots(mustParse(t, css), roots) {
		if d.Rule != RuleKitRootStyle || d.Severity != SeverityError {
			t.Errorf("unexpected diagnostic %v", d)
		}
		lines = append(lines, d.Line)
	}
	return lines
}

func TestKitRootsSubjectOnly(t *testing.T) {
	css := ".column { margin: 0; padding: 1px; }\n" +
		".column .count { color: red; }\n" +
		".column:hover { color: red; }\n" +
		".lane { color: red; }\n" +
		"@media (--above-md) { .column { background: red; } }\n" +
		"@keyframes spin { to { rotate: 1turn; } }\n" +
		".column { & .x { color: red; } &:focus { outline: 0; } }\n"
	if got := kitRootLines(t, css, KitRoot{Class: "column", Via: "test"}); !slices.Equal(got, []int{1, 3, 5, 7}) {
		t.Errorf("lines = %v, want [1 3 5 7]", got)
	}
}

func TestKitRootsScope(t *testing.T) {
	css := ":scope { display: grid; color: red; }\n.column { color: red; }\n"
	if got := kitRootLines(t, css, KitRoot{Scope: true, Via: "test"}); !slices.Equal(got, []int{1}) {
		t.Errorf("lines = %v, want [1]", got)
	}
	if got := kitRootLines(t, css); len(got) != 0 {
		t.Errorf("no roots, want no findings; got %v", got)
	}
}

func TestPlacementPropertyList(t *testing.T) {
	for _, p := range []string{"grid-area", "grid-column-start", "margin-inline", "min-width", "max-block-size", "inset-inline", "z-index", "display", "Order"} {
		if !IsPlacementProperty(p) {
			t.Errorf("%s should be placement", p)
		}
	}
	for _, p := range []string{"padding", "color", "min-content", "max-lines", "--ui-card-padding", "border", "gap"} {
		if IsPlacementProperty(p) {
			t.Errorf("%s should not be placement", p)
		}
	}
}

func TestSuppressedHonoursMarkers(t *testing.T) {
	src := `.a {
  /* gofastr:allow(GOFASTR1806) the embed host sets --host-ink */
  color: var(--host-ink);
  background: var(--host-bg); /* gofastr:allow(GOFASTR1806) set by the embed host */
  border-color: var(--host-line);
  /* gofastr:allow(GOFASTR1806) */
  outline-color: var(--host-ring);
  /* gofastr:allow(GOFASTR1807) wrong rule */
  fill: var(--host-fill);
}
`
	kept := map[string]bool{}
	for _, d := range Check("t.style.css", src, KindScoped, defaultTokens(t)) {
		if d.Rule == RuleUnknownThemeToken && !Suppressed(src, d) {
			kept[strings.Fields(d.Message)[0]] = true
		}
	}
	for name, want := range map[string]bool{"--host-ink": false, "--host-bg": false, "--host-line": true, "--host-ring": true, "--host-fill": true} {
		if kept[name] != want {
			t.Errorf("%s kept = %v, want %v (kept: %v)", name, kept[name], want, kept)
		}
	}
}

func repeatedLiteralFindings(sheets []SheetSource, tokens map[string]string) []FileDiagnostic {
	var out []FileDiagnostic
	for _, r := range RepeatedLiteralsIn(sheets, tokens) {
		out = append(out, r.FileDiagnostic())
	}
	return out
}

func joinFileDiags(ds []FileDiagnostic) string {
	lines := make([]string, len(ds))
	for i, d := range ds {
		lines[i] = d.File + ": " + d.Diag.Message
	}
	return strings.Join(lines, "\n")
}

func TestRepeatedLiterals(t *testing.T) {
	sheets := []SheetSource{
		{File: "a/board.style.css", Src: ".x { color: #0F766E; max-width: 37rem; padding: 10px; }"},
		{File: "b/card.style.css", Src: ".y { background: #0f766e; width: 37rem; }\n.z { padding: 10px; }"},
		{File: "c/note.style.css", Src: ".w { color: #4F46E5; border-radius: 3px; }"},
		{File: "c/tag.style.css", Src: ".v { border-radius: 3px; }"},
	}
	got := repeatedLiteralFindings(sheets, map[string]string{"color-primary": "#4F46E5"})
	joined := joinFileDiags(got)
	for _, want := range []string{
		"a/board.style.css: #0F766E is also written in b/card.style.css",
		"b/card.style.css: #0f766e is also written in a/board.style.css",
		"a/board.style.css: 37rem is also written in b/card.style.css",
		"a/board.style.css: 10px is also written in b/card.style.css",
		"c/note.style.css: 3px is also written in c/tag.style.css",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "#4F46E5") {
		t.Errorf("token literal should be 1807, not 1822:\n%s", joined)
	}
	for _, d := range got {
		if d.Diag.Severity != SeverityWarning || d.Diag.Rule != RuleRepeatedLiteral {
			t.Errorf("want warn %s, got %s %s", RuleRepeatedLiteral, d.Diag.Severity, d.Diag.Rule)
		}
	}
}

func TestRepeatedLiteralsSkipEquivalentNumber(t *testing.T) {
	sheets := []SheetSource{{File: "a.style.css", Src: ".a { opacity: 0.60; }"}, {File: "b.style.css", Src: ".b { opacity: 0.60; }"}}
	tokens := map[string]string{"opacity-muted": "0.6"}
	if ds := Check(sheets[0].File, sheets[0].Src, KindScoped, tokens); len(ds) != 1 || ds[0].Rule != RuleHardcodedTokenValue {
		t.Fatalf("want GOFASTR1807, got %v", ds)
	}
	if got := RepeatedLiteralsIn(sheets, tokens); len(got) != 0 {
		t.Errorf("GOFASTR1807 already covers this value, got %v", got)
	}
}

func TestSuppressedUsesSharedMarkerGrammarAndScope(t *testing.T) {
	for _, tc := range []struct {
		name, src string
		line      int
		want      bool
	}{
		{"space-separated rules", "/* gofastr:allow(GOFASTR1811 GOFASTR1806) legacy */\n.a{}", 2, true},
		{"separator without reason", "/* gofastr:allow(GOFASTR1806) --: */\n.a{}", 2, false},
		{"standalone spans blank lines", "\ufeff/* gofastr:allow(GOFASTR1806) legacy */\n\n.a{}", 3, true},
		{"multiline with code on last line", "/* gofastr:allow(GOFASTR1806) legacy\n*/ .a{}", 2, false},
		{"file scope", "/* gofastr:allow-file(GOFASTR1806) legacy */\n.a{}\n.b{}", 3, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Suppressed(tc.src, Diagnostic{Rule: RuleUnknownThemeToken, Line: tc.line}); got != tc.want {
				t.Errorf("Suppressed at line %d = %t, want %t", tc.line, got, tc.want)
			}
		})
	}
}

func TestStandaloneWaiverSkipsCSSComments(t *testing.T) {
	const src = "\ufeff/* gofastr:allow(GOFASTR1806) legacy */\n\n/* explanation\ncontinued */ .a { color: var(--color-unknown); }\n.b { color: var(--color-other); }"
	ds := Check("panel.style.css", src, KindScoped, nil)
	if len(ds) != 2 || !Suppressed(src, ds[0]) || Suppressed(src, ds[1]) {
		t.Fatalf("want only first CSS code line waived, got %v", ds)
	}
}

func TestRepeatedLiteralsEscapedName(t *testing.T) {
	sheets := []SheetSource{
		{File: "a/x.style.css", Src: `.x { \70 adding: 10px; }`},
		{File: "b/y.style.css", Src: ".y { PADDING: 10px; }"},
	}
	if got := repeatedLiteralFindings(sheets, nil); len(got) != 2 {
		t.Fatalf("want both sheets named for 10px, got %d: %v", len(got), got)
	}
}

func TestRepeatedStructuralValuesPass(t *testing.T) {
	sheets := []SheetSource{
		{File: "a/x.style.css", Src: ".l { margin: 0; padding: 0 0; inline-size: 100%; block-size: 1px; min-block-size: 100svh; max-block-size: 100dvh; height: 100vh; z-index: -1; }\n.m { z-index: 5; margin: 0 1px; }"},
		{File: "b/y.style.css", Src: ".l { margin: 0px; padding: 0; inline-size: 100%; block-size: 1px; min-block-size: 100svh; max-block-size: 100dvh; height: 100vh; z-index: -1; }\n.m { z-index: 5; margin: 0 1px; }"},
	}
	var msgs []string
	for _, d := range repeatedLiteralFindings(sheets, nil) {
		msgs = append(msgs, d.Diag.Message)
	}
	joined := "\n" + strings.Join(msgs, "\n")
	for _, quiet := range []string{"0 is also", "0px is also", "0 0 is also", "100% is also", "100svh is also", "100dvh is also", "100vh is also", "-1 is also"} {
		if strings.Contains(joined, "\n"+quiet) {
			t.Errorf("structural value reported (%q):\n%s", quiet, joined)
		}
	}
	for _, loud := range []string{"5 is also", "0 1px is also", "1px is also"} {
		if !strings.Contains(joined, "\n"+loud) {
			t.Errorf("missing %q in\n%s", loud, joined)
		}
	}
}

func TestCheckTokenFiles(t *testing.T) {
	builtins := map[string]string{"color-primary": "#4F46E5"}
	files := []SheetSource{
		{File: "a/acme.tokens.css", Src: "@property --color-primary { syntax: \"<color>\"; inherits: true; initial-value: #000; }\n@property --size-rail { syntax: \"<length>\"; inherits: true; initial-value: 18rem; }"},
		{File: "b/more.tokens.css", Src: "@property --size-rail { syntax: \"<length>\"; inherits: true; initial-value: 20rem; }\n@property --color-ink { syntax: \"<color>\"; inherits: true; initial-value: #111; }\n@media (--dark) { :root { --color-ink: #eee; } }"},
	}
	_, tokens, diags := CheckTokenFiles(files, builtins)
	joined := joinFileDiags(diags)
	for _, want := range []string{
		"a/acme.tokens.css: --color-primary is a built-in theme token",
		"b/more.tokens.css: --size-rail is already declared in a/acme.tokens.css",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in\n%s", want, joined)
		}
	}
	m := CheckTokens(builtins, tokens)
	if m["size-rail"] != "18rem" || m["color-ink"] != "#111" || m["dark.color-ink"] != "#eee" || m["color-primary"] != "#4F46E5" {
		t.Errorf("check map = %v", m)
	}
}
