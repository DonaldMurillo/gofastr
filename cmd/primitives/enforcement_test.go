//gofastr:test-reads /.githooks/pre-commit
package main

import (
	"bufio"
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/primitives"
)

func putFixture(t *testing.T, root, name, body string) {
	t.Helper()
	p := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func commandOutput(t *testing.T, root string, wantCode int, args ...string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(root, args, strings.NewReader(`{}`), &stdout, &stderr)
	if code != wantCode {
		t.Fatalf("%v exited %d, want %d\nstdout: %s\nstderr: %s", args, code, wantCode, stdout.String(), stderr.String())
	}
	return stdout.String() + stderr.String()
}

func TestArgumentFreeCommandsRejectArguments(t *testing.T) {
	root := initCheckFixture(t)
	for _, cmd := range []string{"lint", "hook", "stop"} {
		for _, arg := range []string{"--unknown", "extra", "--"} {
			t.Run(cmd+"/"+arg, func(t *testing.T) {
				out := commandOutput(t, root, 2, cmd, arg)
				if !strings.Contains(out, "usage: primitives "+cmd) {
					t.Fatalf("missing usage: %s", out)
				}
			})
		}
	}
}

func TestCommandsRefuseUnreadableRegistry(t *testing.T) {
	root := t.TempDir()
	for _, args := range [][]string{
		nil, {"list"}, {"about", "testing"}, {"for", "a/a.go"}, {"show", "a"},
		{"lint"}, {"gen"}, {"check"}, {"hook"}, {"judge"}, {"prove"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(root, args, strings.NewReader(`{}`), &stdout, &stderr)
			if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "primitives: ") {
				t.Fatalf("%v with a missing registry: exit %d, stdout %q, stderr %q; want exit 2, empty stdout and a registry error", args, code, stdout.String(), stderr.String())
			}
		})
	}
}

func TestPrimitiveDecisionDetailsFollowCommand(t *testing.T) {
	root := fixtureRepo(t, map[string]string{
		"go.mod": "module example.test/m\n",
		"a/a.go": "package a\n",
		"primitives/a/primitive.yml": `primitive: a
summary: Stores rows.
code: [a/]
decisions:
  - id: old-way
    status: superseded
    superseded_by: new-way
    decision: Sort on read.
  - id: new-way
    date: 2026-12-07
    status: accepted
    decision: Sort on write.
    rejected:
      - option: Sort on read.
        why: Repeated sorting is slow.
    revisit_if: Reads outnumber writes.
`,
	})
	for _, args := range [][]string{{"for", "a/a.go"}, {"show", "a"}} {
		t.Run(args[0], func(t *testing.T) {
			out := commandOutput(t, root, 0, args...)
			assertDecisionSummaries(t, out)
			assertDecisionDetails(t, out, args[0] == "show")
		})
	}
}

func assertDecisionSummaries(t *testing.T, out string) {
	t.Helper()
	for _, want := range []string{
		"  decision old-way (superseded by new-way): Sort on read.\n",
		"  decision new-way: Sort on write.\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing decision status %q: %s", want, out)
		}
	}
}

func assertDecisionDetails(t *testing.T, out string, full bool) {
	t.Helper()
	if !full {
		if strings.Contains(out, "    rejected ") || strings.Contains(out, "    revisit if:") {
			t.Fatalf("for must leave decision details to show: %s", out)
		}
		return
	}
	if !strings.Contains(out, "    rejected Sort on read: Repeated sorting is slow.\n") {
		t.Errorf("show omitted the rejected alternative: %s", out)
	}
	if strings.Count(out, "    revisit if:") != 1 || !strings.Contains(out, "    revisit if: Reads outnumber writes.\n") {
		t.Errorf("show must print exactly the decision's nonempty revisit condition: %s", out)
	}
}

