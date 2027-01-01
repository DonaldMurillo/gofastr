package primitives

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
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
		{"no code", "code:\n  - pkg/store/\n", "", "missing code: a primitive owns at least one path"},
		{"imports without from", "    from: [pkg/store]\n", "", "missing from: name the packages the ban applies to"},
		{"analyzer outside its root", "analyzer: orderly", "analyzer: ../orderly", `analyzer "../orderly" must be a package relative to internal/analyzers`},
		{"parity of a missing file", "contract: RULE1", "check: file_parity(pkg/gone.go == pkg/store/store.go)", `check file_parity: "pkg/gone.go" is not a file`},
		{"parity with a missing file", "contract: RULE1", "check: file_parity(pkg/store/store.go == pkg/gone.go)", `check file_parity: "pkg/gone.go" is not a file`},
		{"parity of files that differ", "contract: RULE1", "check: file_parity(pkg/store/store.go == pkg/heavy/heavy.go)", "check file_parity failed: pkg/store/store.go and pkg/heavy/heavy.go differ in content"},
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
		{"a primitive at the registry root", "primitives/primitive.yml", "primitive: root\nsummary: Sits too high.\n", "sits at the registry root"},
		{"a list where a primitive belongs", "primitives/listy/primitive.yml", "- primitive: listy\n", "primitive must be a mapping"},
		{"an empty summary", "primitives/blank/primitive.yml", "primitive: blank\nsummary: ''\ncode:\n  - docs/store.md\n", "summary is empty"},
		{"an obligation that is no mapping", "primitives/bad/primitive.yml", "primitive: bad\nobligations:\n  - nope\n", "obligations entry must be a mapping"},
		{"an import rule that is no mapping", "primitives/bad/primitive.yml", "primitive: bad\nimports:\n  - nope\n", "imports entry must be a mapping"},
		{"a twin that is no mapping", "primitives/bad/primitive.yml", "primitive: bad\ntwins:\n  - nope\n", "twins entry must be a mapping"},
		{"a site that is no mapping", "primitives/bad/primitive.yml", "primitive: bad\ntwins:\n  - job: Sorting\n    sites:\n      - nope\n", "primitive.yml:5: site must be a mapping"},
		{"an invariant that is no mapping", "primitives/bad/primitive.yml", "primitive: bad\ninvariants:\n  - nope\n", "primitive.yml:3: invariant must be a mapping"},
		{"an enforcer that is no mapping", "primitives/bad/primitive.yml", "primitive: bad\ninvariants:\n  - id: x\n    enforced_by:\n      - nope\n", "enforced_by entry must be a mapping"},
		{"a decision that is no mapping", "primitives/bad/primitive.yml", "primitive: bad\ndecisions:\n  - nope\n", "primitive.yml:3: decision must be a mapping"},
		{"a rejected option that is no mapping", "primitives/bad/primitive.yml", "primitive: bad\ndecisions:\n  - id: x\n    rejected:\n      - nope\n", "rejected entry must be a mapping"},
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

