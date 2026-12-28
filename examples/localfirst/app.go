// Command localfirst is a to-do app that goes on working without a connection:
// each person's tasks are kept in their browser and synced with this server,
// by battery/localfirst, which is experimental.
package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/battery/localfirst"
	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

const appName = "Tasks"

type config struct {
	DB      *sql.DB
	Browser fs.FS         // the browser build, nil when there is none
	KeyDir  string        // where the development CSRF key is kept
	Every   time.Duration // 0 is the battery's default
}

func newApp(cfg config) (*framework.App, error) {
	app := framework.NewApp(
		framework.WithConfig(framework.AppConfig{Name: appName, APIPrefix: "/api"}),
		framework.WithDB(cfg.DB),
	)
	registerEntities(app)

	users := auth.NewEntityUserStore(cfg.DB, "auth_users")
	mgr := auth.New(auth.AuthConfig{
		DevMode:      true,
		UserStore:    users,
		SessionStore: auth.NewEntitySessionStore(cfg.DB, "auth_sessions"),
	})
	mgr.Use(auth.NewCorePlugin())
	if err := mgr.Init(app); err != nil {
		return nil, err
	}
	auth.SetDefaultLoginErrorPath("/sign-in")
	app.Use(auth.SessionMiddleware(mgr))
	app.Use(auth.CSRF(auth.WithDevCSRFKey(filepath.Join(cfg.KeyDir, "csrf.key")), auth.WithCSRFAuthRoutes(mgr)))

	offline := localfirst.New(localfirst.Config{
		Entities:    []string{"lists", "tasks"},
		Auth:        mgr,
		SignInPath:  "/sign-in",
		ChangesPath: "/changes",
		Build:       cfg.Browser,
		Every:       cfg.Every,
	})
	if !offline.InBrowser() {
		app.WithSeed(seed(mgr, users))
	}

	site := uiapp.NewApp(appName).WithTheme(theme.Default())
	registerScreens(app, site, app.EntityUI(entityui.Extensions{}), offline)
	app.Mount(uihost.New(site, uihost.WithRobots(uihost.RobotsConfig{Disallow: []string{"/"}}),
		uihost.WithDescription("Tasks that are there without a connection.")))
	app.RegisterBattery(offline)
	return app, nil
}

func registerEntities(app *framework.App) {
	app.Entity("lists", framework.EntityConfig{
		Scope: &entity.ScopeConfig{OwnerField: "user_id"},
		Fields: []schema.Field{
			{Name: "user_id", Type: schema.String},
			{Name: "name", Type: schema.String, Required: true, Max: new(80.0)},
		},
		Display: &entity.DisplayConfig{Singular: "List", Plural: "Lists", TitleFields: []string{"name"}},
	})
	app.Entity("tasks", framework.EntityConfig{
		Scope: &entity.ScopeConfig{OwnerField: "user_id"},
		Fields: []schema.Field{
			{Name: "user_id", Type: schema.String},
			{Name: "title", Type: schema.String, Required: true, Max: new(200.0)},
			{Name: "notes", Type: schema.Text},
			{Name: "due_on", Type: schema.Date},
			{Name: "list_id", Type: schema.Relation, To: "lists"},
			{Name: "status", Type: schema.Enum, Values: []string{"to_do", "done"}, Default: "to_do"},
		},
		Relations: []entity.Relation{entity.BelongsTo("list", "lists", "list_id")},
		States: &entity.StatesConfig{Field: "status", Transitions: []entity.Transition{
			{Key: "finish", Label: "Mark done", From: []string{"to_do"}, To: "done"},
			{Key: "reopen", Label: "Reopen", From: []string{"done"}, To: "to_do"},
		}},
		Display: &entity.DisplayConfig{
			Singular: "Task", Plural: "Tasks", TitleFields: []string{"title"},
			Columns: []string{"title", "list_id", "due_on"},
		},
	})
}

type demoUser struct{ Name, Email string }

// The sign-in page offers these accounts. Anyone who can open the app can use
// them, so an app of your own has a sign-in form here instead.
var demoUsers = []demoUser{{"Ana", "ana@example.com"}, {"Ben", "ben@example.com"}}

const demoPassword = "tasks-demo-password" // not-a-secret: the sign-in page posts it for anyone who asks

func seed(mgr *auth.AuthManager, users *auth.EntityUserStore) func(context.Context) error {
	return func(ctx context.Context) error {
		for _, u := range demoUsers {
			_, _, err := users.FindByEmail(ctx, u.Email)
			if err == nil {
				continue
			}
			if !errors.Is(err, auth.ErrUserNotFound) {
				return err
			}
			hash, err := auth.HashPassword(demoPassword)
			if err != nil {
				return err
			}
			if _, err := users.CreateUser(ctx, u.Email, hash, mgr.DefaultRoles()); err != nil {
				return fmt.Errorf("seed %s: %w", u.Email, err)
			}
		}
		return nil
	}
}

func main() {
	framework.MainFunc(func() (*framework.App, string, error) {
		db, err := sql.Open("sqlite3", "file:tasks.db")
		if err != nil {
			return nil, "", err
		}
		cfg := config{DB: db, KeyDir: ".gofastr"}
		if _, err := os.Stat("dist/browser/sw.js"); err == nil {
			cfg.Browser = os.DirFS("dist/browser")
		}
		app, err := newApp(cfg)
		if err != nil {
			return nil, "", err
		}
		addr := "localhost:8091"
		if port := os.Getenv("PORT"); port != "" {
			addr = ":" + port
		}
		app.OnReady(func(bound string) { fmt.Printf("%s is running at http://%s\n", appName, bound) })
		return app, addr, nil
	})
}
