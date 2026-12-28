package primitives

import (
	"slices"
	"strings"
	"unicode"
)

// AboutResult answers a query about a type of work: the governing north stars,
// the existing primitives already built for that work, and relevant accepted
// decisions from those primitives.
type AboutResult struct {
	Query      string
	NorthStars []AboutNorthStar
	Primitives []AboutPrimitive
	Decisions  []AboutDecision
}

type AboutNorthStar struct {
	NorthStar *NorthStar
	Score     int
}

type AboutPrimitive struct {
	Primitive *Primitive
	Score     int
}

type AboutDecision struct {
	Primitive *Primitive
	Decision  Decision
	Score     int
}

var aboutStopWords = map[string]bool{
	"a": true, "an": true, "the": true, "to": true, "for": true,
	"of": true, "in": true, "on": true, "at": true, "by": true,
	"or": true, "and": true, "is": true, "are": true, "be": true,
	"how": true, "we": true, "do": true, "does": true, "with": true,
	"about": true, "what": true, "when": true, "where": true, "want": true,
	"work": true, "new": true, "add": true, "adding": true, "build": true,
	"building": true, "write": true, "writing": true, "make": true,
	"create": true, "change": true, "changing": true, "i": true, "my": true,
}

// About searches north stars, primitives, and accepted decisions for a type of work.
func (c *Registry) About(query string) AboutResult {
	tokens := aboutTokens(query)
	phrase := strings.ToLower(strings.TrimSpace(query))
	res := AboutResult{Query: query}
	if len(tokens) == 0 {
		return res
	}
	res.NorthStars = c.matchNorthStars(phrase, tokens)
	res.Primitives = c.matchPrimitives(tokens, res.NorthStars)
	res.Decisions = c.matchDecisions(tokens, res.Primitives)
	return res
}

func aboutTokens(s string) []string {
	var raw []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			raw = append(raw, cur.String())
			cur.Reset()
		}
	}
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return filterAboutTokens(raw)
}

func filterAboutTokens(raw []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, tok := range raw {
		if len(tok) < 2 || aboutStopWords[tok] || seen[tok] {
			continue
		}
		seen[tok] = true
		out = append(out, tok)
	}
	return out
}

func tokenMatchScore(text string, tokens []string, weight int) int {
	words := textWordSet(text)
	lower := strings.ToLower(text)
	score := 0
	for _, tok := range tokens {
		if words[tok] {
			score += weight
		} else if len(tok) >= 4 && strings.Contains(lower, tok) {
			score += max(1, weight/2)
		}
	}
	return score
}

func textWordSet(s string) map[string]bool {
	words := map[string]bool{}
	var cur strings.Builder
	flush := func() {
		if cur.Len() >= 2 {
			words[cur.String()] = true
		}
		cur.Reset()
	}
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return words
}

func (c *Registry) matchNorthStars(phrase string, tokens []string) []AboutNorthStar {
	var out []AboutNorthStar
	for _, ns := range c.NorthStars {
		score := scoreNorthStar(ns, phrase, tokens)
		if score > 0 {
			out = append(out, AboutNorthStar{NorthStar: ns, Score: score})
		}
	}
	slices.SortFunc(out, func(a, b AboutNorthStar) int {
		if a.Score != b.Score {
			return b.Score - a.Score
		}
		return strings.Compare(a.NorthStar.ID, b.NorthStar.ID)
	})
	if len(out) > 3 {
		out = out[:3]
	}
	if len(out) > 1 {
		floor := out[0].Score * 35 / 100
		kept := out[:1]
		for _, m := range out[1:] {
			if m.Score >= floor {
				kept = append(kept, m)
			}
		}
		out = kept
	}
	return out
}

func scoreNorthStar(ns *NorthStar, phrase string, tokens []string) int {
	score := 0
	if phrase == ns.ID || slices.Contains(tokens, ns.ID) {
		score += 100
	}
	score += scoreNorthStarWhen(ns.When, phrase, tokens)
	score += tokenMatchScore(ns.Summary, tokens, 14)
	score += scoreNorthStarCovers(ns.Covers, tokens)
	for _, d := range ns.Decisions {
		if d.Status == StatusSuperseded {
			continue
		}
		score += tokenMatchScore(d.ID+" "+d.Decision, tokens, 6)
	}
	for _, inv := range ns.Invariants {
		score += tokenMatchScore(inv.ID+" "+inv.Rule, tokens, 4)
	}
	return score
}

