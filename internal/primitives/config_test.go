package primitives

import (
	"cmp"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const localSources = `analyzers:
  dir: lint
  suite: cmd/quality/main.go
contracts:
  catalog: api/rules.go
`

func projectSettings(body string) string {
	return "version: 1\nprimitives:\n  " + strings.ReplaceAll(strings.TrimSpace(body), "\n", "\n  ") + "\n"
}

func TestStrictByDefault(t *testing.T) {
	for _, tc := range []struct {
		name, settings string
		optOut         bool
	}{
		{name: "no config"},
		{name: "other sections", settings: "version: 1\nisolation:\n  enabled: false\n"},
		{name: "unrelated project checks", settings: projectSettings("owned_go: [pkg/store]")},
		{name: "explicit strict", settings: projectSettings("strict: true")},
		{name: "explicit opt-out", settings: projectSettings("strict: false") + "isolation:\n  enabled: true\n", optOut: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkStrictSetting(t, tc.settings, tc.optOut)
		})
	}
}

func checkStrictSetting(t *testing.T, settings string, optOut bool) {
	t.Helper()
	root := strictFixture(t)
	if settings != "" {
		write(t, root, "gofastr.settings.yml", settings)
	}
	write(t, root, "AGENTS.md", "1. See `store/gone`.\n")
	c, findings, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if len(findings) != 0 || c.Strict() == optOut {
		t.Fatalf("strict = %t, parse findings = %v", c.Strict(), findings)
	}
	if got := c.Lint(); (len(got) == 0) != optOut {
		t.Errorf("default lint: %v", got)
	}
	if got := c.LintStrict(); len(got) != 1 || !strings.Contains(got[0].Msg, "store/gone") {
		t.Errorf("forced strict lint: %v", got)
	}
}

func TestProjectSettingsErrors(t *testing.T) {
	for _, tc := range []struct{ path, body, want string }{
		{"GoFastr.settings.yml", projectSettings("strict: false"), "rename GoFastr.settings.yml to gofastr.settings.yml"},
		{"gofastr.settings.yml", "primitives: false\n", "mapping"},
		{"gofastr.settings.yml", "version: 2\nprimitives:\n  strict: false\n", "version"},
		{"gofastr.settings.yml", "version: 1\nprimitives:\n  strict: \"false\"\n", "gofastr.settings.yml:3:"},
		{"primitives/config.yml", "strict: false\n", "gofastr.settings.yml"},
	} {
		root := strictFixture(t)
		write(t, root, tc.path, tc.body)
		c, findings, err := Load(root)
		if err != nil {
			t.Fatal(err)
		}
		c.Close()
		if !c.Strict() || len(findings) == 0 || !strings.Contains(findings[0].String(), tc.want) {
			t.Errorf("expected %q with strict checks still on for %s, got %v", tc.want, tc.path, findings)
		}
	}
}

