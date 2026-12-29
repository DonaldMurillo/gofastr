package primitives

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const validPrimitive = `primitive: store
summary: Keeps rows.
code:
  - pkg/store/
docs:
  - docs/store.md
imports:
  - deny: pkg/heavy
    from: [pkg/store]
    why: It is heavy.
    instead: Use the interface.
twins:
  - job: Sorting rows
    why: Export sorts a copy it may not keep.
    sites:
      - path: pkg/store/store.go
        note: sorts on write
      - path: pkg/heavy/heavy.go
        note: sorts on export
  - job: Checking a row
    why: The test checks rows the way the store does, in its own file.
    status: apart
    parity:
      - pkg/store.TestRowParity
    sites:
      - path: pkg/store/store.go
        note: checks on write
      - path: pkg/store/store_test.go
        note: checks in the test
invariants:
  - id: rows-keep-order
    rule: Rows keep their order.
    enforced_by:
      - test: pkg/store.TestOrder
      - analyzer: orderly
      - contract: RULE1
  - id: judged-only
    rule: Names are kind.
    judge: Is a name unkind?
    applies:
      - pkg/heavy/
decisions:
  - id: old-way
    status: superseded
    superseded_by: new-way
    decision: Sort on read.
  - id: new-way
    date: 2026-11-14
    status: accepted
    decision: Sort on write.
    rejected:
      - option: Sort on read.
        why: It was slow.
    revisit_if: Reads outnumber writes.
    upholds: [rows-keep-order]
`

func fixture(t *testing.T, primitive string) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range map[string]string{
		"go.mod":                                "module example.test/m\n",
		"primitives/store/primitive.yml":        primitive,
		"docs/store.md":                         "# store\n",
		"pkg/store/store.go":                    "package store\n",
		"pkg/store/store_test.go":               "package store\n\nfunc TestOrder(t *testing.T) {}\n\nfunc TestRowParity(t *testing.T) {}\n\nfunc FuzzOrder(f *testing.F) {}\n",
		"pkg/heavy/heavy.go":                    "package heavy\n",
		"internal/analyzers/orderly/orderly.go": "package orderly\n",
		"internal/analyzers/suite/suite.go":     "package suite\n\nimport _ \"example.test/m/internal/analyzers/orderly\"\n",
		"framework/contracts/catalog.go":        "package contracts\n\nconst Rule = \"RULE1\"\n",
	} {
		write(t, root, name, body)
	}
	return root
}

