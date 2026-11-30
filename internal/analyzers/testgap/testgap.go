// Package testgap reports a validator (an allow or deny function, a
// string switch returning bools, an allow-list slice) whose enumerated
// values never appear in a string literal of the package's tests: the arm
// no test pins is where a bypass lives. Add a test case for each value it
// lists.
package testgap

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/internal/pathflow"
)

const Doc = "report validator enumeration arms that never appear in the package's test literals"

var Analyzer = &analysis.Analyzer{
	Name: "testgap",
	Doc:  Doc,
	Run:  run,
}

var (
	validatorName = regexp.MustCompile(`(?i)(valid|allow|deny|scriptab|forbid|accept|reject)`)
	sliceName     = regexp.MustCompile(`(?i)(allow|deny|exts?|heads?|prefix|scheme|types?)`)
)

const maxShown = 6

func run(pass *analysis.Pass) (any, error) {
	var prod []*ast.File
	dirs := map[string]bool{}
	for _, f := range pass.Files {
		filename := pass.Fset.Position(f.Pos()).Filename
		if pathflow.IsTestFile(pass, f) {
			continue
		}
		prod = append(prod, f)
		dirs[filepath.Dir(filename)] = true
	}
	if len(prod) == 0 {
		return nil, nil
	}
	corpus := corpusForDirs(dirs)
	for _, f := range prod {
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if vals, ok := validatorFunc(pass, d); ok {
					report(pass, d.Pos(), d.Name.Name, vals, corpus)
				}
			case *ast.GenDecl:
				for _, v := range varValidators(pass, d) {
					report(pass, v.spec.Pos(), v.name, v.vals, corpus)
				}
			}
		}
	}
	return nil, nil
}

func corpusForDirs(dirs map[string]bool) string {
	var sb strings.Builder
	for _, dir := range slices.Sorted(maps.Keys(dirs)) {
		testFiles, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
		if err != nil {
			continue
		}
		fset := token.NewFileSet()
		for _, path := range testFiles {
			f, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				continue
			}
			ast.Inspect(f, func(n ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				if s, err := strconv.Unquote(lit.Value); err == nil {
					sb.WriteString(strings.ToLower(s))
				} else {
					sb.WriteString(strings.ToLower(lit.Value))
				}
				sb.WriteByte('\n')
				return true
			})
		}
	}
	return sb.String()
}

func validatorFunc(pass *analysis.Pass, fd *ast.FuncDecl) ([]string, bool) {
	if fd.Body == nil {
		return nil, false
	}
	var (
		vals    []string
		seen    = map[string]bool{}
		boolRet bool
	)
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		sw, ok := n.(*ast.SwitchStmt)
		if !ok {
			return true
		}
		if sw.Tag == nil || !isStringType(pass.TypesInfo.TypeOf(sw.Tag)) {
			return true
		}
		for _, stmt := range sw.Body.List {
			cc, ok := stmt.(*ast.CaseClause)
			if !ok {
				continue
			}
			for _, e := range cc.List {
				if lit, ok := e.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					if s, err := strconv.Unquote(lit.Value); err == nil && s != "" && !seen[s] {
						seen[s] = true
						vals = append(vals, s)
					}
				}
			}
			ast.Inspect(cc, func(n ast.Node) bool {
				if r, ok := n.(*ast.ReturnStmt); ok && len(r.Results) == 1 {
					if id, ok := r.Results[0].(*ast.Ident); ok && (id.Name == "true" || id.Name == "false") {
						boolRet = true
					}
				}
				return true
			})
		}
		return true
	})
	if !validatorName.MatchString(fd.Name.Name) && !boolRet {
		return nil, false
	}
	return vals, true
}

type varValidator struct {
	spec *ast.ValueSpec
	name string
	vals []string
}

func varValidators(pass *analysis.Pass, gd *ast.GenDecl) []varValidator {
	if gd.Tok != token.VAR {
		return nil
	}
	var out []varValidator
	for _, spec := range gd.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok || len(vs.Names) != 1 || len(vs.Values) != 1 {
			continue
		}
		name := vs.Names[0].Name
		if !sliceName.MatchString(name) {
			continue
		}
		cl, ok := vs.Values[0].(*ast.CompositeLit)
		if !ok || len(cl.Elts) == 0 {
			continue
		}
		slice, ok := pass.TypesInfo.TypeOf(cl).(*types.Slice)
		if !ok || !isStringType(slice.Elem()) {
			continue
		}
		vals := make([]string, 0, len(cl.Elts))
		for _, e := range cl.Elts {
			lit, ok := e.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				vals = nil
				break
			}
			s, err := strconv.Unquote(lit.Value)
			if err != nil || s == "" {
				vals = nil
				break
			}
			vals = append(vals, s)
		}
		if vals == nil {
			continue
		}
		out = append(out, varValidator{spec: vs, name: name, vals: vals})
	}
	return out
}

func report(pass *analysis.Pass, pos token.Pos, name string, vals []string, corpus string) {
	if len(vals) == 0 {
		return
	}
	var missing []string
	for _, v := range vals {
		if !strings.Contains(corpus, strings.ToLower(v)) {
			missing = append(missing, v)
		}
	}
	if len(missing) == 0 {
		return
	}
	shown, extra := missing, 0
	if len(shown) > maxShown {
		shown, extra = shown[:maxShown], len(shown)-maxShown
	}
	msg := fmt.Sprintf("testgap: %s: %d of %d enumerated values never appear in this package's tests: %s",
		name, len(missing), len(vals), strings.Join(shown, ", "))
	if extra > 0 {
		msg += fmt.Sprintf(" (+%d more)", extra)
	}
	pass.Report(analysis.Diagnostic{Pos: pos, Message: msg})
}

func isStringType(t types.Type) bool {
	if t == nil {
		return false
	}
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Info()&types.IsString != 0
}
