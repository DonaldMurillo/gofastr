package localfirst

import (
	"context"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

func TestConfigThatCannotWorkPanics(t *testing.T) {
	good := func() Config {
		return Config{Entities: []string{"tasks"}, SignInPath: "/sign-in", ChangesPath: "/changes"}
	}
	New(good())
	for want, change := range map[string]func(*Config){
		"Entities is empty":         func(c *Config) { c.Entities = nil },
		`names "tasks" twice`:       func(c *Config) { c.Entities = []string{"tasks", "tasks"} },
		"SignInPath":                func(c *Config) { c.SignInPath = "" },
		"ChangesPath":               func(c *Config) { c.ChangesPath = "changes" },
		"SignOutPath":               func(c *Config) { c.SignOutPath = "//elsewhere.example" },
		`Online path "/"`:           func(c *Config) { c.Online = []string{"/"} },
		"Every 1s is under 5s":      func(c *Config) { c.Every = time.Second },
		"MaxRows -1":                func(c *Config) { c.MaxRows = -1 },
		"MaxBytes -1":               func(c *Config) { c.MaxBytes = -1 },
		`Online path "admin" must`:  func(c *Config) { c.Online = []string{"admin"} },
		"Every -1s is under 5s":     func(c *Config) { c.Every = -time.Second },
		`SignInPath "https://a.b" `: func(c *Config) { c.SignInPath = "https://a.b" },
	} {
		cfg := good()
		change(&cfg)
		func() {
			defer func() {
				if got, _ := recover().(string); !strings.Contains(got, want) {
					t.Errorf("panic = %q, want %q", got, want)
				}
			}()
			New(cfg)
		}()
	}
}

// start registers one entity and the battery the way an app does, and returns
// what Init says.
func start(t *testing.T, cfg Config, prepare func(app *framework.App), opts ...uihost.Option) (*framework.App, error) {
	t.Helper()
	app := framework.NewApp(framework.WithDB(sqliteDB(t)))
	prepare(app)
	app.Mount(uihost.New(uiapp.NewApp("Notes").WithTheme(theme.Default()), opts...))
	cfg.SignInPath, cfg.ChangesPath = "/sign-in", "/changes"
	return app, New(cfg).Init(app)
}

func TestEntityABrowserCannotCopyIsRefused(t *testing.T) {
	title := schema.Field{Name: "title", Type: schema.String}
	register := func(cfg framework.EntityConfig) func(*framework.App) {
		return func(app *framework.App) { app.Entity("notes", cfg) }
	}
	with := func(fields ...schema.Field) func(*framework.App) {
		return register(framework.EntityConfig{Fields: append(fields, title)})
	}
	token := schema.Field{Name: "token", Type: schema.String, Required: true, Hidden: true}
	unique := token
	unique.Unique = true
	number := schema.Field{Name: "number", Type: schema.String, Mask: func(context.Context, any) any { return "****" }}
	masked := number
	masked.Unique = true
	for want, prepare := range map[string]func(*framework.App){
		`"notes"`:             func(*framework.App) {},
		"CRUD routes are off": register(framework.EntityConfig{Fields: []schema.Field{title}, Exposure: &framework.ExposureConfig{CRUD: new(false)}}),
		`route group "/admin"`: func(app *framework.App) {
			app.GroupEntity(app.Group("/admin"), "notes", framework.EntityConfig{Fields: []schema.Field{title}})
		},
		"Unmanaged":                            register(framework.EntityConfig{Unmanaged: true, Fields: []schema.Field{{Name: "id", Type: schema.String}, title}}),
		"the database numbers":                 with(schema.Field{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement}),
		"has 2 columns":                        register(framework.EntityConfig{PrimaryKey: []string{"book", "page"}, Fields: []schema.Field{{Name: "book", Type: schema.String, Required: true}, {Name: "page", Type: schema.String, Required: true}, title}}),
		"token is hidden, required and unique": with(unique),
		"hidden, required and unique":          register(framework.EntityConfig{Fields: []schema.Field{token, title}, Indices: []entity.Index{{Columns: []string{"token"}, Unique: true}}}),
		"number is masked and unique":          with(masked),
		"masked and unique":                    register(framework.EntityConfig{Fields: []schema.Field{number, title}, Indices: []entity.Index{{Columns: []string{"title", "number"}, Unique: true}}}),
		`labels points at "labels"`: func(app *framework.App) {
			app.Entity("labels", framework.EntityConfig{Fields: []schema.Field{title}})
			with(schema.Field{Name: "labels", Type: schema.Relation, To: "labels", Many: true})(app)
		},
		`the table "note_labels"`: func(app *framework.App) {
			app.Entity("labels", framework.EntityConfig{Fields: []schema.Field{title}})
			app.Entity("notes", framework.EntityConfig{Fields: []schema.Field{title},
				Relations: []entity.Relation{entity.ManyToMany("labels", "labels", "note_labels", "note_id", "label_id")}})
		},
		"a database view": func(app *framework.App) {
			app.Entity("drafts", framework.EntityConfig{Fields: []schema.Field{title}})
			app.View(migrate.View{Name: "notes", Select: "SELECT id, title FROM drafts",
				Columns: []migrate.Column{{Name: "id", Type: schema.String, PrimaryKey: true}, {Name: "title", Type: schema.String}}})
		},
		`add "folders" to Entit`: func(app *framework.App) {
			app.Entity("folders", framework.EntityConfig{Fields: []schema.Field{title}})
			app.Entity("notes", framework.EntityConfig{
				Fields:    []schema.Field{title, {Name: "folder_id", Type: schema.Relation, To: "folders"}},
				Relations: []entity.Relation{entity.BelongsTo("folder", "folders", "folder_id")},
			})
		},
	} {
		if _, err := start(t, Config{Entities: []string{"notes"}}, prepare); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Init = %v, want it to say %q", err, want)
		}
	}
}

