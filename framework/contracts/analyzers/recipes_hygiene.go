package analyzers

import (
	"fmt"
	"go/ast"
	"go/token"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

func init() {
	contracts.Register(&contracts.Analyzer{
		Name: "recipes_hygiene",
		Doc:  "Multi-tenant wiring/scoping, unguarded sensitive GET routes, static missing-test hygiene, and hand-rolled HTML/auth/middleware/UI-pattern recipe nudges.",
		Rules: []string{
			contracts.RuleMissingTests,
			contracts.RuleTenantMisconfigured,
			contracts.RuleUnguardedSensitiveGet,
			contracts.RuleUnverifiedWebhook,
			contracts.RuleHandrolledHTMLPage,
			contracts.RuleHandrolledAuth,
			contracts.RuleHandrolledMiddleware,
			contracts.RuleHandrolledUIPattern,
			contracts.RuleHandrolledBackgroundJob,
			contracts.RuleHandrolledSSE,
			contracts.RuleHandrolledFileUpload,
		},
		Run: runRecipesAndHygiene,
	})
}

func runRecipesAndHygiene(p *contracts.Pass) ([]contracts.Diagnostic, error) {
	var out []contracts.Diagnostic
	out = append(out, checkMissingTests(p)...)
	out = append(out, checkTenantMisconfigured(p)...)
	out = append(out, checkUnguardedSensitiveGet(p)...)
	out = append(out, checkUnverifiedWebhook(p)...)
	out = append(out, checkHandrolledRecipes(p)...)
	return out, nil
}

// --- GOFASTR1111: Static missing-test hygiene ---

var negativeAuthTestSignals = []string{
	"statusunauthorized", "statusforbidden", "401", "403",
	"unauth", "forbidden", "cross-tenant", "crosstenant", "otheruser", "othertenant", "denied",
}

func checkMissingTests(p *contracts.Pass) []contracts.Diagnostic {
	// Map package directory -> test files in that directory.
	pkgTests := map[string][]string{}
	for _, f := range p.TestFiles() {
		dir := filepath.ToSlash(filepath.Dir(f.Rel))
		pkgTests[dir] = append(pkgTests[dir], f.Rel)
	}

	type surface struct {
		dir      string
		file     string
		pos      token.Pos
		hasGuard bool
		label    string
		count    int
	}
	byDir := map[string]*surface{}
	var order []string
	record := func(rel string, pos token.Pos, guarded bool, label string) {
		if frameworkSource(p, rel) || strings.HasPrefix(rel, "examples/") {
			return
		}
		dir := filepath.ToSlash(filepath.Dir(rel))
		s, ok := byDir[dir]
		if !ok {
			s = &surface{dir: dir, file: rel, pos: pos, label: label}
			byDir[dir] = s
			order = append(order, dir)
		}
		s.count++
		if guarded {
			s.hasGuard = true
		}
	}

	for _, r := range Routes(p).Routes {
		record(r.File, r.Pos, r.Guarded, fmt.Sprintf("%s %s", r.Method, r.Pattern))
	}
	for _, e := range Entities(p) {
		record(e.File, e.Pos, e.MultiTenant || e.OwnerField != "" || !e.Public, fmt.Sprintf("entity %q", e.Name))
	}

	var out []contracts.Diagnostic
	for _, dir := range order {
		s := byDir[dir]
		tests := pkgTests[dir]
		if len(tests) == 0 {
			d := diag(p, contracts.RuleMissingTests, s.file, s.pos, fmt.Sprintf(
				"package %q registers %d route/entity surface(s) (first: %s) with no *_test.go file",
				dir, s.count, s.label))
			d.Suggestion = "add a *_test.go file using framework.TestHarness (or httptest) exercising these routes and entities"
			d.Evidence = map[string]string{"package_dir": dir, "first_surface": s.label}
			out = append(out, d)
			continue
		}
		if !s.hasGuard {
			continue
		}
		hasNegTest := false
		for _, tf := range tests {
			if body, ok := p.Source(tf); ok {
				lower := strings.ToLower(string(body))
				for _, sig := range negativeAuthTestSignals {
					if strings.Contains(lower, sig) {
						hasNegTest = true
						break
					}
				}
			}
			if hasNegTest {
				break
			}
		}
		if !hasNegTest {
			d := diag(p, contracts.RuleMissingTests, s.file, s.pos, fmt.Sprintf(
				"package %q has guarded/scoped surfaces (%s) but its *_test.go files contain no 401/403 or cross-tenant denial assertions",
				dir, s.label))
			d.Suggestion = "add a negative test verifying anonymous (401) and unauthorized/cross-tenant (403) callers are rejected"
			d.Evidence = map[string]string{"package_dir": dir, "kind": "missing_negative_auth_test"}
			out = append(out, d)
		}
	}
	return out
}

// --- GOFASTR1905: Multi-tenant wiring & scoping ---

var tenantColumnNames = map[string]bool{
	"tenant_id": true, "tenantid": true,
	"org_id": true, "orgid": true,
	"organization_id": true, "organizationid": true,
	"workspace_id": true, "workspaceid": true,
}

func checkTenantMisconfigured(p *contracts.Pass) []contracts.Diagnostic {
	entities := Entities(p)
	if len(entities) == 0 {
		return nil
	}

	tenantMiddlewareMounted := false
	usesTenantPkg := false
	for _, f := range p.AppFiles() {
		file, ok := p.AST(f.Rel)
		if !ok {
			continue
		}
		if importsAny(file, "framework/tenant") {
			usesTenantPkg = true
		}
		ast.Inspect(file, func(n ast.Node) bool {
			_, method, _, isCall := selectorCall(n)
			if isCall && (method == "TenantMiddleware" || method == "ResolveMiddleware") {
				tenantMiddlewareMounted = true
				usesTenantPkg = true
				return false
			}
			return true
		})
	}

	var out []contracts.Diagnostic
	for _, e := range entities {
		if frameworkSource(p, e.File) {
			continue
		}
		if e.MultiTenant && !tenantMiddlewareMounted {
			d := diag(p, contracts.RuleTenantMisconfigured, e.File, e.Pos, fmt.Sprintf(
				"entity %q enables Scope.MultiTenant, but no tenant.ResolveMiddleware or tenant.TenantMiddleware is mounted",
				e.Name))
			d.Suggestion = "mount app.Use(tenant.ResolveMiddleware(resolveTenant)) so every request carries a verified tenant ID"
			d.Evidence = map[string]string{"entity": e.Name, "issue": "tenant_middleware_missing"}
			out = append(out, d)
			continue
		}
		if !e.MultiTenant && e.Exposed() && !e.Public && e.FieldsResolved {
			var tenantCol string
			for _, fld := range e.Fields {
				if tenantColumnNames[strings.ToLower(strings.TrimSpace(fld))] {
					tenantCol = fld
					break
				}
			}
			if tenantCol != "" {
				why := "declares a tenant column without Scope.MultiTenant: true"
				if usesTenantPkg {
					why = "declares a tenant column in a multi-tenant app without Scope.MultiTenant: true"
				}
				d := diag(p, contracts.RuleTenantMisconfigured, e.File, e.Pos, fmt.Sprintf(
					"entity %q has field %q and %s: auto-CRUD/MCP will not isolate rows by tenant",
					e.Name, tenantCol, why))
				d.Suggestion = "set Scope: &entity.ScopeConfig{MultiTenant: true} (or wrap with tenant.WithMultiTenant)"
				d.Evidence = map[string]string{"entity": e.Name, "field": tenantCol, "issue": "missing_multitenant_scope"}
				out = append(out, d)
			}
		}
	}
	return out
}

// --- GOFASTR1906: Unguarded sensitive GET routes/screens ---

var sensitiveGetSegments = map[string]bool{
	"admin": true, "settings": true, "billing": true, "account": true,
	"users": true, "invoices": true, "audit-log": true, "audit_log": true,
	"api-keys": true, "apikeys": true, "secrets": true, "tenants": true,
}

var publicGetBypassSegments = map[string]bool{
	"login": true, "signin": true, "signup": true, "register": true,
	"logout": true, "health": true, "metrics": true, "public": true, "docs": true,
}

func checkUnguardedSensitiveGet(p *contracts.Pass) []contracts.Diagnostic {
	table := Routes(p)
	if !table.Registered {
		return nil
	}
	var out []contracts.Diagnostic
	for _, r := range table.Routes {
		if frameworkSource(p, r.File) || strings.HasPrefix(r.File, "examples/") {
			continue
		}
		if strings.ToUpper(r.Method) != "GET" || r.Guarded {
			continue
		}
		seg := matchedSensitiveSegment(r.Pattern)
		if seg == "" {
			continue
		}
		d := diag(p, contracts.RuleUnguardedSensitiveGet, r.File, r.Pos, fmt.Sprintf(
			"GET %s exposes sensitive segment %q with no access guard on its group or handler",
			r.Pattern, seg))
		d.Suggestion = "mount inside an access-guarded group (routegroup.WithAccess / auth.RequireAuth) or document with //gofastr:allow(GOFASTR1906) <why>"
		d.Evidence = map[string]string{"method": "GET", "pattern": r.Pattern, "segment": seg}
		out = append(out, d)
	}
	return out
}

func matchedSensitiveSegment(pattern string) string {
	clean := path.Clean("/" + strings.TrimSpace(pattern))
	parts := strings.Split(strings.Trim(clean, "/"), "/")
	for _, seg := range parts {
		if publicGetBypassSegments[strings.ToLower(seg)] {
			return ""
		}
	}
	for _, seg := range parts {
		low := strings.ToLower(seg)
		if sensitiveGetSegments[low] {
			return low
		}
	}
	return ""
}

// --- GOFASTR2007–2010: Hand-rolled HTML page, auth, middleware, and UI patterns ---

var (
	reFullHTMLDoc         = regexp.MustCompile(`(?i)(?:<!doctype\s+html|<html[\s>]|<head[\s>]|<body[\s>])`)
	handrolledAuthImports = []string{
		"github.com/golang-jwt/jwt",
		"github.com/dgrijalva/jwt-go",
		"github.com/lestrrat-go/jwx",
		"github.com/gorilla/sessions",
		"github.com/alexedwards/scs",
	}
	sessionCookieHints  = []string{"session", "auth", "jwt", "token", "sid", "access_token", "refresh_token"}
	crossCuttingHeaders = map[string]string{
		"access-control-allow-origin": "CORS middleware via app.Use",
		"x-frame-options":             "GoFastr default security-headers middleware",
		"content-security-policy":     "GoFastr default CSP middleware",
		"strict-transport-security":   "GoFastr default security-headers middleware",
		"x-content-type-options":      "GoFastr default security-headers middleware",
	}
	handrolledUIClassRecipes = []struct {
		needle string
		recipe string
	}{
		{"modal-backdrop", "preset.Modal or ui.ConfirmAction"},
		{"modal-overlay", "preset.Modal or ui.ConfirmAction"},
		{"modal-dialog", "preset.Modal or ui.ConfirmAction"},
		{"filter-sidebar", "ui.FilterToolbar"},
		{"filter-bar", "ui.FilterToolbar"},
		{"tab-strip", "ui.Tabs"},
		{"tab-bar", "ui.Tabs"},
		{"toast-container", "ui.Toast"},
		{"toast-notification", "ui.Toast"},
		{"pagination-bar", "ui.Pagination"},
		{"dropdown-menu", "ui.Dropdown or ui.Menu"},
	}
)

func checkHandrolledRecipes(p *contracts.Pass) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	appUsesBatteryAuth := false
	for _, f := range p.AppFiles() {
		if file, ok := p.AST(f.Rel); ok && importsAny(file, "battery/auth") {
			appUsesBatteryAuth = true
			break
		}
	}

	for _, f := range p.AppFiles() {
		if frameworkSource(p, f.Rel) || hasPrefixAny(f.Rel, designSystemPrefixes) || strings.HasPrefix(f.Rel, "examples/") {
			continue
		}
		file, ok := p.AST(f.Rel)
		if !ok {
			continue
		}
		if importsAny(file, "battery/email") {
			continue
		}

		out = append(out, checkHandrolledHTMLPage(p, f.Rel, file)...)
		out = append(out, checkHandrolledAuth(p, f.Rel, file, appUsesBatteryAuth)...)
		out = append(out, checkHandrolledMiddleware(p, f.Rel, file)...)
		out = append(out, checkHandrolledUIPattern(p, f.Rel, file)...)
		out = append(out, checkHandrolledBackgroundJob(p, f.Rel, file)...)
		out = append(out, checkHandrolledSSE(p, f.Rel, file)...)
		out = append(out, checkHandrolledFileUpload(p, f.Rel, file)...)
	}
	return out
}

