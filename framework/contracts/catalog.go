//check-csp:ignore-file

package contracts

var capabilityBlocks = map[Capability]int{
	CapMeta:          0,
	CapRouting:       1000,
	CapTesting:       1100,
	CapAccessibility: 1200,
	CapArchitecture:  1300,
	CapSecurity:      1400,
	CapPerformance:   1500,
	CapData:          1600,
	CapEntities:      1700,
	CapRendering:     1800,
	CapPermissions:   1900,
	CapAI:            2000,
	CapSEO:           2100,
	CapQuality:       2200,
}

func capabilityBlock(c Capability) (int, bool) {
	n, ok := capabilityBlocks[c]
	return n, ok
}

// Meta rules: the contract system reporting on itself.
const (
	RuleSuppressionNoReason    = "GOFASTR0001"
	RuleSuppressionStale       = "GOFASTR0002"
	RuleSuppressionUnknownRule = "GOFASTR0003"
	RuleSuppressionMalformed   = "GOFASTR0004"
)

// Routing rules.
const (
	RuleDuplicateRoute        = "GOFASTR1001"
	RuleColonPathParam        = "GOFASTR1002"
	RuleUntestedRoute         = "GOFASTR1003"
	RuleStateAsRoute          = "GOFASTR1004"
	RuleNonUppercaseVerb      = "GOFASTR1005"
	RulePrefixSegmentBoundary = "GOFASTR1006"
	RuleForeignRouter         = "GOFASTR1007"
)

// Testing rules.
const (
	RuleRouteNotExercised      = "GOFASTR1101"
	RulePermissionNotExercised = "GOFASTR1102"
	RuleEntityNotExercised     = "GOFASTR1103"
	RuleCoverageBelowMinimum   = "GOFASTR1104"
	RuleDisabledTest           = "GOFASTR1105"
	RuleNoCoverageManifest     = "GOFASTR1106"
	RuleHookNotFired           = "GOFASTR1107"
	RuleEventNotEmitted        = "GOFASTR1108"
	RuleRoleNotExercised       = "GOFASTR1109"
	RuleCoverageManifestBroken = "GOFASTR1110"
	RuleMissingTests           = "GOFASTR1111"
	RuleEmptyTestRecipe        = "GOFASTR1112"
)

// Accessibility rules.
const (
	RuleMissingAlt            = "GOFASTR1201"
	RuleMissingAccessibleName = "GOFASTR1202"
	RuleUnnamedLandmark       = "GOFASTR1203"
	RuleIncompleteFormControl = "GOFASTR1204"
	RuleImplicitHeadingLevel  = "GOFASTR1205"
	RuleMissingElementMeta    = "GOFASTR1206"
	RuleAxeViolation          = "GOFASTR1207"
)

// Architecture rules.
const (
	RuleLayerViolation  = "GOFASTR1301"
	RuleForbiddenImport = "GOFASTR1302"
)

// Security rules.
const (
	RuleSQLStringConcat         = "GOFASTR1401"
	RuleFormWithoutCSRF         = "GOFASTR1402"
	RuleHTMLConcat              = "GOFASTR1403"
	RuleInsecureCookie          = "GOFASTR1404"
	RuleHardcodedSecret         = "GOFASTR1405"
	RuleForwardedProtoEnum      = "GOFASTR1406"
	RuleRawJSONBodyDecode       = "GOFASTR1407"
	RuleAbsoluteAttempts        = "GOFASTR1408"
	RuleUnfencedClaim           = "GOFASTR1409"
	RuleFoldedKey               = "GOFASTR1410"
	RuleFetchMetadata           = "GOFASTR1411"
	RuleURLAttrEscape           = "GOFASTR1412"
	RuleVarySet                 = "GOFASTR1413"
	RuleDialectDrift            = "GOFASTR1414"
	RuleEraseCover              = "GOFASTR1415"
	RuleDDLConstraint           = "GOFASTR1416"
	RuleSettleStamp             = "GOFASTR1417"
	RuleNullableKey             = "GOFASTR1418"
	RuleSafeDefaultOff          = "GOFASTR1419"
	RuleDeployMissingProxyTrust = "GOFASTR1420"
)

// Performance rules.
const (
	RuleRegexpCompilePerCall = "GOFASTR1501"
	RuleQueryInLoop          = "GOFASTR1502"
	RuleReflectionPerRequest = "GOFASTR1503"
)

// Data rules.
const RuleIgnoredExec = "GOFASTR1601"

// Entity rules.
const (
	RuleMCPWithoutCRUD  = "GOFASTR1701"
	RulePublicEntity    = "GOFASTR1702"
	RuleCrudWithoutAuth = "GOFASTR1703"
)

// Rendering rules.
const (
	RuleBespokeCSS           = "GOFASTR1801"
	RuleHardNavigation       = "GOFASTR1802"
	RuleBespokeEventSource   = "GOFASTR1803"
	RuleInlineStyle          = "GOFASTR1804"
	RuleInlineScript         = "GOFASTR1805"
	RuleUnknownThemeToken    = "GOFASTR1806" // not-a-secret: a rule id, flagged only because the name ends in "Token"
	RuleHardcodedTokenValue  = "GOFASTR1807"
	RuleFallbackDrift        = "GOFASTR1808"
	RuleOwnerlessStylesheet  = "GOFASTR1809"
	RuleKitClassSelector     = "GOFASTR1810"
	RuleImportant            = "GOFASTR1811"
	RuleRawMediaWidth        = "GOFASTR1812"
	RuleAnimationNoReduced   = "GOFASTR1813"
	RuleStaleStyleSource     = "GOFASTR1814"
	RuleUpstreamCandidate    = "GOFASTR1815"
	RuleDuplicateStyleName   = "GOFASTR1816"
	RuleKitRootStyle         = "GOFASTR1817"
	RuleOwnedHandleLeak      = "GOFASTR1818"
	RuleAppSheetSelector     = "GOFASTR1819"
	RuleTokenCustomProperty  = "GOFASTR1820"
	RuleDuplicateTokenValue  = "GOFASTR1821"
	RuleRepeatedLiteral      = "GOFASTR1822"
	RuleBareThemeLiteral     = "GOFASTR1823"
	RulePhysicalSide         = "GOFASTR1824"
	RuleOwnedStatementAtRule = "GOFASTR1825"
	RuleFlexReverse          = "GOFASTR1826"
)

// Permission rules.
const (
	RuleUnscopedPII       = "GOFASTR1901"
	RuleUnguardedMutation = "GOFASTR1902"
	RuleAuthNotWired      = "GOFASTR1903"
	// RuleUnregisteredPermission is a checked permission name the app's
	// capability registry does not hold.
	RuleUnregisteredPermission = "GOFASTR1904"
	// RuleTenantMisconfigured flags multi-tenant entities with no tenant middleware
	// or entities holding tenant_id/org_id columns without Scope.MultiTenant.
	RuleTenantMisconfigured = "GOFASTR1905"
	// RuleUnguardedSensitiveGet flags sensitive GET routes/screens (admin, billing,
	// settings, users, audit-log, secrets) registered without an access guard.
	RuleUnguardedSensitiveGet = "GOFASTR1906"
	// RuleUnverifiedWebhook flags inbound webhook POST endpoints that neither use
	// battery/webhook nor perform HMAC/signature verification in the handler file.
	RuleUnverifiedWebhook = "GOFASTR1907"
)

// AI-guidance rules.
const (
	RuleHandrolledCRUD          = "GOFASTR2001"
	RuleHandrolledBattery       = "GOFASTR2002"
	RuleRawSQLOverRepo          = "GOFASTR2003"
	RuleEntityRouteByHand       = "GOFASTR2004"
	RuleHandrolledComponent     = "GOFASTR2005"
	RuleHandrolledScript        = "GOFASTR2006"
	RuleHandrolledHTMLPage      = "GOFASTR2007"
	RuleHandrolledAuth          = "GOFASTR2008"
	RuleHandrolledMiddleware    = "GOFASTR2009"
	RuleHandrolledUIPattern     = "GOFASTR2010"
	RuleHandrolledBackgroundJob = "GOFASTR2011"
	RuleHandrolledSSE           = "GOFASTR2012"
	RuleHandrolledFileUpload    = "GOFASTR2013"
)

// Public page SEO rules.
const (
	RuleSEOTitle       = "GOFASTR2101"
	RuleSEODescription = "GOFASTR2102"
	RuleSEOCanonical   = "GOFASTR2103"
	RuleSEOSitemap     = "GOFASTR2104"
	RuleSEORobots      = "GOFASTR2105"
	RuleSEOIndexing    = "GOFASTR2106"
	RuleSEOUnreachable = "GOFASTR2107"
	RuleSEOCoverage    = "GOFASTR2108"
	RuleSEOLCP         = "GOFASTR2109"
	RuleSEOCLS         = "GOFASTR2110"
	RuleSEOINP         = "GOFASTR2111"
)

// Code quality rules.
const (
	RuleCognitiveComplexity     = "GOFASTR2201"
	RuleDuplicateCode           = "GOFASTR2202"
	RuleConflictMarker          = "GOFASTR2203"
	RuleProcessArtifactMarkdown = "GOFASTR2204"
	RuleTestFileSprawl          = "GOFASTR2205"
	RuleLocalPathLeak           = "GOFASTR2206"
)

func registerBuiltinRulesLocked() {
	registerCapabilityLocked(CapMeta, metaRules())
	registerCapabilityLocked(CapRouting, routingRules())
	registerCapabilityLocked(CapTesting, testingRules())
	registerCapabilityLocked(CapAccessibility, accessibilityRules())
	registerCapabilityLocked(CapArchitecture, architectureRules())
	registerCapabilityLocked(CapSecurity, securityRules())
	registerCapabilityLocked(CapPerformance, performanceRules())
	registerCapabilityLocked(CapData, dataRules())
	registerCapabilityLocked(CapEntities, entityRules())
	registerCapabilityLocked(CapRendering, renderingRules())
	registerCapabilityLocked(CapPermissions, permissionRules())
	registerCapabilityLocked(CapAI, aiRules())
	registerCapabilityLocked(CapSEO, seoRules())
	registerCapabilityLocked(CapQuality, qualityRules())
}

func registerCapabilityLocked(c Capability, rules []Rule) {
	for i := range rules {
		rules[i].Capability = c
	}
	registerRulesLocked(rules...)
}

func example(bad, good string) []Example {
	return []Example{{Bad: bad, Good: good}}
}

func captioned(caption, bad, good string) []Example {
	return []Example{{Caption: caption, Bad: bad, Good: good}}
}

func metaRules() []Rule {
	return []Rule{{
		ID: RuleSuppressionNoReason, Slug: "meta/suppression-without-reason",
		Title: "Suppression without a reason", Severity: SeverityError,
		Summary: "A `//gofastr:allow(...)` directive carries no explanation.",
		Why: "The whole value of an escape hatch is the sentence justifying it. " +
			"A bare suppression is indistinguishable from a mistake six months later, " +
			"so nobody dares delete it and it becomes permanent.",
		Fix: "Write the reason after the directive: `//gofastr:allow(GOFASTR1003) covered by the chromedp suite in examples/site`.",
		Doc: "contracts",
		Examples: example(`//gofastr:allow(GOFASTR1403)`,
			`//gofastr:allow(GOFASTR1403) the concatenated half is a compile-time constant`),
	}, {
		ID: RuleSuppressionStale, Slug: "meta/stale-suppression",
		Title: "Suppression matches nothing", Severity: SeverityWarn,
		Summary: "A suppression directive silences a finding that no longer occurs here.",
		Why: "Dead suppressions accumulate until nobody can tell which ones still matter. " +
			"Worse, one left on a moved line silently covers whatever code slid into its place.",
		Fix: "Delete the directive. The finding it silenced is gone.",
		Doc: "contracts", Autofix: true,
		Examples: example("//gofastr:allow(GOFASTR1401) old concatenated query\nrows, err := db.Query(\"SELECT name FROM users WHERE id = ?\", id)",
			"rows, err := db.Query(\"SELECT name FROM users WHERE id = ?\", id)"),
	}, {
		ID: RuleSuppressionUnknownRule, Slug: "meta/unknown-suppressed-rule",
		Title: "Suppression names an unknown rule", Severity: SeverityError,
		Summary: "A `//gofastr:allow(...)` directive names a rule that is not in the catalog.",
		Why: "A typo'd rule ID suppresses nothing. The finding the author meant to silence " +
			"is still firing, or will start firing the moment the surrounding code changes.",
		Fix: "Correct the ID. `gofastr verify --list` prints the catalog; `gofastr verify --explain <id>` prints one rule.",
		Doc: "contracts",
		Examples: example("//gofastr:allow(GOFASTR9999) not an id in the catalog",
			"//gofastr:allow(GOFASTR1401) reviewed: the id is parsed from r.PathValue as an int"),
	}, {
		ID: RuleSuppressionMalformed, Slug: "meta/malformed-suppression",
		Title: "Malformed suppression", Severity: SeverityError,
		Summary: "A suppression directive names no rule, or tries to suppress everything.",
		Why: "`//gofastr:allow(all)` is a hole, not a decision: it silently absorbs every rule " +
			"added to the catalog afterwards, including ones written to catch the bug you are about to ship.",
		Fix: "Name each rule explicitly: `//gofastr:allow(GOFASTR1401,GOFASTR1403) <reason>`.",
		Doc: "contracts",
		Examples: example("//gofastr:allow(all) too noisy",
			"//gofastr:allow(GOFASTR1401,GOFASTR1403) reviewed: static SQL, no user input"),
	}}
}

func routingRules() []Rule {
	return []Rule{{
		ID: RuleDuplicateRoute, Slug: "routing/duplicate-route",
		Title: "Duplicate route registration", Severity: SeverityError,
		Summary: "The same method and path are registered more than once.",
		Why: "The underlying ServeMux panics on a duplicate at registration time, so this crashes " +
			"the app at boot rather than at build. Catching it here turns a failed deploy into a " +
			"failed build, which is the difference between a rollback and an edit.",
		Fix: "Delete one registration, or give them distinct paths. If both are wanted on one path, branch inside a single handler.",
		Doc: "project-structure",
		Examples: captioned("two handlers claiming POST /orders",
			"r.Handle(\"POST\", \"/orders\", createOrder)\nr.Handle(\"POST\", \"/orders\", createOrderV2)",
			"r.Handle(\"POST\", \"/orders\", createOrder)\nr.Handle(\"POST\", \"/v2/orders\", createOrderV2)"),
	}, {
		ID: RuleColonPathParam, Slug: "routing/colon-path-parameter",
		Title: "Express-style `:param` in a route pattern", Severity: SeverityError,
		Summary: "A route pattern uses `:name` for a path parameter instead of `{name}`.",
		Why: "GoFastr routes through net/http's ServeMux, which uses `{name}`. A `:name` segment is " +
			"matched **literally**, so `/users/:id` responds to a request for the path `/users/:id` " +
			"and 404s on `/users/42`. Nothing warns you: the route registers fine, the handler " +
			"compiles fine, and every real request misses it. This is the single most common habit " +
			"carried over from Express, Gin, and Chi.",
		Fix: "Use brace syntax, `/users/{id}`, and read the value with `r.PathValue(\"id\")`. For a trailing catch-all, `{path...}`.",
		Doc: "project-structure",
		Examples: example(`r.Handle("GET", "/users/:id", showUser)`,
			"r.Handle(\"GET\", \"/users/{id}\", showUser)\n// inside the handler: id := r.PathValue(\"id\")"),
	}, {
		ID: RuleUntestedRoute, Slug: "routing/untested-route",
		Title: "Route has no test", Severity: SeverityWarn,
		Summary: "No test file in the module references this route's path.",
		Why: "An untested route is the one that breaks silently on a refactor. This is the static " +
			"half of the check: cheap, and it runs without a test run. The runtime half " +
			"(GOFASTR1101) proves the route was actually reached.",
		Fix: "Add a test that exercises the path. `framework.TestHarness(t, app)` gives you an in-process client; see `gofastr docs testkit`.",
		Doc: "testkit",
		Examples: example("r.Handle(\"GET\", \"/reports/monthly\", monthlyReport) // no test file names this path",
			"r.Handle(\"GET\", \"/reports/monthly\", monthlyReport) // reports_test.go: ta.Get(\"/reports/monthly\")"),
	}, {
		ID: RuleStateAsRoute, Slug: "routing/in-page-state-as-route",
		Title: "In-page state modelled as a route", Severity: SeverityInfo,
		Summary: "A route path encodes sort, page, filter, or tab state.",
		Why: "Sorting a table is not navigation. Routing it costs a full page render, loses scroll " +
			"position and focus, and pushes a history entry the user did not ask for. " +
			"GoFastr models discrete in-page state as islands: the click fires an RPC and the runtime " +
			"swaps one fragment. This is advisory, and only checked in modules that render UI: the " +
			"evidence is a path segment's name, and URL-addressable pages are sometimes the point: a " +
			"blog's page 2 wants a URL, and a headless API using `/orders/page/{n}` is just REST. It " +
			"also only speaks to discrete list state. Continuous, client-owned state, like a map viewport's " +
			"lat/lng/zoom, an animated chart's range, or a scrubber position, is neither a route nor an " +
			"island: an RPC per pan would be absurd. That state lives in the client signal store, and " +
			"reflecting it into the URL so the view is shareable is a feature, not a finding.",
		Fix: "For sort/page/filter/tab, move the state into an island, a `core-ui/widget` Builder, and let the server return the new island HTML. For continuous state (maps, charts), keep it in the client signal store. See `gofastr docs interactive-patterns`.",
		Doc: "interactive-patterns",
		Examples: captioned("pagination as navigation vs as an island",
			`r.Handle("GET", "/orders/page/{n}", ordersPage)`,
			"r.Handle(\"GET\", \"/orders\", ordersPage) // the table island handles ?page= internally"),
	}, {
		ID: RuleNonUppercaseVerb, Slug: "routing/non-uppercase-method",
		Title: "Route method is not uppercase", Severity: SeverityError,
		Summary: "A route is registered with a lowercase or mixed-case HTTP method.",
		Why: "ServeMux compares methods literally. `\"get /x\"` registers without complaint and then " +
			"answers 405 to every real GET: a dead route that looks registered, with no boot-time " +
			"error and no log line to find it by.",
		Fix: `Uppercase the method: "GET", "POST", "PUT", "PATCH", "DELETE".`,
		Doc: "project-structure", Autofix: true,
		Examples: example(`r.Handle("post", "/orders", createOrder)`,
			`r.Handle("POST", "/orders", createOrder)`),
	}, {
		ID: RulePrefixSegmentBoundary, Slug: "routing/prefix-without-segment-boundary",
		Title:    "Path prefix matched without a segment boundary",
		Severity: SeverityError,
		Summary:  "`strings.HasPrefix` compares a path-like value against a prefix with no trailing `/` and no equality check.",
		Why: "A prefix with no boundary matches every longer sibling that starts with the same letters: " +
			"`cmd` matches `cmdline`, `kiln` matches `kiln2`. The stability gate classified whole trees " +
			"by accident this way (probe TestClassifyRequiresSegmentBoundary: a package the manifest never " +
			"named inherited a sibling's tier, so the add-it-to-the-manifest gate stayed quiet), and the " +
			"same shape matched a document-script scope past its `/`-terminated prefix in framework/uihost " +
			"earlier in v0.80. Whatever the match decides — a tier, a scope, an exemption — it decides it " +
			"for trees nobody named. The rule keys on path-NAMED haystacks: an identifier matching " +
			"path/route/url/uri/dir, exactly rel, or a .URL field. A literal with no `/` at all fires on " +
			"those haystacks (`HasPrefix(importPath, \"cmd\")` is the original bug with the manifest entry " +
			"spelled as a literal); key- and prefix-named haystacks (API keys, token types, versions) are " +
			"value spaces where every longer sibling is the intent, and a path held in a neutrally named " +
			"variable is out of reach for a parse-only pass.",
		Fix: `Compare equality for the exact match, then the boundary: rel == root || strings.HasPrefix(rel, root+"/").`,
		Doc: "project-structure",
		Examples: example(`if strings.HasPrefix(rel, r.prefix) { tier = r.tier } // "cmd" also classifies cmdline`,
			`if rel == root || strings.HasPrefix(rel, root+"/") { tier = r.tier }`),
	}, {
		ID: RuleForeignRouter, Slug: "routing/foreign-router",
		Title: "Routes on a router the app does not own", Severity: SeverityInfo,
		Summary: "An app that uses the framework also builds an `http.NewServeMux`, registers on net/http's default mux, or imports chi, gin, echo, gorilla/mux or fiber.",
		Why: "A route outside the app's router skips the default middleware (panic recovery, security headers, the " +
			"request timeout), the session and access checks, and the lists other tools read: `/openapi.json`, " +
			"introspection and the route rules of `gofastr verify`. It works, and nothing else in the app knows it is there.",
		Fix: "Register the route on `app.Router()` or a group of it. If another router has to stay (a library that brings its own), mount it once under the app and say why: `//gofastr:allow(GOFASTR1007) <why>`.",
		Doc: "endpoints",
		Examples: example(`http.HandleFunc("/reports", listReports)`,
			`app.Router().GetFunc("/reports", listReports)`),
	}}
}

