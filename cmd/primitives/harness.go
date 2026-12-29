package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"go/scanner"
	"go/token"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/primitives"
)

// hook answers a PostToolUse (Claude Code, Codex, omp) or PreInvocation
// (Antigravity) event with the same-job notice for each changed file that
// is a twins site the session was not yet told about.
func hook(c *primitives.Registry, stdin io.Reader, stdout io.Writer) int {
	event, err := primitives.ReadHookEvent(stdin)
	if err != nil {
		return 0
	}
	notice := freshTwinsNotice(c, event.SessionID())
	return primitives.WriteHookOutput(stdout, event, notice)
}

func freshTwinsNotice(c *primitives.Registry, session string) string {
	changed, err := changedFiles(c.Root, "HEAD")
	if err != nil {
		return ""
	}
	told := toldFiles(c.Root, session)
	var b strings.Builder
	var fresh []string
	for _, file := range changed {
		twins := c.TwinsOf(file)
		if len(twins) == 0 || slices.Contains(told, file) {
			continue
		}
		fresh = append(fresh, file)
		fmt.Fprintf(&b, "You changed %s, and the primitives registry has a note on it.\n", file)
		printTwins(&b, twins)
	}
	if len(fresh) == 0 {
		return ""
	}
	rememberTold(c.Root, session, append(told, fresh...))
	return b.String()
}

var stopBudget = 5 * time.Minute

// stop answers a Stop event (Claude Code, Codex, Antigravity, omp), printing
// a block/continue decision when stopCheck has a reason to send the agent back.
func stop(c *primitives.Registry, loadFindings []primitives.Finding, stdin io.Reader, stdout, stderr io.Writer) int {
	event, err := primitives.ReadHookEvent(stdin)
	if err != nil {
		return 0
	}
	reason, warning := stopCheckEvent(c, loadFindings, event)
	if warning != "" {
		fmt.Fprintln(stderr, warning)
	}
	return primitives.WriteStopOutput(stdout, event, reason)
}

func stopUnreadable(loadErr error, stdin io.Reader, stdout io.Writer) int {
	event, err := primitives.ReadHookEvent(stdin)
	if err != nil {
		return 0
	}
	if event.SkipStop() {
		return primitives.WriteStopOutput(stdout, event, "")
	}
	reason := primitives.StopBlock([]string{fmt.Sprintf("the primitives registry cannot be read: %v", loadErr)})
	return primitives.WriteStopOutput(stdout, event, reason)
}

// stopCheck returns why the session may not finish yet, or a warning when
// it could not tell.
func stopCheck(c *primitives.Registry, loadFindings []primitives.Finding, stdin io.Reader) (reason, warning string) {
	event, err := primitives.ReadHookEvent(stdin)
	if err != nil {
		return "", ""
	}
	return stopCheckEvent(c, loadFindings, event)
}

type stopScope struct {
	base      string
	changed   []string
	groups    []packageGroup
	modules   []string
	runGen    []primitives.RunGenCheck
	extraCmds []string
	gitErr    error
}

func resolveStopScope(c *primitives.Registry) (stopScope, bool) {
	base, changed, err := branchChanges(c.Root, defaultBaseRef(c.Root))
	if err != nil {
		return stopScope{gitErr: err}, false
	}
	all := changed
	directives := c.DirectivePrefixes()
	changed = slices.DeleteFunc(slices.Clone(all), func(file string) bool { return commentOnly(c.Root, base, file, directives...) })
	groups := changedPackageGroups(c.Root, changed)
	groups = addExtraTestGroups(c.Root, groups, c.ExtraTestPackages(changed))
	modules := changedModules(c.Root, changed)
	runGen := c.RunGenChecks(changed)
	extraCmds := c.ExtraTestCommands(changed)
	if len(groups) == 0 && len(modules) == 0 && len(runGen) == 0 && len(extraCmds) == 0 && !anyRegistryOrGoverned(c, changed) {
		return stopScope{changed: all}, false
	}
	return stopScope{base: base, changed: changed, groups: groups, modules: modules, runGen: runGen, extraCmds: extraCmds}, true
}

