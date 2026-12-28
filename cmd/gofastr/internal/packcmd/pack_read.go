package packcmd

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/core/dotenv"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/astbase"
)

func packParseFile(fset *token.FileSet, path string, mode parser.Mode) (*ast.File, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	src, err := appgen.ReadRegularSource(root, filepath.Base(path))
	if err != nil {
		return nil, err
	}
	return parser.ParseFile(fset, filepath.Base(path), src, mode)
}

func packParsePhrases(fset *token.FileSet, path string) (*ast.File, error) {
	file, err := packParseFile(fset, path, 0)
	if err != nil {
		return nil, err
	}
	return packResolvePhrases(file), nil
}

func returnValue(file *ast.File, fn string) ast.Expr {
	body := appgen.FuncBody(file, fn)
	for _, stmt := range body {
		ret, ok := stmt.(*ast.ReturnStmt)
		if !ok || len(ret.Results) != 1 {
			continue
		}
		ident, ok := ret.Results[0].(*ast.Ident)
		if !ok {
			return ret.Results[0]
		}
		if lit := assignedLiteral(body, ident.Name); lit != nil {
			return lit
		}
		return ret.Results[0]
	}
	return nil
}

func assignedLiteral(body []ast.Stmt, name string) ast.Expr {
	var found ast.Expr
	for _, stmt := range body {
		assign, ok := stmt.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
			continue
		}
		lhs, ok := assign.Lhs[0].(*ast.Ident)
		if !ok || lhs.Name != name {
			continue
		}
		if lit, ok := assign.Rhs[0].(*ast.CompositeLit); ok {
			found = lit
		}
	}
	return found
}

var packHookStubComment = regexp.MustCompile(`^// (\w+) implements hook ("(?:[^"\\]|\\.)*") \(entity [^,]*, [^)]*\): ?(.*)$`)

var packHelperStubComment = regexp.MustCompile(`^// TODO: implement helper ("(?:[^"\\]|\\.)*")\.$`)

func packStubName(camel string) string {
	if snake := appspec.ToSnakeCase(camel); appspec.ToCamelCase(snake) == camel {
		return snake
	}
	return camel
}

func packReadStubs(dir string, bp *appspec.AppSpec) error {
	stubs, stubComments, helpers, err := readStubDecls(filepath.Join(dir, "stubs.go"))
	if err != nil {
		return err
	}
	bp.Helpers = helpers
	readAppWiring(filepath.Join(dir, "app.go"), stubs, bp)
	readMainHooks(filepath.Join(dir, "main.go"), stubs, stubComments, bp)
	return nil
}

func readStubDecls(stubsPath string) (map[string]*ast.FuncDecl, map[string]string, []appspec.AppSpecNamedStub, error) {
	stubs, stubComments := map[string]*ast.FuncDecl{}, map[string]string{}
	file, err := packParseFile(token.NewFileSet(), stubsPath, parser.ParseComments)
	if os.IsNotExist(err) || errors.Is(err, appgen.ErrNonRegularSource) {
		return stubs, stubComments, nil, nil
	}
	if err != nil {
		return nil, nil, nil, fmt.Errorf("parse %s: %w", stubsPath, err)
	}
	var helpers []appspec.AppSpecNamedStub
	for _, d := range file.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok {
			continue
		}
		key := fn.Name.Name
		if fn.Recv != nil && len(fn.Recv.List) == 1 {
			key = astbase.RecvBaseNameGeneric(fn) + "." + key
		}
		stubs[key] = fn
		recordHookStubComment(fn, stubComments)
		if fn.Recv == nil && fn.Type.Params.NumFields() == 0 && fn.Type.Results.NumFields() == 0 && fn.Body != nil {
			helpers = append(helpers, appspec.AppSpecNamedStub{Name: helperStubName(fn, file.Comments)})
		}
	}
	return stubs, stubComments, helpers, nil
}

func recordHookStubComment(fn *ast.FuncDecl, dst map[string]string) {
	if fn.Doc == nil {
		return
	}
	for _, c := range fn.Doc.List {
		if m := packHookStubComment.FindStringSubmatch(c.Text); m != nil && m[1] == fn.Name.Name {
			dst[fn.Name.Name] = c.Text
		}
	}
}

