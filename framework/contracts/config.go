package contracts

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/settings"
	coreyaml "github.com/DonaldMurillo/gofastr/core/yaml"
)

// CoverageConfig governs the testing capability's thresholds. The
// default turns every demand on and sets no line-coverage floor.
type CoverageConfig struct {
	// Minimum is the line-coverage percentage floor. Zero disables the
	// check; the generated config comments this in at 90.
	Minimum float64
	// MinimumSet distinguishes "not configured" from "configured to 0".
	MinimumSet bool
	// Routes demands every discovered route be exercised by a test.
	Routes bool
	// Permissions demands every declared permission be exercised.
	Permissions bool
	// Entities demands every entity's CRUD surface be exercised.
	Entities bool
	// Profile is the path to the `go test -coverprofile` output, relative
	// to the project root. Empty means the default location.
	Profile string
}

// LayerRule is one named tier of the dependency graph.
type LayerRule struct {
	// Name identifies the layer in diagnostics ("core", "domain", "ui").
	Name string
	// Packages are import-path globs matched against the suffix of an
	// import path, so `core/**` matches `github.com/you/app/core/render`.
	Packages []string
}

// ForbidRule is one banned import edge. `From` and `To` are import-path
// globs matched the same way as LayerRule.Packages.
type ForbidRule struct {
	From   string
	To     string
	Reason string
}

// ArchitectureConfig describes the dependency direction the architecture
// analyzer enforces. Layers are ordered top first: a package may import
// its own layer and those below it, never above.
type ArchitectureConfig struct {
	Layers []LayerRule
	Forbid []ForbidRule
}

// Configured reports whether the project described a dependency shape;
// without one the architecture analyzer reports nothing.
func (a ArchitectureConfig) Configured() bool { return len(a.Layers) > 0 || len(a.Forbid) > 0 }

// Config is the resolved configuration for a verify run. [DefaultConfig]
// enforces every rule at its declared severity; config may move a
// severity either way.
type Config struct {
	// Path is the file this came from, "" when defaults.
	Path string
	// Exempt are path globs no analyzer looks at.
	Exempt []string
	// FailOn is the severity floor that makes a run fail. Default
	// SeverityError; `strict: true` lowers it to SeverityWarn.
	FailOn Severity

	Coverage     CoverageConfig
	Architecture ArchitectureConfig
	// Deferrals are temporary obligations checked again by gofastr build.
	Deferrals []Deferral

	capSeverity  map[Capability]Severity
	capExempt    map[Capability][]string
	ruleSeverity map[string]Severity
	ruleExempt   map[string][]string
}

// DefaultConfig is strict: nothing exempted, nothing downgraded, every
// coverage demand on.
func DefaultConfig() *Config {
	return &Config{
		FailOn:       SeverityError,
		Coverage:     CoverageConfig{Routes: true, Permissions: true, Entities: true},
		capSeverity:  map[Capability]Severity{},
		capExempt:    map[Capability][]string{},
		ruleSeverity: map[string]Severity{},
		ruleExempt:   map[string][]string{},
	}
}

// LoadConfig resolves configuration for a project root from the
// `contracts:` (and optional `code_audit.promote` / `code_audit.demote`)
// sections of gofastr.settings.yml. An explicit path must exist; otherwise
// the file is looked up from root, and defaults apply when there is none or
// neither section is present. A malformed file, an unknown key or an unknown
// rule is an error.
func LoadConfig(root, explicit string) (*Config, error) {
	f, ok, err := findConfigFile(root, explicit)
	if err != nil {
		return nil, err
	}
	if !ok {
		return DefaultConfig(), nil
	}
	return ConfigFromSettings(f)
}

// ConfigFromSettings checks a parsed document, including proposed edits
// that have not yet been written to disk.
func ConfigFromSettings(f settings.File) (*Config, error) {
	cfg := DefaultConfig()
	cfg.Path = f.Path
	if err := cfg.applyContractsSection(f); err != nil {
		return nil, err
	}
	if codeAuditSec := f.Section("code_audit"); codeAuditSec != nil {
		if err := cfg.applyCodeAuditLanes(f.Path, codeAuditSec); err != nil {
			return nil, err
		}
	}
	for _, d := range cfg.Deferrals {
		if rule, ok := LookupRule(d.RuleID); ok && !cfg.Enabled(rule) {
			return nil, fmt.Errorf("%s:%d: cannot defer disabled rule %s", f.Path, d.Line, d.RuleID)
		}
	}
	return cfg, nil
}

