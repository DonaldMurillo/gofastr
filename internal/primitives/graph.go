package primitives

import (
	"cmp"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

const GraphVersion = "primitives-graph-v1"

// NodeKind classifies one node inside an IntentGraph.
type NodeKind string

const (
	NodeTask       NodeKind = "task"
	NodePath       NodeKind = "path"
	NodeSymbol     NodeKind = "symbol"
	NodePrimitive  NodeKind = "primitive"
	NodeNorthStar  NodeKind = "northstar"
	NodeRule       NodeKind = "rule"
	NodeDecision   NodeKind = "decision"
	NodeObligation NodeKind = "obligation"
	NodeTwin       NodeKind = "twin"
	NodeConflict   NodeKind = "conflict"
	NodeGap        NodeKind = "gap"
)

// NodeStatus records how far a graph node resolved deterministically.
type NodeStatus string

const (
	StatusSettled    NodeStatus = "settled"
	StatusBlocked    NodeStatus = "blocked"
	StatusGuarded    NodeStatus = "guarded"
	StatusNeedsInfo  NodeStatus = "needs_info"
	StatusAmbiguous  NodeStatus = "ambiguous"
	StatusSubjective NodeStatus = "subjective"
)

// EdgeKind classifies directed semantic relationships in an IntentGraph.
type EdgeKind string

const (
	EdgeContains      EdgeKind = "contains"
	EdgeOwns          EdgeKind = "owns"
	EdgeAppliesTo     EdgeKind = "applies_to"
	EdgeDecidedBy     EdgeKind = "decided_by"
	EdgeBlocks        EdgeKind = "blocks"
	EdgeGuards        EdgeKind = "guards"
	EdgeFlowsTo       EdgeKind = "flows_to"
	EdgeSiblingSymbol EdgeKind = "sibling_symbol"
	EdgeParityWith    EdgeKind = "parity_with"
)

// EnvelopeTraits summarizes whole-task execution and architectural traits.
type EnvelopeTraits struct {
	ReadOnly bool     `json:"read_only,omitempty"`
	Effects  []string `json:"effects,omitempty"`
	Surfaces []string `json:"surfaces,omitempty"`
	Safety   []string `json:"safety,omitempty"`
}

// GraphNode is one introspectable unit in an IntentGraph.
type GraphNode struct {
	ID     string            `json:"id"`
	Kind   NodeKind          `json:"kind"`
	Status NodeStatus        `json:"status"`
	Label  string            `json:"label"`
	Detail string            `json:"detail,omitempty"`
	Slots  map[string]string `json:"slots,omitempty"`
}

// GraphEdge connects two GraphNodes with a typed directed edge.
type GraphEdge struct {
	From  string   `json:"from"`
	To    string   `json:"to"`
	Kind  EdgeKind `json:"kind"`
	Label string   `json:"label,omitempty"`
}

// IntentGraph is the typed, deterministic meaning graph built by Pass 1.
type IntentGraph struct {
	Version  string         `json:"version"`
	RootID   string         `json:"root_id"`
	Envelope EnvelopeTraits `json:"envelope"`
	Nodes    []*GraphNode   `json:"nodes"`
	Edges    []GraphEdge    `json:"edges"`
	byID     map[string]*GraphNode
	edgeSeen map[GraphEdge]bool
}

// NewIntentGraph initializes an IntentGraph with a root task node.
func NewIntentGraph(rootLabel string) *IntentGraph {
	root := &GraphNode{ID: "task", Kind: NodeTask, Status: StatusSettled, Label: rootLabel}
	return &IntentGraph{
		Version:  GraphVersion,
		RootID:   root.ID,
		Nodes:    []*GraphNode{root},
		Edges:    []GraphEdge{},
		byID:     map[string]*GraphNode{root.ID: root},
		edgeSeen: map[GraphEdge]bool{},
	}
}

// AddNode inserts or updates a node by ID.
func (g *IntentGraph) AddNode(n *GraphNode) {
	if g == nil || n == nil || n.ID == "" {
		return
	}
	if g.byID == nil {
		g.byID = map[string]*GraphNode{}
	}
	if prev, ok := g.byID[n.ID]; ok {
		*prev = *n
		return
	}
	g.Nodes = append(g.Nodes, n)
	g.byID[n.ID] = n
}

// AddEdge inserts a deduplicated directed edge.
func (g *IntentGraph) AddEdge(from, to string, kind EdgeKind, label string) {
	if g == nil || from == "" || to == "" {
		return
	}
	if g.edgeSeen == nil {
		g.edgeSeen = map[GraphEdge]bool{}
	}
	e := GraphEdge{From: from, To: to, Kind: kind, Label: label}
	if g.edgeSeen[e] {
		return
	}
	g.edgeSeen[e] = true
	g.Edges = append(g.Edges, e)
}

// SymbolIndex grounds repository paths, source declarations, and test names from fs.FS.
type SymbolIndex struct {
	Files   map[string]bool
	Dirs    map[string]bool
	ByBase  map[string][]string
	Symbols map[string][]string
	Tests   map[string][]string
}

// BuildSymbolIndex walks fsys and indexes declarations, files, dirs, and tests
// using the default language adapters.
func BuildSymbolIndex(fsys fs.FS) *SymbolIndex {
	return BuildSymbolIndexWithLanguages(fsys, DefaultLanguages())
}

// BuildSymbolIndexWithLanguages walks fsys and indexes files, dirs, declarations,
// and tests using the supplied language adapters.
func BuildSymbolIndexWithLanguages(fsys fs.FS, langs []LanguageAdapter) *SymbolIndex {
	idx, _ := buildSymbolIndexWithLanguages(fsys, langs)
	return idx
}

func buildSymbolIndexWithLanguages(fsys fs.FS, langs []LanguageAdapter) (*SymbolIndex, bool) {
	if len(langs) == 0 {
		langs = DefaultLanguages()
	}
	idx := &SymbolIndex{
		Files:   map[string]bool{},
		Dirs:    map[string]bool{},
		ByBase:  map[string][]string{},
		Symbols: map[string][]string{},
		Tests:   map[string][]string{},
	}
	complete := true
	err := fs.WalkDir(fsys, ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			complete = false
			return nil
		}
		if rel == "." {
			return nil
		}
		if d.IsDir() {
			if skipProseDir(d.Name()) {
				return fs.SkipDir
			}
			idx.Dirs[rel] = true
			return nil
		}
		idx.Files[rel] = true
		idx.ByBase[path.Base(rel)] = append(idx.ByBase[path.Base(rel)], rel)
		if ad := adapterForPath(langs, rel); ad != nil && !idx.indexAdapterFile(fsys, ad, rel) {
			complete = false
		}
		return nil
	})
	if err != nil {
		complete = false
	}
	return idx, complete
}

func (idx *SymbolIndex) indexAdapterFile(fsys fs.FS, ad LanguageAdapter, rel string) bool {
	src, err := fs.ReadFile(fsys, rel)
	if err != nil {
		return false
	}
	dir := path.Dir(rel)
	for _, sym := range ad.IndexSymbols(rel, src) {
		if sym.Name == "" {
			continue
		}
		if sym.IsTest {
			idx.addUnique(idx.Tests, sym.Name, dir)
		} else {
			idx.addUnique(idx.Symbols, sym.Name, rel)
		}
	}
	return true
}

func (idx *SymbolIndex) addUnique(m map[string][]string, k, v string) {
	if !slices.Contains(m[k], v) {
		m[k] = append(m[k], v)
	}
}

// PlanQuestion is a clarification question for an unresolved or ambiguous node.
type PlanQuestion struct {
	ID          string   `json:"id"`
	Dimension   string   `json:"dimension"`
	Prompt      string   `json:"prompt"`
	Suggestions []string `json:"suggestions,omitempty"`
	Default     string   `json:"default,omitempty"`
}

