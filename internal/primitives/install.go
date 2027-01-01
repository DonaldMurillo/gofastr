package primitives

import (
	"errors"
	"fmt"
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

const ToolPath = "github.com/DonaldMurillo/gofastr/cmd/primitives"

var ErrNoRegistry = errors.New("no " + Dir + "/ directory beside a go.mod or " + NeutralConfigFile + " above the working directory in this checkout")

// FindRoot finds the nearest registry paired with go.mod or primitives.yml in this checkout.
func FindRoot() (string, error) {
	wd, err := callerDirectory()
	if err != nil {
		return "", err
	}
	root, found, err := ancestor.Find(wd, func(dir string) (bool, error) {
		if match, err := registryRoot(dir); match || err != nil {
			return match, err
		}
		if _, err := os.Lstat(filepath.Join(dir, ".git")); !errors.Is(err, fs.ErrNotExist) {
			return false, ErrNoRegistry
		}
		return false, nil
	})
	if err != nil {
		return "", err
	}
	if !found {
		return "", ErrNoRegistry
	}
	return root, nil
}

func registryRoot(dir string) (bool, error) {
	if info, err := os.Lstat(filepath.Join(dir, Dir)); err != nil || !info.IsDir() {
		return false, nil
	}
	hasGoMod := isRegularFile(filepath.Join(dir, "go.mod"))
	hasNeutralCfg := isRegularFile(filepath.Join(dir, NeutralConfigFile))
	if !hasGoMod && !hasNeutralCfg {
		return false, nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false, err
	}
	defer root.Close()
	sources, err := fs.Glob(root.FS(), Dir+"/*.go")
	if err != nil || len(sources) == 0 {
		return err == nil, err
	}
	return HasProjectRules(root)
}

func isRegularFile(p string) bool {
	info, err := os.Lstat(p)
	return err == nil && info.Mode().IsRegular()
}

// HasProjectRules reports whether the directory already contains registry files.
func HasProjectRules(root *os.Root) (bool, error) {
	info, err := root.Lstat(Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.IsDir() {
		return false, fmt.Errorf("%s must be a directory inside the project", Dir)
	}
	found := false
	err = fs.WalkDir(root.FS(), Dir, func(name string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && IsRuleFile(name) {
			found = true
			return fs.SkipAll
		}
		return err
	})
	return found, err
}

// ToolCommand returns the CLI invocation used in project guidance.
func (c *Registry) ToolCommand() string {
	if c.config.toolCommand != "" {
		return c.config.toolCommand
	}
	mod, err := modulePath(c.fsys)
	if err != nil {
		return "primitives"
	}
	if mod == "github.com/DonaldMurillo/gofastr" && checkProjectTool(c.dir) != nil {
		return "go run ./cmd/primitives"
	}
	return "gofastr primitives"
}

func readConfiguredHookCommand(root *os.Root) (string, error) {
	if info, err := root.Lstat(ConfigFile); err == nil && info.Mode().IsRegular() {
		return readSettingsToolCommand(root)
	}
	if info, err := root.Lstat(NeutralConfigFile); err == nil && info.Mode().IsRegular() {
		return readNeutralToolCommand(root)
	}
	return "", nil
}

func readSettingsToolCommand(root *os.Root) (string, error) {
	data, err := root.ReadFile(ConfigFile)
	if err != nil {
		return "", err
	}
	cfg, _, ok := parseConfigSnapshot(ConfigFile, data)
	if !ok {
		return "", fmt.Errorf("invalid %s", ConfigFile)
	}
	return cfg.toolCommand, nil
}

func readNeutralToolCommand(root *os.Root) (string, error) {
	data, err := root.ReadFile(NeutralConfigFile)
	if err != nil {
		return "", err
	}
	var findings []Finding
	cfg, _, ok := decodeStandaloneConfigBytes(NeutralConfigFile, data, &findings)
	if !ok || len(findings) > 0 {
		return "", fmt.Errorf("invalid %s", NeutralConfigFile)
	}
	return cfg.toolCommand, nil
}

func hookCheckCommandFromRoot(root *os.Root) (string, error) {
	cmd, err := readConfiguredHookCommand(root)
	if err != nil {
		return "", err
	}
	if cmd == "" {
		if info, err := root.Lstat("go.mod"); err == nil && info.Mode().IsRegular() {
			return "gofastr primitives check --staged", nil
		}
		return "primitives check --staged", nil
	}
	tokens, err := parseSafeToolCommand(cmd)
	if err != nil {
		return "", fmt.Errorf("tool_command: %w", err)
	}
	return strings.Join(tokens, " ") + " check --staged", nil
}

func hookCheckCommand(dir string) string {
	root, err := os.OpenRoot(dir)
	if err == nil {
		defer root.Close()
		if check, err := hookCheckCommandFromRoot(root); err == nil {
			return check
		}
	}
	if isRegularFile(filepath.Join(dir, "go.mod")) {
		return "gofastr primitives check --staged"
	}
	return "primitives check --staged"
}

// HookCommand runs from Git's checkout root even for a registry in a subdirectory.
func HookCommand(dir string) string {
	check := hookCheckCommand(dir)
	raw, err := gitSymCmd(dir, "rev-parse", "--show-prefix").Output()
	prefix := strings.TrimSuffix(strings.TrimRight(string(raw), "\r\n"), "/")
	if err != nil || prefix == "" {
		return check
	}
	quoted, err := exec.Command("git", "rev-parse", "--sq-quote", "./"+prefix).Output()
	if err != nil {
		return "(cd <module-directory> && " + check + ")"
	}
	return "(cd " + strings.TrimSpace(string(quoted)) + " && " + check + ")"
}

type localHookConflictError struct{ name string }

func (e localHookConflictError) Error() string {
	return "keeping the existing .git/hooks/" + e.name
}

// InstallHook installs the project tool's local Git hook without replacing other hooks.
func InstallHook(dir string) error {
	_, err := InstallHookWithTarget(dir)
	return err
}

// InstallHookWithTarget installs tracked .githooks/ when present and safe or
// falls back to .git/hooks/pre-commit, returning the installed target label.
func InstallHookWithTarget(dir string) (string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if err := checkInstallPrereq(root); err != nil {
		return "", err
	}
	// Prefer tracked .githooks/ when it runs GoFastr's check and switching is
	// safe, falling back to .git/hooks/pre-commit when an unrelated local hook
	// (e.g. git-lfs pre-push) blocks switching core.hooksPath. Competing
	// core.hooksPath, non-executable tracked hooks, and custom pre-commit hooks
	// are still rejected.
	if handled, err := installTrackedHooks(root, dir); handled {
		if err == nil {
			return ".githooks (core.hooksPath)", nil
		}
		var conflict localHookConflictError
		if !errors.As(err, &conflict) {
			return "", err
		}
	}
	if err := checkHooksDir(root, dir); err != nil {
		return "", err
	}
	check, err := hookCheckCommandFromRoot(root)
	if err != nil {
		return "", err
	}
	script := "#!/bin/sh\nexec " + check + "\n"
	const name = ".git/hooks/pre-commit"
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
	if errors.Is(err, fs.ErrExist) {
		if err := checkInstalledHook(root, name, script); err != nil {
			return "", err
		}
		return name, nil
	}
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(script)
	if err = errors.Join(err, f.Close()); err != nil {
		return "", errors.Join(err, root.Remove(name))
	}
	return name, nil
}

// EnableTrackedHooks points core.hooksPath at .githooks when dir owns its .git
// directory, ships .githooks/pre-commit, and has no existing local hook or
// competing core.hooksPath. It returns handled=true when tracked hooks apply.
func EnableTrackedHooks(dir string) (bool, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false, err
	}
	defer root.Close()
	return installTrackedHooks(root, dir)
}

// installTrackedHooks points core.hooksPath at .githooks when the checkout owns
// its .git directory, ships an executable GoFastr .githooks/pre-commit, and has
// no local hook or competing core.hooksPath.
func installTrackedHooks(root *os.Root, dir string) (bool, error) {
	info, err := root.Lstat(".githooks/pre-commit")
	if err != nil || !info.Mode().IsRegular() || !isTrackedGoFastrHook(root) {
		return false, nil
	}
	if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
		return true, fmt.Errorf(".githooks/pre-commit is not executable (run `chmod +x .githooks/pre-commit`)")
	}
	if info, err := root.Lstat(".git"); err != nil || !info.IsDir() || gitSymCmd(dir, "rev-parse", "--resolve-git-dir", ".git").Run() != nil {
		return false, nil
	}
	out, err := gitSymCmd(dir, "config", "--get", "core.hooksPath").Output()
	if err == nil {
		if strings.TrimSpace(string(out)) == ".githooks" {
			return true, nil
		}
		return true, fmt.Errorf("keeping the configured core.hooksPath")
	}
	existing, err := existingLocalGitHook(root)
	if err != nil {
		return true, err
	}
	if existing != "" {
		return true, localHookConflictError{name: existing}
	}
	if err := gitSymCmd(dir, "config", "core.hooksPath", ".githooks").Run(); err != nil {
		return true, fmt.Errorf("configure core.hooksPath: %w", err)
	}
	return true, nil
}

