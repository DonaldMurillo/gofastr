package uiaudit

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/url"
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
type AuditThresholds struct {
	TableClipMinViewportPx int     `json:"table_clip_min_viewport_px,omitempty"`
	MaxControlsFoldRatio   float64 `json:"max_controls_fold_ratio,omitempty"`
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

// RuleSetConfig is the decoded ui_audit configuration loaded from settings or --rules YAML.
type RuleSetConfig struct {
	Thresholds AuditThresholds   `json:"thresholds,omitempty"`
	Rules      []DeclarativeRule `json:"rules,omitempty"`
	Taste      *TasteProfile     `json:"taste,omitempty"`
}

// DeclarativeRule defines one user-authored UI rule in YAML.
type DeclarativeRule struct {
	ID        string            `json:"id"`
	Kind      string            `json:"kind,omitempty"`
	Blocking  *bool             `json:"blocking,omitempty"`
	Routes    []string          `json:"routes,omitempty"`
	Viewports []string          `json:"viewports,omitempty"`
	Schemes   []string          `json:"schemes,omitempty"`
	Selector  string            `json:"selector,omitempty"`
	Severity  Severity          `json:"severity,omitempty"`
	Summary   string            `json:"summary,omitempty"`
	FixHint   string            `json:"fix,omitempty"`
	Prompt    string            `json:"prompt,omitempty"`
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

// IsValidCustomRuleID reports whether id is a well-formed custom rule identifier.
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

// LoadRuleSetFromProject loads the ui_audit section from gofastr.settings.yml if present.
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
	validViewportNames = map[string]bool{"desktop": true, "tablet": true, "mobile": true, "narrow": true}
	validSchemeNames   = map[string]bool{"light": true, "dark": true}
)

func validateAllowedMapKeys(m map[string]*coreyaml.Node, allowed map[string]bool, ctx string) error {
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if !allowed[k] {
			return fmt.Errorf("%s: unknown key %q", ctx, k)
		}
	}
	return nil
}

func decodeRuleSetNode(node *coreyaml.Node, ctx string) (*RuleSetConfig, error) {
	m, err := coreyaml.ExpectMap(node, ctx)
	if err != nil {
		return nil, err
	}
	if err := validateAllowedMapKeys(m, ruleSetKeys, ctx); err != nil {
		return nil, err
	}
	out := &RuleSetConfig{}
	if hasTasteRuleSetKeys(m) {
		tp, err := decodeTasteProfileSubset(m, ctx)
		if err != nil {
			return nil, err
		}
		out.Taste = tp
	}
	if tn := m["thresholds"]; tn != nil {
		th, err := decodeThresholdsNode(tn, ctx+".thresholds")
		if err != nil {
			return nil, err
		}
		out.Thresholds = th
	}
	if rn := m["rules"]; rn != nil {
		rules, err := decodeRuleListNode(rn, ctx)
		if err != nil {
			return nil, err
		}
		out.Rules = rules
	}
	return out, nil
}

func hasTasteRuleSetKeys(m map[string]*coreyaml.Node) bool {
	for k := range m {
		if k != "thresholds" && k != "rules" {
			return true
		}
	}
	return false
}

func decodeThresholdsNode(node *coreyaml.Node, ctx string) (AuditThresholds, error) {
	tm, err := coreyaml.ExpectMap(node, ctx)
	if err != nil {
		return AuditThresholds{}, err
	}
	if err := validateAllowedMapKeys(tm, thresholdKeys, ctx); err != nil {
		return AuditThresholds{}, err
	}
	var out AuditThresholds
	if v := tm["table_clip_min_viewport_px"]; v != nil {
		n, err := yamlInt(v, ctx+".table_clip_min_viewport_px")
		if err != nil || n < 320 || n > 3840 {
			return AuditThresholds{}, fmt.Errorf("%s.table_clip_min_viewport_px must be an integer between 320 and 3840", ctx)
		}
		out.TableClipMinViewportPx = n
	}
	if v := tm["max_controls_fold_ratio"]; v != nil {
		f, err := yamlFloat(v, ctx+".max_controls_fold_ratio")
		if err != nil || f <= 0.05 || f >= 1.0 {
			return AuditThresholds{}, fmt.Errorf("%s.max_controls_fold_ratio must be a number in (0.05, 1.0)", ctx)
		}
		out.MaxControlsFoldRatio = f
	}
	return out, nil
}