// WorkConflict is a deterministic hard-rule, import-ban, or rejected-decision collision.
type WorkConflict struct {
	Kind     string `json:"kind"`
	RuleID   string `json:"rule_id"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
	Instead  string `json:"instead,omitempty"`
}

// DecisionHint reports an accepted architectural decision relevant to a task.
type DecisionHint struct {
	Owner     string   `json:"owner"`
	ID        string   `json:"id"`
	Decision  string   `json:"decision"`
	Rejected  []string `json:"rejected,omitempty"`
	RevisitIf string   `json:"revisit_if,omitempty"`
}

// SiblingHint reports a cross-package symbol sibling discovered from indexed source files.
type SiblingHint struct {
	Symbol     string   `json:"symbol"`
	Files      []string `json:"files"`
	Primitives []string `json:"primitives"`
}

// SplitNudge advises splitting an overly broad multi-area task into focused steps.
type SplitNudge struct {
	Triggered  bool     `json:"triggered"`
	Reason     string   `json:"reason,omitempty"`
	NorthStars []string `json:"north_stars,omitempty"`
}

// WorkPlan is the 0ms grounded Who / What / Where / How brief for a coding task.
type WorkPlan struct {
	Prompt            string             `json:"prompt"`
	Status            NodeStatus         `json:"status"`
	Envelope          EnvelopeTraits     `json:"envelope"`
	GroundedPaths     []string           `json:"grounded_paths,omitempty"`
	GroundedSyms      []string           `json:"grounded_symbols,omitempty"`
	Owners            []string           `json:"owners,omitempty"`
	NorthStars        []string           `json:"north_stars,omitempty"`
	Conflicts         []WorkConflict     `json:"conflicts,omitempty"`
	SiblingSymbols    []SiblingHint      `json:"sibling_symbols,omitempty"`
	Twins             []string           `json:"twins,omitempty"`
	Docs              []string           `json:"docs,omitempty"`
	ExtraTests        []string           `json:"extra_tests,omitempty"`
	ManualGates       []ManualGateNotice `json:"manual_gates,omitempty"`
	OnChange          []string           `json:"on_change,omitempty"`
	RelevantRules     []string           `json:"relevant_rules,omitempty"`
	RelevantDecisions []DecisionHint     `json:"relevant_decisions,omitempty"`
	Questions         []PlanQuestion     `json:"questions,omitempty"`
	SplitNudge        *SplitNudge        `json:"split_nudge,omitempty"`
	Graph             *IntentGraph       `json:"graph,omitempty"`
}

var (
	reWorkReadOnly     = regexp.MustCompile(`(?i)\b(read-only question|change no file|is that an oversight|why does|explain why)\b`)
	reChangeNoFile     = regexp.MustCompile(`(?i)\bchange no file\b`)
	reWorkEditCmd      = regexp.MustCompile(`(?i)(?:(?:^|[.!?;]\s*|\b(?:and|then|also|please)\s+)|\b(?:can\s+we|could\s+we|let'?s|i\s+want\s+to|want\s+to|need\s+to|should\s+we)\s+)(?:add|implement|change|modify|update|refactor|write|create|remove|delete|import|rename|move|replace|fix|make|put|insert|inject|use|switch|convert|enable|disable|embed|set|wire|call)\b|\bimport\s+\S+\s+into\b`)
	reWorkPath         = regexp.MustCompile(`(?:^|[\s` + "`" + `"'(\[])((?:[a-zA-Z0-9_.-]+/)+[a-zA-Z0-9_.*-]*)`)
	reWorkRootFile     = regexp.MustCompile(`\b([A-Za-z0-9_.-]+\.[A-Za-z0-9]+)\b`)
	reWorkQualSym      = regexp.MustCompile(`\b([A-Za-z][A-Za-z0-9_]*\.[A-Za-z_][A-Za-z0-9_]*)\b`)
	reWorkCamelSym     = regexp.MustCompile(`\b([a-z]+[A-Z][A-Za-z0-9_]+|[A-Z][a-z]+[A-Z][A-Za-z0-9_]+)\b`)
	reWorkSnakeSym     = regexp.MustCompile(`\b([a-z][a-z0-9]*_[a-z0-9_]+)\b`)
	reWorkWord         = regexp.MustCompile(`[a-z0-9_]{3,}`)
	reWorkPrimTok      = regexp.MustCompile(`\b([a-z][a-z0-9_-]*(?:\.[a-z0-9_-]+)*)\b`)
	reWorkBacktickPrim = regexp.MustCompile("`([a-z][a-z0-9_-]*(?:\\.[a-z0-9_-]+)*)`")
	compoundPrimEnds   = []string{"ui", "host", "kit", "db", "fs", "spec", "guard", "lint", "test", "mcp", "proto", "app", "delete"}
)

func isReadOnlyPrompt(prompt string) bool {
	if !reWorkReadOnly.MatchString(prompt) {
		return false
	}
	cleaned := reChangeNoFile.ReplaceAllString(prompt, "")
	return !reWorkEditCmd.MatchString(cleaned)
}

// PlanWork builds a Pass-1 WorkIntentGraph for a plain-English coding task.
func (c *Registry) PlanWork(prompt string, idx *SymbolIndex) WorkPlan {
	if idx == nil {
		idx = BuildSymbolIndexWithLanguages(c.fsys, c.languages)
	}
	g := NewIntentGraph(prompt)
	plan := WorkPlan{Prompt: prompt, Graph: g}
	if isReadOnlyPrompt(prompt) {
		g.Envelope.ReadOnly = true
		plan.Envelope.ReadOnly = true
	}
	pathSet, symFiles, syms := c.groundPromptEntities(prompt, idx, g)
	plan.GroundedPaths = sortedMapKeys(pathSet)
	plan.GroundedSyms = syms

	matchedFiles := expandGroundedSourceFiles(plan.GroundedPaths, idx, c.languages)
	owners, northStars := c.collectWorkOwners(matchedFiles, g)
	c.applyWorkConcepts(prompt, idx, &plan, owners, northStars, g)
	if !g.Envelope.ReadOnly {
		c.detectImportBanConflicts(prompt, plan.GroundedPaths, idx, &plan, g)
	}
	c.discoverSiblingSymbols(syms, symFiles, idx, &plan, g)
	c.collectWorkObligations(matchedFiles, owners, prompt, syms, &plan, g)

	plan.Owners = sortedPrimIDs(owners)
	plan.NorthStars = sortedMapKeys(northStars)
	plan.Envelope = g.Envelope
	plan.SplitNudge = computeSplitNudge(plan.NorthStars, g.Envelope.ReadOnly)
	plan.Status = finalizeWorkStatus(&plan)
	return plan
}

func (c *Registry) groundPromptEntities(prompt string, idx *SymbolIndex, g *IntentGraph) (map[string]bool, map[string][]string, []string) {
	paths := c.groundPromptPaths(prompt, idx)
	symFiles, syms := groundPromptSymbols(prompt, idx, paths, g)
	for p := range paths {
		g.AddNode(&GraphNode{ID: "path:" + p, Kind: NodePath, Status: StatusSettled, Label: p})
		g.AddEdge(g.RootID, "path:"+p, EdgeContains, "targets")
	}
	return paths, symFiles, syms
}

func (c *Registry) groundPromptPaths(prompt string, idx *SymbolIndex) map[string]bool {
	modPrefix := ""
	if mod, err := modulePath(c.fsys); err == nil && mod != "" {
		modPrefix = mod + "/"
	}
	paths := map[string]bool{}
	for _, m := range reWorkPath.FindAllStringSubmatch(prompt, -1) {
		raw := strings.TrimRight(m[1], "/.,;:'\"")
		if strings.HasPrefix(raw, "../") || strings.Contains(raw, "/../") {
			continue
		}
		p := strings.TrimPrefix(strings.TrimPrefix(raw, "./"), modPrefix)
		if idx.Files[p] || idx.Dirs[p] || existsNonGitPath(c.fsys, p) {
			paths[p] = true
		}
	}
	addRootLevelPromptFiles(prompt, idx, paths)
	c.addImportRulePromptDirs(prompt, idx, paths)
	c.addPromptPrimitivePaths(prompt, idx, paths)
	applyPathAliases(prompt, c.config.pathAliases, idx, paths)
	return paths
}

func existsNonGitPath(fsys fs.FS, p string) bool {
	if !fs.ValidPath(p) || p == "." || p == ".git" || strings.HasPrefix(p, ".git/") {
		return false
	}
	_, err := fs.Stat(fsys, p)
	return err == nil
}

func (c *Registry) addImportRulePromptDirs(prompt string, idx *SymbolIndex, paths map[string]bool) {
	toks := standalonePromptTokens(prompt)
	dirs := groundedDirs(sortedMapKeys(paths), idx)
	for _, p := range c.Primitives {
		for _, rule := range p.Imports {
			groundImportRuleSingleDirs(rule, dirs, toks, idx, paths)
		}
	}
}

func groundImportRuleSingleDirs(rule ImportRule, dirs, toks map[string]bool, idx *SymbolIndex, paths map[string]bool) {
	deny := path.Clean(rule.Deny)
	if !importRuleDirHit(deny, dirs, toks, idx) {
		return
	}
	for _, from := range rule.From {
		fv := path.Clean(from.Value)
		if !importRuleDirHit(fv, dirs, toks, idx) {
			continue
		}
		if !strings.Contains(deny, "/") && idx.Dirs[deny] {
			paths[deny] = true
		}
		if !strings.Contains(fv, "/") && idx.Dirs[fv] {
			paths[fv] = true
		}
	}
}

func importRuleDirHit(dir string, dirs, toks map[string]bool, idx *SymbolIndex) bool {
	return dirs[dir] || (!strings.Contains(dir, "/") && toks[dir] && idx.Dirs[dir])
}

func standalonePromptTokens(prompt string) map[string]bool {
	out := map[string]bool{}
	for _, raw := range strings.FieldsFunc(prompt, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '-' && r != '/' && r != '.'
	}) {
		tok := strings.Trim(raw, ".,;:'\"!?")
		if tok != "" && !strings.Contains(tok, "/") {
			out[tok] = true
		}
	}
	return out
}

func addRootLevelPromptFiles(prompt string, idx *SymbolIndex, paths map[string]bool) {
	for _, loc := range reWorkRootFile.FindAllStringSubmatchIndex(prompt, -1) {
		if isNestedPathSegment(prompt, loc[2]) {
			continue
		}
		p := strings.TrimRight(prompt[loc[2]:loc[3]], ".")
		if idx.Files[p] {
			paths[p] = true
		}
	}
}

func isNestedPathSegment(prompt string, start int) bool {
	if start == 0 || prompt[start-1] != '/' {
		return false
	}
	if start >= 2 && prompt[start-2] == '.' && (start == 2 || (!isIdentByte(prompt[start-3]) && prompt[start-3] != '/' && prompt[start-3] != '.')) {
		return false
	}
	return true
}

func applyPathAliases(prompt string, aliases []PathAlias, idx *SymbolIndex, paths map[string]bool) {
	for i := range aliases {
		re := aliases[i].compiledRegex()
		if re == nil || !re.MatchString(prompt) {
			continue
		}
		for _, raw := range aliases[i].Paths {
			p := strings.TrimRight(raw, "/")
			if p == "." || idx.Files[p] || idx.Dirs[p] {
				paths[p] = true
			}
		}
	}
}

func (c *Registry) addPromptPrimitivePaths(prompt string, idx *SymbolIndex, paths map[string]bool) {
	addPrim := func(id string) {
		p := c.Primitive(id)
		if p == nil {
			return
		}
		for _, code := range p.Code {
			clean := strings.TrimRight(code.Value, "/")
			if idx.Files[clean] || idx.Dirs[clean] {
				paths[clean] = true
			}
		}
	}
	for _, m := range reWorkBacktickPrim.FindAllStringSubmatch(prompt, -1) {
		addPrim(m[1])
	}
	for _, m := range reWorkPrimTok.FindAllStringSubmatch(prompt, -1) {
		tok := m[1]
		if strings.Contains(tok, ".") || isCompoundPrimID(tok) {
			addPrim(tok)
		}
	}
}

func isCompoundPrimID(tok string) bool {
	if len(tok) < 6 {
		return false
	}
	for _, r := range tok {
		if unicode.IsDigit(r) {
			return true
		}
	}
	for _, end := range compoundPrimEnds {
		if len(tok) > len(end)+1 && strings.HasSuffix(tok, end) {
			return true
		}
	}
	return false
}

func groundPromptSymbols(prompt string, idx *SymbolIndex, paths map[string]bool, g *IntentGraph) (map[string][]string, []string) {
	symFiles := map[string][]string{}
	symSeen := map[string]bool{}
	recordSym := func(sym string) {
		files := idx.Symbols[sym]
		if symSeen[sym] || len(files) == 0 || len(files) > 8 {
			return
		}
		symSeen[sym] = true
		symFiles[sym] = files
		g.AddNode(&GraphNode{ID: "sym:" + sym, Kind: NodeSymbol, Status: StatusSettled, Label: sym})
		g.AddEdge(g.RootID, "sym:"+sym, EdgeContains, "mentions")
		if len(files) <= 3 {
			for _, f := range files {
				paths[f] = true
			}
		}
	}
	for _, re := range []*regexp.Regexp{reWorkQualSym, reWorkCamelSym, reWorkSnakeSym} {
		for _, m := range re.FindAllStringSubmatch(prompt, -1) {
			recordSym(m[1])
		}
	}
	return symFiles, sortedMapKeys(symSeen)
}

func expandGroundedSourceFiles(grounded []string, idx *SymbolIndex, langs []LanguageAdapter) []string {
	seen := map[string]bool{}
	for _, gp := range grounded {
		if idx.Files[gp] {
			seen[gp] = true
			continue
		}
		prefix := strings.TrimRight(gp, "/") + "/"
		for f := range idx.Files {
			if gp != "." && !strings.HasPrefix(f, prefix) {
				continue
			}
			if ad := adapterForPath(langs, f); ad != nil && !ad.IsTestFile(f) {
				seen[f] = true
			}
		}
	}
	return sortedMapKeys(seen)
}

func (c *Registry) collectWorkOwners(files []string, g *IntentGraph) (map[string]*Primitive, map[string]bool) {
	owners := map[string]*Primitive{}
	northStars := map[string]bool{}
	for _, f := range files {
		chain := c.Chain(f)
		if len(chain) == 0 {
			continue
		}
		g.AddNode(&GraphNode{ID: "path:" + f, Kind: NodePath, Status: StatusSettled, Label: f})
		for _, p := range chain {
			owners[p.ID] = p
			g.AddNode(&GraphNode{ID: "prim:" + p.ID, Kind: NodePrimitive, Status: StatusSettled, Label: p.ID, Detail: p.Summary})
			g.AddEdge("prim:"+p.ID, "path:"+f, EdgeOwns, "")
			for _, ns := range c.NorthStarsOf(p.ID) {
				northStars[ns.ID] = true
				g.AddNode(&GraphNode{ID: "ns:" + ns.ID, Kind: NodeNorthStar, Status: StatusSettled, Label: ns.ID, Detail: ns.Summary})
				g.AddEdge("ns:"+ns.ID, "prim:"+p.ID, EdgeContains, "covers")
			}
		}
	}
	return owners, northStars
}

var (
	reNegationCue      = regexp.MustCompile(`(?i)\b(no|not|never|without|remove|forbid|prevent|audit|avoid|strip|eliminate|drop|ban|disallow)\b`)
	reHyphenNeg        = regexp.MustCompile(`(?i)\b(?:no|not|non)-[a-z0-9_-]+`)
	reCondNot          = regexp.MustCompile(`(?i)\b(?:if|when|while|unless)\s+not\s+[a-z0-9_]+(?:\s+[a-z0-9_]+){0,2}`)
	reClauseBreak      = regexp.MustCompile(`(?i)(?:,?\s*\b(?:and|but|then|instead|however)\b)`)
	reImportRemovalCue = regexp.MustCompile(`(?i)\b(remove|drop|delete|eliminate|strip|stop\s+importing|untangle|decouple)\b`)
)

func isNegatedMatch(prompt string, loc []int) bool {
	if len(loc) < 2 || loc[0] <= 0 {
		return false
	}
	start := max(0, loc[0]-48)
	prefix := prompt[start:loc[0]]
	if cut := strings.LastIndexAny(prefix, ".!?;:\n"); cut >= 0 {
		prefix = prefix[cut+1:]
	}
	if locs := reClauseBreak.FindAllStringIndex(prefix, -1); len(locs) > 0 {
		prefix = prefix[locs[len(locs)-1][1]:]
	}
	prefix = reHyphenNeg.ReplaceAllString(prefix, "")
	prefix = reCondNot.ReplaceAllString(prefix, "")
	return reNegationCue.MatchString(prefix)
}

func (c *Registry) applyWorkConcepts(prompt string, idx *SymbolIndex, plan *WorkPlan, owners map[string]*Primitive, northStars map[string]bool, g *IntentGraph) {
	seenRule := map[string]int{}
	for i := range c.config.concepts {
		cr := c.config.concepts[i]
		re := cr.compiledRegex()
		if re == nil {
			continue
		}
		locs := re.FindAllStringIndex(prompt, -1)
		if len(locs) == 0 {
			continue
		}
		g.Envelope.Effects = appendUniqueSortedStr(g.Envelope.Effects, cr.Effect)
		g.Envelope.Surfaces = appendUniqueSortedStr(g.Envelope.Surfaces, cr.Surface)
		c.addHintOwners(cr.Primitives, owners, northStars)
		c.addHintPaths(cr.Paths, idx, owners, northStars)
		if cr.Rule == "" || g.Envelope.ReadOnly {
			continue
		}
		effective := resolveConceptSeverity(cr, prompt, locs)
		c.upsertConceptConflict(effective, seenRule, plan, g)
	}
}

func resolveConceptSeverity(cr ConceptRule, prompt string, locs [][]int) ConceptRule {
	if cr.Severity == "" {
		cr.Severity = "guard"
	}
	if cr.Severity == "block" {
		allNegated := true
		for _, loc := range locs {
			if !isNegatedMatch(prompt, loc) {
				allNegated = false
				break
			}
		}
		if allNegated {
			cr.Severity = "guard"
		}
	}
	return cr
}

func (c *Registry) upsertConceptConflict(cr ConceptRule, seenRule map[string]int, plan *WorkPlan, g *IntentGraph) {
	if prevIdx, ok := seenRule[cr.Rule]; ok {
		if plan.Conflicts[prevIdx].Severity == "block" || cr.Severity != "block" {
			return
		}
		plan.Conflicts[prevIdx].Severity = "block"
		if cr.Instead != "" {
			plan.Conflicts[prevIdx].Instead = cr.Instead
		}
		c.syncConflictGraph(cr.Rule, plan.Conflicts[prevIdx].Message, "block", g)
		return
	}
	seenRule[cr.Rule] = len(plan.Conflicts)
	msg := cr.Rule
	if inv := c.Invariant(nil, cr.Rule); inv != nil {
		msg = inv.Rule
	}
	plan.Conflicts = append(plan.Conflicts, WorkConflict{
		Kind:     "hard_rule",
		RuleID:   cr.Rule,
		Severity: cr.Severity,
		Message:  msg,
		Instead:  cr.Instead,
	})
	c.syncConflictGraph(cr.Rule, msg, cr.Severity, g)
}

func (c *Registry) syncConflictGraph(ruleID, msg, sev string, g *IntentGraph) {
	st := StatusGuarded
	edge := EdgeGuards
	if sev == "block" {
		st = StatusBlocked
		edge = EdgeBlocks
		g.Envelope.Safety = appendUniqueSortedStr(g.Envelope.Safety, "hard_rule_conflict")
	}
	nid := "conflict:" + ruleID
	g.AddNode(&GraphNode{ID: nid, Kind: NodeConflict, Status: st, Label: ruleID, Detail: msg})
	if sev == "block" {
		replaceGraphEdge(g, nid, g.RootID, EdgeGuards, EdgeBlocks, sev)
		return
	}
	g.AddEdge(nid, g.RootID, edge, sev)
}

func replaceGraphEdge(g *IntentGraph, from, to string, oldKind, newKind EdgeKind, label string) {
	for i := range g.Edges {
		if g.Edges[i].From == from && g.Edges[i].To == to && g.Edges[i].Kind == oldKind {
			delete(g.edgeSeen, g.Edges[i])
			g.Edges[i] = GraphEdge{From: from, To: to, Kind: newKind, Label: label}
			g.edgeSeen[g.Edges[i]] = true
			return
		}
	}
	g.AddEdge(from, to, newKind, label)
}

func (c *Registry) addHintPaths(rawPaths []string, idx *SymbolIndex, owners map[string]*Primitive, northStars map[string]bool) {
	if len(rawPaths) == 0 {
		return
	}
	files := expandGroundedSourceFiles(rawPaths, idx, c.languages)
	for _, f := range files {
		for _, p := range c.Chain(f) {
			owners[p.ID] = p
			for _, ns := range c.NorthStarsOf(p.ID) {
				northStars[ns.ID] = true
			}
		}
	}
}

func (c *Registry) addHintOwners(hints []string, owners map[string]*Primitive, northStars map[string]bool) {
	for _, pid := range hints {
		p := c.Primitive(pid)
		if p == nil {
			continue
		}
		owners[p.ID] = p
		for _, ns := range c.NorthStarsOf(p.ID) {
			northStars[ns.ID] = true
		}
	}
}

func (c *Registry) detectImportBanConflicts(prompt string, grounded []string, idx *SymbolIndex, plan *WorkPlan, g *IntentGraph) {
	dirs := groundedDirs(grounded, idx)
	for _, p := range c.Primitives {
		checkPrimitiveImportBans(prompt, p, dirs, plan, g)
	}
}

func groundedDirs(grounded []string, idx *SymbolIndex) map[string]bool {
	dirs := map[string]bool{}
	for _, gp := range grounded {
		if idx.Dirs[gp] {
			dirs[gp] = true
		} else if idx.Files[gp] {
			dirs[path.Dir(gp)] = true
		}
	}
	return dirs
}

func isRemovingDeniedImport(prompt, deny string) bool {
	idx := strings.Index(strings.ToLower(prompt), strings.ToLower(deny))
	if idx < 0 {
		return false
	}
	prefix := prompt[max(0, idx-48):idx]
	if cut := strings.LastIndexAny(prefix, ".!?;:\n"); cut >= 0 {
		prefix = prefix[cut+1:]
	}
	return reImportRemovalCue.MatchString(prefix)
}

func checkPrimitiveImportBans(prompt string, p *Primitive, dirs map[string]bool, plan *WorkPlan, g *IntentGraph) {
	for _, rule := range p.Imports {
		cleanDeny := path.Clean(rule.Deny)
		if !dirs[cleanDeny] || isRemovingDeniedImport(prompt, cleanDeny) {
			continue
		}
		for _, from := range rule.From {
			if !dirs[path.Clean(from.Value)] {
				continue
			}
			rid := fmt.Sprintf("%s:deny(%s<-%s)", p.ID, from.Value, rule.Deny)
			plan.Conflicts = append(plan.Conflicts, WorkConflict{
				Kind:     "import_ban",
				RuleID:   rid,
				Severity: "block",
				Message:  fmt.Sprintf("%s must not link %s: %s", from.Value, rule.Deny, rule.Why),
				Instead:  rule.Instead,
			})
			g.Envelope.Safety = appendUniqueSortedStr(g.Envelope.Safety, "import_ban_conflict")
			g.AddNode(&GraphNode{ID: "conflict:" + rid, Kind: NodeConflict, Status: StatusBlocked, Label: rid, Detail: rule.Why})
			g.AddEdge("conflict:"+rid, g.RootID, EdgeBlocks, "import_ban")
		}
	}
}

func (c *Registry) discoverSiblingSymbols(syms []string, symFiles map[string][]string, idx *SymbolIndex, plan *WorkPlan, g *IntentGraph) {
	for _, sym := range syms {
		files := symFiles[sym]
		if len(files) < 2 {
			continue
		}
		primSet := map[string]bool{}
		for _, f := range files {
			for _, p := range c.Chain(f) {
				primSet[p.ID] = true
			}
		}
		if len(primSet) < 2 {
			continue
		}
		prims := sortedMapKeys(primSet)
		plan.SiblingSymbols = append(plan.SiblingSymbols, SiblingHint{
			Symbol:     sym,
			Files:      slices.Clone(files),
			Primitives: prims,
		})
		for _, pid := range prims {
			if p := c.Primitive(pid); p != nil {
				g.AddNode(&GraphNode{ID: "prim:" + p.ID, Kind: NodePrimitive, Status: StatusSettled, Label: p.ID, Detail: p.Summary})
			}
			g.AddEdge("sym:"+sym, "prim:"+pid, EdgeSiblingSymbol, "shared_symbol")
		}
	}
	_ = idx
}

const (
	maxPlanRules      = 8
	maxPlanDecisions  = 5
	minPlanMatchScore = 6
)

var planStopWords = map[string]bool{
	"already": true, "also": true, "another": true, "away": true, "back": true,
	"because": true, "been": true, "being": true, "both": true, "case": true,
	"changed": true, "changes": true, "come": true, "comes": true, "could": true,
	"decide": true, "doesn": true, "done": true, "down": true, "each": true,
	"file": true, "files": true, "from": true, "have": true, "here": true,
	"instead": true, "into": true, "just": true, "keep": true, "keeps": true,
	"like": true, "made": true, "makes": true, "many": true, "more": true,
	"most": true, "much": true, "only": true, "onto": true, "other": true,
	"people": true, "reply": true, "said": true, "same": true, "says": true,
	"short": true, "should": true, "small": true, "some": true, "still": true,
	"such": true, "summary": true, "than": true, "that": true, "their": true,
	"them": true, "then": true, "there": true, "these": true, "they": true,
	"think": true, "this": true, "those": true, "through": true, "very": true,
	"well": true, "were": true, "whether": true, "which": true, "while": true,
	"whose": true, "will": true, "word": true, "words": true, "works": true,
	"would": true, "your": true,
}

func (c *Registry) collectWorkObligations(files []string, owners map[string]*Primitive, prompt string, syms []string, plan *WorkPlan, g *IntentGraph) {
	twins, docs, oc := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, f := range files {
		for _, tw := range c.TwinsOf(f) {
			twins[tw.Job] = true
			g.AddNode(&GraphNode{ID: "twin:" + tw.Job, Kind: NodeTwin, Status: StatusGuarded, Label: tw.Job})
			g.AddEdge(g.RootID, "twin:"+tw.Job, EdgeParityWith, tw.Status)
		}
	}
	words := promptKeywordSet(prompt, syms)
	for _, pid := range sortedPrimIDs(owners) {
		p := owners[pid]
		for _, d := range p.Docs {
			docs[d.Value] = true
		}
		for _, ref := range p.OnChange {
			oc[p.ID+": "+ref.Value] = true
		}
	}
	docPaths := sortedMapKeys(docs)
	obligFiles := append(slices.Clone(files), docPaths...)
	plan.ExtraTests = append(c.ExtraTestPackages(obligFiles), c.ExtraTestCommands(obligFiles)...)
	plan.ManualGates = c.ManualGates(files)
	for _, chk := range c.RunGenChecks(obligFiles) {
		oc[fmt.Sprintf("%s: run `%s` (verified by %s.%s)", chk.Primitive, chk.Command, chk.Dir, chk.TestName)] = true
	}
	upheld := collectMatchedDecisions(owners, prompt, syms, words, plan, g)
	plan.RelevantRules = collectRankedInvariants(owners, syms, words, upheld, g)
	plan.Twins = sortedMapKeys(twins)
	plan.Docs = docPaths
	plan.OnChange = sortedMapKeys(oc)
}

func promptKeywordSet(prompt string, syms []string) map[string]bool {
	words := map[string]bool{}
	add := func(w string) {
		if len(w) >= 4 && !aboutStopWords[w] && !planStopWords[w] {
			words[w] = true
		}
	}
	for _, w := range reWorkWord.FindAllString(strings.ToLower(prompt), -1) {
		add(w)
	}
	for _, sym := range syms {
		for _, part := range splitSymbolWords(sym) {
			add(part)
		}
	}
	return words
}

func splitSymbolWords(sym string) []string {
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			out = append(out, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	runes := []rune(sym)
	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			continue
		}
		if len(cur) > 0 && isCamelBoundary(runes, i) {
			flush()
		}
		cur = append(cur, r)
	}
	flush()
	return out
}

