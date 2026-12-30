package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
	"github.com/DonaldMurillo/gofastr/internal/outputtest"
)

func TestLintRepoAcceptsCleanTree(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTestFile(t, dir, "go.mod", "module example.com/clean\n\ngo 1.26.3\n")
	writeTestFile(t, dir, "main.go", "package main\n\nfunc main() {}\n")

	findings, err := lintRepo(dir)
	if err != nil {
		t.Fatalf("lintRepo: %v", err)
	}
	if len(findings) != 0 {
		t.Fatalf("unexpected findings: %+v", findings)
	}
}

func TestLintRepoFlagsConflictMarkers(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTestFile(t, dir, "README.md", "# docs\n<<<<<<< ours\n")

	findings, err := lintRepo(dir)
	if err != nil {
		t.Fatalf("lintRepo: %v", err)
	}
	mustFindRule(t, findings, "conflict-marker")
}

func TestLintRepoFlagsExternalLintToolsInBuildScripts(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTestFile(t, dir, "Makefile", "lint:\n\tgolangci-lint run ./...\n")

	findings, err := lintRepo(dir)
	if err != nil {
		t.Fatalf("lintRepo: %v", err)
	}
	mustFindRule(t, findings, "external-lint-tool")
}

func TestLintRepoFlagsExternalLintDependencies(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTestFile(t, dir, "go.mod", "module example.com/bad\n\ngo 1.26.3\n\nrequire honnef.co/go/tools v0.5.1\n")

	findings, err := lintRepo(dir)
	if err != nil {
		t.Fatalf("lintRepo: %v", err)
	}
	mustFindRule(t, findings, "external-lint-dependency")
}

func TestLintRepoFlagsRetiredBuildPaths(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTestFile(t, dir, "scripts/check.sh", "go test ./framework/apiversions\ncd /tmp/.pi/worktrees/roadmap\n")

	findings, err := lintRepo(dir)
	if err != nil {
		t.Fatalf("lintRepo: %v", err)
	}
	mustFindRule(t, findings, "retired-package-path")
	mustFindRule(t, findings, "worktree-specific-script")
}

func TestLintRepoFlagsStaleCodegenStatus(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTestFile(t, dir, "Makefile", "generate:\n\t@echo \"No codegen yet\"\n")

	findings, err := lintRepo(dir)
	if err != nil {
		t.Fatalf("lintRepo: %v", err)
	}
	mustFindRule(t, findings, "stale-codegen-status")
}

func TestLintRepoFlagsSupportedVersionDrift(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTestFile(t, dir, "CHANGELOG.md", "# Changelog\n\n## [Unreleased]\n\n## [0.5.0] - 2026-06-10\n")
	writeTestFile(t, dir, "SECURITY.md", "Only the latest minor release (currently `0.4.x`) is supported.\n")

	findings, err := lintRepo(dir)
	if err != nil {
		t.Fatalf("lintRepo: %v", err)
	}
	mustFindRule(t, findings, "supported-version-drift")
}

func TestLintRepoAcceptsCurrentSupportedVersion(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTestFile(t, dir, "CHANGELOG.md", "# Changelog\n\n## [Unreleased]\n\n## [0.5.0] - 2026-06-10\n")
	writeTestFile(t, dir, "SECURITY.md", "Only the latest minor release (currently `0.5.x`) is supported.\n")

	findings, err := lintRepo(dir)
	if err != nil {
		t.Fatalf("lintRepo: %v", err)
	}
	if len(findings) != 0 {
		t.Fatalf("unexpected findings: %+v", findings)
	}
}

func TestLintRepoSkipsBuildOutput(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTestFile(t, dir, "dist/bad.md", "<<<<<<< ours\n")

	findings, err := lintRepo(dir)
	if err != nil {
		t.Fatalf("lintRepo: %v", err)
	}
	if len(findings) != 0 {
		t.Fatalf("unexpected findings from skipped dir: %+v", findings)
	}
}

func TestLintRepoFlagsGoSyntax(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTestFile(t, dir, "broken.go", "package broken\n\nfunc nope( {\n")

	findings, err := lintRepo(dir)
	if err != nil {
		t.Fatalf("lintRepo: %v", err)
	}
	mustFindRule(t, findings, "go-syntax")
}

