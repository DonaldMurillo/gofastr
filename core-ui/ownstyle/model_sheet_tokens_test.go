package ownstyle

import (
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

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
	} {
		if _, diags := ParseTokens(tc.src); !hasDiag(diags, tc.want) {
			t.Errorf("%s: want %q, got %v", name, tc.want, diags)
		}
	}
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
