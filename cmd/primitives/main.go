// primitives reads the primitives registry under primitives/ (format:
// primitives/README.md).
//
//	primitives                  list the north stars (or top-level primitives with --all)
//	primitives about <work>...  context on how we work and what is already built for a type of work
//	primitives for <path>...    what governs these files: owner chain, twins, applied rules, north stars
//	primitives show <id>        one north star or primitive's details and its children
//	primitives lint [--strict]  check references and policies, overriding primitives.strict: false with --strict
//	primitives install-hooks    install the local pre-commit hook in a scaffolded project
//	primitives gen [--check]    write the generated files, or fail when they are stale
//	primitives check [--strict] [--staged | --base <ref> | --range <a...b>] [--json]
//	                            harness-agnostic check: lint, gen --check, and the review
//	                            packet (twins, docs, on_change, judged rules, north stars)
//	primitives hook             PostToolUse (Claude Code, Codex, omp) or PreInvocation
//	                            (Antigravity) hook: tells the agent, once per session, what
//	                            else does the job of a file it changed
//	primitives stop             Stop hook (Claude Code, Codex, Antigravity, omp): sends the
//	                            agent back while changed packages fail vet/tests or rules
//	primitives judge [--json] [--ref <ref>] [--base <ref> | <path>...]
//	                            list the judged questions that apply to the changed files
//	primitives prove [--base <ref>] [--plan]
//	                            break each guard the change adds or edits and run the tests
//	                            the registry names for its file against it
//	primitives assurance [id] [--json]
//	                            report verification tiers across the registry, a north star, or a primitive
//	primitives plan [--json] <task>...
//	                            build a grounded work plan, conflicts, twins, docs, and obligations
//	primitives compile-rule [--json] [--primitive <id>] <english>...
//	                            lower plain English into a check or obligation YAML snippet
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/atomicfile"
	"github.com/DonaldMurillo/gofastr/internal/primitives"
)

func main() {
	os.Exit(runCLI(os.Args[1:]))
}