func decodeRuleListNode(rn *coreyaml.Node, ctx string) ([]DeclarativeRule, error) {
	if rn.Kind != coreyaml.List {
		return nil, fmt.Errorf("%s.rules must be a list", ctx)
	}
	seen := make(map[string]bool, len(rn.List))
	rules := make([]DeclarativeRule, 0, len(rn.List))
	for i, item := range rn.List {
		r, err := decodeDeclarativeRule(item, fmt.Sprintf("%s.rules[%d]", ctx, i))
		if err != nil {
			return nil, err
		}
		if seen[r.ID] {
			return nil, fmt.Errorf("%s.rules[%d]: duplicate rule id %q", ctx, i, r.ID)
		}
		seen[r.ID] = true
		rules = append(rules, r)
	}
	return rules, nil
}

func decodeDeclarativeRule(node *coreyaml.Node, ctx string) (DeclarativeRule, error) {
	m, err := coreyaml.ExpectMap(node, ctx)
	if err != nil {
		return DeclarativeRule{}, err
	}
	if err := validateAllowedMapKeys(m, ruleKeys, ctx); err != nil {
		return DeclarativeRule{}, err
	}
	r := DeclarativeRule{Kind: "defect", Severity: SeverityMedium}
	if err := decodeRuleIdentity(m, &r, ctx); err != nil {
		return DeclarativeRule{}, err
	}
	if err := decodeRuleScopes(m, &r, ctx); err != nil {
		return DeclarativeRule{}, err
	}
	if err := decodeRuleTextAndAssert(m, &r, ctx); err != nil {
		return DeclarativeRule{}, err
	}
	if err := validateDeclarativeRule(r, ctx); err != nil {
		return DeclarativeRule{}, err
	}
	return r, nil
}

func decodeRuleIdentity(m map[string]*coreyaml.Node, r *DeclarativeRule, ctx string) error {
	id, err := yamlString(m["id"], ctx+".id", true)
	if err != nil {
		return err
	}
	if !IsValidCustomRuleID(id) {
		return fmt.Errorf("%s.id %q must start with [a-z0-9] and contain only [a-z0-9._-]", ctx, id)
	}
	r.ID = id
	if m["kind"] != nil {
		kind, err := yamlString(m["kind"], ctx+".kind", true)
		if err != nil {
			return err
		}
		if kind != "defect" && kind != "taste" {
			return fmt.Errorf("%s.kind must be \"defect\" or \"taste\"", ctx)
		}
		r.Kind = kind
	}
	if m["blocking"] != nil {
		b, err := coreyaml.BoolValue(m["blocking"], ctx+".blocking")
		if err != nil {
			return err
		}
		r.Blocking = &b
	}
	return nil
}

func decodeRuleScopes(m map[string]*coreyaml.Node, r *DeclarativeRule, ctx string) error {
	if m["routes"] != nil {
		list, err := yamlStringList(m["routes"], ctx+".routes")
		if err != nil {
			return err
		}
		r.Routes = list
	}
	if m["viewports"] != nil {
		list, err := decodeValidatedStringList(m["viewports"], ctx+".viewports", validViewportNames, "unknown viewport %q (want desktop, tablet, mobile, narrow)")
		if err != nil {
			return err
		}
		r.Viewports = list
	}
	if m["schemes"] != nil {
		list, err := decodeValidatedStringList(m["schemes"], ctx+".schemes", validSchemeNames, "unknown scheme %q (want light or dark)")
		if err != nil {
			return err
		}
		r.Schemes = list
	}
	return nil
}

func decodeValidatedStringList(node *coreyaml.Node, label string, allowed map[string]bool, errMsgFmt string) ([]string, error) {
	list, err := yamlStringList(node, label)
	if err != nil {
		return nil, err
	}
	for _, v := range list {
		if !allowed[v] {
			return nil, fmt.Errorf("%s: "+errMsgFmt, label, v)
		}
	}
	return list, nil
}

func decodeRuleTextAndAssert(m map[string]*coreyaml.Node, r *DeclarativeRule, ctx string) error {
	for _, pair := range []struct {
		key string
		dst *string
	}{
		{"selector", &r.Selector},
		{"summary", &r.Summary},
		{"fix", &r.FixHint},
		{"prompt", &r.Prompt},
	} {
		if m[pair.key] != nil {
			s, err := yamlString(m[pair.key], ctx+"."+pair.key, false)
			if err != nil {
				return err
			}
			*pair.dst = strings.TrimSpace(s)
		}
	}
	if m["severity"] != nil {
		sv, err := yamlString(m["severity"], ctx+".severity", true)
		if err != nil {
			return err
		}
		switch Severity(sv) {
		case SeverityHigh, SeverityMedium, SeverityLow:
			r.Severity = Severity(sv)
		default:
			return fmt.Errorf("%s.severity must be high, medium, or low", ctx)
		}
	}
	if m["assert"] != nil {
		a, err := decodeAssertions(m["assert"], ctx+".assert")
		if err != nil {
			return err
		}
		r.Assert = a
	}
	return nil
}

