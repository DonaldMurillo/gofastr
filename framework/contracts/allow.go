package contracts

import (
	"fmt"
	"go/ast"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	coreyaml "github.com/DonaldMurillo/gofastr/core/yaml"
)

// AllowEntry is one config-level suppression declared under `contracts.allow`
// in gofastr.settings.yml. It matches findings without depending on line
// numbers by combining rule ID with one or more target selectors (file, files,
// function, functions, or message substring) and a mandatory reason.
type AllowEntry struct {
	Rule      string   `json:"rule"`
	File      string   `json:"file,omitempty"`
	Files     []string `json:"files,omitempty"`
	Function  string   `json:"function,omitempty"`
	Functions []string `json:"functions,omitempty"`
	Match     string   `json:"match,omitempty"`
	Reason    string   `json:"reason"`
	Line      int      `json:"-"`
}

func parseAllowEntries(path string, node *coreyaml.Node) ([]AllowEntry, error) {
	if node == nil || node.Kind != coreyaml.List {
		line := 0
		if node != nil {
			line = node.Line
		}
		return nil, fmt.Errorf("%s:%d: contracts.allow must be a list", path, line)
	}
	out := make([]AllowEntry, 0, len(node.List))
	for _, item := range node.List {
		entry, err := parseAllowEntry(path, item)
		if err != nil {
			return nil, err
		}
		out = append(out, entry)
	}
	return out, nil
}

func parseAllowEntry(path string, node *coreyaml.Node) (AllowEntry, error) {
	if node == nil || node.Kind != coreyaml.Map {
		line := 0
		if node != nil {
			line = node.Line
		}
		return AllowEntry{}, fmt.Errorf("%s:%d: contracts.allow entry must be a map", path, line)
	}
	entry := AllowEntry{Line: node.Line}
	for _, key := range slices.Sorted(maps.Keys(node.Map)) {
		if err := applyAllowEntryKey(path, key, node.Map[key], &entry); err != nil {
			return AllowEntry{}, err
		}
	}
	if err := validateAllowEntry(path, &entry); err != nil {
		return AllowEntry{}, err
	}
	return entry, nil
}

func applyAllowEntryKey(path, key string, child *coreyaml.Node, entry *AllowEntry) error {
	switch key {
	case "rule":
		v, err := stringValue(path, child)
		entry.Rule = v
		return err
	case "file":
		v, err := stringValue(path, child)
		entry.File = v
		return err
	case "files":
		list, err := nonEmptyStringList(path, child, "allow.files")
		entry.Files = list
		return err
	case "function":
		v, err := stringValue(path, child)
		entry.Function = v
		return err
	case "functions":
		list, err := nonEmptyStringList(path, child, "allow.functions")
		entry.Functions = list
		return err
	case "match":
		v, err := stringValue(path, child)
		entry.Match = v
		return err
	case "reason":
		v, err := stringValue(path, child)
		entry.Reason = v
		return err
	default:
		return fmt.Errorf("%s:%d: unknown key %q under contracts.allow entry", path, child.Line, key)
	}
}

func nonEmptyStringList(path string, node *coreyaml.Node, label string) ([]string, error) {
	list, err := stringList(path, node)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("%s:%d: %s must not be empty", path, node.Line, label)
	}
	for i, s := range list {
		list[i] = strings.TrimSpace(s)
		if list[i] == "" {
			return nil, fmt.Errorf("%s:%d: %s[%d] must not be empty", path, node.Line, label, i)
		}
	}
	return list, nil
}

func validateAllowEntry(path string, entry *AllowEntry) error {
	trimAllowEntry(entry)
	if entry.Rule == "" {
		return fmt.Errorf("%s:%d: contracts.allow entry requires a rule", path, entry.Line)
	}
	if strings.EqualFold(entry.Rule, "all") || entry.Rule == "*" {
		return fmt.Errorf("%s:%d: contracts.allow rule %q is not allowed: name each rule explicitly", path, entry.Line, entry.Rule)
	}
	rule, ok := LookupRule(entry.Rule)
	if !ok {
		return unknownRuleConfigErr(path, entry.Line, entry.Rule)
	}
	entry.Rule = rule.ID
	if entry.Reason == "" {
		return fmt.Errorf("%s:%d: contracts.allow entry for %s requires a non-empty reason", path, entry.Line, entry.Rule)
	}
	if err := validateTrimmedList(path, entry.Line, "allow.files", entry.Files); err != nil {
		return err
	}
	if err := validateTrimmedList(path, entry.Line, "allow.functions", entry.Functions); err != nil {
		return err
	}
	if !entry.hasSelector() {
		return fmt.Errorf("%s:%d: contracts.allow entry for %s requires at least one selector (file, files, function, functions, or match); use rules.%s: off to disable a rule globally",
			path, entry.Line, entry.Rule, entry.Rule)
	}
	return nil
}

