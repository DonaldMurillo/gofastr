package wasmcmd

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/astbase"
	"golang.org/x/tools/go/packages"
)

type sighting struct {
	use   *use
	where string
	// The app holds one of these linker names if it can reach the sighting.
	symbols []string
	inlined bool
}

func (s sighting) linked(linked map[string]bool) bool {
	return slices.ContainsFunc(s.symbols, func(name string) bool { return linked[name] })
}

// sightings type-checks the packages of paths that import one of uses.
func sightings(ctx context.Context, g *packageGraph, pattern string, paths []string) (map[string][]sighting, error) {
	found, patterns := map[string][]sighting{}, []string{}
	for _, path := range paths {
		switch {
		case !slices.ContainsFunc(g.byPath[path].imports(), func(path string) bool { return uses[path] != nil }):
		case path == g.root:
			patterns = append(patterns, pattern)
		default:
			patterns = append(patterns, path)
		}
	}
	if len(patterns) == 0 {
		return found, nil
	}
	loaded, err := packages.Load(&packages.Config{
		Context: ctx, Env: wasmEnv(), BuildFlags: []string{"-trimpath"},
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedImports |
			packages.NeedTypes | packages.NeedTypesSizes | packages.NeedSyntax | packages.NeedTypesInfo,
	}, patterns...)
	if err != nil {
		return nil, err
	}
	for _, p := range loaded {
		if len(p.Errors) > 0 {
			return nil, fmt.Errorf("read %s: %w", p.PkgPath, p.Errors[0])
		}
		prefix := symbolPrefix(p.PkgPath)
		if p.Name == "main" {
			prefix = "main"
		}
		for _, f := range p.Syntax {
			for _, decl := range f.Decls {
				found[p.PkgPath] = append(found[p.PkgPath], usedBy(decl, prefix, p.TypesInfo)...)
			}
		}
	}
	return found, nil
}

// usedBy counts a variable whose value no code makes at the start by its own name.
func usedBy(decl ast.Decl, prefix string, info *types.Info) (out []sighting) {
	switch d := decl.(type) {
	case *ast.FuncDecl:
		name := functionName(d)
		return usesIn(d, info, sighting{where: name, symbols: []string{prefix + "." + name}, inlined: true})
	case *ast.GenDecl:
		if d.Tok != token.VAR {
			return nil
		}
		for _, spec := range d.Specs {
			v, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			var names, symbols []string
			for _, id := range v.Names {
				names, symbols = append(names, id.Name), append(symbols, prefix+"."+id.Name)
			}
			if slices.ContainsFunc(v.Values, runsAtStart) {
				symbols = append(symbols, prefix+".init")
			}
			out = append(out, usesIn(v, info, sighting{where: "var " + strings.Join(names, ", "), symbols: symbols})...)
		}
	}
	return out
}

func runsAtStart(e ast.Expr) (found bool) {
	ast.Inspect(e, func(n ast.Node) bool {
		switch n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			found = true
		}
		return !found
	})
	return found
}

// usesIn passes over signatures, as naming a type there calls nothing.
func usesIn(n ast.Node, info *types.Info, in sighting) (out []sighting) {
	ast.Inspect(n, func(n ast.Node) bool {
		if _, signature := n.(*ast.FuncType); signature {
			return false
		}
		id, ok := n.(*ast.Ident)
		if !ok {
			return true
		}
		pkg, name, u := listed(info.Uses[id])
		if u == nil {
			return true
		}
		s := in
		s.use, s.where = u, fmt.Sprintf("%s: %s.%s", in.where, pkg.Name(), name)
		if !slices.ContainsFunc(out, func(have sighting) bool { return have.where == s.where }) {
			out = append(out, s)
		}
		return true
	})
	return out
}