func runCLI(args []string) int {
	root, tree, err := primitives.CommandRoot(args)
	if err == primitives.ErrCheckUsage {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if err != nil {
		return fail(err)
	}
	if tree != "" {
		index, cleanup, err := primitives.PinIndex(root, tree)
		if err != nil {
			return fail(err)
		}
		defer cleanup()
		if err := os.Setenv("GIT_INDEX_FILE", index); err != nil {
			return fail(err)
		}
		if err := os.Setenv("GIT_NO_REPLACE_OBJECTS", "1"); err != nil {
			return fail(err)
		}
	}
	return run(root, args, os.Stdin, os.Stdout, os.Stderr)
}

func fail(err error) int {
	fmt.Fprintf(os.Stderr, "primitives: %v\n", err)
	return 2
}

func run(root string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	cmd := "list"
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	if cmd == "lint" && len(args) != 0 && !slices.Equal(args, []string{"--strict"}) {
		fmt.Fprintln(stderr, "usage: primitives lint [--strict]")
		return 2
	}
	if (cmd == "hook" || cmd == "stop" || cmd == "install-hooks") && len(args) != 0 {
		fmt.Fprintf(stderr, "usage: primitives %s\n", cmd)
		return 2
	}
	tree, cleanup, err := commandTree(root, cmd, args)
	if err != nil {
		fmt.Fprintf(stderr, "primitives: %v\n", err)
		return 2
	}
	defer cleanup()
	c, findings, err := primitives.Load(tree)
	if err != nil {
		fmt.Fprintf(stderr, "primitives: %v\n", err)
		if cmd == "stop" {
			return stopUnreadable(err, stdin, stdout)
		}
		return 2
	}
	defer c.Close()
	c.Root = root
	if cmd != "lint" && cmd != "stop" && cmd != "check" && len(findings) > 0 {
		for _, f := range findings {
			fmt.Fprintln(stderr, f)
		}
		fmt.Fprintln(stderr, "primitives: the registry does not parse; fix the findings above")
		return 1
	}
	return dispatch(c, findings, cmd, args, stdin, stdout, stderr)
}

func dispatch(c *primitives.Registry, findings []primitives.Finding, cmd string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	switch cmd {
	case "list":
		return list(c, args, stdout, stderr)
	case "about":
		return about(c, args, stdout, stderr)
	case "for":
		return forPaths(c, args, stdout, stderr)
	case "show":
		return show(c, args, stdout, stderr)
	case "lint":
		return lint(c, append(findings, registryFindings(c, len(args) > 0)...), stdout, stderr)
	case "gen":
		return gen(c, args, stdout, stderr)
	case "check":
		return checkCmd(c, findings, args, stdout, stderr)
	case "install-hooks":
		target, err := primitives.InstallHookWithTarget(c.Root)
		if err != nil {
			fmt.Fprintf(stderr, "primitives: %v. Add `%s` to your pre-commit hook.\n", err, primitives.HookCommand(c.Root))
			return 1
		}
		fmt.Fprintf(stdout, "Installed %s\n", target)
		return 0
	case "hook":
		return hook(c, stdin, stdout)
	case "stop":
		return stop(c, findings, stdin, stdout, stderr)
	case "judge":
		return judge(c, args, stdout, stderr)
	case "prove":
		return prove(c, args, stdout, stderr)
	case "assurance":
		return assurance(c, args, stdout, stderr)
	case "plan":
		return planCmd(c, args, stdout, stderr)
	case "compile-rule":
		return compileRuleCmd(c, args, stdout, stderr)
	}
	fmt.Fprintf(stderr, "primitives: unknown command %q (list, about, plan, compile-rule, for, show, lint, gen, check, install-hooks, hook, stop, judge, prove, assurance)\n", cmd)
	return 2
}

func list(c *primitives.Registry, args []string, stdout, stderr io.Writer) int {
	all := len(args) == 1 && args[0] == "--all"
	if len(args) > 0 && !all {
		fmt.Fprintln(stderr, "usage: primitives list [--all]")
		return 2
	}
	if !all && len(c.NorthStars) > 0 {
		return listNorthStars(c, stdout)
	}
	for _, p := range c.Children("") {
		fmt.Fprintf(stdout, "%s: %s\n", p.ID, p.Summary)
	}
	fmt.Fprintf(stdout, "\nNext: %[1]s show <id>, or %[1]s for <path>\n", c.ToolCommand())
	return 0
}

func forPaths(c *primitives.Registry, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: primitives for <path>...")
		return 2
	}
	for i, arg := range args {
		if i > 0 {
			fmt.Fprintln(stdout)
		}
		printFor(c, stdout, relPath(c.Root, arg))
	}
	return 0
}

func show(c *primitives.Registry, args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(stderr, "usage: primitives show <id>   (primitives lists the north stars; list --all lists top-level primitives)")
		return 2
	}
	if ns := c.NorthStar(args[0]); ns != nil {
		printNorthStar(c, stdout, ns)
		return 0
	}
	if p := c.Primitive(args[0]); p != nil {
		printPrimitive(c, stdout, p, true)
		return 0
	}
	fmt.Fprintln(stderr, "usage: primitives show <id>   (primitives lists the north stars; list --all lists top-level primitives)")
	return 2
}

func registryFindings(c *primitives.Registry, strict bool) []primitives.Finding {
	if strict {
		return c.LintStrict()
	}
	return c.Lint()
}

func lint(c *primitives.Registry, findings []primitives.Finding, stdout, stderr io.Writer) int {
	for _, f := range findings {
		fmt.Fprintln(stderr, f)
	}
	if len(findings) > 0 {
		fmt.Fprintf(stderr, "primitives: %d finding(s)\n", len(findings))
		return 1
	}
	var n registryCounts
	for _, p := range c.Primitives {
		n.add(p)
	}
	for _, ns := range c.NorthStars {
		n.addNorthStar(ns)
	}
	if len(c.NorthStars) > 0 {
		fmt.Fprintf(stdout, "primitives: %d north stars, %d primitives, %d invariants (%d judged only), %d decisions, %d twins left to merge, %d kept apart: clean\n",
			len(c.NorthStars), len(c.Primitives), n.invariants, n.judged, n.decisions, n.twins, n.apart)
		return 0
	}
	fmt.Fprintf(stdout, "primitives: %d primitives, %d invariants (%d judged only), %d decisions, %d twins left to merge, %d kept apart: clean\n",
		len(c.Primitives), n.invariants, n.judged, n.decisions, n.twins, n.apart)
	return 0
}