func checkHandrolledHTMLPage(p *contracts.Pass, rel string, file *ast.File) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	reported := false

	// 1. Direct html/template usage in app handlers/routes.
	if importsAny(file, "html/template") && !importsAny(file, "core-ui/app", "framework/uihost") {
		for _, imp := range file.Imports {
			if target, err := strconv.Unquote(imp.Path.Value); err == nil && target == "html/template" {
				d := diag(p, contracts.RuleHandrolledHTMLPage, rel, imp.Pos(),
					"imports html/template directly instead of rendering through GoFastr Screens + ui.Layout")
				d.Suggestion = "register a GoFastr screen (uihost.Screen / app.NewScreen) with ui.Layout and framework/ui components"
				d.Evidence = map[string]string{"pattern": "html/template"}
				out = append(out, d)
				reported = true
				break
			}
		}
	}
	if reported {
		return out
	}

	// 2. Writing a literal full HTML document (<!doctype html>, <html>, <body>) to a response writer.
	ast.Inspect(file, func(n ast.Node) bool {
		if reported {
			return false
		}
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		val, err := strconv.Unquote(lit.Value)
		if err != nil || !reFullHTMLDoc.MatchString(val) {
			return true
		}
		d := diag(p, contracts.RuleHandrolledHTMLPage, rel, lit.Pos(),
			"writes a raw HTML document string instead of using GoFastr Screens + ui.Layout")
		d.Suggestion = "render pages via uihost.Screen + ui.Layout so theme tokens, CSP nonces, dark mode, and client routing apply automatically"
		d.Evidence = map[string]string{"pattern": "raw_html_document"}
		out = append(out, d)
		reported = true
		return false
	})
	return out
}

