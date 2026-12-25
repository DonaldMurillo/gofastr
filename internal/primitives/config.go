package primitives

import (
	"errors"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/settings"
	coreyaml "github.com/DonaldMurillo/gofastr/core/yaml"
)

const (
	ConfigFile        = settings.FileName
	NeutralConfigFile = "primitives.yml"
	retiredConfigFile = Dir + "/config.yml"
)

// ConceptRule defines a data-driven planner trigger that maps an English
// pattern to an effect, surface, owning primitives, path hints, and an
// optional block or guard rule conflict.
type ConceptRule struct {
	Effect     string   `json:"effect"`
	Surface    string   `json:"surface,omitempty"`
	Match      string   `json:"match"`
	Rule       string   `json:"rule,omitempty"`
	Severity   string   `json:"severity,omitempty"`
	Instead    string   `json:"instead,omitempty"`
	Primitives []string `json:"primitives,omitempty"`
	Paths      []string `json:"paths,omitempty"`
	Line       int      `json:"-"`
	re         *regexp.Regexp
}

// PathAlias maps a domain token or filename RE2 pattern to repository paths
// during PlanWork grounding.
type PathAlias struct {
	Match string   `json:"match"`
	Paths []string `json:"paths"`
	Line  int      `json:"-"`
	re    *regexp.Regexp
}

// Options customizes Registry loading for non-GoFastr or polyglot repositories.
// Zero values preserve default behavior.
type Options struct {
	ConfigFile        string
	ToolCommand       string
	ImportCheckPkg    string
	DocsPrefixes      []string
	DirectivePrefixes []string
	Concepts          []ConceptRule
	PathAliases       []PathAlias
	Languages         []LanguageAdapter
}

func HasRegistryErrors(findings []Finding) bool {
	for _, f := range findings {
		if f.File != ConfigFile && f.File != NeutralConfigFile && f.File != retiredConfigFile {
			return true
		}
	}
	return false
}

// Strict reports whether lint runs strict checks. Only primitives.strict: false opts out.
func (c *Registry) Strict() bool { return c.config.strict }

type projectConfig struct {
	file                string
	strict              bool
	ownedGo             []Ref
	dir, suite, catalog Ref
	toolCommand         string
	importCheckPkg      string
	docsPrefixes        []string
	directivePrefixes   []string
	concepts            []ConceptRule
	pathAliases         []PathAlias
}

func defaultConfig() projectConfig {
	return projectConfig{
		file:         ConfigFile,
		strict:       true,
		dir:          Ref{Value: "internal/analyzers"},
		suite:        Ref{Value: "internal/analyzers/suite/suite.go"},
		catalog:      Ref{Value: "framework/contracts/catalog.go"},
		docsPrefixes: []string{"docs/", "framework/docs/content/"},
	}
}

func (c *Registry) loadConfig(opts Options, findings *[]Finding) error {
	c.config = defaultConfig()
	if err := c.checkRetiredConfig(findings); err != nil {
		return err
	}
	if opts.ConfigFile != "" {
		c.config.file = opts.ConfigFile
		if err := c.loadStandaloneConfigFile(opts.ConfigFile, findings); err != nil {
			return err
		}
		c.config.applyOptions(opts, findings)
		return nil
	}
	if err := c.loadDefaultConfigFile(findings); err != nil {
		return err
	}
	c.config.applyOptions(opts, findings)
	return nil
}

