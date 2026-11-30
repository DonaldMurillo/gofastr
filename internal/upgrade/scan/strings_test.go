package scan

import (
	"regexp"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/upgrade"
)

// classesNote builds a note matching the given class names.
func classesNote(names ...string) *upgrade.Note {
	return &upgrade.Note{Find: upgrade.Find{Strings: upgrade.StringMatch{Classes: names}}}
}

func attrsNote(names ...string) *upgrade.Note {
	return &upgrade.Note{Find: upgrade.Find{Strings: upgrade.StringMatch{Attrs: names}}}
}

// mustRunWithSinks runs the engine with the stub kit's marker sinks.
func mustRunWithSinks(t *testing.T, root string, n *upgrade.Note) *Result {
	t.Helper()
	testEnv(t)
	res, err := Run(root, []*upgrade.Note{n}, testSinks())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return res
}

func TestClassesLiteral(t *testing.T) {
	src := `package main

import "example.com/kit/ui"

func main() {
	_ = ui.Attrs{"class": "card ui-button"}
}
`
	n := classesNote("ui-button")
	res := mustRunWithSinks(t, newWorkspace(t, defaultKit, map[string]string{"main.go": src}), n)
	wantHits(t, res, n, hitAt(src, `"card ui-button"`, "main.go", "class ui-button"))
}

func TestClassesConcatFoldedOnce(t *testing.T) {
	src := `package main

import "example.com/kit/ui"

func main() {
	_ = ui.Attrs{"class": "card " +
		"ui-button"}
}
`
	// The concatenation is one constant value: one hit at the fold's start,
	// not two at the operands.
	n := classesNote("ui-button")
	res := mustRunWithSinks(t, newWorkspace(t, defaultKit, map[string]string{"main.go": src}), n)
	wantHits(t, res, n, hitAt(src, `"card " +`, "main.go", "class ui-button"))
}

func TestClassesBEMForms(t *testing.T) {
	src := `package main

import "example.com/kit/ui"

func main() {
	_ = ui.Attrs{"a": "ui-button--lg ui-button__icon ui-card"}
}
`
	n := classesNote("ui-button")
	res := mustRunWithSinks(t, newWorkspace(t, defaultKit, map[string]string{"main.go": src}), n)
	// Both BEM forms match the one value; ui-card is another component.
	wantHits(t, res, n, hitAt(src, `"ui-button--lg`, "main.go", "class ui-button"))
}

func TestClassesMarkupClassAttrOnly(t *testing.T) {
	src := "package main\n" +
		"\n" +
		"func main() {\n" +
		"\t_ = `<a class=\"ui-button card\" aria-label=\"ui-button\">x</a>`\n" +
		"}\n"
	// Inside markup only tokens within class="..." count: one hit for the
	// class attribute, and the aria-label occurrence stays silent.
	n := classesNote("ui-button")
	res := mustRunWithSinks(t, newWorkspace(t, defaultKit, map[string]string{"main.go": src}), n)
	wantHits(t, res, n, hitAt(src, "`<a class=", "main.go", "class ui-button"))
}

func TestClassesMarkerSinkCallSilent(t *testing.T) {
	src := `package main

import "example.com/kit/registry"

func main() {
	registry.RegisterStyle("ui-button", "color:red")
}
`
	// RegisterStyle's first argument takes a component name, not a class.
	n := classesNote("ui-button")
	res := mustRunWithSinks(t, newWorkspace(t, defaultKit, map[string]string{"main.go": src}), n)
	wantHits(t, res, n)
}

// Only the listed argument position of a sink call is a sink.
func TestClassesMarkerSinkOtherArgHits(t *testing.T) {
	src := `package main

import "example.com/kit/registry"

func main() {
	registry.RegisterStyle("sheet", "ui-button")
}
`
	n := classesNote("ui-button")
	res := mustRunWithSinks(t, newWorkspace(t, defaultKit, map[string]string{"main.go": src}), n)
	wantHits(t, res, n, hitAt(src, `"ui-button"`, "main.go", "class ui-button"))
}

