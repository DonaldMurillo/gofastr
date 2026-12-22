package appgen

import (
	"fmt"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/internal/dsnredact"
)

func appSpecHasOwnerScopedEntity(bp appspec.AppSpec) bool {
	for _, e := range bp.Entities {
		if appspec.EntityDeclarationScope(e).OwnerField != "" {
			return true
		}
	}
	return false
}

// AppSpecSiteDescription returns app.description, or a description
// derived from the app name and its entities. It is never empty.
func AppSpecSiteDescription(bp appspec.AppSpec) string {
	if bp.App.Description != "" {
		return bp.App.Description
	}
	name := bp.App.Name
	if name == "" {
		name = "GoFastr"
	}
	if len(bp.Entities) == 0 {
		return name + ", built with GoFastr."
	}
	plurals := make([]string, 0, len(bp.Entities))
	for _, ent := range bp.Entities {
		plurals = append(plurals, appSpecPluralWord(ent.Name))
	}
	return name + ": manage " + joinNaturalList(plurals) + "."
}

func appSpecPluralWord(word string) string {
	w := strings.ToLower(strings.TrimSpace(word))
	switch {
	case w == "":
		return w
	case strings.HasSuffix(w, "s"):
		return w
	case strings.HasSuffix(w, "y") && len(w) > 1 && !strings.ContainsRune("aeiou", rune(w[len(w)-2])):
		return w[:len(w)-1] + "ies"
	default:
		return w + "s"
	}
}

func joinNaturalList(words []string) string {
	switch len(words) {
	case 0:
		return ""
	case 1:
		return words[0]
	case 2:
		return words[0] + " and " + words[1]
	default:
		return strings.Join(words[:len(words)-1], ", ") + ", and " + words[len(words)-1]
	}
}

func appSpecHasStatesEntity(bp appspec.AppSpec) bool {
	for _, decl := range bp.Entities {
		if decl.States != nil {
			return true
		}
	}
	return false
}

// appSpecMainPlan is what RenderAppSpecMain derives from the app spec
// before writing main.go.
type appSpecMainPlan struct {
	staticDir  string
	dbURL      string
	driver     string
	baseImport string
	hasSeed    bool
	ownerSeed  bool
}

func newAppSpecMainPlan(bp appspec.AppSpec) appSpecMainPlan {
	p := appSpecMainPlan{
		staticDir:  appSpecEffectiveStaticDir(bp),
		dbURL:      bp.App.DBURL,
		driver:     bp.App.DBDriver,
		baseImport: appSpecImportBase(bp),
		hasSeed:    len(bp.Seed) > 0,
	}
	if p.dbURL == "" && len(bp.Entities) > 0 {
		p.dbURL = "file:gofastr.db"
	}
	if p.driver == "" && (len(bp.Entities) > 0 || p.dbURL != "") {
		p.driver = "sqlite"
	}
	p.ownerSeed = p.hasSeed && bp.App.Auth.Enabled && bp.App.Admin.SeedEmail != "" &&
		bp.App.Admin.SeedPassword != "" && appSpecHasOwnerScopedEntity(bp)
	return p
}

func RenderAppSpecMain(bp appspec.AppSpec) string {
	p := newAppSpecMainPlan(bp)
	var sb strings.Builder
	writeAppSpecMainImports(&sb, bp, p)
	writeAppSpecMainFunc(&sb, bp, p)
	writeAppSpecOpenDB(&sb, p)
	writeAppSpecWebfontCheck(&sb, bp, p)
	sb.WriteString(project.GetEnvSource + "\n")
	writeAppSpecIconAndBaseURL(&sb, bp)
	if p.hasSeed {
		writeAppSpecSeedFuncs(&sb, bp, p)
		writeAppSpecSeedHelpers(&sb)
	}
	return sb.String()
}

