package analyzers

import (
	"fmt"
	"go/ast"
	"go/token"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/internal/astbase"
)

// GOFASTR1415: a user-data table the erase and export planes never reach.

func ruleEraseCover(p *contracts.Pass, rel string, _ *ast.File) []contracts.Diagnostic {
	if !eraseCoverScope(rel) {
		return nil
	}
	dir := path.Dir(rel)
	pk := memoVal(p, "erasecover.package:"+dir, func() *ecPkg { return eraseCoverPackage(p, dir) })
	if pk == nil {
		return nil
	}
	var out []contracts.Diagnostic
	for _, t := range pk.tables {
		if t.rel != rel || (t.alter && pk.createdWithEvidence(t)) {
			continue
		}
		if missing := pk.missingPlanes(t); len(missing) > 0 {
			out = append(out, diag(p, contracts.RuleEraseCover, rel, t.pos, fmt.Sprintf(
				"table %s holds user data (%s) and this package declares %s; register both planes for it from this package (battery/auth erase.go + export.go is the model), or state why not with //gofastr:allow(GOFASTR1415) <why>",
				t.display, strings.Join(t.evidence, ", "), strings.Join(missing, " and "))))
		}
	}
	return out
}

func (pk *ecPkg) missingPlanes(t *ecTable) []string {
	refs := pk.coverageRefs(t.refs)
	var missing []string
	if !ecCovered(refs, pk.erasers) {
		missing = append(missing, "no datexport.DataEraser (App.EraseUserData leaves an erased user's rows behind)")
	}
	if !ecCovered(refs, pk.exporters) {
		missing = append(missing, "no datexport.DataExporter (App.ExportData drops the table from every dump)")
	}
	return missing
}

func (pk *ecPkg) createdWithEvidence(alter *ecTable) bool {
	for _, t := range pk.tables {
		if !t.alter && ecCovered(alter.refs, [][]ecRef{t.refs}) {
			return true
		}
	}
	return false
}

// coverageRefs drops the literal defaults of a field the package also writes from a parameter: only a registration on the field itself covers it.
func (pk *ecPkg) coverageRefs(refs []ecRef) []ecRef {
	out := make([]ecRef, 0, len(refs))
	for _, r := range refs {
		for _, part := range strings.Split(r.key, "+") {
			if field, ok := strings.CutPrefix(part, "field:"); ok && pk.paramWritten(field) {
				r = ecRef{key: r.key}
				break
			}
		}
		out = append(out, r)
	}
	return out
}

func (pk *ecPkg) paramWritten(key string) bool {
	if v, ok := pk.paramFields[key]; ok {
		return v
	}
	pk.paramFields[key] = false // a field written from itself is not a parameter
	written := false
	for _, s := range pk.fieldInits[key] {
		for _, r := range pk.resolve(s.expr, ecCtx{fn: s.fn}, 0) {
			if strings.HasPrefix(r.key, "param:") {
				written = true
			}
		}
	}
	pk.paramFields[key] = written
	return written
}

func eraseCoverScope(rel string) bool {
	for _, root := range []string{"core", "framework", "battery"} {
		if strings.HasPrefix(rel, root+"/") {
			return true
		}
	}
	return false
}

var (
	ecIdentityColumns = map[string]bool{
		"user_id": true, "userid": true, "owner": true, "owner_id": true,
		"actor_id": true, "actor": true, "subject": true, "subject_id": true,
		"email": true, "creator": true, "created_by": true, "principal": true,
		"principal_id": true, "account_id": true, "users": true,
		"uid": true, "member_id": true,
	}
	ecPayloadColumns = map[string]bool{
		"payload": true, "body": true, "snapshot": true, "diff": true,
		"task_json": true, "config_json": true, "text": true, "fields": true,
		"meta": true, "data": true, "content": true,
	}
)

// ecRef is one possible identity of a table-name expression: a resolved key and the literal names it can take.
type ecRef struct {
	key   string
	names []string
}

type ecTable struct {
	rel      string
	pos      token.Pos
	display  string
	refs     []ecRef
	evidence []string
	alter    bool
}

type ecSite struct {
	expr ast.Expr
	fn   *ast.FuncDecl
}

type ecCallSite struct {
	call *ast.CallExpr
	fn   *ast.FuncDecl
}

type ecCtx struct {
	fn   *ast.FuncDecl
	bind map[string][]ecRef
	// decl marks a registration's Table: a struct field there also stands for every value assigned to it.
	decl bool
}

