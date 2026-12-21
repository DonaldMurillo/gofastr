package primitives

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/ancestor"
	"golang.org/x/mod/modfile"
)

func HostEnv(cmd *exec.Cmd) []string {
	env := cmd.Environ()
	if crossCompiling() {
		env = slices.DeleteFunc(env, crossSetting)
	}
	return append(env, "GOOS="+runtime.GOOS, "GOARCH="+runtime.GOARCH)
}

func crossCompiling() bool {
	targetOS, arch := os.Getenv("GOOS"), os.Getenv("GOARCH")
	return targetOS != "" && targetOS != runtime.GOOS || arch != "" && arch != runtime.GOARCH
}

func crossSetting(entry string) bool {
	name, _, _ := strings.Cut(entry, "=")
	switch strings.ToUpper(name) {
	case "CC", "CXX", "FC", "PKG_CONFIG", "CGO_ENABLED", "CGO_CFLAGS", "CGO_CPPFLAGS", "CGO_CXXFLAGS", "CGO_FFLAGS", "CGO_LDFLAGS",
		"GO386", "GOAMD64", "GOARM", "GOARM64", "GOMIPS", "GOMIPS64", "GOPPC64", "GORISCV64", "GOWASM":
		return true
	}
	return false
}

func ToolEnv(cmd *exec.Cmd) []string {
	return append(HostEnv(cmd), "GOWORK=off")
}

func ProjectEnv(cmd *exec.Cmd) []string {
	work := workspaceFile(cmd.Dir)
	if work == "" {
		return HostEnv(cmd)
	}
	if excludesModule(work, cmd.Dir) {
		return ToolEnv(cmd)
	}
	return append(HostEnv(cmd), "GOWORK="+work)
}

func matchingAncestor(start, target string) string {
	if rel, err := filepath.Rel(target, start); err == nil && filepath.IsLocal(rel) {
		return target
	}
	want, err := os.Stat(target)
	if err != nil {
		return target
	}
	dir, ok, _ := ancestor.Find(start, func(candidate string) (bool, error) {
		info, err := os.Stat(candidate)
		return err == nil && os.SameFile(want, info), err
	})
	if ok {
		return dir
	}
	return target
}

func workspaceFile(dir string) string {
	switch work := os.Getenv("GOWORK"); work {
	case "off":
		return ""
	case "", "auto":
		parent, found, _ := ancestor.Find(dir, func(dir string) (bool, error) {
			info, err := os.Stat(filepath.Join(dir, "go.work"))
			if errors.Is(err, fs.ErrNotExist) {
				return false, nil
			}
			return err == nil && !info.IsDir(), err
		})
		if found {
			return filepath.Join(parent, "go.work")
		}
		return ""
	default:
		if !filepath.IsAbs(work) {
			return work
		}
		parent := matchingAncestor(dir, filepath.Dir(work))
		return filepath.Join(parent, filepath.Base(work))
	}
}

func excludesModule(work, dir string) bool {
	data, err := os.ReadFile(work)
	if err != nil {
		return false
	}
	file, err := modfile.ParseWork(work, data, nil)
	if err != nil {
		return false
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return false
	}
	for _, use := range file.Use {
		path := use.Path
		if !filepath.IsAbs(path) {
			path = filepath.Join(filepath.Dir(work), path)
		}
		if rel, err := filepath.Rel(path, dir); err == nil && rel == "." {
			return false
		}
	}
	return true
}