// Every owner is a person, and the browser holds the rows of one, whose id and
// tenant it fills in itself.
func TestOwnerAndTenantNeedNotBeCopied(t *testing.T) {
	for column, scope := range map[string]*entity.ScopeConfig{"user_id": {OwnerField: "user_id"}, "tenant_id": {MultiTenant: true}} {
		_, err := start(t, Config{Entities: []string{"notes"}}, func(app *framework.App) {
			app.Entity("people", framework.EntityConfig{Fields: []schema.Field{{Name: "name", Type: schema.String}}})
			cfg := framework.EntityConfig{Scope: scope,
				Fields:  []schema.Field{{Name: column, Type: schema.String, Hidden: true, Required: true}, {Name: "title", Type: schema.String}},
				Indices: []entity.Index{{Columns: []string{column, "title"}, Unique: true}}}
			if scope.OwnerField != "" {
				cfg.Relations = []entity.Relation{entity.BelongsTo("user", "people", column)}
			}
			app.Entity("notes", cfg)
		})
		if err != nil {
			t.Errorf("%s: %v", column, err)
		}
	}
}

func notes(app *framework.App) {
	app.Entity("notes", framework.EntityConfig{Fields: []schema.Field{{Name: "title", Type: schema.String}}})
}

func testBuild() fstest.MapFS {
	build := fstest.MapFS{}
	for _, name := range []string{"index.html", "404.html", "sw.js", "app-1a2b.wasmz"} {
		build[name] = &fstest.MapFile{Data: []byte("this is " + name)}
	}
	return build
}

func TestServerOffersTheBrowserBuild(t *testing.T) {
	app, err := start(t, Config{Entities: []string{"notes"}, Build: testBuild()}, notes)
	if err != nil {
		t.Fatal(err)
	}
	get := func(path string) (status int, body string, header http.Header) {
		w := httptest.NewRecorder()
		app.Router().ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		return w.Code, w.Body.String(), w.Header()
	}
	for path, want := range map[string]struct{ cache, policy string }{
		"/sw.js":          {"no-cache", workerPolicy},
		"/app-1a2b.wasmz": {"public, max-age=31536000, immutable", ""},
	} {
		status, body, header := get(path)
		if status != http.StatusOK || body != "this is "+path[1:] {
			t.Errorf("%s: %d %s", path, status, body)
		}
		if got := header.Get("Cache-Control"); got != want.cache {
			t.Errorf("%s: Cache-Control %q, want %q", path, got, want.cache)
		}
		if got := header.Get("Content-Security-Policy"); want.policy != "" && got != want.policy {
			t.Errorf("%s: Content-Security-Policy %q, want %q", path, got, want.policy)
		}
	}
	for _, path := range []string{"/index.html", "/404.html"} {
		if _, body, _ := get(path); strings.Contains(body, "this is") {
			t.Errorf("%s of the build is served in place of the app's own pages", path)
		}
	}
}

func TestBuildThatCannotBeOfferedStopsBoot(t *testing.T) {
	if _, err := start(t, Config{Entities: []string{"notes"}, Build: fs.FS(fstest.MapFS{})}, notes); err == nil || !strings.Contains(err.Error(), "no sw.js") {
		t.Errorf("a folder with no build: %v", err)
	}
	if _, err := start(t, Config{Entities: []string{"notes"}, Build: testBuild()}, notes, uihost.WithPWA(uihost.PWAConfig{})); err == nil || !strings.Contains(err.Error(), "WithPWA") {
		t.Errorf("with the app's own offline worker: %v", err)
	}
}

// A sign-out deletes everything the site keeps in the browser, unless the copy
// in it holds unsent changes of somebody else.
func TestSignOutSparesTheCopyOnlyWhenAsked(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	register(t, s, "ana@example.com")
	b := openBrowser(t, s)
	for _, keep := range []string{"", "1"} {
		b.signIn("ana@example.com")
		r, _ := http.NewRequest("POST", s.base+"/auth/logout", nil)
		r.Header.Set("X-CSRF-Token", b.serverToken())
		if keep != "" {
			r.Header.Set(keepHeader, keep)
		}
		res, err := b.client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		got, want := res.Header.Get("Clear-Site-Data"), `"cache", "storage"`
		if keep != "" {
			want = `"cache"`
		}
		if res.StatusCode >= 400 || got != want {
			t.Errorf("sign out asking to keep %q: %d clears %q, want %q", keep, res.StatusCode, got, want)
		}
	}
}
