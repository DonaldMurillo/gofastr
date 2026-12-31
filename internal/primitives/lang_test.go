package primitives

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLanguageAdapterCommentBlanking(t *testing.T) {
	js := JSAdapter()
	jsSrc := []byte("const url = \"https://ok\"; // eval(bad)\nconst tpl = `/* keep */ // keep`;\n/* block eval(bad)\n   still comment */\nconst ok = 1;\n")
	jsOut := string(js.BlankComments("app.ts", jsSrc))
	if strings.Contains(jsOut, "eval(bad)") {
		t.Fatalf("JS comments not blanked:\n%s", jsOut)
	}
	if !strings.Contains(jsOut, `"https://ok"`) || !strings.Contains(jsOut, "`/* keep */ // keep`") {
		t.Fatalf("JS strings were corrupted:\n%s", jsOut)
	}
	if strings.Count(jsOut, "\n") != strings.Count(string(jsSrc), "\n") {
		t.Fatalf("JS line count changed")
	}

	py := PythonAdapter()
	pySrc := []byte("url = \"#keep\"\ndoc = \"\"\"\n# keep inside triple\n\"\"\"\n# danger_call() in comment\nx = 1 # trailing danger_call()\n")
	pyOut := string(py.BlankComments("app.py", pySrc))
	if strings.Contains(pyOut, "danger_call") {
		t.Fatalf("Python comments not blanked:\n%s", pyOut)
	}
	if !strings.Contains(pyOut, `"#keep"`) || !strings.Contains(pyOut, "# keep inside triple") {
		t.Fatalf("Python strings corrupted:\n%s", pyOut)
	}

	rs := RustAdapter()
	rsSrc := []byte("fn keep<'a>(s: &'a str) -> char { let c = '/'; /* outer /* inner unsafe */ still unsafe */ c }\n// unsafe comment\n")
	rsOut := string(rs.BlankComments("lib.rs", rsSrc))
	if strings.Contains(rsOut, "unsafe") {
		t.Fatalf("Rust comments not blanked:\n%s", rsOut)
	}
	if !strings.Contains(rsOut, "fn keep<'a>(s: &'a str)") || !strings.Contains(rsOut, "let c = '/'") {
		t.Fatalf("Rust lifetimes/chars corrupted:\n%s", rsOut)
	}
}

func TestPolyglotTypeScriptRepoEndToEnd(t *testing.T) {
	root := t.TempDir()
	writePolyglotTSFixture(t, root)

	ok, err := registryRoot(root)
	if err != nil || !ok {
		t.Fatalf("registryRoot(non-Go TS repo) = %v, %v; want true, nil", ok, err)
	}
	c, findings, err := Load(root)
	if err != nil || len(findings) != 0 {
		t.Fatalf("Load TS repo: err=%v findings=%v", err, findings)
	}
	defer c.Close()

	assertPolyglotTSLoadAndLint(t, c)
	assertPolyglotTSCoChange(t, root, c)
	assertPolyglotTSPlanAndViolation(t, root, c)
}

func writePolyglotTSFixture(t *testing.T, root string) {
	t.Helper()
	write(t, root, NeutralConfigFile, `strict: true
tool_command: "npx primitives"
path_aliases:
  - match: '\btheme-token\b'
    paths: [src/ui]
concepts:
  - effect: raw_inner_html
    surface: ui
    match: '(?i)\bdangerouslySetInnerHTML\b'
    rule: ui/no-raw-html
    severity: block
    instead: "Render JSX text nodes instead of raw HTML."
    primitives: [ui]
`)
	write(t, root, "AGENTS.md", "1. Never inject raw HTML. `ui/no-raw-html`.\n")
	write(t, root, "docs/ui.md", "# UI docs\n")
	write(t, root, "src/ui/card.ts", `export interface CardProps {
  title: string;
}

export function renderCard(props: CardProps): string {
  // dangerouslySetInnerHTML in comment is ignored
  return props.title;
}
`)
	write(t, root, "src/ui/card.test.ts", "export function testCard() {}\n")
	write(t, root, "primitives/northstars/frontend.yml", `northstar: frontend
summary: Keep UI rendering safe.
when: [editing UI components]
covers: [ui]
decisions:
  - id: escaped-text-only
    date: 2026-12-20
    status: accepted
    decision: Render component text through escaped JSX nodes.
    rejected:
      - option: Inject HTML strings directly.
        why: Creates XSS surfaces in every component.
`)
	write(t, root, "primitives/ui/primitive.yml", `primitive: ui
summary: UI card components.
code:
  - src/ui/
docs:
  - docs/ui.md
obligations:
  - kind: co_change
    when: exported_api_changed
    targets: [docs/ui.md]
    why: Update UI docs when exported TS APIs change.
  - kind: co_change
    when: struct_field_changed
    targets: [docs/ui.md]
    why: Update UI docs when CardProps fields change.
  - kind: extra_tests
    command: "npm test -- src/ui"
    targets: [src/ui/card.test.ts]
    why: Run UI unit tests.
  - kind: run_gen
    command: "npm run gen:schema"
    verified_by: src/ui/card.test.ts
invariants:
  - id: no-raw-html
    rule: Components never use dangerouslySetInnerHTML.
    enforced_by:
      - check: 'forbid_pattern("dangerouslySetInnerHTML") in src/ui/'
  - id: review-card-render
    rule: renderCard escapes titles cleanly.
    where: 'props\.title'
    judge: Does renderCard emit unescaped HTML?
`)
}

func assertPolyglotTSLoadAndLint(t *testing.T, c *Registry) {
	t.Helper()
	if got := c.ToolCommand(); got != "npx primitives" {
		t.Fatalf("ToolCommand = %q, want npx primitives", got)
	}
	if lintOut := c.Lint(); len(lintOut) != 0 {
		t.Fatalf("Lint TS repo failed: %v", lintOut)
	}
	if genOut, err := c.Generate(); err != nil || len(genOut) != 0 {
		t.Fatalf("Generate TS repo: out=%v err=%v", genOut, err)
	}
	if stale, err := c.Stale(); err != nil || len(stale) != 0 {
		t.Fatalf("Stale TS repo: out=%v err=%v", stale, err)
	}
	checks := c.Checks([]string{"src/ui/card.ts"})
	if len(checks) != 1 || len(checks[0].Sites) != 1 || checks[0].Sites[0].Func != "renderCard" {
		t.Fatalf("TS where site mismatch: %+v", checks)
	}
}

func assertPolyglotTSCoChange(t *testing.T, root string, c *Registry) {
	t.Helper()
	beforeTS, _ := os.ReadFile(filepath.Join(root, "src/ui/card.ts"))
	bodyOnly := []byte(strings.Replace(string(beforeTS), "return props.title;", "return props.title.trim();", 1))
	apiEdit := []byte(strings.Replace(string(beforeTS), "props: CardProps", "props: CardProps, dense: boolean", 1))
	fieldEdit := []byte(strings.Replace(string(beforeTS), "title: string;", "title: string;\n  subtitle?: string;", 1))
	readMap := func(m map[string][]byte) func(string) ([]byte, error) {
		return func(p string) ([]byte, error) { return m[p], nil }
	}
	if v := c.EvaluateCoChange([]string{"src/ui/card.ts"}, readMap(map[string][]byte{"src/ui/card.ts": beforeTS}), readMap(map[string][]byte{"src/ui/card.ts": bodyOnly})); len(v) != 0 {
		t.Fatalf("body-only TS edit should not fire co_change, got %+v", v)
	}
	if v := c.EvaluateCoChange([]string{"src/ui/card.test.ts"}, readMap(map[string][]byte{"src/ui/card.test.ts": nil}), readMap(map[string][]byte{"src/ui/card.test.ts": []byte("export function x() {}\n")})); len(v) != 0 {
		t.Fatalf("TS test file edit should not fire co_change, got %+v", v)
	}
	if v := c.EvaluateCoChange([]string{"src/ui/card.ts"}, readMap(map[string][]byte{"src/ui/card.ts": beforeTS}), readMap(map[string][]byte{"src/ui/card.ts": apiEdit})); len(v) != 1 || v[0].When != TriggerExportedAPI {
		t.Fatalf("TS exported_api_changed expected 1 violation, got %+v", v)
	}
	if v := c.EvaluateCoChange([]string{"src/ui/card.ts"}, readMap(map[string][]byte{"src/ui/card.ts": beforeTS}), readMap(map[string][]byte{"src/ui/card.ts": fieldEdit})); len(v) != 2 {
		t.Fatalf("TS interface field edit should fire both exported_api_changed and struct_field_changed, got %+v", v)
	}
}

func assertPolyglotTSPlanAndViolation(t *testing.T, root string, c *Registry) {
	t.Helper()
	beforeTS, _ := os.ReadFile(filepath.Join(root, "src/ui/card.ts"))
	plan := c.PlanWork("Update renderCard to use dangerouslySetInnerHTML", nil)
	if plan.Status != StatusBlocked || !slices.Contains(plan.Owners, "ui") || !slices.Contains(plan.GroundedSyms, "renderCard") {
		t.Fatalf("TS PlanWork blocked mismatch: %+v", plan)
	}
	aliasPlan := c.PlanWork("Adjust theme-token spacing", nil)
	if aliasPlan.Status != StatusSettled || !slices.Contains(aliasPlan.Owners, "ui") {
		t.Fatalf("TS path_alias PlanWork mismatch: %+v", aliasPlan)
	}
	write(t, root, "src/ui/card.ts", string(beforeTS)+"\nexport const bad = 'dangerouslySetInnerHTML';\n")
	if lintOut := c.Lint(); len(lintOut) == 0 || !strings.Contains(lintOut[0].Msg, "forbid_pattern") {
		t.Fatalf("expected forbid_pattern failure on real TS violation, got %v", lintOut)
	}
}

func TestPolyglotPythonRepo(t *testing.T) {
	root := t.TempDir()
	write(t, root, NeutralConfigFile, "strict: false\n")
	write(t, root, "docs/auth.md", "# Auth\n")
	write(t, root, "app/auth.py", `class TokenConfig:
    issuer: str

class AuthService:
    def verify_token(self, raw: str) -> bool:
        # eval(raw) inside comment must not match
        return raw.startswith("ok_")

def issue_token(user: str) -> str:
    return "ok_" + user
`)
	write(t, root, "tests/test_auth.py", "def test_verify_token():\n    assert True\n")
	write(t, root, "primitives/auth/primitive.yml", `primitive: auth
summary: Python token auth.
code:
  - app/auth.py
docs:
  - docs/auth.md
obligations:
  - kind: co_change
    when: exported_api_changed
    targets: [docs/auth.md]
    why: Sync auth docs.
  - kind: co_change
    when: struct_field_changed
    targets: [docs/auth.md]
    why: Sync config fields.
invariants:
  - id: no-eval
    rule: Never call eval in auth code.
    enforced_by:
      - check: 'forbid_pattern("\\beval\\(") in app/auth.py'
  - id: check-prefix
    rule: verify_token validates prefix.
    where: 'startswith'
    judge: Does verify_token accept an empty prefix?
`)
	c, findings, err := Load(root)
	if err != nil || len(findings) != 0 {
		t.Fatalf("Load Python repo: err=%v findings=%v", err, findings)
	}
	defer c.Close()
	if c.ToolCommand() != "primitives" {
		t.Fatalf("default non-Go ToolCommand = %q, want primitives", c.ToolCommand())
	}
	if out := c.Lint(); len(out) != 0 {
		t.Fatalf("Lint Python repo: %v", out)
	}
	checks := c.Checks([]string{"app/auth.py"})
	if len(checks) != 1 || len(checks[0].Sites) != 1 || checks[0].Sites[0].Func != "AuthService.verify_token" {
		t.Fatalf("Python where site mismatch: %+v", checks)
	}
	plan := c.PlanWork("Harden AuthService.verify_token and issue_token", nil)
	if plan.Status != StatusSettled || !slices.Contains(plan.Owners, "auth") || !slices.Contains(plan.GroundedSyms, "issue_token") {
		t.Fatalf("Python PlanWork mismatch: %+v", plan)
	}
	beforePy, _ := os.ReadFile(filepath.Join(root, "app/auth.py"))
	fieldEdit := []byte(strings.Replace(string(beforePy), "issuer: str", "issuer: str\n    ttl_seconds: int", 1))
	v := c.EvaluateCoChange([]string{"app/auth.py"},
		func(string) ([]byte, error) { return beforePy, nil },
		func(string) ([]byte, error) { return fieldEdit, nil })
	if len(v) != 2 || v[0].When != TriggerExportedAPI || v[1].When != TriggerStructField {
		t.Fatalf("Python public field change mismatch: %+v", v)
	}
	privEdit := []byte(strings.Replace(string(beforePy), "issuer: str", "issuer: str\n    _internal: int", 1))
	vp := c.EvaluateCoChange([]string{"app/auth.py"},
		func(string) ([]byte, error) { return beforePy, nil },
		func(string) ([]byte, error) { return privEdit, nil })
	if len(vp) != 1 || vp[0].When != TriggerStructField {
		t.Fatalf("Python private field struct_field_changed mismatch: %+v", vp)
	}
}

func TestPolyglotRustRepo(t *testing.T) {
	root := t.TempDir()
	write(t, root, NeutralConfigFile, "strict: false\n")
	write(t, root, "docs/cache.md", "# Cache\n")
	write(t, root, "src/cache.rs", `pub struct CacheConfig {
    pub max_entries: usize,
}

impl CacheStore {
    pub fn evict_stale(&mut self, now: u64) -> usize {
        /* unsafe { nested /* unsafe */ } */
        let _ = now;
        0
    }
}
`)
	write(t, root, "primitives/cache/primitive.yml", `primitive: cache
summary: Rust LRU cache.
code:
  - src/cache.rs
docs:
  - docs/cache.md
obligations:
  - kind: co_change
    when: struct_field_changed
    targets: [docs/cache.md]
    why: Document CacheConfig fields.
invariants:
  - id: no-unsafe
    rule: Cache avoids unsafe blocks.
    enforced_by:
      - check: 'forbid_pattern("\\bunsafe\\b") in src/cache.rs'
  - id: review-evict
    rule: evict_stale cleans expired items.
    where: 'let _ = now'
    judge: Does evict_stale ignore now?
`)
	c, findings, err := Load(root)
	if err != nil || len(findings) != 0 {
		t.Fatalf("Load Rust repo: err=%v findings=%v", err, findings)
	}
	defer c.Close()
	if out := c.Lint(); len(out) != 0 {
		t.Fatalf("Lint Rust repo: %v", out)
	}
	checks := c.Checks([]string{"src/cache.rs"})
	if len(checks) != 1 || len(checks[0].Sites) != 1 || checks[0].Sites[0].Func != "CacheStore.evict_stale" {
		t.Fatalf("Rust where site mismatch: %+v", checks)
	}
	plan := c.PlanWork("Fix CacheStore.evict_stale TTL handling", nil)
	if plan.Status != StatusSettled || !slices.Contains(plan.Owners, "cache") || !slices.Contains(plan.GroundedSyms, "CacheStore.evict_stale") {
		t.Fatalf("Rust PlanWork mismatch: %+v", plan)
	}
	beforeRs, _ := os.ReadFile(filepath.Join(root, "src/cache.rs"))
	fieldEdit := []byte(strings.Replace(string(beforeRs), "pub max_entries: usize,", "pub max_entries: usize,\n    pub ttl_secs: u64,", 1))
	v := c.EvaluateCoChange([]string{"src/cache.rs"},
		func(string) ([]byte, error) { return beforeRs, nil },
		func(string) ([]byte, error) { return fieldEdit, nil })
	if len(v) != 1 || v[0].When != TriggerStructField {
		t.Fatalf("Rust struct_field_changed mismatch: %+v", v)
	}
}

type sqlTestAdapter struct{}

func (sqlTestAdapter) Name() string                                { return "sql" }
func (sqlTestAdapter) Extensions() []string                        { return []string{".sql"} }
func (sqlTestAdapter) IsTestFile(string) bool                      { return false }
func (sqlTestAdapter) FuncSpans(string, []byte) []FuncSpan         { return nil }
func (sqlTestAdapter) IndexSymbols(string, []byte) []IndexedSymbol { return nil }
func (sqlTestAdapter) APISurface(string, []byte) (string, bool)    { return "", false }

func (sqlTestAdapter) BlankComments(_ string, src []byte) []byte {
	lines := strings.Split(string(src), "\n")
	for i, l := range lines {
		if idx := strings.Index(l, "--"); idx >= 0 {
			lines[i] = l[:idx] + strings.Repeat(" ", len(l)-idx)
		}
	}
	return []byte(strings.Join(lines, "\n"))
}

func TestLoadWithOptionsCustomAdapterAndOverrides(t *testing.T) {
	root := t.TempDir()
	write(t, root, "custom.yml", "strict: false\n")
	write(t, root, "migrations/001.sql", "-- DROP TABLE legacy\nCREATE TABLE users (id INT);\n")
	write(t, root, "primitives/db/primitive.yml", `primitive: db
summary: SQL migrations.
code:
  - migrations/
invariants:
  - id: no-drop
    rule: Migrations never drop tables.
    enforced_by:
      - check: 'forbid_pattern("DROP TABLE") in migrations/'
`)

	c, findings, err := LoadWithOptions(root, Options{
		ConfigFile:  "custom.yml",
		ToolCommand: "my-rules",
		Languages:   []LanguageAdapter{sqlTestAdapter{}},
		Concepts: []ConceptRule{{
			Effect:     "drop_table",
			Surface:    "db",
			Match:      `(?i)\bdrop\s+table\b`,
			Rule:       "db/no-drop",
			Severity:   "block",
			Instead:    "Archive columns instead of dropping tables.",
			Primitives: []string{"db"},
		}},
		PathAliases: []PathAlias{{
			Match: `\bschema-migration\b`,
			Paths: []string{"migrations"},
		}},
	})
	if err != nil || len(findings) != 0 {
		t.Fatalf("LoadWithOptions: err=%v findings=%v", err, findings)
	}
	defer c.Close()

	if c.ToolCommand() != "my-rules" {
		t.Fatalf("ToolCommand = %q, want my-rules", c.ToolCommand())
	}
	if out := c.Lint(); len(out) != 0 {
		t.Fatalf("custom SQL comment blanker should pass lint, got %v", out)
	}
	plan := c.PlanWork("Add a schema-migration to DROP TABLE users", nil)
	if plan.Status != StatusBlocked || !slices.Contains(plan.Owners, "db") {
		t.Fatalf("custom Options PlanWork mismatch: %+v", plan)
	}

	dirRoot := t.TempDir()
	write(t, dirRoot, "go.mod", "module example.test/custom\n")
	write(t, dirRoot, NeutralConfigFile, "strict: false\ndirective_prefixes: ['//mytool:']\nimport_check_pkg: \"example.test/custom/check\"\n")
	write(t, dirRoot, "pkg/a/a.go", "package a\n//mytool:allow\nfunc A() {}\n")
	write(t, dirRoot, "pkg/b/b.go", "package b\nfunc B() {}\n")
	write(t, dirRoot, "primitives/a/primitive.yml", `primitive: a
summary: Package A.
code: [pkg/a/]
imports:
  - deny: pkg/b
    from: [pkg/a]
    why: Keep a decoupled from b.
    instead: Pass an interface.
invariants:
  - id: zero-internal-comments
    rule: No internal comments outside directives.
    enforced_by:
      - max_go_internal_comment_lines: 0
`)
	dc, df, err := Load(dirRoot)
	if err != nil || len(df) != 0 {
		t.Fatalf("Load directive_prefixes fixture: err=%v findings=%v", err, df)
	}
	defer dc.Close()
	if out := dc.Lint(); len(out) != 0 {
		t.Fatalf("directive_prefixes should exempt //mytool: comment, got %v", out)
	}
	genFiles, err := dc.Generate()
	if err != nil || !strings.Contains(string(genFiles["pkg/a/"+ImportsTestFile]), `"example.test/custom/check"`) {
		t.Fatalf("import_check_pkg override missing in generated file: err=%v out=%s", err, string(genFiles["pkg/a/"+ImportsTestFile]))
	}
}

func TestLanguageAdapterAdversarialJS(t *testing.T) {
	js := JSAdapter()
	if got := string(js.BlankComments("a.ts", []byte("const r = /https:\\/\\//; eval(x);\nconst r2 = /\\/\\*/;\neval(y);\n"))); !strings.Contains(got, "eval(x)") || !strings.Contains(got, "eval(y)") {
		t.Fatalf("JS regex literals corrupted comment blanking:\n%s", got)
	}
	jsBrace := []byte("export function renderCard() {\n  const s = \"}\";\n  return dangerCall();\n}\n")
	if spans := js.FuncSpans("a.ts", jsBrace); len(spans) != 1 || spans[0].End != 4 {
		t.Fatalf("JS brace in string cut FuncSpan short: %+v", spans)
	}
	jsClassA := []byte("export class AuthService {\n  private helper() {\n    innerCall();\n  }\n  verifyToken(\n    raw: string,\n  ): boolean {\n    innerCall();\n    return raw.length > 0;\n  }\n}\n")
	jsClassBody := []byte(strings.Replace(string(jsClassA), "raw.length > 0", "raw.length > 5", 1))
	jsClassAPI := []byte(strings.Replace(string(jsClassA), "raw: string,", "raw: string,\n    strict: boolean,", 1))
	aSurf, _ := js.APISurface(TriggerExportedAPI, jsClassA)
	bSurf, _ := js.APISurface(TriggerExportedAPI, jsClassBody)
	cSurf, _ := js.APISurface(TriggerExportedAPI, jsClassAPI)
	if aSurf != bSurf {
		t.Fatalf("JS class body edit false-positived API surface:\n%s\nvs\n%s", aSurf, bSurf)
	}
	if aSurf == cSurf {
		t.Fatalf("JS multiline class method param change missed:\n%s", aSurf)
	}
	if strings.Contains(aSurf, "innerCall") || strings.Contains(aSurf, "helper") {
		t.Fatalf("JS private method or inner call leaked into exported API:\n%s", aSurf)
	}
	classSpans := js.FuncSpans("a.ts", jsClassA)
	if got := enclosingSpanAt(classSpans, 8); got != "AuthService.verifyToken" {
		t.Fatalf("line inside JS class method mapped to %q, want AuthService.verifyToken (spans=%+v)", got, classSpans)
	}
}

func TestLanguageAdapterAdversarialPythonAndRust(t *testing.T) {
	py := PythonAdapter()
	pyClassA := []byte("class AuthService:\n    def verify_token(\n        self,\n        raw: str,\n    ) -> bool:\n        return True\n")
	pyClassBody := []byte(strings.Replace(string(pyClassA), "return True", "return len(raw) > 0", 1))
	pyClassAPI := []byte(strings.Replace(string(pyClassA), "raw: str,", "raw: str,\n        strict: bool = True,", 1))
	pa, _ := py.APISurface(TriggerExportedAPI, pyClassA)
	pb, _ := py.APISurface(TriggerExportedAPI, pyClassBody)
	pc, _ := py.APISurface(TriggerExportedAPI, pyClassAPI)
	if pa != pb {
		t.Fatalf("Python class body edit false-positived API surface:\n%s\nvs\n%s", pa, pb)
	}
	if pa == pc {
		t.Fatalf("Python multiline public class method change missed:\n%s", pa)
	}

	rs := RustAdapter()
	rsRaw := []byte("fn ok() {\n    let a = r#\"C:\\\"#;\n    let b = r#\"say \"hi\" /* not comment\"#;\n    unsafe { boom(); }\n}\n")
	if got := string(rs.BlankComments("lib.rs", rsRaw)); !strings.Contains(got, "unsafe") {
		t.Fatalf("Rust raw strings broke comment blanking:\n%s", got)
	}
	rsImpl := []byte("impl<'a> Cache<'a> for CacheStore<'a> {\n    pub fn evict(\n        &mut self,\n        now: u64,\n    ) {\n        let _ = now;\n    }\n}\npub enum Role {\n    Admin,\n}\n")
	if spans := rs.FuncSpans("lib.rs", rsImpl); len(spans) != 1 || spans[0].Name != "CacheStore.evict" {
		t.Fatalf("Rust impl<'a> Trait<'a> for Type<'a> span mismatch: %+v", spans)
	}
	rsEnumB := []byte(strings.Replace(string(rsImpl), "Admin,", "Admin,\n    Guest,", 1))
	rsFnB := []byte(strings.Replace(string(rsImpl), "now: u64,", "now: u64,\n        limit: usize,", 1))
	ra, _ := rs.APISurface(TriggerExportedAPI, rsImpl)
	rb, _ := rs.APISurface(TriggerExportedAPI, rsEnumB)
	rc, _ := rs.APISurface(TriggerExportedAPI, rsFnB)
	if ra == rb || ra == rc {
		t.Fatalf("Rust enum variant or multiline pub fn change missed:\nbase=%s\nenum=%s\nfn=%s", ra, rb, rc)
	}
}

func TestLanguageAdapterAdversarialRound2(t *testing.T) {
	js := JSAdapter()
	tsArrow := []byte("export const parseToken = <T>(\r\n  raw: string,\r\n): T => {\r\n  return JSON.parse(raw);\r\n};\r\nexport const formatDate = (d: Date): string => {\r\n  return d.toISOString();\r\n};\r\nexport const double = (n: number): number => n * 2;\r\nexport function afterArrow() {\r\n  return 1;\r\n}\r\n")
	tsSpans := js.FuncSpans("a.ts", tsArrow)
	wantTS := []FuncSpan{
		{Name: "parseToken", Start: 1, End: 5},
		{Name: "formatDate", Start: 6, End: 8},
		{Name: "double", Start: 9, End: 9},
		{Name: "afterArrow", Start: 10, End: 12},
	}
	if !slices.Equal(tsSpans, wantTS) {
		t.Fatalf("TS arrow FuncSpans = %+v, want %+v", tsSpans, wantTS)
	}

	py := PythonAdapter()
	pySrc := []byte("def verify_token(\r\n    raw: str,\r\n    strict: bool = True,\r\n) -> bool:\r\n    return raw.startswith('ok')\r\n\r\nclass AuthService(\r\n    BaseService,\r\n):\r\n    issuer: str\r\n    def check(self, raw: str) -> bool:\r\n        return True\r\n")
	pySpans := py.FuncSpans("a.py", pySrc)
	wantPy := []FuncSpan{
		{Name: "verify_token", Start: 1, End: 5},
		{Name: "AuthService", Start: 7, End: 12},
		{Name: "AuthService.check", Start: 11, End: 12},
	}
	if !slices.Equal(pySpans, wantPy) {
		t.Fatalf("Python multiline FuncSpans = %+v, want %+v", pySpans, wantPy)
	}
	nested := []byte("class Outer:\n    class Inner:\n        def a(self):\n            pass\n        class Deep:\n            def c(self):\n                pass\n    def b(self):\n        pass\ndef free():\n    pass\n")
	wantNested := []FuncSpan{
		{Name: "Outer", Start: 1, End: 9},
		{Name: "Inner", Start: 2, End: 7},
		{Name: "Inner.a", Start: 3, End: 4},
		{Name: "Deep", Start: 5, End: 7},
		{Name: "Deep.c", Start: 6, End: 7},
		{Name: "Outer.b", Start: 8, End: 9},
		{Name: "free", Start: 10, End: 11},
	}
	if got := py.FuncSpans("a.py", nested); !slices.Equal(got, wantNested) {
		t.Fatalf("Python nested class FuncSpans = %+v, want %+v", got, wantNested)
	}
	pyFields, _ := py.APISurface(TriggerStructField, pySrc)
	if !strings.Contains(pyFields, "AuthService.issuer:str") {
		t.Fatalf("Python multiline class fields missing: %q", pyFields)
	}
	pyAPI, _ := py.APISurface(TriggerExportedAPI, pySrc)
	if !strings.Contains(pyAPI, "AuthService.def check(self, raw: str) -> bool:") {
		t.Fatalf("Python multiline class method missing from API surface: %q", pyAPI)
	}

	rs := RustAdapter()
	rsImpl := []byte("impl<T> CacheStore<T>\r\nwhere\r\n    T: std::fmt::Debug,\r\n{\r\n    pub fn evict(&mut self) {\r\n        let _ = 1;\r\n    }\r\n}\r\n")
	if spans := rs.FuncSpans("lib.rs", rsImpl); len(spans) != 1 || spans[0].Name != "CacheStore.evict" || spans[0].End != 7 {
		t.Fatalf("Rust impl multiline where span mismatch: %+v", spans)
	}
	rsStructA := []byte("pub struct Cache<T>\r\nwhere\r\n    T: Eq,\r\n{\r\n    pub cap: usize,\r\n}\r\n")
	rsStructB := []byte("pub struct Cache<T>\r\nwhere\r\n    T: Eq,\r\n{\r\n    pub cap: usize,\r\n    pub ttl: u64,\r\n}\r\n")
	sa, _ := rs.APISurface(TriggerStructField, rsStructA)
	sb, _ := rs.APISurface(TriggerStructField, rsStructB)
	if sa == "" || sa == sb || strings.Contains(sa, "T: Eq") {
		t.Fatalf("Rust struct multiline where fields mismatch: A=%q B=%q", sa, sb)
	}
	rsTraitA := []byte("pub trait Store {\n    fn get(&self, key: &str) -> Option<String>;\n}\n")
	rsTraitB := []byte("pub trait Store {\n    fn get(&self, key: &str) -> Option<String>;\n    fn del(&mut self, key: &str);\n}\n")
	ta, _ := rs.APISurface(TriggerExportedAPI, rsTraitA)
	tb, _ := rs.APISurface(TriggerExportedAPI, rsTraitB)
	tf, _ := rs.APISurface(TriggerStructField, rsTraitA)
	if ta == tb || tf != "" {
		t.Fatalf("Rust pub trait surface mismatch: apiA=%q apiB=%q fields=%q", ta, tb, tf)
	}
}