func checkHandrolledAuth(p *contracts.Pass, rel string, file *ast.File, appUsesBatteryAuth bool) []contracts.Diagnostic {
	if importsAny(file, "battery/auth") {
		return nil
	}
	var out []contracts.Diagnostic
	reported := false

	// 1. Third-party JWT/session packages where battery/auth belongs.
	for _, imp := range file.Imports {
		target, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		for _, bad := range handrolledAuthImports {
			if target == bad || strings.HasPrefix(target, bad+"/") {
				d := diag(p, contracts.RuleHandrolledAuth, rel, imp.Pos(), fmt.Sprintf(
					"imports %s directly for auth/sessions instead of battery/auth", bad))
				d.Suggestion = "use battery/auth (auth.New + auth.SessionMiddleware or auth.BFF) for sessions, tokens, CSRF binding, and dev_session support"
				d.Evidence = map[string]string{"import": target}
				out = append(out, d)
				reported = true
				break
			}
		}
		if reported {
			break
		}
	}
	if reported {
		return out
	}

	// 2. Manual http.SetCookie with a session/auth/token cookie name.
	aliases := importAliases(file)
	ast.Inspect(file, func(n ast.Node) bool {
		if reported {
			return false
		}
		call, ok := qualifiedCall(n, aliases, "net/http", "SetCookie")
		if !ok || len(call.Args) < 2 {
			return true
		}
		cookieLit := compositeOf(call.Args[1])
		if cookieLit == nil {
			return true
		}
		for _, elt := range cookieLit.Elts {
			kv, ok := elt.(*ast.KeyValueExpr)
			if !ok || !isIdentNamed(kv.Key, "Name") {
				continue
			}
			name, ok := stringLit(kv.Value)
			if !ok {
				continue
			}
			low := strings.ToLower(name)
			for _, hint := range sessionCookieHints {
				if strings.Contains(low, hint) {
					d := diag(p, contracts.RuleHandrolledAuth, rel, call.Pos(), fmt.Sprintf(
						"sets auth/session cookie %q manually via http.SetCookie instead of battery/auth", name))
					d.Suggestion = "let battery/auth manage session cookies (rotation, signing, HttpOnly/Secure/SameSite, CSRF)"
					d.Evidence = map[string]string{"cookie": name}
					out = append(out, d)
					reported = true
					return false
				}
			}
		}
		return true
	})
	if reported || appUsesBatteryAuth {
		return out
	}

	// 3. Hand-written POST /login or /signin when battery/auth is not wired anywhere.
	for _, r := range Routes(p).Routes {
		if r.File != rel || strings.ToUpper(r.Method) != "POST" {
			continue
		}
		low := strings.ToLower(strings.TrimRight(r.Pattern, "/"))
		if low == "/login" || low == "/signin" || strings.HasSuffix(low, "/login") {
			d := diag(p, contracts.RuleHandrolledAuth, r.File, r.Pos, fmt.Sprintf(
				"hand-written POST %s route with no battery/auth configured", r.Pattern))
			d.Suggestion = "mount battery/auth instead of hand-rolling login endpoints and password/session handling"
			d.Evidence = map[string]string{"route": r.Pattern}
			out = append(out, d)
			break
		}
	}
	return out
}