func addExtraTestGroups(root string, groups []packageGroup, extraDirs []string) []packageGroup {
	if len(extraDirs) == 0 {
		return groups
	}
	synth := make([]string, 0, len(extraDirs))
	for _, d := range extraDirs {
		synth = append(synth, path.Join(d, "extra.go"))
	}
	return mergePackageGroups(groups, changedPackageGroups(root, synth))
}

func mergePackageGroups(base, extra []packageGroup) []packageGroup {
	byDir := map[string][]string{}
	var order []string
	add := func(gs []packageGroup) {
		for _, g := range gs {
			if _, ok := byDir[g.dir]; !ok {
				order = append(order, g.dir)
			}
			for _, pkg := range g.pkgs {
				if !slices.Contains(byDir[g.dir], pkg) {
					byDir[g.dir] = append(byDir[g.dir], pkg)
				}
			}
		}
	}
	add(base)
	add(extra)
	out := make([]packageGroup, 0, len(order))
	for _, dir := range order {
		out = append(out, packageGroup{dir: dir, pkgs: byDir[dir]})
	}
	return out
}

func anyRegistryOrGoverned(c *primitives.Registry, changed []string) bool {
	for _, file := range changed {
		if _, err := os.Lstat(filepath.Join(c.Root, filepath.FromSlash(file))); err != nil {
			return true
		}
		if c.Strict() && (file == "AGENTS.md" || file == "CLAUDE.md") {
			return true
		}
		if strings.EqualFold(file, primitives.ConfigFile) || strings.EqualFold(file, primitives.NeutralConfigFile) || strings.HasPrefix(file, primitives.Dir+"/") || len(c.AppliedTo(file)) > 0 {
			return true
		}
		if slices.ContainsFunc(c.Chain(file), func(p *primitives.Primitive) bool { return primitiveGovernedForStop(c, p, file) }) {
			return true
		}
	}
	return false
}

func primitiveGovernedForStop(c *primitives.Registry, p *primitives.Primitive, file string) bool {
	if len(p.OnChange) > 0 || len(p.Obligations) > 0 || (c.IsSourceFile(file) && len(p.Invariants) > 0) {
		return true
	}
	return slices.ContainsFunc(p.Invariants, func(inv primitives.Invariant) bool {
		return slices.ContainsFunc(inv.EnforcedBy, func(e primitives.Enforcer) bool { return e.Kind == primitives.KindCheck })
	})
}

func findingMessages(findings []primitives.Finding) []string {
	var problems []string
	for _, f := range findings {
		problems = append(problems, f.String())
	}
	return problems
}

func lintAndStaleProblems(c *primitives.Registry, findings []primitives.Finding) []string {
	problems := findingMessages(findings)
	stale, err := c.Stale()
	if err != nil {
		return append(problems, fmt.Sprintf("generated files could not be checked: %v", err))
	}
	for _, rel := range slices.Sorted(maps.Keys(stale)) {
		problems = append(problems, fmt.Sprintf("%s is %s: run `%s gen`", rel, stale[rel], c.ToolCommand()))
	}
	return problems
}

func stopWithoutGoChecks(c *primitives.Registry, findings []primitives.Finding, scope stopScope) (reason, warning string) {
	var problems []string
	if scope.gitErr != nil {
		warning = fmt.Sprintf("primitives stop: cannot identify changed files, skipping Go checks: %v", scope.gitErr)
		problems = lintAndStaleProblems(c, append(findings, c.Lint()...))
	} else {
		problems = findingMessages(c.LintProse(scope.changed))
	}
	if len(problems) != 0 {
		return primitives.StopBlock(problems), warning
	}
	return "", warning
}

