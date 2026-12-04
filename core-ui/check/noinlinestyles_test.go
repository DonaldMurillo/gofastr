package check

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeStyleFixture(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "fixture.go")
	if err := os.WriteFile(path, []byte("package fixture\n\n"+body), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestInlineStyleAllowMarkerSkipsBlankLines(t *testing.T) {
	source, err := os.ReadFile("testdata/review-inline-style.go.txt")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "fixture.go"), source, 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := LintNoInlineStyles(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Violations) != 1 || result.Violations[0].Line != 8 {
		t.Fatalf("want only the unmarked line 8, got %v", result.Violations)
	}
}

func TestLintNoInlineStyles_FlagsRawAttributeInString(t *testing.T) {
	dir := writeStyleFixture(t, `
var x = "<div style=\"color:red\">hi</div>"
`)
	res, err := LintNoInlineStyles(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !res.HasErrors() {
		t.Fatal("expected violation for raw style attribute, got none")
	}
	if !strings.Contains(res.Error(), "inline style") {
		t.Errorf("violation message missing expected phrase: %s", res.Error())
	}
}

func TestLintNoInlineStyles_FlagsBackticksLiteral(t *testing.T) {
	dir := writeStyleFixture(t, "var x = `<button style='padding:1rem'>x</button>`")
	res, err := LintNoInlineStyles(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !res.HasErrors() {
		t.Fatal("expected violation for backtick literal style attribute")
	}
}

// A deliberate, marked inline style: gofastr verify waives
// GOFASTR1804 on the marker, so the build gate must honour the same
// marker rather than forcing a whole-file ignore-file exemption.
func TestLintNoInlineStyles_HonorsAllowMarker(t *testing.T) {
	dir := writeStyleFixture(t, `
func f() string {
	//gofastr:allow(GOFASTR1804) the email preview mirrors per-message inline styles, see #212
	return "<div style=\"display: none\">x</div>"
}
`)
	res, err := LintNoInlineStyles(dir)
	if err != nil {
		t.Fatal(err)
	}
	if res.HasErrors() {
		t.Fatalf("marked inline style still reported: %s", res.Error())
	}
}

// The waiver names the rule by its code; a short name such as
// inlinestyle is no alias for it.
func TestLintNoInlineStyles_ShortNameIsNoWaiver(t *testing.T) {
	dir := writeStyleFixture(t, `
func f() string {
	//gofastr:allow(inlinestyle) a short name the lint does not read
	return "<div style=\"display: none\">x</div>"
}
`)
	res, err := LintNoInlineStyles(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !res.HasErrors() {
		t.Fatal("allow(inlinestyle) waived an inline style; only allow(GOFASTR1804) may")
	}
}

// The script lint's code is its sibling in the same helper; it must not
// waive a style.
func TestLintNoInlineStyles_ScriptCodeIsNoWaiver(t *testing.T) {
	dir := writeStyleFixture(t, `
func f() string {
	//gofastr:allow(GOFASTR1805) the inline-script rule's marker
	return "<div style=\"display: none\">x</div>"
}
`)
	res, err := LintNoInlineStyles(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !res.HasErrors() {
		t.Fatal("allow(GOFASTR1805) waived an inline style; only allow(GOFASTR1804) may")
	}
}

// The marker is rule-scoped: it waives the style rule, not whatever
// else the line carries.
func TestLintNoInlineStyles_AllowMarkerOtherRule(t *testing.T) {
	dir := writeStyleFixture(t, `
func f() string {
	//gofastr:allow(GOFASTR9999) a different rule's marker
	return "<div style=\"display: none\">x</div>"
}
`)
	res, err := LintNoInlineStyles(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !res.HasErrors() {
		t.Fatal("a marker naming another rule must not waive the style finding")
	}
}

func TestLintNoInlineStyles_FlagsAttrsMapKey(t *testing.T) {
	dir := writeStyleFixture(t, `
import _ "fmt"

var attrs = map[string]string{"style": "display:flex"}
`)
	res, err := LintNoInlineStyles(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !res.HasErrors() {
		t.Fatal("expected violation for \"style\" map key")
	}
}

func TestLintNoInlineStyles_AllowsClassAttribute(t *testing.T) {
	dir := writeStyleFixture(t, `
var x = "<div class=\"demo-modal-body\">hi</div>"
var y = map[string]string{"class": "demo-button-row"}
`)
	res, err := LintNoInlineStyles(dir)
	if err != nil {
		t.Fatal(err)
	}
	if res.HasErrors() {
		t.Errorf("class-only fixture should be clean, got: %s", res.Error())
	}
}

func TestLintNoInlineStyles_SkipsTestFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "thing_test.go"),
		[]byte(`package fixture

var x = "<div style=\"x\"></div>"
`), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := LintNoInlineStyles(dir)
	if err != nil {
		t.Fatal(err)
	}
	if res.HasErrors() {
		t.Errorf("_test.go files should be skipped, got: %s", res.Error())
	}
}

func TestLintNoInlineStyles_HonorsIgnoreDirective(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "fixture.go"),
		[]byte(`//check-csp:ignore-file
package fixture

var x = "<div style=\"x\"></div>"
`), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := LintNoInlineStyles(dir)
	if err != nil {
		t.Fatal(err)
	}
	if res.HasErrors() {
		t.Errorf("file-level ignore-directive should suppress, got: %s", res.Error())
	}
}

// TestLintNoInlineStyles_RepoIsClean mirrors the script linter's
// repo-clean test: run the inline-style check against the live tree
// and fail if any production file emits an inline style attribute.
// CI runs both.
//
//gofastr:test-reads *.go
func TestLintNoInlineStyles_RepoIsClean(t *testing.T) {
	root := repoRoot(t)
	res, err := LintNoInlineStylesRecursive(root)
	if err != nil {
		t.Fatal(err)
	}
	if res.HasErrors() {
		t.Errorf("repo contains inline style=\"…\" violations — `check-csp` would fail:\n%s",
			strings.TrimSpace(res.Error()))
	}
}

func TestLintNoInlineStyles_DoesNotFlagWordContainingStyle(t *testing.T) {
	dir := writeStyleFixture(t, `
var x = "Refer to lifestyle-section in the docs"
var y = "this stylesheet is fine"
`)
	res, err := LintNoInlineStyles(dir)
	if err != nil {
		t.Fatal(err)
	}
	if res.HasErrors() {
		t.Errorf("words containing 'style' substring should not match: %s", res.Error())
	}
}

// The computed-value spelling the string and composite scans cannot
// see: an attrs map built empty and filled with attrs["style"] = …
// ships exactly the attribute the CSP strips. The fixture is the
// pre-fix ui.FormFrame spelling verbatim; the detection must fire on
// it.
func TestLintNoInlineStyles_FlagsIndexAssignment(t *testing.T) {
	dir := writeStyleFixture(t, `
func frame(cfg struct{ width string }) string {
	attrs := map[string]string{"class": "fui-form-frame"}
	if w := cssLengthOr(cfg.width, ""); w != "" {
		attrs["style"] = "--ui-form-frame-side: " + w
	}
	return attrs["style"]
}

func cssLengthOr(s, fallback string) string { return s }
`)
	res, err := LintNoInlineStyles(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !res.HasErrors() {
		t.Fatal("expected violation for attrs[\"style\"] index assignment, got none")
	}
	if !strings.Contains(res.Error(), "index assignment") {
		t.Errorf("violation message missing expected phrase: %s", res.Error())
	}
}

// A non-string value keyed by "style" is metadata about the attribute
// name (a sanitizer denylist), not an emission of one; the index arm
// skips it exactly as the composite arm does.
func TestLintNoInlineStyles_SkipsNonStringValueIndex(t *testing.T) {
	dir := writeStyleFixture(t, `
var forbidden = map[string]bool{}

func mark() { forbidden["style"] = true }
`)
	res, err := LintNoInlineStyles(dir)
	if err != nil {
		t.Fatal(err)
	}
	if res.HasErrors() {
		t.Errorf("a bool-valued style key is metadata, not an emission: %s", res.Error())
	}
}

// Parentheses change no value: a wrapped string on either arm still
// ships the attribute, and a wrapped bool is still metadata.
func TestLintNoInlineStyles_SeesThroughParens(t *testing.T) {
	dir := writeStyleFixture(t, `
var forbidden = map[string]bool{}

func mark() { forbidden["style"] = (true) }

func frame(w string) map[string]string {
	attrs := map[string]string{}
	attrs["style"] = (computeStyle(w))
	return attrs
}

func card(w string) map[string]string {
	return map[string]string{"style": ("--x: " + w)}
}

func computeStyle(w string) string { return w }
`)
	res, err := LintNoInlineStyles(dir)
	if err != nil {
		t.Fatal(err)
	}
	msg := res.Error()
	if got := strings.Count(msg, "forbidden"); got != 2 {
		t.Fatalf("want the index and composite arms to fire once each and the bool to stay quiet; got %d:\n%s", got, msg)
	}
}
