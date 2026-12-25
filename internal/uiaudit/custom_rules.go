package uiaudit

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/settings"
	coreyaml "github.com/DonaldMurillo/gofastr/core/yaml"
)

// AuditThresholds overrides numeric thresholds for built-in Tier 0 geometry rules.
// Zero values keep GoFastr's default thresholds.
type AuditThresholds struct {
	// TableClipMinViewportPx sets the minimum viewport width at which table horizontal
	// clip findings fire (default 1024; lower to 768 to catch tablet scroll-table clips).
	TableClipMinViewportPx int `json:"table_clip_min_viewport_px,omitempty"`
	// MaxControlsFoldRatio overrides the Tier 0 filter chrome fold-ratio cap (default 0.42).
	MaxControlsFoldRatio float64 `json:"max_controls_fold_ratio,omitempty"`
}

func (t AuditThresholds) tableClipMinViewport() int {
	if t.TableClipMinViewportPx > 0 {
		return t.TableClipMinViewportPx
	}
	return 1024
}

func (t AuditThresholds) maxControlsFoldRatio() float64 {
	if t.MaxControlsFoldRatio > 0 {
		return t.MaxControlsFoldRatio
	}
	return 0.42
}

// CustomRule evaluates a captured PageSnapshot and returns verified AuditFindings.
// Implement this interface to add project-specific or plugin-provided UI invariants
// in Go tests and custom runners while reusing AuditGraph, baselines, and reporting.
type CustomRule interface {
	ID() string
	Evaluate(snap *PageSnapshot, mask *NodeMask) []AuditFinding
}

type customRuleFunc struct {
	id string
	fn func(snap *PageSnapshot, mask *NodeMask) []AuditFinding
}

func (f customRuleFunc) ID() string { return f.id }
func (f customRuleFunc) Evaluate(snap *PageSnapshot, mask *NodeMask) []AuditFinding {
	return f.fn(snap, mask)
}

// CustomRuleFunc wraps a plain function as a CustomRule.
func CustomRuleFunc(id string, fn func(snap *PageSnapshot, mask *NodeMask) []AuditFinding) CustomRule {
	return customRuleFunc{id: id, fn: fn}
}

// RuleSetConfig is the decoded ui_audit configuration loaded from gofastr.settings.yml
// or an explicit --rules YAML file.
type RuleSetConfig struct {
	Thresholds AuditThresholds   `json:"thresholds,omitempty"`
	Rules      []DeclarativeRule `json:"rules,omitempty"`
	Taste      *TasteProfile     `json:"taste,omitempty"`
}

// DeclarativeRule defines one user-authored UI rule in YAML.
type DeclarativeRule struct {
	ID        string            `json:"id"`
	Kind      string            `json:"kind,omitempty"`     // defect (default) | taste
	Blocking  *bool             `json:"blocking,omitempty"` // default: true for defect, false for taste
	Routes    []string          `json:"routes,omitempty"`
	Viewports []string          `json:"viewports,omitempty"`
	Schemes   []string          `json:"schemes,omitempty"`
	Selector  string            `json:"selector,omitempty"`
	Severity  Severity          `json:"severity,omitempty"`
	Summary   string            `json:"summary,omitempty"`
	FixHint   string            `json:"fix,omitempty"`
	Prompt    string            `json:"prompt,omitempty"` // optional Tier 2 BYO-LLM prompt
	Assert    *CustomAssertions `json:"assert,omitempty"`
}

// IsAdvisory reports whether findings from this rule should report without failing CI exit codes.
func (r DeclarativeRule) IsAdvisory() bool {
	if r.Blocking != nil {
		return !*r.Blocking
	}
	return r.Kind == "taste"
}

// CustomAssertions holds deterministic geometry/DOM checks evaluated in headless Chrome.
type CustomAssertions struct {
	MustExist         bool     `json:"must_exist,omitempty"`
	Forbid            bool     `json:"forbid,omitempty"`
	MinCount          *int     `json:"min_count,omitempty"`
	MaxCount          *int     `json:"max_count,omitempty"`
	AboveFold         bool     `json:"above_fold,omitempty"`
	MaxYPx            *float64 `json:"max_y_px,omitempty"`
	MinWidthPx        *float64 `json:"min_width_px,omitempty"`
	MaxHeightPx       *float64 `json:"max_height_px,omitempty"`
	MaxLines          *int     `json:"max_lines,omitempty"`
	MinFontPx         *float64 `json:"min_font_px,omitempty"`
	MinTouchTargetPx  *float64 `json:"min_touch_target_px,omitempty"`
	AlignedTopDeltaPx *float64 `json:"aligned_top_delta_px,omitempty"`
}

func (a *CustomAssertions) isEmpty() bool {
	if a == nil {
		return true
	}
	return !a.MustExist && !a.Forbid && a.MinCount == nil && a.MaxCount == nil &&
		!a.AboveFold && a.MaxYPx == nil && a.MinWidthPx == nil && a.MaxHeightPx == nil &&
		a.MaxLines == nil && a.MinFontPx == nil && a.MinTouchTargetPx == nil && a.AlignedTopDeltaPx == nil
}