type ecPkg struct {
	consts           map[string]string
	structs          map[string]map[string]string // type → field → base type name
	methods          map[string]*ast.FuncDecl     // "T.m"
	methodNames      map[string][]*ast.FuncDecl
	funcs            map[string]*ast.FuncDecl
	calls            map[string][]ecCallSite // callee bare name → call sites
	fieldInits       map[string][]ecSite     // "T.f" → assigned values
	paramFields      map[string]bool         // "T.f" → written from a parameter (memo)
	tables           []*ecTable
	erasers          [][]ecRef
	exporters        [][]ecRef
	pendingErasers   []ecSite
	pendingExporters []ecSite
	visiting         map[string]bool
}

const ecMaxDepth = 8

func eraseCoverPackage(p *contracts.Pass, dir string) *ecPkg {
	pk := &ecPkg{
		consts: map[string]string{}, structs: map[string]map[string]string{},
		methods: map[string]*ast.FuncDecl{}, methodNames: map[string][]*ast.FuncDecl{},
		funcs: map[string]*ast.FuncDecl{}, calls: map[string][]ecCallSite{},
		fieldInits: map[string][]ecSite{}, paramFields: map[string]bool{}, visiting: map[string]bool{},
	}
	files := pkgAppFiles(p, dir)
	for _, pf := range files {
		pk.indexFileDecls(pf.file)
	}
	for _, pf := range files {
		datexportAlias := importAliasFor(pf.file, "core/datexport")
		for _, d := range pf.file.Decls {
			fn, _ := d.(*ast.FuncDecl)
			pk.walkDecl(d, fn, datexportAlias)
		}
	}
	pk.resolvePending()
	for _, pf := range files {
		for _, d := range pf.file.Decls {
			fn, _ := d.(*ast.FuncDecl)
			pk.collectDDL(pf.rel, d, fn)
		}
	}
	return pk
}

func (pk *ecPkg) resolvePending() {
	for _, d := range pk.pendingErasers {
		pk.erasers = append(pk.erasers, pk.resolve(d.expr, ecCtx{fn: d.fn, decl: true}, 0))
	}
	for _, d := range pk.pendingExporters {
		pk.exporters = append(pk.exporters, pk.resolve(d.expr, ecCtx{fn: d.fn, decl: true}, 0))
	}
}

func (pk *ecPkg) indexFileDecls(file *ast.File) {
	for _, d := range file.Decls {
		switch v := d.(type) {
		case *ast.FuncDecl:
			pk.indexFuncDecl(v)
		case *ast.GenDecl:
			pk.indexGenDecl(v)
		}
	}
}

func (pk *ecPkg) indexFuncDecl(v *ast.FuncDecl) {
	if v.Recv == nil {
		pk.funcs[v.Name.Name] = v
		return
	}
	if t := astbase.RecvBaseNameGeneric(v); t != "" {
		pk.methods[t+"."+v.Name.Name] = v
	}
	pk.methodNames[v.Name.Name] = append(pk.methodNames[v.Name.Name], v)
}

func (pk *ecPkg) indexGenDecl(g *ast.GenDecl) {
	for _, spec := range g.Specs {
		switch s := spec.(type) {
		case *ast.ValueSpec:
			pk.indexValueSpec(s)
		case *ast.TypeSpec:
			pk.indexTypeSpec(s)
		}
	}
}

func (pk *ecPkg) indexValueSpec(s *ast.ValueSpec) {
	for i, name := range s.Names {
		if i < len(s.Values) {
			if v, ok := stringLit(s.Values[i]); ok {
				pk.consts[name.Name] = v
			}
		}
	}
}

func (pk *ecPkg) indexTypeSpec(s *ast.TypeSpec) {
	st, ok := s.Type.(*ast.StructType)
	if !ok || st.Fields == nil {
		return
	}
	fields := map[string]string{}
	eachParam(st.Fields, func(_ int, name string, typ ast.Expr) {
		fields[name] = ecBaseType(typ)
	})
	pk.structs[s.Name.Name] = fields
}

type ecDeclWalker struct {
	pk             *ecPkg
	fn             *ast.FuncDecl
	datexportAlias string
	lits           []*ast.FuncType
	locals         map[string]string
}

func (w *ecDeclWalker) addPending(kind string, value ast.Expr) {
	if kind == "DataEraser" {
		w.pk.pendingErasers = append(w.pk.pendingErasers, ecSite{value, w.fn})
	} else {
		w.pk.pendingExporters = append(w.pk.pendingExporters, ecSite{value, w.fn})
	}
}

func (pk *ecPkg) walkDecl(d ast.Decl, fn *ast.FuncDecl, datexportAlias string) {
	w := &ecDeclWalker{pk: pk, fn: fn, datexportAlias: datexportAlias, locals: map[string]string{}}
	var stack []ast.Node
	ast.Inspect(d, func(n ast.Node) bool {
		if n == nil {
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if _, ok := top.(*ast.FuncLit); ok {
				w.lits = w.lits[:len(w.lits)-1]
			}
			return true
		}
		stack = append(stack, n)
		w.visit(n)
		return true
	})
}