func TestLintRepoFlagsControlCharFilename(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// A botched agent edit once committed a file whose NAME was a chunk
	// of a multi-line prompt (newlines and quotes in the filename). Go
	// ignored it (no .go extension) so it lurked uncompiled. Guard the
	// whole class: any committed file name with a control byte is junk.
	bad := filepath.Join(dir, "oops\nimplement the thing.txt")
	if err := os.WriteFile(bad, []byte("junk"), 0o644); err != nil {
		t.Skipf("filesystem rejects control-char names: %v", err)
	}

	findings, err := lintRepo(dir)
	if err != nil {
		t.Fatalf("lintRepo: %v", err)
	}
	mustFindRule(t, findings, "bad-filename")
}

func writeTestFile(t *testing.T, root, rel, body string) {
	t.Helper()
	writeTestFileMode(t, root, rel, body, 0o644)
}

// writeExecutable writes a script the fixture repository runs by its path.
func writeExecutable(t *testing.T, root, rel, body string) {
	t.Helper()
	writeTestFileMode(t, root, rel, body, 0o755)
}

func writeTestFileMode(t *testing.T, root, rel, body string, mode os.FileMode) {
	t.Helper()
	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

func mustFindRule(t *testing.T, findings []finding, rule string) {
	t.Helper()
	for _, f := range findings {
		if f.Rule == rule {
			return
		}
	}
	t.Fatalf("rule %q not found in %+v", rule, findings)
}

func TestLintRepoFlagsStrayRootMarkdown(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTestFile(t, dir, "README.md", "# fine\n")
	writeTestFile(t, dir, "DEPLOY_PLAN.md", "# process artifact\n")

	findings, err := lintRepo(dir)
	if err != nil {
		t.Fatalf("lintRepo: %v", err)
	}
	mustFindRule(t, findings, "root-markdown")
}

func TestLintRootMarkdownAcceptsLicenseNotices(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTestFile(t, dir, "THIRD_PARTY_NOTICES.md", "# Third-party notices\n")
	findings, err := lintRootMarkdown(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 0 {
		t.Fatalf("license notices must be allowed at the repository root: %+v", findings)
	}
}

func TestLintRepoFlagsProcessArtifactMarkdown(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTestFile(t, dir, filepath.Join("pkg", "AI_TEST_AUDIT.md"), "# ledger\n")

	findings, err := lintRepo(dir)
	if err != nil {
		t.Fatalf("lintRepo: %v", err)
	}
	mustFindRule(t, findings, "process-artifact-markdown")
}

func TestLintRepoAcceptsLowercaseFeatureDocs(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTestFile(t, dir, filepath.Join("docs", "audit-log.md"), "# feature doc\n\nCommon mistakes\n")
	writeTestFile(t, dir, "ROADMAP.md", "# fine\n")

	findings, err := lintRepo(dir)
	if err != nil {
		t.Fatalf("lintRepo: %v", err)
	}
	if len(findings) != 0 {
		t.Fatalf("unexpected findings: %+v", findings)
	}
}

// The test-only-dep rule has to distinguish three shapes that a naive
// strings.HasPrefix over every go.mod line conflates: a real require (report
// it), a replace directive (do not: a replace does not put the module in a
// consumer's graph, so there is nothing to act on), and a different module
// that merely starts with the same characters (do not: a false positive in a
// blocking lint is worse than the dependency it guards).
//
// The submodule case is the one that must keep working: the dependency that
// prompted this rule was required as testcontainers-go/modules/postgres, not
// as testcontainers-go, so exact equality alone would miss it.
func TestConsumerModuleGraphRuleDistinguishesRequireFromReplace(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTestFile(t, dir, "go.mod", `module example.com/app

go 1.26

require (
	github.com/testcontainers/testcontainers-go/modules/postgres v0.42.0
	github.com/testcontainers/testcontainers-go-helpers v1.0.0
	github.com/other/thing v1.2.3
)

require github.com/testcontainers/testcontainers-go v0.42.0 // indirect

replace github.com/testcontainers/testcontainers-go => ../local/testcontainers
`)

	findings, err := lintRepo(dir)
	if err != nil {
		t.Fatalf("lintRepo: %v", err)
	}
	var lines []int
	for _, f := range findings {
		if f.Rule == "test-only-dep-in-consumer-graph" {
			lines = append(lines, f.Line)
		}
	}
	// Line 6: the submodule require. Line 11: the single-line indirect
	// require. Nothing else: line 7 is a lookalike module, line 13 is a
	// replace.
	if len(lines) != 2 {
		t.Fatalf("flagged lines %v, want exactly the two require entries (6 and 11) — a replace directive and a same-prefix module must not be reported", lines)
	}
	for _, want := range []int{6, 11} {
		found := false
		for _, got := range lines {
			if got == want {
				found = true
			}
		}
		if !found {
			t.Errorf("did not flag go.mod line %d; flagged %v", want, lines)
		}
	}
}

// `require ( // pinned` is valid go.mod; the opener check wanted the bare
// "require (" and sent the whole block to the replace/exclude branch.
func TestRequireBlockWithCommentIsRead(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTestFile(t, dir, "go.mod", "module example.com/app\n\ngo 1.26\n\n"+
		"require ( // pinned by CI\n\tgithub.com/testcontainers/testcontainers-go v0.34.0\n)\n\n"+
		"replace ( // local\n\tgithub.com/testcontainers/testcontainers-go => ../tc\n)\n"+
		"require\tgithub.com/testcontainers/testcontainers-go/modules/postgres\tv0.34.0\n")
	findings, err := lintRepo(dir)
	if err != nil {
		t.Fatalf("lintRepo: %v", err)
	}
	var lines []int
	for _, f := range findings {
		if f.Rule == "test-only-dep-in-consumer-graph" {
			lines = append(lines, f.Line)
		}
	}
	if len(lines) != 2 || lines[0] != 6 || lines[1] != 12 {
		t.Fatalf("flagged lines %v, want [6 12]: the require entries, not the replace", lines)
	}
}

// go.mod may quote a module path ("x" or `x`); the quotes are not part
// of the path the rule matches.
func TestQuotedRequireIsRead(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTestFile(t, dir, "go.mod", "module example.com/app\n\ngo 1.26\n\n"+
		"require (\n\t\"github.com/testcontainers/testcontainers-go\" v0.34.0\n)\n"+
		"require `github.com/testcontainers/testcontainers-go/modules/postgres` v0.34.0\n")
	findings, err := lintRepo(dir)
	if err != nil {
		t.Fatalf("lintRepo: %v", err)
	}
	var lines []int
	for _, f := range findings {
		if f.Rule == "test-only-dep-in-consumer-graph" {
			lines = append(lines, f.Line)
		}
	}
	if len(lines) != 2 || lines[0] != 6 || lines[1] != 8 {
		t.Fatalf("flagged lines %v, want [6 8]: both quoted requires", lines)
	}
}

// The rule must stay silent on a go.mod that requires none of them, or it
// blocks every clean tree.
func TestConsumerModuleGraphRuleQuietWhenAbsent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTestFile(t, dir, "go.mod", `module example.com/app

go 1.26

require github.com/other/thing v1.2.3
`)
	findings, err := lintRepo(dir)
	if err != nil {
		t.Fatalf("lintRepo: %v", err)
	}
	for _, f := range findings {
		if f.Rule == "test-only-dep-in-consumer-graph" {
			t.Errorf("unexpected finding on a clean go.mod: %+v", f)
		}
	}
}

// The site is the project's best asset and was unreachable from the repo for
// months: homepage field pointing at pkg.go.dev, zero README links. This rule
// keeps the path open. Its missing-file branch matters as much as its
// missing-link branch: an early version returned "no findings" for a deleted
// README, so `rm README.md` passed the gate clean.
func TestLintFrontDoor(t *testing.T) {
	t.Parallel()
	const siteURL = "https://gofastr.dev"

	t.Run("README linking the site is clean", func(t *testing.T) {
		root := t.TempDir()
		writeTestFile(t, root, "go.mod", "module github.com/DonaldMurillo/gofastr\n\ngo 1.26.3\n")
		writeTestFile(t, root, "README.md", "# Project\n\n[Docs]("+siteURL+"/)\n")
		findings, err := lintFrontDoor(root)
		if err != nil {
			t.Fatal(err)
		}
		if len(findings) != 0 {
			t.Fatalf("want no findings, got %v", findings)
		}
	})

	t.Run("README without the site link is flagged", func(t *testing.T) {
		root := t.TempDir()
		writeTestFile(t, root, "go.mod", "module github.com/DonaldMurillo/gofastr\n\ngo 1.26.3\n")
		writeTestFile(t, root, "README.md", "# Project\n\nNo link here.\n")
		findings, err := lintFrontDoor(root)
		if err != nil {
			t.Fatal(err)
		}
		if len(findings) != 1 || findings[0].Rule != "front-door-missing" {
			t.Fatalf("want one front-door-missing finding, got %v", findings)
		}
	})

	t.Run("absent README is flagged, not skipped", func(t *testing.T) {
		root := t.TempDir()
		writeTestFile(t, root, "go.mod", "module github.com/DonaldMurillo/gofastr\n\ngo 1.26.3\n")
		findings, err := lintFrontDoor(root)
		if err != nil {
			t.Fatal(err)
		}
		if len(findings) != 1 || findings[0].Rule != "front-door-missing" {
			t.Fatalf("a missing README must fail the gate, not pass it; got %v", findings)
		}
	})
}

// The dead-origin defect was fixed once by name (examples/site) and survived
// one directory over in examples/meridian, on a sibling of the same
// non-resolving domain. This rule enumerates by the invariant instead: an
// example may only advertise an origin that is reserved-for-documentation or
// actually served.
func TestLintExampleOrigins(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		source  string
		flagged bool
	}{
		{"reserved second-level domain", `var o = "https://meridian.example.com"`, false},
		{"reserved TLD", `var o = "https://notes.example"`, false},
		{"the deployed site", `var o = "https://donaldmurillo.github.io/gofastr"`, false},
		{"live documentation", `var o = "https://gofastr.dev"`, false},
		{"live station", `var o = "https://media.gofastr.dev/radio/tracks/"`, false},
		{"mixed case docs", `var o = "https://GoFastr.DEV"`, false},
		{"mixed case station", `var o = "https://Media.GoFastr.Dev/radio/tracks/"`, false},
		{"mixed case unknown host", `var o = "https://Meridian.GoFastr.Dev"`, true},
		{"a schema reference", `var o = "https://schema.org/Article"`, false},
		{"a domain nobody serves", `var o = "https://meridian.gofastr.dev"`, true},
		{"someone else's host", `var o = "https://acme-billing.io"`, true},
		{"prose in a line comment is not an emitted URL", `// once used https://gofastr.dev here`, false},
		{"prose in a block comment is not an emitted URL", "/*\nonce used https://gofastr.dev here\n*/", false},
		{"a trailing comment on a code line is prose", `var o = "https://notes.example" // was https://gofastr.dev`, false},
		{"loopback by address is legitimate", `var o = "https://127.0.0.1:8080"`, false},
		{"an uppercase scheme is still a URL", `var o = "HTTPS://meridian.gofastr.dev"`, true},
		{"a // inside an earlier string must not hide a later URL", `var a = "x // y"; var o = "https://meridian.gofastr.dev"`, true},
		// A label, `case`, or `default` may be followed immediately by a
		// comment with no space: `default:// note` is valid Go. The comment
		// stripper used to treat any `//` preceded by a colon as a URL scheme
		// and leave the line intact, so prose in such a comment was read as an
		// emitted URL. Real URLs never need that rule: they live in string
		// literals, which the stripper skips.
		{"prose in a comment glued to a colon is not an emitted URL",
			"func f() {\n\tswitch 1 {\n\tdefault:// once used https://gofastr.dev here\n\t}\n}", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeTestFile(t, root, filepath.Join("examples", "demo", "main.go"), "package main\n\n"+tc.source+"\n")
			findings, err := lintExampleOrigins(root)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(findings) > 0; got != tc.flagged {
				t.Fatalf("flagged=%v, want %v (findings: %v)", got, tc.flagged, findings)
			}
		})
	}

	t.Run("test files are exempt", func(t *testing.T) {
		root := t.TempDir()
		writeTestFile(t, root, filepath.Join("examples", "demo", "main_test.go"), "package main\n\nvar o = \"https://meridian.gofastr.dev\"\n")
		findings, err := lintExampleOrigins(root)
		if err != nil {
			t.Fatal(err)
		}
		if len(findings) != 0 {
			t.Fatalf("test fixtures may name any host; got %v", findings)
		}
	})
}

