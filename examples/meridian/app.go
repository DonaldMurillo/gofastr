package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"os"
	"slices"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/examples/meridian/sitefooter"
	"github.com/DonaldMurillo/gofastr/examples/meridian/siteheader"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	fwimage "github.com/DonaldMurillo/gofastr/framework/image"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// The words this file says, in English. The app's catalog
// (locales/*.json) translates them by key.
var (
	chromeTextPricing       = i18n.Define("meridian.chrome.pricing", "Pricing")
	chromeTextAbout         = i18n.Define("meridian.chrome.about", "About")
	chromeTextDashboard     = i18n.Define("meridian.chrome.dashboard", "Dashboard")
	chromeTextSignIn        = i18n.Define("meridian.chrome.sign_in", "Sign in")
	chromeTextTerms         = i18n.Define("meridian.chrome.terms", "Terms")
	chromeTextPrivacy       = i18n.Define("meridian.chrome.privacy", "Privacy")
	chromeTextProduct       = i18n.Define("meridian.chrome.product", "Product")
	chromeTextCompany       = i18n.Define("meridian.chrome.company", "Company")
	chromeTextLegal         = i18n.Define("meridian.chrome.legal", "Legal")
	chromeTextOverview      = i18n.Define("meridian.chrome.overview", "Overview")
	chromeTextCustomers     = i18n.Define("meridian.chrome.customers", "Customers")
	chromeTextSubscriptions = i18n.Define("meridian.chrome.subscriptions", "Subscriptions")
	chromeTextInvoices      = i18n.Define("meridian.chrome.invoices", "Invoices")
	chromeTextWebhooks      = i18n.Define("meridian.chrome.webhooks", "Webhooks")
	chromeTextAdmin         = i18n.Define("meridian.chrome.admin", "Admin")
)

const (
	appName   = "Meridian"
	appModule = "github.com/DonaldMurillo/gofastr/examples/meridian"
	dbDriver  = "sqlite"
	dbURL     = "file:meridian.db"
	staticDir = "static"
	apiPrefix = "api"
)

// appBaseCSS is an owned extension point for app-specific base CSS.
// It's empty by default: every generated surface composes framework/ui
// components and core-ui/app layouts that ship their own CSS, so the
// generated app ships no bespoke styling. Add app CSS here or in static/app.css.
func appBaseCSS() string {
	return ""
}

// authPolicy gates a screen: redirect an anonymous visitor to the login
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

// marketingHeader / Footer wrap the public marketing layout. Both are
// Meridian's own packages (siteheader, sitefooter): their Go, their
// owned style sheets, every dimension a theme token — not framework
// components. The header is the banner landmark itself and a direct
// child of the page-tall stack, so it stays pinned for the page.
func marketingHeader(ctx context.Context) render.HTML {
	links := []siteheader.Link{{Label: chromeTextPricing.Text(ctx), Href: "/pricing"}, {Label: chromeTextAbout.Text(ctx), Href: "/about"}}
	var actions, persistent render.HTML
	if u, ok := handler.GetUser(ctx); ok && u != nil {
		links = append(links, siteheader.Link{Label: chromeTextDashboard.Text(ctx), Href: "/app"})
		actions = ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter, NoWrap: true}, ui.SignOut(ui.SignOutConfig{Ctx: ctx, Next: "/"}), ui.ThemeToggle(ui.ThemeToggleConfig{Ctx: ctx, Variant: ui.ThemeToggleIcon}))
	} else {
		// Sign in is the journey-critical CTA: it rides the header's
		// persistent slot, so it stays in the bar on phones instead of
		// folding into the menu.
		persistent = ui.LinkButton(ui.LinkButtonConfig{Label: chromeTextSignIn.Text(ctx), Href: "/login", Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall})
		actions = ui.ThemeToggle(ui.ThemeToggleConfig{Ctx: ctx, Variant: ui.ThemeToggleIcon})
	}
	return siteheader.Render(siteheader.Config{
		Ctx:        ctx,
		Name:       appName,
		Links:      links,
		Persistent: persistent,
		Actions:    actions,
	})
}