func TestClassesMarkerSinkFieldSilent(t *testing.T) {
	src := `package main

import "example.com/kit/ui"

func main() {
	_ = ui.SidebarConfig{DrawerName: "ui-button"}
}
`
	n := classesNote("ui-button")
	res := mustRunWithSinks(t, newWorkspace(t, defaultKit, map[string]string{"main.go": src}), n)
	wantHits(t, res, n)
}

func TestClassesAttrKeySinkSilent(t *testing.T) {
	src := `package main

import "example.com/kit/ui"

func main() {
	_ = ui.Attrs{"data-cui-comp": "ui-button"}
}
`
	n := classesNote("ui-button")
	res := mustRunWithSinks(t, newWorkspace(t, defaultKit, map[string]string{"main.go": src}), n)
	wantHits(t, res, n)
}

func TestClassesConstAllSinkUsesSilent(t *testing.T) {
	src := `package main

import "example.com/kit/registry"

const sheetName = "ui-button"

func main() {
	registry.RegisterStyle(sheetName, "color:red")
}
`
	// The constant's only use is the marker-sink call.
	n := classesNote("ui-button")
	res := mustRunWithSinks(t, newWorkspace(t, defaultKit, map[string]string{"main.go": src}), n)
	wantHits(t, res, n)
}

func TestClassesConstSinkInOtherFile(t *testing.T) {
	names := "package main\n\nconst sheetName = \"ui-button\"\n"
	use := `package main

import "example.com/kit/registry"

func main() {
	registry.RegisterStyle(sheetName, "color:red")
}
`
	n := classesNote("ui-button")
	res := mustRunWithSinks(t, newWorkspace(t, defaultKit, map[string]string{"names.go": names, "main.go": use}), n)
	wantHits(t, res, n)
}

func TestClassesConstSinkOtherPkgSilent(t *testing.T) {
	decl := "package chrome\n\nconst ButtonSheet = \"ui-button\"\n"
	use := `package pages

import (
	"example.com/app/chrome"
	"example.com/kit/registry"
)

func Register() {
	registry.RegisterStyle(chrome.ButtonSheet, "color:red")
}
`
	// The constant's only use is the marker-sink call, in another package.
	n := classesNote("ui-button")
	res := mustRunWithSinks(t, newWorkspace(t, defaultKit, map[string]string{
		"chrome/chrome.go": decl,
		"pages/pages.go":   use,
	}), n)
	wantHits(t, res, n)
}

func TestClassesConstMixedUseOtherPkg(t *testing.T) {
	decl := "package chrome\n\nconst ButtonSheet = \"ui-button\"\n"
	use := `package pages

import (
	"example.com/app/chrome"
	"example.com/kit/registry"
	"example.com/kit/ui"
)

func Register() {
	registry.RegisterStyle(chrome.ButtonSheet, "color:red")
	_ = ui.Attrs{"class": chrome.ButtonSheet}
}
`
	// One non-sink use in the other package is enough: both the
	// constant's initialiser and the use (itself a constant string
	// expression in a class slot) are hits again.
	n := classesNote("ui-button")
	res := mustRunWithSinks(t, newWorkspace(t, defaultKit, map[string]string{
		"chrome/chrome.go": decl,

		"pages/pages.go": use,
	}), n)
	wantHits(t, res, n,
		hitAt(decl, "\"ui-button\"", "chrome/chrome.go", "class ui-button"),
		hitAt(use, "chrome.ButtonSheet}", "pages/pages.go", "class ui-button"))
}

func TestClassesSpacedClassAttr(t *testing.T) {
	src := "package main\n" +
		"\n" +
		"func main() {\n" +
		"\t_ = `<div class = \"ui-button card\">x</div>`\n" +
		"}\n"
	// Whitespace around the "=" is valid HTML: the attribute still
	// counts.
	n := classesNote("ui-button")
	res := mustRunWithSinks(t, newWorkspace(t, defaultKit, map[string]string{"main.go": src}), n)
	wantHits(t, res, n, hitAt(src, "`<div class =", "main.go", "class ui-button"))
}

