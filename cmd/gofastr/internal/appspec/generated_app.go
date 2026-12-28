package appspec

import (
	"cmp"
	"go/ast"
	"go/token"
)

// DevBaseURL is the origin a generated app falls back to when its spec sets no app.base_url.
const DevBaseURL = "http://localhost:8080"

// ReadGeneratedApp reads the app settings the generator writes into a generated app.go and main.go (mainFile may be nil).
func ReadGeneratedApp(appFile, mainFile *ast.File) AppSpecApp {
	consts := readFileStringConsts(appFile)
	app := AppSpecApp{
		APIPrefix: "api", Name: consts["appName"], Module: consts["appModule"],
		DBDriver: consts["dbDriver"], DBURL: consts["dbURL"], StaticDir: consts["staticDir"],
	}
	if v, ok := consts["apiPrefix"]; ok {
		app.APIPrefix = CleanAPIPrefix(v)
	}
	readAppFileConfig(appFile, &app)
	if mainFile != nil {
		readMainFileConfig(mainFile, &app)
	}
	return app
}

type accessCheck func(subject, key string, value ast.Expr) error

// accessSettings are the config keys that limit who gets in or what is shown.
var accessSettings = map[string]map[string]accessCheck{
	"AuthConfig": {"InviteOnly": unheldSetting, "DefaultRoles": unheldSetting},
	"AppConfig":  {"NoLLMMD": CheckLiteral[bool]},
	"admin.Config": {
		"AdminRole": CheckLiteral[string], "Authorize": unheldSetting, "Entities": unheldSetting, "AllEntities": onlyTrue,
	},
}

const limitNotInSpec = "the app spec has no equivalent, so an app generated from it would run without this limit"

func unheldSetting(subject, key string, value ast.Expr) error {
	if packZeroLiteral(value) {
		return nil
	}
	return Unreadable(subject, key, value, limitNotInSpec)
}

func onlyTrue(subject, key string, value ast.Expr) error {
	if AstBool(value) {
		return nil
	}
	return Unreadable(subject, key, value, limitNotInSpec)
}

// UnreadableAppSetting returns an UnreadableError for a setting in a generated app.go or main.go that limits access and
// that ReadGeneratedApp would misread or drop.
func UnreadableAppSetting(file *ast.File) error {
	var found error
	configOf := map[string]string{}
	ast.Inspect(file, func(n ast.Node) bool {
		switch t := n.(type) {
		case *ast.CompositeLit:
			found = cmp.Or(found, unreadableConfig(t))
		case *ast.AssignStmt:
			found = cmp.Or(found, accessSetLater(t, configOf))
		case *ast.IfStmt:
			found = cmp.Or(found, conditionalDisclosure(t.Body), conditionalDisclosure(t.Else))
		case *ast.CaseClause:
			found = cmp.Or(found, conditionalDisclosure(t))
		}
		return found == nil
	})
	return found
}

func accessConfigName(e ast.Expr) string {
	lit, ok := unwrapPtr(e).(*ast.CompositeLit)
	if !ok {
		return ""
	}
	name := AstSelLast(lit.Type)
	if name == "Config" {
		if FieldVals(lit)["PathPrefix"] == nil {
			return ""
		}
		name = AstSelPkg(lit.Type) + "." + name
	}
	if accessSettings[name] == nil {
		return ""
	}
	return name
}

func unreadableConfig(lit *ast.CompositeLit) error {
	name := accessConfigName(lit)
	for _, el := range lit.Elts {
		kv, ok := el.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if check := accessSettings[name][AstSelLast(kv.Key)]; check != nil {
			if err := check(name, AstSelLast(kv.Key), kv.Value); err != nil {
				return err
			}
		}
	}
	return nil
}

func accessSetLater(assign *ast.AssignStmt, configOf map[string]string) error {
	for i, lhs := range assign.Lhs {
		if id, ok := lhs.(*ast.Ident); ok && len(assign.Rhs) == len(assign.Lhs) {
			configOf[id.Name] = accessConfigName(assign.Rhs[i])
		}
		name, key := configOf[AstSelPkg(lhs)], AstSelLast(lhs)
		if accessSettings[name][key] != nil {
			return Unreadable(name, key, lhs, "pack reads only the config literal, and this is set after it; set it in the literal")
		}
	}
	return nil
}

func conditionalDisclosure(branch ast.Node) error {
	var found error
	if branch == nil {
		return nil
	}
	ast.Inspect(branch, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && found == nil {
			if option := AstSelLast(call.Fun); option == "WithPublicOpenAPI" || option == "WithPublicLLMMD" {
				found = Unreadable("app option", option, call, "the app sets it only under a condition, and the app spec can only set it for every run")
			}
		}
		return found == nil
	})
	return found
}

