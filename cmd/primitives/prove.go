package main

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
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

var mutateCommand = []string{"go", "run", "./cmd/mutate"}

func prove(c *primitives.Registry, args []string, stdout, stderr io.Writer) int {
	base, planOnly := "origin/main", false
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--plan":
			planOnly = true
		case args[i] == "--base" && i+1 < len(args):
			i++
			base = args[i]
		default:
			fmt.Fprintln(stderr, "usage: primitives prove [--base <ref>] [--plan]")
			return 2
		}
	}
	changed, err := changedLines(c.Root, base)
	if err != nil {
		fmt.Fprintf(stderr, "primitives: %v\n", err)
		return 2
	}
	targets, err := provePlan(c, changed)
	if err != nil {
		fmt.Fprintf(stderr, "primitives: %v\n", err)
		return 2
	}
	var proven, unproven, unnamed int
	for _, t := range targets {
		fmt.Fprintf(stdout, "%s: %d guard(s) on changed lines %s\n", t.File, t.Guards, joinInts(t.Lines))
		if len(t.Tests) == 0 {
			fmt.Fprintf(stdout, "  UNPROVEN  no test the registry names for this file runs in ./%s/\n", path.Dir(t.File))
			if len(t.Elsewhere) > 0 {
				fmt.Fprintf(stdout, "  named in other packages, which mutate does not run: %s\n", strings.Join(t.Elsewhere, ", "))
			}
			unnamed++
			continue
		}
		fmt.Fprintf(stdout, "  tests: %s\n", strings.Join(t.Tests, ", "))
		if planOnly {
			continue
		}
		if err := runMutate(c.Root, t, stdout, stderr); err != nil {
			fmt.Fprintf(stdout, "  UNPROVEN  %v\n", err)
			unproven++
			continue
		}
		proven++
	}
	if planOnly {
		fmt.Fprintf(stdout, "primitives prove: %d file(s) with changed guards against %s (plan only)\n", len(targets), base)
		if unnamed > 0 {
			return 1
		}
		return 0
	}
	fmt.Fprintf(stdout, "primitives prove: %d file(s) with changed guards against %s: %d proven, %d with a guard no named test catches, %d with no named test in the package\n",
		len(targets), base, proven, unproven, unnamed)
	if unproven > 0 || unnamed > 0 {
		return 1
	}
	return 0
}

func provePlan(c *primitives.Registry, changed map[string][]int) ([]proveTarget, error) {
	var out []proveTarget
	for _, file := range slices.Sorted(func(yield func(string) bool) {
		for f := range changed {
			if !yield(f) {
				return
			}
		}
	}) {
		if !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") || testdataPath(file) {
			continue
		}
		dir := filepath.Join(c.Root, filepath.FromSlash(path.Dir(file)))
		if enclosingModule(c.Root, dir) != c.Root {
			continue
		}
		src, err := os.ReadFile(filepath.Join(c.Root, filepath.FromSlash(file)))
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		guards, err := guardmut.Find(file, src, guardmut.Options{SkipErrNil: true})
		if err != nil {
			return nil, err
		}
		var picked []int
		for _, g := range guards {
			if g.Kind == guardmut.Never && touches(changed[file], g.Line, g.EndLine) {
				picked = append(picked, g.Line)
			}
		}
		if len(picked) == 0 {
			continue
		}
		tests, elsewhere := namedTests(c, file)
		out = append(out, proveTarget{File: file, Lines: slices.Compact(picked), Guards: len(picked), Tests: tests, Elsewhere: elsewhere})
	}
	return out, nil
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
			if e.Kind != primitives.KindTest {
				continue
			}
			i := strings.LastIndex(e.Ref, ".")
			if i < 0 {
				continue
			}
			if e.Ref[:i] == dir {
				if !slices.Contains(here, e.Ref[i+1:]) {
					here = append(here, e.Ref[i+1:])
				}
			} else if !slices.Contains(elsewhere, e.Ref) {
				elsewhere = append(elsewhere, e.Ref)
			}
		}
	}
	slices.Sort(here)
	slices.Sort(elsewhere)
	return here, elsewhere
}

var runMutate = func(root string, t proveTarget, stdout, stderr io.Writer) error {
	quoted := make([]string, len(t.Tests))
	for i, name := range t.Tests {
		quoted[i] = regexp.QuoteMeta(name)
	}
	args := append(slices.Clone(mutateCommand[1:]),
		"-file", path.Base(t.File), "-line", joinInts(t.Lines),
		"-run", "^("+strings.Join(quoted, "|")+")$", "./"+path.Dir(t.File)+"/")
	cmd := exec.Command(mutateCommand[0], args...)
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
	if _, err := git("rev-parse", "--verify", "--quiet", base); err != nil {
		base = "HEAD"
	}
	mb, err := git("merge-base", base, "HEAD")
	if err != nil {
		return nil, err
	}
	diff, err := git("diff", "-U0", "--no-color", "--no-ext-diff", "--no-renames", strings.TrimSpace(string(mb)), "--", "*.go")
	if err != nil {
		return nil, err
	}
	out := parseZeroContextDiff(diff)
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

func parseZeroContextDiff(diff []byte) map[string][]int {
	out := map[string][]int{}
	file := ""
	sc := bufio.NewScanner(bytes.NewReader(diff))
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "+++ "):
			file = ""
			if name, ok := strings.CutPrefix(line, "+++ b/"); ok {
				file = name
			}
		case strings.HasPrefix(line, "@@ ") && file != "":
			m := hunkHeader.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			start, _ := strconv.Atoi(m[1])
			count := 1
			if m[2] != "" {
				count, _ = strconv.Atoi(m[2])
			}
			lines := out[file]
			for l := start; l < start+count; l++ {
				lines = append(lines, l)
			}
			if lines == nil {
				lines = []int{}
			}
			out[file] = lines
		}
	}
	return out
}

func joinInts(ns []int) string {
	parts := make([]string, len(ns))
	for i, n := range ns {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, ",")
}