func (w *ecDeclWalker) visit(n ast.Node) {
	switch v := n.(type) {
	case *ast.FuncLit:
		w.lits = append(w.lits, v.Type)
	case *ast.CallExpr:
		w.recordCall(v)
	case *ast.ValueSpec:
		w.recordValueSpec(v)
	case *ast.AssignStmt:
		w.recordAssign(v)
	case *ast.CompositeLit:
		w.recordCompositeLit(v)
	}
}

func (w *ecDeclWalker) recordCall(v *ast.CallExpr) {
	switch f := v.Fun.(type) {
	case *ast.Ident:
		w.pk.calls[f.Name] = append(w.pk.calls[f.Name], ecCallSite{v, w.fn})
	case *ast.SelectorExpr:
		w.pk.calls[f.Sel.Name] = append(w.pk.calls[f.Sel.Name], ecCallSite{v, w.fn})
	}
}

func (w *ecDeclWalker) recordValueSpec(v *ast.ValueSpec) {
	if kind := ecDatexportKind(v.Type, w.datexportAlias); kind != "" {
		for _, name := range v.Names {
			w.locals[name.Name] = kind
		}
	}
	for i, name := range v.Names {
		if i < len(v.Values) {
			if kind := ecDatexportKind(v.Values[i], w.datexportAlias); kind != "" {
				w.locals[name.Name] = kind
			}
		}
	}
}

func (w *ecDeclWalker) recordAssign(v *ast.AssignStmt) {
	if len(v.Lhs) != len(v.Rhs) {
		return
	}
	for i, l := range v.Lhs {
		w.recordAssignPair(l, v.Rhs[i])
	}
}

func (w *ecDeclWalker) recordAssignPair(lhs, rhs ast.Expr) {
	if id, ok := lhs.(*ast.Ident); ok {
		if kind := ecDatexportKind(rhs, w.datexportAlias); kind != "" {
			w.locals[id.Name] = kind
		}
		return
	}
	sel, ok := lhs.(*ast.SelectorExpr)
	if !ok {
		return
	}
	x, ok := sel.X.(*ast.Ident)
	if !ok {
		return
	}
	if kind := w.locals[x.Name]; kind != "" && sel.Sel.Name == "Table" {
		w.addPending(kind, rhs)
		return
	}
	t := w.pk.typeOfIdent(x.Name, w.fn)
	if t == "" {
		t = ecLitParamType(x.Name, w.lits)
	}
	if t != "" {
		key := t + "." + sel.Sel.Name
		w.pk.fieldInits[key] = append(w.pk.fieldInits[key], ecSite{rhs, w.fn})
	}
}

func (w *ecDeclWalker) recordCompositeLit(v *ast.CompositeLit) {
	switch ty := v.Type.(type) {
	case *ast.Ident:
		eachKeyValue(v, func(k string, kv *ast.KeyValueExpr) {
			key := ty.Name + "." + k
			w.pk.fieldInits[key] = append(w.pk.fieldInits[key], ecSite{kv.Value, w.fn})
		})
	case *ast.SelectorExpr:
		if kind := ecDatexportKind(ty, w.datexportAlias); kind != "" {
			eachKeyValue(v, func(k string, kv *ast.KeyValueExpr) {
				if k == "Table" {
					w.addPending(kind, kv.Value)
				}
			})
		}
	}
}

func ecDatexportKind(e ast.Expr, datexportAlias string) string {
	if datexportAlias == "" {
		return ""
	}
	switch v := e.(type) {
	case *ast.UnaryExpr:
		return ecDatexportKind(v.X, datexportAlias)
	case *ast.StarExpr:
		return ecDatexportKind(v.X, datexportAlias)
	case *ast.CompositeLit:
		return ecDatexportKind(v.Type, datexportAlias)
	case *ast.SelectorExpr:
		if x, ok := v.X.(*ast.Ident); ok && x.Name == datexportAlias && (v.Sel.Name == "DataEraser" || v.Sel.Name == "DataExporter") {
			return v.Sel.Name
		}
	}
	return ""
}

var (
	reCreateTable = regexp.MustCompile(`(?is)\bCREATE\s+(?:VIRTUAL\s+)?TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?`)
	reAlterTable  = regexp.MustCompile(`(?is)\bALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?(?:ONLY\s+)?`)
	reAddColumn   = regexp.MustCompile(`(?is)(?:^|,)\s*ADD\s+(?:COLUMN\s+)?(?:IF\s+NOT\s+EXISTS\s+)?["` + "`" + `]?(\w+)`)
	reUsingModule = regexp.MustCompile(`(?i)^USING\s+\w+\s*`)
)

