package initcmd

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	goversion "go/version"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/agentscmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/projectfs"
	"github.com/DonaldMurillo/gofastr/core/settings"
	"github.com/DonaldMurillo/gofastr/internal/dsnredact"
	"github.com/DonaldMurillo/gofastr/internal/primitives"
	"github.com/DonaldMurillo/gofastr/internal/settingslock"
	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
)

// RunInit implements `gofastr init <name|.>`, and with --reinit refreshes
// only the agent onboarding files.
func RunInit(args []string) {
	if cli.HasHelpFlag(args) {
		printInitHelp()
		return
	}
	name, flags, err := splitInitArgs(args)
	if err != nil {
		cli.UsageFail("%v\n  Run 'gofastr init --help' for the accepted flags.", err)
		return
	}

	opts := parseInitFlags(flags)
	if err := checkTemplateFlags(opts); err != nil {
		cli.UsageFail("%v\n  Run 'gofastr init --help' for the accepted flags.", err)
	}
	if opts.noEntity {
		opts.tmpl = templateMinimal
	}

	if name == "" {
		cli.UsageFail("Project name is required.\n  Usage: gofastr init <project-name>\n  Example: gofastr init myapp")
	}

	if err := validateProjectName(name); err != nil {
		cli.Fail("Invalid project name %q: %v", name, err)
		cli.Info("Use lowercase letters, digits, and hyphens. Example: my-blog-app")
		cli.OsExit(1)
	}

	if opts.reinit {
		startReinit(name, opts)
		return
	}

	projName, ok := resolveProjectName(name, &opts)
	if !ok {
		return
	}
	requireGoTool()

	if opts.modulePath == "" {
		opts.modulePath = "local/" + projName
	}
	dbURL := initDatabaseURL(opts.dbDriver, projName)

	cli.Printf("\n  Creating "+cli.Bold("GoFastr")+" project "+cli.Bold("%s")+"...\n\n", projName)

	if !writeScaffold(name, projName, dbURL, opts) {
		return
	}
	pinnedVersion, ok := setupGoModule(name, opts.modulePath)
	if !ok {
		return
	}
	if !opts.noGit {
		runGitInit(name)
	}
	printInitSummary(name, projName, opts.tmpl, pinnedVersion, opts.ci)
}

type initOptions struct {
	modulePath  string
	dbDriver    string
	dbSet       bool
	noEntity    bool
	noGit       bool
	reinit      bool
	force       bool
	ci          bool
	guardrails  bool
	tmpl        initTemplate
	templateSet bool
}

func parseInitFlags(flags []string) initOptions {
	opts := initOptions{dbDriver: "sqlite3", tmpl: templateFullstack}
	for _, arg := range flags {
		opts.apply(arg)
	}
	return opts
}

func (o *initOptions) apply(arg string) {
	switch {
	case arg == "--reinit":
		o.reinit = true
	case arg == "--force":
		o.force = true
	case arg == "--ci":
		o.ci = true
	case arg == "--guardrails":
		o.guardrails = true
	case strings.HasPrefix(arg, "--module="):
		o.modulePath = parseModuleFlag(strings.TrimPrefix(arg, "--module="))
	case arg == "--no-entity":
		o.noEntity = true
	case arg == "--no-git":
		o.noGit = true
	case strings.HasPrefix(arg, "--template="):
		o.tmpl, o.templateSet = parseTemplateFlag(strings.TrimPrefix(arg, "--template=")), true
	case strings.HasPrefix(arg, "--db="):
		o.dbSet = true
		o.dbDriver = parseDBFlag(strings.TrimPrefix(arg, "--db="), o.dbDriver)
	default:
		cli.UsageFail("Unknown flag %q.\n  Run 'gofastr init --help' for the accepted flags.", arg)
	}
}

func parseModuleFlag(modulePath string) string {
	if modulePath == "" {
		cli.Fail("--module requires a non-empty value.")
		cli.OsExit(1)
	}
	if err := module.CheckImportPath(modulePath); err != nil {
		cli.Fail("--module=%q is not a valid Go module path: %v", modulePath, err)
		cli.Info("This invocation has not written any files. Example: --module=github.com/you/app")
		cli.OsExit(1)
	}
	return modulePath
}

func parseTemplateFlag(choice string) initTemplate {
	t, ok := canonicalTemplate(choice)
	if !ok {
		cli.UsageFail("--template=%q is not a known template. Accepted values: %s.\n  This invocation has not written any files.", choice, templateChoices)
	}
	return t
}

func parseDBFlag(choice, current string) string {
	switch driver := project.CanonicalDBDriver(choice); driver {
	case "sqlite3", "postgres":
		return driver
	default:
		cli.Fail("--db=%q is not a recognized database driver. Accepted values: sqlite, postgres (aliases: sqlite3, postgresql).", choice)
		cli.OsExit(1)
	}
	return current
}

func startReinit(name string, opts initOptions) {
	if info, err := os.Stat(name); err != nil || !info.IsDir() {
		cli.Fail("--reinit refreshes an existing project, and %q is not a directory.", name)
		cli.Info("This invocation has not written any files. Check the name, or run `gofastr init %s` to create the project.", name)
		cli.OsExit(1)
		return
	}
	runReinitWithOptions(name, opts.force, opts.guardrails, opts.ci)
}