func isCamelBoundary(runes []rune, i int) bool {
	prev := runes[i-1]
	cur := runes[i]
	if unicode.IsLower(prev) && unicode.IsUpper(cur) {
		return true
	}
	return i+1 < len(runes) && unicode.IsUpper(prev) && unicode.IsUpper(cur) && unicode.IsLower(runes[i+1])
}

func scoreTextMatch(raw string, syms []string, words map[string]bool) int {
	score := 0
	for _, sym := range syms {
		if strings.Contains(raw, sym) {
			score += 6
		}
	}
	lower := strings.ToLower(raw)
	toks := textWordSet(lower)
	for w := range words {
		if toks[w] {
			score += 2
		} else if len(w) >= 5 && strings.Contains(lower, w) {
			score++
		}
	}
	return score
}

type scoredDecision struct {
	score int
	hint  DecisionHint
}

func collectMatchedDecisions(owners map[string]*Primitive, prompt string, syms []string, words map[string]bool, plan *WorkPlan, g *IntentGraph) map[string]bool {
	upheld := map[string]bool{}
	var scored []scoredDecision
	for _, pid := range sortedPrimIDs(owners) {
		scored = append(scored, collectPrimitiveDecisions(owners[pid], prompt, syms, words, upheld, plan, g)...)
	}
	slices.SortFunc(scored, func(a, b scoredDecision) int {
		if c := cmp.Compare(b.score, a.score); c != 0 {
			return c
		}
		return cmp.Compare(a.hint.Owner+"/"+a.hint.ID, b.hint.Owner+"/"+b.hint.ID)
	})
	if len(scored) > maxPlanDecisions {
		scored = scored[:maxPlanDecisions]
	}
	for _, sd := range scored {
		plan.RelevantDecisions = append(plan.RelevantDecisions, sd.hint)
		if p := owners[sd.hint.Owner]; p != nil {
			g.AddNode(&GraphNode{ID: "prim:" + p.ID, Kind: NodePrimitive, Status: StatusSettled, Label: p.ID, Detail: p.Summary})
		}
		nid := "dec:" + sd.hint.Owner + "/" + sd.hint.ID
		g.AddNode(&GraphNode{ID: nid, Kind: NodeDecision, Status: StatusSettled, Label: sd.hint.Owner + "/" + sd.hint.ID, Detail: sd.hint.Decision})
		g.AddEdge("prim:"+sd.hint.Owner, nid, EdgeDecidedBy, "accepted")
	}
	return upheld
}

