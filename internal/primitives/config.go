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
		if f.File == retiredConfigFile {
			continue
		}
		if strings.HasPrefix(f.File, Dir+"/") {
			return true
		}
	}
	return false
}

// Strict reports whether lint runs strict checks. Only primitives.strict: false opts out.
func (c *Registry) Strict() bool { return c.config.strict }

// DirectivePrefixes returns the extra Go directive prefixes configured for this registry.
func (c *Registry) DirectivePrefixes() []string { return slices.Clone(c.config.directivePrefixes) }

type projectConfig struct {
	file                string
	strict              bool
	ownedGo             []Ref
	ownedSource         []Ref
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
		if err := c.loadExplicitConfigFile(opts.ConfigFile, findings); err != nil {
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

func (c *Registry) loadExplicitConfigFile(rel string, findings *[]Finding) error {
	c.config.file = rel
	info, err := c.dir.Lstat(rel)
	if errors.Is(err, fs.ErrNotExist) {
		*findings = append(*findings, Finding{rel, 1, "config file not found"})
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		*findings = append(*findings, Finding{rel, 1, "expected a regular file"})
		return nil
	}
	if rel == ConfigFile {
		return c.loadSettingsFile(findings)
	}
	return c.loadStandaloneConfigFile(rel, findings)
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
		if v := root.Map["version"]; v != nil && (v.Kind != coreyaml.Scalar || (v.Value != int64(1) && v.Value != "1")) {
			d.errf(v.Line, "version must be 1")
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
	"strict", "owned_go", "owned_source", "analyzers", "contracts",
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
	d := decoder{file: cfg.file, findings: findings}
	d.applyToolAndImportOpts(cfg, opts)
	if len(opts.DocsPrefixes) > 0 {
		cfg.docsPrefixes = slices.Clone(opts.DocsPrefixes)
	}
	d.applyDirectiveOpts(cfg, opts.DirectivePrefixes)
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

func (d decoder) applyToolAndImportOpts(cfg *projectConfig, opts Options) {
	if opts.ToolCommand != "" {
		d.setValidatedToolCommand(cfg, 1, opts.ToolCommand)
	}
	if opts.ImportCheckPkg != "" {
		d.setValidatedImportCheckPkg(cfg, 1, opts.ImportCheckPkg)
	}
}

func (d decoder) applyDirectiveOpts(cfg *projectConfig, prefixes []string) {
	for _, p := range prefixes {
		if !validDirectivePrefix(p) {
			d.errf(1, "directive_prefixes entry %q is too broad or empty; include a directive tag such as //mytool:", p)
			continue
		}
		cfg.directivePrefixes = append(cfg.directivePrefixes, p)
	}
}

func (d decoder) setValidatedToolCommand(cfg *projectConfig, line int, raw string) {
	if _, err := parseSafeToolCommand(raw); err != nil {
		d.errf(line, "tool_command: %v", err)
		return
	}
	cfg.toolCommand = raw
}

func (d decoder) setValidatedImportCheckPkg(cfg *projectConfig, line int, raw string) {
	if !validImportCheckPkg(raw) {
		d.errf(line, "import_check_pkg %q must be a valid Go import path", raw)
		return
	}
	cfg.importCheckPkg = raw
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
		cfg.ownedGo = d.ownedRoots(root, "owned_go")
	}
	if n := root.Map["owned_source"]; n != nil {
		cfg.ownedSource = d.ownedRoots(root, "owned_source")
	}
	d.decodeExtendedConfig(root, cfg)
}

func (d decoder) decodeExtendedConfig(root *coreyaml.Node, cfg *projectConfig) {
	if n := root.Map["tool_command"]; n != nil {
		if raw := d.str(root, "tool_command", true); raw != "" {
			d.setValidatedToolCommand(cfg, n.Line, raw)
		}
	}
	if n := root.Map["import_check_pkg"]; n != nil {
		if raw := d.str(root, "import_check_pkg", true); raw != "" {
			d.setValidatedImportCheckPkg(cfg, n.Line, raw)
		}
	}
	if root.Map["docs_prefixes"] != nil {
		cfg.docsPrefixes = d.strSlice(root, "docs_prefixes")
	}
	if root.Map["directive_prefixes"] != nil {
		cfg.directivePrefixes = d.decodeDirectivePrefixes(root)
	}
	if root.Map["concepts"] != nil {
		cfg.concepts = d.decodeConcepts(root.Map["concepts"])
	}
	if root.Map["path_aliases"] != nil {
		cfg.pathAliases = d.decodePathAliases(root.Map["path_aliases"])
	}
}

func (d decoder) decodeDirectivePrefixes(root *coreyaml.Node) []string {
	refs := d.refs(root, "directive_prefixes")
	var out []string
	for _, r := range refs {
		if !validDirectivePrefix(r.Value) {
			d.errf(r.Line, "directive_prefixes entry %q is too broad or empty; include a directive tag such as //mytool:", r.Value)
			continue
		}
		out = append(out, r.Value)
	}
	return out
}

// ParseSafeCommand splits a shell-free command line into argv tokens,
// rejecting shell metacharacters and control characters.
func ParseSafeCommand(raw string) ([]string, error) {
	return parseSafeToolCommand(raw)
}

func parseSafeToolCommand(raw string) ([]string, error) {
	if strings.ContainsAny(raw, ";|&$`()<>'\"\\*?[]~#{}\n\r\t") {
		return nil, errors.New("must not contain shell metacharacters or control characters")
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return nil, errors.New("must not contain control characters")
		}
	}
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return nil, errors.New("cannot be empty")
	}
	return fields, nil
}

func validDirectivePrefix(p string) bool {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" || trimmed != p {
		return false
	}
	if strings.HasPrefix(trimmed, "//") {
		rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "//"))
		return len(rest) >= 2
	}
	if strings.HasPrefix(trimmed, "/*") {
		rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "/*"))
		return len(rest) >= 2
	}
	return false
}

func validImportCheckPkg(pkg string) bool {
	if pkg == "" || strings.ContainsAny(pkg, " \t\r\n\"'\\`") {
		return false
	}
	for i := 0; i < len(pkg); i++ {
		if pkg[i] < 0x20 || pkg[i] == 0x7f {
			return false
		}
	}
	return true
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

func (d decoder) ownedRoots(root *coreyaml.Node, key string) []Ref {
	refs := d.refs(root, key)
	if len(refs) == 0 {
		d.errf(root.Map[key].Line, "%s cannot be empty", key)
	}
	for i, ref := range refs {
		d.checkConfigPath(ref)
		for _, other := range refs[:i] {
			if containsTree(ref.Value, other.Value) || containsTree(other.Value, ref.Value) {
				d.errf(ref.Line, "%s roots %q and %q overlap", key, ref.Value, other.Value)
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
