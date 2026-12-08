package appgen

import (
	"encoding/json"
	"fmt"
	"go/scanner"
	"go/token"
	"net/url"
	"slices"
	"sort"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/markdown"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func RenderAppSpecScreens(bp appspec.AppSpec) string {
	entityMap := make(map[string]framework.EntityDeclaration, len(bp.Entities))
	for _, decl := range bp.Entities {
		entityMap[decl.Name] = decl
	}
	apiBase := bp.RouteApp().APIBase()
	var sb strings.Builder
	sb.WriteString("package main\n\n")
	bp.SetPhraseCollector(appSpecScreenPhrases(bp.PhraseApp(), "screens", "screens"))
	var bodies strings.Builder
	for _, screen := range bp.Screens {
		bodies.WriteString(appSpecScreenBody(bp, screen, entityMap, apiBase, false))
	}
	needs := appSpecScreenImports(bp)
	needs.readCode(bodies.String(), bp.PhraseCollector())
	writeScreenImportBlock(&sb, needs, false, true)
	sb.WriteString(bp.PhraseCollector().Block())
	if needs.node {
		sb.WriteString("type nodeComponent struct { node uinode.Node }\n\n")
		sb.WriteString("func (c nodeComponent) Render() render.HTML { return noderender.RenderTrustedNode(c.node) }\n\n")
	}
	sb.WriteString(bodies.String())
	return sb.String()
}

// AppSpecScreenStackOpen is the call that opens the ui.Stack a screen's
// blocks sit in.
const AppSpecScreenStackOpen = "ui.Stack(ui.StackConfig{Gap: ui.GapXL},"

func emitsHTMLRef(code string) bool { return emitsPkgRef(code, "html") }

func emitsPkgRef(code, pkg string) bool {
	type tokLit struct {
		tok token.Token
		lit string
	}
	fset := token.NewFileSet()
	var sc scanner.Scanner
	sc.Init(fset.AddFile("", fset.Base(), len(code)), []byte(code), nil, 0)
	var last [3]tokLit
	for {
		_, tok, lit := sc.Scan()
		if tok == token.EOF {
			return false
		}
		if last[0].tok != token.PERIOD && last[1].tok == token.IDENT && last[1].lit == pkg &&
			last[2].tok == token.PERIOD && tok == token.IDENT && lit[0] >= 'A' && lit[0] <= 'Z' {
			return true
		}
		last = [3]tokLit{last[1], last[2], {tok, lit}}
	}
}

func writeScreenImportBlock(sb *strings.Builder, needs screenImportNeeds, withMount, hasScreens bool) {
	sb.WriteString("import (\n")
	if hasScreens {
		sb.WriteString("\t\"context\"\n")
		if needs.url {
			sb.WriteString("\t\"net/url\"\n")
		}
		sb.WriteString("\n")
	}
	if withMount {
		sb.WriteString("\t\"database/sql\"\n")
	}
	sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/core-ui/app\"\n")
	if hasScreens {
		sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/core-ui/component\"\n")
	}
	if hasScreens && needs.island {
		sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/core-ui/island\"\n")
	}
	if hasScreens && needs.html {
		sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/core-ui/html\"\n")
	}
	if hasScreens && needs.interactive {
		sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/core-ui/interactive\"\n")
	}
	if hasScreens && needs.handler {
		sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/core/handler\"\n")
	}
	if hasScreens && needs.i18n {
		sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/core/i18n\"\n")
	}
	if hasScreens {
		sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/core/render\"\n")
	}
	if hasScreens && needs.ui {
		sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/framework/ui\"\n")
	}
	if hasScreens && needs.i18nui {
		sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/framework/i18nui\"\n")
	}
	if hasScreens && needs.headless {
		sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/framework/headless\"\n")
	}
	if hasScreens && needs.uihost {
		sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/framework/uihost\"\n")
	}
	if hasScreens && needs.node {
		sb.WriteString("\tnoderender \"github.com/DonaldMurillo/gofastr/core-ui/noderender\"\n")
		sb.WriteString("\tuinode \"github.com/DonaldMurillo/gofastr/core-ui/node\"\n")
	}
	if withMount || needs.framework {
		sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/framework\"\n")
	}
	sb.WriteString(")\n\n")
}

