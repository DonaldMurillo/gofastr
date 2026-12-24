package ownstyle

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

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

func TestParseTokensReadsEveryKind(t *testing.T) {
	f, diags := ParseTokens(acmeTokens)
	if len(diags) != 0 {
		t.Fatalf("diagnostics: %v", diags)
	}
	want := map[string]any{
		"size-page-width":     style.Size{Name: "page-width", Value: "67.5rem"},
		"color-highlight":     style.Color{Name: "highlight", Value: "#0F766E"},
		"font-weight-display": style.FontWeight{Name: "display", Value: 800},
		"easing-unroll":       style.Easing{Name: "unroll", Value: "cubic-bezier(0.2, 0, 0, 1)"},
	}
	got := map[string]AppToken{}
	for _, tk := range f.Tokens {
		got[tk.Key] = tk
	}
	for k, v := range want {
		if got[k].Value != v {
			t.Errorf("%s = %#v, want %#v", k, got[k].Value, v)
		}
	}
	if got["color-highlight"].Dark != "#5EEAD4" {
		t.Errorf("dark value = %q", got["color-highlight"].Dark)
	}
	if got["size-page-width"].Doc != "The column the header, main and footer share." {
		t.Errorf("doc = %q", got["size-page-width"].Doc)
	}
}

func TestParseTokensRefuses(t *testing.T) {
	for name, tc := range map[string]struct{ src, want string }{
		"syntax mismatch": {
			`@property --size-x { syntax: "<color>"; inherits: true; initial-value: red; }`,
			`--size-x is a Size token: its syntax is "<length>"`,
		},
		"unknown prefix": {
			`@property --brand-x { syntax: "<color>"; inherits: true; initial-value: red; }`,
			"starts with a token type",
		},
		"bad value": {
			`@property --size-x { syntax: "<length>"; inherits: true; initial-value: huge; }`,
			"--size-x",
		},
		"not inherited": {
			`@property --size-x { syntax: "<length>"; inherits: false; initial-value: 1rem; }`,
			"inherits: true",
		},
		"missing value": {
			`@property --size-x { syntax: "<length>"; inherits: true; }`,
			"initial-value",
		},
		"twice": {
			`@property --size-x { syntax: "<length>"; inherits: true; initial-value: 1rem; }
@property --size-x { syntax: "<length>"; inherits: true; initial-value: 2rem; }`,
			"declared twice",
		},
		"stray rule": {
			`.card { color: red; }`,
			"only @property",
		},
		"dark non-colour": {
			`@property --size-x { syntax: "<length>"; inherits: true; initial-value: 1rem; }
@media (--dark) { :root { --size-x: 2rem; } }`,
			"only colours",
		},
		"dark undeclared": {
			`@media (--dark) { :root { --color-ink: #fff; } }`,
			"not declared",
		},
		"other media": {
			`@media (min-width: 40rem) { :root { --color-ink: #fff; } }`,
			"(--dark)",
		},
		"unknown descriptor": {
			`@property --size-x { syntax: "<length>"; inherits: true; initial-value: 1rem; color: red; }`,
			"descriptor",
		},
	} {
		_, diags := ParseTokens(tc.src)
		if !hasDiag(diags, tc.want) {
			t.Errorf("%s: want a diagnostic containing %q, got %v", name, tc.want, diags)
		}
	}
}

func hasDiag(diags []Diagnostic, want string) bool {
	for _, d := range diags {
		if d.Severity == SeverityError && strings.Contains(d.Message, want) {
			return true
		}
	}
	return false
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
		GeneratedByHeader + "acme.tokens.css. DO NOT EDIT.",
		SourceHashHeader + SourceHash(acmeTokens),
		"package acme",
		"var Tokens = acmeTokens{",
		`PageWidth: style.Size{Name: "page-width", Value: "67.5rem"},`,
		`Highlight: style.Color{Name: "highlight", Value: "#0F766E"},`,
		`Display: style.FontWeight{Name: "display", Value: 800},`,
		`Unroll: style.Duration{Name: "unroll", Value: 260 * time.Millisecond},`,
		"// PageWidth is --size-page-width. The column the header, main and footer share.",
		`"highlight": "#5EEAD4",`,
		"func (acmeTokens) DarkTokens() map[string]string {",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("generated file is missing %q\n%s", want, out)
		}
	}
	shared, err := GenerateTokensFile("acme", acmeTokens, f, "acme", true)
	if err != nil || !strings.Contains(shared, "var AcmeTokens = acmeTokens{") {
		t.Errorf("a package with several token files names the var after the file: %v", err)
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
	var msgs []string
	for _, d := range got {
		msgs = append(msgs, d.File+": "+d.Diag.Message)
	}
	joined := strings.Join(msgs, "\n")
	for _, want := range []string{
		"a.tokens.css: --color-brand has the value of --color-primary",
		"b.tokens.css: --size-drawer has the value of --size-rail",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "spacing-bar") {
		t.Errorf("a spacing token equal to a size token is a different kind of value:\n%s", joined)
	}
	if len(got) != 2 {
		t.Errorf("want 2 findings, got %d:\n%s", len(got), joined)
	}
}