func write(t *testing.T, root, name, body string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func lint(t *testing.T, root string) []string {
	t.Helper()
	c, findings, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	findings = append(findings, c.Lint()...)
	var out []string
	for _, f := range findings {
		out = append(out, f.String())
	}
	return out
}

func TestValidRegistryIsClean(t *testing.T) {
	root := fixture(t, validPrimitive)
	write(t, root, ConfigFile, projectSettings("strict: false"))
	if got := lint(t, root); len(got) != 0 {
		t.Fatalf("valid registry has findings:\n%s", strings.Join(got, "\n"))
	}
}

//gofastr:test-reads primitives/ *.go *.md
func TestREADMEExampleLints(t *testing.T) {
	repo := filepath.Join("..", "..")
	readme, err := os.ReadFile(filepath.Join(repo, "primitives", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, rest, opened := strings.Cut(string(readme), "```yaml\n")
	example, _, closed := strings.Cut(rest, "\n```")
	if !opened || !closed {
		t.Fatal("the registry README needs a fenced YAML example")
	}
	root := t.TempDir()
	write(t, root, "primitives/crud/primitive.yml", "primitive: crud\nsummary: Serves rows.\ncode:\n  - framework/crud/\n")
	write(t, root, "primitives/crud/include/primitive.yml", example+"\n")
	coverExample(t, root, "crud", "crud.include/match-by-primary-key")
	for _, rel := range []string{
		"go.mod",
		"framework/crud/eager.go",
		"framework/crud/eager_security_test.go",
		"framework/crud/include.go",
		"framework/docs/content/includes.md",
		"framework/imagefield/imagefield.go",
		"framework/image/image.go",
		"internal/analyzers/mapwriter/mapwriter.go",
		"internal/analyzers/suite/suite.go",
		"framework/contracts/catalog.go",
	} {
		src, err := os.ReadFile(filepath.Join(repo, rel))
		if err != nil {
			t.Fatal(err)
		}
		write(t, root, rel, string(src))
	}
	if got := lint(t, root); len(got) != 0 {
		t.Fatalf("README example has findings:\n%s", strings.Join(got, "\n"))
	}
}

func TestLintRefuses(t *testing.T) {
	t.Run("conflicting package names", func(t *testing.T) {
		root := fixture(t, validPrimitive)
		write(t, root, "pkg/store/other.go", "package other\n")
		if out := strings.Join(lint(t, root), "\n"); !strings.Contains(out, "conflicting Go packages") {
			t.Errorf("expected an ambiguous package to fail lint: %s", out)
		}
	})
	t.Run("import module boundaries", TestImportBansRespectModuleBoundaries)
	t.Run("ignored import packages", TestImportBansSkipIgnoredPackages)
	t.Run("default strict checks", TestStrictByDefault)
	t.Run("project settings errors", TestProjectSettingsErrors)
	t.Run("registry root settings", TestProjectSettingsStayAtRegistryRoot)
	t.Run("production comment limits", TestProductionCommentLimits)
	t.Run("test filename policy", TestLintTestFilenamePolicy)
	t.Run("strict project checks", TestStrictPolicies)
	t.Run("project configuration", TestProjectConfigRefusals)
	t.Run("source ownership", TestProjectSourceOwnership)
	t.Run("test file enforcer", TestATestFileEnforcerNamesATestThatRuns)
	for _, tc := range []struct {
		name, old, new, want string
	}{
		{"unknown key", "summary: Keeps rows.", "summary: Keeps rows.\nowner: me", `unknown key "owner"`},
		{"missing summary", "summary: Keeps rows.\n", "", "missing summary"},
		{"id does not match directory", "primitive: store", "primitive: shop", `the directory makes it "store"`},
		{"code matches nothing", "pkg/store/\n", "pkg/gone/\n", `code "pkg/gone/" matches no file`},
		{"code file with a trailing slash", "pkg/store/\n", "go.mod/\n", `code "go.mod/" matches no file`},
		{"docs missing", "docs/store.md", "docs/gone.md", `docs "docs/gone.md" is not a file`},
		{"deny is no package", "deny: pkg/heavy", "deny: pkg/gone", `deny "pkg/gone" is not a Go package`},
		{"from is no package", "from: [pkg/store]", "from: [pkg/gone]", `from "pkg/gone" is not a Go package`},
		{"imports without instead", "    instead: Use the interface.\n", "", "missing instead"},
		{"invariant id not kebab", "id: rows-keep-order", "id: Rows_Keep", "must be kebab-case"},
		{"missing rule", "    rule: Rows keep their order.\n", "", "missing rule"},
		{"test does not exist", "TestOrder", "TestGone", "test TestGone does not exist in pkg/store"},
		{"test without package", "pkg/store.TestOrder", "TestOrder", "must be <package dir>.<TestName>"},
		{"property does not exist", "      - test: pkg/store.TestOrder\n", "      - property: pkg/store.FuzzGone\n", "property FuzzGone does not exist in pkg/store"},
		{"property without package", "      - test: pkg/store.TestOrder\n", "      - property: FuzzOrder\n", "must be <package dir>.<TestName|FuzzName>"},
		{"exhaustive does not exist", "      - test: pkg/store.TestOrder\n", "      - exhaustive: pkg/store.TestGone\n", "exhaustive TestGone does not exist in pkg/store"},
		{"model does not exist", "      - test: pkg/store.TestOrder\n", "      - model: pkg/store.TestGone\n", "model TestGone does not exist in pkg/store"},
		{"analyzer has no package", "analyzer: orderly", "analyzer: gone", `analyzer "gone" has no package`},
		{"contract not in catalog", "contract: RULE1", "contract: RULE9", `contract rule "RULE9" is not in`},
		{"negative Markdown limit", "contract: RULE1", "max_markdown_files: -1", "max_markdown_files must be a non-negative integer"},
		{"invalid guide limit", "contract: RULE1", "max_agents_lines: -1", "max_agents_lines must be a non-negative integer"},
		{"invalid production comment limit", "contract: RULE1", "max_go_comment_lines: -1", "max_go_comment_lines must be a non-negative integer"},
		{"invalid internal comment limit", "contract: RULE1", "max_go_internal_comment_lines: many", "max_go_internal_comment_lines must be a non-negative integer"},
		{"invalid doc comment limit", "contract: RULE1", "max_go_doc_comment_lines: 1.5", "max_go_doc_comment_lines must be a non-negative integer"},
		{"invalid source comment limit", "contract: RULE1", "max_source_comment_lines: many", "max_source_comment_lines must be a non-negative integer"},
		{"invalid test comment limit", "contract: RULE1", "max_source_test_comment_lines: -1", "max_source_test_comment_lines must be a non-negative integer"},
		{"invalid comment limit", "contract: RULE1", "max_go_comment_percent: 101", "max_go_comment_percent must be an integer from 0 to 100"},
		{"non-numeric comment limit", "contract: RULE1", "max_go_comment_percent: many", "max_go_comment_percent must be an integer from 0 to 100"},
		{"too many Markdown files", "contract: RULE1", "max_markdown_files: 0", "1 Markdown file"},
		{"two enforcers in one entry", "      - analyzer: orderly\n", "        analyzer: orderly\n", "exactly one of"},
		{"nothing enforces", "    judge: Is a name unkind?\n", "", "no enforced_by and no judge"},
		{"judge is not a question", "Is a name unkind?", "Names must be kind.", "must be a yes/no question"},
		{"bad status", "status: accepted", "status: maybe", `status "maybe"`},
		{"superseded without successor", "    superseded_by: new-way\n", "", "superseded_by must name another decision"},
		{"accepted with successor", "status: accepted", "status: accepted\n    superseded_by: old-way", "is accepted but names superseded_by"},
		{"bad date", "2026-11-14", "14 Nov", "must be YYYY-MM-DD"},
		{"upholds nothing", "upholds: [rows-keep-order]", "upholds: [gone]", `upholds "gone" names no invariant`},
		{"duplicate invariant", "id: judged-only", "id: rows-keep-order", `invariant "rows-keep-order" is declared twice`},
		{"duplicate decision", "id: old-way", "id: new-way", `decision "new-way" is declared twice`},
		{"twin without a reason", "    why: Export sorts a copy it may not keep.\n", "", "missing why"},
		{"twin with one site", "      - path: pkg/heavy/heavy.go\n        note: sorts on export\n", "", "names fewer than two sites"},
		{"twin site missing", "path: pkg/heavy/heavy.go", "path: pkg/heavy/gone.go", `site "pkg/heavy/gone.go" is not a file`},
		{"twin site without note", "        note: sorts on export\n", "", "missing note"},
		{"twin kept apart without a parity test", "    parity:\n      - pkg/store.TestRowParity\n", "", `twins entry "Checking a row" is kept apart but names no parity test`},
		{"twin parity test does not exist", "pkg/store.TestRowParity", "pkg/store.TestGone", "test TestGone does not exist in pkg/store"},
		{"twin parity test without package", "pkg/store.TestRowParity", "TestRowParity", `test "TestRowParity" must be <package dir>.<TestName>`},
		{"twin waiting to merge has its parity test checked", "    status: apart\n    parity:\n      - pkg/store.TestRowParity\n", "    parity:\n      - pkg/store.TestGone\n", "test TestGone does not exist in pkg/store"},
		{"twin with an unknown status", "status: apart", "status: merged", `status "merged" for twins entry "Checking a row" must be apart`},
		{"twin with an empty status", "status: apart", `status: ""`, `status for twins entry "Checking a row" is empty`},
		{"twin with a bare status key", "status: apart", "status:", "status must be a string"},
		{"twin parity test in a glob directory", "pkg/store.TestRowParity", "pkg/*.TestRowParity", `test "pkg/*.TestRowParity" must name a plain package directory`},
		{"twin parity test in an unclean directory", "pkg/store.TestRowParity", "pkg/store/.TestRowParity", `test "pkg/store/.TestRowParity" must name a plain package directory`},
		{"twin parity test listed twice", "      - pkg/store.TestRowParity\n", "      - pkg/store.TestRowParity\n      - pkg/store.TestRowParity\n", `parity test "pkg/store.TestRowParity" is listed twice`},
		{"twin parity is not a list", "    parity:\n      - pkg/store.TestRowParity\n", "    parity: pkg/store.TestRowParity\n", "parity must be a list"},
		{"applies matches nothing", "      - pkg/heavy/\n", "      - pkg/gone/\n", `applies "pkg/gone/" matches no file`},
		{"applies file with a trailing slash", "      - pkg/heavy/\n", "      - go.mod/\n", `applies "go.mod/" matches no file`},
		{"applies only to own files", "      - pkg/heavy/\n", "      - pkg/store/*.go\n", `applies "pkg/store/*.go" matches only files store owns`},
		{"applies is not a list", "    applies:\n      - pkg/heavy/\n", "    applies: pkg/heavy/\n", "applies must be a list"},
		{"rejected without why", "        why: It was slow.\n", "", "missing why"},
		{"rule cut by a comment", "rule: Rows keep their order.", "rule: Rows keep their order and #tags.", `an unquoted " #" starts a YAML comment`},
		{"fuzz function under test", "test: pkg/store.TestOrder", "test: pkg/store.FuzzOrder", `is a Fuzz function; only property accepts Fuzz*`},
		{"fuzz function under parity", "pkg/store.TestRowParity", "pkg/store.FuzzOrder", `is a Fuzz function; only property accepts Fuzz*`},
		{"check with unknown op", "contract: RULE1", `check: "bogus_op(foo)"`, `unknown check op "bogus_op"`},
		{"check failing on live code", "contract: RULE1", `check: "symbol_pin(var: MissingVar)"`, `pinned var "MissingVar" not found`},
		{"check in nonexistent path", "contract: RULE1", `check: "forbid_call(os.Open) in pkg/gone/"`, `matches no file`},
		{"check on a lock nothing takes", "contract: RULE1", `check: "no_call_under_lock(renamedMu -> os.Open)"`, `lock renamedMu is never taken`},
		{"where without judge", "    enforced_by:\n", "    where: \"foo\"\n    enforced_by:\n", "requires a judge question"},
		{"where with bad regex", "    judge: Is a name unkind?\n", "    where: \"[bad\"\n    judge: Is a name unkind?\n", "is not a valid regular expression"},
		{"obligation with unknown kind", "decisions:\n", "obligations:\n  - kind: magic\ndecisions:\n", `obligation kind "magic" must be extra_tests, co_change, run_gen, or manual_gate`},
		{"extra_tests with non-Go dir", "decisions:\n", "obligations:\n  - kind: extra_tests\n    targets: [docs]\ndecisions:\n", "extra_tests target"},
		{"co_change with bad trigger", "decisions:\n", "obligations:\n  - kind: co_change\n    when: always\n    targets: [docs/store.md]\ndecisions:\n", `co_change when "always" must be`},
		{"co_change with missing target", "decisions:\n", "obligations:\n  - kind: co_change\n    when: any_code_changed\n    targets: [docs/gone.md]\ndecisions:\n", `co_change target "docs/gone.md" matches no file`},
		{"run_gen without verified_by", "decisions:\n", "obligations:\n  - kind: run_gen\n    command: go generate ./...\ndecisions:\n", "run_gen obligation requires verified_by"},
		{"manual_gate with bad surface", "decisions:\n", "obligations:\n  - kind: manual_gate\n    surface: fax\n    instruction: Check it.\ndecisions:\n", `manual_gate surface "fax" must be`},
		{"extra_tests command with shell metacharacters", "decisions:\n", "obligations:\n  - kind: extra_tests\n    command: \"npm test; rm -rf /\"\ndecisions:\n", "extra_tests command: must not contain shell metacharacters"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(validPrimitive, tc.old) {
				t.Fatalf("fixture no longer holds %q", tc.old)
			}
			got := strings.Join(lint(t, fixture(t, strings.Replace(validPrimitive, tc.old, tc.new, 1))), "\n")
			if !strings.Contains(got, tc.want) {
				t.Fatalf("want a finding containing %q, got:\n%s", tc.want, got)
			}
		})
	}
}

func TestUnregisteredAnalyzerIsRefused(t *testing.T) {
	root := fixture(t, validPrimitive)
	write(t, root, "internal/analyzers/suite/suite.go", "package suite\n")
	if got := strings.Join(lint(t, root), "\n"); !strings.Contains(got, `analyzer "orderly" is not registered`) {
		t.Fatalf("got:\n%s", got)
	}
}

func TestCommentsDoNotRegisterEnforcers(t *testing.T) {
	root := fixture(t, validPrimitive)
	write(t, root, "internal/analyzers/suite/suite.go", "package suite\n\n// import _ \"example.test/m/internal/analyzers/orderly\"\n")
	write(t, root, "framework/contracts/catalog.go", "package contracts\n\n// const Rule = \"RULE1\"\n")
	got := strings.Join(lint(t, root), "\n")
	for _, want := range []string{`analyzer "orderly" is not registered`, `contract rule "RULE1" is not in`} {
		if !strings.Contains(got, want) {
			t.Errorf("want a finding containing %q, got:\n%s", want, got)
		}
	}
}

func TestImportRulesRequireLiteralGoPackages(t *testing.T) {
	for _, tc := range []struct {
		name, old, new, want string
	}{
		{"from wildcard", "from: [pkg/store]", "from: [pkg/st*]", `from "pkg/st*" must name a literal Go package directory`},
		{"deny wildcard", "deny: pkg/heavy", "deny: pkg/hea?y", `deny "pkg/hea?y" must name a literal Go package directory`},
		{"from test-only package", "from: [pkg/store]", "from: [pkg/tests]", `from "pkg/tests" must contain non-test Go source`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := fixture(t, strings.Replace(validPrimitive, tc.old, tc.new, 1))
			write(t, root, "pkg/tests/only_test.go", "package tests\n")
			c, findings, err := Load(root)
			if err != nil || len(findings) != 0 {
				t.Fatal(err, findings)
			}
			t.Cleanup(c.Close)
			if got := c.Lint(); !slices.ContainsFunc(got, func(f Finding) bool { return strings.Contains(f.Msg, tc.want) }) {
				t.Errorf("lint want a finding containing %q, got %v", tc.want, got)
			}
			if _, err := c.Generate(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("generation want an error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestLoaderRefusals(t *testing.T) {
	for _, tc := range []struct{ name, file, body, want string }{
		{"a dot in a directory name", "primitives/shop.till/primitive.yml", "primitive: shop.till\nsummary: Takes money.\ncode:\n  - docs/store.md\n", `directory "shop.till" is not a kebab-case primitive name`},
		{"a blank list entry", "primitives/blank/primitive.yml", "primitive: blank\nsummary: Is blank.\ncode:\n  - docs/store.md\ndocs:\n  - \"\"\n", "docs entry is empty"},
		{"a list where a string belongs", "primitives/listy/primitive.yml", "primitive: listy\nsummary: [a, b]\ncode:\n  - docs/store.md\n", "summary must be a string"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := fixture(t, validPrimitive)
			write(t, root, tc.file, tc.body)
			got := strings.Join(lint(t, root), "\n")
			if !strings.Contains(got, tc.want) {
				t.Fatalf("want a finding containing %q, got:\n%s", tc.want, got)
			}
			if tc.name == "a list where a string belongs" && strings.Contains(got, "summary is empty") {
				t.Errorf("a non-scalar value drew a second, wrong finding:\n%s", got)
			}
		})
	}
}

func TestUnparsedParentIsNotCalledMissing(t *testing.T) {
	root := fixture(t, validPrimitive)
	write(t, root, "primitives/shop/primitive.yml", "primitive: shop\nsummary: Sells.\ncode:\n  - docs/store.md\n   bad: indent\n")
	write(t, root, "primitives/shop/till/primitive.yml", "primitive: shop.till\nsummary: Takes money.\ncode:\n  - docs/store.md\n")
	got := strings.Join(lint(t, root), "\n")
	if strings.Contains(got, "has no primitive.yml") {
		t.Errorf("a parent that failed to parse was reported as missing:\n%s", got)
	}
	if !strings.Contains(got, "primitives/shop/primitive.yml:5:") {
		t.Errorf("the parse error should carry its own line, got:\n%s", got)
	}
}

func TestChildNeedsParent(t *testing.T) {
	root := fixture(t, validPrimitive)
	write(t, root, "primitives/shop/till/primitive.yml", "primitive: shop.till\nsummary: Takes money.\ncode:\n  - docs/store.md\n")
	if got := strings.Join(lint(t, root), "\n"); !strings.Contains(got, `parent primitive "shop" has no primitive.yml`) {
		t.Fatalf("got:\n%s", got)
	}
}

func TestFileHasOneOwnerChain(t *testing.T) {
	root := fixture(t, validPrimitive)
	write(t, root, "primitives/rival/primitive.yml", "primitive: rival\nsummary: Also keeps rows.\ncode:\n  - pkg/store/store.go\n")
	if got := strings.Join(lint(t, root), "\n"); !strings.Contains(got, "pkg/store/store.go is claimed by both") {
		t.Fatalf("got:\n%s", got)
	}
	root = coveredStore(t)
	write(t, root, "primitives/store/rows/primitive.yml", "primitive: store.rows\nsummary: One row.\ncode:\n  - pkg/store/store.go\n")
	if got := lint(t, root); len(got) != 0 {
		t.Fatalf("a child may narrow its parent's files, got:\n%s", strings.Join(got, "\n"))
	}
}

func TestChainPicksTheDeepestOwner(t *testing.T) {
	root := fixture(t, validPrimitive)
	write(t, root, "primitives/store/rows/primitive.yml", "primitive: store.rows\nsummary: One row.\ncode:\n  - pkg/store/store.go\ninvariants:\n  - id: row-is-whole\n    rule: A row is whole.\n    judge: Is a row partial?\n")
	c, _, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	ids := func(file string) string {
		var out []string
		for _, p := range c.Chain(file) {
			out = append(out, p.ID)
		}
		return strings.Join(out, " > ")
	}
	if got := ids("pkg/store/store.go"); got != "store > store.rows" {
		t.Errorf("store.go chain = %q", got)
	}
	if got := ids("pkg/store/store_test.go"); got != "store" {
		t.Errorf("store_test.go chain = %q", got)
	}
	if got := ids("pkg/heavy/heavy.go"); got != "" {
		t.Errorf("unowned file chain = %q", got)
	}
	if got := c.TwinsOf("pkg/heavy/heavy.go"); len(got) != 1 || got[0].Job != "Sorting rows" {
		t.Errorf("twins of an unowned site = %+v", got)
	}
	if got := c.TwinsOf("docs/store.md"); len(got) != 0 {
		t.Errorf("twins of a file in no entry = %+v", got)
	}
	checks := c.Checks([]string{"pkg/store/store.go", "pkg/store/store_test.go", "pkg/heavy/heavy.go"})
	if len(checks) != 2 {
		t.Fatalf("want 2 checks, got %+v", checks)
	}
	if checks[0].Invariant != "judged-only" || strings.Join(checks[0].Files, ",") != "pkg/store/store.go,pkg/store/store_test.go,pkg/heavy/heavy.go" {
		t.Errorf("parent check = %+v", checks[0])
	}
	if checks[1].Invariant != "row-is-whole" || strings.Join(checks[1].Files, ",") != "pkg/store/store.go" {
		t.Errorf("child check = %+v", checks[1])
	}
}

func TestATreeThatCannotBeReadIsAFinding(t *testing.T) {
	body := strings.Replace(validPrimitive, "  - pkg/store/\n", "  - pkg/store/\n  - pkg/out/\n", 1)
	body = strings.Replace(body, "      - pkg/heavy/\n", "      - pkg/heavy/\n      - pkg/out/\n", 1)
	root := fixture(t, body)
	// A link out of the root cannot be followed through os.Root, so the walk fails with something other than "not found".
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "pkg", "out")); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(lint(t, root), "\n")
	for _, want := range []string{`code "pkg/out/" could not be read in full`, `applies "pkg/out/" could not be read in full`} {
		if !strings.Contains(got, want) {
			t.Errorf("want a finding containing %q, got:\n%s", want, got)
		}
	}
}

func TestGenerateAndStale(t *testing.T) {
	root := fixture(t, validPrimitive)
	write(t, root, "pkg/store/a_gen.go", "//go:build ignore\n\npackage main\n")
	write(t, root, "pkg/store/b_gen.go", "// +build ignore\n\npackage main\n")
	write(t, root, "pkg/store/gen.go", "//go:build tools\n\npackage main\n")
	c, _, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	files, err := c.Generate()
	if err != nil {
		t.Fatal(err)
	}
	const rel = "pkg/store/" + ImportsTestFile
	src := string(files[rel])
	for _, want := range []string{"package store_test", `"example.test/m/pkg/heavy"`, `"It is heavy."`, "DO NOT EDIT"} {
		if !strings.Contains(src, want) {
			t.Errorf("generated test lacks %q:\n%s", want, src)
		}
	}
	state := func() string {
		stale, err := c.Stale()
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for k, v := range stale {
			out = append(out, k+"="+v)
		}
		return strings.Join(out, ",")
	}
	if got := state(); got != rel+"=missing" {
		t.Errorf("before writing: %q", got)
	}
	write(t, root, rel, src)
	write(t, root, "app/go.mod", "module example.test/app\n")
	write(t, root, "app/primitives/child/primitive.yml", "primitive: child\n")
	write(t, root, "app/pkg/"+ImportsTestFile, src)
	write(t, root, "vendor/other/"+ImportsTestFile, src)
	if got := state(); got != "" {
		t.Errorf("a parent must leave other modules' tests alone: %q", got)
	}
	write(t, root, rel, src+"// edited\n")
	if got := state(); got != rel+"=outdated" {
		t.Errorf("after editing: %q", got)
	}
	write(t, root, rel, src)
	write(t, root, "pkg/heavy/"+ImportsTestFile, src)
	if got := state(); got != "pkg/heavy/"+ImportsTestFile+"=orphaned" {
		t.Errorf("with a stray file: %q", got)
	}
}

func TestImportPackageDeclarations(t *testing.T) {
	for _, tc := range []struct{ name, first, second, want string }{
		{"modern precedence", "//go:build linux\n// +build ignore\n\npackage store", "", "store"},
		{"tagged package", "//go:build tools\n\npackage main", "//go:build linux\n\npackage store", "store"},
		{"tagged command", "//go:build tools\n\npackage main", "", "main"},
		{"conflicting packages", "package store", "package other", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			write(t, root, "a.go", tc.first+"\n")
			if tc.second != "" {
				write(t, root, "b.go", tc.second+"\n")
			}
			_, name, err := resolveGoPackage(os.DirFS(root), ".")
			if tc.want == "" && err == nil || tc.want != "" && (err != nil || name != tc.want) {
				t.Errorf("package = %q, %v, want %q", name, err, tc.want)
			}
		})
	}
}

func TestImportBansSkipIgnoredPackages(t *testing.T) {
	for _, dir := range []string{"testdata", "pkg/_tools", ".scratch", "dist", "web/node_modules", "ignore-only"} {
		for _, rule := range []string{"from: [pkg/store]", "deny: pkg/heavy"} {
			t.Run(dir+"/"+rule, func(t *testing.T) {
				checkIgnoredImportRule(t, dir, rule)
			})
		}
	}
}

func checkIgnoredImportRule(t *testing.T, dir, rule string) {
	t.Helper()
	pkg, source, want := dir+"/sub", "package sub\n", "excluded"
	if dir == "ignore-only" {
		source, want = "//go:build ignore && linux\n\npackage main\n", "non-test Go source"
	}
	replacement := strings.NewReplacer("pkg/store", pkg, "pkg/heavy", pkg).Replace(rule)
	root := fixture(t, strings.Replace(validPrimitive, rule, replacement, 1))
	write(t, root, pkg+"/helper.go", source)
	if got := strings.Join(lint(t, root), "\n"); !strings.Contains(got, want) {
		t.Errorf("lint missed %q: %s", pkg, got)
	}
	c, _, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Generate(); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("generated an unchecked import test for %q: %v", pkg, err)
	}
}

func TestImportBansRespectModuleBoundaries(t *testing.T) {
	for _, pkg := range []string{"pkg/store", "pkg/heavy", "pkg"} {
		t.Run(pkg, func(t *testing.T) {
			root := coveredStore(t)
			write(t, root, pkg+"/go.mod", "module example.test/separate\n")
			if got := strings.Join(lint(t, root), "\n"); !strings.Contains(got, pkg+"/go.mod") {
				t.Errorf("cross-module import rule passed lint: %s", got)
			}
			c, _, err := Load(root)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if _, err := c.Generate(); err == nil || !strings.Contains(err.Error(), pkg+"/go.mod") {
				t.Errorf("generated a test across module boundary: %v", err)
			}
		})
	}
	root := fixture(t, strings.Replace(validPrimitive, "from: [pkg/store]", "from: [vendor/other]", 1))
	write(t, root, "vendor/other/other.go", "package other\n")
	if got := strings.Join(lint(t, root), "\n"); !strings.Contains(got, "is vendored") {
		t.Errorf("lint allowed a generated file under vendor: %s", got)
	}
}

func TestACommentedOutTestEnforcesNothing(t *testing.T) {
	root := fixture(t, validPrimitive)
	write(t, root, "pkg/store/store_test.go", "package store\n\n/*\nfunc TestOrder(t *testing.T) {}\n*/\n")
	if got := strings.Join(lint(t, root), "\n"); !strings.Contains(got, "test TestOrder does not exist in pkg/store") {
		t.Fatalf("a test inside a block comment was accepted as enforcing:\n%s", got)
	}
}

const jsSpec = `import { describe, expect, it, test } from 'vitest';

// it('a commented test', () => {});
describe('billing', () => {
	it('refunds the unused days', () => { expect(/x/.test('it("in a string")')).toBe(true); });
	it.skip('skipped case', () => {});
	it.todo('later case');
	xit('crossed out', () => {});
	it.each([[1, 2]])("adds %i", () => {});
	test.concurrent(` + "`plain template`" + `, async () => {});
	it(` + "`takes ${value}`" + `, () => {});
	it('joined' + ' title', () => {});
	it(titleFor('computed'), () => {});
	describe.skip('switched off', () => {
		it('inside a skipped group', () => {});
	});
	describe('empty group', () => {
		it.skip('only a skipped case', () => {});
	});
});
function test(name) { return name; }
const it = helper.it('a property call');
test.describe('a page', () => {
	test('opens', async () => {});
	test.fixme('known broken', async () => {});
	test.describe.fixme('a broken page', () => {
		test('inside a fixme group', async () => {});
	});
});
`

func TestATestFileEnforcerNamesATestThatRuns(t *testing.T) {
	// Each of these runs, so lint accepts it.
	cases := map[string]string{}
	for _, ref := range []string{
		"web/billing.test.ts",
		"web/billing.test.ts::refunds the unused days",
		"web/billing.test.ts::billing::refunds the unused days",
		"web/billing.test.ts::billing",
		"web/billing.test.ts::adds %i",
		"web/billing.test.ts::plain template",
		"web/billing.test.ts::a page::opens",
		"web/test_billing.py::test_refund",
		"web/test_billing.py::TestBilling::test_prorates",
		"web/test_billing.py::test_sometimes",
		"web/test_billing.py::test_rows",
		"web/test_billing.py::Suite::test_case",
		"web/test_billing.py::WrappedSuite::test_wrapped",
		"web/test_billing.py::BillingSuite::test_inherited",
		"web/test_billing.py::Borrowed::test_from_elsewhere",
		"web/tests/billing.rs",
	} {
		cases[ref] = ""
	}
	// Lint refuses each of these with the message beside it.
	maps.Copy(cases, map[string]string{
		"web/billing.test.ts::a commented test":       `"a commented test" does not run in web/billing.test.ts`,
		"web/billing.test.ts::in a string":            "does not run",
		"web/billing.test.ts::skipped case":           "does not run",
		"web/billing.test.ts::later case":             "does not run",
		"web/billing.test.ts::crossed out":            "does not run",
		"web/billing.test.ts::inside a skipped group": "does not run",
		"web/billing.test.ts::switched off":           "does not run",
		"web/billing.test.ts::empty group":            "does not run",
		"web/billing.test.ts::takes ${value}":         "does not run",
		"web/billing.test.ts::a property call":        "does not run",
		"web/billing.test.ts::days":                   "does not run",
		"web/billing.test.ts::joined":                 "does not run",
		"web/billing.test.ts::joined title":           "does not run",
		"web/billing.test.ts::computed":               "does not run",
		"web/test_billing.py::test_off":               "does not run",
		"web/test_billing.py::test_off_wrapped":       "does not run",
		"web/test_billing.py::test_off_above":         "does not run",
		"web/test_billing.py::test_off_too":           "does not run",
		"web/test_billing.py::TestOff::test_inside":   "does not run",
		"web/test_billing.py::test_inside":            "does not run",
		"web/billing.test.ts::known broken":           "does not run",
		"web/billing.test.ts::inside a fixme group":   "does not run",
		"web/billing.test.ts::a broken page":          "does not run",
		"web/test_billing.py::Helpers::test_never":    "does not run",
		"web/test_billing.py::Tools::test_tool":       "does not run",
		"web/test_billing.py::test_never":             "does not run",
		"web/billing.test.ts::":                       "does not run",
		"web/test_billing.py::helper":                 "does not run",
		"web/tests/billing.rs::refunds":               "tests in rust files cannot be listed",
		"web/gone.test.ts":                            "test_file web/gone.test.ts is not a file",
		"web/billing.ts":                              "is not a test file",
		"web/notes.txt":                               "is not a test file",
		"../billing.test.ts":                          "must be <test file> or <test file>::<test name>",
		"pkg/store/store_test.go":                     "names a Go file",
	})
	for ref, want := range cases {
		tc := struct{ ref, want string }{ref, want}
		root := fixture(t, strings.Replace(validPrimitive, "- test: pkg/store.TestOrder\n", "- test_file: '"+tc.ref+"'\n", 1))
		write(t, root, ConfigFile, projectSettings("strict: false"))
		write(t, root, "web/billing.test.ts", jsSpec)
		write(t, root, "web/billing.ts", "export const days = 1;\n")
		write(t, root, "web/notes.txt", "notes\n")
		write(t, root, "web/test_billing.py", "def helper():\n    pass\n\ndef test_refund():\n    pass\n\nclass TestBilling:\n    def test_prorates(self):\n        pass\n\n"+
			"@pytest.mark.skip(reason=\"later\")\ndef test_off():\n    pass\n\n@other\n@unittest.skip\ndef test_off_too():\n    pass\n\n"+
			"@pytest.mark.skip(\n    reason=\"a long reason (with a bracket\",\n)\ndef test_off_wrapped():\n    pass\n\n"+
			"@pytest.mark.skip\n\n# rows\n@pytest.mark.parametrize(\n    \"n\",\n    [1, 2],\n)\ndef test_off_above():\n    pass\n\n"+
			"x = call(\n    1,\n)\n@pytest.mark.parametrize(\n    \"n\", [1],\n)\ndef test_rows():\n    pass\n\n"+
			"@pytest.mark.skipif(WINDOWS, reason=\"posix\")\ndef test_sometimes():\n    pass\n\n@unittest.skip(\"off\")\nclass TestOff:\n    def test_inside(self):\n        pass\n\n"+
			"class Helpers:\n    def test_never(self):\n        pass\n\nclass Suite(unittest.TestCase):\n    def test_case(self):\n        pass\n\n"+
			"class WrappedSuite(\n    Mixin,\n    unittest.TestCase,\n):\n    def test_wrapped(self):\n        pass\n\n"+
			"class Base(unittest.TestCase):\n    pass\n\nclass BillingSuite(Base):\n    def test_inherited(self):\n        pass\n\n"+
			"class Borrowed(shared.Suite, metaclass=Meta):\n    def test_from_elsewhere(self):\n        pass\n\n"+
			"class Tools(Helpers, object):\n    def test_tool(self):\n        pass\n")
		write(t, root, "web/tests/billing.rs", "#[test]\nfn refunds() {}\n")
		got := strings.Join(lint(t, root), "\n")
		if tc.want == "" && got != "" {
			t.Errorf("%s: a test that runs was refused:\n%s", tc.ref, got)
		}
		if tc.want != "" && !strings.Contains(got, tc.want) {
			t.Errorf("%s: got %q, want %q", tc.ref, got, tc.want)
		}
	}
}

func TestModulePathIgnoresATrailingComment(t *testing.T) {
	for name, gomod := range map[string]string{
		"a tab and a trailing comment": "module\texample.test/m // the shop\n",
		"a quoted path":                "module \"example.test/m\"\n",
		"a quoted path and a comment":  "module \"example.test/m\" // the shop\n",
	} {
		t.Run(name, func(t *testing.T) {
			root := fixture(t, validPrimitive)
			write(t, root, "go.mod", gomod)
			c, _, err := Load(root)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(c.Close)
			files, err := c.Generate()
			if err != nil {
				t.Fatal(err)
			}
			if src := string(files["pkg/store/"+ImportsTestFile]); !strings.Contains(src, `"example.test/m/pkg/heavy"`) {
				t.Errorf("the module path was not read cleanly:\n%s", src)
			}
		})
	}
}

func TestAHelperNamedLikeATestEnforcesNothing(t *testing.T) {
	root := fixture(t, strings.Replace(validPrimitive, "pkg/store.TestOrder", "pkg/store.Testorder", 1))
	write(t, root, "pkg/store/store_test.go", "package store\n\nfunc Testorder(t *testing.T) {}\n")
	if got := strings.Join(lint(t, root), "\n"); !strings.Contains(got, "test Testorder does not exist in pkg/store") {
		t.Fatalf("a function go test does not run was accepted as enforcing:\n%s", got)
	}
}

func TestStaleDoesNotReadWhereGoWouldNotLook(t *testing.T) {
	root := fixture(t, validPrimitive)
	c, _, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	files, err := c.Generate()
	if err != nil {
		t.Fatal(err)
	}
	for rel, src := range files {
		write(t, root, rel, string(src))
	}
	// A real orphan is found; a file of the same name under a directory
	// the go command ignores is not, because the walk never goes there.
	write(t, root, "pkg/heavy/"+ImportsTestFile, string(files["pkg/store/"+ImportsTestFile]))
	for _, dir := range []string{"_scratch/appspecs/app", ".cache/pkg", "pkg/store/testdata/x", "web/node_modules/x", "dist/x"} {
		write(t, root, dir+"/"+ImportsTestFile, "package x\n")
	}
	stale, err := c.Stale()
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(stale)); !slices.Equal(got, []string{"pkg/heavy/" + ImportsTestFile}) {
		t.Errorf("stale = %v, want only the orphan under pkg/heavy", got)
	}
}

