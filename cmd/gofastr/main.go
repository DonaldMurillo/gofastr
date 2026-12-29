// Command gofastr is the GoFastr CLI.
package main

import (
	"fmt"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/agentscmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/auditcmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/buildcmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/deploycmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/desktopcmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/devcmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/devtoolscmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/docscmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/exportcmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/generatecmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/harnesscmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/initcmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/migratecmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/newcmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/packcmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/plugincmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/primitivescmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/releasecmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/semanticcmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/telemetrycmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/testcmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/themecmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/unmountcmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/upgradecmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/validatecmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/verifycmd"
	"github.com/DonaldMurillo/gofastr/core/cliplugin"
	"github.com/DonaldMurillo/gofastr/core/fuzzy"
)

var (
	version   = "dev"
	commit    = "none"
	buildDate = "unknown"
)

func printHelp() {
	fmt.Printf(`
%s: GoFastr CLI %s

%s:
  gofastr <command> [arguments]

%s:
  init <name>           Scaffold a new GoFastr project
    Flags:
      --module=<path>  Set Go module path (default: local/<name>)
      --no-entity      Skip sample entity scaffolding
      --db=<driver>    Database driver: sqlite (default) or postgres (aliases: sqlite3, postgresql)
      --template=<name>  Starter: fullstack (default), ui, minimal or barebones (alias: core)
  new handler <n>       Scaffold a new HTTP handler
  new component [slug]  List components or write an editable Go example
  new route <path>      Scaffold a route registration
  generate (gen, g)     Run the derived generators in the codegen config (gofastr generate --help lists all)
  generate app [spec]   Generate an app from a gofastr.yml app spec
  generate cli          Generate a customer-facing CLI for the app's API (docs: gofastr docs app-cli)
  generate styles [patterns] Generate typed Go for app tokens and owned style sheets
  pack [app-dir]        Snapshot a generated app into a best-effort gofastr.yml (lossy; not an inverse of generate)
  validate <yml>        Validate an app spec without generating (exit 0 = valid)
  theme init            Scaffold theme/theme.go for a UI project
  theme edit            Live theme configurator with a component preview
  build                 Run codegen + go vet + accessibility lint + go build
                        --no-a11y skips the accessibility gate
                        --no-embed-check skips the embed server-action gate
                        --allow-unverified-embeds keeps proven violations fatal
                        but downgrades an embed surface the analyzer cannot
                        follow
                        --pkg=<path> selects the main package built after the
                        project-root vet and accessibility gates (default .);
                        for example --pkg ./cmd/server
  dev                   Start dev server with auto-restart
    Flags:
      --addr=<host:port>  Listen address (default localhost:8080); -p <port> short form
      --dir=<path>     Project root: watch root and server cwd (default .)
      --pkg=<path>     Package to build, relative to --dir (default .). Use
                       --pkg ./cmd/<name> when main lives under cmd/, so the
                       watcher still sees internal/ and relative paths resolve
                       against the project root
  devtools [dir]        Write the browser extension that adds a GoFastr tab to
                        DevTools: islands, signals, requests, events, and the
                        server's pages and logs. --zip=<file.zip> packs it
                        into one file. See "gofastr docs devtools"
  export <dir>          Render every page into <dir> as a static site
                        --base=<subpath> serves it under a URL subpath;
                        --pkg=<path> selects the main package (default .)
  migrate (m) [up|down|status|generate|force|repair]  Run database migrations
  test (t)              Run project tests
  semantic <sub>        Local semantic index (index/watch/query/stats/clear): experimental
  harness               Start the AI agent harness (interactive loop / TUI): experimental
    mcp                 Launch harness as a stdio MCP server for IDE integration
    creds [add|list|delete]  Manage encrypted API-key credentials
  agents [init|sync|skill]  Generate/refresh AGENTS.md or the host skill
  primitives [command]  Look up project rules, check changes or install the Git hook
  desktop run|build|install|uninstall|types|keygen|feed  Build/run a GoFastr app as a desktop window (experimental):
                        run  build + launch with dev tools; build  package binary/bundle;
                        install/uninstall  Linux user install; types  desktop.d.ts;
                        keygen/feed  signed auto-update feeds
  release --version=<v>  Cross-build a CLI or service binary for macOS, Linux and
                        Windows; write archives, checksums.txt and (with --url)
                        install.sh + install.ps1. See "gofastr docs release"
  docs (doc) [topic]    Browse framework docs (auto-versioned with this binary)
                        --list  list every topic; --grep <term> search across docs
  verify [capability]   Check the app against the GoFastr contract: routing, permissions,
                        security, data, entities, architecture, rendering, accessibility,
                        performance, testing, seo, ai. Strict by default; relax in
                        gofastr.settings.yml or waive a line with //gofastr:allow(RULE).
                        --list catalog · --explain <rule> · --json · --sarif <file> · --fix
                        --report: what the project uses, and why it writes the
                        rest by hand or turns a protection off
  defer <rule>          Record unfinished work with a reason. Production builds block until resolved.
  audit <sub>           Inspect the project for security- and accessibility-relevant patterns
                        deps  list packages that perform init-time global registrations
                        seo   check public SEO and Core Web Vitals in Chrome with --url <origin>
                        a11y  guided accessibility lint; --url <base> runs the full
                              axe-core scan against a running app (both color schemes)
  deploy <user@host>    Put the app on a Linux server over SSH as a systemd service:
                        build, copy, start, health check, and back to the release
                        before if the check fails. rollback · status.
                        See "gofastr docs deploy"
  telemetry <sub>       Read the log and trace files battery/telemetry writes, with
                        the app running or not: stats · logs · requests · issues ·
                        request <trace-id>. --dir <directory> or --app <name>. See
                        "gofastr docs telemetry"
  upgrade               Guide the app to a newer GoFastr release: shows every
                        migration note between go.mod's version and the target,
                        points at affected lines; --apply runs the go get/tidy/
                        build/test steps. See "gofastr docs upgrading"
  unmount [<package>]   Copy a gofastr package into the app and rewire its imports
                        to the copy; no package lists the copies. See "gofastr docs unmount"
  remount <package>     Go back to the framework's package and delete the copy
  plugin <sub>          Manage external CLI plugins (list, add, remove, trust, untrust, doctor)
                        See "gofastr docs cli-plugins"
  version               Print version info
  help [command]        This overview, or the command's own --help

%s:
  --help, -h      Show this help message
  --version, -v   Print version and exit
  --builtin       Run a built-in command directly, bypassing plugin hooks and overrides

%s:
  gofastr init myapp
  gofastr init myapp --template=ui
  gofastr init myapp --template=barebones
  gofastr init myapp --module=github.com/me/myapp
  gofastr init myapp --no-entity
  gofastr validate gofastr.yml
  gofastr generate app gofastr.yml --dry-run
  gofastr generate --config=gofastr.settings.yml
  gofastr theme init
  gofastr build
  gofastr dev
  gofastr migrate up
  gofastr test
  gofastr harness
  gofastr harness creds add openrouter default sk-or-v1-...
  gofastr harness creds list
  gofastr agents init
  gofastr agents sync
  gofastr primitives for main.go
  gofastr primitives check
  gofastr desktop run --pkg ./internal/testapps/desktop-notes
  gofastr plugin list
  gofastr verify
  gofastr verify security --json
  gofastr verify --explain GOFASTR1002
`, cli.Bold("GoFastr"), textsafe.ScrubTerminal(project.CliVersion()), cli.Bold("Usage"), cli.Bold("Commands"), cli.Bold("Flags"), cli.Bold("Examples"))
	if lines := plugincmd.HelpSummaryLines(); len(lines) > 0 {
		fmt.Printf("\n%s:\n", cli.Bold("Plugins"))
		for _, line := range lines {
			cli.Println(line)
		}
		cli.Println("")
	}
}

