package analyzers

import (
	"fmt"
	"go/ast"
	"go/token"
	"maps"
	"path"
	"regexp"
	"slices"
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

// handWritten is the write routes one entity has beside its own.
type handWritten struct {
	entity EntityInfo
	first  Route
	verbs  map[string]bool
}

func entityRoutesByHand(p *contracts.Pass) []contracts.Diagnostic {
	byPath := entitiesByPath(p)
	if len(byPath) == 0 {
		return nil
	}
	mounts := apiPrefixes(p)
	found := map[string]*handWritten{}
	var order []*handWritten
	for _, r := range Routes(p).Routes {
		verb := strings.ToUpper(r.Method)
		if r.Screen || !mutatingMethods[verb] || frameworkSource(p, r.File) {
			continue
		}
		e, ok := byPath[mounts.recordPath(r.Pattern)]
		if !ok {
			continue
		}
		m := found[e.Name]
		if m == nil {
			m = &handWritten{entity: e, first: r, verbs: map[string]bool{}}
			found[e.Name] = m
			order = append(order, m)
		}
		m.verbs[verb] = true
	}
	var out []contracts.Diagnostic
	for _, m := range order {
		out = append(out, m.diagnostic(p))
	}
	return out
}

func entitiesByPath(p *contracts.Pass) map[string]EntityInfo {
	byPath := map[string]EntityInfo{}
	for _, e := range Entities(p) {
		byPath[strings.ToLower(e.Name)] = e
		if e.Table != "" {
			byPath[strings.ToLower(e.Table)] = e
		}
	}
	delete(byPath, "")
	return byPath
}

// mountPrefixes are the APIPrefix values the app sets, as "/api".
type mountPrefixes map[string]bool

func apiPrefixes(p *contracts.Pass) mountPrefixes {
	out := mountPrefixes{"/": true}
	add := func(value ast.Expr) {
		if s, ok := stringLit(value); ok {
			out["/"+strings.ToLower(strings.Trim(s, "/"))] = true
		}
	}
	for _, f := range p.AppFiles() {
		file, ok := p.AST(f.Rel)
		if !ok {
			continue
		}
		aliases := importAliases(file)
		ast.Inspect(file, func(n ast.Node) bool {
			if call, ok := qualifiedCall(n, aliases, "gofastr/framework", "WithAPIPrefix"); ok && len(call.Args) == 1 {
				add(call.Args[0])
			}
			if kv, ok := n.(*ast.KeyValueExpr); ok && isIdentNamed(kv.Key, "APIPrefix") {
				add(kv.Value)
			}
			return true
		})
	}
	return out
}

func isIdentNamed(e ast.Expr, name string) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == name
}

var reAPIPath = regexp.MustCompile(`^(/(api|v\d+))+$`)

// recordPath returns the lower-case collection segment of a pattern an
// entity could serve: the segment and at most one parameter, under nothing,
// an APIPrefix, or a path such as /api/v1. It returns "" for any other.
func (m mountPrefixes) recordPath(pattern string) string {
	collection := strings.ToLower(collectionPath(pattern))
	if collection == "" || strings.Count(strings.Trim(pattern, "/"), "/")-strings.Count(strings.Trim(collection, "/"), "/") > 1 {
		return ""
	}
	if under := path.Dir(collection); !m[under] && !reAPIPath.MatchString(under) {
		return ""
	}
	return path.Base(collection)
}

func (m *handWritten) diagnostic(p *contracts.Pass) contracts.Diagnostic {
	verbs := slices.Sorted(maps.Keys(m.verbs))
	state, crud := "which serves them already", "on"
	switch {
	case m.entity.CRUDDisabled:
		state, crud = "whose CRUD is turned off", "off"
	case m.entity.CRUDUnread:
		state, crud = "which can serve them itself", "unread"
	}
	d := diag(p, contracts.RuleEntityRouteByHand, m.first.File, m.first.Pos, fmt.Sprintf(
		"%s on %s is written by hand for entity %q, %s", strings.Join(verbs, "/"), collectionPath(m.first.Pattern), m.entity.Name, state))
	d.Evidence = map[string]string{
		"entity": m.entity.Name, "methods": strings.Join(verbs, ","), "crud": crud,
		"declared": fmt.Sprintf("%s:%d", m.entity.File, m.entity.Line),
	}
	return d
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
		if known := foreignRouterImport(imp); known != "" {
			report(imp.Pos(), known, fmt.Sprintf("this file routes with %s beside the app's own router", known))
		}
	}
	aliases := importAliases(file)
	ast.Inspect(file, func(n ast.Node) bool {
		if call, ok := qualifiedCall(n, aliases, "net/http", "NewServeMux"); ok {
			report(call.Pos(), "http.ServeMux", "http.NewServeMux builds a second router: its routes skip the app's middleware and access checks")
		}
		for _, fn := range []string{"Handle", "HandleFunc"} {
			if call, ok := qualifiedCall(n, aliases, "net/http", fn); ok && len(call.Args) == 2 {
				report(call.Pos(), "http.DefaultServeMux", fmt.Sprintf("http.%s registers on net/http's default mux, not on the app's router", fn))
			}
		}
		return true
	})
	return out
}

