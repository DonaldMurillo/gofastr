package primitivescmd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/internal/fileperm"
	"github.com/DonaldMurillo/gofastr/internal/primitives"
	"golang.org/x/mod/modfile"
)

func stagedModule(root, tree, tmp string) (string, error) {
	top, dir, err := primitives.CheckoutPaths(root)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(top, dir)
	if err != nil || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("module %s is outside the Git checkout", dir)
	}
	data, err := exec.Command("git", "--no-replace-objects", "-C", root, "cat-file", "blob", tree+":./go.mod").Output()
	if err != nil {
		return "", fmt.Errorf("read staged go.mod: %w", err)
	}
	mod, err := modfile.Parse("go.mod", data, nil)
	if err != nil {
		return "", err
	}
	locals, changed := stagedReplacements(mod, top, dir, tmp)
	if err := matchIndexedDirectories(top, tree, locals); err != nil {
		return "", err
	}
	paths := append(checkerSources(mod, rel), locals...)
	if err := primitives.ExportIndex(top, tree, tmp, paths...); err != nil {
		return "", err
	}
	staged := filepath.Join(tmp, rel)
	if changed && !usesVendor(staged) {
		data, err := mod.Format()
		if err != nil {
			return "", err
		}
		if err := fileperm.WriteOwnerOnly(filepath.Join(staged, "go.mod"), data); err != nil {
			return "", err
		}
	}
	return staged, nil
}

func usesVendor(staged string) bool {
	flags := strings.Fields(os.Getenv("GOFLAGS"))
	if slices.Contains(flags, "-mod=mod") || slices.Contains(flags, "-mod=readonly") {
		return false
	}
	info, err := os.Lstat(filepath.Join(staged, "vendor", "modules.txt"))
	return err == nil && info.Mode().IsRegular()
}

func checkerSources(mod *modfile.File, rel string) []string {
	var paths []string
	if mod.Module != nil && mod.Module.Mod.Path == project.GofastrModule {
		paths = append(paths, filepath.ToSlash(rel))
	} else {
		for _, name := range []string{"go.mod", "go.sum", "vendor"} {
			paths = append(paths, filepath.ToSlash(filepath.Join(rel, name)))
		}
	}
	return paths
}

func stagedReplacements(mod *modfile.File, top, dir, tmp string) ([]string, bool) {
	var paths []string
	changed := false
	for _, r := range mod.Replace {
		if r.New.Version != "" {
			continue
		}
		target := r.New.Path
		if !filepath.IsAbs(target) {
			target = filepath.Join(dir, target)
		}
		if local, ok := checkoutRelative(top, target); ok {
			paths = append(paths, filepath.ToSlash(local))
			target = filepath.Join(tmp, local)
		}
		if target == r.New.Path {
			continue
		}
		r.New.Path = filepath.ToSlash(target)
		tokens := r.Syntax.Token
		tokens[len(tokens)-1] = modfile.AutoQuote(r.New.Path)
		changed = true
	}
	return paths, changed
}

func checkoutRelative(top, target string) (string, bool) {
	rel, err := filepath.Rel(top, target)
	if err == nil && filepath.IsLocal(rel) {
		return rel, true
	}
	physical, err := primitives.CallerPath(target)
	if err != nil {
		return "", false
	}
	rel, err = filepath.Rel(top, physical)
	return rel, err == nil && filepath.IsLocal(rel)
}

func matchIndexedDirectories(top, tree string, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	git, err := os.Stat(filepath.Join(top, ".git"))
	if err != nil {
		return nil
	}
	upper, err := os.Stat(filepath.Join(top, ".GIT"))
	if err != nil || !os.SameFile(git, upper) {
		return nil
	}
	list, err := exec.Command("git", "--no-replace-objects", "-C", top, "ls-tree", "-rdz", "--name-only", tree).Output()
	if err != nil {
		return fmt.Errorf("read staged directory names: %w", err)
	}
	for name := range strings.SplitSeq(string(list), "\x00") {
		for i, path := range paths {
			if strings.EqualFold(path, name) {
				paths[i] = name
			}
		}
	}
	return nil
}
