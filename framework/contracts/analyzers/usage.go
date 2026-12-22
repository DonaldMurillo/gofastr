package analyzers

import (
	"go/ast"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

// Usage counts what an app takes from the framework and what it writes
// itself, read from source: `gofastr verify --report` prints it. An entity or route
// whose name is not a literal is not counted.
type Usage struct {
	Entities EntityUsage `json:"entities"`
	Routes   RouteUsage  `json:"routes"`
	UI       UIUsage     `json:"ui"`
	Styles   StyleUsage  `json:"styles"`
	Scripts  ScriptUsage `json:"scripts"`
	Auth     AuthUsage   `json:"auth"`
	// Batteries are the battery packages non-test code imports, sorted.
	Batteries []string `json:"batteries"`
}

// EntityUsage counts entity declarations by how they are exposed and scoped.
type EntityUsage struct {
	Declared int `json:"declared"`
	CRUD     int `json:"crud"`
	CRUDOff  int `json:"crudOff"`
	// CRUDUnread are the entities whose source does not settle it
	// ([EntityInfo.CRUDUnread]).
	CRUDUnread   int `json:"crudUnread"`
	MCP          int `json:"mcp"`
	OwnerScoped  int `json:"ownerScoped"`
	TenantScoped int `json:"tenantScoped"`
	Public       int `json:"public"`
}

// RouteUsage counts screens and the routes written by hand.
type RouteUsage struct {
	// Screens counts the calls that register a screen; one in a loop counts once.
	Screens int `json:"screens"`
	Handler int `json:"handler"`
	// Writes are the hand-written POST, PUT, PATCH and DELETE routes, and
	// GuardedWrites those with a guard on their group or around their handler.
	Writes        int `json:"writes"`
	GuardedWrites int `json:"guardedWrites"`
}

// UIUsage counts calls into the kit against elements built by hand.
type UIUsage struct {
	// Kit counts framework/ui and widget preset calls, and Components the
	// distinct ones.
	Kit        int `json:"kit"`
	Components int `json:"components"`
	Headless   int `json:"headless"`
	// Elements counts core-ui/html calls, which are layout and text as often
	// as a component written by hand.
	Elements int `json:"elements"`
}

// StyleUsage counts stylesheets by whether gofastr generate styles owns them.
type StyleUsage struct {
	Owned  int `json:"owned"`
	Tokens int `json:"tokens"`
	Other  int `json:"other"`
}

// ScriptUsage counts the app's JavaScript files and the lines the runtime
// does not manage.
type ScriptUsage struct {
	Registered int `json:"registered"`
	Other      int `json:"other"`
	OtherLines int `json:"otherLines"`
}

// AuthUsage reports whether auth.New is called and its middleware mounted.
type AuthUsage struct {
	Configured bool `json:"configured"`
	Mounted    bool `json:"mounted"`
}

// ReadUsage counts the app's use of the framework over one pass.
func ReadUsage(p *contracts.Pass) Usage {
	u := Usage{Batteries: []string{}}
	for _, e := range Entities(p) {
		u.Entities.Declared++
		count(&u.Entities.CRUD, !e.CRUDDisabled && !e.CRUDUnread)
		count(&u.Entities.CRUDOff, e.CRUDDisabled)
		count(&u.Entities.CRUDUnread, e.CRUDUnread)
		count(&u.Entities.MCP, e.MCP)
		count(&u.Entities.OwnerScoped, e.OwnerField != "")
		count(&u.Entities.TenantScoped, e.MultiTenant)
		count(&u.Entities.Public, e.Public)
	}
	for _, r := range Routes(p).Routes {
		if r.Screen {
			continue
		}
		u.Routes.Handler++
		write := mutatingMethods[strings.ToUpper(r.Method)]
		count(&u.Routes.Writes, write)
		count(&u.Routes.GuardedWrites, write && r.Guarded)
	}
	wiring := AuthWiring(p)
	u.Auth = AuthUsage{Configured: len(wiring.Configured) > 0, Mounted: len(wiring.Mounted) > 0}
	readImportUsage(p, &u)
	readFileUsage(p, &u)
	return u
}

func count(n *int, yes bool) {
	if yes {
		*n++
	}
}

func readImportUsage(p *contracts.Pass, u *Usage) {
	components := map[string]bool{}
	for _, f := range p.AppFiles() {
		file, ok := p.AST(f.Rel)
		if !ok {
			continue
		}
		u.Batteries = append(u.Batteries, batteryImports(file)...)
		aliases := importAliases(file)
		rendersScreens := importsAny(file, "core-ui/app")
		ast.Inspect(file, func(n ast.Node) bool {
			recv, name, call, ok := selectorCall(n)
			if !ok {
				return true
			}
			count(&u.Routes.Screens, rendersScreens && registersScreen(name, call))
			if pkg, ok := recv.(*ast.Ident); ok && u.UI.call(aliases[pkg.Name]) {
				components[name] = true
			}
			return true
		})
	}
	u.UI.Components = len(components)
	slices.Sort(u.Batteries)
	u.Batteries = slices.Compact(u.Batteries)
}

func batteryImports(file *ast.File) []string {
	var out []string
	for _, imp := range file.Imports {
		target, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		if name, ok := strings.CutPrefix(target, frameworkModule+"/battery/"); ok {
			out = append(out, name)
		}
	}
	return out
}

// call counts one call into pkg and reports whether it is a kit call.
func (u *UIUsage) call(pkg string) (kit bool) {
	switch pkg {
	case frameworkModule + "/framework/ui", frameworkModule + "/core-ui/widget/preset":
		u.Kit++
		return true
	case frameworkModule + "/framework/headless":
		u.Headless++
	case frameworkModule + "/core-ui/html":
		u.Elements++
	}
	return false
}

func registersScreen(method string, call *ast.CallExpr) bool {
	switch method {
	case "Screen", "RegisterScreen":
		return len(call.Args) == 2
	case "Register":
		if len(call.Args) < 3 {
			return false
		}
		route, ok := stringLit(call.Args[0])
		return ok && strings.HasPrefix(route, "/")
	}
	return false
}

func readFileUsage(p *contracts.Pass, u *Usage) {
	for _, f := range p.StyleFiles() {
		if slices.Contains(strings.Split(f.Rel, "/"), "testdata") {
			continue
		}
		switch {
		case strings.HasSuffix(f.Rel, ".style.css"):
			u.Styles.Owned++
		case strings.HasSuffix(f.Rel, ".tokens.css"):
			u.Styles.Tokens++
		default:
			u.Styles.Other++
		}
	}
	registered := registeredScripts(p)
	for _, f := range appScripts(p) {
		if registered[f.Rel] {
			u.Scripts.Registered++
			continue
		}
		u.Scripts.Other++
		if body, ok := p.Source(f.Rel); ok {
			u.Scripts.OtherLines += lineCount(body)
		}
	}
}

func lineCount(body []byte) int {
	text := strings.TrimRight(string(body), "\n")
	if text == "" {
		return 0
	}
	return strings.Count(text, "\n") + 1
}