// CustomSelectorElement is one visible DOM match measured for a DeclarativeRule selector.
type CustomSelectorElement struct {
	Selector  string  `json:"selector"`
	Tag       string  `json:"tag"`
	Text      string  `json:"text,omitempty"`
	Rect      DOMRect `json:"rect"`
	FontSize  float64 `json:"font_size,omitempty"`
	LineCount int     `json:"line_count,omitempty"`
}

// CustomSelectorProbeResult captures all visible matches for one selector on one page.
type CustomSelectorProbeResult struct {
	Elements []CustomSelectorElement `json:"elements,omitempty"`
	Error    string                  `json:"error,omitempty"`
}

// IsValidCustomRuleID reports whether id is a well-formed custom rule identifier
// (starts with lowercase letter/digit, contains only [a-z0-9._-], up to 80 chars).
func IsValidCustomRuleID(id string) bool {
	if len(id) < 2 || len(id) > 80 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if i == 0 && !isAlphaNum {
			return false
		}
		if !isAlphaNum && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// LoadRuleSetFromProject looks for a `ui_audit:` section in the project's
// gofastr.settings.yml via core/settings. Returns (nil, "", nil) when none exists.
func LoadRuleSetFromProject(startDir string) (*RuleSetConfig, string, error) {
	if strings.TrimSpace(startDir) == "" {
		var err error
		startDir, err = os.Getwd()
		if err != nil {
			return nil, "", nil
		}
	}
	f, ok, err := settings.Find(startDir, "ui_audit")
	if err != nil {
		return nil, "", err
	}
	if !ok {
		return nil, "", nil
	}
	sec := f.Section("ui_audit")
	if sec == nil {
		return nil, "", nil
	}
	cfg, err := decodeRuleSetNode(sec, f.Path+": ui_audit")
	if err != nil {
		return nil, "", err
	}
	return cfg, f.Path, nil
}

// LoadRuleSetFile loads custom UI audit rules from an explicit YAML file.
// The file may contain either a top-level `ui_audit:` map (gofastr.settings.yml format)
// or direct `thresholds:` / `rules:` keys.
func LoadRuleSetFile(path string) (*RuleSetConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read rules %s: %w", path, err)
	}
	return ParseRuleSetYAML(path, data)
}

// ParseRuleSetYAML parses and strictly validates a custom UI rules YAML document.
func ParseRuleSetYAML(name string, data []byte) (*RuleSetConfig, error) {
	root, err := coreyaml.Parse(string(data))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if root == nil || root.Kind != coreyaml.Map {
		return nil, fmt.Errorf("%s: rules document must be a YAML map", name)
	}
	if sec, ok := root.Map["ui_audit"]; ok {
		if sec == nil {
			return &RuleSetConfig{}, nil
		}
		return decodeRuleSetNode(sec, name+": ui_audit")
	}
	return decodeRuleSetNode(root, name)
}

var (
	ruleSetKeys = map[string]bool{
		"thresholds": true, "rules": true,
		"profile": true, "density": true, "taste_blocking": true,
		"preferred_recipes": true, "avoid_patterns": true, "taste_metrics": true,
		"anchors": true, "calibration_weights": true,
	}
	thresholdKeys = map[string]bool{"table_clip_min_viewport_px": true, "max_controls_fold_ratio": true}
	ruleKeys      = map[string]bool{
		"id": true, "kind": true, "blocking": true, "routes": true, "viewports": true,
		"schemes": true, "selector": true, "severity": true, "summary": true,
		"fix": true, "prompt": true, "assert": true,
	}
	assertKeys = map[string]bool{
		"must_exist": true, "forbid": true, "min_count": true, "max_count": true,
		"above_fold": true, "max_y_px": true, "min_width_px": true, "max_height_px": true,
		"max_lines": true, "min_font_px": true, "min_touch_target_px": true, "aligned_top_delta_px": true,
	}
)

func decodeRuleSetNode(node *coreyaml.Node, ctx string) (*RuleSetConfig, error) {
	m, err := coreyaml.ExpectMap(node, ctx)
	if err != nil {
		return nil, err
	}
	hasTaste := false
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if !ruleSetKeys[k] {
			return nil, fmt.Errorf("%s: unknown key %q", ctx, k)
		}
		if k != "thresholds" && k != "rules" {
			hasTaste = true
		}
	}
	out := &RuleSetConfig{}
	if hasTaste {
		tp, err := decodeTasteProfileSubset(m, ctx)
		if err != nil {
			return nil, err
		}
		out.Taste = tp
	}
	if tn := m["thresholds"]; tn != nil {
		tm, err := coreyaml.ExpectMap(tn, ctx+".thresholds")
		if err != nil {
			return nil, err
		}
		for _, k := range slices.Sorted(maps.Keys(tm)) {
			if !thresholdKeys[k] {
				return nil, fmt.Errorf("%s.thresholds: unknown key %q", ctx, k)
			}
		}
		if v := tm["table_clip_min_viewport_px"]; v != nil {
			n, err := yamlInt(v, ctx+".thresholds.table_clip_min_viewport_px")
			if err != nil || n < 320 || n > 3840 {
				return nil, fmt.Errorf("%s.thresholds.table_clip_min_viewport_px must be an integer between 320 and 3840", ctx)
			}
			out.Thresholds.TableClipMinViewportPx = n
		}
		if v := tm["max_controls_fold_ratio"]; v != nil {
			f, err := yamlFloat(v, ctx+".thresholds.max_controls_fold_ratio")
			if err != nil || f <= 0.05 || f >= 1.0 {
				return nil, fmt.Errorf("%s.thresholds.max_controls_fold_ratio must be a number in (0.05, 1.0)", ctx)
			}
			out.Thresholds.MaxControlsFoldRatio = f
		}
	}
	if rn := m["rules"]; rn != nil {
		if rn.Kind != coreyaml.List {
			return nil, fmt.Errorf("%s.rules must be a list", ctx)
		}
		seen := make(map[string]bool, len(rn.List))
		for i, item := range rn.List {
			r, err := decodeDeclarativeRule(item, fmt.Sprintf("%s.rules[%d]", ctx, i))
			if err != nil {
				return nil, err
			}
			if seen[r.ID] {
				return nil, fmt.Errorf("%s.rules[%d]: duplicate rule id %q", ctx, i, r.ID)
			}
			seen[r.ID] = true
			out.Rules = append(out.Rules, r)
		}
	}
	return out, nil
}