func writeAppSpecMainImports(sb *strings.Builder, bp appspec.AppSpec, p appSpecMainPlan) {
	sb.WriteString("package main\n\n")
	sb.WriteString("import (\n")
	if p.hasSeed {
		sb.WriteString("\t\"context\"\n")
		sb.WriteString("\t\"errors\"\n")
	}
	sb.WriteString("\t\"database/sql\"\n")
	sb.WriteString("\t\"fmt\"\n")
	if len(appSpecConfiguredFontFamilies(bp.App.Theme)) > 0 {
		sb.WriteString("\t\"log\"\n")
	}
	sb.WriteString("\t\"os\"\n")
	if p.hasSeed {
		sb.WriteString("\t\"sort\"\n")
		sb.WriteString("\t\"strings\"\n")
	}
	sb.WriteString("\n")
	sb.WriteString("\tuiapp \"github.com/DonaldMurillo/gofastr/core-ui/app\"\n")
	if p.ownerSeed {
		sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/battery/auth\"\n")
	}
	if bp.App.Admin.Enabled {
		sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/battery/admin\"\n")
	}
	sb.WriteString("\tgflog \"github.com/DonaldMurillo/gofastr/battery/log\"\n")
	sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/core/dotenv\"\n")
	if p.ownerSeed {
		sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/core/handler\"\n")
	}
	if p.driver != "" || p.dbURL != "" {
		sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/core/tracing\"\n")
	}
	sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/framework\"\n")
	if p.hasSeed {
		sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/framework/crud\"\n")
		sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/framework/filter\"\n")
	}
	sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/framework/docs/mcptools\"\n")
	sb.WriteString("\tfwimage \"github.com/DonaldMurillo/gofastr/framework/image\"\n")
	sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/framework/isolation\"\n")
	sb.WriteString("\t\"github.com/DonaldMurillo/gofastr/framework/uihost\"\n")
	if p.driver != "" || p.dbURL != "" {
		for _, imp := range appSpecDriverImports(p.driver) {
			sb.WriteString(fmt.Sprintf("\t_ %q\n", imp))
		}
	}
	sb.WriteString("\n")
	sb.WriteString(fmt.Sprintf("\t%q\n", p.baseImport+"/entities"))
	sb.WriteString(")\n\n")
}

func writeAppSpecMainFunc(sb *strings.Builder, bp appspec.AppSpec, p appSpecMainPlan) {
	sb.WriteString("// main reads the command line before buildApp opens the database, so\n")
	sb.WriteString("// `migrate --help` and a bad argument answer without one.\n")
	sb.WriteString("func main() {\n\tframework.MainFunc(buildApp)\n}\n\n")
	sb.WriteString("func buildApp() (*framework.App, string, error) {\n")
	writeAppSpecMainPrelude(sb)
	writeAppSpecMainOptions(sb, bp)
	writeAppSpecMainLogAndFonts(sb, bp)
	writeAppSpecMainAuditAndHooks(sb, bp, p)
	sb.WriteString("\tsite := uiapp.NewApp(appName)\n")
	sb.WriteString("\tif err := RegisterGenerated(fwApp, site, db); err != nil {\n\t\treturn nil, \"\", err\n\t}\n")
	if p.hasSeed {
		writeAppSpecMainSeed(sb)
	}
	writeAppSpecMainMount(sb, bp, p)
	writeAppSpecMainAdmin(sb, bp)
	writeAppSpecMainStart(sb, p)
	sb.WriteString("}\n\n")
}

func writeAppSpecMainPrelude(sb *strings.Builder) {
	sb.WriteString("\t// Load .env before anything reads the environment: the DB (and\n")
	sb.WriteString("\t// its DATABASE_URL) opens before NewApp's own dotenv auto-load\n")
	sb.WriteString("\t// would run. Existing process env always wins over the files.\n")
	sb.WriteString("\t//\n")
	sb.WriteString("\t// framework.DefaultDotEnvPaths(), not a hardcoded pair: dotenv.Apply\n")
	sb.WriteString("\t// never overwrites an existing variable, so loading a SHORTER list\n")
	sb.WriteString("\t// here would pin .env's DATABASE_URL and NewApp's higher-precedence\n")
	sb.WriteString("\t// .env.<APP_ENV> could no longer win. A malformed file fails here,\n")
	sb.WriteString("\t// before a fallback database opens.\n")
	sb.WriteString("\tif err := dotenv.LoadAndApply(framework.DefaultDotEnvPaths()...); err != nil {\n\t\treturn nil, \"\", err\n\t}\n")
	sb.WriteString("\truntimeIsolation, err := isolation.Resolve(\".\")\n")
	sb.WriteString("\tif err != nil {\n\t\treturn nil, \"\", err\n\t}\n")
	sb.WriteString("\tdb, err := openDB(runtimeIsolation)\n")
	sb.WriteString("\tif err != nil {\n\t\treturn nil, \"\", err\n\t}\n\n")
}