// marketingFooter is the site's colophon: the wordmark over the
// Product/Company/Legal columns, on the page measure the header and
// main share.
func marketingFooter(ctx context.Context) render.HTML {
	return sitefooter.Render(sitefooter.Config{
		Name: appName,
		Columns: []sitefooter.Column{
			{Title: chromeTextProduct.Text(ctx), Links: []sitefooter.Link{{Label: chromeTextPricing.Text(ctx), Href: "/pricing"}}},
			{Title: chromeTextCompany.Text(ctx), Links: []sitefooter.Link{{Label: chromeTextAbout.Text(ctx), Href: "/about"}}},
			{Title: chromeTextLegal.Text(ctx), Links: []sitefooter.Link{{Label: chromeTextTerms.Text(ctx), Href: "/terms"}, {Label: chromeTextPrivacy.Text(ctx), Href: "/privacy"}}},
		},
		Language: ui.LanguageMenu(ui.LanguageMenuConfig{Ctx: ctx, Position: ui.MenuTopStart}),
	})
}

// appIconPNG generates Meridian's app-icon source at startup, a diagonal
// indigo→teal gradient in the brand's primary/secondary hues.
// uihost.WithAppIcon derives /favicon.ico, the sized PNGs, and the head
// links from this one image, so no binary icon assets live in the repo.
func appIconPNG() []byte {
	img, err := fwimage.NewGradient(512, 512, "#4338CA", "#0E7C86")
	if err != nil {
		return nil // WithAppIcon warns and skips on undecodable input
	}
	b, err := img.PNG().Bytes()
	if err != nil {
		return nil
	}
	return b
}

func appTheme() style.Theme {
	theme := style.DefaultTheme()
	theme.Colors.Accent.Value = "#4338CA"
	theme.Colors.Background.Value = "#F8F7F4"
	theme.Colors.Border.Value = "#E7E5DF"
	theme.Colors.BorderStrong.Value = "#33334A"
	theme.Colors.Danger.Value = "#B91C1C" // 5.2:1 on its 15% tinted chip, was #B42318 (fails AA on badges)
	theme.Colors.Info.Value = "#1D4ED8"
	theme.Colors.Primary.Value = "#4338CA"
	theme.Colors.PrimaryFg.Value = "#FFFFFF"
	theme.Colors.Secondary.Value = "#0E7C86"
	theme.Colors.Success.Value = "#166534" // 5.6:1 on its 15% tinted chip, was #15803D (4.10:1, fails AA on badges)
	theme.Colors.Surface.Value = "#FFFFFF"
	theme.Colors.SurfaceSoft.Value = "#F2F1EC"
	theme.Colors.Text.Value = "#1B1B2A"
	theme.Colors.TextMuted.Value = "#65657A"
	theme.Colors.TextSubtle.Value = "#6A6A72" // 4.7:1 on surface-soft, was #9A9AAB (2.3:1, fails AA on eyebrows/footer titles)
	theme.Colors.Warning.Value = "#854D0E"    // 5.4:1 on its 15% tinted chip, was #B45309 (fails AA on badges)
	theme.Fonts.Body.Value = "'Hanken Grotesk', ui-sans-serif, system-ui, -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, sans-serif"
	theme.Fonts.Heading.Value = "'Bricolage Grotesque', 'Hanken Grotesk', ui-sans-serif, system-ui, -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, sans-serif"
	theme.DarkColors = map[string]string{
		"accent":        "#8B80F2",
		"background":    "#15141B",
		"border":        "#322E3D",
		"border-strong": "#494457",
		"danger":        "#F87171",
		"danger-fg":     "#15141B", // 6.61:1 on the dark danger fill; without it the light white ink carries into dark mode (2.77:1)
		"info":          "#60A5FA",
		"primary":       "#8B80F2",
		"primary-fg":    "#15141B",
		"secondary":     "#2DD4BF",
		"success":       "#4ADE80",
		"surface":       "#1F1D27",
		"surface-soft":  "#29262F",
		"text":          "#ECEAF3",
		"text-muted":    "#A29FB0",
		"text-subtle":   "#9498AC", // 5.9:1 on dark surface, was #726F80 (3.8:1, fails AA on eyebrows/footer)
		"warning":       "#FBBF24",
	}
	return theme
}