func TestClassesUppercaseClassAttr(t *testing.T) {
	src := "package main\n" +
		"\n" +
		"func main() {\n" +
		"\t_ = `<DIV CLASS=\"ui-button card\">x</DIV>`\n" +
		"}\n"
	// Attribute names are case-insensitive in HTML.
	n := classesNote("ui-button")
	res := mustRunWithSinks(t, newWorkspace(t, defaultKit, map[string]string{"main.go": src}), n)
	wantHits(t, res, n, hitAt(src, "`<DIV CLASS=", "main.go", "class ui-button"))
}

func TestClassesDataClassAttrSilent(t *testing.T) {
	src := "package main\n" +
		"\n" +
		"func main() {\n" +
		"\t_ = `<div data-class=\"ui-button\">x</div>`\n" +
		"}\n"
	// data-class is a different attribute, not a class attribute.
	n := classesNote("ui-button")
	res := mustRunWithSinks(t, newWorkspace(t, defaultKit, map[string]string{"main.go": src}), n)
	wantHits(t, res, n)
}

func TestClassesInCSSStringHit(t *testing.T) {
	src := "package main\n\nvar css = `.ui-button:hover { color: red }\n.ui-card--flat{}`\n\nfunc main() { _ = css }\n"
	n := classesNote("ui-button", "ui-card")
	res := mustRunWithSinks(t, newWorkspace(t, defaultKit, map[string]string{"main.go": src}), n)
	wantHits(t, res, n, "main.go:3:11 class ui-button")
}

func TestClassesCSSStringLongerSilent(t *testing.T) {
	src := "package main\n\nvar css = `.ui-button-group { color: red } a.ui-buttons{}`\n\nfunc main() { _ = css }\n"
	n := classesNote("ui-button")
	res := mustRunWithSinks(t, newWorkspace(t, defaultKit, map[string]string{"main.go": src}), n)
	wantHits(t, res, n)
}

func TestTestingMessageSilent(t *testing.T) {
	src := `package main

import "testing"

func TestPage(t *testing.T) {
	t.Fatal("no ui-button on the page")
	t.Fatalf("no ui-button on %s", "data-cui-signal")
	t.Error("no ui-button")
	t.Errorf("want %s", "data-cui-signal" + " set")
	t.Run("ui-button renders", func(t *testing.T) {})
	var tb testing.TB = t
	tb.Log("ui-button")
	tb.Logf("ui-button %s", "data-cui-signal")
	if "ui-button" == "" {
		t.Skip("ui-button")
		t.Skipf("ui-button %s", "data-cui-signal")
	}
}
`
	n := &upgrade.Note{Find: upgrade.Find{Strings: upgrade.StringMatch{Classes: []string{"ui-button"}, Attrs: []string{"data-cui-signal"}}}}
	res := mustRun(t, newWorkspace(t, defaultKit, map[string]string{"main.go": "package main\n\nfunc main() {}\n", "page_test.go": src}), n)
	// Only the comparison operand is markup a test asserts on; the
	// failure messages, the subtest name and the TB log are prose.
	wantHits(t, res, n, hitAt(src, `"ui-button" ==`, "page_test.go", "class ui-button"))
}

func TestClassesVarUsedAsClassHit(t *testing.T) {
	src := `package main

import "example.com/kit/ui"

func main() {
	cls := "ui-button"
	_ = ui.Attrs{"class": cls}
}
`
	// The variable's use is a class slot, not a marker sink, so its
	// initialiser is a hit.
	n := classesNote("ui-button")
	res := mustRunWithSinks(t, newWorkspace(t, defaultKit, map[string]string{"main.go": src}), n)
	wantHits(t, res, n, hitAt(src, `"ui-button"`, "main.go", "class ui-button"))
}

func TestClassesLongerTokenSilent(t *testing.T) {
	src := `package main

import "example.com/kit/ui"

func main() {
	_ = ui.Attrs{"class": "ui-button-radius"}
}
`
	// A longer token is a different class, not a BEM form.
	n := classesNote("ui-button")
	res := mustRunWithSinks(t, newWorkspace(t, defaultKit, map[string]string{"main.go": src}), n)
	wantHits(t, res, n)
}