func foreignRouterImport(imp *ast.ImportSpec) string {
	target, err := strconv.Unquote(imp.Path.Value)
	if err != nil {
		return ""
	}
	for _, known := range foreignRouterImports {
		if target == known || strings.HasPrefix(target, known+"/") {
			return known
		}
	}
	return ""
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

// safeDefaultMethods are found by name in a file that imports the package.
var safeDefaultMethods = []safeDefault{
	{"battery/semantic", "WithInsecureNoAuth", "the search endpoints answer without authentication"},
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
	scan := safeDefaultScan{file: file, aliases: importAliases(file)}
	imported := func(options []safeDefault) []safeDefault {
		return slices.DeleteFunc(slices.Clone(options), func(s safeDefault) bool { return !importsAny(file, "gofastr/"+s.pkg) })
	}
	scan.fields, scan.methods = imported(safeDefaultFields), imported(safeDefaultMethods)
	var out []contracts.Diagnostic
	ast.Inspect(file, func(n ast.Node) bool {
		for _, s := range scan.off(n) {
			d := diag(p, contracts.RuleSafeDefaultOff, rel, s.pos, fmt.Sprintf("%s: %s", s.name, s.off))
			d.Evidence = map[string]string{"option": s.name, "package": s.pkg}
			out = append(out, d)
		}
		return true
	})
	return out
}

type safeDefaultScan struct {
	file    *ast.File
	aliases map[string]string
	// fields and methods are the options of the packages the file imports.
	fields, methods []safeDefault
}

type turnedOff struct {
	safeDefault
	pos token.Pos
}

// off returns the protections n itself turns off.
func (s safeDefaultScan) off(n ast.Node) []turnedOff {
	switch v := n.(type) {
	case *ast.CallExpr:
		return s.called(v)
	case *ast.CompositeLit:
		return s.literal(v)
	case *ast.AssignStmt:
		return s.assigned(v)
	}
	return nil
}

func (s safeDefaultScan) called(call *ast.CallExpr) []turnedOff {
	var out []turnedOff
	for _, d := range safeDefaultCalls {
		if _, ok := qualifiedCall(call, s.aliases, "gofastr/"+d.pkg, d.name); ok {
			out = append(out, turnedOff{d, call.Pos()})
		}
	}
	_, method, _, _ := selectorCall(call)
	for _, d := range s.methods {
		if d.name == method {
			out = append(out, turnedOff{d, call.Pos()})
		}
	}
	return out
}

func (s safeDefaultScan) literal(lit *ast.CompositeLit) []turnedOff {
	var out []turnedOff
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if key, ok := kv.Key.(*ast.Ident); ok {
			out = append(out, s.setTrue(lit.Type, key.Name, kv.Value, kv.Pos())...)
		}
	}
	return out
}

func (s safeDefaultScan) assigned(v *ast.AssignStmt) []turnedOff {
	if len(v.Lhs) != len(v.Rhs) {
		return nil
	}
	var out []turnedOff
	for i, lhs := range v.Lhs {
		if sel, ok := lhs.(*ast.SelectorExpr); ok {
			out = append(out, s.setTrue(s.boundTo(sel.X), sel.Sel.Name, v.Rhs[i], v.Pos())...)
		}
	}
	return out
}

// setTrue takes the expression that names the option's type, nil when the
// source does not show it.
func (s safeDefaultScan) setTrue(typ ast.Expr, name string, value ast.Expr, pos token.Pos) []turnedOff {
	i := slices.IndexFunc(s.fields, func(d safeDefault) bool { return d.name == name })
	if i < 0 || !isTrue(unparen(value)) || typ != nil && s.packageOf(typ) != frameworkModule+"/"+s.fields[i].pkg {
		return nil
	}
	return []turnedOff{{s.fields[i], pos}}
}