type registryCounts struct{ invariants, judged, decisions, twins, apart int }

func (n *registryCounts) addNorthStar(ns *primitives.NorthStar) {
	n.decisions += len(ns.Decisions)
	for _, inv := range ns.Invariants {
		n.invariants++
		if len(inv.EnforcedBy) == 0 {
			n.judged++
		}
	}
}

func (n *registryCounts) add(p *primitives.Primitive) {
	n.decisions += len(p.Decisions)
	for _, twin := range p.Twins {
		if twin.Apart() {
			n.apart++
		} else {
			n.twins++
		}
	}
	for _, inv := range p.Invariants {
		n.invariants++
		if len(inv.EnforcedBy) == 0 {
			n.judged++
		}
	}
}

func relPath(root, arg string) string {
	abs, err := primitives.CallerPath(arg)
	if err != nil {
		return filepath.ToSlash(arg)
	}
	if filepath.IsAbs(root) {
		if physical, err := primitives.CallerPath(root); err == nil {
			root = physical
		}
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil || !filepath.IsLocal(rel) {
		return filepath.ToSlash(arg)
	}
	return filepath.ToSlash(rel)
}

func printTwins(w io.Writer, twins []primitives.Twin) {
	for _, twin := range twins {
		fmt.Fprintf(w, "\nSAME JOB IN SEVERAL PLACES: %s\n", twin.Job)
		for _, site := range twin.Sites {
			fmt.Fprintf(w, "  %s: %s\n", site.Path, site.Note)
		}
		if twin.Apart() {
			fmt.Fprintf(w, "  Kept apart, the code cannot be shared: %s\n", twin.Why)
		} else {
			fmt.Fprintf(w, "  Not one implementation yet because: %s\n", twin.Why)
		}
		for _, ref := range twin.Parity {
			fmt.Fprintf(w, "  Pinned together by parity test %s\n", ref.Value)
		}
		fmt.Fprintln(w, "  Read the applicable registry rules for each site. Probe related inputs against the shared rule.")
		fmt.Fprintln(w, "  Fix reproducible violations in this change and cover valid behavior with regression tests.")
		if twin.Apart() {
			fmt.Fprintln(w, "  Explain any site that needs no change. Add the inputs this change touches to the parity test.")
		} else {
			fmt.Fprintln(w, "  Explain any site that needs no change. Share the implementation when the sites can keep the same contract.")
		}
	}
}

func printFor(c *primitives.Registry, w io.Writer, file string) {
	chain := c.Chain(file)
	twins := c.TwinsOf(file)
	applied := c.AppliedTo(file)
	bans := sourceImportBans(c, file)
	if len(chain) == 0 && len(twins) == 0 && len(applied) == 0 && len(bans) == 0 {
		fmt.Fprintf(w, "%s: no primitive owns this path yet\n", file)
		return
	}
	fmt.Fprintf(w, "%s\n", file)
	printTwins(w, twins)
	for _, p := range chain {
		printPrimitive(c, w, p, false)
	}
	if len(bans) > 0 {
		fmt.Fprintln(w, "\nImport bans for this source package:")
		for _, ban := range bans {
			fmt.Fprintf(w, "  %s: ", ban.owner)
			printImportBan(w, ban.from, ban.rule)
		}
	}
	printApplied(w, applied)
	printNorthStarRefs(c, w, file)
	if len(chain) > 0 {
		fmt.Fprintf(w, "Next: %s show %s (rejected options and revisit conditions)\n", c.ToolCommand(), chain[len(chain)-1].ID)
	}
}

type scopedImportBan struct {
	owner, from string
	rule        primitives.ImportRule
}

func sourceImportBans(c *primitives.Registry, file string) []scopedImportBan {
	dir := importSourceDirectory(c.Root, file)
	var bans []scopedImportBan
	for _, p := range c.Primitives {
		for _, rule := range p.Imports {
			for _, from := range rule.From {
				if path.Clean(from.Value) == dir {
					bans = append(bans, scopedImportBan{p.ID, from.Value, rule})
				}
			}
		}
	}
	return bans
}

func importSourceDirectory(root, file string) string {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return path.Dir(file)
	}
	defer dir.Close()
	info, err := dir.Stat(filepath.FromSlash(file))
	if err == nil && info.IsDir() {
		return path.Clean(file)
	}
	return path.Dir(file)
}