func testingRules() []Rule {
	return []Rule{{
		ID: RuleRouteNotExercised, Slug: "testing/route-not-exercised",
		Title: "Route never reached by a test", Severity: SeverityError,
		Summary: "The semantic-coverage manifest records no test request that resolved to this route.",
		Why: "Line coverage says a function ran. It does not say a request ever reached it through " +
			"the real router, the real middleware chain, and the real auth check, which is where " +
			"routes actually break. A route with 100% line coverage and zero requests is untested.",
		Fix: "Exercise the route in a test. `framework.TestHarness` records every request it makes into `.gofastr/semantic-coverage.json`; run `go test ./...` once to populate it. For a test that drives the built binary over HTTP instead, set GOFASTR_SEMANTIC_COVERAGE=1 on the server process.",
		Doc: "testkit",
		Examples: example("r.Handle(\"GET\", \"/reports/monthly\", monthlyReport) // manifest records no request here",
			"ta := framework.TestHarness(t, app)\nta.Get(\"/reports/monthly\")"),
	}, {
		ID: RulePermissionNotExercised, Slug: "testing/permission-not-exercised",
		Title: "Permission never checked by a test", Severity: SeverityError,
		Summary: "A declared permission was never evaluated during the recorded test run.",
		Why: "An unexercised permission is an unproven boundary. The common failure is not that " +
			"the check rejects the wrong person. It is that the check is never reached at all, " +
			"which no line-coverage number can distinguish from passing.",
		Fix: "Add a test that calls the guarded surface as a principal who lacks the permission, and assert the rejection.",
		Doc: "access-control",
		Examples: example("policy.Grant(\"support\", \"orders:refund\") // no test ever acts as support",
			"ta.AsUser(supportUser).Post(\"/orders/1/refund\", nil)"),
	}, {
		ID: RuleEntityNotExercised, Slug: "testing/entity-crud-not-exercised",
		Title: "Entity operation never exercised", Severity: SeverityError,
		Summary: "An auto-generated CRUD operation was never called during the recorded test run.",
		Why: "Auto-CRUD is generated, so it is easy to assume it works. The parts that break are " +
			"the app-specific ones bolted to it: hooks, validators, owner scoping, includes. None " +
			"of those run until the endpoint does.",
		Fix: "Call the operation through the HTTP surface in a test: a `framework.TestHarness` request records it automatically.",
		Doc: "testkit",
		Examples: example("app.Entity(\"invoices\", entity.EntityConfig{}) // no test calls DELETE /invoices/{id}",
			"ta.Delete(\"/invoices/\" + created.ID)"),
	}, {
		ID: RuleCoverageBelowMinimum, Slug: "testing/coverage-below-minimum",
		Title: "Line coverage below the configured floor", Severity: SeverityError,
		Summary: "The coverage profile reports less than the configured minimum.",
		Why: "A floor that drifts downward one merge at a time is not a floor. This check exists to " +
			"make the drift a build failure at the moment it happens, rather than a number someone " +
			"notices a quarter later.",
		Fix: "Add tests, or lower `contracts.coverage.minimum` deliberately: the change will be visible in review.",
		Doc: "contracts",
		Examples: example("contracts:\n  coverage:\n    minimum: 90   # profile reports 71%",
			"contracts:\n  coverage:\n    minimum: 70   # lowered deliberately, visible in review"),
	}, {
		ID: RuleDisabledTest, Slug: "testing/disabled-test",
		Title: "Test disabled without a stated boundary", Severity: SeverityError,
		Summary: "A `t.Skip` hides missing coverage rather than marking a lane boundary.",
		Why: "`t.Skip(\"TODO\")` reports as a pass. The suite stays green while the behaviour it " +
			"claims to cover is unverified: the most expensive kind of green.",
		Fix: "Fix the test, delete it, or state the boundary: an explicit `testing.Short()` guard, an environment-capability skip, or `//gofastr:allow(GOFASTR1105) <why>`.",
		Doc: "testkit",
		Examples: example(`t.Skip("not yet implemented")`,
			"if testing.Short() {\n    t.Skip(\"chromedp suite: -short\")\n}"),
	}, {
		ID: RuleHookNotFired, Slug: "testing/hook-not-fired",
		Title: "Lifecycle hook never ran", Severity: SeverityWarn,
		Summary: "A registered entity lifecycle hook never fired during the recorded test run.",
		Why: "This is the quietest way a feature stops working. The hook is still registered, " +
			"the handler it decorates still has coverage, and the suite is still green, but the " +
			"behaviour the hook adds (the audit row, the derived column, the cache bust) has not " +
			"happened once. Nothing in a line-coverage report can tell you that.",
		Fix: "Exercise the operation the hook is attached to through the HTTP surface: a `framework.TestHarness` request to the entity's create/update/delete endpoint fires it and records it.",
		Doc: "hooks-and-transactions",
		Examples: captioned("registered but never exercised",
			"framework.OnBeforeCreate[Post](app, `posts`, stampSlug)\n"+
				"// nothing in the suite ever POSTs /posts, so stampSlug has never run",
			"framework.OnBeforeCreate[Post](app, `posts`, stampSlug)\n"+
				"// ta.Post(`/posts`, Post{Title: `x`}).AssertStatus(t, 201)"),
	}, {
		ID: RuleEventNotEmitted, Slug: "testing/event-subscriber-not-exercised",
		Title: "Event subscriber never ran", Severity: SeverityWarn,
		Summary: "A handler is subscribed to an event type that was never published during the recorded test run.",
		Why: "A subscriber is invisible until its event fires. Nothing calls it directly, so it has " +
			"no callers to follow and no failing test to notice: the notification is simply never " +
			"sent, the projection never updated, and the suite stays green. Renaming the event type " +
			"on the emitting side breaks it silently and identically.",
		Fix: "Emit the event in a test, usually by exercising the operation that publishes it, so the subscriber runs at least once. If it is only ever emitted by another service, say so with a suppression.",
		Doc: "events",
		Examples: captioned("subscribed to a type nothing publishes",
			"bus.On(`order.place`, sendReceipt)"+
				" // the emitter publishes `order.placed`; sendReceipt has never run",
			"bus.On(`order.placed`, sendReceipt)"+
				" // a checkout test emits order.placed, so the subscriber runs"),
	}, {
		ID: RuleRoleNotExercised, Slug: "testing/role-not-exercised",
		Title: "Role never authenticated as", Severity: SeverityError,
		Summary: "A role is granted permissions but no recorded test ever ran a request holding it.",
		Why: "Granting a role permissions is a claim about who can do what, and the claim is " +
			"unverified until a request arrives carrying that role. The failure mode is not a " +
			"role that grants too little, which shows up as a broken feature. It is a role that " +
			"grants too much, which shows up as nothing at all until someone uses it.",
		Fix: "Add a test that authenticates as the role and exercises what it should and should not reach. `TestApp.AsUser` sets the caller; the role resolver in access.Middleware maps it.",
		Doc: "access-control",
		Examples: captioned("granted but never authenticated as",
			"policy.Grant(`support`, `orders:read`, `orders:refund`)"+
				" // no test ever issues a request as support",
			"policy.Grant(`support`, `orders:read`, `orders:refund`)"+
				" // ta.AsUser(supportUser).Post(`/orders/1/refund`, nil)"),
	}, {
		ID: RuleNoCoverageManifest, Slug: "testing/no-coverage-manifest",
		Title: "No semantic-coverage manifest", Severity: SeverityInfo,
		Summary: "`.gofastr/semantic-coverage.json` does not exist, so the semantic-coverage checks could not run.",
		Why: "Absence is reported rather than enforced: a fresh clone has never run its tests, and " +
			"walling off first verify behind a full test run would teach the wrong lesson. Drift " +
			"(a manifest that exists but misses a route) is the failure worth catching: that is GOFASTR1101.",
		Fix: "Run `go test ./...` once. Every `framework.TestHarness` request writes to the manifest from then on.",
		Doc: "testkit",
		Examples: example("# .gofastr/semantic-coverage.json absent: the testing rules check nothing",
			"go test ./...   # every TestHarness request records into the manifest"),
	}, {
		ID: RuleCoverageManifestBroken, Slug: "testing/coverage-manifest-unreadable",
		Title: "Semantic-coverage manifest is unreadable", Severity: SeverityError,
		Summary: "`.gofastr/semantic-coverage.json` exists but cannot be parsed.",
		Why: "Absence and corruption are different failures. A missing manifest means the tests " +
			"have not run yet, which is normal on a fresh clone. A manifest that exists and cannot " +
			"be read means the record of what the tests covered is untrustworthy, and every " +
			"semantic-coverage check silently did not run. Reporting that at the same low severity " +
			"as absence relaxes enforcement at exactly the moment the evidence is broken.",
		Fix: "Delete `.gofastr/semantic-coverage.json` and re-run `go test ./...` to rebuild it. " +
			"If it keeps corrupting, a test harness is probably killing the process mid-flush.",
		Doc: "contracts", Autofix: false,
		Examples: example("# .gofastr/semantic-coverage.json truncated mid-write\n{\"version\":1,\"routes\":{\"GET /a\"",
			"rm .gofastr/semantic-coverage.json && go test ./..."),
	}, {
		ID: RuleMissingTests, Slug: "testing/missing-tests",
		Title: "Package defines routes, screens, or entities with no tests", Severity: SeverityInfo,
		Summary: "An app package registers HTTP routes, screens, or entities but has no `*_test.go` file (or guards routes with auth/tenant access without testing 401/403 denial paths).",
		Why: "Semantic coverage (`GOFASTR1101`–`GOFASTR1109`) only runs after a test manifest exists. " +
			"Flagging missing `*_test.go` files and missing negative auth/tenant checks statically catches untested surfaces immediately — even before the first test run. " +
			"Ships at `info` (advisory in `gofastr audit code`); promote to `error` under `contracts.rules.GOFASTR1111: error` to enforce in `gofastr verify`.",
		Fix: "Add a `*_test.go` file using `framework.TestHarness` (or `httptest`) exercising the package's routes, screens, and entities, including unauthenticated (401) and forbidden/cross-tenant (403) paths when auth or multi-tenancy is enabled.",
		Doc: "testkit",
		Examples: example(`r.Get("/orders", listOrders) // package has no *_test.go file`,
			`func TestOrdersRoute(t *testing.T) { _ = t } // paired *_test.go covers the route`),
	}, {
		ID: RuleEmptyTestRecipe, Slug: "testing/empty-test-recipe",
		Title: "Makefile test target runs no tests", Severity: SeverityError,
		Summary: "The repository's `Makefile` defines a `test:` target with no prerequisites and no executable command (empty body or comment/echo-only recipe).",
		Why: "An empty or echo-only `make test` target exits 0 while executing zero tests, giving humans, " +
			"hooks, and CI pipelines a false green check even when packages do not compile or tests are broken.",
		Fix: "Make the `test:` recipe run `go test ./...` (or depend on real test targets) so `make test` fails whenever tests fail. To waive a non-Go file, configure `contracts.rules` or a `contracts.allow` entry with a `file` selector in `gofastr.settings.yml`.",
		Doc: "contracts",
		Examples: example("test:\n\t@echo \"ok\"",
			"test:\n\tgo test -race ./..."),
	}}
}

func accessibilityRules() []Rule {
	return []Rule{{
		ID: RuleAxeViolation, Slug: "accessibility/axe-violation",
		Title: "Rendered page fails an accessibility check", Capability: CapAccessibility, Severity: SeverityError,
		Summary: "Axe found a violation in light or dark mode.",
		Why:     "The rendered document can contain accessibility problems invisible in individual components.",
		Fix:     "Fix the named axe rule on this page and run gofastr verify again.", Doc: "accessibility",
		Examples: []Example{{Bad: "<button></button>", Good: "<button>Save</button>"}},
	}, {
		ID: RuleMissingAlt, Slug: "accessibility/missing-alt",
		Title: "Image without alt text", Severity: SeverityError,
		Summary: "An `html.Image` omits the Alt field.",
		Why: "A screen reader announces an image with no alt by reading its filename, or skips it " +
			"silently. Either way the user gets nothing. Omission is also ambiguous: the linter " +
			"cannot tell a forgotten alt from a decorative image.",
		Fix: `Set Alt. Informative image → describe what it shows ("Team photo at launch"). Decorative → explicit empty Alt: "" so it is skipped deliberately.`,
		Doc: "accessibility", Autofix: false,
		Examples: example(`html.Image(html.ImageConfig{Src: "/logo.png"})`,
			`html.Image(html.ImageConfig{Src: "/logo.png", Alt: "GoFastr"})`),
	}, {
		ID: RuleMissingAccessibleName, Slug: "accessibility/missing-accessible-name",
		Title: "Control without an accessible name", Severity: SeverityError,
		Summary: "A button or link has no text a screen reader can announce.",
		Why: `An icon-only button announces as "button". A link labelled "click here" is meaningless ` +
			"in the link list screen-reader users navigate by, which lists links out of context.",
		Fix: `Set Label (buttons) or Text (links) to the action or destination: "Close dialog", "View pricing".`,
		Doc: "accessibility",
		Examples: example(`html.Button(html.ButtonConfig{Icon: "x"})`,
			`html.Button(html.ButtonConfig{Icon: "x", Label: "Close dialog"})`),
	}, {
		ID: RuleUnnamedLandmark, Slug: "accessibility/unnamed-landmark",
		Title: "Landmark without a name", Severity: SeverityError,
		Summary: "A nav, section, aside, or group landmark has no accessible name or role.",
		Why: "Screen-reader users navigate by landmark. Three `<nav>` elements that all announce as " +
			`"navigation" are worse than one, because now the user has to enter each to find out which is which.`,
		Fix: `Set Label ("Main", "Footer") or LabelledBy pointing at a heading id. If it is not a landmark, use a plain Div.`,
		Doc: "accessibility",
		Examples: example("html.Nav(html.NavConfig{}, links...)",
			"html.Nav(html.NavConfig{Label: \"Primary\"}, links...)"),
	}, {
		ID: RuleIncompleteFormControl, Slug: "accessibility/incomplete-form-control",
		Title: "Form control missing required semantics", Severity: SeverityError,
		Summary: "An input, select, textarea, label, form, or fieldset omits a field assistive tech needs.",
		Why: "A control with no Name does not submit. A label with no For is not attached to anything: " +
			"clicking it does nothing and a screen reader announces the field as unlabelled. " +
			"Placeholder text is not a label: it disappears the moment the user types.",
		Fix: "Set Type and Name on inputs, For on labels (matching the input id), Method on forms, Legend on fieldsets.",
		Doc: "accessibility",
		Examples: example("html.Input(html.InputConfig{})",
			"html.Input(html.InputConfig{Type: \"email\", Name: \"email\"})"),
	}, {
		ID: RuleImplicitHeadingLevel, Slug: "accessibility/implicit-heading-level",
		Title: "Heading without an explicit level", Severity: SeverityError,
		Summary: "An `html.Heading` omits Level.",
		Why: "Heading levels form the page outline screen-reader users navigate by. Picking a level " +
			"to get the font size you want breaks that outline: one h1, no skipped levels. Font size is a styling concern.",
		Fix: "Set Level explicitly to the level the outline needs, and size it with the design system's tokens.",
		Doc: "accessibility",
		Examples: example("html.Heading(html.HeadingConfig{}, html.Text(\"Orders\"))",
			"html.Heading(html.HeadingConfig{Level: 2}, html.Text(\"Orders\"))"),
	}, {
		ID: RuleMissingElementMeta, Slug: "accessibility/missing-element-metadata",
		Title: "Element missing required metadata", Severity: SeverityError,
		Summary: "A core-ui/html element omits a field the accessibility contract requires.",
		Why: "Each of these fields exists because assistive technology has no way to infer it: an " +
			"abbreviation's expansion, a time element's machine-readable value, a media source's type.",
		Fix: "Fill in the field named in the message. `gofastr docs accessibility` lists the requirement per element.",
		Doc: "accessibility",
		Examples: example("html.Time(html.TimeConfig{}, html.Text(\"yesterday\"))",
			"html.Time(html.TimeConfig{Datetime: \"2026-08-03\"}, html.Text(\"yesterday\"))"),
	}}
}

