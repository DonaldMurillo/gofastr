package appgen

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
)

func appSpecHasEntityAccess(bp appspec.AppSpec) bool {
	for _, e := range bp.Entities {
		if appspec.EntityDeclarationExposure(e).Access != nil {
			return true
		}
	}
	return false
}

type appSpecMarketingLink struct {
	Label  string
	Route  string
	Nav    bool
	Column string
}

var appSpecMarketingLinkTable = []appSpecMarketingLink{
	{Label: "Pricing", Route: "/pricing", Nav: true, Column: "Product"},
	{Label: "About", Route: "/about", Nav: true, Column: "Company"},
	{Label: "Terms", Route: "/terms", Column: "Legal"},
	{Label: "Privacy", Route: "/privacy", Column: "Legal"},
}

func appSpecRegisteredMarketingLinks(bp appspec.AppSpec) []appSpecMarketingLink {
	registered := make(map[string]bool, len(bp.Screens))
	for _, s := range bp.Screens {
		registered[s.Route] = true
	}
	var out []appSpecMarketingLink
	for _, l := range appSpecMarketingLinkTable {
		if registered[l.Route] {
			out = append(out, l)
		}
	}
	return out
}

func appSpecNavHasRoles(items []appspec.AppSpecNavItem) bool {
	for _, it := range items {
		if it.Role != "" || appSpecNavHasRoles(it.Items) {
			return true
		}
	}
	return false
}

func appSpecAuthPolicyFunc() string {
	return `// authPolicy gates a screen: redirect an anonymous visitor to the login
// page (with ?next=) and 403 a signed-in user missing the required role.
// The role check is auth.RolePolicy, so an access Decider binds it.
func authPolicy(loginPath, role string) app.Policy {
	signedIn := auth.SessionPolicy(auth.WithRedirect(loginPath))
	if role == "" {
		return signedIn
	}
	hasRole := auth.RolePolicy(auth.Roles(role))
	return app.PolicyFunc(func(ctx context.Context) app.Decision {
		if d := signedIn.Decide(ctx); d.Kind != app.DecisionAllow {
			return d
		}
		return hasRole.Decide(ctx)
	})
}

`
}

func RenderAppSpecApp(bp appspec.AppSpec) string {
	bp.SetPhraseCollector(appSpecChromePhrases(bp.PhraseApp()))
	g := newShellGen(bp)
	g.writeImports()
	g.writeConsts()
	g.writePolicies()
	g.writeMarketingChrome()
	g.writeAppTheme()
	g.sb.WriteString(appSpecFontFaceDecl(bp.App.Theme))
	g.writeSidebarConfig()
	g.writeLayoutVars()
	g.writeAuthVars()
	g.sb.WriteString("var appUI *entityui.UI\n\n")
	g.writeRegisterGenerated()
	g.writeRegisterAuth()
	g.writeSeedBootstrapAdmin()
	g.writeRouterMounter()
	return appSpecChromeWithPhrases(g.sb.String(), g.bp.PhraseCollector())
}

// shellGen writes app.go. newShellGen computes every flag before the
// import block is written, since the block's conditions can see only what
// is declared above them.
type shellGen struct {
	bp   appspec.AppSpec
	sb   strings.Builder
	name string

	auth, adminSeed, hasMarketing, hasAccess, hasShell bool
	needWidget, roleNav, authHeader, guestRedirect     bool
	rbac, authSidebar                                  bool
}

func newShellGen(bp appspec.AppSpec) *shellGen {
	auth := bp.App.Auth.Enabled
	g := &shellGen{bp: bp, name: cmp.Or(bp.App.Name, "GoFastr"), auth: auth}
	g.adminSeed = auth && bp.App.Admin.SeedEmail != "" && bp.App.Admin.SeedPassword != ""
	g.hasMarketing = appSpecHasMarketing(bp)
	g.hasAccess = appSpecHasAuthScreen(bp)
	g.hasShell = len(bp.Nav) > 0 || g.hasMarketing
	g.needWidget = len(bp.Nav) > 0 || appSpecNeedsToasts(bp)
	g.roleNav = auth && appSpecNavHasRoles(bp.Nav)
	g.authHeader = g.hasMarketing && auth
	g.guestRedirect = auth && appSpecHasAuthFormScreen(bp)
	g.rbac = auth && appSpecHasEntityAccess(bp)
	g.authSidebar = auth && len(bp.Nav) > 0
	return g
}