func validateDeclarativeRule(r DeclarativeRule, ctx string) error {
	if r.Assert.isEmpty() && r.Prompt == "" {
		return fmt.Errorf("%s: rule must specify at least one assertion in assert: or a Tier 2 prompt:", ctx)
	}
	if !r.Assert.isEmpty() && r.Selector == "" {
		return fmt.Errorf("%s: selector is required when assert: is set", ctx)
	}
	if r.Assert != nil && r.Assert.MustExist && r.Assert.Forbid {
		return fmt.Errorf("%s.assert: must_exist and forbid cannot both be true", ctx)
	}
	if r.Assert != nil && r.Assert.MinCount != nil && r.Assert.MaxCount != nil && *r.Assert.MinCount > *r.Assert.MaxCount {
		return fmt.Errorf("%s.assert: min_count (%d) > max_count (%d)", ctx, *r.Assert.MinCount, *r.Assert.MaxCount)
	}
	return nil
}

func decodeAssertions(node *coreyaml.Node, ctx string) (*CustomAssertions, error) {
	m, err := coreyaml.ExpectMap(node, ctx)
	if err != nil {
		return nil, err
	}
	if err := validateAllowedMapKeys(m, assertKeys, ctx); err != nil {
		return nil, err
	}
	a := &CustomAssertions{}
	if err := decodeAssertionBools(m, a, ctx); err != nil {
		return nil, err
	}
	if err := decodeAssertionInts(m, a, ctx); err != nil {
		return nil, err
	}
	if err := decodeAssertionFloats(m, a, ctx); err != nil {
		return nil, err
	}
	return a, nil
}

func decodeAssertionBools(m map[string]*coreyaml.Node, a *CustomAssertions, ctx string) error {
	for _, pair := range []struct {
		key string
		dst *bool
	}{
		{"must_exist", &a.MustExist},
		{"forbid", &a.Forbid},
		{"above_fold", &a.AboveFold},
	} {
		if v := m[pair.key]; v != nil {
			b, err := coreyaml.BoolValue(v, ctx+"."+pair.key)
			if err != nil {
				return err
			}
			*pair.dst = b
		}
	}
	return nil
}

func decodeAssertionInts(m map[string]*coreyaml.Node, a *CustomAssertions, ctx string) error {
	for _, spec := range []struct {
		key    string
		dst    **int
		minVal int
		errMsg string
	}{
		{"min_count", &a.MinCount, 0, "must be a non-negative integer"},
		{"max_count", &a.MaxCount, 0, "must be a non-negative integer"},
		{"max_lines", &a.MaxLines, 1, "must be a positive integer"},
	} {
		if v := m[spec.key]; v != nil {
			n, err := yamlInt(v, ctx+"."+spec.key)
			if err != nil || n < spec.minVal {
				return fmt.Errorf("%s.%s %s", ctx, spec.key, spec.errMsg)
			}
			*spec.dst = &n
		}
	}
	return nil
}

func decodeAssertionFloats(m map[string]*coreyaml.Node, a *CustomAssertions, ctx string) error {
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
				return fmt.Errorf("%s.%s must be a non-negative number", ctx, pair.key)
			}
			*pair.dst = &f
		}
	}
	return nil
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

// rulesThatMatchedNothing lists the rules whose scope left them out of the whole
// run. A narrowed run does this on purpose, so none of them blocks.
func rulesThatMatchedNothing(rules []DeclarativeRule, nodes []AuditNode) []NotChecked {
	var out []NotChecked
	for _, r := range rules {
		if slices.ContainsFunc(nodes, func(n AuditNode) bool { return r.matchesScope(n.Route, n.Viewport, n.Scheme) }) {
			continue
		}
		reason := "its viewports and schemes match no audited page"
		if !slices.ContainsFunc(nodes, func(n AuditNode) bool { return matchesAnyRoutePattern(n.Route, r.Routes) }) {
			reason = "its routes (" + strings.Join(r.Routes, ", ") + ") match no audited page"
		}
		out = append(out, NotChecked{Check: r.ID, Reason: reason})
	}
	return out
}