func findConfigFile(root, explicit string) (settings.File, bool, error) {
	if explicit != "" {
		f, err := settings.Load(explicit)
		if err != nil {
			return settings.File{}, false, fmt.Errorf("read contracts config: %w", err)
		}
		return f, true, nil
	}
	for _, section := range []string{"contracts", "code_audit"} {
		found, ok, err := settings.Find(root, section)
		if err != nil || ok {
			return found, ok, err
		}
	}
	return settings.File{}, false, nil
}

func (c *Config) applyContractsSection(f settings.File) error {
	section := f.Section("contracts")
	if section == nil {
		return nil
	}
	if section.Kind != coreyaml.Map {
		return fmt.Errorf("%s:%d: contracts must be a map", f.Path, section.Line)
	}
	return c.applyNode(f.Path, section)
}

// applyCodeAuditLanes applies `code_audit.promote` (-> SeverityError) and
// `code_audit.demote` (-> SeverityInfo) directly into the shared contract
// config so `gofastr verify`, `gofastr verify --audit`, and `gofastr audit code`
// agree on every rule's lane.
func (c *Config) applyCodeAuditLanes(path string, sec *coreyaml.Node) error {
	if sec.Kind != coreyaml.Map {
		return nil
	}
	applyList := func(key string, sev Severity) error {
		n, ok := sec.Map[key]
		if !ok {
			return nil
		}
		items, err := stringList(path, n)
		if err != nil {
			return err
		}
		for _, id := range items {
			rule, ok := LookupRule(id)
			if !ok {
				return fmt.Errorf("%s:%d: code_audit.%s: unknown rule %q", path, n.Line, key, id)
			}
			c.ruleSeverity[rule.ID] = sev
		}
		return nil
	}
	if err := applyList("promote", SeverityError); err != nil {
		return err
	}
	return applyList("demote", SeverityInfo)
}

func (c *Config) applyNode(path string, root *coreyaml.Node) error {
	for _, key := range slices.Sorted(maps.Keys(root.Map)) {
		if err := c.applyRootKey(path, key, root.Map[key]); err != nil {
			return err
		}
	}
	return nil
}

func (c *Config) applyRootKey(path, key string, node *coreyaml.Node) error {
	switch key {
	case "defer":
		defs, err := parseDeferrals(path, node)
		c.Deferrals = defs
		return err
	case "exempt", "exclude":
		list, err := stringList(path, node)
		c.Exempt = list
		return err
	case "strict":
		on, err := boolValue(path, node)
		if err == nil && on {
			c.FailOn = SeverityWarn
		}
		return err
	case "fail-on", "fail_on":
		return c.applyFailOn(path, node)
	case "coverage":
		return c.applyCoverage(path, node)
	case "architecture", "layers":
		return c.applyArchitecture(path, node)
	case "capabilities":
		return c.applyCapabilities(path, node)
	case "rules":
		return c.applyRules(path, node)
	}
	cap, err := ParseCapability(key)
	if err != nil {
		return fmt.Errorf("%s:%d: unknown contracts key %q", path, node.Line, key)
	}
	return c.applyCapability(path, cap, node)
}

func (c *Config) applyFailOn(path string, node *coreyaml.Node) error {
	s, err := stringValue(path, node)
	if err != nil {
		return err
	}
	sev, err := ParseSeverity(s)
	if err != nil {
		return err
	}
	if sev == SeverityOff {
		return fmt.Errorf("fail-on: off would make every run pass: remove the key or set rules to off individually")
	}
	c.FailOn = sev
	return nil
}

func (c *Config) applyCapabilities(path string, node *coreyaml.Node) error {
	if node.Kind != coreyaml.Map {
		return fmt.Errorf("%s:%d: capabilities must be a map", path, node.Line)
	}
	for _, key := range slices.Sorted(maps.Keys(node.Map)) {
		cap, err := ParseCapability(key)
		if err != nil {
			return fmt.Errorf("%s:%d: %w", path, node.Map[key].Line, err)
		}
		if err := c.applyCapability(path, cap, node.Map[key]); err != nil {
			return err
		}
	}
	return nil
}

type scopeOverrideSpec struct {
	targetLabel string
	sevPrefix   string
	setSeverity func(Severity)
	setExempt   func([]string)
	extraKey    func(key string, child *coreyaml.Node) error
}