func writeAppSpecMainOptions(sb *strings.Builder, bp appspec.AppSpec) {
	sb.WriteString("\ttranslator, err := translatorOption()\n")
	sb.WriteString("\tif err != nil {\n\t\treturn nil, \"\", err\n\t}\n")
	sb.WriteString("\toptions := []framework.AppOption{\n")
	sb.WriteString("\t\tframework.WithConfig(framework.AppConfig{Name: appName, APIPrefix: apiPrefix")
	if bp.App.EntityLLMMD != nil {
		fmt.Fprintf(sb, ", NoLLMMD: %t", !*bp.App.EntityLLMMD)
	}
	sb.WriteString("}),\n")
	sb.WriteString("\t\t// The app's translations (i18n.go): locales/<tag>.json, picked\n")
	sb.WriteString("\t\t// by the browser's Accept-Language.\n")
	sb.WriteString("\t\ttranslator,\n")
	if bp.App.LocalePrefixes {
		sb.WriteString("\t\t// Each locale under its own path (/es/pricing), with hreflang,\n")
		sb.WriteString("\t\t// sitemap and robots entries; English keeps the plain paths.\n")
		sb.WriteString("\t\tframework.WithLocalePrefixes(),\n")
	}
	sb.WriteString("\t\t// Agent-ready MCP surface: WithMCP mounts /mcp (POST JSON-RPC +\n")
	sb.WriteString("\t\t// GET SSE) plus the discovery well-knowns (/.well-known/mcp/*);\n")
	sb.WriteString("\t\t// WithMCPIntrospection adds read-only orientation tools\n")
	sb.WriteString("\t\t// (app_routes, app_readiness, app_config, …). The\n")
	sb.WriteString("\t\t// introspection tools reveal the app's shape: remove the option\n")
	sb.WriteString("\t\t// if /mcp is reachable by untrusted callers in production.\n")
	sb.WriteString("\t\t// WithMCPTools(mcptools.Register) adds framework_docs_list/get/search over the\n")
	sb.WriteString("\t\t// embedded framework docs; drop it (and the import) to shrink the binary.\n")
	sb.WriteString("\t\t// Under `gofastr dev` the framework additionally auto-enables the\n")
	sb.WriteString("\t\t// mutating control tools + log debug tools (opt-out:\n")
	sb.WriteString("\t\t// GOFASTR_DEV_MCP=0); add framework.WithMCPControl() here to opt a\n")
	sb.WriteString("\t\t// trusted production /mcp into runtime control.\n")
	sb.WriteString("\t\tframework.WithMCP(),\n")
	sb.WriteString("\t\tframework.WithMCPIntrospection(),\n")
	sb.WriteString("\t\tframework.WithMCPTools(mcptools.Register),\n")
	if bp.App.PublicOpenAPI {
		sb.WriteString("\t\t// Explicit schema disclosure requested by app.public_openapi.\n")
		sb.WriteString("\t\tframework.WithPublicOpenAPI(),\n")
	}
	sb.WriteString("\t}\n")
	sb.WriteString("\tif db != nil {\n\t\toptions = append(options, framework.WithDB(db))\n\t}\n")
	sb.WriteString("\tfwApp := framework.NewApp(options...)\n")
}

func writeAppSpecMainLogAndFonts(sb *strings.Builder, bp appspec.AppSpec) {
	sb.WriteString("\t// Structured logging (battery/log zero-value canon): per-app file\n")
	sb.WriteString("\t// sink, access log, panic recovery, colorized dev console. Under\n")
	sb.WriteString("\t// `gofastr dev` its MCP debug tools (log_recent, log_filter,\n")
	sb.WriteString("\t// log_metrics, log_set_level) auto-register so a connected agent\n")
	sb.WriteString("\t// can read recent requests and errors; they stay OFF outside dev,\n")
	sb.WriteString("\t// access logs carry client IPs. Set EnableMCP: true here only when\n")
	sb.WriteString("\t// a production /mcp is reachable solely by trusted callers.\n")
	sb.WriteString("\tfwApp.RegisterPlugin(gflog.New(gflog.Config{}))\n")
	if len(appSpecConfiguredFontFamilies(bp.App.Theme)) > 0 {
		sb.WriteString("\twarnMissingWebfonts()\n")
	}
}

