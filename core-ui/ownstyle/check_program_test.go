package ownstyle

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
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
		{"width: 768px", "768px is a raw width; no custom medium expresses equality", "--above-"},
		{"width < 767.98px", "767.98px is the upper limit of (--below-md); use (--below-md) if you mean at or below that limit", "--above-"},
		{"min-width: 50vw", "50vw is not a theme breakpoint", "; use"},
		{"min-width: 100px", "100px is not a theme breakpoint; use (--above-sm) 640px", " or "},
		{"min-width: 5000px", "5000px is not a theme breakpoint; use (--above-2xl) 1536px", " or "},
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
		`.col [*|class~="fui-card"]`, `.col [svg|class~="fui-card"]`,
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
		`.col []`, `.col [class~=5]`, `.col [class~=""]`,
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

type goldenCase struct {
	file string
	name string
	kind Kind
}

var goldenCases = []goldenCase{
	{"review.style.css", "review", KindScoped},
	{"board.style.css", "board", KindScoped},
	{"issuecard.style.css", "issuecard", KindScoped},
	{"app.style.css", "app", KindApp},
	{"nested.style.css", "nested", KindScoped},
}

var reMediaCustom = regexp.MustCompile(`@media[^{]*--`)

func mustCompile(t *testing.T, src, name string, kind Kind, tokens map[string]string) string {
	t.Helper()
	if tokens == nil {
		tokens = defaultTokens(t)
	}
	out, err := Compile(mustParse(t, src), name, kind, tokens)
	if err != nil {
		t.Fatalf("%q: compile: %v", src, err)
	}
	return out
}

func compileFile(t *testing.T, tc goldenCase, tokens map[string]string) string {
	t.Helper()
	src, err := os.ReadFile("testdata/" + tc.file)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return mustCompile(t, string(src), tc.name, tc.kind, tokens)
}

func TestCompileDarkNestedMediaDeclarations(t *testing.T) {
	for _, tc := range []struct{ name, query string }{
		{"non-dark query", "(--above-md)"},
		{"second dark query with width", "(--dark) and (--above-md)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := mustCompile(t, ".a { @media (--dark) { @media "+tc.query+" { color: inherit; } } }", "card", KindScoped, nil)
			const want = ".a{@media (min-width: 768px){color:inherit}}"
			if strings.Count(got, want) != 2 || strings.Count(got, "color:inherit") != 2 {
				t.Errorf("want the width-gated declaration once in each dark branch, got %q", got)
			}
		})
	}
}