// inkTheme is the app palette inverted to its dark values, registered as
// a section-level theme override (ui.Themed) so a marketing band renders
// as dark "ink" in BOTH color schemes. The override re-declares every
// token under a .cui-theme-<hash> class in app.css; components inside the
// wrapped subtree dereference var(--color-*) against it via the cascade.
func inkTheme() style.Theme {
	t := appTheme()
	for field, value := range map[*style.Color]string{
		&t.Colors.Accent:       "#8B80F2",
		&t.Colors.Background:   "#15141B",
		&t.Colors.Border:       "#322E3D",
		&t.Colors.BorderStrong: "#494457",
		&t.Colors.Danger:       "#F87171",
		&t.Colors.DangerFg:     "#15141B",
		&t.Colors.Info:         "#60A5FA",
		&t.Colors.Primary:      "#8B80F2",
		&t.Colors.PrimaryFg:    "#15141B",
		&t.Colors.Secondary:    "#2DD4BF",
		&t.Colors.Success:      "#4ADE80",
		&t.Colors.Surface:      "#1F1D27",
		&t.Colors.SurfaceSoft:  "#29262F",
		&t.Colors.Text:         "#ECEAF3",
		&t.Colors.TextMuted:    "#A29FB0",
		&t.Colors.TextSubtle:   "#9498AC",
		&t.Colors.Warning:      "#FBBF24",
	} {
		field.Value = value
	}
	return t
}

// inkBand is the registered handle screens wrap dark marketing bands with.
var inkBand = style.RegisterThemeOverride(inkTheme())

// quickAddCustomerModal is a plain preset.Modal: the centered slot paints
// the default panel surface (background, border, radius, padding), so the
// body ships zero chrome of its own, just a heading and a ui.Form. The
// form RPCs the auto-CRUD endpoint; on success it closes the modal, resets
// the fields, and SPA-navigates to the list so the new row appears.
// The body renders per request (widget slots render with the request
// context), so its words follow the reader's language.
func quickAddCustomerModal() widget.Definition {
	body := app.NewContextComponent(func(ctx context.Context) render.HTML {
		heading := html.Heading(html.HeadingConfig{Level: 2, ID: "customer-quick-add-title"}, render.Text(quickAddTitle.Text(ctx)))
		form := ui.Form(ui.FormConfig{Ctx: ctx, Action: "/api/customers", Method: "POST", SubmitLabel: quickAddSubmit.Text(ctx), ExtraAttrs: interactive.Post("/api/customers").
			OnSuccess(interactive.CloseWidget(), interactive.ResetForm(), interactive.Navigate("/app/customers")).Attrs()},
			ui.TextField(ui.TextFieldConfig{Ctx: ctx, Name: "name", Label: quickAddName.Text(ctx), ID: "qa-name", Required: true}),
			ui.FormField(ui.FormFieldConfig{Label: quickAddEmail.Text(ctx), For: "qa-email", Required: true, Input: func(c headless.FieldControl) render.HTML {
				return ui.Control(ui.ControlConfig{Field: c, Type: "email", Name: "email"})
			}}),
			ui.TextField(ui.TextFieldConfig{Ctx: ctx, Name: "company", Label: quickAddCompany.Text(ctx), ID: "qa-company"}),
		)
		return render.Join(heading, form)
	})
	return preset.Modal("customer-quick-add").
		Hidden().
		LabelledBy("customer-quick-add-title").
		Pages("/app/customers").
		Slot("body", body).
		Build()
}

// The quick-add modal's words.
var (
	quickAddOpen    = i18n.Define("meridian.quick_add.open", "Quick add")
	quickAddTitle   = i18n.Define("meridian.quick_add.title", "New customer")
	quickAddSubmit  = i18n.Define("meridian.quick_add.submit", "Add customer")
	quickAddName    = i18n.Define("meridian.quick_add.name", "Name")
	quickAddEmail   = i18n.Define("meridian.quick_add.email", "Email")
	quickAddCompany = i18n.Define("meridian.quick_add.company", "Company")
)

// fontFaceCSS holds the @font-face rules for the app's fonts, shared by
// the UI host and the admin battery so every surface loads identical fonts.
// Drop the matching woff2 files into <static>/fonts/.
var fontFaceCSS = style.FontFaceCSS("", meridianFonts...)

// meridianFonts are the app's self-hosted faces; the host also preloads
// them so the swap from the system fallback lands with first paint.
var meridianFonts = []style.WebFont{
	{Family: "Bricolage Grotesque"},
	{Family: "Hanken Grotesk"},
}