func TestParseCheckArgs(t *testing.T) {
	for _, tc := range []struct {
		args string
		want CheckOptions
		ok   bool
	}{
		{"", CheckOptions{}, true},
		{"--strict --json", CheckOptions{Strict: true, AsJSON: true}, true},
		{"--staged", CheckOptions{Staged: true}, true},
		{"--base main --strict", CheckOptions{Base: "main", Strict: true}, true},
		{"--base=main", CheckOptions{Base: "main"}, true},
		{"--range a...b", CheckOptions{DiffSpec: "a...b"}, true},
		{"--range=a...b --json", CheckOptions{DiffSpec: "a...b", AsJSON: true}, true},
		{"--staged --base main", CheckOptions{}, false},
		{"--base a --range b...c", CheckOptions{}, false},
		{"--strict --strict", CheckOptions{}, false},
		{"--json --json", CheckOptions{}, false},
		{"--base", CheckOptions{}, false},
		{"--base --json", CheckOptions{}, false},
		{"--base=", CheckOptions{}, false},
		{"--range=-x", CheckOptions{}, false},
		{"lint", CheckOptions{}, false},
	} {
		if got, ok := ParseCheckArgs(strings.Fields(tc.args)); got != tc.want || ok != tc.ok {
			t.Errorf("check %q = %+v, %t", tc.args, got, ok)
		}
	}
	for _, tc := range []struct {
		args string
		want bool
	}{{"hook", true}, {"stop now", true}, {"", false}, {"check hook", false}} {
		if IsAgentCommand(strings.Fields(tc.args)) != tc.want {
			t.Errorf("agent command %q != %t", tc.args, tc.want)
		}
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("closed") }

func hookOutputs(t *testing.T, event HookEvent) [4]string {
	t.Helper()
	var got [4]string
	for i, text := range []string{"ctx", ""} {
		var hook, stop strings.Builder
		if WriteHookOutput(&hook, event, text) != 0 || WriteStopOutput(&stop, event, strings.Replace(text, "ctx", "why", 1)) != 0 {
			t.Errorf("writing %q for %+v failed", text, event)
		}
		got[i], got[i+2] = hook.String(), stop.String()
	}
	if WriteHookOutput(brokenWriter{}, event, "ctx") != 2 || WriteStopOutput(brokenWriter{}, event, "why") != 2 {
		t.Errorf("a failed write for %+v did not exit 2", event)
	}
	return got
}

func TestHookEventsAndOutput(t *testing.T) {
	claude := [4]string{"{\"hookSpecificOutput\":{\"additionalContext\":\"ctx\",\"hookEventName\":\"Stop\"}}\n", "", "{\"decision\":\"block\",\"reason\":\"why\"}\n", ""}
	agy := [4]string{"{\"injectSteps\":[{\"systemMessage\":{\"systemMessage\":\"ctx\"}}]}\n", "{}\n", "{\"decision\":\"continue\",\"reason\":\"why\"}\n", "{}\n"}
	for _, tc := range []struct {
		in, session string
		skip        bool
		out         [4]string
	}{
		{`{"hook_event_name":"Stop","session_id":"s1"}`, "s1", false, claude},
		{`{"hook_event_name":"Stop","stop_hook_active":true}`, "", true, claude},
		{`{"hook_event_name":"Stop","terminationReason":"ERROR","fullyIdle":false}`, "", false, claude},
		{`{"hookEventName":"Stop","conversationId":"c1"}`, "c1", false, agy},
		{`{"conversationId":"c1","continuationActive":true}`, "c1", true, agy},
		{`{"conversationId":"c1","fullyIdle":false}`, "c1", true, agy},
		{`{"conversationId":"c1","fullyIdle":true,"terminationReason":"NO_TOOL_CALL"}`, "c1", false, agy},
		{`{"hookEventName":"Stop","terminationReason":"ERROR"}`, "", true, agy},
	} {
		event, err := ReadHookEvent(strings.NewReader(tc.in))
		if err != nil || event.SessionID() != tc.session || event.SkipStop() != tc.skip {
			t.Errorf("%s: session %q, skip %t, err %v", tc.in, event.SessionID(), event.SkipStop(), err)
		}
		if got := hookOutputs(t, event); got != tc.out {
			t.Errorf("%s wrote %q", tc.in, got)
		}
	}
	if _, err := ReadHookEvent(strings.NewReader("{")); err == nil {
		t.Error("a truncated hook event was accepted")
	}
	if got := hookOutputs(t, HookEvent{Session: "s1"})[0]; !strings.Contains(got, `"hookEventName":""`) {
		t.Errorf("an unnamed event wrote %q", got)
	}
	if got := StopBlock([]string{"a.go: bad", "b.go: worse"}); !strings.HasSuffix(got, "finish.\n\na.go: bad\nb.go: worse") {
		t.Errorf("stop block = %q", got)
	}
}

func TestCopyModuleFiles(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	read := func(name string) string {
		data, _ := os.ReadFile(filepath.Join(dst, name))
		return string(data)
	}
	if err := CopyModuleFiles(src, dst); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a project without go.mod: %v", err)
	}
	write(t, src, "go.mod", "module example.test/m\n")
	if err := CopyModuleFiles(src, dst); err != nil || read("go.mod") != "module example.test/m\n" || read("go.sum") != "" {
		t.Fatalf("without go.sum: %v, go.mod %q, go.sum %q", err, read("go.mod"), read("go.sum"))
	}
	write(t, src, "go.sum", "example.test/dep v1.0.0 h1:abc\n")
	if err := CopyModuleFiles(src, dst); err != nil || read("go.sum") != "example.test/dep v1.0.0 h1:abc\n" {
		t.Errorf("with go.sum: %v, %q", err, read("go.sum"))
	}
	if CopyModuleFiles(filepath.Join(src, "missing"), dst) == nil || CopyModuleFiles(src, filepath.Join(dst, "missing")) == nil {
		t.Error("a missing project or target directory was accepted")
	}
	for _, msg := range []string{"missing go.sum entry for module", "updates to go.mod needed", "example.test/dep is replaced but not required"} {
		if !MissingDependencies(msg) || MissingDependencies("undefined: store.Open") {
			t.Errorf("%q was not told apart from a compile error", msg)
		}
	}
}

func gitRepo(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(root))
	git(t, root, "init", "-q")
	return root
}

func git(t *testing.T, root string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func wantErrText(t *testing.T, name string, err error, want string) {
	t.Helper()
	if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
		t.Errorf("%s: error %v, want %q", name, err, want)
	}
}

func nestedProject(t *testing.T) (top, project, deep string) {
	t.Helper()
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	deep = filepath.Join("project", "deep", "dir")
	write(t, top, ".git", "gitdir: elsewhere\n")
	write(t, top, filepath.Join(deep, "keep.txt"), "")
	return top, filepath.Join(top, "project"), deep
}