// The rule is about this repository's front door, so it must stay silent on
// any other module. repolint's own tests lint synthetic trees, and a rule
// that demanded a specific README link everywhere would fail all of them.
// A trailing comment on the module line is valid go.mod. Parsing it as part of
// the path made the module never match, which silently disabled every rule
// scoped to this repository. The rule would report "clean" for the exact
// reason it should have reported a finding.
func TestLintFrontDoorSurvivesACommentOnTheModuleLine(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTestFile(t, root, "go.mod", "module github.com/DonaldMurillo/gofastr // the framework\n\ngo 1.26.3\n")
	writeTestFile(t, root, "README.md", "# Project\n\nNo link here.\n")
	findings, err := lintFrontDoor(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 1 {
		t.Fatalf("a trailing comment on the module line disabled the rule; got %v", findings)
	}
}

// `module<TAB>path` is valid go.mod. Requiring a space made the module never
// match, which silently disabled every rule scoped to this repository.
func TestLintFrontDoorSurvivesATabAfterModule(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTestFile(t, root, "go.mod", "module\tgithub.com/DonaldMurillo/gofastr\n\ngo 1.26.3\n")
	writeTestFile(t, root, "README.md", "# Project\n\nNo link here.\n")
	findings, err := lintFrontDoor(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 1 {
		t.Fatalf("a tab after `module` disabled the rule; got %v", findings)
	}
}

// moduleLine is the one go.mod parser (moduleIs and the chromium-shard
// rule shared two, one behind): tab, trailing comment and quotes are
// all valid spellings of the same module path.
func TestModuleLine(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"module example.com/x\n":         "example.com/x",
		"module\texample.com/x\n":        "example.com/x",
		"module  example.com/x\n":        "example.com/x",
		"module example.com/x // note\n": "example.com/x",
		"module \"example.com/x\"\n":     "example.com/x",
		"go 1.26\n":                      "",
		"module\n":                       "",
		"moduleexample.com/x\n":          "",
	}
	for body, want := range cases {
		if got := moduleLine([]byte(body)); got != want {
			t.Errorf("moduleLine(%q) = %q, want %q", body, got, want)
		}
	}
}

func TestLintFrontDoorIgnoresOtherModules(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTestFile(t, root, "go.mod", "module example.com/other\n\ngo 1.26.3\n")
	findings, err := lintFrontDoor(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 0 {
		t.Fatalf("front-door rule must not apply outside this module; got %v", findings)
	}
}

// Every cmd/<name> builds to /<name> at the repository root, and .gitignore
// cannot glob a directory listing, so the entries are hand-written and rot
// whenever a command is added. This rule is the enumeration the .gitignore
// comment claims to be.
func TestLintCommandBinariesIgnored(t *testing.T) {
	t.Run("a command with no ignore entry is flagged", func(t *testing.T) {
		root := t.TempDir()
		writeTestFile(t, root, filepath.Join("cmd", "newtool", "main.go"), "package main\n\nfunc main() {}\n")
		writeTestFile(t, root, ".gitignore", "/dist\n/othertool\n")
		findings, err := lintCommandBinariesIgnored(root)
		if err != nil {
			t.Fatal(err)
		}
		if len(findings) != 1 {
			t.Fatalf("findings = %v, want exactly one for cmd/newtool", findings)
		}
		if !strings.Contains(findings[0].Message, "newtool") {
			t.Errorf("the finding should name the command, got %q", findings[0].Message)
		}
	})

	t.Run("a command with an ignore entry is clean", func(t *testing.T) {
		root := t.TempDir()
		writeTestFile(t, root, filepath.Join("cmd", "newtool", "main.go"), "package main\n\nfunc main() {}\n")
		writeTestFile(t, root, ".gitignore", "/dist\n/newtool\n")
		findings, err := lintCommandBinariesIgnored(root)
		if err != nil {
			t.Fatal(err)
		}
		if len(findings) != 0 {
			t.Errorf("findings = %v, want none", findings)
		}
	})

	t.Run("a command sharing a name with a tracked directory is clean", func(t *testing.T) {
		// e.g. cmd/kiln alongside a top-level kiln/ package: the existing
		// `kiln` + `!kiln/` pair covers it and a duplicate entry would be noise.
		root := t.TempDir()
		writeTestFile(t, root, filepath.Join("cmd", "kiln", "main.go"), "package main\n\nfunc main() {}\n")
		writeTestFile(t, root, filepath.Join("kiln", "doc.go"), "package kiln\n")
		writeTestFile(t, root, ".gitignore", "/dist\n")
		findings, err := lintCommandBinariesIgnored(root)
		if err != nil {
			t.Fatal(err)
		}
		if len(findings) != 0 {
			t.Errorf("findings = %v, want none", findings)
		}
	})

	t.Run("no cmd directory is not an error", func(t *testing.T) {
		root := t.TempDir()
		writeTestFile(t, root, ".gitignore", "/dist\n")
		findings, err := lintCommandBinariesIgnored(root)
		if err != nil {
			t.Errorf("unexpected error: %v", err)
		}
		// Assert the findings too: checking only err meant a rule that
		// invented findings for a repo with no commands could not fail here.
		if len(findings) != 0 {
			t.Errorf("findings = %v, want none for a repo with no cmd/", findings)
		}
	})

	// A repo with no .gitignore at all cannot be ignoring anything, so every
	// command binary is untracked. Reading that as "clean" was the rule's
	// most consequential blind spot: it is exactly the state a fresh
	// checkout-turned-scratch-repo is in.
	t.Run("a missing .gitignore flags every command", func(t *testing.T) {
		root := t.TempDir()
		writeTestFile(t, root, filepath.Join("cmd", "one", "main.go"), "package main\n\nfunc main() {}\n")
		writeTestFile(t, root, filepath.Join("cmd", "two", "main.go"), "package main\n\nfunc main() {}\n")
		findings, err := lintCommandBinariesIgnored(root)
		if err != nil {
			t.Fatal(err)
		}
		if len(findings) != 2 {
			t.Fatalf("findings = %v, want one per command", findings)
		}
	})

	// The two error arms: an unreadable cmd/ and an unreadable .gitignore must
	// FAIL, not read as clean. Silently passing on an I/O error is how a lint
	// reports a green tree it never actually inspected.
	for _, unreadable := range []string{"cmd", ".gitignore"} {
		t.Run("an unreadable "+unreadable+" is an error, not a clean result", func(t *testing.T) {
			if os.Geteuid() == 0 {
				t.Skip("running as root: permission bits do not restrict reads")
			}
			root := t.TempDir()
			writeTestFile(t, root, filepath.Join("cmd", "one", "main.go"), "package main\n")
			writeTestFile(t, root, ".gitignore", "/dist\n")
			filepermtest.MakeUnreadable(t, filepath.Join(root, unreadable))
			if _, err := lintCommandBinariesIgnored(root); err == nil {
				t.Errorf("an unreadable %s reported no error: the rule passed on a tree it could not read", unreadable)
			}
		})
	}

	// Only directories under cmd/ are commands. A stray file there is not one,
	// and flagging it would demand a .gitignore entry for something that never
	// builds to a binary.
	t.Run("a stray file under cmd is not a command", func(t *testing.T) {
		root := t.TempDir()
		writeTestFile(t, root, filepath.Join("cmd", "README.md"), "# commands\n")
		writeTestFile(t, root, ".gitignore", "/dist\n")
		findings, err := lintCommandBinariesIgnored(root)
		if err != nil {
			t.Fatal(err)
		}
		if len(findings) != 0 {
			t.Errorf("findings = %v, want none — cmd/README.md is not a command", findings)
		}
	})
}

// A "/*" that is not the start of a block comment — inside a line comment, or
// inside a string literal — used to open one anyway, and nothing on any later
// line was scanned. The under-report is the dangerous half: the rule reports
// "clean" for a file it stopped reading, which is indistinguishable from a file
// it read and found nothing wrong with.
func TestExampleOriginsKeepsScanningPastAFalseBlockComment(t *testing.T) {
	t.Parallel()
	for name, prelude := range map[string]string{
		"in a line comment":    "// the glob is /* and it is prose\n",
		"in a string literal":  "var pattern = \"/*\"\n",
		"in a raw string":      "var pattern = `/*`\n",
		"unclosed on its own":  "// see /*\n",
		"after a real comment": "/* a real block comment */ // and /* trailing prose\n",
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			body := "package main\n\n" + prelude + "\nvar origin = \"https://meridian.gofastr.dev/x\"\n"
			writeTestFile(t, root, filepath.Join("examples", "demo", "main.go"), body)
			findings, err := lintExampleOrigins(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(findings) != 1 {
				t.Fatalf("the origin after the prelude went unreported; got %v", findings)
			}
		})
	}
}

// The inverse: a genuine multi-line block comment must still suppress, and a
// raw string that spans lines must still protect its content from being read
// as a comment delimiter.
func TestExampleOriginsRespectsMultiLineContexts(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		body string
		want int
	}{
		"multi-line block comment is prose": {
			body: "package main\n\n/*\nSee https://meridian.gofastr.dev for context.\n*/\n",
			want: 0,
		},
		"raw string spanning lines is code": {
			body: "package main\n\nvar page = `\n<a href=\"https://meridian.gofastr.dev\">x</a>\n`\n",
			want: 1,
		},
		"comment delimiter inside a spanning raw string": {
			body: "package main\n\nvar page = `\n/* not a comment\n`\nvar origin = \"https://meridian.gofastr.dev\"\n",
			want: 1,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			writeTestFile(t, root, filepath.Join("examples", "demo", "main.go"), tc.body)
			findings, err := lintExampleOrigins(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(findings) != tc.want {
				t.Fatalf("got %d findings, want %d: %v", len(findings), tc.want, findings)
			}
		})
	}
}

