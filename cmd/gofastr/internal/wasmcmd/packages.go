package wasmcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const frameworkModule = "github.com/DonaldMurillo/gofastr"

type goPackage struct {
	ImportPath     string
	Dir            string
	Standard       bool
	GoFiles        []string
	IgnoredGoFiles []string
	TestGoFiles    []string
	XTestGoFiles   []string
	Imports        []string
	ImportMap      map[string]string
	Incomplete     bool
	Error          *struct{ Err string }
	Module         *struct {
		Path string
		Main bool
	}
}

// waitDelay bounds the wait for a grandchild of a stopped go command.
const waitDelay = 5 * time.Second

var Env = []string{"GOOS=js", "GOARCH=wasm", "CGO_ENABLED=0"}

func wasmEnv() []string { return append(os.Environ(), Env...) }

type packageGraph struct {
	byPath map[string]*goPackage
	root   string
}

// loadPackages keeps going past a package that does not compile.
func loadPackages(ctx context.Context, pkg string) (*packageGraph, error) {
	cmd := exec.CommandContext(ctx, "go", "list", "-e", "-deps", "-export", "-trimpath",
		"-json=ImportPath,Dir,Standard,GoFiles,IgnoredGoFiles,TestGoFiles,XTestGoFiles,Imports,ImportMap,Incomplete,Error,Module", pkg)
	cmd.Env, cmd.WaitDelay = wasmEnv(), waitDelay
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	g := &packageGraph{byPath: map[string]*goPackage{}}
	for dec := json.NewDecoder(bytes.NewReader(out)); ; {
		p := &goPackage{}
		if decodeErr := dec.Decode(p); errors.Is(decodeErr, io.EOF) {
			break
		} else if decodeErr != nil {
			return nil, fmt.Errorf("read go list: %w", decodeErr)
		}
		g.byPath[p.ImportPath] = p
		g.root = p.ImportPath
	}
	if len(g.byPath) == 0 {
		return nil, fmt.Errorf("go list: %w: %s", errors.Join(err, ctx.Err()), strings.TrimSpace(stderr.String()))
	}
	return g, nil
}

type Project struct {
	Packages []string
	tests    []string
}

// LoadProject fails with Incompatible when a package does not compile.
func LoadProject(ctx context.Context, pkg string) (*Project, error) {
	g, err := loadPackages(ctx, pkg)
	if err != nil {
		return nil, err
	}
	if broken := uncompilable(g); len(broken) > 0 {
		return nil, &Incompatible{Findings: broken}
	}
	out := &Project{}
	for _, path := range slices.Sorted(maps.Keys(g.byPath)) {
		p := g.byPath[path]
		if p.Module == nil || !p.Module.Main {
			continue
		}
		out.Packages = append(out.Packages, path)
		for _, name := range slices.Concat(p.TestGoFiles, p.XTestGoFiles) {
			out.tests = append(out.tests, filepath.Join(p.Dir, name))
		}
	}
	return out, nil
}

// Vet hides the tests, which may need what only a native build has.
func (p *Project) Vet(ctx context.Context, output io.Writer) error {
	hidden := struct{ Replace map[string]string }{map[string]string{}}
	for _, path := range p.tests {
		hidden.Replace[path] = ""
	}
	data, err := json.Marshal(hidden)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "gofastr-vet-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	overlay := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(overlay, data, 0o600); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "go", append([]string{"vet", "-overlay=" + overlay}, p.Packages...)...)
	cmd.Env, cmd.WaitDelay = wasmEnv(), waitDelay
	cmd.Stdout, cmd.Stderr = output, output
	return cmd.Run()
}

func (p *goPackage) imports() []string {
	out := make([]string, len(p.Imports))
	for i, path := range p.Imports {
		out[i] = path
		if mapped, ok := p.ImportMap[path]; ok {
			out[i] = mapped
		}
	}
	return out
}

// isFramework is false of a battery: the app chose it by importing it.
func (p *goPackage) isFramework() bool {
	rest, ok := strings.CutPrefix(p.ImportPath, frameworkModule+"/")
	if !ok {
		return p.ImportPath == frameworkModule
	}
	first, _, _ := strings.Cut(rest, "/")
	return slices.Contains([]string{"core", "core-ui", "framework", "internal", "sqlite", "codegen", "cmd"}, first)
}

// chains ends at GoFastr's own packages: what they import is not the app's doing.
func (g *packageGraph) chains() map[string][]string {
	return g.walk(func(p *goPackage) bool { return !p.isFramework() || p.ImportPath == g.root })
}

func (g *packageGraph) walk(expand func(*goPackage) bool) map[string][]string {
	found := map[string][]string{g.root: {g.root}}
	for queue := []string{g.root}; len(queue) > 0; queue = queue[1:] {
		p := g.byPath[queue[0]]
		if p == nil || p.Standard || !expand(p) {
			continue
		}
		for _, path := range p.imports() {
			if _, seen := found[path]; !seen {
				found[path] = append(slices.Clone(found[queue[0]]), path)
				queue = append(queue, path)
			}
		}
	}
	return found
}
