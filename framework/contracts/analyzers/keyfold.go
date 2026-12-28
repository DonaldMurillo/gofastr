package analyzers

import (
	"go/ast"
	"go/token"
	"path"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/internal/astbase"
)

// GOFASTR1410: local-filesystem Save with no folded-key refusal.

func ruleFoldedKey(p *contracts.Pass, rel string, file *ast.File) []contracts.Diagnostic {
	dir := path.Dir(rel)
	pkg := memoVal(p, "keyfold.package:"+dir, func() *keyFoldPkg { return keyFoldPackage(p, dir) })
	if pkg == nil || len(pkg.rootTypes) == 0 {
		return nil
	}
	aliases := importAliases(file)
	var out []contracts.Diagnostic
	for _, d := range file.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || !isLocalSaveMethod(fn, pkg.rootTypes) {
			continue
		}
		if sink := firstDiskWrite(fn.Body, aliases); sink != nil && !pkg.reachesFold(fn.Body, map[*ast.FuncDecl]bool{fn: true}) {
			out = append(out, diag(p, contracts.RuleFoldedKey, rel, sink.Pos(),
				"Save on a local-filesystem backend with no folded-key refusal: on a case- or normalization-insensitive filesystem (macOS APFS, CIFS) two keys differing only by case or Unicode normalization are one file, so this save silently overwrites the other key's object; refuse the fold before creating anything (battery/storage refuseFoldedKey is the model)"))
		}
	}
	return out
}

func isLocalSaveMethod(fn *ast.FuncDecl, rootTypes map[string]bool) bool {
	if fn.Recv == nil || fn.Body == nil {
		return false
	}
	switch fn.Name.Name {
	case "Save", "Put", "Write":
		return rootTypes[recvBaseName(fn)] && namesStoredObject(fn)
	}
	return false
}

type keyFoldPkg struct {
	rootTypes map[string]bool
	funcs     map[string][]*ast.FuncDecl
}

func keyFoldPackage(p *contracts.Pass, dir string) *keyFoldPkg {
	pkg := &keyFoldPkg{rootTypes: map[string]bool{}, funcs: map[string][]*ast.FuncDecl{}}
	for _, pf := range pkgAppFiles(p, dir) {
		for name := range localStorageTypes(pf.file) {
			pkg.rootTypes[name] = true
		}
		for _, d := range pf.file.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil && fn.Name != nil {
				pkg.funcs[fn.Name.Name] = append(pkg.funcs[fn.Name.Name], fn)
			}
		}
	}
	return pkg
}

// reachesFold reports whether body calls a fold-named refusal, directly or through package-local functions.
func (pkg *keyFoldPkg) reachesFold(body ast.Node, seen map[*ast.FuncDecl]bool) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		name := foldCalleeName(call)
		if name == "" {
			return true
		}
		if strings.Contains(strings.ToLower(name), "fold") || pkg.calleesReachFold(name, seen) {
			found = true
			return false
		}
		return true
	})
	return found
}

func foldCalleeName(call *ast.CallExpr) string {
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		return fn.Name
	case *ast.SelectorExpr:
		if q, ok := fn.X.(*ast.Ident); ok && foldComparePkgs[q.Name] {
			return "" // strings.EqualFold compares, it refuses nothing
		}
		return fn.Sel.Name
	}
	return ""
}

func (pkg *keyFoldPkg) calleesReachFold(name string, seen map[*ast.FuncDecl]bool) bool {
	for _, decl := range pkg.funcs[name] {
		if !seen[decl] {
			seen[decl] = true
			if pkg.reachesFold(decl.Body, seen) {
				return true
			}
		}
	}
	return false
}

var foldComparePkgs = map[string]bool{"strings": true, "bytes": true, "unicode": true}

// namesStoredObject reports whether a parameter names the stored object (a key, name or filename).
func namesStoredObject(fn *ast.FuncDecl) bool {
	found := false
	eachParam(fn.Type.Params, func(_ int, name string, _ ast.Expr) {
		n := strings.ToLower(name)
		if strings.Contains(n, "key") || n == "name" || n == "filename" {
			found = true
		}
	})
	return found
}

// localStorageTypes returns the struct types with a BaseDir/Root/Dir field typed string or *os.Root.
func localStorageTypes(file *ast.File) map[string]bool {
	out := map[string]bool{}
	for _, d := range file.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.TYPE {
			continue
		}
		for _, spec := range gd.Specs {
			if ts, ok := spec.(*ast.TypeSpec); ok && isLocalStorageStruct(ts.Type) {
				out[ts.Name.Name] = true
			}
		}
	}
	return out
}

func isLocalStorageStruct(typ ast.Expr) bool {
	st, ok := typ.(*ast.StructType)
	if !ok || st.Fields == nil {
		return false
	}
	for _, f := range st.Fields.List {
		if len(f.Names) == 0 {
			continue
		}
		n := strings.ToLower(f.Names[0].Name)
		if (n == "basedir" || n == "root" || n == "dir") && (exprText(f.Type) == "string" || exprText(f.Type) == "*os.Root") {
			return true
		}
	}
	return false
}

// diskWriteSinks are the creates, writes and renames a fold refusal must precede; os.CreateTemp mints its own name.
var (
	diskWriteSinks = map[string]map[string]bool{
		"os":                  {"OpenFile": true, "Create": true, "Rename": true, "WriteFile": true},
		"internal/atomicfile": {"WriteFile": true, "Rewrite": true, "Replace": true},
		"internal/fileperm":   {"WriteOwnerOnly": true, "ReplaceOwnerOnly": true, "CreateOwnerOnly": true},
	}
	rootWriteMethods = map[string]bool{"OpenFile": true, "Create": true, "Rename": true, "WriteFile": true}
)

func firstDiskWrite(body *ast.BlockStmt, aliases map[string]string) *ast.CallExpr {
	var hit *ast.CallExpr
	ast.Inspect(body, func(n ast.Node) bool {
		if hit != nil {
			return false
		}
		if call, ok := isDiskWriteCall(n, aliases); ok {
			hit = call
			return false
		}
		return true
	})
	return hit
}

func isDiskWriteCall(n ast.Node, aliases map[string]string) (*ast.CallExpr, bool) {
	recv, method, call, ok := selectorCall(n)
	if !ok {
		return nil, false
	}
	if xid, ok := recv.(*ast.Ident); ok {
		if imp, isPkg := aliases[xid.Name]; isPkg {
			for suffix, names := range diskWriteSinks {
				if (imp == suffix || strings.HasSuffix(imp, "/"+suffix)) && names[method] {
					return call, true
				}
			}
			return nil, false
		}
	}
	return call, rootWriteMethods[method]
}

func recvBaseName(fn *ast.FuncDecl) string { return astbase.RecvBaseName(fn) }