func checkHandrolledMiddleware(p *contracts.Pass, rel string, file *ast.File) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	reported := false
	ast.Inspect(file, func(n ast.Node) bool {
		if reported {
			return false
		}
		_, method, call, ok := selectorCall(n)
		if !ok || (method != "Set" && method != "Add") || len(call.Args) < 1 {
			return true
		}
		hdr, ok := stringLit(call.Args[0])
		if !ok {
			return true
		}
		if recipe, hit := crossCuttingHeaders[strings.ToLower(strings.TrimSpace(hdr))]; hit {
			d := diag(p, contracts.RuleHandrolledMiddleware, rel, call.Pos(), fmt.Sprintf(
				"sets cross-cutting header %q directly instead of using %s", hdr, recipe))
			d.Suggestion = fmt.Sprintf("remove per-handler %s writes and configure %s once via app.Use(...)", hdr, recipe)
			d.Evidence = map[string]string{"header": hdr, "recipe": recipe}
			out = append(out, d)
			reported = true
			return false
		}
		return true
	})
	return out
}

func checkHandrolledUIPattern(p *contracts.Pass, rel string, file *ast.File) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	seen := map[string]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		val, err := strconv.Unquote(lit.Value)
		if err != nil {
			return true
		}
		low := strings.ToLower(val)
		for _, pat := range handrolledUIClassRecipes {
			if strings.Contains(low, pat.needle) && !strings.Contains(low, "fui-") && !strings.Contains(low, "cui-") {
				if seen[pat.recipe] {
					continue
				}
				seen[pat.recipe] = true
				d := diag(p, contracts.RuleHandrolledUIPattern, rel, lit.Pos(), fmt.Sprintf(
					"hand-rolled UI widget class %q where GoFastr ships %s", pat.needle, pat.recipe))
				d.Suggestion = fmt.Sprintf("compose %s (or framework/headless) instead of hand-rolling %q", pat.recipe, pat.needle)
				d.Evidence = map[string]string{"pattern": pat.needle, "recipe": pat.recipe}
				out = append(out, d)
			}
		}
		return true
	})
	return out
}

