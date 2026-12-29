package primitives

import "strings"

const (
	TierJudged   = "judged"
	TierExample  = "example"
	TierProperty = "property"
	TierFormal   = "formal"
)

func tierRank(tier string) int {
	switch tier {
	case TierExample:
		return 1
	case TierProperty:
		return 2
	case TierFormal:
		return 3
	default:
		return 0
	}
}

func (e Enforcer) Tier() string {
	switch e.Kind {
	case KindAnalyzer, KindContract, KindCheck, KindExhaustive, KindMaxMarkdownFiles, KindMaxGoCommentPercent, KindMaxAgentsLines,
		KindMaxGoCommentLines, KindMaxGoInternalCommentLines, KindMaxGoDocCommentLines,
		KindMaxSourceCommentLines, KindMaxSourceTestCommentLines:
		return TierFormal
	case KindProperty, KindModel:
		return TierProperty
	case KindTest, KindTestFile:
		return TierExample
	default:
		return TierJudged
	}
}

func (inv Invariant) Tier() string {
	best := TierJudged
	for _, e := range inv.EnforcedBy {
		if t := e.Tier(); tierRank(t) > tierRank(best) {
			best = t
		}
	}
	return best
}

type AssuranceReport struct {
	Target   string         `json:"target"`
	Total    int            `json:"total"`
	Formal   int            `json:"formal"`
	Property int            `json:"property"`
	Example  int            `json:"example"`
	Judged   int            `json:"judged"`
	ByKind   map[string]int `json:"by_kind"`
}

func (r *AssuranceReport) record(inv Invariant) {
	r.Total++
	switch inv.Tier() {
	case TierFormal:
		r.Formal++
	case TierProperty:
		r.Property++
	case TierExample:
		r.Example++
	default:
		r.Judged++
	}
	seen := map[string]bool{}
	for _, e := range inv.EnforcedBy {
		if !seen[e.Kind] {
			seen[e.Kind] = true
			r.ByKind[e.Kind]++
		}
	}
}

func (r *AssuranceReport) recordAll(invs []Invariant) {
	for _, inv := range invs {
		r.record(inv)
	}
}

func (c *Registry) Assurance(target string) (AssuranceReport, bool) {
	rep := AssuranceReport{Target: target, ByKind: map[string]int{}}
	if target == "" {
		rep.Target = "all"
		c.recordRepoAssurance(&rep)
		return rep, true
	}
	if ns := c.NorthStar(target); ns != nil {
		c.recordNorthStarAssurance(&rep, ns)
		return rep, true
	}
	if p := c.Primitive(target); p != nil {
		c.recordPrimitiveAssurance(&rep, p)
		return rep, true
	}
	return rep, false
}

func (c *Registry) recordRepoAssurance(rep *AssuranceReport) {
	for _, ns := range c.NorthStars {
		rep.recordAll(ns.Invariants)
	}
	for _, p := range c.Primitives {
		rep.recordAll(p.Invariants)
	}
}

func (c *Registry) recordNorthStarAssurance(rep *AssuranceReport, ns *NorthStar) {
	rep.recordAll(ns.Invariants)
	for _, p := range c.Primitives {
		if coveredByNorthStar(ns, p.ID) {
			rep.recordAll(p.Invariants)
		}
	}
}

func (c *Registry) recordPrimitiveAssurance(rep *AssuranceReport, p *Primitive) {
	prefix := p.ID + "."
	for _, cand := range c.Primitives {
		if cand.ID == p.ID || strings.HasPrefix(cand.ID, prefix) {
			rep.recordAll(cand.Invariants)
		}
	}
}

func coveredByNorthStar(ns *NorthStar, id string) bool {
	for _, ref := range ns.Covers {
		if id == ref.Value || strings.HasPrefix(id, ref.Value+".") {
			return true
		}
	}
	return false
}