func TestLintRepoFlagsRederivedCRUDExposure(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTestFile(t, dir, "go.mod", "module example.com/x\n\ngo 1.26.3\n")
	writeTestFile(t, dir, "battery/docs/site.go",
		"package docs\n\nfunc show(e *E) bool {\n\treturn e.Config.Exposure.CRUD == nil\n}\n")

	findings, err := lintRepo(dir)
	if err != nil {
		t.Fatalf("lintRepo: %v", err)
	}
	if !hasRule(findings, "crud-exposure-rederived") {
		t.Fatalf("an unclassified file reading Exposure.CRUD must be flagged: %+v", findings)
	}
}

// The rule cut each line at the first "//", so a URL string earlier on
// the line hid the read after it.
func TestCRUDExposureSeenPastAURLString(t *testing.T) {
	t.Parallel()
	body := "package docs\n\nfunc f(u string, e E) bool { u = \"https://example.com/x\"; return e.Exposure.CRUD != nil }\n" +
		"func g(e E) bool { /* Exposure.CRUD */ return true }\n" +
		"const link = \"https://docs.example.com/Exposure.CRUD\"\n" +
		"var raw = `see\nExposure.CRUD in the docs`\n"
	if got := crudExposureRederivedLines("battery/docs/site.go", []byte(body)); len(got) != 1 || got[0] != 3 {
		t.Fatalf("flagged lines %v, want [3]: the read after a URL string, not the block comment or a string naming the flag", got)
	}
}