func resolveProjectName(name string, opts *initOptions) (string, bool) {
	if name == "." {
		return resolveCurrentDirProject(opts)
	}
	if _, err := os.Stat(name); err == nil {
		cli.Fail("Directory %q already exists.", name)
		cli.Info("This invocation has not written any files. Check whether an earlier run created the project.")
		cli.Info("Use a different name for a new project, or inspect the existing directory before running init again.")
		cli.OsExit(1)
	}
	return name, true
}

func resolveCurrentDirProject(opts *initOptions) (string, bool) {
	if envTrackedByGit(".") {
		cli.Fail(".env is tracked by git; init would write a signing key into it.")
		cli.Info("Untrack it first: git rm --cached .env")
		cli.OsExit(1)
	}
	wd, err := os.Getwd()
	if err != nil {
		cli.Fail("Could not read the current directory: %v", err)
		cli.OsExit(1)
	}
	projName := filepath.Base(wd)
	if !checkCurrentDirLeaves() {
		return "", false
	}
	modulePath, ok := currentDirModulePath(opts.modulePath)
	if !ok {
		return "", false
	}
	opts.modulePath = modulePath
	if modulePath != "" && validateProjectName(projName) != nil {
		projName = path.Base(modulePath)
	}
	if err := validateProjectName(projName); err != nil {
		cli.Fail("This directory's name %q is not a valid project name: %v", projName, err)
		cli.Info("Rename the directory, or pass --module=<path> whose last element is a valid name.")
		cli.OsExit(1)
	}
	if existing := existingScaffoldFiles(opts.tmpl); len(existing) > 0 && !opts.force {
		cli.Fail("init . would replace files this directory already has: %s", strings.Join(existing, ", "))
		cli.Info("This invocation has not written any files.")
		cli.Info("Move them aside, or pass --force to overwrite them.")
		cli.OsExit(1)
	}
	return projName, true
}

func checkCurrentDirLeaves() bool {
	if err := refuseLinkedToolFiles("."); err != nil {
		cli.Fail("%v", err)
		cli.Info("This invocation has not written any files.")
		cli.OsExit(1)
		return false
	}
	for _, f := range []string{".env", settings.FileName} {
		if err := projectfs.CheckRegularLeaf(".", f); err != nil {
			cli.Fail("%v", err)
			cli.Info("This invocation has not written any files.")
			cli.OsExit(1)
			return false
		}
	}
	return true
}

func currentDirModulePath(modulePath string) (string, bool) {
	existingModule, err := existingModulePath(".")
	if err != nil {
		cli.Fail("Could not read the existing go.mod: %v", err)
		cli.OsExit(1)
		return "", false
	}
	if existingModule == "" {
		return modulePath, true
	}
	if modulePath != "" && modulePath != existingModule {
		cli.Fail("--module=%s does not match this directory's go.mod, which declares module %s.", modulePath, existingModule)
		cli.Info("This invocation has not written any files. Drop --module, or change the module line in go.mod first.")
		cli.OsExit(1)
		return "", false
	}
	return existingModule, true
}

func requireGoTool() {
	if _, err := exec.LookPath("go"); err != nil {
		cli.Fail("Go is not installed or not in PATH.")
		cli.Info("Install Go from https://go.dev/dl/")
		cli.OsExit(1)
	}
}

func initDatabaseURL(dbDriver, projName string) string {
	if dbDriver == "postgres" {
		return "postgres://user:password@localhost:5432/" + projName + "?sslmode=disable"
	}
	return "file:" + projName + ".db"
}

func writeScaffold(name, projName, dbURL string, opts initOptions) bool {
	if !createScaffoldDirs(name, opts.tmpl, opts.ci) {
		return false
	}
	writeScaffoldSources(name, projName, dbURL, opts)
	writeScaffoldConfig(name, dbURL, opts)
	writeOnboarding(name, opts.tmpl, opts.force)
	if err := refuseLinkedToolFiles(name); err != nil {
		cli.Fail("%v", err)
		cli.OsExit(1)
		return false
	}
	return true
}

func createScaffoldDirs(name string, tmpl initTemplate, withCI bool) bool {
	//gofastr:allow(worldreadable) the project checkout holds committed source and docs; 0755 is the mode git clone or mkdir gives it
	if err := os.MkdirAll(name, 0o755); err != nil {
		cli.Fail("Failed to create directory %q: %v", name, err)
		cli.OsExit(1)
	}
	if err := agentscmd.CheckOnboardingFiles(name, tmpl.hasFrameworkOnboarding()); err != nil {
		cli.Fail("Cannot write AI-agent onboarding files: %v", err)
		cli.Info("This invocation has not written any scaffold files.")
		cli.OsExit(1)
		return false
	}
	if err := writeProjectDefaults(name, tmpl, withCI); err != nil {
		cli.Fail("Cannot set up project rules and agent hooks: %v", err)
		cli.OsExit(1)
		return false
	}
	var dirs []string
	if tmpl.hasUI() {
		dirs = append(dirs, "static")
	}
	if tmpl.hasEntities() {
		dirs = append(dirs, "entities", "migrations")
	}
	for _, dir := range dirs {
		if err := projectfs.MkdirAll(name, dir, 0o755); err != nil {
			cli.Fail("Failed to create directory %q: %v", filepath.Join(name, dir), err)
			cli.OsExit(1)
		}
	}
	return true
}

func writeScaffoldSources(name, projName, dbURL string, opts initOptions) {
	tmpl := opts.tmpl
	writeMainGo(name, projName, opts.modulePath, tmpl, opts.dbDriver, dbURL)

	if tmpl.hasLayout() {
		writeLayoutGo(name, tmpl)
	}
	if tmpl.hasUI() {
		writeScreensGo(name, projName, tmpl)
	}

	if tmpl.hasEntities() {
		writeEntitiesGo(name)
		writeAuthScreensGo(name)
	}
}