func printImportBan(w io.Writer, from string, rule primitives.ImportRule) {
	fmt.Fprintf(w, "from %s must not link %s. %s Instead: %s\n", from, rule.Deny, rule.Why, rule.Instead)
}

func printApplied(w io.Writer, applied []primitives.Applied) {
	if len(applied) == 0 {
		return
	}
	fmt.Fprintln(w, "\nAlso governed by rules held elsewhere:")
	for _, a := range applied {
		fmt.Fprintf(w, "  %s/%s: %s\n", a.OwnerID(), a.Invariant.ID, a.Invariant.Rule)
		printEnforcers(w, a.Invariant)
	}
}

func printEnforcers(w io.Writer, inv primitives.Invariant) {
	for _, e := range inv.EnforcedBy {
		fmt.Fprintf(w, "    %s %s\n", e.Kind, e.Ref)
	}
	if inv.Where != "" {
		fmt.Fprintf(w, "    where: %s\n", inv.Where)
	}
	if inv.Judge != "" {
		fmt.Fprintf(w, "    judge: %s\n", inv.Judge)
	}
}

func printPrimitive(c *primitives.Registry, w io.Writer, p *primitives.Primitive, full bool) {
	fmt.Fprintf(w, "\n%s: %s\n", p.ID, p.Summary)
	if full {
		printPrimitiveRefs(w, p)
	}
	for _, ref := range p.OnChange {
		fmt.Fprintf(w, "  on change: %s\n", ref.Value)
	}
	printPrimitiveObligations(w, p.Obligations)
	for _, inv := range p.Invariants {
		fmt.Fprintf(w, "  invariant %s: %s\n", inv.ID, inv.Rule)
		printEnforcers(w, inv)
		if full {
			for _, ref := range inv.Applies {
				fmt.Fprintf(w, "    applies: %s\n", ref.Value)
			}
		}
	}
	if full {
		printPrimitiveTwins(w, p.Twins)
	}
	for _, d := range p.Decisions {
		printPrimitiveDecision(w, d, full)
	}
	if full {
		for _, child := range c.Children(p.ID) {
			fmt.Fprintf(w, "  child %s: %s\n", child.ID, child.Summary)
		}
	}
}

func printPrimitiveObligations(w io.Writer, obligs []primitives.Obligation) {
	for _, ob := range obligs {
		switch ob.Kind {
		case primitives.ObligExtraTests:
			if ob.Command != "" {
				if len(ob.Targets) > 0 {
					fmt.Fprintf(w, "  obligation extra_tests: %s (%s)\n", ob.Command, joinRefs(ob.Targets, len(ob.Targets)))
				} else {
					fmt.Fprintf(w, "  obligation extra_tests: %s\n", ob.Command)
				}
			} else {
				fmt.Fprintf(w, "  obligation extra_tests: %s\n", joinRefs(ob.Targets, len(ob.Targets)))
			}
		case primitives.ObligCoChange:
			fmt.Fprintf(w, "  obligation co_change (%s): %s\n", ob.When, joinRefs(ob.Targets, len(ob.Targets)))
		case primitives.ObligRunGen:
			fmt.Fprintf(w, "  obligation run_gen: %s (verified by %s)\n", ob.Command, ob.VerifiedBy.Value)
		case primitives.ObligManualGate:
			fmt.Fprintf(w, "  obligation manual_gate [%s]: %s\n", ob.Surface, ob.Instruction)
		}
	}
}