func init() {
	builtins := make(map[string]string, len(commands))
	for _, c := range commands {
		canonical := c.names[0]
		for _, n := range c.names {
			builtins[n] = canonical
		}
	}
	plugincmd.SetHostBuiltins(builtins)
}

func main() {
	verifycmd.RunAsVettoolIfMarked()
	cli.Version, cli.Commit, cli.BuildDate = version, commit, buildDate
	dispatch(os.Args[1:])
}

type commandSpec struct {
	names          []string
	run            func([]string)
	ownsHelp       bool
	versionChecked bool
	json           func([]string) bool
}

var commands = []commandSpec{
	{names: []string{"init"}, run: initcmd.RunInit, ownsHelp: true},
	{names: []string{"new"}, run: newcmd.RunNew, ownsHelp: true, versionChecked: true},
	{names: []string{"generate", "gen", "g"}, run: generatecmd.RunGenerate, ownsHelp: true, versionChecked: true, json: func(args []string) bool {
		return slices.Contains(args, "--json") && (cli.HasHelpFlagBeforeTerminator(args) || !slices.Contains(args, "--watch"))
	}},
	{names: []string{"pack"}, run: packcmd.RunPack, ownsHelp: true, versionChecked: true},
	{names: []string{"validate"}, run: validatecmd.RunValidate, ownsHelp: true, versionChecked: true},
	{names: []string{"build"}, run: buildcmd.RunBuild, ownsHelp: true, versionChecked: true},
	{names: []string{"dev"}, run: devcmd.RunDev, ownsHelp: true, versionChecked: true, json: func(args []string) bool {
		return devcmd.IsMCP(args) || cli.HasFlagBeforeTerminator(args, "--json")
	}},
	{names: []string{"devtools"}, run: devtoolscmd.RunDevtools, ownsHelp: true, versionChecked: true},
	{names: []string{"export"}, run: exportcmd.RunExport, ownsHelp: true, versionChecked: true},
	{names: []string{"migrate", "m"}, run: migratecmd.RunMigrate, ownsHelp: true, versionChecked: true},
	{names: []string{"test", "t"}, run: testcmd.RunTest, ownsHelp: true, versionChecked: true},
	{names: []string{"semantic"}, run: semanticcmd.RunSemantic, ownsHelp: true, versionChecked: true, json: func(args []string) bool {
		return len(args) > 0 && slices.Contains([]string{"query", "q", "stats"}, args[0])
	}},
	{names: []string{"harness"}, run: harnesscmd.RunHarness, ownsHelp: true, versionChecked: true},
	{names: []string{"docs", "doc"}, run: docscmd.RunDocs, ownsHelp: true},
	{names: []string{"agents"}, run: agentscmd.RunAgents, ownsHelp: true, versionChecked: true},
	{names: []string{"primitives"}, run: primitivescmd.RunPrimitives, ownsHelp: true, versionChecked: true, json: primitivescmd.JSONMode},
	{names: []string{"desktop"}, run: desktopcmd.RunDesktop, ownsHelp: true, versionChecked: true},
	{names: []string{"release"}, run: releasecmd.RunRelease, ownsHelp: true, versionChecked: true},
	{names: []string{"audit"}, run: auditcmd.RunAudit, ownsHelp: true, versionChecked: true, json: auditcmd.JSONMode},
	{names: []string{"telemetry"}, run: telemetrycmd.RunTelemetry, ownsHelp: true},
	{names: []string{"deploy"}, run: deploycmd.RunDeploy, ownsHelp: true, versionChecked: true},
	{names: []string{"defer"}, run: verifycmd.RunDefer, ownsHelp: true, versionChecked: true, json: func(args []string) bool { return slices.Contains(args, "--json") }},
	{names: []string{"verify"}, run: verifycmd.RunVerify, ownsHelp: true, versionChecked: true, json: func(args []string) bool {
		return slices.Contains(args, "--json")
	}},
	{names: []string{"upgrade"}, run: upgradecmd.RunUpgrade, ownsHelp: true},
	{names: []string{"unmount"}, run: unmountcmd.RunUnmount, ownsHelp: true, versionChecked: true},
	{names: []string{"remount"}, run: unmountcmd.RunRemount, ownsHelp: true, versionChecked: true},
	{names: []string{"theme"}, run: themecmd.RunTheme, ownsHelp: true, versionChecked: true},
	{names: []string{"plugin"}, run: plugincmd.RunPlugin, ownsHelp: true, json: func(args []string) bool {
		return cli.HasFlagBeforeTerminator(args, "--json")
	}},
	{names: []string{"version"}, run: func(args []string) {
		for _, a := range args {
			if cli.IsFlagToken(a) {
				cli.UsageFail("Unknown flag %s: `gofastr version` takes no flags.", a)
			}
		}
		cli.Println(project.VersionLine())
	}},
	{names: []string{"help"}, run: func([]string) { printHelp() }},
}

