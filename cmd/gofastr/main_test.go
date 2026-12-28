package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/packcmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/verifycmd"
	"github.com/DonaldMurillo/gofastr/core/cliplugin"
	"github.com/DonaldMurillo/gofastr/internal/treetest"
)

//gofastr:test-reads /gofastr.settings.yml
func TestMain(m *testing.M) {
	verifycmd.RunAsVettoolIfMarked()
	clitest.Main(m)
}

func BuildGofastrBin(t *testing.T) string {
	t.Helper()
	bin, err := clitest.GofastrTestBinary()
	if err != nil {
		t.Fatalf("go build: %v", err)
	}
	return bin
}

func generateBaseProject(t *testing.T, baseYml string) (dir, bp string) {
	t.Helper()
	dir, bp = clitest.AddSetup(t, baseYml)
	clitest.CovT_capStdout(t, func() { appgen.GenerateFromAppSpec(appgen.GenerateOptions{Spec: bp}) })
	return dir, bp
}

func captureVerify(t *testing.T, args []string) (string, int) {
	t.Helper()
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", "")
	t.Setenv("GOFASTR_SEMANTIC_COVERAGE_DIR", "")
	origExit := cli.OsExit
	code := 0
	cli.OsExit = func(c int) { code = c }
	defer func() { cli.OsExit = origExit }()
	out := clitest.CovT_capStdout(t, func() { verifycmd.RunVerify(args) })
	return out, code
}

func stubBuildInfo(t *testing.T, info *debug.BuildInfo) {
	t.Helper()
	old := project.ReadBuildInfo
	project.ReadBuildInfo = func() (*debug.BuildInfo, bool) { return info, info != nil }
	t.Cleanup(func() { project.ReadBuildInfo = old })
}

func extractPhraseEnglish(file *ast.File) map[string]string {
	english := map[string]string{}
	for _, d := range file.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.VAR {
			continue
		}
		for _, spec := range gd.Specs {
			vs := spec.(*ast.ValueSpec)
			if len(vs.Values) != 1 {
				continue
			}
			if call, ok := vs.Values[0].(*ast.CallExpr); ok && packcmd.PackIsSel(call.Fun, "i18n", "Define") && len(call.Args) == 2 {
				english[vs.Names[0].Name], _ = packcmd.AstStringLit(call.Args[1])
			}
		}
	}
	return english
}

func inlinePhrases(src string) string {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "", src, 0)
	if err != nil {
		return src
	}
	english := extractPhraseEnglish(file)
	type span struct {
		start, end int
		lit        string
	}
	var spans []span
	ast.Inspect(file, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if en, ok := packcmd.PackPhraseEnglish(call, english); ok {
				spans = append(spans, span{fset.Position(call.Pos()).Offset, fset.Position(call.End()).Offset, strconv.Quote(en)})
				return false
			}
		}
		return true
	})
	sort.Slice(spans, func(i, j int) bool { return spans[i].start > spans[j].start })
	for _, s := range spans {
		src = src[:s.start] + s.lit + src[s.end:]
	}
	return src
}

func TestDispatchNoArgsPrintsHelp(t *testing.T) {
	if out := clitest.CovT_capStdout(t, func() { dispatch(nil) }); !strings.Contains(out, "GoFastr CLI") {
		t.Fatalf("expected help, got: %s", out)
	}
}

func TestDispatchHelpFlag(t *testing.T) {
	for _, flag := range []string{"--help", "-h"} {
		if out := clitest.CovT_capStdout(t, func() { dispatch([]string{flag}) }); !strings.Contains(out, "Commands") {
			t.Fatalf("%s: expected help, got %s", flag, out)
		}
	}
}

func TestHelpIncludesHarnessAndAgents(t *testing.T) {
	out := clitest.CovT_capStdout(t, func() { dispatch([]string{"--help"}) })
	if !strings.Contains(out, "harness") || !strings.Contains(out, "agents") {
		t.Fatalf("--help missing harness/agents:\n%s", out)
	}
}

func TestCommandSpecificHelp(t *testing.T) {
	for _, tc := range []struct{ command, want string }{
		{"init", "generated go.mod pins"},
		{"generate", "Scaffold generators write code you own"},
		{"validate", "validate an app spec without writing files"},
	} {
		out := clitest.CovT_capStdout(t, func() { dispatch([]string{tc.command, "--help"}) })
		if !strings.Contains(out, tc.want) || strings.Contains(out, "Start dev server with auto-restart") {
			t.Errorf("%s --help mismatch:\n%s", tc.command, out)
		}
	}
}