func isTrackedGoFastrHook(root *os.Root) bool {
	data, err := root.ReadFile(".githooks/pre-commit")
	if err != nil {
		return false
	}
	check, err := hookCheckCommandFromRoot(root)
	if err != nil {
		return false
	}
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.Contains(line, check) || strings.Contains(line, "gofastr primitives check --staged") {
			return true
		}
	}
	return false
}

func existingLocalGitHook(root *os.Root) (string, error) {
	dirFile, err := root.Open(".git/hooks")
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read .git/hooks: %w", err)
	}
	entries, err := dirFile.ReadDir(-1)
	_ = dirFile.Close()
	if err != nil {
		return "", fmt.Errorf("read .git/hooks: %w", err)
	}
	var names []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || strings.HasSuffix(name, ".sample") || strings.HasPrefix(name, ".") {
			continue
		}
		if name == "pre-commit" {
			if isOwnPreCommitHook(root) {
				continue
			}
			return name, nil
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return "", nil
	}
	slices.Sort(names)
	return names[0], nil
}

func isOwnPreCommitHook(root *os.Root) bool {
	check, err := hookCheckCommandFromRoot(root)
	if err != nil {
		return false
	}
	script := "#!/bin/sh\nexec " + check + "\n"
	return checkInstalledHook(root, ".git/hooks/pre-commit", script) == nil
}