func stopCheckEvent(c *primitives.Registry, loadFindings []primitives.Finding, event primitives.HookEvent) (reason, warning string) {
	if event.SkipStop() {
		return "", ""
	}
	scope, ok := resolveStopScope(c)
	if !ok {
		return stopWithoutGoChecks(c, loadFindings, scope)
	}
	state := stopTreeState(c.Root, scope.base, scope.changed)
	tested := state != "" && slices.Contains(toldFiles(c.Root, "stop-pass"), state)
	problems := lintAndStaleProblems(c, append(loadFindings, c.Lint()...))
	problems = append(problems, coChangeProblems(c, primitives.CheckOptions{Base: scope.base}, scope.base, scope.changed)...)
	if !tested && (len(scope.modules) > 0 || len(scope.groups) > 0 || len(scope.runGen) > 0 || len(scope.extraCmds) > 0) {
		runProblems, warn := runStopChecks(c.Root, scope)
		problems = append(problems, runProblems...)
		if warn != "" {
			if len(problems) == 0 {
				return "", warn
			}
			return primitives.StopBlock(problems), warn
		}
	}
	if len(problems) > 0 {
		return primitives.StopBlock(problems), ""
	}
	if state != "" {
		rememberTold(c.Root, "stop-pass", []string{state})
	}
	return collectStopReminders(c, event.SessionID(), scope.base, scope.changed), ""
}

func stopTreeState(root, base string, changed []string) string {
	commit, err := exec.Command("git", "-C", root, "rev-parse", "--verify", "--quiet", base).Output()
	if err != nil {
		return ""
	}
	return treeState(root, strings.TrimSpace(string(commit)), changed)
}

func runStopChecks(root string, scope stopScope) ([]string, string) {
	signalled, unhook := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer unhook()
	ctx, cancel := context.WithTimeout(signalled, stopBudget)
	defer cancel()
	problems, warn := buildChangedModules(ctx, scope.modules)
	if warn != "" {
		return problems, warn
	}
	p, w, failed := runGoGroupCheck(ctx, []string{"vet"}, scope.groups)
	problems = append(problems, p...)
	if w != "" || failed {
		return problems, w
	}
	p, w, failed = runStopRunGenChecks(ctx, root, scope.runGen)
	problems = append(problems, p...)
	if w != "" || failed {
		return problems, w
	}
	p, w, failed = runGoGroupCheck(ctx, []string{"test", "-short", "-count=1"}, scope.groups)
	problems = append(problems, p...)
	if w != "" || failed {
		return problems, w
	}
	return runStopExtraCommands(ctx, root, scope.extraCmds, problems)
}

func runStopRunGenChecks(ctx context.Context, root string, checks []primitives.RunGenCheck) ([]string, string, bool) {
	for _, chk := range checks {
		groups := changedPackageGroups(root, []string{path.Join(chk.Dir, "extra.go")})
		if len(groups) == 0 {
			continue
		}
		g := groups[0]
		args := append([]string{"test", "-count=1", "-run", "^" + regexp.QuoteMeta(chk.TestName) + "$"}, g.pkgs...)
		failText, err := runGoCommand(ctx, g.dir, args...)
		if ctx.Err() != nil {
			warn := fmt.Sprintf("primitives stop: run_gen check %s.%s did not finish in %s; run it yourself before you call this done.", chk.Dir, chk.TestName, stopBudget)
			return nil, warn, true
		}
		if err != nil {
			return []string{fmt.Sprintf("run_gen obligation (%s.%s) failed — run `%s`:\n%s", chk.Dir, chk.TestName, chk.Command, failText)}, "", true
		}
	}
	return nil, "", false
}

func runStopExtraCommands(ctx context.Context, root string, cmds, problems []string) ([]string, string) {
	for _, raw := range cmds {
		if problem, warn := runOneStopExtraCommand(ctx, root, raw); warn != "" {
			return problems, warn
		} else if problem != "" {
			return append(problems, problem), ""
		}
	}
	return problems, ""
}