func writeAppSpecWebfontCheck(sb *strings.Builder, bp appspec.AppSpec, p appSpecMainPlan) {
	fams := appSpecConfiguredFontFamilies(bp.App.Theme)
	if len(fams) == 0 {
		return
	}
	sb.WriteString("// warnMissingWebfonts logs each theme webfont that is not under the\n")
	sb.WriteString("// static dir; the page then falls back to system fonts.\n")
	sb.WriteString("func warnMissingWebfonts() {\n")
	sb.WriteString("\tfor _, fontFile := range []string{\n")
	for _, fam := range fams {
		sb.WriteString(fmt.Sprintf("\t\t%q,\n", appSpecFontRelPath(p.staticDir, fam)))
	}
	sb.WriteString("\t} {\n")
	sb.WriteString("\t\tif _, statErr := os.Stat(fontFile); statErr != nil {\n")
	sb.WriteString("\t\t\tlog.Printf(\"gofastr: webfont %s is missing, falling back to system fonts. Add the .woff2 there (the strict CSP blocks the Google CDN, so fonts must be self-hosted). See `gofastr docs app-spec`.\", fontFile)\n")
	sb.WriteString("\t\t}\n")
	sb.WriteString("\t}\n")
	sb.WriteString("}\n\n")
}

func writeAppSpecMainAuditAndHooks(sb *strings.Builder, bp appspec.AppSpec, p appSpecMainPlan) {
	sb.WriteString("\tentities.RegisterAll(fwApp)\n")
	switch {
	case p.hasSeed && appSpecHasStatesEntity(bp):
		sb.WriteString("\t// An entity declares states and the seed writes rows: seeded rows may\n")
		sb.WriteString("\t// start at any state under the audited state override below, and an\n")
		sb.WriteString("\t// override is refused on an entity with no audit log, so enable it\n")
		sb.WriteString("\t// here (WithAuditLog creates audit_log when it does not exist).\n")
		sb.WriteString("\tfwApp.WithAuditLog(framework.AuditConfig{})\n")
	case bp.App.Admin.Enabled:
		sb.WriteString("\t// The admin writes entities under elevation, and its Audit log page and\n")
		sb.WriteString("\t// dashboard read audit_log: record every entity write there\n")
		sb.WriteString("\t// (WithAuditLog creates audit_log when it does not exist).\n")
		sb.WriteString("\tif db != nil {\n\t\tfwApp.WithAuditLog(framework.AuditConfig{})\n\t}\n")
	}
	for _, hook := range bp.Hooks {
		handler := strings.TrimSpace(hook.Handler)
		lifecycle, known := appspec.AppSpecHookTypes[hook.When]
		if !project.IsGoIdentifier(handler) || !known {
			continue
		}
		sb.WriteString(fmt.Sprintf("\tfwApp.HookRegistry(%q).RegisterHook(%s, %s)\n", hook.Entity, lifecycle, handler))
	}
}

func writeAppSpecMainSeed(sb *strings.Builder) {
	sb.WriteString("\tfwApp.WithSeed(func(ctx context.Context) error { return seedDemoData(ctx, fwApp, db) })\n")
}

