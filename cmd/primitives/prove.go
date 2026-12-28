package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"go/build"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/mutate/guardmut"
	"github.com/DonaldMurillo/gofastr/internal/primitives"
)

type proveTarget struct {
	File      string
	Lines     []int
	Guards    int
	Tests     []string
	Elsewhere []string
	Excluded  bool
}

type proveArgs struct {
	base     string
	planOnly bool
}

type proveTally struct{ proven, unproven, unnamed, excluded int }

// notifySignals is a var so a test can hand prove a signal without
// sending one to its own process.
var notifySignals = primitives.NotifySignals

func parseProveArgs(args []string) (proveArgs, bool) {
	var a proveArgs
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--plan":
			a.planOnly = true
		case args[i] == "--base" && primitives.HasRevision(args, i):
			i++
			a.base = args[i]
		default:
			return a, false
		}
	}
	return a, true
}

func prove(c *primitives.Registry, args []string, stdout, stderr io.Writer) int {
	a, ok := parseProveArgs(args)
	if !ok {
		fmt.Fprintln(stderr, "usage: primitives prove [--base <ref>] [--plan]")
		return 2
	}
	targets, err := a.targets(c)
	if err != nil {
		fmt.Fprintf(stderr, "primitives: %v\n", err)
		return 2
	}
	bin := ""
	var sigs <-chan os.Signal
	if !a.planOnly && slices.ContainsFunc(targets, func(t proveTarget) bool { return len(t.Tests) > 0 }) {
		var stop func()
		sigs, stop = notifySignals()
		defer stop()
		tmp, err := os.MkdirTemp("", "primitives-prove-")
		if err != nil {
			fmt.Fprintf(stderr, "primitives: %v\n", err)
			return 2
		}
		defer os.RemoveAll(tmp)
		if bin, err = buildMutate(c.Root, tmp, sigs); errors.Is(err, primitives.ErrProveInterrupted) {
			fmt.Fprintln(stderr, "primitives prove: interrupted while building the mutation tool")
			return 130
		} else if err != nil {
			fmt.Fprintf(stderr, "primitives: %v\n", err)
			return 2
		}
	}
	n, ok := proveAll(c.Root, bin, targets, a.planOnly, sigs, stdout, stderr)
	if !ok {
		fmt.Fprintln(stderr, "primitives prove: interrupted; every file mutate was changing is restored")
		return 130
	}
	if a.planOnly {
		fmt.Fprintf(stdout, "primitives prove: %d file(s) with changed guards against %s (plan only)", len(targets), a.base)
	} else {
		fmt.Fprintf(stdout, "primitives prove: %d file(s) with changed guards against %s: %d proven, %d with a guard no named test catches, %d with no named test in the package",
			len(targets), a.base, n.proven, n.unproven, n.unnamed)
	}
	fmt.Fprintf(stdout, ", %d left out by build constraints\n", n.excluded)
	if n.unproven+n.unnamed > 0 {
		return 1
	}
	return 0
}

// proveAll reports false when a signal stopped the run.
func proveAll(root, bin string, targets []proveTarget, planOnly bool, sigs <-chan os.Signal, stdout, stderr io.Writer) (proveTally, bool) {
	var n proveTally
	for _, t := range targets {
		select {
		case <-sigs:
			return n, false
		default:
		}
		o := proveOne(root, bin, t, planOnly, sigs, stdout, stderr)
		if o == outcomeInterrupted {
			return n, false
		}
		n.add(o)
	}
	return n, true
}

func (a *proveArgs) targets(c *primitives.Registry) ([]proveTarget, error) {
	if a.base == "" {
		a.base = defaultBaseRef(c.Root)
		if a.base == "HEAD" && unbornHead(c.Root) {
			files, err := initialFiles(c.Root)
			if err != nil {
				return nil, err
			}
			a.base = "the empty tree"
			changed := make(map[string][]int, len(files))
			for _, file := range files {
				changed[file] = nil
			}
			return provePlan(c, changed)
		}
	}
	changed, err := changedLines(c.Root, a.base)
	if err != nil {
		return nil, err
	}
	return provePlan(c, changed)
}

type proveOutcome int

const (
	outcomePlanned proveOutcome = iota
	outcomeProven
	outcomeUnproven
	outcomeUnnamed
	outcomeExcluded
	outcomeInterrupted
)

func (n *proveTally) add(o proveOutcome) {
	switch o {
	case outcomeProven:
		n.proven++
	case outcomeUnproven:
		n.unproven++
	case outcomeUnnamed:
		n.unnamed++
	case outcomeExcluded:
		n.excluded++
	}
}

