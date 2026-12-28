// Package discardeddecode reports a one-result parse (json, xml or yaml
// Unmarshal, a Decoder's Decode, ParseForm, the repo's strict decoders)
// whose error is blanked or dropped, so the zero value marches on as
// data, and a json Marshal or Encode whose error is dropped on a value
// that can fail to encode, so the reader gets an empty body. Check the
// error, refuse the input, and answer a failure.
package discardeddecode

import (
	"go/ast"
	"go/token"
	"go/types"
	"reflect"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

var Analyzer = &analysis.Analyzer{
	Name: "discardeddecode",
	Doc:  "forbids discarding the error from a request-shaped parse (json/xml/yaml Unmarshal, Decoder.Decode, ParseForm), or from a json encode of a value that can fail to encode; a malformed body must be refused, not acked with zero-value arguments, and an unencodable reply answered, not sent empty",
	Run:  run,
}

func run(pass *analysis.Pass) (any, error) {
	for _, f := range pass.Files {
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch st := n.(type) {
			case *ast.AssignStmt:
				if len(st.Rhs) == 1 && len(st.Lhs) == 2 {
					if id, ok := st.Lhs[1].(*ast.Ident); ok && id.Name == "_" {
						if call, ok := st.Rhs[0].(*ast.CallExpr); ok {
							if label, arg, ok := encodeCall(pass, call); ok && canFailExpr(pass, arg) {
								reportEncode(pass, call, label, pass.TypesInfo.TypeOf(arg))
							}
						}
					}
				}
				for i, rhs := range st.Rhs {
					if i >= len(st.Lhs) {
						break
					}
					id, ok := st.Lhs[i].(*ast.Ident)
					if !ok || id.Name != "_" {
						continue
					}
					call, ok := rhs.(*ast.CallExpr)
					if !ok {
						continue
					}
					if label, ok := familyCall(pass, call); ok {
						report(pass, call, label)
					}
					if label, arg, ok := encoderCall(pass, call); ok && canFailExpr(pass, arg) {
						reportEncode(pass, call, label, pass.TypesInfo.TypeOf(arg))
					}
				}

			case *ast.ExprStmt:
				call, ok := st.X.(*ast.CallExpr)
				if !ok {
					return true
				}
				if label, ok := familyCall(pass, call); ok {
					report(pass, call, label)
				}
				if label, arg, ok := encoderCall(pass, call); ok && canFailExpr(pass, arg) {
					reportEncode(pass, call, label, pass.TypesInfo.TypeOf(arg))
				}
			}
			return true
		})
	}
	return nil, nil
}

func report(pass *analysis.Pass, call *ast.CallExpr, label string) {
	pass.Reportf(call.Pos(),
		"%s error discarded: the parse failure marches on as zero-value data; check the error and refuse the input",
		label)
}

func familyCall(pass *analysis.Pass, call *ast.CallExpr) (string, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	if id := identOf(sel.X); id != nil {
		pkgName, _ := pass.TypesInfo.ObjectOf(id).(*types.PkgName)
		if pkgName != nil && sel.Sel.Name == "Unmarshal" && len(call.Args) > 0 {
			if _, isProbe := call.Args[0].(*ast.IndexExpr); isProbe {
				return "", false
			}
			switch path := pkgName.Imported().Path(); path {
			case "encoding/json":
				return "json.Unmarshal", true
			case "encoding/xml":
				return "xml.Unmarshal", true
			default:
				if isYAML(path) {
					return "yaml.Unmarshal", true
				}
			}
		}
		if pkgName != nil {
			switch pkgName.Imported().Path() + "." + sel.Sel.Name {
			case handlerPath + ".UnmarshalStrict", handlerPath + ".DecodeStrict",
				jsonexactPath + ".Unmarshal", jsonexactPath + ".Decode":
				if len(call.Args) > 0 {
					if _, isProbe := call.Args[0].(*ast.IndexExpr); isProbe {
						return "", false
					}
				}
				return pkgName.Name() + "." + sel.Sel.Name, true
			}
			return "", false
		}
	}
	recv := receiverType(pass, sel)
	switch {
	case recv == "encoding/json.Decoder" && sel.Sel.Name == "Decode":
		return "Decode", true
	case recv == "encoding/xml.Decoder" && sel.Sel.Name == "Decode":
		return "Decode", true
	case strings.HasSuffix(recv, ".Decoder") && isYAML(strings.TrimSuffix(recv, ".Decoder")) && sel.Sel.Name == "Decode":
		return "Decode", true
	case recv == "net/http.Request" && (sel.Sel.Name == "ParseForm" || sel.Sel.Name == "ParseMultipartForm"):
		return sel.Sel.Name, true
	}
	return "", false
}