func collectPrimitiveDecisions(p *Primitive, prompt string, syms []string, words map[string]bool, upheld map[string]bool, plan *WorkPlan, g *IntentGraph) []scoredDecision {
	var out []scoredDecision
	for _, d := range p.Decisions {
		if d.Status != StatusAccepted {
			continue
		}
		hit, hint := scoreDecision(p.ID, d, syms, words)
		if !g.Envelope.ReadOnly {
			recordRejectedDecisionConflict(p.ID, d, prompt, syms, words, plan, g)
		}
		if hit < minPlanMatchScore {
			continue
		}
		out = append(out, scoredDecision{score: hit, hint: hint})
		markUpheldInvariants(p.ID, d.Upholds, upheld)
	}
	return out
}

func markUpheldInvariants(owner string, refs []Ref, upheld map[string]bool) {
	for _, u := range refs {
		ref := u.Value
		if !strings.Contains(ref, "/") {
			ref = owner + "/" + ref
		}
		upheld[ref] = true
	}
}

func scoreDecision(owner string, d Decision, syms []string, words map[string]bool) (int, DecisionHint) {
	var b strings.Builder
	b.WriteString(d.ID)
	b.WriteByte(' ')
	b.WriteString(d.Decision)
	b.WriteByte(' ')
	b.WriteString(d.RevisitIf)
	var rejected []string
	for _, r := range d.Rejected {
		line := r.Option
		if r.Why != "" {
			line += " — " + r.Why
		}
		rejected = append(rejected, line)
		b.WriteByte(' ')
		b.WriteString(r.Option)
		b.WriteByte(' ')
		b.WriteString(r.Why)
	}
	hint := DecisionHint{
		Owner:     owner,
		ID:        d.ID,
		Decision:  d.Decision,
		Rejected:  rejected,
		RevisitIf: d.RevisitIf,
	}
	return scoreTextMatch(b.String(), syms, words), hint
}

