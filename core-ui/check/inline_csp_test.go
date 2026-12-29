package check

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFixture(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func writeStyleFixture(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	writeFixture(t, dir, "fixture.go", "package fixture\n\n"+body)
	return dir
}

func lintScripts(t *testing.T, body string) *Result {
	t.Helper()
	dir := t.TempDir()
	writeFixture(t, dir, "x.go", "package x\n\n"+body)
	res, err := LintNoInlineScripts(dir)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func lintStyles(t *testing.T, body string) *Result {
	t.Helper()
	res, err := LintNoInlineStyles(writeStyleFixture(t, body))
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func requireNoInlineScripts(t *testing.T, name, body string) {
	t.Helper()
	dir := t.TempDir()
	writeFixture(t, dir, name, body)
	res, err := LintNoInlineScripts(dir)
	if err != nil {
		t.Fatal(err)
	}
	if res.HasErrors() {
		t.Errorf("expected no violations, got:\n%s", res.Error())
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := findRepoRoot()
	if err != nil {
		t.Skip("could not locate repo root")
	}
	return root
}

func parseAndScanScripts(t *testing.T, src string) *Result {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "fixture.go")
	writeFixture(t, dir, "fixture.go", src)
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, []byte(src), parser.AllErrors|parser.ParseComments)
	if err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	return ScanInlineScriptsIn(fset, file, path, []byte(src))
}

func TestLintNoInlineScripts_FlagsInlineBlock(t *testing.T) {
	if !lintScripts(t, "import \"github.com/DonaldMurillo/gofastr/core/render\"\nvar x = render.HTML(`<script>alert(1)</script>`)\n").HasErrors() {
		t.Fatal("expected violation for inline <script>")
	}
}

func TestLintNoInlineScripts_StyleCodeIsNoWaiver(t *testing.T) {
	if !lintScripts(t, "import \"github.com/DonaldMurillo/gofastr/core/render\"\nfunc f() render.HTML {\n\t//gofastr:allow(GOFASTR1804) the inline-style rule's marker\n\treturn render.HTML(`<script>alert(1)</script>`)\n}\n").HasErrors() {
		t.Fatal("allow(GOFASTR1804) waived an inline script")
	}
}

func TestLintNoInlineScripts_AllowsExternalSrc(t *testing.T) {
	requireNoInlineScripts(t, "ok.go", "package x\nimport \"github.com/DonaldMurillo/gofastr/core/render\"\nvar x = render.HTML(`<script src=\"/x.js\"></script>`)\n")
}

func TestLintNoInlineScripts_FlagsTagCallWithChildren(t *testing.T) {
	if !lintScripts(t, "import \"github.com/DonaldMurillo/gofastr/core/render\"\nvar _ = render.Tag(\"script\", nil, render.HTML(\"alert(1)\"))\n").HasErrors() {
		t.Fatal("expected violation for render.Tag(\"script\", ...) with children")
	}
}

func TestLintNoInlineScripts_AllowsTagCallWithSrc(t *testing.T) {
	requireNoInlineScripts(t, "ok.go", "package x\nimport \"github.com/DonaldMurillo/gofastr/core/render\"\nvar _ = render.Tag(\"script\", map[string]string{\"src\": \"/x.js\"})\n")
}

func TestLintNoInlineScripts_AllowsInertJSONType(t *testing.T) {
	requireNoInlineScripts(t, "ok.go", "package x\nimport \"github.com/DonaldMurillo/gofastr/core/render\"\nvar _ = render.Tag(\"script\", map[string]string{\"type\": \"application/json\"}, render.HTML(\"{\\\"x\\\":1}\"))\n")
}

func TestLintNoInlineScripts_AllowsInertJSONLiteral(t *testing.T) {
	requireNoInlineScripts(t, "ok.go", "package x\nimport \"github.com/DonaldMurillo/gofastr/core/render\"\nvar _ = render.HTML(`<script type=\"application/json\">{\"x\":1}</script>`)\n")
}

func TestLintNoInlineScripts_FlagsExecutableType(t *testing.T) {
	if !lintScripts(t, "import \"github.com/DonaldMurillo/gofastr/core/render\"\nvar _ = render.Tag(\"script\", map[string]string{\"type\": \"text/javascript\"}, render.HTML(\"alert(1)\"))\n").HasErrors() {
		t.Fatal("expected violation for text/javascript with body")
	}
}

func TestLintNoInlineScripts_SkipsTestFiles(t *testing.T) {
	requireNoInlineScripts(t, "bad_test.go", "package x\nimport \"github.com/DonaldMurillo/gofastr/core/render\"\nvar _ = render.HTML(`<script>alert(1)</script>`)\n")
}

func TestLintNoInlineScripts_HonorsIgnoreDirective(t *testing.T) {
	requireNoInlineScripts(t, "bad.go", "//check-csp:ignore-file\npackage x\nimport \"github.com/DonaldMurillo/gofastr/core/render\"\nvar _ = render.HTML(`<script>alert(1)</script>`)\n")
}

func TestLintNoInlineScripts_HonorsGofmtSpacedDirective(t *testing.T) {
	requireNoInlineScripts(t, "bad.go", "// check-csp:ignore-file\npackage x\nimport \"github.com/DonaldMurillo/gofastr/core/render\"\nvar _ = render.HTML(`<script>alert(1)</script>`)\n")
}

func TestCSPIgnoreDirectiveCRLF(t *testing.T) {
	for _, raw := range []string{"//check-csp:ignore-file\r\npackage x\r\n", "// check-csp:ignore-file\r\npackage x\r\n"} {
		if !hasCSPIgnoreDirective([]byte(raw)) {
			t.Fatalf("CRLF directive not recognized: %q", raw)
		}
	}
	if hasCSPIgnoreDirective([]byte("// check-csp:ignore-file\r trailing text\n")) {
		t.Fatal("embedded CR hid trailing text")
	}
}

func TestLintNoInlineScripts_ReportsLineNumber(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, dir, "bad.go", "package x\nimport \"github.com/DonaldMurillo/gofastr/core/render\"\nvar _ = render.HTML(\"ok\")\nvar _ = render.HTML(`<script>alert(1)</script>`)\n")
	res, err := LintNoInlineScripts(dir)
	if err != nil || !res.HasErrors() || res.Violations[0].Line != 4 {
		t.Fatalf("expected violation on line 4, got %+v err=%v", res, err)
	}
}

func TestLintNoInlineScriptsRecursive_WalksSubdirs(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "deep", "nested")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, sub, "bad.go", "package x\nvar _ = `<script>alert(1)</script>`\n")
	if res, err := LintNoInlineScriptsRecursive(root); err != nil || !res.HasErrors() {
		t.Fatalf("expected nested violation: %+v err=%v", res, err)
	}
}