func TestSubcommandHelpIsCommandSpecific(t *testing.T) {
	for _, cmd := range []string{"new", "pack", "build", "dev", "export", "migrate", "test", "harness", "agents"} {
		out := clitest.CovT_capStdout(t, func() { dispatch([]string{cmd, "--help"}) })
		if !strings.Contains(out, "Usage: gofastr "+cmd) || strings.Contains(out, "Start dev server with auto-restart") {
			t.Errorf("%s --help fell back or missed usage:\n%s", cmd, out)
		}
	}
}

func TestHelpCommand(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"help"}, "gofastr <command> [arguments]"},
		{[]string{"help", "help"}, "gofastr <command> [arguments]"},
		{[]string{"help", "dev"}, "Usage: gofastr dev"},
		{[]string{"help", "m"}, "Usage: gofastr migrate"},
		{[]string{"help", "version"}, "gofastr <command> [arguments]"},
	} {
		code := -1
		out := clitest.CovT_capStdout(t, func() { code = clitest.CovT_capExit(t, func() { dispatch(tc.args) }) })
		if code != -1 || !strings.Contains(out, tc.want) || strings.Contains(out, "Unknown command") {
			t.Errorf("%q: exit %d, out=%s", tc.args, code, out)
		}
	}
}

func TestHelpUnknownCommandIsUnknown(t *testing.T) {
	var code int
	out := clitest.CovT_capOutput(t, func() { code = clitest.CovT_capExit(t, func() { dispatch([]string{"help", "devv"}) }) })
	if code != 2 || !strings.Contains(out, "Unknown command: devv") || !strings.Contains(out, "gofastr dev?") {
		t.Fatalf("help devv: exit %d:\n%s", code, out)
	}
}

func TestDispatchVersionFlag(t *testing.T) {
	for _, flag := range []string{"--version", "-v", "version"} {
		if out := clitest.CovT_capStdout(t, func() { dispatch([]string{flag}) }); !strings.Contains(out, "GoFastr") || !strings.Contains(out, "commit") {
			t.Fatalf("%s: expected version, got %s", flag, out)
		}
	}
}

func TestVersionCommandPrintsRelease(t *testing.T) {
	stubBuildInfo(t, &debug.BuildInfo{Main: debug.Module{Path: project.GofastrModule, Version: "v0.87.0"}})
	for _, args := range [][]string{{"version"}, {"--version"}} {
		if out := clitest.CovT_capStdout(t, func() { dispatch(args) }); !strings.HasPrefix(out, "GoFastr v0.87.0 ") {
			t.Errorf("gofastr %s = %q", args[0], out)
		}
	}
}

func TestVersionFlagIsGlobalOnlyInTheCommandSlot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"--version"}, true}, {[]string{"-v"}, true}, {[]string{"--version", "dev"}, true},
		{[]string{"test", "-v"}, false}, {[]string{"verify", "-v"}, false}, {[]string{"dev", "--addr", ":0", "-v"}, false},
		{[]string{"desktop", "build", "--version", "1.2.3"}, false}, {[]string{"docs", "--version"}, false},
	} {
		if got := isGlobalVersionFlag(tc.args); got != tc.want {
			t.Errorf("isGlobalVersionFlag(%q) = %v, want %v", tc.args, got, tc.want)
		}
	}
}

func TestDispatchDevDashVIsDevsFlag(t *testing.T) {
	var code int
	out := clitest.CovT_capOutput(t, func() { code = clitest.CovT_capExit(t, func() { dispatch([]string{"dev", "-v"}) }) })
	if strings.Contains(out, "commit:") || code == 0 || code == -1 || !strings.Contains(out, "unknown flag -v") {
		t.Fatalf("dev -v: exit %d:\n%s", code, out)
	}
}

func TestVersionCommandRefusesUnknownFlag(t *testing.T) {
	var code int
	var out, errOut string
	out = clitest.CovT_capStdout(t, func() {
		errOut = clitest.CovT_capStderr(t, func() {
			code = clitest.CovT_capExit(t, func() { dispatch([]string{"version", "--zzz-unknown-flag=1"}) })
		})
	})
	if strings.Contains(out, "commit:") || code != 2 || !strings.Contains(errOut, "--zzz-unknown-flag") {
		t.Fatalf("version --zzz: exit %d out=%q err=%q", code, out, errOut)
	}
}

func TestDispatchUnknownCmdExits(t *testing.T) {
	code := clitest.CovT_capExit(t, func() { _ = clitest.CovT_capStdout(t, func() { dispatch([]string{"qq"}) }) })
	if code != 2 {
		t.Fatalf("expected exit 2, got %d", code)
	}
}

