// Package primitives reads the primitives registry under primitives/: one
// primitive.yml per primitive, nested by directory, each carrying the
// primitive's invariants and decisions. primitives/README.md is the format.
package primitives

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	coreyaml "github.com/DonaldMurillo/gofastr/core/yaml"
)

const (
	Dir           = "primitives"
	PrimitiveFile = "primitive.yml"
)

type Registry struct {
	Root       string
	NorthStars []*NorthStar
	Primitives []*Primitive
	byID       map[string]*Primitive
	nsByID     map[string]*NorthStar
	unparsed   map[string]bool
	config     projectConfig
	languages  []LanguageAdapter
	dir        *os.Root
	fsys       fs.FS
}

// Close releases the directory handle the registry reads the tree
// through. A registry is not used after it.
func (c *Registry) Close() {
	if c != nil && c.dir != nil {
		_ = c.dir.Close()
	}
}

type Primitive struct {
	ID          string
	File        string
	Line        int
	Summary     string
	Code        []Ref
	Docs        []Ref
	OnChange    []Ref
	Obligations []Obligation
	Imports     []ImportRule
	Twins       []Twin
	Invariants  []Invariant
	Decisions   []Decision
}

// Twin is one job done in more than one place. Why says what keeps the
// sites apart. Status is TwinApart when their code cannot be shared and
// empty while they wait to be merged; Parity names the tests that pin
// the sites together.
type Twin struct {
	Job    string
	Why    string
	Status string
	Parity []Ref
	Sites  []Site
	Line   int
}

const TwinApart = "apart"

// Apart reports whether the twin is kept apart rather than waiting to be merged.
func (t Twin) Apart() bool { return t.Status == TwinApart }

type Site struct {
	Path string
	Note string
	Line int
}

// Ref is a path or pattern with the line that declared it.
type Ref struct {
	Value string
	Line  int
}

// ImportRule bans one package from the dependency closure of others.
type ImportRule struct {
	Deny    string
	From    []Ref
	Why     string
	Instead string
	Line    int
}

type Invariant struct {
	ID         string
	Rule       string
	EnforcedBy []Enforcer
	Judge      string
	Where      string
	// Applies lists files outside the primitive's own code that the rule
	// also governs, in the same pattern form as Code.
	Applies []Ref
	Line    int
}

// Enforcer names what fails when an invariant is broken.
type Enforcer struct {
	Kind string
	Ref  string
	Line int
}

const (
	KindTest                      = "test"
	KindTestFile                  = "test_file"
	KindProperty                  = "property"
	KindExhaustive                = "exhaustive"
	KindModel                     = "model"
	KindAnalyzer                  = "analyzer"
	KindContract                  = "contract"
	KindCheck                     = "check"
	KindMaxMarkdownFiles          = "max_markdown_files"
	KindMaxGoCommentPercent       = "max_go_comment_percent"
	KindMaxAgentsLines            = "max_agents_lines"
	KindMaxGoCommentLines         = "max_go_comment_lines"
	KindMaxGoInternalCommentLines = "max_go_internal_comment_lines"
	KindMaxGoDocCommentLines      = "max_go_doc_comment_lines"
	KindMaxSourceCommentLines     = "max_source_comment_lines"
	KindMaxSourceTestCommentLines = "max_source_test_comment_lines"
)

// EnforcerKinds names the supported registry checks in assurance report order.
func EnforcerKinds() []string {
	return []string{KindExhaustive, KindAnalyzer, KindContract, KindCheck, KindProperty, KindModel, KindTest, KindTestFile,
		KindMaxMarkdownFiles, KindMaxGoCommentPercent, KindMaxAgentsLines,
		KindMaxGoCommentLines, KindMaxGoInternalCommentLines, KindMaxGoDocCommentLines,
		KindMaxSourceCommentLines, KindMaxSourceTestCommentLines}
}

func (e Enforcer) IsGoTest() bool {
	switch e.Kind {
	case KindTest, KindProperty, KindExhaustive, KindModel:
		return true
	}
	return false
}

type Decision struct {
	ID           string
	Date         string
	Status       string
	Decision     string
	Rejected     []Rejected
	RevisitIf    string
	Upholds      []Ref
	SupersededBy string
	Line         int
}

type Rejected struct {
	Option string
	Why    string
}

const (
	StatusAccepted   = "accepted"
	StatusSuperseded = "superseded"
)

// Finding is one problem in the registry, addressed as file:line.
type Finding struct {
	File string
	Line int
	Msg  string
}

func (f Finding) String() string { return fmt.Sprintf("%s:%d: %s", f.File, f.Line, f.Msg) }

var idPattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

var yamlErrorLine = regexp.MustCompile(`^yaml:(\d+):`)

