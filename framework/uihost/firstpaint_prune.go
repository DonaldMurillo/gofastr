package uihost

import (
	"bytes"
	_ "embed"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
)

//go:embed fullbundle.js
var fullBundleJS string

var _ = registry.RegisterBehavior("fullbundle", fullBundleJS, registry.Markers("[data-cui-bundle-href]"))

const subsetPrefix = "fui-"

type subsetKey struct {
	bundleKey
	present string
}

func buildDroppableIndex(droppable []string, behavior map[string]struct{}) (map[string]int, []byte) {
	if len(droppable) == 0 {
		return nil, nil
	}
	idx := make(map[string]int, len(droppable))
	mask := make([]byte, len(droppable))
	for i, t := range droppable {
		idx[t] = i
		if _, ok := behavior[t]; ok {
			mask[i] = '1'
		} else {
			mask[i] = '0'
		}
	}
	return idx, mask
}

func (ds *UIHost) subsetBlockFor(b bundleBlock, wantsPrecomp bool, markup ...string) (bundleBlock, bool) {
	if len(b.droppable) == 0 || b.fullURL == "" {
		return bundleBlock{}, false
	}
	present := make([]byte, len(b.droppable))
	if len(b.behaviorMask) == len(present) {
		copy(present, b.behaviorMask)
	} else {
		for i := range present {
			present[i] = '0'
		}
	}
	for _, m := range markup {
		markClassTokens(m, b.droppableIdx, present)
	}
	missing := false
	for _, c := range present {
		if c == '0' {
			missing = true
			break
		}
	}
	if !missing {
		return bundleBlock{}, false
	}
	key := subsetKey{bundleKey: b.key, present: string(present)}
	out := ds.firstPaint.blocks().getWith(key, wantsPrecomp, func() bundleBlock {
		return ds.buildSubsetBlockWith(b, present, wantsPrecomp)
	})
	return out, out.ok
}

func markClassTokens(s string, idx map[string]int, present []byte) {
	for {
		i := strings.Index(s, subsetPrefix)
		if i < 0 {
			return
		}
		j := i + len(subsetPrefix)
		for j < len(s) && isClassByte(s[j]) {
			j++
		}
		if pos, ok := idx[s[i:j]]; ok {
			present[pos] = '1'
		}
		s = s[j:]
	}
}

const (
	ruleAlwaysKeep uint8 = 1 << iota
	ruleKeepEmpty
	ruleIsGroup
)

type cssRuleNode struct {
	start, end  uint32
	branchStart uint32
	branchCount uint32
	childStart  uint32
	childCount  uint32
	flags       uint8
}

type pruneBranch struct {
	maskStart uint32
	maskCount uint32
}

type pruneWordMask struct {
	bits uint64
	word uint32
}

type cssPrunePlan struct {
	css       string
	droppable []string
	words     int
	rootStart uint32
	rootCount uint32
	nodes     []cssRuleNode
	branches  []pruneBranch
	masks     []pruneWordMask
}

func compileCSSPrunePlan(css string) *cssPrunePlan {
	p := &cssPrunePlan{css: css}
	idx := map[string]int{}
	var roots []cssRuleNode
	end, ok := p.parseBlock(0, idx, &roots)
	if !ok || end != len(css) {
		return nil
	}
	p.rootStart = uint32(len(p.nodes))
	p.rootCount = uint32(len(roots))
	p.nodes = append(p.nodes, roots...)
	p.words = (len(p.droppable) + 63) / 64
	p.nodes = compactSlice(p.nodes)
	p.branches = compactSlice(p.branches)
	p.masks = compactSlice(p.masks)
	return p
}

func compactSlice[T any](s []T) []T {
	if len(s) == 0 {
		return nil
	}
	if cap(s)-len(s) > len(s)/4 {
		out := make([]T, len(s))
		copy(out, s)
		return out
	}
	return s
}