func decodeDeclarativeRule(node *coreyaml.Node, ctx string) (DeclarativeRule, error) {
	m, err := coreyaml.ExpectMap(node, ctx)
	if err != nil {
		return DeclarativeRule{}, err
	}
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if !ruleKeys[k] {
			return DeclarativeRule{}, fmt.Errorf("%s: unknown key %q", ctx, k)
		}
	}
	r := DeclarativeRule{
		Kind:     "defect",
		Severity: SeverityMedium,
	}
	id, err := yamlString(m["id"], ctx+".id", true)
	if err != nil {
		return DeclarativeRule{}, err
	}
	if !IsValidCustomRuleID(id) {
		return DeclarativeRule{}, fmt.Errorf("%s.id %q must start with [a-z0-9] and contain only [a-z0-9._-]", ctx, id)
	}
	r.ID = id

	if m["kind"] != nil {
		kind, err := yamlString(m["kind"], ctx+".kind", true)
		if err != nil {
			return DeclarativeRule{}, err
		}
		if kind != "defect" && kind != "taste" {
			return DeclarativeRule{}, fmt.Errorf("%s.kind must be \"defect\" or \"taste\"", ctx)
		}
		r.Kind = kind
	}
	if m["blocking"] != nil {
		b, err := coreyaml.BoolValue(m["blocking"], ctx+".blocking")
		if err != nil {
			return DeclarativeRule{}, err
		}
		r.Blocking = &b
	}
	if m["routes"] != nil {
		list, err := yamlStringList(m["routes"], ctx+".routes")
		if err != nil {
			return DeclarativeRule{}, err
		}
		r.Routes = list
	}
	if m["viewports"] != nil {
		list, err := yamlStringList(m["viewports"], ctx+".viewports")
		if err != nil {
			return DeclarativeRule{}, err
		}
		for _, vp := range list {
			switch vp {
			case "desktop", "tablet", "mobile", "narrow":
			default:
				return DeclarativeRule{}, fmt.Errorf("%s.viewports: unknown viewport %q (want desktop, tablet, mobile, narrow)", ctx, vp)
			}
		}
		r.Viewports = list
	}
	if m["schemes"] != nil {
		list, err := yamlStringList(m["schemes"], ctx+".schemes")
		if err != nil {
			return DeclarativeRule{}, err
		}
		for _, sc := range list {
			if sc != "light" && sc != "dark" {
				return DeclarativeRule{}, fmt.Errorf("%s.schemes: unknown scheme %q (want light or dark)", ctx, sc)
			}
		}
		r.Schemes = list
	}
	if m["selector"] != nil {
		sel, err := yamlString(m["selector"], ctx+".selector", false)
		if err != nil {
			return DeclarativeRule{}, err
		}
		r.Selector = strings.TrimSpace(sel)
	}
	if m["severity"] != nil {
		sv, err := yamlString(m["severity"], ctx+".severity", true)
		if err != nil {
			return DeclarativeRule{}, err
		}
		switch Severity(sv) {
		case SeverityHigh, SeverityMedium, SeverityLow:
			r.Severity = Severity(sv)
		default:
			return DeclarativeRule{}, fmt.Errorf("%s.severity must be high, medium, or low", ctx)
		}
	}
	if m["summary"] != nil {
		s, err := yamlString(m["summary"], ctx+".summary", false)
		if err != nil {
			return DeclarativeRule{}, err
		}
		r.Summary = strings.TrimSpace(s)
	}
	if m["fix"] != nil {
		s, err := yamlString(m["fix"], ctx+".fix", false)
		if err != nil {
			return DeclarativeRule{}, err
		}
		r.FixHint = strings.TrimSpace(s)
	}
	if m["prompt"] != nil {
		s, err := yamlString(m["prompt"], ctx+".prompt", false)
		if err != nil {
			return DeclarativeRule{}, err
		}
		r.Prompt = strings.TrimSpace(s)
	}
	if m["assert"] != nil {
		a, err := decodeAssertions(m["assert"], ctx+".assert")
		if err != nil {
			return DeclarativeRule{}, err
		}
		r.Assert = a
	}

	if r.Assert.isEmpty() && r.Prompt == "" {
		return DeclarativeRule{}, fmt.Errorf("%s: rule must specify at least one assertion in assert: or a Tier 2 prompt:", ctx)
	}
	if !r.Assert.isEmpty() && r.Selector == "" {
		return DeclarativeRule{}, fmt.Errorf("%s: selector is required when assert: is set", ctx)
	}
	if r.Assert != nil && r.Assert.MustExist && r.Assert.Forbid {
		return DeclarativeRule{}, fmt.Errorf("%s.assert: must_exist and forbid cannot both be true", ctx)
	}
	if r.Assert != nil && r.Assert.MinCount != nil && r.Assert.MaxCount != nil && *r.Assert.MinCount > *r.Assert.MaxCount {
		return DeclarativeRule{}, fmt.Errorf("%s.assert: min_count (%d) > max_count (%d)", ctx, *r.Assert.MinCount, *r.Assert.MaxCount)
	}
	return r, nil
}

