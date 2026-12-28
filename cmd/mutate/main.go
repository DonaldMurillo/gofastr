// Command mutate breaks the conditional guards in one package, one at a time,
// both ways (never fires, always fires), and reports each mutant no test
// notices as SURVIVED and each that does not compile as BROKEN.
//
//	go run ./cmd/mutate ./sqlite/                       # whole package
//	go run ./cmd/mutate -file engine.go ./sqlite/       # one file
//	go run ./cmd/mutate -line 2520 -file engine.go ./sqlite/
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/mutate/guardmut"
	"github.com/DonaldMurillo/gofastr/internal/primitives"
)

func main() {
	os.Exit(run())
}

type options struct {
	file    string
	lines   lineSet
	run     string
	err     bool
	timeout time.Duration
	verbose bool
}

type tally struct{ caught, survived, broken int }

func run() int {
	var opts options
	flag.StringVar(&opts.file, "file", "", "only mutate guards in the file with this base name")
	flag.Var(&opts.lines, "line", "only mutate the guards whose condition covers one of these lines (comma-separated; may repeat)")
	flag.StringVar(&opts.run, "run", "", "pass -run to go test (narrows the suite per mutant)")
	flag.BoolVar(&opts.err, "err", false, "also mutate `if err != nil` guards (noisy: error paths are rarely asserted)")
	flag.DurationVar(&opts.timeout, "timeout", 10*time.Minute, "per-mutant test timeout")
	flag.BoolVar(&opts.verbose, "v", false, "print every mutant, not just survivors")
	flag.Parse()
	if flag.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: mutate [flags] <package>")
		flag.PrintDefaults()
		return 2
	}
	pkg := flag.Arg(0)

	// Signals are handled before the lock is taken, so no signal can end
	// the process between taking the lock and releasing it.
	restoreAll := newRestoreSet()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, stopSignals...)
	defer signal.Stop(sigs)
	var caught atomic.Value
	go watchSignals(sigs, &caught, restoreAll, cancel)
	code := runPackage(ctx, pkg, opts, restoreAll)
	if restoreAll.stopped() {
		restoreAll.interrupt()
		fmt.Fprintf(os.Stderr, "\ninterrupted (%s): source files restored\n", caught.Load())
		return 130
	}
	return code
}

// killGrace is how long a cancelled go test has to stop on SIGINT, and so
// remove its work directory, before its process group is killed.
var killGrace = 2 * time.Second

// hurry is closed by a second stop signal, so a cancelled go test is
// killed at once instead of after killGrace.
var hurry = make(chan struct{})

func watchSignals(sigs <-chan os.Signal, caught *atomic.Value, restoreAll *restoreSet, cancel func()) {
	caught.Store(<-sigs)
	restoreAll.stop()
	cancel()
	<-sigs
	close(hurry)
}

// runPackage holds the package lock for the whole run; a signal cancels
// ctx, which kills the go test in flight, and the run returns through
// the deferred unlock like any other.
func runPackage(ctx context.Context, pkg string, opts options, restoreAll *restoreSet) int {
	fail := func(err error) int {
		if ctx.Err() == nil {
			fmt.Fprintln(os.Stderr, err)
		}
		return 1
	}
	dir, files, err := packageFiles(ctx, pkg)
	if err != nil {
		return fail(err)
	}

	unlock, err := lockPackage(dir)
	if err != nil {
		return fail(err)
	}
	defer unlock()
	lockTaken()

	root, err := moduleDir(ctx, dir)
	if err != nil {
		return fail(err)
	}
	rel, err := filepath.Rel(root, dir)
	if err != nil {
		return fail(err)
	}
	pkg = "./" + filepath.ToSlash(rel)

	if err := checkBaseline(ctx, pkg, opts.run, root, opts.timeout); err != nil {
		return fail(err)
	}

	var t tally
	for _, name := range files {
		if opts.file != "" && filepath.Base(name) != opts.file {
			continue
		}
		if err := mutateFile(ctx, filepath.Join(dir, name), name, pkg, root, opts, restoreAll, &t); err != nil {
			return fail(err)
		}
	}
	return report(os.Stdout, os.Stderr, t, opts)
}

