package ownstyle

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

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
	wantAttr := `@scope ([data-color-scheme="dark"] [data-cui-scope="board"]) to (:scope [data-cui-scope]>*,[data-cui-internal]){.column{background:var(--color-surface)}}`
	wantMedia := `@media (prefers-color-scheme: dark){@scope (:root:not([data-color-scheme="light"]) [data-cui-scope="board"]) to (:scope [data-cui-scope]>*,[data-cui-internal]){.column{background:var(--color-surface)}}}`
	if !strings.Contains(out, wantAttr) || !strings.Contains(out, wantMedia) || strings.Contains(out, `to (:scope [data-cui-scope]>*,[data-cui-internal]){}`) {
		t.Fatalf("dark split wrong:\n%s", out)
	}
}

func TestCompileDarkSplitAppRoots(t *testing.T) {
	out := mustCompile(t, "@media (--dark) { .a { color: red; } }", "app", KindApp, nil)
	if !strings.Contains(out, `@scope (:root[data-color-scheme="dark"]) to ([data-cui-internal]){.a{color:red}}`) ||
		!strings.Contains(out, `@scope (:root:not([data-color-scheme="light"])) to ([data-cui-internal]){.a{color:red}}`) {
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
	want := `@media (min-width: 768px){@scope ([data-color-scheme="dark"] [data-cui-scope="x"]) to (:scope [data-cui-scope]>*,[data-cui-internal]){.a{color:red}}}` +
		`@media (prefers-color-scheme: dark) and (min-width: 768px){@scope (:root:not([data-color-scheme="light"]) [data-cui-scope="x"]) to (:scope [data-cui-scope]>*,[data-cui-internal]){.a{color:red}}}`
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
	attr := `@scope ([data-color-scheme="dark"] [data-cui-scope="x"]) to (:scope [data-cui-scope]>*,[data-cui-internal])`
	mediaInner := `@scope (:root:not([data-color-scheme="light"]) [data-cui-scope="x"]) to (:scope [data-cui-scope]>*,[data-cui-internal])`

	out := mustCompile(t, ".a { @media (--dark) { color: var(--color-text); } }", "x", KindScoped, tok)
	if want := attr + "{.a{color:var(--color-text)}}@media (prefers-color-scheme: dark){" + mediaInner + "{.a{color:var(--color-text)}}}"; out != want {
		t.Fatalf("direct:\ngot  %s\nwant %s", out, want)
	}

	out = mustCompile(t, ".a { &:hover { @media (--dark) { color: var(--color-primary); } } }", "x", KindScoped, tok)
	if want := attr + "{.a{&:hover{color:var(--color-primary)}}}@media (prefers-color-scheme: dark){" + mediaInner + "{.a{&:hover{color:var(--color-primary)}}}}"; out != want {
		t.Fatalf("deeper:\ngot  %s\nwant %s", out, want)
	}

	out = mustCompile(t, ".a { color: var(--color-text); @media (--dark) { color: var(--color-primary); } }", "x", KindScoped, tok)
	if !strings.Contains(out, `{.a{color:var(--color-text)}}`) || !strings.Contains(out, attr+"{.a{color:var(--color-primary)}}") {
		t.Fatalf("light/dark split wrong:\n%s", out)
	}

	out = mustCompile(t, ".a { @media (--dark) { .b { color: var(--color-text); } } }", "x", KindScoped, tok)
	if !strings.Contains(out, attr+"{.a{.b{color:var(--color-text)}}}") {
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
	attr := `@scope ([data-color-scheme="dark"] [data-cui-scope="x"]) to (:scope [data-cui-scope]>*,[data-cui-internal])`
	for _, tc := range []struct{ src, want string }{
		{".a, .b { .c { @media (--dark) { color: var(--color-text); } } }", `{.a,.b{.c{color:var(--color-text)}}}`},
		{".a, .b { .x & { @media (--dark) { color: var(--color-text); } } }", `{.a,.b{.x &{color:var(--color-text)}}}`},
		{".a { .c, .d { @media (--dark) { color: var(--color-text); } } }", `{.a{.c,.d{color:var(--color-text)}}}`},
		{".a { &.on, &:hover { @media (--dark) { color: var(--color-text); } } }", `{.a{&.on,&:hover{color:var(--color-text)}}}`},
		{".a { @media (--above-md) { @media (--dark) { color: var(--color-text); } } }", `{.a{@media (min-width: 768px){color:var(--color-text)}}}`},
		{".a { @media (--dark) { .b { @media (--dark) { color: var(--color-text); } } } }", `{.a{.b{color:var(--color-text)}}}`},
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
