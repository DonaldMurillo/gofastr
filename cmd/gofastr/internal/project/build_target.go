package project

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

// PackageName returns the name of package pkg in dir, as go list reports it.
func PackageName(ctx context.Context, dir, pkg string, waitDelay time.Duration, env ...string) (string, error) {
	return listPackage(ctx, dir, pkg, "{{.Name}}", waitDelay, env...)
}

func listPackage(ctx context.Context, dir, pkg, format string, waitDelay time.Duration, env ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "go", "list", "-buildvcs=false", "-f="+format, pkg)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), env...)
	cmd.WaitDelay = waitDelay
	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			if detail := strings.TrimSpace(string(exitErr.Stderr)); detail != "" {
				return "", errors.New(detail)
			}
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func ValidateBuildTarget(ctx context.Context, pkg string, env ...string) error {
	_, err := BuildTargetDir(ctx, pkg, env...)
	return err
}

// BuildTargetDir resolves the main package exactly as go build will.
func BuildTargetDir(ctx context.Context, pkg string, env ...string) (string, error) {
	return BuildTargetDirIn(ctx, "", pkg, env...)
}

// BuildTargetDirIn resolves a main package relative to the selected project.
func BuildTargetDirIn(ctx context.Context, root, pkg string, env ...string) (string, error) {
	info, err := listPackage(ctx, root, pkg, "{{.ImportPath}}\t{{.Name}}\t{{.Dir}}", 0, env...)
	if err != nil {
		return "", err
	}
	path, fields, _ := strings.Cut(info, "\t")
	if path == "command-line-arguments" {
		return "", fmt.Errorf("--pkg requires a main package, use its directory instead of individual Go files")
	}
	name, dir, ok := strings.Cut(fields, "\t")
	if !ok || name != "main" || dir == "" || strings.Contains(dir, "\n") {
		return "", fmt.Errorf("package name is %q, want \"main\"", name)
	}
	return filepath.EvalSymlinks(dir)
}

// SelectBrowserFiles restricts browser discovery to the selected program.
// If Go cannot resolve it, retain the conservative project-wide scan.
func SelectBrowserFiles(pass *contracts.Pass, env ...string) {
	const files = `{{range .GoFiles}}{{$.Dir}}/{{.}}{{"\n"}}{{end}}{{range .CgoFiles}}{{$.Dir}}/{{.}}{{"\n"}}{{end}}`
	cmd := exec.Command("go", "list", "-buildvcs=false", "-deps", "-f="+files, "./"+pass.SEOPackage)
	cmd.Dir = pass.Root
	cmd.Env = append(cmd.Environ(), env...)
	data, err := cmd.Output()
	if err != nil {
		return
	}
	sources := map[string]bool{}
	for file := range strings.SplitSeq(string(data), "\n") {
		if file == "" {
			continue
		}
		rel := pass.Rel(filepath.Clean(file))
		if filepath.IsLocal(rel) {
			sources[rel] = true
		}
	}
	if len(sources) > 0 {
		pass.SEOFiles = sources
	}
}