func TestLintRepoAcceptsClassifiedCRUDExposure(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTestFile(t, dir, "go.mod", "module example.com/x\n\ngo 1.26.3\n")
	// framework/app.go is classified: it defines the predicate.
	writeTestFile(t, dir, "framework/app.go",
		"package framework\n\nfunc f(e *E) bool {\n\treturn e.Config.Exposure.CRUD == nil\n}\n")
	// A comment naming the flag is not a read.
	writeTestFile(t, dir, "battery/docs/site.go",
		"package docs\n\n// Exposure.CRUD is not consulted here.\nfunc f() {}\n")

	findings, err := lintRepo(dir)
	if err != nil {
		t.Fatalf("lintRepo: %v", err)
	}
	if hasRule(findings, "crud-exposure-rederived") {
		t.Fatalf("classified file and comment-only mention must not be flagged: %+v", findings)
	}
}

func hasRule(findings []finding, rule string) bool {
	for _, f := range findings {
		if f.Rule == rule {
			return true
		}
	}
	return false
}

func TestMainReportsACleanTree(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, dir, "go.mod", "module example.com/clean\n\ngo 1.26.3\n")
	writeTestFile(t, dir, "main.go", "package main\n\nfunc main() {}\n")
	args := os.Args
	t.Cleanup(func() { os.Args = args })
	os.Args = []string{"repolint", dir}
	if out := outputtest.Stdout(t, main); out != "  ok repo lint clean\n" {
		t.Fatalf("explicit root: stdout = %q", out)
	}
	t.Chdir(dir)
	os.Args = []string{"repolint"}
	if out := outputtest.Stdout(t, main); out != "  ok repo lint clean\n" {
		t.Fatalf("default root: stdout = %q", out)
	}
}

