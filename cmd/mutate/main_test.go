package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/mutate/guardmut"
)

// classify is the part of this tool that was wrong first: the original read
// every non-zero `go test` exit as "the mutant was caught", so a bad package
// pattern made the tool report a package as fully covered without running a
// single test. These cases are real `go test` output shapes.
func TestClassifyDistinguishesFailureFromNotRunning(t *testing.T) {
	exit := errors.New("exit status 1")

	cases := []struct {
		name   string
		err    error
		output string
		want   status
	}{
		{
			name:   "tests passed with the guard broken",
			err:    nil,
			output: "ok  \tgithub.com/x/y\t0.21s\n",
			want:   survivedStatus,
		},
		{
			name:   "a test failed",
			err:    exit,
			output: "--- FAIL: TestThing (0.00s)\n    x_test.go:12: boom\nFAIL\ngithub.com/x/y\t0.2s\n",
			want:   caughtStatus,
		},
		{
			name:   "package-level FAIL line only",
			err:    exit,
			output: "FAIL\tgithub.com/x/y\t0.21s\n",
			want:   caughtStatus,
		},
		{
			name:   "the mutant made the code panic",
			err:    exit,
			output: "panic: runtime error: index out of range [3] with length 2\n\ngoroutine 1 [running]:\n",
			want:   caughtStatus,
		},
		{
			name:   "the mutant did not compile",
			err:    exit,
			output: "# github.com/x/y\n./a.go:9:2: undefined: thing\nFAIL\tgithub.com/x/y [build failed]\n",
			want:   brokenStatus,
		},
		{
			name:   "the mutation orphaned a local",
			err:    exit,
			output: "# github.com/x/y\n./a.go:9:6: declared and not used: cond\n",
			want:   brokenStatus,
		},
	}
	for _, c := range cases {
		got, err := classify(c.err, c.output)
		if err != nil {
			t.Errorf("%s: unexpected error: %v", c.name, err)
			continue
		}
		if got != c.want {
			t.Errorf("%s: classify = %v, want %v", c.name, got, c.want)
		}
	}
}

// The failure that started this: `go test ./sqlite/` run from inside ./sqlite
// matches no package, exits non-zero, and reports neither a test failure nor a
// build error. Scoring it either way invents a result.
func TestClassifyRefusesToScoreAHarnessProblem(t *testing.T) {
	for _, output := range []string{
		"go: cannot find main module\n",
		"stat ./sqlite/: directory not found\n",
		"go: warning: \"./nope/...\" matched no packages\n",
		"",
	} {
		if _, err := classify(errors.New("exit status 1"), output); err == nil {
			t.Errorf("classify scored a harness problem instead of refusing: %q", output)
		} else if !strings.Contains(err.Error(), "harness problem") {
			t.Errorf("error should name this as a harness problem, got: %v", err)
		}
	}
}

// A mutant run killed at its wall-clock deadline is caught only when the
// test binary hit its own -timeout. Without that panic in the output the
// deadline went on the build, no test ran, and scoring it caught printed
// "N caught, 0 survived" for a slow machine (2026-10-27 I7).
func TestExpiredRunNeedsTheTestTimeout(t *testing.T) {
	hung := "panic: test timed out after 30s\n\trunning tests:\n\t\tTestX (30s)\n"
	if st, err := expiredVerdict(hung, time.Minute); err != nil || st != caughtStatus {
		t.Errorf("hung test binary: got (%v, %v), want caught", st, err)
	}
	for _, out := range []string{"", "# github.com/x/y\n", "ok  \tgithub.com/x/y\t0.10s\n"} {
		if _, err := expiredVerdict(out, time.Minute); err == nil {
			t.Errorf("deadline with no test timeout scored a verdict: %q", out)
		}
	}
}

// A -run pattern matching nothing makes go test exit ZERO. Read naively, every
// mutant then reads as survived and the whole run is a false alarm.
func TestClassifyRefusesAZeroExitThatRanNoTests(t *testing.T) {
	out := "testing: warning: no tests to run\nPASS\nok  \tgithub.com/x/y\t0.10s [no tests to run]\n"
	if _, err := classify(nil, out); err == nil {
		t.Error("classify accepted a run that executed no tests — every mutant would read as survived")
	}
}

