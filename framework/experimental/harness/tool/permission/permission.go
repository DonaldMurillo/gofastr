// Package permission decides tool calls through session, persistent, profile, and quiet-mode rules.
package permission

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/internal/shellword"
	"github.com/DonaldMurillo/gofastr/internal/fileperm"
	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
)

// Decision is what the engine does with a tool call.
type Decision uint8

const (
	DecisionAsk Decision = iota
	DecisionAllow
	DecisionDeny
)

func (d Decision) String() string {
	return cmp.Or(map[Decision]string{DecisionAllow: "allow", DecisionDeny: "deny"}[d], "ask")
}

type (
	// Rule maps a tool call to a Decision.
	Rule struct {
		// Tool is the tool name, or "*" for any.
		Tool string
		// ArgvGlob is the call's argv summary (the Bash command, or "Read:<path>" and the like); empty matches any.
		ArgvGlob string
		// Glob makes ArgvGlob a filepath.Match pattern instead of a literal.
		Glob bool `json:",omitempty"`
		// Action is the Decision when the rule matches.
		Action Decision
		// Dir is the working directory a persistent rule was granted in and applies in; other rules ignore it.
		Dir string `json:",omitempty"`
	}
	// Engine decides tool calls; it is safe for concurrent use.
	Engine struct {
		mu                            sync.RWMutex
		profileRules, persistentRules []Rule
		sessionRules                  map[ids.SessionID][]Rule

		// PersistencePath is the JSON file holding the "Allow always" rules; empty keeps them in memory.
		PersistencePath string
		// WorkingDir is the sessions' working directory, stamped on persistent rules and bounding quiet mode.
		WorkingDir string

		// QuietMode allows read-only calls on the preset's allow-list whose paths stay under WorkingDir.
		QuietMode bool
		// StrictPermissions asks for every call no rule decides, QuietMode notwithstanding.
		StrictPermissions bool
	}
	// PresetFile is the JSON form of a profile's permission preset.
	PresetFile struct {
		SchemaVersion int    `json:"schema_version"`
		Rules         []Rule `json:"rules"`
	}
)

// ErrPromotionShadowed is returned by Promote when an earlier rule would decide the promoted rule's calls differently.
var ErrPromotionShadowed = errors.New("permission: an earlier rule with another action covers the promoted rule")

// Match reports whether the rule applies to a call of tool with argv summary argv.
func (r Rule) Match(tool, argv string) bool {
	if (r.Tool != "*" && r.Tool != tool) || (r.ArgvGlob != "" && !r.Glob && r.ArgvGlob != argv) {
		return false
	}
	if r.ArgvGlob == "" || !r.Glob {
		return true
	}
	ok, _ := filepath.Match(r.ArgvGlob, argv)
	return ok
}

// New returns an Engine with the given profile rules and QuietMode on.
func New(profileRules []Rule) *Engine {
	return &Engine{profileRules: profileRules, sessionRules: map[ids.SessionID][]Rule{}, QuietMode: true}
}

// Evaluate returns the Decision for a call: session, persistent (for WorkingDir), profile, quiet mode, else ask.
func (e *Engine) Evaluate(session ids.SessionID, toolName, argv string, mutating bool) Decision {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if d, ok := e.matchFirst(e.sessionRules[session], toolName, argv); ok {
		return d
	}
	for _, r := range e.persistentRules {
		if r.Dir == e.WorkingDir && e.ruleMatches(r, toolName, argv) {
			return r.Action
		}
	}
	if d, ok := e.matchFirst(e.profileRules, toolName, argv); ok {
		return d
	}
	if !e.StrictPermissions && e.QuietMode && quietPathsInside(e.WorkingDir, toolName, argv) {
		return DecisionAllow
	}
	return DecisionAsk
}
func (e *Engine) ruleMatches(r Rule, toolName, argv string) bool {
	return r.Match(toolName, argv) || (r.Action == DecisionDeny && denyPathAliasMatches(e.WorkingDir, r, toolName, argv))
}
func (e *Engine) matchFirst(rules []Rule, toolName, argv string) (Decision, bool) {
	for _, r := range rules {
		if e.ruleMatches(r, toolName, argv) {
			return r.Action, true
		}
	}
	return DecisionAsk, false
}