// collectDDL finds every CREATE [VIRTUAL] TABLE and ALTER TABLE … ADD [COLUMN] string in a declaration.
func (pk *ecPkg) collectDDL(rel string, d ast.Decl, fn *ast.FuncDecl) {
	ecEachSQLString(d, func(root ast.Expr, text string, holes, args []ast.Expr) {
		pk.parseDDL(rel, root, text, holes, args, fn)
	})
}

func ecEachSQLString(d ast.Decl, visit func(root ast.Expr, text string, holes, args []ast.Expr)) {
	consumed := map[ast.Node]bool{}
	ast.Inspect(d, func(n ast.Node) bool {
		if _, method, call, ok := selectorCall(n); ok && method == "Sprintf" && len(call.Args) > 0 {
			if text, holes, hasLit := ecHolesText(call.Args[0]); hasLit {
				consumed[call.Args[0]] = true
				visit(call.Args[0], text, holes, call.Args[1:])
			}
		}
		return true
	})
	ast.Inspect(d, func(n ast.Node) bool {
		return ecVisitSQLNode(n, consumed, visit)
	})
}

func ecVisitSQLNode(n ast.Node, consumed map[ast.Node]bool, visit func(ast.Expr, string, []ast.Expr, []ast.Expr)) bool {
	if consumed[n] {
		return false
	}
	switch v := n.(type) {
	case *ast.BasicLit:
		if v.Kind == token.STRING {
			text, holes, _ := ecHolesText(v)
			visit(v, text, holes, nil)
		}
	case *ast.BinaryExpr:
		if text, holes, hasLit := ecHolesText(v); hasLit {
			visit(v, text, holes, nil)
			return false
		}
	}
	return true
}

const ecHole = "\x00"

func ecHolesText(e ast.Expr) (string, []ast.Expr, bool) {
	var holes []ast.Expr
	hasLit := false
	var walk func(ast.Expr) string
	walk = func(e ast.Expr) string {
		switch v := e.(type) {
		case *ast.BasicLit:
			if v.Kind == token.STRING {
				if s, err := strconv.Unquote(v.Value); err == nil {
					hasLit = true
					return s
				}
			}
		case *ast.BinaryExpr:
			if v.Op == token.ADD {
				return walk(v.X) + walk(v.Y)
			}
		case *ast.ParenExpr:
			return walk(v.X)
		}
		holes = append(holes, e)
		return ecHole + strconv.Itoa(len(holes)-1) + ecHole
	}
	return walk(e), holes, hasLit
}

func (pk *ecPkg) parseDDL(rel string, root ast.Expr, text string, holes, args []ast.Expr, fn *ast.FuncDecl) {
	for _, m := range reCreateTable.FindAllStringIndex(text, -1) {
		display, refs, at, ok := pk.tableNameAt(text, m[1], holes, args, fn)
		if !ok {
			continue
		}
		if body, ok := ecColumnList(text, at); ok {
			if evidence := ecEvidence(body); len(evidence) > 0 {
				pk.tables = append(pk.tables, &ecTable{rel: rel, pos: ecPosIn(root, m[0]), display: display, refs: refs, evidence: evidence})
			}
		}
	}
	for _, m := range reAlterTable.FindAllStringIndex(text, -1) {
		display, refs, at, ok := pk.tableNameAt(text, m[1], holes, args, fn)
		if !ok {
			continue
		}
		if evidence := ecAddedColumns(text[at:]); len(evidence) > 0 {
			pk.tables = append(pk.tables, &ecTable{rel: rel, pos: ecPosIn(root, m[0]), display: display, refs: refs, evidence: evidence, alter: true})
		}
	}
}

func (pk *ecPkg) tableNameAt(text string, at int, holes, args []ast.Expr, fn *ast.FuncDecl) (string, []ecRef, int, bool) {
	var nameExpr ast.Expr
	rest := text[at:]
	switch {
	case strings.HasPrefix(rest, "%"):
		idx, n := ecVerbIndex(text, at)
		if idx < 0 || idx >= len(args) {
			return "", nil, 0, false
		}
		nameExpr, at = args[idx], at+n
	case strings.HasPrefix(rest, ecHole):
		i, width, ok := ecHoleIndex(rest)
		if !ok {
			return "", nil, 0, false
		}
		if i < len(holes) {
			nameExpr = holes[i]
		}
		at += width
	default:
		return ecLiteralTableName(rest, at)
	}
	if nameExpr == nil {
		return "", nil, at, true
	}
	return ecExprText(nameExpr), pk.resolve(nameExpr, ecCtx{fn: fn}, 0), at, true
}

func ecLiteralTableName(rest string, at int) (string, []ecRef, int, bool) {
	j := 0
	for j < len(rest) && (ecIdentByte(rest[j]) || rest[j] == '"' || rest[j] == '`' || rest[j] == '.') {
		j++
	}
	name := strings.Trim(rest[:j], "\"`")
	if name == "" {
		return "", nil, 0, false
	}
	return name, []ecRef{{key: "lit:" + name, names: []string{name}}}, at + j, true
}