func architectureRules() []Rule {
	return []Rule{{
		ID: RuleLayerViolation, Slug: "architecture/layer-violation",
		Title: "Import points up the layer stack", Severity: SeverityError,
		Summary: "A package imports one from a layer above it.",
		Why: "Layering is what keeps a codebase reorganizable. One upward import turns two " +
			"independently testable halves into one unit, and the next one makes it a cycle. " +
			"The cost is never visible at the moment the import is added, only months later, when nothing can move.",
		Fix: "Invert the dependency: define the interface the lower layer needs *in* the lower layer, and have the upper layer implement it.",
		Doc: "project-structure",
		Examples: captioned("core reaching up into the framework",
			`package core/render // import "…/framework"`,
			"package core/render // define an interface here; framework implements it"),
	}, {
		ID: RuleForbiddenImport, Slug: "architecture/forbidden-import",
		Title: "Forbidden import edge", Severity: SeverityError,
		Summary: "An import matches a `contracts.architecture.forbid` entry.",
		Why: "Some edges are banned for reasons no layer ordering expresses: a package that must " +
			"stay dependency-free so it can be vendored, or a decoder set that must not be linked " +
			"into every binary. The ban is only real if something checks it.",
		Fix: "Remove the import, or route it through the seam the forbid rule's reason names.",
		Doc: "project-structure",
		Examples: example("import \"example.com/app/internal/store\" // forbid: ui -> store",
			"import \"example.com/app/internal/service\" // the seam the forbid entry names"),
	}}
}

