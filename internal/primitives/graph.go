package primitives

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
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

// SymbolIndex grounds repository paths, Go declarations, and Test* names from fs.FS.
type SymbolIndex struct {
	Files   map[string]bool
	Dirs    map[string]bool
	ByBase  map[string][]string
	Symbols map[string][]string // "Sym", "pkg.Sym", "Type.Method", "Type.Field" -> []file
	Tests   map[string][]string // "TestFoo" -> []pkgDir
}

// BuildSymbolIndex walks fsys and indexes non-test Go declarations, files, dirs, and tests.
func BuildSymbolIndex(fsys fs.FS) *SymbolIndex {
	idx := &SymbolIndex{
		Files:   map[string]bool{},
		Dirs:    map[string]bool{},
		ByBase:  map[string][]string{},
		Symbols: map[string][]string{},
		Tests:   map[string][]string{},
	}
	fset := token.NewFileSet()
	_ = fs.WalkDir(fsys, ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil || rel == "." {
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
		if !strings.HasSuffix(rel, ".go") {
			return nil
		}
		idx.indexGoFile(fsys, fset, rel)
		return nil
	})
	return idx
}

func (idx *SymbolIndex) indexGoFile(fsys fs.FS, fset *token.FileSet, rel string) {
	src, err := fs.ReadFile(fsys, rel)
	if err != nil {
		return
	}
	f, err := parser.ParseFile(fset, rel, src, parser.SkipObjectResolution)
	if err != nil {
		return
	}
	if strings.HasSuffix(rel, "_test.go") {
		idx.indexTestFile(f, path.Dir(rel))
		return
	}
	pkgName := f.Name.Name
	for _, decl := range f.Decls {
		idx.indexGoDecl(decl, pkgName, rel)
	}
}

func (idx *SymbolIndex) indexTestFile(f *ast.File, dir string) {
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil {
			continue
		}
		nm := fn.Name.Name
		if isTestName(nm) || isFuzzName(nm) {
			idx.addUnique(idx.Tests, nm, dir)
		}
	}
}

func (idx *SymbolIndex) indexGoDecl(decl ast.Decl, pkgName, rel string) {
	switch d := decl.(type) {
	case *ast.FuncDecl:
		nm := d.Name.Name
		idx.addUnique(idx.Symbols, nm, rel)
		idx.addUnique(idx.Symbols, pkgName+"."+nm, rel)
		if recv := recvTypeName(d); recv != "" {
			idx.addUnique(idx.Symbols, recv+"."+nm, rel)
		}
	case *ast.GenDecl:
		idx.indexGenDecl(d, pkgName, rel)
	}
}

func (idx *SymbolIndex) indexGenDecl(d *ast.GenDecl, pkgName, rel string) {
	for _, sp := range d.Specs {
		switch s := sp.(type) {
		case *ast.TypeSpec:
			nm := s.Name.Name
			idx.addUnique(idx.Symbols, nm, rel)
			idx.addUnique(idx.Symbols, pkgName+"."+nm, rel)
			idx.indexStructFields(s, rel)
		case *ast.ValueSpec:
			for _, nm := range s.Names {
				idx.addUnique(idx.Symbols, nm.Name, rel)
				idx.addUnique(idx.Symbols, pkgName+"."+nm.Name, rel)
			}
		}
	}
}

func (idx *SymbolIndex) indexStructFields(s *ast.TypeSpec, rel string) {
	st, ok := s.Type.(*ast.StructType)
	if !ok || st.Fields == nil {
		return
	}
	for _, fld := range st.Fields.List {
		for _, fn := range fld.Names {
			idx.addUnique(idx.Symbols, s.Name.Name+"."+fn.Name, rel)
		}
	}
}

func (idx *SymbolIndex) addUnique(m map[string][]string, k, v string) {
	if !slices.Contains(m[k], v) {
		m[k] = append(m[k], v)
	}
}

// --- WorkIntentGraph (Pass-1 Who / What / Where / How PlanningBrief) ---