func scoreNorthStarWhen(when []Ref, phrase string, tokens []string) int {
	score := 0
	for _, ref := range when {
		lower := strings.ToLower(ref.Value)
		if phrase != "" && strings.Contains(lower, phrase) {
			score += 35
		}
		score += tokenMatchScore(lower, tokens, 24)
	}
	return score
}

func scoreNorthStarCovers(covers []Ref, tokens []string) int {
	score := 0
	for _, ref := range covers {
		score += tokenMatchScore(ref.Value, tokens, 16)
	}
	return score
}

func (c *Registry) matchPrimitives(tokens []string, northStars []AboutNorthStar) []AboutPrimitive {
	var out []AboutPrimitive
	for _, p := range c.Primitives {
		score := scorePrimitive(p, tokens, northStars)
		if score > 0 {
			out = append(out, AboutPrimitive{Primitive: p, Score: score})
		}
	}
	if len(out) == 0 && len(northStars) > 0 {
		out = fallbackCoveredPrimitives(c, northStars[0].NorthStar)
	}
	slices.SortFunc(out, func(a, b AboutPrimitive) int {
		if a.Score != b.Score {
			return b.Score - a.Score
		}
		return strings.Compare(a.Primitive.ID, b.Primitive.ID)
	})
	if len(out) > 12 {
		out = out[:12]
	}
	return out
}

func scorePrimitive(p *Primitive, tokens []string, northStars []AboutNorthStar) int {
	score := tokenMatchScore(p.ID, tokens, 24)
	score += tokenMatchScore(p.Summary, tokens, 14)
	for _, ref := range p.Code {
		score += tokenMatchScore(ref.Value, tokens, 6)
	}
	score += scorePrimitiveDecisions(p.Decisions, tokens)
	directTop := len(northStars) > 0 && directCover(northStars[0].NorthStar, p.ID)
	if score == 0 && !directTop {
		return 0
	}
	if directTop {
		score += 22
	} else if coveredByAny(p.ID, northStars) {
		score += 8
	}
	if depth(p.ID) == 1 {
		score += 12
	}
	return score
}

func directCover(ns *NorthStar, primID string) bool {
	for _, ref := range ns.Covers {
		if ref.Value == primID {
			return true
		}
	}
	return false
}

func scorePrimitiveDecisions(decisions []Decision, tokens []string) int {
	score := 0
	for _, d := range decisions {
		if d.Status == StatusSuperseded {
			continue
		}
		score += tokenMatchScore(d.ID+" "+d.Decision, tokens, 4)
	}
	return min(score, 20)
}

func coveredByAny(primID string, northStars []AboutNorthStar) bool {
	for _, ns := range northStars {
		if ns.NorthStar.CoversPrimitive(primID) {
			return true
		}
	}
	return false
}

func fallbackCoveredPrimitives(c *Registry, ns *NorthStar) []AboutPrimitive {
	var out []AboutPrimitive
	for _, ref := range ns.Covers {
		if p := c.Primitive(ref.Value); p != nil {
			out = append(out, AboutPrimitive{Primitive: p, Score: 1})
		}
	}
	return out
}

func (c *Registry) matchDecisions(tokens []string, prims []AboutPrimitive) []AboutDecision {
	var out []AboutDecision
	for _, mp := range prims {
		for _, d := range mp.Primitive.Decisions {
			if d.Status == StatusSuperseded {
				continue
			}
			score := tokenMatchScore(d.ID+" "+d.Decision, tokens, 8)
			if score > 0 {
				out = append(out, AboutDecision{Primitive: mp.Primitive, Decision: d, Score: score})
			}
		}
	}
	slices.SortFunc(out, func(a, b AboutDecision) int {
		if a.Score != b.Score {
			return b.Score - a.Score
		}
		if n := strings.Compare(a.Primitive.ID, b.Primitive.ID); n != 0 {
			return n
		}
		return strings.Compare(a.Decision.ID, b.Decision.ID)
	})
	if len(out) > 8 {
		out = out[:8]
	}
	return out
}
