package analyzers

import (
	"fmt"
	"go/ast"
	"go/token"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

func init() {
	contracts.Register(&contracts.Analyzer{
		Name: "choices",
		Doc:  "Choices worth a reason: the framework's own way passed over, or one of its protections turned off.",
		Rules: []string{
			contracts.RuleForeignRouter,
			contracts.RuleSafeDefaultOff,
			contracts.RuleEntityRouteByHand,
			contracts.RuleHandrolledComponent,
			contracts.RuleHandrolledScript,
		},
		Run: runChoices,
	})
}

func runChoices(p *contracts.Pass) ([]contracts.Diagnostic, error) {
	out := entityRoutesByHand(p)
	appUsesFramework := usesFramework(p)
	for _, f := range p.AppFiles() {
		if frameworkSource(p, f.Rel) {
			continue
		}
		file, ok := p.AST(f.Rel)
		if !ok {
			continue
		}
		if appUsesFramework {
			out = append(out, foreignRouters(p, f.Rel, file)...)
		}
		out = append(out, safeDefaultsOff(p, f.Rel, file)...)
		out = append(out, handrolledComponents(p, f.Rel, file)...)
	}
	return append(out, handrolledScripts(p)...), nil
}

// frameworkSource reports a file of the framework's own module, whose
// packages are what the choice rules tell an app to use. Its examples are apps.
func frameworkSource(p *contracts.Pass, rel string) bool {
	return p.ModulePath == frameworkModule && !strings.HasPrefix(rel, "examples/")
}

const frameworkModule = "github.com/DonaldMurillo/gofastr"

func usesFramework(p *contracts.Pass) bool {
	return p.Memo("analyzers.usesframework", func() any {
		for _, f := range p.AppFiles() {
			if file, ok := p.AST(f.Rel); ok && importsAny(file, "gofastr/framework") {
				return true
			}
		}
		return false
	}).(bool)
}

func entityRoutesByHand(p *contracts.Pass) []contracts.Diagnostic {
	type match struct {
		entity EntityInfo
		first  Route
		verbs  map[string]bool
	}
	byPath := map[string]EntityInfo{}
	for _, e := range Entities(p) {
		for _, name := range []string{strings.ToLower(e.Name), strings.ToLower(e.Table)} {
			if name != "" {
				byPath[name] = e
			}
		}
	}
	if len(byPath) == 0 {
		return nil
	}
	found := map[string]*match{}
	var order []string
	for _, r := range Routes(p).Routes {
		verb := strings.ToUpper(r.Method)
		if r.Screen || !mutatingMethods[verb] || frameworkSource(p, r.File) {
			continue
		}
		collection := collectionPath(r.Pattern)
		if collection == "" || strings.Count(strings.Trim(r.Pattern, "/"), "/")-strings.Count(strings.Trim(collection, "/"), "/") > 1 {
			continue
		}
		e, ok := byPath[strings.ToLower(path.Base(collection))]
		if !ok {
			continue
		}
		m := found[e.Name]
		if m == nil {
			m = &match{entity: e, first: r, verbs: map[string]bool{}}
			found[e.Name] = m
			order = append(order, e.Name)
		}
		m.verbs[verb] = true
	}
	var out []contracts.Diagnostic
	for _, name := range order {
		m := found[name]
		verbs := make([]string, 0, len(m.verbs))
		for v := range m.verbs {
			verbs = append(verbs, v)
		}
		sort.Strings(verbs)
		state, crud := "which serves them already", "on"
		switch {
		case m.entity.CRUDDisabled:
			state, crud = "whose CRUD is turned off", "off"
		case m.entity.CRUDUnread:
			state, crud = "which can serve them itself", "unread"
		}
		d := diag(p, contracts.RuleEntityRouteByHand, m.first.File, m.first.Pos, fmt.Sprintf(
			"%s on %s is written by hand for entity %q, %s", strings.Join(verbs, "/"), collectionPath(m.first.Pattern), name, state))
		d.Evidence = map[string]string{
			"entity": name, "methods": strings.Join(verbs, ","), "crud": crud,
			"declared": fmt.Sprintf("%s:%d", m.entity.File, m.entity.Line),
		}
		out = append(out, d)
	}
	return out
}

var foreignRouterImports = []string{
	"github.com/go-chi/chi", "github.com/gin-gonic/gin", "github.com/labstack/echo",
	"github.com/gorilla/mux", "github.com/gofiber/fiber", "github.com/julienschmidt/httprouter",
}

func foreignRouters(p *contracts.Pass, rel string, file *ast.File) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	report := func(pos token.Pos, router, msg string) {
		d := diag(p, contracts.RuleForeignRouter, rel, pos, msg)
		d.Evidence = map[string]string{"router": router}
		out = append(out, d)
	}
	for _, imp := range file.Imports {
		target, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		for _, known := range foreignRouterImports {
			if target == known || strings.HasPrefix(target, known+"/") {
				report(imp.Pos(), known, fmt.Sprintf("this file routes with %s beside the app's own router", known))
			}
		}
	}
	aliases := importAliases(file)
	ast.Inspect(file, func(n ast.Node) bool {
		if call, ok := qualifiedCall(n, aliases, "net/http", "NewServeMux"); ok {
			report(call.Pos(), "http.ServeMux", "http.NewServeMux builds a second router: its routes skip the app's middleware and access checks")
		}
		for _, fn := range []string{"Handle", "HandleFunc"} {
			call, ok := qualifiedCall(n, aliases, "net/http", fn)
			if !ok || len(call.Args) != 2 {
				continue
			}
			report(call.Pos(), "http.DefaultServeMux", fmt.Sprintf("http.%s registers on net/http's default mux, not on the app's router", fn))
		}
		return true
	})
	return out
}