func securityRules() []Rule {
	return []Rule{{
		ID: RuleSQLStringConcat, Slug: "security/sql-string-concat",
		Title: "User input concatenated into SQL", Severity: SeverityError,
		Summary: "A SQL statement is built by string concatenation or Sprintf around request-derived data.",
		Why: "This is SQL injection. The variable reaches the database as syntax rather than as a " +
			"value, so a quote in it rewrites the statement. Every ORM in the process is bypassed at that line.",
		Fix: "Use placeholders, `$1`/`?`, and pass the value as an argument. For a dynamic identifier (table or column name), validate it against a fixed allow-list first.",
		Doc: "security",
		Examples: example(`db.Query("SELECT * FROM users WHERE email = '" + req.Email + "'")`,
			`db.Query("SELECT * FROM users WHERE email = $1", req.Email)`),
	}, {
		ID: RuleFormWithoutCSRF, Slug: "security/form-without-csrf",
		Title: "POST form without a CSRF token", Severity: SeverityError,
		Summary: "A `<form method=\"POST\">` is rendered without a CSRF input.",
		Why: "Any site the user visits can POST to yours with their cookies attached. Without a token " +
			"the request is indistinguishable from one the user meant to make, which is how a page " +
			"on another origin deletes their account.",
		Fix: "Render `CSRFInputFromCtx(ctx)` inside the form, or use `framework/ui` Form, which does it for you.",
		Doc: "security",
		Examples: example(`<form method="POST" action="/delete">`,
			`<form method="POST" action="/delete">`+"\n  "+`{{ CSRFInputFromCtx(ctx) }}`),
	}, {
		ID: RuleHTMLConcat, Slug: "security/html-concat",
		Title: "Untrusted value concatenated into HTML", Severity: SeverityError,
		Summary: "`render.HTML` is called on a string built around a variable: a concatenation (on one line or several), a `fmt.Sprintf`/`Sprint`/`Sprintln` (a non-literal format counts), a `strings.Join`, or a local the function assigned one of these.",
		Why: "`render.HTML` means \"this is already safe markup: do not escape it\". Concatenating a " +
			"variable into it hands the user's string straight to the browser as markup. That is stored XSS.",
		Fix: "Use `render.Text` for untrusted values (it escapes), or compose `core-ui/html` elements. If the concatenated half is genuinely a constant, annotate `//gofastr:allow(GOFASTR1403) <why>`.",
		Doc: "security",
		Examples: example(`render.HTML("<h1>" + user.Name + "</h1>")`,
			`html.Heading(html.HeadingConfig{Level: 1, Text: user.Name})`),
	}, {
		ID: RuleInsecureCookie, Slug: "security/insecure-cookie",
		Title: "Cookie without security attributes", Severity: SeverityError,
		Summary: "An `http.Cookie` literal (net/http under any import alias) is constructed without HttpOnly, Secure, or SameSite.",
		Why: "A cookie without HttpOnly is readable by any script that gets injected. Without Secure " +
			"it travels over plain HTTP on the first request after a downgrade. Without SameSite it " +
			"rides along on cross-site requests, the CSRF token's whole reason for existing.",
		Fix: "Set HttpOnly: true, Secure: true, and SameSite: http.SameSiteLaxMode (or Strict). Session cookies minted by `battery/auth` already do this.",
		Doc: "security", Autofix: true,
		Examples: example(`http.SetCookie(w, &http.Cookie{Name: "sid", Value: token})`,
			"http.SetCookie(w, &http.Cookie{\n    Name: \"sid\", Value: token,\n    HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,\n})"),
	}, {
		ID: RuleHardcodedSecret, Slug: "security/hardcoded-secret",
		Title: "Secret literal in source", Severity: SeverityError,
		Summary: "A key, token, password, or secret is assigned from a string literal.",
		Why: "A committed secret is a leaked secret: it is in every clone, every fork, and the reflog " +
			"after you delete it. Rotating is the only remedy, and rotation is expensive precisely " +
			"when you discover this.",
		Fix: "Read it from the environment (`os.Getenv`) or `WithSecret`/`GOFASTR_SECRET`. Test fixtures and public constants are fine: annotate them `// not-a-secret: <why>`.",
		Doc: "security",
		Examples: example(`apiKey := "sk-live-9f3c2a1b8e7d6c5f4a3b2c1d"`,
			`apiKey := os.Getenv("STRIPE_API_KEY")`),
	}, {
		ID: RuleForwardedProtoEnum, Slug: "security/forwarded-proto-without-enum",
		Title:    "`X-Forwarded-Proto` spliced into a URL without an http/https check",
		Severity: SeverityError,
		Summary:  "The `X-Forwarded-Proto` header value is used as a URL scheme, and the function never compares it against `\"http\"`/`\"https\"`.",
		Why: "The header is plain request input: any client sets it to anything. Spliced unchecked into an " +
			"origin, `https://evil.example/p` does not produce a wrong scheme, it produces the attacker's " +
			"whole origin — reflected into the `Link: rel=\"service\"` header, sitemap entries, and the " +
			"agent card's service URL, all of them cacheable (probe TestDiscoveryURLsIgnoreForwardedProto, " +
			"fixed in framework/uihost/agentready.go). Multi-hop proxy chains send compound values like " +
			"`https,http`, which is not a scheme at all. `Vary` narrows who receives the poisoned entry; " +
			"it does not clean the value.",
		Fix: `Honour the two legal values only: if v := r.Header.Get("X-Forwarded-Proto"); v == "http" || v == "https" { scheme = v } — the enum framework/pluginhost/assets.go and framework/uihost already apply.`,
		Doc: "security",
		Examples: example("if u := req.Header.Get(\"X-Forwarded-Proto\"); u != \"\" {\n\tscheme = u\n}\nreturn scheme + \"://\" + req.Host",
			"if u := req.Header.Get(\"X-Forwarded-Proto\"); u == \"http\" || u == \"https\" {\n\tscheme = u\n}\nreturn scheme + \"://\" + req.Host"),
	}, {
		ID: RuleRawJSONBodyDecode, Slug: "security/raw-json-body-decode",
		Title:    "Request body decoded with `encoding/json` outside the strict binder",
		Severity: SeverityError,
		Summary:  "`json.NewDecoder`/`json.Unmarshal` on client-controlled bytes — a request body, a websocket frame, or bytes a same-package helper read from either and handed on — outside `core/handler`.",
		Why: "stdlib `encoding/json` keeps the LAST duplicate key and matches key names " +
			"case-insensitively, while form parsing keeps the FIRST duplicate — so one smuggled body " +
			"resolves to a different identity depending on Content-Type (probe " +
			"TestLoginJSONStrictTopLevelKeys: `{\"email\":A,\"EMAIL\":B}` authenticated B on the JSON " +
			"surface and A on the form surface of the same endpoint). The ambiguity itself is the " +
			"attack; which parser wins is an accident. `core/handler.Bind` refuses ambiguous bodies, " +
			"which is why everything else should go through it.",
		Fix: "Decode with `handler.Bind`, or `handler.DecodeStrict` / `handler.UnmarshalStrict` for envelopes, frames, and buffered bodies (`handler.CheckTopLevelKeys` when the caller normalises keys itself). A site that must decode raw carries `//gofastr:allow(GOFASTR1407) <why>` with a real reason.",
		Doc: "security",
		Examples: example("creds := struct {\n\tEmail    string `json:\"email\"`\n\tPassword string `json:\"password\"`\n}{}\njson.NewDecoder(req.Body).Decode(&creds)",
			"creds := Credentials{}\nhandler.Bind(req, &creds) // refuses duplicate and case-folded top-level keys\n\nvar env rpcEnvelope\nhandler.DecodeStrict(http.MaxBytesReader(w, req.Body, 1<<20), &env)"),
	}, {
		ID: RuleAbsoluteAttempts, Slug: "security/absolute-attempts-counter",
		Title:    "Retry counter written from a host value, not `attempts = attempts + 1`",
		Severity: SeverityError,
		Summary:  "An UPDATE's SET assigns the attempts/retries/tries/failures counter (bare or double-quoted) a value built from a placeholder (`$n`, `?`, `%s`, also wrapped: `CAST($1 AS INTEGER)`, `COALESCE($1, 0)`, `LEAST($1, max_attempts)`, `$1::int`) that never reads the column itself, instead of the column's relative form.",
		Why: "The host value is a count computed in Go from a row read before the write, and the write is not the only writer: a lease-expiry " +
			"re-claimant and the stale worker it replaced both read N and both write N+1, and a crash between claim and settle writes nothing " +
			"at all — so the row's attempt budget under-counts and a poison delivery re-runs past it (2026-09-04 red probes " +
			"TestFailureSettleAttemptsMonotonic in framework/outbox, TestSettleAttemptsCountEveryPost and " +
			"TestClaimConsumesAttemptCrashLoop in battery/webhook). The database is the only arbiter of how many claims happened; " +
			"arithmetic done beside it is a stale snapshot.",
		Fix: "Move the increment into the claim UPDATE as `attempts = attempts + 1` (the battery/queue Dequeue spelling), so each claim itself consumes the attempt, and let settle write state only (status, error, next_attempt_at) — never the count. A reset to a literal `attempts = 0` guarded by a terminal status is fine.",
		Doc: "security",
		Examples: example("db.Exec(`UPDATE webhook_deliveries SET attempts = $1, status = $2 WHERE id = $3`, d.Attempts+1, status, d.ID)",
			"db.Exec(`UPDATE webhook_deliveries SET attempts = attempts + 1 WHERE id IN (SELECT id FROM webhook_deliveries WHERE status='pending' AND next_attempt_at <= $1 LIMIT $2)`, now, limit)"),
	}, {
		ID: RuleUnfencedClaim, Slug: "security/unfenced-claim-write",
		Title:    "Claim-state write on a token-fenced queue table with no fence of its own",
		Severity: SeverityError,
		Summary:  "In a package where some UPDATE/DELETE matches `claim_token = $n`, another UPDATE/DELETE touching claim state (claimed_at, a token column, attempts, or `status='claimed'`) carries no token predicate (`claim_token IS NOT NULL` is none), no claimed_at staleness bound in either operand order, and no terminal status guard; clearing the token is not the claim minting it.",
		Why: "The claim's lease-expiry clause deliberately re-claims rows whose worker may still be running, so a stale claimant is a designed " +
			"state — and its unfenced write by bare row id mutates the re-claimant's live row (probe TestDBReleaseCannotTouchReclaimant, " +
			"2026-09-04 red round: battery/queue's v0.66 Ack/Nack fencing never reached release, so a stale worker released the " +
			"re-claimant's claimed job back to pending and a third worker ran the handler concurrently). The token the claim mints is " +
			"the only thing that distinguishes my claim from a claim on this row.",
		Fix: "Fence the write the way Ack and Nack do: `WHERE id = $1 AND claim_token = $2`. The claim UPDATE itself needs no fence (its SET mints the token); a `claimed_at <= $n` staleness bound or a terminal `status='failed'` guard also proves the write cannot touch a live claim.",
		Doc: "security",
		Examples: example("db.Exec(`DELETE FROM jobs WHERE id = $1 AND status='claimed' AND claim_token = $2`, id, tok)\ndb.Exec(`UPDATE jobs SET status='pending', attempts = attempts - 1 WHERE id = $1`, id)",
			"db.Exec(`DELETE FROM jobs WHERE id = $1 AND status='claimed' AND claim_token = $2`, id, tok)\ndb.Exec(`UPDATE jobs SET status='pending', attempts = attempts - 1 WHERE id = $1 AND claim_token = $2`, id, tok)"),
	}, {
		ID: RuleFetchMetadata, Slug: "security/fetch-metadata-copy",
		Title:    "A private copy of the Sec-Fetch-Site cross-site predicate",
		Severity: SeverityError,
		Summary:  "A file outside `core/handler` reads the `Sec-Fetch-Site` header itself (`Header.Get` or `Header.Values` with the name in any case, or the canonical-key map form).",
		Why:      "The cross-site predicate is security-critical and exists in exactly one place, `core/handler.IsCrossSiteRequest` (Sec-Fetch-Site first, the Origin-host comparison as the fallback). Every private copy so far has diverged: the setup and kiln copies early-allowed `same-site` — and a sibling subdomain IS same-site, so the Strict cookie rides the attack while only the Origin compare can refuse it — while other copies disagreed about which values are trusted. A tenth copy is a tenth divergence waiting for its own probe.",
		Fix:      "Call `handler.IsCrossSiteRequest(r)` and keep only the response shape local. A transport that genuinely must read the header itself carries `//gofastr:allow(GOFASTR1411) <why>`.",
		Doc:      "security",
		Examples: example("if sfs := r.Header.Get(\"Sec-Fetch-Site\"); sfs != \"\" && sfs != \"same-origin\" {\n\thttp.Error(w, \"forbidden\", http.StatusForbidden)\n}",
			"if !handler.IsCrossSiteRequest(r) {\n\thttp.Error(w, \"forbidden\", http.StatusForbidden)\n}"),
	}, {
		ID: RuleURLAttrEscape, Slug: "security/url-attr-html-escape",
		Title:    "HTML-escaped value in a URL attribute slot",
		Severity: SeverityError,
		Summary:  "`render.Escape`/`html.EscapeString` feeds an `href`/`src`/`action`/`formaction`/`poster`/`data` attribute, double- or single-quoted, directly or through a variable that holds the escape.",
		Why:      "HTML escaping is scheme-blind: `javascript:alert(1)` escapes to itself, so the escaped value becomes a live URL the moment a user clicks the link, the form submits, or the poster loads (2026-09-06/07 probes: battery/print renderShell's stylesheet href and auto-print script src, core-ui infinitescroll's noscript form action, framework/ui menu.go's MenuAction Path). Escaping proves the value cannot break OUT of the attribute; it says nothing about what the attribute then executes.",
		Fix:      "Run the value through the scheme allow-list first — `core/urlsafe.Clean(v, urlsafe.Anchor)` or `urlsafe.CleanAnchor(v)` — and escape the cleaned result, the spelling menu.go's Href branch and `core-ui/html` setURLAttr already use. A rejected value degrades to an inert `\"#\"`.",
		Doc:      "security",
		Examples: example("fmt.Fprintf(w, \"<a href=\\\"%s\\\">open</a>\", render.Escape(user.URL))",
			"fmt.Fprintf(w, \"<a href=\\\"%s\\\">open</a>\", urlsafe.CleanAnchor(user.URL))"),
	}, {
		ID: RuleVarySet, Slug: "security/vary-set-overwrites",
		Title:    "`Vary` written with Set in a middleware chain",
		Severity: SeverityError,
		Summary:  "`Header().Set(\"Vary\", …)` in any case, `Header().Del(\"Vary\")`, or a direct `Header()[\"Vary\"] = …` map write replaces the Vary entries earlier middlewares added.",
		Why:      "Vary is append-only in a middleware chain: a response crosses CORS (which Adds `Vary: Origin`), an idempotency layer, a cache layer, and a later Set replaces every earlier entry — a shared cache then serves one principal's variant to another. The 2026-09-07 probe TestIdempotencyVaryEatsCors pinned it live: CORS(...)(Idempotency(...)) on an over-cap POST produced ACAO with Vary listing ONLY Idempotency-Key.",
		Fix:      "Use `.Add(\"Vary\", …)`, the spelling core/middleware/cors.go, wellknown.go, embed, uihost, and the auth BFF all already use (a map write that appends to the existing entry is quiet too). Set is for headers one layer owns end to end; Vary is never one of them.",
		Doc:      "security",
		Examples: []Example{{
			Bad:  "w.Header().Set(\"Vary\", \"Idempotency-Key\")",
			Good: "w.Header().Add(\"Vary\", \"Idempotency-Key\")",
		}, {
			Bad:  "w.Header()[\"Vary\"] = []string{\"Idempotency-Key\"}",
			Good: "w.Header()[\"Vary\"] = append(w.Header()[\"Vary\"], \"Idempotency-Key\")",
		}},
	}, {
		ID: RuleDialectDrift, Slug: "security/dialect-twin-where-drift",
		Title:    "Dialect twin queries whose WHERE predicates diverge",
		Severity: SeverityError,
		Summary:  "Sibling Postgres/SQLite queries — paired by name (claimDeliveriesPostgres/claimDeliveriesSQLite, PostgreSQL and SQLite3 spellings included) or by a dialect if/switch arm — whose WHERE clauses differ by a predicate atom after normalization, and whose table sets match: a pair over different tables (pg_tables vs sqlite_master) is shaped by different catalogs and owes no predicate parity, so it stays quiet.",
		Why:      "A dialect twin is written twice because the SPELLING differs ($n vs ?, SKIP LOCKED vs a tx); the predicates are supposed to be copies. Nothing else reviews the two against each other, so an atom one side lacks ships silently and the two dialects select different rows: framework/outbox claimDeliveriesSQLite shipped without the `next_attempt_at IS NULL OR next_attempt_at <= $` backoff its Postgres twin has, so deliveries past their retry deadline were re-claimed on SQLite only and a poison delivery looped past its backoff on every SQLite app. The rule compares only twins over the same table set (a subset counts — the Postgres side may wrap its twin's SELECT in an UPDATE on the same table); twins over different system catalogs are quiet by design.",
		Fix:      "Decide which side is right and copy the predicate across verbatim. When the difference is a real dialect capability (a partial index, a RETURNING clause, a different system catalog), annotate the poorer statement `//gofastr:allow(GOFASTR1414) <why>` naming the capability.",
		Doc:      "security",
		Examples: example("func claimPostgres(db *sql.DB, now string) error {\n\t_, err := db.Exec(`UPDATE jobs SET status='claimed'\n\t\tWHERE status='pending' AND claimed_until <= $1 AND next_attempt_at <= $1`, now)\n\treturn err\n}\n\nfunc claimSQLite(db *sql.DB, now string) error {\n\t_, err := db.Exec(`UPDATE jobs SET status='claimed'\n\t\tWHERE status='pending' AND claimed_until <= ?`, now)\n\treturn err\n}",
			"func claimPostgres(db *sql.DB, now string) error {\n\t_, err := db.Exec(`UPDATE jobs SET status='claimed'\n\t\tWHERE status='pending' AND claimed_until <= $1 AND next_attempt_at <= $1`, now)\n\treturn err\n}\n\nfunc claimSQLite(db *sql.DB, now string) error {\n\t_, err := db.Exec(`UPDATE jobs SET status='claimed'\n\t\tWHERE status='pending' AND claimed_until <= ? AND next_attempt_at <= ?`, now, now)\n\treturn err\n}"),
	}, {
		ID: RuleEraseCover, Slug: "security/erase-export-coverage",
		Title:    "A user-data table the erase and export planes never reach",
		Severity: SeverityError,
		Summary:  "A CREATE TABLE (or an ALTER TABLE … ADD COLUMN) in core/, framework/ or battery/ declares a user-identifying column (user_id, uid, owner, member_id, actor_id, subject, email, creator, principal, users, …) or a record-payload column (payload, body, data, content, snapshot, diff, task_json, config_json, an index document's text/fields/meta), and the same package has no `datexport.DataEraser` or no `datexport.DataExporter` whose Table (literal key or later field assignment) resolves to that table.",
		Why:      "App.EraseUserData and App.ExportData reach the entity graph plus the tables registered in core/datexport, and nothing else. The 2026-10-27 bug bash found fourteen stores that create their own table and register neither (S9, S10, S20, S22–S32): battery/auth's OAuth token table keeps a live provider token for an erased user while every other auth table is erased; the outbox, webhook deliveries, search and semantic indexes, A2A tasks, idempotency bodies and fanout spill rows keep full copies of the user's records; the audit log is anonymized but never exported. Outside datexport itself only battery/auth and battery/queue declared anything.",
		Fix:      "Declare the table to both planes from the package that creates it, the battery/auth erase.go + export.go pattern: a `datexport.DataEraser` keyed by the right identity (Column user_id, IdentityEmail for an email-keyed table, EraseAnonymize for a row that must be retained) and a `datexport.DataExporter`, re-registered against the configured table name when the store is built. When a short TTL or a non-user meaning is the reason not to, say so: `//gofastr:allow(GOFASTR1415) <why>`.",
		Doc:      "security",
		Examples: example("func (s *TokenStore) ensure() error {\n\t_, err := s.db.Exec(fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (user_id TEXT NOT NULL, token TEXT NOT NULL)`, s.table))\n\treturn err\n}",
			"func (s *TokenStore) ensure() error {\n\t_, err := s.db.Exec(fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (user_id TEXT NOT NULL, token TEXT NOT NULL)`, s.table))\n\tdatexport.RegisterEraser(datexport.DataEraser{Name: \"tokens\", Table: s.table, Column: \"user_id\"})\n\tdatexport.Register(datexport.DataExporter{Name: \"tokens\", Table: s.table, Columns: []string{\"user_id\", \"token\"}})\n\treturn err\n}"),
	}, {
		ID: RuleDDLConstraint, Slug: "security/inline-ddl-constraint",
		Title:    "An inline DDL constraint that never runs, or runs twice",
		Severity: SeverityError,
		Summary:  "(a) A column declared UNIQUE or REFERENCES inside a `CREATE TABLE IF NOT EXISTS` for a table the same package also declares as an entity (a schema.Field list whose names are all columns of that statement); (b) a column declared UNIQUE inside a CREATE TABLE, or marked `Unique: true` on a matching entity field, that a single-column `CREATE UNIQUE INDEX` also covers.",
		Why:      "When the entity is declared, AutoMigrate creates the table first and the store's CREATE TABLE IF NOT EXISTS is a no-op, so an inline constraint never exists: battery/auth's sessions.token UNIQUE never ran, every cookie lookup scanned the table and token uniqueness was not enforced (0550be96d). The fix's standalone CREATE UNIQUE INDEX then sat beside the inline UNIQUE and the entity field's Unique flag, so every session insert maintained two unique indexes on token (dbe11ba19).",
		Fix:      "Declare the constraint once, where it runs whoever made the table: a standalone `CREATE [UNIQUE] INDEX IF NOT EXISTS` after the CREATE TABLE, with no UNIQUE inline and no Unique on the entity field beside it. A constraint that must stay inline says why: `//gofastr:allow(GOFASTR1416) <why>`.",
		Doc:      "security",
		Examples: example("func (s *Store) ensure() error {\n\t_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS sessions (id TEXT PRIMARY KEY NOT NULL, token TEXT UNIQUE NOT NULL)`)\n\tif err != nil {\n\t\treturn err\n\t}\n\t_, err = s.db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_sessions_token ON sessions (token)`)\n\treturn err\n}",
			"func (s *Store) ensure() error {\n\t_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS sessions (id TEXT PRIMARY KEY NOT NULL, token TEXT NOT NULL)`)\n\tif err != nil {\n\t\treturn err\n\t}\n\t_, err = s.db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_sessions_token ON sessions (token)`)\n\treturn err\n}"),
	}, {
		ID: RuleSettleStamp, Slug: "security/status-update-skips-stamps",
		Title:    "A status UPDATE that skips the stamps its siblings write",
		Severity: SeverityWarn,
		Summary:  "An `UPDATE <table> SET status = …` writes none of the stamp columns (updated_at, last_error, finished_at, completed_at, failed_at, …) while at least two other status UPDATEs on the same table in the same package all write one. Tables resolve the way GOFASTR1415 resolves them (literal, constant, receiver field, quoting wrapper, a method returning the name).",
		Why:      "When every transition of a table records when and why the row moved and one does not, the row lists with an earlier transition's timestamp and error, and nobody can tell which path moved it. battery/queue's lease-expiry dead-letter sweep set status='failed' and nothing else while claim, Ack, Nack, release and Replay all wrote updated_at (Nack last_error too), so ListJobs(\"failed\") showed a worker that died holding its claim as an earlier attempt's handler error (04ac2e5e6).",
		Fix:      "Write the stamps the sibling transitions write, with a reason a reader can tell apart (the queue's leaseExpiredError). A transition that must keep the earlier stamp on purpose says so: `//gofastr:allow(GOFASTR1417) <why>`.",
		Doc:      "security",
		Examples: example("func (q *Queue) ack(id string) {\n\tq.db.Exec(`UPDATE jobs SET status='done', updated_at=$1 WHERE id=$2`, now(), id)\n}\n\nfunc (q *Queue) nack(id, why string) {\n\tq.db.Exec(`UPDATE jobs SET status='failed', updated_at=$1, last_error=$2 WHERE id=$3`, now(), why, id)\n}\n\nfunc (q *Queue) sweep(id string) {\n\tq.db.Exec(`UPDATE jobs SET status='failed' WHERE id=$1`, id)\n}",
			"func (q *Queue) ack(id string) {\n\tq.db.Exec(`UPDATE jobs SET status='done', updated_at=$1 WHERE id=$2`, now(), id)\n}\n\nfunc (q *Queue) nack(id, why string) {\n\tq.db.Exec(`UPDATE jobs SET status='failed', updated_at=$1, last_error=$2 WHERE id=$3`, now(), why, id)\n}\n\nfunc (q *Queue) sweep(id string) {\n\tq.db.Exec(`UPDATE jobs SET status='failed', updated_at=$1, last_error=$2 WHERE id=$3`, now(), \"lease expired\", id)\n}"),
	}, {
		ID: RuleNullableKey, Slug: "security/nullable-primary-key",
		Title:    "A hand-written primary key that accepts NULL",
		Severity: SeverityError,
		Summary:  "A CREATE TABLE string (a literal, a fmt.Sprintf format or a concatenation) declares a primary key column without NOT NULL: inline (`id TEXT PRIMARY KEY`) or through a table-level `PRIMARY KEY (a, b)` whose column lacks it. A column or table named through a verb or an operand is read as that expression. Quiet on a lone `INTEGER PRIMARY KEY` (SQLite's rowid) and a SERIAL key, which the engine fills itself, on DDL assembled piece by piece (a strings.Builder, a joined slice), on .sql files, and on _test.go files.",
		Why:      "SQLite lets NULL into every primary key column but a lone INTEGER one, any number of times; Postgres refuses the row. A store that reads or deletes by key never finds such a row, so it cannot be fetched, updated, erased or exported, and the two engines disagree about which inserts succeed. AutoMigrate writes NOT NULL on the keys it creates; about thirty hand-written framework, battery and core tables (audit, outbox, queue, webhook, idempotency, feature flags, A2A, the auth stores) did not.",
		Fix:      "Write NOT NULL on every primary key column: `id TEXT PRIMARY KEY NOT NULL`, and NOT NULL on each column a table-level PRIMARY KEY names. A table that already exists keeps the definition it was created with. A key that is filled by the engine in a way the rule cannot see says so: `//gofastr:allow(GOFASTR1418) <why>`.",
		Doc:      "security",
		Examples: example("func (s *Store) ensure() error {\n\t_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS flags (key TEXT PRIMARY KEY, enabled BOOLEAN NOT NULL)`)\n\treturn err\n}",
			"func (s *Store) ensure() error {\n\t_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS flags (key TEXT PRIMARY KEY NOT NULL, enabled BOOLEAN NOT NULL)`)\n\treturn err\n}"),
	}, {
		ID: RuleSafeDefaultOff, Slug: "security/safe-default-off",
		Title: "A protection the framework ships on is turned off", Severity: SeverityInfo,
		Summary: "The code calls an option that drops a protection (`framework.WithoutDefaultMiddleware`, `auth.WithCSRFSkipPaths`, `semantic.WithInsecureDisabledAuth`, `AllowCrossOwner`, `AllowCrossTenant`) or sets one to true (`DisablePKCE`, `AllowInMemoryStores`, `AllowPrivateNetworks`, `DisableToken`, `PublicOpenAPI` and the rest). A value read from a variable is not reported.",
		Why: "Each option exists because some app needs it, so this is a question and not a mistake. The risk is an " +
			"option set to get past an error during development and never set back: the app keeps working, and the " +
			"protection is gone in production.",
		Fix: "Remove the option, or write the reason on the line: `//gofastr:allow(GOFASTR1419) <why>`. `gofastr verify --report` lists the reasons on record.",
		Doc: "security",
		Examples: example("app = framework.NewApp(framework.WithoutDefaultMiddleware())",
			"app = framework.NewApp()"),
	}, {
		ID: RuleDeployMissingProxyTrust, Slug: "security/deploy-missing-proxy-trust",
		Title: "Deployed auth app does not configure trusted proxies", Severity: SeverityWarn,
		Summary: "The project ships a container or PaaS deploy manifest (`Dockerfile`, `deploy.toml`, `captain-definition`, `fly.toml`, `render.yaml`, or `railway.toml`) and mounts `battery/auth`, but never configures `TrustedProxies`.",
		Why: "Containerized and PaaS apps terminate TLS at a reverse proxy. Without `AppConfig.TrustedProxies` " +
			"(or `uihost.WithTrustedProxies`), GoFastr treats proxied requests as plain HTTP, dropping `__Host-` " +
			"cookie prefixes, `Secure` cookie attributes, and HTTPS discovery links in production while working locally.",
		Fix: "Configure `framework.WithConfig(framework.AppConfig{TrustedProxies: []string{...}})` (and `uihost.WithTrustedProxies` if using `uihost` directly) with your proxy CIDR, or waive with `//gofastr:allow(GOFASTR1420) <why>` if TLS terminates directly on the Go process.",
		Doc: "security",
		Examples: example("app := framework.NewApp()\nmgr := auth.New(auth.AuthConfig{})\napp.Use(auth.SessionMiddleware(mgr))",
			"app := framework.NewApp(framework.WithConfig(framework.AppConfig{TrustedProxies: []string{\"10.0.0.0/8\"}}))\nmgr := auth.New(auth.AuthConfig{})\napp.Use(auth.SessionMiddleware(mgr))"),
	}, {
		ID: RuleFoldedKey, Slug: "security/folded-key-save",
		Title:    "Local-filesystem Save with no folded-key refusal",
		Severity: SeverityError,
		Summary:  "A Save/Put/Write naming its stored object (a key/name parameter) on a type in the package with a BaseDir/Root/Dir field reaches a create, write or rename (os.OpenFile/Create/WriteFile/Rename, the same *os.Root methods, the atomicfile and fileperm write helpers) with no Fold-named refusal reachable from the method (strings.EqualFold is a comparison, not one).",
		Why:      "On a case-insensitive or Unicode-normalization-insensitive filesystem (macOS APFS, most CIFS mounts), `tenanta/report.txt` and `TenantA/report.txt` are one file: the second save silently overwrites the first and each key's read returns the other writer's bytes (2026-09-05 red probe TestFoldedKeysDoNotAlias: battery/storage's local backend refuses the fold, core/upload's Save does not). A lexical key check cannot see the fold — only the filesystem's own resolution can.",
		Fix:      "Refuse the folded key before anything is created or written, the battery/storage spelling: walk every path component, Lstat it as spelled, and os.SameFile-match the entry the parent directory actually holds; a byte-different name that matches is a fold, refuse it with ErrInvalidKey.",
		Doc:      "security",
		Examples: example("type LocalStorage struct{ baseDir string }\n\nfunc (s *LocalStorage) Save(key string, r io.Reader) error {\n\tdst := filepath.Join(s.baseDir, key)\n\ttmp, _ := os.CreateTemp(filepath.Dir(dst), \".tmp-*\")\n\treturn os.Rename(tmp.Name(), dst)\n}",
			"func (ls *LocalStorage) Save(key string, r io.Reader) error {\n\tif err := ls.refuseFoldedKey(key, dstPath, root, ls.rootFor(root)); err != nil {\n\t\treturn err // key collides with an object stored under a different spelling\n\t}\n\treturn ls.finishSave(key, r)\n}"),
	}}
}

func performanceRules() []Rule {
	return []Rule{{
		ID: RuleRegexpCompilePerCall, Slug: "performance/regexp-compile-per-call",
		Title: "Regexp compiled inside a function", Severity: SeverityWarn,
		Summary: "`regexp.MustCompile` or `regexp.Compile` runs on every call rather than once at init.",
		Why: "Compiling a pattern is orders of magnitude more expensive than matching with it. In a " +
			"request handler this turns a microsecond of work into a millisecond, on every request, forever.",
		Fix: "Hoist it to a package-level `var re = regexp.MustCompile(...)`.",
		Doc: "benchmarks",
		Examples: example("func slugify(s string) string {\n    re := regexp.MustCompile(`[^a-z0-9]+`)\n    return re.ReplaceAllString(s, \"-\")\n}",
			"var reSlug = regexp.MustCompile(`[^a-z0-9]+`)\n\nfunc slugify(s string) string {\n    return reSlug.ReplaceAllString(s, \"-\")\n}"),
	}, {
		ID: RuleQueryInLoop, Slug: "performance/query-in-loop",
		Title: "Database query inside a loop", Severity: SeverityWarn,
		Summary: "A Query/Exec/Get call sits inside a range or for loop.",
		Why: "This is the N+1: one query to get the list, then one per row. It is invisible with " +
			"ten rows in development and takes the database down with ten thousand in production.",
		Fix: "Fetch in one query: `?include=` / eager loading for relations, or an `IN (…)` batch. See `gofastr docs includes`.",
		Doc: "includes",
		Examples: example("for _, o := range orders {\n    o.Customer, _ = repo.GetCustomer(ctx, o.CustomerID)\n}",
			`orders, _ := repo.List(ctx, query.Include("customer"))`),
	}, {
		ID: RuleReflectionPerRequest, Slug: "performance/reflection-per-request",
		Title: "Reflection in a request handler", Severity: SeverityInfo,
		Summary: "A handler calls into `reflect` on the request path.",
		Why: "Reflection defeats inlining and escape analysis, and its cost lands on every request " +
			"rather than once at startup. The framework reflects at registration time for exactly this reason.",
		Fix: "Move the reflection to init/registration and cache the result, or replace it with a generic function.",
		Doc: "benchmarks",
		Examples: example("func handler(w http.ResponseWriter, req *http.Request) {\n	t := reflect.TypeOf(payload)\n	_ = t\n}",
			"var payloadType = reflect.TypeOf(payload) // resolved once at init"),
	}}
}