func TestProjectSettingsStayAtRegistryRoot(t *testing.T) {
	parent := t.TempDir()
	write(t, parent, "go.mod", "module example.org/parent\n")
	write(t, parent, ConfigFile, projectSettings("strict: false"))
	root := filepath.Join(parent, "child")
	write(t, root, "primitives/.gitkeep", "")
	if got := strings.Join(lint(t, root), "\n"); !strings.Contains(got, "no primitive") {
		t.Errorf("a parent project's opt-out reached the child registry: %s", got)
	}
	if err := os.Mkdir(filepath.Join(root, ConfigFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(lint(t, root), "\n"); !strings.Contains(got, "expected a regular file") {
		t.Errorf("accepted a settings directory: %s", got)
	}
}

func projectSources(t *testing.T) string {
	t.Helper()
	root := coveredStore(t)
	write(t, root, ConfigFile, projectSettings(localSources))
	write(t, root, "lint/orderly/order.go", "package orderly\n")
	write(t, root, "cmd/quality/main.go", "package main\nimport _ \"example.test/m/lint/orderly\"\n")
	write(t, root, "api/rules.go", "package api\nconst (Rule = `RULE1`)\n")
	return root
}

func TestProjectEnforcerSources(t *testing.T) {
	root := projectSources(t)
	if got := lint(t, root); len(got) != 0 {
		t.Fatal(got)
	}
	write(t, root, "cmd/quality/main.go", "package main\n// import _ \"example.test/m/lint/orderly\"\n")
	write(t, root, "api/rules.go", "package api\n// const Rule = \"RULE1\"\n")
	got := strings.Join(lint(t, root), "\n")
	for _, part := range []string{`analyzer "orderly" is not registered`, "cmd/quality/main.go", `contract rule "RULE1" is not in api/rules.go`} {
		if !strings.Contains(got, part) {
			t.Errorf("missing %q in %s", part, got)
		}
	}
	if err := os.Remove(filepath.Join(root, "lint/orderly/order.go")); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(lint(t, root), "\n"); !strings.Contains(got, "has no package under lint") {
		t.Errorf("missing analyzer should fail even with a GoFastr-shaped fallback: %s", got)
	}
}

func TestProjectConfigRefusals(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{"typo: true", "unknown key"},
		{"strict: yes-please", "boolean"},
		{"strict: \"false\"", "boolean"},
		{"owned_go: [../pkg]", "relative"},
		{"owned_go: [pkg/missing]", "pkg/missing"},
		{"owned_go: [docs]", "no Go"},
		{"owned_go: [pkg/store/store.go]", "directory"},
		{"owned_go: [pkg, pkg/store]", "overlap"},
		{"owned_go: []", "empty"},
		{"owned_source: [../pkg]", "relative"},
		{"owned_source: [pkg/missing]", "pkg/missing"},
		{"owned_source: [docs]", "no source"},
		{"owned_source: [pkg/store/store.go]", "directory"},
		{"owned_source: [pkg, pkg/store]", "owned_source roots"},
		{"owned_source: []", "owned_source cannot be empty"},
		{"analyzers: dir", "mapping"},
		{"analyzers:\n  dir: lint", "missing suite"},
		{"analyzers:\n  dir: ../lint\n  suite: lint/main.go", "relative"},
		{"analyzers:\n  dir: lint\n  suite: ../main.go", "relative"},
		{"analyzers:\n  dir: lint\n  suite: cmd/none.go", "cmd/none.go"},
		{"contracts:\n  other: stuff", "unknown key"},
		{"contracts:\n  catalog: /etc/outside.go", "relative"},
		{"contracts:\n  catalog: 'C:\\rules.go'", "relative"},
		{"contracts:\n  catalog: nope.go", "nope.go"},
		{"contracts:\n  catalog: go.mod", ".go file"},
		{"analyzers:\n  dir: no-such-dir\n  suite: cmd/quality/main.go", "no-such-dir"},
		{"concepts: nope", "concepts must be a list"},
		{"concepts:\n  - effect: bad\n    match: '['", "match regex"},
		{"concepts:\n  - effect: bad\n    match: foo\n    severity: warn", "block or guard"},
		{"concepts:\n  - effect: bad\n    match: foo\n    severity: block", "without rule"},
		{"concepts:\n  - effect: bad\n    match: foo\n    rule: store/missing", "does not name an invariant"},
		{"concepts:\n  - effect: bad\n    match: foo\n    primitives: [ghost]", "does not exist"},
		{"concepts:\n  - effect: bad\n    match: foo\n    paths: [no/such/path]", "does not exist"},
		{"path_aliases: nope", "path_aliases must be a list"},
		{"path_aliases:\n  - match: '['\n    paths: [pkg/store]", "match regex"},
		{"path_aliases:\n  - match: foo\n    paths: []", "at least one path"},
		{"path_aliases:\n  - match: foo\n    paths: [no/such/path]", "does not exist"},
	} {
		t.Run(tc.body, func(t *testing.T) {
			root := projectSources(t)
			write(t, root, ConfigFile, projectSettings(tc.body))
			got := strings.Join(lint(t, root), "\n")
			if !strings.Contains(got, "gofastr.settings.yml:") || !strings.Contains(got, tc.want) {
				t.Fatalf("want %q in a config finding, got %q", tc.want, got)
			}
		})
	}
}

func TestNeutralConfigRefusals(t *testing.T) {
	t.Run("case-mismatch", func(t *testing.T) {
		root := strictFixture(t)
		write(t, root, "Primitives.yml", "strict: false\n")
		got := strings.Join(lint(t, root), "\n")
		if !strings.Contains(got, "rename Primitives.yml to primitives.yml") {
			t.Fatalf("expected case mismatch refusal, got %q", got)
		}
	})
	t.Run("both-configs", func(t *testing.T) {
		root := strictFixture(t)
		write(t, root, ConfigFile, projectSettings("strict: true"))
		write(t, root, NeutralConfigFile, "strict: false\n")
		got := strings.Join(lint(t, root), "\n")
		if !strings.Contains(got, "both gofastr.settings.yml and primitives.yml exist") {
			t.Fatalf("expected dual-config refusal, got %q", got)
		}
	})
	t.Run("wrapper-stray-key", func(t *testing.T) {
		root := strictFixture(t)
		write(t, root, NeutralConfigFile, "primitives:\n  strict: false\ntypo_top: true\n")
		got := strings.Join(lint(t, root), "\n")
		if !strings.Contains(got, "unknown key \"typo_top\"") {
			t.Fatalf("expected wrapper stray key refusal, got %q", got)
		}
	})
}

func TestProjectGoOwnership(t *testing.T) {
	root := coveredStore(t)
	write(t, root, ConfigFile, projectSettings("owned_go: [pkg/store]"))
	for _, name := range []string{"testdata", ".hidden", "_private", "vendor", "dist", "node_modules"} {
		write(t, root, "pkg/store/"+name+"/ignored.go", "package x\n")
	}
	if out := lint(t, root); len(out) != 0 {
		t.Fatal(out)
	}
	write(t, root, ConfigFile, projectSettings("strict: false\nowned_go: [pkg]"))
	write(t, root, "pkg/tool/go.mod", "module example.org/tool\n")
	write(t, root, "pkg/tool/main.go", "package main\n")
	write(t, root, "pkg/tool/tool_test.go", "package main\n")
	got := strings.Join(lint(t, root), "\n")
	if strings.Count(got, "no owner") != 2 || !strings.Contains(got, "pkg/heavy/heavy.go") || !strings.Contains(got, "pkg/tool/main.go") {
		t.Errorf("expected both unowned source files: %s", got)
	}
}

func TestProjectSourceOwnership(t *testing.T) {
	root := coveredStore(t)
	write(t, root, ConfigFile, projectSettings("owned_go: [pkg]\nowned_source: [.]"))
	write(t, root, "web/app/_parts/row.tsx", "export const Row = () => null;\n")
	write(t, root, "web/app/[id]/page.tsx", "export default () => null;\n")
	write(t, root, "web/app/page.test.tsx", "it('renders', () => {});\n")
	write(t, root, "web/readme.md", "notes\n")
	write(t, root, "tools/gen.py", "print(1)\n")
	write(t, root, "cmd/tool/main.go", "package main\n")
	write(t, root, "pkg/_generated/main.go", "package main\n")
	for _, name := range []string{"testdata", ".next", "vendor", "dist", "node_modules"} {
		write(t, root, "web/"+name+"/ignored.ts", "export {};\n")
	}
	got := strings.Join(lint(t, root), "\n")
	want := []string{"cmd/tool/main.go", "framework/contracts/catalog.go", "internal/analyzers/orderly/orderly.go",
		"internal/analyzers/suite/suite.go", "pkg/_generated/main.go", "pkg/heavy/heavy.go", "tools/gen.py", "web/app/[id]/page.tsx", "web/app/_parts/row.tsx"}
	for _, file := range want {
		if strings.Count(got, file+" has no owner") != 1 {
			t.Errorf("%s is not reported once: %s", file, got)
		}
	}
	if n := strings.Count(got, "has no owner"); n != len(want) {
		t.Errorf("%d findings for %d unowned source files: %s", n, len(want), got)
	}
	write(t, root, "primitives/web/primitive.yml", "primitive: web\nsummary: The pages.\ncode: [web/, tools/, cmd/, pkg/heavy/, pkg/_generated/, framework/, internal/]\n")
	write(t, root, "primitives/northstars/security.yml", strings.Replace(validNorthStar, "  - store\n", "  - store\n  - web\n", 1))
	if got := lint(t, root); len(got) != 0 {
		t.Fatalf("owned source still has findings: %s", strings.Join(got, "\n"))
	}
}

func TestConfigAdversarialToolAndDirectives(t *testing.T) {
	root := strictFixture(t)
	write(t, root, NeutralConfigFile, "strict: false\ntool_command: \"primitives; rm -rf /\"\n")
	if got := strings.Join(lint(t, root), "\n"); !strings.Contains(got, "shell metacharacters") {
		t.Fatalf("expected shell metacharacter refusal, got %q", got)
	}
	if err := InstallHook(root); err == nil {
		t.Fatal("InstallHook accepted unsafe tool_command")
	}

	root2 := strictFixture(t)
	write(t, root2, NeutralConfigFile, "strict: false\ndirective_prefixes: ['//']\n")
	if got := strings.Join(lint(t, root2), "\n"); !strings.Contains(got, "directive_prefixes") {
		t.Fatalf("expected overly broad directive_prefixes refusal, got %q", got)
	}
}

func TestConfigAdversarialExplicitFileAndImportAlias(t *testing.T) {
	root := strictFixture(t)
	c, findings, err := LoadWithOptions(root, Options{ConfigFile: "missing.yml"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if len(findings) == 0 || !strings.Contains(findings[0].Msg, "config file not found") || HasRegistryErrors(findings) {
		t.Fatalf("unexpected missing ConfigFile findings: %v", findings)
	}

	root2 := coveredStore(t)
	write(t, root2, NeutralConfigFile, "strict: false\nimport_check_pkg: \"example.org/app/customchk\"\n")
	c2, f2, err := Load(root2)
	if err != nil || len(f2) != 0 {
		t.Fatalf("Load: err=%v findings=%v", err, f2)
	}
	defer c2.Close()
	out, err := c2.Generate()
	if err != nil {
		t.Fatal(err)
	}
	if src := string(out["pkg/store/"+ImportsTestFile]); !strings.Contains(src, `importcheck "example.org/app/customchk"`) {
		t.Fatalf("generated test missing importcheck alias:\n%s", src)
	}
}

func TestConfigRefusesBadOptionsAndNeutralFiles(t *testing.T) {
	for _, tc := range []struct {
		file, body string
		opts       Options
		want       string
	}{
		{file: NeutralConfigFile, body: "strict: [\n", want: NeutralConfigFile + ":"},
		{file: NeutralConfigFile, body: "version: 2\nprimitives:\n  strict: false\n", want: "version must be 1"},
		{file: NeutralConfigFile, body: "- strict\n", want: "primitives must be a mapping"},
		{file: NeutralConfigFile, body: "directive_prefixes: ['/*x']\n", want: `entry "/*x" is too broad`},
		{file: NeutralConfigFile, body: "directive_prefixes: ['tool:']\n", want: `entry "tool:" is too broad`},
		{file: NeutralConfigFile, body: "import_check_pkg: 'bad pkg'\n", want: "must be a valid Go import path"},
		{file: NeutralConfigFile, body: "concepts:\n  - nope\n", want: "concept must be a mapping"},
		{file: NeutralConfigFile, body: "path_aliases:\n  - nope\n", want: "path_alias must be a mapping"},
		{file: NeutralConfigFile + "/keep", want: NeutralConfigFile + ":1: expected a regular file"},
		{file: "conf/keep", opts: Options{ConfigFile: "conf"}, want: "conf:1: expected a regular file"},
		{opts: Options{DirectivePrefixes: []string{" //tool:"}}, want: `entry " //tool:" is too broad`},
		{opts: Options{ImportCheckPkg: "bad\x01pkg"}, want: "must be a valid Go import path"},
		{opts: Options{ToolCommand: " "}, want: "tool_command: cannot be empty"},
		{opts: Options{ToolCommand: "a\x01b"}, want: "tool_command: must not contain control characters"},
		{opts: Options{Concepts: []ConceptRule{{Match: "x"}}}, want: "concept requires effect"},
		{opts: Options{Concepts: []ConceptRule{{Effect: "e"}}}, want: `concept "e" requires match`},
		{opts: Options{PathAliases: []PathAlias{{Paths: []string{"pkg"}}}}, want: "path_alias requires match"},
	} {
		root := fixture(t, validPrimitive)
		write(t, root, cmp.Or(tc.file, "unused.txt"), tc.body)
		c, findings, err := LoadWithOptions(root, tc.opts)
		if err != nil {
			t.Fatal(err)
		}
		c.Close()
		if got := strings.Join(findingStrings(findings), "\n"); len(findings) != 1 || !strings.Contains(got, tc.want) {
			t.Errorf("%s %q with %+v: findings %q, want one with %q", tc.file, tc.body, tc.opts, got, tc.want)
		}
	}
}

func TestConfigAcceptedForms(t *testing.T) {
	const builtin = "docs/ framework/docs/content/"
	for _, tc := range []struct {
		file, body       string
		opts             Options
		strict           bool
		docs, directives string
	}{
		{NeutralConfigFile, " \n", Options{}, true, builtin, ""},
		{NeutralConfigFile, "# nothing yet\n", Options{}, true, builtin, ""},
		{NeutralConfigFile, "version: \"1\"\nprimitives:\n  strict: false\n  docs_prefixes: [guides/]\n  directive_prefixes: ['/* tool:']\n", Options{}, false, "guides/", "/* tool:"},
		{NeutralConfigFile, "version: 1\nprimitives:\n  strict: false\n", Options{}, false, builtin, ""},
		{"custom.yml", "strict: false\n", Options{ConfigFile: "custom.yml", DocsPrefixes: []string{"manual/"}, DirectivePrefixes: []string{"//mytool:"}, ImportCheckPkg: "example.org/chk"}, false, "manual/", "//mytool:"},
		{ConfigFile, projectSettings("strict: false"), Options{ConfigFile: ConfigFile}, false, builtin, ""},
	} {
		root := fixture(t, validPrimitive)
		write(t, root, tc.file, tc.body)
		c, findings, err := LoadWithOptions(root, tc.opts)
		if err != nil || len(findings) != 0 {
			t.Fatalf("%s %q: %v, %v", tc.file, tc.body, err, findings)
		}
		c.Close()
		if docs, directives := strings.Join(c.config.docsPrefixes, " "), strings.Join(c.DirectivePrefixes(), " "); c.Strict() != tc.strict || docs != tc.docs || directives != tc.directives {
			t.Errorf("%s %q: strict %t, docs %q, directives %q", tc.file, tc.body, c.Strict(), docs, directives)
		}
		if want := tc.opts.ImportCheckPkg; want != "" && c.config.importCheckPkg != want {
			t.Errorf("import check package = %q, want %q", c.config.importCheckPkg, want)
		}
	}
	registry := []Finding{{File: retiredConfigFile}, {File: ConfigFile}, {File: "pkg/store/store.go"}}
	if HasRegistryErrors(registry) || !HasRegistryErrors(append(registry, Finding{File: "primitives/store/primitive.yml"})) {
		t.Error("only a finding in a rule file is a registry error")
	}
	concept, alias := ConceptRule{Match: "^tok"}, PathAlias{Match: "["}
	if !concept.compiledRegex().MatchString("token") || alias.compiledRegex() != nil {
		t.Error("a rule built in code did not compile its match lazily")
	}
}