func runOneStopExtraCommand(ctx context.Context, root, raw string) (problem, warn string) {
	argv, err := primitives.ParseSafeCommand(raw)
	if err != nil {
		return fmt.Sprintf("extra_tests command %q invalid: %v", raw, err), ""
	}
	var failText string
	if argv[0] == "go" {
		failText, err = runGoCommand(ctx, root, argv[1:]...)
	} else {
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Dir = root
		cmd.WaitDelay = goCommandWaitDelay
		defer ownGoGroup(cmd)()
		var out []byte
		out, err = cmd.CombinedOutput()
		if err != nil {
			failText = failures(string(out), 40)
		}
	}
	if ctx.Err() != nil {
		return "", fmt.Sprintf("primitives stop: extra_tests command %q did not finish in %s; run it yourself before you call this done.", raw, stopBudget)
	}
	if err != nil {
		return fmt.Sprintf("extra_tests command %q failed:\n%s", raw, failText), ""
	}
	return "", ""
}

func buildChangedModules(ctx context.Context, modules []string) ([]string, string) {
	var problems []string
	for _, dir := range modules {
		failText, err := runGoCommand(ctx, dir, "build", "-o", os.DevNull, "./...")
		if ctx.Err() != nil {
			return problems, fmt.Sprintf("primitives stop: go build did not finish in %s in %s; run it yourself before you call this done.", stopBudget, dir)
		}
		if err != nil {
			problems = append(problems, fmt.Sprintf("go build ./... failed in %s:\n%s", dir, failText))
		}
	}
	return problems, ""
}

func runGoGroupCheck(ctx context.Context, args []string, groups []packageGroup) ([]string, string, bool) {
	for _, g := range groups {
		full := append(append([]string{}, args...), g.pkgs...)
		failText, err := runGoCommand(ctx, g.dir, full...)
		if ctx.Err() != nil {
			warn := fmt.Sprintf("primitives stop: go %s did not finish in %s for %s; run it yourself before you call this done.", args[0], stopBudget, strings.Join(g.pkgs, " "))
			return nil, warn, true
		}
		if err != nil {
			return []string{fmt.Sprintf("go %s failed:\n%s", strings.Join(args, " "), failText)}, "", true
		}
	}
	return nil, "", false
}

var (
	goCommandWaitDelay = 10 * time.Second
	goEnvTmpDirMu      sync.Mutex
	goEnvTmpDirCached  bool
	goEnvTmpDirVal     string
)

func cachedGoEnvTmpDir() (string, bool) {
	goEnvTmpDirMu.Lock()
	defer goEnvTmpDirMu.Unlock()
	return goEnvTmpDirVal, goEnvTmpDirCached
}

func storeGoEnvTmpDir(v string) {
	goEnvTmpDirMu.Lock()
	defer goEnvTmpDirMu.Unlock()
	goEnvTmpDirVal = v
	goEnvTmpDirCached = true
}

func goTmpBase(ctx context.Context, dir string) string {
	if v := os.Getenv("GOTMPDIR"); v != "" {
		return v
	}
	if os.Getenv("GOENV") != "" {
		v, err := readGoEnvTmpDir(ctx, dir)
		if err != nil {
			return ""
		}
		return v
	}
	if v, ok := cachedGoEnvTmpDir(); ok {
		return v
	}
	v, err := readGoEnvTmpDir(context.Background(), dir)
	if err != nil {
		return ""
	}
	storeGoEnvTmpDir(v)
	return v
}

func isRootedPath(p string) bool {
	return filepath.IsAbs(p) || filepath.VolumeName(p) != "" ||
		strings.HasPrefix(p, "/") || strings.HasPrefix(p, "\\")
}

func resolveRelativeToDir(dir, p string) string {
	if p == "" || isRootedPath(p) {
		return p
	}
	target := p
	if dir != "" {
		target = dir + string(filepath.Separator) + p
	}
	return absUncleaned(target)
}

