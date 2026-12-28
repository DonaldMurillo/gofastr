package analyzers

import (
	"fmt"
	"go/ast"
	"go/token"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

// GOFASTR1416: an inline constraint that never runs, or runs twice.

func ruleDDLConstraint(p *contracts.Pass, rel string, _ *ast.File) []contracts.Diagnostic {
	dir := path.Dir(rel)
	pkg := memoVal(p, "ddlconstraint.package:"+dir, func() *dcPkg { return ddlConstraintPackage(p, dir) })
	if pkg == nil {
		return nil
	}
	out := pkg.tableDiags(p, rel)
	return append(out, pkg.fieldDiags(p, rel)...)
}

func (pkg *dcPkg) tableDiags(p *contracts.Pass, rel string) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, t := range pkg.tables {
		if t.rel != rel {
			continue
		}
		if t.ifNotExists && len(t.constrained) > 0 {
			if fl := pkg.matchingFields(t); fl != nil {
				out = append(out, diag(p, contracts.RuleDDLConstraint, rel, t.pos, fmt.Sprintf(
					"%s declares %s inside CREATE TABLE IF NOT EXISTS, and this package also declares the table as an entity (the field list at %s): when AutoMigrate creates the table first this statement is a no-op and the constraint never exists — declare it where it runs whoever made the table (a standalone CREATE [UNIQUE] INDEX IF NOT EXISTS after the CREATE TABLE), or annotate //gofastr:allow(GOFASTR1416) <why>",
					t.display, dcConstrainedList(t.constrained), dcAt(p, fl.pos))))
			}
		}
		for _, c := range sortedKeys(t.unique) {
			if ix := pkg.uniqueIndexOn(t.refs, c); ix != nil {
				out = append(out, diag(p, contracts.RuleDDLConstraint, rel, t.pos, fmt.Sprintf(
					"%s declares %s UNIQUE inside its CREATE TABLE and %s creates a unique index on the same column: a table this statement creates carries two unique indexes on %s, both maintained on every insert — keep the standalone index and drop the inline UNIQUE, or annotate //gofastr:allow(GOFASTR1416) <why>",
					t.display, c, ix.where(p), c)))
			}
		}
	}
	return out
}

func dcConstrainedList(constrained map[string]string) string {
	cols := make([]string, 0, len(constrained))
	for c, kind := range constrained {
		cols = append(cols, c+" "+kind)
	}
	sort.Strings(cols)
	return strings.Join(cols, ", ")
}

func (pkg *dcPkg) fieldDiags(p *contracts.Pass, rel string) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, fl := range pkg.fields {
		if fl.rel != rel {
			continue
		}
		for _, c := range sortedKeys(fl.unique) {
			if t, ix := pkg.matchingTableIndex(fl, c); ix != nil {
				out = append(out, diag(p, contracts.RuleDDLConstraint, rel, fl.unique[c], fmt.Sprintf(
					"field %s is marked Unique in an entity field list for %s, and %s creates a unique index on the same column: an AutoMigrate-created table carries the entity's unique index and the standalone one, both maintained on every insert — keep the standalone index and drop Unique from the field, or annotate //gofastr:allow(GOFASTR1416) <why>",
					c, t.display, ix.where(p))))
			}
		}
	}
	return out
}

func (pkg *dcPkg) matchingTableIndex(fl *dcFields, col string) (*dcTable, *dcIndex) {
	for _, t := range pkg.tables {
		if fl.matches(t) {
			if ix := pkg.uniqueIndexOn(t.refs, col); ix != nil {
				return t, ix
			}
		}
	}
	return nil, nil
}

type dcTable struct {
	rel         string
	pos         token.Pos
	display     string
	refs        []ecRef
	ifNotExists bool
	columns     map[string]bool
	unique      map[string]bool   // column → declared UNIQUE in the statement
	constrained map[string]string // column → "UNIQUE" / "REFERENCES"
}

type dcIndex struct {
	rel  string
	pos  token.Pos
	refs []ecRef
	col  string
}

func (ix *dcIndex) where(p *contracts.Pass) string {
	return "the CREATE UNIQUE INDEX at " + dcAt(p, ix.pos)
}

type dcFields struct {
	rel    string
	pos    token.Pos
	names  map[string]bool
	unique map[string]token.Pos
}

// matches: every one of the list's two or more field names is a column of the table.
func (fl *dcFields) matches(t *dcTable) bool {
	if len(fl.names) < 2 {
		return false
	}
	for n := range fl.names {
		if !t.columns[n] {
			return false
		}
	}
	return true
}

type dcPkg struct {
	tables  []*dcTable
	indexes []*dcIndex
	fields  []*dcFields
}

func (pkg *dcPkg) matchingFields(t *dcTable) *dcFields {
	for _, fl := range pkg.fields {
		if fl.matches(t) {
			return fl
		}
	}
	return nil
}

func (pkg *dcPkg) uniqueIndexOn(refs []ecRef, col string) *dcIndex {
	for _, ix := range pkg.indexes {
		if ix.col == col && ecCovered(refs, [][]ecRef{ix.refs}) {
			return ix
		}
	}
	return nil
}

