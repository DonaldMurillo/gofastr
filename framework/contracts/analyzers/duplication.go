package analyzers

import (
	"fmt"
	"go/ast"
	"go/token"
	"hash/fnv"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

func init() {
	contracts.Register(&contracts.Analyzer{
		Name:  "duplication",
		Doc:   "Structural duplicate Go code block detector (GOFASTR2202).",
		Rules: []string{contracts.RuleDuplicateCode},
		Run:   runDuplication,
	})
}

func runDuplication(p *contracts.Pass) ([]contracts.Diagnostic, error) {
	rule, ok := contracts.LookupRule(contracts.RuleDuplicateCode)
	if !ok || p.Config == nil || !p.Config.Enabled(rule) || p.Config.Duplication.Tokens <= 0 {
		return nil, nil
	}
	threshold := p.Config.Duplication.Tokens
	files := qualitySourceFiles(p, rule, p.Config.Duplication.IncludeTests)
	if len(p.Config.Duplication.Command) > 0 {
		return runExternalQualityCommand(p, rule, p.Config.Duplication.Command, threshold, p.Config.Duplication.IncludeTests, files)
	}
	runs := collectDuplRuns(p, files, threshold)
	groups := findCloneGroups(runs, threshold)
	return cloneDiagnostics(p, groups), nil
}

type duplUnit struct {
	tags      []uint32
	nodes     int
	pos       token.Pos
	endPos    token.Pos
	startLine int
	endLine   int
}

type duplRun struct {
	file     string
	units    []duplUnit
	cumNodes []int
}

type duplWindow struct {
	runIdx int
	start  int
	end    int
}

type cloneSite struct {
	file      string
	pos       token.Pos
	endPos    token.Pos
	startLine int
	endLine   int
}

type cloneGroup struct {
	hash   uint64
	tags   []uint32
	tokens int
	sites  []cloneSite
}

func collectDuplRuns(p *contracts.Pass, files []contracts.SourceFile, threshold int) []duplRun {
	var runs []duplRun
	for _, f := range files {
		file, parsed := p.AST(f.Rel)
		if !parsed {
			continue
		}
		runs = appendFileDuplRuns(runs, p, f.Rel, file, threshold)
	}
	return runs
}

func appendFileDuplRuns(runs []duplRun, p *contracts.Pass, rel string, file *ast.File, threshold int) []duplRun {
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		if u := encodeFuncDecl(p, fn); u.nodes >= threshold {
			runs = append(runs, duplRun{file: rel, units: []duplUnit{u}, cumNodes: []int{0, u.nodes}})
		}
		runs = collectBlockRuns(runs, p, rel, fn.Body, threshold)
	}
	return runs
}

func collectBlockRuns(runs []duplRun, p *contracts.Pass, rel string, root ast.Node, threshold int) []duplRun {
	ast.Inspect(root, func(n ast.Node) bool {
		var stmts []ast.Stmt
		switch b := n.(type) {
		case *ast.BlockStmt:
			stmts = b.List
		case *ast.CaseClause:
			stmts = b.Body
		case *ast.CommClause:
			stmts = b.Body
		default:
			return true
		}
		if run, ok := buildStmtRun(p, rel, stmts, threshold); ok {
			runs = append(runs, run)
		}
		return true
	})
	return runs
}

func buildStmtRun(p *contracts.Pass, rel string, stmts []ast.Stmt, threshold int) (duplRun, bool) {
	if len(stmts) == 0 {
		return duplRun{}, false
	}
	units := make([]duplUnit, len(stmts))
	cum := make([]int, len(stmts)+1)
	for i, s := range stmts {
		u := encodeASTUnit(p, s)
		units[i] = u
		cum[i+1] = cum[i] + u.nodes
	}
	if cum[len(stmts)] < threshold {
		return duplRun{}, false
	}
	return duplRun{file: rel, units: units, cumNodes: cum}, true
}

func encodeFuncDecl(p *contracts.Pass, fn *ast.FuncDecl) duplUnit {
	var tags []uint32
	nodes := 0
	// Encode receiver, signature, and body without the function name so
	// structurally identical functions with different names still match.
	if fn.Recv != nil {
		tags, nodes = appendEncodedAST(tags, nodes, fn.Recv)
	}
	if fn.Type != nil {
		tags, nodes = appendEncodedAST(tags, nodes, fn.Type)
	}
	if fn.Body != nil {
		tags, nodes = appendEncodedAST(tags, nodes, fn.Body)
	}
	return duplUnit{
		tags:      tags,
		nodes:     nodes,
		pos:       fn.Pos(),
		endPos:    fn.End(),
		startLine: p.Position(fn.Pos()).Line,
		endLine:   p.Position(fn.End()).Line,
	}
}