// AddSessionRule / ListSessionRules / RevokeSessionRule manage per-session rules.
func (e *Engine) AddSessionRule(session ids.SessionID, r Rule) {
	e.mu.Lock()
	e.sessionRules[session] = append(e.sessionRules[session], r)
	e.mu.Unlock()
}
func (e *Engine) ListSessionRules(session ids.SessionID) []Rule {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return slices.Clone(e.sessionRules[session])
}

// RevokeSessionRule removes session's rule at index; an index out of range does nothing.
func (e *Engine) RevokeSessionRule(session ids.SessionID, index int) {
	e.mu.Lock()
	if src := e.sessionRules[session]; index >= 0 && index < len(src) {
		e.sessionRules[session] = slices.Delete(src, index, index+1)
	}
	e.mu.Unlock()
}

var controlActions = map[control.Decision]Decision{control.DecisionAllow: DecisionAllow, control.DecisionDeny: DecisionDeny}

// AnswerToRule / AnswerToRuleWithPersist turn a permission answer into a literal Rule (and persist flag for ScopeAlways).
func AnswerToRule(toolName, argvSummary string, ans control.AnswerPermission) (Rule, bool) {
	if r, persist, ok := AnswerToRuleWithPersist(toolName, argvSummary, ans); ok && !persist {
		return r, true
	}
	return Rule{}, false
}

// AnswerToRuleWithPersist is AnswerToRule plus ScopeAlways, which returns a literal rule and true for persist.
func AnswerToRuleWithPersist(toolName, argvSummary string, ans control.AnswerPermission) (Rule, bool, bool) {
	r := Rule{Tool: toolName, Action: controlActions[ans.Decision]}
	switch ans.Scope {
	case control.ScopeAlways:
		r.ArgvGlob = argvSummary
		return r, true, true
	case control.ScopeArgvGlob:
		r.ArgvGlob = argvSummary
	case control.ScopeSessionWide:
		r.Tool = "*"
	case control.ScopeTool:
	default:
		return Rule{}, false, false
	}
	return r, false, true
}

// LoadPreset / SavePreset read and atomically write owner-only sorted preset files.
func LoadPreset(path string) (*PresetFile, error) {
	var pf PresetFile
	if _, err := readJSONFile(path, &pf); err != nil {
		return nil, fmt.Errorf("permission: %w", err)
	}
	pf.SchemaVersion = cmp.Or(pf.SchemaVersion, 1)
	return &pf, nil
}

// SavePreset writes pf to path owner-only through a temporary file and a rename, its rules sorted by Tool and ArgvGlob.
func SavePreset(path string, pf *PresetFile) error {
	pf.SchemaVersion = cmp.Or(pf.SchemaVersion, 1)
	sortRules(pf.Rules)
	return writeRuleFile(path, pf)
}

// LoadPersistentRules / AddPersistentRule / ListPersistentRules manage persistent per-directory rules.
func (e *Engine) LoadPersistentRules() error {
	if e.PersistencePath == "" {
		return nil
	}
	var f struct{ Rules []Rule }
	if ok, err := readJSONFile(e.PersistencePath, &f); err != nil || !ok {
		return err
	}
	e.mu.Lock()
	e.persistentRules = slices.Clone(f.Rules)
	e.mu.Unlock()
	return nil
}

// AddPersistentRule adds r, stamped with WorkingDir when it names no Dir, and saves the list; a failed save still keeps r in memory.
func (e *Engine) AddPersistentRule(r Rule) error {
	e.mu.Lock()
	r.Dir = cmp.Or(r.Dir, e.WorkingDir)
	e.persistentRules = append(e.persistentRules, r)
	rules := slices.Clone(e.persistentRules)
	e.mu.Unlock()
	if e.PersistencePath == "" {
		return nil
	}
	return writeRuleFile(e.PersistencePath, struct {
		Version int    `json:"version"`
		Rules   []Rule `json:"rules"`
	}{1, rules})
}
func (e *Engine) ListPersistentRules() []Rule {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return slices.Clone(e.persistentRules)
}