var (
	reCreateTableINE  = regexp.MustCompile(`(?is)\bCREATE\s+TABLE\s+(IF\s+NOT\s+EXISTS\s+)?`)
	reCreateUniqueIdx = regexp.MustCompile(`(?is)\bCREATE\s+UNIQUE\s+INDEX\s+(?:CONCURRENTLY\s+)?(?:IF\s+NOT\s+EXISTS\s+)?`)
	reIndexOn         = regexp.MustCompile(`(?is)\bON\s+(?:ONLY\s+)?`)
	reWordUnique      = regexp.MustCompile(`(?i)\bUNIQUE\b`)
	reWordReferences  = regexp.MustCompile(`(?i)\bREFERENCES\b`)
	reTableUnique     = regexp.MustCompile(`(?is)^(?:CONSTRAINT\s+\S+\s+)?UNIQUE\s*\(([^)]*)\)`)
	reTableForeign    = regexp.MustCompile(`(?is)^(?:CONSTRAINT\s+\S+\s+)?FOREIGN\s+KEY\s*\(([^)]*)\)`)
)

func ddlConstraintPackage(p *contracts.Pass, dir string) *dcPkg {
	pk := memoVal(p, "erasecover.package:"+dir, func() *ecPkg { return eraseCoverPackage(p, dir) })
	if pk == nil {
		return nil
	}
	pkg := &dcPkg{}
	for _, pf := range pkgAppFiles(p, dir) {
		schemaAlias := importAliasFor(pf.file, "core/schema")
		for _, d := range pf.file.Decls {
			fn, _ := d.(*ast.FuncDecl)
			ecEachSQLString(d, func(root ast.Expr, text string, holes, args []ast.Expr) {
				pkg.parseTables(pk, pf.rel, root, text, holes, args, fn)
				pkg.parseIndexes(pk, pf.rel, root, text, holes, args, fn)
			})
			if schemaAlias != "" {
				pkg.collectFields(pf.rel, d, schemaAlias)
			}
		}
	}
	return pkg
}

func (pkg *dcPkg) parseTables(pk *ecPkg, rel string, root ast.Expr, text string, holes, args []ast.Expr, fn *ast.FuncDecl) {
	for _, m := range reCreateTableINE.FindAllStringSubmatchIndex(text, -1) {
		display, refs, at, ok := pk.tableNameAt(text, m[1], holes, args, fn)
		if !ok || len(refs) == 0 {
			continue
		}
		body, ok := ecColumnList(text, at)
		if !ok {
			continue
		}
		t := &dcTable{
			rel: rel, pos: ecPosIn(root, m[0]), display: display, refs: refs,
			ifNotExists: m[2] >= 0,
			columns:     map[string]bool{}, unique: map[string]bool{}, constrained: map[string]string{},
		}
		for _, item := range sqlSplitTop(body) {
			dcParseTableItem(t, strings.TrimSpace(item))
		}
		pkg.tables = append(pkg.tables, t)
	}
}

func dcParseTableItem(t *dcTable, item string) {
	if sm := reTableUnique.FindStringSubmatch(item); sm != nil {
		if cols := dcColumns(sm[1]); len(cols) == 1 {
			t.unique[cols[0]], t.constrained[cols[0]] = true, "UNIQUE"
		}
		return
	}
	if sm := reTableForeign.FindStringSubmatch(item); sm != nil {
		for _, c := range dcColumns(sm[1]) {
			t.constrained[c] = "REFERENCES"
		}
		return
	}
	fs := strings.Fields(item)
	if len(fs) == 0 || strings.ContainsAny(fs[0], "%"+ecHole) {
		return
	}
	col := strings.ToLower(strings.Trim(fs[0], "\"`"))
	if isSQLTableConstraint(col) {
		return
	}
	t.columns[col] = true
	def := item[len(fs[0]):]
	if reWordUnique.MatchString(def) {
		t.unique[col], t.constrained[col] = true, "UNIQUE"
	} else if reWordReferences.MatchString(def) {
		t.constrained[col] = "REFERENCES"
	}
}

func (pkg *dcPkg) parseIndexes(pk *ecPkg, rel string, root ast.Expr, text string, holes, args []ast.Expr, fn *ast.FuncDecl) {
	for _, m := range reCreateUniqueIdx.FindAllStringIndex(text, -1) {
		open := strings.IndexByte(text[m[1]:], '(')
		if open < 0 {
			continue
		}
		open += m[1]
		closeAt := strings.IndexByte(text[open:], ')')
		if closeAt < 0 {
			continue
		}
		closeAt += open
		cols := dcColumns(text[open+1 : closeAt])
		if len(cols) != 1 || reWhereWord.MatchString(cutSemicolon(text[closeAt+1:])) {
			continue
		}
		if refs := dcIndexRefs(pk, text, m[1], open, holes, args, fn); len(refs) > 0 {
			pkg.indexes = append(pkg.indexes, &dcIndex{rel: rel, pos: ecPosIn(root, m[0]), refs: refs, col: cols[0]})
		}
	}
}

