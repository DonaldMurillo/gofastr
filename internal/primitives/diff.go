package primitives

import (
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/settings"
)

// RuleEdit reports changes to existing rules, ownership or project checks.
type RuleEdit struct {
	File  string `json:"file"`
	Owner string `json:"owner"`
	// Kind is "code", "import", "obligation", "invariant", "decision", or "config".
	Kind string `json:"kind"`
	ID   string `json:"id"`
	// Change is "edited", "removed", or "superseded".
	Change string `json:"change"`
}

// RuleFiles filters paths to registry files.
func RuleFiles(files []string) []string {
	var out []string
	for _, f := range files {
		if IsRuleFile(f) {
			out = append(out, f)
		}
	}
	return out
}

// IsRuleFile reports whether rel is a registry file.
func IsRuleFile(rel string) bool {
	clean := path.Clean(strings.ReplaceAll(rel, "\\", "/"))
	if clean == ConfigFile || clean == NeutralConfigFile {
		return true
	}
	if _, ok := northStarIDFromPath(clean); ok {
		return true
	}
	return strings.HasPrefix(clean, Dir+"/") && path.Base(clean) == PrimitiveFile
}

type rulesSnapshot struct {
	owner   string
	code    []Ref
	imports []ImportRule
	obligs  []Obligation
	invs    []Invariant
	decs    []Decision
}

// DiffRules reports removed code entries, dropped or narrowed import bans,
// dropped or narrowed obligations, changes to invariants and accepted
// decisions, and changes to project checks, including disabling defaults.
func DiffRules(rel string, before, after []byte) []RuleEdit {
	clean := path.Clean(strings.ReplaceAll(rel, "\\", "/"))
	if clean == ConfigFile || clean == NeutralConfigFile {
		return diffConfig(clean, before, after)
	}
	prev, _ := parseRulesSnapshot(rel, before)
	cur, ok := parseRulesSnapshot(rel, after)
	if !ok {
		return nil
	}
	var edits []RuleEdit
	edits = append(edits, diffRemovedCode(rel, prev.owner, prev.code, cur.code)...)
	edits = append(edits, diffImports(rel, prev.owner, prev.imports, cur.imports)...)
	edits = append(edits, diffObligations(rel, prev.owner, prev.obligs, cur.obligs)...)
	edits = append(edits, diffInvariants(rel, prev.owner, prev.invs, cur.invs)...)
	edits = append(edits, diffDecisions(rel, prev.owner, prev.decs, cur.decs)...)
	return edits
}

func diffConfig(file string, before, after []byte) []RuleEdit {
	prev, prevHasSec, okPrev := parseConfigSnapshot(file, before)
	cur, _, okCur := parseConfigSnapshot(file, after)
	if !okPrev || !okCur {
		return nil
	}
	var edits []RuleEdit
	changed := func(id string) {
		edits = append(edits, RuleEdit{File: file, Owner: "project", Kind: "config", ID: id, Change: "edited"})
	}
	if prev.strict && !cur.strict {
		changed("strict")
	}
	if !slices.Equal(prev.directivePrefixes, cur.directivePrefixes) {
		changed("directive_prefixes")
	}
	if prev.importCheckPkg != cur.importCheckPkg {
		changed("import_check_pkg")
	}
	if prev.toolCommand != cur.toolCommand {
		changed("tool_command")
	}
	if !prevHasSec {
		return edits
	}
	if ownershipReduced(prev.ownedGo, cur.ownedGo) {
		changed("owned_go")
	}
	if ownershipReduced(prev.ownedSource, cur.ownedSource) {
		changed("owned_source")
	}
	if prev.dir.Value != cur.dir.Value || prev.suite.Value != cur.suite.Value {
		changed("analyzers")
	}
	if prev.catalog.Value != cur.catalog.Value {
		changed("contracts")
	}
	if conceptsWeakened(prev.concepts, cur.concepts) {
		changed("concepts")
	}
	if aliasesRemoved(prev.pathAliases, cur.pathAliases) {
		changed("path_aliases")
	}
	return edits
}