func TestCompileCaseVariantAnimationProperties(t *testing.T) {
	got := mustCompile(t, "@keyframes spin { to { opacity: 0; } }\n.a { Animation-Name: spin; ANIMATION: 1s spin; }", "card", KindScoped, nil)
	for _, want := range []string{"@keyframes card-spin", "Animation-Name:card-spin", "ANIMATION:1s card-spin"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
}

func TestCompileCustomMediaInteriorTrivia(t *testing.T) {
	got := mustCompile(t, "@media ( /* breakpoint */ --above-md ) and (orientation: landscape) { .a { color: inherit; } }", "card", KindScoped, nil)
	if !strings.Contains(got, "@media (min-width: 768px) and (orientation: landscape)") {
		t.Errorf("want breakpoint and raw media query in %q", got)
	}
}

func TestCompileCommentsDoNotSupplyMathWhitespace(t *testing.T) {
	for _, expr := range []string{"1px/*c*/+ 2px", "1px +/*c*/2px", "1px/*c*/- 2px", "1px -/*c*/2px"} {
		out := mustCompile(t, ".a{width:calc("+expr+")}", "math", KindScoped, nil)
		if want := "calc(" + strings.ReplaceAll(expr, "/*c*/", "/**/") + ")"; !strings.Contains(out, want) {
			t.Errorf("invalid math %q lost its comment-only boundary: %s", expr, out)
		}
	}
}

func TestCompileGoldens(t *testing.T) {
	tokens := defaultTokens(t)
	for _, tc := range goldenCases {
		t.Run(tc.file, func(t *testing.T) {
			got := compileFile(t, tc, tokens)
			want, err := os.ReadFile("testdata/" + tc.file + ".golden")
			if err != nil {
				t.Fatalf("read golden: %v", err)
			}
			if got != strings.TrimRight(string(want), "\n") {
				t.Fatalf("compiled output differs from golden.\n--- golden ---\n%s\n--- got ---\n%s", want, got)
			}
		})
	}
}

func TestCompileCustomMediaFollowTheme(t *testing.T) {
	tok := defaultTokens(t)
	tok["breakpoint-md"] = "800px"
	got := compileFile(t, goldenCase{"board.style.css", "board", KindScoped}, tok)
	if !strings.Contains(got, "@media (min-width: 800px)") || strings.Contains(got, "768px") {
		t.Fatalf("expected md query to follow theme:\n%s", got)
	}
}

func TestCompileBelowCustomMedia(t *testing.T) {
	out := mustCompile(t, "@media (--below-md) { .a { color: red; } }", "x", KindScoped, nil)
	want := `@scope ([data-cui-scope="x"]) to (:scope [data-cui-scope]>*,[data-cui-internal]){@media (max-width: 767.98px){.a{color:red}}}`
	if out != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
}

func TestCompileCombinesCustomMediaWithRawFeatures(t *testing.T) {
	out := mustCompile(t, "@media (--above-md) and (hover: hover) { .a { color: red; } }", "x", KindScoped, nil)
	if !strings.Contains(out, "@media (min-width: 768px) and (hover: hover){.a{color:red}}") {
		t.Fatalf("combined query wrong:\n%s", out)
	}
}

func TestCompileUnknownCustomMediaIsError(t *testing.T) {
	tok := defaultTokens(t)
	for _, q := range []string{"--above-3xl", "--below-foo", "--nope"} {
		sheet, _ := Parse("@media (" + q + ") { .a { color: red; } }")
		if _, err := Compile(sheet, "x", KindScoped, tok); err == nil || !strings.Contains(err.Error(), "unknown custom media") {
			t.Fatalf("%s: want unknown custom media error, got %v", q, err)
		}
	}
}

func TestCompileInvalidName(t *testing.T) {
	sheet, _ := Parse(".a{color:red}")
	tok := defaultTokens(t)
	for _, name := range []string{"", "Board", "ui-card", "a/b", strings.Repeat("a", 65)} {
		if _, err := Compile(sheet, name, KindScoped, tok); err == nil {
			t.Errorf("name %q accepted", name)
		}
	}
}

func TestCompileKeyframesRenamedAndReferencesRewritten(t *testing.T) {
	src := ".fresh { animation: settle var(--duration-slow) var(--easing-ease-out) 1; }\n@keyframes settle { from { background: red; } }\n.other { animation-name: settle; }\n"
	out := mustCompile(t, src, "issuecard", KindScoped, nil)
	for _, want := range []string{"animation:issuecard-settle ", "animation-name:issuecard-settle", "@keyframes issuecard-settle{from{background:red}}"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Index(out, "@keyframes") < strings.LastIndex(out, "@scope") {
		t.Fatalf("keyframes not after last @scope block:\n%s", out)
	}
}

func TestCompileDarkSplit(t *testing.T) {
	out := mustCompile(t, "@media (--dark) { .column { background: var(--color-surface); } }", "board", KindScoped, nil)
	wantAttr := `@scope ([data-color-scheme="dark"]) to ([data-color-scheme="light"]){@scope ([data-cui-scope="board"],:scope[data-cui-scope="board"]) to ([data-color-scheme="light"],:scope [data-cui-scope]>*,[data-cui-internal]){.column{background:var(--color-surface)}}}`
	wantMedia := `@media (prefers-color-scheme: dark){@scope (:root:not([data-color-scheme="light"])) to ([data-color-scheme="light"]){@scope ([data-cui-scope="board"],:scope[data-cui-scope="board"]) to ([data-color-scheme="light"],:scope [data-cui-scope]>*,[data-cui-internal]){.column{background:var(--color-surface)}}}}`
	if !strings.Contains(out, wantAttr) || !strings.Contains(out, wantMedia) || strings.Contains(out, `to (:scope [data-cui-scope]>*,[data-cui-internal]){}`) {
		t.Fatalf("dark split wrong:\n%s", out)
	}
}

func TestCompileDarkSplitAppRoots(t *testing.T) {
	out := mustCompile(t, "@media (--dark) { .a { color: red; } }", "app", KindApp, nil)
	if !strings.Contains(out, `@scope ([data-color-scheme="dark"]) to ([data-color-scheme="light"],[data-cui-internal]){.a{color:red}}`) ||
		!strings.Contains(out, `@scope (:root:not([data-color-scheme="light"])) to ([data-color-scheme="light"],[data-cui-internal]){.a{color:red}}`) {
		t.Fatalf("app dark variants missing:\n%s", out)
	}
}

func TestCompileAppWrap(t *testing.T) {
	out := mustCompile(t, ".figure { letter-spacing: -0.01em; }", "app", KindApp, nil)
	if want := `@scope (:root) to ([data-cui-internal]){.figure{letter-spacing:-0.01em}}`; out != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
}

func TestCompileMinifySeparators(t *testing.T) {
	tok := defaultTokens(t)
	for _, tc := range []struct{ src, want string }{
		{".a{width:calc(100% - 2px)}", `.a{width:calc(100% - 2px)}`},
		{".a{width:calc(var(--size-page-width) + 2 * var(--size-page-gutter))}", `.a{width:calc(var(--size-page-width) + 2*var(--size-page-gutter))}`},
		{".a{inset:calc(var(--size-header-height) - 1px) 0 0}", `.a{inset:calc(var(--size-header-height) - 1px) 0 0}`},
		{".a{margin:calc(-1 * var(--spacing-sm)) calc(2px + (var(--spacing-sm)))}", `.a{margin:calc(-1*var(--spacing-sm)) calc(2px + (var(--spacing-sm)))}`},
		{".column.over-limit .count{color:red}", `.column.over-limit .count{color:red}`},
		{".a{grid-template-areas:\"x\" \"y\"}", `.a{grid-template-areas:"x" "y"}`},
		{".a{transition:box-shadow var(--duration-fast) var(--easing-ease-out)}", `.a{transition:box-shadow var(--duration-fast) var(--easing-ease-out)}`},
		{".a{background:color-mix(in srgb, var(--color-primary) 14%, var(--color-surface))}", `.a{background:color-mix(in srgb,var(--color-primary) 14%,var(--color-surface))}`},
		{"h2{font:600 var(--text-sm)/1.3 var(--font-heading)}", `h2{font:600 var(--text-sm)/1.3 var(--font-heading)}`},
		{".a{ /* c */ color:red /* d */ ; }", ".a{color:red}"},
		{".a{color:red !important}", ".a{color:red!important}"},
		{".a{--x:  1   2 }", ".a{--x:1   2}"},
	} {
		out := mustCompile(t, tc.src, "x", KindScoped, tok)
		want := `@scope ([data-cui-scope="x"]) to (:scope [data-cui-scope]>*,[data-cui-internal]){` + tc.want + `}`
		if out != want {
			t.Errorf("%q:\n got %s\nwant %s", tc.src, out, want)
		}
	}
}

func TestCompileDoesNotMutateSheet(t *testing.T) {
	sheet, _ := Parse(".a { animation: spin 1s; } @keyframes spin { to { opacity: 1; } }")
	tok := defaultTokens(t)
	var out string
	for range 3 {
		var err error
		if out, err = Compile(sheet, "x", KindScoped, tok); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Contains(out, "x-x-") || strings.Contains(out, "spin-spin") || !strings.Contains(out, "animation:x-spin") {
		t.Fatalf("compile mutated parsed sheet: %s", out)
	}
}

func TestCompileEmptySheet(t *testing.T) {
	if out := mustCompile(t, "/* only a comment */", "x", KindScoped, nil); out != "" {
		t.Fatalf("empty sheet compiled to %q", out)
	}
}

func TestCompileNestedRulesKeepDeclTerminators(t *testing.T) {
	out := mustCompile(t, ".a { color: var(--color-text); &:hover { color: var(--color-primary); } .b & { color: var(--color-text); } }", "x", KindScoped, nil)
	want := `@scope ([data-cui-scope="x"]) to (:scope [data-cui-scope]>*,[data-cui-internal]){.a{color:var(--color-text);&:hover{color:var(--color-primary)}.b &{color:var(--color-text)}}}`
	if out != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
	sheet, _ := Parse(".a { color: red; .b { color: blue; } padding: 0 }")
	out, _ = Compile(sheet, "x", KindScoped, defaultTokens(t))
	if !strings.Contains(out, "{.a{color:red;padding:0;.b{color:blue}}}") {
		t.Fatalf("terminator placement wrong:\n%s", out)
	}
}

func TestCompileDarkNestedInsideMediaLeavesNoJunk(t *testing.T) {
	out := mustCompile(t, "@media (--above-md) { @media (--dark) { .a { color: red; } } }", "x", KindScoped, nil)
	want := `@media (min-width: 768px){@scope ([data-color-scheme="dark"]) to ([data-color-scheme="light"]){@scope ([data-cui-scope="x"],:scope[data-cui-scope="x"]) to ([data-color-scheme="light"],:scope [data-cui-scope]>*,[data-cui-internal]){.a{color:red}}}}` +
		`@media (prefers-color-scheme: dark) and (min-width: 768px){@scope (:root:not([data-color-scheme="light"])) to ([data-color-scheme="light"]){@scope ([data-cui-scope="x"],:scope[data-cui-scope="x"]) to ([data-color-scheme="light"],:scope [data-cui-scope]>*,[data-cui-internal]){.a{color:red}}}}`
	if out != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
}

func TestCompileNoCustomMediaSurvives(t *testing.T) {
	tok := defaultTokens(t)
	for _, src := range []string{
		"@media (--above-md) { @media (--dark) { .a { color: red; } } }",
		"@media (--dark) { .a { color: red; } }",
		"@media (--reduced-motion) and (--above-lg) { .a { animation: none; } }",
		"@container (min-width: 26rem) { .a { color: red; } }",
	} {
		if out := mustCompile(t, src, "x", KindScoped, tok); reMediaCustom.MatchString(out) {
			t.Errorf("%q: custom media survived compilation:\n%s", src, out)
		}
	}
	for _, tc := range goldenCases {
		if got := compileFile(t, tc, tok); reMediaCustom.MatchString(got) {
			t.Errorf("%s: custom media survived compilation:\n%s", tc.file, got)
		}
	}
}

func TestCompileDarkNestedInStyleRule(t *testing.T) {
	tok := defaultTokens(t)
	attr := `@scope ([data-color-scheme="dark"]) to ([data-color-scheme="light"]){@scope ([data-cui-scope="x"],:scope[data-cui-scope="x"]) to ([data-color-scheme="light"],:scope [data-cui-scope]>*,[data-cui-internal])`
	mediaInner := `@scope (:root:not([data-color-scheme="light"])) to ([data-color-scheme="light"]){@scope ([data-cui-scope="x"],:scope[data-cui-scope="x"]) to ([data-color-scheme="light"],:scope [data-cui-scope]>*,[data-cui-internal])`

	out := mustCompile(t, ".a { @media (--dark) { color: var(--color-text); } }", "x", KindScoped, tok)
	if want := attr + "{.a{color:var(--color-text)}}}@media (prefers-color-scheme: dark){" + mediaInner + "{.a{color:var(--color-text)}}}}"; out != want {
		t.Fatalf("direct:\ngot  %s\nwant %s", out, want)
	}

	out = mustCompile(t, ".a { &:hover { @media (--dark) { color: var(--color-primary); } } }", "x", KindScoped, tok)
	if want := attr + "{.a{&:hover{color:var(--color-primary)}}}}@media (prefers-color-scheme: dark){" + mediaInner + "{.a{&:hover{color:var(--color-primary)}}}}}"; out != want {
		t.Fatalf("deeper:\ngot  %s\nwant %s", out, want)
	}

	out = mustCompile(t, ".a { color: var(--color-text); @media (--dark) { color: var(--color-primary); } }", "x", KindScoped, tok)
	if !strings.Contains(out, `{.a{color:var(--color-text)}}`) || !strings.Contains(out, attr+"{.a{color:var(--color-primary)}}}") {
		t.Fatalf("light/dark split wrong:\n%s", out)
	}

	out = mustCompile(t, ".a { @media (--dark) { .b { color: var(--color-text); } } }", "x", KindScoped, tok)
	if !strings.Contains(out, attr+"{.a{.b{color:var(--color-text)}}}}") {
		t.Fatalf("nested rule lost its parent:\n%s", out)
	}
}

func TestCompileTopLevelDarkWithDeclarationsIsError(t *testing.T) {
	if _, err := Compile(mustParse(t, "@media (--dark) { color: red; }"), "x", KindScoped, defaultTokens(t)); err == nil || !strings.Contains(err.Error(), "(--dark)") {
		t.Fatalf("want an error naming (--dark), got %v", err)
	}
}

func TestCompileNonEmptyRulesNeverVanish(t *testing.T) {
	tok := defaultTokens(t)
	for _, src := range []string{
		".a { @media (--dark) { color: var(--color-text); } }",
		".a { &:hover { @media (--dark) { color: var(--color-primary); } } }",
		".a { color: var(--color-text); @media (--dark) { color: var(--color-primary); } }",
		"@media (--dark) { .column { background: var(--color-surface); } }",
		"@media (--above-md) { @media (--dark) { .a { color: red; } } }",
		".a { animation: spin 1s; } @keyframes spin { to { opacity: 1; } }",
		".a { color: red; }",
	} {
		if out, err := Compile(mustParse(t, src), "x", KindScoped, tok); err == nil && out == "" {
			t.Errorf("%q compiled to the empty string", src)
		}
	}
	for _, tc := range goldenCases {
		if compileFile(t, tc, tok) == "" {
			t.Errorf("%s compiled to the empty string", tc.file)
		}
	}
}

func TestCompileDarkChainKeepsSelectorLists(t *testing.T) {
	tok := defaultTokens(t)
	attr := `@scope ([data-color-scheme="dark"]) to ([data-color-scheme="light"]){@scope ([data-cui-scope="x"],:scope[data-cui-scope="x"]) to ([data-color-scheme="light"],:scope [data-cui-scope]>*,[data-cui-internal])`
	for _, tc := range []struct{ src, want string }{
		{".a, .b { .c { @media (--dark) { color: var(--color-text); } } }", `{.a,.b{.c{color:var(--color-text)}}}}`},
		{".a, .b { .x & { @media (--dark) { color: var(--color-text); } } }", `{.a,.b{.x &{color:var(--color-text)}}}}`},
		{".a { .c, .d { @media (--dark) { color: var(--color-text); } } }", `{.a{.c,.d{color:var(--color-text)}}}}`},
		{".a { &.on, &:hover { @media (--dark) { color: var(--color-text); } } }", `{.a{&.on,&:hover{color:var(--color-text)}}}}`},
		{".a { @media (--above-md) { @media (--dark) { color: var(--color-text); } } }", `{.a{@media (min-width: 768px){color:var(--color-text)}}}}`},
		{".a { @media (--dark) { .b { @media (--dark) { color: var(--color-text); } } } }", `{.a{.b{color:var(--color-text)}}}}`},
	} {
		out := mustCompile(t, tc.src, "x", KindScoped, tok)
		if !strings.Contains(out, attr+tc.want) || reMediaCustom.MatchString(out) {
			t.Errorf("%q:\nwant body %s\ngot      %s", tc.src, attr+tc.want, out)
		}
	}
}

func TestCompileCommentKeepsTokensApart(t *testing.T) {
	tok := defaultTokens(t)
	for _, tc := range []struct{ src, want, not string }{
		{".a{margin:0/*c*/auto}", "margin:0 auto", "0auto"},
		{".fui/*c*/-card{color:red}", ".fui/**/-card", ".fui-card"},
		{"[data-cui/*c*/-rpc]{color:red}", "[data-cui/**/-rpc]", "[data-cui-rpc]"},
	} {
		out := mustCompile(t, tc.src, "x", KindScoped, tok)
		if !strings.Contains(out, tc.want) || strings.Contains(out, tc.not) {
			t.Errorf("%q: want %s without %s in:\n%s", tc.src, tc.want, tc.not, out)
		}
	}
}

func TestCompileKeyframeNameMatchingAKeyword(t *testing.T) {
	tok := defaultTokens(t)
	for _, tc := range []struct{ src, want string }{
		{".a { animation: linear 1s linear; } @keyframes linear { to { opacity: 1; } }", "animation:linear 1s x-linear"},
		{".a { animation: 1s linear linear; } @keyframes linear { to { opacity: 1; } }", "animation:1s linear x-linear"},
		{".a { animation: 1s linear; } @keyframes linear { to { opacity: 1; } }", "animation:1s linear"},
		{".a { animation: infinite 1s infinite; } @keyframes infinite { to { opacity: 1; } }", "animation:infinite 1s x-infinite"},
		{".a { animation: alternate 1s alternate; } @keyframes alternate { to { opacity: 1; } }", "animation:alternate 1s x-alternate"},
		{".a { animation: both 1s both; } @keyframes both { to { opacity: 1; } }", "animation:both 1s x-both"},
		{".a { animation: paused 1s paused; } @keyframes paused { to { opacity: 1; } }", "animation:paused 1s x-paused"},
		{".a { animation: cubic-bezier(0, 0, 1, 1) 1s ease; } @keyframes ease { to { opacity: 1; } }", "animation:cubic-bezier(0,0,1,1) 1s x-ease"},
		{".a { animation: linear 1s linear, 2s linear; } @keyframes linear { to { opacity: 1; } }", "animation:linear 1s x-linear,2s linear"},
		{".a { animation-name: linear, spin; } @keyframes linear { to { opacity: 1; } } @keyframes spin { to { opacity: 0; } }", "animation-name:x-linear,x-spin"},
	} {
		if out := mustCompile(t, tc.src, "x", KindScoped, tok); !strings.Contains(out, tc.want) {
			t.Errorf("%q:\n got %s\nwant %s", tc.src, out, tc.want)
		}
	}
}

func TestCompileSelectorCommentBoundaries(t *testing.T) {
	tok := defaultTokens(t)
	for _, tc := range []struct{ source, selector string }{
		{".a/**/.b", ".a.b"}, {".a /**/.b", ".a .b"}, {".a/**/ .b", ".a .b"},
		{".fui/**/-card", ".fui/**/-card"}, {"[data-cui/**/-rpc]", "[data-cui/**/-rpc]"},
		{"a/**/b", "a/**/b"}, {"[value=1/**/px]", "[value=1/**/px]"}, {"./**/a", ".a"},
	} {
		t.Run(tc.source, func(t *testing.T) {
			out := mustCompile(t, tc.source+"{color:red}", "comments", KindScoped, tok)
			if !strings.Contains(out, tc.selector+"{color:red}") {
				t.Fatalf("want selector %q; got %s", tc.selector, out)
			}
		})
	}
}

func TestContainerRefusesCustomMedia(t *testing.T) {
	tok := defaultTokens(t)
	for _, src := range []string{
		"@container (--above-md){.a{color:inherit}}",
		"@container card (--missing){.a{color:inherit}}",
		"@container ((--above-md) or (width > 10px)){.a{color:inherit}}",
		"@container style((--active)) and (--above-md){.a{color:inherit}}",
		"@container (--above-md) or style((--active)){.a{color:inherit}}",
		"@container style((--active)) and ((--below-md)){.a{color:inherit}}",
		".a{@media (--dark){@container (--below-md){color:inherit}}}",
	} {
		if _, err := Compile(mustParse(t, src), "demo", KindScoped, tok); err == nil || !strings.Contains(err.Error(), "custom media") {
			t.Errorf("Compile accepted custom media in @container: %v", err)
		}
		if !hasDiag(Check("demo.style.css", src, KindScoped, tok), "custom media") {
			t.Error("Check accepted custom media in @container")
		}
	}
	for _, src := range []string{
		"@container (min-width: 10px){.a{color:inherit}}",
		"@container style(--active: true){.a{color:inherit}}",
		"@container style((--active)){.target{color:inherit}}",
		"@container style(((--active))){.target{color:inherit}}",
		"@container STYLE((--active)){.target{color:inherit}}",
		"@container style((--active) and (not (--disabled))){.target{color:inherit}}",
		"@container (style((--active)) or style((--busy))){.target{color:inherit}}",
		"@container card style((--active)) and (width > 10px){.target{color:inherit}}",
		".target{@media (--dark){@container style((--active) or (--busy)){color:inherit}}}",
	} {
		mustCompile(t, src, "demo", KindScoped, tok)
		if hasDiag(Check("demo.style.css", src, KindScoped, tok), "") {
			t.Errorf("valid container query %q refused", src)
		}
	}
}

func TestDarkChainMatchesInBrowser(t *testing.T) {
	src := `
.a, .b { .c { @media (--dark) { color: rgb(255, 0, 0); } } }
.e, .f { .x & { @media (--dark) { color: rgb(255, 0, 0); } } }
.g { .h, .i { @media (--dark) { color: rgb(255, 0, 0); } } }
.k { &.on, &:focus { @media (--dark) { color: rgb(255, 0, 0); } } }
.m { @media (--above-md) { @media (--dark) { color: rgb(255, 0, 0); } } }
`
	css := mustCompile(t, src, "p", KindScoped, style.ThemeToTokens(style.DefaultTheme()))
	body := `<div data-cui-scope="p">` +
		`<div class="a"><span class="c" id="t1">x</span></div><div class="b"><span class="c" id="t2">x</span></div><div class="a" id="t3">x</div>` +
		`<div class="x"><span class="e" id="u1">x</span><span class="f" id="u2">x</span></div><span class="f" id="u3">x</span>` +
		`<div class="g"><span class="h" id="v1">x</span><span class="i" id="v2">x</span></div><span class="i" id="v3">x</span>` +
		`<span class="k on" id="w1">x</span><span class="k" id="w2">x</span><span class="m" id="z1">x</span></div>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `<!doctype html><html data-color-scheme="%s"><meta charset=utf-8><style>%s</style>%s`, r.URL.Query().Get("s"), css, body)
	}))
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t)
	const js = `Object.fromEntries([...document.querySelectorAll('[id]')].map(e => [e.id, getComputedStyle(e).color === 'rgb(255, 0, 0)']))`
	want := map[string]bool{"t1": true, "t2": true, "t3": false, "u1": true, "u2": true, "u3": false, "v1": true, "v2": true, "v3": false, "w1": true, "w2": false, "z1": true}
	for _, scheme := range []string{"dark", "light"} {
		var got map[string]bool
		if err := chromedp.Do(ctx, chromedp.EmulateViewport(1024, 700), chromedp.Navigate(srv.URL+"?s="+scheme), chromedptest.EvalInto(js, &got)); err != nil {
			t.Fatal(err)
		}
		for id, w := range want {
			if got[id] != (w && scheme == "dark") {
				t.Errorf("%s: #%s red=%v want %v", scheme, id, got[id], w && scheme == "dark")
			}
		}
	}
}

const cardCSS = "/* One issue. */\n:scope { display: grid; gap: var(--spacing-xs); }\n"

const acmeTokens = `/* The column the header, main and footer share. */
@property --size-page-width { syntax: "<length>"; inherits: true; initial-value: 67.5rem; }
@property --color-highlight { syntax: "<color>"; inherits: true; initial-value: #0F766E; }
@property --font-weight-display { syntax: "<number>"; inherits: true; initial-value: 800; }
@property --duration-unroll { syntax: "<time>"; inherits: true; initial-value: 260ms; }
@property --easing-unroll { syntax: "*"; inherits: true; initial-value: cubic-bezier(0.2, 0, 0, 1); }

@media (--dark) {
  :root { --color-highlight: #5EEAD4; }
}
`

func mustParse(t *testing.T, css string) *Stylesheet {
	t.Helper()
	sheet, diags := Parse(css)
	if len(diags) != 0 {
		t.Fatalf("parse diags: %v", diags)
	}
	return sheet
}

func mustModel(t *testing.T, css string) *SheetModel {
	t.Helper()
	m, errs := Model(mustParse(t, css))
	if len(errs) != 0 {
		t.Fatalf("model errors: %v", errs)
	}
	return m
}

func modelFile(t *testing.T, file string) *SheetModel {
	t.Helper()
	src, err := os.ReadFile("testdata/" + file)
	if err != nil {
		t.Fatal(err)
	}
	return mustModel(t, string(src))
}

func classNames(m *SheetModel) []string {
	out := make([]string, 0, len(m.Classes))
	for _, c := range m.Classes {
		out = append(out, c.Name)
	}
	return out
}

func ownIsolate(t *testing.T) {
	t.Helper()
	registry.IsolateForTest(t)
}

func hasDiag(diags []Diagnostic, want string) bool {
	for _, d := range diags {
		if d.Severity == SeverityError && strings.Contains(d.Message, want) {
			return true
		}
	}
	return false
}

func assertPanicContains(t *testing.T, fn func(), wants ...string) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("no panic; want one mentioning %v", wants)
		}
		msg, ok := r.(string)
		for _, w := range wants {
			if !ok || !strings.Contains(msg, w) {
				t.Fatalf("panic %v does not mention %q", r, w)
			}
		}
	}()
	fn()
}

func TestModelIssuecard(t *testing.T) {
	m := modelFile(t, "issuecard.style.css")
	if m.Root == nil || m.Root.Doc != "One issue: key, title, meta." ||
		len(m.Root.Flags) != 1 || m.Root.Flags[0].Name != "fresh" || m.Root.Flags[0].Doc != "A flag: changed since the viewer last looked." ||
		!slices.Equal(m.Root.Groups, []string{"priority"}) {
		t.Fatalf("root mismatch: %+v", m.Root)
	}
	if len(m.Groups) != 1 || m.Groups[0].Name != "priority" || m.Groups[0].Doc != "A group: one priority at a time." ||
		len(m.Groups[0].Values) != 3 || m.Groups[0].Values[0].Value != "urgent" || m.Groups[0].Values[1].Value != "high" || m.Groups[0].Values[2].Value != "low" {
		t.Fatalf("groups mismatch: %+v", m.Groups)
	}
	if got := classNames(m); !slices.Equal(got, []string{"key", "title", "meta"}) {
		t.Fatalf("classes: %v", got)
	}
	for _, c := range m.Classes {
		if len(c.Flags) != 0 || len(c.Groups) != 0 {
			t.Errorf("class %s carries variants: %+v", c.Name, c)
		}
	}
}

func TestModelBoard(t *testing.T) {
	m := modelFile(t, "board.style.css")
	if m.Root != nil {
		t.Errorf("board :scope carries no variants, got root %+v", m.Root)
	}
	col := m.class("column")
	if col == nil || len(col.Flags) != 1 || col.Flags[0].Name != "over-limit" || col.Flags[0].Doc != "A flag: more cards than the column's WIP limit." {
		t.Fatalf("column mismatch: %+v", col)
	}
	if m.class("count") == nil {
		t.Errorf("count base missing from %v", classNames(m))
	}
}

func TestModelApp(t *testing.T) {
	m := modelFile(t, "app.style.css")
	if m.Root != nil {
		t.Errorf("app sheet has no :scope variants, got %+v", m.Root)
	}
	p := m.class("priority")
	if p == nil || !slices.Equal(p.Groups, []string{"level"}) || len(m.Groups) != 1 || m.Groups[0].Name != "level" ||
		len(m.Groups[0].Values) != 2 || m.Groups[0].Values[0].Value != "urgent" || m.Groups[0].Values[1].Value != "high" {
		t.Fatalf("app model mismatch: priority=%+v groups=%+v", p, m.Groups)
	}
}

func TestModelClassBothBaseAndVariantIsError(t *testing.T) {
	_, diags := Model(mustParse(t, ".a.b { color: red; }\n.b.c { color: red; }\n"))
	if len(diags) != 1 || diags[0].Rule != RuleClassTwice || diags[0].Line != 2 || diags[0].Col != 1 ||
		diags[0].Message != ".b is used as both a base and a variant in one file; a class is one or the other" {
		t.Fatalf("unexpected diags: %v", diags)
	}
}

func TestModelHasArgumentIsItsOwnBase(t *testing.T) {
	src := ":scope:has(.toc > :empty) { color: red; }\n.toc:has(> :empty) { color: red; }\n.grid:has(.cell.wide) { color: red; }\n.page:not(.next) { color: red; }\n.page.next { color: red; }\n"
	m := mustModel(t, src)
	if got := classNames(m); !slices.Equal(got, []string{"toc", "grid", "cell", "page"}) {
		t.Fatalf("classes = %v", got)
	}
	if m.Root != nil && len(m.Root.Flags) != 0 {
		t.Errorf(":scope picked up flags from inside :has(): %+v", m.Root.Flags)
	}
	want := map[string][]string{"cell": {"wide"}, "page": {"next"}}
	for _, c := range m.Classes {
		var flags []string
		for _, f := range c.Flags {
			flags = append(flags, f.Name)
		}
		if !slices.Equal(flags, want[c.Name]) {
			t.Errorf("%s flags = %v, want %v", c.Name, flags, want[c.Name])
		}
	}
}

func TestModelGroupValueMismatchIsError(t *testing.T) {
	m, diags := Model(mustParse(t, ".a.level--urgent { color: red; }\n.a.level--high { color: red; }\n.b.level--urgent { color: red; }\n.b.level--low { color: red; }\n"))
	if len(diags) != 1 || diags[0].Rule != RuleGroupMismatch || len(m.Groups[0].Values) != 3 {
		t.Fatalf("unexpected mismatch: diags=%v groups=%+v", diags, m.Groups)
	}
	mustModel(t, ".a.g--x {}\n.a.g--y {}\n.b.g--x {}\n.b.g--y {}\n")
}

func TestModelIgnoresKitAndElementParts(t *testing.T) {
	m := mustModel(t, ".card .fui-card__body { gap: 0; }\nh2.title { color: red; }\n")
	if m.class("fui-card__body") != nil || m.class("title") == nil {
		t.Errorf("classes = %v", classNames(m))
	}
}

func TestModelDocStaysOnFirstCompound(t *testing.T) {
	m := mustModel(t, "/* A flag: over the limit. */\n.column.over .count { color: red; }\n/* The card count. */\n.count { font-size: 1px; }")
	if m.class("count").Doc != "The card count." || m.class("column").Flags[0].Doc != "A flag: over the limit." {
		t.Errorf("docs: count=%q over=%q", m.class("count").Doc, m.class("column").Flags[0].Doc)
	}
}

func TestModelSharesGroupValuesAcrossBases(t *testing.T) {
	m := mustModel(t, ".a.g--x {} .b.g--x {}")
	if len(m.Classes) != 2 || len(m.Groups) != 1 || len(m.Groups[0].Values) != 1 {
		t.Fatalf("unexpected model: classes=%v groups=%v", m.Classes, m.Groups)
	}
	for _, c := range m.Classes {
		if !slices.Equal(c.Groups, []string{"g"}) {
			t.Errorf(".%s groups = %v, want [g]", c.Name, c.Groups)
		}
	}
	if _, diags := Model(mustParse(t, ".a.g--x {} .a.g--y {} .b.g--x {}")); len(diags) != 1 || diags[0].Rule != RuleGroupMismatch {
		t.Fatalf("want group mismatch, got %v", diags)
	}
}

func TestModelAllVariantsOnScope(t *testing.T) {
	m := mustModel(t, ":scope.selected.expanded.size--big.tone--quiet {}")
	if m.Root == nil || len(m.Root.Flags) != 2 || m.Root.Flags[0].Name != "selected" || m.Root.Flags[1].Name != "expanded" || !slices.Equal(m.Root.Groups, []string{"size", "tone"}) {
		t.Fatalf("root mismatch: %+v", m.Root)
	}
}

func TestModelHasDescendantCompounds(t *testing.T) {
	m := mustModel(t, ".grid:has(.cell .leaf.active) {}")
	if !slices.Equal(classNames(m), []string{"grid", "cell", "leaf"}) || len(m.Classes[1].Flags) != 0 || len(m.Classes[2].Flags) != 1 || m.Classes[2].Flags[0].Name != "active" {
		t.Fatalf("unexpected model: %+v", m.Classes)
	}
}

func TestClassNamesDistinct(t *testing.T) {
	m := mustModel(t, ":scope.fresh { order: 1; }\n.a.fresh { order: 1; }\n.a.size--lg { order: 1; }\n.b .a { order: 1; }\n")
	if got := m.ClassNames(); !slices.Equal(got, []string{"a", "b", "fresh", "size--lg"}) {
		t.Errorf("ClassNames = %v", got)
	}
}

func TestModelSkipsEveryKitPrefix(t *testing.T) {
	m := mustModel(t, ".card .fui-card__body { gap: 0; }\n.cui-hidden { display: none; }\n.hui-tabs { gap: 0; }\n")
	for _, c := range m.Classes {
		if strings.HasPrefix(c.Name, "fui-") || strings.HasPrefix(c.Name, "cui-") || strings.HasPrefix(c.Name, "hui-") {
			t.Errorf("kit class %s entered the model", c.Name)
		}
	}
}

func TestCommentKeepsCompoundTogether(t *testing.T) {
	m := mustModel(t, ".card/*c*/.row { gap: 0; }\n")
	if card := m.class("card"); card == nil || len(card.Flags) != 1 || m.class("row") != nil {
		t.Fatalf("unexpected model: %+v", classNames(m))
	}
}

func TestSelectorCommentCompoundModel(t *testing.T) {
	for _, tc := range []struct {
		selector string
		flags    int
	}{
		{".card/**/.row", 1}, {".card /**/.row", 0}, {".card/**/ .row", 0},
	} {
		t.Run(tc.selector, func(t *testing.T) {
			if card := mustModel(t, tc.selector+"{gap:0}").class("card"); card == nil || len(card.Flags) != tc.flags {
				t.Fatalf("want card with %d flags; got %+v", tc.flags, card)
			}
		})
	}
}

func TestBOMSheetGeneratesAndCompiles(t *testing.T) {
	src := "\xEF\xBB\xBF.card { color: var(--color-text); }\n"
	if diags := Check("x.style.css", src, KindScoped, defaultTokens(t)); len(diags) != 0 {
		t.Fatalf("check: %v", diags)
	}
	m := mustModel(t, src)
	if m.class("card") == nil {
		t.Fatalf("card missing from %v", classNames(m))
	}
	if out, err := GenerateFile("x", KindScoped, src, m, "x", false); err != nil || strings.Contains(out, "\xEF\xBB\xBF") {
		t.Fatalf("generate: err=%v hasBOM=%v", err, strings.Contains(out, "\xEF\xBB\xBF"))
	}
}

func TestGenDocSkipsDescendantClass(t *testing.T) {
	src, err := os.ReadFile("testdata/board.style.css")
	if err != nil {
		t.Fatal(err)
	}
	out, err := GenerateFile("board", KindScoped, string(src), modelFile(t, "board.style.css"), "board", false)
	if err != nil {
		t.Fatal(err)
	}
	i := strings.Index(out, ") Count(")
	if i < 0 {
		t.Fatalf("no Count method in:\n%s", out)
	}
	above := out[strings.LastIndex(out[:i], "\n}\n")+1 : i]
	if strings.Contains(above, "WIP limit") || !strings.Contains(out, "WIP limit") {
		t.Errorf("WIP limit doc misplaced:\n%s", above)
	}
}

func TestGenerateFileRootVariantsAndGroups(t *testing.T) {
	src, err := os.ReadFile("testdata/issuecard.style.css")
	if err != nil {
		t.Fatal(err)
	}
	out, err := GenerateFile("issuecard", KindScoped, string(src), modelFile(t, "issuecard.style.css"), "issuecard", false)
	if err != nil || GeneratedFileName("issuecard") != "issuecard_style.gen.go" {
		t.Fatalf("generate: %v, file name %q", err, GeneratedFileName("issuecard"))
	}
	assertContainsAll(t, out,
		`var Style = issuecardStyle{ownstyle.Must("issuecard", ownstyle.KindScoped, issuecardCSS)}`,
		"//\n// One issue: key, title, meta.\nfunc (s issuecardStyle) Root() string { return \"\" }\n",
		"type RootVariants struct {\n\t// Fresh reports whether the \"fresh\" flag class is set.\n\t//\n\t// A flag: changed since the viewer last looked.\n\tFresh bool\n",
		"\t// Priority selects one \"priority\" group value.\n\t//\n\t// A group: one priority at a time.\n\tPriority Priority\n}\n",
		"func (s issuecardStyle) RootWith(v RootVariants) string {\n\tvar classes []string\n\tif v.Fresh {\n\t\tclasses = append(classes, \"fresh\")\n\t}\n"+
			"\tif v.Priority != \"\" {\n\t\tclasses = append(classes, string(v.Priority))\n\t}\n\treturn strings.Join(classes, \" \")\n}\n",
		"//\n// A group: one priority at a time.\ntype Priority string\n",
		"\tPriorityUrgent Priority = \"priority--urgent\"\n", "\tPriorityHigh Priority = \"priority--high\"\n", "\tPriorityLow Priority = \"priority--low\"\n",
		"// ParsePriority parses a priority VALUE (\"urgent\"), not the class name, into its\n",
		"func ParsePriority(s string) (Priority, bool) {\n\tswitch s {\n\tcase \"urgent\":\n\t\treturn PriorityUrgent, true\n\tcase \"high\":\n\t\treturn PriorityHigh, true\n"+
			"\tcase \"low\":\n\t\treturn PriorityLow, true\n\t}\n\treturn \"\", false\n}\n",
	)
}

func TestGenerateFileAppKindSharedPackageAndBackticks(t *testing.T) {
	src := "/* a `tick` */\n.card { color: var(--color-text); }\n"
	out, err := GenerateFile("side-nav", KindApp, src, mustModel(t, src), "site", true)
	if err != nil {
		t.Fatal(err)
	}
	assertContainsAll(t, out,
		"package site\n\nimport \"github.com/DonaldMurillo/gofastr/core-ui/ownstyle\"\n",
		"const sideNavCSS = `/* a ` + \"`\" + `tick` + \"`\" + ` */\n.card { color: var(--color-text); }\n`\n",
		"// exported as <Owner>Style; a package with exactly one exports it\n",
		`var SideNavStyle = sideNavStyle{ownstyle.Must("side-nav", ownstyle.KindApp, sideNavCSS)}`,
		`func (s sideNavStyle) Card() string { return "card" }`,
	)
}

func TestGenerateFileRefusesCollidingAndInvalidIdentifiers(t *testing.T) {
	for _, tc := range []struct{ name, css, want string }{
		{"9lives", ".a {}", `9lives.style.css: "the handle type for owner \"9lives\"" becomes the invalid Go identifier "9livesStyle"; rename it`},
		{"x", ".a.g--x-y {} .a.g-x--y {}", `"the group value \".g--x-y\"" and "the group value \".g-x--y\"" both become the Go identifier "GXY"; rename one`},
		{"x", ".a.parse-g--x {} .a.g--x {}", `"the group \"parse-g\"" and "the parser for group \"g\"" both become the Go identifier "ParseG"`},
		{"x", ".b.a-variants--v {} .a.x {}", `"the group \"a-variants\"" and "the variant struct for class \"a\"" both become the Go identifier "AVariants"`},
		{"x", ".a.is-open {} .a.is_open {}", `variants "the flag \"is-open\"" and "the flag \"is_open\"" of the class "a" both become the field IsOpen; rename one`},
		{"x", ":scope.is-open.is_open {}", `variants "the flag \"is-open\"" and "the flag \"is_open\"" of ":scope" both become the field IsOpen; rename one`},
		{"x", ".a.tone {} .a.tone--quiet {}", `variants "the flag \"tone\"" and "the group \"tone\"" of the class "a" both become the field Tone; rename one`},
		{"x", ".a-with {} .a.x {}", `"the class \"a-with\"" and "the variant selector for class \"a\"" both become the method xStyle.AWith; rename one`},
		{"x", ":scope.on {} .root {}", `"the \":scope\" base" and "the class \"root\"" both become the method xStyle.Root; rename one`},
		{"x", ".\\31 a {}", `becomes the invalid Go identifier "\\31 a"; rename it`},
		{"x", ".a.\\31 x {}", `"the flag \"\\\\31 x\"" becomes the invalid Go identifier "\\31 x"; rename it`},
		{"x", ".a.\\31 g--x {}", `"the group \"\\\\31 g\"" becomes the invalid Go identifier "\\31 g"; rename it`},
		{"x", ".a.g--\\31 {}", `becomes the invalid Go identifier "G\\31 "; rename it`},
	} {
		m, diags := Model(mustParse(t, tc.css))
		if len(diags) != 0 {
			t.Fatalf("%s: model diags %v", tc.css, diags)
		}
		if _, err := GenerateFile(tc.name, KindScoped, tc.css, m, "x", false); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s:\n got %v\nwant %s", tc.css, err, tc.want)
		}
	}
}

func TestParseErrorsNameTheProblem(t *testing.T) {
	for _, tc := range []struct {
		src, want string
		rules     int
	}{
		{"}", "1:1 error parse unexpected '}'", 0},
		{".a", "1:1 error parse unexpected end of stylesheet inside a prelude", 1},
		{".a } .b { color: red; }", "1:4 error parse expected '{' or ';' after prelude", 1},
		{".a[title='x\n] { color: red; }", "1:10 error parse unterminated string: 'x", 1},
		{".a[title='x", "1:10 error parse unterminated string: 'x", 1},
		{".a { content: 'x", "1:15 error parse unterminated string: 'x", 1},
		{".a url(x y) { color: red; }", "1:4 error parse invalid url(): url(x y)", 1},
		{":is(a{b}) { color: red; }", "", 1},
		{".a { ; color: red; }", "", 1},
	} {
		sheet, diags := Parse(tc.src)
		if got := joinDiags(diags); len(sheet.Rules) != tc.rules || !strings.Contains(got, tc.want) || (tc.want == "") != (len(diags) == 0) {
			t.Errorf("Parse(%q): %d rules, diags %q; want %d rules and %q", tc.src, len(sheet.Rules), got, tc.rules, tc.want)
		}
	}
}

func TestCompileEdgeShapes(t *testing.T) {
	scoped := func(body string) string {
		return `@scope ([data-cui-scope="card2"]) to (:scope [data-cui-scope]>*,[data-cui-internal]){` + body + "}"
	}
	for _, tc := range []cssCase{
		{"@media (--above-md) { @keyframes pulse { from { opacity: 0; } } }", "@media (min-width: 768px){@keyframes card2-pulse{from{opacity:0}}}"},
		{"@keyframes { from { opacity: 0; } }\n.a { color: red; }", scoped(".a{color:red}")},
		{"@keyframes k { }\n.a { color: red; }", scoped(".a{color:red}")},
		{"@media (--above-md) and { .a { color: red; } }", scoped("@media (min-width: 768px){.a{color:red}}")},
		{"@media (--dark) { }", ""},
		{"@layer base;\n.a { color: red; }", scoped("@layer base;.a{color:red}")},
		{".a { color: red !important; }", scoped(".a{color:red!important}")},
		{".a { animation: settle cubic-bezier(0.2, 0, 0, 1) 1s; }\n@keyframes settle { from { opacity: 0; } }",
			scoped(".a{animation:card2-settle cubic-bezier(0.2,0,0,1) 1s}") + "@keyframes card2-settle{from{opacity:0}}"},
	} {
		if got := mustCompile(t, tc.src, "card2", KindScoped, nil); got != tc.want {
			t.Errorf("Compile(%q)\n got %s\nwant %s", tc.src, got, tc.want)
		}
	}
	dark := mustCompile(t, "@media (--dark) { @keyframes pulse { from { opacity: 0; } } .a { animation: pulse 1s; } }", "card2", KindScoped, nil)
	if !strings.HasSuffix(dark, "@keyframes card2-pulse{from{opacity:0}}") || strings.Count(dark, ".a{animation:card2-pulse 1s}") != 2 || strings.Count(dark, "@keyframes") != 1 {
		t.Errorf("keyframes inside a dark block should be emitted once and renamed:\n%s", dark)
	}
	if fmt.Sprint(KindApp, KindScoped) != "app scoped" {
		t.Errorf("Kind prints %v %v", KindApp, KindScoped)
	}
}

func TestCompileErrorsCarryThePosition(t *testing.T) {
	const nope = "unknown custom media --nope (known: --above-<bp>, --below-<bp>, --reduced-motion, --dark)"
	tok := defaultTokens(t)
	for _, tc := range []cssCase{
		{"@media (--dark) { @media (--dark) { color: red; } }", "1:1: a (--dark) block at the top level must hold rules, not declarations; there is no selector for them"},
		{"@media (--dark) { @media (--nope) { .a { color: red; } } }", "1:19: " + nope},
		{"@media (--above-md) { @media (--nope) { .a { color: red; } } }", "1:23: " + nope},
		{".a { @media (--dark) { @media (--nope) { color: red; } } }", "1:24: " + nope},
		{"@media (--dark) { @media (--above-md) { @media (--nope) { .a { color: red; } } } }", "1:41: " + nope},
		{"@media (--dark) { .a { @media (--nope) { color: red; } } }", "1:24: " + nope},
		{"@media not (--dark) { .a { color: red; } }", "1:1: custom medium --dark must stand alone or combine with `and`"},
	} {
		if out, err := Compile(mustParse(t, tc.src), "x", KindScoped, tok); err == nil || err.Error() != tc.want || out != "" {
			t.Errorf("Compile(%q) = %q, %v; want error %q", tc.src, out, err, tc.want)
		}
	}
	ds := Check("t.style.css", "@media not (--dark) { .a { color: inherit; } }", KindScoped, tok)
	if !hasRuleContaining(ds, RuleInvalidMedia, "custom medium --dark must stand alone") {
		t.Errorf("Check should report the same media error: %s", joinDiags(ds))
	}
}

func TestSameScaleValueAndUnescape(t *testing.T) {
	for pair, want := range map[[2]string]bool{
		{"0.15s", "150ms"}: true, {"150ms", ".15s"}: true, {"1rem", "16px"}: true, {"16PX", " 16px "}: true, {"red", "red"}: true,
		{"red", "blue"}: false, {"1s", "1px"}: false, {"1px", "1ms"}: false, {"2rem", "16px"}: false,
	} {
		if got := SameScaleValue(pair[0], pair[1]); got != want {
			t.Errorf("SameScaleValue(%q, %q) = %v, want %v", pair[0], pair[1], got, want)
		}
	}
	for raw, want := range map[string]string{
		`plain`: "plain", `\41 b`: "Ab", "\\41\r\nb": "Ab", `\41b`: "\u041b", `\é`: "é", `a\`: `a\`,
		`\0 x`: "\uFFFDx", `\D800`: "\uFFFD", `\110000`: "\uFFFD",
	} {
		if got := cssUnescape(raw); got != want {
			t.Errorf("cssUnescape(%q) = %q, want %q", raw, got, want)
		}
	}
}

func tokenKinds(src string) string {
	var out []string
	for _, tk := range tokenize(src) {
		if tk.Type != TokenWhitespace {
			out = append(out, fmt.Sprintf("%s(%s)", tk.Type, tk.Text))
		}
	}
	return strings.Join(out, " ")
}

func TestTokenizeEdgeCases(t *testing.T) {
	for _, tc := range []struct{ src, want string }{
		{"1e3 2E-2 3e+1 4e 5e+", "number(1e3) number(2E-2) number(3e+1) dimension(4e) dimension(5e) delim(+)"},
		{"unset u(", "ident(unset) function(u()"},
		{"ur", "ident(ur)"}, {"urn:x", "ident(urn) colon(:) ident(x)"},
		{"@ x", "delim(@) ident(x)"},
		{"\\\nx", "delim(\\) ident(x)"}, {"a\\", "ident(a) delim(\\)"},
		{"-\\41 b", "ident(-\\41 b)"}, {"é x", "ident(é) ident(x)"},
		{"'a\\\nb'", "string('a\\\nb')"}, {"'a\\", "string('a\\)"},
		{"url( a )", "url(url( a ))"}, {"url(a\\)b)", "url(url(a\\)b))"}, {"url(a", "bad-url(url(a)"},
		{"url(a b)c", "bad-url(url(a b)) ident(c)"},
		{"url('x' y)c", "bad-url(url('x' y)) ident(c)"},
		{"url('x\n)c", "bad-url(url('x\n)) ident(c)"},
		{"url(a\\\nb)c", "bad-url(url(a\\\nb)) ident(c)"},
		{"url(a\"b)c", "bad-url(url(a\"b)) ident(c)"},
		{"url(a b\\)c)d", "bad-url(url(a b\\)c)) ident(d)"},
	} {
		if got := tokenKinds(tc.src); got != tc.want {
			t.Errorf("tokenize(%q)\n got %s\nwant %s", tc.src, got, tc.want)
		}
	}
	if got := TokenType(99).String(); got != "token" {
		t.Errorf("unknown token type prints %q", got)
	}
	if toks := tokenize("é x"); len(toks) != 3 || toks[2].Col != 3 {
		t.Errorf("a multi-byte rune should take one column: %+v", toks)
	}
}

func TestGenRefusesEverySheetMethodName(t *testing.T) {
	typ := reflect.TypeFor[*Sheet]()
	for i := range typ.NumMethod() {
		name := typ.Method(i).Name
		class := kebab(name)
		t.Run(name, func(t *testing.T) {
			src := "." + class + " { color: var(--color-text); }\n"
			if _, err := GenerateFile("sh", KindScoped, src, mustModel(t, src), "sh", false); err == nil || !strings.Contains(err.Error(), "*ownstyle.Sheet's "+name) {
				t.Fatalf("class .%s should be refused as Sheet.%s, got %v", class, name, err)
			}
		})
	}
}

func kebab(s string) string {
	var b strings.Builder
	for i, r := range s {
		if unicode.IsUpper(r) {
			if i > 0 {
				b.WriteByte('-')
			}
			r = unicode.ToLower(r)
		}
		b.WriteRune(r)
	}
	return b.String()
}

func TestMustRegistersScopedSheet(t *testing.T) {
	ownIsolate(t)
	s := Must("issuecard", KindScoped, cardCSS)
	if s.Name() != "issuecard" || s.Kind() != KindScoped {
		t.Fatalf("handle: %s %s", s.Name(), s.Kind())
	}
	entry, ok := registry.Lookup("issuecard")
	if !ok || entry.Load != registry.LoadAuto {
		t.Fatalf("registry entry: ok=%v load=%d", ok, entry.Load)
	}
	want := mustCompile(t, cardCSS, "issuecard", KindScoped, nil)
	if got := entry.CSSFor(style.DefaultTheme()); got != want {
		t.Errorf("served CSS:\n got %s\nwant %s", got, want)
	}
	s2 := Must("themed", KindScoped, ":scope { color: red; }\n@media (--above-md) { :scope { color: blue; } }\n")
	theme := style.DefaultTheme()
	theme.Breakpoints.MD.Value = 800
	if got := s2.entry.CSSFor(theme); !strings.Contains(got, "(min-width: 800px)") {
		t.Errorf("theme not followed: %s", got)
	}
}

func TestMustRegistersAppSheetLoadAlways(t *testing.T) {
	ownIsolate(t)
	_ = Must("app", KindApp, ".figure{letter-spacing:-0.01em}")
	entry, _ := registry.Lookup("app")
	if entry.Load != registry.LoadAlways || !strings.Contains(entry.CSSFor(style.DefaultTheme()), "@scope (:root) to ([data-cui-internal])") {
		t.Errorf("app sheet mismatch: load=%d css=%s", entry.Load, entry.CSSFor(style.DefaultTheme()))
	}
}

func TestMustPanics(t *testing.T) {
	for _, tc := range []struct {
		name string
		fn   func()
		want string
	}{
		{"duplicate", func() { Must("card", KindScoped, cardCSS); Must("card", KindScoped, ":scope{color:red}") }, `an owned style named "card" is already registered`},
		{"upper", func() { Must("IssueCard", KindScoped, cardCSS) }, "not a valid style name"},
		{"kit prefix", func() { Must("ui-card", KindScoped, cardCSS) }, "not a valid style name"},
		{"slash", func() { Must("a/b", KindScoped, cardCSS) }, "not a valid style name"},
		{"empty", func() { Must("", KindScoped, cardCSS) }, "not a valid style name"},
		{"app name on scoped", func() { Must("app", KindScoped, cardCSS) }, `"app" is reserved`},
		{"app kind wrong name", func() { Must("tracker", KindApp, cardCSS) }, `the app owner's name is "app"`},
		{"parse error", func() { Must("card", KindScoped, ".a { color: red") }, "hand-edited or stale"},
		{"unknown custom media", func() { Must("card", KindScoped, "@media (--above-3xl) { :scope { color: red; } }") }, "unknown custom media"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ownIsolate(t)
			assertPanicContains(t, tc.fn, tc.want)
		})
	}
}

func TestScopeStampsOnlyTheScopeMarker(t *testing.T) {
	ownIsolate(t)
	s := Must("issuecard", KindScoped, cardCSS)
	got := string(s.Scope(render.HTML(`<a class="card" href="/x">body</a>`)))
	want := `<a class="card" href="/x" data-cui-scope="issuecard">body</a>`
	if got != want || strings.Contains(got, "data-cui-comp") {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	if again := string(s.Scope(render.HTML(got))); again != got {
		t.Fatalf("not idempotent:\n%s", again)
	}
}

func TestScopeOnKitRootKeepsCompAndGainsScope(t *testing.T) {
	ownIsolate(t)
	s := Must("issuecard", KindScoped, cardCSS)
	got := string(s.Scope(render.HTML(`<div class="fui-card" data-cui-comp="ui-card"><div class="fui-card__body"></div></div>`)))
	if want := `<div class="fui-card" data-cui-comp="ui-card" data-cui-scope="issuecard"><div class="fui-card__body"></div></div>`; got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestScopePanicsOnDifferentOwner(t *testing.T) {
	ownIsolate(t)
	root := Must("issuecard", KindScoped, cardCSS).Scope(render.HTML(`<div class="card"></div>`))
	outer := Must("inbox", KindScoped, cardCSS)
	assertPanicContains(t, func() { outer.Scope(root) }, "issuecard", "Nest")
}

func TestScopePanicsOnAppAndMalformed(t *testing.T) {
	ownIsolate(t)
	app := Must("app", KindApp, ".a{color:red}")
	assertPanicContains(t, func() { app.Scope(render.HTML(`<div></div>`)) })
	s := Must("issuecard", KindScoped, cardCSS)
	for _, bad := range []string{`hello`, `<div`, `</div>`, `<!-- c --><div`} {
		assertPanicContains(t, func() { s.Scope(render.HTML(bad)) })
	}
}

func TestMustPanicsOnDeclAfterNestedRule(t *testing.T) {
	ownIsolate(t)
	assertPanicContains(t, func() { Must("card", KindScoped, ".a { & { color: red; } color: blue; }") }, "declaration after a nested rule")
}

func TestServeSkipsThemeMissingBreakpoint(t *testing.T) {
	ownIsolate(t)
	s := Must("bpcard", KindScoped, "@media (--above-md) { :scope { color: blue; } }\n")
	theme := style.DefaultTheme()
	theme.Breakpoints.MD.Name = "tablet"
	if got := s.entry.CSSFor(theme); got != "" {
		t.Errorf("sheet served under invalid theme: %s", got)
	}
}

func TestCheckThemeNamesBrokenSheet(t *testing.T) {
	ownIsolate(t)
	Must("bpcheck", KindScoped, "@media (--above-md) { :scope { color: blue; } }\n")
	if err := CheckTheme(style.DefaultTheme()); err != nil {
		t.Fatalf("default theme: %v", err)
	}
	theme := style.DefaultTheme()
	theme.Breakpoints.MD.Name = "tablet"
	if err := CheckTheme(theme); err == nil || !strings.Contains(err.Error(), "bpcheck") || !strings.Contains(err.Error(), "--above-md") {
		t.Fatalf("CheckTheme = %v", err)
	}
}

func TestParseTokensReadsEveryKind(t *testing.T) {
	f, diags := ParseTokens(acmeTokens)
	if len(diags) != 0 {
		t.Fatalf("diagnostics: %v", diags)
	}
	got := map[string]AppToken{}
	for _, tk := range f.Tokens {
		got[tk.Key] = tk
	}
	for k, v := range map[string]any{
		"size-page-width":     style.Size{Name: "page-width", Value: "67.5rem"},
		"color-highlight":     style.Color{Name: "highlight", Value: "#0F766E"},
		"font-weight-display": style.FontWeight{Name: "display", Value: 800},
		"easing-unroll":       style.Easing{Name: "unroll", Value: "cubic-bezier(0.2, 0, 0, 1)"},
	} {
		if got[k].Value != v {
			t.Errorf("%s = %#v, want %#v", k, got[k].Value, v)
		}
	}
	if got["color-highlight"].Dark != "#5EEAD4" || got["size-page-width"].Doc != "The column the header, main and footer share." {
		t.Errorf("dark/doc mismatch: %+v %+v", got["color-highlight"], got["size-page-width"])
	}
}

func TestParseTokensRefuses(t *testing.T) {
	for name, tc := range map[string]struct{ src, want string }{
		"syntax mismatch":    {`@property --size-x { syntax: "<color>"; inherits: true; initial-value: red; }`, `--size-x is a Size token: its syntax is "<length>"`},
		"unknown prefix":     {`@property --brand-x { syntax: "<color>"; inherits: true; initial-value: red; }`, "starts with a token type"},
		"bad value":          {`@property --size-x { syntax: "<length>"; inherits: true; initial-value: huge; }`, "--size-x"},
		"not inherited":      {`@property --size-x { syntax: "<length>"; inherits: false; initial-value: 1rem; }`, "inherits: true"},
		"missing value":      {`@property --size-x { syntax: "<length>"; inherits: true; }`, "initial-value"},
		"twice":              {"@property --size-x { syntax: \"<length>\"; inherits: true; initial-value: 1rem; }\n@property --size-x { syntax: \"<length>\"; inherits: true; initial-value: 2rem; }", "declared twice"},
		"stray rule":         {`.card { color: red; }`, "only @property"},
		"dark non-colour":    {"@property --size-x { syntax: \"<length>\"; inherits: true; initial-value: 1rem; }\n@media (--dark) { :root { --size-x: 2rem; } }", "only colours"},
		"dark undeclared":    {`@media (--dark) { :root { --color-ink: #fff; } }`, "not declared"},
		"other media":        {`@media (min-width: 40rem) { :root { --color-ink: #fff; } }`, "(--dark)"},
		"unknown descriptor": {`@property --size-x { syntax: "<length>"; inherits: true; initial-value: 1rem; color: red; }`, "descriptor"},
		"dark outside root":  {`@media (--dark) { --color-ink: #fff; }`, "write dark values inside :root { } in the @media (--dark) block"},
		"dark non-root rule": {`@media (--dark) { .x { --color-ink: #fff; } }`, "in the @media (--dark) block; found .x"},
		"two dark values":    {inkToken + "@media (--dark) { :root { --color-ink: #fff; --color-ink: #eee; } }", "--color-ink has two dark values"},
		"bad dark value":     {inkToken + "@media (--dark) { :root { --color-ink: 12px; } }", "dark value: --color-ink: not a recognized color"},
		"two names":          {`@property --size-x --size-y { syntax: "<length>"; inherits: true; initial-value: 1rem; }`, "@property takes one custom property name: @property --size-x --size-y"},
		"no name":            {`@property { syntax: "<length>"; inherits: true; initial-value: 1rem; }`, "@property takes one custom property name: @property"},
		"nested rule":        {`@property --size-x { syntax: "<length>"; inherits: true; initial-value: 1rem; .a { color: red; } }`, "--size-x: an @property rule holds only its descriptors"},
		"missing syntax":     {`@property --size-x { inherits: true; initial-value: 1rem; }`, `--size-x: missing syntax; a Size token registers syntax: "<length>"`},
	} {
		if _, diags := ParseTokens(tc.src); !hasDiag(diags, tc.want) {
			t.Errorf("%s: want %q, got %v", name, tc.want, diags)
		}
	}
}

const inkToken = "@property --color-ink { syntax: \"<color>\"; inherits: true; initial-value: #000; }\n" // not-a-secret: CSS color token for parser tests.

const everyKindTokens = `/* The display face.
   Loaded from /fonts. */
@property --font-display { syntax: "*"; inherits: true; initial-value: "Fraunces", serif; }
@property --shadow-lift { syntax: "*"; inherits: true; initial-value: 0 8px 24px rgb(0 0 0 / 12%); }
@property --text-hero { syntax: "<length>"; inherits: true; initial-value: 3rem; }
@property --spacing-gutter { syntax: "<length>"; inherits: true; initial-value: 24px; }
@property --radii-card { syntax: "<length>"; inherits: true; initial-value: 12px; }
@property --leading-loose { syntax: "<number>"; inherits: true; initial-value: 1.8; }
@property --tracking-wide { syntax: "<length>"; inherits: true; initial-value: 0.02em; }
@property --opacity-ghost { syntax: "<number>"; inherits: true; initial-value: 0.4; }
@property --z-banner { syntax: "<integer>"; inherits: true; initial-value: 40; }
@property --duration-slow { syntax: "<time>"; inherits: true; initial-value: 2s; }
@property --duration-blink { syntax: "<time>"; inherits: true; initial-value: 0.5ms; }
`

func assertContainsAll(t *testing.T, out string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q\n%s", want, out)
		}
	}
}

func TestGenerateTokensFileWritesEveryTokenType(t *testing.T) {
	f, diags := ParseTokens(everyKindTokens)
	if len(diags) != 0 {
		t.Fatal(diags)
	}
	out, err := GenerateTokensFile("acme", everyKindTokens, f, "acme", false)
	if err != nil || GeneratedTokensFileName("acme") != "acme_tokens.gen.go" {
		t.Fatalf("generate: %v, file name %q", err, GeneratedTokensFileName("acme"))
	}
	assertContainsAll(t, out,
		`style.Font{Name: "display", Value: "\"Fraunces\", serif"},`,
		`style.Shadow{Name: "lift", Value: "0 8px 24px rgb(0 0 0 / 12%)"},`,
		`style.FontSize{Name: "hero", Value: "3rem"},`,
		`style.Spacing{Name: "gutter", Value: 24},`,
		`style.Radius{Name: "card", Value: 12},`,
		`style.LineHeight{Name: "loose", Value: "1.8"},`,
		`style.LetterSpacing{Name: "wide", Value: "0.02em"},`,
		`style.Opacity{Name: "ghost", Value: "0.4"},`,
		`style.ZIndexValue{Name: "banner", Value: 40},`,
		`style.Duration{Name: "slow", Value: 2 * time.Second},`,
		`style.Duration{Name: "blink", Value: time.Duration(500000)},`,
		"\t// Display is --font-display. The display face.\n\t// Loaded from /fonts.\n\tDisplay style.Font\n",
		"\tSlow style.Duration\n\n\t// Blink is --duration-blink.\n\tBlink style.Duration\n",
	)
}

func TestGenerateTokensFileRefuses(t *testing.T) {
	colors := func(keys ...string) *TokensFile {
		f := &TokensFile{}
		for _, k := range keys {
			f.Tokens = append(f.Tokens, AppToken{Key: k, Value: style.Color{Name: k, Value: "#000"}})
		}
		return f
	}
	for _, tc := range []struct {
		name, pkg string
		f         *TokensFile
		want      string
	}{
		{"acme", "my-pkg", colors("color-ink"), `acme.tokens.css: package "my-pkg" is not a Go identifier`},
		{"9lives", "acme", colors("color-ink"), `9lives.tokens.css: "9lives" becomes the invalid Go identifier "9livesTokens"; rename the file`},
		{"acme", "acme", colors("color-9"), `--color-9 becomes the invalid Go identifier "9"; rename it`},
		{"acme", "acme", colors("color-a-b", "color-a_b"), "--color-a-b and --color-a_b both become the field AB; rename one"},
	} {
		if _, err := GenerateTokensFile(tc.name, "", tc.f, tc.pkg, false); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("GenerateTokensFile(%s, %s) = %v, want %q", tc.name, tc.pkg, err, tc.want)
		}
	}
	assertPanicContains(t, func() {
		_, _ = GenerateTokensFile("acme", "", &TokensFile{Tokens: []AppToken{{Key: "color-ink", Value: 42}}}, "acme", false)
	}, "ownstyle: no Go literal for int")
}

func TestGenerateTokensFile(t *testing.T) {
	f, diags := ParseTokens(acmeTokens)
	if len(diags) != 0 {
		t.Fatal(diags)
	}
	out, err := GenerateTokensFile("acme", acmeTokens, f, "acme", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		GeneratedByHeader + "acme.tokens.css. DO NOT EDIT.", SourceHashHeader + SourceHash(acmeTokens),
		"package acme", "var Tokens = acmeTokens{",
		`PageWidth: style.Size{Name: "page-width", Value: "67.5rem"},`,
		`Highlight: style.Color{Name: "highlight", Value: "#0F766E"},`,
		`Display: style.FontWeight{Name: "display", Value: 800},`,
		`Unroll: style.Duration{Name: "unroll", Value: 260 * time.Millisecond},`,
		"// PageWidth is --size-page-width. The column the header, main and footer share.",
		`"highlight": "#5EEAD4",`, "func (acmeTokens) DarkTokens() map[string]string {",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q\n%s", want, out)
		}
	}
	if shared, err := GenerateTokensFile("acme", acmeTokens, f, "acme", true); err != nil || !strings.Contains(shared, "var AcmeTokens = acmeTokens{") {
		t.Errorf("shared token file var naming failed: %v", err)
	}
}

func TestDuplicateTokenValues(t *testing.T) {
	builtins := map[string]string{"color-primary": "#4F46E5", "size-header-height": "56px"}
	app := []AppTokenAt{
		{File: "a.tokens.css", Token: AppToken{Key: "color-brand", Light: "#4f46e5", Pos: Pos{1, 1}}},
		{File: "a.tokens.css", Token: AppToken{Key: "size-rail", Light: "18rem", Pos: Pos{2, 1}}},
		{File: "b.tokens.css", Token: AppToken{Key: "size-drawer", Light: "18rem", Pos: Pos{1, 1}}},
		{File: "b.tokens.css", Token: AppToken{Key: "spacing-bar", Light: "56px", Pos: Pos{2, 1}}},
	}
	got := DuplicateTokenValues(app, builtins)
	joined := joinFileDiags(got)
	if len(got) != 2 || !strings.Contains(joined, "a.tokens.css: --color-brand has the value of --color-primary") ||
		!strings.Contains(joined, "b.tokens.css: --size-drawer has the value of --size-rail") || strings.Contains(joined, "spacing-bar") {
		t.Errorf("unexpected duplicate token diagnostics:\n%s", joined)
	}
}

func TestDuplicateTokenValuesComparesDarkPairs(t *testing.T) {
	builtins := map[string]string{"color-background": "#FFFFFF", "dark.color-background": "#09090D"}
	app := []AppTokenAt{
		{File: "a.tokens.css", Token: AppToken{Key: "color-oss-card", Light: "#FFFFFF", Dark: "rgba(10, 13, 24, 0.85)", Pos: Pos{1, 1}}},
		{File: "a.tokens.css", Token: AppToken{Key: "color-consult-elev", Light: "#ffffff", Dark: "#292524", Pos: Pos{2, 1}}},
		{File: "a.tokens.css", Token: AppToken{Key: "color-bg-copy", Light: "#ffffff", Dark: "#09090d", Pos: Pos{3, 1}}},
		{File: "b.tokens.css", Token: AppToken{Key: "color-elev-copy", Light: "#FFFFFF", Dark: "#292524", Pos: Pos{1, 1}}},
		{File: "b.tokens.css", Token: AppToken{Key: "color-plain-white", Light: "#FFFFFF", Pos: Pos{2, 1}}},
	}
	got := DuplicateTokenValues(app, builtins)
	joined := joinFileDiags(got)
	for _, want := range []string{
		"a.tokens.css: --color-bg-copy has the value of --color-background",
		"b.tokens.css: --color-elev-copy has the value of --color-consult-elev",
		"b.tokens.css: --color-plain-white has the value of --color-background",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in\n%s", want, joined)
		}
	}
	if len(got) != 3 || strings.Contains(joined, "--color-oss-card has") || strings.Contains(joined, "--color-consult-elev has") {
		t.Errorf("unexpected dark pair findings:\n%s", joined)
	}
}

func TestTokensFileStroke(t *testing.T) {
	src := "@property --stroke-heavy { syntax: \"<length>\"; inherits: true; initial-value: 4px; }\n"
	f, diags := ParseTokens(src)
	if len(diags) != 0 || len(f.Tokens) != 1 || f.Tokens[0].Value != (style.Stroke{Name: "heavy", Value: "4px"}) {
		t.Fatalf("parse stroke: diags=%v tokens=%#v", diags, f.Tokens)
	}
	out, err := GenerateTokensFile("acme", src, f, "acme", false)
	if err != nil || !strings.Contains(out, `Heavy: style.Stroke{Name: "heavy", Value: "4px"},`) {
		t.Errorf("generated stroke mismatch: err=%v\n%s", err, out)
	}
}

func TestParseTokensRefusesInvalidDarkBlockShape(t *testing.T) {
	const props = "@property --color-alpha { syntax: \"<color>\"; inherits: true; initial-value: #111; }\n@property --color-beta { syntax: \"<color>\"; inherits: true; initial-value: #222; }\n"
	for _, tc := range []struct {
		name, body, want string
		line             int
	}{
		{"second dark block", "@media ( --dark ) { :root { --color-alpha: #aaa; } }\n@media (--dark) { :root { --color-beta: #bbb; } }", "at most one @media (--dark) block", 4},
		{"nested rule", "@media (--dark) { :root { --color-alpha: #aaa;\n  .nested { --color-beta: #bbb; } } }", "only dark colour declarations", 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, ds := ParseTokens(props + tc.body)
			if len(ds) != 1 || ds[0].Severity != SeverityError || ds[0].Line != tc.line || !strings.Contains(ds[0].Message, tc.want) {
				t.Errorf("want error on line %d containing %q, got %v", tc.line, tc.want, ds)
			}
		})
	}
}