func printPrimitiveRefs(w io.Writer, p *primitives.Primitive) {
	for _, ref := range p.Code {
		fmt.Fprintf(w, "  code: %s\n", ref.Value)
	}
	for _, ref := range p.Docs {
		fmt.Fprintf(w, "  docs: %s\n", ref.Value)
	}
	for _, rule := range p.Imports {
		for _, from := range rule.From {
			fmt.Fprint(w, "  ")
			printImportBan(w, from.Value, rule)
		}
	}
}

func printPrimitiveTwins(w io.Writer, twins []primitives.Twin) {
	for _, twin := range twins {
		kind := "left to merge"
		if twin.Apart() {
			kind = "kept apart"
		}
		fmt.Fprintf(w, "  twin %s: %s\n", kind, twin.Job)
		for _, ref := range twin.Parity {
			fmt.Fprintf(w, "    parity %s\n", ref.Value)
		}
	}
}

func printPrimitiveDecision(w io.Writer, d primitives.Decision, full bool) {
	status := ""
	if d.Status == primitives.StatusSuperseded {
		status = " (superseded by " + d.SupersededBy + ")"
	}
	fmt.Fprintf(w, "  decision %s%s: %s\n", d.ID, status, d.Decision)
	if !full {
		return
	}
	for _, r := range d.Rejected {
		fmt.Fprintf(w, "    rejected %s: %s\n", strings.TrimSuffix(r.Option, "."), r.Why)
	}
	if d.RevisitIf != "" {
		fmt.Fprintf(w, "    revisit if: %s\n", d.RevisitIf)
	}
}

func gen(c *primitives.Registry, args []string, stdout, stderr io.Writer) int {
	check := len(args) == 1 && args[0] == "--check"
	if len(args) > 0 && !check {
		fmt.Fprintln(stderr, "usage: primitives gen [--check]")
		return 2
	}
	stale, err := c.Stale()
	if err != nil {
		fmt.Fprintf(stderr, "primitives: %v\n", err)
		return 2
	}
	if check {
		return reportStale(c, stale, stderr)
	}
	files, err := c.Generate()
	if err != nil {
		fmt.Fprintf(stderr, "primitives: %v\n", err)
		return 2
	}
	dir, err := os.OpenRoot(c.Root)
	if err != nil {
		fmt.Fprintf(stderr, "primitives: %v\n", err)
		return 2
	}
	defer dir.Close()
	for _, rel := range slices.Sorted(maps.Keys(stale)) {
		if stale[rel] == "orphaned" {
			err = dir.Remove(rel)
		} else {
			//gofastr:allow(worldreadable) a generated Go test file, committed to the repository like every other source file.
			err = atomicfile.WriteFileAt(dir, rel, files[rel], 0o644, nil)
		}
		if err != nil {
			fmt.Fprintf(stderr, "primitives: %v\n", err)
			return 2
		}
		fmt.Fprintf(stdout, "%s: %s, fixed\n", rel, stale[rel])
	}
	return 0
}

func reportStale(c *primitives.Registry, stale map[string]string, stderr io.Writer) int {
	if len(stale) == 0 {
		return 0
	}
	for _, rel := range slices.Sorted(maps.Keys(stale)) {
		fmt.Fprintf(stderr, "%s: %s\n", rel, stale[rel])
	}
	fmt.Fprintf(stderr, "primitives: generated files are stale; run `%s gen`\n", c.ToolCommand())
	return 1
}

func judgeArgs(root string, args []string) (base, ref string, files []string, asJSON, ok bool) {
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--json" && !asJSON:
			asJSON = true
		case args[i] == "--base" && base == "" && primitives.HasRevision(args, i):
			i++
			base = args[i]
		case args[i] == "--ref" && ref == "" && primitives.HasRevision(args, i):
			i++
			ref = args[i]
		case args[i] != "" && !strings.HasPrefix(args[i], "-"):
			files = append(files, relPath(root, args[i]))
		default:
			return "", "", nil, false, false
		}
	}
	return base, ref, files, asJSON, base == "" || len(files) == 0
}

