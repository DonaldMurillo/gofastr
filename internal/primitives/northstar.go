package primitives

import (
	"errors"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	coreyaml "github.com/DonaldMurillo/gofastr/core/yaml"
)

const NorthStarsDir = "primitives/northstars"

// NorthStar is a top-level work area holding the framework's cross-cutting
// principles, decisions, and invariants, together with the existing primitives
// that implement it.
type NorthStar struct {
	ID         string
	File       string
	Line       int
	Summary    string
	When       []Ref
	Covers     []Ref
	Invariants []Invariant
	Decisions  []Decision
}

// NorthStar returns the north star with id, or nil.
func (c *Registry) NorthStar(id string) *NorthStar { return c.nsByID[id] }

// CoversPrimitive reports whether n covers primID directly or via an ancestor.
func (n *NorthStar) CoversPrimitive(primID string) bool {
	for _, ref := range n.Covers {
		if primID == ref.Value || strings.HasPrefix(primID, ref.Value+".") {
			return true
		}
	}
	return false
}

// NorthStarsOf returns every north star that covers primID, sorted by ID.
func (c *Registry) NorthStarsOf(primID string) []*NorthStar {
	var out []*NorthStar
	for _, ns := range c.NorthStars {
		if ns.CoversPrimitive(primID) {
			out = append(out, ns)
		}
	}
	return out
}

// NorthStarsForFile returns every north star covering a primitive on file's chain.
func (c *Registry) NorthStarsForFile(file string) []*NorthStar {
	chain := c.Chain(file)
	if len(chain) == 0 {
		return nil
	}
	return c.NorthStarsOf(chain[len(chain)-1].ID)
}

func (c *Registry) loadNorthStars(findings *[]Finding) error {
	entries, err := fs.ReadDir(c.fsys, NorthStarsDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if err := c.loadNorthStarEntry(entry, findings); err != nil {
			return err
		}
	}
	slices.SortFunc(c.NorthStars, func(a, b *NorthStar) int { return strings.Compare(a.ID, b.ID) })
	return nil
}

func (c *Registry) loadNorthStarEntry(entry fs.DirEntry, findings *[]Finding) error {
	if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".yml") {
		return nil
	}
	rel := path.Join(NorthStarsDir, entry.Name())
	id := strings.TrimSuffix(entry.Name(), ".yml")
	if !idPattern.MatchString(id) {
		*findings = append(*findings, Finding{File: rel, Line: 1, Msg: "northstar file stem " + strconv.Quote(id) + " must be kebab-case"})
	}
	src, err := fs.ReadFile(c.fsys, rel)
	if err != nil {
		return err
	}
	ns := parseNorthStar(rel, id, src, findings)
	if ns == nil {
		return nil
	}
	c.NorthStars = append(c.NorthStars, ns)
	c.nsByID[ns.ID] = ns
	return nil
}

func parseNorthStar(file, id string, src []byte, findings *[]Finding) *NorthStar {
	d := decoder{file: file, lines: strings.Split(string(src), "\n"), findings: findings}
	root, err := coreyaml.Parse(string(src))
	if err != nil {
		d.yamlErr(err)
		return nil
	}
	if !d.mapping(root, "northstar", "northstar", "summary", "when", "covers", "invariants", "decisions") {
		return nil
	}
	ns := &NorthStar{ID: id, File: file, Line: root.Line}
	if declared := d.str(root, "northstar", true); declared != "" && declared != id {
		d.errf(root.Map["northstar"].Line, "northstar is %q but the file name makes it %q", declared, id)
	}
	ns.Summary = d.str(root, "summary", true)
	ns.When = d.refs(root, "when")
	ns.Covers = d.refs(root, "covers")
	ns.Invariants = d.parseInvariants(root)
	ns.Decisions = d.parseDecisions(root)
	return ns
}

func (l *linter) northStar(ns *NorthStar) {
	l.file = ns.File
	if l.c.byID[ns.ID] != nil {
		l.errf(ns.Line, "northstar %q collides with primitive %q", ns.ID, ns.ID)
	}
	if len(ns.When) == 0 {
		l.errf(ns.Line, "missing when: list at least one type of work this north star governs")
	}
	l.northStarCovers(ns)
	l.northStarInvariants(ns)
	l.northStarDecisions(ns)
}

