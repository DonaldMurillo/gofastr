package wasmcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

const frameworkModule = "github.com/DonaldMurillo/gofastr"

// goPackage is one package as go list reports it after compiling it.
type goPackage struct {
	ImportPath     string
	Dir            string
	Standard       bool
	GoFiles        []string
	IgnoredGoFiles []string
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

func wasmEnv() []string {
	return append(os.Environ(), "GOOS=js", "GOARCH=wasm", "CGO_ENABLED=0")
}

type packageGraph struct {
	byPath map[string]*goPackage
	root   string
}

// loadPackages keeps going past a package that does not compile.
func loadPackages(ctx context.Context, pkg string) (*packageGraph, error) {
	cmd := exec.CommandContext(ctx, "go", "list", "-e", "-deps", "-export", "-trimpath",
		"-json=ImportPath,Dir,Standard,GoFiles,IgnoredGoFiles,Imports,ImportMap,Incomplete,Error,Module", pkg)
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

// isFramework reports whether p is part of GoFastr itself. A battery is not:
// the app chose it by importing it.
func (p *goPackage) isFramework() bool {
	rest, ok := strings.CutPrefix(p.ImportPath, frameworkModule+"/")
	if !ok {
		return p.ImportPath == frameworkModule
	}
	first, _, _ := strings.Cut(rest, "/")
	return slices.Contains([]string{"core", "core-ui", "framework", "internal", "sqlite", "codegen", "cmd"}, first)
}

// chains maps each package reached from the app to the shortest import path to
// it. GoFastr's own packages are ends: what they import is not the app's doing.
func (g *packageGraph) chains() map[string][]string {
	return g.walk(func(p *goPackage) bool { return !p.isFramework() })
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