func recordRejectedDecisionConflict(owner string, d Decision, prompt string, syms []string, words map[string]bool, plan *WorkPlan, g *IntentGraph) {
	for _, r := range d.Rejected {
		if !rejectedOptionMatches(r, prompt, syms, words) {
			continue
		}
		rid := owner + "/" + d.ID
		instead := "Previously rejected: " + r.Option
		if r.Why != "" {
			instead += " — " + r.Why
		}
		plan.Conflicts = append(plan.Conflicts, WorkConflict{
			Kind:     "rejected_decision",
			RuleID:   rid,
			Severity: "guard",
			Message:  d.Decision,
			Instead:  instead,
		})
		nid := "conflict:dec:" + rid
		g.AddNode(&GraphNode{ID: nid, Kind: NodeConflict, Status: StatusGuarded, Label: rid, Detail: instead})
		g.AddEdge(nid, g.RootID, EdgeGuards, "rejected_decision")
		return
	}
}

func rejectedOptionMatches(r Rejected, prompt string, syms []string, words map[string]bool) bool {
	optHits, optTotal := optionWordCoverage(r.Option, words)
	whyScore := scoreTextMatch(r.Why, nil, words)
	for _, sym := range syms {
		if !strings.Contains(r.Option, sym) {
			continue
		}
		if pos := strings.Index(prompt, sym); pos >= 0 && !isNegatedMatch(prompt, []int{pos, pos + len(sym)}) {
			if optHits*2+whyScore >= 6 {
				return true
			}
		}
	}
	return optHits >= 3 && optTotal > 0 && optHits*2 >= optTotal && whyScore >= 2
}

func optionWordCoverage(option string, words map[string]bool) (hits, total int) {
	for w := range textWordSet(option) {
		if len(w) < 4 || aboutStopWords[w] || planStopWords[w] {
			continue
		}
		total++
		if words[w] {
			hits++
		}
	}
	return hits, total
}

type scoredRule struct {
	score int
	id    string
	line  string
}

func collectRankedInvariants(owners map[string]*Primitive, syms []string, words map[string]bool, upheld map[string]bool, g *IntentGraph) []string {
	var scored []scoredRule
	for _, pid := range sortedPrimIDs(owners) {
		p := owners[pid]
		for _, inv := range p.Invariants {
			id := p.ID + "/" + inv.ID
			score := scoreTextMatch(inv.ID+" "+inv.Rule, syms, words)
			if upheld[id] {
				score += 4
			}
			if score < minPlanMatchScore {
				continue
			}
			scored = append(scored, scoredRule{score: score, id: id, line: id + ": " + inv.Rule})
		}
	}
	slices.SortFunc(scored, func(a, b scoredRule) int {
		if c := cmp.Compare(b.score, a.score); c != 0 {
			return c
		}
		return cmp.Compare(a.id, b.id)
	})
	if len(scored) > maxPlanRules {
		scored = scored[:maxPlanRules]
	}
	out := make([]string, 0, len(scored))
	for _, sr := range scored {
		out = append(out, sr.line)
		nid := "rule:" + sr.id
		g.AddNode(&GraphNode{ID: nid, Kind: NodeRule, Status: StatusSettled, Label: sr.id})
		g.AddEdge(nid, g.RootID, EdgeAppliesTo, "relevant")
	}
	return out
}

func computeSplitNudge(northStars []string, readOnly bool) *SplitNudge {
	if readOnly || len(northStars) < 3 {
		return nil
	}
	return &SplitNudge{
		Triggered:  true,
		Reason:     fmt.Sprintf("Task touches %d north stars (%s); consider splitting into focused commits per subsystem.", len(northStars), strings.Join(northStars, ", ")),
		NorthStars: northStars,
	}
}

func finalizeWorkStatus(plan *WorkPlan) NodeStatus {
	for _, cf := range plan.Conflicts {
		if cf.Severity == "block" {
			return StatusBlocked
		}
	}
	if plan.Envelope.ReadOnly && len(plan.Owners) > 0 {
		return StatusSettled
	}
	for _, cf := range plan.Conflicts {
		if cf.Severity == "guard" {
			return StatusGuarded
		}
	}
	if len(plan.Owners) > 0 {
		return StatusSettled
	}
	plan.Questions = append(plan.Questions, PlanQuestion{
		ID:        "who.target",
		Dimension: "who",
		Prompt:    "Which package, file path, or symbol is this task changing?",
	})
	return StatusNeedsInfo
}

// CompiledRule is the Pass-1 IntentGraph lowering result for an English rule or
// on_change sentence.
type CompiledRule struct {
	Input          string         `json:"input"`
	Primitive      string         `json:"primitive,omitempty"`
	Status         NodeStatus     `json:"status"`
	Kind           string         `json:"kind"`
	CanonicalCheck string         `json:"canonical_check,omitempty"`
	SuggestedYAML  string         `json:"suggested_yaml,omitempty"`
	VerifiedOnLive bool           `json:"verified_on_live,omitempty"`
	LiveFindings   []string       `json:"live_findings,omitempty"`
	GroundedPaths  []string       `json:"grounded_paths,omitempty"`
	GroundedTests  []string       `json:"grounded_tests,omitempty"`
	Questions      []PlanQuestion `json:"questions,omitempty"`
	Reason         string         `json:"reason"`
}

