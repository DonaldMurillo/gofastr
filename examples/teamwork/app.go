// Command teamwork is the reference app for scoped headless data: users,
// teams, projects and issues with no generated CRUD routes, read only
// through App.Reader under per-team read gates, and written only through
// transactional, version-checked commands. See README.md.
package main

import (
	"database/sql"

	"fmt"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
	"os"
	"path/filepath"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	ui "github.com/DonaldMurillo/gofastr/framework/ui"
	uitheme "github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

const appName = "Teamwork"

// theApp is the running App. The commands and the read layer reach it
// here; the process builds one App (tests build theirs one at a time).
var theApp *framework.App

// config is what a build needs from its caller.
type config struct {
	DB *sql.DB
	// CSRFKeyPath stores the dev CSRF key, so form tokens survive a
	// restart. Empty puts it beside the working directory.
	CSRFKeyPath string
}

// build wires the App: entities and gates, the auth battery, the
// commands, the screens and the UI host.
func build(cfg config) (*framework.App, error) {
	app := framework.NewApp(
		framework.WithConfig(framework.AppConfig{Name: appName}),
		framework.WithDB(cfg.DB),
	)
	theApp = app
	registerEntities(app)
	registerLive(app)

	// Sign-in is the auth battery's: its user and session tables, its
	// /auth/login and /auth/logout, its session cookie. The app reads the
	// signed-in user from the context the session middleware fills.
	authCfg := auth.AuthConfig{
		DevMode:      true,
		UserStore:    auth.NewEntityUserStore(cfg.DB, "auth_users"),
		SessionStore: auth.NewEntitySessionStore(cfg.DB, "auth_sessions"),
	}
	mgr := auth.New(authCfg)
	mgr.Use(auth.NewCorePlugin())
	if err := mgr.Init(app); err != nil {
		return nil, err
	}
	auth.SetDefaultLoginErrorPath("/sign-in")
	app.Use(auth.SessionMiddleware(mgr))
	keyPath := cfg.CSRFKeyPath
	if keyPath == "" {
		keyPath = filepath.Join(".gofastr", "teamwork-csrf.key")
	}
	app.Use(auth.CSRF(auth.WithDevCSRFKey(keyPath), auth.WithCSRFAuthRoutes(mgr)))
	app.WithSeed(seedDemo(app, mgr))

	mountCommands(app)

	site := uiapp.NewApp(appName).WithTheme(uitheme.Default())
	registerScreens(site)
	host := uihost.New(site,
		uihost.WithDescription("Teamwork: projects, issues and boards scoped to the teams you belong to."),
	)
	app.Mount(host)
	mounter := routerMounter{app.Router()}
	ui.MountSidebarFunc(mounter, sidebarConfig)
	return app, nil
}

// routerMounter adapts the App's router to ui.WidgetMounter.
type routerMounter struct{ r *router.Router }

func (m routerMounter) MountWidget(def *widget.Definition) { widget.Mount(m.r, def) }

func main() {
	framework.MainFunc(func() (*framework.App, string, error) {
		db, err := sql.Open("sqlite3", getEnv("DATABASE_URL", "file:teamwork.db?_pragma=foreign_keys(1)"))
		if err != nil {
			return nil, "", err
		}
		app, err := build(config{DB: db})
		if err != nil {
			return nil, "", err
		}
		addr := getEnv("PORT", "localhost:8090")
		if _, err := fmt.Sscanf(addr, "%d", new(int)); err == nil {
			addr = ":" + addr
		}
		app.OnReady(func(bound string) { fmt.Printf("Teamwork running at http://%s\n", bound) })
		return app, addr, nil
	})
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