func matchesAnyRoutePattern(route string, patterns []string) bool {
	norm := routePathOnly(route)
	// A pattern may be written as the path reads, /café, or as it is escaped.
	readable, err := url.PathUnescape(norm)
	if err != nil {
		readable = norm
	}
	for _, pat := range patterns {
		pat = strings.TrimSpace(pat)
		if matchesSingleRoutePattern(norm, pat) || matchesSingleRoutePattern(readable, pat) {
			return true
		}
	}
	return false
}

func matchesSingleRoutePattern(norm, pat string) bool {
	if pat == "" || pat == "*" {
		return true
	}
	// A trailing /* already covers every depth, so /** means the same.
	if prefix, ok := strings.CutSuffix(pat, "/**"); ok {
		pat = prefix + "/*"
	}
	if prefix, ok := strings.CutSuffix(pat, "/*"); ok {
		return norm == prefix || strings.HasPrefix(norm, prefix+"/")
	}
	if prefix, ok := strings.CutSuffix(pat, "*"); ok {
		return strings.HasPrefix(norm, prefix)
	}
	if ok, err := path.Match(pat, norm); err == nil && ok {
		return true
	}
	return routePathOnly(pat) == norm
}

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
		out = append(out, evaluateSingleDeclarativeRule(r, snap, hash, vh)...)
	}
	return out
}

func evaluateSingleDeclarativeRule(r DeclarativeRule, snap *PageSnapshot, hash string, vh float64) []AuditFinding {
	res, probed := snap.CustomSelectors[r.Selector]
	if probed && res.Error != "" {
		return []AuditFinding{makeCustomFinding(r, snap, hash, r.Selector,
			fmt.Sprintf("Invalid CSS selector %q", r.Selector),
			fmt.Sprintf("document.querySelectorAll(%q) threw: %s", r.Selector, res.Error),
			"Fix the CSS selector syntax in gofastr.settings.yml under ui_audit.rules.",
			Measurement{Metric: "invalid_selector"})}
	}
	elems := res.Elements
	countFindings, stop := evaluateRuleCountAssertions(r, snap, hash, elems)
	if stop {
		return countFindings
	}
	out := append(countFindings, evaluateRuleDimensionAssertions(r, snap, hash, vh, elems)...)
	out = append(out, evaluateRuleTypographyAndAlignAssertions(r, snap, hash, elems)...)
	return out
}

func evaluateRuleCountAssertions(r DeclarativeRule, snap *PageSnapshot, hash string, elems []CustomSelectorElement) ([]AuditFinding, bool) {
	a := r.Assert
	if a.MustExist && len(elems) == 0 {
		return []AuditFinding{makeCustomFinding(r, snap, hash, r.Selector,
			nonEmpty(r.Summary, fmt.Sprintf("Required element %q is missing or hidden", r.Selector)),
			fmt.Sprintf("0 visible matches for %q (must_exist=true)", r.Selector),
			nonEmpty(r.FixHint, fmt.Sprintf("Render a visible element matching %q on this route/viewport.", r.Selector)),
			Measurement{Metric: "must_exist"})}, true
	}
	if a.Forbid && len(elems) > 0 {
		return []AuditFinding{makeCustomFinding(r, snap, hash, nonEmpty(elems[0].Selector, r.Selector),
			nonEmpty(r.Summary, fmt.Sprintf("Forbidden element %q rendered (%d match(es))", r.Selector, len(elems))),
			fmt.Sprintf("found %d visible match(es) for %q (forbid=true; first=%s)", len(elems), r.Selector, elems[0].Selector),
			nonEmpty(r.FixHint, fmt.Sprintf("Remove or hide elements matching %q on this route/viewport.", r.Selector)),
			Measurement{Metric: "forbid", Count: len(elems)})}, true
	}
	var out []AuditFinding
	if a.MinCount != nil && len(elems) < *a.MinCount {
		out = append(out, makeCustomFinding(r, snap, hash, r.Selector,
			nonEmpty(r.Summary, fmt.Sprintf("Too few matches for %q (%d < %d)", r.Selector, len(elems), *a.MinCount)),
			fmt.Sprintf("matched %d visible element(s) for %q, want at least %d", len(elems), r.Selector, *a.MinCount),
			nonEmpty(r.FixHint, fmt.Sprintf("Ensure at least %d visible element(s) match %q.", *a.MinCount, r.Selector)),
			Measurement{Metric: "min_count", Size: float64(*a.MinCount - len(elems))}))
	}
	if a.MaxCount != nil && len(elems) > *a.MaxCount {
		out = append(out, makeCustomFinding(r, snap, hash, nonEmpty(elems[0].Selector, r.Selector),
			nonEmpty(r.Summary, fmt.Sprintf("Too many matches for %q (%d > %d)", r.Selector, len(elems), *a.MaxCount)),
			fmt.Sprintf("matched %d visible element(s) for %q, want at most %d", len(elems), r.Selector, *a.MaxCount),
			nonEmpty(r.FixHint, fmt.Sprintf("Reduce visible elements matching %q to at most %d.", r.Selector, *a.MaxCount)),
			Measurement{Metric: "max_count", Size: float64(len(elems) - *a.MaxCount)}))
	}
	return out, false
}