func decodeAssertions(node *coreyaml.Node, ctx string) (*CustomAssertions, error) {
	m, err := coreyaml.ExpectMap(node, ctx)
	if err != nil {
		return nil, err
	}
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if !assertKeys[k] {
			return nil, fmt.Errorf("%s: unknown key %q", ctx, k)
		}
	}
	a := &CustomAssertions{}
	if v := m["must_exist"]; v != nil {
		b, err := coreyaml.BoolValue(v, ctx+".must_exist")
		if err != nil {
			return nil, err
		}
		a.MustExist = b
	}
	if v := m["forbid"]; v != nil {
		b, err := coreyaml.BoolValue(v, ctx+".forbid")
		if err != nil {
			return nil, err
		}
		a.Forbid = b
	}
	if v := m["above_fold"]; v != nil {
		b, err := coreyaml.BoolValue(v, ctx+".above_fold")
		if err != nil {
			return nil, err
		}
		a.AboveFold = b
	}
	if v := m["min_count"]; v != nil {
		n, err := yamlInt(v, ctx+".min_count")
		if err != nil || n < 0 {
			return nil, fmt.Errorf("%s.min_count must be a non-negative integer", ctx)
		}
		a.MinCount = &n
	}
	if v := m["max_count"]; v != nil {
		n, err := yamlInt(v, ctx+".max_count")
		if err != nil || n < 0 {
			return nil, fmt.Errorf("%s.max_count must be a non-negative integer", ctx)
		}
		a.MaxCount = &n
	}
	if v := m["max_lines"]; v != nil {
		n, err := yamlInt(v, ctx+".max_lines")
		if err != nil || n < 1 {
			return nil, fmt.Errorf("%s.max_lines must be a positive integer", ctx)
		}
		a.MaxLines = &n
	}
	for _, pair := range []struct {
		key string
		dst **float64
	}{
		{"max_y_px", &a.MaxYPx},
		{"min_width_px", &a.MinWidthPx},
		{"max_height_px", &a.MaxHeightPx},
		{"min_font_px", &a.MinFontPx},
		{"min_touch_target_px", &a.MinTouchTargetPx},
		{"aligned_top_delta_px", &a.AlignedTopDeltaPx},
	} {
		if v := m[pair.key]; v != nil {
			f, err := yamlFloat(v, ctx+"."+pair.key)
			if err != nil || f < 0 {
				return nil, fmt.Errorf("%s.%s must be a non-negative number", ctx, pair.key)
			}
			*pair.dst = &f
		}
	}
	return a, nil
}

func yamlString(n *coreyaml.Node, label string, required bool) (string, error) {
	if n == nil {
		if required {
			return "", fmt.Errorf("%s is required", label)
		}
		return "", nil
	}
	if n.Kind != coreyaml.Scalar {
		return "", fmt.Errorf("%s must be a string", label)
	}
	s, ok := n.Value.(string)
	if !ok {
		return "", fmt.Errorf("%s must be a string", label)
	}
	if required && strings.TrimSpace(s) == "" {
		return "", fmt.Errorf("%s must not be empty", label)
	}
	return s, nil
}

func yamlStringList(n *coreyaml.Node, label string) ([]string, error) {
	if n == nil || n.Kind != coreyaml.List {
		return nil, fmt.Errorf("%s must be a list of strings", label)
	}
	out := make([]string, 0, len(n.List))
	for i, item := range n.List {
		s, err := yamlString(item, fmt.Sprintf("%s[%d]", label, i), true)
		if err != nil {
			return nil, err
		}
		out = append(out, strings.TrimSpace(s))
	}
	return out, nil
}

func yamlInt(n *coreyaml.Node, label string) (int, error) {
	if n == nil || n.Kind != coreyaml.Scalar {
		return 0, fmt.Errorf("%s must be an integer", label)
	}
	switch v := n.Value.(type) {
	case int:
		return v, nil
	case int64:
		return int(v), nil
	case float64:
		if math.Trunc(v) == v {
			return int(v), nil
		}
		return 0, fmt.Errorf("%s must be an integer", label)
	case string:
		iv, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return 0, fmt.Errorf("%s must be an integer", label)
		}
		return iv, nil
	default:
		return 0, fmt.Errorf("%s must be an integer", label)
	}
}