// writeVerified guards the three ways a mutation run can silently prove
// nothing. Each check is invisible when it fails, the tests simply pass, so
// each needs its own case.
func TestWriteVerifiedCatchesEveryWayAMutationCanBeAFiction(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.go")
	original := []byte("package p\n")
	if err := os.WriteFile(path, original, 0o644); err != nil {
		t.Fatal(err)
	}

	t.Run("identical source is refused", func(t *testing.T) {
		err := writeVerified(path, original, original)
		if err == nil {
			t.Fatal("accepted a mutation that changed nothing — it would read as an uncaught guard")
		}
		if !strings.Contains(err.Error(), "identical") {
			t.Errorf("error should name the cause, got: %v", err)
		}
	})

	t.Run("a real mutation is written and confirmed", func(t *testing.T) {
		mutated := []byte("package p // changed\n")
		if err := writeVerified(path, original, mutated); err != nil {
			t.Fatalf("rejected a valid mutation: %v", err)
		}
		back, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(back) != string(mutated) {
			t.Errorf("file on disk = %q, want the mutant", back)
		}
	})

	t.Run("an unwritable path is refused, not scored", func(t *testing.T) {
		// A mutation that cannot be written must be an error. Treating the
		// failure as "no test caught it" would report the guard as uncovered
		// while the source was never touched.
		err := writeVerified(filepath.Join(dir, "no-such-dir", "a.go"), original, []byte("package q\n"))
		if err == nil {
			t.Fatal("accepted a write that could not have happened")
		}
		if !strings.Contains(err.Error(), "write mutant") {
			t.Errorf("error should name the write failure, got: %v", err)
		}
	})
}

// restore must put the file back byte for byte. The tool writes mutants into
// the real source tree, so a restore that drifts corrupts the repository.
func TestRestoreReturnsTheFileExactly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.go")
	original := []byte("package p\n\nfunc f() bool { return true }\n")
	if err := os.WriteFile(path, original, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeVerified(path, original, []byte("package p // mutant\n")); err != nil {
		t.Fatal(err)
	}
	restore(path, original)
	back, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(back) != string(original) {
		t.Errorf("restore left the file changed:\ngot  %q\nwant %q", back, original)
	}
}

// The third verdict bug in this tool's history, and the subtlest: the BROKEN
// arm scanned the whole `go test` stream for compiler-ish words, so a package
// whose tests legitimately LOG the words "syntax error", every package that
// exercises a database error path, had its genuinely caught mutants reported
// as BROKEN. It only showed up on full-package runs; -run narrowing hid it,
// which is how it survived a self-audit.
func TestClassifyIsNotFooledByApplicationLogOutput(t *testing.T) {
	exit := errors.New("exit status 1")

	cases := []struct {
		name   string
		output string
		want   status
	}{
		{
			name: "a test failure whose logs mention a syntax error",
			output: "crud: internal error: insert: SQL logic error: near \"(\": syntax error (1)\n" +
				"--- FAIL: TestEagerScopeFilters (0.01s)\n    gate_test.go:367: got filters\n" +
				"FAIL\ngithub.com/x/crud\t2.2s\n",
			want: caughtStatus,
		},
		{
			name:   "a test failure whose logs mention undefined and cannot use",
			output: "app: undefined: column\napp: cannot use value\n--- FAIL: TestThing (0.00s)\nFAIL\tgithub.com/x/y\t0.2s\n",
			want:   caughtStatus,
		},
		{
			name: "a test failure whose logs carry a build-failure header and diagnostic",
			output: "# github.com/x/y\nfile.go:1:2: undefined: thing\n" +
				"--- FAIL: TestThing (0.00s)\nFAIL\tgithub.com/x/y\t0.2s\n",
			want: caughtStatus,
		},
		// The remaining compile-error and bare-FAIL shapes are pinned
		// byte-for-byte by TestClassifyDistinguishesFailureFromNotRunning;
		// this test keeps only the cases its name promises: compiler-ish
		// words in APPLICATION LOG OUTPUT must not masquerade as a
		// compile failure.
	}
	for _, c := range cases {
		got, err := classify(exit, c.output)
		if err != nil {
			t.Errorf("%s: unexpected error: %v", c.name, err)
			continue
		}
		if got != c.want {
			t.Errorf("%s: classify = %v, want %v", c.name, got, c.want)
		}
	}
}