func findCommand(name string) *commandSpec {
	for index := range commands {
		if slices.Contains(commands[index].names, name) {
			return &commands[index]
		}
	}
	return nil
}

func dispatch(args []string) {
	if len(args) == 0 {
		printHelp()
		return
	}

	bypassPlugins := plugincmd.Bypassed()
	if args[0] == "--builtin" {
		bypassPlugins = true
		args = args[1:]
		if len(args) == 0 {
			cli.UsageFail("--builtin requires a built-in command name.")
			return
		}
	}

	if isGlobalVersionFlag(args) {
		cli.Println(project.VersionLine())
		return
	}
	command := findCommand(args[0])
	if showGlobalHelp(command, args, bypassPlugins) {
		printHelp()
		return
	}

	cmd := args[0]
	cmdArgs := args[1:]
	if cmd == "help" {
		if len(cmdArgs) == 0 {
			printHelp()
			return
		}
		if findCommand(cmdArgs[0]) != nil || (!bypassPlugins && plugincmd.KnownCommand(cmdArgs[0])) {
			dispatch([]string{cmdArgs[0], "--help"})
			return
		}
		cmd = cmdArgs[0]
		command = nil
	}
	if command == nil {
		dispatchOther(cmd, cmdArgs, bypassPlugins)
		return
	}
	dispatchBuiltin(command, cmd, cmdArgs, bypassPlugins)
}

