package primitives

import (
	"path"
	"strings"
)

// RuleEdit reports an edit, removal, or superseding of an existing code entry,
// invariant, or accepted decision in a primitives YAML file.
type RuleEdit struct {
	File   string `json:"file"`
	Owner  string `json:"owner"`
	Kind   string `json:"kind"` // "code", "invariant", or "decision"
	ID     string `json:"id"`
	Change string `json:"change"` // "edited", "removed", or "superseded"
}

// RuleFiles filters paths to primitive.yml and northstars/*.yml files.
func RuleFiles(files []string) []string {
	var out []string
	for _, f := range files {
		if IsRuleFile(f) {
			out = append(out, f)
		}
	}
	return out
}

// IsRuleFile reports whether rel is a primitive.yml or northstars/*.yml path.
func IsRuleFile(rel string) bool {
	clean := path.Clean(strings.ReplaceAll(rel, "\\", "/"))
	if _, ok := northStarIDFromPath(clean); ok {
		return true
	}
	return strings.HasPrefix(clean, Dir+"/") && path.Base(clean) == PrimitiveFile
}

type rulesSnapshot struct {
	owner string
	code  []Ref
	invs  []Invariant
	decs  []Decision
}

// DiffRules compares the before and after YAML contents of a registry file
// (primitives/<path>/primitive.yml or primitives/northstars/<id>.yml) and
// reports any removed code entries, existing invariants whose rule text or
// judge prompt was edited or had an enforcer or applies entry removed, or
// previously accepted decisions that were edited, removed, or superseded.
// Newly added files and newly added entries return nothing.
func DiffRules(rel string, before, after []byte) []RuleEdit {
	prev, _ := parseRulesSnapshot(rel, before)
	cur, ok := parseRulesSnapshot(rel, after)
	if !ok {
		return nil
	}
	var edits []RuleEdit
	edits = append(edits, diffRemovedCode(rel, prev.owner, prev.code, cur.code)...)
	edits = append(edits, diffInvariants(rel, prev.owner, prev.invs, cur.invs)...)
	edits = append(edits, diffDecisions(rel, prev.owner, prev.decs, cur.decs)...)
	return edits
}

func diffRemovedCode(rel, owner string, before, after []Ref) []RuleEdit {
	present := make(map[string]bool, len(after))
	for _, r := range after {
		present[r.Value] = true
	}
	var edits []RuleEdit
	for _, r := range before {
		if !present[r.Value] {
			edits = append(edits, RuleEdit{File: rel, Owner: owner, Kind: "code", ID: r.Value, Change: "removed"})
		}
	}
	return edits
}

func parseRulesSnapshot(rel string, src []byte) (rulesSnapshot, bool) {
	clean := path.Clean(strings.ReplaceAll(rel, "\\", "/"))
	var findings []Finding
	if name, isNS := northStarIDFromPath(clean); isNS {
		ns := parseNorthStar(clean, name, src, &findings)
		if ns == nil {
			return rulesSnapshot{}, false
		}
		return rulesSnapshot{owner: "northstar:" + ns.ID, invs: ns.Invariants, decs: ns.Decisions}, true
	}
	if !strings.HasPrefix(clean, Dir+"/") || path.Base(clean) != PrimitiveFile {
		return rulesSnapshot{}, false
	}
	id := primitiveIDFromPath(clean, &findings)
	p := parsePrimitive(clean, id, src, &findings)
	if p == nil {
		return rulesSnapshot{}, false
	}
	return rulesSnapshot{owner: p.ID, code: p.Code, invs: p.Invariants, decs: p.Decisions}, true
}

func northStarIDFromPath(clean string) (string, bool) {
	prefix := NorthStarsDir + "/"
	rest, ok := strings.CutPrefix(clean, prefix)
	if !ok || strings.Contains(rest, "/") {
		return "", false
	}
	id, ok := strings.CutSuffix(rest, ".yml")
	return id, ok && id != ""
}

func diffInvariants(rel, owner string, before, after []Invariant) []RuleEdit {
	byID := make(map[string]Invariant, len(after))
	for _, inv := range after {
		byID[inv.ID] = inv
	}
	var edits []RuleEdit
	for _, prev := range before {
		cur, exists := byID[prev.ID]
		if !exists {
			edits = append(edits, RuleEdit{File: rel, Owner: owner, Kind: "invariant", ID: prev.ID, Change: "removed"})
			continue
		}
		if cur.Rule != prev.Rule || (prev.Judge != "" && cur.Judge != prev.Judge) || enforcerRemoved(prev.EnforcedBy, cur.EnforcedBy) || tierRank(cur.Tier()) > tierRank(prev.Tier()) || refRemoved(prev.Applies, cur.Applies) {
			edits = append(edits, RuleEdit{File: rel, Owner: owner, Kind: "invariant", ID: prev.ID, Change: "edited"})
		}
	}
	return edits
}

func refRemoved(before, after []Ref) bool {
	present := make(map[string]bool, len(after))
	for _, r := range after {
		present[r.Value] = true
	}
	for _, r := range before {
		if !present[r.Value] {
			return true
		}
	}
	return false
}

func enforcerRemoved(before, after []Enforcer) bool {
	present := make(map[string]bool, len(after))
	for _, e := range after {
		present[e.Kind+":"+e.Ref] = true
	}
	for _, e := range before {
		if !present[e.Kind+":"+e.Ref] {
			return true
		}
	}
	return false
}

func diffDecisions(rel, owner string, before, after []Decision) []RuleEdit {
	byID := make(map[string]Decision, len(after))
	for _, d := range after {
		byID[d.ID] = d
	}
	var edits []RuleEdit
	for _, prev := range before {
		if prev.Status == StatusSuperseded {
			continue
		}
		cur, exists := byID[prev.ID]
		if !exists {
			edits = append(edits, RuleEdit{File: rel, Owner: owner, Kind: "decision", ID: prev.ID, Change: "removed"})
			continue
		}
		if cur.Status == StatusSuperseded {
			edits = append(edits, RuleEdit{File: rel, Owner: owner, Kind: "decision", ID: prev.ID, Change: "superseded"})
			continue
		}
		if cur.Decision != prev.Decision || cur.Status != prev.Status || rejectedChanged(prev.Rejected, cur.Rejected) || refRemoved(prev.Upholds, cur.Upholds) || (prev.RevisitIf != "" && cur.RevisitIf != prev.RevisitIf) {
			edits = append(edits, RuleEdit{File: rel, Owner: owner, Kind: "decision", ID: prev.ID, Change: "edited"})
		}
	}
	return edits
}

func rejectedChanged(before, after []Rejected) bool {
	present := make(map[Rejected]bool, len(after))
	for _, r := range after {
		present[r] = true
	}
	for _, r := range before {
		if !present[r] {
			return true
		}
	}
	return false
}