func TestAppliesReachesFilesOutsideTheOwner(t *testing.T) {
	root := storeWithParity(t)
	coverExample(t, root, "store, heavy", "heavy/own-rule")
	write(t, root, "primitives/heavy/primitive.yml", "primitive: heavy\nsummary: Exports rows.\ncode:\n  - pkg/heavy/heavy.go\ninvariants:\n  - id: own-rule\n    rule: Exports are whole.\n    judge: Is an export partial?\n    applies:\n      - pkg/\n")
	c, findings, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	if got := append(findings, c.Lint()...); len(got) != 0 {
		t.Fatalf("findings: %v", got)
	}
	applied := c.AppliedTo("pkg/heavy/heavy.go")
	if len(applied) != 1 || applied[0].Primitive.ID != "store" || applied[0].Invariant.ID != "judged-only" {
		t.Fatalf("AppliedTo(heavy.go) = %+v, want store/judged-only alone: heavy's own rule is on its chain already", applied)
	}
	if got := c.AppliedTo("pkg/store/store.go"); len(got) != 1 || got[0].Primitive.ID != "heavy" {
		t.Errorf("AppliedTo(store.go) = %+v, want only heavy/own-rule: store's own rules are on its chain", got)
	}
	if got := c.AppliedTo("docs/store.md"); len(got) != 0 {
		t.Errorf("AppliedTo(docs/store.md) = %+v, want none", got)
	}
	var keys []string
	for _, ch := range c.Checks([]string{"pkg/heavy/heavy.go"}) {
		keys = append(keys, ch.Primitive+"/"+ch.Invariant)
	}
	slices.Sort(keys)
	if want := []string{"heavy/own-rule", "store/judged-only"}; !slices.Equal(keys, want) {
		t.Errorf("Checks(heavy.go) = %v, want %v: an applied judge question is asked too", keys, want)
	}
}

