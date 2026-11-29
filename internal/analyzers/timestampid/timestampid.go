// Package timestampid reports an id, token, session, credential key,
// nonce, secret or capability minted from wall-clock time: time.Now()
// rendered as text and bound to such a name. A wall-clock id has no
// unpredictable bits, so another client enumerates it. Mint it from
// crypto/rand, as the ids package does.
package timestampid

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/astx"
	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
	"golang.org/x/tools/go/analysis"
)

var Analyzer = &analysis.Analyzer{
	Name: "timestampid",
	Doc:  "forbids minting an id/token/session/key-named identifier from time.Now().Unix* (enumerable capability); mint from crypto/rand like the ids package",
	Run:  run,
}

const maxDepth = 4

func run(pass *analysis.Pass) (any, error) {
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			checkFunc(pass, fn)
		}
	}
	return nil, nil
}

func checkFunc(pass *analysis.Pass, fn *ast.FuncDecl) {
	bound := bindings(pass, fn.Body)
	bigRand := bigRandBuffers(pass, fn.Body, bound)
	reported := map[types.Object]bool{}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch st := n.(type) {
		case *ast.AssignStmt:
			if len(st.Lhs) != len(st.Rhs) {
				return true
			}
			for i, lhs := range st.Lhs {
				name, ok := bindingName(lhs)
				if !ok || !capabilityName(name) {
					continue
				}
				if minted(pass, st.Rhs[i], bound, bigRand, 0) {
					report(pass, st.Pos(), name)
					if id, ok := lhs.(*ast.Ident); ok {
						reported[pass.TypesInfo.ObjectOf(id)] = true
					}
				}
			}
		case *ast.ValueSpec:
			if len(st.Names) != len(st.Values) {
				return true
			}
			for i, id := range st.Names {
				if id.Name == "_" || !capabilityName(id.Name) {
					continue
				}
				if minted(pass, st.Values[i], bound, bigRand, 0) {
					report(pass, st.Pos(), id.Name)
					reported[pass.TypesInfo.ObjectOf(id)] = true
				}
			}
		case *ast.KeyValueExpr:
			key, ok := st.Key.(*ast.Ident)
			if !ok || !capabilityName(key.Name) {
				return true
			}
			if v, ok := pass.TypesInfo.ObjectOf(key).(*types.Var); !ok || !v.IsField() {
				return true
			}
			if minted(pass, st.Value, bound, bigRand, 0) {
				report(pass, st.Pos(), key.Name)
			}
		case *ast.ReturnStmt:
			if !capabilityName(fn.Name.Name) {
				return true
			}
			for _, r := range st.Results {
				if id, ok := r.(*ast.Ident); ok && reported[pass.TypesInfo.ObjectOf(id)] {
					continue
				}
				if minted(pass, r, bound, bigRand, 0) {
					report(pass, st.Pos(), fn.Name.Name)
				}
			}
		}
		return true
	})
}

func report(pass *analysis.Pass, pos token.Pos, name string) {
	pass.Reportf(pos, "%s minted from wall-clock time is enumerable; mint from crypto/rand (ids package)", name)
}

func bindingName(e ast.Expr) (string, bool) {
	switch v := e.(type) {
	case *ast.Ident:
		return v.Name, v.Name != "_"
	case *ast.SelectorExpr:
		return v.Sel.Name, true
	}
	return "", false
}

var capabilitySuffixes = map[string]bool{
	"id": true, "token": true, "session": true, "key": true,
	"nonce": true, "secret": true, "capability": true,
}

var observabilityWords = map[string]bool{
	"build": true, "log": true, "trace": true, "span": true,
	"request": true, "req": true, "run": true, "batch": true,
	"debug": true, "dev": true,
}

func capabilityName(name string) bool {
	words := astx.SplitWords(name)
	if len(words) == 0 {
		return false
	}
	last := strings.ToLower(words[len(words)-1])
	if !capabilitySuffixes[last] {
		return false
	}
	if last == "id" && len(words) >= 2 && observabilityWords[strings.ToLower(words[len(words)-2])] {
		return false
	}
	if last == "key" {
		return len(words) >= 2 && credentialKeyWords[strings.ToLower(words[len(words)-2])]
	}
	return true
}

var credentialKeyWords = map[string]bool{
	"api": true, "access": true, "secret": true, "private": true,
	"signing": true, "session": true, "auth": true, "encryption": true,
	"hmac": true, "master": true, "license": true, "invite": true,
	"share": true, "capability": true,
}