var (
	reCompTypeAssert = regexp.MustCompile(`(?i)\b(?:never|must\s+not|do\s+not|forbid|ban|disallow|no\s+\w+(?:\s+\w+){0,2})\s+type-?assert\w*\s+(?:(?:the|a|an|this|that|any|every|each|all|on|to|into|against)\s+)*([A-Za-z_][A-Za-z0-9_.]*)`)
	reCompNoCallLock = regexp.MustCompile(`(?i)\b(?:never|must\s+not|do\s+not)\s+calls?\s+([A-Za-z_][A-Za-z0-9_.]*)\s+(?:while\s+holding|under)\s+(?:the\s+)?((?:[A-Za-z_][A-Za-z0-9_]*\.)*(?:[A-Za-z_][A-Za-z0-9_]*[Mm]u|mu))\b`)
	reCompLockOrder  = regexp.MustCompile(`(?i)\b((?:[A-Za-z_][A-Za-z0-9_]*\.)*(?:[A-Za-z_][A-Za-z0-9_]*[Mm]u|mu))\b[^.;\n!?]*?\bbefore\b[^.;\n!?]*?\b((?:[A-Za-z_][A-Za-z0-9_]*\.)*(?:[A-Za-z_][A-Za-z0-9_]*[Mm]u|mu))\b`)
	reCompCallOrder  = regexp.MustCompile(`(?i)\b([a-z][a-z0-9_]*\.[A-Z][A-Za-z0-9_]+|[A-Za-z_][A-Za-z0-9_]+)\s*\(\s*\)\s+[^.;\n!?]*?\bbefore\b[^.;\n!?]*?\b([a-z][a-z0-9_]*\.[A-Z][A-Za-z0-9_]+|[A-Za-z_][A-Za-z0-9_]+)\s*\(\s*\)`)
	reCompSymbolPin  = regexp.MustCompile(`(?i)\b(?:pin|keep|stamp\w*)\b[^.\n]*?\b(var|const|func|type)\s+([A-Za-z_][A-Za-z0-9_]*(?:\s*(?:,\s*and|,|\band\b)\s*[A-Za-z_][A-Za-z0-9_]*)*)`)
	reCompForbidCall = regexp.MustCompile(`(?i)\b(?:never|must\s+not|do\s+not|no\s+\w+(?:\s+\w+){0,3})\s+calls?\s+([A-Za-z_][A-Za-z0-9_.]*(?:\s*(?:,\s*or|,|\bor\b)\s*[A-Za-z_][A-Za-z0-9_.]*)*)`)
	reCompForbidPat  = regexp.MustCompile(`(?i)\b(?:never|must\s+not|forbid|ban|disallow)\s+(?:use|using|pattern|emit|write|contain|include)\s+(?:pattern\s+)?("[^"]+"|'[^']+'|` + "`[^`]+`" + `|[A-Za-z_\\][A-Za-z0-9_.*\\(\)|:-]+)`)
	reCompReqCall    = regexp.MustCompile(`(?i)\b(?:always|must|only\s+through|calls?)\s+(?:calls?\s+)?([a-z][a-z0-9_]*\.[A-Z][A-Za-z0-9_]+)`)
	reCompFileParity = regexp.MustCompile(`(?i)\b(?:byte\s+for\s+byte|copy\s+it\s+over|identical\s+to)\b`)
	reCompManual     = regexp.MustCompile(`(?i)\b(screenshot|look\s+at\s+it|by\s+hand|finger\s+on\s+a\s+phone|safari|firefox|windows-init\.yml|GOOS=(?:windows|darwin)|run\s+only\s+on\s+(?:windows|macos))\b`)
	reCompRunGen     = regexp.MustCompile(`\b(go\s+generate\s+[A-Za-z0-9_./-]+|gofastr\s+gen\s+[a-z]+|(?:npm|pnpm|yarn)\s+run\s+[A-Za-z0-9_:-]+)\b`)
	reCompRunTests   = regexp.MustCompile(`(?i)\brun\s+(?:the\s+|both\s+|its\s+|all\s+)?(?:[a-zA-Z0-9_./-]+\s+){0,3}tests?\b`)
	reCompCoChange   = regexp.MustCompile(`(?i)\b(in\s+the\s+same\s+(?:commit|pr|change)|updates?\s+[A-Za-z0-9_./-]+\.md|change\s+both|change\s+.*together|keep\s+.*in\s+sync)\b`)
	reCompExported   = regexp.MustCompile(`(?i)\b(exported|public|subcommand|flag|AppOption|method)\b`)
	reCompStructFld  = regexp.MustCompile(`(?i)\b(struct|field|spec\s+type|key)\b`)
	reCompTestName   = regexp.MustCompile(`\b(Test[A-Z][A-Za-z0-9_]*)\b`)
	reCompPathTok    = regexp.MustCompile(`(?:^|[\s` + "`" + `"'(\[])((?:\.?[A-Za-z0-9_.-]+/)+[A-Za-z0-9_.*-]*|[A-Za-z0-9_.-]+\.(?:go|md|yml|yaml|json|js|ts|tsx|jsx|py|rs|toml))`)
	reCompOrderNeg   = regexp.MustCompile(`(?i)\b(?:never|must\s+not|mustn't|do\s+not|don't|cannot|can't)\b`)
	reCompClauseSep  = regexp.MustCompile(`(?i)[;\n!?]|[:.]\s+|,\s*(?:and|but|while|whereas|so|then|yet)\b`)
)

// CompileRule lowers an English invariant or on_change sentence into a locked
// canonical check or obligation YAML snippet, verifying any generated check
// against c.fsys before reporting StatusSettled.
func (c *Registry) CompileRule(english, primID string, idx *SymbolIndex) CompiledRule {
	if idx == nil {
		idx = BuildSymbolIndexWithLanguages(c.fsys, c.languages)
	}
	res := CompiledRule{Input: english, Primitive: primID, Status: StatusSubjective, Kind: "judge"}
	var prim *Primitive
	if primID != "" {
		prim = c.Primitive(primID)
	}
	res.GroundedPaths = c.groundPathsFromSentence(english, prim, idx)
	res.GroundedTests = c.groundTestsFromSentence(english, res.GroundedPaths, idx)

	if lowered, ok := c.tryCompileCheck(english, prim, res.GroundedPaths, idx); ok {
		lowered.GroundedPaths = res.GroundedPaths
		lowered.GroundedTests = res.GroundedTests
		return lowered
	}
	if lowered, ok := c.tryCompileObligation(english, prim, res.GroundedPaths, res.GroundedTests, idx); ok {
		lowered.Primitive = primID
		lowered.GroundedPaths = res.GroundedPaths
		lowered.GroundedTests = res.GroundedTests
		return lowered
	}
	res.Reason = "No deterministic AST check or obligation shape matched; keep as a judged invariant with a narrow where selector."
	res.SuggestedYAML = suggestJudgedYAML(english, idx)
	return res
}

func (c *Registry) tryCompileCheck(english string, prim *Primitive, paths []string, idx *SymbolIndex) (CompiledRule, bool) {
	if reCompFileParity.MatchString(english) && len(paths) >= 2 {
		scope := checkScopePaths(prim, paths, idx)
		expr := fmt.Sprintf("file_parity(%s == %s)", paths[0], paths[1])
		return c.verifyCompiledCheck(english, prim, expr, scope, "lowered file parity check"), true
	}
	codePaths := c.filterCheckPaths(prim, paths, idx)
	scope := checkScopePaths(prim, codePaths, idx)
	inClause := formatInClause(codePaths, idx)
	if m := reCompNoCallLock.FindStringSubmatch(english); m != nil {
		callee, lock := trimCompiledSym(m[1]), trimCompiledSym(m[2])
		funcClause := formatFuncClause(english, prim, idx, callee, lock)
		expr := fmt.Sprintf("no_call_under_lock(%s -> %s)%s%s", lock, callee, inClause, funcClause)
		return c.verifyCompiledCheck(english, prim, expr, scope, "lowered no-call-under-lock check"), true
	}
	if res, ok := c.compileOrderCheck(english, "lock_order", "lowered mutex lock ordering check", reCompLockOrder, prim, inClause, scope, idx); ok {
		return res, true
	}
	if res, ok := c.compileOrderCheck(english, "call_order", "lowered call ordering check", reCompCallOrder, prim, inClause, scope, idx); ok {
		return res, true
	}
	if m := reCompSymbolPin.FindStringSubmatch(english); m != nil {
		names := normalizeCompiledSymbols(m[2])
		expr := fmt.Sprintf("symbol_pin(%s: %s)%s", strings.ToLower(m[1]), strings.Join(names, ", "), inClause)
		return c.verifyCompiledCheck(english, prim, expr, scope, "lowered symbol pin check"), true
	}
	if m := reCompTypeAssert.FindStringSubmatch(english); m != nil {
		return c.compileTypeAssertCheck(english, prim, trimCompiledSym(m[1]), inClause, scope, idx), true
	}
	if m := reCompForbidCall.FindStringSubmatch(english); m != nil {
		return c.compileForbidCallOrPattern(english, prim, m[1], inClause, scope, idx), true
	}
	if m := reCompForbidPat.FindStringSubmatch(english); m != nil {
		return c.compileForbidPatternCheck(english, prim, m[1], inClause, scope), true
	}
	return c.tryCompileRequireCall(english, prim, inClause, scope, idx)
}

