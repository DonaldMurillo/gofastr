package main

import (
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/DonaldMurillo/gofastr/battery/admin"
	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/battery/storage"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/dotenv"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/dev"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/isolation"
	"github.com/DonaldMurillo/gofastr/framework/routegroup"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	uitheme "github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"

	"fieldops/entities"
)

// Use a local DATABASE_URL for `go run . migrate generate <name>`. It runs buildApp.
func main() {
	framework.MainFunc(buildApp)
}

func databaseURL() (string, error) {
	dsn := getEnv("DATABASE_URL", "file:fieldops.db")
	if strings.HasPrefix(dsn, "file:") && !strings.Contains(dsn, "journal_mode") {
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		dsn += sep + "_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	}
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
	store := storage.NewLocalStorage(uploadDir())
	fwApp := framework.NewApp(
		framework.WithConfig(framework.AppConfig{Name: "fieldops"}),
		framework.WithDB(db),
		framework.WithAPIPrefix("/api"),
		framework.WithMCP(),
		framework.WithMCPGate(framework.MCPRequireUser()),
		framework.WithMCPInstructions(agentInstruction),
		framework.WithMCPTools(frameworkDocs),
		framework.WithFileStorage(store),
		framework.WithOutbox(),
		framework.WithOutboxConsumer("queue-customer-email", event.EntityCreated, mail.enqueue),
	)

	entities.RegisterAll(fwApp)
	mail.attach(fwApp)
	fwApp.WithAuditLog(framework.AuditConfig{Actor: userID, Entities: audited})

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
	people := directory{db: db}
	fwApp.Use(tenant.ResolveMiddleware(people.company))
	policy, err := newPolicy()
	if err != nil {
		return nil, "", err
	}
	fwApp.Use(framework.AccessMiddleware(policy, people.roles))
	fwApp.Use(forbiddenRefusals)
	guardRows(fwApp)
	fwApp.Use(auth.CSRF(
		auth.WithCSRFSecret([]byte(os.Getenv("JWT_SECRET"))),
		auth.WithCSRFCookieSecure(!dev.Enabled()),
		auth.WithCSRFAuthRoutes(authMgr),
	))

	site := app.NewApp("fieldops").WithTheme(uitheme.Default())
	site.SetDefaultLayout(app.NewLayout("app", app.LayoutSpec{}, appLayout))
	site.Register("/", &HomeScreen{}, nil)
	site.Register("/login", &LoginScreen{}, nil)
	site.Register("/register", &RegisterScreen{}, nil)
	site.RegisterScreen(app.NewScreen("/welcome", &WelcomeScreen{}).
		WithPolicy(auth.SessionPolicy()).WithPolicy(withoutCompany), nil)
	signedIn := fwApp.Group("", routegroup.WithAccess(auth.RequireSession()))
	signedIn.Post("/company", createCompany(fwApp))
	agents := agentAccess{tokens: tokens}
	site.RegisterScreen(app.NewScreen("/agents", &AgentScreen{access: agents}).
		WithPolicy(auth.SessionPolicy()).WithPolicy(memberOnly), nil)
	crew := team{fw: fwApp, people: people}
	signedIn.Get(filesURL+"{key...}", serveFile(fwApp, store))
	signedIn.Post("/join", http.HandlerFunc(crew.handleJoin))
	site.RegisterScreen(app.NewScreen("/join", &JoinScreen{}).WithPolicy(auth.SessionPolicy()), nil)
	site.RegisterScreen(app.NewScreen("/team", &TeamScreen{team: crew}).
		WithPolicy(auth.SessionPolicy()).WithPolicy(memberOnly).WithPolicy(may("team:manage")), nil)
	site.RegisterScreen(app.NewScreen("/board", &BoardScreen{board: liveBoard(fwApp)}).
		WithPolicy(auth.SessionPolicy()).WithPolicy(memberOnly).WithPolicy(may("jobs:read")), nil)
	site.RegisterScreen(app.NewScreen("/search", &SearchScreen{fw: fwApp}).
		WithPolicy(auth.SessionPolicy()).WithPolicy(memberOnly).WithPolicy(may("jobs:read")), nil)
	paths := basePaths()
	records := fwApp.EntityUI(entityui.Extensions{FilesURL: filesURL, Entities: map[string]entityui.Extension{
		"jobs": {Side: []entityui.SidePanel{visitPanel(fwApp)}},
	}}).
		WithRecordPath(func(e *entity.Entity) (string, bool) {
			p, ok := paths[e.GetName()]
			return p, ok
		}).
		WithCreatePath(func(e *entity.Entity) (string, bool) {
			p, ok := paths[e.GetName()]
			return p + "/create", ok
		})
	records = records.WithActorName(people.memberEmail)
	registerRecordScreens(site, records)
	fwApp.RegisterBattery(admin.New(admin.Config{
		Title: "FieldOps admin", UI: records, Authorize: isAdmin, LoginPath: "/login",
	}))

	// static/ is served at the site root: static/logo.svg is /logo.svg.
	host := uihost.New(site, uihost.WithStaticDir("static"))
	signedIn.Post("/agents/tokens", agents.create(host))
	signedIn.Post("/agents/tokens/{id}/revoke", http.HandlerFunc(agents.revoke))
	manage := fwApp.Group("/team", routegroup.WithAccess(framework.RequirePermission("team:manage")))
	manage.Post("/invites", crew.createInvite(host))
	manage.Post("/members/{id}/role", crew.edit(wantedRole))
	manage.Post("/members/{id}/remove", crew.edit(noRole))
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

// publicURL is the origin people reach the app at. PUBLIC_URL pins it.
func publicURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return strings.TrimRight(getEnv("PUBLIC_URL", scheme+"://"+r.Host), "/")
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
