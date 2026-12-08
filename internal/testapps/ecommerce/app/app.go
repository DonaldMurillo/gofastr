//gofastr:generated generator=app kind=scaffold version=dev sum=3199dbc046c4796b

package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"slices"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// The words this file says, in English. The app's catalog
// (locales/*.json) translates them by key.
var (
	chromeTextHome       = i18n.Define("shopfront.chrome.home", "Home")
	chromeTextProducts   = i18n.Define("shopfront.chrome.products", "Products")
	chromeTextCategories = i18n.Define("shopfront.chrome.categories", "Categories")
	chromeTextOrders     = i18n.Define("shopfront.chrome.orders", "Orders")
	chromeTextReviews    = i18n.Define("shopfront.chrome.reviews", "Reviews")
	chromeTextSignIn     = i18n.Define("shopfront.chrome.sign_in", "Sign in")
)

const (
	appName   = "ShopFront"
	appModule = "github.com/DonaldMurillo/gofastr/internal/testapps/ecommerce"
	dbDriver  = "sqlite"
	dbURL     = "file:shop.db"
	staticDir = ""
	apiPrefix = "api"
)

// guestPolicy gates a guest-only screen (login / signup): a
// signed-in visitor is redirected to the app instead of seeing a sign-in
// form they're already past.
func guestPolicy(appHome string) app.Policy {
	return app.PolicyFunc(func(ctx context.Context) app.Decision {
		if u, ok := handler.GetUser(ctx); ok && u != nil {
			return decide.Redirect(appHome)
		}
		return decide.Allow()
	})
}

func appTheme() style.Theme {
	theme := style.DefaultTheme()
	theme.Colors.Background.Value = "#F8FAFC"
	theme.Colors.Border.Value = "#E2E8F0"
	theme.Colors.Danger.Value = "#B91C1C"
	theme.Colors.Primary.Value = "#2563EB"
	theme.Colors.PrimaryFg.Value = "#FFFFFF"
	theme.Colors.Secondary.Value = "#F59E0B"
	theme.Colors.Success.Value = "#10B981"
	theme.Colors.Surface.Value = "#FFFFFF"
	theme.Colors.Text.Value = "#0F172A"
	theme.Colors.TextMuted.Value = "#475569"
	theme.Colors.Warning.Value = "#F59E0B"
	return theme
}

// fontFaceCSS holds the @font-face rules for the app's fonts, shared by
// the UI host and the admin battery so every surface loads identical fonts.
// Drop the matching woff2 files into <static>/fonts/.
var fontFaceCSS = style.FontFaceCSS("")

// sidebarConfig returns the navigation sidebar configuration.
func sidebarConfig(ctx context.Context) ui.SidebarConfig {
	cfg := ui.SidebarConfig{Ctx: ctx, Title: "ShopFront", Items: []ui.SidebarItem{
		{Label: chromeTextHome.Text(ctx), Href: "/", Icon: ui.Icon("home", ui.IconConfig{})},
		{Label: chromeTextProducts.Text(ctx), Href: "/products", Icon: ui.Icon("package", ui.IconConfig{})},
		{Label: chromeTextCategories.Text(ctx), Href: "/categories", Icon: ui.Icon("folder", ui.IconConfig{})},
		{Label: chromeTextOrders.Text(ctx), Href: "/orders", Icon: ui.Icon("shopping-cart", ui.IconConfig{})},
		{Label: chromeTextReviews.Text(ctx), Href: "/reviews", Icon: ui.Icon("star", ui.IconConfig{})},
	}}
	var authAction render.HTML
	if u, ok := handler.GetUser(ctx); ok && u != nil {
		authAction = ui.SignOut(ui.SignOutConfig{Ctx: ctx, Next: "/"})
	} else {
		authAction = ui.LinkButton(ui.LinkButtonConfig{Label: chromeTextSignIn.Text(ctx), Href: "/login", Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall})
	}
	cfg.Footer = authAction
	return cfg
}

var (
	appLayout *app.Layout
)

var (
	// authMgr is the app's auth manager, set by registerAuth when
	// auth is enabled. Read it from a new file (e.g. to wire admin.Config.Auth).
	authMgr *auth.AuthManager
	// rolePolicy is the app's RBAC policy, set by registerAuth when an
	// entity declares access: permissions. Read it from a new file (e.g. to
	// wire admin.Config.Policy or append finer-grained grants).
	rolePolicy *access.RolePolicy
)

var appUI *entityui.UI

// RegisterGenerated wires generated screens, endpoints, middleware, and plugins.
// It returns the auth battery's setup error for buildApp to return.
func RegisterGenerated(fwApp *framework.App, site *app.App, db *sql.DB) error {
	if site == nil {
		site = app.NewApp("ShopFront")
	}
	site.WithTheme(appTheme())
	sbComponent := app.NewContextComponent(func(ctx context.Context) render.HTML {
		html, _ := component.SafeRenderCtx(ctx, ui.Sidebar(sidebarConfig(ctx)))
		return html
	})
	appLayout = app.NewLayout("app", app.LayoutSpec{}, func(ctx context.Context, l *app.LayoutTree) render.HTML {
		nav, _ := component.SafeRenderCtx(ctx, sbComponent)
		return ui.Stack(ui.StackConfig{Screen: true, Gap: ui.GapNone},
			ui.ContentRow(ui.ContentRowConfig{Ctx: ctx, Sidebar: nav}, l.Primary()))
	})
	site.SetDefaultLayout(appLayout)
	ui.MountSidebarFunc(routerMounter{fwApp.Router()}, sidebarConfig)
	{
		stack := preset.ToastStack("app-toasts").Build()
		widget.Mount(fwApp.Router(), &stack)
	}
	if err := registerAuth(fwApp, db); err != nil {
		return err
	}
	appUI = fwApp.EntityUI(withViewStubs(fwApp, appExtensions))
	mountGenerated(fwApp, site, db)
	fwApp.Use(RequestLoggerMiddleware)
	fwApp.RegisterPlugin(AnalyticsPlugin{})
	_ = routerMounter{}
	return nil
}