func writeTruthFiles(t *testing.T, dir, changelog, security string) {
	t.Helper()
	if changelog != "" {
		writeTestFile(t, dir, "CHANGELOG.md", changelog)
	}
	if security != "" {
		writeTestFile(t, dir, "SECURITY.md", security)
	}
}

func TestRepositoryTruthComparesSecurityWithTheLatestRelease(t *testing.T) {
	const released = "# Changelog\n\n## [Unreleased]\n\n## [1.4.2] - 2026-01-01\n\n## [1.3.0]\n"
	for _, tc := range []struct {
		name, changelog, security string
		line                      int
	}{
		{"security names an older minor", released, "# Security\n\nSupported: currently `1.3.x`\n", 3},
		{"security names no version", released, "# Security\n", 1},
		{"security is current", released, "currently `1.4.x`\n", 0},
		{"nothing released yet", "# Changelog\n\n## [Unreleased]\n\n## [1.4.2 - unclosed\n", "currently `0.1.x`\n", 0},
		{"no security policy", released, "", 0},
		{"no changelog", "", "currently `0.1.x`\n", 0},
	} {
		dir := t.TempDir()
		writeTruthFiles(t, dir, tc.changelog, tc.security)
		var want []finding
		if tc.line > 0 {
			want = []finding{{File: "SECURITY.md", Line: tc.line, Rule: "supported-version-drift", Message: "supported release must match latest CHANGELOG release (want 1.4.x)"}}
		}
		if findings, err := lintRepositoryTruth(dir); err != nil || !slices.Equal(findings, want) {
			t.Errorf("%s: %+v, %v; want %+v", tc.name, findings, err, want)
		}
	}
	for _, unreadable := range []string{"CHANGELOG.md", "SECURITY.md"} {
		dir := t.TempDir()
		writeTruthFiles(t, dir, released, "")
		if err := os.RemoveAll(filepath.Join(dir, unreadable)); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(dir, unreadable), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := lintRepo(dir); err == nil {
			t.Errorf("%s is a directory: lintRepo reported no error", unreadable)
		}
	}
}

