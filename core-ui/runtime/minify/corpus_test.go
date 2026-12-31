//gofastr:test-reads core-ui/runtime/src/

package minify

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMinifyRuntimeCorpus runs every embedded runtime source through
// the minifier and asserts:
//
//   - output is non-empty
//   - output is strictly smaller than input
//   - the minifier is idempotent: Minify(Minify(x)) == Minify(x)
//   - selected modules keep representative anchors (sanity against truncation)
//
// We deliberately do NOT compare raw punct counts against the input,
// comments and string literals contain `[`, `(`, `{` characters that
// legitimately disappear during minification. Idempotency is the
// stronger invariant: the minifier must reach a fixed point in one
// pass.
func TestMinifyRuntimeCorpus(t *testing.T) {
	root, err := repoRoot()
	if err != nil {
		t.Fatalf("repoRoot: %v", err)
	}

	anchors := map[string]string{
		"envelope.js": "data-cui-layout-slot",
		"rpc.js":      "data-cui-rpc-body",
		"sse.js":      "gofastr:sse-status",
	}
	srcDir := filepath.Join(root, "core-ui/runtime/src")
	files := listJSFiles(t, srcDir)

	for _, name := range files {
		anchor := anchors[name]
		delete(anchors, name)
		t.Run(name, func(t *testing.T) {
			checkCorpusFile(t, filepath.Join(srcDir, name), name, anchor)
		})
	}
	for name := range anchors {
		t.Errorf("no corpus module %s for anchor check", name)
	}
}

func listJSFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read src dir: %v", err)
	}
	var files []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".js") {
			files = append(files, e.Name())
		}
	}
	if len(files) == 0 {
		t.Fatalf("no .js modules under %s: the corpus would check nothing", dir)
	}
	return files
}

func checkCorpusFile(t *testing.T, path, name, anchor string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	src := string(raw)
	out := Minify(src)
	if out == "" {
		t.Fatalf("%s: minifier returned empty", name)
	}
	if len(out) >= len(src) {
		t.Errorf("%s: did not shrink (in=%d out=%d)", name, len(src), len(out))
	}
	if out2 := Minify(out); out2 != out {
		t.Errorf("%s: not idempotent (len1=%d len2=%d)", name, len(out), len(out2))
	}
	if anchor != "" && !strings.Contains(out, anchor) {
		t.Errorf("%s: anchor %q missing from minified output", name, anchor)
	}
}