func TestAttrsMapKey(t *testing.T) {
	src := `package main

import "example.com/kit/ui"

func main() {
	_ = ui.Attrs{"data-cui-signal": ""}
}
`
	n := attrsNote("data-cui-signal")
	res := mustRun(t, newWorkspace(t, defaultKit, map[string]string{"main.go": src}), n)
	wantHits(t, res, n, hitAt(src, `"data-cui-signal"`, "main.go", "attr data-cui-signal"))
}

func TestAttrsPrefixForm(t *testing.T) {
	src := `package main

import "example.com/kit/ui"

func main() {
	_ = ui.Attrs{
		"data-cui-toggle-open": "",
		"data-cui-toggle-close": "",
		"data-cui-other":       "",
	}
}
`
	n := attrsNote("data-cui-toggle-")
	res := mustRun(t, newWorkspace(t, defaultKit, map[string]string{"main.go": src}), n)
	wantHits(t, res, n,
		hitAt(src, `"data-cui-toggle-open"`, "main.go", "attr data-cui-toggle-"),
		hitAt(src, `"data-cui-toggle-close"`, "main.go", "attr data-cui-toggle-"))
}

func TestAttrsInsideMarkup(t *testing.T) {
	src := "package main\n" +
		"\n" +
		"func main() {\n" +
		"\t_ = `<input data-cui-signal=\"\" data-x-fui-signal=\"\">`\n" +
		"\t_ = `<input x-data-cui-signal=\"\" data-cui-signals=\"\">`\n" +
		"}\n"
	// The attribute inside markup matches; a longer name holding it on
	// either side does not.
	n := attrsNote("data-cui-signal")
	res := mustRun(t, newWorkspace(t, defaultKit, map[string]string{"main.go": src}), n)
	wantHits(t, res, n, hitAt(src, "`<input", "main.go", "attr data-cui-signal"))
}

// go/types records no constant for a struct tag or an import path, and
// that alone keeps the strings matcher off them.
func TestStringsSkipTagsAndImportPaths(t *testing.T) {
	src := "package main\n" +
		"\n" +
		"import _ \"data-cui-signal/btn-old\"\n" +
		"\n" +
		"type S struct {\n" +
		"\tA string `json:\"data-cui-signal\" class:\"btn-old\"`\n" +
		"\tB string `btn-old`\n" +
		"}\n" +
		"\n" +
		"func main() { _ = S{} }\n"
	attrs := attrsNote("data-cui-signal")
	classes := classesNote("btn-old")
	res := mustRun(t, newWorkspace(t, nil, map[string]string{
		"go.mod":         "module data-cui-signal\n\ngo 1.27.0\n",
		"main.go":        src,
		"btn-old/pkg.go": "package pkg\n",
	}), attrs, classes)
	if !res.TypeChecked {
		t.Fatalf("app did not type-check: %v", hitStrs(res.Unexplained))
	}
	wantHits(t, res, attrs)
	wantHits(t, res, classes)
}

func TestAttrsRightBoundaries(t *testing.T) {
	src := "package main\n" +
		"\n" +
		"func main() {\n" +
		"\t_ = `<x data-cui-signal/>`\n" +
		"\t_ = `<x data-cui-signal>`\n" +
		"\t_ = `<x a/data-cui-signal >`\n" +
		"}\n"
	// "/" and ">" end the name; neither starts one.
	n := attrsNote("data-cui-signal")
	res := mustRun(t, newWorkspace(t, defaultKit, map[string]string{"main.go": src}), n)
	wantHits(t, res, n,
		hitAt(src, "`<x data-cui-signal/", "main.go", "attr data-cui-signal"),
		hitAt(src, "`<x data-cui-signal>", "main.go", "attr data-cui-signal"))
}

