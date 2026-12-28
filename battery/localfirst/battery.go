package localfirst

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/hostenv"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/live"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

const (
	defaultMaxRows  = 20_000
	defaultMaxBytes = 64 << 20
	defaultEvery    = 30 * time.Second
	minEvery        = 5 * time.Second
)

// Config configures the battery. The server and the browser build share it.
type Config struct {
	// Entities names the entities a browser keeps its person's rows of.
	Entities []string
	// SignInPath is the app's sign-in screen.
	SignInPath string
	// ChangesPath is where the app mounts ChangesScreen.
	ChangesPath string
	// SignOutPath is the route a sign-out posts to, "/logout" under Auth's BasePath by default.
	SignOutPath string
	// Auth is the manager that signs people in, for an app that uses battery/auth.
	Auth *auth.AuthManager
	// Online lists paths only the server answers; "/admin/" is all under it.
	Online []string
	// Build is the browser build's folder, os.DirFS("dist/browser").
	Build fs.FS
	// Every is how often an open page syncs, 30 seconds by default.
	Every time.Duration
	// MaxRows is the most rows of one entity a browser keeps, 20,000 by default.
	MaxRows int
	// MaxBytes is the most bytes those rows take as JSON, 64 MiB by default.
	MaxBytes int
	// Forget runs in the browser once a person's rows are deleted there.
	Forget func(context.Context) error
}

// Battery serves copies on a server and is one in a browser.
type Battery struct {
	cfg       Config
	inBrowser bool
	app       *framework.App
	host      *uihost.UIHost
	device    *device
}

// New returns the battery; a config it cannot act on panics.
func New(cfg Config) *Battery {
	accounts := "/auth"
	if cfg.Auth != nil {
		accounts = cfg.Auth.Config().BasePath
	}
	cfg.SignOutPath = cmp.Or(cfg.SignOutPath, accounts+"/logout")
	checkEntities(cfg.Entities)
	checkPaths(cfg)
	cfg.Online = append(slices.Clone(cfg.Online), accounts+"/", cfg.SignInPath)
	if cfg.Every == 0 {
		cfg.Every = defaultEvery
	}
	if cfg.Every < minEvery {
		panic(fmt.Sprintf("localfirst: Every %v is under %v", cfg.Every, minEvery))
	}
	cfg.MaxRows, cfg.MaxBytes = cmp.Or(cfg.MaxRows, defaultMaxRows), cmp.Or(cfg.MaxBytes, defaultMaxBytes)
	if cfg.MaxRows < 0 || cfg.MaxBytes < 0 {
		panic(fmt.Sprintf("localfirst: MaxRows %d or MaxBytes %d is negative", cfg.MaxRows, cfg.MaxBytes))
	}
	return &Battery{cfg: cfg, inBrowser: hostenv.InBrowser()}
}

func checkEntities(names []string) {
	if len(names) == 0 {
		panic("localfirst: Entities is empty, so there is nothing to keep in a browser")
	}
	for i, name := range names {
		if slices.Contains(names[:i], name) {
			panic(fmt.Sprintf("localfirst: Entities names %q twice", name))
		}
	}
}

func checkPaths(cfg Config) {
	for field, path := range map[string]string{"SignInPath": cfg.SignInPath, "ChangesPath": cfg.ChangesPath, "SignOutPath": cfg.SignOutPath} {
		if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
			panic(fmt.Sprintf("localfirst: %s %q must be a path from the root", field, path))
		}
	}
	for _, path := range cfg.Online {
		if !strings.HasPrefix(path, "/") || path == "/" {
			panic(fmt.Sprintf("localfirst: Online path %q must start with / and name a part of the app", path))
		}
	}
}

// Name implements framework.Battery.
func (b *Battery) Name() string { return "localfirst" }

// InBrowser reports whether this process is the copy in a visitor's browser.
func (b *Battery) InBrowser() bool { return b.inBrowser }