func TestForShowsImportSourceScope(t *testing.T) {
	root := fixtureRepo(t, map[string]string{
		"go.mod":                     "module example.test/m\n",
		"a/a.go":                     "package a\n",
		"a/nested/n.go":              "package nested\n",
		"b/b.go":                     "package b\n",
		"primitives/b/primitive.yml": "primitive: b\nsummary: B.\ncode: [b/]\nimports:\n  - deny: b\n    from: [a]\n    why: Keep optional.\n    instead: Use an interface.\n",
	})
	for _, name := range []string{"a/a.go", "a/new.go", "a/", "a"} {
		out := commandOutput(t, root, 0, "for", name)
		for _, want := range []string{"Import bans for this source package", "b: from a must not link b", "Keep optional.", "Instead: Use an interface."} {
			if !strings.Contains(out, want) {
				t.Errorf("for %s lacks %q: %s", name, want, out)
			}
		}
	}
	for _, name := range []string{"b/b.go", "a/nested/n.go"} {
		if out := commandOutput(t, root, 0, "for", name); strings.Contains(out, "must not link") || strings.Contains(out, "Import bans for this source package") {
			t.Errorf("for %s attributes another source's ban to this file: %s", name, out)
		}
	}
	if out := commandOutput(t, root, 0, "show", "b"); !strings.Contains(out, "from a must not link b") {
		t.Errorf("show must state the source scope: %s", out)
	}
}

func TestStagedCheckReadsIndexContent(t *testing.T) {
	root := initCheckFixture(t)
	const manifest = "primitives/a/primitive.yml"
	original := mustRead(t, filepath.Join(root, manifest))
	withBan := original + "imports:\n  - deny: b\n    from: [a]\n    why: Keep B optional.\n    instead: Use an interface.\n"
	putFixture(t, root, manifest, withBan)
	gitRun(t, root, "add", manifest)
	commandOutput(t, root, 0, "gen")
	out := commandOutput(t, root, 1, "check", "--staged")
	if !strings.Contains(out, "a/primitives_imports_test.go") || !strings.Contains(out, "missing") {
		t.Fatalf("unstaged generated test masked missing index artifact: %s", out)
	}
	gitRun(t, root, "add", "a/primitives_imports_test.go")
	putFixture(t, root, manifest, "not valid: [\n")
	putFixture(t, root, "a/primitives_imports_test.go", "not Go\n")
	commandOutput(t, root, 0, "check", "--staged")
	commandOutput(t, root, 1, "check", "--base", "HEAD")

	putFixture(t, root, manifest, strings.Replace(original, "docs/a.md", "docs/missing.md", 1))
	gitRun(t, root, "add", manifest)
	putFixture(t, root, manifest, original)
	out = commandOutput(t, root, 1, "check", "--staged")
	if !strings.Contains(out, "docs/missing.md") {
		t.Fatalf("working-tree repair hid staged lint finding: %s", out)
	}
}

func TestStagedCheckHonorsAlternateIndex(t *testing.T) {
	root := initCheckFixture(t)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(root, ".git", "alternate index"))
	gitRun(t, root, "read-tree", "HEAD")
	const manifest = "primitives/a/primitive.yml"
	original := mustRead(t, filepath.Join(root, manifest))
	putFixture(t, root, manifest, strings.Replace(original, "docs/a.md", "docs/alternate-missing.md", 1))
	gitRun(t, root, "add", manifest)
	putFixture(t, root, manifest, original)
	out := commandOutput(t, root, 1, "check", "--staged")
	if !strings.Contains(out, "docs/alternate-missing.md") {
		t.Fatalf("alternate index was ignored: %s", out)
	}
}

func TestStagedCheckIgnoresIntentToAdd(t *testing.T) {
	root := initCheckFixture(t)
	const manifest = "primitives/a/primitive.yml"
	original := mustRead(t, filepath.Join(root, manifest))
	putFixture(t, root, manifest, strings.Replace(original, "docs/a.md", "docs/intent.md", 1))
	gitRun(t, root, "add", manifest)
	putFixture(t, root, "docs/intent.md", "not part of the commit yet\n")
	gitRun(t, root, "add", "-N", "docs/intent.md")
	out := commandOutput(t, root, 1, "check", "--staged")
	if !strings.Contains(out, "docs/intent.md") {
		t.Fatalf("intent-to-add reference was not checked against the commit tree: %s", out)
	}
}