func helperStubName(fn *ast.FuncDecl, comments []*ast.CommentGroup) string {
	name := packStubName(fn.Name.Name)
	for _, cg := range comments {
		if cg.Pos() < fn.Body.Lbrace || cg.End() > fn.Body.Rbrace {
			continue
		}
		if m := packHelperStubComment.FindStringSubmatch(cg.List[0].Text); m != nil {
			if s, err := strconv.Unquote(m[1]); err == nil && appspec.ToCamelCase(s) == fn.Name.Name {
				name = s
			}
		}
	}
	return name
}

func readAppWiring(appPath string, stubs map[string]*ast.FuncDecl, bp *appspec.AppSpec) {
	appFile, err := packParsePhrases(token.NewFileSet(), appPath)
	if err != nil {
		return
	}
	ast.Inspect(appFile, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			return true
		}
		switch appspec.AstSelLast(call.Fun) {
		case "Use":
			if name, ok := middlewareStubName(call.Args[0], stubs); ok {
				bp.Middleware = append(bp.Middleware, appspec.AppSpecNamedStub{Name: name})
			}
		case "RegisterPlugin":
			if name, ok := pluginStubName(call.Args[0], stubs); ok {
				bp.Plugins = append(bp.Plugins, appspec.AppSpecNamedStub{Name: name})
			}
		}
		return true
	})
}

func middlewareStubName(arg ast.Expr, stubs map[string]*ast.FuncDecl) (string, bool) {
	id, ok := arg.(*ast.Ident)
	if !ok {
		return "", false
	}
	root, isStub := strings.CutSuffix(id.Name, "Middleware")
	if !isStub || stubs[id.Name] == nil {
		return "", false
	}
	return packStubName(root), true
}

func pluginStubName(arg ast.Expr, stubs map[string]*ast.FuncDecl) (string, bool) {
	arg = ast.Unparen(arg)
	if ptr, ok := arg.(*ast.UnaryExpr); ok && ptr.Op == token.AND {
		arg = ast.Unparen(ptr.X)
	}
	lit, ok := arg.(*ast.CompositeLit)
	if !ok {
		return "", false
	}
	typ := appspec.AstSelLast(stripTypeArgs(lit.Type))
	root, isStub := strings.CutSuffix(typ, "Plugin")
	if !isStub || stubs[typ+".Init"] == nil {
		return "", false
	}
	if s := singleReturnString(stubs[typ+".Name"]); s != "" {
		return s, true
	}
	return packStubName(root), true
}

func stripTypeArgs(e ast.Expr) ast.Expr {
	switch inst := e.(type) {
	case *ast.IndexExpr:
		return inst.X
	case *ast.IndexListExpr:
		return inst.X
	}
	return e
}

func singleReturnString(fn *ast.FuncDecl) string {
	if fn == nil || len(fn.Body.List) != 1 {
		return ""
	}
	if ret, ok := fn.Body.List[0].(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
		return appspec.AstString(ret.Results[0])
	}
	return ""
}

func readMainHooks(mainPath string, stubs map[string]*ast.FuncDecl, stubComments map[string]string, bp *appspec.AppSpec) {
	mainFile, err := packParsePhrases(token.NewFileSet(), mainPath)
	if err != nil {
		return
	}
	lifecycles := map[string]string{}
	for when, expr := range appspec.AppSpecHookTypes {
		lifecycles[strings.TrimPrefix(expr, "framework.")] = when
	}
	seen := map[string]bool{}
	ast.Inspect(mainFile, func(n ast.Node) bool {
		if hook, ok := parseHookRegistration(n, lifecycles, stubs, stubComments, seen); ok {
			bp.Hooks = append(bp.Hooks, hook)
		}
		return true
	})
}

