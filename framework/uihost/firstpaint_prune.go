package uihost

import (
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

func (ds *UIHost) subsetBlockFor(b bundleBlock, markup ...string) (bundleBlock, bool) {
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
	c := &ds.firstPaint
	if v, ok := c.subsets.Load(key); ok {
		blk := v.(bundleBlock)
		return blk, blk.ok
	}
	out := ds.buildSubsetBlock(b, present)
	if c.nSubsets.Load() < maxCachedBundles {
		if _, loaded := c.subsets.LoadOrStore(key, out); !loaded {
			c.nSubsets.Add(1)
		}
	}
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

type cssRuleNode struct {
	alwaysKeep bool
	keepEmpty  bool
	prelude    string
	raw        string
	branches   [][]uint64 // each branch is a bitset of required droppable class bits
	children   []cssRuleNode
}

type cssPrunePlan struct {
	droppable []string
	words     int
	roots     []cssRuleNode
}

func compileCSSPrunePlan(css string) *cssPrunePlan {
	idx := map[string]int{}
	var droppable []string
	var roots []cssRuleNode
	end, ok := parsePruneBlock(css, 0, idx, &droppable, &roots)
	if !ok || end != len(css) {
		return nil
	}
	words := (len(droppable) + 63) / 64
	finalizePlanBitsets(roots, words)
	return &cssPrunePlan{droppable: droppable, words: words, roots: roots}
}

func finalizePlanBitsets(nodes []cssRuleNode, words int) {
	for i := range nodes {
		if len(nodes[i].children) > 0 {
			finalizePlanBitsets(nodes[i].children, words)
			continue
		}
		for j, br := range nodes[i].branches {
			if len(br) < words {
				padded := make([]uint64, words)
				copy(padded, br)
				nodes[i].branches[j] = padded
			}
		}
	}
}

func parsePruneBlock(css string, i int, idx map[string]int, droppable *[]string, out *[]cssRuleNode) (int, bool) {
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
			*out = append(*out, cssRuleNode{alwaysKeep: true, raw: css[start : j+1]})
			i = j + 1
			continue
		}
		if j == start {
			return 0, false
		}
		node, next, ok := parsePruneRule(css, start, j, idx, droppable)
		if !ok {
			return 0, false
		}
		*out = append(*out, node)
		i = next
	}
}

func parsePruneRule(css string, start, j int, idx map[string]int, droppable *[]string) (cssRuleNode, int, bool) {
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
			return cssRuleNode{alwaysKeep: true, raw: css[start : closePos+1]}, closePos + 1, true
		}
		var children []cssRuleNode
		end, ok := parsePruneBlock(css, j+1, idx, droppable, &children)
		if !ok || end != closePos {
			return cssRuleNode{}, 0, false
		}
		return cssRuleNode{
			prelude:   prelude,
			keepEmpty: strings.EqualFold(name, "@layer"),
			children:  children,
		}, closePos + 1, true
	}
	branches, alwaysKeep := compileSelectorBitsets(prelude, idx, droppable)
	return cssRuleNode{
		alwaysKeep: alwaysKeep,
		raw:        css[start : closePos+1],
		branches:   branches,
	}, closePos + 1, true
}