// Validate trims and validates e as a contracts.allow entry, normalizing its
// rule ID when valid.
func (e *AllowEntry) Validate() error {
	return validateAllowEntry("allow", e)
}

func trimAllowEntry(entry *AllowEntry) {
	entry.Rule = strings.TrimSpace(entry.Rule)
	entry.File = strings.TrimSpace(entry.File)
	entry.Function = strings.TrimSpace(entry.Function)
	entry.Match = strings.TrimSpace(entry.Match)
	entry.Reason = strings.TrimSpace(entry.Reason)
	for i := range entry.Files {
		entry.Files[i] = strings.TrimSpace(entry.Files[i])
	}
	for i := range entry.Functions {
		entry.Functions[i] = strings.TrimSpace(entry.Functions[i])
	}
}

func validateTrimmedList(path string, line int, label string, items []string) error {
	for i, s := range items {
		if s == "" {
			return fmt.Errorf("%s:%d: %s[%d] must not be empty", path, line, label, i)
		}
	}
	return nil
}

func (e AllowEntry) hasSelector() bool {
	return e.File != "" || len(e.Files) > 0 || e.Function != "" || len(e.Functions) > 0 || e.Match != ""
}

// Key returns a canonical identity string used for deduplicating allow entries.
func (e AllowEntry) Key() string {
	ruleID := e.Rule
	if r, ok := LookupRule(ruleID); ok {
		ruleID = r.ID
	}
	files := make([]string, len(e.Files))
	for i, f := range e.Files {
		files[i] = normalizeAllowPath(f)
	}
	slices.Sort(files)
	funcs := slices.Clone(e.Functions)
	slices.Sort(funcs)
	return strings.Join([]string{
		ruleID,
		normalizeAllowPath(e.File),
		strings.Join(files, "\x00"),
		e.Function,
		strings.Join(funcs, "\x00"),
		e.Match,
	}, "\x1f")
}

func normalizeAllowPath(p string) string {
	s := strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	s = strings.TrimPrefix(s, "./")
	return s
}

func (e AllowEntry) relaxationSummary() string {
	var parts []string
	if e.File != "" {
		parts = append(parts, "file="+e.File)
	}
	if len(e.Files) > 0 {
		parts = append(parts, "files=["+strings.Join(e.Files, ",")+"]")
	}
	if e.Function != "" {
		parts = append(parts, "function="+e.Function)
	}
	if len(e.Functions) > 0 {
		parts = append(parts, "functions=["+strings.Join(e.Functions, ",")+"]")
	}
	if e.Match != "" {
		parts = append(parts, "match="+strconv.Quote(e.Match))
	}
	return fmt.Sprintf("allow %s (%s)", e.Rule, strings.Join(parts, ", "))
}

// AllowFor reports whether any entry in Config.Allow suppresses diagnostic d
// for rule, returning the entry's reason when matched. When Config.Path lives
// in an ancestor directory of p.Root, diagnostic and peer paths are rebased
// relative to filepath.Dir(Config.Path) so entries work consistently from both
// the config root and any subdirectory.
func (c *Config) AllowFor(p *Pass, d Diagnostic, rule Rule) (string, bool) {
	if c == nil || len(c.Allow) == 0 {
		return "", false
	}
	prefix := allowPathPrefix(c.Path, p)
	for _, entry := range c.Allow {
		if entry.matches(p, d, rule, prefix) {
			return entry.Reason, true
		}
	}
	return "", false
}

func (e AllowEntry) matches(p *Pass, d Diagnostic, rule Rule, prefix string) bool {
	if !allowRuleMatches(e.Rule, rule) || !e.hasSelector() {
		return false
	}
	file := rebaseDiagPath(prefix, d.File)
	if e.File != "" && (file == "" || !matchGlob(e.File, file)) {
		return false
	}
	if len(e.Files) > 0 && !allowFilesMatch(e.Files, d, prefix) {
		return false
	}
	if e.Function != "" && !MatchFuncName(e.Function, DiagnosticFuncName(p, d)) {
		return false
	}
	if len(e.Functions) > 0 && !allowFunctionsMatch(e.Functions, p, d) {
		return false
	}
	if e.Match != "" && !strings.Contains(d.Message, e.Match) {
		return false
	}
	return true
}

