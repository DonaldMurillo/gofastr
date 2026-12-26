package codeaudit

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/settings"
	coreyaml "github.com/DonaldMurillo/gofastr/core/yaml"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

// CodeAuditConfig holds settings decoded from `code_audit:` YAML.
type CodeAuditConfig struct {
	Promote                []string         `json:"promote,omitempty"`
	Demote                 []string         `json:"demote,omitempty"`
	ProtectedRoutePrefixes []string         `json:"protected_route_prefixes,omitempty"`
	RequireTestsFor        []string         `json:"require_tests_for,omitempty"`
	Rules                  []CustomCodeRule `json:"rules,omitempty"`
}

// CustomCodeRule defines one team-authored static hygiene or recipe rule.
type CustomCodeRule struct {
	ID            string   `json:"id"`
	Kind          string   `json:"kind,omitempty"`
	Blocking      *bool    `json:"blocking,omitempty"`
	Files         []string `json:"files,omitempty"`
	ForbidImport  string   `json:"forbid_import,omitempty"`
	ForbidPattern string   `json:"forbid_pattern,omitempty"`
	Recipe        string   `json:"recipe,omitempty"`
	Summary       string   `json:"summary,omitempty"`
	Fix           string   `json:"fix,omitempty"`
}

// IsAdvisory reports whether findings from this custom rule stay in the advisory lane.
func (r CustomCodeRule) IsAdvisory() bool {
	if r.Blocking != nil {
		return !*r.Blocking
	}
	return r.Kind == "" || r.Kind == "recipe"
}

// LoadConfigFromProject reads `code_audit:` from gofastr.settings.yml if present.
func LoadConfigFromProject(startDir string) (*CodeAuditConfig, string, error) {
	if strings.TrimSpace(startDir) == "" {
		var err error
		startDir, err = os.Getwd()
		if err != nil {
			return nil, "", nil
		}
	}
	f, ok, err := settings.Find(startDir, "code_audit")
	if err != nil || !ok {
		return nil, "", err
	}
	sec := f.Section("code_audit")
	if sec == nil {
		return nil, "", nil
	}
	cfg, err := decodeCodeAuditNode(sec, f.Path+": code_audit")
	if err != nil {
		return nil, "", err
	}
	return cfg, f.Path, nil
}

// LoadConfigFile loads a standalone code_audit YAML file.
func LoadConfigFile(path string) (*CodeAuditConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read code audit config %s: %w", path, err)
	}
	return ParseConfigYAML(path, raw)
}

// ParseConfigYAML parses and validates a code_audit YAML document.
func ParseConfigYAML(name string, data []byte) (*CodeAuditConfig, error) {
	doc, err := coreyaml.Parse(string(data))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	section, label, err := unwrapCodeAuditRoot(doc, name)
	if err != nil {
		return nil, err
	}
	if section == nil {
		return &CodeAuditConfig{}, nil
	}
	return decodeCodeAuditNode(section, label)
}

func unwrapCodeAuditRoot(doc *coreyaml.Node, name string) (*coreyaml.Node, string, error) {
	if doc == nil || doc.Kind != coreyaml.Map {
		return nil, "", fmt.Errorf("%s: code_audit document must be a YAML map", name)
	}
	if sec, ok := doc.Map["code_audit"]; ok {
		return sec, name + ": code_audit", nil
	}
	return doc, name, nil
}

var (
	codeAuditKeys = map[string]bool{
		"promote": true, "demote": true, "protected_route_prefixes": true,
		"require_tests_for": true, "rules": true,
	}
	customCodeRuleKeys = map[string]bool{
		"id": true, "kind": true, "blocking": true, "files": true,
		"forbid_import": true, "forbid_pattern": true, "recipe": true,
		"summary": true, "fix": true,
	}
)

func validateAllowedKeys(m map[string]*coreyaml.Node, allowed map[string]bool, ctx string) error {
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if !allowed[k] {
			return fmt.Errorf("%s: unknown key %q", ctx, k)
		}
	}
	return nil
}

func decodeCodeAuditNode(node *coreyaml.Node, ctx string) (*CodeAuditConfig, error) {
	m, err := coreyaml.ExpectMap(node, ctx)
	if err != nil {
		return nil, err
	}
	if err := validateAllowedKeys(m, codeAuditKeys, ctx); err != nil {
		return nil, err
	}
	out := &CodeAuditConfig{}
	if out.Promote, err = decodeContractRuleList(m["promote"], ctx+".promote"); err != nil {
		return nil, err
	}
	if out.Demote, err = decodeContractRuleList(m["demote"], ctx+".demote"); err != nil {
		return nil, err
	}
	if err := rejectOverlappingRuleLanes(out.Promote, out.Demote, ctx); err != nil {
		return nil, err
	}
	if out.ProtectedRoutePrefixes, err = decodeOptionalStringList(m["protected_route_prefixes"], ctx+".protected_route_prefixes"); err != nil {
		return nil, err
	}
	if out.RequireTestsFor, err = decodeOptionalStringList(m["require_tests_for"], ctx+".require_tests_for"); err != nil {
		return nil, err
	}
	if out.Rules, err = decodeCustomCodeRules(m["rules"], ctx); err != nil {
		return nil, err
	}
	return out, nil
}

func decodeContractRuleList(n *coreyaml.Node, label string) ([]string, error) {
	list, err := decodeOptionalStringList(n, label)
	if err != nil {
		return nil, err
	}
	for i, id := range list {
		rule, ok := contracts.LookupRule(id)
		if !ok {
			return nil, fmt.Errorf("%s: unknown contract rule %q", label, id)
		}
		list[i] = rule.ID
	}
	return list, nil
}

