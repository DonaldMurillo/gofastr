package wasmcmd

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/astbase"
)

// Finding is one package that cannot do its work in a WebAssembly build.
type Finding struct {
	Package string
	// Fatal is a package that does not compile. Any other one compiles, and
	// the calls Where names fail when the app makes them.
	Fatal   bool
	Problem string
	Fix     string
	Where   []string
	Chain   []string
}

// String is the finding as the build prints it.
func (f Finding) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s", f.Package, f.Problem)
	for _, w := range f.Where {
		fmt.Fprintf(&b, "\n    in %s", w)
	}
	if len(f.Chain) > 1 {
		fmt.Fprintf(&b, "\n    imported by %s", strings.Join(f.Chain[:len(f.Chain)-1], " -> "))
	}
	if f.Fix != "" {
		fmt.Fprintf(&b, "\n    fix: %s", f.Fix)
	}
	return b.String()
}

const sqliteFix = `import github.com/DonaldMurillo/gofastr/sqlite/stdlib and open the "sqlite3" driver, which has a WebAssembly build`

// knownFixes is keyed by a package that is often imported and cannot work.
var knownFixes = map[string]string{
	"modernc.org/sqlite":          sqliteFix,
	"modernc.org/libc":            sqliteFix,
	"github.com/mattn/go-sqlite3": sqliteFix,
	"github.com/lib/pq":           "keep the data in SQLite: " + sqliteFix,
	"github.com/jackc/pgx/v5":     "keep the data in SQLite: " + sqliteFix,
}

func fixFor(path, otherwise string) string {
	if fix, ok := knownFixes[path]; ok {
		return fix
	}
	return otherwise
}

type use struct{ problem, fix string }

var (
	usesProcess = &use{"starts other programs, which cannot run there", "do that work in Go, or in a service the app calls over HTTP"}
	usesSocket  = &use{"opens network connections itself; only HTTP requests through Go's default transport get out", "use an HTTP API of that service with a plain http.Client"}
	usesServer  = &use{"runs an HTTP server of its own, which nothing can reach", "serve through App.Start or framework.Main"}
	usesPlugin  = &use{"loads Go plugins, which cannot be loaded there", "compile that code into the app"}
	usesLock    = &use{"locks files between processes, which the app's files there do not have, so the call is refused", "keep that state in the database"}
	usesGuard   = &use{"sends HTTP through a transport that checks each address as it connects, which cannot be done there, so its requests are refused", "send those from a native build of the app"}

	uses = map[string]map[string]*use{
		"os/exec":    {"Command": usesProcess, "CommandContext": usesProcess},
		"os":         {"StartProcess": usesProcess},
		"syscall":    {"Exec": usesProcess, "ForkExec": usesProcess, "StartProcess": usesProcess},
		"plugin":     {"Open": usesPlugin},
		"net/smtp":   {"Dial": usesSocket, "SendMail": usesSocket},
		"crypto/tls": {"Dial": usesSocket, "DialWithDialer": usesSocket, "Dialer": usesSocket, "Listen": usesSocket},
		"net/http":   {"ListenAndServe": usesServer, "ListenAndServeTLS": usesServer},
		"net": {
			"Dial": usesSocket, "DialTimeout": usesSocket, "DialTCP": usesSocket, "DialUDP": usesSocket, "DialUnix": usesSocket,
			"DialIP": usesSocket, "Dialer": usesSocket, "Listen": usesSocket, "ListenTCP": usesSocket, "ListenUDP": usesSocket,
			"ListenUnix": usesSocket, "ListenPacket": usesSocket, "ListenConfig": usesSocket, "ListenMulticastUDP": usesSocket,
			"DefaultResolver": usesSocket, "Resolver": usesSocket, "LookupHost": usesSocket, "LookupIP": usesSocket, "LookupAddr": usesSocket,
			"LookupMX": usesSocket, "LookupTXT": usesSocket, "LookupCNAME": usesSocket, "LookupSRV": usesSocket, "LookupNS": usesSocket,
		},
		frameworkModule + "/core/netguard":     {"GuardedTransport": usesGuard, "GuardRoundTripper": usesGuard, "GuardPlainTransport": usesGuard},
		frameworkModule + "/internal/filelock": {"Lock": usesLock, "TryLock": usesLock},
	}
)

func uncompilable(g *packageGraph) []Finding {
	chains := g.walk(func(*goPackage) bool { return true })
	var out []Finding
	for _, path := range slices.Sorted(maps.Keys(g.byPath)) {
		p := g.byPath[path]
		if p.Error == nil {
			continue
		}
		f := Finding{Package: path, Fatal: true, Problem: "does not compile for WebAssembly: " + firstError(p.Error.Err), Chain: chains[path]}
		for _, on := range slices.Backward(f.Chain) {
			if fix, ok := knownFixes[on]; ok {
				f.Fix = fix
				break
			}
		}
		out = append(out, f)
	}
	return out
}

