package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/primitives"
)

type checkNorthStar struct {
	ID        string          `json:"id"`
	Summary   string          `json:"summary"`
	Decisions []checkDecision `json:"decisions,omitempty"`
}

type checkDecision struct {
	ID       string `json:"id"`
	Decision string `json:"decision"`
}

type checkTwin struct {
	Job    string   `json:"job"`
	Status string   `json:"status,omitempty"`
	Why    string   `json:"why"`
	Sites  []string `json:"sites"`
	Parity []string `json:"parity,omitempty"`
}

type checkNotice struct {
	Owner string `json:"owner"`
	Text  string `json:"text"`
}

type checkReport struct {
	Scope       string                        `json:"scope"`
	Changed     []string                      `json:"changed"`
	Problems    []string                      `json:"problems,omitempty"`
	RuleEdits   []primitives.RuleEdit         `json:"rule_edits,omitempty"`
	NorthStars  []checkNorthStar              `json:"north_stars,omitempty"`
	Twins       []checkTwin                   `json:"twins,omitempty"`
	Notices     []checkNotice                 `json:"notices,omitempty"`
	ManualGates []primitives.ManualGateNotice `json:"manual_gates,omitempty"`
	Judged      []primitives.Check            `json:"judged,omitempty"`
}

func checkCmd(c *primitives.Registry, findings []primitives.Finding, args []string, stdout, stderr io.Writer) int {
	opts, ok := primitives.ParseCheckArgs(args)
	if !ok {
		fmt.Fprintln(stderr, "usage: primitives "+primitives.CheckUsage)
		return 2
	}
	scope := checkScope(c.Root, opts)
	report := checkReport{Scope: scope, Changed: []string{}, Problems: findingMessages(findings)}
	if !primitives.HasRegistryErrors(findings) {
		changed, err := resolveCheckFiles(c.Root, opts, scope, c.DirectivePrefixes())
		if err != nil {
			fmt.Fprintf(stderr, "primitives: %v\n", err)
			return 2
		}
		report = buildCheckReport(c, opts, scope, changed, findings)
	}
	if err := writeCheckReport(stdout, report, opts.AsJSON); err != nil {
		fmt.Fprintf(stderr, "primitives: %v\n", err)
		return 2
	}
	if len(report.Problems) > 0 {
		return 1
	}
	return 0
}

func checkScope(root string, opts primitives.CheckOptions) string {
	if opts.Staged {
		return "staged"
	}
	if opts.DiffSpec != "" {
		return opts.DiffSpec
	}
	if opts.Base != "" {
		return opts.Base
	}
	return defaultBaseRef(root)
}

func resolveCheckFiles(root string, opts primitives.CheckOptions, scope string, directivePrefixes []string) ([]string, error) {
	if opts.Staged {
		return gitNameOnly(root, "diff", "--relative", "--no-renames", "--cached", "--name-only", "-z")
	}
	if opts.DiffSpec != "" {
		return gitNameOnly(root, "diff", "--relative", "--no-renames", "--name-only", "-z", opts.DiffSpec, "--")
	}
	base, files, err := branchChanges(root, scope)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(files, func(file string) bool { return commentOnly(root, base, file, directivePrefixes...) }), nil
}

func defaultBaseRef(root string) string {
	if err := exec.Command("git", "-C", root, "rev-parse", "--verify", "--quiet", "origin/main").Run(); err == nil {
		return "origin/main"
	}
	return "HEAD"
}

func gitNameOnly(root string, args ...string) ([]string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	seen := map[string]bool{}
	for name := range strings.SplitSeq(string(out), "\x00") {
		if name != "" {
			seen[name] = true
		}
	}
	return slices.Sorted(maps.Keys(seen)), nil
}

func buildCheckReport(c *primitives.Registry, opts primitives.CheckOptions, scope string, changed []string, findings []primitives.Finding) checkReport {
	problems := lintAndStaleProblems(c, append(findings, registryFindings(c, opts.Strict)...))
	problems = append(problems, coChangeProblems(c, opts, scope, changed)...)
	report := checkReport{
		Scope:       scope,
		Changed:     changed,
		Problems:    problems,
		RuleEdits:   collectRuleEdits(c.Root, opts, scope, changed),
		NorthStars:  collectCheckNorthStars(c, changed),
		Twins:       collectCheckTwins(c, changed),
		ManualGates: c.ManualGates(changed),
		Judged:      c.Checks(changed),
	}
	for _, n := range docsNotices(c, changed, nil) {
		report.Notices = append(report.Notices, checkNotice{Owner: n.primitive, Text: n.text})
	}
	return report
}