func TestDuplicateTokenValuesComparesEffectiveDarkValue(t *testing.T) {
	app := []AppTokenAt{
		{File: "site.tokens.css", Token: AppToken{Key: "color-a", Light: "#fafafa"}},
		{File: "site.tokens.css", Token: AppToken{Key: "color-b", Light: "#fafafa", Dark: "#fafafa"}},
	}
	if diags := DuplicateTokenValues(app, nil); len(diags) != 1 || diags[0].Diag.Rule != RuleDuplicateTokenValue {
		t.Fatalf("expected 1 GOFASTR1821 diagnostic, got %v", diags)
	}
}

func TestDuplicateTokenValuesRetainsPairAfterLightOnlyFallback(t *testing.T) {
	builtins := map[string]string{"color-background": "#FFFFFF", "dark.color-background": "#09090B"}
	app := []AppTokenAt{
		{File: "site.tokens.css", Token: AppToken{Key: "color-a", Light: "#FFFFFF", Pos: Pos{1, 1}}},
		{File: "site.tokens.css", Token: AppToken{Key: "color-b", Light: "#FFFFFF", Dark: "#FFFFFF", Pos: Pos{2, 1}}},
	}
	diags := DuplicateTokenValues(app, builtins)
	if len(diags) != 2 || !strings.Contains(diags[0].Diag.Message, "--color-a has the value of --color-background") || !strings.Contains(diags[1].Diag.Message, "--color-b has the value of --color-a") {
		t.Fatalf("unexpected fallback diagnostics: %v", diags)
	}
}