func TestDispatchUnknownCmdSuggests(t *testing.T) {
	if out := clitest.CovT_capStdout(t, func() { _ = clitest.CovT_capExit(t, func() { dispatch([]string{"versio"}) }) }); !strings.Contains(out, "Did you mean") {
		t.Fatalf("expected suggestion, got %s", out)
	}
	isolatePluginEnv(t)
	for name, want := range map[string]string{"vresion": "gofastr version?", "bxxxd": "", "vxxxion": ""} {
		out, _, code := runDispatch(t, name)
		if code != 2 || (want == "" && strings.Contains(out, "Did you mean")) || (want != "" && !strings.Contains(out, "Did you mean: "+want)) {
			t.Fatalf("%s: exit %d out=%s", name, code, out)
		}
	}
}

func TestFuzzySuggestionsIncludeNewAndTheme(t *testing.T) {
	for _, tc := range []struct{ typo, want string }{{"ne", "new"}, {"them", "theme"}} {
		out := clitest.CovT_capStdout(t, func() { _ = clitest.CovT_capExit(t, func() { dispatch([]string{tc.typo}) }) })
		if !strings.Contains(out, "Did you mean: "+cli.Bold("gofastr "+tc.want)+"?") {
			t.Errorf("typo %q output:\n%s", tc.typo, out)
		}
	}
}

func TestDispatchRoutesNonBlocking(t *testing.T) {
	clitest.CovT_chdir(t, t.TempDir())
	for _, tc := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"theme"}, 2, "Usage: gofastr theme <subcommand>"},
		{[]string{"new", "-h"}, -1, "Usage: gofastr new <resource> <name>"},
		{[]string{"docs", "--help"}, -1, "gofastr docs: browse framework docs"},
		{[]string{"semantic", "help"}, -1, "gofastr semantic: semantic search"},
		{[]string{"gen", "entity", "Foo", "name:string"}, 2, "Usage: gofastr generate entity <name>"},
		{[]string{"migrate", "bogus"}, 2, `Unknown migrate subcommand: "bogus"`},
		{[]string{"agents"}, 2, "Usage: gofastr agents [init|sync|skill]"},
		{[]string{"audit"}, 2, "Usage: gofastr audit <subcommand>"},
	} {
		code := -1
		out := clitest.CovT_capOutput(t, func() { code = clitest.CovT_capExit(t, func() { dispatch(tc.args) }) })
		if code != tc.code || !strings.Contains(out, tc.want) {
			t.Errorf("%q: exit %d (want %d) out=%s", tc.args, code, tc.code, out)
		}
	}
}

func TestColorHelpersTTYBranch(t *testing.T) {
	clitest.CovT_withTTY(func() {
		for _, got := range []string{cli.Green("x"), cli.Red("x"), cli.Yellow("x"), cli.Bold("x"), cli.Dim("x")} {
			if !strings.Contains(got, "\033[") {
				t.Fatalf("expected ANSI escape, got %q", got)
			}
		}
	})
}

func TestInfoWarnPrint(t *testing.T) {
	out := clitest.CovT_capStdout(t, func() { cli.Info("hello %d", 1); cli.Warn("careful %s", "now") })
	if !strings.Contains(out, "hello 1") || !strings.Contains(out, "careful now") {
		t.Fatalf("unexpected output: %s", out)
	}
}

func TestDesktopHelpIsCommandSpecific(t *testing.T) {
	out := clitest.CovT_capOutput(t, func() { dispatch([]string{"desktop", "--help"}) })
	for _, want := range []string{"Usage: gofastr desktop", "run", "build", "types"} {
		if !strings.Contains(out, want) {
			t.Fatalf("desktop --help missing %q", want)
		}
	}
	if strings.Contains(out, "Start dev server with auto-restart") {
		t.Fatal("desktop --help fell back to global help")
	}
}

func TestDesktopNoVerbPrintsUsageAndExits(t *testing.T) {
	var code int
	out := clitest.CovT_capOutput(t, func() { code = clitest.CovT_capExit(t, func() { dispatch([]string{"desktop"}) }) })
	if code != 2 || !strings.Contains(out, "Usage: gofastr desktop") {
		t.Fatalf("exit=%d out=%s", code, out)
	}
}

func TestDispatchPassesDesktopBuildVersionToBuilder(t *testing.T) {
	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { dispatch([]string{"desktop", "build", "--id", "no-dot", "--version", "1.2.3"}) })
	})
	if code != 1 || !strings.Contains(out, "reverse-DNS") {
		t.Fatalf("exit=%d out=%s", code, out)
	}
}