func TestDuplicateTokenValuesComparesDarkPairs(t *testing.T) {
	builtins := map[string]string{
		"color-background":      "#FFFFFF",
		"dark.color-background": "#09090D",
	}
	app := []AppTokenAt{
		// Same light value as --color-background, distinct dark overrides: neither is a duplicate.
		{File: "a.tokens.css", Token: AppToken{Key: "color-oss-card", Light: "#FFFFFF", Dark: "rgba(10, 13, 24, 0.85)", Pos: Pos{1, 1}}},
		{File: "a.tokens.css", Token: AppToken{Key: "color-consult-elev", Light: "#ffffff", Dark: "#292524", Pos: Pos{2, 1}}},
		// Same light and dark as --color-background: duplicate of builtin.
		{File: "a.tokens.css", Token: AppToken{Key: "color-bg-copy", Light: "#ffffff", Dark: "#09090d", Pos: Pos{3, 1}}},
		// Same light and dark as --color-consult-elev: duplicate of earlier app token.
		{File: "b.tokens.css", Token: AppToken{Key: "color-elev-copy", Light: "#FFFFFF", Dark: "#292524", Pos: Pos{1, 1}}},
		// Same light as builtin with no dark override: still flagged against builtin.
		{File: "b.tokens.css", Token: AppToken{Key: "color-plain-white", Light: "#FFFFFF", Pos: Pos{2, 1}}},
	}
	got := DuplicateTokenValues(app, builtins)
	var msgs []string
	for _, d := range got {
		msgs = append(msgs, d.File+": "+d.Diag.Message)
	}
	joined := strings.Join(msgs, "\n")
	for _, want := range []string{
		"a.tokens.css: --color-bg-copy has the value of --color-background",
		"b.tokens.css: --color-elev-copy has the value of --color-consult-elev",
		"b.tokens.css: --color-plain-white has the value of --color-background",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in\n%s", want, joined)
		}
	}
	for _, quiet := range []string{"color-oss-card", "color-consult-elev"} {
		if strings.Contains(joined, "--"+quiet+" has") {
			t.Errorf("token with distinct dark override should not be flagged (%s):\n%s", quiet, joined)
		}
	}
	if len(got) != 3 {
		t.Errorf("want 3 findings, got %d:\n%s", len(got), joined)
	}
}

// An app can declare its own line width the way it declares a size.
func TestTokensFileStroke(t *testing.T) {
	src := `@property --stroke-heavy { syntax: "<length>"; inherits: true; initial-value: 4px; }` + "\n"
	f, diags := ParseTokens(src)
	if len(diags) != 0 {
		t.Fatalf("diagnostics: %v", diags)
	}
	if len(f.Tokens) != 1 || f.Tokens[0].Value != (style.Stroke{Name: "heavy", Value: "4px"}) {
		t.Fatalf("tokens = %#v", f.Tokens)
	}
	out, err := GenerateTokensFile("acme", src, f, "acme", false)
	if err != nil {
		t.Fatal(err)
	}
	if want := `Heavy: style.Stroke{Name: "heavy", Value: "4px"},`; !strings.Contains(out, want) {
		t.Errorf("generated file is missing %q\n%s", want, out)
	}
}
func TestParseTokensRefusesInvalidDarkBlockShape(t *testing.T) {
	const properties = `@property --color-alpha { syntax: "<color>"; inherits: true; initial-value: #111; }
@property --color-beta { syntax: "<color>"; inherits: true; initial-value: #222; }
`
	for _, tc := range []struct {
		name, body, want string
		line             int
	}{
		{"second dark block", "@media ( --dark ) { :root { --color-alpha: #aaa; } }\n@media (--dark) { :root { --color-beta: #bbb; } }", "at most one @media (--dark) block", 4},
		{"nested rule", "@media (--dark) { :root { --color-alpha: #aaa;\n  .nested { --color-beta: #bbb; } } }", "only dark colour declarations", 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, ds := ParseTokens(properties + tc.body)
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
	diags := DuplicateTokenValues(app, nil)
	if len(diags) != 1 || diags[0].Diag.Rule != RuleDuplicateTokenValue {
		t.Fatalf("expected 1 GOFASTR1821 diagnostic when dark override equals light, got %v", diags)
	}
}

func TestDuplicateTokenValuesRetainsPairAfterLightOnlyFallback(t *testing.T) {
	builtins := map[string]string{
		"color-background":      "#FFFFFF",
		"dark.color-background": "#09090B",
	}
	app := []AppTokenAt{
		{File: "site.tokens.css", Token: AppToken{Key: "color-a", Light: "#FFFFFF", Pos: Pos{1, 1}}},
		{File: "site.tokens.css", Token: AppToken{Key: "color-b", Light: "#FFFFFF", Dark: "#FFFFFF", Pos: Pos{2, 1}}},
	}
	diags := DuplicateTokenValues(app, builtins)
	if len(diags) != 2 {
		t.Fatalf("expected 2 GOFASTR1821 diagnostics (fallback + duplicate pair), got %v", diags)
	}
	if !strings.Contains(diags[0].Diag.Message, "--color-a has the value of --color-background") {
		t.Errorf("first diagnostic = %q", diags[0].Diag.Message)
	}
	if !strings.Contains(diags[1].Diag.Message, "--color-b has the value of --color-a") {
		t.Errorf("second diagnostic = %q", diags[1].Diag.Message)
	}
}