func encodeASTUnit(p *contracts.Pass, node ast.Node) duplUnit {
	tags, nodes := appendEncodedAST(nil, 0, node)
	return duplUnit{
		tags:      tags,
		nodes:     nodes,
		pos:       node.Pos(),
		endPos:    node.End(),
		startLine: p.Position(node.Pos()).Line,
		endLine:   p.Position(node.End()).Line,
	}
}

const (
	tagPop uint32 = 1 + iota
	tagIdent
	tagFuncDecl
	tagBlockStmt
	tagIfStmt
	tagForStmt
	tagRangeStmt
	tagSwitchStmt
	tagTypeSwitchStmt
	tagSelectStmt
	tagCaseClause
	tagCommClause
	tagReturnStmt
	tagCallExpr
	tagSelectorExpr
	tagCompositeLit
	tagKeyValueExpr
	tagIndexExpr
	tagIndexListExpr
	tagSliceExpr
	tagTypeAssertExpr
	tagStarExpr
	tagFuncLit
	tagDeferStmt
	tagGoStmt
	tagSendStmt
	tagExprStmt
	tagDeclStmt
	tagLabeledStmt
	tagEmptyStmt
	tagField
	tagFieldList
	tagStructType
	tagInterfaceType
	tagMapType
	tagArrayType
	tagChanType
	tagFuncType
	tagEllipsis
	tagParenExpr
	tagValueSpec
	tagTypeSpec
	tagOther
	tagBasicLitBase uint32 = 1000
	tagBinaryBase   uint32 = 2000
	tagUnaryBase    uint32 = 3000
	tagAssignBase   uint32 = 4000
	tagIncDecBase   uint32 = 5000
	tagBranchBase   uint32 = 6000
	tagGenDeclBase  uint32 = 7000
)

func appendEncodedAST(tags []uint32, nodes int, root ast.Node) ([]uint32, int) {
	ast.Inspect(root, func(n ast.Node) bool {
		if n == nil {
			tags = append(tags, tagPop)
			return false
		}
		if _, isComment := n.(*ast.CommentGroup); isComment {
			return false
		}
		if _, isComment := n.(*ast.Comment); isComment {
			return false
		}
		tags = append(tags, astNodeTag(n))
		nodes++
		return true
	})
	return tags, nodes
}

func astNodeTag(n ast.Node) uint32 {
	switch x := n.(type) {
	case *ast.Ident:
		return tagIdent
	case *ast.BasicLit:
		return tagBasicLitBase + uint32(x.Kind)
	case *ast.BinaryExpr:
		return tagBinaryBase + uint32(x.Op)
	case *ast.UnaryExpr:
		return tagUnaryBase + uint32(x.Op)
	case *ast.AssignStmt:
		return tagAssignBase + uint32(x.Tok)
	case *ast.IncDecStmt:
		return tagIncDecBase + uint32(x.Tok)
	case *ast.BranchStmt:
		return tagBranchBase + uint32(x.Tok)
	case *ast.GenDecl:
		return tagGenDeclBase + uint32(x.Tok)
	case *ast.FuncDecl:
		return tagFuncDecl
	case *ast.BlockStmt:
		return tagBlockStmt
	case *ast.IfStmt:
		return tagIfStmt
	case *ast.ForStmt:
		return tagForStmt
	case *ast.RangeStmt:
		return tagRangeStmt
	case *ast.SwitchStmt:
		return tagSwitchStmt
	case *ast.TypeSwitchStmt:
		return tagTypeSwitchStmt
	case *ast.SelectStmt:
		return tagSelectStmt
	case *ast.CaseClause:
		return tagCaseClause
	case *ast.CommClause:
		return tagCommClause
	case *ast.ReturnStmt:
		return tagReturnStmt
	case *ast.CallExpr:
		return tagCallExpr
	case *ast.SelectorExpr:
		return tagSelectorExpr
	case *ast.CompositeLit:
		return tagCompositeLit
	case *ast.KeyValueExpr:
		return tagKeyValueExpr
	case *ast.IndexExpr:
		return tagIndexExpr
	case *ast.IndexListExpr:
		return tagIndexListExpr
	case *ast.SliceExpr:
		return tagSliceExpr
	case *ast.TypeAssertExpr:
		return tagTypeAssertExpr
	case *ast.StarExpr:
		return tagStarExpr
	case *ast.FuncLit:
		return tagFuncLit
	case *ast.DeferStmt:
		return tagDeferStmt
	case *ast.GoStmt:
		return tagGoStmt
	case *ast.SendStmt:
		return tagSendStmt
	case *ast.ExprStmt:
		return tagExprStmt
	case *ast.DeclStmt:
		return tagDeclStmt
	case *ast.LabeledStmt:
		return tagLabeledStmt
	case *ast.EmptyStmt:
		return tagEmptyStmt
	case *ast.Field:
		return tagField
	case *ast.FieldList:
		return tagFieldList
	case *ast.StructType:
		return tagStructType
	case *ast.InterfaceType:
		return tagInterfaceType
	case *ast.MapType:
		return tagMapType
	case *ast.ArrayType:
		return tagArrayType
	case *ast.ChanType:
		return tagChanType
	case *ast.FuncType:
		return tagFuncType
	case *ast.Ellipsis:
		return tagEllipsis
	case *ast.ParenExpr:
		return tagParenExpr
	case *ast.ValueSpec:
		return tagValueSpec
	case *ast.TypeSpec:
		return tagTypeSpec
	default:
		return tagOther
	}
}