func TestBuildTagAndTestFileHelpers(t *testing.T) {
	for _, tc := range []struct {
		body string
		want bool
	}{
		{"//go:build chromium\n\npackage x\n", true},
		{"// about\n\n//go:build linux && chromium\n\npackage x\n", true},
		{"//go:build linux || chromium\n\npackage x\n", true},
		{"//go:build !(windows || !chromium)\n\npackage x\n", true},
		{"//go:build !chromium\n\npackage x\n", false},
		{"//go:build linux && !chromium\n\npackage x\n", false},
		{"//go:build chromiumx\n\npackage x\n", false},
		{"//go:build (\n\npackage x\n", false},
		{"package x\n\n//go:build chromium\n", false},
		{"", false},
	} {
		if got := namesBuildTag([]byte(tc.body), "chromium"); got != tc.want {
			t.Errorf("namesBuildTag(%q) = %v, want %v", tc.body, got, tc.want)
		}
	}
	for body, want := range map[string]int{"": 0, "a\n": 1, "a\nb": 2, "\n\n": 2} {
		if got := countLines([]byte(body)); got != want {
			t.Errorf("countLines(%q) = %d, want %d", body, got, want)
		}
	}
	if got := testPackageName("x_test.go", []byte("package x_test\n\nfunc broken(")); got != "x_test" {
		t.Errorf("package clause of a file that does not parse past it = %q, want x_test", got)
	}
	if got := testPackageName("x_test.go", []byte("not go")); got != "" {
		t.Errorf("package of a file with no package clause = %q, want none", got)
	}
}