func rejectOverlappingRuleLanes(promote, demote []string, ctx string) error {
	if len(promote) == 0 || len(demote) == 0 {
		return nil
	}
	promoted := make(map[string]bool, len(promote))
	for _, id := range promote {
		promoted[id] = true
	}
	for _, id := range demote {
		if promoted[id] {
			return fmt.Errorf("%s: rule %q cannot appear in both promote and demote", ctx, id)
		}
	}
	return nil
}

func decodeOptionalStringList(n *coreyaml.Node, label string) ([]string, error) {
	if n == nil {
		return nil, nil
	}
	return decodeStringList(n, label)
}

func decodeCustomCodeRules(rn *coreyaml.Node, ctx string) ([]CustomCodeRule, error) {
	if rn == nil {
		return nil, nil
	}
	if rn.Kind != coreyaml.List {
		return nil, fmt.Errorf("%s.rules must be a list", ctx)
	}
	seen := make(map[string]bool, len(rn.List))
	rules := make([]CustomCodeRule, 0, len(rn.List))
	for i, item := range rn.List {
		r, err := decodeCustomCodeRule(item, fmt.Sprintf("%s.rules[%d]", ctx, i))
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

func decodeCustomCodeRule(node *coreyaml.Node, ctx string) (CustomCodeRule, error) {
	m, err := coreyaml.ExpectMap(node, ctx)
	if err != nil {
		return CustomCodeRule{}, err
	}
	if err := validateAllowedKeys(m, customCodeRuleKeys, ctx); err != nil {
		return CustomCodeRule{}, err
	}
	r := CustomCodeRule{Kind: "recipe"}
	if r.ID, err = decodeRequiredString(m["id"], ctx+".id"); err != nil {
		return CustomCodeRule{}, err
	}
	if r.Kind, err = decodeCustomRuleKind(m["kind"], ctx); err != nil {
		return CustomCodeRule{}, err
	}
	if r.Blocking, err = decodeOptionalBool(m["blocking"], ctx+".blocking"); err != nil {
		return CustomCodeRule{}, err
	}
	if r.Files, err = decodeOptionalStringList(m["files"], ctx+".files"); err != nil {
		return CustomCodeRule{}, err
	}
	if err := decodeRuleTextFields(m, ctx, &r); err != nil {
		return CustomCodeRule{}, err
	}
	if err := validateCustomCodeRule(r, ctx); err != nil {
		return CustomCodeRule{}, err
	}
	return r, nil
}

func decodeCustomRuleKind(n *coreyaml.Node, ctx string) (string, error) {
	if n == nil {
		return "recipe", nil
	}
	k, err := decodeRequiredString(n, ctx+".kind")
	if err != nil {
		return "", err
	}
	switch k {
	case "recipe", "hygiene", "security":
		return k, nil
	default:
		return "", fmt.Errorf("%s.kind must be recipe, hygiene, or security", ctx)
	}
}

func decodeOptionalBool(n *coreyaml.Node, label string) (*bool, error) {
	if n == nil {
		return nil, nil
	}
	b, err := coreyaml.BoolValue(n, label)
	if err != nil {
		return nil, err
	}
	return &b, nil
}

func decodeRuleTextFields(m map[string]*coreyaml.Node, ctx string, r *CustomCodeRule) error {
	fields := []struct {
		key string
		dst *string
	}{
		{"forbid_import", &r.ForbidImport},
		{"forbid_pattern", &r.ForbidPattern},
		{"recipe", &r.Recipe},
		{"summary", &r.Summary},
		{"fix", &r.Fix},
	}
	for _, f := range fields {
		s, err := decodeOptionalString(m[f.key], ctx+"."+f.key)
		if err != nil {
			return err
		}
		*f.dst = strings.TrimSpace(s)
	}
	return nil
}

func validateCustomCodeRule(r CustomCodeRule, ctx string) error {
	if r.ForbidImport == "" && r.ForbidPattern == "" {
		return fmt.Errorf("%s: custom rule must set forbid_import or forbid_pattern", ctx)
	}
	if r.ForbidPattern != "" {
		if _, err := regexp.Compile(r.ForbidPattern); err != nil {
			return fmt.Errorf("%s.forbid_pattern: invalid regex: %w", ctx, err)
		}
	}
	return nil
}

func decodeRequiredString(n *coreyaml.Node, label string) (string, error) {
	if n == nil {
		return "", fmt.Errorf("%s is required", label)
	}
	s, err := decodeOptionalString(n, label)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(s) == "" {
		return "", fmt.Errorf("%s must not be empty", label)
	}
	return s, nil
}

func decodeOptionalString(n *coreyaml.Node, label string) (string, error) {
	if n == nil {
		return "", nil
	}
	s, ok := n.Value.(string)
	if n.Kind != coreyaml.Scalar || !ok {
		return "", fmt.Errorf("%s must be a string", label)
	}
	return s, nil
}

func decodeStringList(n *coreyaml.Node, label string) ([]string, error) {
	if n == nil || n.Kind != coreyaml.List {
		return nil, fmt.Errorf("%s must be a list of strings", label)
	}
	out := make([]string, len(n.List))
	for i, item := range n.List {
		s, err := decodeRequiredString(item, fmt.Sprintf("%s[%d]", label, i))
		if err != nil {
			return nil, err
		}
		out[i] = strings.TrimSpace(s)
	}
	return out, nil
}

func matchAnyFileGlob(rel string, patterns []string) bool {
	if len(patterns) == 0 {
		return true
	}
	rel = filepath.ToSlash(rel)
	for _, pat := range patterns {
		if contracts.MatchPath(pat, rel) {
			return true
		}
	}
	return false
}
