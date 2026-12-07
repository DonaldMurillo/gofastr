package main

import (
	"bufio"
	"bytes"
	"fmt"
	"go/build"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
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
}

type proveArgs struct {
	base     string
	planOnly bool
}

type proveTally struct{ proven, unproven, unnamed int }

func parseProveArgs(args []string) (proveArgs, bool) {
	a := proveArgs{base: "origin/main"}
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--plan":
			a.planOnly = true
		case args[i] == "--base" && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-"):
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
	targets, err := proveTargets(c, a.base)
	if err != nil {
		fmt.Fprintf(stderr, "primitives: %v\n", err)
		return 2
	}
	bin := ""
	if !a.planOnly && slices.ContainsFunc(targets, func(t proveTarget) bool { return len(t.Tests) > 0 }) {
		tmp, err := os.MkdirTemp("", "primitives-prove-")
		if err != nil {
			fmt.Fprintf(stderr, "primitives: %v\n", err)
			return 2
		}
		defer os.RemoveAll(tmp)
		if bin, err = buildMutate(c.Root, tmp); err != nil {
			fmt.Fprintf(stderr, "primitives: %v\n", err)
			return 2
		}
	}
	var n proveTally
	for _, t := range targets {
		n.add(proveOne(c.Root, bin, t, a.planOnly, stdout, stderr))
	}
	if a.planOnly {
		fmt.Fprintf(stdout, "primitives prove: %d file(s) with changed guards against %s (plan only)\n", len(targets), a.base)
	} else {
		fmt.Fprintf(stdout, "primitives prove: %d file(s) with changed guards against %s: %d proven, %d with a guard no named test catches, %d with no named test in the package\n",
			len(targets), a.base, n.proven, n.unproven, n.unnamed)
	}
	if n.unproven+n.unnamed > 0 {
		return 1
	}
	return 0
}

func proveTargets(c *primitives.Registry, base string) ([]proveTarget, error) {
	changed, err := changedLines(c.Root, base)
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
)

func (n *proveTally) add(o proveOutcome) {
	switch o {
	case outcomeProven:
		n.proven++
	case outcomeUnproven:
		n.unproven++
	case outcomeUnnamed:
		n.unnamed++
	}
}

func proveOne(root, bin string, t proveTarget, planOnly bool, stdout, stderr io.Writer) proveOutcome {
	fmt.Fprintf(stdout, "%s: %d guard(s) on changed lines %s\n", t.File, t.Guards, joinInts(t.Lines))
	if len(t.Tests) == 0 {
		fmt.Fprintf(stdout, "  UNPROVEN  no test the registry names for this file runs in ./%s/\n", path.Dir(t.File))
		if len(t.Elsewhere) > 0 {
			fmt.Fprintf(stdout, "  named in other packages, which mutate does not run: %s\n", strings.Join(t.Elsewhere, ", "))
		}
		return outcomeUnnamed
	}
	fmt.Fprintf(stdout, "  tests: %s\n", strings.Join(t.Tests, ", "))
	if planOnly {
		return outcomePlanned
	}
	if err := runMutate(bin, root, t, stdout, stderr); err != nil {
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
		picked, err := changedGuards(tree, file, changed[file])
		if err != nil {
			return nil, err
		}
		if len(picked) == 0 {
			continue
		}
		tests, elsewhere := namedTests(c, file)
		out = append(out, proveTarget{File: file, Lines: slices.Compact(picked), Guards: len(picked), Tests: tests, Elsewhere: elsewhere})
	}
	return out, nil
}

func provable(root, file string) bool {
	if !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") || testdataPath(file) {
		return false
	}
	dir := filepath.Join(root, filepath.FromSlash(path.Dir(file)))
	if enclosingModule(root, dir) != root {
		return false
	}
	match, err := build.Default.MatchFile(dir, path.Base(file))
	return err == nil && match
}

func changedGuards(tree *os.Root, file string, changed []int) ([]int, error) {
	src, err := tree.ReadFile(file)
	if err != nil {
		return nil, err
	}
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
			if e.Kind != primitives.KindTest || i < 0 {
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

var buildMutate = func(root, dir string) (string, error) {
	bin := filepath.Join(dir, "mutate")
	cmd := exec.Command("go", "build", "-o", bin, "./cmd/mutate")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("build cmd/mutate: %w\n%s", err, out)
	}
	return bin, nil
}

var runMutate = func(bin, root string, t proveTarget, stdout, stderr io.Writer) error {
	quoted := make([]string, len(t.Tests))
	for i, name := range t.Tests {
		quoted[i] = regexp.QuoteMeta(name)
	}
	cmd := exec.Command(bin, "-file", path.Base(t.File), "-line", joinInts(t.Lines),
		"-run", "^("+strings.Join(quoted, "|")+")$", "./"+path.Dir(t.File)+"/")
	cmd.Dir = root
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Run(); err != nil {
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
	diff, err := git("diff", "-U0", "--no-color", "--no-ext-diff", "--no-renames",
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

var hunkHeader = regexp.MustCompile(`^@@ -\d+(?:,\d+)? \+(\d+)(?:,(\d+))? @@`)

func parseZeroContextDiff(diff []byte) (map[string][]int, error) {
	out := map[string][]int{}
	file := ""
	sc := bufio.NewScanner(bytes.NewReader(diff))
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "+++ ") {
			name, err := newSideName(line)
			if err != nil {
				return nil, err
			}
			file = name
			continue
		}
		lines, ok := hunkLines(line)
		if !ok || file == "" {
			continue
		}
		if _, seen := out[file]; !seen {
			out[file] = []int{}
		}
		out[file] = append(out[file], lines...)
	}
	return out, nil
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

func hunkLines(line string) ([]int, bool) {
	m := hunkHeader.FindStringSubmatch(line)
	if m == nil {
		return nil, false
	}
	start, _ := strconv.Atoi(m[1])
	count := 1
	if m[2] != "" {
		count, _ = strconv.Atoi(m[2])
	}
	var lines []int
	for l := start; l < start+count; l++ {
		lines = append(lines, l)
	}
	return lines, true
}

func joinInts(ns []int) string {
	parts := make([]string, len(ns))
	for i, n := range ns {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, ",")
}