func appSpecScreenBody(bp appspec.AppSpec, screen appspec.AppSpecScreen, entityMap map[string]framework.EntityDeclaration, apiBase string, starter bool) string {
	var sb strings.Builder
	typeName := appspec.ToCamelCase(screen.Name) + "Screen"
	hasActions := screenHasActions(screen, entityMap, apiBase)
	writeScreenType(&sb, bp, screen, typeName)
	sb.WriteString(fmt.Sprintf("func (s *%s) ScreenTitle(ctx context.Context) string { return %s }\n", typeName, appSpecTx(bp, screen.TitleOrName())))
	writeScreenSEO(&sb, bp, screen, typeName, starter)
	typeConst, _ := appspec.ScreenTypeConst(screen.Type)
	sb.WriteString(fmt.Sprintf("func (s *%s) ScreenType() app.ScreenType { return %s }\n", typeName, typeConst))
	if hasActions {
		writeScreenActions(&sb, screen, entityMap, apiBase, typeName)
	}
	sb.WriteString("\n")
	sb.WriteString(fmt.Sprintf("func (s *%s) RenderCtx(ctx context.Context) render.HTML {\n", typeName))
	divCfg := "html.DivConfig{}"
	if hasActions {
		divCfg = "html.DivConfig{ExtraAttrs: html.Attrs{\"data-component\": s.ComponentID()}}"
	}
	if len(screen.Body) == 0 {
		sb.WriteString(fmt.Sprintf("\treturn html.Div(%s, html.Heading(html.HeadingConfig{Level: 1}, render.Text(%s)))\n", divCfg, appSpecTx(bp, screen.TitleOrName())))
	} else {
		closer := "\t)\n"
		if hasActions {
			sb.WriteString(fmt.Sprintf("\treturn html.Div(%s, %s\n", divCfg, AppSpecScreenStackOpen))
			closer = "\t))\n"
		} else {
			sb.WriteString(fmt.Sprintf("\treturn %s\n", AppSpecScreenStackOpen))
		}
		if !AppSpecScreenDrawsH1(screen.Body) {
			sb.WriteString(fmt.Sprintf("\t\tui.PageHeader(ui.PageHeaderConfig{Title: %s}),\n", appSpecTx(bp, screen.TitleOrName())))
		}
		for i, block := range screen.Body {
			var expr string
			switch {
			case appspec.IsEntityListBlock(block):
				expr = appSpecEntityListExpr(bp, screen, block)
			case appspec.IsEntityDetailBlock(block):
				expr = appSpecDetailExpr(bp, screen, block)
			case appspec.IsEntityCreateBlock(block):
				expr = appSpecCreateExpr(bp, block)
			default:
				expr = renderAppSpecBlockForScreen(bp, screen, block, []int{i}, entityMap, apiBase)
			}
			sb.WriteString("\t\t" + expr + ",\n")
		}
		sb.WriteString(closer)
	}
	sb.WriteString("}\n\n")
	return sb.String()
}

func writeScreenType(sb *strings.Builder, bp appspec.AppSpec, screen appspec.AppSpecScreen, typeName string) {
	if screenRecordBase(bp, screen) != "" {
		sb.WriteString(fmt.Sprintf("type %s struct {\n\tcomponent.ContextOnly\n\tid, base string\n}\n\n", typeName))
		sb.WriteString(screenSetParams(bp, screen, typeName))
	} else if screenNeedsParams(screen) {
		sb.WriteString(fmt.Sprintf("type %s struct{ component.ContextOnly; id string }\n\n", typeName))
		sb.WriteString(screenSetParams(bp, screen, typeName))
	} else {
		sb.WriteString(fmt.Sprintf("type %s struct{ component.ContextOnly }\n\n", typeName))
	}
}

func writeScreenSEO(sb *strings.Builder, bp appspec.AppSpec, screen appspec.AppSpecScreen, typeName string, starter bool) {
	if screen.Description != "" {
		sb.WriteString(fmt.Sprintf("func (s *%s) ScreenDescription(ctx context.Context) string { return %s }\n", typeName, appSpecTx(bp, screen.Description)))
		return
	}
	hint := "set description in the app spec or replace with real copy"
	if starter {
		hint = "replace with real copy"
	}
	sb.WriteString(fmt.Sprintf("func (s *%s) ScreenSEO(ctx context.Context) uihost.SEO { return uihost.SEO{} } // deliberate SEO opt-out: %s\n", typeName, hint))
}

func writeScreenActions(sb *strings.Builder, screen appspec.AppSpecScreen, entityMap map[string]framework.EntityDeclaration, apiBase, typeName string) {
	sb.WriteString(fmt.Sprintf("func (s *%s) ComponentID() string { return %q }\n", typeName, screenActionComponentID(screen)))
	sb.WriteString(fmt.Sprintf("func (s *%s) Actions() {\n", typeName))
	for _, action := range screenActions(screen, entityMap, apiBase) {
		sb.WriteString(fmt.Sprintf("\tcomponent.On(%q, func(ctx *component.ComponentContext) { _ = ctx }, component.WithClientJS(%q))\n", appSpecActionName(action), action.ClientJS))
	}
	sb.WriteString("}\n")
}

const appSpecScreensRegisterGo = `package main

import (
	"database/sql"
	"net/http"
	"sort"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func invalidateScreensOnWrite(fwApp *framework.App, api string, paths ...string) {
	fwApp.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
				if r.URL.Path == api || strings.HasPrefix(r.URL.Path, api+"/") {
					ui.InvalidateScreens(w, paths...)
				}
			}
			next.ServeHTTP(w, r)
		})
	})
}

// screenRegistrar pairs a screen's mount func with its declaration order.
// Each screen file appends one or more screenRegistrars in init();
// mountGenerated runs them in declaration order, so the package behaves
// identically regardless of the lexical order Go runs each file's init()
// in. The order field is also how gofastr pack recovers the app spec's
// authored screen order from source.
type screenRegistrar struct {
	order int
	fn    func(fwApp *framework.App, site *app.App, db *sql.DB)
}

var screenRegistrars []screenRegistrar

// mountGenerated mounts every generated screen with site, in declaration
// order. This file never holds a screen or entity name: add a screen by
// dropping in a new screen_<name>.go that appends to screenRegistrars in
// init(). Entity screens render through the appUI builders, so the wiring
// screen_<entity>_crud.go files, never here.
func mountGenerated(fwApp *framework.App, site *app.App, db *sql.DB) {
	sort.SliceStable(screenRegistrars, func(i, j int) bool {
		return screenRegistrars[i].order < screenRegistrars[j].order
	})
	for _, r := range screenRegistrars {
		r.fn(fwApp, site, db)
	}
}
`