func TestIndexCommitTreeParsing(t *testing.T) {
	for _, malformed := range []string{"100644 blob\tfile\x00", "100644 blob abc\t../escape\x00"} {
		if _, err := primitives.ParseIndexEntries([]byte(malformed)); err == nil {
			t.Fatalf("invalid commit entry accepted: %q", malformed)
		}
	}
	entries, err := primitives.ParseIndexEntries([]byte("100644 blob abc\tfile\x00160000 commit def\tsubmodule\x00"))
	if err != nil || len(entries) != 1 || entries[0].Name != "file" || entries[0].OID != "abc" {
		t.Fatalf("commit entries = %v, %v", entries, err)
	}
}

func TestStagedRootRejectsLinkedModule(t *testing.T) {
	root := initCheckFixture(t)
	t.Chdir(root)
	oid, err := exec.Command("git", "rev-parse", ":go.mod").Output()
	if err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "update-index", "--cacheinfo", "120000,"+strings.TrimSpace(string(oid))+",go.mod")
	if got, _, err := primitives.CommandRoot([]string{"check", "--staged"}); err == nil || !strings.Contains(err.Error(), "go.mod") {
		t.Fatalf("accepted a staged symlink at go.mod: %s, %v", got, err)
	}
}

func TestStagedRootFollowsPhysicalCheckout(t *testing.T) {
	root := initCheckFixture(t)
	child := filepath.Join(root, "apps", "a")
	putFixture(t, child, "go.mod", "module example.test/app\n")
	putFixture(t, child, "primitives/app/primitive.yml", "primitive: app\nsummary: App.\ncode: [go.mod]\n")
	leaf := filepath.Join(child, "src", "nested")
	if err := os.MkdirAll(leaf, 0o700); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", "-A")
	short := filepath.Join(root, "current")
	if err := os.Symlink(leaf, short); err != nil {
		t.Skip(err)
	}
	t.Chdir(short)
	t.Setenv("PWD", short)
	got, _, err := primitives.CommandRoot([]string{"check", "--staged"})
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.Stat(got)
	want, statErr := os.Stat(child)
	if err != nil || statErr != nil || !os.SameFile(dir, want) {
		t.Fatalf("resolved %s from the logical path, want %s", got, child)
	}
}

func TestIndexBlobProtocolRefusesCorruption(t *testing.T) {
	for _, body := range []string{
		"wrong blob 0\n\n", "abc tree 0\n\n", "abc blob nope\n\n", "abc blob -1\n\n", "abc blob 0\nx",
	} {
		t.Run(strings.ReplaceAll(body, "\n", "_"), func(t *testing.T) {
			dir, err := os.OpenRoot(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer dir.Close()
			if err := primitives.ExportIndexBlobs(dir, bufio.NewReader(strings.NewReader(body)), []primitives.IndexEntry{{Mode: "100644", OID: "abc", Name: "file"}}); err == nil {
				t.Fatalf("invalid staged blob accepted: %q", body)
			}
		})
	}
}

func TestIndexBlobProtocolWritesRawFiles(t *testing.T) {
	dir, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if err := primitives.ExportIndexBlobs(dir, bufio.NewReader(strings.NewReader("abc blob 5\nhello\n")), []primitives.IndexEntry{{Mode: "100644", OID: "abc", Name: "file"}}); err != nil {
		t.Fatal(err)
	}
	if body, err := dir.ReadFile("file"); err != nil || string(body) != "hello" {
		t.Fatalf("raw file = %q, %v", body, err)
	}
}

func TestIndexBlobProtocolPreservesSymlinks(t *testing.T) {
	dir, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	entries := []primitives.IndexEntry{{Mode: "120000", OID: "abc", Name: "link"}, {Mode: "100644", OID: "def", Name: "target/file"}}
	blobs := "abc blob 6\ntarget\ndef blob 5\nhello\n"
	if err := primitives.ExportIndexBlobs(dir, bufio.NewReader(strings.NewReader(blobs)), entries); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		if err := dir.Symlink("target", "probe"); errors.Is(err, syscall.Errno(1314)) {
			if got, err := dir.ReadFile("link"); err != nil || string(got) != "target" {
				t.Fatalf("staged link text = %q, %v", got, err)
			}
			return
		}
	}
	if target, err := dir.Readlink("link"); err != nil || target != "target" {
		t.Fatalf("staged symlink = %q, %v", target, err)
	}
	if got, err := dir.ReadFile("link/file"); err != nil || string(got) != "hello" {
		t.Fatalf("link to later staged directory = %q, %v", got, err)
	}
}