func proveOne(root, bin string, t proveTarget, planOnly bool, sigs <-chan os.Signal, stdout, stderr io.Writer) proveOutcome {
	fmt.Fprintf(stdout, "%s: %d guard(s) on changed lines %s\n", t.File, t.Guards, joinInts(t.Lines))
	if t.Excluded {
		fmt.Fprintf(stdout, "  SKIPPED  the build constraints leave this file out on %s/%s; run prove where it builds\n", runtime.GOOS, runtime.GOARCH)
		return outcomeExcluded
	}
	if len(t.Tests) == 0 {
		dir, _ := path.Split(t.File)
		fmt.Fprintf(stdout, "  UNPROVEN  no test the registry names for this file runs in ./%s\n", dir)
		if len(t.Elsewhere) > 0 {
			fmt.Fprintf(stdout, "  named in other packages, which mutate does not run: %s\n", strings.Join(t.Elsewhere, ", "))
		}
		return outcomeUnnamed
	}
	fmt.Fprintf(stdout, "  tests: %s\n", strings.Join(t.Tests, ", "))
	if planOnly {
		return outcomePlanned
	}
	if err := runMutate(bin, root, t, sigs, stdout, stderr); errors.Is(err, primitives.ErrProveInterrupted) {
		return outcomeInterrupted
	} else if err != nil {
		fmt.Fprintf(stdout, "  UNPROVEN  %v\n", err)
		return outcomeUnproven
	}
	return outcomeProven
}

func provePlan(c *primitives.Registry, changed map[string][]int) ([]proveTarget, error) {
	tree, err := os.OpenRoot(c.Root)
	if err != nil {
		return nil, err
	}
	defer tree.Close()
	var out []proveTarget
	for _, file := range slices.Sorted(maps.Keys(changed)) {
		if !provable(c.Root, file) {
			continue
		}
		t, err := planFile(c, tree, file, changed[file])
		if err != nil {
			return nil, err
		}
		if t.Guards > 0 {
			out = append(out, t)
		}
	}
	return out, nil
}

func planFile(c *primitives.Registry, tree *os.Root, file string, changed []int) (proveTarget, error) {
	src, err := tree.ReadFile(file)
	if err != nil {
		return proveTarget{}, err
	}
	picked, err := changedGuards(file, src, changed)
	if err != nil || len(picked) == 0 {
		return proveTarget{}, err
	}
	t := proveTarget{File: file, Lines: slices.Compact(picked), Guards: len(picked)}
	if !builds(c.Root, file, src) {
		t.Excluded = true
		return t, nil
	}
	t.Tests, t.Elsewhere = namedTests(c, file)
	return t, nil
}

func provable(root, file string) bool {
	if !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") || ignoredGoPath(path.Dir(file)) {
		return false
	}
	return enclosingModule(root, filepath.Join(root, filepath.FromSlash(path.Dir(file)))) == root
}

// builds judges the build constraints on src, the bytes already read
// through the repository's os.Root, so MatchFile opens nothing itself.
func builds(root, file string, src []byte) bool {
	ctx := build.Default
	ctx.GOOS, ctx.GOARCH = runtime.GOOS, runtime.GOARCH
	ctx.OpenFile = func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(src)), nil }
	match, err := ctx.MatchFile(filepath.Join(root, filepath.FromSlash(path.Dir(file))), path.Base(file))
	return err == nil && match
}

func changedGuards(file string, src []byte, changed []int) ([]int, error) {
	guards, err := guardmut.Find(file, src, guardmut.Options{SkipErrNil: true})
	if err != nil {
		return nil, err
	}
	var picked []int
	for _, g := range guards {
		if g.Kind == guardmut.Never && touches(changed, g.Line, g.EndLine) {
			picked = append(picked, g.Line)
		}
	}
	return picked, nil
}

func touches(changed []int, from, to int) bool {
	if changed == nil {
		return true
	}
	return slices.ContainsFunc(changed, func(l int) bool { return l >= from && l <= to })
}

func namedTests(c *primitives.Registry, file string) (here, elsewhere []string) {
	var invariants []primitives.Invariant
	for _, p := range c.Chain(file) {
		invariants = append(invariants, p.Invariants...)
	}
	for _, a := range c.AppliedTo(file) {
		invariants = append(invariants, a.Invariant)
	}
	dir := path.Dir(file)
	for _, inv := range invariants {
		for _, e := range inv.EnforcedBy {
			i := strings.LastIndex(e.Ref, ".")
			if !e.IsGoTest() || i < 0 {
				continue
			}
			if e.Ref[:i] == dir {
				here = append(here, e.Ref[i+1:])
			} else {
				elsewhere = append(elsewhere, e.Ref)
			}
		}
	}
	slices.Sort(here)
	slices.Sort(elsewhere)
	return slices.Compact(here), slices.Compact(elsewhere)
}

func mutateBinaryName() string {
	if runtime.GOOS == "windows" {
		return "mutate.exe"
	}
	return "mutate"
}