const appSpecAdminRegisterGo = `package main

import "github.com/DonaldMurillo/gofastr/battery/admin"

// adminBatteryConfigurators mutates the admin battery config in main.go
// before admin.New is called. Append from a new file's init() to wire
// RBAC handles additively: no edits to generated files. The package-level
// rolePolicy and authMgr handles (in app.go) are how a new file reaches them:
//
//	// admin_rbac.go (your file, additive)
//	func init() {
//	    adminBatteryConfigurators = append(adminBatteryConfigurators, func(c *admin.Config) {
//	        c.Policy = rolePolicy
//	        c.Auth = authMgr
//	        // c.GrantStore = … (build with framework.NewGrantStore(db, rolePolicy))
//	    })
//	}
var adminBatteryConfigurators []func(*admin.Config)

// applyAdminBatteryConfigurators applies every registered mutator to cfg, in
// registration order. Called by main.go after RegisterGenerated (so the
// handles exist) and before admin.New (so mutations take effect).
func applyAdminBatteryConfigurators(cfg *admin.Config) {
	for _, c := range adminBatteryConfigurators {
		c(cfg)
	}
}
`

const appSpecScreenSharedGo = `package main

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	noderender "github.com/DonaldMurillo/gofastr/core-ui/noderender"
	uinode "github.com/DonaldMurillo/gofastr/core-ui/node"
)

// nodeComponent adapts a raw uinode.Node so it renders as a component.
// Shared by every screen that mounts a node tree inside an island/widget.
type nodeComponent struct{ node uinode.Node }

func (c nodeComponent) Render() render.HTML { return noderender.RenderTrustedNode(c.node) }
`

func appSpecScreenLayoutExpr(screen appspec.AppSpecScreen, bp appspec.AppSpec) string {
	if screen.Layout == "marketing" {
		return "marketingLayout"
	}
	hasAppLayout := len(bp.Nav) > 0
	if shell, ok := bp.ProjectShell(); ok {
		hasAppLayout = shell.AppLayout
	}
	if hasAppLayout {
		return "appLayout"
	}
	return "nil"
}

func appSpecGuestHome(bp appspec.AppSpec) (bool, string) {
	if shell, ok := bp.ProjectShell(); ok {
		if shell.Home != "" {
			return shell.GuestPolicy, shell.Home
		}
		return shell.GuestPolicy, appspec.AppHome(bp.Screens)
	}
	return bp.App.Auth.Enabled && appSpecHasAuthFormScreen(bp), appspec.AppHome(bp.Screens)
}

// AppSpecScreenMountStmt returns the statement that registers one screen
// on the site.
func AppSpecScreenMountStmt(screen appspec.AppSpecScreen, bp appspec.AppSpec) string {
	route := appSpecScreenPattern(bp, screen)
	typeName := appspec.ToCamelCase(screen.Name) + "Screen"
	layoutExpr := appSpecScreenLayoutExpr(screen, bp)
	guestRedirect, home := appSpecGuestHome(bp)
	withDescription := ""
	if screen.Description != "" {
		withDescription = fmt.Sprintf(".WithDescription(%q)", screen.Description)
	}
	intercept := ""
	for _, b := range appspec.AppSpecBlocksDeep(screen.Body) {
		if !appspec.IsEntityDetailBlock(b) {
			continue
		}
		entity := strings.Trim(b.Entity, "/")
		base := strings.TrimSuffix(strings.TrimRight(screen.Route, "/"), "/{id}")
		if list := appspec.AppSpecEntityListScreen(bp, entity); list != nil && strings.TrimRight(list.Route, "/") == base {
			intercept = fmt.Sprintf("\trecord.Intercept = &app.Intercept{From: %q, As: app.ScreenDrawer}\n", base)
		}
		break
	}
	build := fmt.Sprintf("app.NewScreen(%q, &%s{}).WithTitle(%q)%s", route, typeName, screen.TitleOrName(), withDescription)
	if intercept != "" {
		var policy string
		switch {
		case screen.Access.Auth:
			policy = fmt.Sprintf(".WithPolicy(authPolicy(%q, %q))", appSpecLoginRoute(bp), screen.Access.Role)
		case guestRedirect && screenHasAuthForm(screen):
			policy = fmt.Sprintf(".WithPolicy(guestPolicy(%q))", home)
		}
		return fmt.Sprintf("\trecord := %s%s\n%s\tsite.RegisterScreen(record, %s)", build, policy, intercept, layoutExpr)
	}
	switch {
	case screen.Access.Auth:
		return fmt.Sprintf("\tsite.RegisterScreen(%s.WithPolicy(authPolicy(%q, %q)), %s)", build, appSpecLoginRoute(bp), screen.Access.Role, layoutExpr)
	case guestRedirect && screenHasAuthForm(screen):
		return fmt.Sprintf("\tsite.RegisterScreen(%s.WithPolicy(guestPolicy(%q)), %s)", build, home, layoutExpr)
	default:
		return fmt.Sprintf("\tsite.Register(%q, &%s{}, %s)", route, typeName, layoutExpr)
	}
}