func readFileStringConsts(file *ast.File) map[string]string {
	consts := map[string]string{}
	for _, d := range file.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, spec := range gd.Specs {
			if vs, ok := spec.(*ast.ValueSpec); ok && len(vs.Names) == 1 && len(vs.Values) == 1 {
				consts[vs.Names[0].Name] = AstString(vs.Values[0])
			}
		}
	}
	return consts
}

func readAppFileConfig(appFile *ast.File, app *AppSpecApp) {
	ast.Inspect(appFile, func(n ast.Node) bool {
		switch t := n.(type) {
		case *ast.CompositeLit:
			if AstSelLast(t.Type) == "AuthConfig" {
				av := FieldVals(t)
				app.Auth = AppSpecAuth{Enabled: true, DevMode: AstBool(av["DevMode"]), BasePath: AstString(av["BasePath"]), JWTSecret: AstString(av["JWTSecret"])}
			}
		case *ast.CallExpr:
			readAppCallConfig(t, app)
		}
		return true
	})
}

func readAppCallConfig(t *ast.CallExpr, app *AppSpecApp) {
	switch AstSelLast(t.Fun) {
	case "HashPassword":
		if len(t.Args) == 1 {
			app.Admin.SeedPassword = AstString(t.Args[0])
		}
	case "CreateUser":
		if len(t.Args) >= 2 {
			app.Admin.SeedEmail = AstString(t.Args[1])
		}
	}
}

func readMainFileConfig(mainFile *ast.File, app *AppSpecApp) {
	ast.Inspect(mainFile, func(n ast.Node) bool {
		switch t := n.(type) {
		case *ast.CompositeLit:
			readMainCompositeConfig(t, app)
		case *ast.CallExpr:
			readMainCallConfig(t, app)
		}
		return true
	})
}

func readMainCompositeConfig(t *ast.CompositeLit, app *AppSpecApp) {
	cv := FieldVals(t)
	switch AstSelLast(t.Type) {
	case "AppConfig":
		if value, ok := cv["NoLLMMD"]; ok {
			v := !AstBool(value)
			app.EntityLLMMD = &v
		}
	case "Config":
		if _, ok := cv["PathPrefix"]; !ok || AstSelPkg(t.Type) != "admin" {
			return
		}
		app.Admin.Enabled, app.Admin.LoginPath = true, AstString(cv["LoginPath"])
		app.Admin.Path, app.Admin.Role = AstString(cv["PathPrefix"]), AstString(cv["AdminRole"])
		if app.Admin.Path == "/admin" {
			app.Admin.Path = ""
		}
		if app.Admin.Role == "admin" {
			app.Admin.Role = ""
		}
	case "PWAConfig":
		app.PWA = AppSpecPWA{
			Enabled: true, Name: AstString(cv["Name"]), ShortName: AstString(cv["ShortName"]),
			Description: AstString(cv["Description"]), StartURL: AstString(cv["StartURL"]), Scope: AstString(cv["Scope"]),
			Display: pwaDisplayNames[AstSelLast(cv["Display"])], ThemeColor: AstString(cv["ThemeColor"]), BackgroundColor: AstString(cv["BackgroundColor"]),
		}
	}
}

func readMainCallConfig(t *ast.CallExpr, app *AppSpecApp) {
	switch AstSelLast(t.Fun) {
	case "WithPublicOpenAPI":
		app.PublicOpenAPI = true
	case "WithDescription":
		if len(t.Args) == 1 {
			app.Description = AstString(t.Args[0])
		}
	case "getEnv":
		if len(t.Args) == 2 && AstString(t.Args[0]) == "APP_BASE_URL" {
			app.BaseURL = AstString(t.Args[1])
		}
	case "WithPublicLLMMD":
		app.LLMMD = true
	case "WithLocalePrefixes":
		app.LocalePrefixes = true
	}
}

var pwaDisplayNames = map[string]string{
	"PWADisplayStandalone": "standalone", "PWADisplayFullscreen": "fullscreen",
	"PWADisplayMinimalUI": "minimal-ui", "PWADisplayBrowser": "browser",
}

// AstSelPkg is the package qualifier of a selector expression, or "".
func AstSelPkg(e ast.Expr) string {
	if sel, ok := e.(*ast.SelectorExpr); ok {
		if id, ok := sel.X.(*ast.Ident); ok {
			return id.Name
		}
	}
	return ""
}

// AstSelLast is the trailing identifier of a selector or ident expression.
func AstSelLast(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.SelectorExpr:
		return t.Sel.Name
	case *ast.Ident:
		return t.Name
	}
	return ""
}