// listed finds obj in uses. A type listed there stands for each of its methods.
func listed(obj types.Object) (pkg *types.Package, name string, u *use) {
	pkg, name = declaredName(obj)
	if pkg == nil {
		return nil, "", nil
	}
	if u = uses[pkg.Path()][name]; u == nil {
		name, _, _ = strings.Cut(name, ".")
		u = uses[pkg.Path()][name]
	}
	return pkg, name, u
}

// declaredName is obj's name as uses has it.
func declaredName(obj types.Object) (*types.Package, string) {
	if obj == nil || obj.Pkg() == nil {
		return nil, ""
	}
	if fn, ok := obj.(*types.Func); ok && fn.Signature().Recv() != nil {
		t := types.Unalias(fn.Signature().Recv().Type())
		if p, ok := t.(*types.Pointer); ok {
			t = types.Unalias(p.Elem())
		}
		if named, ok := t.(*types.Named); ok {
			return obj.Pkg(), named.Obj().Name() + "." + obj.Name()
		}
		return nil, ""
	}
	if obj.Parent() != obj.Pkg().Scope() {
		return nil, ""
	}
	return obj.Pkg(), obj.Name()
}

func functionName(fn *ast.FuncDecl) string {
	name := astbase.RecvBaseNameGeneric(fn)
	if name == "" {
		return fn.Name.Name
	}
	if _, pointer := fn.Recv.List[0].Type.(*ast.StarExpr); pointer {
		name = "(*" + name + ")"
	}
	return name + "." + fn.Name.Name
}

// symbolPrefix escapes the dots after the last slash, as the linker does.
func symbolPrefix(path string) string {
	slash := strings.LastIndex(path, "/")
	return path[:slash+1] + strings.ReplaceAll(path[slash+1:], ".", "%2e")
}

// reached drops the sightings the app cannot reach. The compiler may have copied
// a short function into its callers, so it links those again without that.
func (l *linker) reached(ctx context.Context, found map[string][]sighting) error {
	linked := maps.Clone(l.linked)
	var unsure []string
	for _, path := range slices.Sorted(maps.Keys(found)) {
		if slices.ContainsFunc(found[path], func(s sighting) bool { return s.inlined && !s.linked(linked) }) {
			unsure = append(unsure, "-gcflags="+path+"=-l")
		}
	}
	if len(unsure) > 0 {
		again, err := l.link(ctx, "check.wasm", unsure...)
		if err != nil {
			return errors.Join(errors.New("link the app again for its package check"), err)
		}
		maps.Copy(linked, again)
	}
	for path := range found {
		found[path] = slices.DeleteFunc(found[path], func(s sighting) bool { return !s.linked(linked) })
	}
	return nil
}

var (
	innerSymbol = regexp.MustCompile(`(\.(func|gowrap|deferwrap)?\d+(-range\d+)?|-fm|-range\d+|·f)+$`)
	initSymbol  = regexp.MustCompile(`\.init\.\d+$`)
)

// withoutTypeArguments turns (*T[go.shape.int]).Do into the source's (*T).Do.
func withoutTypeArguments(name string) string {
	depth := 0
	return strings.Map(func(r rune) rune {
		if r == '[' {
			depth++
		}
		inside := depth > 0
		if r == ']' {
			depth--
		}
		if inside {
			return -1
		}
		return r
	}, name)
}

// linkedSymbols reads -dumpdep. A closure counts as the function that holds it.
func linkedSymbols(output string) (linked map[string]bool, rest string) {
	linked = map[string]bool{}
	var other strings.Builder
	for line := range strings.Lines(output) {
		_, to, ok := strings.Cut(line, " -> ")
		if !ok {
			if !strings.HasPrefix(line, "# ") {
				other.WriteString(line)
			}
			continue
		}
		name := withoutTypeArguments(strings.TrimSpace(to))
		if i := strings.Index(name, " <"); i >= 0 {
			name = name[:i]
		}
		linked[name] = true
		linked[initSymbol.ReplaceAllString(name, ".init")] = true
		linked[innerSymbol.ReplaceAllString(name, "")] = true
	}
	return linked, other.String()
}
