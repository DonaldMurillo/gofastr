package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/scanner"
	"go/token"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/primitives"
)

type hookEvent struct {
	Event   string `json:"hook_event_name"`
	Session string `json:"session_id"`
	Active  bool   `json:"stop_hook_active"`

	// Antigravity hooks send camelCase protojson fields.
	CamelEvent         string `json:"hookEventName"`
	ConversationID     string `json:"conversationId"`
	ContinuationActive bool   `json:"continuationActive"`
	TerminationReason  string `json:"terminationReason"`
	FullyIdle          *bool  `json:"fullyIdle"`
}

func (e hookEvent) antigravity() bool {
	return e.ConversationID != "" || e.CamelEvent != ""
}

func (e hookEvent) sessionID() string {
	if e.Session != "" {
		return e.Session
	}
	return e.ConversationID
}

func (e hookEvent) eventName() string {
	if e.Event != "" {
		return e.Event
	}
	return e.CamelEvent
}

func (e hookEvent) skipStop() bool {
	if e.Active || e.ContinuationActive {
		return true
	}
	if e.antigravity() {
		if e.FullyIdle != nil && !*e.FullyIdle {
			return true
		}
		if e.TerminationReason != "" && e.TerminationReason != "NO_TOOL_CALL" {
			return true
		}
	}
	return false
}

func readHookEvent(stdin io.Reader) (hookEvent, error) {
	var event hookEvent
	//gofastr:allow(GOFASTR1407) not a request body: the event comes from the harness process that started this hook, with no second parser to disagree with, and it carries keys this command does not read, which the strict decoder refuses
	err := json.NewDecoder(stdin).Decode(&event)
	return event, err
}