// Init implements framework.Battery.
func (b *Battery) Init(app *framework.App) error {
	if app.DB == nil {
		return errors.New("localfirst: the App has no database")
	}
	for _, m := range app.Mountables() {
		if h, ok := m.(*uihost.UIHost); ok {
			b.host = h
			break
		}
	}
	if b.host == nil {
		return errors.New("localfirst: no *uihost.UIHost is mounted; call app.Mount(uihost.New(site)) before registering the battery")
	}
	entities, err := replicate(app, b.cfg.Entities)
	if err != nil {
		return err
	}
	if err := browserTables(app); err != nil {
		return err
	}
	b.app = app
	if b.inBrowser {
		b.device = newDevice(app, b.host, b.cfg, entities)
		b.device.watchStatus()
		for _, e := range entities {
			b.device.watchWrites(e)
		}
		app.Router().Get(tokenPath, http.HandlerFunc(serveToken))
		app.Router().Post(tokenPath, http.HandlerFunc(serveToken))
		app.WrapServer(b.device.wrap)
		return b.addScript()
	}
	srv := &server{app: app, auth: b.cfg.Auth, entities: entities, maxRows: b.cfg.MaxRows, maxBytes: b.cfg.MaxBytes}
	if err := srv.keepReceipts(context.Background()); err != nil {
		return fmt.Errorf("localfirst: prepare the table %s: %w", receiptTable, err)
	}
	srv.mount()
	app.WrapServer(func(next http.Handler) http.Handler { return keepCopy(b.cfg.SignOutPath, next) })
	if b.cfg.Build == nil {
		app.Logger().Warn("localfirst: no browser build to offer, so every page comes from the server",
			"fix", "run gofastr build --target=browser and set Config.Build to os.DirFS(\"dist/browser\")")
		return nil
	}
	if b.host.PWAEnabled() {
		return errors.New("localfirst: uihost.WithPWA registers a service worker that would replace the browser copy; remove it")
	}
	if err := b.serveBuild(); err != nil {
		return err
	}
	return b.addScript()
}

func (b *Battery) OnStart(ctx context.Context) error {
	if b.device == nil {
		return nil
	}
	return b.device.start(ctx)
}

func (b *Battery) OnStop(context.Context) error {
	if b.device != nil {
		b.device.stop()
	}
	return nil
}

// Sync syncs this browser now. On a server it does nothing. In a request's
// handler, ctx is cancelled when the sync finds that another person has signed
// in, so that what follows is not saved as theirs.
func (b *Battery) Sync(ctx context.Context) error {
	if b.device == nil {
		return nil
	}
	before := b.device.now().Copy
	err := b.device.sync(ctx)
	if now := b.device.now(); now.Copy != before || now.Other != nil {
		endOwn(ctx)
	}
	return err
}

// Status is a line for the app's header saying whether this browser's changes
// are saved. It keeps itself current, and is empty on a server's page.
func (b *Battery) Status(ctx context.Context) render.HTML {
	if b.device == nil || b.device.now().User == nil {
		return ""
	}
	return html.Div(html.DivConfig{ExtraAttrs: html.Attrs{"data-localfirst-status": ""}}, b.device.statusLine.Render(ctx, live.Params{}))
}

const workerPolicy = "default-src 'self'; script-src 'self' 'wasm-unsafe-eval'"

func (b *Battery) serveBuild() error {
	files, err := fs.Glob(b.cfg.Build, "*")
	if err != nil {
		return fmt.Errorf("localfirst: read Build: %w", err)
	}
	if !slices.Contains(files, "sw.js") {
		return errors.New("localfirst: Build holds no sw.js; run gofastr build --target=browser and point Build at the folder it wrote")
	}
	serve := http.FileServerFS(b.cfg.Build)
	for _, name := range files {
		if name == "index.html" || name == "404.html" {
			continue
		}
		cache, policy := "public, max-age=31536000, immutable", ""
		if name == "sw.js" {
			cache, policy = "no-cache", workerPolicy
		}
		b.app.Router().Get("/"+name, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", cache)
			if policy != "" {
				w.Header().Set("Content-Security-Policy", policy)
			}
			serve.ServeHTTP(w, r)
		}))
	}
	return nil
}