func (p *cssPrunePlan) parseBlock(i int, idx map[string]int, out *[]cssRuleNode) (int, bool) {
	css := p.css
	for {
		i = skipSpaceAndComments(css, i)
		if i >= len(css) || css[i] == '}' {
			return i, true
		}
		start := i
		j, ok := scanPrelude(css, i)
		if !ok {
			return 0, false
		}
		if css[j] == ';' {
			*out = append(*out, cssRuleNode{start: uint32(start), end: uint32(j + 1), flags: ruleAlwaysKeep})
			i = j + 1
			continue
		}
		if j == start {
			return 0, false
		}
		node, next, ok := p.parseRule(start, j, idx)
		if !ok {
			return 0, false
		}
		*out = append(*out, node)
		i = next
	}
}

func (p *cssPrunePlan) parseRule(start, j int, idx map[string]int) (cssRuleNode, int, bool) {
	css := p.css
	prelude := css[start:j]
	closePos, ok := matchBrace(css, j)
	if !ok {
		return cssRuleNode{}, 0, false
	}
	if prelude[0] == '@' {
		name := prelude
		if k := strings.IndexAny(name, " \t\n\r\f({"); k >= 0 {
			name = name[:k]
		}
		if !groupAtRules[strings.ToLower(name)] {
			return cssRuleNode{start: uint32(start), end: uint32(closePos + 1), flags: ruleAlwaysKeep}, closePos + 1, true
		}
		var children []cssRuleNode
		end, ok := p.parseBlock(j+1, idx, &children)
		if !ok || end != closePos {
			return cssRuleNode{}, 0, false
		}
		childStart := uint32(len(p.nodes))
		p.nodes = append(p.nodes, children...)
		flags := ruleIsGroup
		if strings.EqualFold(name, "@layer") {
			flags |= ruleKeepEmpty
		}
		return cssRuleNode{
			start:      uint32(start),
			end:        uint32(j),
			childStart: childStart,
			childCount: uint32(len(children)),
			flags:      flags,
		}, closePos + 1, true
	}
	brStart, brCount, alwaysKeep := p.compileSelector(prelude, idx)
	var flags uint8
	if alwaysKeep {
		flags = ruleAlwaysKeep
	}
	return cssRuleNode{
		start:       uint32(start),
		end:         uint32(closePos + 1),
		branchStart: brStart,
		branchCount: brCount,
		flags:       flags,
	}, closePos + 1, true
}

func (p *cssPrunePlan) compileSelector(sel string, idx map[string]int) (uint32, uint32, bool) {
	var rawBranches [][]string
	var cur []string
	depth := 0
	for i := 0; i < len(sel); i++ {
		next, tok, kind := stepSelectorToken(sel, i, &depth)
		switch kind {
		case selKeepRule:
			return 0, 0, true
		case selComma:
			if len(cur) == 0 {
				return 0, 0, true
			}
			rawBranches = append(rawBranches, cur)
			cur = nil
		case selClass:
			cur = append(cur, tok)
		}
		i = next
	}
	if len(cur) == 0 {
		return 0, 0, true
	}
	rawBranches = append(rawBranches, cur)
	brStart := uint32(len(p.branches))
	for _, toks := range rawBranches {
		mStart := uint32(len(p.masks))
		for _, tok := range toks {
			bit := classIndex(tok, idx, &p.droppable)
			p.addMaskBit(mStart, uint32(bit/64), uint64(1)<<uint(bit%64))
		}
		p.branches = append(p.branches, pruneBranch{
			maskStart: mStart,
			maskCount: uint32(len(p.masks)) - mStart,
		})
	}
	return brStart, uint32(len(rawBranches)), false
}

func (p *cssPrunePlan) addMaskBit(mStart, word uint32, bit uint64) {
	for i := int(mStart); i < len(p.masks); i++ {
		if p.masks[i].word == word {
			p.masks[i].bits |= bit
			return
		}
	}
	p.masks = append(p.masks, pruneWordMask{bits: bit, word: word})
}

const (
	selSkip = iota
	selKeepRule
	selComma
	selClass
)