func yamlFloat(n *coreyaml.Node, label string) (float64, error) {
	if n == nil || n.Kind != coreyaml.Scalar {
		return 0, fmt.Errorf("%s must be a number", label)
	}
	switch v := n.Value.(type) {
	case float64:
		return v, nil
	case int:
		return float64(v), nil
	case int64:
		return float64(v), nil
	case string:
		fv, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return 0, fmt.Errorf("%s must be a number", label)
		}
		return fv, nil
	default:
		return 0, fmt.Errorf("%s must be a number", label)
	}
}

// collectCustomSelectors returns the deduplicated list of CSS selectors needed
// by active declarative rules for the given route, viewport, and scheme.
func collectCustomSelectors(rules []DeclarativeRule, route, viewport, scheme string) []string {
	seen := map[string]bool{}
	var out []string
	for _, r := range rules {
		if r.Selector == "" || !r.matchesScope(route, viewport, scheme) {
			continue
		}
		if !seen[r.Selector] {
			seen[r.Selector] = true
			out = append(out, r.Selector)
		}
	}
	return out
}

func (r DeclarativeRule) matchesScope(route, viewport, scheme string) bool {
	if len(r.Routes) > 0 && !matchesAnyRoutePattern(route, r.Routes) {
		return false
	}
	if len(r.Viewports) > 0 && !slices.Contains(r.Viewports, viewport) {
		return false
	}
	if len(r.Schemes) > 0 && !slices.Contains(r.Schemes, scheme) {
		return false
	}
	return true
}

func matchesAnyRoutePattern(route string, patterns []string) bool {
	norm := normalizeRoutePath(route)
	for _, pat := range patterns {
		pat = strings.TrimSpace(pat)
		if pat == "" || pat == "*" || pat == "/**" {
			return true
		}
		if strings.HasSuffix(pat, "/*") {
			prefix := strings.TrimSuffix(pat, "/*")
			if norm == prefix || strings.HasPrefix(norm, prefix+"/") {
				return true
			}
			continue
		}
		if strings.HasSuffix(pat, "*") {
			prefix := strings.TrimSuffix(pat, "*")
			if strings.HasPrefix(norm, prefix) {
				return true
			}
			continue
		}
		if ok, err := path.Match(pat, norm); err == nil && ok {
			return true
		}
		if normalizeRoutePath(pat) == norm {
			return true
		}
	}
	return false
}

// jsProbeCustomSelectors builds a sandboxed JS expression that measures only
// CSS selector matches (passed as JSON data, never executed as JS code).
func jsProbeCustomSelectors(selectors []string) (string, error) {
	encoded, err := json.Marshal(selectors)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`(() => {
  const selectors = %s;
  const out = {};
  function cssPath(el) {
    if (!el || el.nodeType !== 1) return '';
    if (el.id) return '#' + CSS.escape(el.id);
    const parts = [];
    let cur = el;
    for (let depth = 0; cur && cur.nodeType === 1 && depth < 4; depth++) {
      let s = cur.tagName.toLowerCase();
      if (cur.classList && cur.classList.length > 0) s += '.' + CSS.escape(cur.classList[0]);
      parts.unshift(s);
      cur = cur.parentElement;
    }
    return parts.join(' > ');
  }
  function countLines(el, rect, cs) {
    try {
      const range = document.createRange();
      range.selectNodeContents(el);
      const rects = Array.from(range.getClientRects()).filter(r => r.width >= 1 && r.height >= 1);
      if (rects.length > 0) {
        const bands = [];
        for (const r of rects) {
          if (!bands.some(b => Math.abs(b - r.top) <= Math.max(4, r.height * 0.45))) {
            bands.push(r.top);
          }
        }
        return bands.length;
      }
    } catch (_) {}
    const lh = parseFloat(cs.lineHeight) || (parseFloat(cs.fontSize) || 16) * 1.25;
    return Math.max(1, Math.round(rect.height / Math.max(8, lh)));
  }
  for (const sel of selectors) {
    try {
      const matches = Array.from(document.querySelectorAll(sel));
      const elems = [];
      for (const el of matches) {
        const r = el.getBoundingClientRect();
        const cs = getComputedStyle(el);
        if (r.width < 1 && r.height < 1) continue;
        if (cs.display === 'none' || cs.visibility === 'hidden' || parseFloat(cs.opacity || '1') === 0) continue;
        elems.push({
          selector: cssPath(el),
          tag: el.tagName.toLowerCase(),
          text: (el.innerText || el.textContent || '').trim().replace(/\s+/g, ' ').slice(0, 80),
          rect: { x: r.left, y: r.top, width: r.width, height: r.height },
          font_size: parseFloat(cs.fontSize) || 0,
          line_count: countLines(el, r, cs)
        });
      }
      out[sel] = { elements: elems };
    } catch (err) {
      out[sel] = { error: String(err && err.message ? err.message : err) };
    }
  }
  return JSON.stringify(out);
})()`, string(encoded)), nil
}