func parseConfigSnapshot(file string, data []byte) (projectConfig, bool, bool) {
	var findings []Finding
	if file == NeutralConfigFile {
		cfg, hasSec, ok := decodeStandaloneConfigBytes(file, data, &findings)
		return cfg, hasSec, ok && len(findings) == 0
	}
	parsed, err := settings.Parse(ConfigFile, data)
	if err != nil {
		return projectConfig{}, false, false
	}
	cfg := defaultConfig()
	cfg.decode(parsed, &findings)
	return cfg, parsed.Section("primitives") != nil, len(findings) == 0
}

func conceptsWeakened(before, after []ConceptRule) bool {
	used := make([]bool, len(after))
	for _, prev := range before {
		matched := false
		for i, next := range after {
			if !used[i] && conceptPreserves(prev, next) {
				used[i] = true
				matched = true
				break
			}
		}
		if !matched {
			return true
		}
	}
	return false
}

func conceptPreserves(prev, next ConceptRule) bool {
	if next.Effect != prev.Effect || next.Match != prev.Match {
		return false
	}
	if prev.Rule != "" && next.Rule != prev.Rule {
		return false
	}
	if conceptSeverityRank(next.Severity) < conceptSeverityRank(prev.Severity) {
		return false
	}
	return sliceContainsAll(next.Primitives, prev.Primitives) && sliceContainsAll(next.Paths, prev.Paths)
}

func sliceContainsAll(haystack, needles []string) bool {
	for _, n := range needles {
		if !slices.Contains(haystack, n) {
			return false
		}
	}
	return true
}

func conceptSeverityRank(sev string) int {
	switch sev {
	case "block":
		return 2
	case "guard":
		return 1
	default:
		return 0
	}
}

func aliasesRemoved(before, after []PathAlias) bool {
	used := make([]bool, len(after))
	for _, prev := range before {
		matched := false
		for i, next := range after {
			if !used[i] && next.Match == prev.Match && sliceContainsAll(next.Paths, prev.Paths) {
				used[i] = true
				matched = true
				break
			}
		}
		if !matched {
			return true
		}
	}
	return false
}

func ownershipReduced(before, after []Ref) bool {
	for _, old := range before {
		if !slices.ContainsFunc(after, func(cur Ref) bool { return containsTree(cur.Value, old.Value) }) {
			return true
		}
	}
	return false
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

func diffImports(rel, owner string, before, after []ImportRule) []RuleEdit {
	prev, cur := bansByDeny(before), bansByDeny(after)
	var edits []RuleEdit
	for _, deny := range slices.Sorted(maps.Keys(prev)) {
		change := ""
		if _, kept := cur[deny]; !kept {
			change = "removed"
		} else if refRemoved(prev[deny], cur[deny]) {
			change = "edited"
		}
		if change != "" {
			edits = append(edits, RuleEdit{File: rel, Owner: owner, Kind: "import", ID: deny, Change: change})
		}
	}
	return edits
}

func bansByDeny(rules []ImportRule) map[string][]Ref {
	out := make(map[string][]Ref, len(rules))
	for _, r := range rules {
		deny := path.Clean(r.Deny)
		for _, from := range r.From {
			from.Value = path.Clean(from.Value)
			out[deny] = append(out[deny], from)
		}
	}
	return out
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
	return rulesSnapshot{owner: p.ID, code: p.Code, imports: p.Imports, obligs: p.Obligations, invs: p.Invariants, decs: p.Decisions}, true
}

func diffObligations(rel, owner string, before, after []Obligation) []RuleEdit {
	cur := map[string]bool{}
	for _, ob := range after {
		cur[obligationKey(ob)] = true
	}
	var edits []RuleEdit
	for _, ob := range before {
		key := obligationKey(ob)
		if !cur[key] {
			edits = append(edits, RuleEdit{File: rel, Owner: owner, Kind: "obligation", ID: key, Change: "removed"})
		}
	}
	return edits
}

func obligationKey(ob Obligation) string {
	targets := refValues(ob.Targets)
	slices.Sort(targets)
	return strings.Join([]string{ob.Kind, ob.When, strings.Join(targets, ","), ob.Command, ob.VerifiedBy.Value, ob.Surface, ob.Instruction}, "|")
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
		if cur.Rule != prev.Rule || (prev.Judge != "" && cur.Judge != prev.Judge) || (cur.Where != "" && cur.Where != prev.Where) || enforcerRemoved(prev.EnforcedBy, cur.EnforcedBy) || tierRank(cur.Tier()) > tierRank(prev.Tier()) || refRemoved(prev.Applies, cur.Applies) {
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
