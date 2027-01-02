package main

import (
	"errors"
	"flag"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/coverageroot"
	"github.com/DonaldMurillo/gofastr/internal/outputtest"
	"github.com/DonaldMurillo/gofastr/internal/treetest"

	"github.com/DonaldMurillo/gofastr/internal/testscope"
)

// A test-reads match selects the package that declares it, never its importers.
func TestTestReadsMatchSelectsOnlyTheReader(t *testing.T) {
	root := newRepo(t)
	treetest.Write(t, root, map[string]string{
		"w/w.go":      "package w\n\nfunc W() int { return 1 }\n",
		"w/w_test.go": "package w\n\n//gofastr:test-reads /README.md\n\nimport \"testing\"\n\nfunc TestW(t *testing.T) {}\n",
		"y/y.go":      "package y\n\nimport \"example.com/m/w\"\n\nvar Y = w.W()\n",
	})
	want(t, run(t, options{root: root, files: []string{"README.md"}}), "w")
}

func TestPrimitiveExtraTestsObligationsSelected(t *testing.T) {
	root := newRepo(t)
	treetest.Write(t, root, map[string]string{
		"primitives/f/primitive.yml": `primitive: f
summary: F.
code: [f/]
obligations:
  - kind: extra_tests
    targets: [e/]
    why: Downstream package E tests F.
  - kind: run_gen
    command: go generate ./f
    verified_by: d.TestD
`,
		"d/d_test.go": "package d\n\nimport \"testing\"\n\nfunc TestD(t *testing.T) {}\n",
	})
	want(t, run(t, options{root: root, files: []string{"f/f.go"}}), "d", "e", "f")
	want(t, run(t, options{root: root, direct: true, files: []string{"f/f.go"}}), "f")

	assertFallbackAll := func(label string) {
		t.Helper()
		pkgs, changed, err := selectPackages(options{root: root, files: []string{"f/f.go"}, stderr: io.Discard})
		if err != nil {
			t.Fatalf("%s: selectPackages: %v", label, err)
		}
		if changed != nil {
			t.Fatalf("%s: fallback returned narrow changed set %v, want nil for GOFASTR_TEST_ALL=1", label, changed)
		}
		got := make([]string, len(pkgs))
		for i, p := range pkgs {
			got[i] = strings.TrimPrefix(p.ImportPath, "example.com/m/")
		}
		want(t, got, "a", "b", "c", "d", "e", "f")
	}

	treetest.Write(t, root, map[string]string{
		"primitives/f/primitive.yml": "primitive: f\nobligations: [unterminated\n",
	})
	assertFallbackAll("malformed yaml")

	outside := filepath.Join(t.TempDir(), "escape.yml")
	if err := os.WriteFile(outside, []byte("primitive: bad\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "primitives/bad"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "primitives/bad/primitive.yml")); err == nil {
		assertFallbackAll("unreadable symlink")
	}
}

// -direct leaves out importers and test-reads, and nothing widens it.
func TestDirectSelectsOnlyChangedPackages(t *testing.T) {
	root := newRepo(t)
	want(t, run(t, options{root: root, direct: true, files: []string{"c/c.go", "go.mod"}}), "c")
	want(t, run(t, options{root: root, direct: true, allIfChanged: []string{"c/"}, files: []string{"c/testdata/x.txt"}}), "c")
	want(t, run(t, options{root: root, direct: true, files: []string{"README.md"}}))
}

func TestWorkspaceFilesWidenToEverything(t *testing.T) {
	root := newRepo(t)
	for _, f := range []string{"go.work", "go.work.sum"} {
		want(t, run(t, options{root: root, files: []string{f}}), "a", "b", "c", "d", "e", "f")
	}
}

// git mv is staged as a rename; both the old and the new path count.
func TestRenameCountsBothPaths(t *testing.T) {
	root := newRepo(t)
	git(t, root, "mv", "c/c.go", "f/c.go")
	got, _, err := changedFiles(options{root: root, base: "HEAD", diffBase: true})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got, "c/c.go") || !slices.Contains(got, "f/c.go") {
		t.Fatalf("change set %q lacks one side of the rename", got)
	}
}

func TestDefaultBasePrefersOriginMain(t *testing.T) {
	root := newRepo(t)
	git(t, root, "checkout", "-q", "-b", "feature")
	treetest.Write(t, root, map[string]string{"c/c.go": "package c\n\nfunc C() int { return 7 }\n"})
	git(t, root, "commit", "-q", "-am", "feature work")
	git(t, root, "update-ref", "refs/remotes/origin/main", "HEAD")
	want(t, run(t, options{root: root}))
}

func affectedIn(t *testing.T, bin, dir string, env []string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.Output()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return string(out), ee.ExitCode()
	} else if err != nil {
		t.Fatalf("affected %v: %v", args, err)
	}
	return string(out), 0
}

