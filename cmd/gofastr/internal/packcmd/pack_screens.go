package packcmd

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/internal/astbase"
)

type screenReg struct {
	typeName string
	route    string
	layout   string
	authed   bool
	role     string
}

func packReadScreens(dir string) ([]appspec.AppSpecScreen, error) {
	if screens, err := packReadPerScreenFiles(dir); err != nil {
		return nil, err
	} else if screens != nil {
		return screens, nil
	}
	if info, err := os.Lstat(filepath.Join(dir, "screens_register.go")); err == nil && info.Mode().IsRegular() {
		return nil, nil
	}
	return packReadLegacyScreens(dir)
}

type screenDecls struct {
	titles map[string]string
	descs  map[string]string
	types  map[string]string
	bodies map[string][]appspec.AppSpecBlock
}

func newScreenDecls() *screenDecls {
	return &screenDecls{
		titles: map[string]string{},
		descs:  map[string]string{},
		types:  map[string]string{},
		bodies: map[string][]appspec.AppSpecBlock{},
	}
}

func (d *screenDecls) collectMeta(file *ast.File) {
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv == nil || len(fn.Recv.List) != 1 {
			continue
		}
		recv := astbase.RecvBaseName(fn)
		switch fn.Name.Name {
		case "ScreenTitle":
			d.titles[recv] = returnString(fn)
		case "ScreenDescription":
			d.descs[recv] = returnString(fn)
		case "ScreenType":
			d.types[recv] = packScreenType(fn)
		}
	}
}

func (d *screenDecls) collectBodies(file *ast.File, helpers map[string]ast.Expr) {
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv == nil || len(fn.Recv.List) != 1 {
			continue
		}
		if fn.Name.Name == "Render" || fn.Name.Name == "RenderCtx" {
			d.bodies[astbase.RecvBaseName(fn)] = reverseRenderBody(fn, helpers)
		}
	}
}

func assembleScreens(regs []screenReg, decls *screenDecls, actions map[string][]packScreenAction) []appspec.AppSpecScreen {
	var out []appspec.AppSpecScreen
	for _, r := range regs {
		body := decls.bodies[r.typeName]
		packAttachActions(body, actions[r.typeName])
		if isSynthesizedBody(body) {
			continue
		}
		s := appspec.AppSpecScreen{
			Name:        typeNameToScreenName(r.typeName),
			Route:       paramToBrace(r.route),
			Title:       decls.titles[r.typeName],
			Description: decls.descs[r.typeName],
			Type:        decls.types[r.typeName],
			Layout:      r.layout,
			Body:        body,
		}
		if r.authed {
			s.Access = appspec.AppSpecAccess{Auth: true, Role: r.role}
		}
		out = append(out, s)
	}
	return out
}

func parseRootFile(root *os.Root, rel string) (*ast.File, error) {
	src, err := appgen.ReadRegularSource(root, rel)
	if err != nil {
		return nil, err
	}
	file, err := parser.ParseFile(token.NewFileSet(), rel, src, 0)
	if err != nil {
		return nil, err
	}
	return packResolvePhrases(file), nil
}

func packReadPerScreenFiles(dir string) ([]appspec.AppSpecScreen, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil // no output dir yet
	}
	defer root.Close()
	screenNames := perScreenFileNames(root)
	if len(screenNames) == 0 {
		return nil, nil
	}
	var helperFiles, screenFiles []*ast.File
	if appFile, aerr := parseRootFile(root, "app.go"); aerr == nil {
		helperFiles = append(helperFiles, appFile)
	}
	decls := newScreenDecls()
	var orderedRegs []screenOrderReg
	for _, name := range screenNames {
		file, perr := parseRootFile(root, name)
		if perr != nil {
			continue // unreadable leaf (symlink outside the root) or unparsable: skip
		}
		helperFiles = append(helperFiles, file)
		screenFiles = append(screenFiles, file)
		decls.collectMeta(file)
		orderedRegs = append(orderedRegs, packScreenRegistrarsFromFile(file, topLevelFuncs(file))...)
	}
	helpers := packHelperReturns(helperFiles...)
	actions := map[string][]packScreenAction{}
	for _, file := range screenFiles {
		for recv, acts := range packScreenActions(file) {
			actions[recv] = acts
		}
		decls.collectBodies(file, helpers)
	}
	sort.SliceStable(orderedRegs, func(i, j int) bool { return orderedRegs[i].order < orderedRegs[j].order })
	regs := make([]screenReg, len(orderedRegs))
	for i, r := range orderedRegs {
		regs[i] = r.reg
	}
	return assembleScreens(regs, decls, actions), nil
}