// PlanQuestion is a clarification question for an unresolved or ambiguous node.
type PlanQuestion struct {
	ID          string   `json:"id"`
	Dimension   string   `json:"dimension"` // who | what | where | how
	Prompt      string   `json:"prompt"`
	Suggestions []string `json:"suggestions,omitempty"`
	Default     string   `json:"default,omitempty"`
}

// WorkConflict is a deterministic hard-rule, import-ban, or rejected-decision collision.
type WorkConflict struct {
	Kind     string `json:"kind"` // import_ban | hard_rule | rejected_decision
	RuleID   string `json:"rule_id"`
	Severity string `json:"severity"` // block | guard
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

// SiblingHint reports a cross-package symbol sibling discovered from the Go AST.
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

type workConcept struct {
	effect   string
	surface  string
	re       *regexp.Regexp
	ruleID   string
	severity string // block | guard | ""
	instead  string
	primHint []string
}

var (
	reWorkReadOnly  = regexp.MustCompile(`(?i)\b(read-only question|change no file|is that an oversight|why does|explain why)\b`)
	reWorkPath      = regexp.MustCompile(`\b((?:[a-zA-Z0-9_.-]+/)+[a-zA-Z0-9_.*-]+|gofastr\.yml)\b`)
	reWorkQualSym   = regexp.MustCompile(`\b([A-Za-z][A-Za-z0-9_]*\.[A-Z][A-Za-z0-9_]*)\b`)
	reWorkCamelSym  = regexp.MustCompile(`\b([a-z]+[A-Z][A-Za-z0-9_]+|[A-Z][a-z]+[A-Z][A-Za-z0-9_]+)\b`)
	reWorkDataCUI   = regexp.MustCompile(`\b(data-cui-[a-z0-9-]+)\b`)
	reWorkBlockKind = regexp.MustCompile(`\b(entity_form|entity_list|entity_detail|login_form|signup_form|data-table)\b`)
	reWorkWord      = regexp.MustCompile(`[a-z0-9_]{3,}`)
)

var workConcepts = []workConcept{
	{
		effect:   "js_list_math",
		surface:  "runtime",
		re:       regexp.MustCompile(`(?i)\b(pag(?:e|ing|inat\w*)|sort\w*|filter\w*)\b.*\b(browser|javascript|client[- ]side|without asking the server|in js)\b|\b(browser|javascript|in js)\b.*\b(pag(?:e|ing|inat\w*)|sort\w*|filter\w*)\b`),
		ruleID:   "runtime/no-list-math-in-js",
		severity: "block",
		instead:  "Compute pagination, sort, and filter on the server via query params and swap the region with the runtime.",
		primHint: []string{"runtime", "pagination", "uihost"},
	},
	{
		effect:   "custom_eventsource",
		surface:  "runtime",
		re:       regexp.MustCompile(`(?i)\b(open an?\s+eventsource|new\s+eventsource|custom\s+sse|stream\s+new\s+\w+.*eventsource)\b`),
		ruleID:   "runtime/sse-is-push-only",
		severity: "block",
		instead:  "Use data-cui-poll for passive freshness, or push signals over the single /__gofastr/sse bus.",
		primHint: []string{"runtime", "stream.sse"},
	},
	{
		effect:   "inline_or_bespoke_css",
		surface:  "ui",
		re:       regexp.MustCompile(`(?i)(?:\b(?:inline style|bespoke css|custom style tag|style\s*=)|<style\b)`),
		ruleID:   "ui.styling/one-styling-surface",
		severity: "block",
		instead:  "Put styling in the design system or an app's owned style sheet written in theme tokens.",
		primHint: []string{"ui.styling", "ui"},
	},
	{
		effect:   "styling_change",
		surface:  "ui",
		re:       regexp.MustCompile(`(?i)\b(bold|muted gr[ae]y|font[- ]size|color|spacing|restyl\w*|stylesheet)\b`),
		ruleID:   "ui.styling/one-styling-surface",
		severity: "guard",
		instead:  "Compose an existing framework/ui component or add rules to an owned style sheet using var(--*) tokens; never add inline styles.",
		primHint: []string{"ui.styling", "ui"},
	},
	{
		effect:   "ephemeral_url_state",
		surface:  "ui",
		re:       regexp.MustCompile(`(?i)\b(toast|dropdown|popover|tooltip)\b.*\b(url|query string|query param|deep[- ]link)\b`),
		ruleID:   "widget/ephemeral-surfaces-never-deep-link",
		severity: "block",
		instead:  "Keep ephemeral surfaces (toasts, dropdowns) client-local; only modals and drawers may deep-link via URL query params.",
		primHint: []string{"widget"},
	},
	{
		effect:   "new_runtime_attr",
		surface:  "runtime",
		re:       regexp.MustCompile(`\bdata-cui-[a-z0-9-]+\b`),
		ruleID:   "runtime/attributes-are-documented",
		severity: "guard",
		instead:  "Document the new data-cui-* attribute in framework/docs/content/runtime-contract.md and add a test.",
		primHint: []string{"runtime"},
	},
	{
		effect:   "soft_delete_visibility",
		surface:  "data",
		re:       regexp.MustCompile(`(?i)\b(deleted row|soft[- ]?delet\w*|trashed)\b`),
		primHint: []string{"softdelete", "crud.write.softdelete"},
	},
	{
		effect:   "mutex_lock_order",
		surface:  "concurrency",
		re:       regexp.MustCompile(`(?i)\b(deadlock|mutex|lock order|two locks)\b`),
		primHint: []string{"access.store", "uiregistry", "uihost.assets", "tools.analyzers.callbackunderlock"},
	},
	{
		effect:   "constant_time_secret",
		surface:  "security",
		re:       regexp.MustCompile(`(?i)\b(timing leak|constant[- ]time|compare .* (?:secret|bearer|token))\b`),
		primHint: []string{"tools.analyzers.secretcompare", "semantic.http", "auth.jwt"},
	},
	{
		effect:   "ssrf_outbound",
		surface:  "security",
		re:       regexp.MustCompile(`(?i)\b(ssrf|outbound url|remote webhook|fetching a remote)\b`),
		primHint: []string{"netguard", "webhook.delivery", "tools.analyzers.resolvedial"},
	},
	{
		effect:   "symlink_root_fs",
		surface:  "security",
		re:       regexp.MustCompile(`(?i)\b(symlink|os\.Root|directory containment|escape .* directory)\b`),
		primHint: []string{"rootfs", "upload.local", "tools.analyzers.rootread", "tools.analyzers.rootwrite"},
	},
	{
		effect:   "cli_flag_change",
		surface:  "cli",
		re:       regexp.MustCompile(`(?i)\b(cli flag|subcommand|rename a .* flag)\b`),
		primHint: []string{"cli", "cli.flags"},
	},
}

// PlanWork builds a Pass-1 WorkIntentGraph for a plain-English coding task.
func (c *Registry) PlanWork(prompt string, idx *SymbolIndex) WorkPlan {
	if idx == nil {
		idx = BuildSymbolIndex(c.fsys)
	}
	g := NewIntentGraph(prompt)
	plan := WorkPlan{Prompt: prompt, Graph: g}
	if reWorkReadOnly.MatchString(prompt) {
		g.Envelope.ReadOnly = true
		plan.Envelope.ReadOnly = true
	}
	pathSet, symFiles, syms := c.groundPromptEntities(prompt, idx, g)
	plan.GroundedPaths = sortedMapKeys(pathSet)
	plan.GroundedSyms = syms

	matchedFiles := expandGroundedGoFiles(plan.GroundedPaths, idx)
	owners, northStars := c.collectWorkOwners(matchedFiles, g)
	c.applyWorkConcepts(prompt, &plan, owners, northStars, g)
	c.detectImportBanConflicts(plan.GroundedPaths, idx, &plan, g)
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

var (
	reWorkPrimTok      = regexp.MustCompile(`\b([a-z][a-z0-9_-]*(?:\.[a-z0-9_-]+)*)\b`)
	reWorkBacktickPrim = regexp.MustCompile("`([a-z][a-z0-9_-]*(?:\\.[a-z0-9_-]+)*)`")
	compoundPrimEnds   = []string{"ui", "host", "kit", "db", "fs", "spec", "guard", "lint", "test", "mcp", "proto", "app", "delete"}
)

func (c *Registry) groundPromptPaths(prompt string, idx *SymbolIndex) map[string]bool {
	modPrefix := ""
	if mod, err := modulePath(c.fsys); err == nil && mod != "" {
		modPrefix = mod + "/"
	}
	paths := map[string]bool{}
	for _, m := range reWorkPath.FindAllStringSubmatch(prompt, -1) {
		p := strings.TrimPrefix(strings.TrimRight(m[1], "/.,;:'\""), modPrefix)
		if p == "gofastr.yml" {
			paths["cmd/gofastr/internal/appspec"] = true
			continue
		}
		if idx.Files[p] || idx.Dirs[p] {
			paths[p] = true
		}
	}
	c.addPromptPrimitivePaths(prompt, idx, paths)
	addPromptDomainPaths(prompt, paths)
	return paths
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

func addPromptDomainPaths(prompt string, paths map[string]bool) {
	if reWorkDataCUI.MatchString(prompt) {
		paths["core-ui/runtime"] = true
	}
	m := reWorkBlockKind.FindStringSubmatch(prompt)
	if m == nil {
		return
	}
	if m[1] == "data-table" {
		paths["core-ui/uinodev1"] = true
	} else {
		paths["cmd/gofastr/internal/appspec"] = true
	}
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
	for _, m := range reWorkQualSym.FindAllStringSubmatch(prompt, -1) {
		recordSym(m[1])
	}
	for _, m := range reWorkCamelSym.FindAllStringSubmatch(prompt, -1) {
		recordSym(m[1])
	}
	return symFiles, sortedMapKeys(symSeen)
}

func expandGroundedGoFiles(grounded []string, idx *SymbolIndex) []string {
	seen := map[string]bool{}
	for _, gp := range grounded {
		if idx.Files[gp] {
			seen[gp] = true
			continue
		}
		prefix := strings.TrimRight(gp, "/") + "/"
		for f := range idx.Files {
			if strings.HasPrefix(f, prefix) && strings.HasSuffix(f, ".go") && !strings.HasSuffix(f, "_test.go") {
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
		for _, p := range c.Chain(f) {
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

var reNegationCue = regexp.MustCompile(`(?i)\b(no|not|never|without|remove|forbid|prevent|audit|avoid|strip|eliminate|drop|ban|disallow)\b`)

func isNegatedMatch(prompt string, loc []int) bool {
	if len(loc) < 2 || loc[0] <= 0 {
		return false
	}
	start := max(0, loc[0]-40)
	prefix := prompt[start:loc[0]]
	return reNegationCue.MatchString(prefix)
}

func (c *Registry) applyWorkConcepts(prompt string, plan *WorkPlan, owners map[string]*Primitive, northStars map[string]bool, g *IntentGraph) {
	seenRule := map[string]bool{}
	for _, cr := range workConcepts {
		loc := cr.re.FindStringIndex(prompt)
		if loc == nil {
			continue
		}
		g.Envelope.Effects = appendUniqueSortedStr(g.Envelope.Effects, cr.effect)
		g.Envelope.Surfaces = appendUniqueSortedStr(g.Envelope.Surfaces, cr.surface)
		c.addHintOwners(cr.primHint, owners, northStars)
		if cr.ruleID == "" || seenRule[cr.ruleID] || g.Envelope.ReadOnly {
			continue
		}
		seenRule[cr.ruleID] = true
		effective := cr
		if effective.severity == "block" && isNegatedMatch(prompt, loc) {
			effective.severity = "guard"
		}
		c.recordConceptConflict(effective, plan, g)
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

func (c *Registry) recordConceptConflict(cr workConcept, plan *WorkPlan, g *IntentGraph) {
	msg := cr.ruleID
	if inv := c.Invariant(nil, cr.ruleID); inv != nil {
		msg = inv.Rule
	}
	plan.Conflicts = append(plan.Conflicts, WorkConflict{
		Kind:     "hard_rule",
		RuleID:   cr.ruleID,
		Severity: cr.severity,
		Message:  msg,
		Instead:  cr.instead,
	})
	st := StatusGuarded
	edge := EdgeGuards
	if cr.severity == "block" {
		st = StatusBlocked
		edge = EdgeBlocks
		g.Envelope.Safety = appendUniqueSortedStr(g.Envelope.Safety, "hard_rule_conflict")
	}
	nid := "conflict:" + cr.ruleID
	g.AddNode(&GraphNode{ID: nid, Kind: NodeConflict, Status: st, Label: cr.ruleID, Detail: msg})
	g.AddEdge(nid, g.RootID, edge, cr.severity)
}

func (c *Registry) detectImportBanConflicts(grounded []string, idx *SymbolIndex, plan *WorkPlan, g *IntentGraph) {
	dirs := groundedDirs(grounded, idx)
	for _, p := range c.Primitives {
		checkPrimitiveImportBans(p, dirs, plan, g)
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

func checkPrimitiveImportBans(p *Primitive, dirs map[string]bool, plan *WorkPlan, g *IntentGraph) {
	for _, rule := range p.Imports {
		if !dirs[path.Clean(rule.Deny)] {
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
	plan.ExtraTests = c.ExtraTestPackages(files)
	plan.ManualGates = c.ManualGates(files)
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
	upheld := collectMatchedDecisions(owners, prompt, syms, words, plan, g)
	plan.RelevantRules = collectRankedInvariants(owners, syms, words, upheld, g)
	plan.Twins = sortedMapKeys(twins)
	plan.Docs = sortedMapKeys(docs)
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
		Prompt:    "Which package, file path, or Go symbol is this task changing?",
	})
	return StatusNeedsInfo
}

// --- Author-Time Pass-1 Rule Lowerer (primitives compile-rule) ---

// CompiledRule is the Pass-1 IntentGraph lowering result for an English rule or
// on_change sentence.
type CompiledRule struct {
	Input          string         `json:"input"`
	Primitive      string         `json:"primitive,omitempty"`
	Status         NodeStatus     `json:"status"`
	Kind           string         `json:"kind"` // check | obligation | judge | unknown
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
	reCompTypeAssert = regexp.MustCompile(`(?i)\bnever\s+type-?assert\w*\b[^.\n]*?\b([A-Za-z_][A-Za-z0-9_.]*)\b|\btype-?assert\w*\b[^.\n]*?\b([A-Za-z_][A-Za-z0-9_.]*)\b`)
	reCompNoCallLock = regexp.MustCompile(`(?i)\b(?:never|must\s+not|do\s+not)\s+calls?\s+([A-Za-z_][A-Za-z0-9_.]*)\s+(?:while\s+holding|under)\s+(?:the\s+)?((?:[A-Za-z_][A-Za-z0-9_]*\.)*(?:[A-Za-z_][A-Za-z0-9_]*[Mm]u|mu))\b`)
	reCompLockOrder  = regexp.MustCompile(`(?i)\b((?:[A-Za-z_][A-Za-z0-9_]*\.)*(?:[A-Za-z_][A-Za-z0-9_]*[Mm]u|mu))\b[^.\n]*?\bbefore\b[^.\n]*?\b((?:[A-Za-z_][A-Za-z0-9_]*\.)*(?:[A-Za-z_][A-Za-z0-9_]*[Mm]u|mu))\b`)
	reCompCallOrder  = regexp.MustCompile(`(?i)\b([a-z][a-z0-9_]*\.[A-Z][A-Za-z0-9_]+|[A-Za-z_][A-Za-z0-9_]+)\s*\(\s*\)\s+[^.\n]*?\bbefore\b[^.\n]*?\b([a-z][a-z0-9_]*\.[A-Z][A-Za-z0-9_]+|[A-Za-z_][A-Za-z0-9_]+)\s*\(\s*\)`)
	reCompSymbolPin  = regexp.MustCompile(`(?i)\b(?:pin|keep|stamp\w*)\b[^.\n]*?\b(var|const|func|type)\s+([A-Za-z_][A-Za-z0-9_]*(?:\s*(?:,|and)\s*[A-Za-z_][A-Za-z0-9_]*)*)`)
	reCompForbidCall = regexp.MustCompile(`(?i)\b(?:never|must\s+not|no\s+\w+(?:\s+\w+){0,3})\s+calls?\s+([A-Za-z_][A-Za-z0-9_.]*(?:\s*(?:,|or)\s*[A-Za-z_][A-Za-z0-9_.]*)*)`)
	reCompReqCall    = regexp.MustCompile(`(?i)\b(?:always|must|only\s+through|calls?)\s+(?:calls?\s+)?([a-z][a-z0-9_]*\.[A-Z][A-Za-z0-9_]+)`)
	reCompFileParity = regexp.MustCompile(`(?i)\b(?:byte\s+for\s+byte|copy\s+it\s+over|identical\s+to)\b`)
	reCompManual     = regexp.MustCompile(`(?i)\b(screenshot|look\s+at\s+it|by\s+hand|finger\s+on\s+a\s+phone|safari|firefox|windows-init\.yml|GOOS=(?:windows|darwin)|run\s+only\s+on\s+(?:windows|macos))\b`)
	reCompRunGen     = regexp.MustCompile(`\b(go\s+generate\s+[A-Za-z0-9_./-]+|gofastr\s+gen\s+[a-z]+)\b`)
	reCompRunTests   = regexp.MustCompile(`(?i)\brun\s+(?:the\s+|both\s+|its\s+|all\s+)?(?:[a-zA-Z0-9_./-]+\s+){0,3}tests?\b`)
	reCompCoChange   = regexp.MustCompile(`(?i)\b(in\s+the\s+same\s+(?:commit|pr|change)|updates?\s+[A-Za-z0-9_./-]+\.md|change\s+both|change\s+.*together|keep\s+.*in\s+sync)\b`)
	reCompExported   = regexp.MustCompile(`(?i)\b(exported|public|subcommand|flag|AppOption|method)\b`)
	reCompStructFld  = regexp.MustCompile(`(?i)\b(struct|field|spec\s+type|key)\b`)
	reCompTestName   = regexp.MustCompile(`\b(Test[A-Z][A-Za-z0-9_]*)\b`)
	reCompPathTok    = regexp.MustCompile(`(?:^|[\s` + "`" + `"'(\[])((?:\.?[A-Za-z0-9_.-]+/)+[A-Za-z0-9_.*-]+|[A-Za-z0-9_.-]+\.(?:go|md|yml|yaml|json|js|ts))`)
)

// CompileRule lowers an English invariant or on_change sentence into a locked
// canonical check or obligation YAML snippet, verifying any generated check
// against c.fsys before reporting StatusSettled.
func (c *Registry) CompileRule(english, primID string, idx *SymbolIndex) CompiledRule {
	if idx == nil {
		idx = BuildSymbolIndex(c.fsys)
	}
	res := CompiledRule{Input: english, Primitive: primID, Status: StatusSubjective, Kind: "judge"}
	var prim *Primitive
	if primID != "" {
		prim = c.Primitive(primID)
	}
	res.GroundedPaths = c.groundPathsFromSentence(english, prim, idx)
	res.GroundedTests = groundTestsFromSentence(english, idx)

	if lowered, ok := c.tryCompileCheck(english, prim, res.GroundedPaths, idx); ok {
		lowered.GroundedPaths = res.GroundedPaths
		lowered.GroundedTests = res.GroundedTests
		return lowered
	}
	if lowered, ok := c.tryCompileObligation(english, res.GroundedPaths, res.GroundedTests); ok {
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
	scope := checkScopePaths(prim, paths)
	inClause := formatInClause(paths)
	funcClause := formatFuncClause(english, prim, idx)
	if reCompFileParity.MatchString(english) && len(paths) >= 2 {
		expr := fmt.Sprintf("file_parity(%s == %s)", paths[0], paths[1])
		return c.verifyCompiledCheck(english, prim, expr, scope, "lowered file parity check"), true
	}
	if m := reCompNoCallLock.FindStringSubmatch(english); m != nil {
		expr := fmt.Sprintf("no_call_under_lock(%s -> %s)%s%s", m[2], m[1], inClause, funcClause)
		return c.verifyCompiledCheck(english, prim, expr, scope, "lowered no-call-under-lock check"), true
	}
	if m := reCompLockOrder.FindStringSubmatch(english); m != nil {
		expr := fmt.Sprintf("lock_order(%s < %s)%s%s", m[1], m[2], inClause, funcClause)
		return c.verifyCompiledCheck(english, prim, expr, scope, "lowered mutex lock ordering check"), true
	}
	if m := reCompCallOrder.FindStringSubmatch(english); m != nil {
		expr := fmt.Sprintf("call_order(%s < %s)%s%s", m[1], m[2], inClause, funcClause)
		return c.verifyCompiledCheck(english, prim, expr, scope, "lowered call ordering check"), true
	}
	if m := reCompSymbolPin.FindStringSubmatch(english); m != nil {
		names := normalizeCompiledSymbols(m[2])
		expr := fmt.Sprintf("symbol_pin(%s: %s)%s", strings.ToLower(m[1]), strings.Join(names, ", "), inClause)
		return c.verifyCompiledCheck(english, prim, expr, scope, "lowered symbol pin check"), true
	}
	if m := reCompTypeAssert.FindStringSubmatch(english); m != nil {
		target := m[1]
		if target == "" {
			target = m[2]
		}
		expr := fmt.Sprintf("forbid_type_assert(%s)%s%s", target, inClause, funcClause)
		return c.verifyCompiledCheck(english, prim, expr, scope, "lowered forbidden type assertion check"), true
	}
	if m := reCompForbidCall.FindStringSubmatch(english); m != nil {
		callees := normalizeCompiledCallees(m[1])
		expr := fmt.Sprintf("forbid_call(%s)%s%s", strings.Join(callees, ", "), inClause, funcClause)
		return c.verifyCompiledCheck(english, prim, expr, scope, "lowered forbidden call check"), true
	}
	if m := reCompReqCall.FindStringSubmatch(english); m != nil {
		expr := fmt.Sprintf("require_call(%s)%s%s", m[1], inClause, funcClause)
		return c.verifyCompiledCheck(english, prim, expr, scope, "lowered required call check"), true
	}
	return CompiledRule{}, false
}

func formatFuncClause(english string, prim *Primitive, idx *SymbolIndex) string {
	if prim == nil || idx == nil {
		return ""
	}
	fields := strings.Fields(english)
	if len(fields) == 0 {
		return ""
	}
	cand := strings.Trim(fields[0], "`\"'().,;:")
	if _, after, ok := strings.Cut(cand, "."); ok {
		cand = after
	}
	for _, f := range idx.Symbols[cand] {
		if prim.Owns(f) {
			return " func=" + cand
		}
	}
	return ""
}

func normalizeCompiledSymbols(raw string) []string {
	replaced := strings.ReplaceAll(raw, " and ", ",")
	return splitTrimmed(replaced, ",")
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
	findings := EvaluateCheck(c.fsys, spec, scope)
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

func (c *Registry) tryCompileObligation(english string, paths, tests []string) (CompiledRule, bool) {
	if reCompManual.MatchString(english) {
		surf := SurfaceVisualBrowser
		if strings.Contains(strings.ToLower(english), "windows") || strings.Contains(strings.ToLower(english), "darwin") {
			surf = SurfaceCrossOS
		}
		yaml := fmt.Sprintf("obligations:\n  - kind: manual_gate\n    surface: %s\n    instruction: %q", surf, english)
		return CompiledRule{Input: english, Status: StatusSubjective, Kind: "obligation", SuggestedYAML: yaml, Reason: "classified as an explicit subjective manual gate"}, true
	}
	if m := reCompRunGen.FindStringSubmatch(english); m != nil {
		return compileRunGenObligation(english, m[1], tests), true
	}
	if reCompCoChange.MatchString(english) {
		return compileCoChangeObligation(english, paths), true
	}
	if reCompRunTests.MatchString(english) {
		return compileExtraTestsObligation(english, paths), true
	}
	return CompiledRule{}, false
}

func compileRunGenObligation(english, cmd string, tests []string) CompiledRule {
	if len(tests) == 0 {
		return CompiledRule{
			Input:  english,
			Status: StatusNeedsInfo,
			Kind:   "obligation",
			Reason: "run_gen requires a verified_by test (<package dir>.<TestName>)",
			Questions: []PlanQuestion{{
				ID:        "how.verified_by",
				Dimension: "how",
				Prompt:    "Which Test* verifies that the generated output of `" + cmd + "` is up to date?",
			}},
		}
	}
	yaml := fmt.Sprintf("obligations:\n  - kind: run_gen\n    command: %q\n    verified_by: %s", cmd, tests[0])
	return CompiledRule{Input: english, Status: StatusSettled, Kind: "obligation", VerifiedOnLive: true, SuggestedYAML: yaml, Reason: "lowered deterministic run_gen obligation"}
}

func compileCoChangeObligation(english string, paths []string) CompiledRule {
	if len(paths) == 0 {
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
	yaml := fmt.Sprintf("obligations:\n  - kind: co_change\n    when: %s\n    targets: [%s]\n    why: %q", when, strings.Join(paths, ", "), english)
	return CompiledRule{Input: english, Status: status, Kind: "obligation", VerifiedOnLive: status == StatusSettled, SuggestedYAML: yaml, Questions: qs, Reason: "lowered diff-triggered co_change obligation"}
}

func compileExtraTestsObligation(english string, paths []string) CompiledRule {
	var dirs []string
	for _, p := range paths {
		if !strings.HasSuffix(p, ".md") {
			dirs = append(dirs, p)
		}
	}
	if len(dirs) == 0 {
		return CompiledRule{
			Input:  english,
			Status: StatusNeedsInfo,
			Kind:   "obligation",
			Reason: "extra_tests requires at least one Go package directory",
			Questions: []PlanQuestion{{
				ID:        "where.extra_tests",
				Dimension: "where",
				Prompt:    "Which Go package directory's tests must run when this primitive changes?",
			}},
		}
	}
	yaml := fmt.Sprintf("obligations:\n  - kind: extra_tests\n    targets: [%s]\n    why: %q", strings.Join(dirs, ", "), english)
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
				add(preferDocHit(hits, prim))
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

func preferDocHit(hits []string, prim *Primitive) string {
	var docs []string
	for _, h := range hits {
		if strings.HasPrefix(h, "framework/docs/content/") {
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

func groundTestsFromSentence(english string, idx *SymbolIndex) []string {
	var out []string
	for _, m := range reCompTestName.FindAllStringSubmatch(english, -1) {
		if dirs := idx.Tests[m[1]]; len(dirs) == 1 {
			out = append(out, dirs[0]+"."+m[1])
		}
	}
	return out
}

func checkScopePaths(prim *Primitive, paths []string) []string {
	if len(paths) > 0 {
		return paths
	}
	if prim == nil {
		return nil
	}
	return refValues(prim.Code)
}

func formatInClause(paths []string) string {
	if len(paths) == 0 {
		return ""
	}
	return " in " + strings.Join(paths, ", ")
}

func normalizeCompiledCallees(raw string) []string {
	replaced := strings.ReplaceAll(raw, " or ", ",")
	var out []string
	for _, tok := range splitTrimmed(replaced, ",") {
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
	for _, m := range reWorkQualSym.FindAllStringSubmatch(english, -1) {
		if len(idx.Symbols[m[1]]) > 0 {
			tokens = appendUniqueSortedStr(tokens, regexp.QuoteMeta(m[1]))
		}
	}
	for _, m := range reWorkCamelSym.FindAllStringSubmatch(english, -1) {
		if len(idx.Symbols[m[1]]) > 0 {
			tokens = appendUniqueSortedStr(tokens, regexp.QuoteMeta(m[1]))
		}
	}
	whereLine := ""
	if len(tokens) > 0 {
		whereLine = fmt.Sprintf("  where: %q\n", strings.Join(tokens, "|"))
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
