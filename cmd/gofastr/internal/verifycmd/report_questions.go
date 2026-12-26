package verifycmd

import "github.com/DonaldMurillo/gofastr/framework/contracts"

type question struct {
	rule    string
	ask     string
	instead string
}

type topic struct {
	id        string
	title     string
	questions []question
}

// topics is every question --report asks. A finding of any other rule is
// only counted.
var topics = []topic{
	{"entities", "Entities and endpoints", []question{
		{contracts.RuleEntityRouteByHand, "Why not use the entity's own endpoints?",
			"leave the verb to auto-CRUD and put the custom part in a hook, or name the operation in the entity's Endpoints"},
		{contracts.RuleHandrolledCRUD, "Why is this resource not an entity?",
			"declare it with app.Entity: the same routes, plus filtering, scoping, OpenAPI and MCP"},
		{contracts.RuleRawSQLOverRepo, "Why query an entity's table with raw SQL?",
			"use the entity's repository, which applies owner, tenant and soft-delete scoping"},
		{contracts.RuleForeignRouter, "Why a second router?",
			"register on app.Router(), so the middleware and access checks run"},
		{contracts.RuleStateAsRoute, "Why does in-page state have a route of its own?",
			"keep page, sort and filter in the query string"},
	}},
	{"access", "Sign-in, access and protections", []question{
		{contracts.RulePublicEntity, "Should anyone be able to write these rows without signing in?",
			"drop Public, or give Access a Read of framework.Anyone when only reading is open"},
		{contracts.RuleCrudWithoutAuth, "Where does sign-in come from?",
			"wire battery/auth, or mark the entity Public if that is what you mean"},
		{contracts.RuleAuthNotWired, "Why is auth configured but never mounted?",
			"add app.Use(auth.SessionMiddleware(mgr))"},
		{contracts.RuleTenantMisconfigured, "Why is multi-tenant wiring or entity tenant scope incomplete?",
			"mount tenant.ResolveMiddleware / tenant.TenantMiddleware and set Scope.MultiTenant: true on tenant-owned entities"},
		{contracts.RuleUnguardedSensitiveGet, "Should anonymous users read this sensitive GET route?",
			"mount it under an access-guarded group (routegroup.WithAccess / auth.RequireAuth)"},
		{contracts.RuleUnscopedPII, "Should every signed-in user see every other user's rows?",
			"set Scope.OwnerField, a tenant or an access rule"},
		{contracts.RuleUnguardedMutation, "Who may call this?",
			"register it in a group that carries the access check"},
		{contracts.RuleUnregisteredPermission, "Is this permission name a typo?",
			"use a registered name, or register this one"},
		{contracts.RuleSafeDefaultOff, "Why is this protection off?",
			"remove the option, or set it only in development"},
		{contracts.RuleFormWithoutCSRF, "Why does this form carry no CSRF token?",
			"use ui.Form, which adds it"},
		{contracts.RuleInsecureCookie, "Why is this cookie set without its security flags?",
			"set HttpOnly, Secure and SameSite, or let battery/auth own the session cookie"},
		{contracts.RuleHardcodedSecret, "Why is this secret in the source?",
			"read it from the environment"},
	}},
	{"batteries", "Batteries and middleware", []question{
		{contracts.RuleHandrolledBattery, "Why not use the battery?",
			"register the battery and keep the custom part in a hook"},
		{contracts.RuleHandrolledAuth, "Why hand-roll auth or session cookies instead of battery/auth?",
			"wire battery/auth (auth.New + auth.SessionMiddleware / auth.WithBFFPosture)"},
		{contracts.RuleHandrolledMiddleware, "Why set cross-cutting headers/middleware in handlers?",
			"configure CORS, security headers, and recovery once via app.Use(...)"},
	}},
	{"components", "Screens and components", []question{
		{contracts.RuleHandrolledHTMLPage, "Why render raw HTML or html/template instead of Screens and framework/ui?",
			"register a GoFastr Screen composing ui.Stack / ui.Grid and framework/ui components"},
		{contracts.RuleHandrolledComponent, "Why not use the kit's component?",
			"use the component named, or framework/headless for the behaviour without the styling"},
		{contracts.RuleHandrolledUIPattern, "Why hand-roll this modal/filter/tab/toast pattern?",
			"compose the matching framework/ui primitive (ui.FilterToolbar, ui.Tabs, ui.Notification, preset.Modal)"},
	}},
	{"styles", "Styles", []question{
		{contracts.RuleBespokeCSS, "Why is this CSS outside the design system?",
			"use a component option or a theme token, or an owned <name>.style.css"},
		{contracts.RuleOwnerlessStylesheet, "Who owns this stylesheet?",
			"rename it to <name>.style.css beside what it styles and run gofastr generate styles"},
		{contracts.RuleInlineStyle, "Why an inline style?",
			"move it to an owned stylesheet; the default CSP blocks inline styles"},
		{contracts.RuleKitClassSelector, "Why restyle the kit from outside?",
			"use the component's variant or a theme token"},
		{contracts.RuleKitRootStyle, "Why restyle a kit component's root?",
			"use the component's variant or a theme token"},
		{contracts.RuleImportant, "What is this !important fighting?",
			"use the component's variant or a theme token"},
	}},
	{"scripts", "JavaScript", []question{
		{contracts.RuleHandrolledScript, "Why a script of your own?",
			"use the data-cui-* attribute that does the job, or register the file with registry.RegisterBehavior"},
		{contracts.RuleInlineScript, "Why an inline script?",
			"register a behaviour; the default CSP blocks inline scripts"},
		{contracts.RuleHardNavigation, "Why reload the whole page?",
			"link to the screen and let the client router load it"},
		{contracts.RuleBespokeEventSource, "Why a stream of your own?",
			"publish on the shared bus, or poll with data-cui-poll"},
	}},
}