func absUncleaned(target string) string {
	if isRootedPath(target) {
		if abs, err := filepath.Abs(target); err == nil && !filepath.IsAbs(target) {
			return abs
		}
		return target
	}
	wd, err := os.Getwd()
	if err != nil {
		return target
	}
	return wd + string(filepath.Separator) + target
}

func resolveGoEnvPath(dir, ge string) string {
	if ge == "" || ge == "off" || isRootedPath(ge) {
		return ""
	}
	return resolveRelativeToDir(dir, ge)
}

func readGoEnvTmpDir(ctx context.Context, dir string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, "go", "env", "GOTMPDIR")
	cmd.Dir = os.TempDir()
	env := append(os.Environ(), "GOWORK=off", "GOTOOLCHAIN=local")
	if resolved := resolveGoEnvPath(dir, os.Getenv("GOENV")); resolved != "" {
		env = slices.DeleteFunc(env, func(entry string) bool {
			name, _, _ := strings.Cut(entry, "=")
			return strings.EqualFold(name, "GOENV")
		})
		env = append(env, "GOENV="+resolved)
	}
	cmd.Env = env
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(string(out), "\n"), nil
}

func runGoCommand(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = dir
	cmd.Env = primitives.ProjectEnv(cmd)
	cmd.WaitDelay = goCommandWaitDelay
	base := resolveRelativeToDir(dir, goTmpBase(ctx, dir))
	if tmpDir, err := os.MkdirTemp(base, "primitives-go-*"); err == nil {
		tmpDir = absUncleaned(tmpDir)
		// RemoveAll runs after ownGoGroup's release kills the group so a
		// SIGKILL'd go command never leaves go-build* directories behind.
		defer os.RemoveAll(tmpDir)
		cmd.Env = append(cmd.Env, "GOTMPDIR="+tmpDir)
	}
	defer ownGoGroup(cmd)()
	out, err := cmd.CombinedOutput()
	if err != nil {
		return failures(string(out), 40), err
	}
	return "", nil
}

func collectStopReminders(c *primitives.Registry, session, base string, changed []string) string {
	if !sessionName.MatchString(session) {
		return ""
	}
	var lines []string
	if notice := ruleEditStopNotice(c.Root, session, base, changed); notice != "" {
		lines = append(lines, notice)
	}
	if len(toldFiles(c.Root, siblingsKey(session))) == 0 {
		rememberTold(c.Root, siblingsKey(session), []string{"asked"})
		lines = append(lines, siblingsQuestion)
	}
	notices := docsNotices(c, changed, toldFiles(c.Root, docsKey(session)))
	if len(notices) > 0 {
		ids := make([]string, 0, len(notices))
		for _, n := range notices {
			ids = append(ids, n.primitive)
			lines = append(lines, n.text)
		}
		rememberTold(c.Root, docsKey(session), append(toldFiles(c.Root, docsKey(session)), ids...))
	}
	if gateNotice := manualGateStopNotice(c, session, changed); gateNotice != "" {
		lines = append(lines, gateNotice)
	}
	if len(lines) == 0 {
		return ""
	}
	return "Before you finish:\n\n" + strings.Join(lines, "\n\n")
}

func manualGateStopNotice(c *primitives.Registry, session string, changed []string) string {
	gates := c.ManualGates(changed)
	if len(gates) == 0 {
		return ""
	}
	told := toldFiles(c.Root, manualGatesKey(session))
	var fresh, freshKeys []string
	for _, g := range gates {
		sum := sha256.Sum256([]byte(g.Primitive + "\x00" + g.Surface + "\x00" + g.Instruction))
		key := hex.EncodeToString(sum[:12])
		if slices.Contains(told, key) {
			continue
		}
		freshKeys = append(freshKeys, key)
		fresh = append(fresh, fmt.Sprintf("  - %s [%s]: %s", g.Primitive, g.Surface, g.Instruction))
	}
	if len(fresh) == 0 {
		return ""
	}
	rememberTold(c.Root, manualGatesKey(session), append(told, freshKeys...))
	return "Manual verification gates for the primitives you changed:\n" + strings.Join(fresh, "\n")
}

