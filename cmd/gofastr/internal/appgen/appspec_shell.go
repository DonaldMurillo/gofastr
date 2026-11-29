package appgen

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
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
		registered[app.CanonicalRoutePattern(s.Route)] = true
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
	name := bp.App.Name
	if name == "" {
		name = "GoFastr"
	}
	var sb strings.Builder
	bp.SetPhraseCollector(appSpecChromePhrases(bp.PhraseApp()))
	tx := func(s string) string { return appSpecTx(bp, s) }
	adminSeed := bp.App.Auth.Enabled && bp.App.Admin.SeedEmail != "" && bp.App.Admin.SeedPassword != ""
	hasMarketing := appSpecHasMarketing(bp)
	hasAccess := false
	for _, s := range bp.Screens {
		if s.Access.Auth {
			hasAccess = true
		}
	}
	needWidget := len(bp.Nav) > 0 || appSpecNeedsToasts(bp)
	needUI := len(bp.Nav) > 0 || hasMarketing
	roleNav := bp.App.Auth.Enabled && appSpecNavHasRoles(bp.Nav)
	authHeader := hasMarketing && bp.App.Auth.Enabled
	guestRedirect := bp.App.Auth.Enabled && appSpecHasAuthFormScreen(bp)
	rbac := bp.App.Auth.Enabled && appSpecHasEntityAccess(bp)
	authSidebar := bp.App.Auth.Enabled && len(bp.Nav) > 0
	sb.WriteString("package main\n\n")
	sb.WriteString("import (\n")
	hasShell := len(bp.Nav) > 0 || hasMarketing
	if adminSeed || hasAccess || authHeader || guestRedirect || authSidebar || hasShell {
		sb.WriteString("\t\"context\"\n")
	}
	sb.WriteString("\t\"database/sql\"\n")
	if adminSeed {
		sb.WriteString("\t\"fmt\"\n")
	}
	if bp.App.Auth.Enabled {
		sb.WriteString("\t\"log\"\n")
		sb.WriteString("\t\"os\"\n")
	}
	if adminSeed {
		sb.WriteString("\t\"slices\"\n")
	}
	sb.WriteString("\n")
	sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/core-ui/app\"\n")
	if guestRedirect {
		sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/core-ui/app/decide\"\n")
	}
	if hasShell {
		sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/core-ui/component\"\n")
	}
	if hasMarketing {
		chromeImport := appSpecImportBase(bp)
		sb.WriteString(fmt.Sprintf("\t%q\n", chromeImport+"/siteheader"))
		sb.WriteString(fmt.Sprintf("\t%q\n", chromeImport+"/sitefooter"))
	}
	if hasMarketing || authSidebar || hasShell {
		sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/core/render\"\n")
	}
	sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/core-ui/style\"\n")
	if len(bp.App.Theme) == 0 && hasMarketing {
		sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/framework/ui/theme\"\n")
	}
	if needWidget {
		sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/core-ui/widget\"\n")
	}
	if appSpecNeedsToasts(bp) {
		sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/core-ui/widget/preset\"\n")
	}
	if len(bp.Nav) > 0 {
		sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/core/router\"\n")
	}
	if authHeader || guestRedirect || authSidebar {
		sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/core/handler\"\n")
	}
	if needUI {
		sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/framework/ui\"\n")
	}
	if len(bp.App.ThemeDark) > 0 {
		sb.WriteString("\tuitheme \"github.com/DonaldMurillo/gofastr/framework/ui/theme\"\n")
	}
	if rbac || roleNav {
		sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/framework/access\"\n")
	}
	if bp.App.Auth.Enabled || hasAccess {
		sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/battery/auth\"\n")
	}
	sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/framework\"\n")
	sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/framework/entityui\"\n)\n\n")
	sb.WriteString("const (\n")
	sb.WriteString(fmt.Sprintf("\tappName = %q\n", name))
	sb.WriteString(fmt.Sprintf("\tappModule = %q\n", bp.App.Module))
	sb.WriteString(fmt.Sprintf("\tdbDriver = %q\n", bp.App.DBDriver))
	sb.WriteString(fmt.Sprintf("\tdbURL = %q\n", redactDSN(bp.App.DBURL)))
	sb.WriteString(fmt.Sprintf("\tstaticDir = %q\n", appSpecEffectiveStaticDir(bp)))
	sb.WriteString(fmt.Sprintf("\tapiPrefix = %q\n", bp.App.APIPrefix))
	sb.WriteString(")\n\n")
	if hasAccess {
		sb.WriteString(appSpecAuthPolicyFunc())
	}
	if guestRedirect {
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
	if hasMarketing {
		sb.WriteString("// marketingHeader / marketingFooter build the marketing shell's\n")
		sb.WriteString("// chrome from siteheader / sitefooter, the packages this same\n")
		sb.WriteString("// generation wrote as the app's own code. Edit them there; this\n")
		sb.WriteString("// file only decides what they say.\n")
		chrome := appSpecRegisteredMarketingLinks(bp)
		var navLinks []string
		for _, l := range chrome {
			if l.Nav {
				navLinks = append(navLinks, fmt.Sprintf("{Label: %s, Href: %q}", tx(l.Label), l.Route))
			}
		}
		themeToggle := len(bp.App.ThemeDark) > 0
		if authHeader {
			appHome := appspec.AppHome(bp.Screens)
			sb.WriteString("func marketingHeader(ctx context.Context) render.HTML {\n")
			sb.WriteString(fmt.Sprintf("\tlinks := []siteheader.Link{%s}\n", strings.Join(navLinks, ", ")))
			sb.WriteString("\tvar actions render.HTML\n")
			sb.WriteString("\tif u, ok := handler.GetUser(ctx); ok && u != nil {\n")
			sb.WriteString(fmt.Sprintf("\t\tlinks = append(links, siteheader.Link{Label: %s, Href: %q})\n", tx("Dashboard"), appHome))
			sb.WriteString("\t\tactions = " + barActions(appSpecSignOutExpr(bp), themeToggle) + "\n")
			sb.WriteString("\t} else {\n")
			sb.WriteString("\t\tactions = " + barActions(fmt.Sprintf("ui.LinkButton(ui.LinkButtonConfig{Label: %s, Href: %q, Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall})", tx("Sign in"), appSpecLoginRoute(bp)), themeToggle) + "\n")
			sb.WriteString("\t}\n")
			sb.WriteString("\treturn siteheader.Render(siteheader.Config{\n")
			sb.WriteString("\t\tCtx:     ctx,\n")
			sb.WriteString("\t\tName:    appName,\n")
			sb.WriteString("\t\tLinks:   links,\n")
			sb.WriteString("\t\tActions: actions,\n")
			sb.WriteString("\t})\n}\n\n")
		} else {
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
		sb.WriteString("func marketingFooter(ctx context.Context) render.HTML {\n")
		sb.WriteString("\treturn sitefooter.Render(sitefooter.Config{\n")
		sb.WriteString("\t\tName: appName,\n")
		type footerColumn struct {
			title string
			links []string
		}
		var columns []footerColumn
		columnIndex := map[string]int{}
		for _, l := range chrome {
			if l.Column == "" {
				continue
			}
			expr := fmt.Sprintf("{Label: %s, Href: %q}", tx(l.Label), l.Route)
			if i, ok := columnIndex[l.Column]; ok {
				columns[i].links = append(columns[i].links, expr)
				continue
			}
			columns = append(columns, footerColumn{title: l.Column, links: []string{expr}})
			columnIndex[l.Column] = len(columns) - 1
		}
		if len(columns) > 0 {
			sb.WriteString("\t\tColumns: []sitefooter.Column{\n")
			for _, col := range columns {
				sb.WriteString(fmt.Sprintf("\t\t\t{Title: %s, Links: []sitefooter.Link{%s}},\n", tx(col.title), strings.Join(col.links, ", ")))
			}
			sb.WriteString("\t\t},\n")
		}
		if bp.App.LocalePrefixes {
			sb.WriteString("\t\tLanguage: ui.LanguageMenu(ui.LanguageMenuConfig{Ctx: ctx, Position: ui.MenuTopStart}),\n")
		}
		sb.WriteString(fmt.Sprintf("\t\tNote: %s,\n", tx(fmt.Sprintf("© %d %s.", time.Now().Year(), name))))
		sb.WriteString("\t})\n}\n\n")
	}
	if appspec.AppSpecHasTheme(bp.App) {
		sb.WriteString("func appTheme() style.Theme {\n")
		sb.WriteString("\ttheme := style.DefaultTheme()\n")
		for _, key := range slices.Sorted(maps.Keys(bp.App.Theme)) {
			if path, ok := appspec.AppSpecThemeColorPath(key); ok {
				if reason := appSpecUnsafeColorNote(key, bp.App.Theme[key]); reason != "" {
					sb.WriteString(reason)
					continue
				}
				sb.WriteString(fmt.Sprintf("\ttheme.Colors.%s.Value = %q\n", path, bp.App.Theme[key]))
			}
		}
		if body, heading := appSpecFontStacks(bp.App.Theme); body != "" || heading != "" {
			if body != "" {
				sb.WriteString(fmt.Sprintf("\ttheme.Fonts.Body.Value = %q\n", body))
			}
			if heading != "" {
				sb.WriteString(fmt.Sprintf("\ttheme.Fonts.Heading.Value = %q\n", heading))
			}
		}
		if len(bp.App.ThemeDark) > 0 {
			sb.WriteString("\ttheme.DarkColors = uitheme.Default().DarkColors\n")
			for _, key := range slices.Sorted(maps.Keys(bp.App.ThemeDark)) {
				if reason := appSpecUnsafeColorNote("dark."+key, bp.App.ThemeDark[key]); reason != "" {
					sb.WriteString(reason)
					continue
				}
				sb.WriteString(fmt.Sprintf("\ttheme.DarkColors[%q] = %q\n", key, bp.App.ThemeDark[key]))
			}
			for _, pair := range [][2]string{{"primary", "PrimaryFg"}, {"secondary", "SecondaryFg"}, {"danger", "DangerFg"}} {
				fill, ink := pair[0], pair[0]+"-fg"
				if _, ok := bp.App.ThemeDark[fill]; !ok {
					continue
				}
				if _, ok := bp.App.ThemeDark[ink]; ok {
					continue
				}
				sb.WriteString(fmt.Sprintf("\ttheme.DarkColors[%q] = theme.Colors.%s.Value\n", ink, pair[1]))
			}
		}
		if hasMarketing {
			sb.WriteString("\treturn theme.Extend(siteheader.Tokens)\n")
		} else {
			sb.WriteString("\treturn theme\n")
		}
		sb.WriteString("}\n\n")
	}
	sb.WriteString(appSpecFontFaceDecl(bp.App.Theme))
	if len(bp.Nav) > 0 {
		sb.WriteString("// sidebarConfig returns the navigation sidebar configuration.\n")
		sb.WriteString("func sidebarConfig(ctx context.Context) ui.SidebarConfig {\n")
		sb.WriteString(fmt.Sprintf("\tcfg := ui.SidebarConfig{Ctx: ctx, Title: %q, Items: []ui.SidebarItem{\n", name))
		for _, item := range bp.Nav {
			renderNavItemGo(bp, &sb, item, "\t\t")
		}
		sb.WriteString("\t}}\n")
		themeToggle := ""
		if len(bp.App.ThemeDark) > 0 {
			themeToggle = "ui.ThemeToggle(ui.ThemeToggleConfig{Ctx: ctx, Variant: ui.ThemeToggleIcon})"
		}
		switch {
		case bp.App.Auth.Enabled:
			sb.WriteString("\tvar authAction render.HTML\n")
			sb.WriteString("\tif u, ok := handler.GetUser(ctx); ok && u != nil {\n")
			sb.WriteString("\t\tauthAction = " + appSpecSignOutExpr(bp) + "\n")
			if appSpecHasAuthFormScreen(bp) {
				sb.WriteString("\t} else {\n")
				sb.WriteString(fmt.Sprintf("\t\tauthAction = ui.LinkButton(ui.LinkButtonConfig{Label: %s, Href: %q, Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall})\n", tx("Sign in"), appSpecLoginRoute(bp)))
			}
			sb.WriteString("\t}\n")
			if themeToggle != "" {
				sb.WriteString("\tcfg.Footer = ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter, Justify: ui.JustifyBetween, NoWrap: true}, authAction, " + themeToggle + ")\n")
			} else {
				sb.WriteString("\tcfg.Footer = authAction\n")
			}
		case themeToggle != "":
			sb.WriteString("\tcfg.Footer = " + themeToggle + "\n")
		}
		sb.WriteString("\treturn cfg\n}\n\n")
	}
	if len(bp.Nav) > 0 || hasMarketing {
		sb.WriteString("var (\n")
		if len(bp.Nav) > 0 {
			sb.WriteString("\tappLayout *app.Layout\n")
		}
		if hasMarketing {
			sb.WriteString("\tmarketingLayout *app.Layout\n")
		}
		sb.WriteString(")\n\n")
	}
	if bp.App.Auth.Enabled || rbac {
		sb.WriteString("var (\n")
		if bp.App.Auth.Enabled {
			sb.WriteString("\t// authMgr is the app's auth manager, set by RegisterGenerated when\n")
			sb.WriteString("\t// auth is enabled. Read it from a new file (e.g. to wire admin.Config.Auth).\n")
			sb.WriteString("\tauthMgr *auth.AuthManager\n")
		}
		if rbac {
			sb.WriteString("\t// rolePolicy is the app's RBAC policy, set by RegisterGenerated when an\n")
			sb.WriteString("\t// entity declares access: permissions. Read it from a new file (e.g. to\n")
			sb.WriteString("\t// wire admin.Config.Policy or append finer-grained grants).\n")
			sb.WriteString("\trolePolicy *access.RolePolicy\n")
		}
		sb.WriteString(")\n\n")
	}
	sb.WriteString("var appUI *entityui.UI\n\n")
	sb.WriteString("// RegisterGenerated wires generated screens, endpoints, middleware, and plugins.\n")
	sb.WriteString("func RegisterGenerated(fwApp *framework.App, site *app.App, db *sql.DB) {\n")
	sb.WriteString("\tif site == nil {\n")
	sb.WriteString(fmt.Sprintf("\t\tsite = app.NewApp(%q)\n", name))
	sb.WriteString("\t}\n")
	if appspec.AppSpecHasTheme(bp.App) {
		sb.WriteString("\tsite.WithTheme(appTheme())\n")
	} else if hasMarketing {
		sb.WriteString("\tsite.WithTheme(theme.Default().Extend(siteheader.Tokens))\n")
	}
	if len(bp.Nav) > 0 {
		sb.WriteString("\tsbComponent :=app.NewContextComponent(func(ctx context.Context) render.HTML {\n")
		sb.WriteString("\t\thtml, _ := component.SafeRenderCtx(ctx, ui.Sidebar(sidebarConfig(ctx)))\n")
		sb.WriteString("\t\treturn html\n")
		sb.WriteString("\t})\n")
		sb.WriteString("\tappLayout = app.NewLayout(\"app\", app.LayoutSpec{}, func(ctx context.Context, l *app.LayoutTree) render.HTML {\n")
		sb.WriteString("\t\tnav, _ := component.SafeRenderCtx(ctx, sbComponent)\n")
		sb.WriteString("\t\treturn ui.Stack(ui.StackConfig{Screen: true, Gap: ui.GapNone},\n")
		sb.WriteString("\t\t\tui.ContentRow(ui.ContentRowConfig{Ctx: ctx, Sidebar: nav}, l.Primary()))\n")
		sb.WriteString("\t})\n")
		sb.WriteString("\tsite.SetDefaultLayout(appLayout)\n")
		sb.WriteString("\tui.MountSidebarFunc(routerMounter{fwApp.Router()}, sidebarConfig)\n")
	}
	if hasMarketing {
		sb.WriteString("\tmarketingLayout = app.NewLayout(\"marketing\", app.LayoutSpec{}, func(ctx context.Context, l *app.LayoutTree) render.HTML {\n")
		sb.WriteString("\t\theader, _ := component.SafeRenderCtx(ctx, app.NewContextComponent(marketingHeader))\n")
		sb.WriteString("\t\treturn ui.Stack(ui.StackConfig{Screen: true, StickyHeader: true, Gap: ui.GapNone},\n")
		sb.WriteString("\t\t\theader,\n")
		sb.WriteString("\t\t\tui.Container(ui.ContainerConfig{Width: ui.ContainerPage, Pad: ui.ContainerPadPage}, l.Primary()),\n")
		sb.WriteString("\t\t\tmarketingFooter(ctx),\n")
		sb.WriteString("\t\t)\n")
		sb.WriteString("\t})\n")
	}
	if appSpecNeedsToasts(bp) {
		sb.WriteString("\t{\n")
		sb.WriteString("\t\tstack := preset.ToastStack(\"app-toasts\").Build()\n")
		sb.WriteString("\t\twidget.Mount(fwApp.Router(), &stack)\n")
		sb.WriteString("\t}\n")
	}
	if bp.App.Auth.Enabled {
		sb.WriteString("\t{\n")
		if bp.App.Auth.DevMode {
			sb.WriteString("\t\t// WARNING: auth runs in DEV MODE: HTTP-friendly cookies (no\n")
			sb.WriteString("\t\t// Secure flag, plain session_id name) and a per-process JWT\n")
			sb.WriteString("\t\t// secret minted at startup. Do NOT deploy like this: set\n")
			sb.WriteString("\t\t// `dev_mode: false` and `jwt_secret` under app.auth in the\n")
			sb.WriteString("\t\t// app spec, serve over HTTPS, then regenerate.\n")
			sb.WriteString("\t\tauthCfg := auth.AuthConfig{DevMode: true")
		} else {
			sb.WriteString("\t\t// Production auth defaults: Secure __Host-session cookie.\n")
			sb.WriteString("\t\t// Requires HTTPS end-to-end: over plain HTTP the browser\n")
			sb.WriteString("\t\t// never echoes the cookie back and login silently breaks.\n")
			sb.WriteString("\t\tauthCfg := auth.AuthConfig{DevMode: false")
		}
		if bp.App.Auth.BasePath != "" {
			sb.WriteString(fmt.Sprintf(", BasePath: %q", bp.App.Auth.BasePath))
		}
		sb.WriteString(", JWTSecret: os.Getenv(\"JWT_SECRET\")")
		sb.WriteString("}\n")
		sb.WriteString("\t\tauthCfg.UserStore = auth.NewEntityUserStore(db, \"auth_users\")\n")
		sb.WriteString("\t\tauthCfg.SessionStore = auth.NewEntitySessionStore(db, \"auth_sessions\")\n")
		sb.WriteString("\t\tauthMgr = auth.New(authCfg)\n")
		sb.WriteString("\t\tauthMgr.Use(auth.NewCorePlugin())\n")
		sb.WriteString("\t\tif err := authMgr.Init(fwApp); err != nil {\n\t\t\tlog.Fatal(err)\n\t\t}\n")
		sb.WriteString(fmt.Sprintf("\t\tauth.SetDefaultLoginErrorPath(%q)\n", appSpecLoginRoute(bp)))
		if route, ok := appSpecSignupRoute(bp); ok {
			sb.WriteString(fmt.Sprintf("\t\tauth.SetDefaultRegisterErrorPath(%q)\n", route))
		}
		if bp.App.Admin.SeedEmail != "" && bp.App.Admin.SeedPassword != "" {
			sb.WriteString("\t\t// Bootstrap the admin account after auto-migration. The hook runs\n")
			sb.WriteString("\t\t// before the server accepts traffic and returns errors to Start,\n")
			sb.WriteString("\t\t// so a fresh database can never fail silently.\n")
			sb.WriteString("\t\tfwApp.WithSeed(func(ctx context.Context) error {\n")
			adminRole := bp.App.Admin.Role
			if adminRole == "" {
				adminRole = "admin"
			}
			sb.WriteString(fmt.Sprintf("\t\t\tu, _, err := authCfg.UserStore.FindByEmail(ctx, %q)\n", bp.App.Admin.SeedEmail))
			sb.WriteString("\t\t\tif err == nil {\n")
			sb.WriteString("\t\t\t\t// An admin seeded before email_verified existed reads as\n")
			sb.WriteString("\t\t\t\t// unverified. Only an account holding the admin role came\n")
			sb.WriteString("\t\t\t\t// from this seed; one without it was registered by someone\n")
			sb.WriteString("\t\t\t\t// else and stays unproven.\n")
			sb.WriteString(fmt.Sprintf("\t\t\t\tif v, ok := authCfg.UserStore.(auth.EmailVerifier); ok && slices.Contains(u.GetRoles(), %q) {\n", adminRole))
			sb.WriteString("\t\t\t\t\tif err := v.MarkEmailVerified(ctx, u.GetID()); err != nil {\n")
			sb.WriteString("\t\t\t\t\t\treturn fmt.Errorf(\"verify bootstrap admin email: %w\", err)\n")
			sb.WriteString("\t\t\t\t\t}\n")
			sb.WriteString("\t\t\t\t}\n")
			sb.WriteString("\t\t\t\treturn nil\n")
			sb.WriteString("\t\t\t}\n")
			sb.WriteString("\t\t\tif err != auth.ErrUserNotFound {\n\t\t\t\treturn fmt.Errorf(\"find bootstrap admin: %w\", err)\n\t\t\t}\n")
			sb.WriteString("\t\t\t// Only a genuinely fresh database (admin absent) needs the seed\n")
			sb.WriteString("\t\t\t// password; an already-seeded deployment boots without it.\n")
			sb.WriteString("\t\t\tseedPw := os.Getenv(\"ADMIN_SEED_PASSWORD\")\n")
			sb.WriteString("\t\t\tif seedPw == \"\" {\n\t\t\t\treturn fmt.Errorf(\"ADMIN_SEED_PASSWORD is not set: admin %q cannot be seeded on a fresh database\", " + fmt.Sprintf("%q", bp.App.Admin.SeedEmail) + ")\n\t\t\t}\n")
			sb.WriteString("\t\t\th, err := auth.HashPassword(seedPw)\n")
			sb.WriteString("\t\t\tif err != nil {\n\t\t\t\treturn fmt.Errorf(\"hash bootstrap admin password: %w\", err)\n\t\t\t}\n")
			seedRoles := appSpecSeedAdminRoles(bp)
			sb.WriteString(fmt.Sprintf("\t\t\tu, err = authCfg.UserStore.CreateUser(ctx, %q, h, []string{%q, %q})\n", bp.App.Admin.SeedEmail, seedRoles[0], seedRoles[1]))
			sb.WriteString("\t\t\tif err != nil && err != auth.ErrEmailTaken {\n")
			sb.WriteString("\t\t\t\treturn fmt.Errorf(\"create bootstrap admin: %w\", err)\n")
			sb.WriteString("\t\t\t}\n")
			sb.WriteString("\t\t\t// The operator chose this address, so it counts as proven.\n")
			sb.WriteString("\t\t\t// Left unverified, the first magic link to it would claim\n")
			sb.WriteString("\t\t\t// the account and clear the seeded password.\n")
			sb.WriteString("\t\t\tif v, ok := authCfg.UserStore.(auth.EmailVerifier); ok && u != nil {\n")
			sb.WriteString("\t\t\t\tif err := v.MarkEmailVerified(ctx, u.GetID()); err != nil {\n")
			sb.WriteString("\t\t\t\t\treturn fmt.Errorf(\"verify bootstrap admin email: %w\", err)\n")
			sb.WriteString("\t\t\t\t}\n")
			sb.WriteString("\t\t\t}\n")
			sb.WriteString("\t\t\treturn nil\n")
			sb.WriteString("\t\t})\n")
		}
		sb.WriteString("\t\t// Resolve the session cookie to a user on every request so\n")
		sb.WriteString("\t\t// owner/access-scoped CRUD sees the logged-in user. Without\n")
		sb.WriteString("\t\t// this, authorized requests fail closed (401) just like\n")
		sb.WriteString("\t\t// anonymous ones.\n")
		sb.WriteString("\t\tfwApp.Use(auth.SessionMiddleware(authMgr))\n")
		if roleNav {
			sb.WriteString("\t\tui.SetRolesExtractor(access.RequestUserRoles)\n")
		}
		if appSpecHasEntityAccess(bp) {
			adminRole := bp.App.Admin.Role
			if adminRole == "" {
				adminRole = "admin"
			}
			sb.WriteString("\t\t// Entities declare `access:` permissions; install a RolePolicy so the\n")
			sb.WriteString("\t\t// signed-in user's roles resolve to those permissions on the gated\n")
			sb.WriteString("\t\t// CRUD API. The admin role holds the wildcard (full access, the same\n")
			sb.WriteString("\t\t// surface the back-office manages). Add finer per-role Grants here,\n")
			sb.WriteString("\t\t// OR from a new file that appends to rolePolicy: both are additive\n")
			sb.WriteString("\t\t// now that rolePolicy is package-level. Without this, every write 403s.\n")
			sb.WriteString("\t\trolePolicy = access.NewRolePolicy()\n")
			sb.WriteString(fmt.Sprintf("\t\trolePolicy.Grant(%q, access.Wildcard)\n", adminRole))
			sb.WriteString("\t\tfwApp.Use(access.Middleware(rolePolicy, access.RequestUserRoles))\n")
		}
		sb.WriteString("\t\t// auth.CSRF is intentionally NOT mounted: this generated surface\n")
		sb.WriteString("\t\t// is JSON-first (REST CRUD + /mcp), and the CSRF middleware 403s\n")
		sb.WriteString("\t\t// any unsafe-method request that doesn't echo the csrf cookie as\n")
		sb.WriteString("\t\t// an X-CSRF-Token header, which plain JSON/MCP clients don't.\n")
		sb.WriteString("\t\t// Session cookies are SameSite=Strict, so cross-site form posts\n")
		sb.WriteString("\t\t// don't carry the session in modern browsers. If you add browser\n")
		sb.WriteString("\t\t// HTML forms, mount auth.CSRF: see `gofastr docs app-spec`\n")
		sb.WriteString("\t\t// (Auth section) and `gofastr docs auth`.\n")
		sb.WriteString("\t}\n")
	}
	sb.WriteString("\tappUI = fwApp.EntityUI(withViewStubs(fwApp, appExtensions))\n")
	sb.WriteString("\tmountGenerated(fwApp, site, db)\n")
	for _, item := range bp.Middleware {
		if !project.IsGoIdentifier(appspec.ToCamelCase(item.Name)) {
			continue
		}
		sb.WriteString(fmt.Sprintf("\tfwApp.Use(%sMiddleware)\n", appspec.ToCamelCase(item.Name)))
	}
	for _, item := range bp.Plugins {
		if !project.IsGoIdentifier(appspec.ToCamelCase(item.Name)) {
			continue
		}
		sb.WriteString(fmt.Sprintf("\tfwApp.RegisterPlugin(%sPlugin{})\n", appspec.ToCamelCase(item.Name)))
	}
	if len(bp.Nav) > 0 {
		sb.WriteString("\t_ = routerMounter{}\n")
	}
	sb.WriteString("}\n\n")
	if len(bp.Nav) > 0 {
		sb.WriteString("// routerMounter adapts framework's *router.Router to ui.WidgetMounter.\n")
		sb.WriteString("type routerMounter struct{ r *router.Router }\n\n")
		sb.WriteString("func (m routerMounter) MountWidget(def *widget.Definition) {\n")
		sb.WriteString("\twidget.Mount(m.r, def)\n")
		sb.WriteString("}\n")
	}
	return appSpecChromeWithPhrases(sb.String(), bp.PhraseCollector())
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