// firstElementViolation describes the first element past the limit and measures
// all of them: how many there are, and how far past the worst one is.
func firstElementViolation(r DeclarativeRule, snap *PageSnapshot, hash string, elems []CustomSelectorElement, metric string,
	excess func(CustomSelectorElement) float64,
	describe func(CustomSelectorElement) (summary, evidence, fix string),
) (AuditFinding, bool) {
	first := -1
	m := Measurement{Metric: metric}
	for i, el := range elems {
		past := excess(el)
		if past <= 0 {
			continue
		}
		if first < 0 {
			first = i
		}
		m.Count++
		m.Size = max(m.Size, past)
	}
	if first < 0 {
		return AuditFinding{}, false
	}
	el := elems[first]
	summary, evidence, fix := describe(el)
	if m.Count > 1 {
		evidence += fmt.Sprintf(" (first of %d such elements)", m.Count)
	}
	return makeCustomFinding(r, snap, hash, nonEmpty(el.Selector, r.Selector),
		nonEmpty(r.Summary, summary), evidence, nonEmpty(r.FixHint, fix), m), true
}

func appendElementAssertion(out *[]AuditFinding, r DeclarativeRule, snap *PageSnapshot, hash string, elems []CustomSelectorElement,
	active bool, metric string,
	excess func(CustomSelectorElement) float64,
	describe func(CustomSelectorElement) (summary, evidence, fix string),
) {
	if !active {
		return
	}
	if f, ok := firstElementViolation(r, snap, hash, elems, metric, excess, describe); ok {
		*out = append(*out, f)
	}
}

type dimThresholdCheck struct {
	metric     string
	limit      *float64
	value      func(DOMRect) float64
	isMin      bool
	summaryFmt string
	evFmt      string
	fixHint    string
}

func evaluateRuleDimensionAssertions(r DeclarativeRule, snap *PageSnapshot, hash string, vh float64, elems []CustomSelectorElement) []AuditFinding {
	a := r.Assert
	var out []AuditFinding
	appendElementAssertion(&out, r, snap, hash, elems, a.AboveFold, "above_fold",
		func(el CustomSelectorElement) float64 { return max(-el.Rect.Y, el.Rect.Bottom()-(vh+24)) },
		func(el CustomSelectorElement) (string, string, string) {
			return fmt.Sprintf("Element %q falls outside the above-the-fold viewport", r.Selector),
				fmt.Sprintf("%s bottom=%.0fpx exceeds viewport height %.0fpx (top=%.0fpx)", el.Selector, el.Rect.Bottom(), vh, el.Rect.Y),
				"Move or tighten preceding content so this element sits completely above the fold."
		})
	checks := []dimThresholdCheck{
		{
			metric:     "max_y_px",
			limit:      a.MaxYPx,
			value:      func(rc DOMRect) float64 { return rc.Y },
			summaryFmt: "Element %q starts too low (y=%.0fpx > %.0fpx)",
			evFmt:      "%s top=%.0fpx exceeds max_y_px=%.0fpx",
			fixHint:    "Tighten above-the-fold chrome so this element begins higher on the page.",
		},
		{
			metric:     "min_width_px",
			limit:      a.MinWidthPx,
			value:      func(rc DOMRect) float64 { return rc.Width },
			isMin:      true,
			summaryFmt: "Element %q is too narrow (%.0fpx < %.0fpx)",
			evFmt:      "%s width=%.0fpx is below min_width_px=%.0fpx",
			fixHint:    "Increase minimum inline width or allow sibling controls to wrap cleanly.",
		},
		{
			metric:     "max_height_px",
			limit:      a.MaxHeightPx,
			value:      func(rc DOMRect) float64 { return rc.Height },
			summaryFmt: "Element %q is too tall (%.0fpx > %.0fpx)",
			evFmt:      "%s height=%.0fpx exceeds max_height_px=%.0fpx",
			fixHint:    "Reduce vertical bloat or collapse secondary controls into a disclosure/drawer.",
		},
	}
	for _, chk := range checks {
		if f, ok := evalDimThresholdCheck(r, snap, hash, elems, chk); ok {
			out = append(out, f)
		}
	}
	return out
}

