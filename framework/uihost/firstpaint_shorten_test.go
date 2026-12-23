package uihost

import (
	"maps"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

func TestJoinKitLayers(t *testing.T) {
	const head = "@layer gofastr-reset,gofastr-kit,gofastr-app;@layer gofastr-kit{"
	for _, c := range []struct {
		name, want string
		sheets     []string
	}{
		{"a run of kit sheets", head + "a{b:c}d{e:f}}", []string{head + "a{b:c}}", head + "d{e:f}}"}},
		{"an owned sheet keeps its place", head + "a{b:c}}\nx{y:z}\n" + head + "d{e:f}}", []string{head + "a{b:c}}", "x{y:z}", head + "d{e:f}}"}},
		{"a sheet with a brace too many", head + "a{b:c}}\n" + head + "d{e:f}}}\n" + head + "g{h:i}}",
			[]string{head + "a{b:c}}", head + "d{e:f}}}", head + "g{h:i}}"}},
		{"a sheet that ends in a selector", head + "a{b:c}x}\n" + head + "d{e:f}}", []string{head + "a{b:c}x}", head + "d{e:f}}"}},
		{"a brace in a string", head + `a{content:"}"}d{e:f}}`, []string{head + `a{content:"}"}}`, head + "d{e:f}}"}},
	} {
		if got := joinKitLayers(c.sheets); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
}

func TestDropFallbacks(t *testing.T) {
	has := map[string]bool{"set": true, "too": true}
	for in, want := range map[string]string{
		"a{b:var(--set,4px)}":                         "a{b:var(--set)}",
		"a{b:var(--unset,4px)}":                       "a{b:var(--unset,4px)}",
		"a{b:var(--unset,var(--set,4px))}":            "a{b:var(--unset,var(--set))}",
		"a{--b:var(--set,var(--b,var(--too,4px)))}":   "a{--b:var(--set,var(--b,var(--too)))}",
		"a{b:var(--set,calc(1px + var(--too,2px)))c}": "a{b:var(--set,calc(1px + var(--too)))c}",
		`a{b:var(--set,")")c}`:                        "a{b:var(--set)c}",
		`a{content:"var(--set,4px)"}`:                 `a{content:"var(--set,4px)"}`,
		`.a\"b{c:"var(--set,4px)"}`:                   `.a\"b{c:"var(--set,4px)"}`,
		"a{b:var(--set,VAR(--b))}":                    "a{b:var(--set,VAR(--b))}",
		"a{b:var(--set,env())}":                       "a{b:var(--set,env())}",
		"a{b:var(--set,!)}":                           "a{b:var(--set,!)}",
		"a{b:var(--set,;)}":                           "a{b:var(--set,;)}",
		"a{b:url(var(--set,4px))}":                    "a{b:url(var(--set,4px))}",
		"a{b:my-var(--set,4px)}":                      "a{b:my-var(--set,4px)}",
		"a{b:var(--set-2,4px) var(--set)}":            "a{b:var(--set-2,4px) var(--set)}",
		"a{b:var(--set,4px":                           "a{b:var(--set,4px",
	} {
		if got := dropFallbacks(in, has); got != want {
			t.Errorf("dropFallbacks(%s)\n got %s\nwant %s", in, got, want)
		}
	}
}

func TestShortenSheetsLeavesReadableCSS(t *testing.T) {
	sheets, tokens := []string{"a { b: var(--set, 4px); }", "c { d: e; }"}, map[string]bool{"set": true}
	if got, want := shortenSheets(sheets, tokens, false), sheets[0]+"\n"+sheets[1]; got != want {
		t.Errorf("not minified:\n got %s\nwant %s", got, want)
	}
	if got := shortenSheets(sheets, tokens, true); strings.Contains(got, "4px") {
		t.Errorf("minified, but kept a fallback: %s", got)
	}
}

func TestMarkUnsure(t *testing.T) {
	for value, want := range map[string]bool{
		"4px": false, `"a;b",serif`: false, "cubic-bezier(0.4,0,1,1)": false, "rgb(0 0 0 / 50%)": false,
		"": true, " ": true, "initial": true, "INHERIT": true, "unset!important": true, "revert-layer": true,
		"var(--b)": true, "0 0 var(--b,1px)": true, `";" var(--b)`: true, "url(a;b) var(--b)": true,
		"red !x": true, "/**/initial": true, "1 /*;*/ var(--b)": true, `\} var(--b)`: true,
		"[a;b] var(--b)": true, "{a:b;c:d} var(--b)": true, "[a;b]": false,
		`\69nitial`: true, `\69 nitial`: true, "\\69\r\nnitial": true, `\000069nitial`: true, `v\61r(--b)`: true, `"\69nitial"`: false,
		"calc(1px + env(b))": true, "attr(b)": true, "if(b)": true, "--fn(1)": true,
	} {
		for _, css := range []string{"x{--a:" + value + "}", "x{--a : " + value + ";c:d}", "y{e:var(--a,f)}x{--a:1;--a:" + value + "}"} {
			got := map[string]bool{}
			if markUnsure(css, got); got["a"] != want {
				t.Errorf("%s: unsure is %v, want %v", css, got["a"], want)
			}
		}
	}
}

func TestPlainTokensNeedCSSThatReadsOneWay(t *testing.T) {
	registry.IsolateForTest(t)
	theme := style.DefaultTheme()
	for css, want := range map[string]bool{
		"x{y:z}": true, `.a\[b\]{c:url(d;e) "(" '\'' /*(*/}`: true, `x{y:"a\` + "\n" + `b"}`: true, "x{y:url( 'a b' )}": true,
		"x{y:rgb(0 0 0}": false, "x{y:Inter)}": false, "x}": false, "x{y:calc(]}": false, "x{y:([)]}": false, "x{": false,
		`x{y:"a}`: false, "x{y:'a\nb'}": false, `x{y:z\;a:b}`: false, `x{y:z\`: false, "x{}/*": false,
		"x{y:url(a b)}": false, "x{y:url(a(b)}": false, `x{y:url(a"b)}`: false, "x{y:url(a": false,
	} {
		if got := plainTokens(theme, css); got["spacing-md"] != want {
			t.Errorf("%s: spacing-md always has a value is %v, want %v", css, got["spacing-md"], want)
		}
	}
	registry.RegisterStyle("fp-short-open", func(style.Theme) string { return ".o{a:calc(1px;b:c}" }, registry.WithUnlayeredCSS())
	if got := plainTokens(theme, "x{y:z}"); len(got) != 0 {
		t.Errorf("a registered sheet leaves a bracket open, yet %d tokens always have a value", len(got))
	}
}

func TestMarkUnsureReadsEscapedNames(t *testing.T) {
	for _, name := range []string{`--spacing\-md`, `\--spacing-md`, `--\73pacing-md`, `--\73 pacing-md`, "--spacing-md/**/"} {
		got := map[string]bool{}
		if markUnsure(`.w-1\/2,.a\:b{c:"\\"}x{`+name+`:initial}`, got); !got["spacing-md"] {
			t.Errorf("%s: missed, got %v", name, got)
		}
	}
	for in, css := range map[string]string{
		"an @property rule":   `@property --spacing-md{syntax:"*";inherits:false}`,
		"@keyframes":          "@keyframes k{0%{a:b}to{--spacing-md:9px}}",
		"a quoted name":       `@keyframes "{\"{" /*{*/ {to{--spacing-md:9px}}`,
		"a name in '":         `@keyframes '{"{' {to{--spacing-md:9px}}`,
		"prefixed @KEYFRAMES": "@-webkit-KEYFRAMES k {to{--spacing-md/**/ :9px}}",
	} {
		got := map[string]bool{}
		if markUnsure("x{--spacing-sm:1px}"+css+"y{--spacing-lg:1px;a:var(--spacing-xl)}", got); !maps.Equal(got, map[string]bool{"spacing-md": true}) {
			t.Errorf("in %s: unsure is %v, want spacing-md alone", in, got)
		}
	}
}

// TestInlineSheetsKeepTheFallbacksTheyNeed serves a page on which every token
// but spacing-md can end up without a value: the theme, its dark palette, the
// app's own CSS, an owned sheet and one no page shows yet each take one away.
func TestInlineSheetsKeepTheFallbacksTheyNeed(t *testing.T) {
	if !minify.Enabled() {
		t.Skip("the inline block is shortened only when CSS is minified")
	}
	registry.IsolateForTest(t)
	kit := registry.RegisterStyle("fp-short-kit", func(style.Theme) string {
		return `.k { a: var(--spacing-md, 1px); b: var(--spacing-xl, 2px); c: var(--color-info, red); d: var(--color-accent, blue); e: var(--spacing-lg, 3px); f: var(--ui-mine, 4px); g: var(--color-surface, tan); h: var(--spacing-sm, 5px); i: var(--spacing-xs, 6px); }`
	})
	owned := registry.RegisterStyle("fp-short-owned", func(style.Theme) string {
		return `.o { --spacing-lg: initial; }`
	}, registry.WithUnlayeredCSS())
	registry.RegisterStyle("fp-short-later", func(style.Theme) string {
		return `.l { --spacing-xs: initial; }`
	}, registry.WithUnlayeredCSS())
	ds := newTestUIHostForMany(kit, owned)
	theme := style.DefaultTheme()
	theme.Colors.Info = style.Color{}
	theme.Colors.Accent.Value = "var(--brand)"
	theme.DarkColors = map[string]string{"surface": "var(--brand-dark)"}
	ds.App.Theme = &theme
	ds.customCSS += "\n.x { --spacing-xl: initial; } .y { --spacing-sm: var(--mine); }"

	m := inlineBundleRe.FindStringSubmatch(servePage(t, ds, "/").Body.String())
	if m == nil {
		t.Fatal("no inline component bundle")
	}
	const want = ".k{a:var(--spacing-md);b:var(--spacing-xl,2px);c:var(--color-info,red);d:var(--color-accent,blue);e:var(--spacing-lg,3px);f:var(--ui-mine,4px);g:var(--color-surface,tan);h:var(--spacing-sm,5px);i:var(--spacing-xs,6px)}"
	if !strings.Contains(m[2], want) {
		t.Errorf("the inline block is\n%s\nwant in it\n%s", m[2], want)
	}
	served := kit.Entry().ServedCSSFor(theme)
	if !strings.Contains(served, "a:var(--spacing-md,1px)") {
		t.Errorf("the sheet served on its own lost a fallback: %s", served)
	}
}