func coChangeProblems(c *primitives.Registry, opts primitives.CheckOptions, scope string, changed []string) []string {
	type pair struct{ before, after []byte }
	cache := map[string]pair{}
	load := func(file string) pair {
		if p, ok := cache[file]; ok {
			return p
		}
		b, a := readRuleVersions(c.Root, opts, scope, file)
		p := pair{before: b, after: a}
		cache[file] = p
		return p
	}
	beforeFn := func(file string) ([]byte, error) { return load(file).before, nil }
	afterFn := func(file string) ([]byte, error) { return load(file).after, nil }
	var out []string
	for _, v := range c.EvaluateCoChange(changed, beforeFn, afterFn) {
		msg := fmt.Sprintf("obligation co_change (%s, when=%s) triggered by %s: none of [%s] changed",
			v.Primitive, v.When, strings.Join(v.TriggerBy, ", "), strings.Join(v.Targets, ", "))
		if v.Why != "" {
			msg += " — " + v.Why
		}
		out = append(out, msg)
	}
	return out
}

func collectRuleEdits(root string, opts primitives.CheckOptions, scope string, changed []string) []primitives.RuleEdit {
	var edits []primitives.RuleEdit
	for _, file := range primitives.RuleFiles(changed) {
		before, after := readRuleVersions(root, opts, scope, file)
		edits = append(edits, primitives.DiffRules(file, before, after)...)
	}
	return edits
}

func readRuleVersions(root string, opts primitives.CheckOptions, scope, file string) (before, after []byte) {
	read := func(ref string) []byte {
		data, _ := gitShowFile(root, ref, file)
		return data
	}
	if opts.Staged {
		return read("HEAD"), read("")
	}
	if left, right, ok := resolveRangeEndpoints(root, opts.DiffSpec); ok {
		return read(left), read(right)
	}
	beforeRef := scope
	if opts.DiffSpec == "" {
		beforeRef = branchBase(root, scope)
	}
	before = read(beforeRef)
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, nil
	}
	defer dir.Close()
	after, err = dir.ReadFile(file)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return before, after
}

func resolveRangeEndpoints(root, spec string) (left, right string, ok bool) {
	if a, b, ok := strings.Cut(spec, "..."); ok {
		a, b = defaultHead(a), defaultHead(b)
		return gitMergeBase(root, a, b), b, true
	}
	if a, b, ok := strings.Cut(spec, ".."); ok {
		return defaultHead(a), defaultHead(b), true
	}
	return "", "", false
}

func defaultHead(ref string) string {
	if ref == "" {
		return "HEAD"
	}
	return ref
}

func branchChanges(root, ref string) (base string, files []string, err error) {
	base = branchBase(root, ref)
	files, err = changedFiles(root, base)
	if err != nil || base == ref {
		return base, files, err
	}
	fromTip, err := changedFiles(root, ref)
	return base, slices.DeleteFunc(files, func(file string) bool { return !slices.Contains(fromTip, file) }), err
}

func branchBase(root, ref string) string {
	if exec.Command("git", "-C", root, "rev-parse", "--verify", "--quiet", "MERGE_HEAD").Run() == nil {
		return gitMergeBase(root, ref, "HEAD", "MERGE_HEAD")
	}
	return gitMergeBase(root, ref, "HEAD")
}

func gitMergeBase(root, a string, others ...string) string {
	cmd := exec.Command("git", append([]string{"merge-base", a}, others...)...)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return a
	}
	return strings.TrimSpace(string(out))
}

func gitShowFile(root, ref, file string) ([]byte, error) {
	return exec.Command("git", "-C", root, "show", ref+":./"+file).Output()
}

func collectCheckNorthStars(c *primitives.Registry, changed []string) []checkNorthStar {
	seen := map[string]bool{}
	var out []checkNorthStar
	for _, file := range changed {
		for _, ns := range c.NorthStarsForFile(file) {
			if seen[ns.ID] {
				continue
			}
			seen[ns.ID] = true
			entry := checkNorthStar{ID: ns.ID, Summary: ns.Summary}
			for _, d := range ns.Decisions {
				if d.Status == primitives.StatusSuperseded {
					continue
				}
				entry.Decisions = append(entry.Decisions, checkDecision{ID: d.ID, Decision: d.Decision})
			}
			out = append(out, entry)
		}
	}
	slices.SortFunc(out, func(a, b checkNorthStar) int { return strings.Compare(a.ID, b.ID) })
	return out
}

func collectCheckTwins(c *primitives.Registry, changed []string) []checkTwin {
	seen := map[string]bool{}
	var out []checkTwin
	for _, file := range changed {
		for _, twin := range c.TwinsOf(file) {
			if seen[twin.Job] {
				continue
			}
			seen[twin.Job] = true
			entry := checkTwin{Job: twin.Job, Status: twin.Status, Why: twin.Why}
			for _, s := range twin.Sites {
				entry.Sites = append(entry.Sites, fmt.Sprintf("%s: %s", s.Path, s.Note))
			}
			for _, p := range twin.Parity {
				entry.Parity = append(entry.Parity, p.Value)
			}
			out = append(out, entry)
		}
	}
	return out
}

