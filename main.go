package main

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/admin"
	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/battery/storage"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/dotenv"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/dev"
	"github.com/DonaldMurillo/gofastr/framework/docs/mcptools"
	"github.com/DonaldMurillo/gofastr/framework/isolation"
	"github.com/DonaldMurillo/gofastr/framework/outbox"
	uitheme "github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"

	"local/fieldops/entities"
)

// Use a local DATABASE_URL for `go run . migrate generate <name>`. It runs buildApp.
func main() {
	framework.MainFunc(buildApp)
}

func databaseURL() (string, error) {
	dsn := getEnv("DATABASE_URL", "file:fieldops.db")
	return dsn, nil
}

func buildApp() (*framework.App, string, error) {
	co, addr, err := build()
	if err != nil {
		return nil, "", err
	}
	return co.app, addr, nil
}

// build wires the app and returns the company it hangs off, for tests.
func build() (*company, string, error) {
	// Load the same .env files as NewApp before reading DATABASE_URL.
	if err := dotenv.LoadAndApply(framework.DefaultDotEnvPaths()...); err != nil {
		return nil, "", err
	}

	runtimeIsolation, err := isolation.Resolve(".")
	if err != nil {
		return nil, "", err
	}
	dsn, err := databaseURL()
	if err != nil {
		return nil, "", err
	}
	driver, resolvedDSN, err := runtimeIsolation.Database("sqlite3", dsn)
	if err != nil {
		return nil, "", err
	}
	db, err := sql.Open(driver, resolvedDSN)
	if err != nil {
		return nil, "", err
	}

	store := storage.NewLocalStorage(getEnv("UPLOAD_DIR", "uploads"))
	options := []framework.AppOption{
		framework.WithConfig(framework.AppConfig{Name: "fieldops"}),
		framework.WithDB(db),
		framework.WithAPIPrefix("/api"),
		framework.WithOutbox(outbox.WithRetention(7 * 24 * time.Hour)),
		framework.WithFileStorage(store),
		framework.WithMCP(),
		framework.WithMCPGate(framework.MCPRequireUser()),
	}
	if dev.Enabled() {
		options = append(options, framework.WithMCPTools(mcptools.Register))
	}
	// gofastr deploy --domain configures Let's Encrypt by itself. These two
	// settings are for a certificate you manage.
	if cert, key := os.Getenv("TLS_CERT_FILE"), os.Getenv("TLS_KEY_FILE"); cert != "" && key != "" {
		options = append(options, framework.WithTLS(framework.TLSConfig{CertFile: cert, KeyFile: key}))
	}
	fwApp := framework.NewApp(options...)

	entities.RegisterAll(fwApp)
	fwApp.WithAuditLog(framework.AuditConfig{Entities: managed, Actor: auditActor})

	// Outside gofastr dev, set JWT_SECRET and serve over HTTPS for Secure cookies.
	users := auth.NewEntityUserStore(db, "auth_users")
	authMgr := auth.New(auth.AuthConfig{
		DevMode:      dev.Enabled(),
		JWTSecret:    os.Getenv("JWT_SECRET"),
		UserStore:    users,
		SessionStore: auth.NewEntitySessionStore(db, "auth_sessions"),
	})
	authMgr.Use(auth.NewCorePlugin())
	if err := authMgr.Init(fwApp); err != nil {
		return nil, "", err
	}
	auth.SetDefaultLoginErrorPath("/login")
	auth.SetDefaultRegisterErrorPath("/register")
	fwApp.Use(auth.SessionMiddleware(authMgr))
	tokens, err := auth.NewSQLAPITokenStore(db)
	if err != nil {
		return nil, "", err
	}
	accounts, err := auth.NewSQLServiceAccountStore(db)
	if err != nil {
		return nil, "", err
	}
	fwApp.Use(auth.TokenMiddleware(users, accounts, tokens))
	fwApp.Use(auth.RequireAPIScopes("/api"))
	fwApp.Use(auth.CSRF(
		auth.WithCSRFSecret([]byte(os.Getenv("JWT_SECRET"))),
		auth.WithCSRFCookieSecure(!dev.Enabled()),
		auth.WithCSRFAuthRoutes(authMgr),
	))

	co := &company{app: fwApp, db: db, auth: authMgr, users: users}
	fwApp.Use(co.loadMember)
	fwApp.Use(resolveTenant())
	policy, err := newPolicy()
	if err != nil {
		return nil, "", err
	}
	fwApp.Use(framework.AccessMiddleware(policy, memberRoles))
	registerOwnRows(fwApp)

	if _, err := newMailer(fwApp, db); err != nil {
		return nil, "", err
	}

	site := app.NewApp("fieldops").WithTheme(uitheme.Default())
	site.SetDefaultLayout(newShell())
	site.Register("/", &HomeScreen{}, nil)
	site.Register("/login", &LoginScreen{}, nil)
	site.Register("/register", &RegisterScreen{}, nil)

	site.RegisterScreen(app.NewScreen("/onboarding", &OnboardingScreen{}).WithPolicy(auth.SessionPolicy()), nil)
	fwApp.Router().Get(filesURL+"{key...}", serveFiles(fwApp, store))
	deleteFilesWithJob(fwApp)
	site.RegisterScreen(app.NewScreen("/board", &BoardScreen{lane: newBoard(fwApp)}).
		WithPolicy(auth.SessionPolicy()).WithPolicy(companyPolicy).WithPolicy(needs("jobs:read")), nil)
	site.RegisterScreen(app.NewScreen("/search", &SearchScreen{fw: fwApp}).
		WithPolicy(auth.SessionPolicy()).WithPolicy(companyPolicy).WithPolicy(needs("jobs:read")), nil)
	site.RegisterScreen(app.NewScreen("/team", &TeamScreen{co: co}).
		WithPolicy(auth.SessionPolicy()).WithPolicy(companyPolicy).WithPolicy(needs(permTeam)), nil)
	eui := fwApp.EntityUI(entityExtensions(fwApp))
	registerEntityScreens(site, eui)
	// The back office: audit log and record history for the company's admins.
	fwApp.RegisterBattery(admin.New(admin.Config{
		Title: "FieldOps admin", UI: eui, Entities: managed, LoginPath: "/login",
		Authorize: func(ctx context.Context) bool {
			return framework.GetTenantID(ctx) != "" && framework.Can(ctx, permAudit)
		},
	}))

	// static/ is served at the site root: static/logo.svg is /logo.svg.
	host := uihost.New(site, uihost.WithStaticDir("static"))
	agents := &agentAccess{tokens: tokens, host: host}
	site.RegisterScreen(app.NewScreen("/agents", &AgentsScreen{access: agents}).
		WithPolicy(auth.SessionPolicy()).WithPolicy(companyPolicy), nil)
	// Form posts live apart from the screens: a guard on /team would also
	// answer for the page at /team, before its redirect to sign-in.
	signedIn := fwApp.Router().Group("/actions", auth.RequireSession())
	signedIn.Post("/company", http.HandlerFunc(co.handleOnboarding))
	signedIn.Post("/tokens", http.HandlerFunc(agents.handleCreate))
	signedIn.Post("/tokens/revoke", http.HandlerFunc(agents.handleRevoke))
	fwApp.Router().Group("/actions/team", framework.RequirePermission(permTeam)).Post("/add", http.HandlerFunc(co.handleAddMember))
	fwApp.Mount(host)

	addr, err := runtimeIsolation.Addr(getEnv("PORT", "localhost:8080"))
	if err != nil {
		return nil, "", err
	}
	fwApp.OnReady(func(boundAddr string) {
		fmt.Printf("  %s Server running at %s\n", "✓", boundAddr)
	})
	return co, addr, nil
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