// hook answers a PostToolUse (Claude Code, Codex, omp) or PreInvocation
// (Antigravity) event with the same-job notice for each changed file that
// is a twins site the session was not yet told about.
func hook(c *primitives.Registry, stdin io.Reader, stdout io.Writer) int {
	event, err := readHookEvent(stdin)
	if err != nil {
		return 0
	}
	notice := freshTwinsNotice(c, event.sessionID())
	return writeHookOutput(stdout, event, notice)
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

func writeHookOutput(stdout io.Writer, event hookEvent, text string) int {
	if event.antigravity() {
		return writeAntigravityHook(stdout, text)
	}
	if text == "" {
		return 0
	}
	out := map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": event.eventName(), "additionalContext": text}}
	if err := json.NewEncoder(stdout).Encode(out); err != nil {
		return 2
	}
	return 0
}

func writeAntigravityHook(stdout io.Writer, text string) int {
	out := map[string]any{}
	if text != "" {
		out["injectSteps"] = []map[string]any{
			{"systemMessage": map[string]string{"systemMessage": text}},
		}
	}
	if err := json.NewEncoder(stdout).Encode(out); err != nil {
		return 2
	}
	return 0
}

var stopBudget = 5 * time.Minute

// stop answers a Stop event (Claude Code, Codex, Antigravity, omp), printing
// a block/continue decision when stopCheck has a reason to send the agent back.
func stop(c *primitives.Registry, loadFindings []primitives.Finding, stdin io.Reader, stdout, stderr io.Writer) int {
	event, err := readHookEvent(stdin)
	if err != nil {
		return 0
	}
	reason, warning := stopCheckEvent(c, loadFindings, event)
	if warning != "" {
		fmt.Fprintln(stderr, warning)
	}
	return writeStopOutput(stdout, event, reason)
}

func stopUnreadable(loadErr error, stdin io.Reader, stdout io.Writer) int {
	event, err := readHookEvent(stdin)
	if err != nil {
		return 0
	}
	if event.skipStop() {
		return writeStopOutput(stdout, event, "")
	}
	reason := stopBlock([]string{fmt.Sprintf("the primitives registry cannot be read: %v", loadErr)})
	return writeStopOutput(stdout, event, reason)
}

func writeStopOutput(stdout io.Writer, event hookEvent, reason string) int {
	if event.antigravity() {
		out := map[string]string{}
		if reason != "" {
			out["decision"] = "continue"
			out["reason"] = reason
		}
		if err := json.NewEncoder(stdout).Encode(out); err != nil {
			return 2
		}
		return 0
	}
	if reason == "" {
		return 0
	}
	if err := json.NewEncoder(stdout).Encode(map[string]string{"decision": "block", "reason": reason}); err != nil {
		return 2
	}
	return 0
}

func stopBlock(problems []string) string {
	return "What you changed does not pass yet. Fix it before you finish.\n\n" + strings.Join(problems, "\n")
}

// stopCheck returns why the session may not finish yet, or a warning when
// it could not tell.
func stopCheck(c *primitives.Registry, loadFindings []primitives.Finding, stdin io.Reader) (reason, warning string) {
	event, err := readHookEvent(stdin)
	if err != nil {
		return "", ""
	}
	return stopCheckEvent(c, loadFindings, event)
}

type stopScope struct {
	base    string
	changed []string
	groups  []packageGroup
	modules []string
}

func resolveStopScope(c *primitives.Registry) (stopScope, bool) {
	base := defaultBaseRef(c.Root)
	changed, err := changedFiles(c.Root, base)
	if err != nil {
		return stopScope{}, false
	}
	changed = slices.DeleteFunc(changed, func(file string) bool { return commentOnly(c.Root, base, file) })
	groups := changedPackageGroups(c.Root, changed)
	modules := changedModules(c.Root, changed)
	if len(groups) == 0 && len(modules) == 0 && !anyRegistryOrGoverned(c, changed) {
		return stopScope{}, false
	}
	return stopScope{base: base, changed: changed, groups: groups, modules: modules}, true
}

func anyRegistryOrGoverned(c *primitives.Registry, changed []string) bool {
	for _, file := range changed {
		if strings.HasPrefix(file, primitives.Dir+"/") || len(c.AppliedTo(file)) > 0 {
			return true
		}
		if slices.ContainsFunc(c.Chain(file), func(p *primitives.Primitive) bool { return len(p.OnChange) > 0 }) {
			return true
		}
	}
	return false
}

func lintAndStaleProblems(c *primitives.Registry, loadFindings []primitives.Finding) []string {
	var problems []string
	for _, f := range append(loadFindings, c.Lint()...) {
		problems = append(problems, f.String())
	}
	stale, err := c.Stale()
	if err != nil {
		return append(problems, fmt.Sprintf("generated files could not be checked: %v", err))
	}
	for _, rel := range slices.Sorted(maps.Keys(stale)) {
		problems = append(problems, fmt.Sprintf("%s is %s: run `go run ./cmd/primitives gen`", rel, stale[rel]))
	}
	return problems
}

func stopCheckEvent(c *primitives.Registry, loadFindings []primitives.Finding, event hookEvent) (reason, warning string) {
	if event.skipStop() {
		return "", ""
	}
	scope, ok := resolveStopScope(c)
	if !ok {
		return "", ""
	}
	state := stopTreeState(c.Root, scope.base, scope.changed)
	tested := state != "" && slices.Contains(toldFiles(c.Root, "stop-pass"), state)
	problems := lintAndStaleProblems(c, loadFindings)
	if !tested {
		goProblems, warn := runStopGoChecks(scope.modules, scope.groups)
		problems = append(problems, goProblems...)
		if warn != "" {
			if len(problems) == 0 {
				return "", warn
			}
			return stopBlock(problems), warn
		}
	}
	if len(problems) > 0 {
		return stopBlock(problems), ""
	}
	if state != "" {
		rememberTold(c.Root, "stop-pass", []string{state})
	}
	return collectStopReminders(c, event.sessionID(), scope.base, scope.changed), ""
}

func stopTreeState(root, base string, changed []string) string {
	commit, err := exec.Command("git", "-C", root, "rev-parse", "--verify", "--quiet", base).Output()
	if err != nil {
		return ""
	}
	return treeState(root, strings.TrimSpace(string(commit)), changed)
}

func runStopGoChecks(modules []string, groups []packageGroup) ([]string, string) {
	ctx, cancel := context.WithTimeout(context.Background(), stopBudget)
	defer cancel()
	problems, warn := buildChangedModules(ctx, modules)
	if warn != "" {
		return problems, warn
	}
	for _, args := range [][]string{{"vet"}, {"test", "-short", "-count=1"}} {
		p, w, failed := runGoGroupCheck(ctx, args, groups)
		problems = append(problems, p...)
		if w != "" || failed {
			return problems, w
		}
	}
	return problems, ""
}

func buildChangedModules(ctx context.Context, modules []string) ([]string, string) {
	var problems []string
	for _, dir := range modules {
		failText, err := runGoCommand(ctx, dir, "build", "./...")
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

func runGoCommand(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = dir
	cmd.WaitDelay = 10 * time.Second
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
	if len(lines) == 0 {
		return ""
	}
	return "Before you finish:\n\n" + strings.Join(lines, "\n\n")
}

const siblingsQuestion = "Does any other code path do the same job as the one you changed: a sibling handler, another mode or spelling of the same input, the layer above or below? " +
	"Check them for the same defect or the same missing change. Fix what you find, or list in your summary the paths you checked and why each needs nothing."

func ruleEditStopNotice(root, session, base string, changed []string) string {
	edits := collectRuleEdits(root, checkOptions{base: base}, base, changed)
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
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		goFile := strings.HasSuffix(file, ".go")
		for _, p := range c.Chain(file) {
			if seen[p.ID] || slices.Contains(told, p.ID) {
				continue
			}
			if notice, ok := primitiveDocsNotice(p, changed, goFile); ok {
				seen[p.ID] = true
				out = append(out, notice)
			}
		}
	}
	col.finalize(out)
	return out
}

func commentOnly(root, base, file string) bool {
	if !strings.HasSuffix(file, ".go") {
		return false
	}
	before, err := exec.Command("git", "-C", root, "show", base+":"+file).Output()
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
	a, okA := codeTokens(before)
	b, okB := codeTokens(after)
	return okA && okB && slices.Equal(a, b)
}

func codeTokens(src []byte) ([]string, bool) {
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
		if tok == token.COMMENT {
			if !strings.HasPrefix(lit, "//go:") && !strings.HasPrefix(lit, "//gofastr:") && !strings.HasPrefix(lit, "// +build") {
				continue
			}
		}
		if tok == token.SEMICOLON && lit == "\n" {
			lit = ";"
		}
		out = append(out, tok.String()+" "+lit)
	}
}

// packageGroup is one go vet or go test invocation: the module directory
// to run in, and the package patterns relative to it.
type packageGroup struct {
	dir  string
	pkgs []string
}

// ignoredGoPath reports whether rel sits inside a directory the go tool
// itself skips during package walks: testdata, or any path segment starting
// with "_" or "." (per "go help packages").
func ignoredGoPath(rel string) bool {
	for seg := range strings.SplitSeq(path.Clean(rel), "/") {
		if seg == "" || seg == "." || seg == ".." {
			continue
		}
		if seg == "testdata" || strings.HasPrefix(seg, "_") || strings.HasPrefix(seg, ".") {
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