func writeCheckReport(w io.Writer, report checkReport, asJSON bool) error {
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	}
	var buf bytes.Buffer
	writeCheckProblems(&buf, report.Problems)
	writeCheckRuleEdits(&buf, report.RuleEdits)
	writeCheckTwins(&buf, report.Twins)
	writeCheckNotices(&buf, report.Notices)
	writeCheckManualGates(&buf, report.ManualGates)
	writeCheckJudged(&buf, report.Judged, report.Notices)
	writeCheckNorthStars(&buf, report.NorthStars)
	_, err := w.Write(buf.Bytes())
	return err
}

func writeCheckManualGates(w io.Writer, gates []primitives.ManualGateNotice) {
	if len(gates) == 0 {
		return
	}
	fmt.Fprintln(w, "MANUAL GATES (subjective — verify outside static checks):")
	for _, g := range gates {
		fmt.Fprintf(w, "  - %s [%s]: %s\n", g.Primitive, g.Surface, g.Instruction)
	}
	fmt.Fprintln(w)
}

func writeCheckProblems(w io.Writer, problems []string) {
	if len(problems) == 0 {
		return
	}
	fmt.Fprintln(w, "REGISTRY PROBLEMS (blocking):")
	for _, p := range problems {
		fmt.Fprintf(w, "  - %s\n", p)
	}
	fmt.Fprintln(w)
}

func writeCheckRuleEdits(w io.Writer, edits []primitives.RuleEdit) {
	var rules, code []primitives.RuleEdit
	for _, e := range edits {
		if e.Kind == "code" {
			code = append(code, e)
		} else {
			rules = append(rules, e)
		}
	}
	if len(rules) > 0 {
		fmt.Fprintln(w, "RULE / DECISION EDITS (escalate unless the user explicitly approved changing these):")
		for _, e := range rules {
			fmt.Fprintf(w, "  - %s %s %s/%s (%s)\n", e.Change, e.Kind, e.Owner, e.ID, e.File)
		}
		fmt.Fprintln(w)
	}
	if len(code) > 0 {
		fmt.Fprintln(w, "REMOVED CODE REFERENCES (verify intentional move or removal):")
		for _, e := range code {
			fmt.Fprintf(w, "  - %s %s %s/%s (%s)\n", e.Change, e.Kind, e.Owner, e.ID, e.File)
		}
		fmt.Fprintln(w)
	}
}

func writeCheckTwins(w io.Writer, twins []checkTwin) {
	if len(twins) == 0 {
		return
	}
	fmt.Fprintln(w, "TWINS (same job in several places — verify all sites stay in lockstep):")
	for _, t := range twins {
		fmt.Fprintf(w, "  - %s\n", t.Job)
		for _, s := range t.Sites {
			fmt.Fprintf(w, "      site: %s\n", s)
		}
		for _, p := range t.Parity {
			fmt.Fprintf(w, "      parity: %s\n", p)
		}
	}
	fmt.Fprintln(w)
}

func writeCheckNotices(w io.Writer, notices []checkNotice) {
	if len(notices) == 0 {
		return
	}
	fmt.Fprintln(w, "APPLIED RULES, DOCS, AND ON_CHANGE OBLIGATIONS:")
	for _, n := range notices {
		fmt.Fprintf(w, "  - %s\n", strings.ReplaceAll(n.Text, "\n", "\n    "))
	}
	fmt.Fprintln(w)
}

func writeCheckJudged(w io.Writer, judged []primitives.Check, notices []checkNotice) {
	shown := map[string]bool{}
	for _, n := range notices {
		shown[n.Owner] = true
	}
	var extra []primitives.Check
	for _, j := range judged {
		if !shown[j.Primitive+"/"+j.Invariant] {
			extra = append(extra, j)
		}
	}
	if len(extra) == 0 {
		return
	}
	fmt.Fprintln(w, "JUDGED INVARIANTS (yes = violation):")
	for _, j := range extra {
		fmt.Fprintf(w, "  - %s/%s (%s): %s\n    Ask: %s\n", j.Primitive, j.Invariant, strings.Join(j.Files, ", "), j.Rule, j.Question)
		for _, s := range j.Sites {
			loc := fmt.Sprintf("%s:%d", s.File, s.Line)
			if s.Func != "" {
				loc += " (" + s.Func + ")"
			}
			fmt.Fprintf(w, "    Site: %s: %s\n", loc, s.Snippet)
		}
	}
	fmt.Fprintln(w)
}

func writeCheckNorthStars(w io.Writer, stars []checkNorthStar) {
	if len(stars) == 0 {
		return
	}
	fmt.Fprintln(w, "GOVERNING NORTH STARS:")
	for _, ns := range stars {
		fmt.Fprintf(w, "  - %s: %s\n", ns.ID, ns.Summary)
		for _, d := range ns.Decisions {
			fmt.Fprintf(w, "      %s: %s\n", d.ID, d.Decision)
		}
	}
}