//gofastr:test-reads *.go
func TestLintNoInlineScripts_RepoIsClean(t *testing.T) {
	if res, err := LintNoInlineScriptsRecursive(repoRoot(t)); err != nil || res.HasErrors() {
		t.Errorf("repo contains inline-<script> violations: err=%v\n%s", err, strings.TrimSpace(res.Error()))
	}
}

func TestSecurityScriptsEscapedLiteralBypass(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"plain", "package x\nvar s = \"<script>alert(1)</script>\"\n"},
		{"hex-escaped", "package x\nvar s = \"\\x3cscript>alert(1)\\x3c/script>\"\n"},
		{"unicode-escaped", "package x\nvar s = \"\\u003c\\u0073cript>alert(1)\\u003c\\u0073cript>\"\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFixture(t, dir, "fixture.go", tc.body)
			if res, err := LintNoInlineScripts(dir); err != nil || !res.HasErrors() {
				t.Errorf("escaped literal bypassed CSP gate: err=%v", err)
			}
		})
	}
}

func TestSecurityScriptsAttrNameAnchoring(t *testing.T) {
	for _, tc := range []struct {
		name, lit string
		wantBad   bool
	}{
		{"real src", `<script src="/a.js"></script>`, false},
		{"real inert type", `<script type="application/json">{"a":1}</script>`, false},
		{"data-src", `<script data-src="/a.js">alert(1)</script>`, true},
		{"data-type", `<script data-type="application/json">alert(1)</script>`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := &Result{}
			checkInlineScriptInString(tc.lit, 1, "fixture.go", res)
			if res.HasErrors() != tc.wantBad {
				t.Errorf("violations=%v wantBad=%v", res.Violations, tc.wantBad)
			}
		})
	}
}

func TestSecurityScriptsAllTagsClassified(t *testing.T) {
	for _, tc := range []struct{ name, lit string }{
		{"external first", "<script src=\"/a.js\"></script>\n<script>alert(1)</script>"},
		{"inert first", "<script type=\"application/json\">{\"a\":1}</script>\n<script>alert(1)</script>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := &Result{}
			checkInlineScriptInString(tc.lit, 1, "fixture.go", res)
			if !res.HasErrors() {
				t.Errorf("second <script> masked in %q", tc.lit)
			}
		})
	}
}