func parseHookRegistration(n ast.Node, lifecycles map[string]string, stubs map[string]*ast.FuncDecl, stubComments map[string]string, seen map[string]bool) (appspec.AppSpecHook, bool) {
	call, ok := n.(*ast.CallExpr)
	if !ok || appspec.AstSelLast(call.Fun) != "RegisterHook" || len(call.Args) != 2 {
		return appspec.AppSpecHook{}, false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return appspec.AppSpecHook{}, false
	}
	reg, ok := sel.X.(*ast.CallExpr)
	if !ok || appspec.AstSelLast(reg.Fun) != "HookRegistry" || len(reg.Args) != 1 {
		return appspec.AppSpecHook{}, false
	}
	handler, ok := call.Args[1].(*ast.Ident)
	when, known := lifecycles[appspec.AstSelLast(call.Args[0])]
	if !ok || !known || stubs[handler.Name] == nil || seen[handler.Name] {
		return appspec.AppSpecHook{}, false
	}
	seen[handler.Name] = true
	hook := appspec.AppSpecHook{ID: handler.Name, Entity: appspec.AstString(reg.Args[0]), When: when, Handler: handler.Name}
	if m := packHookStubComment.FindStringSubmatch(stubComments[handler.Name]); m != nil {
		if id, err := strconv.Unquote(m[2]); err == nil {
			hook.ID = id
		}
		hook.Description = m[3]
	}
	return hook, true
}

func packReadSeed(dir string, entities map[string]framework.EntityDeclaration) ([]appspec.AppSpecSeedEntity, error) {
	path := filepath.Join(dir, "stubs.go")
	file, err := packParsePhrases(token.NewFileSet(), path)
	if os.IsNotExist(err) || errors.Is(err, appgen.ErrNonRegularSource) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	lit, ok := returnValue(file, "seedData").(*ast.CompositeLit)
	if !ok {
		return nil, nil
	}
	var out []appspec.AppSpecSeedEntity
	for _, el := range lit.Elts {
		sv := appspec.FieldVals(el)
		se := appspec.AppSpecSeedEntity{Entity: appspec.AstString(sv["Entity"])}
		count, _ := appspec.AstInt(sv["Count"])
		authored, _ := appspec.AstInt(sv["Authored"])
		weights := packReadSeedWeights(sv["Weights"])
		var rows []map[string]any
		if rowsLit, ok := sv["Rows"].(*ast.CompositeLit); ok {
			for _, rowEl := range rowsLit.Elts {
				if m, ok := appspec.AstAny(rowEl).(map[string]any); ok {
					rows = append(rows, m)
				}
			}
		}
		se.Rows, se.Count, se.Weights = packSeedRecipeOrRows(se.Entity, rows, count, authored, weights, entities)
		out = append(out, se)
	}
	return out, nil
}

func packSeedRecipeOrRows(entity string, rows []map[string]any, count, authored int, weights map[string]map[string]int, entities map[string]framework.EntityDeclaration) ([]map[string]any, int, map[string]map[string]int) {
	if count <= 0 || authored < 0 || authored > len(rows) || authored+count != len(rows) {
		return rows, 0, nil
	}
	decl, known := entities[entity]
	if !known {
		return rows, 0, nil
	}
	want := appspec.AppSpecGenerateSeedRows(decl, count, weights)
	for i, w := range want {
		if !packSeedRowEqual(w, rows[authored+i]) {
			return rows, 0, nil
		}
	}
	return rows[:authored], count, weights
}

func packSeedRowEqual(want, got map[string]any) bool {
	if len(want) != len(got) {
		return false
	}
	for k, v := range want {
		have, ok := got[k]
		if !ok || fmt.Sprint(v) != fmt.Sprint(normalizeSeedNumber(have)) {
			return false
		}
	}
	return true
}

func normalizeSeedNumber(v any) any {
	switch n := v.(type) {
	case int64:
		return int(n)
	case float64:
		if n == float64(int64(n)) {
			return int64(n)
		}
	}
	return v
}

func packReadSeedWeights(e ast.Expr) map[string]map[string]int {
	lit, ok := e.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	out := map[string]map[string]int{}
	for _, colEl := range lit.Elts {
		kv, ok := colEl.(*ast.KeyValueExpr)
		if !ok {
			return nil
		}
		col := appspec.AstString(kv.Key)
		valsLit, ok := kv.Value.(*ast.CompositeLit)
		if !ok {
			return nil
		}
		vals := map[string]int{}
		for _, valEl := range valsLit.Elts {
			vkv, ok := valEl.(*ast.KeyValueExpr)
			if !ok {
				return nil
			}
			w, ok := appspec.AstInt(vkv.Value)
			if !ok {
				return nil
			}
			vals[appspec.AstString(vkv.Key)] = w
		}
		out[col] = vals
	}
	return out
}