func writeScaffoldConfig(name, dbURL string, opts initOptions) {
	tmpl := opts.tmpl
	if err := writeEnvFile(name, initEnvContent(tmpl, dbURL)); err != nil {
		cli.Fail("Failed to write .env: %v", err)
		cli.OsExit(1)
	}

	gitignoreContent := `gen/
.gofastr/
*.db
*.db-shm
*.db-wal
.env
.env.*
!.env.example
bin/
# gofastr build --target writes its files here. wrangler.jsonc is yours to keep.
dist/browser/
dist/cloudflare/*
!dist/cloudflare/wrangler.jsonc
`
	if err := writeGitignore(name, gitignoreContent); err != nil {
		cli.Fail("Failed to write .gitignore: %v", err)
		cli.OsExit(1)
	}

	if tmpl.hasEntities() {
		writeGitkeep(name, "migrations/.gitkeep")
	}
	if tmpl.hasUI() {
		writeGitkeep(name, "static/.gitkeep")
	}
}

func writeGitkeep(name, file string) {
	if err := writeScaffoldFile(name, file, []byte("")); err != nil {
		cli.Fail("Failed to write %s: %v", file, err)
		cli.OsExit(1)
	}
}

func initEnvContent(tmpl initTemplate, dbURL string) string {
	if !tmpl.hasEntities() {
		return `# GoFastr Environment Configuration

# PORT is the listen address, not only a port number. The default below is
# loopback-only, so nothing outside this machine can reach the dev server.
#
# A bare port ("8080") is also accepted, the shape platforms like Fly,
# Render, and Heroku inject, but it binds ALL interfaces, which on a laptop
# means everyone on your network can reach the app. Keep the host prefix
# locally; use the bare form only where you intend to serve publicly.
PORT=localhost:8080
`
	}
	return fmt.Sprintf(`# GoFastr Environment Configuration
DATABASE_URL=%s

# JWT_SECRET signs session tokens. This one was generated for this checkout
# only; set your own in every deployed environment.
JWT_SECRET=%s

# PORT is the listen address, not only a port number. The default below is
# loopback-only, so nothing outside this machine can reach the dev server.
#
# A bare port ("8080") is also accepted, the shape platforms like Fly,
# Render, and Heroku inject, but it binds ALL interfaces, which on a laptop
# means everyone on your network can reach the app. Keep the host prefix
# locally; use the bare form only where you intend to serve publicly.
PORT=localhost:8080
`, dbURL, newJWTSecret())
}

func setupGoModule(name, modulePath string) (string, bool) {
	minimumGo, preferredGo, err := scaffoldGoRequirements(name)
	if err != nil {
		cli.Fail("Could not read the existing go.mod: %v", err)
		cli.OsExit(1)
		return "", false
	}
	if !runGoModInit(name, modulePath) {
		return "", false
	}
	pinnedVersion := project.InstalledFrameworkVersion()
	toolchainArg := preferredGo
	if preferredGo == "go"+minimumGo {
		toolchainArg = "none"
	}
	editArgs := []string{"mod", "edit", "-go=" + minimumGo, "-toolchain=" + toolchainArg, "-tool=" + primitives.ToolPath}
	if pinnedVersion != "" {
		editArgs = append(editArgs, "-require="+project.GofastrModule+"@"+pinnedVersion)
	}
	edit := exec.Command("go", editArgs...)
	edit.Dir = name
	if out, err := edit.CombinedOutput(); err != nil {
		cli.Fail("Could not set Go requirements in go.mod: %v", err)
		if msg := strings.TrimSpace(string(out)); msg != "" {
			cli.Info("%s", msg)
		}
		cli.OsExit(1)
		return "", false
	}
	return pinnedVersion, true
}

func runGoModInit(name, modulePath string) bool {
	if _, err := os.Lstat(filepath.Join(name, "go.mod")); !os.IsNotExist(err) {
		return true
	}
	cmd := exec.Command("go", "mod", "init", modulePath)
	cmd.Dir = name
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		cli.Fail("Could not run 'go mod init %s': %v", modulePath, err)
		cli.Info("The other project files are written; run 'go mod init %s' by hand.", modulePath)
		cli.OsExit(1)
		return false
	}
	return true
}

func runGitInit(name string) {
	if os.Getenv("GIT_DIR") != "" || os.Getenv("GIT_WORK_TREE") != "" {
		cli.Warn("Git setup skipped because GIT_DIR or GIT_WORK_TREE is set. In the new project, run `git init` and `gofastr primitives install-hooks` after go mod tidy.")
		return
	}
	if _, err := os.Lstat(filepath.Join(name, ".git")); errors.Is(err, fs.ErrNotExist) {
		if hasAncestorGit(name) {
			cli.Info("Skipping git init and pre-commit hook: %s is already inside an existing Git repository. Run `gofastr primitives install-hooks` inside %s to print the command to add to the parent repo's pre-commit hook.", name, name)
			return
		}
		gitCmd := exec.Command("git", "init", name)
		gitCmd.Stdout = os.Stdout
		gitCmd.Stderr = os.Stderr
		if err := gitCmd.Run(); err != nil {
			cli.Info("Could not run 'git init': %v", err)
			cli.Info("Run `git init` and `gofastr primitives install-hooks` after go mod tidy.")
			return
		}
	}
	if handled, err := primitives.EnableTrackedHooks(name); handled {
		if err == nil {
			cli.Info("Enabled tracked Git hooks (.githooks/pre-commit and .githooks/pre-push). After cloning, run `gofastr primitives install-hooks`.")
			return
		}
		cli.Warn("Tracked Git hooks (.githooks/) were NOT enabled: %v", err)
		if strings.Contains(err.Error(), ".git/hooks/") {
			cli.Info("Review your existing hook(s), then run: git config core.hooksPath .githooks")
		}
	}
	if err := primitives.InstallHook(name); err != nil {
		cli.Warn("Pre-commit hook not installed: %v. Add `%s` to your pre-commit hook.", err, primitives.HookCommand(name))
		return
	}
	cli.Info("Enabled the local pre-commit hook. After cloning, run `gofastr primitives install-hooks`.")
}

