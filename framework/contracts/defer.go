package contracts

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"unicode"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
	coreyaml "github.com/DonaldMurillo/gofastr/core/yaml"
	"github.com/DonaldMurillo/gofastr/framework/axecov"
)

// Deferral records one explicit production requirement. Selector and Target
// identify the exact subject, independently of file moves and line numbers.
type Deferral struct {
	RuleID   string `json:"rule"`
	Selector string `json:"selector"`
	Target   string `json:"target"`
	Reason   string `json:"reason"`
	Line     int    `json:"line"`
}

// DeferredRequirement is a deferral evaluated against this run's evidence.
type DeferredRequirement struct {
	Deferral
	Status   string `json:"status"`
	Location string `json:"location,omitempty"`
	Fix      string `json:"fix"`
}

type deferKey struct{ rule, target string }

// Only coverage gaps and page-specific SEO decisions may be deferred.
// Failed navigation cannot prove anything about the requested page.
var deferSelectors = map[string]string{
	RuleUntestedRoute:                    "route",
	RuleRouteNotExercised:                "route",
	RulePermissionNotExercised:           "permission",
	RuleEntityNotExercised:               "entity",
	RuleRoleNotExercised:                 "role",
	RuleEventNotEmitted:                  "event",
	RuleHookNotFired:                     "hook",
	"accessibility/missing-axe-coverage": "route",
	RuleSEOTitle:                         "route",
	RuleSEODescription:                   "route",
	RuleSEOCanonical:                     "route",
	RuleSEOSitemap:                       "route",
	RuleSEORobots:                        "route",
	RuleSEOIndexing:                      "route",
	RuleSEOLCP:                           "route",
	RuleSEOCLS:                           "route",
	RuleSEOINP:                           "route",
}

func parseDeferrals(path string, node *coreyaml.Node) ([]Deferral, error) {
	if node.Kind != coreyaml.List {
		return nil, fmt.Errorf("%s:%d: contracts.defer must be a list", path, node.Line)
	}
	var out []Deferral
	seen := map[deferKey]int{}
	for _, item := range node.List {
		def, err := parseDeferral(path, item)
		if err != nil {
			return nil, err
		}
		key := deferKey{def.RuleID, def.Target}
		if prev := seen[key]; prev != 0 {
			return nil, fmt.Errorf("%s:%d: duplicate deferral for %s %q (first on line %d)", path, item.Line, def.RuleID, def.Target, prev)
		}
		seen[key] = item.Line
		out = append(out, def)
	}
	return out, nil
}

// RecordCovered records affirmative evidence only for the deferral check.
// A missing manifest, skipped analyzer or unrecognized target must never
// be mistaken for proof that a finding was fixed.
func (p *Pass) RecordCovered(rule, target string) {
	if p.covered == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.covered[deferKey{rule, target}] = true
}

func diagnosticTarget(d Diagnostic) string {
	switch d.RuleID {
	case RuleUntestedRoute, RuleRouteNotExercised:
		return d.Evidence["method"] + " " + d.Evidence["pattern"]
	case RuleHookNotFired:
		return d.Evidence["entity"] + " " + d.Evidence["hook"]
	default:
		return d.Evidence[deferSelectors[d.RuleID]]
	}
}

func (r *Report) evaluateDeferrals(p *Pass, active func(Rule) bool, raw []Diagnostic, full bool) {
	if len(p.Config.Deferrals) == 0 {
		return
	}
	byKey := map[deferKey]int{}
	var axe *axecov.Manifest
	if full && slices.ContainsFunc(p.Config.Deferrals, func(d Deferral) bool { return d.RuleID == "accessibility/missing-axe-coverage" }) {
		axe = r.readAxe(p.Root)
	}
	for _, def := range r.validDeferrals(p.Config.Deferrals) {
		rule, ok := LookupRule(def.RuleID)
		if !full && (!ok || !active(rule)) {
			continue
		}
		key := deferKey{def.RuleID, def.Target}
		byKey[key] = len(r.Deferred)
		r.Deferred = append(r.Deferred, r.assessDeferral(def, rule, p.covered[key], axe))
	}
	r.matchDeferrals(raw, byKey)
}

// validDeferrals records every invalid entry before any entry is assessed,
// so a status never depends on where its entry sits in the list.
func (r *Report) validDeferrals(defs []Deferral) []Deferral {
	valid := make([]Deferral, 0, len(defs))
	for _, def := range defs {
		if selector, ok := deferSelectors[def.RuleID]; !ok || selector != def.Selector || def.Target == "" || strings.TrimSpace(def.Reason) == "" {
			r.Errors = append(r.Errors, fmt.Sprintf("invalid deferral for %q", def.RuleID))
			continue
		}
		valid = append(valid, def)
	}
	return valid
}

func (r *Report) readAxe(root string) *axecov.Manifest {
	axe, err := axecov.Read(axecov.DirFor(root))
	if err != nil && !os.IsNotExist(err) {
		r.Errors = append(r.Errors, err.Error())
	}
	return axe
}