func TestSecurityMarkupCaseInsensitive(t *testing.T) {
	res := &Result{}
	checkInlineScriptInString("<SCRIPT>alert(1)</SCRIPT>", 1, "fixture.go", res)
	if !res.HasErrors() {
		t.Error("uppercase <SCRIPT> missed")
	}
	res2 := &Result{}
	checkInlineStyleInString(`<div STYLE="color:red">x</div>`, 1, "fixture.go", res2)
	if !res2.HasErrors() {
		t.Error("uppercase STYLE= missed")
	}
}

func TestSecurityStyleAttrSeparatorBypass(t *testing.T) {
	for _, lit := range []string{`<div style="color:red">x</div>`, `<img/src=x/style="color:red">`, `<div style=color:red>x</div>`, `<img/src=x/style='color:red'>`} {
		res := &Result{}
		checkInlineStyleInString(lit, 1, "fixture.go", res)
		if !res.HasErrors() {
			t.Errorf("style bypass missed: %q", lit)
		}
	}
}

func TestInlineStyleAllowMarkerSkipsBlankLines(t *testing.T) {
	source, err := os.ReadFile("testdata/review-inline-style.go.txt")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeFixture(t, dir, "fixture.go", string(source))
	if res, err := LintNoInlineStyles(dir); err != nil || len(res.Violations) != 1 || res.Violations[0].Line != 8 {
		t.Fatalf("want only line 8, got %+v err=%v", res, err)
	}
}

func TestLintNoInlineStyles_FlagsRawAttributeInString(t *testing.T) {
	res := lintStyles(t, `var x = "<div style=\"color:red\">hi</div>"`)
	if !res.HasErrors() || !strings.Contains(res.Error(), "inline style") {
		t.Fatalf("expected inline style violation, got %q", res.Error())
	}
}

func TestLintNoInlineStyles_FlagsBackticksLiteral(t *testing.T) {
	if !lintStyles(t, "var x = `<button style='padding:1rem'>x</button>`").HasErrors() {
		t.Fatal("expected violation for backtick style attr")
	}
}

func TestLintNoInlineStyles_HonorsAllowMarker(t *testing.T) {
	if res := lintStyles(t, "func f() string {\n\t//gofastr:allow(GOFASTR1804) email preview\n\treturn \"<div style=\\\"display: none\\\">x</div>\"\n}\n"); res.HasErrors() {
		t.Fatalf("marked inline style reported: %s", res.Error())
	}
}

func TestLintNoInlineStyles_ShortNameIsNoWaiver(t *testing.T) {
	if !lintStyles(t, "func f() string {\n\t//gofastr:allow(inlinestyle) short name\n\treturn \"<div style=\\\"display: none\\\">x</div>\"\n}\n").HasErrors() {
		t.Fatal("allow(inlinestyle) waived style")
	}
}

func TestLintNoInlineStyles_ScriptCodeIsNoWaiver(t *testing.T) {
	if !lintStyles(t, "func f() string {\n\t//gofastr:allow(GOFASTR1805) script rule\n\treturn \"<div style=\\\"display: none\\\">x</div>\"\n}\n").HasErrors() {
		t.Fatal("allow(GOFASTR1805) waived style")
	}
}

func TestLintNoInlineStyles_AllowMarkerOtherRule(t *testing.T) {
	if !lintStyles(t, "func f() string {\n\t//gofastr:allow(GOFASTR9999) other rule\n\treturn \"<div style=\\\"display: none\\\">x</div>\"\n}\n").HasErrors() {
		t.Fatal("other rule marker waived style")
	}
}

func TestStyleKeyValueShapes(t *testing.T) {
	const pre = "var css, on = \"gap:0\", true\nvar cfg struct{ Style string }\nvar list []string\n"
	for value, want := range map[string]int{
		`"display:flex"`: 1, `css`: 1, `(css)`: 1, `css + ";"`: 1, `cfg.Style`: 1, `list[0]`: 1, `string(css)`: 1,
		`true`: 0, `nil`: 0, `!on`: 0, `(false)`: 0, `struct{}{}`: 0,
	} {
		res := lintStyles(t, pre+"var attrs = map[string]any{\"STYLE\": "+value+"}\n")
		if len(res.Violations) != want || (want == 1 && (res.Violations[0].Line != 6 || !strings.HasPrefix(res.Violations[0].Message, `"style" key in HTML attrs forbidden`))) {
			t.Errorf("style: %s gave %d findings, want %d: %s", value, len(res.Violations), want, res.Error())
		}
	}
}