func appSpecScreenFiles(bp appspec.AppSpec, screenOrderOffset int) []GeneratedFile {
	if len(bp.Screens) == 0 {
		return nil
	}
	entityMap := make(map[string]framework.EntityDeclaration, len(bp.Entities))
	for _, d := range bp.Entities {
		entityMap[d.Name] = d
	}
	apiBase := bp.RouteApp().APIBase()
	var files []GeneratedFile
	files = append(files, GeneratedFile{Name: "screens_register.go", Content: appSpecScreensRegisterGo})
	if appSpecScreenImports(bp).node {
		files = append(files, GeneratedFile{Name: "screen_shared.go", Content: appSpecScreenSharedGo})
	}
	screenOrder := make(map[string]int, len(bp.Screens))
	for i, s := range bp.Screens {
		screenOrder[s.Name] = i + screenOrderOffset
	}
	crudByEntity := map[string][]appspec.AppSpecScreen{}
	var crudOrder []string
	var standalone []appspec.AppSpecScreen
	for _, s := range bp.Screens {
		if e, ok := appspec.ScreenEntityRef(s); ok {
			if _, seen := crudByEntity[e]; !seen {
				crudOrder = append(crudOrder, e)
			}
			crudByEntity[e] = append(crudByEntity[e], s)
		} else {
			standalone = append(standalone, s)
		}
	}
	for _, s := range standalone {
		files = append(files, renderAppSpecStandaloneScreenFile(s, bp, entityMap, apiBase, screenOrder[s.Name]))
	}
	for _, e := range crudOrder {
		files = append(files, renderAppSpecCrudFile(e, crudByEntity[e], bp, entityMap, apiBase, screenOrder))
	}
	return files
}

func renderAppSpecStandaloneScreenFile(screen appspec.AppSpecScreen, bp appspec.AppSpec, entityMap map[string]framework.EntityDeclaration, apiBase string, order int) GeneratedFile {
	return renderAppSpecScreenSource(screen, bp, entityMap, apiBase, order, true)
}

func renderAppSpecScreenSource(screen appspec.AppSpecScreen, bp appspec.AppSpec, entityMap map[string]framework.EntityDeclaration, apiBase string, order int, withMount bool) GeneratedFile {
	if !screenGoIdentifiers(screen.Name) {
		return GeneratedFile{Name: appspec.ScreenFileName(screen.Name), Content: "package main\n"}
	}
	var sb strings.Builder
	sb.WriteString("package main\n\n")
	bp.SetPhraseCollector(appSpecScreenPhrases(bp.PhraseApp(), screen.Name, appSpecScreenScope(bp, screen.Name)))
	body := appSpecScreenBody(bp, screen, entityMap, apiBase, !withMount)
	mount := ""
	if withMount {
		mount = appSpecScreenInvalidation(screen, bp) + appSpecSourceChecks(screen) + AppSpecScreenMountStmt(screen, bp)
	}
	needs := appSpecScreensImportNeeds(bp, []appspec.AppSpecScreen{screen}, entityMap, apiBase)
	needs.readCode(body+mount, bp.PhraseCollector())
	writeScreenImportBlock(&sb, needs, withMount, true)
	sb.WriteString(bp.PhraseCollector().Block())
	sb.WriteString(body)
	if !withMount {
		return GeneratedFile{Name: appspec.ScreenFileName(screen.Name), Content: sb.String()}
	}
	mountName := "mount" + appspec.ToCamelCase(screen.Name) + "Screen"
	sb.WriteString(fmt.Sprintf("// %s mounts the %s screen with site.\nfunc %s(fwApp *framework.App, site *app.App, db *sql.DB) {\n%s\n}\n\n", mountName, screen.Name, mountName, mount))
	sb.WriteString(fmt.Sprintf("func init() {\n\tscreenRegistrars = append(screenRegistrars, screenRegistrar{order: %d, fn: %s})\n}\n", order, mountName))
	return GeneratedFile{Name: appspec.ScreenFileName(screen.Name), Content: sb.String()}
}

type appSpecStat struct {
	entity, agg, field, filter, format string
}

func appSpecStatSource(block appspec.AppSpecBlock) (appSpecStat, bool) {
	src, ok := block.Props["source"].(map[string]any)
	if !ok {
		return appSpecStat{}, false
	}
	var st appSpecStat
	st.entity, _ = src["entity"].(string)
	st.agg, _ = src["agg"].(string)
	st.field, _ = src["field"].(string)
	st.filter, _ = src["filter"].(string)
	st.format = appspec.AppSpecProp(block, "format")
	return st, true
}