func (c *Registry) compileOrderCheck(english, op, reason string, re *regexp.Regexp, prim *Primitive, inClause string, scope []string, idx *SymbolIndex) (CompiledRule, bool) {
	m := re.FindStringSubmatchIndex(english)
	if m == nil {
		return CompiledRule{}, false
	}
	first, second := trimCompiledSym(english[m[2]:m[3]]), trimCompiledSym(english[m[4]:m[5]])
	if orderRelationNegated(english, m[2], m[3], m[4]) {
		first, second = second, first
	}
	funcClause := formatFuncClause(english, prim, idx, first, second)
	expr := fmt.Sprintf("%s(%s < %s)%s%s", op, first, second, inClause, funcClause)
	return c.verifyCompiledCheck(english, prim, expr, scope, reason), true
}

func orderRelationNegated(english string, firstStart, firstEnd, secondStart int) bool {
	prefix := english[:firstStart]
	if locs := reCompClauseSep.FindAllStringIndex(prefix, -1); len(locs) > 0 {
		prefix = prefix[locs[len(locs)-1][1]:]
	}
	if reCompOrderNeg.MatchString(prefix) {
		return true
	}
	return reCompOrderNeg.MatchString(english[firstEnd:secondStart])
}

func (c *Registry) tryCompileRequireCall(english string, prim *Primitive, inClause string, scope []string, idx *SymbolIndex) (CompiledRule, bool) {
	if reCompCoChange.MatchString(english) {
		return CompiledRule{}, false
	}
	m := reCompReqCall.FindStringSubmatch(english)
	if m == nil {
		return CompiledRule{}, false
	}
	callee := trimCompiledSym(m[1])
	funcClause := formatFuncClause(english, prim, idx, callee)
	expr := fmt.Sprintf("require_call(%s)%s%s", callee, inClause, funcClause)
	return c.verifyCompiledCheck(english, prim, expr, scope, "lowered required call check"), true
}

func trimCompiledSym(s string) string {
	return strings.TrimRight(strings.TrimSpace(s), ".,;:")
}

func (c *Registry) filterCheckPaths(prim *Primitive, paths []string, idx *SymbolIndex) []string {
	if len(paths) == 0 || prim == nil || len(prim.Code) == 0 {
		return paths
	}
	var kept []string
	for _, p := range paths {
		if isDocOnlyPath(p) && !prim.Owns(p) {
			continue
		}
		kept = append(kept, p)
	}
	return kept
}

func isDocOnlyPath(p string) bool {
	low := strings.ToLower(p)
	return strings.HasSuffix(low, ".md") || strings.HasSuffix(low, ".txt") || strings.HasSuffix(low, ".rst")
}

func (c *Registry) compileTypeAssertCheck(english string, prim *Primitive, target, inClause string, scope []string, idx *SymbolIndex) CompiledRule {
	funcClause := formatFuncClause(english, prim, idx, target)
	expr := fmt.Sprintf("forbid_type_assert(%s)%s%s", target, inClause, funcClause)
	return c.verifyCompiledCheck(english, prim, expr, scope, "lowered forbidden type assertion check")
}

func (c *Registry) compileForbidCallOrPattern(english string, prim *Primitive, raw, inClause string, scope []string, idx *SymbolIndex) CompiledRule {
	if len(scope) > 0 && scopeHasOnlyNonGoFiles(c.fsys, scope) {
		rawCallees := splitCompiledList(raw, "or")
		var alts []string
		for _, callee := range rawCallees {
			alts = append(alts, `\b`+regexp.QuoteMeta(strings.TrimPrefix(callee, "."))+`\s*(?:\?\.)?\(`)
		}
		expr := fmt.Sprintf("forbid_pattern(%q)%s", strings.Join(alts, "|"), inClause)
		return c.verifyCompiledCheck(english, prim, expr, scope, "lowered polyglot forbidden call pattern check")
	}
	callees := normalizeCompiledCallees(raw)
	funcClause := formatFuncClause(english, prim, idx, callees...)
	expr := fmt.Sprintf("forbid_call(%s)%s%s", strings.Join(callees, ", "), inClause, funcClause)
	return c.verifyCompiledCheck(english, prim, expr, scope, "lowered forbidden call check")
}

func (c *Registry) compileForbidPatternCheck(english string, prim *Primitive, raw, inClause string, scope []string) CompiledRule {
	pat, err := unquotePattern(raw)
	if err != nil {
		pat = raw
	}
	pat = strings.TrimRight(pat, ".,;:")
	expr := fmt.Sprintf("forbid_pattern(%q)%s", pat, inClause)
	return c.verifyCompiledCheck(english, prim, expr, scope, "lowered forbidden pattern check")
}

func scopeHasOnlyNonGoFiles(fsys fs.FS, scope []string) bool {
	allFiles, err := expandCheckFiles(fsys, scope, nil, false)
	if err != nil || len(allFiles) == 0 {
		return false
	}
	goFiles, err := expandCheckFiles(fsys, scope, nil, true)
	return err == nil && len(goFiles) == 0
}

func formatFuncClause(english string, prim *Primitive, idx *SymbolIndex, skip ...string) string {
	if prim == nil || idx == nil {
		return ""
	}
	skipSet := map[string]bool{}
	for _, s := range skip {
		s = strings.TrimPrefix(s, ".")
		skipSet[s] = true
		if _, after, ok := strings.Cut(s, "."); ok {
			skipSet[after] = true
		}
	}
	for _, field := range strings.Fields(english) {
		cand := cleanFuncCandidate(field)
		if cand == "" || skipSet[cand] {
			continue
		}
		if symbolOwnedByPrim(cand, prim, idx) {
			return " func=" + cand
		}
	}
	return ""
}

func cleanFuncCandidate(field string) string {
	cand := strings.Trim(field, "`\"'().,;:")
	if _, after, ok := strings.Cut(cand, "."); ok {
		cand = after
	}
	return cand
}

func symbolOwnedByPrim(sym string, prim *Primitive, idx *SymbolIndex) bool {
	for _, f := range idx.Symbols[sym] {
		if prim.Owns(f) {
			return true
		}
	}
	return false
}

func splitCompiledList(raw, conj string) []string {
	sepRe := regexp.MustCompile(`(?i)(?:,\s*` + conj + `\b|\s+` + conj + `\b)`)
	replaced := sepRe.ReplaceAllString(raw, ",")
	var out []string
	for _, tok := range splitTrimmed(replaced, ",") {
		if clean := trimCompiledSym(tok); clean != "" {
			out = append(out, clean)
		}
	}
	return out
}

func normalizeCompiledSymbols(raw string) []string {
	return splitCompiledList(raw, "and")
}

func (c *Registry) verifyCompiledCheck(english string, prim *Primitive, expr string, scope []string, reason string) CompiledRule {
	res := CompiledRule{
		Input:          english,
		Kind:           "check",
		CanonicalCheck: expr,
		SuggestedYAML:  fmt.Sprintf("enforced_by:\n  - check: %q", expr),
		Reason:         reason,
	}
	if prim != nil {
		res.Primitive = prim.ID
	}
	spec, err := ParseCheckSpec(expr)
	if err != nil {
		res.Status = StatusNeedsInfo
		res.Reason = err.Error()
		return res
	}
	if len(spec.In) == 0 && len(scope) == 0 && spec.Op != CheckFileParity {
		res.Status = StatusNeedsInfo
		res.Questions = []PlanQuestion{{
			ID:        "where.scope",
			Dimension: "where",
			Prompt:    "Which file or package directory should this check scan (pass --primitive <id> or name a path)?",
		}}
		return res
	}
	findings := EvaluateCheckWithLanguages(c.fsys, spec, scope, c.languages)
	if len(findings) == 0 {
		res.Status = StatusSettled
		res.VerifiedOnLive = true
		return res
	}
	res.Status = StatusAmbiguous
	res.LiveFindings = findings
	res.Reason = "lowered check failed against the live tree; narrow scope, add func=, or verify whether live code violates the rule"
	return res
}

func (c *Registry) tryCompileObligation(english string, prim *Primitive, paths, tests []string, idx *SymbolIndex) (CompiledRule, bool) {
	if reCompManual.MatchString(english) {
		surf := SurfaceVisualBrowser
		if strings.Contains(strings.ToLower(english), "windows") || strings.Contains(strings.ToLower(english), "darwin") {
			surf = SurfaceCrossOS
		}
		yaml := fmt.Sprintf("obligations:\n  - kind: manual_gate\n    surface: %s\n    instruction: %q", surf, english)
		return CompiledRule{Input: english, Status: StatusSubjective, Kind: "obligation", SuggestedYAML: yaml, Reason: "classified as an explicit subjective manual gate"}, true
	}
	if m := reCompRunGen.FindStringSubmatch(english); m != nil {
		return c.compileRunGenObligation(english, m[1], tests), true
	}
	if reCompCoChange.MatchString(english) {
		return c.compileCoChangeObligation(english, prim, paths, idx), true
	}
	if reCompRunTests.MatchString(english) {
		return c.compileExtraTestsObligation(english, paths), true
	}
	return CompiledRule{}, false
}

func (c *Registry) validateCompiledObligation(ob Obligation) []string {
	l := c.newLinter()
	l.file = "compile-rule"
	switch ob.Kind {
	case ObligRunGen:
		l.lintRunGenOblig(ob)
	case ObligCoChange:
		l.lintCoChangeOblig(ob)
	case ObligExtraTests:
		l.lintExtraTestsOblig(ob)
	}
	var out []string
	for _, f := range l.out {
		out = append(out, f.Msg)
	}
	return out
}

func makeObligRefs(vals []string) []Ref {
	out := make([]Ref, len(vals))
	for i, v := range vals {
		out[i] = Ref{Value: v, Line: 1}
	}
	return out
}