const maxPivotComparisons = 32

func findCloneGroups(runs []duplRun, threshold int) []cloneGroup {
	buckets := indexMinimalWindows(runs, threshold)
	keys := make([]uint64, 0, len(buckets))
	capped := map[uint64]bool{}
	for h, b := range buckets {
		if len(b) >= 2 {
			keys = append(keys, h)
			if len(b) > maxPivotComparisons {
				capped[h] = true
			}
		}
	}
	slices.Sort(keys)
	groupsByHash := map[uint64][]*cloneGroup{}
	for _, h := range keys {
		recordBucketClones(runs, buckets[h], threshold, capped, groupsByHash)
	}
	return finalizeCloneGroups(groupsByHash)
}

func indexMinimalWindows(runs []duplRun, threshold int) map[uint64][]duplWindow {
	buckets := map[uint64][]duplWindow{}
	for ri, run := range runs {
		for start := 0; start < len(run.units); start++ {
			end := findMinEnd(run.cumNodes, start, threshold)
			if end < 0 {
				break
			}
			h := hashWindow(run.units[start:end])
			buckets[h] = append(buckets[h], duplWindow{runIdx: ri, start: start, end: end})
		}
	}
	return buckets
}

func findMinEnd(cumNodes []int, start, threshold int) int {
	base := cumNodes[start]
	for end := start + 1; end < len(cumNodes); end++ {
		if cumNodes[end]-base >= threshold {
			return end
		}
	}
	return -1
}

func hashWindow(units []duplUnit) uint64 {
	h := fnv.New64a()
	var buf [4]byte
	for _, u := range units {
		for _, tag := range u.tags {
			buf[0] = byte(tag)
			buf[1] = byte(tag >> 8)
			buf[2] = byte(tag >> 16)
			buf[3] = byte(tag >> 24)
			_, _ = h.Write(buf[:])
		}
		// Separator between sibling units so [a+b, c] != [a, b+c].
		_, _ = h.Write([]byte{0xff, 0xff, 0xff, 0xff})
	}
	return h.Sum64()
}

func recordBucketClones(runs []duplRun, bucket []duplWindow, threshold int, capped map[uint64]bool, groups map[uint64][]*cloneGroup) {
	for i := 0; i < len(bucket); i++ {
		a := bucket[i]
		matched := 0
		for j := i + 1; j < len(bucket) && matched < maxPivotComparisons; j++ {
			b := bucket[j]
			if !windowsEqual(runs, a, b) || sitesOverlap(windowSite(runs, a), windowSite(runs, b)) {
				continue
			}
			matched++
			if !isLeftMaximal(runs, a, b) && !priorBucketCapped(runs, a, threshold, capped) {
				continue
			}
			ea, eb := extendRight(runs, a, b)
			addClonePair(runs, ea, eb, groups)
		}
	}
}

