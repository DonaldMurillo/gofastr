package main

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/DonaldMurillo/gofastr/battery/admin"
	"github.com/DonaldMurillo/gofastr/battery/auth"
	applog "github.com/DonaldMurillo/gofastr/battery/log"
	"github.com/DonaldMurillo/gofastr/battery/telemetry"
	"github.com/DonaldMurillo/gofastr/battery/telemetry/telemetryadmin"
	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/dotenv"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/tracing"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/isolation"
	"github.com/DonaldMurillo/gofastr/framework/sdkdocs"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
	// Both engines: openDB switches on DB_DRIVER, so the undeclared one
	// must be linked too or the switch answers `sql: unknown driver`.
	_ "github.com/lib/pq"

	"github.com/DonaldMurillo/gofastr/examples/meridian/entities"
)

// siteOrigin is the public origin Meridian declares to crawlers and agents:
// og:url, the sitemap's BaseURL, the SDK docs base, and every per-page
// canonical and JSON-LD URL.
//
// Meridian is a demonstration product that is not deployed anywhere, so the
// default is a domain under example.com, IANA-reserved for exactly this, and
// unmistakably illustrative. It used to be "meridian.gofastr.dev", which does
// not resolve (NXDOMAIN): a flagship example emitting canonical URLs on a dead
// host teaches the shape wrong and would send any crawler that trusted it
// nowhere. A real deployment overrides this at build time:
//
//	-ldflags "-X 'main.siteOrigin=https://meridian.example.net'"
var siteOrigin = "https://meridian.example.com"

// main reads the command line before buildApp opens the database, so
// `migrate --help` and a bad argument answer without one.
func main() {
	framework.MainFunc(buildApp)
}