type tok struct {
	typ       TokenType
	text      string
	line, col int
}

func checkTokens(t *testing.T, src string, want []tok) {
	t.Helper()
	got := Tokenize(src)
	if len(got) != len(want) {
		t.Fatalf("tokenize %q: got %d tokens, want %d:\n%s", src, len(got), len(want), dumpTokens(got))
	}
	for i, w := range want {
		g := got[i]
		if g.Type != w.typ || g.Text != w.text || g.Line != w.line || g.Col != w.col {
			t.Errorf("tokenize %q [%d]: got %s %q %d:%d, want %s %q %d:%d",
				src, i, g.Type, g.Text, g.Line, g.Col, w.typ, w.text, w.line, w.col)
		}
	}
}

func dumpTokens(toks []Token) string {
	var b strings.Builder
	for i, tk := range toks {
		fmt.Fprintf(&b, "  [%d] %s %q %d:%d\n", i, tk.Type, tk.Text, tk.Line, tk.Col)
	}
	return b.String()
}

func parseOne(t *testing.T, src string) (*Rule, []Diagnostic) {
	t.Helper()
	sheet, diags := Parse(src)
	if len(sheet.Rules) == 0 {
		t.Fatalf("parse %q: no rules (diags %v)", src, diags)
	}
	return sheet.Rules[0], diags
}