func perScreenFileNames(root *os.Root) []string {
	entries, err := appgen.RootReadDirEntries(root, ".")
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && appgen.IsPerScreenSource(e.Name()) {
			names = append(names, e.Name())
		}
	}
	return names
}

func topLevelFuncs(file *ast.File) map[string]*ast.FuncDecl {
	out := map[string]*ast.FuncDecl{}
	for _, d := range file.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Name != nil {
			out[fn.Name.Name] = fn
		}
	}
	return out
}

type screenOrderReg struct {
	order int
	reg   screenReg
}

func packScreenRegistrarsFromFile(file *ast.File, fnDecls map[string]*ast.FuncDecl) []screenOrderReg {
	var out []screenOrderReg
	for _, registrar := range appgen.ScreenRegistrars(file) {
		fn := fnDecls[registrar.Func]
		if fn == nil || fn.Body == nil {
			continue
		}
		if r, ok := firstScreenReg(fn.Body.List, fn); ok {
			out = append(out, screenOrderReg{order: registrar.Order, reg: r})
		}
	}
	return out
}

func firstScreenReg(stmts []ast.Stmt, fn *ast.FuncDecl) (screenReg, bool) {
	for _, stmt := range stmts {
		if r, ok := parseScreenRegStmt(stmt, fn); ok && r.typeName != "" {
			return r, true
		}
	}
	return screenReg{}, false
}

func parseScreenRegStmt(stmt ast.Stmt, fn *ast.FuncDecl) (screenReg, bool) {
	es, ok := stmt.(*ast.ExprStmt)
	if !ok {
		return screenReg{}, false
	}
	call, ok := es.X.(*ast.CallExpr)
	if !ok {
		return screenReg{}, false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return screenReg{}, false
	}
	switch sel.Sel.Name {
	case "Register": // site.Register(route, &XScreen{}, layout)
		if len(call.Args) == 3 {
			return screenReg{
				route:    appspec.AstString(call.Args[0]),
				typeName: compositeTypeName(call.Args[1]),
				layout:   layoutVarToName(call.Args[2]),
			}, true
		}
	case "RegisterScreen":
		if len(call.Args) == 2 {
			r := screenReg{layout: layoutVarToName(call.Args[1])}
			arg := call.Args[0]
			if fn != nil {
				arg = screenArg(arg, fn)
			}
			packWalkScreenChain(arg, &r)
			return r, true
		}
	}
	return screenReg{}, false
}

func screenArg(e ast.Expr, fn *ast.FuncDecl) ast.Expr {
	id, ok := e.(*ast.Ident)
	if !ok || fn.Body == nil {
		return e
	}
	for _, stmt := range fn.Body.List {
		as, ok := stmt.(*ast.AssignStmt)
		if !ok || len(as.Lhs) != 1 || len(as.Rhs) != 1 {
			continue
		}
		if lhs, ok := as.Lhs[0].(*ast.Ident); ok && lhs.Name == id.Name {
			return as.Rhs[0]
		}
	}
	return e
}

func packReadLegacyScreens(dir string) ([]appspec.AppSpecScreen, error) {
	appFile, err := packParsePhrases(filepath.Join(dir, "app.go"))
	if err != nil {
		return nil, err
	}
	regs := packReadScreenRegs(appFile)
	scrFile, err := packParsePhrases(filepath.Join(dir, "screens.go"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	decls := newScreenDecls()
	decls.collectMeta(scrFile)
	decls.collectBodies(scrFile, packHelperReturns(appFile, scrFile))
	return assembleScreens(regs, decls, packScreenActions(scrFile)), nil
}

func packScreenType(fn *ast.FuncDecl) string {
	expr, ok := screenMethodReturn(fn).(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	return appspec.ScreenTypeFromConst(appgen.IdentName(expr.X) + "." + expr.Sel.Name)
}

func packReadScreenRegs(file *ast.File) []screenReg {
	var regs []screenReg
	for _, stmt := range appgen.FuncBody(file, "RegisterGenerated") {
		if r, ok := parseScreenRegStmt(stmt, nil); ok {
			regs = append(regs, r)
		}
	}
	return regs
}

func packWalkScreenChain(e ast.Expr, r *screenReg) {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return
	}
	switch sel.Sel.Name {
	case "NewScreen":
		if len(call.Args) == 2 {
			r.route, r.typeName = appspec.AstString(call.Args[0]), compositeTypeName(call.Args[1])
		}
	case "WithPolicy":
		if len(call.Args) == 1 {
			if pc, ok := call.Args[0].(*ast.CallExpr); ok && len(pc.Args) == 2 {
				r.authed, r.role = true, appspec.AstString(pc.Args[1])
			}
		}
	}
	packWalkScreenChain(sel.X, r)
}

func packReadAppHome(dir string) string {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return ""
	}
	defer root.Close()
	entries, err := appgen.RootReadDirEntries(root, ".")
	if err != nil {
		return ""
	}
	if home := findGuestPolicyHome(root, entries); home != "" {
		return home
	}
	return findMarketingHeaderHome(parseRawRootFile(root, "app.go"))
}

func parseRawRootFile(root *os.Root, name string) *ast.File {
	src, err := appgen.ReadRegularSource(root, name)
	if err != nil {
		return nil
	}
	file, err := parser.ParseFile(token.NewFileSet(), name, src, 0)
	if err != nil {
		return nil
	}
	return file
}

func findGuestPolicyHome(root *os.Root, entries []os.DirEntry) string {
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.Type().IsRegular() && appgen.IsProductionGoSource(e.Name()) {
			names = append(names, e.Name())
		}
	}
	slices.Sort(names)
	for _, name := range names {
		if home := guestPolicyHomeInFile(parseRawRootFile(root, name)); home != "" {
			return home
		}
	}
	return ""
}