func applyScopeOverride(path string, node *coreyaml.Node, spec scopeOverrideSpec) error {
	switch node.Kind {
	case coreyaml.Scalar:
		sev, err := severityFromScalar(path, node)
		if err != nil {
			return err
		}
		spec.setSeverity(sev)
		return nil
	case coreyaml.Map:
		return applyScopeOverrideMap(path, node, spec)
	default:
		return fmt.Errorf("%s:%d: %s must be a severity or a map", path, node.Line, spec.targetLabel)
	}
}

func applyScopeOverrideMap(path string, node *coreyaml.Node, spec scopeOverrideSpec) error {
	disabled := false
	for _, key := range slices.Sorted(maps.Keys(node.Map)) {
		if err := applyScopeOverrideKey(path, key, node.Map[key], spec, &disabled); err != nil {
			return err
		}
	}
	if disabled {
		spec.setSeverity(SeverityOff)
	}
	return nil
}

func applyScopeOverrideKey(path, key string, child *coreyaml.Node, spec scopeOverrideSpec, disabled *bool) error {
	switch key {
	case "enabled":
		on, err := boolValue(path, child)
		if err != nil {
			return err
		}
		*disabled = !on
	case "severity":
		sev, err := parseSeverityNode(path, child, spec.sevPrefix)
		if err != nil {
			return err
		}
		spec.setSeverity(sev)
	case "exempt", "exclude":
		list, err := stringList(path, child)
		if err != nil {
			return err
		}
		spec.setExempt(list)
	default:
		if spec.extraKey == nil || spec.extraKey(key, child) != nil {
			return fmt.Errorf("%s:%d: unknown key %q under %s", path, child.Line, key, spec.targetLabel)
		}
	}
	return nil
}

func parseSeverityNode(path string, child *coreyaml.Node, prefix string) (Severity, error) {
	s, err := stringValue(path, child)
	if err != nil {
		return SeverityError, err
	}
	sev, err := ParseSeverity(s)
	if err != nil {
		return SeverityError, fmt.Errorf("%s:%d: %s: %w", path, child.Line, prefix, err)
	}
	return sev, nil
}

func (c *Config) applyCapability(path string, cap Capability, node *coreyaml.Node) error {
	var extra func(string, *coreyaml.Node) error
	if cap == CapTesting {
		extra = func(key string, child *coreyaml.Node) error { return c.applyCoverageKey(path, key, child) }
	}
	return applyScopeOverride(path, node, scopeOverrideSpec{
		targetLabel: fmt.Sprintf("capability %q", cap),
		sevPrefix:   string(cap),
		setSeverity: func(sev Severity) { c.capSeverity[cap] = sev },
		setExempt:   func(list []string) { c.capExempt[cap] = list },
		extraKey:    extra,
	})
}