func dataRules() []Rule {
	return []Rule{{
		ID: RuleIgnoredExec, Slug: "data/ignored-exec",
		Title: "Write result discarded", Severity: SeverityError,
		Summary: "The result and error of a `db.Exec` are both dropped: assigned to `_`, or the call stands alone as a statement (plain, deferred or in a goroutine).",
		Why: "The write may not have happened. A constraint violation, a closed connection, a " +
			"read-only replica: all of them return an error here and none of them are visible. " +
			"The request returns 200 and the data is gone.",
		Fix: "Handle the error, or state that you mean it: `// best-effort: <why>` on the line or just above it.",
		Doc: "hooks-and-transactions",
		Examples: []Example{{
			Bad:  `_, _ = db.Exec("DELETE FROM sessions WHERE id = $1", id)`,
			Good: "if _, err := db.Exec(\"DELETE FROM sessions WHERE id = $1\", id); err != nil {\n    return fmt.Errorf(\"revoke session: %w\", err)\n}",
		}, {
			Bad:  "db.Exec(`INSERT INTO posts (id, title) VALUES ('p1', 'Hello')`)",
			Good: "if _, err := db.Exec(`INSERT INTO posts (id, title) VALUES ('p1', 'Hello')`); err != nil {\n    return fmt.Errorf(\"seed: %w\", err)\n}",
		}},
	}}
}

func entityRules() []Rule {
	return []Rule{{
		ID: RuleMCPWithoutCRUD, Slug: "entities/mcp-without-crud",
		Title: "Entity exposes MCP tools without CRUD routes", Severity: SeverityError,
		Summary: "An entity sets MCP without CRUD.",
		Why: "MCP entity tools dispatch in-process against the app's own router. With CRUD off the " +
			"routes do not exist, so every tool call 404s: the app boots, the tools list, and nothing works.",
		Fix: "Enable CRUD alongside MCP, or drop MCP for this entity.",
		Doc: "entity-declarations",
		Examples: example("app.Entity(\"invoices\", entity.EntityConfig{Exposure: &entity.ExposureConfig{CRUD: boolPtr(false), MCP: true}})",
			"app.Entity(\"invoices\", entity.EntityConfig{Exposure: &entity.ExposureConfig{MCP: true}}) // CRUD nil = on"),
	}, {
		ID: RulePublicEntity, Slug: "entities/public-entity",
		Title: "Entity exposed anonymously", Severity: SeverityWarn,
		Summary: "An entity sets Public, opting out of the session requirement on every operation.",
		Why: "Auto-CRUD is secure by default: every operation requires a session. Public removes " +
			"that for reads *and writes*, so anyone on the internet can create and delete rows unless " +
			"another gate stops them. That is sometimes exactly right, and it should always be deliberate.",
		Fix: "Confirm the entity is genuinely public data. If only reads should be, keep Public off and grant read access through `access:` permissions instead.",
		Doc: "access-control",
		Examples: example("app.Entity(\"invoices\", entity.EntityConfig{Exposure: &entity.ExposureConfig{Public: true}})",
			"app.Entity(\"invoices\", entity.EntityConfig{Exposure: &entity.ExposureConfig{Access: entity.AccessControl{Read: \"invoices:read\"}}})"),
	}, {
		ID: RuleCrudWithoutAuth, Slug: "entities/crud-without-auth",
		Title: "CRUD entity exposed with no auth wired", Severity: SeverityWarn,
		Summary: "An entity mounts auto-CRUD routes, but the app wires no auth, so every operation 401s for every caller.",
		Why: "Auto-CRUD is secure by default: each operation requires a session. With no auth battery " +
			"(no auth.New and no SessionMiddleware / RequireAuth / BFF), no request ever carries a user, " +
			"so the entire CRUD surface is unreachable: the app boots and advertises endpoints that " +
			"always return 401. That is the worst first-contact signal: a curl to the documented URL " +
			"fails, which reads as broken. It is almost always an oversight, not a decision. Wiring " +
			"auth makes signed-in callers reach the API. This complements GOFASTR1903 (auth configured " +
			"but never mounted): 1903 fires when an auth.New exists with no reader; this fires when no " +
			"auth battery is present at all.",
		Fix: "Wire battery/auth, auth.New(auth.AuthConfig{…}) plus fwApp.Use(auth.SessionMiddleware(mgr)) (or the auth.WithBFFPosture app option), so authenticated callers reach the routes. If the entity is genuinely public data, set Exposure.Public (GOFASTR1702 then applies). Run `gofastr docs auth`.",
		Doc: "auth",
		Examples: example("app.Entity(\"posts\", entity.EntityConfig{Exposure: &entity.ExposureConfig{}}) // CRUD on, not public, no auth wired",
			"// Wire auth so signed-in callers can reach the API.\nimport \"github.com/DonaldMurillo/gofastr/battery/auth\"\n\nfunc wire(app *framework.App) {\n\tmgr := auth.New(auth.AuthConfig{})\n\tapp.Use(auth.SessionMiddleware(mgr))\n\tapp.Entity(\"posts\", entity.EntityConfig{})\n}"),
	}}
}