type safeDefault struct {
	pkg  string
	name string
	off  string
}

var safeDefaultCalls = []safeDefault{
	{"framework", "WithoutDefaultMiddleware", "the default middleware chain (panic recovery, security headers, request timeout) is not installed"},
	{"framework", "WithPublicOpenAPI", "/openapi.json and /api/docs/ answer without a session"},
	{"battery/auth", "WithCSRFSkipPaths", "these paths accept a form post with no CSRF token"},
	{"battery/semantic", "WithInsecureDisabledAuth", "the search endpoints answer without authentication"},
	{"battery/webhook", "WithSQLAllowPlaintext", "webhook secrets are stored unencrypted"},
	{"framework/owner", "AllowCrossOwner", "the query sees every owner's rows"},
	{"framework/tenant", "AllowCrossTenant", "the query sees every tenant's rows"},
}

var safeDefaultFields = []safeDefault{
	{"framework", "PublicOpenAPI", "/openapi.json and /api/docs/ answer without a session"},
	{"framework", "DebugEndpoints", "the /.debug/ endpoints are mounted"},
	{"framework", "DisableRequestTimeout", "a request can run forever"},
	{"framework", "AllowPrivatePush", "A2A push notifications may call internal hosts"},
	{"battery/auth", "AllowInMemoryStores", "sessions and 2FA state live in one process and are lost on restart"},
	{"battery/auth", "DevMode", "auth runs with its development settings, such as cookies with no Secure flag"},
	{"battery/auth", "DisablePKCE", "the OAuth sign-in runs without PKCE"},
	{"battery/setup", "DisableToken", "anyone who reaches the setup page first can finish setup"},
	{"battery/setup", "TrustAnyForwardedHTTPS", "X-Forwarded-Proto is believed from any client"},
	{"battery/log", "TrustForwardedFor", "the logged client IP is whatever the client sends"},
	{"battery/log", "AllowMCPMutation", "an MCP client can change the log level"},
	{"battery/email", "AllowCleartext", "mail, with any links in it, may travel unencrypted"},
	{"battery/webhook", "AllowPrivateNetworks", "webhooks may call internal hosts"},
	{"battery/webhook", "AllowPlaintextAuth", "webhook credentials may be sent over http://"},
	{"battery/webhook/webhookapi", "AllowHTTP", "users may register http:// webhook URLs"},
	{"battery/webhook/webhookapi", "SkipReauthorization", "a suspended user's webhooks keep receiving"},
	{"battery/service", "InsecureTokenInURL", "a sign-in token is printed in a URL"},
}