// hasAncestorGit reports whether a strict ancestor of dir holds a .git directory or file.
func hasAncestorGit(dir string) bool {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	cur := ancestorStartDir(abs)
	for {
		if _, err := os.Lstat(filepath.Join(cur, ".git")); err == nil {
			return true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return false
		}
		cur = parent
	}
}

func ancestorStartDir(abs string) string {
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Dir(resolved)
	}
	parent := filepath.Dir(abs)
	if resolved, err := filepath.EvalSymlinks(parent); err == nil {
		return resolved
	}
	return parent
}

func printInitSummary(name, projName string, tmpl initTemplate, pinnedVersion string, withCI bool) {
	cli.Success("Created project %s in ./%s/ (template: %s)", projName, name, tmpl)
	fmt.Println()
	printCreatedFiles(tmpl, withCI)
	printInitNextSteps(name, tmpl)
	cli.Info("Also try:")
	if tmpl.hasUI() {
		cli.Info("    gofastr new component : List or scaffold copyable UI component starters")
		cli.Info("    gofastr verify        : Check app code against framework contracts")
	}
	cli.Info("    gofastr docs          : Browse/search framework docs (embedded in the binary)")
	if tmpl.hasUI() {
		cli.Info("    gofastr theme init    : Scaffold a typed theme.go")
	}
	cli.Info("    gofastr build         : Build production binary")
	fmt.Println()
	if pinnedVersion != "" {
		cli.Printf("  GoFastr is pinned to %s, matching this CLI. `go mod tidy` will\n", pinnedVersion)
		fmt.Println("  resolve that release. Use `gofastr upgrade` when you want to move.")
	} else {
		fmt.Println("  This development CLI has no release version to pin. Before `go mod tidy`, run:")
		fmt.Printf("    go get %s@vX.Y.Z\n", project.GofastrModule)
		fmt.Println("  Release-installed CLIs pin their matching framework automatically.")
	}
	fmt.Println("  Only use a local `replace` directive while hacking on GoFastr itself.")
	fmt.Println()
}

func writeOnboarding(name string, tmpl initTemplate, force bool) {
	var agentsMD []byte
	if tmpl.hasFrameworkOnboarding() {
		agentsMD = agentscmd.BuildAgentsMD(name)
	} else {
		agentsMD = barebonesAgentsMD(name)
	}
	if err := writeScaffoldFile(name, "AGENTS.md", agentsMD); err != nil {
		cli.Fail("Failed to write AGENTS.md: %v", err)
		cli.OsExit(1)
	}
	if tmpl.hasFrameworkOnboarding() {
		if err := agentscmd.WriteHostSkill(name, force); err != nil {
			cli.Fail("Failed to write gofastr-host skill: %v", err)
			cli.OsExit(1)
		}
	}
	if err := writeCLAUDEmd(name, []byte(claudeMD)); err != nil {
		cli.Fail("Failed to write CLAUDE.md: %v", err)
		cli.OsExit(1)
	}
}

func writeCLAUDEmd(dir string, content []byte) error {
	return writeScaffoldFile(dir, "CLAUDE.md", content)
}

func refuseLinkedToolFiles(dir string) error {
	for _, rel := range []string{"go.mod", ".git"} {
		if err := projectfs.Check(dir, rel); err != nil {
			return err
		}
	}
	return nil
}

var initValuedFlags = map[string]bool{"--module": true, "--db": true, "--template": true}

func splitInitArgs(args []string) (name string, flags []string, err error) {
	named := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if len(arg) < 2 || arg[0] != '-' {
			if named {
				return "", nil, fmt.Errorf("unexpected argument %q: init takes one project name", arg)
			}
			name, named = arg, true
			continue
		}
		if initValuedFlags[arg] {
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return "", nil, fmt.Errorf("%s needs a value (%s=<value> or %s <value>)", arg, arg, arg)
			}
			i++
			arg += "=" + args[i]
		}
		flags = append(flags, arg)
	}
	return name, flags, nil
}

func existingModulePath(dir string) (string, error) {
	path := filepath.Join(dir, "go.mod")
	data, err := projectfs.ReadFile(dir, "go.mod")
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	mod, err := modfile.ParseLax(path, data, nil)
	if err != nil {
		return "", err
	}
	if mod.Module == nil || mod.Module.Mod.Path == "" {
		return "", fmt.Errorf("%s has no module line", path)
	}
	return mod.Module.Mod.Path, nil
}

