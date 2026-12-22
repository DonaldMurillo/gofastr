package wasmcmd

import (
	"context"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"maps"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strings"
)

type Finding struct {
	Package string
	// Fatal is a package that does not compile.
	Fatal   bool
	Problem string
	Fix     string
	Where   []string
	Chain   []string
}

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

// knownFixes holds for the packages below each one too.
var knownFixes = map[string]string{
	"modernc.org/sqlite":          sqliteFix,
	"modernc.org/libc":            sqliteFix,
	"github.com/mattn/go-sqlite3": sqliteFix,
	"github.com/lib/pq":           "keep the data in SQLite: " + sqliteFix,
	"github.com/jackc/pgx/v5":     "keep the data in SQLite: " + sqliteFix,
}

func fixFor(path, otherwise string) string {
	for on := path; on != "."; on = pathpkg.Dir(on) {
		if fix, ok := knownFixes[on]; ok {
			return fix
		}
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

	// uses is keyed by package, then by Name, or Type.Name for a method.
	uses = map[string]map[string]*use{
		"os/exec": {
			"Command": usesProcess, "CommandContext": usesProcess, "Cmd.Start": usesProcess, "Cmd.Run": usesProcess,
			"Cmd.Output": usesProcess, "Cmd.CombinedOutput": usesProcess,
		},
		"os":         {"StartProcess": usesProcess},
		"syscall":    {"StartProcess": usesProcess},
		"plugin":     {"Open": usesPlugin},
		"net/smtp":   {"Dial": usesSocket, "SendMail": usesSocket},
		"crypto/tls": {"Dial": usesSocket, "DialWithDialer": usesSocket, "Dialer": usesSocket, "Listen": usesSocket},
		"net/http": {
			"ListenAndServe": usesServer, "ListenAndServeTLS": usesServer, "Serve": usesServer, "ServeTLS": usesServer,
			"Server.ListenAndServe": usesServer, "Server.ListenAndServeTLS": usesServer, "Server.Serve": usesServer, "Server.ServeTLS": usesServer,
		},
		"net": {
			"Dial": usesSocket, "DialTimeout": usesSocket, "DialTCP": usesSocket, "DialUDP": usesSocket, "DialUnix": usesSocket,
			"DialIP": usesSocket, "Dialer": usesSocket, "Listen": usesSocket, "ListenTCP": usesSocket, "ListenUDP": usesSocket,
			"ListenUnix": usesSocket, "ListenPacket": usesSocket, "ListenConfig": usesSocket, "ListenMulticastUDP": usesSocket,
			"DefaultResolver": usesSocket, "Resolver": usesSocket, "LookupHost": usesSocket, "LookupIP": usesSocket, "LookupAddr": usesSocket,
			"LookupMX": usesSocket, "LookupTXT": usesSocket, "LookupCNAME": usesSocket, "LookupSRV": usesSocket, "LookupNS": usesSocket,
			"ResolveTCPAddr": usesSocket, "ResolveUDPAddr": usesSocket, "ResolveIPAddr": usesSocket,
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
			if f.Fix = fixFor(on, ""); f.Fix != "" {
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

func (l *linker) inoperative(ctx context.Context, g *packageGraph) ([]Finding, error) {
	chains := g.chains()
	paths := slices.DeleteFunc(slices.Sorted(maps.Keys(chains)), func(path string) bool {
		p := g.byPath[path]
		return p == nil || p.Standard || p.isFramework() && path != g.root
	})
	found, err := sightings(ctx, g, l.pkg, paths)
	if err != nil {
		return nil, err
	}
	if err := l.reached(ctx, found); err != nil {
		return nil, err
	}
	var out []Finding
	for _, path := range paths {
		about := grouped(found[path])
		if usesC(g.byPath[path]) {
			about = append(about, Finding{Problem: "is partly written in C, which the build leaves out", Fix: "use a package written in Go alone"})
		}
		for _, f := range about {
			f.Package, f.Fix, f.Chain = path, fixFor(path, f.Fix), chains[path]
			out = append(out, f)
		}
	}
	return out, nil
}

func grouped(found []sighting) (out []Finding) {
	for _, u := range []*use{usesProcess, usesSocket, usesGuard, usesLock, usesServer, usesPlugin} {
		var where []string
		for _, s := range found {
			if s.use == u {
				where = append(where, s.where)
			}
		}
		if len(where) > 0 {
			out = append(out, Finding{Problem: u.problem, Fix: u.fix, Where: where})
		}
	}
	return out
}

// usesC leaves out C behind a build tag nobody set.
func usesC(p *goPackage) bool {
	server := build.Default
	server.GOOS, server.GOARCH, server.CgoEnabled = "linux", "amd64", true
	return slices.ContainsFunc(p.IgnoredGoFiles, func(name string) bool {
		f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(p.Dir, name), nil, parser.ImportsOnly)
		if err != nil || strings.HasSuffix(name, "_test.go") || !slices.ContainsFunc(f.Imports, func(i *ast.ImportSpec) bool { return i.Path.Value == `"C"` }) {
			return false
		}
		built, err := server.MatchFile(p.Dir, name)
		return built && err == nil
	})
}