func renderingRules() []Rule {
	return []Rule{{
		ID: RuleBespokeCSS, Slug: "rendering/bespoke-css",
		Title: "CSS outside the design system", Severity: SeverityError,
		Summary: "An app or generator ships its own CSS rules in Go strings or a stylesheet.",
		Why: "Two styling surfaces means every future change has to be made twice and stays consistent " +
			"by luck. Bespoke CSS also loads in an order you do not control relative to component CSS, " +
			"so it wins or loses by specificity accident rather than by intent. The rule matches CSS " +
			"declarations, a property-colon-value shape in a string; a Go assignment of a design-system " +
			"token reference to a variable, `fill := \"var(--color-surface)\"`, is not one and does not fire. " +
			"A stylesheet FILE is never this rule's finding: a .css file with no owner is GOFASTR1809, and a *.style.css is an owned style, " +
			"checked by GOFASTR1806–1820. When both rules would describe one stylesheet, 1809 is the one reported.",
		Fix: "Compose `framework/ui` components and `core-ui/style` tokens. Add missing components or tokens upstream. CSS the kit does not cover gets an owner: a <name>.style.css file beside the layout, screen or component (`gofastr gen styles` generates its typed Go).",
		Doc: "ui-getting-started",
		Examples: []Example{{
			Bad:  "const baseCSS = `.my-card { padding: 16px; border-radius: 8px; }`",
			Good: `ui.Card(ui.CardConfig{Heading: "Totals"}, body)`,
		}, {
			Bad:  "const btnCSS = `.btn { padding: var(--spacing-md); }`",
			Good: "fill := \"var(--color-surface)\" // a token reference assigned in Go is the encouraged shape",
		}},
	}, {
		ID: RuleHardNavigation, Slug: "rendering/hard-navigation",
		Title: "Full page reload used as navigation", Severity: SeverityError,
		Summary: "Client code assigns `location.href` or calls `location.reload()`.",
		Why: "It throws away the whole document to change one thing: scroll position, focus, form " +
			"state, and every open island go with it. It also re-downloads and re-parses the CSS and " +
			"runtime that were already there. Cross-page navigation in GoFastr is client-side with a cache.",
		Fix: "Let the runtime navigate, a plain `<a href>` is intercepted, or return `X-Gofastr-Location` from the server to redirect after an action.",
		Doc: "runtime-contract",
		Examples: example(`location.href = '/orders'`,
			`<a href="/orders">Orders</a>  <!-- the runtime intercepts it -->`),
	}, {
		ID: RuleBespokeEventSource, Slug: "rendering/bespoke-event-source",
		Title: "Bespoke EventSource on an app surface", Severity: SeverityError,
		Summary: "Client code opens its own `EventSource` instead of using the shared SSE bus.",
		Why: "Browsers cap concurrent connections per origin, so every bespoke stream is one fewer " +
			"connection for everything else on the page, and the cap is low enough to hit. " +
			"GoFastr multiplexes every server push over one bus at `/__gofastr/sse`.",
		Fix: "Subscribe through the runtime's bus. For passive freshness (dashboards, counters, statuses) use `data-cui-poll` instead: no held connection at all.",
		Doc: "reactivity",
		Examples: example(`new EventSource('/my-feed')`,
			`<div data-cui-poll="5s" data-cui-poll-src="/islands/orders/count">`),
	}, {
		ID: RuleInlineStyle, Slug: "rendering/inline-style",
		Title: "Inline style attribute", Severity: SeverityError,
		Summary: "Markup carries a `style=\"…\"` attribute.",
		Why: "Inline styles beat every stylesheet rule, so the component they are applied to can no " +
			"longer be restyled or themed, including by the dark-mode tokens. They are also blocked " +
			"outright under a strict Content-Security-Policy.",
		Fix: "Use the component's config or a `core-ui/style` token. A value that genuinely varies per render belongs in a CSS custom property the component reads.",
		Doc: "theming",
		Examples: example("html.Raw(`<div style=\"margin-top: 12px\">…</div>`)",
			"ui.Stack(ui.StackConfig{Gap: \"md\"}, children...)"),
	}, {
		ID: RuleUnknownThemeToken, Slug: "rendering/unknown-theme-token",
		Title: "var() references a token the theme does not emit", Severity: SeverityError,
		Summary: "Project CSS reads `var(--name)` where `name` is not a theme token: neither built in nor declared in one of the app's <name>.tokens.css files.",
		Why: "An invalid var() is not a CSS error: it resolves to nothing and the declaration is " +
			"silently dropped, so a typo is invisible to the build, the browser console, and every " +
			"linter, and the only symptom is the styling not applying. Issue #214's reporter wrote " +
			"`--radius-lg` where the theme emits `--radii-lg`, and every rounded corner on the site " +
			"rendered square for days.",
		Fix: "Spell the token the theme emits (see `style.TokenNames()` or `gofastr docs theming`). A value of the app's own is a token: declare it with @property in a <name>.tokens.css and run `gofastr gen styles`. In an owned style (*.style.css) a fallback does not waive the rule, since `var(--typo, 8px)` paints the fallback forever; a name set from outside the app (an embedding page) takes `/* gofastr:allow(GOFASTR1806) <reason> */` on the line above.",
		Doc: "theming",
		Examples: example("border-radius: var(--radius-lg);",
			"border-radius: var(--radii-lg);"),
	}, {
		ID: RuleHardcodedTokenValue, Slug: "rendering/hardcoded-token-value",
		Title: "CSS hardcodes a value the theme declares as a token", Severity: SeverityError,
		Summary: "Design-system CSS or an owned style (*.style.css) sets a property to a literal that is exactly a theme token's value, built in or declared in a <name>.tokens.css.",
		Why: "The design system's promise is that one token swap re-skins every surface. A literal copy of " +
			"a token's value silently opts out: re-theming --text-xs or --radii-sm leaves the rule behind, " +
			"and nothing shows the drift, because the rendered pixels are identical until the day someone " +
			"changes the token. core-ui/widget/theme carried `font-size: 0.75rem` beside a theme declaring " +
			"--text-xs: 0.75rem for months in exactly this way.",
		Fix: "Reference the token: `font-size: var(--text-xs)` in stylesheet strings, or the `{text.xs}` builder reference in StyleSheet/Set values. An off-scale value no token carries is a MISSING token: add it to the theme instead of hardcoding.",
		Doc: "theming",
		Examples: example(`ss.Rule(".eyebrow").Set("font-size", "0.75rem").End()`,
			`ss.Rule(".eyebrow").Set("font-size", "{text.xs}").End()`),
	}, {
		ID: RuleFallbackDrift, Slug: "rendering/fallback-drift",
		Title: "var() fallback disagrees with the token it stands in for", Severity: SeverityError,
		Summary: "Design-system CSS or an owned style (*.style.css) writes `var(--spacing-md, 12px)` where the theme declares --spacing-md as 8px.",
		Why: "A themed page resolves the variable, so the fallback never renders there; it only shows on a page " +
			"with no theme CSS. But the number is what the next reader learns the token means. Issue #365 " +
			"found about 450 such fallbacks teaching a 4/8/16/24/32 spacing ladder the theme does not " +
			"declare (it is 2/4/8/16/24), and a review bot read one of them as the token's value and " +
			"proposed a change that would have shrunk a real gap. The rule covers the length and time " +
			"scales, spacing, radii, text and duration, where a fallback can only be right or wrong. In " +
			"design-system Go code it also covers colour fallbacks (--color-* and the --tk-* code " +
			"colours), which drifted the same way: about 350 still named the palette from before the " +
			"contrast pass (`var(--color-danger, #DC2626)` where the theme declares #B91C1C) or a " +
			"translucent rgba() the theme never declares. A colour fallback is the token's hex for its " +
			"scheme (the dark value inside a dark-scheme rule or @media block, the light value " +
			"elsewhere) or a keyword (`currentColor`, `inherit`, `transparent`), a deliberate " +
			"degraded-mode choice. Font stacks are left alone, as are owned styles' colours, which " +
			"follow the app's theme, and battery/desktop/ui's, which its own tests check against its " +
			"per-platform theme.",
		Fix: "Write the declared value as the fallback (`style.TokenNames()` or `gofastr docs theming` lists them); rem and px are compared by size, so `var(--spacing-lg, 1rem)` is fine for a 16px token, and hex by colour, so `#fff` is fine for #FFFFFF. Inside a dark-scheme block write the dark value the message names. If the value you wanted is not the token's value, you wanted a different token.",
		Doc: "theming",
		Examples: example("padding: var(--spacing-md, 12px);",
			"padding: var(--spacing-md, 8px);"),
	}, {
		ID: RuleOwnerlessStylesheet, Slug: "rendering/ownerless-stylesheet",
		Title: "Stylesheet with no owner", Severity: SeverityError,
		Summary: "A .css file in an app tree is not a <name>.style.css, so no layout, screen, component or the app owns it.",
		Why: "A loose stylesheet is unscoped and unchecked: its rules reach every page, it loads in an order nothing controls " +
			"relative to component CSS, and none of the owned-style checks (theme tokens, kit classes, !important, breakpoints) " +
			"run on it. An owned style compiles into an @scope bound to its owner's root, so its rules stop at that element and " +
			"its class names are typed Go. This rule replaces GOFASTR1801 for stylesheet files: a .css file is reported under " +
			"1809, never under 1801 as well. Skipped: *.style.css files, sheets whose declarations only assign custom properties " +
			"(theme knobs such as --ui-*), files under testdata/, and the design-system trees.",
		Fix: "Rename the file to <name>.style.css beside the layout, screen or component that owns it (app.style.css for page-wide " +
			"classes), run `gofastr gen styles`, and attach the handle: LayoutSpec{Style: x.Style}, Screen.WithStyle(x.Style), " +
			"x.Style.Scope(root) or App.WithStyle(appstyle.Style). A frontend that does not use GoFastr UI can state the exception " +
			"in a CSS comment before the first rule, /* gofastr:allow(GOFASTR1809) <why> */, or with allow-file.",
		Doc: "contracts",
		Examples: example("/* static/board.css */\n.column { display: grid; gap: var(--spacing-sm); }",
			"/* board/board.style.css, attached with Screen.WithStyle(board.Style) */\n.column { display: grid; gap: var(--spacing-sm); }"),
	}, {
		ID: RuleKitClassSelector, Slug: "rendering/kit-class-selector",
		Title: "Owned style selects a kit class or runtime attribute", Severity: SeverityError,
		Summary: "A selector in a *.style.css names a kit class (.fui-*) or a framework attribute ([data-cui-*], [data-fui-*], [data-hui-*]).",
		Why: "Kit classes belong to the kit; data-cui-*, data-fui-* and data-hui-* attributes belong to the runtime, the framework modules and the headless layer. They change without notice, and an owner " +
			"that selects them restyles the inside of a component it does not maintain. The compiled @scope already stops at kit " +
			"internals ([data-cui-internal]), so such a selector either matches nothing or reaches past the boundary on the kit " +
			"root, and either way the next kit release breaks it silently.",
		Fix: "Style the content you pass into the component's slots, use the component's config, or add the option upstream in framework/ui.",
		Doc: "contracts",
		Examples: example(".column .fui-card-header { color: var(--color-primary); }",
			".column-title { color: var(--color-primary); } /* on the heading passed into the card's slot */"),
	}, {
		ID: RuleImportant, Slug: "rendering/important",
		Title: "!important in an owned style", Severity: SeverityError,
		Summary: "A declaration in a *.style.css carries !important.",
		Why: "Owned rules already win ties against kit rules by scope proximity (CSS Cascade 6 compares it before order of " +
			"appearance), so !important is never needed to beat the kit. What it does beat is every later fix: a theme change, " +
			"a component variant, a responsive override, and another owner's rule nested inside this one.",
		Fix: "Delete it. If the rule still loses, raise the specificity inside your own scope, or give the component the option upstream.",
		Doc: "contracts",
		Examples: example(".key { color: var(--color-text-muted) !important; }",
			".key { color: var(--color-text-muted); }"),
	}, {
		ID: RuleRawMediaWidth, Slug: "rendering/raw-media-width",
		Title: "@media width that is not a theme breakpoint", Severity: SeverityError,
		Summary: "An @media query in an owned style or a kit stylesheet tests min-width, max-width or width against a raw length.",
		Why: "Breakpoints are theme tokens. A raw 768px drifts from the theme the day the breakpoint moves, and two sheets " +
			"writing 767px and 768px disagree about which layout a window between them gets. var() is invalid in a media query, " +
			"so the owned-style compiler expands custom media names (--above-md, --below-lg) against the running theme's " +
			"breakpoints instead. Raw widths stay legal in @container, which measures a container, not the viewport.",
		Fix: "Use @container for components that respond to available space. For viewport queries in owned styles, use @media (--above-md) or (--below-lg).",
		Doc: "contracts",
		Examples: example("@media (min-width: 768px) { .board { grid-template-columns: 1fr 1fr; } }",
			"@media (--above-md) { .board { grid-template-columns: 1fr 1fr; } }"),
	}, {
		ID: RuleAnimationNoReduced, Slug: "rendering/animation-without-reduced-motion",
		Title: "Animation with no reduced-motion block", Severity: SeverityWarn,
		Summary: "A rule in a *.style.css sets animation or animation-name, and no @media (--reduced-motion) block holds a rule for the same selector.",
		Why: "Motion can trigger nausea and vestibular symptoms, and WCAG 2.3.3 asks that non-essential animation can be turned " +
			"off. The owned-style compiler expands (--reduced-motion) to prefers-reduced-motion: reduce; the check looks for a " +
			"rule with the same selector inside such a block. It is a warning because some animation is essential (a progress " +
			"indicator), which the check cannot tell.",
		Fix: "Add @media (--reduced-motion) { <the same selector> { animation: none; } }, or a slower, non-moving alternative.",
		Doc: "accessibility",
		Examples: example(".pulse { animation: pulse 1s infinite; }",
			".pulse { animation: pulse 1s infinite; }\n@media (--reduced-motion) { .pulse { animation: none; } }"),
	}, {
		ID: RuleStaleStyleSource, Slug: "rendering/stale-style-source",
		Title: "Owned style CSS changed since its Go was generated", Severity: SeverityError,
		Summary: "The generated Go sibling of a *.style.css or *.tokens.css is missing or stale, or an owned stylesheet uses a custom media query the compiler rejects.",
		Why: "The generated file is the only thing connecting a hand-written stylesheet to the type-checked class vocabulary: " +
			"the CSS constant, the ownstyle.Must registration and every class method are frozen at generate time. Edit the " +
			"CSS without regenerating and the Go silently serves the OLD bytes — the class methods keep naming classes the " +
			"sheet no longer declares, and the scope still loads the stale CSS. Nothing else can see the drift: the CSS is " +
			"valid CSS and the Go is valid Go. A rejected custom media query can also make the generated initializer panic at startup.",
		Fix: "Fix any rejected custom media query at the reported position, then run `gofastr gen styles` to regenerate the Go. Never hand-edit a generated file.",
		Doc: "cli",
		Examples: example("/* board.style.css */\n:scope { display: grid; }\n/* edited after board_style.gen.go was generated;\n   its Source hash line no longer matches these bytes */",
			"gofastr gen styles   # rewrites board_style.gen.go with the current Source hash"),
	}, {
		ID: RuleUpstreamCandidate, Slug: "rendering/upstream-candidate",
		Title: "Owned style listed as an upstream candidate", Severity: SeverityInfo,
		Summary: "Every *.style.css is listed with its owner name and the number of classes it declares.",
		Why: "An owned style is CSS the kit does not cover. Some of it is specific to one page; some of it is a component or an " +
			"option every app will want. Listing each sheet on every run keeps that decision in view instead of letting owned " +
			"sheets pile up unreviewed: a sheet whose classes read like a card variant or a layout primitive belongs in " +
			"framework/ui, where every app inherits it.",
		Fix: "Nothing, when the style is specific to this app. When it is not, add the component, option or token upstream " +
			"(framework/ui, core-ui/style) and delete the sheet.",
		Doc: "contracts",
		Examples: example("/* board.style.css: a stack with a gap, which the kit already has */\n.lane { display: flex; flex-direction: column; gap: var(--spacing-sm); }",
			"ui.Stack(ui.StackConfig{Gap: ui.GapSM}, cards...)"),
	}, {
		ID: RuleDuplicateStyleName, Slug: "rendering/duplicate-style-name",
		Title: "Two owned styles share a name", Severity: SeverityError,
		Summary: "Two *.style.css files with the same file stem sit in one program: a main package plus the " +
			"packages its imports resolve to — build constraints honoured per target platform (darwin/linux/windows, " +
			"amd64/arm64), packages under a nested go.mod importing under the nested module's path. Style files " +
			"no program reaches (library packages meant to be composed into one app) form one program together.",
		Why: "The owner name is the file stem, and it is the registry key, the /__gofastr/comp/<name>.css URL and the " +
			"data-cui-scope value. Two sheets with one name cannot both register: the second ownstyle.Must panics at init, " +
			"so the program does not start. `gofastr gen styles` refuses both files for the same reason — it judges the " +
			"same programs `gofastr verify` does. Sheets are checked per program, so two binaries that each carry their " +
			"own copy of a siteheader package do not collide, and a main whose platform-specific files each import their " +
			"own card package is no duplicate: no one build links both. One gap remains: a build tag that names no " +
			"platform (a project's own `extra`) is treated as set, so the imports of a `//go:build !extra` file are " +
			"never followed.",
		Fix: "Rename one of the files (board-card.style.css, review-card.style.css) and run `gofastr gen styles`.",
		Doc: "contracts",
		Examples: example("board/card.style.css\nreview/card.style.css",
			"board/board-card.style.css\nreview/review-card.style.css"),
	}, {
		ID: RuleKitRootStyle, Slug: "rendering/kit-root-restyled",
		Title: "Owned style restyles a kit component's root", Severity: SeverityError,
		Summary: "A class passed to a framework/ui component's Class field, or the :scope of a sheet scoped onto a ui.X(…) root, has a rule setting a property that is not a placement property.",
		Why: "Kit roots stay in reach of an owned style so an owner can place them. Placement is all an owner may do there: " +
			"a colour, padding, border or custom property on the root restyles the component, and the next kit release that " +
			"changes its internals breaks the override with no compile error. The rule reads the Go to learn which class lands " +
			"on a kit root (a Class field in a ui.XConfig literal holding a handle method call such as Style.Column() or " +
			"Style.ColumnWith(…), or Style.Scope(ui.X(…)) for the sheet's :scope), then checks that class's rules in the " +
			"sheet. The handle must be named directly (Style, <Owner>Style, or pkg.Style); a handle copied into a local " +
			"variable first is not traced.",
		Fix: "Keep only placement properties on the root: grid-area, grid-column*, grid-row*, margin*, align-self, justify-self, " +
			"place-self, order, flex, flex-grow, flex-shrink, flex-basis, width, height, inline-size, block-size and their " +
			"min-/max- forms, display, position, inset*, top, right, bottom, left, z-index, visibility. Put the rest on the " +
			"content you pass into the component's slots, use the component's config, or add the option upstream.",
		Doc: "contracts",
		Examples: example("/* board.style.css */ .column { grid-column: span 2; padding: var(--spacing-md); }\n// view.go\nui.Card(ui.CardConfig{Class: board.Style.Column()}, body)",
			"/* board.style.css */ .column { grid-column: span 2; }\n// view.go\nui.Card(ui.CardConfig{Class: board.Style.Column()}, body)"),
	}, {
		ID: RuleOwnedHandleLeak, Slug: "rendering/owned-style-outside-owner",
		Title: "Screen or layout style used outside its owner's package", Severity: SeverityError,
		Summary: "A style handle attached with LayoutSpec.Style or Screen.WithStyle is used (its class methods called) in a package that is neither the handle's own nor the one that attaches it.",
		Why: "A layout's or screen's style compiles into an @scope bound to that owner's root, so its class names mean something " +
			"only inside that element. Called from another package (a shared component, another screen), a method returns a " +
			"class that matches nothing when the markup renders outside the owner, or matches by accident when it happens to " +
			"land inside, so the styling depends on where the caller is rendered today. The handle must be named directly " +
			"(Style, <Owner>Style, or pkg.Style) for the rule to see it; a handle copied into a variable is not traced.",
		Fix: "Keep a screen's or layout's classes in the style's own package (where its .style.css sits) or the one that attaches it. Markup another package renders is a " +
			"component: give it its own <name>.style.css and scope its root with Style.Scope.",
		Doc: "layouts",
		Examples: example("// package widgets; board.Style is attached by Screen.WithStyle in package board\nfunc lane() string { return board.Style.Column() }",
			"// package widgets, with its own widgets/lane.style.css\nfunc lane(content render.HTML) render.HTML { return Style.Scope(content) }"),
	}, {
		ID: RuleAppSheetSelector, Slug: "rendering/app-sheet-non-class",
		Title: "App sheet selects something other than a class", Severity: SeverityError,
		Summary: "app.style.css has a selector whose subject is not a class, or declares a custom property.",
		Why: "app.style.css covers every page. An element or attribute subject there (h2, a, [type=text]) restyles every " +
			"instance on every page, the kit's own markup included: page-wide element defaults, which are the theme's job, where " +
			"one token change reaches everything. A custom property declared by the app sheet is a new token that bypasses the " +
			"theme, so a theme swap cannot reach it.",
		Fix: "Select classes only (.lede, .figure) and apply them where you want them. Element defaults belong in the theme; a new value is a new theme token.",
		Doc: "theming",
		Examples: example("/* app.style.css */\nh2 { letter-spacing: -0.01em; }",
			"/* app.style.css */\n.section-title { letter-spacing: -0.01em; }"),
	}, {
		ID: RuleTokenCustomProperty, Slug: "rendering/theme-token-redeclared",
		Title: "Owned style redeclares a theme token", Severity: SeverityError,
		Summary: "A *.style.css declares a custom property whose name is a theme token (--color-primary, --spacing-md, …).",
		Why: "Theme tokens are what a theme swap changes. An owned sheet declaring --color-primary forks the token for " +
			"everything under its root: dark mode, a tenant theme and the next rebrand stop reaching that subtree, and every " +
			"var(--color-primary) read inside it looks like a theme read while it is not one.",
		Fix: "Declare a name of your own for a value that is yours (--board-lane-width) and read theme tokens directly where you need them. If the value should change with the theme, add a theme token.",
		Doc: "theming",
		Examples: example(":scope { --color-primary: #0F766E; }",
			":scope { --board-accent: var(--color-primary); }"),
	}, {
		ID: RuleOwnedStatementAtRule, Slug: "rendering/owned-statement-at-rule",
		Title: "Owned style holds a statement at-rule", Severity: SeverityError,
		Summary: "A *.style.css holds a statement at-rule other than @layer: @import, @charset, @namespace.",
		Why: "These at-rules count only at the top of a stylesheet, before every other rule. An owned sheet " +
			"compiles into app.css after the kit's rules, and a scoped one inside its @scope block, so the browser " +
			"ignores them: the font or sheet an @import names never loads, and nothing on the page says so.",
		Fix: "Load web fonts through the theme (style.FontFaceCSS) and write the rules you meant to import in the owned sheet itself.",
		Doc: "theming",
		Examples: example("@import url(fonts.css);\n.lane { order: 1; }",
			".lane { order: 1; }"),
	}, {
		ID: RuleDuplicateTokenValue, Slug: "rendering/duplicate-token-value",
		Title: "App token repeats another token's value", Severity: SeverityError,
		Summary: "A <name>.tokens.css declares a token whose value is already another token's of the same type, built in or the app's own.",
		Why: "Two names for one value look like two decisions and are one. The first time someone changes --color-primary, " +
			"--color-brand keeps the old value and the page has two blues where it had one, with nothing to say they were " +
			"meant to match. A token earns its name by being a value nothing else holds.",
		Fix: "Read the existing token where you meant the same value (`var(--color-primary)`), or give the new token a value of its own. When the match is a coincidence you have checked, put `/* gofastr:allow(GOFASTR1821) <reason> */` above the @property rule.",
		Doc: "theming",
		Examples: example("@property --color-brand { syntax: \"<color>\"; inherits: true; initial-value: #4F46E5; }  /* --color-primary's value */",
			"@property --color-brand { syntax: \"<color>\"; inherits: true; initial-value: #0F766E; }"),
	}, {
		ID: RuleRepeatedLiteral, Slug: "rendering/repeated-literal",
		Title: "One literal written in several owned styles", Severity: SeverityWarn,
		Summary: "The same literal value appears in two or more *.style.css files of one program — the same grouping " +
			"GOFASTR1816 judges (per target platform, build constraints honoured; style files no program reaches form one " +
			"group together) — for properties of one token type " +
			"(a colour, a size, a spacing, …). Zeros, 100%, 100vh, 100svh, 100dvh and a z-index of -1 pass: they say none, fill or behind, not a size.",
		Why: "A value written in two sheets is a design decision with no name. The two copies drift the first time one sheet " +
			"is edited, and a theme swap reaches neither. The second copy is the moment a token was missing. Sheets are " +
			"checked per program, so a literal repeated only across two binaries that never link is not a finding.",
		Fix: "Declare the value once as a token in a <name>.tokens.css (`@property --size-reading-width { syntax: \"<length>\"; inherits: true; initial-value: 37rem; }`), run `gofastr gen styles`, and read `var(--size-reading-width)` in each sheet.",
		Doc: "theming",
		Examples: example("/* article.style.css */ .body { max-width: 37rem; }\n/* help.style.css */ .answer { max-width: 37rem; }",
			"/* article.style.css */ .body { max-width: var(--size-reading-width); }\n/* help.style.css */ .answer { max-width: var(--size-reading-width); }"),
	}, {
		ID: RuleBareThemeLiteral, Slug: "rendering/bare-theme-literal",
		Title: "A look value written as a literal in kit CSS, where no theme can reach it", Severity: SeverityError,
		Summary: "Design-system CSS writes a value a theme owns as a bare literal: a border, outline or inset-ring width, " +
			"an outline offset, a border radius, a transition duration or delay or an animation duration up to 500ms, an " +
			"ease keyword or cubic-bezier() timing function, a z-index above 10, a padding, margin, gap or scroll margin, " +
			"a position offset, a width or height, a font size, weight, line height or letter spacing (the font shorthand " +
			"included), an opacity between 0 and 1, a box shadow, or a colour (hex, rgb(), hsl(), oklch(), white, black). " +
			"Each one reads a token (--stroke-*, --radii-*, --duration-*, --easing-*, --z-*, --spacing-*, --text-*, " +
			"--font-weight-*, --leading-*, --tracking-*, --opacity-*, --shadow-*, --color-*) or a --ui-<component>-<part> " +
			"knob, with the old value as the fallback. Literals inside a var() fallback or a calc() that reads a token, " +
			"zero, 1px hairlines and visually hidden boxes, em, %, ch and viewport lengths, line-height 0 and 1, opacity 0 " +
			"and 1, linear and steps() timing, local stacking orders, loop periods over 500ms and animation-delay (a loop's " +
			"stagger) pass. Dev tooling (framework/dev) is held to the width, radius, motion and layer " +
			"arms only: its chrome is not an app theme's.",
		Why: "GOFASTR1807 judges a value whole, so `border: 1px solid var(--color-border)` and `transition: color 150ms ease` " +
			"passed it: no token value equals the shorthand, and a `padding: 6px` or `width: 18px` matches no token at all. " +
			"A theme that sets --stroke-thin to 3px, every radius to 0, a tighter spacing scale or a larger control size " +
			"then reaches none of those declarations, and the kit cannot be restyled by one theme block alone.",
		Fix: "Read the token or knob with today's value as the fallback: `var(--stroke-thin, 1px) solid`, " +
			"`border-radius: var(--radii-full, 9999px)`, `var(--duration-fast, 150ms)`, `z-index: var(--z-dropdown, 100)`, " +
			"`padding: var(--spacing-md, 8px)`, `width: var(--ui-checkbox-box-size, 18px)`, `line-height: var(--leading-snug, 1.4)`, " +
			"`box-shadow: var(--shadow-md)`, `color: var(--ui-gallery-caption-fg, white)`, " +
			"`transition: color var(--duration-fast, 150ms) var(--easing-ease-in-out, ease)`, " +
			"`font: var(--text-sm, 0.875rem)/var(--leading-snug, 1.4) var(--font-body)`. An off-step value is a calc() over " +
			"a token (`calc(var(--spacing-sm, 4px) * 1.5)`, `calc(var(--font-weight-semibold, 600) + 50)`), and geometry that follows a size is a calc() over its knobs, " +
			"so both still move with the theme.",
		Doc: "theming",
		Examples: example("border: 1px solid var(--color-border); transition: color 150ms ease; padding: 6px 12px; width: 18px;",
			"border: var(--stroke-thin, 1px) solid var(--color-border); "+
				"transition: color var(--duration-fast, 150ms) var(--easing-ease-in-out, ease); "+
				"padding: calc(var(--spacing-sm, 4px) * 1.5) calc(var(--spacing-sm, 4px) * 3); width: var(--ui-checkbox-box-size, 18px);"),
	}, {
		ID: RulePhysicalSide, Slug: "rendering/physical-side",
		Title: "Kit CSS pins a physical side where a reading-direction one exists", Severity: SeverityError,
		Summary: "CSS in design-system stylesheets, Go strings or style builder property/value arguments names left or right: " +
			"a left/right offset, a margin, padding, scroll margin or border on one side, " +
			"a corner radius, text-align, float or clear set to left or right, a background position on a side with no " +
			"`:dir(rtl)` mirror in the file, or a four-value margin, padding, inset or border shorthand whose left and right differ. " +
			"left: 50% and right: 50% (centring), auto, and a line that is itself a :dir() override pass. Dev tooling " +
			"(framework/dev) is exempt.",
		Why: "A page renders <html dir=\"rtl\"> for Arabic, Hebrew, Persian and the other right-to-left scripts. Logical " +
			"properties follow that direction on their own; a physical one keeps the sidebar border, the list indent, the " +
			"toast corner and the select chevron on the left-to-right side, so the kit looks broken to every right-to-left reader.",
		Fix: "Write the logical property: inset-inline-start/end for left/right, margin-inline-start, padding-inline-end, " +
			"border-inline-end, border-start-start-radius, text-align: start, float: inline-start, padding-block plus " +
			"padding-inline for an asymmetric shorthand. A value with no logical spelling (a background position, a " +
			"translateX travel) gets a :dir(rtl) override beside it. A side that must stay physical carries " +
			"//gofastr:allow(GOFASTR1824) with the reason.",
		Doc: "i18n",
		Examples: example("border-right: var(--stroke-thin, 1px) solid var(--color-border); padding-left: var(--spacing-lg, 16px); text-align: left;",
			"border-inline-end: var(--stroke-thin, 1px) solid var(--color-border); padding-inline-start: var(--spacing-lg, 16px); text-align: start;"),
	}, {
		ID: RuleFlexReverse, Slug: "rendering/flex-reverse",
		Title: "Kit CSS reverses a flex row or column, so reading order and visual order disagree", Severity: SeverityError,
		Summary: "Design-system CSS sets flex-direction (or the flex-flow shorthand) to row-reverse or column-reverse, " +
			"in a stylesheet or a Set(\"flex-direction\", …) pair. Dev tooling (framework/dev) is exempt.",
		Why: "A reversed flex container paints its children against their document order. A screen reader, the Tab key " +
			"and a radio group's own arrow keys follow the document, so they move the other way from what the reader sees " +
			"(WCAG 1.3.2 and 2.4.3). ui.RatingInput rendered its stars Max..1 for a sibling cascade and flipped them back " +
			"with row-reverse: ArrowRight went to the lower star.",
		Fix: "Render the children in the order they read and lay them out forward; a fill or highlight that needs " +
			"\"every earlier sibling\" selects it with :has() over a later one (the Rating sheet's spelling). A reversed " +
			"box whose children carry no order of their own (a purely decorative stack) carries " +
			"//gofastr:allow(GOFASTR1826) with the reason.",
		Doc: "accessibility",
		Examples: example("display: inline-flex; flex-direction: row-reverse; justify-content: flex-end;",
			"display: inline-flex; /* children render 1..N; the fill reads :has() */"),
	}, {
		ID: RuleInlineScript, Slug: "rendering/inline-script",
		Title: "Inline script block", Severity: SeverityError,
		Summary: "Markup emits a `<script>` block with a body rather than a `src`.",
		Why: "The framework's default Content-Security-Policy is `default-src 'self'` with no " +
			"`unsafe-inline`, so the browser refuses to execute the block. Nothing fails at build " +
			"or render time: the page ships, the script silently never runs, and whatever it wired " +
			"up is simply missing in production while working in any environment with a laxer policy.",
		Fix: "Move the body to a file and reference it: `<script src=\"/static/x.js\">`. For behaviour " +
			"attached to server-rendered markup, prefer the runtime's `data-cui-*` hydration over a " +
			"script tag at all: see `gofastr docs runtime-contract`.",
		Doc: "security", Autofix: false,
		Examples: example("html.Raw(`<script>document.title = \"Orders\"</script>`)",
			"html.Raw(`<script src=\"/static/orders.js\" defer></script>`)"),
	}}
}