// sidebarConfig returns the navigation sidebar configuration.
//
// Takes a context because the footer's auth action depends on the live
// session: built once at registration, every visitor got a "Sign out" button
// whether or not anyone was signed in. Same shape the app generator
// emits, meridian is hand-maintained, so it does not inherit that fix.
func sidebarConfig(ctx context.Context) ui.SidebarConfig {
	//gofastr:allow(rawtext) the product's name reads the same in every language
	cfg := ui.SidebarConfig{Title: appName, Items: []ui.SidebarItem{
		{Label: chromeTextOverview.Text(ctx), Href: "/app"},
		{Label: chromeTextCustomers.Text(ctx), Href: "/app/customers"},
		{Label: chromeTextSubscriptions.Text(ctx), Href: "/app/subscriptions"},
		{Label: chromeTextInvoices.Text(ctx), Href: "/app/invoices"},
		{Label: chromeTextAdmin.Text(ctx), Href: "/admin", Roles: []string{"admin"}},
	}}
	// The Webhooks screen is hand-written (webhooks_screen.go), not an app
	// spec block, so its link is not in the spec's nav either: an app
	// generated from gofastr.yml would link a path nothing serves. It joins
	// here, after the spec's items and ahead of the admin link.
	webhooks := ui.SidebarItem{Label: chromeTextWebhooks.Text(ctx), Href: webhooksPath, MatchPath: webhooksPath}
	cfg.Items = slices.Insert(cfg.Items, len(cfg.Items)-1, webhooks)
	var authAction render.HTML
	if u, ok := handler.GetUser(ctx); ok && u != nil {
		authAction = ui.SignOut(ui.SignOutConfig{Ctx: ctx, Next: "/"})
	}
	cfg.Footer = ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter, Justify: ui.JustifyBetween, NoWrap: true}, authAction, ui.ThemeToggle(ui.ThemeToggleConfig{Ctx: ctx, Variant: ui.ThemeToggleIcon}))
	return cfg
}

// appLayout / marketingLayout are package-level so the per-screen mount funcs
// (screen_<name>.go) can reference them; RegisterGenerated assigns them.
var (
	appLayout       *app.Layout
	marketingLayout *app.Layout
)

// authMgr and rolePolicy are the app's auth manager and RBAC policy,
// set by RegisterGenerated; main.go hands both to the admin, which names
// audit actors and draws its User roles and Roles pages through them.
var (
	authMgr    *auth.AuthManager
	rolePolicy *access.RolePolicy
)

// appUI is the app's entityui value: every generated entity screen
// renders through it. RegisterGenerated builds it once, after the
// entities registered and before any screen mounts. extensions.go owns
// what goes into it.
var appUI *entityui.UI