func mustParseOne(t *testing.T, src string) *Rule {
	t.Helper()
	r, diags := parseOne(t, src)
	if len(diags) != 0 {
		t.Fatalf("parse %q: unexpected diags: %v", src, diags)
	}
	return r
}

func TestTokenizeIdentsAndFunctions(t *testing.T) {
	checkTokens(t, ".column.over-limit .count{}", []tok{
		{TokenDelim, ".", 1, 1}, {TokenIdent, "column", 1, 2}, {TokenDelim, ".", 1, 8},
		{TokenIdent, "over-limit", 1, 9}, {TokenWhitespace, " ", 1, 19}, {TokenDelim, ".", 1, 20},
		{TokenIdent, "count", 1, 21}, {TokenOpenCurly, "{", 1, 26}, {TokenCloseCurly, "}", 1, 27},
	})
	checkTokens(t, "var(--spacing-md)", []tok{
		{TokenFunction, "var(", 1, 1}, {TokenIdent, "--spacing-md", 1, 5}, {TokenCloseParen, ")", 1, 17},
	})
}

func TestTokenizeCustomPropertyIdents(t *testing.T) {
	checkTokens(t, "--above-md --dark --", []tok{
		{TokenIdent, "--above-md", 1, 1}, {TokenWhitespace, " ", 1, 11},
		{TokenIdent, "--dark", 1, 12}, {TokenWhitespace, " ", 1, 18}, {TokenIdent, "--", 1, 19},
	})
	checkTokens(t, "a - b", []tok{
		{TokenIdent, "a", 1, 1}, {TokenWhitespace, " ", 1, 2}, {TokenDelim, "-", 1, 3},
		{TokenWhitespace, " ", 1, 4}, {TokenIdent, "b", 1, 5},
	})
}

