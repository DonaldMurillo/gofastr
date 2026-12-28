package appgen

import (
	"cmp"
	"fmt"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
)

func (g *shellGen) writeRegisterGenerated() {
	sb := &g.sb
	sb.WriteString("// RegisterGenerated wires generated screens, endpoints, middleware, and plugins.\n")
	if g.auth {
		sb.WriteString("// It returns the auth battery's setup error for buildApp to return.\n")
	}
	sb.WriteString("func RegisterGenerated(fwApp *framework.App, site *app.App, db *sql.DB) error {\n")
	sb.WriteString("\tif site == nil {\n")
	sb.WriteString(fmt.Sprintf("\t\tsite = app.NewApp(%q)\n", g.name))
	sb.WriteString("\t}\n")
	if appspec.AppSpecHasTheme(g.bp.App) {
		sb.WriteString("\tsite.WithTheme(appTheme())\n")
	} else if g.hasMarketing {
		sb.WriteString("\tsite.WithTheme(theme.Default().Extend(siteheader.Tokens))\n")
	}
	g.writeAppLayout()
	g.writeMarketingLayout()
	if appSpecNeedsToasts(g.bp) {
		sb.WriteString("\t{\n")
		sb.WriteString("\t\tstack := preset.ToastStack(\"app-toasts\").Build()\n")
		sb.WriteString("\t\twidget.Mount(fwApp.Router(), &stack)\n")
		sb.WriteString("\t}\n")
	}
	if g.auth {
		sb.WriteString("\tif err := registerAuth(fwApp, db); err != nil {\n\t\treturn err\n\t}\n")
	}
	sb.WriteString("\tappUI = fwApp.EntityUI(withViewStubs(fwApp, appExtensions))\n")
	sb.WriteString("\tmountGenerated(fwApp, site, db)\n")
	g.writeExtensionUses()
	if len(g.bp.Nav) > 0 {
		sb.WriteString("\t_ = routerMounter{}\n")
	}
	sb.WriteString("\treturn nil\n")
	sb.WriteString("}\n\n")
}