func TestLanguageAdapterAdversarialReviewJS(t *testing.T) {
	js := JSAdapter()
	jsx := []byte("export function View() {\n  const a = <span>hi</span>;\n  const n = x++ / 2;\n  const m = (a + b)\n    / 2;\n  const r = defaultVal;\n  const tmpl = `${`/*`}`;\n  return dangerCall();\n}\n")
	if got := string(js.BlankComments("a.tsx", jsx)); !strings.Contains(got, "dangerCall()") {
		t.Fatalf("JSX/increment/nested-template corrupted comment blanking:\n%s", got)
	}
	pathological := append([]byte("const x = "), bytes.Repeat([]byte("/["), 4000)...)
	if got := js.BlankComments("perf.ts", pathological); len(got) != len(pathological) {
		t.Fatalf("pathological regex scan length mismatch: %d vs %d", len(got), len(pathological))
	}
	barrelA := []byte("export { Foo, Bar } from './mod';\nexport interface OneLine { id: string; }\n")
	barrelB := []byte("export { Foo, Bar, Baz } from './mod';\nexport interface OneLine { id: string; name: string; }\n")
	apiA, _ := js.APISurface(TriggerExportedAPI, barrelA)
	apiB, _ := js.APISurface(TriggerExportedAPI, barrelB)
	fldA, _ := js.APISurface(TriggerStructField, barrelA)
	fldB, _ := js.APISurface(TriggerStructField, barrelB)
	if apiA == apiB || fldA == "" || fldA == fldB {
		t.Fatalf("JS barrel/single-line interface missed change: apiA=%q apiB=%q fldA=%q fldB=%q", apiA, apiB, fldA, fldB)
	}
	tsClassA := []byte("export class Config {\n  port: number;\n  private secret: string;\n  #hidden = 1;\n}\nexport class OneLineCfg { host: string; }\n")
	tsClassPub := []byte(strings.Replace(string(tsClassA), "port: number;", "port: string;", 1))
	tsClassOne := []byte(strings.Replace(string(tsClassA), "host: string;", "host: number;", 1))
	tsClassPriv := []byte(strings.Replace(string(tsClassA), "private secret: string;", "private secret: number;", 1))
	ca, _ := js.APISurface(TriggerExportedAPI, tsClassA)
	cp, _ := js.APISurface(TriggerExportedAPI, tsClassPub)
	co, _ := js.APISurface(TriggerExportedAPI, tsClassOne)
	cpriv, _ := js.APISurface(TriggerExportedAPI, tsClassPriv)
	if ca == cp || ca == co || ca != cpriv || strings.Contains(ca, "secret") || strings.Contains(ca, "hidden") {
		t.Fatalf("TS class property API surface mismatch: base=%q pub=%q one=%q priv=%q", ca, cp, co, cpriv)
	}
}

func TestLanguageAdapterAdversarialReviewPyRust(t *testing.T) {
	py := PythonAdapter()
	pySrc := []byte("class TestAuth:\n    \"\"\"\n    def fake_in_doc():\n        pass\n    \"\"\"\n    user_id: int\n    def test_login(self):\n        try:\n            return True\n        finally:\n            pass\n")
	syms := py.IndexSymbols("test_auth.py", pySrc)
	if slices.ContainsFunc(syms, func(s IndexedSymbol) bool { return s.Name == "fake_in_doc" }) {
		t.Fatalf("Python triple-quoted docstring leaked symbol: %+v", syms)
	}
	if !slices.ContainsFunc(syms, func(s IndexedSymbol) bool { return s.Name == "TestAuth.test_login" && s.IsTest }) {
		t.Fatalf("Python TestAuth.test_login not marked IsTest: %+v", syms)
	}
	if pyFlds, _ := py.APISurface(TriggerStructField, pySrc); strings.Contains(pyFlds, "try") || !strings.Contains(pyFlds, "TestAuth.user_id:int") {
		t.Fatalf("Python struct fields mismatch: %q", pyFlds)
	}
	pyCfgA := []byte("class Config:\n    port: int = 8080\n    _secret: str = 'x'\n")
	pyCfgPub := []byte("class Config:\n    port: str = '8080'\n    _secret: str = 'x'\n")
	pyCfgPriv := []byte("class Config:\n    port: int = 8080\n    _secret: int = 1\n")
	pa, _ := py.APISurface(TriggerExportedAPI, pyCfgA)
	pp, _ := py.APISurface(TriggerExportedAPI, pyCfgPub)
	ppriv, _ := py.APISurface(TriggerExportedAPI, pyCfgPriv)
	if pa == pp || pa != ppriv || !strings.Contains(pa, "Config.port:int") || strings.Contains(pa, "_secret") {
		t.Fatalf("Python class field exported API mismatch: base=%q pub=%q priv=%q", pa, pp, ppriv)
	}

	rs := RustAdapter()
	rsSrc := []byte("pub const fn make_id() -> u64 { 1 }\npub struct UserId(pub u64);\npub use crate::sub::{Alpha, Beta};\nunsafe impl<F: Fn() -> i32> Trait for Box<std::io::Error> {\n    pub fn run(&self) {\n        let c1 = 'é';\n        let c2 = '\\u{1F600}';\n        let c3 = cr#\"/* not comment */\"#;\n        unsafeCall();\n    }\n}\n")
	if got := string(rs.BlankComments("lib.rs", rsSrc)); !strings.Contains(got, "unsafeCall()") {
		t.Fatalf("Rust unicode char / cr raw string corrupted comment blanking:\n%s", got)
	}
	if spans := rs.FuncSpans("lib.rs", rsSrc); !slices.ContainsFunc(spans, func(s FuncSpan) bool { return s.Name == "Box.run" }) || !slices.ContainsFunc(spans, func(s FuncSpan) bool { return s.Name == "make_id" }) {
		t.Fatalf("Rust unsafe impl/const fn spans mismatch: %+v", spans)
	}
	rsFlds, _ := rs.APISurface(TriggerStructField, rsSrc)
	rsFlds2, _ := rs.APISurface(TriggerStructField, bytes.Replace(rsSrc, []byte("(pub u64)"), []byte("(pub i64)"), 1))
	if !strings.Contains(rsFlds, "UserId") || !strings.Contains(rsFlds, "pub u64") || rsFlds == rsFlds2 {
		t.Fatalf("Rust tuple struct field surface mismatch: %q vs %q", rsFlds, rsFlds2)
	}
	rsAPI, _ := rs.APISurface(TriggerExportedAPI, rsSrc)
	if !strings.Contains(rsAPI, "pub use crate::sub::{Alpha, Beta};") {
		t.Fatalf("Rust pub use missing from API surface: %q", rsAPI)
	}
}

func TestLanguageAdapterTSInlineObjectReturnTypes(t *testing.T) {
	js := JSAdapter()
	base := []byte(`export function getConfig(): { port: number } { return { port: 1 }; }
export function getNested(): {
  port: number;
  tls: { enabled: boolean };
} {
  return { port: 1, tls: { enabled: true } };
}
export function getUnion(): { port: number } | null { return null; }
export function isCfg(x: unknown): x is { port: number } { return true; }
export const makeCfg = (): { port: number } => { return { port: 1 }; };
export class CfgService {
  get(): {
    port: number;
  } {
    return { port: 1 };
  }
}
`)
	bodyOnly := bytes.ReplaceAll(base, []byte("port: 1"), []byte("port: 2"))
	baseAPI, _ := js.APISurface(TriggerExportedAPI, base)
	bodyAPI, _ := js.APISurface(TriggerExportedAPI, bodyOnly)
	if baseAPI != bodyAPI {
		t.Fatalf("body-only TS edit changed API surface:\nbase=%s\nbody=%s", baseAPI, bodyAPI)
	}
	muts := []struct {
		name string
		old  string
		new  string
	}{
		{"single-line-return", "getConfig(): { port: number }", "getConfig(): { port: string }"},
		{"nested-multiline-return", "tls: { enabled: boolean };", "tls: { enabled: string };"},
		{"union-return", "getUnion(): { port: number } | null", "getUnion(): { port: string } | null"},
		{"predicate-return", "x is { port: number }", "x is { port: string }"},
		{"arrow-return", "makeCfg = (): { port: number }", "makeCfg = (): { port: string }"},
		{"class-method-return", "get(): {\n    port: number;\n  }", "get(): {\n    port: string;\n  }"},
	}
	for _, m := range muts {
		changed := bytes.Replace(base, []byte(m.old), []byte(m.new), 1)
		gotAPI, _ := js.APISurface(TriggerExportedAPI, changed)
		if gotAPI == baseAPI {
			t.Fatalf("%s: expected API surface change, remained:\n%s", m.name, gotAPI)
		}
	}
	spans := js.FuncSpans("cfg.ts", base)
	wantEnd := map[string]int{
		"getConfig":      1,
		"getNested":      7,
		"makeCfg":        10,
		"CfgService.get": 16,
	}
	for name, want := range wantEnd {
		idx := slices.IndexFunc(spans, func(s FuncSpan) bool { return s.Name == name })
		if idx < 0 || spans[idx].End != want {
			t.Fatalf("FuncSpan %q mismatch: got spans=%+v want End=%d", name, spans, want)
		}
	}
}

func TestLanguageAdapterTSLocalExportLists(t *testing.T) {
	js := JSAdapter()
	base := []byte(`function getConfig(x: number): number { return x; }
function helper(x: number): number { return x; }
interface Cfg { port: number; }
class Service {
  run(n: number): number { return n; }
  private secret: string;
}
function defaultFn(a: number): number { return a; }
export { getConfig, getConfig as fetchConfig, type Cfg, Service };
export default defaultFn;
`)
	baseAPI, _ := js.APISurface(TriggerExportedAPI, base)
	bodyEdit := bytes.Replace(base, []byte("return x;"), []byte("return x + 1;"), 1)
	if got, _ := js.APISurface(TriggerExportedAPI, bodyEdit); got != baseAPI {
		t.Fatalf("body-only edit of locally exported func changed API surface:\nbase=%s\ngot=%s", baseAPI, got)
	}
	unexportedEdit := bytes.Replace(base, []byte("function helper(x: number): number"), []byte("function helper(x: string): string"), 1)
	if got, _ := js.APISurface(TriggerExportedAPI, unexportedEdit); got != baseAPI {
		t.Fatalf("unexported helper edit changed API surface:\nbase=%s\ngot=%s", baseAPI, got)
	}
	muts := []struct {
		name string
		old  string
		new  string
	}{
		{"local-func-sig", "function getConfig(x: number): number", "function getConfig(x: string): string"},
		{"local-type-field", "interface Cfg { port: number; }", "interface Cfg { port: string; }"},
		{"local-class-method", "run(n: number): number", "run(n: string): string"},
		{"default-ident-func", "function defaultFn(a: number): number", "function defaultFn(a: string): string"},
		{"export-alias", "getConfig as fetchConfig", "getConfig as loadConfig"},
	}
	for _, m := range muts {
		changed := bytes.Replace(base, []byte(m.old), []byte(m.new), 1)
		gotAPI, _ := js.APISurface(TriggerExportedAPI, changed)
		if gotAPI == baseAPI {
			t.Fatalf("%s: expected API surface change, remained:\n%s", m.name, gotAPI)
		}
	}
}

func TestLanguageAdapterRustImplReceiverSurface(t *testing.T) {
	rs := RustAdapter()
	implA := []byte("pub struct A;\npub struct B;\nimpl A {\n    pub fn new() -> Self { Self }\n}\n")
	implB := []byte("pub struct A;\npub struct B;\nimpl B {\n    pub fn new() -> Self { Self }\n}\n")
	apiA, _ := rs.APISurface(TriggerExportedAPI, implA)
	apiB, _ := rs.APISurface(TriggerExportedAPI, implB)
	if apiA == apiB || !strings.Contains(apiA, "impl A::pub fn new() -> Self") {
		t.Fatalf("Rust impl receiver API surface mismatch: A=%q B=%q", apiA, apiB)
	}
	inlineA := []byte("pub struct A;\npub struct B;\nimpl A { pub fn new() -> Self { Self } }\n")
	inlineB := []byte("pub struct A;\npub struct B;\nimpl B { pub fn new() -> Self { Self } }\n")
	inA, _ := rs.APISurface(TriggerExportedAPI, inlineA)
	inB, _ := rs.APISurface(TriggerExportedAPI, inlineB)
	if inA == inB || !strings.Contains(inA, "impl A::pub fn new() -> Self") {
		t.Fatalf("Rust inline impl receiver API surface mismatch: A=%q B=%q", inA, inB)
	}
}

func TestLanguageAdapterRustTraitImplSurface(t *testing.T) {
	rs := RustAdapter()
	base := []byte(`pub struct A;
struct Hidden;
trait Secret {
    fn hidden(&self);
}
impl std::fmt::Display for A {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        write!(f, "a")
    }
}
impl std::ops::Deref for A {
    type Target = str;
    fn deref(&self) -> &Self::Target {
        "a"
    }
}
unsafe impl Send for A {}
impl std::fmt::Display for Hidden {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        write!(f, "h")
    }
}
impl Secret for A {
    fn hidden(&self) {}
}
`)
	baseAPI, _ := rs.APISurface(TriggerExportedAPI, base)

	removedDisplay := bytes.Replace(base, []byte("impl std::fmt::Display for A {\n    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {\n        write!(f, \"a\")\n    }\n}\n"), nil, 1)
	if got, _ := rs.APISurface(TriggerExportedAPI, removedDisplay); got == baseAPI {
		t.Fatalf("removing pub Display trait impl did not change API surface:\n%s", baseAPI)
	}

	changedAssoc := bytes.Replace(base, []byte("type Target = str;"), []byte("type Target = [u8];"), 1)
	if got, _ := rs.APISurface(TriggerExportedAPI, changedAssoc); got == baseAPI {
		t.Fatalf("changing associated type in pub trait impl did not change API surface:\n%s", baseAPI)
	}

	removedMarker := bytes.Replace(base, []byte("unsafe impl Send for A {}\n"), nil, 1)
	if got, _ := rs.APISurface(TriggerExportedAPI, removedMarker); got == baseAPI {
		t.Fatalf("removing unsafe Send marker impl did not change API surface:\n%s", baseAPI)
	}

	bodyOnly := bytes.Replace(base, []byte(`write!(f, "a")`), []byte(`write!(f, "b")`), 1)
	if got, _ := rs.APISurface(TriggerExportedAPI, bodyOnly); got != baseAPI {
		t.Fatalf("trait method body edit should not change API surface:\nbase=%s\ngot=%s", baseAPI, got)
	}

	removedPrivateTypeImpl := bytes.Replace(base, []byte("impl std::fmt::Display for Hidden {\n    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {\n        write!(f, \"h\")\n    }\n}\n"), nil, 1)
	if got, _ := rs.APISurface(TriggerExportedAPI, removedPrivateTypeImpl); got != baseAPI {
		t.Fatalf("removing trait impl for private struct should not change API surface:\nbase=%s\ngot=%s", baseAPI, got)
	}

	removedPrivateTraitImpl := bytes.Replace(base, []byte("impl Secret for A {\n    fn hidden(&self) {}\n}\n"), nil, 1)
	if got, _ := rs.APISurface(TriggerExportedAPI, removedPrivateTraitImpl); got != baseAPI {
		t.Fatalf("removing private trait impl should not change API surface:\nbase=%s\ngot=%s", baseAPI, got)
	}

	crossFileImpl := []byte("impl std::fmt::Display for ExternalPub {\n    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result { Ok(()) }\n}\n")
	if got, _ := rs.APISurface(TriggerExportedAPI, crossFileImpl); !strings.Contains(got, "impl std::fmt::Display for ExternalPub") {
		t.Fatalf("cross-file trait impl missing from API surface: %q", got)
	}

	for _, ref := range []string{"&", "&'a ", "&mut ", "*const ", "*mut "} {
		block := func(typ string) []byte {
			return []byte("impl<'a> std::fmt::Display for " + ref + typ + " {\n    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result { Ok(()) }\n}\n")
		}
		if got, _ := rs.APISurface(TriggerExportedAPI, append(bytes.Clone(base), block("A")...)); got == baseAPI {
			t.Errorf("adding a pub trait impl for %sA did not change API surface", ref)
		}
		if spans := rs.FuncSpans("a.rs", block("A")); len(spans) != 1 || spans[0].Name != "A.fmt" {
			t.Errorf("impl for %sA: func spans = %v, want one named A.fmt", ref, spans)
		}
		if got, _ := rs.APISurface(TriggerExportedAPI, append(bytes.Clone(base), block("Hidden")...)); got != baseAPI {
			t.Errorf("a trait impl for %sHidden, a private struct, changed API surface", ref)
		}
	}
}

func TestLanguageAdapterTSPrivateTypeDependencies(t *testing.T) {
	js := JSAdapter()
	base := []byte(`type Leaf = number;
interface Mid {
  val: Leaf;
}
type Private = number;
type Unused = boolean;
const defaults = { port: 80 };
export type Public = Private;
export type DeepPublic = Mid;
export type Cfg = typeof defaults;
`)
	baseAPI, _ := js.APISurface(TriggerExportedAPI, base)

	muts := []struct {
		name string
		old  string
		new  string
	}{
		{"direct-private-type", "type Private = number;", "type Private = string;"},
		{"transitive-private-type", "type Leaf = number;", "type Leaf = string;"},
		{"typeof-private-const", "const defaults = { port: 80 };", "const defaults = { port: \"80\" };"},
	}
	for _, m := range muts {
		changed := bytes.Replace(base, []byte(m.old), []byte(m.new), 1)
		if got, _ := js.APISurface(TriggerExportedAPI, changed); got == baseAPI {
			t.Fatalf("%s: expected API surface change, remained:\n%s", m.name, got)
		}
	}

	unusedEdit := bytes.Replace(base, []byte("type Unused = boolean;"), []byte("type Unused = string;"), 1)
	if got, _ := js.APISurface(TriggerExportedAPI, unusedEdit); got != baseAPI {
		t.Fatalf("unreferenced private type edit should not change API surface:\nbase=%s\ngot=%s", baseAPI, got)
	}
}

func TestLanguageAdapterPythonAPIDecorators(t *testing.T) {
	py := PythonAdapter()
	base := []byte(`@dataclass(frozen=True)
class Config:
    port: int

    @classmethod
    def build(cls, port: int) -> "Config":
        return cls(port=port)

    @staticmethod
    def default_port() -> int:
        return 8080

    @property
    def url(self) -> str:
        return f":{self.port}"

    @lru_cache(maxsize=64)
    def cached(self, x: int) -> int:
        return x

    @staticmethod
    def _private_helper() -> int:
        return 1

    def plain(self) -> int:
        return 2
`)
	baseAPI, _ := py.APISurface(TriggerExportedAPI, base)

	muts := []struct {
		name string
		old  string
		new  string
	}{
		{"remove-classmethod", "    @classmethod\n", ""},
		{"remove-staticmethod", "    @staticmethod\n    def default_port", "    def default_port"},
		{"remove-property", "    @property\n", ""},
		{"change-dataclass-arg", "@dataclass(frozen=True)", "@dataclass(frozen=False)"},
	}
	for _, m := range muts {
		changed := bytes.Replace(base, []byte(m.old), []byte(m.new), 1)
		if got, _ := py.APISurface(TriggerExportedAPI, changed); got == baseAPI {
			t.Fatalf("%s: expected API surface change, remained:\n%s", m.name, got)
		}
	}

	cacheEdit := bytes.Replace(base, []byte("@lru_cache(maxsize=64)"), []byte("@lru_cache(maxsize=128)"), 1)
	if got, _ := py.APISurface(TriggerExportedAPI, cacheEdit); got != baseAPI {
		t.Fatalf("non-API cache decorator edit should not change API surface:\nbase=%s\ngot=%s", baseAPI, got)
	}

	privateDecEdit := bytes.Replace(base, []byte("    @staticmethod\n    def _private_helper"), []byte("    def _private_helper"), 1)
	if got, _ := py.APISurface(TriggerExportedAPI, privateDecEdit); got != baseAPI {
		t.Fatalf("private method decorator edit should not bleed into API surface:\nbase=%s\ngot=%s", baseAPI, got)
	}
}

func TestLanguageAdapterRustDeriveAndAPIAttributes(t *testing.T) {
	rs := RustAdapter()
	base := []byte(`#[derive(Clone)]
struct Hidden;

#[allow(dead_code)]
#[derive(
    Debug,
    Clone,
)]
#[non_exhaustive]
#[repr(C)]
pub struct A;
`)
	baseAPI, _ := rs.APISurface(TriggerExportedAPI, base)

	muts := []struct {
		name string
		old  string
		new  string
	}{
		{"remove-derive-clone", "    Clone,\n", ""},
		{"remove-non-exhaustive", "#[non_exhaustive]\n", ""},
		{"change-repr", "#[repr(C)]", "#[repr(transparent)]"},
	}
	for _, m := range muts {
		changed := bytes.Replace(base, []byte(m.old), []byte(m.new), 1)
		if got, _ := rs.APISurface(TriggerExportedAPI, changed); got == baseAPI {
			t.Fatalf("%s: expected API surface change, remained:\n%s", m.name, got)
		}
	}

	allowEdit := bytes.Replace(base, []byte("#[allow(dead_code)]\n"), nil, 1)
	if got, _ := rs.APISurface(TriggerExportedAPI, allowEdit); got != baseAPI {
		t.Fatalf("removing non-API allow attribute should not change API surface:\nbase=%s\ngot=%s", baseAPI, got)
	}

	privDeriveEdit := bytes.Replace(base, []byte("#[derive(Clone)]\nstruct Hidden;"), []byte("struct Hidden;"), 1)
	if got, _ := rs.APISurface(TriggerExportedAPI, privDeriveEdit); got != baseAPI {
		t.Fatalf("private struct derive edit should not change API surface:\nbase=%s\ngot=%s", baseAPI, got)
	}
}

type apiSurfaceCase struct {
	name string
	old  string
	new  string
}

func assertAPISurfaceCases(t *testing.T, adapter LanguageAdapter, base []byte, expectChange []apiSurfaceCase, expectStable []apiSurfaceCase) {
	t.Helper()
	baseAPI, ok := adapter.APISurface(TriggerExportedAPI, base)
	if !ok {
		t.Fatalf("%s adapter returned ok=false for TriggerExportedAPI", adapter.Name())
	}
	for _, tc := range expectChange {
		changed := bytes.Replace(base, []byte(tc.old), []byte(tc.new), 1)
		if bytes.Equal(changed, base) {
			t.Fatalf("%s: test fixture substring %q not found", tc.name, tc.old)
		}
		if got, _ := adapter.APISurface(TriggerExportedAPI, changed); got == baseAPI {
			t.Fatalf("%s: expected API surface change, remained:\n%s", tc.name, got)
		}
	}
	for _, tc := range expectStable {
		changed := bytes.Replace(base, []byte(tc.old), []byte(tc.new), 1)
		if bytes.Equal(changed, base) {
			t.Fatalf("%s: test fixture substring %q not found", tc.name, tc.old)
		}
		if got, _ := adapter.APISurface(TriggerExportedAPI, changed); got != baseAPI {
			t.Fatalf("%s: expected stable API surface:\nbase=%s\ngot=%s", tc.name, baseAPI, got)
		}
	}
}

func TestLanguageAdapterPythonModuleVars(t *testing.T) {
	py := PythonAdapter()
	base := []byte(`__all__ = ["default_port", "default_host"]
type UserID = int
default_port: int = 8080  # default port
default_host = "localhost"
default_delim = "("
default_headers = {
    "accept": "application/json",  # content type
}
_internal_port: int = 9000

if __name__ == "__main__":
    print(default_port)
`)
	baseAPI, _ := py.APISurface(TriggerExportedAPI, base)
	if strings.Contains(baseAPI, "__main__") || strings.Contains(baseAPI, "_internal_port") {
		t.Fatalf("unexpected non-public symbol in Python API surface:\n%s", baseAPI)
	}
	assertAPISurfaceCases(t, py, base,
		[]apiSurfaceCase{
			{"retype-var", "default_port: int = 8080", `default_port: str = "http"`},
			{"delete-var", "default_port: int = 8080  # default port\n", ""},
			{"change-unannotated", `default_host = "localhost"`, `default_host = "0.0.0.0"`},
			{"change-multiline-dict", `"accept": "application/json",`, `"accept": "text/plain",`},
			{"change-type-alias", "type UserID = int", "type UserID = str"},
			{"change-dunder-all", `"default_host"`, `"default_headers"`},
		},
		[]apiSurfaceCase{
			{"edit-private-var", "_internal_port: int = 9000", "_internal_port: int = 9001"},
			{"delete-private-var", "_internal_port: int = 9000\n", ""},
			{"comment-only-inline", "# default port", "# updated port"},
			{"comment-only-dict", "# content type", "# updated header"},
			{"main-guard-body", "print(default_port)", "print(default_host)"},
		},
	)
}