func TestFindRootNeedsRulesBesideAProjectFile(t *testing.T) {
	top, project, deep := nestedProject(t)
	t.Chdir(filepath.Join(top, deep))
	for _, step := range []struct {
		file, body string
		found      bool
	}{
		{"primitives/store/notes.txt", "", false},
		{NeutralConfigFile, "strict: false\n", true},
		{"primitives/types.go", "package primitives\n", false},
		{"primitives/store/primitive.yml", "primitive: store\n", true},
	} {
		write(t, project, step.file, step.body)
		got, err := FindRoot()
		if step.found && (err != nil || got != project) || !step.found && !errors.Is(err, ErrNoRegistry) {
			t.Errorf("after adding %s: %q, %v", step.file, got, err)
		}
	}
	if _, _, err := CommandRoot([]string{"check", "--bogus"}); !errors.Is(err, ErrCheckUsage) {
		t.Errorf("bad check flags: %v", err)
	}
}

func TestCommandRootKeepsTheCallersSpellingWhereGitIsNotAsked(t *testing.T) {
	top, project, deep := nestedProject(t)
	write(t, project, NeutralConfigFile, "strict: false\n")
	write(t, project, "primitives/store/primitive.yml", "primitive: store\n")
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(top, alias); err != nil {
		t.Skip(err)
	}
	t.Chdir(filepath.Join(alias, deep))
	for _, tc := range []struct{ args, want string }{
		{"about work", project}, {"check --json", project}, {"prove", filepath.Join(alias, "project")}, {"stop", filepath.Join(alias, "project")},
	} {
		if got, tree, err := CommandRoot(strings.Fields(tc.args)); got != tc.want || tree != "" || err != nil {
			t.Errorf("%s runs in %q (tree %q, %v), want %q", tc.args, got, tree, err, tc.want)
		}
	}
	for _, tc := range []struct{ arg, want string }{
		{filepath.Join(alias, deep), filepath.Join(top, deep)},
		{filepath.Join(alias, deep, "new", "file.go"), filepath.Join(top, deep, "new", "file.go")},
	} {
		if got, err := CallerPath(tc.arg); got != tc.want || err != nil {
			t.Errorf("CallerPath(%s) = %q, %v", tc.arg, got, err)
		}
	}
}

func TestHasProjectRules(t *testing.T) {
	dir := t.TempDir()
	for _, step := range []struct {
		project, file, wantErr string
		want                   bool
	}{
		{"app", "README.md", "", false},
		{"app", "primitives/notes.md", "", false},
		{"app", "primitives/northstars/security.yml", "", true},
		{"broken", "primitives", "must be a directory", false},
	} {
		write(t, dir, step.project+"/"+step.file, "")
		root, err := os.OpenRoot(filepath.Join(dir, step.project))
		if err != nil {
			t.Fatal(err)
		}
		got, err := HasProjectRules(root)
		root.Close()
		wantErrText(t, step.file, err, step.wantErr)
		if got != step.want {
			t.Errorf("after adding %s: rules = %t", step.file, got)
		}
	}
}