// --- GOFASTR1907: Unverified inbound webhook endpoint ---

var webhookPathSegments = map[string]bool{
	"webhook": true, "webhooks": true, "hooks": true,
}

var webhookVerifyIdents = []string{
	"verifysignature", "validatesignature", "verifywebhook", "constructevent", "checksignature", "verifymac", "hmac",
}

func checkUnverifiedWebhook(p *contracts.Pass) []contracts.Diagnostic {
	table := Routes(p)
	if !table.Registered {
		return nil
	}
	var out []contracts.Diagnostic
	for _, r := range table.Routes {
		if frameworkSource(p, r.File) || strings.HasPrefix(r.File, "examples/") {
			continue
		}
		if strings.ToUpper(r.Method) != "POST" || r.Guarded {
			continue
		}
		clean := path.Clean("/" + strings.TrimSpace(r.Pattern))
		parts := strings.Split(strings.Trim(clean, "/"), "/")
		matched := false
		for _, seg := range parts {
			if webhookPathSegments[strings.ToLower(seg)] {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		if file, ok := p.AST(r.File); ok {
			if importsAny(file, "battery/webhook", "crypto/hmac") || fileHasWebhookVerification(file) {
				continue
			}
		}
		d := diag(p, contracts.RuleUnverifiedWebhook, r.File, r.Pos, fmt.Sprintf(
			"POST %s receives inbound webhooks with no battery/webhook or HMAC signature verification detected in %s",
			r.Pattern, r.File))
		d.Suggestion = "verify the raw payload signature via battery/webhook or crypto/hmac before handling the webhook"
		d.Evidence = map[string]string{"method": "POST", "pattern": r.Pattern}
		out = append(out, d)
	}
	return out
}

func fileHasWebhookVerification(file *ast.File) bool {
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		if found {
			return false
		}
		switch x := n.(type) {
		case *ast.Ident:
			low := strings.ToLower(x.Name)
			for _, kw := range webhookVerifyIdents {
				if strings.Contains(low, kw) {
					found = true
					return false
				}
			}
		case *ast.SelectorExpr:
			low := strings.ToLower(x.Sel.Name)
			for _, kw := range webhookVerifyIdents {
				if strings.Contains(low, kw) {
					found = true
					return false
				}
			}
		}
		return true
	})
	return found
}