func mutateFile(ctx context.Context, path, name, pkg, root string, opts options, restoreAll *restoreSet, t *tally) error {
	original, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	defer restore(path, original)
	guards, err := guardmut.Find(name, original, guardmut.Options{SkipErrNil: !opts.err})
	if err != nil {
		return err
	}
	for _, g := range guards {
		if !opts.lines.selects(g.Line, g.EndLine) {
			continue
		}
		status, err := runMutant(ctx, path, original, g, pkg, opts.run, root, opts.timeout, restoreAll)
		if err != nil {
			return err
		}
		t.record(os.Stdout, status, g, opts.verbose)
	}
	return nil
}

func (t *tally) record(w io.Writer, st status, g guardmut.Guard, verbose bool) {
	switch st {
	case caughtStatus:
		t.caught++
		if verbose {
			fmt.Fprintf(w, "  caught    %s\n", g)
		}
	case brokenStatus:
		t.broken++
		fmt.Fprintf(w, "  BROKEN    %s: mutant did not compile; nothing was proven\n", g)
	case survivedStatus:
		t.survived++
		fmt.Fprintf(w, "  SURVIVED  %s\n", g)
	}
}

func report(stdout, stderr io.Writer, t tally, opts options) int {
	fmt.Fprintf(stdout, "\n%d caught, %d survived, %d broken\n", t.caught, t.survived, t.broken)
	if (opts.file != "" || len(opts.lines) > 0) && t.caught+t.survived+t.broken == 0 {
		fmt.Fprintf(stderr, "no guards matched -file=%q -line=%s\n", opts.file, opts.lines.String())
		return 1
	}
	if t.survived > 0 || t.broken > 0 {
		fmt.Fprintln(stdout, "\nA SURVIVED guard is one no test distinguishes. Either add the case that\n"+
			"separates it from the guards around it, or delete the guard as redundant.")
		return 1
	}
	return 0
}

type lineSet []int

func (l *lineSet) String() string {
	parts := make([]string, len(*l))
	for i, n := range *l {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, ",")
}

func (l *lineSet) Set(v string) error {
	for part := range strings.SplitSeq(v, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil || n < 1 {
			return fmt.Errorf("line %q is not a positive line number", part)
		}
		*l = append(*l, n)
	}
	return nil
}

func (l lineSet) selects(from, to int) bool {
	return len(l) == 0 || slices.ContainsFunc(l, func(n int) bool { return n >= from && n <= to })
}

type status int

const (
	caughtStatus status = iota
	survivedStatus
	brokenStatus
)

func runMutant(parent context.Context, path string, original []byte, g guardmut.Guard, pkg, run, moduleRoot string, timeout time.Duration, pending *restoreSet) (status, error) {
	mutated, err := guardmut.Apply(original, g)
	if err != nil {
		return 0, err
	}
	if err := pending.addAndWrite(path, original, mutated); err != nil {
		return 0, fmt.Errorf("%s: %w", g, err)
	}
	defer func() {
		restore(path, original)
		pending.remove(path)
	}()

	ctx, cancel := context.WithTimeout(parent, timeout+baselineBuildGrace)
	defer cancel()
	cmd, err := newGoTest(ctx, moduleRoot, testArgs(pkg, run, timeout))
	if err != nil {
		return 0, fmt.Errorf("%s: %w", g, err)
	}
	out, testErr := cmd.CombinedOutput()
	cmd.finish(ctx)
	if parent.Err() != nil {
		return 0, fmt.Errorf("%s: %w", g, parent.Err())
	}
	if ctx.Err() != nil {
		st, err := expiredVerdict(string(out), timeout+baselineBuildGrace)
		if err != nil {
			return 0, fmt.Errorf("%s: %w", g, err)
		}
		return st, nil
	}
	st, err := classify(testErr, string(out))
	if err != nil {
		return 0, fmt.Errorf("%s: %w", g, err)
	}
	return st, nil
}

func expiredVerdict(output string, limit time.Duration) (status, error) {
	if strings.Contains(output, "panic: test timed out") {
		return caughtStatus, nil
	}
	return 0, fmt.Errorf("go test ran past %s without the test binary timing out, so no test ran; "+
		"this is a harness problem, not a mutation result:\n%s", limit, truncate(output))
}