func TestAttrsProseMentionIsHit(t *testing.T) {
	src := `package main

func main() {
	_ = "see data-cui-signal docs"
}
`
	// The boundary rule (whitespace before and after) accepts a prose
	// mention; that is what the rule gives.
	n := attrsNote("data-cui-signal")
	res := mustRun(t, newWorkspace(t, defaultKit, map[string]string{"main.go": src}), n)
	wantHits(t, res, n, hitAt(src, `"see data-cui-signal`, "main.go", "attr data-cui-signal"))
}

func TestPropertiesVarRead(t *testing.T) {
	src := `package main

func main() {
	_ = "color: var(--color-muted)"
	_ = "color: var(--color-muted-2)"
	_ = "color: var(x--color-muted)"
}
`
	n := &upgrade.Note{Find: upgrade.Find{Strings: upgrade.StringMatch{Properties: []string{"--color-muted"}}}}
	res := mustRun(t, newWorkspace(t, defaultKit, map[string]string{"main.go": src}), n)
	// --color-muted-2 and x--color-muted are other names: both boundaries hold.
	wantHits(t, res, n, hitAt(src, `"color: var(--color-muted)"`, "main.go", "property --color-muted"))
}

func TestMatchRegex(t *testing.T) {
	src := `package main

func main() {
	_ = "X-Gofastr-Infinite-Cursor: 1"
	_ = "X-Other: 2"
}
`
	n := &upgrade.Note{Find: upgrade.Find{Strings: upgrade.StringMatch{
		Match: regexp.MustCompile(`^X-Gofastr-Infinite-Cursor:`),
	}}}
	res := mustRun(t, newWorkspace(t, defaultKit, map[string]string{"main.go": src}), n)
	wantHits(t, res, n,
		hitAt(src, `"X-Gofastr-Infinite-Cursor`, "main.go", "match ^X-Gofastr-Infinite-Cursor:"))
}

func TestClassesUnquotedClassAttr(t *testing.T) {
	src := "package main\n" +
		"\n" +
		"func main() {\n" +
		"\t_ = `<div class=ui-button>x</div>`\n" +
		"}\n"
	// An unquoted attribute value is valid HTML.
	n := classesNote("ui-button")
	res := mustRunWithSinks(t, newWorkspace(t, defaultKit, map[string]string{"main.go": src}), n)
	wantHits(t, res, n, hitAt(src, "`<div class=", "main.go", "class ui-button"))
}

func TestClassesReferenceInClassAttr(t *testing.T) {
	src := "package main\n" +
		"\n" +
		"func main() {\n" +
		"\t_ = `<div class=\"ui&#45;button\">x</div>`\n" +
		"}\n"
	// The browser decodes the reference: the class is ui-button.
	n := classesNote("ui-button")
	res := mustRunWithSinks(t, newWorkspace(t, defaultKit, map[string]string{"main.go": src}), n)
	wantHits(t, res, n, hitAt(src, "`<div class=", "main.go", "class ui-button"))
}

func TestClassesDuplicateClassAttrSilent(t *testing.T) {
	src := "package main\n" +
		"\n" +
		"func main() {\n" +
		"\t_ = `<div class=\"card\" class=\"ui-button\">x</div>`\n" +
		"}\n"
	// The browser keeps the first class attribute and drops the second.
	n := classesNote("ui-button")
	res := mustRunWithSinks(t, newWorkspace(t, defaultKit, map[string]string{"main.go": src}), n)
	wantHits(t, res, n)
}

func TestClassesSetenvValueHits(t *testing.T) {
	src := "package main\n" +
		"\n" +
		"import \"testing\"\n" +
		"\n" +
		"func TestX(t *testing.T) {\n" +
		"\tt.Setenv(\"APP_CLASS\", \"ui-button\")\n" +
		"\tt.Logf(\"ui-button %d\", 1)\n" +
		"\tt.Run(\"ui-button\", func(t *testing.T) {})\n" +
		"}\n"
	// Setenv hands the value to the code under test; Logf and a
	// subtest name are prose.
	n := classesNote("ui-button")
	res := mustRunWithSinks(t, newWorkspace(t, defaultKit, map[string]string{"x_test.go": src}), n)
	wantHits(t, res, n, hitAt(src, "\"ui-button\")", "x_test.go", "class ui-button"))
}