func allowPathPrefix(configPath string, p *Pass) string {
	if configPath == "" || p == nil || p.Root == "" {
		return ""
	}
	cfgDir, err1 := filepath.Abs(filepath.Dir(configPath))
	passRoot, err2 := filepath.Abs(p.Root)
	if err1 != nil || err2 != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(cfgDir); err == nil {
		cfgDir = resolved
	}
	if resolved, err := filepath.EvalSymlinks(passRoot); err == nil {
		passRoot = resolved
	}
	rel, err := filepath.Rel(cfgDir, passRoot)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	return filepath.ToSlash(rel)
}

func rebaseDiagPath(prefix, rel string) string {
	rel = strings.TrimPrefix(filepath.ToSlash(rel), "./")
	if rel == "" || prefix == "" {
		return rel
	}
	return prefix + "/" + rel
}

func allowRuleMatches(entryRule string, rule Rule) bool {
	if strings.EqualFold(entryRule, rule.ID) || strings.EqualFold(entryRule, rule.Slug) {
		return true
	}
	if resolved, ok := LookupRule(entryRule); ok {
		return resolved.ID == rule.ID
	}
	return false
}

// PeerSite identifies one peer location parsed from d.Evidence["matches"].
type PeerSite struct {
	File string
	Line int
}

// DiagnosticPeerSites parses peer `<file>:<start>-<end>` locations recorded in
// d.Evidence["matches"] (used by GOFASTR2202 built-in and external analyzers).
func DiagnosticPeerSites(d Diagnostic) []PeerSite {
	raw := strings.TrimSpace(d.Evidence["matches"])
	if raw == "" {
		return nil
	}
	var out []PeerSite
	for part := range strings.SplitSeq(raw, ",") {
		part = strings.TrimSpace(part)
		idx := strings.LastIndexByte(part, ':')
		if idx <= 0 {
			continue
		}
		file := filepath.ToSlash(strings.TrimSpace(part[:idx]))
		rangeStr := strings.TrimSpace(part[idx+1:])
		startStr, _, _ := strings.Cut(rangeStr, "-")
		ln, _ := strconv.Atoi(startStr)
		if file != "" {
			out = append(out, PeerSite{File: file, Line: ln})
		}
	}
	return out
}

func allowFilesMatch(patterns []string, d Diagnostic, prefix string) bool {
	file := rebaseDiagPath(prefix, d.File)
	if file == "" || !matchAnyGlob(patterns, file) {
		return false
	}
	for _, peer := range DiagnosticPeerSites(d) {
		if !matchAnyGlob(patterns, rebaseDiagPath(prefix, peer.File)) {
			return false
		}
	}
	return true
}

func allowFunctionsMatch(patterns []string, p *Pass, d Diagnostic) bool {
	self := DiagnosticFuncName(p, d)
	if self == "" || !anyFuncMatches(patterns, self) {
		return false
	}
	for _, peer := range DiagnosticPeerSites(d) {
		if peer.Line <= 0 {
			return false
		}
		fn := EnclosingFuncName(p, peer.File, peer.Line)
		if fn == "" || !anyFuncMatches(patterns, fn) {
			return false
		}
	}
	return true
}

func anyFuncMatches(patterns []string, fn string) bool {
	for _, pat := range patterns {
		if MatchFuncName(pat, fn) {
			return true
		}
	}
	return false
}

