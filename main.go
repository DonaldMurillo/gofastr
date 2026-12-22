package main

import (
	"crypto/sha256"
	"database/sql"
	"fmt"
	"os"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/battery/storage"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/dotenv"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/dev"
	"github.com/DonaldMurillo/gofastr/framework/docs/mcptools"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/isolation"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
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

	mail, err := newMailer(db)
	if err != nil {
		return nil, "", err
	}
	store := storage.NewLocalStorage(getEnv("UPLOAD_DIR", "uploads"))
	mcpTools := func(*mcp.Server) error { return nil }
	if dev.Enabled() {
		mcpTools = mcptools.Register
	}
	fwApp := framework.NewApp(
		framework.WithConfig(framework.AppConfig{Name: "fieldops", TLS: tlsFromEnv()}),
		framework.WithDB(db),
		framework.WithAPIPrefix("/api"),
		framework.WithMCP(),
		framework.WithMCPGate(framework.MCPRequireUser()),
		framework.WithMCPInstructions("FieldOps field-service jobs. List jobs with jobs_list, move them with jobs_dispatch, jobs_start and jobs_complete, and add remarks with job_notes_create. You see what the token's owner sees."),
		framework.WithMCPTools(mcpTools),
		framework.WithFileStorage(store),
		framework.WithOutbox(),
		framework.WithOutboxConsumer("job-completed-email", framework.EntityUpdated, mail.onJobUpdated),
	)
	mail.app = fwApp
	fwApp.AddQueue(mail.queue)

	entities.RegisterAll(fwApp)
	fwApp.WithAuditLog(framework.AuditConfig{Entities: entities.Audited})

	// Outside gofastr dev, set JWT_SECRET and serve over HTTPS for Secure cookies.
	authMgr := auth.New(auth.AuthConfig{
		DevMode:      dev.Enabled(),
		JWTSecret:    os.Getenv("JWT_SECRET"),
		UserStore:    auth.NewEntityUserStore(db, "auth_users"),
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
	fwApp.Use(auth.TokenMiddleware(authMgr.UserStore(), nil, tokens))
	fwApp.Use(auth.RequireAPIScopes("/api"))
	fwApp.Use(auth.CSRF(
		auth.WithCSRFSecret(derivedKey("csrf")),
		auth.WithCSRFCookieSecure(!dev.Enabled()),
		auth.WithCSRFAuthRoutes(authMgr),
	))
	members := &memberStore{app: fwApp, db: db}
	fwApp.Use(tenant.ResolveMiddleware(members.companyID))
	policy, err := newRolePolicy()
	if err != nil {
		return nil, "", err
	}
	fwApp.Use(access.Middleware(policy, members.roles))
	fwApp.Use(forbiddenWrites)
	scopeTechnicians(fwApp)

	site := app.NewApp("fieldops").WithTheme(uitheme.Default())
	site.SetDefaultLayout(app.NewLayout("app", app.LayoutSpec{}, appLayout))
	site.RegisterScreen(app.NewScreen("/", &HomeScreen{}).WithPolicy(homePolicy()), nil)
	site.Register("/login", &LoginScreen{}, nil)
	site.Register("/register", &RegisterScreen{}, nil)

	registerWelcome(fwApp, site, members)
	host := uihost.New(site, uihost.WithStaticDir("static"))
	registerFiles(fwApp, store)
	site.RegisterScreen(app.NewScreen("/search", &SearchScreen{app: fwApp}).WithPolicy(permissionPolicy("jobs:read")), nil)
	registerBoard(fwApp, site)
	registerAgents(fwApp, site, host, tokens)
	registerTeam(fwApp, site, host, members)
	screens := fwApp.EntityUI(entityui.Extensions{FilesURL: filesURL})
	registerCRUDScreens(fwApp, site, screens)
	site.RegisterScreen(app.NewScreen("/audit", &AuditScreen{members: members, ui: screens}).WithPolicy(permissionPolicy("audit:read")), nil)
	// static/ is served at the site root: static/logo.svg is /logo.svg.
	fwApp.Mount(host)

	addr, err := runtimeIsolation.Addr(getEnv("PORT", "localhost:8080"))
	if err != nil {
		return nil, "", err
	}
	fwApp.OnReady(func(boundAddr string) {
		fmt.Printf("  %s Server running at http://%s\n", "✓", boundAddr)
	})
	return fwApp, addr, nil
}

// tlsFromEnv serves HTTPS from certificate files when both are named. With neither set, the
// framework reads GOFASTR_TLS_DOMAINS, which gofastr deploy --domain sets, for Let's Encrypt.
func tlsFromEnv() *framework.TLSConfig {
	cert, key := os.Getenv("TLS_CERT_FILE"), os.Getenv("TLS_KEY_FILE")
	if cert == "" && key == "" {
		return nil
	}
	return &framework.TLSConfig{CertFile: cert, KeyFile: key}
}

// derivedKey makes a per-purpose key from JWT_SECRET, or nil so the caller picks a random one.
func derivedKey(purpose string) []byte {
	secret := os.Getenv("JWT_SECRET")
	if secret == "" {
		return nil
	}
	key := sha256.Sum256([]byte(purpose + ":" + secret))
	return key[:]
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