// isBuildFailure must key on structure, not vocabulary: a `# package` header
// followed by a compiler diagnostic, or go's own marker.
func TestIsBuildFailureKeysOnStructure(t *testing.T) {
	build := []string{
		"# github.com/x/y\n./a.go:9:2: undefined: thing\n",
		"FAIL\tgithub.com/x/y [build failed]\n",
		"FAIL\tgithub.com/x/y [setup failed]\n",
	}
	for _, out := range build {
		if !isBuildFailure(out) {
			t.Errorf("missed a build failure:\n%s", out)
		}
	}
	notBuild := []string{
		"app log: near \"(\": syntax error (1)\n--- FAIL: T (0.0s)\n",
		"# a heading that is not a package error\nsome prose\n",
		"ok  \tgithub.com/x/y\t0.2s\n",
		"--- FAIL: TestX\n    x_test.go:3: undefined: in a message\n",
	}
	for _, out := range notBuild {
		if isBuildFailure(out) {
			t.Errorf("called this a build failure:\n%s", out)
		}
	}
}

// The signal handler restores every mutated file and exits. Marking the run as
// stopping BEFORE restoring is what stops a write already in flight from
// landing afterwards. The mutex made the two data-race-free but did not order
// them against the filesystem, so a restore could be overwritten by the write
// it was racing and the process would exit with the mutant on disk.
func TestRestoreSetRefusesNewMutantsOnceStopping(t *testing.T) {
	rs := newRestoreSet()
	dir := t.TempDir()
	path := filepath.Join(dir, "a.go")
	original := []byte("package p\n")
	if err := os.WriteFile(path, original, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := rs.addAndWrite(path, original, []byte("package p // mutated\n")); err != nil {
		t.Fatalf("add before stopping should succeed: %v", err)
	}
	rs.stop()
	if !rs.stopped() {
		t.Error("stop() did not mark the set as stopping")
	}
	if err := rs.addAndWrite(filepath.Join(dir, "b.go"), original, []byte("package p // mutated\n")); err == nil {
		t.Error("a mutant was registered after the run began stopping — it could land after the restore")
	}

	// runAll must put back everything registered before the stop.
	if err := os.WriteFile(path, []byte("package p // mutant\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rs.runAll()
	back, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(back) != string(original) {
		t.Errorf("runAll left the file as %q, want the original", back)
	}
}

// restoreSet is touched from the signal goroutine and the main loop, so its
// invariants have to hold under -race.
func TestRestoreSetIsSafeUnderConcurrentUse(t *testing.T) {
	rs := newRestoreSet()
	dir := t.TempDir()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			p := filepath.Join(dir, fmt.Sprintf("f%d.go", n))
			_ = os.WriteFile(p, []byte("package p\n"), 0o644)
			for range 50 {
				if err := rs.addAndWrite(p, []byte("package p\n"), []byte("package p // m\n")); err == nil {
					rs.remove(p)
				}
			}
		}(i)
	}
	wg.Go(func() {
		for range 50 {
			rs.runAll()
			_ = rs.stopped()
		}
	})
	wg.Wait()
}

// A wildcard pattern makes `go list` print one record per package. The old
// parser took line 0 as the directory and every later line as a file name, so
// a second package's directory path became a "file" and the run died with
// `read <dir>/<abs path>` — an error that names neither the wildcard nor what
// it broke. This tool rewrites source files in place, so a mis-parsed file set
// is the one failure it must refuse before doing any work.
func TestPackageFilesRejectsAMultiPackagePattern(t *testing.T) {
	_, _, err := packageFiles(context.Background(), "github.com/DonaldMurillo/gofastr/cmd/...")
	if err == nil {
		t.Fatal("a wildcard matching several packages must be refused, not parsed")
	}
	for _, want := range []string{"matches", "one package at a time"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error must say why the pattern is refused, missing %q: %v", want, err)
		}
	}
}