const siblingsQuestion = "Does any other code path do the same job as the one you changed: a sibling handler, another mode or spelling of the same input, the layer above or below? " +
	"Check them for the same defect or the same missing change. Fix what you find, or list in your summary the paths you checked and why each needs nothing."

func ruleEditStopNotice(root, session, base string, changed []string) string {
	edits := collectRuleEdits(root, primitives.CheckOptions{Base: base}, base, changed)
	told := toldFiles(root, ruleEditsKey(session))
	var fresh []string
	var freshKeys []string
	for _, e := range edits {
		if e.Kind == "code" {
			continue
		}
		key := fmt.Sprintf("%s:%s/%s:%s", e.Kind, e.Owner, e.ID, e.Change)
		if slices.Contains(told, key) {
			continue
		}
		freshKeys = append(freshKeys, key)
		fresh = append(fresh, fmt.Sprintf("  - %s %s %s/%s (%s)", e.Change, e.Kind, e.Owner, e.ID, e.File))
	}
	if len(fresh) == 0 {
		return ""
	}
	rememberTold(root, ruleEditsKey(session), append(told, freshKeys...))
	return "You edited or removed existing registry rule(s) or accepted decision(s):\n" +
		strings.Join(fresh, "\n") +
		"\nNever rewrite or weaken an existing invariant or accepted decision to make a violating change pass — confirm the user explicitly requested this change, or revert it and escalate."
}

func sessionStateKey(kind, session string) string {
	sum := sha256.Sum256([]byte(session))
	return kind + "-" + hex.EncodeToString(sum[:16])
}

func ruleEditsKey(session string) string { return sessionStateKey("re", session) }

func siblingsKey(session string) string { return sessionStateKey("sib", session) }

func docsKey(session string) string { return sessionStateKey("doc", session) }

func manualGatesKey(session string) string { return sessionStateKey("mg", session) }

type docsNotice struct{ primitive, text string }

type appliedCollector struct {
	idx   map[string]int
	files map[string][]string
	rules map[string]primitives.Invariant
}

func (a *appliedCollector) record(c *primitives.Registry, file string, told []string, out *[]docsNotice) {
	for _, app := range c.AppliedTo(file) {
		key := app.OwnerID() + "/" + app.Invariant.ID
		if slices.Contains(told, key) {
			continue
		}
		if _, ok := a.idx[key]; ok {
			a.files[key] = append(a.files[key], file)
			continue
		}
		a.idx[key] = len(*out)
		a.files[key] = []string{file}
		*out = append(*out, docsNotice{primitive: key})
		a.rules[key] = app.Invariant
	}
}

func (a *appliedCollector) finalize(out []docsNotice) {
	for _, key := range slices.Sorted(maps.Keys(a.idx)) {
		inv := a.rules[key]
		text := fmt.Sprintf("You changed %s, which %s also governs: %s", strings.Join(a.files[key], ", "), key, inv.Rule)
		if inv.Judge != "" {
			text += "\n  Ask of your change: " + inv.Judge
		}
		out[a.idx[key]].text = text
	}
}

func primitiveDocsNotice(p *primitives.Primitive, changed []string, goFile bool) (docsNotice, bool) {
	if len(p.Docs) == 0 && len(p.OnChange) == 0 {
		return docsNotice{}, false
	}
	if !goFile && len(p.OnChange) == 0 {
		return docsNotice{}, false
	}
	docs, touched := docsTouched(p.Docs, changed)
	if (touched || len(docs) == 0) && len(p.OnChange) == 0 {
		return docsNotice{}, false
	}
	return docsNotice{p.ID, formatDocsNotice(p, docs, touched)}, true
}

