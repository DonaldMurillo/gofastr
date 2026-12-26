package check

import (
	"encoding/json"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeTempGoFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func lintFixture(t *testing.T, name, content string) *Result {
	t.Helper()
	res, err := LintFile(writeTempGoFile(t, t.TempDir(), name, content))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	return res
}

func requireCleanLint(t *testing.T, name, content string) {
	t.Helper()
	if res := lintFixture(t, name, content); res.HasErrors() {
		t.Errorf("expected no violations, got:\n%s", res.Error())
	}
}

func requireViolation(t *testing.T, res *Result, want string) {
	t.Helper()
	for _, v := range res.Violations {
		if v.Message == want {
			return
		}
	}
	t.Errorf("expected violation %q, got: %v", want, res.Violations)
}

func requireViolationContaining(t *testing.T, res *Result, want string) {
	t.Helper()
	for _, v := range res.Violations {
		if strings.Contains(v.Message, want) {
			return
		}
	}
	t.Errorf("expected violation containing %q, got: %v", want, res.Violations)
}

func assertLines(t *testing.T, res *Result, want []int) {
	t.Helper()
	var got []int
	for _, v := range res.Violations {
		got = append(got, v.Line)
	}
	if !slices.Equal(got, want) {
		t.Errorf("findings on lines %v, want %v:\n%s", got, want, res.Error())
	}
}

func lintA11y(t *testing.T, src string) *Result {
	t.Helper()
	res, err := LintA11yFile(writeTempGoFile(t, t.TempDir(), "screen.go", src))
	if err != nil {
		t.Fatalf("LintA11yFile: %v", err)
	}
	return res
}

func lintA11yNaming(t *testing.T, src, want string) {
	t.Helper()
	res := lintA11y(t, src)
	if len(res.Violations) != 1 || !strings.Contains(res.Violations[0].Message, want) {
		t.Fatalf("expected 1 violation naming %s, got %d: %s", want, len(res.Violations), res.Error())
	}
}

func requireA11yClean(t *testing.T, src string) {
	t.Helper()
	if res := lintA11y(t, src); len(res.Violations) != 0 {
		t.Errorf("expected clean a11y lint, got: %s", res.Error())
	}
}

func TestLintValidFile(t *testing.T) {
	requireCleanLint(t, "valid.ui.go", "package test\nimport \"fmt\"\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Render() string { return fmt.Sprintf(\"hello\") }\n")
}

func TestLintGoroutine(t *testing.T) {
	requireViolation(t, lintFixture(t, "goroutine.ui.go", "package test\nfunc Render() { go func() {}() }\n"), "goroutines not allowed in .ui.go files")
}

func TestLintChannel(t *testing.T) {
	res := lintFixture(t, "channel.ui.go", "package test\nfunc Bad() {\n\tch := make(chan int)\n\tch <- 42\n\t_ = <-ch\n}\n")
	requireViolation(t, res, "channel creation (make(chan)) not allowed in .ui.go files")
	requireViolation(t, res, "channel sends not allowed in .ui.go files")
	requireViolation(t, res, "channel receives not allowed in .ui.go files")
}

func TestLintForbiddenImport(t *testing.T) {
	requireViolation(t, lintFixture(t, "os_import.ui.go", "package test\nimport \"os\"\nfunc Bad() { _ = os.Args }\n"), "os package not allowed in .ui.go files")
}

func TestLintReflectImport(t *testing.T) {
	requireViolation(t, lintFixture(t, "reflect.ui.go", "package test\nimport \"reflect\"\nfunc Bad() { reflect.TypeOf(42) }\n"), "reflect package not allowed in .ui.go files")
}

func TestLintAllowedImports(t *testing.T) {
	requireCleanLint(t, "allowed.ui.go", "package test\nimport (\"fmt\"; \"strings\"; \"strconv\"; \"html/template\")\nfunc Ok() { _ = fmt.Sprintf(\"hi\"); _ = strings.ToUpper(\"hi\"); _ = strconv.Itoa(42); _ = template.HTMLEscapeString(\"<b>\") }\n")
}

func TestLintFrameworkImports(t *testing.T) {
	requireCleanLint(t, "framework.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nimport \"github.com/DonaldMurillo/gofastr/core-ui/component\"\nfunc Ok() { _ = html.Div() }\n")
}

func TestLintForLoop(t *testing.T) {
	requireCleanLint(t, "forloop.ui.go", "package test\nfunc Ok() { for i := 0; i < 10; i++ { _ = i }; for _, v := range []string{\"a\", \"b\"} { _ = v } }\n")
}

func TestLintIfElse(t *testing.T) {
	requireCleanLint(t, "ifelse.ui.go", "package test\nfunc Ok(x int) { if x > 0 { _ = x } else { _ = -x } }\n")
}

func TestLintMakeChan(t *testing.T) {
	requireViolationContaining(t, lintFixture(t, "makechan.ui.go", "package test\nfunc Bad() { _ = make(chan int) }\n"), "channel creation (make(chan))")
}

func TestLintPackage(t *testing.T) {
	dir := t.TempDir()
	writeTempGoFile(t, dir, "good.ui.go", "package test\nimport \"fmt\"\nfunc Ok() { fmt.Println(\"ok\") }\n")
	writeTempGoFile(t, dir, "bad.ui.go", "package test\nimport \"os\"\nfunc Bad() { _ = os.Args }\n")
	if res, err := LintPackage(dir); err != nil || !res.HasErrors() {
		t.Fatalf("expected package violations: res=%v err=%v", res, err)
	}
}

func TestResultHasErrors(t *testing.T) {
	r := &Result{}
	if r.HasErrors() {
		t.Error("empty result reported errors")
	}
	r.Violations = append(r.Violations, Violation{File: "test.go", Line: 1, Message: "bad"})
	if !r.HasErrors() {
		t.Error("non-empty result did not report errors")
	}
}

func TestResultError(t *testing.T) {
	r := &Result{}
	if r.Error() != "" {
		t.Errorf("empty Error() = %q", r.Error())
	}
	r.Violations = append(r.Violations,
		Violation{File: "foo.ui.go", Line: 10, Message: "goroutines not allowed in .ui.go files"},
		Violation{File: "bar.ui.go", Line: 20, Message: "os package not allowed in .ui.go files"},
	)
	got := r.Error()
	if !strings.Contains(got, "foo.ui.go:10: goroutines not allowed in .ui.go files") || !strings.Contains(got, "bar.ui.go:20: os package not allowed in .ui.go files") {
		t.Errorf("Error() missing violations:\n%s", got)
	}
}

func TestLintNetHTTP(t *testing.T) {
	requireViolation(t, lintFixture(t, "nethttp.ui.go", "package test\nimport \"net/http\"\nfunc Bad() { http.Get(\"http://example.com\") }\n"), "net/http package not allowed in .ui.go files")
}

func TestLintContextImport(t *testing.T) {
	requireViolation(t, lintFixture(t, "context.ui.go", "package test\nimport \"context\"\nfunc Bad() { _ = context.Background() }\n"), "context package not allowed in .ui.go files")
}

func TestLintNavMissingLabel(t *testing.T) {
	res := lintFixture(t, "nav_no_label.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Bad() { html.Nav(html.NavConfig{Class: \"main\"}) }\n")
	requireViolationContaining(t, res, "Nav")
	requireViolationContaining(t, res, "Label")
}

func TestLintNavWithLabel(t *testing.T) {
	requireCleanLint(t, "nav_with_label.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Ok() { html.Nav(html.NavConfig{Label: \"Main\"}) }\n")
}

func TestLintSectionMissingLabel(t *testing.T) {
	if !lintFixture(t, "section_no_label.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Bad() { html.Section(html.SectionConfig{Class: \"intro\"}) }\n").HasErrors() {
		t.Fatal("expected Section violation")
	}
}

func TestLintSectionWithLabelledBy(t *testing.T) {
	requireCleanLint(t, "section_labelledby.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Ok() { html.Section(html.SectionConfig{LabelledBy: \"heading-1\"}) }\n")
}

func TestLintHeadingMissingLevel(t *testing.T) {
	if !lintFixture(t, "heading_no_level.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Bad() { html.Heading(html.HeadingConfig{Class: \"title\"}) }\n").HasErrors() {
		t.Fatal("expected Heading violation")
	}
}

func TestLintHeadingWithLevel(t *testing.T) {
	requireCleanLint(t, "heading_with_level.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Ok() { html.Heading(html.HeadingConfig{Level: 2}) }\n")
}

func TestLintButtonMissingLabel(t *testing.T) {
	if !lintFixture(t, "button_no_label.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Bad() { html.Button(html.ButtonConfig{Class: \"btn\"}) }\n").HasErrors() {
		t.Fatal("expected Button violation")
	}
}

func TestLintLinkMissingHref(t *testing.T) {
	requireViolationContaining(t, lintFixture(t, "link_no_href.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Bad() { html.Link(html.LinkConfig{Text: \"Click\"}) }\n"), "Href")
}

func TestLintLinkComplete(t *testing.T) {
	requireCleanLint(t, "link_complete.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Ok() { html.Link(html.LinkConfig{Href: \"/about\", Text: \"About\"}) }\n")
}

func TestLintImageMissingSrc(t *testing.T) {
	if !lintFixture(t, "image_no_src.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Bad() { html.Image(html.ImageConfig{Alt: \"photo\"}) }\n").HasErrors() {
		t.Fatal("expected Image violation")
	}
}

func TestLintImageComplete(t *testing.T) {
	requireCleanLint(t, "image_complete.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Ok() { html.Image(html.ImageConfig{Src: \"/img.jpg\", Alt: \"Photo\"}) }\n")
}

func TestLintInputMissingFields(t *testing.T) {
	res := lintFixture(t, "input_missing.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Bad() { html.Input(html.InputConfig{Class: \"field\"}) }\n")
	requireViolationContaining(t, res, "Type")
	requireViolationContaining(t, res, "Name")
}

func TestLintGroupMissingRole(t *testing.T) {
	if !lintFixture(t, "group_no_role.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Bad() { html.Group(html.GroupConfig{AriaLabel: \"info\"}) }\n").HasErrors() {
		t.Fatal("expected Group violation")
	}
}

func TestLintGroupWithRole(t *testing.T) {
	requireCleanLint(t, "group_with_role.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Ok() { html.Group(html.GroupConfig{Role: \"status\"}) }\n")
}

func TestLintDivNoRequiredFields(t *testing.T) {
	requireCleanLint(t, "div_empty.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Ok() { html.Div(html.DivConfig{}) }\n")
}

func TestLintConfigPassedAsVariable(t *testing.T) {
	requireCleanLint(t, "var_config.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Ok(cfg html.NavConfig) { html.Nav(cfg) }\n")
}

func TestProbe_TypeSwitchIsFlagged(t *testing.T) {
	requireViolationContaining(t, lintFixture(t, "typeswitch.ui.go", "package test\nfunc F(v any) { switch x := v.(type) { case int: _ = x } }\n"), "type switches not allowed")
}

func TestProbe_CloseAndRecoverAreFlagged(t *testing.T) {
	res := lintFixture(t, "builtins.ui.go", "package test\nfunc F(ch chan int) { close(ch) }\nfunc G() { defer func() { _ = recover() }() }\n")
	requireViolationContaining(t, res, "channel close not allowed")
	requireViolationContaining(t, res, "recover not allowed")
}

func TestLintA11yFlagsMissingAlt(t *testing.T) {
	lintA11yNaming(t, "package app\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc view() any { return html.Image(html.ImageConfig{Src: \"/x.png\"}) }\n", `"Alt"`)
}

func TestLintA11ySkipsNonHTMLPackages(t *testing.T) {
	requireA11yClean(t, "package app\nimport \"example.com/other/html\"\nfunc view() any { return html.Image(html.ImageConfig{Src: \"/x.png\"}) }\n")
}

func TestLintA11ySkipsLocalFunctions(t *testing.T) {
	requireA11yClean(t, "package app\ntype ButtonConfig struct{ Kind string }\nfunc Button(c ButtonConfig) any { return nil }\nfunc view() any { return Button(ButtonConfig{Kind: \"primary\"}) }\n")
}

func TestLintA11yAliasedImport(t *testing.T) {
	lintA11yNaming(t, "package app\nimport h \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc view() any { return h.Button(h.ButtonConfig{}) }\n", "Label")
}

func TestLintA11yOrFieldsSatisfiedByEither(t *testing.T) {
	requireA11yClean(t, "package app\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc view() any { return html.Nav(html.NavConfig{LabelledBy: \"site-nav-heading\"}) }\n")
}

func TestLintA11ySkipsShadowedAlias(t *testing.T) {
	requireA11yClean(t, "package app\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\ntype builder struct{}; type btnOpts struct{ Kind string }\nfunc (builder) Button(o btnOpts) any { return nil }\nfunc real() any { return html.Div(html.DivConfig{}) }\nfunc shadowed() any { html := builder{}; return html.Button(btnOpts{Kind: \"primary\"}) }\n")
}

func TestLintA11yAcceptsIconOnlyButtonAriaLabel(t *testing.T) {
	requireA11yClean(t, "package app\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc view() any { return html.Button(html.ButtonConfig{ExtraAttrs: html.Attrs{\"aria-label\": \"Close\"}}) }\n")
}

func TestLintA11yOpaqueExtraAttrsFailsOpen(t *testing.T) {
	requireA11yClean(t, "package app\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc view(attrs html.Attrs) any { return html.Button(html.ButtonConfig{ExtraAttrs: attrs}) }\n")
}

func TestLintA11yExtraAttrsWithoutAriaLabelStillFlags(t *testing.T) {
	if res := lintA11y(t, "package app\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc view() any { return html.Button(html.ButtonConfig{ExtraAttrs: html.Attrs{\"data-x\": \"1\"}}) }\n"); len(res.Violations) != 1 {
		t.Errorf("expected 1 violation, got %d: %s", len(res.Violations), res.Error())
	}
}

func TestLintA11yNavAriaLabelViaExtraAttrs(t *testing.T) {
	requireA11yClean(t, "package app\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc view() any { return html.Nav(html.NavConfig{ExtraAttrs: html.Attrs{\"aria-label\": \"Footer\"}}) }\n")
}

func TestLintA11yAcceptsButtonTypedAriaLabel(t *testing.T) {
	requireA11yClean(t, "package app\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc view() any { return html.Button(html.ButtonConfig{AriaLabel: \"Highlight in yellow\"}) }\n")
}

func TestLintA11yButtonHTMLRequiresContent(t *testing.T) {
	lintA11yNaming(t, "package app\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc view() any { return html.ButtonHTML(html.ButtonHTMLConfig{AriaLabel: \"Search\"}) }\n", `"Content"`)
	requireA11yClean(t, "package app\nimport (\"github.com/DonaldMurillo/gofastr/core-ui/html\"; \"github.com/DonaldMurillo/gofastr/core/render\")\nfunc view() any { return html.ButtonHTML(html.ButtonHTMLConfig{Content: render.Raw(\"<span>Search</span><kbd>K</kbd>\")}) }\n")
}

func TestAllowScopeParity(t *testing.T) {
	raw, err := os.ReadFile("../../internal/analyzers/names/testdata/allow_scope.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name      string   `json:"name"`
		Lines     []string `json:"lines"`
		Covered   []int    `json:"covered"`
		Uncovered []int    `json:"uncovered"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	const rule = "runtimeprose"
	for _, tc := range cases {
		src := strings.ReplaceAll(strings.Join(tc.Lines, "\n"), "RULE", rule)
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, "a.go", src, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		for reader, comments := range map[string][]markerComment{
			"go": goComments(fset, file, []byte(src)),
			"js": jsComments(newJSSource("a.js", src)),
		} {
			t.Run(tc.Name+"/"+reader, func(t *testing.T) {
				assertAllowCoverage(t, allowedLines(comments, rule), tc.Covered, tc.Uncovered)
			})
		}
	}
}

func assertAllowCoverage(t *testing.T, got map[int]bool, covered, uncovered []int) {
	t.Helper()
	for _, line := range covered {
		if !got[line] {
			t.Errorf("line %d not covered", line)
		}
	}
	for _, line := range uncovered {
		if got[line] {
			t.Errorf("line %d covered", line)
		}
	}
}

const proseMarkerFixture = `(function () {
  el.title = 'Dev overlay'; // gofastr:allow(runtimeprose) dev overlay
  el.textContent = 'Upload failed';
  const doc = 'see // gofastr:allow(runtimeprose) in the docs';
  el.textContent = 'Saved your changes';
  /* gofastr:allow(runtimeprose) */ el.textContent = 'Block marker without reason';
  // note: gofastr:allow(runtimeprose) quoted mid-comment
  el.textContent = 'Quoted marker below';
  // gofastr:allow(runtimeprose) stand-alone marker with a reason
  el.textContent = 'Covered by the line above';
  // gofastr:allow(runtimeprose) --
  el.textContent = 'Punctuation is not a reason';
})();
`

func TestTrailingProseMarkerOwnLineOnly(t *testing.T) {
	res, err := LintRuntimeProse(writeRuntimeFixture(t, "p.js", proseMarkerFixture))
	if err != nil {
		t.Fatal(err)
	}
	assertLines(t, res, []int{3, 5, 6, 8, 12})
}

func TestProseMarkerAcceptsMultilineCommentAndSpaceSeparatedNames(t *testing.T) {
	src := "(function () {\n  /* gofastr:allow(layerprefix runtimeprose) fixture deliberately renders prose\n  */\n  el.textContent = 'Covered by the block marker';\n  el.textContent = 'Outside the marker scope';\n})();\n"
	res, err := LintRuntimeProse(writeRuntimeFixture(t, "p.js", src))
	if err != nil {
		t.Fatal(err)
	}
	assertLines(t, res, []int{5})
}

func TestTrailingLayerMarkerOwnLineOnly(t *testing.T) {
	src := "(function () {\n  if (k === 'data-fui-a') return; // gofastr:allow(layerprefix) refusal filter\n  el.className = 'fui-card';\n  /* gofastr:allow(layerprefix) */ el.className = 'fui-tile';\n})();\n"
	res, err := LintLayerPrefixJS(writeRuntimeFixture(t, "m.js", src))
	if err != nil {
		t.Fatal(err)
	}
	assertLines(t, res, []int{3, 4})
}

func TestTrailingLayerMarkerGoOwnLineOnly(t *testing.T) {
	dir := t.TempDir()
	writeTempGoFile(t, dir, "fx.go", "package fx\n\nvar a = \"data-fui-a\" //gofastr:allow(layerprefix) refusal filter\nvar b = \"fui-card\"\nvar c = \"// gofastr:allow(layerprefix) a quoted marker\"\nvar d = \"fui-tile\"\n")
	res, err := LintLayerPrefixGo(dir)
	if err != nil {
		t.Fatal(err)
	}
	assertLines(t, res, []int{4, 6})
}

func TestLintPartialCSSHeaderWriter_RejectsForeignWriters(t *testing.T) {
	dir := t.TempDir()
	writeTempGoFile(t, dir, "bad.go", "package app\nimport \"net/http\"\nfunc h(w http.ResponseWriter) {\n\tw.Header().Set(\"X-Gofastr-CSS\", \"10; names=a\")\n\tw.Header().Add(\"x-gofastr-css\", \"10; names=a\")\n\tw.Header()[\"X-Gofastr-Css\"] = []string{\"10; names=a\"}\n\t_ = http.Header{\"X-Gofastr-CSS\": {\"10; names=a\"}}\n}\n")
	if res, err := LintPartialCSSHeaderWriter(dir); err != nil || len(res.Violations) != 4 {
		t.Fatalf("got %+v err=%v, want 4", res, err)
	}
}

func TestLintPartialCSSHeaderWriter_RequiresSafetyGatesInOwner(t *testing.T) {
	dir := t.TempDir()
	uihostDir := filepath.Join(dir, "framework", "uihost")
	if err := os.MkdirAll(uihostDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTempGoFile(t, uihostDir, "partial.go", "package uihost\nimport \"net/http\"\ntype UIHost struct{}\nfunc (ds *UIHost) writePartialCSSHeader(w http.ResponseWriter, r *http.Request, scanned string) string {\n\tw.Header().Set(\"X-Gofastr-CSS\", \"5; names=a\")\n\treturn \"a{}\"\n}\n")
	if res, err := LintPartialCSSHeaderWriter(dir); err != nil || len(res.Violations) != 2 {
		t.Fatalf("got %+v err=%v, want 2", res, err)
	}
}

func TestLintPartialCSSHeaderWriter_RepoIsClean(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if res, err := LintPartialCSSHeaderWriter(root); err != nil || len(res.Violations) > 0 {
		t.Fatalf("X-Gofastr-CSS writer lint failed: %+v err=%v", res, err)
	}
}
