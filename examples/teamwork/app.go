// Command teamwork is the reference app for scoped headless data: reads go only through
// App.Reader under per-team gates, writes only through transactional, versioned commands.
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

// theApp is the one running App; tests build theirs one at a time.
var theApp *framework.App

type config struct {
	DB *sql.DB
	// CSRFKeyPath keeps the dev CSRF key across restarts; empty means .gofastr/teamwork-csrf.key.
	CSRFKeyPath string
}

func build(cfg config) (*framework.App, error) {
	app := framework.NewApp(
		framework.WithConfig(framework.AppConfig{Name: appName}),
		framework.WithDB(cfg.DB),
	)
	theApp = app
	registerEntities(app)
	registerLive(app)

	// Sign-in, sessions and /auth/login are the auth battery's.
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
		uihost.WithRobots(uihost.RobotsConfig{Disallow: []string{"/"}}),
		uihost.WithDescription("Teamwork: projects, issues and boards scoped to the teams you belong to."),
	)
	app.Mount(host)
	mounter := routerMounter{app.Router()}
	ui.MountSidebarFunc(mounter, sidebarConfig)
	return app, nil
}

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
