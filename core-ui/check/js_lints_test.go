package check

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func writeJS(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func findRepoRoot() (string, error) {
	cur, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if data, err := os.ReadFile(filepath.Join(cur, "go.mod")); err == nil && strings.Contains(string(data), "module github.com/DonaldMurillo/gofastr") {
			return cur, nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", os.ErrNotExist
		}
		cur = parent
	}
}

//gofastr:test-reads *.js
//gofastr:test-reads importers:github.com/DonaldMurillo/gofastr/core-ui/registry
func runtimeLintRoots(t *testing.T, runtimeDir string) []string {
	t.Helper()
	repoRoot, err := findRepoRoot()
	if err != nil {
		t.Skipf("can't locate repo root: %v", err)
	}
	files, err := shippedJSFiles(repoRoot, runtimeDir)
	if err != nil {
		t.Fatalf("walking shipped JS: %v", err)
	}
	behaviors, err := RegisteredBehaviorSources(repoRoot)
	if err != nil {
		t.Fatalf("enumerating behaviors: %v", err)
	}
	for _, b := range behaviors {
		if !slices.Contains(files, b) {
			t.Fatalf("registered behaviour %s is outside lint walk", b)
		}
	}
	return append([]string{runtimeDir}, files...)
}

func shippedJSFiles(repoRoot, runtimeDir string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(repoRoot, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if path == runtimeDir || (path != repoRoot && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") ||
				name == "vendor" || name == "node_modules" || name == "testdata" || name == "dist")) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(name, ".js") {
			out = append(out, path)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	top, err := filepath.Glob(filepath.Join(runtimeDir, "*.js"))
	return append(out, top...), err
}

func scratchTree(t *testing.T) (string, func(rel, body string)) {
	t.Helper()
	root := t.TempDir()
	return root, func(rel, body string) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func relSet(t *testing.T, root string, files []string) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, f := range files {
		r, err := filepath.Rel(root, f)
		if err != nil {
			t.Fatal(err)
		}
		out[filepath.ToSlash(r)] = true
	}
	return out
}

const registeringGo = `package a

import (
	_ "embed"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
)

//go:embed beh.js
var js string

//go:embed asset.js
var asset string

var _ = registry.RegisterBehavior("a", js, registry.Markers("[data-a]"))
var _ = asset
`

func TestLintNoVarJS_FlagsBareVar(t *testing.T) {
	res, err := LintNoVarJS(writeRuntimeFixture(t, "bad.js", "'use strict';\nvar x = 1;\nconst y = 2;"))
	if err != nil || len(res.Violations) != 1 || res.Violations[0].Line != 2 {
		t.Fatalf("want 1 violation on line 2, got %+v err=%v", res, err)
	}
}

func TestLintNoVarJS_IgnoresIdentifierLookalikes(t *testing.T) {
	if res, err := LintNoVarJS(writeRuntimeFixture(t, "ok.js", "'use strict';\nconst vary = 1; const variety = 2; const myvar = 3; const varX = 4;")); err != nil || len(res.Violations) != 0 {
		t.Errorf("unexpected violations: %v %v", res, err)
	}
}

func TestLintNoVarJS_IgnoresStringsAndComments(t *testing.T) {
	if res, err := LintNoVarJS(writeRuntimeFixture(t, "comments.js", "'use strict';\n// var x = 1;\n/* var y = 2; */\nconst a = 'var z = 3'; const b = \"var z = 4\"; const c = `var z = 5`;")); err != nil || len(res.Violations) != 0 {
		t.Errorf("unexpected violations: %v %v", res, err)
	}
}

func TestLintNoVarJS_HonorsIgnoreDirective(t *testing.T) {
	if res, err := LintNoVarJS(writeRuntimeFixture(t, "legacy.js", "//check-novar:ignore-file\n'use strict';\nvar x = 1;")); err != nil || len(res.Violations) != 0 {
		t.Errorf("ignore-file failed: %v %v", res, err)
	}
}

func TestLintNoVarJS_FlagsMidLineVar(t *testing.T) {
	if res, err := LintNoVarJS(writeRuntimeFixture(t, "loop.js", "for (var i = 0; i < 10; i++) console.log(i);")); err != nil || len(res.Violations) != 1 {
		t.Fatalf("want 1 violation, got %v %v", res, err)
	}
}

//gofastr:test-reads core-ui/runtime/
func TestLintNoVarJS_RepoIsClean(t *testing.T) {
	root := repoRoot(t)
	runtimeDir := filepath.Join(root, "core-ui", "runtime")
	if _, err := os.Stat(runtimeDir); err != nil {
		t.Skipf("runtime dir missing: %v", err)
	}
	if res, err := LintNoVarJSRecursive(runtimeDir); err != nil || res.HasErrors() {
		t.Errorf("runtime JS contains var: err=%v\n%s", err, res.Error())
	}
	if res, err := LintNoVarJSFiles(runtimeLintRoots(t, runtimeDir)[1:]...); err != nil || res.HasErrors() {
		t.Errorf("behavior JS contains var: err=%v\n%s", err, res.Error())
	}
}

func TestNoVarJS_SeesInsideTemplateInterpolations(t *testing.T) {
	for _, c := range []struct {
		name, src string
		want      int
	}{
		{"var inside", "const s = `a ${ (() => { var leaked = 1; return leaked })() } b`;\n", 1},
		{"nested braces", "const s = `${ {a: (() => { var x = 1; return x })()} }`;\n", 1},
		{"clean", "const s = `a ${ let0 } b`;\nlet let0 = 1;\n", 0},
		{"template text", "const s = `var x = 1`;\n", 0},
		{"string inside", "const s = `a ${\"var x = 1\"} b`;\n", 0},
		{"comment inside", "const s = `${ /* var x = 1 */ 0 }`;\n", 0},
		{"brace in string", "const s = `${ \"}\" }`;\nlet ok = 1;\n", 0},
		{"var after brace in string", "const s = `${ \"}\" }`;\nvar leaked = 1;\n", 1},
		{"brace in line comment", "const s = `${ // }\nvar detected = 1\n}`;\n", 1},
		{"escaped quote", "const s = `${ \"\\\"}\"; var detected = 1 }`;\n", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			if res, err := LintNoVarJS(writeRuntimeFixture(t, "a.js", c.src)); err != nil || len(res.Violations) != c.want {
				t.Errorf("got %d want %d err=%v", len(res.Violations), c.want, err)
			}
		})
	}
}