func scaffoldGoRequirements(dir string) (minimum, preferred string, err error) {
	minimum, preferred = frameworkGoDirective, frameworkToolchain
	path := filepath.Join(dir, "go.mod")
	data, err := projectfs.ReadFile(dir, "go.mod")
	if errors.Is(err, fs.ErrNotExist) {
		return minimum, preferred, nil
	}
	if err != nil {
		return "", "", err
	}
	mod, err := modfile.Parse(path, data, nil)
	if err != nil {
		return "", "", err
	}
	if mod.Go != nil && goversion.Compare("go"+mod.Go.Version, "go"+minimum) > 0 {
		minimum = mod.Go.Version
	}
	if mod.Toolchain != nil {
		if mod.Toolchain.Name == "default" {
			return minimum, "default", nil
		}
		if goversion.Compare(mod.Toolchain.Name, preferred) > 0 {
			preferred = mod.Toolchain.Name
		}
	}
	if goversion.Compare("go"+minimum, preferred) > 0 {
		preferred = "go" + minimum
	}
	return minimum, preferred, nil
}

func printCreatedFiles(tmpl initTemplate, withCI bool) {
	fmt.Printf("  %s:\n", cli.Bold("App files"))
	switch {
	case tmpl == templateBarebones:
		fmt.Println("    main.go              : core/ router, an HTML page at / and JSON at /api/ping")
	case tmpl.hasLayout():
		fmt.Println("    main.go              : Application entry point + UI host")
		fmt.Println("    layout.go            : Shared layout that keeps the navigation mounted")
		fmt.Println("    screens.go           : Home at / and the Interactive demo at /interactive")
	default:
		fmt.Println("    main.go              : Application entry point + UI host")
		fmt.Println("    screens.go           : Sample UI page (HomeScreen) served at /")
	}
	if tmpl.hasEntities() {
		fmt.Println("    screens_auth.go      : Sign-in screens at /login and /register")
		fmt.Println("    entities/entities.go : Sample entity (posts) served at /api/posts")
	}
	fmt.Println("    .env                 : Environment configuration")
	if tmpl.hasUI() {
		fmt.Println("    gofastr.settings.yml : Project settings (primitives, contracts, and process isolation)")
	}
	fmt.Println("    .gitignore           : Git ignore rules")
	fmt.Println("    primitives/          : Project north stars, rules and review questions")
	fmt.Println("    .githooks/           : Local pre-commit and pre-push gates (zero CI cost)")
	fmt.Println("    scripts/             : Local PR review gate (pr-review-findings.sh --gate)")
	fmt.Println("    .codex/hooks.json    : Check edits and the finished change in Codex")
	if withCI {
		fmt.Println("    .github/workflows/   : Opt-in CI workflow template (ci.yml)")
	}
	fmt.Println()
	if !tmpl.hasFrameworkOnboarding() {
		fmt.Printf("  %s (read by AI coding tools):\n", cli.Bold("AI-agent onboarding"))
		fmt.Println("    AGENTS.md            : How to run, test and grow this core/ app")
		fmt.Println("    CLAUDE.md            : @AGENTS.md, so Claude Code reads the same file")
		fmt.Println()
		return
	}
	fmt.Printf("  %s (read by AI coding tools so they reach for framework primitives instead of reinventing):\n", cli.Bold("AI-agent onboarding"))
	fmt.Println("    AGENTS.md            : Dev loop, rules and battery table; refresh with `gofastr agents sync`")
	fmt.Println("    CLAUDE.md            : @AGENTS.md, so Claude Code reads the same file")
	fmt.Println("    .claude/settings.json: Run the same checks in Claude Code")
	fmt.Println("    .mcp.json            : Connect Claude Code to gofastr dev (build errors, output, live app)")
	fmt.Println("    .claude/skills/      : Claude Code skill (safe to delete if you only use Cursor/Aider)")
	fmt.Println()
}

func printInitNextSteps(name string, tmpl initTemplate) {
	fmt.Printf("  %s:\n", cli.Bold("Next steps"))
	cli.Printf("    cd %s\n", name)
	fmt.Println("    go mod tidy          : Resolve dependencies")
	fmt.Println("    gofastr verify       : Check tests, contracts and any public pages")
	fmt.Println("    gofastr primitives for main.go  : Show the rules for your first edit")
	if tmpl == templateBarebones {
		fmt.Println("    go run .             : Start the server")
	} else {
		fmt.Println("    gofastr dev          : Start development server with hot-reload")
	}
	if tmpl.hasEntities() {
		fmt.Println("    Note: /api/posts needs a session by default. Register at /register,")
		fmt.Println("    sign in at /login (battery/auth is already wired), or add Public: true")
		fmt.Println("    (see entities/entities.go) for anonymous access.")
	}
	fmt.Println()
}