// The single-package path still resolves, and the directory it returns is a
// directory rather than the first source file.
func TestPackageFilesResolvesOnePackage(t *testing.T) {
	dir, files, err := packageFiles(context.Background(), "github.com/DonaldMurillo/gofastr/cmd/mutate")
	if err != nil {
		t.Fatal(err)
	}
	if info, statErr := os.Stat(dir); statErr != nil || !info.IsDir() {
		t.Fatalf("dir = %q, want an existing directory (err %v)", dir, statErr)
	}
	if len(files) == 0 {
		t.Fatal("no Go files returned")
	}
	for _, f := range files {
		if filepath.IsAbs(f) {
			t.Errorf("file %q is absolute — that is a package directory read as a file name", f)
		}
		if !strings.HasSuffix(f, ".go") {
			t.Errorf("file %q is not a Go file", f)
		}
	}
}

func TestPackageFilesIncludesCgo(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("GOWORK", "off")
	t.Setenv("CGO_ENABLED", "1")
	if err := os.WriteFile("go.mod", []byte("module example.test/native\n\ngo 1.27\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("native.go", []byte("package native\nimport \"C\"\nfunc value(x C.int) int { return int(x) }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, files, err := packageFiles(t.Context(), ".")
	if err != nil || len(files) != 1 || files[0] != "native.go" {
		t.Fatalf("cgo package files = %v, %v", files, err)
	}
}

func TestModuleDirInWorkspace(t *testing.T) {
	root, want := moduleWorkspace(t)
	t.Chdir(want)
	pkg, source := workspacePackage(t, want)
	if got, err := moduleDir(t.Context(), pkg); err != nil || got != want {
		t.Fatalf("moduleDir = %q, %v, want only %q", got, err, want)
	}
	checkPackageMutation(t, root, "./second/pkg", pkg, source)
	checkPackageMutation(t, pkg, ".", pkg, source)
}

func TestMutationInReplacedModule(t *testing.T) {
	root, want := moduleWorkspace(t)
	pkg, source := workspacePackage(t, want)
	t.Setenv("GOWORK", "off")
	for _, tc := range []struct{ from, replacement string }{
		{root, "./second"},
		{filepath.Join(root, "first"), "../second"},
	} {
		mod := "module example.test/caller\n\ngo 1.27\nrequire example.test/second v0.0.0\nreplace example.test/second => " + tc.replacement + "\n"
		if err := os.WriteFile(filepath.Join(tc.from, "go.mod"), []byte(mod), 0o600); err != nil {
			t.Fatal(err)
		}
		checkPackageMutation(t, tc.from, "example.test/second/pkg", pkg, source)
		t.Run("only caller in workspace", func(t *testing.T) {
			work := filepath.Join(tc.from, "go.work")
			if err := os.WriteFile(work, []byte("go 1.27\nuse .\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("GOWORK", work)
			checkPackageMutation(t, tc.from, "example.test/second/pkg", pkg, source)
		})
	}
}

func moduleWorkspace(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	for _, name := range []string{"first", "second"} {
		dir := filepath.Join(root, name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.test/"+name+"\n\ngo 1.27\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	work := filepath.Join(root, "go.work")
	if err := os.WriteFile(work, []byte("go 1.27\nuse (\n ./first\n ./second\n)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOWORK", work)
	return root, filepath.Join(root, "second")
}

func workspacePackage(t *testing.T, want string) (string, string) {
	t.Helper()
	pkg := filepath.Join(want, "pkg")
	if err := os.Mkdir(pkg, 0o700); err != nil {
		t.Fatal(err)
	}
	const source = "package pkg\nfunc choose(x int) int { if x > 0 { return 1 }; return 0 }\n"
	for name, content := range map[string]string{
		"root_test.go":  "package second\nimport \"testing\"\nfunc TestRoot(t *testing.T) {}\n",
		"pkg/p.go":      source,
		"pkg/p_test.go": "package pkg\nimport \"testing\"\nfunc TestBoth(t *testing.T) { if choose(1) != 1 || choose(-1) != 0 { t.Fatal(\"wrong branch\") } }\n",
	} {
		if err := os.WriteFile(filepath.Join(want, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return pkg, source
}

func checkPackageMutation(t *testing.T, from, pattern, pkg, source string) {
	t.Helper()
	t.Run(pattern, func(t *testing.T) {
		t.Chdir(from)
		opts := options{file: "p.go", timeout: time.Minute}
		if code := runPackage(t.Context(), pattern, opts, newRestoreSet()); code != 0 {
			t.Errorf("mutation from %q exited %d, want both mutants caught", from, code)
		}
		if got, err := os.ReadFile(filepath.Join(pkg, "p.go")); err != nil || string(got) != source {
			t.Fatalf("mutated source was not restored: %s, %v", got, err)
		}
	})
}

// `go list -f` prints GoFiles as raw newline-delimited values, so a Go file
// whose NAME contains a newline split into two bogus entries and the tool then
// read and wrote paths that are not in the package. It writes the files it is
// handed, so acting on a mis-parsed set is the one thing it must never do.
//
// Only the filename half of this is reachable: the go command refuses a
// package directory containing a newline outright ("invalid package
// directory"), so Dir can never carry one. It reports such a FILENAME without
// complaint, which is what makes structured output necessary rather than
// merely tidier.
func TestPackageFilesHandlesANewlineInAFilename(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Skipf("the filesystem refuses this name: %v", err)
		}
	}
	write("go.mod", "module oddmod\n\ngo 1.27.0\n")
	write("a.go", "package odd\n\nfunc A() int { return 1 }\n")
	write("b\nc.go", "package odd\n\nfunc B() int { return 2 }\n")

	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(cwd) })

	gotDir, files, err := packageFiles(context.Background(), ".")
	if err != nil {
		t.Fatalf("packageFiles: %v", err)
	}
	if len(files) != 2 {
		t.Fatalf("files = %q, want the two real files: the newline split one name into two", files)
	}
	// The decisive check: every returned name must be a file that exists in
	// the reported directory. A line-wise parse yields names that do not, and
	// the tool would read and write them.
	for _, f := range files {
		if _, err := os.Stat(filepath.Join(gotDir, f)); err != nil {
			t.Errorf("returned file %q does not exist under %q: the tool would act on a path outside the package", f, gotDir)
		}
	}
}

func TestLineFilterTakesOnlyPositiveLineNumbers(t *testing.T) {
	var lines lineSet
	if err := lines.Set("3, 12"); err != nil || lines.String() != "3,12" || !lines.selects(12, 12) || lines.selects(4, 4) || !lines.selects(10, 13) || !lines.selects(2, 3) || lines.selects(4, 11) || lines.selects(13, 20) {
		t.Fatalf("Set(\"3, 12\") = %v, lines %v", err, lines)
	}
	for _, bad := range []string{"0", "-2", "x", "3,", ""} {
		var l lineSet
		if err := l.Set(bad); err == nil {
			t.Errorf("Set(%q) accepted %v; want a refusal", bad, l)
		}
	}
}

func TestReportPrintsEveryVerdictAndFailsOnAnyMiss(t *testing.T) {
	g := guardmut.Guard{File: "a.go", Line: 3, Kind: guardmut.Never, Cond: "x > 0"}
	for _, tc := range []struct {
		name    string
		st      status
		verbose bool
		line    string
		code    int
	}{
		{"caught quiet", caughtStatus, false, "", 0},
		{"caught verbose", caughtStatus, true, "  caught    a.go:3 never(x > 0)\n", 0},
		{"survived", survivedStatus, false, "  SURVIVED  a.go:3 never(x > 0)\n", 1},
		{"broken", brokenStatus, false, "  BROKEN    a.go:3 never(x > 0): mutant did not compile; nothing was proven\n", 1},
	} {
		var tl tally
		var out, errOut bytes.Buffer
		tl.record(&out, tc.st, g, tc.verbose)
		if out.String() != tc.line {
			t.Errorf("%s: record printed %q, want %q", tc.name, out.String(), tc.line)
		}
		if code := report(&out, &errOut, tl, options{}); code != tc.code {
			t.Errorf("%s: report exit %d, want %d\n%s", tc.name, code, tc.code, out.String())
		}
	}
}