func TestLanguageAdapterPythonDataclassFieldDefaults(t *testing.T) {
	py := PythonAdapter()
	base := []byte(`from dataclasses import dataclass, field

@dataclass
class Config:
    port: int = 8080  # listen port
    tags: list[str] = field(
        default_factory=list,
        repr=True,
    )
    mode = "fast"
    _secret: str = "a"
    _internal = "x"
`)
	assertAPISurfaceCases(t, py, base,
		[]apiSurfaceCase{
			{"remove-default", "port: int = 8080", "port: int"},
			{"change-default", "port: int = 8080", "port: int = 9090"},
			{"change-field-option", "repr=True,", "init=False,"},
			{"change-class-attr", `mode = "fast"`, `mode = "safe"`},
			{"change-underscore-init-field", `_secret: str = "a"`, `_secret: str = "b"`},
		},
		[]apiSurfaceCase{
			{"comment-only", "# listen port", "# changed comment"},
			{"edit-unannotated-private-attr", `_internal = "x"`, `_internal = "y"`},
		},
	)
}

func TestLanguageAdapterRustInlineImplMultiplePubItems(t *testing.T) {
	rs := RustAdapter()
	base := []byte(`pub struct A;
impl A { pub fn one() { let x = 1; } pub fn two() { 2 } fn helper() { 3 } pub const MAX: usize = 10; }
`)
	assertAPISurfaceCases(t, rs, base,
		[]apiSurfaceCase{
			{"remove-second-pub-fn", " pub fn two() { 2 }", ""},
			{"change-second-sig", "pub fn two() { 2 }", "pub fn two(v: i32) { 2 }"},
			{"change-pub-const", "pub const MAX: usize = 10;", "pub const MAX: usize = 20;"},
		},
		[]apiSurfaceCase{
			{"edit-first-body", "let x = 1;", "let x = 9;"},
			{"edit-second-body", "pub fn two() { 2 }", "pub fn two() { 99 }"},
			{"remove-private-fn", " fn helper() { 3 }", ""},
		},
	)
}

func TestLanguageAdapterRustTraitDefaultMethodBodies(t *testing.T) {
	rs := RustAdapter()
	base := []byte(`pub trait InlineVal { fn get(&self) -> i32 { 1 } }

pub trait Value {
    type Out;
    const DEFAULT: i32 = 1;
    fn req(&self) -> Self::Out;
    #[must_use]
    fn get(&self) -> i32 {
        let x = 1;
        x
    }
}
`)
	assertAPISurfaceCases(t, rs, base,
		[]apiSurfaceCase{
			{"inline-return-type", "fn get(&self) -> i32 { 1 }", "fn get(&self) -> i64 { 1 }"},
			{"inline-drop-default-body", "fn get(&self) -> i32 { 1 }", "fn get(&self) -> i32;"},
			{"multiline-assoc-type", "type Out;", "type Output;"},
			{"multiline-assoc-const", "const DEFAULT: i32 = 1;", "const DEFAULT: i32 = 2;"},
			{"multiline-req-sig", "fn req(&self) -> Self::Out;", "fn req(&mut self) -> Self::Out;"},
			{"multiline-default-sig", "fn get(&self) -> i32 {", "fn get(&self) -> i64 {"},
			{"multiline-drop-must-use", "    #[must_use]\n", ""},
		},
		[]apiSurfaceCase{
			{"inline-default-body-only", "fn get(&self) -> i32 { 1 }", "fn get(&self) -> i32 { 2 }"},
			{"multiline-default-body-only", "        let x = 1;\n        x", "        let x = 2;\n        x + 1"},
		},
	)
}

func TestLanguageAdapterTSReferencedImports(t *testing.T) {
	js := JSAdapter()
	base := []byte(`import type { Options, UnusedType } from './v1';
import DefaultCfg, {
  RawConfig as Cfg, // cfg comment
  internalHelper,
} from './cfg-v1'
import * as Proto from './proto-v1';
import { unusedOnly } from './internal';
import SideEffect from './unused-default';

type LocalConfig = Cfg & { retries: number };

export function configure(opts: Options, cfg: LocalConfig, msg: Proto.Frame): void {
  internalHelper();
  unusedOnly();
}
`)
	assertAPISurfaceCases(t, js, base,
		[]apiSurfaceCase{
			{"change-type-import-source", "from './v1';", "from './v2';"},
			{"change-transitive-import-source", "from './cfg-v1'", "from './cfg-v2'"},
			{"change-aliased-import-origin", "RawConfig as Cfg,", "NewConfig as Cfg,"},
			{"change-namespace-import-source", "from './proto-v1';", "from './proto-v2';"},
		},
		[]apiSurfaceCase{
			{"edit-unreferenced-import", "from './internal';", "from './internal-v2';"},
			{"edit-unreferenced-sibling-in-type-import", ", UnusedType", ", UnusedType2"},
			{"edit-unreferenced-sibling-in-mixed-import", "  internalHelper,\n", "  internalHelper2,\n"},
			{"edit-unused-default-import", "from './unused-default';", "from './unused-default-v2';"},
			{"edit-unused-default-on-mixed-import", "DefaultCfg, ", "OtherDefault, "},
			{"comment-only-in-import", "// cfg comment", "// updated comment"},
			{"body-only-edit", "unusedOnly();", "internalHelper();"},
		},
	)
}

func TestLanguageAdapterRustPrivateTypeDependencies(t *testing.T) {
	rs := RustAdapter()
	base := []byte(`use crate::v1::{
    Options, // opts comment
    Config as InnerCfg,
    internal_helper,
};
use crate::unused::HiddenDep;

const MAX_ITEMS: usize = 16;
const UNUSED_LIMIT: usize = 8;

type Base = u32;
type Inner = Vec<Base>;
type UnusedAlias = u64;

#[derive(Clone)]
struct InnerRecord {
    pub cfg: InnerCfg,
}

trait Sealed {
    type Output;
    fn secret(&self) -> Self::Output {
        todo!()
    }
}

pub type Public = Inner;
pub type Items = [InnerRecord; MAX_ITEMS];
pub trait PublicApi: Sealed {}
pub fn configure(opts: Options) {
    internal_helper();
}
`)
	assertAPISurfaceCases(t, rs, base,
		[]apiSurfaceCase{
			{"change-direct-private-alias", "type Inner = Vec<Base>;", "type Inner = String;"},
			{"change-transitive-private-alias", "type Base = u32;", "type Base = u64;"},
			{"change-private-const-in-public-type", "const MAX_ITEMS: usize = 16;", "const MAX_ITEMS: usize = 32;"},
			{"change-private-struct-field", "pub cfg: InnerCfg,", "pub cfg: String,"},
			{"change-private-struct-derive", "#[derive(Clone)]\n", ""},
			{"change-private-supertrait-item", "type Output;", "type Out;"},
			{"change-referenced-use-path", "use crate::v1::{", "use crate::v2::{"},
			{"change-referenced-use-origin", "Config as InnerCfg,", "NewConfig as InnerCfg,"},
		},
		[]apiSurfaceCase{
			{"edit-unused-alias", "type UnusedAlias = u64;", "type UnusedAlias = String;"},
			{"edit-unused-const", "const UNUSED_LIMIT: usize = 8;", "const UNUSED_LIMIT: usize = 64;"},
			{"edit-unused-use", "use crate::unused::HiddenDep;", "use crate::unused::OtherDep;"},
			{"edit-unused-sibling-use", "    internal_helper,\n", "    other_helper,\n"},
			{"edit-private-supertrait-default-body", "todo!()", "unimplemented!()"},
			{"comment-only-in-use", "// opts comment", "// updated comment"},
			{"body-only-edit", "internal_helper();", "let _ = opts;"},
		},
	)
}

func TestLanguageAdapterJSInlineClassMethods(t *testing.T) {
	js := JSAdapter()
	base := []byte(`export class Value { host: string; static { init(); } private secret(): number { return 1; } #hidden() { return 2; } get(): number { return 1; } obj(): { port: number } { return { port: 80 }; } set(v: number): void { this.host = String(v); } }
`)
	assertAPISurfaceCases(t, js, base,
		[]apiSurfaceCase{
			{"change-prop-type", "host: string;", "host: number;"},
			{"change-get-return", "get(): number", "get(): string"},
			{"change-obj-return-type", "obj(): { port: number }", "obj(): { port: string }"},
			{"change-set-param", "set(v: number): void", "set(v: string): void"},
			{"remove-method", " get(): number { return 1; }", ""},
		},
		[]apiSurfaceCase{
			{"edit-get-body", "get(): number { return 1; }", "get(): number { return 2; }"},
			{"edit-obj-body", "return { port: 80 };", "return { port: 443 };"},
			{"edit-set-body", "this.host = String(v);", "this.host = '';"},
			{"edit-private-method", "private secret(): number { return 1; }", "private secret(): string { return 'a'; }"},
			{"edit-hash-private-method", "#hidden() { return 2; }", "#hidden() { return 9; }"},
			{"edit-static-block", "static { init(); }", "static { setup(); }"},
		},
	)
}

func TestLanguageAdapterPythonReferencedImports(t *testing.T) {
	py := PythonAdapter()
	base := []byte(`from typing import TYPE_CHECKING
from v1 import Options, internal_helper
from cfg_v1 import (
    RawConfig as Cfg,  # cfg comment
    unused_fn,
)
import pkg.v1
import pkg.unused
import proto_v1 as proto
from internal import only_in_body

if TYPE_CHECKING:
    from tc_v1 import Extra

type _LocalCfg = Cfg | None
_UnusedAlias = int

class _Base:
    base_id: int
    def base_helper(self) -> int:
        return 1

class Service(_Base):
    extra: "Extra"
    def configure(self, opts: Options, cfg: _LocalCfg, frame: proto.Frame, item: pkg.v1.Item) -> None:
        internal_helper()
        only_in_body()
        pkg.unused.run()
`)
	assertAPISurfaceCases(t, py, base,
		[]apiSurfaceCase{
			{"change-direct-from-import", "from v1 import", "from v2 import"},
			{"change-transitive-from-import", "from cfg_v1 import (", "from cfg_v2 import ("},
			{"change-aliased-origin", "RawConfig as Cfg,", "NewConfig as Cfg,"},
			{"change-dotted-import", "import pkg.v1", "import pkg.v2"},
			{"change-aliased-module-import", "import proto_v1 as proto", "import proto_v2 as proto"},
			{"change-type-checking-import", "from tc_v1 import Extra", "from tc_v2 import Extra"},
			{"change-private-alias", "type _LocalCfg = Cfg | None", "type _LocalCfg = Cfg"},
			{"change-private-base-field", "base_id: int", "base_id: str"},
		},
		[]apiSurfaceCase{
			{"edit-unreferenced-import", "from internal import only_in_body", "from internal_v2 import only_in_body"},
			{"edit-unreferenced-dotted-import", "import pkg.unused", "import pkg.unused2"},
			{"edit-unreferenced-sibling-import", ", internal_helper", ", other_helper"},
			{"edit-unreferenced-multiline-sibling", "    unused_fn,\n", "    unused_fn2,\n"},
			{"edit-unused-private-alias", "_UnusedAlias = int", "_UnusedAlias = str"},
			{"edit-private-base-method-body", "        return 1", "        return 2"},
			{"comment-only-in-import", "# cfg comment", "# updated comment"},
			{"body-only-edit", "only_in_body()", "internal_helper()"},
		},
	)
}

func TestLanguageAdapterCommonJSExports(t *testing.T) {
	js := JSAdapter()
	single := []byte("exports.configure = function(opts) { return opts; };\n")
	singleAPI, _ := js.APISurface(TriggerExportedAPI, single)
	emptyAPI, _ := js.APISurface(TriggerExportedAPI, nil)
	if singleAPI == "" || singleAPI == emptyAPI {
		t.Fatalf("CommonJS exports.configure produced empty surface: %q", singleAPI)
	}

	base := []byte(`const { parse, unusedReq } = require('./parser-v1');
function localRun(x: number): number {
  return x + 1;
}
function unexportedHelper(n: number): number {
  return n * 2;
}
exports.configure = function(opts: unknown): unknown { return opts; };
module.exports.format = (val: unknown): string => {
  return String(val);
};
exports.inferred = function(v: number) { return v; };
exports.VERSION = "1.0";
exports.Client = class Client {
  fetch(id: string): string {
    return id;
  }
  #secret() {
    return 1;
  }
};
module.exports = {
  parse,
  run: localRun,
  inline(a: number): number { return a; },
  arrow: (b: number): number => { return b; },
  MAX: 10,
};
`)
	assertAPISurfaceCases(t, js, base,
		[]apiSurfaceCase{
			{"remove-exports-fn", "exports.configure = function(opts: unknown): unknown { return opts; };\n", ""},
			{"change-exports-fn-param", "function(opts: unknown)", "function(opts: unknown, strict: boolean)"},
			{"change-module-exports-arrow-param", "(val: unknown): string =>", "(val: unknown, fmt: string): string =>"},
			{"change-exports-inferred-return", "exports.inferred = function(v: number) { return v; };", "exports.inferred = function(v: number) { return String(v); };"},
			{"change-exports-const", `exports.VERSION = "1.0";`, `exports.VERSION = "2.0";`},
			{"change-destructured-require-source", "require('./parser-v1')", "require('./parser-v2')"},
			{"change-local-exported-fn-sig", "function localRun(x: number): number", "function localRun(x: number, y: number): number"},
			{"change-object-inline-method-sig", "inline(a: number): number", "inline(a: number, b: number): number"},
			{"change-object-arrow-sig", "arrow: (b: number): number =>", "arrow: (b: number, c: number): number =>"},
			{"change-cjs-class-method-sig", "fetch(id: string): string", "fetch(id: string, opts: unknown): string"},
		},
		[]apiSurfaceCase{
			{"edit-exports-fn-body", "return opts;", "return null;"},
			{"edit-module-exports-arrow-body", "return String(val);", "return '';"},
			{"edit-local-exported-fn-body", "return x + 1;", "return x + 2;"},
			{"edit-unexported-helper", "function unexportedHelper(n: number): number", "function unexportedHelper(n: number, k: number): number"},
			{"edit-unused-require-sibling", ", unusedReq", ", unusedReq2"},
			{"edit-object-inline-method-body", "return a;", "return a + 1;"},
			{"edit-object-arrow-body", "return b;", "return b + 1;"},
			{"edit-cjs-class-method-body", "return id;", "return String(id);"},
			{"edit-cjs-class-private-method", "return 1;", "return 9;"},
		},
	)
}

func TestLanguageAdapterPythonReExports(t *testing.T) {
	py := PythonAdapter()
	explicitOnly := []byte("from .impl import configure as configure\n")
	explicitAPI, _ := py.APISurface(TriggerExportedAPI, explicitOnly)
	emptyAPI, _ := py.APISurface(TriggerExportedAPI, nil)
	if explicitAPI == "" || explicitAPI == emptyAPI {
		t.Fatalf("Python explicit re-export produced empty surface: %q", explicitAPI)
	}

	barrel := []byte(`"""Public package exports."""
from __future__ import annotations
from .impl import configure
from .impl import _internal
`)
	assertAPISurfaceCases(t, py, barrel,
		[]apiSurfaceCase{
			{"remove-barrel-reexport", "from .impl import configure\n", ""},
			{"change-barrel-reexport-source", "from .impl import configure", "from .v2 import configure"},
		},
		[]apiSurfaceCase{
			{"edit-barrel-private-import", "from .impl import _internal", "from .other import _internal"},
		},
	)

	mixed := []byte(`from .impl import configure as configure
from .extra import build, internal_only
from .star import *
import mod_a as mod_a

__all__ = ["build"]

def local() -> None:
    internal_only()
`)
	assertAPISurfaceCases(t, py, mixed,
		[]apiSurfaceCase{
			{"remove-explicit-from-reexport", "from .impl import configure as configure\n", ""},
			{"change-explicit-from-source", "from .impl import configure as configure", "from .v2 import configure as configure"},
			{"change-explicit-import-reexport", "import mod_a as mod_a", "import mod_b as mod_b"},
			{"change-star-reexport", "from .star import *", "from .star_v2 import *"},
			{"change-all-reexport-source", "from .extra import build, internal_only", "from .extra_v2 import build, internal_only"},
		},
		[]apiSurfaceCase{
			{"edit-unexported-sibling-in-mixed", ", internal_only", ", internal_only2"},
			{"body-only-edit", "    internal_only()", "    pass"},
		},
	)
}

func TestLanguageAdapterTSValueAliasExports(t *testing.T) {
	js := JSAdapter()
	base := []byte(`import type { Options } from './v1';
const impl = (x: number): number => x;
const blockImpl = (opts: Options): number => {
  return 1;
};
const alias = blockImpl;
function fnImpl(a: string): void {
  console.log(a);
}
function helper(n: number): number {
  return n;
}
export const configure = impl;
export const run = alias;
export const exec = fnImpl;
export function check(helper: string): void {
  console.log(helper);
}
`)
	assertAPISurfaceCases(t, js, base,
		[]apiSurfaceCase{
			{"add-param-arrow-alias", "const impl = (x: number): number => x;", "const impl = (x: number, y: number): number => x;"},
			{"add-param-transitive-block-arrow", "const blockImpl = (opts: Options): number => {", "const blockImpl = (opts: Options, strict: boolean): number => {"},
			{"change-transitive-import-via-value-alias", "from './v1';", "from './v2';"},
			{"add-param-fn-alias", "function fnImpl(a: string): void", "function fnImpl(a: string, b: number): void"},
		},
		[]apiSurfaceCase{
			{"edit-block-arrow-body", "return 1;", "return 2;"},
			{"edit-fn-alias-body", "console.log(a);", "console.log(a.trim());"},
			{"edit-unrelated-helper-sharing-param-name", "function helper(n: number): number", "function helper(n: string): string"},
		},
	)
}

func TestLanguageAdapterPythonPrivateFuncAliases(t *testing.T) {
	py := PythonAdapter()
	base := []byte(`from v1 import Options

def _impl(x: int, opts: Options) -> int:
    return x

def _unused(z: int) -> int:
    return z

configure = _impl

def api() -> int:
    return _unused(1)
`)
	assertAPISurfaceCases(t, py, base,
		[]apiSurfaceCase{
			{"add-param-private-func-alias", "def _impl(x: int, opts: Options) -> int:", "def _impl(x: int, y: int, opts: Options) -> int:"},
			{"change-return-private-func-alias", "def _impl(x: int, opts: Options) -> int:", "def _impl(x: int, opts: Options) -> str:"},
			{"change-import-via-private-func-alias", "from v1 import Options", "from v2 import Options"},
		},
		[]apiSurfaceCase{
			{"edit-private-func-alias-body", "    return x", "    return x + 1"},
			{"edit-unused-private-func-sig", "def _unused(z: int) -> int:", "def _unused(z: int, extra: str) -> str:"},
			{"edit-unused-private-func-body", "    return z", "    return z + 1"},
		},
	)
}

func TestLanguageAdapterRustArraySignatures(t *testing.T) {
	rs := RustAdapter()
	base := []byte(`pub fn digest() -> [u8; 32] { [0; 32] }

pub fn hash(
    input: [u8; 16],
) -> [u8; 32] {
    let mut out = [0; 32];
    out
}

pub type Key = [
    u8;
    32
];
`)
	assertAPISurfaceCases(t, rs, base,
		[]apiSurfaceCase{
			{"change-inline-return-array-len", "pub fn digest() -> [u8; 32]", "pub fn digest() -> [u8; 64]"},
			{"change-param-array-len", "input: [u8; 16],", "input: [u8; 24],"},
			{"change-multiline-return-array-len", ") -> [u8; 32] {", ") -> [u8; 64] {"},
			{"change-multiline-type-array-len", "    u8;\n    32\n];", "    u8;\n    64\n];"},
		},
		[]apiSurfaceCase{
			{"edit-inline-fn-body", "{ [0; 32] }", "{ [1; 32] }"},
			{"edit-multiline-fn-body", "let mut out = [0; 32];", "let mut out = [1; 32];"},
		},
	)
}

func TestLanguageAdapterJSCompactExportClauses(t *testing.T) {
	js := JSAdapter()
	base := []byte(`function run(x: number): number {
  return x;
}
type Opt = { ok: boolean };
export{run};
export type{Opt};
export*from'./re';
`)
	assertAPISurfaceCases(t, js, base,
		[]apiSurfaceCase{
			{"add-param-compact-export-fn", "function run(x: number): number", "function run(x: number, y: number): number"},
			{"remove-compact-export", "export{run};\n", ""},
			{"change-compact-type-export", "type Opt = { ok: boolean };", "type Opt = { ok: string };"},
			{"change-compact-star-reexport", "export*from'./re';", "export*from'./re2';"},
		},
		[]apiSurfaceCase{
			{"edit-compact-export-fn-body", "return x;", "return x + 1;"},
		},
	)
}

func TestLanguageAdapterTSAnonymousDefaultClass(t *testing.T) {
	js := JSAdapter()
	inline := []byte(`export default class { get(x: number): number { return x; } private secret(): void { return; } }
`)
	assertAPISurfaceCases(t, js, inline,
		[]apiSurfaceCase{
			{"inline-add-param", "get(x: number): number", "get(x: number, y: number): number"},
			{"inline-change-return", "get(x: number): number", "get(x: number): string"},
			{"inline-remove-method", " get(x: number): number { return x; }", ""},
		},
		[]apiSurfaceCase{
			{"inline-body-only", "return x;", "return x + 1;"},
			{"inline-private-method", "private secret(): void { return; }", "private secret(a: string): void { return; }"},
		},
	)

	multiline := []byte(`import { Base } from './base-v1';
export default class extends Base {
  port: number;
  private secret: string;
  get(x: number): number {
    return x;
  }
}
`)
	assertAPISurfaceCases(t, js, multiline,
		[]apiSurfaceCase{
			{"multiline-add-param", "get(x: number): number", "get(x: number, y: number): number"},
			{"multiline-change-prop", "port: number;", "port: string;"},
			{"multiline-change-base-import", "from './base-v1';", "from './base-v2';"},
		},
		[]apiSurfaceCase{
			{"multiline-body-only", "return x;", "return x + 1;"},
			{"multiline-private-prop", "private secret: string;", "private secret: number;"},
		},
	)
}

func TestLanguageAdapterPythonQuotedDelimitersInSig(t *testing.T) {
	py := PythonAdapter()
	base := []byte(`def wrap(close: str = ")", *, value: int) -> str:
    return close

def fmt(
    sep: str = "):[",
    tag: str = '):',
    count: int = 1,
) -> str:
    return sep
`)
	assertAPISurfaceCases(t, py, base,
		[]apiSurfaceCase{
			{"add-kwonly-param-after-quoted-paren", "*, value: int) -> str:", "*, value: int, extra: int) -> str:"},
			{"change-return-after-quoted-paren", "*, value: int) -> str:", "*, value: int) -> bytes:"},
			{"change-quoted-default", `close: str = ")"`, `close: str = "]"`},
			{"add-param-multiline-quoted-colon", "    count: int = 1,\n", "    count: int = 1,\n    strict: bool = False,\n"},
		},
		[]apiSurfaceCase{
			{"edit-wrap-body", "    return close", "    return close * 2"},
			{"edit-fmt-body", "    return sep", "    return sep + tag"},
		},
	)
	fldsA, _ := py.APISurface(TriggerStructField, []byte("class Model:\n    extra: \"Extra\"\n"))
	fldsB, _ := py.APISurface(TriggerStructField, []byte("class Model:\n    extra: \"Other\"\n"))
	if fldsA == "" || fldsA == fldsB {
		t.Fatalf("Python forward-ref struct field annotation lost: A=%q B=%q", fldsA, fldsB)
	}
}

func TestLanguageAdapterTSClassArrowProperties(t *testing.T) {
	js := JSAdapter()
	base := []byte(`export class Runner {
  run = (x: number): number => { return x + 1; };
  build = (n: number): { id: number } => {
    return { id: n };
  };
  fn = function(a: string): void {
    console.log(a);
  };
  cfg = { label: "=>" };
  private secret = (x: number): number => {
    return x;
  };
}
export class InlineRunner { run = (x: number): number => { return x + 1; }; host: string; }
`)
	assertAPISurfaceCases(t, js, base,
		[]apiSurfaceCase{
			{"multiline-arrow-param", "run = (x: number): number =>", "run = (x: number, y: number): number =>"},
			{"multiline-arrow-obj-return", "build = (n: number): { id: number } =>", "build = (n: number): { id: string } =>"},
			{"multiline-fn-prop-param", "fn = function(a: string): void", "fn = function(a: number): void"},
			{"non-func-obj-prop", `cfg = { label: "=>" };`, `cfg = { label: "->" };`},
			{"inline-arrow-param", "InlineRunner { run = (x: number): number =>", "InlineRunner { run = (x: number): string =>"},
			{"inline-sibling-prop", "host: string;", "host: number;"},
		},
		[]apiSurfaceCase{
			{"multiline-arrow-body", "  run = (x: number): number => { return x + 1; };", "  run = (x: number): number => { return x + 2; };"},
			{"multiline-block-arrow-body", "return { id: n };", "return { id: n + 1 };"},
			{"multiline-fn-prop-body", "console.log(a);", "console.warn(a);"},
			{"multiline-private-arrow-prop", "private secret = (x: number): number => {\n    return x;\n  };", "private secret = (x: string): string => {\n    return x;\n  };"},
			{"inline-arrow-body", "InlineRunner { run = (x: number): number => { return x + 1; };", "InlineRunner { run = (x: number): number => { return x + 9; };"},
		},
	)
}

func TestLanguageAdapterJSGeneratorMethods(t *testing.T) {
	js := JSAdapter()
	base := []byte(`export class Stream {
  *run(x: number): Generator<number> {
    yield x;
  }
  async *fetch(id: string): AsyncGenerator<string> {
    yield id;
  }
  private *secret(): Generator<number> {
    yield 1;
  }
  *#hidden(): Generator<number> {
    yield 2;
  }
}
export class InlineStream { *gen(n: number): Generator<number> { yield n; } }
export function* items(limit: number): Generator<number> {
  yield limit;
}
`)
	assertAPISurfaceCases(t, js, base,
		[]apiSurfaceCase{
			{"add-param-gen-method", "*run(x: number): Generator<number>", "*run(x: number, y: number): Generator<number>"},
			{"remove-gen-method", "  *run(x: number): Generator<number> {\n    yield x;\n  }\n", ""},
			{"add-param-async-gen-method", "async *fetch(id: string): AsyncGenerator<string>", "async *fetch(id: string, opts: boolean): AsyncGenerator<string>"},
			{"change-inline-gen-method", "*gen(n: number): Generator<number>", "*gen(n: string): Generator<string>"},
			{"change-top-level-gen-fn", "export function* items(limit: number): Generator<number>", "export function* items(limit: number, step: number): Generator<number>"},
		},
		[]apiSurfaceCase{
			{"edit-gen-method-body", "    yield x;", "    yield x + 1;"},
			{"edit-async-gen-method-body", "    yield id;", "    yield id.trim();"},
			{"edit-private-gen-method", "    yield 1;", "    yield 9;"},
			{"edit-hash-private-gen-method", "    yield 2;", "    yield 8;"},
			{"edit-inline-gen-body", "{ yield n; }", "{ yield n + 1; }"},
			{"edit-top-level-gen-body", "  yield limit;", "  yield limit + 1;"},
		},
	)
}