func packReadNav(dir string) ([]appspec.AppSpecNavItem, error) {
	path, fset := filepath.Join(dir, "app.go"), token.NewFileSet()
	file, err := packParsePhrases(fset, path)
	if os.IsNotExist(err) || errors.Is(err, appgen.ErrNonRegularSource) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	cfg, ok := returnValue(file, "sidebarConfig").(*ast.CompositeLit)
	if !ok {
		return nil, nil
	}
	if err := navRolesSetLater(appgen.FuncBody(file, "sidebarConfig")); err != nil {
		return nil, appgen.ReadError(fset, "app.go", err)
	}
	items, err := packNavItems(appspec.FieldVals(cfg)["Items"])
	if err != nil {
		return nil, appgen.ReadError(fset, "app.go", err)
	}
	return items, nil
}

func packNavItems(e ast.Expr) ([]appspec.AppSpecNavItem, error) {
	itemsLit, ok := e.(*ast.CompositeLit)
	if !ok {
		return nil, nil
	}
	var out []appspec.AppSpecNavItem
	for _, el := range itemsLit.Elts {
		iv := appspec.FieldVals(el)
		if lit, ok := el.(*ast.CompositeLit); !ok || len(iv) != len(lit.Elts) {
			return nil, appspec.Unreadable("nav", "Items", el, "pack reads only an inline item with named fields here")
		}
		item := appspec.AppSpecNavItem{
			Label: appspec.AstString(iv["Label"]),
			Href:  appspec.AstString(iv["Href"]),
			Icon:  packIconName(iv["Icon"]),
		}
		var err error
		if item.Role, err = navRole(fmt.Sprintf("nav item %q", item.Label), iv["Roles"]); err != nil {
			return nil, err
		}
		if item.Items, err = packNavItems(iv["Children"]); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func navRole(subject string, value ast.Expr) (string, error) {
	if err := appspec.CheckLiteral[[]string](subject, "Roles", value); err != nil {
		return "", err
	}
	switch roles := appspec.AstStringSlice(value); len(roles) {
	case 0:
		return "", nil
	case 1:
		return roles[0], nil
	}
	return "", appspec.Unreadable(subject, "Roles", value, "the app spec holds one role per nav item")
}

func navRolesSetLater(body []ast.Stmt) error {
	var found error
	ast.Inspect(&ast.BlockStmt{List: body}, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok {
			return found == nil
		}
		for _, lhs := range assign.Lhs {
			if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "Roles" {
				found = appspec.Unreadable("nav", "Roles", lhs, "pack reads only the item's literal, and this is set after it; set it in the literal")
			}
		}
		return found == nil
	})
	return found
}

func packOutputDir(mainFile *ast.File, module string) string {
	if module == "" {
		return ""
	}
	for _, imp := range mainFile.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		rest, ok := strings.CutPrefix(p, module+"/")
		if !ok {
			continue
		}
		if dir, ok := strings.CutSuffix(rest, "/entities"); ok {
			return dir
		}
	}
	return ""
}

func packIconName(e ast.Expr) string {
	call, ok := e.(*ast.CallExpr)
	if !ok || appspec.AstSelLast(call.Fun) != "Icon" || len(call.Args) == 0 {
		return ""
	}
	return appspec.AstString(call.Args[0])
}