func appSpecSourceChecks(screen appspec.AppSpecScreen) string {
	var sb strings.Builder
	for _, b := range appspec.AppSpecBlocksDeep(screen.Body) {
		kind := strings.ToLower(strings.TrimSpace(b.Kind))
		var call, name string
		switch kind {
		case "stat_card":
			st, ok := appSpecStatSource(b)
			if !ok {
				continue
			}
			call = fmt.Sprintf("appUI.CheckStat(%q, %q, %q, %q, %q)", st.entity, st.agg, st.field, st.filter, st.format)
			name = appspec.AppSpecBlockName(b, "label", st.entity)
		case "bar_chart", "pie_chart", "line_chart":
			entity, groupBy, ok := appSpecChartSource(b)
			if !ok {
				continue
			}
			call = fmt.Sprintf("appUI.CheckChart(%q, %q)", entity, groupBy)
			name = appspec.AppSpecBlockName(b, "title", entity)
		default:
			continue
		}
		if sb.Len() == 0 {
			sb.WriteString("\t// A stat card or chart whose source could never compute fails the\n")
			sb.WriteString("\t// boot here, naming it, instead of drawing nothing forever.\n")
		}
		prefix := fmt.Sprintf("screen %q %s %q: ", screen.Name, kind, name)
		fmt.Fprintf(&sb, "\tif err := %s; err != nil {\n", call)
		fmt.Fprintf(&sb, "\t\tpanic(%q + err.Error())\n\t}\n", prefix)
	}
	return sb.String()
}

func appSpecChartSource(block appspec.AppSpecBlock) (entity, groupBy string, ok bool) {
	src, ok := block.Props["source"].(map[string]any)
	if !ok {
		return "", "", false
	}
	entity, _ = src["entity"].(string)
	groupBy, _ = src["group_by"].(string)
	return entity, groupBy, true
}

func screenGoIdentifiers(name string) bool {
	typeName := appspec.ToCamelCase(name) + "Screen"
	return project.IsGoIdentifier(typeName) && project.IsGoIdentifier("mount"+typeName)
}

func renderAppSpecCrudFile(entity string, screens []appspec.AppSpecScreen, bp appspec.AppSpec, entityMap map[string]framework.EntityDeclaration, apiBase string, screenOrder map[string]int) GeneratedFile {
	var sb strings.Builder
	sb.WriteString("package main\n\n")
	kept := make([]appspec.AppSpecScreen, 0, len(screens))
	for _, s := range screens {
		if screenGoIdentifiers(s.Name) {
			kept = append(kept, s)
		}
	}
	screens = kept
	bp.SetPhraseCollector(appSpecCrudPhrases(bp.PhraseApp(), entity, appSpecCrudScope(bp, entity)))
	var bodies strings.Builder
	for _, s := range screens {
		bodies.WriteString(appSpecScreenBody(bp, s, entityMap, apiBase, false))
	}
	needs := appSpecScreensImportNeeds(bp, screens, entityMap, apiBase)
	needs.readCode(bodies.String(), bp.PhraseCollector())
	writeScreenImportBlock(&sb, needs, true, len(screens) > 0)
	sb.WriteString(bp.PhraseCollector().Block())
	sb.WriteString(bodies.String())
	ordered := append([]appspec.AppSpecScreen(nil), screens...)
	sort.SliceStable(ordered, func(i, j int) bool { return screenOrder[ordered[i].Name] < screenOrder[ordered[j].Name] })
	var initLines []string
	for _, s := range ordered {
		mountName := "mount" + appspec.ToCamelCase(s.Name) + "Screen"
		sb.WriteString(fmt.Sprintf("func %s(fwApp *framework.App, site *app.App, db *sql.DB) {\n", mountName))
		sb.WriteString(appSpecScreenInvalidation(s, bp))
		sb.WriteString(appSpecSourceChecks(s))
		sb.WriteString(AppSpecScreenMountStmt(s, bp))
		sb.WriteString("\n}\n\n")
		initLines = append(initLines, fmt.Sprintf("\t\tscreenRegistrar{order: %d, fn: %s},", screenOrder[s.Name], mountName))
	}
	sb.WriteString("func init() {\n\tscreenRegistrars = append(screenRegistrars,\n" + strings.Join(initLines, "\n") + "\n\t)\n}\n")
	return GeneratedFile{Name: appspec.ScreenFileName(entity + "_crud"), Content: sb.String()}
}

func screenRecordBase(bp appspec.AppSpec, screen appspec.AppSpecScreen) string {
	if detail, edit := appspec.ScreenNeedsRouteID(screen); !detail && !edit {
		return ""
	}
	segs := strings.Split(strings.Trim(screen.Route, "/"), "/")
	at := -1
	for i, seg := range segs {
		if name, ok := appspec.RouteSegParam(seg); ok && name == appspec.ScreenParamName(screen) {
			at = i
		}
	}
	if at < 0 || at == len(segs)-1 {
		return ""
	}
	if at == 0 {
		return `"/"`
	}
	parts := make([]string, at)
	for i, seg := range segs[:at] {
		if name, ok := appspec.RouteSegParam(seg); ok {
			parts[i] = fmt.Sprintf(`"/" + url.PathEscape(p[%q])`, name)
		} else {
			parts[i] = fmt.Sprintf("%q", "/"+url.PathEscape(seg))
		}
	}
	return strings.Join(parts, " + ")
}