func printInitHelp() {
	fmt.Println(`gofastr init: scaffold a new GoFastr project

Usage:
  gofastr init <name> [flags]
  gofastr init . [flags]
  gofastr init . --reinit [--force]

Flags:
  --template=<name>  Starter to scaffold (default: fullstack):
                       fullstack  shared layout, interactive demo, database,
                                  sample posts entity, and sign-in screens
                       ui         shared layout and interactive demo; no
                                  database, entities, or auth
                       minimal    one HomeScreen; no database, entities,
                                  auth, or layout
                       barebones  standalone core/ router in one main.go
                                  (alias: core)
  --module=<path>    Go module path (default: local/<name>; for init .,
                     the existing go.mod's module, else local/<directory name>)
  --db=<driver>      sqlite (default) or postgres (aliases: sqlite3,
                     postgresql); fullstack only
  --no-entity        Same as --template=minimal
  --no-git           Skip git init and hook setup (also skipped automatically
                     inside an existing Git worktree)
  --ci               Write an opt-in .github/workflows/ci.yml template (off by
                     default so private repos do not spend Actions minutes)
  --guardrails       With --reinit, also install missing tracked .githooks/,
                     scripts/pr-review-findings.sh, agent hooks and settings
  --reinit           Refresh AI onboarding files in an existing project
  --force            With --reinit, overwrite customized onboarding files;
                     with init ., overwrite the files the project already has

Flags go before or after the name; --template, --module and --db take
their value as --module=<path> or --module <path>.

New projects include a primitives/ registry, agent hooks and a local
pre-commit check. Run go mod tidy, then gofastr primitives plan <task> or gofastr primitives about <work>.
Strict checks are on by default. Configure them under primitives in
gofastr.settings.yml. Existing settings, registries and hooks are preserved,
even with --force.

The generated go.mod pins the GoFastr release matching this CLI and
carries GoFastr's go line, not the local Go version, plus a toolchain
line only when GoFastr prefers a newer release than that minimum.
Local development builds cannot infer a release and print the exact
go get command that must be run before go mod tidy.`)
}

const (
	frameworkGoDirective = "1.27.5"
	frameworkToolchain   = "go1.27.5"
)

func writeMainGo(name, appName, modulePath string, tmpl initTemplate, dbDriver, dbURL string) {
	var content string
	switch tmpl {
	case templateBarebones:
		content = fmt.Sprintf(mainBarebonesGoTemplate+"\n", appName)
	case templateMinimal:
		content = fmt.Sprintf(mainGoTemplate+"\n", modulePath, appName)
	case templateUI:
		content = fmt.Sprintf(mainUIGoTemplate+"\n", modulePath, appName)
	default:
		driverImport := `_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"`
		sqlDriver := "sqlite3"
		if dbDriver == "postgres" {
			driverImport = `_ "github.com/lib/pq"`
			sqlDriver = "postgres"
		}
		dsnFallback := dbURL
		dsnGuard := ""
		if dsnredact.HasSecret(dbURL) {
			dsnFallback = ""
			dsnGuard = "\n\tif dsn == \"\" {\n\t\treturn \"\", fmt.Errorf(\"DATABASE_URL is not set. Copy the scaffolded .env next to the binary or export the variable\")\n\t}"
		}
		content = fmt.Sprintf(mainEntitiesGoTemplate+"\n", modulePath, appName, driverImport, sqlDriver, dsnFallback, dsnGuard)
	}
	if err := writeScaffoldFile(name, "main.go", []byte(content+project.GetEnvSource)); err != nil {
		cli.Fail("Failed to write main.go: %v", err)
		cli.OsExit(1)
	}
}

func envTrackedByGit(dir string) bool {
	if _, err := os.Stat(filepath.Join(dir, ".env")); err != nil {
		return false
	}
	cmd := exec.Command("git", "-C", dir, "ls-files", "--error-unmatch", "--", ".env")
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	return cmd.Run() == nil
}

func writeEnvFile(dir, content string) error {
	return projectfs.WriteOwnerOnly(dir, ".env", []byte(content))
}

func writeScaffoldFile(dir, name string, data []byte) error {
	return projectfs.WriteFile(dir, name, data, 0o644)
}

func scaffoldFiles(tmpl initTemplate) []string {
	files := []string{"main.go", ".env", "AGENTS.md", "CLAUDE.md"}
	if tmpl.hasFrameworkOnboarding() {
		files = append(files, filepath.Join(".claude", "skills", "gofastr-host", "SKILL.md"))
	}
	if tmpl.hasUI() {
		files = append(files, "screens.go", settings.FileName)
	}
	if tmpl.hasLayout() {
		files = append(files, "layout.go")
	}
	if tmpl.hasEntities() {
		files = append(files, "screens_auth.go", filepath.Join("entities", "entities.go"))
	}
	return files
}

func existingScaffoldFiles(tmpl initTemplate) []string {
	var existing []string
	for _, f := range scaffoldFiles(tmpl) {
		if _, err := os.Lstat(f); err == nil {
			existing = append(existing, f)
		}
	}
	return existing
}

func writeGitignore(dir, content string) error {
	existing, err := projectfs.ReadFile(dir, ".gitignore")
	if errors.Is(err, fs.ErrNotExist) {
		return writeScaffoldFile(dir, ".gitignore", []byte(content))
	}
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, line := range strings.Split(string(existing), "\n") {
		have[strings.TrimSpace(line)] = true
	}
	var add strings.Builder
	for _, line := range strings.Split(strings.TrimSpace(content), "\n") {
		if !have[line] {
			add.WriteString(line + "\n")
		}
	}
	if add.Len() == 0 {
		return nil
	}
	merged := string(existing)
	if merged != "" && !strings.HasSuffix(merged, "\n") {
		merged += "\n"
	}
	return writeScaffoldFile(dir, ".gitignore", []byte(merged+add.String()))
}

func writeSettingsFile(name, _ string) {
	if err := initializeSettings(name); err != nil {
		cli.Fail("Failed to write %s: %v", settings.FileName, err)
		cli.OsExit(1)
	}
}