func ecAddedColumns(rest string) []string {
	var out []string
	for _, m := range reAddColumn.FindAllStringSubmatch(strings.TrimLeft(cutSemicolon(rest), " \t\r\n"), -1) {
		col := strings.ToLower(m[1])
		if ecIdentityColumns[col] || ecPayloadColumns[col] {
			out = append(out, col)
		}
	}
	return out
}

func ecVerbIndex(text string, at int) (int, int) {
	next := 0
	for i := 0; i < len(text); i++ {
		if text[i] != '%' {
			continue
		}
		if i+1 < len(text) && text[i+1] == '%' {
			i++
			continue
		}
		idx, j := ecParseVerb(text, i, next)
		if i == at {
			return idx, j - i
		}
		next, i = idx+1, j-1
	}
	return -1, 1
}

func ecParseVerb(text string, i, next int) (int, int) {
	j := i + 1
	for j < len(text) && strings.IndexByte("+-# 0123456789.", text[j]) >= 0 {
		j++
	}
	if j < len(text) && text[j] == '[' {
		if k := strings.IndexByte(text[j:], ']'); k > 0 {
			if n, err := strconv.Atoi(text[j+1 : j+k]); err == nil {
				next = n - 1
			}
			j += k + 1
		}
	}
	if j < len(text) {
		j++ // the verb letter
	}
	return next, j
}

func ecIdentByte(b byte) bool {
	return b == '_' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}

func ecColumnList(text string, at int) (string, bool) {
	rest := strings.TrimLeft(text[at:], " \t\r\n")
	if m := reUsingModule.FindString(rest); m != "" {
		rest = rest[len(m):]
	}
	if !strings.HasPrefix(rest, "(") {
		return "", false
	}
	open := len(text) - len(rest)
	closeAt, ok := sqlBalancedEnd(text, open)
	if !ok {
		return "", false
	}
	return text[open+1 : closeAt], true
}

func ecEvidence(body string) []string {
	var out []string
	for _, it := range sqlSplitTop(body) {
		f := strings.Fields(strings.TrimSpace(it))
		if len(f) == 0 {
			continue
		}
		col := strings.ToLower(strings.Trim(f[0], "\"`"))
		if ecIdentityColumns[col] || ecPayloadColumns[col] {
			out = append(out, col)
		}
	}
	return out
}

func ecCovered(refs []ecRef, decls [][]ecRef) bool {
	for _, d := range decls {
		if ecRefSlicesMatch(d, refs) {
			return true
		}
	}
	return false
}

func ecRefSlicesMatch(a, b []ecRef) bool {
	for _, x := range a {
		for _, y := range b {
			if ecRefMatches(x, y) {
				return true
			}
		}
	}
	return false
}

func ecRefMatches(a, b ecRef) bool {
	if a.key != "" && a.key == b.key {
		return true
	}
	for _, x := range a.names {
		for _, y := range b.names {
			if x == y {
				return true
			}
		}
	}
	return false
}

// resolve returns the possible identities of a table-name expression; an unresolvable name yields none, so it is uncovered.
func (pk *ecPkg) resolve(e ast.Expr, c ecCtx, depth int) []ecRef {
	if depth > ecMaxDepth || e == nil {
		return nil
	}
	switch v := e.(type) {
	case *ast.ParenExpr:
		return pk.resolve(v.X, c, depth+1)
	case *ast.BasicLit:
		if s, ok := stringLit(v); ok {
			return []ecRef{{key: "lit:" + s, names: []string{s}}}
		}
	case *ast.BinaryExpr:
		return pk.resolveBinary(v, c, depth)
	case *ast.Ident:
		return pk.resolveIdent(v.Name, c, depth)
	case *ast.SelectorExpr:
		return pk.resolveSelector(v, c, depth)
	case *ast.CallExpr:
		return pk.resolveCall(v, c, depth)
	}
	return nil
}

func (pk *ecPkg) resolveBinary(v *ast.BinaryExpr, c ecCtx, depth int) []ecRef {
	if v.Op != token.ADD {
		return nil
	}
	if s, ok := stringLit(v); ok {
		return []ecRef{{key: "lit:" + s, names: []string{s}}}
	}
	return ecConcat(pk.resolve(v.X, c, depth+1), pk.resolve(v.Y, c, depth+1))
}