func TestAssuranceTiersAndFuzzProperty(t *testing.T) {
	root := t.TempDir()
	write(t, root, "AGENTS.md", "1. See `scope/inv-example`.\n")
	write(t, root, "go.mod", "module example.com/test\n")
	write(t, root, "pkg/scope/scope.go", "package scope\n")
	write(t, root, "pkg/scope/scope_test.go", `package scope
import "testing"
func TestExample(t *testing.T) {}
func TestExhaustiveGate(t *testing.T) {}
func TestModelLifecycle(t *testing.T) {}
func FuzzReadScope(f *testing.F) {}
`)
	write(t, root, "primitives/northstars/security.yml", `northstar: security
summary: Access stays scoped.
when: [scope]
covers: [scope]
decisions:
  - id: fail-closed
    date: 2026-12-19
    status: accepted
    decision: Every gate fails closed.
    rejected:
      - option: Fail open.
        why: Leaks rows.
`)
	write(t, root, "primitives/scope/primitive.yml", `primitive: scope
summary: Access scope.
code:
  - pkg/scope/
invariants:
  - id: inv-example
    rule: Example invariant.
    enforced_by:
      - test: pkg/scope.TestExample
  - id: inv-property
    rule: Property invariant.
    enforced_by:
      - test: pkg/scope.TestExample
      - property: pkg/scope.FuzzReadScope
  - id: inv-exhaustive
    rule: Exhaustive invariant.
    enforced_by:
      - test: pkg/scope.TestExample
      - exhaustive: pkg/scope.TestExhaustiveGate
  - id: inv-model
    rule: Model invariant.
    enforced_by:
      - model: pkg/scope.TestModelLifecycle
  - id: inv-judged
    rule: Judged invariant.
    judge: Does this break?
`)

	c, parseFindings, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if len(parseFindings) != 0 {
		t.Fatalf("parse findings: %v", parseFindings)
	}
	if findings := c.Lint(); len(findings) != 0 {
		t.Fatalf("unexpected lint findings: %v", findings)
	}

	rep, ok := c.Assurance("")
	if !ok {
		t.Fatal("Assurance(\"\") returned false")
	}
	if rep.Total != 5 || rep.Formal != 1 || rep.Property != 2 || rep.Example != 1 || rep.Judged != 1 {
		t.Fatalf("unexpected report: %+v", rep)
	}
	if rep.ByKind[KindExhaustive] != 1 || rep.ByKind[KindModel] != 1 || rep.ByKind[KindProperty] != 1 || rep.ByKind[KindTest] != 3 {
		t.Fatalf("unexpected by_kind: %+v", rep.ByKind)
	}

	nsRep, ok := c.Assurance("security")
	if !ok || nsRep.Total != 5 || nsRep.Formal != 1 || nsRep.Property != 2 {
		t.Fatalf("north star assurance = (%+v, %v)", nsRep, ok)
	}
	pRep, ok := c.Assurance("scope")
	if !ok || pRep.Total != 5 || pRep.Property != 2 {
		t.Fatalf("primitive assurance = (%+v, %v)", pRep, ok)
	}
	if _, ok := c.Assurance("missing"); ok {
		t.Fatal("expected unknown target to return false")
	}
	assertFuzzRejectedOutsideProperty(t, root)
}