func TestIndexLinkWindowsPrivilegeFallback(t *testing.T) {
	dir, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	const target = "../other folder/name"
	denied := func(old, new string) error {
		return &os.LinkError{Op: "symlinkat", Old: old, New: new, Err: syscall.Errno(1314)}
	}
	if err := primitives.ExportIndexLink(dir, "link", target, "windows", denied); err != nil {
		t.Fatal(err)
	}
	if got, err := dir.ReadFile("link"); err != nil || string(got) != target {
		t.Fatalf("expected raw link text, got %q, %v", got, err)
	}
	if err := primitives.ExportIndexLink(dir, "unix", target, "linux", denied); !errors.Is(err, syscall.Errno(1314)) {
		t.Fatalf("unexpected non-Windows fallback: %v", err)
	}
	other := func(string, string) error { return os.ErrPermission }
	if err := primitives.ExportIndexLink(dir, "other", target, "windows", other); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("unrelated file error hidden: %v", err)
	}
}

func TestStagedSettingsLinkCannotDisableStrict(t *testing.T) {
	root := initCheckFixture(t)
	dir, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	denied := func(string, string) error { return syscall.Errno(1314) }
	if err := primitives.ExportIndexLink(dir, primitives.ConfigFile, optOutSettings, "windows", denied); err != nil {
		t.Fatal(err)
	}
	reg, findings, err := primitives.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	if !reg.Strict() || len(findings) != 1 || !strings.Contains(findings[0].String(), "gofastr.settings.yml:1: expected a regular file") {
		t.Fatalf("followed the index link as project settings: strict=%t, findings=%v", reg.Strict(), findings)
	}
}

func TestStagedCheckUsesRawBlobs(t *testing.T) {
	root := initCheckFixture(t)
	const manifest = "primitives/a/primitive.yml"
	original := mustRead(t, filepath.Join(root, manifest))
	putFixture(t, root, manifest, original+"imports:\n  - deny: b\n    from: [a]\n    why: Optional B.\n    instead: Use an interface.\n")
	commandOutput(t, root, 0, "gen")
	gitRun(t, root, "add", "-A")
	gitRun(t, root, "config", "filter.primitives-test.smudge", "printf 'not Go'")
	putFixture(t, root, ".gitattributes", "*.go filter=primitives-test eol=crlf\n")
	gitRun(t, root, "add", ".gitattributes")
	commandOutput(t, root, 0, "check", "--staged")
}

func TestStagedCheckRequiresIndexedReferences(t *testing.T) {
	for _, file := range []string{"a/a_test.go", "docs/a.md"} {
		t.Run(file, func(t *testing.T) {
			root := initCheckFixture(t)
			gitRun(t, root, "rm", "--cached", file)
			out := commandOutput(t, root, 1, "check", "--staged")
			if !strings.Contains(out, "does not exist") && !strings.Contains(out, "is not a file") {
				t.Fatalf("working-tree reference satisfied an index deletion: %s", out)
			}
		})
	}
}