func checkInstallPrereq(root *os.Root) error {
	if _, err := root.Lstat("go.mod"); err == nil {
		return checkProjectTool(root)
	}
	if info, err := root.Lstat(NeutralConfigFile); err == nil && info.Mode().IsRegular() {
		return nil
	}
	return checkProjectTool(root)
}

func checkProjectTool(root *os.Root) error {
	data, err := root.ReadFile("go.mod")
	if err != nil {
		return err
	}
	mod, err := modfile.Parse("go.mod", data, nil)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(mod.Tool, func(t *modfile.Tool) bool { return t.Path == ToolPath }) {
		return fmt.Errorf("go.mod must declare tool %s", ToolPath)
	}
	return nil
}

func checkHooksDir(root *os.Root, dir string) error {
	info, err := root.Lstat(".git")
	if err != nil || !info.IsDir() || gitSymCmd(dir, "rev-parse", "--resolve-git-dir", ".git").Run() != nil {
		return fmt.Errorf("install the hook from the main checkout with its own .git directory")
	}
	err = gitSymCmd(dir, "config", "--get", "core.hooksPath").Run()
	if err == nil {
		return fmt.Errorf("keeping the configured core.hooksPath")
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return fmt.Errorf("check core.hooksPath: %w", err)
	}
	info, err = root.Lstat(".git/hooks")
	if errors.Is(err, fs.ErrNotExist) {
		return root.Mkdir(".git/hooks", 0o700)
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf(".git/hooks must be a directory inside this checkout")
	}
	return nil
}

func checkInstalledHook(root *os.Root, name, script string) error {
	info, err := root.Lstat(name)
	if err == nil && info.Mode().IsRegular() && info.Size() == int64(len(script)) &&
		(runtime.GOOS == "windows" || info.Mode()&0o100 != 0) {
		if data, err := root.ReadFile(name); err == nil && string(data) == script {
			return nil
		}
	}
	return fmt.Errorf("keeping the existing %s", name)
}