func compileSelectorBitsets(sel string, idx map[string]int, droppable *[]string) ([][]uint64, bool) {
	var rawBranches [][]string
	var cur []string
	depth := 0
	for i := 0; i < len(sel); i++ {
		next, tok, kind := stepSelectorToken(sel, i, &depth)
		switch kind {
		case selKeepRule:
			return nil, true
		case selComma:
			if len(cur) == 0 {
				return nil, true
			}
			rawBranches = append(rawBranches, cur)
			cur = nil
		case selClass:
			cur = append(cur, tok)
		}
		i = next
	}
	if len(cur) == 0 {
		return nil, true
	}
	rawBranches = append(rawBranches, cur)
	branches := make([][]uint64, len(rawBranches))
	for b, toks := range rawBranches {
		var mask []uint64
		for _, tok := range toks {
			mask = setClassBit(mask, classIndex(tok, idx, droppable))
		}
		branches[b] = mask
	}
	return branches, false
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

func setClassBit(words []uint64, bit int) []uint64 {
	w := bit / 64
	if w >= len(words) {
		grown := make([]uint64, w+1)
		copy(grown, words)
		words = grown
	}
	words[w] |= 1 << uint(bit%64)
	return words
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
	var out strings.Builder
	evalPruneNodes(p.roots, mask, &out)
	return out.String()
}

func evalPruneNodes(nodes []cssRuleNode, mask []uint64, out *strings.Builder) {
	for i := range nodes {
		n := &nodes[i]
		if n.alwaysKeep {
			out.WriteString(n.raw)
			continue
		}
		if n.prelude != "" {
			var inner strings.Builder
			evalPruneNodes(n.children, mask, &inner)
			if inner.Len() > 0 || n.keepEmpty {
				out.WriteString(n.prelude)
				out.WriteByte('{')
				out.WriteString(inner.String())
				out.WriteByte('}')
			}
			continue
		}
		if selectorBitsetsMatch(n.branches, mask) {
			out.WriteString(n.raw)
		}
	}
}

func selectorBitsetsMatch(branches [][]uint64, mask []uint64) bool {
	for _, br := range branches {
		matched := true
		for w, need := range br {
			if mask[w]&need != need {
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
	out := bundleBlock{names: b.names, key: b.key, href: b.fullURL}
	if b.prunePlan == nil {
		return out
	}
	css := b.prunePlan.prune(present)
	out.inlineBlock, out.ok = newInlineBlock(css)
	if out.ok {
		out.inlineBlock.tagHTML = buildCompStyleTag(out.names, out.href, out.inlineBlock.body)
		out.inlineBlock.tagFlate, out.inlineBlock.tagCRC = deflateSyncBlock(out.inlineBlock.tagHTML)
	}
	out.fitsHead = out.ok && ds.fullInlineHeadFits(out.inlineBlock)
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
	seen := map[string]struct{}{}
	var out []string
	if _, ok := pruneCSS(css, func(t string) bool {
		if _, dup := seen[t]; !dup {
			seen[t] = struct{}{}
			out = append(out, t)
		}
		return false
	}); !ok {
		return nil
	}
	return out
}

var groupAtRules = map[string]bool{
	"@media": true, "@supports": true, "@container": true, "@layer": true, "@scope": true,
}

func pruneCSS(css string, has func(string) bool) (string, bool) {
	var b strings.Builder
	end, ok := pruneBlock(css, 0, has, &b)
	if !ok || end != len(css) {
		return "", false
	}
	return b.String(), true
}

func pruneBlock(css string, i int, has func(string) bool, out *strings.Builder) (int, bool) {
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
		if css[j] == ';' { // a statement: @import, @layer a, b;
			out.WriteString(css[start : j+1])
			i = j + 1
			continue
		}
		if j == start {
			return 0, false
		}
		prelude := css[start:j]
		close, ok := matchBrace(css, j)
		if !ok {
			return 0, false
		}
		if prelude[0] == '@' {
			name := prelude
			if k := strings.IndexAny(name, " \t\n\r\f({"); k >= 0 {
				name = name[:k]
			}
			if groupAtRules[strings.ToLower(name)] {
				var inner strings.Builder
				end, ok := pruneBlock(css, j+1, has, &inner)
				if !ok || end != close {
					return 0, false
				}
				if inner.Len() > 0 || strings.EqualFold(name, "@layer") {
					out.WriteString(prelude)
					out.WriteByte('{')
					out.WriteString(inner.String())
					out.WriteByte('}')
				}
			} else {
				out.WriteString(css[start : close+1])
			}
		} else if selectorMayMatch(prelude, has) {
			out.WriteString(css[start : close+1])
		}
		i = close + 1
	}
}

func selectorMayMatch(sel string, has func(string) bool) bool {
	depth, alive := 0, true
	for i := 0; i < len(sel); i++ {
		switch c := sel[i]; c {
		case '\\':
			return true
		case '"', '\'':
			i = skipString(sel, i) - 1
		case '/':
			if i+1 < len(sel) && sel[i+1] == '*' {
				i = skipSpaceAndComments(sel, i) - 1
			}
		case '(', '[':
			depth++
		case ')', ']':
			depth--
		case ',':
			if depth == 0 {
				if alive {
					return true
				}
				alive = true
			}
		case '.':
			if depth > 0 || !strings.HasPrefix(sel[i+1:], subsetPrefix) {
				continue
			}
			j := i + 1 + len(subsetPrefix)
			for j < len(sel) && isClassByte(sel[j]) {
				j++
			}
			if j < len(sel) && (sel[j] == '\\' || sel[j] >= 0x80) {
				return true
			}
			if !has(sel[i+1 : j]) {
				alive = false
			}
			i = j - 1
		}
	}
	return alive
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

func matchBrace(css string, open int) (int, bool) {
	depth := 0
	for i := open; i < len(css); {
		switch css[i] {
		case '{':
			depth++
			i++
		case '}':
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
