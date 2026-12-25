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

// CodeAuditConfig is decoded from the `code_audit:` section of gofastr.settings.yml
// or an explicit `--rules <file>` YAML document.
type CodeAuditConfig struct {
	// Promote moves rules from the advisory `audit code` lane into blocking `verify` errors.
	Promote []string `json:"promote,omitempty"`
	// Demote moves rules from blocking `verify` errors into the advisory `audit code` lane.
	Demote []string `json:"demote,omitempty"`
	// ProtectedRoutePrefixes adds team-specific sensitive GET route prefixes requiring auth guards.
	ProtectedRoutePrefixes []string `json:"protected_route_prefixes,omitempty"`
	// RequireTestsFor lists path prefixes (e.g. "handlers/", "screens/") whose packages must have *_test.go files.
	RequireTestsFor []string `json:"require_tests_for,omitempty"`
	// Rules defines custom team recipe or hygiene rules evaluated deterministically over AST/source.
	Rules []CustomCodeRule `json:"rules,omitempty"`
}

// CustomCodeRule defines one team-authored static hygiene or recipe rule in YAML.
type CustomCodeRule struct {
	ID            string   `json:"id"`
	Kind          string   `json:"kind,omitempty"`     // recipe (default) | hygiene | security
	Blocking      *bool    `json:"blocking,omitempty"` // default: false for recipe, true for security/hygiene
	Files         []string `json:"files,omitempty"`    // optional path globs
	ForbidImport  string   `json:"forbid_import,omitempty"`
	ForbidPattern string   `json:"forbid_pattern,omitempty"`
	Recipe        string   `json:"recipe,omitempty"` // canonical GoFastr recipe ID or package hint
	Summary       string   `json:"summary,omitempty"`
	Fix           string   `json:"fix,omitempty"`
}

// IsAdvisory reports whether findings from this custom rule stay in the advisory audit lane.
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
	if err != nil {
		return nil, "", err
	}
	if !ok {
		return nil, "", nil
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

// ParseConfigYAML parses and strictly validates a code_audit YAML document.
func ParseConfigYAML(name string, data []byte) (*CodeAuditConfig, error) {
	root, err := coreyaml.Parse(string(data))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if root == nil || root.Kind != coreyaml.Map {
		return nil, fmt.Errorf("%s: code_audit document must be a YAML map", name)
	}
	if sec, ok := root.Map["code_audit"]; ok {
		if sec == nil {
			return &CodeAuditConfig{}, nil
		}
		return decodeCodeAuditNode(sec, name+": code_audit")
	}
	return decodeCodeAuditNode(root, name)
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

func decodeCodeAuditNode(node *coreyaml.Node, ctx string) (*CodeAuditConfig, error) {
	m, err := coreyaml.ExpectMap(node, ctx)
	if err != nil {
		return nil, err
	}
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if !codeAuditKeys[k] {
			return nil, fmt.Errorf("%s: unknown key %q", ctx, k)
		}
	}
	out := &CodeAuditConfig{}
	if v := m["promote"]; v != nil {
		list, err := yamlStrings(v, ctx+".promote")
		if err != nil {
			return nil, err
		}
		for _, id := range list {
			if _, ok := contracts.LookupRule(id); !ok {
				return nil, fmt.Errorf("%s.promote: unknown contract rule %q", ctx, id)
			}
		}
		out.Promote = list
	}
	if v := m["demote"]; v != nil {
		list, err := yamlStrings(v, ctx+".demote")
		if err != nil {
			return nil, err
		}
		for _, id := range list {
			if _, ok := contracts.LookupRule(id); !ok {
				return nil, fmt.Errorf("%s.demote: unknown contract rule %q", ctx, id)
			}
		}
		out.Demote = list
	}
	if v := m["protected_route_prefixes"]; v != nil {
		list, err := yamlStrings(v, ctx+".protected_route_prefixes")
		if err != nil {
			return nil, err
		}
		out.ProtectedRoutePrefixes = list
	}
	if v := m["require_tests_for"]; v != nil {
		list, err := yamlStrings(v, ctx+".require_tests_for")
		if err != nil {
			return nil, err
		}
		out.RequireTestsFor = list
	}
	if rn := m["rules"]; rn != nil {
		if rn.Kind != coreyaml.List {
			return nil, fmt.Errorf("%s.rules must be a list", ctx)
		}
		seen := map[string]bool{}
		for i, item := range rn.List {
			r, err := decodeCustomCodeRule(item, fmt.Sprintf("%s.rules[%d]", ctx, i))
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

func decodeCustomCodeRule(node *coreyaml.Node, ctx string) (CustomCodeRule, error) {
	m, err := coreyaml.ExpectMap(node, ctx)
	if err != nil {
		return CustomCodeRule{}, err
	}
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if !customCodeRuleKeys[k] {
			return CustomCodeRule{}, fmt.Errorf("%s: unknown key %q", ctx, k)
		}
	}
	r := CustomCodeRule{Kind: "recipe"}
	id, err := yamlStr(m["id"], ctx+".id", true)
	if err != nil {
		return CustomCodeRule{}, err
	}
	r.ID = id
	if m["kind"] != nil {
		k, err := yamlStr(m["kind"], ctx+".kind", true)
		if err != nil {
			return CustomCodeRule{}, err
		}
		switch k {
		case "recipe", "hygiene", "security":
			r.Kind = k
		default:
			return CustomCodeRule{}, fmt.Errorf("%s.kind must be recipe, hygiene, or security", ctx)
		}
	}
	if m["blocking"] != nil {
		b, err := coreyaml.BoolValue(m["blocking"], ctx+".blocking")
		if err != nil {
			return CustomCodeRule{}, err
		}
		r.Blocking = &b
	}
	if m["files"] != nil {
		list, err := yamlStrings(m["files"], ctx+".files")
		if err != nil {
			return CustomCodeRule{}, err
		}
		r.Files = list
	}
	for _, pair := range []struct {
		key string
		dst *string
	}{
		{"forbid_import", &r.ForbidImport},
		{"forbid_pattern", &r.ForbidPattern},
		{"recipe", &r.Recipe},
		{"summary", &r.Summary},
		{"fix", &r.Fix},
	} {
		if m[pair.key] != nil {
			s, err := yamlStr(m[pair.key], ctx+"."+pair.key, false)
			if err != nil {
				return CustomCodeRule{}, err
			}
			*pair.dst = strings.TrimSpace(s)
		}
	}
	if r.ForbidImport == "" && r.ForbidPattern == "" {
		return CustomCodeRule{}, fmt.Errorf("%s: custom rule must set forbid_import or forbid_pattern", ctx)
	}
	if r.ForbidPattern != "" {
		if _, err := regexp.Compile(r.ForbidPattern); err != nil {
			return CustomCodeRule{}, fmt.Errorf("%s.forbid_pattern: invalid regex: %w", ctx, err)
		}
	}
	return r, nil
}

func yamlStr(n *coreyaml.Node, label string, required bool) (string, error) {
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

func yamlStrings(n *coreyaml.Node, label string) ([]string, error) {
	if n == nil || n.Kind != coreyaml.List {
		return nil, fmt.Errorf("%s must be a list of strings", label)
	}
	out := make([]string, 0, len(n.List))
	for i, item := range n.List {
		s, err := yamlStr(item, fmt.Sprintf("%s[%d]", label, i), true)
		if err != nil {
			return nil, err
		}
		out = append(out, strings.TrimSpace(s))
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