func writeVerified(path string, original, mutated []byte) error {
	if string(mutated) == string(original) {
		return errors.New("mutation produced identical source; it would read as an uncaught guard")
	}
	if err := os.WriteFile(path, mutated, 0o644); err != nil { //gofastr:allow(worldreadable) path is the module's own source file, read by the driver before the mutant is written (main.go runLoop); 0644 is the checkout's own mode and the file exists, so the mode never applies at create
		return fmt.Errorf("write mutant: %w", err)
	}
	back, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("re-read mutant: %w", err)
	}
	if string(back) != string(mutated) {
		return errors.New("mutant did not land on disk; the run would prove nothing")
	}
	return nil
}

// baselineBuildGrace is the head-room every go test run gets on top of
// -timeout for loading, compiling and vetting before the test binary exists.
const baselineBuildGrace = 5 * time.Minute

func testArgs(pkg, run string, timeout time.Duration) []string {
	args := []string{"test", pkg, "-count=1", fmt.Sprintf("-timeout=%s", timeout)}
	if run != "" {
		args = append(args, "-run", run)
	}
	return args
}

var newGoTest = goTest

// lockTaken runs right after the package lock is taken; a test sets it to
// signal the run inside that window.
var lockTaken = func() {}

// goTestCmd is a go test command and the process group it runs in.
type goTestCmd struct {
	*exec.Cmd
	group *processGroup
}

func goTest(ctx context.Context, moduleRoot string, args []string) (*goTestCmd, error) {
	group, err := newProcessGroup()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = moduleRoot
	cmd.Env = primitives.ProjectEnv(cmd)
	cmd.WaitDelay = killGrace + 3*time.Second
	group.adopt(cmd)
	return &goTestCmd{Cmd: cmd, group: group}, nil
}

// finish runs after the go test's Wait and releases its process group,
// killing what is left of it when ctx ended the run: a process the test
// started that outlived go.
func (c *goTestCmd) finish(ctx context.Context) {
	c.group.release(ctx.Err() != nil)
}

func goList(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "go", append([]string{"list"}, args...)...)
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

func checkBaseline(parent context.Context, pkg, run, moduleRoot string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(parent, timeout+baselineBuildGrace)
	defer cancel()
	cmd, err := newGoTest(ctx, moduleRoot, testArgs(pkg, run, timeout))
	if err != nil {
		return err
	}
	out, err := cmd.CombinedOutput()
	cmd.finish(ctx)
	if parent.Err() != nil {
		return parent.Err()
	}
	if ctx.Err() != nil {
		return fmt.Errorf("the baseline suite did not finish within %s (build plus -timeout=%s), so no verdict below would mean anything:\n%s",
			timeout+baselineBuildGrace, timeout, truncate(string(out)))
	}
	if err != nil {
		return fmt.Errorf("the suite is not green under -timeout=%s before any mutation, so no verdict below would mean anything:\n%s",
			timeout, truncate(string(out)))
	}
	if strings.Contains(string(out), "no tests to run") || strings.Contains(string(out), "[no test files]") {
		return fmt.Errorf("the baseline run executed no tests; every guard would be reported as uncovered:\n%s", truncate(string(out)))
	}
	return nil
}

var compilerDiagnostic = regexp.MustCompile(`(?m)^[^\s]+\.go:\d+:\d+: `)

func isBuildFailure(output string) bool {
	if strings.Contains(output, "[build failed]") || strings.Contains(output, "[setup failed]") {
		return true
	}
	lines := strings.Split(output, "\n")
	for i, line := range lines {
		if !strings.HasPrefix(line, "# ") {
			continue
		}
		for _, next := range lines[i+1:] {
			trimmed := strings.TrimSpace(next)
			if trimmed == "" {
				continue
			}
			return compilerDiagnostic.MatchString(trimmed)
		}
	}
	return false
}