// registerAuth sets up sign-in: users and sessions in db, and the
// middleware that resolves the session on every request.
func registerAuth(fwApp *framework.App, db *sql.DB) error {
	// WARNING: auth runs in DEV MODE: HTTP-friendly cookies (no
	// Secure flag, plain session_id name) and a per-process JWT
	// secret minted at startup. Do NOT deploy like this: set
	// `dev_mode: false` and `jwt_secret` under app.auth in the
	// app spec, serve over HTTPS, then regenerate.
	authCfg := auth.AuthConfig{DevMode: true, JWTSecret: os.Getenv("JWT_SECRET")}
	authCfg.UserStore = auth.NewEntityUserStore(db, "auth_users")
	authCfg.SessionStore = auth.NewEntitySessionStore(db, "auth_sessions")
	authMgr = auth.New(authCfg)
	authMgr.Use(auth.NewCorePlugin())
	if err := authMgr.Init(fwApp); err != nil {
		return err
	}
	auth.SetDefaultLoginErrorPath("/login")
	// Bootstrap the admin account after auto-migration. The hook runs
	// before the server accepts traffic and returns errors to Start,
	// so a fresh database can never fail silently.
	fwApp.WithSeed(func(ctx context.Context) error { return seedBootstrapAdmin(ctx, authCfg.UserStore) })
	// Resolve the session cookie to a user on every request so
	// owner/access-scoped CRUD sees the logged-in user. Without
	// this, authorized requests fail closed (401) just like
	// anonymous ones.
	fwApp.Use(auth.SessionMiddleware(authMgr))
	// Entities declare `access:` permissions; install a RolePolicy so the
	// signed-in user's roles resolve to those permissions on the gated
	// CRUD API. The admin role holds the wildcard (full access, the same
	// surface the back-office manages). Add finer per-role Grants here,
	// OR from a new file that appends to rolePolicy: both are additive
	// now that rolePolicy is package-level. Without this, every write 403s.
	rolePolicy = access.NewRolePolicy()
	if err := rolePolicy.Grant("admin", access.Wildcard); err != nil {
		return err
	}
	fwApp.Use(access.Middleware(rolePolicy, access.RequestUserRoles))
	// auth.CSRF is intentionally NOT mounted: this generated surface
	// is JSON-first (REST CRUD + /mcp), and the CSRF middleware 403s
	// any unsafe-method request that doesn't echo the csrf cookie as
	// an X-CSRF-Token header, which plain JSON/MCP clients don't.
	// Session cookies are SameSite=Strict, so cross-site form posts
	// don't carry the session in modern browsers. If you add browser
	// HTML forms, mount auth.CSRF: see `gofastr docs app-spec`
	// (Auth section) and `gofastr docs auth`.
	return nil
}

// seedBootstrapAdmin creates the admin account on a fresh database and
// marks its email verified.
func seedBootstrapAdmin(ctx context.Context, users auth.UserStore) error {
	u, _, err := users.FindByEmail(ctx, "admin@shop.example")
	if err == nil {
		// An admin seeded before email_verified existed reads as
		// unverified. Only an account holding the admin role came
		// from this seed; one without it was registered by someone
		// else and stays unproven.
		if !slices.Contains(u.GetRoles(), "admin") {
			return nil
		}
		return verifyBootstrapAdmin(ctx, users, u)
	}
	if err != auth.ErrUserNotFound {
		return fmt.Errorf("find bootstrap admin: %w", err)
	}
	// Only a genuinely fresh database (admin absent) needs the seed
	// password; an already-seeded deployment boots without it.
	seedPw := os.Getenv("ADMIN_SEED_PASSWORD")
	if seedPw == "" {
		return fmt.Errorf("ADMIN_SEED_PASSWORD is not set: admin %q cannot be seeded on a fresh database", "admin@shop.example")
	}
	h, err := auth.HashPassword(seedPw)
	if err != nil {
		return fmt.Errorf("hash bootstrap admin password: %w", err)
	}
	u, err = users.CreateUser(ctx, "admin@shop.example", h, []string{"admin", "user"})
	if err != nil && err != auth.ErrEmailTaken {
		return fmt.Errorf("create bootstrap admin: %w", err)
	}
	if u == nil {
		return nil
	}
	// The operator chose this address, so it counts as proven.
	// Left unverified, the first magic link to it would claim
	// the account and clear the seeded password.
	return verifyBootstrapAdmin(ctx, users, u)
}

// verifyBootstrapAdmin marks the admin's email verified when the user
// store records verification.
func verifyBootstrapAdmin(ctx context.Context, users auth.UserStore, u auth.User) error {
	v, ok := users.(auth.EmailVerifier)
	if !ok {
		return nil
	}
	if err := v.MarkEmailVerified(ctx, u.GetID()); err != nil {
		return fmt.Errorf("verify bootstrap admin email: %w", err)
	}
	return nil
}

// routerMounter adapts framework's *router.Router to ui.WidgetMounter.
type routerMounter struct{ r *router.Router }

func (m routerMounter) MountWidget(def *widget.Definition) {
	widget.Mount(m.r, def)
}