func assertFuzzRejectedOutsideProperty(t *testing.T, root string) {
	t.Helper()
	for _, kind := range []string{KindTest, KindExhaustive, KindModel} {
		write(t, root, "primitives/scope/primitive.yml", "primitive: scope\nsummary: Access scope.\ncode:\n  - pkg/scope/\ninvariants:\n  - id: bad-fuzz\n    rule: Fuzz only allowed on property.\n    enforced_by:\n      - "+kind+": pkg/scope.FuzzReadScope\n")
		got := strings.Join(lint(t, root), "\n")
		want := kind + " FuzzReadScope is a Fuzz function; only property accepts Fuzz*"
		if !strings.Contains(got, want) {
			t.Fatalf("kind %s: expected %q, got: %s", kind, want, got)
		}
	}
}

func commentLimitFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	coverExample(t, root, "app", "app/concise")
	write(t, root, "primitives/app/primitive.yml", `primitive: app
summary: Keep commentary in the registry.
code: [app.go]
invariants:
  - id: concise
    rule: Document the API.
    enforced_by:
      - max_go_comment_lines: 12
      - max_go_internal_comment_lines: 0
      - max_go_doc_comment_lines: 2
`)
	return root
}

func TestProductionCommentLimits(t *testing.T) {
	root := commentLimitFixture(t)
	const source = `//go:build linux

// Package app runs the service.
package app

// Start runs the service.
// It returns when stopped.
//go:noinline
func Start() {}

const (
	// Name identifies the service.
	Name = "// this string is not a comment"
)

type Options struct{}

// Config supplies options.
type Config struct {
	// Addr is the listen address.
	Addr string
	// Options provides defaults.
	*Options
	Server struct {
		// Addr overrides the default address.
		Addr string
	}
	Clients map[string][]*struct {
		Store interface {
			// Save persists records.
			Save() error
		}
	}
}

type Store interface {
	// Load reads one record.
	Load(id string) ([]byte, error)
}

// Run starts the configured service.
func (Config) Run() {}

var (
	// Default is used by main.
	Default Config
)
`
	write(t, root, "app.go", source)
	for _, ignored := range []string{"app_test.go", "app.gen.go", "app_generated.go", "dist/app.go", "vendor/app.go", ".cache/app.go", "testdata/app.go"} {
		write(t, root, ignored, "package app\n// internal\n")
	}
	write(t, root, "client.go", "// Code generated by codegen. DO NOT EDIT.\npackage app\n// internal\n")
	write(t, root, "scaffold.go", "// metadata\n\n//gofastr:generated\npackage app\n// internal\n")
	if got := lint(t, root); len(got) != 0 {
		t.Fatalf("at the production limits: %v", got)
	}
	for _, tc := range []struct{ name, extra, problem string }{
		{"inline", "var n = 1 // local\n", "internal comment"},
		{"private", "// local\nfunc run() {}\n", "internal comment"},
		{"private field", "type Item struct {\n// private\nid int\n}\n", "internal comment"},
		{"private method", "type Writer interface {\n// private\nwrite()\n}\n", "internal comment"},
		{"private type", "type state struct {\n// local\nID int\n}\n", "internal comment"},
		{"private variable", "var local struct {\n// local\nID int\n}\n", "internal comment"},
		{"private generic", "type Box[T any] struct{}\ntype Item struct { local Box[struct {\n// local\nID int\n}] }\n", "internal comment"},
		{"private container", "type Item struct { state struct {\n// local\nID int\n} }\n", "internal comment"},
		{"nested docs", "type Item struct { State struct {\n// ID identifies the item.\n// More.\n// And more.\nID int\n} }\n", "doc comment lines (3 > 2)"},
		{"trailing field", "type Item struct {\nID int // inline\n}\n", "internal comment"},
		{"field docs", "type Item struct {\n// ID identifies an item.\n// More.\n// And more.\nID int\n}\n", "doc comment lines (3 > 2)"},
		{"method docs", "type Writer interface {\n// Write saves data.\n// More.\n// And more.\nWrite()\n}\n", "doc comment lines (3 > 2)"},
		{"block", "func run() { /* line one\nline two */ }\n", "internal comment lines (2 > 0)"},
		{"doc", "// Open connects.\n// It takes time.\n// It retries.\nfunc Open() {}\n", "doc comment lines (3 > 2)"},
		{"syntax", "func (\n", "app.go"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, root, "app.go", source+"\n"+tc.extra)
			got := strings.Join(lint(t, root), "\n")
			if !strings.Contains(got, tc.problem) || !strings.Contains(got, "app.go:") {
				t.Errorf("missing diagnosis for %s: %s", tc.name, got)
			}
			if tc.name != "syntax" && !strings.Contains(got, "Go comment lines") {
				t.Errorf("missing total comment limit: %s", got)
			}
		})
	}
}