var buildMutate = func(root, dir string, sigs <-chan os.Signal) (string, error) {
	if err := primitives.CopyModuleFiles(root, dir); err != nil {
		return "", err
	}
	bin := filepath.Join(dir, mutateBinaryName())
	modfile := "-modfile=" + filepath.Join(dir, "go.mod")
	var output bytes.Buffer
	build := func(mode string) error {
		output.Reset()
		cmd := exec.Command("go", "build", "-mod="+mode, modfile, "-o", bin, "github.com/DonaldMurillo/gofastr/cmd/mutate")
		cmd.Dir = root
		cmd.Env = primitives.ToolEnv(cmd)
		cmd.Stdout, cmd.Stderr = &output, &output
		return primitives.RunProofCommand(cmd, sigs)
	}
	err := build("readonly")
	if err != nil && !errors.Is(err, primitives.ErrProveInterrupted) && primitives.MissingDependencies(output.String()) {
		err = build("mod")
	}
	if err != nil {
		return "", fmt.Errorf("build cmd/mutate: %w\n%s", err, &output)
	}
	return bin, nil
}

var runMutate = func(bin, root string, t proveTarget, sigs <-chan os.Signal, stdout, stderr io.Writer) error {
	quoted := make([]string, len(t.Tests))
	for i, name := range t.Tests {
		quoted[i] = regexp.QuoteMeta(name)
	}
	cmd := exec.Command(bin, "-file", path.Base(t.File), "-line", joinInts(t.Lines),
		"-run", "^("+strings.Join(quoted, "|")+")$", "./"+path.Dir(t.File)+"/")
	cmd.Dir = root
	cmd.Env = primitives.ProjectEnv(cmd)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := primitives.RunProofCommand(cmd, sigs); err != nil {
		return fmt.Errorf("mutate: %w", err)
	}
	return nil
}

func changedLines(root, base string) (map[string][]int, error) {
	git := func(args ...string) ([]byte, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
		}
		return out, nil
	}
	mb, err := git("merge-base", base, "HEAD")
	if err != nil {
		return nil, fmt.Errorf("--base %s shares no commit with HEAD here; fetch it or pass another ref (%w)", base, err)
	}
	diff, err := git("diff", "--relative", "-U0", "--no-color", "--no-ext-diff", "--no-renames",
		"--src-prefix=a/", "--dst-prefix=b/", strings.TrimSpace(string(mb)), "--", "*.go")
	if err != nil {
		return nil, err
	}
	out, err := parseZeroContextDiff(diff)
	if err != nil {
		return nil, err
	}
	untracked, err := git("ls-files", "--others", "--exclude-standard", "-z", "--", "*.go")
	if err != nil {
		return nil, err
	}
	for name := range strings.SplitSeq(string(untracked), "\x00") {
		if name != "" {
			out[name] = nil
		}
	}
	return out, nil
}

var hunkHeader = regexp.MustCompile(`^@@ -\d+(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

func parseZeroContextDiff(diff []byte) (map[string][]int, error) {
	p := diffParser{out: map[string][]int{}}
	sc := bufio.NewScanner(bytes.NewReader(diff))
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		if err := p.line(sc.Text()); err != nil {
			return nil, err
		}
	}
	return p.out, nil
}

// diffParser reads a zero-context diff one line at a time; body counts
// the lines of the current hunk still to come, which are never headers.
type diffParser struct {
	out  map[string][]int
	file string
	body int
}

func (p *diffParser) line(line string) error {
	if p.body > 0 {
		if !strings.HasPrefix(line, `\`) {
			p.body--
		}
		return nil
	}
	if strings.HasPrefix(line, "+++ ") {
		name, err := newSideName(line)
		p.file = name
		return err
	}
	lines, old, ok := hunkLines(line)
	if !ok {
		return nil
	}
	p.body = old + len(lines)
	if p.file == "" {
		return nil
	}
	if _, seen := p.out[p.file]; !seen {
		p.out[p.file] = []int{}
	}
	p.out[p.file] = append(p.out[p.file], lines...)
	return nil
}

func newSideName(line string) (string, error) {
	rest := strings.TrimSuffix(strings.TrimPrefix(line, "+++ "), "\t")
	if rest == "/dev/null" {
		return "", nil
	}
	if strings.HasPrefix(rest, `"`) {
		rest, _ = strconv.Unquote(rest)
	}
	name, ok := strings.CutPrefix(rest, "b/")
	if !ok || name == "" {
		return "", fmt.Errorf("diff names a file prove cannot read: %q", line)
	}
	return name, nil
}

// hunkLines reads a hunk header: the new-side lines it covers and how
// many old-side lines its body removes.
func hunkLines(line string) ([]int, int, bool) {
	m := hunkHeader.FindStringSubmatch(line)
	if m == nil {
		return nil, 0, false
	}
	start, _ := strconv.Atoi(m[2])
	lines := []int{}
	for l := start; l < start+hunkCount(m[3]); l++ {
		lines = append(lines, l)
	}
	return lines, hunkCount(m[1]), true
}

func hunkCount(s string) int {
	if s == "" {
		return 1
	}
	n, _ := strconv.Atoi(s)
	return n
}

func joinInts(ns []int) string {
	parts := make([]string, len(ns))
	for i, n := range ns {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, ",")
}