func stepSelectorToken(sel string, i int, depth *int) (int, string, int) {
	switch sel[i] {
	case '\\':
		return i, "", selKeepRule
	case '"', '\'':
		return skipString(sel, i) - 1, "", selSkip
	case '/':
		if i+1 < len(sel) && sel[i+1] == '*' {
			return skipSpaceAndComments(sel, i) - 1, "", selSkip
		}
	case '(', '[':
		*depth++
	case ')', ']':
		*depth--
	case ',':
		if *depth == 0 {
			return i, "", selComma
		}
	case '.':
		if *depth == 0 && strings.HasPrefix(sel[i+1:], subsetPrefix) {
			end, conservative := scanSelectorClassToken(sel, i+1)
			if conservative {
				return i, "", selKeepRule
			}
			return end - 1, sel[i+1 : end], selClass
		}
	}
	return i, "", selSkip
}

func scanSelectorClassToken(sel string, start int) (int, bool) {
	j := start + len(subsetPrefix)
	for j < len(sel) && isClassByte(sel[j]) {
		j++
	}
	if j < len(sel) && (sel[j] == '\\' || sel[j] >= 0x80) {
		return j, true
	}
	return j, false
}

func classIndex(tok string, idx map[string]int, droppable *[]string) int {
	if pos, ok := idx[tok]; ok {
		return pos
	}
	pos := len(*droppable)
	idx[tok] = pos
	*droppable = append(*droppable, tok)
	return pos
}

func (p *cssPrunePlan) prune(present []byte) string {
	var stack [8]uint64
	var mask []uint64
	if p.words <= len(stack) {
		mask = stack[:p.words]
	} else {
		mask = make([]uint64, p.words)
	}
	for i, c := range present {
		if c == '1' && i < len(p.droppable) {
			mask[i/64] |= 1 << uint(i%64)
		}
	}
	var out bytes.Buffer
	p.evalNodes(p.rootStart, p.rootCount, mask, &out)
	return out.String()
}

func (p *cssPrunePlan) evalNodes(start, count uint32, mask []uint64, out *bytes.Buffer) {
	for i := start; i < start+count; i++ {
		n := &p.nodes[i]
		if n.flags&ruleAlwaysKeep != 0 {
			out.WriteString(p.css[n.start:n.end])
			continue
		}
		if n.flags&ruleIsGroup != 0 {
			mark := out.Len()
			out.WriteString(p.css[n.start:n.end])
			out.WriteByte('{')
			bodyStart := out.Len()
			p.evalNodes(n.childStart, n.childCount, mask, out)
			if out.Len() > bodyStart || n.flags&ruleKeepEmpty != 0 {
				out.WriteByte('}')
			} else {
				out.Truncate(mark)
			}
			continue
		}
		if p.branchesMatch(n.branchStart, n.branchCount, mask) {
			out.WriteString(p.css[n.start:n.end])
		}
	}
}