func gitRefReader(root, ref string) (func(string) ([]byte, error), error) {
	if err := exec.Command("git", "-C", root, "rev-parse", "--verify", "--quiet", ref+"^{tree}").Run(); err != nil {
		return nil, fmt.Errorf("unknown ref %q", ref)
	}
	type entry struct {
		data []byte
		err  error
	}
	cache := map[string]entry{}
	return func(file string) ([]byte, error) {
		rel := path.Clean(filepath.ToSlash(file))
		if !fs.ValidPath(rel) || rel == "." {
			return nil, fs.ErrInvalid
		}
		if e, ok := cache[rel]; ok {
			return e.data, e.err
		}
		out, err := exec.Command("git", "-C", root, "cat-file", "blob", ref+":./"+rel).Output()
		cache[rel] = entry{data: out, err: err}
		return out, err
	}, nil
}

func judge(c *primitives.Registry, args []string, stdout, stderr io.Writer) int {
	base, ref, changed, asJSON, ok := judgeArgs(c.Root, args)
	if !ok {
		fmt.Fprintln(stderr, "usage: primitives judge [--json] [--ref <ref>] [--base <ref> | <path>...]")
		return 2
	}
	var read func(string) ([]byte, error)
	if ref != "" {
		var err error
		if read, err = gitRefReader(c.Root, ref); err != nil {
			fmt.Fprintf(stderr, "primitives: %v\n", err)
			return 2
		}
	}
	against := ""
	if len(changed) == 0 {
		if base == "" {
			base = defaultBaseRef(c.Root)
		}
		against = " against " + base
		var err error
		if _, changed, err = branchChanges(c.Root, base); err != nil {
			fmt.Fprintf(stderr, "primitives: %v\n", err)
			return 2
		}
	}
	checks := c.ChecksWithReader(changed, read)
	if asJSON {
		if checks == nil {
			checks = []primitives.Check{}
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(checks); err != nil {
			fmt.Fprintf(stderr, "primitives: %v\n", err)
			return 2
		}
		return 0
	}
	writeJudgeText(stdout, checks, len(changed), against)
	return 0
}

func writeJudgeText(stdout io.Writer, checks []primitives.Check, nChanged int, against string) {
	for _, check := range checks {
		fmt.Fprintf(stdout, "%s/%s\n  rule: %s\n  ask:  %s\n  in:   %s\n", check.Primitive, check.Invariant, check.Rule, check.Question, strings.Join(check.Files, ", "))
		for _, s := range check.Sites {
			loc := fmt.Sprintf("%s:%d", s.File, s.Line)
			if s.Func != "" {
				loc += " (" + s.Func + ")"
			}
			fmt.Fprintf(stdout, "  site: %s: %s\n", loc, s.Snippet)
		}
	}
	fmt.Fprintf(stdout, "primitives: %d judged question(s) apply to %d changed file(s)%s\n", len(checks), nChanged, against)
}

func changedFiles(root, base string) ([]string, error) {
	if base == "HEAD" && unbornHead(root) {
		return initialFiles(root)
	}
	seen := map[string]bool{}
	for _, args := range [][]string{
		{"diff", "--relative", "--no-renames", "--name-only", "-z", base, "--"},
		{"ls-files", "--others", "--exclude-standard", "-z"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
		}
		for name := range strings.SplitSeq(string(out), "\x00") {
			if name != "" {
				seen[name] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(seen)), nil
}

func initialFiles(root string) ([]string, error) {
	return gitNameOnly(root, "ls-files", "--cached", "--others", "--exclude-standard", "-z")
}

func unbornHead(root string) bool {
	err := exec.Command("git", "-C", root, "rev-parse", "--verify", "--quiet", "HEAD").Run()
	exit, ok := err.(*exec.ExitError)
	return ok && exit.ExitCode() == 1 && exec.Command("git", "-C", root, "symbolic-ref", "-q", "HEAD").Run() == nil
}