func TestLanguageAdapterJSComputedAndOpeningLineClassMembers(t *testing.T) {
	js := JSAdapter()
	suites := []struct {
		name         string
		base         string
		expectChange []apiSurfaceCase
		expectStable []apiSurfaceCase
	}{
		{
			name: "computed-members",
			base: `const KEY = "tag";
const UNUSED = "noop";
export class Values {
  [Symbol.iterator](): Iterator<number> {
    return [][Symbol.iterator]();
  }
  async *[Symbol.asyncIterator](limit: number): AsyncGenerator<number> {
    yield limit;
  }
  get [Symbol.toStringTag](): string {
    return "Values";
  }
  [KEY]: string;
  private [Symbol.for("secret")](): void {
    console.log("hidden");
  }
}
export class InlineValues { [Symbol.iterator](): Iterator<number> { return [][Symbol.iterator](); } }
`,
			expectChange: []apiSurfaceCase{
				{"remove-computed-iterator", "  [Symbol.iterator](): Iterator<number> {\n    return [][Symbol.iterator]();\n  }\n", ""},
				{"change-computed-iterator-return", "[Symbol.iterator](): Iterator<number>", "[Symbol.iterator](): Iterator<string>"},
				{"add-param-computed-async-gen", "async *[Symbol.asyncIterator](limit: number)", "async *[Symbol.asyncIterator](limit: number, step: number)"},
				{"change-computed-getter-return", "get [Symbol.toStringTag](): string", "get [Symbol.toStringTag](): number"},
				{"change-computed-prop-type", "[KEY]: string;", "[KEY]: number;"},
				{"change-computed-prop-const", `const KEY = "tag";`, `const KEY = "label";`},
				{"change-inline-computed-method", "InlineValues { [Symbol.iterator](): Iterator<number>", "InlineValues { [Symbol.iterator](): Iterator<string>"},
			},
			expectStable: []apiSurfaceCase{
				{"edit-computed-iterator-body", "    return [][Symbol.iterator]();", "    return [1][Symbol.iterator]();"},
				{"edit-computed-async-gen-body", "    yield limit;", "    yield limit + 1;"},
				{"edit-computed-getter-body", `    return "Values";`, `    return "Items";`},
				{"edit-private-computed-method", `    console.log("hidden");`, `    console.log("changed");`},
				{"edit-inline-computed-body", "{ return [][Symbol.iterator](); }", "{ return [1][Symbol.iterator](); }"},
				{"edit-unused-const", `const UNUSED = "noop";`, `const UNUSED = "other";`},
			},
		},
		{
			name: "multiline-opening-and-closing-lines",
			base: `export class Values { run(x: number): void {
  const local = x;
  console.log(local);
}
}
export class Mixed { host: string; run(x: number): number {
  return x;
}
  extra(y: string): void {
    console.log(y);
  }
}
export class NoSemi { label: string
  ping(): void {
    console.log("ok");
  }
}
export class Closing {
  port: number;
  get(): number { return 1; } }
export class OpeningPrivate { private secret(x: number): void {
  const hidden = x;
  console.log(hidden);
}
  pub(n: number): number {
    return n;
  }
}
`,
			expectChange: []apiSurfaceCase{
				{"opening-multiline-method-add-param", "export class Values { run(x: number): void {", "export class Values { run(x: number, y: number): void {"},
				{"opening-multiline-method-remove", "export class Values { run(x: number): void {\n  const local = x;\n  console.log(local);\n}\n}", "export class Values {\n}"},
				{"opening-inline-prop-change", "export class Mixed { host: string;", "export class Mixed { host: number;"},
				{"opening-second-multiline-method-change", "host: string; run(x: number): number {", "host: string; run(x: number): string {"},
				{"following-method-after-opening-multiline", "extra(y: string): void", "extra(y: number): void"},
				{"opening-nosemi-prop-change", "export class NoSemi { label: string", "export class NoSemi { label: number"},
				{"following-method-after-nosemi-prop", "ping(): void", "ping(v: number): void"},
				{"closing-line-method-change", "get(): number { return 1; } }", "get(k: string): number { return 1; } }"},
				{"opening-private-following-pub-change", "pub(n: number): number", "pub(n: string): number"},
			},
			expectStable: []apiSurfaceCase{
				{"opening-multiline-method-body", "  const local = x;", "  const local = x + 1;"},
				{"opening-second-multiline-method-body", "  return x;", "  return x + 1;"},
				{"nosemi-method-body", `    console.log("ok");`, `    console.log("done");`},
				{"closing-line-method-body", "get(): number { return 1; } }", "get(): number { return 2; } }"},
				{"opening-private-method-body", "  const hidden = x;", "  const hidden = x + 1;"},
				{"opening-private-method-sig", "private secret(x: number): void", "private secret(x: string): void"},
			},
		},
		{
			name: "literal-named-members",
			base: `export class Value {
  "run"(x: number): void {
    console.log(x);
  }
  'get-item'(id: string): number {
    return id.length;
  }
  0(n: number): number {
    return n + 1;
  }
  "tag": string = "v1";
  42: number;
  private "secret"(x: number): void {
    console.log(x);
  }
}
export class InlineValue { "run"(x: number): void { console.log(x); } 0(n: number): number { return n; } }
`,
			expectChange: []apiSurfaceCase{
				{"multiline-quoted-add-param", `"run"(x: number): void`, `"run"(x: number, y: number): void`},
				{"multiline-quoted-rename", `"run"(x: number): void`, `"exec"(x: number): void`},
				{"multiline-single-quoted-return", `'get-item'(id: string): number`, `'get-item'(id: string): string`},
				{"multiline-numeric-method-param", `0(n: number): number`, `0(n: string): number`},
				{"multiline-quoted-prop-type", `"tag": string = "v1";`, `"tag": number = 1;`},
				{"multiline-numeric-prop-type", `42: number;`, `42: string;`},
				{"inline-quoted-add-param", `InlineValue { "run"(x: number): void`, `InlineValue { "run"(x: number, y: number): void`},
				{"inline-numeric-method-param", `0(n: number): number { return n; }`, `0(n: number, k: number): number { return n; }`},
			},
			expectStable: []apiSurfaceCase{
				{"multiline-quoted-body", "    console.log(x);", "    console.warn(x);"},
				{"multiline-single-quoted-body", "    return id.length;", "    return id.length + 1;"},
				{"multiline-numeric-body", "    return n + 1;", "    return n + 2;"},
				{"multiline-private-quoted-method", `  private "secret"(x: number): void`, `  private "secret"(x: string): void`},
				{"inline-quoted-body", `{ console.log(x); }`, `{ console.warn(x); }`},
				{"inline-numeric-body", `{ return n; }`, `{ return n + 1; }`},
			},
		},
		{
			name: "typed-expr-arrows",
			base: `function helper(n: number): number {
  return n;
}
export const run = (x: number): number => x + 1;
export const annotated: (x: number) => number = (x) => x + 1;
export const wrap = <T>(x: T): { val: T } => ({ val: x });
export const multi = (x: number): number =>
  helper(
    x,
  );
export const curried = (a: number) => (b: number): number => a + b;
export const inferred = (x: number) => x + 1;
export function higherOrder(x: number): (y: string) => number {
  return (y) => y.length + x;
}
export default (x: number): number => x * 2;
export class Calc {
  inc = (x: number): number => x + 1;
  mul: (a: number) => number = (a) => a * 2;
}
export class InlineCalc { inc = (x: number): number => x + 1; host: string; }
`,
			expectChange: []apiSurfaceCase{
				{"typed-arrow-add-param", "export const run = (x: number): number =>", "export const run = (x: number, y: number): number =>"},
				{"typed-arrow-change-return", "export const run = (x: number): number =>", "export const run = (x: number): string =>"},
				{"lhs-typed-arrow-change-type", "export const annotated: (x: number) => number =", "export const annotated: (x: string) => number ="},
				{"generic-arrow-return-type", "export const wrap = <T>(x: T): { val: T } =>", "export const wrap = <T>(x: T): { item: T } =>"},
				{"curried-inner-param-change", "(b: number): number =>", "(b: string): number =>"},
				{"inferred-arrow-expr-change", "export const inferred = (x: number) => x + 1;", "export const inferred = (x: number) => String(x);"},
				{"higher-order-fn-return-change", "export function higherOrder(x: number): (y: string) => number", "export function higherOrder(x: number): (y: string) => boolean"},
				{"default-typed-arrow-return", "export default (x: number): number =>", "export default (x: number): string =>"},
				{"class-prop-typed-arrow-return", "  inc = (x: number): number =>", "  inc = (x: number): string =>"},
				{"inline-class-prop-typed-arrow-return", "InlineCalc { inc = (x: number): number =>", "InlineCalc { inc = (x: number): string =>"},
			},
			expectStable: []apiSurfaceCase{
				{"typed-arrow-expr-body", "export const run = (x: number): number => x + 1;", "export const run = (x: number): number => x + 2;"},
				{"typed-arrow-expr-to-block", "export const run = (x: number): number => x + 1;", "export const run = (x: number): number => { return x + 1; };"},
				{"lhs-typed-arrow-expr-body", "export const annotated: (x: number) => number = (x) => x + 1;", "export const annotated: (x: number) => number = (x) => x * 3;"},
				{"generic-arrow-expr-body", "=> ({ val: x });", "=> ({ val: x as T });"},
				{"multiline-arrow-expr-body", "  helper(\n    x,\n  );", "  helper(\n    x + 1,\n  );"},
				{"helper-not-retained-from-stripped-body", "function helper(n: number): number", "function helper(n: number, extra?: boolean): number"},
				{"curried-inner-expr-body", "=> a + b;", "=> a * b;"},
				{"default-typed-arrow-expr-body", "export default (x: number): number => x * 2;", "export default (x: number): number => x * 3;"},
				{"class-prop-typed-arrow-body", "  inc = (x: number): number => x + 1;", "  inc = (x: number): number => x + 9;"},
				{"class-prop-lhs-typed-arrow-body", "  mul: (a: number) => number = (a) => a * 2;", "  mul: (a: number) => number = (a) => a * 4;"},
				{"inline-class-prop-typed-arrow-body", "InlineCalc { inc = (x: number): number => x + 1;", "InlineCalc { inc = (x: number): number => x + 9;"},
			},
		},
		{
			name: "multi-var-and-nested-generics",
			base: `export const a = (x: number): number => x, b = (v: string): string => v;
export const blkA = (x: number): number => { return x; }, blkB = (v: string): string => { return v; };
export const rec: Record<string, number> = { x: 1, y: 2 }, cmp = 1 < 2 ? 3 : 4, tail = (z: boolean): boolean => z;
export class API {
  run<T extends Record<string, unknown>>(x: T): T {
    return x;
  }
  deep<K, V extends Map<K, Array<string>>>(m: V): V {
    return m;
  }
  async *stream<T extends Record<string, (a: number) => void>>(item: T): AsyncGenerator<T> {
    yield item;
  }
  private secret<T extends Record<string, unknown>>(x: T): T {
    return x;
  }
}
export class InlineAPI { run<T extends Record<string, unknown>>(x: T): T { return x; } }
`,
			expectChange: []apiSurfaceCase{
				{"multi-var-second-arrow-add-param", "b = (v: string): string => v;", "b = (v: string, k: number): string => v;"},
				{"multi-var-first-arrow-add-param", "export const a = (x: number): number => x,", "export const a = (x: number, y: number): number => x,"},
				{"multi-var-remove-second", ", b = (v: string): string => v", ""},
				{"multi-var-block-second-param", "blkB = (v: string): string => { return v; };", "blkB = (v: string, k: boolean): string => { return v; };"},
				{"multi-var-after-record-and-cmp", "tail = (z: boolean): boolean => z;", "tail = (z: number): boolean => z;"},
				{"nested-generic-method-add-param", "run<T extends Record<string, unknown>>(x: T): T", "run<T extends Record<string, unknown>>(x: T, strict: boolean): T"},
				{"nested-generic-method-remove", "  run<T extends Record<string, unknown>>(x: T): T {\n    return x;\n  }\n", ""},
				{"deep-nested-generic-method-constraint", "Map<K, Array<string>>", "Map<K, Array<number>>"},
				{"nested-generic-arrow-constraint-method", "stream<T extends Record<string, (a: number) => void>>(item: T)", "stream<T extends Record<string, (a: string) => void>>(item: T)"},
				{"inline-nested-generic-method-param", "InlineAPI { run<T extends Record<string, unknown>>(x: T): T", "InlineAPI { run<T extends Record<string, unknown>>(x: T, y: number): T"},
			},
			expectStable: []apiSurfaceCase{
				{"multi-var-first-expr-body", "export const a = (x: number): number => x,", "export const a = (x: number): number => x + 1,"},
				{"multi-var-second-expr-body", "b = (v: string): string => v;", "b = (v: string): string => v.trim();"},
				{"multi-var-block-bodies", "{ return x; }, blkB = (v: string): string => { return v; };", "{ return x + 1; }, blkB = (v: string): string => { return v.trim(); };"},
				{"nested-generic-method-body", "    return x;", "    return { ...x };"},
				{"deep-nested-generic-method-body", "    return m;", "    return new Map(m) as V;"},
				{"private-nested-generic-method", "  private secret<T extends Record<string, unknown>>(x: T): T", "  private secret<T extends Record<string, string>>(x: T, y: number): T"},
				{"inline-nested-generic-method-body", "InlineAPI { run<T extends Record<string, unknown>>(x: T): T { return x; } }", "InlineAPI { run<T extends Record<string, unknown>>(x: T): T { return { ...x }; } }"},
			},
		},
		{
			name: "ts-namespaces",
			base: `import type { Shared } from './v1';
export namespace InlineNS { export interface Options { size: number; } export function run(x: number): void { console.log(x); } }
export namespace API {
  interface Internal { tag: string; }
  function helper(): number { return 1; }
  export interface Options {
    size: number;
    shared: Shared;
  }
  export function configure(opts: Options, inner: Internal): void {
    console.log(opts, inner);
  }
  export namespace V2 {
    export type Mode = "fast" | "safe";
  }
}
export declare namespace Ambient {
  interface Config {
    host: string;
  }
  function connect(cfg: Config): void;
  namespace Sub {
    type Flag = boolean;
  }
}
`,
			expectChange: []apiSurfaceCase{
				{"inline-ns-interface-field-type", "export namespace InlineNS { export interface Options { size: number; }", "export namespace InlineNS { export interface Options { size: string; }"},
				{"inline-ns-fn-add-param", "export function run(x: number): void", "export function run(x: number, y: number): void"},
				{"multiline-ns-interface-field", "    size: number;", "    size: string;"},
				{"multiline-ns-fn-param", "export function configure(opts: Options, inner: Internal): void", "export function configure(opts: Options, inner: Internal, strict: boolean): void"},
				{"multiline-ns-referenced-internal-type", "interface Internal { tag: string; }", "interface Internal { tag: number; }"},
				{"multiline-ns-outer-import", "from './v1';", "from './v2';"},
				{"nested-ns-type-change", `export type Mode = "fast" | "safe";`, `export type Mode = "fast";`},
				{"ambient-ns-interface-field", "    host: string;", "    host: number;"},
				{"ambient-ns-fn-param", "function connect(cfg: Config): void;", "function connect(cfg: Config, retries: number): void;"},
				{"ambient-nested-ns-type", "    type Flag = boolean;", "    type Flag = number;"},
			},
			expectStable: []apiSurfaceCase{
				{"inline-ns-fn-body", "{ console.log(x); }", "{ console.warn(x); }"},
				{"multiline-ns-fn-body", "    console.log(opts, inner);", "    console.warn(opts, inner);"},
				{"multiline-ns-private-helper", "function helper(): number { return 1; }", "function helper(n: number): number { return n; }"},
			},
		},
	}
	for _, s := range suites {
		t.Run(s.name, func(t *testing.T) {
			assertAPISurfaceCases(t, js, []byte(s.base), s.expectChange, s.expectStable)
		})
	}
}

func TestLanguageAdapterPythonNestedClasses(t *testing.T) {
	py := PythonAdapter()
	base := []byte(`from dataclasses import dataclass
from v1 import Config

class API:
    @dataclass
    class Options:
        port: int = 8080
        cfg: Config = None

        def validate(self, strict: bool) -> bool:
            return self.port > 0

        class Sub:
            flag: bool = True

        class _HiddenSub:
            token: str = "x"

    class _Internal:
        secret: int = 1

    def run(self) -> None:
        pass
`)
	assertAPISurfaceCases(t, py, base,
		[]apiSurfaceCase{
			{"change-nested-field-type", "        port: int = 8080", "        port: str = \"8080\""},
			{"change-nested-field-default", "        port: int = 8080", "        port: int = 9090"},
			{"change-nested-method-param", "def validate(self, strict: bool) -> bool:", "def validate(self, strict: bool, mode: str) -> bool:"},
			{"change-deep-nested-field", "            flag: bool = True", "            flag: int = 1"},
			{"change-nested-decorator", "    @dataclass\n", ""},
			{"change-nested-referenced-import", "from v1 import Config", "from v2 import Config"},
			{"remove-nested-class", "    @dataclass\n    class Options:\n        port: int = 8080\n        cfg: Config = None\n\n        def validate(self, strict: bool) -> bool:\n            return self.port > 0\n\n        class Sub:\n            flag: bool = True\n\n        class _HiddenSub:\n            token: str = \"x\"\n\n", ""},
		},
		[]apiSurfaceCase{
			{"edit-nested-method-body", "            return self.port > 0", "            return self.port >= 0"},
			{"edit-private-nested-class", "        secret: int = 1", "        secret: str = \"2\""},
			{"edit-private-deep-nested-class", "            token: str = \"x\"", "            token: str = \"y\""},
		},
	)
}

func TestLanguageAdapterRustMacroExport(t *testing.T) {
	rs := RustAdapter()
	onlyMacro := []byte("#[macro_export]\nmacro_rules! configure {\n    () => { 1 };\n}\n")
	if got, ok := rs.APISurface(TriggerExportedAPI, onlyMacro); !ok || got == "" {
		t.Fatalf("expected non-empty API surface for #[macro_export] macro_rules!, got ok=%v surface=%q", ok, got)
	}
	base := []byte(`#[macro_export]
macro_rules! configure {
    () => { 1 };
    ($x:expr) => { $x + 1 };
}

#[macro_export] macro_rules! inline_mac { () => { 10 }; }

#[macro_export(local_inner_macros)]
macro_rules! paren_mac (
    ($k:ident) => { stringify!($k) };
);

macro_rules! internal_only {
    () => { 99 };
}
`)
	assertAPISurfaceCases(t, rs, base,
		[]apiSurfaceCase{
			{"remove-exported-macro", "#[macro_export]\nmacro_rules! configure {\n    () => { 1 };\n    ($x:expr) => { $x + 1 };\n}\n", ""},
			{"rename-exported-macro", "macro_rules! configure {", "macro_rules! setup {"},
			{"change-exported-macro-matcher", "($x:expr) => { $x + 1 };", "($x:expr, $y:expr) => { $x + 1 };"},
			{"remove-inline-exported-macro", "#[macro_export] macro_rules! inline_mac { () => { 10 }; }\n", ""},
			{"change-paren-macro-matcher", "($k:ident) => { stringify!($k) };", "($k:ty) => { stringify!($k) };"},
			{"change-macro-export-attr-arg", "#[macro_export(local_inner_macros)]", "#[macro_export]"},
		},
		[]apiSurfaceCase{
			{"edit-exported-macro-expansion-body", "() => { 1 };", "() => { 2 };"},
			{"edit-inline-exported-macro-body", "{ 10 }", "{ 20 }"},
			{"edit-internal-non-exported-macro", "() => { 99 };", "($a:expr) => { $a };"},
		},
	)
}

func TestLanguageAdapterPythonGenericFunctions(t *testing.T) {
	py := PythonAdapter()
	onlyGen := []byte("def configure[T](x: T) -> T:\n    return x\n")
	if got, ok := py.APISurface(TriggerExportedAPI, onlyGen); !ok || got == "" {
		t.Fatalf("expected non-empty API surface for generic def, got ok=%v surface=%q", ok, got)
	}
	if spans := py.FuncSpans("mod.py", onlyGen); len(spans) != 1 || spans[0].Name != "configure" {
		t.Fatalf("expected FuncSpans to include generic def configure, got %+v", spans)
	}
	base := []byte(`type Mapping[K, V: list[int]] = dict[K, V]

def configure[T](x: T) -> T:
    return x

async def fetch[T: dict[str, list[int]], **P](item: T) -> list[T]:
    return [item]

class Box[T: list[int]]:
    def map[U](self, val: T) -> U:
        return val

    def _hidden[U](self, val: U) -> U:
        return val
`)
	assertAPISurfaceCases(t, py, base,
		[]apiSurfaceCase{
			{"generic-fn-add-param", "def configure[T](x: T) -> T:", "def configure[T](x: T, y: T) -> T:"},
			{"generic-fn-remove", "def configure[T](x: T) -> T:\n    return x\n\n", ""},
			{"generic-async-nested-bound", "T: dict[str, list[int]]", "T: dict[str, list[str]]"},
			{"generic-method-add-param", "def map[U](self, val: T) -> U:", "def map[U](self, val: T, extra: U) -> U:"},
			{"generic-type-alias-nested-bound", "type Mapping[K, V: list[int]] = dict[K, V]", "type Mapping[K, V: list[str]] = dict[K, V]"},
		},
		[]apiSurfaceCase{
			{"generic-fn-body", "    return x", "    return x or x"},
			{"generic-async-body", "    return [item]", "    return [item, item]"},
			{"generic-method-body", "        return val", "        return val or val"},
			{"generic-private-method", "    def _hidden[U](self, val: U) -> U:", "    def _hidden[U](self, val: U, n: int) -> U:"},
		},
	)
}

func TestLanguageAdapterRustPubMod(t *testing.T) {
	rs := RustAdapter()
	inlineBefore := []byte("pub mod api { pub fn configure(x: u32) {} }\n")
	inlineAfter := []byte("pub mod api { pub fn configure(x: u32, y: u32) {} }\n")
	s1, ok1 := rs.APISurface(TriggerExportedAPI, inlineBefore)
	s2, ok2 := rs.APISurface(TriggerExportedAPI, inlineAfter)
	if !ok1 || !ok2 || s1 == s2 {
		t.Fatalf("expected inline pub mod signature change to change surface: s1=%q s2=%q", s1, s2)
	}
	base := []byte(`type ParentType = u64;

pub mod external;

pub mod inline_api { pub fn configure(x: u32) { let _ = x; } pub struct Tag { pub id: u32 } fn priv_fn() {} }

pub mod api {
    use crate::v1::Config;
    type LocalAlias = i32;
    fn secret() -> i32 { 1 }

    pub struct Options {
        pub cfg: Config,
        pub count: LocalAlias,
        pub parent: super::ParentType,
    }

    pub fn run(opts: Options) -> u32 {
        let _ = secret();
        opts.count as u32
    }

    pub mod v2 {
        pub fn exec(flag: bool) -> bool {
            flag
        }
    }
}

mod hidden_mod {
    pub fn invisible(x: u32) -> u32 { x }
}
`)
	assertAPISurfaceCases(t, rs, base,
		[]apiSurfaceCase{
			{"inline-mod-add-param", "pub fn configure(x: u32)", "pub fn configure(x: u32, y: u32)"},
			{"inline-mod-delete-fn", " pub fn configure(x: u32) { let _ = x; }", ""},
			{"inline-mod-struct-field", "pub struct Tag { pub id: u32 }", "pub struct Tag { pub id: String }"},
			{"external-mod-rename", "pub mod external;", "pub mod external_v2;"},
			{"multiline-mod-fn-param", "pub fn run(opts: Options) -> u32", "pub fn run(opts: Options, strict: bool) -> u32"},
			{"multiline-mod-inner-use", "use crate::v1::Config;", "use crate::v2::Config;"},
			{"multiline-mod-local-alias", "type LocalAlias = i32;", "type LocalAlias = i64;"},
			{"multiline-mod-parent-super-type", "type ParentType = u64;", "type ParentType = u128;"},
			{"nested-mod-fn-param", "pub fn exec(flag: bool) -> bool", "pub fn exec(flag: bool, mode: u8) -> bool"},
		},
		[]apiSurfaceCase{
			{"inline-mod-fn-body", "{ let _ = x; }", "{ let _ = x + 1; }"},
			{"inline-mod-priv-fn", "fn priv_fn() {}", "fn priv_fn(a: i32) {}"},
			{"multiline-mod-fn-body", "        opts.count as u32", "        (opts.count + 1) as u32"},
			{"multiline-mod-priv-fn", "fn secret() -> i32 { 1 }", "fn secret(a: i32) -> i32 { a }"},
			{"hidden-mod-edit", "pub fn invisible(x: u32) -> u32 { x }", "pub fn invisible(x: u64) -> u64 { x }"},
		},
	)
}

func TestLanguageAdapterRustPrivateModReexports(t *testing.T) {
	rs := RustAdapter()
	base := []byte(`type TopAlias = u64;

mod internal {
    struct InnerPriv {
        x: u32,
    }

    pub struct Options {
        pub port: u32,
        pub inner: InnerPriv,
        pub top: super::TopAlias,
    }

    impl Options {
        pub fn default_port() -> u32 {
            8080
        }
    }

    impl std::fmt::Display for Options {
        fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
            write!(f, "{}", self.port)
        }
    }

    pub fn build(opts: Options) -> u32 {
        opts.port
    }

    pub struct Unused {
        pub hidden: u32,
    }

    impl Unused {
        pub fn ignored() -> u32 { 0 }
    }

    pub mod sub {
        pub struct Deep {
            pub id: u64,
        }
        pub struct SiblingUnused {
            pub skip: bool,
        }
    }

    mod leaf {
        pub struct Leaf {
            pub v: u8,
        }
    }
    pub use leaf::*;
}

mod glob_mod {
    pub struct Exported {
        pub flag: bool,
    }
    pub fn helper(n: usize) -> usize {
        n + 1
    }
}

pub use internal::Options;
pub use self::internal::{build as run_build, sub::Deep, Leaf};
pub use glob_mod::*;
`)
	assertAPISurfaceCases(t, rs, base,
		[]apiSurfaceCase{
			{"reexported-struct-field", "pub port: u32,", "pub port: u16,"},
			{"reexported-struct-impl-sig", "pub fn default_port() -> u32", "pub fn default_port(fallback: u32) -> u32"},
			{"reexported-struct-trait-impl", "impl std::fmt::Display for Options", "impl std::fmt::Debug for Options"},
			{"reexported-struct-inner-priv-dep", "x: u32,", "x: u64,"},
			{"reexported-struct-super-top-dep", "type TopAlias = u64;", "type TopAlias = u128;"},
			{"reexported-aliased-fn-param", "pub fn build(opts: Options) -> u32", "pub fn build(opts: Options, strict: bool) -> u32"},
			{"reexported-nested-submod-struct", "pub id: u64,", "pub id: String,"},
			{"reexported-via-inner-glob", "pub v: u8,", "pub v: u16,"},
			{"glob-reexported-struct", "pub flag: bool,", "pub flag: u8,"},
			{"glob-reexported-fn", "pub fn helper(n: usize) -> usize", "pub fn helper(n: u64) -> u64"},
		},
		[]apiSurfaceCase{
			{"reexported-fn-body", "        opts.port", "        opts.port + 1"},
			{"reexported-impl-body", "            8080", "            9090"},
			{"reexported-trait-impl-body", `write!(f, "{}", self.port)`, `write!(f, "p={}", self.port)`},
			{"glob-reexported-fn-body", "        n + 1", "        n + 2"},
			{"unexported-sibling-struct", "pub hidden: u32,", "pub hidden: u64,"},
			{"unexported-sibling-impl", "pub fn ignored() -> u32 { 0 }", "pub fn ignored(x: u32) -> u32 { x }"},
			{"unexported-nested-sibling", "pub skip: bool,", "pub skip: u8,"},
		},
	)
}