// EvaluateDeclarativeRules checks all scoped deterministic YAML rules against snap.
func EvaluateDeclarativeRules(rules []DeclarativeRule, snap *PageSnapshot, mask *NodeMask) []AuditFinding {
	if len(rules) == 0 || snap == nil {
		return nil
	}
	var out []AuditFinding
	hash := snap.LayoutHash()
	vh := float64(snap.Viewport.Height)
	if snap.Hierarchy.ViewportHeight > 0 {
		vh = snap.Hierarchy.ViewportHeight
	}

	for _, r := range rules {
		if r.Assert.isEmpty() || !r.matchesScope(snap.Context.Path, snap.Viewport.Name, snap.Scheme) {
			continue
		}
		res, probed := snap.CustomSelectors[r.Selector]
		if probed && res.Error != "" {
			out = append(out, makeCustomFinding(r, snap, hash, r.Selector,
				fmt.Sprintf("Invalid CSS selector %q", r.Selector),
				fmt.Sprintf("document.querySelectorAll(%q) threw: %s", r.Selector, res.Error),
				"Fix the CSS selector syntax in gofastr.settings.yml under ui_audit.rules."))
			continue
		}
		elems := res.Elements
		a := r.Assert

		if a.MustExist && len(elems) == 0 {
			out = append(out, makeCustomFinding(r, snap, hash, r.Selector,
				nonEmpty(r.Summary, fmt.Sprintf("Required element %q is missing or hidden", r.Selector)),
				fmt.Sprintf("0 visible matches for %q (must_exist=true)", r.Selector),
				nonEmpty(r.FixHint, fmt.Sprintf("Render a visible element matching %q on this route/viewport.", r.Selector))))
			continue
		}
		if a.Forbid && len(elems) > 0 {
			out = append(out, makeCustomFinding(r, snap, hash, nonEmpty(elems[0].Selector, r.Selector),
				nonEmpty(r.Summary, fmt.Sprintf("Forbidden element %q rendered (%d match(es))", r.Selector, len(elems))),
				fmt.Sprintf("found %d visible match(es) for %q (forbid=true; first=%s)", len(elems), r.Selector, elems[0].Selector),
				nonEmpty(r.FixHint, fmt.Sprintf("Remove or hide elements matching %q on this route/viewport.", r.Selector))))
			continue
		}
		if a.MinCount != nil && len(elems) < *a.MinCount {
			out = append(out, makeCustomFinding(r, snap, hash, r.Selector,
				nonEmpty(r.Summary, fmt.Sprintf("Too few matches for %q (%d < %d)", r.Selector, len(elems), *a.MinCount)),
				fmt.Sprintf("matched %d visible element(s) for %q, want at least %d", len(elems), r.Selector, *a.MinCount),
				nonEmpty(r.FixHint, fmt.Sprintf("Ensure at least %d visible element(s) match %q.", *a.MinCount, r.Selector))))
		}
		if a.MaxCount != nil && len(elems) > *a.MaxCount {
			out = append(out, makeCustomFinding(r, snap, hash, nonEmpty(elems[0].Selector, r.Selector),
				nonEmpty(r.Summary, fmt.Sprintf("Too many matches for %q (%d > %d)", r.Selector, len(elems), *a.MaxCount)),
				fmt.Sprintf("matched %d visible element(s) for %q, want at most %d", len(elems), r.Selector, *a.MaxCount),
				nonEmpty(r.FixHint, fmt.Sprintf("Reduce visible elements matching %q to at most %d.", r.Selector, *a.MaxCount))))
		}

		// Per-element geometry assertions.
		if a.AboveFold {
			for _, el := range elems {
				if el.Rect.Y < 0 || el.Rect.Bottom() > vh+24 {
					out = append(out, makeCustomFinding(r, snap, hash, nonEmpty(el.Selector, r.Selector),
						nonEmpty(r.Summary, fmt.Sprintf("Element %q falls outside the above-the-fold viewport", r.Selector)),
						fmt.Sprintf("%s bottom=%.0fpx exceeds viewport height %.0fpx (top=%.0fpx)", el.Selector, el.Rect.Bottom(), vh, el.Rect.Y),
						nonEmpty(r.FixHint, "Move or tighten preceding content so this element sits completely above the fold.")))
					break
				}
			}
		}
		if a.MaxYPx != nil {
			for _, el := range elems {
				if el.Rect.Y > *a.MaxYPx {
					out = append(out, makeCustomFinding(r, snap, hash, nonEmpty(el.Selector, r.Selector),
						nonEmpty(r.Summary, fmt.Sprintf("Element %q starts too low (y=%.0fpx > %.0fpx)", r.Selector, el.Rect.Y, *a.MaxYPx)),
						fmt.Sprintf("%s top=%.0fpx exceeds max_y_px=%.0fpx", el.Selector, el.Rect.Y, *a.MaxYPx),
						nonEmpty(r.FixHint, "Tighten above-the-fold chrome so this element begins higher on the page.")))
					break
				}
			}
		}
		if a.MinWidthPx != nil {
			for _, el := range elems {
				if el.Rect.Width < *a.MinWidthPx {
					out = append(out, makeCustomFinding(r, snap, hash, nonEmpty(el.Selector, r.Selector),
						nonEmpty(r.Summary, fmt.Sprintf("Element %q is too narrow (%.0fpx < %.0fpx)", r.Selector, el.Rect.Width, *a.MinWidthPx)),
						fmt.Sprintf("%s width=%.0fpx is below min_width_px=%.0fpx", el.Selector, el.Rect.Width, *a.MinWidthPx),
						nonEmpty(r.FixHint, "Increase minimum inline width or allow sibling controls to wrap cleanly.")))
					break
				}
			}
		}
		if a.MaxHeightPx != nil {
			for _, el := range elems {
				if el.Rect.Height > *a.MaxHeightPx {
					out = append(out, makeCustomFinding(r, snap, hash, nonEmpty(el.Selector, r.Selector),
						nonEmpty(r.Summary, fmt.Sprintf("Element %q is too tall (%.0fpx > %.0fpx)", r.Selector, el.Rect.Height, *a.MaxHeightPx)),
						fmt.Sprintf("%s height=%.0fpx exceeds max_height_px=%.0fpx", el.Selector, el.Rect.Height, *a.MaxHeightPx),
						nonEmpty(r.FixHint, "Reduce vertical bloat or collapse secondary controls into a disclosure/drawer.")))
					break
				}
			}
		}
		if a.MaxLines != nil {
			for _, el := range elems {
				if el.LineCount > *a.MaxLines {
					out = append(out, makeCustomFinding(r, snap, hash, nonEmpty(el.Selector, r.Selector),
						nonEmpty(r.Summary, fmt.Sprintf("Element %q wraps to %d lines (max %d)", r.Selector, el.LineCount, *a.MaxLines)),
						fmt.Sprintf("%s rendered %d line(s) > max_lines=%d (%q)", el.Selector, el.LineCount, *a.MaxLines, el.Text),
						nonEmpty(r.FixHint, "Tighten copy length, widen the track, or apply line clamping so text stays within the line budget.")))
					break
				}
			}
		}
		if a.MinFontPx != nil {
			for _, el := range elems {
				if el.FontSize > 0 && el.FontSize < *a.MinFontPx {
					out = append(out, makeCustomFinding(r, snap, hash, nonEmpty(el.Selector, r.Selector),
						nonEmpty(r.Summary, fmt.Sprintf("Element %q font size %.1fpx is below %.1fpx", r.Selector, el.FontSize, *a.MinFontPx)),
						fmt.Sprintf("%s computed font-size=%.1fpx < min_font_px=%.1fpx", el.Selector, el.FontSize, *a.MinFontPx),
						nonEmpty(r.FixHint, "Increase typography token size to meet legibility floor.")))
					break
				}
			}
		}
		if a.MinTouchTargetPx != nil {
			for _, el := range elems {
				if el.Rect.Width < *a.MinTouchTargetPx || el.Rect.Height < *a.MinTouchTargetPx {
					out = append(out, makeCustomFinding(r, snap, hash, nonEmpty(el.Selector, r.Selector),
						nonEmpty(r.Summary, fmt.Sprintf("Element %q touch target %.0fx%.0fpx is below %.0fpx", r.Selector, el.Rect.Width, el.Rect.Height, *a.MinTouchTargetPx)),
						fmt.Sprintf("%s box=%.0fx%.0fpx < min_touch_target_px=%.0fpx", el.Selector, el.Rect.Width, el.Rect.Height, *a.MinTouchTargetPx),
						nonEmpty(r.FixHint, "Ensure interactive controls have sufficient hit area (e.g. 44x44px on touch viewports).")))
					break
				}
			}
		}
		if a.AlignedTopDeltaPx != nil && len(elems) >= 2 {
			// Compare elements that sit horizontally side-by-side (different x, roughly same row band).
			var worstDelta float64
			var worstA, worstB CustomSelectorElement
			for i := 0; i < len(elems); i++ {
				for j := i + 1; j < len(elems); j++ {
					ea, eb := elems[i], elems[j]
					if math.Abs(ea.Rect.X-eb.Rect.X) < 32 {
						continue
					}
					// Only compare siblings whose vertical bands overlap (same visual row).
					if ea.Rect.Bottom() <= eb.Rect.Y || eb.Rect.Bottom() <= ea.Rect.Y {
						continue
					}
					d := math.Abs(ea.Rect.Y - eb.Rect.Y)
					if d > *a.AlignedTopDeltaPx && d > worstDelta {
						worstDelta = d
						worstA, worstB = ea, eb
					}
				}
			}
			if worstDelta > *a.AlignedTopDeltaPx {
				out = append(out, makeCustomFinding(r, snap, hash, nonEmpty(worstA.Selector, r.Selector),
					nonEmpty(r.Summary, fmt.Sprintf("Sibling %q elements misaligned vertically by %.0fpx (max %.0fpx)", r.Selector, worstDelta, *a.AlignedTopDeltaPx)),
					fmt.Sprintf("%s top=%.0fpx vs %s top=%.0fpx (delta=%.0fpx > aligned_top_delta_px=%.0fpx)",
						worstA.Selector, worstA.Rect.Y, worstB.Selector, worstB.Rect.Y, worstDelta, *a.AlignedTopDeltaPx),
					nonEmpty(r.FixHint, "Align sibling elements on one shared horizontal baseline or normalize preceding header heights.")))
			}
		}
	}
	return out
}