// packageOf returns the import path a type is qualified with, "" for a type
// of the file's own package.
func (s safeDefaultScan) packageOf(typ ast.Expr) string {
	if star, ok := typ.(*ast.StarExpr); ok {
		return s.packageOf(star.X)
	}
	if sel, ok := typ.(*ast.SelectorExpr); ok {
		if pkg, ok := sel.X.(*ast.Ident); ok {
			return s.aliases[pkg.Name]
		}
	}
	return ""
}

// typeOf returns the type a value shows: a literal's own, or for a call to
// another package the function, which that package's types come from.
func (s safeDefaultScan) typeOf(value ast.Expr) ast.Expr {
	if lit := compositeOf(value); lit != nil {
		return lit.Type
	}
	if call, ok := value.(*ast.CallExpr); ok && s.packageOf(call.Fun) != "" {
		return call.Fun
	}
	return nil
}

// boundTo returns the type the file's nearest earlier binding gives a
// variable, nil when e is no variable or the source does not show its type.
func (s safeDefaultScan) boundTo(e ast.Expr) ast.Expr {
	id, ok := unparen(e).(*ast.Ident)
	if !ok {
		return nil
	}
	var last ast.Expr
	ast.Inspect(s.file, func(n ast.Node) bool {
		if n == nil || n.Pos() >= id.Pos() {
			return false
		}
		if typ, bound := s.bindingOf(n, id.Name); bound {
			last = typ
		}
		return true
	})
	return last
}

func (s safeDefaultScan) bindingOf(n ast.Node, name string) (typ ast.Expr, bound bool) {
	switch v := n.(type) {
	case *ast.Field:
		return v.Type, indexOfName(v.Names, name) >= 0
	case *ast.ValueSpec:
		i := indexOfName(v.Names, name)
		if i >= 0 && v.Type == nil && i < len(v.Values) {
			return s.typeOf(v.Values[i]), true
		}
		return v.Type, i >= 0
	case *ast.AssignStmt:
		i := slices.IndexFunc(v.Lhs, func(e ast.Expr) bool { return isIdentNamed(e, name) })
		if v.Tok == token.DEFINE && i >= 0 {
			return s.typeOf(v.Rhs[min(i, len(v.Rhs)-1)]), true
		}
	}
	return nil, false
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

// kitUse is the markup in one file that one kit component replaces.
type kitUse struct {
	component string
	pos       token.Pos
	what      string
	n         int
}

func handrolledComponents(p *contracts.Pass, rel string, file *ast.File) []contracts.Diagnostic {
	if hasPrefixAny(rel, designSystemPrefixes) || importsAny(file, "battery/email") {
		return nil
	}
	if !importsAny(file, "core-ui/html", "core/render", "framework/ui", "core-ui/app", "core-ui/component") {
		return nil
	}
	uses := map[string]*kitUse{}
	var order []*kitUse
	aliases := importAliases(file)
	ast.Inspect(file, func(n ast.Node) bool {
		for _, m := range kitMarkup(n, aliases) {
			u := uses[m.component]
			if u == nil {
				u = &kitUse{component: m.component, pos: n.Pos(), what: m.what}
				uses[m.component] = u
				order = append(order, u)
			}
			u.n++
		}
		return true
	})
	var out []contracts.Diagnostic
	for _, u := range order {
		msg := fmt.Sprintf("%s is built by hand: the kit has %s", u.what, u.component)
		if u.n > 1 {
			msg = fmt.Sprintf("%s is built by hand, %d times in this file: the kit has %s", u.what, u.n, u.component)
		}
		d := diag(p, contracts.RuleHandrolledComponent, rel, u.pos, msg)
		d.Evidence = map[string]string{"component": u.component, "markup": u.what, "count": strconv.Itoa(u.n)}
		out = append(out, d)
	}
	return out
}

type kitMatch struct{ what, component string }

// kitMarkup returns the markup n itself writes that the kit has a component for.
func kitMarkup(n ast.Node, aliases map[string]string) []kitMatch {
	var found []kitMatch
	switch v := n.(type) {
	case *ast.CallExpr:
		found = elementCalls(v, aliases)
	case *ast.KeyValueExpr:
		if role, ok := stringLit(v.Value); ok && isRoleKey(v.Key) {
			found = []kitMatch{{fmt.Sprintf("role=%q", role), kitRoles[role]}}
		}
	case *ast.BasicLit:
		found = literalMarkup(v)
	}
	return slices.DeleteFunc(found, func(m kitMatch) bool { return m.component == "" })
}

func elementCalls(call *ast.CallExpr, aliases map[string]string) []kitMatch {
	for tag, component := range kitElements {
		name := strings.ToUpper(tag[:1]) + tag[1:]
		if _, ok := qualifiedCall(call, aliases, "core-ui/html", name); ok {
			return []kitMatch{{"html." + name, component}}
		}
	}
	for _, fn := range []string{"Tag", "TagNode"} {
		if _, ok := qualifiedCall(call, aliases, "core/render", fn); !ok || len(call.Args) == 0 {
			continue
		}
		if tag, ok := stringLit(call.Args[0]); ok {
			return []kitMatch{{fmt.Sprintf("render.%s(%q)", fn, tag), kitElements[strings.ToLower(tag)]}}
		}
	}
	return nil
}

func isRoleKey(e ast.Expr) bool {
	key, ok := stringLit(e)
	if id, isIdent := e.(*ast.Ident); isIdent {
		key, ok = id.Name, true
	}
	return ok && strings.EqualFold(key, "role")
}

func literalMarkup(lit *ast.BasicLit) []kitMatch {
	text, ok := stringLit(lit)
	// Prose that quotes a tag is documentation; markup opens with one.
	if !ok || !strings.HasPrefix(strings.TrimSpace(text), "<") {
		return nil
	}
	var found []kitMatch
	for _, m := range reKitElement.FindAllStringSubmatch(text, -1) {
		found = append(found, kitMatch{"<" + m[1] + ">", kitElements[m[1]]})
	}
	for _, m := range reKitRole.FindAllStringSubmatch(text, -1) {
		found = append(found, kitMatch{fmt.Sprintf("role=%q", m[1]), kitRoles[m[1]]})
	}
	return found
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
			for _, name := range embeddedNames(file) {
				out[path.Join(path.Dir(f.Rel), name)] = true
			}
		}
		return out
	}).(map[string]bool)
}