func showGlobalHelp(command *commandSpec, args []string, bypassPlugins bool) bool {
	if !cli.HasHelpFlag(args) {
		return false
	}
	if command != nil {
		return !command.ownsHelp
	}
	if args[0] == "--help" || args[0] == "-h" || bypassPlugins {
		return true
	}
	return !plugincmd.KnownCommand(args[0]) && !plugincmd.HasUserConfigError()
}

func dispatchBuiltin(command *commandSpec, cmd string, cmdArgs []string, bypassPlugins bool) {
	if command.json != nil && command.json(cmdArgs) {
		defer cli.BeginJSON()()
	}
	canonical := command.names[0]
	if bypassPlugins && canonical == "migrate" &&
		os.Getenv(cliplugin.EnvFilteredDB) == "1" &&
		strings.TrimSpace(os.Getenv("DATABASE_URL")) == "" &&
		!cli.HasHelpFlagBeforeTerminator(cmdArgs) {
		cli.Fail("Refusing `--builtin migrate`: caller's DATABASE_URL was stripped by plugin isolation and would silently fall back to .env. Use pre:migrate / post:migrate hooks instead of a migrate override.")
		cli.OsExit(1)
		return
	}
	refusal := plugincmd.DispatchBuiltin(canonical, cmdArgs, bypassPlugins, func(runArgs []string) {
		warnVersionMismatch(cmd, runArgs)
		command.run(runArgs)
	})
	if refusal == nil {
		return
	}
	if canonical == "primitives" && primitivescmd.ReportAgentFailure(cmdArgs, refusal.Message) {
		return
	}
	refusal.Report()
}

func dispatchOther(cmd string, cmdArgs []string, bypassPlugins bool) {
	if !bypassPlugins && plugincmd.DispatchNamespace(cmd, cmdArgs) {
		return
	}
	cli.Fail("Unknown command: %s", cmd)
	fmt.Println()
	candidates := make([]string, 0, len(commands))
	for _, candidate := range commands {
		candidates = append(candidates, candidate.names[0])
	}
	if !bypassPlugins {
		candidates = plugincmd.FuzzyCandidates(candidates)
	}
	for _, s := range candidates {
		if strings.HasPrefix(s, cmd) || fuzzy.Levenshtein(cmd, s) <= 2 {
			cli.Printf("  Did you mean: "+cli.Bold("gofastr %s")+"?\n", s)
		}
	}
	printHelp()
	cli.OsExit(2)
}

func versionCheckApplies(cmd string, args []string) bool {
	command := findCommand(cmd)
	if command == nil || !command.versionChecked {
		return false
	}
	for _, a := range args {
		if a == "--help" || a == "-h" {
			return false
		}
	}
	return true
}

func warnVersionMismatch(cmd string, args []string) {
	if !versionCheckApplies(cmd, args) {
		return
	}
	if cmd == "primitives" && len(args) > 0 && args[0] == "check" && cli.HasFlagBeforeTerminator(args, "--staged") {
		return
	}
	workingDir := os.Getwd
	if cmd == "primitives" {
		workingDir = primitivescmd.WorkingDir
	}
	wd, err := workingDir()
	if err != nil {
		return
	}
	dir := projectDirFlag(cmd, args)
	if cmd == "pack" && dir == "" {
		return
	}
	if dir != "" {
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(wd, dir)
		}
		wd = dir
	}
	project.WarnVersionMismatch(wd)
}

func projectDirFlag(cmd string, args []string) string {
	if cmd == "pack" {
		dir, err := packcmd.AppDir(args)
		if err != nil {
			return ""
		}
		return dir
	}
	if cmd != "dev" {
		return ""
	}
	dir := ""
	for i, a := range args {
		if v, ok := strings.CutPrefix(a, "--dir="); ok {
			dir = v
		} else if a == "--dir" && i+1 < len(args) {
			dir = args[i+1]
		}
	}
	return dir
}

func isGlobalVersionFlag(args []string) bool {
	return len(args) > 0 && (args[0] == "--version" || args[0] == "-v")
}