func writeAppSpecSeedFuncs(sb *strings.Builder, bp appspec.AppSpec, p appSpecMainPlan) {
	sb.WriteString("\n// seedDemoData writes the app spec's seed rows into tables that are still\n")
	sb.WriteString("// empty, entity by entity in declared order.\n")
	sb.WriteString("func seedDemoData(ctx context.Context, fwApp *framework.App, db *sql.DB) error {\n")
	sb.WriteString("\tctx = framework.WithStateOverride(ctx, \"seed\")\n")
	if p.ownerSeed {
		sb.WriteString("\t// Resolve the bootstrap admin (created by the earlier-registered\n")
		sb.WriteString("\t// admin seed hook) so the demo rows are owned by them; a fresh\n")
		sb.WriteString("\t// signup then starts with an empty workspace and adds its own.\n")
		sb.WriteString("\t// CreateOne stamps the owner column from this user.\n")
		sb.WriteString(fmt.Sprintf("\tif u, _, err := auth.NewEntityUserStore(db, \"auth_users\").FindByEmail(ctx, %q); err == nil && u != nil {\n", bp.App.Admin.SeedEmail))
		sb.WriteString("\t\tctx = handler.SetUser(ctx, u)\n")
		sb.WriteString("\t}\n")
	}
	sb.WriteString("\tfor _, s := range seedData() {\n")
	sb.WriteString("\t\tif err := seedEntityRows(ctx, fwApp, s); err != nil {\n\t\t\treturn err\n\t\t}\n")
	sb.WriteString("\t}\n")
	sb.WriteString("\treturn nil\n")
	sb.WriteString("}\n")
	sb.WriteString("\n// seedEntityRows creates one entity's seed rows when its table is empty.\n")
	sb.WriteString("func seedEntityRows(ctx context.Context, fwApp *framework.App, s seedEntity) error {\n")
	sb.WriteString("\tch, err := fwApp.CrudHandler(s.Entity)\n")
	sb.WriteString("\tif err != nil {\n\t\treturn fmt.Errorf(\"seed %s: no handler: %w\", s.Entity, err)\n\t}\n")
	sb.WriteString("\tn, err := ch.CountAll(ctx, framework.ListOptions{})\n")
	sb.WriteString("\tif err != nil {\n\t\treturn fmt.Errorf(\"seed %s: count: %w\", s.Entity, err)\n\t}\n")
	sb.WriteString("\tif n > 0 {\n\t\treturn nil\n\t}\n")
	sb.WriteString("\tfor i, row := range s.Rows {\n")
	sb.WriteString("\t\tresolveSeedRefs(ctx, fwApp, row)\n")
	sb.WriteString("\t\tif _, err := ch.CreateOne(ctx, row); err != nil {\n")
	sb.WriteString("\t\t\treturn seedCreateError(s.Entity, i+1, err)\n")
	sb.WriteString("\t\t}\n")
	sb.WriteString("\t}\n")
	sb.WriteString("\treturn nil\n")
	sb.WriteString("}\n")
}

func writeAppSpecMainMount(sb *strings.Builder, bp appspec.AppSpec, p appSpecMainPlan) {
	extraUIOpts := fmt.Sprintf(", uihost.WithDescription(%q)", AppSpecSiteDescription(bp))
	extraUIOpts += ", uihost.WithAppIcons(fwimage.AppIcons(appIconPNG()))"
	sitemapExclude := ""
	robotsDisallow := `"/__gofastr/"`
	if bp.App.Admin.Enabled {
		adminPath := strings.TrimRight(bp.App.Admin.Path, "/")
		if adminPath == "" {
			adminPath = "/admin"
		}
		sitemapExclude = fmt.Sprintf(", ExcludePaths: []string{%q}", adminPath)
		robotsDisallow += fmt.Sprintf(", %q", adminPath)
	}
	extraUIOpts += fmt.Sprintf(", uihost.WithSitemap(uihost.SitemapConfig{BaseURL: appBaseURL()%s})", sitemapExclude)
	extraUIOpts += fmt.Sprintf(", uihost.WithRobots(uihost.RobotsConfig{Disallow: []string{%s}})", robotsDisallow)
	if bp.App.PWA.Enabled {
		extraUIOpts += ", " + appSpecPWAOptionLiteral(bp)
	}
	if bp.App.LLMMD {
		extraUIOpts += ", uihost.WithPublicLLMMD()"
	}
	extraUIOpts += ", uihost.WithStrict()"
	staticOpt := ""
	if p.staticDir != "" {
		staticOpt = fmt.Sprintf("uihost.WithStaticDir(%q), ", p.staticDir)
	}
	sb.WriteString("\t// Add app styles in owned .style.css sheets with gofastr gen styles.\n")
	fmt.Fprintf(sb, "\tfwApp.Mount(uihost.New(site, %suihost.WithCustomCSS(fontFaceCSS)%s))\n", staticOpt, extraUIOpts)
}

