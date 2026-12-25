package uiaudit

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// Baseline pins intentionally accepted UI findings by (route, viewport, rule_id, layout_hash)
// so CI fails only on regressions or changed layouts.
type Baseline struct {
	Version int             `json:"version"`
	Waivers []BaselineEntry `json:"waivers"`
}

// BaselineEntry records one waived finding pinned to a layout hash.
type BaselineEntry struct {
	Route      string `json:"route"`
	Viewport   string `json:"viewport"`
	Scheme     string `json:"scheme"`
	RuleID     string `json:"rule_id"`
	LayoutHash string `json:"layout_hash"`
	Reason     string `json:"reason,omitempty"`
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
	seen := map[string]bool{}
	for _, f := range graph.Findings {
		key := baselineKey(f.Route, f.Viewport, f.Scheme, f.RuleID, f.LayoutHash)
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
			Reason:     f.Summary,
		})
	}
	sort.Slice(b.Waivers, func(i, j int) bool {
		a, c := b.Waivers[i], b.Waivers[j]
		if a.Route != c.Route {
			return a.Route < c.Route
		}
		if a.Viewport != c.Viewport {
			return a.Viewport < c.Viewport
		}
		if a.Scheme != c.Scheme {
			return a.Scheme < c.Scheme
		}
		return a.RuleID < c.RuleID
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
	waived := make(map[string]bool, len(b.Waivers))
	for _, w := range b.Waivers {
		waived[baselineKey(w.Route, w.Viewport, w.Scheme, w.RuleID, w.LayoutHash)] = true
	}
	count := 0
	for i := range graph.Findings {
		f := &graph.Findings[i]
		if waived[baselineKey(f.Route, f.Viewport, f.Scheme, f.RuleID, f.LayoutHash)] {
			f.Waived = true
			count++
		}
	}
	for i := range graph.Nodes {
		for j := range graph.Nodes[i].Findings {
			f := &graph.Nodes[i].Findings[j]
			if waived[baselineKey(f.Route, f.Viewport, f.Scheme, f.RuleID, f.LayoutHash)] {
				f.Waived = true
			}
		}
	}
	graph.WaivedCount = count
	return count
}

func baselineKey(route, viewport, scheme, ruleID, hash string) string {
	return route + "|" + viewport + "|" + scheme + "|" + ruleID + "|" + hash
}