func TestTokenizeNumbers(t *testing.T) {
	checkTokens(t, "1e3px 0.5rem .4 -2px 85%", []tok{
		{TokenDimension, "1e3px", 1, 1}, {TokenWhitespace, " ", 1, 6}, {TokenDimension, "0.5rem", 1, 7},
		{TokenWhitespace, " ", 1, 13}, {TokenNumber, ".4", 1, 14}, {TokenWhitespace, " ", 1, 16},
		{TokenDimension, "-2px", 1, 17}, {TokenWhitespace, " ", 1, 21}, {TokenPercentage, "85%", 1, 22},
	})
	checkTokens(t, "1e", []tok{{TokenDimension, "1e", 1, 1}})
	checkTokens(t, "a + 2", []tok{
		{TokenIdent, "a", 1, 1}, {TokenWhitespace, " ", 1, 2}, {TokenDelim, "+", 1, 3},
		{TokenWhitespace, " ", 1, 4}, {TokenNumber, "2", 1, 5},
	})
	checkTokens(t, "+2px", []tok{{TokenDimension, "+2px", 1, 1}})
}

func TestTokenizeURL(t *testing.T) {
	checkTokens(t, "url(img.png)", []tok{{TokenURL, "url(img.png)", 1, 1}})
	checkTokens(t, "URL( a.png )", []tok{{TokenURL, "URL( a.png )", 1, 1}})
	checkTokens(t, "url(a b)", []tok{{TokenBadURL, "url(a b)", 1, 1}})
	checkTokens(t, `url("a.png")`, []tok{{TokenURL, `url("a.png")`, 1, 1}})
	checkTokens(t, `url(a\).png)`, []tok{{TokenURL, `url(a\).png)`, 1, 1}})
	checkTokens(t, "other(a b)", []tok{
		{TokenFunction, "other(", 1, 1}, {TokenIdent, "a", 1, 7}, {TokenWhitespace, " ", 1, 8},
		{TokenIdent, "b", 1, 9}, {TokenCloseParen, ")", 1, 10},
	})
}

