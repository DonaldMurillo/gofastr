package primitives

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/ancestor"
)

// CommandRoot finds the project in the same tree the command will check.
// The returned Git tree ID is empty for commands that use the working tree.
func CommandRoot(args []string) (string, string, error) {
	if len(args) != 0 && args[0] == "check" {
		opts, valid := ParseCheckArgs(args[1:])
		if !valid {
			return "", "", ErrCheckUsage
		}
		if opts.Staged {
			return stagedRoot()
		}
	}
	root, err := FindRoot()
	if err == nil && len(args) > 0 && (args[0] == "prove" || args[0] == "stop") {
		if wd, wdErr := os.Getwd(); wdErr == nil {
			root = matchingAncestor(wd, root)
		}
	}
	return root, "", err
}

func CheckoutPaths(wd string) (string, string, error) {
	top, err := exec.Command("git", "-C", wd, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", "", fmt.Errorf("locate checkout: %w", err)
	}
	prefix, err := exec.Command("git", "-C", wd, "rev-parse", "--show-prefix").Output()
	if err != nil {
		return "", "", fmt.Errorf("locate project in checkout: %w", err)
	}
	root := filepath.FromSlash(strings.TrimRight(string(top), "\r\n"))
	return root, filepath.Join(root, strings.TrimRight(string(prefix), "\r\n")), nil
}

func callerDirectory() (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return physicalDirectory(wd)
}

func physicalDirectory(dir string) (string, error) {
	if runtime.GOOS == "windows" {
		if _, physical, err := CheckoutPaths(dir); err == nil {
			return physical, nil
		}
	}
	return filepath.EvalSymlinks(dir)
}

func CallerPath(arg string) (string, error) {
	abs, err := filepath.Abs(arg)
	if err != nil {
		return "", err
	}
	dir, found, err := ancestor.Find(abs, func(name string) (bool, error) {
		info, err := os.Stat(name)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return err == nil && info.IsDir(), err
	})
	if err != nil || !found {
		return abs, err
	}
	physical, err := physicalDirectory(dir)
	if err != nil {
		return "", err
	}
	tail, err := filepath.Rel(dir, abs)
	if err != nil {
		return "", err
	}
	return filepath.Join(physical, tail), nil
}

func stagedRoot() (string, string, error) {
	top, dir, err := CheckoutPaths(".")
	if err != nil {
		return "", "", err
	}
	tree, err := IndexTree(dir)
	if err != nil {
		return "", "", err
	}
	for {
		entries, err := indexEntries(dir, tree, []string{"go.mod", "go.sum", NeutralConfigFile, Dir})
		if err != nil {
			return "", "", err
		}
		if stagedRegistry(entries) {
			if err := checkStagedModule(entries); err != nil {
				return "", "", err
			}
			return dir, tree, nil
		}
		if dir == top || filepath.Dir(dir) == dir {
			break
		}
		dir = filepath.Dir(dir)
	}
	return "", "", fmt.Errorf("no staged go.mod or %s beside %s/. Stage the project files and rules together", NeutralConfigFile, Dir)
}

func PinIndex(root, tree string) (string, func(), error) {
	dir, err := os.MkdirTemp("", "gofastr-commit-index-")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	name := filepath.Join(dir, "index")
	cmd := exec.Command("git", "--no-replace-objects", "read-tree", tree)
	cmd.Dir = root
	cmd.Env = append(cmd.Environ(), "GIT_INDEX_FILE="+name)
	if err := cmd.Run(); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("pin staged project: %w", err)
	}
	return name, cleanup, nil
}

func stagedRegistry(entries []IndexEntry) bool {
	var mod, rules, sources, directory bool
	for _, entry := range entries {
		file := entry.Name
		switch {
		case file == "go.mod" || file == NeutralConfigFile:
			mod = true
		case strings.HasPrefix(file, Dir+"/"):
			directory = true
			rules = rules || IsRuleFile(file)
			sources = sources || path.Dir(file) == Dir && strings.HasSuffix(file, ".go")
		}
	}
	return mod && directory && (rules || !sources)
}

func checkStagedModule(entries []IndexEntry) error {
	for _, entry := range entries {
		if entry.Name != "go.mod" && entry.Name != "go.sum" && entry.Name != NeutralConfigFile {
			continue
		}
		if entry.Mode != "100644" && entry.Mode != "100755" {
			return fmt.Errorf("staged %s: expected a regular file", entry.Name)
		}
	}
	return nil
}