func minted(pass *analysis.Pass, e ast.Expr, bound map[types.Object]ast.Expr, bigRand map[types.Object]int, depth int) bool {
	if depth > maxDepth {
		return false
	}
	if mentionsBigRand(pass, e, bigRand, depth) {
		return false
	}
	switch v := e.(type) {
	case *ast.CallExpr:
		q := pathflow.QualifiedFunc(pass, v.Fun)
		switch q {
		case "fmt.Sprintf", "fmt.Sprint", "fmt.Sprintln", "strconv.FormatInt", "strconv.FormatUint", "strconv.Itoa":
			for _, a := range v.Args {
				if mentionsWallClock(pass, a, bound, depth) {
					return true
				}
			}
		}
		if sel, ok := v.Fun.(*ast.SelectorExpr); ok && clockText[sel.Sel.Name] && isNow(pass, sel.X, bound, depth) {
			return true
		}
		return false
	case *ast.BinaryExpr:
		if v.Op != token.ADD {
			return false
		}
		return mentionsWallClock(pass, v.X, bound, depth) || minted(pass, v.Y, bound, bigRand, depth+1)
	case *ast.Ident:
		if b, ok := bound[pass.TypesInfo.ObjectOf(v)]; ok && b != nil {
			return minted(pass, b, bound, bigRand, depth+1)
		}
	}
	return false
}

func mentionsWallClock(pass *analysis.Pass, e ast.Expr, bound map[types.Object]ast.Expr, depth int) bool {
	if depth > maxDepth {
		return false
	}
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if found {
			return false
		}
		if id, ok := n.(*ast.Ident); ok && depth < maxDepth {
			if b, ok := bound[pass.TypesInfo.ObjectOf(id)]; ok && b != nil {
				if mentionsWallClock(pass, b, bound, depth+1) {
					found = true
					return false
				}
			}
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		switch {
		case sel.Sel.Name == "Unix", sel.Sel.Name == "UnixMilli", sel.Sel.Name == "UnixMicro", sel.Sel.Name == "UnixNano":
		case clockText[sel.Sel.Name]:
		default:
			return true
		}
		if isNow(pass, sel.X, bound, depth) {
			found = true
		}
		return !found
	})
	return found
}

func isBuiltin(pass *analysis.Pass, fun ast.Expr, name string) bool {
	id, ok := fun.(*ast.Ident)
	if !ok || id.Name != name {
		return false
	}
	_, ok = pass.TypesInfo.ObjectOf(id).(*types.Builtin)
	return ok
}

var clockText = map[string]bool{"Format": true, "String": true, "AppendFormat": true}

func isNow(pass *analysis.Pass, e ast.Expr, bound map[types.Object]ast.Expr, depth int) bool {
	if call, ok := e.(*ast.CallExpr); ok {
		if pathflow.QualifiedFunc(pass, call.Fun) == "time.Now" {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && clockPreserving[sel.Sel.Name] {
			return isNow(pass, sel.X, bound, depth+1)
		}
		return false
	}
	if id, ok := e.(*ast.Ident); ok && depth < maxDepth {
		if b, ok := bound[pass.TypesInfo.ObjectOf(id)]; ok && b != nil {
			return isNow(pass, b, bound, depth+1)
		}
	}
	return false
}

var clockPreserving = map[string]bool{
	"Add": true, "AddDate": true, "UTC": true, "Local": true,
	"In": true, "Truncate": true, "Round": true,
}

func mentionsBigRand(pass *analysis.Pass, e ast.Expr, bigRand map[types.Object]int, depth int) bool {
	if len(bigRand) == 0 || depth > maxDepth {
		return false
	}
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if found {
			return false
		}
		switch v := n.(type) {
		case *ast.Ident:
			if bigRand[pass.TypesInfo.ObjectOf(v)] >= 16 {
				found = true
			}
		case *ast.SliceExpr:
			if id, ok := v.X.(*ast.Ident); ok {
				size := bigRand[pass.TypesInfo.ObjectOf(id)]
				if size != 0 {
					if sliceSpan(pass, v, size) >= 16 {
						found = true
					}
					return false
				}
				return true
			}
			if span, ok := constSliceSpan(pass, v); ok && encodedRandomBytes(pass, v.X, span) >= 16 && mentionsBigRand(pass, v.X, bigRand, depth+1) {
				found = true
			}
			return false
		case *ast.IndexExpr:
			return true
		}
		return !found
	})
	return found
}

