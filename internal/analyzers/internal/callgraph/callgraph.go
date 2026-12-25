// Package callgraph builds package-local static call graphs and
// interface-implementation indexes for the repo analyzers.
package callgraph

import (
	"go/ast"
	"go/types"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
)

// Graph holds a package's top-level function declarations, static call
// adjacency lists, and deterministic declaration order.
type Graph struct {
	Decls   map[*types.Func]*ast.FuncDecl
	Callees map[*types.Func][]*types.Func
	Callers map[*types.Func][]*types.Func
	Order   []*types.Func
}

// Build constructs the static call graph for pass's production files.
func Build(pass *analysis.Pass) *Graph {
	return BuildFromFiles(pass, astx.ProdFiles(pass))
}

// BuildFromFiles constructs the static call graph for the given files.
func BuildFromFiles(pass *analysis.Pass, files []*ast.File) *Graph {
	g := &Graph{
		Decls:   map[*types.Func]*ast.FuncDecl{},
		Callees: map[*types.Func][]*types.Func{},
		Callers: map[*types.Func][]*types.Func{},
	}
	for _, f := range files {
		g.collectDecls(pass, f)
	}
	for _, fn := range g.Order {
		g.collectEdges(pass, fn, g.Decls[fn])
	}
	return g
}

func (g *Graph) collectDecls(pass *analysis.Pass, f *ast.File) {
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		fn, ok := pass.TypesInfo.Defs[fd.Name].(*types.Func)
		if !ok {
			continue
		}
		g.Decls[fn] = fd
		g.Order = append(g.Order, fn)
	}
}

func (g *Graph) collectEdges(pass *analysis.Pass, caller *types.Func, fd *ast.FuncDecl) {
	seen := map[*types.Func]bool{}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		callee := astx.Callee(pass, call.Fun)
		if callee == nil {
			return true
		}
		callee = callee.Origin()
		if g.Decls[callee] == nil || seen[callee] {
			return true
		}
		seen[callee] = true
		g.Callees[caller] = append(g.Callees[caller], callee)
		g.Callers[callee] = append(g.Callers[callee], caller)
		return true
	})
}

// Reachable returns all functions reachable from roots following Callees
// (including roots themselves).
func (g *Graph) Reachable(roots []*types.Func) map[*types.Func]bool {
	return bfs(roots, g.Callees)
}

// ReverseReachable returns all functions that can reach targets
// following Callers (including targets themselves).
func (g *Graph) ReverseReachable(targets []*types.Func) map[*types.Func]bool {
	return bfs(targets, g.Callers)
}

func bfs(seeds []*types.Func, adj map[*types.Func][]*types.Func) map[*types.Func]bool {
	seen := make(map[*types.Func]bool, len(seeds))
	queue := make([]*types.Func, 0, len(seeds))
	for _, fn := range seeds {
		if fn != nil && !seen[fn] {
			seen[fn] = true
			queue = append(queue, fn)
		}
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, next := range adj[cur] {
			if !seen[next] {
				seen[next] = true
				queue = append(queue, next)
			}
		}
	}
	return seen
}

// InterfaceImpls returns all package-defined named types in pass.Pkg
// whose value or pointer type implements iface, in sorted name order.
func InterfaceImpls(pass *analysis.Pass, iface *types.Interface) []*types.Named {
	if iface == nil || pass.Pkg == nil {
		return nil
	}
	scope := pass.Pkg.Scope()
	var out []*types.Named
	for _, name := range scope.Names() {
		tn, ok := scope.Lookup(name).(*types.TypeName)
		if !ok || tn.IsAlias() {
			continue
		}
		named, ok := tn.Type().(*types.Named)
		if !ok {
			continue
		}
		if _, isIface := named.Underlying().(*types.Interface); isIface {
			continue
		}
		if types.Implements(named, iface) || types.Implements(types.NewPointer(named), iface) {
			out = append(out, named)
		}
	}
	return out
}