// Load reads every primitive under root/primitives and every north star under
// root/primitives/northstars. Content problems come back as findings; only a
// tree that cannot be read is an error.
func Load(root string) (*Registry, []Finding, error) {
	return LoadWithOptions(root, Options{})
}

// LoadWithOptions reads the registry with optional configuration overrides and
// custom LanguageAdapter registrations.
func LoadWithOptions(root string, opts Options) (*Registry, []Finding, error) {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, nil, err
	}
	c := &Registry{
		Root:      root,
		byID:      map[string]*Primitive{},
		nsByID:    map[string]*NorthStar{},
		unparsed:  map[string]bool{},
		languages: resolveAdapters(opts.Languages),
		dir:       dir,
		fsys:      dir.FS(),
	}
	var findings []Finding
	if err := c.loadConfig(opts, &findings); err != nil {
		return nil, nil, errors.Join(err, dir.Close())
	}
	if err := c.loadPrimitives(&findings); err != nil {
		return nil, nil, errors.Join(err, dir.Close())
	}
	if err := c.loadNorthStars(&findings); err != nil {
		return nil, nil, errors.Join(err, dir.Close())
	}
	return c, findings, nil
}

// Languages returns the active language adapters registered on this Registry.
func (c *Registry) Languages() []LanguageAdapter {
	return slices.Clone(c.languages)
}

// IsSourceFile reports whether rel is a non-test source file recognized by an
// active language adapter.
func (c *Registry) IsSourceFile(rel string) bool {
	ad := adapterForPath(c.languages, rel)
	return ad != nil && !ad.IsTestFile(rel)
}

// IsTestFile reports whether rel is a test file recognized by an active
// language adapter.
func (c *Registry) IsTestFile(rel string) bool {
	return isTestSourcePath(c.languages, rel)
}

func (c *Registry) loadPrimitives(findings *[]Finding) error {
	err := fs.WalkDir(c.fsys, Dir, func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Name() != PrimitiveFile {
			return nil
		}
		return c.loadPrimitiveFile(rel, findings)
	})
	if err != nil {
		return err
	}
	slices.SortFunc(c.Primitives, func(a, b *Primitive) int { return strings.Compare(a.ID, b.ID) })
	return nil
}

func (c *Registry) loadPrimitiveFile(rel string, findings *[]Finding) error {
	src, err := fs.ReadFile(c.fsys, rel)
	if err != nil {
		return err
	}
	id := primitiveIDFromPath(rel, findings)
	if other := c.byID[id]; other != nil {
		*findings = append(*findings, Finding{File: rel, Line: 1, Msg: fmt.Sprintf("primitive %q is also declared by %s", id, other.File)})
		return nil
	}
	prim := parsePrimitive(rel, id, src, findings)
	if prim == nil {
		c.unparsed[id] = true
		return nil
	}
	c.Primitives = append(c.Primitives, prim)
	c.byID[prim.ID] = prim
	return nil
}

func primitiveIDFromPath(rel string, findings *[]Finding) string {
	segments := strings.Split(strings.Trim(strings.TrimPrefix(path.Dir(rel), Dir), "/"), "/")
	for _, seg := range segments {
		if seg != "" && !idPattern.MatchString(seg) {
			*findings = append(*findings, Finding{File: rel, Line: 1, Msg: fmt.Sprintf("directory %q is not a kebab-case primitive name", seg)})
		}
	}
	return strings.Join(segments, ".")
}

func (c *Registry) Primitive(id string) *Primitive { return c.byID[id] }

// Parent returns the primitive one level up, or nil at the top.
func (c *Registry) Parent(p *Primitive) *Primitive {
	if id := parentID(p.ID); id != "" {
		return c.byID[id]
	}
	return nil
}

// Children returns the primitives exactly one level below id; the
// empty id lists the top level.
func (c *Registry) Children(id string) []*Primitive {
	var out []*Primitive
	for _, p := range c.Primitives {
		if parentID(p.ID) == id {
			out = append(out, p)
		}
	}
	return out
}

func parentID(id string) string {
	i := strings.LastIndex(id, ".")
	if i < 0 {
		return ""
	}
	return id[:i]
}

func depth(id string) int { return strings.Count(id, ".") + 1 }

type decoder struct {
	file     string
	lines    []string
	findings *[]Finding
}

func (d decoder) errf(line int, format string, args ...any) {
	*d.findings = append(*d.findings, Finding{File: d.file, Line: line, Msg: fmt.Sprintf(format, args...)})
}