func appSpecHasAuthScreen(bp appspec.AppSpec) bool {
	for _, s := range bp.Screens {
		if s.Access.Auth {
			return true
		}
	}
	return false
}

func (g *shellGen) tx(s string) string { return appSpecTx(g.bp, s) }

type shellImport struct {
	on   bool
	line string
}

func (g *shellGen) writeImports() {
	g.sb.WriteString("package main\n\n")
	g.sb.WriteString("import (\n")
	for _, imp := range g.imports() {
		if imp.on {
			g.sb.WriteString(imp.line)
		}
	}
	g.sb.WriteString(")\n\n")
}

func (g *shellGen) imports() []shellImport {
	chrome := ""
	if g.hasMarketing {
		chrome = appSpecImportBase(g.bp)
	}
	return []shellImport{
		{g.adminSeed || g.hasAccess || g.authHeader || g.guestRedirect || g.authSidebar || g.hasShell, "\t\"context\"\n"},
		{true, "\t\"database/sql\"\n"},
		{g.adminSeed, "\t\"fmt\"\n"},
		{g.auth, "\t\"os\"\n"},
		{g.adminSeed, "\t\"slices\"\n"},
		{true, "\n"},
		{true, "\t\"github.com/DonaldMurillo/gofastr/core-ui/app\"\n"},
		{g.guestRedirect, "\t\"github.com/DonaldMurillo/gofastr/core-ui/app/decide\"\n"},
		{g.hasShell, "\t\"github.com/DonaldMurillo/gofastr/core-ui/component\"\n"},
		{g.hasMarketing, fmt.Sprintf("\t%q\n", chrome+"/siteheader")},
		{g.hasMarketing, fmt.Sprintf("\t%q\n", chrome+"/sitefooter")},
		{g.hasShell || g.authSidebar, "\t\"github.com/DonaldMurillo/gofastr/core/render\"\n"},
		{true, "\t\"github.com/DonaldMurillo/gofastr/core-ui/style\"\n"},
		{len(g.bp.App.Theme) == 0 && g.hasMarketing, "\t\"github.com/DonaldMurillo/gofastr/framework/ui/theme\"\n"},
		{g.needWidget, "\t\"github.com/DonaldMurillo/gofastr/core-ui/widget\"\n"},
		{appSpecNeedsToasts(g.bp), "\t\"github.com/DonaldMurillo/gofastr/core-ui/widget/preset\"\n"},
		{len(g.bp.Nav) > 0, "\t\"github.com/DonaldMurillo/gofastr/core/router\"\n"},
		{g.authHeader || g.guestRedirect || g.authSidebar, "\t\"github.com/DonaldMurillo/gofastr/core/handler\"\n"},
		{g.hasShell, "\t\"github.com/DonaldMurillo/gofastr/framework/ui\"\n"},
		{len(g.bp.App.ThemeDark) > 0, "\tuitheme \"github.com/DonaldMurillo/gofastr/framework/ui/theme\"\n"},
		{g.rbac || g.roleNav, "\t\"github.com/DonaldMurillo/gofastr/framework/access\"\n"},
		{g.auth || g.hasAccess, "\t\"github.com/DonaldMurillo/gofastr/battery/auth\"\n"},
		{true, "\t\"github.com/DonaldMurillo/gofastr/framework\"\n"},
		{true, "\t\"github.com/DonaldMurillo/gofastr/framework/entityui\"\n"},
	}
}