func (pk *ecPkg) resolveSelector(v *ast.SelectorExpr, c ecCtx, depth int) []ecRef {
	if t := pk.typeOfExpr(v.X, c.fn); t != "" {
		key := t + "." + v.Sel.Name
		out := []ecRef{{key: "field:" + key, names: pk.defaults(key, depth)}}
		if c.decl {
			out = append(out, pk.fieldSources(key, depth)...)
		}
		return out
	}
	if x, ok := v.X.(*ast.Ident); ok && c.fn != nil {
		return pk.rangeElemField(x.Name, v.Sel.Name, c, depth)
	}
	return nil
}

func (pk *ecPkg) resolveIdent(name string, c ecCtx, depth int) []ecRef {
	if refs, ok := c.bind[name]; ok {
		return refs
	}
	if c.fn != nil {
		if refs, ok := pk.resolveFuncIdent(name, c, depth); ok {
			return refs
		}
	}
	if s, ok := pk.consts[name]; ok {
		return []ecRef{{key: "lit:" + s, names: []string{s}}}
	}
	return nil
}

func (pk *ecPkg) resolveFuncIdent(name string, c ecCtx, depth int) ([]ecRef, bool) {
	if pi := ecParamIndex(c.fn, name); pi >= 0 {
		out := []ecRef{{key: "param:" + ecFuncKey(c.fn) + "." + name}}
		for _, site := range pk.calls[c.fn.Name.Name] {
			if ecCallMatches(site.call, c.fn) && pi < len(site.call.Args) {
				out = append(out, pk.resolve(site.call.Args[pi], ecCtx{fn: site.fn, decl: c.decl}, depth+1)...)
			}
		}
		return out, true
	}
	defs, ok := ecLocalDefs(c.fn.Body, name)
	if !ok {
		return nil, false
	}
	var out []ecRef
	for _, d := range defs {
		out = append(out, pk.resolve(d, c, depth+1)...)
	}
	return out, true
}

func (pk *ecPkg) resolveCall(call *ast.CallExpr, c ecCtx, depth int) []ecRef {
	name, recv, ok := ecCalleeName(call)
	if !ok {
		return nil
	}
	lower := strings.ToLower(name)
	if len(call.Args) > 0 && (strings.Contains(lower, "quote") || strings.Contains(lower, "ident")) {
		return pk.resolve(call.Args[0], c, depth+1)
	}
	decl := pk.lookupCallee(name, recv, c.fn)
	if decl == nil || decl.Body == nil {
		return nil
	}
	vkey := "call:" + ecFuncKey(decl)
	if pk.visiting[vkey] {
		return nil
	}
	pk.visiting[vkey] = true
	defer delete(pk.visiting, vkey)
	bind := map[string][]ecRef{}
	eachParam(decl.Type.Params, func(i int, param string, _ ast.Expr) {
		if i < len(call.Args) {
			bind[param] = pk.resolve(call.Args[i], c, depth+1)
		}
	})
	return pk.resolveReturns(decl, bind, c.decl, depth+1)
}

func ecCalleeName(call *ast.CallExpr) (string, ast.Expr, bool) {
	switch f := call.Fun.(type) {
	case *ast.Ident:
		return f.Name, nil, true
	case *ast.SelectorExpr:
		return f.Sel.Name, f.X, true
	}
	return "", nil, false
}

func (pk *ecPkg) lookupCallee(name string, recv ast.Expr, fn *ast.FuncDecl) *ast.FuncDecl {
	if recv == nil {
		return pk.funcs[name]
	}
	if t := pk.typeOfExpr(recv, fn); t != "" {
		return pk.methods[t+"."+name]
	}
	if ds := pk.methodNames[name]; len(ds) == 1 {
		return ds[0]
	}
	return nil
}

func (pk *ecPkg) resolveReturns(decl *ast.FuncDecl, bind map[string][]ecRef, isDecl bool, depth int) []ecRef {
	var out []ecRef
	ast.Inspect(decl.Body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		if r, ok := n.(*ast.ReturnStmt); ok && len(r.Results) > 0 {
			out = append(out, pk.resolve(r.Results[0], ecCtx{fn: decl, bind: bind, decl: isDecl}, depth)...)
		}
		return true
	})
	return out
}

func (pk *ecPkg) defaults(key string, depth int) []string {
	if pk.visiting["field:"+key] {
		return nil
	}
	pk.visiting["field:"+key] = true
	defer delete(pk.visiting, "field:"+key)
	seen := map[string]bool{}
	for _, s := range pk.fieldInits[key] {
		for _, r := range pk.resolve(s.expr, ecCtx{fn: s.fn}, depth+1) {
			for _, n := range r.names {
				seen[n] = true
			}
		}
	}
	return sortedKeys(seen)
}

