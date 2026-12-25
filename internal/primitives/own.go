package primitives

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
)

// Chain returns the primitives that own file, outermost first: the
// deepest primitive whose code covers it, preceded by its ancestors.
func (c *Registry) Chain(file string) []*Primitive {
	var owner *Primitive
	for _, p := range c.Primitives {
		if p.Owns(file) && (owner == nil || depth(p.ID) > depth(owner.ID)) {
			owner = p
		}
	}
	var chain []*Primitive
	for p := owner; p != nil; p = c.Parent(p) {
		chain = append([]*Primitive{p}, chain...)
	}
	return chain
}

func (p *Primitive) Owns(file string) bool { return matchAny(p.Code, file) }

func matchAny(refs []Ref, file string) bool {
	return slices.ContainsFunc(refs, func(ref Ref) bool { return matchesPath(ref.Value, file) })
}

func matchesPath(entry, file string) bool {
	if strings.HasSuffix(entry, "/") {
		return strings.HasPrefix(file, entry)
	}
	ok, _ := path.Match(entry, file)
	return ok
}

// Applied is an invariant that governs a file its primitive does not own,
// or a north-star invariant applied to the file.
type Applied struct {
	Primitive *Primitive
	NorthStar *NorthStar
	Invariant Invariant
}

// OwnerID returns the primitive or north-star ID that declares this invariant.
func (a Applied) OwnerID() string {
	if a.Primitive != nil {
		return a.Primitive.ID
	}
	if a.NorthStar != nil {
		return a.NorthStar.ID
	}
	return ""
}

// AppliedTo lists the invariants whose applies covers file, leaving out
// those of primitives on file's own chain: those are shown already.
func (c *Registry) AppliedTo(file string) []Applied {
	chain := c.Chain(file)
	var out []Applied
	for _, ns := range c.NorthStars {
		for _, inv := range ns.Invariants {
			if matchAny(inv.Applies, file) {
				out = append(out, Applied{NorthStar: ns, Invariant: inv})
			}
		}
	}
	for _, p := range c.Primitives {
		if slices.Contains(chain, p) {
			continue
		}
		for _, inv := range p.Invariants {
			if matchAny(inv.Applies, file) {
				out = append(out, Applied{Primitive: p, Invariant: inv})
			}
		}
	}
	return out
}

// TwinsOf lists every twins entry, in any primitive, with a site in file.
func (c *Registry) TwinsOf(file string) []Twin {
	var out []Twin
	for _, p := range c.Primitives {
		for _, twin := range p.Twins {
			for _, site := range twin.Sites {
				if site.Path == file {
					out = append(out, twin)
					break
				}
			}
		}
	}
	return out
}

// MatchedSite is one concrete source line matching a judged invariant's where selector.
type MatchedSite struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Func    string `json:"func,omitempty"`
	Snippet string `json:"snippet"`
}

// Check is one judged question and the changed files it applies to.
type Check struct {
	Primitive string        `json:"primitive"`
	Invariant string        `json:"invariant"`
	Rule      string        `json:"rule"`
	Question  string        `json:"question"`
	Where     string        `json:"where,omitempty"`
	Files     []string      `json:"files"`
	Sites     []MatchedSite `json:"sites,omitempty"`
}

// Checks lists the judge questions that apply to the changed files:
// one per invariant on each file's owner chain or whose applies covers
// the file, with its files grouped. When an invariant sets where, only
// files with at least one matching site are included.
func (c *Registry) Checks(changed []string) []Check {
	index := map[string]int{}
	var out []Check
	for _, file := range changed {
		for _, p := range c.Chain(file) {
			for _, inv := range p.Invariants {
				c.addCheckSite(p.ID, inv, file, index, &out)
			}
		}
		for _, a := range c.AppliedTo(file) {
			c.addCheckSite(a.OwnerID(), a.Invariant, file, index, &out)
		}
	}
	return out
}

func (c *Registry) addCheckSite(ownerID string, inv Invariant, file string, index map[string]int, out *[]Check) {
	if inv.Judge == "" {
		return
	}
	var sites []MatchedSite
	if inv.Where != "" {
		sites = c.matchWhereSites(file, inv.Where)
		if len(sites) == 0 {
			return
		}
	}
	key := ownerID + "/" + inv.ID
	i, ok := index[key]
	if !ok {
		i = len(*out)
		index[key] = i
		*out = append(*out, Check{Primitive: ownerID, Invariant: inv.ID, Rule: inv.Rule, Question: inv.Judge, Where: inv.Where})
	}
	(*out)[i].Files = append((*out)[i].Files, file)
	(*out)[i].Sites = append((*out)[i].Sites, sites...)
}

func (c *Registry) matchWhereSites(file, pattern string) []MatchedSite {
	re, err := regexp.Compile(pattern)
	if err != nil || c.fsys == nil {
		return nil
	}
	src, err := fs.ReadFile(c.fsys, file)
	if err != nil {
		return nil
	}
	scan := src
	if strings.HasSuffix(file, ".go") && !strings.Contains(pattern, "//") && !strings.Contains(pattern, "/*") {
		scan = blankGoComments(file, src)
	}
	enclosing := goFuncLines(file, src)
	origLines := strings.Split(string(src), "\n")
	scanLines := strings.Split(string(scan), "\n")
	var out []MatchedSite
	for idx, line := range scanLines {
		if !re.MatchString(line) {
			continue
		}
		lineNo := idx + 1
		snippet := strings.TrimSpace(line)
		if idx < len(origLines) {
			snippet = strings.TrimSpace(origLines[idx])
		}
		out = append(out, MatchedSite{
			File:    file,
			Line:    lineNo,
			Func:    enclosingFuncAt(enclosing, lineNo),
			Snippet: snippet,
		})
	}
	return out
}

func blankGoComments(file string, src []byte) []byte {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil || len(f.Comments) == 0 {
		return src
	}
	out := slices.Clone(src)
	for _, cg := range f.Comments {
		for _, c := range cg.List {
			start := fset.Position(c.Pos()).Offset
			end := fset.Position(c.End()).Offset
			for i := max(0, start); i < min(end, len(out)); i++ {
				if out[i] != '\n' {
					out[i] = ' '
				}
			}
		}
	}
	return out
}

type funcSpan struct {
	name       string
	start, end int
}

func goFuncLines(file string, src []byte) []funcSpan {
	if !strings.HasSuffix(file, ".go") {
		return nil
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, src, parser.SkipObjectResolution)
	if err != nil {
		return nil
	}
	var out []funcSpan
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		name := fn.Name.Name
		if recv := recvTypeName(fn); recv != "" {
			name = recv + "." + name
		}
		out = append(out, funcSpan{
			name:  name,
			start: fset.Position(fn.Pos()).Line,
			end:   fset.Position(fn.End()).Line,
		})
	}
	return out
}

func enclosingFuncAt(spans []funcSpan, line int) string {
	for _, sp := range spans {
		if line >= sp.start && line <= sp.end {
			return sp.name
		}
	}
	return ""
}