func (g *shellGen) writeConsts() {
	sb := &g.sb
	sb.WriteString("const (\n")
	sb.WriteString(fmt.Sprintf("\tappName = %q\n", g.name))
	sb.WriteString(fmt.Sprintf("\tappModule = %q\n", g.bp.App.Module))
	sb.WriteString(fmt.Sprintf("\tdbDriver = %q\n", g.bp.App.DBDriver))
	sb.WriteString(fmt.Sprintf("\tdbURL = %q\n", redactDSN(g.bp.App.DBURL)))
	sb.WriteString(fmt.Sprintf("\tstaticDir = %q\n", appSpecEffectiveStaticDir(g.bp)))
	sb.WriteString(fmt.Sprintf("\tapiPrefix = %q\n", g.bp.App.APIPrefix))
	sb.WriteString(")\n\n")
}

func (g *shellGen) writePolicies() {
	if g.hasAccess {
		g.sb.WriteString(appSpecAuthPolicyFunc())
	}
	if !g.guestRedirect {
		return
	}
	sb := &g.sb
	sb.WriteString("// guestPolicy gates a guest-only screen (login / signup): a\n")
	sb.WriteString("// signed-in visitor is redirected to the app instead of seeing a sign-in\n")
	sb.WriteString("// form they're already past.\n")
	sb.WriteString("func guestPolicy(appHome string) app.Policy {\n")
	sb.WriteString("\treturn app.PolicyFunc(func(ctx context.Context) app.Decision {\n")
	sb.WriteString("\t\tif u, ok := handler.GetUser(ctx); ok && u != nil {\n")
	sb.WriteString("\t\t\treturn decide.Redirect(appHome)\n")
	sb.WriteString("\t\t}\n")
	sb.WriteString("\t\treturn decide.Allow()\n")
	sb.WriteString("\t})\n")
	sb.WriteString("}\n\n")
}

func (g *shellGen) writeMarketingChrome() {
	if !g.hasMarketing {
		return
	}
	g.sb.WriteString("// marketingHeader / marketingFooter build the marketing shell's\n")
	g.sb.WriteString("// chrome from siteheader / sitefooter, the packages this same\n")
	g.sb.WriteString("// generation wrote as the app's own code. Edit them there; this\n")
	g.sb.WriteString("// file only decides what they say.\n")
	chrome := appSpecRegisteredMarketingLinks(g.bp)
	var navLinks []string
	for _, l := range chrome {
		if l.Nav {
			navLinks = append(navLinks, fmt.Sprintf("{Label: %s, Href: %q}", g.tx(l.Label), l.Route))
		}
	}
	themeToggle := len(g.bp.App.ThemeDark) > 0
	if g.authHeader {
		g.writeAuthMarketingHeader(navLinks, themeToggle)
	} else {
		g.writePlainMarketingHeader(navLinks, themeToggle)
	}
	g.writeMarketingFooter(chrome)
}

func (g *shellGen) writeAuthMarketingHeader(navLinks []string, themeToggle bool) {
	sb := &g.sb
	appHome := appspec.AppHome(g.bp.Screens)
	sb.WriteString("func marketingHeader(ctx context.Context) render.HTML {\n")
	sb.WriteString(fmt.Sprintf("\tlinks := []siteheader.Link{%s}\n", strings.Join(navLinks, ", ")))
	sb.WriteString("\tvar actions render.HTML\n")
	sb.WriteString("\tif u, ok := handler.GetUser(ctx); ok && u != nil {\n")
	sb.WriteString(fmt.Sprintf("\t\tlinks = append(links, siteheader.Link{Label: %s, Href: %q})\n", g.tx("Dashboard"), appHome))
	sb.WriteString("\t\tactions = " + barActions(appSpecSignOutExpr(g.bp), themeToggle) + "\n")
	sb.WriteString("\t} else {\n")
	sb.WriteString("\t\tactions = " + barActions(fmt.Sprintf("ui.LinkButton(ui.LinkButtonConfig{Label: %s, Href: %q, Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall})", g.tx("Sign in"), appSpecLoginRoute(g.bp)), themeToggle) + "\n")
	sb.WriteString("\t}\n")
	sb.WriteString("\treturn siteheader.Render(siteheader.Config{\n")
	sb.WriteString("\t\tCtx:     ctx,\n")
	sb.WriteString("\t\tName:    appName,\n")
	sb.WriteString("\t\tLinks:   links,\n")
	sb.WriteString("\t\tActions: actions,\n")
	sb.WriteString("\t})\n}\n\n")
}