// RegisterGenerated wires generated screens, endpoints, middleware, and plugins.
func RegisterGenerated(fwApp *framework.App, site *app.App, db *sql.DB) error {
	if site == nil {
		site = app.NewApp("Meridian")
	}
	site.WithTheme(appTheme().Extend(siteheader.Tokens))
	// The layout slot and the phone drawer both build the sidebar per
	// request from sidebarConfig, so the footer's Sign out follows the session.
	sb := app.NewContextComponent(func(ctx context.Context) render.HTML {
		// SafeRenderCtx, never Render(): the ctx-aware path is what filters
		// the role-gated "Admin" item, and it renders an error boundary on
		// panic rather than collapsing to an empty sidebar.
		html, _ := component.SafeRenderCtx(ctx, ui.Sidebar(sidebarConfig(ctx)))
		return html
	})
	appLayout = app.NewLayout("app", app.LayoutSpec{}, func(ctx context.Context, l *app.LayoutTree) render.HTML {
		nav, _ := component.SafeRenderCtx(ctx, sb)
		return ui.Stack(ui.StackConfig{Screen: true, Gap: ui.GapNone},
			ui.ContentRow(ui.ContentRowConfig{Ctx: ctx, Sidebar: nav}, l.Primary()))
	})
	site.SetDefaultLayout(appLayout)
	ui.MountSidebarFunc(routerMounter{fwApp.Router()}, sidebarConfig)
	marketingLayout = app.NewLayout("marketing", app.LayoutSpec{}, func(ctx context.Context, l *app.LayoutTree) render.HTML {
		header, _ := component.SafeRenderCtx(ctx, app.NewContextComponent(marketingHeader))
		return ui.Stack(ui.StackConfig{Screen: true, StickyHeader: true, Gap: ui.GapNone},
			header,
			ui.Container(ui.ContainerConfig{Width: ui.ContainerPage, Pad: ui.ContainerPadPage}, l.Primary()),
			marketingFooter(ctx),
		)
	})
	// appUI is the app's entityui value: every entity screen renders through
	// it. One UI per app, built after the entities registered (RegisterAll in
	// main.go) and before any screen mounts. EntityUI panics at boot on a bad
	// name in appExtensions, the way App.Entity refuses a bad declaration.
	appUI = fwApp.EntityUI(withViewStubs(fwApp, appExtensions))
	// The Billing panel (an appExtensions side panel) and the admin
	// Revenue page (main.go hands revenuePage to battery/admin) draw stats
	// and charts with hand-written readers no generated check reaches:
	// judge them once here, so a figure that could never compute stops
	// the boot naming it, as EntityUI does for a bad name above.
	for _, check := range []func(*entityui.UI) error{checkBillingPanel, checkRevenueReport} {
		if err := check(appUI); err != nil {
			return err
		}
	}
	// mountGenerated mounts every screen; the screens render through the
	// appUI builders, which resolve each entity at render time.
	mountGenerated(fwApp, site, db)
	mountAuthRecoveryScreens(site)
	mountWebhookScreens(fwApp, site)
	{
		stack := preset.ToastStack("app-toasts").Build()
		widget.Mount(fwApp.Router(), &stack)
	}
	{
		modal := quickAddCustomerModal()
		widget.Mount(fwApp.Router(), &modal)
	}
	{
		// WARNING: auth runs in DEV MODE: HTTP-friendly cookies (no
		// Secure flag, plain session_id name) and a per-process JWT
		// secret minted at startup. Do NOT deploy like this: set
		// `dev_mode: false` and `jwt_secret` under app.auth in the
		// app spec, serve over HTTPS, then regenerate.
		authCfg := auth.AuthConfig{DevMode: true, JWTSecret: os.Getenv("JWT_SECRET")}
		authCfg.UserStore = auth.NewEntityUserStore(db, "auth_users")
		authCfg.SessionStore = auth.NewEntitySessionStore(db, "auth_sessions")
		authMgr = auth.New(authCfg)
		// A form login of an account with a second factor lands on
		// /login/2fa (auth_screens.go), whose form finishes it.
		authMgr.Use(auth.NewCorePlugin().WithTwoFactorURL("/login/2fa"))
		authMgr.Use(auth.NewTwoFAPlugin(auth.TwoFAConfig{Issuer: "Meridian"}))
		// The sign-in page's "Forgot your password?" runs this reset:
		// the mailed link opens /reset-password. With no EmailSender in
		// dev mode the battery logs hashed identifiers only, never the
		// link; set an EmailSender to deliver it.
		authMgr.Use(auth.NewPasswordResetPlugin(auth.PasswordResetConfig{BaseURL: siteOrigin, LinkPath: "/reset-password", DevMode: true}))
		// Scoped API tokens (PATs): logged-in users mint them at
		// POST /auth/tokens (session-only, a leaked token can't mint
		// siblings) and the generated CLI under cli/ sends them as
		// Authorization: Bearer gfsk_… on every request.
		apiTokens, err := auth.NewSQLAPITokenStore(db)
		if err != nil {
			return fmt.Errorf("api token store: %w", err)
		}
		serviceAccounts, err := auth.NewSQLServiceAccountStore(db)
		if err != nil {
			return fmt.Errorf("service account store: %w", err)
		}
		authMgr.Use(auth.NewTokensPlugin(apiTokens))
		if err := authMgr.Init(fwApp); err != nil {
			return err
		}
		auth.SetDefaultLoginErrorPath("/login")
		auth.SetDefaultRegisterErrorPath("/signup")
		// Bootstrap admin account so the back-office is reachable on a
		// fresh database. Created only when absent (idempotent). The
		// password comes from ADMIN_SEED_PASSWORD (see the generated
		// .env, gitignored, so a deploy must export the variable
		// itself), never from committed source; without it no admin
		// is seeded and the skip is logged loudly.
		if seedPw := os.Getenv("ADMIN_SEED_PASSWORD"); seedPw != "" {
			u, _, err := authCfg.UserStore.FindByEmail(context.Background(), "admin@meridian.dev")
			if err != nil {
				u = nil
				if h, herr := auth.HashPassword(seedPw); herr == nil {
					if created, cerr := authCfg.UserStore.CreateUser(context.Background(), "admin@meridian.dev", h, []string{"admin", "user"}); cerr == nil {
						u = created
					}
				}
			}
			// The operator chose this address, so it counts as proven.
			// Left unverified, the first magic link to it would claim the
			// account and clear the seeded password. This also covers an
			// admin seeded before email_verified existed. An account at
			// the address without the admin role did not come from this
			// seed and stays unproven.
			if v, ok := authCfg.UserStore.(auth.EmailVerifier); ok && u != nil && slices.Contains(u.GetRoles(), "admin") {
				if verr := v.MarkEmailVerified(context.Background(), u.GetID()); verr != nil {
					log.Printf("WARN: admin %q seeded but its email was not marked verified: %v", "admin@meridian.dev", verr)
				}
			}
			// A seeded admin gets a display name, so the admin's account
			// menu and avatar read "Admin Meridian" / AM. Only while it has
			// none: a name the admin chose on the account page stays.
			if ns, ok := authCfg.UserStore.(auth.NameStore); ok && u != nil && slices.Contains(u.GetRoles(), "admin") {
				if name, nerr := ns.UserName(context.Background(), u.GetID()); nerr == nil && name == "" {
					if nerr := ns.SetUserName(context.Background(), u.GetID(), "Admin Meridian"); nerr != nil {
						log.Printf("WARN: admin %q seeded without a display name: %v", "admin@meridian.dev", nerr)
					}
				}
			}
		} else {
			log.Printf("WARN: ADMIN_SEED_PASSWORD is not set: admin %q was NOT seeded; on a fresh database the back-office login will fail", "admin@meridian.dev")
		}
		// Resolve the session cookie to a user on every request so
		// owner/access-scoped CRUD sees the logged-in user. Without
		// this, authorized requests fail closed (401) just like
		// anonymous ones.
		fwApp.Use(auth.SessionMiddleware(authMgr))
		// TokenMiddleware rides alongside: it only touches
		// Authorization: Bearer gfsk_… credentials, so session and JWT
		// requests pass through untouched. RequireAPIScopes then makes
		// the minted scopes real, a ["customers:*"] token is 403'd off
		// every other /api resource; sessions stay unscoped.
		fwApp.Use(auth.TokenMiddleware(authCfg.UserStore, serviceAccounts, apiTokens))
		fwApp.Use(auth.RequireAPIScopes("/api"))
		// Entities declare `access:` permissions (plans is the shared
		// cross-tenant catalog: open reads, permission-gated writes); a
		// RolePolicy resolves the signed-in user's roles to those
		// permissions on the gated CRUD API and the MCP tools. The
		// admin role holds the wildcard; a plain signup session
		// resolves nothing and reads stay open. seedRoles
		// (admin_access.go) adds the billing and support roles.
		rolePolicy = access.NewRolePolicy()
		if err := rolePolicy.Grant("admin", access.Wildcard); err != nil {
			return err
		}
		if err := seedRoles(rolePolicy); err != nil {
			return err
		}
		fwApp.Use(access.Middleware(rolePolicy, func(ctx context.Context) []string {
			if u, ok := handler.GetUser(ctx); ok && u != nil {
				if rh, ok := u.(interface{ GetRoles() []string }); ok {
					return rh.GetRoles()
				}
			}
			return nil
		}))
		ui.SetRolesExtractor(func(ctx context.Context) []string {
			if u, ok := handler.GetUser(ctx); ok && u != nil {
				if rh, ok := u.(interface{ GetRoles() []string }); ok {
					return rh.GetRoles()
				}
			}
			return nil
		})
		// auth.CSRF is intentionally NOT mounted: this generated surface
		// is JSON-first (REST CRUD + /mcp), and the CSRF middleware 403s
		// any unsafe-method request that doesn't echo the csrf cookie as
		// an X-CSRF-Token header, which plain JSON/MCP clients don't.
		// Session cookies are SameSite=Strict, so cross-site form posts
		// don't carry the session in modern browsers. If you add browser
		// HTML forms, mount auth.CSRF. See `gofastr docs app-spec`
		// (Auth section) and `gofastr docs auth`.
	}
	_ = routerMounter{}
	return nil
}

// routerMounter adapts framework's *router.Router to ui.WidgetMounter.
type routerMounter struct{ r *router.Router }

func (m routerMounter) MountWidget(def *widget.Definition) {
	widget.Mount(m.r, def)
}