func TestWrappedCommandExitStatusPropagates(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("exits through sh")
	}
	bin := buildAffected(t)
	if _, code := affectedIn(t, bin, newRepo(t), nil, "-all", "--", "sh", "-c", "exit 3"); code != 3 {
		t.Fatalf("exit status %d, want the wrapped command's 3", code)
	}
}

func TestInfrastructureErrorExitsTwo(t *testing.T) {
	bin := buildAffected(t)
	dir := t.TempDir()
	if _, code := affectedIn(t, bin, dir, []string{"GIT_CEILING_DIRECTORIES=" + filepath.Dir(dir)}); code != 2 {
		t.Fatalf("outside a repository: exit status %d, want 2", code)
	}
}

func TestEnvironmentSpellsTheFlags(t *testing.T) {
	bin := buildAffected(t)
	root := newRepo(t)
	git(t, root, "checkout", "-q", "-b", "feature")
	treetest.Write(t, root, map[string]string{"c/c.go": "package c\n\nfunc C() int { return 7 }\n"})
	git(t, root, "commit", "-q", "-am", "feature work")
	git(t, root, "branch", "-q", "other", "HEAD")
	git(t, root, "checkout", "-q", "main")
	treetest.Write(t, root, map[string]string{"f/f.go": "package f\n\nfunc F() int { return 60 }\n"})
	git(t, root, "commit", "-q", "-am", "main moves")
	git(t, root, "checkout", "-q", "feature")
	lines := func(out string) []string {
		var got []string
		for l := range strings.FieldsSeq(out) {
			got = append(got, strings.TrimPrefix(l, "example.com/m/"))
		}
		return got
	}
	for _, tc := range []struct {
		name string
		env  []string
		want []string
	}{
		{"GOFASTR_TEST_ALL", []string{"GOFASTR_TEST_ALL=1", "GOFASTR_AFFECTED_BASE=other"}, []string{"a", "b", "c", "d", "e", "f"}},
		{"GOFASTR_AFFECTED_BASE", []string{"GOFASTR_AFFECTED_BASE=other"}, nil},
		{"GOFASTR_AFFECTED_DIFF_BASE", []string{"GOFASTR_AFFECTED_BASE=main", "GOFASTR_AFFECTED_DIFF_BASE=1"}, []string{"c", "d", "f"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, code := affectedIn(t, bin, root, tc.env)
			if code != 0 {
				t.Fatalf("exit status %d", code)
			}
			if got := lines(out); !slices.Equal(got, tc.want) {
				t.Fatalf("affected = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestTestEmbedSelectsThePackage(t *testing.T) {
	root := newRepo(t)
	treetest.Write(t, root, map[string]string{
		"t/t.go":         "package t\n",
		"t/t_test.go":    "package t\n\nimport _ \"embed\"\n\n//go:embed golden/*\nvar golden string\n",
		"t/golden/a.txt": "a\n",
		"t/golden/b.go":  "package golden\n",
	})
	want(t, run(t, options{root: root, files: []string{"t/golden/a.txt"}}), "t", "t/golden")
}

func TestExternalTestOfAnImporterIsSelected(t *testing.T) {
	root := newRepo(t)
	treetest.Write(t, root, map[string]string{
		"x/x.go":      "package x\n",
		"x/x_test.go": "package x_test\n\nimport (\n\t\"testing\"\n\n\t\"example.com/m/b\"\n)\n\nfunc TestX(t *testing.T) { _ = b.B() }\n",
	})
	want(t, run(t, options{root: root, files: []string{"a/a.go"}}), "a", "b", "e", "x")
}

func TestLibraryPathInAStringIsNoEdge(t *testing.T) {
	root := newRepo(t)
	treetest.Write(t, root, map[string]string{
		"h/h.go":      "package h\n",
		"h/h_test.go": "package h\n\nimport \"testing\"\n\nfunc TestH(t *testing.T) { _ = \"example.com/m/f\" }\n",
	})
	want(t, run(t, options{root: root, files: []string{"f/f.go"}}), "f")
}

func TestTestReadsStarStaysInOneSegment(t *testing.T) {
	root := newRepo(t)
	treetest.Write(t, root, map[string]string{
		"w/w.go":      "package w\n",
		"w/w_test.go": "package w\n\n//gofastr:test-reads cfg/*.yml\n\nimport \"testing\"\n\nfunc TestW(t *testing.T) {}\n",
	})
	want(t, run(t, options{root: root, files: []string{"cfg/a.yml"}}), "w")
	want(t, run(t, options{root: root, files: []string{"cfg/a/b.yml"}}))
}

func TestCoverageDirFlagPrintsTheExplicitSetting(t *testing.T) {
	bin := buildAffected(t)
	out, code := affectedIn(t, bin, newRepo(t), []string{coverageroot.AxeDirEnv + "=/elsewhere"}, "-coverage-dir")
	if code != 0 || strings.TrimSpace(out) != "/elsewhere" {
		t.Fatalf("-coverage-dir printed %q (exit %d), want the explicit /elsewhere", out, code)
	}
}

// Linux refuses an environment string over MAX_ARG_STRLEN, 128 KiB with its NUL.
func TestChangedFilesFitOneEnvString(t *testing.T) {
	if n := len(testscope.ChangedEnv) + 1 + maxChangedEnv + 1; n > 128<<10 {
		t.Fatalf("a full %s string is %d bytes, over Linux's 128 KiB limit", testscope.ChangedEnv, n)
	}
}

// Under CGO_ENABLED=0 a file importing "C" is not built, so the package differs from a cgo build.
func TestFilesDifferFromCountsCgoFiles(t *testing.T) {
	root := newRepo(t)
	treetest.Write(t, root, map[string]string{
		"k/k.go":   "package k\n\nfunc K() int { return 1 }\n",
		"k/cgo.go": "package k\n\nimport \"C\"\n\nfunc KC() int { return 2 }\n",
	})
	t.Setenv("GOOS", "linux")
	t.Setenv("GOARCH", "amd64")
	t.Setenv("CGO_ENABLED", "0")
	want(t, run(t, options{root: root, all: true, differFrom: []string{"CGO_ENABLED=1"}}), "k")
}

func mainInProcess(t *testing.T, stdin string, args ...string) (stdout, stderr string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stdin")
	if err := os.WriteFile(path, []byte(stdin), 0o600); err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	oldIn, oldArgs, oldFlags := os.Stdin, os.Args, flag.CommandLine
	defer func() {
		os.Stdin, os.Args, flag.CommandLine = oldIn, oldArgs, oldFlags
		in.Close()
	}()
	os.Stdin, os.Args = in, append([]string{"affected"}, args...)
	flag.CommandLine = flag.NewFlagSet("affected", flag.ExitOnError)
	stderr = outputtest.Stderr(t, func() { stdout = outputtest.Stdout(t, main) })
	return stdout, stderr
}

func TestMainSpellsTheSelectionOrRunsTheCommand(t *testing.T) {
	t.Chdir(newRepo(t))
	t.Setenv(coverageroot.AxeDirEnv, "/elsewhere")
	const m = "example.com/m/"
	for _, tc := range []struct {
		name, stdin  string
		args         []string
		stdout, note string
	}{
		{"files flag", "", []string{"-files", "a/a.go,f/f.go"}, m + "a\n" + m + "b\n" + m + "e\n" + m + "f\n", ""},
		{"files on stdin", "  c/c.go \n\n  \n", []string{"-files", "-"}, m + "c\n" + m + "d\n", ""},
		{"dir format without an excluded path", "", []string{"-files", "c/c.go", "-format", "dir", "-exclude", "/d$"}, "./c\n", ""},
		{"match", "", []string{"-files", "c/c.go", "-match", "/d$"}, m + "d\n", ""},
		{"all-if-changed widens", "", []string{"-files", "scripts/run.sh", "-all-if-changed", "scripts/", "-match", "/[af]$"}, m + "a\n" + m + "f\n", ""},
		{"coverage dir", "", []string{"-coverage-dir"}, "/elsewhere\n", ""},
		{"no package differs from its own environment", "", []string{"-all", "-files-differ-from", "GOOS=" + runtime.GOOS}, "", ""},
		{"wrapped command", "", []string{"-files", "f/f.go", "go", "list", "-f", "{{.Name}}"}, "f\n", "affected: 1 package(s)\n"},
		{"wrapped command with nothing selected", "", []string{"-base", "HEAD", "go", "list"}, "", "affected: no packages affected, skipping: go list\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr := mainInProcess(t, tc.stdin, tc.args...)
			if stdout != tc.stdout || !strings.Contains(stderr, tc.note) {
				t.Errorf("stdout %q, stderr %q; want stdout %q and stderr containing %q", stdout, stderr, tc.stdout, tc.note)
			}
		})
	}
	if runtime.GOOS != "windows" && defaultMaxLine() != 0 {
		t.Errorf("defaultMaxLine = %d off Windows, want no limit", defaultMaxLine())
	}
}

func TestKeepBuildableFilter(t *testing.T) {
	all := []pkg{
		{ImportPath: "example.com/m/go", GoFiles: []string{"a.go"}},
		{ImportPath: "example.com/m/cgo", CgoFiles: []string{"c.go"}},
		{ImportPath: "example.com/m/testonly", TestGoFiles: []string{"t_test.go"}},
	}
	for _, tc := range []struct {
		name      string
		buildable bool
		want      []string
	}{
		{"disabled keeps test-only", false, []string{"example.com/m/cgo", "example.com/m/go", "example.com/m/testonly"}},
		{"enabled drops test-only and keeps go and cgo", true, []string{"example.com/m/cgo", "example.com/m/go"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := spell(options{buildable: tc.buildable}, keep(options{buildable: tc.buildable}, slices.Clone(all), nil))
			if !slices.Equal(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}