func (g *shellGen) writePlainMarketingHeader(navLinks []string, themeToggle bool) {
	sb := &g.sb
	sb.WriteString("func marketingHeader(ctx context.Context) render.HTML {\n")
	sb.WriteString("\treturn siteheader.Render(siteheader.Config{\n")
	sb.WriteString("\t\tCtx:  ctx,\n")
	sb.WriteString("\t\tName: appName,\n")
	if len(navLinks) > 0 {
		sb.WriteString(fmt.Sprintf("\t\tLinks: []siteheader.Link{%s},\n", strings.Join(navLinks, ", ")))
	}
	if themeToggle {
		sb.WriteString("\t\tActions: ui.ThemeToggle(ui.ThemeToggleConfig{Ctx: ctx, Variant: ui.ThemeToggleIcon}),\n")
	}
	sb.WriteString("\t})\n}\n\n")
}

type appSpecFooterColumn struct {
	title string
	links []string
}

func (g *shellGen) footerColumns(chrome []appSpecMarketingLink) []appSpecFooterColumn {
	var columns []appSpecFooterColumn
	columnIndex := map[string]int{}
	for _, l := range chrome {
		if l.Column == "" {
			continue
		}
		expr := fmt.Sprintf("{Label: %s, Href: %q}", g.tx(l.Label), l.Route)
		if i, ok := columnIndex[l.Column]; ok {
			columns[i].links = append(columns[i].links, expr)
			continue
		}
		columns = append(columns, appSpecFooterColumn{title: l.Column, links: []string{expr}})
		columnIndex[l.Column] = len(columns) - 1
	}
	return columns
}

func (g *shellGen) writeMarketingFooter(chrome []appSpecMarketingLink) {
	sb := &g.sb
	sb.WriteString("func marketingFooter(ctx context.Context) render.HTML {\n")
	sb.WriteString("\treturn sitefooter.Render(sitefooter.Config{\n")
	sb.WriteString("\t\tName: appName,\n")
	if columns := g.footerColumns(chrome); len(columns) > 0 {
		sb.WriteString("\t\tColumns: []sitefooter.Column{\n")
		for _, col := range columns {
			sb.WriteString(fmt.Sprintf("\t\t\t{Title: %s, Links: []sitefooter.Link{%s}},\n", g.tx(col.title), strings.Join(col.links, ", ")))
		}
		sb.WriteString("\t\t},\n")
	}
	if g.bp.App.LocalePrefixes {
		sb.WriteString("\t\tLanguage: ui.LanguageMenu(ui.LanguageMenuConfig{Ctx: ctx, Position: ui.MenuTopStart}),\n")
	}
	sb.WriteString(fmt.Sprintf("\t\tNote: %s,\n", g.tx(fmt.Sprintf("© %d %s.", time.Now().Year(), g.name))))
	sb.WriteString("\t})\n}\n\n")
}

func (g *shellGen) writeAppTheme() {
	if !appspec.AppSpecHasTheme(g.bp.App) {
		return
	}
	g.sb.WriteString("func appTheme() style.Theme {\n")
	g.sb.WriteString("\ttheme := style.DefaultTheme()\n")
	g.writeThemeColors()
	body, heading := appSpecFontStacks(g.bp.App.Theme)
	if body != "" {
		g.sb.WriteString(fmt.Sprintf("\ttheme.Fonts.Body.Value = %q\n", body))
	}
	if heading != "" {
		g.sb.WriteString(fmt.Sprintf("\ttheme.Fonts.Heading.Value = %q\n", heading))
	}
	g.writeThemeDark()
	if g.hasMarketing {
		g.sb.WriteString("\treturn theme.Extend(siteheader.Tokens)\n")
	} else {
		g.sb.WriteString("\treturn theme\n")
	}
	g.sb.WriteString("}\n\n")
}