func evalDimThresholdCheck(r DeclarativeRule, snap *PageSnapshot, hash string, elems []CustomSelectorElement, chk dimThresholdCheck) (AuditFinding, bool) {
	if chk.limit == nil {
		return AuditFinding{}, false
	}
	lim := *chk.limit
	return firstElementViolation(r, snap, hash, elems, chk.metric,
		func(el CustomSelectorElement) float64 {
			v := chk.value(el.Rect)
			if chk.isMin {
				return lim - v
			}
			return v - lim
		},
		func(el CustomSelectorElement) (string, string, string) {
			v := chk.value(el.Rect)
			return fmt.Sprintf(chk.summaryFmt, r.Selector, v, lim),
				fmt.Sprintf(chk.evFmt, el.Selector, v, lim),
				chk.fixHint
		})
}

func evaluateRuleTypographyAndAlignAssertions(r DeclarativeRule, snap *PageSnapshot, hash string, elems []CustomSelectorElement) []AuditFinding {
	a := r.Assert
	var out []AuditFinding
	appendElementAssertion(&out, r, snap, hash, elems, a.MaxLines != nil, "max_lines",
		func(el CustomSelectorElement) float64 { return float64(el.LineCount - *a.MaxLines) },
		func(el CustomSelectorElement) (string, string, string) {
			return fmt.Sprintf("Element %q wraps to %d lines (max %d)", r.Selector, el.LineCount, *a.MaxLines),
				fmt.Sprintf("%s rendered %d line(s) > max_lines=%d (%q)", el.Selector, el.LineCount, *a.MaxLines, el.Text),
				"Tighten copy length, widen the track, or apply line clamping so text stays within the line budget."
		})
	appendElementAssertion(&out, r, snap, hash, elems, a.MinFontPx != nil, "min_font_px",
		func(el CustomSelectorElement) float64 {
			if el.FontSize <= 0 {
				return 0
			}
			return *a.MinFontPx - el.FontSize
		},
		func(el CustomSelectorElement) (string, string, string) {
			return fmt.Sprintf("Element %q font size %.1fpx is below %.1fpx", r.Selector, el.FontSize, *a.MinFontPx),
				fmt.Sprintf("%s computed font-size=%.1fpx < min_font_px=%.1fpx", el.Selector, el.FontSize, *a.MinFontPx),
				"Increase typography token size to meet legibility floor."
		})
	appendElementAssertion(&out, r, snap, hash, elems, a.MinTouchTargetPx != nil, "min_touch_target_px",
		func(el CustomSelectorElement) float64 {
			return *a.MinTouchTargetPx - min(el.Rect.Width, el.Rect.Height)
		},
		func(el CustomSelectorElement) (string, string, string) {
			return fmt.Sprintf("Element %q touch target %.0fx%.0fpx is below %.0fpx", r.Selector, el.Rect.Width, el.Rect.Height, *a.MinTouchTargetPx),
				fmt.Sprintf("%s box=%.0fx%.0fpx < min_touch_target_px=%.0fpx", el.Selector, el.Rect.Width, el.Rect.Height, *a.MinTouchTargetPx),
				"Ensure interactive controls have sufficient hit area (e.g. 44x44px on touch viewports)."
		})
	if a.AlignedTopDeltaPx != nil && len(elems) >= 2 {
		if f, ok := evaluateAlignedTopDelta(r, snap, hash, elems, *a.AlignedTopDeltaPx); ok {
			out = append(out, f)
		}
	}
	return out
}