func makeCustomFinding(r DeclarativeRule, snap *PageSnapshot, hash, selector, summary, evidence, fixHint string) AuditFinding {
	return AuditFinding{
		RuleID:         r.ID,
		Kind:           nonEmpty(r.Kind, "defect"),
		Advisory:       r.IsAdvisory(),
		Severity:       r.Severity,
		Route:          snap.Context.Path,
		Viewport:       snap.Viewport.Name,
		Scheme:         snap.Scheme,
		Selector:       selector,
		SourceFile:     snap.Context.SourceFile,
		Summary:        summary,
		Evidence:       evidence,
		FixHint:        fixHint,
		Stage:          StageCustomRule,
		Confidence:     1.0,
		LayoutHash:     hash,
		ScreenshotPath: snap.ScreenshotPath,
	}
}

// evaluateCustomPromptRules runs optional Tier 2 BYO-LLM subjective custom rules.
// In offline mode (byo == nil) these rules are cleanly skipped without error.
func evaluateCustomPromptRules(ctx context.Context, rules []DeclarativeRule, snap *PageSnapshot, mask *NodeMask, basePrompt string, byo NeuralAuditor) ([]AuditFinding, []AuditTrace) {
	var findings []AuditFinding
	var traces []AuditTrace
	hash := snap.LayoutHash()
	for _, r := range rules {
		if r.Prompt == "" || !r.matchesScope(snap.Context.Path, snap.Viewport.Name, snap.Scheme) {
			continue
		}
		if byo == nil {
			traces = append(traces, AuditTrace{
				Stage:    StageCustomRule,
				Model:    "custom:" + r.ID,
				Decision: "SKIP",
				Reason:   "custom_prompt_skipped_offline (pass --llm-url/--llm-model to evaluate subjective prompt rules)",
			})
			continue
		}
		t0 := time.Now()
		customPrompt := fmt.Sprintf(
			"Evaluate this project-specific UI rule (%s): %s\nReply ONLY with:\n  PASS: <short reason>\nor\n  ISSUE:\n  rule=%s node=<$NODEk|none> severity=%s reason=<short reason>\n\n%s",
			r.ID, r.Prompt, r.ID, r.Severity, basePrompt,
		)
		res, err := byo.AuditLayout(ctx, customPrompt, snap)
		if err != nil {
			traces = append(traces, AuditTrace{
				Stage:     StageBYOLLM,
				Model:     "custom:" + r.ID,
				Decision:  "ERROR",
				LatencyMs: time.Since(t0).Milliseconds(),
				Reason:    err.Error(),
			})
			continue
		}
		// Parse response accepting this rule's custom ID and verifying any referenced $NODEk slot.
		tag, slot, reason := parseCustomPromptResponse(res.RawText)
		traces = append(traces, AuditTrace{
			Stage:      StageBYOLLM,
			Model:      nonEmpty(res.ModelName, "byo-llm"),
			Decision:   tag,
			Confidence: res.Confidence,
			LatencyMs:  time.Since(t0).Milliseconds(),
			Reason:     reason,
		})
		if tag != "ISSUE" {
			continue
		}
		sel := r.Selector
		if slot != "" && slot != "none" {
			n, _, ok := mask.LookupNode(slot)
			if !ok {
				// Reject hallucinated slot reference cleanly.
				traces[len(traces)-1].Decision = "REJECTED"
				traces[len(traces)-1].Reason = fmt.Sprintf("verifier rejected unknown slot %q", slot)
				continue
			}
			sel = n.Selector
		}
		f := makeCustomFinding(r, snap, hash, sel,
			nonEmpty(r.Summary, nonEmpty(reason, fmt.Sprintf("Custom rule %s flagged this page", r.ID))),
			fmt.Sprintf("BYO-LLM custom prompt rule %s: %s", r.ID, nonEmpty(reason, "violation reported")),
			nonEmpty(r.FixHint, "Review the flagged region against the custom rule prompt."))
		f.NodeSlot = slot
		f.Stage = StageBYOLLM
		f.Confidence = res.Confidence
		findings = append(findings, f)
	}
	return findings, traces
}

func parseCustomPromptResponse(raw string) (tag, slot, reason string) {
	text := strings.TrimSpace(raw)
	upper := strings.ToUpper(text)
	if strings.HasPrefix(upper, "PASS:") {
		return "PASS", "", strings.TrimSpace(text[5:])
	}
	if !strings.HasPrefix(upper, "ISSUE:") {
		return "PASS", "", "unrecognized output"
	}
	slot = "none"
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.EqualFold(line, "ISSUE:") {
			continue
		}
		if idx := strings.Index(line, "node="); idx >= 0 {
			rest := line[idx+5:]
			if sp := strings.IndexAny(rest, " \t"); sp >= 0 {
				slot = rest[:sp]
			} else {
				slot = rest
			}
		}
		if idx := strings.Index(line, "reason="); idx >= 0 {
			reason = strings.TrimSpace(line[idx+7:])
		}
	}
	return "ISSUE", slot, reason
}