func (d decoder) mapping(n *coreyaml.Node, what string, allowed ...string) bool {
	if n.Kind != coreyaml.Map {
		d.errf(n.Line, "%s must be a mapping", what)
		return false
	}
	for _, k := range slices.Sorted(maps.Keys(n.Map)) {
		if !slices.Contains(allowed, k) {
			d.errf(n.Map[k].Line, "unknown key %q in %s (allowed: %s)", k, what, strings.Join(allowed, ", "))
		}
	}
	return true
}

func (d decoder) scalar(n *coreyaml.Node, what string) string {
	if n.Kind != coreyaml.Scalar {
		d.errf(n.Line, "%s must be a string", what)
		return ""
	}
	switch v := n.Value.(type) {
	case string:
		v = strings.TrimSpace(v)
		if d.cutByComment(n.Line, v) {
			d.errf(n.Line, "%s: an unquoted \" #\" starts a YAML comment and cuts the value short; quote it", what)
		}
		return v
	case int64:
		return strconv.FormatInt(v, 10)
	default:
		d.errf(n.Line, "%s must be a quoted string (YAML read it as %T)", what, n.Value)
		return ""
	}
}

func (d decoder) cutByComment(line int, v string) bool {
	if v == "" || line < 1 || line > len(d.lines) {
		return false
	}
	raw := d.lines[line-1]
	i := strings.Index(raw, v)
	if i <= 0 || raw[i-1] == '"' || raw[i-1] == '\'' {
		return false
	}
	return strings.HasPrefix(strings.TrimSpace(raw[i+len(v):]), "#")
}

func (d decoder) str(n *coreyaml.Node, key string, required bool) string {
	v := n.Map[key]
	if v == nil {
		if required {
			d.errf(n.Line, "missing %s", key)
		}
		return ""
	}
	s := d.scalar(v, key)
	if s == "" && required && v.Kind == coreyaml.Scalar {
		d.errf(v.Line, "%s is empty", key)
	}
	return s
}

func (d decoder) list(n *coreyaml.Node, key string) []*coreyaml.Node {
	v := n.Map[key]
	if v == nil {
		return nil
	}
	if v.Kind != coreyaml.List {
		d.errf(v.Line, "%s must be a list", key)
		return nil
	}
	return v.List
}

func (d decoder) refs(n *coreyaml.Node, key string) []Ref {
	var out []Ref
	for _, item := range d.list(n, key) {
		s := d.scalar(item, key+" entry")
		if s == "" {
			if item.Kind == coreyaml.Scalar {
				d.errf(item.Line, "%s entry is empty", key)
			}
			continue
		}
		out = append(out, Ref{Value: s, Line: item.Line})
	}
	return out
}

func (d decoder) id(n *coreyaml.Node, what string) string {
	id := d.str(n, "id", true)
	if id != "" && !idPattern.MatchString(id) {
		d.errf(n.Map["id"].Line, "%s id %q must be kebab-case (a-z, 0-9, single hyphens)", what, id)
	}
	return id
}

func (d decoder) yamlErr(err error) {
	line := 1
	if m := yamlErrorLine.FindStringSubmatch(err.Error()); m != nil {
		line, _ = strconv.Atoi(m[1])
	}
	d.errf(line, "%v", err)
}

func parsePrimitive(file, id string, src []byte, findings *[]Finding) *Primitive {
	d := decoder{file: file, lines: strings.Split(string(src), "\n"), findings: findings}
	root, err := coreyaml.Parse(string(src))
	if err != nil {
		d.yamlErr(err)
		return nil
	}
	if !d.mapping(root, "primitive", "primitive", "summary", "code", "docs", "on_change", "obligations", "imports", "twins", "invariants", "decisions") {
		return nil
	}
	p := &Primitive{ID: id, File: file, Line: root.Line}
	if id == "" {
		d.errf(root.Line, "%s sits at the registry root: a primitive needs its own directory", PrimitiveFile)
	}
	if declared := d.str(root, "primitive", true); declared != "" && declared != id {
		d.errf(root.Map["primitive"].Line, "primitive is %q but the directory makes it %q", declared, id)
	}
	p.Summary = d.str(root, "summary", true)
	p.Code = d.refs(root, "code")
	p.Docs = d.refs(root, "docs")
	p.OnChange = d.refs(root, "on_change")
	p.Obligations = d.parseObligations(root)
	p.Imports = d.parseImports(root)
	p.Twins = d.parseTwins(root)
	p.Invariants = d.parseInvariants(root)
	p.Decisions = d.parseDecisions(root)
	return p
}