func guestPolicyHomeInFile(file *ast.File) string {
	if file == nil {
		return ""
	}
	home := ""
	ast.Inspect(file, func(n ast.Node) bool {
		if home != "" {
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok && appgen.IdentName(call.Fun) == "guestPolicy" && len(call.Args) == 1 {
			if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
				home = appspec.AstString(lit)
			}
		}
		return home == ""
	})
	return home
}

func findMarketingHeaderHome(file *ast.File) string {
	if file == nil {
		return ""
	}
	for _, stmt := range appgen.FuncBody(file, "marketingHeader") {
		ifs, ok := stmt.(*ast.IfStmt)
		if !ok || !callsGetUser(ifs.Init) {
			continue
		}
		return firstLinkHref(ifs.Body)
	}
	return ""
}

func firstLinkHref(body *ast.BlockStmt) string {
	home := ""
	ast.Inspect(body, func(n ast.Node) bool {
		if home != "" {
			return false
		}
		if lit, ok := n.(*ast.CompositeLit); ok {
			if sel, ok := lit.Type.(*ast.SelectorExpr); ok && sel.Sel.Name == "Link" {
				home = appspec.AstString(appspec.FieldVals(lit)["Href"])
			}
		}
		return home == ""
	})
	return home
}

func callsGetUser(stmt ast.Stmt) bool {
	found := false
	if stmt == nil {
		return false
	}
	ast.Inspect(stmt, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && callSel(call) == "handler.GetUser" {
			found = true
		}
		return !found
	})
	return found
}

func packReconcileAppHome(screens []appspec.AppSpecScreen, home string) {
	if home == "" {
		return
	}
	if appspec.AppHome(screens) == home {
		return
	}
	idx := slices.IndexFunc(screens, func(s appspec.AppSpecScreen) bool {
		return s.Route == home && s.Layout != "marketing"
	})
	if idx < 0 && home != "/" {
		return // no authored screen holds it; nothing the spec can say
	}
	for i := range screens {
		if (idx < 0 || i < idx) && screens[i].Layout == "app" {
			screens[i].Layout = ""
		}
	}
	if idx >= 0 {
		screens[idx].Layout = "app"
	}
}

func layoutVarToName(e ast.Expr) string {
	switch appgen.IdentName(e) {
	case "marketingLayout":
		return "marketing"
	case "appLayout":
		return "app"
	}
	return ""
}

func compositeTypeName(e ast.Expr) string {
	if u, ok := e.(*ast.UnaryExpr); ok {
		e = u.X
	}
	if cl, ok := e.(*ast.CompositeLit); ok {
		return appgen.IdentName(cl.Type)
	}
	return ""
}

func returnString(fn *ast.FuncDecl) string {
	return appspec.AstString(screenMethodReturn(fn))
}

func screenMethodReturn(fn *ast.FuncDecl) ast.Expr {
	if fn.Body == nil {
		return nil
	}
	for _, stmt := range fn.Body.List {
		if ret, ok := stmt.(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
			return ret.Results[0]
		}
	}
	return nil
}

func typeNameToScreenName(tn string) string {
	tn = strings.TrimSuffix(tn, "Screen")
	return appspec.ToSnakeCase(tn)
}

func paramToBrace(route string) string {
	parts := strings.Split(route, "/")
	for i, p := range parts {
		if strings.HasPrefix(p, ":") {
			parts[i] = "{" + p[1:] + "}"
		}
	}
	return strings.Join(parts, "/")
}

func isSynthesizedBody(body []appspec.AppSpecBlock) bool {
	return len(body) == 1 && (body[0].Kind == "entity_create" || body[0].Kind == "entity_edit")
}
