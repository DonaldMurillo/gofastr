package primitives

import (
	"errors"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/settings"
	coreyaml "github.com/DonaldMurillo/gofastr/core/yaml"
)

const ConfigFile = settings.FileName
const retiredConfigFile = Dir + "/config.yml"

func HasRegistryErrors(findings []Finding) bool {
	for _, f := range findings {
		if f.File != ConfigFile && f.File != retiredConfigFile {
			return true
		}
	}
	return false
}

// Strict reports whether lint runs strict checks. Only primitives.strict: false opts out.
func (c *Registry) Strict() bool { return c.config.strict }

type projectConfig struct {
	strict              bool
	ownedGo             []Ref
	dir, suite, catalog Ref
}

func defaultConfig() projectConfig {
	return projectConfig{
		strict:  true,
		dir:     Ref{Value: "internal/analyzers"},
		suite:   Ref{Value: "internal/analyzers/suite/suite.go"},
		catalog: Ref{Value: "framework/contracts/catalog.go"},
	}
}

func (c *Registry) loadConfig(findings *[]Finding) error {
	c.config = defaultConfig()
	if _, err := c.dir.Lstat(retiredConfigFile); err == nil {
		*findings = append(*findings, Finding{retiredConfigFile, 1, "move these settings under primitives: in " + ConfigFile})
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	entries, err := fs.ReadDir(c.fsys, ".")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if name := entry.Name(); name != ConfigFile && strings.EqualFold(name, ConfigFile) {
			*findings = append(*findings, Finding{ConfigFile, 1, "rename " + name + " to " + ConfigFile + " so every checkout uses the same settings"})
			return nil
		}
	}
	info, err := c.dir.Lstat(ConfigFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		*findings = append(*findings, Finding{ConfigFile, 1, "expected a regular file"})
		return nil
	}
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

func (cfg *projectConfig) decode(file settings.File, findings *[]Finding) {
	d := decoder{file: ConfigFile, findings: findings}
	root := file.Section("primitives")
	if root != nil && d.mapping(root, "primitives", "strict", "owned_go", "analyzers", "contracts") {
		d.config(root, cfg)
	}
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