func identOf(e ast.Expr) *ast.Ident {
	id, _ := e.(*ast.Ident)
	return id
}

func receiverType(pass *analysis.Pass, sel *ast.SelectorExpr) string {
	t := pass.TypesInfo.TypeOf(sel.X)
	if t == nil {
		if selection := pass.TypesInfo.Selections[sel]; selection != nil {
			t = selection.Recv()
		}
	}
	if t == nil {
		return ""
	}
	if ptr, ok := t.Underlying().(*types.Pointer); ok {
		t = ptr.Elem()
	}
	named, ok := t.(*types.Named)
	if !ok {
		return ""
	}
	if named.Obj().Pkg() == nil {
		return ""
	}
	return named.Obj().Pkg().Path() + "." + named.Obj().Name()
}

func encodableMapKey(t types.Type) bool {
	if types.Implements(t, textMarshaler) {
		return true
	}
	if b, ok := t.Underlying().(*types.Basic); ok {
		return b.Info()&(types.IsString|types.IsInteger) != 0
	}
	return false
}

var textMarshaler = types.NewInterfaceType([]*types.Func{
	types.NewFunc(token.NoPos, nil, "MarshalText", types.NewSignatureType(nil, nil, nil, nil,
		types.NewTuple(
			types.NewVar(token.NoPos, nil, "", types.NewSlice(types.Typ[types.Byte])),
			types.NewVar(token.NoPos, nil, "", types.Universe.Lookup("error").Type()),
		), false)),
}, nil).Complete()

const (
	handlerPath   = "github.com/DonaldMurillo/gofastr/core/handler"
	jsonexactPath = "github.com/DonaldMurillo/gofastr/internal/jsonexact"
)

func isYAML(path string) bool {
	return path == "gopkg.in/yaml.v2" || path == "gopkg.in/yaml.v3" || path == "sigs.k8s.io/yaml"
}

func reportEncode(pass *analysis.Pass, call *ast.CallExpr, label string, t types.Type) {
	pass.Reportf(call.Pos(),
		"%s error discarded on a %s, which can fail to encode (an interface, float, RawMessage, chan or func inside): the reader gets an empty body or no line at all; check the error and answer a failure",
		label, types.TypeString(t, types.RelativeTo(pass.Pkg)))
}

func encodeCall(pass *analysis.Pass, call *ast.CallExpr) (string, ast.Expr, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || len(call.Args) == 0 {
		return "", nil, false
	}
	id := identOf(sel.X)
	if id == nil {
		return "", nil, false
	}
	pkgName, _ := pass.TypesInfo.ObjectOf(id).(*types.PkgName)
	if pkgName == nil || pkgName.Imported().Path() != "encoding/json" {
		return "", nil, false
	}
	switch sel.Sel.Name {
	case "Marshal", "MarshalIndent":
		return "json." + sel.Sel.Name, call.Args[0], true
	}
	return "", nil, false
}

func encoderCall(pass *analysis.Pass, call *ast.CallExpr) (string, ast.Expr, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Encode" || len(call.Args) != 1 {
		return "", nil, false
	}
	if receiverType(pass, sel) != "encoding/json.Encoder" {
		return "", nil, false
	}
	return "Encode", call.Args[0], true
}

