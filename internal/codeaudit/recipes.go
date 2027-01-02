// Package codeaudit implements GoFastr's 3-tier code architecture and recipe auditor.
package codeaudit

import "strings"

// Recipe describes one canonical GoFastr pattern and package set.
type Recipe struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Category    string   `json:"category"`
	Packages    []string `json:"packages"`
	Keywords    []string `json:"keywords"`
	WhenToUse   string   `json:"when_to_use"`
	Avoid       string   `json:"avoid"`
	Snippet     string   `json:"snippet"`
	ContractIDs []string `json:"contract_ids,omitempty"`
}

// CanonicalRecipes returns the authoritative list of GoFastr recipes.
func CanonicalRecipes() []Recipe {
	return []Recipe{
		{
			ID:        "screens-layout",
			Title:     "Product Shell, Brand Theme & Composed Screens (ui-composition-recipes)",
			Category:  "ui",
			Packages:  []string{"framework/uihost", "core-ui/app", "framework/ui", "framework/ui/theme"},
			Keywords:  []string{"screen", "page", "html", "template", "layout", "css", "ssr", "view", "dashboard", "shell", "header", "footer", "sidebar", "landing", "theme", "brand", "dark"},
			WhenToUse: "Every HTML page, app shell, or public site in a GoFastr app. Read `gofastr docs ui-composition-recipes` and replace starter placeholder chrome.",
			Avoid:     "Never leave the starter ContainerNarrow layout or flat default theme untouched, and never render raw HTML strings, html/template pages, or ad-hoc CSS outside <name>.style.css.",
			Snippet: `// 1. Brand the theme (light + dark):
site := app.NewApp("Acme").WithTheme(uitheme.Default(uitheme.Overrides{
    Primary: "#1D4ED8", Background: "#F8FAFC", Surface: "#FFFFFF",
    Dark: &uitheme.Overrides{Primary: "#60A5FA", Background: "#0B1120", Surface: "#111827"},
}))
// 2. Real shell: run 'gofastr generate package siteheader' (+ 'sitefooter'), or compose ui.ContentRow + ui.Sidebar + ui.ThemeToggle.
// 3. Lead each screen with one dominant surface (ui.RecordSummary + ui.MetricBand, ui.HeroSplit, ui.PaneHost, or ui.FilterToolbar + ui.DataTable/ui.Gallery):
site.RegisterScreen(app.NewScreen("/orders", app.NewContextComponent(func(ctx context.Context) render.HTML {
    return ui.Stack(ui.StackConfig{Gap: ui.GapLG},
        ui.RecordSummary(ui.RecordSummaryConfig{Title: "Active orders", Metrics: ui.MetricBand(ui.MetricBandConfig{Items: kpis})}),
        ui.DataTable(ui.DataTableConfig{Responsive: ui.ResponsiveRows}, orders, cols...),
    )
})), nil)`,
			ContractIDs: []string{"GOFASTR2005", "GOFASTR2007", "GOFASTR2010", "GOFASTR1801"},
		},
		{
			ID:        "auth",
			Title:     "Authentication & Sessions (battery/auth)",
			Category:  "auth",
			Packages:  []string{"battery/auth", "framework/access", "framework/routegroup"},
			Keywords:  []string{"auth", "login", "signin", "session", "cookie", "jwt", "password", "bcrypt", "user", "oauth"},
			WhenToUse: "Any app with user sign-in, cookie sessions, bearer tokens, or protected screens/APIs.",
			Avoid:     "Never hand-roll JWT parsing, gorilla/sessions, manual http.SetCookie session cookies, or raw POST /login handlers.",
			Snippet: `authMgr := auth.New(authCfg)
fwApp.Use(auth.SessionMiddleware(authMgr))
protected := fwApp.Group("/app", routegroup.WithAccess(auth.RequireSession()))`,
			ContractIDs: []string{"GOFASTR1902", "GOFASTR1903", "GOFASTR1906", "GOFASTR2008"},
		},
		{
			ID:        "multi-tenant",
			Title:     "Multi-Tenant Isolation (framework/tenant)",
			Category:  "tenant",
			Packages:  []string{"framework/tenant", "framework/entity"},
			Keywords:  []string{"tenant", "multi-tenant", "multitenant", "org", "organization", "workspace", "saas", "isolation"},
			WhenToUse: "Any B2B or workspace-scoped app storing rows per tenant/organization.",
			Avoid:     "Never add a tenant_id/org_id column without Scope.MultiTenant: true, and never enable MultiTenant without mounting tenant.ResolveMiddleware or tenant.TenantMiddleware.",
			Snippet: `fwApp.Use(tenant.ResolveMiddleware(resolveTenantFromSession))
fwApp.Entity("invoices", entity.EntityConfig{
    Fields: []entity.Field{{Name: "tenant_id"}, {Name: "total"}},
    Scope:  &entity.ScopeConfig{MultiTenant: true},
})`,
			ContractIDs: []string{"GOFASTR1901", "GOFASTR1905"},
		},
		{
			ID:        "entities-crud",
			Title:     "Entities, Auto-CRUD & Hooks (framework/entity)",
			Category:  "data",
			Packages:  []string{"framework/entity", "framework", "framework/hook"},
			Keywords:  []string{"crud", "entity", "rest", "api", "sql", "repo", "repository", "database", "model"},
			WhenToUse: "Standard resource collections needing list/get/create/update/delete, filtering, pagination, OpenAPI, and MCP tools.",
			Avoid:     "Never hand-write GET/POST/PUT/DELETE handlers or raw SQL queries over tables that belong to a declared entity.",
			Snippet: `fwApp.Entity("orders", entity.EntityConfig{
    Scope: &entity.ScopeConfig{OwnerField: "user_id"},
})
framework.OnBeforeCreate[Order](fwApp, "orders", validateOrder)`,
			ContractIDs: []string{"GOFASTR2001", "GOFASTR2003", "GOFASTR2004", "GOFASTR1703"},
		},
		{
			ID:          "middleware",
			Title:       "Cross-Cutting Middleware (app.Use + defaults)",
			Category:    "middleware",
			Packages:    []string{"framework", "framework/routegroup"},
			Keywords:    []string{"middleware", "cors", "csp", "headers", "recover", "timeout", "ratelimit", "logging"},
			WhenToUse:   "Security headers, CSP, panic recovery, timeouts, CORS, request logging, and route-group access checks.",
			Avoid:       "Never disable WithoutDefaultMiddleware or manually write Access-Control-Allow-Origin / X-Frame-Options / Content-Security-Policy inside individual handlers.",
			Snippet:     `fwApp.Use(myMiddleware) // default recovery, security headers, CSP, and timeout are automatic`,
			ContractIDs: []string{"GOFASTR1419", "GOFASTR2009"},
		},
		{
			ID:        "ui-components",
			Title:     "Design-System Primitives & Composition (framework/ui & headless)",
			Category:  "ui",
			Packages:  []string{"framework/ui", "framework/headless", "core-ui/widget/preset"},
			Keywords:  []string{"table", "form", "modal", "dialog", "filter", "toolbar", "tabs", "toast", "pagination", "dropdown", "card", "hero", "metrics", "timeline", "gallery", "detail", "recordsummary", "chrome"},
			WhenToUse: "RecordSummary + MetricBand, HeroSplit, Timeline, DetailList, FilterToolbar + DataTable/Gallery, forms, modals, tabs, badges, and ThemeToggle.",
			Avoid:     "Never hand-roll modal-backdrop or filter-bar divs, custom pagination JS, inline style/script tags, or uniform card walls without a dominant focal element.",
			Snippet: `ui.HeroSplit(ui.HeroSplitConfig{Ratio: ui.HeroSplitCopyWide, Copy: leadCopy, Media: primaryArtifact})
ui.FilterToolbar(ui.FilterToolbarConfig{Action: "/catalog", Dropdown: true, Compact: true, Search: &ui.FilterSearch{Name: "q"}, Facets: facets})
ui.Form(ui.FormConfig{Action: "/orders", Method: "POST", Ctx: ctx}, fields...)`,
			ContractIDs: []string{"GOFASTR2005", "GOFASTR2006", "GOFASTR2010", "GOFASTR1804", "GOFASTR1805"},
		},
		{
			ID:        "testing-hygiene",
			Title:     "Route, Auth & Multi-Tenant Tests (framework.TestHarness)",
			Category:  "testing",
			Packages:  []string{"framework", "framework/testkit"},
			Keywords:  []string{"test", "testing", "coverage", "401", "403", "harness", "hygiene", "security"},
			WhenToUse: "Every package registering routes, screens, or entities — especially auth-protected and multi-tenant surfaces.",
			Avoid:     "Never ship screens/handlers/entities without *_test.go coverage or guarded routes without explicit 401 anonymous and 403 cross-tenant/role denial tests.",
			Snippet: `func TestAdminRequiresAuth(t *testing.T) {
    th := framework.TestHarness(t, newApp())
    th.Get("/admin/users").AssertStatus(t, http.StatusUnauthorized)
    th.AsUser(nonAdmin).Get("/admin/users").AssertStatus(t, http.StatusForbidden)
    th.AsUser(admin).Get("/admin/users").AssertStatus(t, http.StatusOK)
}`,
			ContractIDs: []string{"GOFASTR1101", "GOFASTR1102", "GOFASTR1103", "GOFASTR1111"},
		},
		{
			ID:        "background-jobs",
			Title:     "Background Jobs & Scheduled Tasks (battery/queue & framework/cron)",
			Category:  "battery",
			Packages:  []string{"battery/queue", "framework/cron", "framework/outbox"},
			Keywords:  []string{"job", "jobs", "queue", "async", "worker", "background", "cron", "schedule", "ticker", "goroutine", "outbox"},
			WhenToUse: "Any async task (email send, invoice PDF, webhook dispatch, report export) or recurring job.",
			Avoid:     "Never spawn unmanaged `go func()` in HTTP handlers or bare `time.NewTicker` loops that drop work on deploys and skip retries.",
			Snippet: `_ = q.Enqueue(ctx, queue.Job{Type: "send_invoice_pdf", Payload: payload})
sched := cron.NewScheduler()
_ = sched.Register(cron.CronJob{Name: "daily-digest", Spec: "0 9 * * *", Run: runDailyDigest})
fwApp.AddCron(sched)`,
			ContractIDs: []string{"GOFASTR2002", "GOFASTR2011"},
		},
		{
			ID:        "webhooks",
			Title:     "Signed Inbound & Outbound Webhooks (battery/webhook)",
			Category:  "battery",
			Packages:  []string{"battery/webhook", "framework/outbox"},
			Keywords:  []string{"webhook", "webhooks", "hmac", "signature", "stripe", "callback", "hook", "event"},
			WhenToUse: "Receiving third-party provider webhooks (Stripe, GitHub, Slack) or delivering signed outbound events with retries.",
			Avoid:     "Never mount an unverified POST /webhooks/... handler without HMAC signature verification on the raw request body.",
			Snippet: `stripeFmt := webhook.SignatureFormat{Header: "Stripe-Signature", Prefix: "t={timestamp},v1=", Signed: "{timestamp}.{body}"}
h, _ := webhook.IngestHandler(webhook.IngestConfig{Source: "stripe", Verifier: stripeFmt.Verifier(secret, webhook.DefaultTimestampTolerance), Store: inboundStore})
r.Post("/webhooks/stripe", h)`,
			ContractIDs: []string{"GOFASTR1907", "GOFASTR2002"},
		},
		{
			ID:        "email",
			Title:     "Transactional Email & Notifications (battery/email & battery/notify)",
			Category:  "battery",
			Packages:  []string{"battery/email", "battery/notify"},
			Keywords:  []string{"email", "mail", "smtp", "resend", "sendgrid", "mailgun", "notification", "transactional"},
			WhenToUse: "Password resets, magic links, receipts, digests, and multi-channel notifications.",
			Avoid:     "Never dial net/smtp or wire raw third-party SMTP SDKs directly; battery/email includes dev preview, test capture, and queue integration.",
			Snippet: `mailer := email.NewSMTPSender(emailCfg)
_ = mailer.Send(ctx, email.Email{To: []string{to}, Subject: "Invoice ready", HTMLBody: body})`,
			ContractIDs: []string{"GOFASTR2002"},
		},
		{
			ID:          "uploads-storage",
			Title:       "File Uploads & Object Storage (battery/storage & framework/file)",
			Category:    "battery",
			Packages:    []string{"battery/storage", "framework/file", "framework/imagefield"},
			Keywords:    []string{"upload", "uploads", "file", "files", "storage", "s3", "bucket", "image", "avatar", "multipart", "attachment"},
			WhenToUse:   "User-uploaded files, avatars, invoice PDFs, or attachments needing MIME/size validation and signed URLs.",
			Avoid:       "Never write raw r.FormFile bytes straight to local disk via os.Create/os.WriteFile without path sanitization, MIME checks, or battery/storage.",
			Snippet:     `err := store.Save(ctx, key, fileReader)`,
			ContractIDs: []string{"GOFASTR2002", "GOFASTR2013"},
		},
		{
			ID:          "realtime-polling",
			Title:       "Freshness Ladder: data-cui-poll First, /__gofastr/sse Last Resort",
			Category:    "ui",
			Packages:    []string{"framework/ui", "framework/live", "framework/uihost"},
			Keywords:    []string{"sse", "realtime", "real-time", "live", "poll", "polling", "stream", "event-stream", "websocket", "push"},
			WhenToUse:   "Live status badges, dashboards, job progress, and collaborative feeds.",
			Avoid:       "Never hand-roll Content-Type: text/event-stream handlers or bespoke browser EventSource scripts; use data-cui-poll first, or the single /__gofastr/sse bus via framework/live.",
			Snippet:     `html.Div(html.DivConfig{Attrs: render.Attrs{"data-cui-poll": "5s", "data-cui-poll-src": "/status"}}, statusView)`,
			ContractIDs: []string{"GOFASTR1803", "GOFASTR2012"},
		},
		{
			ID:          "raw-sql-hygiene",
			Title:       "Typed Repositories & Safe Raw SQL Hygiene",
			Category:    "data",
			Packages:    []string{"framework", "framework/entity", "framework/tenant"},
			Keywords:    []string{"sql", "raw-sql", "query", "reporting", "analytics", "injection", "parameterized", "select"},
			WhenToUse:   "Reading/writing entity records (use app.Reader / typed repo) or complex analytical reporting queries.",
			Avoid:       "Never concatenate user strings into SQL queries or run unscoped SELECT queries in multi-tenant apps without tenant_id filtering.",
			Snippet:     `rows, err := db.QueryContext(ctx, "SELECT total FROM invoices WHERE tenant_id = ?", tid) // reporting-query: summary`,
			ContractIDs: []string{"GOFASTR2003", "GOFASTR1905"},
		},
		{
			ID:          "batteries",
			Title:       "GoFastr Batteries Overview (cache, search, telemetry, admin, relay)",
			Category:    "battery",
			Packages:    []string{"battery/cache", "battery/search", "battery/telemetry", "battery/admin", "battery/relay"},
			Keywords:    []string{"battery", "batteries", "cache", "search", "telemetry", "admin", "relay", "overview"},
			WhenToUse:   "Caching, full-text search, observability, admin consoles, and vendor analytics proxies.",
			Avoid:       "Never wire ad-hoc third-party cache, search, or cron libraries when a GoFastr battery integrates with lifecycle, telemetry, and test harnesses.",
			Snippet:     `fwApp.Use(batteryMiddleware) // run 'gofastr docs overview' to list every available battery`,
			ContractIDs: []string{"GOFASTR2002"},
		},
	}
}