func classify(exitErr error, output string) (status, error) {
	if exitErr == nil {
		if strings.Contains(output, "warning: no tests to run") ||
			strings.Contains(output, "testing: warning: no tests to run") {
			return 0, fmt.Errorf("go test matched no tests; every mutant would read as survived:\n%s", truncate(output))
		}
		return survivedStatus, nil
	}
	if strings.Contains(output, "--- FAIL") {
		return caughtStatus, nil
	}
	if isBuildFailure(output) {
		return brokenStatus, nil
	}
	switch {
	case strings.Contains(output, "\nFAIL\t"),
		strings.HasPrefix(output, "FAIL\t"),
		strings.Contains(output, "panic: "):
		return caughtStatus, nil
	}
	return 0, fmt.Errorf("go test failed without reporting a test failure or a build error; "+
		"this is a harness problem, not a mutation result:\n%s", truncate(output))
}

type restoreSet struct {
	mu       sync.Mutex
	files    map[string][]byte
	stopping bool
}

func newRestoreSet() *restoreSet { return &restoreSet{files: map[string][]byte{}} }

func (r *restoreSet) addAndWrite(path string, original, mutated []byte) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopping {
		return errors.New("run is stopping; refusing to write another mutant")
	}
	if err := writeVerified(path, original, mutated); err != nil {
		return err
	}
	r.files[path] = original
	return nil
}

func (r *restoreSet) stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopping = true
}

func (r *restoreSet) stopped() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stopping
}

func (r *restoreSet) remove(path string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.files, path)
}

func (r *restoreSet) interrupt() {
	r.stop()
	r.runAll()
}

func (r *restoreSet) runAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for path, original := range r.files {
		restore(path, original)
		delete(r.files, path)
	}
}

func lockPackage(dir string) (func(), error) {
	path := filepath.Join(dir, ".mutate.lock")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		if os.IsExist(err) {
			return nil, fmt.Errorf("another mutate run holds %s.\n"+
				"If a run is active, wait; concurrent runs read each other's mutants as their baseline.\n"+
				"If none is active, the previous run was killed and MAY HAVE LEFT A MUTANT IN THE SOURCE.\n"+
				"Check `git status` / `git diff` for the package and restore it before removing the lock:\n"+
				"a fresh run would otherwise adopt that mutant as the original and write it back permanently.", path)
		}
		return nil, fmt.Errorf("create lock: %w", err)
	}
	_ = f.Close()
	return func() { _ = os.Remove(path) }, nil
}

func restore(path string, original []byte) {
	if err := os.WriteFile(path, original, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "CRITICAL: could not restore %s: %v\n", path, err)
	}
}

func moduleDir(ctx context.Context, packageDir string) (string, error) {
	cmd := goList(ctx, "-m", "-f", "{{.Dir}}")
	cmd.Dir = packageDir
	cmd.Env = append(cmd.Environ(), "GOWORK=off")
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("locate module root: %w", err)
	}
	root := strings.TrimRight(string(out), "\r\n")
	if rel, err := filepath.Rel(root, packageDir); err != nil || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("no active Go module contains %s", packageDir)
	}
	return root, nil
}

func truncate(s string) string {
	const max = 600
	if len(s) > max {
		return s[:max] + "…"
	}
	return s
}

func packageFiles(ctx context.Context, pkg string) (string, []string, error) {
	out, err := goList(ctx, "-json", pkg).Output()
	if err != nil {
		return "", nil, fmt.Errorf("go list %s: %w", pkg, err)
	}
	type listPkg struct {
		Dir      string
		GoFiles  []string
		CgoFiles []string
	}
	dec := json.NewDecoder(bytes.NewReader(out))
	var pkgs []listPkg
	for {
		var p listPkg
		if err := dec.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			return "", nil, fmt.Errorf("go list %s: parse: %w", pkg, err)
		}
		pkgs = append(pkgs, p)
	}
	if len(pkgs) == 0 {
		return "", nil, fmt.Errorf("no Go packages matched %s", pkg)
	}
	if len(pkgs) > 1 {
		dirs := make([]string, 0, len(pkgs))
		for _, p := range pkgs {
			dirs = append(dirs, p.Dir)
		}
		return "", nil, fmt.Errorf("pattern %s matches %d packages (%s) — mutate rewrites source in place and takes one package at a time; name it directly",
			pkg, len(dirs), strings.Join(dirs, ", "))
	}
	files := append(pkgs[0].GoFiles, pkgs[0].CgoFiles...)
	if len(files) == 0 {
		return "", nil, fmt.Errorf("no Go files in %s", pkg)
	}
	return pkgs[0].Dir, files, nil
}