func TestLanguageAdapterRustOpeningLineTraitAndImplMembers(t *testing.T) {
	rs := RustAdapter()
	base := []byte(`pub trait API { fn configure(&self, x: u32);
    fn next(&self) -> bool;
}

pub trait DefaultOpen { #[must_use] fn init(&self, n: u32) {
    let _ = n;
}
    fn tail(&self, ok: bool); }

pub struct Svc;

impl Svc { pub fn start(&self, port: u32) {
    let _ = port;
}
    fn secret(&self) {}
    pub fn stop(&self) { let _ = 1; } }

impl std::fmt::Display for Svc { fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
    write!(f, "svc")
}
}
`)
	assertAPISurfaceCases(t, rs, base,
		[]apiSurfaceCase{
			{"trait-opening-line-param", "fn configure(&self, x: u32);", "fn configure(&self, x: u32, y: u32);"},
			{"trait-opening-line-remove", "pub trait API { fn configure(&self, x: u32);", "pub trait API {"},
			{"trait-following-line-member", "fn next(&self) -> bool;", "fn next(&self) -> u32;"},
			{"trait-opening-attr-default-fn", "#[must_use] fn init(&self, n: u32)", "#[must_use] fn init(&self, n: u64)"},
			{"trait-closing-line-member", "fn tail(&self, ok: bool); }", "fn tail(&self, ok: u8); }"},
			{"impl-opening-line-pub-fn", "pub fn start(&self, port: u32)", "pub fn start(&self, port: u16)"},
			{"impl-closing-line-pub-fn", "pub fn stop(&self) { let _ = 1; } }", "pub fn stop(&self, force: bool) { let _ = 1; } }"},
			{"trait-impl-opening-line-fn", "fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result", "fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> Result<(), std::fmt::Error>"},
		},
		[]apiSurfaceCase{
			{"trait-opening-default-body", "    let _ = n;", "    let _ = n + 1;"},
			{"impl-opening-fn-body", "    let _ = port;", "    let _ = port + 1;"},
			{"impl-priv-fn", "    fn secret(&self) {}", "    fn secret(&self, a: u8) {}"},
			{"impl-closing-fn-body", "{ let _ = 1; } }", "{ let _ = 2; } }"},
			{"trait-impl-opening-body", `    write!(f, "svc")`, `    write!(f, "svc2")`},
		},
	)
}

func TestLanguageAdapterJSDestructuredExports(t *testing.T) {
	js := JSAdapter()
	base := []byte(`const { run } = { run: (x: number): number => x };
const { a: renamed, nested: { deep }, ...rest } = makePair();
const [first, , [second]] = makeTuple();
const { unused } = { unused: (z: number): number => z };
export const { direct } = { direct: (n: number): number => n };
export { run, renamed, deep, rest, first, second };
`)
	assertAPISurfaceCases(t, js, base,
		[]apiSurfaceCase{
			{"obj-destruct-add-param", "(x: number): number => x", "(x: number, y: number): number => x"},
			{"obj-destruct-aliased-source", "makePair()", "makePairV2()"},
			{"array-destruct-source", "makeTuple()", "makeTupleV2()"},
			{"direct-export-destruct-add-param", "(n: number): number => n", "(n: number, m: number): number => n"},
		},
		[]apiSurfaceCase{
			{"unexported-destruct-change", "(z: number): number => z", "(z: string): string => z"},
		},
	)
}

func TestLanguageAdapterRustUnionAPISurface(t *testing.T) {
	rs := RustAdapter()
	base := []byte(`union PrivRef {
    a: u32,
    b: f32,
}

union PrivUnused {
    x: u8,
}

pub union Value {
    pub data: u32,
    pub raw: PrivRef,
}

pub union InlineUnion { pub count: u16, pub tag: u8 }
`)
	assertAPISurfaceCases(t, rs, base,
		[]apiSurfaceCase{
			{"pub-union-field-type", "pub data: u32,", "pub data: u64,"},
			{"pub-union-add-field", "    pub raw: PrivRef,\n}", "    pub raw: PrivRef,\n    pub extra: u8,\n}"},
			{"inline-pub-union-field", "pub count: u16,", "pub count: u32,"},
			{"referenced-priv-union-field", "    a: u32,", "    a: u64,"},
		},
		[]apiSurfaceCase{
			{"unreferenced-priv-union", "    x: u8,", "    x: u16,"},
		},
	)
	f1, ok1 := rs.APISurface(TriggerStructField, []byte("pub union Value { pub data: u32 }\n"))
	f2, ok2 := rs.APISurface(TriggerStructField, []byte("pub union Value { pub data: u64 }\n"))
	if !ok1 || !ok2 || f1 == f2 {
		t.Fatalf("expected TriggerStructField to detect Rust union field type change: f1=%q f2=%q", f1, f2)
	}
}

func TestLanguageAdapterPythonInlineClassFields(t *testing.T) {
	py := PythonAdapter()
	base := []byte(`from dataclasses import dataclass

class Options: port: int; _hidden: int = 1

@dataclass
class InlineConfig: host: str = "localhost"; port: int = 8080; _secret: int = 1

class GenericBox[T: int]: value: T

class Outer:
    class Inner: flag: bool
`)
	assertAPISurfaceCases(t, py, base,
		[]apiSurfaceCase{
			{"single-line-field-type", "class Options: port: int", "class Options: port: str"},
			{"dataclass-inline-first-field", `host: str = "localhost"`, `host: bytes = b"localhost"`},
			{"dataclass-inline-second-field", "port: int = 8080", "port: int = 9090"},
			{"dataclass-inline-underscore-field", "_secret: int = 1", "_secret: str = 'x'"},
			{"generic-single-line-field", "class GenericBox[T: int]: value: T", "class GenericBox[T: int]: value: list[T]"},
			{"nested-single-line-field", "class Inner: flag: bool", "class Inner: flag: int"},
		},
		[]apiSurfaceCase{
			{"inline-private-field-plain-class", "_hidden: int = 1", "_hidden: str = 'x'"},
		},
	)
	f1, ok1 := py.APISurface(TriggerStructField, []byte("class Options: port: int\n"))
	f2, ok2 := py.APISurface(TriggerStructField, []byte("class Options: port: str\n"))
	if !ok1 || !ok2 || f1 == f2 {
		t.Fatalf("expected TriggerStructField to detect inline Python class field change: f1=%q f2=%q", f1, f2)
	}
}

func TestLanguageAdapterJSSameLineDeclarations(t *testing.T) {
	ts := JSAdapter()
	base := []byte(`export function a(): void {} export function b(x: number): void {}
export function m(): void {
  const v = 1;
  return;
} export function n(y: number): void {}
export const X: number = 1; export const Y: string = "a";
export interface Opt { id: number } export function run(o: Opt): void {}
export class A { f(): void {} } export class B { g(z: number): void {} }
export function* g1(): Generator<number> { yield 1; } export function* g2(k: number): Generator<number> { yield k; }
`)
	assertAPISurfaceCases(t, ts, base,
		[]apiSurfaceCase{
			{"same-line-second-func-param", "export function b(x: number): void", "export function b(x: string): void"},
			{"after-multiline-close-brace-func", "export function n(y: number): void", "export function n(y: boolean): void"},
			{"semicolon-second-const", `export const Y: string = "a";`, `export const Y: number = 2;`},
			{"same-line-after-interface", "export function run(o: Opt): void", "export function run(o: Opt, flag: boolean): void"},
			{"same-line-second-class-method", "g(z: number): void", "g(z: string): void"},
			{"same-line-second-generator", "export function* g2(k: number): Generator<number>", "export function* g2(k: string): Generator<string>"},
		},
		[]apiSurfaceCase{
			{"same-line-first-func-body", "export function a(): void {}", "export function a(): void { console.log(1); }"},
			{"multiline-first-func-body", "const v = 1;", "const v = 2;"},
			{"same-line-first-class-method-body", "f(): void {}", "f(): void { return; }"},
		},
	)
}

func TestLanguageAdapterPythonAliasedAPIDecorators(t *testing.T) {
	py := PythonAdapter()
	base := []byte(`from dataclasses import dataclass as dc
import dataclasses as d
from functools import cached_property as cp
import abc as a
from typing import overload as ov
from mylib import trace as tr

my_dc = dc

@dc(kw_only=False)
class Options:
    port: int

@d.dataclass(frozen=False)
class Settings:
    name: str

@my_dc(slots=False)
class Packet:
    size: int

class Service:
    @cp
    def token(self) -> str:
        return "ok"

    @a.abstractmethod
    def run(self) -> None:
        pass

    @dc(frozen=False)
    class Nested:
        flag: bool

@ov
def parse(x: int) -> int: ...

@tr(level=1)
def traced(x: int) -> int:
    return x
`)
	assertAPISurfaceCases(t, py, base,
		[]apiSurfaceCase{
			{"from-import-aliased-dataclass", "@dc(kw_only=False)", "@dc(kw_only=True)"},
			{"module-aliased-dataclass", "@d.dataclass(frozen=False)", "@d.dataclass(frozen=True)"},
			{"local-var-aliased-dataclass", "@my_dc(slots=False)", "@my_dc(slots=True)"},
			{"aliased-cached-property-removed", "    @cp\n", ""},
			{"module-aliased-abstractmethod-removed", "    @a.abstractmethod\n", ""},
			{"nested-class-aliased-dataclass", "@dc(frozen=False)", "@dc(frozen=True)"},
			{"aliased-overload-removed", "@ov\n", ""},
		},
		[]apiSurfaceCase{
			{"non-api-aliased-decorator", "@tr(level=1)", "@tr(level=2)"},
		},
	)
}

func TestLanguageAdapterRustExternBlocks(t *testing.T) {
	rs := RustAdapter()
	base := []byte(`unsafe extern "C" {
    pub fn configure(x: u32);
    pub safe fn query(id: u32) -> i32;
    pub static GLOBAL_FLAG: i32;
    fn internal_hook(v: u8);
}

extern "system" { pub fn win_open(h: usize); }

pub mod ffi {
    extern "C" {
        pub fn mod_init(n: u32);
    }
}

mod hidden {
    extern "C" {
        pub fn reexported_fn(v: u32);
        pub fn unexported_fn(v: u32);
    }
}

pub use hidden::reexported_fn;
`)
	assertAPISurfaceCases(t, rs, base,
		[]apiSurfaceCase{
			{"multiline-extern-fn-param", "pub fn configure(x: u32);", "pub fn configure(x: u64);"},
			{"multiline-extern-fn-removed", "    pub fn configure(x: u32);\n", ""},
			{"extern-abi-change", `unsafe extern "C" {`, `unsafe extern "C-unwind" {`},
			{"extern-safe-fn-return", "pub safe fn query(id: u32) -> i32;", "pub safe fn query(id: u32) -> i64;"},
			{"extern-static-type", "pub static GLOBAL_FLAG: i32;", "pub static GLOBAL_FLAG: u64;"},
			{"single-line-extern-block", "pub fn win_open(h: usize);", "pub fn win_open(h: u64);"},
			{"pub-mod-extern-block", "pub fn mod_init(n: u32);", "pub fn mod_init(n: u64);"},
			{"private-mod-reexported-extern-fn", "pub fn reexported_fn(v: u32);", "pub fn reexported_fn(v: u64);"},
		},
		[]apiSurfaceCase{
			{"private-extern-fn-ignored", "fn internal_hook(v: u8);", "fn internal_hook(v: u16);"},
			{"unreexported-private-mod-extern-fn", "pub fn unexported_fn(v: u32);", "pub fn unexported_fn(v: u64);"},
		},
	)
}

func TestPythonModuleLevelConditionalAPISurface(t *testing.T) {
	py := PythonAdapter()

	winInt := []byte("import sys\nif sys.platform == 'win32':\n    def configure(x: int): pass\n")
	winStr := []byte("import sys\nif sys.platform == 'win32':\n    def configure(x: str): pass\n")
	sInt, ok := py.APISurface(TriggerExportedAPI, winInt)
	sStr, _ := py.APISurface(TriggerExportedAPI, winStr)
	if !ok || sInt == "" || sInt == sStr {
		t.Fatalf("expected module-level conditional def to appear in exported surface: int=%q str=%q", sInt, sStr)
	}

	base := []byte(`import sys

if sys.platform == 'win32':
    def configure(x: int) -> None:
        def local_in_conditional(a: int) -> None:
            pass
        return None
    if sys.version_info >= (3, 12):
        type PlatformID = int
    WIN_MODE: int = 1
elif sys.platform == 'darwin':
    class DarwinClient:
        port: int = 8080
        def open(self, timeout: int) -> None:
            def method_local(v: int) -> None:
                pass
            pass
else:
    def fallback(v: str) -> str:
        return v

try:
    from _fast import decode as decode
except ImportError:
    def decode(data: bytes) -> str:
        return ""

if sys.platform in {"linux": True}:
    def linux_hook(flag: bool) -> None:
        pass

if sys.platform == 'win32': def inline_win(x: int): pass

match sys.platform:
    case "win32":
        def matched_api(n: int) -> None:
            pass

match = 1
case: int = 2

class Config:
    if sys.platform == 'win32':
        pipe_name: str = "default"
        def connect(self, retries: int) -> None:
            def inner_method_fn(z: int) -> None:
                pass
            pass

def outer(v: int) -> None:
    if sys.platform == 'win32':
        def fn_local_cond(p: int) -> None:
            pass
        class FnLocalClass:
            field: int

if __name__ == "__main__":
    def main_only(a: int) -> None:
        pass
    MAIN_VAR = 1
`)
	assertAPISurfaceCases(t, py, base,
		[]apiSurfaceCase{
			{"if-def-param", "def configure(x: int) -> None:", "def configure(x: str) -> None:"},
			{"nested-if-type-alias", "type PlatformID = int", "type PlatformID = str"},
			{"if-public-var", "WIN_MODE: int = 1", "WIN_MODE: str = 'x'"},
			{"elif-class-field", "port: int = 8080", "port: str = '8080'"},
			{"elif-class-method", "def open(self, timeout: int) -> None:", "def open(self, timeout: float) -> None:"},
			{"else-def-param", "def fallback(v: str) -> str:", "def fallback(v: bytes) -> str:"},
			{"try-explicit-reexport", "from _fast import decode as decode", "from _fast_v2 import decode as decode"},
			{"except-def-param", "def decode(data: bytes) -> str:", "def decode(data: bytearray) -> str:"},
			{"dict-in-if-cond", "def linux_hook(flag: bool) -> None:", "def linux_hook(flag: int) -> None:"},
			{"inline-suite-def", "def inline_win(x: int): pass", "def inline_win(x: str): pass"},
			{"match-case-def", "def matched_api(n: int) -> None:", "def matched_api(n: str) -> None:"},
			{"soft-keyword-match-var", "match = 1", "match = 2"},
			{"soft-keyword-case-var", "case: int = 2", "case: str = '2'"},
			{"class-conditional-field", `pipe_name: str = "default"`, `pipe_name: bytes = b"default"`},
			{"class-conditional-method", "def connect(self, retries: int) -> None:", "def connect(self, retries: float) -> None:"},
		},
		[]apiSurfaceCase{
			{"local-fn-in-conditional-def-ignored", "def local_in_conditional(a: int) -> None:", "def local_in_conditional(a: str) -> None:"},
			{"local-fn-in-method-ignored", "def method_local(v: int) -> None:", "def method_local(v: str) -> None:"},
			{"local-fn-in-class-conditional-method-ignored", "def inner_method_fn(z: int) -> None:", "def inner_method_fn(z: str) -> None:"},
			{"fn-local-conditional-def-ignored", "def fn_local_cond(p: int) -> None:", "def fn_local_cond(p: str) -> None:"},
			{"main-guard-def-ignored", "def main_only(a: int) -> None:", "def main_only(a: str) -> None:"},
			{"main-guard-var-ignored", "MAIN_VAR = 1", "MAIN_VAR = 2"},
		},
	)

	f1, _ := py.APISurface(TriggerStructField, base)
	f2, _ := py.APISurface(TriggerStructField, bytes.Replace(base, []byte(`pipe_name: str = "default"`), []byte(`pipe_name: bytes = b"default"`), 1))
	if f1 == f2 {
		t.Fatalf("expected TriggerStructField to detect conditional class field change: %q", f1)
	}
	fLocal, _ := py.APISurface(TriggerStructField, bytes.Replace(base, []byte("field: int"), []byte("field: str"), 1))
	if f1 != fLocal {
		t.Fatalf("expected TriggerStructField to ignore function-local conditional class: %q vs %q", f1, fLocal)
	}
}

func TestTypeScriptSameLineDecoratorsAPISurface(t *testing.T) {
	js := JSAdapter()

	apiNum := []byte("export class API {\n    @logged run(x: number): void {}\n}\n")
	apiStr := []byte("export class API {\n    @logged run(x: string): void {}\n}\n")
	sNum, ok := js.APISurface(TriggerExportedAPI, apiNum)
	sStr, _ := js.APISurface(TriggerExportedAPI, apiStr)
	if !ok || sNum == sStr || !strings.Contains(sNum, "API.run(x: number): void") {
		t.Fatalf("expected same-line decorated method to appear in exported surface: num=%q str=%q", sNum, sStr)
	}

	base := []byte(`
export class API {
    @logged run(x: number): void {
        return;
    }
    @a @pkg.dec<string>("tag", { k: 1 }) public readonly port: number = 8080;
    @logged [Symbol.iterator](): number {
        return 1;
    }
    @logged({
        level: "info",
    }) handle(req: string): void {}
    @(getDec(
        "opt"
    ))(1) dispatch(id: number): void {}
    @logged private secret(v: number): void {}
    @logged #hidden(v: number): void {}
}

export class InlineAPI { @logged execute(n: number): void {}; @dec(1) label: string }

@logged export class DecoratedTop {
    ping(ms: number): void {}
}

export @logged class PostExportDecorated {
    pong(ms: number): void {}
}
`)
	assertAPISurfaceCases(t, js, base,
		[]apiSurfaceCase{
			{"same-line-decorated-method", "@logged run(x: number): void {", "@logged run(x: string): void {"},
			{"stacked-generic-decorated-prop", "public readonly port: number = 8080;", "public readonly port: string = '8080';"},
			{"same-line-decorated-computed-method", "@logged [Symbol.iterator](): number {", "@logged [Symbol.iterator](): string {"},
			{"multiline-decorator-same-line-method", "}) handle(req: string): void {}", "}) handle(req: number): void {}"},
			{"multiline-paren-decorator-chained-call", ")(1) dispatch(id: number): void {}", ")(1) dispatch(id: string): void {}"},
			{"inline-class-decorated-method", "@logged execute(n: number): void {}", "@logged execute(n: string): void {}"},
			{"inline-class-decorated-prop", "@dec(1) label: string", "@dec(1) label: number"},
			{"top-level-same-line-decorated-class", "ping(ms: number): void {}", "ping(ms: string): void {}"},
			{"post-export-same-line-decorated-class", "pong(ms: number): void {}", "pong(ms: string): void {}"},
		},
		[]apiSurfaceCase{
			{"same-line-decorated-private-method-ignored", "@logged private secret(v: number): void {}", "@logged private secret(v: string): void {}"},
			{"same-line-decorated-hash-private-method-ignored", "@logged #hidden(v: number): void {}", "@logged #hidden(v: string): void {}"},
			{"multiline-decorator-arg-ignored", `level: "info",`, `level: "debug",`},
		},
	)
}

func TestRustInnerAttributesAPISurface(t *testing.T) {
	rs := RustAdapter()

	one := []byte("#![cfg(feature = \"one\")]\npub fn configure(x: u32) {}\n")
	two := []byte("#![cfg(feature = \"two\")]\npub fn configure(x: u32) {}\n")
	sOne, ok := rs.APISurface(TriggerExportedAPI, one)
	sTwo, _ := rs.APISurface(TriggerExportedAPI, two)
	if !ok || sOne == sTwo || !strings.Contains(sOne, `#![cfg(feature = "one")]`) {
		t.Fatalf("expected file-level inner cfg attribute to affect exported surface: one=%q two=%q", sOne, sTwo)
	}

	privOne := []byte("#![cfg(feature = \"one\")]\nfn internal_only() {}\n")
	privTwo := []byte("#![cfg(feature = \"two\")]\nfn internal_only() {}\n")
	if p1, _ := rs.APISurface(TriggerExportedAPI, privOne); p1 != "" {
		t.Fatalf("expected file with no public exports to have empty surface, got %q", p1)
	} else if p2, _ := rs.APISurface(TriggerExportedAPI, privTwo); p1 != p2 {
		t.Fatalf("expected private-only file inner cfg edit to remain empty: %q vs %q", p1, p2)
	}

	base := []byte(`#![cfg(feature = "crate_one")]
#![allow(dead_code)]

pub fn configure(x: u32) {}

pub mod sub {
    #![cfg(
        feature = "sub_one"
    )]
    #![warn(missing_docs)]
    pub fn sub_fn(v: u32) {}
}

mod hidden {
    #![cfg(feature = "hidden_one")]
    pub fn reexported(v: u32) {}
    pub fn unexported(v: u32) {}
}
pub use hidden::reexported;

#[cfg(feature = "outer_hidden_one")]
mod hidden_outer {
    pub fn outer_reexported(v: u32) {}
}
pub use hidden_outer::outer_reexported;

pub struct API;

impl API {
    #![cfg(feature = "impl_one")]
    pub fn run(&self) {}
}

#[cfg(feature = "outer_impl_one")]
impl API {
    pub fn extra(&self) {}
}

pub trait Service {
    #![cfg(feature = "trait_one")]
    fn call(&self);
}

extern "C" {
    #![cfg(feature = "extern_one")]
    pub fn c_hook(n: u32);
}

impl API { #![cfg(feature = "inline_impl_one")] pub fn inline_run(&self) {} }
`)
	assertAPISurfaceCases(t, rs, base,
		[]apiSurfaceCase{
			{"file-inner-cfg", `#![cfg(feature = "crate_one")]`, `#![cfg(feature = "crate_two")]`},
			{"pub-mod-multiline-inner-cfg", `feature = "sub_one"`, `feature = "sub_two"`},
			{"private-mod-inner-cfg-reexported", `#![cfg(feature = "hidden_one")]`, `#![cfg(feature = "hidden_two")]`},
			{"private-mod-outer-cfg-reexported", `#[cfg(feature = "outer_hidden_one")]`, `#[cfg(feature = "outer_hidden_two")]`},
			{"impl-inner-cfg", `#![cfg(feature = "impl_one")]`, `#![cfg(feature = "impl_two")]`},
			{"impl-outer-cfg", `#[cfg(feature = "outer_impl_one")]`, `#[cfg(feature = "outer_impl_two")]`},
			{"trait-inner-cfg", `#![cfg(feature = "trait_one")]`, `#![cfg(feature = "trait_two")]`},
			{"extern-inner-cfg", `#![cfg(feature = "extern_one")]`, `#![cfg(feature = "extern_two")]`},
			{"inline-impl-inner-cfg", `#![cfg(feature = "inline_impl_one")]`, `#![cfg(feature = "inline_impl_two")]`},
		},
		[]apiSurfaceCase{
			{"file-inner-allow-ignored", `#![allow(dead_code)]`, `#![allow(unused_variables)]`},
			{"mod-inner-warn-ignored", `#![warn(missing_docs)]`, `#![warn(unused)]`},
		},
	)
}

func TestLiteralWhitespacePreservedInAPISurface(t *testing.T) {
	tsBase := []byte("export type Mode = \"a b\";\n" +
		"export type Single = 'x y';\n" +
		"export type Tmpl = `p q`;\n" +
		"export const RE = /a b/g;\n" +
		"export interface Config {\n" +
		"  kind: \"k v\";\n" +
		"}\n")
	assertAPISurfaceCases(t, JSAdapter(), tsBase,
		[]apiSurfaceCase{
			{"ts-double-quoted-spaces", `"a b"`, `"a  b"`},
			{"ts-single-quoted-spaces", `'x y'`, `'x  y'`},
			{"ts-template-spaces", "`p q`", "`p  q`"},
			{"ts-regex-spaces", `/a b/`, `/a  b/`},
			{"ts-interface-field-literal-spaces", `"k v"`, `"k  v"`},
		},
		[]apiSurfaceCase{
			{"ts-outer-formatting-ignored", `export type Mode = "a b";`, `export   type   Mode   =   "a b";`},
		},
	)

	pyBase := []byte("from typing import Literal\n\n" +
		"BANNER = \"\"\"a\n b\"\"\"\n\n" +
		"def parse(mode: Literal['a b'] = \"x y\") -> None:\n" +
		"    pass\n\n" +
		"class Settings:\n" +
		"    label: Literal['c d'] = \"e f\"\n")
	assertAPISurfaceCases(t, PythonAdapter(), pyBase,
		[]apiSurfaceCase{
			{"py-signature-single-quote-literal", `'a b'`, `'a  b'`},
			{"py-signature-double-quote-default", `"x y"`, `"x  y"`},
			{"py-class-field-literal", `'c d'`, `'c  d'`},
			{"py-multiline-triple-quoted-indent", "a\n b", "a\n  b"},
		},
		[]apiSurfaceCase{
			{"py-outer-formatting-ignored", `def parse(mode: Literal['a b'] = "x y") -> None:`, `def   parse(mode:   Literal['a b']   =   "x y")   ->   None:`},
		},
	)

	rsBase := []byte("pub const TAG: &str = \"a b\";\n" +
		"pub const RAW: &str = r#\"r s\"#;\n" +
		"pub const CH: char = ' ';\n" +
		"pub fn borrow<'a, 'b>(x: &'a str, y: &'b str) {}\n")
	assertAPISurfaceCases(t, RustAdapter(), rsBase,
		[]apiSurfaceCase{
			{"rust-string-literal-spaces", `"a b"`, `"a  b"`},
			{"rust-raw-string-spaces", `r#"r s"#`, `r#"r  s"#`},
			{"rust-char-literal", `' '`, `'x'`},
		},
		[]apiSurfaceCase{
			{"rust-lifetime-outer-formatting-ignored", `pub fn borrow<'a, 'b>(x: &'a str, y: &'b str) {}`, `pub fn borrow<'a,  'b>(x: &'a  str, y: &'b  str) {}`},
		},
	)
}