func evaluateAlignedTopDelta(r DeclarativeRule, snap *PageSnapshot, hash string, elems []CustomSelectorElement, maxDelta float64) (AuditFinding, bool) {
	worstDelta, misaligned, worstA, worstB := findWorstRowTopDelta(elems, maxDelta)
	if worstDelta <= maxDelta {
		return AuditFinding{}, false
	}
	return makeCustomFinding(r, snap, hash, nonEmpty(worstA.Selector, r.Selector),
		nonEmpty(r.Summary, fmt.Sprintf("Sibling %q elements misaligned vertically by %.0fpx (max %.0fpx)", r.Selector, worstDelta, maxDelta)),
		fmt.Sprintf("%s top=%.0fpx vs %s top=%.0fpx (delta=%.0fpx > aligned_top_delta_px=%.0fpx)",
			worstA.Selector, worstA.Rect.Y, worstB.Selector, worstB.Rect.Y, worstDelta, maxDelta),
		nonEmpty(r.FixHint, "Align sibling elements on one shared horizontal baseline or normalize preceding header heights."),
		Measurement{Metric: "aligned_top_delta_px", Size: worstDelta - maxDelta, Count: misaligned}), true
}

// findWorstRowTopDelta returns the largest offset between two elements in one
// row, how many pairs are past maxDelta, and the worst pair.
func findWorstRowTopDelta(elems []CustomSelectorElement, maxDelta float64) (float64, int, CustomSelectorElement, CustomSelectorElement) {
	var worstDelta float64
	pairs := 0
	var worstA, worstB CustomSelectorElement
	for i := 0; i < len(elems); i++ {
		for j := i + 1; j < len(elems); j++ {
			ea, eb := elems[i], elems[j]
			if !elementsShareVisualRow(ea, eb) {
				continue
			}
			d := math.Abs(ea.Rect.Y - eb.Rect.Y)
			if d <= maxDelta {
				continue
			}
			pairs++
			if d > worstDelta {
				worstDelta = d
				worstA, worstB = ea, eb
			}
		}
	}
	return worstDelta, pairs, worstA, worstB
}

func elementsShareVisualRow(a, b CustomSelectorElement) bool {
	if math.Abs(a.Rect.X-b.Rect.X) < 32 {
		return false
	}
	return a.Rect.Bottom() > b.Rect.Y && b.Rect.Bottom() > a.Rect.Y
}

func makeCustomFinding(r DeclarativeRule, snap *PageSnapshot, hash, selector, summary, evidence, fixHint string, measured Measurement) AuditFinding {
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
		Measured:       &measured,
		FixHint:        fixHint,
		Stage:          StageCustomRule,
		Confidence:     1.0,
		LayoutHash:     hash,
		ScreenshotPath: snap.ScreenshotPath,
	}
}

type customPromptAuditor interface {
	AuditCustomRule(context.Context, DeclarativeRule, string, *PageSnapshot) (NeuralAuditResult, error)
}

func requestCustomRule(ctx context.Context, byo NeuralAuditor, rule DeclarativeRule, prompt string, snap *PageSnapshot) (NeuralAuditResult, error) {
	if provider, ok := byo.(customPromptAuditor); ok {
		return provider.AuditCustomRule(ctx, rule, prompt, snap)
	}
	system, user := customRulePrompts(rule, prompt)
	return byo.AuditLayout(ctx, system+"\n\n"+user, snap)
}

func evaluateCustomPromptRules(ctx context.Context, rules []DeclarativeRule, snap *PageSnapshot, mask *NodeMask, basePrompt string, byo NeuralAuditor) ([]AuditFinding, []AuditTrace, []NotChecked) {
	var findings []AuditFinding
	var traces []AuditTrace
	var notRun []NotChecked
	hash := snap.LayoutHash()
	for _, r := range rules {
		if r.Prompt == "" || !r.matchesScope(snap.Context.Path, snap.Viewport.Name, snap.Scheme) {
			continue
		}
		finding, trace := evaluateSinglePromptRule(ctx, r, snap, mask, basePrompt, hash, byo)
		traces = append(traces, trace)
		if finding != nil {
			findings = append(findings, *finding)
		}
		switch trace.Decision {
		case "SKIP", "ERROR", "REJECTED":
			notRun = append(notRun, NotChecked{
				Check: r.ID, Route: snap.Context.Path, Viewport: snap.Viewport.Name, Scheme: snap.Scheme,
				Reason: trace.Reason, Blocking: !r.IsAdvisory(),
			})
		}
	}
	return findings, traces, notRun
}

