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

// Targets are the values of --target.
var Targets = []string{"browser", "cloudflare"}

// WorkerLimit is the most a Cloudflare Worker may weigh, uncompressed.
const WorkerLimit = 64 << 20

// Options is one WebAssembly build of the package Pkg.
type Options struct {
	Pkg     string
	Target  string
	Output  string
	EnvFile string
}

// Compiled is an app compiled for js/wasm that has not been written yet.
type Compiled struct {
	Options
	// Findings are the packages that compiled and cannot do all their work.
	Findings []Finding
	app      wasmhost.App
}

// Incompatible is the error of an app with packages that do not compile for
// WebAssembly.
type Incompatible struct{ Findings []Finding }

func (e *Incompatible) Error() string {
	names := make([]string, len(e.Findings))
	for i, f := range e.Findings {
		names[i] = f.Package
	}
	return "these packages do not work in a WebAssembly build: " + strings.Join(names, ", ")
}

// Compile compiles o.Pkg and checks every package in it. It writes nothing to
// the project.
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
	out := filepath.Join(dir, "app.wasm")
	cmd := exec.CommandContext(ctx, "go", "build", "-trimpath", "-ldflags", "-s -w -dumpdep", "-o", out, o.Pkg)
	cmd.Env, cmd.WaitDelay = wasmEnv(), waitDelay
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	runErr := cmd.Run()
	linked, rest := linkedSymbols(output.String())
	if runErr != nil {
		return nil, fmt.Errorf("go build: %w\n%s", runErr, strings.TrimSpace(rest))
	}
	c := &Compiled{Options: o}
	if c.Findings, err = inoperative(ctx, g, linked); err != nil {
		return nil, err
	}
	c.app.Name = appName(g)
	if c.app.Wasm, err = os.ReadFile(out); err != nil {
		return nil, err
	}
	c.app.WasmExec, err = wasmExec(ctx)
	return c, err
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

// Size is the compiled app in bytes.
func (c *Compiled) Size() int { return len(c.app.Wasm) }

var builtName = regexp.MustCompile(`^(app|sqlite)-[0-9a-f]{12}\.wasmz$`)

// Write writes the build to o.Output and returns the names of the files it
// kept because the project owns them.
func (c *Compiled) Write() (kept []string, err error) {
	files, err := c.files()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(c.Output, 0o755); err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		path := filepath.Join(c.Output, name)
		if name == "wrangler.jsonc" && exists(path) {
			kept = append(kept, name)
			continue
		}
		if err := writeFile(path, files[name]); err != nil {
			return nil, err
		}
	}
	return kept, removeStale(c.Output, files)
}

// exists is also true of a path that cannot be looked at, so that a file the
// project owns is never replaced on a guess.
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

// writeFile replaces path in one step: a server may be reading the directory.
func writeFile(path string, data []byte) error {
	//gofastr:allow(worldreadable) the build is for a web server or a deploy tool to read
	if err := os.WriteFile(path+".new", data, 0o644); err != nil {
		return err
	}
	return atomicfile.Replace(path+".new", path)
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
		files, err := wasmhost.Cloudflare(c.app)
		if err != nil {
			return nil, err
		}
		total := 0
		for _, b := range files {
			total += len(b)
		}
		if total > WorkerLimit {
			return nil, fmt.Errorf("the Worker is %s and Cloudflare takes at most %s uncompressed; "+
				"GOFLAGS=-gcflags=all=-l makes the app smaller and slower, and dropping a battery or a large dependency saves more", Megabytes(total), Megabytes(WorkerLimit))
		}
		return files, nil
	}
	return nil, fmt.Errorf("unknown target %q, want %s", c.Target, strings.Join(Targets, " or "))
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

// Megabytes writes n in the MiB Cloudflare's limit is given in.
func Megabytes(n int) string { return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20)) }