func firstError(text string) string {
	for line := range strings.Lines(text) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "# ") {
			return line
		}
	}
	return strings.TrimSpace(text)
}

func inoperative(ctx context.Context, g *packageGraph, linked map[string]bool) ([]Finding, error) {
	chains := g.chains()
	var out []Finding
	for _, path := range slices.Sorted(maps.Keys(chains)) {
		p := g.byPath[path]
		if p == nil || p.Standard || p.isFramework() {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		found, err := p.calls(path == g.root, linked)
		if err != nil {
			return nil, err
		}
		for _, u := range []*use{usesProcess, usesSocket, usesGuard, usesLock, usesServer, usesPlugin} {
			if where := found[u]; len(where) > 0 {
				out = append(out, Finding{Package: path, Problem: u.problem, Fix: fixFor(path, u.fix), Where: where, Chain: chains[path]})
			}
		}
		if usesC(p) {
			fix := fixFor(path, "use a package written in Go alone")
			out = append(out, Finding{Package: path, Problem: "is partly written in C, which the build leaves out", Fix: fix, Chain: chains[path]})
		}
	}
	return out, nil
}

func usesC(p *goPackage) bool {
	return slices.ContainsFunc(p.IgnoredGoFiles, func(name string) bool {
		f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(p.Dir, name), nil, parser.ImportsOnly)
		return err == nil && !strings.HasSuffix(name, "_test.go") && slices.ContainsFunc(f.Imports, func(i *ast.ImportSpec) bool { return i.Path.Value == `"C"` })
	})
}

// calls finds the linked functions of p that use an entry of uses.
func (p *goPackage) calls(isMain bool, linked map[string]bool) (sightings, error) {
	found := sightings{}
	if !slices.ContainsFunc(p.imports(), func(path string) bool { return uses[path] != nil }) {
		return found, nil
	}
	prefix := symbolPrefix(p.ImportPath)
	if isMain {
		prefix = "main"
	}
	for _, name := range p.GoFiles {
		f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(p.Dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		names := importNames(f)
		for _, decl := range f.Decls {
			label, symbol, small := declared(decl)
			if len(names) > 0 && (small || linked[prefix+"."+symbol]) {
				found.addFrom(decl, label, names)
			}
		}
	}
	return found, nil
}

type sightings map[*use][]string

func (s sightings) addFrom(decl ast.Decl, label string, names map[string]string) {
	ast.Inspect(decl, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}
		u, where := uses[names[id.Name]][sel.Sel.Name], fmt.Sprintf("%s: %s.%s", label, id.Name, sel.Sel.Name)
		if u != nil && !slices.Contains(s[u], where) {
			s[u] = append(s[u], where)
		}
		return true
	})
}

func importNames(f *ast.File) map[string]string {
	names := map[string]string{}
	for _, spec := range f.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil || uses[path] == nil {
			continue
		}
		name := path[strings.LastIndex(path, "/")+1:]
		if spec.Name != nil {
			name = spec.Name.Name
		}
		names[name] = path
	}
	return names
}

// declared returns what to call decl, the linker's name for its code within
// the package, and whether it is a function so short the compiler may have
// copied it into its callers, leaving the linker no name to go by.
func declared(decl ast.Decl) (label, symbol string, small bool) {
	fn, ok := decl.(*ast.FuncDecl)
	if !ok {
		return "package variables", "init", false
	}
	small = fn.Body != nil && len(fn.Body.List) == 1
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name, fn.Name.Name, small
	}
	name := astbase.RecvBaseNameGeneric(fn)
	if _, pointer := fn.Recv.List[0].Type.(*ast.StarExpr); pointer {
		name = "(*" + name + ")"
	}
	name += "." + fn.Name.Name
	return name, name, small
}

// symbolPrefix escapes the dots after the last slash, as the linker does.
func symbolPrefix(path string) string {
	slash := strings.LastIndex(path, "/")
	return path[:slash+1] + strings.ReplaceAll(path[slash+1:], ".", "%2e")
}

var (
	innerSymbol = regexp.MustCompile(`(\.(func|gowrap|deferwrap)?\d+(-range\d+)?|-fm|-range\d+|·f|\[.*\])+$`)
	initSymbol  = regexp.MustCompile(`\.init\.\d+$`)
)

// linkedSymbols reads the linker's -dumpdep listing. A closure counts as the
// function that holds it. rest is every other line of the output.
func linkedSymbols(output string) (linked map[string]bool, rest string) {
	linked = map[string]bool{}
	var other strings.Builder
	for line := range strings.Lines(output) {
		_, to, ok := strings.Cut(line, " -> ")
		if !ok {
			if !strings.HasPrefix(line, "# ") {
				other.WriteString(line)
			}
			continue
		}
		name := strings.TrimSpace(to)
		if i := strings.Index(name, " <"); i >= 0 {
			name = name[:i]
		}
		linked[name] = true
		linked[initSymbol.ReplaceAllString(name, ".init")] = true
		linked[innerSymbol.ReplaceAllString(name, "")] = true
	}
	return linked, other.String()
}