func buildApp() (*framework.App, string, error) {
	// Load .env before anything reads the environment, the DB (and
	// its DATABASE_URL) opens before NewApp's own dotenv auto-load
	// would run. Existing process env always wins over the files.
	//
	// framework.DefaultDotEnvPaths(), not a hardcoded pair: dotenv.Apply
	// never overwrites an existing variable, so loading a SHORTER list here
	// would pin .env's DATABASE_URL and NewApp's higher-precedence
	// .env.<APP_ENV> could no longer win. A malformed file fails here,
	// before a fallback database opens.
	if err := dotenv.LoadAndApply(framework.DefaultDotEnvPaths()...); err != nil {
		return nil, "", err
	}
	runtimeIsolation, err := isolation.Resolve(".")
	if err != nil {
		return nil, "", err
	}
	db, err := openDB(runtimeIsolation)
	if err != nil {
		return nil, "", err
	}

	// WithLocalePrefixes serves each catalog locale under its own path
	// (/es/pricing), with hreflang and sitemap alternates; English keeps
	// the plain paths.
	// WithTracing gives every request a span; the telemetry plugin below
	// keeps the failed and slow ones, and a sample of the rest, on disk.
	translator, err := translatorOption()
	if err != nil {
		return nil, "", err
	}
	options := []framework.AppOption{framework.WithConfig(framework.AppConfig{Name: appName, APIPrefix: apiPrefix}), fileStorageOption(), translator, framework.WithLocalePrefixes(), framework.WithTracing()}
	if db != nil {
		options = append(options, framework.WithDB(db))
	}
	fwApp := framework.NewApp(options...)
	// Logs and traces go to day files beside the database, and the admin
	// shows them (Requests and Logs in its sidebar). Telemetry registers
	// before the log plugin so the files are open for its first line.
	tel := telemetry.New(telemetry.Config{
		Dir: telemetryDir(),
		// Fonts and static files are fetched on every page; they are
		// worth a trace only when they fail or are slow.
		QuietPaths: []string{"/fonts/", "/static/"},
	})
	fwApp.RegisterPlugin(tel)
	fwApp.RegisterPlugin(applog.New(applog.Config{Sinks: []applog.Sink{tel.LogSink()}}))
	entities.RegisterAll(fwApp)
	fwApp.WithSeed(func(ctx context.Context) error {
		// Seed owner-scoped rows as the bootstrap admin so the demo data
		// belongs to them; a fresh signup then starts with an empty
		// workspace and adds its own. CreateOne stamps the owner column
		// from the user on the context.
		if u, _, err := auth.NewEntityUserStore(db, "auth_users").FindByEmail(ctx, "admin@meridian.dev"); err == nil && u != nil {
			ctx = handler.SetUser(ctx, u)
		}
		// The billing statuses are enforced lifecycles now: a seeded
		// row starts wherever the demo data says (a paid invoice, an
		// active subscription). The override is the audited way in —
		// the audit log records "seed" as the reason on every write.
		ctx = framework.WithStateOverride(ctx, "seed")
		for _, s := range seedData() {
			ch, err := fwApp.CrudHandler(s.Entity)
			if err != nil {
				continue
			}
			empty, err := ch.TableEmpty(ctx)
			if err != nil {
				return fmt.Errorf("seed %s: read the table: %w", s.Entity, err)
			}
			if !empty {
				continue
			}
			for _, row := range s.Rows {
				resolveSeedRefs(ctx, fwApp, row)
				if _, err := ch.CreateOne(ctx, row); err != nil {
					log.Printf("seed %s: skipping row: %v", s.Entity, err)
				}
			}
		}
		return nil
	})
	fwApp.Router().Handle("POST", "/mcp", fwApp.MCP)
	site := uiapp.NewApp(appName)
	// The queue first: its bulk runner joins the entity UI's extensions,
	// which RegisterGenerated builds the UI from.
	if err := setupQueue(fwApp, db); err != nil {
		return nil, "", err
	}
	// Before RegisterGenerated, which mounts the Webhooks screen over it.
	if err := setupWebhooks(fwApp, db); err != nil {
		return nil, "", err
	}
	appExtensions.FilesURL = filesURL
	if err := RegisterGenerated(fwApp, site, db); err != nil {
		return nil, "", err
	}
	mountFiles(fwApp)
	// SEO surface: sitewide description/OG defaults (per-screen values
	// override, see screen_home.go / screen_pricing.go), a sitemap of the
	// marketing pages only, and a robots.txt that keeps the authed app,
	// admin, and framework internals out of the index.
	siteHost = uihost.New(site,
		uihost.WithStaticDir("static"),
		uihost.WithAppIcons(appIcons()),
		uihost.WithFontPreload("", meridianFonts...),
		uihost.WithCustomCSS(fontFaceCSS+appBaseCSS()+uihost.ReadCustomCSSFile("static/app.css")),
		uihost.WithDescription("Meridian is the revenue console for modern SaaS: customers, subscriptions, invoices, and live MRR in one calm place."),
		uihost.WithOpenGraph(uihost.OG{Title: "Meridian: billing that runs itself", URL: siteOrigin, Type: "website"}),
		uihost.WithSitemap(uihost.SitemapConfig{
			AutoCanonical: true,
			BaseURL:       siteOrigin,
			ExcludePaths:  []string{"/app", "/admin", "/login", "/signup"},
		}),
		uihost.WithRobots(uihost.RobotsConfig{Disallow: []string{"/app", "/admin", "/login", "/signup", "/__gofastr/"}}),
	)
	fwApp.Mount(siteHost)
	// Public SDK docs + downloads at /docs/api. The artifacts come from
	// `gofastr generate sdk` (gen/sdk/dist is build output, not committed);
	// the reference pages render live from the registry either way.
	// IncludeGated is deliberate: meridian's entities are owner-scoped, and
	// documenting their shape for SDK consumers is the point of the site.
	if err := sdkdocs.Mount(site, fwApp.Router(), sdkdocs.Config{
		Registry:        fwApp.Registry,
		CRUDMounted:     fwApp.EntityCRUDMounted,
		ReadOnlyMounted: fwApp.EntityReadOnlyMounted,
		Artifacts:       sdkDistFS(),
		BaseURL:         siteOrigin,
		APIPrefix:       apiPrefix,
		HasAPITokens:    true,
		IncludeGated:    true,
	}); err != nil {
		return nil, "", err
	}
	// The admin writes entities under elevation, and its Audit log page and
	// dashboard read audit_log: record every entity write there
	// (WithAuditLog creates audit_log when it does not exist).
	if db != nil {
		fwApp.WithAuditLog(framework.AuditConfig{})
	}
	grants, err := adminGrantStore(db, rolePolicy)
	if err != nil {
		return nil, "", err
	}
	fwApp.RegisterBattery(admin.New(admin.Config{PathPrefix: "/admin", Title: appName, AdminRole: "admin", LoginPath: "/login", UI: appUI, DB: db, AuditTable: "audit_log", AllEntities: true, SavedViews: true, Auth: authMgr, Policy: rolePolicy, GrantStore: grants, Metrics: adminMetrics, Attention: adminAttention, Queue: adminBrowsable(), BulkJobs: adminBulkJobs, Themes: adminThemes, Cards: []admin.Card{telemetryadmin.DashboardCard(tel, "/admin")}, Pages: append([]admin.Page{revenuePage}, telemetryadmin.Pages(tel, "/admin")...), EmailPreviews: adminEmails(), DashboardNew: "customers"}))
	addr, err := runtimeIsolation.Addr(getEnv("PORT", "localhost:8080"))
	if err != nil {
		return nil, "", err
	}
	// Banner fires via OnReady, only after auto-migrate, hooks, and the
	// port bind all succeeded. Printing before serving would announce a
	// server that may never come up.
	fwApp.OnReady(func(boundAddr string) {
		fmt.Printf("Server running at http://%s\n", boundAddr)
	})
	// framework.MainFunc serves the App at addr. `./meridian migrate` instead
	// applies the schema (auto-migrate and seeds) and exits without serving.
	return fwApp, addr, nil
}