func (c *Registry) checkRetiredConfig(findings *[]Finding) error {
	if _, err := c.dir.Lstat(retiredConfigFile); err == nil {
		*findings = append(*findings, Finding{retiredConfigFile, 1, "move these settings under primitives: in " + ConfigFile})
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (c *Registry) loadDefaultConfigFile(findings *[]Finding) error {
	entries, err := fs.ReadDir(c.fsys, ".")
	if err != nil {
		return err
	}
	if checkConfigCaseMismatch(entries, findings) {
		return nil
	}
	info, err := c.dir.Lstat(ConfigFile)
	if errors.Is(err, fs.ErrNotExist) {
		return c.loadNeutralFallback(findings)
	}
	if err != nil {
		return err
	}
	if _, nErr := c.dir.Lstat(NeutralConfigFile); nErr == nil {
		*findings = append(*findings, Finding{NeutralConfigFile, 1, "both " + ConfigFile + " and " + NeutralConfigFile + " exist; keep primitives settings in one file"})
	}
	if !info.Mode().IsRegular() {
		*findings = append(*findings, Finding{ConfigFile, 1, "expected a regular file"})
		return nil
	}
	return c.loadSettingsFile(findings)
}

func checkConfigCaseMismatch(entries []fs.DirEntry, findings *[]Finding) bool {
	for _, entry := range entries {
		name := entry.Name()
		if name != ConfigFile && strings.EqualFold(name, ConfigFile) {
			*findings = append(*findings, Finding{ConfigFile, 1, "rename " + name + " to " + ConfigFile + " so every checkout uses the same settings"})
			return true
		}
		if name != NeutralConfigFile && strings.EqualFold(name, NeutralConfigFile) {
			*findings = append(*findings, Finding{NeutralConfigFile, 1, "rename " + name + " to " + NeutralConfigFile + " so every checkout uses the same settings"})
			return true
		}
	}
	return false
}

func (c *Registry) loadSettingsFile(findings *[]Finding) error {
	c.config.file = ConfigFile
	name := filepath.Join(c.Root, ConfigFile)
	file, err := settings.Load(name)
	if err != nil {
		if _, ok := errors.AsType[*fs.PathError](err); ok {
			return err
		}
		d := decoder{file: ConfigFile, findings: findings}
		d.yamlErr(errors.New(strings.TrimPrefix(err.Error(), name+": ")))
		return nil
	}
	c.config.decode(file, findings)
	return nil
}

func (c *Registry) loadNeutralFallback(findings *[]Finding) error {
	info, err := c.dir.Lstat(NeutralConfigFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		*findings = append(*findings, Finding{NeutralConfigFile, 1, "expected a regular file"})
		return nil
	}
	c.config.file = NeutralConfigFile
	return c.loadStandaloneConfigFile(NeutralConfigFile, findings)
}

func (c *Registry) loadStandaloneConfigFile(rel string, findings *[]Finding) error {
	data, err := fs.ReadFile(c.fsys, rel)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	cfg, _, ok := decodeStandaloneConfigBytes(rel, data, findings)
	if ok {
		c.config = cfg
	}
	return nil
}

func decodeStandaloneConfigBytes(rel string, data []byte, findings *[]Finding) (projectConfig, bool, bool) {
	cfg := defaultConfig()
	cfg.file = rel
	if strings.TrimSpace(string(data)) == "" {
		return cfg, false, true
	}
	d := decoder{file: rel, lines: strings.Split(string(data), "\n"), findings: findings}
	root, err := coreyaml.Parse(string(data))
	if err != nil {
		d.yamlErr(err)
		return cfg, false, false
	}
	if root == nil {
		return cfg, false, true
	}
	if root.Kind == coreyaml.Map && root.Map["primitives"] != nil {
		if !d.mapping(root, rel, "version", "primitives") {
			return cfg, false, false
		}
		root = root.Map["primitives"]
	}
	if !d.mapping(root, "primitives", configAllowedKeys...) {
		return cfg, false, false
	}
	d.config(root, &cfg)
	return cfg, true, true
}

var configAllowedKeys = []string{
	"strict", "owned_go", "analyzers", "contracts",
	"concepts", "path_aliases", "docs_prefixes",
	"directive_prefixes", "tool_command", "import_check_pkg",
}

func (cfg *projectConfig) decode(file settings.File, findings *[]Finding) {
	d := decoder{file: ConfigFile, findings: findings}
	root := file.Section("primitives")
	if root != nil && d.mapping(root, "primitives", configAllowedKeys...) {
		d.config(root, cfg)
	}
}

func (cfg *projectConfig) applyOptions(opts Options, findings *[]Finding) {
	if opts.ToolCommand != "" {
		cfg.toolCommand = opts.ToolCommand
	}
	if opts.ImportCheckPkg != "" {
		cfg.importCheckPkg = opts.ImportCheckPkg
	}
	if len(opts.DocsPrefixes) > 0 {
		cfg.docsPrefixes = slices.Clone(opts.DocsPrefixes)
	}
	if len(opts.DirectivePrefixes) > 0 {
		cfg.directivePrefixes = append(cfg.directivePrefixes, opts.DirectivePrefixes...)
	}
	d := decoder{file: cfg.file, findings: findings}
	for _, cr := range opts.Concepts {
		if d.validateConcept(&cr, true) {
			cfg.concepts = append(cfg.concepts, cr)
		}
	}
	for _, pa := range opts.PathAliases {
		if d.validatePathAlias(&pa, true) {
			cfg.pathAliases = append(cfg.pathAliases, pa)
		}
	}
}

func (cr *ConceptRule) compiledRegex() *regexp.Regexp {
	if cr.re == nil && cr.Match != "" {
		cr.re, _ = regexp.Compile(cr.Match)
	}
	return cr.re
}

func (pa *PathAlias) compiledRegex() *regexp.Regexp {
	if pa.re == nil && pa.Match != "" {
		pa.re, _ = regexp.Compile(pa.Match)
	}
	return pa.re
}

func (d decoder) config(root *coreyaml.Node, cfg *projectConfig) {
	if n := root.Map["strict"]; n != nil {
		b, err := coreyaml.BoolValue(n, "strict")
		if err != nil {
			d.errf(n.Line, "%v", err)
		} else {
			cfg.strict = b
		}
	}
	if n := root.Map["analyzers"]; n != nil && d.mapping(n, "analyzers", "dir", "suite") {
		cfg.dir = d.configPath(n, "dir")
		cfg.suite = d.configPath(n, "suite")
	}
	if n := root.Map["contracts"]; n != nil && d.mapping(n, "contracts", "catalog") {
		cfg.catalog = d.configPath(n, "catalog")
	}
	if n := root.Map["owned_go"]; n != nil {
		cfg.ownedGo = d.ownedGo(root)
	}
	d.decodeExtendedConfig(root, cfg)
}

func (d decoder) decodeExtendedConfig(root *coreyaml.Node, cfg *projectConfig) {
	if root.Map["tool_command"] != nil {
		cfg.toolCommand = d.str(root, "tool_command", true)
	}
	if root.Map["import_check_pkg"] != nil {
		cfg.importCheckPkg = d.str(root, "import_check_pkg", true)
	}
	if root.Map["docs_prefixes"] != nil {
		cfg.docsPrefixes = d.strSlice(root, "docs_prefixes")
	}
	if root.Map["directive_prefixes"] != nil {
		cfg.directivePrefixes = d.strSlice(root, "directive_prefixes")
	}
	if root.Map["concepts"] != nil {
		cfg.concepts = d.decodeConcepts(root.Map["concepts"])
	}
	if root.Map["path_aliases"] != nil {
		cfg.pathAliases = d.decodePathAliases(root.Map["path_aliases"])
	}
}

func (d decoder) strSlice(parent *coreyaml.Node, key string) []string {
	refs := d.refs(parent, key)
	out := make([]string, 0, len(refs))
	for _, r := range refs {
		out = append(out, r.Value)
	}
	return out
}

func (d decoder) decodeConcepts(n *coreyaml.Node) []ConceptRule {
	if n.Kind != coreyaml.List {
		d.errf(n.Line, "concepts must be a list")
		return nil
	}
	var out []ConceptRule
	for _, item := range n.List {
		if !d.mapping(item, "concept", "effect", "surface", "match", "rule", "severity", "instead", "primitives", "paths") {
			continue
		}
		cr := ConceptRule{
			Effect:     d.str(item, "effect", true),
			Surface:    d.str(item, "surface", false),
			Match:      d.str(item, "match", true),
			Rule:       d.str(item, "rule", false),
			Severity:   d.str(item, "severity", false),
			Instead:    d.str(item, "instead", false),
			Primitives: d.strSlice(item, "primitives"),
			Paths:      d.strSlice(item, "paths"),
			Line:       item.Line,
		}
		if d.validateConcept(&cr, false) {
			out = append(out, cr)
		}
	}
	return out
}

func (d decoder) validateConcept(cr *ConceptRule, checkRequired bool) bool {
	line := max(1, cr.Line)
	ok := cr.Effect != "" && cr.Match != ""
	if checkRequired && cr.Effect == "" {
		d.errf(line, "concept requires effect")
	}
	if cr.Match == "" {
		if checkRequired {
			d.errf(line, "concept %q requires match", cr.Effect)
		}
	} else if re, err := regexp.Compile(cr.Match); err != nil {
		d.errf(line, "concept %q match regex: %v", cr.Effect, err)
		ok = false
	} else {
		cr.re = re
	}
	if cr.Severity != "" && cr.Severity != "block" && cr.Severity != "guard" {
		d.errf(line, "concept %q severity %q must be block or guard", cr.Effect, cr.Severity)
		ok = false
	} else if cr.Severity != "" && cr.Rule == "" {
		d.errf(line, "concept %q sets severity %q without rule", cr.Effect, cr.Severity)
		ok = false
	}
	return ok
}

func (d decoder) decodePathAliases(n *coreyaml.Node) []PathAlias {
	if n.Kind != coreyaml.List {
		d.errf(n.Line, "path_aliases must be a list")
		return nil
	}
	var out []PathAlias
	for _, item := range n.List {
		if !d.mapping(item, "path_alias", "match", "paths") {
			continue
		}
		pa := PathAlias{
			Match: d.str(item, "match", true),
			Paths: d.strSlice(item, "paths"),
			Line:  item.Line,
		}
		if d.validatePathAlias(&pa, false) {
			out = append(out, pa)
		}
	}
	return out
}

func (d decoder) validatePathAlias(pa *PathAlias, checkRequired bool) bool {
	line := max(1, pa.Line)
	ok := pa.Match != ""
	if checkRequired && pa.Match == "" {
		d.errf(line, "path_alias requires match")
	}
	if pa.Match != "" {
		if re, err := regexp.Compile(pa.Match); err != nil {
			d.errf(line, "path_alias match regex: %v", err)
			ok = false
		} else {
			pa.re = re
		}
	}
	if len(pa.Paths) == 0 {
		d.errf(line, "path_alias requires at least one path")
		ok = false
	}
	return ok
}

func (d decoder) ownedGo(root *coreyaml.Node) []Ref {
	refs := d.refs(root, "owned_go")
	if len(refs) == 0 {
		d.errf(root.Map["owned_go"].Line, "owned_go cannot be empty")
	}
	for i, ref := range refs {
		d.checkConfigPath(ref)
		for _, other := range refs[:i] {
			if containsTree(ref.Value, other.Value) || containsTree(other.Value, ref.Value) {
				d.errf(ref.Line, "owned_go roots %q and %q overlap", ref.Value, other.Value)
			}
		}
	}
	return refs
}

func containsTree(parent, child string) bool {
	return parent == "." || parent == child || strings.HasPrefix(child, parent+"/")
}

func (d decoder) configPath(n *coreyaml.Node, key string) Ref {
	value := d.str(n, key, true)
	if value == "" {
		return Ref{}
	}
	ref := Ref{Value: value, Line: n.Map[key].Line}
	d.checkConfigPath(ref)
	if key != "dir" && !strings.HasSuffix(value, ".go") {
		d.errf(ref.Line, "%s must name a .go file", key)
	}
	return ref
}

func projectPath(name string) bool {
	return fs.ValidPath(name) && !strings.ContainsAny(name, `\:*?[]`)
}

func (d decoder) checkConfigPath(ref Ref) {
	if !projectPath(ref.Value) {
		d.errf(ref.Line, "%q must be a clean project-relative path with forward slashes", ref.Value)
	}
}