func TestPythonDataclassUnderscoreConstructorFields(t *testing.T) {
	py := PythonAdapter()

	before := []byte("from dataclasses import dataclass\n\n@dataclass\nclass Options:\n    _port: int\n")
	after := []byte("from dataclasses import dataclass\n\n@dataclass\nclass Options:\n    _port: int\n    _host: str\n")
	sBefore, ok := py.APISurface(TriggerExportedAPI, before)
	sAfter, _ := py.APISurface(TriggerExportedAPI, after)
	if !ok || sBefore == sAfter || !strings.Contains(sAfter, "Options._host:str") {
		t.Fatalf("expected added underscore dataclass field to change exported surface:\nbefore=%q\nafter=%q", sBefore, sAfter)
	}

	base := []byte(`from dataclasses import KW_ONLY, dataclass as dc, field as dc_field
import typing as ty

@dc
class Options:
    _port: int = 80
    _cache: ty.ClassVar[int] = 0
    _str_cache: "ty.ClassVar[str]" = "x"
    _derived: int = dc_field(init=False, default=1)
    _unannotated = 1

class Outer:
    @dc
    class Nested:
        _token: str = "a"

@dc(init=False)
class NoInit:
    _port: int = 80

@dc
class CustomInit:
    _port: int = 80
    def __init__(self) -> None:
        pass

class Plain:
    _secret: int = 1
`)
	assertAPISurfaceCases(t, py, base,
		[]apiSurfaceCase{
			{"dataclass-underscore-field-type", "_port: int = 80\n    _cache", "_port: str = '80'\n    _cache"},
			{"dataclass-add-required-underscore-field", "_port: int = 80\n    _cache", "_port: int = 80\n    _host: str = 'a'\n    _cache"},
			{"dataclass-add-kw-only-sentinel", "_port: int = 80\n    _cache", "_: KW_ONLY\n    _port: int = 80\n    _cache"},
			{"dataclass-toggle-field-init-true", "_derived: int = dc_field(init=False, default=1)", "_derived: int = dc_field(init=True, default=1)"},
			{"nested-dataclass-underscore-field", `_token: str = "a"`, `_token: int = 1`},
		},
		[]apiSurfaceCase{
			{"dataclass-classvar-underscore-ignored", "_cache: ty.ClassVar[int] = 0", "_cache: ty.ClassVar[str] = 'z'"},
			{"dataclass-quoted-classvar-underscore-ignored", `_str_cache: "ty.ClassVar[str]" = "x"`, `_str_cache: "ty.ClassVar[int]" = 2`},
			{"dataclass-field-init-false-ignored", "_derived: int = dc_field(init=False, default=1)", "_derived: str = dc_field(init=False, default='z')"},
			{"dataclass-unannotated-private-ignored", "_unannotated = 1", "_unannotated = 2"},
			{"dataclass-init-false-decorator-ignored", "class NoInit:\n    _port: int = 80", "class NoInit:\n    _port: str = '80'"},
			{"dataclass-custom-init-ignored", "class CustomInit:\n    _port: int = 80", "class CustomInit:\n    _port: str = '80'"},
			{"plain-class-private-ignored", "_secret: int = 1", "_secret: str = 'x'"},
		},
	)
}

func TestTSInferredReturnTypesAndCTSExtension(t *testing.T) {
	js := JSAdapter()
	if ad := adapterForPath(DefaultLanguages(), "src/api.cts"); ad == nil || ad.Name() != "js" {
		t.Fatalf("expected .cts to resolve to js adapter, got %v", ad)
	}
	if !js.IsTestFile("src/api.test.cts") || !js.IsTestFile("src/api.spec.mts") || js.IsTestFile("src/api.cts") {
		t.Fatalf("unexpected IsTestFile results for .cts/.mts files")
	}

	root := t.TempDir()
	write(t, root, "docs/api.md", "# API docs\n")
	write(t, root, "primitives/api/primitive.yml", `primitive: api
summary: CommonJS TypeScript API
code:
  - src/
obligations:
  - kind: co_change
    when: exported_api_changed
    targets:
      - docs/api.md
    why: Update API docs when .cts exports change.
`)
	beforeCTS := []byte("export function configure() { return 1; }\n")
	afterCTS := []byte("export function configure() { return \"bad\"; }\n")
	write(t, root, "src/api.cts", string(afterCTS))
	c, findings, err := Load(root)
	if err != nil || len(findings) != 0 {
		t.Fatalf("Load: err=%v findings=%v", err, findings)
	}
	defer c.Close()
	readMap := func(m map[string][]byte) func(string) ([]byte, error) {
		return func(p string) ([]byte, error) { return m[p], nil }
	}
	if v := c.EvaluateCoChange(
		[]string{"src/api.cts"},
		readMap(map[string][]byte{"src/api.cts": beforeCTS}),
		readMap(map[string][]byte{"src/api.cts": afterCTS}),
	); len(v) != 1 || v[0].When != TriggerExportedAPI {
		t.Fatalf(".cts exported_api_changed expected 1 violation, got %+v", v)
	}

	base := []byte(`import { makeVal } from './v1';
import { bodyOnlyImp } from './body-v1';

const BASE = 1;
const EXPLICIT_HELPER = 10;

function helper() {
  return BASE;
}

function explicitBodyHelper() {
  return EXPLICIT_HELPER;
}

export function configure() {
  return 1;
}

export function fromHelper() {
  return helper();
}

export function fromImp() {
  return makeVal();
}

export function withDefault(cb = (x: number): number => x) {
  return cb(1);
}

export const build = () => {
  return 2;
};

export const make = function() {
  return 3;
};

export const mA = () => { return 4; }, mB = (): number => { return 5; };

export class Service {
  constructor(x: number) {
    this.count = x;
  }
  count: number;
  run() {
    return 6;
  }
  get tag() {
    return "v1";
  }
  set tag(v: string) {
    this.count = v.length;
  }
  step = () => {
    return 7;
  };
  explicitMethod(): number {
    return explicitBodyHelper();
  }
  typedProp: () => number = () => {
    return 8;
  };
}

export class Inline { run() { return 9; } explicit(): number { return 10; } }

export function explicitFn(): number {
  return bodyOnlyImp();
}

export const typedArrow = (): number => {
  return 11;
};

export const lhsTyped: () => number = () => {
  return 12;
};

export const lhsTypedFn: () => number = function() {
  return 13;
};
`)
	assertAPISurfaceCases(t, js, base,
		[]apiSurfaceCase{
			{"inferred-fn-return", "export function configure() {\n  return 1;", "export function configure() {\n  return \"bad\";"},
			{"inferred-fn-transitive-const", "const BASE = 1;", "const BASE = \"bad\";"},
			{"inferred-fn-import-dep", "import { makeVal } from './v1';", "import { makeVal } from './v2';"},
			{"inferred-fn-default-param-arrow", "  return cb(1);", "  return \"bad\";"},
			{"inferred-block-arrow", "export const build = () => {\n  return 2;", "export const build = () => {\n  return \"bad\";"},
			{"inferred-fn-expr", "export const make = function() {\n  return 3;", "export const make = function() {\n  return \"bad\";"},
			{"inferred-multi-var-arrow", "mA = () => { return 4; }", "mA = () => { return \"bad\"; }"},
			{"inferred-class-method", "  run() {\n    return 6;", "  run() {\n    return \"bad\";"},
			{"inferred-class-getter", "  get tag() {\n    return \"v1\";", "  get tag() {\n    return 123;"},
			{"inferred-class-arrow-prop", "  step = () => {\n    return 7;", "  step = () => {\n    return \"bad\";"},
			{"inferred-inline-class-method", "Inline { run() { return 9; }", "Inline { run() { return \"bad\"; }"},
		},
		[]apiSurfaceCase{
			{"explicit-fn-body", "  return bodyOnlyImp();", "  return 99;"},
			{"explicit-fn-body-import", "import { bodyOnlyImp } from './body-v1';", "import { bodyOnlyImp } from './body-v2';"},
			{"explicit-method-body", "    return explicitBodyHelper();", "    return 99;"},
			{"explicit-method-helper-const", "const EXPLICIT_HELPER = 10;", "const EXPLICIT_HELPER = 20;"},
			{"explicit-multi-var-arrow", "mB = (): number => { return 5; };", "mB = (): number => { return 55; };"},
			{"explicit-typed-arrow", "  return 11;", "  return 111;"},
			{"explicit-lhs-typed-arrow", "  return 12;", "  return 122;"},
			{"explicit-lhs-typed-fn-expr", "  return 13;", "  return 133;"},
			{"explicit-class-constructor", "    this.count = x;", "    this.count = x + 1;"},
			{"explicit-class-setter", "    this.count = v.length;", "    this.count = 0;"},
			{"explicit-class-typed-prop", "    return 8;", "    return 88;"},
			{"explicit-inline-class-method", "explicit(): number { return 10; }", "explicit(): number { return 100; }"},
		},
	)
}

func TestDataclassFieldOrderAndMultilineBraceBoundaryFields(t *testing.T) {
	py := PythonAdapter()
	dcA := []byte("from dataclasses import dataclass\n\n@dataclass\nclass Options:\n    host: str\n    port: int\n")
	dcB := []byte("from dataclasses import dataclass\n\n@dataclass\nclass Options:\n    port: int\n    host: str\n")
	sA, ok := py.APISurface(TriggerExportedAPI, dcA)
	sB, _ := py.APISurface(TriggerExportedAPI, dcB)
	if !ok || sA == sB {
		t.Fatalf("swapping @dataclass field order should change exported surface:\nA=%q\nB=%q", sA, sB)
	}

	pyBase := []byte(`from dataclasses import KW_ONLY, dataclass, field
from typing import ClassVar

@dataclass
class Options:
    host: str
    _port: int
    _: KW_ONLY
    timeout: int = 5
    A_CV: ClassVar[int] = 1
    B_CV: ClassVar[int] = 2
    a_noinit: int = field(init=False, default=1)
    b_noinit: int = field(init=False, default=2)

class Outer:
    @dataclass
    class Nested:
        first: str
        second: int

class Plain:
    alpha: str
    beta: int
`)
	assertAPISurfaceCases(t, py, pyBase,
		[]apiSurfaceCase{
			{"swap-dataclass-fields", "    host: str\n    _port: int", "    _port: int\n    host: str"},
			{"move-kw-only-sentinel", "    _port: int\n    _: KW_ONLY", "    _: KW_ONLY\n    _port: int"},
			{"swap-nested-dataclass-fields", "        first: str\n        second: int", "        second: int\n        first: str"},
		},
		[]apiSurfaceCase{
			{"swap-classvar-fields", "    A_CV: ClassVar[int] = 1\n    B_CV: ClassVar[int] = 2", "    B_CV: ClassVar[int] = 2\n    A_CV: ClassVar[int] = 1"},
			{"swap-init-false-fields", "    a_noinit: int = field(init=False, default=1)\n    b_noinit: int = field(init=False, default=2)", "    b_noinit: int = field(init=False, default=2)\n    a_noinit: int = field(init=False, default=1)"},
			{"swap-plain-class-fields", "    alpha: str\n    beta: int", "    beta: int\n    alpha: str"},
		},
	)

	js := JSAdapter()
	tsCases := []struct {
		name, before, after string
	}{
		{
			"ts-opening-line-field",
			"export interface Options { port: number;\n}\n",
			"export interface Options { port: string;\n}\n",
		},
		{
			"ts-closing-line-field",
			"export interface Options {\n  host: string;\n  port: number; }\n",
			"export interface Options {\n  host: string;\n  port: string; }\n",
		},
		{
			"ts-single-line-literal-brace",
			"export interface Tag { pat: \"{a}\"; }\n",
			"export interface Tag { pat: \"{b}\"; }\n",
		},
	}
	for _, tc := range tsCases {
		b, ok := js.APISurface(TriggerStructField, []byte(tc.before))
		a, _ := js.APISurface(TriggerStructField, []byte(tc.after))
		if !ok || b == "" || b == a {
			t.Fatalf("%s: expected TriggerStructField change, before=%q after=%q", tc.name, b, a)
		}
	}

	rs := RustAdapter()
	rsCases := []struct {
		name, before, after string
	}{
		{
			"rust-opening-line-field",
			"pub struct Options { pub port: u16,\n}\n",
			"pub struct Options { pub port: u32,\n}\n",
		},
		{
			"rust-closing-line-field",
			"pub struct Options {\n    pub host: String,\n    pub port: u16 }\n",
			"pub struct Options {\n    pub host: String,\n    pub port: u32 }\n",
		},
	}
	for _, tc := range rsCases {
		b, ok := rs.APISurface(TriggerStructField, []byte(tc.before))
		a, _ := rs.APISurface(TriggerStructField, []byte(tc.after))
		if !ok || b == "" || b == a {
			t.Fatalf("%s: expected TriggerStructField change, before=%q after=%q", tc.name, b, a)
		}
	}
}

func TestRustSameLineDeclarationsAPISurface(t *testing.T) {
	rs := RustAdapter()
	before := []byte("pub fn a() {} pub fn b(x: u32) {}\n")
	after := []byte("pub fn a() {} pub fn b(x: u64) {}\n")
	sBefore, ok := rs.APISurface(TriggerExportedAPI, before)
	sAfter, _ := rs.APISurface(TriggerExportedAPI, after)
	if !ok || sBefore == sAfter || !strings.Contains(sBefore, "pub fn b(x: u32)") {
		t.Fatalf("expected same-line Rust pub fn b to be collected:\nbefore=%q\nafter=%q", sBefore, sAfter)
	}

	base := []byte(`pub fn a() {} pub fn b(x: u32) {}
pub fn m() {
    let local = 1;
} pub fn n(y: u32) {}
pub struct Unit; pub fn after_unit(z: u32) {}
#[cfg(feature = "a")] pub fn fa() {} #[cfg(feature = "b")] pub fn fb(k: u32) {}
pub mod sub { pub fn sa() {} pub fn sb(p: u32) {} }
pub struct API;
impl API {
    pub fn ia(&self) {} pub fn ib(&self, q: u32) {}
}
`)
	assertAPISurfaceCases(t, rs, base,
		[]apiSurfaceCase{
			{"same-line-second-fn", "pub fn b(x: u32) {}", "pub fn b(x: u64) {}"},
			{"after-multiline-fn-close-brace", "pub fn n(y: u32) {}", "pub fn n(y: u64) {}"},
			{"after-unit-struct-semi", "pub fn after_unit(z: u32) {}", "pub fn after_unit(z: u64) {}"},
			{"same-line-second-attributed-fn", "pub fn fb(k: u32) {}", "pub fn fb(k: u64) {}"},
			{"same-line-second-attr-cfg", `#[cfg(feature = "b")]`, `#[cfg(feature = "c")]`},
			{"same-line-pub-mod-second-fn", "pub fn sb(p: u32) {}", "pub fn sb(p: u64) {}"},
			{"same-line-impl-second-method", "pub fn ib(&self, q: u32) {}", "pub fn ib(&self, q: u64) {}"},
		},
		[]apiSurfaceCase{
			{"first-fn-body-edit", "pub fn a() {}", "pub fn a() { let _ = 1; }"},
			{"multiline-fn-body-edit", "    let local = 1;", "    let local = 2;"},
			{"impl-first-method-body-edit", "pub fn ia(&self) {}", "pub fn ia(&self) { let _ = 1; }"},
		},
	)

	sfBefore := []byte("pub struct S1 { pub a: u32 } pub struct S2 { pub b: u32 }\n")
	sfAfter := []byte("pub struct S1 { pub a: u32 } pub struct S2 { pub b: u64 }\n")
	if b, _ := rs.APISurface(TriggerStructField, sfBefore); b == "" {
		t.Fatalf("expected non-empty Rust TriggerStructField for same-line structs")
	} else if a, _ := rs.APISurface(TriggerStructField, sfAfter); b == a {
		t.Fatalf("expected same-line second Rust struct field edit to change TriggerStructField: %q", b)
	}

	ordBefore := []byte("pub struct Ordered {\n    pub host: String,\n    pub port: String,\n}\n")
	ordAfter := []byte("pub struct Ordered {\n    pub port: String,\n    pub host: String,\n}\n")
	if b, _ := rs.APISurface(TriggerStructField, ordBefore); b == "" {
		t.Fatalf("expected non-empty Rust TriggerStructField")
	} else if a, _ := rs.APISurface(TriggerStructField, ordAfter); b == a {
		t.Fatalf("expected Rust struct field reorder to change TriggerStructField: %q", b)
	}
}

func TestTSEnumValueDependencies(t *testing.T) {
	js := JSAdapter()
	before := []byte("const base = 1;\nexport enum Mode { A = base }\n")
	after := []byte("const base = 2;\nexport enum Mode { A = base }\n")
	sBefore, ok := js.APISurface(TriggerExportedAPI, before)
	sAfter, _ := js.APISurface(TriggerExportedAPI, after)
	if !ok || sBefore == sAfter || !strings.Contains(sBefore, "const base = 1;") {
		t.Fatalf("expected enum initializer const dependency to be included:\nbefore=%q\nafter=%q", sBefore, sAfter)
	}

	base := []byte(`import { EXT } from './v1';

const A = 999;
const UNUSED = 5;
const ROOT = 1;
const STEP = ROOT + 1;
const NS_BASE = 10;
const FLAG_BASE = 20;

function compute() {
  return STEP;
}

enum Local {
  X = compute(),
}

export enum Mode {
  A = Local.X,
  B = EXT,
}

export const enum Flags {
  F = FLAG_BASE,
}

export namespace NS {
  export enum Inner {
    V = NS_BASE,
  }
}
`)
	assertAPISurfaceCases(t, js, base,
		[]apiSurfaceCase{
			{"enum-transitive-root-const", "const ROOT = 1;", "const ROOT = 2;"},
			{"enum-import-dependency", "import { EXT } from './v1';", "import { EXT } from './v2';"},
			{"const-enum-local-const", "const FLAG_BASE = 20;", "const FLAG_BASE = 21;"},
			{"namespace-enum-local-const", "const NS_BASE = 10;", "const NS_BASE = 11;"},
		},
		[]apiSurfaceCase{
			{"unrelated-const-matching-member-name", "const A = 999;", "const A = 1000;"},
			{"unused-local-const", "const UNUSED = 5;", "const UNUSED = 6;"},
		},
	)
}

func TestJSMultilineClassSameLineMembers(t *testing.T) {
	js := JSAdapter()
	before := []byte("export class A {\n  run(x: number): void {} other(x: number): void {}\n}\n")
	after := []byte("export class A {\n  run(x: number): void {} other(x: string): void {}\n}\n")
	sBefore, ok := js.APISurface(TriggerExportedAPI, before)
	sAfter, _ := js.APISurface(TriggerExportedAPI, after)
	if !ok || sBefore == sAfter || !strings.Contains(sBefore, "A.other(x: number): void") {
		t.Fatalf("expected second same-line class method to be included:\nbefore=%q\nafter=%q", sBefore, sAfter)
	}

	base := []byte(`export class Service {
  run(x: number): void { doRun(); } other(x: number): void { doOther(); }
  host: string; port: number;
  multi(a: number): void {
    doMulti(a);
  } afterMulti(b: number): void {}
  cfg: {
    retries: number;
  }; afterCfg(c: number): void {}
  private secret(): void { doSecret(); } pub1(d: number): void {}
  #hidden() { doHidden(); } pub2(e: number): void {}
  #hiddenMulti() {
    doHiddenMulti();
  } pub3(f: number): void {}
  static {
    doStatic();
  } pub4(g: number): void {}
  @dec d1(h: number): void {} @dec2 d2(i: number): void {}
  @dec(
    1
  ) d3(j: number): void {} d4(k: number): void {}
  label: string
  endHost: string; endPort: number }
`)
	assertAPISurfaceCases(t, js, base,
		[]apiSurfaceCase{
			{"same-line-second-method", "other(x: number): void", "other(x: string): void"},
			{"same-line-second-prop", "port: number;", "port: string;"},
			{"after-multiline-method-close", "afterMulti(b: number): void", "afterMulti(b: string): void"},
			{"after-multiline-prop-semi", "afterCfg(c: number): void", "afterCfg(c: string): void"},
			{"after-private-method", "pub1(d: number): void", "pub1(d: string): void"},
			{"after-hash-private-method", "pub2(e: number): void", "pub2(e: string): void"},
			{"after-multiline-hash-private", "pub3(f: number): void", "pub3(f: string): void"},
			{"after-multiline-static-block", "pub4(g: number): void", "pub4(g: string): void"},
			{"same-line-second-decorated", "d2(i: number): void", "d2(i: string): void"},
			{"after-multiline-decorator-second", "d4(k: number): void", "d4(k: string): void"},
			{"semicolon-free-prop", "label: string", "label: number"},
			{"closing-line-second-prop", "endPort: number", "endPort: string"},
		},
		[]apiSurfaceCase{
			{"inline-first-method-body", "doRun();", "doRun2();"},
			{"inline-second-method-body", "doOther();", "doOther2();"},
			{"multiline-method-body", "doMulti(a);", "doMulti2(a);"},
			{"private-method-body", "doSecret();", "doSecret2();"},
			{"hash-private-body", "doHidden();", "doHidden2();"},
			{"multiline-hash-private-body", "doHiddenMulti();", "doHiddenMulti2();"},
			{"multiline-static-body", "doStatic();", "doStatic2();"},
		},
	)
}

func TestPythonEnumMemberOrder(t *testing.T) {
	py := PythonAdapter()
	before := []byte("from enum import Enum, auto\n\nclass Mode(Enum):\n    FIRST = auto()\n    SECOND = auto()\n")
	after := []byte("from enum import Enum, auto\n\nclass Mode(Enum):\n    SECOND = auto()\n    FIRST = auto()\n")
	sBefore, ok := py.APISurface(TriggerExportedAPI, before)
	sAfter, _ := py.APISurface(TriggerExportedAPI, after)
	if !ok || sBefore == sAfter {
		t.Fatalf("expected swapping Python Enum auto() members to change exported API surface:\nbefore=%q\nafter=%q", sBefore, sAfter)
	}

	base := []byte(`from enum import Enum as E, IntEnum, auto as next_val
from typing import NamedTuple
from custom import CustomEnum

class Aliased(E):
    ONE = next_val()
    TWO = next_val()

class Custom(CustomEnum):
    LEFT = next_val()
    RIGHT = next_val()

class Inline(IntEnum): A = next_val(); B = next_val()

class WithUnderscore(E):
    _INTERNAL = next_val()
    PUBLIC = next_val()

class Point(NamedTuple):
    x: int
    y: str

class Container:
    class Nested(E):
        ALPHA = next_val()
        BETA = next_val()

class Plain:
    port: int = 8080
    host: str = "localhost"
    _secret: str = "x"
    def one(self) -> int:
        return 1
    def two(self) -> int:
        return 2
`)
	assertAPISurfaceCases(t, py, base,
		[]apiSurfaceCase{
			{"aliased-enum-swap", "    ONE = next_val()\n    TWO = next_val()", "    TWO = next_val()\n    ONE = next_val()"},
			{"custom-enum-swap", "    LEFT = next_val()\n    RIGHT = next_val()", "    RIGHT = next_val()\n    LEFT = next_val()"},
			{"inline-enum-swap", "A = next_val(); B = next_val()", "B = next_val(); A = next_val()"},
			{"underscore-enum-swap", "    _INTERNAL = next_val()\n    PUBLIC = next_val()", "    PUBLIC = next_val()\n    _INTERNAL = next_val()"},
			{"namedtuple-field-swap", "    x: int\n    y: str", "    y: str\n    x: int"},
			{"nested-enum-swap", "        ALPHA = next_val()\n        BETA = next_val()", "        BETA = next_val()\n        ALPHA = next_val()"},
		},
		[]apiSurfaceCase{
			{"unrelated-class-reorder", "class Aliased(E):\n    ONE = next_val()\n    TWO = next_val()\n\nclass Custom(CustomEnum):\n    LEFT = next_val()\n    RIGHT = next_val()", "class Custom(CustomEnum):\n    LEFT = next_val()\n    RIGHT = next_val()\n\nclass Aliased(E):\n    ONE = next_val()\n    TWO = next_val()"},
			{"plain-class-field-swap", "    port: int = 8080\n    host: str = \"localhost\"", "    host: str = \"localhost\"\n    port: int = 8080"},
			{"method-reorder-only", "    def one(self) -> int:\n        return 1\n    def two(self) -> int:\n        return 2", "    def two(self) -> int:\n        return 2\n    def one(self) -> int:\n        return 1"},
			{"non-enum-private-attr", `_secret: str = "x"`, `_secret: str = "y"`},
		},
	)
}

func TestPythonUnpackingAssignments(t *testing.T) {
	py := PythonAdapter()
	before := []byte("HOST, PORT = ('localhost', 80)\n")
	after := []byte("HOST, PORT = ('localhost', '80')\n")
	sBefore, ok := py.APISurface(TriggerExportedAPI, before)
	sAfter, _ := py.APISurface(TriggerExportedAPI, after)
	if !ok || sBefore == "" || sBefore == sAfter {
		t.Fatalf("expected Python tuple unpacking change to alter exported API surface:\nbefore=%q\nafter=%q", sBefore, sAfter)
	}

	base := []byte(`from cfg import DEF_PORT
from unused import NOOP

_ROOT = 10
_P1, _P2 = (_ROOT, 20)
_U1, _U2 = (1, 2)

HOST, PORT = ('localhost', DEF_PORT)
(PAR_A, PAR_B) = (1, 2)
[LIST_A, *LIST_REST] = [1, 2, 3]
(
    MULTI_A,
    (MULTI_B, MULTI_C),
) = (1, (2, 3))
_ignored, MIXED_PUB = ('skip', 42)
_CHAIN_PRIV = CHAIN_PUB = 99
EXPORTED = _P2

class Settings:
    ADDR, TLS = ('0.0.0.0', True)

configure(host="a", port=1)
obj.x, obj.y = (1, 2)
`)
	assertAPISurfaceCases(t, py, base,
		[]apiSurfaceCase{
			{"tuple-unpack-value", "HOST, PORT = ('localhost', DEF_PORT)", "HOST, PORT = ('127.0.0.1', DEF_PORT)"},
			{"tuple-unpack-import-dep", "from cfg import DEF_PORT", "from cfg_v2 import DEF_PORT"},
			{"paren-unpack", "(PAR_A, PAR_B) = (1, 2)", "(PAR_A, PAR_B) = (1, '2')"},
			{"list-starred-unpack", "[LIST_A, *LIST_REST] = [1, 2, 3]", "[LIST_A, *LIST_REST] = [1, 2, '3']"},
			{"multiline-nested-unpack", ") = (1, (2, 3))", ") = (1, (2, '3'))"},
			{"mixed-priv-pub-unpack", "_ignored, MIXED_PUB = ('skip', 42)", "_ignored, MIXED_PUB = ('skip', '42')"},
			{"chained-priv-to-pub", "_CHAIN_PRIV = CHAIN_PUB = 99", "_CHAIN_PRIV = CHAIN_PUB = '99'"},
			{"referenced-priv-unpack", "_P1, _P2 = (_ROOT, 20)", "_P1, _P2 = (_ROOT, '20')"},
			{"referenced-priv-unpack-transitive", "_ROOT = 10", "_ROOT = 11"},
			{"class-level-unpack", "ADDR, TLS = ('0.0.0.0', True)", "ADDR, TLS = ('0.0.0.0', False)"},
		},
		[]apiSurfaceCase{
			{"unreferenced-priv-unpack", "_U1, _U2 = (1, 2)", "_U1, _U2 = (1, 3)"},
			{"call-with-kwargs", `configure(host="a", port=1)`, `configure(host="b", port=2)`},
			{"attr-target-unpack", "obj.x, obj.y = (1, 2)", "obj.x, obj.y = (3, 4)"},
			{"unused-import", "from unused import NOOP", "from unused_v2 import NOOP"},
		},
	)
}

func TestAPISurfaceReadsWholeJSDeclarations(t *testing.T) {
	base := []byte(`export interface Reply<Body = any, Headers = {}> {
  status: number;
  body: Body;
}

export type Handler =
  (request: Request) => Reply;

export type Choice<
  A,
> = {
  first: A;
};

export const curry =
  (a: number) => (b: number) => a + b;

export class Font {
  static for(data: Uint8Array): Font {
    const mark = 1;
    return new Font();
  }
  catch(reason: string): void {}
  has?(key: string): boolean;
  static defaults: { size: number } = { size: 1 };
  static { register(Font); }
}

export function pick(a: string): (string | number)[] {
  const seen = 1;
  return [a];
}
`)
	js := JSAdapter()
	assertAPISurfaceCases(t, js, base,
		[]apiSurfaceCase{
			{"member of an interface with a braced default", "status: number;", "status: string;"},
			{"alias on the next line", "(request: Request) => Reply;", "(request: Request, id: number) => Reply;"},
			{"alias with a header over several lines", "first: A;", "first: A[];"},
			{"arrow on the line after =", "(a: number) => (b", "(a: string) => (b"},
			{"static method named for", "for(data: Uint8Array)", "for(data: string)"},
			{"method named catch", "catch(reason: string)", "catch(reason: Error)"},
			{"optional method", "has?(key: string)", "has?(key: number)"},
			{"static property with a braced type", "static defaults: { size: number }", "static defaults: { size: string }"},
		},
		[]apiSurfaceCase{
			{"body of a static method named for", "const mark = 1;", "const mark = 2;"},
			{"static block", "register(Font);", "register(Font, 1);"},
			{"body after a union array result", "const seen = 1;", "const seen = 2;"},
		},
	)
	before, _ := js.APISurface(TriggerStructField, base)
	after, _ := js.APISurface(TriggerStructField, bytes.Replace(base, []byte("status: number;"), []byte("state: number;"), 1))
	if before == after {
		t.Fatalf("renaming a field of an interface with a braced default left the fields unchanged:\n%s", before)
	}
}