func TestSourceCommentLimits(t *testing.T) {
	root := t.TempDir()
	coverExample(t, root, "web", "web/quiet")
	const rules = `primitive: web
summary: Draws the pages.
code: [web/, "*.ts"]
invariants:
  - id: quiet
    rule: Rules live in the registry.
    enforced_by:
      - max_source_comment_lines: 3
      - max_source_test_comment_lines: 1
`
	write(t, root, "primitives/web/primitive.yml", rules)
	for name, body := range map[string]string{
		"web/app.ts":              "// eslint-disable-next-line no-console -- a tool reads this\nconst url = \"http://example.test/a\"; // one\n/* two\n   three */\nconst slashes = /\\/\\//;\n/// <reference types=\"node\" />\nconst pure = /*#__PURE__*/ make();\n/* eslint-disable\n\n * no-console\n */\n/* eslint curly: \"warn\" */\n/* global window */\n",
		"root.ts":                 "export {};\n",
		"web/bom.ts":              "\ufeff// Code generated by a tool. DO NOT EDIT.\n// ignored\nexport {};\n",
		"web/app.test.ts":         "// one\ntest('draws', () => {});\n",
		"web/types.ts":            "/* eslint-disable */\n/**\n * This file was automatically generated.\n * DO NOT MODIFY IT BY HAND.\n */\nexport type A = 1; // ignored\n",
		"web/tool.py":             "#!/usr/bin/env python\n# type: ignore\nname = \"# not a comment\"\n",
		"web/app.go":              "package web\n\n// Go has limits of its own.\n",
		"web/node_modules/dep.ts": "// ignored\n",
		"web/dist/app.js":         "// ignored\n",
		"web/.cache/app.ts":       "// ignored\n",
		"other/app.ts":            "// another owner\n",
	} {
		write(t, root, name, body)
	}
	if got := lint(t, root); len(got) != 0 {
		t.Fatalf("at both limits: %v", got)
	}
	for _, tc := range []struct{ name, file, body, problem string }{
		{"trailing", "web/more.ts", "export const a = 1; // more\n", "comment lines in source files (4 > 3), starting at web/app.ts:2"},
		{"python", "web/more.py", "# why\n", "comment lines in source files (4 > 3)"},
		{"root file", "main.ts", "// more\n", "comment lines in source files (4 > 3)"},
		{"after a directive", "web/more.ts", "/* eslint-disable\n no-console\n*/ // tail\n/* eslint-enable */ // more\n", "comment lines in source files (5 > 3)"},
		{"directive after prose", "web/more.ts", "/* note */ /* eslint-disable\nno-console\n*/", "comment lines in source files (4 > 3)"},
		{"prose continuation", "web/more.ts", "/* note\n * @ts-ignore here\n /* eslint-disable\n*/", "comment lines in source files (7 > 3)"},
		{"late shebang", "web/more.py", "#!/usr/bin/python\n#! note", "comment lines in source files (4 > 3)"},
		{"blank lines in a block", "web/more.ts", "/* more\r\n\t\r\n*/\r\n", "comment lines in source files (5 > 3)"},
		{"prose that names a tool", "web/more.ts", "// global state lives here\n", "comment lines in source files (4 > 3)"},
		{"prose that reads like a generated header", "web/more.ts", "// Tokens are generated per request; do not cache them.\nexport {};\n", "comment lines in source files (4 > 3)"},
		{"marker after code", "web/more.ts", "export {};\n// generated, do not edit\n", "comment lines in source files (4 > 3)"},
		{"test", "web/more.spec.tsx", "/* more */\n", "comment lines in test files (2 > 1), starting at web/app.test.ts:1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, root, tc.file, tc.body)
			defer os.Remove(filepath.Join(root, filepath.FromSlash(tc.file)))
			if got := strings.Join(lint(t, root), "\n"); !strings.Contains(got, tc.problem) {
				t.Errorf("missing %q in %s", tc.problem, got)
			}
		})
	}
	write(t, root, "primitives/web/primitive.yml", strings.Replace(rules, "lines: 3", "lines: -1", 1))
	if got := lint(t, root); len(got) != 1 {
		t.Errorf("a limit that is no count is one finding: %v", got)
	}
	write(t, root, "primitives/web/primitive.yml", rules)
	write(t, root, ConfigFile, projectSettings("strict: false\ndirective_prefixes: ['/* ALLOW']"))
	write(t, root, "web/nested.rs", "/* ALLOW /* inner */ still-in-block\n*/")
	if got := strings.Join(lint(t, root), "\n"); got != "" {
		t.Errorf("nested Rust directive: %s", got)
	}
	os.Remove(filepath.Join(root, "web/nested.rs"))
	write(t, root, "primitives/northstars/quiet.yml", `northstar: quiet
summary: Keep rules out of comments.
when: [writing]
covers: [web]
invariants:
  - id: no-comments
    rule: Source carries no comments.
    enforced_by:
      - max_source_comment_lines: 1
decisions:
  - id: registry-first
    date: 2026-12-28
    status: accepted
    decision: A rule goes in the registry.
    rejected:
      - option: A comment beside the code.
        why: Nothing checks a comment.
`)
	if got := strings.Join(lint(t, root), "\n"); !strings.Contains(got, "name none") {
		t.Errorf("a north star limit without owned_source must say what it counts: %s", got)
	}
	write(t, root, "cmd/main.go", "package main\n")
	write(t, root, ConfigFile, projectSettings("strict: false\nowned_source: [web, other, cmd]\ndirective_prefixes: ['// another']"))
	got := strings.Join(lint(t, root), "\n")
	if !strings.Contains(got, "quiet.yml:9: too many comment lines in source files (3 > 1)") || strings.Contains(got, "name none") || strings.Contains(got, "cannot scan") {
		t.Errorf("a north star counts every owned_source root, a root of Go alone too, and skips configured directives: %s", got)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "out")); err != nil {
		t.Fatal(err)
	}
	write(t, root, ConfigFile, projectSettings("strict: false\nowned_source: [web, other, out]\ndirective_prefixes: ['// another']"))
	if got := strings.Join(lint(t, root), "\n"); !strings.Contains(got, `quiet.yml:9: cannot scan owned_source "out"`) {
		t.Errorf("a root that cannot be read is a finding of the limit: %s", got)
	}
	write(t, root, ConfigFile, projectSettings("strict: false\nowned_source: [web, other]\ndirective_prefixes: ['// another']"))
	stopHookRunsSourceLimits(t, root)
}