func TestHelpFlagNeverRunsACommandWithoutItsOwnHelp(t *testing.T) {
	isolatePluginEnv(t)
	ran := false
	saved := commands
	commands = append(append([]commandSpec(nil), saved...), commandSpec{names: []string{"zz-probe"}, run: func([]string) { ran = true }})
	t.Cleanup(func() { commands = saved })
	for _, args := range [][]string{{"zz-probe", "--help"}, {"zz-probe", "start", "-h"}, {"version", "--help"}, {"zz-unknown", "x", "--help"}} {
		ran = false
		out, _, code := runDispatch(t, args...)
		if ran || code != 0 || !strings.Contains(out, "gofastr <command> [arguments]") || strings.Contains(out, "commit:") {
			t.Errorf("%q: ran=%v exit=%d out=%s", args, ran, code, out)
		}
	}
}

func TestUnknownCommandSuggestsPluginsUnlessTheyAreOff(t *testing.T) {
	isolateWritablePluginEnv(t)
	clitest.CovT_chdir(t, t.TempDir())
	bin := treetest.BuildGo(t, mockNativePluginSrc, t.TempDir(), "gofastr-native")
	if _, errOut, code := runDispatch(t, "plugin", "add", "native", bin); code != 0 {
		t.Fatalf("plugin add: %d %s", code, errOut)
	}
	if out, _, code := runDispatch(t, "nativ"); code != 2 || !strings.Contains(out, "Did you mean: gofastr native?") {
		t.Fatalf("nativ: %d %s", code, out)
	}
	t.Setenv(cliplugin.EnvBypassPlugins, "1")
	if out, errOut, code := runDispatch(t, "native"); code != 2 || !strings.Contains(errOut, "Unknown command: native") || strings.Contains(out, "Did you mean: gofastr native?") {
		t.Fatalf("native bypassed: %d %s %s", code, out, errOut)
	}
}

func TestJSONHelpSkipsPluginHooks(t *testing.T) {
	isolateWritablePluginEnv(t)
	clitest.CovT_chdir(t, t.TempDir())
	bin := treetest.BuildGo(t, "package main\nimport (\"fmt\"; \"os\")\nfunc main() {\nif len(os.Args)==2 && os.Args[1]==\"--gofastr-plugin-manifest\" { fmt.Print(`{\"protocol_version\":1,\"name\":\"jhook\",\"version\":\"v0.1.0\",\"summary\":\"JSON pre-hook\",\"hooks\":[{\"phase\":\"pre\",\"command\":\"verify\"}]}`); return }\nos.Exit(9)\n}\n", t.TempDir(), "jhook")
	if _, errOut, code := runDispatch(t, "plugin", "add", "jhook", bin, "--allow-hook", "pre:verify"); code != 0 {
		t.Fatalf("plugin add: %d %s", code, errOut)
	}
	if out, errOut, code := runDispatch(t, "verify", "--json", "--help"); code != 0 || out != "" || !strings.Contains(errOut, "Usage") {
		t.Fatalf("verify --json --help: %d out=%q err=%q", code, out, errOut)
	}
}

func TestBuiltinNeedsACommand(t *testing.T) {
	isolatePluginEnv(t)
	if _, errOut, code := runDispatch(t, "--builtin"); code != 2 || !strings.Contains(errOut, "--builtin requires a built-in command name") {
		t.Fatalf("--builtin: %d %q", code, errOut)
	}
}

func TestPackVersionCheckUsesAppDirectory(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv(project.EnvNoVersionCheck, "")
	version := cli.Version
	cli.Version = "v0.89.0"
	t.Cleanup(func() { cli.Version = version })
	dir := t.TempDir()
	clitest.WriteTestFile(t, filepath.Join(dir, "go.mod"), "module example.com/packprobe\n\nrequire "+project.GofastrModule+" v0.90.0\n")
	if warning := clitest.CovT_capStderr(t, func() { warnVersionMismatch("pack", []string{"--out", "snapshot.yml", dir}) }); !strings.Contains(warning, "requires "+project.GofastrModule+" v0.90.0") {
		t.Fatalf("warning = %q", warning)
	}
}

