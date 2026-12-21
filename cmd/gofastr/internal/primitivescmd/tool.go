package primitivescmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/internal/fileperm"
	"github.com/DonaldMurillo/gofastr/internal/primitives"
)

// WorkingDir is the module the checker runs in, including for nested callers.
func WorkingDir() (string, error) { return primitives.FindRoot() }

func runChecker(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	root, tree, err := primitives.CommandRoot(args)
	if err != nil {
		return err
	}
	args, err = callerPaths(args)
	if err != nil {
		return err
	}
	bin, err := resolveChecker(root, tree, stderr)
	if err != nil {
		return err
	}
	cmd := exec.Command(bin, args...)
	cmd.Dir = root
	cmd.Env = primitives.HostEnv(cmd)
	if tree != "" {
		index, cleanup, err := primitives.PinIndex(root, tree)
		if err != nil {
			return err
		}
		defer cleanup()
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+index, "GIT_NO_REPLACE_OBJECTS=1")
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	if len(args) == 0 || args[0] != "prove" {
		return cmd.Run()
	}
	sigs, stop := primitives.NotifySignals()
	defer stop()
	return primitives.RunProofCommand(cmd, sigs)
}

func callerPaths(args []string) ([]string, error) {
	if len(args) == 0 || args[0] != "for" {
		return args, nil
	}
	args = slices.Clone(args)
	for i := 1; i < len(args); i++ {
		file, err := primitives.CallerPath(args[i])
		if err != nil {
			return nil, err
		}
		args[i] = file
	}
	return args, nil
}

func checkerGo(root string, args ...string) *exec.Cmd {
	cmd := exec.Command("go", args...)
	cmd.Dir = root
	cmd.Env = primitives.ToolEnv(cmd)
	return cmd
}

func resolveChecker(root, tree string, stderr io.Writer) (string, error) {
	tmp, err := os.MkdirTemp("", "gofastr-primitives-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	dir, flags, err := checkerModule(root, tree, tmp)
	if err != nil {
		return "", err
	}
	module := tmp
	if tree != "" {
		module = dir
		project.WarnVersionMismatch(module)
	}
	locate := func() ([]byte, error) {
		args := append([]string{"tool", "-n"}, flags...)
		return checkerGo(dir, append(args, primitives.ToolPath)...).Output()
	}
	out, err := locate()
	if needsDependencies(module, err) {
		args := append([]string{"list", "-mod=mod", "-deps"}, flags...)
		list := checkerGo(dir, append(args, primitives.ToolPath)...)
		list.Stderr = stderr
		if err := list.Run(); err != nil {
			return "", err
		}
		out, err = locate()
	}
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			_, _ = stderr.Write(exit.Stderr)
		}
		return "", err
	}
	bin := strings.TrimRight(string(out), "\r\n")
	if !filepath.IsAbs(bin) || strings.ContainsAny(bin, "\r\n") {
		return "", fmt.Errorf("go tool did not resolve %s to an executable", primitives.ToolPath)
	}
	return bin, nil
}

func needsDependencies(dir string, err error) bool {
	exit, ok := err.(*exec.ExitError)
	if !ok {
		return false
	}
	if !primitives.MissingDependencies(string(exit.Stderr)) {
		return false
	}
	_, replaced, err := project.GoModGofastrVersion(dir)
	return err == nil || replaced
}

func checkerModule(root, tree, tmp string) (string, []string, error) {
	dir := root
	var flags []string
	if tree == "" {
		if err := primitives.CopyModuleFiles(root, tmp); err != nil {
			return "", nil, err
		}
		flags = append(flags, "-modfile="+filepath.Join(tmp, "go.mod"))
	} else {
		checkout := filepath.Join(tmp, "checkout")
		if err := os.Mkdir(checkout, 0o700); err != nil {
			return "", nil, err
		}
		var err error
		dir, err = stagedModule(root, tree, checkout)
		if err != nil {
			return "", nil, err
		}
	}
	flags, err := vendorFlags(dir, tmp, flags)
	return dir, flags, err
}

func vendorFlags(dir, tmp string, flags []string) ([]string, error) {
	vendor := filepath.Join(dir, "vendor")
	info, err := os.Lstat(vendor)
	if errors.Is(err, fs.ErrNotExist) {
		return flags, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || usesVendor(dir) {
		return flags, nil
	}
	overlay, err := json.Marshal(map[string]map[string]string{"Replace": {vendor: ""}})
	if err != nil {
		return nil, err
	}
	name := filepath.Join(tmp, "overlay.json")
	if err := fileperm.WriteOwnerOnly(name, overlay); err != nil {
		return nil, err
	}
	return append(flags, "-overlay="+name), nil
}