func stopHookRunsSourceLimits(t *testing.T, root string) {
	t.Helper()
	write(t, root, "web/more.ts", "// more\n")
	c, _, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	got := fmt.Sprint(c.LintProse([]string{"web/more.ts"}))
	if !strings.Contains(got, "(4 > 3)") || !strings.Contains(got, "(4 > 1)") || len(c.LintProse([]string{"docs/web.md"})) != 0 {
		t.Errorf("a changed source file runs the source limits alone: %s", got)
	}
	notes, _, err := LoadWithOptions(root, Options{Languages: []LanguageAdapter{notesTestAdapter{}}})
	if err != nil {
		t.Fatal(err)
	}
	defer notes.Close()
	if got := fmt.Sprint(notes.LintProse([]string{"web/notes.md"})); !strings.Contains(got, "(4 > 3)") {
		t.Errorf("a changed file that a custom adapter reads runs the source limits, whatever its suffix: %s", got)
	}
}

type notesTestAdapter struct{ sqlTestAdapter }

func (notesTestAdapter) Extensions() []string { return []string{".md"} }

func TestExportedAnonymousTypeDocs(t *testing.T) {
	const prelude = "package app\ntype Box[T any] struct{ Value T }\ntype Pair[K, V any] struct{ First K; Second V }\n"
	for _, tc := range []struct{ name, decl string }{
		{"variable", "var Options struct {\n%sAddr string\n}"},
		{"inferred", "var Defaults = &struct {\n%sAddr string\n}{}"},
		{"generic", "type Config struct { Item Box[struct {\n%sName string\n}] }"},
		{"multiple arguments", "type Config struct { Item Pair[int, interface {\n%sName() string\n}] }"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := commentLimitFixture(t)
			write(t, root, "app.go", prelude+fmt.Sprintf(tc.decl, "// One.\n// Two.\n"))
			if got := lint(t, root); len(got) != 0 {
				t.Fatalf("public documentation counted as internal: %v", got)
			}
			write(t, root, "app.go", prelude+fmt.Sprintf(tc.decl, "// One.\n// Two.\n// Three.\n"))
			if got := lint(t, root); len(got) != 1 || !strings.Contains(got[0], "doc comment lines (3 > 2)") {
				t.Errorf("doc limit missed: %v", got)
			}
		})
	}
}