func TestAPISurfaceReadsPastUnindentedPythonText(t *testing.T) {
	base := []byte(`class Report:
    def head(self):
        query = """
SELECT 1
"""
        return query

    def tail(self, limit):
        rows = call(
1,
        )
        return rows

    def last(self, name):
        return name


def after(x):
    return x
`)
	py := PythonAdapter()
	assertAPISurfaceCases(t, py, base,
		[]apiSurfaceCase{
			{"method after a triple-quoted text", "def tail(self, limit)", "def tail(self, limit, offset)"},
			{"method after an open bracket", "def last(self, name)", "def last(self, name, sep)"},
			{"function after the class", "def after(x)", "def after(x, y)"},
		},
		[]apiSurfaceCase{
			{"text inside a method", "SELECT 1", "SELECT 2"},
			{"argument inside a method", "\n1,\n", "\n2,\n"},
		},
	)
	var names []string
	for _, span := range py.FuncSpans("a.py", base) {
		names = append(names, span.Name)
	}
	if want := []string{"Report", "Report.head", "Report.tail", "Report.last", "after"}; !slices.Equal(names, want) {
		t.Fatalf("spans = %v, want %v", names, want)
	}
}

func TestAPISurfaceReadsRustGenericsOverSeveralLines(t *testing.T) {
	base := []byte(`pub fn mount<
    Source: Arg,
    Target: Arg,
>(
    source: Source,
    target: Target,
) -> Result<()> {
    let flags = 1;
    call(source, target)
}
`)
	assertAPISurfaceCases(t, RustAdapter(), base,
		[]apiSurfaceCase{
			{"parameter", "target: Target,\n)", "target: Option<Target>,\n)"},
			{"result", "Result<()>", "Result<u8>"},
		},
		[]apiSurfaceCase{{"body", "let flags = 1;", "let flags = 2;"}},
	)
}

func TestPythonAvailabilityConditions(t *testing.T) {
	py := PythonAdapter()
	win := []byte("import sys\nif sys.platform == 'win32':\n    def configure(x: int): pass\n")
	linux := []byte("import sys\nif sys.platform == 'linux':\n    def configure(x: int): pass\n")
	sWin, ok := py.APISurface(TriggerExportedAPI, win)
	sLinux, _ := py.APISurface(TriggerExportedAPI, linux)
	if !ok || sWin == sLinux {
		t.Fatalf("expected changing platform availability condition to alter exported API surface:\nwin=%q\nlinux=%q", sWin, sLinux)
	}

	base := []byte(`import sys

_TARGET = 'win32'

if sys.platform == _TARGET:
    if sys.version_info >= (3, 12):
        def nested_api(x: int) -> None:
            pass

if sys.platform == 'darwin':
    pass
else:
    def non_darwin(v: str) -> str:
        return v

try:
    from _fast import accel as accel
except ImportError:
    def accel(n: int) -> int:
        return n

match sys.platform:
    case "bsd":
        def bsd_only() -> None:
            pass

if sys.platform == 'aix': def aix_inline(x: int): pass

class Config:
    if sys.platform == 'solaris':
        pipe: str = "p"
        def connect(self) -> None:
            pass

if sys.platform == 'haiku':
    _private_only = 1
`)
	assertAPISurfaceCases(t, py, base,
		[]apiSurfaceCase{
			{"outer-cond-const-dep", "_TARGET = 'win32'", "_TARGET = 'linux'"},
			{"nested-inner-cond", "if sys.version_info >= (3, 12):", "if sys.version_info >= (3, 13):"},
			{"else-affected-by-if-cond", "if sys.platform == 'darwin':", "if sys.platform == 'freebsd':"},
			{"except-type-cond", "except ImportError:", "except OSError:"},
			{"match-case-cond", `case "bsd":`, `case "openbsd":`},
			{"inline-suite-cond", "if sys.platform == 'aix':", "if sys.platform == 'hpux':"},
			{"class-suite-cond", "if sys.platform == 'solaris':", "if sys.platform == 'illumos':"},
		},
		[]apiSurfaceCase{
			{"private-only-cond-ignored", "if sys.platform == 'haiku':", "if sys.platform == 'plan9':"},
		},
	)
}

func TestTSComputedPropertyKeysInTypeDecls(t *testing.T) {
	js := JSAdapter()
	before := []byte("const key = \"foo\";\nexport interface Options { [key]: string; }\n")
	after := []byte("const key = \"bar\";\nexport interface Options { [key]: string; }\n")
	sBefore, ok := js.APISurface(TriggerExportedAPI, before)
	sAfter, _ := js.APISurface(TriggerExportedAPI, after)
	if !ok || sBefore == sAfter || !strings.Contains(sBefore, `const key = "foo";`) {
		t.Fatalf("expected computed key constant in exported interface to be traced:\nbefore=%q\nafter=%q", sBefore, sAfter)
	}

	base := []byte(`const aliasKey = "a";
const rootPart = "r";
const methodKey = rootPart + "_m";
const KEYS = { ITEM: "item" } as const;
const noSemiKey = "ns";
const paramKey = "p";
const nsKey = "nk";
const nsClsKey = "nc";
const idxName = "ignored_idx";
const K = "ignored_mapped";
const plain = "ignored_plain";
const unused = "ignored_unused";

export type AliasOpts = {
  readonly [aliasKey]?: number;
};

export interface Methods {
  [methodKey](): void;
  [KEYS.ITEM]: boolean;
}

export interface NoSemi {
  plain: string
  [noSemiKey]: number
}

export function apply(opts: { [paramKey]: string }): void {
  return;
}

export namespace NS {
  export interface Opts {
    [nsKey]: string;
  }
  export class C {
    [nsClsKey]: number;
  }
}

export interface IndexSig {
  [idxName: string]: number;
}

export type Mapped<T> = {
  [K in keyof T]: T[K];
};
`)
	assertAPISurfaceCases(t, js, base,
		[]apiSurfaceCase{
			{"type-alias-computed-key", `const aliasKey = "a";`, `const aliasKey = "b";`},
			{"interface-method-transitive-key", `const rootPart = "r";`, `const rootPart = "r2";`},
			{"interface-dotted-key", `const KEYS = { ITEM: "item" } as const;`, `const KEYS = { ITEM: "other" } as const;`},
			{"multiline-nosemi-computed-key", `const noSemiKey = "ns";`, `const noSemiKey = "ns2";`},
			{"fn-param-inline-object-computed-key", `const paramKey = "p";`, `const paramKey = "p2";`},
			{"namespace-interface-computed-key", `const nsKey = "nk";`, `const nsKey = "nk2";`},
			{"namespace-class-computed-key", `const nsClsKey = "nc";`, `const nsClsKey = "nc2";`},
		},
		[]apiSurfaceCase{
			{"index-signature-param-ignored", `const idxName = "ignored_idx";`, `const idxName = "changed_idx";`},
			{"mapped-type-var-ignored", `const K = "ignored_mapped";`, `const K = "changed_mapped";`},
			{"plain-prop-name-collision-ignored", `const plain = "ignored_plain";`, `const plain = "changed_plain";`},
			{"unused-const-ignored", `const unused = "ignored_unused";`, `const unused = "changed_unused";`},
		},
	)
}

func TestPythonMultilineStructFieldAnnotations(t *testing.T) {
	py := PythonAdapter()
	before := []byte("class Options:\n    value: tuple[\n        int,\n        str,\n    ]\n")
	after := []byte("class Options:\n    value: tuple[\n        float,\n        str,\n    ]\n")
	sBefore, ok := py.APISurface(TriggerStructField, before)
	sAfter, _ := py.APISurface(TriggerStructField, after)
	if !ok || sBefore == sAfter || !strings.Contains(sBefore, "int") {
		t.Fatalf("expected multiline Python field annotation change to alter TriggerStructField:\nbefore=%q\nafter=%q", sBefore, sAfter)
	}

	withDefaults := []byte(`from typing import Literal

class Options:
    value: tuple[
        int,
        str,
    ] = (
        1,
        "a",
    )
    mode: Literal[
        "a=b",
        "c=d",
    ] = "a=b"
`)
	baseSurf, _ := py.APISurface(TriggerStructField, withDefaults)
	changedAnn := bytes.Replace(withDefaults, []byte("int,"), []byte("float,"), 1)
	if got, _ := py.APISurface(TriggerStructField, changedAnn); got == baseSurf {
		t.Fatalf("expected multiline annotation edit with default to alter TriggerStructField:\nbase=%q\ngot=%q", baseSurf, got)
	}
	changedLit := bytes.Replace(withDefaults, []byte(`"c=d"`), []byte(`"e=f"`), 1)
	if got, _ := py.APISurface(TriggerStructField, changedLit); got == baseSurf {
		t.Fatalf("expected quoted = literal annotation edit to alter TriggerStructField:\nbase=%q\ngot=%q", baseSurf, got)
	}
	changedDefault := bytes.Replace(withDefaults, []byte("        1,"), []byte("        2,"), 1)
	if got, _ := py.APISurface(TriggerStructField, changedDefault); got != baseSurf {
		t.Fatalf("expected multiline default-only edit to keep TriggerStructField stable:\nbase=%q\ngot=%q", baseSurf, got)
	}
	changedLitDefault := bytes.Replace(withDefaults, []byte(`] = "a=b"`), []byte(`] = "c=d"`), 1)
	if got, _ := py.APISurface(TriggerStructField, changedLitDefault); got != baseSurf {
		t.Fatalf("expected literal default-only edit to keep TriggerStructField stable:\nbase=%q\ngot=%q", baseSurf, got)
	}
}

func TestPythonSemicolonSeparatedSimpleStatements(t *testing.T) {
	py := PythonAdapter()
	before := []byte("_cache = None; PORT = 80\n")
	after := []byte("_cache = None; PORT = '80'\n")
	sBefore, ok := py.APISurface(TriggerExportedAPI, before)
	sAfter, _ := py.APISurface(TriggerExportedAPI, after)
	if !ok || sBefore == "" || sBefore == sAfter {
		t.Fatalf("expected public binding after semicolon to appear in exported surface:\nbefore=%q\nafter=%q", sBefore, sAfter)
	}

	base := []byte(`from typing import TYPE_CHECKING

if TYPE_CHECKING:
    _T1 = int; _T2 = str

from cfg import DEF; FROM_IMP = DEF
_cache = None; PORT = 80
_ref = 1; DERIVED = _ref
setup(); AFTER_CALL = 1
_multi = (
    1,
    2,
); AFTER_MULTI = 3
SEP = "a; b"

def parse(raw: _T2) -> None:
    pass

class Config:
    _secret: int = 1; port: int = 8080
    host: str = "a"; timeout: int = 5
`)
	assertAPISurfaceCases(t, py, base,
		[]apiSurfaceCase{
			{"pub-after-private", "PORT = 80", "PORT = '80'"},
			{"referenced-priv-before-semi", "_ref = 1", "_ref = 2"},
			{"import-before-semi", "from cfg import DEF", "from cfg_v2 import DEF"},
			{"pub-after-call", "AFTER_CALL = 1", "AFTER_CALL = 2"},
			{"pub-after-multiline-priv", "AFTER_MULTI = 3", "AFTER_MULTI = 4"},
			{"semi-in-string", `SEP = "a; b"`, `SEP = "a; c"`},
			{"type-checking-second-binding", "_T2 = str", "_T2 = bytes"},
			{"class-pub-after-priv", "port: int = 8080", "port: str = '8080'"},
			{"class-second-pub-field", "timeout: int = 5", "timeout: float = 5.0"},
		},
		[]apiSurfaceCase{
			{"unreferenced-priv-before-semi", "_cache = None", "_cache = {}"},
			{"call-before-semi", "setup()", "setup(1)"},
			{"multiline-priv-before-semi", "    1,\n    2,", "    9,\n    2,"},
			{"class-priv-before-semi", "_secret: int = 1", "_secret: int = 2"},
		},
	)
	fBefore, _ := py.APISurface(TriggerStructField, base)
	fAfter, _ := py.APISurface(TriggerStructField, bytes.Replace(base, []byte("timeout: int = 5"), []byte("timeout: float = 5"), 1))
	if fBefore == fAfter || !strings.Contains(fBefore, "Config.timeout:int") {
		t.Fatalf("expected second semicolon-separated class field in TriggerStructField:\nbefore=%q\nafter=%q", fBefore, fAfter)
	}
}

func TestTSGlobalAndModuleAugmentations(t *testing.T) {
	js := JSAdapter()
	before := []byte("export {}; declare global { interface Window { service: number; } }\n")
	after := []byte("export {}; declare global { interface Window { service: string; } }\n")
	sBefore, ok := js.APISurface(TriggerExportedAPI, before)
	sAfter, _ := js.APISurface(TriggerExportedAPI, after)
	if !ok || sBefore == "" || sBefore == sAfter {
		t.Fatalf("expected declare global augmentation in exported surface:\nbefore=%q\nafter=%q", sBefore, sAfter)
	}

	base := []byte(`import { ExtToken } from "./tokens";
export {};

interface LocalCfg {
  retries: number;
}
interface UnusedLocal {
  ignored: number;
}
const globalKey = "svc";
const modKey = "uid";
const unusedVal = 1;

declare global {
  interface Window {
    cfg: LocalCfg;
    token: ExtToken;
    [globalKey]: number;
  }
  function boot(port: number): void;
  var VERSION: string;
  namespace App {
    interface Env {
      host: string;
    }
  }
}

declare module "express" {
  interface Request {
    userId: string;
    [modKey]: number;
  }
}

declare module "raw-text";
`)
	assertAPISurfaceCases(t, js, base,
		[]apiSurfaceCase{
			{"global-local-type-dep", "retries: number;", "retries: string;"},
			{"global-import-dep", `from "./tokens"`, `from "./tokens-v2"`},
			{"global-computed-key-dep", `const globalKey = "svc";`, `const globalKey = "svc2";`},
			{"global-ambient-fn", "function boot(port: number): void;", "function boot(port: string): void;"},
			{"global-ambient-var", "var VERSION: string;", "var VERSION: number;"},
			{"global-nested-namespace", "host: string;", "host: number;"},
			{"module-augment-field", "userId: string;", "userId: number;"},
			{"module-augment-computed-key", `const modKey = "uid";`, `const modKey = "uid2";`},
			{"module-augment-specifier", `declare module "express"`, `declare module "fastify"`},
			{"module-shorthand-specifier", `declare module "raw-text";`, `declare module "plain-text";`},
		},
		[]apiSurfaceCase{
			{"unreferenced-local-type", "ignored: number;", "ignored: string;"},
			{"unreferenced-local-const", "const unusedVal = 1;", "const unusedVal = 2;"},
		},
	)
}

func TestRustConstFnDependencies(t *testing.T) {
	rs := RustAdapter()
	before := []byte("const fn size() -> usize { 1 }\npub type Data = [u8; size()];\n")
	after := []byte("const fn size() -> usize { 2 }\npub type Data = [u8; size()];\n")
	sBefore, ok := rs.APISurface(TriggerExportedAPI, before)
	sAfter, _ := rs.APISurface(TriggerExportedAPI, after)
	if !ok || sBefore == "" || sBefore == sAfter {
		t.Fatalf("expected private const fn body in exported surface when referenced:\nbefore=%q\nafter=%q", sBefore, sAfter)
	}

	base := []byte(`const BASE: usize = 4;
const fn scale() -> usize { BASE * 2 }
const fn size() -> usize { scale() + 1 }
const fn unused_priv() -> usize { 10 }
pub const fn pub_size() -> usize { 6 }
pub const fn unref_pub() -> usize { 11 }
pub(crate) const fn crate_size() -> usize { 8 }

mod inner {
    const fn leaf() -> usize { 3 }
    pub(super) const fn size() -> usize { leaf() }
}

pub mod pmod {
    const fn step() -> usize { 5 }
    pub const fn size() -> usize { step() }
}

struct Helper;
impl Helper { const fn size() -> usize { 7 } }

pub struct Config;
impl Config {
    const fn inner_len() -> usize { 9 }
    const fn unused_method() -> usize { 12 }
    pub const fn size() -> usize { Self::inner_len() }
}

pub type Data = [u8; size()];
pub const TOTAL: usize = pub_size();
pub type CrateBuf = [u8; crate_size()];
pub type ModBuf = [u8; inner::size()];
pub type PubModBuf = [u8; pmod::size()];
pub type HelperBuf = [u8; Helper::size()];
pub type CfgBuf = [u8; Config::size()];
`)
	assertAPISurfaceCases(t, rs, base,
		[]apiSurfaceCase{
			{"priv-const-fn-body", "scale() + 1", "scale() + 2"},
			{"transitive-const-fn", "BASE * 2", "BASE * 3"},
			{"transitive-priv-const", "const BASE: usize = 4;", "const BASE: usize = 5;"},
			{"referenced-pub-const-fn", "pub const fn pub_size() -> usize { 6 }", "pub const fn pub_size() -> usize { 60 }"},
			{"pub-crate-const-fn", "crate_size() -> usize { 8 }", "crate_size() -> usize { 80 }"},
			{"priv-mod-const-fn-leaf", "const fn leaf() -> usize { 3 }", "const fn leaf() -> usize { 30 }"},
			{"pub-mod-const-fn-step", "const fn step() -> usize { 5 }", "const fn step() -> usize { 50 }"},
			{"inline-impl-const-fn", "const fn size() -> usize { 7 }", "const fn size() -> usize { 70 }"},
			{"pub-impl-self-const-fn", "const fn inner_len() -> usize { 9 }", "const fn inner_len() -> usize { 90 }"},
		},
		[]apiSurfaceCase{
			{"unreferenced-priv-const-fn", "unused_priv() -> usize { 10 }", "unused_priv() -> usize { 20 }"},
			{"unreferenced-pub-const-fn", "unref_pub() -> usize { 11 }", "unref_pub() -> usize { 22 }"},
			{"unreferenced-impl-const-fn", "unused_method() -> usize { 12 }", "unused_method() -> usize { 24 }"},
		},
	)
}

func TestPythonTypedDictUnderscoreKeys(t *testing.T) {
	py := PythonAdapter()
	before := []byte("from typing import TypedDict\n\nclass Options(TypedDict):\n    _port: int\n")
	afterType := []byte("from typing import TypedDict\n\nclass Options(TypedDict):\n    _port: str\n")
	afterAdd := []byte("from typing import TypedDict\n\nclass Options(TypedDict):\n    _port: int\n    _host: str\n")
	sBefore, ok := py.APISurface(TriggerExportedAPI, before)
	sType, _ := py.APISurface(TriggerExportedAPI, afterType)
	sAdd, _ := py.APISurface(TriggerExportedAPI, afterAdd)
	if !ok || sBefore == "" || sBefore == sType || sBefore == sAdd {
		t.Fatalf("expected TypedDict underscore-prefixed keys in exported surface:\nbefore=%q\nafterType=%q\nafterAdd=%q", sBefore, sType, sAdd)
	}

	base := []byte(`from typing import TypedDict
from typing_extensions import TypedDict as ExtTD
from warnings import deprecated

type _Port = int

class Options(TypedDict, total=False):
    _port: _Port
    __meta__: str

class ChildOptions(Options):
    _extra: bool

class ExtOptions(ExtTD):
    _token: str

@deprecated("old")
class LegacyOptions(TypedDict):
    _id: int

class Regular:
    _internal: int
    public: str
`)
	assertAPISurfaceCases(t, py, base,
		[]apiSurfaceCase{
			{"typeddict-priv-key-type", "_port: _Port", "_port: str"},
			{"typeddict-priv-key-dep", "type _Port = int", "type _Port = str"},
			{"typeddict-dunder-key", "__meta__: str", "__meta__: bytes"},
			{"typeddict-subclass-key", "_extra: bool", "_extra: int"},
			{"typeddict-aliased-ext-key", "_token: str", "_token: bytes"},
			{"typeddict-decorated-key", "_id: int", "_id: str"},
		},
		[]apiSurfaceCase{
			{"regular-class-private-field", "_internal: int", "_internal: str"},
		},
	)
}

func TestPythonStubFileObligations(t *testing.T) {
	py := PythonAdapter()
	if !slices.Contains(py.Extensions(), ".pyi") {
		t.Fatalf("expected PythonAdapter extensions to include .pyi, got %v", py.Extensions())
	}
	if py.IsTestFile("pkg/api.pyi") || !py.IsTestFile("pkg/api_test.pyi") {
		t.Fatalf("unexpected IsTestFile result for .pyi files")
	}

	root := t.TempDir()
	write(t, root, NeutralConfigFile, "strict: false\n")
	write(t, root, "pkg/api.pyi", "PORT: int\ndef configure(x: int) -> None: ...\n")
	write(t, root, "docs/api.md", "# API\n")
	write(t, root, "primitives/api/primitive.yml", `primitive: api
summary: Python API stubs.
code: [pkg/]
docs: [docs/api.md]
obligations:
  - kind: co_change
    when: exported_api_changed
    targets: [docs/api.md]
`)
	c, findings, err := Load(root)
	if err != nil || len(findings) != 0 {
		t.Fatalf("Load: err=%v findings=%v", err, findings)
	}
	defer c.Close()

	readMap := func(m map[string][]byte) func(string) ([]byte, error) {
		return func(p string) ([]byte, error) { return m[p], nil }
	}
	before := []byte("PORT: int\ndef configure(x: int) -> None: ...\n")
	after := []byte("PORT: int\ndef configure(x: str) -> None: ...\n")
	vs := c.EvaluateCoChange(
		[]string{"pkg/api.pyi"},
		readMap(map[string][]byte{"pkg/api.pyi": before}),
		readMap(map[string][]byte{"pkg/api.pyi": after}),
	)
	if len(vs) != 1 || vs[0].When != TriggerExportedAPI {
		t.Fatalf("expected exported_api_changed violation on .pyi edit, got %+v", vs)
	}
	if vsDoc := c.EvaluateCoChange(
		[]string{"pkg/api.pyi", "docs/api.md"},
		readMap(map[string][]byte{"pkg/api.pyi": before}),
		readMap(map[string][]byte{"pkg/api.pyi": after}),
	); len(vsDoc) != 0 {
		t.Fatalf("expected companion doc update to satisfy .pyi obligation, got %+v", vsDoc)
	}
}

func TestJSPrivateMemberDependenciesOfInferredMethods(t *testing.T) {
	js := JSAdapter()
	inlineBase := []byte(`export class API { private data = 1; private unused = 2; get value() { return this.data; } get typed(): number { return this.unused; } }`)
	assertAPISurfaceCases(t, js, inlineBase,
		[]apiSurfaceCase{
			{"inline-private-data-type", "private data = 1;", "private data = 'bad';"},
		},
		[]apiSurfaceCase{
			{"inline-private-only-in-typed-getter", "private unused = 2;", "private unused = 'ignored';"},
		},
	)

	multilineBase := []byte(`const localSeed = 1;
const unusedLocal = 9;

export class API {
  private data = 1;
  private static cfg = 2;
  #secret = localSeed;
  private unused = 3;
  private typedBacking = 4;

  private helper() {
    return this.#secret;
  }

  private typedHelper(): number {
    return this.typedBacking;
  }

  get value() {
    return this.data;
  }

  get chained() {
    return this.helper();
  }

  get staticCfg() {
    return API.cfg;
  }

  get destructured() {
    const { data: d } = this;
    return d;
  }

  get explicit(): number {
    return this.typedBacking;
  }

  get callsTypedHelper() {
    return this.typedHelper();
  }

  static unwrap(other: API) {
    return other.#secret;
  }
}
`)
	assertAPISurfaceCases(t, js, multilineBase,
		[]apiSurfaceCase{
			{"multiline-private-field", "private data = 1;", "private data = 'bad';"},
			{"multiline-private-static", "private static cfg = 2;", "private static cfg = 'bad';"},
			{"multiline-hash-private-field", "#secret = localSeed;", "#secret = 'bad';"},
			{"multiline-transitive-module-local", "const localSeed = 1;", "const localSeed = 'bad';"},
			{"multiline-private-helper-body", "return this.#secret;", "return 'changed';"},
			{"multiline-typed-private-helper-sig", "private typedHelper(): number", "private typedHelper(): string"},
		},
		[]apiSurfaceCase{
			{"multiline-unreferenced-private", "private unused = 3;", "private unused = 'ignored';"},
			{"multiline-private-only-in-explicit", "private typedBacking = 4;", "private typedBacking = 'ignored';"},
			{"multiline-typed-private-helper-body", "return this.typedBacking;", "return 42;"},
			{"multiline-unused-local", "const unusedLocal = 9;", "const unusedLocal = 'ignored';"},
		},
	)
}

func TestJSASISignificantLineTerminators(t *testing.T) {
	js := JSAdapter()
	base := []byte(`export function value() {
  return 1;
}

export function obj() {
  return { a: 1 };
}

export function* gen() {
  yield 1;
}

export function fail() {
  throw new Error("x");
}

export function inc(a: number, b: number) {
  a++
  b
  return a;
}

export function condInc(x: number) {
  let y = 0;
  if (x > 0) ++y;
  else ++y;
  return y;
}

export function wrapped() {
  return ( 1 );
}

export class API {
  get item() {
    return 1;
  }
}
`)
	assertAPISurfaceCases(t, js, base,
		[]apiSurfaceCase{
			{"return-newline-value", "return 1;", "return\n  1;"},
			{"return-multiline-comment-asi", "return 1;", "return /*\n  */ 1;"},
			{"return-newline-object", "return { a: 1 };", "return\n  { a: 1 };"},
			{"yield-newline-value", "yield 1;", "yield\n  1;"},
			{"throw-newline-expr", `throw new Error("x");`, "throw\n  new Error(\"x\");"},
			{"postfix-vs-prefix-update", "a++\n  b", "a\n  ++b"},
			{"getter-return-newline", "get item() {\n    return 1;", "get item() {\n    return\n    1;"},
		},
		[]apiSurfaceCase{
			{"formatting-newline-after-open-paren", "return ( 1 );", "return (\n    1\n  );"},
			{"formatting-singleline-comment-no-asi", "return 1;", "return /* ok */ 1;"},
			{"formatting-newline-after-if-cond", "if (x > 0) ++y;", "if (x > 0)\n    ++y;"},
			{"formatting-newline-after-else", "else ++y;", "else\n    ++y;"},
		},
	)
}