// repoRoot walks upward from the package dir to find the gofastr
// repo root (the dir holding go.mod). The minify package lives at
// core-ui/runtime/minify so the root is three levels up.
func repoRoot() (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	dir := wd
	for range 8 {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", os.ErrNotExist
}

// correctnessCases are regressions for minifier bugs confirmed by
// executing raw vs minified code in node: a hang, dropped ASI
// newlines, fused tokens, regex/division confusion, dropped empty
// statements, missed line terminators, and a class field renamed by
// the const→let rewrite. Each input is a self-contained program whose
// completion value (or parse failure) exposes the bug, so
// TestMinifyCorrectnessNode can run raw and minified side by side.
// The `want` column pins the exact output for CI without node.
var correctnessCases = []struct {
	name, in, want string
}{
	// --- 1. presumed regex hits a newline: must fall back and advance ---
	// A second `/` on the line would close a misread regex, so these
	// pin the classification itself, not just the fallback.
	{"div after object literal", "x = {} / 2 / 1\nx", "x={}/2/1\nx"},
	{"div after keyword-named property", "var o={in:6};x = o.in / 2 / 3\nx", "var o={in:6};x=o.in/2/3\nx"},
	{"div after non-ascii ident", "var é = 6; x = é / 2 / 3\nx", "var é=6;x=é/2/3\nx"},
	{"regex fallback on newline", "var of = 4; x = of / 2\nx", "var of=4;x=of/2\nx"},
	{"regex fallback on CR", "var of = 4; x = of / 2\rx", "var of=4;x=of/2\nx"},

	// --- 2. newline after an expression-ending `}` ---
	{"arrow body newline", "const f = () => {}\ntypeof f", "let f=()=>{}\ntypeof f"},
	{"object literal newline", "var a = {x:1}\nvar b = a.x\nb", "var a={x:1}\nvar b=a.x\nb"},
	{"function expr newline", "var f = function(){ return 3 }\nf()", "var f=function(){return 3}\nf()"},
	{"class expr newline", "var C = class {}\nnew C() instanceof C", "var C=class{}\nnew C()instanceof C"},
	{"arrow body newline paren", "var g = () => {}\n(1)", "var g=()=>{}\n(1)"},
	// Statement-level `}` needs no separator; pin that the fix costs nothing there.
	{"function decl no newline", "function f(){}\nf()", "function f(){}f()"},
	{"block no newline", "if (1) {}\n2", "if(1){}2"},
	{"class decl no newline", "class A {}\nnew A() instanceof A", "class A{}new A()instanceof A"},
	{"async function decl no newline", "async function h(){}\nh() instanceof Promise", "async function h(){}h()instanceof Promise"},
	{"do-while no newline", "do {} while (0)\n3", "do{}while(0)3"},
	{"if body no newline", "if (1)\n  4", "if(1)4"},

	// --- 3. line-start characters that ASI depends on ---
	{"bang line start", "var a = 1\n!function(){ a = 2 }()\na", "var a=1\n!function(){a=2}()\na"},
	{"tilde line start", "var a = 1\n~a", "var a=1\n~a"},
	{"block line start", "var a = 1\n{ a = 2 }\na", "var a=1\n{a=2}a"},
	{"single quote line start", "var a = 1\n'abc'.length", "var a=1\n'abc'.length"},
	{"double quote line start", "var a = 1\n\"abc\".length", "var a=1\n\"abc\".length"},
	{"private field line start", "class A { a = 1\n #b = 2\n get b(){ return this.#b } }\nnew A().b", "class A{a=1\n#b=2\nget b(){return this.#b}}new A().b"},

	{"generator after class field", "class A { a\n*g(){ yield 1 } }\n[...new A().g()][0]", "class A{a\n*g(){yield 1}}[...new A().g()][0]"},
	{"leading-dot number line start", "var e = 1; e\n.5", "var e=1;e\n.5"},
	{"labelled block then regex", "foo: {}\n/ x/.test('x')", "foo:{}/ x/.test('x')"},

	// --- 4. token fusion ---
	{"regex then instanceof", "/a/ instanceof RegExp", "/a/ instanceof RegExp"},
	{"regex then in", "var o = {'/a/':1}; /a/ in o", "var o={'/a/':1};/a/ in o"},
	{"number space dot", "1 .toString()", "1 .toString()"},
	{"number newline dot", "1\n.toString()", "1 .toString()"},
	{"less-than bang", "var b = 2; 1 < !--b", "var b=2;1< !--b"},
	{"non-ascii after keyword", "var é = 5; typeof é", "var é=5;typeof é"},
	{"unicode escape after keyword", `var a = 7; typeof a`, `var a=7;typeof a`},
	{"braced unicode escape ident", `var \u{62} = 7; typeof \u{62}`, `var \u{62}=7;typeof \u{62}`},
	{"nbsp is whitespace", "var a = 1;a", "var a=1;a"},

	// --- 5. regex after the `)` of an if/while/for head ---
	{"regex after if head", "var s = 'a b', r = 0; if (s) / a/.test(s) && (r = 1)\nr", "var s='a b',r=0;if(s)/ a/.test(s)&&(r=1)\nr"},
	{"regex after while head", "var i = 0, r = 0; while (i++ < 1) / x y/.test('x y') && (r = 1)\nr", "var i=0,r=0;while(i++<1)/ x y/.test('x y')&&(r=1)\nr"},
	{"regex after for head", "var r = 0; for (var i = 0; i < 1; i++) / a b/.test('a b') && (r = 1)\nr", "var r=0;for(var i=0;i<1;i++)/ a b/.test('a b')&&(r=1)\nr"},
	{"division after grouping paren", "var a = 8, b = 2; (a) / b / 2", "var a=8,b=2;(a)/b/2"},
	{"division after keyword-named method call", "var o = {if: function(x){ return x }}; o.if(6) / 3", "var o={if:function(x){return x}};o.if(6)/3"},

	// --- 6. `;` before `}` that is an empty statement ---
	{"empty else body", "function f(x){ if (x) g(); else; }\nf(0)", "function f(x){if(x)g();else;}f(0)"},
	{"empty labelled statement", "function f(){ foo: ; }\nf()", "function f(){foo:;}f()"},

	// --- 7. CR, U+2028, U+2029 are line terminators ---
	{"return CR", "function f(){ return\r1 }\nf()", "function f(){return\n1}f()"},
	{"line comment ends at CR", "var a = 1//c\ra = 2\na", "var a=1\na=2\na"},
	{"line comment ends at LS", "var a = 1//c a = 2\na", "var a=1\na=2\na"},
	{"return LS", "function f(){ return 1 }\nf()", "function f(){return\n1}f()"},
	{"return PS", "function f(){ return 1 }\nf()", "function f(){return\n1}f()"},
	{"return CR in block comment", "function f(){ return/*\r*/1 }\nf()", "function f(){return\n1}f()"},

	// --- 8. const→let never touches a class element named const ---
	{"class field named const", "class A { const\n x = 1 }\nObject.keys(new A()).join()", "class A{const\nx=1}Object.keys(new A()).join()"},
	{"class expr field named const", "var C = class { const\n y = 2 }\nObject.keys(new C()).join()", "var C=class{const\ny=2}\nObject.keys(new C()).join()"},
	{"const in method body still rewritten", "class A { m(){ const x = 1; return x } }\nnew A().m()", "class A{m(){let x=1;return x}}new A().m()"},

	// --- template expressions keep their own context ---
	{"object literal in template expr", "var t = `${ {a:4}.a / 2 }`\nt", "var t=`${{a:4}.a/2}`\nt"},
}

func TestMinifyCorrectness(t *testing.T) {
	for _, c := range correctnessCases {
		t.Run(c.name, func(t *testing.T) {
			got := minifyWithin(t, c.in, 2*time.Second)
			if got != c.want {
				t.Errorf("\n  in:   %q\n  got:  %q\n  want: %q", c.in, got, c.want)
			}
		})
	}
}

// TestMinifyTerminates: a presumed regex that hits a newline used to
// fall back to `/` without advancing, re-reading the same byte forever
// while the output grew without bound. Each input runs under a
// deadline so a regression fails instead of hanging the suite.
func TestMinifyTerminates(t *testing.T) {
	for _, in := range []string{
		"x = {} / 2\n",
		"x = o.in / 2\n",
		"x = é / 2\n",
		"x = of / 2\n",
		"x = of / 2\r",
		"x = of / 2 ",
		"case / 2\n",
		"x = typeof / 2\n",
	} {
		minifyWithin(t, in, 2*time.Second)
	}
}

// minifyWithin runs Minify on a goroutine and fails the test (rather
// than hanging it) if it does not return within d.
func minifyWithin(t *testing.T, in string, d time.Duration) string {
	t.Helper()
	done := make(chan string, 1)
	go func() { done <- Minify(in) }()
	select {
	case out := <-done:
		return out
	case <-time.After(d):
		t.Fatalf("Minify(%q) did not return within %v", in, d)
		return ""
	}
}

// nodeHarness compiles and runs each raw/minified pair in a fresh vm
// context and reports, per pair, whether the minified program parses
// whenever the raw one does and finishes with the same completion
// value (or the same thrown error).
const nodeHarness = `
const vm = require('vm');
const fs = require('fs');
const pairs = JSON.parse(fs.readFileSync(process.argv[2], 'utf8'));
function outcome(src) {
  let script;
  try { script = new vm.Script(src); } catch (e) { return 'PARSE ' + e.name; }
  try {
    const v = script.runInNewContext({}, {timeout: 1000});
    const t = typeof v;
    return 'OK ' + t + ' ' + (t === 'function' || t === 'object' ? '' : String(v));
  } catch (e) { return 'THROW ' + String(e); }
}
const res = pairs.map(p => ({raw: outcome(p[0]), min: outcome(p[1])}));
process.stdout.write(JSON.stringify(res));
`

// TestMinifyCorrectnessNode executes every correctness case raw and
// minified in node and requires identical outcomes. Skipped when node
// is not installed; TestMinifyCorrectness covers the same cases in
// pure Go.
func TestMinifyCorrectnessNode(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	dir := t.TempDir()
	pairs := make([][2]string, len(correctnessCases))
	for i, c := range correctnessCases {
		pairs[i] = [2]string{c.in, minifyWithin(t, c.in, 2*time.Second)}
	}
	data, err := json.Marshal(pairs)
	if err != nil {
		t.Fatal(err)
	}
	pairsPath := filepath.Join(dir, "pairs.json")
	harness := filepath.Join(dir, "harness.js")
	if err := os.WriteFile(pairsPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(harness, []byte(nodeHarness), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, harness, pairsPath).Output()
	if err != nil {
		t.Fatalf("node: %v", err)
	}
	var res []struct{ Raw, Min string }
	if err := json.Unmarshal(out, &res); err != nil {
		t.Fatalf("decode node output: %v\n%s", err, out)
	}
	for i, c := range correctnessCases {
		r := res[i]
		if strings.HasPrefix(r.Raw, "PARSE") {
			t.Errorf("%s: raw input does not parse (%s); the case is vacuous", c.name, r.Raw)
			continue
		}
		if r.Raw != r.Min {
			t.Errorf("%s: outcome changed\n  raw: %q → %s\n  min: %q → %s", c.name, c.in, r.Raw, pairs[i][1], r.Min)
		}
	}
}

// The env contract behind Enabled: production wins by default, dev
// opts out, manual overrides trump env detection. decideEnabled is the
// uncached decision, so each row can set its own env.
func TestEnabledEnvTable(t *testing.T) {
	cases := []struct {
		env, dev, nomin, min string
		want                 bool
	}{
		{want: true},            // nothing set: production default
		{dev: "1", want: false}, // dev keeps sources raw
		{env: "production", dev: "1", want: true}, // a prod env beats a stray dev flag
		{env: "STAGING", dev: "1", want: true},
		{env: " live ", dev: "1", want: true},
		{env: "prod", dev: "1", want: true},
		{env: "development", dev: "true", want: false},
		{env: "production", nomin: "1", want: false}, // manual override wins
		{dev: "1", min: "1", want: true},
		{nomin: "1", min: "1", want: false}, // nominify checked first
	}
	for _, c := range cases {
		t.Setenv("GOFASTR_ENV", c.env)
		t.Setenv("GOFASTR_DEV", c.dev)
		t.Setenv("RUNTIME_NOMINIFY", c.nomin)
		t.Setenv("RUNTIME_MINIFY", c.min)
		if got := decideEnabled(); got != c.want {
			t.Errorf("env=%q dev=%q nominify=%q minify=%q: Enabled = %v, want %v", c.env, c.dev, c.nomin, c.min, got, c.want)
		}
	}
}

func TestMinify(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		// --- comments ---
		{"line comment", "a=1;// foo\nb=2;", "a=1;b=2;"},
		{"block comment", "a=1;/* foo */b=2;", "a=1;b=2;"},
		{"block comment with newline", "a=1;/* foo\nbar */b=2;", "a=1;b=2;"},
		{"trailing line comment no newline", "a=1;// foo", "a=1;"},
		{"comment between idents keeps space", "let/*x*/a=1;", "let a=1;"},
		// Block comment carrying a newline still counts for ASI when
		// it follows an ASI keyword.
		{"asi keyword + comment newline", "return/* x\ny */a", "return\na"},

		// --- whitespace collapse ---
		{"spaces around operator", "a  +  b", "a+b"},
		{"tabs around operator", "a\t+\tb", "a+b"},
		{"newline around operator", "a +\n  b", "a+b"},
		{"keep one space between idents", "let  a  =  1", "let a=1"},
		{"keep space between keyword and ident", "return foo", "return foo"},

		// --- string literals ---
		{"single quotes preserved", "x='a  b';", "x='a  b';"},
		{"double quotes preserved", "x=\"a  b\";", "x=\"a  b\";"},
		{"escaped quote in string", `x='a\'b';`, `x='a\'b';`},
		{"newline in string via escape", `x='a\nb';`, `x='a\nb';`},
		{"comment-looking text inside string", "x='// not a comment';", "x='// not a comment';"},
		{"string cut off after a backslash", "x='a\\", "x='a\\"},
		{"template escape keeps its payload", "x=`a\\`b  ${c}`;", "x=`a\\`b  ${c}`;"},
		{"template cut off after a backslash", "x=`a\\", "x=`a\\"},
		{"regex cut off after a backslash", "x=/a\\", "x=/a\\"},
		{"hex literal with separators", "x = 0xFF_FF + 1", "x=0xFF_FF+1"},
		{"binary and octal literals", "x = 0b1010 | 0O17", "x=0b1010|0O17"},
		{"bigint literal", "x = 10n * 2n", "x=10n*2n"},
		{"unicode escape in an identifier", `let \u0061b  =  1`, `let \u0061b=1`},
		{"stray backslash is one token", "x = a\\", "x=a\\"},
		{"division after a postfix increment", "x = a++ / 2", "x=a++/2"},
		{"regex after a control paren", "if (a) /re/.test(b)", "if(a)/re/.test(b)"},
		{"unary plus keeps its space", "x = a +  ++b", "x=a+ ++b"},
		{"comment between const and its binding", "const// c\n a = 1", "let\na=1"},

		// --- template literals ---
		{"template basic", "x=`a  b`;", "x=`a  b`;"},
		{"template with expr", "x=`a ${b+c} d`;", "x=`a ${b+c} d`;"},
		{"template nested", "x=`a${`b${c}d`}e`;", "x=`a${`b${c}d`}e`;"},
		{"template with whitespace in expr", "x=`a${ b  +  c }d`;", "x=`a${b+c}d`;"},

		// --- regex vs division ---
		{"regex after equals", "let r=/foo/g;", "let r=/foo/g;"},
		{"regex after paren", "x(/foo/);", "x(/foo/);"},
		{"regex after return", "return /foo/;", "return/foo/;"},
		{"division between idents", "x = a / b;", "x=a/b;"},
		{"regex with slash in class", "let r=/[/]/g;", "let r=/[/]/g;"},
		{"regex with escaped slash", `let r=/\//g;`, `let r=/\//g;`},

		// --- ASI hazards ---
		{"return newline preserved", "function f(){return\n  a\n}", "function f(){return\na}"},
		{"throw newline preserved", "throw\nnew Error()", "throw\nnew Error()"},
		{"break newline preserved", "for(;;){break\n}", "for(;;){break\n}"},
		{"continue newline preserved", "for(;;){continue\n}", "for(;;){continue\n}"},

		// --- identifier fusion guard ---
		{"keyword ident", "let a=1", "let a=1"},
		{"two keywords", "const await=1", "let await=1"},
		{"number ident", "if(1 in x){}", "if(1 in x){}"},

		// --- const → let ---
		{"const decl", "const a=1;f()", "let a=1;f()"},
		// (`let[a]` / `let{a}` at statement start still parse as
		// declarations, the spec forbids an ExpressionStatement from
		// starting with `let [`.)
		{"const destructuring obj", "const {a}=x", "let{a}=x"},
		{"const destructuring arr", "const [a]=x", "let[a]=x"},
		{"const in for-of", "for(const x of xs){g(x)}", "for(let x of xs){g(x)}"},
		{"const after comment", "const/*k*/a=1", "let a=1"},
		{"const property access kept", "a.const=1", "a.const=1"},
		{"const object key kept", "x={const:1}", "x={const:1}"},
		{"const class field kept", "class A{const=1}", "class A{const=1}"},
		{"const at EOF kept", "a.b=const", "a.b=const"},

		// --- redundant ';'/',' before '}' ---
		{"semi before brace dropped", "f(){a=1;}", "f(){a=1}"},
		{"trailing comma in object dropped", "x={a:1,}", "x={a:1}"},
		// A `;` whose previous token is `)` is NEVER dropped: it may be
		// an empty statement serving as an if/while/for body, and a
		// scanner can't tell `g();}` from `if(x);}`, both end `);}`.
		// Dropping the latter (`if(x)}`) is a SyntaxError, so the byte
		// is kept in both (costs one byte on `g();}`, provably sound).
		{"empty if body semi kept", "function f(){if(x);}", "function f(){if(x);}"},
		{"empty while body semi kept", "function f(){while(g());}", "function f(){while(g());}"},
		{"empty for body semi kept", "function f(){for(;;);}", "function f(){for(;;);}"},
		{"call semi before brace kept", "f(){if(x){g();}}", "f(){if(x){g();}}"},
		{"do-while semi before brace kept", "{do{}while(x);}", "{do{}while(x);}"},
		{"trailing semi at EOF kept", "a=1;", "a=1;"},
		{"for header semis kept", "for(;;){}", "for(;;){}"},
		{"array hole commas kept", "x=[1,,]", "x=[1,,]"},
		{"empty statement else kept", "if(a);else b()", "if(a);else b()"},
		{"semi before template expr close kept-invalid", "x=`${a}`;y=1", "x=`${a}`;y=1"},

		// --- increment/decrement vs unary plus/minus ---
		// `i++` is one token; the second `+` must NOT be separated.
		{"postfix increment", "for(i=0;i<n;i++){}", "for(i=0;i<n;i++){}"},
		{"postfix decrement", "i--", "i--"},
		{"prefix increment", "++i", "++i"},
		// `a + +b` with whitespace stays separated.
		{"binary plus unary plus", "a + +b", "a+ +b"},
		// `a+++b` lexes as `a++ + b` (maximal munch), keep verbatim.
		{"triple plus maximal munch", "a+++b", "a+++b"},
		// --- ASI after postfix ++/-- (defect: a++\nb fused to a++b) ---
		// A newline after postfix ++/-- before an identifier MUST
		// survive, otherwise the output is `a++b` (SyntaxError).
		{"postfix incr newline ident", "a++\nb", "a++\nb"},
		{"postfix decr newline ident", "a--\nb", "a--\nb"},
		// `a++\n(b)` already keeps its newline via the prefix-hazard
		// `(` path, pin it so the broader fix doesn't regress it.
		{"postfix incr newline paren", "a++\n(b)", "a++\n(b)"},

		// --- class body element separation via newline (defect) ---
		// A space does NOT trigger ASI between class elements, so a
		// newline separating two fields (or a field and a method) must
		// survive, `class A{x=1 y=2}` is a SyntaxError.
		{"class field newline field", "class A{x=1\ny=2}", "class A{x=1\ny=2}"},
		{"class static field newline", "class A{static x=1\nstatic y=2}", "class A{static x=1\nstatic y=2}"},
		{"class field newline method", "class A{x=1\nm(){}}", "class A{x=1\nm(){}}"},
		// A method body's closing `}` already terminates the element,
		// so no separator is needed before the next one.
		{"class method newline field", "class A{m(){}\nx=1}", "class A{m(){}x=1}"},
		// An explicit `;` between static fields is already valid.
		{"class static fields semi", "class A{static x=1;static y=2}", "class A{static x=1;static y=2}"},

		// --- regex with literal control bytes in character class ---
		// runtime.js has `/^[\s\x00-\x1f]+/` for URL-scheme scrubbing;
		// the NUL byte must not derail lexing.
		{"regex with NUL and control range", "x.replace(/^[\\s\x00-\x1f]+/,'')", "x.replace(/^[\\s\x00-\x1f]+/,'')"},

		// --- empty / edge ---
		{"empty", "", ""},
		{"only comment", "// just a comment", ""},
		{"only block comment", "/* x */", ""},
		{"only whitespace", "   \n  \t  ", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Minify(c.in)
			if got != c.want {
				t.Errorf("\n  in:   %q\n  got:  %q\n  want: %q", c.in, got, c.want)
			}
		})
	}
	const js, css = "a  =  1", "a { b: c }"
	wantJS, wantCSS := js, css
	if Enabled() {
		wantJS, wantCSS = "a=1", "a{b:c}"
	}
	if ServedJS(js) != wantJS || ServedCSS(css) != wantCSS {
		t.Errorf("served forms %q, %q; want %q, %q with Enabled() = %v", ServedJS(js), ServedCSS(css), wantJS, wantCSS, Enabled())
	}
}