func (c *Registry) compileRunGenObligation(english, cmd string, tests []string) CompiledRule {
	if len(tests) == 0 {
		return CompiledRule{
			Input:  english,
			Status: StatusNeedsInfo,
			Kind:   "obligation",
			Reason: "run_gen requires a verified_by test (<package dir>.<TestName> or test file)",
			Questions: []PlanQuestion{{
				ID:        "how.verified_by",
				Dimension: "how",
				Prompt:    "Which test verifies that the generated output of `" + cmd + "` is up to date?",
			}},
		}
	}
	ob := Obligation{Kind: ObligRunGen, Command: cmd, VerifiedBy: Ref{Value: tests[0], Line: 1}, Line: 1}
	yaml := fmt.Sprintf("obligations:\n  - kind: run_gen\n    command: %q\n    verified_by: %s", cmd, tests[0])
	if errs := c.validateCompiledObligation(ob); len(errs) > 0 {
		return CompiledRule{Input: english, Status: StatusAmbiguous, Kind: "obligation", LiveFindings: errs, SuggestedYAML: yaml, Reason: "lowered run_gen obligation failed live validation"}
	}
	return CompiledRule{Input: english, Status: StatusSettled, Kind: "obligation", VerifiedOnLive: true, SuggestedYAML: yaml, Reason: "lowered deterministic run_gen obligation"}
}

func (c *Registry) compileCoChangeObligation(english string, prim *Primitive, paths []string, idx *SymbolIndex) CompiledRule {
	var targets []string
	for _, p := range paths {
		if prim != nil && prim.Owns(p) && c.IsSourceFile(p) {
			continue
		}
		targets = append(targets, p)
	}
	targets = withDirSlashes(targets, idx)
	if len(targets) == 0 {
		return CompiledRule{
			Input:  english,
			Status: StatusNeedsInfo,
			Kind:   "obligation",
			Reason: "co_change requires at least one grounded repo target path",
			Questions: []PlanQuestion{{
				ID:        "where.targets",
				Dimension: "where",
				Prompt:    "Which repository file(s) must change together with this primitive?",
			}},
		}
	}
	when := TriggerAnyCode
	status := StatusSettled
	var qs []PlanQuestion
	switch {
	case reCompExported.MatchString(english):
		when = TriggerExportedAPI
	case reCompStructFld.MatchString(english):
		when = TriggerStructField
	default:
		status = StatusAmbiguous
		qs = []PlanQuestion{{
			ID:          "what.trigger",
			Dimension:   "what",
			Prompt:      "When should this co_change obligation fire?",
			Suggestions: []string{TriggerExportedAPI, TriggerStructField, TriggerAnyCode},
			Default:     TriggerExportedAPI,
		}}
	}
	yaml := fmt.Sprintf("obligations:\n  - kind: co_change\n    when: %s\n    targets: [%s]\n    why: %q", when, strings.Join(targets, ", "), english)
	ob := Obligation{Kind: ObligCoChange, When: when, Targets: makeObligRefs(targets), Line: 1}
	if errs := c.validateCompiledObligation(ob); len(errs) > 0 {
		return CompiledRule{Input: english, Status: StatusAmbiguous, Kind: "obligation", LiveFindings: errs, SuggestedYAML: yaml, Questions: qs, Reason: "lowered co_change obligation failed live validation"}
	}
	return CompiledRule{Input: english, Status: status, Kind: "obligation", VerifiedOnLive: status == StatusSettled, SuggestedYAML: yaml, Questions: qs, Reason: "lowered diff-triggered co_change obligation"}
}

func (c *Registry) compileExtraTestsObligation(english string, paths []string) CompiledRule {
	var dirs []string
	for _, p := range paths {
		if strings.HasSuffix(p, ".md") {
			continue
		}
		clean := strings.TrimSuffix(p, "/")
		if _, _, err := resolveGoPackage(c.fsys, clean); err == nil || hasGoTestFiles(c.fsys, clean) {
			dirs = append(dirs, clean)
		}
	}
	if len(dirs) == 0 {
		return CompiledRule{
			Input:  english,
			Status: StatusNeedsInfo,
			Kind:   "obligation",
			Reason: "extra_tests requires at least one Go test package directory or explicit command",
			Questions: []PlanQuestion{{
				ID:        "where.extra_tests",
				Dimension: "where",
				Prompt:    "Which Go package directory or test command must run when this primitive changes?",
			}},
		}
	}
	yaml := fmt.Sprintf("obligations:\n  - kind: extra_tests\n    targets: [%s]\n    why: %q", strings.Join(dirs, ", "), english)
	ob := Obligation{Kind: ObligExtraTests, Targets: makeObligRefs(dirs), Line: 1}
	if errs := c.validateCompiledObligation(ob); len(errs) > 0 {
		return CompiledRule{Input: english, Status: StatusAmbiguous, Kind: "obligation", LiveFindings: errs, SuggestedYAML: yaml, Reason: "lowered extra_tests obligation failed live validation"}
	}
	return CompiledRule{Input: english, Status: StatusSettled, Kind: "obligation", VerifiedOnLive: true, SuggestedYAML: yaml, Reason: "lowered deterministic extra_tests obligation"}
}

func (c *Registry) groundPathsFromSentence(english string, prim *Primitive, idx *SymbolIndex) []string {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, m := range reCompPathTok.FindAllStringSubmatch(english, -1) {
		raw := strings.TrimRight(m[1], "/.,;:'\"")
		if idx.Files[raw] || idx.Dirs[raw] || c.statExists(raw) {
			add(raw)
			continue
		}
		if !strings.Contains(raw, "/") {
			if hits := idx.ByBase[raw]; len(hits) == 1 {
				add(hits[0])
			} else if len(hits) > 1 {
				add(preferDocHit(hits, prim, c.config.docsPrefixes))
			}
		}
	}
	return out
}

func (c *Registry) statExists(rel string) bool {
	if c.fsys == nil || !fs.ValidPath(rel) {
		return false
	}
	_, err := fs.Stat(c.fsys, rel)
	return err == nil
}

func preferDocHit(hits []string, prim *Primitive, docsPrefixes []string) string {
	var docs []string
	for _, h := range hits {
		if hasAnyPrefix(h, docsPrefixes) {
			docs = append(docs, h)
		}
	}
	if len(docs) == 1 {
		return docs[0]
	}
	if prim != nil {
		for _, code := range prim.Code {
			dir := path.Dir(strings.TrimSuffix(code.Value, "/"))
			for _, h := range hits {
				if strings.HasPrefix(h, dir+"/") {
					return h
				}
			}
		}
	}
	return ""
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if p != "" && strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func (c *Registry) groundTestsFromSentence(english string, paths []string, idx *SymbolIndex) []string {
	var out []string
	for _, m := range reCompTestName.FindAllStringSubmatch(english, -1) {
		if dirs := idx.Tests[m[1]]; len(dirs) == 1 {
			out = append(out, dirs[0]+"."+m[1])
		}
	}
	for _, p := range paths {
		if isNonGoAdapterFile(c.languages, p) && isTestSourcePath(c.languages, p) && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

func checkScopePaths(prim *Primitive, paths []string, idx *SymbolIndex) []string {
	if len(paths) > 0 {
		return withDirSlashes(paths, idx)
	}
	if prim == nil {
		return nil
	}
	return refValues(prim.Code)
}

func formatInClause(paths []string, idx *SymbolIndex) string {
	if len(paths) == 0 {
		return ""
	}
	return " in " + strings.Join(withDirSlashes(paths, idx), " ")
}

func withDirSlashes(paths []string, idx *SymbolIndex) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		if idx != nil && idx.Dirs[p] && !strings.HasSuffix(p, "/") {
			out[i] = p + "/"
		} else {
			out[i] = p
		}
	}
	return out
}

func normalizeCompiledCallees(raw string) []string {
	var out []string
	for _, tok := range splitCompiledList(raw, "or") {
		if _, after, ok := strings.Cut(tok, "."); ok {
			if tok[0] >= 'A' && tok[0] <= 'Z' {
				out = append(out, "."+after)
				continue
			}
		}
		out = append(out, tok)
	}
	return out
}

func suggestJudgedYAML(english string, idx *SymbolIndex) string {
	var tokens []string
	for _, re := range []*regexp.Regexp{reWorkQualSym, reWorkCamelSym, reWorkSnakeSym} {
		for _, m := range re.FindAllStringSubmatch(english, -1) {
			if len(idx.Symbols[m[1]]) > 0 {
				tokens = appendUniqueSortedStr(tokens, regexp.QuoteMeta(m[1]))
			}
		}
	}
	whereLine := ""
	if len(tokens) > 0 {
		whereLine = fmt.Sprintf("    where: %q\n", strings.Join(tokens, "|"))
	}
	return fmt.Sprintf("invariants:\n  - id: <kebab-id>\n    rule: %q\n%s    judge: \"Does this change violate this rule?\"", english, whereLine)
}

func sortedMapKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}

func sortedPrimIDs(m map[string]*Primitive) []string {
	return slices.Sorted(maps.Keys(m))
}

func appendUniqueSortedStr(slice []string, item string) []string {
	if item == "" || slices.Contains(slice, item) {
		return slice
	}
	slice = append(slice, item)
	slices.Sort(slice)
	return slice
}