func writeAppSpecMainAdmin(sb *strings.Builder, bp appspec.AppSpec) {
	if !bp.App.Admin.Enabled {
		return
	}
	adminPath := bp.App.Admin.Path
	if adminPath == "" {
		adminPath = "/admin"
	}
	adminRole := bp.App.Admin.Role
	if adminRole == "" {
		adminRole = "admin"
	}
	sb.WriteString(fmt.Sprintf("\tadminCfg := admin.Config{PathPrefix: %q, Title: appName, AdminRole: %q, LoginPath: %q, UI: appUI, DB: db, AuditTable: \"audit_log\", AllEntities: true, SavedViews: true}\n",
		adminPath, adminRole, bp.App.Admin.LoginPath))
	sb.WriteString("\tapplyAdminBatteryConfigurators(&adminCfg)\n")
	sb.WriteString("\tfwApp.RegisterBattery(admin.New(adminCfg))\n")
}

func writeAppSpecMainStart(sb *strings.Builder, p appSpecMainPlan) {
	sb.WriteString("\taddr, err := runtimeIsolation.Addr(getEnv(\"PORT\", \"localhost:8080\"))\n")
	sb.WriteString("\tif err != nil {\n\t\treturn nil, \"\", err\n\t}\n")
	sb.WriteString("\t// Banner fires via OnReady: only after auto-migrate, hooks, and the\n")
	sb.WriteString("\t// port bind all succeeded. Printing before serving would announce a\n")
	sb.WriteString("\t// server that may never come up.\n")
	sb.WriteString("\tfwApp.OnReady(func(boundAddr string) {\n\t\tfmt.Printf(\"Server running at http://%s\\n\", boundAddr)\n\t})\n")
	if p.driver == "" && p.dbURL == "" {
		sb.WriteString("\t// framework.MainFunc serves the App at addr and exits when it returns.\n")
	} else {
		sb.WriteString("\t// framework.MainFunc serves the App at addr. `./<binary> migrate` instead\n")
		sb.WriteString("\t// applies the schema (auto-migrate and seeds) and exits without serving,\n")
		sb.WriteString("\t// for a platform's pre-deploy step.\n")
	}
	sb.WriteString("\treturn fwApp, addr, nil\n")
}

func writeAppSpecOpenDB(sb *strings.Builder, p appSpecMainPlan) {
	sb.WriteString("func openDB(runtimeIsolation *isolation.Runtime) (*sql.DB, error) {\n")
	if p.driver == "" && p.dbURL == "" {
		sb.WriteString("\treturn nil, nil\n")
		sb.WriteString("}\n\n")
		return
	}
	sb.WriteString(fmt.Sprintf("\tdriver := getEnv(\"DB_DRIVER\", %q)\n", p.driver))
	fallbackDSN := p.dbURL
	if dsnredact.HasSecret(p.dbURL) || isSelfEnvRef("DATABASE_URL", p.dbURL) {
		fallbackDSN = ""
	}
	sb.WriteString(fmt.Sprintf("\tdsn := getEnv(\"DATABASE_URL\", %q)\n", fallbackDSN))
	if fallbackDSN == "" {
		sb.WriteString("\tif dsn == \"\" {\n\t\treturn nil, fmt.Errorf(\"DATABASE_URL is not set: the generated .env supplies it; copy it next to the binary or export the variable\")\n\t}\n")
	}
	sb.WriteString("\tresolvedDriver, resolvedDSN, err := runtimeIsolation.Database(driver, dsn)\n")
	sb.WriteString("\tif err != nil {\n\t\treturn nil, err\n\t}\n")
	sb.WriteString("\tdriver, dsn = resolvedDriver, resolvedDSN\n")
	sb.WriteString("\tswitch driver {\n")
	sb.WriteString("\tcase \"\", \"none\":\n\t\treturn nil, nil\n")
	sb.WriteString("\tcase \"sqlite\", \"sqlite3\":\n\t\treturn tracing.OpenDB(\"sqlite3\", dsn)\n")
	sb.WriteString("\tcase \"postgres\", \"postgresql\":\n\t\treturn tracing.OpenDB(\"postgres\", dsn)\n")
	sb.WriteString("\tdefault:\n\t\treturn nil, fmt.Errorf(\"unsupported db driver %q\", driver)\n")
	sb.WriteString("\t}\n")
	sb.WriteString("}\n\n")
}