// ValidRecipeID reports whether id matches a registered canonical GoFastr recipe.
func ValidRecipeID(id string) bool {
	for _, r := range CanonicalRecipes() {
		if r.ID == id {
			return true
		}
	}
	return false
}

// LookupRecipe returns the canonical recipe by ID.
func LookupRecipe(id string) (Recipe, bool) {
	for _, r := range CanonicalRecipes() {
		if r.ID == id {
			return r, true
		}
	}
	return Recipe{}, false
}

// MatchRecipes filters canonical recipes by free-text intent/topic query.
func MatchRecipes(query string) []Recipe {
	all := CanonicalRecipes()
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" || q == "all" || q == "*" {
		return all
	}
	tokens := strings.FieldsFunc(q, func(r rune) bool {
		return r == ' ' || r == ',' || r == '/' || r == '-' || r == '_'
	})
	var matched []Recipe
	for _, rec := range all {
		hay := strings.ToLower(rec.ID + " " + rec.Title + " " + rec.Category + " " + rec.WhenToUse + " " + strings.Join(rec.Keywords, " ") + " " + strings.Join(rec.Packages, " "))
		hit := false
		for _, tok := range tokens {
			if tok != "" && strings.Contains(hay, tok) {
				hit = true
				break
			}
		}
		if hit {
			matched = append(matched, rec)
		}
	}
	if len(matched) == 0 {
		return all
	}
	return matched
}
