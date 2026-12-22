// Package wasmcmd implements `gofastr build --target browser|cloudflare` and
// its check for packages that cannot work in a WebAssembly build.
package wasmcmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/dotenv"
	"github.com/DonaldMurillo/gofastr/internal/atomicfile"
	"github.com/DonaldMurillo/gofastr/internal/wasmhost"
)

var Targets = []string{"browser", "cloudflare"}

// WorkerLimit is the most a Cloudflare Worker may weigh, uncompressed.
const WorkerLimit = 64 << 20

type Options struct {
	Pkg     string
	Target  string
	Output  string
	EnvFile string
}

type Compiled struct {
	Options
	// Findings are the packages that compiled and cannot do all their work.
	Findings []Finding
	app      wasmhost.App
}

type Incompatible struct{ Findings []Finding }

func (e *Incompatible) Error() string {
	names := make([]string, len(e.Findings))
	for i, f := range e.Findings {
		names[i] = f.Package
	}
	return "these packages do not work in a WebAssembly build: " + strings.Join(names, ", ")
}

// Compile writes nothing to the project.
func Compile(ctx context.Context, o Options) (*Compiled, error) {
	g, err := loadPackages(ctx, o.Pkg)
	if err != nil {
		return nil, err
	}
	if broken := uncompilable(g); len(broken) > 0 {
		return nil, &Incompatible{Findings: broken}
	}
	dir, err := os.MkdirTemp("", "gofastr-wasm-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	l := &linker{pkg: o.Pkg, dir: dir}
	if l.linked, err = l.link(ctx, "app.wasm"); err != nil {
		return nil, err
	}
	c := &Compiled{Options: o}
	if c.Findings, err = l.inoperative(ctx, g); err != nil {
		return nil, err
	}
	c.app.Name = appName(g)
	if c.app.Wasm, err = os.ReadFile(filepath.Join(dir, "app.wasm")); err != nil {
		return nil, err
	}
	c.app.WasmExec, err = wasmExec(ctx)
	return c, err
}

type linker struct {
	pkg, dir string
	linked   map[string]bool
}

func (l *linker) link(ctx context.Context, name string, flags ...string) (map[string]bool, error) {
	args := append([]string{"build", "-trimpath", "-ldflags", "-s -w -dumpdep", "-o", filepath.Join(l.dir, name)}, flags...)
	cmd := exec.CommandContext(ctx, "go", append(args, l.pkg)...)
	cmd.Env, cmd.WaitDelay = wasmEnv(), waitDelay
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	err := cmd.Run()
	linked, rest := linkedSymbols(output.String())
	if err != nil {
		return nil, fmt.Errorf("go build: %w\n%s", err, strings.TrimSpace(rest))
	}
	return linked, nil
}

func appName(g *packageGraph) string {
	path := strings.TrimSuffix(g.root, "/")
	return path[strings.LastIndex(path, "/")+1:]
}

func wasmExec(ctx context.Context) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "go", "env", "GOROOT")
	cmd.WaitDelay = waitDelay
	root, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go env GOROOT: %w", err)
	}
	b, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(root)), "lib", "wasm", "wasm_exec.js"))
	if err != nil {
		return nil, fmt.Errorf("the Go toolchain has no wasm_exec.js: %w", err)
	}
	return b, nil
}

func (c *Compiled) Size() int { return len(c.app.Wasm) }

var builtName = regexp.MustCompile(`^(app|sqlite)-[0-9a-f]{12}\.wasmz$`)

// Preflight finds what would stop o's build only after a long compile.
func Preflight(o Options) (public []string, err error) {
	env, err := readEnv(o.EnvFile)
	if err != nil {
		return nil, err
	}
	names := []string{"404.html", "index.html", "sw.js"}
	if o.Target == "cloudflare" {
		names = []string{"app.wasm", "sqlite3.wasm", "worker.mjs"}
	}
	return slices.Sorted(maps.Keys(env)), refuseForeign(o.Output, names)
}

// refuseForeign takes a WebAssembly file for a build's beside a build's Worker.
func refuseForeign(dir string, names []string) error {
	var foreign []string
	for _, name := range names {
		path := filepath.Join(dir, name)
		if !exists(path) || builtName.MatchString(name) || name == "wrangler.jsonc" {
			continue
		}
		if filepath.Ext(name) == ".wasm" {
			path = filepath.Join(dir, "worker.mjs")
		}
		if data, err := os.ReadFile(path); err != nil || !bytes.Contains(data, []byte(wasmhost.Mark)) {
			foreign = append(foreign, name)
		}
	}
	if len(foreign) == 0 {
		return nil
	}
	return fmt.Errorf("%s already has a file this build would replace and no build wrote: %s. Choose another directory with -o, or move the file", dir, strings.Join(foreign, ", "))
}

// Write returns the names of the files it kept because the project owns them.
func (c *Compiled) Write() (kept []string, err error) {
	files, err := c.files()
	if err != nil {
		return nil, err
	}
	names := slices.Sorted(maps.Keys(files))
	if err := refuseForeign(c.Output, names); err != nil {
		return nil, err
	}
	if c.Target == "cloudflare" {
		slices.Reverse(names) // worker.mjs first, which says whose the .wasm files are.
	}
	if err := os.MkdirAll(c.Output, 0o755); err != nil {
		return nil, err
	}
	for _, name := range names {
		path := filepath.Join(c.Output, name)
		if name == "wrangler.jsonc" && exists(path) {
			kept = append(kept, name)
			continue
		}
		if _, err := atomicfile.WriteFileNoFollow(path, files[name], atomicfile.Mode(0o644)); err != nil {
			return nil, err
		}
	}
	return kept, removeStale(c.Output, files)
}

// exists is also true of a path that cannot be looked at.
func exists(path string) bool {
	_, err := os.Lstat(path)
	return !errors.Is(err, fs.ErrNotExist)
}

func removeStale(dir string, current map[string][]byte) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if current[e.Name()] != nil || !builtName.MatchString(e.Name()) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

func (c *Compiled) files() (map[string][]byte, error) {
	switch c.Target {
	case "browser":
		env, err := readEnv(c.EnvFile)
		if err != nil {
			return nil, err
		}
		return wasmhost.Browser(c.app, env)
	case "cloudflare":
		if err := c.Fits(); err != nil {
			return nil, err
		}
		return wasmhost.Cloudflare(c.app)
	}
	return nil, fmt.Errorf("unknown target %q, want %s", c.Target, strings.Join(Targets, " or "))
}

func (c *Compiled) Fits() error {
	if c.Target != "cloudflare" {
		return nil
	}
	files, err := wasmhost.Cloudflare(c.app)
	if err != nil {
		return err
	}
	total := 0
	for _, b := range files {
		total += len(b)
	}
	if total > WorkerLimit {
		return fmt.Errorf("the Worker is %s and Cloudflare takes at most %s uncompressed; "+
			"GOFLAGS=-gcflags=all=-l makes the app smaller and slower, and dropping a battery or a large dependency saves more", Megabytes(total), Megabytes(WorkerLimit))
	}
	return nil
}

func readEnv(path string) (map[string]string, error) {
	if path == "" {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	env, err := dotenv.Parse(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return env, nil
}

func Megabytes(n int) string { return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20)) }