func (l *linter) northStarCovers(ns *NorthStar) {
	if len(ns.Covers) == 0 {
		l.errf(ns.Line, "missing covers: name at least one primitive this north star covers")
		return
	}
	seen := map[string]bool{}
	for _, ref := range ns.Covers {
		if seen[ref.Value] {
			l.errf(ref.Line, "covers %q is listed twice", ref.Value)
			continue
		}
		seen[ref.Value] = true
		if l.c.byID[ref.Value] == nil {
			l.errf(ref.Line, "covers %q names no primitive", ref.Value)
		}
	}
}

func (l *linter) northStarInvariants(ns *NorthStar) {
	seen := map[string]bool{}
	for _, inv := range ns.Invariants {
		l.checkInvariantBase(nil, inv, seen)
		for _, ref := range inv.Applies {
			files, err := l.expand(ref.Value)
			if err != nil {
				l.errf(ref.Line, "applies %q could not be read in full: %v", ref.Value, err)
			}
			if len(files) == 0 {
				l.errf(ref.Line, "applies %q matches no file", ref.Value)
			}
		}
	}
}

func (l *linter) northStarDecisions(ns *NorthStar) {
	if len(ns.Decisions) == 0 {
		l.errf(ns.Line, "missing decisions: a north star states at least one decision")
		return
	}
	ids := map[string]bool{}
	for _, d := range ns.Decisions {
		if ids[d.ID] {
			l.errf(d.Line, "decision %q is declared twice", d.ID)
		}
		ids[d.ID] = true
	}
	for _, d := range ns.Decisions {
		l.northStarDecision(ns, d, ids)
	}
}

func (l *linter) northStarDecision(ns *NorthStar, d Decision, ids map[string]bool) {
	if d.Date != "" {
		if _, err := time.Parse(time.DateOnly, d.Date); err != nil {
			l.errf(d.Line, "date %q for %q must be YYYY-MM-DD", d.Date, d.ID)
		}
	}
	l.northStarDecisionStatus(d, ids)
	for _, ref := range d.Upholds {
		if !l.northStarUpholdsExists(ns, ref.Value) {
			l.errf(ref.Line, "upholds %q names no invariant (use <id>, or <primitive>/<id>)", ref.Value)
		}
	}
}

func (l *linter) northStarDecisionStatus(d Decision, ids map[string]bool) {
	switch d.Status {
	case StatusAccepted:
		l.checkAcceptedNorthStarDecision(d)
	case StatusSuperseded:
		l.checkSupersededNorthStarDecision(d, ids)
	case "":
	default:
		l.errf(d.Line, "status %q for %q must be accepted or superseded", d.Status, d.ID)
	}
}

func (l *linter) checkAcceptedNorthStarDecision(d Decision) {
	if d.SupersededBy != "" {
		l.errf(d.Line, "decision %q is accepted but names superseded_by", d.ID)
	}
	if d.Date == "" {
		l.errf(d.Line, "decision %q is missing date", d.ID)
	}
	if len(d.Rejected) == 0 {
		l.errf(d.Line, "decision %q has no rejected alternative: record a decision only where something lost", d.ID)
	}
}

func (l *linter) checkSupersededNorthStarDecision(d Decision, ids map[string]bool) {
	if !ids[d.SupersededBy] || d.SupersededBy == d.ID {
		l.errf(d.Line, "decision %q is superseded: superseded_by must name another decision of this north star", d.ID)
	}
	if len(d.Upholds) > 0 {
		l.errf(d.Line, "decision %q is superseded and must not uphold live invariants", d.ID)
	}
	if d.RevisitIf != "" {
		l.errf(d.Line, "decision %q is superseded and must not carry revisit_if", d.ID)
	}
}

func (l *linter) northStarUpholdsExists(ns *NorthStar, ref string) bool {
	if strings.Contains(ref, "/") {
		return l.c.Invariant(nil, ref) != nil
	}
	for i := range ns.Invariants {
		if ns.Invariants[i].ID == ref {
			return true
		}
	}
	return false
}