func docsTouched(refs []primitives.Ref, changed []string) ([]string, bool) {
	var docs []string
	touched := false
	for _, ref := range refs {
		docs = append(docs, ref.Value)
		touched = touched || slices.Contains(changed, ref.Value)
	}
	return docs, touched
}

func formatDocsNotice(p *primitives.Primitive, docs []string, touched bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You changed %s (%s)", p.ID, strings.TrimSuffix(p.Summary, "."))
	if len(docs) > 0 && !touched {
		fmt.Fprintf(&b, ", and none of its docs changed: %s. Update them, or say in your summary why this change needs none.", strings.Join(docs, ", "))
	} else {
		b.WriteString(".")
	}
	for _, ref := range p.OnChange {
		fmt.Fprintf(&b, "\n  Also, for this part: %s", ref.Value)
	}
	return b.String()
}

func docsNotices(c *primitives.Registry, changed, told []string) []docsNotice {
	var out []docsNotice
	seen := map[string]bool{}
	col := appliedCollector{
		idx:   map[string]int{},
		files: map[string][]string{},
		rules: map[string]primitives.Invariant{},
	}
	for _, file := range changed {
		col.record(c, file, told, &out)
		if c.IsTestFile(file) {
			continue
		}
		sourceFile := c.IsSourceFile(file)
		for _, p := range c.Chain(file) {
			if seen[p.ID] || slices.Contains(told, p.ID) {
				continue
			}
			if notice, ok := primitiveDocsNotice(p, changed, sourceFile); ok {
				seen[p.ID] = true
				out = append(out, notice)
			}
		}
	}
	col.finalize(out)
	return out
}

func commentOnly(root, base, file string, extraDirectives ...string) bool {
	if !strings.HasSuffix(file, ".go") {
		return false
	}
	before, err := gitShowFile(root, base, file)
	if err != nil {
		return false
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return false
	}
	defer dir.Close()
	after, err := dir.ReadFile(file)
	if err != nil {
		return false
	}
	a, okA := codeTokens(before, extraDirectives...)
	b, okB := codeTokens(after, extraDirectives...)
	return okA && okB && slices.Equal(a, b)
}

func codeTokens(src []byte, extraDirectives ...string) ([]string, bool) {
	var s scanner.Scanner
	fset := token.NewFileSet()
	ok := true
	s.Init(fset.AddFile("", fset.Base(), len(src)), src, func(token.Position, string) { ok = false }, scanner.ScanComments)
	var out []string
	for {
		_, tok, lit := s.Scan()
		if tok == token.EOF {
			return out, ok
		}
		if tok == token.COMMENT && !isCodeDirective(lit, extraDirectives) {
			continue
		}
		if tok == token.SEMICOLON && lit == "\n" {
			lit = ";"
		}
		out = append(out, tok.String()+" "+lit)
	}
}

func isCodeDirective(lit string, extra []string) bool {
	if strings.HasPrefix(lit, "//go:") || strings.HasPrefix(lit, "//gofastr:") || strings.HasPrefix(lit, "// +build") {
		return true
	}
	for _, p := range extra {
		if p != "" && strings.HasPrefix(lit, p) {
			return true
		}
	}
	return false
}

// packageGroup is one go vet or go test invocation: the module directory
// to run in, and the package patterns relative to it.
type packageGroup struct {
	dir  string
	pkgs []string
}