func writeAppSpecIconAndBaseURL(sb *strings.Builder, bp appspec.AppSpec) {
	iconFrom, iconTo := appSpecIconStops(bp)
	sb.WriteString("// appIconPNG generates the app's icon source at startup: a diagonal\n")
	sb.WriteString("// gradient in the app spec's primary color. fwimage.AppIcons derives\n")
	sb.WriteString("// the sized PNGs passed to uihost.WithAppIcons for /favicon.ico and head links.\n")
	sb.WriteString("// Have a real logo? Embed it and return those bytes instead:\n")
	sb.WriteString("//\n")
	sb.WriteString("//\t//go:embed logo.png\n")
	sb.WriteString("//\tvar logo []byte\n")
	sb.WriteString("func appIconPNG() []byte {\n")
	sb.WriteString(fmt.Sprintf("\timg, err := fwimage.NewGradient(512, 512, %q, %q)\n", iconFrom, iconTo))
	sb.WriteString("\tif err != nil {\n\t\treturn nil // fwimage.AppIcons warns and skips on undecodable input\n\t}\n")
	sb.WriteString("\tb, err := img.PNG().Bytes()\n")
	sb.WriteString("\tif err != nil {\n\t\treturn nil\n\t}\n")
	sb.WriteString("\treturn b\n")
	sb.WriteString("}\n\n")
	sb.WriteString("// appBaseURL is the canonical origin used in sitemap.xml <loc> entries\n")
	sb.WriteString("// (they must be absolute URLs). Set APP_BASE_URL when deploying; the\n")
	sb.WriteString("// fallback keeps local dev and tests working out of the box.\n")
	sb.WriteString("func appBaseURL() string {\n")
	if fallbackBase := strings.TrimRight(bp.App.BaseURL, "/"); fallbackBase != "" {
		sb.WriteString(fmt.Sprintf("\treturn getEnv(\"APP_BASE_URL\", %q)\n", fallbackBase))
		sb.WriteString("}\n")
		return
	}
	sb.WriteString("\treturn getEnv(\"APP_BASE_URL\", devBaseURL)\n")
	sb.WriteString("}\n\n")
	sb.WriteString("// devBaseURL is the local dev origin appBaseURL falls back to; the app\n")
	sb.WriteString("// spec sets no app.base_url.\n")
	sb.WriteString(fmt.Sprintf("const devBaseURL = %q\n", appspec.DevBaseURL))
}