func (g *shellGen) writeThemeColors() {
	theme := g.bp.App.Theme
	for _, key := range slices.Sorted(maps.Keys(theme)) {
		path, ok := appspec.AppSpecThemeColorPath(key)
		if !ok {
			continue
		}
		if reason := appSpecUnsafeColorNote(key, theme[key]); reason != "" {
			g.sb.WriteString(reason)
			continue
		}
		g.sb.WriteString(fmt.Sprintf("\ttheme.Colors.%s.Value = %q\n", path, theme[key]))
	}
}

func (g *shellGen) writeThemeDark() {
	dark := g.bp.App.ThemeDark
	if len(dark) == 0 {
		return
	}
	g.sb.WriteString("\ttheme.DarkColors = uitheme.Default().DarkColors\n")
	for _, key := range slices.Sorted(maps.Keys(dark)) {
		if reason := appSpecUnsafeColorNote("dark."+key, dark[key]); reason != "" {
			g.sb.WriteString(reason)
			continue
		}
		g.sb.WriteString(fmt.Sprintf("\ttheme.DarkColors[%q] = %q\n", key, dark[key]))
	}
	for _, pair := range [][2]string{{"primary", "PrimaryFg"}, {"secondary", "SecondaryFg"}, {"danger", "DangerFg"}} {
		fill, ink := pair[0], pair[0]+"-fg"
		_, hasFill := dark[fill]
		_, hasInk := dark[ink]
		if hasFill && !hasInk {
			g.sb.WriteString(fmt.Sprintf("\ttheme.DarkColors[%q] = theme.Colors.%s.Value\n", ink, pair[1]))
		}
	}
}

func (g *shellGen) writeSidebarConfig() {
	if len(g.bp.Nav) == 0 {
		return
	}
	sb := &g.sb
	sb.WriteString("// sidebarConfig returns the navigation sidebar configuration.\n")
	sb.WriteString("func sidebarConfig(ctx context.Context) ui.SidebarConfig {\n")
	sb.WriteString(fmt.Sprintf("\tcfg := ui.SidebarConfig{Ctx: ctx, Title: %q, Items: []ui.SidebarItem{\n", g.name))
	for _, item := range g.bp.Nav {
		renderNavItemGo(g.bp, sb, item, "\t\t")
	}
	sb.WriteString("\t}}\n")
	themeToggle := ""
	if len(g.bp.App.ThemeDark) > 0 {
		themeToggle = "ui.ThemeToggle(ui.ThemeToggleConfig{Ctx: ctx, Variant: ui.ThemeToggleIcon})"
	}
	switch {
	case g.auth:
		g.writeSidebarAuthFooter(themeToggle)
	case themeToggle != "":
		sb.WriteString("\tcfg.Footer = " + themeToggle + "\n")
	}
	sb.WriteString("\treturn cfg\n}\n\n")
}

func (g *shellGen) writeSidebarAuthFooter(themeToggle string) {
	sb := &g.sb
	sb.WriteString("\tvar authAction render.HTML\n")
	sb.WriteString("\tif u, ok := handler.GetUser(ctx); ok && u != nil {\n")
	sb.WriteString("\t\tauthAction = " + appSpecSignOutExpr(g.bp) + "\n")
	if appSpecHasAuthFormScreen(g.bp) {
		sb.WriteString("\t} else {\n")
		sb.WriteString(fmt.Sprintf("\t\tauthAction = ui.LinkButton(ui.LinkButtonConfig{Label: %s, Href: %q, Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall})\n", g.tx("Sign in"), appSpecLoginRoute(g.bp)))
	}
	sb.WriteString("\t}\n")
	if themeToggle != "" {
		sb.WriteString("\tcfg.Footer = ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter, Justify: ui.JustifyBetween, NoWrap: true}, authAction, " + themeToggle + ")\n")
	} else {
		sb.WriteString("\tcfg.Footer = authAction\n")
	}
}