// Promote / PromoteByDescription promote a session rule into presetPath and profile rules unless shadowed.
func (e *Engine) Promote(presetPath string, session ids.SessionID, index int) (Rule, error) {
	rules := e.ListSessionRules(session)
	if index < 0 || index >= len(rules) {
		return Rule{}, fmt.Errorf("permission: index %d out of range (have %d session rules)", index, len(rules))
	}
	rule := rules[index]
	pf, err := LoadPreset(presetPath)
	if err != nil {
		return Rule{}, err
	}
	changed := upsertRule(&pf.Rules, rule)
	sortRules(pf.Rules)
	e.mu.Lock()
	defer e.mu.Unlock()
	profile := slices.Clone(e.profileRules)
	upsertRule(&profile, rule)
	persistent := slices.DeleteFunc(slices.Clone(e.persistentRules), func(r Rule) bool { return r.Dir != e.WorkingDir })
	if shadowed(persistent, rule) || shadowed(profile, rule) || shadowed(pf.Rules, rule) {
		return Rule{}, fmt.Errorf("%w: %s:%s", ErrPromotionShadowed, rule.Tool, rule.ArgvGlob)
	}
	if changed {
		if err := SavePreset(presetPath, pf); err != nil {
			return Rule{}, err
		}
	}
	e.profileRules = profile
	if i := slices.Index(e.sessionRules[session], rule); i >= 0 {
		e.sessionRules[session] = slices.Delete(e.sessionRules[session], i, i+1)
	}
	return rule, nil
}

// PromoteByDescription promotes the session rule named "Tool" or "Tool:ArgvGlob".
func (e *Engine) PromoteByDescription(presetPath string, session ids.SessionID, desc string) (Rule, error) {
	tool, argv, _ := strings.Cut(desc, ":")
	if tool == "" {
		return Rule{}, errors.New("permission: PromoteByDescription wants 'Tool[:ArgvGlob]'")
	}
	for i, r := range e.ListSessionRules(session) {
		if r.Tool == tool && r.ArgvGlob == argv {
			return e.Promote(presetPath, session, i)
		}
	}
	return Rule{}, fmt.Errorf("permission: no matching session rule for %q", desc)
}

func readJSONFile(path string, dst any) (bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s: %w", path, err)
	}
	if err := json.Unmarshal(data, dst); err != nil {
		return false, fmt.Errorf("parse %s: %w", path, err)
	}
	return true, nil
}
func writeRuleFile(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err == nil {
		if err = fileperm.MkdirPrivate(filepath.Dir(path)); err == nil {
			err = fileperm.ReplaceOwnerOnly(path, data)
		}
	}
	return err
}
func sortRules(rules []Rule) {
	slices.SortStableFunc(rules, func(a, b Rule) int { return cmp.Or(cmp.Compare(a.Tool, b.Tool), cmp.Compare(a.ArgvGlob, b.ArgvGlob)) })
}
func sameKey(a, b Rule) bool { return a.Tool == b.Tool && a.ArgvGlob == b.ArgvGlob && a.Glob == b.Glob }
func shadowed(rules []Rule, p Rule) bool {
	for _, r := range rules {
		if sameKey(r, p) {
			return r.Action != p.Action
		}
		if r.Action != p.Action && overlaps(r, p) {
			return true
		}
	}
	return false
}
func overlaps(a, b Rule) bool {
	if a.Tool != "*" && b.Tool != "*" && a.Tool != b.Tool {
		return false
	}
	if a.ArgvGlob == "" || b.ArgvGlob == "" || (a.Glob && b.Glob) {
		return true
	}
	if b.Glob {
		return b.Match(b.Tool, a.ArgvGlob)
	}
	return a.Match(a.Tool, b.ArgvGlob)
}
func upsertRule(rules *[]Rule, r Rule) bool {
	if i := slices.IndexFunc(*rules, func(have Rule) bool { return sameKey(have, r) }); i >= 0 {
		if (*rules)[i].Action == r.Action {
			return false
		}
		(*rules)[i].Action = r.Action
		return true
	}
	*rules = append(*rules, r)
	return true
}

