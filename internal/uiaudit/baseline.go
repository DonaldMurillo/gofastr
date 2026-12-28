package uiaudit

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

// Baseline records accepted UI findings so CI fails only on new, larger or
// moved defects and on changed layouts.
type Baseline struct {
	Version int             `json:"version"`
	Waivers []BaselineEntry `json:"waivers"`
}

// BaselineEntry records one waived finding: the element it is on, the layout it
// was seen in, and how large the defect was when it was accepted.
type BaselineEntry struct {
	Route      string       `json:"route"`
	Viewport   string       `json:"viewport"`
	Scheme     string       `json:"scheme"`
	RuleID     string       `json:"rule_id"`
	LayoutHash string       `json:"layout_hash"`
	Identity   string       `json:"identity,omitempty"`
	Measured   *Measurement `json:"measured,omitempty"`
	Reason     string       `json:"reason,omitempty"`
}

// LoadBaseline reads a JSON baseline file from path.
func LoadBaseline(path string) (*Baseline, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var b Baseline
	if err := json.Unmarshal(data, &b); err != nil {
		return nil, fmt.Errorf("parse baseline %s: %w", path, err)
	}
	if b.Version == 0 {
		b.Version = 1
	}
	return &b, nil
}

// SaveBaseline writes all current findings from graph into a deterministic sorted baseline file.
func SaveBaseline(path string, graph *AuditGraph) error {
	b := Baseline{Version: 1}
	seen := map[waiverKey]bool{}
	for _, f := range graph.Findings {
		key := findingWaiverKey(f)
		if seen[key] {
			continue
		}
		seen[key] = true
		b.Waivers = append(b.Waivers, BaselineEntry{
			Route:      f.Route,
			Viewport:   f.Viewport,
			Scheme:     f.Scheme,
			RuleID:     f.RuleID,
			LayoutHash: f.LayoutHash,
			Identity:   key.identity,
			Measured:   f.Measured,
			Reason:     f.Summary,
		})
	}
	slices.SortFunc(b.Waivers, func(a, c BaselineEntry) int {
		return cmp.Or(
			cmp.Compare(a.Route, c.Route),
			cmp.Compare(a.Viewport, c.Viewport),
			cmp.Compare(a.Scheme, c.Scheme),
			cmp.Compare(a.RuleID, c.RuleID),
			cmp.Compare(a.Identity, c.Identity),
			cmp.Compare(metricOf(a.Measured), metricOf(c.Measured)),
		)
	})
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ApplyBaseline marks matching findings in graph as waived and updates WaivedCount.
func ApplyBaseline(graph *AuditGraph, b *Baseline) int {
	if graph == nil || b == nil {
		return 0
	}
	waivers := make(map[waiverKey]BaselineEntry, len(b.Waivers))
	for _, w := range b.Waivers {
		waivers[waiverKey{w.Route, w.Viewport, w.Scheme, w.RuleID, w.LayoutHash, w.Identity, metricOf(w.Measured)}] = w
	}
	waive := func(f *AuditFinding) bool {
		w, ok := waivers[findingWaiverKey(*f)]
		if !ok || !noWorse(f.Measured, w.Measured) {
			return false
		}
		f.Waived = true
		return true
	}
	count := 0
	for i := range graph.Findings {
		if waive(&graph.Findings[i]) {
			count++
		}
	}
	for i := range graph.Nodes {
		for j := range graph.Nodes[i].Findings {
			waive(&graph.Nodes[i].Findings[j])
		}
	}
	graph.WaivedCount = count
	return count
}

type waiverKey struct {
	route, viewport, scheme, ruleID, layoutHash, identity, metric string
}

func findingWaiverKey(f AuditFinding) waiverKey {
	return waiverKey{f.Route, f.Viewport, f.Scheme, f.RuleID, f.LayoutHash, findingWaiverIdentity(f), metricOf(f.Measured)}
}

func metricOf(m *Measurement) string {
	if m == nil {
		return ""
	}
	return m.Metric
}

// noWorse reports whether now is at most the accepted defect. Two runs of one
// page can differ by part of a pixel, so less than one unit of growth passes.
func noWorse(now, accepted *Measurement) bool {
	if now == nil || accepted == nil {
		return now == accepted
	}
	return now.Size < accepted.Size+1 && now.Count <= accepted.Count
}

// findingWaiverIdentity names the element a finding is on. One axe rule ID
// covers every axe check, so an axe finding adds the check's own ID.
func findingWaiverIdentity(f AuditFinding) string {
	if f.RuleID != RuleA11yViolation {
		return f.Selector
	}
	axeID := extractAxeRuleID(f.Summary)
	if axeID == "" && f.Selector == "" {
		return f.Summary
	}
	return axeID + "@" + f.Selector
}

func extractAxeRuleID(summary string) string {
	if len(summary) < 3 || summary[0] != '[' {
		return ""
	}
	for i := 1; i < len(summary); i++ {
		if summary[i] == ']' {
			return summary[1:i]
		}
	}
	return ""
}