func TestScanInlineStylesInHonoursTheIgnoreDirective(t *testing.T) {
	scan := func(src string) *Result {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, "fixture.go", src, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		return ScanInlineStylesIn(fset, file, "fixture.go", []byte(src))
	}
	const body = "package fixture\n\nvar x = \"<div style=\\\"color:red\\\">hi</div>\"\n"
	res := scan(body)
	if len(res.Violations) != 1 || res.Violations[0].File != "fixture.go" || res.Violations[0].Line != 3 {
		t.Errorf("inline style finding = %+v", res.Violations)
	}
	if got := scan("// check-csp:ignore-file\n" + body); got != nil {
		t.Errorf("the ignore directive should skip the file, got %+v", got)
	}
	if ScanInlineStylesIn(nil, nil, "fixture.go", nil) != nil {
		t.Error("a file that was not parsed has no result")
	}
}

func TestLintNoInlineStyles_FlagsAttrsMapKey(t *testing.T) {
	if !lintStyles(t, `var attrs = map[string]string{"style": "display:flex"}`).HasErrors() {
		t.Fatal("expected violation for style map key")
	}
}

func TestLintNoInlineStyles_AllowsClassAttribute(t *testing.T) {
	if res := lintStyles(t, "var x = \"<div class=\\\"demo-modal-body\\\">hi</div>\"\nvar y = map[string]string{\"class\": \"demo-button-row\"}\n"); res.HasErrors() {
		t.Errorf("class-only fixture flagged: %s", res.Error())
	}
}

func TestLintNoInlineStyles_SkipsTestFiles(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, dir, "thing_test.go", "package fixture\nvar x = \"<div style=\\\"x\\\"></div>\"\n")
	if res, err := LintNoInlineStyles(dir); err != nil || res.HasErrors() {
		t.Errorf("_test.go should be skipped: %v %v", res, err)
	}
}

func TestLintNoInlineStyles_HonorsIgnoreDirective(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, dir, "fixture.go", "//check-csp:ignore-file\npackage fixture\nvar x = \"<div style=\\\"x\\\"></div>\"\n")
	if res, err := LintNoInlineStyles(dir); err != nil || res.HasErrors() {
		t.Errorf("ignore-directive failed: %v %v", res, err)
	}
}

//gofastr:test-reads *.go
func TestLintNoInlineStyles_RepoIsClean(t *testing.T) {
	if res, err := LintNoInlineStylesRecursive(repoRoot(t)); err != nil || res.HasErrors() {
		t.Errorf("repo contains inline style violations: err=%v\n%s", err, strings.TrimSpace(res.Error()))
	}
}

func TestLintNoInlineStyles_DoesNotFlagWordContainingStyle(t *testing.T) {
	if res := lintStyles(t, "var x = \"Refer to lifestyle-section\"\nvar y = \"this stylesheet is fine\"\n"); res.HasErrors() {
		t.Errorf("substring style flagged: %s", res.Error())
	}
}

func TestLintNoInlineStyles_FlagsIndexAssignment(t *testing.T) {
	res := lintStyles(t, "func frame(cfg struct{ width string }) string {\n\tattrs := map[string]string{\"class\": \"fui-form-frame\"}\n\tattrs[\"style\"] = \"--ui-form-frame-side: \" + cfg.width\n\treturn attrs[\"style\"]\n}\n")
	if !res.HasErrors() || !strings.Contains(res.Error(), "index assignment") {
		t.Fatalf("expected index assignment violation: %q", res.Error())
	}
}

func TestLintNoInlineStyles_SkipsNonStringValueIndex(t *testing.T) {
	if res := lintStyles(t, "var forbidden = map[string]bool{}\nfunc mark() { forbidden[\"style\"] = true }\n"); res.HasErrors() {
		t.Errorf("bool-valued style key flagged: %s", res.Error())
	}
}

func TestLintNoInlineStyles_SeesThroughParens(t *testing.T) {
	res := lintStyles(t, "var forbidden = map[string]bool{}\nfunc mark() { forbidden[\"style\"] = (true) }\nfunc frame(w string) map[string]string { attrs := map[string]string{}; attrs[\"style\"] = (computeStyle(w)); return attrs }\nfunc card(w string) map[string]string { return map[string]string{\"style\": (\"--x: \" + w)} }\nfunc computeStyle(w string) string { return w }\n")
	if got := strings.Count(res.Error(), "forbidden"); got != 2 {
		t.Fatalf("want 2 findings, got %d:\n%s", got, res.Error())
	}
}