func priorBucketCapped(runs []duplRun, w duplWindow, threshold int, capped map[uint64]bool) bool {
	if w.start == 0 || len(capped) == 0 {
		return false
	}
	run := runs[w.runIdx]
	end := findMinEnd(run.cumNodes, w.start-1, threshold)
	if end < 0 {
		return false
	}
	return capped[hashWindow(run.units[w.start-1:end])]
}

func windowsEqual(runs []duplRun, a, b duplWindow) bool {
	ua := runs[a.runIdx].units[a.start:a.end]
	ub := runs[b.runIdx].units[b.start:b.end]
	if len(ua) != len(ub) {
		return false
	}
	for i := range ua {
		if !slices.Equal(ua[i].tags, ub[i].tags) {
			return false
		}
	}
	return true
}

func isLeftMaximal(runs []duplRun, a, b duplWindow) bool {
	if a.start == 0 || b.start == 0 {
		return true
	}
	prevA := runs[a.runIdx].units[a.start-1]
	prevB := runs[b.runIdx].units[b.start-1]
	if !slices.Equal(prevA.tags, prevB.tags) {
		return true
	}
	extA := duplWindow{runIdx: a.runIdx, start: a.start - 1, end: a.end}
	extB := duplWindow{runIdx: b.runIdx, start: b.start - 1, end: b.end}
	return sitesOverlap(windowSite(runs, extA), windowSite(runs, extB))
}

func extendRight(runs []duplRun, a, b duplWindow) (duplWindow, duplWindow) {
	ra, rb := runs[a.runIdx], runs[b.runIdx]
	for a.end < len(ra.units) && b.end < len(rb.units) {
		if !slices.Equal(ra.units[a.end].tags, rb.units[b.end].tags) {
			break
		}
		nextA := duplWindow{runIdx: a.runIdx, start: a.start, end: a.end + 1}
		nextB := duplWindow{runIdx: b.runIdx, start: b.start, end: b.end + 1}
		if sitesOverlap(windowSite(runs, nextA), windowSite(runs, nextB)) {
			break
		}
		a, b = nextA, nextB
	}
	return a, b
}

func windowSite(runs []duplRun, w duplWindow) cloneSite {
	r := runs[w.runIdx]
	first := r.units[w.start]
	last := r.units[w.end-1]
	return cloneSite{
		file:      r.file,
		pos:       first.pos,
		endPos:    last.endPos,
		startLine: first.startLine,
		endLine:   last.endLine,
	}
}

func sitesOverlap(a, b cloneSite) bool {
	if a.file != b.file {
		return false
	}
	if a.pos.IsValid() && a.endPos.IsValid() && b.pos.IsValid() && b.endPos.IsValid() {
		return a.pos < b.endPos && b.pos < a.endPos
	}
	return a.startLine <= b.endLine && b.startLine <= a.endLine
}

func addClonePair(runs []duplRun, a, b duplWindow, groups map[uint64][]*cloneGroup) {
	units := runs[a.runIdx].units[a.start:a.end]
	h := hashWindow(units)
	tags := flattenWindowTags(units)
	tokens := runs[a.runIdx].cumNodes[a.end] - runs[a.runIdx].cumNodes[a.start]
	sa, sb := windowSite(runs, a), windowSite(runs, b)
	for _, g := range groups[h] {
		if slices.Equal(g.tags, tags) {
			addUniqueSite(g, sa)
			addUniqueSite(g, sb)
			return
		}
	}
	g := &cloneGroup{hash: h, tags: tags, tokens: tokens}
	addUniqueSite(g, sa)
	addUniqueSite(g, sb)
	groups[h] = append(groups[h], g)
}

func flattenWindowTags(units []duplUnit) []uint32 {
	total := 0
	for _, u := range units {
		total += len(u.tags) + 1
	}
	out := make([]uint32, 0, total)
	for _, u := range units {
		out = append(out, u.tags...)
		out = append(out, 0xffffffff)
	}
	return out
}

func addUniqueSite(g *cloneGroup, s cloneSite) {
	for _, existing := range g.sites {
		if existing.file == s.file && existing.startLine == s.startLine && existing.endLine == s.endLine && existing.pos == s.pos && existing.endPos == s.endPos {
			return
		}
	}
	g.sites = append(g.sites, s)
}