func appSpecScreenPattern(bp appspec.AppSpec, screen appspec.AppSpecScreen) string {
	route := app.CanonicalRoutePattern(screen.Route)
	keys := appspec.ScreenRecordKeys(bp, screen)
	if keys == nil {
		return route
	}
	param := appspec.ScreenParamName(screen)
	segs := strings.Split(route, "/")
	for i, seg := range segs {
		if names := appspec.RouteParamNames(seg); len(names) == 1 && names[0] == param {
			segs[i] = ":" + strings.Join(keys, "/:")
			break
		}
	}
	return strings.Join(segs, "/")
}

func screenSetParams(bp appspec.AppSpec, screen appspec.AppSpecScreen, typeName string) string {
	id := fmt.Sprintf("p[%q]", appspec.ScreenParamName(screen))
	if keys := appspec.ScreenRecordKeys(bp, screen); keys != nil {
		parts := make([]string, len(keys))
		for i, k := range keys {
			parts[i] = fmt.Sprintf("p[%q]", k)
		}
		id = fmt.Sprintf("framework.JoinKey([]string{%s})", strings.Join(parts, ", "))
	}
	if base := screenRecordBase(bp, screen); base != "" {
		return fmt.Sprintf("func (s *%s) SetParams(p map[string]string) {\n\ts.id = %s\n\ts.base = %s\n}\n", typeName, id, base)
	}
	return fmt.Sprintf("func (s *%s) SetParams(p map[string]string) { s.id = %s }\n", typeName, id)
}

func screenNeedsParams(screen appspec.AppSpecScreen) bool {
	return len(appspec.RouteParamNames(screen.Route)) > 0
}

func appSpecDetailExpr(bp appspec.AppSpec, screen appspec.AppSpecScreen, block appspec.AppSpecBlock) string {
	entity := strings.Trim(block.Entity, "/")
	return fmt.Sprintf("appUI.Record(%q, s.id)%s.Delete().Duplicate().RenderCtx(ctx)", entity, recordBaseCall(bp, screen))
}

func recordBaseCall(bp appspec.AppSpec, screen appspec.AppSpecScreen) string {
	if screenRecordBase(bp, screen) == "" {
		return ""
	}
	return ".Base(s.base)"
}

func appSpecEditExpr(bp appspec.AppSpec, screen appspec.AppSpecScreen, block appspec.AppSpecBlock, entityMap map[string]framework.EntityDeclaration) string {
	entity := strings.Trim(block.Entity, "/")
	expr := fmt.Sprintf("appUI.Record(%q, s.id)%s", entity, recordBaseCall(bp, screen))
	if len(block.Fields) > 0 {
		var omit []string
		for _, f := range entityMap[entity].Fields {
			if !slices.Contains(block.Fields, f.Name) {
				omit = append(omit, fmt.Sprintf("%q", f.Name))
			}
		}
		if len(omit) > 0 {
			expr += ".Omit(" + strings.Join(omit, ", ") + ")"
		}
	}
	return expr + ".RenderCtx(ctx)"
}

func appSpecCreateExpr(bp appspec.AppSpec, block appspec.AppSpecBlock) string {
	entity := strings.Trim(block.Entity, "/")
	if list := appspec.AppSpecEntityListScreen(bp, entity); list != nil {
		return fmt.Sprintf("appUI.Create(%q).Base(%q).RenderCtx(ctx)", entity, strings.TrimRight(list.Route, "/"))
	}
	return fmt.Sprintf("appUI.Create(%q).RenderCtx(ctx)", entity)
}

func appSpecEntityListExpr(bp appspec.AppSpec, screen appspec.AppSpecScreen, block appspec.AppSpecBlock) string {
	entity := strings.Trim(block.Entity, "/")
	expr := fmt.Sprintf("appUI.List(%q)", entity)
	if countEntityListBlocks(screen) > 1 {
		expr += fmt.Sprintf(".Key(%q)", entity)
	}
	if len(block.Fields) > 0 {
		args := make([]string, len(block.Fields))
		for i, f := range block.Fields {
			args[i] = fmt.Sprintf("%q", appSpecEntityListColumn(bp, entity, f))
		}
		expr += ".Columns(" + strings.Join(args, ", ") + ")"
	}
	if field, value, ok := appSpecEntityListFilterParts(bp, entity, block.Filter); ok {
		expr += fmt.Sprintf(".Where(%q, %q)", field, value)
	}
	if mode := strings.ToLower(strings.TrimSpace(block.Mode)); mode != "" {
		expr += fmt.Sprintf(".As(%q)", mode)
	}
	if block.Limit > 0 {
		expr += fmt.Sprintf(".PageSize(%d)", block.Limit)
	}
	if !block.Create {
		expr += ".NoCreate()"
	}
	noLinks := !appspec.AppSpecHasRecordScreen(bp, entity)
	if noLinks {
		expr += ".NoLinks()"
	}
	if block.Bulk {
		expr += ".Bulk()"
	}
	if block.Text != "" {
		level := 1
		if h1, _ := appSpecH1Before(screen.Body, entity); h1 {
			level = 2
		}
		expr += fmt.Sprintf(".Heading(%s, %d)", appSpecTx(bp, block.Text), level)
	}
	if block.EmptyText != "" {
		expr += fmt.Sprintf(".Empty(%s)", appSpecTx(bp, block.EmptyText))
	}
	if home := appspec.AppSpecEntityListScreen(bp, entity); home != nil && (!noLinks || block.Create) {
		if base := strings.TrimRight(home.Route, "/"); base != "" && base != strings.TrimRight(screen.Route, "/") {
			expr += fmt.Sprintf(".Base(%q)", base)
		}
	}
	return expr + ".RenderCtx(ctx)"
}

