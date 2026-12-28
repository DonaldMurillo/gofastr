package scan

import (
	"go/token"
	"go/types"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/upgrade"
	"golang.org/x/tools/go/packages"
)

func (e *engine) fallbackPackage(p *packages.Package) {
	aliases := importAliases(p)
	for _, byPath := range aliases {
		byPath[p.PkgPath] = append(byPath[p.PkgPath], ".")
	}
	typeAliases := typeAliasesOf(p)
	var errs []errAt
	for _, te := range p.TypeErrors {
		errs = append(errs, errAt{p.Fset.Position(te.Pos), te.Msg})
	}
	for _, pe := range p.Errors {
		if echoed, ok := compilerEcho(pe.Msg, e.loadDir(p)); ok {
			errs = append(errs, echoed...)
			continue
		}
		pos, _ := parsePos(pe.Pos)
		errs = append(errs, errAt{pos, pe.Msg})
	}
	for _, er := range errs {
		rel := ""
		if er.pos.Line > 0 {
			var ok bool
			if rel, ok = e.relToRoot(er.pos.Filename); !ok {
				continue
			}
		}
		if !e.matchErrAt(er.pos, rel, er.msg, aliases[er.pos.Filename], typeAliases) {
			e.pendingErrs = append(e.pendingErrs,
				Hit{File: rel, Line: er.pos.Line, Col: er.pos.Column, Why: er.msg})
		}
	}
}

func (e *engine) explainedByLine(h Hit) bool {
	if h.File == "" || !e.goHitLines[lineKey{h.File, h.Line}] {
		return false
	}
	for n, hs := range e.hits {
		for _, hit := range hs {
			if hit.File == h.File && hit.Line == h.Line && e.hitNamesError(n, hit, h.Why) {
				return true
			}
		}
	}
	return false
}

func (e *engine) hitNamesError(n *upgrade.Note, hit Hit, msg string) bool {
	if path, ok := strings.CutPrefix(hit.Why, "import "); ok {
		return errNamesImport(msg, path)
	}
	for _, sm := range n.Find.Shapes {
		tag := sm.Symbol.String() + " shape"
		if hit.Why != tag && !strings.HasPrefix(hit.Why, tag+" ") {
			continue
		}
		if e.errNamesHitSymbol(msg, sm.Symbol) {
			return true
		}
	}
	if rest, ok := strings.CutPrefix(hit.Why, "field "); ok {
		for _, fm := range n.Find.Fields {
			if rest != fm.Field.String() && !strings.HasPrefix(rest, fm.Field.String()+" ") {
				continue
			}
			if e.errNamesHitSymbol(msg, fm.Field) {
				return true
			}
		}
		return false
	}
	for _, sym := range n.Find.Uses {
		if sym.String() == hit.Why {
			return e.errNamesHitSymbol(msg, sym)
		}
	}
	return false
}

func (e *engine) explainedByShapeSite(h Hit) bool {
	if h.File == "" {
		return false
	}
	explained := false
	for _, s := range e.shapeSites[lineKey{h.File, h.Line}] {
		if !e.errNamesHitSymbol(h.Why, s.sym) {
			continue
		}
		e.addGo(s.n, Hit{File: h.File, Line: h.Line, Col: s.col, Why: s.sym.String() + " shape", Err: h.Why})
		explained = true
	}
	return explained
}

func (e *engine) errNamesHitSymbol(msg string, sym upgrade.Symbol) bool {
	if sym.Member != "" && strings.Contains(msg, "in struct literal") {
		return true
	}
	spellings := []string{
		pkgNameFor(sym.Pkg, e.pkgNames) + "." + sym.Name,
		strconv.Quote(sym.Pkg) + "." + sym.Name,
		sym.Name,
	}
	if sym.Member != "" {
		spellings = append(spellings, sym.Member)
	}
	return errNamesSymbol(msg, spellings, sym.Member)
}

func compilerEcho(msg, dir string) ([]errAt, bool) {
	header, body, ok := strings.Cut(msg, "\n")
	if !ok || !strings.HasPrefix(header, "# ") {
		return nil, false
	}
	var out []errAt
	for line := range strings.SplitSeq(body, "\n") {
		loc, text, ok := strings.Cut(strings.TrimSpace(line), ": ")
		if !ok {
			continue
		}
		pos, ok := parsePos(loc)
		if !ok {
			continue
		}
		if !filepath.IsAbs(pos.Filename) {
			pos.Filename = filepath.Join(dir, pos.Filename)
		}
		out = append(out, errAt{pos, text})
	}
	return out, true
}

func (e *engine) loadDir(p *packages.Package) string {
	if p.Module != nil && p.Module.Dir != "" {
		return p.Module.Dir
	}
	return e.moduleRoot
}

type errAt struct {
	pos token.Position
	msg string
}

func importAliases(p *packages.Package) map[string]map[string][]string {
	out := map[string]map[string][]string{}
	srcs := compiledSources(p)
	for i, f := range p.Syntax {
		if i >= len(srcs) {
			break
		}
		byPath := map[string][]string{}
		for _, spec := range f.Imports {
			if spec.Name == nil || spec.Name.Name == "_" {
				continue
			}
			if ipath, err := strconv.Unquote(spec.Path.Value); err == nil {
				byPath[ipath] = append(byPath[ipath], spec.Name.Name)
			}
		}
		out[srcs[i]] = byPath
	}
	return out
}

type typeName struct{ pkg, name string }