func TestProbe_UppercaseStyleAttrIsMissed(t *testing.T) {
	if !lintStyles(t, `var x = "<div STYLE=\"color:red\">hi</div>"`).HasErrors() {
		t.Error("uppercase STYLE attribute passed")
	}
}

func TestProbe_UppercaseStyleMapKeyIsMissed(t *testing.T) {
	if !lintStyles(t, `var x = map[string]string{"Style": "color:red"}`).HasErrors() {
		t.Error("uppercase Style map key passed")
	}
}

func TestConcatScriptOpenTagFlagged(t *testing.T) {
	for _, body := range []string{
		"func f(js string) string { return \"<script>\" + js + \"</script>\" }\n",
		"func f(js string) string { return `<div><script type=\"module\">` + js + `</script></div>` }\n",
	} {
		if !lintScripts(t, body).HasErrors() {
			t.Errorf("concatenated inline script passed:\n%s", body)
		}
	}
}

func TestConcatExternalScriptPasses(t *testing.T) {
	if res := lintScripts(t, "func f(u string) string { return \"<script src=\\\"\" + u + \"\\\"></script>\" }\nfunc g(j string) string { return `<script type=\"application/json\">` + j + `</script>` }\n"); res.HasErrors() {
		t.Errorf("external/inert script flagged: %s", res.Error())
	}
}

func TestInlineImportMapFlagged(t *testing.T) {
	for _, body := range []string{
		"var m = `<script type=\"importmap\">{\"imports\":{}}</script>`\n",
		"import \"github.com/DonaldMurillo/gofastr/core/render\"\nvar _ = render.Tag(\"script\", map[string]string{\"type\": \"importmap\"}, render.HTML(\"{}\"))\n",
	} {
		if !lintScripts(t, body).HasErrors() {
			t.Errorf("inline import map passed:\n%s", body)
		}
	}
}

func TestConcatStyleAttrFlagged(t *testing.T) {
	for _, body := range []string{
		"func f(css string) string { return \"<div style=\\\"\" + css + \"\\\">\" }\n",
		"func f(css string) string { return `<p class=\"x\" style='` + css + `'>` }\n",
		"func f(css string) string { return \"<div style=\" + css + \">\" }\n",
	} {
		if !lintStyles(t, body).HasErrors() {
			t.Errorf("concatenated inline style passed:\n%s", body)
		}
	}
}

func TestStyleWordAtLiteralEndPasses(t *testing.T) {
	if res := lintStyles(t, "var a = \"data-cui-style=\\\"\"\nvar b = \"el.style = \"\nvar c = \"pick a style\"\n"); res.HasErrors() {
		t.Errorf("non-attribute style flagged: %s", res.Error())
	}
}

const cspMarkerFixture = `func f(body string) string {
	//gofastr:allow(GOFASTR1805) hashed first-paint script: the CSP carries its sha256
	return "<script>" + body + "</script>"
}

func g(body string) string { return "<script>" + body + "</script>" }

func h(body string) string {
	//gofastr:allow(GOFASTR1805)
	return "<script>" + body + "</script>"
}
`

func TestCSPMarkerWaivesOneScript(t *testing.T) {
	assertLines(t, lintScripts(t, cspMarkerFixture), []int{8, 12})
}

func TestScanInScriptsLeavesMarkerToVerify(t *testing.T) {
	assertLines(t, parseAndScanScripts(t, "package x\n\n"+cspMarkerFixture), []int{5, 8, 12})
}

func TestCSPDirectiveRequiresRealComment(t *testing.T) {
	for _, src := range []string{
		"package app\nvar doc = `\n//check-csp:ignore-file\n`\nvar markup = `<div style=\"display:none\"></div><script>alert(1)</script>`\n",
		"package app\n/*\n//check-csp:ignore-file\n*/\nvar markup = `<div style=\"display:none\"></div><script>alert(1)</script>`\n",
	} {
		dir := t.TempDir()
		writeFixture(t, dir, "page.go", src)
		if styles, err := LintNoInlineStyles(dir); err != nil || !styles.HasErrors() {
			t.Errorf("fake directive suppressed styles: %+v err=%v", styles, err)
		}
		if scripts, err := LintNoInlineScripts(dir); err != nil || !scripts.HasErrors() {
			t.Errorf("fake directive suppressed scripts: %+v err=%v", scripts, err)
		}
	}
}