func TestTokenizeStrings(t *testing.T) {
	checkTokens(t, `"a\"b" 'it''s'`, []tok{
		{TokenString, `"a\"b"`, 1, 1}, {TokenWhitespace, " ", 1, 7},
		{TokenString, `'it'`, 1, 8}, {TokenString, `'s'`, 1, 12},
	})
	checkTokens(t, "\"a\nb\"", []tok{
		{TokenBadString, `"a`, 1, 1}, {TokenWhitespace, "\n", 1, 3},
		{TokenIdent, "b", 2, 1}, {TokenString, `"`, 2, 2},
	})
}

func TestTokenizeEscapesInIdents(t *testing.T) {
	checkTokens(t, `.\75 rl(x)`, []tok{
		{TokenDelim, ".", 1, 1}, {TokenFunction, `\75 rl(`, 1, 2},
		{TokenIdent, "x", 1, 9}, {TokenCloseParen, ")", 1, 10},
	})
	checkTokens(t, `.col\umn`, []tok{{TokenDelim, ".", 1, 1}, {TokenIdent, `col\umn`, 1, 2}})
}

func TestTokenizePositionsAcrossLines(t *testing.T) {
	checkTokens(t, ".a {\n  padding: 16px;\n  color: #52525B;\n}\n", []tok{
		{TokenDelim, ".", 1, 1}, {TokenIdent, "a", 1, 2}, {TokenWhitespace, " ", 1, 3},
		{TokenOpenCurly, "{", 1, 4}, {TokenWhitespace, "\n  ", 1, 5}, {TokenIdent, "padding", 2, 3},
		{TokenColon, ":", 2, 10}, {TokenWhitespace, " ", 2, 11}, {TokenDimension, "16px", 2, 12},
		{TokenSemicolon, ";", 2, 16}, {TokenWhitespace, "\n  ", 2, 17}, {TokenIdent, "color", 3, 3},
		{TokenColon, ":", 3, 8}, {TokenWhitespace, " ", 3, 9}, {TokenHash, "#52525B", 3, 10},
		{TokenSemicolon, ";", 3, 17}, {TokenWhitespace, "\n", 3, 18}, {TokenCloseCurly, "}", 4, 1},
		{TokenWhitespace, "\n", 4, 2},
	})
}

func TestTokenizeCDOCDCAndComments(t *testing.T) {
	checkTokens(t, "<!-- -->", []tok{{TokenCDO, "<!--", 1, 1}, {TokenWhitespace, " ", 1, 5}, {TokenCDC, "-->", 1, 6}})
	checkTokens(t, "/* hi */ .a", []tok{
		{TokenComment, "/* hi */", 1, 1}, {TokenWhitespace, " ", 1, 9},
		{TokenDelim, ".", 1, 10}, {TokenIdent, "a", 1, 11},
	})
	checkTokens(t, "a > b", []tok{
		{TokenIdent, "a", 1, 1}, {TokenWhitespace, " ", 1, 2}, {TokenDelim, ">", 1, 3},
		{TokenWhitespace, " ", 1, 4}, {TokenIdent, "b", 1, 5},
	})
}