func TestInstallHook(t *testing.T) {
	root := gitRepo(t)
	hook, hooks := filepath.Join(root, ".git", "hooks", "pre-commit"), filepath.Join(root, ".git", "hooks")
	drop := func(names ...string) {
		for _, name := range names {
			if err := os.RemoveAll(filepath.Join(root, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	const tool = "module example.test/m\n\ntool " + ToolPath + "\n"
	const script = "#!/bin/sh\nexec gofastr primitives check --staged\n"
	for _, step := range []struct {
		name          string
		prep          func()
		wantErr, want string
	}{
		{"no project file", func() {}, "go.mod", ""},
		{"go.mod without the tool", func() { write(t, root, "go.mod", "module example.test/m\n") }, "must declare tool", ""},
		{"first install", func() { write(t, root, "go.mod", tool) }, "", script},
		{"second install", func() {}, "", script},
		{"another hook", func() { write(t, root, ".git/hooks/pre-commit", "#!/bin/sh\nexit 0\n") }, "keeping the existing", "#!/bin/sh\nexit 0\n"},
		{"hook that is not executable", func() { drop(".git/hooks/pre-commit"); write(t, root, ".git/hooks/pre-commit", script) }, "keeping the existing", script},
		{"hook of the same size", func() {
			drop(".git/hooks/pre-commit")
			if err := os.WriteFile(hook, []byte(strings.ToUpper(script)), 0o755); err != nil {
				t.Fatal(err)
			}
		}, "keeping the existing", strings.ToUpper(script)},
		{"configured hooks path", func() { drop(".git/hooks/pre-commit"); git(t, root, "config", "core.hooksPath", "elsewhere") }, "core.hooksPath", ""},
		{"hooks is a file", func() {
			git(t, root, "config", "--unset", "core.hooksPath")
			drop(".git/hooks")
			write(t, root, ".git/hooks", "")
		}, "must be a directory", ""},
		{"no hooks directory", func() { drop(".git/hooks") }, "", script},
		{"settings typo", func() { drop(".git/hooks/pre-commit"); write(t, root, ConfigFile, projectSettings("typo: true")) }, "invalid " + ConfigFile, ""},
		{"settings command", func() { write(t, root, ConfigFile, projectSettings("tool_command: ./bin/rules")) }, "", "#!/bin/sh\nexec ./bin/rules check --staged\n"},
		{"neutral typo", func() {
			drop(".git/hooks/pre-commit", ConfigFile, "go.mod")
			write(t, root, NeutralConfigFile, "typo: true\n")
		}, "invalid " + NeutralConfigFile, ""},
		{"neutral project", func() { write(t, root, NeutralConfigFile, "strict: false\n") }, "", "#!/bin/sh\nexec primitives check --staged\n"},
		{"not a checkout", func() { drop(".git") }, "main checkout", ""},
	} {
		step.prep()
		wantErrText(t, step.name, InstallHook(root), step.wantErr)
		if got, _ := os.ReadFile(hook); string(got) != step.want {
			t.Errorf("%s: hook is %q, want %q", step.name, got, step.want)
		}
	}
	if _, err := os.Stat(hooks); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("hooks directory outside a checkout: %v", err)
	}
}

func TestHookCommand(t *testing.T) {
	root := gitRepo(t)
	write(t, root, "it's here/go.mod", "module example.test/m\n")
	write(t, root, "neutral/"+NeutralConfigFile, "tool_command: mytool run\n")
	write(t, root, "settings/"+ConfigFile, projectSettings("tool_command: ./bin/rules"))
	write(t, root, "badneutral/"+NeutralConfigFile, "typo: true\n")
	write(t, root, "badsettings/"+ConfigFile, projectSettings("typo: true"))
	write(t, root, "badsettings/go.mod", "module example.test/m\n")
	for _, tc := range []struct{ dir, want string }{
		{"", "primitives check --staged"},
		{"it's here", `(cd './it'\''s here' && gofastr primitives check --staged)`},
		{"neutral", "(cd './neutral' && mytool run check --staged)"},
		{"settings", "(cd './settings' && ./bin/rules check --staged)"},
		{"badneutral", "(cd './badneutral' && primitives check --staged)"},
		{"badsettings", "(cd './badsettings' && gofastr primitives check --staged)"},
		{"missing", "primitives check --staged"},
	} {
		if got := HookCommand(filepath.Join(root, tc.dir)); got != tc.want {
			t.Errorf("hook command in %q = %s, want %s", tc.dir, got, tc.want)
		}
	}
}

func stagedApp(t *testing.T) (root, app string) {
	t.Helper()
	root = gitRepo(t)
	app = filepath.Join(root, "app")
	write(t, app, "go.mod", "module example.test/app\n")
	write(t, app, "primitives/store/primitive.yml", "primitive: store\n")
	write(t, app, "tool/go.mod", "module example.test/tool\n")
	write(t, app, "tool/primitives/types.go", "package primitives\n")
	t.Chdir(filepath.Join(app, "tool"))
	return root, app
}

func TestStagedProjectRoot(t *testing.T) {
	root, app := stagedApp(t)
	staged := []string{"check", "--staged"}
	git(t, root, "add", "app/tool")
	_, _, err := CommandRoot(staged)
	wantErrText(t, "a staged Go package named primitives", err, "no staged go.mod")
	git(t, root, "add", ".")
	dir, tree, err := CommandRoot(staged)
	if err != nil || dir != app || tree != git(t, root, "write-tree") {
		t.Fatalf("staged project = %q at tree %q, %v", dir, tree, err)
	}
	if top, sub, err := CheckoutPaths(filepath.Join(app, "tool")); top != root || sub != filepath.Join(app, "tool") || err != nil {
		t.Errorf("checkout paths = %q, %q, %v", top, sub, err)
	}
	if err := os.Remove(filepath.Join(app, "go.mod")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("tool/go.mod", filepath.Join(app, "go.mod")); err != nil {
		t.Skip(err)
	}
	git(t, root, "add", ".")
	_, _, err = CommandRoot(staged)
	wantErrText(t, "a staged go.mod link", err, "staged go.mod: expected a regular file")
}

func TestStagedTreeOutsideACheckout(t *testing.T) {
	plain := gitRepo(t)
	if err := os.RemoveAll(filepath.Join(plain, ".git")); err != nil {
		t.Fatal(err)
	}
	t.Chdir(plain)
	_, _, err := CommandRoot([]string{"check", "--staged"})
	wantErrText(t, "staged check", err, "locate checkout")
	_, err = IndexTree(plain)
	wantErrText(t, "index tree", err, "resolve commit index")
	_, err = indexEntries(plain, "HEAD", nil)
	wantErrText(t, "staged entries", err, "read staged entries")
	_, _, err = PinIndex(plain, "HEAD")
	wantErrText(t, "pinned index", err, "pin staged project")
	wantErrText(t, "export", ExportIndex(plain, "HEAD", plain), "read staged entries")
}

func TestExportIndexWritesTheStagedProject(t *testing.T) {
	root, app := stagedApp(t)
	linked := os.Symlink("store/primitive.yml", filepath.Join(app, "primitives", "alias.yml")) == nil
	git(t, root, "add", ".")
	write(t, app, "go.mod", "module example.test/unstaged\n")
	tree, err := IndexTree(app)
	if err != nil {
		t.Fatal(err)
	}
	index, cleanup, err := PinIndex(app, tree)
	if err != nil {
		t.Fatal(err)
	}
	list := exec.Command("git", "-C", root, "ls-files")
	list.Env = append(list.Environ(), "GIT_INDEX_FILE="+index)
	if out, err := list.Output(); err != nil || !strings.Contains(string(out), "app/primitives/store/primitive.yml") {
		t.Errorf("pinned index lists %q, %v", out, err)
	}
	cleanup()
	if _, err := os.Stat(index); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("cleanup kept the pinned index: %v", err)
	}
	dst := t.TempDir()
	if err := ExportIndex(app, tree, dst, "go.mod", Dir); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, want string }{
		{"go.mod", "module example.test/app\n"}, {"primitives/store/primitive.yml", "primitive: store\n"},
	} {
		if got, err := os.ReadFile(filepath.Join(dst, tc.name)); string(got) != tc.want || err != nil {
			t.Errorf("exported %s = %q, %v", tc.name, got, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dst, "tool")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a path that was not asked for was exported: %v", err)
	}
	if target, err := os.Readlink(filepath.Join(dst, "primitives", "alias.yml")); linked && (target != "store/primitive.yml" || err != nil) {
		t.Errorf("exported link points at %q, %v", target, err)
	}
	wantErrText(t, "export over an existing copy", ExportIndex(app, tree, dst, "go.mod"), "staged go.mod")
	wantErrText(t, "export into a missing directory", ExportIndex(app, tree, filepath.Join(dst, "missing"), "go.mod"), "missing")
}

func TestParseIndexEntries(t *testing.T) {
	got, err := ParseIndexEntries([]byte("100644 blob aaa\tgo.mod\x00160000 commit bbb\tvendor/sub\x00120000 blob ccc\tlink\x00"))
	if want := []IndexEntry{{"100644", "aaa", "go.mod"}, {"120000", "ccc", "link"}}; err != nil || !slices.Equal(got, want) {
		t.Errorf("entries = %v, %v", got, err)
	}
	for _, bad := range []string{"100644 blob\tgo.mod", "100644 blob aaa\t../escape", "100644 blob aaa"} {
		_, err := ParseIndexEntries([]byte(bad))
		wantErrText(t, bad, err, "invalid commit-tree entry")
	}
}

func TestExportIndexBlobsRefusesAMalformedStream(t *testing.T) {
	for _, tc := range []struct{ name, stream, want string }{
		{"dir/file.txt", "", "EOF"},
		{"dir/file.txt", "bbb blob 2\nhi\n", "invalid staged blob header"},
		{"dir/file.txt", "aaa tree 2\nhi\n", "invalid staged blob header"},
		{"dir/file.txt", "aaa blob -1\n", "invalid staged blob size"},
		{"dir/file.txt", "aaa blob two\n", "invalid staged blob size"},
		{"dir/file.txt", "aaa blob 5\nhi\n", "staged dir/file.txt"},
		{"dir/file.txt", "aaa blob 2\nhi!", "invalid staged blob terminator"},
		{"dir/file.txt", "aaa blob 2\nhi", "invalid staged blob terminator"},
		{"taken/file.txt", "aaa blob 2\nhi\n", "taken"},
		{"dir/file.txt", "aaa blob 2\nhi\n", ""},
	} {
		base := t.TempDir()
		write(t, base, "taken", "a file where a directory is needed")
		dir, err := os.OpenRoot(base)
		if err != nil {
			t.Fatal(err)
		}
		err = ExportIndexBlobs(dir, bufio.NewReader(strings.NewReader(tc.stream)), []IndexEntry{{"100644", "aaa", tc.name}})
		dir.Close()
		wantErrText(t, tc.stream, err, tc.want)
		if got, _ := os.ReadFile(filepath.Join(base, "dir", "file.txt")); tc.want == "" && string(got) != "hi" {
			t.Errorf("exported blob = %q", got)
		}
	}
}

func TestExportIndexLinkWithoutSymlinkPrivilege(t *testing.T) {
	base := t.TempDir()
	dir, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	denied := func(string, string) error { return syscall.Errno(1314) }
	other := func(string, string) error { return fs.ErrPermission }
	if err := ExportIndexLink(dir, "link.md", "target.md", "linux", denied); !errors.Is(err, syscall.Errno(1314)) {
		t.Errorf("a failed link outside Windows: %v", err)
	}
	if err := ExportIndexLink(dir, "link.md", "target.md", "windows", other); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("another link failure on Windows: %v", err)
	}
	if entries, err := os.ReadDir(base); len(entries) != 0 || err != nil {
		t.Fatalf("a refused link left %v, %v", entries, err)
	}
	for _, tc := range []struct{ name, content string }{{"link.md", "target.md"}, {ConfigFile, ""}, {NeutralConfigFile, ""}} {
		if err := ExportIndexLink(dir, tc.name, "target.md", "windows", denied); err != nil {
			t.Fatal(err)
		}
		got, _ := os.ReadFile(filepath.Join(base, tc.name))
		if info, err := os.Stat(filepath.Join(base, tc.name)); err != nil || info.IsDir() != (tc.content == "") || string(got) != tc.content {
			t.Errorf("stand-in for a linked %s: content %q, %v", tc.name, got, err)
		}
	}
}

func TestLintProseChecksOnlyTheLimitsAChangeTouches(t *testing.T) {
	root := t.TempDir()
	write(t, root, "primitives/app/primitive.yml", `primitive: app
summary: Handles requests.
code: ["*.go"]
invariants:
  - id: short-guide
    rule: Keep rules in the registry.
    enforced_by:
      - max_markdown_files: 0
      - max_go_comment_percent: 10
`)
	write(t, root, "primitives/northstars/architecture.yml", strings.Replace(validNorthStar, "test: pkg/store.TestOrder", "max_agents_lines: 1", 1))
	write(t, root, "main.go", "package main\n\n// Prose.\nfunc main() {}\n")
	write(t, root, "AGENTS.md", "first\nsecond\n")
	c, _, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	const markdown, comments, guide = "Markdown files (limit 0)", "over 10%", "AGENTS.md has 2 lines (limit 1)"
	for _, tc := range []struct {
		changed string
		want    []string
	}{
		{"notes.txt Makefile", nil},
		{"docs/Guide.MD", []string{markdown}},
		{"pkg/a.go", []string{comments}},
		{"AGENTS.md pkg/a.go", []string{markdown, comments, guide}},
	} {
		got := c.LintProse(strings.Fields(tc.changed))
		text := findingStrings(got)
		if len(got) != len(tc.want) {
			t.Errorf("changing %s: %d findings %v, want %d", tc.changed, len(got), text, len(tc.want))
		}
		for _, want := range tc.want {
			if !strings.Contains(strings.Join(text, "\n"), want) {
				t.Errorf("changing %s: missing %q in %v", tc.changed, want, text)
			}
		}
	}
}

func TestRegistryAccessors(t *testing.T) {
	root := fixture(t, validPrimitive)
	write(t, root, "primitives/store/rows/primitive.yml", "primitive: store.rows\nsummary: One row.\ncode:\n  - pkg/store/store.go\n")
	write(t, root, NeutralConfigFile, "directive_prefixes: ['//mytool:']\n")
	c, findings, err := Load(root)
	if err != nil || len(findings) != 0 {
		t.Fatal(err, findings)
	}
	defer c.Close()
	for _, tc := range []struct{ parent, want string }{{"", "store"}, {"store", "store.rows"}, {"store.rows", ""}} {
		var ids []string
		for _, p := range c.Children(tc.parent) {
			ids = append(ids, p.ID)
		}
		if got := strings.Join(ids, " "); got != tc.want {
			t.Errorf("children of %q = %q, want %q", tc.parent, got, tc.want)
		}
	}
	c.DirectivePrefixes()[0], c.Languages()[0] = "//other:", nil
	if got := c.DirectivePrefixes(); !slices.Equal(got, []string{"//mytool:"}) || c.Languages()[0] == nil {
		t.Errorf("a caller changed the registry's prefixes %q or languages", got)
	}
	if !c.IsTestFile("web/app.test.ts") || !c.IsTestFile("pkg/store/store_test.go") || c.IsTestFile("pkg/store/store.go") || c.IsTestFile("docs/store.md") {
		t.Error("test files are not told apart from sources and docs")
	}
	for kind, want := range map[string]bool{KindTest: true, KindProperty: true, KindExhaustive: true, KindModel: true, KindTestFile: false, KindCheck: false} {
		if (Enforcer{Kind: kind}).IsGoTest() != want {
			t.Errorf("%s enforcer: IsGoTest != %t", kind, want)
		}
	}
}

func TestRunProofCommand(t *testing.T) {
	self := func() *exec.Cmd { return exec.Command(os.Args[0], "-test.run=^$") }
	quiet := make(chan os.Signal)
	if err := RunProofCommand(self(), quiet); err != nil {
		t.Errorf("a passing command: %v", err)
	}
	if err := RunProofCommand(exec.Command(filepath.Join(t.TempDir(), "missing")), quiet); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a command that cannot start: %v", err)
	}
	if _, ok := errors.AsType[*exec.ExitError](RunProofCommand(exec.Command(os.Args[0], "-test.no-such-flag"), quiet)); !ok {
		t.Error("a failing command did not report its exit")
	}
	sigs, stop := NotifySignals()
	defer stop()
	if proc, _ := os.FindProcess(os.Getpid()); proc.Signal(os.Interrupt) != nil {
		t.Skip("this platform cannot signal a process")
	}
	pending, unstarted := make(chan os.Signal, 1), self()
	pending <- <-sigs
	if err := RunProofCommand(unstarted, pending); !errors.Is(err, ErrProveInterrupted) || unstarted.Process != nil {
		t.Errorf("an interrupt before the start: %v, started %t", err, unstarted.Process != nil)
	}
	waiting := exec.Command("git", "hash-object", "--stdin")
	stdin, err := waiting.StdinPipe()
	if err != nil || waiting.Start() != nil {
		t.Fatal("cannot start a command that waits for input")
	}
	defer stdin.Close()
	go func() { quiet <- os.Interrupt }()
	if got, err := WaitForwarding(waiting, quiet); got != os.Interrupt || err == nil || waiting.ProcessState.ExitCode() != -1 {
		t.Errorf("a relayed interrupt: got %v, %v, exit %d", got, err, waiting.ProcessState.ExitCode())
	}
}

const trackedGoFastrPreCommit = "#!/bin/sh\ngofastr primitives check --staged\n"

func writeExecHook(t *testing.T, root, name, body string) {
	t.Helper()
	write(t, root, name, body)
	if err := os.Chmod(filepath.Join(root, filepath.FromSlash(name)), 0o755); err != nil {
		t.Fatal(err)
	}
}

func repoWithTrackedPreCommit(t *testing.T) string {
	t.Helper()
	root := gitRepo(t)
	writeExecHook(t, root, ".githooks/pre-commit", trackedGoFastrPreCommit)
	return root
}

func assertTrackedHooksState(t *testing.T, root, wantErrSub string) {
	t.Helper()
	handled, err := EnableTrackedHooks(root)
	if !handled {
		t.Fatalf("EnableTrackedHooks(%s) handled=false, err=%v", root, err)
	}
	wantErrText(t, "EnableTrackedHooks", err, wantErrSub)
}

func TestEnableTrackedHooksPreservesExistingLocalHooks(t *testing.T) {
	for _, hookName := range []string{"pre-push", "commit-msg", "pre-commit"} {
		root := repoWithTrackedPreCommit(t)
		write(t, root, ".git/hooks/"+hookName, "#!/bin/sh\nexit 0\n")
		assertTrackedHooksState(t, root, ".git/hooks/"+hookName)
		if out, cfgErr := exec.Command("git", "-C", root, "config", "--get", "core.hooksPath").Output(); cfgErr == nil {
			t.Errorf("%s: core.hooksPath unexpectedly set to %q", hookName, strings.TrimSpace(string(out)))
		}
	}

	sampleOnly := repoWithTrackedPreCommit(t)
	write(t, sampleOnly, ".git/hooks/pre-push.sample", "#!/bin/sh\nexit 0\n")
	assertTrackedHooksState(t, sampleOnly, "")
	assertTrackedHooksState(t, sampleOnly, "")

	competing := repoWithTrackedPreCommit(t)
	git(t, competing, "config", "core.hooksPath", "custom-hooks")
	assertTrackedHooksState(t, competing, "core.hooksPath")

	noHooksDir := repoWithTrackedPreCommit(t)
	if err := os.RemoveAll(filepath.Join(noHooksDir, ".git", "hooks")); err != nil {
		t.Fatal(err)
	}
	assertTrackedHooksState(t, noHooksDir, "")

	fileHooks := repoWithTrackedPreCommit(t)
	if err := os.RemoveAll(filepath.Join(fileHooks, ".git", "hooks")); err != nil {
		t.Fatal(err)
	}
	write(t, fileHooks, ".git/hooks", "not a dir\n")
	assertTrackedHooksState(t, fileHooks, "read .git/hooks")

	assertNonExecTrackedHookRefused(t)
	assertUnrelatedTrackedHookIgnored(t)
	assertTrackedHooksIgnoresForeignGitEnv(t)
}

func assertNonExecTrackedHookRefused(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		return
	}
	const goMod = "module example.test/nonexec\n\ntool " + ToolPath + "\n"
	root := gitRepo(t)
	write(t, root, "go.mod", goMod)
	write(t, root, ".githooks/pre-commit", trackedGoFastrPreCommit)
	assertTrackedHooksState(t, root, "not executable")
	wantErrText(t, "InstallHook(non-exec)", InstallHook(root), "not executable")
	if out, cfgErr := exec.Command("git", "-C", root, "config", "--get", "core.hooksPath").Output(); cfgErr == nil {
		t.Fatalf("non-executable tracked hook set core.hooksPath=%q", strings.TrimSpace(string(out)))
	}
}