func initializeSettings(name string) error {
	const defaults = `version: 1
primitives:
  strict: true
contracts:
  complexity:
    max: 15
    include_tests: true
  duplication:
    tokens: 80
    include_tests: true
  rules:
    GOFASTR1003: error
    GOFASTR1420: error
    GOFASTR1502: error
    GOFASTR1703: error
    GOFASTR1906: error
    GOFASTR1907: error
    GOFASTR2001: error
    GOFASTR2003: error
    GOFASTR2007: error
    GOFASTR2008: error
    GOFASTR2011: error
    GOFASTR2012: error
    GOFASTR2013: error
isolation:
  enabled: true
  mode: worktree
  port:
    offset: 1000
    range: 1000
    scan: 20
  services:
  env:
`
	lock, err := settingslock.Acquire(filepath.Join(name, settings.FileName))
	if err != nil {
		return err
	}
	defer lock.Close()
	content, err := projectfs.ReadFile(name, settings.FileName)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		content = []byte(defaults)
	case err != nil:
		return err
	default:
		cli.Info("Keeping existing %s.", settings.FileName)
	}
	return projectfs.WriteOwnerOnly(name, settings.FileName, content)
}

func writeScreensGo(name, appName string, tmpl initTemplate) {
	var content string
	switch tmpl {
	case templateFullstack:
		actions := `
			Actions: ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
				ui.LinkButton(ui.LinkButtonConfig{Label: "Sign in", Href: "/login"}),
				ui.LinkButton(ui.LinkButtonConfig{Label: "Create account", Href: "/register", Variant: ui.ButtonSecondary}),
			),`
		entityHint := " The sample posts entity lives in entities/entities.go and serves JSON at /api/posts once you sign in."
		content = fmt.Sprintf(screensStoryGoTemplate, appName, entityHint, actions)
	case templateUI:
		content = fmt.Sprintf(screensStoryGoTemplate, appName, "", "")
	default:
		content = fmt.Sprintf(screensGoTemplate, appName, "", "")
	}
	if err := writeScaffoldFile(name, "screens.go", []byte(content)); err != nil {
		cli.Fail("Failed to write screens.go: %v", err)
		cli.OsExit(1)
	}
}

func writeLayoutGo(name string, tmpl initTemplate) {
	var authLink string
	if tmpl.hasEntities() {
		authLink = "\n\t\t\tui.Link(ui.LinkConfig{Href: \"/login\", Text: \"Sign in\"}),"
	}
	content := fmt.Sprintf(layoutGoTemplate, authLink)
	if err := writeScaffoldFile(name, "layout.go", []byte(content)); err != nil {
		cli.Fail("Failed to write layout.go: %v", err)
		cli.OsExit(1)
	}
}

func newJWTSecret() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		cli.Fail("Failed to generate JWT_SECRET: %v", err)
		cli.OsExit(1)
	}
	return hex.EncodeToString(b)
}

func writeAuthScreensGo(name string) {
	content := authScreensGoTemplate
	if err := writeScaffoldFile(name, "screens_auth.go", []byte(content)); err != nil {
		cli.Fail("Failed to write screens_auth.go: %v", err)
		cli.OsExit(1)
	}
}

func writeEntitiesGo(name string) {
	content := entitiesGoTemplate
	if err := writeScaffoldFile(name, "entities/entities.go", []byte(content)); err != nil {
		cli.Fail("Failed to write entities/entities.go: %v", err)
		cli.OsExit(1)
	}
}

func validateProjectName(name string) error {
	if name == "" {
		return fmt.Errorf("name must not be empty")
	}
	if name == "." {
		return nil
	}
	for _, r := range name {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_') {
			return fmt.Errorf("character %q is not allowed", r)
		}
	}
	if name[0] == '-' || name[0] == '_' {
		return fmt.Errorf("name must start with a letter or digit")
	}
	if windowsDeviceName(name) {
		return fmt.Errorf("%q is a reserved device name on Windows", name)
	}
	return nil
}

func windowsDeviceName(name string) bool {
	switch name {
	case "con", "prn", "aux", "nul":
		return true
	}
	return len(name) == 4 && (name[:3] == "com" || name[:3] == "lpt") && name[3] >= '0' && name[3] <= '9'
}

const claudeMD = "@AGENTS.md\n"

func runReinit(dir string, force bool) {
	runReinitWithOptions(dir, force, false, false)
}

func runReinitWithOptions(dir string, force, withGuardrails, withCI bool) {
	cli.Printf("\n  "+cli.Bold("Refreshing")+" AI onboarding files in "+cli.Bold("%s")+"\n\n", dir)
	barebones := isBarebonesProject(dir)
	partial := false
	if barebones {
		reinitBarebones(dir, force)
	} else {
		var ok bool
		ok, partial = reinitFrameworkOnboarding(dir, force, withGuardrails || withCI)
		if !ok {
			return
		}
	}
	if err := writeReinitGuardrails(dir, !barebones, withGuardrails, withCI); err != nil {
		cli.Fail("Failed to install project guardrails: %v", err)
		cli.OsExit(1)
	}
	reportReinitGuardrails(dir, withGuardrails, withCI)
	if !barebones {
		fmt.Println()
		if partial {
			cli.Success("Reinit complete. Customized onboarding files were kept untouched.")
		} else {
			cli.Success("Reinit complete. All AI onboarding files refreshed.")
		}
	}
}

func reinitFrameworkOnboarding(dir string, force, preserveCustom bool) (ok, partial bool) {
	ok, keptSkill := reinitHostSkill(dir, force, preserveCustom)
	if !ok {
		return false, false
	}
	ok, keptAgents := reinitAgentsMD(dir, force, preserveCustom)
	if !ok {
		return false, false
	}
	refreshStockFile(dir, "CLAUDE.md", []byte(claudeMD), force)
	return true, keptSkill || keptAgents
}