func TestNoVarDirectiveMustBeAnchored(t *testing.T) {
	for name, body := range map[string]string{
		"string.js": "const hint = 'add //check-novar:ignore-file to opt out';\nvar x = 1;\n",
		"prose.js":  "// files may carry //check-novar:ignore-file in an emergency\nvar x = 1;\n",
		"trail.js":  "var x = 1; //check-novar:ignore-file\n",
	} {
		if res, err := LintNoVarJS(writeRuntimeFixture(t, name, body)); err != nil || len(res.Violations) == 0 {
			t.Errorf("%s: quoted directive opted file out", name)
		}
	}
	if res, _ := LintNoVarJS(writeRuntimeFixture(t, "spaced.js", "  // check-novar:ignore-file\r\nvar x = 1;\n")); len(res.Violations) != 0 {
		t.Errorf("spaced CRLF directive ignored: %v", res.Violations)
	}
}

func TestProbe_VarInsideTemplateInterpolationIsMissed(t *testing.T) {
	if res, err := LintNoVarJS(writeRuntimeFixture(t, "tpl.js", "const s = `${(function(){ var sneaky = 1; return sneaky })()}`;\n")); err != nil || !res.HasErrors() {
		t.Error("var inside template interpolation passed")
	}
}

func TestProbe_VarInsideRegexLiteralFalsePositives(t *testing.T) {
	if res, err := LintNoVarJS(writeRuntimeFixture(t, "re.js", "const isVarDecl = /var\\s+\\w+/.test(line);\n")); err != nil || res.HasErrors() {
		t.Errorf("regex literal false positive: %v %v", res, err)
	}
}

func TestProbe_DivisionDoesNotHideVar(t *testing.T) {
	res, err := LintNoVarJS(writeRuntimeFixture(t, "div.js", "const avg = total / count;\nvar leak = 1;\nconst r = (a) / 2 / b;\nvar leak2 = 2;\n"))
	if err != nil || !strings.Contains(res.Error(), "div.js:2:") || !strings.Contains(res.Error(), "div.js:4:") {
		t.Fatalf("vars after division missed: %v %v", res, err)
	}
}

func TestProbe_RegexAfterKeywordAndInClassIsQuiet(t *testing.T) {
	if res, err := LintNoVarJS(writeRuntimeFixture(t, "re2.js", "function f(s) { return /var x/.test(s) || /[/]var/gi.test(s); }\nconst k = typeof /var/;\n")); err != nil || res.HasErrors() {
		t.Fatalf("regex literal flagged: %v %v", res, err)
	}
}

func TestRegexEscapedNewlineKeepsLineNumbers(t *testing.T) {
	if res, err := LintNoVarJS(writeRuntimeFixture(t, "nl.js", "const r = /a\\\nb/;\nconst c = 1;\nvar leak = 2;\n")); err != nil || !strings.Contains(res.Error(), "nl.js:4:") {
		t.Fatalf("line 4 missed: %v %v", res, err)
	}
}

//gofastr:test-reads importers:github.com/DonaldMurillo/gofastr/core-ui/registry
func TestRegisteredBehaviorSources_FindsTheTreesModules(t *testing.T) {
	root := repoRoot(t)
	files, err := RegisteredBehaviorSources(root)
	if err != nil {
		t.Fatal(err)
	}
	rel := relSet(t, root, files)
	for _, want := range []string{
		"framework/headless/behavior.js", "framework/headless/tree.js", "framework/headless/sortablelist.js",
		"framework/headless/sortabledrag.js", "framework/headless/multiselect.js", "framework/headless/controls.js",
		"framework/headless/collections.js", "framework/headless/wizard.js", "framework/headless/feedback.js",
		"framework/headless/copy.js", "framework/headless/bell.js", "framework/headless/selectioncopy.js",
		"framework/headless/navigation.js", "examples/site/behavior_ping.js", "core-ui/localdb/localdb.js",
		"core-ui/live/live.js", "core-ui/live/liveregion.js", "core-ui/live/livewrite.js",
		"framework/localentity/localentity.js", "framework/localentity/localform.js",
	} {
		if !rel[want] {
			t.Errorf("missing registered behaviour %s", want)
		}
	}
}

func TestRegisteredBehaviorSourcesNormalizesRoot(t *testing.T) {
	root, write := scratchTree(t)
	for _, p := range []string{"", ".app/"} {
		write(p+"a.go", registeringGo)
		write(p+"beh.js", "export const behavior = {};\n")
		write(p+"asset.js", "export const asset = {};\n")
	}
	t.Chdir(root)
	for _, spelling := range []string{".", "./", ".app/"} {
		if files, err := RegisteredBehaviorSources(spelling); err != nil || len(files) != 1 || filepath.Base(files[0]) != "beh.js" {
			t.Errorf("root=%q files=%v err=%v", spelling, files, err)
		}
	}
}