func canFailExpr(pass *analysis.Pass, e ast.Expr) bool {
	e = ast.Unparen(e)
	if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
		e = ast.Unparen(u.X)
	}
	lit, ok := e.(*ast.CompositeLit)
	if !ok {
		return canFailEncode(pass.TypesInfo.TypeOf(e))
	}
	t := pass.TypesInfo.TypeOf(lit)
	if t == nil {
		return false
	}
	if isRawMessage(t) || marshalsItself(t) {
		return canFailEncode(t)
	}
	switch u := t.Underlying().(type) {
	case *types.Map:
		for _, el := range lit.Elts {
			kv, ok := el.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			if kt := pass.TypesInfo.TypeOf(kv.Key); kt == nil || !encodableMapKey(kt) {
				return true
			}
		}
	case *types.Slice, *types.Array:
	case *types.Struct:
		for i, el := range lit.Elts {
			field := -1
			if kv, ok := el.(*ast.KeyValueExpr); ok {
				el = kv.Value
				if id, ok := kv.Key.(*ast.Ident); ok {
					for j := range u.NumFields() {
						if u.Field(j).Name() == id.Name {
							field = j
						}
					}
				}
			} else if i < u.NumFields() {
				field = i
			}
			if field >= 0 {
				f := u.Field(field)
				if jsonName(u.Tag(field)) == "-" || (!f.Exported() && !f.Embedded()) {
					continue
				}
			}
			if canFailExpr(pass, el) {
				return true
			}
		}
		return false
	default:
		return canFailEncode(t)
	}
	for _, el := range lit.Elts {
		if kv, ok := el.(*ast.KeyValueExpr); ok {
			el = kv.Value
		}
		if canFailExpr(pass, el) {
			return true
		}
	}
	return false
}

func canFailEncode(t types.Type) bool {
	return failWalk(t, map[types.Type]bool{})
}

func failWalk(t types.Type, seen map[types.Type]bool) bool {
	if t == nil || seen[t] {
		return false
	}
	seen[t] = true
	if isRawMessage(t) {
		return true
	}
	t = types.Unalias(t)
	if _, isIface := t.Underlying().(*types.Interface); !isIface && marshalsItself(t) {
		return false
	}
	switch u := t.Underlying().(type) {
	case *types.Interface:
		return true
	case *types.Basic:
		return u.Info()&(types.IsFloat|types.IsComplex) != 0 || u.Kind() == types.UnsafePointer
	case *types.Chan, *types.Signature:
		return true
	case *types.Pointer:
		return failWalk(u.Elem(), seen)
	case *types.Slice:
		if b, ok := u.Elem().Underlying().(*types.Basic); ok && b.Kind() == types.Byte {
			return false
		}
		return failWalk(u.Elem(), seen)
	case *types.Array:
		return failWalk(u.Elem(), seen)
	case *types.Map:
		if !encodableMapKey(u.Key()) {
			return true
		}
		return failWalk(u.Elem(), seen)
	case *types.Struct:
		for i := range u.NumFields() {
			f := u.Field(i)
			if jsonName(u.Tag(i)) == "-" || (!f.Exported() && !f.Embedded()) {
				continue
			}
			if failWalk(f.Type(), seen) {
				return true
			}
		}
	}
	return false
}

func isRawMessage(t types.Type) bool {
	if a, ok := t.(*types.Alias); ok && a.Obj().Pkg() != nil && a.Obj().Pkg().Path() == "encoding/json" && a.Obj().Name() == "RawMessage" {
		return true
	}
	n, ok := types.Unalias(t).(*types.Named)
	if !ok || n.Obj().Pkg() == nil {
		return false
	}
	p, name := n.Obj().Pkg().Path(), n.Obj().Name()
	return p == "encoding/json" && name == "RawMessage" || p == "encoding/json/jsontext" && name == "Value"
}

func marshalsItself(t types.Type) bool {
	for _, name := range []string{"MarshalJSON", "MarshalText"} {
		for _, tt := range []types.Type{t, types.NewPointer(t)} {
			if obj, _, _ := types.LookupFieldOrMethod(tt, true, nil, name); obj != nil {
				if _, ok := obj.(*types.Func); ok {
					return true
				}
			}
		}
	}
	return false
}

func jsonName(tag string) string {
	name, _, _ := strings.Cut(reflect.StructTag(tag).Get("json"), ",")
	return name
}