func TestDiffRulesPreservesDecisionReasons(t *testing.T) {
	for _, rel := range []string{"primitives/store/primitive.yml", "primitives/northstars/tooling.yml"} {
		before := validPrimitive
		if strings.Contains(rel, "northstars") {
			before = "northstar: tooling\nsummary: Tooling.\nwhen: [tools]\ncovers: [store]\n" + before[strings.Index(before, "decisions:\n"):]
		}
		for _, tc := range []struct {
			name, old, replacement string
			want                   bool
		}{
			{"changed revisit condition", "Reads outnumber writes.", "Writes outnumber reads.", true},
			{"changed rejected reason", "It was slow.", "It was fast.", true},
			{"added alternative", "    revisit_if:", "      - option: Another way.\n        why: More work.\n    revisit_if:", false},
			{"added first revisit condition", "    revisit_if: Reads outnumber writes.\n", "", false},
		} {
			t.Run(rel+"/"+tc.name, func(t *testing.T) {
				after := strings.Replace(before, tc.old, tc.replacement, 1)
				prev, next := before, after
				if tc.name == "added first revisit condition" {
					prev, next = after, before
				}
				assertDecisionDiff(t, rel, prev, next, tc.want)
			})
		}
	}
}

func assertDecisionDiff(t *testing.T, rel, before, after string, want bool) {
	t.Helper()
	got := DiffRules(rel, []byte(before), []byte(after))
	if !want && len(got) != 0 {
		t.Fatalf("additive decision change reported: %+v", got)
	}
	if want && (len(got) != 1 || got[0].Kind != "decision" || got[0].ID != "new-way" || got[0].Change != "edited") {
		t.Fatalf("existing decision reason change not reported: %+v", got)
	}
}

func TestLintTestFilenamePolicy(t *testing.T) {
	for _, tc := range []struct {
		name, prefix string
		wantMissing  bool
	}{
		{".hidden_test.go", "", true},
		{"_hidden_test.go", "", true},
		{"order_windows_test.go", "", false},
		{"order_test.go", "//go:build specialguard\n\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := fixture(t, validPrimitive)
			body, err := os.ReadFile(filepath.Join(root, "pkg/store/store_test.go"))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(root, "pkg/store/store_test.go")); err != nil {
				t.Fatal(err)
			}
			write(t, root, "pkg/store/"+tc.name, tc.prefix+string(body))
			// Keep the twin site valid independently of the enforcing filename.
			write(t, root, "pkg/store/store_test.go", "package store\n")
			findings := lint(t, root)
			missing := slices.ContainsFunc(findings, func(f string) bool {
				return strings.Contains(f, "test TestOrder does not exist")
			})
			if missing != tc.wantMissing {
				t.Fatalf("filename %s: missing=%t, want %t; findings: %v", tc.name, missing, tc.wantMissing, findings)
			}
		})
	}
}

func TestAgentsLineLimit(t *testing.T) {
	root := fixture(t, strings.Replace(validPrimitive, "contract: RULE1", "max_agents_lines: 2", 1))
	write(t, root, ConfigFile, projectSettings("strict: false"))
	if got := strings.Join(lint(t, root), "\n"); !strings.Contains(got, "AGENTS.md") {
		t.Fatalf("a configured guide is required: %s", got)
	}
	for _, suffix := range []string{"", "\r\n"} {
		write(t, root, "AGENTS.md", "first\r\nsecond"+suffix)
		if got := lint(t, root); len(got) != 0 {
			t.Fatal(got)
		}
	}
	write(t, root, "AGENTS.md", "first\nsecond\nthird")
	if got := strings.Join(lint(t, root), "\n"); !strings.Contains(got, "3 lines") {
		t.Fatalf("missing line limit: %s", got)
	}
}

func TestProseLimits(t *testing.T) {
	root := t.TempDir()
	write(t, root, "primitives/app/primitive.yml", `primitive: app
summary: Handles requests.
code: ["*.go"]
invariants:
  - id: short-guide
    rule: Keep rules in the registry.
    enforced_by:
      - max_markdown_files: 1
      - max_go_comment_percent: 20
`)
	write(t, root, "main.go", "package main\n\n// Go docs.\nfunc main() {}\n")
	write(t, root, "sub/app_test.go", "//go:build linux\npackage sub\n")
	coverExample(t, root, "app", "app/short-guide")
	for _, dir := range []string{".claude", "_work", "testdata", "vendor", "node_modules", "dist"} {
		write(t, root, dir+"/file.md", "notes")
		write(t, root, dir+"/file.go", "// ignored\n")
	}
	write(t, root, "code.gen.go", "// Code generated by a tool. DO NOT EDIT.\n// ignored\n")
	if got := lint(t, root); len(got) != 0 {
		t.Fatalf("exactly at both limits: %v", got)
	}
	for _, text := range []string{
		"package main\nconst example = `\n// Code generated by a tool. DO NOT EDIT.\npackage output\n`",
		"package main\n//gofastr:generated",
		"/*\n// Code generated by a tool. DO NOT EDIT.\n*/\npackage main",
	} {
		write(t, root, "example.go", text+"\n"+strings.Repeat("// prose\n", 10))
		if got := strings.Join(lint(t, root), "\n"); !strings.Contains(got, "over 20%") {
			t.Errorf("a marker outside the header exempted %q: %s", text, got)
		}
	}
	write(t, root, "example.go", "/* license */\n//gofastr:generated\npackage main\n// ignored\n")
	write(t, root, "sub/rationale.MD", "extra\n")
	write(t, root, "sub/why.go", "package sub\n// history\n")
	got := strings.Join(lint(t, root), "\n")
	for _, want := range []string{"2 Markdown files", "2/7", "20%", "primitives/"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
}