func TestPreCommitPrimitivesGateUsesCommitIndex(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("pre-commit is a POSIX shell script")
	}
	bin := filepath.Join(t.TempDir(), "primitives")
	build := exec.Command("go", "build", "-buildvcs=false", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build primitives: %v\n%s", err, out)
	}
	root := initCheckFixture(t)
	t.Setenv("TMPDIR", t.TempDir())
	gitRun(t, root, "config", "core.splitIndex", "true")
	t.Setenv("GIT_INDEX_FILE", filepath.Join(root, ".git", "commit index"))
	gitRun(t, root, "read-tree", "HEAD")
	const manifest = "primitives/a/primitive.yml"
	original := mustRead(t, filepath.Join(root, manifest))
	putFixture(t, root, manifest, original+"imports:\n  - deny: b\n    from: [a]\n    why: Optional B.\n    instead: Use an interface.\n")
	gitRun(t, root, "add", manifest)
	commandOutput(t, root, 0, "gen")
	hook := mustRead(t, "../../.githooks/pre-commit")
	capture := hookSection(t, hook, "commit_index=", "# Temp files")
	gate := hookSection(t, hook, "# ---- 2c.", "# ---- 3.")
	finish := hookSection(t, hook, "# ---- 5.", `pass "All pre-commit checks passed"`)
	script := `set -e
pass() { :; }
fail() { printf '%s\n' "$1"; }
go() { shift 2; "$PRIMITIVES_BIN" "$@"; }
` + capture + "\nunset $(git rev-parse --local-env-vars)\n" + gate
	runGate := func(after string) ([]byte, error) {
		cmd := exec.Command("sh", "-c", script+after+"\n"+finish)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "PRIMITIVES_BIN="+bin)
		return cmd.CombinedOutput()
	}
	out, err := runGate("")
	if err == nil || !strings.Contains(string(out), "a/primitives_imports_test.go") {
		t.Fatalf("pre-commit accepted an alternate index missing its generated guard: err=%v\n%s", err, out)
	}
	gitRun(t, root, "add", "a/primitives_imports_test.go")
	gitDir := filepath.Join(root, ".git")
	old := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(gitDir, old, old); err != nil {
		t.Fatal(err)
	}
	if out, err := runGate(""); err != nil {
		t.Fatalf("pre-commit refused a complete alternate index: %v\n%s", err, out)
	}
	info, err := os.Stat(gitDir)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(old) {
		t.Fatal("pre-commit registry check changed .git's timestamp")
	}
	// An intent-to-add entry and a staged empty file have identical
	// ls-files --stage output, but only the latter will be committed.
	putFixture(t, root, "empty.txt", "")
	gitRun(t, root, "add", "-N", "empty.txt")
	out, err = runGate(`GIT_INDEX_FILE="$source_index" git add empty.txt`)
	if err == nil || !strings.Contains(string(out), "Staged files changed") {
		t.Fatalf("pre-commit did not catch concurrent staging: err=%v\n%s", err, out)
	}
}

func hookSection(t *testing.T, text, start, end string) string {
	t.Helper()
	i, j := strings.Index(text, start), strings.Index(text, end)
	if i < 0 || j < i {
		t.Fatalf("missing hook section %q to %q", start, end)
	}
	return text[i:j]
}

func TestCallerPathThroughDirectoryAlias(t *testing.T) {
	root := initCheckFixture(t)
	alias := filepath.Join(t.TempDir(), "project")
	if err := os.Symlink(root, alias); err != nil {
		t.Skip(err)
	}
	t.Chdir(root)
	relative, err := filepath.Rel(root, alias)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{alias, relative} {
		for _, path := range []string{"a/a.go", "a/new/file.go"} {
			if got := relPath(root, filepath.Join(dir, path)); got != path {
				t.Errorf("path through %q = %q, want %q", dir, got, path)
			}
		}
	}
}