func encodedRandomBytes(pass *analysis.Pass, expression ast.Expr, span int) int {
	call, ok := ast.Unparen(expression).(*ast.CallExpr)
	if !ok || span <= 0 {
		return 0
	}
	switch pathflow.QualifiedFunc(pass, call.Fun) {
	case "encoding/hex.EncodeToString":
		if len(call.Args) == 1 {
			return span / 2
		}
	case "fmt.Sprintf":
		if len(call.Args) == 2 {
			if format, ok := astx.StringConstant(pass, call.Args[0]); ok && (format == "%x" || format == "%X") {
				return span / 2
			}
		}
	}
	selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "EncodeToString" || len(call.Args) != 1 {
		return 0
	}
	selection := pass.TypesInfo.Selections[selector]
	if selection != nil && selection.Obj().Pkg() != nil && selection.Obj().Pkg().Path() == "encoding/base64" {
		return span/4*3 + span%4*3/4
	}
	return 0
}

func sliceSpan(pass *analysis.Pass, se *ast.SliceExpr, size int) int {
	low := int64(0)
	if se.Low != nil {
		tv, ok := pass.TypesInfo.Types[se.Low]
		if !ok || tv.Value == nil {
			return 0
		}
		l, ok := constant.Int64Val(tv.Value)
		if !ok {
			return 0
		}
		low = l
	}
	if se.High == nil {
		return size - int(low)
	}
	tv, ok := pass.TypesInfo.Types[se.High]
	if !ok || tv.Value == nil {
		return 0
	}
	h, ok := constant.Int64Val(tv.Value)
	if !ok {
		return 0
	}
	return int(h - low)
}

func constSliceSpan(pass *analysis.Pass, se *ast.SliceExpr) (int, bool) {
	var low int64
	if se.Low != nil {
		tv, ok := pass.TypesInfo.Types[se.Low]
		if !ok || tv.Value == nil {
			return 0, false
		}
		l, ok := constant.Int64Val(tv.Value)
		if !ok {
			return 0, false
		}
		low = l
	}
	if se.High == nil {
		return 0, false
	}
	tv, ok := pass.TypesInfo.Types[se.High]
	if !ok || tv.Value == nil {
		return 0, false
	}
	h, ok := constant.Int64Val(tv.Value)
	if !ok {
		return 0, false
	}
	return int(h - low), true
}

func bigRandBuffers(pass *analysis.Pass, body *ast.BlockStmt, bound map[types.Object]ast.Expr) map[types.Object]int {
	var big map[types.Object]int
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if pathflow.QualifiedFunc(pass, call.Fun) != "crypto/rand.Read" {
			return true
		}
		if len(call.Args) == 0 {
			return true
		}
		arg := call.Args[0]
		if se, ok := arg.(*ast.SliceExpr); ok {
			arg = se.X
		}
		id, ok := arg.(*ast.Ident)
		if !ok {
			return true
		}
		obj := pass.TypesInfo.ObjectOf(id)
		if obj == nil {
			return true
		}
		if n := bufSize(pass, obj, bound); n >= 16 {
			if big == nil {
				big = map[types.Object]int{}
			}
			big[obj] = n
		}
		return true
	})
	return big
}

func bufSize(pass *analysis.Pass, obj types.Object, bound map[types.Object]ast.Expr) int {
	if b, ok := bound[obj]; ok && b != nil {
		if call, ok := b.(*ast.CallExpr); ok && isBuiltin(pass, call.Fun, "make") {
			if len(call.Args) == 2 || len(call.Args) == 3 {
				if tv, ok := pass.TypesInfo.Types[call.Args[1]]; ok && tv.Value != nil {
					if n, ok := constant.Int64Val(tv.Value); ok {
						return int(n)
					}
				}
			}
		}
	}
	if v, ok := obj.(*types.Var); ok && v.Type() != nil {
		if arr, ok := v.Type().Underlying().(*types.Array); ok {
			return int(arr.Len())
		}
	}
	return -1
}

func bindings(pass *analysis.Pass, body *ast.BlockStmt) map[types.Object]ast.Expr {
	m := map[types.Object]ast.Expr{}
	ast.Inspect(body, func(n ast.Node) bool {
		switch st := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range st.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" && i < len(st.Rhs) {
					if obj := pass.TypesInfo.ObjectOf(id); obj != nil {
						m[obj] = st.Rhs[i]
					}
				}
			}
		case *ast.GenDecl:
			if st.Tok != token.VAR {
				return true
			}
			for _, spec := range st.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range vs.Names {
					if name.Name == "_" || i >= len(vs.Values) {
						continue
					}
					if obj := pass.TypesInfo.ObjectOf(name); obj != nil {
						m[obj] = vs.Values[i]
					}
				}
			}
		}
		return true
	})
	return m
}