func (d decoder) parseObligations(root *coreyaml.Node) []Obligation {
	var out []Obligation
	for _, n := range d.list(root, "obligations") {
		if !d.mapping(n, "obligations entry", "kind", "when", "targets", "command", "verified_by", "surface", "instruction", "why") {
			continue
		}
		ob := Obligation{
			Kind:        d.str(n, "kind", true),
			When:        d.str(n, "when", false),
			Targets:     d.refs(n, "targets"),
			Command:     d.str(n, "command", false),
			Surface:     d.str(n, "surface", false),
			Instruction: d.str(n, "instruction", false),
			Why:         d.str(n, "why", false),
			Line:        n.Line,
		}
		if vb := n.Map["verified_by"]; vb != nil {
			ob.VerifiedBy = Ref{Value: d.scalar(vb, "verified_by"), Line: vb.Line}
		}
		out = append(out, ob)
	}
	return out
}

func (d decoder) parseImports(root *coreyaml.Node) []ImportRule {
	var out []ImportRule
	for _, n := range d.list(root, "imports") {
		if !d.mapping(n, "imports entry", "deny", "from", "why", "instead") {
			continue
		}
		out = append(out, ImportRule{
			Deny:    d.str(n, "deny", true),
			From:    d.refs(n, "from"),
			Why:     d.str(n, "why", true),
			Instead: d.str(n, "instead", true),
			Line:    n.Line,
		})
	}
	return out
}

func (d decoder) parseTwins(root *coreyaml.Node) []Twin {
	var out []Twin
	for _, n := range d.list(root, "twins") {
		if !d.mapping(n, "twins entry", "job", "why", "status", "parity", "sites") {
			continue
		}
		out = append(out, d.parseTwin(n))
	}
	return out
}

func (d decoder) parseTwin(n *coreyaml.Node) Twin {
	twin := Twin{Job: d.str(n, "job", true), Why: d.str(n, "why", true), Status: d.str(n, "status", false), Parity: d.refs(n, "parity"), Line: n.Line}
	if v := n.Map["status"]; v != nil && v.Kind == coreyaml.Scalar && twin.Status == "" {
		d.errf(v.Line, "status for twins entry %q is empty: write apart, or leave status out while the sites wait to be merged", twin.Job)
	}
	for _, s := range d.list(n, "sites") {
		if !d.mapping(s, "site", "path", "note") {
			continue
		}
		twin.Sites = append(twin.Sites, Site{Path: d.str(s, "path", true), Note: d.str(s, "note", true), Line: s.Line})
	}
	return twin
}

func (d decoder) parseInvariants(root *coreyaml.Node) []Invariant {
	var out []Invariant
	for _, n := range d.list(root, "invariants") {
		if !d.mapping(n, "invariant", "id", "rule", "enforced_by", "judge", "where", "applies") {
			continue
		}
		inv := Invariant{
			ID:      d.id(n, "invariant"),
			Rule:    d.str(n, "rule", true),
			Judge:   d.str(n, "judge", false),
			Where:   d.str(n, "where", false),
			Applies: d.refs(n, "applies"),
			Line:    n.Line,
		}
		inv.EnforcedBy = d.parseEnforcers(n)
		out = append(out, inv)
	}
	return out
}

func (d decoder) parseEnforcers(n *coreyaml.Node) []Enforcer {
	kinds := EnforcerKinds()
	var out []Enforcer
	for _, e := range d.list(n, "enforced_by") {
		if !d.mapping(e, "enforced_by entry", kinds...) {
			continue
		}
		if len(e.Map) != 1 {
			d.errf(e.Line, "enforced_by entry names exactly one of %s", strings.Join(kinds, ", "))
			continue
		}
		for _, kind := range slices.Sorted(maps.Keys(e.Map)) {
			out = append(out, Enforcer{Kind: kind, Ref: d.scalar(e.Map[kind], kind), Line: e.Line})
		}
	}
	return out
}

func (d decoder) parseDecisions(root *coreyaml.Node) []Decision {
	var out []Decision
	for _, n := range d.list(root, "decisions") {
		if !d.mapping(n, "decision", "id", "date", "status", "decision", "rejected", "revisit_if", "upholds", "superseded_by") {
			continue
		}
		out = append(out, d.parseDecision(n))
	}
	return out
}

func (d decoder) parseDecision(n *coreyaml.Node) Decision {
	dec := Decision{
		ID:           d.id(n, "decision"),
		Date:         d.str(n, "date", false),
		Status:       d.str(n, "status", true),
		Decision:     d.str(n, "decision", true),
		RevisitIf:    d.str(n, "revisit_if", false),
		Upholds:      d.refs(n, "upholds"),
		SupersededBy: d.str(n, "superseded_by", false),
		Line:         n.Line,
	}
	for _, r := range d.list(n, "rejected") {
		if !d.mapping(r, "rejected entry", "option", "why") {
			continue
		}
		dec.Rejected = append(dec.Rejected, Rejected{Option: d.str(r, "option", true), Why: d.str(r, "why", true)})
	}
	return dec
}