func openDB(runtimeIsolation *isolation.Runtime) (*sql.DB, error) {
	driver := getEnv("DB_DRIVER", "sqlite")
	dsn := getEnv("DATABASE_URL", "file:meridian.db")
	resolvedDriver, resolvedDSN, err := runtimeIsolation.Database(driver, dsn)
	if err != nil {
		return nil, err
	}
	driver, dsn = resolvedDriver, resolvedDSN
	switch driver {
	case "", "none":
		return nil, nil
	case "sqlite", "sqlite3":
		return tracing.OpenDB("sqlite3", dsn)
	case "postgres", "postgresql":
		return tracing.OpenDB("postgres", dsn)
	default:
		return nil, fmt.Errorf("unsupported db driver %q", driver)
	}
}

// sdkDistFS returns the generated SDK dist directory when present. Nil (no
// downloads yet) is a supported state, the docs site shows how to generate
// them.
func sdkDistFS() fs.FS {
	if _, err := os.Stat("gen/sdk/dist"); err != nil {
		return nil
	}
	return os.DirFS("gen/sdk/dist")
}

// telemetryDir is where the telemetry files go: TELEMETRY_DIR when set,
// else a directory beside the SQLite database file, so an app started
// against a database somewhere else (a test's temporary directory) does
// not write into the directory it was started from.
func telemetryDir() string {
	const name = "meridian-telemetry"
	if dir := os.Getenv("TELEMETRY_DIR"); dir != "" {
		return dir
	}
	file, ok := strings.CutPrefix(getEnv("DATABASE_URL", "file:meridian.db"), "file:")
	if !ok {
		return name
	}
	file, _, _ = strings.Cut(file, "?")
	return filepath.Join(filepath.Dir(file), name)
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// resolveSeedRefs rewrites "@entity.field=value" reference strings in a
// seed row into the resolved primary-key id of the matching row. This lets
// relational seed data point at rows created earlier in the same pass
// (e.g. a subscription's customer_id: "@customers.email=ada@acme.io").
// Unresolvable references are left as-is so the create fails loudly.
func resolveSeedRefs(ctx context.Context, fwApp *framework.App, row map[string]any) {
	for k, v := range row {
		s, ok := v.(string)
		if !ok || !strings.HasPrefix(s, "@") {
			continue
		}
		rest := s[1:]
		dot := strings.IndexByte(rest, '.')
		eq := strings.IndexByte(rest, '=')
		if dot < 1 || eq <= dot+1 {
			continue
		}
		ent, field, val := rest[:dot], rest[dot+1:eq], rest[eq+1:]
		ch, err := fwApp.CrudHandler(ent)
		if err != nil {
			continue
		}
		rows, err := ch.ListAll(ctx, framework.ListOptions{Filters: []filter.ParsedFilter{{Field: field, Op: filter.OpEq, Value: val}}, Limit: 1})
		if err != nil || len(rows) == 0 {
			continue
		}
		pk, err := ch.Entity.KeyColumn()
		if err != nil {
			continue
		}
		if id, ok := rows[0][ch.WireKey(pk)]; ok {
			row[k] = id
		}
	}
}