func writeAppSpecSeedHelpers(sb *strings.Builder) {
	sb.WriteString("\n// resolveSeedRefs rewrites \"@entity.field=value\" reference strings in a\n")
	sb.WriteString("// seed row into the resolved primary-key id of the matching row. This lets\n")
	sb.WriteString("// relational seed data point at rows created earlier in the same pass\n")
	sb.WriteString("// (e.g. a subscription's customer_id: \"@customers.email=ada@acme.io\").\n")
	sb.WriteString("// Unresolvable references are left as-is so the create fails loudly.\n")
	sb.WriteString("func resolveSeedRefs(ctx context.Context, fwApp *framework.App, row map[string]any) {\n")
	sb.WriteString("\tfor k, v := range row {\n")
	sb.WriteString("\t\ts, ok := v.(string)\n")
	sb.WriteString("\t\tif !ok || !strings.HasPrefix(s, \"@\") {\n\t\t\tcontinue\n\t\t}\n")
	sb.WriteString("\t\trest := s[1:]\n")
	sb.WriteString("\t\tdot := strings.IndexByte(rest, '.')\n")
	sb.WriteString("\t\teq := strings.IndexByte(rest, '=')\n")
	sb.WriteString("\t\tif dot < 1 || eq <= dot+1 {\n\t\t\tcontinue\n\t\t}\n")
	sb.WriteString("\t\tent, field, val := rest[:dot], rest[dot+1:eq], rest[eq+1:]\n")
	sb.WriteString("\t\tch, err := fwApp.CrudHandler(ent)\n")
	sb.WriteString("\t\tif err != nil {\n\t\t\tcontinue\n\t\t}\n")
	sb.WriteString("\t\trows, err := ch.ListAll(ctx, framework.ListOptions{Filters: []filter.ParsedFilter{{Field: field, Op: filter.OpEq, Value: val}}, Limit: 1})\n")
	sb.WriteString("\t\tif err != nil || len(rows) == 0 {\n\t\t\tcontinue\n\t\t}\n")
	sb.WriteString("\t\tpk, err := ch.Entity.KeyColumn()\n")
	sb.WriteString("\t\tif err != nil {\n\t\t\tcontinue\n\t\t}\n")
	sb.WriteString("\t\tif id, ok := rows[0][ch.WireKey(pk)]; ok {\n\t\t\trow[k] = id\n\t\t}\n")
	sb.WriteString("\t}\n")
	sb.WriteString("}\n")
	sb.WriteString("\n// seedCreateError renders a failed seed insert with the per-field detail\n")
	sb.WriteString("// the CRUD validator already computed. ValidationError.Error() is the\n")
	sb.WriteString("// bare string \"validation failed\": the messages worth reading live in\n")
	sb.WriteString("// Fields(), so a plain %w would abort the boot with zero actionable\n")
	sb.WriteString("// information. Unwrap, print every field message (sorted, so the output\n")
	sb.WriteString("// is stable), and name the row by its one-based position in the\n")
	sb.WriteString("// app spec's seed: block. The position, never a row value, is the\n")
	sb.WriteString("// label: this error aborts the boot and Main prints it, so its text lands\n")
	sb.WriteString("// in application logs, and seed rows carry admin emails and passwords.\n")
	sb.WriteString("func seedCreateError(entity string, index int, err error) error {\n")
	sb.WriteString("\tvar ve *crud.ValidationError\n")
	sb.WriteString("\tif !errors.As(err, &ve) || len(ve.Fields()) == 0 {\n")
	sb.WriteString("\t\treturn fmt.Errorf(\"seed %s: %w\", entity, err)\n")
	sb.WriteString("\t}\n")
	sb.WriteString("\tnames := make([]string, 0, len(ve.Fields()))\n")
	sb.WriteString("\tfor name := range ve.Fields() {\n")
	sb.WriteString("\t\tnames = append(names, name)\n")
	sb.WriteString("\t}\n")
	sb.WriteString("\tsort.Strings(names)\n")
	sb.WriteString("\tvar b strings.Builder\n")
	sb.WriteString("\tfmt.Fprintf(&b, \"seed %s row %d failed validation:\", entity, index)\n")
	sb.WriteString("\tfor _, name := range names {\n")
	sb.WriteString("\t\tfor _, msg := range ve.Fields()[name] {\n")
	sb.WriteString("\t\t\tfmt.Fprintf(&b, \"\\n  - %s: %s\", name, msg)\n")
	sb.WriteString("\t\t}\n")
	sb.WriteString("\t}\n")
	sb.WriteString("\treturn fmt.Errorf(\"%s\\ncause: %w\", b.String(), err)\n")
	sb.WriteString("}\n")
}

func appSpecIconStops(bp appspec.AppSpec) (string, string) {
	from := "#4338CA"
	if v, ok := bp.App.Theme["primary"]; ok && isHexRGB(v) {
		from = strings.ToUpper(v)
	}
	var r, g, b int
	fmt.Sscanf(from[1:], "%02X%02X%02X", &r, &g, &b)
	to := fmt.Sprintf("#%02X%02X%02X", r*55/100, g*55/100, b*55/100)
	return from, to
}

func isHexRGB(s string) bool {
	if len(s) != 7 || s[0] != '#' {
		return false
	}
	for _, c := range s[1:] {
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f', c >= 'A' && c <= 'F':
		default:
			return false
		}
	}
	return true
}

func appSpecDriverImports(driver string) []string {
	switch strings.ToLower(strings.TrimSpace(driver)) {
	case "", "sqlite", "sqlite3", "postgres", "postgresql":
		return []string{"github.com/DonaldMurillo/gofastr/sqlite/stdlib", "github.com/lib/pq"}
	default:
		return nil
	}
}