func TestProseMentionRedNotOptOut(t *testing.T) {
	const prose = "// docs: opt a file out with // check-csp:ignore-file at the top\n"
	for _, tc := range []struct {
		name, src string
		wantErr   bool
	}{
		{"prose-style", prose + "package fixture\nvar x = \"<div style=\\\"color:red\\\">hi</div>\"\n", true},
		{"plain-style", "package fixture\nvar x = \"<div style=\\\"color:red\\\">hi</div>\"\n", true},
		{"live-style", "//check-csp:ignore-file\npackage fixture\nvar x = \"<div style=\\\"color:red\\\">hi</div>\"\n", false},
	} {
		dir := t.TempDir()
		writeFixture(t, dir, "fixture.go", tc.src)
		if res, err := LintNoInlineStyles(dir); err != nil || res.HasErrors() != tc.wantErr {
			t.Errorf("%s: hasErrors=%v want=%v err=%v", tc.name, res.HasErrors(), tc.wantErr, err)
		}
	}
	if res := parseAndScanScripts(t, prose+"package fixture\nvar s = \"<script>alert(1)</script>\"\n"); res == nil || !res.HasErrors() {
		t.Errorf("prose mention exempted ScanInlineScriptsIn: %+v", res)
	}
	if res := parseAndScanScripts(t, "package fixture\nvar s = \"<script>alert(1)</script>\"\n"); res == nil || !res.HasErrors() {
		t.Fatal("control script scan failed")
	}
	if res := parseAndScanScripts(t, "//check-csp:ignore-file\npackage fixture\nvar s = \"<script>alert(1)</script>\"\n"); res != nil {
		t.Errorf("live directive did not exempt ScanInlineScriptsIn: %+v", res)
	}
}

func TestRecursiveScriptsSkipDist(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"dist", "app"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
		writeFixture(t, filepath.Join(root, dir), "page.go", "package app\nvar page = `<script>alert(1)</script>`\n")
	}
	res, err := LintNoInlineScriptsRecursive(root)
	if err != nil || len(res.Violations) != 1 || filepath.Base(filepath.Dir(res.Violations[0].File)) != "app" {
		t.Fatalf("want one finding in app/, got %+v err=%v", res, err)
	}
}

func TestRecursiveStylesSkipBuildOutput(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"dist", "bin", "build", "tmp"} {
		if err := os.Mkdir(filepath.Join(root, name), 0o700); err != nil {
			t.Fatal(err)
		}
		writeFixture(t, filepath.Join(root, name), "bad.go", "package app\nvar page = `<div style=\"display:none\"></div>`\n")
	}
	if res, err := LintNoInlineStylesRecursive(root); err != nil || len(res.Violations) != 0 {
		t.Fatalf("build outputs scanned: %+v err=%v", res, err)
	}
	if res, err := LintNoInlineStylesRecursive(filepath.Join(root, "dist")); err != nil || len(res.Violations) != 1 {
		t.Fatalf("explicit dist root skipped: %+v err=%v", res, err)
	}
}

func TestBehaviorDiscoverySkipsBuildOutput(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"dist", "bin", "build", "tmp"} {
		if err := os.Mkdir(filepath.Join(root, name), 0o700); err != nil {
			t.Fatal(err)
		}
		writeFixture(t, filepath.Join(root, name), "bad.go", "package bad\nfunc { RegisterBehavior\n")
	}
	if paths, err := RegisteredBehaviorSources(root); err != nil || len(paths) != 0 {
		t.Fatalf("build output behavior parsed: %v err=%v", paths, err)
	}
}

func TestCombinedInlineWalkSkipsBuildOutputForBothLanes(t *testing.T) {
	root := t.TempDir()
	dist := filepath.Join(root, "dist")
	if err := os.Mkdir(dist, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, dist, "bad.go", "package app\nvar page = `<div style=\"display:none\"></div>`\nvar s = `<script>var x = 1;</script>`\n")
	if sc, st, err := LintNoInlineRecursive(root); err != nil || len(sc.Violations) != 0 || len(st.Violations) != 0 {
		t.Fatalf("build outputs scanned: sc=%+v st=%+v err=%v", sc, st, err)
	}
	if sc, st, err := LintNoInlineRecursive(dist); err != nil || len(sc.Violations) != 1 || len(st.Violations) != 1 {
		t.Fatalf("explicit dist root skipped: sc=%+v st=%+v err=%v", sc, st, err)
	}
}