func finalizeCloneGroups(groupsByHash map[uint64][]*cloneGroup) []cloneGroup {
	hashes := make([]uint64, 0, len(groupsByHash))
	for h := range groupsByHash {
		hashes = append(hashes, h)
	}
	slices.Sort(hashes)
	var all []cloneGroup
	for _, h := range hashes {
		for _, g := range groupsByHash[h] {
			sortSites(g.sites)
			g.sites = dropOverlappingSites(g.sites)
			if len(g.sites) >= 2 {
				all = append(all, *g)
			}
		}
	}
	// Largest token count first so outer clones subsume nested inner clones.
	sort.Slice(all, func(i, j int) bool {
		if all[i].tokens != all[j].tokens {
			return all[i].tokens > all[j].tokens
		}
		return compareCloneGroup(all[i], all[j]) < 0
	})
	return dropSubsumedGroups(all)
}

func compareCloneGroup(a, b cloneGroup) int {
	n := min(len(a.sites), len(b.sites))
	for i := 0; i < n; i++ {
		if c := compareSite(a.sites[i], b.sites[i]); c != 0 {
			return c
		}
	}
	if len(a.sites) != len(b.sites) {
		return len(a.sites) - len(b.sites)
	}
	if a.hash < b.hash {
		return -1
	}
	if a.hash > b.hash {
		return 1
	}
	return 0
}

func sortSites(sites []cloneSite) {
	sort.Slice(sites, func(i, j int) bool { return compareSite(sites[i], sites[j]) < 0 })
}

func compareSite(a, b cloneSite) int {
	if a.file != b.file {
		return strings.Compare(a.file, b.file)
	}
	if a.startLine != b.startLine {
		return a.startLine - b.startLine
	}
	if a.endLine != b.endLine {
		return a.endLine - b.endLine
	}
	if a.pos != b.pos {
		return int(a.pos - b.pos)
	}
	return int(a.endPos - b.endPos)
}

func dropOverlappingSites(sorted []cloneSite) []cloneSite {
	var out []cloneSite
	for _, s := range sorted {
		if len(out) > 0 && sitesOverlap(out[len(out)-1], s) {
			continue
		}
		out = append(out, s)
	}
	return out
}

func dropSubsumedGroups(sorted []cloneGroup) []cloneGroup {
	var kept []cloneGroup
	for _, cand := range sorted {
		if isGroupSubsumed(cand, kept) {
			continue
		}
		kept = append(kept, cand)
	}
	sort.Slice(kept, func(i, j int) bool {
		return compareCloneGroup(kept[i], kept[j]) < 0
	})
	return kept
}

func isGroupSubsumed(cand cloneGroup, kept []cloneGroup) bool {
	for _, outer := range kept {
		if allSitesContained(cand.sites, outer.sites) {
			return true
		}
	}
	return false
}

func allSitesContained(inner, outer []cloneSite) bool {
	for _, s := range inner {
		if !siteContainedInAny(s, outer) {
			return false
		}
	}
	return true
}

func siteContainedInAny(s cloneSite, list []cloneSite) bool {
	for _, o := range list {
		if s.file != o.file {
			continue
		}
		if s.pos.IsValid() && s.endPos.IsValid() && o.pos.IsValid() && o.endPos.IsValid() {
			if s.pos >= o.pos && s.endPos <= o.endPos {
				return true
			}
			continue
		}
		if s.startLine >= o.startLine && s.endLine <= o.endLine {
			return true
		}
	}
	return false
}

func cloneDiagnostics(p *contracts.Pass, groups []cloneGroup) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, g := range groups {
		for i, site := range g.sites {
			others := otherSiteLabels(g.sites, i)
			msg := fmt.Sprintf("duplicate code block (%d AST tokens, lines %d-%d) matches %s",
				g.tokens, site.startLine, site.endLine, formatPeerSummary(others))
			d := diag(p, contracts.RuleDuplicateCode, site.file, site.pos, msg)
			d.Evidence = map[string]string{
				"tokens":  strconv.Itoa(g.tokens),
				"lines":   fmt.Sprintf("%d-%d", site.startLine, site.endLine),
				"matches": strings.Join(others, ", "),
			}
			out = append(out, d)
		}
	}
	return out
}

func otherSiteLabels(sites []cloneSite, selfIdx int) []string {
	out := make([]string, 0, len(sites)-1)
	for i, s := range sites {
		if i == selfIdx {
			continue
		}
		out = append(out, fmt.Sprintf("%s:%d-%d", s.file, s.startLine, s.endLine))
	}
	return out
}

func formatPeerSummary(others []string) string {
	if len(others) == 1 {
		return others[0]
	}
	return fmt.Sprintf("%s (+%d other)", others[0], len(others)-1)
}