func packReadApp(dir string) (appspec.AppSpecApp, error) {
	appPath := filepath.Join(dir, "app.go")
	fset := token.NewFileSet()
	appFile, err := packParsePhrases(fset, appPath)
	if err != nil {
		return appspec.AppSpecApp{APIPrefix: "api"}, fmt.Errorf("parse %s: %w", appPath, err)
	}
	mainFile, err := packParsePhrases(fset, filepath.Join(dir, "main.go"))
	if err != nil {
		mainFile = nil
	}
	if err := unreadableAppSetting(fset, appFile, mainFile); err != nil {
		return appspec.AppSpecApp{APIPrefix: "api"}, err
	}
	app := appspec.ReadGeneratedApp(appFile, mainFile)
	app.Theme, app.ThemeDark = packReadTheme(appFile)
	if mainFile != nil {
		app.OutputDir = packOutputDir(mainFile, app.Module)
	}

	env, err := packReadDotEnv(filepath.Join(dir, ".env"))
	if err != nil {
		return appspec.AppSpecApp{APIPrefix: "api"}, err
	}
	if v := env["JWT_SECRET"]; v != "" {
		app.Auth.JWTSecret = v
	}
	if v := env["DATABASE_URL"]; v != "" {
		app.DBURL = v
	}
	if v := env["ADMIN_SEED_PASSWORD"]; v != "" {
		app.Admin.SeedPassword = v
	}
	return app, nil
}

func unreadableAppSetting(fset *token.FileSet, appFile, mainFile *ast.File) error {
	if err := appspec.UnreadableAppSetting(appFile); err != nil {
		return appgen.ReadError(fset, "app.go", err)
	}
	if mainFile == nil {
		return nil
	}
	if err := appspec.UnreadableAppSetting(mainFile); err != nil {
		return appgen.ReadError(fset, "main.go", err)
	}
	return nil
}

func packReadDotEnv(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return map[string]string{}, nil
		}
		return nil, fmt.Errorf("dotenv: open %s: %w", path, err)
	}
	defer f.Close()
	out, err := dotenv.Parse(f)
	if err != nil {
		return nil, fmt.Errorf("dotenv: parse %s: %w", path, err)
	}
	return out, nil
}

func packReadTheme(file *ast.File) (map[string]string, map[string]string) {
	var light, dark map[string]string
	for _, stmt := range appgen.FuncBody(file, "appTheme") {
		if asn, ok := stmt.(*ast.AssignStmt); ok && len(asn.Lhs) == 1 && len(asn.Rhs) == 1 {
			applyThemeAssign(asn, &light, &dark)
		}
	}
	return light, dark
}

func applyThemeAssign(asn *ast.AssignStmt, light, dark *map[string]string) {
	if ix, ok := asn.Lhs[0].(*ast.IndexExpr); ok {
		p := selectorPath(ix.X)
		lit, isLit := asn.Rhs[0].(*ast.BasicLit)
		key := appspec.AstString(ix.Index)
		if len(p) == 2 && p[1] == "DarkColors" && isLit && lit.Kind == token.STRING && key != "" {
			setThemeKey(dark, key, appspec.AstString(lit))
		}
		return
	}
	path := selectorPath(asn.Lhs[0])
	switch {
	case len(path) == 4 && path[1] == "Colors" && path[3] == "Value":
		setThemeKey(light, toKebabCase(path[2]), appspec.AstString(asn.Rhs[0]))
	case len(path) == 4 && path[1] == "Fonts" && path[3] == "Value":
		setThemeKey(light, "font_"+strings.ToLower(path[2]), firstFontFamily(appspec.AstString(asn.Rhs[0])))
	case len(path) == 2 && path[1] == "DarkColors":
		if m, ok := appspec.AstAny(asn.Rhs[0]).(map[string]any); ok {
			*dark = stringValuesOf(m)
		}
	}
}

func setThemeKey(dst *map[string]string, k, v string) {
	if *dst == nil {
		*dst = map[string]string{}
	}
	(*dst)[k] = v
}

func stringValuesOf(m map[string]any) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out
}

func selectorPath(e ast.Expr) []string {
	switch t := e.(type) {
	case *ast.Ident:
		return []string{t.Name}
	case *ast.SelectorExpr:
		return append(selectorPath(t.X), t.Sel.Name)
	}
	return nil
}

func firstFontFamily(stack string) string {
	first := stack
	if i := strings.IndexByte(stack, ','); i >= 0 {
		first = stack[:i]
	}
	first = strings.TrimSpace(first)
	first = strings.Trim(first, "'\"")
	return first
}