func assertUnrelatedTrackedHookIgnored(t *testing.T) {
	t.Helper()
	const goMod = "module example.test/unrelated\n\ntool " + ToolPath + "\n"
	root := gitRepo(t)
	write(t, root, "go.mod", goMod)
	writeExecHook(t, root, ".githooks/pre-commit", "#!/bin/sh\necho unrelated repo hook\n")
	handled, err := EnableTrackedHooks(root)
	if handled || err != nil {
		t.Fatalf("unrelated .githooks/pre-commit should not be handled: handled=%v err=%v", handled, err)
	}
	target, err := InstallHookWithTarget(root)
	if err != nil || target != ".git/hooks/pre-commit" {
		t.Fatalf("InstallHookWithTarget(unrelated .githooks) = (%q, %v), want (.git/hooks/pre-commit, nil)", target, err)
	}
	if out, cfgErr := exec.Command("git", "-C", root, "config", "--get", "core.hooksPath").Output(); cfgErr == nil {
		t.Fatalf("unrelated .githooks unexpectedly set core.hooksPath=%q", strings.TrimSpace(string(out)))
	}
}

func assertTrackedHooksIgnoresForeignGitEnv(t *testing.T) {
	t.Helper()
	repoA := repoWithTrackedPreCommit(t)
	repoB := gitRepo(t)
	t.Setenv("GIT_DIR", filepath.Join(repoB, ".git"))
	t.Setenv("GIT_WORK_TREE", repoB)
	assertTrackedHooksState(t, repoA, "")
	outA, err := gitSymCmd(repoA, "config", "--get", "core.hooksPath").Output()
	if err != nil || strings.TrimSpace(string(outA)) != ".githooks" {
		t.Fatalf("repoA core.hooksPath = %q (err=%v), want .githooks", strings.TrimSpace(string(outA)), err)
	}
	if outB, cfgErr := gitSymCmd(repoB, "config", "--get", "core.hooksPath").Output(); cfgErr == nil {
		t.Fatalf("foreign GIT_DIR leaked core.hooksPath=%q into repoB", strings.TrimSpace(string(outB)))
	}
}