func permissionRules() []Rule {
	return []Rule{{
		ID: RuleUnscopedPII, Slug: "permissions/unscoped-pii",
		Title: "Per-user data exposed without scoping", Severity: SeverityError,
		Summary: "An entity with PII-shaped fields is auto-exposed with no owner field, tenant, or access rule.",
		Why: "Auto-CRUD requires a session, so this is not anonymous access: it is worse in a way " +
			"that is easy to miss in review: every logged-in user can read and write every *other* " +
			"user's row. Enabling auth does not close it; session middleware authenticates the caller " +
			"without scoping the rows.",
		Fix: "Set `OwnerField` to the column holding the user id, or declare `access:` permissions, or set `MultiTenant`. See `gofastr docs entity-declarations` → Per-user scoping.",
		Doc: "entity-declarations",
		Examples: example("app.Entity(\"profiles\", entity.EntityConfig{}) // email, phone; no scoping",
			"app.Entity(\"profiles\", entity.EntityConfig{Scope: &entity.ScopeConfig{OwnerField: \"user_id\"}})"),
	}, {
		ID: RuleUnguardedMutation, Slug: "permissions/unguarded-mutation",
		Title: "Mutating route with no access declaration", Severity: SeverityError,
		Summary: "A POST, PUT, PATCH, or DELETE route declares no middleware, group, or access rule.",
		Why: "A write endpoint that nothing guards is reachable by anyone who can reach the process. " +
			"This is the single most common way an internal admin action becomes a public one, not " +
			"by decision, but by a route added outside the group that carried the guard.",
		Fix: "Register it inside a guarded `app.Group(...)`, or wrap its handler: `framework.RequirePermission(\"users:delete\")(deleteUser)`. If it is genuinely public (a webhook receiver, a health probe), say so with `//gofastr:allow(GOFASTR1902) <why>`.",
		Doc: "access-control",
		Examples: example(`app.Router().Delete("/admin/users/{id}", deleteUser)`,
			"guard := routegroup.WithAccess(framework.RequirePermission(\"users:delete\"))\nadmin := app.Group(\"/admin\", guard)\nadmin.Delete(\"/users/{id}\", deleteUser)"),
	}, {
		ID: RuleUnregisteredPermission, Slug: "permissions/unregistered-permission",
		Title: "Permission checked but never registered", Severity: SeverityError,
		Summary: "An access block, transition, or permission check names a capability the app's `RolePolicy.Register` list does not hold.",
		Why: "Permission names are strings, so a typo compiles. A check on a name nobody registered " +
			"denies every role granted the intended capability, while the wildcard holder, usually the " +
			"admin testing the screen, still passes, so it looks like it works. The rule runs once an app " +
			"registers its capabilities, and checks each binary against the names registered in the " +
			"packages it links.",
		Fix: "Correct the name to the registered capability, or add it to `RolePolicy.Register`. An untyped package-level " +
			"`const` gives every check one spelling and fits both `access.Permission` and the `string` fields.",
		Doc: "access-control",
		Examples: example("policy := access.NewRolePolicy()\npolicy.Register(\"plans:write\")\n_ = access.RequirePermission(\"plans:wirte\")",
			"policy := access.NewRolePolicy()\npolicy.Register(\"plans:write\")\n_ = access.RequirePermission(\"plans:write\")"),
	}, {
		ID: RuleAuthNotWired, Slug: "permissions/auth-not-wired",
		Title: "Auth configured but never mounted", Severity: SeverityError,
		Summary: "`auth.New(...)` builds an auth manager, but nothing installs a middleware that reads the credential off the request.",
		Why: "The manager on its own authenticates nobody. Without `auth.SessionMiddleware` (cookie " +
			"sessions) or `auth.RequireAuth` (bearer tokens) in the chain, no request ever carries a " +
			"user, so every signed-in caller is treated as anonymous and gets 401, identically to a " +
			"real intruder. The app looks configured and the login form works; everything behind it is " +
			"unreachable. This shipped once from the app generator, which enabled the battery and " +
			"never mounted the middleware. In a module with several binaries each is checked " +
			"separately, by import reachability: one app's mount says nothing about another app's " +
			"manager, which its binary never links.",
		Fix: "Add `fwApp.Use(auth.SessionMiddleware(authMgr))` for cookie sessions, or `auth.RequireAuth` on the routes that take bearer tokens. The `auth.WithBFFPosture` app option mounts the session middleware for you.",
		Doc: "auth",
		Examples: captioned("a manager nothing reads from",
			"authMgr := auth.New(authCfg) // and no Use(auth.SessionMiddleware(authMgr)) anywhere",
			"authMgr := auth.New(authCfg)\nfwApp.Use(auth.SessionMiddleware(authMgr))"),
	}, {
		ID: RuleTenantMisconfigured, Slug: "permissions/tenant-misconfigured",
		Title: "Multi-tenant wiring or entity tenant scope is incomplete", Severity: SeverityError,
		Summary: "An entity declares `Scope.MultiTenant: true` (or `tenant.WithMultiTenant`) while no `tenant.TenantMiddleware` / `tenant.ResolveMiddleware` is mounted, OR an exposed entity declares a `tenant_id` / `org_id` / `workspace_id` field without enabling `Scope.MultiTenant`.",
		Why:     "Multi-tenant isolation fails silently in two opposite ways: enabling `MultiTenant` without mounting tenant resolution middleware breaks every request (empty tenant context), while adding a `tenant_id` column without `Scope.MultiTenant: true` leaks rows across tenants through auto-CRUD and MCP.",
		Fix:     "Mount `fwApp.Use(tenant.ResolveMiddleware(resolveTenant))` (or `tenant.TenantMiddleware(...)`) and set `Scope: &entity.ScopeConfig{MultiTenant: true}` on every tenant-owned entity.",
		Doc:     "access-control",
		Examples: example(`app.Entity("invoices", entity.EntityConfig{Scope: &entity.ScopeConfig{MultiTenant: true}})`,
			`app.Use(tenant.ResolveMiddleware(resolveTenant))`+"\n"+`app.Entity("invoices", entity.EntityConfig{Scope: &entity.ScopeConfig{MultiTenant: true}})`),
	}, {
		ID: RuleUnguardedSensitiveGet, Slug: "permissions/unguarded-sensitive-get",
		Title: "Sensitive GET route or screen registered without an access guard", Severity: SeverityWarn,
		Summary: "A `GET` route or screen on a sensitive path (`/admin`, `/settings`, `/billing`, `/account`, `/users`, `/invoices`, `/audit-log`, `/api-keys`, `/secrets`, `/tenants`) has no access guard on its group or handler.",
		Why:     "`GOFASTR1902` catches unguarded mutating routes, but read endpoints expose just as much damage when an admin console, billing ledger, or user directory ships without `RequireAuth` or `WithAccess`. Promote to `error` in `gofastr.settings.yml` (`contracts.rules.GOFASTR1906: error`) or annotate intentionally public routes with `//gofastr:allow(GOFASTR1906) <why>`.",
		Fix:     "Mount the route inside a guarded group (`app.Group(\"/admin\", routegroup.WithAccess(auth.RequireRole(\"admin\")))`) or wrap its handler with `auth.RequireAuth`.",
		Doc:     "access-control",
		Examples: example(`r.Get("/admin/users", listUsers)`,
			`admin := app.Group("/admin", routegroup.WithAccess(auth.RequireRole("admin")))`+"\n"+`admin.Get("/users", listUsers)`),
	}, {
		ID: RuleUnverifiedWebhook, Slug: "permissions/unverified-webhook",
		Title: "Inbound webhook endpoint without signature verification or battery/webhook", Severity: SeverityWarn,
		Summary: "A `POST` route on a webhook path (`/webhook`, `/webhooks`, `/hooks/...`) neither uses `battery/webhook` nor verifies a cryptographic signature (`crypto/hmac`, `VerifySignature`, `ValidateSignature`, `ConstructEvent`) in the handler file.",
		Why:     "An unverified webhook receiver lets any internet caller forge payment, billing, or provisioning events directly into your application state.",
		Fix:     "Verify the request HMAC signature using `battery/webhook` (or `crypto/hmac` with `hmac.Equal` against the raw body) before trusting the payload, or annotate intentionally public hooks with `//gofastr:allow(GOFASTR1907) <why>`.",
		Doc:     "overview",
		Examples: example(`r.Post("/webhooks/stripe", handleStripeWebhook)`,
			`import "github.com/DonaldMurillo/gofastr/battery/webhook"`+"\n\n"+`func mountStripeWebhook(r *router.Router, secret string, inboundStore webhook.InboundStore) {`+"\n\t"+`stripeFmt := webhook.SignatureFormat{Header: "Stripe-Signature", Prefix: "t={timestamp},v1=", Signed: "{timestamp}.{body}"}`+"\n\t"+`h, _ := webhook.IngestHandler(webhook.IngestConfig{Source: "stripe", Verifier: stripeFmt.Verifier(secret, webhook.DefaultTimestampTolerance), Store: inboundStore})`+"\n\t"+`r.Post("/webhooks/stripe", h)`+"\n"+`}`),
	}}
}

func aiRules() []Rule {
	return []Rule{{
		ID: RuleHandrolledCRUD, Slug: "ai/handrolled-crud",
		Title: "Hand-rolled CRUD for a declared entity", Severity: SeverityWarn,
		Summary: "Handlers implement list/get/create/update/delete for a table that already has an entity.",
		Why: "`app.Entity` already generates these, and generates more than the hand-written version " +
			"will: filtering, sorting, cursor pagination, includes, validation, hooks, owner scoping, " +
			"OpenAPI, an MCP tool surface, and the introspection the contract analyzers read. " +
			"Hand-rolled handlers get none of it and drift from the ones that do.",
		Fix: "Declare the entity and let auto-CRUD mount the routes. Keep hand-written handlers for the genuinely custom operations only.",
		Doc: "entity-declarations",
		Examples: example("app.Get(\"/posts\", listPosts)\napp.Post(\"/posts\", createPost)\napp.Delete(\"/posts/:id\", deletePost)",
			`app.Entity(posts) // mounts the full REST surface + OpenAPI + MCP`),
	}, {
		ID: RuleHandrolledBattery, Slug: "ai/handrolled-battery",
		Title: "Hand-rolled subsystem a battery provides", Severity: SeverityWarn,
		Summary: "Code implements auth, email, queueing, storage, or scheduling directly.",
		Why: "These are the subsystems where a from-scratch version is 80% right and the missing 20% " +
			"is the security-relevant part: session rotation, retry backoff, signed URLs. The " +
			"batteries are wired into the app lifecycle, the audit log, and the test harness; a local one is not.",
		Fix: "Register the battery instead: `gofastr docs overview` lists them. Batteries are composable: keep your custom logic in a hook.",
		Doc: "overview",
		Examples: example("hash, _ := bcrypt.GenerateFromPassword(pw, bcrypt.DefaultCost) // hand-rolled auth",
			"app.Use(auth.New(auth.Config{})) // battery/auth"),
	}, {
		ID: RuleRawSQLOverRepo, Slug: "ai/raw-sql-over-repository",
		Title: "Raw SQL against an entity's table", Severity: SeverityInfo,
		Summary: "A raw query targets a table that has a declared entity and a generated repository.",
		Why: "Raw SQL bypasses every scoping rule the entity declares: soft delete, tenant filter, " +
			"owner field. A query written before those existed keeps returning rows they were added to hide.",
		Fix: "Use the entity's typed repository, which applies the scoping. Raw SQL is fine for reporting and migrations: annotate those `//gofastr:allow(GOFASTR2003) <why>`.",
		Doc: "query-dsl",
		Examples: example("db.Query(\"SELECT * FROM invoices WHERE user_id = ?\", uid) // invoices is a declared entity",
			"repo.List(ctx, filter) // the generated repository applies the scoping"),
	}, {
		ID: RuleEntityRouteByHand, Slug: "ai/entity-route-by-hand",
		Title: "Hand-written route where an entity serves its own", Severity: SeverityInfo,
		Summary: "A create, update or delete route is written by hand on a declared entity's own path: `/posts` or `/posts/{id}`, also under an `APIPrefix` or a path such as `/api/v1`. A deeper path such as `/posts/{id}/publish` and another parent such as `/users/{id}/posts` are not reported.",
		Why: "The entity already serves these verbs, with validation, hooks, owner and tenant scoping, events, OpenAPI " +
			"and MCP tools. The hand-written route has only what its author remembered, and a scoping rule added to " +
			"the entity later does not reach it.",
		Fix: "Leave the verb to auto-CRUD and move the custom part into a hook (`framework.OnBeforeCreate`), or declare a named operation in the entity's `Endpoints`. If the route has to stay, write why: `//gofastr:allow(GOFASTR2004) <why>`.",
		Doc: "entity-declarations",
		Examples: example("app.Entity(\"posts\", entity.EntityConfig{Exposure: &entity.ExposureConfig{CRUD: boolPtr(false)}})\nr.Post(\"/posts\", createPost)",
			"app.Entity(\"posts\", entity.EntityConfig{})\nframework.OnBeforeCreate[Post](app, \"posts\", fillSlug)"),
	}, {
		ID: RuleHandrolledComponent, Slug: "ai/handrolled-component",
		Title: "Markup written by hand where the kit has a component", Severity: SeverityInfo,
		Summary: "Go code builds a table, dialog, tab strip, menu, select, form or similar from `core-ui/html`, `render.Tag` or an HTML string, and `framework/ui` or the widget presets ship that component. Reported once per file and component.",
		Why: "The kit's component carries the keyboard handling, focus order, ARIA state, theme tokens, dark mode and " +
			"phone layout. Markup written by hand starts with none of them, and it stays as it was when the kit's version is fixed.",
		Fix: "Use the component the finding names. When it is close but not right, `framework/headless` has the same behaviour with no styling. Keep the markup only for something the kit does not have, and write why: `//gofastr:allow(GOFASTR2005) <why>`.",
		Doc: "ui-capability-map",
		Examples: example("_ = html.Table(html.TableConfig{}, rows...)",
			"_ = ui.DataTable(ui.DataTableConfig{}, items, columns...)"),
	}, {
		ID: RuleHandrolledScript, Slug: "ai/handrolled-script",
		Title: "Client JavaScript outside the runtime", Severity: SeverityInfo,
		Summary: "The app ships a `.js` file that no `registry.RegisterBehavior` call embeds. Minified files, `testdata`, test scripts and Node.js CLI scripts (`#!/usr/bin/env node`) are not reported.",
		Why: "The runtime already sends requests, swaps regions, polls and keeps signals from `data-cui-*` attributes. A " +
			"separate script does not know when a client navigation or an island swap replaces the markup it bound, so its " +
			"handlers go missing or run twice, and it loads on every page that links it.",
		Fix: "Use the `data-cui-*` attribute that does the job (`gofastr docs runtime-contract`). For behaviour the runtime does not have, embed the file and register it: `registry.RegisterBehavior(\"name\", js, registry.Markers(\"[data-x]\"))`.",
		Doc: "runtime-contract",
		Examples: example("// static/orders.js\ndocument.querySelector(\"#save\").addEventListener(\"click\", () => fetch(\"/orders\", {method: \"POST\"}))",
			"//go:embed orders.js\nvar ordersJS string\n\nvar _ = registry.RegisterBehavior(\"orders\", ordersJS, registry.Markers(\"[data-orders]\"))"),
	}, {
		ID: RuleHandrolledHTMLPage, Slug: "ai/handrolled-html-page",
		Title: "Hand-rolled HTML page bypassing Screens and Layout API", Severity: SeverityInfo,
		Summary: "An HTTP handler renders a full HTML document or parses `html/template` directly instead of registering a GoFastr Screen with `ui.Stack` and `framework/ui`.",
		Why:     "Raw HTML handlers and `html/template` pages bypass the GoFastr theme token graph, CSP nonces, client-side navigation router, dark mode, dev hot-swap, and UI auditor introspection.",
		Fix:     "Register the page as a GoFastr screen (`app.NewScreen`) composing `ui.Stack` and `framework/ui` components. Promote to blocking via `contracts.rules.GOFASTR2007: error`.",
		Doc:     "ui-capability-map",
		Examples: example(`w.Header().Set("Content-Type", "text/html")`+"\n"+`fmt.Fprint(w, "<!doctype html><html><body><h1>Orders</h1></body></html>")`,
			`_ = ui.PageHeader(ui.PageHeaderConfig{Title: "Orders"})`),
	}, {
		ID: RuleHandrolledAuth, Slug: "ai/handrolled-auth",
		Title: "Hand-rolled authentication or session cookies bypassing battery/auth", Severity: SeverityInfo,
		Summary: "Code imports a third-party JWT/session library (`golang-jwt`, `jwx`, `gorilla/sessions`), sets manual session/auth cookies via `http.SetCookie`, or mounts raw `/login` handlers without `battery/auth`.",
		Why:     "Hand-rolled session cookies and JWT validators routinely miss rotation, CSRF binding, constant-time token comparison, and GoFastr `dev_session` / `TestHarness` integration.",
		Fix:     "Wire `battery/auth` (`auth.New` + `auth.SessionMiddleware` or `auth.WithBFFPosture`) instead of managing sessions or tokens by hand. Promote to blocking via `contracts.rules.GOFASTR2008: error`.",
		Doc:     "auth",
		Examples: example(`http.SetCookie(w, &http.Cookie{Name: "session_id", Value: "tok", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})`,
			`app.Use(auth.SessionMiddleware(authMgr))`),
	}, {
		ID: RuleHandrolledMiddleware, Slug: "ai/handrolled-middleware",
		Title: "Hand-rolled cross-cutting HTTP middleware bypassing framework middleware", Severity: SeverityInfo,
		Summary: "Handlers manually write CORS headers (`Access-Control-Allow-Origin`), security headers (`X-Frame-Options`, `Content-Security-Policy`), or inline `recover()` blocks instead of mounting framework middleware via `app.Use(...)`.",
		Why:     "GoFastr's default middleware stack already installs panic recovery, security headers, CSP, and timeouts consistently across every route. Per-handler header writes drift and silently leave sibling routes unprotected.",
		Fix:     "Remove per-handler CORS/security-header/recovery boilerplate and configure cross-cutting policies once through `app.Use(...)` and GoFastr's framework middleware options.",
		Doc:     "overview",
		Examples: example(`w.Header().Set("Access-Control-Allow-Origin", "*")`+"\n"+`w.Header().Set("X-Frame-Options", "DENY")`,
			`app.Use(mw)`),
	}, {
		ID: RuleHandrolledUIPattern, Slug: "ai/handrolled-ui-pattern",
		Title: "Hand-rolled UI widget pattern where framework/ui ships a primitive", Severity: SeverityInfo,
		Summary: "Markup hand-builds a modal backdrop, filter toolbar, tab bar, pagination strip, or toast container with bespoke `class=` names instead of composing the matching `framework/ui` component.",
		Why:     "Bespoke modal/tab/filter/toast divs lack focus trapping, keyboard navigation, responsive breakpoints, and GoFastr token theming — and are the #1 source of layout regressions caught in `gofastr audit ui`.",
		Fix:     "Replace bespoke widget wrappers with `ui.FilterToolbar`, `ui.Tabs`, `ui.Pagination`, `ui.Notification`, `ui.ConfirmAction`, or `preset.Modal` (or `framework/headless` for custom visuals).",
		Doc:     "ui-capability-map",
		Examples: example(`_ = html.Div(html.DivConfig{Class: "modal-backdrop"})`,
			`_ = ui.FilterToolbar(ui.FilterToolbarConfig{})`),
	}, {
		ID: RuleHandrolledBackgroundJob, Slug: "ai/handrolled-background-job",
		Title: "Unmanaged background goroutine or ticker where battery/queue or framework/cron fits", Severity: SeverityInfo,
		Summary: "Application handler or service code spawns a fire-and-forget `go func()` or `time.NewTicker(...)` without using `battery/queue` or `framework/cron`.",
		Why:     "Bare goroutines spawned in request handlers silently drop work on deploys/crashes, bypass retries and dead-letter visibility, and can leak goroutines on shutdown.",
		Fix:     "Enqueue durable async work via `battery/queue` or schedule recurring work via `framework/cron`. Keep `//gofastr:allow(GOFASTR2011) <why>` only for genuinely ephemeral in-memory work.",
		Doc:     "overview",
		Examples: example(`go func() { sendReceipt(orderID) }()`,
			`_ = q.Enqueue(ctx, queue.Job{Type: "send_receipt", Payload: payload})`),
	}, {
		ID: RuleHandrolledSSE, Slug: "ai/handrolled-sse-endpoint",
		Title: "Hand-rolled text/event-stream SSE endpoint bypassing polling and /__gofastr/sse", Severity: SeverityInfo,
		Summary: "Application code sets `Content-Type: text/event-stream` manually instead of using passive polling (`data-cui-poll`) or GoFastr's shared `/__gofastr/sse` bus.",
		Why:     "Per-feature SSE endpoints hold open per-tab connections, break HTTP/1.1 browser connection budgets, and bypass GoFastr's graceful shutdown and single-bus fanout.",
		Fix:     "Use `data-cui-poll` for passive freshness, or push events onto the single `/__gofastr/sse` bus via `framework/live` / `framework/uihost`.",
		Doc:     "reactivity",
		Examples: example(`w.Header().Set("Content-Type", "text/event-stream")`,
			`// <div data-cui-poll="5s" data-cui-poll-src="/status"></div>`+"\n"+`_ = statusChannel.Notify(ctx, params)`),
	}, {
		ID: RuleHandrolledFileUpload, Slug: "ai/handrolled-file-upload",
		Title: "Raw multipart file upload written to local disk bypassing battery/storage", Severity: SeverityInfo,
		Summary: "Handler reads `r.FormFile` / `r.MultipartForm` and writes directly to local disk (`os.Create` / `os.WriteFile`) without `battery/storage` or `framework/file`.",
		Why:     "Direct local disk uploads skip MIME/size validation, path-traversal sanitization, signed download URLs, and break as soon as the app runs on ephemeral containers or multiple replicas.",
		Fix:     "Store uploads via `battery/storage` (or `framework/file` / `framework/imagefield`) so local dev and cloud object storage share one validated path.",
		Doc:     "overview",
		Examples: example(`f, hdr, _ := r.FormFile("avatar")`+"\n"+`_ = os.WriteFile(hdr.Filename, data, 0o644)`,
			`err := store.Save(ctx, key, f)`),
	}}
}