func TestRegisteredBehaviorSources_FollowsTheRegisteredVariable(t *testing.T) {
	root, write := scratchTree(t)
	write("a/beh.go", registeringGo)
	write("a/beh.js", "(function () { 'use strict'; })();\n")
	write("a/asset.js", "var legacy = 1;\n")
	files, err := RegisteredBehaviorSources(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := relSet(t, root, files); len(got) != 1 || !got["a/beh.js"] {
		t.Fatalf("found %v, want only a/beh.js", files)
	}
}

func TestRegisteredBehaviorSources_SkipsWhatTheWalkersSkip(t *testing.T) {
	root, write := scratchTree(t)
	for _, dir := range []string{"vendor/x", "node_modules/x", "testdata/x", ".hidden/x"} {
		write(dir+"/beh.go", registeringGo)
		write(dir+"/beh.js", "var legacy = 1;\n")
		write(dir+"/asset.js", "")
	}
	write("c/beh_test.go", strings.Replace(registeringGo, "package a", "package c", 1))
	write("c/beh.js", "var legacy = 1;\n")
	write("c/asset.js", "")
	if files, err := RegisteredBehaviorSources(root); err != nil || len(files) != 0 {
		t.Fatalf("found %v err=%v", files, err)
	}
}

func TestRegisteredBehaviorSources_ReportsOneFileOnce(t *testing.T) {
	root, write := scratchTree(t)
	write("a/beh.go", registeringGo)
	write("a/again.go", strings.Replace(registeringGo, `"a", js`, `"a-again", js`, 1))
	write("a/beh.js", "(function () { 'use strict'; })();\n")
	write("a/asset.js", "")
	if files, err := RegisteredBehaviorSources(root); err != nil || len(files) != 1 {
		t.Fatalf("expected 1 file, got %v err=%v", files, err)
	}
}

func TestRegisteredBehaviorSources_ReadsADirectiveAsGoDoes(t *testing.T) {
	root, write := scratchTree(t)
	write("a/beh.go", "package a\nimport (_ \"embed\"; reg \"github.com/DonaldMurillo/gofastr/core-ui/registry\")\nvar (\n\t//go:embed \"behavior ping.js\"\n\tjs []byte\n\t//go:embed other.txt\n\tother string\n)\nvar _ = reg.RegisterBehavior(\"a\", string(js))\nvar _ = other\n")
	write("a/behavior ping.js", "(function () { 'use strict'; })();\n")
	write("a/other.txt", "")
	files, err := RegisteredBehaviorSources(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := relSet(t, root, files); len(got) != 1 || !got["a/behavior ping.js"] {
		t.Fatalf("found %v, want a/behavior ping.js", files)
	}
}

func TestRegisteredBehaviorSources_RefusesWhatItCannotRead(t *testing.T) {
	for name, src := range map[string]string{
		"literal":      "package a\nimport \"github.com/DonaldMurillo/gofastr/core-ui/registry\"\nvar _ = registry.RegisterBehavior(\"a\", \"(function () {})()\")\n",
		"no directive": "package a\nimport \"github.com/DonaldMurillo/gofastr/core-ui/registry\"\nvar js = \"(function () {})()\"\nvar _ = registry.RegisterBehavior(\"a\", js)\n",
		"missing file": "package a\nimport (_ \"embed\"; \"github.com/DonaldMurillo/gofastr/core-ui/registry\")\n//go:embed gone.js\nvar js string\nvar _ = registry.RegisterBehavior(\"a\", js)\n",
	} {
		t.Run(name, func(t *testing.T) {
			root, write := scratchTree(t)
			write("a/beh.go", src)
			if _, err := RegisteredBehaviorSources(root); err == nil {
				t.Fatalf("%s returned no error", name)
			}
		})
	}
}

func TestRegisteredBehaviorSources_ResolvesTheRegistryImport(t *testing.T) {
	root, write := scratchTree(t)
	write("alias/beh.go", "package alias\nimport (_ \"embed\"; reg \"github.com/DonaldMurillo/gofastr/core-ui/registry\")\n//go:embed beh.js\nvar js string\nvar _ = reg.RegisterBehavior(\"alias\", js)\n")
	write("alias/beh.js", "")
	write("dot/beh.go", "package dot\nimport (_ \"embed\"; . \"github.com/DonaldMurillo/gofastr/core-ui/registry\")\n//go:embed beh.js\nvar js string\nvar _ = RegisterBehavior(\"dot\", js)\n")
	write("dot/beh.js", "")
	write("other/beh.go", "package other\nimport \"example.com/elsewhere/registry\"\nvar _ = registry.RegisterBehavior(\"other\", \"(function () {})()\")\n")
	write("local/beh.go", "package local\nfunc RegisterBehavior(name, src string) int { return 0 }\nvar _ = RegisterBehavior(\"local\", \"(function () {})()\")\n")
	write("noimport/beh.go", "package noimport\ntype r struct{}\nfunc (r) RegisterBehavior(name, src string) int { return 0 }\nvar _ = r{}.RegisterBehavior(\"method\", \"(function () {})()\")\n")
	files, err := RegisteredBehaviorSources(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := relSet(t, root, files); len(got) != 2 || !got["alias/beh.js"] || !got["dot/beh.js"] {
		t.Fatalf("found %v, want alias and dot only", files)
	}
}

func TestRegisteredBehaviorSources_ParsesPastACommentBeforeTheParen(t *testing.T) {
	root, write := scratchTree(t)
	write("a/beh.go", "package a\nimport (_ \"embed\"; \"github.com/DonaldMurillo/gofastr/core-ui/registry\")\n//go:embed beh.js\nvar js string\nvar _ = registry.RegisterBehavior /* the seam */ (\"a\", js)\n")
	write("a/beh.js", "")
	if files, err := RegisteredBehaviorSources(root); err != nil || len(files) != 1 {
		t.Fatalf("comment hid registration: %v err=%v", files, err)
	}
}

func TestRegisteredBehaviorSources_StripsTheAllPrefix(t *testing.T) {
	root, write := scratchTree(t)
	write("a/beh.go", "package a\nimport (_ \"embed\"; \"github.com/DonaldMurillo/gofastr/core-ui/registry\")\n//go:embed all:.behavior.js\nvar js string\nvar _ = registry.RegisterBehavior(\"a\", js)\n")
	write("a/.behavior.js", "")
	files, err := RegisteredBehaviorSources(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := relSet(t, root, files); len(got) != 1 || !got["a/.behavior.js"] {
		t.Fatalf("found %v, want a/.behavior.js", files)
	}
}

func TestLintNoVarJSFiles_HoldsARegisteredBehaviour(t *testing.T) {
	dir := writeRuntimeFixture(t, "beh.js", "(function () {\n  'use strict';\n  var NAME = 'x';\n})();\n")
	p := filepath.Join(dir, "beh.js")
	if res, err := LintNoVarJSFiles(p); err != nil || len(res.Violations) != 1 || res.Violations[0].Line != 3 {
		t.Fatalf("var not reported on line 3: %v %v", res, err)
	}
	if res, err := LintSelectorInterpolation(p); err != nil || res.HasErrors() {
		t.Fatalf("shape lint failed on file root: %v %v", res, err)
	}
}

func TestRegisteredBehaviorSources_ResolvesTarArchiveLookups(t *testing.T) {
	const behGo = "package a\nimport \"github.com/DonaldMurillo/gofastr/core-ui/registry\"\nvar js = behaviorsFS.MustString(\"beh.js\")\nvar _ = registry.RegisterBehavior(\"a\", js, registry.Markers(\"[data-a]\"))\n"
	const arcGo = "package a\nimport _ \"embed\"\n//go:embed behaviors.tar.gz\nvar archiveGZ []byte\n"
	root, write := scratchTree(t)
	write("a/archive.go", arcGo)
	write("a/beh.go", behGo)
	write("a/beh.js", "(function () { 'use strict'; })();\n")
	files, err := RegisteredBehaviorSources(root)
	if err != nil || !relSet(t, root, files)["a/beh.js"] || len(files) != 1 {
		t.Fatalf("found %v err=%v", files, err)
	}
	noArc, w1 := scratchTree(t)
	w1("a/beh.go", behGo)
	w1("a/beh.js", "(function () {})();\n")
	if _, err := RegisteredBehaviorSources(noArc); err == nil {
		t.Fatal("MustString without archive returned nil error")
	}
	missing, w2 := scratchTree(t)
	w2("a/archive.go", arcGo)
	w2("a/beh.go", strings.Replace(behGo, "beh.js", "gone.js", 1))
	if _, err := RegisteredBehaviorSources(missing); err == nil {
		t.Fatal("MustString with missing file returned nil error")
	}
}

func TestLayerPrefixAfterQuotedDivision(t *testing.T) {
	res, err := LintLayerPrefixJS("testdata/review-division.js")
	if err != nil {
		t.Fatal(err)
	}
	assertLines(t, res, []int{1, 2, 3, 4, 5})
}

func TestLintLayerPrefixJS_FiresOnKitLiteralsOnly(t *testing.T) {
	const src = "(function () {\n  'use strict';\n  // a comment naming fui-notification is prose\n  const item = document.createElement('div');\n  item.className = 'fui-toast-stack__item';\n  const err = field.querySelector('.fui-field__error');\n  btn.setAttribute('data-fui-open', 'x');\n  const tpl = `<span class=\"fui-copied\">${label}</span>`;\n  root.style.setProperty('--fui-surface', 'red');\n  const inset = 'var(--fui-section-menu-top, 1rem)';\n  // gofastr:allow(layerprefix) refusal\n  if (k.startsWith('data-fui-')) return;\n  // gofastr:allow(layerprefix)\n  if (k.startsWith('data-fui-x')) return;\n  const hook = '[data-hui-field]';\n  const cui = 'cui-visually-hidden';\n})();\n"
	res, err := LintLayerPrefixJS(writeRuntimeFixture(t, "mod.js", src))
	if err != nil {
		t.Fatal(err)
	}
	assertLines(t, res, []int{5, 6, 7, 8, 14})
	for _, v := range res.Violations {
		if !strings.Contains(v.Message, "[layer-prefix]") {
			t.Errorf("missing rule tag: %s", v.Message)
		}
	}
}

func TestLintLayerPrefixGo_FiresOnKitLiteralsOnly(t *testing.T) {
	dir := t.TempDir()
	writeTempGoFile(t, dir, "fx.go", "package fx\n\nimport \"strings\"\n\n// A comment naming fui-button is prose.\nvar a = \"fui-button\"\nvar b = \"--fui-button-radius\"\nvar c = \"data-fui-plugin\"\n\n// gofastr:allow(layerprefix) refusal\nvar d = \"data-fui-\"\n\n//gofastr:allow(layerprefix)\nvar e = \"fui-bare-marker\"\n\nvar f = \".fui-*\"\nvar g = \"[data-hui-field]\"\n\nfunc refuse(k string) bool {\n\treturn strings.HasPrefix(k, \"data-fui-\") //gofastr:allow(layerprefix) same-line\n}\n")
	writeTempGoFile(t, dir, "fx_test.go", "package fx\nvar probe = \"fui-anything\"\n")
	res, err := LintLayerPrefixGo(dir)
	if err != nil {
		t.Fatal(err)
	}
	assertLines(t, res, []int{6, 8, 14})
}

//gofastr:test-reads core-ui/runtime/ core-ui/**/*.go framework/headless/ importers:github.com/DonaldMurillo/gofastr/core-ui/registry
func TestLintLayerPrefix_RepoIsClean(t *testing.T) {
	root := repoRoot(t)
	jsRoots, err := LayerPrefixJSRoots(root)
	if err != nil || len(jsRoots) < 2 {
		t.Fatalf("JS roots=%v err=%v", jsRoots, err)
	}
	if js, err := LintLayerPrefixJS(jsRoots...); err != nil || js.HasErrors() {
		t.Errorf("JS layer-prefix: err=%v\n%s", err, js.Error())
	}
	if gores, err := LintLayerPrefixGo(LayerPrefixGoRoots(root)...); err != nil || gores.HasErrors() {
		t.Errorf("Go layer-prefix: err=%v\n%s", err, gores.Error())
	}
}

func TestLayerPrefixSkipsRegexQuotes(t *testing.T) {
	res, err := LintLayerPrefixJS(writeRuntimeFixture(t, "regexquote.js", "(function () {\n  'use strict';\n  const v = btn.getAttribute('data-cui-x');\n  if (/['\"]/.test(v)) item.className = 'fui-toast-stack';\n  const tpl = 'plain';\n})();\n"))
	if err != nil {
		t.Fatal(err)
	}
	assertLines(t, res, []int{4})
}

func TestLegacyIdiomsFlagsEachShape(t *testing.T) {
	res, err := LintLegacyIdioms(writeRuntimeFixture(t, "old.js", "'use strict';\nout.push.apply(out, root.querySelectorAll(sel));\nconst kids = Array.prototype.slice.call(node.children);\nconst hit = Array.prototype.find.apply(list, [pred]);\nfunction wrap() { return orig.apply(this, arguments); }\nStore.prototype.get = function (k) { return this.m[k]; };\nStore.prototype = { get(k) { return this.m[k]; } };\nfunction fwd() { return orig(...arguments); }\nfunction opt() { return ready ? arguments : []; }\nfunction alt() { return ready ? cached || arguments : []; }\nfunction kind() { return ready ? typeof arguments : 'none'; }\n"))
	if err != nil {
		t.Fatal(err)
	}
	var lines []int
	for _, v := range res.Violations {
		lines = append(lines, v.Line)
	}
	slices.Sort(lines)
	if !slices.Equal(lines, []int{2, 3, 4, 5, 6, 7, 8, 9, 10, 11}) {
		t.Fatalf("got %v:\n%s", lines, res.Error())
	}
}

func TestLegacyIdiomsQuietOnModernForms(t *testing.T) {
	res, err := LintLegacyIdioms(writeRuntimeFixture(t, "new.js", "'use strict';\nout.push(...root.querySelectorAll(sel));\nconst kids = [...node.children];\nconst own = (o, k) => Object.prototype.hasOwnProperty.call(o, k);\ntry { HTMLFormElement.prototype.submit.call(form); } catch (_) {}\nfunction wrap(...a) { return orig.apply(this, a); }\nsend({ name: 'search', arguments: { q: 'hi' } });\nconst args = msg.arguments;\nconst maybe = msg?.arguments;\nconst call = { name: 'search', arguments: { q: 'hi' } };\nif (Store.prototype.get === undefined) {}\nif (Store.prototype === proto) {}\nconst rest = (...a) => a.length;\n// out.push.apply(out, list)\nconst s = 'Array.prototype.slice.call(x)';\nclass Store { get(k) { return this.m[k]; } }\n"))
	if err != nil || res.HasErrors() {
		t.Errorf("modern spellings flagged: %v %v", res, err)
	}
}

func TestLegacyIdiomsRepoIsClean(t *testing.T) {
	lintRuntimeRepo(t, "shipped JS uses a legacy idiom", LintLegacyIdioms)
}

const runtimeProseFixture = `(() => {
  'use strict';
  const NS = window.__gofastr;
  function failNav(path, err) {
    _showNavToast(err ? 'Could not load ' + path + ' (' + err.message + ')' : 'Could not load ' + path + ' — check your connection');
  }
  function notice(c, dismiss, root, kind, code, input) {
    c.setAttribute('aria-label', 'Notifications');
    dismiss.setAttribute('aria-label', 'Dismiss notification');
    root.textContent = kind === 'link' ? 'This panel cannot open links.' : 'This panel cannot submit this form.';
    input.placeholder = 'Search the docs';
    root.appendChild(document.createTextNode(` + "`${code} panels is the limit`" + `));
    NS._toastOrFallback({ variant: 'error', title: 'Request failed', body: 'Network error' });
    NS.toast({ variant: 'success', title: 'Changes saved' });
    NS._toastOrFallback?.({ variant: 'success', title: kind || 'Done' });
    root.textContent = 'Error: ' + code;
    root.textContent += 'Pick a file';
    root.textContent = input.value.length + ' chars';
    root.textContent = ms < 1000 ? ms + 'ms' : Math.round(ms / 1000) + 's';
  }
  function quiet(c, root, input, r, kind) {
    c.setAttribute('aria-label', say('runtime.notifications', 'Notifications'));
    c.setAttribute('data-cui-state', 'Loading');
    c.setAttribute('aria-label', c.getAttribute('data-label') || '');
    root.textContent = NS.say('runtime.request_failed_status', 'Request failed ({{status}})', { status: r.status });
    root.textContent = kind === 'a' ? 'data-hui-x' : 'runtime.key';
    input.placeholder = '';
    NS.toast({ variant: 'error', title: root.getAttribute(P + 'fail') || '' });
    NS._toastOrFallback({ variant: 'error', title: NS.say('runtime.request_failed', 'Request failed') });
    NS.toast({ variant: 'error', title: NS.say('runtime.request_failed', 'Request failed') });
    // gofastr:allow(runtimeprose) developer diagnostics
    root.textContent = 'Plugin host refused the frame';
    if (r.ok) root.title = 'Reload me';
  }
  function unreasoned(root) {
    // gofastr:allow(runtimeprose)
    root.textContent = 'A bare marker silences nothing';
  }
})();
`

func TestLintRuntimeProseFiresOnLiterals(t *testing.T) {
	res, err := LintRuntimeProse(writeRuntimeFixture(t, "prose.js", runtimeProseFixture))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"Could not load ", " — check your connection", "Notifications", "Dismiss notification",
		"This panel cannot open links.", "This panel cannot submit this form.", "Search the docs",
		"${code} panels is the limit", "Request failed", "Network error",
		"A bare marker silences nothing", "Reload me", "Changes saved", "Done",
		"Error: ", "Pick a file", " chars", "ms",
	}
	got := map[string]int{}
	for _, v := range res.Violations {
		lit, _, _ := strings.Cut(strings.TrimPrefix(v.Message, `[runtime-prose] "`), `"`)
		if !slices.Contains(want, lit) {
			t.Errorf("fired on quiet spelling %q: %s", lit, v.Message)
		}
		got[lit]++
	}
	for _, w := range want {
		if got[w] == 0 {
			t.Errorf("missing finding for %q", w)
		}
	}
	if got["Could not load "] != 2 || len(res.Violations) != len(want)+1 {
		t.Errorf("got %d findings, want %d", len(res.Violations), len(want)+1)
	}
}

func TestLintRuntimeProseReadsEveryReaderSink(t *testing.T) {
	const src = `(() => {
  if (!window.confirm('Discard your changes?')) return;
  alert('Upload failed');
  root.append('No results found');
  root.replaceChildren(icon, 'Nothing here yet');
  slider.setAttribute('aria-valuetext', 'Three of five');
  card.setAttribute('aria-roledescription', 'Draggable card');
  slider.ariaValueText = 'Three of five';
  card.ariaRoleDescription = 'Draggable card';
  dlg.ariaDescription = 'Press escape to close';
  node.nodeValue = 'Saved just now';
  NS.confirm(form, sub);
  params.append('_id', id);
  headers.append('Content-Type', 'application/json');
  root.append(make('div', { 'font-weight': '600' }, 'layout layer'));
  card.setAttribute('aria-roledescription', say('k.card', 'Draggable card'));
  h.append('Accept', 'text/event-stream');
  fd.append('Title', t);
  fd.append('Avatar', blob, 'Profile photo.png');
  new URLSearchParams().append('Sort', 'Newest first');
  row.append('Last saved: ', when);
  row.append(icon, 'Nothing here yet');
})();
`
	res, err := LintRuntimeProse(writeRuntimeFixture(t, "sinks.js", src))
	if err != nil {
		t.Fatal(err)
	}
	assertLines(t, res, []int{2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 21, 22})
}

func TestLintRuntimeProseRepoIsClean(t *testing.T) {
	root := repoRoot(t)
	runtimeDir := filepath.Join(root, "core-ui", "runtime")
	examples := filepath.Join(root, "examples") + string(filepath.Separator)
	testapps := filepath.Join(root, "internal", "testapps") + string(filepath.Separator)
	meridian := filepath.Join(examples, "meridian") + string(filepath.Separator)
	roots := slices.DeleteFunc(runtimeLintRoots(t, runtimeDir), func(p string) bool {
		return strings.HasPrefix(p, testapps) || (strings.HasPrefix(p, examples) && !strings.HasPrefix(p, meridian))
	})
	if res, err := LintRuntimeProse(roots...); err != nil || res.HasErrors() {
		t.Errorf("runtime JS writes reader-facing English outside say(): err=%v\n%s", err, res.Error())
	}
}

func TestRuntimeProseSkipsRegexQuotes(t *testing.T) {
	res, err := LintRuntimeProse(writeRuntimeFixture(t, "regexquote.js", "(function () {\n  'use strict';\n  const v = btn.getAttribute('data-cui-x');\n  NS.toast(/['\"]/.test(v) ? 'Save failed' : 'ok');\n})();\n"))
	if err != nil {
		t.Fatal(err)
	}
	assertLines(t, res, []int{4})
}

func TestAskWordsProseNeedsPhrase(t *testing.T) {
	res, err := LintRuntimeProse(writeRuntimeFixture(t, "ask.js", "window.confirm('Discard changes?');\nNS.askWords({message: 'Discard unsaved edits'});\nNS.askWords({message: NS.say('headless.leave_guard', 'You have unsaved changes.')});"))
	if err != nil {
		t.Fatal(err)
	}
	assertLines(t, res, []int{1, 2})
}

var (
	fragmentTopConst = regexp.MustCompile(`(?m)^  const\s+([A-Za-z_$][\w$]*)`)
	declKeywordTail  = regexp.MustCompile(`\b(?:const|let|var)\s*$`)
	listedBinding    = regexp.MustCompile(`^\s*([A-Za-z_$][\w$]*)\s*=`)
)

func TestJSLintsRefuseAMissingRoot(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent")
	lints := map[string]func(...string) (*Result, error){
		"adopted": LintAdoptedStylesSinks, "clipboard": LintClipboardAwait, "date": LintDateUTCYear, "form": LintFormClobber,
		"keyguard": LintKeyGuard, "layer": LintLayerPrefixJS, "legacy": LintLegacyIdioms, "number": LintNumberFill,
		"replace": LintReplaceFill, "prose": LintRuntimeProse, "selector": LintSelectorInterpolation, "registry": LintRegistryOwnProps,
		"response": LintResponseMountedAfterOK, "attribute": LintAttributePathSegments, "bare": LintSelectorBareArgGuarded,
		"cookie": LintCookieConcat, "module": LintModuleURLShape, "storage": LintStorageKeyRaw, "decode": LintDecodeURIRaw,
		"proto": LintProtoKeyWrite, "trusted": LintTrustedTypesSinks,
	}
	for _, name := range slices.Sorted(maps.Keys(lints)) {
		res, err := lints[name](missing)
		if res != nil || !errors.Is(err, fs.ErrNotExist) || !strings.HasPrefix(err.Error(), "runtime-shape lint: ") {
			t.Errorf("%s: got %v, %v; want a runtime-shape lint error wrapping fs.ErrNotExist", name, res, err)
		}
	}
}

func TestGoAndDirLintsNameWhatTheyCouldNotRead(t *testing.T) {
	root, write := scratchTree(t)
	write("bad.ui.go", "package broken\nfunc {\n")
	missing := filepath.Join(root, "absent")
	for _, tc := range []struct {
		name, path, prefix string
		lint               func(string) (*Result, error)
	}{
		{"novar", missing, "read dir: ", LintNoVarJS},
		{"novar recursive", missing, "", LintNoVarJSRecursive},
		{"scripts", missing, "read dir: ", LintNoInlineScripts},
		{"styles", missing, "read dir: ", LintNoInlineStyles},
		{"package", missing, "read dir: ", LintPackage},
		{"file", missing, "parse error: ", LintFile},
		{"a11y", missing, "parse error: ", LintA11yFile},
		{"css header", missing, "", LintPartialCSSHeaderWriter},
		{"novar files", missing, "read " + missing + ": ", func(p string) (*Result, error) { return LintNoVarJSFiles(p) }},
		{"layer go", missing, "layer-prefix lint: ", func(p string) (*Result, error) { return LintLayerPrefixGo(p) }},
	} {
		res, err := tc.lint(tc.path)
		if res != nil || !errors.Is(err, fs.ErrNotExist) || !strings.HasPrefix(err.Error(), tc.prefix) {
			t.Errorf("%s: got %v, %v; want prefix %q wrapping fs.ErrNotExist", tc.name, res, err, tc.prefix)
		}
	}
	bad := filepath.Join(root, "bad.ui.go")
	for _, tc := range []struct {
		name, prefix string
		lint         func(string) (*Result, error)
	}{
		{"scripts", "parse " + bad + ": ", LintNoInlineScripts},
		{"scripts recursive", "parse " + bad + ": ", LintNoInlineScriptsRecursive},
		{"styles recursive", "parse " + bad + ": ", LintNoInlineStylesRecursive},
		{"package", "parse error in bad.ui.go: ", LintPackage},
		{"layer go", "layer-prefix lint: " + bad + ":2:6: ", func(p string) (*Result, error) { return LintLayerPrefixGo(p) }},
	} {
		res, err := tc.lint(root)
		if res != nil || err == nil || !strings.HasPrefix(err.Error(), tc.prefix) {
			t.Errorf("%s on a file that does not parse: got %v, %v; want prefix %q", tc.name, res, err, tc.prefix)
		}
	}
	if scripts, styles, err := LintNoInlineRecursive(root); scripts != nil || styles != nil || err == nil || !strings.HasPrefix(err.Error(), "parse "+bad+": ") {
		t.Errorf("LintNoInlineRecursive = %v, %v, %v", scripts, styles, err)
	}
}

func TestLoadJSSourcesPrefersSrcAndFragAndSkipsVendoredTrees(t *testing.T) {
	root, write := scratchTree(t)
	for _, rel := range []string{
		"top.js", "src/b.js", "src/a.js", "src/notes.md", "frag/c.js", "src/vendor/v.js", "src/node_modules/n.js",
		"src/testdata/t.js", "src/.cache/h.js", "src/_gen/g.js", "src/deep/d.js", "flat/one.js", "flat/two.txt",
	} {
		write(rel, "let x = 1;\nlet y = 2;\n")
	}
	one := filepath.Join(root, "flat", "one.js")
	files, err := loadJSSources(root, one, one, filepath.Join(root, "flat", "two.txt"), filepath.Join(root, "flat"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range files {
		rel, _ := filepath.Rel(root, f.Path)
		got = append(got, filepath.ToSlash(rel))
	}
	if want := []string{"flat/one.js", "frag/c.js", "src/a.js", "src/b.js", "src/deep/d.js"}; !slices.Equal(got, want) {
		t.Errorf("loaded %v, want %v", got, want)
	}
	if f := files[0]; f.lineOf(0) != 1 || f.lineOf(11) != 2 || f.lineOf(len(f.Src)+50) != 3 {
		t.Errorf("lineOf = %d, %d, %d", f.lineOf(0), f.lineOf(11), f.lineOf(len(f.Src)+50))
	}
}

func topConstBindings(blank string, m []int) (names []string, offs []int) {
	names, offs = []string{blank[m[2]:m[3]]}, []int{m[2]}
	depth := 0
	for i := m[1]; i < len(blank) && depth >= 0; i++ {
		switch blank[i] {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			depth--
		case ';':
			if depth == 0 {
				return names, offs
			}
		case ',':
			if depth == 0 {
				if b := listedBinding.FindStringSubmatchIndex(blank[i+1:]); b != nil {
					names = append(names, blank[i+1+b[2]:i+1+b[3]])
					offs = append(offs, i+1+b[2])
				}
			}
		}
	}
	return names, offs
}

type constBinding struct {
	file string
	off  int
}

type topConst struct{ name, owner string }

func collectTopConsts(files []jsSource) (map[constBinding]bool, []topConst) {
	declared := map[constBinding]bool{}
	var tops []topConst
	for _, f := range files {
		for _, m := range fragmentTopConst.FindAllStringSubmatchIndex(f.Blank, -1) {
			names, offs := topConstBindings(f.Blank, m)
			for i, n := range names {
				declared[constBinding{f.Path, offs[i]}] = true
				tops = append(tops, topConst{n, filepath.Base(f.Path)})
			}
		}
	}
	return declared, tops
}

func fragmentConstWrites(files []jsSource) ([]string, int) {
	declared, tops := collectTopConsts(files)
	var writes []string
	for _, c := range tops {
		q := regexp.QuoteMeta(c.name)
		write := regexp.MustCompile(`(?:^|[^\w$.])(` + q + `)\s*(?:(?:\*\*|<<|>>>|>>|&&|\|\||\?\?|[-+*/%&|^])?=[^=>]|\+\+|--)|(?:\+\+|--)\s*(` + q + `)\b[^.]`)
		for _, f := range files {
			writes = appendConstWrites(writes, f, c, write, declared)
		}
	}
	slices.Sort(writes)
	return slices.Compact(writes), len(tops)
}

func appendConstWrites(writes []string, f jsSource, c topConst, write *regexp.Regexp, declared map[constBinding]bool) []string {
	for _, loc := range write.FindAllStringSubmatchIndex(f.Blank, -1) {
		at := loc[2]
		if at < 0 {
			at = loc[4]
		}
		if declared[constBinding{f.Path, at}] || declKeywordTail.MatchString(f.Blank[max(0, at-16):at]) {
			continue
		}
		writes = append(writes, fmt.Sprintf("%s:%d assigns %s, which %s declares const", filepath.Base(f.Path), f.lineOf(at), c.name, c.owner))
	}
	return writes
}

func TestFragmentConstWritesFlagged(t *testing.T) {
	dir := t.TempDir()
	writeJS(t, dir, "a.js", "  const shared = 1;\n  const routes = new Map();\n  const docEl = document.documentElement;\n  let free = 0;\n  const first = 1, second = { k: [1, 2] }, third = f(a, b);\n  const local = 1;\n  local = 2;\n")
	writeJS(t, dir, "b.js", "  shared = 2;\n  if (href.startsWith('//')) routes = new Map();\n  G.scan(docEl);\n  docEl = null;\n  ++shared;\n  free = 1;\n  obj.shared = 3;\n  if (shared === 1) {}\n  const inc = (shared) => shared + 1;\n  // shared = 4\n  const s = 'routes = x';\n  function f() {\n    const routes = [];\n  }\n  second = 2;\n  third += 1;\n")
	files, err := loadJSSources(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, consts := fragmentConstWrites(files)
	want := []string{
		"a.js:7 assigns local, which a.js declares const",
		"b.js:1 assigns shared, which a.js declares const",
		"b.js:15 assigns second, which a.js declares const",
		"b.js:16 assigns third, which a.js declares const",
		"b.js:2 assigns routes, which a.js declares const",
		"b.js:4 assigns docEl, which a.js declares const",
		"b.js:5 assigns shared, which a.js declares const",
	}
	if !slices.Equal(got, want) || consts != 9 {
		t.Errorf("writes=%v consts=%d", got, consts)
	}
}

//gofastr:test-reads core-ui/runtime/frag/
func TestFragmentConstsNeverReassigned(t *testing.T) {
	files, err := loadJSSources(filepath.Join(repoRoot(t), "core-ui", "runtime", "frag"))
	if err != nil {
		t.Fatal(err)
	}
	writes, consts := fragmentConstWrites(files)
	if consts == 0 || len(writes) != 0 {
		t.Errorf("consts=%d writes=%v", consts, writes)
	}
}

func TestRegisteredBehaviorSources_TarNegativeCases(t *testing.T) {
	behSrc := "package a\n\nimport \"github.com/DonaldMurillo/gofastr/core-ui/registry\"\n\nvar js = behaviorsFS.MustString(\"beh.js\")\nvar _ = registry.RegisterBehavior(\"a\", js)\n"

	for name, archiveGo := range map[string]string{
		"comment only":           "package a\n\n// not real: //go:embed behaviors.tar.gz\nvar x int\n",
		"string literal only":    "package a\n\nvar s = \"//go:embed behaviors.tar.gz\"\n",
		"non-targz embed + text": "package a\n\nimport _ \"embed\"\n\n//go:embed beh.js\nvar raw string\nvar note = \"behaviors.tar.gz\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			root, write := scratchTree(t)
			write("a/archive.go", archiveGo)
			write("a/beh.go", behSrc)
			write("a/beh.js", "(function () {})();\n")
			if _, err := RegisteredBehaviorSources(root); err == nil {
				t.Fatalf("%s: expected error without a real //go:embed *.tar.gz directive", name)
			}
		})
	}

	t.Run("entry is directory", func(t *testing.T) {
		root, write := scratchTree(t)
		write("a/archive.go", "package a\n\nimport _ \"embed\"\n\n//go:embed behaviors.tar.gz\nvar archiveGZ []byte\n")
		write("a/beh.go", "package a\n\nimport \"github.com/DonaldMurillo/gofastr/core-ui/registry\"\n\nvar js = behaviorsFS.MustString(\"sub\")\nvar _ = registry.RegisterBehavior(\"a\", js)\n")
		write("a/sub/file.js", "")
		if _, err := RegisteredBehaviorSources(root); err == nil {
			t.Fatal("MustString naming a directory returned no error")
		}
	})

	t.Run("intervening decl breaks blank-separated embed", func(t *testing.T) {
		root, write := scratchTree(t)
		write("a/archive.go", "package a\n\nimport _ \"embed\"\n\n//go:embed behaviors.tar.gz\n\nfunc nope() {}\nvar archiveGZ []byte\n")
		write("a/beh.go", behSrc)
		write("a/beh.js", "(function () {})();\n")
		if _, err := RegisteredBehaviorSources(root); err == nil {
			t.Fatal("directive separated by an intervening decl returned no error")
		}
	})
}

func TestRegisteredBehaviorSources_AcceptedArchiveEmbedLayouts(t *testing.T) {
	behSrc := "package a\n\nimport \"github.com/DonaldMurillo/gofastr/core-ui/registry\"\n\nvar js = behaviorsFS.MustString(\"beh.js\")\nvar _ = registry.RegisterBehavior(\"a\", js)\n"
	for _, tc := range []struct{ name, archive string }{
		{"blank line between directive and var", "package a\n\nimport _ \"embed\"\n\n//go:embed behaviors.tar.gz\n\nvar archiveGZ []byte\n"},
		{"directive between standalone var keyword and spec", "package a\n\nimport _ \"embed\"\n\nvar\n//go:embed behaviors.tar.gz\narchiveGZ []byte\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, write := scratchTree(t)
			write("a/archive.go", tc.archive)
			write("a/beh.go", behSrc)
			write("a/beh.js", "(function () { 'use strict'; })();\n")
			files, err := RegisteredBehaviorSources(root)
			if err != nil {
				t.Fatalf("archive //go:embed rejected: %v", err)
			}
			if got := relSet(t, root, files); len(got) != 1 || !got["a/beh.js"] {
				t.Fatalf("found %v, want only a/beh.js", files)
			}
		})
	}
}

func TestRegisteredBehaviorSources_EmbedDirectivePhysicalLines(t *testing.T) {
	t.Run("line directive reset before embed is accepted", func(t *testing.T) {
		root, write := scratchTree(t)
		write("a/beh.go", "package a\n\nimport (\n\t_ \"embed\"\n\n\t\"github.com/DonaldMurillo/gofastr/core-ui/registry\"\n)\n\n//line source.tmpl:1\n//go:embed beh.js\nvar js string\n\nvar _ = registry.RegisterBehavior(\"a\", js)\n")
		write("a/beh.js", "(function () { 'use strict'; })();\n")
		files, err := RegisteredBehaviorSources(root)
		if err != nil {
			t.Fatalf("//line-preceded //go:embed rejected: %v", err)
		}
		got := relSet(t, root, files)
		if len(got) != 1 || !got["a/beh.js"] {
			t.Fatalf("found %v, want only a/beh.js", files)
		}
	})

	t.Run("trailing same-line embed directive is rejected", func(t *testing.T) {
		root, write := scratchTree(t)
		write("a/beh.go", "package a\n\nimport (\n\t_ \"embed\"\n\n\t\"github.com/DonaldMurillo/gofastr/core-ui/registry\"\n)\n\nvar other = 1 //go:embed beh.js\nvar js string\n\nvar _ = registry.RegisterBehavior(\"a\", js)\nvar _ = other\n")
		write("a/beh.js", "(function () {})();\n")
		if _, err := RegisteredBehaviorSources(root); err == nil {
			t.Fatal("trailing same-line //go:embed directive returned no error")
		}
	})
}