func embeddedNames(file *ast.File) []string {
	var out []string
	for _, group := range file.Comments {
		for _, c := range group.List {
			args, _ := strings.CutPrefix(c.Text, "//go:embed ")
			if args == c.Text {
				continue
			}
			for _, name := range strings.Fields(args) {
				out = append(out, strings.Trim(name, "\"`"))
			}
		}
	}
	return out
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

// appScripts returns the app's own browser JavaScript: no minified file, test
// script, fixture, Node.js CLI script, or source of the framework itself.
func appScripts(p *contracts.Pass) []contracts.SourceFile {
	var out []contracts.SourceFile
	for _, f := range p.ScriptFiles() {
		if frameworkSource(p, f.Rel) || isNonBrowserScriptPath(f.Rel) {
			continue
		}
		if body, ok := p.Source(f.Rel); ok && hasNodeShebang(body) {
			continue
		}
		out = append(out, f)
	}
	return out
}

func isNonBrowserScriptPath(rel string) bool {
	base := path.Base(rel)
	if strings.Contains(base, ".test.") || strings.Contains(base, ".spec.") || strings.Contains(base, ".config.") {
		return true
	}
	return slices.Contains(strings.Split(rel, "/"), "testdata")
}

func hasNodeShebang(body []byte) bool {
	s := strings.TrimPrefix(string(body), "\xef\xbb\xbf")
	if !strings.HasPrefix(s, "#!") {
		return false
	}
	line, _, _ := strings.Cut(s, "\n")
	fields := strings.Fields(strings.TrimPrefix(line, "#!"))
	if len(fields) == 0 {
		return false
	}
	cmd := fields[0]
	if path.Base(cmd) == "env" {
		cmd = envCommand(fields[1:])
	}
	return path.Base(cmd) == "node"
}

func envCommand(args []string) string {
	skipNext, endOpts := false, false
	for _, arg := range args {
		if skipNext {
			skipNext = false
			continue
		}
		if !endOpts && arg == "--" {
			endOpts = true
			continue
		}
		if !endOpts && strings.HasPrefix(arg, "-") {
			skipNext = envFlagTakesArg(arg)
			continue
		}
		if strings.Contains(arg, "=") && !strings.HasPrefix(arg, "=") {
			continue
		}
		return arg
	}
	return ""
}

func envFlagTakesArg(arg string) bool {
	switch arg {
	case "-u", "--unset", "-C", "--chdir", "-P", "-a", "--argv0":
		return true
	default:
		return false
	}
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