func seoRules() []Rule {
	return []Rule{
		{ID: RuleSEOTitle, Slug: "seo/missing-title", Title: "Missing or ambiguous page title", Severity: SeverityError,
			Summary: "Missing or ambiguous page title during the public page audit.", Why: "A title identifies the result in search and in browser tabs.", Fix: "Set one descriptive title with WithTitle or ScreenTitle.", Doc: "seo",
			Examples: example("<title></title>", "<title>Shipping prices</title>")},
		{ID: RuleSEODescription, Slug: "seo/missing-description", Title: "Missing page description", Severity: SeverityError,
			Summary: "No non-empty description was found in the rendered head.", Why: "A meaningful description helps searchers choose the right result.", Fix: "Supply one non-empty meta description with ScreenDescription or WithDescription.", Doc: "seo",
			Examples: example("<meta name=\"description\" content=\"\">", "<meta name=\"description\" content=\"Compare shipping rates.\">")},
		{ID: RuleSEOCanonical, Slug: "seo/missing-canonical", Title: "Missing or inconsistent canonical link", Severity: SeverityError,
			Summary: "Missing or inconsistent canonical link during the public page audit.", Why: "Conflicting URL signals can consolidate the page under the wrong search result.", Fix: "Set one absolute ScreenCanonical URL matching the public sitemap entry.", Doc: "seo",
			Examples: example("<link rel=\"canonical\" href=\"/\">", "<link rel=\"canonical\" href=\"https://example.com/pricing\">")},
		{ID: RuleSEOSitemap, Slug: "seo/missing-sitemap", Title: "Public page missing from a valid sitemap", Severity: SeverityError,
			Summary: "Public page missing from a valid sitemap during the public page audit.", Why: "Crawlers cannot rely on an invalid or incomplete public URL inventory.", Fix: "Configure WithSitemap with the public origin and enumerate dynamic pages via StaticPaths.", Doc: "seo",
			Examples: example("<urlset/>", "<urlset><url><loc>https://example.com/pricing</loc></url></urlset>")},
		{ID: RuleSEORobots, Slug: "seo/missing-robots", Title: "Missing or invalid robots.txt", Severity: SeverityError,
			Summary: "Missing or invalid robots.txt during the public page audit.", Why: "Crawlers need a readable crawl policy consistent with the published sitemap.", Fix: "Serve robots.txt with WithRobots and check any Sitemap directive.", Doc: "seo",
			Examples: example("<html>Missing</html>", "User-agent: *\nAllow: /")},
		{ID: RuleSEOIndexing, Slug: "seo/indexing-conflict", Title: "Conflicting indexing directives", Severity: SeverityError,
			Summary: "Conflicting indexing directives during the public page audit.", Why: "A sitemap entry marked noindex or blocked by robots.txt sends conflicting signals.", Fix: "Remove the crawl block or noindex directive, or exclude this page from the sitemap.", Doc: "seo",
			Examples: example("<meta name=\"robots\" content=\"noindex\">", "<meta name=\"robots\" content=\"index\">")},
		{ID: RuleSEOUnreachable, Slug: "seo/unreachable", Title: "Public URL could not be audited", Severity: SeverityError,
			Summary: "Public URL could not be audited during the public page audit.", Why: "A redirect, failed request or private page cannot prove that a public URL works.", Fix: "Serve the advertised HTML page directly to anonymous visitors or correct its public URL.", Doc: "seo",
			Examples: example("HTTP 403", "HTTP 200 text/html")},
		{ID: RuleSEOLCP, Slug: "seo/slow-lcp", Title: "Largest Contentful Paint exceeds the public page budget", Severity: SeverityError,
			Summary: "Chrome measured LCP above 2500 ms or could not record the largest paint.", Why: "Visitors wait to see the main image or text even after the page starts to load.", Fix: "Render the main content early, prioritize its image and avoid lazy-loading the hero.", Doc: "seo",
			Examples: example("LCP 3200 ms", "LCP 2200 ms")},
		{ID: RuleSEOCLS, Slug: "seo/high-cls", Title: "Cumulative Layout Shift exceeds the public page budget", Severity: SeverityError,
			Summary: "Chrome measured CLS above 0.1 or could not observe layout shifts.", Why: "A jumping page can move a button under a visitor's pointer and cause unintended actions.", Fix: "Reserve image and embed dimensions and keep space for asynchronously loaded content.", Doc: "seo",
			Examples: example("CLS 0.18", "CLS 0.05")},
		{ID: RuleSEOINP, Slug: "seo/slow-inp", Title: "Interaction to Next Paint exceeds the public page budget", Severity: SeverityError,
			Summary: "A lab keyboard interaction took over 200 ms to paint or had no Event Timing sample.", Why: "Long main-thread tasks can make navigation appear frozen after keyboard input.", Fix: "Shorten event handlers, split long tasks and defer nonessential rendering until after the next paint.", Doc: "seo",
			Examples: example("INP sample 280 ms", "INP sample 120 ms")},
		{ID: RuleSEOCoverage, Slug: "seo/audit-required", Title: "Public pages need a current browser audit", Severity: SeverityInfo,
			Summary: "The browser audit is missing or no longer matches the source tree.", Why: "Source alone cannot prove what a search crawler can read on a deployed page.", Fix: "Run gofastr verify from the app directory. Set GOFASTR_SEO_URL to select a running server.", Doc: "seo",
			Examples: example("No browser audit", "gofastr verify")},
	}
}

func qualityRules() []Rule {
	return []Rule{{
		ID: RuleCognitiveComplexity, Slug: "quality/cognitive-complexity",
		Title: "Function exceeds the cognitive complexity budget", Severity: SeverityError,
		Summary: "A Go function scores above `contracts.complexity.max` (default 15).",
		Why: "Deeply nested branches, loops, and mixed boolean chains force readers to hold " +
			"many conditions in working memory at once, which makes bugs harder to spot and " +
			"changes riskier to review.",
		Fix: "Flatten nesting with early returns and extract cohesive helpers that each do one " +
			"job. Tune `contracts.complexity.max` (or `include_tests: false`, or `0` to disable) " +
			"in `gofastr.settings.yml`, or pass `--no-complexity`.",
		Doc: "contracts",
		Examples: example(
			`func process(items []int, flag bool) int {
	total := 0
	for _, x := range items {
		if x > 0 {
			if flag {
				for i := 0; i < x; i++ {
					if i%2 == 0 {
						if i > 10 {
							total += i
						}
					}
				}
			}
		}
	}
	return total
}`,
			`func process(items []int, flag bool) int {
	if !flag {
		return 0
	}
	total := 0
	for _, x := range items {
		total += sumEvenAboveTen(x)
	}
	return total
}`),
	}, {
		ID: RuleDuplicateCode, Slug: "quality/duplicate-code",
		Title: "Duplicate Go code block exceeds the token threshold", Severity: SeverityError,
		Summary: "Two or more Go code blocks share the same AST structure across at least `contracts.duplication.tokens` nodes (default 80).",
		Why: "Copied logic drifts over time: a bug fix or security check applied to one copy " +
			"silently misses the other.",
		Fix: "Extract the shared logic by composition into a single helper function or type. " +
			"If two sites genuinely cannot share code, waive with `//gofastr:allow(GOFASTR2202) <reason>`, " +
			"tune `contracts.duplication.tokens` (or `include_tests: false`, or `0` to disable) in " +
			"`gofastr.settings.yml`, or pass `--no-dupl`.",
		Doc: "contracts",
		Examples: example(
			`// orders.go and invoices.go repeat the same 20-line validation & normalization block
func validateOrder(in OrderInput) error { /* ... 80+ AST tokens ... */ }
func validateInvoice(in InvoiceInput) error { /* ... same 80+ AST tokens ... */ }`,
			`// shared helper called by both sites
func validateLineItems(items []LineItem) error { /* ... one implementation ... */ }`),
	}, {
		ID: RuleConflictMarker, Slug: "quality/conflict-marker",
		Title: "Unresolved Git merge conflict marker left in source", Severity: SeverityError,
		Summary: "A project source, config, script, or documentation file contains an unresolved `<<<<<<< `, `=======`, or `>>>>>>> ` conflict marker.",
		Why: "Conflict markers left behind after a rebase or merge break builds, corrupt configs and templates, " +
			"and can silently ship broken HTML or YAML to production.",
		Fix: "Resolve the merge conflict cleanly, remove all conflict markers, and re-run `git diff --check`. To waive an intentional fixture in a non-Go file (such as Markdown or YAML), configure `contracts.rules` or a `contracts.allow` entry with a `file` selector in `gofastr.settings.yml`.",
		Doc: "contracts",
		Examples: example("<<<<<<< HEAD\nconst mode = \"a\"\n=======\nconst mode = \"b\"\n>>>>>>> main",
			"const mode = \"b\""),
	}, {
		ID: RuleProcessArtifactMarkdown, Slug: "quality/process-artifact-markdown",
		Title: "All-caps process artifact markdown committed in repository", Severity: SeverityError,
		Summary: "An all-caps Markdown file whose name contains `AUDIT`, `FINDINGS`, `NOTES`, `JOURNAL`, `HANDOFF`, `LEDGER`, or `FRAMEWORK-FEEDBACK` lives in the repository.",
		Why: "Session ledgers, audit dumps, and handoff notes go stale immediately, pollute search results, " +
			"and confuse future agents into following outdated instructions instead of living code and rules.",
		Fix: "Delete the scratch Markdown file and move lasting rules into `primitives/` (or commit rationale in Git history and regression tests). To waive a kept Markdown file, configure `contracts.rules` or a `contracts.allow` entry with a `file` selector in `gofastr.settings.yml`.",
		Doc: "contracts",
		Examples: example("// file: AUDIT_FINDINGS.md",
			"// lasting invariant recorded in primitives/app/primitive.yml"),
	}, {
		ID: RuleTestFileSprawl, Slug: "quality/test-file-sprawl",
		Title: "Ad-hoc phase, wave, round, or hotfix test file sprawl", Severity: SeverityError,
		Summary: "A `*_test.go` filename matches an ad-hoc sprint or fix prefix (`review_phase*`, `phaseN*`, `waveN*`, `roundN*`, `hotfix*`, `bugfix*`).",
		Why: "Spawning a new test file per review round or bug fix scatters coverage across dozens of tiny files, " +
			"duplicates fixtures and helpers, and makes suites slower to navigate and maintain.",
		Fix: "Append table-driven tests to the package's existing domain `*_test.go` suite and delete the ad-hoc file.",
		Doc: "contracts",
		Examples: example("// file: review_phase2_fixes_test.go",
			"// append cases to handler_test.go"),
	}, {
		ID: RuleLocalPathLeak, Slug: "quality/local-path-leak",
		Title: "Hardcoded developer machine path or AI harness footer in source", Severity: SeverityError,
		Summary: "A non-test source, script, config, or doc file embeds a hardcoded `/Users/<name>/` or `C:\\Users\\<name>\\` machine path or an AI harness attribution footer.",
		Why: "Machine-specific paths fail on every other developer's workstation and in containers, and leaked " +
			"harness footers add noise that does not belong in application source or user-facing documentation.",
		Fix: "Use relative paths, environment variables, or `os.UserHomeDir()` / `os.UserConfigDir()` instead of hardcoded home paths, and remove harness footers (or waive fixtures with `//gofastr:allow(GOFASTR2206) <reason>`).",
		Doc: "contracts",
		Examples: example(`const cfgPath = "/Users/dom/code/app/config.json"`, //gofastr:allow(GOFASTR2206) catalog bad-example fixture
			`const cfgPath = "config.json"`),
	}}
}