// --- GOFASTR2011: Unmanaged background goroutine or ticker ---

func checkHandrolledBackgroundJob(p *contracts.Pass, rel string, file *ast.File) []contracts.Diagnostic {
	if importsAny(file, "battery/queue", "framework/cron") {
		return nil
	}
	var out []contracts.Diagnostic
	reported := false
	ast.Inspect(file, func(n ast.Node) bool {
		if reported {
			return false
		}
		switch x := n.(type) {
		case *ast.GoStmt:
			if _, isLit := x.Call.Fun.(*ast.FuncLit); isLit {
				d := diag(p, contracts.RuleHandrolledBackgroundJob, rel, x.Pos(),
					"spawns an unmanaged `go func()` without battery/queue or framework/cron")
				d.Suggestion = "enqueue durable async work with battery/queue or schedule recurring tasks with framework/cron"
				d.Evidence = map[string]string{"pattern": "go func()"}
				out = append(out, d)
				reported = true
				return false
			}
		case *ast.CallExpr:
			recv, method, call, ok := selectorCall(x)
			if ok && exprText(recv) == "time" && (method == "NewTicker" || method == "Tick") {
				d := diag(p, contracts.RuleHandrolledBackgroundJob, rel, call.Pos(),
					fmt.Sprintf("creates an unmanaged `time.%s` loop instead of using framework/cron or battery/queue", method))
				d.Suggestion = "register recurring jobs with framework/cron so lifecycle shutdown, observability, and retries are managed"
				d.Evidence = map[string]string{"pattern": "time." + method}
				out = append(out, d)
				reported = true
				return false
			}
		}
		return true
	})
	return out
}

// --- GOFASTR2012: Hand-rolled SSE text/event-stream endpoint ---

func checkHandrolledSSE(p *contracts.Pass, rel string, file *ast.File) []contracts.Diagnostic {
	if importsAny(file, "framework/live") {
		return nil
	}
	var out []contracts.Diagnostic
	reported := false
	ast.Inspect(file, func(n ast.Node) bool {
		if reported {
			return false
		}
		_, method, call, ok := selectorCall(n)
		if !ok || (method != "Set" && method != "Add") || len(call.Args) < 2 {
			return true
		}
		hdr, ok1 := stringLit(call.Args[0])
		val, ok2 := stringLit(call.Args[1])
		if ok1 && ok2 && strings.EqualFold(strings.TrimSpace(hdr), "content-type") &&
			strings.Contains(strings.ToLower(val), "text/event-stream") {
			d := diag(p, contracts.RuleHandrolledSSE, rel, call.Pos(),
				"sets Content-Type: text/event-stream directly instead of using data-cui-poll or GoFastr's /__gofastr/sse bus")
			d.Suggestion = "prefer passive polling (data-cui-poll) for freshness, or push onto /__gofastr/sse via framework/live"
			d.Evidence = map[string]string{"content_type": val}
			out = append(out, d)
			reported = true
			return false
		}
		return true
	})
	return out
}

// --- GOFASTR2013: Hand-rolled raw multipart file upload to disk ---

func checkHandrolledFileUpload(p *contracts.Pass, rel string, file *ast.File) []contracts.Diagnostic {
	if importsAny(file, "battery/storage", "framework/file", "framework/imagefield") {
		return nil
	}
	var uploadPos token.Pos
	var diskWritePos token.Pos
	ast.Inspect(file, func(n ast.Node) bool {
		if recv, method, call, ok := selectorCall(n); ok {
			if method == "FormFile" || method == "ParseMultipartForm" {
				if !uploadPos.IsValid() {
					uploadPos = call.Pos()
				}
			}
			if exprText(recv) == "os" && (method == "Create" || method == "WriteFile") {
				if !diskWritePos.IsValid() {
					diskWritePos = call.Pos()
				}
			}
		} else if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "MultipartForm" {
			if !uploadPos.IsValid() {
				uploadPos = sel.Pos()
			}
		}
		return true
	})
	if !uploadPos.IsValid() || !diskWritePos.IsValid() {
		return nil
	}
	d := diag(p, contracts.RuleHandrolledFileUpload, rel, diskWritePos,
		"reads multipart file uploads and writes directly to local disk instead of using battery/storage")
	d.Suggestion = "store uploaded files through battery/storage (or framework/file / framework/imagefield) for MIME/size validation and signed URLs"
	d.Evidence = map[string]string{"pattern": "multipart_to_local_disk"}
	return []contracts.Diagnostic{d}
}