func (r *Report) assessDeferral(def Deferral, rule Rule, covered bool, axe *axecov.Manifest) DeferredRequirement {
	req := DeferredRequirement{Deferral: def, Status: "unverified"}
	if def.RuleID == "accessibility/missing-axe-coverage" {
		req.Fix = "Run axetest.Scan against this exact path."
		if axe != nil {
			req.Status = "open"
			covered = len(axe.Pages[axecov.NormalizePath(def.Target)]) > 0
		}
	} else {
		req.Fix = "Check the target and run the relevant tests. " + rule.Fix
		if rule.Capability == CapSEO {
			req.Fix = "Run gofastr verify to recheck this public page. " + rule.Fix
		}
	}
	if covered && len(r.Errors) == 0 && r.Unparsed == 0 {
		req.Status = "resolved"
	}
	return req
}

func (r *Report) matchDeferrals(raw []Diagnostic, byKey map[deferKey]int) {
	// Inspect raw matches too. Exemptions, line waivers and the baseline
	// cannot discharge a production obligation.
	for _, d := range raw {
		if i, ok := byKey[deferKey{d.RuleID, diagnosticTarget(d)}]; ok {
			req := &r.Deferred[i]
			req.Status = "open"
			req.Location = d.Location()
			rule, _ := LookupRule(d.RuleID)
			req.Fix = rule.Fix
			if d.Suggestion != "" {
				req.Fix = d.Suggestion
			}
		}
	}
	kept := r.Diagnostics[:0]
	for _, d := range r.Diagnostics {
		if _, ok := byKey[deferKey{d.RuleID, diagnosticTarget(d)}]; ok {
			r.deferredSlots = append(r.deferredSlots, BaselineDeferral{d.RuleID, d.File, diagnosticTarget(d)})
			continue
		}
		kept = append(kept, d)
	}
	r.Diagnostics = kept
}

// PendingDeferrals counts production blockers, including unverifiable work.
func (r *Report) PendingDeferrals() int {
	n := 0
	for _, d := range r.Deferred {
		if d.Status != "resolved" {
			n++
		}
	}
	return n
}

// FormatDeferred renders the launch checklist without changing the verdict
// of ordinary verification.
func (r *Report) FormatDeferred() string {
	if len(r.Deferred) == 0 {
		return "  No deferred requirements.\n"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "  Deferred requirements (%d blocking production)\n", r.PendingDeferrals())
	for _, d := range r.Deferred {
		fmt.Fprintf(&b, "    [%s] %s  %s %s  (%s:%d)\n      %s\n", d.Status, d.RuleID, d.Selector, d.Target, r.ConfigPath, d.Line, d.Reason)
		if d.Location != "" {
			fmt.Fprintf(&b, "      %s\n", d.Location)
		}
		if d.Status == "resolved" {
			b.WriteString("      Remove with gofastr defer --clean.\n")
		} else {
			fmt.Fprintf(&b, "      %s\n", d.Fix)
		}
	}
	return textsafe.ScrubTerminal(b.String())
}

func parseDeferral(path string, item *coreyaml.Node) (Deferral, error) {
	at := fmt.Sprintf("%s:%d: contracts.defer", path, item.Line)
	fields := map[string]string{}
	for _, k := range slices.Sorted(maps.Keys(item.Map)) {
		v, ok := item.Map[k].Value.(string)
		if !ok || strings.TrimSpace(v) == "" || strings.IndexFunc(v, unicode.IsControl) >= 0 {
			return Deferral{}, fmt.Errorf("%s: %s must be a non-empty single-line string", at, k)
		}
		fields[k] = strings.TrimSpace(v)
	}
	id := fields["rule"]
	if r, ok := LookupRule(id); ok {
		id = r.ID
	}
	selector, ok := deferSelectors[id]
	if !ok {
		return Deferral{}, fmt.Errorf("%s: unknown or non-deferrable rule %q", at, id)
	}
	target := fields[selector]
	if len(fields) != 3 || target == "" || fields["reason"] == "" {
		return Deferral{}, fmt.Errorf("%s: %s requires exactly rule, %s and reason", at, id, selector)
	}

	if err := checkTarget(at, id, selector, target); err != nil {
		return Deferral{}, err
	}
	if rule, ok := LookupRule(id); ok && rule.Capability == CapSEO {
		path, err := SEOPagePath(target)
		if err != nil {
			return Deferral{}, fmt.Errorf("%s: invalid page path: %w", at, err)
		}
		target = path
	}
	return Deferral{RuleID: id, Selector: selector, Target: target, Reason: fields["reason"], Line: item.Line}, nil
}

func checkTarget(at, id, selector, target string) error {
	if strings.ContainsAny(target, "*?\t\n") {
		return fmt.Errorf("%s: use an exact %s, not a glob", at, selector)
	}
	switch {
	case id == RuleUntestedRoute || id == RuleRouteNotExercised:
		method, pattern, _ := strings.Cut(target, " ")
		if method == "" || strings.Trim(method, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "" || !strings.HasPrefix(pattern, "/") || strings.Contains(pattern, " ") {
			return fmt.Errorf("%s: route needs METHOD /pattern", at)
		}
	case selector == "route":
		if !strings.HasPrefix(target, "/") || strings.HasPrefix(target, "//") || strings.ContainsAny(target, " #") {
			return fmt.Errorf("%s: expected a page path starting with /", at)
		}
	case selector == "hook":
		entity, hook, _ := strings.Cut(target, " ")
		if entity == "" || hook == "" || strings.Contains(hook, " ") {
			return fmt.Errorf("%s: hook needs 'entity hookType'", at)
		}
	}
	return nil
}