// ignoredGoPath reports whether rel sits inside a directory the go tool
// itself skips during package walks: vendor, testdata, or any segment starting
// with "_" or "." (per "go help packages").
func ignoredGoPath(rel string) bool {
	for seg := range strings.SplitSeq(path.Clean(rel), "/") {
		if seg == "" || seg == "." || seg == ".." {
			continue
		}
		if seg == "testdata" || seg == "vendor" || strings.HasPrefix(seg, "_") || strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}

func changedModules(root string, changed []string) []string {
	tree, err := os.OpenRoot(root)
	if err != nil {
		return nil
	}
	defer tree.Close()
	var dirs []string
	for _, file := range changed {
		if base := path.Base(file); base != "go.mod" && base != "go.sum" {
			continue
		}
		rel := path.Dir(file)
		if ignoredGoPath(rel) {
			continue
		}
		dir := filepath.Join(root, filepath.FromSlash(rel))
		if _, err := tree.Stat(path.Join(rel, "go.mod")); err == nil && !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

func changedPackageGroups(root string, changed []string) []packageGroup {
	seen := map[string][]string{}
	var order []string
	for _, file := range changed {
		dir := path.Dir(file)
		if !strings.HasSuffix(file, ".go") || ignoredGoPath(dir) {
			continue
		}
		abs := filepath.Join(root, filepath.FromSlash(dir))
		if matches, _ := filepath.Glob(filepath.Join(abs, "*.go")); len(matches) == 0 {
			continue
		}
		mod := enclosingModule(root, abs)
		rel, err := filepath.Rel(mod, abs)
		if err != nil {
			continue
		}
		pkg := "."
		if rel != "." {
			pkg = "./" + filepath.ToSlash(rel)
		}
		if _, ok := seen[mod]; !ok {
			order = append(order, mod)
		}
		if !slices.Contains(seen[mod], pkg) {
			seen[mod] = append(seen[mod], pkg)
		}
	}
	out := make([]packageGroup, 0, len(order))
	for _, dir := range order {
		out = append(out, packageGroup{dir: dir, pkgs: seen[dir]})
	}
	return out
}

func enclosingModule(root, dir string) string {
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		if dir == root {
			return root
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return root
		}
		dir = parent
	}
}

// treeState hashes the base commit and the changed files' content; it is
// empty, meaning "test", when a file cannot be read.
func treeState(root, baseCommit string, changed []string) string {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return ""
	}
	defer dir.Close()
	sum := sha256.New()
	fmt.Fprintf(sum, "base %s\n", baseCommit)
	for _, file := range changed {
		data, err := dir.ReadFile(file)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			fmt.Fprintf(sum, "%s deleted\n", file)
			continue
		case err != nil:
			return ""
		}
		fmt.Fprintf(sum, "%s present %d\n", file, len(data))
		sum.Write(data)
	}
	return hex.EncodeToString(sum.Sum(nil))
}

var failureLine = regexp.MustCompile(`^(--- FAIL|FAIL|panic:|\S+\.go:\d+:\d*:? |\s+\S+_test\.go:\d+: )`)

func failures(out string, n int) string {
	var kept []string
	for line := range strings.SplitSeq(out, "\n") {
		if failureLine.MatchString(line) {
			kept = append(kept, line)
		}
	}
	if len(kept) == 0 {
		return tail(out, n)
	}
	if len(kept) > n {
		kept = append(kept[:n], fmt.Sprintf("... and %d more lines", len(kept)-n))
	}
	return strings.Join(kept, "\n")
}

func tail(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

const hookStateDir = ".gofastr/primitives-hook"

var sessionName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`)

func toldFiles(root, session string) []string {
	if !sessionName.MatchString(session) {
		return nil
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil
	}
	defer dir.Close()
	data, err := dir.ReadFile(hookStateDir + "/" + session)
	if err != nil {
		return nil
	}
	return strings.Fields(string(data))
}

func rememberTold(root, session string, files []string) {
	if !sessionName.MatchString(session) {
		return
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return
	}
	defer dir.Close()
	if err := dir.MkdirAll(hookStateDir, 0o700); err != nil {
		return
	}
	state, err := dir.OpenFile(hookStateDir+"/"+session, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return
	}
	defer state.Close()
	if _, err := state.WriteString(strings.Join(files, "\n") + "\n"); err != nil {
		return
	}
}