func (g *shellGen) writeAppLayout() {
	if len(g.bp.Nav) == 0 {
		return
	}
	sb := &g.sb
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

func (g *shellGen) writeMarketingLayout() {
	if !g.hasMarketing {
		return
	}
	sb := &g.sb
	sb.WriteString("\tmarketingLayout = app.NewLayout(\"marketing\", app.LayoutSpec{}, func(ctx context.Context, l *app.LayoutTree) render.HTML {\n")
	sb.WriteString("\t\theader, _ := component.SafeRenderCtx(ctx, app.NewContextComponent(marketingHeader))\n")
	sb.WriteString("\t\treturn ui.Stack(ui.StackConfig{Screen: true, StickyHeader: true, Gap: ui.GapNone},\n")
	sb.WriteString("\t\t\theader,\n")
	sb.WriteString("\t\t\tui.Container(ui.ContainerConfig{Width: ui.ContainerPage, Pad: ui.ContainerPadPage}, l.Primary()),\n")
	sb.WriteString("\t\t\tmarketingFooter(ctx),\n")
	sb.WriteString("\t\t)\n")
	sb.WriteString("\t})\n")
}

func (g *shellGen) writeExtensionUses() {
	for _, item := range g.bp.Middleware {
		if name := appspec.ToCamelCase(item.Name); project.IsGoIdentifier(name) {
			g.sb.WriteString(fmt.Sprintf("\tfwApp.Use(%sMiddleware)\n", name))
		}
	}
	for _, item := range g.bp.Plugins {
		if name := appspec.ToCamelCase(item.Name); project.IsGoIdentifier(name) {
			g.sb.WriteString(fmt.Sprintf("\tfwApp.RegisterPlugin(%sPlugin{})\n", name))
		}
	}
}

// writeRegisterAuth emits registerAuth, which sets up the auth battery
// and returns its Init error instead of ending the process.
func (g *shellGen) writeRegisterAuth() {
	if !g.auth {
		return
	}
	sb := &g.sb
	sb.WriteString("// registerAuth sets up sign-in: users and sessions in db, and the\n")
	sb.WriteString("// middleware that resolves the session on every request.\n")
	sb.WriteString("func registerAuth(fwApp *framework.App, db *sql.DB) error {\n")
	g.writeAuthConfig()
	sb.WriteString("\tauthCfg.UserStore = auth.NewEntityUserStore(db, \"auth_users\")\n")
	sb.WriteString("\tauthCfg.SessionStore = auth.NewEntitySessionStore(db, \"auth_sessions\")\n")
	sb.WriteString("\tauthMgr = auth.New(authCfg)\n")
	sb.WriteString("\tauthMgr.Use(auth.NewCorePlugin())\n")
	sb.WriteString("\tif err := authMgr.Init(fwApp); err != nil {\n\t\treturn err\n\t}\n")
	sb.WriteString(fmt.Sprintf("\tauth.SetDefaultLoginErrorPath(%q)\n", appSpecLoginRoute(g.bp)))
	if route, ok := appSpecSignupRoute(g.bp); ok {
		sb.WriteString(fmt.Sprintf("\tauth.SetDefaultRegisterErrorPath(%q)\n", route))
	}
	if g.adminSeed {
		sb.WriteString("\t// Bootstrap the admin account after auto-migration. The hook runs\n")
		sb.WriteString("\t// before the server accepts traffic and returns errors to Start,\n")
		sb.WriteString("\t// so a fresh database can never fail silently.\n")
		sb.WriteString("\tfwApp.WithSeed(func(ctx context.Context) error { return seedBootstrapAdmin(ctx, authCfg.UserStore) })\n")
	}
	sb.WriteString("\t// Resolve the session cookie to a user on every request so\n")
	sb.WriteString("\t// owner/access-scoped CRUD sees the logged-in user. Without\n")
	sb.WriteString("\t// this, authorized requests fail closed (401) just like\n")
	sb.WriteString("\t// anonymous ones.\n")
	sb.WriteString("\tfwApp.Use(auth.SessionMiddleware(authMgr))\n")
	if g.roleNav {
		sb.WriteString("\tui.SetRolesExtractor(access.RequestUserRoles)\n")
	}
	g.writeRolePolicy()
	sb.WriteString("\t// auth.CSRF is intentionally NOT mounted: this generated surface\n")
	sb.WriteString("\t// is JSON-first (REST CRUD + /mcp), and the CSRF middleware 403s\n")
	sb.WriteString("\t// any unsafe-method request that doesn't echo the csrf cookie as\n")
	sb.WriteString("\t// an X-CSRF-Token header, which plain JSON/MCP clients don't.\n")
	sb.WriteString("\t// Session cookies are SameSite=Strict, so cross-site form posts\n")
	sb.WriteString("\t// don't carry the session in modern browsers. If you add browser\n")
	sb.WriteString("\t// HTML forms, mount auth.CSRF: see `gofastr docs app-spec`\n")
	sb.WriteString("\t// (Auth section) and `gofastr docs auth`.\n")
	sb.WriteString("\treturn nil\n")
	sb.WriteString("}\n\n")
}

func (g *shellGen) writeAuthConfig() {
	sb := &g.sb
	if g.bp.App.Auth.DevMode {
		sb.WriteString("\t// WARNING: auth runs in DEV MODE: HTTP-friendly cookies (no\n")
		sb.WriteString("\t// Secure flag, plain session_id name) and a per-process JWT\n")
		sb.WriteString("\t// secret minted at startup. Do NOT deploy like this: set\n")
		sb.WriteString("\t// `dev_mode: false` and `jwt_secret` under app.auth in the\n")
		sb.WriteString("\t// app spec, serve over HTTPS, then regenerate.\n")
		sb.WriteString("\tauthCfg := auth.AuthConfig{DevMode: true")
	} else {
		sb.WriteString("\t// Production auth defaults: Secure __Host-session cookie.\n")
		sb.WriteString("\t// Requires HTTPS end-to-end: over plain HTTP the browser\n")
		sb.WriteString("\t// never echoes the cookie back and login silently breaks.\n")
		sb.WriteString("\tauthCfg := auth.AuthConfig{DevMode: false")
	}
	if g.bp.App.Auth.BasePath != "" {
		sb.WriteString(fmt.Sprintf(", BasePath: %q", g.bp.App.Auth.BasePath))
	}
	sb.WriteString(", JWTSecret: os.Getenv(\"JWT_SECRET\")")
	sb.WriteString("}\n")
}

func (g *shellGen) writeRolePolicy() {
	if !g.rbac {
		return
	}
	sb := &g.sb
	sb.WriteString("\t// Entities declare `access:` permissions; install a RolePolicy so the\n")
	sb.WriteString("\t// signed-in user's roles resolve to those permissions on the gated\n")
	sb.WriteString("\t// CRUD API. The admin role holds the wildcard (full access, the same\n")
	sb.WriteString("\t// surface the back-office manages). Add finer per-role Grants here,\n")
	sb.WriteString("\t// OR from a new file that appends to rolePolicy: both are additive\n")
	sb.WriteString("\t// now that rolePolicy is package-level. Without this, every write 403s.\n")
	sb.WriteString("\trolePolicy = access.NewRolePolicy()\n")
	sb.WriteString(fmt.Sprintf("\tif err := rolePolicy.Grant(%q, access.Wildcard); err != nil {\n\t\treturn err\n\t}\n", cmp.Or(g.bp.App.Admin.Role, "admin")))
	sb.WriteString("\tfwApp.Use(access.Middleware(rolePolicy, access.RequestUserRoles))\n")
}

// writeSeedBootstrapAdmin emits the admin seed as two named functions, so
// the generated registerAuth stays a flat list of setup calls.
func (g *shellGen) writeSeedBootstrapAdmin() {
	if !g.adminSeed {
		return
	}
	sb := &g.sb
	email := g.bp.App.Admin.SeedEmail
	roles := appSpecSeedAdminRoles(g.bp)
	sb.WriteString("// seedBootstrapAdmin creates the admin account on a fresh database and\n")
	sb.WriteString("// marks its email verified.\n")
	sb.WriteString("func seedBootstrapAdmin(ctx context.Context, users auth.UserStore) error {\n")
	sb.WriteString(fmt.Sprintf("\tu, _, err := users.FindByEmail(ctx, %q)\n", email))
	sb.WriteString("\tif err == nil {\n")
	sb.WriteString("\t\t// An admin seeded before email_verified existed reads as\n")
	sb.WriteString("\t\t// unverified. Only an account holding the admin role came\n")
	sb.WriteString("\t\t// from this seed; one without it was registered by someone\n")
	sb.WriteString("\t\t// else and stays unproven.\n")
	sb.WriteString(fmt.Sprintf("\t\tif !slices.Contains(u.GetRoles(), %q) {\n", cmp.Or(g.bp.App.Admin.Role, "admin")))
	sb.WriteString("\t\t\treturn nil\n")
	sb.WriteString("\t\t}\n")
	sb.WriteString("\t\treturn verifyBootstrapAdmin(ctx, users, u)\n")
	sb.WriteString("\t}\n")
	sb.WriteString("\tif err != auth.ErrUserNotFound {\n\t\treturn fmt.Errorf(\"find bootstrap admin: %w\", err)\n\t}\n")
	sb.WriteString("\t// Only a genuinely fresh database (admin absent) needs the seed\n")
	sb.WriteString("\t// password; an already-seeded deployment boots without it.\n")
	sb.WriteString("\tseedPw := os.Getenv(\"ADMIN_SEED_PASSWORD\")\n")
	sb.WriteString(fmt.Sprintf("\tif seedPw == \"\" {\n\t\treturn fmt.Errorf(\"ADMIN_SEED_PASSWORD is not set: admin %%q cannot be seeded on a fresh database\", %q)\n\t}\n", email))
	sb.WriteString("\th, err := auth.HashPassword(seedPw)\n")
	sb.WriteString("\tif err != nil {\n\t\treturn fmt.Errorf(\"hash bootstrap admin password: %w\", err)\n\t}\n")
	sb.WriteString(fmt.Sprintf("\tu, err = users.CreateUser(ctx, %q, h, []string{%q, %q})\n", email, roles[0], roles[1]))
	sb.WriteString("\tif err != nil && err != auth.ErrEmailTaken {\n")
	sb.WriteString("\t\treturn fmt.Errorf(\"create bootstrap admin: %w\", err)\n")
	sb.WriteString("\t}\n")
	sb.WriteString("\tif u == nil {\n\t\treturn nil\n\t}\n")
	sb.WriteString("\t// The operator chose this address, so it counts as proven.\n")
	sb.WriteString("\t// Left unverified, the first magic link to it would claim\n")
	sb.WriteString("\t// the account and clear the seeded password.\n")
	sb.WriteString("\treturn verifyBootstrapAdmin(ctx, users, u)\n")
	sb.WriteString("}\n\n")
	sb.WriteString("// verifyBootstrapAdmin marks the admin's email verified when the user\n")
	sb.WriteString("// store records verification.\n")
	sb.WriteString("func verifyBootstrapAdmin(ctx context.Context, users auth.UserStore, u auth.User) error {\n")
	sb.WriteString("\tv, ok := users.(auth.EmailVerifier)\n")
	sb.WriteString("\tif !ok {\n\t\treturn nil\n\t}\n")
	sb.WriteString("\tif err := v.MarkEmailVerified(ctx, u.GetID()); err != nil {\n")
	sb.WriteString("\t\treturn fmt.Errorf(\"verify bootstrap admin email: %w\", err)\n")
	sb.WriteString("\t}\n")
	sb.WriteString("\treturn nil\n")
	sb.WriteString("}\n\n")
}

func (g *shellGen) writeRouterMounter() {
	if len(g.bp.Nav) == 0 {
		return
	}
	g.sb.WriteString("// routerMounter adapts framework's *router.Router to ui.WidgetMounter.\n")
	g.sb.WriteString("type routerMounter struct{ r *router.Router }\n\n")
	g.sb.WriteString("func (m routerMounter) MountWidget(def *widget.Definition) {\n")
	g.sb.WriteString("\twidget.Mount(m.r, def)\n")
	g.sb.WriteString("}\n")
}