func (g *shellGen) writeLayoutVars() {
	if !g.hasShell {
		return
	}
	g.sb.WriteString("var (\n")
	if len(g.bp.Nav) > 0 {
		g.sb.WriteString("\tappLayout *app.Layout\n")
	}
	if g.hasMarketing {
		g.sb.WriteString("\tmarketingLayout *app.Layout\n")
	}
	g.sb.WriteString(")\n\n")
}

func (g *shellGen) writeAuthVars() {
	if !g.auth && !g.rbac {
		return
	}
	sb := &g.sb
	sb.WriteString("var (\n")
	if g.auth {
		sb.WriteString("\t// authMgr is the app's auth manager, set by RegisterGenerated when\n")
		sb.WriteString("\t// auth is enabled. Read it from a new file (e.g. to wire admin.Config.Auth).\n")
		sb.WriteString("\tauthMgr *auth.AuthManager\n")
	}
	if g.rbac {
		sb.WriteString("\t// rolePolicy is the app's RBAC policy, set by RegisterGenerated when an\n")
		sb.WriteString("\t// entity declares access: permissions. Read it from a new file (e.g. to\n")
		sb.WriteString("\t// wire admin.Config.Policy or append finer-grained grants).\n")
		sb.WriteString("\trolePolicy *access.RolePolicy\n")
	}
	sb.WriteString(")\n\n")
}

func renderNavItemGo(bp appspec.AppSpec, sb *strings.Builder, item appspec.AppSpecNavItem, indent string) {
	sb.WriteString(fmt.Sprintf("%s{Label: %s, Href: %q", indent, appSpecTx(bp, item.Label), item.Href))
	if item.Role != "" {
		sb.WriteString(fmt.Sprintf(", Roles: []string{%q}", item.Role))
	}
	if item.Icon != "" && appspec.AppSpecNavIconSafe(item.Icon) {
		sb.WriteString(fmt.Sprintf(", Icon: ui.Icon(%q, ui.IconConfig{})", item.Icon))
	}
	if len(item.Items) > 0 {
		sb.WriteString(", Children: []ui.SidebarItem{\n")
		for _, child := range item.Items {
			renderNavItemGo(bp, sb, child, indent+"\t")
		}
		sb.WriteString(indent + "}")
	}
	sb.WriteString("},\n")
}

func appSpecHasMarketing(bp appspec.AppSpec) bool {
	for _, s := range bp.Screens {
		if s.Layout == "marketing" {
			return true
		}
	}
	return false
}

func barActions(action string, toggle bool) string {
	if !toggle {
		return action
	}
	return fmt.Sprintf("render.Join(\n\t\t\t%s,\n\t\t\tui.ThemeToggle(ui.ThemeToggleConfig{Ctx: ctx, Variant: ui.ThemeToggleIcon}),\n\t\t)", action)
}

func appSpecNeedsToasts(bp appspec.AppSpec) bool {
	for _, screen := range bp.Screens {
		for _, block := range screen.Body {
			if appSpecBlockNeedsToasts(block) {
				return true
			}
		}
	}
	return false
}

func appSpecBlockNeedsToasts(block appspec.AppSpecBlock) bool {
	kind := strings.ToLower(strings.TrimSpace(block.Kind))
	if kind == "" {
		kind = strings.ToLower(strings.TrimSpace(block.Type))
	}
	if kind == "entity_form" || kind == "entity_list" || kind == "entity_detail" {
		return true
	}
	for _, child := range block.Children {
		if appSpecBlockNeedsToasts(child) {
			return true
		}
	}
	return false
}