// ArgvSummary spells a tool call as the string permission rules match, prompts show and quiet mode parses.
func ArgvSummary(toolName string, args []byte) string {
	var val string
	switch toolName {
	case "Bash":
		a := decodeArgs[struct {
			Cmd, Cwd string
			Env      map[string]string
		}](args)
		return bashArgvSummary(a.Cmd, a.Cwd, a.Env)
	case "Read", "Write", "Edit", "Ls":
		val = decodeArgs[struct{ Path string }](args).Path
	case "Glob":
		a := decodeArgs[struct{ Pattern, Root string }](args)
		val = searchSummary(a.Pattern, "--root", a.Root)
	case "Grep":
		a := decodeArgs[struct{ Pattern, Path, Glob string }](args)
		val = searchSummary(a.Pattern, "--path", a.Path, "--glob", a.Glob)
	case "WebFetch":
		val = decodeArgs[struct{ URL string }](args).URL
	}
	if val != "" {
		return toolName + ":" + val
	}
	return toolName
}

func decodeArgs[T any](args []byte) T {
	var a, none T
	if jsonexact.Unmarshal(args, &a) != nil {
		return none
	}
	return a
}

func bashArgvSummary(cmd, cwd string, env map[string]string) string {
	if cmd == "" {
		return "Bash"
	}
	var sb strings.Builder
	if cwd != "" {
		sb.WriteString("cd " + quoteWord(cwd, shellSafe) + " && ")
	}
	if len(env) > 0 {
		sb.WriteString("env ")
		for _, k := range slices.Sorted(maps.Keys(env)) {
			sb.WriteString(quoteWord(k+"="+env[k], shellSafe) + " ")
		}
	}
	sb.WriteString(cmd)
	return sb.String()
}
func searchSummary(pattern string, flagValues ...string) string {
	if pattern == "" {
		return ""
	}
	var b strings.Builder
	b.WriteString(quoteWord(pattern, searchPlain))
	for i := 0; i+1 < len(flagValues); i += 2 {
		if v := flagValues[i+1]; v != "" {
			b.WriteString(" " + flagValues[i] + " " + quoteWord(v, searchPlain))
		}
	}
	return b.String()
}
func quoteWord(s string, plain func(string) bool) string {
	if plain(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
func shellSafe(s string) bool {
	return strings.Trim(s, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-./:=@%+,") == ""
}
func searchPlain(s string) bool { return !strings.ContainsAny(s, " \t\n\r\v\f'\"\\") }

var (
	quietBashAllowed  = []string{"git status", "git log", "git diff", "git branch", "git show", "git config --get", "ls", "pwd", "cat", "head", "tail", "wc", "grep", "rg", "find", "echo"}
	execArgFlags      = strings.Fields("-exec -execdir -ok -okdir -delete -fprintf -fls -fprint --pre --hostname-bin --output -o")
	execArgPrefixes   = strings.Fields("-fprint -fls -exec -ok")
	gitBranchListing  = strings.Fields("-a --all -r --remotes -v -vv --verbose --show-current -l --list --no-color")
	quietPathCommands = strings.Fields("cat head tail wc grep rg find ls git")
)

func hasExecArg(cmd string) bool {
	return slices.ContainsFunc(strings.Fields(cmd), func(tok string) bool {
		tok, _, _ = strings.Cut(shellword.Strip(tok), "=")
		return slices.Contains(execArgFlags, tok) || slices.ContainsFunc(execArgPrefixes, func(p string) bool { return strings.HasPrefix(tok, p) })
	})
}
func bashQuietAllow(cmd string) bool {
	if cmd = strings.TrimSpace(cmd); cmd == "" || strings.ContainsAny(cmd, ";&|`$<>()\n\r") || hasUnquotedBrace(cmd) || hasExecArg(cmd) {
		return false
	}
	for _, p := range quietBashAllowed {
		if rest, ok := strings.CutPrefix(cmd, p+" "); cmd == p || (ok && (p != "git branch" || gitBranchLists(rest))) {
			return true
		}
	}
	return false
}
func hasUnquotedBrace(s string) bool {
	var discard strings.Builder
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '\'', '"':
			next, ok := readQuoted(s, i, s[i], &discard)
			if !ok {
				return false
			}
			i = next
		case '{', '}':
			return true
		}
	}
	return false
}
func gitBranchLists(args string) bool {
	fields := strings.Fields(args)
	for i, f := range fields {
		fields[i] = shellword.Strip(f)
	}
	list := slices.Contains(fields, "--list") || slices.Contains(fields, "-l")
	return !slices.ContainsFunc(fields, func(f string) bool {
		if strings.HasPrefix(f, "-") {
			return !slices.Contains(gitBranchListing, f)
		}
		return !list
	})
}
func resolveWorkingDir(base string) (string, bool) {
	if base != "" {
		return base, true
	}
	wd, err := os.Getwd()
	return wd, err == nil
}
func quietPathsInside(base, toolName, argv string) bool {
	if toolName == "Bash" && !bashQuietAllow(argv) {
		return false
	}
	base, ok := resolveWorkingDir(base)
	baseReal, err := filepath.EvalSymlinks(base)
	if !ok || err != nil {
		return false
	}
	switch toolName {
	case "Read", "Ls":
		p, ok := strings.CutPrefix(argv, toolName+":")
		return (toolName == "Ls" && argv == "Ls") || (ok && pathInside(base, baseReal, p))
	case "Glob":
		pat, flags, ok := parseSearchFlags(argv, "Glob:", "--root")
		root := cmp.Or(flags["--root"], ".")
		return ok && pathInside(base, baseReal, root) && toolGlobInside(base, baseReal, root, pat)
	case "Grep":
		_, flags, ok := parseSearchFlags(argv, "Grep:", "--path", "--glob")
		p, g := cmp.Or(flags["--path"], "."), flags["--glob"]
		return ok && pathInside(base, baseReal, p) && (g == "" || toolGlobInside(base, baseReal, p, g))
	case "Bash":
		return bashPathsInside(base, baseReal, argv)
	}
	return false
}
func parseSearchFlags(argv, prefix string, allowed ...string) (string, map[string]string, bool) {
	rest, ok := strings.CutPrefix(argv, prefix)
	words, ok2 := splitWords(rest)
	if !ok || !ok2 || len(words) == 0 || len(words)%2 == 0 {
		return "", nil, false
	}
	vals := map[string]string{}
	for i := 1; i < len(words); i += 2 {
		if !slices.Contains(allowed, words[i]) {
			return "", nil, false
		}
		vals[words[i]] = words[i+1]
	}
	return words[0], vals, true
}
func bashPathsInside(base, baseReal, cmd string) bool {
	words, ok := splitWords(cmd)
	if !ok || len(words) == 0 {
		return false
	}
	if !slices.Contains(quietPathCommands, words[0]) {
		return true
	}
	return !slices.ContainsFunc(words[1:], func(w string) bool {
		if len(w) > 1 && w[0] == '-' {
			return !bashFlagInside(base, baseReal, words[0], w)
		}
		return !shellPathInside(base, baseReal, w)
	})
}
func bashFlagInside(base, baseReal, prog, w string) bool {
	if _, v, ok := strings.Cut(w, "="); ok {
		return shellPathInside(base, baseReal, v)
	}
	if strings.HasPrefix(w, "--") {
		return true
	}
	if strings.ContainsAny(w, `/\~`) {
		return false
	}
	if i := strings.IndexAny(w[1:], "fg"); (prog == "grep" || prog == "rg" || prog == "git") && i >= 0 && i+2 < len(w) {
		return shellPathInside(base, baseReal, w[i+2:])
	}
	return true
}
func shellPathInside(base, baseReal, w string) bool {
	if !pathInside(base, baseReal, w) {
		return false
	}
	if !strings.ContainsAny(w, "*?[") {
		return true
	}
	if !filepath.IsAbs(w) {
		w = filepath.Join(base, w)
	}
	matches, err := filepath.Glob(w)
	return err == nil && !slices.ContainsFunc(matches, func(m string) bool { return !pathInside(base, baseReal, m) })
}
func toolGlobInside(base, baseReal, root, pattern string) bool {
	if pattern == "" || filepath.IsAbs(pattern) || strings.HasPrefix(pattern, "/") || !pathInside(base, baseReal, pattern) {
		return false
	}
	parts := []string{root}
	for seg := range strings.SplitSeq(filepath.ToSlash(pattern), "/") {
		if strings.ContainsAny(seg, "*?[{") {
			break
		}
		parts = append(parts, seg)
	}
	return pathInside(base, baseReal, filepath.Join(parts...))
}
func pathInside(base, baseReal, p string) bool {
	if p == "" || strings.HasPrefix(p, "~") || strings.ContainsAny(p, "$`\x00") || isUnplacedRootOrVolume(p) ||
		slices.Contains(strings.Split(strings.ReplaceAll(p, `\`, "/"), "/"), "..") {
		return false
	}
	real, ok := resolveUnder(base, p)
	rel, err := filepath.Rel(baseReal, real)
	return ok && err == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)))
}
func isUnplacedRootOrVolume(p string) bool {
	return !filepath.IsAbs(p) && (strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\`) || filepath.VolumeName(p) != "" ||
		(len(p) >= 2 && p[1] == ':' && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z'))))
}
func denyPathAliasMatches(base string, r Rule, toolName, argv string) bool {
	rulePath, ok1 := toolArgvPath(toolName, r.ArgvGlob)
	callPath, ok2 := toolArgvPath(toolName, argv)
	base, ok3 := resolveWorkingDir(base)
	if r.Glob || (r.Tool != "*" && r.Tool != toolName) || !ok1 || !ok2 || !ok3 {
		return false
	}
	rReal, ok1 := resolveUnder(base, rulePath)
	cReal, ok2 := resolveUnder(base, callPath)
	return ok1 && ok2 && rReal == cReal
}
func toolArgvPath(toolName, argv string) (string, bool) {
	if toolName == "Ls" && argv == "Ls" {
		return ".", true
	}
	p, ok := strings.CutPrefix(argv, toolName+":")
	return p, ok && p != "" && slices.Contains([]string{"Read", "Write", "Edit", "Ls"}, toolName)
}
func resolveUnder(base, p string) (string, bool) {
	if !filepath.IsAbs(p) {
		p = filepath.Join(base, p)
	}
	var rest []string
	for cur := filepath.Clean(p); ; cur = filepath.Dir(cur) {
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			slices.Reverse(rest)
			return filepath.Join(append([]string{real}, rest...)...), true
		}
		if filepath.Dir(cur) == cur {
			return "", false
		}
		rest = append(rest, filepath.Base(cur))
	}
}
func splitWords(s string) ([]string, bool) {
	var words []string
	var cur strings.Builder
	in := false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case ' ', '\t':
			if in {
				words, in = append(words, cur.String()), false
				cur.Reset()
			}
		case '\'', '"':
			next, ok := readQuoted(s, i, c, &cur)
			if !ok {
				return nil, false
			}
			in, i = true, next
		case '\\':
			if i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
			}
			in = true
		default:
			cur.WriteByte(c)
			in = true
		}
	}
	if in {
		words = append(words, cur.String())
	}
	return words, true
}
func readQuoted(s string, i int, quote byte, cur *strings.Builder) (int, bool) {
	if quote == '\'' {
		if j := strings.IndexByte(s[i+1:], '\''); j >= 0 {
			cur.WriteString(s[i+1 : i+1+j])
			return i + j + 1, true
		}
		return 0, false
	}
	for i++; i < len(s) && s[i] != '"'; i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
		}
		cur.WriteByte(s[i])
	}
	return i, i < len(s)
}