// fieldSources resolves every value assigned to the field key, so a registration through a struct of table names reaches the store fields copied into it.
func (pk *ecPkg) fieldSources(key string, depth int) []ecRef {
	if pk.visiting["src:"+key] {
		return nil
	}
	pk.visiting["src:"+key] = true
	defer delete(pk.visiting, "src:"+key)
	var out []ecRef
	for _, s := range pk.fieldInits[key] {
		out = append(out, pk.resolve(s.expr, ecCtx{fn: s.fn, decl: true}, depth+1)...)
	}
	return out
}

// rangeElemField resolves name.field where name ranges over a literal slice of structs, to that field of each element.
func (pk *ecPkg) rangeElemField(name, field string, c ecCtx, depth int) []ecRef {
	if c.fn.Body == nil {
		return nil
	}
	var out []ecRef
	ast.Inspect(c.fn.Body, func(n ast.Node) bool {
		rs, ok := n.(*ast.RangeStmt)
		if !ok {
			return true
		}
		id, ok := rs.Value.(*ast.Ident)
		if !ok || id.Name != name {
			return true
		}
		if lit, ok := rs.X.(*ast.CompositeLit); ok {
			out = append(out, pk.collectRangeElemFields(lit, field, c, depth+1)...)
		}
		return true
	})
	return out
}

func (pk *ecPkg) collectRangeElemFields(lit *ast.CompositeLit, field string, c ecCtx, depth int) []ecRef {
	idx := ecStructFieldIndex(lit, field)
	var out []ecRef
	for _, el := range lit.Elts {
		cl, ok := el.(*ast.CompositeLit)
		if !ok {
			continue
		}
		for i, e := range cl.Elts {
			if kv, ok := e.(*ast.KeyValueExpr); ok {
				if k, ok := kv.Key.(*ast.Ident); ok && k.Name == field {
					out = append(out, pk.resolve(kv.Value, c, depth)...)
				}
			} else if i == idx {
				out = append(out, pk.resolve(e, c, depth)...)
			}
		}
	}
	return out
}

func ecStructFieldIndex(lit *ast.CompositeLit, field string) int {
	at, ok := lit.Type.(*ast.ArrayType)
	if !ok {
		return -1
	}
	st, ok := at.Elt.(*ast.StructType)
	if !ok {
		return -1
	}
	idx := -1
	eachParam(st.Fields, func(i int, name string, _ ast.Expr) {
		if name == field {
			idx = i
		}
	})
	return idx
}

func ecConcat(a, b []ecRef) []ecRef {
	var out []ecRef
	for _, x := range a {
		for _, y := range b {
			out = append(out, ecJoinRef(x, y))
			if len(out) >= 32 {
				return out
			}
		}
	}
	return out
}

func ecJoinRef(x, y ecRef) ecRef {
	r := ecRef{}
	if x.key != "" && y.key != "" {
		r.key = x.key + "+" + y.key
	}
	for _, nx := range x.names {
		for _, ny := range y.names {
			r.names = append(r.names, nx+ny)
		}
	}
	return r
}

func (pk *ecPkg) typeOfExpr(e ast.Expr, fn *ast.FuncDecl) string {
	switch v := e.(type) {
	case *ast.Ident:
		return pk.typeOfIdent(v.Name, fn)
	case *ast.SelectorExpr:
		if t := pk.typeOfExpr(v.X, fn); t != "" {
			return pk.structs[t][v.Sel.Name]
		}
	case *ast.ParenExpr:
		return pk.typeOfExpr(v.X, fn)
	case *ast.StarExpr:
		return pk.typeOfExpr(v.X, fn)
	}
	return ""
}

func (pk *ecPkg) typeOfIdent(name string, fn *ast.FuncDecl) string {
	if fn == nil {
		return ""
	}
	if fn.Recv != nil && len(fn.Recv.List) > 0 {
		for _, n := range fn.Recv.List[0].Names {
			if n.Name == name {
				return astbase.RecvBaseNameGeneric(fn)
			}
		}
	}
	if t, matched := pk.paramStructType(fn, name); matched {
		return t
	}
	return pk.localStructType(fn.Body, name)
}

func (pk *ecPkg) paramStructType(fn *ast.FuncDecl, name string) (string, bool) {
	found, matched := "", false
	eachParam(fn.Type.Params, func(_ int, param string, typ ast.Expr) {
		if !matched && param == name {
			matched = true
			if t := ecBaseType(typ); pk.structs[t] != nil {
				found = t
			}
		}
	})
	return found, matched
}

func (pk *ecPkg) localStructType(body *ast.BlockStmt, name string) string {
	if body == nil {
		return ""
	}
	found := ""
	ast.Inspect(body, func(n ast.Node) bool {
		if found != "" {
			return false
		}
		switch v := n.(type) {
		case *ast.ValueSpec:
			found = pk.valueSpecStructType(v, name)
		case *ast.AssignStmt:
			found = pk.assignStructType(v, name)
		}
		return found == ""
	})
	return found
}