func (p *cssPrunePlan) branchesMatch(start, count uint32, mask []uint64) bool {
	for i := start; i < start+count; i++ {
		br := p.branches[i]
		matched := true
		for j := br.maskStart; j < br.maskStart+br.maskCount; j++ {
			m := p.masks[j]
			if mask[m.word]&m.bits != m.bits {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

func (ds *UIHost) buildSubsetBlock(b bundleBlock, present []byte) bundleBlock {
	return ds.buildSubsetBlockWith(b, present, true)
}

func (ds *UIHost) buildSubsetBlockWith(b bundleBlock, present []byte, wantsPrecomp bool) bundleBlock {
	out := bundleBlock{names: b.names, key: b.key, href: b.fullURL}
	if b.prunePlan == nil {
		return out
	}
	css := b.prunePlan.prune(present)
	out.inlineBlock, out.ok = newInlineBlock(css)
	if !out.ok {
		return bundleBlock{}
	}
	out.fitsHead = ds.fullInlineHeadFits(&out.inlineBlock)
	if !out.fitsHead {
		scheme, ok := colorSchemeBlock()
		if !ok {
			return bundleBlock{}
		}
		if len(out.body)+len(scheme.body)+gzipWorstOverhead > firstPaintBudget &&
			out.gzSize()+colorSchemeGZ(scheme) > firstPaintBudget {
			return bundleBlock{}
		}
	}
	tag, body := buildCompStyleTag(out.names, out.href, out.body)
	out.prepareStyle(tag, body, wantsPrecomp)
	return out
}

func (ds *UIHost) behaviorClassTokens() map[string]struct{} {
	c := &ds.firstPaint
	c.behaviorOnce.Do(func() {
		c.behaviorTokens = map[string]struct{}{}
		for _, e := range registry.Behaviors() {
			for t := range classTokens(e.Source, nil) {
				c.behaviorTokens[t] = struct{}{}
			}
		}
	})
	return c.behaviorTokens
}

func classTokens(s string, seed map[string]struct{}) map[string]struct{} {
	out := make(map[string]struct{}, len(seed)+64)
	for t := range seed {
		out[t] = struct{}{}
	}
	for {
		i := strings.Index(s, subsetPrefix)
		if i < 0 {
			return out
		}
		j := i + len(subsetPrefix)
		for j < len(s) && isClassByte(s[j]) {
			j++
		}
		out[s[i:j]] = struct{}{}
		s = s[j:]
	}
}

func isClassByte(c byte) bool {
	return c == '-' || c == '_' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}

func droppableClasses(css string) []string {
	plan := compileCSSPrunePlan(css)
	if plan == nil {
		return nil
	}
	return plan.droppable
}

var groupAtRules = map[string]bool{
	"@media": true, "@supports": true, "@container": true, "@layer": true, "@scope": true,
}

func pruneCSS(css string, has func(string) bool) (string, bool) {
	plan := compileCSSPrunePlan(css)
	if plan == nil {
		return "", false
	}
	present := make([]byte, len(plan.droppable))
	for i, cls := range plan.droppable {
		if has(cls) {
			present[i] = '1'
		} else {
			present[i] = '0'
		}
	}
	return plan.prune(present), true
}

func scanPrelude(css string, i int) (int, bool) {
	for i < len(css) {
		switch css[i] {
		case '{', ';':
			return i, true
		case '}':
			return 0, false
		case 'u', 'U':
			i = max(urlEnd(css, i), i+1)
		case '\\':
			i += 2
		case '"', '\'':
			i = skipString(css, i)
		case '/':
			if i+1 < len(css) && css[i+1] == '*' {
				i = skipSpaceAndComments(css, i)
			} else {
				i++
			}
		default:
			i++
		}
	}
	return 0, false
}

func matchBrace(css string, open int) (int, bool) { return matchPair(css, open, '{', '}') }

func matchPair(css string, open int, opener, closer byte) (int, bool) {
	depth := 0
	for i := open; i < len(css); {
		switch css[i] {
		case opener:
			depth++
			i++
		case closer:
			depth--
			if depth == 0 {
				return i, true
			}
			i++
		case 'u', 'U':
			i = max(urlEnd(css, i), i+1)
		case '\\':
			i += 2
		case '"', '\'':
			i = skipString(css, i)
		case '/':
			if i+1 < len(css) && css[i+1] == '*' {
				i = skipSpaceAndComments(css, i)
			} else {
				i++
			}
		default:
			i++
		}
	}
	return 0, false
}

func urlEnd(s string, i int) int {
	if len(s)-i < 4 || !strings.EqualFold(s[i:i+4], "url(") || i > 0 && isClassByte(s[i-1]) {
		return i
	}
	j := skipSpaceAndComments(s, i+4)
	if j < len(s) && (s[j] == '"' || s[j] == '\'') {
		return i
	}
	for j = i + 4; j < len(s); j++ {
		switch s[j] {
		case '\\':
			j++
		case ')':
			return j + 1
		}
	}
	return len(s)
}

func skipString(s string, i int) int {
	q := s[i]
	for i++; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case q:
			return i + 1
		}
	}
	return len(s)
}

func skipSpaceAndComments(s string, i int) int {
	for i < len(s) {
		switch {
		case s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r' || s[i] == '\f':
			i++
		case strings.HasPrefix(s[i:], "/*"):
			k := strings.Index(s[i+2:], "*/")
			if k < 0 {
				return len(s)
			}
			i += k + 4
		default:
			return i
		}
	}
	return i
}