func typeAliasesOf(p *packages.Package) map[typeName][]typeName {
	out := map[typeName][]typeName{}
	scopes := make([]*packages.Package, 0, len(p.Imports)+1)
	scopes = append(scopes, p)
	for _, path := range slices.Sorted(maps.Keys(p.Imports)) {
		scopes = append(scopes, p.Imports[path])
	}
	for _, imp := range scopes {
		if imp.Types == nil {
			continue
		}
		scope := imp.Types.Scope()
		for _, name := range scope.Names() {
			tn, ok := scope.Lookup(name).(*types.TypeName)
			if !ok || !tn.IsAlias() {
				continue
			}
			named, ok := types.Unalias(tn.Type()).(*types.Named)
			if !ok || named.Obj().Pkg() == nil {
				continue
			}
			target := typeName{named.Obj().Pkg().Path(), named.Obj().Name()}
			out[target] = append(out[target], typeName{imp.PkgPath, name})
		}
	}
	return out
}

func (e *engine) matchErrAt(pos token.Position, rel, msg string, aliases map[string][]string, typeAliases map[typeName][]typeName) bool {
	matched := false
	for _, n := range e.notes {
		for _, sym := range n.Find.Uses {
			spellings := e.spellings(typeName{sym.Pkg, sym.Name}, aliases, typeAliases)
			if !errNamesSymbol(msg, spellings, sym.Member) {
				continue
			}
			e.addGo(n, Hit{File: rel, Line: pos.Line, Col: pos.Column, Why: sym.String(), Err: msg})
			matched = true
		}
		for _, sm := range n.Find.Shapes {
			spellings := e.spellings(typeName{sm.Symbol.Pkg, sm.Symbol.Name}, aliases, typeAliases)
			if !errNamesSymbol(msg, spellings, sm.Symbol.Member) {
				continue
			}
			e.addGo(n, Hit{File: rel, Line: pos.Line, Col: pos.Column, Why: sm.Symbol.String() + " shape", Err: msg})
			matched = true
		}
		for _, fm := range n.Find.Fields {
			if fm.Conditioned() {
				continue
			}
			spellings := e.spellings(typeName{fm.Field.Pkg, fm.Field.Name}, aliases, typeAliases)
			if !errNamesSymbol(msg, spellings, fm.Field.Member) {
				continue
			}
			e.addGo(n, Hit{File: rel, Line: pos.Line, Col: pos.Column, Why: "field " + fm.Field.String(), Err: msg})
			matched = true
		}
		for _, entry := range n.Find.Imports {
			if !errNamesImport(msg, entry) {
				continue
			}
			e.addGo(n, Hit{File: rel, Line: pos.Line, Col: pos.Column, Why: "import " + entry, Err: msg})
			matched = true
		}
	}
	return matched
}

func (e *engine) spellings(t typeName, aliases map[string][]string, typeAliases map[typeName][]typeName) []string {
	out := e.qualified(t, aliases)
	for _, a := range typeAliases[t] {
		out = append(out, e.qualified(a, aliases)...)
	}
	return out
}

func (e *engine) qualified(t typeName, aliases map[string][]string) []string {
	out := []string{
		pkgNameFor(t.pkg, e.pkgNames) + "." + t.name,
		strconv.Quote(t.pkg) + "." + t.name,
	}
	for _, local := range aliases[t.pkg] {
		if local == "." {
			out = append(out, t.name)
			continue
		}
		out = append(out, local+"."+t.name)
	}
	return out
}

func errNamesSymbol(msg string, spellings []string, member string) bool {
	named := false
	for _, q := range spellings {
		if containsWord(msg, q) {
			named = true
			break
		}
	}
	if !named {
		return false
	}
	return member == "" || containsWord(msg, member)
}

func pkgNameFor(pkgPath string, pkgNames map[string]string) string {
	if n, ok := pkgNames[pkgPath]; ok && n != "" {
		return n
	}
	if i := strings.LastIndex(pkgPath, "/"); i >= 0 {
		return pkgPath[i+1:]
	}
	return pkgPath
}

func errNamesImport(msg, entry string) bool {
	if prefix, ok := strings.CutSuffix(entry, "/..."); ok {
		return containsPathPrefix(msg, prefix)
	}
	return containsPathToken(msg, entry)
}

func containsDelimited(s, sub string, delim func(byte) bool) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] != sub {
			continue
		}
		left := i == 0 || !delim(s[i-1])
		right := i+len(sub) == len(s) || !delim(s[i+len(sub)])
		if left && right {
			return true
		}
	}
	return false
}

func containsWord(s, word string) bool {
	return containsDelimited(s, word, isWordByte)
}

func isWordByte(c byte) bool {
	return c == '_' ||
		(c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

func containsPathToken(s, p string) bool {
	return containsDelimited(s, p, isPathByte)
}

func containsPathPrefix(s, prefix string) bool {
	for i := 0; i+len(prefix) <= len(s); i++ {
		if s[i:i+len(prefix)] != prefix {
			continue
		}
		if i > 0 && isPathByte(s[i-1]) {
			continue
		}
		if i+len(prefix) == len(s) || s[i+len(prefix)] == '/' || !isPathByte(s[i+len(prefix)]) {
			return true
		}
	}
	return false
}

func isPathByte(c byte) bool {
	return isWordByte(c) || c == '.' || c == '/' || c == '-' || c == '~' || c == '+'
}

func parsePos(s string) (token.Position, bool) {
	if s == "" || s == "-" {
		return token.Position{}, false
	}
	i := strings.LastIndex(s, ":")
	if i < 0 {
		return token.Position{Filename: s}, false
	}
	right, colErr := strconv.Atoi(s[i+1:])
	file := s[:i]
	j := strings.LastIndex(file, ":")
	if colErr == nil && j >= 0 {
		if line, err := strconv.Atoi(file[j+1:]); err == nil {
			return token.Position{Filename: file[:j], Line: line, Column: right}, true
		}
	}
	if colErr == nil {
		return token.Position{Filename: file, Line: right, Column: 1}, true
	}
	return token.Position{Filename: s}, false
}