// DiagnosticGroupFiles returns the sorted unique files participating in d
// (d.File plus any peer files recorded in d.Evidence["matches"]).
func DiagnosticGroupFiles(d Diagnostic) []string {
	seen := map[string]bool{}
	var out []string
	add := func(f string) {
		f = filepath.ToSlash(f)
		if f != "" && !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	add(d.File)
	for _, peer := range DiagnosticPeerSites(d) {
		add(peer.File)
	}
	slices.Sort(out)
	return out
}

// DiagnosticGroupFunctions returns the sorted unique Go function names
// participating in d (d's own enclosing function plus peer sites' functions).
func DiagnosticGroupFunctions(p *Pass, d Diagnostic) []string {
	seen := map[string]bool{}
	var out []string
	add := func(name string) {
		if name != "" && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	add(DiagnosticFuncName(p, d))
	for _, peer := range DiagnosticPeerSites(d) {
		if peer.Line > 0 {
			add(EnclosingFuncName(p, peer.File, peer.Line))
		}
	}
	slices.Sort(out)
	return out
}

// DiagnosticFuncName returns the Go function or method name associated with d,
// preferring d.Evidence["function"] and falling back to the enclosing AST
// *ast.FuncDecl for (d.File, d.Line).
func DiagnosticFuncName(p *Pass, d Diagnostic) string {
	if fn := strings.TrimSpace(d.Evidence["function"]); fn != "" {
		return fn
	}
	return EnclosingFuncName(p, d.File, d.Line)
}

// EnclosingFuncName returns the display name of the top-level Go function or
// method containing line in rel, or "" when unavailable.
func EnclosingFuncName(p *Pass, rel string, line int) string {
	if p == nil || rel == "" || line <= 0 {
		return ""
	}
	file, ok := p.AST(rel)
	if !ok {
		return ""
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		start := p.Position(fn.Pos()).Line
		end := p.Position(fn.End()).Line
		if line >= start && line <= end {
			return FuncDisplayName(fn)
		}
	}
	return ""
}

// FuncDisplayName formats fn as "Name" for free functions or "(*Type).Name" /
// "(Type).Name" for methods.
func FuncDisplayName(fn *ast.FuncDecl) string {
	if fn == nil || fn.Name == nil {
		return ""
	}
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	recv := receiverTypeName(fn.Recv.List[0].Type)
	if recv == "" {
		return fn.Name.Name
	}
	return "(" + recv + ")." + fn.Name.Name
}

func receiverTypeName(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.ParenExpr:
		return receiverTypeName(t.X)
	case *ast.StarExpr:
		inner := receiverTypeName(t.X)
		if inner == "" {
			return ""
		}
		return "*" + inner
	case *ast.Ident:
		return t.Name
	case *ast.IndexExpr:
		return receiverTypeName(t.X)
	case *ast.IndexListExpr:
		return receiverTypeName(t.X)
	default:
		return ""
	}
}

// MatchFuncName compares a configured function selector against a diagnostic's
// resolved Go function display name (e.g. "(*Parser).parseExpr" or "parseExpr").
// Pointer-receiver syntax (`(*Type).Method` or `*Type.Method`) is normalized
// before wildcard checks so `*` in a pointer receiver never acts as a glob.
func MatchFuncName(pattern, actual string) bool {
	if pattern == "" || actual == "" {
		return false
	}
	if pattern == actual {
		return true
	}
	normPat := normalizeFuncSig(pattern)
	normAct := normalizeFuncSig(actual)
	if normPat == normAct {
		return true
	}
	if strings.ContainsAny(normPat, "*?") && matchGlob(normPat, normAct) {
		return true
	}
	// Bare method name ("parseExpr") matches "(*Parser).parseExpr" / "Parser.parseExpr".
	if !strings.Contains(normPat, ".") {
		if _, method, ok := strings.Cut(normAct, "."); ok {
			if method == normPat || (strings.ContainsAny(normPat, "*?") && matchGlob(normPat, method)) {
				return true
			}
		}
	}
	return false
}

// normalizeFuncSig strips Go receiver parentheses, a leading pointer `*` in
// receiver position, and generic type parameter lists (`[...]`) without
// disturbing glob wildcards elsewhere in the pattern.
func normalizeFuncSig(s string) string {
	s = stripTypeArgs(strings.TrimSpace(s))
	if recv, method, ok := strings.Cut(s, ")."); ok && strings.HasPrefix(recv, "(") {
		recv = strings.TrimPrefix(recv[1:], "*")
		return recv + "." + method
	}
	if recv, method, ok := strings.Cut(s, "."); ok {
		if strings.HasPrefix(recv, "*") && len(recv) > 1 && !strings.ContainsAny(recv[1:], "*?") {
			recv = recv[1:]
		}
		return recv + "." + method
	}
	return s
}

func stripTypeArgs(s string) string {
	if !strings.Contains(s, "[") {
		return s
	}
	var b strings.Builder
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '[':
			depth++
		case ']':
			if depth > 0 {
				depth--
			}
		default:
			if depth == 0 {
				b.WriteByte(s[i])
			}
		}
	}
	return b.String()
}