func appSpecEntityListColumn(bp appspec.AppSpec, entity, field string) string {
	for _, decl := range bp.Entities {
		if decl.Name != entity {
			continue
		}
		if fd, ok := appspec.EntityListColumn(decl, field); ok {
			return fd.Name
		}
	}
	return field
}

func appSpecEntityListFilterParts(bp appspec.AppSpec, entity, filter string) (field, value string, ok bool) {
	if filter == "" || strings.Count(filter, "=") != 1 {
		return "", "", false
	}
	f, v, _ := strings.Cut(filter, "=")
	if f == "" || v == "" {
		return "", "", false
	}
	for _, decl := range bp.Entities {
		if decl.Name != entity {
			continue
		}
		if fd, ok := appspec.EntityListPinColumn(decl, f); ok {
			return fd.Name, v, true
		}
	}
	return "", "", false
}

func countEntityListBlocks(screen appspec.AppSpecScreen) int {
	var n int
	for _, b := range appspec.AppSpecBlocksDeep(screen.Body) {
		if appspec.IsEntityListBlock(b) {
			n++
		}
	}
	return n
}

type screenImportNeeds struct {
	handler     bool
	component   bool
	island      bool
	html        bool
	interactive bool
	node        bool
	ui          bool
	headless    bool
	uihost      bool
	i18n        bool
	i18nui      bool
	framework   bool
	url         bool
}

func (n *screenImportNeeds) readCode(code string, p *appspec.AppSpecPhrases) {
	n.html = emitsHTMLRef(code)
	n.i18nui = emitsPkgRef(code, "i18nui")
	n.framework = emitsPkgRef(code, "framework")
	n.url = emitsPkgRef(code, "url")
	n.handler = emitsPkgRef(code, "handler")
	n.i18n = p.Used()
}

func appSpecScreenInvalidation(screen appspec.AppSpecScreen, bp appspec.AppSpec) string {
	var apis []string
	for _, block := range appspec.AppSpecBlocksDeep(screen.Body) {
		name := ""
		switch {
		case appspec.IsEntityListBlock(block), appspec.IsEntityDetailBlock(block), appspec.IsEditFormBlock(block):
			name = strings.Trim(block.Entity, "/")
		case appspec.AppSpecBlockKindIs(block, "stat_card"):
			if source, ok := appSpecStatSource(block); ok {
				name = source.entity
			}
		case appspec.AppSpecBlockKindIs(block, "bar_chart"), appspec.AppSpecBlockKindIs(block, "pie_chart"), appspec.AppSpecBlockKindIs(block, "line_chart"):
			name, _, _ = appSpecChartSource(block)
		}
		for _, decl := range bp.Entities {
			if name != "" && decl.Name == name {
				api := appSpecEntityAPIPath(bp.RouteApp().APIBase(), decl)
				if !slices.Contains(apis, api) {
					apis = append(apis, api)
				}
			}
		}
	}
	if len(apis) == 0 {
		return ""
	}
	selector := app.CanonicalRoutePattern(screen.Route)
	if screenNeedsParams(screen) {
		selector = "*"
	}
	var sb strings.Builder
	for _, api := range apis {
		fmt.Fprintf(&sb, "\tinvalidateScreensOnWrite(fwApp, %q, %q)\n", api, selector)
	}
	return sb.String()
}

func appSpecScreenImports(bp appspec.AppSpec) screenImportNeeds {
	entityMap := make(map[string]framework.EntityDeclaration, len(bp.Entities))
	for _, decl := range bp.Entities {
		entityMap[decl.Name] = decl
	}
	return appSpecScreensImportNeeds(bp, bp.Screens, entityMap, bp.RouteApp().APIBase())
}

func appSpecScreensImportNeeds(bp appspec.AppSpec, screens []appspec.AppSpecScreen, entityMap map[string]framework.EntityDeclaration, apiBase string) screenImportNeeds {
	var needs screenImportNeeds
	for _, screen := range screens {
		if len(screen.Body) > 0 {
			needs.ui = true
		}
		if screen.Description == "" {
			needs.uihost = true
		}
		if screenHasActions(screen, entityMap, apiBase) {
			needs.component = true
		}
		var scan func([]appspec.AppSpecBlock, bool)
		scan = func(blocks []appspec.AppSpecBlock, top bool) {
			for _, block := range blocks {
				if isLoginFormBlock(block) || isSignupFormBlock(block) {
					needs.ui = true
					needs.headless = true
					continue
				}
				if appspec.IsEditFormBlock(block) {
					continue
				}
				if appspec.IsEntityFormBlock(block) {
					needs.ui = true
					needs.interactive = true
					needs.headless = true
					continue
				}
				if appspec.IsEntityListBlock(block) || appspec.IsEntityDetailBlock(block) || appspec.IsEntityCreateBlock(block) {
					continue
				}
				if appspec.AppSpecCatalogKind(block.Kind) {
					needs.ui = true
					scan(block.Children, false)
					continue
				}
				if appspec.AppSpecBlockUsesNodeRenderer(block) {
					needs.node = true
					if block.Island != "" {
						needs.island = true
					}
					if block.Widget != "" {
						needs.component = true
					}
					continue
				}
				if strings.EqualFold(strings.TrimSpace(block.Type), "link") {
					needs.ui = true
				}
			}
		}
		scan(screen.Body, true)
	}
	return needs
}