func TestTokenizeAtKeywordAndHash(t *testing.T) {
	checkTokens(t, "@media (min-width: 900px)", []tok{
		{TokenAtKeyword, "@media", 1, 1}, {TokenWhitespace, " ", 1, 7}, {TokenOpenParen, "(", 1, 8},
		{TokenIdent, "min-width", 1, 9}, {TokenColon, ":", 1, 18}, {TokenWhitespace, " ", 1, 19},
		{TokenDimension, "900px", 1, 20}, {TokenCloseParen, ")", 1, 25},
	})
	checkTokens(t, "#fff # x", []tok{
		{TokenHash, "#fff", 1, 1}, {TokenWhitespace, " ", 1, 5}, {TokenDelim, "#", 1, 6},
		{TokenWhitespace, " ", 1, 7}, {TokenIdent, "x", 1, 8},
	})
}

func TestTokenizeUnterminatedCommentAndStringEOF(t *testing.T) {
	checkTokens(t, ".a /* trailing", []tok{
		{TokenDelim, ".", 1, 1}, {TokenIdent, "a", 1, 2}, {TokenWhitespace, " ", 1, 3}, {TokenComment, "/* trailing", 1, 4},
	})
	checkTokens(t, `"abc`, []tok{{TokenString, `"abc`, 1, 1}})
	checkTokens(t, "url(a", []tok{{TokenBadURL, "url(a", 1, 1}})
}

func TestTokenizeCRPairsCountOneLine(t *testing.T) {
	checkTokens(t, "a\r\nb", []tok{{TokenIdent, "a", 1, 1}, {TokenWhitespace, "\r\n", 1, 2}, {TokenIdent, "b", 2, 1}})
}

func TestParseStyleRuleDecls(t *testing.T) {
	r := mustParseOne(t, ".card{padding:16px;color:#52525B;outline:2px solid var(--color-primary) !important}")
	if r.Text != ".card" || !r.Block || r.At || len(r.Decls) != 3 {
		t.Fatalf("rule shape: %+v", r)
	}
	d := r.Decls[0]
	if d.Name != "padding" || d.ValueSrc != "16px" || d.Pos != (Pos{1, 7}) || d.ValuePos != (Pos{1, 15}) || d.Important {
		t.Errorf("decl 0: %+v", d)
	}
	imp := r.Decls[2]
	if !imp.Important || imp.Name != "outline" || imp.ImpPos != (Pos{1, 73}) {
		t.Fatalf("decl 2: %+v", imp)
	}
	if got := tokenRunText(imp.Value); got != "2px solid var( --color-primary )" && !strings.Contains(got, "var(") {
		t.Errorf("value tokens: %q", got)
	}
}

func TestParseNestedAtRules(t *testing.T) {
	src := "@media (--above-md) {\n  .columns { grid-auto-columns: minmax(16rem, 1fr); }\n  @media (--reduced-motion) {\n    .x { animation: none; }\n  }\n}\n"
	sheet := mustParse(t, src)
	if len(sheet.Rules) != 1 {
		t.Fatalf("rules: %d", len(sheet.Rules))
	}
	m := sheet.Rules[0]
	if !m.At || m.Name != "media" || m.Text != "@media (--above-md)" || len(m.Nested) != 2 {
		t.Fatalf("media rule: %+v", m)
	}
	if m.Nested[0].Text != ".columns" || len(m.Nested[0].Decls) != 1 {
		t.Errorf("inner rule: %+v", m.Nested[0])
	}
	inner := m.Nested[1]
	if !inner.At || inner.Name != "media" || len(inner.Nested) != 1 || inner.Nested[0].Text != ".x" {
		t.Fatalf("inner media: %+v", inner)
	}
}

func TestParseNestedStyleRules(t *testing.T) {
	r := mustParseOne(t, ".card { padding: 8px; & .title { font-weight: 700; } .meta { color: red; } }")
	if len(r.Decls) != 1 || len(r.Nested) != 2 || r.Nested[0].Text != "& .title" || r.Nested[1].Text != ".meta" {
		t.Fatalf("unexpected nested rules: %+v", r)
	}
}

func TestParseKeyframes(t *testing.T) {
	r := mustParseOne(t, "@keyframes settle {\n  from { background: red; }\n  50% { opacity: .4; }\n  to { background: blue; }\n}\n")
	if !r.At || r.Name != "keyframes" || len(r.Nested) != 3 || r.Nested[1].Text != "50%" || len(r.Nested[1].Decls) != 1 {
		t.Fatalf("keyframes rule: %+v", r)
	}
}

func TestParseDocComments(t *testing.T) {
	sheet := mustParse(t, "/* The board screen. */\n:scope { display: grid; }\n/* A flag: more cards than\n   the column's WIP limit. */\n/* Second paragraph attaches too. */\n.column.over-limit .count { color: red; }\n")
	if len(sheet.Rules) != 2 || sheet.Rules[0].Doc != "The board screen." {
		t.Fatalf("rules: %+v", sheet.Rules)
	}
	want := "A flag: more cards than\nthe column's WIP limit.\nSecond paragraph attaches too."
	if sheet.Rules[1].Doc != want {
		t.Errorf("rule 1 doc: %q", sheet.Rules[1].Doc)
	}
}

func TestParseTrailingCommentIsNotDoc(t *testing.T) {
	sheet := mustParse(t, ".a { color: red; }   /* trailing remark */\n.b { color: blue; }\n")
	if sheet.Rules[1].Doc != "" {
		t.Errorf("trailing comment leaked into doc: %q", sheet.Rules[1].Doc)
	}
	sheet, _ = Parse(".a { color: red; }\n/* own line */\n.b { color: blue; }\n")
	if sheet.Rules[1].Doc != "own line" {
		t.Errorf("own-line comment: %q", sheet.Rules[1].Doc)
	}
}

func TestParseStatementAtRule(t *testing.T) {
	sheet := mustParse(t, "@import url(theme.css);\n.a { color: red; }\n")
	r := sheet.Rules[0]
	if !r.At || r.Name != "import" || r.Block || r.Text != "@import url(theme.css)" {
		t.Fatalf("import rule: %+v", r)
	}
}

func TestParseCustomPropertyDeclaration(t *testing.T) {
	r := mustParseOne(t, ".a{--accent:#B91C1C;--trail: var(--accent, 4px)}")
	if r.Decls[0].Name != "--accent" || r.Decls[0].ValueSrc != "#B91C1C" || r.Decls[1].ValueSrc != "var(--accent, 4px)" {
		t.Errorf("custom props: %+v", r.Decls)
	}
}

func TestParseErrors(t *testing.T) {
	cases := []struct{ src, want string }{
		{".a { color: red", "unclosed '{'"},
		{".a { color red; }", "has no ':'"},
		{".a { 12px: red; }", "expected a property name"},
		{".a { color: \"unterminated", "unterminated string"},
		{".a { background: url(a b); }", "invalid url()"},
		{".a { color: red; }", ""},
	}
	for _, tc := range cases {
		_, diags := Parse(tc.src)
		if tc.want == "" {
			if len(diags) != 0 {
				t.Errorf("%q: unexpected diags %v", tc.src, diags)
			}
			continue
		}
		if !hasRuleContaining(diags, RuleParseError, tc.want) {
			t.Errorf("%q: no diagnostic mentioning %q in %v", tc.src, tc.want, diags)
		}
	}
}

func TestParseValueSrcKeepsInteriorTrivia(t *testing.T) {
	r, _ := parseOne(t, ".a{grid-template-areas:\n  \"summary summary\"\n  \"files   main\";\n}")
	if r.Decls[0].ValueSrc != "\"summary summary\"\n  \"files   main\"" {
		t.Errorf("value source = %q", r.Decls[0].ValueSrc)
	}
}

func TestParseBOMSourceSlices(t *testing.T) {
	r := mustParseOne(t, "\ufeff.card { --accent: #abc; color: var(--accent); }")
	if r.Text != ".card" || r.Decls[0].ValueSrc != "#abc" || r.Decls[1].ValueSrc != "var(--accent)" {
		t.Errorf("prelude = %q, values = %q and %q", r.Text, r.Decls[0].ValueSrc, r.Decls[1].ValueSrc)
	}
}

func TestParseDeclarationTrivia(t *testing.T) {
	t.Run("before colon", func(t *testing.T) {
		r := mustParseOne(t, ".a { color /* property */ : inherit; }")
		if len(r.Decls) != 1 || r.Decls[0].ValueSrc != "inherit" {
			t.Fatalf("want color declaration, got %v", r.Decls)
		}
	})
	t.Run("inside priority", func(t *testing.T) {
		const src = ".a { outline: 0 /* value */ solid ! /* priority */ IMPORTANT; }"
		r := mustParseOne(t, src)
		if len(r.Decls) != 1 {
			t.Fatalf("want outline declaration, got %v", r.Decls)
		}
		d := r.Decls[0]
		if !d.Important || d.ImpPos != (Pos{1, 35}) || d.ValueSrc != "0 /* value */ solid" {
			t.Errorf("priority = %t at %+v, value = %q", d.Important, d.ImpPos, d.ValueSrc)
		}
		if !hasRuleAtCol(Check("card.style.css", src, KindScoped, nil), RuleImportant, 35) {
			t.Error("missing !important diagnostic at column 35")
		}
	})
}

func TestParsePositions(t *testing.T) {
	r := mustParseOne(t, "\n\n.card .fui-card__body { gap: 0; }")
	if r.Pos != (Pos{3, 1}) || r.Decls[0].Pos != (Pos{3, 25}) {
		t.Errorf("pos: rule=%+v decl=%+v", r.Pos, r.Decls[0].Pos)
	}
}

func TestParseDeclAfterNestedRuleIsError(t *testing.T) {
	sheet, diags := Parse(".a { & { color: var(--color-primary); } color: var(--color-text); }")
	if len(diags) != 1 || diags[0].Rule != RuleParseError || !strings.Contains(diags[0].Message, "declaration after a nested rule") || diags[0].Line != 1 || diags[0].Col != 41 {
		t.Fatalf("unexpected diags: %v", diags)
	}
	if len(sheet.Rules) != 1 || len(sheet.Rules[0].Decls) != 1 || len(sheet.Rules[0].Nested) != 1 {
		t.Fatalf("recovery lost the rule: %+v", sheet.Rules[0])
	}
	if _, clean := Parse(".a { color: red; & { color: blue; } }"); len(clean) != 0 {
		t.Fatalf("clean order flagged: %v", clean)
	}
}

func TestSameScaleValueFoldsASCIIOnly(t *testing.T) {
	if !SameScaleValue("16PX", "1rem") || !SameScaleValue("INHERIT", "inherit") {
		t.Error("an ASCII case difference no longer compares equal")
	}
	if SameScaleValue("İnherit", "inherit") || SameScaleValue("Keep", "keep") {
		t.Error("a Unicode look-alike compared equal to an ASCII value")
	}
}

func TestSuppressedCSSRangesAndBlock(t *testing.T) {
	src := strings.Join([]string{
		"/* gofastr:allow-begin(GOFASTR1811) legacy grid */",
		".a { color: red; }",
		".b { color: blue; }",
		"/* gofastr:allow-end(GOFASTR1811) done */",
		".c { color: green; }",
		"/* gofastr:allow-block(GOFASTR1811) not supported in css */",
		".d { color: yellow; }",
		"/* gofastr:allow-begin(GOFASTR1811) bare end */",
		".e { color: pink; }",
		"/* gofastr:allow-end */",
	}, "\n")
	if !Suppressed(src, Diagnostic{Rule: "GOFASTR1811", Line: 2}) || !Suppressed(src, Diagnostic{Rule: "GOFASTR1811", Line: 3}) {
		t.Error("allow-begin/end did not waive lines inside range")
	}
	if Suppressed(src, Diagnostic{Rule: "GOFASTR1811", Line: 5}) {
		t.Error("allow-end must not waive line after range")
	}
	if Suppressed(src, Diagnostic{Rule: "GOFASTR1811", Line: 7}) {
		t.Error("allow-block must not waive CSS line")
	}
	if !Suppressed(src, Diagnostic{Rule: "GOFASTR1811", Line: 9}) {
		t.Error("bare allow-end did not close allow-begin")
	}
}