func dcIndexRefs(pk *ecPkg, text string, from, open int, holes, args []ast.Expr, fn *ast.FuncDecl) []ecRef {
	if on := reIndexOn.FindStringIndex(text[from:open]); on != nil {
		if _, r, _, ok := pk.tableNameAt(text, from+on[1], holes, args, fn); ok {
			return r
		}
		return nil
	}
	var refs []ecRef
	for _, e := range dcSlots(text, from, open, holes, args) {
		refs = append(refs, pk.deepRefs(e, fn, 0)...)
	}
	return refs
}

func dcSlots(text string, from, to int, holes, args []ast.Expr) []ast.Expr {
	var out []ast.Expr
	for i := from; i < to; i++ {
		if text[i] == '%' {
			if i+1 < len(text) && text[i+1] == '%' {
				i++
			} else if idx, _ := ecVerbIndex(text, i); idx >= 0 && idx < len(args) {
				out = append(out, args[idx])
			}
			continue
		}
		if !strings.HasPrefix(text[i:], ecHole) {
			continue
		}
		n, width, ok := ecHoleIndex(text[i:])
		if !ok {
			return out
		}
		if n < len(holes) {
			out = append(out, holes[n])
		}
		i += width - 1
	}
	return out
}

// deepRefs resolves e and every operand inside it, following a local closure call into its returns.
func (pk *ecPkg) deepRefs(e ast.Expr, fn *ast.FuncDecl, depth int) []ecRef {
	if e == nil || depth > ecMaxDepth {
		return nil
	}
	out := pk.resolve(e, ecCtx{fn: fn}, 0)
	switch v := e.(type) {
	case *ast.ParenExpr:
		out = append(out, pk.deepRefs(v.X, fn, depth+1)...)
	case *ast.CallExpr:
		for _, a := range v.Args {
			out = append(out, pk.deepRefs(a, fn, depth+1)...)
		}
		if id, ok := v.Fun.(*ast.Ident); ok && fn != nil {
			out = append(out, pk.closureReturnRefs(fn, id.Name, depth+1)...)
		}
	}
	var kept []ecRef
	for _, r := range out {
		if r.key != "" || len(r.names) > 0 {
			kept = append(kept, r)
		}
	}
	return kept
}

func (pk *ecPkg) closureReturnRefs(fn *ast.FuncDecl, name string, depth int) []ecRef {
	defs, ok := ecLocalDefs(fn.Body, name)
	if !ok {
		return nil
	}
	var out []ecRef
	for _, d := range defs {
		lit, ok := d.(*ast.FuncLit)
		if !ok {
			continue
		}
		ast.Inspect(lit.Body, func(n ast.Node) bool {
			if r, ok := n.(*ast.ReturnStmt); ok && len(r.Results) > 0 {
				out = append(out, pk.deepRefs(r.Results[0], fn, depth)...)
			}
			return true
		})
	}
	return out
}

// collectFields records a declaration's entity field lists: composite literals of elements keyed Name and Type (schema.X).
func (pkg *dcPkg) collectFields(rel string, d ast.Decl, schemaAlias string) {
	ast.Inspect(d, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok || len(lit.Elts) == 0 {
			return true
		}
		fl := dcParseFieldList(rel, lit, schemaAlias)
		if fl == nil {
			return true
		}
		pkg.fields = append(pkg.fields, fl)
		return false
	})
}

func dcParseFieldList(rel string, lit *ast.CompositeLit, schemaAlias string) *dcFields {
	fl := &dcFields{rel: rel, pos: lit.Pos(), names: map[string]bool{}, unique: map[string]token.Pos{}}
	for _, el := range lit.Elts {
		fe, ok := el.(*ast.CompositeLit)
		if !ok {
			return nil
		}
		name, unique, ok := dcParseFieldElem(fe, schemaAlias)
		if !ok {
			return nil
		}
		fl.names[name] = true
		if unique.IsValid() {
			fl.unique[name] = unique
		}
	}
	return fl
}

func dcParseFieldElem(fe *ast.CompositeLit, schemaAlias string) (string, token.Pos, bool) {
	name, typed, unique := "", false, token.NoPos
	eachKeyValue(fe, func(k string, kv *ast.KeyValueExpr) {
		switch k {
		case "Name":
			name, _ = stringLit(kv.Value)
		case "Type":
			typed = typed || isPkgSelector(kv.Value, schemaAlias)
		case "Unique":
			if id, ok := kv.Value.(*ast.Ident); ok && id.Name == "true" {
				unique = kv.Pos()
			}
		}
	})
	if name == "" || !typed {
		return "", token.NoPos, false
	}
	return strings.ToLower(name), unique, true
}

func dcColumns(list string) []string {
	var out []string
	for _, it := range strings.Split(list, ",") {
		f := strings.Fields(it)
		if len(f) == 0 {
			continue
		}
		c := strings.Trim(f[0], "\"`")
		if c == "" || strings.ContainsAny(c, "(%"+ecHole) {
			return nil
		}
		out = append(out, strings.ToLower(c))
	}
	return out
}

func dcAt(p *contracts.Pass, pos token.Pos) string {
	at := p.Position(pos)
	return at.Filename + ":" + strconv.Itoa(at.Line)
}
