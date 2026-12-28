package appspec

import (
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