func evaluateSinglePromptRule(ctx context.Context, r DeclarativeRule, snap *PageSnapshot, mask *NodeMask, basePrompt, hash string, byo NeuralAuditor) (*AuditFinding, AuditTrace) {
	if byo == nil {
		return nil, AuditTrace{
			Stage:    StageCustomRule,
			Model:    "custom:" + r.ID,
			Decision: "SKIP",
			Reason:   "a prompt rule needs an LLM: pass --llm-url and --llm-model, or set GOFASTR_AUDIT_LLM_URL and GOFASTR_AUDIT_LLM_MODEL",
		}
	}
	t0 := time.Now()
	res, err := requestCustomRule(ctx, byo, r, basePrompt, snap)
	if err != nil {
		return nil, AuditTrace{
			Stage:     StageBYOLLM,
			Model:     "custom:" + r.ID,
			Decision:  "ERROR",
			LatencyMs: time.Since(t0).Milliseconds(),
			Reason:    err.Error(),
		}
	}
	tag, slot, reason := parseCustomPromptResponse(res.RawText, r.ID)
	trace := AuditTrace{
		Stage:      StageBYOLLM,
		Model:      nonEmpty(res.ModelName, "byo-llm"),
		Decision:   tag,
		Confidence: res.Confidence,
		LatencyMs:  time.Since(t0).Milliseconds(),
		Reason:     reason,
	}
	if tag != "ISSUE" {
		return nil, trace
	}
	sel, ok := resolveCustomPromptSelector(r.Selector, slot, mask)
	if !ok {
		trace.Decision = "REJECTED"
		trace.Reason = fmt.Sprintf("verifier rejected unknown slot %q", slot)
		return nil, trace
	}
	f := makeCustomFinding(r, snap, hash, sel,
		nonEmpty(r.Summary, nonEmpty(reason, fmt.Sprintf("Custom rule %s flagged this page", r.ID))),
		fmt.Sprintf("BYO-LLM custom prompt rule %s: %s", r.ID, nonEmpty(reason, "violation reported")),
		nonEmpty(r.FixHint, "Review the flagged region against the custom rule prompt."),
		Measurement{Metric: "prompt"})
	f.NodeSlot = slot
	f.Stage = StageBYOLLM
	f.Confidence = res.Confidence
	return &f, trace
}

func resolveCustomPromptSelector(fallback, slot string, mask *NodeMask) (string, bool) {
	if slot == "" || slot == "none" {
		return fallback, true
	}
	n, _, ok := mask.LookupNode(slot)
	if !ok {
		return "", false
	}
	return n.Selector, true
}

func parseCustomPromptResponse(raw, expectedRuleID string) (tag, slot, reason string) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return "REJECTED", "", "empty output"
	}
	lines := strings.Split(text, "\n")
	head := strings.TrimSpace(lines[0])
	upperHead := strings.ToUpper(head)
	if strings.HasPrefix(upperHead, "PASS:") {
		if hasNonEmptyLine(lines[1:]) {
			return "REJECTED", "", "unexpected trailing output after PASS"
		}
		return "PASS", "", strings.TrimSpace(head[5:])
	}
	if !strings.HasPrefix(upperHead, "ISSUE:") {
		return "REJECTED", "", "unrecognized output"
	}
	issueLines := collectBlockLines(head[6:], lines[1:], "")
	if len(issueLines) != 1 {
		return "REJECTED", "", "incomplete or malformed ISSUE record"
	}
	return validateCustomIssueRecord(issueLines[0], expectedRuleID)
}

func hasNonEmptyLine(lines []string) bool {
	for _, ln := range lines {
		if strings.TrimSpace(ln) != "" {
			return true
		}
	}
	return false
}

func validateCustomIssueRecord(line, expectedRuleID string) (tag, slot, reason string) {
	head := line
	if idx := strings.Index(line, "reason="); idx >= 0 {
		reason = strings.TrimSpace(line[idx+7:])
		head = strings.TrimSpace(line[:idx])
	}
	var ruleID string
	for _, tok := range strings.Fields(head) {
		k, v, ok := strings.Cut(tok, "=")
		if !ok {
			continue
		}
		switch k {
		case "rule":
			ruleID = v
		case "node":
			slot = v
		}
	}
	if ruleID != expectedRuleID {
		return "REJECTED", "", fmt.Sprintf("mismatched rule id %q (want %q)", ruleID, expectedRuleID)
	}
	if slot == "" || (slot != "none" && !isValidNodeSlotSyntax(slot)) {
		return "REJECTED", "", fmt.Sprintf("invalid or missing node slot %q", slot)
	}
	if reason == "" {
		return "REJECTED", "", "missing issue reason"
	}
	return "ISSUE", slot, reason
}