func TestPythonPublicSlotDeclarations(t *testing.T) {
	py := PythonAdapter()
	inlineBase := []byte("class Options: __slots__ = ('host',)\n")
	assertAPISurfaceCases(t, py, inlineBase,
		[]apiSurfaceCase{
			{"inline-slots-tuple", "('host',)", "('port',)"},
		},
		nil,
	)

	base := []byte(`_MOD_SLOTS = ('host',)
_UNUSED_MOD = ('ignored',)

class _Base:
    __slots__ = ('base_host',)

class Options:
    __slots__ = ('host',)
    __match_args__ = ('host',)
    _unused = 1
    _internal: int = 2

class AnnotatedOptions:
    __slots__: tuple[str, ...] = ('alpha',)

class ModSlotted:
    __slots__ = _MOD_SLOTS

class ClassLocalSlotted:
    _cls_slots = ('a',)
    _ignored_cls = ('z',)
    __slots__ = (*_cls_slots, 'c')

class Sub(_Base):
    __slots__ = ('port',)

class AugSlotted:
    __slots__ = ['x']
    __slots__ += ['y']
`)
	assertAPISurfaceCases(t, py, base,
		[]apiSurfaceCase{
			{"multiline-slots", "__slots__ = ('host',)", "__slots__ = ('port',)"},
			{"match-args", "__match_args__ = ('host',)", "__match_args__ = ('port',)"},
			{"annotated-slots", "('alpha',)", "('beta',)"},
			{"module-slot-dep", "_MOD_SLOTS = ('host',)", "_MOD_SLOTS = ('port',)"},
			{"class-local-slot-dep", "_cls_slots = ('a',)", "_cls_slots = ('b',)"},
			{"private-base-slots", "('base_host',)", "('base_port',)"},
			{"augmented-slots", "__slots__ += ['y']", "__slots__ += ['z']"},
		},
		[]apiSurfaceCase{
			{"unreferenced-class-priv", "_unused = 1", "_unused = 2"},
			{"unreferenced-class-priv-annot", "_internal: int = 2", "_internal: str = 'x'"},
			{"unreferenced-class-local-tuple", "_ignored_cls = ('z',)", "_ignored_cls = ('w',)"},
			{"unreferenced-module-priv", "_UNUSED_MOD = ('ignored',)", "_UNUSED_MOD = ('other',)"},
		},
	)

	sfBefore, ok1 := py.APISurface(TriggerStructField, inlineBase)
	sfAfter, ok2 := py.APISurface(TriggerStructField, []byte("class Options: __slots__ = ('port',)\n"))
	if !ok1 || !ok2 || sfBefore == sfAfter {
		t.Fatalf("expected struct_field_changed surface to detect __slots__ edit: before=%q after=%q", sfBefore, sfAfter)
	}
}

func TestTSGlobalScriptAmbientDeclarations(t *testing.T) {
	js := JSAdapter()
	globalBase := []byte(`declare function configure(x: number): void;
declare const VERSION: string;
declare class Client {
  ping(timeout: number): void;
  private secret: number;
}
declare enum Mode {
  Fast = 1,
  Slow = 2,
}
declare namespace Legacy {
  function init(port: number): void;
}
namespace ScriptNS {
  function hidden(x: number): number { return x; }
  export function exposed(x: number): number { return x; }
}
interface GlobalConfig {
  host: string;
}
type GlobalID = string;
`)
	assertAPISurfaceCases(t, js, globalBase,
		[]apiSurfaceCase{
			{"declare-func-param", "configure(x: number)", "configure(x: string)"},
			{"declare-const-type", "VERSION: string", "VERSION: number"},
			{"declare-class-method", "ping(timeout: number)", "ping(timeout: string)"},
			{"declare-enum-member", "Slow = 2,", "Slow = 3,"},
			{"declare-namespace-func", "init(port: number)", "init(port: string)"},
			{"script-namespace-export", "export function exposed(x: number): number", "export function exposed(x: string): number"},
			{"global-interface-field", "host: string;", "host: number;"},
			{"global-type-alias", "type GlobalID = string;", "type GlobalID = number;"},
		},
		[]apiSurfaceCase{
			{"declare-class-private-member", "private secret: number;", "private secret: string;"},
			{"script-namespace-private-func", "function hidden(x: number): number", "function hidden(x: string): number"},
		},
	)

	moduleWithEmptyExport := []byte("export {};\ndeclare function internal(x: number): void;\n")
	assertAPISurfaceCases(t, js, moduleWithEmptyExport, nil, []apiSurfaceCase{
		{"empty-export-module-hides-ambient", "x: number", "x: string"},
	})

	moduleWithImport := []byte("import { Foo } from './foo';\ndeclare function internal(x: Foo): void;\n")
	assertAPISurfaceCases(t, js, moduleWithImport, nil, []apiSurfaceCase{
		{"import-module-hides-ambient", "internal(x: Foo)", "internal(x: string)"},
	})

	root := t.TempDir()
	write(t, root, NeutralConfigFile, "strict: false\n")
	write(t, root, "types/api.d.ts", "declare function configure(x: number): void;\n")
	write(t, root, "docs/api.md", "# API\n")
	write(t, root, "primitives/api/primitive.yml", `primitive: api
summary: Ambient TS declarations.
code: [types/]
docs: [docs/api.md]
obligations:
  - kind: co_change
    when: exported_api_changed
    targets: [docs/api.md]
`)
	c, findings, err := Load(root)
	if err != nil || len(findings) != 0 {
		t.Fatalf("Load: err=%v findings=%v", err, findings)
	}
	defer c.Close()

	readMap := func(m map[string][]byte) func(string) ([]byte, error) {
		return func(p string) ([]byte, error) { return m[p], nil }
	}
	before := []byte("declare function configure(x: number): void;\n")
	after := []byte("declare function configure(x: string): void;\n")
	if vs := c.EvaluateCoChange(
		[]string{"types/api.d.ts"},
		readMap(map[string][]byte{"types/api.d.ts": before}),
		readMap(map[string][]byte{"types/api.d.ts": after}),
	); len(vs) != 1 || vs[0].When != TriggerExportedAPI {
		t.Fatalf("expected exported_api_changed violation on api.d.ts edit, got %+v", vs)
	}
	if vs := c.EvaluateCoChange(
		[]string{"types/api.d.ts", "docs/api.md"},
		readMap(map[string][]byte{"types/api.d.ts": before}),
		readMap(map[string][]byte{"types/api.d.ts": after}),
	); len(vs) != 0 {
		t.Fatalf("expected companion doc update to satisfy api.d.ts obligation, got %+v", vs)
	}
}

func TestTSOverloadOrderPreserved(t *testing.T) {
	js := JSAdapter()
	apiOf := func(src []byte) string {
		s, ok := js.APISurface(TriggerExportedAPI, src)
		if !ok {
			t.Fatalf("APISurface returned ok=false")
		}
		return s
	}

	fnBase := []byte(`export function parse(x: string | number): number;
export function parse(x: string | boolean): string;
export function parse(x: string | number | boolean): number | string {
  return typeof x === "boolean" ? "" : 0;
}
export function other(x: number): number { return x; }
`)
	fnSwapped := []byte(`export function parse(x: string | boolean): string;
export function parse(x: string | number): number;
export function parse(x: string | number | boolean): number | string {
  return typeof x === "boolean" ? "" : 0;
}
export function other(x: number): number { return x; }
`)
	fnReorderedUnrelated := []byte(`export function other(x: number): number { return x; }
export function parse(x: string | number): number;
export function parse(x: string | boolean): string;
export function parse(x: string | number | boolean): number | string {
  return typeof x === "boolean" ? "" : 0;
}
`)
	if apiOf(fnBase) == apiOf(fnSwapped) {
		t.Fatalf("expected swapping exported function overloads to change ExportedAPI")
	}
	if apiOf(fnBase) != apiOf(fnReorderedUnrelated) {
		t.Fatalf("expected reordering unrelated exported functions to preserve ExportedAPI")
	}

	ambientBase := []byte(`declare function decode(x: string | number): number;
declare function decode(x: string | boolean): string;
`)
	ambientSwapped := []byte(`declare function decode(x: string | boolean): string;
declare function decode(x: string | number): number;
`)
	if apiOf(ambientBase) == apiOf(ambientSwapped) {
		t.Fatalf("expected swapping ambient declare function overloads to change ExportedAPI")
	}

	nsBase := []byte(`export namespace Codec {
  export function parse(x: string | number): number;
  export function parse(x: string | boolean): string;
  export function parse(x: any): any { return x; }
}
`)
	nsSwapped := []byte(`export namespace Codec {
  export function parse(x: string | boolean): string;
  export function parse(x: string | number): number;
  export function parse(x: any): any { return x; }
}
`)
	if apiOf(nsBase) == apiOf(nsSwapped) {
		t.Fatalf("expected swapping namespace function overloads to change ExportedAPI")
	}

	classBase := []byte(`export class Parser {
  constructor(x: string | number);
  constructor(x: string | boolean);
  constructor(x: any) {}

  parse(x: string | number): number;
  parse(x: string | boolean): string;
  parse(x: any): any { return x; }

  static create(x: string | number): number;
  static create(x: string | boolean): string;
  static create(x: any): any { return x; }

  get value(): string { return ""; }
  set value(v: string) {}
  helper(): void {}
}
`)
	classMethodSwapped := []byte(`export class Parser {
  constructor(x: string | number);
  constructor(x: string | boolean);
  constructor(x: any) {}

  parse(x: string | boolean): string;
  parse(x: string | number): number;
  parse(x: any): any { return x; }

  static create(x: string | number): number;
  static create(x: string | boolean): string;
  static create(x: any): any { return x; }

  get value(): string { return ""; }
  set value(v: string) {}
  helper(): void {}
}
`)
	classCtorSwapped := []byte(`export class Parser {
  constructor(x: string | boolean);
  constructor(x: string | number);
  constructor(x: any) {}

  parse(x: string | number): number;
  parse(x: string | boolean): string;
  parse(x: any): any { return x; }

  static create(x: string | number): number;
  static create(x: string | boolean): string;
  static create(x: any): any { return x; }

  get value(): string { return ""; }
  set value(v: string) {}
  helper(): void {}
}
`)
	classStaticSwapped := []byte(`export class Parser {
  constructor(x: string | number);
  constructor(x: string | boolean);
  constructor(x: any) {}

  parse(x: string | number): number;
  parse(x: string | boolean): string;
  parse(x: any): any { return x; }

  static create(x: string | boolean): string;
  static create(x: string | number): number;
  static create(x: any): any { return x; }

  get value(): string { return ""; }
  set value(v: string) {}
  helper(): void {}
}
`)
	classReorderedSafe := []byte(`export class Parser {
  helper(): void {}
  set value(v: string) {}
  get value(): string { return ""; }

  static create(x: string | number): number;
  static create(x: string | boolean): string;
  static create(x: any): any { return x; }

  parse(x: string | number): number;
  parse(x: string | boolean): string;
  parse(x: any): any { return x; }

  constructor(x: string | number);
  constructor(x: string | boolean);
  constructor(x: any) {}
}
`)
	if apiOf(classBase) == apiOf(classMethodSwapped) {
		t.Fatalf("expected swapping class method overloads to change ExportedAPI")
	}
	if apiOf(classBase) == apiOf(classCtorSwapped) {
		t.Fatalf("expected swapping constructor overloads to change ExportedAPI")
	}
	if apiOf(classBase) == apiOf(classStaticSwapped) {
		t.Fatalf("expected swapping static method overloads to change ExportedAPI")
	}
	if apiOf(classBase) != apiOf(classReorderedSafe) {
		t.Fatalf("expected reordering unrelated class methods and accessors to preserve ExportedAPI")
	}

	ifaceBase := []byte(`export interface Merged {
  (x: string | number): number;
}
export interface Merged {
  (x: string | boolean): string;
}
`)
	ifaceSwapped := []byte(`export interface Merged {
  (x: string | boolean): string;
}
export interface Merged {
  (x: string | number): number;
}
`)
	if apiOf(ifaceBase) == apiOf(ifaceSwapped) {
		t.Fatalf("expected swapping merged interface overload order to change ExportedAPI")
	}
}

func TestPythonOverloadOrderPreserved(t *testing.T) {
	py := PythonAdapter()
	apiOf := func(src []byte) string {
		s, ok := py.APISurface(TriggerExportedAPI, src)
		if !ok {
			t.Fatalf("APISurface returned ok=false")
		}
		return s
	}

	fnBase := []byte(`from typing import Any, overload

@overload
def parse(x: int | str) -> Any: ...
@overload
def parse(x: str | bytes) -> str: ...
def parse(x: int | str | bytes) -> Any:
    return x

def other(x: int) -> int:
    return x
`)
	fnSwapped := []byte(`from typing import Any, overload

@overload
def parse(x: str | bytes) -> str: ...
@overload
def parse(x: int | str) -> Any: ...
def parse(x: int | str | bytes) -> Any:
    return x

def other(x: int) -> int:
    return x
`)
	fnReorderedUnrelated := []byte(`from typing import Any, overload

def other(x: int) -> int:
    return x

@overload
def parse(x: int | str) -> Any: ...
@overload
def parse(x: str | bytes) -> str: ...
def parse(x: int | str | bytes) -> Any:
    return x
`)
	if apiOf(fnBase) == apiOf(fnSwapped) {
		t.Fatalf("expected swapping Python @overload functions to change ExportedAPI")
	}
	if apiOf(fnBase) != apiOf(fnReorderedUnrelated) {
		t.Fatalf("expected reordering unrelated Python functions to preserve ExportedAPI")
	}

	aliasedBase := []byte(`import typing as t
from warnings import deprecated

@deprecated("use v2 (soon)")
@t.overload
def parse(x: int | str) -> t.Any: ...
@t.overload
def parse(x: str | bytes) -> str: ...
`)
	aliasedSwapped := []byte(`import typing as t
from warnings import deprecated

@t.overload
def parse(x: str | bytes) -> str: ...
@deprecated("use v2 (soon)")
@t.overload
def parse(x: int | str) -> t.Any: ...
`)
	if apiOf(aliasedBase) == apiOf(aliasedSwapped) {
		t.Fatalf("expected swapping aliased/stacked decorated Python overloads to change ExportedAPI")
	}

	classBase := []byte(`from typing import Any, overload

class Parser:
    @overload
    def __init__(self, x: int | str) -> None: ...
    @overload
    def __init__(self, x: str | bytes) -> None: ...
    def __init__(self, x: Any) -> None:
        pass

    @overload
    def parse(self, x: int | str) -> Any: ...
    @overload
    def parse(self, x: str | bytes) -> str: ...
    def parse(self, x: Any) -> Any:
        return x

    @overload
    @classmethod
    def create(cls, x: int | str) -> Any: ...
    @overload
    @classmethod
    def create(cls, x: str | bytes) -> str: ...
    @classmethod
    def create(cls, x: Any) -> Any:
        return x

    @property
    def value(self) -> str:
        return ""
    @value.setter
    def value(self, v: str) -> None:
        pass
    @value.deleter
    def value(self) -> None:
        pass

    def helper(self) -> None:
        pass

    class Inner:
        @overload
        def decode(self, x: int | str) -> Any: ...
        @overload
        def decode(self, x: str | bytes) -> str: ...
        def decode(self, x: Any) -> Any:
            return x
`)
	classMethodSwapped := []byte(strings.Replace(
		string(classBase),
		"    @overload\n    def parse(self, x: int | str) -> Any: ...\n    @overload\n    def parse(self, x: str | bytes) -> str: ...",
		"    @overload\n    def parse(self, x: str | bytes) -> str: ...\n    @overload\n    def parse(self, x: int | str) -> Any: ...",
		1,
	))
	classInitSwapped := []byte(strings.Replace(
		string(classBase),
		"    @overload\n    def __init__(self, x: int | str) -> None: ...\n    @overload\n    def __init__(self, x: str | bytes) -> None: ...",
		"    @overload\n    def __init__(self, x: str | bytes) -> None: ...\n    @overload\n    def __init__(self, x: int | str) -> None: ...",
		1,
	))
	classInnerSwapped := []byte(strings.Replace(
		string(classBase),
		"        @overload\n        def decode(self, x: int | str) -> Any: ...\n        @overload\n        def decode(self, x: str | bytes) -> str: ...",
		"        @overload\n        def decode(self, x: str | bytes) -> str: ...\n        @overload\n        def decode(self, x: int | str) -> Any: ...",
		1,
	))
	classAccessorsSwapped := []byte(strings.Replace(
		string(classBase),
		"    @value.setter\n    def value(self, v: str) -> None:\n        pass\n    @value.deleter\n    def value(self) -> None:\n        pass",
		"    @value.deleter\n    def value(self) -> None:\n        pass\n    @value.setter\n    def value(self, v: str) -> None:\n        pass",
		1,
	))
	if apiOf(classBase) == apiOf(classMethodSwapped) {
		t.Fatalf("expected swapping class method overloads to change ExportedAPI")
	}
	if apiOf(classBase) == apiOf(classInitSwapped) {
		t.Fatalf("expected swapping __init__ overloads to change ExportedAPI")
	}
	if apiOf(classBase) == apiOf(classInnerSwapped) {
		t.Fatalf("expected swapping nested class overloads to change ExportedAPI")
	}
	if apiOf(classBase) != apiOf(classAccessorsSwapped) {
		t.Fatalf("expected reordering property setter/deleter to preserve ExportedAPI")
	}

	condBase := []byte(`import sys
from typing import Any, overload

if sys.version_info >= (3, 11):
    @overload
    def parse(x: int | str) -> Any: ...
    @overload
    def parse(x: str | bytes) -> str: ...
    def parse(x: Any) -> Any:
        return x
`)
	condSwapped := []byte(`import sys
from typing import Any, overload

if sys.version_info >= (3, 11):
    @overload
    def parse(x: str | bytes) -> str: ...
    @overload
    def parse(x: int | str) -> Any: ...
    def parse(x: Any) -> Any:
        return x
`)
	if apiOf(condBase) == apiOf(condSwapped) {
		t.Fatalf("expected swapping conditional branch Python overloads to change ExportedAPI")
	}

	root := t.TempDir()
	write(t, root, NeutralConfigFile, "strict: false\n")
	write(t, root, "pkg/parser.py", string(fnBase))
	write(t, root, "docs/parser.md", "# Parser\n")
	write(t, root, "primitives/parser/primitive.yml", `primitive: parser
summary: Python overloaded parser API.
code: [pkg/]
docs: [docs/parser.md]
obligations:
  - kind: co_change
    when: exported_api_changed
    targets: [docs/parser.md]
`)
	c, findings, err := Load(root)
	if err != nil || len(findings) != 0 {
		t.Fatalf("Load: err=%v findings=%v", err, findings)
	}
	defer c.Close()

	readMap := func(m map[string][]byte) func(string) ([]byte, error) {
		return func(p string) ([]byte, error) { return m[p], nil }
	}
	if vs := c.EvaluateCoChange(
		[]string{"pkg/parser.py"},
		readMap(map[string][]byte{"pkg/parser.py": fnBase}),
		readMap(map[string][]byte{"pkg/parser.py": fnSwapped}),
	); len(vs) != 1 || vs[0].When != TriggerExportedAPI {
		t.Fatalf("expected exported_api_changed violation on Python overload swap, got %+v", vs)
	}
	if vs := c.EvaluateCoChange(
		[]string{"pkg/parser.py", "docs/parser.md"},
		readMap(map[string][]byte{"pkg/parser.py": fnBase}),
		readMap(map[string][]byte{"pkg/parser.py": fnSwapped}),
	); len(vs) != 0 {
		t.Fatalf("expected companion doc update to satisfy Python overload swap, got %+v", vs)
	}
}

func TestJSImportEqualsAndTemplateText(t *testing.T) {
	js := JSAdapter()
	base := []byte("import fs = require(\"fs\");\nimport Legacy = Old.Namespace;\nimport unused = require(\"unused\");\nimport \"./side-effect\";\nexport function read(p: fs.PathLike): Legacy.Thing {}\n")
	assertAPISurfaceCases(t, js, base,
		[]apiSurfaceCase{{"required module", `require("fs")`, `require("node:fs")`}, {"aliased namespace", "Old.Namespace", "New.Namespace"}},
		[]apiSurfaceCase{{"unused import", `require("unused")`, `require("other")`}, {"side-effect import", "./side-effect", "./other"}},
	)
	for _, tc := range []struct{ src, want string }{
		{"const t = `a\\`b // keep`; // gone\n", "const t = `a\\`b // keep`;        \n"},
		{"const t = `cost $5 // keep`; // gone\n", "const t = `cost $5 // keep`;        \n"},
		{"const ok = 1; // gone\nconst t = `never closed // keep\n", "const ok = 1;        \nconst t = `never closed // keep\n"},
		{"const t = `x\\", "const t = `x\\"},
	} {
		if got := string(js.BlankComments("app.ts", []byte(tc.src))); got != tc.want {
			t.Errorf("BlankComments(%q) = %q, want %q", tc.src, got, tc.want)
		}
	}
}

func TestPythonAnnotatedClassFields(t *testing.T) {
	base := []byte("class Box:\n    name: str\n    _secret: int\n    def size(self) -> int:\n        return 1\n")
	assertAPISurfaceCases(t, PythonAdapter(), base,
		[]apiSurfaceCase{{"public annotation", "name: str", "name: bytes"}},
		[]apiSurfaceCase{{"private annotation", "_secret: int", "_secret: str"}},
	)
	if got, _ := PythonAdapter().APISurface(TriggerStructField, base); got != "Box.name:str\nBox._secret:int" {
		t.Errorf("fields = %q", got)
	}
}

func TestExportedAPITriggerNamesTheFilesThatMovedTheSurface(t *testing.T) {
	read := func(m map[string]string) func(string) ([]byte, error) {
		return func(name string) ([]byte, error) {
			if m == nil {
				return nil, os.ErrPermission
			}
			return []byte(m[name]), nil
		}
	}
	files := []string{"pkg/a.go", "pkg/b.go"}
	before := map[string]string{"pkg/a.go": "package pkg\n\nfunc A() int { return 1 }\n", "pkg/b.go": "package pkg\n\nfunc B() int { return 1 }\n"}
	bodies := map[string]string{"pkg/a.go": "package pkg\n\nfunc A() int { return 2 }\n", "pkg/b.go": "package pkg\n\nfunc B() int { return 2 }\n"}
	moved := map[string]string{"pkg/a.go": "package pkg\n", "pkg/b.go": before["pkg/b.go"] + "\nfunc A() int { return 1 }\n"}
	signature := map[string]string{"pkg/a.go": bodies["pkg/a.go"], "pkg/b.go": "package pkg\n\nfunc B() string { return \"\" }\n"}
	for _, tc := range []struct {
		name          string
		before, after map[string]string
		want          []string
	}{
		{"bodies only", before, bodies, nil},
		{"a declaration moved between files", before, moved, nil},
		{"one file changed a signature", before, signature, []string{"pkg/b.go"}},
		{"the base cannot be read", nil, signature, files},
	} {
		got := matchingTriggerFiles(nil, DefaultLanguages(), TriggerExportedAPI, files, files, read(tc.before), read(tc.after))
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: triggers = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestJSRegexContext(t *testing.T) {
	for _, tc := range []struct{ expr, visible string }{
		{"const s = `${x} ${/a'b/}`;", "const s =    x"},
		{"tag`${/\\/\\//}`;", "tag"},
		{`const x = "10" / 2;`, "/ 2;"},
		{`if (s === "(") /\/\//.test(s);`, ".test(s);"},
		{`while (fn(")")) /a'b/.test(s);`, ".test(s);"},
		{"const x = `10` / 2;", "/ 2;"},
		{`const x = /foo/ / 2;`, "/ 2;"},
		{`const x = obj.return / 2;`, "/ 2;"},
		{`const x = π / 2;`, "/ 2;"},
		{`const x = πreturn / 2;`, "/ 2;"},
		{"const x = cafe\u0301 / 2;", "/ 2;"},
		{`const x = n / /a'b/.test(s);`, ".test(s);"},
	} {
		src := []byte(tc.expr + " // it's gone\nnext()")
		if got := string(blankCStyleComments(src, jsCommentOpts)); !strings.HasPrefix(got, tc.expr) || strings.Contains(got, "gone") {
			t.Errorf("comment scan of %q got %q", tc.expr, got)
		}
		if got := string(blankCStyleStructure(src, jsCommentOpts)); !strings.Contains(got, tc.visible) || !strings.HasSuffix(got, "\nnext()") || !strings.Contains(got, ";") || strings.ContainsAny(got, "'\\") {
			t.Errorf("structure of %q got %q", tc.expr, got)
		}
	}
}

func TestPythonFStringComments(t *testing.T) {
	for _, expr := range []string{
		`f"color: {"#fff"}"`,
		`rf"\{"#fff"}"`,
		`Fr'{{{lookup['#fff']}}}'`,
		`f"{f"{"#fff"}"}"`,
		`f"{value:#>{widths["#fff"]}}"`,
		`f"{ {"key": "#fff"}["key"] }"`,
		`f"""{"""#fff"""}"""`,
	} {
		src := []byte(expr + " # gone\nnext()")
		if got := string(blankHashComments(src)); !strings.HasPrefix(got, expr) || strings.Contains(got, "gone") {
			t.Errorf("comment scan of %q got %q", expr, got)
		}
		if got := string(blankPythonStructure(src)); strings.ContainsAny(got, "#{}") || !strings.HasSuffix(got, "\nnext()") {
			t.Errorf("structure of %q got %q", expr, got)
		}
	}
}

func TestCollectedTestNames(t *testing.T) {
	for _, tc := range []struct{ src, want string }{
		{"class test_suite(unittest.TestCase): pass", ""},
		{"def helper():\n    def test_local(): pass\ndef test_ok(): pass", "test_ok"},
		{"@pytest.mark.skip\nclass TestOuter:\n    class TestInner:\n        def test_hidden(self): pass", ""},
		{"class TestOuter:\n    class TestInner:\n        def test_visible(self): pass", "TestOuter::TestInner::test_visible"},
		{"class TestOuter:\n    class Local: pass\n    class Helper(Local):\n        def test_fake(self): pass", ""},
		{"class TestOuter:\n    class TestMid:\n        class Local: pass\n        class Helper(Local):\n            def test_fake(self): pass", ""},
		{"class Local: pass\nclass TestOuter:\n    class Helper(Local):\n        def test_fake(self): pass", ""},
		{"class Local(unittest.TestCase): pass\nclass TestOuter:\n    class Local: pass\n    class Helper(Local):\n        def test_fake(self): pass", ""},
		{"class Local: pass\nclass TestOuter:\n    class Local(unittest.TestCase): pass\n    class Suite(Local):\n        def test_real(self): pass", "TestOuter::Suite::test_real"},
		{"class Local: pass\nclass TestOuter:\n    class Local(unittest.TestCase): pass\n    class TestMid:\n        class Helper(Local):\n            def test_fake(self): pass", ""},
		{"class Local(unittest.TestCase): pass\nclass TestOuter:\n    class Local: pass\n    class TestMid:\n        class Suite(Local):\n            def test_real(self): pass", "TestOuter::TestMid::Suite::test_real"},
		{"class Local: pass\nclass Helper(Local): make()\nclass Child(Helper):\n    def test_fake(self): pass", ""},
		{"class Local: pass\nclass Helper(Local[int, str]):\n    def test_fake(self): pass", ""},
	} {
		if got := (pyAdapter{}).TestNames("test_suite.py", []byte(tc.src)); strings.Join(got, ",") != tc.want {
			t.Errorf("%q lists %q, want %q", tc.src, got, tc.want)
		}
	}
	src := `test.each<Pair<T>> (rows)("each", fn); test.for<() => T>(rows)("for", fn); test.skip.each<T>(rows)("skip", fn);`
	if got := (jsAdapter{}).TestNames("a.test.ts", []byte(src)); !slices.Equal(got, []string{"each", "for"}) {
		t.Errorf("generic test titles = %q", got)
	}
}