func (pk *ecPkg) valueSpecStructType(vs *ast.ValueSpec, name string) string {
	if vs.Type == nil {
		return ""
	}
	t := ecBaseType(vs.Type)
	if pk.structs[t] == nil {
		return ""
	}
	for _, id := range vs.Names {
		if id.Name == name {
			return t
		}
	}
	return ""
}

func (pk *ecPkg) assignStructType(as *ast.AssignStmt, name string) string {
	if len(as.Rhs) == 0 {
		return ""
	}
	found := ""
	for i, l := range as.Lhs {
		if id, ok := l.(*ast.Ident); ok && id.Name == name {
			if t := ecValueType(ecAssignRHS(as, i)); t != "" && pk.structs[t] != nil {
				found = t
			}
		}
	}
	return found
}

func ecAssignRHS(as *ast.AssignStmt, i int) ast.Expr {
	if len(as.Rhs) == len(as.Lhs) {
		return as.Rhs[i]
	}
	if i == 0 && len(as.Rhs) > 0 {
		return as.Rhs[0]
	}
	return nil
}

func ecValueType(e ast.Expr) string {
	switch v := e.(type) {
	case *ast.UnaryExpr:
		if v.Op == token.AND {
			return ecValueType(v.X)
		}
	case *ast.CompositeLit:
		return ecBaseType(v.Type)
	case *ast.TypeAssertExpr:
		return ecBaseType(v.Type)
	}
	return ""
}

func ecLitParamType(name string, lits []*ast.FuncType) string {
	for i := len(lits) - 1; i >= 0; i-- {
		var typ ast.Expr
		eachParam(lits[i].Params, func(_ int, param string, t ast.Expr) {
			if typ == nil && param == name {
				typ = t
			}
		})
		if typ != nil {
			return ecBaseType(typ) // "" for another package's type: it still shadows an outer name
		}
	}
	return ""
}

func ecBaseType(e ast.Expr) string {
	switch v := e.(type) {
	case *ast.Ident:
		return v.Name
	case *ast.StarExpr:
		return ecBaseType(v.X)
	}
	return ""
}

func ecFuncKey(fn *ast.FuncDecl) string {
	if t := astbase.RecvBaseNameGeneric(fn); t != "" {
		return t + "." + fn.Name.Name
	}
	return fn.Name.Name
}

func ecParamIndex(fn *ast.FuncDecl, name string) int {
	idx := -1
	eachParam(fn.Type.Params, func(i int, param string, _ ast.Expr) {
		if idx < 0 && param == name {
			idx = i
		}
	})
	return idx
}

func ecCallMatches(call *ast.CallExpr, fn *ast.FuncDecl) bool {
	_, isIdent := call.Fun.(*ast.Ident)
	return isIdent == (fn.Recv == nil)
}

func ecLocalDefs(body *ast.BlockStmt, name string) ([]ast.Expr, bool) {
	if body == nil {
		return nil, false
	}
	var out []ast.Expr
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.AssignStmt:
			exprs, ok := ecAssignDefs(v, name)
			found = found || ok
			out = append(out, exprs...)
		case *ast.ValueSpec:
			exprs, ok := ecValueSpecDefs(v, name)
			found = found || ok
			out = append(out, exprs...)
		case *ast.RangeStmt:
			if id, ok := v.Value.(*ast.Ident); ok && id.Name == name {
				found = true
				if cl, ok := v.X.(*ast.CompositeLit); ok {
					out = append(out, cl.Elts...)
				}
			}
		}
		return true
	})
	return out, found
}

func ecAssignDefs(v *ast.AssignStmt, name string) ([]ast.Expr, bool) {
	var out []ast.Expr
	found := false
	for i, l := range v.Lhs {
		if id, ok := l.(*ast.Ident); ok && id.Name == name {
			found = true
			if len(v.Rhs) == len(v.Lhs) {
				out = append(out, v.Rhs[i])
			} else if i == 0 && len(v.Rhs) == 1 {
				out = append(out, v.Rhs[0])
			}
		}
	}
	return out, found
}

func ecValueSpecDefs(v *ast.ValueSpec, name string) ([]ast.Expr, bool) {
	var out []ast.Expr
	found := false
	for i, id := range v.Names {
		if id.Name == name {
			found = true
			if i < len(v.Values) {
				out = append(out, v.Values[i])
			}
		}
	}
	return out, found
}

func ecExprText(e ast.Expr) string {
	switch v := e.(type) {
	case *ast.CallExpr:
		if len(v.Args) == 1 {
			return exprText(v.Fun) + "(" + ecExprText(v.Args[0]) + ")"
		}
		return exprText(v.Fun) + "()"
	case *ast.BinaryExpr:
		return ecExprText(v.X) + "+" + ecExprText(v.Y)
	}
	return exprText(e)
}