func screenHasActions(screen appspec.AppSpecScreen, entityMap map[string]framework.EntityDeclaration, apiBase string) bool {
	return len(screenActions(screen, entityMap, apiBase)) > 0
}

func screenActions(screen appspec.AppSpecScreen, entityMap map[string]framework.EntityDeclaration, apiBase string) []appspec.AppSpecAction {
	var actions []appspec.AppSpecAction
	var walk func([]appspec.AppSpecBlock, []int)
	walk = func(blocks []appspec.AppSpecBlock, path []int) {
		for i, block := range blocks {
			blockPath := append(append([]int(nil), path...), i)
			actions = append(actions, block.Actions...)
			switch {
			case appspec.IsEntityListBlock(block), appspec.IsEntityDetailBlock(block), appspec.IsEditFormBlock(block):
			case appspec.IsEntityFormBlock(block):
				if appSpecFormHasRelation(block, entityMap) {
					name := appSpecEntityFormActionName(screen, blockPath)
					actions = append(actions, appspec.AppSpecAction{
						Name:     name,
						ClientJS: appSpecEntityFormClientJS(block, entityMap, apiBase, name),
					})
				}
			}
			walk(block.Children, blockPath)
		}
	}
	walk(screen.Body, nil)
	return actions
}

func appSpecFormHasRelation(block appspec.AppSpecBlock, entityMap map[string]framework.EntityDeclaration) bool {
	decl, ok := entityMap[strings.Trim(block.Entity, "/")]
	if !ok {
		return false
	}
	for _, field := range decl.Fields {
		if appSpecFormFieldSkipped(field, block.Fields) {
			continue
		}
		if strings.EqualFold(field.Type, "relation") && field.To != "" {
			return true
		}
	}
	return false
}

func screenActionComponentID(screen appspec.AppSpecScreen) string {
	id := strings.ToLower(appspec.ToCamelJSON(screen.Name))
	id = strings.NewReplacer("_", "-", " ", "-", "/", "-", ":", "").Replace(id)
	id = strings.Trim(id, "-")
	if id == "" {
		id = "screen"
	}
	return "screen-" + id
}

func appSpecActionName(action appspec.AppSpecAction) string {
	name := strings.TrimSpace(action.Name)
	if name != "" {
		return name
	}
	return appspec.AppSpecActionEvent(action)
}

func appSpecH1Before(blocks []appspec.AppSpecBlock, entity string) (h1, done bool) {
	for _, b := range blocks {
		if appspec.IsEntityListBlock(b) {
			return strings.Trim(b.Entity, "/") != entity, true
		}
		if appSpecBlockRendersH1(b) {
			return true, true
		}
		if h1, done := appSpecH1Before(b.Children, entity); done {
			return h1, true
		}
	}
	return false, false
}

func appSpecBlockRendersH1(b appspec.AppSpecBlock) bool {
	kind := strings.ToLower(strings.TrimSpace(b.Kind))
	if kind == "" {
		kind = strings.ToLower(strings.TrimSpace(b.Type))
	}
	switch kind {
	case "page_header", "hero", "login_form", "signup_form", "entity_form", "entity_detail":
		return true
	case "heading":
		return appSpecHeadingLevel(b) == 1
	case "markdown":
		return appSpecMarkdownHasH1(b.Text)
	case "h1", "h2", "h3", "h4", "h5", "h6":
		if b.Level != 0 {
			return b.Level == 1
		}
		return kind == "h1"
	}
	return false
}

func appSpecHeadingLevel(b appspec.AppSpecBlock) int {
	if b.Level != 0 {
		return b.Level
	}
	switch v := b.Props["level"].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return int(n)
		}
	}
	return 1
}

// AppSpecScreenDrawsH1 reports whether any block on a screen, at any
// depth, renders an <h1>.
func AppSpecScreenDrawsH1(blocks []appspec.AppSpecBlock) bool {
	for _, b := range appspec.AppSpecBlocksDeep(blocks) {
		switch {
		case appSpecBlockRendersH1(b), appspec.IsEntityListBlock(b), appspec.IsEntityCreateBlock(b), appspec.IsEditFormBlock(b):
			return true
		}
	}
	return false
}

func appSpecMarkdownHasH1(src string) bool {
	return strings.Contains(string(markdown.RenderHTML(src)), "<h1")
}

func appSpecEntityAPIPath(apiBase string, decl framework.EntityDeclaration) string {
	return apiBase + "/" + declTable(decl)
}

func declTable(decl framework.EntityDeclaration) string {
	return entity.Define(decl.Name, entity.EntityConfig{Table: decl.Table}).GetTable()
}