func safeDefaultsOff(p *contracts.Pass, rel string, file *ast.File) []contracts.Diagnostic {
	aliases := importAliases(file)
	var out []contracts.Diagnostic
	report := func(pos token.Pos, s safeDefault) {
		d := diag(p, contracts.RuleSafeDefaultOff, rel, pos, fmt.Sprintf("%s: %s", s.name, s.off))
		d.Evidence = map[string]string{"option": s.name, "package": s.pkg}
		out = append(out, d)
	}
	var fields []safeDefault
	for _, s := range safeDefaultFields {
		if importsAny(file, "gofastr/"+s.pkg) {
			fields = append(fields, s)
		}
	}
	setTrue := func(pos token.Pos, name string, value ast.Expr) {
		if !isTrue(unparen(value)) {
			return
		}
		if i := slices.IndexFunc(fields, func(s safeDefault) bool { return s.name == name }); i >= 0 {
			report(pos, fields[i])
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.CallExpr:
			for _, s := range safeDefaultCalls {
				if _, ok := qualifiedCall(v, aliases, "gofastr/"+s.pkg, s.name); ok {
					report(v.Pos(), s)
				}
			}
		case *ast.KeyValueExpr:
			if key, ok := v.Key.(*ast.Ident); ok {
				setTrue(v.Pos(), key.Name, v.Value)
			}
		case *ast.AssignStmt:
			if len(v.Lhs) != len(v.Rhs) {
				return true
			}
			for i, lhs := range v.Lhs {
				if sel, ok := lhs.(*ast.SelectorExpr); ok {
					setTrue(v.Pos(), sel.Sel.Name, v.Rhs[i])
				}
			}
		}
		return true
	})
	return out
}

var kitElements = map[string]string{
	"table": "ui.DataTable", "dialog": "preset.Modal or ui.ConfirmAction", "details": "ui.Collapsible",
	"select": "ui.Select", "form": "ui.Form", "button": "ui.Button", "progress": "ui.Progress",
}

var kitRoles = map[string]string{
	"dialog": "preset.Modal or ui.ConfirmAction", "alertdialog": "ui.ConfirmAction", "tablist": "ui.Tabs",
	"menu": "ui.Dropdown or ui.Menu", "tooltip": "ui.Tooltip", "combobox": "ui.Combobox", "switch": "ui.Switch",
	"progressbar": "ui.Progress", "slider": "ui.Slider", "tree": "ui.Tree",
}

var (
	reKitElement = regexp.MustCompile(`<(table|dialog|details|select|form|button|progress)(?:\s[^<>]*)?>`)
	reKitRole    = regexp.MustCompile(`\brole=["'](\w+)["']`)
)

func handrolledComponents(p *contracts.Pass, rel string, file *ast.File) []contracts.Diagnostic {
	if hasPrefixAny(rel, designSystemPrefixes) || importsAny(file, "battery/email") {
		return nil
	}
	if !importsAny(file, "core-ui/html", "core/render", "framework/ui", "core-ui/app", "core-ui/component") {
		return nil
	}
	type use struct {
		pos  token.Pos
		what string
		n    int
	}
	uses := map[string]*use{}
	var order []string
	note := func(pos token.Pos, what, component string) {
		if component == "" {
			return
		}
		u := uses[component]
		if u == nil {
			u = &use{pos: pos, what: what}
			uses[component] = u
			order = append(order, component)
		}
		u.n++
	}
	aliases := importAliases(file)
	ast.Inspect(file, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.CallExpr:
			for tag := range kitElements {
				name := strings.ToUpper(tag[:1]) + tag[1:]
				if _, ok := qualifiedCall(v, aliases, "core-ui/html", name); ok {
					note(v.Pos(), "html."+name, kitElements[tag])
				}
			}
			for _, fn := range []string{"Tag", "TagNode"} {
				if call, ok := qualifiedCall(v, aliases, "core/render", fn); ok && len(call.Args) > 0 {
					if tag, isLit := stringLit(call.Args[0]); isLit {
						note(v.Pos(), fmt.Sprintf("render.%s(%q)", fn, tag), kitElements[strings.ToLower(tag)])
					}
				}
			}
		case *ast.KeyValueExpr:
			key, isLit := stringLit(v.Key)
			if id, ok := v.Key.(*ast.Ident); ok {
				key, isLit = id.Name, true
			}
			if role, ok := stringLit(v.Value); ok && isLit && strings.EqualFold(key, "role") {
				note(v.Pos(), fmt.Sprintf("role=%q", role), kitRoles[role])
			}
		case *ast.BasicLit:
			text, ok := stringLit(v)
			// Prose that quotes a tag is documentation; markup opens with one.
			if !ok || !strings.HasPrefix(strings.TrimSpace(text), "<") {
				return true
			}
			for _, m := range reKitElement.FindAllStringSubmatch(text, -1) {
				note(v.Pos(), "<"+m[1]+">", kitElements[m[1]])
			}
			for _, m := range reKitRole.FindAllStringSubmatch(text, -1) {
				note(v.Pos(), fmt.Sprintf("role=%q", m[1]), kitRoles[m[1]])
			}
		}
		return true
	})
	var out []contracts.Diagnostic
	for _, component := range order {
		u := uses[component]
		msg := fmt.Sprintf("%s is built by hand: the kit has %s", u.what, component)
		if u.n > 1 {
			msg = fmt.Sprintf("%s is built by hand, %d times in this file: the kit has %s", u.what, u.n, component)
		}
		d := diag(p, contracts.RuleHandrolledComponent, rel, u.pos, msg)
		d.Evidence = map[string]string{"component": component, "markup": u.what, "count": strconv.Itoa(u.n)}
		out = append(out, d)
	}
	return out
}