func (c *Config) applyRules(path string, node *coreyaml.Node) error {
	if node.Kind != coreyaml.Map {
		return fmt.Errorf("%s:%d: rules must be a map of rule ID to severity", path, node.Line)
	}
	for _, key := range slices.Sorted(maps.Keys(node.Map)) {
		child := node.Map[key]
		rule, ok := LookupRule(key)
		if !ok {
			return unknownRuleConfigErr(path, child.Line, key)
		}
		err := applyScopeOverride(path, child, scopeOverrideSpec{
			targetLabel: "rule " + rule.ID,
			sevPrefix:   "rule " + rule.ID,
			setSeverity: func(sev Severity) { c.ruleSeverity[rule.ID] = sev },
			setExempt:   func(list []string) { c.ruleExempt[rule.ID] = list },
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func unknownRuleConfigErr(path string, line int, key string) error {
	msg := fmt.Sprintf("%s:%d: unknown rule %q", path, line, key)
	if near := SuggestRules(key); len(near) > 0 {
		msg += ": did you mean " + strings.Join(near, ", ") + "?"
	}
	return fmt.Errorf("%s\nRun `gofastr verify --list` for the full catalog.", msg)
}

func (c *Config) applyCoverage(path string, node *coreyaml.Node) error {
	if node.Kind != coreyaml.Map {
		return fmt.Errorf("%s:%d: coverage must be a map", path, node.Line)
	}
	for _, key := range slices.Sorted(maps.Keys(node.Map)) {
		if err := c.applyCoverageKey(path, key, node.Map[key]); err != nil {
			return err
		}
	}
	return nil
}

func (c *Config) applyCoverageKey(path, key string, node *coreyaml.Node) error {
	switch key {
	case "minimum", "min", "line-minimum":
		v, err := floatValue(path, node)
		if err != nil {
			return err
		}
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 100 {
			return fmt.Errorf("%s:%d: coverage minimum %v is not a percentage", path, node.Line, v)
		}
		c.Coverage.Minimum, c.Coverage.MinimumSet = v, true
	case "profile":
		v, err := stringValue(path, node)
		if err != nil {
			return err
		}
		c.Coverage.Profile = v
	case "routes", "permissions", "entities":
		v, err := boolValue(path, node)
		if err != nil {
			return err
		}
		switch key {
		case "routes":
			c.Coverage.Routes = v
		case "permissions":
			c.Coverage.Permissions = v
		case "entities":
			c.Coverage.Entities = v
		}
	default:
		return fmt.Errorf("%s:%d: unknown coverage key %q", path, node.Line, key)
	}
	return nil
}

func (c *Config) applyArchitecture(path string, node *coreyaml.Node) error {
	if node.Kind == coreyaml.List {
		layers, err := parseLayers(path, node)
		c.Architecture.Layers = layers
		return err
	}
	if node.Kind != coreyaml.Map {
		return fmt.Errorf("%s:%d: architecture must be a map", path, node.Line)
	}
	for _, key := range slices.Sorted(maps.Keys(node.Map)) {
		child := node.Map[key]
		switch key {
		case "layers":
			layers, err := parseLayers(path, child)
			if err != nil {
				return err
			}
			c.Architecture.Layers = layers
		case "forbid":
			forbid, err := parseForbidRules(path, child)
			if err != nil {
				return err
			}
			c.Architecture.Forbid = append(c.Architecture.Forbid, forbid...)
		default:
			return fmt.Errorf("%s:%d: unknown architecture key %q", path, child.Line, key)
		}
	}
	return nil
}

func parseForbidRules(path string, node *coreyaml.Node) ([]ForbidRule, error) {
	if node.Kind != coreyaml.List {
		return nil, fmt.Errorf("%s:%d: architecture.forbid must be a list", path, node.Line)
	}
	var out []ForbidRule
	for _, item := range node.List {
		if item.Kind != coreyaml.Map {
			return nil, fmt.Errorf("%s:%d: each forbid entry must be a map with from/to", path, item.Line)
		}
		from, err := mapString(path, item, "from")
		if err != nil {
			return nil, err
		}
		to, err := mapString(path, item, "to")
		if err != nil {
			return nil, err
		}
		reason, _ := mapString(path, item, "reason")
		out = append(out, ForbidRule{From: from, To: to, Reason: reason})
	}
	return out, nil
}

func parseLayers(path string, node *coreyaml.Node) ([]LayerRule, error) {
	if node.Kind != coreyaml.List {
		return nil, fmt.Errorf("%s:%d: layers must be an ordered list (top layer first)", path, node.Line)
	}
	var out []LayerRule
	for _, item := range node.List {
		if item.Kind != coreyaml.Map {
			return nil, fmt.Errorf("%s:%d: each layer needs a name and packages", path, item.Line)
		}
		name, err := mapString(path, item, "name")
		if err != nil {
			return nil, err
		}
		pkgsNode, ok := item.Map["packages"]
		if !ok {
			return nil, fmt.Errorf("%s:%d: layer %q has no packages", path, item.Line, name)
		}
		pkgs, err := stringList(path, pkgsNode)
		if err != nil {
			return nil, err
		}
		out = append(out, LayerRule{Name: name, Packages: pkgs})
	}
	return out, nil
}

// SeverityFor is the effective severity of a rule after configuration:
// a rule override beats a capability override beats the declared default.
func (c *Config) SeverityFor(r Rule) Severity {
	if c == nil {
		return r.Severity
	}
	if s, ok := c.ruleSeverity[r.ID]; ok {
		return s
	}
	if s, ok := c.capSeverity[r.Capability]; ok {
		return s
	}
	return r.Severity
}

// Enabled reports whether a rule can fire at all in this run.
func (c *Config) Enabled(r Rule) bool { return c.SeverityFor(r) != SeverityOff }

// ExemptPath reports whether a path is globally exempt.
func (c *Config) ExemptPath(rel string) bool {
	return c != nil && matchAnyGlob(c.Exempt, rel)
}

// ExemptFor reports whether a specific rule is exempt at a path, taking
// global, capability, and rule-level exemptions together.
func (c *Config) ExemptFor(r Rule, rel string) bool {
	if c == nil || rel == "" {
		return false
	}
	return matchAnyGlob(c.Exempt, rel) ||
		matchAnyGlob(c.capExempt[r.Capability], rel) ||
		matchAnyGlob(c.ruleExempt[r.ID], rel)
}

// Relaxations lists, sorted, every severity override (escalations
// included) and every global, capability and rule path exemption.
func (c *Config) Relaxations() []string {
	if c == nil {
		return nil
	}
	var out []string
	for capName, sev := range c.capSeverity {
		out = append(out, fmt.Sprintf("capability %s → %s", capName, sev))
	}
	for id, sev := range c.ruleSeverity {
		out = append(out, fmt.Sprintf("rule %s → %s", id, sev))
	}
	for _, g := range c.Exempt {
		out = append(out, "exempt path "+g)
	}
	for capName, globs := range c.capExempt {
		for _, g := range globs {
			out = append(out, fmt.Sprintf("capability %s exempt at %s", capName, g))
		}
	}
	for id, globs := range c.ruleExempt {
		for _, g := range globs {
			out = append(out, fmt.Sprintf("rule %s exempt at %s", id, g))
		}
	}
	sort.Strings(out)
	return out
}

func severityFromScalar(path string, node *coreyaml.Node) (Severity, error) {
	if b, ok := node.Value.(bool); ok {
		if b {
			return SeverityError, nil
		}
		return SeverityOff, nil
	}
	s, err := stringValue(path, node)
	if err != nil {
		return SeverityError, err
	}
	sev, err := ParseSeverity(s)
	if err != nil {
		return SeverityError, fmt.Errorf("%s:%d: %w", path, node.Line, err)
	}
	return sev, nil
}

func stringValue(path string, node *coreyaml.Node) (string, error) {
	if node == nil || node.Kind != coreyaml.Scalar {
		line := 0
		if node != nil {
			line = node.Line
		}
		return "", fmt.Errorf("%s:%d: expected a scalar value", path, line)
	}
	switch v := node.Value.(type) {
	case string:
		return v, nil
	case bool:
		return strconv.FormatBool(v), nil
	case int:
		return strconv.Itoa(v), nil
	case float64:
		return strconv.FormatFloat(v, 'g', -1, 64), nil
	case nil:
		return "", nil
	default:
		return fmt.Sprint(v), nil
	}
}

func boolValue(path string, node *coreyaml.Node) (bool, error) {
	if node != nil && node.Kind == coreyaml.Scalar {
		if b, ok := node.Value.(bool); ok {
			return b, nil
		}
	}
	s, err := stringValue(path, node)
	if err != nil {
		return false, err
	}
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "yes", "on", "1":
		return true, nil
	case "false", "no", "off", "0":
		return false, nil
	}
	return false, fmt.Errorf("%s:%d: expected true or false, got %q", path, node.Line, s)
}

func floatValue(path string, node *coreyaml.Node) (float64, error) {
	if node != nil && node.Kind == coreyaml.Scalar {
		switch v := node.Value.(type) {
		case int:
			return float64(v), nil
		case float64:
			return v, nil
		}
	}
	s, err := stringValue(path, node)
	if err != nil {
		return 0, err
	}
	f, convErr := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(s), "%"), 64)
	if convErr != nil {
		return 0, fmt.Errorf("%s:%d: expected a number, got %q", path, node.Line, s)
	}
	return f, nil
}

func stringList(path string, node *coreyaml.Node) ([]string, error) {
	if node == nil {
		return nil, nil
	}
	switch node.Kind {
	case coreyaml.Scalar:
		s, err := stringValue(path, node)
		if err != nil || strings.TrimSpace(s) == "" {
			return nil, err
		}
		return []string{s}, nil
	case coreyaml.List:
		out := make([]string, 0, len(node.List))
		for _, item := range node.List {
			s, err := stringValue(path, item)
			if err != nil {
				return nil, err
			}
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
		return out, nil
	default:
		return nil, fmt.Errorf("%s:%d: expected a string or a list of strings", path, node.Line)
	}
}

func mapString(path string, node *coreyaml.Node, key string) (string, error) {
	child, ok := node.Map[key]
	if !ok {
		return "", fmt.Errorf("%s:%d: missing %q", path, node.Line, key)
	}
	return stringValue(path, child)
}