func TestVersionCheckUsesCheckerWorkingDirectory(t *testing.T) {
	t.Setenv(project.EnvNoVersionCheck, "")
	previous := cli.Version
	cli.Version = "v0.89.0"
	t.Cleanup(func() { cli.Version = previous })
	root := t.TempDir()
	write := func(file, text string) { clitest.WriteFileAll(t, filepath.Join(root, file), text) }
	write("go.mod", "module example.org/root\n\nrequire "+project.GofastrModule+" v0.90.0\n")
	const rule = "primitive: app\nsummary: App.\ncode: [go.mod]\n"
	write("primitives/app/primitive.yml", rule)
	write("mobile/go.mod", "module example.org/mobile\n\nrequire "+project.GofastrModule+" v0.80.0\n")
	t.Chdir(filepath.Join(root, "mobile"))
	warn := func() string {
		return clitest.CovT_capStderr(t, func() { warnVersionMismatch("primitives", []string{"lint"}) })
	}
	if got := warn(); !strings.Contains(got, "v0.90.0") || strings.Contains(got, "v0.80.0") {
		t.Fatalf("got %q", got)
	}
	write("mobile/primitives/app/primitive.yml", rule)
	if got := warn(); !strings.Contains(got, "v0.80.0") || strings.Contains(got, "v0.90.0") {
		t.Fatalf("got %q", got)
	}
}

func TestStagedCheckerVersionWarning(t *testing.T) {
	t.Setenv(project.EnvNoVersionCheck, "")
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOMODCACHE", t.TempDir())
	original := cli.Version
	cli.Version = "v0.89.0"
	t.Cleanup(func() { cli.Version = original })
	root := t.TempDir()
	t.Chdir(root)
	write := func(ver string) {
		clitest.WriteTestFile(t, filepath.Join(root, "go.mod"), "module example.org/app\n\ngo 1.27.5\n\nrequire "+project.GofastrModule+" "+ver+"\n\ntool "+project.GofastrModule+"/cmd/primitives\n")
	}
	write("v0.90.0")
	clitest.WriteFileAll(t, filepath.Join(root, "primitives/app/primitive.yml"), "primitive: app\nsummary: App.\ncode: [go.mod]\n")
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write("v0.80.0")
	got := clitest.CovT_capStderr(t, func() {
		clitest.CovT_capExit(t, func() { dispatch([]string{"--builtin", "primitives", "check", "--staged"}) })
	})
	if !strings.Contains(got, "requires "+project.GofastrModule+" v0.90.0") || strings.Contains(got, "v0.80.0") {
		t.Fatalf("got %s", got)
	}
}

func TestVersionCheckApplies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		cmd  string
		args []string
		want bool
	}{
		{"dev", nil, true}, {"build", []string{"--pkg", "./cmd/app"}, true},
		{"dev", []string{"--help"}, false}, {"migrate", []string{"up", "-h"}, false},
		{"dve", nil, false}, {"init", []string{"app"}, false}, {"upgrade", nil, false}, {"version", nil, false},
	} {
		if got := versionCheckApplies(tc.cmd, tc.args); got != tc.want {
			t.Errorf("versionCheckApplies(%q, %q) = %v", tc.cmd, tc.args, got)
		}
	}
}

func TestProjectDirFlag(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		cmd  string
		args []string
		want string
	}{
		{"dev", []string{"--dir=../app"}, "../app"}, {"dev", []string{"--addr", ":9000", "--dir", "/srv/app"}, "/srv/app"},
		{"dev", nil, ""}, {"build", []string{"--dir=../app"}, ""},
		{"dev", []string{"--dir=./default", "--dir=/srv/app"}, "/srv/app"}, {"dev", []string{"--dir", "./default", "--dir=/srv/app"}, "/srv/app"},
	} {
		if got := projectDirFlag(tc.cmd, tc.args); got != tc.want {
			t.Errorf("projectDirFlag(%q, %q) = %q", tc.cmd, tc.args, got)
		}
	}
}

func TestVersionCheckCoversEveryCommand(t *testing.T) {
	t.Parallel()
	skipped := map[string]bool{"init": true, "version": true, "docs": true, "doc": true, "upgrade": true, "help": true, "telemetry": true, "plugin": true}
	seen := 0
	for _, command := range commands {
		for _, name := range command.names {
			seen++
			if command.versionChecked == skipped[name] {
				t.Errorf("command %q versionChecked mismatch", name)
			}
		}
	}
	if seen < 20 {
		t.Fatalf("found only %d command names", seen)
	}
}

func TestVettoolEnvNeedsVetArgs(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		args []string
		want bool
	}{
		{nil, false}, {[]string{"docs"}, false}, {[]string{"verify", "./..."}, false},
		{[]string{"-V=full"}, true}, {[]string{"-flags"}, true}, {[]string{"-printf.funcs=Logf", "/tmp/b001/vet.cfg"}, true},
	} {
		if got := verifycmd.IsVetCall(c.args); got != c.want {
			t.Errorf("IsVetCall(%q) = %v", c.args, got)
		}
	}
}