func TestEnableTrackedHooksUpgradesOwnPreCommit(t *testing.T) {
	const goMod = "module example.test/upgrade\n\ntool " + ToolPath + "\n"
	root := gitRepo(t)
	write(t, root, "go.mod", goMod)
	if err := InstallHook(root); err != nil {
		t.Fatalf("legacy InstallHook: %v", err)
	}
	writeExecHook(t, root, ".githooks/pre-commit", trackedGoFastrPreCommit)
	target, err := InstallHookWithTarget(root)
	if err != nil || target != ".githooks (core.hooksPath)" {
		t.Fatalf("InstallHookWithTarget(upgrade) = (%q, %v), want (.githooks (core.hooksPath), nil)", target, err)
	}
	if got := git(t, root, "config", "--get", "core.hooksPath"); got != ".githooks" {
		t.Fatalf("core.hooksPath = %q, want .githooks", got)
	}

	// Legacy gofastr pre-commit + another custom hook still refuses to override core.hooksPath,
	// while InstallHook falls back to keeping/installing .git/hooks/pre-commit alongside it.
	withOther := gitRepo(t)
	write(t, withOther, "go.mod", goMod)
	write(t, withOther, ".git/hooks/pre-push", "#!/bin/sh\nexit 0\n")
	writeExecHook(t, withOther, ".githooks/pre-commit", trackedGoFastrPreCommit)
	assertTrackedHooksState(t, withOther, ".git/hooks/pre-push")
	if target, err := InstallHookWithTarget(withOther); err != nil || target != ".git/hooks/pre-commit" {
		t.Fatalf("InstallHookWithTarget fallback with unrelated pre-push: (%q, %v)", target, err)
	}
	if err := InstallHook(withOther); err != nil {
		t.Fatalf("idempotent InstallHook fallback with unrelated pre-push: %v", err)
	}
	if out, cfgErr := exec.Command("git", "-C", withOther, "config", "--get", "core.hooksPath").Output(); cfgErr == nil {
		t.Fatalf("InstallHook fallback unexpectedly set core.hooksPath=%q", strings.TrimSpace(string(out)))
	}
	if _, err := os.Stat(filepath.Join(withOther, ".git", "hooks", "pre-commit")); err != nil {
		t.Fatalf("InstallHook fallback did not install .git/hooks/pre-commit: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(withOther, ".git", "hooks", "pre-push")); err != nil || !strings.Contains(string(data), "exit 0") {
		t.Fatalf("InstallHook fallback altered .git/hooks/pre-push: data=%q err=%v", string(data), err)
	}
}