// TestMinifyShrinks asserts the minifier never grows input. Cheap
// regression guard against any policy bug that emits more than it
// consumes.
func TestMinifyShrinks(t *testing.T) {
	samples := []string{
		"// header\nfunction foo(a, b) {\n  return a + b;\n}\n",
		"const x = {\n  a: 1,\n  b: 2,\n  c: [1, 2, 3],\n};\n",
		"if (x === y) {\n  doThing();\n} else {\n  other();\n}\n",
	}
	for i, s := range samples {
		out := Minify(s)
		if len(out) > len(s) {
			t.Errorf("sample %d grew: in=%d out=%d\nin:  %s\nout: %s", i, len(s), len(out), s, out)
		}
	}
}

// TestMinifyPreservesStringContent: string + template literal payload
// must round-trip byte-for-byte. The only thing the minifier touches
// inside ${...} is whitespace.
func TestMinifyPreservesStringContent(t *testing.T) {
	cases := []string{
		`"hello world"`,
		`'  spaces  matter  '`,
		"`raw template ${x} stuff`",
		`"// not a comment"`,
		`'/* not a block */'`,
	}
	for _, c := range cases {
		out := Minify("x=" + c + ";")
		if !strings.Contains(out, c) {
			t.Errorf("literal not preserved\n  in:  x=%s;\n  out: %s", c, out)
		}
	}
}

// TestMinifyBracesBalanced: sanity: minifier must not eat structural
// punctuation. Loose check (raw count) but catches catastrophic bugs.
func TestMinifyBracesBalanced(t *testing.T) {
	src := `function f(a, b) {
  if (a > b) { return [a, b, {x: 1, y: 2}]; }
  return /foo/.test(a);
}`
	out := Minify(src)
	for _, ch := range []string{"{", "}", "(", ")", "[", "]"} {
		if strings.Count(src, ch) != strings.Count(out, ch) {
			t.Errorf("punct %q count drift: src=%d out=%d\nout: %s", ch, strings.Count(src, ch), strings.Count(out, ch), out)
		}
	}
}