var scriptJobs = []struct {
	pattern *regexp.Regexp
	job     string
	instead string
}{
	{regexp.MustCompile(`\bfetch\s*\(|\bXMLHttpRequest\b`), "sends its own requests", "data-cui-rpc"},
	{regexp.MustCompile(`\bsetInterval\s*\(`), "polls", "data-cui-poll"},
	{regexp.MustCompile(`\.(?:innerHTML|outerHTML)\s*=|\bdocument\.createElement\s*\(|\.insertAdjacentHTML\s*\(`), "builds markup", "an island"},
	{regexp.MustCompile(`\bhistory\.(?:push|replace)State\s*\(`), "changes the URL", "the client router"},
	{regexp.MustCompile(`\b(?:local|session)Storage\b`), "stores state in the browser", "the signal store"},
}

// registeredScripts holds the .js files a go:embed directive brings into a
// Go file that calls registry.RegisterBehavior, by path from the pass root.
func registeredScripts(p *contracts.Pass) map[string]bool {
	return p.Memo("analyzers.registeredscripts", func() any {
		out := map[string]bool{}
		for _, f := range p.AppFiles() {
			file, ok := p.AST(f.Rel)
			if !ok || !callsRegisterBehavior(file) {
				continue
			}
			for _, group := range file.Comments {
				for _, c := range group.List {
					args, isEmbed := strings.CutPrefix(c.Text, "//go:embed ")
					if !isEmbed {
						continue
					}
					for _, name := range strings.Fields(args) {
						out[path.Join(path.Dir(f.Rel), strings.Trim(name, "\"`"))] = true
					}
				}
			}
		}
		return out
	}).(map[string]bool)
}

func callsRegisterBehavior(file *ast.File) bool {
	found := false
	aliases := importAliases(file)
	ast.Inspect(file, func(n ast.Node) bool {
		if _, ok := qualifiedCall(n, aliases, "core-ui/registry", "RegisterBehavior"); ok {
			found = true
		}
		return !found
	})
	return found
}

// appScripts returns the app's own JavaScript: no minified file, test
// script, fixture or source of the framework itself.
func appScripts(p *contracts.Pass) []contracts.SourceFile {
	var out []contracts.SourceFile
	for _, f := range p.ScriptFiles() {
		base := path.Base(f.Rel)
		if frameworkSource(p, f.Rel) || slices.Contains(strings.Split(f.Rel, "/"), "testdata") ||
			strings.Contains(base, ".test.") || strings.Contains(base, ".spec.") || strings.Contains(base, ".config.") {
			continue
		}
		out = append(out, f)
	}
	return out
}

func handrolledScripts(p *contracts.Pass) []contracts.Diagnostic {
	registered := registeredScripts(p)
	var out []contracts.Diagnostic
	for _, f := range appScripts(p) {
		if registered[f.Rel] {
			continue
		}
		body, ok := p.Source(f.Rel)
		if !ok || strings.TrimSpace(string(body)) == "" {
			continue
		}
		code := stripScriptComments(string(body))
		var jobs, instead []string
		for _, j := range scriptJobs {
			if j.pattern.MatchString(code) {
				jobs = append(jobs, j.job)
				instead = append(instead, j.instead)
			}
		}
		lines := lineCount(body)
		msg := fmt.Sprintf("%s is %d lines of JavaScript the runtime does not manage", path.Base(f.Rel), lines)
		if len(jobs) > 0 {
			msg += fmt.Sprintf("; it %s, which %s can do", listed(jobs), listed(instead))
		}
		out = append(out, contracts.Diagnostic{
			RuleID: contracts.RuleHandrolledScript, File: f.Rel, Line: 1, Message: msg,
			Evidence: map[string]string{"lines": strconv.Itoa(lines), "instead": strings.Join(instead, ", ")},
		})
	}
	return out
}

func listed(items []string) string {
	last := len(items) - 1
	if last < 1 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:last], ", ") + " and " + items[last]
}