func reportReinitGuardrails(dir string, withGuardrails, withCI bool) {
	if withGuardrails {
		switch handled, err := primitives.EnableTrackedHooks(dir); {
		case err != nil:
			cli.Warn("  ⚠ guardrails synced, but tracked hooks were NOT enabled: %v", err)
			cli.Info("    Review your existing hook(s), then run: git config core.hooksPath .githooks")
		case handled:
			cli.Info("  ✓ .githooks/ enabled via git config core.hooksPath .githooks")
		default:
			cli.Info("  ✓ guardrails synced (.githooks/, scripts/pr-review-findings.sh, agent hooks)")
			cli.Info("    Run inside a git checkout: git config core.hooksPath .githooks")
		}
	}
	if withCI {
		cli.Info("  ✓ .github/workflows/ci.yml template written (opt-in)")
	}
}

func reinitHostSkill(dir string, force, preserveCustom bool) (ok, kept bool) {
	err := agentscmd.WriteHostSkill(dir, force)
	switch {
	case err == nil:
		cli.Info("  ✓ .claude/skills/gofastr-host/SKILL.md refreshed")
		return true, false
	case preserveCustom && errors.Is(err, agentscmd.ErrHandWrittenSkill):
		cli.Warn("  ⚠ .claude/skills/gofastr-host/SKILL.md kept untouched (%v)", err)
		return true, true
	default:
		cli.Fail("Failed to refresh gofastr-host skill: %v", err)
		cli.OsExit(1)
		return false, false
	}
}

func reinitAgentsMD(dir string, force, preserveCustom bool) (ok, kept bool) {
	existing, err := agentscmd.ReadProjectFile(dir, "AGENTS.md")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		cli.Fail("Cannot read AGENTS.md: %v", err)
		cli.OsExit(1)
		return false, false
	}
	if err != nil {
		writeReinitAgentsMD(dir, agentscmd.BuildAgentsMD(dir))
		cli.Info("  ✓ AGENTS.md created")
		return true, false
	}
	refreshed, changed, err := agentscmd.RefreshAgentsMD(existing)
	switch {
	case err != nil && force:
		writeReinitAgentsMD(dir, agentscmd.BuildAgentsMD(dir))
		cli.Warn("  ⚠ AGENTS.md overwritten (--force): its markers were missing, so your changes were replaced")
	case err != nil && preserveCustom && errors.Is(err, agentscmd.ErrNoAgentsMarkers):
		cli.Warn("  ⚠ AGENTS.md kept untouched (%v)", err)
		cli.Info("    Run `gofastr init %s --reinit --force` to overwrite it, or add the auto markers by hand.", dir)
		return true, true
	case err != nil:
		cli.Fail("AGENTS.md sync failed: %v", err)
		cli.Info("  The file may have been edited without preserving the auto-generated markers.")
		cli.Info("  Run `gofastr init %s --reinit --force` to overwrite it, or fix the markers by hand.", dir)
		cli.OsExit(1)
		return false, false
	case changed:
		writeReinitAgentsMD(dir, refreshed)
		cli.Info("  ✓ AGENTS.md synced (auto section updated, your changes preserved)")
	default:
		cli.Info("  ✓ AGENTS.md already up to date")
	}
	return true, false
}

func writeReinitAgentsMD(dir string, content []byte) {
	if err := agentscmd.WriteProjectFile(dir, "AGENTS.md", content); err != nil {
		cli.Fail("Failed to write AGENTS.md: %v", err)
		cli.OsExit(1)
	}
}

func reinitBarebones(dir string, force bool) {
	refreshStockFile(dir, "AGENTS.md", barebonesAgentsMD(dir), force)
	refreshStockFile(dir, "CLAUDE.md", []byte(claudeMD), force)
	fmt.Println()
	cli.Info("  This is a barebones (core/ only) project, so the gofastr-host skill is")
	cli.Info("  not written. Once it imports framework/ or")
	cli.Info("  battery/, delete AGENTS.md, run `gofastr agents init`, then run this again.")
	fmt.Println()
	cli.Success("Reinit complete. AGENTS.md and CLAUDE.md refreshed.")
}

func refreshStockFile(dir, name string, generated []byte, force bool) {
	existing, err := agentscmd.ReadProjectFile(dir, name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		cli.Fail("Cannot read %s: %v", name, err)
		cli.OsExit(1)
		return
	}
	switch {
	case err != nil:
		writeStockFile(dir, name, generated)
		cli.Info("  ✓ %s created", name)
	case bytes.Equal(agentscmd.NormalizeMD(existing), agentscmd.NormalizeMD(generated)):
		cli.Info("  ✓ %s already up to date", name)
	case force:
		writeStockFile(dir, name, generated)
		cli.Warn("  ⚠ %s overwritten (--force): your customizations were replaced", name)
	default:
		cli.Warn("  ⚠ %s has been modified: not overwriting", name)
		cli.Info("     To overwrite: gofastr init %s --reinit --force", dir)
		cli.Info("     To keep your version: no action needed")
	}
}

func writeStockFile(dir, name string, content []byte) {
	if err := agentscmd.WriteProjectFile(dir, name, content); err != nil {
		cli.Fail("Failed to write %s: %v", name, err)
		cli.OsExit(1)
	}
}
